package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/core"
)

// The todo panel is the plan of record: an agent that committed to nine steps
// owes the reader all of them, not two and a "more". And the plan must not
// read like the reasoning block that sits above it — italic grey behind a │
// is thinking, the list is a commitment.

func testTask(subject string, status string) core.Task {
	return core.Task{Subject: subject, Status: status}
}

func TestTaskPanelShowsTheWholeOpenPlan(t *testing.T) {
	m := appModel(t)
	// The reported shape: six done of nine, three planned steps left.
	m.tasks = []core.Task{
		testTask("搭宣传页目录", core.TaskDone),
		testTask("处理宣传图片", core.TaskDone),
		testTask("编写 index.html", core.TaskDone),
		testTask("编写 style.css", core.TaskDone),
		testTask("编写 main.js", core.TaskDone),
		testTask("起预览服务", core.TaskDone),
		testTask("验证：键覆盖检查 + 语法 + 服务可达", core.TaskPending),
		testTask("main.js 加双语字典与切换逻辑", core.TaskPending),
		testTask("CSS加按钮样式", core.TaskPending),
	}
	plain := ansi.Strip(m.taskPanel())
	for _, want := range []string{"验证：键覆盖检查", "双语字典", "CSS加按钮样式"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("the open plan is truncated, %q missing:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "more") {
		t.Fatalf("a plan that fits the panel must not be counted down:\n%s", plain)
	}

	// Past the cap the list is honest about what it hides, and names the keys
	// that bring the rest back: eight open steps on a five-row window.
	for i := 0; i < 5; i++ {
		m.tasks = append(m.tasks, testTask("额外步骤", core.TaskPending))
	}
	plain = ansi.Strip(m.taskPanel())
	if !strings.Contains(plain, "▼3 · 滚轮/ctrl+t") {
		t.Fatalf("eight open steps on a five-row window must count the rest and say how: \n%s", plain)
	}
}

// ctrl+t is the panel's own zoom. The five-row window gives way to the whole
// plan — the reported shape is a finished session whose full list no window
// could show, and reading it back is the reason the key exists.
func TestTaskPanelCtrlTExpandsTheWholePlan(t *testing.T) {
	m := appModel(t)
	var tasks []core.Task
	for i := 0; i < 13; i++ {
		tasks = append(tasks, testTask("步骤"+string(rune('A'+i)), core.TaskDone))
	}
	m.tasks = tasks
	plain := ansi.Strip(m.taskPanel())
	if n := strings.Count(plain, "✓"); n != 5 {
		t.Fatalf("a finished plan must keep the window at five rows, got %d:\n%s", n, plain)
	}
	if !strings.Contains(plain, "ctrl+t") {
		t.Fatalf("the windowed hint never names the key it hides behind:\n%s", plain)
	}

	next, _ := m.Update(keyMsg(tea.KeyCtrlT))
	m = next.(*fullModel)
	if !m.taskPanelOpen {
		t.Fatal("ctrl+t did not open the panel")
	}
	plain = ansi.Strip(m.taskPanel())
	if n := strings.Count(plain, "✓"); n != 13 {
		t.Fatalf("the expanded panel must draw the whole finished plan, got %d rows:\n%s", n, plain)
	}
	if strings.Contains(plain, "ctrl+t") {
		t.Fatalf("an expanded plan that fits must not keep the windowing hint:\n%s", plain)
	}
	// And back: the window closes again over the same key.
	next, _ = m.Update(keyMsg(tea.KeyCtrlT))
	m = next.(*fullModel)
	if m.taskPanelOpen {
		t.Fatal("ctrl+t did not collapse the panel again")
	}
}

func wheel(m *fullModel, b tea.MouseButton, y int) {
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: b, X: 3, Y: y})
}

