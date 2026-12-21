package sysdns

import (
	"net/netip"
	"testing"
)

func TestSavedServers(t *testing.T) {
	for in, want := range map[string]string{
		"":                               "",
		"127.0.0.1":                      "",
		"::1":                            "",
		"127.0.0.1,192.168.1.1":          "192.168.1.1",
		"192.168.1.1 9.9.9.9":            "192.168.1.1,9.9.9.9",
		"fe80::1,2001:db8::53":           "2001:db8::53",
		"fe80::1%12":                     "",
		"0.0.0.0,not-an-address,1.1.1.1": "1.1.1.1",
	} {
		if got := savedServers(in); got != want {
			t.Errorf("savedServers(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOnNetwork(t *testing.T) {
	for addr, want := range map[string]bool{"192.168.1.254": true, "10.0.0.53": true, "fd00::53": true,
		"100.100.100.100": true, "9.9.9.9": false, "2620:fe::fe": false, "1.1.1.1": false} {
		if got := onNetwork(netip.MustParseAddr(addr)); got != want {
			t.Errorf("onNetwork(%s) = %v", addr, got)
		}
	}
}

// What someone sets on an interface while OffLok runs becomes its original; OffLok's own setting never does.
func TestCurrentOriginal(t *testing.T) {
	quad := ifaceDNS{V4: "9.9.9.9", V6: "2620:fe::fe"}
	for _, tc := range []struct {
		name       string
		orig       ifaceDNS
		known      bool
		cur4, cur6 string
		want       ifaceDNS
		changed    bool
	}{
		{"first seen", ifaceDNS{}, false, "9.9.9.9", "2620:fe::fe", quad, true},
		{"first seen, pointing at OffLok (a crash)", ifaceDNS{}, false, "127.0.0.1", "::1", ifaceDNS{}, true},
		{"still OffLok's", quad, true, "127.0.0.1", "::1", quad, false},
		{"set back to automatic by hand", quad, true, "", "", ifaceDNS{}, true},
		{"another resolver by hand, IPv4 only", quad, true, "192.168.1.254", "::1", ifaceDNS{V4: "192.168.1.254", V6: "2620:fe::fe"}, true},
		{"OffLok's restore, then its own again", quad, true, "9.9.9.9", "2620:fe::fe", quad, false},
	} {
		got, changed := current(tc.orig, tc.known, tc.cur4, tc.cur6, "127.0.0.1", "::1")
		if got != tc.want || changed != tc.changed {
			t.Errorf("%s: %+v %v, want %+v %v", tc.name, got, changed, tc.want, tc.changed)
		}
	}
}
