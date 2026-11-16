package shell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// ssh asks for a passphrase by opening a terminal or an X program, and neither exists
// for a process whose whole job is to carry a command to another machine. What it will
// consult instead is SSH_ASKPASS: a program it runs, to which it hands the question as
// an argument, and whose standard output is the answer.
//
// That is the only reason this file exists, and the shape of it is dictated by one
// rule: a passphrase must never become something a person can read off a process list,
// a transcript or a log line. An argument is all three. An environment variable belongs
// to the one child process that needs it and goes when the child does.

// AskPass is the answer to one ssh prompt: a program to run, and the environment that
// lets it answer.
type AskPass struct {
	dir    string
	env    []string
	secret string
}

// NewAskPass prepares to answer a passphrase prompt with the given secret.
//
// The helper reads its answer from the environment and ignores the question ssh asks.
// Ignoring it is deliberate: the same helper would be run for a password prompt, and a
// machine that wants a password is a machine this program does not talk to. Handing it
// the key passphrase is a wrong secret rather than a leak — authentication fails, and
// the failure is what the person sees.
//
// SSH_ASKPASS_REQUIRE=force is OpenSSH 8.4 and newer. Older ssh consults the helper
// only when it has no controlling terminal, which is true of a spawned command but not
// of a terminal pty: there, the key has to be in the agent, and the honest answer is to
// put it there.
func NewAskPass(passphrase string) (*AskPass, error) {
	if passphrase == "" {
		return nil, errors.New("remote: no passphrase to answer with")
	}
	if runtime.GOOS == "windows" {
		return nil, errors.New("remote: a passphrase-protected key needs the ssh agent on Windows; put it there with ssh-add")
	}
	dir, err := os.MkdirTemp("", "copher-askpass-")
	if err != nil {
		return nil, fmt.Errorf("remote: cannot prepare the passphrase helper: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	helper := filepath.Join(dir, "askpass.sh")
	// The file holds no secret: it prints what its own environment says. What is in the
	// directory is a question with no answer written next to it.
	const body = "#!/bin/sh\nprintf '%s\\n' \"$COPHER_SSH_PASSPHRASE\"\n"
	if err := os.WriteFile(helper, []byte(body), 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &AskPass{
		dir:    dir,
		env:    []string{"SSH_ASKPASS=" + helper, "SSH_ASKPASS_REQUIRE=force", "COPHER_SSH_PASSPHRASE=" + passphrase},
		secret: passphrase,
	}, nil
}

// Env is what to add to the ssh child's environment. The caller appends it to its own
// rather than replacing, and must not write it into a log.
func (a *AskPass) Env() []string {
	if a == nil {
		return nil
	}
	return a.env
}

// Secret is the passphrase, handed back so whatever comes out of ssh can be scrubbed of
// it. An ssh that is unhappy tends to repeat the question it was asking.
func (a *AskPass) Secret() string {
	if a == nil {
		return ""
	}
	return a.secret
}

// Close removes the helper. The directory is the only durable thing here: the
// passphrase itself never touches the disk.
func (a *AskPass) Close() {
	if a == nil || a.dir == "" {
		return
	}
	os.RemoveAll(a.dir)
	a.dir = ""
}
