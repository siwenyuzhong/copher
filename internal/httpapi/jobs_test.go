package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	copherapp "copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
)

// The schedule seen from outside: what a client can create, what it can see, and
// which of those a key scoped to one tenant is not allowed to do.

type jobAPI struct {
	t     *testing.T
	srv   *httptest.Server
	app   *copherapp.App
	owner string
	keys  map[string]string
}

// newJobAPI builds a whole application — SQLite in a temporary directory, the offline
// provider, the scheduler — because the question "does a scheduled prompt survive"
// cannot be answered against a mock of the thing that runs it.
func newJobAPI(t *testing.T, mutate func(*config.Config)) *jobAPI {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "jobs.db"))
	t.Setenv("COPHER_MODEL", "")
	t.Setenv("COPHER_KEYCHAIN", "off")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "owner-token"
	cfg.Compaction.Auto = false
	cfg.Limits.TurnTimeout = 30 * time.Second
	if mutate != nil {
		mutate(cfg)
	}
	// A fixture that declares servers declares them on disk too. The servers page
	// reads its inventory afresh from the configuration files instead of from this
	// process's copy — that is what makes a saved host show up without a restart —
	// so a host that existed only in the in-memory cfg would be invisible to the
	// very tests that set it up.
	if len(cfg.Remote.Hosts) > 0 {
		path, err := config.GlobalProviderConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]any{"remote": cfg.Remote})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	return &jobAPI{t: t, srv: srv, app: app, owner: "owner-token", keys: map[string]string{}}
}

func (a *jobAPI) call(method, path, token string, body any) (int, []byte) {
	a.t.Helper()
	res, data := (&api{t: a.t, base: a.srv.URL, http: a.srv.Client()}).do(method, path, token, body)
	return res.StatusCode, data
}

// must calls and fails the test on anything outside 2xx.
func (a *jobAPI) must(method, path, token string, body any, out any) {
	a.t.Helper()
	code, data := a.call(method, path, token, body)
	if code < 200 || code > 299 {
		a.t.Fatalf("%s %s -> %d: %s", method, path, code, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			a.t.Fatalf("%s %s decode: %v (%s)", method, path, err, data)
		}
	}
}

func createBody(cron, prompt string) map[string]any {
	return map[string]any{"cron": cron, "prompt": prompt}
}

func TestJobEndpointsScheduleRecordAndStop(t *testing.T) {
	a := newJobAPI(t, nil)

	var j core.Job
	a.must(http.MethodPost, "/api/jobs", a.owner, createBody("*/5 * * * *", "say hi"), &j)
	if j.ID == "" || !j.Enabled {
		t.Fatalf("created job = %+v", j)
	}
	if !j.NextRun.After(time.Now()) {
		t.Fatalf("the next firing should lie ahead of now: %+v", j)
	}
	if j.ProjectID == "" {
		t.Fatal("a job created with the owner token belongs to this server's project")
	}
	// The directory goes in the row too: a client that lists every project has
	// nothing else to say which workspace a row works in, and a hash is not an
	// answer a person can read.
	if j.Workdir == "" {
		t.Fatal("a job created here records this server's workspace")
	}

	var list struct {
		Jobs []core.Job `json:"jobs"`
	}
	a.must(http.MethodGet, "/api/jobs", a.owner, nil, &list)
	if len(list.Jobs) != 1 || list.Jobs[0].ID != j.ID {
		t.Fatalf("list = %+v", list.Jobs)
	}

	// A new expression recomputes the schedule rather than keeping the old minute.
	var patched core.Job
	a.must(http.MethodPatch, "/api/jobs/"+j.ID, a.owner, map[string]any{"cron": "0 9 * * *"}, &patched)
	if patched.Cron != "0 9 * * *" || !patched.NextRun.After(time.Now()) {
		t.Fatalf("patched = %+v (was %+v)", patched, j)
	}

	a.must(http.MethodPatch, "/api/jobs/"+j.ID, a.owner, map[string]any{"enabled": false}, &patched)
	if patched.Enabled {
		t.Fatal("the job is still enabled after being switched off")
	}

	code, data := a.call(http.MethodDelete, "/api/jobs/"+j.ID, a.owner, nil)
	if code != http.StatusOK {
		t.Fatalf("delete -> %d: %s", code, data)
	}
	if code, _ := a.call(http.MethodDelete, "/api/jobs/"+j.ID, a.owner, nil); code != http.StatusNotFound {
		t.Fatalf("deleting a job that is gone -> %d, want 404", code)
	}
}

