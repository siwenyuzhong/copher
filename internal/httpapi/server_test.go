package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	copherapp "copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
)

type api struct {
	t     *testing.T
	base  string
	token string
	http  *http.Client
}

func (a *api) do(method, path, token string, body any) (*http.Response, []byte) {
	a.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, r)
	if err != nil {
		a.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, data
}

func (a *api) json(method, path string, body, out any) {
	a.t.Helper()
	res, data := a.do(method, path, a.token, body)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		a.t.Fatalf("%s %s -> %d: %s", method, path, res.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			a.t.Fatalf("%s %s decode: %v (%s)", method, path, err, data)
		}
	}
}

func TestHTTPAPI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "http.db"))
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Limits.TurnTimeout = 30 * time.Second
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "secret", http: ts.Client()}

	if res, _ := c.do(http.MethodGet, "/healthz", "", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("health = %d", res.StatusCode)
	}
	if res, _ := c.do(http.MethodGet, "/api/sessions", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized = %d", res.StatusCode)
	}
	if res, _ := c.do(http.MethodGet, "/api/sessions", "wrong", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d", res.StatusCode)
	}

	// The page must load before it can ask for a token, so its static shell is served
	// without one. Nothing that reads a session is in that list. The asset paths are
	// ones the embed always answers: the entry page, its /ui/ alias, and the SPA
	// fallback for a dot-less in-page route.
	for _, p := range []string{"/", "/index.html", "/ui/", "/ui/some-route"} {
		res, data := c.do(http.MethodGet, p, "", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("ui shell %s = %d: %s", p, res.StatusCode, data)
		}
	}
	for _, p := range []string{"/api/version", "/api/config", "/api/models", "/metrics"} {
		if res, _ := c.do(http.MethodGet, p, "", nil); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s answered %d without a token", p, res.StatusCode)
		}
	}

	var meta core.Session
	c.json(http.MethodPost, "/api/sessions", map[string]any{"title": "http"}, &meta)
	if meta.ID == "" {
		t.Fatal("empty session id")
	}

	var accepted struct {
		Accepted bool   `json:"accepted"`
		PromptID string `json:"promptID"`
	}
	c.json(http.MethodPost, "/api/sessions/"+meta.ID+"/prompt", map[string]any{"text": "list files"}, &accepted)
	if !accepted.Accepted || accepted.PromptID == "" {
		t.Fatalf("prompt response = %#v", accepted)
	}
	// Wait immediately after enqueue: this used to race with actor startup.
	res, data := c.do(http.MethodPost, "/api/sessions/"+meta.ID+"/wait?timeout=30s", c.token, nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("wait = %d: %s", res.StatusCode, data)
	}

	var msgs struct {
		Messages []core.Message `json:"messages"`
	}
	c.json(http.MethodGet, "/api/sessions/"+meta.ID+"/messages", nil, &msgs)
	if len(msgs.Messages) != 3 {
		t.Fatalf("messages = %d", len(msgs.Messages))
	}

	var events struct {
		Events  []core.Event `json:"events"`
		LastSeq uint64       `json:"lastSeq"`
	}
	c.json(http.MethodGet, "/api/sessions/"+meta.ID+"/events?limit=1", nil, &events)
	if len(events.Events) != 1 || events.LastSeq == 0 {
		t.Fatalf("events = %d lastSeq=%d", len(events.Events), events.LastSeq)
	}
	// lastSeq must describe the durable end, not the truncated page.
	if events.LastSeq <= events.Events[0].Seq {
		t.Fatalf("lastSeq = %d, page seq = %d", events.LastSeq, events.Events[0].Seq)
	}

	// Replay the in-memory SSE ring from sequence zero.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/sessions/"+meta.ID+"/event?after=0", nil)
	req.Header.Set("Authorization", "Bearer secret")
	sres, err := ts.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(sres.Body)
	sawCreated := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"type":"session.created"`) {
			sawCreated = true
			break
		}
	}
	cancel()
	sres.Body.Close()
	if !sawCreated {
		t.Fatal("SSE replay did not include session.created")
	}

	// A notice is published to the live bus and deliberately never persisted. When the
	// client came back it asked to continue from lastSeq — the durable end — and the in-
	// memory ring handed the notice over again, so a finished sleep announced
	// "后台等待已结束" every time the session was reopened. A replay carries what was
	// missed, not a restatement of what already happened.
	if actor, err := application.Sessions.Get(context.Background(), meta.ID); err != nil {
		t.Fatal(err)
	} else {
		actor.Emit(core.EvNotice, map[string]any{"level": "info", "message": "后台等待已结束：sleep 180s"})
	}
	var durable struct {
		LastSeq uint64 `json:"lastSeq"`
	}
	c.json(http.MethodGet, "/api/sessions/"+meta.ID+"/events?limit=1", nil, &durable)

	rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, _ = http.NewRequestWithContext(rctx, http.MethodGet,
		ts.URL+"/api/sessions/"+meta.ID+"/event?after="+strconv.FormatUint(durable.LastSeq, 10), nil)
	req.Header.Set("Authorization", "Bearer secret")
	replay, err := ts.Client().Do(req)
	if err != nil {
		rcancel()
		t.Fatal(err)
	}
	replayScan := bufio.NewScanner(replay.Body)
	for replayScan.Scan() {
		if strings.Contains(replayScan.Text(), "后台等待已结束") {
			rcancel()
			replay.Body.Close()
			t.Fatal("SSE replay repeated an ephemeral notice")
		}
	}
	rcancel()
	replay.Body.Close()

	// Path escaping is rejected by the FS API.
	res, _ = c.do(http.MethodGet, "/api/fs?path=../../../../etc", c.token, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("fs escape = %d", res.StatusCode)
	}

	// The paths the listing hands back must be the paths the file endpoint takes.
	// t.TempDir sits behind a symlink on macOS, so a listing computed against the
	// unresolved root used to come back as ../../… and every preview 400'd.
	var listing struct {
		Entries []struct {
			Name string `json:"name"`
			Path string `json:"path"`
			Dir  bool   `json:"dir"`
		} `json:"entries"`
	}
	c.json(http.MethodGet, "/api/fs?path=", nil, &listing)
	if len(listing.Entries) == 0 {
		t.Fatal("fs listing is empty")
	}
	for _, e := range listing.Entries {
		if strings.Contains(e.Path, "..") {
			t.Fatalf("listed path escapes: %#v", e)
		}
	}
	var target string
	for _, e := range listing.Entries {
		if !e.Dir {
			target = e.Path
			break
		}
	}
	if target == "" {
		t.Fatal("no file entry to read back")
	}
	res, data = c.do(http.MethodGet, "/api/fs/file?path="+url.QueryEscape(target), c.token, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("fs file %q = %d: %s", target, res.StatusCode, data)
	}

	var forked core.Session
	c.json(http.MethodPost, "/api/sessions/"+meta.ID+"/fork", map[string]any{"title": "branch"}, &forked)
	if forked.ID == meta.ID || forked.Title != "branch" {
		t.Fatalf("fork = %#v", forked)
	}

	moveDir := filepath.Join(dir, "moved")
	if err := os.MkdirAll(moveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var moved core.Session
	c.json(http.MethodPost, "/api/sessions/"+forked.ID+"/move", map[string]any{"location": moveDir}, &moved)
	if moved.Location != moveDir {
		t.Fatalf("moved location = %q", moved.Location)
	}
	var inbox struct {
		Prompts []core.Prompt `json:"prompts"`
	}
	c.json(http.MethodGet, "/api/sessions/"+forked.ID+"/inbox", nil, &inbox)
	if len(inbox.Prompts) != 0 {
		t.Fatalf("inbox = %#v", inbox.Prompts)
	}

	// Permission round-trip: Ask blocks until the HTTP client replies.
	actor, err := application.Sessions.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	type askResult struct {
		d   core.Decision
		err error
	}
	askCh := make(chan askResult, 1)
	go func() {
		d, err := actor.Ask(context.Background(), core.PermissionCheck{
			Action: "read", Resources: []string{"secret.env"}, Title: "read env",
		})
		askCh <- askResult{d, err}
	}()
	var pending struct {
		Permissions []core.PermissionRequest `json:"permissions"`
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		c.json(http.MethodGet, "/api/sessions/"+meta.ID+"/permissions", nil, &pending)
		if len(pending.Permissions) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("permission request did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
	permID := pending.Permissions[0].ID
	res, _ = c.do(http.MethodPost, "/api/sessions/"+meta.ID+"/permissions/"+permID,
		c.token, map[string]any{"decision": "always"})
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("reply permission = %d", res.StatusCode)
	}
	select {
	case got := <-askCh:
		if got.err != nil || got.d != core.DecisionAlways {
			t.Fatalf("ask = %v / %v", got.d, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ask did not return")
	}
	var approvals struct {
		Approvals []core.Approval `json:"approvals"`
	}
	c.json(http.MethodGet, "/api/approvals", nil, &approvals)
	if len(approvals.Approvals) != 1 {
		t.Fatalf("approvals = %#v", approvals.Approvals)
	}
	res, _ = c.do(http.MethodDelete, "/api/approvals/"+approvals.Approvals[0].ID, c.token, nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete approval = %d", res.StatusCode)
	}
}

// The manual maintenance endpoint must refuse to VACUUM while a turn is open:
// an exclusive lock would stall that turn. With no open turn it runs and answers 200.
func TestCompactEndpointBusyGuard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	dbPath := filepath.Join(dir, "compact-http.db")
	t.Setenv("COPHER_DB", dbPath)
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "tok"
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "tok", http: ts.Client()}

	// No open turn: compaction succeeds.
	res, data := c.do(http.MethodPost, "/api/maintenance/compact", c.token, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("compact with no open turn = %d: %s", res.StatusCode, data)
	}

	// A session still marked running must block compaction with 409.
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := application.Store.CreateSession(context.Background(), core.Session{
		ID: "ses_running", ProjectID: "prj", Location: dir, Title: "running",
		Agent: "build", Model: "fake/echo", Status: core.StatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	res, data = c.do(http.MethodPost, "/api/maintenance/compact", c.token, nil)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("compact with open turn = %d, want 409: %s", res.StatusCode, data)
	}
}
