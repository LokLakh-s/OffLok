package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/loklakh-s/offlok/internal/settings"
	"github.com/loklakh-s/offlok/internal/sysdns"

	"github.com/loklakh-s/offlok/internal/unbound"
)

// noReload plays Unbound where it cannot reload (Windows).
type noReload struct{ stops int }

func (e *noReload) Start() error             { return nil }
func (e *noReload) Reload() error            { return unbound.ErrNoReload }
func (e *noReload) Running() bool            { return e.stops == 0 }
func (e *noReload) Exited() <-chan struct{}  { return nil }
func (e *noReload) Stop(time.Duration) error { e.stops++; return nil }

// A network that changes several times in a row restarts Unbound once it has settled, never in between.
func TestRestartWaitsForTheNetworkToSettle(t *testing.T) {
	e := &noReload{}
	d := &Daemon{ub: e, conf: []byte("a"), UnboundPort: 1, Log: log.New(io.Discard, "", 0)}
	d.Paths.Unbound = t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, conf := range []string{"b", "c", "c", "a", "c"} {
		if err := d.runUnbound(ctx, []byte(conf), unbound.Config{}); err != nil || e.stops != 0 {
			t.Fatalf("%s: restarted at once (stops %d, %v)", conf, e.stops, err)
		}
	}
	d.pendingAt = time.Now().Add(-restartSettle)
	_ = d.runUnbound(ctx, []byte("c"), unbound.Config{}) // the restart itself fails here: no Unbound answers
	if e.stops != 1 {
		t.Fatalf("a settled configuration must restart Unbound once, stops %d", e.stops)
	}
}

// A new mode restarts Unbound at once: the running one is what just failed, and the new mode's self-test would ask
// it (0.6.7 and before: OffLok gave the DNS back to Windows every minute on a poor Wi-Fi).
func TestNewModeRestartsAtOnce(t *testing.T) {
	e := &noReload{}
	d := &Daemon{ub: e, conf: []byte("a"), mode: unbound.Recursive, UnboundPort: 1, Log: log.New(io.Discard, "", 0)}
	d.Paths.Unbound = t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = d.runUnbound(ctx, []byte("b"), unbound.Config{Mode: unbound.ForwardNetwork})
	if e.stops != 1 {
		t.Fatalf("the fallback must restart Unbound at once, stops %d", e.stops)
	}
}

// controlled plays Unbound with its remote control: reloads in place, the cache kept.
type controlled struct {
	reloads, kept int
	flushed       []string
	noKeep        bool // an Unbound before 1.17.1
}

func (e *controlled) Start() error            { return nil }
func (e *controlled) Running() bool           { return true }
func (e *controlled) Exited() <-chan struct{} { return nil }
func (e *controlled) Stop(time.Duration) error {
	panic("an Unbound with its remote control is never restarted for a new configuration")
}
func (e *controlled) Reload() error { e.reloads++; return nil }
func (e *controlled) ReloadKeepCache() error {
	if e.noKeep {
		return unbound.ErrNoReload
	}
	e.kept++
	return nil
}
func (e *controlled) FlushZone(z string) error { e.flushed = append(e.flushed, z); return nil }

