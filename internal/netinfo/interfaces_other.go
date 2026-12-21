//go:build !windows

package netinfo

import (
	"net"
	"net/netip"
)

func interfaces() []iface {
	list, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []iface
	for _, i := range list {
		it := iface{name: i.Name, up: i.Flags&net.FlagUp != 0, loop: i.Flags&net.FlagLoopback != 0}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				it.addrs = append(it.addrs, p.Addr())
			}
		}
		out = append(out, it)
	}
	return out
}
