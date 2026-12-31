package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/hooks"
	"copher/internal/id"
	"copher/internal/policy"
	"copher/internal/shell"
	"copher/internal/tool"
	"copher/internal/undo"
	"copher/internal/workflow"
)

type toolJob struct {
	part  *core.Part
	t     tool.Tool
	input json.RawMessage
	// paths are the resources Authorize reported; for the writing tools they are
	// the files being changed, which is what diagnostics are collected for.
	paths []string
	// action is Authorize's action; "edit" is what the writing tools report, and
	// only their resources are real filesystem paths worth journaling for undo.
	action string
	// notes is what a PreToolUse hook had to say while still allowing the call.
	notes []string
}

// EnvFor builds the execution environment a host's tools run in.
//
// It is exported because calling a tool does not need a model: the MCP server
// front door runs the same registry, and a second wiring of the same environment
// is how spill, tasks, shells, formatters and subagents start disagreeing with
// what the agent itself sees.
func (e *Engine) EnvFor(h core.Host) *tool.Env {
	meta := h.Meta()
	// The session's own root when it has one: a delegated child working in a private
	// checkout must not keep the workspace as its writable root, or an absolute path
	// naming the tree that checkout was copied from is still a way to edit it.
	root := meta.SandboxRoot
	if root == "" {
		root = e.cfg.Root
		// A session opened outside the daemon's project root belongs to its own
		// directory, not to the tree the daemon happened to start in. Keeping the
		// daemon root here would let the shell sandbox and container mount treat
		// that unrelated tree as writable workspace.
		if !withinDir(root, h.Workdir()) {
			root = h.Workdir()
		}
	}
	env := &tool.Env{
		SessionID: h.ID(),
		Workdir:   h.Workdir(),
		Root:      root,
		Config:    e.cfg,
		Agent:     meta.Agent,
		Mode:      meta.Mode,
		Model:     meta.Model,
		Ask:       h.Ask,
		AskForm:   h.Form,
		Tasks:     e.tasks,
		Jobs:      e.jobs,
		Memory:    e.memory,
		ProjectID: e.cfg.Project,
		Workflows: e.workflows,
		RunWorkflow: func(wctx context.Context, spec *workflow.Spec) workflow.Run {
			r := &workflow.Runner{
				Cmd:     workflow.ExecCommand,
				Log:     e.log,
				Workdir: h.Workdir(),
				Agent: func(actx context.Context, agent, prompt, mode string) (string, error) {
					if e.spawn == nil {
						return "", errors.New("subagents are not configured, so agent steps cannot run")
					}
					if agent == "" {
						agent = meta.Agent
					}
					res, err := e.spawn(actx, meta, agent, prompt, core.SpawnOptions{Mode: mode})
					return res.Text, err
				},
			}
			return r.Run(wctx, spec)
		},
		Notify:     func(typ string, data any) { h.Emit(typ, data) },
		Save:       func(typ string, data any) { h.Save(typ, data) },
		Spill:      e.spill,
		SpillFile:  e.spillFile,
		Snapshots:  e.snapshots,
		Shells:     e.shells,
		Terminals:  e.terminals,
		Background: e.backgrounds,
		Subagents:  e.subagents,
		Sandbox:    e.sandbox,
		LSP:        e.lsp,
		MCP:        e.mcp,
		Providers:  e.providers,
		Format: func(fctx context.Context, path string, content []byte) ([]byte, string) {
			if e.lsp == nil {
				return content, ""
			}
			return e.lsp.Format(fctx, path, content)
		},
		// A Code Mode script gets exactly the tools this session is allowed to use
		// right now, and each call goes back through gate: composing calls in
		// JavaScript must not turn out to be a way around a permission rule.
		Allowed: func() []tool.Tool { return e.toolsFor(e.agentFor(h), h) },
		Run: func(rctx context.Context, name string, input json.RawMessage) (tool.Result, error) {
			for _, t := range e.toolsFor(e.agentFor(h), h) {
				if t.Name() == name {
					return e.RunTool(rctx, h, t, input)
				}
			}
			if _, ok := e.tools.Get(name); !ok {
				return tool.Result{}, fmt.Errorf("unknown tool %q", name)
			}
			return tool.Result{}, fmt.Errorf("tool %q is not enabled for agent %q", name, h.Meta().Agent)
		},
		LoadSkill: func(name string) (string, bool) {
			if e.skills == nil {
				return "", false
			}
			body, ok := e.skills.LoadBody(name)
			if ok {
				e.recordSkillLoad(h.ID(), name)
			}
			return body, ok
		},
		Spawn: func(sctx context.Context, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
			if e.spawn == nil {
				return core.SpawnResult{}, errors.New("subagents are not configured")
			}
			if opts.OnDelta == nil {
				opts.OnDelta = func(d core.SubagentDelta) { h.Emit(core.EvSubagentDelta, d) }
			}
			return e.spawn(sctx, h.Meta(), agent, prompt, opts)
		},
		SpawnAll: func(sctx context.Context, tasks []core.SubagentTask, opts core.SpawnOptions) ([]core.SpawnOutcome, error) {
			if e.spawnAll == nil {
				return nil, errors.New("subagents are not configured")
			}
			if opts.OnDelta == nil {
				opts.OnDelta = func(d core.SubagentDelta) { h.Emit(core.EvSubagentDelta, d) }
			}
			return e.spawnAll(sctx, h.Meta(), tasks, opts, e.cfg.Limits.MaxParallelTools)
		},
	}
	// A background task outlives the turn that started it, so the callback cannot
	// close over h: the host may be done by the time the command exits. The
	// session id is the durable fact the follow-up needs.
	if e.backgroundDone != nil {
		sid := h.ID()
		done := e.backgroundDone
		env.BackgroundDone = func(info shell.BackgroundInfo) { done(sid, info) }
	}
	// A host that can hear a steer hands its wake channel to the tools that act
	// on one; the engine dispatches the rest under the tool's declared mode.
	if sw, ok := h.(core.SteerWatch); ok {
		env.SteerWake = sw.SteerWake
	}
	if sf, ok := h.(core.SteerForcer); ok {
		env.SteerForceNow = sf.SteerForceNow
	}
	if peek, ok := h.(core.SteerPeek); ok {
		waiting := steerArrival(peek)
		env.SteerWaiting = waiting
		// One interjection forced is one line in the transcript, even when the
		// step held several calls and every one of them felt the cut.
		var once sync.Once
		env.SteerForced = func() {
			once.Do(func() {
				waited := time.Duration(0)
				if at, ok := waiting(); ok {
					waited = time.Since(at)
				}
				e.saveSteerForced(h, "", waited)
			})
		}
	}
	return env
}

