package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/secret"
)

// The model panel writes the user-level JSON config. What that promise covers is
// tested from outside: who may write, what lands on disk, and which deletes are
// refused instead of silently rewriting a file this server does not own.

const plainKey = "sk-topsecret-Value123"

type modelList struct {
	Models []struct {
		Ref string `json:"ref"`
	} `json:"models"`
}

func globalPath(t *testing.T) string {
	t.Helper()
	path, err := config.GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func refsIn(t *testing.T, a *jobAPI) []string {
	t.Helper()
	_, data := a.call(http.MethodGet, "/api/models", a.owner, nil)
	var out modelList
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, m := range out.Models {
		refs = append(refs, m.Ref)
	}
	return refs
}

func hasRef(refs []string, ref string) bool {
	for _, r := range refs {
		if r == ref {
			return true
		}
	}
	return false
}

func errText(t *testing.T, data []byte) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("decoding an error response: %v (%s)", err, data)
	}
	return body.Error
}

// A scoped key cannot reach the catalog at all: the baseURL it would pick is where
// every later prompt of that project goes.
func TestModelWriteIsForTheOwnerOnly(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "watcher", Project: "prj_a", ReadOnly: true},
		}
	})
	body := map[string]string{"provider": "demo", "baseURL": "https://demo.test/v1", "model": "alpha"}

	if code, _ := a.call(http.MethodPost, "/api/models", "", body); code != http.StatusUnauthorized {
		t.Fatalf("no token -> %d, want 401", code)
	}
	code, data := a.call(http.MethodPost, "/api/models", "tenant-a", body)
	if code != http.StatusForbidden {
		t.Fatalf("a scoped key -> %d (%s), want 403", code, data)
	}
	if code, data := a.call(http.MethodPost, "/api/models", "watcher", body); code != http.StatusForbidden {
		t.Fatalf("a read-only key -> %d (%s), want 403", code, data)
	}
	// Deleting is held to the same bar, and nothing was written by the refusals.
	if code, _ := a.call(http.MethodDelete, "/api/models?ref=demo/alpha", "tenant-a", nil); code != http.StatusForbidden {
		t.Fatalf("a scoped delete -> %d, want 403", code)
	}
	if _, err := os.Stat(globalPath(t)); !os.IsNotExist(err) {
		t.Fatalf("a refused write still produced the config file (%v)", err)
	}
}

// The happy path both ways: an added model is selectable without a restart, the key
// reaches the file sealed, and the delete takes it back out.
func TestAddAndRemoveModel(t *testing.T) {
	a := newJobAPI(t, nil)

	_, data := a.call(http.MethodPost, "/api/models", a.owner, map[string]string{
		"provider": "demo", "baseURL": "https://demo.test/v1", "apiKey": plainKey, "model": "alpha",
	})
	var res struct {
		Ref    string `json:"ref"`
		Path   string `json:"path"`
		Models []struct {
			Ref string `json:"ref"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatalf("%s", data)
	}
	if res.Ref != "demo/alpha" {
		t.Fatalf("ref %q", res.Ref)
	}
	if !hasRef(refsIn(t, a), "demo/alpha") {
		t.Fatal("the catalog did not hot-reload the new model")
	}

	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), plainKey) {
		t.Fatal("the API key reached the config in the clear")
	}
	if !strings.Contains(string(raw), secret.Marker) {
		t.Fatalf("the key is stored but not sealed:\n%s", raw)
	}
	if strings.Contains(string(data), plainKey) {
		t.Fatal("the API key came back in a response")
	}

	// A second model for the same provider joins the list; the file keeps one entry.
	a.must(http.MethodPost, "/api/models", a.owner, map[string]string{
		"provider": "demo", "baseURL": "https://demo.test/v1", "model": "beta",
	}, nil)
	if !hasRef(refsIn(t, a), "demo/beta") || !hasRef(refsIn(t, a), "demo/alpha") {
		t.Fatalf("the second model replaced the first: %v", refsIn(t, a))
	}

	if _, data := a.call(http.MethodDelete, "/api/models?ref=demo/beta", a.owner, nil); !strings.Contains(string(data), `"ref":"demo/beta"`) {
		t.Fatalf("delete reply: %s", data)
	}
	refs := refsIn(t, a)
	if hasRef(refs, "demo/beta") {
		t.Fatalf("the deleted model is still in the catalog: %v", refs)
	}
	if !hasRef(refs, "demo/alpha") {
		t.Fatalf("the sibling model went with it: %v", refs)
	}
	if _, data := a.call(http.MethodDelete, "/api/models?ref=demo/alpha", a.owner, nil); !strings.Contains(string(data), `"ref":"demo/alpha"`) {
		t.Fatalf("delete of the last model: %s", data)
	}
	if raw, err := os.ReadFile(res.Path); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(raw), `"demo"`) {
		t.Fatalf("the emptied provider lingered:\n%s", raw)
	}
}

// Vendor catalogs name models with slashes ("anthropic/claude-3.5"), and the panel
// once refused them outright. A ref is split at its first slash only, so the whole
// round trip — add, hot-reload, delete — must carry the slashed id unchanged.
func TestAddAndRemoveModelWithSlashedID(t *testing.T) {
	a := newJobAPI(t, nil)
	const ref = "openrouter/anthropic/claude-3.5-sonnet"

	_, data := a.call(http.MethodPost, "/api/models", a.owner, map[string]string{
		"provider": "openrouter", "baseURL": "https://openrouter.ai/api/v1", "model": "anthropic/claude-3.5-sonnet",
	})
	var res struct {
		Ref string `json:"ref"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatalf("%s", data)
	}
	if res.Ref != ref {
		t.Fatalf("ref = %q, want %q", res.Ref, ref)
	}
	if !hasRef(refsIn(t, a), ref) {
		t.Fatalf("the catalog did not hot-reload the slashed model: %v", refsIn(t, a))
	}
	// The delete route cuts the ref at its first slash; the model half must arrive
	// intact, exactly as the panel sends it (encodeURIComponent).
	a.must(http.MethodDelete, "/api/models?ref="+url.QueryEscape(ref), a.owner, nil, nil)
	if hasRef(refsIn(t, a), ref) {
		t.Fatalf("the slashed model survived its delete: %v", refsIn(t, a))
	}
}

// A model this file does not define is reported, not pretended away: it comes from
// a .jsonc, a project config or the environment, and rewriting those would destroy
// what the user wrote there on purpose.
func TestRemoveRefusesAForeignModel(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Providers["inmem"] = config.Provider{
			Type:   "fake",
			Models: []config.ModelConfig{{ID: "only-here", Name: "Only here"}},
		}
	})
	if !hasRef(refsIn(t, a), "inmem/only-here") {
		t.Fatal("the fixture provider is not in the catalog")
	}
	code, data := a.call(http.MethodDelete, "/api/models?ref=inmem/only-here", a.owner, nil)
	if code != http.StatusConflict {
		t.Fatalf("a model from another source -> %d (%s), want 409", code, data)
	}
	if !strings.Contains(errText(t, data), "手动删除") {
		t.Fatalf("the refusal does not say where to delete instead: %s", data)
	}
	if !hasRef(refsIn(t, a), "inmem/only-here") {
		t.Fatal("a refused delete changed the catalog")
	}
}

