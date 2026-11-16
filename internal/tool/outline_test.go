package tool

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/lsp"
)

// outlineEnv builds a session with the language-server layer switched the way the
// test needs it. The scan tests disable it: a machine that happens to have gopls
// installed would answer the same file from its parser, and what those tests are
// about is what the scan finds.
func outlineEnv(t *testing.T, dir string, enabled bool) *Env {
	t.Helper()
	cfg := config.Default()
	cfg.Root = dir
	cfg.LSP.Enabled = enabled
	m := lsp.New(cfg)
	t.Cleanup(m.Close)
	return &Env{SessionID: "ses_1", Workdir: dir, Root: dir, Config: cfg, LSP: m}
}

// outlineFile writes the fixture and returns its name.
func outlineFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

func outlineText(t *testing.T, env *Env, path string) string {
	t.Helper()
	res, err := call(t, GetFileOutline{}, env, map[string]any{"path": path})
	if err != nil {
		t.Fatalf("outline %s: %v", path, err)
	}
	return res.Output
}

// outlineDepth reads the nesting back out of a rendered entry: the answer writes six
// columns for the line number, two spaces, then two more per level. Looking at the
// indentation is the only way to test that a method sits under its class without
// hard-coding the line the fixture happens to be on.
func outlineDepth(t *testing.T, out, name string) int {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		i := strings.Index(l, name)
		if i < 8 {
			continue
		}
		// An entry is six columns of line number, two of separator, then two more
		// per level. Anything else that mentions the name has prose in front of it.
		number := strings.ReplaceAll(l[:i], " ", "")
		if number == "" || strings.ContainsFunc(number, func(r rune) bool { return r < '0' || r > '9' }) {
			continue
		}
		if (i-8)%2 != 0 {
			t.Fatalf("entry %q starts at column %d, which is not a nesting level:\n%s", l, i, out)
		}
		return (i - 8) / 2
	}
	t.Fatalf("%q is not in the outline:\n%s", name, out)
	return 0
}

const goOutlineFixture = `package main

import "fmt"

const Version = "1"

var ErrEmpty = fmt.Errorf("empty")

type Reader interface {
	Read() error
}

type Config struct {
	Name string
}

func (c *Config) Label() string { return c.Name }

func helper(x int) int {
	if x > 0 {
		return x
	}
	return 0
}
`

const tsOutlineFixture = `export interface User {
  name: string;
}

export class Store {
  constructor(private readonly db: DB) {}

  get label(): string {
    return this.db.name;
  }

  async load(id: string): Promise<void> {
    await this.fetch(id);
  }
}

export const run = async (n: number) => {
  total += compute(n);
};

function boot(): void {
  console.log("boot");
}
`

const pyOutlineFixture = `MAX_DEPTH = 10
_count = 0

class Reader(Base):
    def read(self):
        for line in self.lines:
            if line:
                return line
        pass

    async def close(self) -> None:
        pass

def main():
    pass
`

const rsOutlineFixture = `mod inner {
    pub fn helper(x: i32) -> i32 {
        x
    }
}

pub struct Config {
    pub label: String,
}

impl Config {
    pub fn new() -> Self {
        Self { label: String::new() }
    }
}

trait Greeter {
    fn greet(&self) -> String;
}

pub enum Kind { A, B }

macro_rules! shout {
    () => {};
}
`

const cOutlineFixture = `#include <stdio.h>

struct Point {
    int x;
};

static int helper(int a) {
    if (a) {
        return helper(a);
    }
    return a;
}

int parse(const char *s);
`

// The fence is what makes this one a string rather than a raw literal.
const mdOutlineFixture = "# Title\n\nSome text.\n\n## Section one\n\n" +
	"```sh\n# not a heading\necho hi\n```\n\n### Deep item\n\n* a bullet\n"

const shOutlineFixture = `#!/bin/sh
# a comment

setup() {
  echo one
}

function teardown {
  echo two
}

run_all() { echo three; }
`

const yamlOutlineFixture = `version: "1"

services:
  web:
    image: nginx
    ports:
      - "80:80"

items:
  - name: first
  - other: second
`

const tomlOutlineFixture = `title = "x"

[package]
name = "copher"

[dependencies.doublestar]
version = "4"

[[agents]]
kind = "subagent"
`

const sqlOutlineFixture = `CREATE TABLE users (
  id INT
);

create or replace view active_users as select 1;

CREATE INDEX IF NOT EXISTS idx_name ON users (name);
`

