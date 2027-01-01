// Package sentry is the bot that keeps an unfinished task list from being quietly
// abandoned.
//
// The problem it exists for is measured rather than imagined. A turn ends when the
// model stops calling tools, and everything that judges a turn — the acceptance
// gate, the review loop, the quest's outer loop — belongs to a run somebody
// started. A list the model wrote for itself has no such owner: when the turn
// answers with three steps still `pending`, the session goes idle, nothing is
// running, and the only thing that says the work is unfinished is a row in a table
// nobody is looking at. From the outside that is a conversation that "stopped",
// and the steps are lost with it.
//
// The bot's rule is therefore narrow and it is the whole design: between turns, on
// a clock, look at every conversation that is idle, read its task list, and if the
// list still has work in it, say so to the model — with the steps named — and let it
// continue. It never decides the work is finished, and it never decides the work is
// pointless: it only refuses to let "the model stopped talking" count as "the work
// is done". Marking a step done stays the model's job, which is also why the
// continuation is a normal prompt rather than an edit to the list.
//
// Three boundaries keep it from becoming the thing it guards against:
//
//   - It only ever speaks to a session that is idle. A turn in flight is already
//     working, and a prompt into one would either queue behind it or interrupt it.
//   - It waits a cooldown after a turn ends before speaking. Answering "ok, done"
//     and being immediately contradicted reads as a machine arguing with itself.
//   - It stops per session after Config.MaxNudges. A model that cannot finish a
//     list will not finish it on the ninth prompting, and a bot that keeps trying
//     spends money to prove something already proven. The count is read back from
//     the trail, so restarting the process does not reset anybody's patience.
//   - It never speaks when the last assistant turn ended by asking the person
//     something. A step-by-step interview or a decision paused on a human has an
//     open task list by design; "you stopped" is the wrong reading of that silence.
package sentry

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/id"
)

// Deps is what the bot reads and writes. It is an interface rather than the
// assembly layer's types for the same reason the quest loop's Driver is: the
// judgement here is testable without a provider, a model or a real turn.
type Deps struct {
	// Sessions lists the conversations worth looking at for one project, newest
	// first. An empty project lists every tenant, which is what the web panel asks
	// for and what a single-machine install has anyway.
	Sessions func(ctx context.Context, projectID string) ([]core.Session, error)
	// Tasks reads one conversation's list.
	Tasks func(ctx context.Context, sessionID string) ([]core.Task, error)
	// LastAssistantText reads the newest assistant message's text. The bot uses it
	// to tell "the model stopped to ask the person something" from "the model gave
	// up with the list unfinished". Optional: when nil, the bot assumes the turn
	// was not waiting on a person.
	LastAssistantText func(ctx context.Context, sessionID string) (string, error)
	// Busy reports whether a conversation has a turn in flight, so the bot never
	// queues behind work that is already happening.
	Busy func(ctx context.Context, sessionID string) bool
	// Nudge hands the continuation to the conversation as a queued prompt and
	// returns when it has been accepted (not when the turn that follows ends).
	Nudge func(ctx context.Context, sessionID, text string) error
	// Save and List are the trail. Save appends; List reads newest first.
	Save func(ctx context.Context, e core.SentryEvent) error
	List func(ctx context.Context, projectID string, limit int) ([]core.SentryEvent, error)
	// Round reads back how many nudges a session has already had. It is separate
	// from List so the per-tick cost does not grow with the length of the trail.
	Round func(ctx context.Context, sessionID string) (int, time.Time, error)
	// Interrupt stops a turn in flight. Only called when the bot is switched off or
	// shutting down mid-nudge; a nudge is queued, so this is normally never needed.
	Interrupt func(ctx context.Context, sessionID string) error
}

