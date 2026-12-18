package quest

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/id"
)

// The runner is the outer loop: the part that decides whether another turn happens.
// Inside one turn the engine already bounds its own steps and the gates from F1/F2
// already hold it to its evidence. What was missing was anybody to say, between turns,
// whether the last one moved anything — so a project request that needs twenty turns had
// no twenty turns, because each one ended whenever the model stopped calling tools.
//
// The rule this package is built around: the judge between rounds is code. A round ends,
// the judge re-runs the acceptance commands and re-reads the ledger, and only
// Verdict.Done stops the loop. The model's own "已完成" is not read by anything here.

// Driver is what the loop needs from the session layer. It is an interface rather than
// a *session.Manager because quest must not depend on the assembly layer that depends on
// it: the production implementation lives in internal/app, and the loop is tested against
// a fake that records rounds instead of spending them.
type Driver interface {
	// EnsureSession returns the project's quest session, binding the spec to it. A
	// quest is one conversation that grows: the ledger, the diff and the history all
	// have to be somewhere a person can open.
	EnsureSession(ctx context.Context, spec *Spec) (string, error)
	// RunTurn starts a turn with the given brief and returns when it has finished,
	// including whatever was queued ahead of it.
	RunTurn(ctx context.Context, sessionID, brief string) (TurnOutcome, error)
	Tasks(ctx context.Context, sessionID string) ([]core.Task, error)
	// SeedTask writes one item of the spec's task list into the ledger, on the first
	// round only. After that the model maintains the list with the todo tool.
	SeedTask(ctx context.Context, t core.Task) error // SetQuest persists the loop's bookkeeping so a long run can be inspected after
	// the process that ran it is gone.
	SetQuest(ctx context.Context, sessionID string, st core.QuestState) error
	// Review judges the whole project against the spec, with the reviewer agent:
	// what the diff adds up to, not what one turn touched.
	Review(ctx context.Context, spec *Spec, sessionID string) (ReviewOutcome, error)
	// Interrupt stops a turn in progress. It is called when the quest's own context
	// ends, so an abandoned quest does not leave a model running with nobody watching.
	Interrupt(ctx context.Context, sessionID string) error
}

// TurnOutcome is one round of model work as the loop can see it. Reason comes from the
// engine's turn-finished event, which is how "it stopped because it converged" is told
// apart from "it stopped because it ran out of steps".
type TurnOutcome struct {
	Text   string
	Reason string
	Usage  core.Usage
}

// ReviewOutcome is the reviewer's verdict on the whole spec. Verdict is "pass", "fail"
// or "absent" — absent means no verdict line came back, which is not a pass.
type ReviewOutcome struct {
	Verdict  string
	Findings string
}

// Notice is one line of progress for whoever started the quest. A run that goes for an
// hour is watched through these.
type Notice struct {
	Round     int
	MaxRounds int
	Level     string
	Text      string
}

// Result is what a quest reports when it stops, for any reason.
type Result struct {
	SessionID string `json:"sessionID"`
	// Status is why the loop ended. See the Status* constants.
	Status    string `json:"status"`
	Rounds    int    `json:"rounds"`
	Reason    string `json:"reason"`
	Signature string `json:"signature,omitempty"`
	// Verdict is the last judgement the loop acted on, so the failing commands and
	// the open tasks travel with the result rather than only appearing in the log.
	Verdict *Verdict `json:"verdict,omitempty"`
	// Review and Findings report the whole-spec review: what the reviewer said, and
	// what it said was missing.
	Review     string     `json:"review,omitempty"`
	Findings   string     `json:"findings,omitempty"`
	Usage      core.Usage `json:"usage"`
	Elapsed    string     `json:"elapsed"`
	Unapproved []string   `json:"unapproved,omitempty"`
	Message    string     `json:"message"`
}

// Statuses a quest can end in. They are strings because a person reads them and because
// they go into the session's own quest state, which outlives the process.
const (
	StatusSatisfied  = "satisfied"
	StatusStalled    = "stalled"
	StatusMaxRounds  = "max-rounds"
	StatusBudget     = "budget"
	StatusUnapproved = "unapproved"
	StatusDenied     = "denied"
	StatusCancelled  = "cancelled"
	StatusTurnFailed = "turn-failed"
	StatusReviewFail = "review-failed"
)

// Runner binds a judge, a driver and a budget into one outer loop.
type Runner struct {
	drv    Driver
	judge  *Judge
	cfg    Config
	log    *slog.Logger
	notify func(Notice)
}

