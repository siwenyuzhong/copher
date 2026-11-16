package shell

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// An ssh agent is the arrangement this program would rather not compete with. A key the
// person unlocked this morning, held in a process they control, is a credential that
// never appears in a configuration file, a database, or a command line — which is the
// whole reason the remote host is reached with the system's ssh rather than a key loaded
// here.
//
// So the first question about a server that refused the door is not "what did we try",
// it is "was there anything here to try with", and that is a question only the machine
// itself can answer.

// Agent is what this machine's ssh agent says about itself.
type Agent struct {
	// Socket is SSH_AUTH_SOCK: the address ssh talks to. Empty means there is no agent
	// for this process, so every key has to be named and unlocked here instead.
	Socket string
	// Keys counts the identities the agent will answer with. Negative means the agent
	// was named but did not answer, which is a socket left behind by a session that has
	// since died rather than an empty purse — and the two need different advice, so they
	// are kept apart instead of both reading as zero.
	Keys int
	// Note is what the agent itself said, for the reader who wants the words rather than
	// the count.
	Note string
}

// Reachable is whether there is an agent to ask that will answer.
func (a Agent) Reachable() bool { return a.Socket != "" && a.Keys >= 0 }

// ProbeAgent asks this machine's ssh agent how many identities it holds.
//
// It runs a program, so it belongs where a person is asking — a server that refused a
// connection, an inventory a page reads — and not on the path of every command. ssh-add
// handed a socket with nothing behind it waits, which is why the deadline is the
// caller's and the answer for a probe that missed it is "did not answer" rather than
// "no keys".
func ProbeAgent(ctx context.Context, sshBin string, timeout time.Duration) Agent {
	a := Agent{Socket: strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")), Keys: -1}
	if a.Socket == "" {
		return a
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The buffer is filled by hand rather than with CombinedOutput, because that helper
	// waits for the pipes and not just for the program: ssh-add is a script, the thing it
	// runs is what is actually holding a dead socket open, and killing the script alone
	// leaves the probe waiting on a grandchild. The group is what gets stopped.
	var out bytes.Buffer
	cmd := exec.CommandContext(runCtx, sshAddFor(sshBin), "-l")
	cmd.Stdout = &out
	cmd.Stderr = &out
	SetProcGroup(cmd)
	cmd.Cancel = func() error {
		KillGroup(cmd)
		return nil
	}
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if runCtx.Err() == context.DeadlineExceeded {
		a.Note = "ssh-add did not answer within " + timeout.String()
		return a
	}
	if err != nil {
		// An agent that is running and holds nothing answers with the same nonzero
		// status as one that is not there, so the words are what tells them apart.
		if strings.Contains(text, "no identities") {
			a.Keys = 0
			a.Note = text
			return a
		}
		a.Note = text
		return a
	}
	a.Keys = len(strings.Split(text, "\n"))
	a.Note = text
	return a
}

// sshAddFor names the ssh-add beside the ssh in use. The two ship together, and a person
// who pointed the configuration at a Homebrew or a Home-dir ssh meant that one, so the
// probe asks the same install's agent and not whatever PATH happens to hold.
func sshAddFor(sshBin string) string {
	sshBin = strings.TrimSpace(sshBin)
	if sshBin == "" {
		return "ssh-add"
	}
	if !strings.ContainsAny(sshBin, `/\`) {
		return "ssh-add"
	}
	return filepath.Join(filepath.Dir(sshBin), "ssh-add")
}