// The default model is what a new session is given, and this process keeps reading
// it from the config it started with, so pulling it out of the catalog would leave
// every 新建会话 pointing at a model that no longer resolves.
func TestRemoveRefusesTheDefaultModel(t *testing.T) {
	a := newJobAPI(t, nil)
	def := a.app.Cfg.Model
	if def == "" {
		t.Fatal("the fixture has no default model")
	}
	code, data := a.call(http.MethodDelete, "/api/models?ref="+def, a.owner, nil)
	if code != http.StatusConflict {
		t.Fatalf("deleting %s -> %d (%s), want 409", def, code, data)
	}
	if !strings.Contains(errText(t, data), "默认模型") {
		t.Fatalf("the refusal does not name the reason: %s", data)
	}
}

// A half-filled provider is not rejected by the registry — an empty baseURL would
// quietly talk to api.openai.com — so the shape is checked before anything is written.
func TestAddModelRejectsBadShapes(t *testing.T) {
	a := newJobAPI(t, nil)
	good := map[string]string{"provider": "demo", "baseURL": "https://demo.test/v1", "model": "alpha"}
	for name, mutate := range map[string]func(map[string]string){
		"no base url":      func(b map[string]string) { b["baseURL"] = "" },
		"non-http base":    func(b map[string]string) { b["baseURL"] = "demo.test/v1" },
		"no model":         func(b map[string]string) { b["model"] = "" },
		"model with space": func(b map[string]string) { b["model"] = "a b" },
		"no provider":      func(b map[string]string) { b["provider"] = "" },
		"provider slash":   func(b map[string]string) { b["provider"] = "a/b" },
		"the offline id":   func(b map[string]string) { b["provider"] = "fake" },
	} {
		body := map[string]string{}
		for k, v := range good {
			body[k] = v
		}
		mutate(body)
		code, data := a.call(http.MethodPost, "/api/models", a.owner, body)
		if code != http.StatusBadRequest {
			t.Fatalf("%s -> %d (%s), want 400", name, code, data)
		}
	}
	if _, err := os.Stat(globalPath(t)); !os.IsNotExist(err) {
		t.Fatalf("a rejected request still wrote the config (%v)", err)
	}
}

// A delete removes the entry from the one file this program owns. When a commented
// file declares the same model, the next load merges it back, and an answer that only
// said "deleted" would have the model reappear on the list a moment later with no
// explanation of where it came from.
func TestDeleteNamesTheFileThatWillBringTheModelBack(t *testing.T) {
	a := newJobAPI(t, nil)
	handPath := strings.TrimSuffix(globalPath(t), ".json") + ".jsonc"
	if err := os.MkdirAll(filepath.Dir(handPath), 0o700); err != nil {
		t.Fatal(err)
	}
	text := `{
		// written by hand, and never rewritten by the panel
		"providers": {"demo": {"models": [{"id": "beta"}]}},
	}`
	if err := os.WriteFile(handPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	a.must(http.MethodPost, "/api/models", a.owner, map[string]string{
		"provider": "demo", "baseURL": "https://demo.test/v1", "model": "beta",
	}, nil)

	var res struct {
		Ref     string `json:"ref"`
		Warning string `json:"warning"`
	}
	a.must(http.MethodDelete, "/api/models?ref=demo/beta", a.owner, nil, &res)
	if !strings.Contains(res.Warning, handPath) || !strings.Contains(res.Warning, "demo/beta") {
		t.Fatalf("the delete did not name the file that still defines the model: %+v", res)
	}

	// The same delete for a model nothing else defines must stay quiet. A fresh
	// variable, because decoding into the old one leaves a field it never wrote.
	a.must(http.MethodPost, "/api/models", a.owner, map[string]string{
		"provider": "demo", "baseURL": "https://demo.test/v1", "model": "gamma",
	}, nil)
	var quiet struct {
		Ref     string `json:"ref"`
		Warning string `json:"warning"`
	}
	a.must(http.MethodDelete, "/api/models?ref=demo/gamma", a.owner, nil, &quiet)
	if quiet.Warning != "" {
		t.Fatalf("a model only the JSON file defined came back with a warning: %q", quiet.Warning)
	}
}
