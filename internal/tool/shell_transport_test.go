package tool

import (
	"encoding/json"
	"strings"
	"testing"

	"copher/internal/policy"
)

// The remote inventory is only real if the same command cannot be smuggled in
// through the local shell wearing an ssh binary. These lines are what the
// incident turn typed; each has to come out of Authorize as the remote call it
// is — the same actions, the host inside the resource, and no credential in
// anything an approval gets stored against.
func TestShellAuthorizesTransportLinesAsRemoteCommands(t *testing.T) {
	cases := []struct {
		line   string
		action string
		want   string // a resource that must be present
		deny   string // text that must appear in no resource
	}{
		{"ls -la", "shell", "ls -la", ""},
		{"go test ./...", "shell", "go test ./...", ""},
		{"ssh prod-web 'df -h'", policy.ActionShellRemoteRead, "prod-web:df -h", ""},
		{"sshpass -p 'hunter2' ssh prod-web 'df -h'", policy.ActionShellRemoteRead, "prod-web:df -h", "hunter2"},
		{"ssh prod-web 'systemctl restart nginx'", policy.ActionShellRemote, "prod-web:systemctl restart nginx", ""},
		{"ssh prod-web", policy.ActionShellRemoteOpaque, "prod-web:ssh prod-web", ""},
		{"scp notes.txt prod-web:/tmp/", policy.ActionShellRemoteOpaque, "prod-web:scp notes.txt prod-web:/tmp/", ""},
		{"ssh prod-web uptime && rm -rf out/", policy.ActionShellRemote, "prod-web:uptime", ""},
		{"sudo ssh prod-web df", policy.ActionShellRemoteRead, "prod-web:df", ""},
	}
	for _, c := range cases {
		in, err := json.Marshal(map[string]any{"command": c.line})
		if err != nil {
			t.Fatal(err)
		}
		action, resources, err := (Shell{}).Authorize(in)
		if err != nil {
			t.Fatalf("%q: %v", c.line, err)
		}
		if action != c.action {
			t.Errorf("%q: action = %q, want %q", c.line, action, c.action)
		}
		joined := strings.Join(resources, "\n")
		if !strings.Contains(joined, c.want) {
			t.Errorf("%q: resources %v lack %q", c.line, resources, c.want)
		}
		if c.deny != "" && strings.Contains(joined, c.deny) {
			t.Errorf("%q: a resource carries %q: %v", c.line, c.deny, resources)
		}
	}
}
