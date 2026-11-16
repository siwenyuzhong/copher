package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
)

func TestDisabledManagerSaysNoEverywhere(t *testing.T) {
	m, err := New(Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Enabled() {
		t.Fatal("a manager built with no policy must not be enabled")
	}
	if got := m.Image(); got != "" {
		t.Fatalf("Image() = %q on a disabled manager", got)
	}
	// A caller that asks for a machine is told there is none, rather than getting a
	// nil it has to guess the meaning of.
	d, err := m.Machine(context.Background(), "s1", t.TempDir())
	if d != nil || err != nil {
		t.Fatalf("Machine() = %v, %v; want nil, nil", d, err)
	}
	// Every method a session calls on a manager it never created has to survive the
	// nil, because "no container" is the common configuration.
	var none *Manager
	none.Close()
	none.CloseSession("s1")
	if none.Enabled() || none.Image() != "" {
		t.Fatal("a nil manager must read as disabled")
	}
}

func TestEnabledManagerRefusesWithoutDocker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Windows host is refused for its own reason, before this check")
	}
	// The image is not the problem here: the binary named is not on PATH, which has
	// to be answered before anything tries to reach a daemon.
	m, err := New(Options{Enabled: true, Image: "example:latest", Docker: "docker-not-here"}, nil)
	if err == nil {
		m.Close()
		t.Fatal("an enabled policy without a docker binary must fail at startup")
	}
	if !strings.Contains(err.Error(), "not on PATH") {
		t.Fatalf("err = %v, want it to name the missing binary", err)
	}
	if _, err := New(Options{Enabled: true, Docker: "docker"}, nil); err == nil {
		t.Fatal("an enabled policy without an image must fail at startup")
	} else if !strings.Contains(err.Error(), "container.image") {
		t.Fatalf("err = %v, want it to name the missing image", err)
	}
}

func TestOptionsOfKeepsOnlyWhatConfigPromised(t *testing.T) {
	got := OptionsOf(config.Container{
		Enabled:   true,
		Image:     "  copher-sandbox:latest ",
		Network:   "  ",
		Memory:    " 2g ",
		CPUs:      1.5,
		PidsLimit: 128,
		User:      " 1000:1000 ",
		ReadOnly:  true,
		Env:       []string{"PIP_CACHE_DIR=/tmp/pip"},
		ExtraArgs: []string{"--ulimit", "fsize=1048576"},
	})
	if got.Image != "copher-sandbox:latest" || got.User != "1000:1000" || got.Memory != "2g" {
		t.Fatalf("spaces survived the translation: %+v", got)
	}
	// An empty network stays empty here: the default belongs to applyDefaults, so
	// that one place decides what "unset" means.
	if got.Network != "" {
		t.Fatalf("Network = %q, want it left for the defaults to fill", got.Network)
	}
	if !got.Enabled || !got.ReadOnly || got.CPUs != 1.5 || got.PidsLimit != 128 {
		t.Fatalf("values were dropped: %+v", got)
	}
	if strings.Join(got.Env, ",") != "PIP_CACHE_DIR=/tmp/pip" ||
		strings.Join(got.ExtraArgs, " ") != "--ulimit fsize=1048576" {
		t.Fatalf("lists were dropped: %+v", got)
	}
}

func TestDefaultsAreTheConfinementTheDocsPromise(t *testing.T) {
	o := Options{Enabled: true, Image: "x"}
	o.applyDefaults()
	if o.Network != "none" {
		t.Fatalf("Network = %q; a sandbox that can reach the network is not the default", o.Network)
	}
	if o.Memory == "" || o.CPUs <= 0 || o.PidsLimit <= 0 {
		t.Fatalf("resource limits must all be set: %+v", o)
	}
	if runtime.GOOS != "windows" {
		// Numeric uid:gid, so an image with no matching /etc/passwd entry still
		// starts, and files in the bind mount belong to the caller.
		if o.User == "" {
			t.Fatalf("User = %q, want the caller's uid:gid", o.User)
		}
		if _, _, ok := strings.Cut(o.User, ":"); !ok {
			t.Fatalf("User = %q, want uid:gid", o.User)
		}
	}
}

