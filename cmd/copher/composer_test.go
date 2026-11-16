package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// A live thinking block can sit for minutes without its "+N rows" hint
// changing, which reads as a frozen task. The header therefore wears the same
// braille spinner the busy state advances, and a finished block keeps the
// static ✻ alone.
func TestLiveThinkingBlockCarriesASpinner(t *testing.T) {
	m := overlayModel(t)
	live := tb{body: "pondering", isReason: true, live: true, open: true}
	m.spinIdx = 0
	if head := ansi.Strip(m.thinkingBlock(live, 80)); !strings.HasPrefix(head, "⠋ ✻ Thinking…") {
		t.Fatalf("the live header lost its spinner: %q", head)
	}
	m.spinIdx = 3
	if head := ansi.Strip(m.thinkingBlock(live, 80)); !strings.HasPrefix(head, "⠸ ✻ Thinking…") {
		t.Fatalf("the spinner does not advance with the tick: %q", head)
	}
	// A thought that has been streaming for a while says so: without the elapsed
	// stamp, one long thought and one stuck token look the same on screen.
	timed := live
	timed.meta = "for 9s"
	if head := ansi.Strip(m.thinkingBlock(timed, 80)); !strings.HasPrefix(head, "⠸ ✻ Thinking… for 9s") {
		t.Fatalf("a live block lost its elapsed stamp: %q", head)
	}
	done := ansi.Strip(m.thinkingBlock(tb{body: "pondered", isReason: true, meta: "for 12s", open: true}, 80))
	if strings.ContainsAny(done, "⠋⠸") {
		t.Fatalf("a finished block must not animate: %q", done)
	}
	if !strings.Contains(done, "✻ Thought for 12s") {
		t.Fatalf("the finished label lost its stamp: %q", done)
	}
}

// The composer prompt is ">_" in the plate's own ink, not the old red star.
// (The plate colours are asserted on the style itself: a test binary's stdout
// is not a terminal, and lipgloss strips every SGR to plain text there.)
func TestComposerUsesPromptOnGreyPlate(t *testing.T) {
	if bg := inputPlate.GetBackground(); bg != lipgloss.Color("#D7D7D7") {
		t.Fatalf("the plate lost its grey: %q", bg)
	}
	if fg := inputPlate.GetForeground(); fg != lipgloss.Color("#1C1C1C") {
		t.Fatalf("the plate ink must be fixed dark, not theme inherited: %q", fg)
	}
	m := overlayModel(t)
	m.textarea.SetValue("")
	if view := ansi.Strip(m.View()); !strings.Contains(view, ">_ Ask anything") {
		t.Fatalf("the composer lost its >_ marker over the placeholder:\n%s", view)
	}
	m.textarea.SetValue("hello")
	if view := ansi.Strip(m.View()); !strings.Contains(view, ">_ hello") {
		t.Fatalf("the >_ marker must sit beside typed text too:\n%s", view)
	}
	if strings.Contains(ansi.Strip(m.View()), "*   ") {
		t.Fatal("the old star gutter is still rendered")
	}
	// The marker's colour, on a renderer that keeps SGR: the plate's own ink
	// opens the row and there is no second opening sequence before ">_", so the
	// marker carries no foreground of its own.
	forceColor(t)
	row := ""
	for _, l := range strings.Split(m.View(), "\n") {
		if strings.Contains(l, ">_") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatal("the >_ marker is gone from the frame")
	}
	// The old prompt red, spelled out because the style itself is gone: the
	// marker must reach the frame in plate ink only.
	if strings.Contains(row, "239;68;68") {
		t.Fatalf("the >_ marker wears a colour of its own: %q", row)
	}
}

// The footer's model ID is the brand piece, the same colour as the welcome
// page's Copher mark; the " Model" word that follows must stay outside that
// run. (Test stdout is not a terminal, so lipgloss strips SGR there — the
// assertion pins the composition on the same style objects, which is what
// decides the colour.)
func TestFooterModelIDIsBrandColour(t *testing.T) {
	m := overlayModel(t)
	m.model = "qwen/qwen-plus"
	foot := m.footerLine()
	brand := brandStyle.Render("qwen-plus")
	if !strings.HasPrefix(foot, brand) {
		t.Fatalf("the model ID must wear the brand colour, got %q", ansi.Strip(foot))
	}
	if full := brand + dimStyle.Render(" Model"); !strings.HasPrefix(foot, full) {
		t.Fatalf("the Model word must sit outside the brand run, got %q", ansi.Strip(foot))
	}
	if stripped := ansi.Strip(foot); !strings.HasPrefix(stripped, "qwen-plus Model") {
		t.Fatalf("the footer lost its model piece: %q", stripped)
	}
}

