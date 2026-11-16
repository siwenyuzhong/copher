package shell

import (
	"context"
	"errors"
	"strings"
	"testing"

	"copher/internal/testenv"
	"time"
)

func start(t *testing.T) *Session {
	t.Helper()
	testenv.NotOn(t, "windows", "the persistent POSIX shell")
	m := NewSessions()
	ctx := context.Background()
	s, err := m.Start(ctx, Options{Scope: "ses_test", Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { m.RemoveScope("ses_test") })
	if m.Count() != 1 {
		t.Fatalf("Count = %d, want the session registered", m.Count())
	}
	return s
}

func run(t *testing.T, s *Session, command string) *Result {
	t.Helper()
	res, err := s.Run(context.Background(), command, 10*time.Second)
	if err != nil {
		t.Fatalf("Run %q: %v", command, err)
	}
	if res.Running {
		t.Fatalf("Run %q never finished: %q", command, res.Output)
	}
	return res
}

func TestSessionKeepsTheWorkingDirectory(t *testing.T) {
	s := start(t)
	dir := t.TempDir()
	if got := run(t, s, "cd "+dir); got.Exit != 0 {
		t.Fatalf("cd failed with %d: %q", got.Exit, got.Output)
	}
	got := run(t, s, "pwd")
	// macOS hands out /var rather than /private/var for temp directories, so the
	// comparison is on the resolved path.
	// A shell keeps the logical path it was given, not the resolved one, and so
	// does the session record.
	if strings.TrimSpace(got.Output) != dir {
		t.Fatalf("pwd = %q, want %q", got.Output, dir)
	}
	if s.Cwd() != dir {
		t.Fatalf("session cwd = %q, want %q", s.Cwd(), dir)
	}
}

func TestSessionReportsExitCodeAndKeepsEnvironment(t *testing.T) {
	s := start(t)
	if got := run(t, s, "export COPHER_VAR=kept; sh -c 'exit 3'"); got.Exit != 3 {
		t.Fatalf("exit = %d, want 3 (output %q)", got.Exit, got.Output)
	}
	got := run(t, s, "echo $COPHER_VAR")
	if strings.TrimSpace(got.Output) != "kept" {
		t.Fatalf("env = %q, want kept", got.Output)
	}
	// The marker is bookkeeping: it must never reach a reader.
	if strings.Contains(got.Output, markerWord) {
		t.Fatalf("the marker leaked into the output: %q", got.Output)
	}
}

func TestSessionCapturesStderrAndStdoutInOrder(t *testing.T) {
	s := start(t)
	got := run(t, s, "echo out; echo err 1>&2; echo done")
	if got.Exit != 0 {
		t.Fatalf("exit = %d", got.Exit)
	}
	if !strings.Contains(got.Output, "out") || !strings.Contains(got.Output, "err") {
		t.Fatalf("output = %q", got.Output)
	}
	if strings.Index(got.Output, "out") > strings.Index(got.Output, "done") {
		t.Fatalf("output order lost: %q", got.Output)
	}
}

func TestLongRunningCommandIsPollable(t *testing.T) {
	s := start(t)
	res, err := s.Run(context.Background(), "echo first; sleep 2; echo second", 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Running {
		t.Fatalf("the command finished too early: %q", res.Output)
	}
	if !strings.Contains(res.Output, "first") {
		t.Fatalf("partial output = %q", res.Output)
	}
	if err := s.WaitIdle(context.Background(), 5*time.Second); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	text, _, dropped, state := s.Read(res.Cursor, 4096)
	if dropped != 0 {
		t.Fatalf("dropped = %d for a two-line command", dropped)
	}
	if !strings.Contains(text, "second") {
		t.Fatalf("polled text = %q", text)
	}
	if state == StateRunning {
		t.Fatal("the shell is still running after sleep finished")
	}
}

func TestShellIsSerial(t *testing.T) {
	s := start(t)
	if _, err := s.Run(context.Background(), "sleep 3", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(context.Background(), "echo second", time.Second); err != ErrBusy {
		t.Fatalf("a second command while the first runs: %v", err)
	}
}

func TestKilledShellReportsGone(t *testing.T) {
	m := NewSessions()
	s, err := m.Start(context.Background(), Options{Scope: "ses_gone"})
	if err != nil {
		t.Fatal(err)
	}
	m.Remove(s.ID)
	if _, err := s.Run(context.Background(), "echo x", time.Second); !errors.Is(err, ErrGone) {
		t.Fatalf("run after kill = %v, want ErrGone", err)
	}
	if err := s.Write("echo x\n"); !errors.Is(err, ErrGone) {
		t.Fatalf("write after kill = %v, want ErrGone", err)
	}
	if got := m.Count(); got != 0 {
		t.Fatalf("Count = %d after Remove", got)
	}
}

func TestRingReportsWhatItForgot(t *testing.T) {
	m := NewSessions()
	s, err := m.Start(context.Background(), Options{Scope: "ses_ring", Cwd: t.TempDir(), Ring: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer m.RemoveScope("ses_ring")
	res := run(t, s, "i=0; while [ $i -lt 200 ]; do echo '0123456789012345678901234567890123456789'; i=$((i+1)); done")
	if res.Dropped == 0 {
		t.Fatal("8 KB through a 256 byte ring must report a loss")
	}
	if res.Exit != 0 {
		t.Fatalf("exit = %d, the ring must not break command completion", res.Exit)
	}
	// A reader that starts from zero learns the same loss rather than a short
	// answer that looks complete.
	_, _, dropped, _ := s.Read(0, 4096)
	if dropped == 0 {
		t.Fatal("Read from the beginning must report the forgotten head")
	}
}

func TestRemoveScopeLeavesOtherConversationsAlone(t *testing.T) {
	testenv.NotOn(t, "windows", "the persistent POSIX shell")
	m := NewSessions()
	ctx := context.Background()
	mine, err := m.Start(ctx, Options{Scope: "ses_mine", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.Start(ctx, Options{Scope: "ses_other", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if n := m.RemoveScope("ses_mine"); n != 1 {
		t.Fatalf("removed %d, want one", n)
	}
	if mine.State() != StateExited {
		t.Fatal("the killed shell is still alive")
	}
	if other.State() == StateExited {
		t.Fatal("another conversation's shell was killed")
	}
	// A shell that stays alive has to stay listable too: dropping it from the order
	// would leave it running with nobody able to poll or kill it.
	got := m.List("ses_other")
	if len(got) != 1 || got[0].ID != other.ID {
		t.Fatalf("list = %v", got)
	}
	if res, err := other.Run(ctx, "echo alive", 10*time.Second); err != nil || res.Exit != 0 {
		t.Fatalf("the surviving shell stopped working: %v %v", err, res)
	}
	if n := m.RemoveAll(); n != 1 {
		t.Fatalf("RemoveAll killed %d, want the one left", n)
	}
	if m.Count() != 0 {
		t.Fatalf("count = %d", m.Count())
	}
}

func TestSessionUsesTheConfiguredInterpreter(t *testing.T) {
	l, err := LauncherFor("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	m := NewSessions()
	s, err := m.Start(context.Background(), Options{Scope: "ses_launcher", Cwd: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	defer m.RemoveScope("ses_launcher")
	if res := run(t, s, "echo $0"); !strings.Contains(res.Output, "sh") {
		t.Fatalf("output = %q, want the configured interpreter running it", res.Output)
	}
}

func TestSessionRefusesAnUnapplicableSandbox(t *testing.T) {
	m := NewSessions()
	_, err := m.Start(context.Background(), Options{
		Scope:   "ses_sandbox",
		Cwd:     t.TempDir(),
		Sandbox: &Sandbox{Mode: "workspace", Reason: "not on this platform"},
	})
	if err == nil {
		t.Fatal("a shell that was supposed to be confined must not start unconfined")
	}
	if m.Count() != 0 {
		t.Fatalf("count = %d after a refused start", m.Count())
	}
}

func TestStartGivesUpOnAShellThatNeverAnswers(t *testing.T) {
	// A launcher whose marker line never arrives is the failure mode a caller would
	// otherwise only discover on its first real command.
	l := &Launcher{
		Exe:           "/bin/cat",
		Args:          []string{"/dev/null"},
		Persistent:    true,
		MarkerCommand: func(token string) string { return "echo " + token },
		Home:          func() string { return "" },
		OneShotArgs:   func(command string) []string { return []string{"-c", command} },
	}
	m := NewSessions()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := m.Start(ctx, Options{Scope: "ses_dead", Launcher: l}); err == nil {
		t.Fatal("cat exits immediately, so no shell should be handed back")
	}
	if m.Count() != 0 {
		t.Fatalf("count = %d, a failed start must not register a shell", m.Count())
	}
}

func TestMultilineCommandReportsOnce(t *testing.T) {
	s := start(t)
	// A loop is three lines and one command: the marker must not be mistaken for part
	// of it, and the exit status must be the loop's.
	res := run(t, s, "for i in 1 2 3; do\n  echo $i\ndone")
	if res.Exit != 0 || strings.Count(res.Output, "1\n2\n3") != 1 {
		t.Fatalf("res = %+v", res)
	}
	// A heredoc is a command whose body is lines the shell has to read to the end.
	res = run(t, s, "cat <<'END'\nbody line\nEND")
	if res.Exit != 0 || !strings.Contains(res.Output, "body line") {
		t.Fatalf("res = %+v", res)
	}
	// A command that continues onto the marker line would leave the shell waiting
	// inside the next command's text, so the blank line is what stops that.
	res = run(t, s, "echo a \\")
	if res.Exit != 0 || !strings.Contains(res.Output, "a") {
		t.Fatalf("res = %+v", res)
	}
	if res := run(t, s, "echo b"); res.Exit != 0 || !strings.Contains(res.Output, "b") {
		t.Fatalf("the shell did not recover: %+v", res)
	}
}
