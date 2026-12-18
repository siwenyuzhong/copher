package session_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
)

// echoRunner answers a prompt with a tool call and a sentence, so a subagent has
// both an action trail and streamed text to observe.
type echoRunner struct {
	mu   sync.Mutex
	seen []string
}

func (r *echoRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.mu.Lock()
	r.seen = append(r.seen, p.Text)
	r.mu.Unlock()

	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: id.New("prt"), Type: core.PartTool, State: core.StateDone,
				Tool: &core.ToolPart{CallID: id.New("call"), Name: "read",
					RawInput: `{"path":"main.go"}`, State: core.StateDone}},
			{ID: id.New("prt"), Type: core.PartText, Text: ""},
		},
	}
	h.AppendMessage(msg)
	text := "子答案：" + p.Text
	for i := 0; i < len(text); i += 6 {
		end := i + 6
		if end > len(text) {
			end = len(text)
		}
		h.Delta(msg.ID, msg.Parts[1].ID, "text", text[i:end])
		time.Sleep(2 * time.Millisecond)
	}
	msg.Parts[1].Text = text
	h.UpdateMessage(msg)
	return nil
}

func (r *echoRunner) prompts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

// spawnEnv is a manager whose runner is the echo one, with the given depth budget
// installed on the build agent.
func spawnEnv(t *testing.T, depth int) (*env, *echoRunner) {
	t.Helper()
	e := newEnv(t)
	// Each session's own agent decides how deep it may delegate, so a chain that
	// goes two levels down needs the budget on both links.
	for _, name := range []string{"build", "general"} {
		ag := e.cfg.Agents[name]
		ag.SubagentDepth = depth
		e.cfg.Agents[name] = ag
	}
	r := &echoRunner{}
	e.mgr.SetRunner(r)
	return e, r
}

