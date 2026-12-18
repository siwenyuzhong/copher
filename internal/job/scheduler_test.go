package job

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/store"
)

// fakeStore is the schedule without a database. It keeps the same claim rule the
// SQLite store implements, so a test that passes here says something about leases
// rather than only about this file.
type fakeStore struct {
	mu   sync.Mutex
	jobs map[string]core.Job
	// claims counts how many times a tick consulted the schedule.
	claims int
}

func newFakeStore() *fakeStore {
	return &fakeStore{jobs: map[string]core.Job{}}
}

func (f *fakeStore) SaveJob(_ context.Context, j core.Job) error {
	if j.ID == "" {
		return errors.New("fake: job needs an id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[j.ID] = j
	return nil
}

// FinishJob mirrors the SQLite update: outcome columns land, configuration the
// fake's caller changed meanwhile stands, and a deleted job is not resurrected.
func (f *fakeStore) FinishJob(_ context.Context, o core.JobOutcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[o.ID]
	if !ok {
		return nil
	}
	if o.LastRun != nil {
		j.LastRun = *o.LastRun
	}
	j.LastResult = o.LastResult
	if o.SessionID != "" {
		j.SessionID = o.SessionID
	}
	if j.Cron == o.Cron {
		if o.NextRun != nil {
			j.NextRun = *o.NextRun
		}
		if o.Disable {
			j.Enabled = false
		}
	}
	j.LeaseOwner = ""
	j.LeaseUntil = time.Time{}
	f.jobs[o.ID] = j
	return nil
}

func (f *fakeStore) GetJob(_ context.Context, id string) (core.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return core.Job{}, store.ErrNotFound
	}
	return j, nil
}

func (f *fakeStore) ListJobs(_ context.Context, projectID string) ([]core.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Job
	for _, j := range f.jobs {
		if projectID == "" || j.ProjectID == projectID {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) DeleteJob(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.jobs, id)
	return nil
}

func (f *fakeStore) ClaimJobs(_ context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]core.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims++
	if limit <= 0 {
		return nil, nil
	}
	var out []core.Job
	for _, j := range f.jobs {
		if !j.Enabled || j.NextRun.After(now) {
			continue
		}
		if !j.LeaseUntil.IsZero() && j.LeaseUntil.After(now) {
			continue
		}
		if len(out) >= limit {
			break
		}
		j.LeaseOwner = owner
		j.LeaseUntil = now.Add(lease)
		f.jobs[j.ID] = j
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) ReleaseJob(_ context.Context, id, owner string) error {
	if owner == "" {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if j, ok := f.jobs[id]; ok && j.LeaseOwner == owner {
		j.LeaseOwner = ""
		j.LeaseUntil = time.Time{}
		f.jobs[id] = j
	}
	return nil
}

func (f *fakeStore) get(id string) (core.Job, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	return j, ok
}

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.jobs)
}

// fakeRunner reports what it was asked to run. A channel in block holds the firing
// until the test lets it go, which is how an overlap is tested without waiting on a
// clock.
type fakeRunner struct {
	mu     sync.Mutex
	ran    []string
	sid    string
	out    string
	err    error
	block  chan struct{}
	called chan core.Job
}

func (f *fakeRunner) RunJob(ctx context.Context, j core.Job) (string, string, error) {
	if f.called != nil {
		f.called <- j
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, j.ID)
	return f.sid, f.out, f.err
}

func (f *fakeRunner) ranIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ran...)
}

var morning = time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)

