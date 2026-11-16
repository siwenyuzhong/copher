package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
)

// fakeJobs is the scheduler a unit test needs: it keeps what it was handed, applies
// the same two rules the real one is judged on (a bad cron and an empty prompt are
// refused, and every stored job comes back enabled with a next firing), and counts
// nothing else.
type fakeJobs struct {
	byID    map[string]core.Job
	order   []string
	created []core.Job
}

func newFakeJobs() *fakeJobs {
	return &fakeJobs{byID: map[string]core.Job{}}
}

func (f *fakeJobs) Create(_ context.Context, j core.Job, now time.Time) (core.Job, error) {
	if len(strings.Fields(j.Cron)) != 5 {
		return core.Job{}, fmt.Errorf("cron needs 5 fields, got %q", j.Cron)
	}
	if strings.TrimSpace(j.Prompt) == "" {
		return core.Job{}, fmt.Errorf("a job needs a prompt")
	}
	if j.ID == "" {
		j.ID = fmt.Sprintf("job_%d", len(f.order)+1)
	}
	j.Enabled = true
	j.CreatedAt = now
	j.NextRun = now.Add(time.Hour)
	f.byID[j.ID] = j
	f.order = append(f.order, j.ID)
	f.created = append(f.created, j)
	return j, nil
}

func (f *fakeJobs) List(context.Context, string) ([]core.Job, error) {
	var out []core.Job
	for _, id := range f.order {
		out = append(out, f.byID[id])
	}
	return out, nil
}

func (f *fakeJobs) Update(_ context.Context, jid, cron, prompt string, enabled *bool) (core.Job, error) {
	j, ok := f.byID[jid]
	if !ok {
		return core.Job{}, fmt.Errorf("no job %s", jid)
	}
	if cron != "" {
		if len(strings.Fields(cron)) != 5 {
			return core.Job{}, fmt.Errorf("cron needs 5 fields, got %q", cron)
		}
		j.Cron = cron
	}
	if prompt != "" {
		j.Prompt = prompt
	}
	if enabled != nil {
		j.Enabled = *enabled
	}
	f.byID[jid] = j
	return j, nil
}

func (f *fakeJobs) Delete(_ context.Context, jid string) error {
	if _, ok := f.byID[jid]; !ok {
		return fmt.Errorf("no job %s", jid)
	}
	delete(f.byID, jid)
	for i, id := range f.order {
		if id == jid {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	return nil
}

func jobCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return (Job{}).Execute(context.Background(), env, raw)
}

// enabledEnv is the shape a session's tools run in: a scheduler, jobs switched on in
// config, and the conversation's own agent, mode and model to inherit.
func enabledEnv() (*Env, *fakeJobs, *[]string) {
	var events []string
	env := &Env{
		Workdir: "/repo/app",
		Config:  &config.Config{Jobs: config.Jobs{Enabled: true}, Project: "proj-x"},
		Agent:   "build",
		Mode:    "acceptEdits",
		Model:   "anthropic/claude",
		Jobs:    newFakeJobs(),
		Notify:  func(typ string, data any) { events = append(events, typ) },
	}
	return env, env.Jobs.(*fakeJobs), &events
}

func TestJobCreateInheritsTheConversation(t *testing.T) {
	env, store, events := enabledEnv()
	res, err := jobCall(t, env, map[string]any{"action": "create", "cron": "0 9 * * *", "prompt": "汇总昨天的构建失败"})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.created) != 1 {
		t.Fatalf("created %d jobs, want 1", len(store.created))
	}
	j := store.created[0]
	// A job that fell back to the config default would run on a model nobody in this
	// conversation chose, which is the whole bug this inheritance is here for.
	if j.Agent != "build" || j.Mode != "acceptEdits" || j.Model != "anthropic/claude" {
		t.Errorf("job inherited %+v", j)
	}
	if j.Workdir != "/repo/app" || j.ProjectID != "proj-x" {
		t.Errorf("job landed in %q tenant %q, want the session's own directory and project", j.Workdir, j.ProjectID)
	}
	if !strings.Contains(res.Output, "0 9 * * *") || !strings.Contains(res.Output, "job_1") {
		t.Errorf("output does not report the schedule and its id: %s", res.Output)
	}
	// The page only refetches because this was shouted at the client.
	if len(*events) != 1 || (*events)[0] != EvJobUpdated {
		t.Errorf("events = %v, want one %s", *events, EvJobUpdated)
	}
}

