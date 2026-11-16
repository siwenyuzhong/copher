package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/codemode"
	"copher/internal/config"
	"copher/internal/sandbox"
	"copher/internal/shell"
	"copher/internal/testenv"
)

// The container's edge is decided here, in the layer that owns the tools: which
// boundary a command gets, whether the offer of Code Mode depends on the host having
// node or on the image having it, and what happens to a command asked to stand
// outside the mount. The fake below answers like the docker CLI so these decisions
// can be watched on a machine with no daemon.
const fakeDocker = `#!/bin/sh
log="$FAKE_DOCKER_LOG"
if [ -n "$log" ]; then
  for a in "$@"; do printf '\037%s' "$a" >>"$log"; done
  printf '\n' >>"$log"
fi
case "$1" in
version) echo "fake-docker 0.1"; exit 0 ;;
run) echo "cafe0123deadbeef"; exit 0 ;;
inspect) echo "true"; exit 0 ;;
logs) exit 0 ;;
stop|rm) exit 0 ;;
exec)
  # Past the flags and the container id lies the command.
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
    -i | -t | -it | -ti) shift ;;
    -w | -e | -u) shift 2 ;;
    cafe0123deadbeef) shift; break ;;
    *) shift ;;
    esac
  done
  [ "$1" = timeout ] && shift 4
  if [ $# -lt 2 ]; then echo "fake docker: nothing to run" >&2; exit 1; fi
  # A persistent shell is a program that has to stay alive between commands, so this
  # fake enters its container by running the interpreter here — that is the only way a
  # session can be tested at this layer at all. A one-shot command is not: naming the
  # side it ran on, without running it, is what lets a test tell the two halves of the
  # boundary apart, since a command that printed its own echo got here instead.
  if [ "$2" = -s ]; then exec "$@"; fi
  echo "the command ran in the container"
  exit 0
  ;;
esac
echo "fake docker: unhandled $*" >&2
exit 1
`

