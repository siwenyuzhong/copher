// Browser-attached pseudo-terminals. This is the one capability in the HTTP API
// that runs a program the permission engine never saw, which is why the routes
// exist only when `server.terminals` is on, and why the spawn below goes through
// the same launcher and sandbox the `terminal` tool uses.
package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"copher/internal/policy"
	"copher/internal/sandbox"
	"copher/internal/shell"
	"copher/internal/store"
)

// httpTerminalScope is the conversation the HTTP layer gives its own terminals. A
// caller may name another scope — including a real session's — which is how the UI
// can watch a terminal the agent opened, but it has to say so out loud.
const httpTerminalScope = "http"

// terminalPump is how often the socket checks for new pty output. The megabyte ring
// behind Read is what bounds how far a disconnected reader can come back, so this
// interval is about latency, never about keeping up.
const terminalPump = 60 * time.Millisecond

// terminalChunk is one read's worth of output: enough to repaint a screenful, small
// enough that a long dump still arrives in order rather than all at once.
const terminalChunk = 32 << 10

func (s *Server) registerTerminals(m *http.ServeMux) {
	m.HandleFunc("POST /api/terminals", s.spawnTerminal)
	m.HandleFunc("GET /api/terminals", s.listTerminals)
	m.HandleFunc("DELETE /api/terminals/{id}", s.killTerminal)
	m.HandleFunc("GET /api/terminals/{id}/attach", s.attachTerminal)
}

// isOwnTerminalScope reports whether a scope is the HTTP layer's own namespace rather
// than somebody's conversation. A tenant's namespace is that namespace, suffixed with
// the project it belongs to, so one browser's tabs cannot be listed or killed by
// another tenant that guessed the scope was shared.
func isOwnTerminalScope(scope string) bool {
	return scope == httpTerminalScope || strings.HasPrefix(scope, httpTerminalScope+"#")
}

// resolveTerminalScope turns the scope a caller asked for into the scope it may use,
// and answers for it when the two differ.
//
// The scope names the conversation a terminal belongs to, and it arrives as a query
// parameter or a body field — that is, written by the client. Left unchecked it is an
// invitation: a key pinned to one project could say scope=<another project's session
// id>, and every route below would agree it had been asking about its own shells. The
// master token owns every project, so for it the parameter is taken at face value and
// the desktop UI keeps watching whichever agent session it names. A scoped key gets
// two answers: its own namespace when it wanted the ordinary HTTP shells, and one of
// its own sessions when it named a conversation out loud.
func (s *Server) resolveTerminalScope(w http.ResponseWriter, r *http.Request, want string) (string, bool) {
	sc := scopeOf(r)
	if want == "" {
		want = httpTerminalScope
	}
	if sc.project == "" {
		return want, true
	}
	// Every spelling of the HTTP namespace collapses to the caller's own: a tenant
	// that asked plainly gets its shells, and one that named another project's
	// namespace gets its own rather than that one.
	if isOwnTerminalScope(want) {
		return httpTerminalScope + "#" + sc.project, true
	}
	// A scope that is neither the caller's namespace nor a session it owns is refused
	// without confirming that the session exists: 404 is the same answer for both, so
	// a guessing tenant learns nothing about which ids are real.
	meta, err := s.d.Store.GetSession(r.Context(), want)
	if err != nil || !s.sameTenant(r, meta.ProjectID) {
		s.fail(w, store.ErrNotFound)
		return "", false
	}
	return want, true
}

// terminalOf finds a terminal and refuses one from another scope, so an ID alone is
// not enough to reach a conversation that is not yours.
func (s *Server) terminalOf(id, scope string) (*shell.Terminal, error) {
	t, err := s.d.Terminals.Get(id)
	if err != nil {
		return nil, err
	}
	if t.Scope != scope {
		return nil, fmt.Errorf("terminal %s belongs to scope %q, not %q", id, t.Scope, scope)
	}
	return t, nil
}

// terminalParam is the {id} plus its scope, already answered for: a handler that gets
// back nil has nothing left to write.
func (s *Server) terminalParam(w http.ResponseWriter, r *http.Request) (*shell.Terminal, bool) {
	scope, ok := s.resolveTerminalScope(w, r, strings.TrimSpace(r.URL.Query().Get("scope")))
	if !ok {
		return nil, false
	}
	t, err := s.terminalOf(r.PathValue("id"), scope)
	if err != nil {
		if errors.Is(err, shell.ErrNotFound) {
			s.fail(w, err)
		} else {
			s.bad(w, err.Error())
		}
		return nil, false
	}
	return t, true
}

