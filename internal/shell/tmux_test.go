package shell

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A remote session that runs inside tmux outlives the connection that opened it, keeps
// its own record of the screen, and can be taken over on the server itself. All three
// depend on one string this program writes and a shell on the other side parses, so
// these tests run the scripts for real, with /bin/sh standing in for the far side.

func TestTmuxSessionNameIsStableReadableAndOurs(t *testing.T) {
	got := TmuxSessionName("prod-web", "ses_00J8K3M4Q7Z1")
	if got != "copher-prod-web-ses_00J8K3M4Q7Z1" {
		t.Fatalf("name = %q, want the machine and the conversation to be readable in it", got)
	}
	// tmux refuses "." and ":" in a session name, and a name that cannot be typed is a
	// session a person on the server cannot attach to.
	if strings.ContainsAny(got, ".: ") {
		t.Fatalf("name %q cannot be used with tmux", got)
	}
	if again := TmuxSessionName("prod-web", "ses_00J8K3M4Q7Z1"); again != got {
		t.Fatal("the same conversation named two sessions, so a leftover cannot be found")
	}
	long := TmuxSessionName(strings.Repeat("host", 30), strings.Repeat("ses_", 20))
	if len(long) > 48 {
		t.Fatalf("name %q is %d characters, too long to be listed usefully", long, len(long))
	}
	if long != TmuxSessionName(strings.Repeat("host", 30), strings.Repeat("ses_", 20)) {
		t.Fatal("the truncated name is not derived from the same inputs")
	}
	// Two machines whose names share the cut are not allowed to land on one session:
	// attaching to the wrong server's shell is the failure this guards.
	a := TmuxSessionName(strings.Repeat("a", 60)+"-one", "ses_x")
	b := TmuxSessionName(strings.Repeat("a", 60)+"-two", "ses_x")
	if a == b {
		t.Fatalf("two hosts share session name %q", a)
	}
	for _, bad := range []string{"", "two words", "it's", "/abs/path"} {
		if _, err := TmuxKillCommand(bad); err == nil {
			t.Errorf("kill accepted session name %q", bad)
		}
	}
}

func TestTmuxLauncherAsksForTheSessionAndItsRecord(t *testing.T) {
	script, err := TmuxLauncher("copher-prod-web-ses_1", "/home/deploy/.copher/remote-audit.log")
	if err != nil {
		t.Fatal(err)
	}
	// "-A" is the resume: reopening a dropped connection returns to the same shell
	// rather than starting a second one on the same work.
	if !strings.Contains(script, "new-session -A -s 'copher-prod-web-ses_1'") {
		t.Fatalf("launcher does not reopen the same session: %q", script)
	}
	// The chained pipe-pane is what the far machine writes its own transcript with, and
	// "-o" is why opening the same session ten times does not pipe it ten times.
	if !strings.Contains(script, `\; pipe-pane -o 'cat >> "/home/deploy/.copher/remote-audit.log"'`) {
		t.Fatalf("launcher has no host-side record: %q", script)
	}
	if !strings.HasPrefix(script, "exec ") {
		t.Fatalf("launcher replaces nothing: %q — the ssh process should become tmux", script)
	}
	// A machine without a place to log still gets the session: the record and the
	// surviving work are separate promises.
	plain, err := TmuxLauncher("copher-prod-web-ses_1", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "pipe-pane") {
		t.Fatalf("a disabled log still writes somewhere: %q", plain)
	}
	for _, bad := range []string{"relative.log", "it's", "/tmp/two words"} {
		if _, err := TmuxLauncher("copher-x", bad); err == nil {
			t.Errorf("log path %q was accepted", bad)
		}
	}
	if _, err := TmuxLauncher("copher x", ""); err == nil {
		t.Error("a session name needing quoting was accepted")
	}
}

func TestValidRemotePathHoldsWhatAShellCanQuote(t *testing.T) {
	for _, good := range []string{"/tmp/audit.log", "~/remote-audit.log", "/var/log/copher/one,two.log"} {
		if !ValidRemotePath(good) {
			t.Errorf("ValidRemotePath(%q) refused a writable path", good)
		}
	}
	// Every one of these ends the single-quoted string and starts something else.
	for _, bad := range []string{"", "relative.log", "/tmp/it's", `/tmp/a\b`, "/tmp/two words", "/tmp/$(id)", "/tmp/a'b", "/tmp/;rm"} {
		if ValidRemotePath(bad) {
			t.Errorf("ValidRemotePath(%q) accepted it", bad)
		}
	}
}