// Config is the loop's bounds, already resolved: the caller has merged the defaults from
// the config file with whatever the spec's limits block named, because which one wins is
// a decision for the assembly layer and the arithmetic here should have one source.
type Config struct {
	MaxRounds    int
	StallLimit   int
	WallClock    time.Duration
	TurnTimeout  time.Duration
	UsageCeiling float64
}

func NewRunner(drv Driver, judge *Judge, cfg Config, log *slog.Logger, notify func(Notice)) *Runner {
	if notify == nil {
		notify = func(Notice) {}
	}
	if cfg.MaxRounds <= 0 {
		cfg.MaxRounds = 12
	}
	if cfg.StallLimit <= 0 {
		cfg.StallLimit = 2
	}
	return &Runner{drv: drv, judge: judge, cfg: cfg, log: log, notify: notify}
}

// Run drives the project until the judge is satisfied or a bound is hit.
//
// The budget arithmetic, because it is the thing people ask afterwards: one round is one
// judge pass — which is not a tool call and spends none of the turn's tool budget — plus
// at most one model turn, whose own ceilings are off by default. MaxRounds is therefore
// the bound that actually bites, with the wall clock and the usage ceiling each closing
// it again from a direction step counts cannot see.
func (r *Runner) Run(ctx context.Context, spec *Spec) (*Result, error) {
	sid, err := r.drv.EnsureSession(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("quest: opening the session: %w", err)
	}
	started := time.Now()
	res := &Result{SessionID: sid}
	state := core.QuestState{Spec: spec.Path, SpecHash: spec.Hash, StartedAt: started, Status: "running"}

	var lastSig string
	var stalls int
	var reviews int
	var findings string
	var narrow string
	var last *Verdict

	for round := 1; round <= r.cfg.MaxRounds; round++ {
		if ctx.Err() != nil {
			r.interrupt(sid)
			return r.finish(res, state, round-1, StatusCancelled, "已停止：上下文结束（Ctrl+C 或超时），当前回合被打断。"), nil
		}
		if round == 1 {
			if err := r.seed(ctx, sid, spec); err != nil {
				return r.finish(res, state, 0, StatusTurnFailed, ""), err
			}
		}
		v, err := r.judge.Evaluate(ctx, spec, sid)
		if err != nil {
			return r.finish(res, state, round-1, StatusTurnFailed, ""), err
		}
		last = v
		res.Reason = v.Reason
		res.Signature = v.Signature
		res.Verdict = v
		state.Round = round
		state.LastSignature = v.Signature
		r.log.Info("quest judged", "round", round, "reason", v.Reason, "signature", v.Signature[:8])

		switch v.Reason {
		case ReasonUnapproved, ReasonPolicyDeny:
			// The loop stops here rather than running a turn on work it cannot verify.
			// Burning rounds while a command sits unread is the failure mode this exists
			// to prevent, and the list below the stop is the only way past it.
			res.Unapproved = v.Unapproved
			msg := fmt.Sprintf("有 %d 条验收命令还没有人批准，判定无法运行它们：%s\n先跑 copher quest -approve 逐条批准，再重新起。",
				len(v.Unapproved), "\n  - "+strings.Join(v.Unapproved, "\n  - "))
			st := StatusUnapproved
			if v.Reason == ReasonPolicyDeny {
				st = StatusDenied
				msg = fmt.Sprintf("有 %d 条验收命令被策略拒绝，判定不会运行它们：%s\n这是策略的否决，批准不能翻案：改 spec 里的命令。",
					len(v.Unapproved), "\n  - "+strings.Join(v.Unapproved, "\n  - "))
			}
			return r.finish(res, state, round, st, msg), nil
		}

		if v.Done {
			ro, err := r.drv.Review(ctx, spec, sid)
			if err != nil {
				r.notify(Notice{Round: round, MaxRounds: r.cfg.MaxRounds, Level: "warn",
					Text: "整份 spec 复核没跑成：" + err.Error()})
				res.Review = "absent"
				return r.finish(res, state, round, StatusSatisfied,
					fmt.Sprintf("验收命令全绿、台账已清（%d 轮）。复核没跑成，结论只建立在命令上。", round)), nil
			}
			reviews++
			res.Review = ro.Verdict
			res.Findings = ro.Findings
			if ro.Verdict == "pass" {
				return r.finish(res, state, round, StatusSatisfied,
					fmt.Sprintf("验收命令全绿、台账已清，整份 spec 复核也过了（%d 轮）。", round)), nil
			}
			if reviews >= 2 {
				// The judge still says done, and code outranks the reviewer here: what
				// this reports is that the second opinion was not satisfied, twice.
				return r.finish(res, state, round, StatusReviewFail,
					fmt.Sprintf("命令与台账都过了，但复核连着两次不过。缺的是：\n%s\n这一条需要人来判：命令可能写窄了，也可能需求确实没达成。", ro.Findings)), nil
			}
			findings = ro.Findings
			r.notify(Notice{Round: round, MaxRounds: r.cfg.MaxRounds, Level: "warn",
				Text: "整份 spec 复核判 fail，开一轮修复：" + clipRunes(ro.Findings, 300)})
		} else {
			if v.Signature == lastSig && narrow == "" {
				// A turn that ended on a bound (repetition loop, step/call ceiling)
				// is not the model spinning with no new information — the harness cut
				// it short and has a narrower ask queued for this round. Counting it
				// as a stall used to abort after two such rounds, before narrow ever
				// got to recover the task; the user could not continue. Reset the
				// streak instead so the smaller ask can make progress. A signature
				// that repeats with no bound in play is the real stall.
				stalls++
			} else {
				stalls = 0
			}
			state.Stalls = stalls
			if stalls >= r.cfg.StallLimit {
				// Two rounds that changed nothing the judge can see is the point to stop.
				// Without this the loop spends MaxRounds on a model that is out of ideas
				// and the bill arrives with no result attached.
				return r.finish(res, state, round, StatusStalled, fmt.Sprintf(
					("连着 %d 轮判定没有任何变化（缺：%s）。模型在没有新信息的情况下重复同一件事，继续跑只会花额度。"+
						"该由人来看：要么补一条能推进的验收/任务，要么改窄目标。"), stalls, describeGap(v))), nil
			}
			lastSig = v.Signature
		}

		brief := NextBrief(v, round, r.cfg.MaxRounds, findings, narrow)
		out, err := r.drv.RunTurn(ctx, sid, brief)
		if err != nil {
			if ctx.Err() != nil {
				r.interrupt(sid)
				return r.finish(res, state, round, StatusCancelled, "已停止：本轮被打断。"), nil
			}
			return r.finish(res, state, round, StatusTurnFailed, "本轮没能跑完："+err.Error()), err
		}
		res.Usage.Cost += out.Usage.Cost
		res.Usage.Input += out.Usage.Input
		res.Usage.Output += out.Usage.Output
		findings = ""
		// A turn that ended anywhere other than where the model stopped asking on its
		// own ran out of room rather than out of ideas. The answer is to hand it less at
		// once, so the next brief names one task instead of the whole gap.
		narrow = ""
		if out.Reason != "" && out.Reason != core.TurnReasonClean {
			narrow = out.Reason
		}
		if r.cfg.UsageCeiling > 0 && res.Usage.Cost >= r.cfg.UsageCeiling {
			return r.finish(res, state, round, StatusBudget, fmt.Sprintf(
				"已花 %.2f，到达上限 %.2f：停下来是要人决定继续不值得。", res.Usage.Cost, r.cfg.UsageCeiling)), nil
		}
		if r.cfg.WallClock > 0 && time.Since(started) >= r.cfg.WallClock {
			return r.finish(res, state, round, StatusBudget, fmt.Sprintf(
				"跑了 %s，到达墙钟上限 %s：先停，剩下的列在下面。",
				time.Since(started).Round(time.Second), r.cfg.WallClock)), nil
		}
	}
	return r.finish(res, state, r.cfg.MaxRounds, StatusMaxRounds, fmt.Sprintf(
		"%d 轮用完，判定仍未通过。缺的是：%s", r.cfg.MaxRounds, describeGap(last))), nil
}

