package shell

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"copher/internal/testenv"
	"time"
)

// A detached command is only worth having if its log comes back: the ring is what
// the model reads after the turn that started it has gone, and a reader that fell
// behind has to be told how much it missed rather than handed a short answer.
func TestBackgroundLogIsReadableFromACursor(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell")
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	b, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "ses_1", Command: "print twenty lines", Exe: "/bin/sh",
		Args: []string{"-c", "i=1; while [ $i -le 20 ]; do echo 0123456789; i=$((i+1)); done"},
		Dir:  t.TempDir(), Timeout: time.Minute, Ring: 32,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Wait(context.Background(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if b.Kind() != ExitClean {
		t.Fatalf("kind = %v, want a clean exit", b.Kind())
	}
	text, next, dropped, state := b.Read(0, 0)
	if state != BgExited {
		t.Fatalf("state = %q", state)
	}
	if dropped <= 0 {
		t.Fatalf("a 32 byte ring kept 220 bytes: dropped = %d", dropped)
	}
	if len(text) > 32 || !strings.HasSuffix(text, "0123456789\n") {
		t.Fatalf("the tail of the log is what a reader wants: %q", text)
	}
	if next != dropped+int64(len(text)) {
		t.Fatalf("next = %d, dropped = %d, len = %d", next, dropped, len(text))
	}
	// A bounded read leaves the cursor behind, so the next read continues where
	// this one stopped instead of repeating it.
	first, cursor, _, _ := b.Read(dropped, 10)
	if len(first) != 10 || cursor != dropped+10 || first != text[:10] {
		t.Fatalf("first chunk = %q, cursor = %d", first, cursor)
	}
	second, _, _, _ := b.Read(cursor, 10)
	if second != text[10:20] {
		t.Fatalf("second chunk = %q", second)
	}
	// A log that has not been written to yet is empty, not an error: the command is
	// running and the model is early.
	fresh, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "ses_1", Command: "sleep", Exe: "/bin/sh", Args: []string{"-c", "sleep 30"},
		Dir: t.TempDir(), Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	text, _, dropped, state = fresh.Read(0, 0)
	if text != "" || dropped != 0 || state != BgRunning {
		t.Fatalf("early read = %q, %d, %q", text, dropped, state)
	}
}

// The rings are the expensive part of a finished command, so the oldest ones are
// forgotten when a newer command needs the room — and forgetting has to be reported
// as forgetting, not answered as an empty log.
func TestBackgroundFinishedCommandsAreEvicted(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell")
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	// A running command is never dropped, so it is started first and keeps its slot.
	keep, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "ses_1", Command: "sleep 30", Exe: "/bin/sh", Args: []string{"-c", "sleep 30"},
		Dir: t.TempDir(), Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldest := ""
	for i := 0; i < maxFinishedKept+4; i++ {
		b, err := m.Start(context.Background(), BackgroundOptions{
			Scope: "ses_1", Command: fmt.Sprintf("echo %d", i), Exe: "/bin/echo",
			Args: []string{fmt.Sprintf("line-%d", i)}, Dir: t.TempDir(), Timeout: time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = b.ID
		}
		// Only a finished command is evictable, so each one has to be reaped before
		// the next starts.
		if err := b.Wait(context.Background(), 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if got := m.Count(); got != maxFinishedKept+1 {
		t.Fatalf("count = %d, want %d kept logs plus the running command", got, maxFinishedKept)
	}
	_, err = m.Get(oldest)
	if !errors.Is(err, ErrNoBackground) {
		t.Fatalf("the oldest finished command survived: %v", err)
	}
	if !strings.Contains(err.Error(), "forgotten") {
		t.Fatalf("a lost id has to say it was forgotten rather than that it never existed: %v", err)
	}
	if _, err := m.Get(keep.ID); err != nil {
		t.Fatalf("a running command was dropped: %v", err)
	}
	// An id nobody ever gave is the same honest answer.
	if _, err := m.Get("bg999"); !errors.Is(err, ErrNoBackground) {
		t.Fatalf("unknown id = %v", err)
	}
}

// How a command ended is what decides whether the model has to look at it, so the
// four ways an exit happens have to be told apart rather than collapsed into "gone".
func TestBackgroundExitIsClassified(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell")
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	cases := []struct {
		name    string
		exe     string
		args    []string
		timeout time.Duration
		want    ExitKind
		detail  string
		kill    bool
	}{
		{name: "clean", exe: "/bin/echo", args: []string{"hi"}, timeout: time.Minute, want: ExitClean},
		{name: "failed", exe: "/bin/sh", args: []string{"-c", "exit 3"}, timeout: time.Minute,
			want: ExitError, detail: "exit status 3"},
		{name: "timeout", exe: "/bin/sh", args: []string{"-c", "sleep 30"}, timeout: 200 * time.Millisecond,
			want: ExitTimeout},
		{name: "killed", exe: "/bin/sh", args: []string{"-c", "sleep 30"}, timeout: time.Minute,
			want: ExitKilled, kill: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := m.Start(context.Background(), BackgroundOptions{
				Scope: "ses_1", Command: tc.name, Exe: tc.exe, Args: tc.args,
				Dir: t.TempDir(), Timeout: tc.timeout,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.kill {
				// A kill the caller asked for is answered immediately, because "is it
				// dead yet" cannot wait for the reaper to agree.
				if !b.Kill() {
					t.Fatal("the kill found nothing to stop")
				}
				if b.Kind() != ExitKilled {
					t.Fatalf("kind = %v right after the kill", b.Kind())
				}
				if b.Kill() {
					t.Fatal("killing a dead command stopped something a second time")
				}
			}
			if err := b.Wait(context.Background(), 10*time.Second); err != nil {
				t.Fatal(err)
			}
			if got := b.Kind(); got != tc.want {
				t.Fatalf("kind = %v, want %v (%q)", got, tc.want, b.Detail())
			}
			if got := b.Detail(); !strings.Contains(got, tc.detail) {
				t.Fatalf("detail = %q, want it to mention %q", got, tc.detail)
			}
			if b.Finished().IsZero() {
				t.Fatal("a finished command reports no finish time, so a listing cannot say how long it ran")
			}
			if b.State() != BgExited {
				t.Fatalf("state = %q", b.State())
			}
		})
	}
}

// The deadline and the kill take the whole process group down. A command that
// started a server has to lose the server: the shell alone dying would leave the
// one thing the model was trying to stop running, holding the output pipe open so
// even the reaper would not report it as gone.
func TestBackgroundTakesTheWholeGroupDown(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell")
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	// The backgrounded subshell prints into the same log half a second later, so if
	// it were left alive the line shows up in the ring afterwards.
	const script = `(sleep 0.5; echo LATE) & sleep 30`
	b, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "ses_1", Command: script, Exe: "/bin/sh", Args: []string{"-c", script},
		Dir: t.TempDir(), Timeout: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Wait(context.Background(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := b.Kind(); got != ExitTimeout {
		t.Fatalf("kind = %v, want the deadline to be reported as a timeout", got)
	}
	time.Sleep(800 * time.Millisecond)
	text, _, _, _ := b.Read(0, 0)
	if strings.Contains(text, "LATE") {
		t.Fatalf("the deadline left the child running: %q", text)
	}

	// The same goes for dropping a conversation: a session that no longer exists
	// must not keep a server alive under a handle nobody can reach.
	live, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "ses_2", Command: script, Exe: "/bin/sh", Args: []string{"-c", script},
		Dir: t.TempDir(), Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.RemoveScope("ses_2"); got != 1 {
		t.Fatalf("RemoveScope = %d", got)
	}
	if live.Kind() != ExitKilled {
		t.Fatalf("kind = %v after the scope was dropped", live.Kind())
	}
	if m.RemoveScope("ses_2") != 0 {
		t.Fatal("the scope was counted twice")
	}
	if len(m.List("ses_2")) != 0 {
		t.Fatal("a dropped scope is still listed")
	}
	// A listing is per conversation: an empty scope matches nothing rather than
	// leaking every conversation's commands.
	if len(m.List("*")) != 0 {
		t.Fatalf("an unknown scope matched %d commands", len(m.List("*")))
	}
	if len(m.List("ses_1")) == 0 || len(m.List("ses_2")) != 0 {
		t.Fatalf("listing by scope: ses_1 = %d, ses_2 = %d",
			len(m.List("ses_1")), len(m.List("ses_2")))
	}
	if got := len(m.List("ses_1")); got != m.Count() {
		t.Fatalf("ses_1 shows %d, the registry holds %d", got, m.Count())
	}
	if got := m.RemoveAll(); got == 0 {
		t.Fatalf("RemoveAll = %d", got)
	}
	if m.Count() != 0 {
		t.Fatalf("count after RemoveAll = %d", m.Count())
	}
}

// A background command outlives the turn that started it, and that is the whole
// point: the turn's context ending must not be what kills it.
func TestBackgroundOutlivesItsContext(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell")
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	ctx, cancel := context.WithCancel(context.Background())
	b, err := m.Start(ctx, BackgroundOptions{
		Scope: "ses_1", Command: "sleep 2; echo done", Exe: "/bin/sh",
		Args: []string{"-c", "sleep 2; echo done"}, Dir: t.TempDir(), Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := b.Wait(context.Background(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if b.Kind() != ExitClean {
		t.Fatalf("the command died with the turn that started it: %v %q", b.Kind(), b.Detail())
	}
	text, _, _, _ := b.Read(0, 0)
	if !strings.Contains(text, "done") {
		t.Fatalf("read = %q", text)
	}
}

// A command line is required, and so is a deadline: without one the process outlives
// the program as well as the turn, with nothing left that can reach it.
func TestBackgroundStartRejectsBadOptions(t *testing.T) {
	m := NewBackgrounds()
	if _, err := m.Start(context.Background(), BackgroundOptions{Scope: "s", Timeout: time.Minute}); err == nil {
		t.Fatal("an empty command line was accepted")
	}
	if _, err := m.Start(context.Background(), BackgroundOptions{Scope: "s", Exe: "/bin/sh"}); err == nil {
		t.Fatal("a background command without a deadline was accepted")
	}
	// A profile that was asked for and cannot be applied is an error rather than a
	// free pass, the same way the shell tool reports it.
	if _, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "s", Exe: "/bin/sh", Timeout: time.Minute,
		Sandbox: &Sandbox{Mode: "strict", Reason: "not configured"},
	}); err == nil || !strings.Contains(err.Error(), "not confined") {
		t.Fatalf("an unappliable sandbox was accepted: %v", err)
	}
	// A command that cannot be launched is reported as the failure it is, and does
	// not stay in the registry looking alive.
	if _, err := m.Start(context.Background(), BackgroundOptions{
		Scope: "s", Exe: "/bin/does-not-exist-here", Timeout: time.Minute,
	}); err == nil {
		t.Fatal("a command that cannot start was accepted")
	}
	if m.Count() != 0 {
		t.Fatalf("count = %d, want the failed start to be forgotten", m.Count())
	}
	// The bound is on running commands of one conversation; a finished one is a log,
	// not a process taking CPU.
	rg := NewBackgrounds()
	t.Cleanup(func() { rg.RemoveAll() })
	for i := 0; i < 3; i++ {
		b, err := rg.Start(context.Background(), BackgroundOptions{
			Scope: "s", Command: "true", Exe: "/bin/sh", Args: []string{"-c", "exit 0"},
			Dir: t.TempDir(), Timeout: time.Minute, Max: 1,
		})
		if err != nil {
			t.Fatalf("command %d was refused: %v", i, err)
		}
		if err := b.Wait(context.Background(), 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rg.Start(context.Background(), BackgroundOptions{
		Scope: "s", Command: "sleep", Exe: "/bin/sleep", Args: []string{"30"},
		Dir: t.TempDir(), Timeout: time.Minute, Max: 1,
	}); err != nil {
		t.Fatalf("a running command was refused: %v", err)
	}
	_, err := rg.Start(context.Background(), BackgroundOptions{
		Scope: "s", Command: "sleep", Exe: "/bin/sleep", Args: []string{"30"},
		Dir: t.TempDir(), Timeout: time.Minute, Max: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "limit of 1") {
		t.Fatalf("the bound was not enforced: %v", err)
	}
	if _, err := rg.Start(context.Background(), BackgroundOptions{
		Scope: "other", Command: "true", Exe: "/bin/sh", Args: []string{"-c", "exit 0"},
		Dir: t.TempDir(), Timeout: time.Minute, Max: 1,
	}); err != nil {
		t.Fatalf("another conversation is another budget: %v", err)
	}
}

func TestBackgroundWaitLifecycle(t *testing.T) {
	m := NewBackgrounds()
	t.Cleanup(func() { m.RemoveAll() })
	b, err := m.StartWait(context.Background(), "s", 0.05, 1)
	if err != nil {
		t.Fatal(err)
	}
	if b.TaskKind != TaskWait || b.State() != BgRunning {
		t.Fatalf("new wait = kind %q state %q", b.TaskKind, b.State())
	}
	if err := b.Wait(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if got := b.Info().State; got != "finished" {
		t.Fatalf("finished wait state = %q", got)
	}
	killed, err := m.StartWait(context.Background(), "s", 30, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Kill(killed) || killed.Info().State != "killed" {
		t.Fatalf("killed wait = %+v", killed.Info())
	}
}