func TestControlledReloadsKeepTheCache(t *testing.T) {
	addr := aliveResolver(t)
	box := []netip.Addr{netip.MustParseAddr("192.168.1.254")}
	repeater := []netip.Addr{netip.MustParseAddr("192.168.1.1")}
	e := &controlled{}
	d := &Daemon{ub: e, conf: []byte("a"), mode: unbound.Recursive, netDNS: box, zoneSet: []string{"lan."},
		ubPort: addr.Port(), Log: log.New(io.Discard, "", 0)}
	d.Paths.Unbound = t.TempDir()
	ctx := context.Background()
	steps := []struct {
		conf    string
		cfg     unbound.Config
		kept    int
		reloads int
		flushed string
	}{
		{"b", unbound.Config{Mode: unbound.ForwardNetwork, NetworkDNS: box, LocalZones: []string{"lan."}}, 1, 0, ""},
		{"c", unbound.Config{Mode: unbound.ForwardNetwork, NetworkDNS: repeater, LocalZones: []string{"lan.", "home."}}, 2, 0, "lan.,home."},
		// Back from the network's DNS, whose answers Unbound did not check: the cache goes.
		{"d", unbound.Config{Mode: unbound.Recursive, NetworkDNS: repeater, LocalZones: []string{"lan.", "home."}}, 2, 1, "lan.,home."},
		{"e", unbound.Config{Mode: unbound.ForwardTLS, NetworkDNS: repeater, LocalZones: []string{"lan.", "home."}}, 3, 1, "lan.,home."},
	}
	for _, st := range steps {
		if err := d.runUnbound(ctx, []byte(st.conf), st.cfg); err != nil {
			t.Fatalf("%s: %v", st.conf, err)
		}
		if e.kept != st.kept || e.reloads != st.reloads || strings.Join(e.flushed, ",") != st.flushed {
			t.Fatalf("%s: kept %d reloads %d flushed %v", st.conf, e.kept, e.reloads, e.flushed)
		}
	}
	// An Unbound too old to keep its cache reloads, emptying it.
	e.noKeep = true
	if err := d.runUnbound(ctx, []byte("f"), unbound.Config{Mode: unbound.Recursive}); err != nil || e.reloads != 2 {
		t.Fatalf("old Unbound: reloads %d, %v", e.reloads, err)
	}
}

// Failures in a row wait longer and longer before OffLok takes the DNS again; old ones no longer count.
func TestFailuresWaitLonger(t *testing.T) {
	d := testDaemon(t)
	d.Backend = &fakeBackend{}
	var waits []time.Duration
	for range 5 {
		before := time.Now()
		d.fail(settings.Default(), errors.New("broken"))
		waits = append(waits, d.retryAt.Sub(before).Round(time.Minute))
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits %v, want %v", waits, want)
	}
}

// Unbound's "connect failed" storm (no network, on Windows) is folded into one line a minute, with a count.
func TestUnboundLogFoldsConnectFailures(t *testing.T) {
	var out strings.Builder
	d := &Daemon{Log: log.New(&out, "", 0)}
	l := d.unboundLog()
	for range 500 {
		l("error: udp connect failed: No error for 192.0.2.1 port 53")
	}
	l("info: start of service")
	got := out.String()
	if strings.Count(got, "connect failed") != 1 || !strings.Contains(got, "499 more connection failures") ||
		!strings.Contains(got, "start of service") {
		t.Fatalf("folded log:\n%s", got)
	}
}

// aliveResolver answers what waitAlive asks, on 127.0.0.1.
func aliveResolver(t *testing.T) netip.AddrPort {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		r := new(dns.Msg)
		r.SetReply(q)
		_ = w.WriteMsg(r)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return netip.MustParseAddrPort(pc.LocalAddr().String())
}

// fakeBackend is a system DNS that takes everything.
type fakeBackend struct{ restores int }

func (*fakeBackend) Name() string                       { return "fake" }
func (*fakeBackend) Apply([]netip.Addr) error           { return nil }
func (*fakeBackend) Applied([]netip.Addr) (bool, error) { return true, nil }
func (b *fakeBackend) Restore() error                   { b.restores++; return nil }
func (*fakeBackend) Network() (sysdns.Network, error)   { return sysdns.Network{}, nil }

// Damaged settings are set aside: OffLok starts from the defaults rather than not at all.
func TestDamagedSettingsSetAside(t *testing.T) {
	dir := t.TempDir()
	d := &Daemon{Paths: Paths{Settings: filepath.Join(dir, "settings.json"), State: dir, Unbound: filepath.Join(dir, "unbound")},
		Backend: &fakeBackend{}, Log: log.New(io.Discard, "", 0), Engine: func(string, netip.AddrPort, func(string)) unbound.Engine { return nil }}
	if err := os.WriteFile(d.Paths.Settings, []byte(`{"enabled": tr`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Init(); err != nil {
		t.Fatal(err)
	}
	if !d.Status().Settings.Enabled {
		t.Fatal("not the defaults")
	}
	if _, err := os.Stat(d.Paths.Settings + ".bad"); err != nil {
		t.Fatal("the damaged settings must be kept aside")
	}
}
