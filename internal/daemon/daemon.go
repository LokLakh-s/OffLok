// Package daemon is offlokd's core: it runs Unbound behind OffLok's DNS front (which blocks what the lists
// block), points the system DNS at the front, follows the network and falls back when the root servers are out of
// reach, and gives the original DNS back whenever something fails.
package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"

	"github.com/loklakh-s/offlok/internal/blocklist"
	"github.com/loklakh-s/offlok/internal/front"
	"github.com/loklakh-s/offlok/internal/ipc"
	"github.com/loklakh-s/offlok/internal/netinfo"
	"github.com/loklakh-s/offlok/internal/probe"
	"github.com/loklakh-s/offlok/internal/root"
	"github.com/loklakh-s/offlok/internal/settings"
	"github.com/loklakh-s/offlok/internal/sysdns"
	"github.com/loklakh-s/offlok/internal/unbound"
	"github.com/loklakh-s/offlok/internal/update"
)

const (
	tick = 5 * time.Second
	// Where Unbound cannot reload in place (no remote control, Android's library), a new configuration restarts it
	// and empties its cache: when only the network's DNS changed, it waits until the network has settled, as a
	// Wi-Fi reconnection or a boot changes the network's DNS several times in a minute.
	restartSettle = 10 * time.Second
	probeDirect   = time.Minute      // how often the root is checked while it answers
	probeFallback = 15 * time.Second // and while it does not
	// selfTestEvery is how often OffLok checks that it answers while nothing changes; a change checks it at once.
	selfTestEvery = 30 * time.Second
	// settleGrace: a new network (a Wi-Fi roaming between a box and its repeater, a machine starting) may carry
	// nothing for a few seconds. A self-test failing that soon is tried again at the next look, not a failure.
	settleGrace = 30 * time.Second
	failDecay   = 15 * time.Minute // failures older than this no longer lengthen the wait
	dotRefresh  = 24 * time.Hour
	signinFor   = 5 * time.Minute // strict mode: how long "Sign in to this network" lets the network's DNS through
)

// retryAfter is the wait after a failure before trying again, longer at each failure in a row: on a network where
// OffLok cannot work, the system DNS does not go back and forth every minute.
var retryAfter = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// Paths are where offlokd keeps its files.
type Paths struct {
	Settings string // the user's choices
	State    string // directory for the system DNS backends' saved originals
	Unbound  string // Unbound's configuration directory; must be readable by Unbound under AppArmor and SELinux
}

// Daemon is one running offlokd.
type Daemon struct {
	Paths      Paths
	Backend    sysdns.Backend
	UnboundBin string
	// Engine makes the Unbound that reads the configuration file conf and answers at addr; nil: the unbound program
	// at UnboundBin. UnboundVersion is then the engine's version.
	Engine         func(conf string, addr netip.AddrPort, log func(line string)) unbound.Engine
	UnboundVersion string
	UnboundUser    string // account Unbound drops to; empty keeps root (tests only)
	CABundle       string
	Port           uint16 // the front's, on the loopback: 53
	UnboundPort    uint16 // Unbound's usual port, on 127.0.0.1 only, which the front alone asks
	// UnboundSpare are the ports Unbound takes when the usual one is not free: Windows reserves port ranges for
	// Hyper-V, WSL and Docker at boot, anywhere between 49152 and 65535 by default.
	UnboundSpare []uint16
	Lists        *blocklist.Store
	Version      string   // this offlokd's, which updates compare with
	Updater      *Updater // nil: no updates (development builds, tests)
	RootServers  []netip.AddrPort
	Log          *log.Logger
	Debug        bool // log every probe (never a looked-up name)
	// Tick is how often the loop looks at the network without being told; 0: every 5 seconds. A phone's is longer:
	// the app tells the core of every network change.
	Tick time.Duration
	// Changed, when set, hears of every change of state (on, fallback, off, failed...): Android's notification and
	// Quick Settings tile follow it.
	Changed func(Status)
	// Authorize asks whether a peer who is not root may change settings (polkit on Linux, with a password prompt in
	// its session); nil refuses.
	Authorize func(ipc.Peer) (bool, error)

	mu         sync.Mutex
	settings   settings.Settings
	status     Status
	changed    bool      // settings changed since the loop last looked: act now
	signin     time.Time // until when strict mode lets the network's DNS through
	pause      time.Time // until when the blocking is paused
	trusted    *blocklist.Set
	wake       chan struct{}
	listWake   chan struct{}
	updateWake chan struct{}
	upd        UpdateStatus
	release    *update.Release // the newer release found, signed

	// Owned by the loop goroutine.
	ub        unbound.Engine
	conf      []byte
	mode      unbound.Mode // the running Unbound's
	netDNS    []netip.Addr // the network servers the running Unbound asks for zones
	zoneSet   []string     // and those zones
	pending   []byte       // a configuration Unbound must restart for, waiting for restartSettle
	pendingAt time.Time    // since when it has not changed
	control   *tls.Config  // the client side of Unbound's remote control; nil: none (no keys, Android, or it failed)
	ctlPort   uint16       // the remote control's port, 0 when closed
	loopback  []netip.Addr // the front's addresses, as the interfaces were last read
	netAt     time.Time    // when the network last changed (offlokd's start counts)
	failures  int          // in a row, which lengthen the wait (retryAfter)
	failedAt  time.Time
	testedAt  time.Time // the last self-test that passed
	retest    bool      // something changed: the next look tests again
	lastState State
	front     *front.Server
	serving   atomic.Pointer[front.Server] // the front, for Answer
	listen    []netip.Addr                 // the front's
	ubPort    uint16                       // the port Unbound listens on: UnboundPort, or a spare one
	applied   bool
	rootOK    bool
	rootFails int
	dotOK     bool
	nextProbe time.Time
	retryAt   time.Time
	netPrint  string
	network   sysdns.Network
	ipv6      bool
	zones     map[string]zoneVerdict // the network's domains, by what the public DNS says of them (zones.go)
	sysRead   time.Time              // when the backend was last read (sysdns.Paced)
	sysDue    bool                   // this step reads the backend: a paced one is not read at every step
}

