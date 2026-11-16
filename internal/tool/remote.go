package tool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/remotesnap"
	"copher/internal/shell"
)

// Remote work is decided by a list rather than by whatever the model names, and the
// reason is the confirmation dialog: a person approving "prod-web · prod" is making
// a decision about a machine, while a person approving an address that arrived from
// a prompt is guessing what the string means. An alias nobody declared is therefore
// refused, and the refusal says what was available.
//
// config.Remote.AllowUnlisted relaxes this for someone whose aliases all live in
// ~/.ssh/config, which is the honest way to widen it: the trust still comes from a
// file a person wrote.

// remoteTarget is one host the configuration knows about.
type remoteTarget struct {
	alias string
	host  config.RemoteHost
}

// resolveRemote looks one alias up.
func resolveRemote(env *Env, alias string) (remoteTarget, error) {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return remoteTarget{}, errors.New("host is required")
	}
	if !policy.ValidHost(alias) {
		return remoteTarget{}, fmt.Errorf("host %q cannot be used: a host name holds no spaces or colons", alias)
	}
	if env == nil || env.Config == nil {
		return remoteTarget{}, errors.New("no remote hosts are configured")
	}
	cfg := env.Config.RemoteView()
	h, ok := cfg.Resolve(alias)
	if !ok {
		if list := cfg.Aliases(); len(list) > 0 {
			return remoteTarget{}, fmt.Errorf("host %q is not declared in remote.hosts; declared: %s", alias, strings.Join(list, ", "))
		}
		return remoteTarget{}, fmt.Errorf("host %q is not declared, and no remote hosts are configured", alias)
	}
	return remoteTarget{alias: alias, host: h}, nil
}

// options turns a resolved host into the ssh invocation.
func (t remoteTarget) options(cfg config.Remote, tty bool, ask *shell.AskPass) shell.RemoteOptions {
	// The per-machine socket location wins over the global one, which is the same
	// override sessionMode already has: one machine behind a jump host is a fact about
	// that machine, not a reason to move every socket.
	control := strings.TrimSpace(cfg.ControlPath)
	if h := strings.TrimSpace(t.host.ControlPath); h != "" {
		control = h
	}
	return shell.RemoteOptions{
		SSH:            cfg.SSHBin,
		Alias:          t.alias,
		Address:        t.host.Address,
		User:           t.host.User,
		Port:           t.host.Port,
		ConnectTimeout: cfg.ConnectTimeout,
		ControlPersist: persistWindow(cfg.ControlPersistMinutes),
		ControlPath:    control,
		TTY:            tty,
		IdentityFile:   t.host.Key,
		AskPass:        ask,
	}
}

func persistWindow(minutes int) time.Duration {
	if minutes <= 0 {
		return time.Hour
	}
	return time.Duration(minutes) * time.Minute
}

// remotePlan is one machine, reached: the argv that gets there, the environment the
// argv needs, and the two arrangements the far side may have to hold — a session that
// outlives this connection and a log of its own.
type remotePlan struct {
	prog   shell.Program
	target remoteTarget
	// Extra is appended to the ssh child's environment. It carries a passphrase, so it
	// is never logged, never put in an argument, and never written to the transcript.
	Extra []string
	// HostLog is where the machine keeps its own copy of what it was asked to run,
	// empty when the configuration says this side is the only record.
	HostLog string
	// Session is the tmux session a remote terminal is opened inside, empty for a bare
	// connection. It is derived from the alias and the conversation, so a session that
	// was left behind can be named and killed by anybody who knows both.
	Session string
	// ask is the helper that answers for a passphrase, kept on the plan because the
	// secret it holds is the one string that must not come back out of the machine in a
	// line of output, an error, or a transcript row.
	ask *shell.AskPass
}

// askPasses keeps one helper per machine for the life of the process.
//
// The alternative is a fresh temporary directory per ssh call, which is a directory per
// command until somebody sweeps them; a reused one costs a single 0700 directory per
// host that this program was ever asked to reach, and it holds a script with no secret
// in it.
var askPasses sync.Map // alias -> *shell.AskPass

