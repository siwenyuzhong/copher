package agent

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/blob"
	"copher/internal/config"
	"copher/internal/tool"
)

func clampCfg(max int) *config.Config {
	cfg := &config.Config{}
	cfg.Limits.ToolOutputBytes = max
	return cfg
}

func newClampEngine(max int, dir string) *Engine {
	e := New(clampCfg(max), nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if dir != "" {
		e.SetBlob(blob.New(filepath.Join(dir, "blobs")))
	}
	return e
}

func TestClampOutputSpillsTheFullText(t *testing.T) {
	const max = 8 << 10
	e := newClampEngine(max, t.TempDir())
	long := strings.Repeat("line of noise\n", 800)

	out := e.clampOutput(long)
	// The clamped result stays inside its own budget, so the engine's second pass
	// over a tool's already-clamped output is a no-op.
	if len(out) != max {
		t.Fatalf("clamped length = %d, want %d", len(out), max)
	}
	i := strings.Index(out, "full output: ")
	if i < 0 {
		t.Fatalf("the truncated result must name the saved file: %q", out)
	}
	path := strings.TrimSpace(strings.SplitN(out[i+len("full output: "):], " ...", 2)[0])
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %q: %v", path, err)
	}
	if string(got) != long {
		t.Fatalf("spilled %d bytes, wanted %d", len(got), len(long))
	}
	// The head and the tail are both kept, so the model still sees the beginning
	// and the summary line at the end.
	if !strings.HasPrefix(out, "line of noise") || !strings.HasSuffix(out, "line of noise\n") {
		t.Fatal("clamping lost the head or the tail")
	}
}

func TestClampOutputAcceptsAPreviewOfALongerText(t *testing.T) {
	const max = 8 << 10
	e := newClampEngine(max, t.TempDir())
	long := strings.Repeat("line of noise\n", 1200)
	// What a tool hands back when its own budget is smaller than the engine's:
	// a preview that already names the file holding everything.
	preview := tool.Truncate(long, max/2, e.spill)

	if len(preview) > max {
		t.Fatalf("preview of %d bytes crosses the engine budget", len(preview))
	}
	out := e.clampOutput(preview)
	if out != preview {
		t.Fatalf("the engine re-cut a preview:\n got %q\nwant %q", out, preview)
	}
	// The path in the notice must still be readable after the second pass.
	i := strings.Index(out, "full output: ")
	path := strings.TrimSpace(strings.SplitN(out[i+len("full output: "):], " ...", 2)[0])
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %q: %v", path, err)
	}
	if string(got) != long {
		t.Fatalf("the file behind the notice holds %d of %d bytes", len(got), len(long))
	}
}

func TestClampOutputWithoutABlobStore(t *testing.T) {
	e := newClampEngine(100, "")
	out := e.clampOutput(strings.Repeat("y", 1000))
	if !strings.Contains(out, "bytes truncated") {
		t.Fatalf("out = %q", out)
	}
	if len(out) != 100 {
		t.Fatalf("out length = %d", len(out))
	}
	if strings.Contains(out, "full output") {
		t.Fatal("no store means no path to promise")
	}
}

func TestClampOutputLeavesShortTextAlone(t *testing.T) {
	e := newClampEngine(1<<20, t.TempDir())
	if got := e.clampOutput("hello"); got != "hello" {
		t.Fatalf("got = %q", got)
	}
}

func TestSpillFileReturnsTheBlobPath(t *testing.T) {
	e := newClampEngine(100, t.TempDir())
	src := filepath.Join(t.TempDir(), "command-output")
	if err := os.WriteFile(src, []byte("command noise"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := e.spillFile(src)
	if dest == "" {
		t.Fatal("a store must give the spilled file a path")
	}
	if got, _ := os.ReadFile(dest); string(got) != "command noise" {
		t.Fatalf("the blob holds %q", got)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("the caller keeps its own file: %v", err)
	}
	if got := newClampEngine(100, "").spillFile(src); got != "" {
		t.Fatalf("a nil store spilled to %q", got)
	}
}

func TestSpillIsContentAddressed(t *testing.T) {
	e := newClampEngine(100, t.TempDir())
	first := e.spill("same bytes")
	second := e.spill("same bytes")
	if first == "" || first != second {
		t.Fatalf("spill is not stable: %q vs %q", first, second)
	}
	// The engine without a store says so instead of inventing a path.
	if got := newClampEngine(100, "").spill("x"); got != "" {
		t.Fatalf("nil store spilled to %q", got)
	}
}
