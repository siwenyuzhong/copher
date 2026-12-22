package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// Several conversations at once is the whole feature: a turn that is still
// running when another conversation opens has to keep streaming into its own
// tab, and the context it burns has to stay its own. What follows pins the
// three things that make that true — messages that name the session they came
// from, a strip that hands each one to the tab that owns it, and a tab that
// stops painting without stopping the run.

// gateProvider answers with one line and then holds the stream open until the
// test releases it, so "a turn that is still running" is a fact a test controls
// rather than one it has to race.
type gateProvider struct {
	id      string
	text    string
	release chan struct{}
}

type gateStream struct {
	p     *gateProvider
	stage int
}

func (p *gateProvider) ID() string { return p.id }

func (p *gateProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return &gateStream{p: p}, nil
}

func (s *gateStream) Recv() (provider.Delta, error) {
	switch s.stage {
	case 0:
		s.stage++
		return provider.Delta{Kind: provider.DeltaText, Text: s.p.text}, nil
	case 1:
		s.stage++
		return provider.Delta{Kind: provider.DeltaUsage,
			Usage: &provider.Usage{Input: 4000, Output: 20}}, nil
	case 2:
		// A release that is already past lets every later stream through at
		// once: the title the session writes for itself rides the same
		// provider, and a test that let the answer through must not have to
		// let a second one through too.
		select {
		case <-s.p.release:
		case <-time.After(5 * time.Second):
			return provider.Delta{}, fmt.Errorf("the gate never opened")
		}
		s.stage++
		return provider.Delta{Kind: provider.DeltaDone}, nil
	}
	return provider.Delta{}, fmt.Errorf("the stream is over")
}

func (s *gateStream) Close() error { return nil }

// chanSink is a watcher's sink in a test: what the watchers report piles up in a
// channel the test reads at its own pace, instead of a bubbletea loop that would
// run Update on another goroutine and race every assertion below.
type chanSink struct{ ch chan tea.Msg }

func (s chanSink) Send(m tea.Msg) { s.ch <- m }

// tabApp is a strip's world: its own database, its own workdir, and the
// built-in fake provider until a test registers something of its own.
func tabApp(t *testing.T) (string, *app.App) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("COPHER_DB", filepath.Join(dir, "copher.db"))
	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Model = "fake/echo"
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return dir, a
}

