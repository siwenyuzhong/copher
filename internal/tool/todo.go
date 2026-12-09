package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/id"
)

// TaskStore persists the todo list. The session store implements it; a tool Env
// without one reports that the list is unavailable rather than pretending the
// step was recorded.
type TaskStore interface {
	SaveTask(ctx context.Context, t core.Task) error
	ListTasks(ctx context.Context, sessionID string) ([]core.Task, error)
	DeleteTask(ctx context.Context, sessionID, taskID string) error
}

// Todo is the session's visible work list.
type Todo struct{}

func (Todo) Name() string { return "todo" }
func (Todo) Description() string {
	return "Track the steps of the current work where the user can see them. action=create adds a step, action=update changes one, action=list reads them all back, action=delete removes one for good (a step that was recorded by mistake or duplicated). Mark a step in_progress before doing it and done as soon as it is finished. A list is a commitment to the user, not a note to yourself.\n\n" +
		"blockedBy names the step ids a step waits on. Work the steps it reports as ready, and do not mark a step done while a blocker is still open — the call is refused with the blocker named."
}
func (Todo) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"action":{"type":"string","enum":["create","update","list","delete"]},
"subject":{"type":"string","description":"one-line step, imperative"},
"description":{"type":"string","description":"what done means for this step"},
"status":{"type":"string","enum":["pending","in_progress","done","skipped"]},
"blockedBy":{"type":"array","items":{"type":"string"},"description":"step ids this step waits on"},
"taskId":{"type":"string","description":"the step to update or delete"}
},"required":["action"]}`)
}

// Mutating is false: the list is the agent's own state, not the user's files, so
// it stays parallel with reads and never appears in an undo group.
func (Todo) Mutating() bool { return false }

func (Todo) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Action string `json:"action"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if !todoActions[a.Action] {
		return "", nil, fmt.Errorf("unknown todo action %q (want create, update, list or delete)", a.Action)
	}
	return "todo", []string{"todo:" + a.Action}, nil
}

var todoActions = map[string]bool{"create": true, "update": true, "list": true, "delete": true}

