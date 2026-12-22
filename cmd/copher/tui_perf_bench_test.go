package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbletea"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

// The lag report was about a long session: switching the permission mode and then
// typing a / command made the page stutter. Nothing in that path looks expensive
// one call at a time, so these benchmarks measure the frame itself against the
// size of the transcript it has to draw — the only way to tell a real hot path
// from a guess about one.

// benchModel builds a model over a throwaway database with a transcript of the
// given shape: n blocks of roughly `lines` rows each, every other one a reasoning
// block so the quoted, wrapped path is exercised too.
// appModel is a real model over a throwaway database: an app, a session, and the
// composer and window sized like a normal terminal. Tests and benchmarks both need
// one, and the permission-mode path wants an app, so neither builds it by hand.
func appModel(t testing.TB) *fullModel {
	t.Helper()
	// Not t.TempDir: the app owns a SQLite file, and a frame written by a close
	// that is still finishing can land after testing's own RemoveAll has scanned
	// the directory. Removing it here — registered before the app so it runs
	// after App.Close — retries that window instead of failing the test on a
	// cleanup race the assertions never depended on.
	dir, err := os.MkdirTemp("", "copher-tui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 40; i++ {
			if err := os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		_ = os.RemoveAll(dir)
	})
	// Benchmarks have no t.Setenv, so the variable is set for real and put back.
	old := os.Getenv("COPHER_DB")
	os.Setenv("COPHER_DB", filepath.Join(dir, "copher.db"))
	t.Cleanup(func() {
		if old == "" {
			os.Unsetenv("COPHER_DB")
			return
		}
		os.Setenv("COPHER_DB", old)
	})

	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Model = "fake/echo"
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)

	ctx := context.Background()
	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	m := newFullModel(a, meta.ID, dir, filepath.Join(dir, "copher.db"), "")
	m.width, m.height = 120, 44
	m.viewport.Width, m.viewport.Height = 120, 30
	m.textarea.SetWidth(m.width - 8)
	m.ready = true
	m.mode = core.ModeDefault
	return m
}

// benchModel is a model carrying a transcript of the given shape: n blocks of
// roughly `lines` rows each, every other one a reasoning block so the quoted,
// wrapped path is exercised too.
func benchModel(t testing.TB, n, lines int) *fullModel {
	t.Helper()
	m := appModel(t)
	body := strings.Repeat("一些需要换行的中文与 english words 混排内容，用来把行撑满。", 3)
	para := strings.TrimSuffix(strings.Repeat(body+"\n", lines), "\n")
	for i := 0; i < n; i++ {
		m.messages = append(m.messages, tb{body: fmt.Sprintf("Copher › 第 %d 段回答\n%s", i, para)})
		if i%2 == 0 {
			m.messages = append(m.messages, tb{body: "thinking about the problem in more detail", isReason: true, meta: "for 3s"})
		}
	}
	m.render()
	return m
}

func BenchmarkRenderShort(b *testing.B)    { benchmarkRender(b, 20, 4) }
func BenchmarkRenderLong(b *testing.B)     { benchmarkRender(b, 200, 12) }
func BenchmarkRenderVeryLong(b *testing.B) { benchmarkRender(b, 600, 20) }

func benchmarkRender(b *testing.B, n, lines int) {
	m := benchModel(b, n, lines)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.render()
	}
}

func BenchmarkViewShort(b *testing.B) { benchmarkView(b, 20, 4) }
func BenchmarkViewLong(b *testing.B)  { benchmarkView(b, 200, 12) }

func benchmarkView(b *testing.B, n, lines int) {
	m := benchModel(b, n, lines)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

// BenchmarkTypeSlash is the reported gesture: after a mode switch, typing into the
// composer. Every keystroke runs Update and then View. The values cycle through a
// realistic command line rather than growing without limit, because a benchmark
// that appends the same letter four thousand times measures its own text, not a
// keystroke.
func BenchmarkTypeSlash(b *testing.B) {
	m := benchModel(b, 200, 12)
	vals := []string{"/", "/m", "/mo", "/mod", "/mode", "/model", "/model "}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.textarea.SetValue(vals[i%len(vals)])
		m.Update(keyRune('d'))
		m.View()
	}
}

// BenchmarkDraftStream is the frame that a long message in the composer makes
// expensive: the turn streams while the draft sits untouched, so the composer's
// height must not be re-derived from its text every time.
func BenchmarkDraftStream(b *testing.B) {
	m := benchModel(b, 200, 12)
	m.busy = true
	draft := strings.Repeat("一条很长的草稿里的中文句子，用来把组合输入框撑满。", 40)
	m.textarea.SetValue(draft)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.View()
	}
}

// BenchmarkStreamChunk is the other gesture that repaints: the 120ms flush of a
// running turn, whose live block is new text every time.
func BenchmarkStreamChunk(b *testing.B) {
	m := benchModel(b, 200, 12)
	m.busy = true
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		segs := []turnSeg{{kind: "text", text: fmt.Sprintf("chunk %d %s", i%50, strings.Repeat("x", 200))}}
		m.Update(streamMsg{segs: segs})
		m.View()
	}
}

// BenchmarkSetModePath measures the whole keypress the user reported: the session
// write plus the frame it forces, because the chip in the top bar changed.
func BenchmarkSetModePath(b *testing.B) {
	m := benchModel(b, 200, 12)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Update(keyMsg(tea.KeyShiftTab))
		m.View()
	}
}

func keyRune(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func keyMsg(t tea.KeyType) tea.KeyMsg {
	return tea.KeyMsg{Type: t}
}

// BenchmarkRenderCliff walks the transcript size across the memo's bound: the
// numbers below are how the lag appears once the cache can no longer hold every
// block and starts dropping itself.
func BenchmarkRenderCliff(b *testing.B) {
	for _, n := range []int{150, 200, 250, 300, 350, 400, 500} {
		b.Run(fmt.Sprintf("blocks%d", n), func(b *testing.B) {
			m := benchModel(b, n, 12)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.render()
			}
		})
	}
}
