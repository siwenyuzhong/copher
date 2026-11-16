package session_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
)

// A child that stops for a person used to stop silently: the relay that carries
// a child's progress forward forwarded three kinds of delta and dropped every
// other event, so an approval request in the child never reached the parent —
// and the parent's turn is blocked on the child, so the whole delegation looked
// like slow work. These tests drive a real Spawn and assert that the parked
// question arrives, carrying the id that answers it.

// parkRunner is a model turn that stops for a person: it asks, and only after an
// answer does it say anything. The decision it gets comes back in its text, so a
// test can prove the id it relayed is the one that actually unblocked it.
type parkRunner struct {
	// form asks a question instead of an approval.
	form bool
}

func (r parkRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	answered := ""
	if r.form {
		answers, err := h.Form(ctx, &core.Form{
			Title:     "选一个方向",
			Questions: []core.FormQuestion{{ID: "q1", Header: "方向", Prompt: "改哪一层"}},
		})
		if err != nil {
			return err
		}
		answered, _ = answers["q1"].(string)
	} else {
		d, err := h.Ask(ctx, core.PermissionCheck{
			Action: "edit", Resources: []string{"src/main.go"}, Title: "改 main.go", CallID: "call_child"})
		if err != nil {
			return err
		}
		answered = string(d)
	}
	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: id.New("prt"), Type: core.PartTool, State: core.StateDone,
				Tool: &core.ToolPart{CallID: id.New("call"), Name: "read",
					RawInput: `{"path":"src/main.go"}`, State: core.StateDone}},
			{ID: id.New("prt2"), Type: core.PartText, Text: ""},
		},
	}
	h.AppendMessage(msg)
	// The answer has to be followed by work: a child that finished the instant
	// it was answered leaves the live trail with it, so the parent never learns
	// the wait ended. What a person answers is a child that goes on doing things.
	text := "答完继续：" + answered
	for i := 0; i < len(text); i += 6 {
		end := i + 6
		if end > len(text) {
			end = len(text)
		}
		h.Delta(msg.ID, msg.Parts[1].ID, "text", text[i:end])
		time.Sleep(5 * time.Millisecond)
	}
	msg.Parts[1].Text = text
	h.UpdateMessage(msg)
	return nil
}

// relayEnv is a delegation whose child parks on a person's answer, with what the
// parent was told collected in order.
type relayEnv struct {
	mgr    *session.Manager
	deltas chan core.SubagentDelta
	spawn  chan error
}

// await waits for the next delta of a kind and skips over anything else, which
// is what the parent does too: the wait is one sentence inside a running feed.
func (r *relayEnv) await(t *testing.T, kind string) core.SubagentDelta {
	t.Helper()
	for {
		select {
		case got := <-r.deltas:
			if got.Kind == kind {
				return got
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the relay never said the child was %s", kind)
			return core.SubagentDelta{}
		}
	}
}

func spawnParked(t *testing.T, r parkRunner) *relayEnv {
	t.Helper()
	e := newEnv(t)
	e.mgr.SetRunner(r)
	parent := parentSession(t, e)
	env := &relayEnv{
		mgr:    e.mgr,
		deltas: make(chan core.SubagentDelta, 64),
		spawn:  make(chan error, 1),
	}
	go func() {
		_, err := e.mgr.Spawn(context.Background(), parent, "general", "干活", core.SpawnOptions{
			RootCallID: "call_root",
			OnDelta:    func(d core.SubagentDelta) { env.deltas <- d },
		})
		env.spawn <- err
	}()
	t.Cleanup(func() {
		// A relay test that failed before answering leaves the child parked; do
		// not let cleanup block on a session waiting for a person.
		select {
		case <-env.spawn:
		case <-time.After(2 * time.Second):
		}
	})
	return env
}

// childActor is the answer door: the relayed session id addresses the child
// exactly the way the HTTP API addresses it.
func (r *relayEnv) childActor(t *testing.T, sessionID string) *session.Actor {
	t.Helper()
	a, err := r.mgr.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("the relayed session id does not address a child: %v", err)
	}
	return a
}

// The approval a child asks for is the parent's news, and the payload has to
// carry what it takes to answer it: which child, which request, what for.
func TestParkedChildApprovalReachesTheParent(t *testing.T) {
	env := spawnParked(t, parkRunner{})
	wait := env.await(t, "waiting")
	if wait.RootCallID != "call_root" {
		t.Fatalf("the wait lost the parent's call: %+v", wait)
	}
	if wait.Agent != "general" || wait.SessionID == "" {
		t.Fatalf("the wait does not say who is asking: %+v", wait)
	}
	payload, _ := wait.Payload.(map[string]any)
	if payload == nil {
		t.Fatalf("the wait carries no payload: %+v", wait)
	}
	if payload["kind"] != "permission" {
		t.Fatalf("a permission relayed as %v", payload["kind"])
	}
	requestID, _ := payload["requestID"].(string)
	if !strings.HasPrefix(requestID, "per_") {
		t.Fatalf("no answerable request id in the wait: %#v", payload)
	}
	summary, _ := payload["summary"].(string)
	if !strings.Contains(summary, "src/main.go") {
		t.Fatalf("the wait does not say what it is for: %q", summary)
	}

	// Answering through the relayed id is the point of the relay. A wrong id
	// would leave the child parked, and the spawn would never return.
	child := env.childActor(t, wait.SessionID)
	if err := child.ReplyPermission(requestID, core.DecisionOnce); err != nil {
		t.Fatalf("could not answer the relayed request: %v", err)
	}

	resume := env.await(t, "resumed")
	if resume.SessionID != wait.SessionID {
		t.Fatalf("the resume named %q, not the child %q", resume.SessionID, wait.SessionID)
	}
	if err := <-env.spawn; err != nil {
		t.Fatalf("the child never finished after the answer: %v", err)
	}
	text := ""
	for _, m := range child.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		for _, p := range m.Parts {
			text += p.Text
		}
	}
	if !strings.Contains(text, string(core.DecisionOnce)) {
		t.Fatalf("the child was answered with something else: %q", text)
	}
}

