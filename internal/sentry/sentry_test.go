package sentry_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/sentry"
)

// fake is a Deps that records instead of running turns. Every judgement the bot
// makes is a function of what this fake answers, so the tests below are about the
// decision and not about a provider.
type fake struct {
	mu        sync.Mutex
	sessions  []core.Session
	tasks     map[string][]core.Task
	busy      map[string]bool
	nudges    []nudge
	events    []core.SentryEvent
	rounds    map[string]int
	lastNudge map[string]time.Time
	lastText  map[string]string
	now       time.Time
	nudgeErr  error
}

type nudge struct {
	sessionID string
	text      string
}

func newFake(now time.Time) *fake {
	return &fake{
		tasks:     map[string][]core.Task{},
		busy:      map[string]bool{},
		rounds:    map[string]int{},
		lastNudge: map[string]time.Time{},
		lastText:  map[string]string{},
		now:       now,
	}
}

func (f *fake) deps() sentry.Deps {
	return sentry.Deps{
		Sessions: func(ctx context.Context, projectID string) ([]core.Session, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := make([]core.Session, 0, len(f.sessions))
			for _, s := range f.sessions {
				if projectID == "" || s.ProjectID == projectID {
					out = append(out, s)
				}
			}
			return out, nil
		},
		Tasks: func(ctx context.Context, sessionID string) ([]core.Task, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.tasks[sessionID], nil
		},
		LastAssistantText: func(ctx context.Context, sessionID string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.lastText[sessionID], nil
		},
		Busy: func(ctx context.Context, sessionID string) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.busy[sessionID]
		},
		Nudge: func(ctx context.Context, sessionID, text string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.nudgeErr != nil {
				return f.nudgeErr
			}
			f.nudges = append(f.nudges, nudge{sessionID: sessionID, text: text})
			return nil
		},
		Save: func(ctx context.Context, e core.SentryEvent) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.events = append(f.events, e)
			if e.Kind == core.SentryNudged {
				f.rounds[e.SessionID] = e.Round
				f.lastNudge[e.SessionID] = e.CreatedAt
			}
			return nil
		},
		List: func(ctx context.Context, projectID string, limit int) ([]core.SentryEvent, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.events, nil
		},
		Round: func(ctx context.Context, sessionID string) (int, time.Time, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.rounds[sessionID], f.lastNudge[sessionID], nil
		},
		Interrupt: func(ctx context.Context, sessionID string) error { return nil },
	}
}

func TestPassNudgesAnIdleSessionWithOpenSteps(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Title: "构建页面", ProjectID: "prj",
		Status: core.StatusIdle, UpdatedAt: now.Add(-10 * time.Minute),
	}}
	f.tasks["ses_1"] = []core.Task{
		{ID: "t1", Subject: "写组件", Status: core.TaskDone},
		{ID: "t2", Subject: "接接口", Status: core.TaskPending},
		{ID: "t3", Subject: "补测试", Status: core.TaskDoing},
	}

	cfg := sentry.Defaults()
	r := sentry.New(f.deps(), cfg, nil)
	rep := r.Pass(context.Background())

	if len(rep.Nudged) != 1 {
		t.Fatalf("nudged = %d, want 1 (%+v)", len(rep.Nudged), rep)
	}
	if len(f.nudges) != 1 || f.nudges[0].sessionID != "ses_1" {
		t.Fatalf("nudges = %+v", f.nudges)
	}
	// The continuation has to name the open steps and only those: a prompt that
	// restates finished work is a prompt the model spends a turn filtering.
	text := f.nudges[0].text
	for _, want := range []string{"接接口", "补测试"} {
		if !contains(text, want) {
			t.Fatalf("continuation does not name %q:\n%s", want, text)
		}
	}
	if contains(text, "写组件") {
		t.Fatalf("continuation names a finished step:\n%s", text)
	}
	if len(f.events) != 1 || f.events[0].Kind != core.SentryNudged || f.events[0].Round != 1 {
		t.Fatalf("trail = %+v", f.events)
	}
	if len(f.events[0].Open) != 2 {
		t.Fatalf("trail recorded %d open steps, want 2", len(f.events[0].Open))
	}
}

