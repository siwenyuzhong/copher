package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/sandbox"
)

// fakeBox is a machine that keeps its container on the host: the scratch directory
// is a real temporary directory, so the interpreter the box resolves is a real node
// and a script written in there really runs. The point is not to pretend to be
// Docker — it is that every file and every process a run needs must be asked for on
// the far side, and this records what was asked, so a helper that quietly reached
// for os instead of the box is visible as a call that never happened.
type fakeBox struct {
	mu       sync.Mutex
	root     string
	dir      string
	files    []string
	looked   []string
	started  []startedRun
	removed  []string
	hasNode  bool
	tempErr  error
	writeErr error
}

type startedRun struct {
	exe     string
	args    []string
	dir     string
	stream  bool
	env     []string
	timeout time.Duration
}

func newFakeBox(t *testing.T) *fakeBox {
	t.Helper()
	b := &fakeBox{root: t.TempDir(), hasNode: true}
	// The scratch a container hands back is not on the host's tree; naming it
	// differently is what makes "did the harness use its own path" a testable claim.
	b.dir = filepath.Join(b.root, "container-tmp", "copher-codemode-abc123")
	return b
}

func (b *fakeBox) TempDir(context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tempErr != nil {
		return "", b.tempErr
	}
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return "", err
	}
	return b.dir, nil
}

func (b *fakeBox) WriteFile(_ context.Context, p string, data []byte, mode os.FileMode) error {
	b.mu.Lock()
	b.files = append(b.files, p)
	err := b.writeErr
	b.mu.Unlock()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(p, b.dir+"/") {
		return errors.New("a file was written outside the scratch directory the box handed back")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		return err
	}
	// The mode the run asked for is the mode the script's files have in there, and
	// os.WriteFile would have had the host's umask decide it instead.
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st.Mode().Perm() != mode.Perm() {
		return errors.New("the written file does not have the mode it was given")
	}
	return nil
}

func (b *fakeBox) RemoveAll(_ context.Context, p string) error {
	b.mu.Lock()
	b.removed = append(b.removed, p)
	b.mu.Unlock()
	return os.RemoveAll(p)
}

func (b *fakeBox) LookPath(_ context.Context, name string) (string, bool) {
	b.mu.Lock()
	b.looked = append(b.looked, name)
	has := b.hasNode
	b.mu.Unlock()
	if !has || name != "node" {
		return "", false
	}
	// The image's own node, which on this machine is the host's: the path is what the
	// container would answer, and the fake enters it by running it here.
	found, err := exec.LookPath("node")
	if err != nil {
		return "", false
	}
	return found, true
}

func (b *fakeBox) Start(ctx context.Context, exe string, args []string, opt sandbox.ProcOptions) (*exec.Cmd, error) {
	b.mu.Lock()
	streams := false
	if in, ok := opt.Stdin.(*os.File); ok && in != nil {
		if out, ok := opt.Stdout.(*os.File); ok && out != nil {
			if errOut, ok := opt.Stderr.(*os.File); ok && errOut != nil {
				streams = true
			}
		}
	}
	b.started = append(b.started, startedRun{
		exe: exe, args: args, dir: opt.Dir, stream: streams,
		env: append([]string(nil), opt.Env...), timeout: opt.Timeout,
	})
	b.mu.Unlock()
	if opt.Dir != b.dir {
		return nil, errors.New("the process was started in a directory the box never returned")
	}
	// A machine is given descriptors, and this is the part that would break silently:
	// a stream that is not a file makes the harness the thing that keeps the pipe open,
	// so the reader is never told the program finished.
	if !streams {
		return nil, fmt.Errorf("the process was not given three file descriptors: %#v", opt)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = opt.Dir
	cmd.Env = opt.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opt.Stdin, opt.Stdout, opt.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func (b *fakeBox) seen() (files, looked, removed []string, started []startedRun) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.files...), append([]string(nil), b.looked...),
		append([]string(nil), b.removed...), append([]startedRun(nil), b.started...)
}

func boxConfig(b *fakeBox) Config {
	cfg := testConfig()
	cfg.Box = b
	cfg.Scope = "ses_1"
	return cfg
}

