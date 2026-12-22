package agent_test

import (
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// Gateways that never report usage leave the engine to estimate occupancy from
// the request it actually sent. The estimate used to count the raw session
// history instead of the compaction-trimmed window, so every fold was followed
// by a ~100% reading as soon as the model answered, and the next step folded
// again — the compaction loop. The script provider emits no usage deltas, so
// this exercises exactly that fallback: after folds, the stored reading must
// stay inside the model's window, far below the raw history's weight.
func TestNoUsageOccupancyMeasuresTheSentWindow(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = true
	h.cfg.Compaction.Keep = 900
	h.cfg.Compaction.Buffer = 1000
	// The full default tool catalog weighs ~10k tokens of schemas on its own —
	// more than this test's whole window. One small tool keeps the gauge about
	// the history, which is what the regression is about.
	ag := h.cfg.Agents[h.cfg.DefaultAgent]
	ag.Tools = []string{"read"}
	h.cfg.Agents[h.cfg.DefaultAgent] = ag
	p := &scriptProvider{turns: []scriptTurn{{text: "好的，继续。"}}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 8000, Output: 256}},
	})
	a := limitedSession(t, h)

	pad := strings.Repeat("上下文压缩回归测试记录。", 60)
	for i := 1; i <= 10; i++ {
		if fail, _ := limitedPrompt(t, a, pad); fail != "" {
			t.Fatalf("turn %d: %s", i, fail)
		}
	}

	folds, raw := 0, 0
	for _, m := range a.Messages() {
		if m == nil {
			continue
		}
		if m.Role == core.RoleCompaction {
			folds++
			continue
		}
		for _, pt := range m.Parts {
			if pt != nil && pt.Type == core.PartText {
				raw += provider.EstimateTokens(pt.Text)
			}
		}
	}
	if folds == 0 {
		t.Fatal("no compaction happened despite overflowing history")
	}
	if raw <= 8000 {
		t.Fatalf("test history raw = %d tokens, want it past the 8000 window so the fallback is exercised", raw)
	}
	occ := a.Meta().Usage.ContextTokens
	if occ <= 0 || occ >= 8000 {
		t.Fatalf("occupancy after folds = %d, want a reading inside the 8000-token window (raw history ≈ %d)", occ, raw)
	}
}