func (Todo) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Action      string   `json:"action"`
		Subject     string   `json:"subject"`
		Description string   `json:"description"`
		Status      string   `json:"status"`
		BlockedBy   []string `json:"blockedBy"`
		TaskID      string   `json:"taskId"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if !todoActions[a.Action] {
		return Result{}, fmt.Errorf("unknown todo action %q (want create, update, list or delete)", a.Action)
	}
	if env.Tasks == nil {
		return Result{}, fmt.Errorf("the todo list is not available in this session")
	}
	existing, err := env.Tasks.ListTasks(ctx, env.SessionID)
	if err != nil {
		return Result{}, err
	}

	switch a.Action {
	case "list":
		return Result{Output: renderTasks(existing)}, nil
	case "create":
		if strings.TrimSpace(a.Subject) == "" {
			return Result{}, fmt.Errorf("create needs a subject")
		}
		status := a.Status
		if status == "" {
			status = core.TaskPending
		}
		if !core.TaskValid(status) {
			return Result{}, fmt.Errorf("unknown status %q", a.Status)
		}
		blockedBy := normalizeBlockers(a.BlockedBy)
		newID := id.New("tsk")
		if err := checkBlockers(newID, blockedBy, existing); err != nil {
			return Result{}, err
		}
		if err := checkNotBlocked(status, blockedBy, existing); err != nil {
			return Result{}, err
		}
		now := time.Now().UTC()
		t := core.Task{
			ID:          newID,
			SessionID:   env.SessionID,
			Subject:     strings.TrimSpace(a.Subject),
			Description: strings.TrimSpace(a.Description),
			Status:      status,
			BlockedBy:   blockedBy,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := env.Tasks.SaveTask(ctx, t); err != nil {
			return Result{}, err
		}
		// The store assigned the position, so the reply and the event carry what
		// was actually saved rather than what this call guessed.
		saved, err := env.Tasks.ListTasks(ctx, env.SessionID)
		if err != nil {
			return Result{}, err
		}
		for _, s := range saved {
			if s.ID == t.ID {
				t = s
			}
		}
		publish(env, t)
		return Result{Output: fmt.Sprintf("Added %s (%s).\n%s", t.ID, t.Status, renderTasks(saved))}, nil
	case "update":
		if a.TaskID == "" {
			return Result{}, fmt.Errorf("update needs a taskId")
		}
		idx := -1
		for i, t := range existing {
			if t.ID == a.TaskID {
				idx = i
			}
		}
		if idx < 0 {
			return Result{}, fmt.Errorf("no task %s in this session", a.TaskID)
		}
		t := existing[idx]
		if a.Subject != "" {
			t.Subject = strings.TrimSpace(a.Subject)
		}
		if a.Description != "" {
			t.Description = strings.TrimSpace(a.Description)
		}
		blockedBy := t.BlockedBy
		if a.BlockedBy != nil {
			blockedBy = normalizeBlockers(a.BlockedBy)
			if err := checkBlockers(t.ID, blockedBy, existing); err != nil {
				return Result{}, err
			}
		}
		if a.Status != "" {
			if !core.TaskValid(a.Status) {
				return Result{}, fmt.Errorf("unknown status %q", a.Status)
			}
			if err := checkNotBlocked(a.Status, blockedBy, existing); err != nil {
				return Result{}, err
			}
			t.Status = a.Status
		}
		t.BlockedBy = blockedBy
		t.UpdatedAt = time.Now().UTC()
		if err := env.Tasks.SaveTask(ctx, t); err != nil {
			return Result{}, err
		}
		publish(env, t)
		// Read the list back rather than rendering the snapshot taken before the
		// save: whether a step is blocked is a fact about the other steps' statuses,
		// and one of those is the status this call just changed.
		saved, err := env.Tasks.ListTasks(ctx, env.SessionID)
		if err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("Updated %s (%s).\n%s", t.ID, t.Status, renderTasks(saved))}, nil
	case "delete":
		if a.TaskID == "" {
			return Result{}, fmt.Errorf("delete needs a taskId")
		}
		idx := -1
		for i, t := range existing {
			if t.ID == a.TaskID {
				idx = i
			}
		}
		if idx < 0 {
			return Result{}, fmt.Errorf("no task %s in this session", a.TaskID)
		}
		gone := existing[idx]
		if err := env.Tasks.DeleteTask(ctx, env.SessionID, gone.ID); err != nil {
			return Result{}, err
		}
		// A step that waited on the deleted one would otherwise name a blocker that no
		// longer exists, and every later read would report it as still waiting. Drop the
		// reference here rather than leaving the list in a shape nothing can satisfy.
		for _, t := range existing {
			if t.ID == gone.ID {
				continue
			}
			kept := t.BlockedBy[:0]
			dropped := false
			for _, b := range t.BlockedBy {
				if b == gone.ID {
					dropped = true
					continue
				}
				kept = append(kept, b)
			}
			if !dropped {
				continue
			}
			t.BlockedBy = kept
			t.UpdatedAt = time.Now().UTC()
			if err := env.Tasks.SaveTask(ctx, t); err != nil {
				return Result{}, err
			}
			publish(env, t)
		}
		publishDeleted(env, gone)
		saved, err := env.Tasks.ListTasks(ctx, env.SessionID)
		if err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("Deleted %s (%s).\n%s", gone.ID, gone.Subject, renderTasks(saved))}, nil
	}
	return Result{}, fmt.Errorf("unhandled todo action %q", a.Action)
}

// normalizeBlockers drops the blanks and the repeats: a list the model typed by
// hand gets both, and storing them would make every later read noisier.
func normalizeBlockers(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// checkBlockers rejects a dependency the list cannot honour: a step waiting on
// itself, a step waiting on something that is not there, or a ring of steps that
// would each wait on the other and so none of them could ever start.
func checkBlockers(taskID string, blockedBy []string, existing []core.Task) error {
	blockers := map[string][]string{}
	for _, t := range existing {
		blockers[t.ID] = t.BlockedBy
	}
	for _, b := range blockedBy {
		if b == taskID {
			return fmt.Errorf("task %s cannot block itself", taskID)
		}
		if _, ok := blockers[b]; !ok {
			return fmt.Errorf("no task %s in this session to block on (list the steps to see their ids)", b)
		}
	}
	blockers[taskID] = blockedBy
	// Walk what this step waits on, and what those wait on. Coming back to the
	// step means the graph has no first move.
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(cur string) bool {
		for _, b := range blockers[cur] {
			if b == taskID {
				return true
			}
			if seen[b] {
				continue
			}
			seen[b] = true
			if walk(b) {
				return true
			}
		}
		return false
	}
	if walk(taskID) {
		return fmt.Errorf("task %s would close a dependency cycle; steps in a cycle can never start", taskID)
	}
	return nil
}

// checkNotBlocked is what makes blockedBy more than a label: finishing a step
// while something it waits on is still open would report work the work is not.
func checkNotBlocked(status string, blockedBy []string, existing []core.Task) error {
	if status != core.TaskDone || len(blockedBy) == 0 {
		return nil
	}
	byID := map[string]core.Task{}
	for _, t := range existing {
		byID[t.ID] = t
	}
	var waiting []string
	for _, b := range blockedBy {
		t, ok := byID[b]
		if !ok {
			continue
		}
		if t.Status != core.TaskDone && t.Status != core.TaskSkipped {
			waiting = append(waiting, fmt.Sprintf("%s (%s, %s)", b, t.Status, t.Subject))
		}
	}
	if len(waiting) > 0 {
		return fmt.Errorf("cannot mark the step done: still blocked by %s", strings.Join(waiting, ", "))
	}
	return nil
}

// publish tells every client about one task. The store already holds it, so a
// client that misses the event redraws the same list on reload.
func publish(env *Env, t core.Task) {
	if env.Save == nil {
		return
	}
	// Both spellings carry the same task. "task" is what every client already
	// reads; "tasks" is the list form the turn-end settlement publishes, so the
	// two events decode the same way instead of a single-item event decoding as a
	// list on one side and an object on the other.
	env.Save(core.EvTaskUpdated, map[string]any{"sessionID": t.SessionID, "task": t, "tasks": []core.Task{t}})
}

// publishDeleted tells every client one step is gone. It has to be its own signal:
// the update event is an upsert on the client, so a step that simply stops being
// mentioned would stay on screen. `action` is the same spelling job.updated uses
// for a removal, so a client reads one convention rather than two.
func publishDeleted(env *Env, t core.Task) {
	if env.Save == nil {
		return
	}
	env.Save(core.EvTaskUpdated, map[string]any{"sessionID": t.SessionID, "action": "delete", "taskID": t.ID})
}

// renderTasks is what the model reads back: the list with its IDs, so a later
// update call does not have to guess them. A step that waits on others is
// labelled with what it waits on, because the point of the graph is telling the
// next call which step can actually be started.
func renderTasks(in []core.Task) string {
	if len(in) == 0 {
		return "The todo list is empty."
	}
	byID := map[string]core.Task{}
	for _, t := range in {
		byID[t.ID] = t
	}
	var b strings.Builder
	done := 0
	for _, t := range in {
		if t.Status == core.TaskDone {
			done++
		}
		fmt.Fprintf(&b, "%s  [%s] %s", t.ID, t.Status, t.Subject)
		if note := blockerNote(t, byID); note != "" {
			fmt.Fprintf(&b, "  (%s)", note)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%d of %d done.", done, len(in))
	return b.String()
}

// blockerNote names what still stands in the way, or says the step is ready. A
// blocker that is no longer in the list is left out rather than reported: the
// store keeps the id, and the honest answer about a dangling one is that it is gone.
func blockerNote(t core.Task, byID map[string]core.Task) string {
	if len(t.BlockedBy) == 0 || t.Status == core.TaskDone {
		return ""
	}
	var open []string
	for _, bid := range t.BlockedBy {
		blocker, ok := byID[bid]
		if !ok {
			continue
		}
		if blocker.Status == core.TaskDone || blocker.Status == core.TaskSkipped {
			continue
		}
		open = append(open, fmt.Sprintf("%s: %s", bid, blocker.Subject))
	}
	if len(open) == 0 {
		return "ready"
	}
	return "blocked by " + strings.Join(open, ", ")
}
