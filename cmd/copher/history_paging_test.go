package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"copher/internal/core"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// A session's history is complete in the store and was cut to the last 120
// blocks on screen, silently — which read as deletion to the person scrolling
// back through it. The transcript is now a window that reaches further when
// asked, so these tests are about three things: what a load shows, that
// everything older is still reachable, and that the rows the screen is still
// writing into follow the page down instead of landing on somebody else's turn.

func historyMsgs(turns int) []*core.Message {
	var out []*core.Message
	for i := 0; i < turns; i++ {
		out = append(out, &core.Message{
			ID: "msg", SessionID: "s", Role: core.RoleUser,
			Parts:     []*core.Part{{ID: "p", Type: core.PartText, Text: fmt.Sprintf("提问 %03d", i), State: core.StateDone}},
			CreatedAt: time.Now().UTC(),
		})
		out = append(out, &core.Message{
			ID: "msg", SessionID: "s", Role: core.RoleAssistant,
			Parts:       []*core.Part{{ID: "p", Type: core.PartText, Text: fmt.Sprintf("回答 %03d", i), State: core.StateDone}},
			CreatedAt:   time.Now().UTC(),
			CompletedAt: time.Now().UTC(),
		})
	}
	return out
}

// seedHistory fills the actor behind m with turns of two-message exchanges and
// loads them the way a session switch does.
func seedHistory(t *testing.T, m *fullModel, turns int) {
	t.Helper()
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range historyMsgs(turns) {
		act.AppendMessage(msg)
	}
	m.loadHistory(act)
}

func TestLoadingALongSessionShowsAPageNotAnArbitraryCut(t *testing.T) {
	m := appModel(t)
	seedHistory(t, m, 400) // 800 blocks of history

	if len(m.messages) > histPageSize+2 {
		t.Fatalf("a load drew %d blocks, want at most a page (%d) plus its marker", len(m.messages), histPageSize)
	}
	if m.histOld <= 0 {
		t.Fatal("nothing was left to load: the window took the whole session")
	}
	head := ansi.Strip(m.messages[0].body)
	if !strings.Contains(head, "更早还有") {
		t.Fatalf("the page opens with %q, want the row that says older history exists", head)
	}
	if m.histMarker != 0 {
		t.Fatalf("marker at %d, want the transcript's first row", m.histMarker)
	}
}

// The complaint was that history could not be reached. Paging has to be able to
// reach all of it, one page at a time, with the marker gone once there is
// nothing older.
func TestEveryOlderTurnStaysReachable(t *testing.T) {
	m := appModel(t)
	seedHistory(t, m, 400)

	want := 0
	for pages := 0; pages < 50; pages++ {
		if !m.loadOlder() {
			break
		}
		want++
	}
	if m.histOld != 0 {
		t.Fatalf("%d pages in, %d messages are still unreachable", want, m.histOld)
	}
	if m.histMarker >= 0 {
		t.Fatal("the marker outlived the history it was pointing at")
	}
	// 800 messages, two blocks each: one per question and one per answer.
	if len(m.messages) != 800 {
		t.Fatalf("transcript holds %d blocks, want the whole session's 800", len(m.messages))
	}
}

