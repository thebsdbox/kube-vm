package egress

import (
	"net"
	"net/netip"
)

var (
	alwaysBlocked = mustPrefixes(
		"0.0.0.0/8",
		"10.249.0.0/16", // kube-vm NAT range
		"127.0.0.0/8",
		"169.254.0.0/16",
		"224.0.0.0/4",
		"240.0.0.0/4", // reserved, includes 255.255.255.255
		"::/128",
		"::1/128",
		"fe80::/10",
		"ff00::/8",
	)
	privateBlocked = mustPrefixes(
		"10.0.0.0/8",
		"100.64.0.0/10",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"fc00::/7",
	)
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// safeIP reports whether ip is an acceptable upstream address.
func safeIP(ip net.IP, allowPrivate bool) bool {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	a = a.Unmap()
	if nat64Prefix.Contains(a) {
		b := a.As16()
		a = netip.AddrFrom4([4]byte(b[12:]))
	}
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() {
		return false
	}
	for _, p := range alwaysBlocked {
		if p.Contains(a) {
			return false
		}
	}
	if !allowPrivate {
		for _, p := range privateBlocked {
			if p.Contains(a) {
				return false
			}
		}
	}
	return true
}
