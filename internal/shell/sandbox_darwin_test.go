//go:build darwin

package shell

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/testenv"
)

// The profile text is a macOS artifact: the deny-all-then-allow rule, the subpath per
// writable directory and the socket refusal strict mode adds. Linux has none of this
// vocabulary, so these belong to the platform that renders it.
func TestWorkspaceProfileDeniesWritesExceptTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	sb := NewSandbox("workspace", dir, false)
	if sb == nil || !sb.Available() {
		testenv.Skip(t, fmt.Sprintf("no sandbox here: %v", sb), "the workspace write deny rule")
	}
	profile := sb.Profile
	if !strings.Contains(profile, "(deny file-write*)") {
		t.Fatalf("profile does not deny writes:\n%s", profile)
	}
	if !strings.Contains(profile, dir) {
		t.Fatalf("profile does not allow the workspace:\n%s", profile)
	}
	// A profile that allows nothing is not a safer answer than a refusal: it would
	// break every command while looking like it worked.
	if NewSandbox("workspace", "", false).Available() {
		t.Fatal("an empty workspace must be a refusal, not a profile that denies everything")
	}
	strict := NewSandbox("strict", dir, false)
	if strict == nil || !strings.Contains(strict.Profile, "(deny network*)") {
		t.Fatalf("strict mode must refuse sockets:\n%v", strict)
	}
	nets := NewSandbox("strict", dir, true)
	if nets == nil || strings.Contains(nets.Profile, "(deny network*)") {
		t.Fatal("sandboxAllowNetwork was ignored")
	}
}

// TestSandboxDeniesOutsideWorkspace is the point of the whole feature: the kernel, not
// the tool, refuses the write.
func TestSandboxDeniesOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	sb := NewSandbox("workspace", workspace, false)
	if sb == nil || !sb.Available() {
		testenv.Skip(t, "sandbox-exec is not usable here", "confinement of a real command outside the workspace")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	outside = filepath.Join(outside, "copher-sandbox-probe")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(outside) })

	// First prove the probe directory is writable at all, so a refusal below means
	// the profile worked rather than that something else is read-only.
	free := filepath.Join(outside, "free")
	if err := exec.Command("/usr/bin/touch", free).Run(); err != nil {
		testenv.Skip(t, fmt.Sprintf("cannot write outside the workspace even unconfined: %v", err), "the denial this probe would have checked")
	}
	defer os.Remove(free)

	confined := filepath.Join(outside, "confined")
	exe, args, ok := sb.Wrap("/usr/bin/touch", []string{confined})
	if !ok {
		t.Fatal("the sandbox refused to wrap a command it had just claimed it could confine")
	}
	if out, err := exec.Command(exe, args...).CombinedOutput(); err == nil {
		t.Fatalf("the confined command wrote outside the workspace: %s", out)
	}
	if _, err := os.Stat(confined); err == nil {
		t.Fatal("the file exists, so the write was not refused")
	}

	inside := filepath.Join(workspace, "allowed")
	exe, args, ok = sb.Wrap("/usr/bin/touch", []string{inside})
	if !ok {
		t.Fatal("the sandbox refused to wrap a command it had just claimed it could confine")
	}
	if out, err := exec.Command(exe, args...).CombinedOutput(); err != nil {
		t.Fatalf("a write inside the workspace was refused: %v: %s", err, out)
	}
}

// The wrapped argv is the seatbelt spelling of confinement, and it is the only place
// that knows sandbox-exec takes its profile before the program it is wrapping.
func TestDarwinWrapSpellsTheSeatbeltInvocation(t *testing.T) {
	dir := t.TempDir()
	sb := NewSandbox("workspace", dir, false)
	if sb == nil || !sb.Available() {
		testenv.Skip(t, "sandbox-exec is not usable here", "the argv a confined command is started with")
	}
	exe, args, ok := sb.Wrap("/bin/sh", []string{"-c", "echo hi"})
	if !ok {
		t.Fatal("Wrap refused a sandbox it reported available")
	}
	want := []string{"-p", sb.Profile, "/bin/sh", "-c", "echo hi"}
	if exe != SandboxExec || strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("wrapped = %s %v, want %s %v", exe, args, SandboxExec, want)
	}
}