// The wheel belongs to whatever the pointer is over. Parked on the plan it
// walks the window through the rows the five lines cannot show; parked on the
// transcript it scrolls the transcript and leaves the plan where it was.
func TestTaskPanelWheelScrollsTheWindow(t *testing.T) {
	m := appModel(t)
	var tasks []core.Task
	for i := 0; i < 13; i++ {
		tasks = append(tasks, testTask("步骤"+string(rune('A'+i)), core.TaskPending))
	}
	m.tasks = tasks
	// View records the panel's screen rows as it draws them; the test renders
	// once and pins the same geometry the frame would use.
	plain := ansi.Strip(m.taskPanel())
	if !strings.Contains(plain, "步骤A") || !strings.Contains(plain, "滚轮") {
		t.Fatalf("the window never showed the head of the plan:\n%s", plain)
	}
	m.panelTop, m.panelRows = 4, lipgloss.Height(m.taskPanel())

	wheel(m, tea.MouseButtonWheelDown, m.panelTop+1)
	if m.taskScroll != 3 {
		t.Fatalf("a wheel down over the panel did not scroll: %d", m.taskScroll)
	}
	plain = ansi.Strip(m.taskPanel())
	if !strings.Contains(plain, "步骤D") || strings.Contains(plain, "步骤A") {
		t.Fatalf("the window did not follow the wheel:\n%s", plain)
	}
	if !strings.Contains(plain, "▲3 · ▼5") {
		t.Fatalf("a scrolled window never counts the rows on either side:\n%s", plain)
	}

	// Over the transcript the wheel means what it always meant.
	wheel(m, tea.MouseButtonWheelUp, m.panelTop+m.panelRows+2)
	if m.taskScroll != 3 {
		t.Fatalf("a wheel over the transcript moved the plan window: %d", m.taskScroll)
	}
	// And back the same way it came.
	wheel(m, tea.MouseButtonWheelUp, m.panelTop+1)
	if m.taskScroll != 0 {
		t.Fatalf("a wheel up over the panel did not return to the head: %d", m.taskScroll)
	}
}

func TestTaskPanelGrowsWithTheTerminal(t *testing.T) {
	m := appModel(t)
	var open []core.Task
	for i := 0; i < 9; i++ {
		open = append(open, testTask("step"+string(rune('A'+i)), core.TaskPending))
	}
	m.tasks = open
	// appModel is 44 rows tall: five lines of list, one "more", one header.
	if got := lipgloss.Height(m.taskPanel()); got > 8 {
		t.Fatalf("the tall-terminal panel grew past its rows: %d", got)
	}
	m.height = 20 // a short window keeps the two-row panel it could always show
	plain := ansi.Strip(m.taskPanel())
	if strings.Count(plain, "○") > 3 {
		t.Fatalf("a 20-row terminal is shown the full list anyway:\n%s", plain)
	}
	// Expanded, the panel takes what the frame can spare but never the whole
	// of a tall plan at once: the header and hint still have to fit somewhere.
	m.taskPanelOpen = true
	if got := lipgloss.Height(m.taskPanel()); got > 8 {
		t.Fatalf("even expanded, a 20-row window cannot carry an 8-line panel: %d", got)
	}
}

func TestThinkingBlockPromisesOnlyWhatItCanOpen(t *testing.T) {
	m := appModel(t)
	// One visible row, collapsed: there is nothing hidden, so no 点击展开.
	one := ansi.Strip(m.thinkingBlock(tb{body: "一条想法", isReason: true, open: false}, 80))
	if strings.Contains(one, "点击展开") {
		t.Fatalf("a collapsed one-row thought promises an expansion it has no content for:\n%s", one)
	}
	if !strings.Contains(one, "一条想法") {
		t.Fatalf("the visible row was dropped along with the hint:\n%s", one)
	}
	// Multi-line content keeps the affordance.
	long := strings.Repeat("很长 ", 40)
	multi := ansi.Strip(m.thinkingBlock(tb{body: long, isReason: true, open: false}, 80))
	if !strings.Contains(multi, "点击展开") {
		t.Fatalf("a collapsed multi-row thought lost its expand hint:\n%s", multi)
	}
	open := ansi.Strip(m.thinkingBlock(tb{body: long, isReason: true, open: true}, 80))
	if !strings.Contains(open, "点击折叠") {
		t.Fatalf("an open thought lost its collapse hint:\n%s", open)
	}
}

