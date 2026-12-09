package agent_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/agent"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
	"copher/internal/skills"
	"copher/internal/store"
	"copher/internal/tool"
)

type harness struct {
	cfg *config.Config
	st  *store.SQLite
	mgr *session.Manager
	eng *agent.Engine
	reg *provider.Registry
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_MODEL", "")
	t.Setenv("COPHER_ADDR", "")
	t.Setenv("COPHER_TOKEN", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Limits.MaxSteps = 8
	cfg.Compaction.Auto = false
	cfg.Limits.TurnTimeout = 30 * time.Second

	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	tools := tool.Catalog(nil)
	sc, _ := skills.Load(cfg)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := agent.New(cfg, reg, tools, sc, log)
	mgr := session.NewManager(st, cfg, log)
	// ASK mode floors every mutation; the shared harness answers once so tool
	// round-trips stay silent. Tests that assert on approval behaviour install
	// their own responder and override this one.
	mgr.SetAutoDecision(func(core.PermissionRequest) core.Decision { return core.DecisionOnce })
	eng.SetSpawner(func(ctx context.Context, parent core.Session, name, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		return mgr.Spawn(ctx, parent, name, prompt, opts)
	})
	eng.SetFanOut(func(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) ([]core.SpawnOutcome, error) {
		return mgr.SpawnAll(ctx, parent, tasks, opts, limit), nil
	})
	mgr.SetRunner(eng)
	t.Cleanup(func() {
		mgr.Close()
		st.Close()
	})
	return &harness{cfg: cfg, st: st, mgr: mgr, eng: eng, reg: reg}
}

// A prompt's Context is filed as a synthetic message, not glued onto the user's
// own text. The bubble in the transcript has to stay what the person typed: a
// workgroup brief prepended to "查看天气" reads as them having typed a role table.
func TestPromptContextIsFiledAsSynthetic(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "group"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	brief := "## 工作目录（最高优先级）\n所有读写与命令都必须限定在这个目录：/tmp/wg"
	if err := a.Prompt(ctx, core.Prompt{Text: "查看天气", Context: brief}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}

	msgs := a.Messages()
	if len(msgs) < 2 {
		t.Fatalf("messages = %d", len(msgs))
	}
	if msgs[0].Role != core.RoleUser || textOf(msgs[0]) != "查看天气" {
		t.Fatalf("the user message must stay exactly what was typed: %q", textOf(msgs[0]))
	}
	if msgs[1].Role != core.RoleSynthetic || !strings.Contains(textOf(msgs[1]), "/tmp/wg") {
		t.Fatalf("the brief should follow as a synthetic message: %#v", msgs[1])
	}
}

func TestFakeProviderToolRoundTrip(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "smoke"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Status; got != core.StatusIdle {
		t.Fatalf("status = %s", got)
	}

	msgs := a.Messages()
	if len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3", len(msgs))
	}
	if msgs[0].Role != core.RoleUser || !strings.Contains(msgs[0].Parts[0].Text, "list files") {
		t.Fatalf("user message = %#v", msgs[0])
	}
	var toolPart *core.Part
	for _, p := range msgs[1].Parts {
		if p.Type == core.PartTool {
			toolPart = p
		}
	}
	if toolPart == nil || toolPart.Tool == nil || toolPart.Tool.Name != "glob" {
		t.Fatalf("tool part = %#v", toolPart)
	}
	if toolPart.Tool.State != core.StateDone {
		t.Fatalf("tool state = %s (%s)", toolPart.Tool.State, toolPart.Tool.Error)
	}
	final := msgs[len(msgs)-1]
	if final.Role != core.RoleAssistant || !strings.Contains(textOf(final), "Tool finished") {
		t.Fatalf("final = %#v", final)
	}
	last, err := h.st.LastSeq(ctx, meta.ID)
	if err != nil || last == 0 {
		t.Fatalf("last seq = %d err=%v", last, err)
	}

	// Reload from persistence through a fresh manager.
	h.mgr.Close()
	mgr2 := session.NewManager(h.st, h.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer mgr2.Close()
	a2, err := mgr2.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(a2.Messages()); got != 3 {
		t.Fatalf("reloaded messages = %d", got)
	}
}

func TestConcurrentSessions(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	const n = 100
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "concurrent"})
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		ids[i] = meta.ID
	}

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			a, err := h.mgr.Get(ctx, id)
			if err != nil {
				errs <- err
				return
			}
			if err := a.Prompt(ctx, core.Prompt{Text: "list files"}); err != nil {
				errs <- err
				return
			}
			wctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			if err := a.WaitIdle(wctx); err != nil {
				errs <- err
				return
			}
			if len(a.Messages()) != 3 {
				errs <- errUnexpectedMessages
			}
		}(i, id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := h.mgr.SessionCount(); got != n {
		t.Fatalf("session count = %d", got)
	}
}

