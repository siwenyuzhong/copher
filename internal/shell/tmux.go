package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// An interactive remote session is one program on one pseudo-terminal, and the
// program can be tmux rather than a shell. That single substitution buys the three
// things a bare ssh connection cannot offer:
//
//   - the work outlives the connection. A laptop that sleeps, a copher that restarts
//     and a build that takes forty minutes all stop being the same event.
//   - the machine keeps its own record of what the screen showed, because a pane can
//     be piped to a file on the far side.
//   - a person can take the keyboard over where the work actually is, by attaching on
//     the server, without any input-forwarding protocol being designed here.
//
// The cost is that tmux has to exist on the machine. It is asked, not assumed, and the
// answer names the session rather than guessing at one: a session that was left behind
// is then something a person can find and kill.

// TmuxProbeCommand is the question asked of a machine before its session is opened.
// It prints a version or fails; it writes nothing, so it is recorded as a read rather
// than weighed as a change.
const TmuxProbeCommand = "tmux -V"

// tmuxSafeName is what a session may be called. tmux itself refuses "." and ": "; a
// copher alias and session id can also carry characters that would make the name
// unreadable in `tmux ls`, so anything outside this set becomes a dash.
func tmuxSafeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// TmuxSessionName is the far-side session for one conversation on one machine. It is
// derived rather than remembered, so a client that lost its own state can still name
// the session it opened — which is the difference between a leftover session a person
// can clean up and one that nobody can account for.
func TmuxSessionName(alias, scope string) string {
	name := "copher-" + tmuxSafeName(alias) + "-" + tmuxSafeName(scope)
	if len(name) <= 48 {
		return name
	}
	// Truncation alone would collide the moment two aliases share a prefix, and a
	// session that is the wrong one is worse than a session that has no name.
	sum := sha256.Sum256([]byte(alias + "\x00" + scope))
	return name[:32] + "-" + hex.EncodeToString(sum[:6])
}

// TmuxLauncher is the command line the far machine runs to put a session inside tmux.
//
// "-A" is what makes reopening a connection a resume rather than a second shell on the
// same work. The chained pipe-pane keeps the session's own transcript on the machine
// that produced it; "-o" means a session that is already piped is left piped once, so
// reopening the same conversation ten times does not write the same screen to the log
// ten times over.
//
// An empty log asks for the session without the record, which is what remote.hostAuditLog
// switched off looks like: the work still survives the connection, and this side keeps
// the only copy of what happened.
func TmuxLauncher(session, log string) (string, error) {
	if session == "" {
		return "", errors.New("remote: no tmux session to open")
	}
	if session != tmuxSafeName(session) {
		return "", fmt.Errorf("remote: session %q cannot be used as a tmux name", session)
	}
	if log == "" {
		return "exec tmux new-session -A -s " + session, nil
	}
	if !ValidRemotePath(log) {
		return "", fmt.Errorf("remote: log path %q cannot be written on the far side", log)
	}
	// The pane's command is handed to tmux inside single quotes and run later by a
	// shell on that machine, so $HOME is deliberately left unexpanded here: the pane
	// writes into the home of whoever owns the session, which is the account the
	// commands were run as.
	return "exec tmux new-session -A -s '" + session +
		"' \\; pipe-pane -o 'cat >> " + logExpression(log) + "'", nil
}

// TmuxKillCommand ends a far-side session. It is a change on another machine and is
// gated and recorded as one, which is why it is offered as text a person can run
// themselves as much as a command this program issues.
func TmuxKillCommand(session string) (string, error) {
	if session == "" || session != tmuxSafeName(session) {
		return "", fmt.Errorf("remote: session %q cannot be used as a tmux name", session)
	}
	return "tmux kill-session -t '" + session + "'", nil
}

// TmuxSessionListCommand is the inventory of what this program left behind. The prefix
// is ours, so a listing cannot be aimed at somebody else's sessions.
func TmuxSessionListCommand() string { return "tmux ls -F '#{session_name}'" }
