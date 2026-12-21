package netinfo

import (
	"errors"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

// interfaces reads every adapter and its unicast addresses in one GetAdaptersAddresses call.
func interfaces() []iface {
	size := uint32(16 << 10)
	for attempt := 0; attempt < 4; attempt++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		flags := uint32(windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return nil
		}
		var out []iface
		for a := first; a != nil; a = a.Next {
			it := iface{
				name: windows.UTF16PtrToString(a.FriendlyName),
				up:   a.OperStatus == windows.IfOperStatusUp,
				loop: a.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK,
			}
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				if addr, ok := sockaddrAddr(u.Address); ok {
					it.addrs = append(it.addrs, addr)
				}
			}
			out = append(out, it)
		}
		return out
	}
	return nil
}

func sockaddrAddr(sa windows.SocketAddress) (netip.Addr, bool) {
	if sa.Sockaddr == nil {
		return netip.Addr{}, false
	}
	switch sa.Sockaddr.Addr.Family {
	case windows.AF_INET:
		p := (*windows.RawSockaddrInet4)(unsafe.Pointer(sa.Sockaddr))
		return netip.AddrFrom4(p.Addr), true
	case windows.AF_INET6:
		p := (*windows.RawSockaddrInet6)(unsafe.Pointer(sa.Sockaddr))
		return netip.AddrFrom16(p.Addr), true
	}
	return netip.Addr{}, false
}
