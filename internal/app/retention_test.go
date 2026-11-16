package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/store"
)

// writeSession stores a session with one durable event per sequence.
func writeSession(t *testing.T, a *App, id, project, status string, updated time.Time, seqs int) {
	t.Helper()
	ctx := context.Background()
	sess := core.Session{
		ID: id, ProjectID: project, Location: "/tmp", Agent: "build", Model: "fa/a",
		Status: status, CreatedAt: updated, UpdatedAt: updated,
	}
	if err := a.Store.SaveSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= seqs; seq++ {
		if err := a.Store.AppendEvent(ctx, id, core.Event{
			Seq: uint64(seq), Type: core.EvNotice, Time: updated,
			Data: map[string]any{"text": "notice"},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func eventCount(t *testing.T, a *App, id string) int {
	t.Helper()
	evs, err := a.Store.Events(context.Background(), id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// The policy has three independent knobs, and a pass that quietly did nothing is
// indistinguishable from one that found nothing to do. So the report is part of the
// feature: these are the numbers an operator reads before trusting the timer.
func TestPruneRunsTheWholePolicyAndReportsIt(t *testing.T) {
	cfg := fakeCfg(t)
	a := newTestApp(t, cfg)
	ctx := context.Background()
	cfg.Project = "prj_me"
	cfg.Retention.Enabled = true
	cfg.Retention.Events = 3
	cfg.Retention.Sessions = time.Hour
	cfg.Retention.Blobs = time.Hour

	now := time.Now().UTC()
	ancient := now.Add(-48 * time.Hour)
	// The long session is a busy one: it is the replay window that should shrink,
	// not the conversation.
	writeSession(t, a, "ses_long", "prj_me", core.StatusIdle, now, 7)
	writeSession(t, a, "ses_recent", "prj_me", core.StatusIdle, now, 2)
	writeSession(t, a, "ses_stale", "prj_me", core.StatusIdle, ancient, 2)
	writeSession(t, a, "ses_other", "prj_neighbour", core.StatusIdle, ancient, 2)
	writeSession(t, a, "ses_running", "prj_me", core.StatusRunning, ancient, 2)

	_, blobPath, err := a.Blobs.Put([]byte("the full text of a truncated tool result"))
	if err != nil {
		t.Fatal(err)
	}
	aged := now.Add(-6 * time.Hour)
	if err := os.Chtimes(blobPath, aged, aged); err != nil {
		t.Fatal(err)
	}

	r, err := a.Prune(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.Disabled {
		t.Fatal("an enabled policy reported itself disabled")
	}
	// Four of the seven events of the long session, one whole session, one spill.
	if r.Events != 4 {
		t.Fatalf("report says %d events, want the 4 beyond the window", r.Events)
	}
	if r.Sessions != 1 {
		t.Fatalf("report says %d sessions, want ses_stale only", r.Sessions)
	}
	if r.BlobFiles != 1 || r.BlobBytes <= 0 {
		t.Fatalf("report says %d blobs / %d bytes, want the one aged file", r.BlobFiles, r.BlobBytes)
	}

	if n := eventCount(t, a, "ses_long"); n != 3 {
		t.Fatalf("long session kept %d events, want the newest 3", n)
	}
	if n := eventCount(t, a, "ses_recent"); n != 2 {
		t.Fatalf("a short session lost events: %d", n)
	}
	if _, err := a.Store.GetSession(ctx, "ses_stale"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the idle session survived retention: %v", err)
	}
	if _, err := a.Store.GetSession(ctx, "ses_long"); err != nil {
		t.Fatalf("a session whose window was trimmed got deleted instead: %v", err)
	}
	// The neighbour project and the session that is mid-turn are both untouched:
	// one is not this project's to delete, and the other is not idle.
	if _, err := a.Store.GetSession(ctx, "ses_other"); err != nil {
		t.Fatalf("another project's history was deleted: %v", err)
	}
	if _, err := a.Store.GetSession(ctx, "ses_running"); err != nil {
		t.Fatalf("a running session was deleted: %v", err)
	}
	if _, err := os.Stat(blobPath); !os.IsNotExist(err) {
		t.Fatalf("the aged spill file survived: %v", err)
	}
}

// Switching retention off has to mean off: not a pass that deletes at the default
// window because the caller forgot to check the flag.
func TestPruneDoesNothingWhenRetentionIsOff(t *testing.T) {
	cfg := fakeCfg(t)
	a := newTestApp(t, cfg)
	cfg.Project = "prj_me"
	cfg.Retention.Enabled = false
	cfg.Retention.Events = 0
	cfg.Retention.Blobs = 0

	writeSession(t, a, "ses_a", "prj_me", core.StatusIdle, time.Now().UTC().Add(-48*time.Hour), 5)
	_, path, err := a.Blobs.Put([]byte("output"))
	if err != nil {
		t.Fatal(err)
	}
	aged := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(path, aged, aged); err != nil {
		t.Fatal(err)
	}

	r, err := a.Prune(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Disabled {
		t.Fatal("a disabled policy did not say so")
	}
	if r.Events != 0 || r.Sessions != 0 || r.BlobFiles != 0 {
		t.Fatalf("a disabled policy removed something: %+v", r)
	}
	if n := eventCount(t, a, "ses_a"); n != 5 {
		t.Fatalf("events left after a disabled pass: %d", n)
	}
	if _, err := a.Store.GetSession(context.Background(), "ses_a"); err != nil {
		t.Fatalf("session left after a disabled pass: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("blob left after a disabled pass: %v", err)
	}
}

// A process that only exists to answer one question must not prune on its way out,
// so the timer is the only thing that fires the policy.
func TestRetentionWaitsForItsFirstTick(t *testing.T) {
	cfg := fakeCfg(t)
	a := newTestApp(t, cfg)
	cfg.Project = "prj_me"
	cfg.Retention.Enabled = true
	cfg.Retention.Tick = time.Millisecond
	cfg.Retention.Events = 1

	writeSession(t, a, "ses_a", "prj_me", core.StatusIdle, time.Now().UTC(), 5)
	ctx, cancel := context.WithCancel(context.Background())
	a.StartRetention(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if eventCount(t, a, "ses_a") == 1 {
			cancel()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	t.Fatal("the configured tick never ran the policy")
}

// noteHandler keeps every message an App logged, which is the only way a shutdown
// test can tell "the schedule stopped" from "the schedule went on failing quietly".
type noteHandler struct {
	mu   sync.Mutex
	msgs []string
}

func (h *noteHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *noteHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, r.Message)
	return nil
}

func (h *noteHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *noteHandler) WithGroup(string) slog.Handler      { return h }

func (h *noteHandler) seen(msg string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range h.msgs {
		if m == msg {
			return true
		}
	}
	return false
}

func (h *noteHandler) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = nil
}

// The TUI starts this schedule with context.Background(), so no caller can ever
// cancel it: Close is the only thing that can stop it, and it has to stop it before
// the store underneath goes away. A pass that kept ticking would report
// "retention pass failed" for no reason but a shutdown — an error line that reads
// like a damaged database, on the one exit where nothing was damaged.
func TestCloseStopsTheRetentionSchedule(t *testing.T) {
	h := &noteHandler{}
	cfg := fakeCfg(t)
	t.Setenv("COPHER_DB", filepath.Join(t.TempDir(), "app.db"))
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	a, err := New(cfg, slog.New(h))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	cfg.Project = "prj_me"
	cfg.Retention.Enabled = true
	cfg.Retention.Tick = time.Millisecond
	cfg.Retention.Events = 1

	writeSession(t, a, "ses_a", "prj_me", core.StatusIdle, time.Now().UTC(), 5)
	a.StartRetention(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !h.seen("retention") {
		time.Sleep(5 * time.Millisecond)
	}
	if !h.seen("retention") {
		t.Fatal("the schedule never ran a pass, so there is nothing here to stop")
	}

	a.Close()
	h.reset()
	time.Sleep(100 * time.Millisecond)
	if got := h.seen("retention pass failed"); got {
		t.Fatal("retention kept pruning a closed store after Close returned")
	}
	if h.seen("retention") {
		t.Fatal("retention ran another pass after Close returned")
	}
}

// What the schedule promises lives in the context it hands a pass, so the promise is
// checked by catching that argument: a pass must outlive the shutdown signalled
// during it (the mid-DELETE abort this whole change exists to stop) and must still be
// finite (the hang it exists to bound), and once the shutdown has been signalled no
// further pass may open.
func TestRetentionPassIsDetachedButBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	handed := make(chan context.Context, 1)
	release := make(chan struct{})
	var calls atomic.Int64
	exited := make(chan struct{})
	// Every pass reports the context it was handed and then waits here until the test
	// lets it go, which is how one gets caught mid-statement.
	runPass := func(pass context.Context) {
		calls.Add(1)
		select {
		case handed <- pass: // only the first one has anyone listening
		default:
		}
		<-release
	}
	go func() {
		runRetention(ctx, 2*time.Millisecond, runPass)
		close(exited)
	}()

	var passCtx context.Context
	select {
	case passCtx = <-handed:
	case <-time.After(3 * time.Second):
		t.Fatal("the schedule never opened a pass")
	}

	// The shutdown arrives while that pass is mid-statement.
	cancel()
	time.Sleep(30 * time.Millisecond)
	if err := passCtx.Err(); err != nil {
		t.Fatalf("the pass died with the process that scheduled it: %v", err)
	}
	deadline, ok := passCtx.Deadline()
	if !ok {
		t.Fatal("a pass with no deadline can hold a shutdown open forever")
	}
	if left := time.Until(deadline); left <= retentionPassBudget/2 || left > retentionPassBudget {
		t.Fatalf("the pass may run %v, want the whole budget of %v", left, retentionPassBudget)
	}

	// The pass ends on its own terms; the schedule then has to notice it is not being
	// asked for any more and leave, rather than open the next one.
	close(release)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the schedule kept ticking after its context was cancelled")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d passes ran, want the one that was already in flight", got)
	}
}