// newScheduler puts the whole schedule on one fake day: a test that ticks at 09:00
// should reschedule from 09:00, not from whenever it happens to run.
func newScheduler(st Store, run Executer) *Scheduler {
	s := New(st, run, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.clock = func() time.Time { return morning }
	return s
}

// settle waits for the firings a tick started. Stop does the waiting, and on a
// scheduler that was never started it does nothing else, which is what a test wants:
// firings are deliberately not synchronous, or one slow prompt would hold up every
// other schedule.
func settle(s *Scheduler) {
	s.Stop()
}

// tickAt advances the fake clock the way a real firing does: the run ends a moment
// after the minute it was claimed for, so the schedule moves on rather than returning
// the minute that just ran.
func tickAt(s *Scheduler, ctx context.Context, now time.Time) int {
	s.clock = func() time.Time { return now.Add(time.Second) }
	return s.Tick(ctx, now)
}

func TestCreateComputesTheNextFiring(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{})

	j, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "standup", ProjectID: "prj"}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if j.ID == "" || !j.Enabled || j.CreatedAt.IsZero() {
		t.Fatalf("what only the scheduler can fill in is missing: %+v", j)
	}
	if want := morning.Add(24 * time.Hour); !j.NextRun.Equal(want) {
		t.Fatalf("a match is strictly after the instant it was made: want %v, got %v", want, j.NextRun)
	}
	if stored, ok := st.get(j.ID); !ok || stored.Prompt != "standup" {
		t.Fatal("the job was not stored")
	}

	for _, bad := range []core.Job{
		{Cron: "nope", Prompt: "p"},
		{Cron: "0 9 * * *"},
		{Cron: "0 0 30 2 *", Prompt: "never"},
	} {
		if _, err := s.Create(ctx, bad, morning); err == nil {
			t.Fatalf("%q was accepted", bad.Cron)
		}
	}
	if st.count() != 1 {
		t.Fatalf("a refused job must not be stored, got %d", st.count())
	}
}

func TestCreateReportsWhyItRefused(t *testing.T) {
	ctx := context.Background()
	s := newScheduler(newFakeStore(), &fakeRunner{})
	if _, err := s.Create(ctx, core.Job{Cron: "0 9 * * mon *"}, morning); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("want ErrBadSpec, got %v", err)
	}
	if _, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "   "}, morning); !errors.Is(err, ErrNoPrompt) {
		t.Fatalf("want ErrNoPrompt, got %v", err)
	}
}

// Several processes share one schedule, and the one awake at the cron minute is not
// usually the one the schedule was written from. A job with no directory of its own
// would then do that other process's work in that other process's workspace: the row
// says one project, the session it starts inherits another, and the person who asked
// for a daily digest gets a digest of whatever window happened to tick. So the
// creating process's workspace goes into the row.
func TestCreateStampsTheWorkspaceThatAskedForIt(t *testing.T) {
	ctx := context.Background()
	s := newScheduler(newFakeStore(), &fakeRunner{})
	s.SetWorkdir("/home/me/notes")

	j, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "digest", ProjectID: "prj"}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if j.Workdir != "/home/me/notes" {
		t.Fatalf("the job fires in %q, want the workspace that scheduled it", j.Workdir)
	}

	// A job that names its own directory means what it says, and an unset default is
	// "not configured" rather than "clear whatever is there".
	named, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "digest", Workdir: "/elsewhere"}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if named.Workdir != "/elsewhere" {
		t.Fatalf("the named directory was overwritten: %q", named.Workdir)
	}
	s.SetWorkdir("")
	again, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "digest"}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if again.Workdir != "/home/me/notes" {
		t.Fatalf("an empty SetWorkdir threw away the default: %q", again.Workdir)
	}

	// With no workspace configured at all — a one-shot process, a test — nothing is
	// invented: the row stays as empty as it was, which is what the old behaviour was.
	bare := newScheduler(newFakeStore(), &fakeRunner{})
	unstamped, err := bare.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "digest"}, morning)
	if err != nil {
		t.Fatal(err)
	}
	if unstamped.Workdir != "" {
		t.Fatalf("a scheduler with no workspace invented one: %q", unstamped.Workdir)
	}
}