// Config is the bot's bounds and its switch. Every field has a default that is
// the boring answer: on, every half minute, one minute of quiet, three tries.
type Config struct {
	Enabled bool
	// Tick is how often the lists are read. One tick is a few queries; the bot
	// spends nothing unless it finds something unfinished.
	Tick time.Duration
	// Cooldown is how long a conversation must have been idle before the bot
	// speaks to it. It is the difference between "this turn ended" and "this turn
	// ended and nothing else is coming".
	Cooldown time.Duration
	// MaxNudges is how many times one conversation may be told to continue before
	// the bot leaves it alone and only records that it gave up.
	MaxNudges int
	// MaxSessions bounds how many conversations one pass reads, so a machine with
	// ten thousand stored sessions does not turn a tick into a scan.
	MaxSessions int
}

// Defaults returns the configuration a fresh install runs with.
func Defaults() Config {
	return Config{
		Enabled:     true,
		Tick:        30 * time.Second,
		Cooldown:    time.Minute,
		MaxNudges:   3,
		MaxSessions: 100,
	}
}

// Guard is one conversation the bot decided not to touch, and why. It exists so a
// person asking "why was my task dropped" gets an answer from the same place the
// nudges come from.
type Guard struct {
	SessionID string `json:"sessionID"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
	Open      int    `json:"open"`
}

// Report is what one pass saw. It is returned rather than only logged because the
// panel's "last patrol" line is read far more often than the log file.
type Report struct {
	At      time.Time `json:"at"`
	Scanned int       `json:"scanned"`
	Nudged  []Guard   `json:"nudged"`
	Skipped []Guard   `json:"skipped"`
}

// Runner is the bot itself.
type Runner struct {
	deps   Deps
	cfg    Config
	log    *slog.Logger
	notify func(core.SentryEvent)

	mu      sync.Mutex
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	running bool
	// last is the most recent pass, kept for the panel and for tests.
	last Report
}

// New builds a runner with the defaults filled in and a nil-safe logger.
func New(d Deps, cfg Config, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	def := Defaults()
	if cfg.Tick <= 0 {
		cfg.Tick = def.Tick
	}
	if cfg.Cooldown < 0 {
		cfg.Cooldown = def.Cooldown
	}
	if cfg.MaxNudges <= 0 {
		cfg.MaxNudges = def.MaxNudges
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = def.MaxSessions
	}
	return &Runner{deps: d, cfg: cfg, log: log, notify: func(core.SentryEvent) {}}
}

// SetNotifier installs a hook called for every row written. The web panel uses it
// to refresh without polling; tests use it to observe the trail.
func (r *Runner) SetNotifier(fn func(core.SentryEvent)) {
	if fn == nil {
		fn = func(core.SentryEvent) {}
	}
	r.mu.Lock()
	r.notify = fn
	r.mu.Unlock()
}

// Config reports the bounds in force.
func (r *Runner) Config() Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

// Enabled reports whether the bot will do anything at all.
func (r *Runner) Enabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Enabled
}

// SetEnabled is the panel's switch. Switching it off stops the clock rather than
// leaving a loop that wakes up to do nothing; switching it on starts it if the
// process is already running one.
func (r *Runner) SetEnabled(ctx context.Context, on bool) {
	r.mu.Lock()
	r.cfg.Enabled = on
	cancel := r.cancel
	r.mu.Unlock()
	if !on && cancel != nil {
		cancel()
		return
	}
	if on {
		r.Start(ctx)
	}
}

// Last returns the most recent pass.
func (r *Runner) Last() Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// Start runs the patrol loop until ctx ends or Stop is called. It is idempotent: a
// second call while one loop is alive does nothing, which is what lets the panel's
// switch call it without tracking whether the process already did.
func (r *Runner) Start(ctx context.Context) {
	r.mu.Lock()
	if !r.cfg.Enabled || r.running {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancel = cancel
	r.running = true
	tick := r.cfg.Tick
	r.mu.Unlock()

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			r.running = false
			r.cancel = nil
			r.mu.Unlock()
		}()
		// One pass immediately: a process that just started is exactly the moment
		// nobody has been watching for a while, which is when a stale list is most
		// likely to be sitting there.
		r.Pass(runCtx)
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				r.Pass(runCtx)
			}
		}
	}()
}

// Stop ends the loop and waits for the pass in flight.
func (r *Runner) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	r.wg.Wait()
}

// Pass is one patrol: read the idle conversations, find the unfinished lists, and
// tell each of them to continue. It returns what it saw so the caller can log it
// or a test can assert on it without reading the trail.
//
// It is exported because the panel's "巡查一次" button and the tests both want one
// pass without owning a clock.
func (r *Runner) Pass(ctx context.Context) Report {
	rep := Report{At: time.Now().UTC(), Nudged: []Guard{}, Skipped: []Guard{}}
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()
	if !cfg.Enabled {
		r.record(rep)
		return rep
	}

	// One listing per project. "" is the single-machine case; the desktop shell's
	// database holds several workspaces, and the bot watches all of them.
	projects, err := r.projects(ctx)
	if err != nil {
		r.log.Warn("sentry: listing conversations failed", "err", err)
		r.record(rep)
		return rep
	}

	var sessions []core.Session
	for _, p := range projects {
		list, err := r.deps.Sessions(ctx, p)
		if err != nil {
			r.log.Warn("sentry: listing conversations failed", "project", p, "err", err)
			continue
		}
		sessions = append(sessions, list...)
	}
	// Newest first across every project, then bounded: the bot should look at what
	// somebody was just doing before it looks at a month-old conversation.
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt) })
	if len(sessions) > cfg.MaxSessions {
		sessions = sessions[:cfg.MaxSessions]
	}

	now := time.Now()
	for _, s := range sessions {
		if ctx.Err() != nil {
			break
		}
		rep.Scanned++
		r.inspect(ctx, s, now, cfg, &rep)
	}
	r.record(rep)
	r.mu.Lock()
	r.last = rep
	r.mu.Unlock()
	return rep
}

// projects decides which listings to make. An empty entry is "every tenant", which
// the store answers with one query; trying to enumerate projects instead would add
// a schema dependency for a value the listing already carries.
func (r *Runner) projects(ctx context.Context) ([]string, error) {
	return []string{""}, nil
}

// inspect is the whole judgement about one conversation.
func (r *Runner) inspect(ctx context.Context, s core.Session, now time.Time, cfg Config, rep *Report) {
	// A quest drives its own turns until a judge of code says the spec is met; a
	// nudge into one would be a second voice deciding when the work continues.
	if s.Quest != nil {
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "quest", Open: 0})
		return
	}
	// A turn in flight is already working. The bot speaks to silence only.
	if r.deps.Busy(ctx, s.ID) {
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "busy", Open: 0})
		return
	}
	// Someone typing a message into it right now is a person deciding what happens
	// next; a bot cutting in front of them is the opposite of help.
	if s.Status == core.StatusRunning || s.Status == core.StatusWaiting {
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "status", Open: 0})
		return
	}
	tasks, err := r.deps.Tasks(ctx, s.ID)
	if err != nil {
		r.log.Warn("sentry: reading the task list failed", "session", s.ID, "err", err)
		return
	}
	open := Open(tasks)
	if len(open) == 0 {
		return
	}
	// The assistant may have stopped on purpose: its last message ends by asking
	// the person something (a mock interview, a multiple-choice decision, "what
	// next?"). Pushing it to continue would answer the question for them and race
	// the reply already being typed. Read the newest assistant line and leave the
	// conversation alone when it is waiting on a person.
	if r.deps.LastAssistantText != nil {
		text, err := r.deps.LastAssistantText(ctx, s.ID)
		if err != nil {
			r.log.Warn("sentry: reading the last assistant message failed", "session", s.ID, "err", err)
		} else if core.AwaitsUserReply(text) {
			rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "awaiting-user", Open: len(open)})
			return
		}
	}
	// The quiet window. A turn that ended ten seconds ago may still be followed by
	// the person's next message, and a nudge that lands first makes the list look
	// like a machine arguing with itself.
	if cfg.Cooldown > 0 && !s.UpdatedAt.IsZero() && now.Sub(s.UpdatedAt) < cfg.Cooldown {
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "cooldown", Open: len(open)})
		return
	}

	round, last, err := r.deps.Round(ctx, s.ID)
	if err != nil {
		r.log.Warn("sentry: reading the trail failed", "session", s.ID, "err", err)
		return
	}
	// Same quiet window after the bot itself spoke: the continuation it just
	// queued will move s.UpdatedAt anyway, but a turn that failed instantly would
	// otherwise be nudged again on the very next tick.
	if cfg.Cooldown > 0 && !last.IsZero() && now.Sub(last) < cfg.Cooldown {
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "recent", Open: len(open)})
		return
	}
	if round >= cfg.MaxNudges {
		// The bot gave up on this one earlier and said so in the trail. Saying it
		// again every half minute would fill the record with the same sentence.
		return
	}

	ev := core.SentryEvent{
		ID:           id.New("snt"),
		ProjectID:    s.ProjectID,
		UserID:       s.UserID,
		SessionID:    s.ID,
		SessionTitle: s.Title,
		Open:         open,
		Round:        round + 1,
		CreatedAt:    time.Now().UTC(),
	}
	text := Continue(open, round+1)
	if err := r.deps.Nudge(ctx, s.ID, text); err != nil {
		ev.Kind = core.SentryFailed
		ev.Text = err.Error()
		r.save(ctx, ev)
		rep.Skipped = append(rep.Skipped, Guard{SessionID: s.ID, Title: s.Title, Reason: "delivery: " + err.Error(), Open: len(open)})
		return
	}
	ev.Kind = core.SentryNudged
	ev.Text = text
	r.save(ctx, ev)
	rep.Nudged = append(rep.Nudged, Guard{SessionID: s.ID, Title: s.Title, Reason: "nudged", Open: len(open)})
	r.log.Info("sentry: a conversation was told to continue",
		"session", s.ID, "open", len(open), "round", ev.Round)
}

func (r *Runner) save(ctx context.Context, ev core.SentryEvent) {
	if err := r.deps.Save(ctx, ev); err != nil {
		r.log.Warn("sentry: writing the trail failed", "session", ev.SessionID, "err", err)
		return
	}
	r.mu.Lock()
	fn := r.notify
	r.mu.Unlock()
	fn(ev)
}

func (r *Runner) record(rep Report) {
	r.log.Debug("sentry: patrol", "scanned", rep.Scanned, "nudged", len(rep.Nudged), "skipped", len(rep.Skipped))
}

// Open returns the steps that still count as unfinished work: pending and
// in_progress. A skipped step is a decision somebody recorded, so it is not open;
// a done one is, by definition, not.
func Open(tasks []core.Task) []core.Task {
	out := make([]core.Task, 0, len(tasks))
	for _, t := range tasks {
		switch t.Status {
		case core.TaskPending, core.TaskDoing:
			out = append(out, t)
		}
	}
	return out
}

// Continue is what the bot says to the model. It is a prompt like any other, so
// the model's answer is an ordinary turn with the ordinary tools — the only thing
// the bot contributes is the fact that the list is not finished and the names of
// the steps that are not.
//
// The wording avoids two traps on purpose. It does not say "完成它们" without a
// way out, because a step that turned out to be unnecessary has to be skippable;
// and it does not claim the work is wrong, because a nudge is not a review.
func Continue(open []core.Task, round int) string {
	var b strings.Builder
	b.WriteString("哨兵Bot：你上一轮停下了，但任务清单里还有没完成的步骤。\n")
	b.WriteString(fmt.Sprintf("（这是第 %d 次提醒。）\n\n", round))
	b.WriteString("仍然未完成的步骤：\n")
	for _, t := range open {
		status := "待处理"
		if t.Status == core.TaskDoing {
			status = "进行中"
		}
		b.WriteString("- ")
		b.WriteString(t.Subject)
		if t.Description != "" {
			b.WriteString("（")
			b.WriteString(strings.TrimSpace(t.Description))
			b.WriteString("）")
		}
		b.WriteString(" — ")
		b.WriteString(status)
		b.WriteString("\n")
	}
	b.WriteString("\n请继续把剩下的步骤做完。做完一步就用 todo 工具把它标记为 done；")
	b.WriteString("确实不需要做的步骤标记为 skipped 并写明原因。")
	b.WriteString("全部处理完之后，简要说明结果。")
	return b.String()
}