// Status is what offlokd reports.
type Status struct {
	State     State             `json:"state"`
	Error     string            `json:"error,omitempty"`
	ErrorCode string            `json:"error_code,omitempty"` // port-taken, unbound, self-test, system-dns, config
	Warning   string            `json:"warning,omitempty"`    // the system's: android-private-dns, android-other-vpn
	Signin    *time.Time        `json:"signin_until,omitempty"`
	Blocking  BlockingStatus    `json:"blocking"`
	Version   string            `json:"version,omitempty"` // offlokd's
	Platform  string            `json:"platform"`          // the window leaves out what a platform does not have
	Update    UpdateStatus      `json:"update"`
	Backend   string            `json:"backend"`
	Unbound   string            `json:"unbound"`
	Network   sysdns.Network    `json:"network"`
	Settings  settings.Settings `json:"settings"`
	Since     time.Time         `json:"since"`
	CheckedAt time.Time         `json:"checked_at"`
}

// DefaultRootServers are the root servers on port 53.
func DefaultRootServers() []netip.AddrPort {
	out := make([]netip.AddrPort, len(root.Servers))
	for i, a := range root.Servers {
		out[i] = netip.AddrPortFrom(a, 53)
	}
	return out
}

func (d *Daemon) keysDir() string { return filepath.Join(d.Paths.Unbound, "keys") }

// controlDir holds the keys of Unbound's remote control, which root (SYSTEM) and Unbound alone may read.
func (d *Daemon) controlDir() string { return filepath.Join(d.Paths.Unbound, "control") }
func (d *Daemon) confPath() string   { return filepath.Join(d.Paths.Unbound, "unbound.conf") }

// addr is the front's IPv4 address: what the system asks, what the self-test asks.
func (d *Daemon) addr() netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), d.Port)
}

func (d *Daemon) unboundAddr() netip.AddrPort {
	port := d.ubPort
	if port == 0 {
		port = d.UnboundPort
	}
	return netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
}

// pickUnboundPort returns the first of Unbound's ports free for both UDP and TCP, the usual one first; none free,
// the usual one, which runUnbound then reports as taken.
func (d *Daemon) pickUnboundPort() uint16 {
	lo := netip.MustParseAddr("127.0.0.1")
	for _, p := range append([]uint16{d.UnboundPort}, d.UnboundSpare...) {
		if portFree([]netip.Addr{lo}, p) != nil {
			continue
		}
		l, err := net.Listen("tcp", netip.AddrPortFrom(lo, p).String())
		if err != nil {
			continue
		}
		l.Close()
		if p != d.UnboundPort {
			d.Log.Printf("unbound: port %d is taken or reserved, using %d", d.UnboundPort, p)
		}
		return p
	}
	return d.UnboundPort
}

