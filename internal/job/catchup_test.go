package job

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/store"
)

// The four catch-up policies, told apart by the one thing that makes them differ: a
// schedule that was due while nothing was running to fire it. A ten-minute pattern
// planned at 09:00 and next consulted at 09:51 has five minutes it could claim to
// have missed, and each policy answers that backlog in a different way.

// caughtUp stores a job whose planned minute is already behind the clock, which is
// the whole situation a policy is about: Create cannot produce it, because a create
// always computes a future minute.
func caughtUp(t *testing.T, st *fakeStore, cron, policy string, maxMissed int, planned time.Time) core.Job {
	t.Helper()
	j := core.Job{
		ID:        "job_" + strings.ReplaceAll(cron, " ", "_"),
		Cron:      cron,
		Prompt:    "standup",
		Enabled:   true,
		NextRun:   planned.UTC(),
		CreatedAt: planned.UTC(),
		CatchUp:   policy,
		MaxMissed: maxMissed,
	}
	if err := st.SaveJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

func stored(t *testing.T, st *fakeStore, id string) core.Job {
	t.Helper()
	j, ok := st.get(id)
	if !ok {
		t.Fatalf("job %s is gone", id)
	}
	return j
}

func TestCollapseDropsTheMinutesASleepMissed(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{out: "done"}
	s := newScheduler(st, run)
	j := caughtUp(t, st, "*/10 * * * *", CatchUpCollapse, 0, morning)

	tickAt(s, ctx, morning.Add(47*time.Minute))
	settle(s)

	got := stored(t, st, j.ID)
	if want := morning.Add(50 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("collapse resumes from the end of the run: next = %s, want %s", got.NextRun, want)
	}
	// The arrears are real — five minutes went by — and collapse is the policy that
	// says so silently, because a prompt that outlived its own minute would otherwise
	// start reporting its own execution time as a missed schedule.
	if got.LastResult != "done" {
		t.Fatalf("collapse left a note: %q", got.LastResult)
	}
	if n := len(run.ranIDs()); n != 1 {
		t.Fatalf("collapse replayed %d times", n)
	}
}

func TestLastRunsTheMostRecentMissedMinute(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{}
	s := newScheduler(st, run)
	j := caughtUp(t, st, "*/10 * * * *", CatchUpLast, 0, morning)

	// Woken at 09:47: the 09:00 firing runs now, late, and the backlog it can see is
	// 09:10 through 09:40. "last" answers that by putting the most recent of them
	// next, which is already in the past and so fires on the very next tick.
	tickAt(s, ctx, morning.Add(47*time.Minute))
	settle(s)
	got := stored(t, st, j.ID)
	if want := morning.Add(40 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("last = %s, want the most recent missed minute %s", got.NextRun, want)
	}

	// The catch-up firing is not itself behind: nothing between 09:40 and the moment
	// it ended had a minute to claim, so the schedule is back on the grid.
	tickAt(s, ctx, morning.Add(48*time.Minute))
	settle(s)
	got = stored(t, st, j.ID)
	if want := morning.Add(50 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("after one catch-up the grid resumed at %s, want %s", got.NextRun, want)
	}
	if n := len(run.ranIDs()); n != 2 {
		t.Fatalf("last replayed %d firings, want the one arrears plus its catch-up", n)
	}
}

func TestAllReplaysTheBacklogOldestFirst(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{}
	s := newScheduler(st, run)
	j := caughtUp(t, st, "*/10 * * * *", CatchUpAll, 0, morning)

	// A run that took half an hour leaves two minutes behind it. The budget is the
	// package default of three, so both are replayed rather than collapsed.
	tickAt(s, ctx, morning.Add(20*time.Minute))
	settle(s)
	if got := stored(t, st, j.ID); !got.NextRun.Equal(morning.Add(10 * time.Minute)) {
		t.Fatalf("all should resume at the oldest missed minute, got %s", got.NextRun)
	}
	tickAt(s, ctx, morning.Add(21*time.Minute))
	settle(s)
	if got := stored(t, st, j.ID); !got.NextRun.Equal(morning.Add(20 * time.Minute)) {
		t.Fatalf("the second replay should be the next missed minute, got %s", got.NextRun)
	}
	tickAt(s, ctx, morning.Add(22*time.Minute))
	settle(s)
	got := stored(t, st, j.ID)
	if want := morning.Add(30 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("an empty backlog returns to the grid at %s, got %s", want, got.NextRun)
	}
	if n := len(run.ranIDs()); n != 3 {
		t.Fatalf("all ran %d firings, want the late one plus two replays", n)
	}
	if got.LastResult != "ok" {
		t.Fatalf("a replay within budget left a note: %q", got.LastResult)
	}
}

func TestAllStopsAtTheBudgetAndSaysWhatItDropped(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{}
	s := newScheduler(st, run)
	// A backlog of five against a budget of two: replaying them one by one would be
	// five prompts arriving after the fact, so the policy takes the last and reports
	// the rest out loud.
	j := caughtUp(t, st, "*/10 * * * *", CatchUpAll, 2, morning)

	tickAt(s, ctx, morning.Add(51*time.Minute))
	settle(s)
	got := stored(t, st, j.ID)
	if want := morning.Add(50 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("past the budget the last missed minute should run, got %s", got.NextRun)
	}
	if !strings.Contains(got.LastResult, "missed 5, running the last one") {
		t.Fatalf("the swallowed backlog was not recorded: %q", got.LastResult)
	}
	if n := len(run.ranIDs()); n != 1 {
		t.Fatalf("the budget fired %d times, want the one late run", n)
	}
}

func TestNoneRefusesAFiringThatArrivedLate(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{out: "should not have run"}
	s := newScheduler(st, run)
	j := caughtUp(t, st, "*/10 * * * *", CatchUpNone, 0, morning)

	tickAt(s, ctx, morning.Add(47*time.Minute))
	settle(s)

	if n := len(run.ranIDs()); n != 0 {
		t.Fatalf("none ran the prompt anyway: %v", run.ranIDs())
	}
	got := stored(t, st, j.ID)
	if !strings.HasPrefix(got.LastResult, "skipped: fired too late, 47m") {
		t.Fatalf("the skip was not reported as one: %q", got.LastResult)
	}
	if want := morning.Add(50 * time.Minute); !got.NextRun.Equal(want) {
		t.Fatalf("a skipped minute still advances the schedule to %s, got %s", want, got.NextRun)
	}
	if !got.LeaseUntil.IsZero() || got.LeaseOwner != "" {
		t.Fatalf("a skip that wrote its outcome left a claim behind: %+v", got)
	}
	if !got.LastRun.IsZero() {
		t.Fatalf("last_run says when it ran, and it did not: %s", got.LastRun)
	}
}

func TestNoneStillRunsInsideOneTick(t *testing.T) {
	ctx := context.Background()
	st, run := newFakeStore(), &fakeRunner{}
	s := newScheduler(st, run)
	j := caughtUp(t, st, "*/10 * * * *", CatchUpNone, 0, morning)

	// The grace is one scheduler interval: a tick that lands three seconds after the
	// minute is ordinary jitter, and a deadline schedule that skipped on jitter would
	// skip constantly.
	tickAt(s, ctx, morning.Add(3*time.Second))
	settle(s)
	if n := len(run.ranIDs()); n != 1 {
		t.Fatalf("a firing inside one tick of its minute was skipped: %v", run.ranIDs())
	}
	if got := stored(t, st, j.ID); strings.HasPrefix(got.LastResult, "skipped") {
		t.Fatalf("an on-time firing reported itself as skipped: %q", got.LastResult)
	}
}

func TestPolicyFallsBackToWhatTheOperatorConfigured(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{})
	s.SetCatchUpPolicy(CatchUpLast)
	j := caughtUp(t, st, "*/10 * * * *", "", 0, morning)

	tickAt(s, ctx, morning.Add(47*time.Minute))
	settle(s)
	if got := stored(t, st, j.ID); !got.NextRun.Equal(morning.Add(40 * time.Minute)) {
		t.Fatalf("a job with no policy of its own ignored jobs.catchUpDefault: next = %s", got.NextRun)
	}

	// A stored value this build does not recognise degrades to the default rather
	// than to a guess: every policy here is a deliberate choice about owed work.
	if got := s.policy(core.Job{CatchUp: "whatever-a-newer-build-named"}); got != CatchUpLast {
		t.Fatalf("an unknown policy resolved to %q", got)
	}
	// A configured policy nobody recognises is not obeyed — the setter ignores it, so
	// a scheduler that was never given a valid one still means the default.
	bare := newScheduler(newFakeStore(), &fakeRunner{})
	bare.SetCatchUpPolicy("not a policy")
	if got := bare.policy(core.Job{}); got != DefaultCatchUp {
		t.Fatalf("an unknown configured policy was obeyed: %q", got)
	}
	if s.missedBudget(core.Job{}) != DefaultMaxMissed {
		t.Fatalf("the default missed-firing budget is %d", s.missedBudget(core.Job{}))
	}
	if s.missedBudget(core.Job{MaxMissed: 7}) != 7 {
		t.Fatal("a job's own budget was ignored")
	}
}

