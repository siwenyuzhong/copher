package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/blob"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/shell"
	"copher/internal/testenv"
)

// A remote call is the one place the agent reaches outside every boundary this
// process draws, so these tests care about two things: what a person is told before
// it happens, and what comes back afterwards. The far side is faked with a script
// that runs the ssh payload on this machine, which is the only honest way to prove
// the marker agreement works end to end.

// fakeHosts points the configuration at one declared machine and a script that
// answers as ssh would: it records the argv it was handed, then runs the payload the
// way the far shell would — with this machine's /bin/sh standing in for the one on
// the server.
func fakeHosts(t *testing.T, env *Env, script string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The log path travels in the environment, because the argv is what is under test
	// and cannot also carry a file name.
	t.Setenv("COPHER_TEST_ARGV", log)
	if script == "" {
		script = `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
last=""
for a in "$@"; do last="$a"; done
exec /bin/sh -c "$last"
`
	}
	exe := filepath.Join(dir, "ssh")
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env.Config.Remote = config.Remote{
		Hosts: map[string]config.RemoteHost{
			"prod-web": {Address: "10.0.0.8", User: "deploy", Port: 2222,
				Env: "prod", Description: "the api box"},
			"lab": {},
		},
		SSHBin:                exe,
		ConnectTimeout:        10 * time.Second,
		ControlPersistMinutes: 60,
		TerminalCols:          120,
		TerminalRows:          32,
		// Every test here is about the connection, not about what is holding it open, and
		// asking the machine whether it has tmux would be answered by this machine's real
		// tmux — which would put a real session on the machine running the tests.
		SessionMode: "raw",
	}
	return log
}

func argvLog(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// What a person is asked to approve names the machine and what is on it, not a
// string the model wrote; and the same text without a host is a different decision.
func TestShellAuthorisesRemoteCallsUnderRemoteActions(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"command": "systemctl restart nginx", "host": "prod-web"})
	action, resources, err := (Shell{}).Authorize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if action != policy.ActionShellRemote {
		t.Fatalf("action = %q, want %q — the local shell action would let a local approval answer for a server", action, policy.ActionShellRemote)
	}
	if len(resources) == 0 || resources[0] != policy.RemoteResource("prod-web", "systemctl restart nginx") {
		t.Fatalf("resources = %q, want each to name the machine", resources)
	}

	// An inspection of a server is quiet, and says so in its action.
	raw, _ = json.Marshal(map[string]any{"command": "uptime", "host": "prod-web"})
	action, _, err = (Shell{}).Authorize(raw)
	if err != nil || action != policy.ActionShellRemoteRead {
		t.Fatalf("remote uptime -> %q, %v", action, err)
	}

	// A line whose effect is inside text nobody can read is not quiet.
	raw, _ = json.Marshal(map[string]any{"command": "bash -c 'anything'", "host": "prod-web"})
	action, _, err = (Shell{}).Authorize(raw)
	if err != nil || action != policy.ActionShellRemoteOpaque {
		t.Fatalf("remote bash -> %q, %v", action, err)
	}

	// No host, no remote action: the local path is untouched by any of this.
	raw, _ = json.Marshal(map[string]any{"command": "uptime"})
	action, resources, err = (Shell{}).Authorize(raw)
	if err != nil || action != "shell" || resources[0] != "uptime" {
		t.Fatalf("local uptime -> %q %q, %v", action, resources, err)
	}
	// An empty host is no host at all.
	raw, _ = json.Marshal(map[string]any{"command": "uptime", "host": "  "})
	if action, _, err = (Shell{}).Authorize(raw); err != nil || action != "shell" {
		t.Fatalf("a blank host made it remote: %q %v", action, err)
	}
}

// A terminal is opened on a machine rather than handed a command line, so its
// approval has to say which box and for what — and an interactive one says nothing
// more specific than "a shell over there".
func TestTerminalAuthorisesRemoteSpawnsAsRemoteWork(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"op": "spawn", "command": "htop", "host": "prod-web"})
	action, resources, err := (Terminal{}).Authorize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if action != policy.ActionShellRemote {
		t.Fatalf("terminal spawn on a host -> %q, want a remote write", action)
	}
	if len(resources) == 0 || !strings.HasPrefix(resources[0], "prod-web:") {
		t.Fatalf("terminal resources = %q, want the machine named", resources)
	}
	raw, _ = json.Marshal(map[string]any{"op": "spawn", "host": "prod-web"})
	action, _, err = (Terminal{}).Authorize(raw)
	if err != nil || action != policy.ActionShellRemoteOpaque {
		t.Fatalf("an interactive remote shell -> %q, %v; its effect cannot be read from a command line", action, err)
	}
	// The operations that only look at a terminal are still named ones, so a rule can
	// reach them and a machine's listing is not a change.
	raw, _ = json.Marshal(map[string]any{"op": "list"})
	if action, _, err = (Terminal{}).Authorize(raw); err != nil || action != "shell" {
		t.Fatalf("terminal list -> %q, %v", action, err)
	}
	if (Terminal{}).Mutating() {
		t.Fatal("reading what a terminal drew is not a change")
	}
	if !(Terminal{}).Executes() {
		t.Fatal("a terminal runs a program, and that is what its spawn asks about")
	}
}