// Init loads the settings and prepares Unbound's directories and trust anchor.
func (d *Daemon) Init() error {
	s, err := settings.Load(d.Paths.Settings)
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if err != nil && (errors.As(err, &syntax) || errors.As(err, &typ)) {
		// Damaged settings (a power cut while they were written, an edit by hand) must not keep OffLok from
		// starting at every boot: they are set aside, for whoever wants to look, and OffLok starts from the defaults.
		bad := d.Paths.Settings + ".bad"
		if rerr := os.Rename(d.Paths.Settings, bad); rerr != nil {
			return fmt.Errorf("%w; setting them aside: %v", err, rerr)
		}
		d.Log.Printf("settings: %v: set aside as %s, OffLok starts from the defaults", err, bad)
		s, err = settings.Default(), nil
	}
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.settings = s
	d.status = Status{State: Starting, Backend: d.Backend.Name(), Settings: s, Since: time.Now()}
	d.wake, d.listWake, d.updateWake = make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	d.trusted = blocklist.NewSet(slices.Clone(s.Trusted))
	d.mu.Unlock()
	if d.Engine != nil {
		d.status.Unbound = d.UnboundVersion
	} else if v, err := unbound.Version(d.UnboundBin); err == nil {
		d.status.Unbound = v
	}
	if err := os.MkdirAll(d.Paths.State, 0o755); err != nil {
		return err
	}
	// The configuration stays root's; only the keys directory belongs to Unbound, which rewrites the trust
	// anchor there on key rollovers.
	if err := os.MkdirAll(d.keysDir(), 0o755); err != nil {
		return err
	}
	anchor := filepath.Join(d.keysDir(), "root.key")
	if _, err := os.Stat(anchor); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(anchor, []byte(root.TrustAnchors), 0o644); err != nil {
			return err
		}
	}
	if d.UnboundUser != "" {
		u, err := user.Lookup(d.UnboundUser)
		if err != nil {
			return fmt.Errorf("unbound's account: %w", err)
		}
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		for _, p := range []string{d.keysDir(), anchor} {
			if err := os.Chown(p, uid, gid); err != nil {
				return err
			}
		}
	}
	if l, ok := d.Backend.(sysdns.Logger); ok {
		l.SetLog(func(line string) { d.Log.Print(line) })
	}
	if d.Engine == nil {
		d.initControl()
	}
	return nil
}

// initControl prepares the keys of Unbound's remote control. Without them, Unbound runs as before 0.6.8: each new
// configuration empties its cache, and on Windows restarts it.
func (d *Daemon) initControl() {
	dir := d.controlDir()
	if err := unbound.PrepareControlDir(dir); err != nil {
		d.Log.Printf("unbound's remote control: %v; it runs without", err)
		return
	}
	cfg, err := unbound.ControlKeys(dir)
	if err != nil {
		d.Log.Printf("unbound's remote control: its keys: %v; it runs without", err)
		return
	}
	d.control = cfg
}

// pickControlPort returns a free port for Unbound's remote control, next to its DNS port; 0: none, it stays closed.
func (d *Daemon) pickControlPort() uint16 {
	if d.control == nil {
		return 0
	}
	candidates := []uint16{d.ubPort + 1}
	for _, p := range append([]uint16{d.UnboundPort}, d.UnboundSpare...) {
		candidates = append(candidates, p+1)
	}
	for _, p := range candidates {
		if p != 0 && p != d.ubPort && unbound.ControlPortFree(p) {
			return p
		}
	}
	return 0
}

func (d *Daemon) controlClient() *unbound.Control {
	return &unbound.Control{Addr: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), d.ctlPort), TLS: d.control}
}

// Run drives OffLok until ctx ends, then gives the system DNS back and stops Unbound.
func (d *Daemon) Run(ctx context.Context) {
	every := d.Tick
	if every == 0 {
		every = tick
	}
	t := time.NewTicker(every)
	defer t.Stop()
	defer d.turnOff()
	d.netAt = time.Now()
	if d.Lists != nil {
		go d.listsLoop(ctx)
	}
	if d.Updater != nil {
		go d.updatesLoop(ctx)
	}
	for {
		d.step(ctx)
		var exited <-chan struct{}
		if d.ub != nil {
			exited = d.ub.Exited()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.wake:
		case <-exited:
		}
	}
}

// Wake makes the loop look at the network at once: the system told of a change (Android's app does).
func (d *Daemon) Wake() { d.poke() }

func (d *Daemon) poke() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Status returns the current status.
func (d *Daemon) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.status
	s.Settings = d.settings.Clone()
	s.Version, s.Update, s.Platform = d.Version, d.upd, runtime.GOOS
	s.Blocking.Categories = blocklist.Categories
	if w, ok := d.Backend.(sysdns.Warner); ok {
		s.Warning = w.Warning()
	}
	if !s.Settings.Updates && s.Update.State == "" {
		s.Update = UpdateStatus{} // turned off: nothing to show
	}
	if time.Now().Before(d.signin) {
		until := d.signin
		s.Signin = &until
	}
	if time.Now().Before(d.pause) {
		until := d.pause
		s.Blocking.PausedUntil = &until
	}
	if d.Lists != nil {
		s.Blocking.Lists = d.Lists.Info(selection(d.settings))
	}
	return s
}

