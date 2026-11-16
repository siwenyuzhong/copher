package httpapi_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"copher/internal/config"
	"copher/internal/httpapi"
	"copher/internal/shell"
)

// terminals is a server with just enough around it to exercise the terminal routes:
// the whole app would need providers and a database, and neither is what is under test
// here. The configuration is handed to `setup` before the router is built, because
// whether these routes exist at all is decided at that moment.
type terminals struct {
	ts     *httptest.Server
	cfg    *config.Config
	live   *shell.Terminals
	client *api
}

// spawn asks for a terminal and returns the ID, which is what nearly every test here
// starts by doing.
func (f *terminals) spawn(t *testing.T, body map[string]any) string {
	t.Helper()
	var view struct {
		ID    string `json:"id"`
		Scope string `json:"scope"`
		State string `json:"state"`
		Pid   int    `json:"pid"`
		Cols  int    `json:"cols"`
		Rows  int    `json:"rows"`
	}
	f.client.json(http.MethodPost, "/api/terminals", body, &view)
	if view.ID == "" {
		t.Fatalf("spawn %#v = %#v", body, view)
	}
	return view.ID
}

// listedTerminal is what GET /api/terminals answers with, minus the fields no test
// here reads.
type listedTerminal struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
	State string `json:"state"`
	Cols  int    `json:"cols"`
	Rows  int    `json:"rows"`
}

func (f *terminals) list(t *testing.T, scope string) []listedTerminal {
	t.Helper()
	path := "/api/terminals"
	if scope != "" {
		path += "?scope=" + scope
	}
	var out []listedTerminal
	f.client.json(http.MethodGet, path, nil, &out)
	return out
}

