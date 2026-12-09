package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/id"
)

// Question asks the user to choose or type an answer.
type Question struct{}

func (Question) Name() string { return "question" }
func (Question) Description() string {
	return "Pause the turn, ask the user one or more questions, and continue with the answers. Use it where a decision cannot be safely inferred from the repository and getting it wrong is expensive to undo — not for a preference you could have chosen and mentioned. Offer the real options, say which one you recommend, and put the question in the text the user reads."
}
func (Question) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"title":{"type":"string"},"questions":{"type":"array","items":{"type":"object","properties":{"header":{"type":"string"},"prompt":{"type":"string"},"options":{"type":"array","items":{"type":"object","properties":{"label":{"type":"string"},"description":{"type":"string"},"value":{"type":"string"}},"required":["label"]}},"multiple":{"type":"boolean"}},"required":["prompt"]}}},"required":["questions"]}`)
}
func (Question) Mutating() bool { return false }

// Steerable is the cancel mode: a person who interjects instead of answering
// has answered in prose — leaving the form up would wait for a reply that
// already arrived. The tool call ends with the steering noted, and the turn
// reads the message itself.
func (Question) Steerable() string { return SteerCancel }

// Untimed: the call ends when a person answers, and a ceiling on it would cancel a
// question that was about to be answered.
func (Question) Untimed() bool { return true }
func (Question) Authorize(in json.RawMessage) (string, []string, error) {
	return "question", []string{"*"}, nil
}
func (Question) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Title     string `json:"title"`
		Questions []struct {
			Header   string `json:"header"`
			Prompt   string `json:"prompt"`
			Multiple bool   `json:"multiple"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
				Value       string `json:"value"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if len(a.Questions) == 0 {
		return Result{}, fmt.Errorf("at least one question is required")
	}
	if env.AskForm == nil {
		return Result{}, fmt.Errorf("this client does not support interactive questions")
	}
	form := &core.Form{ID: id.New("frm"), SessionID: env.SessionID, Title: a.Title, CreatedAt: time.Now().UTC()}
	for i, q := range a.Questions {
		fq := core.FormQuestion{
			ID:       fmt.Sprintf("q%d", i+1),
			Header:   q.Header,
			Prompt:   q.Prompt,
			Multiple: q.Multiple,
		}
		for _, o := range q.Options {
			v := o.Value
			if v == "" {
				v = o.Label
			}
			fq.Options = append(fq.Options, core.FormOption{Label: o.Label, Description: o.Description, Value: v})
		}
		form.Questions = append(form.Questions, fq)
	}
	answers, err := env.AskForm(ctx, form)
	if err != nil {
		return Result{}, err
	}
	raw, _ := json.MarshalIndent(answers, "", "  ")
	return Result{Output: string(raw), Data: answers}, nil
}

// Skill loads a skill's instructions into the conversation.
type Skill struct{}

func (Skill) Name() string { return "skill" }
func (Skill) Description() string {
	return "Load the instructions of one skill named in <available_skills>. A skill is a procedure somebody wrote for a kind of task, with the files it needs listed in the text it returns: when the work in front of you is the kind a skill covers, load it before improvising that part, and an unknown name is a mistake about the list rather than a reason to guess another one. The list is read from disk again when a name misses, so a skill written in this turn loads in this turn; a skill for the next task is written into .copher/skills."
}
func (Skill) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)
}
func (Skill) Mutating() bool { return false }
func (Skill) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "skill", []string{a.Name}, nil
}
func (Skill) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if env.LoadSkill == nil {
		return Result{}, fmt.Errorf("skills are not configured")
	}
	content, ok := env.LoadSkill(a.Name)
	if !ok {
		return Result{}, fmt.Errorf("unknown skill %q", a.Name)
	}
	return Result{Output: clamp(env, content, env.Config.Limits.ToolOutputBytes)}, nil
}

// Subagent delegates work to child sessions: one, or several at once through
// `tasks`. While a child runs its progress is streamed to the parent as ephemeral
// events, so the user watches it work rather than waiting on a silent call.
type Subagent struct{}

func (Subagent) Name() string { return "subagent" }
func (Subagent) Description() string {
	return "Start child sessions with configured subagents. Provide a complete, self-contained prompt per task. " +
		"Use `tasks` to run several at once. Children share the working directory; `isolate` gives one a private " +
		"checkout of its own, which is what two siblings editing files need. An isolated child is confined to that " +
		"checkout and can reach nothing outside it, so name its files by relative path and expect gitignored " +
		"output to be missing. It hands its changes back as a patch and applies nothing: apply it yourself, since " +
		"your turn is the one the user can undo. " +
		"background=true returns immediately with an id: consume the result with op=wait id=... (blocks up to waitMs, " +
		"default 60s) instead of polling — background subagents do not appear in the background tool's list. " +
		"op=list shows this conversation's background subagents, op=kill stops one. Delegate only work whose result " +
		"you will wait for and use; if a child is not worth waiting for, do the work yourself."
}
func (Subagent) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"op":{"type":"string","enum":["spawn","list","wait","kill"],"description":"Default spawn starts children; list/wait/kill manage background ones"},
"id":{"type":"string","description":"The sa... id a background spawn returned"},
"waitMs":{"type":"integer","description":"op=wait: block up to this long for the result (default 60000, max 600000)"},
"agent":{"type":"string"},
"description":{"type":"string"},
"prompt":{"type":"string"},
"background":{"type":"boolean"},
"isolate":{"type":"boolean"},
"tasks":{"type":"array","items":{"type":"object","properties":{
"agent":{"type":"string"},"model":{"type":"string","description":"Model override for this child session; empty uses the parent's model"},"prompt":{"type":"string"},"isolate":{"type":"boolean"}},"required":["agent","prompt"]}}}}`)
}
func (Subagent) Mutating() bool { return false }