// Signin lets the network's DNS through for a few minutes in strict mode, to sign in to a captive portal.
func (d *Daemon) Signin() error {
	d.mu.Lock()
	if !d.settings.Strict {
		d.mu.Unlock()
		return errors.New("only strict mode keeps the network's DNS out")
	}
	d.signin, d.changed = time.Now().Add(signinFor), true
	d.mu.Unlock()
	d.Log.Print("strict mode: the network's DNS let through for 5 minutes")
	d.poke()
	return nil
}

func (d *Daemon) signinActive() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Before(d.signin)
}

// currentSettings returns the settings, and whether they changed since the last call.
func (d *Daemon) currentSettings() (settings.Settings, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := d.changed
	d.changed = false
	return d.settings.Clone(), changed
}

// Update changes the settings, saves them and lets the loop act on them.
func (d *Daemon) Update(change func(*settings.Settings) error) error {
	d.mu.Lock()
	s := d.settings.Clone()
	if err := change(&s); err != nil {
		d.mu.Unlock()
		return err
	}
	if err := settings.Save(d.Paths.Settings, s); err != nil {
		d.mu.Unlock()
		return err
	}
	d.settings, d.changed = s, true
	d.trusted = blocklist.NewSet(slices.Clone(s.Trusted))
	d.mu.Unlock()
	d.poke()
	for _, c := range []chan struct{}{d.listWake, d.updateWake} {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	return nil
}

func (d *Daemon) setStatus(state State, errMsg, errCode string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := d.status.State != state || d.status.ErrorCode != errCode
	if d.status.State != state {
		d.status.Since = time.Now()
		d.Log.Printf("state: %s", state)
	}
	d.status.State, d.status.Error, d.status.ErrorCode = state, errMsg, errCode
	d.status.Network = d.network
	d.status.CheckedAt = time.Now()
	if changed && d.Changed != nil {
		go func() { d.Changed(d.Status()) }()
	}
}

func (d *Daemon) step(ctx context.Context) {
	s, changed := d.currentSettings()
	if changed {
		d.retryAt, d.nextProbe, d.retest = time.Time{}, time.Time{}, true
	}
	if !s.Enabled {
		d.turnOff()
		d.setStatus(Off, "", "")
		return
	}
	snap := netinfo.Read()
	if time.Now().Before(d.retryAt) {
		if d.fingerprint(snap) == d.netPrint {
			return
		}
		d.retryAt = time.Time{} // a new network: what failed may have been the old one
	}
	if d.ub != nil && !d.ub.Running() {
		d.Log.Print("unbound stopped unexpectedly")
		_ = d.ub.Stop(0) // what it leaves behind: libunbound's sockets
		d.ub, d.conf = nil, nil
	}
	d.observe(ctx, s, snap)
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var dec decision
		if dec, err = d.converge(ctx, s); err == nil {
			d.setStatus(dec.state, "", "")
			d.lastState = dec.state
			if d.failures > 0 && time.Since(d.failedAt) > failDecay {
				d.failures = 0
			}
			if dec.state == Direct {
				d.refreshDoT(ctx, s)
			}
			// Unbound validates its answers in these states: what it says of the network's domains holds.
			if (dec.state == Direct || dec.state == FallbackDoT) && d.checkZones(ctx) {
				d.poke()
			}
			return
		}
		if !d.rootOK {
			break
		}
		// The root answered the last probe but recursion fails now: try again as if it were out of reach.
		d.rootOK, d.rootFails = false, 2
		d.dotOK = d.checkDoT(ctx, s)
	}
	var ce *codedError
	if errors.As(err, &ce) && ce.code == "self-test" && time.Since(d.netAt) < settleGrace {
		if d.Debug {
			d.Log.Printf("debug: %v, on a network that just changed: tried again", err)
		}
		return
	}
	d.fail(s, err)
}

func (d *Daemon) fingerprint(snap netinfo.Snapshot) string {
	if f, ok := d.Backend.(sysdns.Fingerprinter); ok {
		return f.Fingerprint()
	}
	return snap.Fingerprint
}

