package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The walk has to stop at the budget, not just the filter after it. A model
// that aims `**/something` at a home directory otherwise pins the call for
// minutes — long enough to look like a hung turn — because doublestar used to
// traverse the whole tree before the first deadline check.
func TestGlobGivesUpOnATreeTooBigToSearch(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 200; i++ {
		sub := filepath.Join(dir, "d"+strconv.Itoa(i))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "f.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{Workdir: dir}

	got, err := Glob{}.Execute(context.Background(), env, json.RawMessage(`{"pattern":"**/f.txt"}`))
	if err != nil || !strings.Contains(got.Output, "f.txt") {
		t.Fatalf("a normal glob broke: %v / %q", err, got.Output)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Glob{}.Execute(ctx, env, json.RawMessage(`{"pattern":"**/nope"}`))
	if err == nil {
		t.Fatal("a glob whose budget was already spent still walked the whole tree")
	}
	if !strings.Contains(err.Error(), "scan budget") {
		t.Fatalf("the refusal must say what to narrow, got: %v", err)
	}
}
