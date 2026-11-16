//go:build unix

// These tests ask a real Docker daemon for a real container and drive the shell
// layer against it. The fake CLI in container_test.go can prove what argv was built;
// only a daemon can prove the marker protocol still round-trips through it, that a
// shell kept open across two `docker exec` calls really is the same shell, and that
// the pseudo-terminal a terminal asks for arrives on the far side as a terminal.
// They stay off unless they are asked for:
//
//	COPHER_TEST_DOCKER=1 go test -run TestDaemon ./internal/shell
//
// The image comes from COPHER_TEST_IMAGE and defaults to alpine, which has a POSIX
// sh and nothing else — enough for everything below.
package shell

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/sandbox"
)

func daemonMachine(t *testing.T, session, workspace string) sandbox.Machine {
	t.Helper()
	if os.Getenv("COPHER_TEST_DOCKER") == "" {
		t.Skip("set COPHER_TEST_DOCKER=1 to test against a live Docker daemon")
	}
	image := os.Getenv("COPHER_TEST_IMAGE")
	if image == "" {
		image = "alpine:3.20"
	}
	m, err := sandbox.New(sandbox.Options{Enabled: true, Image: image}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	machine, err := m.Machine(context.Background(), session, workspace)
	if err != nil {
		t.Fatal(err)
	}
	return machine
}

func TestDaemonSessionInAContainerKeepsItsShell(t *testing.T) {
	workspace := t.TempDir()
	machine := daemonMachine(t, "s1", workspace)
	// The interpreter is the image's sh, not this machine's /bin/zsh: a path from
	// here is not a program in there.
	l := posixLauncher("sh").WithContainer(machine, workspace, "s1", 0)
	if !l.InContainer() {
		t.Fatal("the launcher does not know it is entering a container")
	}
	if !l.NoCommandFD3 {
		t.Fatal("a container shell was told it can still type into a running command")
	}

	sessions := NewSessions()
	defer sessions.RemoveAll()
	s, err := sessions.Start(context.Background(), Options{Scope: "s1", Cwd: workspace, Launcher: l})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := s.Run(ctx, "cd /tmp && message=\"kept between calls\"", 5*time.Second)
	if err != nil {
		t.Fatalf("run: %v (%q)", err, outputOf(res))
	}
	// The two things a session exists to keep, read back from the *next* command:
	// the directory and the variable, both answers only the same shell could give.
	res, err = s.Run(ctx, "pwd; echo [$message]", 5*time.Second)
	if err != nil {
		t.Fatalf("second run: %v (%q)", err, outputOf(res))
	}
	got := outputOf(res)
	if !strings.Contains(got, "/tmp") {
		t.Fatalf("the directory did not carry between commands in the container:\n%s", got)
	}
	if !strings.Contains(got, "[kept between calls]") {
		t.Fatalf("the variable did not carry between commands in the container:\n%s", got)
	}
	if s.Cwd() != "/tmp" {
		t.Fatalf("Cwd() = %q, want the shell's own answer of /tmp", s.Cwd())
	}

	// What the boundary costs: there is no fourth descriptor to type into, so the
	// tool must say so rather than report a write nobody received.
	err = s.Write("y\n")
	if err != ErrNoStdin {
		t.Fatalf("Write err = %v, want ErrNoStdin", err)
	}
	// And the shell is not gone for having been asked.
	res, err = s.Run(ctx, "echo still-here", 5*time.Second)
	if err != nil {
		t.Fatalf("the session stopped working after a refused write: %v (%q)", err, outputOf(res))
	}
	if !strings.Contains(outputOf(res), "still-here") {
		t.Fatalf("output = %q", outputOf(res))
	}
}

func TestDaemonSessionInAContainerSeesOnlyTheMount(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(workspace+"/marker.txt", []byte("in-the-mount\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	machine := daemonMachine(t, "s1", workspace)
	l := posixLauncher("sh").WithContainer(machine, workspace, "s1", 0)
	sessions := NewSessions()
	defer sessions.RemoveAll()
	s, err := sessions.Start(context.Background(), Options{Scope: "s1", Cwd: workspace, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := s.Run(ctx, "cat marker.txt", 5*time.Second)
	if err != nil {
		t.Fatalf("a file in the mount did not read: %v (%q)", err, outputOf(res))
	}
	if !strings.Contains(outputOf(res), "in-the-mount") {
		t.Fatalf("output = %q", outputOf(res))
	}
	// A host directory that was never mounted is not a directory in there, and the
	// shell's own exit status is what says so — a nonzero exit is an answer, not an
	// error, so this is checked on the result rather than on the error.
	elsewhere := t.TempDir()
	if err := os.WriteFile(elsewhere+"/secret.txt", []byte("host-only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = s.Run(ctx, "cat "+filepath.Join(elsewhere, "secret.txt"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outputOf(res), "host-only") {
		t.Fatalf("the session read a host file outside the mount:\n%s", outputOf(res))
	}
	if res.Exit == 0 {
		t.Fatalf("a file outside the mount was reported as readable:\n%s", outputOf(res))
	}
	// The machine is the thing that knows which paths its commands can reach: a
	// caller that runs a command somewhere else is refused, and this is the check it
	// refuses with.
	if !machine.Contains(workspace) {
		t.Fatal("Contains says no for the directory the container mounts")
	}
	if machine.Contains(elsewhere) {
		t.Fatal("Contains says yes for a host directory outside the mount")
	}
	// A second workspace is a second container, and the first one's answer stands.
	other := daemonMachine(t, "s1", elsewhere)
	if other.ID() == machine.ID() {
		t.Fatal("two workspaces got one container")
	}
	if other.Contains(workspace) {
		t.Fatal("the second container can see the first workspace")
	}
}

func TestDaemonTerminalInAContainerIsATerminal(t *testing.T) {
	workspace := t.TempDir()
	machine := daemonMachine(t, "s1", workspace)
	terminals := NewTerminals()
	defer terminals.RemoveAll()
	term, err := terminals.Spawn(context.Background(), SpawnOptions{
		// A bare `sh`, not a one-shot command: what a terminal is for is a program
		// that stays there to be typed into, and the two claims below — it sees a
		// terminal, and it takes input — are only both testable on a shell that is
		// still running when the second line arrives.
		Scope:     "s1",
		Command:   "sh",
		Cwd:       workspace,
		Container: machine,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	defer terminals.Remove(term.ID)
	// The program's own answer, taken in there: a container entered without a
	// pseudo-terminal would make every editor, pager and monitor refuse to run, and
	// that is the one thing the flag can get wrong quietly.
	if err := term.Send("test -t 1 && echo yes-tty || echo no-tty\n"); err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, term, "yes-tty")
	if !strings.Contains(got, "yes-tty") {
		t.Fatalf("the program did not see a terminal inside the container:\n%s", got)
	}
	// The command also knows it crossed a boundary, which is what lets a person tell
	// a container answer from a host answer without reading the log.
	if err := term.Send("echo sandbox=$COPHER_SANDBOX\n"); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, term, "sandbox=1"); !strings.Contains(got, "sandbox=1") {
		t.Fatalf("the command in there was not told where it was:\n%s", got)
	}
	// And it is still the same shell: state, and the directory, carry over from one
	// keystroke to the next, as they do in a session. The answer is asked for in a
	// form the typed line itself does not contain, because a pty echoes what was sent
	// and waiting for "/tmp" would be satisfied by the echo of the command.
	if err := term.Send("cd /tmp && echo moved-to-$PWD\n"); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, term, "moved-to-/tmp"); !strings.Contains(got, "moved-to-/tmp") {
		t.Fatalf("the shell did not move:\n%s", got)
	}
}

func TestDaemonKillReachesTheCommandInTheContainer(t *testing.T) {
	workspace := t.TempDir()
	machine := daemonMachine(t, "s1", workspace)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// A long wait started in the persistent shell, then the shell is killed while the
	// command is running: that is what `kill` of a busy shell means. The child is
	// started deliberately, because killing a parent and leaving its server running is
	// the case KillGroup exists for.
	l := posixLauncher("sh").WithContainer(machine, workspace, "s1", 0)
	sessions := NewSessions()
	defer sessions.RemoveAll()
	s, err := sessions.Start(ctx, Options{Scope: "s1", Cwd: workspace, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, "sleep 300 & echo started", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// Read the container's own process table. This is the daemon answering, not the
	// harness's bookkeeping, which is the only reason to run the test at all. The
	// check that it started is what makes the passing below mean something: a command
	// that never began would also be absent afterwards.
	waitInContainer(t, ctx, machine.ID(), "sleep 300")
	s.Kill()
	waitGoneInContainer(t, ctx, machine.ID(), "sleep 300")
}

func TestDaemonKillReachesTheTerminalInTheContainer(t *testing.T) {
	// A terminal is the path where the leak mattered most: it is started with `-it`,
	// it has no deadline at all, and the program in there is the one a person opened
	// on purpose. Killing the tab and leaving the shell running is how a long session
	// quietly accumulates processes up to the container's pids-limit.
	workspace := t.TempDir()
	machine := daemonMachine(t, "s1", workspace)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	terminals := NewTerminals()
	defer terminals.RemoveAll()
	term, err := terminals.Spawn(ctx, SpawnOptions{
		Scope:     "s1",
		Command:   "sh",
		Cwd:       workspace,
		Container: machine,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Send("sleep 301 & echo started\n"); err != nil {
		t.Fatal(err)
	}
	waitInContainer(t, ctx, machine.ID(), "sleep 301")
	// Remove is what the tool's op=kill and the browser's closing tab both reach.
	terminals.Remove(term.ID)
	waitGoneInContainer(t, ctx, machine.ID(), "sleep 301")
}

func TestDaemonKillReachesTheBackgroundCommandInTheContainer(t *testing.T) {
	// The detached command is the one whose own message says "and everything it
	// started", so it is the one that has to be true.
	workspace := t.TempDir()
	machine := daemonMachine(t, "s1", workspace)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	l := posixLauncher("sh").WithContainer(machine, workspace, "s1", 0)
	// Exactly what the shell tool hands to the background runner in container mode:
	// the one-shot argv, wrapped into the machine by the launcher that carries it.
	exe, args, err := l.SandboxOneShot(nil, "sleep 302")
	if err != nil {
		t.Fatal(err)
	}
	backgrounds := NewBackgrounds()
	defer backgrounds.RemoveAll()
	// The environment is the host's, as the shell tool gives it: it belongs to the
	// client that has to find the daemon. What the command inside is given is the
	// allowlist in the launcher's policy, and that is not this field's job.
	b, err := backgrounds.Start(ctx, BackgroundOptions{
		Scope:   "s1",
		Command: "sleep 302",
		Exe:     exe,
		Args:    args,
		Dir:     workspace,
		Env:     WithUTF8Locale(append(os.Environ(), "COPHER_SESSION=s1")),
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitInContainer(t, ctx, machine.ID(), "sleep 302")
	if !b.Kill() {
		t.Fatal("the background command reported that it was not running")
	}
	waitGoneInContainer(t, ctx, machine.ID(), "sleep 302")
}

// waitInContainer blocks until the container's process table shows the command. The
// check is a separate `docker exec`, so it says the daemon really started the thing:
// without it a kill test passes because the command it was supposed to stop had not
// begun yet.
func waitInContainer(t *testing.T, ctx context.Context, container, pattern string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last string
	var lastErr error
	for {
		out, err := lookInContainer(ctx, container, pattern)
		if err == nil && strings.Contains(out, pattern) {
			return out
		}
		last, lastErr = out, err
		if time.Now().After(deadline) {
			t.Fatalf("%q never appeared in the container's process table:\n%s (%v)", pattern, last, lastErr)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitGoneInContainer reads the container's process table until the command is gone.
// The retry is because the kill is a second `docker exec` that the daemon answers
// asynchronously, not a signal this process could deliver itself.
func waitGoneInContainer(t *testing.T, ctx context.Context, container, pattern string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last string
	for {
		out, err := lookInContainer(ctx, container, pattern)
		if err != nil || !strings.Contains(out, pattern) {
			return
		}
		last = out
		if time.Now().After(deadline) {
			t.Fatalf("%q was still running in the container after it was killed:\n%s", pattern, last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// lookInContainer asks a running container what is in its process table, through the
// daemon rather than through anything the harness remembers. `grep` is given its own
// pattern in brackets so the search does not find itself.
func lookInContainer(ctx context.Context, container, pattern string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "exec", container, "sh", "-c",
		"ps -eo pid,pgid,args | grep \"["+strings.ToUpper(pattern[:1])+pattern[1:]+"]\"")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func outputOf(r *Result) string {
	if r == nil {
		return ""
	}
	return r.Output
}