// What a run inside a machine is *told* is a promise the boundary makes, not a detail:
// the same allowlist every other command in there gets, the marker that says this is
// Code Mode, and a deadline the container enforces itself. None of it is in the host's
// environment, and copying that is the failure this test is written against — an empty
// env here means `docker exec` inherits the image's and says nothing about who asked.
func TestRunInABoxIsToldWhereItIs(t *testing.T) {
	requireNode(t)
	b := newFakeBox(t)
	cfg := boxConfig(b)
	cfg.Timeout = 90 * time.Second
	t.Setenv("COPHER_TEST_SECRET", "do-not-leak")
	if _, err := Run(context.Background(), cfg, &fakeHost{}, `export default 1;`); err != nil {
		t.Fatal(err)
	}
	_, _, _, started := b.seen()
	if len(started) != 1 {
		t.Fatalf("started = %v", started)
	}
	env := strings.Join(started[0].env, "\n")
	for _, want := range []string{
		"CODEMODE=1", "NODE_OPTIONS=", "COPHER_SANDBOX=1", "COPHER_SESSION=ses_1", "HOME=/tmp",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("the script was not given %q: %q", want, env)
		}
	}
	if strings.Contains(env, "do-not-leak") || strings.Contains(env, "COPHER_TEST_SECRET") {
		t.Errorf("the host's environment reached the box: %q", env)
	}
	if strings.Contains(env, "PATH=") {
		t.Errorf("the host's PATH was forwarded into the box: %q", env)
	}
	// The deadline travels to the far side, where it is enforced by the image's own
	// timeout: killing the docker client on this side does not kill what it started.
	if started[0].timeout != 90*time.Second {
		t.Errorf("timeout = %v, want the run's own deadline asked for in there too", started[0].timeout)
	}
}