// Untimed: the child session runs under its own turn budget, so bounding the parent's
// wait would only shorten the work the child was asked to do.
func (Subagent) Untimed() bool { return true }

// Executes is true: the child runs the catalog, so the socket cannot stop at what
// this call itself is marked as.
func (Subagent) Executes() bool { return true }
func (Subagent) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Op    string `json:"op"`
		Agent string `json:"agent"`
		Tasks []struct {
			Agent string `json:"agent"`
		} `json:"tasks"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	switch a.Op {
	case "list", "wait", "kill":
		return "subagent", []string{"background:" + a.Op}, nil
	}
	names := []string{a.Agent}
	for _, t := range a.Tasks {
		names = append(names, t.Agent)
	}
	return "subagent", names, nil
}

type subagentInput struct {
	Op         string              `json:"op"`
	ID         string              `json:"id"`
	WaitMS     int                 `json:"waitMs"`
	Agent      string              `json:"agent"`
	Prompt     string              `json:"prompt"`
	Background bool                `json:"background"`
	Isolate    bool                `json:"isolate"`
	Tasks      []core.SubagentTask `json:"tasks"`
	// 单个任务可在 tasks[].model 里自带模型；展开成 []core.SubagentTask 时原样带上。
}

func (Subagent) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a subagentInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	switch a.Op {
	case "", "spawn":
		return subagentSpawn(ctx, env, a)
	case "list", "wait", "kill":
		return subagentManage(ctx, env, a)
	default:
		return Result{}, fmt.Errorf("unknown op %q", a.Op)
	}
}

func subagentSpawn(ctx context.Context, env *Env, a subagentInput) (Result, error) {
	if env.Spawn == nil {
		return Result{}, fmt.Errorf("subagents are not configured")
	}
	if a.Background && a.Isolate {
		// A background run ends in a notice, and a notice is not a turn: nobody is
		// left holding the patch to apply it.
		return Result{}, fmt.Errorf("a background subagent has no turn to apply a patch, so it cannot be isolated; run it in the shared directory or wait for it")
	}
	opts := core.SpawnOptions{RootCallID: env.CallID, Isolate: a.Isolate}

	if len(a.Tasks) > 0 {
		if env.SpawnAll == nil {
			return Result{}, fmt.Errorf("parallel subagents are not configured; call them one at a time")
		}
		out, err := env.SpawnAll(ctx, a.Tasks, opts)
		if err != nil {
			return Result{}, err
		}
		var b strings.Builder
		refs := make([]core.SubagentRef, 0, len(out))
		for i, o := range out {
			fmt.Fprintf(&b, "## %d. %s\n", i+1, o.Task.Agent)
			if o.Err != "" {
				b.WriteString("failed: " + o.Err + "\n")
				continue
			}
			b.WriteString(strings.TrimSpace(o.Result.Text) + "\n")
			writeHandback(&b, o.Result)
			refs = append(refs, core.SubagentRef{SessionID: o.Result.SessionID, Agent: o.Task.Agent})
		}
		return Result{
			Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes),
			Data:   subagentData(refs),
		}, nil
	}

	if a.Background {
		agent := a.Agent
		quiet := opts
		quiet.OnDelta = nil
		bctx, cancel := context.WithCancel(context.Background())
		var run *SubagentRun
		if env.Subagents != nil {
			var err error
			run, err = env.Subagents.Start(env.SessionID, agent, a.Prompt, cancel)
			if err != nil {
				cancel()
				return Result{}, err
			}
		}
		go func() {
			defer cancel()
			res, err := env.Spawn(bctx, agent, a.Prompt, quiet)
			level, title := "info", "子智能体 "+agent+" 已完成"
			text := res.Text
			errText := ""
			if err != nil {
				level, title = "error", "子智能体 "+agent+" 失败"
				text = err.Error()
				errText = err.Error()
			}
			if run != nil {
				run.Finish(res.Text, errText)
			}
			if env.Notify != nil {
				env.Notify(core.EvNotice, map[string]any{
					"level": level, "message": title, "title": title,
					"body": clamp(env, text, 4<<10),
				})
			}
		}()
		if run != nil {
			return Result{
				Output: fmt.Sprintf("Subagent %q started in the background as %s. Consume its result with subagent op=wait id=%s (blocks up to waitMs, default 60s); op=list shows background subagents, op=kill stops one. The result also arrives as a notice.",
					agent, run.ID, run.ID),
				Data: subagentData([]core.SubagentRef{{Agent: agent, ID: run.ID}}),
			}, nil
		}
		return Result{Output: fmt.Sprintf("Subagent %q started in the background; its result arrives as a notice.", a.Agent)}, nil
	}

	res, err := env.Spawn(ctx, a.Agent, a.Prompt, opts)
	if err != nil && res.Text == "" && res.Patch == "" {
		return Result{}, err
	}
	out := strings.TrimSpace(res.Text)
	if out == "" {
		out = "(no text)"
	}
	if len(res.Trail) > 0 {
		out += "\n\nActions taken:\n- " + strings.Join(res.Trail, "\n- ")
	}
	var b strings.Builder
	b.WriteString(out)
	writeHandback(&b, res)
	if err != nil {
		fmt.Fprintf(&b, "\n\n(note: %s)", err.Error())
	}
	return Result{
		Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes),
		Data:   subagentData([]core.SubagentRef{{SessionID: res.SessionID, Agent: a.Agent}}),
	}, nil
}

// subagentData keeps a child pointer off the durable tool part when there is no
// child to open — a failed spawn before any session existed, for instance.
func subagentData(refs []core.SubagentRef) map[string]any {
	kept := refs[:0]
	for _, r := range refs {
		if r.SessionID != "" || r.ID != "" {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return map[string]any{SubagentArtifact: kept}
}

// subagentManage is the door back onto background children: list them, wait for
// one's result, or stop one. Waiting is the point — a model that can block on the
// result does not spend its turn polling a listing that never shows children.
func subagentManage(ctx context.Context, env *Env, a subagentInput) (Result, error) {
	if env.Subagents == nil {
		return Result{}, fmt.Errorf("background subagents are not configured")
	}
	if a.Op == "list" {
		runs := env.Subagents.List(env.SessionID)
		var b strings.Builder
		b.WriteString("Background subagents:\n")
		if len(runs) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, run := range runs {
			age := time.Since(run.Started).Round(time.Second)
			fmt.Fprintf(&b, "  %s  %s  %s  %s ago  %s\n", run.ID, run.Agent, run.State(), age, commandTitle(run.Prompt))
		}
		b.WriteString("op=wait id=... consumes a result (waitMs blocks up to that long); op=kill stops one. A finished run is forgotten when a newer one needs the room.")
		return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}, nil
	}

	if a.ID == "" {
		return Result{}, fmt.Errorf("id is required; op=list shows the ids")
	}
	run, err := env.Subagents.Get(a.ID)
	if err != nil {
		return Result{}, err
	}
	if run.Scope != env.SessionID {
		return Result{}, fmt.Errorf("%s belongs to another session", run.ID)
	}
	if a.Op == "kill" {
		if !run.Kill() {
			return Result{Output: fmt.Sprintf("%s had already finished (%s).", run.ID, run.State())}, nil
		}
		return Result{Output: fmt.Sprintf("Killing %s (%s); op=wait id=%s will report it stopped.", run.ID, run.Agent, run.ID)}, nil
	}

	wait := time.Duration(a.WaitMS) * time.Millisecond
	if wait <= 0 {
		wait = 60 * time.Second
	}
	if wait > 10*time.Minute {
		wait = 10 * time.Minute
	}
	if !run.Wait(ctx, wait) {
		return Result{Output: fmt.Sprintf("%s (%s) still running after %s. Wait again with op=wait id=%s, or op=kill to stop it.",
			run.ID, run.Agent, time.Since(run.Started).Round(time.Second), run.ID)}, nil
	}
	text, errText, killed := run.Outcome()
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s) %s", run.ID, run.Agent, run.State())
	if killed {
		b.WriteString(" (stopped by op=kill)")
	}
	b.WriteString(":\n")
	if strings.TrimSpace(text) != "" {
		b.WriteString(strings.TrimSpace(text))
	} else if errText == "" {
		b.WriteString("(no text)")
	}
	if errText != "" {
		fmt.Fprintf(&b, "\n\nerror: %s", errText)
	}
	return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}, nil
}

// writeHandback appends what an isolated child changed. The patch is the child's
// work in the only form that keeps the caller's tree under the caller's own tool
// calls, so it is printed as what to apply, not as a summary of what happened.
func writeHandback(b *strings.Builder, res core.SpawnResult) {
	if strings.TrimSpace(res.Patch) != "" {
		b.WriteString("\n\nChanges in the child's private tree, for the patch tool:\n")
		b.WriteString(strings.TrimSpace(res.Patch))
		b.WriteString("\n")
	}
	if len(res.PatchNotes) > 0 {
		b.WriteString("\nThe patch could not carry:\n- " + strings.Join(res.PatchNotes, "\n- ") + "\n")
	}
}
