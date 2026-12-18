package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/store"
)

// The two ways a request cannot be scheduled at all. They are sentinels rather than
// plain messages because an HTTP client needs to know that its own input was wrong:
// anything else this package returns came from the store, and is the server's to log.
var (
	ErrBadSpec  = errors.New("job: cannot schedule that")
	ErrNoPrompt = errors.New("job: a prompt is required")
)

// Store is what the scheduler needs of the persistence layer. It is a small seam
// on purpose: a test can drive a whole schedule without a database. A GetJob for an
// id that is not scheduled must fail with store.ErrNotFound, which is what the
// mutators hand back to their callers.
type Store interface {
	SaveJob(ctx context.Context, j core.Job) error
	// FinishJob records what a firing produced. Unlike SaveJob it writes only the
	// columns the run owns: a job the user switched off, edited or deleted while
	// the prompt was working keeps that edit instead of being overwritten by the
	// copy the scheduler claimed before the run started.
	FinishJob(ctx context.Context, o core.JobOutcome) error
	ListJobs(ctx context.Context, projectID string) ([]core.Job, error)
	GetJob(ctx context.Context, jid string) (core.Job, error)
	DeleteJob(ctx context.Context, jid string) error
	ClaimJobs(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]core.Job, error)
	// ReleaseJob gives one job's claim back, but only while owner still holds
	// it. Shutdown hands back a run interrupted by the exit; the startup sweep
	// takes back leases whose holder on this machine no longer exists.
	ReleaseJob(ctx context.Context, jid, owner string) error
}

// Outcome lives in core beside Job so the SQL store can apply it without
// depending on this package (the scheduler's own tests import the store).

// Executer runs one firing and returns the session it ran in plus a short
// description of the outcome, which is what a later reader of the job list
// sees. The session id lets the scheduler bind a job to its dedicated
// conversation on the first firing instead of minting a new one every time.
type Executer interface {
	RunJob(ctx context.Context, j core.Job) (sessionID, outcome string, err error)
}

// SessionGroupID is the history category a firing's conversation is filed under.
// It is the schedule's counterpart to ambient:<mode>: the sidebar reads the group
// id and renders 定时任务 beside 唤醒模式 instead of a directory category, so every
// job's repeated runs stay in one openable conversation inside that section.
const SessionGroupID = "job:scheduled"

// Defaults for a scheduler nobody configured.
const (
	DefaultLease    = time.Hour
	DefaultInterval = 5 * time.Second
	// DefaultLimit is how many firings one tick may start. A schedule that is due
	// for more than this catches up over the next ticks rather than all at once.
	DefaultLimit = 4
)

// Scheduler fires the due jobs. It reads the schedule from the store on every
// tick rather than keeping a timer heap, so a job created while the process was
// down, or a next_run advanced by another node, is picked up with no extra work.
type Scheduler struct {
	store Store
	run   Executer
	log   *slog.Logger

	// owner identifies this process in a lease: two runners sharing a database
	// must not both fire the same job.
	owner string
	// host is the owner without the pid tail — the part that says which machine
	// minted a claim, for telling a dead local runner from a live remote one.
	host     string
	interval time.Duration
	lease    time.Duration
	limit    int
	// alive answers whether a pid on this machine names a running process. The
	// startup sweep uses it to tell a dead runner's leftover lease from a live
	// neighbour's. A field so a test does not depend on the process table.
	alive func(pid int) bool
	// clock is the instant a method uses when the caller did not pass one: the end of
	// a firing, and now for an edit or a manual run. A field so a test can hold a whole
	// schedule on a fake day.
	clock func() time.Time
	// catchUp and maxMissed are what a job that names no policy of its own gets:
	// the operator's answer to "what does a schedule owe the minutes it missed".
	catchUp   string
	maxMissed int
	// dir is this process's workspace, and the default a job with no directory of
	// its own is stamped with at creation. A job records the project it was made
	// in, and a session inherits its project from the directory it runs in, so an
	// unstamped job would fire in whichever window happened to tick — a desktop's
	// workspace rather than the one that asked for the schedule.
	dir string

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// notify hands every automatic firing's outcome to the interface hook —
	// the TUI sends it to the transcript, because a job that runs in its own
	// session is otherwise invisible to the window it was created in.
	notify func(core.Job, string, error)
}

