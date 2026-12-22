package agentruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/undo"
)

// Qoder drives the Qoder CLI through its stream-json protocol. That protocol is
// the one Claude Code's SDK speaks — a JSON object per line on stdin and stdout
// — so the shapes here will look familiar to anyone who has read the Claude Code
// adapter; what is different is the process model.
//
// Qoder's print mode is a one-shot program: it reads the prompt, runs one turn
// and exits. It is not a long-lived server the way the ACP agents and the Codex
// app-server are, so there is no shared child and no handshake. A turn starts a
// process, writes one user message, closes stdin and reads until the process
// exits. Conversation continuity comes from Qoder's own session store: the id
// the first turn reports is passed back with --resume on the next one, so the
// second turn still knows what the first one did.
//
// The consequence worth stating plainly: there is no channel to ask a person a
// question mid-turn. Where Qoder would prompt in an interactive terminal, in
// this mode it refuses the tool instead. That is why the permission mode is
// mapped onto the CLI flag below rather than resolved by an approval round trip.

// QoderSpec describes how to start the Qoder CLI.
type QoderSpec struct {
	// Command is the qoder executable, e.g. "qodercli".
	Command string
	// Args are prepended before this client's own flags.
	Args []string
	// Env is the environment, nil to inherit.
	Env []string
	// MCPServers are passed through --mcp-config, so a Qoder turn sees the
	// project's tools rather than only the ones in Qoder's own config.
	MCPServers []MCPServer
	// Undo is the journal the turn's file writes are snapshotted into. Qoder's
	// print mode has no approval round trip, so there is no pre-write moment to
	// copy a file from; the turn records no undo group, which is why /undo is a
	// no-op for this runtime.
	Undo *undo.Journal
	// Mask rewrites credential-shaped text in everything Qoder streams back.
	Mask func(string) string
}

// QoderRuntime drives the Qoder CLI as a core.Runner.
type QoderRuntime struct {
	spec QoderSpec

	mu sync.Mutex
	// sessions maps a copher session id to the Qoder session id, so a second
	// turn resumes the conversation instead of starting from nothing.
	sessions map[string]string
	// live is the set of processes in flight, so CloseAll can end them.
	live map[*exec.Cmd]struct{}

	// journal holds each live turn's undo group; see undoState.
	journal undoState

	// readyOnce reports the program's own version to the log a single time.
	readyOnce sync.Once
	// onEvent lets the embedder watch the protocol. Nil is fine.
	onEvent func(sessionID, kind string, data any)
}

// NewQoder builds a runtime for the Qoder CLI. It starts nothing.
func NewQoder(spec QoderSpec) *QoderRuntime {
	return &QoderRuntime{
		spec:     spec,
		sessions: map[string]string{},
		live:     map[*exec.Cmd]struct{}{},
	}
}

// Available reports whether the qoder executable can be found.
func (r *QoderRuntime) Available() bool {
	if r == nil {
		return false
	}
	return AvailableProgram(r.spec.Command)
}

// SetEventSink installs an observer for protocol events.
func (r *QoderRuntime) SetEventSink(fn func(sessionID, kind string, data any)) {
	r.mu.Lock()
	r.onEvent = fn
	r.mu.Unlock()
}