// gatedCall is a tool call that has cleared validation, the hooks and the
// permission layer, and is ready to run.
type gatedCall struct {
	input  json.RawMessage
	args   map[string]any
	action string
	paths  []string
	notes  []string
}

// schemaShape is the part of an advertised JSON Schema the gate can act on: which
// argument names exist, which cannot be left out, and whether the tool says it
// takes more than it lists.
type schemaShape struct {
	Properties           map[string]json.RawMessage `json:"properties"`
	Required             []string                   `json:"required"`
	AdditionalProperties *bool                      `json:"additionalProperties"`
}

// checkArgs rejects arguments a tool never advertised, and calls that omit a field
// it cannot do without.
//
// Before this, an undeclared name was dropped in silence: `old_text` for
// `oldString` came back as a puzzling no-match, and the step it cost looked like
// the model's mistake rather than a message naming the field and the ones that
// exist. Proxied tools are exempt — an MCP server's schema is its own
// self-description, and refusing an unlisted field there would break servers that
// really do take one.
func checkArgs(t tool.Tool, args map[string]any) error {
	raw := t.Schema()
	if len(raw) == 0 {
		return nil
	}
	var s schemaShape
	if err := json.Unmarshal(raw, &s); err != nil || len(s.Properties) == 0 {
		return nil
	}
	strict := !tool.IsProxied(t) && (s.AdditionalProperties == nil || !*s.AdditionalProperties)
	if strict {
		var unknown []string
		for k := range args {
			if _, ok := s.Properties[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			accepted := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				accepted = append(accepted, k)
			}
			sort.Strings(accepted)
			return fmt.Errorf("%s takes no argument %s; its arguments are %s",
				t.Name(), strings.Join(unknown, ", "), strings.Join(accepted, ", "))
		}
	}
	var missing []string
	for _, r := range s.Required {
		if _, ok := args[r]; !ok {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%s requires %s", t.Name(), strings.Join(missing, ", "))
	}
	return nil
}

// gate is the single place where a call is validated, tightened by a PreToolUse
// hook and put to the host's permission layer. runTools and RunTool share it on
// purpose: a socket with no model behind it must not end up more permissive than
// a turn, and a second copy of this sequence is where the two would drift.
//
// callID is the tool call the decision belongs to. It goes to the permission layer
// with the check because the trail row is written here, before the work, and what the
// work returned only exists afterwards — the call id is the one name both halves have.
func (e *Engine) gate(ctx context.Context, h core.Host, t tool.Tool, raw json.RawMessage, callID string) (gatedCall, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if !json.Valid(raw) {
		return gatedCall{}, errors.New("invalid JSON arguments")
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return gatedCall{}, errors.New("tool arguments must be a JSON object: " + err.Error())
	}
	if err := checkArgs(t, args); err != nil {
		return gatedCall{}, err
	}
	action, paths, err := t.Authorize(raw)
	if err != nil {
		return gatedCall{}, errors.New("invalid arguments: " + err.Error())
	}
	if action == "" {
		action = t.Name()
	}
	// A read of a declared machine stays quiet because the person put that machine
	// in the inventory and can be shown its label. A read of a machine nobody
	// declared has no label to show — an approval for it would be signed blind —
	// so it stops being a read: both the `host` argument and a typed `ssh host`
	// line land here, and both go back to being a decision with the host named on
	// the dialog. allowUnlisted is the person opting into the blind case; this is
	// the floor for when they have not.
	if action == policy.ActionShellRemoteRead {
		for _, r := range paths {
			host, _, ok := policy.SplitRemoteResource(r)
			if !ok {
				continue
			}
			if _, declared := e.cfg.RemoteView().Resolve(host); !declared {
				action = policy.ActionShellRemote
				break
			}
		}
	}
	// A hook gets the first say: exit 2 refuses the call before anyone is asked to
	// approve it. Hooks can only tighten permissions, never grant.
	//
	// The hook and the permission layer both record what they were asked — the
	// trail row keeps its resources, a client may persist the request — so they
	// see the masked rendering of the same line, and a password in a command does
	// not become a password in the audit. Masking is deterministic, so an
	// "always allow" stored under the masked text still answers the same line
	// typed on a later turn. Execution is unaffected: the tool runs from the raw
	// arguments, which is what it needs to do the actual job.
	askResources := paths
	askTitle := remoteLineTitle(e.cfg, t.Name(), action, paths, args, permissionTitle(e.cfg, t.Name(), args))
	if e.mask != nil {
		askResources = make([]string, 0, len(paths))
		for _, r := range paths {
			m, _ := e.mask.Text(r)
			askResources = append(askResources, m)
		}
		m, _ := e.mask.Text(askTitle)
		askTitle = m
	}
	pre := e.preToolHook(ctx, h, t.Name(), askResources, raw)
	if pre.Block {
		return gatedCall{}, errors.New("blocked by hook: " + pre.Reason)
	}
	// PermissionRequest runs just before the person is asked. A hook may veto with
	// exit 2 (same floor as PreToolUse) but never approve on the person's behalf;
	// its stdout is carried into the prompt as context, not into the decision.
	if e.hooks != nil && e.hooks.Enabled() {
		if pv := e.hooks.Run(ctx, hooks.PermissionRequest, hooks.Payload{
			SessionID: h.ID(), Workdir: h.Workdir(), Tool: t.Name(),
			Resources: askResources, Input: askTitle,
		}); pv.Block {
			return gatedCall{}, errors.New("permission blocked by hook: " + pv.Reason)
		}
	}
	decision, err := h.Ask(ctx, core.PermissionCheck{
		Action:    action,
		Resources: askResources,
		Title:     askTitle,
		CallID:    callID,
	})
	if err != nil {
		return gatedCall{}, errors.New("permission denied: " + err.Error())
	}
	if decision == core.DecisionReject {
		return gatedCall{}, errors.New("the user rejected this tool call")
	}
	return gatedCall{input: raw, args: args, action: action, paths: paths, notes: pre.Notes}, nil
}

// toolReuseWindow is how far back an identical read-only call may be answered
// from an earlier one. The duplicates worth catching are accidental and close
// together — the model re-reading a file whose output the runtime just clipped,
// which is what one session did to README.md fourteen times — while a reading
// from hundreds of results ago is a request for what the file holds now, and
// nothing outside this process promised not to change it.
const toolReuseWindow = 12

// neverReuse names the calls a person answers. A second identical question is a
// question the user has to be asked again, not one the runtime may settle from
// the last answer. inspect_file belongs here for a different reason: its answer
// travels in two channels, the text and the pictures hung on Result.Data, and a
// reused call refills only the first (finishReuse sets tp.Output) — so a replayed
// look would report what a page says with no page in front of the model.
var neverReuse = map[string]bool{"question": true, "inspect_file": true}

// freshResult is one read-only result this session already produced, and where
// it sits among the results still in front of the model.
type freshResult struct {
	callID string
	output string
	// since counts the tool results newer than this one. trimOldToolOutputs keeps
	// the newest toolKeepRecent of them whole, so while since stays below that the
	// full text is already in the request, and the duplicate can be answered with a
	// pointer to it instead of a second copy of the same bytes.
	since int
}

func (f freshResult) answer() string {
	if f.since < toolKeepRecent {
		return "[与更早一次同名同参数的调用 " + f.callID + " 完全相同；它的完整输出仍在上方，本次没有重复执行。" +
			"需要那份内容请直接引用上文，不要再请求同一次读取。]"
	}
	return "[与更早一次同名同参数的调用 " + f.callID + " 相同，本次没有重复执行；结果原文如下]\n" + f.output
}

// reusedCall is a call answered from an earlier one instead of being performed.
type reusedCall struct {
	j  toolJob
	fr freshResult
}

// reusable reports whether a tool's result may be handed back a second time
// without running it. Anything that writes, anything that reaches a program or a
// child agent, and anything whose semantics belong upstream (an MCP server or
// plugin advertising its own schema — a "send" tool looks read-only from here) is
// out: suppressing a call the model meant as a second action is a worse bug than
// the tokens it saves.
func (e *Engine) reusable(t tool.Tool) bool {
	if neverReuse[t.Name()] {
		return false
	}
	return !t.Mutating() && !tool.CanExecute(t) && !tool.IsProxied(t)
}

// callKey identifies one call by tool name and arguments, with the arguments
// canonicalised so a reordered or differently spaced object still matches.
func callKey(name, raw string) string {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return name + "\x00" + strings.TrimSpace(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return name + "\x00" + strings.TrimSpace(raw)
	}
	return name + "\x00" + string(b)
}

// freshResults indexes the reusable results the session holds, walking from the
// newest backwards. It stops at the first call that could have changed something —
// a write, a program, a child agent, an upstream tool, or a name the registry no
// longer knows — because past that point an earlier reading is no evidence about
// the present.
func (e *Engine) freshResults(h core.Host, registry map[string]tool.Tool) map[string]freshResult {
	out := map[string]freshResult{}
	msgs := h.Messages()
	since := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		for j := len(m.Parts) - 1; j >= 0; j-- {
			p := m.Parts[j]
			if p == nil || p.Tool == nil {
				continue
			}
			t, known := registry[p.Tool.Name]
			if !known || !e.reusable(t) {
				return out
			}
			if p.Tool.State == core.StateDone && p.Tool.Output != "" {
				key := callKey(p.Tool.Name, p.Tool.RawInput)
				if _, seen := out[key]; !seen {
					out[key] = freshResult{callID: p.Tool.CallID, output: p.Tool.Output, since: since}
				}
			}
			since++
			if since >= toolReuseWindow {
				return out
			}
		}
	}
	return out
}