func TestTickFiresOnceAndReschedules(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{out: "looked at the diff"}
	s := newScheduler(st, run)

	j, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "check"}, morning)
	if err != nil {
		t.Fatal(err)
	}

	// Not due yet: the first firing is ten minutes after the job was made.
	if n := tickAt(s, ctx, morning.Add(time.Minute)); n != 0 {
		t.Fatalf("fired %d jobs a minute early", n)
	}
	if n := tickAt(s, ctx, morning.Add(10*time.Minute)); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	settle(s)
	if got := run.ranIDs(); len(got) != 1 || got[0] != j.ID {
		t.Fatalf("ran %v", got)
	}
	stored, _ := st.get(j.ID)
	if stored.LastResult != "looked at the diff" || stored.LastRun.IsZero() {
		t.Fatalf("the outcome was not recorded: %+v", stored)
	}
	if stored.LeaseOwner != "" || !stored.LeaseUntil.IsZero() {
		t.Fatalf("the claim should be given back after the run: %+v", stored)
	}
	if want := morning.Add(20 * time.Minute); !stored.NextRun.Equal(want) {
		t.Fatalf("want the next ten minutes at %v, got %v", want, stored.NextRun)
	}

	// The following tick has nothing to do, and it is the advanced next_run that keeps
	// the same minute from firing twice.
	before := st.claims
	if n := tickAt(s, ctx, morning.Add(11*time.Minute)); n != 0 {
		t.Fatalf("the same minute fired twice: %+v", stored)
	}
	if st.claims != before+1 {
		t.Fatal("a tick that finds nothing must still consult the schedule")
	}
}

func TestRunningJobIsNotClaimedAgain(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{block: make(chan struct{}), called: make(chan core.Job, 4)}
	s := newScheduler(st, run)
	s.SetLease(time.Hour)
	if _, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "long"}, morning.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	if n := tickAt(s, ctx, morning); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	<-run.called
	// Every following minute finds the lease held, so one prompt is never run twice at
	// once however long it takes.
	for i := 1; i <= 3; i++ {
		if n := tickAt(s, ctx, morning.Add(time.Duration(i)*time.Minute)); n != 0 {
			t.Fatalf("minute %d fired a job that was already running", i)
		}
	}
	close(run.block)
	settle(s)
	if got := run.ranIDs(); len(got) != 1 {
		t.Fatalf("want exactly one run, got %v", got)
	}
}

// TestSwitchOffDuringRunSticks is why the outcome is written with FinishJob rather
// than a whole-job SaveJob: the scheduler claims the job while it is enabled, the
// prompt keeps running, and the user turns the schedule off before it lands. Writing
// the claimed copy back would put enabled=1 on the row again and fire it on the next
// tick — the "I switched it off and it came back on" report.
func TestSwitchOffDuringRunSticks(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{block: make(chan struct{}), called: make(chan core.Job, 4), out: "ran late"}
	s := newScheduler(st, run)
	s.SetLease(time.Hour)
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "long"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if n := tickAt(s, ctx, morning); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	<-run.called
	// The prompt is still working; the switch goes off now.
	if _, err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	close(run.block)
	settle(s)

	stored, _ := st.get(j.ID)
	if stored.Enabled {
		t.Fatalf("the run's outcome turned a switched-off job back on: %+v", stored)
	}
	if stored.LastResult != "ran late" || stored.LastRun.IsZero() {
		t.Fatalf("the outcome was not recorded: %+v", stored)
	}
	if stored.LeaseOwner != "" || !stored.LeaseUntil.IsZero() {
		t.Fatalf("the claim should be given back after the run: %+v", stored)
	}
	// The minute after the run must not fire it again.
	if n := tickAt(s, ctx, morning.Add(time.Minute)); n != 0 {
		t.Fatalf("a switched-off job fired anyway")
	}
}

// TestEditDuringRunIsNotOverwritten covers the other fields a user can change while
// a prompt runs: the outcome write carries only what the run produced, so the new
// cron, prompt and next_run survive it.
func TestEditDuringRunIsNotOverwritten(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{block: make(chan struct{}), called: make(chan core.Job, 4)}
	s := newScheduler(st, run)
	s.SetLease(time.Hour)
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "long"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if n := tickAt(s, ctx, morning); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	<-run.called
	if _, err := s.Update(ctx, j.ID, "0 * * * *", "hourly now", nil); err != nil {
		t.Fatal(err)
	}
	close(run.block)
	settle(s)

	stored, _ := st.get(j.ID)
	if stored.Cron != "0 * * * *" || stored.Prompt != "hourly now" {
		t.Fatalf("the edit was overwritten by the run: %+v", stored)
	}
	if want := morning.Add(time.Hour); !stored.NextRun.Equal(want) {
		t.Fatalf("the outcome moved next_run onto the old schedule: want %v, got %v", want, stored.NextRun)
	}
}

