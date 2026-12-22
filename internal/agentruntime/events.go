package agentruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
)

// hosts maps a copher session id to the live host a pending permission question
// belongs to. A permission request names only the agent-side session, and the
// actor that asked is the only thing that can put the question to a person.
var hosts sync.Map

// eventHandler turns the agent's session/update stream into copher's message
// model: text chunks append to the assistant message, tool calls become tool
// parts, and reasoning lands where the transcript folds it.
//
// The mapping is what makes an external agent indistinguishable in the UI from
// a built-in one — same message, same part kinds, same tool states. Anything
// the protocol says that has no part of its own is published as an ephemeral
// event instead of being dropped, so a client can still show it.
func (r *Runtime) eventHandler(t *turn) func(u sessionUpdate) {
	return func(u sessionUpdate) {
		switch u.SessionUpdate {
		case "agent_message_chunk":
			var cc contentChunk
			if json.Unmarshal(u.raw, &cc) != nil {
				return
			}
			appendText(t, core.PartText, cc.Content.Text)
		case "agent_thought_chunk":
			var cc contentChunk
			if json.Unmarshal(u.raw, &cc) != nil {
				return
			}
			appendText(t, core.PartReasoning, cc.Content.Text)
		case "user_message_chunk":
			// Our own prompt echoed back. It is already in the transcript as the
			// user message the actor appended, so appending it again would show
			// every question twice.
		case "tool_call":
			var tc toolCallUpdate
			if json.Unmarshal(u.raw, &tc) != nil {
				return
			}
			r.startTool(t, tc)
		case "tool_call_update":
			var tc toolCallUpdate
			if json.Unmarshal(u.raw, &tc) != nil {
				return
			}
			r.updateTool(t, tc)
		case "plan":
			r.emit(t.h.ID(), "plan", u.raw)
		case "available_commands_update", "config_option_update", "current_mode_update":
			r.emit(t.h.ID(), u.SessionUpdate, u.raw)
		default:
			// An unknown kind is a newer protocol than this client. It is not a
			// reason to fail the turn, but it is worth seeing.
			r.emit(t.h.ID(), "unknown_update", map[string]any{
				"kind": u.SessionUpdate, "raw": json.RawMessage(u.raw),
			})
		}
	}
}

// appendText streams a chunk onto the message. A chunk with no text is the
// protocol's way of saying "nothing yet"; it must not create an empty block.
//
// It is a free function rather than a method because more than one runtime
// writes onto the same message model: ACP agents and the Codex app-server
// differ in their wire vocabulary, not in what the transcript shows.
func appendText(t *turn, typ, text string) {
	text = maskText(t.mask, text)
	if text == "" {
		return
	}
	m := t.assistantMessage()
	p := textPart(m, typ)
	p.Text += text
	t.h.UpdateMessage(m)
	// The delta is what a client uses to paint without re-parsing the whole
	// message on every chunk.
	t.h.Delta(m.ID, p.ID, typ, text)
}

// startTool publishes a tool call as a running part and remembers it by the
// agent's call id, because the update that ends it names only that id.
func (r *Runtime) startTool(t *turn, tc toolCallUpdate) {
	// ACP announces a call as pending before it runs. Taking the undo copy here
	// covers the agents that edit without asking (bypassPermissions, an agent
	// with its own approval memory), where the permission hook never fires.
	r.journal.snapshot(t.h.ID(), editPaths(tc))
	m := t.assistantMessage()
	part := &core.Part{
		ID:    idFor("prt"),
		Type:  core.PartTool,
		State: core.StateRunning,
		Tool: &core.ToolPart{
			CallID:    tc.ToolCallID,
			Name:      toolName(tc),
			Input:     maskInput(t.mask, fmtToolInput(tc.RawInput)),
			RawInput:  maskText(t.mask, string(tc.RawInput)),
			State:     core.StateRunning,
			StartedAt: nowUTC(),
		},
	}
	m.Parts = append(m.Parts, part)
	t.mu.Lock()
	t.tools[tc.ToolCallID] = part
	t.mu.Unlock()
	t.h.UpdateMessage(m)
}

// updateTool folds a later frame about a call onto the part that call opened.
func (r *Runtime) updateTool(t *turn, tc toolCallUpdate) {
	r.journal.snapshot(t.h.ID(), editPaths(tc))
	t.mu.Lock()
	part := t.tools[tc.ToolCallID]
	t.mu.Unlock()
	if part == nil || part.Tool == nil {
		// An update for a call this turn never saw the start of — a resumed
		// session's earlier call, most often. Creating a part for it now would
		// claim the turn started something it did not.
		return
	}
	m := t.assistantMessage()
	tp := part.Tool
	if tc.RawInput != nil {
		tp.Input = maskInput(t.mask, fmtToolInput(tc.RawInput))
		tp.RawInput = maskText(t.mask, string(tc.RawInput))
	}
	if out := maskText(t.mask, toolOutputText(tc)); out != "" {
		tp.Output = out
	}
	switch tc.Status {
	case "in_progress", "pending":
		tp.State = part.State
		tp.State = core.StateRunning
	case "completed":
		tp.State = core.StateDone
		part.State = core.StateDone
		tp.EndedAt = nowUTC()
	case "failed", "cancelled":
		tp.State = core.StateError
		part.State = core.StateError
		tp.EndedAt = nowUTC()
	}
	if tp.Name == "" {
		tp.Name = toolName(tc)
	}
	t.h.UpdateMessage(m)
	if tp.State == core.StateDone || tp.State == core.StateError {
		recordToolOutcome(t.h, tc.ToolCallID, core.AuditOutcome{})
	}
}