// A host the person did not declare is refused before anything is asked or run, and
// the refusal says what was available: the model otherwise tries names.
func TestUndeclaredHostIsRefusedWithTheInventory(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	log := fakeHosts(t, env, "")

	_, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "not-declared"})
	if err == nil {
		t.Fatal("an undeclared host ran")
	}
	if !strings.Contains(err.Error(), "prod-web") || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("the refusal does not say what is available: %v", err)
	}
	if got := argvLog(t, log); got != "" {
		t.Fatalf("ssh was invoked for a refused host: %q", got)
	}

	// A name that cannot be a host is refused for the reason it is unusable, not as
	// an unknown alias.
	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "two words"}); err == nil ||
		!strings.Contains(err.Error(), "cannot be used") {
		t.Fatalf("a two-word host -> %v", err)
	}
}

// Even with the inventory switched off, an address that is not a usable host name is
// still refused: it could not be named back out of a rule or an audit row.
func TestAllowUnlistedStillRefusesAnUnusableName(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	env.Config.Remote.AllowUnlisted = true

	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "two words"}); err == nil {
		t.Fatal("a host name with a space in it was accepted")
	}
	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "box.internal"}); err != nil {
		t.Fatalf("an undeclared but usable name was refused with allowUnlisted on: %v", err)
	}
}

// The marker agreement, end to end: the far shell's status is what comes back, the
// markers are stripped from what the model reads, and the line says which machine the
// output came from.
func TestRemoteCommandReportsTheFarsOwnExitStatus(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	log := fakeHosts(t, env, "")

	res, err := call(t, Shell{}, env, map[string]any{
		"command": `printf 'first\nlast line'`, "host": "prod-web",
	})
	if err != nil {
		t.Fatalf("a successful remote command failed here: %v", err)
	}
	// The alias, what the machine holds and where it is: the three things that make
	// "yes" a decision about a server rather than about a string.
	if !strings.Contains(res.Output, "[remote prod-web · prod (10.0.0.8)") ||
		!strings.Contains(res.Output, "· exit 0]") {
		t.Fatalf("the result does not say where it came from: %q", res.Output)
	}
	if strings.Contains(res.Output, "__CPHER_REMOTE__") {
		t.Fatalf("the markers reached the reader: %q", res.Output)
	}
	if !strings.Contains(res.Output, "first") || !strings.Contains(res.Output, "last line") {
		t.Fatalf("the output is missing: %q", res.Output)
	}

	// A status of 3 from the far shell is not ssh's status, and it is not a success.
	_, err = call(t, Shell{}, env, map[string]any{"command": "exit 3", "host": "prod-web"})
	if err == nil || !strings.Contains(err.Error(), "exit 3") {
		t.Fatalf("the far status did not arrive: %v", err)
	}

	// The argv is the whole story about which machine was reached. Each line is one
	// argument, so the flags are named as their own tokens.
	joined := argvLog(t, log)
	for _, want := range []string{"BatchMode=yes", "deploy@10.0.0.8", "-p", "2222", "-T"} {
		if !strings.Contains(joined, want) {
			t.Errorf("ssh argv is missing %q:\n%s", want, joined)
		}
	}
	// The payload is one argument: the status is asked for on the far side, and no
	// local interpreter is in the path at all.
	if !strings.Contains(joined, "__CPHER_REMOTE__call_1:begin") {
		t.Errorf("the call was not wrapped for a status:\n%s", joined)
	}
}

// A call with no identifier gets no marker: the status can then only come from ssh,
// and the command still runs rather than being refused over a plumbing detail.
func TestRemoteCommandWithoutACallIdStillRuns(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")

	res, err := call(t, Shell{}, env, map[string]any{"command": "echo plain", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "plain") || strings.Contains(res.Output, "__CPHER_REMOTE__") {
		t.Fatalf("output = %q", res.Output)
	}
}

// A connection that died is not a command that failed: the machine's state is unknown
// and the answer has to say so, because the retry that follows should be a look and
// not a repeat of the write.
func TestLostConnectionIsNotReportedAsAFailedCommand(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	fakeHosts(t, env, "#!/bin/sh\nexit 255\n")

	_, err := call(t, Shell{}, env, map[string]any{"command": "reboot", "host": "prod-web"})
	if err == nil {
		t.Fatal("a connection that died was reported as a success")
	}
	if !strings.Contains(err.Error(), "state is unknown") {
		t.Fatalf("the answer does not say the machine's state is unknown: %v", err)
	}
}

// The three local halves of the shell tool cannot combine with a host, and saying so
// is better than quietly ignoring one of them.
func TestRemoteCommandRefusesTheLocalKindsOfWork(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	fakeHosts(t, env, "")

	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"background", map[string]any{"command": "sleep 5", "host": "prod-web", "background": true}, "cannot be detached"},
		{"workdir", map[string]any{"command": "ls", "host": "prod-web", "workdir": "/tmp"}, "this machine"},
		{"shellId", map[string]any{"command": "ls", "host": "prod-web", "shellId": "sh1"}, "terminal tool"},
	} {
		_, err := call(t, Shell{}, env, tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s with a host -> %v, want a refusal saying %q", tc.name, err, tc.want)
		}
	}
}

