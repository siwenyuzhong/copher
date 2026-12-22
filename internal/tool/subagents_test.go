package tool

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
)

// The registry is what turns a fire-and-forget child into something the model can
// block on. These pin the contract the wait/list/kill ops rely on: a result is
// readable once done closes, scope keeps one conversation's children out of
// another's listing, and a full registry forgets finished history before it refuses.
func TestSubagentRegistryWaitAndOutcome(t *testing.T) {
	reg := NewSubagentRuns()
	run, err := reg.Start("ses_1", "research", "find the answer", nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.State() != "running" || run.Finished() {
		t.Fatalf("a fresh run is running, got %q", run.State())
	}
	if run.Wait(context.Background(), 20*time.Millisecond) {
		t.Fatal("Wait returned finished for a run nobody ended")
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		run.Finish("the answer", "")
	}()
	if !run.Wait(context.Background(), 2*time.Second) {
		t.Fatal("Wait missed the finish")
	}
	text, errText, killed := run.Outcome()
	if text != "the answer" || errText != "" || killed {
		t.Fatalf("outcome = %q / %q / %v", text, errText, killed)
	}
	if run.State() != "done" {
		t.Fatalf("state = %q, want done", run.State())
	}
	if got := reg.List("ses_1"); len(got) != 1 || got[0].ID != run.ID {
		t.Fatalf("List(ses_1) = %v", got)
	}
	if got := reg.List("ses_2"); len(got) != 0 {
		t.Fatalf("another session sees %d runs, want 0", len(got))
	}
	if _, err := reg.Get(run.ID); err != nil {
		t.Fatalf("Get(own id): %v", err)
	}
	if _, err := reg.Get("sa_nope"); err == nil {
		t.Fatal("Get of an unknown id must error")
	}
}

func TestSubagentRegistryKillAndFailedState(t *testing.T) {
	reg := NewSubagentRuns()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run, _ := reg.Start("ses_1", "worker", "long job", cancel)
	if !run.Kill() {
		t.Fatal("Kill of a running run reports it stopped nothing")
	}
	if ctx.Err() == nil {
		t.Fatal("Kill must cancel the child's context")
	}
	run.Finish("", "")
	if run.State() != "killed" {
		t.Fatalf("state = %q, want killed", run.State())
	}
	if run.Kill() {
		t.Fatal("Kill of a finished run must report false")
	}

	failed, _ := reg.Start("ses_1", "worker", "boom", nil)
	failed.Finish("", "it broke")
	if failed.State() != "failed" {
		t.Fatalf("state = %q, want failed", failed.State())
	}
}

func TestSubagentRegistryEvictsFinishedBeforeRefusing(t *testing.T) {
	reg := NewSubagentRuns()
	for i := 0; i < maxSubagentRuns; i++ {
		r, err := reg.Start("ses_1", "w", "p", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Finish("ok", "")
	}
	// Room is made by forgetting the oldest finished run, not by refusing.
	if _, err := reg.Start("ses_1", "w", "p", nil); err != nil {
		t.Fatalf("a registry of finished runs must evict to make room: %v", err)
	}
	if len(reg.List("ses_1")) != maxSubagentRuns {
		t.Fatalf("registry grew past its bound: %d", len(reg.List("ses_1")))
	}

	running := NewSubagentRuns()
	for i := 0; i < maxSubagentRuns; i++ {
		if _, err := running.Start("ses_1", "w", "p", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := running.Start("ses_1", "w", "p", nil); err == nil {
		t.Fatal("a registry full of running children is a real limit and must refuse")
	}
}

// The ops are exercised through Execute against a registry the test drives directly,
// so the dispatch, scope guard and rendering are covered without spawning a real
// child agent (which would need a provider).
func TestSubagentManageOps(t *testing.T) {
	reg := NewSubagentRuns()
	env := &Env{SessionID: "ses_1", Config: &config.Config{}, Subagents: reg}

	res, err := call(t, Subagent{}, env, map[string]any{"op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "(none)") {
		t.Fatalf("empty list = %q", res.Output)
	}

	run, _ := reg.Start("ses_1", "research", "find the answer", nil)
	run.Finish("the answer", "")

	res, err = call(t, Subagent{}, env, map[string]any{"op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, run.ID) || !strings.Contains(res.Output, "done") {
		t.Fatalf("list = %q", res.Output)
	}

	res, err = call(t, Subagent{}, env, map[string]any{"op": "wait", "id": run.ID, "waitMs": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "the answer") || !strings.Contains(res.Output, "done") {
		t.Fatalf("wait = %q", res.Output)
	}

	if _, err := call(t, Subagent{}, env, map[string]any{"op": "wait"}); err == nil {
		t.Error("wait without an id must error")
	}
	if _, err := call(t, Subagent{}, env, map[string]any{"op": "wait", "id": "sa_nope"}); err == nil {
		t.Error("wait on an unknown id must error")
	}

	other, _ := reg.Start("ses_2", "research", "elsewhere", nil)
	other.Finish("secret", "")
	if _, err := call(t, Subagent{}, env, map[string]any{"op": "wait", "id": other.ID}); err == nil {
		t.Error("a run from another session must not be readable")
	}

	// A running child waited on briefly reports still-running rather than blocking
	// the turn for the full default minute.
	live, _ := reg.Start("ses_1", "worker", "long job", nil)
	res, err = call(t, Subagent{}, env, map[string]any{"op": "wait", "id": live.ID, "waitMs": 30})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "still running") {
		t.Fatalf("short wait on a live run = %q", res.Output)
	}

	res, err = call(t, Subagent{}, env, map[string]any{"op": "kill", "id": live.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Killing") {
		t.Fatalf("kill = %q", res.Output)
	}
	live.Finish("", "")
	res, err = call(t, Subagent{}, env, map[string]any{"op": "wait", "id": live.ID, "waitMs": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "killed") {
		t.Fatalf("wait after kill = %q", res.Output)
	}

	env.Subagents = nil
	if _, err := call(t, Subagent{}, env, map[string]any{"op": "list"}); err == nil {
		t.Error("manage ops without a registry must error, not return empty")
	}
}
