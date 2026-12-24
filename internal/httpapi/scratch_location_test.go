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

// 「新对话」把 /api/config 报出的临时目录直接写进草稿的 location，于是第一条消息
// 带的不是空 location，而是这个路径。它可能还没被创建过（全新安装、临时目录被清掉），
// 创建会话时不能要求用户先手动建目录：这个目录本来就是后端自己的，应该由后端补建。
func TestNewTaskPinnedToTheScratchWorkspaceCreatesIt(t *testing.T) {
	fakeTmp := t.TempDir()
	t.Setenv("TMPDIR", fakeTmp)
	a := newJobAPI(t, nil)

	var cfg struct {
		ScratchWorkspace string `json:"scratchWorkspace"`
	}
	a.must(http.MethodGet, "/api/config", a.owner, nil, &cfg)
	if err := os.RemoveAll(cfg.ScratchWorkspace); err != nil {
		t.Fatal(err)
	}

	var meta core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{
		"title":    "new task",
		"location": cfg.ScratchWorkspace,
	}, &meta)
	if meta.Location != cfg.ScratchWorkspace {
		t.Fatalf("location = %q, want %q", meta.Location, cfg.ScratchWorkspace)
	}
	if st, err := os.Stat(cfg.ScratchWorkspace); err != nil || !st.IsDir() {
		t.Fatalf("scratch workspace was not created: %v", err)
	}
}
