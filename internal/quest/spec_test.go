package quest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A spec is the only thing a quest is working toward, so the two properties worth
// pinning are: it refuses to be meaningless (no goal, no commands), and it cannot
// reach outside the project it describes.

func TestParseRequiresAGoalAndSomethingThatCanFail(t *testing.T) {
	if _, err := Parse([]byte(`{"acceptance":{"commands":["go build ./..."]}}`)); err == nil {
		t.Fatal("a spec with no goal was accepted")
	}
	if _, err := Parse([]byte(`{"goal":"ship it","acceptance":{"commands":[]}}`)); err == nil {
		t.Fatal("a spec with no acceptance commands was accepted: the judge would grade nothing")
	}
	// Comments and a trailing comma are the point of a .jsonc file.
	if _, err := Parse([]byte("// the gate\n{\"goal\":\"ship it\",\"acceptance\":{\"commands\":[\"go test ./...\",],},}\n")); err != nil {
		t.Fatalf("a commented spec was refused: %v", err)
	}
}

func TestParseDefaultsAndChecksDurations(t *testing.T) {
	s, err := Parse([]byte(`{"goal":"g","acceptance":{"commands":["make test"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Acceptance.Timeout != 10*time.Minute {
		t.Fatalf("acceptance timeout default = %s, want 10m", s.Acceptance.Timeout)
	}
	if _, err := Parse([]byte(`{"goal":"g","acceptance":{"commands":["x"],"timeout":"soon"}}`)); err == nil {
		t.Fatal("an unparseable timeout passed")
	}
	if _, err := Parse([]byte(`{"goal":"g","acceptance":{"commands":["x"]},"limits":{"wallClock":"3"}`)); err == nil {
		t.Fatal("an unparseable wallClock passed")
	}
	if _, err := Parse([]byte(`{"goal":"g","acceptance":{"commands":["x"]},"tasks":[{"description":"no subject"}]}`)); err == nil {
		t.Fatal("a task with no subject passed")
	}
}

func TestParseDropsBlankCommands(t *testing.T) {
	s, err := Parse([]byte(`{"goal":"g","acceptance":{"commands":["go build ./...", "  ", "go test ./..."]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Acceptance.Commands) != 2 {
		t.Fatalf("commands = %q, want the two real ones", s.Acceptance.Commands)
	}
}

func TestDiscoverPrefersTheCommentedName(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".copher")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"goal":"g","acceptance":{"commands":["true"]}}`
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spec.jsonc"), []byte("// preferred\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "spec.jsonc" {
		t.Fatalf("discovered %s, want spec.jsonc", got)
	}

	// Nothing found has to say where it looked: a person who just wrote the file in the
	// wrong place learns the convention from the error.
	empty := t.TempDir()
	_, err = discover(empty)
	if err == nil || !strings.Contains(err.Error(), ".copher") || !strings.Contains(err.Error(), "spec.json") {
		t.Fatalf("a missing spec said: %v", err)
	}
}

func TestLoadPinsTheBytesItRead(t *testing.T) {
	root := t.TempDir()
	path := writeSpec(t, root, ".copher/spec.jsonc", `{"goal":"first","acceptance":{"commands":["true"]}}`)
	s, err := Load("", root)
	if err != nil {
		t.Fatal(err)
	}
	if s.Path != path {
		t.Fatalf("path = %q, want %q", s.Path, path)
	}
	if len(s.Hash) != 64 {
		t.Fatalf("hash = %q, want a sha256 hex digest", s.Hash)
	}
	again, err := Load("", root)
	if err != nil {
		t.Fatal(err)
	}
	if again.Hash != s.Hash {
		t.Fatal("the same bytes hashed differently")
	}
	writeSpec(t, root, ".copher/spec.jsonc", `{"goal":"second","acceptance":{"commands":["true"]}}`)
	changed, err := Load("", root)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Hash == s.Hash {
		t.Fatal("an edited spec kept the pinned hash: the judge would run new commands under an old approval")
	}
}

func TestBlockTellsTheModelWhatJudgesIt(t *testing.T) {
	root := t.TempDir()
	writeSpec(t, root, ".copher/spec.jsonc", `{"goal":"a jsonl reader","requirements":"streams, no full read",
		"acceptance":{"commands":["go build ./...","go test ./..."]},"files":["docs/prd.md","docs/missing.md"]}`)
	s, err := Load("", root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "prd.md"), []byte("the prd\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	block := s.Block(root, "")
	for _, want := range []string{"a jsonl reader", "streams, no full read", "go build ./...", "go test ./...", "the prd"} {
		if !strings.Contains(block, want) {
			t.Fatalf("block is missing %q:\n%s", want, block)
		}
	}
	// A file the spec names that is not there is reported inside the prompt. The model
	// has to be able to tell "not written yet" from "the reader found nothing".
	if !strings.Contains(block, "docs/missing.md") || !strings.Contains(block, "not readable") {
		t.Fatalf("a missing reference vanished silently:\n%s", block)
	}
	// The one sentence that keeps the loop honest: the model is not the judge.
	if !strings.Contains(block, "You do not decide when this is finished") {
		t.Fatalf("the block let the model believe it closes the loop:\n%s", block)
	}
}

func TestReferencedFilesCannotLeaveTheProject(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "secrets.env")
	if err := os.WriteFile(outside, []byte("TOKEN=leak\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Spec{Path: "spec.jsonc"}
	if got := readRef(s, root, outside); strings.Contains(got, "TOKEN") || !strings.Contains(got, "refused") {
		t.Fatalf("an absolute path outside the root was read:\n%s", got)
	}
	// The escape a reviewer always asks about: a relative name with enough parents.
	if got := readRef(s, root, "../"+filepath.Base(outside)); strings.Contains(got, "TOKEN") {
		t.Fatalf("a .. segment escaped the root:\n%s", got)
	}
}

func TestClipSaysHowMuchItDropped(t *testing.T) {
	long := strings.Repeat("x\n", 5000)
	body, note := clipNote(long, 100)
	if len(body) > 100 {
		t.Fatalf("body is %d bytes under a 100 ceiling", len(body))
	}
	if !strings.Contains(note, "droppedBytes=") {
		t.Fatalf("the reader was not told anything went missing: %q", note)
	}
	if _, note := clipNote("short", 100); note != "" {
		t.Fatalf("a document that fit got a truncation note: %q", note)
	}
}

// writeSpec puts a spec where discovery will find it and returns the absolute path.
func writeSpec(t *testing.T, root, rel, body string) string {
	t.Helper()
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return abs
}
