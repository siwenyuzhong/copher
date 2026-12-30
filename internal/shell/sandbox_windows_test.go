//go:build windows

package shell

import (
	"strings"
	"testing"
)

func TestWindowsSandboxRefusesModesItCannotEnforce(t *testing.T) {
	dir := t.TempDir()
	if sb := NewSandbox("off", dir, false); sb != nil {
		t.Fatal("off mode should not build a sandbox")
	}
	if sb := NewSandbox("workspace", "", false); sb == nil || sb.Available() {
		t.Fatal("an empty workspace must refuse rather than confine nothing")
	}
	strict := NewSandbox("strict", dir, false)
	if strict == nil || strict.Available() || !strings.Contains(strict.Reason, "strict mode") {
		t.Fatalf("strict mode must refuse with a reason, got %+v", strict)
	}
}

func TestWindowsSandboxRefusesNamedNetGate(t *testing.T) {
	sb := NewSandbox("workspace", t.TempDir(), false).WithNetGate("landlock")
	if sb.Available() || !strings.Contains(sb.Reason, "sandboxNetGate") {
		t.Fatalf("named net gate must be refused, got %+v", sb)
	}
}

func TestWindowsCapSidFormat(t *testing.T) {
	cap, err := newCapSid()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cap.string(), "S-1-5-21-") {
		t.Fatalf("unexpected capability SID: %s", cap.string())
	}
}
