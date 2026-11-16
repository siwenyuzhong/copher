package shell

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"copher/internal/testenv"
)

func TestLauncherForDefaultIsDeterministic(t *testing.T) {
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	if l.Exe == "" || !l.Persistent {
		t.Fatalf("the platform default must be usable as a session: %+v", l)
	}
	if runtime.GOOS != "windows" {
		// $SHELL is a person's login shell, not the one whose marker syntax is
		// known, so the default has to be the plainest interpreter there is.
		if l.Exe != "/bin/sh" || strings.Join(l.Args, " ") != "-s" {
			t.Fatalf("default launcher = %s %v", l.Exe, l.Args)
		}
	}
	marker := l.MarkerCommand("tok")
	if !strings.Contains(marker, markerWord) || !strings.Contains(marker, "tok") {
		t.Fatalf("marker line = %q", marker)
	}
}

func TestLauncherForKnowsEachInterpreter(t *testing.T) {
	cases := []struct {
		in, wantExe string
		wantArgs    string
		persistent  bool
		neverRun    bool // a one-shot only interpreter
	}{
		{"/bin/bash", "/bin/bash", "-s", true, false},
		{"zsh", "zsh", "-s", true, false},
		{"cmd.exe", "cmd.exe", "", true, false},
		{"pwsh", "pwsh", "", false, true},
	}
	for _, c := range cases {
		l, err := LauncherFor(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if l.Exe != c.wantExe {
			t.Fatalf("%q -> %q", c.in, l.Exe)
		}
		if got := strings.Join(l.Args, " "); got != c.wantArgs {
			t.Fatalf("%q args = %q, want %q", c.in, got, c.wantArgs)
		}
		if l.Persistent != c.persistent {
			t.Fatalf("%q persistent = %v, want %v", c.in, l.Persistent, c.persistent)
		}
		marker := l.MarkerCommand("tok")
		if !strings.Contains(marker, markerWord) {
			t.Fatalf("%q marker = %q", c.in, marker)
		}
		exe, args := l.OneShot("echo hi")
		if exe != c.wantExe || len(args) == 0 || args[len(args)-1] != "echo hi" {
			t.Fatalf("%q one shot = %s %v", c.in, exe, args)
		}
	}
}

func TestLauncherForRefusesAnUnknownInterpreter(t *testing.T) {
	// A program the marker syntax was never written for would run commands and
	// never report them finished, so the name has to be refused instead of tried.
	l, err := LauncherFor("/usr/bin/python3")
	if err == nil {
		t.Fatalf("accepted %v", l)
	}
	for _, name := range SupportedInterpreters() {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("the error must say what could be written instead: %v", err)
		}
	}
	if _, err := LauncherFor("rm"); err == nil {
		t.Fatal("an arbitrary program is not an interpreter here")
	}
}

func TestStartRefusesANonPersistentInterpreter(t *testing.T) {
	l, err := LauncherFor("pwsh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSessions().Start(context.Background(), Options{Launcher: l}); err == nil {
		t.Fatal("PowerShell reads all of stdin before running any of it, so it cannot be a live shell")
	}
}

func TestSandboxOneShotLeavesAnUnconfinedCommandAlone(t *testing.T) {
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	exe, args, err := l.SandboxOneShot(nil, "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	e, a := l.OneShot("echo hi")
	if exe != e || strings.Join(args, " ") != strings.Join(a, " ") {
		t.Fatalf("nil sandbox changed the invocation: %s %v", exe, args)
	}
	// A confinement that cannot be applied is now refused here rather than handed back
	// as an unwrapped command: the caller used to have to remember to check, and a
	// forgotten check is a command that runs free with no sign it was meant to be
	// confined.
	unavailable := &Sandbox{Mode: "strict", Reason: "not here"}
	if _, _, err := l.SandboxOneShot(unavailable, "echo hi"); err == nil {
		t.Fatal("an unavailable confinement was used anyway")
	}
}

// TestWithSandboxConfinesWithoutChangingTheShell asserts the part every platform shares.
// How the confinement is spelled — a profile string after -p, or this binary re-executed
// with flags — is the sandbox's own business, and a test that named it here would fail
// the moment a second platform arrived without proving anything about either.
func TestWithSandboxConfinesWithoutChangingTheShell(t *testing.T) {
	l, err := LauncherFor("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	sb := NewSandbox("workspace", t.TempDir(), false)
	if sb == nil || !sb.Available() {
		testenv.Skip(t, fmt.Sprintf("no confinement is available here: %v", sb), "confinement of a shell session")
	}
	w, err := l.withSandbox(sb)
	if err != nil {
		t.Fatal(err)
	}
	if w.Exe == l.Exe {
		t.Fatalf("the launcher runs %s, which is the interpreter itself: nothing confines it", w.Exe)
	}
	if _, err := os.Stat(w.Exe); err != nil {
		t.Fatalf("the wrapper %s is not a program that can be run: %v", w.Exe, err)
	}
	// The interpreter and its own arguments survive at the end of the wrapped argv, in
	// order: the confinement is what runs them, not something that rewrites them.
	tail := append([]string{l.Exe}, l.Args...)
	if len(w.Args) < len(tail) {
		t.Fatalf("wrapped argv = %v, want it to end with %v", w.Args, tail)
	}
	if got := w.Args[len(w.Args)-len(tail):]; strings.Join(got, " ") != strings.Join(tail, " ") {
		t.Fatalf("wrapped argv = %v, want it to end with %v", w.Args, tail)
	}
	if !w.Persistent || w.MarkerCommand("tok") != l.MarkerCommand("tok") {
		t.Fatal("confinement must not change how the shell reports a finished command")
	}
	if l.Exe != "/bin/sh" {
		t.Fatal("the shared launcher was modified")
	}
}
