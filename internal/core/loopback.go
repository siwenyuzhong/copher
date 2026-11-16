package core

import (
	"net"
	"strings"
)

// Loopback is decided from the address the listener actually bound, not from the
// string the operator typed: ":4096" and "0.0.0.0:4096" mean the same reachable-every-
// interface thing, and only the bound address says so for certain.

// SplitHost drops the port and the IPv6 zone from a host:port pair, an IPv6 literal
// in brackets, or a bare name.
func SplitHost(hostPort string) string {
	if host, _, err := net.SplitHostPort(hostPort); err == nil {
		return stripZone(host)
	}
	return stripZone(strings.Trim(strings.TrimPrefix(hostPort, "["), "]"))
}

func stripZone(host string) string {
	if i := strings.Index(host, "%"); i >= 0 {
		return host[:i]
	}
	return host
}

// IsIPLiteral reports whether the host is a dotted-quad or IPv6 address rather than a
// name. Only names can be re-pointed by DNS, which is what makes an IP literal safe to
// answer regardless of any allowlist.
func IsIPLiteral(host string) bool {
	return net.ParseIP(SplitHost(host)) != nil
}

// IsLoopbackHost reports whether a host names this machine: a loopback address or the
// name that resolves to it.
func IsLoopbackHost(host string) bool {
	h := SplitHost(host)
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// AddrIsLoopback reports whether a bound listener can only be reached from this
// machine. An address this helper does not understand is reported as not loopback,
// because the safe assumption about an unknown transport is that others can reach it.
func AddrIsLoopback(a net.Addr) bool {
	switch v := a.(type) {
	case *net.TCPAddr:
		return v.IP != nil && v.IP.IsLoopback()
	case *net.UDPAddr:
		return v.IP != nil && v.IP.IsLoopback()
	default:
		return false
	}
}
