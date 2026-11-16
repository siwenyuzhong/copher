package session_test

import (
	"context"
	"testing"

	"copher/internal/core"
	"copher/internal/policy"
)

// The trail is meant to answer one question after the fact: what had to be weighed.
// So an action that a rule allowed without anyone thinking about it is not recorded,
// and the two things that are — a denial and an answer — are each recorded once.

func TestAnAllowedActionRecordsNothing(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)
	d, err := a.Ask(context.Background(), core.PermissionCheck{Action: "read", Resources: []string{"main.go"}, Title: "read main.go"})
	if err != nil || d != core.DecisionOnce {
		t.Fatalf("a plain read in the default mode = %q, %v", d, err)
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("an allowed action wrote %d audit rows: %+v", len(list), list)
	}
}

func TestADeniedActionIsRecordedWithItsReason(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModePlan)
	if _, err := a.Ask(context.Background(), core.PermissionCheck{Action: "edit", Resources: []string{"main.go"}, Title: "edit main.go"}); err == nil {
		t.Fatal("plan mode is expected to refuse an edit")
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want exactly one row, got %+v", list)
	}
	got := list[0]
	if got.Decision != string(core.DecisionReject) || got.Origin != "policy" {
		t.Fatalf("the row says %+v, want a rejection by policy", got)
	}
	if got.Action != "edit" || got.Resource != "main.go" || got.SessionID != a.ID() {
		t.Fatalf("the row does not describe the request: %+v", got)
	}
	if got.ProjectID != a.Meta().ProjectID {
		t.Fatalf("the row belongs to the wrong tenant: %+v", got)
	}
}

func TestAnAnswerThatCameFromAClientIsRecorded(t *testing.T) {
	e := newEnv(t)
	// .env is the one thing the default policy asks about, so this reaches the client
	// path without any configuration of your own.
	e.mgr.SetAutoDecision(func(core.PermissionRequest) core.Decision { return core.DecisionOnce })
	a := e.create(t, core.ModeDefault)
	d, err := a.Ask(context.Background(), core.PermissionCheck{Action: "read", Resources: []string{".env"}, Title: "read .env"})
	if err != nil || d != core.DecisionOnce {
		t.Fatalf("ask answered by the client = %q, %v", d, err)
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want one row for one answered request, got %+v", list)
	}
	if list[0].Origin != "client" || list[0].Decision != string(core.DecisionOnce) {
		t.Fatalf("the row says %+v", list[0])
	}
}

// A configured rule that asks is the same event as a rule the product ships with, so
// it must be recorded the same way — and a rule that denies must be recorded even when
// the mode would have allowed the action.
func TestConfiguredRulesAreRecordedToo(t *testing.T) {
	e := newEnv(t)
	e.cfg.Permissions = append(e.cfg.Permissions, policy.Rule{
		Action: "write", Resource: "secrets/*", Effect: policy.Deny,
	})
	a := e.create(t, core.ModeAccept)
	if _, err := a.Ask(context.Background(), core.PermissionCheck{Action: "write", Resources: []string{"secrets/key.txt"}, Title: "write"}); err == nil {
		t.Fatal("the configured rule did not deny")
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Decision != string(core.DecisionReject) {
		t.Fatalf("want the denial on record, got %+v", list)
	}
	// The same action, unmentioned by any rule, is allowed by the acceptEdits preset
	// and therefore records nothing.
	if _, err := a.Ask(context.Background(), core.PermissionCheck{Action: "write", Resources: []string{"src/app.go"}, Title: "write"}); err != nil {
		t.Fatalf("acceptEdits should allow a workspace write: %v", err)
	}
	list, err = e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("an allowed write added a row: %+v", list)
	}
}
