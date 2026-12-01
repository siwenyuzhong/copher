package session

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"copher/internal/core"
)

// InterruptedNote is what an unfinished call says when the process died while it
// was in flight. The wording is load-bearing: an empty output and this sentence are
// different facts, and only one of them tells the reader that nobody chose to stop.
const InterruptedNote = "interrupted: the process ended while this turn was running"

// reconcileAfterLoad is everything a restarted process owes the record before this
// session answers to anyone: close the turn that was cut short, and take back the
// prompts that were waiting behind it. It returns how many came back.
func (a *Actor) reconcileAfterLoad() int {
	a.reconcileTurn()
	return a.restoreInbox()
}

// reconcileTurn closes the turn a killed process left open.
//
// A run that was mid-flight when the process died is still recorded as running: the
// session says so, the tool part says so, and the assistant message has no completion
// time. Nothing will ever come back to finish them, so reopening the session used to
// raise a spinner no client could dismiss — the worst thing a store that advertises
// recovery can do is pretend work is still happening.
//
// The leftovers are closed here and the reason is written into the transcript rather
// than left to be inferred from an absence. It runs on load, before any prompt can be
// accepted, so a recovered session is honest from its first event.
func (a *Actor) reconcileTurn() {
	a.mu.Lock()
	openStatus := a.meta.Status == core.StatusRunning || a.meta.Status == core.StatusWaiting
	var changed []*core.Message
	steps := 0
	for _, m := range a.messages {
		if m == nil {
			continue
		}
		touched := false
		for _, p := range m.Parts {
			if p == nil {
				continue
			}
			open := p.State == core.StateStreaming || p.State == core.StateRunning
			tp := p.Tool
			// Queued belongs here as much as running does: a call that was waiting its
			// wave when the process died would otherwise keep a "待执行" row forever, and
			// a state nobody is left to advance is not a queue, it is a lie.
			if tp != nil && (tp.State == core.StateRunning || tp.State == core.StateStreaming || tp.State == core.StateQueued) {
				// Tool parts track their own state; the wrapper is often left empty.
				open = true
			}
			if !open {
				continue
			}
			p.State = core.StateError
			steps++
			touched = true
			// A tool call that never returned has a record of its own to close, and
			// that record is where a reader looks for why the output is empty.
			if tp != nil {
				tp.State = core.StateError
				if tp.Error == "" {
					tp.Error = InterruptedNote
				}
				if tp.EndedAt.IsZero() {
					tp.EndedAt = time.Now().UTC()
				}
			}
			// A text part cut off mid-stream carries no error field of its own: the
			// message below says it.
		}
		// Only an assistant message can be a turn that ended without finishing; a
		// user message never gets a completion time in the first place.
		if touched && m.Role == core.RoleAssistant && m.CompletedAt.IsZero() {
			m.CompletedAt = time.Now().UTC()
			if m.Error == "" {
				m.Error = InterruptedNote
			}
		}
		if touched {
			changed = append(changed, m.Clone())
		}
	}
	if openStatus {
		a.meta.Status = core.StatusIdle
		a.meta.LastTurnOutcome = core.TurnOutcomeFailed
		a.meta.UpdatedAt = time.Now().UTC()
		a.meta.Revision++
	}
	snap := a.meta
	a.mu.Unlock()

	if !openStatus && len(changed) == 0 {
		return
	}
	// Every durable write happens outside the lock, in the order a client reading the
	// event log would expect: the messages that were left open, then the session that
	// is now idle, then a notice explaining what the reader is looking at.
	for _, m := range changed {
		a.Save(core.EvMessageUpdated, m)
	}
	if openStatus {
		a.Save(core.EvSessionUpdated, snap)
	}
	// A task frozen at in_progress is the same lie as a message frozen at
	// running: no process will come back to mark it done, and a client that
	// draws that state as a spinner will spin forever next to the notice that
	// says the turn ended. The step goes back to pending — unfinished work,
	// nothing in flight — and the session's todo list reads honest again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 15*time.Second)
	defer cancel()
	tasks, _ := a.mgr.store.ListTasks(ctx, a.id)
	stalled := 0
	for _, t := range tasks {
		if t.Status != core.TaskDoing {
			continue
		}
		t.Status = core.TaskPending
		t.UpdatedAt = time.Now().UTC()
		if err := a.mgr.store.SaveTask(ctx, t); err != nil {
			continue
		}
		stalled++
		a.publish(core.EvTaskUpdated, map[string]any{"sessionID": a.id, "task": t}, true)
	}
	notice := InterruptedNote + " — the session was marked idle again."
	if steps > 0 || stalled > 0 {
		notice = fmt.Sprintf("%s — %d unfinished step(s) across %d message(s) were closed",
			InterruptedNote, steps, len(changed))
		if stalled > 0 {
			notice += fmt.Sprintf(" and %d in-flight task(s) went back to pending", stalled)
		}
		notice += ". Files a killed turn had already written stay as they are; /undo takes back the last edit turn."
	}
	a.publish(core.EvNotice, map[string]any{
		"sessionID": a.id,
		"level":     "warn",
		"text":      notice,
	}, true)
	if a.mgr.log != nil {
		a.mgr.log.Warn("recovered a session left mid-turn",
			"session", a.id, "messages", len(changed), "steps", steps, "statusWasOpen", openStatus)
	}
}