// RunTool executes one call for a host with no model in the loop. The MCP front
// door uses it so that tools/call answers to the same hooks and policy an agent
// turn does: the socket inherits the session's permission mode, its undo journal
// and its write refusal, and cannot be used as a door around them.
func (e *Engine) RunTool(ctx context.Context, h core.Host, t tool.Tool, input json.RawMessage) (tool.Result, error) {
	// A call with no model behind it still gets an id: the trail row the gate writes
	// is keyed by it, and a remote command that came in through this door rather than
	// a turn is the same command on the same server.
	callID := id.New("call")
	g, err := e.gate(ctx, h, t, input, callID)
	if err != nil {
		return tool.Result{}, err
	}
	env := e.EnvFor(h)
	env.CallID = callID
	ub := e.undo.Begin(h.ID(), h.Workdir(), truncateLabel(t.Name()))
	defer func() {
		if cerr := ub.Commit(context.WithoutCancel(ctx)); cerr != nil {
			e.log.Warn("undo journal", "session", h.ID(), "err", cerr)
		}
	}()
	var note string
	if g.action == "edit" {
		note = ub.Before(g.paths)
	}
	started := time.Now()
	// The same steering policy applies through this front door: a Code Mode loop
	// that fetches pages is interruptible exactly like the turn that started it.
	res, err := e.runToolSteered(ctx, t, env, g.input)
	recordOutcome(ctx, h, callID, res)
	// The MCP front door runs a tool with no turn around it, and a call that is not
	// counted here is a call that never appears in the numbers at all.
	e.met.ToolCall(t.Name(), time.Since(started), err)
	if len(g.notes) > 0 {
		if res.Output != "" {
			res.Output += "\n"
		}
		res.Output += strings.Join(g.notes, "\n")
	}
	if note != "" {
		if res.Output != "" {
			res.Output += "\n"
		}
		res.Output += note
	}
	return res, err
}

// maskCallArgs rewrites credential-shaped text out of the stored copy of a call:
// the raw argument JSON and every string argument in the decoded map. It is
// deliberately called after the gate: authorization and the permission layer saw
// the real line (and stored real, credential-peeled resources for the remote
// shapes), and only the record that outlives the call is scrubbed.
func (e *Engine) maskCallArgs(p *core.Part) {
	if e.mask == nil || p == nil || p.Tool == nil {
		return
	}
	if p.Tool.RawInput != "" {
		if masked, n := e.mask.Text(p.Tool.RawInput); n > 0 {
			p.Tool.RawInput = masked
		}
	}
	for k, v := range p.Tool.Input {
		if s, ok := v.(string); ok && s != "" {
			if masked, n := e.mask.Text(s); n > 0 {
				p.Tool.Input[k] = masked
			}
		}
	}
}