func TestWrapBuildsTheCommandItSays(t *testing.T) {
	d := &Docker{bin: "docker", id: "abc123", workspace: "/srv/app", hasTimeout: true}

	cases := []struct {
		name string
		opt  RunOptions
		want string
	}{
		{
			name: "plain",
			opt:  RunOptions{},
			want: "docker exec abc123 sh -c echo hi",
		},
		{
			name: "interactive",
			opt:  RunOptions{Interactive: true},
			want: "docker exec -i abc123 sh -c echo hi",
		},
		{
			name: "tty implies input",
			opt:  RunOptions{TTY: true},
			want: "docker exec -it abc123 sh -c echo hi",
		},
		{
			name: "place and environment",
			opt:  RunOptions{Dir: "/srv/app/sub", Env: []string{"HOME=/tmp", "TERM=xterm"}},
			want: "docker exec -w /srv/app/sub -e HOME=/tmp -e TERM=xterm abc123 sh -c echo hi",
		},
		{
			name: "deadline enforced in there",
			opt:  RunOptions{Timeout: 90 * time.Second},
			want: "docker exec abc123 timeout -k 5s 90 sh -c echo hi",
		},
		{
			name: "a sub-second deadline is still a deadline",
			opt:  RunOptions{Timeout: 300 * time.Millisecond},
			want: "docker exec abc123 timeout -k 5s 1 sh -c echo hi",
		},
	}
	for _, c := range cases {
		exe, args := d.Wrap("sh", []string{"-c", "echo hi"}, c.opt)
		if got := strings.Join(stripExecMarker(append([]string{exe}, args...)), " "); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		// The marker is stripped above because it is random per command, and this
		// test is about the words a caller can read off the argv. It is checked here
		// because it belongs to every command and to nothing else: no -e, no kill.
		if _, _, ok := tokenFromArgs(args); !ok {
			t.Errorf("%s: the command carries no kill marker: %v", c.name, args)
		}
	}
}

