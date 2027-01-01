package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"copher/internal/config"
	"copher/internal/core"
)

// captureClipboard swaps the clipboard sink for the test's lifetime and hands
// back what the next copy puts there.
func captureClipboard(t *testing.T) func() string {
	t.Helper()
	old := clipboardWrite
	var got string
	clipboardWrite = func(s string) error { got = s; return nil }
	t.Cleanup(func() { clipboardWrite = old })
	return func() string { return got }
}

// A collapsed thinking block shows two stub rows; the content the user wants
// is exactly the part not on screen. Right-click therefore copies the raw
// thinking, and the collapsed header row is enough to aim at.
func TestRightClickCopiesCollapsedThinking(t *testing.T) {
	m := overlayModel(t)
	m.messages = []tb{{body: "hidden pondering\nsecond line", isReason: true, open: false, meta: "for 3s"}}
	m.render()
	taken := captureClipboard(t)
	head := -1
	for _, r := range m.ranges {
		if r.isReason {
			head = r.start
		}
	}
	if head < 0 {
		t.Fatal("the thinking block lost its range")
	}
	m.copyBlockAt(head)
	if want := "hidden pondering\nsecond line"; taken() != want {
		t.Fatalf("the collapsed copy must carry the raw body:\n got %q\nwant %q", taken(), want)
	}
}

// An open thinking block keeps the same rule — the raw body, without the
// quoted │ borders a drag-selection would include.
func TestRightClickCopiesOpenThinkingRaw(t *testing.T) {
	m := overlayModel(t)
	m.messages = []tb{{body: "plain pondering", isReason: true, open: true}}
	m.render()
	taken := captureClipboard(t)
	for _, r := range m.ranges {
		if r.isReason {
			m.copyBlockAt(r.start)
			break
		}
	}
	if got := taken(); got != "plain pondering" {
		t.Fatalf("open blocks copy raw too, borders stripped: %q", got)
	}
}

// The streaming block is under the pointer as often as any finished one, and
// its raw text lives in the live trail, not m.messages.
func TestRightClickCopiesLiveThinking(t *testing.T) {
	m := overlayModel(t)
	m.busy = true
	m.liveTrail = []turnSeg{{kind: "reason", text: "streaming pondering"}, {kind: "text", text: "answer"}}
	m.render()
	taken := captureClipboard(t)
	head := -1
	for _, r := range m.ranges {
		if r.isReason {
			head = r.end
		}
	}
	if head < 0 {
		t.Fatal("the live thinking block lost its range")
	}
	m.copyBlockAt(head)
	if got := taken(); got != "streaming pondering" {
		t.Fatalf("the live block copied %q", got)
	}
}

// A turn can hold several thoughts, and the right-click copies the one under the
// pointer — not whatever thought streamed last.
func TestRightClickCopiesTheLiveThoughtUnderThePointer(t *testing.T) {
	m := overlayModel(t)
	m.busy = true
	m.liveDefault = true
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "第一段思考\n它的第二行"},
		{kind: "text", text: "半成的回答"},
		{kind: "reason", text: "第二段思考\n它的第二行"},
	}
	m.render()
	taken := captureClipboard(t)
	heads := []int{}
	for _, r := range m.ranges {
		if r.isReason && r.idx == liveReasonIdx {
			heads = append(heads, r.end)
		}
	}
	if len(heads) != 2 {
		t.Fatalf("the trail drew %d thinking blocks, want two", len(heads))
	}
	m.copyBlockAt(heads[1])
	if got := taken(); got != "第二段思考\n它的第二行" {
		t.Fatalf("the second thought copied %q", got)
	}
	m.copyBlockAt(heads[0])
	if got := taken(); got != "第一段思考\n它的第二行" {
		t.Fatalf("the first thought copied %q", got)
	}
}

// The welcome panel belongs to no block; a right-click on it used to do
// nothing at all. Now it copies everything on screen.
func TestRightClickOnWelcomeCopiesThePanel(t *testing.T) {
	m := overlayModel(t)
	m.messages = nil
	m.render()
	taken := captureClipboard(t)
	m.copyBlockAt(len(m.plainLines) - 1)
	if !strings.Contains(taken(), "Copher brings AI power, Empowering you.") {
		t.Fatalf("right-click on the welcome panel copied %q", taken())
	}
}

