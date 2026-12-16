package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"copher/internal/config"
)

// opt is a tri-state JSON field: absent leaves the setting alone, null clears the
// override, and a value writes it. The settings form sends only the controls the
// user actually changed, so an absent field must not be read as "clear".
type opt[T any] struct {
	Set   bool
	Value *T
}

func (o *opt[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	if string(bytes.TrimSpace(data)) == "null" {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

// agentEditBody is a patch of one agent's parameters. Name is required; every
// other field is optional and follows opt's absent/null/value rule.
type agentEditBody struct {
	Name            string `json:"name"`
	Description     opt[string]
	Mode            opt[string]
	Model           opt[string]
	Prompt          opt[string]
	Tools           opt[[]string]
	DisableTools    opt[[]string]
	Temperature     opt[float64]
	Steps           opt[int]
	MaxToolCalls    opt[int]
	ReasoningEffort opt[string]
	SubagentDepth   opt[int]
	Verification    opt[bool]
	Review          opt[bool]
	ProgressGuard   opt[bool]
	Runtime         opt[string]
}

// updateAgent writes one agent's changed parameters back to the global JSON
// config and reloads the effective agent table so the settings page and the
// running engine see the change without a restart.
func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	var in agentEditBody
	if !s.decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		s.bad(w, "agent 名称不能为空")
		return
	}
	current, ok := s.d.Cfg.Agents[name]
	if !ok {
		s.bad(w, fmt.Sprintf("agent %q 不存在", name))
		return
	}
	if current.Mode == "internal" {
		s.bad(w, fmt.Sprintf("agent %q 是流水线内部角色，不能在这里修改", name))
		return
	}
	// A markdown file re-reads itself at every config load and wins over the JSON
	// entry (mergeAgentFiles runs last), so a write here would look saved and then
	// quietly revert. Refuse with the file's path rather than accept a change
	// nobody could keep.
	if file, defined := config.AgentFileFor(s.d.Cfg.Workdir, name); defined {
		s.bad(w, fmt.Sprintf("agent %q 由 %s 定义，请直接编辑该文件；设置页只能修改内置 agent 与 JSON 配置里的 agent", name, file))
		return
	}

	patch := map[string]any{}
	if in.Description.Set {
		patch["description"] = trimmedOrNil(in.Description)
	}
	if in.Mode.Set {
		mode := strings.TrimSpace(stringValue(in.Mode))
		switch mode {
		case "", "primary", "subagent":
			patch["mode"] = stringOrNil(mode)
		default:
			s.bad(w, "mode 只能是 primary 或 subagent（留空跟随默认）")
			return
		}
	}
	if in.Model.Set {
		patch["model"] = trimmedOrNil(in.Model)
	}
	if in.Prompt.Set {
		prompt := stringValue(in.Prompt)
		if len(prompt) > 1<<20 {
			s.bad(w, "prompt 超过 1MB，请精简后再保存")
			return
		}
		patch["prompt"] = stringOrNil(prompt)
	}
	if in.Tools.Set {
		patch["tools"] = listOrNil(cleanAgentList(listValue(in.Tools)))
	}
	if in.DisableTools.Set {
		patch["disableTools"] = listOrNil(cleanAgentList(listValue(in.DisableTools)))
	}
	if in.Temperature.Set {
		if in.Temperature.Value == nil {
			patch["temperature"] = nil
		} else {
			t := *in.Temperature.Value
			if t < 0 || t > 2 {
				s.bad(w, "temperature 需要在 0 到 2 之间")
				return
			}
			patch["temperature"] = t
		}
	}
	if in.Steps.Set {
		if n, ok := countOrNil(in.Steps); !ok {
			s.bad(w, "steps 和 maxToolCalls 不能是负数")
			return
		} else {
			patch["steps"] = n
		}
	}
	if in.MaxToolCalls.Set {
		if n, ok := countOrNil(in.MaxToolCalls); !ok {
			s.bad(w, "steps 和 maxToolCalls 不能是负数")
			return
		} else {
			patch["maxToolCalls"] = n
		}
	}
	if in.ReasoningEffort.Set {
		effort, ok := config.NormalizeReasoningEffort(stringValue(in.ReasoningEffort))
		if !ok {
			s.bad(w, "reasoningEffort 只支持 off/minimal/low/medium/high（留空用模型默认）")
			return
		}
		patch["reasoningEffort"] = stringOrNil(effort)
	}
	if in.SubagentDepth.Set {
		if in.SubagentDepth.Value == nil {
			patch["subagentDepth"] = nil
		} else if n := *in.SubagentDepth.Value; n < -1 {
			s.bad(w, "subagentDepth 需要是 -1（不限）或非负整数")
			return
		} else {
			patch["subagentDepth"] = n
		}
	}
	if in.Verification.Set {
		patch["verification"] = boolOrNil(in.Verification)
	}
	if in.Review.Set {
		patch["review"] = boolOrNil(in.Review)
	}
	if in.ProgressGuard.Set {
		patch["progressGuard"] = boolOrNil(in.ProgressGuard)
	}
	if in.Runtime.Set {
		patch["runtime"] = trimmedOrNil(in.Runtime)
	}

	path, err := config.SaveAgent(name, patch)
	if err != nil {
		s.fail(w, err)
		return
	}

	reloadErr := s.reloadAgents()
	body := map[string]any{
		"path":   path,
		"name":   name,
		"agents": s.d.Cfg.Agents,
	}
	if updated, ok := s.d.Cfg.Agents[name]; ok {
		body["agent"] = updated
	}
	if reloadErr != nil {
		body["reloadError"] = fmt.Sprintf("已写入 %s，但 agent 列表没有热更新：%v — 重启后生效", path, reloadErr)
	}
	s.d.Log.Info("agent 配置已保存", "agent", name, "path", path)
	writeJSON(w, http.StatusOK, body)
}

// cleanAgentList trims each entry and drops the empty ones a comma-separated
// textarea leaves behind, so the file never grows blank tool names.
func cleanAgentList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func stringValue(o opt[string]) string {
	if o.Value == nil {
		return ""
	}
	return *o.Value
}

func listValue(o opt[[]string]) []string {
	if o.Value == nil {
		return nil
	}
	return *o.Value
}

func trimmedOrNil(o opt[string]) any {
	if o.Value == nil {
		return nil
	}
	return stringOrNil(strings.TrimSpace(*o.Value))
}

func stringOrNil(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func boolOrNil(o opt[bool]) any {
	if o.Value == nil {
		return nil
	}
	return *o.Value
}

// countOrNil turns an optional non-negative count into the file's shape: nil
// removes the override, and a number is written as given.
func countOrNil(o opt[int]) (any, bool) {
	if o.Value == nil {
		return nil, true
	}
	if *o.Value < 0 {
		return nil, false
	}
	return *o.Value, true
}

func listOrNil(values []string) any {
	if len(values) == 0 {
		return nil
	}
	return values
}

// reloadAgents reads the configuration again and swaps in the effective agent
// table. It builds a fresh config rather than editing the map in place: the
// engine and the session manager read s.d.Cfg.Agents concurrently, and a full
// swap is the smallest window this write can have.
func (s *Server) reloadAgents() error {
	if s.d.Cfg == nil {
		return fmt.Errorf("no configuration loaded")
	}
	fresh, err := config.Load(s.d.Cfg.Workdir)
	if err != nil {
		return err
	}
	s.d.Cfg.Agents = fresh.Agents
	return nil
}
