package shell

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"copher/internal/sandbox"
)

// Terminals holds the live pseudo-terminals of every conversation, alongside the
// plain command shells in Sessions.
type Terminals struct {
	mu    sync.Mutex
	seq   int
	byID  map[string]*Terminal
	order []string
	// driven records who holds each terminal's keyboard, which is a property of the
	// set rather than of a platform's pty object: the same three structs exist for
	// unix, windows and the no-pty build, and none of them should have to carry it.
	driven   map[string]claim
	claimSeq int
}

// NewTerminals returns an empty set.
func NewTerminals() *Terminals { return &Terminals{byID: map[string]*Terminal{}} }

// SpawnOptions configures one terminal.
type SpawnOptions struct {
	// Scope is the conversation that owns the terminal.
	Scope   string
	Command string
	Cwd     string
	Cols    int
	Rows    int
	// Launcher interprets Command as a command line, which is what lets a caller
	// write "sh -c '…'" or a pipeline with quotes in it. Without one the command is
	// split on spaces and run directly, which is all a test needs.
	Launcher *Launcher
	// Sandbox confines the program when the configuration asks for it. A profile
	// that was asked for but cannot be applied is an error, not a free pass.
	Sandbox *Sandbox
	// Container is the machine the program is started inside. It is named here
	// rather than carried by the launcher because a terminal is not a shell being
	// driven command by command: it is one program on one pseudo-terminal, and the
	// only boundary it needs is the one around that program. A container and a
	// profile together are not both applied — the container is the wider wall, and
	// the profile would be drawn around the client that reaches it.
	Container sandbox.Machine
	// Program is an argv a caller has already assembled. It is set for a connection
	// to another machine, where the command line is the far side's business and the
	// local interpreter has nothing to add. Command is not read when it is set.
	Program *Program
	// Host names the machine Program reaches, so that a terminal carrying a live
	// shell on a server says so in the object rather than only in the command line.
	Host string
	// RemoteSession names the tmux session the terminal is opened inside, which is the
	// only way a later caller — this process or a person on the server — can find the
	// work again once the connection that started it is gone. Empty means a bare
	// connection, whose shell dies with it.
	RemoteSession string
}

// Program is one assembled command line: a program and its arguments, with no
// interpretation left to do locally.
//
// Env belongs here rather than on the spawn options because the environment is part of
// what makes this particular argv runnable: a connection that reaches a machine through
// a key needs the helper that answers for its passphrase, and an argv without the
// environment it was built for is a command that will fail in a way nobody can read off
// the command line.
type Program struct {
	Exe  string
	Args []string
	// Env is appended to the inherited environment. It is empty for everything started
	// on this machine.
	Env []string
}

