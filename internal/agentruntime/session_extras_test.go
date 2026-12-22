package agentruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/store"
	"copher/internal/undo"
)

func TestMCPServersRenderAsACPTakesThem(t *testing.T) {
	got := mcpList([]MCPServer{
		{
			Name: "local-ctx", Command: "/usr/bin/mcp", Args: []string{"--root", "."},
			Env:  map[string]string{"B": "2", "A": "1"},
			Type: "local",
		},
		{
			Name: "remote-ctx", URL: "https://mcp.example/mcp",
			Headers: map[string]string{"Authorization": "Bearer x"},
		},
	})
	if len(got) != 2 {
		t.Fatalf("servers = %d, want 2", len(got))
	}
	local := got[0]
	if local["command"] != "/usr/bin/mcp" || local["name"] != "local-ctx" {
		t.Fatalf("local server = %#v", local)
	}
	env, ok := local["env"].([]map[string]string)
	if !ok || len(env) != 2 || env[0]["name"] != "A" || env[1]["name"] != "B" {
		t.Fatalf("env must be sorted name/value pairs, got %#v", local["env"])
	}
	remote := got[1]
	if remote["type"] != "http" || remote["url"] != "https://mcp.example/mcp" {
		t.Fatalf("remote server = %#v", remote)
	}
	headers, ok := remote["headers"].([]map[string]string)
	if !ok || len(headers) != 1 || headers[0]["name"] != "Authorization" {
		t.Fatalf("headers must be name/value pairs, got %#v", remote["headers"])
	}
}

// An external agent writes the file itself, so the only copy of its old bytes
// this process can take is the one made when the permission is approved.
func TestUndoStateSnapshotsAnApprovedEdit(t *testing.T) {
	dir := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	j := undo.New(db, config.Default())

	path := filepath.Join(dir, "edited.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var u undoState
	batch := u.begin(j, "ses_ext", dir, "opencode")
	u.snapshot("ses_ext", []string{path})
	if err := os.WriteFile(path, []byte("after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u.end("ses_ext", context.Background(), batch)

	if _, err := j.Undo(context.Background(), "ses_ext", false); err != nil {
		t.Fatalf("undo: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "before\n" {
		t.Fatalf("undo restored %q, want the pre-edit bytes", raw)
	}
}

func TestEditPathsIgnoresReads(t *testing.T) {
	read := toolCallUpdate{Kind: "read", Locations: nil}
	if len(editPaths(read)) != 0 {
		t.Fatal("a read must not create undo entries")
	}
	read.Locations = append(read.Locations, struct {
		Path string `json:"path"`
	}{Path: "/tmp/x"})
	if len(editPaths(read)) != 0 {
		t.Fatal("a read with a location must still not create an undo entry")
	}
	edit := toolCallUpdate{Kind: "edit"}
	edit.Locations = append(edit.Locations, struct {
		Path string `json:"path"`
	}{Path: "/tmp/x"}, struct {
		Path string `json:"path"`
	}{Path: "/tmp/y"})
	if got := editPaths(edit); len(got) != 2 || got[0] != "/tmp/x" || got[1] != "/tmp/y" {
		t.Fatalf("edit paths = %v", got)
	}
}

func TestMCPConfigShapesPerRuntime(t *testing.T) {
	servers := []MCPServer{{
		Name: "local", Command: "/bin/mcp", Args: []string{"--x"},
		Env: map[string]string{"K": "V"}, Type: "local",
	}}
	q := qoderMCPConfig(servers)
	if !strings.Contains(q, `"mcpServers"`) || !strings.Contains(q, `"command":"/bin/mcp"`) {
		t.Fatalf("qoder config = %s", q)
	}
	c := codexMCPConfig(servers)
	entry, ok := c["local"].(map[string]any)
	if !ok || entry["command"] != "/bin/mcp" {
		t.Fatalf("codex config = %#v", c)
	}
	remote := codexMCPConfig([]MCPServer{{Name: "r", URL: "https://mcp.example", Headers: map[string]string{"A": "b"}}})
	re := remote["r"].(map[string]any)
	if re["url"] != "https://mcp.example" {
		t.Fatalf("codex remote = %#v", re)
	}
}

func TestQoderEditPathsOnlyForWriteTools(t *testing.T) {
	input := json.RawMessage(`{"file_path":"/tmp/a.txt"}`)
	if got := qoderEditPaths("Write", input); len(got) != 1 || got[0] != "/tmp/a.txt" {
		t.Fatalf("write paths = %v", got)
	}
	if got := qoderEditPaths("Read", input); len(got) != 0 {
		t.Fatalf("read must not create undo entries: %v", got)
	}
	if got := qoderEditPaths("Edit", json.RawMessage(`{"path":"/tmp/b"}`)); len(got) != 1 || got[0] != "/tmp/b" {
		t.Fatalf("edit path = %v", got)
	}
}
