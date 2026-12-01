package session_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The engine calls UpdateMessage at every structural boundary of a step, and each
// call used to publish the whole message again. A long turn therefore pushed the
// same growing snapshot hundreds of times, which is what made reopening or posting
// in a long session crawl. Only a snapshot whose content actually moved may be
// published; the fine-grained delta events carry the rest.
func TestUpdateMessageDoesNotRepublishUnchangedSnapshot(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)

	a.AppendMessage(&core.Message{
		ID:   "m1",
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: "p1", Type: "text", Text: "hello", State: core.StateStreaming},
		},
	})

	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe failed")
	}

	// The same content, handed over again exactly as the engine does when a step
	// crosses a boundary that changed nothing a client would draw.
	identical := func() *core.Message {
		return &core.Message{
			ID:   "m1",
			Role: core.RoleAssistant,
			Parts: []*core.Part{
				{ID: "p1", Type: "text", Text: "hello", State: core.StateStreaming},
			},
		}
	}
	for i := 0; i < 20; i++ {
		a.UpdateMessage(identical())
	}

	select {
	case ev := <-sub.C:
		t.Fatalf("an unchanged snapshot was published again: %s", ev.Type)
	case <-time.After(150 * time.Millisecond):
	}

	// A snapshot that did change still has to reach the client.
	a.UpdateMessage(&core.Message{
		ID:   "m1",
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: "p1", Type: "text", Text: "hello world", State: core.StateStreaming},
		},
	})

	select {
	case ev := <-sub.C:
		if ev.Type != core.EvMessageUpdated {
			t.Fatalf("got %s, want %s", ev.Type, core.EvMessageUpdated)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a changed snapshot was never published")
	}
}

// A tool part that only reorders its input map is the same tool call: the map has no
// iteration order, so the fingerprint must not depend on one and rewrite the whole
// message on every boundary.
func TestUpdateMessageTreatsToolInputOrderAsUnchanged(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)

	msg := func(reversed bool) *core.Message {
		input := map[string]any{"path": "/tmp/a.go", "limit": 20}
		if reversed {
			input = map[string]any{"limit": 20, "path": "/tmp/a.go"}
		}
		return &core.Message{
			ID:   "m2",
			Role: core.RoleAssistant,
			Parts: []*core.Part{
				{ID: "p1", Type: "tool", State: core.StateDone, Tool: &core.ToolPart{
					Name:   "read",
					CallID: "c1",
					State:  core.StateDone,
					Input:  input,
				}},
			},
		}
	}

	a.AppendMessage(msg(false))
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe failed")
	}

	a.UpdateMessage(msg(true))

	select {
	case ev := <-sub.C:
		t.Fatalf("reordered input was published as a change: %s", ev.Type)
	case <-time.After(150 * time.Millisecond):
	}
}

// 流式输出期间快照落盘是限频的：窗口内的一串增量只落一条盘，终态快照必落盘。
// 这是有数据支撑的改动：一个长 wake 会话曾把 events 表写爆到三万条 message.updated
// （122MB），每次重新打开都要回放它们。wire 广播不限——活着的客户端每一帧都收得到。
func TestUpdateMessageThrottlesDurableSnapshots(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)

	a.AppendMessage(&core.Message{
		ID:   "m3",
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: "p1", Type: "text", Text: "", State: core.StateStreaming},
		},
	})

	// 窗口内连发一串增量快照（内容都不同，都会上 wire）。
	for i := 1; i <= 10; i++ {
		a.UpdateMessage(&core.Message{
			ID:   "m3",
			Role: core.RoleAssistant,
			Parts: []*core.Part{
				{ID: "p1", Type: "text", Text: string(rune('a' + i)), State: core.StateStreaming},
			},
		})
	}
	if n := countMessageSnapshots(t, a, e, "m3"); n > 2 {
		t.Fatalf("streaming burst persisted %d snapshots, want at most 2", n)
	}

	// 终态快照必须立刻落盘，等不到 flush 定时器。
	a.UpdateMessage(&core.Message{
		ID:          "m3",
		Role:        core.RoleAssistant,
		CompletedAt: time.Now().UTC(),
		Parts: []*core.Part{
			{ID: "p1", Type: "text", Text: "final answer", State: core.StateDone},
		},
	})
	if n := countMessageSnapshots(t, a, e, "m3"); n < 2 {
		t.Fatalf("final snapshot not persisted (n=%d)", n)
	}

	// 等 flush 定时器把被扣住的快照收敛进 store。
	time.Sleep(700 * time.Millisecond)
	var final string
	scanMessage(t, a, e, "m3", &final)
	if final != "final answer" {
		t.Fatalf("store holds %q, want the final text", final)
	}
}

// countMessageSnapshots 数 store 里这条消息的 message.updated 事件数。
func countMessageSnapshots(t *testing.T, a *session.Actor, e *env, id string) int {
	t.Helper()
	ctx := context.Background()
	events, err := e.st.Events(ctx, a.ID(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range events {
		if ev.Type != core.EvMessageUpdated {
			continue
		}
		var m core.Message
		if json.Unmarshal(marshal(t, ev.Data), &m) == nil && m.ID == id {
			n++
		}
	}
	return n
}

// scanMessage 读 store 里这条消息最终版本的正文。
func scanMessage(t *testing.T, a *session.Actor, e *env, id string, text *string) {
	t.Helper()
	ctx := context.Background()
	msgs, err := e.st.Messages(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	for i := range msgs {
		if msgs[i].ID != id {
			continue
		}
		for _, p := range msgs[i].Parts {
			if p != nil && p.Type == "text" {
				*text = p.Text
			}
		}
	}
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
