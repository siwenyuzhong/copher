package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/store"
	"copher/internal/tool"
	"copher/internal/undo"
)

// fakeHost is the smallest thing runTools can be pointed at: it records what the
// engine persisted and approves every call, so the scheduling under test is the
// engine's and not a permission layer's.
type fakeHost struct {
	mu      sync.Mutex
	id      string
	workdir string
	updates int
	// msgs is what the session already holds, which is what a duplicate call is
	// matched against. Nil keeps every existing wave assertion history-blind.
	msgs []*core.Message
	// last is the newest copy the engine handed out, exactly as the actor keeps one.
	last *core.Message
	// denyActions refuses those actions the way a permission rule does, so a test can
	// see which half of a turn the permission layer took away before anything ran.
	denyActions map[string]bool
	// deltas and snaps are the two things a concurrency assertion needs to be able to
	// see at all: what the engine streamed, and what the durable copy looked like at
	// each publish. Both stay nil unless a test asks for them.
	deltas []toolDelta
	snaps  []*core.Message
	// skillLine marks the session as a background skill's execution line, where the
	// body's own @ids are documentation rather than new requests.
	skillLine bool
}

// toolDelta is one EvToolDelta as the engine emitted it, with the clock reading it
// was emitted at — which is what lets a test say "this call was reported running at
// this moment" instead of merely "it ended in this state".
type toolDelta struct {
	callID string
	state  string
	at     time.Time
}

func (h *fakeHost) ID() string { return h.id }
func (h *fakeHost) Meta() core.Session {
	return core.Session{ID: h.id, Status: core.StatusRunning, SkillLine: h.skillLine}
}
func (h *fakeHost) Messages() []*core.Message   { return h.msgs }
func (h *fakeHost) Workdir() string             { return h.workdir }
func (h *fakeHost) AppendMessage(*core.Message) {}
func (h *fakeHost) UpdateMessage(m *core.Message) {
	// The actor clones the message before it takes its own lock, so a sibling job
	// finishing a part while this copy is read is a race the engine has to own.
	// Cloning here is what lets -race see it: a host that only counted updates could
	// never report one.
	cp := m.Clone()
	h.mu.Lock()
	h.updates++
	h.last = cp
	// The clone is what makes this safe to keep: the engine is still writing parts
	// for its siblings, and a snapshot of a message nobody has finished is exactly
	// the copy a reconnecting client would get.
	h.snaps = append(h.snaps, cp)
	h.mu.Unlock()
}
func (h *fakeHost) SetStatus(string)    {}
func (h *fakeHost) SetTitle(string)     {}
func (h *fakeHost) AddUsage(core.Usage) {}
func (h *fakeHost) Emit(evType string, data any) {
	if evType != core.EvToolDelta {
		return
	}
	d, ok := data.(map[string]any)
	if !ok {
		return
	}
	callID, _ := d["callID"].(string)
	state, _ := d["state"].(string)
	h.mu.Lock()
	h.deltas = append(h.deltas, toolDelta{callID: callID, state: state, at: time.Now()})
	h.mu.Unlock()
}
func (h *fakeHost) Save(string, any)                     {}
func (h *fakeHost) Events() []core.Event                 { return nil }
func (h *fakeHost) Delta(string, string, string, string) {}
func (h *fakeHost) Ask(_ context.Context, check core.PermissionCheck) (core.Decision, error) {
	if h.denyActions[check.Action] {
		return core.DecisionOnce, fmt.Errorf("permission denied by policy: %s", check.Action)
	}
	return core.DecisionOnce, nil
}
func (h *fakeHost) Form(context.Context, *core.Form) (map[string]any, error) {
	return nil, fmt.Errorf("no form on this host")
}
func (h *fakeHost) Spawn(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
	return core.SpawnResult{}, fmt.Errorf("no subagents on this host")
}
func (h *fakeHost) TakeSteers() []core.Prompt { return nil }

// tracker is the observation the wave assertions need: an ordered event log, and the
// highest number of jobs in flight at the same moment.
type tracker struct {
	mu         sync.Mutex
	events     []string
	live       int
	maxLive    int
	overlapped map[string]bool
	timedOut   []string
}

func (tr *tracker) start(name string) {
	tr.mu.Lock()
	tr.events = append(tr.events, "start:"+name)
	tr.live++
	if tr.live > tr.maxLive {
		tr.maxLive = tr.live
	}
	tr.mu.Unlock()
}