// SetNotifier installs the firing hook. Safe to call before or after Start.
func (s *Scheduler) SetNotifier(fn func(core.Job, string, error)) {
	s.mu.Lock()
	s.notify = fn
	s.mu.Unlock()
}

// raise reports one finished firing to the notifier, if there is one.
func (s *Scheduler) raise(j core.Job, out string, err error) {
	s.mu.Lock()
	fn := s.notify
	s.mu.Unlock()
	if fn != nil {
		fn(j, out, err)
	}
}

// New builds a scheduler with the defaults. A nil logger takes the process default.
func New(store Store, run Executer, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "local"
	}
	return &Scheduler{
		store:    store,
		run:      run,
		log:      log,
		owner:    host + "-" + strconv.Itoa(os.Getpid()),
		host:     host,
		alive:    ProcessAlive,
		interval: DefaultInterval,
		lease:    DefaultLease,
		limit:    DefaultLimit,
		catchUp:  DefaultCatchUp,
		clock:    time.Now,
	}
}

// SetInterval changes how often the schedule is consulted. A tick is one indexed
// query, and no work at all when nothing is due.
func (s *Scheduler) SetInterval(d time.Duration) {
	if d > 0 {
		s.interval = d
	}
}

// SetLease changes how long a firing is claimed for.
func (s *Scheduler) SetLease(d time.Duration) {
	if d > 0 {
		s.lease = d
	}
}

// SetLimit changes how many firings one tick may start.
func (s *Scheduler) SetLimit(n int) {
	if n > 0 {
		s.limit = n
	}
}

// SetCatchUpPolicy sets what a job that names no policy of its own does with the
// minutes it slept through. An unknown name is ignored rather than obeyed: this is
// configuration read at start-up, and a scheduler that refuses to run because of a
// typo in it is worse than one that runs with the default.
func (s *Scheduler) SetCatchUpPolicy(policy string) {
	if ValidCatchUp(policy) {
		s.catchUp = policy
	}
}

// SetMaxMissed sets the default bound on CatchUpAll. Zero or less means the
// package default.
func (s *Scheduler) SetMaxMissed(n int) {
	if n > 0 {
		s.maxMissed = n
	}
}

// SetWorkdir records this process's workspace, which is what a job that names no
// directory of its own is stamped with. Safe to call before or after Start.
func (s *Scheduler) SetWorkdir(dir string) {
	if dir != "" {
		s.dir = dir
	}
}

// Owner is the string this process claims jobs with.
func (s *Scheduler) Owner() string { return s.owner }

// Start runs the tick loop until ctx is cancelled or Stop is called.
func (s *Scheduler) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		cancel()
		return
	}
	s.cancel = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		// Reclaim leases this machine minted but whose process exited without a
		// clean shutdown (SIGKILL runs no release code). Doing this before the
		// first pass means a job the last session left half-run fires now rather
		// than staying locked until its lease ages out — the "exit and come back
		// to a frozen schedule" case.
		s.reapStaleLeases(runCtx)
		// Whatever the store holds from before this process existed is due now, so
		// the first pass happens immediately rather than after one interval.
		s.Tick(runCtx, time.Now())
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-t.C:
				s.Tick(runCtx, now)
			}
		}
	}()
}

// Stop ends the loop and waits for the firings already started.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// splitOwner breaks a lease stamp into its host and pid parts. The host may
// itself contain dashes, so the pid is whatever follows the last one.
func splitOwner(owner string) (host, pid string, ok bool) {
	i := strings.LastIndexByte(owner, '-')
	if i < 0 || i == len(owner)-1 {
		return "", "", false
	}
	return owner[:i], owner[i+1:], true
}

