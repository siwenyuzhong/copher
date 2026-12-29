package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
)

// The audit trail seen from outside: which rows a tenant's key can read, and who is
// allowed to throw them away.

// seed writes one decision for a tenant and returns its id.
func (a *jobAPI) seed(id, project, action string, at time.Time) string {
	a.t.Helper()
	err := a.app.Store.SaveAudit(context.Background(), core.Audit{
		ID: id, ProjectID: project, SessionID: "ses_1", Action: action,
		Resource: "rm -rf /", Decision: string(core.DecisionReject), Origin: "policy",
		CreatedAt: at.UTC(),
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return id
}

type auditList struct {
	Audit []core.Audit `json:"audit"`
}

func TestAuditListsOnlyThePresentedKeysTenant(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})
	a.seed("aud_a", "prj_a", "edit", time.Now())
	a.seed("aud_b", "prj_b", "shell", time.Now())

	var mine, both auditList
	a.must(http.MethodGet, "/api/audit", "tenant-a", nil, &mine)
	if len(mine.Audit) != 1 || mine.Audit[0].ID != "aud_a" {
		t.Fatalf("tenant a sees %+v", mine.Audit)
	}
	// The master token reads across tenants only when it says so: by default it gets
	// this server's own project, like every other listing.
	a.must(http.MethodGet, "/api/audit?projectID=*", a.owner, nil, &both)
	if len(both.Audit) != 2 {
		t.Fatalf("the operator sees %+v", both.Audit)
	}
	if both.Audit[0].ID != "aud_b" {
		t.Fatalf("the trail should be newest first: %+v", both.Audit)
	}
	// A scoped key cannot ask for everything: the request is refused rather than
	// silently rewritten, so a client never believes it read one tenant and got another.
	if code, _ := a.call(http.MethodGet, "/api/audit?projectID=*", "tenant-a", nil); code != http.StatusForbidden {
		t.Fatalf("a scoped key asking for every tenant -> %d, want 403", code)
	}
}

func TestAuditDefaultsToEveryProjectForTheMasterToken(t *testing.T) {
	a := newJobAPI(t, nil)
	a.seed("aud_a", "prj_a", "edit", time.Now())
	a.seed("aud_b", "prj_b", "shell", time.Now())

	var all auditList
	a.must(http.MethodGet, "/api/audit", a.owner, nil, &all)
	if len(all.Audit) != 2 {
		t.Fatalf("the master token should see every project by default: %+v", all.Audit)
	}
	var one auditList
	a.must(http.MethodGet, "/api/audit?projectID=prj_a", a.owner, nil, &one)
	if len(one.Audit) != 1 || one.Audit[0].ID != "aud_a" {
		t.Fatalf("an explicit projectID should narrow the trail: %+v", one.Audit)
	}
}

func TestAuditIsNeverAnEmptyJSONNull(t *testing.T) {
	a := newJobAPI(t, nil)
	var out auditList
	a.must(http.MethodGet, "/api/audit", a.owner, nil, &out)
	if out.Audit == nil {
		t.Fatal("an empty trail must serialise as [], a client should not special-case null")
	}
}

func TestAuditTrimmingNeedsADayCountAndAWritingKey(t *testing.T) {
	old := time.Now().Add(-40 * 24 * time.Hour)
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "reader", Project: "prj_a", ReadOnly: true},
			{Token: "writer", Project: "prj_a"},
		}
	})
	a.seed("aud_a_old", "prj_a", "edit", old)
	a.seed("aud_a_new", "prj_a", "edit", time.Now())
	a.seed("aud_b_old", "prj_b", "edit", old)

	// Deleting is a write, however harmless the row it removes looks.
	if code, _ := a.call(http.MethodDelete, "/api/audit?days=30", "reader", nil); code != http.StatusForbidden {
		t.Fatalf("a read-only key trimming -> %d, want 403", code)
	}
	// A bare DELETE would mean "drop everything", which is not a default anyone should
	// get by forgetting a query parameter.
	if code, data := a.call(http.MethodDelete, "/api/audit", "writer", nil); code != http.StatusBadRequest {
		t.Fatalf("trimming with no horizon -> %d: %s", code, data)
	}

	var out struct {
		Deleted int `json:"deleted"`
	}
	a.must(http.MethodDelete, "/api/audit?days=30", "writer", nil, &out)
	if out.Deleted != 1 {
		t.Fatalf("the trim took %d rows, want the one week-old denial of prj_a", out.Deleted)
	}
	var left auditList
	a.must(http.MethodGet, "/api/audit", a.owner, nil, &left)
	if len(left.Audit) != 2 {
		t.Fatalf("another tenant's trail was trimmed too: %+v", left.Audit)
	}
	// A scoped key cannot widen its trim to every tenant.
	if code, _ := a.call(http.MethodDelete, "/api/audit?days=30&projectID=*", "writer", nil); code != http.StatusForbidden {
		t.Fatalf("a scoped key trimming every tenant -> %d, want 403", code)
	}
}
