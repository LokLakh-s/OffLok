// Package sysdns points the operating system's resolver at OffLok, and puts it back exactly as it was.
package sysdns

import (
	"bufio"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Network is what the network (DHCP, router advertisements, a VPN) provides for DNS.
type Network struct {
	Servers []netip.Addr `json:"servers"`
	Domains []string     `json:"domains"` // search and routing domains
	// Manual are public servers someone set by hand on an interface before OffLok (Windows): a fallback when the
	// root is out of reach, as without OffLok, but never asked for the network's own names (.lan, the reverse of
	// 192.168...), which only the network's DNS knows and which a public resolver has no business hearing.
	Manual []netip.Addr `json:"manual,omitempty"`
}

// Equal reports whether n and o list the same servers and domains in the same order.
func (n Network) Equal(o Network) bool {
	return slices.Equal(n.Servers, o.Servers) && slices.Equal(n.Domains, o.Domains) && slices.Equal(n.Manual, o.Manual)
}

// Fallback lists every server Unbound may forward to when the root is out of reach: the network's, then those set
// by hand.
func (n Network) Fallback() []netip.Addr {
	return append(slices.Clone(n.Servers), n.Manual...)
}

// Backend is one way of setting the system DNS.
type Backend interface {
	Name() string
	// Apply points the system at servers, OffLok's loopback addresses, saving the original settings first.
	Apply(servers []netip.Addr) error
	// Applied reports whether the system still points at servers only.
	Applied(servers []netip.Addr) (bool, error)
	// Restore puts back the settings saved by Apply. It does nothing when nothing was applied.
	Restore() error
	// Network returns the DNS servers and domains the network provides, never OffLok's own addresses.
	Network() (Network, error)
}

// Fingerprinter is a backend that knows a new network better than the interfaces tell it: Android's app sandbox
// hides them, and its app hears of every network change.
type Fingerprinter interface {
	Fingerprint() string
}

// Warner is a backend with something to tell in the window: on Android, a Private DNS hostname that sends every
// query around OffLok, or another VPN app that took OffLok's place.
type Warner interface {
	Warning() string
}

// Paced is a backend whose reads cost more than offlokd's tick is worth (macOS runs networksetup and scutil, a
// process each): offlokd reads the network and checks its setting again only that often, or at once when the
// machine's interfaces change.
type Paced interface {
	CheckEvery() time.Duration
}

// Logger is a backend with things to tell in offlokd's log (Windows: a DNS someone changed while OffLok ran).
type Logger interface {
	SetLog(func(string))
}

// Flusher is a backend whose resolver keeps a cache of its own (systemd-resolved): emptied when the blocking
// changes, so that a site just trusted answers at once.
type Flusher interface {
	FlushCaches() error
}

// ParseResolvConf reads the nameserver and search lines of a resolv.conf.
func ParseResolvConf(content string) Network {
	var n Network
	s := bufio.NewScanner(strings.NewReader(content))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) < 2 || strings.HasPrefix(f[0], "#") || strings.HasPrefix(f[0], ";") {
			continue
		}
		switch f[0] {
		case "nameserver":
			// A zone suffix (fe80::1%eth0) is valid in resolv.conf; netip keeps it.
			if a, err := netip.ParseAddr(f[1]); err == nil {
				n.Servers = append(n.Servers, a)
			}
		case "search", "domain":
			n.Domains = nil
			for _, d := range f[1:] {
				if d != "." {
					n.Domains = append(n.Domains, d)
				}
			}
		}
	}
	return n
}

// WithoutLoopback drops loopback servers: they are OffLok itself or another local resolver, never the network's.
func (n Network) WithoutLoopback() Network {
	keep := func(list []netip.Addr) []netip.Addr {
		var out []netip.Addr
		for _, a := range list {
			if !a.IsLoopback() && !a.IsUnspecified() {
				out = append(out, a)
			}
		}
		return out
	}
	return Network{Servers: keep(n.Servers), Domains: n.Domains, Manual: keep(n.Manual)}
}
