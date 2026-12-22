package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/undo"
)

// Spec says which program to run and how.
type Spec struct {
	// Command is the executable, either an absolute path or a name looked up
	// on PATH. An empty Command means the runtime is not available and the
	// Manager falls back to the built-in engine rather than failing the turn.
	Command string
	// Args are passed verbatim, e.g. ["acp"].
	Args []string
	// Env is the environment, nil to inherit.
	Env []string
	// MCPServers are the MCP endpoints a new session should start. ACP enables
	// per-session MCP, so passing the project's list is how an external harness
	// sees the same tools a built-in turn does.
	MCPServers []MCPServer
	// Undo is the journal the turn's file writes are snapshotted into. Nil keeps
	// /undo unavailable for this runtime, which is the same as a disabled journal.
	Undo *undo.Journal
	// Mask rewrites credential-shaped text in everything the external agent
	// streams back. Nil masks nothing.
	Mask func(string) string
}

// Runtime drives one external agent program as a core.Runner.
//
// The process is started lazily and shared: the protocol's handshake is per
// process, not per session, so every copher session this runtime serves talks
// to the same child. Sessions are told apart by the id the agent assigned them.
type Runtime struct {
	spec Spec

	// startMu serializes the first start. Without it two sessions opening at
	// once both saw started=true while conn was still nil, and the loser of the
	// race got (nil, nil) and panicked downstream.
	startMu sync.Mutex

	mu       sync.Mutex
	conn     *conn
	started  bool
	startErr error
	caps     initializeResult

	// sessions maps a copher session id to the agent-side session id, so a
	// second turn in the same conversation continues it rather than starting
	// from nothing. ACP keeps no state here; the agent does.
	sessions map[string]string
	// lastUsed is per agent session id; the reaper closes what nobody has
	// prompted recently, because an agent session holds model context.
	lastUsed map[string]time.Time

	// journal holds each live turn's undo group; see undoState.
	journal undoState

	// onEvent lets the embedder watch the protocol (logging, metrics). Nil is
	// fine; the events still reach the host.
	onEvent func(sessionID, kind string, data any)
}

// New builds a runtime for the given program. It does not start it.
func New(spec Spec) *Runtime {
	return &Runtime{
		spec:     spec,
		sessions: map[string]string{},
		lastUsed: map[string]time.Time{},
	}
}

// Available reports whether the program can be found. It is what a caller
// checks before routing a session to this runtime.
func (r *Runtime) Available() bool {
	if r == nil || strings.TrimSpace(r.spec.Command) == "" {
		return false
	}
	if strings.ContainsRune(r.spec.Command, os.PathSeparator) {
		_, err := os.Stat(r.spec.Command)
		return err == nil
	}
	_, err := exec.LookPath(r.spec.Command)
	return err == nil
}

// SetEventSink installs an observer for protocol events.
func (r *Runtime) SetEventSink(fn func(sessionID, kind string, data any)) {
	r.mu.Lock()
	r.onEvent = fn
	r.mu.Unlock()
}