// A conversation that stopped to ask the person something — a mock interview
// walking through steps one by one — has an open list by design. It must not be
// nudged to carry on: that would answer the question for them.
func TestPassSkipsASessionWaitingOnTheUser(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Title: "模拟面试", ProjectID: "prj",
		Status: core.StatusIdle, UpdatedAt: now.Add(-10 * time.Minute),
	}}
	f.tasks["ses_1"] = []core.Task{
		{ID: "t1", Subject: "第一题", Status: core.TaskDone},
		{ID: "t2", Subject: "第二题", Status: core.TaskPending},
	}
	f.lastText["ses_1"] = "第一题答得不错。接下来第二题：请解释 TIME_WAIT 状态的意义？"

	rep := sentry.New(f.deps(), sentry.Defaults(), nil).Pass(context.Background())

	if len(f.nudges) != 0 || len(rep.Nudged) != 0 {
		t.Fatalf("nudged a conversation waiting on the user: %+v", f.nudges)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "awaiting-user" {
		t.Fatalf("skipped = %+v, want an awaiting-user guard", rep.Skipped)
	}
	if len(f.events) != 0 {
		t.Fatalf("a waiting conversation left a trail: %+v", f.events)
	}
}

// Once the last assistant turn is a statement rather than a question, the same
// open list is once again unfinished work — the guard is not a blanket exemption.
func TestPassNudgesAfterTheQuestionWasAnswered(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-10 * time.Minute),
	}}
	f.tasks["ses_1"] = []core.Task{
		{ID: "t1", Subject: "第一题", Status: core.TaskDone},
		{ID: "t2", Subject: "第二题", Status: core.TaskPending},
	}
	f.lastText["ses_1"] = "很好，第二题也答完了。本轮面试到此结束，辛苦了。"

	rep := sentry.New(f.deps(), sentry.Defaults(), nil).Pass(context.Background())

	if len(f.nudges) != 1 || len(rep.Nudged) != 1 {
		t.Fatalf("did not nudge a concluded session with an open list: %+v / %+v", f.nudges, rep)
	}
}

func TestPassLeavesAFinishedListAlone(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
	}}
	f.tasks["ses_1"] = []core.Task{
		{ID: "t1", Status: core.TaskDone},
		{ID: "t2", Status: core.TaskSkipped},
	}

	r := sentry.New(f.deps(), sentry.Defaults(), nil)
	rep := r.Pass(context.Background())

	if len(rep.Nudged) != 0 || len(f.nudges) != 0 {
		t.Fatalf("a finished list was nudged: %+v", f.nudges)
	}
	if len(f.events) != 0 {
		t.Fatalf("a finished list left a trail: %+v", f.events)
	}
}

// A turn in flight is already working. Queueing a continuation behind it is not
// help, it is a second voice in the same conversation.
func TestPassSkipsABusySession(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
	}}
	f.busy["ses_1"] = true
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}

	r := sentry.New(f.deps(), sentry.Defaults(), nil)
	rep := r.Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudged a busy session: %+v", f.nudges)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "busy" {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

// A turn that ended seconds ago may be followed by the person's own next message.
// A nudge that lands first makes the bot look like it is arguing with itself.
func TestPassWaitsOutTheCooldown(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-10 * time.Second),
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}

	cfg := sentry.Defaults()
	cfg.Cooldown = time.Minute
	rep := sentry.New(f.deps(), cfg, nil).Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudged inside the cooldown: %+v", f.nudges)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "cooldown" {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

