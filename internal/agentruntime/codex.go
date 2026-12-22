package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/undo"
)

// Codex drives OpenAI Codex through its app-server, which is a JSON-RPC 2.0
// program on stdio — the same framing ACP uses (one JSON object per line) with
// a different vocabulary. It is a client of its own rather than another ACP
// agent, so it does not reuse the ACP handshake, but it does reuse the
// connection layer, which is all the framing there is.
//
// The protocol names a conversation a "thread" and a unit of work a "turn":
// thread/start opens one, turn/start sends the user's input into it, and the
// answer arrives as notifications (item/agentMessage/delta streaming the text,
// item/started and item/completed describing the work) until turn/completed
// says the turn is over.
//
// The client is deliberately thin. Codex runs on the same machine as the
// workspace, reads and writes files itself and has its own tools, so what it
// needs from here is a prompt, an event stream, and answers to the approvals it
// asks for.

// CodexSpec describes how to start the Codex app-server.
type CodexSpec struct {
	// Command is the codex executable; "app-server" is appended to it as an
	// argument, because that is the subcommand that speaks this protocol.
	Command string
	// Env is the environment, nil to inherit.
	Env []string
	// Dir is the working directory for the server process, empty for none.
	Dir string
	// MCPServers are passed to thread/start as config overrides, so a Codex
	// thread sees the project's MCP tools in addition to its own config.
	MCPServers []MCPServer
	// Undo is the journal the turn's file writes are snapshotted into.
	Undo *undo.Journal
	// Mask rewrites credential-shaped text in everything Codex streams back.
	Mask func(string) string
}

// CodexRuntime drives Codex as a core.Runner.
//
// The process is started lazily and shared: the handshake is per process, so
// every copher session served by this runtime talks to the same child. Codex
// threads are told apart by the id it assigned them.
type CodexRuntime struct {
	spec CodexSpec

	// startMu serializes the first start; see Runtime.startMu.
	startMu sync.Mutex

	mu       sync.Mutex
	conn     *conn
	started  bool
	startErr error
	ready    codexInitializeResult

	// sessions maps a copher session id to the Codex thread id, so a second
	// turn in the same conversation continues the thread rather than starting
	// from nothing.
	sessions map[string]string
	// lastUsed is per thread id; the reaper closes what nobody has prompted
	// recently, because a thread holds model context.
	lastUsed map[string]time.Time

	// journal holds each live turn's undo group; see undoState.
	journal undoState

	// onEvent lets the embedder watch the protocol. Nil is fine; the events
	// still reach the host.
	onEvent func(sessionID, kind string, data any)
}

// NewCodex builds a runtime for the Codex app-server. It does not start it.
func NewCodex(spec CodexSpec) *CodexRuntime {
	return &CodexRuntime{
		spec:     spec,
		sessions: map[string]string{},
		lastUsed: map[string]time.Time{},
	}
}

// Available reports whether the codex executable can be found. It is what a
// caller checks before routing a session to this runtime.
func (r *CodexRuntime) Available() bool {
	if r == nil || strings.TrimSpace(r.spec.Command) == "" {
		return false
	}
	if strings.ContainsRune(r.spec.Command, '/') {
		if fi, err := os.Stat(r.spec.Command); err != nil || fi.IsDir() {
			return false
		}
		return true
	}
	_, err := exec.LookPath(r.spec.Command)
	return err == nil
}

// SetEventSink installs an observer for protocol events.
func (r *CodexRuntime) SetEventSink(fn func(sessionID, kind string, data any)) {
	r.mu.Lock()
	r.onEvent = fn
	r.mu.Unlock()
}

