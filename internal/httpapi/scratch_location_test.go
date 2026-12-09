package httpapi_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"copher/internal/core"
)

// 没选工作区的新任务落在系统临时目录：输入框在发第一条消息之前就要把这个目录报出来，
// 所以 /api/config 得带着它，而且得是后端真会用的那一个 —— os.TempDir 在 Unix 是
// /tmp，在 Windows 是 %TEMP%，前端不该自己按平台猜。
func TestConfigReportsTheScratchWorkspaceANewTaskLandsIn(t *testing.T) {
	a := newJobAPI(t, nil)

	var cfg struct {
		Workdir          string `json:"workdir"`
		ScratchWorkspace string `json:"scratchWorkspace"`
	}
	a.must(http.MethodGet, "/api/config", a.owner, nil, &cfg)
	want := filepath.Join(os.TempDir(), "copher-sessions")
	if cfg.ScratchWorkspace != want {
		t.Fatalf("scratchWorkspace = %q, want %q", cfg.ScratchWorkspace, want)
	}

	// 不带 location 建的会话确实落在这个目录里：报的和用的是同一处。
	var meta core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"title": "scratch"}, &meta)
	if meta.Location != want {
		t.Fatalf("location = %q, want %q", meta.Location, want)
	}
}