func TestJobEndpointsRefuseWhatCannotFire(t *testing.T) {
	a := newJobAPI(t, nil)
	for name, body := range map[string]map[string]any{
		"an unparseable expression": createBody("99 * * * *", "hi"),
		"an impossible date":        createBody("0 0 30 2 *", "hi"),
		"no prompt":                 createBody("*/5 * * * *", "   "),
		"a wrong permission mode":   {"cron": "*/5 * * * *", "prompt": "hi", "mode": "nonsense"},
		"an unknown model":          {"cron": "*/5 * * * *", "prompt": "hi", "model": "no/such-model"},
	} {
		code, data := a.call(http.MethodPost, "/api/jobs", a.owner, body)
		if code != http.StatusBadRequest {
			t.Fatalf("%s -> %d: %s, want 400", name, code, data)
		}
		if len(data) == 0 {
			t.Fatalf("%s: a rejected request must say why", name)
		}
	}
}

// TestRunNowReportsTheFiring walks the one path a user cares about: schedule a
// prompt, fire it by hand, and read back what the run answered — while the schedule
// itself stays where it was.
func TestRunNowReportsTheFiring(t *testing.T) {
	a := newJobAPI(t, nil)
	var j core.Job
	a.must(http.MethodPost, "/api/jobs", a.owner, createBody("*/30 * * * *", "hello there"), &j)
	before := j.NextRun

	var out struct {
		Job    core.Job `json:"job"`
		Result string   `json:"result"`
	}
	a.must(http.MethodPost, "/api/jobs/"+j.ID+"/run", a.owner, nil, &out)
	if !out.Job.NextRun.Equal(before) {
		t.Fatalf("running by hand moved the schedule: %v then %v", before, out.Job.NextRun)
	}
	if out.Result == "" {
		t.Fatalf("the firing reported nothing: %+v", out)
	}
	if out.Job.LastRun.IsZero() {
		t.Fatal("the firing did not record when it ran")
	}
}

// TestAJobRunsOnTheModelItNames covers the whole thread from the form to the turn: a
// job created with a model keeps it through the store, and the session its firing
// creates runs with it. This harness leaves COPHER_MODEL empty, so a job that names no
// model would land on a session with none either — the ref below only shows up in the
// answer if the job actually carried it.
func TestAJobRunsOnTheModelItNames(t *testing.T) {
	a := newJobAPI(t, nil)

	var models struct {
		Models []struct {
			Ref string `json:"ref"`
		} `json:"models"`
	}
	a.must(http.MethodGet, "/api/models", a.owner, nil, &models)
	if len(models.Models) == 0 {
		t.Skip("this build has no provider to name")
	}
	ref := models.Models[0].Ref

	var j core.Job
	a.must(http.MethodPost, "/api/jobs", a.owner,
		map[string]any{"cron": "*/30 * * * *", "prompt": "hello there", "model": ref}, &j)
	if j.Model != ref {
		t.Fatalf("created job lost its model: %q, want %q", j.Model, ref)
	}

	var list struct {
		Jobs []core.Job `json:"jobs"`
	}
	a.must(http.MethodGet, "/api/jobs", a.owner, nil, &list)
	if len(list.Jobs) != 1 || list.Jobs[0].Model != ref {
		t.Fatalf("the schedule came back without the model: %+v", list.Jobs)
	}

	var out struct {
		Job core.Job `json:"job"`
	}
	a.must(http.MethodPost, "/api/jobs/"+j.ID+"/run", a.owner, nil, &out)
	if out.Job.SessionID == "" {
		t.Fatal("the firing bound no session")
	}
	var session core.Session
	a.must(http.MethodGet, "/api/sessions/"+out.Job.SessionID, a.owner, nil, &session)
	if session.Model != ref {
		t.Fatalf("the fired session runs on %q, want the job's %q", session.Model, ref)
	}
}