// remoteWatchAllowed decides whether this request may attach a terminal that is a
// live connection to another machine.
//
// The scope check above is what keeps one conversation's terminal out of another's
// hands, and it is enough when the program is local: the worst a stranger to the
// scope could do is read output this machine already produced. A terminal carrying
// an ssh session is different in kind. Its bytes are another machine's shell, and
// the frame protocol writes keystrokes into it, so attaching is not a read — it is
// taking the wheel of a session somebody else's permission decisions opened.
//
// The grant is therefore looked for in the same approvals a person already gave:
// allowing commands on `prod-web` is what makes a live view of `prod-web` the same
// decision rather than a new one, and a dedicated `attach_remote` approval is
// honoured for anyone who wants to grant the watching without the running.
func (s *Server) remoteWatchAllowed(r *http.Request, t *shell.Terminal) error {
	if t.Host == "" || isOwnTerminalScope(t.Scope) {
		return nil
	}
	projectID := ""
	if meta, err := s.d.Store.GetSession(r.Context(), t.Scope); err == nil {
		projectID = meta.ProjectID
	}
	if projectID == "" {
		return fmt.Errorf("terminal %s is a live session on %s and its conversation cannot be identified; not attaching", t.ID, t.Host)
	}
	approvals, err := s.d.Store.ListApprovals(r.Context(), projectID)
	if err != nil {
		return err
	}
	for _, ap := range approvals {
		if ap.Action == policy.ActionAttachRemote {
			if ap.Resource == t.Host || ap.Resource == "*" || ap.Resource == t.Host+":*" {
				return nil
			}
			continue
		}
		switch ap.Action {
		case policy.ActionShellRemote, policy.ActionShellRemoteRead, policy.ActionShellRemoteOpaque:
			if host, _, ok := policy.SplitRemoteResource(ap.Resource); ok && host == t.Host {
				return nil
			}
		}
	}
	return fmt.Errorf("terminal %s is a live session on %s; watching another conversation's remote shell needs an approval for that host", t.ID, t.Host)
}

// defaultShell is what a tab with no command starts: the configured interpreter, or
// the platform's plain shell. $SHELL is deliberately not consulted — the same reason
// LauncherFor is, which is that a terminal whose syntax depends on whose login shell
// is configured cannot be written once and tested the same way everywhere.
func (s *Server) defaultShell() string {
	if name := strings.TrimSpace(s.d.Cfg.Shell.Interpreter); name != "" {
		return name
	}
	if runtime.GOOS == "windows" {
		return "cmd"
	}
	return "/bin/sh"
}

type terminalView struct {
	ID      string    `json:"id"`
	Scope   string    `json:"scope"`
	State   string    `json:"state"`
	Pid     int       `json:"pid"`
	Cols    int       `json:"cols"`
	Rows    int       `json:"rows"`
	Started time.Time `json:"started"`
	// Host names the machine this terminal is a live shell on, empty for a program
	// on this one. It is on the listing rather than only on the socket because the
	// decision about attaching is made before the bytes start, and a tab that says
	// "prod-web" is the tab a person aims at.
	Host string `json:"host,omitempty"`
	// Drive is whoever holds the keyboard: "agent" for the conversation that opened
	// the terminal, "page" for a person who took it, empty for nobody. One writer at a
	// time is the rule, and a tab cannot show that rule or offer to break it without
	// knowing who currently has the right to.
	Drive string `json:"drive,omitempty"`
}

func (s *Server) viewTerminal(t *shell.Terminal) terminalView {
	cols, rows := t.Size()
	return terminalView{
		ID: t.ID, Scope: t.Scope, State: string(t.State()), Pid: t.Pid(),
		Cols: cols, Rows: rows, Started: t.Started, Host: t.Host,
		Drive: s.d.Terminals.Drive(t.ID),
	}
}

