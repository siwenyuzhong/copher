// Package agent implements the streaming turn loop, context assembly,
// compaction and tool orchestration.
package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"sync"
	"time"

	"copher/internal/attach"
	"copher/internal/blob"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/hooks"
	"copher/internal/id"
	"copher/internal/lsp"
	"copher/internal/memory"
	"copher/internal/metrics"
	"copher/internal/provider"
	"copher/internal/redact"
	"copher/internal/sandbox"
	"copher/internal/shell"
	"copher/internal/skills"
	"copher/internal/tool"
	"copher/internal/undo"
)

// deliverTool is what a steered turn keeps: the tools that turn the information
// already in the context into an artifact. Everything that goes and gets more —
// search, fetch, read, run — is what the turn was stuck on.
var deliverTool = map[string]bool{
	"write":      true,
	"edit":       true,
	"multi_edit": true,
	"patch":      true,
	"todo":       true,
	"question":   true,
}

// conclusionTool is the one read-like capability a forced conclusion keeps. A
// turn told to stop searching still has to reconcile its own task list before
// answering; without todo the model can only claim it closed the steps.
var conclusionTool = map[string]bool{
	"todo": true,
}

// Engine is the default core.Runner, core.Compactor and core.Titler.
type Engine struct {
	cfg       *config.Config
	providers *provider.Registry
	tools     *tool.Registry
	skills    *skills.Catalog
	lsp       *lsp.Manager
	undo      *undo.Journal
	hooks     *hooks.Runner
	blob      *blob.Store
	// snapshots holds the copies taken of what a remote write was about to change. It is
	// a separate store from blob because blob is pruned on a retention schedule and a
	// snapshot is the only way back to a server's previous state.
	snapshots *blob.Store
	tasks     tool.TaskStore
	jobs      tool.JobStore
	memory    tool.MemoryStore
	workflows tool.WorkflowStore
	// mask rewrites credential-shaped text in every tool result. nil when the
	// configuration turns masking off.
	mask      *redact.Masker
	shells    *shell.Sessions
	terminals *shell.Terminals
	// kills tracks the cancel cause of every call running right now, keyed by
	// session and callID, so the interface can end one call without ending the
	// turn.
	kills toolKills
	// backgrounds holds the detached commands a turn starts and walks away from.
	backgrounds *shell.Backgrounds
	// subagents holds the background children a turn starts, so their results can
	// be waited for and read rather than only arriving as a notice.
	subagents *tool.SubagentRuns
	// mcp is the MCP resource surface injected at startup. nil means no MCP
	// servers are configured, and the MCP tools report that.
	mcp tool.MCPResources
	// sandbox is the container manager model-written commands are run in. nil, or
	// disabled, leaves every command on the host exactly as it always was.
	sandbox *sandbox.Manager
	// met counts turns, tool calls and token spend. It is nil-tolerant by design:
	// a test engine or an embedding that never serves /metrics still runs turns.
	met *metrics.Metrics
	log *slog.Logger
	// skillLoads records which skills each session's turn loaded (via the skill
	// tool or an @id mention), so the turn's ending can be attributed back to
	// them: a failed turn marks what it loaded harmful, a clean turn lets the
	// same marks heal. This is the RSI outcome signal retro reads; it is
	// telemetry, so best-effort everywhere — nil map just means nothing recorded.
	skillLoadsMu sync.Mutex
	skillLoads   map[string][]string

	spawn    func(ctx context.Context, parent core.Session, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error)
	spawnAll func(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) ([]core.SpawnOutcome, error)
	// noticeSink files a finished background skill's result where the desktop can
	// pop it as a notice. nil leaves only the in-transcript notice, which is what
	// a test engine or an embedding without ambient state wants.
	noticeSink func(title, input, result string, failed bool)
	// backgroundDone receives a detached task's final state. The session layer
	// wires it so a conversation that went quiet beside a running build gets the
	// follow-up turn that reads the output and reports the result.
	backgroundDone func(sessionID string, info shell.BackgroundInfo)
}

// New constructs an engine.
func New(cfg *config.Config, reg *provider.Registry, tools *tool.Registry, sk *skills.Catalog, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.Default()
	}
	mask, invalid := redactor(cfg)
	for _, raw := range invalid {
		log.Warn("redact pattern does not compile, so it masks nothing", "pattern", raw)
	}
	return &Engine{cfg: cfg, providers: reg, tools: tools, skills: sk, log: log, mask: mask, subagents: tool.NewSubagentRuns()}
}

// SetSpawner wires subagent creation, and SetFanOut the parallel variant. Either
// may be nil, in which case the corresponding tool reports that subagents are not
// configured instead of failing inside the child.
func (e *Engine) SetSpawner(fn func(ctx context.Context, parent core.Session, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error)) {
	if fn == nil {
		e.spawn = nil
		return
	}
	// One seam for SubagentStart/Stop covers every caller (tool, workflow step,
	// review line, background skill) without touching each site. The hook may see
	// the child's name and prompt, but cannot refuse a spawn after the fact.
	e.spawn = func(ctx context.Context, parent core.Session, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		e.subagentHook(ctx, parent, hooks.SubagentStart, agent, prompt)
		res, err := fn(ctx, parent, agent, prompt, opts)
		e.subagentHook(ctx, parent, hooks.SubagentStop, agent, errText(err))
		return res, err
	}
}

func (e *Engine) SetFanOut(fn func(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) ([]core.SpawnOutcome, error)) {
	if fn == nil {
		e.spawnAll = nil
		return
	}
	e.spawnAll = func(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) ([]core.SpawnOutcome, error) {
		for _, t := range tasks {
			e.subagentHook(ctx, parent, hooks.SubagentStart, t.Agent, t.Prompt)
		}
		out, err := fn(ctx, parent, tasks, opts, limit)
		for _, t := range tasks {
			e.subagentHook(ctx, parent, hooks.SubagentStop, t.Agent, errText(err))
		}
		return out, err
	}
}

// subagentHook fires a subagent lifecycle hook. Hooks here are notifications: a
// verdict cannot cancel a child that is already running, so only errors are logged.
func (e *Engine) subagentHook(ctx context.Context, parent core.Session, event, agent, detail string) {
	if e.hooks == nil || !e.hooks.Enabled() {
		return
	}
	_ = e.hooks.Run(ctx, event, hooks.Payload{
		SessionID: parent.ID, Workdir: parent.Location, Tool: agent,
		Input: detail, Output: detail,
	})
}

// SetNoticeSink wires where a background skill's finished result is filed for
// the desktop notice popup. nil keeps the result in the transcript only.
func (e *Engine) SetNoticeSink(fn func(title, input, result string, failed bool)) {
	e.noticeSink = fn
}

// SetBackgroundDone wires what happens when a detached command or background
// wait ends. nil keeps the transcript notice and the task list as the only
// traces, which is what an embedding without a session queue wants.
func (e *Engine) SetBackgroundDone(fn func(sessionID string, info shell.BackgroundInfo)) {
	e.backgroundDone = fn
}

// SetLSP wires language-server formatting and diagnostics.
func (e *Engine) SetLSP(m *lsp.Manager) { e.lsp = m }

// SetUndo wires the file journal that backs /undo and /redo.
func (e *Engine) SetUndo(j *undo.Journal) { e.undo = j }

// SetHooks wires the user-configured lifecycle hooks.
func (e *Engine) SetHooks(r *hooks.Runner) { e.hooks = r }

// SetBlob wires the store that keeps the full bytes of truncated tool output.
func (e *Engine) SetBlob(s *blob.Store) { e.blob = s }

// SetSnapshots wires the store that holds a remote write's copy of what it changed.
// Without it a remote write still runs, and its trail row says there was nowhere to
// put the copy rather than pretending one exists.
func (e *Engine) SetSnapshots(s *blob.Store) { e.snapshots = s }

// SetTasks wires the todo list store behind the todo tool.
func (e *Engine) SetTasks(t tool.TaskStore) { e.tasks = t }

// SetJobs wires the schedule behind the job tool, so a recurring ask in a
// conversation becomes a job the scheduler actually fires.
func (e *Engine) SetJobs(j tool.JobStore) { e.jobs = j }

// SetMemory wires the durable notes that outlive a session: the memory tool writes
// them, and systemPrompt reads the budgeted block from the same store.
func (e *Engine) SetMemory(m tool.MemoryStore) { e.memory = m }

// SetMCP wires the MCP resource surface behind the list_mcp_resources and
// read_mcp_resource tools. nil means the tools report that no MCP servers are
// connected.
func (e *Engine) SetMCP(m tool.MCPResources) { e.mcp = m }

// SetWorkflows wires the recipe store behind the workflow tool.
func (e *Engine) SetWorkflows(w tool.WorkflowStore) { e.workflows = w }

// SetShells wires the command shells that stay alive between tool calls.
func (e *Engine) SetShells(s *shell.Sessions) { e.shells = s }

// SetTerminals wires the pseudo-terminals that stay alive between tool calls.
func (e *Engine) SetTerminals(t *shell.Terminals) { e.terminals = t }

// SetBackgrounds wires the registry of detached commands, which is what lets a
// background command be read back and stopped instead of being a pid in a line of
// text.
func (e *Engine) SetBackgrounds(b *shell.Backgrounds) { e.backgrounds = b }

// BackgroundTasks returns the detached commands and waits owned by one session.
func (e *Engine) BackgroundTasks(scope string) []shell.BackgroundInfo {
	if e.backgrounds == nil {
		return nil
	}
	return e.backgrounds.Infos(scope)
}

// SetMetrics wires the counters behind /metrics.
func (e *Engine) SetMetrics(m *metrics.Metrics) { e.met = m }

// SetSandbox wires the container manager that model-written commands are run in.
func (e *Engine) SetSandbox(m *sandbox.Manager) { e.sandbox = m }

// truncateLabel condenses the prompt into the text shown when a group is reverted.
func truncateLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// Providers exposes the model registry for the HTTP layer.
func (e *Engine) Providers() *provider.Registry { return e.providers }

// Tools exposes the tool registry.
func (e *Engine) Tools() *tool.Registry { return e.tools }

// Skills exposes the skill catalog.
func (e *Engine) Skills() *skills.Catalog { return e.skills }