// Run implements core.Runner: one prompt in, one turn out.
func (r *QoderRuntime) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	text := strings.TrimSpace(p.Text)
	if text == "" && len(p.Attachments) == 0 {
		return errors.New("prompt is empty")
	}
	meta := h.Meta()
	t := &turn{h: h, agent: meta.Agent, model: meta.Model, tools: map[string]*core.Part{}, mask: r.spec.Mask}
	batch := r.journal.begin(r.spec.Undo, h.ID(), h.Workdir(), meta.Agent)
	defer r.journal.end(h.ID(), ctx, batch)

	msg := qoderUserMessage(text, p.Attachments, h.Workdir())
	if msg == nil {
		return errors.New("prompt is empty")
	}

	args := append([]string{}, r.spec.Args...)
	args = append(args,
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--print",
		"--permission-mode", qoderPermissionMode(meta.Mode),
	)
	if id := r.sessionID(h.ID()); id != "" {
		args = append(args, "--resume", id)
	}
	if meta.Model != "" {
		args = append(args, "-m", meta.Model)
	}
	if cfg := qoderMCPConfig(r.spec.MCPServers); cfg != "" {
		args = append(args, "--mcp-config", cfg)
	}

	cmd := exec.CommandContext(ctx, r.spec.Command, args...)
	if dir := qoderSessionDir(h); dir != "" {
		cmd.Dir = dir
	}
	if r.spec.Env != nil {
		cmd.Env = r.spec.Env
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("qoder runtime %q: %w", r.spec.Command, err)
	}
	r.track(cmd)
	defer r.untrack(cmd)
	// Diagnostics are not the protocol, and a permission prompt is not the place
	// to argue about them; draining keeps a logging child from blocking mid-turn.
	go func() { _, _ = io.Copy(io.Discard, stderr) }()

	// One user message, then close stdin: that is what tells a print-mode
	// process the turn's input is complete.
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		return err
	}
	_ = stdin.Close()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var final qoderEvent
	sawResult := false
	for sc.Scan() {
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		var ev qoderEvent
		if json.Unmarshal(raw, &ev) != nil {
			continue
		}
		r.handleQoderEvent(t, h, ev)
		if ev.Type == "result" {
			final = ev
			sawResult = true
			break
		}
	}

	// Reap the process. The result event is the turn's own ending; a non-zero
	// exit after it is still reported because it can mean the conversation was
	// not persisted and the next --resume would silently start over.
	waitErr := cmd.Wait()

	if !sawResult {
		if waitErr != nil {
			r.emit(h.ID(), "prompt_error", map[string]any{"error": waitErr.Error()})
			return waitErr
		}
		return errors.New("qoder runtime: the process ended without a result event")
	}

	// The turn may finish with nothing to show (an all-tool turn, a refusal).
	// The assistant message still has to exist so the transcript records that
	// something happened.
	m := t.assistantMessage()
	if len(m.Parts) == 0 {
		text := maskText(t.mask, qoderResultText(final.Result))
		m.Parts = append(m.Parts, &core.Part{
			ID: idFor("prt"), Type: core.PartText, Text: text, State: core.StateDone,
		})
	}
	m.CompletedAt = time.Now().UTC()
	h.UpdateMessage(m)

	if final.IsError || final.Subtype == "error" {
		// Qoder's own rejection is the only description of what went wrong that a
		// person can act on — an expired login, a model the account cannot reach.
		r.emit(h.ID(), "prompt_error", map[string]any{"error": qoderResultText(final.Result)})
	}
	r.emit(h.ID(), "turn_end", map[string]any{"stopReason": final.StopReason})
	return nil
}

// qoderEvent is one line of the stream-json output. The struct carries every
// shape this client reads; a frame with a type it does not know is skipped.
type qoderEvent struct {
	Type       string `json:"type"`
	Subtype    string `json:"subtype"`
	SessionID  string `json:"session_id"`
	Version    string `json:"qodercli_version"`
	Model      string `json:"model"`
	IsError    bool   `json:"is_error"`
	StopReason string `json:"stop_reason"`
	NumTurns   int    `json:"num_turns"`
	// result is usually a string, but is read as raw so an object does not break
	// the parse; qoderResultText flattens either form.
	Result  json.RawMessage `json:"result"`
	Message struct {
		Content []qoderContent `json:"content"`
	} `json:"message"`
}

// qoderContent is one block inside an assistant or user message.
type qoderContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// handleQoderEvent folds one protocol line onto the turn.
func (r *QoderRuntime) handleQoderEvent(t *turn, h core.Host, ev qoderEvent) {
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" {
			if ev.SessionID != "" {
				r.bindSession(h.ID(), ev.SessionID)
			}
			r.readyOnce.Do(func() {
				r.emit("", "ready", map[string]any{
					"agent": "qoder", "version": ev.Version, "model": ev.Model,
				})
			})
		}
	case "assistant":
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "thinking":
				appendText(t, core.PartReasoning, c.Thinking)
			case "text":
				appendText(t, core.PartText, c.Text)
			case "tool_use":
				r.qoderTool(t, c.ID, c.Name, c.Input)
			}
		}
	case "user":
		for _, c := range ev.Message.Content {
			if c.Type == "tool_result" {
				r.qoderToolResult(t, c.ToolUseID, c.IsError, c.Content)
			}
		}
	}
}

// qoderTool publishes a tool call as a running part, remembered by the id the
// result frame will name.
func (r *QoderRuntime) qoderTool(t *turn, id, name string, input json.RawMessage) {
	if id == "" {
		return
	}
	t.mu.Lock()
	_, seen := t.tools[id]
	t.mu.Unlock()
	if seen {
		return
	}
	m := t.assistantMessage()
	// The stream reports the call before its result, which is the only
	// pre-write moment this client gets.
	r.journal.snapshot(t.h.ID(), qoderEditPaths(name, input))
	part := &core.Part{
		ID:    idFor("prt"),
		Type:  core.PartTool,
		State: core.StateRunning,
		Tool: &core.ToolPart{
			CallID:    id,
			Name:      qoderToolName(name),
			Input:     maskInput(t.mask, fmtToolInput(input)),
			RawInput:  maskText(t.mask, string(input)),
			State:     core.StateRunning,
			StartedAt: nowUTC(),
		},
	}
	m.Parts = append(m.Parts, part)
	t.mu.Lock()
	t.tools[id] = part
	t.mu.Unlock()
	t.h.UpdateMessage(m)
}