// finish records the stop, says it out loud, and returns the result. A quest always
// returns a result when it stops on purpose; only a failure before the first judgement
// comes back without one.
func (r *Runner) finish(res *Result, state core.QuestState, rounds int, status, msg string) *Result {
	res.Status = status
	res.Rounds = rounds
	res.Message = msg
	res.Elapsed = time.Since(state.StartedAt).Round(time.Second).String()
	state.Status = status
	if err := r.drv.SetQuest(context.Background(), res.SessionID, state); err != nil && r.log != nil {
		// The run is over and the answer does not depend on this write: losing the
		// bookkeeping is worth a log line, not a second error on top of the result.
		r.log.Warn("quest: could not save the loop state", "session", res.SessionID, "err", err)
	}
	level := "info"
	if status != StatusSatisfied {
		level = "warn"
	}
	r.notify(Notice{Round: state.Round, MaxRounds: r.cfg.MaxRounds, Level: level, Text: firstLine(msg)})
	return res
}

func (r *Runner) interrupt(sid string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.drv.Interrupt(ctx, sid); err != nil && r.log != nil {
		r.log.Warn("quest: interrupt did not land", "session", sid, "err", err)
	}
}

// describeGap says, in the words a person needs, what the judge found missing. It is the
// last thing a stopped quest should have to be.
func describeGap(v *Verdict) string {
	if v == nil {
		return "还没判定过"
	}
	var parts []string
	var red []string
	for _, c := range v.Commands {
		if c.Skipped {
			red = append(red, "`"+c.Cmd+"`（"+c.Reason+"）")
		} else if c.Exit != 0 {
			red = append(red, fmt.Sprintf("`%s` 退出 %d", c.Cmd, c.Exit))
		}
	}
	if len(red) > 0 {
		parts = append(parts, "验收命令没过："+strings.Join(red, "、"))
	}
	if len(v.Open) > 0 {
		subj := make([]string, 0, len(v.Open))
		for _, t := range v.Open {
			subj = append(subj, t.Subject)
		}
		parts = append(parts, fmt.Sprintf("台账还有 %d 项：%s", len(v.Open), strings.Join(subj, "、")))
	}
	if len(parts) == 0 {
		return "命令与台账都过了，缺的是复核的意见"
	}
	return strings.Join(parts, "；")
}

