package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/update"
	"copher/internal/version"
)

// The /update flow is a background goroutine reporting through updateMsg; these
// tests drive the message handler directly, so no download ever runs.
func TestUpdateMsgReportsEachOutcome(t *testing.T) {
	m := appModel(t)
	m.updating = true

	// Progress: a notice, and the guard stays up.
	m.Update(updateMsg{text: "正在下载 9999.1.1 …", progress: update.Progress{Done: 1}})
	if !m.updating || !strings.Contains(m.status.text, "正在下载") {
		t.Fatalf("progress not shown: updating=%v status=%q", m.updating, m.status.text)
	}

	// Already current.
	m.Update(updateMsg{done: true, check: &update.Check{Current: version.Version, Latest: version.Version}})
	if m.updating || !strings.Contains(m.status.text, "已是最新版本") {
		t.Fatalf("current-version outcome wrong: updating=%v status=%q", m.updating, m.status.text)
	}

	// Newer: the check parks on the confirmation panel; the transcript names
	// the version, and no download has started.
	m.updating = true
	m.Update(updateMsg{done: true, check: &update.Check{Current: version.Version, Latest: "9999.1.1", Newer: true, Notes: "修了一些问题"}})
	tx := transcriptText(m)
	if m.pendingUpdate == nil || m.updating || !strings.Contains(tx, "发现新版本 9999.1.1") {
		t.Fatalf("confirm outcome wrong: pending=%v updating=%v transcript=%q", m.pendingUpdate != nil, m.updating, tx)
	}
	if !strings.Contains(ansi.Strip(m.View()), "下载并安装") {
		t.Fatal("update panel not drawn")
	}

	// Applied: the transcript says so and asks for a restart.
	m.updating = true
	m.Update(updateMsg{done: true, applied: true, check: &update.Check{Current: version.Version, Latest: "9999.1.1", Newer: true}})
	tx = transcriptText(m)
	if m.updating || !strings.Contains(tx, "已更新到 9999.1.1") || !strings.Contains(tx, "重新启动") {
		t.Fatalf("applied outcome wrong: updating=%v transcript=%q", m.updating, tx)
	}

	// Failure: the reason lands in the transcript and the guard comes down.
	m.updating = true
	m.Update(updateMsg{done: true, err: fmt.Errorf("sha256 不匹配")})
	if m.updating || !strings.Contains(transcriptText(m), "更新失败") {
		t.Fatalf("error outcome wrong: updating=%v transcript=%q", m.updating, transcriptText(m))
	}
}

// /update starts exactly one run; a second press while it is in flight is a
// notice, not a second download racing the first over one binary.
func TestUpdateCommandGuardsAgainstDoubleRun(t *testing.T) {
	// Point the check at a local manifest so the goroutine never leaves the
	// machine; with no program attached its messages go nowhere, which is fine —
	// the guard is what this test watches.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q}`, version.Version)
	}))
	defer srv.Close()
	t.Setenv("COPHER_UPDATE_URL", srv.URL+"/latest.json")

	m := appModel(t)
	m.runCommand("/update")
	if !m.updating {
		t.Fatal("/update did not start a run")
	}
	m.runCommand("/update")
	if !strings.Contains(m.status.text, "已在进行中") {
		t.Fatalf("second /update not refused: %q", m.status.text)
	}
}

// The confirmation panel is modal: y (or Enter on the highlighted yes) starts
// the download, n and Esc cancel it, and nothing else reaches the composer
// while it is up.
func TestUpdatePanelKeys(t *testing.T) {
	newer := func() *update.Check {
		return &update.Check{Current: version.Version, Latest: "9999.1.1", Newer: true}
	}

	// n cancels: the guard and the panel both come down, nothing downloads.
	m := appModel(t)
	m.pendingUpdate = newer()
	m.updateAccept = true
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if m.pendingUpdate != nil || m.updating || !strings.Contains(m.status.text, "已取消") {
		t.Fatalf("n did not cancel: pending=%v updating=%v status=%q", m.pendingUpdate != nil, m.updating, m.status.text)
	}

	// Esc cancels the same way.
	m = appModel(t)
	m.pendingUpdate = newer()
	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	if m.pendingUpdate != nil || m.updating {
		t.Fatal("Esc did not cancel")
	}

	// y accepts: the panel closes and the guard comes back up for the download.
	m = appModel(t)
	m.pendingUpdate = newer()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if m.pendingUpdate != nil || !m.updating {
		t.Fatalf("y did not start the download: pending=%v updating=%v", m.pendingUpdate != nil, m.updating)
	}

	// A stray keystroke stays out of the composer while the panel is up.
	m = appModel(t)
	m.pendingUpdate = newer()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.pendingUpdate == nil || m.textarea.Value() != "" {
		t.Fatalf("panel not modal: pending=%v composer=%q", m.pendingUpdate != nil, m.textarea.Value())
	}
}
