package core

import (
	"net"
	"testing"
)

func TestIsLoopbackHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.1:4096", true},
		{"127.0.0.53:1", true},
		{"[::1]:4096", true},
		{"::1", true},
		{"localhost:4096", true},
		{"LOCALHOST", true},
		{"0.0.0.0:4096", false},
		{":4096", false},
		{"192.168.1.5:4096", false},
		{"10.0.0.1", false},
		{"box.local", false},
		{"evil.com", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsLoopbackHost(c.host); got != c.want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

func TestAddrIsLoopback(t *testing.T) {
	// The two addresses an operator can reasonably mean by "this machine only".
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Skipf("no loopback listener available here: %v", err)
		}
		if !AddrIsLoopback(ln.Addr()) {
			t.Errorf("%s bound to %v, which is not reported loopback", addr, ln.Addr())
		}
		ln.Close()
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	if AddrIsLoopback(ln.Addr()) {
		t.Errorf("a listener on %v answered to every interface must not read as loopback", ln.Addr())
	}
	if AddrIsLoopback(&net.UnixAddr{Net: "unix", Name: "/tmp/x"}) {
		t.Error("an unknown transport must be assumed reachable")
	}
}

func TestIsIPLiteral(t *testing.T) {
	for _, h := range []string{"127.0.0.1:4096", "192.168.1.5", "[::1]:1", "::1", "10.0.0.1%eth0"} {
		if !IsIPLiteral(h) {
			t.Errorf("%q should read as an IP literal", h)
		}
	}
	for _, h := range []string{"localhost", "box.local:4096", "evil.com", ""} {
		if IsIPLiteral(h) {
			t.Errorf("%q should not read as an IP literal", h)
		}
	}
}

func TestSplitHost(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:4096": "127.0.0.1",
		"[::1]:4096":     "::1",
		"[::1]":          "::1",
		"::1":            "::1",
		"localhost":      "localhost",
		"box.local:1":    "box.local",
		":4096":          "",
		"fe80::1%eth0":   "fe80::1",
	}
	for in, want := range cases {
		if got := SplitHost(in); got != want {
			t.Errorf("SplitHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// A zone is part of the address, not of the name: it must not defeat the checks.
func TestZoneDoesNotDefeatLoopback(t *testing.T) {
	if IsLoopbackHost("fe80::1%lo0") {
		t.Error("a link-local address is not loopback")
	}
}