// reapStaleLeases gives back claims this machine minted but whose process is
// gone. A SIGKILL — a closed terminal, a crash — runs no shutdown release, so
// the lease survives with its clock still running; without this sweep the job
// would look stuck (a past next_run nobody can pick up) until the lease aged
// out. Only this host's owners are judged, and only when the pid is dead: a
// healthy neighbour on another machine keeps its claim, and so does one still
// running here. An expired lease needs no help — the next claim takes it.
func (s *Scheduler) reapStaleLeases(ctx context.Context) {
	jobs, err := s.store.ListJobs(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("job: the lease sweep could not read the schedule", "err", err)
		}
		return
	}
	now := s.clock()
	for _, j := range jobs {
		if j.LeaseOwner == "" || !j.LeaseUntil.After(now) {
			continue
		}
		host, pidText, ok := splitOwner(j.LeaseOwner)
		if !ok || host != s.host {
			continue
		}
		pid, perr := strconv.Atoi(pidText)
		if perr != nil || s.alive == nil || s.alive(pid) {
			continue
		}
		if err := s.store.ReleaseJob(ctx, j.ID, j.LeaseOwner); err != nil {
			s.log.Warn("job: reclaiming a dead lease failed", "job", j.ID, "err", err)
			continue
		}
		s.log.Info("job: reclaimed a lease left by an exited process", "job", j.ID, "owner", j.LeaseOwner)
	}
}

// Tick consults the schedule once and returns how many firings were started. It is
// exported so a test can drive a whole day on a fake clock.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) int {
	due, err := s.store.ClaimJobs(ctx, s.owner, now, s.lease, s.limit)
	if err != nil {
		// A cancelled context is shutdown, not a fault worth a line of warning.
		if ctx.Err() == nil {
			s.log.Warn("job: claim failed", "err", err)
		}
		return 0
	}
	for _, j := range due {
		s.wg.Add(1)
		go func(j core.Job) {
			defer s.wg.Done()
			s.fire(ctx, j, now)
		}(j)
	}
	return len(due)
}

// fire runs one claimed job and writes the outcome back.
func (s *Scheduler) fire(ctx context.Context, j core.Job, now time.Time) {
	// "none" is settled here rather than in reschedule, because by the time a run
	// has happened there is nothing left to skip: reporting a firing as skipped
	// after it cost the user a prompt would be a lie about the transcript.
	if s.policy(j) == CatchUpNone && s.tooLate(j, now) {
		s.skip(ctx, j, now)
		return
	}
	sid, out, err := s.result(ctx, j)
	if ctx.Err() != nil {
		// This process was told to stop while the run was going. Hand the claim
		// back before going: the run died with this process, and an unexpired
		// lease — a default hour — would leave the job unclaimable, its next
		// firing frozen at the minute that already passed, until the lease aged
		// out. The write is detached because our own context is the one dying;
		// Close waits for the running firings before it closes the store.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		if rerr := s.store.ReleaseJob(rctx, j.ID, s.owner); rerr != nil {
			s.log.Warn("job: handing the claim back on shutdown failed", "job", j.ID, "err", rerr)
		}
		cancel()
		return
	}
	// A delete that landed while this run was going must stick, and the schedule it
	// removed must not announce the run either. Only ErrNotFound says gone; a
	// transient store error is not licence to drop the outcome.
	if _, gerr := s.store.GetJob(ctx, j.ID); errors.Is(gerr, store.ErrNotFound) {
		return
	}
	end := s.clock()
	j.LastRun = now.UTC()
	j.LastResult = out
	// Bind the job to the conversation it just ran in: the first firing creates
	// that session, every later one continues it. Without this a */5 schedule
	// mints 288 sessions a day, and the answer to a reminder is scattered across
	// all of them.
	if sid != "" {
		j.SessionID = sid
	}
	j.LeaseOwner = ""
	j.LeaseUntil = time.Time{}
	// The schedule moves forward here rather than in the claim. The lease is what
	// keeps a job out of the next tick while it runs, so the window this leaves is
	// a crash between the run and this write, which costs one re-firing after the
	// lease expires rather than one firing per tick. What the run owes the minutes
	// it slept through is the job's catch-up policy; the default resumes from when
	// the run ended, so a prompt that outlived its own minute starts on the
	// following one.
	s.reschedule(&j, end)
	// The interface hears about the firing before the save: a notice is worth
	// more than the write that records it, and the failure path logs anyway.
	s.raise(j, out, err)
	// The write below records only what this run produced. Everything the user may
	// have changed while the prompt was working — above all switching the job off —
	// stays as that edit left it, and a job deleted mid-run stays deleted: this is
	// an update of the outcome columns, not the whole-job upsert that used to put a
	// stale Enabled back in the row and restart a schedule the user had just stopped.
	if cerr := s.store.FinishJob(ctx, core.JobOutcome{
		ID:         j.ID,
		Cron:       j.Cron,
		LastRun:    &j.LastRun,
		LastResult: j.LastResult,
		NextRun:    &j.NextRun,
		SessionID:  j.SessionID,
		Disable:    !j.Enabled,
	}); cerr != nil {
		s.log.Warn("job: writing the outcome failed", "job", j.ID, "err", cerr)
		return
	}
	if err != nil {
		s.log.Warn("job fired badly", "job", j.ID, "err", err)
		return
	}
	s.log.Info("job fired", "job", j.ID, "result", out)
}

