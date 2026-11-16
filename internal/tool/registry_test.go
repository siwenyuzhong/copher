package tool

import (
	"context"
	"encoding/json"
	"testing"
)

type fakeTool struct {
	name    string
	changed int
}

func (f *fakeTool) Name() string            { return f.name }
func (f *fakeTool) Mutating() bool          { return false }
func (f *fakeTool) Description() string     { return "fake" }
func (f *fakeTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (f *fakeTool) Authorize(json.RawMessage) (string, []string, error) {
	return "", nil, nil
}
func (f *fakeTool) Execute(context.Context, *Env, json.RawMessage) (Result, error) {
	return Result{}, nil
}

func names(r *Registry) []string { return r.Names() }

func TestReplacePrefixSwapsAndDrops(t *testing.T) {
	r := NewRegistry()
	r.Add(&fakeTool{name: "read"})
	r.Add(&fakeTool{name: "fs_a"})
	r.Add(&fakeTool{name: "fs_b"})

	// fs_b disappears, fs_c is new, and the local tools must survive untouched.
	r.ReplacePrefix("fs_", []Tool{&fakeTool{name: "fs_a"}, &fakeTool{name: "fs_c"}})

	want := []string{"read", "fs_a", "fs_c"}
	got := names(r)
	if len(got) != len(want) {
		t.Fatalf("names: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order changed: %v", got)
		}
	}
	if _, ok := r.Get("fs_b"); ok {
		t.Fatal("a dropped tool is still registered")
	}
	if _, ok := r.Get("fs_c"); !ok {
		t.Fatal("the new tool is missing")
	}
	// Replacing again with an unchanged set must keep it, since only names outside
	// the new set are removed.
	r.ReplacePrefix("fs_", []Tool{&fakeTool{name: "fs_a"}, &fakeTool{name: "fs_c"}})
	if len(names(r)) != 3 {
		t.Fatalf("idempotence broken: %v", names(r))
	}
	// An updated description must reach the registry.
	updated := &fakeTool{name: "fs_a"}
	r.ReplacePrefix("fs_", []Tool{updated})
	if got, ok := r.Get("fs_a"); !ok || got != Tool(updated) {
		t.Fatalf("update not stored: %v %v", got, updated)
	}
	if len(names(r)) != 2 {
		t.Fatalf("fs_c should be gone: %v", names(r))
	}
}

func TestReplacePrefixEmptyClears(t *testing.T) {
	r := NewRegistry()
	r.Add(&fakeTool{name: "read"})
	r.Add(&fakeTool{name: "fs_a"})
	r.ReplacePrefix("fs_", nil)
	if got := names(r); len(got) != 1 || got[0] != "read" {
		t.Fatalf("server with no tools left: %v", got)
	}
}
