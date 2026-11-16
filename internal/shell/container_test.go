//go:build unix

package shell

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/sandbox"
)

// box is a machine that enters its container by running the very same argv here.
// The point is not to pretend Docker is present: it is to have this package's own
// half of the boundary — the launcher's rewrite, the missing fourth descriptor, the
// command line that reads from nowhere — exercised by real processes, with the
// options each command was given recorded for inspection.
type box struct {
	mu        sync.Mutex
	workspace string
	last      sandbox.RunOptions
	calls     int
}

func (b *box) ID() string                  { return "box" }
func (b *box) Workspace() string           { return b.workspace }
func (b *box) Close(context.Context) error { return nil }

func (b *box) Contains(path string) bool {
	return path == b.workspace || strings.HasPrefix(path, b.workspace+string(filepath.Separator))
}

func (b *box) Wrap(exe string, args []string, opt sandbox.RunOptions) (string, []string) {
	b.mu.Lock()
	b.last, b.calls = opt, b.calls+1
	b.mu.Unlock()
	return exe, args
}

func (b *box) Start(ctx context.Context, exe string, args []string, opt sandbox.ProcOptions) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = opt.Dir
	cmd.Env = opt.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opt.Stdin, opt.Stdout, opt.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// The rest of Machine is what Code Mode uses, and those paths have their own tests
// against a real container; this box exists for the shell's protocol.
func (b *box) TempDir(context.Context) (string, error) {
	return "", errUnusedHere
}
func (b *box) WriteFile(context.Context, string, []byte, os.FileMode) error {
	return errUnusedHere
}
func (b *box) RemoveAll(context.Context, string) error { return errUnusedHere }
func (b *box) LookPath(context.Context, string) (string, bool) {
	return "", false
}

var errUnusedHere = errors.New("this box does not carry files")

func (b *box) seen() sandbox.RunOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

// containerLauncher is a launcher that reaches the platform interpreter through a
// box stood at dir, which is what every tool call gets.
func containerLauncher(t *testing.T, dir string) (*Launcher, *box) {
	t.Helper()
	b := &box{workspace: dir}
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	return l.WithContainer(b, dir, "ses_test", 30*time.Second), b
}

func TestWithContainerCarriesThePolicyNotTheReceiver(t *testing.T) {
	dir := t.TempDir()
	plain, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	b := &box{workspace: dir}
	l := plain.WithContainer(b, dir, "ses_test", 5*time.Second)
	if l == plain {
		t.Fatal("the shared launcher was modified: every session would get this container")
	}
	if !l.InContainer() || !l.NoCommandFD3 {
		t.Fatalf("launcher = %+v, want it marked as a container launcher", l)
	}
	if plain.InContainer() {
		t.Fatal("the receiver was marked too")
	}
	if l.ContainerRun.Dir != dir || l.ContainerRun.Timeout != 5*time.Second {
		t.Fatalf("ContainerRun = %+v, want the directory and the deadline", l.ContainerRun)
	}
	env := strings.Join(l.ContainerRun.Env, " ")
	if !strings.Contains(env, "COPHER_SESSION=ses_test") || !strings.Contains(env, "COPHER_SANDBOX=1") {
		t.Fatalf("Env = %q, want the scope and the marker", env)
	}
	if strings.Contains(env, "PATH=") {
		t.Fatalf("Env = %q, want the host's PATH left out", env)
	}
	// A machine that cannot see the directory is not a launcher worth handing back,
	// and the caller finds that out here rather than the command finding it out.
	if b.Contains(filepath.Dir(dir)) {
		t.Fatal("the box claims a directory above its workspace")
	}
}

func TestContainerOneShotRunsAndKeepsItsBoundary(t *testing.T) {
	dir := t.TempDir()
	l, b := containerLauncher(t, dir)
	// The process sandbox is what a host command would get. Handed to a container
	// launcher it must be ignored, because that profile would be drawn around the
	// client reaching the machine rather than around the command.
	exe, args, err := l.SandboxOneShot(NewSandbox("strict", dir, false), "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(append([]string{exe}, args...), " "), "sandbox-exec") {
		t.Fatalf("a process profile was applied on top of the container: %s %v", exe, args)
	}
	opt := b.seen()
	if opt.Dir != dir || opt.Timeout != 30*time.Second {
		t.Fatalf("RunOptions = %+v, want the standing policy carried into this command", opt)
	}
	if opt.Interactive || opt.TTY {
		t.Fatalf("a one-shot command asked for a terminal: %+v", opt)
	}
	out := runArgv(t, exe, args, dir)
	if !strings.Contains(out, "hi") {
		t.Fatalf("output = %q", out)
	}
}