// reschedule advances a fired job to its next minute. An expression that can no
// longer be satisfied takes the job out of the schedule instead of leaving it due
// forever: a job that cannot fire should say so rather than be claimed every tick.
func (s *Scheduler) reschedule(j *core.Job, after time.Time) {
	sched, err := ParseCron(j.Cron)
	if err != nil {
		j.Enabled = false
		j.LastResult = clip(j.LastResult+"; unschedulable: "+err.Error(), 300)
		return
	}
	next, ok, note := s.nextRun(sched, j, after)
	if !ok {
		j.Enabled = false
		j.LastResult = clip(j.LastResult+note+"; that expression never fires again", 300)
		return
	}
	j.NextRun = next.UTC()
	j.LastResult = clip(j.LastResult+note, 300)
}

// nextRun is the catch-up policy applied to one finished firing. planned is the
// minute that was supposed to run and after is when this one ended, so everything
// strictly between them is a minute the schedule slept through.
//
// A run that ended before the next minute that matches — the ordinary case, and the
// only case for a schedule slower than the clock — has no backlog at all, and every
// policy then means the same thing: carry on.
func (s *Scheduler) nextRun(sched *Schedule, j *core.Job, after time.Time) (time.Time, bool, string) {
	planned := j.NextRun
	if planned.IsZero() || !planned.Before(after) {
		next, ok := sched.Next(after)
		return next, ok, ""
	}
	first, last, n, truncated := backlog(sched, planned, after)
	if n == 0 {
		next, ok := sched.Next(after)
		return next, ok, ""
	}
	switch s.policy(*j) {
	case CatchUpAll:
		if !truncated && n <= s.missedBudget(*j) {
			// The next firing is the oldest missed minute, and it is already in the
			// past, so the next tick claims it. One replay per tick, which is what
			// keeps a week-old backlog from starting seven prompts at once.
			return first, true, ""
		}
		return last, true, lateNote(n, truncated) + ", running the last one"
	case CatchUpLast:
		return last, true, ""
	default:
		// collapse, and any policy this build does not know: the arrears are
		// dropped and the grid resumes from when the run ended. Silent, as it was
		// before policies existed, because a long-running prompt would otherwise
		// start reporting its own execution time as a missed schedule.
		next, ok := sched.Next(after)
		return next, ok, ""
	}
}

