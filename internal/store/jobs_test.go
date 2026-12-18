package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
)

func newJob(id, project, cron, prompt string, next time.Time) core.Job {
	// The columns hold whole seconds, which is below the granularity a minute-based
	// schedule can ask for. Truncating here keeps a round trip comparable.
	return core.Job{
		ID: id, ProjectID: project, Cron: cron, Prompt: prompt,
		Enabled: true, NextRun: next.UTC().Truncate(time.Second), CreatedAt: time.Now().UTC(),
	}
}

func TestSaveJobUpsertsAndReadsBack(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	next := time.Now().Add(time.Hour).Truncate(time.Minute)

	j := newJob("job_1", "prj_a", "0 9 * * *", "summarize the day", next)
	j.SessionID = "ses_1"
	j.Mode = "plan"
	j.Workdir = "/tmp/where"
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, "job_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Cron != j.Cron || got.Prompt != j.Prompt || got.SessionID != "ses_1" ||
		got.Mode != "plan" || got.Workdir != "/tmp/where" || !got.Enabled ||
		!got.NextRun.Equal(j.NextRun.UTC()) {
		t.Fatalf("round trip lost something: %+v", got)
	}

	// An update by the same id replaces the schedule rather than adding a second one,
	// and keeps the original created_at: the upsert sets the columns a caller can change.
	first := got.CreatedAt
	j.Prompt = "summarize the week"
	j.Enabled = false
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListJobs(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want one job after an upsert, got %d", len(list))
	}
	if list[0].Prompt != "summarize the week" || list[0].Enabled {
		t.Fatalf("update did not land: %+v", list[0])
	}
	if !list[0].CreatedAt.Equal(first) {
		t.Fatalf("created_at moved: %v then %v", first, list[0].CreatedAt)
	}
}

func TestSaveJobRefusesAnIncompleteRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveJob(ctx, core.Job{Prompt: "no schedule"}); err == nil {
		t.Fatal("a job without an id stored anyway")
	}
	if err := st.SaveJob(ctx, core.Job{ID: "job_x", Prompt: "p"}); err == nil {
		t.Fatal("a job without a cron stored anyway")
	}
	if err := st.SaveJob(ctx, core.Job{ID: "job_x", Cron: "* * * * *"}); err == nil {
		t.Fatal("a job without a prompt stored anyway")
	}
}