// dockerCalls is the argv of every invocation, one entry per call, split on the
// argument boundaries. The program's own name is not in the entry, so the first
// element is the subcommand.
func dockerCalls(t *testing.T, log string) [][]string {
	t.Helper()
	data, err := os.ReadFile(log)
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

func execCalls(calls [][]string) [][]string {
	var out [][]string
	for _, argv := range calls {
		if len(argv) > 0 && argv[0] == "exec" {
			out = append(out, argv)
		}
	}
	return out
}

// commandArgv is the docker exec that carried this command line. The machine's probe
// for `timeout` is an exec too, so a command is found by what it runs rather than by
// counting calls.
func commandArgv(t *testing.T, log, command string) []string {
	t.Helper()
	hits := commandArgvs(t, log, command)
	if len(hits) != 1 {
		t.Fatalf("the command %q reached docker %d times, want once: %v", command, len(hits), hits)
	}
	return hits[0]
}

func commandArgvs(t *testing.T, log, command string) [][]string {
	t.Helper()
	var out [][]string
	for _, argv := range execCalls(dockerCalls(t, log)) {
		if strings.Contains(strings.Join(argv, " "), command) {
			out = append(out, argv)
		}
	}
	return out
}

// containerEnv is a runtime whose commands belong in a container, with the process
// sandbox also named in the configuration: the two are alternatives, and this is the
// layer that chooses, so both switches have to be on for the choice to mean anything.
func containerEnv(t *testing.T, dir string) (*Env, string) {
	t.Helper()
	testenv.NotOn(t, "windows", "the fake docker CLI is a POSIX shell script, and a Windows host is refused a container anyway")
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(filepath.Dir(bin), "calls")
	t.Setenv("FAKE_DOCKER_LOG", log)
	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Root = dir
	cfg.Shell.Sandbox = "strict"
	m, err := sandbox.New(sandbox.Options{Enabled: true, Image: "copher-sandbox:test", Docker: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{
		SessionID:  "ses_1",
		Workdir:    dir,
		Root:       dir,
		Config:     cfg,
		Sandbox:    m,
		Shells:     shell.NewSessions(),
		Terminals:  shell.NewTerminals(),
		Background: shell.NewBackgrounds(),
	}
	t.Cleanup(func() {
		env.Shells.RemoveAll()
		env.Terminals.RemoveAll()
		env.Background.RemoveAll()
		m.Close()
	})
	return env, log
}

func TestCatalogOffersExecuteWhereAnInterpreterExists(t *testing.T) {
	// Code Mode needs node. On the host that is a fact about the machine; with the
	// execution moved into a container it is a fact about the image, and a host with
	// no node must not be allowed to withdraw the tool the container would serve.
	has := func(cfg *config.Config, want string) bool {
		for _, name := range Catalog(cfg).Names() {
			if name == want {
				return true
			}
		}
		return false
	}
	t.Setenv("PATH", t.TempDir())
	if _, ok := codemode.Available(); ok {
		t.Skip("node is reachable without PATH, so the absence this test needs cannot be made")
	}
	if has(nil, "execute") {
		t.Fatal("execute was offered on a machine with no interpreter and no container")
	}
	on := config.Default()
	on.Container.Enabled = true
	if !has(on, "execute") {
		t.Fatal("execute was withdrawn although the image is what has node now")
	}
	// Off, the host's missing node is the whole story again: the same configuration
	// minus one flag has to give the old answer.
	off := config.Default()
	if has(off, "execute") {
		t.Fatal("execute was offered with the container switched off and no node here")
	}
	// The tools that do not care about the boundary are unaffected by it.
	for _, name := range []string{"shell", "shell_session", "terminal", "read", "edit"} {
		if !has(on, name) || !has(off, name) {
			t.Errorf("%s: offered only in one of the two configurations", name)
		}
	}
}

func TestContainerAndProcessSandboxChooseOneBoundary(t *testing.T) {
	dir := t.TempDir()
	env, _ := containerEnv(t, dir)
	if !env.inContainer() {
		t.Fatal("a runtime with an enabled manager is not reading itself as containerised")
	}
	// The profile is what a host command would be wrapped in. Handing it back here
	// would draw it around the docker client on this side — the one program that has
	// to reach the daemon — and leave the container unconfined from the inside.
	if sb := env.sandbox(); sb != nil {
		t.Fatalf("a process profile was drawn around the container: %+v", sb)
	}
	// Without the container the same configuration does mean a profile, which is the
	// behaviour every existing shell test depends on.
	plain := shellEnv(t, dir)
	plain.Config.Shell.Sandbox = "strict"
	if plain.sandbox() == nil {
		t.Fatal("shell.sandbox = strict handed back no profile on a host with no container")
	}
	if plain.inContainer() {
		t.Fatal("a runtime with no manager reads as containerised")
	}
}

func TestShellToolRunsItsCommandInThere(t *testing.T) {
	dir := t.TempDir()
	env, log := containerEnv(t, dir)
	res, err := call(t, Shell{}, env, map[string]any{"command": "echo from-the-model"})
	if err != nil {
		t.Fatalf("err = %v (output %q)", err, res.Output)
	}
	if !strings.Contains(res.Output, "the command ran in the container") {
		t.Fatalf("output = %q, want the container's answer", res.Output)
	}
	// A host execution would have printed the word the command echoed. That it did not
	// is the whole claim of this configuration.
	if strings.Contains(res.Output, "from-the-model") {
		t.Fatalf("the command ran on the host: %q", res.Output)
	}
	calls := commandArgv(t, log, "echo from-the-model")
	joined := strings.Join(calls, " ")
	var wd string
	for i, a := range calls {
		if a == "-w" && i+1 < len(calls) {
			wd = calls[i+1]
		}
	}
	if wd != dir {
		t.Fatalf("-w = %q, want the session's directory", wd)
	}
	// The command is told where the boundary is and which conversation it belongs to,
	// and nothing else of this process's environment: the host's PATH and the provider
	// keys sitting beside it are what a model would like to print.
	for _, want := range []string{"-e COPHER_SANDBOX=1", "-e COPHER_SESSION=ses_1", "-e HOME=/tmp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the command was not told %s: %v", want, calls)
		}
	}
	if strings.Contains(joined, "-e PATH=") {
		t.Fatalf("the host's PATH was forwarded into the container: %v", calls)
	}
	// The image answers to `timeout`, so the deadline the tool gave the command is
	// enforced in there as well as out here.
	if !strings.Contains(joined, "timeout -k 5s") {
		t.Fatalf("the command was given no deadline it cannot ignore: %v", calls)
	}
}

func TestBackgroundCommandAlsoGoesInThere(t *testing.T) {
	dir := t.TempDir()
	env, log := containerEnv(t, dir)
	res, err := call(t, Shell{}, env, map[string]any{
		"command": "echo from-the-model", "background": true,
	})
	if err != nil {
		t.Fatalf("err = %v (output %q)", err, res.Output)
	}
	if !strings.Contains(res.Output, "Started background command") {
		t.Fatalf("output = %q", res.Output)
	}
	// The client that carries the command is started and then left alone, so the call
	// returns while the container is still being asked: what is being waited for is the
	// docker argv, not the command's output.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(commandArgvs(t, log, "echo from-the-model")) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the detached command never reached docker: %v", dockerCalls(t, log))
}

func TestACommandOutsideTheMountIsRefusedNotRunHere(t *testing.T) {
	dir := t.TempDir()
	env, log := containerEnv(t, dir)
	elsewhere := t.TempDir()
	_, err := call(t, Shell{}, env, map[string]any{
		"command": "echo outside-the-mount", "workdir": elsewhere,
	})
	if err == nil {
		t.Fatal("a command outside the mount must be refused rather than run somewhere else")
	}
	if !strings.Contains(err.Error(), "outside the container's workspace") {
		t.Fatalf("err = %v", err)
	}
	// The refusal has to be before the process: a command that ran here while saying
	// it was confined is the failure this configuration exists to prevent.
	if got := len(commandArgvs(t, log, "echo outside-the-mount")); got != 0 {
		t.Fatalf("a refused command was still sent to docker %d times", got)
	}
	// The mount itself is what the container was made for, so a directory inside it is
	// an ordinary command: the check is about the boundary, not about being fussy.
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, Shell{}, env, map[string]any{"command": "echo hi", "workdir": sub}); err != nil {
		t.Fatalf("a directory inside the mount was refused: %v", err)
	}
}

