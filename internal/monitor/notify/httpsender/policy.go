package httpsender

import (
	"net"
	"net/netip"
	"syscall"
)

// addressPolicy is applied by the dialer's Control hook. Control runs after DNS
// resolution and immediately before connect, against the exact IP address the
// socket will use. That closes the DNS-rebinding window: the hostname is not
// resolved a second time between the check and the connection.
type addressPolicy struct {
	allowPrivate bool
}

func (p addressPolicy) allows(ip net.IP) bool {
	if p.allowPrivate {
		return true
	}
	return !isBlockedIP(ip)
}

// control implements net.Dialer.Control. A non-IP address (which should not
// happen after resolution) is rejected rather than trusted.
func (p addressPolicy) control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlockedAddress
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ErrBlockedAddress
	}
	ip := net.IP(addr.Unmap().AsSlice())
	if !p.allows(ip) {
		return ErrBlockedAddress
	}
	return nil
}

// isBlockedIP reports whether an address belongs to a range that must not be
// reachable by default. Besides the documented loopback/private/link-local/
// multicast/unspecified classes, it also covers shared address space (CGNAT),
// benchmarking, reserved, and IPv6 transition forms that embed an IPv4
// destination.
func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if v6 := ip.To16(); v6 != nil {
		ip = v6
	} else {
		return true
	}

	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}

	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8 "this network"
			return true
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 CGNAT
			return true
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // 198.18.0.0/15 benchmarking
			return true
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24 IETF assignments
			return true
		case v4[0] >= 240: // 240.0.0.0/4 reserved, including broadcast
			return true
		}
		return false
	}

	// Deprecated IPv4-compatible IPv6 addresses (::/96) can encode a private
	// IPv4 destination that net.IP.To4 does not recognise.
	if isIPv4Compatible(ip) {
		return true
	}
	// NAT64 prefixes can encode an IPv4 destination. The well-known /96 form
	// embeds it in the last 32 bits; the local-use /48 form is blocked whole
	// because its embedding layout is not a plain suffix.
	if isNAT64Blocked(ip) {
		return true
	}
	// 6to4 embeds the IPv4 destination in bytes 2..5.
	if ip[0] == 0x20 && ip[1] == 0x02 {
		return isBlockedIP(net.IP(ip[2:6]))
	}
	// Teredo embeds the obfuscated client IPv4 in the last 32 bits.
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00 {
		v4 := make(net.IP, net.IPv4len)
		for i := 0; i < net.IPv4len; i++ {
			v4[i] = ip[12+i] ^ 0xff
		}
		return isBlockedIP(v4)
	}
	return false
}

func isIPv4Compatible(ip net.IP) bool {
	if len(ip) != net.IPv6len {
		return false
	}
	return isZero(ip[:12])
}

func isNAT64Blocked(ip net.IP) bool {
	if len(ip) != net.IPv6len {
		return false
	}
	if ip[0] != 0x00 || ip[1] != 0x64 || ip[2] != 0xff || ip[3] != 0x9b {
		return false
	}
	// 64:ff9b:1::/48 local-use prefix: block the whole range.
	if ip[4] == 0x00 && ip[5] == 0x01 {
		return true
	}
	// 64:ff9b::/96 well-known prefix: inspect the embedded IPv4 address.
	if isZero(ip[4:12]) {
		return isBlockedIP(net.IP(ip[12:16]))
	}
	return false
}

func isZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
