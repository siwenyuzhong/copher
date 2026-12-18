package quest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
)

// These tests run the outer loop against a fake driver and a real judge whose shell is a
// script. The point they exist to hold: the loop stops only when the judge is satisfied,
// and it stops early when continuing would cost rounds for no new information.

type fakeDriver struct {
	mu sync.Mutex
	// exits is what the scripted shell returns, keyed by the round number the judge is on
	// (starting at 0). Key -1 is the standing answer for every round.
	exits     map[int]map[string]int
	round     int
	turns     int
	briefs    []string
	tasks     []core.Task
	seeds     []core.Task
	states    []core.QuestState
	interrupt int
	// reviewVerdict answers the n-th review; absent means pass.
	reviewVerdicts []string
	reviewCalls    int
	turnErr        error
	turnSleep      time.Duration
	costPerTurn    float64
	turnReason     string
}

func (d *fakeDriver) EnsureSession(context.Context, *Spec) (string, error) { return "ses_quest", nil }

func (d *fakeDriver) RunTurn(ctx context.Context, sid, brief string) (TurnOutcome, error) {
	d.mu.Lock()
	d.turns++
	d.briefs = append(d.briefs, brief)
	// The judge reads the script by round, so the turn that just ran is what makes the
	// next judgement different.
	d.round++
	err := d.turnErr
	sleep := d.turnSleep
	cost := d.costPerTurn
	reason := d.turnReason
	d.mu.Unlock()
	if sleep > 0 {
		select {
		case <-ctx.Done():
			return TurnOutcome{}, ctx.Err()
		case <-time.After(sleep):
		}
	}
	if err != nil {
		return TurnOutcome{}, err
	}
	return TurnOutcome{Text: "did the thing", Reason: reason, Usage: core.Usage{Cost: cost}}, nil
}

func (d *fakeDriver) Tasks(context.Context, string) ([]core.Task, error) { return d.tasks, nil }

func (d *fakeDriver) SeedTask(_ context.Context, t core.Task) error {
	d.seeds = append(d.seeds, t)
	d.tasks = append(d.tasks, t)
	return nil
}

func (d *fakeDriver) SetQuest(_ context.Context, _ string, st core.QuestState) error {
	d.states = append(d.states, st)
	return nil
}

func (d *fakeDriver) Review(context.Context, *Spec, string) (ReviewOutcome, error) {
	d.reviewCalls++
	verdict := "pass"
	if n := d.reviewCalls - 1; n < len(d.reviewVerdicts) {
		verdict = d.reviewVerdicts[n]
	}
	if verdict == "absent" {
		return ReviewOutcome{}, fmt.Errorf("reviewer had a bad day")
	}
	return ReviewOutcome{Verdict: verdict, Findings: "少了一个 --help"}, nil
}

func (d *fakeDriver) Interrupt(context.Context, string) error {
	d.interrupt++
	return nil
}