// sandboxFor is the confinement this configuration asks for, or nil for none. It
// mirrors the helper in internal/tool: the profile belongs to the shell package and
// is built from the live configuration rather than stored in it.
//
// A browser tab whose commands go into a container gets nil from here even when
// shell.sandbox names a mode. The two are alternatives: the profile would be drawn
// around the docker client on this side, which is the one thing that has to be able
// to reach the daemon, and inside the machine the boundary that matters is the one
// the container draws.
func (s *Server) sandboxFor() *shell.Sandbox {
	if s.inContainer() {
		return nil
	}
	mode := s.d.Cfg.Shell.Sandbox
	if mode == "" || mode == "off" {
		return nil
	}
	return shell.NewSandbox(mode, s.workspaceRoot(), s.d.Cfg.Shell.SandboxAllowNetwork).
		WithNetGate(s.d.Cfg.Shell.SandboxNetGate)
}

// inContainer is whether a tab's commands belong in a container rather than here.
func (s *Server) inContainer() bool {
	return s.d.Sandbox.Enabled()
}

// containerFor is the machine a tab is opened inside, checked against the directory
// it is to stand in, or nil when tabs stay on the host.
//
// The scope is the machine's key, which is what lets a tab watch a terminal the
// agent of that same scope opened: both ask for the conversation's container and get
// the one that already exists. Creating it is bounded by the manager rather than by
// the request, because closing the tab must not destroy a machine other commands are
// using, and a daemon that never answers must not hang the next caller either.
//
// A directory outside the mount is refused rather than run on the host: a tab that
// quietly turned up unconfined because the path asked for one is the failure mode
// this configuration exists to prevent.
func (s *Server) containerFor(scope, cwd string) (sandbox.Machine, error) {
	if !s.inContainer() {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	m, err := s.d.Sandbox.Machine(ctx, scope, s.workspaceRoot())
	if err != nil {
		return nil, err
	}
	if !m.Contains(cwd) {
		return nil, fmt.Errorf("%s is outside the container's workspace %s, so a terminal cannot be opened there",
			cwd, m.Workspace())
	}
	return m, nil
}

func (s *Server) workspaceRoot() string {
	if s.d.Cfg.Root != "" {
		return s.d.Cfg.Root
	}
	return s.d.Cfg.Workdir
}

// terminalCwd is where a new tab stands, which is not the same question as where the
// sandbox ends. Root is the nearest repository above the workspace, so opening a tab
// there would drop the user one or more levels above the folder they actually picked;
// the confinement below keeps using Root.
func (s *Server) terminalCwd() string {
	if w := strings.TrimSpace(s.d.Cfg.Workdir); w != "" {
		return w
	}
	return s.workspaceRoot()
}

func (s *Server) spawnTerminal(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
		Scope   string `json:"scope"`
		Cols    int    `json:"cols"`
		Rows    int    `json:"rows"`
		// Sid names the conversation this tab is being opened for. The page's own
		// terminals live in the http scope, so a tab the UI opens for a task whose
		// directory is another workspace would otherwise be refused: its cwd is not
		// under this server's workspace. Naming the conversation lets the same
		// boundary that serves its files serve its terminal.
		Sid string `json:"sid"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	scope, ok := s.resolveTerminalScope(w, r, strings.TrimSpace(in.Scope))
	if !ok {
		return
	}
	base := s.workspaceRoot()
	cwd := s.terminalCwd()
	if strings.TrimSpace(in.Cwd) != "" {
		// The workspace first, then the conversation's own directory: a task created
		// under a category lives where that category's sessions live, which may be
		// outside this server's workspace. Only a conversation of the same tenant is
		// consulted, so a scoped key cannot ask for another project's directory.
		bases := []string{base}
		if sid := strings.TrimSpace(in.Sid); sid != "" && s.d.Store != nil {
			if meta, err := s.d.Store.GetSession(r.Context(), sid); err == nil && s.sameTenant(r, meta.ProjectID) && meta.Location != "" {
				bases = append(bases, meta.Location)
			}
		}
		resolved := ""
		var lastErr error
		for _, b := range bases {
			if p, err := safePath(b, in.Cwd); err == nil {
				resolved = p
				lastErr = nil
				break
			} else {
				lastErr = err
			}
		}
		if resolved == "" {
			if lastErr == nil {
				lastErr = fmt.Errorf("cwd is outside the workspace")
			}
			s.bad(w, lastErr.Error())
			return
		}
		cwd = resolved
	}
	if limit := s.d.Cfg.Shell.MaxTerminals; limit > 0 && len(s.d.Terminals.List(scope)) >= limit {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": fmt.Sprintf("scope %q already has %d terminals", scope, limit),
		})
		return
	}
	// The launcher is what lets the command be a command line instead of a bare argv,
	// and the sandbox is what keeps it inside the workspace. Both come from the same
	// configuration the agent's own shell tool reads, so a shell opened from the
	// browser is confined exactly like one the model opened.
	//
	// An empty command means "give me a shell", which is what a new tab asks for: the
	// interpreter itself on a pty, not a -c wrapper that exits after printing one line.
	machine, err := s.containerFor(scope, cwd)
	if err != nil {
		s.fail(w, err)
		return
	}
	command := strings.TrimSpace(in.Command)
	var launcher *shell.Launcher
	switch {
	case command != "":
		l, err := shell.LauncherFor(s.d.Cfg.Shell.Interpreter)
		if err != nil {
			s.bad(w, err.Error())
			return
		}
		launcher = l
	case machine != nil:
		// A bare tab inside a container is the image's shell, not the host's. $SHELL
		// and a configured interpreter path name a program on this machine: /bin/zsh
		// under /opt/homebrew is not in there, and the tab would fail to open with an
		// error about a file the reader can see on their own system. The container is
		// entered by running /bin/sh to keep itself alive, so that is the one shell
		// this can promise.
		command = "/bin/sh"
	default:
		// A bare tab is the human's command line, not a place to interpret a
		// command string: give them the shell they log in with — prompt, aliases,
		// rc files — the same one their system terminal opens. $SHELL is only
		// skipped when it does not name a runnable program.
		command = s.defaultShell()
		if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
			if _, err := exec.LookPath(sh); err == nil {
				command = sh
			}
		}
	}
	// Background, not r.Context(): closing the tab must not be the same as killing the
	// program, which is the whole point of a terminal that lives server-side.
	t, err := s.d.Terminals.Spawn(context.Background(), shell.SpawnOptions{
		Scope:     scope,
		Command:   command,
		Cwd:       cwd,
		Cols:      in.Cols,
		Rows:      in.Rows,
		Launcher:  launcher,
		Sandbox:   s.sandboxFor(),
		Container: machine,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	// The first read is what tells the caller whether it is at a prompt or already
	// looking at a failure, so this waits the short while the tool waits.
	_ = t.Wait(context.Background(), 700*time.Millisecond)
	writeJSON(w, http.StatusCreated, s.viewTerminal(t))
}

func (s *Server) listTerminals(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.resolveTerminalScope(w, r, strings.TrimSpace(r.URL.Query().Get("scope")))
	if !ok {
		return
	}
	out := []terminalView{}
	for _, t := range s.d.Terminals.List(scope) {
		out = append(out, s.viewTerminal(t))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) killTerminal(w http.ResponseWriter, r *http.Request) {
	t, ok := s.terminalParam(w, r)
	if !ok {
		return
	}
	s.d.Terminals.Remove(t.ID)
	writeJSON(w, http.StatusOK, map[string]any{"killed": t.ID})
}

// ------------------------------------------------------------ websocket

// terminalUpgrader only speaks to a page that came from this same server. The token
// still has to be in the URL, so a cross-site handshake would be a stranger guessing
// it — but a browser is not free to guess it either, and this says so.
var terminalUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: terminalChunk,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true // curl, tests, and anything that is not a browser
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		return strings.EqualFold(u.Host, r.Host)
	},
}

// terminalFrame is one message in either direction. Bytes travel base64'd: a pty
// stream is bytes rather than text, and a multi-byte character can straddle a read.
//
// The field set is mirrored by the test clients in this package, and they agree by
// name: a key a test does not decode is a key no client will ever be told about, which
// is how a projection flag or a host name goes missing from a page in practice rather
// than in theory.
type terminalFrame struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	ID   string `json:"id,omitempty"`
	// Cursor is where to read from next, and Dropped how much the ring buffer already
	// lost from before it. A reconnecting client sends the cursor back.
	Cursor  int64  `json:"cursor,omitempty"`
	Dropped int64  `json:"dropped,omitempty"`
	State   string `json:"state,omitempty"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	// Host names the machine a terminal is a live connection to, empty when it is a
	// program on this one. A tab that shows a server's shell has to say so before
	// anybody types into it.
	Host string `json:"host,omitempty"`
	// Owner is the conversation that opened the terminal, which is what tells a
	// watcher whether the keystrokes they type are the agent's next input or their
	// own takeover of its session.
	Owner string `json:"owner,omitempty"`
	// Sanitized says the bytes on this socket had the sequences a renderer should not
	// obey taken out of them, which is the default for a terminal standing on another
	// machine. A client that has to decide whether to trust what it is about to paint
	// cannot work that out from the bytes themselves.
	Sanitized bool `json:"sanitized,omitempty"`
	// Writable says this socket may put keystrokes into the terminal. It is on the
	// opening frame rather than left to be discovered by a refused keystroke because
	// a page has to draw the difference: a watcher of somebody else's remote shell needs
	// to offer a takeover, not a cursor that quietly eats what is typed.
	Writable bool `json:"writable"`
	// Drive names whoever holds the keyboard when the socket opens, in the same words
	// the listing uses.
	Drive string `json:"drive,omitempty"`
}

// notice is one sentence for the person on the other end of the socket. Keystrokes that
// were refused, a takeover that happened, a terminal handed back: these are the moments a
// page has to explain rather than go quiet.
func notice(text string) terminalFrame {
	return terminalFrame{Type: "notice", Data: text}
}

// takeOver hands a terminal's keyboard to the person on this socket, and returns what to
// tell them along with the token that gives the keyboard back.
//
// The conversation's turn is interrupted first: a person who takes the keyboard of a
// session the agent is waiting on cannot also let the agent keep waiting, because the
// output that arrives afterwards belongs to neither of them. Whether the interrupt landed
// is reported rather than assumed — a conversation that was idle has nothing to stop.
func (s *Server) takeOver(r *http.Request, t *shell.Terminal) (string, int) {
	if isOwnTerminalScope(t.Scope) {
		return "This tab opened the terminal, so its keyboard was already yours.", 0
	}
	interrupted := ""
	if a, err := s.d.Sessions.Get(r.Context(), t.Scope); err == nil {
		if a.Interrupt() {
			interrupted = " The conversation driving it was interrupted."
		}
	}
	who, token := s.d.Terminals.SeizeDrive(t.ID, shell.DrivePage)
	switch who {
	case shell.DriveAgent:
		return "The keyboard is yours now; the agent's keystrokes are refused until you hand it back." + interrupted, token
	case shell.DrivePage:
		return "You already hold the keyboard." + interrupted, token
	default:
		return "The keyboard is yours." + interrupted, token
	}
}

func (s *Server) attachTerminal(w http.ResponseWriter, r *http.Request) {
	t, ok := s.terminalParam(w, r)
	if !ok {
		return
	}
	if err := s.remoteWatchAllowed(r, t); err != nil {
		s.bad(w, err.Error())
		return
	}

	// Who may type.
	//
	// A tab the person opened themselves is their own machine's shell and their own
	// decision. A socket pointed at somebody else's conversation is a viewer, and for a
	// viewer of a remote session the frame protocol would be a second keyboard in front of
	// the permission engine: every command the agent runs on that server is asked about,
	// and the ones typed here would not be. So a watcher reads and does not write, and
	// takes the keyboard on purpose with `?take=1`.
	writable := t.Host == "" || isOwnTerminalScope(t.Scope)
	takeNote, claim := "", 0
	if raw := r.URL.Query().Get("take"); raw == "1" || raw == "true" {
		takeNote, claim = s.takeOver(r, t)
		writable = true
	}

	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade has already written the refusal
	}
	defer conn.Close()
	// A keyboard taken by a socket that has since gone belongs to nobody. The token is
	// what makes this safe to say: a second tab that took the terminal in the meantime
	// holds a different token, and this close leaves its claim alone.
	defer s.d.Terminals.Release(t.ID, claim)

	cursor := int64(0)
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			cursor = n
		}
	}

	// Which projection the bytes are sent in.
	//
	// A terminal carrying an ssh session is another machine's program writing into this
	// one's renderer: an OSC can rename the tab a person is looking at, ask them to
	// follow a hyperlink, or put something in the clipboard, and a device attributes
	// request is the renderer answering, which is a write. Those go. Colour, cursor
	// movement and erasure do not, because they are what makes a remote monitor look
	// live rather than stalled, and a page that has lost them reads as a broken
	// connection.
	//
	// The raw stream is untouched — the ring, and therefore the seek a person does from
	// a chat card, is the bytes as they arrived. A caller can ask for the raw projection
	// explicitly with `sanitize=0`, which is what a client that renders into something
	// with no parser to protect would use.
	sanitize := t.Host != ""
	if raw := r.URL.Query().Get("sanitize"); raw != "" {
		sanitize = raw != "0" && raw != "false"
	}
	filter := &shell.Sanitizer{}

	// One writer per connection: a socket frame is a whole message, and two goroutines
	// interleaving halves of one would be a broken protocol on the page rather than a
	// broken line on the screen.
	var writes sync.Mutex
	send := func(frame terminalFrame) error {
		writes.Lock()
		defer writes.Unlock()
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(frame)
	}
	// Held by the goroutine that reads the browser and the one that pumps the screen, so
	// it is atomic rather than a plain bool: a hand-back has to be seen by the reader
	// before the next keystroke is judged.
	var canWrite atomic.Bool
	canWrite.Store(writable)

	cols, rows := t.Size()
	if err := send(terminalFrame{Type: "ready", ID: t.ID, Cols: cols, Rows: rows,
		State: string(t.State()), Host: t.Host, Owner: t.Scope, Sanitized: sanitize,
		Writable: writable, Drive: s.d.Terminals.Drive(t.ID)}); err != nil {
		return
	}
	if takeNote != "" {
		if err := send(notice(takeNote)); err != nil {
			return
		}
	}

	// Input is read on its own goroutine and signals `gone` when it stops, which is how
	// the output loop below learns the browser left without waiting on a write.
	gone := make(chan struct{})
	var once sync.Once
	// The refusal is said once per socket. A person who keeps typing into a session they
	// are only watching does not need the same sentence after every keystroke, and a page
	// that fills with them cannot show the one thing that would help: the takeover.
	var refused sync.Once
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				once.Do(func() { close(gone) })
				return
			}
			var frame terminalFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				continue
			}
			switch frame.Type {
			case "input":
				data, err := base64.StdEncoding.DecodeString(frame.Data)
				if err != nil {
					continue
				}
				if !canWrite.Load() {
					refused.Do(func() {
						_ = send(notice("This is a live session on " + t.Host + ", opened by " +
							t.Scope + ". Keystrokes here would not be asked about by the permission " +
							"engine, so this view is read-only: open the terminal with take=1 to drive " +
							"it yourself, which stops that conversation's turn first."))
					})
					continue
				}
				// A send to an exited program is not an error worth acting on here: the
				// loop below reports the exit, with whatever output came after it.
				_ = t.Send(string(data))
			case "resize":
				_ = t.Resize(frame.Cols, frame.Rows)
			case "release":
				// Handing the keyboard back is the other half of a takeover: the agent's
				// sends start working again, and this socket goes quiet on the way in.
				if s.d.Terminals.Release(t.ID, claim) {
					canWrite.Store(false)
					_ = send(notice("The keyboard is back with the conversation."))
				}
			}
		}
	}()

	tick := time.NewTicker(terminalPump)
	defer tick.Stop()
	for {
		text, next, dropped, state := t.Read(cursor, terminalChunk)
		if next != cursor {
			if sanitize {
				text = filter.Feed(text)
			}
			cursor = next
			// A chunk that was entirely control sequences still moved the cursor, and an
			// empty frame is not worth a round trip.
			if text != "" || !sanitize {
				if err := send(terminalFrame{
					Type:    "output",
					Data:    base64.StdEncoding.EncodeToString([]byte(text)),
					Cursor:  cursor,
					Dropped: dropped,
				}); err != nil {
					return
				}
			}
			continue
		}
		if state == shell.StateExited {
			_ = send(terminalFrame{Type: "exit", State: string(state), Cursor: cursor})
			return
		}
		select {
		case <-gone:
			return
		case <-tick.C:
		}
	}
}
