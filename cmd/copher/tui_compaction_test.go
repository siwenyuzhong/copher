package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"copher/internal/core"
)

// A compaction that shows up nowhere but a blip at the bottom of the screen is a
// compaction nobody believes: the summary lands, the footer goes on reading a full
// window, and the wait before the next token looks like the model stalling. So the
// progress is drawn inside the transcript, where the eye already is, and the row
// that carried the bar is the row that reports what the fold left behind.

// compactionRows returns the transcript rows that talk about a compaction, with
// the styling stripped so an assertion is about the reading and not the palette.
func compactionRows(m *fullModel) []string {
	var out []string
	for _, b := range m.messages {
		p := stripANSI(b.body)
		if strings.Contains(p, "压缩上下文") || strings.Contains(p, "上下文已压缩") || strings.Contains(p, "上下文压缩") {
			out = append(out, p)
		}
	}
	return out
}

func oneCompactionRow(t *testing.T, m *fullModel, when string) string {
	t.Helper()
	rows := compactionRows(m)
	if len(rows) != 1 {
		t.Fatalf("%s: %d compaction rows in the transcript (%v), want exactly one", when, len(rows), rows)
	}
	return rows[0]
}

// TestCompactionDrawsProgressInTheTranscript drives the messages the two watchers
// send — a start, the ticks that keep it moving, the completion — and checks the
// transcript shows a bar for a run that is nowhere near the composer, and that the
// footer's gauge is corrected by the completion rather than by the next request.
func TestCompactionDrawsProgressInTheTranscript(t *testing.T) {
	m := appModel(t)
	win := m.contextWindow()
	m.usage = core.Usage{Input: win, ContextTokens: win}
	if got := stripANSI(m.footerLine()); !strings.Contains(got, "100%") {
		t.Fatalf("a full window should read 100%% before the fold, got %q", got)
	}

	m.Update(compactMsg{active: true, tokens: 80000, n: 40, kept: 6})
	// A second start for the same run — the idle watcher and the turn watcher are
	// both subscribed while a turn runs — must not grow a second row.
	m.Update(compactMsg{active: true, tokens: 80000, n: 40, kept: 6})

	// The bar fills against how long a transcript this size was expected to take.
	m.compactStart = time.Now().Add(-10 * time.Second)
	m.Update(tickMsg(time.Now()))
	row := oneCompactionRow(t, m, "while compacting")
	if !strings.Contains(row, "▓") || !strings.Contains(row, "░") {
		t.Fatalf("the live row is not a progress bar: %q", row)
	}
	if !strings.Contains(row, "%") || !strings.Contains(row, "40 条") {
		t.Fatalf("the live row should carry the percentage and what is being folded: %q", row)
	}
	// On screen, not merely in the model's state: the row is transcript content,
	// so the frame the terminal receives is where the bar has to be.
	if frame := ansi.Strip(m.View()); !strings.Contains(frame, "正在压缩上下文") || !strings.Contains(frame, "▓") {
		t.Fatal("the rendered frame shows no compaction progress bar")
	}

	m.Update(compactMsg{tokens: 900, occ: win * 12 / 100, window: win})
	if m.compacting || m.compactBlock >= 0 {
		t.Fatalf("the row is still live after the summary landed: compacting=%v block=%d", m.compacting, m.compactBlock)
	}
	done := oneCompactionRow(t, m, "after the completion")
	if strings.Contains(done, "▓") || strings.Contains(done, "░") {
		t.Fatalf("the finished run kept a bar animating: %q", done)
	}
	if !strings.Contains(done, "上下文已压缩") || !strings.Contains(done, "剩余可用") {
		t.Fatalf("the completion row should report the window it freed: %q", done)
	}
	if frame := ansi.Strip(m.View()); !strings.Contains(frame, "剩余可用") {
		t.Fatalf("the frame after the fold should say what is left to use:\n%s", frame)
	}
	// The gauge is the other half of the same fact: a session that just emptied
	// its window has to read as empty, not as the number it had before the fold.
	if got := stripANSI(m.footerLine()); !strings.Contains(got, "12%") {
		t.Fatalf("the footer after the fold should read 12%%, got %q", got)
	}
}

// The two watchers can both report the end of a run, and a run can end without
// ever reporting a summary at all — a summarizer that failed emits a start and no
// completion. A row is closed once, and a page with no row on it stays unchanged.
func TestCompactionRowClosesOnce(t *testing.T) {
	m := appModel(t)

	// Nothing on screen: an end message belongs to no row and adds none.
	m.Update(compactEndMsg{text: "上下文压缩未完成"})
	if len(m.messages) != 0 {
		t.Fatalf("a compaction end with no live row wrote %d blocks, want none", len(m.messages))
	}

	m.Update(compactMsg{active: true, tokens: 50000})
	m.Update(compactEndMsg{text: "上下文压缩未完成"})
	row := oneCompactionRow(t, m, "after a failed run")
	if !strings.Contains(row, "上下文压缩未完成") || strings.Contains(row, "▓") {
		t.Fatalf("a run that never landed should stop its bar and say so: %q", row)
	}
	// The end of the run that follows it — an idle event for the same session —
	// finds no live row and leaves the line as it was written.
	m.Update(compactEndMsg{})
	if len(compactionRows(m)) != 1 {
		t.Fatalf("a second end message duplicated the row: %v", compactionRows(m))
	}

	// A turn that ends while a row is still live stops the bar itself.
	m.messages = nil
	m.compactBlock = -1
	m.Update(compactMsg{active: true, tokens: 50000})
	m.Update(turnDoneMsg{usage: core.Usage{Input: 10}})
	if m.compacting || m.compactBlock >= 0 {
		t.Fatal("a turn that ended left the compaction row live")
	}
}

// /compact is the answer to a full window the user can see for themselves, so the
// composer has to offer it, and an idle session with nothing to fold has to say
// why nothing moved.
func TestCompactCommandIsOffered(t *testing.T) {
	m := appModel(t)
	var names []string
	for _, n := range m.slashNames() {
		if n == "/compact" {
			names = append(names, n)
		}
	}
	if len(names) != 1 {
		t.Fatalf("/compact in the palette: %v, want exactly once", names)
	}
	if d := m.slashDesc("/compact"); d == "" {
		t.Fatal("/compact has no palette description")
	}
	m.textarea.SetValue("/compact")
	if h := stripANSI(m.liveHints()); !strings.Contains(strings.ToLower(h), "compact") {
		t.Fatalf("the palette row should describe /compact: %q", h)
	}

	// Without a session there is nothing to fold, and the gesture says so rather
	// than starting a run that has no conversation to read.
	m.sid = ""
	if m.runCommand("/compact") != "done" {
		t.Fatal("/compact on no session should finish with a note")
	}
	if m.compacting || len(m.messages) != 0 {
		t.Fatal("/compact on no session started a run")
	}
}
