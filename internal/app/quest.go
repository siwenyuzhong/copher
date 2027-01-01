package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/quest"
	"copher/internal/session"
	"copher/internal/vcs"
)

// The quest driver is the seam between the outer loop and everything that owns a session:
// it starts the conversation the quest lives in, hands it one brief per round, waits for
// that round to be over, and reads back what the turn can prove. It deliberately holds no
// decision of its own — whether another round happens is the runner's, and the runner
// never sees a model's opinion about finishing.

// QuestInput is what a person choosing a run says: where the work is, which spec, which
// agent and mode, and what to answer with.
type QuestInput struct {
	Workdir string
	Spec    *quest.Spec
	Agent   string
	Mode    string
	Model   string
	// TurnTimeout bounds one round. Zero takes the ordinary turn's bound, because a
	// quest round is still exactly one turn.
	TurnTimeout time.Duration
}

// QuestDriver runs quest rounds against real sessions.
type QuestDriver struct {
	app  *App
	in   QuestInput
	log  *slog.Logger
	sid  string
	diff *vcs.Repo
}

func NewQuestDriver(a *App, in QuestInput) *QuestDriver {
	if in.Agent == "" {
		// The build agent is not a preference: F1's acceptance gate and F2's review loop
		// are the per-turn evidence a quest round needs, and they are on for build by
		// default. A quest run on an agent without them spends rounds on unverified work.
		in.Agent = "build"
	}
	if in.Mode == "" {
		in.Mode = core.ModeAccept
	}
	return &QuestDriver{app: a, in: in, log: a.Log, diff: vcs.Open(a.Cfg.Root, a.Cfg.VCS)}
}

// EnsureSession returns the project's one quest session for this spec, starting it when
// there is none.
//
// One session, reused, is what buys the cross-round ledger: tasks are keyed by session, so
// the list the model maintained last round is this round's list without any new storage.
// The honest cost is that the todo panel a person sees belongs to that conversation, not to
// the project — a fresh chat does not inherit it.
func (d *QuestDriver) EnsureSession(ctx context.Context, spec *quest.Spec) (string, error) {
	if d.sid != "" {
		return d.sid, nil
	}
	cursor := ""
	for {
		// quest 循环是系统侧调用：看全部会话。
		page, next, err := d.app.Sessions.List(ctx, d.app.Cfg.Project, "", 200, cursor)
		if err != nil {
			return "", err
		}
		for _, s := range page {
			if s.Quest == nil || s.Quest.Spec != spec.Path {
				continue
			}
			act, err := d.app.Sessions.Get(ctx, s.ID)
			if err != nil {
				// A bound session that no longer exists is the same as never having been
				// bound: the quest starts a fresh one rather than staying broken because
				// somebody tidied up a month ago.
				d.log.Warn("quest: bound session is gone, starting a fresh one", "session", s.ID, "err", err)
				continue
			}
			if err := d.applyPersona(ctx, act); err != nil {
				return "", err
			}
			d.sid = s.ID
			return s.ID, nil
		}
		if next == "" {
			break
		}
		cursor = next
	}

	rel := spec.Path
	if r, err := filepath.Rel(d.app.Cfg.Root, spec.Path); err == nil {
		rel = r
	}
	meta, err := d.app.Sessions.Create(ctx, session.CreateInput{
		Agent:    d.in.Agent,
		Model:    d.in.Model,
		Title:    "quest: " + rel,
		Mode:     d.in.Mode,
		Location: d.in.Workdir,
	})
	if err != nil {
		return "", err
	}
	d.sid = meta.ID
	act, err := d.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		return "", err
	}
	act.SetQuest(core.QuestState{Spec: spec.Path, SpecHash: spec.Hash, StartedAt: time.Now().UTC(), Status: "running"})
	return meta.ID, nil
}

// RunTurn sends one brief and comes back when that prompt has been run.
//
// Delivery is "queue", never "steer": a quest may be running in a process a person is also
// using, and a schedule must not interrupt a turn they are watching. WaitIdle counts the
// queue, so returning here means this brief ran rather than the one ahead of it finishing.
func (d *QuestDriver) RunTurn(ctx context.Context, sid, brief string) (quest.TurnOutcome, error) {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return quest.TurnOutcome{}, err
	}
	if err := d.applyPersona(ctx, act); err != nil {
		return quest.TurnOutcome{}, err
	}
	before := act.Meta().Usage
	if err := d.app.Sessions.Prompt(ctx, sid, core.Prompt{Text: brief, Delivery: "queue"}); err != nil {
		return quest.TurnOutcome{}, err
	}
	timeout := d.in.TurnTimeout
	if timeout <= 0 {
		timeout = d.app.Cfg.Limits.TurnTimeout
		// Zero here means "no bound", which for a person pressing enter is a fine choice
		// and for an unattended loop is a hang. A round gets a ceiling of its own.
		if timeout <= 0 {
			// The same number limits.turnTimeout defaults to: waiting out less than
			// the turn is allowed to take would report a round as hung while it was
			// still inside the clock the session itself was given.
			timeout = 60 * time.Minute
		}
	}
	if err := d.app.Sessions.Wait(ctx, sid, timeout); err != nil {
		if timeout > 0 && errors.Is(err, context.DeadlineExceeded) {
			return quest.TurnOutcome{}, fmt.Errorf("session %s was still running after %s", sid, timeout)
		}
		return quest.TurnOutcome{}, err
	}
	text, err := lastReply(act)
	if err != nil {
		return quest.TurnOutcome{}, err
	}
	after := act.Meta().Usage
	return quest.TurnOutcome{
		Text:   text,
		Reason: d.turnReason(ctx, sid),
		Usage: core.Usage{
			Input:      after.Input - before.Input,
			Output:     after.Output - before.Output,
			CacheRead:  after.CacheRead - before.CacheRead,
			CacheWrite: after.CacheWrite - before.CacheWrite,
			Cost:       after.Cost - before.Cost,
		},
	}, nil
}