// qoderToolResult folds a tool's result onto the part that call opened.
func (r *QoderRuntime) qoderToolResult(t *turn, id string, isErr bool, content json.RawMessage) {
	t.mu.Lock()
	part := t.tools[id]
	t.mu.Unlock()
	if part == nil || part.Tool == nil {
		// A result for a call this turn never saw start — a resumed session's
		// earlier call, most often. Creating a part now would claim the turn
		// started something it did not.
		return
	}
	m := t.assistantMessage()
	if out := maskText(t.mask, qoderResultText(content)); out != "" {
		part.Tool.Output = out
	}
	if isErr {
		part.Tool.State = core.StateError
		part.State = core.StateError
	} else {
		part.Tool.State = core.StateDone
		part.State = core.StateDone
	}
	part.Tool.EndedAt = nowUTC()
	t.h.UpdateMessage(m)
	recordToolOutcome(t.h, id, core.AuditOutcome{})
}

// qoderUserMessage turns a copher prompt into the one user message a print-mode
// process reads. Qoder reads the workspace itself, so a file attachment is named
// by path; a picture is carried inline because a path only works if the agent
// can read it and images are small.
func qoderUserMessage(text string, attachments []core.Attachment, workdir string) map[string]any {
	var content []map[string]any
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	for _, a := range attachments {
		switch {
		case a.Type == "image" && a.Data != "":
			mime := a.Mime
			if mime == "" {
				mime = "image/png"
			}
			content = append(content, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type": "base64", "media_type": mime, "data": a.Data,
				},
			})
		case a.Type == "file" && a.Path != "":
			path := a.Path
			if !filepath.IsAbs(path) && workdir != "" {
				path = filepath.Join(workdir, path)
			}
			content = append(content, map[string]any{"type": "text", "text": path})
		case a.Text != "":
			content = append(content, map[string]any{"type": "text", "text": a.Text})
		}
	}
	if len(content) == 0 {
		return nil
	}
	return map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": content},
	}
}

// qoderPermissionMode maps a copher permission mode onto Qoder's flag.
//
// bypassPermissions and fullAccess both mean everything runs silently, and the
// CLI's flag for that is bypass_permissions. plan denies edits and commands
// before they run. acceptEdits approves file writes only. default is the one
// with a gap: in an interactive terminal it would ask a person, but print mode
// has no one to ask, so Qoder refuses what would have prompted — the safe
// direction, and the reason an external turn in the default mode cannot write.
func qoderPermissionMode(mode string) string {
	switch mode {
	case core.ModeAccept:
		return "accept_edits"
	case core.ModePlan:
		return "plan"
	case core.ModeBypass, core.ModeFull:
		return "bypass_permissions"
	default:
		return "default"
	}
}

// qoderToolName maps Qoder's tool names onto the short vocabulary the transcript
// uses, so an external tool call looks like a built-in one.
func qoderToolName(name string) string {
	switch name {
	case "Bash":
		return "shell"
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return "edit"
	case "Read":
		return "read"
	case "Grep":
		return "grep"
	case "Glob":
		return "glob"
	case "":
		return "tool"
	}
	return strings.ToLower(name)
}

// qoderResultText flattens a result or tool-result payload. It is either a
// string or a list of content blocks; both are reduced to their text.
func qoderResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []qoderContent
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, c := range blocks {
			if c.Type == "text" && c.Text != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(c.Text)
			}
		}
		return b.String()
	}
	return string(raw)
}

// qoderSessionDir is the working directory the turn runs in.
func qoderSessionDir(h core.Host) string {
	if loc := h.Meta().Location; loc != "" {
		return loc
	}
	return h.Workdir()
}

func (r *QoderRuntime) sessionID(copherID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[copherID]
}

func (r *QoderRuntime) bindSession(copherID, qoderID string) {
	r.mu.Lock()
	r.sessions[copherID] = qoderID
	r.mu.Unlock()
}

func (r *QoderRuntime) track(cmd *exec.Cmd) {
	r.mu.Lock()
	if r.live == nil {
		r.live = map[*exec.Cmd]struct{}{}
	}
	r.live[cmd] = struct{}{}
	r.mu.Unlock()
}

func (r *QoderRuntime) untrack(cmd *exec.Cmd) {
	r.mu.Lock()
	delete(r.live, cmd)
	r.mu.Unlock()
}

func (r *QoderRuntime) emit(sessionID, kind string, data any) {
	r.mu.Lock()
	fn := r.onEvent
	r.mu.Unlock()
	if fn != nil {
		fn(sessionID, kind, data)
	}
}

// CloseAll ends every Qoder process this server started.
func (r *QoderRuntime) CloseAll() {
	r.mu.Lock()
	cmds := make([]*exec.Cmd, 0, len(r.live))
	for c := range r.live {
		cmds = append(cmds, c)
	}
	r.live = map[*exec.Cmd]struct{}{}
	r.mu.Unlock()
	for _, c := range cmds {
		if c.Process != nil {
			_ = c.Process.Kill()
		}
	}
}