func newTestRunner(t *testing.T, d *fakeDriver, cfg Config) (*Runner, *Judge) {
	t.Helper()
	j := &Judge{
		OutputLimit: 1 << 20,
		Check:       func(string, []string) policy.Effect { return policy.Allow },
		Tasks:       func(context.Context, string) ([]core.Task, error) { return d.tasks, nil },
		Run: func(_ context.Context, command string, _ time.Duration) (int, string, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, key := range []int{d.round, -1} {
				if exits, ok := d.exits[key]; ok {
					if code, ok := exits[command]; ok {
						return code, "boom", nil
					}
				}
			}
			return 0, "ok", nil
		},
	}
	if d.exits == nil {
		d.exits = map[int]map[string]int{}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewRunner(d, j, cfg, log, nil), j
}

func specFor(cmds ...string) *Spec {
	s := specOf(cmds...)
	s.Path = ".copher/spec.jsonc"
	s.Goal = "做完它"
	return s
}

func TestLoopStopsWhenTheJudgeIsSatisfied(t *testing.T) {
	// Round 1 judges red, the turn runs, round 2 judges green: the loop must take two
	// rounds and no more, and it must be the judge — not the model's text — that said so.
	d := &fakeDriver{exits: map[int]map[string]int{
		0: {"go test": 1},
		1: {"go test": 0},
	}}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusSatisfied || res.Rounds != 2 {
		t.Fatalf("status=%q rounds=%d, want satisfied after 2", res.Status, res.Rounds)
	}
	if d.turns != 1 {
		t.Fatalf("turns = %d, want the one that closed the gap", d.turns)
	}
	if len(d.states) == 0 || d.states[len(d.states)-1].Status != StatusSatisfied {
		t.Fatalf("the session was left without the ending: %+v", d.states)
	}
	if !strings.Contains(d.briefs[0], "退出 1") || !strings.Contains(d.briefs[0], "boom") {
		t.Fatalf("the brief lost the failure evidence: %q", d.briefs[0])
	}
}

func TestLoopStallsInsteadOfSpendingEveryRound(t *testing.T) {
	// Two identical verdicts is the signal: nothing the loop acts on moved, and the
	// remaining rounds would be bought at full price for the same information.
	d := &fakeDriver{exits: map[int]map[string]int{-1: {"go test": 1}}}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusStalled {
		t.Fatalf("status = %q, want stalled", res.Status)
	}
	if res.Rounds > 4 {
		t.Fatalf("spent %d rounds on a project that was not moving", res.Rounds)
	}
	if !strings.Contains(res.Message, "没有任何变化") || !strings.Contains(res.Message, "go test") {
		t.Fatalf("a stall has to say what is missing: %q", res.Message)
	}
}

func TestLoopDoesNotStallOnBoundedTurnsItIsNarrowing(t *testing.T) {
	// A turn cut short by a bound (e.g. a repetition loop forced into conclude)
	// is not the same as a model spinning with no new information. The loop has a
	// narrower ask ready for the next round; it must get to use it. Counting a
	// bounded turn as a stall used to abort after two of them, before narrow ever
	// had a chance to recover the task — the user could never continue.
	d := &fakeDriver{exits: map[int]map[string]int{
		0: {"go test": 1}, 1: {"go test": 1}, 2: {"go test": 1}, 3: {"go test": 0},
	}}
	d.turnReason = core.TurnReasonConcluded + ": 输出反复陷入重复循环。"
	r, _ := newTestRunner(t, d, Config{MaxRounds: 6, StallLimit: 2})
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusSatisfied {
		t.Fatalf("status = %q, want satisfied (a bounded turn is not a stall; narrowing should recover it): %s", res.Status, res.Message)
	}
	if len(d.briefs) < 2 || !strings.Contains(d.briefs[1], "上一轮不是自己收尾的") {
		t.Fatalf("the loop never narrowed after the bounded turn: %q", d.briefs)
	}
}

func TestLoopRespectsMaxRounds(t *testing.T) {
	// Every round makes progress the judge can see, so nothing stalls: only the ceiling
	// can end this, and it must end it rather than run on.
	d := &fakeDriver{}
	var n int
	r, j := newTestRunner(t, d, Config{MaxRounds: 3, StallLimit: 2})
	j.Run = func(context.Context, string, time.Duration) (int, string, error) {
		n++
		return 1, fmt.Sprintf("attempt %d differs", n), nil
	}
	j.DiffStat = func(context.Context) (int64, error) {
		n += 100
		return int64(n), nil
	}
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusMaxRounds || res.Rounds != 3 {
		t.Fatalf("status=%q rounds=%d, want max-rounds at 3", res.Status, res.Rounds)
	}
	if d.turns != 3 {
		t.Fatalf("turns = %d, want one per round", d.turns)
	}
}

func TestLoopHonoursWallClockAndUsageCeiling(t *testing.T) {
	t.Run("wall clock", func(t *testing.T) {
		d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}, turnSleep: 5 * time.Millisecond}
		r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 99, WallClock: time.Millisecond})
		res, err := r.Run(context.Background(), specFor("go test"))
		if err != nil {
			t.Fatal(err)
		}
		// The stall limit is put out of reach on purpose: this must be the clock ending
		// the run, not the fingerprint.
		if res.Status != StatusBudget {
			t.Fatalf("status = %q, want budget from the clock", res.Status)
		}
	})
	t.Run("usage ceiling", func(t *testing.T) {
		// The first place in the program that enforces usage instead of only counting it.
		d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}, costPerTurn: 1.2}
		r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 99, UsageCeiling: 1})
		res, err := r.Run(context.Background(), specFor("go test"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusBudget {
			t.Fatalf("status = %q, want budget from the cost", res.Status)
		}
		if res.Usage.Cost < 1.2 {
			t.Fatalf("cost not carried into the result: %v", res.Usage.Cost)
		}
	})
}

