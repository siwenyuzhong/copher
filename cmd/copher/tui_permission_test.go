package main

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"copher/internal/core"
	"copher/internal/session"
)

func transcriptText(m *fullModel) string {
	var b strings.Builder
	for _, msg := range m.messages {
		b.WriteString(msg.body)
		b.WriteString("\n")
	}
	return b.String()
}

// The permission request belongs in the modal panel above the composer, not
// in the transcript: the turn is blocked on the answer, and a user who scrolls
// should still see what they are being asked. Answering records the outcome.
func TestPermissionModalPanel(t *testing.T) {
	m := appModel(t)
	m.busy = true
	base := lipgloss.Height(m.View())

	m.Update(permMsg{req: core.PermissionRequest{ID: "per_a", SessionID: m.sid, Action: "shell", Resources: []string{"rm", "/x/1.txt"}}})
	if m.pendingPerm == nil || m.permSel != 0 {
		t.Fatal("permMsg should arm the panel with the cursor on the first row")
	}
	view := m.View()
	if !m.overlayActive() {
		t.Fatal("the panel should count as an active overlay")
	}
	if !strings.Contains(view, "需要你的确认") || !strings.Contains(view, "允许一次") {
		t.Fatal("panel missing from the view")
	}
	if len(m.ovPlain) == 0 {
		t.Fatal("View must have mapped the panel rows for mouse clicks")
	}
	if strings.Contains(transcriptText(m), "Permission:") {
		t.Fatal("the request itself must not pollute the transcript")
	}
	if h := lipgloss.Height(view); h != base {
		t.Fatalf("panel changed the frame height: %d -> %d", base, h)
	}

	// ↓ + Enter confirms the row under the cursor and leaves a record line.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.permSel != 1 {
		t.Fatalf("down should move to 总是允许, got %d", m.permSel)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.pendingPerm != nil {
		t.Fatal("Enter should answer and dismiss the panel")
	}
	if !strings.Contains(transcriptText(m), "总是允许") {
		t.Fatal("the answer should be recorded in the transcript")
	}
	if h := lipgloss.Height(m.View()); h != base {
		t.Fatalf("dismissing the panel changed the frame height: %d -> %d", base, h)
	}

	// The y/a/n shortcuts keep working, and with the modal up Esc now denies
	// instead of requesting an interrupt.
	m.Update(permMsg{req: core.PermissionRequest{ID: "per_b", SessionID: m.sid, Action: "edit", Resources: []string{"a.go"}}})
	m.Update(keyRune('y'))
	if m.pendingPerm != nil || !strings.Contains(transcriptText(m), "允许一次") {
		t.Fatal("y should allow once and record it")
	}
	m.Update(permMsg{req: core.PermissionRequest{ID: "per_c", SessionID: m.sid, Action: "shell", Resources: []string{"sudo"}}})
	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	if m.pendingPerm != nil || !strings.Contains(transcriptText(m), "已拒绝") {
		t.Fatal("Esc should deny while a permission request is pending")
	}

	// A second, different request must never replace the one already on
	// screen: overwriting the slot dropped a decision nobody got to make.
	// It queues, and answering promotes it.
	m.Update(permMsg{req: core.PermissionRequest{ID: "per_d1", SessionID: m.sid, Action: "shell", Resources: []string{"ls"}}})
	m.Update(permMsg{req: core.PermissionRequest{ID: "per_d2", SessionID: m.sid, Action: "edit", Resources: []string{"b.go"}}})
	if m.pendingPerm == nil || m.pendingPerm.ID != "per_d1" || len(m.permBacklog) != 1 || m.permBacklog[0].ID != "per_d2" {
		t.Fatal("a second request must queue behind the panel, not replace it")
	}
	m.Update(keyRune('y'))
	if m.pendingPerm == nil || m.pendingPerm.ID != "per_d2" || len(m.permBacklog) != 0 {
		t.Fatal("answering the first request must promote the queued one")
	}
	m.Update(keyRune('n'))
	if m.pendingPerm != nil {
		t.Fatal("the queue empties after the promoted answer")
	}
}