func pickerKeys(m *fullModel, s string) {
	for _, r := range s {
		m.update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

// The /session picker's d → confirm → delete round trip: d arms (and never
// leaks into the filter box), y deletes for good, and any move disarms.
func TestSessionPickerDeleteArmsConfirmsAndDeletes(t *testing.T) {
	m := overlayModel(t)
	m.openSessionPicker()
	if m.picker == nil || m.picker.kind != "session" {
		t.Fatal("the session picker did not open")
	}
	victim, victimIdx := "", -1
	for i, it := range m.picker.items {
		if it.value != m.sid {
			victim, victimIdx = it.value, i
			break
		}
	}
	m.picker.sel = victimIdx

	pickerKeys(m, "d")
	if !m.picker.pendingDel {
		t.Fatal("d did not arm the delete")
	}
	if m.textarea.Value() != "" {
		t.Fatalf("the arming key leaked into the filter: %q", m.textarea.Value())
	}
	if head := ansi.Strip(m.pickerView()); !strings.Contains(head, "按 y 确认删除") {
		t.Fatalf("the title line does not ask for confirmation: %q", head)
	}

	// y fires: the row is gone from the picker and from the store.
	pickerKeys(m, "y")
	if m.picker.pendingDel {
		t.Fatal("the delete stayed armed after y")
	}
	for _, it := range m.picker.items {
		if it.value == victim {
			t.Fatal("the deleted session is still offered")
		}
	}
	list, _, err := m.app.Sessions.List(context.Background(), "", "", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == victim {
			t.Fatal("the session row survived in the store")
		}
	}

	// A move between arming and confirming disarms: the confirmation always
	// speaks of the highlighted row.
	if len(m.picker.items) > 1 {
		m.picker.sel = 0
		pickerKeys(m, "d")
		if !m.picker.pendingDel {
			t.Fatal("rearming failed")
		}
		m.update(tea.KeyMsg{Type: tea.KeyDown})
		if m.picker.pendingDel {
			t.Fatal("moving the highlight must disarm")
		}
		// Esc backs out of the confirmation, not out of the picker.
		pickerKeys(m, "d")
		m.update(tea.KeyMsg{Type: tea.KeyEscape})
		if m.picker == nil || m.picker.pendingDel {
			t.Fatal("Esc must disarm first")
		}
	}
}

// The conversation on screen refuses its own deletion — m.sid, the watch
// loop and the live engine all point at it.
func TestSessionPickerRefusesCurrentSession(t *testing.T) {
	m := overlayModel(t)
	m.openSessionPicker()
	for i, it := range m.picker.items {
		if it.value == m.sid {
			m.picker.sel = i
			break
		}
	}
	pickerKeys(m, "dy")
	if m.status.text == "" || !strings.Contains(m.status.text, "当前会话不可删除") {
		t.Fatalf("the refusal vanished: %q", m.status.text)
	}
	list, _, err := m.app.Sessions.List(context.Background(), "", "", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == m.sid {
			return // still there
		}
	}
	t.Fatal("the current session was deleted")
}

// The model picker carries the same verb: d arms, y writes the deletion back to
// the global config and reloads, and the row disappears with it.
func TestModelPickerDeleteArmsConfirmsAndWritesConfig(t *testing.T) {
	m := modelPickerFixture(t)
	if !pickerSelect(m, "demo/alpha") {
		t.Fatal("demo/alpha is not offered")
	}

	pickerKeys(m, "d")
	if !m.picker.pendingDel {
		t.Fatal("d did not arm the delete in the model picker")
	}
	if m.textarea.Value() != "" {
		t.Fatalf("the arming key leaked into the filter: %q", m.textarea.Value())
	}
	if head := ansi.Strip(m.pickerView()); !strings.Contains(head, "按 y 确认删除「demo/alpha」") {
		t.Fatalf("the title line does not name the victim: %q", head)
	}

	pickerKeys(m, "y")
	if _, ok := m.app.Providers.Model("demo/alpha"); ok {
		t.Fatal("the deleted model is still in the catalogue")
	}
	if m.picker == nil {
		t.Fatal("the picker closed on a delete that left models behind")
	}
	if pickerSelect(m, "demo/alpha") {
		t.Fatal("the deleted model is still offered")
	}
	if !pickerSelect(m, "demo/beta") || !pickerSelect(m, "fake/echo") {
		t.Fatal("the delete took a row that should have survived")
	}
	if got := globalProviderModels(t, "demo"); got != "beta" {
		t.Fatalf("the config file still lists %q", got)
	}
	if m.status.text == "" || !strings.Contains(m.status.text, "已删除模型") {
		t.Fatalf("the delete went unannounced: %q", m.status.text)
	}
}

// The model on screen refuses its own deletion, exactly as the current
// conversation does: the running engine points at it.
func TestModelPickerRefusesCurrentModel(t *testing.T) {
	m := modelPickerFixture(t)
	m.model = "demo/alpha"
	m.openModelPicker()
	if !pickerSelect(m, "demo/alpha") {
		t.Fatal("demo/alpha is not offered")
	}
	pickerKeys(m, "dy")
	if m.status.text == "" || !strings.Contains(m.status.text, "当前模型不可删除") {
		t.Fatalf("the refusal vanished: %q", m.status.text)
	}
	if _, ok := m.app.Providers.Model("demo/alpha"); !ok {
		t.Fatal("the current model was deleted")
	}
	if got := globalProviderModels(t, "demo"); got != "alpha,beta" {
		t.Fatalf("the refusal rewrote the config anyway: %q", got)
	}
}

// A model the global file does not define cannot be deleted by rewriting it,
// and the picker says so instead of dropping a row that would come back.
func TestModelPickerCannotDeleteAForeignModel(t *testing.T) {
	m := modelPickerFixture(t)
	m.model = "demo/alpha"
	m.openModelPicker()
	if !pickerSelect(m, "fake/echo") {
		t.Fatal("the built-in model is not offered")
	}
	pickerKeys(m, "dy")
	if m.status.text == "" || !strings.Contains(m.status.text, "不在全局配置") {
		t.Fatalf("the refusal vanished: %q", m.status.text)
	}
	if _, ok := m.app.Providers.Model("fake/echo"); !ok {
		t.Fatal("a model outside the global file was taken out of the catalogue")
	}
	if !pickerSelect(m, "fake/echo") {
		t.Fatal("the row disappeared while the config still defines it")
	}
}

func modelPickerFixture(t *testing.T) *fullModel {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{
		"providers": map[string]any{
			"demo": map[string]any{"type": "fake", "models": []any{
				map[string]any{"id": "alpha", "name": "Alpha"},
				map[string]any{"id": "beta", "name": "Beta"},
			}},
		},
	})
	m := overlayModel(t)
	if err := m.reloadConfig(); err != nil {
		t.Fatal(err)
	}
	m.openModelPicker()
	if m.picker == nil || m.picker.kind != "model" {
		t.Fatal("the model picker did not open")
	}
	return m
}

// pickerSelect highlights the row for a reference and reports whether it exists.
func pickerSelect(m *fullModel, ref string) bool {
	for i, it := range m.picker.items {
		if it.value == ref {
			m.picker.sel = i
			return true
		}
	}
	return false
}

// ---- drag-selection highlighting ----

// forceColor makes lipgloss emit real SGRs. With no TTY the default profile
// is Ascii and every style renders plain — which would hide exactly the
// escape sequences a selection highlight lives on.
func forceColor(t *testing.T) {
	t.Helper()
	r := lipgloss.DefaultRenderer()
	old := r.ColorProfile()
	r.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { r.SetColorProfile(old) })
}

