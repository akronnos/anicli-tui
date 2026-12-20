package player

import (
	"net"
	"strings"
)

// ShareAddr is an address of this device that other devices may use to
// reach a server listening on every interface ("lan" bind).
type ShareAddr struct {
	IP    string // IPv4 literal
	Iface string // network interface name ("" when unknown)
}

// String is "IP (iface)", or whichever of the two is known.
func (a ShareAddr) String() string {
	switch {
	case a.IP == "":
		return a.Iface
	case a.Iface == "":
		return a.IP
	}
	return a.IP + " (" + a.Iface + ")"
}

// LANAddrs lists the IPv4 addresses of this device's active, non-loopback
// interfaces: the default-route address first (what a "lan" bind shares
// unless told otherwise), then private networks, then the rest (VPNs such as
// Tailscale, public addresses), each group in interface order.
func LANAddrs() []ShareAddr {
	return orderShareAddrs(interfaceIPv4s(), defaultRouteIPv4())
}

// ShareAddrIndex returns the index in addrs of the preferred ip, else of the
// first address on the preferred interface, else -1.
func ShareAddrIndex(addrs []ShareAddr, ip, iface string) int {
	if ip = strings.TrimSpace(ip); ip != "" {
		for i, a := range addrs {
			if a.IP == ip {
				return i
			}
		}
	}
	if iface = strings.TrimSpace(iface); iface != "" {
		for i, a := range addrs {
			if a.Iface == iface {
				return i
			}
		}
	}
	return -1
}

// PickShareAddr returns the address share URLs should use: the preferred ip
// while this device has it, else the preferred interface's address (DHCP may
// have changed it), else the default-route one. ok is false when addrs is
// empty.
func PickShareAddr(addrs []ShareAddr, ip, iface string) (a ShareAddr, ok bool) {
	if len(addrs) == 0 {
		return ShareAddr{}, false
	}
	if i := ShareAddrIndex(addrs, ip, iface); i >= 0 {
		return addrs[i], true
	}
	return addrs[0], true
}

// lanIPv4 is the address a "lan" bind shares by default.
func lanIPv4() string {
	if addrs := LANAddrs(); len(addrs) > 0 {
		return addrs[0].IP
	}
	return ""
}

// defaultRouteIPv4 returns this device's address on the default-route
// network. The UDP "connect" only asks the kernel for a route; no packet is
// sent. It works where listing interfaces is not allowed (Android).
func defaultRouteIPv4() string {
	c, err := net.Dial("udp4", "192.0.2.1:9") // RFC 5737 TEST-NET-1
	if err != nil {
		return ""
	}
	ua, _ := c.LocalAddr().(*net.UDPAddr)
	_ = c.Close()
	if ua == nil || ua.IP == nil || ua.IP.IsLoopback() || ua.IP.IsUnspecified() {
		return ""
	}
	return ua.IP.String()
}

// interfaceIPv4s lists the IPv4 addresses of the interfaces that are up.
func interfaceIPv4s() []ShareAddr {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []ShareAddr
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagRunning == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip4 := ipn.IP.To4(); ip4 != nil {
					out = append(out, ShareAddr{IP: ip4.String(), Iface: ifc.Name})
				}
			}
		}
	}
	return out
}

// orderShareAddrs drops addresses no other device can use (loopback,
// link-local, duplicates) and orders the rest as LANAddrs documents. A
// default-route address missing from addrs (interfaces unreadable) still
// comes first.
func orderShareAddrs(addrs []ShareAddr, defIP string) []ShareAddr {
	usable := func(s string) net.IP {
		ip := net.ParseIP(s).To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return nil
		}
		return ip
	}
	seen := make(map[string]bool, len(addrs))
	var first, private, other []ShareAddr
	for _, a := range addrs {
		ip := usable(a.IP)
		if ip == nil || seen[ip.String()] {
			continue
		}
		a.IP = ip.String()
		seen[a.IP] = true
		switch {
		case a.IP == defIP:
			first = append(first, a)
		case ip.IsPrivate():
			private = append(private, a)
		default:
			other = append(other, a)
		}
	}
	if len(first) == 0 {
		if ip := usable(defIP); ip != nil {
			first = []ShareAddr{{IP: ip.String()}}
		}
	}
	return append(append(first, private...), other...)
}