// Run implements core.Runner: one prompt in, one turn out.
//
// It is deliberately the same shape as the built-in engine's Run, because that
// is what lets a session switch between them without the actor, the event bus
// or any client knowing: what a host sees is a user message that already
// exists and an assistant message that fills in.
func (r *Runtime) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	text := strings.TrimSpace(p.Text)
	if text == "" && len(p.Attachments) == 0 {
		return errors.New("prompt is empty")
	}
	meta := h.Meta()
	agentName := meta.Agent
	model := meta.Model

	t := &turn{h: h, agent: agentName, model: model, tools: map[string]*core.Part{}, mask: r.spec.Mask}
	batch := r.journal.begin(r.spec.Undo, h.ID(), h.Workdir(), agentName)
	defer r.journal.end(h.ID(), ctx, batch)

	c, err := r.ensure(ctx)
	if err != nil {
		return err
	}

	acpSession, err := r.session(ctx, c, h)
	if err != nil {
		return err
	}
	// A permission request names the agent's session id and nothing else. The
	// host that can put it to a person is this turn's, so it is published for
	// the duration of the turn.
	hosts.Store(h.ID(), h)
	defer hosts.Delete(h.ID())

	if model != "" {
		r.applyModel(ctx, c, acpSession, model)
	}

	// The prompt is sent as ACP content blocks. Attachments that carry text
	// are folded into the prompt itself rather than left behind: the agent
	// cannot open a path it was never told about, and a copher attachment is
	// already read into memory by the time it gets here.
	blocks := []map[string]any{}
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, a := range p.Attachments {
		switch {
		case a.Type == "image" && a.Data != "":
			mime := a.Mime
			if mime == "" {
				mime = "image/png"
			}
			blocks = append(blocks, map[string]any{
				"type": "image", "mimeType": mime, "data": a.Data,
			})
		case a.Type == "file" && a.Path != "":
			path := a.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(h.Workdir(), path)
			}
			blocks = append(blocks, map[string]any{
				"type": "resource_link", "uri": "file://" + path, "name": filepath.Base(path),
			})
		case a.Text != "":
			blocks = append(blocks, map[string]any{"type": "text", "text": a.Text})
		}
	}
	if len(blocks) == 0 {
		return errors.New("prompt is empty")
	}

	// Events for this turn are routed by the session id the agent knows.
	handler := r.eventHandler(t)
	r.setUpdateSink(acpSession, handler)
	defer r.clearUpdateSink(acpSession)

	res, err := c.call(ctx, "session/prompt", map[string]any{
		"sessionId": acpSession,
		"prompt":    blocks,
	})
	if err != nil {
		// The agent's own rejection is the only description of what went wrong
		// that a person can act on — an expired key, a model the account cannot
		// reach — so it is logged rather than only raised as a turn failure that
		// the UI reduces to the session going red.
		r.emit(h.ID(), "prompt_error", map[string]any{"error": err.Error()})
		r.forgetSession(h.ID())
		return err
	}
	var pr promptResult
	_ = json.Unmarshal(res, &pr)

	// The agent may finish a turn without the final chunk having arrived as a
	// text block (an all-tool turn, a refusal). The assistant message still
	// has to exist, so the transcript shows that something happened.
	m := t.assistantMessage()
	if len(m.Parts) == 0 {
		m.Parts = append(m.Parts, &core.Part{
			ID: idFor("prt"), Type: core.PartText, Text: "", State: core.StateDone,
		})
	}
	m.CompletedAt = time.Now().UTC()
	h.UpdateMessage(m)
	r.emit(h.ID(), "turn_end", map[string]any{"stopReason": pr.StopReason})
	return nil
}

// ensure starts the agent process once and performs the handshake.
func (r *Runtime) ensure(ctx context.Context) (*conn, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()

	r.mu.Lock()
	if r.started {
		c, err := r.conn, r.startErr
		if err == nil && c.alive() {
			r.mu.Unlock()
			return c, nil
		}
		if err != nil {
			// A failed start is cached: a missing binary or a refused handshake
			// fails the same way for every turn, and retrying it per turn would
			// only spawn processes. The turn is failed with that error.
			r.mu.Unlock()
			return nil, err
		}
		// The child is gone — it crashed or was killed. Everything it knew went
		// with it, so the session ids cached against it are cleared and a fresh
		// process is started below. Without this a crashed agent left every later
		// turn of this runtime answering ErrClosed until the server restarted.
		r.started = false
		r.conn = nil
		r.startErr = nil
		r.sessions = map[string]string{}
		r.lastUsed = map[string]time.Time{}
	}
	r.started = true
	spec := r.spec
	r.mu.Unlock()

	c, err := startConn(ctx, spec.Command, spec.Args, "", spec.Env)
	if err == nil {
		var raw json.RawMessage
		raw, err = c.call(ctx, "initialize", map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				// We are a client with no filesystem to serve: the agent runs
				// on the same machine and reads the workspace itself. Saying
				// so keeps it from asking us to read files for it, which
				// would be one more round trip per read.
				"fs": map[string]any{"readTextFile": false, "writeTextFile": false},
			},
		})
		if err == nil {
			var caps initializeResult
			if jerr := json.Unmarshal(raw, &caps); jerr == nil {
				r.mu.Lock()
				r.caps = caps
				r.mu.Unlock()
			}
			c.onCall = r.handleCall
			c.onNote = r.handleNote
		}
	}
	r.mu.Lock()
	r.conn, r.startErr = c, err
	r.mu.Unlock()
	if err != nil {
		if c != nil {
			c.close(2 * time.Second)
		}
		return nil, fmt.Errorf("agent runtime %q: %w", spec.Command, err)
	}
	r.emit("", "ready", map[string]any{"agent": r.caps.AgentInfo.Name, "version": r.caps.AgentInfo.Version})
	return c, nil
}