func askPassFor(t remoteTarget) (*shell.AskPass, error) {
	pass := strings.TrimSpace(t.host.Passphrase)
	if pass == "" {
		return nil, nil
	}
	if cached, ok := askPasses.Load(t.alias); ok {
		if a := cached.(*shell.AskPass); a.Secret() == pass {
			return a, nil
		}
		// The configuration changed under a running process: the old answer is the one
		// that should stop being available.
		(cached.(*shell.AskPass)).Close()
	}
	a, err := shell.NewAskPass(pass)
	if err != nil {
		return nil, err
	}
	askPasses.Store(t.alias, a)
	return a, nil
}

// hostLogFor is the path the far machine appends its own record to.
func hostLogFor(cfg config.Remote) string {
	if !cfg.HostAuditLog {
		return ""
	}
	return cfg.AuditLogPath
}

// logHeader names who asked, in the only fields that survive being quoted on a machine
// this program does not control. The command itself is added by the script, encoded;
// the header is for the reader who wants to know whose agent was on the box.
func logHeader(env *Env, token string) string {
	who := ""
	if u, err := user.Current(); err == nil {
		who = u.Username
	}
	host, _ := os.Hostname()
	fields := []string{
		"ts=" + time.Now().UTC().Format(time.RFC3339Nano),
		"call=" + token,
	}
	if env != nil {
		if env.SessionID != "" {
			fields = append(fields, "session="+env.SessionID)
		}
		if env.Agent != "" {
			fields = append(fields, "agent="+env.Agent)
		}
	}
	if who != "" || host != "" {
		fields = append(fields, "client="+sanitizeLogField(who)+"@"+sanitizeLogField(host))
	}
	return strings.Join(fields, " ")
}

