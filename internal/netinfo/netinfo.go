// Package netinfo reads the machine's network interfaces.
package netinfo

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

type iface struct {
	name  string
	up    bool
	loop  bool
	addrs []netip.Addr
}

// Snapshot is what offlokd reads of the interfaces at each look, in one pass over them.
type Snapshot struct {
	Fingerprint string       // see Fingerprint
	Loopback    []netip.Addr // see Loopback
}

// Read reads the interfaces once for both the fingerprint and the loopback addresses. On Windows that is one
// system call: Go's net.Interfaces then Addrs per interface asks Windows for every adapter's details again for each
// interface, some twenty times a look on a machine with Hyper-V, WSL and VPN adapters.
func Read() Snapshot {
	list := interfaces()
	return Snapshot{Fingerprint: fingerprint(list), Loopback: loopback(list)}
}

// Loopback returns the addresses OffLok listens on: 127.0.0.1, and ::1 when IPv6 is enabled on the loopback.
func Loopback() []netip.Addr { return loopback(interfaces()) }

func loopback(list []iface) []netip.Addr {
	out := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	for _, i := range list {
		if i.loop && slices.Contains(i.addrs, netip.IPv6Loopback()) {
			return append(out, netip.IPv6Loopback())
		}
	}
	return out
}

// HasIPv6Route reports whether the machine has a route to the IPv6 internet. Connecting a UDP socket sends
// nothing: it only asks the kernel for a route. A unique local address behind NAT66 (Docker does this) counts too,
// so the root probe and Unbound always use the same address families.
func HasIPv6Route() bool {
	c, err := net.Dial("udp6", "[2001:503:ba3e::2:30]:53") // a.root-servers.net
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Fingerprint changes whenever an interface goes up or down or its addresses change: the sign of a new network.
func Fingerprint() string { return fingerprint(interfaces()) }

func fingerprint(list []iface) string {
	var parts []string
	for _, i := range list {
		if !i.up || i.loop {
			continue
		}
		s := make([]string, len(i.addrs))
		for k, a := range i.addrs {
			s[k] = a.String()
		}
		slices.Sort(s)
		parts = append(parts, i.name+"="+strings.Join(s, ","))
	}
	slices.Sort(parts)
	return strings.Join(parts, ";")
}