// Run executes one user prompt to completion (possibly many model/tool steps).
func (e *Engine) Run(ctx context.Context, h core.Host, p core.Prompt) (err error) {
	started := time.Now()
	previewOpened := false
	meta := h.Meta()
	agentName := meta.Agent
	// One seam for the turn counter, because the loop below returns from a dozen
	// places and a metric that only counted the successful ones would report a
	// success rate nobody believes. The agent is re-read when a plan approval
	// retargets the session mid-turn, so the label is the one that finished.
	defer func() {
		e.met.Turn(agentName, time.Since(started), err)
		// RSI outcome attribution: the turn's ending is written back to the
		// skills it loaded (failed turn → harmful+1, clean turn → heal). The
		// list is drained here, so what the next turn loads starts fresh.
		e.attributeSkillOutcome(h.ID(), err == nil)
		// A turn is over (success, error, or cancellation). A preview browser is
		// kept open until the user clicks "验证完毕" (WaitPreview closes it), so
		// only close the browser here when this turn did not enter preview.
		if !previewOpened {
			tool.StopBrowserForSession(h.ID())
		}
		// Stop/StopFailure fire on every exit path. Both are notification hooks:
		// the turn is already finished, so a hook's verdict cannot change it.
		if e.hooks != nil && e.hooks.Enabled() {
			ev := hooks.Stop
			if err != nil {
				ev = hooks.StopFailure
			}
			_ = e.hooks.Run(context.Background(), ev, hooks.Payload{
				SessionID: h.ID(), Workdir: h.Workdir(), Error: errText(err),
			})
		}
	}()
	agentCfg, ok := e.cfg.Agent(agentName)
	if !ok {
		agentName = e.cfg.DefaultAgent
		agentCfg = e.cfg.Agents[agentName]
	}
	model := meta.Model
	if model == "" {
		model = agentCfg.Model
	}
	if model == "" {
		model = e.cfg.Model
	}

	promptText, attachments := e.promptAttachments(h, p)
	if strings.TrimSpace(promptText) == "" && len(attachments) == 0 {
		return errors.New("prompt is empty")
	}
	// A prompt that arrives while the last turn was still running is a steer
	// folded into that turn, not a new one; its own turn.started belongs to the
	// same promptID and would otherwise double-count the same repetition cuts.
	if p.ID != "" && p.ID == lastTurnPromptID(h) {
		return nil
	}
	// A steer can switch the UI language mid-turn. It carries no separate event,
	// so record the choice on the actor for this turn's system prompt.
	if lang := normalizeUILang(p.Lang); lang != "" && p.Delivery == "steer" {
		if setter, ok := h.(core.LangSetter); ok {
			setter.SetUILanguage(lang)
		}
	}
	// A UserPromptSubmit hook can refuse the turn or add context to it. It runs
	// before anything is persisted, so a blocked prompt leaves no trace.
	if v := e.hooks.Run(ctx, hooks.UserPromptSubmit, hooks.Payload{
		SessionID: h.ID(), Workdir: h.Workdir(), Prompt: promptText,
	}); v.Block {
		return errors.New("prompt blocked by hook: " + v.Reason)
	} else if len(v.Notes) > 0 {
		promptText += "\n\n" + strings.Join(v.Notes, "\n")
	}

	// Compact before appending the new user message so the summary never hides
	// the prompt that triggered the turn. compactedAt keeps one turn from
	// summarizing again on every step.
	compactedAt := -1
	if len(h.Messages()) > 0 {
		e.compactNow(ctx, h, model, e.systemPrompt(h, agentCfg, ""), promptText, 4096, &compactedAt)
	}

	summary := latestSummary(h.Messages())

	user := &core.Message{
		ID:        id.New("msg"),
		SessionID: h.ID(),
		Role:      core.RoleUser,
		Parts:     append([]*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: promptText, State: core.StateDone}}, attachments...),
		CreatedAt: time.Now().UTC(),
	}
	h.AppendMessage(user)
	// Context the client attached to this prompt is filed as a synthetic message,
	// right after the person's own: the model has to read the workdir and the role
	// table, but the bubble in the transcript is what *they* said. Prepended to
	// Text, a "查看天气" would show up carrying a wall of system instructions.
	if notes := strings.TrimSpace(p.Context); notes != "" {
		h.AppendMessage(&core.Message{
			ID:        id.New("msg"),
			SessionID: h.ID(),
			Role:      core.RoleSynthetic,
			Parts:     []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: notes, State: core.StateDone}},
			CreatedAt: time.Now().UTC(),
		})
	}
	// Pictures the session's model cannot see are read by one that can, before the
	// first request goes out with them stripped.
	e.describeAttachedImages(ctx, h, model, attachments)
	// An @id the person typed is a decision, not a hint: the body is loaded here
	// rather than left for the model to notice. The synthetic message keeps the
	// procedure out of the user's own text while still putting it in front of the
	// model in this turn.
	e.appendSkillMentions(ctx, h, promptText)

	// The system prompt is built after the prompt is filed: the durable anchor
	// decides what to carry by what is still verbatim, and the message that just
	// arrived is part of that answer. Built before it, a session that moved on to
	// a new task would anchor the previous, already folded one.
	system := e.systemPrompt(h, agentCfg, summary)
	// The UI language is an explicit choice: a Chinese question typed under an
	// English interface (or the reverse) must still produce reasoning and an
	// answer in the language the person is looking at, so it overrides the
	// persona's "language of the request" guess for this turn.
	if lang := normalizeUILang(p.Lang); lang != "" {
		system = withUILangDirective(system, lang)
	}
	// A fold can land mid-turn: an oversized request earns one (recoverStream),
	// and the per-step check folds when tool results fill the window. The rolling
	// summary and the durable task anchor exist only in the system prompt — the
	// raw messages on either side of the compaction marker never carry them. A
	// system prompt built before the fold would therefore leave the next request
	// with neither, and the turn wakes up with no task at all. The verbatim
	// start is the only thing a fold moves, so it is what refreshSystem watches.
	anchorAt := verbatimStart(h.Messages())
	refreshSystem := func() {
		if start := verbatimStart(h.Messages()); start != anchorAt {
			anchorAt = start
			summary = latestSummary(h.Messages())
			system = e.systemPrompt(h, agentCfg, summary)
			if lang := normalizeUILang(p.Lang); lang != "" {
				system = withUILangDirective(system, lang)
			}
		}
	}
	prevBreaks, prevCuts, prevExhausted := repetitionTurnState(h, p.ID)
	h.Save(core.EvTurnStarted, map[string]any{
		"sessionID": h.ID(), "agent": agentName, "model": model, "promptID": p.ID,
		"loopBreaks": prevBreaks, "loopCuts": prevCuts, "loopExhausted": prevExhausted,
	})

	allowed := e.toolsFor(agentCfg, h)
	toolMap := make(map[string]tool.Tool, len(allowed))
	for _, t := range allowed {
		toolMap[t.Name()] = t
	}
	specs := toolSpecs(allowed)

	maxSteps := e.stepLimit(agentCfg)
	limit := e.contextLimit(model)

	// rebind points the turn at whatever the session says now. An approved plan
	// switches agent and mode mid-turn, and the tools, system prompt and step
	// budget all have to follow the new persona or the model would keep being
	// offered the read-only set.
	rebind := func() {
		agentName = h.Meta().Agent
		if agentName == "" {
			agentName = e.cfg.DefaultAgent
		}
		agentCfg, _ = e.cfg.Agent(agentName)
		model = h.Meta().Model
		if model == "" {
			model = agentCfg.Model
		}
		if model == "" {
			model = e.cfg.Model
		}
		summary = latestSummary(h.Messages())
		system = e.systemPrompt(h, agentCfg, summary)
		if lang := normalizeUILang(p.Lang); lang != "" {
			system = withUILangDirective(system, lang)
		} else if getter, ok := h.(core.LangReader); ok {
			system = withUILangDirective(system, getter.UILanguage())
		}
		allowed = e.toolsFor(agentCfg, h)
		toolMap = make(map[string]tool.Tool, len(allowed))
		for _, t := range allowed {
			toolMap[t.Name()] = t
		}
		specs = toolSpecs(allowed)
		maxSteps = e.stepLimit(agentCfg)
	}

	steps := 0
	// A refused request earns two separate remedies: size gets a compaction, rate
	// limiting gets several escalating waits, because a per-minute window simply
	// needs minutes. Both budgets are measured in the run of requests they are
	// asked about, not in the turn: an accepted request means the window opened,
	// so a refusal later in the same turn is a new wall and starts a fresh budget
	// (see the reset where the stream is accepted). Past either budget the failure
	// is a provider problem and the turn says so instead of dying silently.
	sizeFolds := 0
	rateWaits := 0
	transientWaits := 0
	// A reply cut off by the output cap is not an answer: the turn resumes it
	// instead of ending. The budget resets on every executed tool, so one long
	// answer can carry on several times, but a model that only truncates on
	// repeat stops burning steps.
	truncs := 0
	const maxTruncResume = 4
	// outCap widens this turn's output window after a truncation: the gateway
	// proved it accepts the configured cap and the model proved it had more to
	// say, so the remedy the error used to ask the person to configure by hand
	// happens here instead. Zero means the model's configured cap stands; a
	// gateway that refuses the wider cap sets outCapRefused so the turn stops
	// knocking on the same door.
	outCap := 0
	outCapRefused := false
	// A reply that carries nothing at all — no text, no thinking, no tool call — is
	// what these small models do on the step after a tool that failed them. The
	// answer is nearly always one more request away, so the turn asks again instead
	// of ending on an error the person has to retry by hand.
	empties := 0
	const maxEmptyRetry = 2
	// reasoningOnlyRetry tells the next request to turn thinking off for one step.
	// A model that spent its whole output budget on the thinking channel and then
	// stopped without answering will keep doing it on a plain re-ask: the nudge
	// itself is processed as more thinking. Clearing Effort for the re-ask moves
	// the model into its answer channel, and is cleared once the step acts or
	// answers so the next step keeps its configured thinking settings.
	reasoningOnlyRetry := false
	// A stream that degenerates into repeating one sentence is cut mid-flight by
	// consume (see loopwatch.go). The correction gets a small budget, then the
	// turn is withdrawn to its deliverables instead of burning the whole output
	// cap on the same loop again. The budget is the turn's, not the step's: an
	// executed tool does not refill it, or a model that alternates one tool call
	// with one degenerate stream pays the ceiling out a step at a time and loops
	// until the step limit. It is also carried across turns: "继续" starts a new
	// Run, and resetting these counters there turned the continuation into an
	// endless chain of fresh two-shot budgets on the same stuck task.
	loopBreakLimit := e.cfg.Limits.LoopBreaks
	if loopBreakLimit <= 0 {
		loopBreakLimit = 2
	}
	loopBreaks := prevBreaks
	// A continuation of a task that already exhausted its correction budget gets
	// one direct delivery step with the search/read tools removed, instead of
	// replaying the long exploration that got the previous turn stuck.
	loopDelivery := prevExhausted && promptIsContinuation(promptText)
	// A repetition cut leaves a trace in the request that follows it: the
	// fragment the model was repeating, held by the watch that found it. A model
	// that loops once is not a model that loops forever, and the next re-ask has
	// to see the fragment named instead of reading a warning about "repetition"
	// and guessing what it means. The pin is what makes the re-ask force a tool
	// call rather than another essay: the model that talks in circles is not
	// going to break the circle by being asked politely. Both reset when the
	// model answers with a tool call — the pin only ever rides one re-ask.
	loopPin := ""
	// A tool call that fails is information; the same call failing the same way
	// again is a habit. Failures are counted by signature — the tool plus its
	// first error line — and the two thresholds below say what a habit costs:
	// three identical failures earn a correction written into the transcript,
	// six mean the correction was not read and the turn is withdrawn to its
	// deliverables exactly like a turn that searches forever.
	failCounts := map[string]int{}
	// Progress guard: weak models search and reason forever without ever moving
	// the task forward. nil when limits.progressGuard says off for this agent —
	// the agent's own switch first, the global one otherwise — see
	// progress_guard.go for the four bounded checks.
	var pg *progressGuard
	if agentCfg.ProgressGuardWanted(e.cfg.Limits.ProgressGuardWanted()) {
		pg = &progressGuard{todoState: todoSnapshot(ctx, e.tasks, h)}
	}
	// A retrieval agent can fire many tool calls inside one step, so the step
	// ceiling alone lets a stuck turn search a hundred times and still never
	// answer: the news collection that ran 75 web calls made 60 searches and 15
	// fetches, every one of them a different query, and wrote nothing. callsRun
	// counts the calls this turn has actually made.
	//
	// Both ceilings are optional now: zero means that axis is not counted, because a
	// turn that is merely long is not a turn that is wrong, and "独立做完整个项目" is
	// past any number worth picking here. A long turn gets a question instead — see
	// the check-in below — and a genuinely stuck one still gets the
	// repeated-failure guard above.
	//
	// Withdrawing *every* tool would be the wrong force: told "write the file
	// now" with no write tool, the turn ends in prose and the artifact is still
	// missing. So the first stage takes away search and reading and keeps the
	// tools that produce a deliverable; only the last step of a turn goes
	// tool-free, where an answer is the sole way out.
	callLimit := e.cfg.Limits.MaxToolCalls
	if agentCfg.MaxToolCalls > 0 {
		callLimit = agentCfg.MaxToolCalls // per-agent limit wins over the global one
	}
	callsRun := 0
	// callsAsked counts from the last "keep going" rather than from the start of the
	// turn: an answer has to buy something, and a stretch can never outrun an
	// explicit callLimit, which stays monotonic above.
	callsAsked := 0
	// askCalls and askAfter are the two thresholds a person can answer; the check-in
	// is off when both are zero or the configuration says so. turnGate is nil for a
	// host with nobody standing behind it — a subagent, a headless one-shot — and
	// then there is no question to put, so the turn keeps only its ceilings.
	askCalls, askAfter := e.cfg.Limits.TurnAskCalls, e.cfg.Limits.TurnAskAfter
	turnGate, _ := h.(core.TurnGate)
	askOn := e.cfg.Limits.TurnAskWanted() && turnGate != nil && (askCalls > 0 || askAfter > 0)
	askedSince := started
	wrap := 0
	// turnReason is how this turn ended, as opposed to whether it ended. A caller that
	// drives turns from outside — a quest — cannot tell "the model finished" from "the
	// model was forced to finish" out of a transcript, and the difference is what the
	// next round is decided on: a forced ending means the turn ran out of room, so the
	// ask has to come back smaller.
	turnReason := core.TurnReasonClean
	// The acceptance gate tracks what this turn has proven, not what it has said.
	// Both flags are read from the executed calls, so the model cannot satisfy the
	// gate by describing a test it never ran.
	var sawMutation, acceptanceRan bool
	verifyRounds := 0
	verifyLimit := e.cfg.Verification.MaxRounds
	if verifyLimit <= 0 {
		verifyLimit = 2
	}
	acceptance := acceptanceRegex(e.cfg.Verification.Commands)
	// touched is what the reviewer is pointed at, and the test for whether there is
	// anything to review at all: a turn that only read the repository has no work
	// for a second model to judge.
	var touched []string
	reviewRounds := 0
	reviewLimit := e.cfg.Review.MaxRounds
	if reviewLimit <= 0 {
		reviewLimit = 1
	}
	conclude := func(reason string) {
		if wrap > 0 {
			return
		}
		wrap = 1
		// The first reason is the one: a turn forced into its ending by the call ceiling
		// and then also by the step ceiling ran out of room once.
		turnReason = core.TurnReasonConcluded + ": " + reason
		// The next request advertises only the tools in deliverTool/conclusionTool
		// (plus todo when enabled). Telling the model to run a command, read the
		// task list, or fetch anything it cannot call here turns a forced ending
		// into another round of thinking about unavailable tools — the exact loop
		// this conclusion is supposed to break.
		strategy := "[系统] " + reason + "从现在起不再提供检索与读取类工具，只保留写入类工具。"
		if prevExhausted {
			// A bare "继续" after a loop-exhausted turn must not replay the same long
			// exploration: state the narrower delivery rule once, here, for whichever
			// path concludes this turn.
			strategy = "[系统] 本任务上一回合已反复陷入重复循环并用完纠偏次数，这一轮不再重做检索、阅读或长篇思考，" +
				"也不要复述上一条的复读内容。" + strategy
		}
		strategy += "请立即用已经获得的信息完成任务：需要文件就现在写出，能直接回答的问题就给出最终答复，" +
			"信息不足也要先交付当前最完整的成果并简短说明缺口，不要再试图获取新信息，也不要只做检索和读取。"
		h.AppendMessage(&core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
			Agent: agentName, Model: model,
			Parts:     []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: strategy}},
			CreatedAt: time.Now().UTC(),
		})
		h.Emit(core.EvNotice, map[string]any{"level": "warn", "message": reason + "已进入收尾：撤掉检索类工具，直接产出结果"})
	}
	// moderate ends a turn the provider's content filter cut short.
	moderate := func(asst *core.Message, calls []*core.Part, reason string) {
		turnReason = e.moderateOutput(h, asst, calls, agentName, model, reason)
	}
	// sendTools is the tool set the next request advertises at a given stage.
	sendTools := func() []provider.ToolSpec {
		switch wrap {
		case 0:
			return specs
		case 1:
			keep := make([]provider.ToolSpec, 0, len(specs)+1)
			for _, s := range specs {
				if deliverTool[s.Name] || conclusionTool[s.Name] {
					keep = append(keep, s)
				}
			}
			return keep
		default:
			return nil
		}
	}
	// One turn is one undo group, however many steps it takes: the journal keeps the
	// first reading of each file and the last, so /undo reverts the whole answer.
	ub := e.undo.Begin(h.ID(), h.Workdir(), truncateLabel(promptText))
	defer func() {
		// Cancellation must not lose the record of what was already written.
		if err := ub.Commit(context.WithoutCancel(ctx)); err != nil {
			e.log.Warn("undo journal", "session", h.ID(), "err", err)
		}
	}()
	// room is whether the turn still has steps it can spend on itself. Every gate
	// that would add another round — a truncation resume, a steer, a plan approval, a
	// verification demand, a review bounce — asks it first, because a turn that cannot
	// afford the round must not be told to go run a check it has no step left to run.
	// An uncounted turn always has room, which is the whole point of the default.
	room := func(n int) bool { return maxSteps <= 0 || steps < maxSteps-n }
	// turnBudget is the wall clock this turn was handed, read off the context at
	// the moment the loop starts. It exists so a turn stopped by that clock says
	// so: "context deadline exceeded" names neither the limit nor the field to
	// change, and it looks exactly like a turn that died because the window
	// filled — which is the other thing the person would have to go find out.
	turnBudget := time.Duration(0)
	if dl, ok := ctx.Deadline(); ok {
		turnBudget = time.Until(dl).Round(time.Second)
	}
	// stoppedByTheClock relabels a failure that arrived while the turn's own
	// deadline had already passed. The provider and the tools each report the
	// cancellation in their own words — "context deadline exceeded", an aborted
	// stream — and none of them can say which limit it was, so the turn says it
	// once, for every path that hands the failure back. A turn cancelled because
	// the session pressed stop keeps the plain context.Canceled: that one was
	// asked for, and dressing it up as a timeout would be a lie about a choice.
	stoppedByTheClock := func(err error) error {
		if err == nil || turnBudget <= 0 || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("turn stopped after its %s limit (limits.turnTimeout) — the work was cut short, not out of context; raise limits.turnTimeout, narrow the ask, or let a long command run in the background: %w",
			turnBudget, err)
	}
	// stoppedByTheUser is the other door out: the session pressed stop. What lands
	// in the transcript then must not be Go's "context canceled" — that line is
	// library machinery talking to a person who asked for the stop and is owed the
	// confirmation, not the cause chain. The wrapper keeps context.Canceled in the
	// chain, so every errors.Is check downstream still reads this as a cancellation.
	stoppedByTheUser := func(err error) error {
		if err == nil || !errors.Is(err, context.Canceled) {
			return err
		}
		return fmt.Errorf("%w: %w", errUserStopped, err)
	}
	// turn 是这一回合的步循环。名字避开 steps 那个计数器：标签和变量重名读起来会绕。
	// 两处被内容审核拦下的收尾都从这里 break 出去，好让 EvTurnFinished 照常发。
