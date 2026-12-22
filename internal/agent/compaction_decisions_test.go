package agent_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// decisionProvider answers the fold with a full structured summary that carries a
// DECISIONS section, so the compaction write path can be exercised end to end.
type decisionProvider struct {
	scriptProvider
}

func (p *decisionProvider) ID() string { return "script" }

func (p *decisionProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return p.scriptProvider.Stream(ctx, req)
	}
	if isSummaryRequest(req) {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "OBJECTIVE\n优化上下文压缩\nPLAN & STATUS\n1/2 done\nDONE\n定位根因\n" +
				"DECISIONS\n- 选择文件式决策日志而非 SQLite，因为要按需加载、渐进式披露\n- 压缩时提取 DECISIONS 段落落盘到 .copher\n" +
				"IN FLIGHT\nnone\nNEXT\n跑测试\nFILES & ARTIFACTS\n.copher/decisions.md\nCONSTRAINTS\nnone\nOPEN QUESTIONS\nnone"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return p.scriptProvider.Stream(ctx, req)
}

// The third memory pillar: a decision and its rationale have no durable source
// but the prose compaction erodes, so a fold must write them to the workdir's
// .copher/decisions.md, where the next turn reads them on demand.
func TestCompactionPersistsDecisionLog(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	p := &decisionProvider{scriptProvider: scriptProvider{turns: []scriptTurn{
		{text: "第一条回答"},
		{text: "第二条回答"},
		{text: "第三条回答"},
	}}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000}},
	})

	a := limitedSession(t, h)
	pad := strings.Repeat("记录需要被折叠进摘要的上下文 some details. ", 20)
	for i := 1; i <= 4; i++ {
		if fail, _ := limitedPrompt(t, a, pad+fmt.Sprintf(" 第%d步", i)); fail != "" {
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

	data, err := os.ReadFile(filepath.Join(a.Workdir(), ".copher", "decisions.md"))
	if err != nil {
		t.Fatalf("the fold did not persist a decision log: %v", err)
	}
	for _, want := range []string{"选择文件式决策日志", "渐进式披露", "压缩时提取 DECISIONS 段落落盘"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("decision log missing %q:\n%s", want, data)
		}
	}
	// The summary's other sections must not leak into the log.
	if strings.Contains(string(data), "跑测试") || strings.Contains(string(data), "OBJECTIVE") {
		t.Fatalf("the log captured more than the DECISIONS section:\n%s", data)
	}

	wctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("idle after compact: %v", err)
	}
}
