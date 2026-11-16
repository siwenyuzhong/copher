package trigger

import (
	"context"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// The verdict parser is the contract with a small model, and the small model is
// the filter: whatever it answers, the parser must turn into exactly one of
// {act, ignore} — and into ignore when it cannot read the line at all.

func TestParseVerdict(t *testing.T) {
	cases := []struct {
		name       string
		reply      string
		wantAct    bool
		wantReason string
	}{
		{"plain act", "ACT", true, ""},
		{"act with reason", "ACT — the build is failing and someone asked to fix it", true,
			"the build is failing and someone asked to fix it"},
		{"act lowercase", "act", true, ""},
		{"act trailing period", "ACT.", true, ""},
		{"act across lines", "ACT\nmore chatter the format warned against", true, ""},
		{"plain ignore", "IGNORE", false, "模型判为不值得行动"},
		{"ignore with reason", "IGNORE — 只是部署通知", false, "只是部署通知"},
		{"ignore with dash", "IGNORE - marketing ping", false, "marketing ping"},
		{"leading blank line", "\n\nIGNORE — status page update", false, "status page update"},
		// The fail-closed half: answers that are not a verdict at all.
		{"rambling yes", "Yes, I think we should act.", false, "模型回答无法解析: Yes, I think we should act."},
		{"empty", "", false, ""},
		{"whitespace", "   \n ", false, ""},
	}
	for _, c := range cases {
		act, reason := parseVerdict(c.reply)
		if act != c.wantAct || reason != c.wantReason {
			t.Errorf("%s: parseVerdict(%q) = %v, %q; want %v, %q", c.name, c.reply, act, reason, c.wantAct, c.wantReason)
		}
	}
}

// TestDecideOnTheOfflineProvider runs the judge against fake/echo, which quotes
// the prompt back rather than answering in the format. The point is the shape of
// the failure: an unreadable reply is a silent IGNORE, not an error, and not an
// ACT — a model that will not play the game never opens a conversation.
func TestDecideOnTheOfflineProvider(t *testing.T) {
	cfg := config.Default()
	cfg.Triggers = config.Triggers{Enabled: true, Model: "fake/echo"}
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := NewModelDecider(reg, cfg)
	act, reason, err := d.Decide(context.Background(), core.Trigger{Source: "ci", Text: "everything is on fire"})
	if err != nil {
		t.Fatal(err)
	}
	if act {
		t.Fatal("an echo that cannot be read as ACT must not act")
	}
	if !strings.Contains(reason, "无法解析") {
		t.Fatalf("the record should say the answer was unreadable: %q", reason)
	}
}

func TestDecideNeedsAModel(t *testing.T) {
	cfg := config.Default()
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := NewModelDecider(reg, cfg)
	if _, _, err := d.Decide(context.Background(), core.Trigger{Source: "ci", Text: "x"}); err == nil {
		t.Fatal("a judge without a model should refuse to guess")
	}
}