func TestACreateOrEditRejectsAnUnknownPolicy(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{})

	if _, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "x", CatchUp: "collape"}, morning); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("a typo'd policy was stored: %v", err)
	}
	if _, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "x", MaxMissed: -1}, morning); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("a negative budget was stored: %v", err)
	}
	j, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "x", CatchUp: CatchUpAll, MaxMissed: 4}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if j.CatchUp != CatchUpAll || j.MaxMissed != 4 {
		t.Fatalf("the policy did not survive creation: %+v", j)
	}
	// The edit is a separate write from changing the schedule, and it must not move
	// the next firing: what a late tick owes is not when the next one is.
	before := j.NextRun
	off, err := s.SetCatchUp(ctx, j.ID, CatchUpCollapse, 0)
	if err != nil {
		t.Fatal(err)
	}
	if off.CatchUp != CatchUpCollapse || off.MaxMissed != 0 || !off.NextRun.Equal(before) {
		t.Fatalf("setting the policy rewrote the schedule: %+v", off)
	}
	if _, err := s.SetCatchUp(ctx, j.ID, "nonsense", 0); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("an unknown policy was accepted: %v", err)
	}
	if _, err := s.SetCatchUp(ctx, "job_missing", CatchUpAll, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an unknown id answered %v, want not found", err)
	}
}

