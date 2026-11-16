package shell

import (
	"strings"
	"testing"

	"copher/internal/testenv"
)

func TestAskingForNoSandboxMeansNoProfile(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		if sb := NewSandbox(mode, t.TempDir(), false); sb != nil {
			t.Fatalf("mode %q built a profile nobody asked for", mode)
		}
	}
}

// The one promise every platform keeps: a configuration that asked for confinement is
// answered either with a confinement that can wrap a command or with a reason, and never
// with silence. macOS proves the first branch, Linux proves it with a kernel from 5.13
// onwards, and everything else has to prove the second.
func TestAskingForConfinementNeverSilentlyGetsNone(t *testing.T) {
	dir := t.TempDir()
	sb := NewSandbox("workspace", dir, false)
	if sb == nil {
		t.Fatal("a configuration that asked for confinement must not look like one that did not")
	}
	if sb.Available() {
		wrapped, args, ok := sb.Wrap("/bin/echo", []string{"hi"})
		if !ok {
			t.Fatal("an available confinement refused to wrap a command")
		}
		if wrapped == "/bin/echo" {
			t.Fatal("the command came back unconfined while the sandbox claimed it was confined")
		}
		if len(args) == 0 || args[len(args)-1] != "hi" {
			t.Fatalf("the program's own arguments were lost: %v", args)
		}
		return
	}
	if sb.Reason == "" {
		t.Fatal("the refusal has to say why")
	}
}

// A refusal has to hand back exactly what it was given, so that a caller which ignored
// the answer at least did not get a mangled command line out of it.
func TestWrapLeavesTheCommandAloneWhenItRefuses(t *testing.T) {
	for _, sb := range []*Sandbox{
		{Mode: "strict", Reason: "no Landlock here"},
		{Mode: "workspace"},
	} {
		exe, args, ok := sb.Wrap("/bin/sh", []string{"-c", "echo hi"})
		if ok {
			t.Fatalf("%+v: a sandbox that is not available wrapped a command anyway", sb)
		}
		if exe != "/bin/sh" || strings.Join(args, " ") != "-c echo hi" {
			t.Fatalf("refusal changed the command: %s %v", exe, args)
		}
	}
	if _, _, ok := (*Sandbox)(nil).Wrap("/bin/sh", nil); ok {
		t.Fatal("a missing sandbox is not a confinement")
	}
}

// A workspace the caller cannot name is not a confinement that allows nothing — that
// would be a profile that refuses every command while looking like it worked.
func TestNoWorkspaceIsARefusalNotAnEmptyBoundary(t *testing.T) {
	sb := NewSandbox("workspace", "", false)
	if sb == nil {
		t.Fatal("a configuration that asked for confinement must not look like one that did not")
	}
	if sb.Available() {
		testenv.Skip(t, "this platform builds a sandbox with no workspace", "the workspace being required")
	}
	if !strings.Contains(sb.Reason, "workspace") {
		t.Fatalf("reason = %q, want it to name the workspace as what is missing", sb.Reason)
	}
}

// The gate choice travels through one call on every platform, so the promise it has to
// keep is the same everywhere: naming a gate is either obeyed or refused, and an
// unrecognised name never leaves a confinement standing that is the one the caller was
// *not* asking for. Platforms that refuse every confinement have nothing to compare,
// and say so — a refusal of the platform is not evidence about the gate.
func TestNamingAnUnknownGateIsNeverAvailable(t *testing.T) {
	dir := t.TempDir()
	base := NewSandbox("workspace", dir, false)
	if !base.Available() {
		testenv.Skip(t, "this platform refuses every confinement ("+base.Reason+")", "a named gate to refuse")
	}
	sb := NewSandbox("workspace", dir, false).WithNetGate("namespac")
	if sb.Available() {
		t.Fatalf("a gate name this program does not know still produced a confinement: mode %q reason %q", sb.Mode, sb.Reason)
	}
	if !strings.Contains(sb.Reason, "sandboxNetGate") {
		t.Fatalf("reason = %q, want it to name the setting that was wrong", sb.Reason)
	}
	// The default spellings change nothing, so the platforms that do have the choice
	// keep their exact behaviour and the ones that don't keep theirs.
	for _, gate := range []string{"", "auto"} {
		if got := NewSandbox("workspace", dir, false).WithNetGate(gate); !got.Available() {
			t.Fatalf("gate %q made a working confinement unavailable: %s", gate, got.Reason)
		}
	}
}
