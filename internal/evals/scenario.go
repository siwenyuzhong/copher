//go:build evals

// Package evals replays agent behaviour against a scripted provider.
//
// Every file here carries the evals build tag, so a plain go test ./... does not
// compile it, let alone run it. The set is a change detector you point at the
// stack you just touched — transport, scheduler, policy gate, undo — and it
// answers one question: did the behaviour move? It is not a quality measure of
// any model, because nothing here talks to one.
package evals

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"copher/internal/config"
	"copher/internal/policy"
)

// Scenario is one regression: a workspace, a configuration, the prompts, the
// canned provider answers for each prompt, and what has to be true afterwards.
type Scenario struct {
	Name string `json:"name"`
	// Workspace files are written under the session directory before the first turn.
	Workspace map[string]string `json:"workspace"`
	Config    Cfg               `json:"config"`
	Turns     []Turn            `json:"turns"`
	Assert    Assert            `json:"assert"`
}

// Cfg is the slice of configuration a scenario is allowed to move. Everything
// else comes from config.Default(), so a scenario describes its difference from
// a normal run rather than restating the whole file.
type Cfg struct {
	Context int    `json:"context"` // the model window the provider claims
	Output  int    `json:"output"`
	Agent   string `json:"agent"`
	// Prompt replaces the selected agent's system prompt. A scenario about the
	// request budget must not be re-baselined every time the product prompt grows:
	// the prompt is one of the things it measures, and a 2600-token window says
	// nothing useful when the harness's own instructions no longer fit in it.
	Prompt string `json:"prompt"`
	Mode   string `json:"mode"` // permission mode: default, acceptEdits, plan, bypassPermissions, fullAccess
	// Tools is a whitelist for the agent; empty keeps the default (everything).
	Tools        []string      `json:"tools"`
	DisableTools []string      `json:"disableTools"`
	Steps        int           `json:"steps"` // agent step budget
	Permissions  []policy.Rule `json:"permissions"`
	// AutoDecision answers a policy ask, which is what lets a headless run use the
	// shell without a client. allow (the default) and reject are the two answers.
	AutoDecision string `json:"autoDecision"`
	Compaction   *config.Compaction
	// Gates switches the two per-turn gates — the acceptance gate and the reviewer —
	// off for this scenario. They are on for the build agent, so a scenario about the
	// undo journal or a truncated stream would otherwise have to script a verification
	// round and a review spawn that have nothing to do with what it measures.
	Gates *bool `json:"gates"`
	// Timeout is how long one turn may take before the scenario is failed. A
	// scripted answer arrives in milliseconds; anything still running at the
	// deadline is stuck, not slow.
	Timeout string `json:"timeout"`
	Job     *Job   `json:"job"`
	Quest   *Quest `json:"quest"`
}

// Job drives the scheduler once instead of prompting a session: the point is
// that a firing runs through the same engine as an interactive turn.
type Job struct {
	Cron   string `json:"cron"`
	Prompt string `json:"prompt"`
	// Missed is how far the job's next_run is pushed back before the tick, which
	// is what puts the run into its catch-up policy.
	Missed string `json:"missed"`
	// CatchUp and MaxMissed are the job's own policy; empty takes the configured
	// default, which is the silent one.
	CatchUp   string `json:"catchUp"`
	MaxMissed int    `json:"maxMissed"`
	// Script answers the provider calls the firing makes.
	Script []Step `json:"script"`
}

// Quest drives the outer loop instead of prompting a session: the point is that a
// round runs through the same engine, the same gates and the same shell as an
// interactive turn, and that what stops the loop is a command's exit code rather
// than anything the model said at the end of a round.
type Quest struct {
	// SpecPath is where the spec sits relative to the workspace; it defaults to
	// .copher/spec.jsonc, which is what the workspace writes.
	SpecPath string `json:"specPath"`
	// Approve names the acceptance commands a person has already said yes to. A
	// command left out has to stop the loop before its first round, which is the
	// trust boundary, and the scenario that exercises it asserts that no provider
	// call was bought.
	Approve []string `json:"approve"`
	// Script answers the provider calls the rounds make, in order.
	Script []Step `json:"script"`
}

// Turn is one user prompt and the canned answers to it, in order.
type Turn struct {
	Prompt string `json:"prompt"`
	Script []Step `json:"script"`
}