// After the bot has spoken it must not speak again into the same quiet window: a
// turn that fails instantly would otherwise be nudged on the very next tick.
func TestPassRespectsTheGapAfterItsOwnNudge(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}
	f.rounds["ses_1"] = 1
	f.lastNudge["ses_1"] = now.Add(-5 * time.Second)

	cfg := sentry.Defaults()
	cfg.Cooldown = time.Minute
	rep := sentry.New(f.deps(), cfg, nil).Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudged again inside its own cooldown: %+v", f.nudges)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "recent" {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

// The ceiling matters more than any single nudge: a model that cannot finish a
// list will not finish it on the tenth prompting, and the bot stops rather than
// spending money to prove it.
func TestPassStopsAtTheNudgeCeiling(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}
	f.rounds["ses_1"] = 3
	f.lastNudge["ses_1"] = now.Add(-time.Hour)

	cfg := sentry.Defaults()
	cfg.MaxNudges = 3
	r := sentry.New(f.deps(), cfg, nil)
	rep := r.Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudged past the ceiling: %+v", f.nudges)
	}
	// It is not a skip with a reason to repeat every tick: the trail already says
	// what happened, and saying it again would fill the record with one sentence.
	if len(rep.Nudged) != 0 {
		t.Fatalf("nudged = %+v", rep.Nudged)
	}
}

// A quest drives its own turns until a judge of code says the spec is met. A nudge
// into one would be a second voice deciding when the work continues.
func TestPassSkipsAQuestSession(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
		Quest: &core.QuestState{Spec: "spec.md"},
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}

	rep := sentry.New(f.deps(), sentry.Defaults(), nil).Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudged a quest session: %+v", f.nudges)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "quest" {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

// A delivery that fails is recorded as a failure with its reason, not silently
// dropped: the trail is the only place this bot explains itself.
func TestPassRecordsADeliveryFailure(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	f.sessions = []core.Session{{
		ID: "ses_1", Title: "构建页面", Status: core.StatusIdle, UpdatedAt: now.Add(-time.Hour),
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}
	f.nudgeErr = context.DeadlineExceeded

	rep := sentry.New(f.deps(), sentry.Defaults(), nil).Pass(context.Background())

	if len(f.nudges) != 0 {
		t.Fatalf("nudges = %+v", f.nudges)
	}
	if len(f.events) != 1 || f.events[0].Kind != core.SentryFailed {
		t.Fatalf("trail = %+v", f.events)
	}
	if len(rep.Skipped) != 1 || !contains(rep.Skipped[0].Reason, "delivery") {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

// Disabled means disabled: no listing, no trail, no spending.
func TestDisabledPassDoesNothing(t *testing.T) {
	f := newFake(time.Now())
	f.sessions = []core.Session{{
		ID: "ses_1", Status: core.StatusIdle, UpdatedAt: time.Now().Add(-time.Hour),
	}}
	f.tasks["ses_1"] = []core.Task{{ID: "t1", Status: core.TaskPending}}

	cfg := sentry.Defaults()
	cfg.Enabled = false
	rep := sentry.New(f.deps(), cfg, nil).Pass(context.Background())

	if rep.Scanned != 0 || len(f.nudges) != 0 {
		t.Fatalf("a disabled bot did work: %+v", rep)
	}
}

// The listing is bounded and newest first, so a machine storing thousands of
// conversations does not turn one tick into a full scan.
func TestPassReadsTheNewestFirstAndStops(t *testing.T) {
	now := time.Now()
	f := newFake(now)
	for i := 0; i < 5; i++ {
		f.sessions = append(f.sessions, core.Session{
			ID:        "ses_" + string(rune('a'+i)),
			Status:    core.StatusIdle,
			UpdatedAt: now.Add(-time.Duration(i) * time.Minute),
		})
	}
	cfg := sentry.Defaults()
	cfg.MaxSessions = 2
	cfg.Cooldown = 0
	rep := sentry.New(f.deps(), cfg, nil).Pass(context.Background())

	if rep.Scanned != 2 {
		t.Fatalf("scanned = %d, want 2", rep.Scanned)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