// restoreInbox puts the waiting queue back.
//
// A prompt that arrived while a turn was running was held in memory and written to
// the log as a record of the fact. When the process died, the memory went with it:
// the user had pressed enter, the server had accepted, and the text was gone from
// every place a later reader could find it. The bookkeeping is read back here, in the
// order it was written, and whatever was never handed to a run is waiting again.
//
// Retention prunes the log, so a queue older than the window is simply shorter than
// it was; nothing here invents a prompt the store no longer holds.
func (a *Actor) restoreInbox() int {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 15*time.Second)
	defer cancel()
	events, err := a.mgr.store.InboxEvents(ctx, a.id)
	if err != nil {
		if a.mgr.log != nil {
			a.mgr.log.Warn("inbox: the waiting queue could not be read back", "session", a.id, "err", err)
		}
		return 0
	}
	if len(events) == 0 {
		return 0
	}
	live := map[string]core.Prompt{}
	var order []string
	drop := func(promptID string) {
		if _, ok := live[promptID]; !ok {
			return
		}
		delete(live, promptID)
		for i, o := range order {
			if o == promptID {
				order = append(order[:i], order[i+1:]...)
				break
			}
		}
	}
	for _, ev := range events {
		data, _ := ev.Data.(map[string]any)
		if data == nil {
			continue
		}
		if ev.Type == core.EvInboxInjected {
			// A steer folded into the running turn has its text in the transcript by
			// now, so it waits for nothing. The turn it was folded into is the one
			// reconcileTurn just closed, which is why this has to be said in the log.
			// One step can read several prompts, so this record names them in the
			// plural and carries no single id of its own.
			ids, _ := data["promptIDs"].([]any)
			for _, raw := range ids {
				if promptID, ok := raw.(string); ok {
					drop(promptID)
				}
			}
			continue
		}
		promptID, _ := data["promptID"].(string)
		if promptID == "" {
			continue
		}
		switch ev.Type {
		case core.EvInboxEnqueued, core.EvInboxSteered:
			// A cancellation is written with the type it replaced, so it is told
			// apart by its payload rather than by a record of its own.
			if cancelled, _ := data["cancelled"].(bool); cancelled {
				drop(promptID)
				continue
			}
			p := decodePrompt(data["prompt"])
			if p.Text == "" && len(p.Attachments) == 0 {
				// A record from before the queue carried its text states that an id
				// was queued. That is not something this process can run again.
				continue
			}
			p.ID = promptID
			if _, seen := live[promptID]; seen {
				continue
			}
			live[promptID] = p
			order = append(order, promptID)
		case core.EvInboxConsumed:
			drop(promptID)
		}
	}
	if len(order) == 0 {
		return 0
	}
	restored := 0
	a.mu.Lock()
	if !a.closed {
		for _, promptID := range order {
			// An id this actor already holds needs no second copy: a client that
			// re-sent it after reconnecting would otherwise be queued twice.
			if _, dup := a.seen[promptID]; dup {
				continue
			}
			a.markSeenLocked(promptID)
			a.inbox = append(a.inbox, live[promptID])
			// Counted like a prompt that was just accepted, because from here it is
			// one: WaitIdle and the busy guards read this number, not the list.
			a.queued++
			restored++
		}
		a.notifyLocked()
	}
	a.mu.Unlock()
	if restored == 0 {
		return 0
	}
	a.publish(core.EvNotice, map[string]any{
		"sessionID": a.id,
		"level":     "info",
		"text": fmt.Sprintf("%d queued prompt(s) came back from the process that ended; "+
			"they are waiting in the inbox and will run in order.", restored),
	}, true)
	if a.mgr.log != nil {
		a.mgr.log.Info("inbox: the waiting queue came back", "session", a.id, "prompts", restored)
	}
	return restored
}

// decodePrompt turns the queue's own record back into a prompt. The event payload has
// been through JSON, so this is a round trip rather than a type assertion.
func decodePrompt(raw any) core.Prompt {
	var p core.Prompt
	if raw == nil {
		return p
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return p
	}
	_ = json.Unmarshal(b, &p)
	return p
}