// Spawn starts a program on a pty and registers it under a stable ID.
func (m *Terminals) Spawn(ctx context.Context, opt SpawnOptions) (*Terminal, error) {
	command := strings.TrimSpace(opt.Command)
	if opt.Program == nil && command == "" {
		return nil, fmt.Errorf("a terminal needs a program to run")
	}
	if opt.Program != nil && strings.TrimSpace(opt.Program.Exe) == "" {
		return nil, fmt.Errorf("a terminal needs a program to run")
	}
	// The program first, then exactly one boundary around it. A launcher is what
	// lets the command be a command line with quotes in it; without one the line is
	// a bare argv, which is all a login shell and a test need.
	var exe string
	var args []string
	var extraEnv []string
	switch {
	case opt.Program != nil:
		// An assembled argv is used as it stands. A local interpreter would only be
		// a second way to misquote something that was already quoted for the far
		// shell, and the sandbox and the container are not applied either: the
		// machine named by the host is the boundary this terminal is inside, and a
		// profile drawn around the client that reaches it would confine ssh's
		// ability to speak rather than the command's effect.
		exe, args = opt.Program.Exe, append([]string{}, opt.Program.Args...)
		extraEnv = opt.Program.Env
	case opt.Launcher != nil:
		exe, args = opt.Launcher.OneShot(command)
	default:
		fields := strings.Fields(command)
		exe, args = fields[0], fields[1:]
	}
	switch {
	case opt.Container != nil && opt.Program == nil:
		// A terminal has to be a terminal on the far side of the boundary as well.
		// The check a program makes is its own, and a container that was not asked
		// for a pseudo-terminal answers it in the negative, so the editors and
		// pagers and monitors a terminal is opened for refuse to run at all.
		//
		// No timeout is given: a terminal outlives any one command run inside it,
		// and the process here is the shell itself.
		exe, args = opt.Container.Wrap(exe, args, sandbox.RunOptions{
			Dir:         opt.Cwd,
			Env:         sandbox.CommandEnv(opt.Scope),
			Interactive: true,
			TTY:         true,
		})
	case opt.Sandbox != nil && opt.Program == nil:
		var ok bool
		exe, args, ok = opt.Sandbox.Wrap(exe, args)
		if !ok {
			return nil, ErrUnconfined{Reason: opt.Sandbox.Reason}
		}
	}
	t, err := spawnTerminal(ctx, opt.Scope, exe, args, opt.Cwd, opt.Cols, opt.Rows, sandboxToken(opt.Sandbox), extraEnv...)
	if err != nil {
		return nil, err
	}
	t.Host = strings.TrimSpace(opt.Host)
	t.RemoteSession = opt.RemoteSession
	m.mu.Lock()
	m.seq++
	t.ID = fmt.Sprintf("tr%d", m.seq)
	m.byID[t.ID] = t
	m.order = append(m.order, t.ID)
	m.mu.Unlock()
	return t, nil
}

// Get returns one terminal.
func (m *Terminals) Get(id string) (*Terminal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	return t, nil
}

// List returns the terminals of one scope, oldest ID first.
func (m *Terminals) List(scope string) []*Terminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Terminal
	for _, id := range m.order {
		if t := m.byID[id]; t != nil && t.Scope == scope {
			out = append(out, t)
		}
	}
	return out
}

// ListAll returns every terminal of every conversation, oldest ID first. The inventory
// of declared machines counts the shells held open on each of them, and a question about
// the whole process is not answerable one scope at a time — nobody asking it knows the
// session ids to walk.
func (m *Terminals) ListAll() []*Terminal {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Terminal
	for _, id := range m.order {
		if t := m.byID[id]; t != nil {
			out = append(out, t)
		}
	}
	return out
}

// Remove kills and forgets one terminal.
func (m *Terminals) Remove(id string) {
	m.mu.Lock()
	t, ok := m.byID[id]
	if ok {
		delete(m.byID, id)
		delete(m.driven, id)
		m.order = without(m.order, id)
	}
	m.mu.Unlock()
	if ok {
		t.Kill()
	}
}

// RemoveScope kills every terminal of one conversation. The terminals of other
// conversations keep their place in the listing.
func (m *Terminals) RemoveScope(scope string) int {
	m.mu.Lock()
	var gone []*Terminal
	var keep []string
	for _, id := range m.order {
		if t := m.byID[id]; t != nil && t.Scope == scope {
			gone = append(gone, t)
			delete(m.byID, id)
			delete(m.driven, id)
			continue
		}
		keep = append(keep, id)
	}
	m.order = keep
	m.mu.Unlock()
	for _, t := range gone {
		t.Kill()
	}
	return len(gone)
}

// RemoveAll kills every terminal, which is what shutting the program down means.
func (m *Terminals) RemoveAll() int {
	m.mu.Lock()
	gone := make([]*Terminal, 0, len(m.byID))
	for _, id := range m.order {
		if t := m.byID[id]; t != nil {
			gone = append(gone, t)
		}
	}
	m.byID = map[string]*Terminal{}
	m.order = nil
	m.driven = nil
	m.mu.Unlock()
	for _, t := range gone {
		t.Kill()
	}
	return len(gone)
}

// Count is the number of live terminals.
func (m *Terminals) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byID)
}