// Run implements core.Runner: one prompt in, one turn out.
//
// It has the same shape as the built-in engine's Run, because that is what
// lets a session switch between them without the actor, the event bus or any
// client knowing: what a host sees is a user message that already exists and an
// assistant message that fills in.
func (r *CodexRuntime) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	text := strings.TrimSpace(p.Text)
	if text == "" && len(p.Attachments) == 0 {
		return errors.New("prompt is empty")
	}
	meta := h.Meta()
	model := meta.Model

	t := &turn{h: h, agent: meta.Agent, model: model, tools: map[string]*core.Part{}, mask: r.spec.Mask}
	batch := r.journal.begin(r.spec.Undo, h.ID(), h.Workdir(), meta.Agent)
	defer r.journal.end(h.ID(), ctx, batch)

	c, err := r.ensure(ctx)
	if err != nil {
		return err
	}

	thread, err := r.thread(ctx, c, h)
	if err != nil {
		return err
	}
	// A permission request names the thread, and the host that can put it to a
	// person is this turn's, so it is published for the duration of the turn.
	hosts.Store(h.ID(), h)
	defer hosts.Delete(h.ID())
	// The thread is registered against the copher session so an approval that
	// names only the thread can still find the host that owns it.
	r.bindThread(h.ID(), thread)

	input := codexUserInput(text, p.Attachments, h.Workdir())
	if len(input) == 0 {
		return errors.New("prompt is empty")
	}

	// Events for this turn are routed by the thread id Codex knows.
	handler := r.eventHandler(t)
	r.setCodexUpdateSink(thread, handler)
	defer r.clearCodexUpdateSink(thread)

	params := map[string]any{
		"threadId": thread,
		"input":    input,
	}
	if model != "" {
		params["model"] = model
	}
	if _, err := c.call(ctx, "turn/start", params); err != nil {
		// Codex's own rejection is the only description of what went wrong that
		// a person can act on — an expired key, a model the account cannot
		// reach — so it is reported rather than only raised as a turn failure.
		r.emit(h.ID(), "prompt_error", map[string]any{"error": err.Error()})
		r.forgetSession(h.ID())
		return err
	}

	// The turn may finish without the final chunk having arrived as text (an
	// all-tool turn, a refusal). The assistant message still has to exist, so
	// the transcript shows that something happened.
	m := t.assistantMessage()
	if len(m.Parts) == 0 {
		m.Parts = append(m.Parts, &core.Part{
			ID: idFor("prt"), Type: core.PartText, Text: "", State: core.StateDone,
		})
	}
	m.CompletedAt = time.Now().UTC()
	h.UpdateMessage(m)
	r.emit(h.ID(), "turn_end", map[string]any{"stopReason": "end_turn"})
	return nil
}

// codexInitializeResult is what the app-server says about itself.
type codexInitializeResult struct {
	CodexHome      string `json:"codexHome"`
	PlatformFamily string `json:"platformFamily"`
	PlatformOS     string `json:"platformOs"`
	UserAgent      string `json:"userAgent"`
}