// skip writes the outcome of a firing CatchUpNone refused to run. The schedule still
// advances: a skipped minute is one the user chose not to owe, not a debt the next
// tick is meant to collect.
func (s *Scheduler) skip(ctx context.Context, j core.Job, now time.Time) {
	late := humanizeSpan(now.Sub(j.NextRun))
	j.LastResult = clip("skipped: fired too late, "+late+" after its minute", 300)
	j.LeaseOwner = ""
	j.LeaseUntil = time.Time{}
	s.reschedule(&j, now)
	s.raise(j, j.LastResult, nil)
	// A skipped minute has no run to record, so LastRun is left alone; only the
	// schedule's own columns move, and a switch-off that landed meanwhile stands.
	if err := s.store.FinishJob(ctx, core.JobOutcome{
		ID:         j.ID,
		Cron:       j.Cron,
		LastResult: j.LastResult,
		NextRun:    &j.NextRun,
		Disable:    !j.Enabled,
	}); err != nil {
		s.log.Warn("job: writing a skipped firing failed", "job", j.ID, "err", err)
		return
	}
	s.log.Info("job skipped", "job", j.ID, "result", j.LastResult)
}

// result runs the job and turns the outcome into the stored one-liner.
func (s *Scheduler) result(ctx context.Context, j core.Job) (string, string, error) {
	if s.run == nil {
		return "", "no runner", nil
	}
	sid, out, err := s.run.RunJob(ctx, j)
	if err != nil {
		return sid, clip("error: "+err.Error(), 300), err
	}
	if out == "" {
		return sid, "ok", nil
	}
	return sid, clip(out, 300), nil
}

// Create validates a job, fills in what the caller cannot know, and stores it.
func (s *Scheduler) Create(ctx context.Context, j core.Job, now time.Time) (core.Job, error) {
	sched, err := ParseCron(j.Cron)
	if err != nil {
		return core.Job{}, fmt.Errorf("%w: %w", ErrBadSpec, err)
	}
	if strings.TrimSpace(j.Prompt) == "" {
		return core.Job{}, ErrNoPrompt
	}
	if err := checkCatchUp(j.CatchUp, j.MaxMissed); err != nil {
		return core.Job{}, err
	}
	next, ok := sched.Next(now)
	if !ok {
		return core.Job{}, fmt.Errorf("%w: that expression never fires", ErrBadSpec)
	}
	if j.ID == "" {
		j.ID = id.New("job")
	}
	// A job that names no directory runs where it was asked for: the alternative is
	// that the window which happens to be awake at the cron minute decides it, so the
	// same job means different work in a terminal and in a desktop pointed somewhere
	// else. The session a firing starts inherits its project from this path, which is
	// also what the schedule listings and the desktop panel label a row with.
	if j.Workdir == "" {
		j.Workdir = s.dir
	}
	j.Cron = sched.String()
	j.CreatedAt = now.UTC()
	j.NextRun = next.UTC()
	j.Enabled = true
	if err := s.store.SaveJob(ctx, j); err != nil {
		return core.Job{}, err
	}
	return j, nil
}

// Update changes the schedule or the prompt of a stored job and recomputes the next
// firing from now: an edit is a new intention, not a continuation of the old one.
func (s *Scheduler) Update(ctx context.Context, jid string, cron, prompt string, enabled *bool) (core.Job, error) {
	j, err := s.store.GetJob(ctx, jid)
	if err != nil {
		return core.Job{}, err
	}
	if cron != "" {
		sched, err := ParseCron(cron)
		if err != nil {
			return core.Job{}, fmt.Errorf("%w: %w", ErrBadSpec, err)
		}
		next, ok := sched.Next(s.clock())
		if !ok {
			return core.Job{}, fmt.Errorf("%w: that expression never fires", ErrBadSpec)
		}
		j.Cron = sched.String()
		j.NextRun = next.UTC()
	}
	if prompt != "" && strings.TrimSpace(prompt) == "" {
		return core.Job{}, ErrNoPrompt
	}
	if strings.TrimSpace(prompt) != "" {
		j.Prompt = prompt
	}
	if enabled != nil {
		j.Enabled = *enabled
	}
	if err := s.store.SaveJob(ctx, j); err != nil {
		return core.Job{}, err
	}
	return j, nil
}