func TestScopedKeysSeeOnlyTheirOwnTenant(t *testing.T) {
	other := "prj_somewhere_else"
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "tenant-b", Project: "prj_b"},
			{Token: "peeking", Project: "prj_a", ReadOnly: true},
		}
	})

	// Each key creates into its own tenant, whatever the server's project is.
	var mine, theirs core.Job
	a.must(http.MethodPost, "/api/jobs", "tenant-a", createBody("*/5 * * * *", "a's job"), &mine)
	a.must(http.MethodPost, "/api/jobs", "tenant-b", createBody("*/5 * * * *", "b's job"), &theirs)
	if mine.ProjectID != "prj_a" || theirs.ProjectID != "prj_b" {
		t.Fatalf("the keys did not create in their own tenants: %q / %q", mine.ProjectID, theirs.ProjectID)
	}

	var list struct {
		Jobs []core.Job `json:"jobs"`
	}
	a.must(http.MethodGet, "/api/jobs", "tenant-a", nil, &list)
	if len(list.Jobs) != 1 || list.Jobs[0].ID != mine.ID {
		t.Fatalf("tenant a sees %+v", list.Jobs)
	}

	// The other tenant's job is not merely hidden: it is a 404, so poking at ids
	// cannot confirm that somebody else's schedule exists.
	if code, _ := a.call(http.MethodGet, "/api/jobs/"+theirs.ID, "tenant-a", nil); code != http.StatusNotFound {
		t.Fatalf("reading another tenant's job -> %d, want 404", code)
	}
	if code, _ := a.call(http.MethodDelete, "/api/jobs/"+theirs.ID, "tenant-a", nil); code != http.StatusNotFound {
		t.Fatalf("deleting another tenant's job -> %d, want 404", code)
	}

	// Asking for the whole schedule needs the owner's token, not a tenant's.
	if code, data := a.call(http.MethodGet, "/api/jobs?projectID=*", "tenant-a", nil); code != http.StatusForbidden {
		t.Fatalf("a scoped key asking for every project -> %d: %s", code, data)
	}
	if code, _ := a.call(http.MethodGet, "/api/jobs?projectID="+other, "tenant-a", nil); code != http.StatusForbidden {
		t.Fatalf("a scoped key asking for one named project -> %d", code)
	}
	// Its own project named explicitly is the same request it already made.
	a.must(http.MethodGet, "/api/jobs?projectID=prj_a", "tenant-a", nil, &list)
	if len(list.Jobs) != 1 {
		t.Fatalf("naming its own project changed the answer: %+v", list.Jobs)
	}
	// The owner reaches every tenant and gets all of it.
	a.must(http.MethodGet, "/api/jobs?projectID=*", a.owner, nil, &list)
	if len(list.Jobs) != 2 {
		t.Fatalf("the owner should see both jobs, got %+v", list.Jobs)
	}
}

func TestAReadOnlyKeyCannotWrite(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "writer", Project: "prj_a"},
			{Token: "watcher", Project: "prj_a", ReadOnly: true},
		}
	})
	// The job is written by a key with the same tenant but the right to write, so what
	// the read-only key is refused is a change to something it can already see.
	var mine core.Job
	a.must(http.MethodPost, "/api/jobs", "writer", createBody("*/5 * * * *", "written by a writer"), &mine)

	var list struct {
		Jobs []core.Job `json:"jobs"`
	}
	a.must(http.MethodGet, "/api/jobs", "watcher", nil, &list)
	if len(list.Jobs) != 1 {
		t.Fatalf("a read-only key should still read: %+v", list.Jobs)
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/jobs", createBody("*/5 * * * *", "trying to write")},
		{http.MethodPatch, "/api/jobs/" + mine.ID, map[string]any{"enabled": false}},
		{http.MethodDelete, "/api/jobs/" + mine.ID, nil},
		{http.MethodPost, "/api/jobs/" + mine.ID + "/run", nil},
		{http.MethodPost, "/api/sessions", map[string]any{"title": "nope"}},
	} {
		if code, _ := a.call(r.method, r.path, "watcher", r.body); code != http.StatusForbidden {
			t.Fatalf("%s %s as a read-only key -> %d, want 403", r.method, r.path, code)
		}
	}
	// Nothing was written, so the one job the key could read is still there and on.
	a.must(http.MethodGet, "/api/jobs", "watcher", nil, &list)
	if len(list.Jobs) != 1 || !list.Jobs[0].Enabled {
		t.Fatalf("a refused write still changed something: %+v", list.Jobs)
	}
}