// tabSession is a conversation with a title, which is what makes two tabs
// tellable apart from the strip alone.
func tabSession(t *testing.T, a *app.App, title string) string {
	t.Helper()
	meta, err := a.Sessions.Create(context.Background(), session.CreateInput{
		Agent: a.Cfg.DefaultAgent, Model: a.Cfg.Model, Title: title, Location: a.Cfg.Workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	return meta.ID
}

// liveStrip is a strip whose first tab runs a real, gated turn: the session, the
// actor, the event bus and both watchers are the ones the interface uses, so
// what reaches the strip carries the session id the production code puts on it.
func liveStrip(t *testing.T) (*tabbedModel, chan tea.Msg, *gateProvider, string) {
	t.Helper()
	dir, a := tabApp(t)
	gate := &gateProvider{id: "gate", text: "第一段回答，慢得刚好", release: make(chan struct{})}
	a.Providers.Register(gate, config.Provider{
		Type:   "fake",
		Models: []config.ModelConfig{{ID: "slow", Name: "Slow"}},
	})
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	// The sink is where the watchers report. Handing it over by hand keeps the
	// bubbletea pump out of the test: the strip below is driven one message at
	// a time, so nothing races the assertions.
	ch := make(chan tea.Msg, 512)
	r.tabs[0].m.prog = chanSink{ch}
	r.tabs[0].m.model = "gate/slow"
	r.tabs[0].m.startTurn("慢慢地回答一次")
	sid := r.tabs[0].m.sid
	if sid == "" || !r.tabs[0].m.busy {
		t.Fatalf("the turn did not take hold: sid=%q busy=%v", sid, r.tabs[0].m.busy)
	}
	pump(t, r, ch, func(msg tea.Msg) bool {
		sm, ok := msg.(streamMsg)
		return ok && sm.sid == sid && len(sm.segs) > 0
	})
	return r, ch, gate, sid
}

// pump routes messages out of a watcher's sink into the strip until one of them
// satisfies stop.
func pump(t *testing.T, r *tabbedModel, ch chan tea.Msg, stop func(tea.Msg) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		wait := time.Until(deadline)
		if wait <= 0 {
			t.Fatal("nothing arrived from the session within ten seconds")
		}
		select {
		case msg := <-ch:
			r.Update(msg)
			if stop(msg) {
				return
			}
		case <-time.After(wait):
			t.Fatal("nothing arrived from the session within ten seconds")
		}
	}
}

// tabTranscript is what a conversation reads on its own tab, styling stripped.
func tabTranscript(m *fullModel) string {
	var b strings.Builder
	for _, blk := range m.messages {
		b.WriteString(stripANSI(blk.body))
		b.WriteString("\n")
	}
	return b.String()
}

// clickCol drives a pointer at the column of the strip that does something,
// which the drawn frame is the only thing that knows.
func clickCol(t *testing.T, r *tabbedModel, kind string, idx int) {
	t.Helper()
	r.tabBar()
	for x := 0; x < r.width; x++ {
		k, i := r.hitFor(x)
		if k == kind && (idx < 0 || i == idx) {
			r.Update(tea.MouseMsg{X: x, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			return
		}
	}
	t.Fatalf("the strip drew no %s cell for tab %d (hits: %+v)", kind, idx, r.hits)
}

// A turn that is still answering belongs to the conversation that asked for it.
// Opening another one must take neither the answer away nor give it away: the
// new tab starts blank, and the tokens the run spends stay on its own gauge.
func TestRunningTurnStaysInItsOwnTab(t *testing.T) {
	r, ch, gate, sid := liveStrip(t)

	// /new is typed into the tab that is running: the case the strip exists for.
	if got := r.tabs[0].m.runCommand("/new"); got != "done" {
		t.Fatalf("/new should open a tab and be finished, got %q", got)
	}
	if len(r.tabs) != 2 || r.active != 1 {
		t.Fatalf("tabs=%d active=%d, want a second tab on screen", len(r.tabs), r.active)
	}
	if !r.tabs[0].m.busy {
		t.Fatal("opening a new tab interrupted the turn the old one was running")
	}
	if n := r.tabs[1].m; n.sid != "" || len(n.messages) != 0 || n.busy || n.usage != (core.Usage{}) {
		t.Fatalf("the new tab inherited a conversation: sid=%q blocks=%d busy=%v usage=%+v",
			n.sid, len(n.messages), n.busy, n.usage)
	}

	close(gate.release)
	pump(t, r, ch, func(msg tea.Msg) bool {
		d, ok := msg.(turnDoneMsg)
		return ok && d.sid == sid
	})

	old := r.tabs[0].m
	if old.busy {
		t.Fatal("the turn is over and its tab still says it is running")
	}
	if got := tabTranscript(old); !strings.Contains(got, "第一段回答") {
		t.Fatalf("the answer never reached the tab that asked for it:\n%s", got)
	}
	if got := tabTranscript(r.tabs[1].m); strings.Contains(got, "第一段回答") {
		t.Fatal("the answer showed up in a tab that never asked for it")
	}
	// The gauge is the other half of the same fact: what one conversation fills
	// up is not what the next one starts with.
	if u := old.usage; u.Input == 0 || u.ContextTokens == 0 {
		t.Fatalf("the run reported no tokens to its own tab: %+v", u)
	}
	if u := r.tabs[1].m.usage; u != (core.Usage{}) {
		t.Fatalf("the other tab spent context it never used: %+v", u)
	}
	// And on screen: the conversation being read carries its own answer and
	// nothing of the one parked behind the strip. The strip itself is exempt —
	// the session's own title is what it names a tab with, and here the model
	// wrote that title out of this very answer.
	answer := "第一段回答"
	r.show(1)
	if frame := ansi.Strip(r.tabs[1].m.View()); strings.Contains(frame, answer) {
		t.Fatalf("the new tab's frame shows the other conversation:\n%s", frame)
	}
	r.show(0)
	if frame := ansi.Strip(r.tabs[0].m.View()); !strings.Contains(frame, answer) {
		t.Fatalf("switching back does not replay the frames the tab missed:\n%s", frame)
	}
	if r.tabs[0].m.needsRender {
		t.Fatal("the tab on screen still owes a frame")
	}
}

// Closing a tab closes a window onto a conversation, not the conversation: the
// run belongs to the session and finishes whether or not anybody is left to
// watch it, and its answer is written down either way.
func TestClosingABusyTabLeavesTheTurnToFinish(t *testing.T) {
	r, ch, gate, sid := liveStrip(t)
	r.newTab()
	if len(r.tabs) != 2 {
		t.Fatalf("the strip holds %d tabs, want the running one and a new one", len(r.tabs))
	}
	act, err := r.app.Sessions.Get(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	r.closeTab(0)
	if len(r.tabs) != 1 || r.active != 0 {
		t.Fatalf("after the close: %d tabs, active %d", len(r.tabs), r.active)
	}
	if r.tabs[0].m.sid == sid {
		t.Fatal("the closed conversation is back on screen")
	}
	if got := act.Meta().Status; got != core.StatusRunning {
		t.Fatalf("closing the tab took the turn with it: session status %q", got)
	}
	if !strings.Contains(r.alert, "后台") {
		t.Fatalf("the strip should say where the run went, got %q", r.alert)
	}

	// The frames of a run nobody is watching go nowhere, and the surviving tab
	// is untouched by them.
	close(gate.release)
	pump(t, r, ch, func(msg tea.Msg) bool {
		d, ok := msg.(turnDoneMsg)
		return ok && d.sid == sid
	})
	if n := len(r.tabs[0].m.messages); n != 0 {
		t.Fatalf("the closed tab's traffic leaked into the surviving one: %d blocks", n)
	}
	// The transcript is in the session, so /sessions can read it back.
	var answered bool
	for _, msg := range act.Messages() {
		if msg.Role != core.RoleAssistant {
			continue
		}
		for _, part := range msg.Parts {
			if part != nil && part.Type == core.PartText && strings.Contains(part.Text, "第一段回答") {
				answered = true
			}
		}
	}
	if !answered {
		t.Fatal("the run nobody watched never wrote its answer down")
	}
	if got := act.Meta().Status; got == core.StatusRunning {
		t.Fatal("the turn is over and the session still says it is running")
	}
}

// The strip is clickable furniture: a cell switches, the plus opens, the ×
// closes, and one row below the strip is the conversation's own screen again.
func TestTabStripClicks(t *testing.T) {
	dir, a := tabApp(t)
	first, second := tabSession(t, a, "第一个会话"), tabSession(t, a, "第二个会话")
	r := newTabbedModel(a, first, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	r.addTab(second, "")

	// The tabs are named from the session rows, not from anything a test set.
	if got := r.tabLabels(); len(got) != 2 || got[0] != "第一个会话" || got[1] != "第二个会话" {
		t.Fatalf("the strip labels: %q", got)
	}
	clickCol(t, r, "tab", 0)
	if r.active != 0 {
		t.Fatalf("clicking the first tab left tab %d on screen", r.active)
	}

	clickCol(t, r, "new", -1)
	if len(r.tabs) != 3 || r.active != 2 {
		t.Fatalf("the plus produced %d tabs, active %d", len(r.tabs), r.active)
	}
	if r.tabs[2].m.sid != "" {
		t.Fatal("the plus opened a conversation that was already had")
	}

	// The close box belongs to the cell that shows it.
	clickCol(t, r, "close", 2)
	if len(r.tabs) != 2 || r.active != 1 {
		t.Fatalf("the close box left %d tabs, active %d", len(r.tabs), r.active)
	}

	// One row down is not the strip: the click goes to the conversation and
	// changes nothing about the tabs.
	r.Update(tea.MouseMsg{X: 0, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if len(r.tabs) != 2 {
		t.Fatalf("a click below the strip rebuilt the tabs: %d", len(r.tabs))
	}
	// A conversation that has never been asked about is not opened twice.
	before := len(r.tabs)
	r.newTab()
	r.newTab()
	if len(r.tabs) != before+1 {
		t.Fatalf("pressing + twice on a blank tab made %d tabs, want one more", len(r.tabs))
	}
}

// The × the frame draws and the × the click map arms are the same column.
// The strip used to measure itself with runewidth and draw itself with
// lipgloss: in an East-Asian locale runewidth calls the mark glyphs · • …
// two cells while the renderer paints them in one, so every cell's close box
// sat one column per tab to the right of the × on screen — clicking the ×
// under the pointer switched tabs, and only a click on what had become the
// plus closed anything. A click on every drawn × must close its own tab.
func TestDrawnCloseBoxClosesItsOwnTab(t *testing.T) {
	dir, a := tabApp(t)
	sids := []string{tabSession(t, a, "第一个会话"), tabSession(t, a, "第二个会话")}
	for i := 2; i < 5; i++ {
		sids = append(sids, tabSession(t, a, fmt.Sprintf("会话%d号带有比较长的标题", i)))
	}
	r := newTabbedModel(a, sids[0], "", dir, filepath.Join(dir, "copher.db"), "warn")
	for _, w := range []int{40, 60, 100} {
		r.Update(tea.WindowSizeMsg{Width: w, Height: 40})
		for _, s := range sids[1:] {
			if len(r.tabs) < len(sids) {
				r.addTab(s, "")
			}
		}
		bar := ansi.Strip(r.tabBar())
		if strings.Count(bar, "\n") != 0 {
			t.Fatalf("width %d: the strip wrapped onto %d rows", w, strings.Count(bar, "\n")+1)
		}
		// The × the frame paints for the tab on screen.
		col, xCol := 0, -1
		for _, rr := range bar {
			if rr == '×' {
				xCol = col
				break
			}
			col += lipgloss.Width(string(rr))
		}
		if xCol < 0 {
			t.Fatalf("width %d: the frame draws no close box:\n%s", w, bar)
		}
		active := r.active
		if kind, idx := r.hitFor(xCol); kind != "close" || idx != active {
			t.Fatalf("width %d: the × at column %d clicks as %q idx %d, active %d", w, xCol, kind, idx, active)
		}
		// And the click lands: the tab is gone, the rest are untouched.
		r.Update(tea.MouseMsg{X: xCol, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		if len(r.tabs) != len(sids)-1 {
			t.Fatalf("width %d: clicking the drawn × left %d tabs, want %d",
				w, len(r.tabs), len(sids)-1)
		}
	}
}

// A drag reports every cell the pointer crosses, and the strip used to swallow
// all of it: only the release reached the conversation, so a selection lit up
// when it was already over. Drag motion has to reach the tab below the strip —
// hover with no button held stays the strip's, which is what keeps a resting
// pointer from repainting a long transcript.
func TestDragMotionReachesTheConversation(t *testing.T) {
	forceColor(t)
	dir, a := tabApp(t)
	r := newTabbedModel(a, tabSession(t, a, "拖拽"), "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m := r.current().m
	m.messages = []tb{{body: "alpha block"}, {body: "beta block"}}
	m.render()
	m.viewport.Height = 30
	r.View() // lays the frame out and records where the transcript starts

	top := m.vpTop + barRows
	r.Update(tea.MouseMsg{X: 0, Y: top, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !m.selActive {
		t.Fatalf("the press below the strip started no drag (vpTop=%d)", m.vpTop)
	}
	r.Update(tea.MouseMsg{X: 40, Y: top + 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion})
	if m.selEnd != m.selStart+2 || m.selEndX != 40 {
		t.Fatalf("the drag motion was swallowed: start=%d end=%d x=%d", m.selStart, m.selEnd, m.selEndX)
	}
	lit := 0
	for _, l := range m.viewport.lines {
		if strings.Contains(l, "\x1b[7m") {
			lit++
		}
	}
	if lit < 2 {
		t.Fatalf("the drag painted %d rows while it was still in flight, want the covered ones", lit)
	}
}

// Keys are the other half of the strip, and they must not eat the chords the
// composer is made of.
func TestTabShortcuts(t *testing.T) {
	dir, a := tabApp(t)
	r := newTabbedModel(a, tabSession(t, a, "甲"), "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})

	alt := func(k rune) tea.KeyMsg {
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{k}, Alt: true}
	}
	send := func(k tea.KeyMsg) { r.Update(k) }

	send(alt('n'))
	if len(r.tabs) != 2 || r.active != 1 {
		t.Fatalf("alt+n gave %d tabs, active %d", len(r.tabs), r.active)
	}
	send(tea.KeyMsg{Type: tea.KeyCtrlLeft})
	if r.active != 0 {
		t.Fatalf("ctrl+left did not step back, active %d", r.active)
	}
	send(tea.KeyMsg{Type: tea.KeyCtrlRight})
	if r.active != 1 {
		t.Fatalf("ctrl+right did not step forward, active %d", r.active)
	}
	send(alt('1'))
	if r.active != 0 {
		t.Fatalf("alt+1 did not jump to the first tab, active %d", r.active)
	}
	// A chord past the last tab is nobody's, and an ordinary keystroke is not the
	// strip's either: both have to reach the conversation on screen.
	send(alt('9'))
	if r.active != 0 {
		t.Fatalf("alt+9 with two tabs switched to %d", r.active)
	}
	send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	if got := r.tabs[0].m.textarea.Value(); !strings.Contains(got, "z") {
		t.Fatalf("a keystroke the strip does not own never got to the composer: %q", got)
	}
	send(alt('w'))
	if len(r.tabs) != 1 || r.active != 0 {
		t.Fatalf("alt+w closed the wrong thing: %d tabs, active %d", len(r.tabs), r.active)
	}
	send(alt('w'))
	if len(r.tabs) != 1 {
		t.Fatalf("the last tab was closed away: %d left", len(r.tabs))
	}
	if !strings.Contains(r.alert, "最后一个") {
		t.Fatalf("closing the last tab should say why it will not, got %q", r.alert)
	}
	// A configured alias adds a chord without taking a built-in away: `keys`
	// can only widen what a keystroke means, never unbind one.
	r.app.Cfg.Keys = map[string]string{"tabNew": "ctrl+t"}
	if _, ok := r.key(tea.KeyMsg{Type: tea.KeyCtrlT}); !ok {
		t.Fatal("the remapped chord does not open a tab")
	}
	if _, ok := r.key(alt('n')); !ok {
		t.Fatal("alt+n stopped opening a tab once tabNew was aliased")
	}
}

// The context gauge, the todo panel and the compaction row belong to one
// conversation each: a fold happening in a tab nobody is looking at lands in
// that tab's transcript and that tab's window, and nothing else moves.
func TestCompactionAndGaugeArePerTab(t *testing.T) {
	dir, a := tabApp(t)
	seen, parked := tabSession(t, a, "在看的那个"), tabSession(t, a, "在后台的那个")
	r := newTabbedModel(a, seen, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	h := r.addTab(parked, "")
	h.seen = len(h.m.messages)
	r.show(0)

	win := r.tabs[0].m.contextWindow()
	r.tabs[0].m.usage = core.Usage{Input: win, ContextTokens: win}

	// A fold the background conversation is doing.
	r.Update(compactMsg{active: true, tokens: 60000, n: 30, kept: 5, window: win, sid: parked})
	if !r.tabs[1].m.compacting {
		t.Fatal("the compaction did not reach the tab that owns the session")
	}
	if r.tabs[0].m.compacting || r.tabs[0].m.compactBlock >= 0 {
		t.Fatal("a background compaction put its progress row on the tab being read")
	}
	if !r.tabs[1].m.needsRender {
		t.Fatal("a parked tab painted a frame for a screen nobody is looking at")
	}
	// A task and a title, the same way: they land where they belong.
	r.Update(taskMsg{task: core.Task{ID: "t1", Subject: "写完测试", Status: core.TaskDoing}, sid: parked})
	r.Update(titleMsg{sid: parked, title: "关于压缩的对话"})
	if len(r.tabs[1].m.tasks) != 1 || len(r.tabs[0].m.tasks) != 0 {
		t.Fatalf("the todo panel crossed over: %v vs %v", r.tabs[0].m.tasks, r.tabs[1].m.tasks)
	}
	if got := r.tabLabels(); len(got) != 2 || got[1] != "关于压缩的对话" {
		t.Fatalf("the strip kept the old name: %q", got)
	}

	// The fold lands: the row reports the window it freed, and only that tab's
	// gauge is corrected.
	r.Update(compactMsg{tokens: 800, n: 30, kept: 5, occ: win * 10 / 100, window: win, sid: parked})
	if r.tabs[1].m.compacting || r.tabs[1].m.usage.ContextTokens != win*10/100 {
		t.Fatalf("the completion did not reach the right tab: %+v", r.tabs[1].m.usage)
	}
	if r.tabs[0].m.usage.ContextTokens != win {
		t.Fatalf("the tab being read lost window it did not use: %+v", r.tabs[0].m.usage)
	}
	if got := stripANSI(r.tabs[0].m.footerLine()); !strings.Contains(got, "100%") {
		t.Fatalf("the full window should still read 100%%, got %q", got)
	}
	r.show(1)
	if got := stripANSI(r.tabs[1].m.footerLine()); !strings.Contains(got, "10%") {
		t.Fatalf("the folded window should read 10%%, got %q", got)
	}
	frame := ansi.Strip(r.View())
	if !strings.Contains(frame, "上下文已压缩") {
		t.Fatalf("switching to the tab does not show the fold it just finished:\n%s", frame)
	}
	if !strings.Contains(frame, "关于压缩的对话") {
		t.Fatalf("the strip lost the name of the tab it is showing:\n%s", frame)
	}

	// A run ending in the background closes that tab's row, not the one here.
	r.Update(compactMsg{active: true, tokens: 5000, window: win, sid: seen})
	r.Update(compactEndMsg{sid: parked})
	if !r.tabs[0].m.compacting {
		t.Fatal("an end message for another session stopped the visible fold")
	}
	r.Update(compactEndMsg{text: "上下文压缩未完成", sid: seen})
	if r.tabs[0].m.compacting || r.tabs[0].m.compactBlock >= 0 {
		t.Fatal("the visible fold was not closed by its own end message")
	}
	if r.tabs[1].m.compacting {
		t.Fatal("the background tab is still animating a fold that finished")
	}
}

// Switching conversations is the strip's decision now: one that is already open
// is raised, a tab with nothing in flight is reloaded in place, and a tab that
// is busy keeps its own screen while its run goes on behind it.
func TestOpenSessionChoosesTheRightTab(t *testing.T) {
	dir, a := tabApp(t)
	here, there, more := tabSession(t, a, "当前"), tabSession(t, a, "另一个"), tabSession(t, a, "还有一个")
	r := newTabbedModel(a, here, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})

	// Idle: the tab being read becomes the other conversation, as it did before
	// there were tabs at all.
	r.openSession(there, "另一个")
	if len(r.tabs) != 1 || r.tabs[0].m.sid != there {
		t.Fatalf("an idle tab should be reloaded in place: %d tabs, sid %q", len(r.tabs), r.tabs[0].m.sid)
	}
	// Already open: it is raised, and no second copy of it appears.
	r.openSession(there, "另一个")
	if len(r.tabs) != 1 {
		t.Fatalf("raising the tab it was already in made %d tabs", len(r.tabs))
	}
	r.addTab(here, "")
	r.openSession(here, "当前")
	if len(r.tabs) != 2 || r.active != 1 {
		t.Fatalf("an open tab should be raised, got %d tabs, active %d", len(r.tabs), r.active)
	}

	// Busy: the run keeps its tab and the conversation opens beside it.
	r.show(1)
	before := r.tabs[1].m
	before.busy = true
	r.openSession(more, "还有一个")
	if len(r.tabs) != 3 || r.active != 2 {
		t.Fatalf("a busy tab should be left alone, got %d tabs, active %d", len(r.tabs), r.active)
	}
	if !before.busy {
		t.Fatal("opening a conversation beside a running turn stopped it")
	}
	if !strings.Contains(r.alert, "后台") {
		t.Fatalf("the strip should say the old run went to the background, got %q", r.alert)
	}

	// A conversation that stops existing stops being a tab too, and the last one
	// is blanked rather than closed into an empty screen.
	r.dropSID(more)
	if len(r.tabs) != 2 {
		t.Fatalf("dropping a session left %d tabs", len(r.tabs))
	}
	r.closeTab(1)
	if len(r.tabs) != 1 {
		t.Fatalf("after closing one tab the strip holds %d", len(r.tabs))
	}
	r.dropSID(r.tabs[0].m.sid)
	if len(r.tabs) != 1 || r.tabs[0].m.sid != "" || len(r.tabs[0].m.messages) != 0 {
		t.Fatalf("the last tab holding a deleted session: %d tabs, sid %q", len(r.tabs), r.tabs[0].m.sid)
	}
}

// An approval that parks a turn in a tab nobody is reading has to be pointed
// out, and traffic for a session with no tab has to go nowhere quietly.
func TestWaitingTabIsPointedOut(t *testing.T) {
	dir, a := tabApp(t)
	here, there := tabSession(t, a, "读这个"), tabSession(t, a, "等答案")
	r := newTabbedModel(a, here, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	r.addTab(there, "")
	r.show(0)

	r.Update(permMsg{req: core.PermissionRequest{ID: "prm_1", Action: "bash"}, sid: there})
	if r.tabs[1].m.pendingPerm == nil {
		t.Fatal("the approval never reached the tab that owns the session")
	}
	if r.tabs[0].m.pendingPerm != nil {
		t.Fatal("an approval for another conversation appeared on the tab being read")
	}
	if r.alertFor != 1 || !strings.Contains(r.alert, "等待你的回答") {
		t.Fatalf("the strip should point at the tab that is stuck: %q (%d)", r.alert, r.alertFor)
	}
	if frame := ansi.Strip(r.View()); !strings.Contains(frame, "等待你的回答") {
		t.Fatalf("the mention is not on screen:\n%s", frame)
	}
	// Arriving there is what answers the mention.
	r.show(1)
	if r.alert != "" || r.alertFor != -1 {
		t.Fatalf("the mention outlived reading it: %q", r.alert)
	}
	// A question does the same.
	r.show(0)
	r.Update(formMsg{form: core.Form{ID: "frm_1"}, sid: there})
	if r.tabs[1].m.form == nil || r.alertFor != 1 {
		t.Fatalf("a question in the background: form=%v alert=%q", r.tabs[1].m.form, r.alert)
	}

	// A session with no tab here: its turn traffic is nobody's to render, while
	// a notice the user asked for still has to land somewhere.
	r.Update(turnDoneMsg{sid: "ses_gone", usage: core.Usage{Input: 9},
		segs: []turnSeg{{kind: "text", text: "无人观看的回答"}}})
	if n := len(r.tabs[0].m.messages); n != 0 {
		t.Fatalf("traffic for a closed tab was written into the one on screen: %d blocks", n)
	}
	r.Update(noticeBlockMsg{level: "info", title: "定时任务跑了", body: "完成", sid: "ses_gone"})
	if !strings.Contains(tabTranscript(r.tabs[0].m), "定时任务跑了") {
		t.Fatal("a notice with no tab of its own found nowhere to go")
	}
}

// The strip is one row whatever the terminal and however many conversations are
// open: names give way before tabs disappear, and the conversation being read is
// never among the ones that disappeared.
func TestStripFitsItsOneRow(t *testing.T) {
	dir, a := tabApp(t)
	var sids []string
	for i := 0; i < 6; i++ {
		sids = append(sids, tabSession(t, a, fmt.Sprintf("会话 %d：%s", i, strings.Repeat("很长很长的名字", 4))))
	}
	r := newTabbedModel(a, sids[0], "", dir, filepath.Join(dir, "copher.db"), "warn")
	for _, sid := range sids[1:] {
		r.addTab(sid, "")
	}
	for _, w := range []int{24, 40, 64, 100, 160} {
		r.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		for i := range r.tabs {
			r.show(i)
			bar := r.tabBar()
			if h := lipgloss.Height(bar); h != 1 {
				t.Fatalf("width %d: the strip is %d rows tall", w, h)
			}
			if bw := lipgloss.Width(bar); bw > w {
				t.Fatalf("width %d: the strip is %d columns wide", w, bw)
			}
			for _, hit := range r.hits {
				if hit.lo < 0 || hit.hi > w {
					t.Fatalf("width %d: a %s cell runs from %d to %d: %+v", w, hit.kind, hit.lo, hit.hi, r.hits)
				}
			}
			if !hasTabHit(r, i) {
				t.Fatalf("width %d: the tab on screen (%d) cannot be clicked: %+v", w, i, r.hits)
			}
		}
	}
	// With room for all of them, all of them are shown.
	r.Update(tea.WindowSizeMsg{Width: 200, Height: 30})
	specs, hidden := r.strip(200)
	if len(specs) != len(r.tabs) || hidden != 0 {
		t.Fatalf("a wide strip shows %d of %d tabs, %d hidden", len(specs), len(r.tabs), hidden)
	}
	// And the cap is a note rather than a thirteenth tab.
	for i := 0; i < maxTabs+4; i++ {
		r.current().m.sid = fmt.Sprintf("ses_fill_%d", i)
		r.newTab()
	}
	if len(r.tabs) > maxTabs {
		t.Fatalf("the strip holds %d tabs, the cap is %d", len(r.tabs), maxTabs)
	}
	if !strings.Contains(r.alert, "标签已满") {
		t.Fatalf("opening past the cap should say so, got %q", r.alert)
	}
}

func hasTabHit(r *tabbedModel, idx int) bool {
	for _, h := range r.hits {
		if h.kind == "tab" && h.idx == idx {
			return true
		}
	}
	return false
}

// Every message a watcher emits names the session it came from, because that id
// is the only thing that keeps an answer in the tab whose conversation produced
// it. A new kind of watcher message has to be registered with the router, and
// this is where forgetting is caught.
func TestEveryWatcherMessageNamesItsSession(t *testing.T) {
	watched := []tea.Msg{
		streamMsg{}, turnDoneMsg{}, permMsg{}, formMsg{}, compactMsg{},
		compactEndMsg{}, noticeMsg{}, noticeBlockMsg{}, taskMsg{}, titleMsg{},
		relayPermMsg{}, relayPermResolvedMsg{}, watchReportMsg{},
	}
	for _, msg := range watched {
		if _, ok := msgSID(msg); !ok {
			t.Errorf("%T is a watcher's message but the router never asks it for a session", msg)
		}
	}
	// Pointer and keystroke traffic owns no session: it belongs to whoever is on
	// screen, and routing it by an id it does not have would lose it.
	for _, msg := range []tea.Msg{
		tea.MouseMsg{}, tea.KeyMsg{}, tea.WindowSizeMsg{},
		tickMsg(time.Now()), gitStatMsg{}, statusTickMsg(time.Now()), dragScrollMsg(time.Now()),
	} {
		if _, ok := msgSID(msg); ok {
			t.Errorf("%T is not a watcher's message but the router treats it as one", msg)
		}
	}
}

// The strip costs a conversation one row of its screen and nothing else: a frame
// exactly as tall as the terminal, and a pointer that still points at the rows
// under it.
func TestStripCostsOneRowAndNoMore(t *testing.T) {
	dir, a := tabApp(t)
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
	if h := r.tabs[0].m.height; h != 29 {
		t.Fatalf("the conversation was laid out for %d rows, want one less than the screen", h)
	}
	if got := lipgloss.Height(r.View()); got != 30 {
		t.Fatalf("the frame is %d rows tall on a 30-row screen", got)
	}
	m := r.tabs[0].m
	for i := 0; i < 40; i++ {
		m.push(fmt.Sprintf("第 %d 段回答", i))
	}
	m.stickBottom = true
	m.render()
	atBottom := m.viewport.YOffset
	// A wheel over the strip's own row is a wheel on the conversation: the row
	// costs height, not attention.
	r.Update(tea.MouseMsg{X: 4, Y: 0, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.viewport.YOffset >= atBottom {
		t.Fatalf("the wheel scrolled nothing: offset %d, was at %d", m.viewport.YOffset, atBottom)
	}
}

// A tab's own commands have to come back to that tab, and a batch of them must
// not arrive as an inert message: bubbletea only runs the commands inside a
// batch, so a tagged batch whose contents were never tagged is a tick — or a
// quit — that never fires.
func TestTaggedCommandsLandInTheirOwnTab(t *testing.T) {
	dir, a := tabApp(t)
	// Built by hand rather than with tabStrip: the first tab's Init is queued the
	// moment it exists, and a window size sent to flush it would take the
	// evidence along with it.
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	seen := map[int]int{}
	var walk func(tea.Cmd)
	var walkMsg func(tea.Msg)
	walk = func(c tea.Cmd) {
		if c != nil {
			walkMsg(c())
		}
	}
	walkMsg = func(msg tea.Msg) {
		switch m := msg.(type) {
		case tea.BatchMsg:
			// A container: the commands inside it still have to run, so they are
			// walked the way the program would run them.
			for _, c := range m {
				walk(c)
			}
		case tabMsg:
			seen[m.id]++
		case healTickMsg:
			// The strip's own repaint tick: the root consumes it in its own
			// switch, so it never reaches a tab. Walking its re-arm would loop.
		default:
			t.Fatalf("an untagged %T would have landed in whichever tab happens to be on screen", msg)
		}
	}
	walk(r.Init())
	r.addTab("", "")
	walk(r.flushBatch())
	if len(seen) != 2 {
		t.Fatalf("the queued commands came back for %d tabs, want 2 (%v)", len(seen), seen)
	}
	for id, n := range seen {
		if n < 2 {
			t.Fatalf("tab %d scheduled %d commands, want its caret blink and its git stats", id, n)
		}
	}

	// A tab that is gone simply loses its tick.
	id := r.tabs[1].id
	r.closeTab(1)
	if r.tabByID(id) != nil {
		t.Fatal("the closed tab is still addressable")
	}
	r.Update(tabMsg{id: id, msg: tickMsg(time.Now())})
	if n := len(r.tabs); n != 1 {
		t.Fatalf("a tick for a closed tab changed the strip: %d tabs", n)
	}

	// Quit is the program's decision rather than one tab's, so it travels on.
	_, cmd := r.Update(tabMsg{id: r.tabs[0].id, msg: tea.QuitMsg{}})
	if cmd == nil {
		t.Fatal("a tab asking to quit reached nobody")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("the quit was not handed to the program")
	}
}

// Opening a parked session used to differ by door: the idle switch hoisted
// whatever waited into the panel, while addTab — the door a busy parent uses
// for /sessions <child> — built a screen that only showed a transcript which
// simply stopped. Both build their model through newFullModel, and both have
// to open that door.
func TestNewTabOnParkedSessionRaisesThePanel(t *testing.T) {
	dir, a := tabApp(t)
	ctx := context.Background()
	meta, err := a.Sessions.Create(ctx, session.CreateInput{
		Title: "parked", Agent: "explore", Location: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		_, _ = act.Ask(ctx, core.PermissionCheck{
			Action: "external_directory", Resources: []string{"/home/other/.ssh"},
			Title: "access outside workspace", CallID: "call_c",
		})
	}()
	deadline := time.After(5 * time.Second)
	for len(act.PendingPermissions()) == 0 {
		select {
		case <-deadline:
			t.Fatal("the session never parked")
		case <-time.After(10 * time.Millisecond):
		}
	}
	m := newFullModel(a, meta.ID, dir, filepath.Join(dir, "copher.db"), "")
	if m.pendingPerm == nil || m.pendingPerm.SessionID != meta.ID {
		t.Fatalf("a tab opened on a parked session must show its panel: %v", m.pendingPerm)
	}
	// Answer the question the goroutine is parked on before the app closes: an
	// Ask still in flight when App.Close shuts the store writes its audit row
	// afterwards, which is both a "disk I/O error" in the log and a file created
	// while the test's temporary directory is being removed.
	for _, p := range act.PendingPermissions() {
		_ = act.ReplyPermission(p.ID, core.DecisionReject)
	}
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("the parked permission did not settle")
	}
}