func TestLoopStopsAtOnceOnAnUnapprovedCommand(t *testing.T) {
	// Trust boundary, loop side: an unread command ends the run before any turn is bought,
	// because a round cannot be judged and the rounds after it inherit that.
	d := &fakeDriver{}
	r, j := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	j.Check = func(_ string, res []string) policy.Effect {
		if strings.HasPrefix(res[0], "curl") {
			return policy.Ask
		}
		return policy.Allow
	}
	out, err := r.Run(context.Background(), specFor("go test", "curl http://untrusted"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != StatusUnapproved {
		t.Fatalf("status = %q, want unapproved", out.Status)
	}
	if d.turns != 0 {
		t.Fatalf("the loop ran %d turns on a project it could not judge", d.turns)
	}
	if len(out.Unapproved) != 1 || out.Unapproved[0] != "curl http://untrusted" {
		t.Fatalf("the stop has to carry the list to approve: %v", out.Unapproved)
	}
}

func TestLoopCancelledTakesTheTurnWithIt(t *testing.T) {
	// Cancelling a quest must not leave a model running on nobody's behalf.
	d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}, turnSleep: 200 * time.Millisecond}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 99})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	res, err := r.Run(ctx, specFor("go test"))
	if err != nil {
		t.Fatalf("a cancel is a stop, not a failure: %v", err)
	}
	if res.Status != StatusCancelled {
		t.Fatalf("status = %q, want cancelled", res.Status)
	}
	if d.interrupt == 0 {
		t.Fatal("the turn in progress was left running")
	}
}

func TestLoopSeedsTheLedgerOnceAndResolvesBlockers(t *testing.T) {
	d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 1, StallLimit: 2})
	spec := specFor("go test")
	spec.Tasks = []SeedTask{
		{Subject: "写解析器"},
		{Subject: "接 CLI", BlockedBy: []string{"写解析器"}},
	}
	if _, err := r.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if len(d.seeds) != 2 {
		t.Fatalf("seeds = %d, want both spec tasks in the ledger", len(d.seeds))
	}
	if d.seeds[1].BlockedBy[0] != d.seeds[0].ID {
		t.Fatalf("blocker named by subject was not resolved to an id: %+v", d.seeds[1])
	}
	if strings.Contains(d.briefs[0], d.seeds[1].ID) {
		t.Fatal("the brief should show subjects, not ids")
	}
	if !strings.Contains(d.briefs[0], "接 CLI") {
		t.Fatalf("the seeded ledger did not reach the brief: %q", d.briefs[0])
	}
}

func TestLoopNeverOverwritesALedgerItDidNotWrite(t *testing.T) {
	// A resumed quest: the rows there are the model's, and re-seeding would erase the only
	// record of work no command's exit code can see.
	d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}}
	d.tasks = []core.Task{{ID: "tsk_existing", Subject: "模型自己加的", Status: core.TaskDoing}}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 1, StallLimit: 2})
	spec := specFor("go test")
	spec.Tasks = []SeedTask{{Subject: "写解析器"}}
	if _, err := r.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if len(d.seeds) != 0 {
		t.Fatalf("re-seeded a ledger that already had rows: %+v", d.seeds)
	}
}