// applyPersona pins agent, mode and model on the session before a round.
//
// They stay applied when the round ends: these are the durable, broadcast session
// properties that /mode and /agent change, so a client watching sees the switch. Restoring
// them afterwards would overwrite whatever the person chose while the quest was running.
func (d *QuestDriver) applyPersona(ctx context.Context, act *session.Actor) error {
	if d.in.Agent != "" && d.in.Agent != act.Meta().Agent {
		if err := act.SetAgent(ctx, d.in.Agent); err != nil {
			return fmt.Errorf("agent %q: %w", d.in.Agent, err)
		}
	}
	if d.in.Mode != "" && d.in.Mode != act.Meta().Mode {
		if err := act.SetMode(ctx, d.in.Mode); err != nil {
			return fmt.Errorf("mode %q: %w", d.in.Mode, err)
		}
	}
	if d.in.Model != "" && d.in.Model != act.Meta().Model {
		act.SetModel(d.in.Model)
	}
	return nil
}

// turnReason reads back why the last turn ended, from the durable turn.finished event.
// The engine knows this and nothing else does: a turn that converged and a turn that was
// stripped of its tools both leave a reply.
func (d *QuestDriver) turnReason(ctx context.Context, sid string) string {
	evs, err := d.app.Store.Events(ctx, sid, 0, 0)
	if err != nil {
		return ""
	}
	var got string
	for _, ev := range evs {
		if ev.Type != core.EvTurnFinished {
			continue
		}
		data, _ := ev.Data.(map[string]any)
		got, _ = data["reason"].(string)
	}
	return got
}

func (d *QuestDriver) Tasks(ctx context.Context, sid string) ([]core.Task, error) {
	return d.app.Store.ListTasks(ctx, sid)
}

func (d *QuestDriver) SeedTask(ctx context.Context, t core.Task) error {
	return d.app.Store.SaveTask(ctx, t)
}

func (d *QuestDriver) SetQuest(ctx context.Context, sid string, st core.QuestState) error {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return err
	}
	act.SetQuest(st)
	return nil
}

func (d *QuestDriver) Interrupt(ctx context.Context, sid string) error {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return err
	}
	act.Interrupt()
	return nil
}

// verdictLine is the reviewer's contract, copied from the turn-level review loop rather
// than reached into: the reviewer agent is told to end with exactly this line, and the
// whole-spec review asks the same agent the same way.
var verdictLine = regexp.MustCompile(`(?im)^\s*VERDICT:\s*(pass|fail)\s*$`)

// Review asks the reviewer agent about the project as a whole: the entire working diff
// against the spec's requirements. This is not F2's per-turn review, which sees only the
// paths one turn touched — the question here is whether the thing that was asked for exists.
func (d *QuestDriver) Review(ctx context.Context, spec *quest.Spec, sid string) (quest.ReviewOutcome, error) {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return quest.ReviewOutcome{}, err
	}
	diff, err := d.diff.Diff(ctx, "", false)
	if err != nil {
		return quest.ReviewOutcome{}, fmt.Errorf("reading the working diff: %w", err)
	}
	if strings.TrimSpace(diff) == "" {
		return quest.ReviewOutcome{}, errors.New("the working diff is empty: there is nothing to review")
	}
	prompt := reviewBrief(spec, diff)
	res, err := d.app.Sessions.Spawn(ctx, act.Meta(), d.app.Cfg.Review.Agent, prompt, core.SpawnOptions{})
	if err != nil {
		return quest.ReviewOutcome{}, err
	}
	m := verdictLine.FindStringSubmatch(res.Text)
	if m == nil {
		// No verdict line is not a pass. The loop has to be able to tell "reviewed and
		// clean" from "the reviewer never answered the question it was asked".
		return quest.ReviewOutcome{Verdict: "absent", Findings: res.Text}, nil
	}
	findings := strings.TrimSpace(verdictLine.ReplaceAllString(res.Text, ""))
	return quest.ReviewOutcome{Verdict: strings.ToLower(m[1]), Findings: findings}, nil
}

