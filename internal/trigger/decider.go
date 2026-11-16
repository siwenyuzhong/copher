package trigger

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// modelDecider is the real Decider: one small model reads the event and answers
// whether it is worth a turn. It is a filter, not an actor — it never gets the
// repository or a tool, only the text of the event — so the configured model
// should be cheap, and a wrong answer costs one ignored row, never a change.
type modelDecider struct {
	providers *provider.Registry
	cfg       *config.Config
}

// NewModelDecider builds the judge on top of the provider registry. The model is
// triggers.model, which configuration already requires when triggers is enabled.
func NewModelDecider(providers *provider.Registry, cfg *config.Config) Decider {
	return &modelDecider{providers: providers, cfg: cfg}
}

const judgeSystem = `You are a gate for machine events arriving at a coding agent: webhooks, alerts, CI callbacks. Decide whether this one event is worth starting work on.

An event is worth acting on when it asks for something a coding agent could do in a repository: a failing build to look into, a bug report to reproduce, a review request, a task assignment.

An event is not worth acting on when it only informs: a deployment that succeeded, a merge that already happened, a marketing ping, a generic reminder, a test notification, anything empty or meaningless.

Reply with exactly one line and nothing else:
ACT
or
IGNORE — one short reason.`

// Decide asks the model and parses its one line. Anything the parser cannot read
// as ACT is IGNORE: an unreadable answer starts a conversation nobody asked for,
// and the cost of dropping a real event is smaller than the cost of answering a
// stranger's webhook with a run.
func (d *modelDecider) Decide(ctx context.Context, t core.Trigger) (bool, string, error) {
	ref := d.cfg.Triggers.Model
	if ref == "" {
		return false, "", errors.New("trigger: no judge model configured")
	}
	text := t.Text
	if runes := []rune(text); len(runes) > 2000 {
		text = string(runes[:2000])
	}
	user := fmt.Sprintf("Source: %s\nThread: %s\n\nEvent text:\n%s", t.Source, orNone(t.Thread), text)
	req := provider.Request{
		System: judgeSystem,
		Messages: []provider.Message{{
			Role: "user",
			Text: user,
		}},
		// The answer is one line; a judge that rambles is a judge that failed
		// to follow the format, and cutting it off loses nothing the parser
		// would have used.
		MaxTokens: 64,
	}
	st, err := d.providers.Stream(ctx, ref, req)
	if err != nil {
		return false, "", fmt.Errorf("trigger: judge model %s: %w", ref, err)
	}
	defer st.Close()

	var b strings.Builder
	for {
		delta, err := st.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, "", fmt.Errorf("trigger: judge model %s: %w", ref, err)
		}
		if delta.Kind == provider.DeltaText {
			b.WriteString(delta.Text)
		}
	}
	act, reason := parseVerdict(b.String())
	if !act && reason == "" {
		reason = "模型判为不值得行动"
	}
	return act, reason, nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// parseVerdict reads the one line the judge was told to write. The first field
// decides; the rest of the line is the reason kept with the record.
func parseVerdict(reply string) (bool, string) {
	line := ""
	for _, l := range strings.Split(reply, "\n") {
		if strings.TrimSpace(l) != "" {
			line = strings.TrimSpace(l)
			break
		}
	}
	if line == "" {
		return false, ""
	}
	head := line
	rest := ""
	if i := strings.IndexAny(line, " \t—:-"); i >= 0 {
		head, rest = line[:i], strings.TrimSpace(strings.TrimLeft(line[i:], " \t—:-"))
	}
	switch strings.ToUpper(strings.Trim(head, ".,;")) {
	case "ACT":
		return true, rest
	case "IGNORE":
		if rest == "" {
			rest = "模型判为不值得行动"
		}
		return false, rest
	}
	// Not a verdict we can read: fail closed, and keep the raw line so a human
	// looking at the record sees what the model actually said.
	return false, "模型回答无法解析: " + line
}
