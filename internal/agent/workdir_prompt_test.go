package agent

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/tool"
)

// The incident: a session opened in ai_ideas/test was told both its working
// directory and the daemon's project root (NextCMDB), so the model wandered into
// a project the person never selected. The prompt must not advertise a root the
// session does not belong to.
func TestSystemPromptKeepsSessionWorkdirAsTheOnlyRoot(t *testing.T) {
	daemonRoot := t.TempDir()
	sessionDir := t.TempDir()
	cfg := &config.Config{Workdir: daemonRoot, Root: daemonRoot}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	h := &fakeHost{id: "s1", workdir: sessionDir}
	got := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")

	if strings.Contains(got, daemonRoot) {
		t.Fatalf("prompt still advertises the daemon root %q for a session in %q:\n%s", daemonRoot, sessionDir, got)
	}
	if !strings.Contains(got, "working directory: "+sessionDir) {
		t.Fatalf("prompt is missing the selected working directory:\n%s", got)
	}
	if !strings.Contains(got, "不要去其它项目目录") {
		t.Fatalf("prompt must state the workdir boundary explicitly:\n%s", got)
	}
}

func TestSystemPromptKeepsProjectRootForSessionsInsideIt(t *testing.T) {
	daemonRoot := t.TempDir()
	sessionDir := filepath.Join(daemonRoot, "subdir")
	cfg := &config.Config{Workdir: daemonRoot, Root: daemonRoot}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	got := e.systemPrompt(&fakeHost{id: "s1", workdir: sessionDir}, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")

	if !strings.Contains(got, "project root: "+daemonRoot) {
		t.Fatalf("a session inside the project root should still see it:\n%s", got)
	}
	if strings.Contains(got, "不要去其它项目目录") {
		t.Fatalf("a session inside the project root should not get the outside-workdir warning:\n%s", got)
	}
}

// The tool environment is the other half: shell sandbox and container mount use
// Env.Root, so it must follow the session's directory too, or the prompt says one
// thing while the tools still treat the daemon tree as writable workspace.
func TestEnvForUsesSessionWorkdirAsRootOutsideProject(t *testing.T) {
	daemonRoot := t.TempDir()
	sessionDir := t.TempDir()
	cfg := &config.Config{Workdir: daemonRoot, Root: daemonRoot}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	env := e.EnvFor(&fakeHost{id: "s1", workdir: sessionDir})
	if env.Root != sessionDir {
		t.Errorf("tool root = %q, want session workdir %q", env.Root, sessionDir)
	}

	inside := e.EnvFor(&fakeHost{id: "s2", workdir: filepath.Join(daemonRoot, "sub")})
	if inside.Root != daemonRoot {
		t.Errorf("tool root for session inside project = %q, want %q", inside.Root, daemonRoot)
	}
}