func TestJobGuards(t *testing.T) {
	env, store, events := enabledEnv()

	if _, err := jobCall(t, env, map[string]any{"action": "create", "cron": "0 9 * * *", "prompt": "  "}); err == nil {
		t.Error("a blank prompt was accepted")
	}
	if _, err := jobCall(t, env, map[string]any{"action": "create", "cron": "every morning", "prompt": "x"}); err == nil {
		t.Error("a cron nobody can parse was accepted")
	}
	if _, err := jobCall(t, env, map[string]any{"action": "delete", "jobId": "job_missing"}); err == nil {
		t.Error("an unknown jobId was deleted without a word")
	}
	if len(store.order) != 0 {
		t.Fatalf("a refused call still stored a job: %v", store.order)
	}
	if len(*events) != 0 {
		t.Fatalf("a refused call shouted at the client: %v", *events)
	}

	// Switched off in config is the one state where a stored job would sit and never
	// fire, so the tool has to say so rather than report a schedule.
	off := &config.Config{}
	off.Jobs.Enabled = false
	env.Config = off
	if _, err := jobCall(t, env, map[string]any{"action": "create", "cron": "0 9 * * *", "prompt": "x"}); err == nil ||
		!strings.Contains(err.Error(), "jobs.enabled") {
		t.Errorf("disabled scheduler did not explain the switch: %v", err)
	}

	noScheduler := &Env{Config: &config.Config{Jobs: config.Jobs{Enabled: true}}}
	if _, err := (Job{}).Execute(context.Background(), noScheduler, json.RawMessage(`{"action":"list"}`)); err == nil {
		t.Error("a runtime with no scheduler reported a list")
	}
}

func TestJobUpdateAndDelete(t *testing.T) {
	env, store, _ := enabledEnv()
	if _, err := jobCall(t, env, map[string]any{"action": "create", "cron": "0 9 * * *", "prompt": "nightly"}); err != nil {
		t.Fatal(err)
	}
	if _, err := jobCall(t, env, map[string]any{"action": "update", "jobId": "job_1", "enabled": false}); err != nil {
		t.Fatal(err)
	}
	if store.byID["job_1"].Enabled {
		t.Error("update with enabled=false left the job armed")
	}
	list, err := jobCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list.Output, "paused") || !strings.Contains(list.Output, "job_1") {
		t.Errorf("list does not read back the paused job: %s", list.Output)
	}
	if _, err := jobCall(t, env, map[string]any{"action": "delete", "jobId": "job_1"}); err != nil {
		t.Fatal(err)
	}
	if len(store.order) != 0 {
		t.Errorf("the job is still there: %v", store.order)
	}
}

// The defaults ask on the three calls that change the schedule and stay quiet on a
// read, which is what keeps "看看我都有哪些定时任务" from becoming a dialog.
func TestJobAuthorizeSplitsActions(t *testing.T) {
	for action, want := range map[string]string{
		"create": "job:create",
		"list":   "job:list",
		"update": "job:update",
		"delete": "job:delete",
	} {
		raw, err := json.Marshal(map[string]any{"action": action})
		if err != nil {
			t.Fatal(err)
		}
		got, resources, err := (Job{}).Authorize(raw)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if got != "job" || len(resources) != 1 || resources[0] != want {
			t.Errorf("%s → (%q, %v), want (job, [%s])", action, got, resources, want)
		}
	}
	if _, _, err := (Job{}).Authorize(json.RawMessage(`{"action":"fire"}`)); err == nil {
		t.Error("an unknown action passed authorization")
	}

	e := policy.New(policy.Defaults(), nil)
	for action, wantAsk := range map[string]bool{"create": true, "update": true, "delete": true, "list": false} {
		if got := e.Check("job", []string{"job:" + action}); (got == policy.Ask) != wantAsk {
			t.Errorf("job:%s → %q, want ask=%v", action, got, wantAsk)
		}
	}
}
