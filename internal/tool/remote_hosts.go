package tool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"copher/internal/blob"
	"copher/internal/config"
	"copher/internal/policy"
	"copher/internal/remotesnap"
	"copher/internal/shell"
)

// The three doors here are for the reader who is not a model: the machines this process
// may reach, whether one of them answers, and the putting-back of a copy a write left
// behind.
//
// They live in this package rather than being assembled at the HTTP layer because what
// they need is the ssh arrangement — which binary, which key, which reused connection,
// where a passphrase goes — and a second copy of that is a second place for a credential
// to be written into an argument or a log line. A door that reaches a server without
// coming through here would also be a door with no trail behind it.

// RemoteHostInfo is one declared machine as this side knows it. Nothing in it comes from
// the far side: a listing that contacted every server would be a page that hangs on the
// machine that is down, and the answer to "is it reachable" is the check's to give.
type RemoteHostInfo struct {
	Alias string `json:"alias"`
	// Label is the machine named the way a decision about it has to be read: alias,
	// environment, address, description.
	Label       string `json:"label"`
	Address     string `json:"address,omitempty"`
	User        string `json:"user,omitempty"`
	Port        int    `json:"port,omitempty"`
	Environment string `json:"env,omitempty"`
	Description string `json:"description,omitempty"`
	// Credential names how the machine would be authenticated without naming the
	// secret: "identity", "identity+passphrase", "agent-or-ssh-config". A screen can
	// show which arrangement is in place; it must never be able to show the phrase.
	Credential string `json:"credential"`
	// Key is the declared identity file's path. A path is where ssh looks, not what
	// it pays: the passphrase stays unmentionable, while an editor that could not
	// read the key back would erase it on the first unrelated save.
	Key string `json:"key,omitempty"`
	// CredentialNote is the same arrangement plus what this machine can actually offer:
	// whether the declared key is on this disk and what the ssh agent holds. It is the
	// sentence that explains a refusal before anybody has met one.
	CredentialNote string `json:"credentialNote,omitempty"`
	// SessionMode is how a terminal on this machine would be held open: tmux, raw, or
	// auto. It is the host's override when it has one, so a listing says what would
	// happen rather than what the global default is.
	SessionMode string `json:"sessionMode"`
	// HasSnapshots says this machine has at least one kept copy of what a write changed,
	// and SnapshotCount how many. They are read off the trail rows rather than off the
	// store: a copy that has no row behind it is an unexplained file, and a runtime that
	// assembles a listing with no store leaves both at zero, which reads as "nothing to go
	// back to" and is the truth for it.
	HasSnapshots  bool `json:"hasSnapshots"`
	SnapshotCount int  `json:"snapshotCount,omitempty"`
	// LiveTerminals counts the shells this process is holding open on that machine, so a
	// page can say what is being driven as well as what could be.
	LiveTerminals int `json:"liveTerminals"`
}

// RemoteAgent is this machine's ssh agent, as a listing reports it once for the whole
// page instead of once per server.
type RemoteAgent struct {
	// Socket is SSH_AUTH_SOCK. Empty means every key has to be named here rather than
	// inherited from an agent the person unlocked this morning.
	Socket string `json:"socket,omitempty"`
	// Keys is the identity count, or -1 when an agent was named and did not answer —
	// which is a dead socket, not an empty purse, and the two need different advice.
	Keys int    `json:"keys"`
	Note string `json:"note,omitempty"`
}

func (a RemoteAgent) agent() shell.Agent {
	return shell.Agent{Socket: a.Socket, Keys: a.Keys, Note: a.Note}
}

// DescribeHosts lists the machines the configuration declares, with what this process
// would try if it were asked to reach one. The agent's answer is passed in rather than
// collected here because it belongs to this machine, not to each of the servers listed.
func DescribeHosts(cfg *config.Config, agent RemoteAgent) []RemoteHostInfo {
	if cfg == nil {
		return nil
	}
	aliases := cfg.RemoteView().Aliases()
	out := make([]RemoteHostInfo, 0, len(aliases))
	for _, alias := range aliases {
		host, ok := cfg.RemoteView().Resolve(alias)
		if !ok {
			continue
		}
		t := remoteTarget{alias: alias, host: host}
		mode := cfg.RemoteView().SessionMode
		if host.SessionMode != "" {
			mode = host.SessionMode
		}
		if mode == "" {
			mode = "auto"
		}
		out = append(out, RemoteHostInfo{
			Alias:          alias,
			Label:          host.Describe(alias),
			Address:        host.Address,
			User:           host.User,
			Port:           host.Port,
			Environment:    host.Env,
			Description:    host.Description,
			Credential:     host.CredentialMode(),
			Key:            host.Key,
			CredentialNote: credentialFor(t, agent.agent()),
			SessionMode:    mode,
		})
	}
	return out
}

// RemoteAgentStatus asks this machine's ssh agent what it holds. It runs ssh-add, so it
// belongs where a person is asking rather than on the path of every command.
func RemoteAgentStatus(ctx context.Context, cfg *config.Config) RemoteAgent {
	if cfg == nil {
		return RemoteAgent{Keys: -1, Note: "no configuration to ask with"}
	}
	a := shell.ProbeAgent(ctx, cfg.RemoteView().SSHBin, credentialProbeTimeout)
	return RemoteAgent{Socket: a.Socket, Keys: a.Keys, Note: a.Note}
}