func TestOutlineScanPerLanguage(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		fixture string
		want    []string
		absent  []string
	}{
		{"go", "a.go", goOutlineFixture,
			[]string{"Version (const)", "ErrEmpty (var)", "Reader (interface)", "Config (struct)",
				"Label (func)", "helper (func)"},
			// The body of a function is not its outline, and neither is the method
			// signature sitting inside an interface.
			[]string{"Read (", "x ("}},
		{"ts", "a.ts", tsOutlineFixture,
			[]string{"User (interface)", "Store (class)", "constructor (method)", "load (method)",
				"run (function)", "boot (function)"},
			// A statement inside a body reads like a call, not a declaration.
			[]string{"total (", "console (", "await ("}},
		{"py", "a.py", pyOutlineFixture,
			[]string{"Reader (class)", "read (function)", "close (function)", "main (function)",
				"MAX_DEPTH (constant)"},
			// A lowercase module binding is not a constant, and a loop variable is
			// not a symbol.
			[]string{"_count (", "line ("}},
		{"rs", "a.rs", rsOutlineFixture,
			[]string{"inner (mod)", "helper (fn)", "Config (struct)", "Config (impl)",
				"new (fn)", "Greeter (trait)", "Kind (enum)", "shout (macro)"},
			[]string{"label (", "Self ("}},
		{"c", "a.c", cOutlineFixture,
			[]string{"Point (struct)", "helper (function)", "parse (prototype)"},
			// The include line is a preprocessor directive, the field is inside a
			// struct body, and `if` is control flow wearing a declaration's clothes.
			[]string{"stdio (", "x (", "if ("}},
		{"md", "a.md", mdOutlineFixture,
			[]string{"Title (heading)", "Section one (heading)", "Deep item (heading)"},
			[]string{"not a heading", "echo hi", "a bullet"}},
		{"sh", "a.sh", shOutlineFixture,
			[]string{"setup (function)", "teardown (function)", "run_all (function)"},
			[]string{"one (", "two ("}},
		{"yaml", "a.yaml", yamlOutlineFixture,
			[]string{"version (key)", "services (key)", "web (key)", "items (key)",
				"name (item)", "other (item)"},
			[]string{"80:80"}},
		{"toml", "a.toml", tomlOutlineFixture,
			[]string{"package (section)", "dependencies.doublestar (section)", "agents (section)"},
			[]string{"title (", "name ("}},
		{"sql", "a.sql", sqlOutlineFixture,
			[]string{"users (table)", "active_users (view)", "idx_name (index)"},
			[]string{"id ("}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := outlineFile(t, dir, tc.file, tc.fixture)
			out := outlineText(t, outlineEnv(t, dir, false), file)
			if !strings.Contains(out, ", from text scan:") {
				t.Fatalf("the answer did not name its source:\n%s", out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("%q is missing from:\n%s", w, out)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(out, a) {
					t.Errorf("%q should not be listed as a declaration:\n%s", a, out)
				}
			}
		})
	}
}

func TestOutlineNestsMembersUnderTheirOwner(t *testing.T) {
	dir := t.TempDir()
	file := outlineFile(t, dir, "a.py", pyOutlineFixture)
	out := outlineText(t, outlineEnv(t, dir, false), file)
	// Indentation is the only thing that tells a model whether `read` is a method of
	// Reader or a function that happens to follow the class.
	if got := outlineDepth(t, out, "Reader"); got != 0 {
		t.Errorf("Reader is at depth %d, want 0:\n%s", got, out)
	}
	if got := outlineDepth(t, out, "read"); got != 1 {
		t.Errorf("read is at depth %d, want 1:\n%s", got, out)
	}

	// A two-space file costs the scan the same one level as a four-space one: the
	// nesting is measured in the file's own indent, not in a fixed number of columns.
	file = outlineFile(t, dir, "a.ts", tsOutlineFixture)
	out = outlineText(t, outlineEnv(t, dir, false), file)
	if got := outlineDepth(t, out, "Store"); got != 0 {
		t.Errorf("Store is at depth %d, want 0:\n%s", got, out)
	}
	if got := outlineDepth(t, out, "load"); got != 1 {
		t.Errorf("load is at depth %d, want 1:\n%s", got, out)
	}

	file = outlineFile(t, dir, "h.md", mdOutlineFixture)
	out = outlineText(t, outlineEnv(t, dir, false), file)
	for name, want := range map[string]int{"Title": 0, "Section one": 1, "Deep item": 2} {
		if got := outlineDepth(t, out, name); got != want {
			t.Errorf("%q is at depth %d, want %d:\n%s", name, got, want, out)
		}
	}
}