func TestBacklogCountsOnlyTheMinutesThatCameAndWent(t *testing.T) {
	sched, err := ParseCron("*/10 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	// A run that ended before the next matching minute has no arrears at all, and the
	// planned minute itself is not arrears: it is the one that just ran.
	first, last, n, trunc := backlog(sched, morning, morning.Add(9*time.Minute))
	if n != 0 || trunc {
		t.Fatalf("a short window counted %d missed firings", n)
	}
	if !first.IsZero() || !last.IsZero() {
		t.Fatalf("an empty backlog invented occurrences: %s, %s", first, last)
	}
	first, last, n, _ = backlog(sched, morning, morning.Add(51*time.Minute))
	if n != 5 || !first.Equal(morning.Add(10*time.Minute)) || !last.Equal(morning.Add(50*time.Minute)) {
		t.Fatalf("a 51 minute window counted %d from %s to %s", n, first, last)
	}
	// The far end is inclusive down to the minute: a run that finished at exactly
	// 09:50:59 was still owed the 09:50 firing.
	if _, _, n, _ := backlog(sched, morning, morning.Add(50*time.Minute)); n != 5 {
		t.Fatalf("the minute a run ended inside was not counted: %d", n)
	}
	if _, _, n, _ := backlog(sched, morning, morning.Add(59*time.Second)); n != 0 {
		t.Fatalf("the first missed minute is a minute after the planned one: %d", n)
	}

	if got := lateNote(3, false); got != "; missed 3" {
		t.Fatalf("lateNote = %q", got)
	}
	if got := lateNote(maxBacklogWalk, true); !strings.Contains(got, "more than") {
		t.Fatalf("a truncated walk reported an exact count: %q", got)
	}
	for d, want := range map[time.Duration]string{
		45 * time.Second:               "45s",
		7*time.Minute + 30*time.Second: "7m0s",
		2*time.Hour + 5*time.Minute:    "2h5m",
		2 * time.Hour:                  "2h",
	} {
		if got := humanizeSpan(d); got != want {
			t.Fatalf("humanizeSpan(%s) = %q, want %q", d, got, want)
		}
	}
}
