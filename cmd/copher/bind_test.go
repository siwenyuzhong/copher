package main

import (
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"

	"copher/internal/config"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func tcp(host string) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(host), Port: 4096}
}

func TestCheckBind(t *testing.T) {
	cases := []struct {
		name    string
		addr    net.Addr
		cfg     func(*config.Config)
		env     map[string]string
		wantErr bool
	}{
		{
			name: "loopback needs no token",
			addr: tcp("127.0.0.1"),
			cfg:  func(*config.Config) {},
		},
		{
			name: "the default address is loopback",
			addr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4096},
			cfg:  func(c *config.Config) { c.Server.Addr = "127.0.0.1:4096" },
		},
		{
			name:    "a public bind without a token is refused",
			addr:    tcp("0.0.0.0"),
			cfg:     func(*config.Config) {},
			wantErr: true,
		},
		{
			name: "a public bind with a token serves",
			addr: tcp("0.0.0.0"),
			cfg:  func(c *config.Config) { c.Server.Token = "secret" },
		},
		{
			name: "a scoped key counts as a token",
			addr: tcp("192.168.1.5"),
			cfg:  func(c *config.Config) { c.Server.Keys = []config.APIKey{{Token: "k", Project: "prj"}} },
		},
		{
			name: "the escape hatch serves with a warning instead of refusing",
			addr: tcp("0.0.0.0"),
			cfg:  func(*config.Config) {},
			env:  map[string]string{"COPHER_ALLOW_INSECURE": "1"},
		},
		{
			name:    "any other value of the escape hatch is not consent",
			addr:    tcp("0.0.0.0"),
			cfg:     func(*config.Config) {},
			env:     map[string]string{"COPHER_ALLOW_INSECURE": "yes"},
			wantErr: true,
		},
		{
			name:    "an address this helper does not know is assumed reachable",
			addr:    &net.UnixAddr{Net: "unix", Name: "/tmp/copher"},
			cfg:     func(*config.Config) {},
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.Config{}
			c.cfg(cfg)
			getenv := func(k string) string { return c.env[k] }
			err := checkBind(c.addr, cfg, getenv, discardLogger())
			if (err != nil) != c.wantErr {
				t.Fatalf("checkBind err = %v, wantErr %v", err, c.wantErr)
			}
			if err != nil {
				// The refusal has to be actionable: the operator needs the way out in
				// the same breath as the reason.
				for _, phrase := range []string{"token", "127.0.0.1", "COPHER_ALLOW_INSECURE"} {
					if !strings.Contains(err.Error(), phrase) {
						t.Errorf("the refusal %q does not mention %s", err, phrase)
					}
				}
			}
		})
	}
}