// Reverse video around a styled line dies at the first inner reset: the dim
// │ prefix of a quoted thought used to cancel the highlight two cells in,
// leaving whole thinking rows unmarked while a plain answer row lit up. Every
// reset must hand the reverse back to the rest of the line.
func TestSelRenderSurvivesInnerResets(t *testing.T) {
	forceColor(t)
	in := "\x1b[2m│ \x1b[0mpondering the weather\x1b[0m"
	out := selRender(in)
	if !strings.HasPrefix(out, "\x1b[7m") {
		t.Fatalf("the line does not start inverted: %q", out)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(out, "\x1b[7m"), "\x1b[0m")
	for i, part := range strings.Split(body, "\x1b[0m") {
		if i == 0 {
			continue // only resets inside the body need the re-enable
		}
		if !strings.HasPrefix(part, "\x1b[7m") {
			t.Fatalf("reverse was not re-enabled after reset %d: %q", i, body)
		}
	}
	if ansi.Strip(out) != ansi.Strip(in) {
		t.Fatalf("the highlight changed the text: %q", ansi.Strip(out))
	}
	if !strings.Contains(out, "\x1b[2m") {
		t.Fatalf("the inner dim colour was thrown away: %q", out)
	}
	// The unstyled fast path must highlight too.
	if !strings.Contains(selRender("plain row"), "\x1b[7m") {
		t.Fatal("a plain row lost its highlight")
	}
}

