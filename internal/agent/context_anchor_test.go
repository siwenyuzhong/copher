package agent

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/tool"
)

// anchorTasks is a minimal TaskStore so the prompt tests can supply a live plan
// without a database.
type anchorTasks struct{ list []core.Task }

func (f *anchorTasks) SaveTask(_ context.Context, _ core.Task) error { return nil }
func (f *anchorTasks) ListTasks(_ context.Context, _ string) ([]core.Task, error) {
	return f.list, nil
}
func (f *anchorTasks) DeleteTask(_ context.Context, _, _ string) error { return nil }

func anchorEngine(t *testing.T, tasks []core.Task) (*Engine, *fakeHost) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if tasks != nil {
		e.SetTasks(&anchorTasks{list: tasks})
	}
	h := &fakeHost{id: "s1", workdir: dir, msgs: []*core.Message{
		{ID: "u1", Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "优化：压缩后不要丢失任务与计划"}}},
		{ID: "c1", Role: core.RoleCompaction, SummaryOf: 1, Parts: []*core.Part{{Type: core.PartText, Text: "一段含糊的旧摘要"}}},
		{ID: "a1", Role: core.RoleAssistant, Parts: []*core.Part{{Type: core.PartText, Text: "好的"}}},
	}}
	return e, h
}

// The reported bug: after several compactions the model no longer knows the task
// or the plan. The anchor is rebuilt from the first user message and the live todo
// store, so it must be present even when a compaction summary already exists and
// says nothing useful.
func TestTaskAnchorSurvivesCompaction(t *testing.T) {
	e, h := anchorEngine(t, []core.Task{
		{ID: "t1", Subject: "定位根因", Status: core.TaskDone, Position: 0},
		{ID: "t2", Subject: "重新设计上下文", Status: core.TaskPending, Position: 1},
	})
	got := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read", "todo"}}, "一段含糊的旧摘要")
	for _, want := range []string{
		"<task_anchor>", "<task_objective>", "优化：压缩后不要丢失任务与计划",
		"<task_plan>", "重新设计上下文", "1/2 done", "Next: 重新设计上下文",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("post-compaction prompt missing %q:\n%s", want, got)
		}
	}
	// The anchor must sit above the lossy summary, not be replaced by it.
	if strings.Index(got, "<task_anchor>") > strings.Index(got, "<conversation_summary>") {
		t.Error("the durable anchor must precede the rolling summary")
	}
	// An internal prompt (title/summary) plans no work and carries no anchor.
	internal := e.systemPrompt(h, config.Agent{Mode: "internal"}, "")
	if strings.Contains(internal, "<task_anchor>") {
		t.Errorf("internal prompt carries a task anchor:\n%s", internal)
	}
}

// A host with no todo store still gets the objective anchor; the plan half is
// simply absent rather than an error.
func TestTaskAnchorToleratesNoTaskStore(t *testing.T) {
	e, h := anchorEngine(t, nil)
	got := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")
	if !strings.Contains(got, "<task_objective>") {
		t.Errorf("objective anchor missing without a task store:\n%s", got)
	}
	if strings.Contains(got, "<task_plan>") {
		t.Errorf("a plan appeared with no task store:\n%s", got)
	}
}

func TestRenderTaskPlanStatesBlockersAndNext(t *testing.T) {
	if renderTaskPlan(nil) != "" {
		t.Fatal("an empty plan must render as nothing")
	}
	plan := renderTaskPlan([]core.Task{
		{ID: "a", Subject: "已完成", Status: core.TaskDone, Position: 0},
		{ID: "b", Subject: "进行中", Status: core.TaskDoing, Position: 1},
		{ID: "c", Subject: "被阻塞", Status: core.TaskPending, Position: 2, BlockedBy: []string{"b"}},
	})
	for _, want := range []string{"[x] 已完成 (done)", "[~] 进行中 (in_progress)", "blocked by: 进行中", "1/3 done", "Next: 进行中"} {
		if !strings.Contains(plan, want) {
			t.Errorf("plan missing %q:\n%s", want, plan)
		}
	}
	// The blocked item must not be offered as the next step.
	if strings.Contains(plan, "Next: 被阻塞") {
		t.Errorf("a blocked item was offered as next:\n%s", plan)
	}
}

// The objective is the task in hand, and a session that moved on must anchor the
// new one: replaying the first request of a long session makes a compacted turn
// resume work the user finished turns ago.
func TestTaskObjectiveIsTheNewestUserMessage(t *testing.T) {
	msgs := []*core.Message{
		{Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "第一个请求"}}},
		{Role: core.RoleAssistant, Parts: []*core.Part{{Type: core.PartText, Text: "回答"}}},
		{Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "后来的插话"}}},
	}
	if got := taskObjective(msgs); got != "后来的插话" {
		t.Fatalf("objective = %q, want the newest user message verbatim", got)
	}
	if got := sessionGoal(msgs); got != "第一个请求" {
		t.Fatalf("goal = %q, want the first user message verbatim", got)
	}
	if taskObjective(nil) != "" || sessionGoal(nil) != "" {
		t.Fatal("no messages must yield no objective and no goal")
	}
}

