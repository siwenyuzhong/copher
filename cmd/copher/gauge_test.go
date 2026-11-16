package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

func gaugeApp(t *testing.T, window int) *app.App {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("COPHER_DB", filepath.Join(dir, "copher.db"))
	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Model = "fake/echo"
	cfg.Providers["fake"].Models[0].Context = window
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func gaugeModel(a *app.App, usage core.Usage) *fullModel {
	ctx := context.Background()
	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: a.Cfg.DefaultAgent, Model: a.Cfg.Model})
	if err != nil {
		// CreateInput needs no title; a failure here would be a wiring bug.
		panic(err)
	}
	return &fullModel{app: a, model: a.Cfg.Model, sid: meta.ID, width: 200, usage: usage}
}

// The gauge is how full the window is right now, so a compaction that emptied it
// must move the needle instead of leaving it pinned at 100%.
func TestFooterGaugeReadsLatestRequest(t *testing.T) {
	a := gaugeApp(t, 100000)

	full := gaugeModel(a, core.Usage{Input: 400000, ContextTokens: 90000})
	if got := stripANSI(full.footerLine()); !strings.Contains(got, "90%") {
		t.Fatalf("footer with 90k of a 100k window = %q, want 90%%", got)
	}
	after := gaugeModel(a, core.Usage{Input: 400000, ContextTokens: 12000})
	if got := stripANSI(after.footerLine()); !strings.Contains(got, "12%") {
		t.Fatalf("footer after compaction should read 12%%, got %q", got)
	}
	// Rows written before occupancy was tracked fall back to the cumulative total.
	legacy := gaugeModel(a, core.Usage{Input: 50000})
	if !strings.Contains(stripANSI(legacy.footerLine()), "50%") {
		t.Fatalf("footer should fall back to cumulative input, got %q", stripANSI(legacy.footerLine()))
	}
}

// A turn is several model requests, and the window fills between them: tool
// results land at a step boundary, and the fold that answers for them fires
// there. So the gauge takes the engine's usage as it is reported mid-turn rather
// than waiting for the answer to arrive — a footer still reading 30% over a
// transcript that says 正在压缩上下文 is the page measuring the previous turn and
// calling it the current one.
func TestFooterGaugeMovesMidTurn(t *testing.T) {
	a := gaugeApp(t, 100000)
	m := gaugeModel(a, core.Usage{Input: 30000, ContextTokens: 30000})
	if got := stripANSI(m.footerLine()); !strings.Contains(got, "30%") {
		t.Fatalf("opening reading = %q, want 30%%", got)
	}

	// The newest step's reading, as the event carries it inside this process.
	u, ok := usageFromEvent(core.Session{ID: m.sid,
		Usage: core.Usage{Input: 60000, Output: 5000, ContextTokens: 82000}})
	if !ok || u.ContextTokens != 82000 {
		t.Fatalf("a session snapshot's usage did not decode: %+v ok=%v", u, ok)
	}
	m.update(usageMsg{usage: u, sid: m.sid})
	got := stripANSI(m.footerLine())
	if !strings.Contains(got, "82%") {
		t.Fatalf("the gauge did not follow the mid-turn reading: %q", got)
	}
	// The spend rides the same struct, so it moves at the same moment.
	if !strings.Contains(got, "65,000 tokens") {
		t.Fatalf("the spend is stale beside the gauge: %q", got)
	}

	// After a reload the payload arrives as JSON rather than as a Go value, and
	// the decode is the one thing that has to agree with the engine's field names.
	if u2, ok := usageFromEvent(map[string]any{
		"usage": map[string]any{"input": 60000, "output": 5000, "contextTokens": 82000},
	}); !ok || u2 != u {
		t.Fatalf("the JSON shape decodes differently: %+v vs %+v", u2, u)
	}
	// A payload that has spent nothing is not news: the gauge keeps the reading it
	// has rather than falling to zero for a session update about a title.
	if _, ok := usageFromEvent(core.Session{ID: m.sid}); ok {
		t.Fatal("an untouched session decoded as a usage reading")
	}

	// Somebody else's turn is not this tab's measurement.
	m.update(usageMsg{usage: core.Usage{Input: 900000, ContextTokens: 99000}, sid: "ses_other"})
	if stripANSI(m.footerLine()) != got {
		t.Fatalf("another session's usage moved this gauge: %q", stripANSI(m.footerLine()))
	}

	// And a fold's own number comes through the same door, so the needle goes
	// back down without waiting for the next turn to end.
	m.update(usageMsg{usage: core.Usage{Input: 65000, Output: 5000, ContextTokens: 12000}, sid: m.sid})
	if after := stripANSI(m.footerLine()); !strings.Contains(after, "12%") {
		t.Fatalf("the gauge should fall with the fold: %q", after)
	}
}

// stripANSI drops the colour runs so an assertion is about the reading, not the
// palette the terminal happened to advertise.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' && s[i] != 'H' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
