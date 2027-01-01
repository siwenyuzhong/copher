package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
)

// The transcript is full of paths the project does not contain: another repository the
// agent read, a dotfile, something under /tmp. A viewer that answers every one of them
// with "path escapes the project root" breaks the link rather than drawing a boundary, so
// the file routes ask the conversation instead — a path this session's own record names is
// a path it handled, and one nowhere in it stays outside.
func TestFSFileServesWhatTheSessionNames(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	outside := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(target, []byte("# outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	nameSession(t, a, "ses_named", "read "+target)

	// The absolute form, named by the record.
	var got struct {
		Content string `json:"content"`
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q(target)+"&sid=ses_named", a.owner, nil, &got)
	if !strings.Contains(got.Content, "outside") {
		t.Fatalf("a path the session named should be readable, got %+v", got)
	}

	// The `~` form a model types, which is neither a URL path nor a joinable relative
	// one: it reaches the same file by expanding before the roots are tried.
	var tilde struct {
		Content string `json:"content"`
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q("~/elsewhere/notes.md")+"&sid=ses_named", a.owner, nil, &tilde)
	if !strings.Contains(tilde.Content, "outside") {
		t.Fatalf("`~` should expand to the same file: %+v", tilde)
	}

	// Nothing names it: the boundary holds, and it names the root it belongs to, because
	// "escapes the project root" without the root is a sentence about a directory nobody
	// can see from the message.
	code, body := a.call(http.MethodGet, "/api/fs/file?path="+q(target), a.owner, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("an unnamed path outside every root should be refused, got %d: %s", code, body)
	}
	if !strings.Contains(string(body), a.app.Cfg.Root) {
		t.Errorf("the refusal should name the root it escaped: %s", body)
	}

	// A file that is simply not there is a different answer, and it repeats the resolved
	// path: a home directory that is not where they expected it is the whole message.
	code, body = a.call(http.MethodGet, "/api/fs/file?path="+q("~/nope.md")+"&sid=ses_named", a.owner, nil)
	if code != http.StatusNotFound {
		t.Fatalf("a missing file should be 404, got %d: %s", code, body)
	}
	if !strings.Contains(string(body), filepath.Join(home, "nope.md")) {
		t.Errorf("404 should name the resolved path: %s", body)
	}
	if strings.Contains(string(body), "escapes") {
		t.Errorf("a file that does not exist should not be reported as off-limits: %s", body)
	}
}

// A conversation works in a directory, and that directory is not always the one this
// server calls its project: two projects open in one app, and the file part clicked in the
// transcript belongs to the one being looked at. The session's own location is a root.
func TestFSFileServesTheSessionsOwnLocation(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	elsewhere := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(elsewhere, "code.txt")
	if err := os.WriteFile(target, []byte("elsewhere body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.app.Store.SaveSession(ctx, core.Session{
		ID: "ses_loc", ProjectID: a.app.Cfg.Project, Location: elsewhere,
		Status: "idle", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	// No message names the file: the location alone is what makes it readable.
	var got struct {
		Content string `json:"content"`
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q(target)+"&sid=ses_loc", a.owner, nil, &got)
	if got.Content != "elsewhere body\n" {
		t.Fatalf("the session's location should be a root: %+v", got)
	}
	// A sibling of that directory still is not.
	other := filepath.Join(home, "elsewhere2")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(other, "private.txt")
	if err := os.WriteFile(hidden, []byte("no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := a.call(http.MethodGet, "/api/fs/file?path="+q(hidden)+"&sid=ses_loc", a.owner, nil); code != http.StatusBadRequest {
		t.Fatalf("a sibling directory should still be refused, got %d: %s", code, body)
	}
}

// A workspace picked in the sidebar is a draft: it has no session until the first message
// is sent, so the server has no record naming that directory and every listing under it
// used to answer "path escapes the project root". The browser names the directory it is
// browsing instead, and the server holds it to the same check as any other root.
func TestFSListServesTheDraftWorkspace(t *testing.T) {
	a := newOutsideAPI(t)
	elsewhere := filepath.Join(os.Getenv("HOME"), "draftws")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "note.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Path    string `json:"path"`
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	a.must(http.MethodGet, "/api/fs?path="+q(elsewhere)+"&root="+q(elsewhere), a.owner, nil, &got)
	if len(got.Entries) != 1 || got.Entries[0].Name != "note.txt" {
		t.Fatalf("the draft workspace should list its entries, got %+v", got)
	}
	// Without the named root — the same request a session-less client sends today — it is
	// still outside every root, so the parameter is what opens the directory and nothing else.
	if code, body := a.call(http.MethodGet, "/api/fs?path="+q(elsewhere), a.owner, nil); code != http.StatusBadRequest {
		t.Fatalf("an unrooted listing outside the project should be refused, got %d: %s", code, body)
	}
	// And the named root is a boundary, not a key: a sibling directory stays refused.
	sibling := filepath.Join(os.Getenv("HOME"), "draftws2")
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, body := a.call(http.MethodGet, "/api/fs?path="+q(sibling)+"&root="+q(elsewhere), a.owner, nil); code != http.StatusBadRequest {
		t.Fatalf("a sibling of the named root should be refused, got %d: %s", code, body)
	}
}

// A relative path in a transcript — `.copher/uploads/test.py` — belongs to the conversation
// that wrote it, not to the directory this server was started in. A task created under
// another category carries that path, and joining it to the serving project first names a
// file in a workspace the conversation never touched (and one that usually is not there).
func TestFSRelativePathResolvesInTheSessionsOwnLocation(t *testing.T) {
	a := newOutsideAPI(t)
	// The serving project has an upload of the same name; the transcript from the other
	// workspace must not open it by accident.
	projectCopy := filepath.Join(a.app.Cfg.Root, ".copher", "uploads", "test.py")
	if err := os.MkdirAll(filepath.Dir(projectCopy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectCopy, []byte("project copy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := t.TempDir()
	sessCopy := filepath.Join(sess, ".copher", "uploads", "test.py")
	if err := os.MkdirAll(filepath.Dir(sessCopy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessCopy, []byte("session copy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.app.Store.SaveSession(context.Background(), core.Session{
		ID: "ses_rel", ProjectID: a.app.Cfg.Project, Location: sess,
		Status: "idle", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	var got struct {
		Content string `json:"content"`
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q(".copher/uploads/test.py")+"&sid=ses_rel", a.owner, nil, &got)
	if got.Content != "session copy\n" {
		t.Fatalf("a relative path should resolve in the session's directory, got %q", got.Content)
	}

	// A file only that conversation has still opens: the serving project having no
	// such file must not end the search at "no such file".
	only := filepath.Join(sess, ".copher", "uploads", "only.py")
	if err := os.WriteFile(only, []byte("only here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q(".copher/uploads/only.py")+"&sid=ses_rel", a.owner, nil, &got)
	if got.Content != "only here\n" {
		t.Fatalf("a file only the session has should open, got %q", got.Content)
	}
}

// A listing outside every root names its entries by absolute path, because a path relative
// to a project the directory does not belong to would not find its way back when the
// browser feeds it to the next request.
func TestFSListOutsideRootNamesAbsoluteEntries(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	outside := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nameSession(t, a, "ses_dir", "listed "+outside)

	var got struct {
		Path    string `json:"path"`
		Entries []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"entries"`
	}
	a.must(http.MethodGet, "/api/fs?path="+q(outside)+"&sid=ses_dir", a.owner, nil, &got)
	if len(got.Entries) != 1 || got.Entries[0].Name != "a.txt" {
		t.Fatalf("entries = %+v", got.Entries)
	}
	if got.Entries[0].Path != filepath.ToSlash(outside)+"/a.txt" {
		t.Errorf("an outside listing should name absolute entries, got %q", got.Entries[0].Path)
	}
	if got.Path != filepath.ToSlash(outside) {
		t.Errorf("the listing should report where it is, got %q", got.Path)
	}
	// The in-root case is unchanged: relative to the project, which is how the panel
	// navigates and what it feeds back to the next request.
	var inRoot struct {
		Entries []struct {
			Path string `json:"path"`
		} `json:"entries"`
	}
	a.must(http.MethodGet, "/api/fs?path=", a.owner, nil, &inRoot)
	for _, e := range inRoot.Entries {
		if strings.HasPrefix(e.Path, "/") {
			t.Errorf("a project listing should stay relative: %q", e.Path)
		}
	}
}

// A relative path that climbs out of the project is refused where it stands. The
// conversation's record is a whitelist of places this person and this agent named, and a
// traversal is not a place — it is a route. So the traversal is refused even when the file
// it lands on exists, and even when the record happens to name that very file.
func TestFSRefusesTraversalEvenWhenTheRecordNamesTheTarget(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	outside := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("not yours\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nameSession(t, a, "ses_trav", "read "+target)

	for _, path := range []string{"../elsewhere/secret.txt", "../elsewhere", "./elsewhere/../../elsewhere/secret.txt"} {
		code, body := a.call(http.MethodGet, "/api/fs/file?path="+q(path)+"&sid=ses_trav", a.owner, nil)
		if code == http.StatusOK {
			t.Fatalf("%q was served", path)
		}
		if strings.Contains(string(body), "no such file") {
			t.Errorf("%q should be refused as outside the root, not reported missing: %s", path, body)
		}
	}
	// The same file, named as the absolute place the transcript holds, is readable — which
	// is the difference this test is about rather than an accident of the check order.
	var got struct {
		Content string `json:"content"`
	}
	a.must(http.MethodGet, "/api/fs/file?path="+q(target)+"&sid=ses_trav", a.owner, nil, &got)
	if got.Content != "not yours\n" {
		t.Fatalf("a path the record names should be readable: %+v", got)
	}
}

// Reveal hands the path straight to the OS file manager, so the boundary has to hold
// before anything is spawned: traversals and unnamed outside places are refused, and a
// named-but-missing file is a 404 rather than a launch. Only refusal paths are exercised
// here — a successful reveal would pop a real Finder window on the test machine.
func TestFSRevealHoldsTheSameBoundary(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	outside := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("not yours\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nameSession(t, a, "ses_rev", "read "+target)

	for _, path := range []string{"../elsewhere/secret.txt", "../elsewhere", "./elsewhere/../../elsewhere/secret.txt"} {
		code, body := a.call(http.MethodPost, "/api/fs/reveal?path="+q(path)+"&sid=ses_rev", a.owner, nil)
		if code == http.StatusOK {
			t.Fatalf("%q was revealed", path)
		}
		if strings.Contains(string(body), "no such file") {
			t.Errorf("%q should be refused as outside the root, not reported missing: %s", path, body)
		}
	}
	code, body := a.call(http.MethodPost, "/api/fs/reveal?path="+q(target), a.owner, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("an unnamed path outside every root should be refused, got %d: %s", code, body)
	}
	code, body = a.call(http.MethodPost, "/api/fs/reveal?path="+q("~/nope.md")+"&sid=ses_rev", a.owner, nil)
	if code != http.StatusNotFound {
		t.Fatalf("a missing file should be 404, got %d: %s", code, body)
	}
}

// 分类头右击定位目录：分类常落在 serve 的项目根之外的另一个仓库，所以 reveal 对
// 「显式绝对路径 + dir=1」不查项目根白名单。这里只覆盖它不该放行的部分——相对路径、
// 不存在的目录、给了文件——否则测试会真的弹出一个 Finder 窗口。
func TestFSRevealDirAllowsOutsideWorkspace(t *testing.T) {
	a := newOutsideAPI(t)
	home := os.Getenv("HOME")
	outside := filepath.Join(home, "other-workspace")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(outside, "note.md")
	if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 相对路径即使带 dir=1 也走原边界：不能被这个口子变成越界访问。
	// `../other-workspace` 直接越界（400）；`./other-workspace` 只是项目根下不存在的名字（404，
	// 与不带 dir=1 时同一行为）——两者都不是 200，也不会被当成外部目录放行。
	for _, path := range []string{"../other-workspace", "./other-workspace"} {
		code, _ := a.call(http.MethodPost, "/api/fs/reveal?path="+q(path)+"&dir=1", a.owner, nil)
		if code == http.StatusOK {
			t.Fatalf("%q was revealed with dir=1", path)
		}
	}
	// 不存在的绝对目录：404，且不落任何东西。
	code, body := a.call(http.MethodPost, "/api/fs/reveal?path="+q(filepath.Join(outside, "nope"))+"&dir=1", a.owner, nil)
	if code != http.StatusNotFound {
		t.Fatalf("a missing directory should be 404, got %d: %s", code, body)
	}
	// dir=1 只给目录：给了文件是 400。
	code, body = a.call(http.MethodPost, "/api/fs/reveal?path="+q(file)+"&dir=1", a.owner, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("a file with dir=1 should be 400, got %d: %s", code, body)
	}
}

// newOutsideAPI is the fixture with room on both sides of the boundary: HOME is the temp
// directory the fixture sets, and the project root is a directory nested inside it, so a
// sibling of the project is reachable by `~` and refused by the roots.
func newOutsideAPI(t *testing.T) *jobAPI {
	t.Helper()
	return newJobAPI(t, func(cfg *config.Config) {
		nested := filepath.Join(cfg.Workdir, "work")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg.Workdir = nested
		cfg.Root = nested
	})
}

// nameSession writes one session whose record holds the given text, which is exactly the
// evidence the file routes check. The rows go through the store's own projection, so the
// JSON the search runs over is the JSON a real turn leaves behind.
func nameSession(t *testing.T, a *jobAPI, id, text string) {
	t.Helper()
	ctx := context.Background()
	if err := a.app.Store.SaveSession(ctx, core.Session{
		ID: id, ProjectID: a.app.Cfg.Project, Location: a.app.Cfg.Root,
		Status: "idle", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	err := a.app.Store.AppendEvent(ctx, id, core.Event{
		Seq: 1, Type: core.EvMessageUpdated, Time: time.Now(),
		Data: core.Message{
			ID: "msg_" + id, SessionID: id, Role: "assistant", CreatedAt: time.Now(),
			Parts: []*core.Part{{ID: "part_1", Type: "text", Text: text}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func q(p string) string { return url.QueryEscape(p) }
