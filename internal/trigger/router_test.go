package trigger

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

// fakeStore keeps every write a record gets — the intake one through
// InsertTriggerIfAbsent, the outcome ones through SaveTrigger — so a test can watch
// it travel received → acted/ignored/error the way the real upsert does.
type fakeStore struct {
	mu     sync.Mutex
	saved  []core.Trigger
	byKey  map[string]string
	byID   map[string]core.Trigger
	latest string
	// latestID is the thread LatestTriggerSession answers for, so a test can name the
	// sticky route rather than arrange it.
	latestID string
}

// InsertTriggerIfAbsent is the fake's copy of the promise the real store keeps with a
// partial unique index: one (source, dedup) names one event, and a second posting is
// answered with the record of the one that got there first — as it stands now, which
// is the outcome the first posting reached rather than the intake snapshot the key was
// written under.
func (f *fakeStore) InsertTriggerIfAbsent(_ context.Context, t core.Trigger) (core.Trigger, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.Dedup != "" {
		key := t.Source + "\x00" + t.Dedup
		if id, ok := f.byKey[key]; ok {
			return f.byID[id], true, nil
		}
		if f.byKey == nil {
			f.byKey = map[string]string{}
		}
		f.byKey[key] = t.ID
	}
	f.remember(t)
	return t, false, nil
}

func (f *fakeStore) SaveTrigger(_ context.Context, t core.Trigger) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remember(t)
	return nil
}

// remember is the one write both methods make: the log a test reads back, and the
// current state of the row keyed by id.
func (f *fakeStore) remember(t core.Trigger) {
	f.saved = append(f.saved, t)
	if f.byID == nil {
		f.byID = map[string]core.Trigger{}
	}
	f.byID[t.ID] = t
}

func (f *fakeStore) ListTriggers(_ context.Context, source string, limit int) ([]core.Trigger, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Trigger
	for _, t := range f.saved {
		if source != "" && t.Source != source {
			continue
		}
		out = append([]core.Trigger{t}, out...)
	}
	return out, nil
}

func (f *fakeStore) LatestTriggerSession(_ context.Context, _, thread string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if thread == f.latestID {
		return f.latest, nil
	}
	return "", nil
}

func (f *fakeStore) last() core.Trigger {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.saved) == 0 {
		return core.Trigger{}
	}
	return f.saved[len(f.saved)-1]
}

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved)
}

type promptCall struct {
	sessionID string
	prompt    core.Prompt
}

type fakeSessions struct {
	mu      sync.Mutex
	prompts []promptCall
	created []session.CreateInput
	failIDs map[string]bool // session IDs that refuse prompts: deleted conversations
}

func (f *fakeSessions) Create(_ context.Context, in session.CreateInput) (core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, in)
	return core.Session{ID: "ses_" + in.Title}, nil
}

func (f *fakeSessions) Prompt(_ context.Context, sid string, p core.Prompt) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failIDs[sid] {
		return errors.New("session is gone")
	}
	f.prompts = append(f.prompts, promptCall{sessionID: sid, prompt: p})
	return nil
}

func (f *fakeSessions) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

type fakeDecider struct {
	act    bool
	reason string
	err    error
	calls  int
}

func (f *fakeDecider) Decide(context.Context, core.Trigger) (bool, string, error) {
	f.calls++
	return f.act, f.reason, f.err
}

func testConfig(policy map[string]string) *config.Config {
	cfg := config.Default()
	cfg.Triggers = config.Triggers{Enabled: true, Model: "mock/judge", Policy: policy}
	return cfg
}

func newRouter(st *fakeStore, s *fakeSessions, d Decider, policy map[string]string) *Router {
	return NewRouter(st, s, d, testConfig(policy))
}

// 已登记的来源配 allow：直通会话，不花一次模型调用。
func TestIngestAllowPolicyRoutesWithoutModel(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	decider := &fakeDecider{}
	router := newRouter(store, sessions, decider, map[string]string{"alert": core.TriggerPolicyAllow})
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "node-3 磁盘 95%"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerActed {
		t.Fatalf("record = %+v", got)
	}
	if decider.calls != 0 {
		t.Fatal("an allow policy must not spend a model call")
	}
	if len(sessions.created) != 1 || sessions.created[0].Title != "trigger: alert" {
		t.Fatalf("created = %+v", sessions.created)
	}
	if len(sessions.prompts) != 1 {
		t.Fatalf("prompts = %v", sessions.prompts)
	}
	p := sessions.prompts[0].prompt
	if p.Delivery != "queue" {
		t.Fatalf("delivery = %q", p.Delivery)
	}
	if p.Text != "[trigger:alert]\nnode-3 磁盘 95%" {
		t.Fatalf("prompt text = %q", p.Text)
	}
	// The row moves received → acted, and both writes happened.
	if store.count() != 2 || store.saved[0].Status != core.TriggerReceived || got.SessionID == "" {
		t.Fatalf("saved = %+v final = %+v", store.saved, got)
	}
	if got.ID == "" || got.CreatedAt.IsZero() {
		t.Fatalf("intake did not fill the record: %+v", got)
	}
}