// A page lands above the transcript, so every row that is addressed by number
// has to move with it. These two are the live ones: the compaction's progress
// row and a terminal command's output. Left behind, they would rewrite a block
// that belongs to an older turn and stop updating their own.
func TestPagingCarriesTheRowsStillBeingWritten(t *testing.T) {
	m := appModel(t)
	seedHistory(t, m, 400)
	m.placeCompactBlock("⚙ 压缩进度 42%")
	// The terminal command's own block: placeCompactBlock has just taken the last
	// row for the fold, and these two indexes are the ones that have to survive a
	// page landing above them.
	m.messages = append(m.messages, tb{body: "⚟ 命令输出"})
	m.termBlock = len(m.messages) - 1
	compactAt, termAt := m.compactBlock, m.termBlock

	if !m.loadOlder() {
		t.Fatal("the page refused to load")
	}
	if m.compactBlock <= compactAt || m.messages[m.compactBlock].body != "⚙ 压缩进度 42%" {
		t.Fatalf("the compaction row moved to %d and reads %q", m.compactBlock, m.messages[m.compactBlock].body)
	}
	if m.termBlock <= termAt || m.messages[m.termBlock].body != "⚟ 命令输出" {
		t.Fatalf("the terminal row moved to %d and reads %q", m.termBlock, m.messages[m.termBlock].body)
	}
	// The memo is indexed by block, so a page that slid everything down has to
	// have been rebuilt for the new shape — an entry describing the block that
	// used to sit here would draw stale text at the right index.
	if len(m.blockMemo) != len(m.messages) {
		t.Fatalf("the memo holds %d entries for %d blocks", len(m.blockMemo), len(m.messages))
	}
	if got := m.blockMemo[m.compactBlock].body; got != "⚙ 压缩进度 42%" {
		t.Fatalf("the memo at the compaction row describes %q", got)
	}
}

// Paging answers a question about the past without moving the present out from
// under the reader: what was on screen ends up just past the new page, one
// screenful away, so the next PgUp is what shows it again.
func TestPagingLeavesTheOldPageJustBelowTheNewOne(t *testing.T) {
	m := appModel(t)
	seedHistory(t, m, 400)
	m.viewport.Height = 12
	m.render()
	// Block 1 is the first row of real conversation: block 0 is the marker that
	// says there is more above it, and that is what a reader is looking at when
	// they press the key.
	before := len(m.messages)
	wantText := m.plainLines[mustBlockStart(t, m, 1)]

	if !m.loadOlder() {
		t.Fatal("the page refused to load")
	}
	if m.viewport.YOffset == 0 {
		t.Fatal("the reader was left at the top of the new page, which is a jump backwards")
	}
	shift := len(m.messages) - before
	got, ok := m.blockStart(1 + shift)
	if !ok {
		t.Fatalf("the block that was first is gone from the transcript at %d", 1+shift)
	}
	// The invariant is the one a reader feels: the line they were reading is the
	// first row past the bottom of the window, so a page up returns to it and the
	// screen in between is the older content they asked for.
	if m.plainLines[got] != wantText {
		t.Fatalf("paging left %q where the conversation used to begin, want %q", m.plainLines[got], wantText)
	}
	if m.viewport.YOffset != got-m.viewport.Height {
		t.Fatalf("paging parked the window at %d, want it to end one row before the old page (%d)",
			m.viewport.YOffset, got-m.viewport.Height)
	}
}

func mustBlockStart(t *testing.T, m *fullModel, idx int) int {
	t.Helper()
	line, ok := m.blockStart(idx)
	if !ok {
		t.Fatalf("the transcript has no block %d", idx)
	}
	return line
}

// Both scroll keys reach the older page; the wheel and the page key are the two
// ways anybody finds out that there is more.
func TestScrollingPastTheTopLoads(t *testing.T) {
	m := appModel(t)
	seedHistory(t, m, 400)
	before := len(m.messages)
	m.viewport.SetYOffset(0)
	m.Update(keyMsg(tea.KeyPgUp))
	if len(m.messages) <= before {
		t.Fatal("PgUp at the top of the page did not load older history")
	}

	// A session that is already whole must not pretend otherwise.
	fresh := appModel(t)
	seedHistory(t, fresh, 2)
	if fresh.histOld != 0 || fresh.histMarker >= 0 {
		t.Fatalf("a short session opened with %d unloaded messages and marker %d", fresh.histOld, fresh.histMarker)
	}
	before = len(fresh.messages)
	fresh.viewport.SetYOffset(0)
	fresh.Update(keyMsg(tea.KeyPgUp))
	if len(fresh.messages) != before {
		t.Fatal("PgUp loaded a page that does not exist")
	}
}
