package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"copher/internal/core"
)

func jsonUnmarshal(data []byte, out any) error {
	return json.Unmarshal(data, out)
}

// Jobs are isolated by account: a logged-in user sees and touches only the jobs
// they created, admin sees everything, and rows that predate isolation (empty
// owner) stay common property. The tenant rule on top of this one is unchanged
// and covered by TestJobsRespectTenantScopes.
func TestJobsAreIsolatedByAccount(t *testing.T) {
	a := newJobAPI(t, nil)
	c := a.srv.Client()
	base := a.srv.URL

	register := func(name string) string {
		t.Helper()
		code, out := postJSON(t, c, base+"/api/auth/register",
			map[string]string{"username": name, "password": "password-123"})
		if code != http.StatusOK {
			t.Fatalf("register %s -> %d: %v", name, code, out)
		}
		token, _ := out["token"].(string)
		if token == "" {
			t.Fatalf("register %s returned no token: %v", name, out)
		}
		return token
	}
	get := func(token, path string) (int, map[string]any) {
		return getJSON(t, c, base+path, token)
	}
	// mustToken and callToken are the jobAPI helpers carrying an arbitrary bearer
	// token instead of the owner token they default to.
	mustToken := func(method, path, token string, body, out any) {
		t.Helper()
		res, data := (&api{t: t, base: base, http: c}).do(method, path, token, body)
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			t.Fatalf("%s %s -> %d: %s", method, path, res.StatusCode, data)
		}
		if out != nil {
			if err := jsonUnmarshal(data, out); err != nil {
				t.Fatalf("%s %s decode: %v (%s)", method, path, err, data)
			}
		}
	}
	callToken := func(method, path, token string, body any) int {
		t.Helper()
		res, _ := (&api{t: t, base: base, http: c}).do(method, path, token, body)
		return res.StatusCode
	}

	alice := register("alice")
	bob := register("bob")
	admin := register("admin")

	var aliceJob, bobJob core.Job
	mustToken(http.MethodPost, "/api/jobs", alice, createBody("*/5 * * * *", "alice's job"), &aliceJob)
	mustToken(http.MethodPost, "/api/jobs", bob, createBody("*/5 * * * *", "bob's job"), &bobJob)
	if aliceJob.UserID == "" || bobJob.UserID == "" || aliceJob.UserID == bobJob.UserID {
		t.Fatalf("created jobs carry no distinct owner: %+v / %+v", aliceJob, bobJob)
	}

	// A list only carries the reader's own jobs.
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"alice sees hers":     {alice, 1},
		"bob sees his":        {bob, 1},
		"admin sees everyone": {admin, 2},
	} {
		code, out := get(tc.token, "/api/jobs")
		if code != http.StatusOK {
			t.Fatalf("%s: list -> %d", name, code)
		}
		jobs, _ := out["jobs"].([]any)
		if len(jobs) != tc.want {
			t.Fatalf("%s: got %d jobs, want %d: %v", name, len(jobs), tc.want, out)
		}
	}

	// Another account's job answers 404 on every door: read, edit, run.
	for _, path := range []string{
		"/api/jobs/" + bobJob.ID,
		"/api/jobs/" + bobJob.ID + "/run",
	} {
		if code := callToken(http.MethodGet, path, alice, nil); code != http.StatusNotFound {
			t.Fatalf("alice %s -> %d, want 404", path, code)
		}
	}
	if code := callToken(http.MethodPatch, "/api/jobs/"+bobJob.ID, alice, map[string]any{"enabled": false}); code != http.StatusNotFound {
		t.Fatalf("alice patching bob's job -> %d, want 404", code)
	}
	if code := callToken(http.MethodDelete, "/api/jobs/"+bobJob.ID, alice, nil); code != http.StatusNotFound {
		t.Fatalf("alice deleting bob's job -> %d, want 404", code)
	}

	// Admin walks through another user's job: read and edit both answer.
	var patched core.Job
	mustToken(http.MethodPatch, "/api/jobs/"+bobJob.ID, admin, map[string]any{"enabled": false}, &patched)
	if patched.Enabled {
		t.Fatal("admin's edit did not take")
	}

	// A row with no owner (made by the master token) stays visible to everyone.
	var orphan core.Job
	mustToken(http.MethodPost, "/api/jobs", a.owner, createBody("*/5 * * * *", "nobody's job"), &orphan)
	if orphan.UserID != "" {
		t.Fatalf("a master-token job should have no owner, got %q", orphan.UserID)
	}
	code, out := get(alice, "/api/jobs")
	if code != http.StatusOK {
		t.Fatalf("alice's second list -> %d", code)
	}
	jobs, _ := out["jobs"].([]any)
	if len(jobs) != 2 { // alice's own + the ownerless row
		t.Fatalf("alice sees %d jobs with an ownerless one present, want 2: %v", len(jobs), out)
	}
}
