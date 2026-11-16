package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A shell script that answers like the docker CLI without touching a daemon. What
// these tests care about is the command line the manager builds: the flags are the
// policy, and a flag that quietly disappeared is a promise broken with no output to
// show for it. Against a live daemon the same facts are checked from the inside
// (container_test.go); here they are checked from the outside, on every machine.
const fakeDockerScript = `#!/bin/sh
log="$FAKE_DOCKER_LOG"
if [ -n "$log" ]; then
  for a in "$@"; do printf '\037%s' "$a" >>"$log"; done
  printf '\n' >>"$log"
fi
case "$1" in
version) echo "fake-docker 0.1"; exit 0 ;;
run)
  if [ -n "$FAKE_DOCKER_RUN_FAIL" ]; then echo "docker: Error response from daemon: no such image" >&2; exit 1; fi
  echo "cafe0123deadbeef"
  exit 0
  ;;
inspect) echo "${FAKE_DOCKER_RUNNING:-true}"; exit 0 ;;
logs) echo "sh: can't execute: No such file or directory"; exit 0 ;;
stop) exit 0 ;;
rm) exit 0 ;;
exec)
  # The program a lookup or a command asks for is the last word of the argv, and the
  # image's contents are the only thing a probe can answer about.
  for a in "$@"; do last="$a"; done
  case ":${FAKE_DOCKER_HAS:-sh:timeout:node}:" in
  *":$last:"*) echo "/usr/bin/$last"; exit 0 ;;
  esac
  echo "not found" >&2
  exit 1
  ;;
esac
echo "fake docker: unhandled $*" >&2
exit 1
`

// fakeDocker is a manager whose docker binary is that script, plus the log of every
// argv it was called with.
type fakeDocker struct {
	bin string
	log string
}

// records is one entry per invocation, split on the argument boundaries, so an
// assertion reads as "the run had --network none" rather than as a substring of a
// line where two arguments blended into one. The program's own name is not in the
// entry — the script logs "$@" — so the first element is the subcommand.
func (f *fakeDocker) records(t *testing.T) [][]string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		line = strings.TrimPrefix(line, "\x1f")
		if line == "" {
			continue
		}
		out = append(out, strings.Split(line, "\x1f"))
	}
	return out
}

// runs returns the argv of every `docker run` this fake was asked for.
func (f *fakeDocker) runs(t *testing.T) [][]string {
	t.Helper()
	var out [][]string
	for _, argv := range f.records(t) {
		if len(argv) > 0 && argv[0] == "run" {
			out = append(out, argv)
		}
	}
	return out
}

