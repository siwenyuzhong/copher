package ambient

import (
	"context"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/provider"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	cfg := config.Default()
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{
		Providers: reg,
		Model:     cfg.Model,
		StateDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Judge must use the model the mode was configured with. The setting exists so a
// person can point the mode at a cheap model; judging with the global default
// instead made the setting inert, and on a machine with no default it fell
// through to the offline echo provider — whose reply is the prompt quoted back,
// which is what surfaced as "invalid character 'b' looking for beginning of value".
func TestJudgeUsesTheModesModel(t *testing.T) {
	m := newTestManager(t)
	model := "nope/not-configured"
	if err := m.SetMode(ModeWake, nil, &model, nil); err != nil {
		t.Fatal(err)
	}
	_, err := m.Judge(context.Background(), ModeWake, "帮我写个脚本")
	if err == nil {
		t.Fatal("want an error naming the mode's unconfigured provider")
	}
	// The error naming provider "nope" is the evidence the mode's model was the
	// one resolved, not the default.
	if !strings.Contains(err.Error(), `provider "nope" is not configured`) {
		t.Fatalf("judge should resolve the mode's model, got: %v", err)
	}
}

// The offline provider cannot answer anything: it echoes. Saying so is the
// difference between a one-line fix in settings and a JSON parse error about a
// character the person never typed.
func TestJudgeRefusesTheOfflineProvider(t *testing.T) {
	m := newTestManager(t)
	model := "fake/echo"
	if err := m.SetMode(ModeWake, nil, &model, nil); err != nil {
		t.Fatal(err)
	}
	_, err := m.Judge(context.Background(), ModeWake, "帮我写个脚本")
	if err == nil {
		t.Fatal("want a readable refusal, not a parse failure")
	}
	if !strings.Contains(err.Error(), "离线回显模型") {
		t.Fatalf("the error should name the reason a person can act on: %v", err)
	}
	if strings.Contains(err.Error(), "invalid character") {
		t.Fatalf("a JSON parse error is exactly what this replaced: %v", err)
	}
}

// An unknown mode is not a reason to fail: the judgment still works off the
// default model, which is what old clients send (they were shipped without a
// mode field).
func TestJudgeWithoutModeFallsBackToTheDefault(t *testing.T) {
	m := newTestManager(t)
	m.cfg.Model = "fake/echo"
	_, err := m.Judge(context.Background(), "", "帮我写个脚本")
	if err == nil || !strings.Contains(err.Error(), "离线回显模型") {
		t.Fatalf("empty mode should fall back to the default model, got: %v", err)
	}
}