// TestSwitchOffDuringRunNowSticks is the same race on the manual path: RunNow takes
// the lease from a fresh copy, but the run can outlive a switch-off there too.
func TestSwitchOffDuringRunNowSticks(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{block: make(chan struct{}), called: make(chan core.Job, 4), out: "ran now"}
	s := newScheduler(st, run)
	j, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "manual"}, morning)
	if err != nil {
		t.Fatal(err)
	}

	type done struct {
		job core.Job
	}
	finished := make(chan done, 1)
	go func() {
		got, _, _ := s.RunNow(ctx, j.ID)
		finished <- done{job: got}
	}()
	<-run.called
	if _, err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	close(run.block)
	if got := (<-finished).job; got.Enabled {
		t.Fatalf("RunNow reported the claimed copy instead of the stored switch: %+v", got)
	}

	stored, _ := st.get(j.ID)
	if stored.Enabled {
		t.Fatalf("the manual run turned a switched-off job back on: %+v", stored)
	}
	if stored.LastResult != "ran now" {
		t.Fatalf("the outcome was not recorded: %+v", stored)
	}
}

func TestFailedRunIsRecordedAndStillScheduled(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{err: errors.New("the provider is out of quota")}
	s := newScheduler(st, run)
	j, err := s.Create(ctx, core.Job{Cron: "0 * * * *", Prompt: "report"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	tickAt(s, ctx, morning)
	settle(s)

	stored, _ := st.get(j.ID)
	if !strings.HasPrefix(stored.LastResult, "error: ") || !strings.Contains(stored.LastResult, "out of quota") {
		t.Fatalf("want the failure recorded, got %q", stored.LastResult)
	}
	if !stored.Enabled {
		t.Fatal("one failed run must not take the schedule out")
	}
	if want := morning.Add(time.Hour); !stored.NextRun.Equal(want) {
		t.Fatalf("want the hour after the run, got %v", stored.NextRun)
	}
}

// TestLongRunReschedulesFromItsOwnEnd is why the clock is a field: a run that ended
// a quarter of an hour after its tick must not be rescheduled as though it had been
// instantaneous, which would fire it again immediately.
func TestLongRunReschedulesFromItsOwnEnd(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{out: "took a while"}
	s := newScheduler(st, run)
	j, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "slow"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s.clock = func() time.Time { return morning.Add(15 * time.Minute) }

	s.Tick(ctx, morning)
	settle(s)

	stored, _ := st.get(j.ID)
	if want := morning.Add(20 * time.Minute); !stored.NextRun.Equal(want) {
		t.Fatalf("want the next minute after the run ended (%v), got %v", want, stored.NextRun)
	}
	if got, err := ParseCron(stored.Cron); err != nil || got.String() != "*/10 * * * *" {
		t.Fatalf("the expression should survive the run: %q %v", stored.Cron, err)
	}
	if j.ID != stored.ID {
		t.Fatal("the wrong row was written back")
	}
}

func TestSetEnabledUpdateAndDelete(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{out: "ok"})
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "work"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	off, err := s.SetEnabled(ctx, j.ID, false)
	if err != nil || off.Enabled {
		t.Fatalf("disabling failed: %+v %v", off, err)
	}
	if off.NextRun.IsZero() {
		t.Fatal("switching off should keep the schedule it will resume")
	}
	if n := tickAt(s, ctx, morning); n != 0 {
		t.Fatal("a disabled job fired")
	}
	on, err := s.SetEnabled(ctx, j.ID, true)
	if err != nil || !on.Enabled {
		t.Fatalf("re-enabling failed: %+v %v", on, err)
	}

	updated, err := s.Update(ctx, j.ID, "*/5 * * * *", "every five, in the morning", nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Cron != "*/5 * * * *" || updated.Prompt != "every five, in the morning" {
		t.Fatalf("the edit did not land: %+v", updated)
	}
	if want := morning.Add(5 * time.Minute); !updated.NextRun.Equal(want) {
		t.Fatalf("an edited schedule starts from now, want %v got %v", want, updated.NextRun)
	}
	if _, err := s.Update(ctx, j.ID, "0 0 30 2 *", "", nil); !errors.Is(err, ErrBadSpec) {
		t.Fatalf("want the edit refused, got %v", err)
	}

	if _, err := s.Update(ctx, "job_missing", "* * * * *", "", nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want the store's not found, got %v", err)
	}
	if err := s.Delete(ctx, "job_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want the store's not found, got %v", err)
	}
	if err := s.Delete(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.get(j.ID); ok {
		t.Fatal("still stored")
	}
}

func TestRunNowLeavesTheScheduleAlone(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{out: "fired by hand"}
	s := newScheduler(st, run)
	j, err := s.Create(ctx, core.Job{Cron: "0 9 * * *", Prompt: "daily"}, morning)
	if err != nil {
		t.Fatal(err)
	}

	stored, out, err := s.RunNow(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out != "fired by hand" {
		t.Fatalf("the caller asked to see this run, got %q", out)
	}
	if got := run.ranIDs(); len(got) != 1 {
		t.Fatalf("want one run, got %v", got)
	}
	if !stored.NextRun.Equal(j.NextRun) {
		t.Fatalf("a manual run moved the schedule: %v then %v", j.NextRun, stored.NextRun)
	}
	if stored.LastRun.IsZero() || stored.LastResult != "fired by hand" {
		t.Fatalf("the manual run should be recorded: %+v", stored)
	}
	if !stored.LeaseUntil.IsZero() || stored.LeaseOwner != "" {
		t.Fatalf("a manual run must give its claim back: %+v", stored)
	}
	if _, _, err := s.RunNow(ctx, "job_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want the store's not found, got %v", err)
	}
}

// TestRescheduleDisablesWhatCannotContinue covers the branch a validated job should
// never reach: a row written by an older version, or edited behind the scheduler's
// back, that no longer describes a future minute.
func TestRescheduleDisablesWhatCannotContinue(t *testing.T) {
	s := newScheduler(newFakeStore(), &fakeRunner{})

	j := core.Job{ID: "job_bad", Cron: "not a cron", Prompt: "p", Enabled: true, NextRun: morning}
	s.reschedule(&j, morning)
	if j.Enabled {
		t.Fatal("a broken expression should take the job out of the schedule")
	}
	if j.NextRun != morning {
		t.Fatalf("the schedule should be left alone: %v", j.NextRun)
	}
	if !strings.Contains(j.LastResult, "unschedulable") {
		t.Fatalf("want the reason recorded, got %q", j.LastResult)
	}

	never := core.Job{ID: "job_30feb", Cron: "0 0 30 2 *", Prompt: "p", Enabled: true}
	s.reschedule(&never, morning)
	if never.Enabled || !strings.Contains(never.LastResult, "never fires again") {
		t.Fatalf("want it disabled with a reason, got %+v", never)
	}
}

func TestOutcomeTextIsClipped(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	long := strings.Repeat("字", 400)
	s := newScheduler(st, &fakeRunner{out: long})
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "p"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	tickAt(s, ctx, morning)
	settle(s)

	stored, _ := st.get(j.ID)
	if n := len([]rune(stored.LastResult)); n > 301 {
		t.Fatalf("a one line outcome should be clipped, got %d runes", n)
	}
	if !strings.HasSuffix(stored.LastResult, "…") {
		t.Fatalf("want the clip marked, got %q", stored.LastResult)
	}
}

func TestAnEmptyRunIsReportedAsOk(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{})
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "p"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	tickAt(s, ctx, morning)
	settle(s)
	if stored, _ := st.get(j.ID); stored.LastResult != "ok" {
		t.Fatalf("a run with nothing to say is still a run that worked, got %q", stored.LastResult)
	}
}

func TestAnInterruptedRunLeavesTheJobToWhoeverComesNext(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{block: make(chan struct{}), called: make(chan core.Job, 1)}
	s := newScheduler(st, run)
	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "half a run"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	s.Tick(runCtx, morning)
	<-run.called
	// The process is told to stop while the prompt is going.
	cancel()
	close(run.block)
	settle(s)

	stored, _ := st.get(j.ID)
	if !stored.LastRun.IsZero() || stored.LastResult != "" {
		t.Fatalf("an interrupted run wrote an outcome: %+v", stored)
	}
	// The claim is handed back at once rather than left to age out: the run died
	// with this process, so the next runner (or this one's first tick after a
	// restart) can take the job immediately instead of waiting out the lease.
	if stored.LeaseOwner != "" || !stored.LeaseUntil.IsZero() {
		t.Fatalf("an interrupted run should release its claim, got %+v", stored)
	}
	// next_run is untouched, so the firing still happens — it was not completed.
	if !stored.NextRun.Equal(j.NextRun) {
		t.Fatalf("the interrupted run moved the schedule: %v vs %v", stored.NextRun, j.NextRun)
	}
}

func TestStartFiresWhatIsAlreadyDue(t *testing.T) {
	st := newFakeStore()
	run := &fakeRunner{out: "picked up on boot", called: make(chan core.Job, 1)}
	s := newScheduler(st, run)
	// A schedule made before this process existed, whose minute has already come and
	// gone. The first pass happens immediately, so a restart reschedules rather than
	// waits out the interval.
	now := time.Now()
	j, err := s.Create(context.Background(), core.Job{Cron: "* * * * *", Prompt: "p"}, now.Add(-2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !j.NextRun.Before(now) {
		t.Skipf("the clock moved between the schedule and here: next %v, now %v", j.NextRun, now)
	}

	s.SetInterval(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	select {
	case got := <-run.called:
		if got.ID != j.ID {
			t.Fatalf("ran %v, want %v", got.ID, j.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("starting did not consult the schedule")
	}
	s.Stop()
	if got := run.ranIDs(); len(got) != 1 {
		t.Fatalf("want one run from one due minute, got %v", got)
	}
}

func TestOwnerNamesThisProcess(t *testing.T) {
	s := newScheduler(newFakeStore(), &fakeRunner{})
	if !strings.Contains(s.Owner(), "-") || s.Owner() == "-" {
		t.Fatalf("an owner is a host and a pid, got %q", s.Owner())
	}
}

// An automatic firing has to reach the interface somehow: it runs in the job's
// own conversation, invisible to the window that scheduled it. The scheduler
// binds the returned session id to the job — so the second firing continues
// that conversation instead of minting a new session per tick — and reports the
// outcome through the notifier installed with SetNotifier.
func TestFiringBindsItsSessionAndNotifies(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{sid: "ses_jobchat", out: "checked the weather",
		called: make(chan core.Job, 4)}
	s := newScheduler(st, run)

	type fired struct {
		j   core.Job
		out string
		err error
	}
	notes := make(chan fired, 4)
	s.SetNotifier(func(j core.Job, out string, err error) {
		notes <- fired{j, out, err}
	})

	j, err := s.Create(ctx, core.Job{Cron: "*/10 * * * *", Prompt: "remind me"}, morning)
	if err != nil {
		t.Fatal(err)
	}

	// First firing: the runner gets an unbound job, the store keeps the binding.
	if n := tickAt(s, ctx, morning.Add(10*time.Minute)); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	if got := <-run.called; got.SessionID != "" {
		t.Fatalf("the first run should start its own session, got %q", got.SessionID)
	}
	settle(s)
	stored, ok := st.get(j.ID)
	if !ok {
		t.Fatal("the job vanished from the store")
	}
	if stored.SessionID != "ses_jobchat" {
		t.Fatalf("the firing was not bound to its session: %+v", stored)
	}
	select {
	case f := <-notes:
		if f.j.SessionID != "ses_jobchat" || f.out != "checked the weather" || f.err != nil {
			t.Fatalf("bad notice: %+v", f)
		}
	default:
		t.Fatal("the notifier never heard about the firing")
	}

	// Second firing: the same session id rides along with the job, which is what
	// makes one dedicated conversation grow instead of 288 sessions a day.
	if n := tickAt(s, ctx, morning.Add(20*time.Minute)); n != 1 {
		t.Fatalf("want the second firing, got %d", n)
	}
	if got := <-run.called; got.SessionID != "ses_jobchat" {
		t.Fatalf("the second run should reuse the bound session, got %q", got.SessionID)
	}
	settle(s)
	if len(notes) != 1 {
		t.Fatalf("the second firing should notify too, buffered %d", len(notes))
	}
}

// Deleting a job while its prompt is still running must stick. The outcome
// write at the end of a firing is an upsert — without the existence check the
// finished run would quietly resurrect the schedule the user just cancelled.
func TestDeleteDuringRunIsFinal(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	run := &fakeRunner{out: "arrived after the delete", block: make(chan struct{}),
		called: make(chan core.Job, 4)}
	s := newScheduler(st, run)
	s.SetLease(time.Hour)

	notes := make(chan struct{}, 4)
	s.SetNotifier(func(core.Job, string, error) { notes <- struct{}{} })

	j, err := s.Create(ctx, core.Job{Cron: "* * * * *", Prompt: "long"}, morning.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if n := tickAt(s, ctx, morning); n != 1 {
		t.Fatalf("want one firing, got %d", n)
	}
	<-run.called
	// The user deletes it while the prompt is still going.
	if err := s.Delete(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	close(run.block)
	settle(s)

	if _, ok := st.get(j.ID); ok {
		t.Fatal("the finished run resurrected the deleted job")
	}
	if len(notes) != 0 {
		t.Fatalf("a deleted job should stop notifying, got %d notices", len(notes))
	}
	// And the next tick has nothing left to claim.
	if n := tickAt(s, ctx, morning.Add(time.Minute)); n != 0 {
		t.Fatalf("the deleted job fired again: %d", n)
	}
}

// A terminal closed with SIGKILL runs no shutdown release, so its lease survives
// with the clock still running. The next start must reclaim leases that this
// machine minted but whose process is gone — otherwise the job looks frozen (a
// past next_run nobody can pick up) until the lease ages out. A lease from a
// different machine, or a pid still alive here, is left alone: it is a healthy
// neighbour's claim, not a leftover.
func TestReapClearsOnlyDeadLocalLeases(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	s := newScheduler(st, &fakeRunner{})
	// Pretend every pid except our own is gone.
	live := os.Getpid()
	s.alive = func(pid int) bool { return pid == live }

	// Due job half-run by a dead process on this host.
	stale := core.Job{ID: "id_stale", Cron: "* * * * *", Prompt: "p", Enabled: true,
		NextRun: morning.Add(-time.Minute), LeaseOwner: s.host + "-999999",
		LeaseUntil: morning.Add(time.Hour)}
	// Due job claimed by a live process on this host (a running sibling window).
	liveJob := stale
	liveJob.ID, liveJob.LeaseOwner = "id_live", s.host+"-"+strconv.Itoa(live)
	// Due job claimed by a process on another machine — not ours to judge.
	remote := stale
	remote.ID, remote.LeaseOwner = "id_remote", "otherhost-999999"
	// Already-expired lease: no help needed, the next claim simply takes it.
	expired := stale
	expired.ID, expired.LeaseOwner, expired.LeaseUntil = "id_expired", s.host+"-888888", morning.Add(-time.Second)

	for _, j := range []core.Job{stale, liveJob, remote, expired} {
		if err := st.SaveJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	s.reapStaleLeases(ctx)

	if j, _ := st.get("id_stale"); j.LeaseOwner != "" || !j.LeaseUntil.IsZero() {
		t.Fatalf("the dead local lease was not reclaimed: %+v", j)
	}
	// The expired lease is left stamped and untouched: it is already claimable, so
	// the sweep's job is only the leases that would otherwise block a claim.
	if j, _ := st.get("id_expired"); j.LeaseOwner != expired.LeaseOwner {
		t.Fatalf("an already-expired lease should not be swept, leave it for the claim: %+v", j)
	}
	if j, _ := st.get("id_live"); j.LeaseOwner != liveJob.LeaseOwner {
		t.Fatalf("a live local neighbour's claim was clobbered: %+v", j)
	}
	if j, _ := st.get("id_remote"); j.LeaseOwner != remote.LeaseOwner {
		t.Fatalf("a remote lease was clobbered: %+v", j)
	}
}
