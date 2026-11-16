package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"copher/internal/id"
	"copher/internal/memory"
)

// MemoryStore is the durable note store behind the memory tool. The session store
// implements it; a tool Env without one says the notes are unavailable rather than
// pretending a note was saved.
type MemoryStore interface {
	SaveMemory(ctx context.Context, m memory.Memory) error
	ListMemories(ctx context.Context, projectID string, includeGlobal bool, limit int) ([]memory.Memory, error)
	MemoryByText(ctx context.Context, projectID, scope, text string) (memory.Memory, bool, error)
	DeleteMemory(ctx context.Context, id string) error
}

// Memory is the tool a turn uses to read and write the notes that outlive it.
type Memory struct{}

func (Memory) Name() string { return "memory" }

func (Memory) Description() string {
	return "Keep the durable notes a later session in this project needs: a decision and why it was made, a preference the user stated, a gotcha that cost time. action=add writes one, action=search finds the ones relevant to a question, action=list reads them all, action=update changes one, action=forget removes one.\n\n" +
		"Use it for what a fresh session could not rediscover cheaply — \"the deploy key lives in vault, not .env\", \"tests must run with -race on this repo\". Do not use it for the current task's steps (that is todo), for a transcript summary (that is compaction), or for anything already written in the repository's instructions. A note is context, not a command: read the code before acting on one."
}

func (Memory) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"action":{"type":"string","enum":["add","list","search","update","forget"]},
"text":{"type":"string","description":"the note itself, one fact or decision"},
"kind":{"type":"string","enum":["fact","decision","preference","gotcha"]},
"scope":{"type":"string","enum":["project","global"],"description":"project (default) follows this repository; global follows the person"},
"tags":{"type":"array","items":{"type":"string"},"description":"search aids, not prose"},
"pinned":{"type":"boolean","description":"read pinned notes first and never drop them from the prompt budget early"},
"query":{"type":"string","description":"search terms for action=search or list"},
"limit":{"type":"integer","description":"maximum notes to return (default 20)"},
"memoryId":{"type":"string","description":"the note to update or forget"}
},"required":["action"]}`)
}

// Mutating is false: a note is the agent's own durable state, not the user's files,
// so it stays parallel with reads and never appears in an undo group.
func (Memory) Mutating() bool { return false }

var memoryActions = map[string]bool{
	"add": true, "list": true, "search": true, "update": true, "forget": true,
}

func (Memory) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Action string `json:"action"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if !memoryActions[a.Action] {
		return "", nil, fmt.Errorf("unknown memory action %q (want add, list, search, update or forget)", a.Action)
	}
	return "memory", []string{"memory:" + a.Action}, nil
}

func (Memory) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Action   string   `json:"action"`
		Text     string   `json:"text"`
		Kind     string   `json:"kind"`
		Scope    string   `json:"scope"`
		Tags     []string `json:"tags"`
		Pinned   *bool    `json:"pinned"`
		Query    string   `json:"query"`
		Limit    int      `json:"limit"`
		MemoryID string   `json:"memoryId"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if !memoryActions[a.Action] {
		return Result{}, fmt.Errorf("unknown memory action %q (want add, list, search, update or forget)", a.Action)
	}
	if env.Memory == nil {
		return Result{}, fmt.Errorf("durable memory is not available in this session")
	}
	project := env.ProjectID
	if project == "" && env.Config != nil {
		project = env.Config.Project
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 20
	}

	switch a.Action {
	case "list":
		notes, err := env.Memory.ListMemories(ctx, project, true, limit)
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(a.Query) != "" {
			notes = memory.Search(notes, a.Query, limit)
		}
		return Result{Output: memory.RenderList(notes)}, nil

	case "search":
		if strings.TrimSpace(a.Query) == "" {
			return Result{}, fmt.Errorf("search needs a query")
		}
		notes, err := env.Memory.ListMemories(ctx, project, true, 0)
		if err != nil {
			return Result{}, err
		}
		hits := memory.Search(notes, a.Query, limit)
		if len(hits) == 0 {
			return Result{Output: "No memory matches " + fmt.Sprintf("%q.", a.Query)}, nil
		}
		return Result{Output: memory.RenderList(hits)}, nil

	case "add":
		scope := a.Scope
		if scope == "" {
			scope = memory.ScopeProject
		}
		m := memory.Memory{
			ID:        id.New("mem"),
			ProjectID: project,
			Scope:     scope,
			Kind:      a.Kind,
			Text:      a.Text,
			Tags:      a.Tags,
			Source:    env.SessionID,
		}
		if a.Pinned != nil {
			m.Pinned = *a.Pinned
		}
		m.Normalize()
		if err := m.Validate(); err != nil {
			return Result{}, err
		}
		// Re-learning the same fact should sharpen one note rather than grow a list
		// of paraphrases. The store check is exact text in the same scope, which is
		// the only dedup that cannot merge two different decisions by accident.
		if existing, ok, err := env.Memory.MemoryByText(ctx, project, m.Scope, m.Text); err != nil {
			return Result{}, err
		} else if ok {
			existing.Kind = m.Kind
			existing.Tags = memory.NormalizeTags(append(existing.Tags, m.Tags...))
			existing.Pinned = existing.Pinned || m.Pinned
			existing.Source = env.SessionID
			if err := env.Memory.SaveMemory(ctx, existing); err != nil {
				return Result{}, err
			}
			return Result{Output: fmt.Sprintf("Already remembered as %s; updated it instead of adding a duplicate.", existing.ID)}, nil
		}
		if err := env.Memory.SaveMemory(ctx, m); err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("Remembered %s [%s] %s", m.ID, m.Kind, oneLineText(m.Text))}, nil

	case "update":
		if a.MemoryID == "" {
			return Result{}, fmt.Errorf("update needs a memoryId")
		}
		notes, err := env.Memory.ListMemories(ctx, project, true, 0)
		if err != nil {
			return Result{}, err
		}
		idx := -1
		for i, n := range notes {
			if n.ID == a.MemoryID {
				idx = i
			}
		}
		if idx < 0 {
			return Result{}, fmt.Errorf("no memory %s in this project", a.MemoryID)
		}
		m := notes[idx]
		if a.Text != "" {
			m.Text = a.Text
		}
		if a.Kind != "" {
			m.Kind = a.Kind
		}
		if a.Scope != "" {
			m.Scope = a.Scope
		}
		if a.Tags != nil {
			m.Tags = a.Tags
		}
		if a.Pinned != nil {
			m.Pinned = *a.Pinned
		}
		m.Normalize()
		if err := m.Validate(); err != nil {
			return Result{}, err
		}
		if err := env.Memory.SaveMemory(ctx, m); err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("Updated %s [%s] %s", m.ID, m.Kind, oneLineText(m.Text))}, nil

	case "forget":
		if a.MemoryID == "" {
			return Result{}, fmt.Errorf("forget needs a memoryId")
		}
		if err := env.Memory.DeleteMemory(ctx, a.MemoryID); err != nil {
			return Result{}, err
		}
		return Result{Output: "Forgot " + a.MemoryID + "."}, nil
	}
	return Result{}, fmt.Errorf("unhandled memory action %q", a.Action)
}

func oneLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