func TestAnUnknownTokenIsStillUnauthorized(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})
	if code, _ := a.call(http.MethodGet, "/api/jobs", "not-a-key", nil); code != http.StatusUnauthorized {
		t.Fatalf("an unknown token -> %d, want 401", code)
	}
	// The master token keeps working beside the scoped ones.
	a.must(http.MethodGet, "/api/jobs", a.owner, nil, nil)
}

func TestATenantOverItsBudgetIsToldToWait(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.RatePerMinute = 2
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})
	// The burst is a minute of budget, so the first two go through and the third does
	// not; a different tenant has its own bucket and is unaffected.
	for i := 0; i < 2; i++ {
		a.must(http.MethodGet, "/api/jobs", "tenant-a", nil, nil)
	}
	res, data := (&api{t: a.t, base: a.srv.URL, http: a.srv.Client()}).do(http.MethodGet, "/api/jobs", "tenant-a", nil)
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the third request -> %d: %s, want 429", res.StatusCode, data)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Fatal("a request turned away for budget must say when to come back")
	}
	if code, _ := a.call(http.MethodGet, "/api/jobs", a.owner, nil); code != http.StatusOK {
		t.Fatalf("one tenant's budget should not spend another's: %d", code)
	}
}

// heldJobRunner is a turn that does not end by itself. What has to be read is the
// session list while a firing is still going, and a runner that returned at once
// would have finished the turn before anybody could look.
type heldJobRunner struct {
	once    sync.Once
	arrived chan string
	release chan struct{}
}

func newHeldJobRunner() *heldJobRunner {
	return &heldJobRunner{arrived: make(chan string, 1), release: make(chan struct{})}
}

func (r *heldJobRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.once.Do(func() { r.arrived <- h.ID() })
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// statusOf reads that session's status out of the session list — the same response the
// sidebar is built from — and waits for it to settle on what the test asked for.
func (a *jobAPI) statusOf(sid, want string) string {
	a.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var got string
	for {
		var out struct {
			Sessions []core.Session `json:"sessions"`
		}
		a.must(http.MethodGet, "/api/sessions?limit=200", a.owner, nil, &out)
		for _, s := range out.Sessions {
			if s.ID == sid {
				got = s.Status
			}
		}
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestAFiringShowsAsRunningInTheSessionList is the blinking dot in the sidebar. It is
// driven by the session list and nothing else, so a firing that is still going has to be
// visible there as running — and has to stop saying so when it ends. A list that only
// catches up at the end of the turn shows an idle dot over a session that is answering
// right now, which is exactly what a user reads as "my schedule did not run".
func TestAFiringShowsAsRunningInTheSessionList(t *testing.T) {
	a := newJobAPI(t, nil)
	r := newHeldJobRunner()
	a.app.Sessions.SetRunner(r)

	var j core.Job
	a.must(http.MethodPost, "/api/jobs", a.owner, createBody("*/5 * * * *", "hold on"), &j)

	done := make(chan error, 1)
	go func() {
		_, _, err := a.app.Jobs.RunNow(context.Background(), j.ID)
		done <- err
	}()

	var sid string
	select {
	case sid = <-r.arrived:
	case <-time.After(20 * time.Second):
		t.Fatal("the firing never reached the runner")
	}

	if got := a.statusOf(sid, core.StatusRunning); got != core.StatusRunning {
		t.Fatalf("the turn is in flight but the session list says %q for %s", got, sid)
	}

	close(r.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the held firing came back bad: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the firing never came back")
	}

	if got := a.statusOf(sid, core.StatusIdle); got != core.StatusIdle {
		t.Fatalf("the turn ended but the session list still says %q", got)
	}
}
