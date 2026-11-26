package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"copher/internal/provider"
)

// Models lists the models available through configured providers.
type Models struct{}

func (Models) Name() string { return "models" }
func (Models) Description() string {
	return "List models available through configured providers. Each entry includes the model reference, provider, " +
		"name, context window size, output token limit, and capabilities (reasoning, vision, free, costs). " +
		"Use this to discover what models can be used before starting a task or choosing a model for a subagent."
}
func (Models) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"provider":{"type":"string","description":"Optional: filter by provider name"},
"onlyVisible":{"type":"boolean","description":"Exclude hidden models (default true)"}
}}`)
}
func (Models) Mutating() bool { return false }
func (Models) Authorize(in json.RawMessage) (string, []string, error) {
	return "models", []string{"catalog:models"}, nil
}
func (Models) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	if env.Providers == nil {
		return Result{}, fmt.Errorf("no providers are configured")
	}
	var a struct {
		Provider    string `json:"provider"`
		OnlyVisible bool   `json:"onlyVisible"`
	}
	_ = decode(in, &a) // all fields optional; decode errors are not fatal

	// VisibleModels excludes hidden (offline) entries; Models includes them.
	// The default is visible-only, matching the method's own default.
	source := env.Providers.VisibleModels()
	if !a.OnlyVisible {
		source = env.Providers.Models()
	}

	var list []provider.ModelInfo
	if a.Provider != "" {
		for _, m := range source {
			if strings.EqualFold(m.Provider, a.Provider) {
				list = append(list, m)
			}
		}
	} else {
		list = source
	}
	if len(list) == 0 {
		return Result{Output: "no models available for the given filter"}, nil
	}
	data, _ := json.Marshal(list)
	var d []any
	_ = json.Unmarshal(data, &d)
	out := map[string]any{"models": d, "count": len(d)}
	rawOut, _ := json.MarshalIndent(out, "", "  ")
	return Result{Output: string(rawOut), Data: out}, nil
}