// runTools authorizes every requested tool call, then executes read-only tools
// in parallel and mutating tools serially. Tool failures become tool results;
// only cancellation aborts the turn. ub, when set, journals the files the writing
// tools change so the turn can be undone as one group.
//
// It returns the calls that actually reached a tool. A call the gate refused — denied
// by policy, blocked by a hook, an unknown tool — is recorded on the transcript with
// its error and never dispatched, and nothing downstream may read that as work done:
// it is what the evidence gate keys on, and a turn cannot owe proof of a change it was
// not allowed to make.
func (e *Engine) runTools(ctx context.Context, h core.Host, asst *core.Message, calls []*core.Part, registry map[string]tool.Tool, ub *undo.Batch) ([]*core.Part, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	env := e.EnvFor(h)
	// What this session already fetched, so an identical read-only call can be
	// answered without running the work a second time.
	fresh := e.freshResults(h, registry)

	var jobs []toolJob
	var reused []reusedCall
	for _, part := range calls {
		if part == nil || part.Tool == nil {
			continue
		}
		name := part.Tool.Name
		t, ok := registry[name]
		if !ok {
			setToolError(part, fmt.Sprintf("unknown tool %q", name))
			continue
		}
		g, err := e.gate(ctx, h, t, json.RawMessage(part.Tool.RawInput), part.Tool.CallID)
		if err != nil {
			setToolError(part, err.Error())
			continue
		}
		part.Tool.Input = g.args
		// The stored copy of the call must not keep a credential the model typed
		// into it. Output has always been masked on its way in; this is the other
		// half — the `sshpass -p <secret>` that arrives as an argument, is streamed
		// to the interface, is persisted with the message, and is replayed into
		// every future request's context. What runs is untouched: the tool executes
		// from g.input, the bytes as handed over. Only the record is scrubbed, and a
		// record that says `[redacted ssh password]` is still auditable — it shows
		// a password was handed, which is the fact that matters afterwards.
		e.maskCallArgs(part)
		// The state stays where the stream left it — queued — until this call's wave
		// actually takes it up. Marking it running here is what made a shell waiting
		// forty seconds behind four edits report forty seconds of work it never did,
		// and left a reader with no way to tell a queue from a task.
		// The hook and the permission check have already had their say: the call is
		// allowed, it just does not need to be performed again.
		if e.reusable(t) {
			if fr, hit := fresh[callKey(name, part.Tool.RawInput)]; hit && fr.callID != part.Tool.CallID {
				reused = append(reused, reusedCall{j: toolJob{part: part, t: t}, fr: fr})
				continue
			}
		}
		jobs = append(jobs, toolJob{part: part, t: t, input: g.input, paths: g.paths, action: g.action, notes: g.notes})
	}
	h.UpdateMessage(asst)

	// The dispatched calls, in model order. A reused answer counts as dispatched: the
	// bytes did not run twice, but the turn really did get that result.
	ran := make([]*core.Part, 0, len(jobs)+len(reused))
	for _, j := range jobs {
		ran = append(ran, j.part)
	}
	for _, r := range reused {
		ran = append(ran, r.j.part)
	}

	if len(jobs) == 0 && len(reused) == 0 {
		return nil, nil
	}

	var mu sync.Mutex
	// publish records the finished call: the event the interface streams and the
	// transcript copy the actor takes. Callers hold mu, which is the whole point of
	// it — see apply.
	publish := func(j toolJob) {
		h.Emit(core.EvToolDelta, map[string]any{
			"sessionID": h.ID(), "messageID": asst.ID, "partID": j.part.ID,
			"tool": j.part.Tool.Name, "callID": j.part.Tool.CallID, "state": j.part.Tool.State,
		})
		h.UpdateMessage(asst)
	}
	// begin records the moment a call stops waiting and starts running. It is the
	// only place `running` is set, and the only place the start clock is taken, so
	// the duration apply reports is execution and nothing else.
	//
	// It publishes the ephemeral delta and not the message copy: a sibling in the
	// same wave is filling this message with output right now, and cloning the whole
	// thing N times per step to record a start time would cost more than the start
	// time is worth. The durable copy lands with the finish, and a client that
	// reconnects into a half-finished wave sees the call as still waiting — which is
	// a frame behind the truth, not wrong.
	begin := func(j toolJob) {
		mu.Lock()
		defer mu.Unlock()
		tp := j.part.Tool
		tp.State = core.StateRunning
		tp.StartedAt = time.Now().UTC()
		h.Emit(core.EvToolDelta, map[string]any{
			"sessionID": h.ID(), "messageID": asst.ID, "partID": j.part.ID,
			"tool": tp.Name, "callID": tp.CallID, "state": tp.State,
		})
	}
	// apply finishes one call, and the lock spans everything that touches the part —
	// the hook and the diagnostics included. A sibling in the same wave is publishing
	// the same message meanwhile, and the actor copies the message to persist it, so a
	// part written during that copy is a data race on a struct nobody locks.
	//
	// Finishing a tool call is therefore serial; running it is not. The two extra
	// steps are bounded (a hook by hooks.timeout, a language server by lsp.wait) and
	// only ever land on a call that has already returned.
	apply := func(j toolJob, res tool.Result, err error) {
		mu.Lock()
		defer mu.Unlock()
		tp := j.part.Tool
		tp.EndedAt = time.Now().UTC()
		if err != nil {
			tp.State = core.StateError
			tp.Error = e.output(j.t, err.Error())
			if res.Output != "" {
				tp.Output = e.clampOutput(e.output(j.t, res.Output))
			}
		} else {
			tp.State = core.StateDone
			tp.Output = e.clampOutput(e.output(j.t, res.Output))
		}
		if len(j.notes) > 0 {
			tp.Output = e.clampOutput(tp.Output + "\n\n" + strings.Join(j.notes, "\n"))
		}
		// Pictures travel by path: the output is text and only a file part on a
		// message becomes an image a provider will accept.
		if imgs := tool.ImagesOf(res.Data); len(imgs) > 0 {
			tp.Images = append(tp.Images, imgs...)
		}
		// A live session is pointed at rather than quoted: the bytes are on the terminal
		// page, and a copy in the transcript would be a version of them nobody keeps in
		// step.
		if ref, ok := tool.TerminalOf(res.Data); ok {
			tp.Terminal = ref
		}
		// Child sessions are the durable counterpart of the live subagent feed: the
		// feed only exists while events stream, but the tool card must still know
		// which child to open after a restart.
		if refs := tool.SubagentOf(res.Data); len(refs) > 0 {
			tp.Subagents = refs
		}
		// The duration the transcript records and the duration the scrape sees are
		// one measurement, taken here.
		e.met.ToolCall(j.t.Name(), tp.EndedAt.Sub(tp.StartedAt), err)
		// What the call did goes onto the trail row the gate wrote for it, before the
		// hook runs: a hook that reads the trail must not find the decision without its
		// outcome.
		recordOutcome(ctx, h, tp.CallID, res)
		e.postToolHook(ctx, h, j, tp)
		if err != nil {
			e.postToolFailureHook(ctx, h, j, tp)
		}
		// Diagnostics belong to a write: the model asked what the language server
		// thinks of the file it just changed. A read reports what it read.
		if j.t.Mutating() {
			e.annotateDiagnostics(ctx, h, j)
		}
		publish(j)
	}

	// A reused answer is published like any other call, but it is not measured and
	// no hook sees it: nothing ran, and a PostToolUse hook firing for work the
	// runtime skipped would report an execution that never happened.
	finishReuse := func(r reusedCall) {
		mu.Lock()
		defer mu.Unlock()
		tp := r.j.part.Tool
		now := time.Now().UTC()
		tp.StartedAt, tp.EndedAt = now, now
		tp.State = core.StateDone
		tp.Output = e.clampOutput(r.fr.answer())
		publish(r.j)
	}
	for _, r := range reused {
		finishReuse(r)
	}

	// Partition preserving model order.
	var readOnly, mutating []toolJob
	for _, j := range jobs {
		if j.t.Mutating() {
			mutating = append(mutating, j)
		} else {
			readOnly = append(readOnly, j)
		}
	}

	if len(readOnly) > 0 {
		limit := e.cfg.Limits.MaxParallelTools
		if limit <= 0 {
			limit = 16
		}
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(limit)
		for _, j := range readOnly {
			j := j
			g.Go(func() error {
				begin(j)
				// Each call gets its own copy of the environment so a subagent can be
				// tagged with the call that spawned it: siblings report through one
				// channel and the TUI still knows which card each line belongs to.
				jenv := *env
				jenv.CallID = j.part.Tool.CallID
				res, err := e.runToolSteered(gctx, j.t, &jenv, j.input)
				apply(j, res, err)
				if gctx.Err() != nil {
					return gctx.Err()
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return ran, err
		}
	}

	// Mutating tools used to run strictly one at a time, but two writes to
	// different files are as independent as two reads: jobs whose file sets do not
	// intersect share a parallel wave, and anything else (a shell, a git, a path
	// already being written) waits for the wave before it. Order within one file
	// stays exactly as the model wrote it; order across files cannot matter.
	if len(mutating) > 0 {
		limit := e.cfg.Limits.MaxParallelTools
		if limit <= 0 {
			limit = 16
		}
		waves := planWaves(mutating, h.Workdir())
		// The snapshots have to happen before their wave writes, and from one
		// goroutine: the undo batch is not safe for concurrent Before calls.
		// Cross-wave snapshots stay in wave order, so the first reading of a file
		// is still the file's state before the first wave that touches it.
		for _, w := range waves {
			if err := ctx.Err(); err != nil {
				return ran, err
			}
			notes := make([]string, len(w))
			for i, j := range w {
				notes[i] = ub.Before(editPaths(j))
			}
			runJob := func(rctx context.Context, j toolJob, note string) {
				begin(j)
				jenv := *env
				jenv.CallID = j.part.Tool.CallID
				res, err := e.runToolSteered(rctx, j.t, &jenv, j.input)
				if note != "" {
					if res.Output != "" {
						res.Output += "\n"
					}
					res.Output += note
				}
				apply(j, res, err)
			}
			if len(w) == 1 {
				runJob(ctx, w[0], notes[0])
				continue
			}
			g, gctx := errgroup.WithContext(ctx)
			g.SetLimit(limit)
			for i := range w {
				i := i
				g.Go(func() error {
					runJob(gctx, w[i], notes[i])
					return nil
				})
			}
			_ = g.Wait() // tool failures become tool results; they never abort here
		}
	}
	if e.hooks != nil && e.hooks.Enabled() {
		var names []string
		for _, p := range ran {
			if p != nil && p.Tool != nil {
				names = append(names, p.Tool.Name)
			}
		}
		_ = e.hooks.Run(ctx, hooks.PostToolBatch, hooks.Payload{
			SessionID: h.ID(), Workdir: h.Workdir(), Resources: names,
		})
	}
	return ran, ctx.Err()
}

// recordOutcome hands what a finished call reported about itself to a host that keeps
// a trail. The tool put it in Data and the engine names the call it belongs to, so the
// outcome lands on the row the gate wrote rather than on a neighbour's.
//
// Both halves are optional by design: a tool that ran nothing worth reporting says
// nothing, and a host with no trail to complete — an embedder, a test double — has
// nowhere for it to go. Neither is a failure a model needs to hear about.
func recordOutcome(ctx context.Context, h core.Host, callID string, res tool.Result) {
	o, reported := tool.AuditOf(res.Data)
	rec, keeps := h.(core.OutcomeRecorder)
	if !reported || !keeps {
		return
	}
	rec.RecordAuditOutcome(ctx, callID, o)
}

// planWaves buckets mutating jobs into waves that may run concurrently. A job
// with an exclusive effect (anything but a file edit, or an edit that names no
// file) always forms a wave of one, so it never overlaps another write. An edit
// joins the first earlier wave none of whose members touch any of its paths.
func planWaves(jobs []toolJob, workdir string) [][]toolJob {
	exclusive := func(j toolJob) bool { return j.action != "edit" || len(j.paths) == 0 }
	waves := make([][]toolJob, 0, len(jobs))
	for _, j := range jobs {
		if exclusive(j) {
			waves = append(waves, []toolJob{j})
			continue
		}
		own := canonicalPaths(j.paths, workdir)
		placed := false
		for wi := range waves {
			clash := false
			for _, k := range waves[wi] {
				if exclusive(k) || pathsClash(canonicalPaths(k.paths, workdir), own) {
					clash = true
					break
				}
			}
			if !clash {
				waves[wi] = append(waves[wi], j)
				placed = true
				break
			}
		}
		if !placed {
			waves = append(waves, []toolJob{j})
		}
	}
	return waves
}

// canonicalPaths mirrors the undo journal's resolve so two spellings of one file
// are never scheduled side by side.
func canonicalPaths(paths []string, workdir string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if p == "~" || strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, strings.TrimPrefix(p, "~"))
			}
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(workdir, p)
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

func pathsClash(a, b []string) bool {
	set := make(map[string]bool, len(a))
	for _, p := range a {
		set[p] = true
	}
	for _, p := range b {
		if set[p] {
			return true
		}
	}
	return false
}

// editPaths are the files a writing tool is about to change; every other tool's
// resources are not paths and must not be treated as such.
func editPaths(j toolJob) []string {
	if j.action != "edit" {
		return nil
	}
	return j.paths
}

// preToolHook asks the configured hooks about a call that has not run yet. The
// matcher sees the tool name, so a hook can tell write from edit.
func (e *Engine) preToolHook(ctx context.Context, h core.Host, name string, resources []string, input json.RawMessage) hooks.Verdict {
	if e.hooks == nil || !e.hooks.Enabled() {
		return hooks.Verdict{}
	}
	return e.hooks.Run(ctx, hooks.PreToolUse, hooks.Payload{
		SessionID: h.ID(), Workdir: h.Workdir(), Tool: name,
		Resources: resources, Input: string(input),
	})
}

// postToolHook reports a finished call. Refusing after the fact would be a lie,
// so only the hook's own output is kept and appended to what the model reads.
func (e *Engine) postToolHook(ctx context.Context, h core.Host, j toolJob, tp *core.ToolPart) {
	if e.hooks == nil || !e.hooks.Enabled() {
		return
	}
	v := e.hooks.Run(ctx, hooks.PostToolUse, hooks.Payload{
		SessionID: h.ID(), Workdir: h.Workdir(), Tool: tp.Name, Resources: j.paths,
		Input: string(j.input), Output: tp.Output, Error: tp.Error,
	})
	if len(v.Notes) == 0 {
		return
	}
	tp.Output = e.clampOutput(tp.Output + "\n\n" + strings.Join(v.Notes, "\n"))
}

// postToolFailureHook reports a call that ended in an error. Like PostToolUse it
// cannot refuse after the fact; its notes are appended to what the model reads.
func (e *Engine) postToolFailureHook(ctx context.Context, h core.Host, j toolJob, tp *core.ToolPart) {
	if e.hooks == nil || !e.hooks.Enabled() {
		return
	}
	v := e.hooks.Run(ctx, hooks.PostToolUseFailure, hooks.Payload{
		SessionID: h.ID(), Workdir: h.Workdir(), Tool: tp.Name, Resources: j.paths,
		Input: string(j.input), Output: tp.Output, Error: tp.Error,
	})
	if len(v.Notes) == 0 {
		return
	}
	tp.Output = e.clampOutput(tp.Output + "\n\n" + strings.Join(v.Notes, "\n"))
}

// annotateDiagnostics appends the language server's view of the files a tool
// just wrote to that tool's output, so the model sees the syntax or type errors
// it introduced in the same place it asked for the edit. It never blocks a turn
// beyond the configured wait, and says nothing when there is nothing to say.
func (e *Engine) annotateDiagnostics(ctx context.Context, h core.Host, j toolJob) {
	if e.lsp == nil || j.part.Tool.State == core.StateError || len(j.paths) == 0 {
		return
	}
	note := e.lsp.Diagnostics(ctx, h.Workdir(), j.paths)
	if note == "" {
		return
	}
	tp := j.part.Tool
	// apply calls this before it publishes, so the appended text rides out with the
	// finish it belongs to and needs no UpdateMessage of its own.
	tp.Output = e.clampOutput(tp.Output + "\n\n" + note)
}

func setToolError(part *core.Part, msg string) {
	if part.Tool == nil {
		return
	}
	part.Tool.State = core.StateError
	part.Tool.Error = msg
	part.Tool.EndedAt = time.Now().UTC()
}

// clampOutput is the single truncation seam: every tool result, hook note and
// LSP annotation goes through it, so a truncated result always says the same
// thing and always leaves the full bytes reachable on disk.
func (e *Engine) clampOutput(s string) string {
	max := e.cfg.Limits.ToolOutputBytes
	if max <= 0 {
		max = 64 << 10
	}
	return tool.Truncate(s, max, e.spill)
}

// spill keeps the untruncated text out of the context window but off the floor.
// A store that cannot write is not worth failing a turn over, so the path is
// simply empty and the plain truncation notice is used.
func (e *Engine) spill(s string) string {
	if e.blob == nil {
		return ""
	}
	_, path, err := e.blob.Put([]byte(s))
	if err != nil {
		e.log.Warn("blob spill failed", "err", err)
		return ""
	}
	return path
}

// spillFile is the same seam for bytes a tool never held in memory.
func (e *Engine) spillFile(path string) string {
	if e.blob == nil {
		return ""
	}
	_, dest, err := e.blob.PutFile(path)
	if err != nil {
		e.log.Warn("blob spill failed", "err", err)
		return ""
	}
	return dest
}

// listResources renders a JSON array of strings for a permission prompt title.
// The batch tools take a list rather than one path, and a prompt that says
// "Read " tells the user nothing about what is about to be read.
func listResources(input map[string]any, key string) []string {
	raw, ok := input[key].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range raw {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	if len(out) > 6 {
		out = append(append([]string{}, out[:6]...), fmt.Sprintf("… %d more", len(out)-6))
	}
	return out
}

func permissionTitle(cfg *config.Config, name string, input map[string]any) string {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	short := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) > 160 {
			return core.ClipBytes(s, 160) + "…"
		}
		return s
	}
	switch name {
	case "shell":
		// Which machine is named first, because it is the part a command cannot be
		// separated from: the same text on a staging box and on production is two
		// different decisions, and a dialog that shows only the text asks about the
		// one that was already answered.
		if host := strings.TrimSpace(str("host")); host != "" {
			return "Run command on " + describeHost(cfg, host) + ": " + short(str("command"))
		}
		return "Run shell command: " + short(str("command"))
	case "terminal":
		if host := strings.TrimSpace(str("host")); host != "" {
			where := describeHost(cfg, host)
			if cmd := strings.TrimSpace(str("command")); cmd != "" {
				return "Open a terminal on " + where + " running: " + short(cmd)
			}
			return "Open an interactive shell on " + where
		}
		return "Open terminal: " + short(str("command"))
	case "background":
		return "Background commands: " + short(str("op")) + " " + short(str("id"))
	case "job":
		// The action decides the verb: a prompt that says "Create scheduled job" over
		// a delete is a lie about the one thing the person is being asked to approve.
		verb := map[string]string{"create": "Create scheduled job", "update": "Update scheduled job", "delete": "Delete scheduled job", "list": "List scheduled jobs"}[str("action")]
		if verb == "" {
			verb = "Scheduled job"
		}
		if id := str("jobId"); id != "" {
			return verb + " " + id
		}
		return verb + ": " + short(str("cron")) + " — " + short(str("prompt"))
	case "read":
		return "Read " + short(str("path"))
	case "edit", "write", "patch", "multi_edit":
		return "Modify " + short(str("filePath", "path"))
	case "delete_file":
		return "Delete " + short(str("path"))
	case "move_file":
		return "Move " + short(str("path")) + " to " + short(str("to"))
	case "list_dir":
		return "List " + short(str("path"))
	case "read_many":
		return "Read " + short(strings.Join(listResources(input, "paths"), ", "))
	case "get_file_outline":
		return "Outline of " + short(str("path"))
	case "inspect_file":
		// Naming the question here is what makes the dialog say what will be read
		// out of the file: "Read scan.pdf" invites a look at anything, and the
		// person approving it has seen neither the page nor the answer. Which model
		// ends up seeing the picture is the tool's own answer that says.
		if q := strings.TrimSpace(str("question")); q != "" {
			return "Read " + short(str("path")) + " as a picture, asking: " + short(q)
		}
		return "Read " + short(str("path")) + " as a picture"
	case "get_diagnostics":
		return "Check problems in " + short(strings.Join(listResources(input, "paths"), ", "))
	case "git":
		return "Run git " + short(str("op"))
	case "glob":
		return "Find files matching " + short(str("pattern"))
	case "grep":
		return "Search for " + short(str("pattern"))
	case "webfetch":
		return "Fetch " + short(str("url"))
	case "websearch":
		return "Search the web for " + short(str("query"))
	case "subagent":
		return "Run subagent " + short(str("agent"))
	case "skill":
		return "Load skill " + short(str("name"))
	case "question":
		return "Ask the user: " + short(str("title"))
	default:
		return "Use tool " + name
	}
}

// describeHost is the machine a remote call is about, in the words the declaration
// gives it: a bare alias is a string the model wrote, while "prod-web · prod
// (10.0.0.8)" is the box a person named and knows what is on. A host nobody declared
// is said so in the dialog, which is the last place anybody sees the request before
// the tool refuses it.
func describeHost(cfg *config.Config, alias string) string {
	if cfg == nil {
		return alias
	}
	h, ok := cfg.RemoteView().Resolve(alias)
	if !ok {
		return alias + " (not declared)"
	}
	return h.Describe(alias)
}

// remoteLineTitle retitles a shell call that reaches out through a transport line
// typed into the local shell. The `host` argument already puts the machine first
// in its title because the same text on staging and on production are two
// decisions; a typed `ssh prod ...` is the same decision wearing local clothes,
// so it gets the same words. The parenthetical keeps the title honest about the
// route: this line runs on the local launcher, without the remote pipeline's
// before-write snapshot or the machine's own audit log, and the person approving
// it should be able to see that difference, not just the host name.
func remoteLineTitle(cfg *config.Config, name, action string, paths []string, args map[string]any, fallback string) string {
	if name != "shell" || !strings.HasPrefix(action, policy.ActionShellRemote) {
		return fallback
	}
	if hostArg, _ := args["host"].(string); strings.TrimSpace(hostArg) != "" {
		return fallback // the host argument already titled it
	}
	var host string
	for _, r := range paths {
		if h, _, ok := policy.SplitRemoteResource(r); ok {
			host = h
			break
		}
	}
	if host == "" {
		return fallback
	}
	cmd, _ := args["command"].(string)
	cmd = strings.TrimSpace(cmd)
	if len(cmd) > 160 {
		cmd = core.ClipBytes(cmd, 160) + "…"
	}
	return "Run command on " + describeHost(cfg, host) + " (typed into the local shell — no remote snapshot or audit trail): " + cmd
}

// errUserStopped is the error a turn returns when the session pressed stop. It
// wraps context.Canceled so every errors.Is check downstream — the actor's
// "a cancel is not a failure" gate included — still reads it as a cancellation,
// while the text the transcript and the toast show is the person's own words.
var errUserStopped = errors.New("任务已被用户中止")

// errSteered is the cancellation cause a steered call carries: the call was not
// too slow and did not fail on its own, it was made unnecessary by a message the
// user handed to the running turn.
var errSteered = errors.New("user steering")

// runToolSteered dispatches one call under its tool's steering policy. A tool
// marked "cancel" runs on a context that dies the moment a steer arrives — the
// fetch nobody wants answered is stopped, not finished-and-ignored — and the
// error it comes back with says so, because a "context canceled" in the part the
// model reads next is indistinguishable from a bug in the harness. "soft" needs
// nothing here: the shell tool watches the wake channel itself, because only it
// knows how to stop a program without killing the call. "hold" waits for the
// step boundary, which is what steering always was — until the boundary is a
// child's whole turn, at which point the person who interjected is simply not
// being read. So a held call also runs under limits.steerForceAfter: when that
// window closes with the message still unread, the call is ended on its own
// context, leaving any sibling in the same wave alone.
//
// Every call also runs under its own cancel handle registered with the
// session's kill registry, so the person watching can stop one call from the
// interface while the turn keeps going — the same cause machinery, a different
// door.
func (e *Engine) runToolSteered(ctx context.Context, t tool.Tool, env *tool.Env, in json.RawMessage) (tool.Result, error) {
	callCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	release := e.kills.register(env.SessionID, env.CallID, cancel)
	defer release()
	if tool.SteerModeOf(t) == tool.SteerCancel && env.SteerWake != nil {
		wake := env.SteerWake()
		go func() {
			select {
			case <-callCtx.Done():
			case <-wake:
				cancel(errSteered)
			}
		}()
	}
	force := e.cfg.Limits.SteerForce
	if tool.SteerModeOf(t) == tool.SteerHold && force > 0 {
		steerForce(callCtx.Done(), force, env.SteerWake, env.SteerWaiting, env.SteerForceNow, cancel)
	}
	res, err := e.awaitTool(callCtx, cancel, t, env, in)
	if err != nil && ctx.Err() == nil {
		switch cause := context.Cause(callCtx); {
		case errors.Is(cause, errSteered):
			err = fmt.Errorf("interrupted by user steering: %w", err)
		case errors.Is(cause, errSteerForced):
			// The cut belongs in the transcript, not only in the tool result the
			// model reads: a person who interjected has to see that it worked.
			if env.SteerForced != nil {
				env.SteerForced()
			}
			err = fmt.Errorf("forced steering: 插话已等待 %s 未被采纳，本调用被强制打断（limits.steerForceAfter）—— 它已经做完的部分留在会话里，不要因为这次打断就原样重试，先回答插话: %w", force, err)
		case errors.Is(cause, errUserKilled):
			err = fmt.Errorf("ended by user: the session pressed this call's stop button, so %s did not finish and its effects are whatever it got done before stopping — do not retry it unless the user asks: %w", t.Name(), err)
		}
	}
	return res, err
}

// errAbandoned is the cause a call carries when the engine stopped waiting on
// it: its own ceiling (or the turn) closed and Execute still had not returned,
// which only happens for a tool that does not read its context. Distinct from
// errUserKilled — nobody pressed this call's button — and distinct from a plain
// timeout, because the call did not report its own end: its result is unknown.
var errAbandoned = errors.New("abandoned after its ceiling")

// abandonGrace is how long the engine waits past a call's own ceiling for a tool
// that watched its context to hand back what it has, before it stops waiting
// entirely. It has to clear the longest sane post-cancel drain (the shell's
// orphan-pipe grace is 2s) so a well-behaved tool is never mistaken for a deaf
// one; a tool that ignores cancellation simply pays it once and then the turn
// moves on instead of hanging the whole session on it.
const abandonGrace = 3 * time.Second

// awaitTool runs one call with the abandon guard the deadline alone cannot give.
// runTool's ceiling is a deadline on the context, not a killer (see its comment):
// for a tool that stops when its context stops that is enough, but a tool that
// ignores cancellation (a wedged MCP server, a codemode sandbox inside a stuck
// syscall, a browser whose process will not die) would otherwise keep Execute
// blocked forever — and with it the wave's g.Wait, the turn's run goroutine, and
// the status the page is showing. So the call runs in its own goroutine and this
// function stops *waiting* on it once its clock is spent, rather than waiting for
// it to stop *running*. The goroutine is left to finish on its own (its result
// lands in a buffered channel nobody reads); the turn is not its hostage.
func (e *Engine) awaitTool(ctx context.Context, cancel context.CancelCauseFunc, t tool.Tool, env *tool.Env, in json.RawMessage) (tool.Result, error) {
	type callResult struct {
		res tool.Result
		err error
	}
	done := make(chan callResult, 1)
	go func() {
		res, err := e.runTool(ctx, t, env, in)
		done <- callResult{res, err}
	}()

	// The clock the call was handed: its per-tool ceiling for a timed tool, or
	// whatever is left of the turn for an untimed one (a subagent, a question).
	// The engine only stops waiting abandonGrace *past* that clock, so a tool
	// that is merely finishing its drain keeps its own honest timeout message.
	var deadline time.Duration
	armed, ownCeiling := false, false
	if max := e.cfg.Limits.ToolTimeout; max > 0 && !tool.IsUntimed(t) {
		deadline, armed, ownCeiling = max, true, true
	} else if dl, ok := ctx.Deadline(); ok {
		deadline, armed = time.Until(dl), true
	}
	var over <-chan time.Time
	if armed {
		timer := time.NewTimer(deadline + abandonGrace)
		defer timer.Stop()
		over = timer.C
	}
	abandoned := func() (tool.Result, error) {
		cancel(errAbandoned)
		return tool.Result{}, fmt.Errorf("%s stopped responding: it did not return within %s of its ceiling and does not watch its context, so this call was abandoned and its outcome is unknown — the process it started may still be running; do not retry it blindly: %w", t.Name(), deadline+abandonGrace, errAbandoned)
	}
	withinGrace := func() (tool.Result, error, bool) {
		select {
		case r := <-done:
			return r.res, r.err, true
		case <-time.After(abandonGrace):
			return tool.Result{}, nil, false
		}
	}

	select {
	case r := <-done:
		return r.res, r.err
	case <-ctx.Done():
		// The turn ended, a steer arrived, or the call's own ceiling closed:
		// cancel already told the call to stop. Give it a moment to return, then
		// stop waiting on it too — the same guard as the ceiling, and the same
		// guard the stop button needs, not only the timeout path.
		if res, err, ok := withinGrace(); ok {
			return res, err
		}
		// Its own ceiling closed with the tool still silent: report the abandonment
		// rather than a bare "context deadline exceeded", which reads like a bug.
		if ownCeiling && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return abandoned()
		}
		return tool.Result{}, ctx.Err()
	case <-over:
		// Its own ceiling closed, plus a grace period, and Execute is still not
		// back: it does not read its context. Stop waiting; the deadline the
		// context already carries told it to stop, and if it ever does return it
		// writes into a buffer nobody reads.
		return abandoned()
	}
}

// runTool applies the per-call ceiling this configuration asks for. It is a deadline on
// the context, not a killer: a tool that stops when its context stops is the one this
// protects, and a tool that ignores cancellation would have run past the turn timeout
// as well. The distinction matters because inventing a return value for an abandoned
// call is how a turn ends up believing a command it never saw finish had succeeded.
func (e *Engine) runTool(ctx context.Context, t tool.Tool, env *tool.Env, in json.RawMessage) (tool.Result, error) {
	max := e.cfg.Limits.ToolTimeout
	if max <= 0 || tool.IsUntimed(t) {
		return t.Execute(ctx, env, in)
	}
	dctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	res, err := t.Execute(dctx, env, in)
	if err != nil && ctx.Err() == nil && errors.Is(dctx.Err(), context.DeadlineExceeded) {
		// A tool that already named its own deadline (and any cap it clamped to)
		// keeps its explanation: replacing it with the generic ceiling text would
		// hide the one number the model needs to choose differently next time.
		if strings.Contains(err.Error(), "timed out") {
			return res, err
		}
		return res, fmt.Errorf("%s timed out after %s; raise limits.toolTimeout, run it with the shell in the background, or narrow the call",
			t.Name(), max)
	}
	return res, err
}