// The copy used to erase the only evidence of itself: the release rebuilt the
// transcript without the highlight, leaving just "copied N lines" in the hint
// row, so the rows the clipboard took were invisible the moment they were
// taken. The range now stays inverted until the next press or keystroke.
func TestReleaseKeepsTheCopiedRowsHighlighted(t *testing.T) {
	forceColor(t)
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "alpha block"}, {body: "beta block"}}
	m.viewport.Height = 40
	m.render()
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 0, Y: viewportScreenTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 60, Y: viewportScreenTop + 2})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 60, Y: viewportScreenTop + 2})
	if got := taken(); !strings.Contains(got, "alpha block") || !strings.Contains(got, "beta block") {
		t.Fatalf("the drag copied %q", got)
	}
	lit := 0
	for _, l := range m.viewport.lines {
		if strings.Contains(l, "\x1b[7m") {
			lit++
		}
	}
	if lit < 2 {
		t.Fatalf("the release left %d highlighted rows, want the copied ones", lit)
	}
	if h := ansi.Strip(m.liveHints()); !strings.Contains(h, "已选中") {
		t.Fatalf("the hint does not name the held selection: %q", h)
	}
	// The next keystroke is the person moving on: it takes the highlight down.
	m.update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	for _, l := range m.viewport.lines {
		if strings.Contains(l, "\x1b[7m") {
			t.Fatalf("a keystroke left the highlight up: %q", l)
		}
	}
}

// A fresh press retires the highlight too: the next drag must start from a
// clean frame instead of inheriting the last copy's rows.
func TestPressDropsTheHeldHighlight(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "alpha block"}, {body: "beta block"}}
	m.viewport.Height = 40
	m.render()
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 0, Y: viewportScreenTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 60, Y: viewportScreenTop})
	if !m.selHold {
		t.Fatal("the release did not hold the selection")
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 2, Y: viewportScreenTop + 2})
	if m.selHold {
		t.Fatal("a new press kept the old highlight")
	}
	for _, l := range m.viewport.lines {
		if strings.Contains(l, "\x1b[7m") {
			t.Fatalf("the old highlight survived the press: %q", l)
		}
	}
}

// A drag across the transcript highlights every row of a thinking block —
// the block whose rows are the most heavily styled — without disturbing what
// the release copies.
func TestDragHighlightsThinkingRows(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages = []tb{
		{body: "pondering one\npondering two", isReason: true, open: true},
		{body: "the answer body"},
	}
	m.render()
	if len(m.ranges) < 2 || !m.ranges[0].isReason {
		t.Fatal("the thinking block lost its range")
	}
	r := m.ranges[0]
	m.selActive, m.selOv = true, false
	m.selStart, m.selEnd = r.start, r.end
	// The drag spans past the row ends: the rows are whole because the pointer
	// crossed them whole, which is what a per-character selection needs.
	m.selX, m.selEndX = 0, 1000
	m.render()
	for i := r.start; i <= r.end; i++ {
		if !strings.Contains(m.viewport.lines[i], "\x1b[7m") {
			t.Fatalf("row %d of the thinking block is not highlighted: %q", i, m.viewport.lines[i])
		}
	}
	taken := captureClipboard(t)
	m.copyLines(r.start, r.end, true)
	if !strings.Contains(taken(), "pondering one") {
		t.Fatalf("the copy changed with the highlight: %q", taken())
	}
}

// An empty transcript's welcome panel is selectable — the drag that copies it
// in full has to light it up too.
func TestDragHighlightsWelcomePanel(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages, m.liveTrail = nil, nil
	m.render()
	m.selActive, m.selOv = true, false
	m.selStart, m.selEnd = 0, len(m.viewport.lines)-1
	m.selX, m.selEndX = 0, 1000
	m.render()
	lit := 0
	for _, l := range m.viewport.lines {
		if strings.Contains(l, "\x1b[7m") {
			lit++
		}
	}
	if lit == 0 {
		t.Fatal("the welcome panel shows no selection")
	}
}

