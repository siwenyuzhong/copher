package tool

import (
	"strings"
	"testing"
)

// A model that types `ssh <declared machine> <command>` into the local shell has
// already been told the line is remote work — the approval named the machine — but
// execution used to hand it to the local ssh with nothing saved behind it, and the
// Permission denied that came back read like "the server has no password". The
// reroute is what makes the side door reach the same pipeline, and the same
// credentials, as host=.
func TestABareSSHLineToADeclaredHostRunsThroughItsPipeline(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_reroute"
	log := fakeHosts(t, env, "")

	res, err := call(t, Shell{}, env, map[string]any{
		"command": "ssh 10.0.0.8 echo through the pipeline",
	})
	if err != nil {
		t.Fatalf("a bare ssh line to a declared host failed here: %v\n%s", err, res.Output)
	}
	// The note tells the model what happened and what to type next time; the
	// remote tag says which machine answered.
	for _, want := range []string{"bare `ssh 10.0.0.8 ...`", "declared host \"prod-web\"", `pass host="prod-web"`, "[remote prod-web"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("the result never said %q:\n%s", want, res.Output)
		}
	}
	if !strings.Contains(res.Output, "through the pipeline") {
		t.Fatalf("the far command did not run: %q", res.Output)
	}
	// And it reached the machine the declared way: the configured user and port,
	// not whatever the local ssh would have guessed.
	joined := argvLog(t, log)
	for _, want := range []string{"deploy@10.0.0.8", "-p", "2222", "BatchMode=yes"} {
		if !strings.Contains(joined, want) {
			t.Errorf("ssh argv is missing %q:\n%s", want, joined)
		}
	}
}

// The reroute takes exactly the shape it can carry across faithfully, and nothing
// else: a compound line mixes local work that cannot move, an interactive ssh has
// no far command, and a file mover is not a shell call at all.
func TestTheRerouteOnlyTakesBareSingleSSHLines(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	cases := []struct {
		command string
		want    bool
	}{
		{`ssh 10.0.0.8 df -h`, true},
		{`ssh prod-web df -h`, true},                  // the alias spelling reaches the same host
		{`sshpass -p typed ssh 10.0.0.8 df -h`, true}, // the saved credentials are the authority
		{`ssh 10.0.0.8`, false},                       // interactive: nothing to carry across
		{`ssh 9.9.9.9 df -h`, false},                  // nobody declared that machine
		{`scp ./f 10.0.0.8:/tmp`, false},              // a mover, not a far command
		{`sftp 10.0.0.8 df -h`, false},                // a different program's words
		{`ssh 10.0.0.8 df -h && echo local`, false},   // mixes local work in
		{`echo hi`, false},
	}
	for _, c := range cases {
		out, note, ok := reroutedRemote(env, shellInput{Command: c.command})
		if ok != c.want {
			t.Errorf("reroutedRemote(%q) = %v, want %v", c.command, ok, c.want)
			continue
		}
		if ok {
			if out.Host != "prod-web" || !strings.Contains(out.Command, "df -h") {
				t.Errorf("rerouted input = %+v", out)
			}
			if !strings.Contains(note, "host=\"prod-web\"") {
				t.Errorf("the note does not name the front door: %q", note)
			}
		}
	}
}

// The other spelling the same model writes: the address in a `-o HostName=` option
// and the command pushed into the slot where ssh reads a hostname. Local ssh then
// answers "hostname contains invalid characters" and exits 255 without connecting,
// which is not the machine refusing work — it is the line never having named a
// machine to the parser. Both halves are in the line, so the reroute reads them out
// of it and runs the ask through the declared host's pipeline.
func TestAHostNameOptionAndACommandInTheHostSlotIsRerouted(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_hostname"
	log := fakeHosts(t, env, "")

	res, err := call(t, Shell{}, env, map[string]any{
		"command": `ssh -o HostName=10.0.0.8 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "echo the df shape" 2>&1`,
	})
	if err != nil {
		t.Fatalf("a `-o HostName=` line to a declared host failed here: %v\n%s", err, res.Output)
	}
	if !strings.Contains(res.Output, "the df shape") {
		t.Fatalf("the words in the host slot were not what ran:\n%s", res.Output)
	}
	if !strings.Contains(res.Output, "[remote prod-web") {
		t.Errorf("the result does not say which machine answered:\n%s", res.Output)
	}
	// The far side got the whole ask, redirect included, as one command line.
	joined := argvLog(t, log)
	if !strings.Contains(joined, `echo the df shape 2>&1`) || !strings.Contains(joined, "deploy@10.0.0.8") {
		t.Errorf("ssh argv is wrong:\n%s", joined)
	}
}

// The line asks for a login; the declaration says who. Running the work as the
// saved root when the model said `deploy@` is a wider approval than anybody signed,
// and the reverse is a machine's owner changed in passing. So a line whose login
// disagrees with the declaration is not taken over: it runs where it was typed,
// as the person it named.
func TestALineNamingAnotherLoginIsNotTakenOver(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	fakeHosts(t, env, "")
	for _, command := range []string{
		`ssh operator@10.0.0.8 df -h`,
		`ssh -o User=operator 10.0.0.8 df -h`,
		`ssh -l operator 10.0.0.8 df -h`,
	} {
		if _, _, ok := reroutedRemote(env, shellInput{Command: command}); ok {
			t.Errorf("reroutedRemote(%q) took over a login the declaration does not name", command)
		}
	}
	// The login the declaration does name is still taken over, in either spelling.
	for _, command := range []string{`ssh deploy@10.0.0.8 df -h`, `ssh -o User=deploy 10.0.0.8 df -h`} {
		out, _, ok := reroutedRemote(env, shellInput{Command: command})
		if !ok || out.Host != "prod-web" {
			t.Errorf("reroutedRemote(%q) = %+v, %v; the declared login should be taken over", command, out, ok)
		}
	}
}
