package httpapi_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/httpapi"
)

// The event door seen from outside: what a webhook may post, what the router is
// handed, and what nobody-with-a-router server answers.

// fakeTriggers stands in for the routing machinery. It records what the endpoint
// decoded and returns a finished record, which is exactly the contract of
// TriggerIngestor — the decisions themselves belong to internal/trigger's tests.
type fakeTriggers struct {
	ingested []core.Trigger
	list     []core.Trigger
	// the last list arguments, so the query-parameter rules are assertable.
	listSource string
	listLimit  int
}

func (f *fakeTriggers) Ingest(_ context.Context, t core.Trigger) (core.Trigger, error) {
	t.ID = "trg_test"
	t.Status = core.TriggerActed
	t.CreatedAt = t.CreatedAt.UTC()
	f.ingested = append(f.ingested, t)
	return t, nil
}

func (f *fakeTriggers) List(_ context.Context, source string, limit int) ([]core.Trigger, error) {
	f.listSource = source
	f.listLimit = limit
	return f.list, nil
}

func newTriggerAPI(t *testing.T, ing httpapi.TriggerIngestor) *api {
	t.Helper()
	cfg := config.Default()
	cfg.Server.Token = "owner-token"
	srv := httpapi.New(httpapi.Deps{
		Cfg:      cfg,
		Triggers: ing,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &api{t: t, base: ts.URL, token: "owner-token", http: ts.Client()}
}

func TestTriggerPostRecordsAndReturnsTheEvent(t *testing.T) {
	f := &fakeTriggers{}
	a := newTriggerAPI(t, f)
	res, data := a.do(http.MethodPost, "/api/triggers", a.token, map[string]any{
		"source": "ci", "thread": "build-7", "text": "the build failed again",
		"meta": map[string]string{"sha": "abc123"},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("post -> %d: %s", res.StatusCode, data)
	}
	var got core.Trigger
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	if got.ID != "trg_test" || got.Status != core.TriggerActed {
		t.Fatalf("the response is not the finished record: %+v", got)
	}
	if got.Source != "ci" || got.Thread != "build-7" || got.Text != "the build failed again" ||
		got.Meta["sha"] != "abc123" {
		t.Fatalf("the router was handed something other than the event: %+v", got)
	}
	if len(f.ingested) != 1 {
		t.Fatalf("ingested = %+v", f.ingested)
	}
}

func TestTriggerPostRefusesWhatItCannotRoute(t *testing.T) {
	cases := map[string]map[string]any{
		"no source":                   {"text": "hi"},
		"a source that needs quoting": {"source": "bad source!", "text": "hi"},
		"an overlong source":          {"source": strings.Repeat("s", 65), "text": "hi"},
		"no text":                     {"source": "ci"},
		"blank text":                  {"source": "ci", "text": "   "},
		"a text over 32KB":            {"source": "ci", "text": strings.Repeat("x", (32<<10)+1)},
	}
	for name, body := range cases {
		f := &fakeTriggers{}
		a := newTriggerAPI(t, f)
		res, data := a.do(http.MethodPost, "/api/triggers", a.token, body)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s -> %d: %s, want 400", name, res.StatusCode, data)
		}
		if len(data) == 0 {
			t.Fatalf("%s: a rejected request must say why", name)
		}
		if len(f.ingested) != 0 {
			t.Fatalf("%s: a rejected event still reached the router", name)
		}
	}
}

func TestTriggerListPassesQueryThrough(t *testing.T) {
	f := &fakeTriggers{list: []core.Trigger{
		{ID: "trg_1", Source: "ci", Status: core.TriggerActed},
	}}
	a := newTriggerAPI(t, f)
	res, data := a.do(http.MethodGet, "/api/triggers?source=ci&limit=7", a.token, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list -> %d: %s", res.StatusCode, data)
	}
	var out struct {
		Triggers []core.Trigger `json:"triggers"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	if len(out.Triggers) != 1 || out.Triggers[0].ID != "trg_1" {
		t.Fatalf("list = %+v", out.Triggers)
	}
	if f.listSource != "ci" || f.listLimit != 7 {
		t.Fatalf("query passed through as source=%q limit=%d", f.listSource, f.listLimit)
	}
	// The defaults and the cap: a client that names nothing gets a page, and a
	// client that names everything is bounded for it.
	if _, _ = a.do(http.MethodGet, "/api/triggers", a.token, nil); f.listLimit != 50 {
		t.Fatalf("default limit = %d, want 50", f.listLimit)
	}
	if _, _ = a.do(http.MethodGet, "/api/triggers?limit=9999", a.token, nil); f.listLimit != 200 {
		t.Fatalf("capped limit = %d, want 200", f.listLimit)
	}
}

// TestTriggerRoutesAbsentWithoutARouter is the conditional-registration rule:
// without a configured intake the endpoints do not exist, so a probe learns
// "this server cannot do that" rather than that a door is merely locked.
func TestTriggerRoutesAbsentWithoutARouter(t *testing.T) {
	cfg := config.Default()
	srv := httpapi.New(httpapi.Deps{
		Cfg: cfg,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	a := &api{t: t, base: ts.URL, http: ts.Client()}
	if res, data := a.do(http.MethodGet, "/api/triggers", "", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("GET with no router -> %d: %s, want 404", res.StatusCode, data)
	}
	// The POST answer is the mux's 405, not a 404: the path still falls under the
	// root pattern, and no method there accepts a POST. Either way, nothing takes
	// the event — which is the point the test is making.
	res, data := a.do(http.MethodPost, "/api/triggers", "", map[string]any{"source": "ci", "text": "x"})
	if res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST with no router -> %d: %s, want 404/405", res.StatusCode, data)
	}
}

// The intake gate seen from outside: who may post as a source, how often, and what
// a sender's own id for an event is worth. These are the three answers a webhook
// operator reads in the docs, so they are asserted here rather than in the store or
// the router, where the mechanisms live.

// signatureFor is what a sender computes. It is written here rather than imported
// from the server so that a change to the check has to be a change to both, which is
// the only way a test of a signature catches a check that stopped checking.
func signatureFor(key string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newTriggerAPIWith(t *testing.T, ing httpapi.TriggerIngestor, tweak func(*config.Config)) *api {
	t.Helper()
	cfg := config.Default()
	cfg.Server.Token = "owner-token"
	tweak(cfg)
	srv := httpapi.New(httpapi.Deps{
		Cfg:      cfg,
		Triggers: ing,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &api{t: t, base: ts.URL, token: "owner-token", http: ts.Client()}
}

// postRaw sends the bytes as they are, because a signature is only meaningful over
// the exact body that arrives: re-marshalling a map here would sign something the
// server never saw.
func (a *api) postRaw(body []byte, headers map[string]string) (*http.Response, []byte) {
	a.t.Helper()
	req, err := http.NewRequest(http.MethodPost, a.base+"/api/triggers", bytes.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := a.http.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, data
}

func TestTriggerSignatureIsRequiredOnceAKeyIsConfigured(t *testing.T) {
	body := []byte(`{"source":"ci","text":"the build failed"}`)
	f := &fakeTriggers{}
	a := newTriggerAPIWith(t, f, func(cfg *config.Config) {
		cfg.Triggers.Secrets = map[string]string{"ci": "s3cret"}
	})

	for name, headers := range map[string]map[string]string{
		"no signature at all":                      nil,
		"the wrong key":                            {"X-Copher-Signature": signatureFor("not-the-key", body)},
		"a signature for other bytes":              {"X-Copher-Signature": signatureFor("s3cret", []byte("something else"))},
		"an algorithm this server does not accept": {"X-Copher-Signature": "sha1=" + strings.Repeat("0", 40)},
		"a digest that is not one":                 {"X-Copher-Signature": "sha256=nothex"},
	} {
		res, data := a.postRaw(body, headers)
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s -> %d: %s, want 401", name, res.StatusCode, data)
		}
	}
	if len(f.ingested) != 0 {
		t.Fatalf("an unsigned or wrongly signed event reached the router: %+v", f.ingested)
	}

	res, data := a.postRaw(body, map[string]string{"X-Copher-Signature": signatureFor("s3cret", body)})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("the right signature -> %d: %s", res.StatusCode, data)
	}
	if len(f.ingested) != 1 {
		t.Fatalf("%d events ingested, want the one signed", len(f.ingested))
	}

	// A source nobody keyed is checked against nothing: the key list is per source,
	// and requiring a signature nobody was given a key for would refuse the ordinary
	// configuration rather than the dangerous one.
	res, data = a.postRaw([]byte(`{"source":"other","text":"hi"}`), nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("an unkeyed source -> %d: %s, want it accepted as before", res.StatusCode, data)
	}
}

// TestTriggerKeyThatWillNotUnlockRefusesItsSource is the one place the startup
// degradation must not reach: a secret that could not be opened is blanked rather
// than fatal, and a blank secret has to mean no events — not no requirement.
func TestTriggerKeyThatWillNotUnlockRefusesItsSource(t *testing.T) {
	f := &fakeTriggers{}
	a := newTriggerAPIWith(t, f, func(cfg *config.Config) {
		cfg.Triggers.Secrets = map[string]string{"ci": ""}
	})
	body := []byte(`{"source":"ci","text":"hi"}`)
	res, data := a.postRaw(body, map[string]string{"X-Copher-Signature": signatureFor("", body)})
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("-> %d: %s, want the source refused outright", res.StatusCode, data)
	}
	for _, want := range []string{"unlock", "secrets status"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the refusal does not say %q: %s", want, data)
		}
	}
	if len(f.ingested) != 0 {
		t.Fatalf("a source with an unreadable key had its event routed anyway: %+v", f.ingested)
	}
}

func TestTriggerRateLimitIsPerSource(t *testing.T) {
	f := &fakeTriggers{}
	a := newTriggerAPIWith(t, f, func(cfg *config.Config) { cfg.Triggers.RatePerMinute = 1 })

	// One per minute buys one at a time: the burst is the minute's worth, so the
	// second request in the same instant is already over it.
	if res, data := a.postRaw([]byte(`{"source":"ci","text":"first"}`), nil); res.StatusCode != http.StatusOK {
		t.Fatalf("the first event -> %d: %s", res.StatusCode, data)
	}
	res, data := a.postRaw([]byte(`{"source":"ci","text":"second"}`), nil)
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the second event -> %d: %s, want 429", res.StatusCode, data)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Error("a 429 that does not say when to come back")
	}

	// The budget belongs to the source that spent it, not to the server or to
	// whoever else is posting at the same moment.
	if res, data := a.postRaw([]byte(`{"source":"alert","text":"node-3"}`), nil); res.StatusCode != http.StatusOK {
		t.Fatalf("a different source -> %d: %s, want its own budget", res.StatusCode, data)
	}
	if res, _ := a.postRaw([]byte(`{"source":"ci","text":"third"}`), nil); res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the limited source was let through by another's traffic")
	}
}

func TestTriggerDedupKeyReachesTheRecord(t *testing.T) {
	f := &fakeTriggers{}
	a := newTriggerAPI(t, f)

	if res, data := a.postRaw([]byte(`{"source":"ci","text":"x","dedup":"d-1"}`), nil); res.StatusCode != http.StatusOK {
		t.Fatalf("-> %d: %s", res.StatusCode, data)
	}
	if got := f.ingested[0].Dedup; got != "d-1" {
		t.Fatalf("body field arrived as %q", got)
	}

	// The header is the same promise in the shape a sender with its own delivery id
	// already has; the body field is what a hand-written client has, and wins when a
	// client sends both.
	res, data := a.postRaw([]byte(`{"source":"ci","text":"x"}`), map[string]string{"Idempotency-Key": "d-2"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("-> %d: %s", res.StatusCode, data)
	}
	if got := f.ingested[1].Dedup; got != "d-2" {
		t.Fatalf("header arrived as %q", got)
	}
	res, data = a.postRaw([]byte(`{"source":"ci","text":"x","dedup":"d-3"}`), map[string]string{"Idempotency-Key": "d-4"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("-> %d: %s", res.StatusCode, data)
	}
	if got := f.ingested[2].Dedup; got != "d-3" {
		t.Fatalf("body and header together arrived as %q, want the body's", got)
	}

	// A key that will not fit the column is refused rather than truncated: the index
	// is the promise, and half a key is a different promise.
	res, data = a.postRaw([]byte(`{"source":"ci","text":"x","dedup":"`+strings.Repeat("d", 300)+`"}`), nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("an overlong key -> %d: %s, want 400", res.StatusCode, data)
	}
	if len(f.ingested) != 3 {
		t.Fatalf("the refused key still reached the router")
	}
}