// sanitizeLogField leaves a string that can be written on one line of a log on a
// machine whose shell this program has to trust to parse the script correctly.
func sanitizeLogField(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '_', r == '-', r == '.', r == '@':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// remoteTerminalPlan assembles a live connection to a machine, deciding first whether that
// machine should hold the shell open without us.
//
// The session is offered to an interactive shell and to nothing else. A terminal that was
// asked to run a particular program is that program's lifetime, and putting it in tmux
// would either be ignored — "-A" hands an existing session's pane command back, not the new
// one — or make the session die the moment the program does, which is the arrangement
// without tmux plus a dependency.
func remoteTerminalPlan(ctx context.Context, env *Env, alias, command string) (remotePlan, error) {
	t, err := resolveRemote(env, alias)
	if err != nil {
		return remotePlan{target: t}, err
	}
	session, err := remoteSession(ctx, env, t)
	if err != nil {
		return remotePlan{target: t}, err
	}
	if strings.TrimSpace(command) != "" {
		session = ""
	}
	return planRemote(env, alias, command, "", true, session)
}

// planRemote assembles everything one ssh invocation needs.
//
// session is the tmux session a terminal is opened inside; empty asks for a bare
// connection. It is passed in rather than looked up here because deciding whether the
// far side has tmux is a command on the far side, and that is a decision the caller
// gatekeeps.
func planRemote(env *Env, alias, command, token string, tty bool, session string) (remotePlan, error) {
	t, err := resolveRemote(env, alias)
	if err != nil {
		return remotePlan{target: t}, err
	}
	ask, err := askPassFor(t)
	if err != nil {
		return remotePlan{target: t}, err
	}
	cfg := env.Config.RemoteView()
	logPath := hostLogFor(cfg)
	remote := strings.TrimSpace(command)
	if session != "" {
		// A terminal inside tmux is still an interactive shell: the screen is watched,
		// not parsed, so no markers and no collected output. What changes is that the
		// shell keeps running when this connection does not.
		launcher, err := shell.TmuxLauncher(session, logPath)
		if err != nil {
			return remotePlan{target: t}, err
		}
		remote = launcher
	} else if remote != "" && !tty && shell.ValidToken(token) {
		script, err := shell.RemoteScriptWith(shell.ScriptOptions{
			Command: remote,
			Token:   token,
			Log:     logPath,
			Header:  logHeader(env, token),
		})
		if err != nil {
			return remotePlan{target: t}, err
		}
		remote = script
	}
	exe, args, err := t.options(cfg, tty, ask).Argv(remote)
	if err != nil {
		return remotePlan{target: t, HostLog: logPath, ask: ask}, err
	}
	extra := shell.RemoteOptions{AskPass: ask}.ExtraEnv()
	prog := shell.Program{Exe: exe, Args: args, Env: extra}
	return remotePlan{
		prog:    prog,
		target:  t,
		Extra:   extra,
		HostLog: logPath,
		Session: session,
		ask:     ask,
	}, nil
}

// remoteSession decides how a terminal on one machine is held open, and returns the
// tmux session name when it should be held at all.
//
// The mode is a configuration choice rather than a guess, because the three answers mean
// different things to a person approving a command: "tmux" promises the work outlives the
// connection, "raw" promises it does not, and "auto" says the machine will be asked. Only
// the first is allowed to fail — a machine that was told it must keep the session and has
// no tmux is a configuration that does not match the server, which is not something to
// discover later by watching a shell die on a reconnect.
func remoteSession(ctx context.Context, env *Env, t remoteTarget) (string, error) {
	mode := env.Config.RemoteView().SessionMode
	if h, ok := env.Config.RemoteView().Resolve(t.alias); ok && h.SessionMode != "" {
		mode = h.SessionMode
	}
	if mode == "raw" {
		return "", nil
	}
	session := shell.TmuxSessionName(t.alias, env.SessionID)
	if tmuxThere(ctx, env, t) {
		return session, nil
	}
	if mode == "tmux" {
		return "", fmt.Errorf("remote.sessionMode is tmux but %s has no tmux; install it or set this host's sessionMode to raw", t.alias)
	}
	// Asked, refused, and the honest fallback: a bare connection, whose shell ends with it.
	return "", nil
}

// tmuxThere asks the machine, rather than assuming. The question writes nothing, so it is
// not weighed as a change; a machine that does not answer at all is treated as one without
// tmux, because a terminal is opened on the answer we have rather than on a guess.
func tmuxThere(ctx context.Context, env *Env, t remoteTarget) bool {
	probe := env.Config.RemoteView().ConnectTimeout
	if probe <= 0 {
		probe = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, probe*2)
	defer cancel()
	code, err := hostRunner{env: env, target: t}.Run(ctx, shell.TmuxProbeCommand, nil, io.Discard)
	return err == nil && code == 0
}

// label is how a host is described to a person: the alias, and the two things that
// change what "yes" means — which machine it is and what it holds. The wording lives
// on the configuration type, because the confirmation dialog a person answers has to
// describe the machine the same way the result line underneath it does.
func (t remoteTarget) label() string { return t.host.Describe(t.alias) }

// hostRunner runs one raw command on a machine this process has already resolved and
// been allowed to reach.
//
// "Raw" is the point: a snapshot's bytes are a tar stream, and a script wrapped in
// sentinel markers would have the markers interleaved with them. Nothing here is read as
// text, so nothing here is marked, and the trail for the work is the row of the call that
// asked for the copy.
type hostRunner struct {
	env    *Env
	target remoteTarget
}

func (r hostRunner) Run(ctx context.Context, command string, stdin io.Reader, stdout io.Writer) (int, error) {
	plan, err := planRemote(r.env, r.target.alias, command, "", false, "")
	if err != nil {
		return -1, err
	}
	// The deadline is the caller's, and cancelling it is what stops a copy that has
	// already passed its size bound: the transfer is aborted from this side rather than
	// allowed to finish and be thrown away.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, plan.prog.Exe, plan.prog.Args...)
	cmd.Dir = r.env.Workdir
	cmd.Env = append(shell.WithUTF8Locale(os.Environ()), plan.Extra...)
	cmd.Stdin = stdin
	var stderr strings.Builder
	cmd.Stderr = &stderr
	shell.SetProcGroup(cmd)
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	// The pipe is there so a failure on the writing side reaches the process: os/exec
	// swallows an error from a stdout writer, and a size bound that is swallowed is a
	// size bound that reports a full disk instead of a stopped transfer.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	copyErr := make(chan error, 1)
	go func() {
		_, err := io.Copy(stdout, pr)
		copyErr <- err
	}()
	if err := cmd.Start(); err != nil {
		pw.Close()
		return -1, err
	}
	waitErr := cmd.Wait()
	pw.Close()
	cerr := <-copyErr
	pr.Close()
	code := 0
	switch {
	case cerr != nil:
		cancel()
		return code, cerr
	case waitErr == nil:
		return 0, nil
	case runCtx.Err() == context.DeadlineExceeded:
		return 255, fmt.Errorf("the connection to %s was stopped after its deadline while running the copy step", r.target.alias)
	}
	if ee, ok := waitErr.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	return 255, waitErr
}

// runPlain runs one command that has already been weighed on a machine this process is
// allowed to reach, and hands back the status the far shell gave.
//
// It is the door the arrangements around a terminal use — ending a session, listing what
// was left behind — because those are commands rather than tool calls, and a second copy
// of the ssh assembly for them is where the two would drift apart.
func runPlain(ctx context.Context, env *Env, host, command string) (int, error) {
	t, err := resolveRemote(env, host)
	if err != nil {
		return -1, err
	}
	return hostRunner{env: env, target: t}.Run(ctx, command, nil, io.Discard)
}

// snapshotBefore copies what a mutating command is about to change.
//
// What comes back is either a handle, a note saying no copy was possible and why, or an
// error that means the command must not run. The third case is the one this function
// exists for: a person who approved a write believing it could be undone has to be told
// when nothing was saved, rather than left with a confirmation dialog that turned out to
// be a formality.
func snapshotBefore(ctx context.Context, env *Env, plan remotePlan, command string) (string, string, error) {
	// A command that changes nothing has nothing to undo, so it is not asked about and
	// nothing is said about it. Everything below is about a write.
	if risk, _ := policy.Classify(command); risk == policy.RiskReadOnly {
		return "", "", nil
	}
	cfg := env.Config.RemoteView()
	if cfg.Snapshot == "off" {
		return "", "snapshots are switched off in the configuration", nil
	}
	if env.Snapshots == nil {
		// Nothing in this runtime keeps a copy. It is said in the row rather than thrown,
		// because the absence belongs to whoever assembled the tools — a library embedding
		// with no state directory — while the failure this path exists for is the far side
		// refusing a copy, which is a fact about the command.
		return "", "this runtime keeps no snapshots, so nothing was copied", nil
	}
	paths, note := remotesnap.Paths(command)
	if len(paths) == 0 {
		// Nothing was identifiable to copy. This is a command whose effect cannot be
		// bounded, and the honest answer is that the write is not recoverable — said in
		// the row, not guessed at from the configuration later.
		return "", note, nil
	}
	snap, err := remotesnap.Take(ctx, hostRunner{env: env, target: plan.target}, env.Snapshots,
		plan.target.alias, paths, cfg.SnapshotMaxBytes)
	if err != nil {
		return "", "", err
	}
	// A copy that was taken and a reason are not mutually exclusive: a command naming five
	// files where one of them was refused, or one that is not there yet, has an undo for
	// what was, and the row has to say which of the two it is or the next person reads a
	// handle as a promise.
	if snap.Hash == "" {
		// None of the locations the command named are on the machine yet, which is what a
		// write that creates a file looks like from this side. Nothing was copied and
		// nothing was lost by it: taking the change back means removing what it made, and
		// the paths are named so whoever undoes it knows which ones.
		return "", strings.TrimSpace(note + "; nothing was copied because none of " +
			strings.Join(snap.Absent, ", ") + " exist yet, and undoing this write means removing what it creates"), nil
	}
	if len(snap.Absent) > 0 {
		note = strings.TrimSpace(note + "; " + strings.Join(snap.Absent, ", ") + " was not there to copy")
	}
	return snap.Hash, note, nil
}

// gateRemote puts a change on a machine in front of the permission layer from inside a
// tool, for the calls whose argument names a session rather than a command.
//
// The static Authorize a tool call is weighed by cannot look up which machine a terminal
// id belongs to, so a keystroke or a kill aimed at a server would otherwise reach it
// under a local rule. Asking here is the same decision made one step later: the same
// action, the same host-scoped resource, the same row in the trail. A runtime with no
// permission layer — a library call, a test — is left to the caller's own judgement,
// because inventing an answer here would be worse than not asking.
func gateRemote(ctx context.Context, env *Env, host, command string) error {
	if env.Ask == nil {
		return nil
	}
	action, resources, _ := policy.AuthorizeRemote(host, command)
	d, err := env.Ask(ctx, core.PermissionCheck{
		Action:    action,
		Resources: resources,
		Title:     host + ": " + clipLines(command, 120),
		CallID:    env.CallID,
	})
	if err != nil {
		return err
	}
	if d == core.DecisionReject {
		return fmt.Errorf("%s on %s was refused", clipLines(command, 80), host)
	}
	return nil
}

// scrubSecret takes the passphrase back out of anything that comes off a connection made
// with it.
//
// ssh is not asked to repeat what it was given, and does not, so this is the second line
// rather than the first: an unhappy ssh echoes the question it was answering, a wrapper
// that dumps its child's environment would name the variable, and the one cost of getting
// this wrong is a secret that outlives the command in a transcript, a spill file, or a
// database row nobody thought to clean. The value is replaced rather than the line dropped,
// so a reader can see that something was taken out and still read the rest.
func scrubSecret(plan remotePlan, s string) string {
	secret := plan.ask.Secret()
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[redacted passphrase]")
}

// scrubPassphrase is scrubSecret for a caller that never held the plan — a listing, a
// restore — and so has only the configuration's own words for what the machine was
// reached with. The declared phrase is the one that must not come back out, whether or
// not this particular call got as far as building a helper for it.
func scrubPassphrase(t remoteTarget, s string) string {
	secret := strings.TrimSpace(t.host.Passphrase)
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[redacted passphrase]")
}

// credentialNote is one line about how this machine was reached, said when the connection
// itself refused and nothing else explains why.
//
// The failure a person meets here is exit 255 with a sentence from ssh, and the sentence is
// about a key: "Permission denied (publickey)" tells somebody who has never looked at this
// program's configuration nothing about which of the three arrangements was missing. An
// identity file that is not on this disk, an agent that is not running, and an agent that is
// running with nothing in it are three different things to fix, and only the first is
// visible from a configuration file.
//
// It is collected on a refusal rather than on every command because it runs a program
// outside this process, and a turn that issued ten commands would ask ten times.
func credentialNote(ctx context.Context, env *Env, t remoteTarget) string {
	return credentialFor(t, shell.ProbeAgent(ctx, env.Config.RemoteView().SSHBin, credentialProbeTimeout))
}

// credentialFor is the same story with the agent's answer already in hand. A listing of
// every declared machine asks the agent once for the whole page rather than once per
// row, because the answer is a property of this machine and not of the ten servers.
func credentialFor(t remoteTarget, agent shell.Agent) string {
	note := t.alias + " declares no key and no passphrase, so ssh was left to choose one"
	if mode := t.host.CredentialMode(); mode != "agent-or-ssh-config" {
		note = "reached for as " + mode
		if key := strings.TrimSpace(t.host.Key); key != "" {
			if readableHomePath(key) == "" {
				note += ", but the identity file " + key + " is not readable here"
			} else {
				note += " with the key " + key
			}
		}
	}
	switch {
	case agent.Socket == "":
		note += ", and no ssh agent is running for this process"
	case agent.Keys == 0:
		note += ", and the ssh agent here holds no identities"
	case agent.Keys > 0:
		noun := "identities"
		if agent.Keys == 1 {
			noun = "identity"
		}
		note += ", and the ssh agent here holds " + strconv.Itoa(agent.Keys) + " " + noun
	default:
		note += ", and the agent at " + agent.Socket + " did not answer"
		if agent.Note != "" {
			note += ": " + clipLines(agent.Note, 120)
		}
	}
	return note
}

// authRefusal reports whether what came back from ssh was about who was holding a key.
//
// The credential note below probes the agent and explains the three ways an identity can
// be missing, which costs a child process and two sentences; it is only ever true of an
// exchange the server ended on authentication. Exit 255 is ssh's own catch-all for "there
// was no session", and the reasons under it include a control socket whose name does not
// fit the kernel's budget and a host that answers nothing at all. Saying "your agent holds
// no identities" to those is not a detail lost: it is a false cause, and an agent that
// believes it spends the next six calls on ssh keys for a machine it never reached.
func authRefusal(body string) bool {
	s := strings.ToLower(body)
	for _, w := range []string{
		"permission denied", "publickey", "password", "passphrase",
		"authentication failed", "too many authentication", "no supported authentication",
		"invalid user", "access denied", "authentication that can continue",
	} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// credentialProbeTimeout bounds the question about the agent. An ssh-add pointed at a
// socket with nothing behind it waits, and a refusal that took a minute to explain itself is
// a worse answer than one that says the agent did not reply.
const credentialProbeTimeout = 3 * time.Second

// readableHomePath answers "is this path something ssh could read from here", for the
// paths a person writes into their configuration — which include ~/... and are expanded by
// ssh, not by this program. It returns "" when the path is not there, and the caller says
// so with the path as it was configured because that is the string the reader has to fix.
func readableHomePath(p string) string {
	full := p
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			full = filepath.Join(home, p[2:])
		}
	}
	f, err := os.Open(full)
	if err != nil {
		return ""
	}
	_ = f.Close()
	return full
}