func TestLoopRejectsACycleInTheSpec(t *testing.T) {
	d := &fakeDriver{}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 3, StallLimit: 2})
	spec := specFor("go test")
	spec.Tasks = []SeedTask{
		{Subject: "a", BlockedBy: []string{"b"}},
		{Subject: "b", BlockedBy: []string{"a"}},
	}
	_, err := r.Run(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("err = %v, want the ring reported before a round is spent on it", err)
	}
	if d.turns != 0 {
		t.Fatalf("the loop ran %d turns on an unfinishable list", d.turns)
	}
}

func TestLoopRejectsABlockerTheSpecDoesNotName(t *testing.T) {
	d := &fakeDriver{}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 3, StallLimit: 2})
	spec := specFor("go test")
	spec.Tasks = []SeedTask{{Subject: "a", BlockedBy: []string{"不存在"}}}
	if _, err := r.Run(context.Background(), spec); err == nil {
		t.Fatal("a blocker pointing at nothing was accepted")
	}
}

func TestLoopRepairsOnceAfterAFailedReview(t *testing.T) {
	// The judge says done and the reviewer disagrees: the loop buys exactly one repair
	// round with the complaint in its brief, then re-asks the reviewer.
	d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}}}
	d.reviewVerdicts = []string{"fail", "pass"}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusSatisfied || res.Review != "pass" {
		t.Fatalf("status=%q review=%q, want satisfied on the second review", res.Status, res.Review)
	}
	if d.turns != 2 {
		t.Fatalf("turns = %d, want the gap round plus one repair", d.turns)
	}
	if !strings.Contains(d.briefs[1], "少了一个 --help") {
		t.Fatalf("the repair brief lost the reviewer's complaint: %q", d.briefs[1])
	}
}

func TestLoopStopsAfterTwoFailedReviews(t *testing.T) {
	d := &fakeDriver{}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	d.reviewVerdicts = []string{"fail", "fail"}
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusReviewFail {
		t.Fatalf("status = %q, want review-failed", res.Status)
	}
	if d.turns != 1 {
		t.Fatalf("turns = %d, want the single repair round between the two reviews", d.turns)
	}
	if !strings.Contains(res.Message, "少了一个 --help") {
		t.Fatalf("the reviewer's complaint must reach the human: %q", res.Message)
	}
}

func TestLoopReportsAMissingReviewWithoutInventingOne(t *testing.T) {
	// "absent" is what the reviewer returning nothing becomes. The run still ends
	// satisfied on the commands, but says out loud that the second opinion is missing.
	d := &fakeDriver{}
	r, _ := newTestRunner(t, d, Config{MaxRounds: 12, StallLimit: 2})
	d.reviewVerdicts = []string{"absent"}
	res, err := r.Run(context.Background(), specFor("go test"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusSatisfied || res.Review != "absent" {
		t.Fatalf("status=%q review=%q", res.Status, res.Review)
	}
	if !strings.Contains(res.Message, "复核没跑成") {
		t.Fatalf("the result must not read as fully reviewed: %q", res.Message)
	}
}

func TestLoopNarrowsTheAskAfterABoundedTurn(t *testing.T) {
	d := &fakeDriver{exits: map[int]map[string]int{0: {"go test": 1}, 1: {"go test": 1}, 2: {"go test": 0}}}
	d.turnReason = "step-limit"
	r, _ := newTestRunner(t, d, Config{MaxRounds: 4, StallLimit: 99})
	spec := specFor("go test")
	spec.Tasks = []SeedTask{{Subject: "写解析器"}, {Subject: "接 CLI"}}
	if _, err := r.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.briefs[1], "上一轮不是自己收尾的") || !strings.Contains(d.briefs[1], "写解析器") {
		t.Fatalf("the second brief should name one task: %q", d.briefs[1])
	}
	if strings.Contains(d.briefs[0], "上一轮不是自己收尾的") {
		t.Fatal("the first brief cannot refer to a previous turn")
	}
}
