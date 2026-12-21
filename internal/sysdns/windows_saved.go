package sysdns

import (
	"net/netip"
	"strings"
)

// The original static servers of one interface; "" means automatic (DHCP, router advertisements).
type ifaceDNS struct {
	V4 string `json:"v4"`
	V6 string `json:"v6"`
}

// savedServers keeps, of an interface's DNS list, only what can be its own: never a loopback address (OffLok's
// own, which a failed restore, a crash or a deleted state file leaves on the interface, and which would then be
// given back as the original), never a link-local address (Windows lists the router's fe80:: without the zone
// Unbound would need), never what does not parse. An empty result means automatic (DHCP, router advertisements).
func savedServers(servers string) string {
	var kept []string
	for _, f := range strings.FieldsFunc(servers, func(r rune) bool { return r == ',' || r == ' ' }) {
		a, err := netip.ParseAddr(f)
		if err != nil || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() {
			continue
		}
		kept = append(kept, a.String())
	}
	return strings.Join(kept, ",")
}

// onNetwork reports whether a server set by hand belongs to the network: a private, unique local or shared
// (100.64.0.0/10, Tailscale's 100.100.100.100) address, such as a Pi-hole or a VPN's resolver.
func onNetwork(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLinkLocalUnicast() || cgnat.Contains(a)
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// current returns what an interface's original DNS is now, and whether that changed: an interface seen for the
// first time keeps what it has; one OffLok points at already keeps its original; one someone else set since (by
// hand, a VPN client) takes that as its new original, so that turning OffLok off gives back what they chose. An
// interface where only one family points at OffLok had the other changed: "" (automatic) there is a choice too.
func current(orig ifaceDNS, known bool, cur4, cur6, ours4, ours6 string) (ifaceDNS, bool) {
	if !known {
		return ifaceDNS{V4: savedServers(cur4), V6: savedServers(cur6)}, true
	}
	now := orig
	if norm(cur4) != ours4 {
		now.V4 = savedServers(cur4)
	}
	if ours6 != "" && norm(cur6) != ours6 {
		now.V6 = savedServers(cur6)
	}
	return now, now != orig
}

func norm(servers string) string {
	return strings.Join(strings.FieldsFunc(servers, func(r rune) bool { return r == ',' || r == ' ' }), ",")
}

// describe tells an interface's DNS in the log.
func describe(d ifaceDNS) string {
	var parts []string
	for _, s := range []string{d.V4, d.V6} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return "automatic (DHCP)"
	}
	return strings.Join(parts, ",")
}