// session returns the agent-side session id for a copher session, opening one
// on first use. A session is continued rather than recreated so the second
// turn knows what the first one did.
func (r *Runtime) session(ctx context.Context, c *conn, h core.Host) (string, error) {
	m := h.Meta()
	r.mu.Lock()
	sid, ok := r.sessions[m.ID]
	r.mu.Unlock()
	if ok {
		r.touch(sid)
		return sid, nil
	}
	cwd := m.Location
	if cwd == "" {
		cwd = h.Workdir()
	}
	raw, err := c.call(ctx, "session/new", map[string]any{
		"cwd":        cwd,
		"mcpServers": mcpList(r.spec.MCPServers),
	})
	if err != nil {
		return "", err
	}
	var res newSessionResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	if res.SessionID == "" {
		return "", errors.New("agent runtime: session/new returned no session id")
	}
	r.mu.Lock()
	r.sessions[m.ID] = res.SessionID
	r.lastUsed[res.SessionID] = time.Now()
	r.mu.Unlock()
	return res.SessionID, nil
}

// applyModel tells the agent which model to use. The value has to be one the
// agent offered — its catalogue is its own — so setting it is a request the
// agent may refuse, and a refusal is reported rather than retried with a
// different model the user did not pick.
func (r *Runtime) applyModel(ctx context.Context, c *conn, sid, model string) {
	if err := c.notify("session/set_config_option", map[string]any{
		"sessionId": sid,
		"configId":  "model",
		"value":     model,
	}); err != nil {
		r.emit(sid, "model_ignored", map[string]any{"model": model, "error": err.Error()})
	}
}

func (r *Runtime) touch(sid string) {
	r.mu.Lock()
	r.lastUsed[sid] = time.Now()
	r.mu.Unlock()
}

func (r *Runtime) forgetSession(copherID string) {
	r.mu.Lock()
	delete(r.sessions, copherID)
	r.mu.Unlock()
}

func (r *Runtime) emit(sessionID, kind string, data any) {
	r.mu.Lock()
	fn := r.onEvent
	r.mu.Unlock()
	if fn != nil {
		fn(sessionID, kind, data)
	}
}

// CloseAll ends the agent process. It is the shutdown path for a server that is
// exiting: leaving the child behind would leave a model session running with
// nobody to answer its permission questions.
func (r *Runtime) CloseAll() {
	r.mu.Lock()
	c := r.conn
	r.conn = nil
	r.started = false
	r.startErr = nil
	r.mu.Unlock()
	if c != nil {
		c.close(2 * time.Second)
	}
}

// handleNote is the connection's single notification callback. The protocol
// names the session in params, so the turn that owns that session is the one
// that handles it; a notification for a session nothing owns is a late frame
// from a finished turn and is dropped rather than replayed into the wrong
// transcript.
func (r *Runtime) handleNote(method string, params json.RawMessage) {
	if method != "session/update" {
		r.emit("", "notification", map[string]any{"method": method, "raw": json.RawMessage(params)})
		return
	}
	var env struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &env); err != nil {
		return
	}
	fn, ok := updateSinks.Load(env.SessionID)
	if !ok {
		return
	}
	fn.(func(u sessionUpdate))(sessionUpdate{raw: env.Update, SessionUpdate: kindOf(env.Update)})
}

// kindOf reads the discriminator out of an update without decoding the rest.
func kindOf(raw json.RawMessage) string {
	var probe struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	_ = json.Unmarshal(raw, &probe)
	return probe.SessionUpdate
}

// updateSinks holds the per-session turn handler. A connection has one note
// callback, so the runtime fans out to whichever turn is live.
var updateSinks sync.Map

func (r *Runtime) setUpdateSink(sid string, fn func(u sessionUpdate)) {
	updateSinks.Store(sid, fn)
}

func (r *Runtime) clearUpdateSink(sid string) {
	updateSinks.Delete(sid)
}