turn:
	for ; maxSteps <= 0 || steps < maxSteps; steps++ {
		if err := ctx.Err(); err != nil {
			return stoppedByTheUser(stoppedByTheClock(err))
		}
		// A configured step ceiling is a promise the runtime keeps: on the
		// second-to-last step it concludes whether or not the turn looked stuck, the
		// alternative being tools run one more time and then an error with no answer
		// at all. The last step keeps nothing, so the turn cannot spend it searching.
		// An unbounded turn has no second-to-last step to warn about.
		if maxSteps > 0 {
			if steps >= maxSteps-2 {
				conclude(fmt.Sprintf("已达本回合最大步数（%d 步）。", maxSteps))
			}
			if steps == maxSteps-1 {
				wrap = 2
			}
		}
		// Tool results land between steps, so the window can fill up mid-turn.
		e.compactNow(ctx, h, model, system, "", 0, &compactedAt)
		refreshSystem()
		// A steer that arrived during the previous step — while its tools ran, or
		// while the reviewer was sent back through the work — belongs to this turn,
		// and this is the last moment the request can still hear it. Without the
		// read here, the model would be asked again in ignorance of what the person
		// just said, one full step before the next boundary takes the steer in.
		e.injectSteers(ctx, h, agentName, model)
		// This step's request runs under a context a person can still reach. The
		// tools below keep the turn's own context, so a forced adoption stops the
		// answer nobody wants without cancelling calls that are busy doing the
		// work the last answer asked for.
		askCtx, stopForce := e.steerForceWatch(ctx, h)
		defer stopForce()
		msgs := h.Messages()
		// pin is this step's tool_choice: it rides the request built here and every
		// retry of the same request below, then is cleared so a later step is not
		// pinned. loopPin itself is consumed on entry.
		pin := loopPin
		loopPin = ""
		tools := sendTools()
		// One narrow re-ask on a continuation whose previous turn died in a loop:
		// strip search/read tools so the model can only deliver on confirmed facts
		// instead of walking back into the same exploration that looped.
		if loopDelivery && wrap == 0 {
			loopDelivery = false
			tools = deliveryTools(tools)
			conclude("输出反复陷入重复循环，已改为只做收尾交付。")
		}
		req := e.buildRequest(agentCfg, system, model, msgs, tools, limit, outCap, pin)
		if reasoningOnlyRetry {
			// The previous step produced only reasoning and stopped: keep its
			// budget for the visible answer this time. Always-thinking gateways
			// that refuse the off switch still get the retry through
			// recoverStream / the pinned tool choice below.
			req.Reasoning = false
			req.ReasoningEffort = "off"
		}
		// Re-assert the interface language at the request boundary: a long turn
		// sends many requests, and models that mix languages in their reasoning
		// drift back to English on later steps unless the choice stays last in
		// the system prompt every time (including retries and folds).
		if lang := normalizeUILang(p.Lang); lang != "" {
			req.System = withUILangDirective(req.System, lang)
		} else if getter, ok := h.(core.LangReader); ok {
			req.System = withUILangDirective(req.System, getter.UILanguage())
		}
		var st provider.Stream
		var err error
		for {
			st, err = e.providers.Stream(askCtx, model, req)
			if err == nil {
				// Models that write their thinking inline in the answer field —
				// markers, and sometimes the answer a second time after them —
				// are re-filed here into the channels the interface already
				// draws. See thinkstream.go.
				st = newThinkStream(st)
				// An accepted request means the window opened. A later refusal in
				// the same turn is a new one, not the wall this step just waited
				// for, so the escalating ladder starts over instead of running the
				// turn out of patience. The compaction budget restarts for the same
				// reason: a long turn fills the window again after the fold it just
				// paid for, and a turn that had spent its only fold would otherwise
				// die there — leaving the person to type another prompt, whose
				// pre-turn pass folds it, which is exactly the "it only compacts
				// when I ask again" behaviour.
				rateWaits = 0
				sizeFolds = 0
				break
			}
			// 网关在内容审核上直接拒绝了这个请求，一个字的正文都不会流出来。这不是这一
			// 回合的失败，重跑也只会再吃一次同样的沉默，所以把它交付成一句话。
			if steerWasForced(askCtx, ctx) {
				// The window ran out before the request even opened. Nothing was
				// filed, so there is no half answer to keep — only a message to
				// read, and a step to ask again with it in front.
				stopForce()
				e.adoptForcedSteer(ctx, h, nil, agentName, model)
				continue turn
			}
			if provider.ContentFiltered(err) {
				moderate(nil, nil, err.Error())
				break turn
			}
			// A gateway that will not take the widened output window says so in
			// the refusal. Drop the boost for the rest of the turn and re-ask at
			// the configured cap — folding the history (the oversized remedy)
			// would not buy a single extra output token.
			if outCap > 0 && refusedOutputCap(err) {
				outCap = 0
				outCapRefused = true
				req = e.buildRequest(agentCfg, system, model, msgs, sendTools(), limit, outCap, pin)
				continue
			}
			// An "always thinking" gateway refuses the off switch outright; drop
			// it for this retry so the nudge still reaches the model.
			if reasoningOnlyRetry && refusesThinkingOff(err) {
				_, req.Reasoning, req.ReasoningEffort = e.requestTuning(model)
				continue
			}
			remedied, advisory := e.recoverStream(ctx, h, model, err, &sizeFolds, &rateWaits, &transientWaits)
			if !remedied {
				if advisory != nil {
					return stoppedByTheUser(fmt.Errorf("model %s: %w", model, advisory))
				}
				// A provider that was still waiting for the first token when the
				// deadline passed reports the cancellation as its own failure, so this
				// is one of the paths the comment above means: relabel it, or the turn
				// ends with a vendor error that reads like an out-of-context problem.
				return stoppedByTheUser(stoppedByTheClock(fmt.Errorf("model %s: %w", model, err)))
			}
			// A summary replaced the prefix this request was built from, so the
			// retry has to assemble the prompt again — system prompt included, or
			// the fold's summary and task anchor would never reach this turn. A
			// rate-limit wait rebuilds the identical request, which is harmless and
			// keeps one code path.
			refreshSystem()
			msgs = h.Messages()
			req = e.buildRequest(agentCfg, system, model, msgs, sendTools(), limit, outCap, pin)
		}

		asst := &core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
			Agent: agentName, Model: model, CreatedAt: time.Now().UTC(),
			Parts: []*core.Part{},
		}
		h.AppendMessage(asst)

		calls, usage, outLen, truncated, cerr := e.consume(askCtx, h, asst, st)
		// The watchdog's job ended with the stream. Cancelling is a no-op if it
		// already fired, so the cause the tail below reads survives.
		stopForce()
		_ = st.Close()
		// 网关把"这段我不说"写在两处：一处是流里那句 provider error，一处是根本不报错、
		// 只把 finish 写成 content_filter 的戛然而止。两种都按同一件事收尾 —— 留着已经
		// 流出的部分，补一句人话，然后按答完处理，而不是抛一行厂商英文。
		finish := providerFinish(st)
		blocked := provider.ContentFiltered(cerr) || (cerr == nil && provider.FilteredFinish(finish))
		if blocked && ctx.Err() == nil {
			reason := "finish=" + finish
			if cerr != nil {
				reason = cerr.Error()
			}
			moderate(asst, calls, reason)
			break turn
		}
		// 思考或正文退化成同一句话的几十遍复读：流已被 consume 掐断，这里留着已经
		// 流出的部分，注入一句纠偏再问一次。不纠偏的话，这一回合会把输出上限烧完、
		// 续写、再复读，步数和续写预算全耗在原地。这一次纠偏同时把复读的那段话
		// 原样报给模型，并在请求上钉死"必须调用工具"——被礼貌地请求一次是问不
		// 动一个陷在循环里的模型的，要让它动起来只能给它一个动作。
		if errors.Is(cerr, &repetitionError{}) && ctx.Err() == nil {
			var rep *repetitionError
			_ = errors.As(cerr, &rep)
			if usage == nil {
				usage = &provider.Usage{Input: e.estimateRequest(system, req), Output: outLen/4 + 1}
			}
			used := e.account(h, model, usage, usage.Occupancy())
			asst.Usage = &used
			asst.CompletedAt = time.Now().UTC()
			// 被 consume 掐断的复读正文绝不能留在历史里：assistant 的 PartText 会被
			// 下一回合原样拼回请求（context.go:convertMessages），模型看到自己上一条
			// 把同一句话重复了几百遍，最容易做的就是再复读一遍——于是"继续"之后又
			// 纠偏、又收尾，任务永远推不动。这里把 churn 掉的文本换成一句简短说明，
			// 既省下 token，也掐断这个自我强化的循环。
			for _, p := range asst.Parts {
				if p == nil || p.Tool != nil {
					continue
				}
				if p.State == core.StateStreaming {
					p.State = core.StateDone
				}
				if p.Type == core.PartText || p.Type == core.PartReasoning {
					dropped := len([]rune(p.Text))
					p.Text = fmt.Sprintf("（%s，省略约 %d 字的复读。）", loopCutMarker, dropped)
				}
			}
			h.UpdateMessage(asst)
			if wrap == 0 && room(1) && loopBreaks < loopBreakLimit {
				loopBreaks++
				// 只有真的到了最后一次才说这是最后机会。原先第一、二次纠偏也写
				// "已达上限"，与 1/2、2/2 的提示自相矛盾，反而诱导模型放弃推进。
				// 这次纠偏同时把复读的那段话原样报给模型，并在请求上钉死"必须调
				// 用工具"——被礼貌地请求一次是问不动一个陷在循环里的模型的，要
				// 让它动起来只能给它一个动作。
				nudge := "[系统] 检测到上一条输出陷入重复循环（同一句话被反复输出），已中断生成。"
				if rep != nil && rep.unit != "" {
					nudge += "你反复输出的是「" + rep.unit + "」——请立刻停止输出这段话。"
				}
				if loopBreaks >= loopBreakLimit {
					nudge += "这是最后一次纠偏：请立刻调用工具推进任务，或直接给出基于已确认事实的结论，不要再复读，也不要只做检索和读取。"
				} else {
					nudge += "请换一种做法：不要再重复已经说过的计划或步骤，也不要为思考而思考——下一步该调用什么工具就立刻调用；但不要潦草处理，必要的读取、验证和交付步骤一个都不能省，结论必须建立在已确认的事实上。"
				}
				h.AppendMessage(&core.Message{
					ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
					Agent: agentName, Model: model,
					Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
						Text: nudge}},
					CreatedAt: time.Now().UTC(),
				})
				h.Emit(core.EvNotice, map[string]any{
					"level":   "warn",
					"message": fmt.Sprintf("输出陷入重复循环，已中断并纠偏 %d/%d", loopBreaks, loopBreakLimit),
				})
				prevCuts++
				h.Save(evLoopBreak, map[string]any{
					"sessionID": h.ID(), "promptID": p.ID,
					"breaks": loopBreaks, "cuts": prevCuts,
				})
				// The pin rides the re-ask only: it is a request-level instruction,
				// not a transcript one, so it never reaches a later step where the
				// model may legitimately answer in prose. The re-ask is the next
				// iteration of this loop, which reads loopPin when it builds req;
				// only advertise it when there is at least one tool to call, or a
				// provider rejects the request for pinning an empty catalog.
				if len(specs) > 0 {
					loopPin = "required"
				}
				continue
			}
			if wrap == 0 {
				conclude("输出反复陷入重复循环。")
				prevCuts++
				h.Save(evLoopExhausted, map[string]any{
					"sessionID": h.ID(), "promptID": p.ID,
					"cuts": prevCuts, "exhausted": true,
				})
				continue
			}
			asst.Parts = append(asst.Parts, &core.Part{ID: newPartID(), Type: core.PartText, State: core.StateDone,
				Text: "（输出陷入重复循环，已在此收尾。）"})
			h.UpdateMessage(asst)
			break turn
		}
		// Some gateways cut the stream inside a tool call's arguments and report it
		// as a provider error instead of an output-cap finish ("tool call stream
		// ended before </tool_call>"). What remains is the same artifact a length
		// cut leaves — a half-written invocation — so route it into the truncation
		// machinery below: drop the unfinished call, widen the window, resume with
		// a nudge. Killing the turn on the vendor string is what left the user with
		// a dead session and a file the half call never wrote.
		if cerr != nil && cutToolStream(cerr) && ctx.Err() == nil && !steerWasForced(askCtx, ctx) {
			h.Emit(core.EvNotice, map[string]any{
				"level":   "warn",
				"message": fmt.Sprintf("工具调用流被网关中断（%s），按输出截断丢弃未完成的调用并续写", cerr.Error()),
			})
			truncated = true
			cerr = nil
		}
		// A gateway can accept the request and then refuse inside the stream. When
		// nothing had streamed yet, the step is re-asked exactly as a refused
		// request is: the assistant message left behind carries no text and no
		// calls, so neither the model (convertMessages drops it) nor the client
		// ever sees a half answer.
		if cerr != nil && len(asst.Parts) == 0 && ctx.Err() == nil && !steerWasForced(askCtx, ctx) {
			remedied, advisory := e.recoverStream(ctx, h, model, cerr, &sizeFolds, &rateWaits, &transientWaits)
			switch {
			case remedied:
				continue
			case advisory != nil:
				asst.Error = advisory.Error()
				h.UpdateMessage(asst)
				return advisory
			}
		}
		// An output cap can cut in the middle of a tool call: what remains is a
		// JSON fragment, not an invocation, so drop it and let the resume below
		// re-ask instead of running a half-written argument set.
		if truncated && cerr == nil {
			kept := calls[:0]
			for _, p := range calls {
				if p.Tool != nil && !json.Valid([]byte(p.Tool.RawInput)) {
					// The model has to know the argument never reached the tool, and
					// what to send instead: re-sending the same large body hits the
					// same cap and burns the whole of it again per attempt.
					setToolError(p, "arguments truncated by the output limit — 这次调用没有执行。"+
						"不要原样重发同一段大参数：写入请分段（先 write 前半，再 edit/patch 追加），"+
						"或把内容先落到文件再引用路径。")
					continue
				}
				kept = append(kept, p)
			}
			calls = kept
			// The cap cut this step, so the next request asks for a wider window:
			// double the effective ceiling, stopping at the same cap requestTuning
			// applies to a configured one. Resuming at the original width is what
			// burned the whole resume budget on answers a single wider request
			// would have finished.
			if !outCapRefused {
				cur, _, _ := e.requestTuning(model)
				if outCap > cur {
					cur = outCap
				}
				if cur < maxOutputCeiling {
					outCap = cur * 2
					if outCap > maxOutputCeiling {
						outCap = maxOutputCeiling
					}
					h.Emit(core.EvNotice, map[string]any{
						"level":   "info",
						"message": fmt.Sprintf("输出被长度上限截断，本回合输出上限已自动提升至 %d tokens", outCap),
					})
				}
			}
		}
		if usage == nil {
			usage = &provider.Usage{Input: e.estimateRequest(system, req), Output: outLen/4 + 1}
		}
		// Cached prompt tokens still sit inside the window; whether they are also
		// inside Input depends on the gateway's wire format, so the provider says.
		used := e.account(h, model, usage, usage.Occupancy())

		// A step cut short because a steer had waited too long is not this turn's
		// failure, and must not be filed as one: the person asked for something,
		// and the turn is about to answer it. The half answer stays in the
		// transcript, the calls that never ran say so, and the prompt goes in
		// ahead of the next request — which is the whole point.
		if steerWasForced(askCtx, ctx) {
			e.adoptForcedSteer(ctx, h, asst, agentName, model)
			continue
		}

		asst.CompletedAt = time.Now().UTC()
		asst.Usage = &used
		// The clock naming happens before the message is filed, so the transcript
		// reads the same reason the person does instead of a bare cancellation in
		// one place and an explanation in the other.
		cerr = stoppedByTheUser(stoppedByTheClock(cerr))
		if cerr != nil {
			asst.Error = cerr.Error()
		}
		h.UpdateMessage(asst)
		if cerr != nil {
			return cerr
		}

		if len(calls) == 0 {
			action, aerr := (&answerState{
				e: e, ctx: ctx, h: h,
				asst: asst, truncated: truncated,
				agentName: agentName, model: model, promptText: promptText,
				agentCfg: agentCfg, toolMap: toolMap, pg: pg,
				loopDelivery: loopDelivery,
				sawMutation:  sawMutation, acceptanceRan: acceptanceRan, touched: touched,
				verifyLimit: verifyLimit, reviewLimit: reviewLimit,
				maxTruncResume: maxTruncResume, maxEmptyRetry: maxEmptyRetry,
				truncs: &truncs, empties: &empties, wrap: &wrap,
				verifyRounds: &verifyRounds, reviewRounds: &reviewRounds,
				conclude: conclude, onReasoningRetry: func() { reasoningOnlyRetry = true },
				room: room, rebind: rebind, injectSteers: func() int {
					return e.injectSteers(ctx, h, agentName, model)
				},
			}).handle()
			switch action {
			case answerContinue:
				continue
			case answerBreak:
				break turn
			default:
				return aerr
			}
		}
		// The step either acted or answered: the one-shot thinking-off re-ask is
		// spent, so later steps keep the model's configured thinking settings.
		reasoningOnlyRetry = false
		ran, err := e.runTools(ctx, h, asst, calls, toolMap, ub)
		if err != nil {
			return stoppedByTheUser(stoppedByTheClock(err))
		}
		h.UpdateMessage(asst)
		// A picture a tool took cannot ride in a tool answer, which is text only: it
		// has to become a message of its own before the model can see it.
		e.attachImages(h, agentName, model, calls)
		// Executed tools mean real progress: the truncation budget is for one
		// half-written answer, not for a whole turn of them. The repetition budget
		// is deliberately not refilled here — see where loopBreaks is declared.
		truncs = 0
		empties = 0
		// The pin rode one re-ask. A step that actually acted has earned a plain
		// request again; keeping it would pin every later step to a tool call,
		// including the one that is meant to answer.
		loopPin = ""
		callsRun += len(calls)
		callsAsked += len(calls)
		// Evidence accumulates across the whole turn: a test run in step three is
		// still the evidence for a change made in step one. The calls that were refused
		// before dispatch are not in `ran`, which is why a denied write neither owes the
		// turn a verification round nor counts as a check that ran.
		if agentCfg.VerificationWanted(e.cfg.Verification.Enabled) ||
			agentCfg.ReviewWanted(e.cfg.Review.Enabled) {
			m, v := turnEvidence(ran, toolMap, acceptance)
			sawMutation = sawMutation || m
			acceptanceRan = acceptanceRan || v
			touched = appendUnique(touched, touchedPaths(ran, toolMap))
		}
		if pg != nil && wrap == 0 {
			// Any attempted call counts as executed, refusals included: the
			// permission layer said no before the tool ran, so `ran` is empty,
			// but the turn did act — the plan gate answers turns that never
			// tried anything, not turns a refusal stopped.
			ranAny := len(calls) > 0
			if nudge, notice := pg.step(ranAny, stepMadeProgress(ran, toolMap), todoSnapshot(ctx, e.tasks, h)); nudge != "" {
				h.AppendMessage(&core.Message{
					ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
					Agent: agentName, Model: model,
					Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
						Text: nudge}},
					CreatedAt: time.Now().UTC(),
				})
				h.Emit(core.EvNotice, map[string]any{
					"level":   "warn",
					"message": notice,
				})
			}
		}
		e.noteToolFailures(h, agentName, model, ran, failCounts, conclude)
		// A step counts turns around the model; this counts the work. A model that
		// fires many calls per step can stay inside the step ceiling forever while
		// never converging, so a configured call ceiling demands an answer from what
		// has already been gathered instead of another round of tooling.
		if callLimit > 0 && callsRun >= callLimit {
			conclude(fmt.Sprintf("本回合已调用 %d 次工具仍未收敛（上限 %d）。", callsRun, callLimit))
		} else if askOn && wrap == 0 &&
			((askCalls > 0 && callsAsked >= askCalls) || (askAfter > 0 && time.Since(askedSince) >= askAfter)) {
			// An uncounted turn is not an unwatched one: at the threshold the runtime
			// asks a person instead of deciding for them. "Keep going" buys another
			// stretch measured the same way, "always" stops the asking for this
			// session, and nobody answering — a rejection, the ten-minute timeout, an
			// interrupted turn — is the one answer that ends it, which is where a turn
			// that crossed an explicit ceiling always ended.
			d, err := turnGate.ContinueTurn(ctx, fmt.Sprintf(
				"这一回合已经跑了 %d 步、%d 次工具调用、%s，还没有自己收尾。要继续吗？",
				steps+1, callsRun, time.Since(started).Round(time.Second)))
			if err != nil || d == core.DecisionReject {
				conclude("没有人让这一回合继续。")
			} else {
				callsAsked = 0
				askedSince = time.Now()
				if d == core.DecisionAlways {
					askOn = false
				}
			}
		}
		e.injectSteers(ctx, h, agentName, model)

		if maxSteps > 0 && steps == maxSteps-1 {
			return fmt.Errorf("step limit reached (%d); the agent may be looping", maxSteps)
		}
	}

	h.Save(core.EvTurnFinished, map[string]any{
		"sessionID":  h.ID(),
		"agent":      agentName,
		"model":      model,
		"steps":      steps + 1,
		"reason":     turnReason,
		"durationMs": time.Since(started).Milliseconds(),
		"loopBreaks": loopBreaks,
		"loopCuts":   prevCuts,
	})
	// Auto memory: ask the model to distill one durable note from this turn, then
	// let the normal prompt builder inject it next session. Best-effort and off
	// by default — a note that fails to save never fails a finished turn.
	if e.cfg.Memory.Enabled && e.cfg.Memory.AutoCapture && e.memory != nil && err == nil {
		e.autoRemember(ctx, h, model, p.Text)
	}
	// Finished-result preview: after a substantive turn that produced visible
	// work, open a browser on the result and wait for the user's "验证完毕"
	// before closing it. Simple answer-only turns never enter this gate.
	if err == nil && ctx.Err() == nil && e.cfg.Preview.Enabled && e.previewWanted(h) {
		if gate, ok := h.(core.PreviewGate); ok {
			previewOpened = e.waitPreview(ctx, h, gate)
		}
	}
	return nil
}

