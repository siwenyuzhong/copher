package mcpsrv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/agent"
	"copher/internal/commands"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
	"copher/internal/store"
	"copher/internal/tool"
)

type harness struct {
	srv *Server
	cfg *config.Config
}

func newHarness(t *testing.T, allow []string, mode string) *harness {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	workdir := filepath.Join(dir, "work")
	if err := os.MkdirAll(filepath.Join(workdir, ".copher", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "hello.txt"), []byte("workspace content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, ".copher", "commands", "summarize.md"),
		[]byte("---\nname: summarize\ndescription: 总结一个文件\nargument-hint: <path>\n---\n\n总结一下 $1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Workdir = workdir
	cfg.Root = workdir

	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	providers, err := provider.NewRegistry(cfg)
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	tools := tool.Catalog(nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := agent.New(cfg, providers, tools, nil, log)
	mgr := session.NewManager(st, cfg, log)
	mgr.SetRunner(eng)
	cd, err := commands.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Deps{
		Cfg: cfg, Engine: eng, Tools: tools, Sessions: mgr, Commands: cd,
		Log: log, Allow: allow, Mode: mode,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		mgr.Close()
		st.Close()
	})
	srv.cwd = workdir
	return &harness{srv: srv, cfg: cfg}
}

// call runs one JSON-RPC request through Handle and returns the raw result.
func (h *harness) call(t *testing.T, method string, params any) json.RawMessage {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, rerr := h.srv.Handle(context.Background(), method, raw)
	if rerr != nil {
		t.Fatalf("%s failed: %s", method, rerr.Message)
	}
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInitializeAdvertisesTheThreeFeatures(t *testing.T) {
	h := newHarness(t, nil, "")
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools     map[string]any `json:"tools"`
			Resources map[string]any `json:"resources"`
			Prompts   map[string]any `json:"prompts"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(h.call(t, "initialize", map[string]any{}), &res); err != nil {
		t.Fatal(err)
	}
	if res.ProtocolVersion != ProtocolVersion {
		t.Fatalf("protocol %q", res.ProtocolVersion)
	}
	if res.Capabilities.Tools == nil || res.Capabilities.Resources == nil || res.Capabilities.Prompts == nil {
		t.Fatalf("capabilities: %+v", res.Capabilities)
	}
	if res.ServerInfo.Name != "copher" {
		t.Fatalf("serverInfo %+v", res.ServerInfo)
	}
	// A client that asked for a revision this server also implements is answered
	// with the one it named; one that asked for something unknown gets the server's
	// own, which is the only version it can honestly keep to.
	for _, tc := range []struct{ asked, got string }{
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		{"1999-01-01", ProtocolVersion},
	} {
		var neg struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(h.call(t, "initialize", map[string]any{
			"protocolVersion": tc.asked,
		}), &neg); err != nil {
			t.Fatal(err)
		}
		if neg.ProtocolVersion != tc.got {
			t.Fatalf("asked %q, answered %q, want %q", tc.asked, neg.ProtocolVersion, tc.got)
		}
	}
}

func TestSocketKeepsMutatingAndExecutingToolsOffByDefault(t *testing.T) {
	h := newHarness(t, nil, "")
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(h.call(t, "tools/list", map[string]any{}), &res); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "read") {
		t.Fatalf("read should be offered, got %q", joined)
	}
	// Compared by name, not by substring: "shell_session" is a different tool from
	// "shell" and "lsp_rename" a different one from "lsp", and both halves of that
	// pair have to be gone here. A persistent shell reports itself as un-mutating so
	// that polling can run beside other tools, which is exactly why the socket cannot
	// trust that flag alone: it runs whatever it is given. The background tool is the
	// same case one step further — it neither mutates nor spawns, and it still signals
	// processes the conversation started.
	// The browser is the same shape as the persistent shell: it writes nothing the
	// session owns, and it starts a program and reaches the network.
	for _, banned := range []string{"edit", "write", "shell", "shell_session", "terminal",
		"background", "subagent", "multi_edit", "git", "patch", "lsp_rename", "delete_file", "move_file",
		"browser"} {
		for _, got := range names {
			if got == banned {
				t.Fatalf("%q must not be offered without -allow (got %q)", banned, joined)
			}
		}
	}
	// The read-only file tools are the point of the socket, so they must survive
	// the default filter.
	for _, wanted := range []string{"list_dir", "read_many", "get_diagnostics", "get_file_outline"} {
		found := false
		for _, got := range names {
			if got == wanted {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%q should be offered by default, got %q", wanted, joined)
		}
	}
}

// The hole this closes: a client that names nothing in the allow list still holds a
// shell if the filter only reads Mutating().
func TestShellSessionIsRefusedUntilAllowed(t *testing.T) {
	h := newHarness(t, nil, "")
	if _, rerr := h.srv.Handle(context.Background(), "tools/call",
		mustJSON(map[string]any{"name": "shell_session",
			"arguments": map[string]any{"op": "run", "command": "echo hi"}})); rerr == nil {
		t.Fatal("a command ran over a socket nobody authorized")
	} else if !strings.Contains(rerr.Message, "-allow") {
		t.Fatalf("refusal did not say how to widen it: %s", rerr.Message)
	}
	h2 := newHarness(t, []string{"shell_session"}, "")
	if _, rerr := h2.srv.Handle(context.Background(), "tools/call",
		mustJSON(map[string]any{"name": "shell_session",
			"arguments": map[string]any{"op": "run", "command": "echo hi"}})); rerr != nil {
		t.Fatalf("an allowed shell was refused: %s", rerr.Message)
	}
}

func TestAllowWidensTheAdvertisedAndCallableSet(t *testing.T) {
	h := newHarness(t, []string{"write"}, "")
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(h.call(t, "tools/list", map[string]any{}), &res); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tl := range res.Tools {
		if tl.Name == "write" {
			found = true
		}
	}
	if !found {
		t.Fatal("an allowed tool should appear in tools/list")
	}
	// Calling it runs the real tool, which writes into the workspace.
	out := h.call(t, "tools/call", map[string]any{
		"name":      "write",
		"arguments": map[string]any{"path": "made-by-mcp.txt", "content": "written\n"},
	})
	if !bytes.Contains(out, []byte("made-by-mcp.txt")) && !bytes.Contains(out, []byte("written")) {
		t.Fatalf("unexpected result: %s", out)
	}
	if _, err := os.Stat(filepath.Join(h.srv.cwd, "made-by-mcp.txt")); err != nil {
		t.Fatalf("the tool did not write: %v", err)
	}
}

func TestDenyLayerRefusesWhatTheAllowListAdmits(t *testing.T) {
	h := newHarness(t, []string{"*"}, "")
	// A recursive delete is asked about by the base policy; over a socket nobody
	// can answer, so it must be refused even with every tool allowed.
	res, rerr := h.srv.Handle(context.Background(), "tools/call", mustJSON(map[string]any{
		"name":      "shell",
		"arguments": map[string]any{"command": "rm -rf " + h.srv.cwd},
	}))
	out := ""
	if rerr != nil {
		out = rerr.Message
	} else {
		data, _ := json.Marshal(res)
		out = string(data)
	}
	if !strings.Contains(out, "denied by policy") && !strings.Contains(out, "rejected") && !strings.Contains(out, "not allowed") {
		t.Fatalf("a destructive command must be refused, got %q", out)
	}
	if _, err := os.Stat(h.srv.cwd); err != nil {
		t.Fatal("the workspace was destroyed")
	}
}

func TestPlanModeRefusesWritesOverTheSocket(t *testing.T) {
	h := newHarness(t, []string{"*"}, core.ModePlan)
	res, rerr := h.srv.Handle(context.Background(), "tools/call", mustJSON(map[string]any{
		"name":      "write",
		"arguments": map[string]any{"path": "should-not-exist.txt", "content": "x"},
	}))
	out := ""
	if rerr != nil {
		out = rerr.Message
	} else {
		data, _ := json.Marshal(res)
		out = string(data)
	}
	if !strings.Contains(out, "denied by policy") && !strings.Contains(out, "rejected") {
		t.Fatalf("planning should refuse the write, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(h.srv.cwd, "should-not-exist.txt")); err == nil {
		t.Fatal("the file was written while planning")
	}
}

func TestUnknownToolAndDisallowedCallSayWhy(t *testing.T) {
	h := newHarness(t, nil, "")
	_, rerr := h.srv.Handle(context.Background(), "tools/call", mustJSON(map[string]any{"name": "nope"}))
	if rerr == nil || !strings.Contains(rerr.Message, "unknown tool") {
		t.Fatalf("want an unknown-tool error, got %v", rerr)
	}
	_, rerr = h.srv.Handle(context.Background(), "tools/call", mustJSON(map[string]any{"name": "edit"}))
	if rerr == nil || !strings.Contains(rerr.Message, `-allow`) {
		t.Fatalf("want the allow-list hint, got %v", rerr)
	}
}

func TestResourcesListReadAndEscape(t *testing.T) {
	h := newHarness(t, nil, "")
	// The conventional place a workspace keeps a live credential.
	if err := os.WriteFile(filepath.Join(h.cfg.Workdir, ".env"), []byte("TOKEN=secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Resources []struct {
			URI string `json:"uri"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(h.call(t, "resources/list", map[string]any{}), &list); err != nil {
		t.Fatal(err)
	}
	want := fileURIPrefix + "hello.txt"
	found := false
	for _, r := range list.Resources {
		if r.URI == want {
			found = true
		}
		if strings.Contains(r.URI, ".env") || strings.Contains(r.URI, "/.copher/") {
			t.Fatalf("a dotted file is advertised as a resource a peer can read: %s", r.URI)
		}
	}
	if !found {
		t.Fatalf("%s missing from %d resources", want, len(list.Resources))
	}
	var read struct {
		Contents []struct {
			Text string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(h.call(t, "resources/read", map[string]any{"uri": want}), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Contents) == 0 || !strings.Contains(read.Contents[0].Text, "workspace content") {
		t.Fatalf("unexpected contents %+v", read.Contents)
	}
	// The front door must not become a reader for the whole machine.
	if _, rerr := h.srv.Handle(context.Background(), "resources/read",
		mustJSON(map[string]any{"uri": fileURIPrefix + "../../etc/hosts"})); rerr == nil {
		t.Fatal("a resource escaping the workspace was served")
	}
	// Not advertised is not the same as not readable: a peer that guesses the name
	// must still be refused.
	if _, rerr := h.srv.Handle(context.Background(), "resources/read",
		mustJSON(map[string]any{"uri": fileURIPrefix + ".env"})); rerr == nil {
		t.Fatal("a hidden credential file was served on request")
	}
}

func TestPromptsComeFromCommandFiles(t *testing.T) {
	h := newHarness(t, nil, "")
	var list struct {
		Prompts []struct {
			Name      string `json:"name"`
			Arguments []struct {
				Name string `json:"name"`
			} `json:"arguments"`
		} `json:"prompts"`
	}
	if err := json.Unmarshal(h.call(t, "prompts/list", map[string]any{}), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Prompts) != 1 || list.Prompts[0].Name != "summarize" {
		t.Fatalf("prompts %+v", list.Prompts)
	}
	if len(list.Prompts[0].Arguments) != 1 || list.Prompts[0].Arguments[0].Name != "path" {
		t.Fatalf("arguments %+v", list.Prompts[0].Arguments)
	}
	var got struct {
		Messages []struct {
			Role    string `json:"role"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(h.call(t, "prompts/get", map[string]any{
		"name": "summarize", "arguments": map[string]any{"path": "hello.txt"},
	}), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) == 0 || got.Messages[0].Role != "user" {
		t.Fatalf("messages %+v", got.Messages)
	}
	if !strings.Contains(got.Messages[0].Content.Text, "总结一下 hello.txt") {
		t.Fatalf("the argument was not expanded: %q", got.Messages[0].Content.Text)
	}
}

func TestStdioRoundTripAndNotifications(t *testing.T) {
	h := newHarness(t, nil, "")
	var in bytes.Buffer
	for _, line := range []any{
		rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "initialize", Params: mustJSON(map[string]any{})},
		rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized", Params: mustJSON(map[string]any{})},
		rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(`2`), Method: "tools/list", Params: mustJSON(map[string]any{})},
	} {
		data, _ := json.Marshal(line)
		in.Write(data)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.srv.Serve(ctx, &in, &out); err != nil {
		t.Fatal(err)
	}
	var reps []rpcReply
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var rep rpcReply
		if err := json.Unmarshal([]byte(line), &rep); err != nil {
			t.Fatalf("bad frame %q: %v", line, err)
		}
		reps = append(reps, rep)
	}
	// The notification must not have produced a reply: only the two requests did.
	if len(reps) != 2 {
		t.Fatalf("replies %d, want 2 (notifications are never answered)", len(reps))
	}
	if string(reps[0].ID) != "1" || string(reps[1].ID) != "2" {
		t.Fatalf("ids came back wrong: %s %s", reps[0].ID, reps[1].ID)
	}
	data, _ := json.Marshal(reps[1].Result)
	if !bytes.Contains(data, []byte("\"read\"")) {
		t.Fatalf("tools/list result %s", data)
	}
}

// lateTool is a tool that appears after the session has started, which is the only
// thing a list_changed notification is for.
type lateTool struct{ name string }

func (l lateTool) Name() string        { return l.name }
func (l lateTool) Description() string { return "showed up later" }
func (l lateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (l lateTool) Mutating() bool { return false }
func (l lateTool) Authorize(json.RawMessage) (string, []string, error) {
	return l.name, nil, nil
}
func (l lateTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	return tool.Result{Output: "ran"}, nil
}

// The stdio transport has no event stream, so the push goes down the same pipe the
// replies use. A server that advertises listChanged but can only write it between
// two requests is advertising something it does not have.
func TestStdioPushesListChanged(t *testing.T) {
	h := newHarness(t, nil, "")
	reqRead, reqWrite := io.Pipe()   // the client's requests
	respRead, respWrite := io.Pipe() // the server's replies and pushes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- h.srv.Serve(ctx, reqRead, respWrite) }()

	send := func(id, method string) {
		data, err := json.Marshal(rpcRequest{
			JSONRPC: "2.0", ID: json.RawMessage(id), Method: method,
			Params: mustJSON(map[string]any{"protocolVersion": ProtocolVersion}),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reqWrite.Write(append(data, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	lines := make(chan string, 16)
	go func() {
		scan := bufio.NewScanner(respRead)
		scan.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for scan.Scan() {
			lines <- scan.Text()
		}
		close(lines)
	}()
	next := func(what string) string {
		t.Helper()
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("%s: the server closed the pipe", what)
			}
			return line
		case <-time.After(5 * time.Second):
			t.Fatalf("no frame for %s", what)
			return ""
		}
	}

	send("1", "initialize")
	if line := next("initialize"); !strings.Contains(line, `"protocolVersion"`) {
		t.Fatalf("first frame %s", line)
	}

	h.srv.tools.Add(lateTool{name: "late"})
	found := false
	for i := 0; i < 8 && !found; i++ {
		line := next("list_changed")
		if !strings.Contains(line, "notifications/tools/list_changed") {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		// A frame with an id is a request, and a server that sends one expects an
		// answer it will never get: the client is waiting for the tool list.
		if _, hasID := frame["id"]; hasID {
			t.Fatalf("the push carried an id: %s", line)
		}
		found = true
	}
	if !found {
		t.Fatal("a tool that appeared was never announced on stdio")
	}

	// The client may now ask, and the answer has to include what it was told about.
	send("3", "tools/list")
	for i := 0; i < 8; i++ {
		line := next("tools/list")
		if !strings.Contains(line, `"id":3`) {
			continue
		}
		if !strings.Contains(line, `"late"`) {
			t.Fatalf("the announced tool is missing from tools/list: %s", line)
		}
		break
	}

	reqWrite.Close()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned %v on EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve outlived the client")
	}
	respWrite.Close()
	// The writer goroutine has to be gone with the transport, or a second Serve on
	// the same server would find a sink nobody reads.
	if h.srv.pushSinkOpen() {
		t.Fatal("the notification sink outlived the stdio session")
	}
}

func TestHTTPTransportAndListChangedPush(t *testing.T) {
	h := newHarness(t, nil, "")
	ts := httptest.NewServer(h.srv.HTTPHandler())
	defer ts.Close()

	resp, err := post(ts.Client(), ts.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, "")
	if err != nil {
		t.Fatal(err)
	}
	sid := resp.Header.Get("Mcp-Session-Id")
	hello := decodeReply(t, resp)
	resp.Body.Close()
	if sid == "" {
		t.Fatal("initialize did not hand out a session id")
	}
	if !bytes.Contains(hello, []byte("\"serverInfo\"")) {
		t.Fatalf("initialize result: %s", hello)
	}

	// A request without the id is a new handshake; with a wrong id it is refused.
	r2, err := post(ts.Client(), ts.URL, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`, "not-a-session")
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 404 {
		t.Fatalf("unknown session answered %d", r2.StatusCode)
	}

	r3, err := post(ts.Client(), ts.URL, `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`, sid)
	if err != nil {
		t.Fatal(err)
	}
	payload := decodeReply(t, r3)
	r3.Body.Close()
	if !bytes.Contains(payload, []byte("\"tools\"")) {
		t.Fatalf("tools/list over http: %s", payload)
	}

	// A tool appearing in the registry has to be pushed to the open stream.
	streamDone := make(chan []byte, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", sid)
		res, err := ts.Client().Do(req)
		if err != nil {
			streamDone <- nil
			return
		}
		defer res.Body.Close()
		buf := make([]byte, 512)
		n, _ := res.Body.Read(buf)
		streamDone <- append([]byte(nil), buf[:n]...)
	}()
	time.Sleep(200 * time.Millisecond)
	h.srv.Announce("notifications/tools/list_changed", nil)
	select {
	case got := <-streamDone:
		if got == nil {
			t.Fatal("the stream could not be opened")
		}
		if !bytes.Contains(got, []byte("list_changed")) {
			t.Fatalf("stream frames: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the push never arrived")
	}
}

func TestFormToolsRefuseInsteadOfTimingOut(t *testing.T) {
	h := newHarness(t, []string{"question"}, "")
	res, rerr := h.srv.Handle(context.Background(), "tools/call", mustJSON(map[string]any{
		"name":      "question",
		"arguments": map[string]any{"questions": []any{map[string]any{"question": "要哪个？"}}},
	}))
	out := ""
	if rerr != nil {
		out = rerr.Message
	} else {
		data, _ := json.Marshal(res)
		out = string(data)
	}
	if !strings.Contains(out, "cannot answer a question") && !strings.Contains(out, "isError") {
		t.Fatalf("want an immediate refusal, got %q", out)
	}
}

// ------------------------------------------------------------ helpers

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// post sends one JSON-RPC frame the way a Streamable HTTP client would.
func post(client *http.Client, url, payload, session string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	return client.Do(req)
}

// decodeReply returns the frame body, whether the server answered with JSON or
// with a one-event SSE stream: both are legal answers to a POST.
func decodeReply(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "data:") {
				return []byte(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
	}
	return data
}