// A remote terminal is a live ssh session on a pseudo-terminal, so its output is
// drawn rather than parsed: no markers, and the machine on every line a person reads
// about it.
func TestRemoteTerminalIsALiveSessionAndSaysSo(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")

	res, err := call(t, Terminal{}, env, map[string]any{
		"op": "spawn", "command": "echo remote-pty", "host": "prod-web",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "prod-web: echo remote-pty") {
		t.Fatalf("spawn = %q, want the machine and its command named", res.Output)
	}
	if !strings.Contains(res.Output, "remote-pty") || strings.Contains(res.Output, "__CPHER_REMOTE__") {
		t.Fatalf("an interactive session was wrapped in markers, which would be drawn on the screen: %q", res.Output)
	}
	id := strings.Fields(res.Output)[1]

	list, err := call(t, Terminal{}, env, map[string]any{"op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for _, line := range strings.Split(list.Output, "\n") {
		if strings.HasPrefix(line, id+" ") {
			row = line
		}
	}
	// A conversation holding one local shell and two remote ones has to be able to
	// tell them apart from the listing.
	if row == "" || !strings.Contains(row, "on prod-web") {
		t.Fatalf("the listing hides which machine the session is on: %q", list.Output)
	}

	// A terminal with no host is a program here, and nothing about the remote rules
	// changes what its spawn says.
	local, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(local.Output, "prod-web") {
		t.Fatalf("a local terminal claims a machine: %q", local.Output)
	}

	// The trail keeps a pointer to the session rather than a copy of it: a row naming
	// the terminal and the window its command moved is enough to find those bytes
	// again, and a duplicate of a stream nobody keeps in step with the ring would be a
	// second, quieter version of the evidence.
	o, ok := AuditOf(res.Data)
	if !ok {
		t.Fatal("a remote spawn reported nothing for the trail")
	}
	if o.TerminalID != id || o.OffsetEnd <= 0 || o.OffsetStart != 0 {
		t.Fatalf("the outcome does not point at the session it opened: %+v", o)
	}
	// A local one has no trail to point into, and saying otherwise would put remote
	// shape onto a row that was never about a server.
	if _, ok := AuditOf(local.Data); ok {
		t.Fatal("a local terminal reported a remote outcome")
	}
}

// The trail's second half: the gate's row says a command on another machine was
// allowed, and this says what the machine answered. A status of 3 is written as 3, and
// a connection that died is written as "no status came back" rather than as ssh's own
// 255 — which is a fact about this machine's client, not about the server.
func TestRemoteCommandReportsItsStatusForTheTrail(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	fakeHosts(t, env, "")

	res, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := AuditOf(res.Data)
	if !ok {
		t.Fatal("a remote command reported nothing to the trail")
	}
	if o.ExitCode == nil || *o.ExitCode != 0 {
		t.Fatalf("a command that reported zero is not recorded as zero: %+v", o)
	}
	if o.TerminalID != "" || o.OffsetEnd != 0 {
		t.Fatalf("a one-shot command invented a session to point at: %+v", o)
	}

	res, _ = call(t, Shell{}, env, map[string]any{"command": "exit 3", "host": "prod-web"})
	o, ok = AuditOf(res.Data)
	if !ok || o.ExitCode == nil || *o.ExitCode != 3 {
		t.Fatalf("the far status did not reach the trail: %+v, %v", o, ok)
	}

	// The connection died before the far shell could answer. Nothing ran out, and
	// nothing may be written as though it had.
	dying := shellEnv(t, t.TempDir())
	dying.CallID = "call_1"
	fakeHosts(t, dying, "#!/bin/sh\nexit 255\n")
	res, err = call(t, Shell{}, dying, map[string]any{"command": "reboot", "host": "prod-web"})
	if err == nil {
		t.Fatal("a connection that died was reported as a success")
	}
	if o, ok := AuditOf(res.Data); !ok {
		t.Fatalf("a command whose connection died left the trail with nothing: %+v", res.Data)
	} else if o.ExitCode != nil {
		t.Fatalf("ssh's own status was recorded as the machine's answer: %d", *o.ExitCode)
	}

	// A status that arrived in a marker is the better answer than the one ssh inferred,
	// and the two are only ever the same number when the far shell really said it: a
	// command whose own output ends in a non-zero status is reported from the marker,
	// not from a connection that happened to close.
	markered := shellEnv(t, t.TempDir())
	markered.CallID = "call_1"
	fakeHosts(t, markered, `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
last=""
for a in "$@"; do last="$a"; done
/bin/sh -c "$last"
rc=$?
echo "(the far side printed this)"
exit $rc
`)
	res, _ = call(t, Shell{}, markered, map[string]any{"command": "echo hi; exit 7", "host": "prod-web"})
	o, ok = AuditOf(res.Data)
	if !ok || o.ExitCode == nil || *o.ExitCode != 7 {
		t.Fatalf("the marker's status did not reach the trail: %+v, %v", o, ok)
	}

	// A local command reports nothing: its row only exists when something was weighed,
	// and this machine's exit statuses are not what the remote trail is for.
	plain := shellEnv(t, t.TempDir())
	plain.CallID = "call_1"
	res, err = call(t, Shell{}, plain, map[string]any{"command": "echo here"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := AuditOf(res.Data); ok {
		t.Fatal("a local command reported a remote outcome")
	}
}

// paints is one screen's worth of a program that draws in colour, asks the terminal for
// a title, and prints one of our own command markers as if it were output.
const paints = `printf '\033[31mred-word\033[0m\033]0;a title\007\ncarry-line\n__CPHER_REMOTE__call9:end:0\n'`

// Two projections, one stream. A person watching the terminal page needs the screen the
// machine drew and the boundary the command was given; a model needs the words, because
// colour is not information to it and our own bookkeeping is noise that costs context.
func TestRemoteTerminalReachesTheModelAsText(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")

	res, err := call(t, Terminal{}, env, map[string]any{
		"op": "spawn", "host": "prod-web", "command": paints,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]

	// The command line itself names the marker in this test, on purpose: it is the
	// program being run, and a person reading the spawn reply has to see what was sent.
	// What must not carry a marker is the screen.
	snap, err := call(t, Terminal{}, env, map[string]any{
		"op": "snapshot", "terminalId": id, "maxBytes": 4096, "waitMs": 1500,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Output, "red-word") || !strings.Contains(snap.Output, "carry-line") {
		t.Fatalf("the screen's words did not arrive: %q", snap.Output)
	}
	if strings.Contains(snap.Output, "__CPHER_REMOTE__") {
		t.Fatalf("a marker reached the model: %q", snap.Output)
	}
	if strings.Contains(snap.Output, "\x1b[") || strings.Contains(snap.Output, "a title") {
		t.Fatalf("control sequences reached the model: %q", snap.Output)
	}

	// `read` is the raw stream and the more interesting case: the bytes in the ring have
	// to stay raw, because that is what a page seeks through, while what comes back here
	// is text.
	got, err := call(t, Terminal{}, env, map[string]any{
		"op": "read", "terminalId": id, "cursor": 0, "maxBytes": 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Output, "red-word") || !strings.Contains(got.Output, "carry-line") {
		t.Fatalf("the read lost the program's output: %q", got.Output)
	}
	if strings.Contains(got.Output, "\x1b") || strings.Contains(got.Output, "a title") ||
		strings.Contains(got.Output, "__CPHER_REMOTE__") {
		t.Fatalf("the read handed the model a stream instead of text: %q", got.Output)
	}

	// The ring itself is untouched by any of that, which is what the terminal page and
	// the audit depend on.
	term, err := env.Terminals.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _, _ := term.Read(0, 1<<20)
	if !strings.Contains(raw, "\x1b[31m") || !strings.Contains(raw, "__CPHER_REMOTE__call9:end:0") {
		t.Fatalf("the raw stream was rewritten by the projection: %q", raw)
	}
}

// The projection is about bytes arriving from another machine. A local terminal keeps
// the contract its description states, or every existing caller of `read` changes
// underneath the people who use it.
func TestLocalTerminalReadKeepsItsBytes(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")

	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": paints})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]
	got, err := call(t, Terminal{}, env, map[string]any{
		"op": "read", "terminalId": id, "cursor": 0, "maxBytes": 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Output, "\x1b[31m") {
		t.Fatalf("a local program's own sequences were stripped: %q", got.Output)
	}
}

// One driver per keyboard, and the model is told when it is not the one: a person typing
// into a session produces output the agent did not cause, and a conclusion drawn from
// that reads as reasonable from inside the transcript.
func TestSendIsRefusedWhileThePageHoldsTheKeyboard(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")

	res, err := call(t, Terminal{}, env, map[string]any{
		"op": "spawn", "host": "prod-web", "command": "cat",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]

	// The agent's own send claims the keyboard, and works.
	if _, err := call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": id, "keys": "mine\n",
	}); err != nil {
		t.Fatalf("the driver's own send was refused: %v", err)
	}
	if got := env.Terminals.Drive(id); got != shell.DriveAgent {
		t.Fatalf("drive = %q, want the conversation that typed", got)
	}

	// A handover is the person's to make, and takes effect on the next call.
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "kill", "terminalId": id}); err != nil {
		t.Fatal(err)
	}
	res, err = call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web", "command": "cat"})
	if err != nil {
		t.Fatal(err)
	}
	id = strings.Fields(res.Output)[1]
	env.Terminals.SeizeDrive(id, shell.DrivePage)

	_, err = call(t, Terminal{}, env, map[string]any{"op": "send", "terminalId": id, "keys": "over\n"})
	if err == nil {
		t.Fatal("a keystroke was typed over a person's own")
	}
	if !strings.Contains(err.Error(), "terminal page") || !strings.Contains(err.Error(), "hand it back") {
		t.Fatalf("the refusal does not tell the model what to do: %v", err)
	}

	// Reading stays open — a person watching a screen the agent cannot see is worse than
	// a silent model — but it is said out loud whose keystrokes made it.
	snap, err := call(t, Terminal{}, env, map[string]any{"op": "snapshot", "terminalId": id})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Output, "terminal page is driving") {
		t.Fatalf("the read is passed off as the agent's own work: %q", snap.Output)
	}
	// A local terminal nobody handed over says nothing of the kind.
	local, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/cat"})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := call(t, Terminal{}, env, map[string]any{
		"op": "snapshot", "terminalId": strings.Fields(local.Output)[1],
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res2.Output, "driving") {
		t.Fatalf("an untouched terminal claims a driver: %q", res2.Output)
	}
}

// The copy a write is protected by has to exist before the write happens, which means a
// failure to take it is not a detail of the outcome but a reason the command does not
// run. A person who approved a change on a server believing it could be undone has to be
// told, in the same breath, that nothing was saved.
func TestRemoteWriteIsBlockedWhenItsCopyCannotBeTaken(t *testing.T) {
	dir := t.TempDir()
	precious := filepath.Join(dir, "precious.conf")
	if err := os.WriteFile(precious, []byte(strings.Repeat("some setting\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	env := shellEnv(t, dir)
	env.CallID = "call_1"
	fakeHosts(t, env, "")
	env.Snapshots = blob.New(t.TempDir())
	env.Config.Remote.Snapshot = "auto"
	// Nothing survives a bound this small, so the copy is refused on its way in. The far
	// side here is this machine's shell, so the file below is a file in a temp directory
	// and the assertion afterwards is whether it is still there.
	env.Config.Remote.SnapshotMaxBytes = 16

	res, err := call(t, Shell{}, env, map[string]any{
		"command": "rm -f " + precious, "host": "prod-web",
	})
	if err == nil {
		t.Fatal("a write went through with nothing saved to take back")
	}
	if !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("the refusal does not say what failed: %v", err)
	}
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("the command ran anyway: %v", err)
	}
	o, ok := AuditOf(res.Data)
	if !ok {
		t.Fatal("a blocked write left the trail with nothing")
	}
	if o.ExitCode != nil {
		t.Fatalf("a command that never ran reported a status: %d", *o.ExitCode)
	}
	if o.SnapshotID != "" || !strings.Contains(o.SnapshotNote, "blocked") {
		t.Fatalf("the row does not say the write was stopped: %+v", o)
	}
}

// A write that could be copied carries the copy's handle, and a write that could not be
// copied says why in the answer rather than only in a column nobody reads before the
// command has already run.
func TestRemoteWriteCarriesOrExplainsItsCopy(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.conf")
	destination := filepath.Join(dir, "destination.conf")
	if err := os.WriteFile(source, []byte("the old contents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The far side is a script here, so a tar of the paths the command names is asked of
	// this machine's tar — which is what makes the bytes real enough to check.
	env := shellEnv(t, dir)
	env.CallID = "call_1"
	fakeHosts(t, env, "")
	env.Snapshots = blob.New(t.TempDir())
	env.Config.Remote.Snapshot = "auto"
	env.Config.Remote.SnapshotMaxBytes = 1 << 20

	res, err := call(t, Shell{}, env, map[string]any{
		"command": "cp " + source + " " + destination, "host": "prod-web",
	})
	if err != nil {
		t.Fatalf("a write with a copy of what it changes was refused: %v\n%s", err, res.Output)
	}
	if _, err := os.Stat(destination); err != nil {
		t.Fatalf("the write did not run: %v", err)
	}
	o, ok := AuditOf(res.Data)
	if !ok || o.SnapshotID == "" {
		t.Fatalf("the copy's handle did not reach the trail: %+v", o)
	}
	if _, err := env.Snapshots.Get(o.SnapshotID); err != nil {
		t.Fatalf("the row names a copy that is not kept: %v", err)
	}
	// A file the command is about to create was not there to copy, and the answer says so
	// next to the handle rather than leaving the copy to look complete.
	if !strings.Contains(o.SnapshotNote, "destination.conf was not there to copy") {
		t.Fatalf("the new file is unmentioned: %+v", o)
	}

	// A command whose effect cannot be bounded by a path is still recorded, and still
	// runs: the arrangement says what was not saved rather than refusing every command
	// this side cannot read.
	res, err = call(t, Shell{}, env, map[string]any{"command": "sh -c true", "host": "prod-web"})
	if err != nil {
		t.Fatalf("a command with no path to copy was blocked: %v\n%s", err, res.Output)
	}
	o, _ = AuditOf(res.Data)
	if o.SnapshotID != "" {
		t.Fatalf("a handle was invented for a copy that could not be taken: %+v", o)
	}
	if !strings.Contains(o.SnapshotNote, "no file system path") {
		t.Fatalf("the missing copy is unexplained: %+v", o)
	}
	if !strings.Contains(res.Output, "no snapshot was taken") {
		t.Fatalf("the model is not told the write has no undo: %q", res.Output)
	}

	// A read is not a write: nothing is said about copies, because nothing needs taking
	// back.
	res, err = call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "snapshot") {
		t.Fatalf("an inspection is lectured about undo: %q", res.Output)
	}
}

// A terminal opened on a machine that can hold one is opened inside that machine's own
// session, which is the difference between a build that survives a laptop closing its
// lid and one that was only ever a connection. The name is derived rather than invented,
// so a session left behind can be found by anybody who knows the alias and the
// conversation, and ending the terminal here ends the session there.
func TestRemoteTerminalIsHeldOpenByTheMachineThatRunsIt(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.SessionID = "ses_9"
	// The fake answers the tmux probe with a version, so nothing here has to assume the
	// machine running the tests has it installed.
	log := fakeHosts(t, env, `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
last=""
for a in "$@"; do last="$a"; done
case "$last" in
  "tmux -V") echo "tmux 3.4"; exit 0 ;;
  *new-session*) echo "in session"; exit 0 ;;
  *kill-session*) echo "killed"; exit 0 ;;
esac
exec /bin/sh -c "$last"
`)
	env.Config.Remote.SessionMode = "auto"

	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web"})
	if err != nil {
		t.Fatalf("a terminal on a machine with tmux was not opened: %v\n%s", err, res.Output)
	}
	want := shell.TmuxSessionName("prod-web", "ses_9")
	if !strings.Contains(res.Output, want) {
		t.Fatalf("the answer does not name the session a person would attach to: %q", res.Output)
	}
	if !strings.Contains(res.Output, "tmux attach -t "+want) {
		t.Fatalf("the answer does not say how to take the keyboard over: %q", res.Output)
	}
	id := strings.Fields(res.Output)[1]
	tm, err := env.Terminals.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if tm.RemoteSession != want {
		t.Fatalf("the terminal does not carry its session: %q", tm.RemoteSession)
	}
	o, ok := AuditOf(res.Data)
	if !ok || o.RemoteSession != want {
		t.Fatalf("the trail does not say where the work is: %+v", o)
	}
	// The far side was asked to open that session, not a shell on its own. The fake keeps
	// the argv of the last call it answered, and the session is what it was last asked for.
	if got := argvLog(t, log); !strings.Contains(got, "new-session -A -s "+want) &&
		!strings.Contains(got, "new-session -A -s '"+want+"'") {
		t.Fatalf("the launcher did not reach the machine: %q", got)
	}

	// Killing the terminal ends the session there as well, because a shell nobody can see
	// and nobody owns is the thing this arrangement was supposed to prevent.
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "kill", "terminalId": id}); err != nil {
		t.Fatalf("killing a held-open terminal failed: %v", err)
	}
	if got := argvLog(t, log); !strings.Contains(got, "kill-session -t '"+want+"'") {
		t.Fatalf("the session was left running: %q", got)
	}
}

// A machine that is not holding sessions is reached the simple way, and a program named
// for the terminal is never put inside one: its own lifetime is what the call is about.
func TestRemoteTerminalFallsBackToABareConnection(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	env.Config.Remote.SessionMode = "raw"

	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "tmux") {
		t.Fatalf("a raw connection claims a session: %q", res.Output)
	}
	if !strings.Contains(res.Output, "ends with this connection") {
		t.Fatalf("the answer hides that the shell dies with it: %q", res.Output)
	}
	id := strings.Fields(res.Output)[1]
	tm, err := env.Terminals.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if tm.RemoteSession != "" {
		t.Fatalf("a raw connection invented a session: %q", tm.RemoteSession)
	}

	// A named program is that program's life, not a session's.
	env.Config.Remote.SessionMode = "auto"
	res, err = call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web", "command": "cat"})
	if err != nil {
		t.Fatal(err)
	}
	id = strings.Fields(res.Output)[1]
	tm, _ = env.Terminals.Get(id)
	if tm.RemoteSession != "" {
		t.Fatalf("a program was put in a session: %+v", tm)
	}
}

// Keystrokes are the one remote work this program cannot describe before they are typed,
// so a line being submitted is weighed where it is finally readable — and a refusal stops
// it before the far shell ever sees it.
func TestRemoteKeystrokesAreWeighedAsTheLineTheySubmit(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_9"
	fakeHosts(t, env, "")
	var asked []string
	env.Ask = func(_ context.Context, c core.PermissionCheck) (core.Decision, error) {
		asked = append(asked, c.Action+" "+strings.Join(c.Resources, ","))
		if strings.Contains(strings.Join(c.Resources, ","), "rm -rf") {
			return core.DecisionReject, nil
		}
		return core.DecisionOnce, nil
	}
	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]

	// Motion in a prompt is not a command, and is not asked about as one.
	asked = nil
	if _, err := call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": id, "keys": "systemctl restart nginx",
	}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Fatalf("an unfinished line was put to the permission layer: %q", asked)
	}

	// The same text with a newline is a command on a server, and is weighed as one.
	asked = nil
	if _, err := call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": id, "keys": "uptime\n",
	}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], policy.ActionShellRemoteRead+" prod-web:uptime") {
		t.Fatalf("the submitted line was not weighed on its machine: %q", asked)
	}

	asked = nil
	_, err = call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": id, "keys": "rm -rf /srv/data\n",
	})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a refused line reached the machine anyway: %v", err)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], policy.ActionShellRemote+" prod-web:") {
		t.Fatalf("the destructive line was weighed under the wrong rule: %q", asked)
	}
	// The keystrokes that were refused never reached the screen: the far shell echoes what
	// it is given, so the refused text appearing at all would mean it had been typed.
	tm, err := env.Terminals.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := tail(tm, 8<<10); strings.Contains(got, "rm -rf") {
		t.Fatalf("a refused keystroke was typed anyway: %q", got)
	}

	// A local terminal is nobody else's machine: the same call is not asked about twice.
	env2 := shellEnv(t, t.TempDir())
	fakeHosts(t, env2, "")
	asked = nil
	env2.Ask = func(_ context.Context, c core.PermissionCheck) (core.Decision, error) {
		asked = append(asked, c.Action)
		return core.DecisionOnce, nil
	}
	res, err = call(t, Terminal{}, env2, map[string]any{"op": "spawn", "command": "cat"})
	if err != nil {
		t.Fatal(err)
	}
	id = strings.Fields(res.Output)[1]
	if _, err := call(t, Terminal{}, env2, map[string]any{
		"op": "send", "terminalId": id, "keys": "rm -rf /srv/data\n",
	}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Fatalf("a local keystroke was asked about as remote work: %q", asked)
	}
}