func TestRunInABoxAsksTheBoxForEverything(t *testing.T) {
	requireNode(t)
	b := newFakeBox(t)
	host := &fakeHost{}
	res, err := Run(context.Background(), boxConfig(b), host, `
const twice = await tools.add({ a: 2, b: 3 });
console.log("in a machine");
export default { twice };
`)
	if err != nil {
		t.Fatalf("run: %v (console %q)", err, res.Console)
	}
	var got struct {
		Twice map[string]any `json:"twice"`
	}
	if err := json.Unmarshal(res.Value, &got); err != nil {
		t.Fatalf("value %s: %v", res.Value, err)
	}
	if got.Twice["sum"] != float64(5) {
		t.Fatalf("a tool call did not come back through the host: %+v", got.Twice)
	}
	if !strings.Contains(res.Console, "in a machine") {
		t.Fatalf("console = %q, want what the script printed in there", res.Console)
	}

	files, looked, removed, started := b.seen()
	// Three generated files, in the directory the box named, with the container's own
	// separators: a host path that never crossed the boundary is a file the script
	// cannot import.
	if len(files) != 3 {
		t.Fatalf("the box was written to %d times, want the three generated files: %v", len(files), files)
	}
	for _, want := range []string{"shim.mjs", "user.mjs", "main.mjs"} {
		var hit bool
		for _, p := range files {
			if strings.HasSuffix(p, want) && strings.HasPrefix(p, b.dir+"/") {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s was not written inside the box's scratch directory: %v", want, files)
		}
	}
	if len(looked) != 1 || looked[0] != "node" {
		t.Fatalf("the interpreter was looked up as %v, want the image's node by name", looked)
	}
	if len(started) != 1 {
		t.Fatalf("the box was asked to start %d processes, want one: %v", len(started), started)
	}
	if !strings.HasSuffix(started[0].args[len(started[0].args)-1], "main.mjs") {
		t.Fatalf("node was told to run %v", started[0].args)
	}
	// The scratch belongs to the run, not to the machine: a model that executes a
	// hundred times in one session must not leave a hundred directories behind.
	if len(removed) != 1 || removed[0] != b.dir {
		t.Fatalf("the box was asked to remove %v, want only the run's scratch", removed)
	}
	if _, err := os.Stat(b.dir); !os.IsNotExist(err) {
		t.Fatalf("the scratch directory survived the run")
	}
	// And the streams the harness speaks on arrived as descriptors, which is the only
	// shape that lets node see the end of its input.
	if !started[0].stream {
		t.Fatal("the process in the box was not given file descriptors")
	}
}

func TestRunInABoxLooksTheInterpreterUpInThere(t *testing.T) {
	requireNode(t)
	b := newFakeBox(t)
	cfg := boxConfig(b)
	// An unset interpreter is the image's node, found by name on the far side; the
	// host's PATH is never consulted for a script that runs in there.
	if _, err := Run(context.Background(), cfg, &fakeHost{}, `export default 1;`); err != nil {
		t.Fatal(err)
	}
	_, looked, _, started := b.seen()
	if len(looked) != 1 || looked[0] != "node" {
		t.Fatalf("looked up %v, want the name the image answers to", looked)
	}
	found, _ := exec.LookPath("node")
	if len(started) != 1 || started[0].exe != found {
		t.Fatalf("started %v, want the interpreter the box resolved", started)
	}

	// A path in the configuration names a program on this machine, and inside a
	// container it is a string nothing can open. It is still asked of the image rather
	// than used here, so a host path cannot become the escape.
	b2 := newFakeBox(t)
	cfg2 := boxConfig(b2)
	cfg2.Node = filepath.Join(filepath.Dir(found), "node-not-in-the-image")
	if _, err := Run(context.Background(), cfg2, &fakeHost{}, `export default 1;`); err == nil ||
		!strings.Contains(err.Error(), "container image") {
		t.Fatalf("err = %v, want it to say the image has no such interpreter", err)
	}
	_, looked2, _, started2 := b2.seen()
	if len(looked2) != 1 || looked2[0] != cfg2.Node {
		t.Fatalf("looked up %v, want the configured name asked of the image", looked2)
	}
	if len(started2) != 0 {
		t.Fatalf("a process was started although the image has no interpreter: %v", started2)
	}
}

func TestRunInABoxWithoutNodeSaysSo(t *testing.T) {
	b := newFakeBox(t)
	b.hasNode = false
	_, err := Run(context.Background(), boxConfig(b), &fakeHost{}, `export default 1;`)
	if err == nil {
		t.Fatal("a script with no interpreter must not report success")
	}
	if !strings.Contains(err.Error(), "container image") {
		t.Fatalf("err = %v, want it to say which side is missing node", err)
	}
	// The host's node is on PATH — that is what Available() would have found — and is
	// not used: running the script here is the failure this whole branch exists to
	// avoid.
	_, _, removed, started := b.seen()
	if len(started) != 0 {
		t.Fatalf("a process was started despite no interpreter: %v", started)
	}
	if len(removed) != 1 {
		t.Fatalf("the scratch was left behind: %v", removed)
	}
}

func TestRunInABoxReportsWhatTheBoxCouldNotDo(t *testing.T) {
	b := newFakeBox(t)
	b.tempErr = errors.New("no space left in the container")
	if _, err := Run(context.Background(), boxConfig(b), &fakeHost{}, `export default 1;`); err == nil ||
		!strings.Contains(err.Error(), "no space left") {
		t.Fatalf("err = %v, want the box's own failure", err)
	}

	b2 := newFakeBox(t)
	b2.writeErr = errors.New("the filesystem is read-only")
	if _, err := Run(context.Background(), boxConfig(b2), &fakeHost{}, `export default 1;`); err == nil ||
		!strings.Contains(err.Error(), "read-only") {
		t.Fatalf("err = %v, want the box's own failure", err)
	}
	_, _, _, started := b2.seen()
	if len(started) != 0 {
		t.Fatal("a script was run whose files could not be written")
	}
}

func TestRunInABoxTimesOutTogether(t *testing.T) {
	requireNode(t)
	b := newFakeBox(t)
	cfg := boxConfig(b)
	cfg.Timeout = 400 * time.Millisecond
	// A tool call that outlives the run is the case where a container process has to
	// die with the request rather than keep a machine busy after it.
	host := &fakeHost{slow: 10 * time.Second}
	res, err := Run(context.Background(), cfg, host, `
const slow = await tools.slow({});
export default { slow };
`)
	if err == nil {
		t.Fatalf("a script that never finished returned %+v", res)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	// The cancel reaches the process through the command the box built, and the run's
	// scratch is removed even though the script was still running.
	if _, _, removed, _ := b.seen(); len(removed) != 1 {
		t.Fatalf("the scratch was not removed after a timeout: %v", removed)
	}
}
