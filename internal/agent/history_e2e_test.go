package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

type archiveProvider struct {
	scriptProvider
	mu         sync.Mutex
	lastSystem string
}

func (p *archiveProvider) ID() string { return "script" }

func (p *archiveProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens > 64 && !isSummaryRequest(req) {
		p.mu.Lock()
		p.lastSystem = req.System
		p.mu.Unlock()
	}
	return p.scriptProvider.Stream(ctx, req)
}

func (p *archiveProvider) system() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastSystem
}

// A fold must leave its summary and the transcript it replaced on disk under
// .copher/history/, and the next turn's prompt must carry only the lightweight
// index — the bodies stay a read tool call away, not a resident dump.
func TestCompactionArchivesHistoryForOnDemandReads(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	p := &archiveProvider{scriptProvider: scriptProvider{turns: []scriptTurn{{text: "回答"}}}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000}},
	})
	a := limitedSession(t, h)
	pad := strings.Repeat("需要被归档的历史记录。", 20)
	for i := 1; i <= 3; i++ {
		if fail, _ := limitedPrompt(t, a, pad); fail != "" {
			t.Fatalf("seeding turn %d failed: %s", i, fail)
		}
	}

	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)
	if err := a.Compact(context.Background()); err != nil {
		t.Fatalf("compact: %v", err)
	}
	timeout := time.After(15 * time.Second)
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed before the fold completed")
			}
			if ev.Type == core.EvCompactionCompleted {
				goto folded
			}
		case <-timeout:
			t.Fatal("no compaction.completed")
		}
	}
folded:

	dir := filepath.Join(a.Workdir(), ".copher", "history")
	if _, err := os.ReadFile(filepath.Join(dir, "INDEX.md")); err != nil {
		t.Fatalf("the fold did not write the archive index: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	archive := ""
	for _, e := range entries {
		if e.Name() != "INDEX.md" {
			archive = e.Name()
		}
	}
	if archive == "" {
		t.Fatal("the fold wrote an index but no archive file")
	}
	data, err := os.ReadFile(filepath.Join(dir, archive))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Summary", "## Folded transcript", "需要被归档的历史记录"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("archive missing %q:\n%s", want, data)
		}
	}

	if fail, _ := limitedPrompt(t, a, "继续"); fail != "" {
		t.Fatalf("turn after the fold failed: %s", fail)
	}
	sys := p.system()
	if !strings.Contains(sys, "<context_archive>") || !strings.Contains(sys, archive) {
		t.Fatalf("the next turn's prompt lacks the archive index:\n%s", sys)
	}
	if strings.Contains(sys, "## Folded transcript") {
		t.Fatal("the archive body leaked into the resident prompt")
	}
}