// observe reads the network and probes the root (and the personal DoT resolver) when due.
func (d *Daemon) observe(ctx context.Context, s settings.Settings, snap netinfo.Snapshot) {
	fp := d.fingerprint(snap)
	d.loopback = snap.Loopback
	d.sysDue = true
	if p, ok := d.Backend.(sysdns.Paced); ok && fp == d.netPrint && time.Since(d.sysRead) < p.CheckEvery() {
		d.sysDue = false
	}
	network := d.network
	if d.sysDue {
		d.sysRead = time.Now()
		n, err := d.Backend.Network()
		if err != nil {
			d.Log.Printf("read the network's DNS: %v", err)
		} else {
			network = usable(n)
		}
	}
	ipv6 := netinfo.HasIPv6Route()
	changed := fp != d.netPrint || !network.Equal(d.network) || ipv6 != d.ipv6
	d.netPrint, d.network, d.ipv6 = fp, network, ipv6
	now := time.Now()
	if changed {
		d.netAt, d.retest = now, true
	}
	if !changed && now.Before(d.nextProbe) {
		return
	}
	ok := probe.RootReachable(ctx, d.rootServers())
	if d.Debug {
		d.Log.Printf("debug: root reachable=%v, ipv6=%v, network changed=%v, network=%v", ok, ipv6, changed, network)
	}
	switch {
	case ok:
		d.rootOK, d.rootFails = true, 0
	case changed: // a new network: its first answer counts
		d.rootOK, d.rootFails = false, d.rootFails+1
	default: // one lost answer is not an outage
		d.rootFails++
		if d.rootFails >= 2 {
			d.rootOK = false
		}
	}
	d.dotOK = !d.rootOK && d.checkDoT(ctx, s)
	// A lost answer is checked again soon, so that an outage on the same network is confirmed within seconds.
	if ok {
		d.nextProbe = now.Add(probeDirect)
	} else {
		d.nextProbe = now.Add(probeFallback)
	}
}

// rootServers are the root servers over the address families Unbound uses.
func (d *Daemon) rootServers() []netip.AddrPort {
	var out []netip.AddrPort
	for _, s := range d.RootServers {
		if s.Addr().Is4() || d.ipv6 {
			out = append(out, s)
		}
	}
	return out
}

func (d *Daemon) checkDoT(ctx context.Context, s settings.Settings) bool {
	if s.DoT == nil {
		return false
	}
	for _, a := range s.DoT.Addrs {
		if probe.TLS(ctx, netip.AddrPortFrom(a, s.DoT.Port), s.DoT.Name) == nil {
			return true
		}
	}
	return false
}

// converge makes Unbound and the system DNS match the current situation.
func (d *Daemon) converge(ctx context.Context, s settings.Settings) (decision, error) {
	dec := decide(situation{settings: s, rootOK: d.rootOK, dotOK: d.dotOK, signin: d.signinActive(), network: d.network})
	listen := d.loopback
	if len(listen) == 0 {
		listen = netinfo.Loopback()
	}
	if d.ub == nil {
		d.ubPort = d.pickUnboundPort()
		d.ctlPort = d.pickControlPort()
	}
	cfg := unbound.Config{
		Listen:          []netip.Addr{d.unboundAddr().Addr()},
		Port:            d.unboundAddr().Port(),
		Username:        d.UnboundUser,
		Directory:       d.keysDir(),
		TrustAnchorFile: filepath.Join(d.keysDir(), "root.key"),
		CABundle:        d.CABundle,
		Windows:         runtime.GOOS == "windows",
		IPv6:            d.ipv6,
		Mode:            dec.mode,
		Forwarders:      dec.forwarders,
		NetworkDNS:      d.network.Servers,
		LocalZones:      append(unbound.PrivateZones(), d.localDomains(dec.mode)...),
	}
	if d.ctlPort != 0 {
		cfg.ControlPort, cfg.ControlDir = d.ctlPort, d.controlDir()
	}
	conf, err := unbound.Render(cfg)
	if err != nil {
		return dec, coded("config", fmt.Errorf("unbound configuration: %w", err))
	}
	err = d.runUnbound(ctx, conf, cfg)
	if errors.Is(err, errControlFailed) {
		cfg.ControlPort, cfg.ControlDir = 0, ""
		if conf, err = unbound.Render(cfg); err == nil {
			err = d.runUnbound(ctx, conf, cfg)
		}
	}
	if err != nil {
		return dec, err
	}
	if err := d.runFront(listen); err != nil {
		return dec, err
	}
	due := d.retest || dec.state != d.lastState || time.Since(d.testedAt) >= selfTestEvery
	if dec.state != Offline && dec.state != StrictBlocked && due {
		if err := d.selfTest(ctx, dec.mode != unbound.ForwardNetwork); err != nil {
			d.retest = true
			return dec, coded("self-test", fmt.Errorf("self-test (%s): %w", dec.state, err))
		}
		d.testedAt, d.retest = time.Now(), false
	}
	if !d.applied {
		d.Log.Printf("pointing the system DNS (%s) at %v", d.Backend.Name(), listen)
	}
	if !d.applied || d.sysDue {
		if ok, err := d.Backend.Applied(listen); err == nil && ok && d.applied {
			return dec, nil
		}
		if err := d.Backend.Apply(listen); err != nil {
			return dec, coded("system-dns", fmt.Errorf("set the system DNS: %w", err))
		}
		d.applied = true
	}
	return dec, nil
}