// ignore 策略在判定之前就拦截：记录仍在，会话没有。
func TestIngestPolicyIgnoreSkipsEverything(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	decider := &fakeDecider{act: true}
	router := newRouter(store, sessions, decider, map[string]string{"notify": core.TriggerPolicyIgnore})
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "notify", Text: "每日构建完成"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerIgnored || got.Reason != "策略" {
		t.Fatalf("record = %+v", got)
	}
	if decider.calls != 0 || sessions.count() != 0 {
		t.Fatal("ignored event must not reach model or sessions")
	}
	if store.count() != 2 {
		t.Fatalf("the verdict must be recorded too, saves=%d", store.count())
	}
}

// 未登记的来源默认 candidate：小模型说了算，ACT 的理由写进记录。
func TestIngestCandidateModelActs(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	router := newRouter(store, sessions, &fakeDecider{act: true, reason: "构建失败值得查"}, nil)
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "webhook", Text: "build #7 failed"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerActed || got.Reason != "构建失败值得查" {
		t.Fatalf("record = %+v", got)
	}
	if sessions.count() != 1 {
		t.Fatalf("prompts = %d", sessions.count())
	}
}

// 模型判 IGNORE：事件被记录，不进会话。
func TestIngestCandidateModelIgnores(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	router := newRouter(store, sessions, &fakeDecider{act: false, reason: "只是例行心跳"}, nil)
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "webhook", Text: "heartbeat ok"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerIgnored || got.Reason != "只是例行心跳" {
		t.Fatalf("record = %+v", got)
	}
	if sessions.count() != 0 {
		t.Fatal("an ignored event must not deliver prompts")
	}
}

// 显式 candidate 策略与默认走同一条判定路。
func TestIngestExplicitCandidatePolicy(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	decider := &fakeDecider{act: true, reason: "r"}
	router := newRouter(store, sessions, decider, map[string]string{"alert": core.TriggerPolicyCandidate})
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerActed || decider.calls != 1 {
		t.Fatalf("record = %+v calls = %d", got, decider.calls)
	}
}

// candidate 但没有判定器（模型没配好也不会走到这里，防御性检查）：记录成 error，事件不丢。
func TestIngestWithoutDeciderIsAnErrorNotADrop(t *testing.T) {
	store := &fakeStore{}
	router := newRouter(store, &fakeSessions{}, nil, nil)
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "webhook", Text: "x"})
	if err != nil {
		t.Fatalf("a recorded error is not an ingest error: %v", err)
	}
	if got.Status != core.TriggerError || !strings.Contains(got.Reason, "no decider") {
		t.Fatalf("record = %+v", got)
	}
}

// 模型故障不丢事件：webhook 端拿到的仍是 200 加一条 status=error 的记录。
func TestIngestDeciderErrorKeepsTheEvent(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	router := newRouter(store, sessions, &fakeDecider{err: errors.New("provider unavailable")}, nil)
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "webhook", Text: "x"})
	if err != nil {
		t.Fatalf("decider errors must not be ingest errors: %v", err)
	}
	if got.Status != core.TriggerError || got.Reason != "provider unavailable" {
		t.Fatalf("record = %+v", got)
	}
	if sessions.count() != 0 {
		t.Fatal("a failed judgement must not reach sessions")
	}
}

// 记录本身写不进去才是 Ingest 的错误。
func TestIngestStoreErrorFails(t *testing.T) {
	router := NewRouter(&failingStore{}, &fakeSessions{}, &fakeDecider{}, testConfig(nil))
	if _, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "x"}); err == nil {
		t.Fatal("expected store error to fail ingest")
	}
}

type failingStore struct{ fakeStore }

func (f *failingStore) SaveTrigger(context.Context, core.Trigger) error {
	return errors.New("disk full")
}

// 同一来源线程复用最近的会话；线程不同则各开各的。
func TestIngestStickySessionReuse(t *testing.T) {
	store := &fakeStore{latest: "ses_existing", latestID: "node-3"}
	sessions := &fakeSessions{}
	router := newRouter(store, sessions, &fakeDecider{act: true, reason: "r"}, map[string]string{"alert": core.TriggerPolicyAllow})
	first, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Thread: "node-3", Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if first.SessionID != "ses_existing" {
		t.Fatalf("session = %q, want the sticky one", first.SessionID)
	}
	if len(sessions.created) != 0 {
		t.Fatal("the sticky session must not be recreated")
	}
	p := sessions.prompts[0].prompt
	if p.Text != "[trigger:alert/node-3]\na" {
		t.Fatalf("prompt text = %q", p.Text)
	}
	// Another thread has no sticky answer and opens its own session.
	second, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Thread: "node-4", Text: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if second.SessionID == first.SessionID {
		t.Fatal("a different thread must open a new session")
	}
	if len(sessions.created) != 1 || sessions.created[0].Title != "trigger: alert/node-4" {
		t.Fatalf("created = %+v", sessions.created)
	}
	if sessions.created[0].Location != "" {
		t.Fatalf("location = %q, want the workspace default", sessions.created[0].Location)
	}
}

