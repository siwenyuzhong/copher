package httpapi_test

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

// A picture in the transcript holds a path under <state>/blobs, which is deliberately
// outside the workspace — the vision pipeline keeps its bytes there rather than dropping a
// screenshot beside the user's sources. So /api/fs/raw has to answer for that root as well
// as the project one, and still refuse the directory the two are nested in.
func TestRawServesTheProjectAndTheBlobStore(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		// A workspace nested under the state directory, so the blob store becomes a
		// sibling instead of something the project root already covers.
		nested := filepath.Join(cfg.Workdir, "work")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg.Workdir = nested
		cfg.Root = nested
	})

	if err := os.WriteFile(filepath.Join(a.app.Cfg.Root, "note.txt"), []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, blob, err := a.app.Blobs.Put([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 'x'})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(blob, a.app.Cfg.Root+string(os.PathSeparator)) {
		t.Fatalf("the blob landed inside the project (%s); this test would prove nothing", blob)
	}
	// Beside the store, under the state directory: reachable by neither root.
	neighbour := filepath.Join(filepath.Dir(a.app.Blobs.Dir()), "secrets")
	if err := os.WriteFile(neighbour, []byte("do not read"), 0o600); err != nil {
		t.Fatal(err)
	}

	get := func(query, token string) (int, string, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, a.srv.URL+"/api/fs/raw?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := a.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Content-Type"), data
	}

	if code, _, data := get("path="+url.QueryEscape("note.txt"), a.owner); code != http.StatusOK || string(data) != "plain" {
		t.Fatalf("project file = %d %q", code, data)
	}

	// The extensionless blob: ?name= is what tells the route its media type, because
	// there is nothing in the path for mime.TypeByExtension to read.
	code, ctype, data := get("path="+url.QueryEscape(blob)+"&name="+url.QueryEscape("shot.png"), a.owner)
	if code != http.StatusOK || !strings.HasPrefix(ctype, "image/png") {
		t.Fatalf("blob = %d type=%q body=%q", code, ctype, data)
	}

	// Nothing outside those two roots is reachable, whichever way it is spelled.
	for _, q := range []string{
		"path=" + url.QueryEscape(neighbour),
		"path=" + url.QueryEscape(filepath.Join(a.app.Blobs.Dir(), "..", "secrets")),
	} {
		if code, _, body := get(q, a.owner); code != http.StatusBadRequest {
			t.Fatalf("%q = %d, want the containment refusal: %s", q, code, body)
		}
	}

	// ?name= labels what a file is; it must never choose which file is read.
	if code, _, data := get("path="+url.QueryEscape("note.txt")+"&name="+url.QueryEscape("../../secrets"), a.owner); code != http.StatusOK || string(data) != "plain" {
		t.Fatalf("a hostile name changed the read: %d %q", code, data)
	}

	if code, _, _ := get("path="+url.QueryEscape("note.txt"), ""); code != http.StatusUnauthorized {
		t.Fatalf("raw without a token = %d", code)
	}
}