func runArgv(t *testing.T, exe string, args []string, dir string) string {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", exe, args, err, data)
	}
	return string(data)
}

func TestContainerSessionRunsCommandsAndHasNoInputToType(t *testing.T) {
	dir := t.TempDir()
	l, _ := containerLauncher(t, dir)
	m := NewSessions()
	t.Cleanup(func() { m.RemoveAll() })
	s, err := m.Start(context.Background(), Options{
		Scope:    "ses_test",
		Cwd:      dir,
		Launcher: l,
		// The launcher is in a machine, so this profile is not applied; passing it is
		// exactly what the tool layer does, and the session has to make that choice.
		Sandbox: NewSandbox("workspace", dir, false),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	res, err := s.Run(context.Background(), "echo in-a-container", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Running || !strings.Contains(res.Output, "in-a-container") {
		t.Fatalf("Run = %+v", res)
	}

	// The difference the boundary makes: a command that reads a line has no fourth
	// descriptor to read it from, so it is given /dev/null instead. The marker line
	// that follows it on the shell's stdin belongs to the shell — had the command been
	// allowed to read the command stream, it would have eaten that marker and the
	// session would never report the command finished.
	res, err = s.Run(context.Background(), "cat", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Running {
		t.Fatalf("cat is still running: the command was handed the marker as its input\n%s", res.Output)
	}

	// And typing into a running program has no way to arrive, which has to be said
	// out loud rather than swallowed.
	if err := s.Write("y\n"); !errors.Is(err, ErrNoStdin) {
		t.Fatalf("Write = %v, want ErrNoStdin", err)
	}
	// The shell is alive: it is the input stream that is missing, not the session.
	res, err = s.Run(context.Background(), "echo still-here", 10*time.Second)
	if err != nil || !strings.Contains(res.Output, "still-here") {
		t.Fatalf("the shell stopped working after a refused Write: %+v %v", res, err)
	}
}

func TestContainerTerminalAsksForATerminalInThere(t *testing.T) {
	dir := t.TempDir()
	b := &box{workspace: dir}
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	m := NewTerminals()
	t.Cleanup(func() { m.RemoveAll() })
	term, err := m.Spawn(context.Background(), SpawnOptions{
		Scope:     "ses_test",
		Command:   "echo on-a-terminal",
		Cwd:       dir,
		Launcher:  l,
		Container: b,
		// A profile alongside the machine is the configuration's mistake, not this
		// code's: the container is the wider wall and the profile stays unused.
		Sandbox: NewSandbox("strict", dir, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	text := waitFor(t, term, "on-a-terminal")
	if !strings.Contains(text, "on-a-terminal") {
		t.Fatalf("output = %q", text)
	}
	opt := b.seen()
	if !opt.TTY || !opt.Interactive {
		t.Fatalf("RunOptions = %+v, want -it: a terminal you cannot type into is a display", opt)
	}
	if opt.Dir != dir {
		t.Fatalf("Dir = %q, want the tab's directory", opt.Dir)
	}
	if opt.Timeout != 0 {
		t.Fatalf("Timeout = %v, want none: a terminal outlives any one command", opt.Timeout)
	}
	if !strings.Contains(strings.Join(opt.Env, " "), "COPHER_SESSION=ses_test") {
		t.Fatalf("Env = %v, want the scope named", opt.Env)
	}
}

func TestContainerAndProcessSandboxAreAlternatives(t *testing.T) {
	dir := t.TempDir()
	b := &box{workspace: dir}
	l, err := LauncherFor("")
	if err != nil {
		t.Fatal(err)
	}
	cl := l.WithContainer(b, dir, "ses_test", 0)
	// Without a machine the profile is applied, which is the behaviour every existing
	// test depends on; with one, the argv is the interpreter's own.
	exe, args, err := cl.SandboxOneShot(NewSandbox("strict", dir, false), "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if exe != l.Exe {
		t.Fatalf("exe = %q, want the interpreter itself: %q", exe, l.Exe)
	}
	host, hostArgs, err := l.SandboxOneShot(NewSandbox("strict", dir, false), "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if host == exe && strings.Join(hostArgs, " ") == strings.Join(args, " ") {
		t.Fatal("the profile was skipped on the host path too, so nothing is confined there")
	}
}