func TestGetJobUnknownID(t *testing.T) {
	st := openTestStore(t)
	if _, err := st.GetJob(context.Background(), "job_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestListJobsScopesByTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, j := range []core.Job{
		newJob("job_b", "prj_b", "0 * * * *", "b", now.Add(time.Hour)),
		newJob("job_a", "prj_a", "0 * * * *", "a", now.Add(time.Minute)),
		newJob("job_c", "prj_a", "0 * * * *", "c", now.Add(2*time.Hour)),
	} {
		if err := st.SaveJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := st.ListJobs(ctx, "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 || mine[0].ID != "job_a" || mine[1].ID != "job_c" {
		t.Fatalf("want prj_a's two jobs soonest first, got %+v", mine)
	}
	// The empty project is what the scheduler asks for: a firing is work, and a runner
	// that only saw its own tenant would leave other tenants' schedules unfired.
	all, err := st.ListJobs(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("want every tenant's jobs, got %d", len(all))
	}
}

func TestClaimJobsLeasesOnlyWhatIsDue(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	due := newJob("job_due", "", "*/5 * * * *", "run", now.Add(-3*time.Minute))
	future := newJob("job_later", "", "*/5 * * * *", "wait", now.Add(time.Hour))
	off := newJob("job_off", "", "*/5 * * * *", "disabled", now.Add(-4*time.Minute))
	off.Enabled = false
	held := newJob("job_held", "", "*/5 * * * *", "another runner", now.Add(-2*time.Minute))
	held.LeaseOwner = "other"
	held.LeaseUntil = now.Add(10 * time.Minute)
	expired := newJob("job_stale", "", "*/5 * * * *", "abandoned", now.Add(-1*time.Minute))
	expired.LeaseOwner = "gone"
	expired.LeaseUntil = now.Add(-time.Minute)
	for _, j := range []core.Job{due, future, off, held, expired} {
		if err := st.SaveJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	claimed, err := st.ClaimJobs(ctx, "me", now, time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("want the due job and the abandoned one, got %d: %+v", len(claimed), ids(claimed))
	}
	if claimed[0].ID != "job_due" || claimed[1].ID != "job_stale" {
		t.Fatalf("wrong jobs claimed: %+v", ids(claimed))
	}
	if claimed[0].LeaseOwner != "me" || !claimed[0].LeaseUntil.After(now) {
		t.Fatalf("the claim was not recorded: %+v", claimed[0])
	}
	// A claim says nothing about when the job next fires: the scheduler advances that
	// once the run is over, and the lease is what keeps the next tick out of it.
	if !claimed[0].NextRun.Equal(due.NextRun) {
		t.Fatalf("the claim moved next_run: %v then %v", due.NextRun, claimed[0].NextRun)
	}

	again, err := st.ClaimJobs(ctx, "me", now.Add(time.Second), time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("a leased job was claimed twice: %+v", ids(again))
	}

	// Once the leases expire the schedule is fair game again, which is what a runner
	// that died mid-firing is supposed to cost: one re-firing, not a lost job. The
	// disabled job stays out, and the one that was not due yet has arrived.
	later, err := st.ClaimJobs(ctx, "someone", now.Add(2*time.Hour), time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"job_due", "job_held", "job_stale", "job_later"}; !equalIDs(ids(later), want) {
		t.Fatalf("want %v after the leases expired, got %v", want, ids(later))
	}
}

func TestClaimJobsLimit(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		j := newJob(string(rune('a'+i))+"_job", "", "* * * * *", "many", now.Add(-time.Duration(i)*time.Minute))
		if err := st.SaveJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := st.ClaimJobs(ctx, "me", now, time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("want two of five due, got %d", len(claimed))
	}
	if none, err := st.ClaimJobs(ctx, "me", now, time.Hour, 0); err != nil || len(none) != 0 {
		t.Fatalf("a limit of zero must do no work, got %d %v", len(none), err)
	}
}

// A released claim must be owner-guarded and schedule-preserving: handing back a
// lease clears only the lease columns, leaves next_run exactly where it was, and
// cannot clobber a fresh claim another runner took in the meantime.
func TestReleaseJobGivesBackTheClaim(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	j := newJob("job_rel", "", "* * * * *", "release me", now.Add(-time.Minute))
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimJobs(ctx, "me", now, time.Hour, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %d %v", len(claimed), err)
	}

	// A release from the wrong owner changes nothing: the holder keeps its claim.
	if err := st.ReleaseJob(ctx, j.ID, "someone-else"); err != nil {
		t.Fatal(err)
	}
	held, err := st.GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held.LeaseOwner != "me" || held.LeaseUntil.IsZero() {
		t.Fatalf("a release by a non-owner clobbered the claim: %+v", held)
	}

	// The owner gets it back: lease cleared, next_run untouched so the firing
	// still happens. An empty owner is a no-op, not a blanket clear.
	if err := st.ReleaseJob(ctx, j.ID, "me"); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseJob(ctx, j.ID, ""); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LeaseOwner != "" || !got.LeaseUntil.IsZero() {
		t.Fatalf("the owner's release did not clear the lease: %+v", got)
	}
	if !got.NextRun.Equal(j.NextRun) {
		t.Fatalf("release moved the schedule: %v vs %v", got.NextRun, j.NextRun)
	}

	// With the claim handed back, the same minute is due and claimable at once —
	// no waiting for the old lease to expire.
	re, err := st.ClaimJobs(ctx, "fresh", now, time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(re) != 1 || re[0].ID != j.ID {
		t.Fatalf("a released job was not immediately claimable: %+v", ids(re))
	}
}

func TestDeleteJob(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	j := newJob("job_gone", "", "0 * * * *", "delete me", time.Now())
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteJob(ctx, "job_gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetJob(ctx, "job_gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want it gone, got %v", err)
	}
	if err := st.DeleteJob(ctx, "job_gone"); err != nil {
		t.Fatalf("deleting what is already gone should be quiet, got %v", err)
	}
}

// TestFinishJobWritesOnlyTheOutcome is the store half of the "I switched it off
// and it came back on" fix: the outcome of a firing updates the columns the run
// owns and nothing a user may have changed while the prompt was working.
func TestFinishJobWritesOnlyTheOutcome(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	j := newJob("job_finish", "", "0 9 * * *", "long prompt", base)
	j.LeaseOwner = "host-123"
	j.LeaseUntil = base.Add(time.Minute)
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}

	runEnd := base.Add(2 * time.Minute)
	next := runEnd.Add(24 * time.Hour)
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_finish", Cron: "0 9 * * *",
		LastRun: &runEnd, LastResult: "ok", NextRun: &next, SessionID: "ses_bound",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, "job_finish")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Prompt != "long prompt" || got.Cron != "0 9 * * *" {
		t.Fatalf("the outcome rewrote configuration: %+v", got)
	}
	if !got.LastRun.Equal(runEnd) || got.LastResult != "ok" || !got.NextRun.Equal(next) {
		t.Fatalf("the outcome was not recorded: %+v", got)
	}
	if got.SessionID != "ses_bound" {
		t.Fatalf("the conversation was not bound: %+v", got)
	}
	if got.LeaseOwner != "" || !got.LeaseUntil.IsZero() {
		t.Fatalf("the claim should be given back: %+v", got)
	}

	// A nil LastRun keeps the stored one (a skipped minute is not a run), and an
	// empty SessionID keeps the conversation already bound.
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_finish", Cron: "0 9 * * *", LastResult: "skipped: too late",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetJob(ctx, "job_finish")
	if !got.LastRun.Equal(runEnd) || got.LastResult != "skipped: too late" || got.SessionID != "ses_bound" {
		t.Fatalf("a nil field was written anyway: %+v", got)
	}
}

// TestFinishJobRespectsAnEditMadeDuringTheRun covers the guards: a switch-off, a new
// cron or a delete that landed while the prompt ran must outlive the outcome write.
func TestFinishJobRespectsAnEditMadeDuringTheRun(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	j := newJob("job_edit", "", "0 9 * * *", "long prompt", base)
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	runEnd := base.Add(2 * time.Minute)

	// The user switches the job off while it is still running.
	j.Enabled = false
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	staleNext := base.Add(24 * time.Hour)
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_edit", Cron: "0 9 * * *", LastRun: &runEnd, LastResult: "ok", NextRun: &staleNext,
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetJob(ctx, "job_edit")
	if got.Enabled {
		t.Fatalf("the outcome turned a switched-off job back on: %+v", got)
	}

	// The user edits the schedule (which also recomputes next_run and, here, leaves
	// the job off). The outcome computed from the old cron must not move it back.
	got.Cron = "30 9 * * *"
	edited := base.Add(90 * time.Minute)
	got.NextRun = edited
	if err := st.SaveJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_edit", Cron: "0 9 * * *", NextRun: &staleNext, Disable: true,
		LastResult: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetJob(ctx, "job_edit")
	if got.Cron != "30 9 * * *" || !got.NextRun.Equal(edited) || got.Enabled {
		t.Fatalf("the edit made during the run was overwritten: %+v", got)
	}

	// Same expression, still enabled: an unschedulable schedule takes itself out.
	got.Enabled = true
	if err := st.SaveJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_edit", Cron: "30 9 * * *", NextRun: &staleNext, Disable: true,
		LastResult: "unschedulable",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetJob(ctx, "job_edit")
	if got.Enabled {
		t.Fatalf("an expression that never fires again stayed enabled: %+v", got)
	}

	// A delete that landed during the run stays a delete.
	if err := st.DeleteJob(ctx, "job_edit"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishJob(ctx, core.JobOutcome{
		ID: "job_edit", Cron: "30 9 * * *", LastRun: &runEnd, LastResult: "ok",
	}); err != nil {
		t.Fatalf("finishing a deleted job should be quiet, got %v", err)
	}
	if _, err := st.GetJob(ctx, "job_edit"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the outcome resurrected a deleted job: %v", err)
	}
}

func ids(jobs []core.Job) []string {
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.ID)
	}
	return out
}

func equalIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