// errControlFailed: Unbound did not come up with its remote control open (its port taken, a security policy that
// refuses it, keys it cannot read): converge starts it again without, for as long as offlokd runs.
var errControlFailed = errors.New("unbound did not start with its remote control")

// runUnbound starts Unbound, or has it take its new configuration: in place, its cache kept, through its remote
// control; with a plain reload or a restart, its cache emptied, without it.
func (d *Daemon) runUnbound(ctx context.Context, conf []byte, cfg unbound.Config) error {
	if d.ub != nil && bytes.Equal(conf, d.conf) {
		d.pending = nil // the network came back to what Unbound runs with
		return nil
	}
	d.retest = true
	if err := os.WriteFile(d.confPath(), conf, 0o644); err != nil {
		return coded("config", err)
	}
	if d.ub == nil {
		return d.startUnbound(ctx, conf, cfg)
	}
	// The network's DNS gives answers Unbound does not check (permissive mode): they go with that mode.
	leavingNetwork := d.mode == unbound.ForwardNetwork && cfg.Mode != unbound.ForwardNetwork
	kept := false
	err := unbound.ErrNoReload
	if c, ok := d.ub.(unbound.Controlled); ok && !leavingNetwork {
		if err = c.ReloadKeepCache(); err == nil {
			kept = true
		}
	}
	if errors.Is(err, unbound.ErrNoReload) {
		err = d.ub.Reload()
	}
	switch {
	case errors.Is(err, unbound.ErrNoReload):
		// A restart. When only the network's DNS changed, it waits for the network to settle, the running Unbound
		// answering meanwhile. A new mode restarts it at once: the running one is what just failed (recursion on a
		// poor Wi-Fi), and the self-test of the new mode would ask it.
		if cfg.Mode == d.mode {
			if !bytes.Equal(conf, d.pending) {
				d.pending, d.pendingAt = conf, time.Now()
			}
			if d.ub.Running() && time.Since(d.pendingAt) < restartSettle {
				return nil
			}
		}
		d.restartUnbound()
		return d.startUnbound(ctx, conf, cfg)
	case err != nil:
		d.Log.Printf("unbound: reload: %v; starting it again", err)
		d.restartUnbound()
		return d.startUnbound(ctx, conf, cfg)
	}
	d.pending = nil
	oldNet, oldZones := d.netDNS, d.zoneSet
	d.running(conf, cfg)
	if err := waitAlive(ctx, d.unboundAddr(), d.ub); err != nil {
		_ = d.ub.Stop(5 * time.Second)
		d.ub, d.conf = nil, nil
		return coded("unbound", err)
	}
	// The cache kept, what the previous network's DNS said of its own names goes: another network may give them
	// other addresses.
	if kept && !slices.Equal(oldNet, cfg.NetworkDNS) {
		d.flushZones(append(slices.Clone(oldZones), d.zoneSet...))
	}
	return nil
}

func (d *Daemon) restartUnbound() {
	d.pending = nil
	_ = d.ub.Stop(5 * time.Second)
	d.ub, d.conf = nil, nil
}

func (d *Daemon) startUnbound(ctx context.Context, conf []byte, cfg unbound.Config) error {
	if err := portFree([]netip.Addr{d.unboundAddr().Addr()}, d.unboundAddr().Port()); err != nil {
		return coded("port-taken", err)
	}
	e := d.newEngine()
	if err := e.Start(); err != nil {
		if cfg.ControlPort != 0 {
			return d.controlFailed(err)
		}
		return coded("unbound", err)
	}
	d.ub = e
	if err := waitAlive(ctx, d.unboundAddr(), d.ub); err != nil {
		_ = d.ub.Stop(5 * time.Second)
		d.ub, d.conf = nil, nil
		if cfg.ControlPort != 0 {
			return d.controlFailed(err)
		}
		return coded("unbound", err)
	}
	if cfg.ControlPort != 0 {
		if _, err := d.controlClient().Do(ctx, "status"); err != nil {
			_ = d.ub.Stop(5 * time.Second)
			d.ub, d.conf = nil, nil
			return d.controlFailed(err)
		}
	}
	d.running(conf, cfg)
	return nil
}