// seed puts the spec's task list into the ledger, once, on the first round.
//
// A ledger that already has rows is left alone: a resumed quest keeps what the agent was
// editing, and overwriting it would erase the only record of work that no acceptance
// command's exit code can see.
//
// BlockedBy in a spec names subjects, because a person writing a spec is writing about
// steps and ids are this program's business. So the ids are minted here, and a name that
// is not in the list — or a ring of them — is an error before a round is spent on it.
func (r *Runner) seed(ctx context.Context, sid string, spec *Spec) error {
	if len(spec.Tasks) == 0 {
		return nil
	}
	existing, err := r.drv.Tasks(ctx, sid)
	if err != nil {
		return fmt.Errorf("quest: reading the ledger before seeding: %w", err)
	}
	if len(existing) > 0 {
		return nil
	}
	ids := make(map[string]string, len(spec.Tasks))
	now := time.Now().UTC()
	tasks := make([]core.Task, 0, len(spec.Tasks))
	for _, s := range spec.Tasks {
		subject := strings.TrimSpace(s.Subject)
		task := core.Task{
			ID:          id.New("tsk"),
			SessionID:   sid,
			Subject:     subject,
			Description: strings.TrimSpace(s.Description),
			Status:      core.TaskPending,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		ids[subject] = task.ID
		tasks = append(tasks, task)
	}
	byID := make(map[string]core.Task, len(tasks))
	positions := make(map[string]int, len(tasks))
	for i, t := range tasks {
		byID[t.ID] = t
		positions[t.ID] = i
	}
	for _, s := range spec.Tasks {
		i := positions[ids[strings.TrimSpace(s.Subject)]]
		for _, blocker := range s.BlockedBy {
			bid, ok := ids[strings.TrimSpace(blocker)]
			if !ok {
				return fmt.Errorf("quest: task %q is blocked by %q, which the spec does not list", s.Subject, blocker)
			}
			if bid == tasks[i].ID {
				return fmt.Errorf("quest: task %q blocks itself", s.Subject)
			}
			tasks[i].BlockedBy = append(tasks[i].BlockedBy, bid)
		}
	}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	if ring := findRing(byID); ring != "" {
		return fmt.Errorf("quest: the task list has a cycle: %s", ring)
	}
	for _, t := range tasks {
		if err := r.drv.SeedTask(ctx, t); err != nil {
			return fmt.Errorf("quest: seeding the ledger: %w", err)
		}
	}
	r.log.Info("quest: seeded the ledger", "tasks", len(tasks), "session", sid)
	return nil
}

// findRing returns one cycle's subjects, or "". A ring in the spec is not a slow start:
// every task in it stays open forever, and a loop that cannot close its ledger spends
// every round it is given noticing.
func findRing(byID map[string]core.Task) string {
	const (
		visiting = 1
		visited  = 2
	)
	state := make(map[string]int, len(byID))
	var walk func(string, []string) string
	walk = func(cur string, path []string) string {
		switch state[cur] {
		case visiting:
			return strings.Join(append(path, byID[cur].Subject), " → ")
		case visited:
			return ""
		}
		state[cur] = visiting
		for _, b := range byID[cur].BlockedBy {
			if _, ok := byID[b]; !ok {
				continue
			}
			if ring := walk(b, append(path, byID[cur].Subject)); ring != "" {
				return ring
			}
		}
		state[cur] = visited
		return ""
	}
	for _, t := range byID {
		if state[t.ID] == 0 {
			if ring := walk(t.ID, nil); ring != "" {
				return ring
			}
		}
	}
	return ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// clipRunes cuts on characters, not bytes: a truncated Chinese sentence must not end in a
// fragment of one.
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