func parentSession(t *testing.T, e *env) core.Session {
	t.Helper()
	meta, err := e.mgr.Create(context.Background(), session.CreateInput{Title: "p", Agent: "build"})
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// TestSubagentDepthDefaultKeepsOneLevel is the historical behaviour: a child may
// not open a child of its own.
func TestSubagentDepthDefaultKeepsOneLevel(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	parent := parentSession(t, e)

	first, err := e.mgr.Spawn(context.Background(), parent, "general", "一", core.SpawnOptions{})
	if err != nil {
		t.Fatalf("first level: %v", err)
	}
	if first.SessionID == "" {
		t.Fatal("no child session")
	}
	child := e.mgr // the child session, looked up by id
	meta, err := child.Get(context.Background(), first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Meta().Depth != 1 {
		t.Fatalf("child depth = %d, want 1", meta.Meta().Depth)
	}
	if _, err := e.mgr.Spawn(context.Background(), meta.Meta(), "general", "二", core.SpawnOptions{}); err == nil {
		t.Fatal("expected the depth limit to refuse a grandchild")
	} else if !strings.Contains(err.Error(), "depth limit") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

// TestFreshLineCannotRecurseWithoutEnd is the guard on the failure this ceiling
// exists for: a background skill that hands itself the same @. Each line restarts
// the budget, so before a hard ceiling applied to fresh lines too, nothing stopped
// the chain — one afternoon produced a thousand child sessions 80 levels deep,
// each carrying a copy of the skill body, 4 GB in one database.
func TestFreshLineCannotRecurseWithoutEnd(t *testing.T) {
	// An unlimited budget removes the ordinary guard entirely: only the hard
	// nesting ceiling is left, which is exactly the case under test.
	e, _ := spawnEnv(t, -1)
	parent := parentSession(t, e)

	cur := parent
	for i := 0; i <= 40; i++ {
		res, err := e.mgr.Spawn(context.Background(), cur, "general", "下一条", core.SpawnOptions{FreshLine: true})
		if err != nil {
			if !strings.Contains(err.Error(), "depth limit") {
				t.Fatalf("level %d: unhelpful error: %v", i, err)
			}
			// Held, and held early: a self-spawning skill must stop within a
			// handful of levels, not eighty.
			if i > 10 {
				t.Fatalf("chain reached depth %d before the ceiling held", i)
			}
			return
		}
		act, err := e.mgr.Get(context.Background(), res.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		cur = act.Meta()
	}
	t.Fatal("fresh lines kept spawning without end")
}

// TestSubagentDepthIsConfigurable is the point of the setting: a deeper budget
// lets a child delegate, and the grandchild still counts from the root.
func TestSubagentDepthIsConfigurable(t *testing.T) {
	e, r := spawnEnv(t, 2)
	parent := parentSession(t, e)

	first, err := e.mgr.Spawn(context.Background(), parent, "general", "一", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(context.Background(), first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.mgr.Spawn(context.Background(), a.Meta(), "general", "二", core.SpawnOptions{})
	if err != nil {
		t.Fatalf("depth 2 should allow a grandchild: %v", err)
	}
	g, err := e.mgr.Get(context.Background(), second.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Meta().Depth != 2 {
		t.Fatalf("grandchild depth = %d, want 2", g.Meta().Depth)
	}
	if _, err := e.mgr.Spawn(context.Background(), g.Meta(), "general", "三", core.SpawnOptions{}); err == nil {
		t.Fatal("budget of 2 must stop at the grandchild")
	}
	for _, p := range r.prompts() {
		if p == "" {
			t.Fatal("an empty prompt reached the runner")
		}
	}
}

// A background line (a background skill watching work elsewhere) must not
// inherit a caller's spent depth budget. The caller here is already at depth 1
// with a budget of 1, so an ordinary spawn is refused; FreshLine restarts the
// budget and the child may run.
//
// What it does not restart is the depth itself: the child is stamped one level
// below its caller. Resetting that to 0 is what let a skill that spawns itself
// descend without end, so the level count stays honest while the budget is the
// caller's to spend.
func TestSpawnFreshLineIgnoresCallerDepth(t *testing.T) {
	e, _ := spawnEnv(t, 1)
	parent := parentSession(t, e)
	// Put the caller one level down with its budget spent.
	first, err := e.mgr.Spawn(context.Background(), parent, "general", "一", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	act, err := e.mgr.Get(context.Background(), first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	// The normal path is refused, proving the budget really is spent.
	if _, err := e.mgr.Spawn(context.Background(), act.Meta(), "general", "二", core.SpawnOptions{}); err == nil {
		t.Fatal("expected the ordinary spawn to hit the depth limit")
	}
	// The fresh line is not.
	fresh, err := e.mgr.Spawn(context.Background(), act.Meta(), "general", "二", core.SpawnOptions{FreshLine: true})
	if err != nil {
		t.Fatalf("a fresh line must not inherit the caller's depth: %v", err)
	}
	child, err := e.mgr.Get(context.Background(), fresh.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	// The budget restarted; the nesting did not. A fresh line is one level below
	// the caller it was spawned from, whatever budget it was handed.
	if want := act.Meta().Depth + 1; child.Meta().Depth != want {
		t.Fatalf("fresh line depth = %d, want %d", child.Meta().Depth, want)
	}
	if child.Meta().ParentID != act.Meta().ID {
		t.Fatalf("fresh line must still record its caller as parent: %q", child.Meta().ParentID)
	}
}

// TestSpawnStreamsProgressWithoutTouchingHistory asserts the bridge's contract: the
// parent sees the child's tokens, and the parent's own history does not grow.
func TestSpawnStreamsProgressWithoutTouchingHistory(t *testing.T) {
	e, _ := spawnEnv(t, 1)
	parent := parentSession(t, e)
	act, err := e.mgr.Get(context.Background(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(act.Messages())

	var mu sync.Mutex
	var got []core.SubagentDelta
	opts := core.SpawnOptions{
		RootCallID: "call_root",
		OnDelta:    func(d core.SubagentDelta) { mu.Lock(); got = append(got, d); mu.Unlock() },
	}
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "看图", opts)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 {
		t.Fatal("no progress was forwarded")
	}
	finished := false
	for _, d := range got {
		if d.RootCallID != "call_root" {
			t.Fatalf("delta lost its call id: %+v", d)
		}
		if d.SessionID != res.SessionID {
			t.Fatalf("delta tagged with %q, want the child %q", d.SessionID, res.SessionID)
		}
		if d.Agent != "general" {
			t.Fatalf("delta agent = %q", d.Agent)
		}
		// The child's last delta must announce it finished; without this the parent's
		// live feed keeps spinning after the delegate already answered.
		if d.Kind == "state" {
			if p, _ := d.Payload.(map[string]any); p["state"] == "done" {
				finished = true
			}
		}
	}
	if !finished {
		t.Fatal("no terminal state=done was forwarded for the finished child")
	}
	if !strings.Contains(res.Text, "看图") {
		t.Fatalf("result text = %q", res.Text)
	}
	if len(res.Trail) != 1 || !strings.Contains(res.Trail[0], "read") {
		t.Fatalf("trail = %#v, want the child's read call", res.Trail)
	}
	if after := len(act.Messages()); after != before {
		t.Fatalf("the parent grew %d message(s); progress must stay ephemeral", after-before)
	}
}

// TestSpawnAllRunsEveryTask is the fan-out: one call, several children, each
// answer in its own slot and in the caller's order.
func TestSpawnAllRunsEveryTask(t *testing.T) {
	e, r := spawnEnv(t, 1)
	parent := parentSession(t, e)
	out := e.mgr.SpawnAll(context.Background(), parent, []core.SubagentTask{
		{Agent: "general", Prompt: "甲"},
		{Agent: "general", Prompt: "乙"},
		{Agent: "general", Prompt: "丙"},
	}, core.SpawnOptions{RootCallID: "call_fan"}, 3)
	if len(out) != 3 {
		t.Fatalf("%d outcomes", len(out))
	}
	for i, o := range out {
		if o.Err != "" {
			t.Fatalf("task %d failed: %s", i, o.Err)
		}
		if !strings.Contains(o.Result.Text, o.Task.Prompt) {
			t.Fatalf("task %d answered %q", i, o.Result.Text)
		}
		if o.Result.SessionID == "" {
			t.Fatalf("task %d has no session", i)
		}
	}
	seen := strings.Join(r.prompts(), "|")
	for _, want := range []string{"甲", "乙", "丙"} {
		if !strings.Contains(seen, want) {
			t.Fatalf("%s never reached the runner (%s)", want, seen)
		}
	}
	if len(out[0].Result.SessionID) == len(out[1].Result.SessionID) &&
		out[0].Result.SessionID == out[1].Result.SessionID {
		t.Fatal("two tasks share a child session")
	}
}

// TestSpawnDepthSurvivesARestart: the budget is read from the stored session, so a
// resumed child cannot gain nesting the restart did not grant.
func TestSpawnDepthSurvivesARestart(t *testing.T) {
	e, _ := spawnEnv(t, 1)
	parent := parentSession(t, e)
	first, err := e.mgr.Spawn(context.Background(), parent, "general", "一", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := e.st.GetSession(context.Background(), first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Depth != 1 {
		t.Fatalf("persisted depth = %d, want 1", stored.Depth)
	}
}

// A child runs under the decision the person already made about the conversation that
// delegated to it. Left in default mode, its first write would ask a question in a run
// that has no one to answer it, and the delegated work would land nowhere.
func TestSubagentInheritsTheCallersPermissionMode(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Mode: core.ModeAccept,
	})
	if err != nil {
		t.Fatal(err)
	}
	if parent.Mode != core.ModeAccept {
		t.Fatalf("the fixture parent is in %q", parent.Mode)
	}
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "go", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Mode; got != core.ModeAccept {
		t.Fatalf("the child ran in %q, not the caller's %q", got, core.ModeAccept)
	}
}

// The same chain, for the model. A subagent that inherits nothing falls through to the
// configuration's default model, and on a machine whose config names no `model` that
// default is the offline `fake/echo` — which answers by echoing the brief and calls no
// model at all. So a reviewer spawned from a real turn can come back having read nothing,
// and the gate it was supposed to be cannot tell: the child's answer still arrives. This
// is what a real-model quest run found, twice, on a machine with two live providers.
func TestSubagentInheritsTheCallersModel(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	fake := e.cfg.Providers["fake"]
	fake.Models = append(fake.Models, config.ModelConfig{ID: "realish", Name: "The one a person picked", Context: 128000, Output: 8192})
	e.cfg.Providers["fake"] = fake
	picked := "fake/realish"
	if picked == e.cfg.Model {
		t.Fatalf("the fixture needs a model the default is not: %q", picked)
	}

	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Model: picked,
	})
	if err != nil {
		t.Fatal(err)
	}
	if parent.Model != picked {
		t.Fatalf("the fixture parent is on %q", parent.Model)
	}
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "go", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Model; got != picked {
		t.Fatalf("the child ran on %q, want the caller's %q (the configuration default is %q)", got, picked, e.cfg.Model)
	}

	// An agent whose configuration authored a model still outranks the caller: that pin
	// is a decision somebody made on purpose, exactly as SetAgent honours it.
	general := e.cfg.Agents["general"]
	general.Model = e.cfg.Model
	e.cfg.Agents["general"] = general
	pinned, err := e.mgr.Spawn(context.Background(), parent, "general", "go", core.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.mgr.Get(context.Background(), pinned.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Meta().Model; got != e.cfg.Model {
		t.Fatalf("the agent's own pin did not win over the caller: %q", got)
	}
}