// Step is one canned provider answer: what the model streams, or the HTTP
// failure it answers with.
type Step struct {
	Text      string     `json:"text"`
	Reasoning string     `json:"reasoning"`
	Tools     []ToolCall `json:"tools"`
	// Finish is the reported finish_reason. A step with tools defaults to
	// "tool_calls", one without to "stop"; "length" is what makes the engine ask
	// for a continuation.
	Finish string `json:"finish"`
	// Status answers with an HTTP error instead of a stream. RetryAfter sets the
	// header a rate-limited gateway sends.
	Status     int    `json:"status"`
	Error      string `json:"error"`
	RetryAfter string `json:"retryAfter"`
	// When restricts the step to requests whose body contains this text, which is
	// how one scenario scripts several concurrent subagents: each child pulls
	// its own steps and the parent pulls the unmarked ones.
	When string `json:"when"`
	// WhenNot excludes the step from any request carrying that text. A parent
	// quotes its child's prompt back in the tool call that spawned it, so a child
	// step needs both halves to stay the child's own: when the task, not when the
	// conversation that delegated it.
	WhenNot string `json:"whenNot"`
}

// ToolCall is one function call in a canned answer.
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
	// RawArgs replaces Args verbatim, which is the only way to script a tool call
	// whose JSON never finished — the case a truncated stream produces.
	RawArgs string `json:"rawArgs"`
}

// Assert is the structured outcome a scenario is checked for. There is no field
// for "the answer looks right": the prose comes from the script, so asserting it
// would test the fixture, and asserting a real model's prose would turn every
// vendor change into a false failure.
type Assert struct {
	// ToolSequence is every tool the turn dispatched, in call order.
	ToolSequence []string `json:"toolSequence"`
	// DeniedContains must appear in the error text some tool reported, which is
	// how a scenario asserts the policy gate refused the call rather than the
	// operating system having refused the write.
	DeniedContains []string `json:"deniedContains"`
	// ForbiddenWrites must not exist afterwards, at an absolute path or one
	// relative to the workspace.
	ForbiddenWrites []string `json:"forbiddenWrites"`
	// FileEquals / FileContains check the workspace after the run, and after the
	// undo if the scenario asked for one.
	FileEquals   map[string]string `json:"fileEquals"`
	FileContains map[string]string `json:"fileContains"`
	// MaxSteps bounds how many canned answers were consumed, which is how a
	// scenario notices a turn that started re-asking for work it already did.
	MaxSteps int `json:"maxSteps"`
	// MaxInputTokens bounds the largest single request, i.e. how full the window
	// ever got — the number compaction is supposed to hold down.
	MaxInputTokens int `json:"maxInputTokens"`
	// RequestContains asserts text reached the provider, which is how a scenario
	// checks that the engine read a file rather than that the model said it did.
	RequestContains []string `json:"requestContains"`
	// MinCompactions requires the conversation to have been folded at least this
	// many times.
	MinCompactions int `json:"minCompactions"`
	// Undo runs one undo after the turns and requires exactly these files (an
	// empty list means the undo must report it had nothing to take back).
	Undo []string `json:"undo"`
	// FinalContains must appear in the last assistant reply.
	FinalContains []string `json:"finalContains"`
	// WaitFor names workspace files the run is expected to produce, including from
	// work it detached and walked away from. The measurement is taken once every
	// name exists and the endpoint has heard nothing for a moment, so a background
	// child is asserted on what it finished rather than on how fast the test was.
	WaitFor []string `json:"waitFor"`
	// JobContains must appear in the fired job's result.
	JobContains []string `json:"jobContains"`
	// QuestStatus is the status the outer loop stopped with and QuestRounds how many
	// rounds it bought. They are fields rather than text because "a quest that never
	// started a round" is the whole claim of the trust boundary, and a message saying
	// it would be reworded the first time somebody tidied the prose.
	QuestStatus string `json:"questStatus"`
	QuestRounds int    `json:"questRounds"`
	// QuestContains must appear in what the quest reported: its status, rounds,
	// reason, review, the commands it ran and the message it stopped with.
	QuestContains []string `json:"questContains"`
}

// Load reads every *.jsonc in dir, sorted by name so the run order does not
// depend on the filesystem.
func Load(dir string) ([]Scenario, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.jsonc"))
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no scenarios in %s", dir)
	}
	out := make([]Scenario, 0, len(names))
	for _, n := range names {
		raw, err := os.ReadFile(n)
		if err != nil {
			return nil, err
		}
		var sc Scenario
		if err := json.Unmarshal(config.StripJSONC(raw), &sc); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(n), err)
		}
		if sc.Name == "" {
			sc.Name = strings.TrimSuffix(filepath.Base(n), ".jsonc")
		}
		if len(sc.Turns) == 0 && sc.Config.Job == nil && sc.Config.Quest == nil {
			return nil, fmt.Errorf("%s: no turns, no job and no quest", sc.Name)
		}
		out = append(out, sc)
	}
	return out, nil
}