func (f *fakeDocker) flag(t *testing.T, argv []string, name string) string {
	t.Helper()
	for i, a := range argv {
		if a == name && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	t.Fatalf("%q is not in the docker run argv: %v", name, argv)
	return ""
}

func (f *fakeDocker) has(t *testing.T, argv []string, want string) {
	t.Helper()
	for _, a := range argv {
		if a == want {
			return
		}
	}
	t.Fatalf("%q is missing from the docker run argv: %v", want, argv)
}

// newFakeManager starts a manager against the fake CLI. The image is fixed rather
// than alpine: nothing here reaches a registry, and the name is only echoed back
// into the argv under test.
func newFakeManager(t *testing.T, mutate func(*Options)) (*Manager, *fakeDocker) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a POSIX shell script, and a Windows host is refused anyway")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(fakeDockerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	t.Setenv("FAKE_DOCKER_LOG", log)
	opts := Options{Enabled: true, Image: "copher-sandbox:test", Docker: bin}
	if mutate != nil {
		mutate(&opts)
	}
	m, err := New(opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	f := &fakeDocker{bin: bin, log: log}
	return m, f
}

func machineFor(t *testing.T, m *Manager, session, workspace string) *Docker {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	machine, err := m.Machine(ctx, session, workspace)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := machine.(*Docker)
	if !ok {
		t.Fatalf("Machine returned %T", machine)
	}
	return d
}

// A kill is a second `docker exec`, and this is the half that can be checked without a
// daemon: which machine it goes to, and whether the token is handed over as data rather
// than pasted into the program text. The other half — that the scan finds the process and
// the group it belongs to — is checked against a live daemon in internal/shell. It is
// worth checking here at all because the first version of this kill called Wait without
// Start, which does nothing and returns an error nobody looked at: every kill on every
// machine reported success and nothing anywhere died.
func TestKillPeerAsksTheDaemonToStopThatCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a POSIX shell script, and a Windows host is refused anyway")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(fakeDockerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	t.Setenv("FAKE_DOCKER_LOG", log)

	d := &Docker{bin: bin, id: "abc123", workspace: "/srv/app"}
	exe, args := d.Wrap("sh", []string{"-c", "sleep 300"}, RunOptions{})
	cmd := exec.Command(exe, args...)
	if !KillPeer(cmd) {
		t.Fatal("a command built by Wrap was not recognised as a container client")
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the kill never reached the docker CLI: %v", err)
	}
	// The script argument is multi-line, so the log is split on the argument boundary
	// rather than one call per line: the fields are the argv of everything that ran.
	// The log ends each call with a newline, and that newline lands inside the last
	// argument rather than between records, so it is not part of what was passed.
	fields := strings.Split(string(data), "\x1f")
	for i, f := range fields {
		fields[i] = strings.TrimSuffix(f, "\n")
	}
	if _, needle, _ := tokenFromArgs(cmd.Args); needle == "" {
		t.Fatal("the wrapped command carries no token to look for")
	} else {
		var asData int
		for i, f := range fields {
			if f == needle {
				asData++
				// `sh -c <script> sh <needle>` — the token arrives where $1 is read
				// from, which is the only reason the script can be a constant.
				if i == 0 || fields[i-1] != "sh" {
					t.Fatalf("the token is not the argument after the shell's own name: %q", fields[max(0, i-1):i+2])
				}
			}
			if strings.Contains(f, "t=$1") && strings.Contains(f, needle) {
				t.Fatal("the token was pasted into the script instead of passed to it")
			}
		}
		if asData != 1 {
			t.Fatalf("the token appears as an argument %d times, want once", asData)
		}
	}
	// It is aimed at the container the token names, and nothing else: a kill that
	// dropped the container would be a docker error, and one that used the wrong id
	// would signal somebody else's command.
	var execs, targets int
	for _, f := range fields {
		switch f {
		case "exec":
			execs++
		case "abc123":
			targets++
		}
	}
	if execs != 1 {
		t.Fatalf("the kill asked for %d docker exec calls, want exactly one", execs)
	}
	if targets < 1 {
		t.Fatal("the kill did not say which container to enter")
	}
	// A kill is not a configured environment: re-sending the -e flags would let the
	// kill itself change what the command sees.
	for _, f := range fields {
		if f == "-e" {
			t.Fatal("the kill carries an environment")
		}
	}
	// Calling it twice is the normal case — a killed shell is reaped and then removed —
	// and the second must still be aimed at the same command rather than at nothing.
	if !KillPeer(cmd) {
		t.Fatal("the second kill stopped recognising the same command")
	}
}

func TestDockerRunCarriesTheWholePolicy(t *testing.T) {
	m, f := newFakeManager(t, nil)
	workspace := t.TempDir()
	d := machineFor(t, m, "s1", workspace)

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("docker run was asked for %d times, want one container per session and workspace", len(runs))
	}
	argv := runs[0]
	// Detached, auto-removing, with a real init: a shell that exits is a container
	// that must not be restarted by anything but the manager.
	f.has(t, argv, "-d")
	f.has(t, argv, "--rm")
	f.has(t, argv, "--init")
	f.has(t, argv, "--cap-drop")
	if f.flag(t, argv, "--cap-drop") != "ALL" {
		t.Fatal("capabilities must all be dropped")
	}
	f.has(t, argv, "--security-opt")
	if !strings.Contains(strings.Join(argv, " "), " no-new-privileges") {
		t.Fatalf("a command could still gain privileges: %v", argv)
	}
	// The defaults that are the point of the feature: no network, and ceilings on
	// memory, CPU and process count.
	if got := f.flag(t, argv, "--network"); got != "none" {
		t.Fatalf("--network = %q, want none", got)
	}
	if got := f.flag(t, argv, "--memory"); got != "4g" {
		t.Fatalf("--memory = %q", got)
	}
	if got := f.flag(t, argv, "--pids-limit"); got != "512" {
		t.Fatalf("--pids-limit = %q", got)
	}
	if got := f.flag(t, argv, "--cpus"); got != "2" {
		t.Fatalf("--cpus = %q", got)
	}
	if got := f.flag(t, argv, "--user"); got != fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) {
		t.Fatalf("--user = %q, want the caller so files in the mount stay theirs", got)
	}
	// The same path on both sides, which is what lets a path from a file tool be
	// used by a command without translation.
	want := "type=bind,source=" + workspace + ",target=" + workspace
	if got := f.flag(t, argv, "--mount"); got != want {
		t.Fatalf("--mount = %q, want %q", got, want)
	}
	if got := f.flag(t, argv, "--workdir"); got != workspace {
		t.Fatalf("--workdir = %q, want the command to start in the workspace", got)
	}
	if got := f.flag(t, argv, "--name"); !strings.HasPrefix(got, "copher-") {
		t.Fatalf("--name = %q, want a name the manager owns", got)
	}
	if got := f.flag(t, argv, "--entrypoint"); got != "/bin/sh" {
		t.Fatalf("--entrypoint = %q, want the image's shell so any image works", got)
	}
	// The labels are how a person sees what this process created, and how CloseSession
	// could be written at all.
	labels := ""
	for _, a := range argv {
		if strings.HasPrefix(a, "copher.") {
			labels += a + " "
		}
	}
	for _, want := range []string{"copher.managed=1", "copher.session=s1", "copher.workspace=" + workspace} {
		if !strings.Contains(labels, want) {
			t.Fatalf("the container is not labelled %q: %s", want, labels)
		}
	}
	// The locale is set once for the machine instead of on every command, because a
	// C-locale container turns every non-ASCII filename into question marks.
	envs := strings.Join(argv, " ")
	for _, want := range []string{"HOME=/tmp", "TMPDIR=/tmp", "LC_ALL=C.UTF-8"} {
		if !strings.Contains(envs, want) {
			t.Fatalf("the container was not given %q: %v", want, argv)
		}
	}
	if d.ID() != "cafe0123deadbeef" {
		t.Fatalf("ID = %q, want what docker run printed", d.ID())
	}
	if d.Workspace() != workspace {
		t.Fatalf("Workspace = %q", d.Workspace())
	}
	if !d.hasTimeout {
		t.Fatal("the image was probed as having no timeout although the fake CLI has one")
	}
}

