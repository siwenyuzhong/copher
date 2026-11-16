package session_test

import (
	"context"
	"testing"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/session"
)

// The promise behind the remote trail is stronger than the one behind the local half:
// every command on another machine is in it, including the ones that asked nobody
// anything. These are the halves of that — a read allowed by a rule that still had
// to be written down, the machine named in the row so the question "what has been done
// to prod-web" has an answer, and what came back once the command had run.

func TestRemoteReadIsRecordedEvenThoughNothingWasWeighed(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)

	// The quiet case first, so the remote one below is a contrast rather than a
	// coincidence: an action no rule made anybody weigh is not a row.
	if _, err := a.Ask(context.Background(), core.PermissionCheck{
		Action: "read", Resources: []string{"main.go"}, Title: "read main.go",
	}); err != nil {
		t.Fatal(err)
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("a local read wrote rows: %+v", list)
	}

	action, resources, _ := policy.AuthorizeRemote("prod-web", "uptime")
	if got, err := a.Ask(context.Background(), core.PermissionCheck{
		Action: action, Resources: resources, Title: "check the load",
	}); err != nil {
		t.Fatal(err)
	} else if got != core.DecisionOnce {
		t.Fatalf("an allowed remote read = %q", got)
	}

	rows, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("a remote read nobody was asked about wrote %d rows: %+v", len(rows), rows)
	}
	got := rows[0]
	if got.Action != policy.ActionShellRemoteRead || got.Origin != "policy" ||
		got.Decision != string(core.DecisionOnce) {
		t.Fatalf("the row is not the allowed remote read: %+v", got)
	}
	if got.Host != "prod-web" {
		t.Fatalf("the row does not name the machine: %+v", got)
	}
	// The command is what the row is about, host prefix and all: a trail that says
	// "something was run on prod-web" is not a trail.
	if got.Resource != policy.RemoteResource("prod-web", "uptime") {
		t.Fatalf("resource = %q", got.Resource)
	}
	if got.SessionID != a.ID() || got.ProjectID != a.Meta().ProjectID {
		t.Fatalf("the row belongs to somebody else: %+v", got)
	}
}

// A denial carries its machine too, and a local row leaves the column empty rather
// than inventing one.
func TestRemoteDenialAndLocalRowsKeepTheirOwnShape(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, core.ModePlan)

	if _, err := a.Ask(context.Background(), core.PermissionCheck{
		Action:    policy.ActionShellRemote,
		Resources: []string{policy.RemoteResource("prod-web", "systemctl restart nginx")},
		Title:     "restart nginx",
	}); err == nil {
		t.Fatal("plan mode was expected to refuse a remote write")
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Host != "prod-web" || list[0].Decision != string(core.DecisionReject) {
		t.Fatalf("the denial is not on record with its machine: %+v", list)
	}

	if _, err := a.Ask(context.Background(), core.PermissionCheck{
		Action: "edit", Resources: []string{"main.go"}, Title: "edit",
	}); err == nil {
		t.Fatal("plan mode was expected to refuse an edit")
	}
	list, err = e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("want the local denial beside the remote one, got %+v", list)
	}
	for _, row := range list {
		if row.Action == "edit" && row.Host != "" {
			t.Fatalf("a local row invented a machine: %+v", row)
		}
	}
}

// An answer a person gave is the row that matters most, and it names the machine they
// were looking at when they gave it.
func TestRemoteAnswerIsRecordedWithTheHostThatWasShown(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		if req.Action == policy.ActionShellRemote {
			return core.DecisionOnce
		}
		return core.DecisionReject
	})
	a := e.create(t, core.ModeDefault)

	for _, command := range []string{"systemctl restart nginx", "rm -rf /var/log/app"} {
		action, resources, _ := policy.AuthorizeRemote("prod-web", command)
		if _, err := a.Ask(context.Background(), core.PermissionCheck{
			Action: action, Resources: resources, Title: command,
		}); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	list, err := e.st.ListAudit(context.Background(), a.Meta().ProjectID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("want one row per remote write, got %+v", list)
	}
	for _, row := range list {
		if row.Origin != "client" || row.Host != "prod-web" {
			t.Fatalf("the answered request is not on record: %+v", row)
		}
	}
}

// The row is written when the decision is made and finished when the work is. A remote
// command's exit status arrives too late for the gate that let it through, so the two
// halves are joined by the one name they both hold: the tool call.
//
// Who asked is on the row from the start, because "prod-web was restarted" is a
// different fact depending on whether a person was driving or a model delegated to one.
func TestRemoteRowCarriesWhoAskedAndWhatCameBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	meta, err := e.mgr.Create(ctx, session.CreateInput{
		Title: "ops", Model: "anthropic/claude-opus-4",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows := func() []core.Audit {
		t.Helper()
		list, err := e.st.ListAudit(ctx, meta.ProjectID, 50)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}

	action, resources, _ := policy.AuthorizeRemote("prod-web", "uptime")
	const call = "call_uptime_1"
	if _, err := a.Ask(ctx, core.PermissionCheck{
		Action: action, Resources: resources, Title: "check the load", CallID: call,
	}); err != nil {
		t.Fatal(err)
	}
	list := rows()
	if len(list) != 1 {
		t.Fatalf("want the one allowed remote read, got %+v", list)
	}
	got := list[0]
	if got.CallID != call {
		t.Fatalf("the row cannot be found again by the call it answers for: %+v", got)
	}
	if got.Agent != meta.Agent || got.Agent == "" || got.Model != meta.Model {
		t.Fatalf("the row does not say who asked: %+v", got)
	}
	// Nothing has run yet, and "has not reported" is not the same statement as "reported
	// zero" — which is why the column is nullable rather than defaulting.
	if got.ExitCode != nil {
		t.Fatalf("a decision written before the work carries a status: %+v", got.ExitCode)
	}

	code := 3
	a.RecordAuditOutcome(ctx, call, core.AuditOutcome{
		ExitCode: &code, TerminalID: "trm_1", OffsetStart: 40, OffsetEnd: 912,
	})
	list = rows()
	if len(list) != 1 {
		t.Fatalf("the outcome wrote a second row instead of completing the first: %+v", list)
	}
	got = list[0]
	if got.ExitCode == nil || *got.ExitCode != 3 {
		t.Fatalf("the status the far shell reported is missing: %+v", got)
	}
	if got.TerminalID != "trm_1" || got.OffsetStart != 40 || got.OffsetEnd != 912 {
		t.Fatalf("the row does not point at the bytes: %+v", got)
	}

	// A call the gate never wrote is not a row and not a failure: the trail is about the
	// decisions that were made, and inventing one for work that was never weighed would
	// be the same lie in the other direction.
	a.RecordAuditOutcome(ctx, "call_never_gated", core.AuditOutcome{ExitCode: &code})
	if list = rows(); len(list) != 1 {
		t.Fatalf("an outcome with no decision behind it created a row: %+v", list)
	}

	// Another conversation cannot finish this one's row by naming its call id.
	other, err := e.mgr.Create(ctx, session.CreateInput{Title: "other"})
	if err != nil {
		t.Fatal(err)
	}
	oa, err := e.mgr.Get(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	quiet := 0
	oa.RecordAuditOutcome(ctx, call, core.AuditOutcome{ExitCode: &quiet})
	if list = rows(); len(list) != 1 || list[0].ExitCode == nil || *list[0].ExitCode != 3 {
		t.Fatalf("another session rewrote this one's outcome: %+v", list)
	}
}
