package job

import (
	"fmt"
	"time"

	"copher/internal/core"
)

// The four things a schedule can owe the minutes it slept through. A laptop that
// closed over night, a process that spent an hour in GC, a machine restored from a
// backup: in every one of those cases the question is what a */10 job does when the
// next tick finds it two hours late.
//
// The stored value is the empty string for a job nobody said anything about, which
// means "follow what the operator configured" and, with no configuration either,
// collapse — the behaviour every job written before these existed was written
// against.
const (
	// CatchUpCollapse drops the missed occurrences: the schedule resumes from when
	// the last run ended. One firing per wall-clock passage, whatever the outage.
	CatchUpCollapse = "collapse"
	// CatchUpLast runs the most recent missed occurrence immediately and then
	// returns to the grid. Good for "tell me what changed", pointless for
	// "do this once per change".
	CatchUpLast = "last"
	// CatchUpAll replays the missed occurrences one per tick, oldest first, so a
	// schedule that was owed four runs gets four. Bounded by MaxMissed: past that
	// the backlog is too deep to be worth replaying and the last one runs alone.
	CatchUpAll = "all"
	// CatchUpNone refuses a firing that arrived too late to be the one that was
	// planned. The run does not happen at all, which is what a schedule with a
	// deadline attached to it — "post the standup note at 09:00" — actually wants.
	CatchUpNone = "none"
)

// DefaultCatchUp is the policy for a job and a configuration that name none.
const DefaultCatchUp = CatchUpCollapse

// DefaultMaxMissed bounds CatchUpAll for a job and a configuration that name no
// budget. Three replayed firings is already a user watching the same prompt arrive
// repeatedly; the point of the ceiling is to stop it before that.
const DefaultMaxMissed = 3

// catchUpGrace is how late a CatchUpNone firing may be and still be the one that was
// planned. One scheduler interval: the tick polls at that cadence, so anything that
// arrives inside it is the ordinary jitter of a busy process rather than an outage.
var catchUpGrace = DefaultInterval

// maxBacklogWalk caps how many occurrences one reschedule will count. The walk is
// bounded by the span it covers rather than by the count — cron's Next moves through
// the days monotonically — so this only stops a schedule restored from a backup
// several years old from counting every minute of the gap.
const maxBacklogWalk = 10000

// ValidCatchUp answers whether a name is one of the four policies.
func ValidCatchUp(policy string) bool {
	switch policy {
	case "", CatchUpCollapse, CatchUpLast, CatchUpAll, CatchUpNone:
		return true
	}
	return false
}

// checkCatchUp rejects what a caller cannot have meant. A policy is checked by name
// so a typo fails at the request rather than silently behaving like the default;
// a negative budget would turn "replay at most N" into "replay none", which is a
// different sentence.
func checkCatchUp(policy string, maxMissed int) error {
	if !ValidCatchUp(policy) {
		return fmt.Errorf("%w: unknown catch-up policy %q (want %s, %s, %s or %s)",
			ErrBadSpec, policy, CatchUpCollapse, CatchUpLast, CatchUpAll, CatchUpNone)
	}
	if maxMissed < 0 {
		return fmt.Errorf("%w: a missed-firing budget cannot be negative", ErrBadSpec)
	}
	return nil
}

// policy names the policy one job runs under: its own when it has one, the
// scheduler's otherwise. A stored value nobody recognises — a job written by a newer
// build, or a column edited by hand — degrades to the default rather than to a
// guess, because every policy here is safe and none of them is safe by accident.
func (s *Scheduler) policy(j core.Job) string {
	if ValidCatchUp(j.CatchUp) && j.CatchUp != "" {
		return j.CatchUp
	}
	if ValidCatchUp(s.catchUp) && s.catchUp != "" {
		return s.catchUp
	}
	return DefaultCatchUp
}

// missedBudget is how many replays CatchUpAll is allowed for one job.
func (s *Scheduler) missedBudget(j core.Job) int {
	if j.MaxMissed > 0 {
		return j.MaxMissed
	}
	if s.maxMissed > 0 {
		return s.maxMissed
	}
	return DefaultMaxMissed
}

// tooLate answers whether a CatchUpNone job was claimed so far behind its planned
// minute that running it now would be a different firing than the one scheduled.
func (s *Scheduler) tooLate(j core.Job, now time.Time) bool {
	if j.NextRun.IsZero() {
		return false
	}
	grace := s.interval
	if grace <= 0 {
		grace = catchUpGrace
	}
	return now.Sub(j.NextRun) > grace
}

// backlog counts the occurrences that came and went between the firing that just
// happened and the moment it ended. from is the planned minute — the one that did
// run, late or otherwise — and the walk starts strictly after it, because a job
// rescheduling itself must not find its own firing in the arrears.
//
// It returns the first and the last occurrence in the window and how many there
// were. A window nobody counted to the end reports truncated rather than a number,
// so a caller never reads a partial count as a complete one.
func backlog(sched *Schedule, from, until time.Time) (first, last time.Time, n int, truncated bool) {
	cur := from
	for {
		next, ok := sched.Next(cur)
		if !ok || next.After(until) {
			return first, last, n, false
		}
		if n == 0 {
			first = next
		}
		last = next
		cur = next
		n++
		if n >= maxBacklogWalk {
			return first, last, n, true
		}
	}
}

// lateNote is the sentence a swallowed backlog leaves in the job's result. A reader
// of the job list is owed the difference between "nothing was missed" and "four
// things were missed and you are not going to be told about them".
func lateNote(n int, truncated bool) string {
	if truncated {
		return fmt.Sprintf("; missed more than %d", n)
	}
	return fmt.Sprintf("; missed %d", n)
}

// humanizeSpan says how overdue a skipped firing was, in the unit a user reads.
func humanizeSpan(d time.Duration) string {
	switch {
	case d < time.Minute:
		return d.Truncate(time.Second).String()
	case d < time.Hour:
		return d.Truncate(time.Minute).String()
	}
	h, m := d/time.Hour, (d%time.Hour)/time.Minute
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
