package agent

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/tool"
)

// A machine a person declared on the servers page is a fact about the workspace.
// A model that cannot see it either claims no server is configured — the incident
// this pins, with the model globbing the home directory for a file called
// "remote.hosts" — or asks the user to configure what is already configured.
func TestDeclaredHostsRideInTheSystemPrompt(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &fakeHost{id: "s1", workdir: dir}
	withShell := config.Agent{Mode: "primary", Tools: []string{"read", "shell"}}

	if got := e.systemPrompt(h, withShell, ""); strings.Contains(got, "<remote_hosts>") {
		t.Fatal("a configuration with no declared hosts must not carry the block")
	}

	live := cfg.RemoteView()
	live.Hosts = map[string]config.RemoteHost{
		"八块钱服务器": {Address: "203.0.113.7", User: "root", Description: "测试机器"},
	}
	cfg.PublishRemote(live)

	got := e.systemPrompt(h, withShell, "")
	if !strings.Contains(got, "<remote_hosts>") {
		t.Fatalf("a declared host must be visible to an agent that holds the shell:\n%s", got)
	}
	if !strings.Contains(got, "八块钱服务器") || !strings.Contains(got, "203.0.113.7") {
		t.Fatalf("the block must name the machine, not just hint that one exists:\n%s", got)
	}
	// The list alone does not stop a model from going file hunting: the line has
	// to say what the list is for and what failure it closes.
	if !strings.Contains(got, "host=") || !strings.Contains(got, "不要让用户重新配置") {
		t.Fatalf("the block must teach how the host is used:\n%s", got)
	}

	// A publish after the engine was built is seen by the next prompt, which is
	// the servers-page save landing mid-session.
	live2 := cfg.RemoteView()
	live2.Hosts["第二台"] = config.RemoteHost{Address: "203.0.113.8"}
	cfg.PublishRemote(live2)
	if got := e.systemPrompt(h, withShell, ""); !strings.Contains(got, "第二台") {
		t.Fatal("a host published after the engine exists must reach the next turn's prompt")
	}

	// An agent that cannot reach a shell owes it no lines.
	if got := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, ""); strings.Contains(got, "<remote_hosts>") {
		t.Fatal("an agent without the shell tool must not carry the host list")
	}
}