// running records the configuration the running Unbound has.
func (d *Daemon) running(conf []byte, cfg unbound.Config) {
	d.conf, d.mode = conf, cfg.Mode
	d.netDNS, d.zoneSet = slices.Clone(cfg.NetworkDNS), nil
	if len(cfg.NetworkDNS) > 0 { // zones are forwarded only to a network's DNS
		d.zoneSet = slices.Clone(cfg.LocalZones)
	}
}

func (d *Daemon) controlFailed(err error) error {
	d.Log.Printf("unbound did not start with its remote control (%v): it runs without, each new configuration "+
		"emptying its cache", err)
	d.control, d.ctlPort = nil, 0
	return errControlFailed
}

// flushZones empties Unbound's cache of the zones, each once.
func (d *Daemon) flushZones(zones []string) {
	c, ok := d.ub.(unbound.Controlled)
	if !ok {
		return
	}
	done := map[string]bool{}
	for _, z := range zones {
		if done[z] {
			continue
		}
		done[z] = true
		if err := c.FlushZone(z); err != nil {
			d.Log.Printf("unbound: empty the cache of %s: %v", z, err)
			return
		}
	}
}

func (d *Daemon) newEngine() unbound.Engine {
	log := d.unboundLog()
	if d.Engine != nil {
		return d.Engine(d.confPath(), d.unboundAddr(), log)
	}
	p := &unbound.Process{Binary: d.UnboundBin, ConfPath: d.confPath(), Log: log}
	if d.control != nil && d.ctlPort != 0 {
		p.Control = d.controlClient()
	}
	return p
}