// remoteHint is the one line a remote result is prefixed with, so that a transcript
// read back days later says which machine it came from.
func remoteHint(t remoteTarget, code int) string {
	if code < 0 {
		return "[remote " + t.label() + " · no exit status came back]"
	}
	return "[remote " + t.label() + " · exit " + strconv.Itoa(code) + "]"
}

// shellOnHost runs one command on a declared machine and brings back what it printed
// plus the status the far shell reported.
//
// Nothing here is confined on this side, and that is the honest arrangement: the
// boundary a remote command needs is the one on the machine it runs on, which is
// exactly why the permission layer asks about it instead of sandboxing the client
// that carries it.
// reroutedRemote catches a bare `ssh <machine> <command>` typed as a local shell
// line and points it at the pipeline the person configured. The line already gets
// authorised as remote work — routeTransports reads it and the approval names the
// machine — but authorisation was never the gap: what the local ssh then does with
// it is connect as whoever runs Copher, with no stored password to answer the
// prompt, and Permission denied comes back while the declared host's credentials
// sit unused in the configuration. That failure is what teaches models that remote
// servers "have no password configured". Rerouting the same host and the same far
// command through the `host=` pipeline is what makes the side door work exactly as
// well as the front one, and the note that rides along teaches the model the front
// door's name for next time.
//
// Only a single-segment line whose transport is `ssh` with a far command is
// rerouted. A compound line mixes local and remote work that cannot be moved
// together, an interactive ssh has no far command to carry, and file movers are a
// different shape of work than a shell call. Those keep the local path they have
// always had.
func reroutedRemote(env *Env, a shellInput) (shellInput, string, bool) {
	if env == nil || env.Config == nil || a.Background ||
		strings.TrimSpace(a.ShellID) != "" || strings.TrimSpace(a.Workdir) != "" {
		return shellInput{}, "", false
	}
	segs := policy.ShellSegments(a.Command)
	if len(segs) != 1 {
		return shellInput{}, "", false
	}
	head, host, remote, _, login, ok := policy.TransportLine(segs[0])
	if !ok || head != "ssh" || remote == "" {
		return shellInput{}, "", false
	}
	cfg := env.Config.RemoteView()
	alias, found := cfg.ByAddress(host)
	if !found {
		return shellInput{}, "", false
	}
	// An AllowUnlisted ghost resolves to an empty entry with nothing saved on it;
	// rerouting that would be a promise the configuration never made.
	h, declared := cfg.Hosts[alias]
	if !declared {
		return shellInput{}, "", false
	}
	// The configuration hands out the credentials; the line does not. A login the
	// line asks for that is not the one saved for that machine is not a detail to
	// lose: taking over `deploy@prod` and running it as the saved `root` is work
	// under an identity nobody approved, and it is the one thing this reroute may
	// not do. Such a line keeps the local path, where it authenticates as it said
	// and fails or succeeds honestly.
	if login != "" && !strings.EqualFold(login, h.User) {
		return shellInput{}, "", false
	}
	out := a
	out.Host = alias
	out.Command = remote
	label := h.Address
	if label == "" {
		label = alias // the entry is an ssh-config alias; ssh itself resolves it
	}
	if h.User != "" {
		label = h.User + "@" + label
	}
	if h.Port > 0 {
		label += fmt.Sprintf(":%d", h.Port)
	}
	note := fmt.Sprintf("[copher] this was a bare `ssh %s ...` run on this machine, which authenticates as the local user and has no stored password for it — that is why such lines fail with Permission denied. It was run through the remote pipeline of the declared host %q (%s) instead, with the credentials saved in the configuration, and the output below came from that run. To reach this machine next time, pass host=%q to the shell tool rather than typing ssh.", host, alias, label, alias)
	return out, note, true
}