// parkChild runs a real child session into a real Ask: the request exists in
// the child actor the way a subagent's does, so answering it wakes a blocked
// goroutine rather than a fixture. done carries the decision the child gets.
func parkChild(t *testing.T, m *fullModel, agent string) (*session.Actor, core.PermissionRequest, chan core.Decision) {
	t.Helper()
	ctx := context.Background()
	meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
		Title: "child", Agent: agent, Location: m.app.Cfg.Workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	act, err := m.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan core.Decision, 1)
	go func() {
		d, err := act.Ask(ctx, core.PermissionCheck{
			Action: "external_directory", Resources: []string{"/home/other/.ssh"},
			Title: "access outside workspace", CallID: "call_child",
		})
		if err != nil && d == "" {
			d = core.DecisionReject
		}
		done <- d
	}()
	deadline := time.After(5 * time.Second)
	for {
		if reqs := act.PendingPermissions(); len(reqs) == 1 {
			return act, reqs[0], done
		}
		select {
		case <-deadline:
			t.Fatal("the child never parked on the ask")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// The complaint this answers: a relay line saying 在等你批准 with no approval
// to give. The parked child's request walks into the parent's panel, is
// answered there, and the answer travels back to the child that asked.
func TestRelayChildApprovalRaisesParentPanel(t *testing.T) {
	m := appModel(t)
	m.busy = true
	act, req, done := parkChild(t, m, "explore")

	// A relay addressed to another parent is not this tab's to raise.
	m.Update(relayPermMsg{sid: "ses_someone_else", childSID: act.ID(), agent: "explore", requestID: req.ID})
	if m.pendingPerm != nil {
		t.Fatal("a foreign relay must not touch this tab")
	}

	m.Update(relayPermMsg{sid: m.sid, childSID: act.ID(), agent: "explore", requestID: req.ID})
	if m.pendingPerm == nil || m.pendingPerm.ID != req.ID {
		t.Fatalf("the relay did not raise the child's request: %v", m.pendingPerm)
	}
	if view := m.View(); !strings.Contains(view, "来自子智能体 explore 的审批") {
		t.Fatalf("the panel does not say whose gate it is: %s", view)
	}
	m.Update(keyRune('y'))
	if m.pendingPerm != nil {
		t.Fatal("answering must dismiss the panel")
	}
	select {
	case d := <-done:
		if d != core.DecisionOnce {
			t.Fatalf("the child was answered with %q, want the once the person chose", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the child's Ask never woke up on the parent's answer")
	}
	if n := len(act.PendingPermissions()); n != 0 {
		t.Fatalf("%d requests still parked in the child after the answer", n)
	}
	if !strings.Contains(transcriptText(m), "子会话权限") {
		t.Fatal("the transcript must say the answer was for a child, not this session")
	}
}

// "resumed" is not proof the approval was answered — a parked question form
// ending relays the same word. The panel re-checks the child before standing
// down, and stands down for good once the pending really emptied.
func TestRelayResolvedRechecksBeforeClearing(t *testing.T) {
	m := appModel(t)
	m.busy = true
	act, req, done := parkChild(t, m, "general")
	m.Update(relayPermMsg{sid: m.sid, childSID: act.ID(), agent: "general", requestID: req.ID})
	if m.pendingPerm == nil {
		t.Fatal("the relay did not raise the panel")
	}
	m.Update(relayPermResolvedMsg{sid: m.sid, childSID: act.ID()})
	if m.pendingPerm == nil || m.pendingPerm.ID != req.ID {
		t.Fatal("a resumed relay while the child still waits must not close the panel")
	}
	if err := act.ReplyPermission(req.ID, core.DecisionReject); err != nil {
		t.Fatal(err)
	}
	<-done
	m.Update(relayPermResolvedMsg{sid: m.sid, childSID: act.ID()})
	if m.pendingPerm != nil {
		t.Fatal("the panel must clear once the child's pending emptied")
	}
}

// The queue lives and dies with the turn: promoted one answer at a time, and
// emptied whole when the turn ends — an Esc-killed child leaves no replied
// event behind, and a stale panel would eat the next turn's first frame.
func TestPermBacklogQueuesAndEmptiesWithTheTurn(t *testing.T) {
	m := appModel(t)
	m.busy = true
	m.Update(permMsg{req: core.PermissionRequest{ID: "per_own", SessionID: m.sid, Action: "shell", Resources: []string{"ls"}}})
	act, req, done := parkChild(t, m, "general")
	m.Update(relayPermMsg{sid: m.sid, childSID: act.ID(), agent: "general", requestID: req.ID})
	if m.pendingPerm == nil || m.pendingPerm.ID != "per_own" {
		t.Fatalf("the slot must stay with the first request: %v", m.pendingPerm)
	}
	if len(m.permBacklog) != 1 || m.permBacklog[0].ID != req.ID {
		t.Fatalf("the child request must queue: %+v", m.permBacklog)
	}
	m.Update(keyRune('y'))
	if m.pendingPerm == nil || m.pendingPerm.ID != req.ID {
		t.Fatal("answering the first request must promote the queued child request")
	}
	if view := m.View(); !strings.Contains(view, "来自子智能体 general 的审批") {
		t.Fatalf("the promoted panel must still name the child: %s", view)
	}
	m.Update(keyRune('n'))
	select {
	case d := <-done:
		if d != core.DecisionReject {
			t.Fatalf("the child got %q, want the reject", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the child's Ask never woke up")
	}
	if m.pendingPerm != nil || len(m.permBacklog) != 0 {
		t.Fatal("the queue empties after the promoted answer")
	}

	act2, req2, _ := parkChild(t, m, "general")
	m.Update(relayPermMsg{sid: m.sid, childSID: act2.ID(), agent: "general", requestID: req2.ID})
	if m.pendingPerm == nil {
		t.Fatal("the relay did not raise the panel")
	}
	m.Update(turnDoneMsg{sid: m.sid})
	if m.pendingPerm != nil || len(m.permBacklog) != 0 || len(m.permAgents) != 0 {
		t.Fatal("the end of a turn clears the panel and its whole queue")
	}
}