// HostProbe is the answer to "can this machine be reached", with the one arrangement on
// the far side that changes what happens next.
type HostProbe struct {
	// Reached says ssh completed the handshake and the far shell ran the question. It is
	// separate from the status code because a server that answers with a nonzero status
	// is a server that answered.
	Reached  bool   `json:"reached"`
	ExitCode int    `json:"exitCode"`
	Tmux     bool   `json:"tmux"`
	Output   string `json:"output,omitempty"`
	// Note is the credential story, filled when the door did not open: which key was
	// tried and what this machine had to try with.
	Note string `json:"note,omitempty"`
	// Error is ssh's own sentence when there was one, with any passphrase taken out of it.
	Error string `json:"error,omitempty"`
}

// hostProbeCommand is what a reach test asks. Both halves look and write nothing, which
// is what the check below insists on: a future edit that turned the question into a
// change would be refused here rather than reaching a server under a person's button.
// `command -v` would be the tidier way to ask, and the classifier reads it as an
// interpreter running whatever it is given, so the ordinary `which` is used instead.
const hostProbeCommand = "uname -s; which tmux"

// ProbeHost reaches one declared machine and reports what it said.
//
// It is a person's button, not a model's tool call: the command it runs is read-only and
// the policy floor allows a read, so nothing here needs an approval. What it does not do
// is run an unlisted host — an alias the configuration does not declare is refused here
// exactly as it is refused everywhere else.
func ProbeHost(ctx context.Context, cfg *config.Config, alias string) (HostProbe, error) {
	if cfg == nil {
		return HostProbe{}, errors.New("no remote hosts are configured")
	}
	env := &Env{Config: cfg}
	t, err := resolveRemote(env, alias)
	if err != nil {
		return HostProbe{}, err
	}
	if action, _, _ := policy.AuthorizeRemote(t.alias, hostProbeCommand); action != policy.ActionShellRemoteRead {
		return HostProbe{}, fmt.Errorf("the reach test refuses to run its own command because this program reads it as %s, not a look", action)
	}
	plan, err := planRemote(env, t.alias, hostProbeCommand, "", false, "")
	if err != nil {
		return HostProbe{}, err
	}
	// The helper is not closed here: it is the one this process keeps per machine for as
	// long as the configuration says that passphrase is the answer, and a probe that
	// removed it would leave the next command without the thing it was configured to use.

	timeout := 20 * time.Second
	if cfg.RemoteView().ConnectTimeout > 0 {
		timeout = cfg.RemoteView().ConnectTimeout + 15*time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(runCtx, plan.prog.Exe, plan.prog.Args...)
	cmd.Dir = env.Workdir
	cmd.Env = append(shell.WithUTF8Locale(os.Environ()), plan.Extra...)
	cmd.Stdout = &out
	cmd.Stderr = &out
	shell.SetProcGroup(cmd)
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	runErr := cmd.Run()
	text := scrubSecret(plan, out.String())
	probe := HostProbe{Output: clipLines(text, 2000), Tmux: strings.Contains(text, "tmux")}
	if runErr == nil {
		probe.Reached = true
		return probe, nil
	}
	if ee, ok := runErr.(*exec.ExitError); ok {
		// A status from the far shell means the connection was made; a negative or
		// signal status is the handshake or the transfer failing.
		probe.ExitCode = ee.ExitCode()
		probe.Reached = ee.ExitCode() > 0 && ee.ExitCode() < 128
		if !probe.Reached {
			probe.Error = scrubSecret(plan, runErr.Error())
			probe.Note = credentialFor(t, shell.ProbeAgent(ctx, cfg.RemoteView().SSHBin, credentialProbeTimeout))
		}
		return probe, nil
	}
	if runCtx.Err() != nil {
		probe.Error = fmt.Sprintf("the question to %s was stopped after %s", t.alias, timeout)
	} else {
		probe.Error = scrubSecret(plan, runErr.Error())
	}
	probe.Note = credentialFor(t, shell.ProbeAgent(ctx, cfg.RemoteView().SSHBin, credentialProbeTimeout))
	return probe, nil
}

// RestoreHost sends a kept copy back to the machine it came from.
//
// The decision is not made here. A restore overwrites whatever the original command and
// everything since has done, so it is weighed as its own action — `remote_restore` on the
// host — by whoever is asking, and the row that decision writes is the trail this call
// leaves behind. What this function guarantees is only that the bytes are the ones the
// handle names and that they go to the machine they were taken off.
func RestoreHost(ctx context.Context, cfg *config.Config, snaps *blob.Store, alias, hash string) error {
	if cfg == nil {
		return errors.New("no remote hosts are configured")
	}
	if snaps == nil {
		return errors.New("this runtime keeps no snapshots, so there is nothing to restore")
	}
	env := &Env{Config: cfg}
	t, err := resolveRemote(env, alias)
	if err != nil {
		return err
	}
	if err := remotesnap.Restore(ctx, hostRunner{env: env, target: t}, snaps, t.alias, hash); err != nil {
		return errors.New(scrubPassphrase(t, err.Error()))
	}
	return nil
}