func newTerminals(t *testing.T, setup func(*config.Config)) *terminals {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "terms.db"))
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Root = dir
	cfg.Workdir = dir
	// The confinement profile is inherited from the same configuration the shell tool
	// reads, and internal/shell proves each profile on its own. Off here keeps a sandbox
	// a CI runner cannot apply from looking like a broken endpoint.
	cfg.Shell.Sandbox = "off"
	if setup != nil {
		setup(cfg)
	}

	live := shell.NewTerminals()
	t.Cleanup(func() { live.RemoveAll() })
	ts := httptest.NewServer(httpapi.New(httpapi.Deps{
		Cfg:       cfg,
		Terminals: live,
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler())
	t.Cleanup(ts.Close)
	return &terminals{
		ts:     ts,
		cfg:    cfg,
		live:   live,
		client: &api{t: t, base: ts.URL, token: "secret", http: ts.Client()},
	}
}

// terminalsOn is what every test below asks for except the one that proves the routes
// are absent without it.
func terminalsOn(cfg *config.Config) { cfg.Server.Terminals = true }

type terminalFrame struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	ID      string `json:"id,omitempty"`
	Cursor  int64  `json:"cursor,omitempty"`
	Dropped int64  `json:"dropped,omitempty"`
	State   string `json:"state,omitempty"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	Host    string `json:"host,omitempty"`
	Owner   string `json:"owner,omitempty"`
	// Sanitized says the bytes on this socket had the sequences a renderer should not
	// obey taken out of them, which is the default for a terminal on another machine.
	Sanitized bool `json:"sanitized,omitempty"`
	// Writable says this socket may put keystrokes into the terminal, and Drive names
	// whoever holds the keyboard at the moment the socket opened.
	Writable bool   `json:"writable"`
	Drive    string `json:"drive,omitempty"`
}

func (f terminalFrame) bytes() string {
	data, err := base64.StdEncoding.DecodeString(f.Data)
	if err != nil {
		return ""
	}
	return string(data)
}

// readFrame waits for the next message, so a socket that goes quiet is a failure with
// a line number rather than a hung test.
func readFrame(t *testing.T, conn *websocket.Conn) terminalFrame {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	var f terminalFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("decode frame %s: %v", raw, err)
	}
	return f
}

// until drains frames until one satisfies want, because a test cannot know how many
// chunks one program's output arrived in.
func until(t *testing.T, conn *websocket.Conn, want func(terminalFrame) bool) terminalFrame {
	t.Helper()
	for i := 0; i < 40; i++ {
		f := readFrame(t, conn)
		if want(f) {
			return f
		}
	}
	t.Fatal("never saw the expected frame")
	return terminalFrame{}
}

// silence asserts that nothing more is coming. It is how a test proves a reconnect
// replayed nothing.
func silence(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("expected nothing more on the socket")
	}
}

func (f *terminals) attach(t *testing.T, path string) *websocket.Conn {
	t.Helper()
	wsURL := "ws://" + strings.TrimPrefix(f.ts.URL, "http://") + path
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", wsURL, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// refused is the same dial, for the cases where being turned away is the point.
func (f *terminals) refused(t *testing.T, path string, header http.Header) *http.Response {
	t.Helper()
	wsURL := "ws://" + strings.TrimPrefix(f.ts.URL, "http://") + path
	conn, res, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err == nil {
		conn.Close()
		t.Fatalf("%s was dialed successfully", wsURL)
	}
	return res
}

// With the configuration off, a request that would have started a program must not
// start one. The status the router gives back is the UI fallback's business — what
// this asserts is that no shell came out of it.
func TestTerminalsAbsentByDefault(t *testing.T) {
	f := newTerminals(t, nil)

	res, data := f.client.do(http.MethodPost, "/api/terminals", f.client.token,
		map[string]any{"command": "printf should-not-run"})
	if res.StatusCode/100 == 2 {
		t.Fatalf("a spawn was accepted with server.terminals off: %d %s", res.StatusCode, data)
	}
	if f.live.Count() != 0 {
		t.Fatalf("%d terminals were created with server.terminals off", f.live.Count())
	}
	// The list route is not registered either, so the page comes back instead of a
	// listing — which is the only way a disabled feature can answer a browser.
	res, data = f.client.do(http.MethodGet, "/api/terminals", f.client.token, nil)
	if strings.Contains(string(data), "\"id\"") {
		t.Fatalf("terminals were listed with the feature off: %s", data)
	}
	if res.StatusCode/100 == 2 {
		t.Fatalf("list accepted with the feature off: %d", res.StatusCode)
	}
	if got := f.refused(t, "/api/terminals/tr1/attach?token=secret", nil); got != nil && got.StatusCode/100 == 2 {
		t.Fatalf("an attach was allowed with the feature off: %d", got.StatusCode)
	}
}

func TestTerminalsNeedAToken(t *testing.T) {
	f := newTerminals(t, terminalsOn)

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/terminals"},
		{http.MethodPost, "/api/terminals"},
		{http.MethodDelete, "/api/terminals/tr1"},
	} {
		res, _ := f.client.do(route.method, route.path, "", nil)
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s without a token = %d, want 401", route.method, route.path, res.StatusCode)
		}
	}
	// healthz stays free: that is what the desktop shell probes before it opens a window.
	if res, _ := f.client.do(http.MethodGet, "/healthz", "", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", res.StatusCode)
	}
	id := f.spawn(t, map[string]any{"command": "printf hi"})
	f.refused(t, "/api/terminals/"+id+"/attach", nil)
}

// The upgrade gets an origin check the rest of the browser-facing API does not need: a
// page from somewhere else must not attach just because it found the port.
func TestTerminalRefusesAnotherOrigin(t *testing.T) {
	f := newTerminals(t, terminalsOn)
	id := f.spawn(t, map[string]any{"command": "printf hi"})

	res := f.refused(t, "/api/terminals/"+id+"/attach?token=secret",
		http.Header{"Origin": {"http://evil.example"}})
	if res == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("a foreign origin got %v, want 403", res)
	}
	// The page this server serves is the one allowed in, and a wrong token on it is
	// still refused by the auth layer before the upgrade happens.
	res = f.refused(t, "/api/terminals/"+id+"/attach?token=nope",
		http.Header{"Origin": {f.ts.URL}})
	if res == nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("same origin with a wrong token got %v, want 401", res)
	}
}

func TestTerminalLifecycle(t *testing.T) {
	f := newTerminals(t, terminalsOn)

	// A command line rather than an argv: the launcher that runs this is the one the
	// agent's own shell tool uses, so quoting behaves the same here as it does for a
	// model.
	view := struct {
		ID    string
		Scope string
		Cols  int
		Rows  int
	}{}
	f.client.json(http.MethodPost, "/api/terminals", map[string]any{
		"command": "printf ready", "cols": 100, "rows": 30,
	}, &view)
	if view.Scope != "http" {
		t.Fatalf("scope = %q, want the default http scope", view.Scope)
	}

	conn := f.attach(t, "/api/terminals/"+view.ID+"/attach?token=secret")
	if ready := readFrame(t, conn); ready.Type != "ready" || ready.ID != view.ID {
		t.Fatalf("first frame = %#v", ready)
	}
	seen := until(t, conn, func(fr terminalFrame) bool { return strings.Contains(fr.bytes(), "ready") })
	if seen.Cursor == 0 {
		t.Fatalf("an output frame has to carry the next cursor: %#v", seen)
	}
	// The program finished, so the socket is told and then closed rather than left
	// open on a shell that prints nothing more.
	exit := until(t, conn, func(fr terminalFrame) bool { return fr.Type == "exit" })
	if exit.State != string(shell.StateExited) {
		t.Fatalf("exit frame = %#v", exit)
	}

	// A tab that opens with no command wants a shell — the thing a person can actually
	// type into, not a -c wrapper that prints one line and exits.
	shellID := f.spawn(t, map[string]any{"cols": 100, "rows": 30})
	interactive := f.attach(t, "/api/terminals/"+shellID+"/attach?token=secret")
	if err := interactive.WriteJSON(terminalFrame{
		Type: "input",
		Data: base64.StdEncoding.EncodeToString([]byte("echo from-send\n")),
	}); err != nil {
		t.Fatal(err)
	}
	until(t, interactive, func(fr terminalFrame) bool { return strings.Contains(fr.bytes(), "from-send") })

	// Resize reaches the pty, which is what makes a full-screen program redraw.
	if err := interactive.WriteJSON(terminalFrame{Type: "resize", Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := f.list(t, "")
		if len(got) == 2 && got[1].Cols == 120 && got[1].Rows == 40 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resize never reached the terminal: %#v", f.list(t, ""))
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Reconnecting from the offset the server reported costs nothing: the program is
	// still running, but everything it had printed up to that offset is not sent again.
	// Reconnecting from no offset at all is what a first visit looks like, and it does
	// replay — which is the difference the cursor is there to make.
	resumeID := f.spawn(t, map[string]any{"command": "printf first; sleep 20; printf second"})
	old := f.attach(t, "/api/terminals/"+resumeID+"/attach?token=secret")
	caught := until(t, old, func(fr terminalFrame) bool { return strings.Contains(fr.bytes(), "first") })
	old.Close()

	quiet := f.attach(t, "/api/terminals/"+resumeID+
		"/attach?token=secret&cursor="+strconv.FormatInt(caught.Cursor, 10))
	if ready := readFrame(t, quiet); ready.Type != "ready" {
		t.Fatalf("reconnect first frame = %#v", ready)
	}
	silence(t, quiet)

	behind := f.attach(t, "/api/terminals/"+resumeID+"/attach?token=secret")
	until(t, behind, func(fr terminalFrame) bool { return strings.Contains(fr.bytes(), "first") })

	// A delete is explicit, and it belongs to its scope.
	res, data := f.client.do(http.MethodDelete, "/api/terminals/"+resumeID+"?scope=other", f.client.token, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-scope delete = %d: %s", res.StatusCode, data)
	}
	f.client.json(http.MethodDelete, "/api/terminals/"+resumeID, nil, nil)
	for _, g := range f.list(t, "") {
		if g.ID == resumeID {
			t.Fatalf("the terminal survived its delete: %#v", g)
		}
	}
}

// A terminal that outlives its socket is the reason this endpoint exists at all: a
// closed tab that also ended the program would just be a slower shell tool.
func TestTerminalOutlivesItsSocket(t *testing.T) {
	f := newTerminals(t, terminalsOn)
	id := f.spawn(t, map[string]any{"command": "sleep 30"})

	f.attach(t, "/api/terminals/"+id+"/attach?token=secret").Close()

	got := f.list(t, "")
	if len(got) != 1 || got[0].State == string(shell.StateExited) {
		t.Fatalf("the program ended with its socket: %#v", got)
	}
	f.client.json(http.MethodDelete, "/api/terminals/"+id, nil, nil)
}

// An ID is not an introduction: another scope's terminal has to be asked for by name,
// which is also what lets the UI watch one the agent opened.
func TestTerminalScopeIsEnforced(t *testing.T) {
	f := newTerminals(t, terminalsOn)
	id := f.spawn(t, map[string]any{"command": "printf scoped", "scope": "session-42"})

	if got := f.list(t, ""); len(got) != 0 {
		t.Fatalf("the default scope saw another scope's terminal: %#v", got)
	}
	res, data := f.client.do(http.MethodDelete, "/api/terminals/"+id, f.client.token, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-scope delete = %d: %s", res.StatusCode, data)
	}
	f.refused(t, "/api/terminals/"+id+"/attach?token=secret", nil)

	if got := f.list(t, "session-42"); len(got) != 1 || got[0].ID != id {
		t.Fatalf("naming the scope should reach it: %#v", got)
	}
	f.client.json(http.MethodDelete, "/api/terminals/"+id+"?scope=session-42", nil, nil)
}

// The bound is per scope and it is the number the shell tool already reads, so one
// browser tab cannot fill the process.
func TestTerminalLimit(t *testing.T) {
	f := newTerminals(t, func(cfg *config.Config) {
		cfg.Server.Terminals = true
		cfg.Shell.MaxTerminals = 1
	})

	res, data := f.client.do(http.MethodPost, "/api/terminals", f.client.token,
		map[string]any{"command": "sleep 20"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("first spawn = %d: %s", res.StatusCode, data)
	}
	res, data = f.client.do(http.MethodPost, "/api/terminals", f.client.token,
		map[string]any{"command": "sleep 20"})
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second spawn = %d: %s", res.StatusCode, data)
	}
	// Another scope keeps its own budget.
	res, data = f.client.do(http.MethodPost, "/api/terminals", f.client.token,
		map[string]any{"command": "sleep 20", "scope": "session-7"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("spawn in another scope = %d: %s", res.StatusCode, data)
	}
}

// A working directory outside the workspace is refused the way reading a file outside
// it is, and one inside it is where the program actually starts.
func TestTerminalCwdStaysInside(t *testing.T) {
	f := newTerminals(t, terminalsOn)

	res, data := f.client.do(http.MethodPost, "/api/terminals", f.client.token, map[string]any{
		"command": "printf escape", "cwd": "../../etc",
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("cwd escape = %d: %s", res.StatusCode, data)
	}

	subdir := filepath.Join(f.cfg.Root, "sub")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := f.spawn(t, map[string]any{"command": "pwd", "cwd": "sub"})
	conn := f.attach(t, "/api/terminals/"+id+"/attach?token=secret")
	until(t, conn, func(fr terminalFrame) bool {
		return strings.HasSuffix(strings.TrimSpace(fr.bytes()), "sub")
	})
	f.client.json(http.MethodDelete, "/api/terminals/"+id, nil, nil)
}

// A tab with no cwd opens where the user is standing, not at the repository above them.
// Root is the nearest repository marker upward, so the two differ exactly in the case
// that matters: the workspace is a subfolder of a repo.
func TestTerminalOpensInWorkspace(t *testing.T) {
	f := newTerminals(t, func(cfg *config.Config) {
		cfg.Server.Terminals = true
		cfg.Workdir = filepath.Join(cfg.Root, "workspace")
	})
	if err := os.Mkdir(f.cfg.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}

	id := f.spawn(t, map[string]any{"command": "pwd"})
	conn := f.attach(t, "/api/terminals/"+id+"/attach?token=secret")
	until(t, conn, func(fr terminalFrame) bool {
		return strings.HasSuffix(strings.TrimSpace(fr.bytes()), "workspace")
	})
	f.client.json(http.MethodDelete, "/api/terminals/"+id, nil, nil)
}

// The scope is written by the client, so it cannot be taken at face value: a key
// pinned to one project that names another project's conversation would otherwise be
// handed that project's shell — and on a remote one, its keyboard.
func TestTerminalScopeStopsAtTheTenantLine(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Terminals = true
		cfg.Shell.Sandbox = "off"
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "tenant-b", Project: "prj_b"},
		}
	})

	mine := createSessionAs(a, "tenant-a")
	theirs := createSessionAs(a, "tenant-b")

	// A tenant's own shells live in a namespace of their own, so two projects' tabs
	// are not the same list even though both were opened the same plain way.
	var opened struct {
		ID    string `json:"id"`
		Scope string `json:"scope"`
	}
	a.must(http.MethodPost, "/api/terminals", "tenant-a", map[string]any{"command": "sleep 30"}, &opened)
	if !strings.HasSuffix(opened.Scope, "prj_a") {
		t.Errorf("scope = %q, want the tenant's own namespace", opened.Scope)
	}

	code, _ := a.call(http.MethodDelete, "/api/terminals/"+opened.ID, "tenant-b", nil)
	if code < 400 {
		t.Errorf("deleting another tenant's tab answered %d, want a refusal", code)
	}
	// Naming a conversation the key does not own is answered the way an unknown id is,
	// so a guesser cannot tell the two apart.
	if code, _ := a.call(http.MethodGet, "/api/terminals?scope="+mine.ID, "tenant-b", nil); code != http.StatusNotFound {
		t.Errorf("another project's session scope answered %d, want 404", code)
	}
	// Its own conversation stays reachable.
	if code, _ := a.call(http.MethodGet, "/api/terminals?scope="+theirs.ID, "tenant-b", nil); code != http.StatusOK {
		t.Errorf("the tenant's own session scope answered %d, want 200", code)
	}

	// The owner's master token keeps the old reach, because it is the desktop shell's
	// own token and it watches whichever conversation it names.
	if code, data := a.call(http.MethodGet, "/api/terminals?scope="+mine.ID, a.owner, nil); code != http.StatusOK {
		t.Fatalf("the master token naming another key's session answered %d: %s", code, data)
	}
}