// ensure starts the app-server once and performs the handshake.
func (r *CodexRuntime) ensure(ctx context.Context) (*conn, error) {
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
			r.mu.Unlock()
			return nil, err
		}
		// The app-server exited. Thread ids belong to that process, so they are
		// dropped with it and a fresh one is started below; otherwise every later
		// turn failed with ErrClosed until copher was restarted.
		r.started = false
		r.conn = nil
		r.startErr = nil
		r.sessions = map[string]string{}
		r.lastUsed = map[string]time.Time{}
	}
	r.started = true
	spec := r.spec
	r.mu.Unlock()

	c, err := startConn(ctx, spec.Command, []string{"app-server"}, spec.Dir, spec.Env)
	if err == nil {
		var raw json.RawMessage
		raw, err = c.call(ctx, "initialize", map[string]any{
			"clientInfo": map[string]any{
				"name":    "copher",
				"title":   "Copher",
				"version": "1",
			},
		})
		if err == nil {
			var res codexInitializeResult
			if jerr := json.Unmarshal(raw, &res); jerr == nil {
				r.mu.Lock()
				r.ready = res
				r.mu.Unlock()
			}
			// The server waits for this notification before it takes any other
			// request, so a turn that skipped it would hang.
			if nerr := c.notify("initialized", map[string]any{}); nerr != nil {
				err = nerr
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
		return nil, fmt.Errorf("codex runtime %q: %w", spec.Command, err)
	}
	r.emit("", "ready", map[string]any{
		"agent":     "codex",
		"version":   r.ready.UserAgent,
		"codexHome": r.ready.CodexHome,
	})
	return c, nil
}

// thread returns the Codex thread id for a copher session, opening one on
// first use. A thread is continued rather than recreated so the second turn
// knows what the first one did.
func (r *CodexRuntime) thread(ctx context.Context, c *conn, h core.Host) (string, error) {
	m := h.Meta()
	r.mu.Lock()
	id, ok := r.sessions[m.ID]
	r.mu.Unlock()
	if ok {
		r.touch(id)
		return id, nil
	}
	cwd := m.Location
	if cwd == "" {
		cwd = h.Workdir()
	}
	params := map[string]any{"cwd": cwd}
	if m := codexMCPConfig(r.spec.MCPServers); m != nil {
		params["config"] = map[string]any{"mcp_servers": m}
	}
	raw, err := c.call(ctx, "thread/start", params)
	if err != nil {
		return "", err
	}
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	if res.Thread.ID == "" {
		return "", errors.New("codex runtime: thread/start returned no thread id")
	}
	r.mu.Lock()
	r.sessions[m.ID] = res.Thread.ID
	r.lastUsed[res.Thread.ID] = time.Now()
	r.mu.Unlock()
	return res.Thread.ID, nil
}

// codexUserInput turns a copher prompt into the input list turn/start takes.
//
// Codex reads the workspace itself, so a file attachment is named by path
// rather than carried in the message; an image is carried, because a path
// would only work if the agent could read it and images are small.
func codexUserInput(text string, attachments []core.Attachment, workdir string) []map[string]any {
	var input []map[string]any
	if text != "" {
		input = append(input, map[string]any{"type": "text", "text": text})
	}
	for _, a := range attachments {
		switch {
		case a.Type == "image" && a.Data != "":
			mime := a.Mime
			if mime == "" {
				mime = "image/png"
			}
			input = append(input, map[string]any{
				"type": "image", "url": "data:" + mime + ";base64," + a.Data,
			})
		case a.Type == "file" && a.Path != "":
			path := a.Path
			if !strings.HasPrefix(path, "/") && workdir != "" {
				path = workdir + "/" + path
			}
			input = append(input, map[string]any{"type": "text", "text": path})
		case a.Text != "":
			input = append(input, map[string]any{"type": "text", "text": a.Text})
		}
	}
	return input
}

// handleNote is the connection's single notification callback. The protocol
// names the thread in params, so the turn that owns that thread is the one
// that handles it; a notification for a thread nothing owns is a late frame
// from a finished turn and is dropped rather than replayed into the wrong
// transcript.
func (r *CodexRuntime) handleNote(method string, params json.RawMessage) {
	switch method {
	case "item/agentMessage/delta":
		var d struct {
			Delta    string `json:"delta"`
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &d) != nil {
			return
		}
		if fn, ok := codexUpdateSinks.Load(d.ThreadID); ok {
			fn.(func(u codexUpdate))(codexUpdate{kind: "agent_message_chunk", raw: params})
		}
	case "item/reasoning/delta":
		var d struct {
			Delta    string `json:"delta"`
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &d) != nil {
			return
		}
		if fn, ok := codexUpdateSinks.Load(d.ThreadID); ok {
			fn.(func(u codexUpdate))(codexUpdate{kind: "reasoning_chunk", raw: params})
		}
	case "item/started", "item/completed":
		var d struct {
			ThreadID string          `json:"threadId"`
			Item     json.RawMessage `json:"item"`
		}
		if json.Unmarshal(params, &d) != nil {
			return
		}
		if fn, ok := codexUpdateSinks.Load(d.ThreadID); ok {
			fn.(func(u codexUpdate))(codexUpdate{kind: "item", raw: params})
		}
	case "turn/completed":
		var d struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &d) != nil {
			return
		}
		if fn, ok := codexUpdateSinks.Load(d.ThreadID); ok {
			fn.(func(u codexUpdate))(codexUpdate{kind: "turn_completed", raw: params})
		}
	case "turn/started", "turn/plan/updated":
		var d struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &d) != nil {
			return
		}
		if fn, ok := codexUpdateSinks.Load(d.ThreadID); ok {
			fn.(func(u codexUpdate))(codexUpdate{kind: method, raw: params})
		}
	default:
		r.emit("", "notification", map[string]any{"method": method, "raw": json.RawMessage(params)})
	}
}

// codexUpdate is one event from Codex. It is a union discriminated by kind,
// because the protocol sends different payloads under different names.
type codexUpdate struct {
	kind string
	raw  json.RawMessage
}

// codexUpdateSinks holds the per-thread turn handler. A connection has one
// notification callback, so the runtime fans out to whichever turn is live.
var codexUpdateSinks sync.Map

func (r *CodexRuntime) setCodexUpdateSink(thread string, fn func(u codexUpdate)) {
	codexUpdateSinks.Store(thread, fn)
}

func (r *CodexRuntime) clearCodexUpdateSink(thread string) {
	codexUpdateSinks.Delete(thread)
}