// Drags that finish above where they started are drags too: the highlight
// (and the row count in the hint) must order the ends, not assume them.
func TestUpwardDragHighlights(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "a plain answer line"}, {body: "second block"}}
	m.render()
	m.selActive, m.selOv = true, false
	m.selStart, m.selEnd = 2, 0
	// Pressed at the left edge of row 2, released past the right edge of row 0:
	// an upward drag keeps the row it started on from the press column down to
	// the row it ended on up to the release column.
	m.selX, m.selEndX = 0, 30
	m.render()
	for _, i := range []int{0, 2} {
		if !strings.Contains(m.viewport.lines[i], "\x1b[7m") {
			t.Fatalf("row %d of an upward drag is not highlighted: %q", i, m.viewport.lines[i])
		}
	}
}

// A drag inside the session picker lights the rows it covers. Overlay rows
// never carried the highlight at all: the drag was invisible until the
// release copied.
func TestPickerDragHighlightsRows(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.openSessionPicker()
	if m.picker == nil || len(m.picker.items) < 3 {
		t.Fatal("the session picker did not open")
	}
	m.pickerView() // populate ovPlain the way a press would
	m.selActive, m.selOv = true, true
	m.selStart, m.selEnd = 1, 3
	// Past the dialog's own margin on both sides, so the drag covers the rows
	// whole the way a pointer crossing them does.
	m.selX, m.selEndX = 2, 1000
	view := m.pickerView()
	if strings.Count(view, "\x1b[7m") < 3 {
		t.Fatalf("the dragged-over rows are not highlighted: %q", ansi.Strip(view))
	}
	// The same rows as text: the highlight must not eat the labels.
	if view == "" || len(m.ovPlain) < 4 || m.ovPlain[1] == "" {
		t.Fatal("the picker rows vanished with the highlight")
	}
	plain := ansi.Strip(view)
	if !strings.Contains(plain, m.picker.items[0].label) && !strings.Contains(plain, "(untitled)") {
		t.Fatalf("a highlighted picker row lost its text: %q", plain)
	}
}

// The empty screen shows the block-capital wordmark in black and no dialog
// frame: the greeting stays selectable and copyable, and the model-and-
// directory line is gone — the footer already names the model.
func TestWelcomeIsABigLogoNotABox(t *testing.T) {
	m := overlayModel(t)
	m.messages, m.liveTrail = nil, nil
	m.render()
	joined := strings.Join(m.plainLines, "\n")
	logo := ansi.Strip(strings.Join(copherLogoRows(), "\n"))
	if !strings.Contains(logo, "█") {
		t.Fatalf("the block wordmark is empty:\n%s", logo)
	}
	if !strings.Contains(joined, strings.TrimRight(strings.Split(logo, "\n")[0], " ")) {
		t.Fatalf("the block wordmark is missing from the welcome panel:\n%s", joined)
	}
	if strings.Contains(joined, "╭") || strings.Contains(joined, "╯") {
		t.Fatalf("a border box survived the redesign:\n%s", joined)
	}
	if !strings.Contains(joined, "Copher brings AI power, Empowering you.") {
		t.Fatalf("the greeting vanished:\n%s", joined)
	}
	if strings.Contains(joined, "model:") || strings.Contains(joined, "directory:") {
		t.Fatalf("the info line came back:\n%s", joined)
	}
}

