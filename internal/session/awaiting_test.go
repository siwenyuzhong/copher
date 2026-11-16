package session_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
)

// 一条会话在没人看的时候，不能替它把问题答掉。
//
// 报上来的现象是「一个会话任务进行中，新建一个会话问一句，之前那个任务就被中断了」：
// 浏览器全局只有一条事件流，新建会话那一刻就把它关掉，旧会话于是失去了唯一的订阅者。
// 服务端那一回合本身没死，但它一旦撞上需要人应答的闸门，10 分钟超时就按 Reject 收尾
// ——「没有人让这一回合继续」，用户看到的正是"被另一个会话打断了"。
//
// 现在的规则是：没人在看就没人答过，而没人答过不是答案。

// 回合闸门：没人订阅时直接放行，并且不留下一个 pending 让人回头去答。
func TestUnwatchedTurnGateKeepsGoing(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, "")
	if got := a.BusLast(); got != 0 && len(a.PendingPermissions()) != 0 {
		t.Fatalf("no question has been asked yet")
	}
	d, err := a.ContinueTurn(context.Background(), "已经跑了 150 次调用，要继续吗？")
	if err != nil {
		t.Fatalf("the gate errored instead of letting the turn run on: %v", err)
	}
	if d != core.DecisionOnce {
		t.Fatalf("decision = %q, want %q (keep going, ask again at the next threshold)", d, core.DecisionOnce)
	}
	if n := len(a.PendingPermissions()); n != 0 {
		t.Fatalf("an unwatched gate left %d pending requests", n)
	}
}

// 同一个闸门，有人在看时仍然要问 —— 修复不该把这道护栏拆掉。
func TestWatchedTurnGateStillAsks(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, "")
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	done := make(chan core.Decision, 1)
	go func() {
		d, _ := a.ContinueTurn(context.Background(), "已经跑了 150 次调用，要继续吗？")
		done <- d
	}()
	// 问题问出去了，等人答：此刻不能有任何默认答案。
	deadline := time.After(2 * time.Second)
	for {
		if p := a.PendingPermissions(); len(p) == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("a watched gate never reached the client")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := a.ReplyPermission(a.PendingPermissions()[0].ID, core.DecisionReject); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-done:
		if d != core.DecisionReject {
			t.Fatalf("decision = %q, want the reject the client gave", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the gate never came back with the client's answer")
	}
}

// 权限与表单问题在无订阅者时保持 pending，而不是到点就 Reject。
func TestUnwatchedPermissionStaysPending(t *testing.T) {
	e := newEnv(t)
	// 生产里这道等待是 10 分钟；测试把它缩到几毫秒，证的仍是同一件事。
	e.mgr.SetAskTimeout(30 * time.Millisecond)
	a := e.create(t, "")
	a.SetStatus(core.StatusRunning)

	done := make(chan error, 1)
	go func() {
		_, err := a.ApprovePlan(context.Background())
		done <- err
	}()

	time.Sleep(200 * time.Millisecond) // 至少六个超时周期
	if n := len(a.PendingPermissions()); n != 1 {
		t.Fatalf("pending requests = %d, want the one plan gate still waiting for a person", n)
	}
	select {
	case err := <-done:
		t.Fatalf("an unwatched question was answered by nobody: %v", err)
	default:
	}
	// 侧栏那颗标记读的就是这一份清单。
	waiting := e.mgr.Waiting()
	if len(waiting) != 1 || waiting[0].SessionID != a.ID() || waiting[0].Permissions != 1 || waiting[0].Watching {
		t.Fatalf("Waiting() = %+v, want this session, one permission, nobody watching", waiting)
	}
	// 状态也要说得出"在等人"，不能还报 running 假装在推进。
	if s := a.Meta().Status; s != core.StatusWaiting {
		t.Fatalf("status = %q, want %q while a question is pending", s, core.StatusWaiting)
	}
	// 有人回来答了，闸门就走。
	if err := a.ReplyPermission(a.PendingPermissions()[0].ID, core.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("answering the pending question still failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the gate never woke up on the answer")
	}
	if s := a.Meta().Status; s != core.StatusRunning {
		t.Fatalf("status = %q, want it back to running once answered", s)
	}
	if n := len(e.mgr.Waiting()); n != 0 {
		t.Fatalf("Waiting() still lists %d sessions after the answer", n)
	}
}

// 有人在看却不答，仍然是超时：这道边界是给挂掉的会话、不是给走开的人准备的。
func TestWatchedPermissionStillTimesOut(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetAskTimeout(30 * time.Millisecond)
	a := e.create(t, "")
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	if _, err := a.ApprovePlan(context.Background()); err == nil {
		t.Fatal("a watched question that nobody answered timed out into nothing")
	}
	if n := len(a.PendingPermissions()); n != 0 {
		t.Fatalf("a timed out request stayed pending: %d", n)
	}
	if s := a.Meta().Status; s == core.StatusWaiting {
		t.Fatal("status still says waiting after the question was timed out")
	}
}

// 超时这一票要当场说出来：中继与侧栏都靠 permission.replied 收回"在等你"。
// 无声的 Reject 在父界面上留下的，是一条谁也撤不掉的等待提示。
func TestWatchedTimeoutAnnouncesItsRejection(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetAskTimeout(30 * time.Millisecond)
	a := e.create(t, "")
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	if _, err := a.ApprovePlan(context.Background()); err == nil {
		t.Fatal("a watched question that nobody answered timed out into nothing")
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Type != core.EvPermissionReplied {
				continue
			}
			d, _ := ev.Data.(map[string]any)
			if d["decision"] != string(core.DecisionReject) || d["reason"] != "timeout" {
				t.Fatalf("timeout replied payload = %#v", d)
			}
			return
		case <-deadline:
			t.Fatal("the timed-out rejection left no permission.replied behind")
		}
	}
}

// 问出去的表单同一条规则：没人看就继续等。
func TestUnwatchedFormStaysPending(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetAskTimeout(30 * time.Millisecond)
	a := e.create(t, "")

	done := make(chan error, 1)
	go func() {
		_, err := a.Form(context.Background(), &core.Form{Title: "要哪个环境？"})
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	if n := len(a.PendingForms()); n != 1 {
		t.Fatalf("pending forms = %d, want the one still waiting", n)
	}
	select {
	case err := <-done:
		t.Fatalf("an unwatched form timed out: %v", err)
	default:
	}
	f := a.PendingForms()[0]
	if err := a.ReplyForm(f.ID, map[string]any{"q1": "prod"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("answering the form failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the form never came back")
	}
}

// 没人看 ≠ 没人能答：headless 的跑法（CLI --print、quest、evals）不订阅事件流，它装的是
// 一个自动应答器。"无人看就放行"这条规则不能把它一起绕过去 —— 否则这一回合该不该继续
// 就再也没有 anybody 说了。
func TestHeadlessResponderStillAnswersTheTurnGate(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var asked int
	e.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		if req.Action == "turn" {
			mu.Lock()
			asked++
			mu.Unlock()
			return core.DecisionReject
		}
		return core.DecisionOnce
	})
	a := e.create(t, "")

	d, err := a.ContinueTurn(context.Background(), "已经跑了 150 次调用，要继续吗？")
	if err != nil && d != core.DecisionReject {
		t.Fatalf("the gate errored without rejecting: %v (decision %q)", err, d)
	}
	mu.Lock()
	n := asked
	mu.Unlock()
	if n != 1 {
		t.Fatalf("the installed responder was asked %d times, want 1", n)
	}
	if d != core.DecisionReject {
		t.Fatalf("decision = %q, want the reject the responder gave", d)
	}
}