// The log the far machine writes is only evidence if the shell on that machine actually
// runs the script this program printed. Running it here is the closest honest test
// available without a server: same /bin/sh, same quoting rules, same $?
func TestHostLogScriptRunsAndRecordsForReal(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "remote-audit.log")
	if !ValidRemotePath(log) {
		t.Skipf("the test directory %q is not a path a remote script can hold", log)
	}
	const token = "call_4"
	script, err := RemoteScriptWith(ScriptOptions{
		Command: "echo hello; echo oops >&2; (exit 3)",
		Token:   token,
		Log:     log,
		Header:  "ts=2026-11-03T00:00:00Z call=" + token,
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("running the script gave %v, want the far command's status 3", err)
	}
	res := ParseRemoteResult(out.String(), token)
	if !res.Completed || res.Code != 3 {
		t.Fatalf("marker gave %+v from %q", res, out.String())
	}
	// Both streams arrive here, in order, and neither the markers nor the log header is
	// part of the body the model reads.
	if !strings.Contains(res.Body, "hello") || !strings.Contains(res.Body, "oops") {
		t.Fatalf("body = %q, want stdout and stderr together", res.Body)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the machine kept no record: %v", err)
	}
	text := string(raw)
	for _, want := range []string{"hello", "oops", "rc=3 end", "ts=2026-11-03T00:00:00Z"} {
		if !strings.Contains(text, want) {
			t.Errorf("the host-side log is missing %q, it holds:\n%s", want, text)
		}
	}
	// The command text is in the log encoded, because a command with newlines in it
	// would otherwise write a record that is not a line. Decoding it must give back
	// exactly what was run — a log that paraphrases its own evidence is not one.
	var encoded string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "cmd_b64=") {
			encoded = strings.TrimPrefix(line, "cmd_b64=")
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("the log's command line %q does not decode: %v", encoded, err)
	}
	if string(decoded) != "echo hello; echo oops >&2; (exit 3)" {
		t.Fatalf("the log says the machine was asked to run %q", decoded)
	}
	// The markers are this program's bookkeeping. They belong in the transcript a person
	// watches and in the row that points at it, not in a log the server wrote about
	// itself.
	if strings.Contains(text, sentinelMarker) {
		t.Errorf("the host-side log holds our own markers:\n%s", text)
	}
	// The scratch file the output was collected in is gone, and so is the file the
	// header was written with: one command leaves one record, not a directory of them.
	if left, _ := filepath.Glob(filepath.Join(dir, "copher-*")); len(left) > 0 {
		t.Errorf("the script left %q behind", left)
	}
}

// A command that says "exit" leaves the far shell itself, so neither the closing marker
// nor the log line is ever printed. That is the command answering, not the wrapper
// failing: the status still arrives as ssh's own, and the record this side keeps is the
// one that exists.
func TestHostLogCannotRecordACommandThatEndsTheShell(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "remote-audit.log")
	script, err := RemoteScriptWith(ScriptOptions{Command: "echo bye; exit 7", Token: "call_8", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 7 {
		t.Fatalf("running the script gave %v, want the status the command exited with", err)
	}
	res := ParseRemoteResult(string(out), "call_8")
	if res.Completed {
		t.Fatalf("a shell that ended itself reported a marker: %+v", res)
	}
	if _, err := os.ReadFile(log); err == nil {
		t.Fatal("a record was written for a command that never reached the end of the script")
	}
}

// A log path a person writes as "~/…" is the normal case, and a tilde inside quotes is
// not a home directory: it is a directory called "~" in whatever the far shell happened
// to start in. The script is asked to run for real, with HOME pointing somewhere the
// test can look at.
func TestHomeRelativeLogLandsInTheHomeItBelongsTo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	script, err := RemoteScriptWith(ScriptOptions{Command: "echo written", Token: "call_5", Log: "~/remote-audit.log"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("the script failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(home, "remote-audit.log"))
	if err != nil {
		t.Fatalf("nothing landed in the home directory: %v", err)
	}
	if !strings.Contains(string(raw), "written") {
		t.Fatalf("the log holds %q", raw)
	}
	if _, err := os.Stat("~/remote-audit.log"); err == nil {
		t.Fatal("a directory named ~ was created instead of the home directory")
	}
	// The pane's command is handed to tmux to run later, so $HOME has to survive as
	// text rather than being expanded by the shell that starts the session.
	launcher, err := TmuxLauncher("copher-prod-ses_1", "~/remote-audit.log")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launcher, `cat >> "$HOME/remote-audit.log"`) {
		t.Fatalf("the pane was told to write to a literal ~: %q", launcher)
	}
}
func TestNoHostLogStreamsWithoutCollecting(t *testing.T) {
	script, err := RemoteScriptWith(ScriptOptions{Command: "uptime", Token: "call_1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "cat ") || strings.Contains(script, ">>") {
		t.Fatalf("a script with nowhere to log still writes a file:\n%s", script)
	}
	if !strings.HasPrefix(script, "echo "+sentinelMarker+"call_1:begin") {
		t.Fatalf("the marker no longer opens the script:\n%s", script)
	}
}

func TestAskPassAnswersWithoutSayingToWhom(t *testing.T) {
	if _, err := NewAskPass(""); err == nil {
		t.Fatal("an empty passphrase built a helper")
	}
	a, err := NewAskPass("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	env := a.Env()
	joined := strings.Join(env, " ")
	for _, want := range []string{"SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=force", "COPHER_SSH_PASSPHRASE=hunter2"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ssh was not told %q, it was told %q", want, joined)
		}
	}
	if a.Secret() != "hunter2" {
		t.Fatal("the caller cannot scrub a secret it cannot name")
	}
	// The helper file is the part that outlives the process, so it is the part that must
	// not hold the answer.
	helper := strings.TrimPrefix(env[0], "SSH_ASKPASS=")
	body, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "hunter2") {
		t.Fatalf("the helper holds the passphrase: %s", body)
	}
	if info, err := os.Stat(filepath.Dir(helper)); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the helper directory is readable by others: %v %v", info, err)
	}
	// Run it the way ssh would: the question as an argument, the answer on stdout.
	if runtimeHasShell() {
		cmd := exec.Command("/bin/sh", helper, "Enter passphrase for key '/home/me/.ssh/id_prod':")
		cmd.Env = append(os.Environ(), env...)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("the helper failed: %v", err)
		}
		if out.String() != "hunter2\n" {
			t.Fatalf("the helper answered %q", out.String())
		}
		// The question is ignored on purpose: it is the only thing that could tell a
		// password prompt from a passphrase one, and this program answers neither.
		if strings.Contains(out.String(), "Enter passphrase") {
			t.Fatal("the helper echoed ssh's question back into its answer")
		}
	}
	a.Close()
	if _, err := os.Stat(filepath.Dir(helper)); !os.IsNotExist(err) {
		t.Fatal("closing the helper left its directory behind")
	}
}