// toolOutputText prefers the structured raw output, and falls back to the
// rendered content blocks the protocol also sends.
func toolOutputText(tc toolCallUpdate) string {
	if s := fmtToolOutput(tc.RawOutput); s != "" {
		return s
	}
	var b strings.Builder
	for _, c := range tc.Content {
		if t := c.Content.Text; t != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(t)
		}
	}
	return b.String()
}

// toolName picks the most human name the frame offers. The title is what the
// agent would show a person; the kind ("edit", "execute") is the fallback and
// reads like a category, not a verb.
func toolName(tc toolCallUpdate) string {
	if tc.Title != "" {
		return tc.Title
	}
	if tc.Kind != "" {
		return tc.Kind
	}
	if len(tc.Locations) > 0 {
		return tc.Locations[0].Path
	}
	return "tool"
}

// handleCall answers the requests the agent makes of this client. Only the two
// it cannot work without are implemented; anything else is refused by name,
// which the agent handles as "unsupported" rather than as an error.
func (r *Runtime) handleCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		return r.answerPermission(ctx, params)
	case "fs/read_text_file", "fs/write_text_file":
		// The process runs on the same machine as the workspace. Serving file
		// reads through this client would put every byte through two hops and
		// a permission prompt for a file the agent may already see.
		return nil, fmt.Errorf("%s is not served by this client", method)
	default:
		return nil, fmt.Errorf("method not supported: %s", method)
	}
}

// answerPermission maps the agent's question onto a copher permission check.
//
// The protocol offers options, not a boolean, and the difference matters: an
// "allow_always" is the agent's own memory of the answer, so it must only be
// chosen when the person said always. Returning an option id the agent did not
// offer is how a client accidentally approves something by guessing.
func (r *Runtime) answerPermission(ctx context.Context, params json.RawMessage) (any, error) {
	var req permissionRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	host, ok := r.hostFor(req.SessionID)
	if !ok {
		return map[string]any{"outcome": map[string]any{
			"outcome": "selected", "optionId": pickOption(req.Options, rejectKinds),
		}}, nil
	}

	check := core.PermissionCheck{
		Action:    permissionAction(req.ToolCall.Kind),
		Resources: maskAll(r.spec.Mask, permissionResources(req.ToolCall)),
		Title:     maskText(r.spec.Mask, req.ToolCall.Title),
		CallID:    req.ToolCall.ToolCallID,
	}
	decision, err := host.Ask(ctx, check)
	if err != nil {
		return nil, err
	}
	if decision != core.DecisionReject {
		// This is the last moment before the agent writes: take the undo copy
		// while the files still hold their old bytes.
		r.journal.snapshot(host.ID(), editPaths(req.ToolCall))
	}
	var kinds []string
	switch decision {
	case core.DecisionAlways:
		kinds = []string{"allow_always", "allow_once"}
	case core.DecisionOnce:
		kinds = []string{"allow_once", "allow_always"}
	default:
		kinds = rejectKinds
	}
	optID := pickOption(req.Options, kinds)
	if optID == "" {
		// The agent offered nothing on one side. Saying cancel is the honest
		// answer: it stops the turn without pretending anything was approved.
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	return map[string]any{"outcome": map[string]any{
		"outcome": "selected", "optionId": optID,
	}}, nil
}

var rejectKinds = []string{"reject_once", "reject_always"}

// pickOption returns the first offered option whose kind appears in kinds,
// preferring rejection when nothing matches on a rejection: an unanswerable
// question is answered no.
func pickOption(options []struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}, kinds []string) string {
	for _, want := range kinds {
		for _, o := range options {
			if o.Kind == want {
				return o.OptionID
			}
		}
	}
	return ""
}

// permissionAction maps an ACP tool kind onto the action vocabulary the built-in
// policy engine already uses. Keeping the protocol kind behind an "agent." prefix
// made a project's own `deny edit` / `deny shell` invisible to an external agent,
// and skipped the default-mode floor that asks about every edit and shell command.
// An unrecognised kind keeps the prefix so it stays distinguishable and does not
// accidentally land on a built-in rule.
func permissionAction(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "read", "search":
		return "read"
	case "edit", "write", "delete", "move":
		return "edit"
	case "execute", "shell":
		return "shell"
	case "fetch":
		return "webfetch"
	case "":
		return "agent.tool"
	}
	return "agent." + strings.ToLower(strings.TrimSpace(kind))
}

// permissionResources lists what the check is about: the paths the call names,
// and its title when it names none.
func permissionResources(tc toolCallUpdate) []string {
	var out []string
	for _, l := range tc.Locations {
		if l.Path != "" {
			out = append(out, l.Path)
		}
	}
	if len(out) == 0 && tc.Title != "" {
		out = append(out, tc.Title)
	}
	return out
}

func nowUTC() time.Time { return time.Now().UTC() }

func permissionSubject(tc toolCallUpdate) string {
	for _, l := range tc.Locations {
		if l.Path != "" {
			return l.Path
		}
	}
	for _, c := range tc.Content {
		if c.Content.Text != "" {
			return core.ClipBytes(c.Content.Text, 200)
		}
	}
	return tc.Title
}

// hostFor finds the live host a permission question belongs to.
func (r *Runtime) hostFor(acpSession string) (core.Host, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for copherID, sid := range r.sessions {
		if sid != acpSession {
			continue
		}
		if fn, ok := hosts.Load(copherID); ok {
			return fn.(core.Host), true
		}
	}
	return nil, false
}