func waitAlive(ctx context.Context, addr netip.AddrPort, p unbound.Engine) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := probe.Alive(ctx, addr); err == nil {
			return nil
		} else if time.Now().After(deadline) || !p.Running() {
			return fmt.Errorf("unbound does not answer on %s: %v", addr, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// portFree checks that no other program answers DNS on OffLok's addresses.
func portFree(listen []netip.Addr, port uint16) error {
	for _, a := range listen {
		ap := netip.AddrPortFrom(a, port).String()
		pc, err := net.ListenPacket("udp", ap)
		if err != nil {
			return fmt.Errorf("%s is already used by another program (another resolver, such as unbound.service or dnsmasq?): %v", ap, err)
		}
		pc.Close()
	}
	return nil
}

func (d *Daemon) selfTest(ctx context.Context, requireAD bool) error {
	var err error
	for i := 0; i < 3; i++ {
		if err = probe.Resolver(ctx, d.addr(), requireAD); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}

// fail gives the system DNS back, except in strict mode where the user chose no DNS over the network's, and waits
// before trying again.
func (d *Daemon) fail(s settings.Settings, err error) {
	d.Log.Printf("failure: %v", err)
	msg := err.Error()
	// Restore even when this run applied nothing: a crashed offlokd may have left the system pointing at us.
	if !s.Strict {
		if rerr := d.Backend.Restore(); rerr != nil {
			d.Log.Printf("give the system DNS back: %v", rerr)
			msg += "; giving the system DNS back failed too: " + rerr.Error()
		} else if d.applied {
			d.applied = false
			d.Log.Print("system DNS given back")
		}
	}
	d.failures++
	d.failedAt = time.Now()
	wait := retryAfter[min(d.failures, len(retryAfter))-1]
	d.retryAt = time.Now().Add(wait)
	d.retest = true
	if d.failures > 1 {
		d.Log.Printf("failed %d times in a row: trying again in %v", d.failures, wait)
	}
	code := ""
	var ce *codedError
	if errors.As(err, &ce) {
		code = ce.code
	}
	d.setStatus(Failed, msg, code)
}

// codedError carries a short code the apps translate for people; the message stays for the logs and the CLI.
type codedError struct {
	code string
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }

func coded(code string, err error) error { return &codedError{code: code, err: err} }

// runFront starts the front on the loopback addresses, again when they changed (IPv6 switched on or off).
func (d *Daemon) runFront(listen []netip.Addr) error {
	if d.front != nil && d.front.Running() && slices.Equal(listen, d.listen) && d.front.Upstream == d.unboundAddr() {
		return nil
	}
	if d.front != nil {
		d.serving.Store(nil)
		d.front.Stop()
	}
	d.retest = true
	addrs := make([]netip.AddrPort, len(listen))
	for i, a := range listen {
		addrs[i] = netip.AddrPortFrom(a, d.Port)
	}
	f := &front.Server{Listen: addrs, Upstream: d.unboundAddr(), Blocked: d.blocked}
	if err := f.Start(); err != nil {
		d.front = nil
		return coded("port-taken", fmt.Errorf("%v is already used by another program (another resolver, such as unbound.service or dnsmasq?): %v", addrs, err))
	}
	d.front, d.listen = f, listen
	d.serving.Store(f)
	return nil
}

// Answer answers one query as the front does, for a system that hands its queries over instead of asking on the
// loopback (Android's tunnel): a SERVFAIL while the front is down.
func (d *Daemon) Answer(w dns.ResponseWriter, q *dns.Msg) {
	if f := d.serving.Load(); f != nil {
		f.ServeDNS(w, q)
		return
	}
	r := new(dns.Msg)
	r.SetRcode(q, dns.RcodeServerFailure)
	r.RecursionAvailable = true
	_ = w.WriteMsg(r)
}

// turnOff gives the system DNS back, then stops the front and Unbound. Restoring is idempotent and also undoes
// what a crashed offlokd left behind.
func (d *Daemon) turnOff() {
	if err := d.Backend.Restore(); err != nil {
		d.Log.Printf("give the system DNS back: %v", err)
	} else if d.applied {
		d.applied = false
		d.Log.Print("system DNS given back")
	}
	if d.front != nil {
		d.serving.Store(nil)
		d.front.Stop()
		d.front = nil
	}
	if d.ub != nil {
		_ = d.ub.Stop(5 * time.Second)
		d.ub, d.conf = nil, nil
	}
}

// refreshDoT looks the personal resolver's addresses up again once a day, through OffLok itself.
func (d *Daemon) refreshDoT(ctx context.Context, s settings.Settings) {
	if s.DoT == nil || time.Since(s.DoT.ResolvedAt) < dotRefresh {
		return
	}
	addrs, err := probe.Lookup(ctx, d.addr(), s.DoT.Name)
	if err != nil {
		d.Log.Printf("refresh the personal DNS-over-TLS resolver's addresses: %v", err)
		return
	}
	_ = d.Update(func(n *settings.Settings) error {
		if n.DoT != nil && n.DoT.Name == s.DoT.Name {
			n.DoT.Addrs, n.DoT.ResolvedAt = addrs, time.Now()
		}
		return nil
	})
}

// SetDoT sets the personal DNS-over-TLS resolver after checking that it answers. An empty name removes it.
func (d *Daemon) SetDoT(ctx context.Context, name string, port uint16) error {
	if name == "" {
		return d.Update(func(s *settings.Settings) error { s.DoT = nil; return nil })
	}
	canon, err := unbound.CanonicalName(name)
	if err != nil {
		return err
	}
	name = canon[:len(canon)-1]
	resolvers := []netip.AddrPort{d.addr()}
	for _, a := range d.Status().Network.Servers {
		resolvers = append(resolvers, netip.AddrPortFrom(a, 53))
	}
	var addrs []netip.Addr
	for _, r := range resolvers {
		if addrs, err = probe.Lookup(ctx, r, name); err == nil {
			break
		}
	}
	if len(addrs) == 0 {
		return fmt.Errorf("cannot find the address of %s: %v", name, err)
	}
	var tlsErr error
	for _, a := range addrs {
		if tlsErr = probe.TLS(ctx, netip.AddrPortFrom(a, port), name); tlsErr == nil {
			break
		}
	}
	if tlsErr != nil {
		return fmt.Errorf("%s does not answer DNS-over-TLS on port %d: %v", name, port, tlsErr)
	}
	return d.Update(func(s *settings.Settings) error {
		s.DoT = &settings.DoT{Name: name, Port: port, Addrs: addrs, ResolvedAt: time.Now()}
		return nil
	})
}

// unboundLog writes Unbound's lines to offlokd's log, but the same kind of failure repeated (Unbound on Windows
// says "udp connect failed" for every query while the network is gone, thousands a minute) once a minute at most,
// with how many there were.
func (d *Daemon) unboundLog() func(string) {
	var mu sync.Mutex
	var since time.Time
	var dropped int
	return func(l string) {
		mu.Lock()
		defer mu.Unlock()
		failure := strings.Contains(l, "connect failed")
		if failure && !since.IsZero() && time.Since(since) < time.Minute {
			dropped++
			return
		}
		if dropped > 0 {
			d.Log.Printf("unbound: %d more connection failures since %s", dropped, since.Format("15:04:05"))
			dropped = 0
		}
		d.Log.Print("unbound: " + l)
		if failure {
			since = time.Now()
		}
	}
}
