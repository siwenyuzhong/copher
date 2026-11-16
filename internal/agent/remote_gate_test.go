package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/redact"
	"copher/internal/tool"
)

// The remote inventory exists because a person named the machines in it, which is
// what gives the approval dialog something to show. A quiet read of a box nobody
// declared asks nothing of a person who cannot tell what they own — so the gate
// upgrades it, and it has to do that for the typed `ssh prod uptime` line as
// plainly as for the `host` argument: two spellings, one decision.
func TestGateEscalatesRemoteReadsOfUndeclaredHosts(t *testing.T) {
	e, _ := waveEngine(t, 4, func(c *config.Config) {
		c.Remote = config.Remote{Hosts: map[string]config.RemoteHost{
			"declared-box": {Address: "10.0.0.1"},
		}}
	})
	h := &fakeHost{id: "ses_gate", workdir: t.TempDir()}
	sh := tool.Shell{}

	g, err := e.gate(context.Background(), h, sh, json.RawMessage(`{"command":"ssh declared-box 'df -h'"}`), "call_1")
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if g.action != policy.ActionShellRemoteRead {
		t.Errorf("a declared box's read should stay quiet, got action %q", g.action)
	}

	g, err = e.gate(context.Background(), h, sh, json.RawMessage(`{"command":"ssh somebody-elses-box 'df -h'"}`), "call_2")
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if g.action != policy.ActionShellRemote {
		t.Errorf("an undeclared box must not be quietly readable, got action %q", g.action)
	}

	// The same through the other spelling: the host argument naming a machine
	// the inventory does not.
	g, err = e.gate(context.Background(), h, sh, json.RawMessage(`{"command":"uptime","host":"somebody-elses-box"}`), "call_3")
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if g.action != policy.ActionShellRemote {
		t.Errorf("an undeclared host argument must not be quietly readable, got action %q", g.action)
	}

	// allowUnlisted is the person opting into machines the configuration does
	// not name; with it given, the quiet read comes back.
	e2, _ := waveEngine(t, 4, func(c *config.Config) {
		c.Remote = config.Remote{AllowUnlisted: true}
	})
	g, err = e2.gate(context.Background(), h, sh, json.RawMessage(`{"command":"ssh whatever-box 'df -h'"}`), "call_4")
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if g.action != policy.ActionShellRemoteRead {
		t.Errorf("with allowUnlisted the read should be quiet again, got action %q", g.action)
	}
}

// The password the model typed reaches the transcript as an argument, and the
// record must keep less than the command did: what runs needs the secret, what is
// stored needs the marker that says a secret was handed here.
func TestStoredCallArgumentsLoseTheCredential(t *testing.T) {
	e, _ := waveEngine(t, 4, nil)
	mask, invalid := redact.New(redact.Config{Enabled: true})
	if len(invalid) > 0 || mask == nil {
		t.Fatal("the default masker must build")
	}
	e.mask = mask
	raw := `{"command":"sshpass -p 5Ms2Ztg-fake ssh root@203.0.113.10 df -h"}`
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatal(err)
	}
	part := &core.Part{ID: "p1", Type: core.PartTool, Tool: &core.ToolPart{
		CallID: "call_1", Name: "shell", State: core.StateDone, RawInput: raw, Input: args,
	}}
	e.maskCallArgs(part)
	const secret = "5Ms2Ztg-fake"
	if strings.Contains(part.Tool.RawInput, secret) {
		t.Errorf("the raw input still carries the secret: %q", part.Tool.RawInput)
	}
	if cmd, _ := part.Tool.Input["command"].(string); strings.Contains(cmd, secret) {
		t.Errorf("the decoded input still carries the secret: %q", cmd)
	}
	if !strings.Contains(part.Tool.RawInput, "[redacted ssh password]") {
		t.Errorf("the record no longer says a credential was masked: %q", part.Tool.RawInput)
	}
	// And the masked record still reads as the remote query it was: evidence
	// normalises the marker back to one word before the transport parser sees
	// it, so the incident turn — a pure read of a server — owes no verification
	// round even after its password left the transcript.
	if callMutated("shell", part.Tool.Input) {
		t.Errorf("the masked read of a server counted as a workspace change: %v", part.Tool.Input)
	}
	if got := touchedPaths([]*core.Part{part}, map[string]tool.Tool{"shell": tool.Shell{}}); len(got) != 0 {
		t.Errorf("the masked remote query named workspace files: %v", got)
	}
}