func runtimeHasShell() bool {
	_, err := exec.LookPath("/bin/sh")
	return err == nil
}

// An identity file is an argument, so the one shape that matters is that it stays one:
// a value beginning with "-" is an ssh option wearing a filename.
func TestIdentityFileStaysAnArgument(t *testing.T) {
	o := RemoteOptions{Alias: "prod", IdentityFile: "/home/me/.ssh/id_prod"}
	_, args, err := o.Argv("uptime")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-i /home/me/.ssh/id_prod") {
		t.Fatalf("the key never reached ssh: %q", joined)
	}
	// IdentitiesOnly is what stops ssh from offering every key the agent holds, which
	// trips a server's MaxAuthTries and reads as a broken host.
	if !strings.Contains(joined, "IdentitiesOnly=yes") {
		t.Fatalf("ssh will offer other keys instead: %q", joined)
	}
	for _, bad := range []string{"-oProxyCommand=touch /tmp/pwned", "line\nbreak"} {
		o := RemoteOptions{Alias: "prod", IdentityFile: bad}
		if _, _, err := o.Argv("uptime"); err == nil {
			t.Errorf("identity %q was passed straight through", bad)
		}
	}
	// BatchMode is the difference between a failure and a turn waiting on a keyboard
	// nobody is at. It is only lifted where an answer was prepared.
	_, plainArgs, err := (RemoteOptions{Alias: "prod"}).Argv("uptime")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plainArgs, " "), "BatchMode=yes") {
		t.Fatalf("a host with no prepared answer may still stop and ask: %q", plainArgs)
	}
}

func TestArgvCarriesThePassphraseHelperOnlyToTheChild(t *testing.T) {
	a, err := NewAskPass("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	o := RemoteOptions{Alias: "prod", AskPass: a}
	exe, args, err := o.Argv("uptime")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "BatchMode=no") {
		t.Fatalf("ssh was told not to ask even though it has an answer: %q", args)
	}
	for _, arg := range args {
		if strings.Contains(arg, "hunter2") {
			t.Fatalf("the passphrase is an argument, visible in ps: %q", arg)
		}
	}
	if exe != "ssh" {
		t.Fatalf("exe = %q", exe)
	}
	if !strings.Contains(strings.Join(o.ExtraEnv(), " "), "SSH_ASKPASS=") {
		t.Fatal("the child was not told how to answer")
	}
	if (RemoteOptions{Alias: "prod"}).ExtraEnv() != nil {
		t.Fatal("a host with no passphrase still gets an environment to leak")
	}
}