// eventHandler turns Codex's notification stream into copher's message model:
// text chunks append to the assistant message, tool work becomes tool parts,
// and reasoning lands where the transcript folds it.
//
// The mapping is what makes an external agent indistinguishable in the UI from
// a built-in one — same message, same part kinds, same tool states.
func (r *CodexRuntime) eventHandler(t *turn) func(u codexUpdate) {
	return func(u codexUpdate) {
		switch u.kind {
		case "agent_message_chunk":
			var d struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(u.raw, &d) != nil {
				return
			}
			appendText(t, core.PartText, d.Delta)
		case "reasoning_chunk":
			var d struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(u.raw, &d) != nil {
				return
			}
			appendText(t, core.PartReasoning, d.Delta)
		case "item":
			r.codexItem(t, u.raw)
		case "turn_completed":
			r.emit(t.h.ID(), "turn_completed", json.RawMessage(u.raw))
		case "turn/started":
			r.emit(t.h.ID(), "turn_started", json.RawMessage(u.raw))
		case "turn/plan/updated":
			r.emit(t.h.ID(), "plan", json.RawMessage(u.raw))
		}
	}
}

// codexItem folds one item lifecycle frame onto the transcript.
//
// Codex describes its work as a stream of items: a command execution, a file
// change, an MCP tool call. Each has its own shape, so they are read by the
// type tag rather than by a single struct — a frame this client does not know
// is skipped rather than guessed at.
func (r *CodexRuntime) codexItem(t *turn, raw json.RawMessage) {
	var env struct {
		Item struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			// agentMessage
			Text string `json:"text"`
			// commandExecution
			Command  string `json:"command"`
			Cwd      string `json:"cwd"`
			ExitCode *int   `json:"exitCode"`
			Status   string `json:"status"`
			Output   string `json:"aggregatedOutput"`
			// fileChange
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
			// mcpToolCall
			Tool   string          `json:"tool"`
			Server string          `json:"server"`
			Args   json.RawMessage `json:"arguments"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return
	}
	item := env.Item
	switch item.Type {
	case "commandExecution":
		r.codexTool(t, item.ID, "shell", item.Command, nil, item.Output, item.Status, item.ExitCode)
	case "fileChange":
		paths := make([]string, 0, len(item.Changes))
		for _, c := range item.Changes {
			paths = append(paths, c.Path)
		}
		r.codexTool(t, item.ID, "edit", strings.Join(paths, ", "), nil, "", item.Status, nil)
	case "mcpToolCall":
		name := item.Tool
		if item.Server != "" {
			name = item.Server + "/" + item.Tool
		}
		r.codexTool(t, item.ID, "tool", name, item.Args, "", item.Status, nil)
	case "reasoning":
		// The reasoning arrives as its own deltas; the completed item repeats
		// it in full, and appending it again would double every thought.
	case "agentMessage":
		// The text arrives as deltas; the completed item repeats it in full.
	}
}

// codexTool publishes one item as a tool part.
//
// The item id is the call's identity, and the update that ends it names only
// that id, so the part is remembered under it.
func (r *CodexRuntime) codexTool(t *turn, id, kind, title string, input json.RawMessage, output, status string, exitCode *int) {
	title = maskText(t.mask, title)
	input = json.RawMessage(maskText(t.mask, string(input)))
	output = maskText(t.mask, output)
	if id == "" {
		return
	}
	t.mu.Lock()
	part, seen := t.tools[id]
	t.mu.Unlock()
	if !seen {
		m := t.assistantMessage()
		part = &core.Part{
			ID:    idFor("prt"),
			Type:  core.PartTool,
			State: core.StateRunning,
			Tool: &core.ToolPart{
				CallID:    id,
				Name:      kind,
				Input:     fmtToolInput(input),
				RawInput:  string(input),
				State:     core.StateRunning,
				StartedAt: nowUTC(),
			},
		}
		m.Parts = append(m.Parts, part)
		t.mu.Lock()
		t.tools[id] = part
		t.mu.Unlock()
	}
	m := t.assistantMessage()
	tp := part.Tool
	if tp.Name == "" || tp.Name == "tool" {
		tp.Name = kind
	}
	if title != "" && tp.Input == nil {
		// The title is the human name of the call; it has no field of its own,
		// so it travels in the input the way a tool's arguments do.
		tp.Input = map[string]any{"title": title}
	}
	if output != "" {
		tp.Output = output
	}
	if exitCode != nil {
		tp.Output = fmt.Sprintf("%s\nexit code %d", tp.Output, *exitCode)
	}
	switch status {
	case "completed", "success":
		tp.State = core.StateDone
		part.State = core.StateDone
		tp.EndedAt = nowUTC()
	case "failed", "declined", "error":
		tp.State = core.StateError
		part.State = core.StateError
		tp.EndedAt = nowUTC()
	}
	t.h.UpdateMessage(m)
	switch tp.State {
	case core.StateDone, core.StateError:
		recordToolOutcome(t.h, id, core.AuditOutcome{ExitCode: exitCode})
	}
}

// handleCall answers the requests Codex makes of this client. Only the
// approvals are answered; anything else is refused by name, which Codex
// handles as "unsupported" rather than as an error.
func (r *CodexRuntime) handleCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "item/commandExecution/requestApproval":
		return r.answerApproval(ctx, "shell", params)
	case "item/fileChange/requestApproval":
		return r.answerApproval(ctx, "edit", params)
	case "item/permissions/requestApproval":
		return r.answerApproval(ctx, "tool", params)
	default:
		return nil, fmt.Errorf("method not supported: %s", method)
	}
}

// codexApprovalRequest is the part of an approval request this client reads.
type codexApprovalRequest struct {
	ItemID   string `json:"itemId"`
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	// commandExecution
	Command string `json:"command"`
	Cwd     string `json:"cwd"`
	Reason  string `json:"reason"`
	// fileChange
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

// answerApproval maps Codex's question onto a copher permission check.
//
// Codex offers decisions rather than a boolean, and the difference matters: an
// "acceptForSession" is Codex's own memory of the answer, so it must only be
// chosen when the person said always. Returning a decision Codex did not
// offer is how a client accidentally approves something by guessing.
func (r *CodexRuntime) answerApproval(ctx context.Context, kind string, params json.RawMessage) (any, error) {
	var req codexApprovalRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	host, ok := r.hostFor(req.ThreadID)
	if !ok {
		// Nobody is watching this turn. Declining is the answer that cannot
		// cause damage.
		return map[string]any{"decision": "decline"}, nil
	}

	resources := []string{req.Command, req.Cwd}
	for _, c := range req.Changes {
		resources = append(resources, c.Path)
	}
	title := req.Command
	if title == "" && len(req.Changes) > 0 {
		title = strings.Join(resources[len(resources)-len(req.Changes):], ", ")
	}
	if title == "" {
		title = kind
	}

	check := core.PermissionCheck{
		Action:    permissionAction(kind),
		Resources: maskAll(r.spec.Mask, resources),
		Title:     maskText(r.spec.Mask, title),
		CallID:    req.ItemID,
	}
	decision, err := host.Ask(ctx, check)
	if err != nil {
		return nil, err
	}
	if decision != core.DecisionReject && kind == "edit" {
		r.journal.snapshot(host.ID(), codexChangePaths(req.Changes))
	}
	switch decision {
	case core.DecisionAlways:
		return map[string]any{"decision": "acceptForSession"}, nil
	case core.DecisionOnce:
		return map[string]any{"decision": "accept"}, nil
	default:
		return map[string]any{"decision": "decline"}, nil
	}
}

// hostFor finds the live host for a Codex thread.
//
// The protocol names the thread, while the host is registered under the copher
// session, so the mapping is walked rather than looked up: there is one entry
// per live turn, and a turn holds exactly one thread.
func (r *CodexRuntime) hostFor(thread string) (core.Host, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for copherID, id := range r.sessions {
		if id != thread {
			continue
		}
		if v, ok := hosts.Load(copherID); ok {
			return v.(core.Host), true
		}
	}
	return nil, false
}

// bindThread records which Codex thread a copher session is talking to.
func (r *CodexRuntime) bindThread(copherID, thread string) {
	r.mu.Lock()
	r.sessions[copherID] = thread
	r.lastUsed[thread] = time.Now()
	r.mu.Unlock()
}

func (r *CodexRuntime) touch(id string) {
	r.mu.Lock()
	r.lastUsed[id] = time.Now()
	r.mu.Unlock()
}

func (r *CodexRuntime) forgetSession(copherID string) {
	r.mu.Lock()
	delete(r.sessions, copherID)
	r.mu.Unlock()
}

func (r *CodexRuntime) emit(sessionID, kind string, data any) {
	r.mu.Lock()
	fn := r.onEvent
	r.mu.Unlock()
	if fn != nil {
		fn(sessionID, kind, data)
	}
}

// CloseAll ends the app-server process. It is the shutdown path for a server
// that is exiting: leaving the child behind would leave a model session
// running with nobody to answer its approval questions.
func (r *CodexRuntime) CloseAll() {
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