// A model marked `"free": true` in the config gets a green Free tag at the
// very end of its row in /models. The tag is its own span after the desc on
// purpose: coloured text folded into desc would plant a reset inside the dim
// stretch and repaint the tail of the row in default colours.
func TestModelPickerShowsFreeTag(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	fake := m.app.Cfg.Providers["fake"]
	fake.Models = append(fake.Models, config.ModelConfig{ID: "free-model", Name: "Freebie", Free: true})
	m.app.Cfg.Providers["fake"] = fake
	if err := m.app.Providers.Reload(m.app.Cfg); err != nil {
		t.Fatal(err)
	}
	m.openModelPicker()
	if m.picker == nil || m.picker.kind != "model" {
		t.Fatal("the model picker did not open")
	}
	var found bool
	for _, it := range m.picker.items {
		if it.value == "fake/free-model" {
			found = true
			if !it.free {
				t.Fatal("the free flag did not reach the picker item")
			}
		}
	}
	if !found {
		t.Fatal("the free model is not in the picker")
	}
	view := m.pickerView()
	var raw string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "free-model") {
			raw = l
		}
	}
	if raw == "" {
		t.Fatalf("the free model row is not drawn: %q", ansi.Strip(view))
	}
	// The tag must carry the picker's own green: ask addStyle what it
	// actually emits under this colour profile rather than hardcoding bytes.
	tag := addStyle.Render("  Free")
	if sgr := tag[:strings.Index(tag, "F")]; !strings.Contains(raw, sgr) {
		t.Fatalf("the Free tag is not green: %q", raw)
	}
	// The box pads the row and closes it with a border; what remains before
	// the padding must end in the tag.
	if tail := strings.TrimRight(ansi.Strip(raw), " │"); !strings.HasSuffix(tail, "Free") {
		t.Fatalf("Free is not at the row's end: %q", tail)
	}
	// The row states what the model is, not its plumbing: no ctx/out numbers.
	if all := ansi.Strip(view); strings.Contains(all, "ctx:") || strings.Contains(all, "out:") {
		t.Fatalf("window sizes leaked back into the list: %q", all)
	}
	// A model without the flag keeps its row plain.
	for _, l := range strings.Split(ansi.Strip(view), "\n") {
		if strings.Contains(l, "fake/echo") && strings.Contains(l, "Free") {
			t.Fatalf("the unmarked model picked up a Free tag: %q", l)
		}
	}
	// A reference long enough to crowd out the tag must still show it: the
	// description gives way, the Free marker does not. The name is not
	// repeated either when the reference already contains it.
	long := m.app.Cfg.Providers["fake"]
	long.Models = append(long.Models, config.ModelConfig{
		ID: "XingChenAGI/Xing4.0-29B", Name: "XingChenAGI/Xing4.0-29B", Free: true,
	})
	m.app.Cfg.Providers["fake"] = long
	if err := m.app.Providers.Reload(m.app.Cfg); err != nil {
		t.Fatal(err)
	}
	m.openModelPicker()
	view = m.pickerView()
	var raw2 string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "Xing4.0") {
			raw2 = l
		}
	}
	if raw2 == "" {
		t.Fatal("the long free model is not drawn")
	}
	if tail := strings.TrimRight(ansi.Strip(raw2), " │"); !strings.HasSuffix(tail, "Free") {
		t.Fatalf("the tag was truncated off the long row: %q", tail)
	}
}

// ---- footer token spend ----

// The line under the composer shows what the conversation has spent: one exact,
// thousands-grouped count, because ↑/↓ in front of rounded 12.8k reads as
// decoration. The directory that used to sit before it is gone from this row —
// the footer was where a narrow terminal ran out of room first, and the path and
// the file tally were the pieces always lost, so they moved up to the hint row
// (see TestHintRowCarriesWorkspaceAndTally).
func TestFooterShowsTokenSpend(t *testing.T) {
	m := overlayModel(t)
	m.usage = core.Usage{Input: 12800, Output: 5900}
	line := ansi.Strip(m.footerLine())
	if iSpend := strings.Index(line, "18,700 tokens"); iSpend < 0 {
		t.Fatalf("spend missing: %q", line)
	}
	if p := displayPath(m.cwd()); p != "" && strings.Contains(line, p) {
		t.Fatalf("the workspace path is still on the footer row: %q", line)
	}
	// A fresh session has spent nothing: no piece, not a "0 tokens" nag.
	m.usage = core.Usage{}
	if strings.Contains(ansi.Strip(m.footerLine()), " tokens") {
		t.Fatal("an untouched session shows a token piece")
	}
	// Grouping every three digits, down to the single count that needs none.
	for n, want := range map[int]string{
		999: "999 tokens", 1000: "1,000 tokens", 12345: "12,345 tokens",
		2_500_000: "2,500,000 tokens",
	} {
		if got := fmtTokenTotal(n); got != want {
			t.Fatalf("fmtTokenTotal(%d) = %s, want %s", n, got, want)
		}
	}
}

// A drag whose pointer wanders above the transcript used to park -1 in
// selEnd: the ordered highlight pass indexed it straight into the line slice
// and killed the program mid-motion ("index out of range [-1]" in render).
// The edge now stops at the frame, and render survives even a stale -1.
func TestDragOverHeaderDoesNotPanic(t *testing.T) {
	m := overlayModel(t)
	m.messages = []tb{{body: "first block"}, {body: "second block"}}
	m.render()
	m.selActive, m.selOv = true, false
	m.selStart, m.selEnd, m.selX = 1, 1, 5
	// vpTop is unset in tests, so the header fallback starts at row 4.
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 5, Y: 1})
	if m.selEnd != 1 {
		t.Fatalf("the edge followed the pointer out of the frame: %d", m.selEnd)
	}
	m.selEnd = -1 // stale state from any future path must not crash the frame
	m.render()
}