// SetEnabled turns a job off without deleting it: the schedule stays readable, and
// a disabled job's next_run is left as it was so switching it back on resumes it.
func (s *Scheduler) SetEnabled(ctx context.Context, jid string, on bool) (core.Job, error) {
	return s.Update(ctx, jid, "", "", &on)
}

// SetCatchUp changes what a job does with the minutes it slept through. Both
// arguments may be left at their zero value to mean "whatever the operator
// configured", which is also how a policy set earlier is taken back off.
//
// It is a separate call from Update because the answer it changes is not a field of
// the schedule the user reads — cron and prompt say what runs and when, this says
// what a late tick owes.
func (s *Scheduler) SetCatchUp(ctx context.Context, jid, policy string, maxMissed int) (core.Job, error) {
	if err := checkCatchUp(policy, maxMissed); err != nil {
		return core.Job{}, err
	}
	j, err := s.store.GetJob(ctx, jid)
	if err != nil {
		return core.Job{}, err
	}
	j.CatchUp = policy
	j.MaxMissed = maxMissed
	if err := s.store.SaveJob(ctx, j); err != nil {
		return core.Job{}, err
	}
	return j, nil
}

// Delete takes a job out of the schedule. A job that is not scheduled is an error
// rather than a no-op: the caller asked to remove a specific thing.
func (s *Scheduler) Delete(ctx context.Context, jid string) error {
	if _, err := s.store.GetJob(ctx, jid); err != nil {
		return err
	}
	return s.store.DeleteJob(ctx, jid)
}

// List reads the schedule for one project. An empty projectID lists everything,
// which is what the scheduler itself wants and an API client does not.
func (s *Scheduler) List(ctx context.Context, projectID string) ([]core.Job, error) {
	return s.store.ListJobs(ctx, projectID)
}

// RunNow fires one job immediately and waits for it, without touching the
// schedule. The caller asked to see this run, so it gets the outcome rather than a
// note that something may have happened later.
//
// The run is deliberately detached from the caller's context: closing a browser
// tab or losing an HTTP connection should not kill a prompt halfway through, and
// the lease taken below is what keeps the tick loop out of the same job.
func (s *Scheduler) RunNow(ctx context.Context, jid string) (core.Job, string, error) {
	j, err := s.store.GetJob(ctx, jid)
	if err != nil {
		return core.Job{}, "", err
	}
	now := s.clock()
	j.LeaseOwner = s.owner
	j.LeaseUntil = now.Add(s.lease).UTC()
	if err := s.store.SaveJob(ctx, j); err != nil {
		return core.Job{}, "", err
	}
	rctx := context.WithoutCancel(ctx)
	sid, out, err := s.result(rctx, j)
	j.LastRun = now.UTC()
	j.LastResult = out
	if sid != "" {
		j.SessionID = sid
	}
	j.LeaseOwner = ""
	j.LeaseUntil = time.Time{}
	// Same rule as fire(): the outcome update carries no configuration, so a
	// switch-off, edit or delete that landed while the prompt was working stands.
	if serr := s.store.FinishJob(rctx, core.JobOutcome{
		ID:         j.ID,
		Cron:       j.Cron,
		LastRun:    &j.LastRun,
		LastResult: j.LastResult,
		SessionID:  j.SessionID,
	}); serr != nil {
		s.log.Warn("job: writing the outcome failed", "job", j.ID, "err", serr)
	}
	// Report what is stored now rather than the copy claimed before the run, so a
	// caller that draws the row from this response does not show a stale switch.
	if cur, gerr := s.store.GetJob(rctx, j.ID); gerr == nil {
		j = cur
	}
	return j, out, err
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