// Watching another conversation's live shell on a server is the one read that shows a
// machine rather than a repository, so the host is what gets asked about — once, and with
// an answer that can be kept. Another conversation's local program stays its own.
func TestWatchingAServersTerminalIsWeighedOnItsHost(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_watch"
	fakeHosts(t, env, "")
	var asked []string
	env.Ask = func(_ context.Context, c core.PermissionCheck) (core.Decision, error) {
		asked = append(asked, c.Action+" "+strings.Join(c.Resources, ","))
		return core.DecisionOnce, nil
	}
	// A terminal a different conversation opened on prod-web, in the registry this
	// application shares.
	other, err := env.Terminals.Spawn(context.Background(), shell.SpawnOptions{
		Scope: "ses_other", Command: "/bin/cat", Host: "prod-web", Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The screen has to have something on it to be pointed at: the far side is this
	// machine's cat, so what is typed is what comes back.
	if err := other.Send("watched\n"); err != nil {
		t.Fatal(err)
	}
	if err := other.Wait(context.Background(), 400*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	res, err := call(t, Terminal{}, env, map[string]any{"op": "attach", "terminalId": other.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := policy.ActionAttachRemote + " " + policy.RemoteResource("prod-web", "terminal "+other.ID)
	if len(asked) != 1 || asked[0] != want {
		t.Fatalf("the watch was weighed as %q, want %q", asked, want)
	}
	// The chat line names the machine, the owner and the fact that nothing here can type.
	for _, phrase := range []string{"prod-web", "ses_other", "read-only", "keyboard is not yours"} {
		if !strings.Contains(res.Output, phrase) {
			t.Fatalf("the watch does not say %q: %q", phrase, res.Output)
		}
	}
	ref, ok := TerminalOf(res.Data)
	if !ok {
		t.Fatal("a call that looked at a live session left no pointer to it")
	}
	if ref.TerminalID != other.ID || ref.Host != "prod-web" || ref.Scope != "ses_other" {
		t.Fatalf("the card points somewhere else: %+v", ref)
	}
	if ref.OffsetEnd <= 0 || ref.Columns != 80 || ref.Rows != 24 {
		t.Fatalf("the card names no bytes and no screen: %+v", ref)
	}

	// A refusal is the end of it: the screen is not handed over, and the reason says which
	// machine was said no to.
	env.Ask = func(_ context.Context, _ core.PermissionCheck) (core.Decision, error) {
		return core.DecisionReject, nil
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "attach", "terminalId": other.ID}); err == nil {
		t.Fatal("a refused watch returned the server's screen anyway")
	} else if !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "prod-web") {
		t.Fatalf("the refusal does not name the machine: %v", err)
	}
}

// The conversation that opened a terminal can already read it; making it ask about its own
// session would train a person to press yes at a server without looking.
func TestWatchingOnesOwnTerminalNeedsNoApproval(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	n := 0
	env.Ask = func(_ context.Context, _ core.PermissionCheck) (core.Decision, error) {
		n++
		return core.DecisionOnce, nil
	}
	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]
	// The spawn itself is an interactive shell on another machine and is weighed as one.
	n = 0
	att, err := call(t, Terminal{}, env, map[string]any{"op": "attach", "terminalId": id})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("reading a session of this conversation was put to the permission layer %d times", n)
	}
	if strings.Contains(att.Output, "keyboard is not yours") {
		t.Fatalf("this conversation was told it cannot drive the terminal it opened: %q", att.Output)
	}
	ref, ok := TerminalOf(att.Data)
	if !ok || ref.Scope != env.SessionID || ref.Host != "prod-web" {
		t.Fatalf("no card for the terminal this conversation is watching: %+v", ref)
	}
	// A local program another conversation opened is not a machine, and is not readable
	// from here at all.
	local, err := env.Terminals.Spawn(context.Background(), shell.SpawnOptions{
		Scope: "ses_other", Command: "/bin/cat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "attach", "terminalId": local.ID}); err == nil {
		t.Fatal("another conversation's local shell was readable")
	} else if !strings.Contains(err.Error(), "another session") {
		t.Fatalf("the refusal is not the one this conversation can act on: %v", err)
	}
	if n != 0 {
		t.Fatalf("a refusal that needed no decision still asked: %d", n)
	}
}

// The card is the chat's anchor to the terminal page, so every call that moved a live
// session names it: an operation the model describes in words is an operation a person
// has to be able to go and look at.
func TestEveryCallOnALiveSessionPointsAtIt(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	env.Ask = func(_ context.Context, _ core.PermissionCheck) (core.Decision, error) {
		return core.DecisionOnce, nil
	}
	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web", "command": "cat"})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(res.Output)[1]
	spawned, ok := TerminalOf(res.Data)
	if !ok {
		t.Fatal("a terminal opened with no card: a person cannot find the page that shows it")
	}
	if spawned.TerminalID != id || spawned.Host != "prod-web" {
		t.Fatalf("the spawn card names %+v", spawned)
	}
	sent, err := call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": id, "keys": "uptime\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := TerminalOf(sent.Data)
	if !ok {
		t.Fatal("the keystrokes left no pointer to what they moved")
	}
	if ref.OffsetStart != spawned.OffsetEnd || ref.OffsetEnd <= ref.OffsetStart {
		t.Fatalf("the send card does not cover the bytes the send moved: %+v after %+v", ref, spawned)
	}
	// A local terminal gets the card as well — the page is the same one — and no trail row,
	// because nothing on another machine was touched.
	local, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/cat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := TerminalOf(local.Data); !ok {
		t.Fatal("a local terminal left no card")
	}
	if _, ok := AuditOf(local.Data); ok {
		t.Fatal("a local spawn reported a trail outcome")
	}
}

// A passphrase is handed to ssh through the environment and is never repeated on purpose.
// The second line is still worth having: an unhappy ssh prints the question it was
// answering, a wrapper that dumps a child's environment names the variable, and the cost of
// getting it wrong is a secret that outlives the command in a transcript, a spill file and a
// database row nobody thought to clean.
func TestPassphraseIsTakenOutOfWhatComesBack(t *testing.T) {
	testenv.NotOn(t, "windows", "the passphrase helper, which needs a POSIX ssh")
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_secret"
	log := fakeHosts(t, env, "")
	h := env.Config.Remote.Hosts["prod-web"]
	h.Passphrase = "hunter2"
	env.Config.Remote.Hosts["prod-web"] = h

	// The fake ssh runs the payload with the environment it was given, which is the one the
	// passphrase travels in: this is the leak, produced on purpose.
	res, err := call(t, Shell{}, env, map[string]any{
		"host": "prod-web", "command": "echo $COPHER_SSH_PASSPHRASE",
	})
	if err != nil {
		t.Fatalf("the command failed: %v (%q)", err, res.Output)
	}
	if strings.Contains(res.Output, "hunter2") {
		t.Fatalf("the passphrase came back through the transcript: %q", res.Output)
	}
	if !strings.Contains(res.Output, "[redacted passphrase]") {
		t.Fatalf("what was taken out is not said: %q", res.Output)
	}
	// And the argv still holds no secret: an argument is a line on a process list.
	if strings.Contains(argvLog(t, log), "hunter2") {
		t.Fatal("the passphrase reached ssh as an argument")
	}
}

// A refused connection is the failure a person cannot do anything with on their own: ssh's
// sentence is about a key, and which of three arrangements was missing is not in it. So the
// machine is asked — no agent, an empty agent, and a key that is not on this disk are three
// different things to fix.
func TestARefusedConnectionSaysWhatWasTried(t *testing.T) {
	dir := t.TempDir()
	env := shellEnv(t, dir)
	t.Setenv("SSH_AUTH_SOCK", "")
	refuser := `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
echo "deploy@10.0.0.8: Permission denied (publickey)." >&2
exit 255
`
	log := fakeHosts(t, env, refuser)
	sshDir := filepath.Dir(log)

	_, err := call(t, Shell{}, env, map[string]any{"host": "prod-web", "command": "uptime"})
	if err == nil {
		t.Fatal("a connection that never happened was reported as a command that ran")
	}
	for _, phrase := range []string{"ssh exit 255", "declares no key and no passphrase", "no ssh agent is running"} {
		if !strings.Contains(err.Error(), phrase) {
			t.Fatalf("the refusal does not say %q: %v", phrase, err)
		}
	}

	// A key that was named and is not there is the other failure, and it is worth the path
	// because that path is what has to be fixed.
	h := env.Config.Remote.Hosts["prod-web"]
	h.Key = filepath.Join(dir, "id_ed25519")
	env.Config.Remote.Hosts["prod-web"] = h
	_, err = call(t, Shell{}, env, map[string]any{"host": "prod-web", "command": "uptime"})
	if err == nil || !strings.Contains(err.Error(), "is not readable here") {
		t.Fatalf("a missing identity file was not named: %v", err)
	}

	// An agent that answers is said with its count, because "the agent has nothing in it" is
	// the sentence that explains a publickey refusal on a machine with a working key.
	if err := os.WriteFile(filepath.Join(sshDir, "ssh-add"),
		[]byte("#!/bin/sh\nprintf 'SHA256:aaa deploy@box\\nSHA256:bbb web@box\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_AUTH_SOCK", "/tmp/not-a-real-socket")
	_, err = call(t, Shell{}, env, map[string]any{"host": "prod-web", "command": "uptime"})
	if err == nil || !strings.Contains(err.Error(), "holds 2 identities") {
		t.Fatalf("what the agent holds was not reported: %v", err)
	}

	// A login shell that never became one is the same failure, and the person who asked for a
	// terminal is the one who needs the answer. The agent is emptied first: the case above
	// named one, and this case is about the machine that has nothing to answer with.
	t.Setenv("SSH_AUTH_SOCK", "")
	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "host": "prod-web"})
	if err != nil {
		t.Fatalf("a refused login is reported by the spawn line, not as an error: %v", err)
	}
	if !strings.Contains(res.Output, "Permission denied") || !strings.Contains(res.Output, "no ssh agent is running") {
		t.Fatalf("the spawn of a dead session says nothing about why: %q", res.Output)
	}
}