// Releasing above the frame finishes the drag at its last covered row — the
// selection the user made is not thrown away because the button came up over
// the header.
func TestReleaseAboveHeaderKeepsDrag(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "alpha block"}, {body: "beta block"}}
	m.render()
	m.selActive, m.selOv = true, false
	m.selStart, m.selEnd, m.selX, m.selEndX = 0, 2, 0, 200
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 200, Y: 1})
	if !strings.Contains(taken(), "beta block") {
		t.Fatalf("releasing above the frame lost the drag: %q", taken())
	}
}

// The typed text used to be untouchable in the app's own selection mode: a drag
// below the viewport fell through with nothing selectable, because the
// composer's rows are not part of the transcript's line numbering. A drag on
// the plate now copies exactly what was typed, marker and padding aside.
func TestDragOnComposerCopiesTheTypedText(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.textarea.SetValue("first typed line\nsecond typed line")
	m.View()
	if m.composerLineAt(m.composerFieldTop) != 0 {
		t.Fatalf("the field does not start where View says it does: top=%d", m.composerFieldTop)
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 4, Y: m.composerFieldTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 4, Y: m.composerFieldTop + 1})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 60, Y: m.composerFieldTop + 1})
	got := taken()
	if !strings.Contains(got, "first typed line") || !strings.Contains(got, "second typed line") {
		t.Fatalf("the composer drag copied %q", got)
	}
	if strings.Contains(got, ">_") {
		t.Fatalf("the drag copied the prompt marker: %q", got)
	}
}

// An empty field draws the placeholder, and the placeholder is not the user's
// text: a drag there has nothing to hand over, so the plate stays inert.
func TestDragOnEmptyComposerCopiesNothing(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.View()
	if m.composerLineAt(m.composerFieldTop) >= 0 {
		t.Fatal("the placeholder row is selectable")
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 2, Y: m.composerFieldTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 30, Y: m.composerFieldTop})
	if got := taken(); strings.Contains(got, "Ask anything") {
		t.Fatalf("the drag copied the placeholder: %q", got)
	}
}

// Right-click copies the whole block under the pointer everywhere else, and the
// composer is no exception: one click takes the entire field.
func TestRightClickOnComposerCopiesTheWholeField(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.textarea.SetValue("one line of text")
	m.View()
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonRight, X: 4, Y: m.composerFieldTop})
	if got := taken(); !strings.Contains(got, "one line of text") {
		t.Fatalf("right-click on the composer copied %q", got)
	}
}

// Three characters of a sentence must not copy the sentence: the highlight and
// the clipboard both follow the cells the pointer crossed, on every surface.
func TestDragCopiesOnlyTheCrossedCells(t *testing.T) {
	forceColor(t)
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "the quick brown fox"}}
	m.viewport.Height = 40
	m.render()
	// vpTop is unset in tests, so the transcript starts on viewportScreenTop;
	// cells 4..9 of its first row are the word "quick" and the space after it.
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 4, Y: viewportScreenTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 10, Y: viewportScreenTop})
	line := m.viewport.lines[0]
	k := strings.Index(line, "\x1b[7m")
	if k < 0 {
		t.Fatalf("the drag shows no selection: %q", line)
	}
	if w := ansi.StringWidth(line[:k]); w != 4 {
		t.Fatalf("the highlight starts at cell %d, not where the pointer went down: %q", w, line)
	}
	rest := line[k+len("\x1b[7m"):]
	end := strings.Index(rest, "\x1b[0m")
	if end < 0 || rest[:end] != "quick " {
		t.Fatalf("the inverted window is not the crossed cells: %q", line)
	}
	if tail := rest[end+len("\x1b[0m"):]; !strings.HasPrefix(tail, "brown fox") {
		t.Fatalf("the selection did not stop where the pointer did: %q", line)
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 10, Y: viewportScreenTop})
	if got := taken(); got != "quick " {
		t.Fatalf("the drag copied %q, want the crossed cells", got)
	}
}

// The plate follows the same rule: a drag across part of what was typed takes
// those cells, the >_ marker and the slab's padding aside.
func TestDragOnComposerCopiesTheCrossedCells(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.textarea.SetValue("first typed line")
	m.View()
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: composerColOff + 2, Y: m.composerFieldTop})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: composerColOff + 6, Y: m.composerFieldTop})
	if got := taken(); got != "rst " {
		t.Fatalf("the composer drag copied %q, want the crossed cells", got)
	}
}