// previewWanted decides whether this turn produced something a person should
// inspect in a browser. A pure Q&A or a simple answer-only turn has neither a
// preview URL nor a visible artifact, so it never pays the preview tax.
func (e *Engine) previewWanted(h core.Host) bool {
	if e.cfg.Preview.URL != "" {
		return true
	}
	if msgs, ok := h.(interface{ Messages() []*core.Message }); ok {
		if tool.PreviewURLFromMessages(msgs.Messages()) != "" {
			return true
		}
	}
	return false
}

// waitPreview opens a visible browser on the turn's result and parks the turn on
// the PreviewGate until the user finishes inspecting it. It reports whether the
// browser was opened and must be left open by Engine.Run until the gate closes it.
func (e *Engine) waitPreview(ctx context.Context, h core.Host, gate core.PreviewGate) bool {
	previewURL := e.cfg.Preview.URL
	if previewURL == "" {
		if msgs, ok := h.(interface{ Messages() []*core.Message }); ok {
			previewURL = tool.PreviewURLFromMessages(msgs.Messages())
		}
	}
	if previewURL == "" {
		return false
	}
	br := e.cfg.Browser
	// Preview is for a person to look at: if the configured browser is headless,
	// launch this one with a visible window instead.
	br.Headless = false
	bin, err := tool.PreviewChrome(br)
	if err != nil {
		h.Emit(core.EvNotice, map[string]any{
			"level": "warn", "message": "成品预览无法启动浏览器：" + err.Error(),
		})
		return false
	}
	if err := tool.OpenPreview(ctx, h.ID(), previewURL, bin, false); err != nil {
		h.Emit(core.EvNotice, map[string]any{
			"level": "warn", "message": "成品预览打开失败：" + err.Error(),
		})
		return false
	}
	// WaitPreview owns closing the browser on every exit path (click, timeout,
	// cancellation), so Engine.Run's defer must leave it alone.
	_, _ = gate.WaitPreview(ctx, previewURL)
	return true
}

