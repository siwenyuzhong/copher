//go:build unix

package shell

import (
	"context"
	"strings"
	"testing"
	"time"
)

// waitFor reads until the program says something recognisable, because a pty hands
// back whatever the program felt like drawing and a fixed sleep would be a guess.
func waitFor(t *testing.T, term *Terminal, want string) string {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	cursor := int64(0)
	var seen strings.Builder
	for time.Now().Before(deadline) {
		text, next, _, _ := term.Read(cursor, 8<<10)
		cursor = next
		seen.WriteString(text)
		if strings.Contains(seen.String(), want) {
			return seen.String()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the terminal never printed %q, it said:\n%s", want, seen.String())
	return ""
}

func spawnShell(t *testing.T, m *Terminals, scope string) *Terminal {
	t.Helper()
	term, err := m.Spawn(context.Background(), SpawnOptions{Scope: scope, Command: "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Remove(term.ID) })
	return term
}

func TestTerminalGivesTheProgramATerminal(t *testing.T) {
	m := NewTerminals()
	// A program that checks whether it is talking to a terminal is what this tool
	// exists for: the shell tool's pipes would make every one of them answer no.
	term := spawnShell(t, m, "s1")
	if err := term.Send("test -t 1 && echo yes-tty || echo no-tty\n"); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, term, "tty"); !strings.Contains(got, "yes-tty") {
		t.Fatalf("the program did not see a terminal:\n%s", got)
	}
}

func TestTerminalKeystrokesAndResize(t *testing.T) {
	m := NewTerminals()
	ctx := context.Background()
	term := spawnShell(t, m, "s1")
	if err := term.Send("stty size\n"); err != nil {
		t.Fatal(err)
	}
	// The size a shell prints is "rows cols", so the defaults are read back from the
	// program itself rather than from what we asked for.
	if got := waitFor(t, term, "24 80"); !strings.Contains(got, "24 80") {
		t.Fatalf("stty said:\n%s", got)
	}
	if err := term.Resize(40, 8); err != nil {
		t.Fatal(err)
	}
	if c, r := term.Size(); c != 40 || r != 8 {
		t.Fatalf("size = %dx%d", c, r)
	}
	if err := term.Send("stty size\n"); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, term, "8 40"); !strings.Contains(got, "8 40") {
		t.Fatalf("after resize stty said:\n%s", got)
	}
	if err := term.Send("exit\n"); err != nil {
		t.Fatal(err)
	}
	if err := term.Wait(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if term.State() != StateExited {
		t.Fatalf("state = %s", term.State())
	}
}

func TestSpawnNeedsAProgram(t *testing.T) {
	if _, err := NewTerminals().Spawn(context.Background(), SpawnOptions{Scope: "s"}); err == nil {
		t.Fatal("an empty command is not a program")
	}
	if _, err := NewTerminals().Spawn(context.Background(),
		SpawnOptions{Scope: "s", Command: "/bin/sh", Sandbox: &Sandbox{Mode: "strict", Reason: "no"}}); err == nil {
		t.Fatal("a profile that cannot be applied must not spawn an unconfined program")
	}
	if _, err := NewTerminals().Spawn(context.Background(),
		SpawnOptions{Scope: "s", Command: "/definitely/not/here"}); err == nil {
		t.Fatal("a missing program is an error, not a terminal")
	}
}

func TestTerminalsAreScopedAndRemovedTogether(t *testing.T) {
	m := NewTerminals()
	a := spawnShell(t, m, "mine")
	b := spawnShell(t, m, "other")
	if got := m.List("mine"); len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("list = %v", got)
	}
	if n := m.RemoveScope("mine"); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if a.State() != StateExited {
		t.Fatal("the killed terminal is still alive")
	}
	if b.State() == StateExited {
		t.Fatal("another conversation's terminal was killed")
	}
	if len(m.List("other")) != 1 {
		t.Fatal("RemoveScope dropped terminals it did not own")
	}
	m.Remove(b.ID)
	if m.Count() != 0 {
		t.Fatalf("count = %d", m.Count())
	}
}

func TestSnapshotIsPlainText(t *testing.T) {
	m := NewTerminals()
	term := spawnShell(t, m, "s1")
	if err := term.Send("printf '\\033[31mred-word\\033[0m\\n'\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, term, "red-word")
	// Colours are what a pty is full of and what a model cannot read, so a snapshot
	// has to arrive without them.
	if snap := term.Snapshot(1 << 10); !strings.Contains(snap, "red-word") || strings.Contains(snap, "\x1b[") {
		t.Fatalf("snapshot = %q", snap)
	}
}

// launched spawns a command line the way the tool does, through the interpreter.
func launched(t *testing.T, m *Terminals, scope, command string) *Terminal {
	t.Helper()
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	term, err := m.Spawn(context.Background(), SpawnOptions{Scope: scope, Command: command, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Remove(term.ID) })
	return term
}

func TestLaunchedCommandKeepsItsQuotingAndPipes(t *testing.T) {
	m := NewTerminals()
	// Splitting the command on spaces would hand "tr" the quotes as arguments, so
	// the pipeline is the proof that the interpreter got the whole line.
	term := launched(t, m, "s1", "echo hi there | tr a-z A-Z")
	if got := waitFor(t, term, "HI"); !strings.Contains(got, "HI THERE") {
		t.Fatalf("the program said:\n%s", got)
	}
}

func TestSnapshotKeepsEveryLineOfAShortProgram(t *testing.T) {
	m := NewTerminals()
	term := launched(t, m, "s1", "echo first-line; echo second-line")
	deadline := time.Now().Add(8 * time.Second)
	for term.State() != StateExited && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// The tail of the stream starts at the beginning here, so dropping the first
	// line — which is what a mid-line cut is for — would lose the answer entirely.
	if snap := term.Snapshot(1 << 10); !strings.Contains(snap, "first-line") ||
		!strings.Contains(snap, "second-line") {
		t.Fatalf("snapshot lost a line: %q", snap)
	}
}