func TestShellSessionInAContainerKeepsItsShellAndSaysWhatItCannotDo(t *testing.T) {
	dir := t.TempDir()
	env, log := containerEnv(t, dir)
	res, err := call(t, ShellSession{}, env, map[string]any{"op": "start"})
	if err != nil {
		t.Fatalf("op=start: %v (%q)", err, res.Output)
	}
	res, err = call(t, ShellSession{}, env, map[string]any{"op": "run", "shellId": "sh1", "command": "cd /tmp && pwd"})
	if err != nil {
		t.Fatalf("op=run: %v (%q)", err, res.Output)
	}
	// The machine the shell lives in is the one that keeps its state, and this fake's
	// container is the host, so the directory the session moved to is what the next
	// command reports.
	if !strings.Contains(res.Output, "/tmp") {
		t.Fatalf("the session did not carry its directory: %q", res.Output)
	}
	argv := commandArgv(t, log, "/bin/sh -s")
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, " -i ") || strings.Contains(joined, " -t ") {
		t.Fatalf("a session is a shell that reads commands, not a screen: %v", argv)
	}
	if !strings.HasSuffix(joined, "sh -s") {
		t.Fatalf("the interpreter was not asked to read its commands: %v", argv)
	}
	// The one thing the boundary takes away: a program that is running has no fourth
	// descriptor for keystrokes to arrive on. The tool has to answer that in words —
	// and not with a "Sent N bytes" for input nobody received.
	res, err = call(t, ShellSession{}, env, map[string]any{"op": "write", "shellId": "sh1", "input": "y\n"})
	if err != nil {
		t.Fatalf("op=write: %v", err)
	}
	if !strings.Contains(res.Output, "cannot type into a running command") {
		t.Fatalf("output = %q, want the missing input stream said out loud", res.Output)
	}
	// And the session is still there to be asked again: what was refused was the input
	// stream, not the shell.
	res, err = call(t, ShellSession{}, env, map[string]any{"op": "run", "shellId": "sh1", "command": "echo still-here"})
	if err != nil {
		t.Fatalf("the session stopped working after a refused write: %v (%q)", err, res.Output)
	}
	if !strings.Contains(res.Output, "still-here") {
		t.Fatalf("output = %q", res.Output)
	}
}