func (tr *tracker) end(name string) {
	tr.mu.Lock()
	tr.events = append(tr.events, "end:"+name)
	tr.live--
	tr.mu.Unlock()
}

// note records whether a job saw its wave-mates start before it finished.
func (tr *tracker) note(name string, did bool) {
	tr.mu.Lock()
	if did {
		tr.overlapped[name] = true
	} else {
		tr.timedOut = append(tr.timedOut, name)
	}
	tr.mu.Unlock()
}

func (tr *tracker) log() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]string(nil), tr.events...)
}

func (tr *tracker) peak() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.maxLive
}

// rendezvous makes every member of a wave wait until all of them have started. It is
// the only way to prove concurrency rather than merely fail to disprove it: a serial
// executor would satisfy every ordering assertion below on its own.
type rendezvous struct {
	mu     sync.Mutex
	n      int
	target int
	ready  chan struct{}
}

func newRendezvous(target int) *rendezvous {
	return &rendezvous{target: target, ready: make(chan struct{})}
}

func (rv *rendezvous) arrive() bool {
	rv.mu.Lock()
	rv.n++
	if rv.n == rv.target {
		select {
		case <-rv.ready:
		default:
			close(rv.ready)
		}
	}
	rv.mu.Unlock()
	select {
	case <-rv.ready:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// editTool is one mutating call on one file. Its action decides whether planWaves may
// share a wave with it, and its rendezvous decides whether it can prove it did.
type editTool struct {
	name    string
	action  string
	mutates bool
	rv      *rendezvous
	tr      *tracker
	delay   time.Duration
	always  error
}

func (w *editTool) Name() string        { return w.name }
func (w *editTool) Description() string { return w.name }
func (w *editTool) Schema() json.RawMessage {
	// "command" is here so a fake shell can carry an acceptance command through the
	// engine's argument check, which rejects anything the schema does not name.
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"command":{"type":"string"}}}`)
}
func (w *editTool) Mutating() bool { return w.mutates }

func (w *editTool) Authorize(input json.RawMessage) (string, []string, error) {
	var v struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &v); err != nil {
		return "", nil, err
	}
	if v.Path == "" {
		return w.action, nil, nil
	}
	return w.action, []string{v.Path}, nil
}

func (w *editTool) Execute(ctx context.Context, env *tool.Env, input json.RawMessage) (tool.Result, error) {
	var v struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &v); err != nil {
		return tool.Result{}, err
	}
	w.tr.start(w.name)
	defer w.tr.end(w.name)
	if w.rv != nil {
		w.tr.note(w.name, w.rv.arrive())
	}
	if w.delay > 0 {
		select {
		case <-time.After(w.delay):
		case <-ctx.Done():
			return tool.Result{}, ctx.Err()
		}
	}
	if w.always != nil {
		return tool.Result{}, w.always
	}
	if w.mutates && w.action == "edit" && v.Path != "" {
		if err := writeWhole(filepath.Join(env.Workdir, v.Path), w.name); err != nil {
			return tool.Result{}, err
		}
	}
	return tool.Result{Output: w.name + " did it"}, nil
}

func writeWhole(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func readWhole(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func waveEngine(t *testing.T, parallel int, cfgExtra func(*config.Config)) (*Engine, *config.Config) {
	t.Helper()
	cfg := &config.Config{Limits: config.Limits{MaxParallelTools: parallel, ToolOutputBytes: 1 << 20}}
	if cfgExtra != nil {
		cfgExtra(cfg)
	}
	return &Engine{cfg: cfg}, cfg
}

func waveCall(id, name, path string) *core.Part {
	return &core.Part{
		ID:   id,
		Type: core.PartTool,
		Tool: &core.ToolPart{
			CallID:   "call_" + id,
			Name:     name,
			RawInput: `{"path":` + jsonEncode(path) + `}`,
			State:    core.StateStreaming,
		},
	}
}

func jsonEncode(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// The plan is only a plan until the executor runs it. This is the half that says what
// the plan is worth: three edits to three files really do start together, the job that
// cannot share a wave really does wait for all three, and the read-only call that ran
// first really was finished before any write started.
func TestWavesRunConcurrentlyAndWaitForEachOther(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	rv := newRendezvous(3)
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_waves", workdir: dir}

	a := &editTool{name: "edit_a", action: "edit", mutates: true, rv: rv, tr: tr}
	b := &editTool{name: "edit_b", action: "edit", mutates: true, rv: rv, tr: tr}
	c := &editTool{name: "edit_c", action: "edit", mutates: true, rv: rv, tr: tr}
	exclusive := &editTool{name: "shell", action: "shell", mutates: true, tr: tr, delay: 10 * time.Millisecond}
	read := &editTool{name: "read", action: "read", mutates: false, tr: tr, delay: 20 * time.Millisecond}

	registry := map[string]tool.Tool{
		"edit_a": a, "edit_b": b, "edit_c": c, "shell": exclusive, "read": read,
	}
	// The model asked for the shell second, between two of the edits. planWaves moves
	// it to its own later wave, and this is where that gets checked.
	calls := []*core.Part{
		waveCall("p1", "read", "a.txt"),
		waveCall("p2", "edit_a", "a.txt"),
		waveCall("p3", "shell", ""),
		waveCall("p4", "edit_b", "b.txt"),
		waveCall("p5", "edit_c", "c.txt"),
	}
	asst := &core.Message{ID: "msg_1", Role: core.RoleAssistant, Parts: calls}

	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if len(tr.timedOut) > 0 {
		t.Fatalf("these jobs never saw a wave-mate start, so the wave ran serially: %v", tr.timedOut)
	}
	for _, name := range []string{"edit_a", "edit_b", "edit_c"} {
		if !tr.overlapped[name] {
			t.Fatalf("%s reported no overlap", name)
		}
	}

	events := tr.log()
	pos := map[string]int{}
	for i, e := range events {
		pos[e] = i
	}
	lastEditEnd := -1
	for _, name := range []string{"edit_a", "edit_b", "edit_c"} {
		if end, ok := pos["end:"+name]; ok && end > lastEditEnd {
			lastEditEnd = end
		}
	}
	startShell, ok := pos["start:shell"]
	if !ok {
		t.Fatalf("the exclusive job never ran: %v", events)
	}
	if startShell < lastEditEnd {
		t.Fatalf("the exclusive job started at %d while a wave-mate was still running until %d: %v",
			startShell, lastEditEnd, events)
	}
	if pos["end:read"] > pos["start:edit_a"] || pos["end:read"] > pos["start:edit_b"] || pos["end:read"] > pos["start:edit_c"] {
		t.Fatalf("a read-only call was still running when the mutating phase began: %v", events)
	}
	// Three in one wave, and never a fourth alongside the exclusive one.
	if peak := tr.peak(); peak != 3 {
		t.Fatalf("peak concurrency = %d, want exactly the three-file wave: %v", peak, events)
	}

	for _, p := range calls {
		if p.Tool.State != core.StateDone {
			t.Fatalf("%s ended in state %q with %q", p.Tool.Name, p.Tool.State, p.Tool.Error)
		}
	}
	// The copy the actor ends up holding is the one the interface streams and the
	// transcript reads, so the last publish has to carry every finished part.
	h.mu.Lock()
	last := h.last
	h.mu.Unlock()
	if last == nil {
		t.Fatal("the engine never published an update")
	}
	for _, p := range last.Parts {
		if p.Tool.State != core.StateDone {
			t.Fatalf("the published copy showed %s in state %q", p.Tool.Name, p.Tool.State)
		}
	}
	if got := readWhole(dir + "/a.txt"); got != "edit_a" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := readWhole(dir + "/b.txt"); got != "edit_b" {
		t.Fatalf("b.txt = %q", got)
	}
}

// A wave wider than the configured ceiling has to be throttled rather than deadlocked:
// jobs wait for a slot, and every one of them still runs and still finishes.
func TestWaveRespectsTheParallelCeiling(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	dir := t.TempDir()
	e, _ := waveEngine(t, 2, nil)
	h := &fakeHost{id: "ses_cap", workdir: dir}

	registry := map[string]tool.Tool{}
	var calls []*core.Part
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("edit_%d", i)
		registry[name] = &editTool{name: name, action: "edit", mutates: true, tr: tr, delay: 5 * time.Millisecond}
		path := fmt.Sprintf("f%d.txt", i)
		calls = append(calls, waveCall(fmt.Sprintf("p%d", i), name, path))
	}
	asst := &core.Message{ID: "msg_2", Role: core.RoleAssistant, Parts: calls}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.runTools(ctx, h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	for _, p := range calls {
		if p.Tool.State != core.StateDone {
			t.Fatalf("%s ended in state %q: %q", p.Tool.Name, p.Tool.State, p.Tool.Error)
		}
	}
	if peak := tr.peak(); peak > 2 {
		t.Fatalf("peak concurrency %d exceeded the configured ceiling of 2", peak)
	} else if peak < 2 {
		t.Fatalf("five disjoint edits with a ceiling of 2 never ran two at once: peak %d", peak)
	}
	for i := 0; i < 5; i++ {
		want := fmt.Sprintf("edit_%d", i)
		if got := readWhole(filepath.Join(dir, fmt.Sprintf("f%d.txt", i))); got != want {
			t.Fatalf("f%d.txt = %q, want %q", i, got, want)
		}
	}
}

// A failing call must not strand the wave it belonged to: its siblings still run, and
// the failure stays a tool result rather than becoming an aborted turn.
func TestFailingJobDoesNotStrandItsWave(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_fail", workdir: dir}

	rv := newRendezvous(2)
	good := &editTool{name: "edit_good", action: "edit", mutates: true, rv: rv, tr: tr}
	bad := &editTool{name: "edit_bad", action: "edit", mutates: true, rv: rv, tr: tr,
		always: fmt.Errorf("this tool always fails")}
	late := &editTool{name: "edit_late", action: "edit", mutates: true, tr: tr}

	registry := map[string]tool.Tool{"edit_good": good, "edit_bad": bad, "edit_late": late}
	calls := []*core.Part{
		waveCall("p1", "edit_good", "g.txt"),
		waveCall("p2", "edit_bad", "b.txt"),
		waveCall("p3", "edit_late", "l.txt"),
	}
	asst := &core.Message{ID: "msg_3", Role: core.RoleAssistant, Parts: calls}

	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("a tool failure must not abort the turn: %v", err)
	}
	if calls[1].Tool.State != core.StateError {
		t.Fatalf("the failing call ended in %q", calls[1].Tool.State)
	}
	if calls[1].Tool.Error == "" {
		t.Fatal("the model got no reason for the failure")
	}
	for _, i := range []int{0, 2} {
		if calls[i].Tool.State != core.StateDone {
			t.Fatalf("a sibling of the failure ended in %q: its wave was abandoned", calls[i].Tool.State)
		}
	}
	if readWhole(dir+"/g.txt") != "edit_good" || readWhole(dir+"/l.txt") != "edit_late" {
		t.Fatal("the wave that kept running did not write its files")
	}
}

// One wave is one undo group: the journal read every file before its wave wrote it,
// and reverting takes all of them back together.
func TestWaveIsUndoneAsOneGroup(t *testing.T) {
	dir := t.TempDir()
	if err := writeWhole(filepath.Join(dir, "a.txt"), "before a"); err != nil {
		t.Fatal(err)
	}
	if err := writeWhole(filepath.Join(dir, "b.txt"), "before b"); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(filepath.Join(dir, "copher.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	defer st.Close()

	tr := &tracker{overlapped: map[string]bool{}}
	cfgExtra := func(cfg *config.Config) {
		cfg.Undo.Enabled = true
		cfg.Undo.MaxBytes = 1 << 20
		cfg.Undo.Depth = 10
	}
	e, cfg := waveEngine(t, 8, cfgExtra)
	e.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	e.undo = undo.New(st, cfg)
	h := &fakeHost{id: "ses_snap", workdir: dir}

	rv := newRendezvous(2)
	a := &editTool{name: "edit_a", action: "edit", mutates: true, rv: rv, tr: tr}
	b := &editTool{name: "edit_b", action: "edit", mutates: true, rv: rv, tr: tr}
	registry := map[string]tool.Tool{"edit_a": a, "edit_b": b}
	calls := []*core.Part{waveCall("p1", "edit_a", "a.txt"), waveCall("p2", "edit_b", "b.txt")}
	asst := &core.Message{ID: "msg_4", Role: core.RoleAssistant, Parts: calls}

	ub := e.undo.Begin(h.ID(), dir, "one wave")
	if _, err := e.runTools(context.Background(), h, asst, calls, registry, ub); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if err := ub.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if got := readWhole(filepath.Join(dir, "a.txt")); got != "edit_a" {
		t.Fatalf("a.txt = %q, the wave did not write", got)
	}

	res, err := e.undo.Undo(context.Background(), h.ID(), false)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("undo reverted %v, want both files of the wave", res.Files)
	}
	if got := readWhole(filepath.Join(dir, "a.txt")); got != "before a" {
		t.Fatalf("after undo a.txt = %q, want the reading the snapshot took before the wave", got)
	}
	if got := readWhole(filepath.Join(dir, "b.txt")); got != "before b" {
		t.Fatalf("after undo b.txt = %q", got)
	}
}

var _ tool.Tool = (*editTool)(nil)