func shellOnHost(ctx context.Context, env *Env, a shellInput) (Result, error) {
	if a.Background {
		return Result{}, errors.New("a remote command cannot be detached: closing the ssh channel does not reliably stop the program on the far side, so a background job on a server would be a process nobody owns. Use the terminal tool with a host to keep a remote session open and watched")
	}
	if strings.TrimSpace(a.Workdir) != "" {
		return Result{}, errors.New("workdir is a path on this machine; run cd inside the remote command instead")
	}
	if strings.TrimSpace(a.ShellID) != "" {
		return Result{}, errors.New("shellId names a persistent shell on this machine; a remote session is opened with the terminal tool")
	}
	// A marker is only worth asking for when the output is going to be read as text.
	token := env.CallID
	if !shell.ValidToken(token) {
		// Without a usable marker the status can only come from ssh itself, which
		// cannot be told apart from a connection failure. The command still runs: a
		// call with no identifier is a runtime that never meant to gate it, and
		// refusing the work would be the louder failure.
		token = ""
	}
	plan, err := planRemote(env, a.Host, a.Command, token, false, "")
	if err != nil {
		return Result{}, err
	}
	prog, target := plan.prog, plan.target
	timeout := time.Duration(a.Timeout) * time.Millisecond
	if timeout <= 0 {
		timeout = env.Config.Limits.ShellTimeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	limit := env.Config.Limits.ToolOutputBytes
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	snapID, snapNote, err := snapshotBefore(runCtx, env, plan, a.Command)
	if err != nil {
		// The command does not run. A write that was approved on the promise that it
		// could be undone is not let through when nothing was saved to undo it with, and
		// the row says which of the two happened, because a trail that only records the
		// commands that went well is a marketing document.
		data := map[string]any{AuditArtifact: core.AuditOutcome{
			HostLog: plan.HostLog, SnapshotNote: "blocked, nothing was run: " + err.Error(),
		}}
		return Result{Output: clamp(env, remoteHint(plan.target, -1)+"\n"+err.Error(), limit), Data: data}, err
	}
	cmd := exec.CommandContext(runCtx, prog.Exe, prog.Args...)
	cmd.Dir = env.Workdir
	cmd.Env = append(shell.WithUTF8Locale(os.Environ()), plan.Extra...)
	sink := newOutSink(limit)
	cmd.Stdout = sink
	cmd.Stderr = sink
	shell.SetProcGroup(cmd)
	// Stopping the group is what the deadline and a steer mean here. Dropping the
	// ssh client is not the same thing as stopping the far program, and the answer
	// says so rather than letting an interrupted command look tidy.
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	err = cmd.Start()
	if err == nil {
		if env.SteerWake != nil {
			stop := make(chan struct{})
			defer close(stop)
			go func() {
				for {
					wake := env.SteerWake()
					select {
					case <-stop:
						return
					case <-wake:
						shell.KillGroup(cmd)
					}
				}
			}()
		}
		err = cmd.Wait()
	}
	out := sink.result(env)
	body, code, completed := out, -1, false
	if token != "" {
		res := shell.ParseRemoteResult(out, token)
		body, code, completed = res.Body, res.Code, res.Completed
	}
	if !completed {
		// ssh's own status is all there is, and 255 is what a refused session, a host
		// that went down mid-command and a broken connection share.
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err == nil {
			code = 0
		}
	}
	// Where the passphrase is going to have to be: the machine is unhappy in proportion to
	// the secret it was given, and this is the text most likely to have repeated something
	// that must not be stored. Everything derived below — the errors, the trail — reads the
	// scrubbed text.
	body = scrubSecret(plan, body)
	hint := remoteHint(target, code)
	// The trail gets the status the machine gave. The marker is the far shell's own
	// words; failing that, ssh's exit status still is the far command's status, because
	// that is how ssh reports a command that ran — except 255, which is what ssh keeps
	// for a session it could not finish, and a connection that died is not a command
	// that answered. Nothing is written as a zero in either of those cases: a row that
	// cannot say is a row that says it cannot say.
	reported := completed || (code >= 0 && code != 255)
	// Why there is no undo copy — or no complete one — is said to the model as well as
	// written to the row. A person approving a write on a server is approving it on the
	// understanding that it can be taken back, and the answer that comes afterwards is
	// where that turns out not to be the whole of it.
	noteLine := ""
	if snapNote != "" {
		if snapID != "" {
			noteLine = "\nthe snapshot does not cover everything: " + snapNote
		} else {
			noteLine = "\nno snapshot was taken: " + snapNote
		}
	}
	text := clamp(env, hint+"\n"+body+noteLine, limit)
	data := map[string]any{AuditArtifact: core.AuditOutcome{
		ExitCode: exitCode(code, reported),
		HostLog:  plan.HostLog,
		// A snapshot that was not attempted says so with an empty handle, and a copy
		// that could not be attempted says why in the note. Both belong on the row:
		// whoever reads it later is asking whether this write can be undone.
		SnapshotID:   snapID,
		SnapshotNote: snapNote,
	}}
	if runCtx.Err() == context.DeadlineExceeded {
		return Result{Output: text, Data: data},
			fmt.Errorf("remote command on %s timed out after %s and its ssh client was stopped; the program on the far side may still be running", target.alias, timeout)
	}
	if !completed && code != 0 {
		// 255 is ssh's own "there was no session", and the commonest reason for it is a key
		// this machine could not offer or that machine would not take. ssh says so in its
		// own vocabulary, which is no use to a reader who has never opened this program's
		// configuration, so the state of the credentials here is added to the sentence.
		advice := ""
		if code == 255 && authRefusal(body) {
			// ssh's own words were about authentication, so the question is what this
			// machine had to offer. Any other 255 already came with a reason — a socket
			// that could not be bound, a host that answered nothing — and appending a
			// story about keys to that teaches the model a cause it did not meet.
			advice = "\n" + credentialNote(ctx, env, target)
		}
		// The connection ended before the far shell could report. A command that
		// restarts the machine does this on purpose, and a bare "exit 255" would read
		// as a failure of the connection rather than of the machine going away.
		return Result{Output: text, Data: data},
			fmt.Errorf("the connection to %s ended before the command reported back (ssh exit %d). The machine may have gone down or restarted; its state is unknown, so look before retrying%s", target.alias, code, advice)
	}
	if code != 0 {
		return Result{Output: text, Data: data},
			fmt.Errorf("command failed on %s (exit %d): %s", target.alias, code, clipLines(body, 800))
	}
	if strings.TrimSpace(body) == "" {
		body = "(no output)"
		text = clamp(env, hint+"\n"+body+noteLine, limit)
	}
	return Result{Output: text, Data: data}, nil
}
