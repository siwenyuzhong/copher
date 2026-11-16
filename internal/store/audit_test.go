package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

func audit(id, project, action string, at time.Time) core.Audit {
	return core.Audit{
		ID: id, ProjectID: project, SessionID: "ses_1", Action: action,
		Resource: "main.go", Decision: string(core.DecisionReject), Origin: "policy",
		CreatedAt: at.UTC(),
	}
}

func TestSaveAuditAndListNewestFirst(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)

	// Written oldest first, so a reader that got the ordering wrong is caught by the
	// data rather than by a lucky timestamp.
	for i, id := range []string{"aud_old", "aud_mid", "aud_new"} {
		if err := st.SaveAudit(ctx, audit(id, "prj_a", "edit", base.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("want three rows, got %+v", list)
	}
	if list[0].ID != "aud_new" || list[2].ID != "aud_old" {
		t.Fatalf("the newest is not first: %s … %s", list[0].ID, list[2].ID)
	}
	// The limit is a page, not a truncation of the whole trail.
	page, err := st.ListAudit(ctx, "prj_a", 2)
	if err != nil || len(page) != 2 || page[0].ID != "aud_new" {
		t.Fatalf("limit 2 = %+v, %v", page, err)
	}
}

func TestAuditIsScopedByTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveAudit(ctx, audit("aud_a", "prj_a", "edit", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAudit(ctx, audit("aud_b", "prj_b", "edit", time.Now())); err != nil {
		t.Fatal(err)
	}
	mine, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(mine) != 1 || mine[0].ID != "aud_a" {
		t.Fatalf("one tenant sees %+v, %v", mine, err)
	}
	// Only the scheduler-side reader asks for everything, and it gets everything.
	all, err := st.ListAudit(ctx, "", 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("every tenant = %+v, %v", all, err)
	}
}

func TestAuditResourceIsMadeReadable(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	long := "cat secret\n" + strings.Repeat("x", 400) + "\nrm -rf /"
	row := audit("aud_long", "prj_a", "shell", time.Now())
	row.Resource = long
	if err := st.SaveAudit(ctx, row); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	got := list[0].Resource
	if strings.ContainsAny(got, "\n") {
		t.Fatalf("a trail row spans several lines: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("a long resource was not clipped: %q", got)
	}
	if len([]rune(got)) != 241 {
		t.Fatalf("the clip is not the promised width: %d runes", len([]rune(got)))
	}
}

func TestSaveAuditRefusesAHalfRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	for name, row := range map[string]core.Audit{
		"no id":       {Action: "edit", Decision: "reject"},
		"no action":   {ID: "aud_x", Decision: "reject"},
		"no decision": {ID: "aud_y", Action: "edit"},
	} {
		if err := st.SaveAudit(ctx, row); err == nil {
			t.Fatalf("%s: a row with nothing to say was accepted", name)
		}
	}
}

func TestSaveAuditUpserts(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	row := audit("aud_same", "prj_a", "edit", time.Now().Add(-time.Minute))
	if err := st.SaveAudit(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.Action = "write"
	row.Decision = string(core.DecisionOnce)
	if err := st.SaveAudit(ctx, row); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("want one row after the second write, got %+v, %v", list, err)
	}
	if list[0].Action != "write" || list[0].Decision != string(core.DecisionOnce) {
		t.Fatalf("the second write did not land: %+v", list[0])
	}
}

func TestDeleteAuditBeforeTrimsOneTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	old := time.Now().Add(-40 * 24 * time.Hour)
	seed := []core.Audit{
		audit("aud_a_old", "prj_a", "edit", old),
		audit("aud_a_new", "prj_a", "edit", time.Now()),
		audit("aud_b_old", "prj_b", "edit", old),
	}
	for _, r := range seed {
		if err := st.SaveAudit(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.DeleteAuditBefore(ctx, "prj_a", time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the trim took %d rows, want 1", n)
	}
	left, err := st.ListAudit(ctx, "", 0)
	if err != nil || len(left) != 2 {
		t.Fatalf("what is left: %+v, %v", left, err)
	}
	for _, r := range left {
		if r.ID == "aud_a_old" {
			t.Fatal("the row that should have gone is still here")
		}
	}
	// Trimming with no tenant named is the operator's whole trail.
	n, err = st.DeleteAuditBefore(ctx, "", time.Now())
	if err != nil || n != 2 {
		t.Fatalf("trimming everything = %d, %v", n, err)
	}
}

// The decision and its outcome are two writes to one row, because the first is made
// before the work and the second only exists after. What they must not do is blur:
// "reported zero" and "never reported" are different statements about a server, and
// re-saving the decision must not erase the answer.
func TestAuditOutcomeIsAttachedToTheDecisionRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	row := audit("aud_call", "prj_a", "shell_remote", time.Now())
	row.CallID = "call_1"
	row.Host = "prod-web"
	if err := st.SaveAudit(ctx, row); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 || list[0].ExitCode != nil {
		t.Fatalf("a decision written before the work should have no status: %+v, %v", list, err)
	}

	zero := 0
	if err := st.SetAuditOutcome(ctx, "ses_1", "call_1", core.AuditOutcome{
		ExitCode: &zero, TerminalID: "trm_1", OffsetStart: 7, OffsetEnd: 4096,
	}); err != nil {
		t.Fatal(err)
	}
	list, err = st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	got := list[0]
	if got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("a reported zero was not kept as a zero: %+v", got)
	}
	if got.TerminalID != "trm_1" || got.OffsetStart != 7 || got.OffsetEnd != 4096 {
		t.Fatalf("the row does not point at the bytes it is about: %+v", got)
	}

	// The row is keyed by the session too: one conversation guessing another's call id
	// is not a way to edit its trail.
	seven := 7
	if err := st.SetAuditOutcome(ctx, "ses_other", "call_1", core.AuditOutcome{ExitCode: &seven}); err != nil {
		t.Fatal(err)
	}
	if list, err = st.ListAudit(ctx, "prj_a", 0); err != nil || list[0].ExitCode == nil || *list[0].ExitCode != 0 {
		t.Fatalf("another session's outcome landed: %+v, %v", list, err)
	}

	// A call with no decision behind it has no row to finish, and inventing one would
	// put work in the trail that nothing agreed to.
	if err := st.SetAuditOutcome(ctx, "ses_1", "call_never_gated", core.AuditOutcome{ExitCode: &seven}); err != nil {
		t.Fatal(err)
	}
	if list, err = st.ListAudit(ctx, "prj_a", 0); err != nil || len(list) != 1 {
		t.Fatalf("an outcome with no decision wrote a row: %+v, %v", list, err)
	}

	// The gate upserts, so a re-saved decision must leave the outcome alone: the update
	// list deliberately says nothing about what happened afterwards.
	if err := st.SaveAudit(ctx, row); err != nil {
		t.Fatal(err)
	}
	if list, err = st.ListAudit(ctx, "prj_a", 0); err != nil || list[0].ExitCode == nil || *list[0].ExitCode != 0 {
		t.Fatalf("saving the decision again erased the outcome: %+v, %v", list, err)
	}

	if err := st.SetAuditOutcome(ctx, "ses_1", "", core.AuditOutcome{ExitCode: &seven}); err == nil {
		t.Fatal("an outcome with no call to belong to was accepted, and would have updated every such row")
	}
}