// Once the session has moved on and a fold pushed the old goal out of the raw
// window, the anchor carries both: the new objective as the task to work, the
// old goal as the backdrop. Without the split the model replays the old task.
func TestTaskAnchorCarriesNewObjectiveAndOriginalGoal(t *testing.T) {
	e, _ := anchorEngine(t, nil)
	h := &fakeHost{id: "s1", workdir: e.cfg.Workdir, msgs: []*core.Message{
		{ID: "u1", Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "旧任务：逆向一个 APK"}}},
		{ID: "a1", Role: core.RoleAssistant, Parts: []*core.Part{{Type: core.PartText, Text: "完成"}}},
		{ID: "c1", Role: core.RoleCompaction, SummaryOf: 2, Parts: []*core.Part{{Type: core.PartText, Text: "旧任务已完成"}}},
		{ID: "u2", Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "新任务：检查这个 lnk"}}},
	}}
	if !goalFolded(h.msgs) || objectiveFolded(h.msgs) {
		t.Fatalf("goal folded = %v, objective folded = %v: the fixture needs the old goal folded and the new one raw",
			goalFolded(h.msgs), objectiveFolded(h.msgs))
	}
	got := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "旧任务已完成")
	if !strings.Contains(got, "<session_goal>\n旧任务：逆向一个 APK\n</session_goal>") {
		t.Errorf("the original goal is missing from the anchor:\n%s", got)
	}
	// The objective is anchored on every turn now: the historical summary carries
	// past OBJECTIVE blocks that the model must not follow instead of this one.
	if !strings.Contains(got, "<task_objective>\n新任务：检查这个 lnk\n</task_objective>") {
		t.Errorf("the current objective must be anchored even while verbatim:\n%s", got)
	}

	// Both folded: the current objective is the one the plan is worked against.
	h.msgs = append(h.msgs, &core.Message{ID: "c2", Role: core.RoleCompaction, SummaryOf: 4,
		Parts: []*core.Part{{Type: core.PartText, Text: "两次折叠"}}})
	got = e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "两次折叠")
	for _, want := range []string{
		"<task_objective>\n新任务：检查这个 lnk\n</task_objective>",
		"<session_goal>\n旧任务：逆向一个 APK\n</session_goal>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("post-fold anchor missing %q:\n%s", want, got)
		}
	}
}

// The objective anchor is resident on every turn, folded or not. A past
// summarizer's OBJECTIVE / WORK STATE prose lives in <conversation_summary> and
// can drown out the verbatim request; the always-present anchor is the single
// authoritative statement of the current task. The live plan stays resident too.
func TestTaskObjectiveAnchorAlwaysResident(t *testing.T) {
	tasks := []core.Task{
		{ID: "t1", Subject: "定位根因", Status: core.TaskDone, Position: 0},
		{ID: "t2", Subject: "重新设计上下文", Status: core.TaskPending, Position: 1},
	}
	e, _ := anchorEngine(t, tasks)
	raw := &fakeHost{id: "s1", workdir: e.cfg.Workdir, msgs: []*core.Message{
		{ID: "u1", Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "优化：压缩后不要丢失任务与计划"}}},
		{ID: "a1", Role: core.RoleAssistant, Parts: []*core.Part{{Type: core.PartText, Text: "好的"}}},
	}}
	if objectiveFolded(raw.msgs) {
		t.Fatal("an objective still inside the verbatim window must not read as folded")
	}
	got := e.systemPrompt(raw, config.Agent{Mode: "primary", Tools: []string{"read", "todo"}}, "")
	if !strings.Contains(got, "<task_objective>\n优化：压缩后不要丢失任务与计划\n</task_objective>") {
		t.Errorf("the objective must be anchored even before any compaction:\n%s", got)
	}
	for _, want := range []string{"<task_anchor>", "<task_plan>", "重新设计上下文"} {
		if !strings.Contains(got, want) {
			t.Errorf("the live plan must stay resident pre-compaction, missing %q:\n%s", want, got)
		}
	}

	// Even with no plan and no fold, the objective itself is durable enough to add
	// an anchor block — that is the whole point of anchoring it on every turn.
	bare, _ := anchorEngine(t, nil)
	bareHost := &fakeHost{id: "s1", workdir: bare.cfg.Workdir, msgs: raw.msgs}
	if !strings.Contains(bare.systemPrompt(bareHost, config.Agent{Mode: "primary", Tools: []string{"read"}}, ""), "<task_objective>") {
		t.Error("the objective must be anchored even with no plan and no fold")
	}

	// After a fold the objective anchor is still present.
	_, folded := anchorEngine(t, tasks)
	if !objectiveFolded(folded.msgs) {
		t.Fatal("an objective before the verbatim start must read as folded")
	}
	if !strings.Contains(e.systemPrompt(folded, config.Agent{Mode: "primary", Tools: []string{"read", "todo"}}, "旧摘要"), "<task_objective>") {
		t.Error("the objective anchor must return once it is folded out of the raw window")
	}
}