// A child that stops to ask a question is the same blind spot with a different
// event, so the relay answers it the same way.
func TestParkedChildQuestionReachesTheParent(t *testing.T) {
	env := spawnParked(t, parkRunner{form: true})
	wait := env.await(t, "waiting")
	payload, _ := wait.Payload.(map[string]any)
	if payload["kind"] != "question" {
		t.Fatalf("a form relayed as %v", payload["kind"])
	}
	requestID, _ := payload["requestID"].(string)
	if !strings.HasPrefix(requestID, "frm_") {
		t.Fatalf("no answerable form id in the wait: %#v", payload)
	}
	if summary, _ := payload["summary"].(string); summary != "选一个方向" {
		t.Fatalf("the question came through as %q", summary)
	}
	child := env.childActor(t, wait.SessionID)
	if err := child.ReplyForm(requestID, map[string]any{"q1": "存储层"}); err != nil {
		t.Fatalf("could not answer the relayed form: %v", err)
	}
	env.await(t, "resumed")
	if err := <-env.spawn; err != nil {
		t.Fatalf("the child never finished after the answer: %v", err)
	}
	text := ""
	for _, m := range child.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		for _, p := range m.Parts {
			text += p.Text
		}
	}
	if !strings.Contains(text, "存储层") {
		t.Fatalf("the answer did not reach the child: %q", text)
	}
}

// 父侧的中继订阅在子会话whole life里一直挂着。它曾被数成"有人在看"，于是那台
// 十分钟就 Reject 一次的静默计时器谁也看不见、谁也停不下：子被无声拒掉，父的
// "在等你"永不收回，模型换个路子再 park 一次。中继对超时必须是透明的 ——  parked
// 的子活过一整轮超时周期，Waiting() 如实说没人看，直到真人来答。
func TestRelaySubIsNotSomeoneWatching(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetAskTimeout(30 * time.Millisecond)
	e.mgr.SetRunner(parkRunner{})
	parent := parentSession(t, e)
	env := &relayEnv{
		mgr:    e.mgr,
		deltas: make(chan core.SubagentDelta, 256),
		spawn:  make(chan error, 1),
	}
	go func() {
		_, err := e.mgr.Spawn(context.Background(), parent, "general", "干活", core.SpawnOptions{
			RootCallID: "call_root",
			OnDelta:    func(d core.SubagentDelta) { env.deltas <- d },
		})
		env.spawn <- err
	}()
	t.Cleanup(func() {
		select {
		case <-env.spawn:
		case <-time.After(2 * time.Second):
		}
	})

	wait := env.await(t, "waiting")
	payload, _ := wait.Payload.(map[string]any)
	requestID, _ := payload["requestID"].(string)
	child := env.childActor(t, wait.SessionID)

	time.Sleep(300 * time.Millisecond) // ten timeout cycles, not one
	if n := len(child.PendingPermissions()); n != 1 {
		t.Fatalf("pending = %d after the relay's silent timeouts, want the one still waiting", n)
	}
drain:
	for {
		select {
		case d := <-env.deltas:
			if d.Kind == "resumed" {
				t.Fatal("a resumed delta arrived while only the relay was watching")
			}
		default:
			break drain
		}
	}
	for _, w := range e.mgr.Waiting() {
		if w.SessionID == wait.SessionID && w.Watching {
			t.Fatalf("Waiting() claims somebody watches a child nobody can reach: %+v", w)
		}
	}

	if err := child.ReplyPermission(requestID, core.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	env.await(t, "resumed")
	if err := <-env.spawn; err != nil {
		t.Fatalf("the child never finished after the answer: %v", err)
	}
}

// YOLO 往下继承：父开着 bypassPermissions，子会话的每一句"要不要问人"都由策略
// 直接答成放行 —— 弹窗规则不该在它身上制造一个没人能答的等待。
func TestBypassParentNeverParksItsChild(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(parkRunner{})
	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Mode: core.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	deltas := make(chan core.SubagentDelta, 256)
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "干活", core.SpawnOptions{
		RootCallID: "call_root",
		OnDelta:    func(d core.SubagentDelta) { deltas <- d },
	})
	if err != nil {
		t.Fatalf("a bypass child must run through without a person: %v", err)
	}
loop:
	for {
		select {
		case d := <-deltas:
			if d.Kind == "waiting" {
				t.Fatalf("a bypass child parked on a question nobody was asked to answer: %+v", d)
			}
		default:
			break loop
		}
	}
	child, err := e.mgr.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(child.PendingPermissions()); n != 0 {
		t.Fatalf("%d parked requests under bypassPermissions, want none", n)
	}
	if !strings.Contains(res.Text, string(core.DecisionOnce)) {
		t.Fatalf("the child got some other answer: %q", res.Text)
	}
}
