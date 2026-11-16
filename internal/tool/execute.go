package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"copher/internal/codemode"
)

// Execute is Code Mode: the model writes JavaScript that calls the other tools,
// and Copher runs it in a node subprocess.
//
// The point is not a new sandbox; it is that a script can loop, branch and
// combine a dozen tool calls without a round trip per call. The script answers
// to the same gate each of those calls would have answered to had the model asked
// for them one at a time.
type Execute struct{}

func (Execute) Name() string { return "execute" }

func (Execute) Description() string {
	return `Run JavaScript with the other tools available as async functions, for the cases where calling them one at a time wastes turns: filtering a hundred files, cross-referencing two searches, computing over what a read returned.

  const text = await tools.read({ path: "main.go" })          // a tool result is its output text
  console.log("lines:", text.split("\n").length)             // console output comes back
  export default { ok: true }                                // the default export is the return value

By default a script reaches only the tools that neither change files nor run programs — anything else
is an error unless the operator named it in codeMode.allowTools, so a script is not a way around a
permission. The global availableTools lists what this script may call. It runs in a temporary directory
with no node_modules: import node: builtins if you must, but reach for a tool for anything that touches
the project. Nothing else about the environment is privileged — a plain shell call is usually cheaper
than a script.`
}

func (Execute) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"code":{"type":"string","description":"a JavaScript module body; top-level await is allowed"},
"timeoutMs":{"type":"number","description":"deadline for the whole script including its tool calls"}
},"required":["code"]}`)
}

// Mutating is true because the script can call anything the agent can, and the
// permission mode has to treat a batch of them as one request to act.
func (Execute) Mutating() bool { return true }

func (Execute) Executes() bool { return true }

func (Execute) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Code string `json:"code"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(a.Code) == "" {
		return "", nil, errors.New("code is required")
	}
	// The proxied calls each carry their own resources and get approved on their
	// own; this action only opens the door to running a script at all.
	return "execute", []string{"codemode"}, nil
}

func (Execute) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Code      string  `json:"code"`
		TimeoutMs float64 `json:"timeoutMs"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if env.Run == nil {
		return Result{}, errors.New("code mode is not wired into this runtime")
	}
	cm := env.Config.CodeMode
	timeout := cm.Timeout
	if cm.Timeout <= 0 {
		timeout = 30 * time.Second
	}
	limit := cm.MaxTimeout
	if limit <= 0 {
		limit = 2 * time.Minute
	}
	if a.TimeoutMs > 0 {
		asked := time.Duration(a.TimeoutMs * float64(time.Millisecond))
		// Asking for less is the model narrowing its own budget; asking for more
		// than the operator allowed is not theirs to decide.
		if asked < timeout {
			timeout = asked
		}
		if timeout > limit {
			timeout = limit
		}
	}

	host := &codeHost{env: env}
	// A script is a program the model wrote, so it goes wherever the configuration
	// sends those: into the machine when there is one, and here when there is not.
	// The scratch directory, the interpreter and the process all follow that one
	// choice, which is why the boundary is handed over as a whole rather than as a
	// path that would mean something different on each side of it.
	box, err := env.containerMachine(ctx, env.Workdir)
	if err != nil {
		return Result{}, err
	}
	cres, err := codemode.Run(ctx, codemode.Config{
		Node:     cm.Node,
		Workdir:  env.Workdir,
		Timeout:  timeout,
		MemoryMB: cm.MemoryMB,
		Box:      box,
		Scope:    env.SessionID,
	}, host, a.Code)

	out := formatCodeMode(host, cres)
	if err != nil {
		if out == "" {
			out = err.Error()
		}
		return Result{Output: out}, err
	}
	if out == "" {
		out = "(the script printed nothing)"
	}
	return Result{Output: out}, nil
}

// codeHost answers a script's tool calls through Env.Run, which is the same
// validated, hooked, permission-checked, journaled path a model turn uses.
type codeHost struct {
	env   *Env
	calls map[string]int
}

func (h *codeHost) permitted(t Tool) bool {
	if t.Name() == "execute" {
		// A script that could spawn a script has no meaningful deadline.
		return false
	}
	if h.env.Config.CodeMode.Allowed(t.Name()) {
		return true
	}
	return !t.Mutating() && !CanExecute(t)
}

// available is the set a script may call: what the current agent and mode allow,
// narrowed by the read-only default and the operator's allowTools.
func (h *codeHost) available() []Tool {
	if h.env.Allowed == nil {
		return nil
	}
	var out []Tool
	for _, t := range h.env.Allowed() {
		if h.permitted(t) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

func (h *codeHost) List() []codemode.ToolInfo {
	list := h.available()
	out := make([]codemode.ToolInfo, 0, len(list))
	for _, t := range list {
		out = append(out, codemode.ToolInfo{Name: t.Name(), Description: t.Description(), InputSchema: t.Schema()})
	}
	return out
}

func (h *codeHost) Do(ctx context.Context, name string, args map[string]any) (codemode.Outcome, error) {
	// The tool is looked up again inside Env.Run; this only decides what to tell
	// the script, which is a different question from what to run.
	var ok bool
	for _, t := range h.available() {
		if t.Name() == name {
			ok = true
			break
		}
	}
	if !ok {
		return codemode.Outcome{}, fmt.Errorf(
			"tool %q is not callable from a script: it is not enabled for this agent, or it changes files "+
				"and nobody named it in codeMode.allowTools", name)
	}
	input, err := json.Marshal(args)
	if err != nil {
		return codemode.Outcome{}, err
	}
	if h.calls == nil {
		h.calls = map[string]int{}
	}
	h.calls[name]++
	res, err := h.env.Run(ctx, name, input)
	if err != nil {
		return codemode.Outcome{}, err
	}
	return codemode.Outcome{Text: res.Output}, nil
}

func formatCodeMode(host *codeHost, res *codemode.Result) string {
	var b strings.Builder
	if res != nil {
		if calls := host.summary(); calls != "" {
			b.WriteString("tools called: " + calls + "\n")
		}
		if console := strings.TrimRight(res.Console, "\n"); console != "" {
			b.WriteString("\nconsole:\n" + console + "\n")
		}
		if len(res.Value) > 0 && string(res.Value) != "null" {
			b.WriteString("\nexported value:\n" + string(res.Value) + "\n")
		}
		if res.Elapsed > 0 {
			b.WriteString(fmt.Sprintf("\nruntime: %s\n", res.Elapsed.Round(time.Millisecond)))
		}
	}
	return b.String()
}

func (h *codeHost) summary() string {
	if len(h.calls) == 0 {
		return ""
	}
	names := make([]string, 0, len(h.calls))
	for name := range h.calls {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		if n := h.calls[name]; n > 1 {
			parts = append(parts, fmt.Sprintf("%s×%d", name, n))
		} else {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, ", ")
}