func TestMouseResidueNeverReachesTheComposer(t *testing.T) {
	m := appModel(t)
	burst := func(s string) {
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	}
	burst("64;61;27M<64;61;27M<65;43;35M")
	if v := m.textarea.Value(); v != "" {
		t.Fatalf("a mouse-report burst was typed into the field: %q", v)
	}
	burst("note")
	burst("65;43;35M<65;43;35M")
	if v := m.textarea.Value(); v != "note" {
		t.Fatalf("the residue took the typed text with it, or leaked again: %q", v)
	}
	// Ordinary typing that happens to hold digits or a semicolon survives.
	burst("a;b")
	if v := m.textarea.Value(); !strings.Contains(v, "a;b") {
		t.Fatalf("legitimate typing was eaten by the filter: %q", v)
	}
	// A tear can cut a report before its closing mark: the bare coordinate
	// run is the same garbage and must not reach the field either.
	burst("65;46;28")
	burst("35;47;")
	if v := m.textarea.Value(); v != "notea;b" {
		t.Fatalf("a mark-less coordinate run typed itself into the field: %q", v)
	}
	// One semicolon is still ordinary typing.
	burst("1;2")
	if v := m.textarea.Value(); !strings.Contains(v, "1;2") {
		t.Fatalf("a single-semicolon pair was eaten by the filter: %q", v)
	}
	// The other replies that reached a composer: an OSC colour query's
	// answer and the cursor report that follows it. They arrive exactly when
	// a theme is picked, and they must stay out of the draft.
	burst("]11;rgb:fefe/ffff/ffff")
	burst("[49;1R")
	if v := m.textarea.Value(); v != "notea;b1;2" {
		t.Fatalf("a query reply typed itself into the field: %q", v)
	}
}

func TestScrubComposerCleansWhatAlreadyLanded(t *testing.T) {
	m := appModel(t)
	m.textarea.SetValue("整理 ctx 64;61;27M<65;43;35M 65;46;28 报告")
	m.scrubComposer()
	m.textarea.SetValue(m.textarea.Value() + " ]11;rgb:fefe/ffff/ffff[49;1R")
	m.scrubComposer()
	v := m.textarea.Value()
	if strings.Contains(v, "64;61;27M") || strings.Contains(v, "65;43;35M") || strings.Contains(v, "65;46;28") {
		t.Fatalf("the report fragments survived the scrub: %q", v)
	}
	if strings.Contains(v, "rgb:") || strings.Contains(v, "49;1R") {
		t.Fatalf("a query reply survived the scrub: %q", v)
	}
	if !strings.Contains(v, "整理 ctx") || !strings.Contains(v, "报告") {
		t.Fatalf("the scrub took the real draft with it: %q", v)
	}
}

func TestMarkdownRulesAndTablesFitTheWidth(t *testing.T) {
	src := strings.Join([]string{
		"| 文件 | 改动 |",
		"| --- | --- |",
		"| main.js | 加了中英双语字典，并把切换逻辑挂在导航栏按钮上，选择会写入 localStorage 并记住 |",
		"",
		"---",
	}, "\n")
	for _, line := range strings.Split(renderMarkdown(src, 40), "\n") {
		if w := lipgloss.Width(line); w > 40 {
			t.Fatalf("a rendered line is %d cells wide in a 40-cell terminal: %q", w, ansi.Strip(line))
		}
	}
	got := strings.Split(ansi.Strip(renderMarkdown(src, 40)), "\n")
	if last := got[len(got)-1]; last != strings.Repeat("─", 38) {
		t.Fatalf("the thematic break did not span the width: %q", last)
	}
}