func TestContainerIsReusedAndRenamedPerWorkspace(t *testing.T) {
	m, f := newFakeManager(t, nil)
	ws1 := t.TempDir()
	ws2 := t.TempDir()

	first := machineFor(t, m, "s1", ws1)
	second := machineFor(t, m, "s1", ws1)
	if first != second {
		t.Fatal("the same session and workspace got two machines: cd and installed packages would not survive")
	}
	if got := len(f.runs(t)); got != 1 {
		t.Fatalf("docker run was asked for %d times, want the container to be reused", got)
	}
	// A worktree of the same session is a different writable root, so it is a
	// different machine — and the name has to differ, or Docker refuses the second
	// container for what is really two sandboxes.
	other := machineFor(t, m, "s1", ws2)
	if other == first {
		t.Fatal("two workspaces shared one container")
	}
	runs := f.runs(t)
	if len(runs) != 2 {
		t.Fatalf("docker run was asked for %d times, want one per workspace", len(runs))
	}
	a := f.flag(t, runs[0], "--name")
	b := f.flag(t, runs[1], "--name")
	if a == b {
		t.Fatalf("both containers are named %q", a)
	}
	// Another session in the same directory is another machine too: nothing of one
	// conversation's environment belongs to the next one.
	next := machineFor(t, m, "s2", ws1)
	if next == first || next == other {
		t.Fatal("two sessions shared a container")
	}
	if got := len(f.runs(t)); got != 3 {
		t.Fatalf("docker run was asked for %d times, want one per session and workspace", got)
	}
	names := map[string]bool{}
	for _, argv := range f.runs(t) {
		name := f.flag(t, argv, "--name")
		if names[name] {
			t.Fatalf("two sandboxes are named %q, so the second would never start", name)
		}
		names[name] = true
	}
}

func TestReadOnlyStillGivesTheCommandSomewhereToWrite(t *testing.T) {
	m, f := newFakeManager(t, func(o *Options) {
		o.ReadOnly = true
		o.Network = "bridge"
		o.Memory = "1g"
		o.CPUs = 0.5
		o.PidsLimit = 64
		o.User = "1001:1001"
		o.Env = []string{"PIP_CACHE_DIR=/tmp/pip"}
		o.ExtraArgs = []string{"--ulimit", "fsize=1048576"}
	})
	machineFor(t, m, "s1", t.TempDir())
	argv := f.runs(t)[0]
	f.has(t, argv, "--read-only")
	// The root is read-only, so the two places a command writes anyway must be
	// mounts: the workspace and the scratch that HOME and TMPDIR name.
	var tmpfs []string
	for i, a := range argv {
		if a == "--tmpfs" && i+1 < len(argv) {
			tmpfs = append(tmpfs, argv[i+1])
		}
	}
	if len(tmpfs) != 2 || !strings.HasPrefix(tmpfs[0], "/tmp:rw") {
		t.Fatalf("--tmpfs = %v, want a writable /tmp and /var/tmp", tmpfs)
	}
	if got := f.flag(t, argv, "--network"); got != "bridge" {
		t.Fatalf("--network = %q", got)
	}
	if got := f.flag(t, argv, "--cpus"); got != "0.5" {
		t.Fatalf("--cpus = %q, want the number as it was written", got)
	}
	if got := f.flag(t, argv, "--user"); got != "1001:1001" {
		t.Fatalf("--user = %q", got)
	}
	// Configured environment and extra arguments land before the image; anything
	// after it would be a command the container runs instead of a flag.
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, " --env PIP_CACHE_DIR=/tmp/pip ") {
		t.Fatalf("container.env did not reach the machine: %v", argv)
	}
	ulimit := strings.Index(joined, "--ulimit")
	image := strings.Index(joined, "copher-sandbox:test")
	if ulimit < 0 || image < 0 || ulimit > image {
		t.Fatalf("extraArgs must come before the image: %q", joined)
	}
}