// A half-selected styled row has to keep both halves honest: its own colour,
// and the highlight only over the window. The reset that closes the unselected
// prefix would otherwise repaint the selected cells, and the row's trailing
// colour would bleed back into them.
func TestSelRenderRangeKeepsInnerColours(t *testing.T) {
	forceColor(t)
	const reset = "\x1b[0m"
	in := addStyle.Render("red part") + " tail"
	out := selRenderRange(in, 4, 12)
	if ansi.Strip(out) != ansi.Strip(in) {
		t.Fatalf("the cut lost text: %q", out)
	}
	k := strings.Index(out, "\x1b[7m")
	if k < 0 {
		t.Fatalf("the window is not highlighted: %q", out)
	}
	if w := ansi.StringWidth(out[:k]); w != 4 {
		t.Fatalf("the highlight starts at cell %d, not 4: %q", w, out)
	}
	if e := strings.LastIndex(out, reset); e < 0 || ansi.StringWidth(out[e+len(reset):]) != 1 {
		t.Fatalf("the row's tail stayed inside the selection: %q", out)
	}
	if colour := in[:strings.Index(in, "red")]; !strings.Contains(out, colour) {
		t.Fatalf("the row's own colour was thrown away: %q", out)
	}
}

// A resumed session is longer than the screen, and a drag used to die at its
// window's edge: the rows below the last visible line could not be reached at
// all. Dragging onto the bottom edge now pulls the transcript by a row, the
// tick keeps pulling while the pointer can go no further, and the same works at
// the top edge.
func TestDragAtTheViewportEdgeScrollsTheTranscript(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	var history []tb
	for i := 0; i < 60; i++ {
		history = append(history, tb{body: fmt.Sprintf("history line %02d", i)})
	}
	m.messages = history
	m.viewport.Height = 20
	// Read from the top of a long history, the way a scroll-up leaves it.
	m.stickBottom = false
	m.render()
	m.stickBottom = false
	m.viewport.SetYOffset(0)
	if m.viewport.YOffset != 0 {
		t.Fatalf("the window did not stay at the top: %d", m.viewport.YOffset)
	}
	top, bottom := m.lineTop(), m.lineTop()+m.viewport.Height-1

	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 0, Y: bottom - 1})
	if !m.selActive {
		t.Fatal("the press started no drag")
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 40, Y: bottom})
	if m.viewport.YOffset != 1 {
		t.Fatalf("the drag did not pull the window down: offset %d", m.viewport.YOffset)
	}
	if m.selEnd != 1+(bottom-top) {
		t.Fatalf("the drag ends on line %d, want the row the edge now shows", m.selEnd)
	}
	if m.stickBottom {
		t.Fatal("auto-follow stayed armed and will snap the window back")
	}
	// A pointer pressed against the terminal's border sends no further motion,
	// so the tick has to carry the drag on.
	m.update(dragScrollMsg(time.Now()))
	if m.viewport.YOffset != 2 || m.selEnd != 2+(bottom-top) {
		t.Fatalf("the tick stopped pulling: offset %d, end %d", m.viewport.YOffset, m.selEnd)
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 40, Y: bottom})
	// The window showed lines 0..19; the drag ended on line 20, one it never
	// had on screen.
	if got := taken(); !strings.Contains(got, "history line 10") {
		t.Fatalf("the drag never reached the rows below the screen: %q", got)
	}

	// And the top edge pulls the window the other way.
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 0, Y: top + 3})
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 0, Y: top})
	if m.viewport.YOffset != 1 {
		t.Fatalf("the drag at the top edge did not scroll up: offset %d", m.viewport.YOffset)
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 0, Y: top})
}

// plantGlobalConfig and globalProviderModels read and write the file the model
// picker edits, so a deletion test can check the config itself rather than only the
// catalogue it produced.
func plantGlobalConfig(t *testing.T, data map[string]any) string {
	t.Helper()
	path, err := config.GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func globalProviderModels(t *testing.T, pid string) string {
	t.Helper()
	path, err := config.GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	entry, ok := data["providers"].(map[string]any)[pid].(map[string]any)
	if !ok {
		return ""
	}
	var ids []string
	for _, mv := range entry["models"].([]any) {
		if mm, ok := mv.(map[string]any); ok {
			ids = append(ids, mm["id"].(string))
		}
	}
	return strings.Join(ids, ",")
}
