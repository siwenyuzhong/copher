package main

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"copher/internal/core"
	"copher/internal/session"
)

// A @watch-task send is answered by the process, on the spot, in parallel: it
// must never reach the model, never be dropped by the busy gate, and never
// pile up above the live turn it was sent into. These are the three failures a
// person reported — no reaction, a slow report, the record jumping to the top.
func TestInterceptInstantSkillsStripsMention(t *testing.T) {
	cases := []struct {
		in       string
		wantRest string
		wantFire bool
	}{
		{"@watch-task", "", true},
		{"帮我@watch-task看看", "帮我看看", true},
		{"@watch-task 现在进度如何", "现在进度如何", true},
		// An email whose local part is a skill id is not a mention.
		{"联系 a@watch-task.com", "联系 a@watch-task.com", false},
		// Any other skill travels to the engine untouched.
		{"@brief 一下", "@brief 一下", false},
	}
	m := appModel(t)
	m.prog = &recSink{} // swallow the fired report; this only tests the strip
	for _, c := range cases {
		rest, fired := m.interceptInstantSkills(c.in)
		if fired != c.wantFire {
			t.Errorf("interceptInstantSkills(%q) fired=%v, want %v", c.in, fired, c.wantFire)
			continue
		}
		if fired && rest != c.wantRest {
			t.Errorf("interceptInstantSkills(%q) rest=%q, want %q", c.in, rest, c.wantRest)
		}
	}
}

// A send that is nothing but @watch-task answers itself and starts no turn —
// and it works while busy, which is exactly where the old code dropped it.
func TestWatchTaskAnswersWhileBusyWithoutATurn(t *testing.T) {
	m := appModel(t)
	sink := &recSink{}
	m.prog = sink
	m.busy = true
	m.liveTrail = []turnSeg{{kind: "text", text: "正在跑的回合内容"}}
	m.turnStart = time.Now().Add(-3 * time.Second)
	before := len(m.messages)

	m.startTurn("@watch-task")

	if m.busy != true {
		t.Fatal("a watch-task send must not disturb the running turn")
	}
	if len(m.messages) != before {
		t.Fatal("an instant answer belongs under the trail, not folded into history mid-turn")
	}
	// The report comes back on its own, without the turn ever ending.
	msg := sink.awaitMsg(t, func(x tea.Msg) bool {
		wr, ok := x.(watchReportMsg)
		return ok && wr.sid == m.sid
	}, "carries a watch report for this session")
	m.Update(msg)
	if len(m.watchTail) != 2 {
		t.Fatalf("the send and its report should both sit in the expiring tail, got %d blocks", len(m.watchTail))
	}
	if !strings.Contains(m.watchTail[0].body, "任务观察（即时统计）") {
		t.Fatal("the echo of the send should be the first expiring line")
	}
	if !strings.Contains(m.watchTail[1].body, "任务健康报告") {
		t.Fatal("the report should render into the expiring tail")
	}
	// The frame itself has to put the report under the running content — that
	// is the whole "it jumped to the top" complaint.
	view := m.View()
	iRun := strings.Index(view, "正在跑的回合内容")
	iTail := strings.Index(view, "任务健康报告")
	if iRun < 0 || iTail < 0 || iRun > iTail {
		t.Fatalf("the live turn must draw above the report: run=%d tail=%d", iRun, iTail)
	}

	// Both lines are readings of one instant, so they are taken back once their
	// window passes rather than kept costing the running task its rows. Asking
	// twice must not leave two sends stacked over the work.
	for i := range m.watchTail {
		m.watchTail[i].at = time.Now().Add(-watchReportAfter - time.Second)
	}
	m.Update(watchTickMsg(time.Now()))
	if len(m.watchTail) != 0 {
		t.Fatal("an expired report should be pruned")
	}
	if got := m.View(); strings.Contains(got, "任务健康报告") || strings.Contains(got, "任务观察") {
		t.Fatal("the frame must stop drawing a report and its send once they have expired")
	}

	// turnDone takes the report back rather than folding it into history, so
	// nothing of the check survives into the record.
	m.Update(turnDoneMsg{sid: m.sid, segs: m.liveTrail})
	if got := transcriptText(m); strings.Contains(got, "任务观察（即时统计）") || strings.Contains(got, "任务健康报告") {
		t.Fatalf("a watch-task check that has been taken back must not resurface as history:\n%s", got)
	}
}