// stripExecMarker drops `-e COPHER_EXEC_T=<token>` from an argv, so a test can compare
// the command line without depending on the random token in it.
func stripExecMarker(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "-e" && i+1 < len(args) && strings.HasPrefix(args[i+1], execTokenEnv+"=") {
			i++
			continue
		}
		if strings.HasPrefix(args[i], execTokenEnv+"=") {
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func TestKillPeerReadsItsTargetOffTheArgv(t *testing.T) {
	// The whole design of the kill depends on this: no registry of live processes,
	// only what the argv says. A container and a token that survive the round trip
	// from Wrap to KillPeer are the difference between "killed" and "still running in
	// there".
	d := &Docker{bin: "docker", id: "abc123", workspace: "/srv/app"}
	exe, args := d.Wrap("sh", []string{"-c", "sleep 300"}, RunOptions{})
	cmd := exec.Command(exe, args...)
	cid, needle, ok := tokenFromArgs(cmd.Args)
	if !ok {
		t.Fatalf("the argv built by Wrap carries no marker: %v", cmd.Args)
	}
	if cid != "abc123" {
		t.Fatalf("cid = %q, want the container this client talks to", cid)
	}
	if !strings.HasPrefix(needle, execTokenEnv+"=abc123:") || len(needle) != len(execTokenEnv)+len("=abc123:")+16 {
		t.Fatalf("needle = %q, want %s=<container>:<16 hex>", needle, execTokenEnv)
	}
	// Two commands in one container are two targets: the token is what tells them
	// apart, and a kill that found the other one's process would stop a shell the
	// caller never asked about.
	_, other := d.Wrap("sh", []string{"-c", "sleep 1"}, RunOptions{})
	_, otherNeedle, _ := tokenFromArgs(other)
	if otherNeedle == needle {
		t.Fatal("two commands got the same kill token")
	}
	// A host process is not a container client, and a kill of one must not go looking
	// for a token it never had — nor run a `docker exec` on the way.
	if _, _, ok := tokenFromArgs([]string{"/bin/sh", "-c", "sleep 1"}); ok {
		t.Fatal("an ordinary argv was read as a container client")
	}
	if KillPeer(nil) || KillPeer(exec.Command("sh", "-c", "true")) {
		t.Fatal("KillPeer claimed to kill a process that is not a container client")
	}
	// Malformed markers are not a target either: a token without its container would
	// make a kill run `docker exec ""`, which is an error, not a signal.
	for _, bad := range []string{"abc123", ":tok", "abc123:", ""} {
		if _, _, ok := tokenFromArgs([]string{"docker", "exec", "-e", execTokenEnv + "=" + bad, "abc123", "sh"}); ok {
			t.Errorf("the marker %q was accepted as a target", bad)
		}
	}
}

func TestWrapGivesNoDeadlineAnImageCannotKeep(t *testing.T) {
	// An image without coreutils timeout cannot run the word "timeout" as its
	// command: the argv would be an error instead of a sandbox, and the promise the
	// harness makes about deadlines is the harness's own.
	d := &Docker{bin: "docker", id: "abc", workspace: "/srv/app"}
	exe, args := d.Wrap("sh", []string{"-c", "sleep 5"}, RunOptions{Timeout: time.Minute})
	if got := strings.Join(append([]string{exe}, args...), " "); strings.Contains(got, "timeout") {
		t.Fatalf("argv = %q, want no timeout when the image has none", got)
	}
}

func TestWrapKeepsTheArgumentsOfTheCommandApart(t *testing.T) {
	// The command is passed as separate argv words, so a quote or a space inside it
	// is data for the shell inside, not a second docker flag.
	d := &Docker{bin: "docker", id: "abc", workspace: "/srv/app"}
	exe, args := d.Wrap("sh", []string{"-c", `echo "it's fine; rm -rf /"`}, RunOptions{})
	if exe != "docker" || args[len(args)-1] != `echo "it's fine; rm -rf /"` {
		t.Fatalf("%s %q rewrote the command", exe, args)
	}
	if strings.Contains(strings.Join(args, " "), " rm -rf / ") {
		t.Fatalf("the command leaked into the docker argv: %q", args)
	}
}

func TestContainsOnlyAdmitsTheMountedTree(t *testing.T) {
	cases := []struct {
		root, path string
		want       bool
	}{
		{"/srv/app", "/srv/app", true},
		{"/srv/app", "/srv/app/sub/dir", true},
		{"/srv/app", "/srv/app/sub/../other", true},
		{"/srv/app/", "/srv/app/sub", true},
		{"/srv/app", "/srv", false},
		{"/srv/app", "/etc/passwd", false},
		// A sibling whose name starts with the mount's is not inside it.
		{"/srv/app", "/srv/application", false},
		{"/srv/app", "/srv/app2/x", false},
		{"/srv/app", "", false},
		{"", "/srv/app", false},
	}
	for _, c := range cases {
		if got := contains(c.root, c.path); got != c.want {
			t.Errorf("contains(%q, %q) = %v, want %v", c.root, c.path, got, c.want)
		}
	}
}

func TestMachineContainsIsTheMountItWasBuiltFor(t *testing.T) {
	ws := t.TempDir()
	d := &Docker{workspace: ws}
	sub := filepath.Join(ws, "a", "b")
	if !d.Contains(sub) || !d.Contains(ws) {
		t.Fatal("the workspace and its subdirectories belong to the machine")
	}
	if d.Contains(filepath.Dir(ws)) {
		t.Fatal("the parent of the mount is not inside it")
	}
	if d.Workspace() != ws {
		t.Fatalf("Workspace() = %q, want %q", d.Workspace(), ws)
	}
}

func TestMachineRefusesWhatItCannotAnswer(t *testing.T) {
	m := &Manager{opts: Options{Enabled: true, Image: "x"}, byKey: map[string]*Docker{}}
	if _, err := m.Machine(context.Background(), "", t.TempDir()); err == nil {
		t.Fatal("a container is keyed by session, so an unnamed one cannot be made")
	}
	if _, err := m.Machine(context.Background(), "s1", filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatal("a workspace that does not exist cannot be mounted")
	}
	// --mount separates its fields with commas, and a path containing one has no
	// escaping, so the honest answer is a refusal rather than a container with a
	// half a mount.
	ws := t.TempDir()
	comma := filepath.Join(ws, "has,comma")
	if err := os.Mkdir(comma, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Machine(context.Background(), "s1", comma); err == nil {
		t.Fatal("a workspace with a comma in its name cannot be mounted")
	}
	m.Close()
	if _, err := m.Machine(context.Background(), "s1", ws); err == nil {
		t.Fatal("a closed manager must not start a container behind it")
	}
}

func TestShortHashNamesEachSandboxApart(t *testing.T) {
	if got := shortHash("s1"); len(got) != 16 || strings.ContainsAny(got, "_/ .") {
		t.Fatalf("shortHash = %q, want 16 characters a container name can hold", got)
	}
	if shortHash("s1\x00/ws") != shortHash("s1\x00/ws") {
		t.Fatal("the same key must name the same container")
	}
	// The only difference is past the first 64 bytes, which is what two worktrees of
	// one session side by side under a long path look like. A hash that stopped early
	// would give them one name, and the second container would never start.
	long := strings.Repeat("/very/long/prefix/", 8)
	a := shortHash("s1\x00" + long + "one")
	b := shortHash("s1\x00" + long + "two")
	if a == b {
		t.Fatal("two workspaces whose paths agree for their first bytes share a container name")
	}
}

func TestCommandEnvNamesNoSecret(t *testing.T) {
	env := CommandEnv("s1")
	joined := strings.Join(env, "\n")
	// The point of the allowlist: what a command in there is told is a fixed set of
	// safe words, and nothing the host happens to hold.
	for _, forbidden := range []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "AUTH"} {
		if strings.Contains(strings.ToUpper(joined), forbidden) {
			t.Fatalf("the container environment names a credential: %s\n%s", forbidden, joined)
		}
	}
	for _, want := range []string{"HOME=/tmp", "TMPDIR=/tmp", "LC_ALL=C.UTF-8", "TERM=", "COPHER_SANDBOX=1", "COPHER_SESSION=s1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the container environment is missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(strings.Join(CommandEnv(""), "\n"), "COPHER_SESSION") {
		t.Fatal("a command with no scope must not be told about one")
	}
}