// 粘性会话已被删除时回退为新会话，事件照达。
func TestIngestStickyFallbackToNewSession(t *testing.T) {
	store := &fakeStore{latest: "ses_dead", latestID: "node-3"}
	sessions := &fakeSessions{failIDs: map[string]bool{"ses_dead": true}}
	router := newRouter(store, sessions, &fakeDecider{}, map[string]string{"alert": core.TriggerPolicyAllow})
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Thread: "node-3", Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerActed || got.SessionID != "ses_trigger: alert/node-3" {
		t.Fatalf("record = %+v", got)
	}
	if len(sessions.created) != 1 || sessions.count() != 1 {
		t.Fatalf("created=%d prompts=%d", len(sessions.created), sessions.count())
	}
}

// 新会话创建后仍投递失败：记录标为 error，而不是假装成功。
func TestIngestPromptFailureAfterCreateMarksError(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{failIDs: map[string]bool{"ses_trigger: alert": true}}
	router := newRouter(store, sessions, &fakeDecider{}, map[string]string{"alert": core.TriggerPolicyAllow})
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "x"})
	if err != nil {
		t.Fatalf("a recorded error is not an ingest error: %v", err)
	}
	if got.Status != core.TriggerError || got.Reason != "session is gone" {
		t.Fatalf("record = %+v", got)
	}
}

// 会话启动失败同样是记录里的事，不是丢事件的理由。
func TestIngestCreateFailureMarksError(t *testing.T) {
	store := &fakeStore{}
	router := NewRouter(store, &failingCreate{}, &fakeDecider{}, testConfig(map[string]string{"alert": core.TriggerPolicyAllow}))
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.TriggerError {
		t.Fatalf("record = %+v", got)
	}
}

type failingCreate struct{ fakeSessions }

func (f *failingCreate) Create(context.Context, session.CreateInput) (core.Session, error) {
	return core.Session{}, errors.New("limit reached")
}

// 入站在客户端断开后仍完成路由：取消 ctx 也要把事件送进会话。
func TestIngestSurvivesClientCancel(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	router := newRouter(store, sessions, &fakeDecider{act: true, reason: "r"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := router.Ingest(ctx, core.Trigger{Source: "webhook", Text: "x"})
	if err != nil {
		t.Fatalf("client cancel must not abort routing: %v", err)
	}
	if got.Status != core.TriggerActed || sessions.count() != 1 {
		t.Fatalf("record = %+v prompts = %d", got, sessions.count())
	}
}

// Ingest 会覆盖调用方塞进来的状态字段：记录的生命从 received 开始。
func TestIngestTakesOverTheStatusField(t *testing.T) {
	store := &fakeStore{}
	router := newRouter(store, &fakeSessions{}, &fakeDecider{act: false, reason: "x"}, nil)
	got, err := router.Ingest(context.Background(), core.Trigger{Source: "s", Text: "x", Status: core.TriggerActed, SessionID: "forged"})
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "" || got.Status == core.TriggerActed {
		t.Fatalf("caller-supplied outcome survived: %+v", got)
	}
}

// List 直接读存储：来源过滤与新旧顺序由存储负责。
func TestListPassesThroughStore(t *testing.T) {
	store := &fakeStore{}
	router := newRouter(store, &fakeSessions{}, &fakeDecider{act: true, reason: "r"}, map[string]string{"alert": core.TriggerPolicyAllow})
	if _, err := router.Ingest(context.Background(), core.Trigger{Source: "alert", Text: "a"}); err != nil {
		t.Fatal(err)
	}
	list, err := router.List(context.Background(), "alert", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Status != core.TriggerActed {
		t.Fatalf("list = %+v", list)
	}
}

// 同一个 dedup 投两次：第二次既不花一次模型判断，也不开第二个会话——它拿回的是第一条
// 的记录本身。发送方重试的是同一个事件，路由就必须把它当同一个事件。
func TestADuplicateEventIsJudgedAndRoutedOnce(t *testing.T) {
	store := &fakeStore{}
	sessions := &fakeSessions{}
	decider := &fakeDecider{act: true, reason: "值得处理"}
	router := newRouter(store, sessions, decider, nil)

	first, err := router.Ingest(context.Background(), core.Trigger{
		Source: "alert", Text: "node-3 磁盘 95%", Dedup: "alert-77",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := router.Ingest(context.Background(), core.Trigger{
		Source: "alert", Text: "node-3 磁盘 95%", Dedup: "alert-77",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.Status != core.TriggerActed {
		t.Fatalf("the retry = %+v, want the first record %+v", second, first)
	}
	if decider.calls != 1 {
		t.Fatalf("the retry cost %d model calls, want the 0 a duplicate costs", decider.calls)
	}
	if n := len(sessions.created); n != 1 {
		t.Fatalf("the retry opened sessions: %d created, want 1", n)
	}
	// The row is written at intake and moved at the outcome: one event, so two writes,
	// not the four two separately-routed events would make.
	if n := store.count(); n != 2 {
		t.Fatalf("%d writes for one event, want the intake and the outcome", n)
	}
}