// The rules are a hand-written table, so the things a typo in it breaks are checked
// against the table itself rather than one language at a time: a pattern with no name
// group would drop that language's declarations in silence, and a pattern that is not
// anchored to the start of the line would pick a name out of the middle of a sentence.
func TestOutlineRulesAreWellFormed(t *testing.T) {
	for _, ext := range []string{".go", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".py", ".rs",
		".java", ".kt", ".scala", ".c", ".h", ".cpp", ".hpp", ".m", ".sh", ".bash", ".toml", ".ini",
		".yaml", ".yml", ".md", ".markdown", ".sql"} {
		if !hasOutlineRules(ext) {
			t.Errorf("%s has no patterns, so the fallback cannot outline it", ext)
		}
	}
	for ext, rules := range outlineRules {
		if len(rules) == 0 {
			t.Errorf("%s is listed with no rules at all", ext)
			continue
		}
		for _, r := range rules {
			p := r.re.String()
			if r.re.SubexpIndex("name") < 1 {
				t.Errorf("%s: %s matches a name that cannot be read back", ext, p)
			}
			if r.kind == "" && r.re.SubexpIndex("kind") < 1 {
				t.Errorf("%s: %s wants a dynamic kind without a kind group", ext, p)
			}
			if !strings.HasPrefix(p, "^") && !strings.HasPrefix(p, "(?i)^") {
				t.Errorf("%s: %s is not anchored, so it can match mid-line", ext, p)
			}
			if r.re.MatchString("") {
				t.Errorf("%s: %s matches an empty line", ext, p)
			}
		}
	}
}

// A scan must not be able to take the machine down: a line the pattern half-matches
// is one where a group did not participate, and reading it back would panic.
func TestOutlineScanSurvivesNearMisses(t *testing.T) {
	odd := []string{
		"package main",
		"func",
		"type",
		"type 9broken",
		"const",
		"var (",
		"const =",
		"func (x",
		"    def :",
		"  class {",
		"#",
		"# ",
		"###   ",
		"[[",
		"key",
		"  - :",
		"CREATE",
		"create table",
		"if (",
		"for (const x of y) {",
		"\t\tfn()",
	}
	for ext := range outlineRules {
		if got := scanOutline(ext, odd); len(got) != 0 {
			t.Errorf("%s invented entries out of noise: %+v", ext, got)
		}
	}
}

// The property this tool exists to keep: an answer always says what produced it, and
// a scanned answer says why there was no server to ask. Which of the two branches a
// machine takes depends on what is installed, so the test holds both to the rule
// instead of naming one.
func TestOutlineAlwaysNamesItsSource(t *testing.T) {
	dir := t.TempDir()
	file := outlineFile(t, dir, "a.go", goOutlineFixture)
	out := outlineText(t, outlineEnv(t, dir, true), file)
	switch {
	case strings.Contains(out, ", from text scan:"):
		if !strings.Contains(out, "language server") {
			t.Fatalf("a scanned outline never said why no server answered:\n%s", out)
		}
		if !strings.Contains(out, "not parsed") {
			t.Fatalf("a scanned outline was presented as if it were parsed:\n%s", out)
		}
	case strings.Contains(out, ", from language server"):
		if strings.Contains(out, "not parsed") {
			t.Fatalf("a parsed outline called itself a scan:\n%s", out)
		}
	default:
		t.Fatalf("the answer never said where the outline came from:\n%s", out)
	}
	// Whichever source answered, the point of the tool is a name to aim a read at.
	if !strings.Contains(out, "helper") {
		t.Fatalf("nothing in the answer could be aimed at:\n%s", out)
	}
}

func TestOutlineDisabledServersStillGiveAnIndex(t *testing.T) {
	dir := t.TempDir()
	file := outlineFile(t, dir, "a.go", goOutlineFixture)
	out := outlineText(t, outlineEnv(t, dir, false), file)
	for _, want := range []string{"language servers are disabled", "helper (func)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q is missing from:\n%s", want, out)
		}
	}
}

// A file type with no patterns is the one case where an empty answer must not be
// allowed to read as "this file declares nothing".
func TestOutlineSaysWhenItHasNoPatterns(t *testing.T) {
	dir := t.TempDir()
	file := outlineFile(t, dir, "notes.txt", "func notAGoDeclaration() {\n")
	out := outlineText(t, outlineEnv(t, dir, false), file)
	if !strings.Contains(out, "no declaration patterns for .txt") {
		t.Fatalf("the empty outline did not say it was never parseable:\n%s", out)
	}
	if strings.Contains(out, "notAGoDeclaration") {
		t.Fatalf("patterns were invented for an unknown type:\n%s", out)
	}
}

func TestOutlineRefusesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := outlineEnv(t, dir, false)
	if _, err := call(t, GetFileOutline{}, env, map[string]any{"path": "sub"}); err == nil ||
		!strings.Contains(err.Error(), "list_dir") {
		t.Fatalf("a directory should be sent to list_dir: %v", err)
	}
	file := outlineFile(t, dir, "blob.go", "package x\x00binary\x00\n")
	if _, err := call(t, GetFileOutline{}, env, map[string]any{"path": file}); err == nil ||
		!strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary content should be refused, not scanned: %v", err)
	}
	if _, err := call(t, GetFileOutline{}, env, map[string]any{"path": "missing.go"}); err == nil {
		t.Fatal("a file that is not there should say so")
	}
	if _, err := call(t, GetFileOutline{}, env, map[string]any{}); err == nil {
		t.Fatal("an outline with no path is not a question")
	}
}

func TestOutlineTruncatesAndCounts(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("package main\n\n")
	for i := 0; i < maxOutline+50; i++ {
		fmt.Fprintf(&b, "func f%d() {}\n", i)
	}
	file := outlineFile(t, dir, "big.go", b.String())
	out := outlineText(t, outlineEnv(t, dir, false), file)
	if !strings.Contains(out, fmt.Sprintf("… %d more not shown", 50)) {
		t.Fatalf("the answer did not count what it left out:\n%s", out)
	}
	if strings.Contains(out, fmt.Sprintf("f%d (func)", maxOutline+49)) {
		t.Fatal("the answer went past its own limit")
	}
	if !strings.Contains(out, "f0 (func)") {
		t.Fatalf("the first entries are missing:\n%s", out)
	}
}

func TestOutlineFromAServerIsRenderedTheSameWay(t *testing.T) {
	// The server's tree and the scan's list go through one renderer, so the shape of
	// the answer never tells a model which one it is looking at — the source line
	// does. This is the tree case that the fake-symbol flatten has to get right.
	dir := t.TempDir()
	env := outlineEnv(t, dir, false)
	entries := flattenSymbols([]lsp.Symbol{
		{Name: "Store", Kind: "class", Line: 3, Children: []lsp.Symbol{
			{Name: "load", Kind: "method", Line: 7},
		}},
		{Name: "boot", Kind: "function", Line: 12},
	})
	lines := []string{"", "", "", "", "", "", "", "", "", "", "", "", ""}
	out := renderOutline(env, filepath.Join(dir, "a.ts"), lines, "language server (.ts)", nil, entries)
	if !strings.Contains(out, ", from language server (.ts):") {
		t.Errorf("the answer did not name the server that wrote it:\n%s", out)
	}
	for name, want := range map[string]int{"Store": 0, "load": 1, "boot": 0} {
		if got := outlineDepth(t, out, name); got != want {
			t.Errorf("%s is at depth %d, want %d:\n%s", name, got, want, out)
		}
	}
	// The line number is the whole point: it has to be the column the read tool
	// takes as an offset, not a decoration.
	if !strings.Contains(out, "     3  Store (class)") {
		t.Errorf("the class is not where the answer says it is:\n%s", out)
	}
	if strings.Contains(out, "not parsed") {
		t.Errorf("a server answer called itself a scan:\n%s", out)
	}
	if !strings.Contains(out, "offset") {
		t.Errorf("the answer never told the model what to do with the line numbers:\n%s", out)
	}
}

func TestOutlineIsAReadOnlyTool(t *testing.T) {
	// Reporting "read" is what keeps an outline in the parallel wave and off the
	// undo journal, and what lets plan and explore agents ask for one.
	if (GetFileOutline{}).Mutating() {
		t.Fatal("outlining a file changes nothing")
	}
	action, paths, err := (GetFileOutline{}).Authorize(multiInput(t, map[string]any{"path": "a.go"}))
	if err != nil {
		t.Fatal(err)
	}
	if action != "read" || len(paths) != 1 || paths[0] != "a.go" {
		t.Fatalf("authorize = %q %v", action, paths)
	}
	found := false
	for _, name := range Catalog(nil).Names() {
		if name == "get_file_outline" {
			found = true
		}
	}
	if !found {
		t.Fatal("the tool is not in the catalog")
	}
}
