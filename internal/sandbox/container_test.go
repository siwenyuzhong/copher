// These tests talk to a real Docker daemon, so they stay off unless they are asked
// for: COPHER_TEST_DOCKER=1 go test ./internal/sandbox/. The image comes from
// COPHER_TEST_IMAGE and defaults to alpine, which is enough to prove the boundary
// works — a workspace mounted at its own path, a command that cannot see the host's
// environment, a shell that stays alive between execs. The project image from
// deploy/container is the one the toolchains need, and it passes the same tests.
package sandbox

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testImage(t *testing.T) string {
	t.Helper()
	if os.Getenv("COPHER_TEST_DOCKER") == "" {
		t.Skip("set COPHER_TEST_DOCKER=1 to test against a live Docker daemon")
	}
	if img := os.Getenv("COPHER_TEST_IMAGE"); img != "" {
		return img
	}
	return "alpine:3.20"
}

// newTestMachine returns a container for a fresh workspace, torn down with the test.
func newTestMachine(t *testing.T) (*Manager, *Docker, string) {
	t.Helper()
	workspace := t.TempDir()
	m, err := New(Options{Enabled: true, Image: testImage(t)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	machine, err := m.Machine(ctx, "test-session", workspace)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := machine.(*Docker)
	if !ok {
		t.Fatalf("Machine returned %T, want the docker implementation", machine)
	}
	if d.ID() == "" {
		t.Fatal("the machine reported no container id")
	}
	return m, d, workspace
}

// runIn executes one command line inside the machine the way the shell package does:
// ask the machine for the argv, run it here, read its output back.
func runIn(t *testing.T, d *Docker, dir, command string, env []string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	exe, args := d.Wrap("sh", []string{"-c", command}, RunOptions{Dir: dir, Env: env})
	cmd := exec.CommandContext(ctx, exe, args...)
	// The client is a host process and gets the host's environment, exactly as the
	// harness gives it: what must not arrive on the far side is the point.
	cmd.Env = os.Environ()
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String() + errOut.String(), nil
}

func TestContainerSeesTheWorkspaceAtItsOwnPath(t *testing.T) {
	_, d, workspace := newTestMachine(t)

	out, err := runIn(t, d, workspace, "pwd", nil)
	if err != nil {
		t.Fatalf("pwd: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != workspace {
		t.Fatalf("pwd inside = %q, want the same path it has out here: %q", strings.TrimSpace(out), workspace)
	}
	if d.Workspace() != workspace || !d.Contains(workspace) {
		t.Fatalf("the machine misremembers its mount: %q", d.Workspace())
	}

	// A file written in there is the same file out here, which is the whole reason the
	// mount keeps its own name: the file tools and the commands agree on paths, so a
	// path a read returned is a path a command can open without translation.
	if _, err := runIn(t, d, workspace, "echo written-in-there > marked.txt", nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "marked.txt"))
	if err != nil {
		t.Fatalf("a command in the container could not write the host's workspace: %v", err)
	}
	if strings.TrimSpace(string(data)) != "written-in-there" {
		t.Fatalf("file = %q", data)
	}
	// And the other way: a file the test wrote out here is readable in there.
	if err := os.WriteFile(filepath.Join(workspace, "from-here.txt"), []byte("host side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runIn(t, d, workspace, "cat from-here.txt", nil)
	if err != nil {
		t.Fatalf("cat: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != "host side" {
		t.Fatalf("cat = %q", out)
	}
}

func TestContainerCannotSeeTheHost(t *testing.T) {
	_, d, workspace := newTestMachine(t)

	// The credential is on this side of the boundary, in the environment a real
	// copher server holds, and a command in there must not be handed it.
	t.Setenv("COPHER_TEST_SECRET", "do-not-leak")
	out, err := runIn(t, d, workspace, "env | sort", CommandEnv("test-session"))
	if err != nil {
		t.Fatalf("env: %v\n%s", err, out)
	}
	if strings.Contains(out, "do-not-leak") || strings.Contains(out, "COPHER_TEST_SECRET") {
		t.Fatalf("the host environment reached a command in the container:\n%s", out)
	}
	for _, want := range []string{"COPHER_SANDBOX=1", "COPHER_SESSION=test-session", "HOME=/tmp"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the command was not told %q:\n%s", want, out)
		}
	}

	// Only the workspace is mounted, so a file elsewhere on the host is not a file in
	// there at all — the state directory with the sealed keys in it being the case
	// that matters.
	private := t.TempDir()
	if err := os.WriteFile(filepath.Join(private, "keys.txt"), []byte("sealed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runIn(t, d, workspace, "cat "+filepath.Join(private, "keys.txt"), nil); err == nil {
		t.Fatalf("a host file outside the workspace was readable in the container: %q", out)
	}
}

func TestContainerShellStaysAliveBetweenCommands(t *testing.T) {
	_, d, workspace := newTestMachine(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// What a persistent session does: standard input kept open, the interpreter
	// reading it, commands sent one after another. The directory and the variable are
	// the two things a session exists to keep.
	exe, args := d.Wrap("sh", []string{"-s"}, RunOptions{
		Dir:         workspace,
		Env:         CommandEnv("test-session"),
		Interactive: true,
	})
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Read on a goroutine so a burst of output cannot fill the pipe and stop the shell
	// while nobody is looking at it.
	collected := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, stdout)
		collected <- buf.String()
	}()
	// The quotes on the assignment are not decoration: `message=kept between calls` is
	// a prefix assignment for a command named `between`, which is not in the image, so
	// the variable stays empty and this test fails for a reason that has nothing to do
	// with the container.
	if _, err := io.WriteString(stdin, "cd /tmp\npwd\nmessage=\"kept between calls\"\necho $message\nexit\n"); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the shell exited with an error: %v", err)
	}
	out := <-collected
	if !strings.Contains(out, "/tmp") {
		t.Fatalf("the directory did not carry to the next command:\n%s", out)
	}
	if !strings.Contains(out, "kept between calls") {
		t.Fatalf("the variable did not carry to the next command:\n%s", out)
	}
}

func TestContainerFilesAndProgramLookup(t *testing.T) {
	_, d, workspace := newTestMachine(t)
	ctx := context.Background()

	dir, err := d.TempDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, "/tmp/") {
		t.Fatalf("TempDir = %q, want a path inside the container", dir)
	}
	file := dir + "/script.sh"
	if err := d.WriteFile(ctx, file, []byte("#!/bin/sh\necho ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runIn(t, d, workspace, "ls -l "+file+"; sh "+file, nil)
	if err != nil {
		t.Fatalf("the written file does not run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ran") {
		t.Fatalf("running the written file said: %q", out)
	}
	// The mode is the one that was asked for, which is what lets a script written by
	// Code Mode be executed by a command rather than only read.
	if !strings.Contains(out, "-rwxr-xr-x") && !strings.Contains(out, "rwxrwxrwx") {
		t.Fatalf("the mode was not set: %q", out)
	}
	if p, ok := d.LookPath(ctx, "sh"); !ok || p == "" {
		t.Fatal("the container's own shell was not found inside it")
	}
	if _, ok := d.LookPath(ctx, "copher-test-program-that-does-not-exist"); ok {
		t.Fatal("LookPath found a program that is not in the image")
	}
	// The scratch directory belongs to one run, and a run that leaves it behind is a
	// model that executes a hundred times in one session and fills the machine.
	if err := d.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := runIn(t, d, workspace, "ls "+dir, nil); err == nil {
		t.Fatalf("RemoveAll left %q behind: %s", dir, out)
	}
	if err := d.RemoveAll(ctx, "/"); err == nil {
		t.Fatal("RemoveAll must refuse the root of the container")
	}
}

func TestContainerProcessSpeaksOnItsStreams(t *testing.T) {
	_, d, workspace := newTestMachine(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// Code Mode's shape: a process whose standard input and output the harness speaks
	// on, and which is expected to finish when its input closes.
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inW.Close()
	defer outR.Close()
	defer inR.Close()
	defer outW.Close()

	cmd, err := d.Start(ctx, "sh", []string{"-c", "while read -r line; do echo \"got $line\"; done"}, ProcOptions{
		Dir:   workspace,
		Env:   CommandEnv("test-session"),
		Stdin: inR, Stdout: outW,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The ends the process owns are closed here or the reader never sees the end of
	// its output.
	inR.Close()
	outW.Close()

	go func() {
		_, _ = io.WriteString(inW, "first\nsecond\n")
		inW.Close()
	}()
	done := make(chan error, 1)
	var out bytes.Buffer
	go func() {
		_, err := io.Copy(&out, outR)
		done <- err
	}()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the process exited with an error: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "got first\ngot second\n" {
		t.Fatalf("the process answered %q", got)
	}
}

func TestContainerDeadlineIsEnforcedInIt(t *testing.T) {
	_, d, workspace := newTestMachine(t)
	if !d.hasTimeout {
		t.Skip("the test image has no coreutils timeout, so there is no deadline to enforce in there")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// sleep 30 under a one second boundary, run by a harness that is willing to wait
	// a minute: the command has to come back at the deadline the container was told
	// about, not at the end of a sleep the caller stopped listening to.
	exe, args := d.Wrap("sh", []string{"-c", "sleep 30"}, RunOptions{
		Dir:     workspace,
		Env:     CommandEnv("test-session"),
		Timeout: time.Second,
	})
	start := time.Now()
	out, err := exec.CommandContext(ctx, exe, args...).CombinedOutput()
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("a command that outlived its deadline returned no error after %s: %q", elapsed, out)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("the deadline took %s to bite, want about a second plus the kill grace", elapsed)
	}
}

func TestContainerIsTornDownWithItsSession(t *testing.T) {
	m, d, _ := newTestMachine(t)
	id := d.ID()
	m.CloseSession("test-session")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}}", id).CombinedOutput()
	if err == nil && strings.TrimSpace(string(out)) == "true" {
		t.Fatalf("container %s was still running after its session closed", id)
	}
}
