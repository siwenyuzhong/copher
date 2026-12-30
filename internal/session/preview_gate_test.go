package session_test

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// 预览门：有人在看时等「验证完毕」，答复必须原样回到 WaitPreview。
func TestWatchedPreviewGateWaitsForVerification(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, "")
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	done := make(chan core.Decision, 1)
	go func() {
		d, _ := a.WaitPreview(context.Background(), "http://127.0.0.1:8080/result")
		done <- d
	}()
	deadline := time.After(2 * time.Second)
	for {
		p := a.PendingPermissions()
		if len(p) == 1 {
			if p[0].Action != "preview" {
				t.Fatalf("action = %q, want preview", p[0].Action)
			}
			if len(p[0].Resources) != 1 || p[0].Resources[0] != "http://127.0.0.1:8080/result" {
				t.Fatalf("resources = %v, want the preview url", p[0].Resources)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("preview gate never reached the client")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := a.ReplyPermission(a.PendingPermissions()[0].ID, core.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-done:
		if d != core.DecisionOnce {
			t.Fatalf("decision = %q, want once", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("preview gate never returned")
	}
}

// 没人在看时不该弹出一个无人应答的预览请求。
func TestUnwatchedPreviewGatePassesThrough(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, "")
	d, err := a.WaitPreview(context.Background(), "http://127.0.0.1:8080/result")
	if err != nil || d != core.DecisionOnce {
		t.Fatalf("unwatched preview = %q, %v; want once, nil", d, err)
	}
	if n := len(a.PendingPermissions()); n != 0 {
		t.Fatalf("unwatched preview left %d pending requests", n)
	}
}