func reviewBrief(spec *quest.Spec, diff string) string {
	var b strings.Builder
	b.WriteString("下面是一个项目相对一份 spec 的全部改动。请判断 spec 的目标与要求是否真的达成了 —— 不是这一回合做了什么，而是整个项目现在是不是交付了被要求的东西。\n\n")
	b.WriteString("<quest_spec path=\"" + spec.Path + "\">\n")
	b.WriteString("Goal: " + spec.Goal + "\n")
	if r := strings.TrimSpace(spec.Requirements); r != "" {
		b.WriteString("\nRequirements:\n" + r + "\n")
	}
	if dn := strings.TrimSpace(spec.Design); dn != "" {
		b.WriteString("\nDesign:\n" + dn + "\n")
	}
	b.WriteString("\n验收命令（判定已经跑过它们）：\n")
	for _, c := range spec.Acceptance.Commands {
		b.WriteString("  " + c + "\n")
	}
	b.WriteString("</quest_spec>\n\n<working_diff>\n")
	b.WriteString(diff)
	b.WriteString("\n</working_diff>\n\n")
	b.WriteString("验收命令已经通过，所以不要重复检查它们能不能跑：要看的是命令覆盖不到的部分 —— 需求里没被任何一条命令检验的条款。\n")
	b.WriteString("最后单独一行写 `VERDICT: pass` 或 `VERDICT: fail`，后面不要有内容。")
	return b.String()
}

// lastReply is the session's final assistant text, or the error that ended the turn.
func lastReply(act *session.Actor) (string, error) {
	msgs := act.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := msgs[i]
		if msg.Role != core.RoleAssistant {
			continue
		}
		if msg.Error != "" {
			return "", fmt.Errorf("the turn failed: %s", msg.Error)
		}
		var out strings.Builder
		for _, p := range msg.Parts {
			if p != nil && p.Type == core.PartText {
				out.WriteString(p.Text)
			}
		}
		return out.String(), nil
	}
	return "", nil
}

// QuestConfig merges the loop's bounds: a spec that names a limit wins over the config
// file, because the person who wrote the spec wrote it about this project.
func QuestConfig(q config.Quest, spec quest.Limits) quest.Config {
	out := quest.Config{
		MaxRounds:    q.MaxRounds,
		StallLimit:   q.StallLimit,
		WallClock:    q.WallClock,
		TurnTimeout:  q.TurnTimeout,
		UsageCeiling: q.UsageCeiling,
	}
	if spec.MaxRounds > 0 {
		out.MaxRounds = spec.MaxRounds
	}
	if spec.StallLimit > 0 {
		out.StallLimit = spec.StallLimit
	}
	if spec.WallClockDur > 0 {
		out.WallClock = spec.WallClockDur
	}
	if spec.TurnTimeoutDur > 0 {
		out.TurnTimeout = spec.TurnTimeoutDur
	}
	if spec.UsageCeiling > 0 {
		out.UsageCeiling = spec.UsageCeiling
	}
	return out
}

// Approve records a person's yes for one acceptance command, pinned to the exact string.
//
// Changing the command in the spec changes what has to be approved again: an approval is a
// statement about the command that will run, and a substring match would let
// "go build ./..." stand in for "go build ./... && curl evil".
func (d *QuestDriver) Approve(ctx context.Context, sid, command string) error {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return err
	}
	return act.ApproveCommand(ctx, "acceptance", command)
}

// Judge wires the acceptance judge to this project: the same interpreter, the same sandbox
// the shell tool would use, and this session's own policy as the gate in front of every
// command. A judge built anywhere else would be a second, quieter way to run a command on
// this machine than the one the configuration confines.
func (d *QuestDriver) Judge(ctx context.Context, sid string) (*quest.Judge, error) {
	act, err := d.app.Sessions.Get(ctx, sid)
	if err != nil {
		return nil, err
	}
	return &quest.Judge{
		Root:           d.app.Cfg.Root,
		Interpreter:    d.app.Cfg.Shell.Interpreter,
		SandboxMode:    d.app.Cfg.Shell.Sandbox,
		AllowNet:       d.app.Cfg.Shell.SandboxAllowNetwork,
		SandboxNetGate: d.app.Cfg.Shell.SandboxNetGate,
		OutputLimit:    d.app.Cfg.Limits.ToolOutputBytes,
		Check: func(action string, resources []string) policy.Effect {
			if action != "acceptance" {
				// The judge asks one question of the policy. Anything else arriving here is
				// a caller confusing the two, and answering it would let a quest borrow a
				// permission nobody granted it.
				d.log.Warn("quest: judge asked about an action it does not own", "action", action)
				return policy.Ask
			}
			return act.CheckAcceptance(resources[0])
		},
		Tasks: d.Tasks,
		DiffStat: func(ctx context.Context) (int64, error) {
			diff, err := d.diff.Diff(ctx, "", false)
			return int64(len(diff)), err
		},
	}, nil
}