var errUnexpectedMessages = errors.New("unexpected message count")

func textOf(m *core.Message) string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == core.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func TestForkAndMove(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "original"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	msgs := a.Messages()
	if len(msgs) != 3 {
		t.Fatalf("messages = %d", len(msgs))
	}

	forked, err := h.mgr.Fork(ctx, meta.ID, session.ForkInput{MessageID: msgs[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if forked.ID == meta.ID {
		t.Fatal("fork reused session id")
	}
	if !strings.HasSuffix(forked.Title, "(fork)") {
		t.Fatalf("fork title = %q", forked.Title)
	}
	fa, err := h.mgr.Get(ctx, forked.ID)
	if err != nil {
		t.Fatal(err)
	}
	fmsgs := fa.Messages()
	if len(fmsgs) != 2 {
		t.Fatalf("fork messages = %d, want 2", len(fmsgs))
	}
	if fmsgs[0].ID == msgs[0].ID || fmsgs[0].SessionID != forked.ID {
		t.Fatalf("fork message identity = %s / %s", fmsgs[0].ID, fmsgs[0].SessionID)
	}
	if len(a.Messages()) != 3 {
		t.Fatal("fork mutated the source session")
	}
	if _, err := h.mgr.Fork(ctx, meta.ID, session.ForkInput{MessageID: "msg_missing"}); err == nil {
		t.Fatal("expected missing message error")
	}

	moveDir := t.TempDir()
	moved, err := h.mgr.Move(ctx, meta.ID, moveDir)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Location != moveDir {
		t.Fatalf("location = %q, want %q", moved.Location, moveDir)
	}
	if got, _ := h.mgr.Get(ctx, meta.ID); got.Meta().Location != moveDir {
		t.Fatalf("persisted location = %q", got.Meta().Location)
	}
	if _, err := h.mgr.Move(ctx, meta.ID, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected missing directory error")
	}
}

type blockingRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.once.Do(func() { close(r.started) })
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestInboxCancelAndBusyMove(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	runner := &blockingRunner{started: make(chan struct{}), release: make(chan struct{})}
	h.mgr.SetRunner(runner)
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "blocked"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}
	if err := a.Prompt(ctx, core.Prompt{ID: "prm_queued", Text: "second"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(a.Inbox()) != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := a.Inbox(); len(got) != 1 || got[0].ID != "prm_queued" {
		t.Fatalf("inbox = %#v", got)
	}
	if _, err := h.mgr.Move(ctx, meta.ID, t.TempDir()); !errors.Is(err, session.ErrBusy) {
		t.Fatalf("move while busy = %v", err)
	}
	if !a.CancelQueued("prm_queued") {
		t.Fatal("queued prompt was not cancelled")
	}
	if len(a.Inbox()) != 0 {
		t.Fatal("inbox not empty after cancel")
	}
	if a.CancelQueued("prm_queued") {
		t.Fatal("cancel should be idempotent-false after removal")
	}
	close(runner.release)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
}