func TestAContainerThatCannotStartIsAnError(t *testing.T) {
	// The daemon refusing the run is the case the whole design turns on: the answer
	// has to be an error, never a command that quietly ran on the host.
	m, f := newFakeManager(t, nil)
	t.Setenv("FAKE_DOCKER_RUN_FAIL", "1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := m.Machine(ctx, "s1", t.TempDir()); err == nil {
		t.Fatal("a refused docker run must fail the request")
	} else if !strings.Contains(err.Error(), "container start failed") {
		t.Fatalf("err = %v", err)
	}

	// `docker run -d` reports success for a container that dies at once — a missing
	// shell, an image without sleep, a user that does not exist. The inspect is what
	// turns that into an error, and the logs are what says why.
	t.Setenv("FAKE_DOCKER_RUN_FAIL", "")
	t.Setenv("FAKE_DOCKER_RUNNING", "false")
	if _, err := m.Machine(ctx, "s1", t.TempDir()); err == nil {
		t.Fatal("a container that exited immediately must fail the request")
	} else if !strings.Contains(err.Error(), "exited immediately") {
		t.Fatalf("err = %v", err)
	}
	// And the failed attempt is not kept: the next call tries again rather than
	// handing back a dead machine forever.
	t.Setenv("FAKE_DOCKER_RUNNING", "true")
	if _, err := m.Machine(ctx, "s1", t.TempDir()); err != nil {
		t.Fatalf("after a failed start the next one should work: %v", err)
	}
	var stopped int
	for _, argv := range f.records(t) {
		if len(argv) > 0 && (argv[0] == "stop" || argv[0] == "rm") {
			stopped++
		}
	}
	if stopped == 0 {
		t.Fatal("a container that failed to start was left behind")
	}
}

func TestCloseSessionStopsItsOwnContainers(t *testing.T) {
	m, f := newFakeManager(t, nil)
	ws := t.TempDir()
	machineFor(t, m, "keep", ws)
	machineFor(t, m, "drop", ws)
	machineFor(t, m, "drop", t.TempDir())

	m.CloseSession("drop")
	var removed []string
	for _, argv := range f.records(t) {
		if len(argv) > 1 && argv[0] == "rm" {
			removed = append(removed, argv[len(argv)-1])
		}
	}
	if len(removed) != 2 {
		t.Fatalf("CloseSession removed %d containers, want the two of that session: %v", len(removed), removed)
	}
	// The session that stayed is still usable, and its machine is the same object.
	if _, err := m.Machine(context.Background(), "keep", ws); err != nil {
		t.Fatal(err)
	}
	// The session that closed gets a fresh container when it comes back, because a
	// container it owned is gone and a dead one must not be handed out again.
	before := len(f.runs(t))
	if _, err := m.Machine(context.Background(), "drop", ws); err != nil {
		t.Fatal(err)
	}
	if len(f.runs(t)) != before+1 {
		t.Fatal("a closed session's container was reused instead of replaced")
	}
	m.Close()
	if !m.closed {
		t.Fatal("Close did not mark the manager closed")
	}
}

func TestAnImageWithoutTimeoutIsProbedOnce(t *testing.T) {
	// The image not having coreutils timeout costs a convenience and not the
	// isolation, but it must be known rather than guessed: an argv that runs the word
	// "timeout" in an image without it is an error instead of a sandbox.
	t.Setenv("FAKE_DOCKER_HAS", "sh:node")
	m, f := newFakeManager(t, nil)
	d := machineFor(t, m, "s1", t.TempDir())
	if d.hasTimeout {
		t.Fatal("the image was read as having timeout although the lookup failed")
	}
	exe, args := d.Wrap("sh", []string{"-c", "sleep 5"}, RunOptions{Timeout: time.Minute})
	if joined := strings.Join(append([]string{exe}, args...), " "); strings.Contains(joined, "timeout") {
		t.Fatalf("the command names a program the image does not have: %q", joined)
	}
	// The answer is recorded at creation, not asked again on every command.
	probes := 0
	for _, argv := range f.records(t) {
		if len(argv) > 0 && argv[0] == "exec" {
			probes++
		}
	}
	if probes != 1 {
		t.Fatalf("the image was probed %d times, want once", probes)
	}
}
