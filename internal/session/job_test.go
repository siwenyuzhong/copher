package session_test

import (
	"context"
	"strings"
	"testing"

	"copher/internal/core"
	"copher/internal/job"
	"copher/internal/session"
)

// TestRunJobStartsAFreshSessionWhenTheBoundOneIsGone is the self-healing rule: a job
// bound to a conversation that has since been deleted — by hand from the sidebar, or by
// the retention sweep — still runs, in a session nobody has to create again by hand.
func TestRunJobStartsAFreshSessionWhenTheBoundOneIsGone(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	ctx := context.Background()

	meta, err := e.mgr.Create(ctx, session.CreateInput{Title: "bound", Agent: "build"})
	if err != nil {
		t.Fatal(err)
	}
	j := core.Job{ID: "job_1", Cron: "0 9 * * *", Prompt: "standup", SessionID: meta.ID, Agent: "build"}

	sid, out, err := e.mgr.RunJob(ctx, j)
	if err != nil {
		t.Fatalf("firing into the bound session: %v", err)
	}
	if sid != meta.ID {
		t.Fatalf("firing moved off its bound session: %q, want %q", sid, meta.ID)
	}

	if err := e.mgr.Delete(ctx, meta.ID); err != nil {
		t.Fatalf("deleting the bound session: %v", err)
	}

	sid2, out2, err := e.mgr.RunJob(ctx, j)
	if err != nil {
		t.Fatalf("firing after the bound session was deleted: %v", err)
	}
	if sid2 == "" || sid2 == meta.ID {
		t.Fatalf("no fresh session for a job whose session is gone: %q", sid2)
	}
	// The replacement has to be a conversation that actually ran the prompt, not an
	// empty shell the job then binds to forever.
	if out2 == "" || out2 != out {
		t.Fatalf("the fresh session did not run the prompt: %q vs %q", out2, out)
	}
	act, err := e.mgr.Get(ctx, sid2)
	if err != nil {
		t.Fatalf("reading the fresh session back: %v", err)
	}
	if act.Meta().Agent != "build" {
		t.Fatalf("the fresh session lost the job's agent: %q", act.Meta().Agent)
	}
}

// TestRunJobFilesItsFreshSessionUnderScheduledJobs is the grouping rule: a job that
// starts its own conversation files it under 定时任务 in history, mirroring the way a
// wake task lands under 唤醒模式. The title is written up front so the row is
// readable before the model has had a chance to name it. A bound session keeps its
// own grouping; only a conversation the firing starts is filed here.
func TestRunJobFilesItsFreshSessionUnderScheduledJobs(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	ctx := context.Background()

	sid, _, err := e.mgr.RunJob(ctx, core.Job{ID: "job_group", Cron: "0 9 * * *", Prompt: "standup"})
	if err != nil {
		t.Fatalf("firing a job that starts its own session: %v", err)
	}
	act, err := e.mgr.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	meta := act.Meta()
	if meta.GroupID != job.SessionGroupID {
		t.Fatalf("fresh job session group = %q, want %q", meta.GroupID, job.SessionGroupID)
	}
	if !strings.HasPrefix(meta.Title, "[定时任务]") {
		t.Fatalf("fresh job session title = %q, want the job prefix", meta.Title)
	}
}

// TestRunJobCarriesTheModelsChosenForIt covers both halves of a job's model: a firing
// that starts its own session gets it from the job, and a firing that continues someone
// else's conversation switches that conversation over, the way agent and mode already do.
func TestRunJobCarriesTheModelsChosenForIt(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	ctx := context.Background()
	const want = "fake/echo"

	fresh := core.Job{ID: "job_fresh", Cron: "0 9 * * *", Prompt: "standup", Model: want}
	sid, _, err := e.mgr.RunJob(ctx, fresh)
	if err != nil {
		t.Fatalf("firing a job that names a model: %v", err)
	}
	act, err := e.mgr.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Model != want {
		t.Fatalf("a fresh job session took %q, want the job's %q", act.Meta().Model, want)
	}

	bound, err := e.mgr.Create(ctx, session.CreateInput{Title: "already named", Model: "other/model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.mgr.RunJob(ctx, core.Job{ID: "job_bound", Cron: "0 9 * * *", Prompt: "standup",
		SessionID: bound.ID, Model: want}); err != nil {
		t.Fatalf("firing into a bound session: %v", err)
	}
	act, err = e.mgr.Get(ctx, bound.ID)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Model != want {
		t.Fatalf("the bound session kept %q instead of the job's %q", act.Meta().Model, want)
	}

	// A job that names no model says nothing about the conversation it runs in.
	quiet, err := e.mgr.Create(ctx, session.CreateInput{Title: "keep mine", Model: "other/model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.mgr.RunJob(ctx, core.Job{ID: "job_quiet", Cron: "0 9 * * *", Prompt: "standup",
		SessionID: quiet.ID}); err != nil {
		t.Fatalf("firing a job with no model: %v", err)
	}
	act, err = e.mgr.Get(ctx, quiet.ID)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Model != "other/model" {
		t.Fatalf("a job with no model overwrote the session's own: %q", act.Meta().Model)
	}
}