// A light grey slab over a dark terminal screen glares like a hole punched in
// the frame. The plate therefore has a dark shade — dark grey with light ink —
// that applyInputPlate swaps in when the host terminal reports a dark
// background, and the placeholder follows the same shade.
func TestInputPlateHasADarkShade(t *testing.T) {
	// The other tests in this file read the light default; go back to it even
	// if this one fails midway through.
	t.Cleanup(func() { applyInputPlate(false) })

	applyInputPlate(true)
	if bg := inputPlate.GetBackground(); bg != inputPlateBGDark {
		t.Fatalf("the dark plate lost its grey: %q", bg)
	}
	if fg := inputPlate.GetForeground(); fg != inputPlateInkDark {
		t.Fatalf("the dark plate must carry light ink: %q", fg)
	}
	// The empty-state hint travels with the slab, both as a colour and as a
	// background — the box is composed from the same live style.
	ta := textarea.New()
	applyPlaceholder(&ta, "")
	ph := ta.FocusedStyle.Placeholder
	if ph.GetForeground() != lipgloss.Color("#A1A1AA") {
		t.Fatalf("the hint must lighten on the dark plate: %q", ph.GetForeground())
	}
	if ph.GetBackground() != inputPlateBGDark {
		t.Fatalf("the hint lost the plate's dark background: %q", ph.GetBackground())
	}
	if m := overlayModel(t); !strings.Contains(ansi.Strip(m.View()), ">_ Ask anything") {
		t.Fatal("the composer must keep its shape whatever the shade")
	}

	// An explicit theme muted colour still outranks the shade's own default.
	applyPlaceholder(&ta, "#123456")
	if fg := ta.FocusedStyle.Placeholder.GetForeground(); fg != lipgloss.Color("#123456") {
		t.Fatalf("theme muted must outrank the plate default: %q", fg)
	}

	applyInputPlate(false)
	if bg := inputPlate.GetBackground(); bg != lipgloss.Color("#D7D7D7") {
		t.Fatalf("the light shade did not come back: %q", bg)
	}
	applyPlaceholder(&ta, "")
	if fg := ta.FocusedStyle.Placeholder.GetForeground(); fg != lipgloss.Color("#4B5563") {
		t.Fatalf("the light plate lost its dark hint: %q", fg)
	}
}

// Without a terminal to ask (tests, piped output) the dark query has nothing
// to answer — the light shade must stand, not termenv's silent "black".
func TestPlateStaysLightWithoutATerminal(t *testing.T) {
	if terminalDarkBackground() {
		t.Fatal("a colourless output must not be read as a dark terminal")
	}
}

// The amber is the record that a thought happened, not a "this one is running"
// light: a step behind the current one keeps it when the turn moves on, and so
// does a resumed history session, whose stored thoughts carry no timestamp.
func TestEveryFinishedThoughtKeepsItsAmber(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.busy = true
	m.messages = []tb{
		{body: "pondered one", isReason: true, meta: "for 3s", open: true},
		{body: "an answer between the steps"},
		{body: "pondered two", isReason: true, meta: "for 9s", open: true},
		{body: "a thought from a resumed session", isReason: true},
	}
	m.render()
	frame := strings.Join(m.viewport.lines, "\n")
	want := []string{
		busyStyle.Render("✻ Thought for 3s"),
		busyStyle.Render("✻ Thought for 9s"),
		busyStyle.Render("✻ Thought"),
	}
	for _, w := range want {
		if !strings.Contains(frame, w) {
			t.Fatalf("%q lost its working amber: %q", ansi.Strip(w), ansi.Strip(frame))
		}
	}
	m.busy = false
	m.render()
	frame = strings.Join(m.viewport.lines, "\n")
	for _, w := range want {
		if !strings.Contains(frame, w) {
			t.Fatalf("a finished turn stopped colouring its thoughts: %q", ansi.Strip(frame))
		}
	}
}

