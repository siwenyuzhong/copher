package session

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"copher/internal/core"
	"copher/internal/job"
	"copher/internal/store"
)

// RunJob fires one scheduled prompt and returns the session it ran in plus the
// line the job list will show as its outcome. It is the scheduler's executor,
// and the scheduler runs with nobody watching, so the returned text has to be
// readable on one row: a schedule that ran for a week is read as a list of these.
//
// A job that names a session appends a turn to that conversation. A job that
// names none starts its own — once: the scheduler binds the job to that session
// after the first firing, so a recurring report stays one openable, growing
// conversation instead of a new session per tick.
func (m *Manager) RunJob(ctx context.Context, j core.Job) (string, string, error) {
	act, err := m.jobSession(ctx, j)
	if err != nil {
		return "", "", fmt.Errorf("job %s: %w", j.ID, err)
	}
	sid := act.Meta().ID
	// The job's persona is applied to someone else's conversation and left applied
	// when the turn ends: mode, agent and model are durable, broadcast session
	// properties, the same ones /mode and /agent change, so a client shows the switch
	// as it happens. Restoring them afterwards would overwrite whatever the user chose
	// while the job was running. A session this firing just created already carries
	// them, so each guard below only speaks when the two differ.
	if j.Agent != "" && j.Agent != act.Meta().Agent {
		if err := act.SetAgent(ctx, j.Agent); err != nil {
			return sid, "", fmt.Errorf("job %s: agent %q: %w", j.ID, j.Agent, err)
		}
	}
	if j.Mode != "" && j.Mode != act.Meta().Mode {
		if err := act.SetMode(ctx, j.Mode); err != nil {
			return sid, "", fmt.Errorf("job %s: mode %q: %w", j.ID, j.Mode, err)
		}
	}
	if j.Model != "" && j.Model != act.Meta().Model {
		act.SetModel(j.Model)
	}
	// A queued delivery, never a steer: a schedule must not interrupt a turn the user
	// is watching. It waits its turn instead, and WaitIdle counts the queue, so this
	// call returns when this prompt has been run rather than when the one before it ended.
	if err := m.Prompt(ctx, sid, core.Prompt{Text: j.Prompt, Delivery: "queue"}); err != nil {
		return sid, "", fmt.Errorf("job %s: %w", j.ID, err)
	}
	timeout := m.cfg.Jobs.RunTimeout
	if err := m.Wait(ctx, sid, timeout); err != nil {
		if timeout > 0 && errors.Is(err, context.DeadlineExceeded) {
			return sid, "", fmt.Errorf("job %s: session %s was still running after %s", j.ID, sid, timeout)
		}
		return sid, "", fmt.Errorf("job %s: %w", j.ID, err)
	}
	out, err := m.jobOutcome(ctx, sid)
	return sid, out, err
}

// jobSession is the conversation a firing runs in: the one the job is bound to, or a
// fresh one when the job names none.
//
// A bound session that has been deleted — by hand from the sidebar, or by the
// retention sweep — is treated as "none": the firing starts a new conversation and the
// scheduler binds the job to it, so a job cannot stay broken because someone tidied up
// a month ago. Reporting the missing session as an error instead would leave the job
// failing every tick until nobody looked at it and deleted it.
func (m *Manager) jobSession(ctx context.Context, j core.Job) (*Actor, error) {
	if j.SessionID != "" {
		act, err := m.Get(ctx, j.SessionID)
		switch {
		case err == nil:
			return act, nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, fmt.Errorf("session %s: %w", j.SessionID, err)
		}
		m.log.Info("job: its bound session is gone, starting a fresh one",
			"job", j.ID, "session", j.SessionID)
	}
	meta, err := m.Create(ctx, CreateInput{
		Agent:    j.Agent,
		Mode:     j.Mode,
		Model:    j.Model,
		Location: j.Workdir,
		// A job-made conversation is not a directory task: file it under the
		// 定时任务 section the same way wake tasks are filed under 唤醒模式. The
		// title is written up front so the row is readable even when the first
		// firing fails before the model gets to name the conversation.
		Title:   fmt.Sprintf("[定时任务] %s", core.ClipBytes(j.Prompt, 40)),
		GroupID: job.SessionGroupID,
	})
	if err != nil {
		return nil, err
	}
	return m.Get(ctx, meta.ID)
}

// jobOutcome is what the session's last assistant turn said.
func (m *Manager) jobOutcome(ctx context.Context, sid string) (string, error) {
	act, err := m.Get(ctx, sid)
	if err != nil {
		return "", err
	}
	msgs := act.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := msgs[i]
		if msg.Role != core.RoleAssistant {
			continue
		}
		if msg.Error != "" {
			return "", fmt.Errorf("session %s: the turn failed: %s", sid, msg.Error)
		}
		var out strings.Builder
		for _, p := range msg.Parts {
			if p != nil && p.Type == core.PartText {
				out.WriteString(p.Text)
			}
		}
		// The last assistant message is the answer, even when it says nothing: a turn
		// that ended on a tool call or on its step limit has no reply, and reaching
		// back for an earlier sentence would report what the model said two steps ago
		// as though it were the outcome.
		text := oneLine(out.String())
		if text == "" {
			return "ran without replying", nil
		}
		return text, nil
	}
	return "ran without replying", nil
}

// oneLine collapses a reply into what a table row can hold.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
