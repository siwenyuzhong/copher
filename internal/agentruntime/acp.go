package agentruntime

import (
	"encoding/json"
	"fmt"
	"sync"

	"copher/internal/core"
	"copher/internal/id"
)

// ACP wire types, narrowed to the fields this client reads. The protocol is
// open-ended — an agent may add fields at will — so every struct here decodes
// what it understands and ignores the rest instead of failing the frame.

// initializeResult is what the agent says it can do.
type initializeResult struct {
	ProtocolVersion   int `json:"protocolVersion"`
	AgentCapabilities struct {
		LoadSession        bool `json:"loadSession"`
		PromptCapabilities struct {
			EmbeddedContext bool `json:"embeddedContext"`
			Image           bool `json:"image"`
		} `json:"promptCapabilities"`
		SessionCapabilities map[string]json.RawMessage `json:"sessionCapabilities"`
	} `json:"agentCapabilities"`
	AgentInfo struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"agentInfo"`
	AuthMethods []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"authMethods"`
}

// newSessionResult carries the agent-side session id and the knobs it offers.
type newSessionResult struct {
	SessionID     string         `json:"sessionId"`
	ConfigOptions []configOption `json:"configOptions"`
}

// configOption is a select, a boolean or a mode the client may set. Model
// choice is one of these with category "model", which is how a copher session
// that already has a model tells the agent which one to use.
type configOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category,omitempty"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue,omitempty"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options,omitempty"`
}

// promptResult is the end of a turn: why it stopped.
type promptResult struct {
	StopReason string `json:"stopReason"`
}

// sessionUpdate is one event from the agent. It is a union discriminated by
// sessionUpdate, so the payload is decoded twice: once into this shape to learn
// the kind, and once into the kind's own struct.
type sessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	// update is the whole object; the helpers below re-decode it.
	raw json.RawMessage
}

// contentChunk is one slice of streamed assistant output.
type contentChunk struct {
	Content struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		MimeType string `json:"mimeType,omitempty"`
		Data     string `json:"data,omitempty"`
		URI      string `json:"uri,omitempty"`
	} `json:"content"`
	// MessageID and field are ACP's way of saying "this text belongs to the
	// assistant's message, streamed" versus "this is the agent thinking".
	MessageID string `json:"messageId,omitempty"`
}

// toolCallUpdate covers both a new tool call and its later state changes.
//
// The two arrive as the same shape, so presence rather than arrival decides
// what to do with a field: a frame that repeats a call's id and status is an
// update, and one that names a tool is the start.
type toolCallUpdate struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage `json:"rawOutput,omitempty"`
	Content    []struct {
		Type    string `json:"type"`
		Content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content,omitempty"`
	} `json:"content,omitempty"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations,omitempty"`
}

// permissionRequest is the agent asking whether it may do something. The
// answer is one of the option ids it offered, so a copher decision maps to a
// choice rather than to a boolean.
type permissionRequest struct {
	SessionID string         `json:"sessionId"`
	ToolCall  toolCallUpdate `json:"toolCall"`
	Options   []struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
		Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
	} `json:"options"`
}

func (o configOption) supports(value string) bool {
	for _, opt := range o.Options {
		if opt.Value == value {
			return true
		}
	}
	return false
}

// turn is the state of one prompt in flight: the assistant message being
// written, and the tool parts already published so a later update finds its
// own part instead of appending a second one.
type turn struct {
	h         core.Host
	agent     string
	model     string
	assistant *core.Message
	// mask rewrites credential-shaped text before it reaches the transcript or a
	// client. Nil masks nothing.
	mask func(string) string

	mu    sync.Mutex
	tools map[string]*core.Part
}

// assistantMessage returns the message the turn writes into, creating it on
// first use so an agent that opens with a tool call still gets a message.
func (t *turn) assistantMessage() *core.Message {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.assistant != nil {
		return t.assistant
	}
	m := &core.Message{
		ID:        idFor("msg"),
		SessionID: t.h.ID(),
		Role:      core.RoleAssistant,
		Agent:     t.agent,
		Model:     t.model,
		Parts:     []*core.Part{},
	}
	t.assistant = m
	t.h.AppendMessage(m)
	return m
}

// textPart returns a part of the given type within the message, creating one
// when it is missing. Streaming chunks land on the last part of their type so
// a long answer stays one block rather than a hundred one-word ones.
func textPart(m *core.Message, typ string) *core.Part {
	for i := len(m.Parts) - 1; i >= 0; i-- {
		if p := m.Parts[i]; p != nil && p.Type == typ {
			return p
		}
	}
	p := &core.Part{ID: idFor("prt"), Type: typ, State: core.StateRunning}
	m.Parts = append(m.Parts, p)
	return p
}

// idFor makes an id in the same shape the rest of the program uses.
func idFor(prefix string) string { return id.New(prefix) }

func fmtToolInput(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		// An argument blob that is not an object is still worth showing.
		return map[string]any{"raw": string(raw)}
	}
	return m
}

func fmtToolOutput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

var _ = fmt.Sprintf

var _ = fmt.Sprintf
