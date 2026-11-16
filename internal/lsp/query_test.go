package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

// write places a file the server can be asked about, returning its path.
func write(t *testing.T, m *Manager, name, content string) string {
	t.Helper()
	path := filepath.Join(m.workdir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefinitionAndHoverAndReferences(t *testing.T) {
	m := testManager(t, ".fake")
	path := write(t, m, "a.fake", "name\nuse it\nbad\nuse again\n")

	locs, err := m.Definition(context.Background(), Query{Path: path, Line: 3, Col: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 1 {
		t.Fatalf("a location link should read back as one location, got %d: %+v", len(locs), locs)
	}
	if locs[0].Line != 2 || locs[0].Path != path {
		t.Fatalf("the location is %+v", locs[0])
	}
	if locs[0].Text != "use it" {
		t.Fatalf("a location should carry the text that is there, got %q", locs[0].Text)
	}

	// The protocol counts lines and characters from zero and the model from one:
	// asking for line 3 column 5 must arrive as line 2, and the fake server reads
	// its buffer before didChange lands, so the character is the one for line 2.
	hover, err := m.Hover(context.Background(), Query{Path: path, Line: 2, Col: 5})
	if err != nil {
		t.Fatal(err)
	}
	if hover != "line 1 char 4" {
		t.Fatalf("the position should reach the server zero-based, got %q", hover)
	}

	refs, err := m.References(context.Background(), Query{Path: path, Line: 1, Col: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("two lines mention it, got %+v", refs)
	}
	if refs[0].Text != "use it" || refs[0].Col != 1 {
		t.Fatalf("the first reference is %+v", refs[0])
	}
}

func TestDefinitionAnswersASingleLocation(t *testing.T) {
	m := testManager(t, ".fake")
	path := write(t, m, "single.fake", "one\n")
	locs, err := m.Definition(context.Background(), Query{Path: path, Line: 1, Col: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 1 || locs[0].Line != 5 || locs[0].Col != 3 {
		t.Fatalf("a bare location object is a valid answer, got %+v", locs)
	}
}

func TestDefinitionOfAnUnopenedFileFindsNothing(t *testing.T) {
	m := testManager(t, ".fake")
	// The fake server keys its answers on the text it was given, so an empty file
	// answers null rather than an error, and null must not become a location.
	path := write(t, m, "empty.fake", "")
	locs, err := m.Definition(context.Background(), Query{Path: path, Line: 1, Col: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 0 {
		t.Fatalf("null should read as nothing found, got %+v", locs)
	}
}

func TestSymbolsHierarchicalAndWorkspace(t *testing.T) {
	m := testManager(t, ".fake")
	path := write(t, m, "s.fake", "a\nb\nc\n")
	syms, err := m.Symbols(context.Background(), Query{Path: path, Line: 1, Col: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(syms) != 1 || syms[0].Name != "Top" || syms[0].Kind != "class" {
		t.Fatalf("the hierarchy did not come back: %+v", syms)
	}
	if len(syms[0].Children) != 1 || syms[0].Children[0].Name != "Inner" ||
		syms[0].Children[0].Kind != "method" || syms[0].Children[0].Line != 3 {
		t.Fatalf("nested symbols are missing: %+v", syms[0].Children)
	}

	// The same question with no position: a file-wide list has no line in it, and
	// an outline tool that had to invent one would be asking about the wrong thing.
	bare, err := m.Symbols(context.Background(), Query{Path: path})
	if err != nil {
		t.Fatalf("documentSymbol should not need a position: %v", err)
	}
	if len(bare) != 1 || bare[0].Name != "Top" || len(bare[0].Children) != 1 {
		t.Fatalf("position-free symbol list: %+v", bare)
	}

	// A workspace search names no document, so it needs a server picked some other
	// way, and the flat symbol-information shape is what comes back.
	got, err := m.Symbols(context.Background(), Query{Query: "Searchable"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "Searchable" || got[0].Line != 8 {
		t.Fatalf("workspace symbols: %+v", got)
	}
	if _, err := m.Symbols(context.Background(), Query{}); err == nil {
		t.Fatal("a search with neither a path nor a query should say so")
	}
}

func TestRenameRewritesEveryFileTheServerNames(t *testing.T) {
	m := testManager(t, ".fake")
	here := write(t, m, "here.fake", "abcd efgh\nsecond\n")
	there := write(t, m, "there.fake", "wxyz rest\n")

	edits, err := m.Rename(context.Background(), Query{Path: here, Line: 1, Col: 1, NewName: "NEW"})
	if err != nil {
		t.Fatal(err)
	}
	if len(edits) != 2 {
		t.Fatalf("both spellings of the edit set should land in one map, got %+v", edits)
	}
	done, err := m.Apply(edits)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 2 {
		t.Fatalf("both files should be rewritten, got %v", done)
	}
	if got, _ := os.ReadFile(here); string(got) != "NEW efgh\nsecond\n" {
		t.Fatalf("here is %q", got)
	}
	if got, _ := os.ReadFile(there); string(got) != "NEW rest\n" {
		t.Fatalf("there is %q", got)
	}
	// A name the server would refuse to answer for is caught before any request:
	// an empty rename is the model asking to delete every reference.
	if _, err := m.Rename(context.Background(), Query{Path: here, Line: 1, Col: 1}); err == nil {
		t.Fatal("a rename without a new name should fail")
	}
}

func TestApplyRefusesStaleRanges(t *testing.T) {
	m := testManager(t, ".fake")
	path := write(t, m, "stale.fake", "short\n")
	_, err := m.Apply(Edits{path: []TextEdit{{
		Range:   Range{Start: Position{Line: 9, Character: 0}, End: Position{Line: 9, Character: 4}},
		NewText: "no"}}})
	if err == nil {
		t.Fatal("an edit set whose line does not exist must not be written")
	}
	if !strings.Contains(err.Error(), "as it is now") {
		t.Fatalf("the refusal should say why: %q", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "short\n" {
		t.Fatalf("the file was touched anyway: %q", got)
	}
}

func TestNavigationWithoutAServerSaysWhatIsMissing(t *testing.T) {
	// The manager serves .fake; a file with an extension nobody claims has to be
	// told back as such rather than answered with an empty result.
	m := testManager(t, ".fake")
	path := write(t, m, "a.other", "x\n")
	if _, err := m.Definition(context.Background(), Query{Path: path, Line: 1, Col: 1}); err == nil ||
		!strings.Contains(err.Error(), "no language server is configured") {
		t.Fatalf("an extension nobody serves should be stated, got %v", err)
	}

	// A position past the end of the file is the model's mistake, and saying so is
	// the only way it gets a chance to correct it.
	m2 := testManager(t, ".fake")
	p2 := write(t, m2, "b.fake", "one\ntwo\n")
	if _, err := m2.Definition(context.Background(), Query{Path: p2, Line: 40, Col: 1}); err == nil ||
		!strings.Contains(err.Error(), "past its end") {
		t.Fatalf("a line past the end should be reported, got %v", err)
	}
}

func TestDisabledLSPRefuses(t *testing.T) {
	m := New(&config.Config{})
	if _, err := m.Definition(context.Background(), Query{Path: "x.fake", Line: 1, Col: 1}); err == nil ||
		!strings.Contains(err.Error(), "disabled") {
		t.Fatalf("a disabled manager should say so, got %v", err)
	}
}