// Every thought of a running turn used to be marked live, so a step that
// finished minutes ago still spun next to the one actually working. Only the
// trail's newest segment streams; the one behind it settles into the static
// amber label.
func TestRunningTrailSpinsOnlyItsNewestThought(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.busy = true
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "first step pondered"},
		{kind: "text", text: "an answer between the steps"},
		{kind: "reason", text: "second step pondering"},
	}
	m.render()
	frame := strings.Join(m.viewport.lines, "\n")
	if n := strings.Count(frame, "Thinking…"); n != 1 {
		t.Fatalf("%d thoughts still spin, want the newest one only: %q", n, ansi.Strip(frame))
	}
	if !strings.Contains(frame, busyStyle.Render("✻ Thought")) {
		t.Fatalf("the finished thought lost its amber: %q", frame)
	}
}

// A long tool call or a slow first token leaves the transcript with nothing
// moving on it, which reads as a dead session. The turn therefore keeps a
// heartbeat of its own — the app saying it is working, a row of squares
// breathing, what it is waiting on, and how long — and it lives in a fixed row
// above the composer rather than at the bottom of the transcript: an answer
// that streams is exactly what pushed that row off the screen, so the one line
// saying the program is alive was the line that kept disappearing.
func TestBusyTurnKeepsAHeartbeatRowAboveTheComposer(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "an answer"}}
	m.render()
	if rows := frameRows(m.View()); len(findRows(rows, "Copher Working")) != 0 {
		t.Fatalf("an idle frame shows a running-task row: %q", strings.Join(rows, "\n"))
	}

	m.busy = true
	m.turnStart = time.Now().Add(-12 * time.Second)
	m.liveTrail = []turnSeg{{kind: "tool", text: "run tests"}}
	m.spinIdx = 0
	m.render()
	rows := frameRows(m.View())
	at := findRows(rows, "Copher Working")
	if len(at) != 1 {
		t.Fatalf("%d heartbeat rows, want the one fixed row: %q", len(at), strings.Join(rows, "\n"))
	}
	tail := rows[at[0]]
	for _, want := range []string{"Copher Working", "执行工具中", "12s"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("the heartbeat row is missing %q: %q", want, tail)
		}
	}
	if !strings.Contains(m.liveRow(), busyStyle.Render("Copher Working")) {
		t.Fatalf("the heartbeat row lost the working amber: %q", m.liveRow())
	}
	// The heartbeat block is one fixed-width row of squares between "Copher
	// Working" and the phase. The shade inside it moves; its width does not, so
	// the words after it never slide.
	if n := lipgloss.Width(breathRow(0)); n != breathWidth {
		t.Fatalf("breathRow is %d cells, want %d", n, breathWidth)
	}
	// Several small squares, not one bar: one cell of page shows between them.
	if got := stripANSI(breathRow(0)); got != "█ █ █ █ █ █" {
		t.Fatalf("the pulse is not six separated squares: %q", got)
	}
	// A dark page and a light one breathe in their own ink: the light ramp ends
	// near black and the dark ramp near white, so neither can wear the other's.
	wasDark := plateDark
	applyInputPlate(true)
	darkPulse := breathRow(0)
	applyInputPlate(false)
	lightPulse := breathRow(0)
	applyInputPlate(wasDark)
	if darkPulse == lightPulse {
		t.Fatal("the breath wears one ramp on both page shades")
	}
	row := rows[at[0]]
	iWork := strings.Index(row, "Copher Working")
	iPulse := strings.Index(row, "█")
	iPhase := strings.Index(row, "执行工具中")
	if iWork < 0 || iPulse < 0 || iPhase < 0 || iWork > iPulse || iPulse > iPhase {
		t.Fatalf("the heartbeat order is not Working, pulse, phase: %q", row)
	}
	// It is chrome, not content: the transcript itself carries no copy of it, so
	// a click on it selects nothing and the whole-transcript copy skips it.
	if n := len(findRows(frameRows(strings.Join(m.plainLines, "\n")), "Copher Working")); n != 0 {
		t.Fatalf("%d heartbeat rows inside the transcript, want none", n)
	}
	// And it sits where the composer's fixed rows begin. The row under the
	// heartbeat is the notice row, blank while there is nothing to report: the
	// heartbeat is not to be glued to the answer above it. Under that is the hint
	// — the keys, the workspace, the file tally — the row that sits against the
	// plate.
	below := at[0] + 1
	if rows[below] != "" {
		t.Fatalf("the row under the heartbeat is %q, want the blank notice row", rows[below])
	}
	if h := rows[below+1]; !strings.Contains(h, "Esc 中断") {
		t.Fatalf("the row under the notice is %q, want the mid-turn hint", h)
	}
	if got, want := below+1, m.composerFieldTop-composerFieldRow-1; got != want {
		t.Fatalf("the hint row is at %d, want it against the composer at %d", got, want)
	}
	// A notice takes the row it already owns rather than asking for one of its
	// own: the composer must not move while a notice is on and off screen.
	before := len(rows)
	m.note("已复制到剪贴板")
	noted := frameRows(m.View())
	if len(noted) != before {
		t.Fatalf("a notice changed the frame height: %d rows, was %d", len(noted), before)
	}
	if n := len(findRows(noted, "已复制到剪贴板")); n != 1 {
		t.Fatalf("%d notice rows, want one: %q", n, strings.Join(noted, "\n"))
	}
	if got := findRows(noted, "Copher Working"); len(got) != 1 || got[0] != at[0] {
		t.Fatalf("the heartbeat moved when a notice arrived: %v, was %v", got, at)
	}
	m.status.at = time.Now().Add(-noticeAfter - time.Second)
	if n := len(findRows(frameRows(m.View()), "已复制到剪贴板")); n != 0 {
		t.Fatalf("%d notice rows after the notice expired, want none", n)
	}
	// Growing the transcript does not move it: the row the user reads to tell a
	// long tool call from a hang stays put while everything above it scrolls.
	anchored := at[0]
	m.push(strings.Repeat("more of the same answer\n", 40))
	after := frameRows(m.View())
	if got := findRows(after, "Copher Working"); len(got) != 1 || got[0] != anchored {
		t.Fatalf("the heartbeat moved from row %d as the transcript grew: %v", anchored, got)
	}
	if len(after) != len(rows) {
		t.Fatalf("the frame changed height: %d rows, was %d", len(after), len(rows))
	}

	// The tick breathes: that is what proves the task did not stall. One tick
	// moves the wave, and the row it paints is the one the model now shows.
	first := m.liveRow()
	m.update(tickMsg(time.Now()))
	if m.spinIdx != 1 {
		t.Fatalf("the tick did not advance the animation: %d", m.spinIdx)
	}
	if breathRow(0) == breathRow(1) {
		t.Fatal("the wave did not move between two ticks")
	}
	if !strings.Contains(m.liveRow(), breathRow(1)) {
		t.Fatalf("the heartbeat did not advance to the next breath: %q", m.liveRow())
	}
	// And it breathes in a fixed row, so the words after it stay put: the block
	// keeps one width and the frame does not jitter.
	if lipgloss.Width(m.liveRow()) != lipgloss.Width(first) {
		t.Fatalf("the breath changed the block's width: %q vs %q", m.liveRow(), first)
	}
	for step := 0; step <= 2*breathPeriod; step++ {
		if n := lipgloss.Width(breathRow(step)); n != breathWidth {
			t.Fatalf("breathRow(%d) is %d cells, want %d", step, n, breathWidth)
		}
	}
	// The wave is periodic: after one whole breath the row reads as it did.
	if breathRow(0) != breathRow(breathPeriod) {
		t.Fatal("one breath did not return the row to its first shade")
	}
	// The turn ending takes the row with it, and the blank line it lived on is
	// the separator again rather than a leftover.
	m.busy = false
	m.render()
	if n := len(findRows(frameRows(m.View()), "Copher Working")); n != 0 {
		t.Fatalf("%d heartbeat rows after the turn, want none", n)
	}
}

// frameRows splits a rendered frame into its rows, stripped of colour.
func frameRows(frame string) []string {
	rows := strings.Split(frame, "\n")
	for i, r := range rows {
		rows[i] = strings.TrimRight(stripANSI(r), " ")
	}
	return rows
}

// findRows lists the rows carrying a piece of text.
func findRows(rows []string, want string) []int {
	var at []int
	for i, r := range rows {
		if strings.Contains(r, want) {
			at = append(at, i)
		}
	}
	return at
}