// Compact summarizes the conversation into a compaction message.
func (e *Engine) Compact(ctx context.Context, h core.Host) error {
	compacted, err := e.compact(ctx, h, h.Meta().Model)
	// An ask that folds nothing still deserves an answer: the user watched a
	// gauge and asked for room, and the run ends without emitting anything when
	// the recent slice already fits the keep budget.
	if err == nil && !compacted {
		h.Emit(core.EvNotice, map[string]any{
			"level":   "info",
			"message": "nothing to compact: the conversation still fits the context window",
		})
	}
	return err
}

// maxSizeFolds is how many times one run of refused requests may be folded back
// into a summary. It is a ceiling on the retry, not a per-turn allowance: the
// counter is cleared whenever a request is accepted, so a turn that keeps working
// keeps the right to compact again once the window fills up behind that work.
// Four is what "the fold did not help" costs before the turn admits it — a
// summary that shrinks nothing reaches the no-earlier-content answer below on its
// first pass anyway.
const maxSizeFolds = 4

// recoverStream decides whether a request the provider refused deserves another
// attempt, and which remedy applies. A 429 is a clock problem: the per-minute
// token or request window opens again, so the turn waits - honouring Retry-After
// when the gateway sends one, escalating its own backoff when it does not - up to
// maxRateWaits times per turn. A request rejected for size is a content problem:
// the history is folded into a summary, up to maxSizeFolds times per run of
// refusals. Anything else is left fatal. It reports whether the caller should
// retry the step, and an error explaining what to change when no retry can help.
func (e *Engine) recoverStream(ctx context.Context, h core.Host, model string, streamErr error, sizeFolds *int, rateWaits *int, transientWaits *int) (bool, error) {
	// A TPM/RPM window is a minute wide, so several waits are what actually
	// finishes a long turn against a metered gateway. The budget is per turn: a
	// model that is truly out of quota fails in minutes, not silently forever.
	maxRateWaits := e.cfg.Limits.RateWaits
	if maxRateWaits <= 0 {
		maxRateWaits = 5
	}
	// Too many calls in one run of transient faults is a provider outage, not a
	// slow reply: the turn explains what happened instead of waiting forever.
	maxTransientWaits := e.cfg.Limits.TransientWaits
	if maxTransientWaits == 0 {
		maxTransientWaits = 8
	}
	// Negative means the caller explicitly turned transient waits off.
	// The refusal usually arrives as an HTTP error, but a gateway that answers
	// 200 and then rejects inside the stream gives only a message. Both are worth
	// a second attempt, so the body is read either way.
	var he *provider.HTTPError
	status := 0
	if errors.As(streamErr, &he) {
		status = he.Status
	}
	body := strings.ToLower(streamErr.Error())
	if he != nil {
		body = strings.ToLower(he.Body)
	}
	// The phrasings gateways use for "that does not fit" vary more than the
	// failure does. Each family below folds the same way: a summary and a
	// retry. Missing one is what left a long turn dead at 100% ctx with only
	// the /compact hint to show for it.
	// A cancelled context is the person pressing stop or the turn clock running
	// out: never wait on those. Everything else is classified below, and hard
	// errors (401/403/400 bad request) simply match no remedy and stay fatal.
	if ctx.Err() != nil {
		return false, nil
	}
	oversized := looksOversized(status, body)
	rateLimited := status == 429 ||
		strings.Contains(body, "rate limit") || strings.Contains(body, "tpm") ||
		strings.Contains(body, "rpm") || strings.Contains(body, "too many requests")
	// Only a gateway fault or a transport-level failure can be transient: a
	// 4xx refusal about the request itself must never get a body-keyword retry.
	transient := status == 408 || status >= 500 ||
		((status == 0 || status == 429) && isTransientStreamError(status, body, streamErr))
	if !rateLimited && !oversized && !transient {
		return false, nil
	}
	if rateLimited && oversized {
		// A 429 whose body mentions length is still a clock problem, not a
		// content problem: do not fold the history for a window that will open.
		rateLimited, oversized = true, false
	}
	if rateLimited && !oversized {
		if *rateWaits >= maxRateWaits {
			return false, fmt.Errorf("%w — 限流退避 %d 次（累计约 3 分钟）后仍被拒绝：该网关的每分钟额度撑不起这个回合，请改用额度更高的模型、缩短提问或稍后再试",
				streamErr, *rateWaits)
		}
		*rateWaits++
		var wait time.Duration
		if he != nil {
			wait = he.RetryAfter
		}
		if wait <= 0 {
			// No hint from the gateway: double the previous pause. The first step
			// of the ladder is configurable (limits.rateLimitWait) because a
			// minute-wide window and a second-wide one want different probes.
			base := e.cfg.Limits.RateWait
			if base <= 0 {
				base = 10 * time.Second
			}
			wait = base * time.Duration(1<<(*rateWaits-1))
		}
		if wait > 90*time.Second {
			wait = 90 * time.Second
		}
		h.Emit(core.EvNotice, map[string]any{
			"level":   "warn",
			"message": fmt.Sprintf("模型限流（TPM/RPM），%s 后第 %d/%d 次重试…", wait, *rateWaits, maxRateWaits),
		})
		select {
		case <-time.After(wait):
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if oversized {
		if *sizeFolds >= maxSizeFolds {
			return false, nil
		}
		*sizeFolds++
		h.Emit(core.EvNotice, map[string]any{"level": "warn",
			"message": fmt.Sprintf("上下文受限，正在压缩后重试…（%d/%d）", *sizeFolds, maxSizeFolds)})
		compacted, err := e.compact(ctx, h, model)
		if err != nil {
			return false, fmt.Errorf("%w — 自动压缩失败：%s", streamErr, err.Error())
		}
		if !compacted {
			return false, fmt.Errorf("%w — 没有更早的内容可压缩：请在配置的 providers.<id>.models[].context 填写该模型的真实上下文窗口，或缩短上一条提问", streamErr)
		}
		return true, nil
	}
	// A timeout or a dropped stream is a clock/network problem, not a bad prompt:
	// wait and re-ask the same request instead of killing the turn. The pause
	// doubles (5s, 10s, 20s, ...) up to a minute so an overloaded gateway gets
	// room to recover without burning the whole turn budget in a tight loop.
	if *transientWaits >= maxTransientWaits {
		return false, fmt.Errorf("%w — 模型超时/断连重试 %d 次后仍未恢复，请稍后再试或换一个模型",
			streamErr, *transientWaits)
	}
	*transientWaits++
	base := e.cfg.Limits.TransientWait
	if base <= 0 {
		base = 5 * time.Second
	}
	wait := base * time.Duration(1<<(*transientWaits-1))
	if wait > time.Minute {
		wait = time.Minute
	}
	h.Emit(core.EvNotice, map[string]any{
		"level":   "warn",
		"message": fmt.Sprintf("模型暂时不可用（超时或连接中断），%s 后第 %d/%d 次重试…", wait, *transientWaits, maxTransientWaits),
	})
	select {
	case <-time.After(wait):
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// isTransientStreamError reports a timeout, idle stream, dropped connection, or
// 408/5xx gateway fault that a later request can recover from.
func isTransientStreamError(status int, body string, err error) bool {
	if status == 408 || status >= 500 {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	for _, s := range []string{
		"timeout", "timed out", "deadline exceeded",
		"connection reset", "connection refused", "broken pipe",
		"unexpected eof", "eof", "stream went idle", "produced no output",
		"stream closed", "connection closed", "temporarily unavailable",
		"service unavailable", "bad gateway", "gateway timeout",
		"内部错误", "网关超时", "连接中断", "连接重置",
	} {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// looksOversized reads a refused request's body (lower-cased) and status and
// says whether the refusal was about size. Every vendor words the same 400
// differently — OpenAI's "context length", Anthropic's "prompt is too long",
// DashScope's "Range of input length" — and a miss here costs the turn: the
// remedy (fold the history, re-ask) never runs and the user is left holding a
// full gauge.
func looksOversized(status int, body string) bool {
	if status == 413 {
		return true
	}
	for _, s := range []string{
		"context length", "context_length", "maximum context", "context window",
		"prompt is too long", "input length", "reduce your prompt",
		"too many tokens", "reduce the length", "token count exceeds",
		"上下文", "超出窗口",
	} {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// cutToolStream reads a stream error and says whether the gateway died inside a
// tool call rather than refusing the request: the call's arguments are then a
// fragment, which is a truncation to resume from, not a fatal provider fault.
// Vendors word it differently, so match the subject and the cut separately
// instead of one fixed string.
func cutToolStream(err error) bool {
	if err == nil {
		return false
	}
	body := strings.ToLower(err.Error())
	if strings.Contains(body, "tool call stream ended") {
		return true
	}
	subject := strings.Contains(body, "tool call") || strings.Contains(body, "tool_call") ||
		strings.Contains(body, "工具调用")
	if !subject {
		return false
	}
	for _, s := range []string{
		"truncat", "incomplete", "unterminated", "cut off", "ended before",
		"stream ended", "截断", "中断", "不完整",
	} {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// refusedOutputCap reads a refused request and says whether the refusal was
// about the output window rather than the prompt: the remedy is to lower
// max_tokens back, not to fold the history. Gateways name the field after
// their own wire format — max_tokens, max_output_tokens, max_new_tokens —
// or spell out "output/completion tokens".
func refusedOutputCap(err error) bool {
	var he *provider.HTTPError
	body := strings.ToLower(err.Error())
	if errors.As(err, &he) {
		body = strings.ToLower(he.Body)
	}
	for _, s := range []string{
		"max_tokens", "max_output_tokens", "max_new_tokens",
		"output tokens", "completion tokens",
	} {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// failureSignature is the identity of a repeated failure: the tool plus the
// first line of its error, with runs of digits folded. A call that failed on
// "attempt 1" and "attempt 7" is one mistake wearing a timestamp, and a
// signature nobody can match is a counter that never reaches its threshold.
func failureSignature(name, msg string) string {
	line := strings.SplitN(strings.TrimSpace(msg), "\n", 2)[0]
	var b strings.Builder
	digits := false
	for _, r := range line {
		if r >= '0' && r <= '9' {
			if !digits {
				b.WriteByte('#')
				digits = true
			}
			continue
		}
		digits = false
		b.WriteRune(r)
	}
	return name + "\x00" + b.String()
}

// approvePlan asks the client to turn a finished plan into work. Outside plan
// mode it does nothing. Approval retargets the session onto an agent that can
// write, so the same turn carries on into execution instead of waiting for a
// second prompt; any other answer leaves the session planning.
func (e *Engine) approvePlan(ctx context.Context, h core.Host) bool {
	if h.Meta().Mode != core.ModePlan {
		return false
	}
	gate, ok := h.(core.PlanGate)
	if !ok {
		return false
	}
	d, err := gate.ApprovePlan(ctx)
	if err != nil || d == core.DecisionReject {
		if err != nil && ctx.Err() == nil {
			h.Emit(core.EvNotice, map[string]any{
				"level": "warn", "message": "计划审批未通过：" + err.Error(),
			})
		}
		return false
	}
	modes, ok := h.(core.ModeSwitcher)
	if !ok {
		return false
	}
	// Leaving plan is the actor's transition: the mode resets and the session
	// returns to whichever agent it ran before planning, not to a hardcoded one.
	if err := modes.Plan(ctx, false); err != nil {
		h.Emit(core.EvNotice, map[string]any{"level": "warn", "message": "切换到执行失败：" + err.Error()})
		return false
	}
	h.Save(core.EvPlanAccepted, map[string]any{
		"sessionID": h.ID(), "agent": h.Meta().Agent, "mode": h.Meta().Mode,
	})
	return true
}

// stepLimit is how many model round trips one turn may take for an agent. Zero —
// the configured default — is not a missing number but the answer "do not count
// them": a turn ends when the model stops asking for tools. A per-agent `steps:`
// in an agents/*.md still bounds that agent, which is what a read-only subagent
// wants and a coding agent does not.
// streamIdleTimeout bounds how long the turn will wait for any stream progress
// (first byte or next delta). Weak/overloaded models and flaky gateways can
// accept a request and then go silent; without this the turn sits until the
// whole TurnTimeout (default 60m), which looks like "thinking forever".
// The shipped 90s default is resolved in config.Default(); zero or a negative
// value disables the guard, which is what the config loader produces for "0s".
func (e *Engine) streamIdleTimeout() time.Duration {
	if e == nil || e.cfg == nil {
		return 0
	}
	if d := e.cfg.Limits.StreamIdleTimeout; d > 0 {
		return d
	}
	return 0
}

func (e *Engine) stepLimit(agent config.Agent) int {
	n := e.cfg.Limits.MaxSteps
	if agent.Steps > 0 {
		n = agent.Steps
	}
	if n < 0 {
		n = 0
	}
	return n
}

// refusesThinkingOff reports whether an error is a provider refusing the
// thinking-off switch itself — an always-thinking model (glm-5.3-flash and
// friends) answers `enable_thinking: false` with a 400 naming the switch,
// rather than ignoring it. Only explicit signatures qualify: a bare mention of
// "thinking" in an unrelated 400 must not buy a second request.
func refusesThinkingOff(err error) bool {
	var herr *provider.HTTPError
	if !errors.As(err, &herr) || herr.Status != 400 {
		return false
	}
	body := herr.Body
	// "1210" is BigModel's code for it (该模型始终思考，不支持关闭思考；
	// 请使用 low、high 或 max); DashScope-style gateways name the switch.
	return strings.Contains(body, "1210") ||
		strings.Contains(body, "始终思考") ||
		strings.Contains(body, "不支持关闭思考") ||
		strings.Contains(body, "enable_thinking")
}

// compact folds the older prefix of the conversation into a rolling summary. It
// reports whether anything was actually folded, so a caller that is retrying a
// refused request can tell a no-op from a success.
func (e *Engine) compact(ctx context.Context, h core.Host, model string) (folded bool, foldErr error) {
	// The fold is measured against the session's own window: the summarizer may
	// run on a cheaper model, but the request that follows is the turn's, and its
	// window is what a client's gauge divides by.
	sessionModel := model
	// The summarization request carries the biggest prompt of the session.
	// Sending it to the small model — when the operator configured a real
	// one — cuts both its cost and the stall the user waits through before
	// the first token of the actual turn, because compaction is on the
	// critical path (see Run). An unknown ref falls back to the main model
	// rather than failing the turn outright.
	if sm := e.cfg.SmallModel; sm != "" && sm != model {
		if _, ok := e.providers.Model(sm); ok {
			model = sm
		}
	}
	msgs := h.Messages()
	if len(msgs) == 0 {
		return false, errors.New("nothing to compact")
	}
	// Keep the most recent slice verbatim (roughly keepTokens worth); the
	// older prefix gets folded into the new rolling summary.
	cut := splitIndex(msgs, e.cfg.Compaction.Keep)
	src := msgs[:cut]
	if len(src) == 0 {
		// Everything still fits inside the verbatim keep budget — there is
		// nothing older to roll up. A no-op, not an error.
		return false, nil
	}
	var nonNil []*core.Message
	for _, m := range src {
		if m != nil {
			nonNil = append(nonNil, m)
		}
	}
	src = nonNil
	if len(src) == 0 {
		return false, nil
	}

	if e.hooks != nil && e.hooks.Enabled() {
		if v := e.hooks.Run(ctx, hooks.PreCompact, hooks.Payload{
			SessionID: h.ID(), Workdir: h.Workdir(),
			Input: strconv.Itoa(provider.EstimateTokens(buildTranscript(src, 180000))),
		}); v.Block {
			return false, errors.New("compaction blocked by hook: " + v.Reason)
		}
	}
	transcript := buildTranscript(src, 180000)
	// The transcript size is what the client times the progress bar against.
	h.Save(core.EvCompactionStarted, map[string]any{
		"sessionID": h.ID(), "messages": len(src), "kept": len(msgs) - cut,
		"tokens": provider.EstimateTokens(transcript),
	})
	// completed is the only event that clears the client's compaction spinner
	// (Actor.trackCompaction), and every failure below — a provider refusal, a
	// stalled stream, an empty summary — returns past this defer. Emitting it on
	// those paths too is what keeps a failed fold from pinning the banner forever.
	foldEnded := false
	defer func() {
		if foldEnded {
			return
		}
		data := map[string]any{"sessionID": h.ID(), "failed": true}
		if foldErr != nil {
			data["error"] = foldErr.Error()
		}
		h.Save(core.EvCompactionCompleted, data)
	}()
	compAgent := e.cfg.Agents["compaction"]
	system := compAgent.Prompt
	if system == "" {
		system = "Summarize the conversation for continuation under the headings OBJECTIVE, PLAN & STATUS, DONE, DECISIONS, IN FLIGHT, NEXT, FILES & ARTIFACTS, CONSTRAINTS, OPEN QUESTIONS. Preserve the objective verbatim and every plan item with its state."
	}
	// The same durable anchors the live turn reads are handed to the summarizer as
	// ground truth. A fold that only sees the prose transcript is exactly how the
	// objective and the todo plan get paraphrased away over successive compactions.
	anchors := e.taskAnchors(h, true, true)
	req := provider.Request{
		System: system,
		Messages: []provider.Message{{
			Role: "user",
			Text: "Summarize this conversation transcript so another agent can continue the work. " +
				"Use exactly the heading structure your instructions require, in the user's language. " +
				"The <task_objective>, <session_goal> and <task_plan> anchors below are durable state: carry the objective and the goal into OBJECTIVE and the plan into PLAN & STATUS verbatim, even where the transcript's prose disagrees. " +
				"Be specific about files, commands, outcomes and remaining tasks.\n\n" +
				anchors + "\n\n<transcript>\n" +
				transcript + "\n</transcript>",
		}},
		MaxTokens: 4096,
		// A summary is an answer, not a thought. Reasoning models that spend the
		// whole output budget inside their thinking channel stream nothing on the
		// text channel, which is exactly how a fold used to end with "compaction
		// produced no summary". Turning thinking off keeps the budget for the
		// visible answer on providers that honour it (Anthropic, OpenAI-compatible,
		// Gemini); the reasoning-channel fallback below covers the ones that don't.
		ReasoningEffort: "off",
	}
	st, err := e.providers.Stream(ctx, model, req)
	if err != nil {
		if !refusesThinkingOff(err) {
			return false, fmt.Errorf("compaction model %s: %w", model, err)
		}
		// An always-thinking model (glm-5.3-flash and friends) answers the off
		// switch with a 400 instead of ignoring it. The switch is the request's
		// only quality guard, and a stubborn thinker that folds badly still folds
		// better than a session that cannot fold at all, so the retry drops it.
		// The reasoning-channel fallback above still covers a summary that never
		// reaches the text channel.
		req.ReasoningEffort = ""
		if st, err = e.providers.Stream(ctx, model, req); err != nil {
			return false, fmt.Errorf("compaction model %s: %w", model, err)
		}
	}
	defer st.Close()

	// A fold can hold the turn for half a minute with nothing on screen but a
	// spinner. The summary's own growth is the only honest progress there is —
	// the total is unknown until the model stops — so the client is told how
	// much has arrived and how long it has waited, throttled to a readable rate.
	foldStart := time.Now()
	lastProgress := time.Time{}
	emitProgress := func(b, reasoning *strings.Builder) {
		if time.Since(lastProgress) < 400*time.Millisecond {
			return
		}
		lastProgress = time.Now()
		h.Emit(core.EvCompactionProgress, map[string]any{
			"sessionID":     h.ID(),
			"messages":      len(src),
			"summaryChars":  b.Len() + reasoning.Len(),
			"summaryTokens": provider.EstimateTokens(b.String() + reasoning.String()),
			"elapsedMS":     time.Since(foldStart).Milliseconds(),
		})
	}

	var b, reasoning strings.Builder
	var usage *provider.Usage
	// The summary used to read Recv directly, without the idle guard the turn's
	// consume has. A provider that accepts the request and then goes silent — the
	// "always spinning" report — blocked the fold forever; one goroutine owns
	// Recv here so the select below can bound it with the configured idle
	// timeout and the turn context.
	type recv struct {
		d   provider.Delta
		err error
	}
	recvCh := make(chan recv)
	recvDone := make(chan struct{})
	defer close(recvDone)
	go func() {
		for {
			d, err := st.Recv()
			select {
			case recvCh <- recv{d: d, err: err}:
			case <-recvDone:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	idle := e.streamIdleTimeout()
	var idleTimer *time.Timer
	if idle > 0 {
		idleTimer = time.NewTimer(idle)
		defer idleTimer.Stop()
	}
loop:
	for {
		var (
			d   provider.Delta
			err error
		)
		if idle > 0 {
			idleTimer.Reset(idle)
			select {
			case r := <-recvCh:
				d, err = r.d, r.err
			case <-ctx.Done():
				return false, ctx.Err()
			case <-idleTimer.C:
				_ = st.Close()
				return false, fmt.Errorf("compaction stream went idle for %s; the provider may be stalled or the model is taking too long to summarize — try a faster model or narrow the conversation", idle)
			}
		} else {
			r := <-recvCh
			d, err = r.d, r.err
		}
		if err == io.EOF {
			break loop
		}
		if err != nil {
			return false, err
		}
		switch d.Kind {
		case provider.DeltaText:
			b.WriteString(d.Text)
			emitProgress(&b, &reasoning)
		case provider.DeltaReasoning:
			// Some providers ignore the off switch and put everything on the
			// thinking channel. A thought is a poor summary but a better one than
			// losing the whole older half of the conversation to "no summary".
			reasoning.WriteString(d.Text)
			emitProgress(&b, &reasoning)
		case provider.DeltaUsage:
			if d.Usage != nil {
				usage = d.Usage
			}
		case provider.DeltaDone:
			break loop
		}
	}
	summary := strings.TrimSpace(b.String())
	if summary == "" {
		summary = strings.TrimSpace(reasoning.String())
	}
	if summary == "" {
		return false, errors.New("compaction produced no summary")
	}
	if usage == nil {
		usage = &provider.Usage{Input: provider.EstimateTokens(transcript), Output: len(summary) / 4}
	}
	// The summarizer's own prompt is the biggest request of the session and says
	// nothing about how full the window is afterwards, so it accounts for cost
	// only. The reading below is what replaces it.
	e.account(h, model, usage, 0)

	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleCompaction,
		Agent: "compaction", Model: model, SummaryOf: cut,
		Parts:     []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: summary, State: core.StateDone}},
		CreatedAt: time.Now().UTC(), CompletedAt: time.Now().UTC(),
	}
	h.AppendMessage(msg)
	// A mid-turn fold can cover the whole transcript: everything after the
	// previous fold marker is assistant text and tool results, so no turn start
	// survives the cut. The next request would then carry the system prompt and
	// nothing else — providers that refuse an empty conversation kill a turn the
	// fold just rescued, and a model reading no messages has no cue that the
	// summary and the task anchor are now its memory. One synthetic line keeps
	// both doors open.
	if cut >= len(msgs) {
		h.AppendMessage(&core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
			Agent: h.Meta().Agent, Model: model,
			Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
				Text: "[系统] 上下文压缩已完成：较早的对话只保留在 <conversation_summary> 中，本轮没有逐字保留的历史消息。" +
					"当前任务、目标与待办计划以 <task_anchor> 为准，继续执行其中的下一步；不要向用户重新索要任务。"}},
			CreatedAt: time.Now().UTC(),
		})
	}
	// Decisions outlive the summary that carried them: persist this fold's
	// DECISIONS section to the workdir's log so the rationale survives the next
	// fold too. Best-effort — a write failure must not undo a successful summary.
	if block := extractDecisions(summary); block != "" {
		if err := appendDecisionLog(h.Workdir(), block); err != nil {
			e.log.Debug("decisions: could not persist the decision log", "err", err)
		}
	}
	// The fold's summary and the transcript it replaced go to disk so the next
	// turn can read back details the rolling summary no longer carries.
	if _, err := appendHistoryArchive(h.Workdir(), h.ID(), src, summary, len(msgs)-cut); err != nil {
		e.log.Debug("history: could not persist the fold archive", "err", err)
	}
	// Folding the prefix into a summary made the window smaller, and the gauge is
	// the only place a user can see that. Leaving the pre-compaction reading up
	// would keep a session that just emptied looking full until some later
	// request happened to correct it.
	occ := e.windowTokens(h.Messages())
	h.AddUsage(core.Usage{ContextTokens: occ})
	h.Save(core.EvCompactionCompleted, map[string]any{
		"sessionID": h.ID(), "summaryOf": len(src), "tokens": provider.EstimateTokens(summary),
		"contextTokens": occ, "window": e.modelWindow(sessionModel),
	})
	foldEnded = true
	if e.hooks != nil && e.hooks.Enabled() {
		_ = e.hooks.Run(ctx, hooks.PostCompact, hooks.Payload{
			SessionID: h.ID(), Workdir: h.Workdir(), Input: summary, Output: summary,
		})
	}
	return true, nil
}

// Title names a session from its first prompt. A cheap model is meant to answer
// it, so cfg.smallModel is tried first and the session's own model only after it.
func (e *Engine) Title(ctx context.Context, text, model string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("nothing to title")
	}
	agent := e.cfg.Agents["title"]
	system := agent.Prompt
	if system == "" {
		system = "Generate a short title (max 6 words) for the conversation. Reply with the title only."
	}
	runes := []rune(text)
	if len(runes) > 1500 {
		text = string(runes[:1500])
	}
	req := provider.Request{
		System: system,
		Messages: []provider.Message{{
			Role: "user",
			Text: "Name this conversation.\n\n<prompt>\n" + text +
				"\n</prompt>\n\nReply with the title only, on one line, with no quotes.",
		}},
		MaxTokens: 64,
	}
	if agent.Temperature != nil {
		req.Temperature = agent.Temperature
	}

	var lastErr error
	for _, ref := range []string{e.cfg.SmallModel, model} {
		if ref == "" {
			continue
		}
		out, err := e.sayOnce(ctx, ref, req)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lastErr = fmt.Errorf("title model %s: %w", ref, err)
			continue
		}
		title := cleanTitle(out)
		if title == "" {
			// A rambling answer is not a title; keeping the placeholder beats
			// writing a sentence into the session list.
			lastErr = fmt.Errorf("title model %s: reply is unusable as a title", ref)
			continue
		}
		return title, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no model available for titling")
	}
	return "", lastErr
}

// autoRemember distills one durable note from the finished turn. It mirrors Title's
// one-shot, best-effort pattern: a small model is tried first, a malformed or empty
// answer is dropped, and nothing here can fail the turn it observes. Notes are saved
// in the project scope and picked up by the next prompt through memory.Render.
func (e *Engine) autoRemember(ctx context.Context, h core.Host, model, prompt string) {
	msgs := h.Messages()
	if len(msgs) == 0 {
		return
	}
	// Only the tail matters: a note is about what this turn did, not the whole
	// session history. Cap it so the capture call stays cheap and predictable.
	tail := buildTranscript(msgs, 6000)
	if strings.TrimSpace(tail) == "" {
		return
	}
	req := provider.Request{
		System: "You extract one durable note from a completed work session. " +
			"Reply with exactly one line in the form KIND|text where KIND is one of " +
			"fact, decision, preference, gotcha. Write the note for a future session: " +
			"a non-obvious fact, a decision and why, a stated preference, or a gotcha " +
			"that cost time. Do not summarize the task itself. If there is nothing " +
			"worth remembering, reply with the single word NONE.",
		Messages:  []provider.Message{{Role: "user", Text: "User asked: " + truncateLabel(prompt) + "\n\n<session tail>\n" + tail + "\n</session tail>"}},
		MaxTokens: 128,
	}
	ref := e.cfg.SmallModel
	if ref == "" {
		ref = model
	}
	out, err := e.sayOnce(ctx, ref, req)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Debug("auto-memory: capture call failed", "err", err)
		}
		return
	}
	kind, text, ok := parseAutoNote(out)
	if !ok {
		return
	}
	m := memory.Memory{
		ID: id.New("mem"), ProjectID: e.cfg.Project, Scope: memory.ScopeProject,
		Kind: kind, Text: text, Source: h.ID(),
	}
	m.Normalize()
	if err := m.Validate(); err != nil {
		return
	}
	if existing, found, err := e.memory.MemoryByText(ctx, e.cfg.Project, m.Scope, m.Text); err == nil && found {
		existing.Source = h.ID()
		_ = e.memory.SaveMemory(ctx, existing)
		return
	}
	_ = e.memory.SaveMemory(ctx, m)
}

// parseAutoNote reads a KIND|text reply from autoRemember. Junk and NONE are a
// no-op; an unknown kind falls back to fact so a chatty model cannot derail it.
func parseAutoNote(out string) (kind, text string, ok bool) {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	if line == "" || strings.EqualFold(line, "NONE") || strings.EqualFold(line, "none.") {
		return "", "", false
	}
	kind, text, found := strings.Cut(line, "|")
	if !found {
		return "", "", false
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	text = strings.TrimSpace(text)
	if text == "" {
		return "", "", false
	}
	if !memory.ValidKind(kind) {
		kind = memory.KindFact
	}
	return kind, text, true
}

// sayOnce runs a one-shot request and returns its text.
func (e *Engine) sayOnce(ctx context.Context, model string, req provider.Request) (string, error) {
	st, err := e.providers.Stream(ctx, model, req)
	if err != nil {
		return "", err
	}
	defer st.Close()

	var b strings.Builder
	for {
		d, err := st.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch d.Kind {
		case provider.DeltaText:
			b.WriteString(d.Text)
		case provider.DeltaDone:
			return strings.TrimSpace(b.String()), nil
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func (e *Engine) account(h core.Host, model string, u *provider.Usage, occupancy int) core.Usage {
	if u == nil {
		return core.Usage{}
	}
	cost := 0.0
	if mi, ok := e.providers.Model(model); ok {
		cost = float64(u.Input)/1e6*mi.InputCost +
			float64(u.Output)/1e6*mi.OutputCost
	}
	used := core.Usage{
		Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Cost: cost,
		ContextTokens: occupancy,
	}
	h.AddUsage(used)
	// The session keeps its own total and the process keeps the sum of every
	// session's: the first is what a user asks about, the second is what a scrape
	// of a running server asks about.
	e.met.Tokens(model, metrics.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite})
	e.met.Cost(model, cost)
	return used
}

// modelWindow is the context size the catalog publishes for a ref, with nothing
// taken off it. It is the denominator a client draws its occupancy gauge against;
// a ref the catalog does not know still deserves the published number rather than
// the flat default.
func (e *Engine) modelWindow(ref string) int {
	if mi, ok := e.providers.Model(ref); ok && mi.Context > 0 {
		return mi.Context
	}
	if published, ok := config.ContextWindow(ref); ok {
		return published
	}
	return config.DefaultContextWindow
}

func (e *Engine) contextLimit(ref string) int {
	limit := e.modelWindow(ref)
	reserve := e.cfg.Compaction.Buffer
	if reserve <= 0 {
		reserve = 16000
	}
	// The reserve is clamped to at most half the window: a small context has to
	// keep most of itself for the request, and buildRequest separately bounds
	// the answer to what is left after the system prompt and tool schemas.
	if reserve > limit/2 {
		reserve = limit / 2
	}
	return limit - reserve
}

// overWindow reports whether the next request would not fit the model's window.
// headroom is what the request still has to leave for the answer: it belongs in
// the pre-turn check and would make a mid-turn one fold history that fits. The
// estimate covers only what the provider is about to receive — everything an
// earlier compaction already rolled up must not count twice, or a compacted
// session would look full forever. A model whose real window is smaller than the
// configured one only shows it in the tokens it counted, so the occupancy of the
// last request counts too.
func (e *Engine) overWindow(h core.Host, msgs []*core.Message, model, system, promptText string, headroom int) bool {
	if !e.cfg.Compaction.Auto || len(msgs) == 0 {
		return false
	}
	limit := e.contextLimit(model)
	sent := e.windowTokens(msgs) + provider.EstimateTokens(promptText) +
		provider.EstimateTokens(system)
	return sent+headroom > limit || h.Meta().Usage.ContextTokens+headroom > limit
}

// compactNow folds the older history into a summary when the next request would
// not fit. triedAt is the message count of its last attempt: a turn whose estimate
// stays over the limit must not summarize again on every step.
func (e *Engine) compactNow(ctx context.Context, h core.Host, model, system, promptText string, headroom int, triedAt *int) {
	msgs := h.Messages()
	if len(msgs) == *triedAt || !e.overWindow(h, msgs, model, system, promptText, headroom) {
		return
	}
	*triedAt = len(msgs)
	if _, err := e.compact(ctx, h, model); err != nil {
		e.log.Warn("auto compaction failed", "session", h.ID(), "err", err)
		h.Emit(core.EvNotice, map[string]any{"level": "warn", "message": "context compaction failed: " + err.Error()})
	}
}

// estimateRequest is the occupancy fallback for gateways that never report
// usage. It must measure what was actually sent — the converted, compaction-
// trimmed request — not the raw session history: counting the folded-away
// prefix here re-inflated the gauge to 100% right after every compaction, and
// the next step folded again, forever.
func (e *Engine) estimateRequest(system string, req provider.Request) int {
	n := provider.EstimateTokens(system) + toolTokens(req.Tools) + 512
	for _, m := range req.Messages {
		n += providerMessageTokens(m) + 6
	}
	return n
}

// promptAttachments turns a prompt and its attachments into the text the model
// reads plus the parts that carry its pictures. A picture becomes a file part
// holding a path rather than the bytes themselves: a message is written to the
// event log and re-read on every request, so inlining a photograph would put its
// base64 through both.
func (e *Engine) promptAttachments(h core.Host, p core.Prompt) (string, []*core.Part) {
	var b strings.Builder
	b.WriteString(p.Text)
	budget := attach.MaxTextBytes
	var parts []*core.Part
	for _, a := range p.Attachments {
		name := a.Name
		if name == "" {
			name = a.Path
		}
		if name == "" {
			// An attachment with neither a path nor a name still has to be called
			// something in the prompt, and the copy written below takes the same name.
			name = "attachment"
		}
		c := attach.Read(a, h.Workdir())
		if c.Picture != nil {
			part, err := e.picturePart(a, h.Workdir(), *c.Picture)
			if err != nil {
				b.WriteString(fmt.Sprintf("\n\n<image name=%q could not be attached: %s />", name, err))
				continue
			}
			parts = append(parts, part)
			b.WriteString("\n\n" + imageMarker(name, a.Path))
			continue
		}
		if c.Note != "" {
			b.WriteString("\n\n[" + c.Note + "]")
		}
		// The text budget only limits how much of each document gets inlined into
		// the prompt. It must NOT decide whether a file lands on disk: a prompt
		// carrying four uploads still owes the tools four copies, even when the
		// first one was big enough to spend the whole budget. A `break` here used
		// to drop every attachment after the budget ran out — the reported "only
		// the first file landed" bug. Clip with a zero budget to keep the note
		// ("truncated after N bytes") honest, but keep going for the copy below.
		// Nothing readable (e.g. a path the OS refused to open) never had bytes to
		// copy, so keep the old behaviour of saying only what went wrong via the
		// note above and emitting no marker. This is distinct from a big file:
		// that has Raw bytes to copy even though its text is over budget.
		if c.Text == "" && c.Raw == nil {
			continue
		}
		text := attach.Clip(c.Text, name, budget)
		budget -= len(text)
		if budget < 0 {
			budget = 0
		}
		// A file the prompt pointed at is already somewhere a tool can go; only the
		// one that arrived as a bare payload has to be put down first. Nothing is
		// written that the prompt would not then say the location of.
		path := a.Path
		if path == "" {
			var err error
			if path, err = uploadCopy(name, h.Workdir(), c.Raw); err != nil {
				b.WriteString(fmt.Sprintf("\n\n[%s could not be written into the workspace: %s]",
					name, err))
			}
		}
		if path == "" {
			b.WriteString(fmt.Sprintf("\n\n<attachment name=%q>\n%s\n</attachment>", name, text))
			continue
		}
		b.WriteString(fmt.Sprintf("\n\n<attachment name=%q path=%q>\n%s\n</attachment>", name, path, text))
	}
	return b.String(), parts
}

// imageMarker tells the model that a picture rode along with the prompt. A path is
// only named when the user pointed at one: the bytes of a pasted screenshot live in
// the blob store, outside the workspace, and a path attribute there would be a
// promise about something the tools cannot open.
func imageMarker(name, path string) string {
	if path == "" {
		return fmt.Sprintf("<image name=%q />", name)
	}
	return fmt.Sprintf("<image name=%q path=%q />", name, path)
}

// uploadDir is where a prompt's path-less attachments are written, relative to the
// working directory. The dot is the point: the listing and search tools leave hidden
// paths alone unless asked, so an upload does not turn up in the user's own `ls`.
const uploadDir = ".copher/uploads"

// uploadCopy writes an attachment that arrived as bytes — an upload over HTTP, a
// file picked in the desktop app — somewhere the tools can find it afterwards. A
// prompt carrying a name and a payload but no path leaves the model to guess one,
// and the guess is always a file that is not there.
//
// The copy lands in uploadDir, the directory this project already keeps its own
// state in, because that is where a machine's copy of somebody's upload belongs:
// the workspace still reads as the user left it, while a tool told the exact
// relative path opens the copy as easily as any other file.
//
// An attachment that already has a path is left where it lies, and one that arrives
// with no workdir to write into is not copied at all: the prompt still carries its
// text, which is what happened before any of this existed.
func uploadCopy(name, workdir string, raw []byte) (string, error) {
	if len(raw) == 0 || workdir == "" {
		return "", nil
	}
	dest := filepath.Join(workdir, uploadDir)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", err
	}
	// A name from an upload is only ever a name: Base is what keeps "../.ssh/key"
	// out of the workspace, and it costs nothing to be sure one cannot be ".".
	base := filepath.Base(name)
	if base == "." || base == ".." || base == "/" || base == "\\" {
		base = "attachment"
	}
	chosen := base
	for i := 1; ; i++ {
		if _, err := os.Stat(filepath.Join(dest, chosen)); errors.Is(err, os.ErrNotExist) {
			break
		}
		if i >= 1000 {
			return "", fmt.Errorf("no free name beside %s", base)
		}
		ext := filepath.Ext(base)
		chosen = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(base, ext), i, ext)
	}
	// Never overwrite: the collision loop exists because a copy that lands on top of
	// a file the user wrote is a worse bug than a prompt whose read fails.
	if err := os.WriteFile(filepath.Join(dest, chosen), raw, 0o600); err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(uploadDir, chosen)), nil
}

// picturePart decides where a picture's bytes live until the model asks for them.
// A file the user pointed at is referenced where it lies; only bytes that arrived
// inline — a pasted screenshot, an upload over HTTP — have to be written down.
func (e *Engine) picturePart(a core.Attachment, workdir string, pic attach.Picture) (*core.Part, error) {
	if a.Data == "" && a.Text == "" && a.Path != "" {
		path := filepath.Clean(a.Path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(workdir, path)
		}
		// A reference is only worth keeping while the file is where it was left: a
		// part pointing at nothing would come back as a failure much later, when the
		// request is built, with the bytes no longer anywhere to be found.
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() && fi.Size() <= attach.MaxImageBytes {
			return &core.Part{ID: newPartID(), Type: core.PartFile, Mime: pic.Mime, URL: path,
				Text: displayName(a), State: core.StateDone}, nil
		}
	}
	if len(pic.Bytes) > attach.MaxImageBytes {
		return nil, fmt.Errorf("the picture is %d bytes, over the %d byte image limit",
			len(pic.Bytes), attach.MaxImageBytes)
	}
	if e.blob != nil {
		_, path, err := e.blob.Put(pic.Bytes)
		if err != nil {
			return nil, err
		}
		return &core.Part{ID: newPartID(), Type: core.PartFile, Mime: pic.Mime, URL: path,
			Text: displayName(a), State: core.StateDone}, nil
	}
	// Without a place to put bytes, the only way to keep them for the rest of the
	// session is to carry them in the part itself.
	return &core.Part{ID: newPartID(), Type: core.PartFile, Mime: pic.Mime,
		URL:  "data:" + pic.Mime + ";base64," + base64.StdEncoding.EncodeToString(pic.Bytes),
		Text: displayName(a), State: core.StateDone}, nil
}

// displayName names an attachment the way the prompt does, without letting a long
// path turn one line into several.
func displayName(a core.Attachment) string {
	name := a.Name
	if name == "" {
		name = a.Path
	}
	if name == "" {
		return "pasted image"
	}
	return name
}

var _ core.Runner = (*Engine)(nil)
var _ core.Compactor = (*Engine)(nil)

// errText is the error string a hook payload carries; a nil error is empty.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func newPartID() string { return id.New("prt") }
