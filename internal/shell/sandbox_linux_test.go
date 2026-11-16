//go:build linux

package shell

import (
	"strings"
	"testing"

	"copher/internal/testenv"
)

// Whether the Linux confinement can be promised is decided from what the kernel reports,
// before a command is ever wrapped: a ruleset the kernel would refuse has to turn into a
// refusal here, not into a command that runs free and looks confined in the transcript.
func TestLinuxSandboxRefusesWhatTheKernelCannotDo(t *testing.T) {
	probe := ProbeConfinement()
	sb := NewSandbox("workspace", t.TempDir(), false)
	if sb == nil {
		t.Fatal("a configuration that asked for confinement must not look like one that did not")
	}
	if want := confinementRefusal(probe, sb.Confine); (want == "") != sb.Available() {
		t.Fatalf("Available() = %v while the kernel says %q", sb.Available(), want)
	}
	if !probe.Landlock {
		if sb.Available() {
			t.Fatal("claimed confinement on a kernel without Landlock")
		}
		if !strings.Contains(sb.Reason, "Landlock") {
			t.Fatalf("refusal = %q, want it to name the kernel feature that is missing", sb.Reason)
		}
	}
	// The confinement has to be spelled out for the child rather than kept in the
	// parent's memory, because the parent is the process that goes away.
	if sb.Confine.Workspace == "" || sb.Confine.CPUSeconds <= 0 {
		t.Fatalf("the confinement handed to the child is incomplete: %+v", sb.Confine)
	}
}

// The wrapper is this very program with its sandbox subcommand in front of the command
// line, which is what the flags after "sandbox" and the "--" separator are for.
func TestLinuxWrapSpellsTheReExec(t *testing.T) {
	sb := NewSandbox("strict", t.TempDir(), false)
	if !sb.Available() {
		testenv.Skip(t, "this kernel cannot confine: "+sb.Reason, "the argv a confined command is started with")
	}
	// A command line that contains the separator itself is the case worth proving: the
	// confinement must not be able to swallow the program's own arguments, and the
	// program must not be able to pass a flag to the wrapper.
	exe, args, ok := sb.Wrap("/bin/sh", []string{"-c", "echo --net hi"})
	if !ok {
		t.Fatal("Wrap refused a sandbox it reported available")
	}
	if exe == "/bin/sh" || exe != sb.Exe {
		t.Fatalf("wrapper = %q, want this program (%q)", exe, sb.Exe)
	}
	if args[0] != "sandbox" {
		t.Fatalf("argv = %v, want the sandbox subcommand first", args)
	}
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 {
		t.Fatalf("argv = %v, want a -- before the program", args)
	}
	tail := args[sep+1:]
	if strings.Join(tail, " ") != "/bin/sh -c echo --net hi" {
		t.Fatalf("the program's own arguments came back changed: %v", tail)
	}
	if !contains(args[:sep], "--workspace") || !contains(args[:sep], "--mode") {
		t.Fatalf("the confinement did not travel to the child: %v", args[:sep])
	}
	if contains(args[:sep], "--net") {
		t.Fatal("strict mode asked for the network to be refused and the child was told otherwise")
	}
}