// buildWatchReport is pure reads over the live process; a parked child must
// show up as the block it is, with the id the answer has to travel to.
func TestBuildWatchReportNamesParkedChild(t *testing.T) {
	m := appModel(t)
	ctx := context.Background()
	meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
		Title: "subagent: explore", Agent: "explore", Location: m.app.Cfg.Workdir, ParentID: m.sid,
	})
	if err != nil {
		t.Fatal(err)
	}
	act, err := m.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan core.Decision, 1)
	go func() {
		d, err := act.Ask(ctx, core.PermissionCheck{
			Action: "external_directory", Resources: []string{"/home/other/.ssh"},
			Title: "access outside workspace", CallID: "call_child",
		})
		if err != nil && d == "" {
			d = core.DecisionReject
		}
		done <- d
	}()
	t.Cleanup(func() {
		for _, r := range act.PendingPermissions() {
			_ = act.ReplyPermission(r.ID, core.DecisionReject)
		}
		<-done
	})
	deadline := time.After(5 * time.Second)
	for len(act.PendingPermissions()) == 0 {
		select {
		case <-deadline:
			t.Fatal("the child never parked")
		case <-time.After(10 * time.Millisecond):
		}
	}

	md := buildWatchReport(m.app, m.sid, true, time.Now().Add(-20*time.Second))
	for _, want := range []string{"任务健康报告", meta.ID, "在等你批准", "access outside workspace", "无人查看"} {
		if !strings.Contains(ansi.Strip(md), want) {
			t.Errorf("report missing %q; got:\n%s", want, md)
		}
	}
}

// An empty session has nothing to watch, and says so rather than inventing a
// healthy table.
func TestBuildWatchReportWithoutSession(t *testing.T) {
	m := appModel(t)
	md := buildWatchReport(m.app, "", false, time.Time{})
	if !strings.Contains(md, "还没有会话") {
		t.Fatalf("a send before any session should say there is nothing to watch: %q", md)
	}
}

// A delegation, a shell, an edit and a lookup wear different backgrounds; an
// unknown tool keeps the plain bold row so it is never misfiled by colour.
func TestToolLineCategoryChips(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	// This test is about the chip's *shape*, so it pins the canvas to light —
	// the ink a dark canvas takes is the other test's business (see
	// TestToolChipInkFollowsCanvas).
	applyToolChipInk(themeChipInk("light", false))
	defer applyToolChipInk(toolChipInkLight)
	rendered := func(name string) string {
		return toolLine(&core.ToolPart{Name: name, State: core.StateDone,
			StartedAt: time.Now(), EndedAt: time.Now()}, "")
	}
	if strings.Contains(ansi.Strip(rendered("subagent")), "*") == false {
		t.Fatal("the tool name must survive the strip")
	}
	deleg := rendered("subagent")
	shell := rendered("shell")
	if !strings.Contains(deleg, "48;") {
		t.Fatalf("a delegation should wear a background chip: %q", deleg)
	}
	if !strings.Contains(shell, "48;") {
		t.Fatalf("a shell should wear a background chip: %q", shell)
	}
	if deleg == shell {
		t.Fatal("delegation and execution must not share the same colour")
	}
	// The name rides the chip in white. A hue-tinted ink was the bug: a dark blue
	// downgrades to a bright one wherever the terminal cannot carry the hex, and
	// a bright ink over a block of its own hue is the same colour twice — washed
	// to near white, it stops being the name a person is looking for.
	for _, n := range []string{"subagent", "shell", "edit", "webfetch", "todo"} {
		if r := rendered(n); !strings.Contains(r, "38;2;255;255;255") {
			t.Fatalf("%s's name is not white on its chip: %q", n, r)
		}
	}
	// And the five families are five chips: what a call belongs to is said by
	// nothing but the background.
	chips := map[string]string{}
	for _, n := range []string{"subagent", "shell", "edit", "webfetch", "todo"} {
		st, ok := toolChipStyle(n)
		if !ok {
			t.Fatalf("%s is not filed under a family", n)
		}
		c := st.Render("X")
		if other, dup := chips[c]; dup {
			t.Fatalf("%s and %s share one chip colour", other, n)
		}
		chips[c] = n
	}
	unknown := rendered("brand_new_tool")
	if strings.Contains(unknown, "48;") {
		t.Fatalf("an unknown tool must not be filed under a guessed colour: %q", unknown)
	}
	if !strings.Contains(ansi.Strip(unknown), "* BRAND_NEW_TOOL") {
		t.Fatal("the unknown tool name still renders")
	}
}
