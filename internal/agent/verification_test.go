package agent

import (
	"context"
	"strings"
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// callPart is a call that reached the tool, which is what runTools returns for the
// evidence gate to read.
func callPart(name string, input map[string]any) *core.Part {
	return &core.Part{Type: core.PartTool, Tool: &core.ToolPart{Name: name, Input: input, State: core.StateDone}}
}

func TestAcceptanceRegexRecognisesTestCommands(t *testing.T) {
	re := acceptanceRegex(nil)
	runs := []string{
		"go test ./...",
		"cd web && npm run build && node scripts/sync.mjs",
		"cargo test --all-features",
		"pytest -q tests/test_parser.py",
		"make test",
		"./gradlew test",
		"npx tsc --noEmit -p tsconfig.json",
		"golangci-lint run",
		"python3 -m unittest discover",
		"pnpm vitest run",
		"GO TEST ./...",
		// A plain-Python project's whole chain: byte-compile, lint, types.
		"python3 -m py_compile download_ltfc.py",
		"python -m compileall .",
		"flake8 --max-line-length=100 download_ltfc.py",
		"ruff check",
		"mypy --strict app.py",
	}
	for _, c := range runs {
		if !re.MatchString(c) {
			t.Errorf("%q is an acceptance command and the gate must count it", c)
		}
	}
	// These prove nothing about the change, so counting them would let the gate be
	// satisfied by activity rather than by evidence.
	silent := []string{
		"ls -la",
		"git status",
		"echo ok",
		"cat internal/tool/todo.go",
		"grep -rn Todo internal/",
		"npm install",
		"git commit -m done",
	}
	for _, c := range silent {
		if re.MatchString(c) {
			t.Errorf("%q is not an acceptance command", c)
		}
	}
}

func TestAcceptanceRegexUnionsConfiguration(t *testing.T) {
	re := acceptanceRegex([]string{`\bjust\s+check\b`})
	if !re.MatchString("just check") {
		t.Fatal("a configured command must count")
	}
	// Adding a project's own gate does not switch off the built-ins: a turn that
	// ran `go test` is verified whether or not anybody listed it here.
	if !re.MatchString("go test ./...") {
		t.Fatal("configuration must not replace the built-in set")
	}
}

func TestAcceptanceRegexSurvivesABrokenPattern(t *testing.T) {
	// A typo in copher.jsonc is not allowed to take the whole gate down, and the
	// valid half of the list still has to work.
	re := acceptanceRegex([]string{`(?P<bogus`})
	if re == nil {
		t.Fatal("nil regex")
	}
	if !re.MatchString("cargo test") {
		t.Fatal("a bad configured pattern must not disable the built-ins")
	}
}

func TestTurnEvidenceReadsWhatRan(t *testing.T) {
	re := acceptanceRegex(nil)
	tools := map[string]tool.Tool{}
	for _, tl := range tool.Catalog(nil).List(nil, nil) {
		tools[tl.Name()] = tl
	}

	mutated, verified := turnEvidence([]*core.Part{callPart("write", map[string]any{"path": "a.txt"})}, tools, re)
	if !mutated || verified {
		t.Fatalf("a write alone is a change with no evidence: mutated=%v verified=%v", mutated, verified)
	}

	// Read-only calls change nothing, so a turn made only of them must not be
	// held at the exit demanding a test.
	mutated, _ = turnEvidence([]*core.Part{
		callPart("read", map[string]any{"path": "a.txt"}),
		callPart("glob", map[string]any{"pattern": "*"}),
	}, tools, re)
	if mutated {
		t.Fatal("read-only calls must not count as changing the workspace")
	}

	mutated, verified = turnEvidence([]*core.Part{
		callPart("edit", map[string]any{"path": "a.txt"}),
		callPart("shell", map[string]any{"command": "go test ./..."}),
	}, tools, re)
	if !mutated || !verified {
		t.Fatalf("edit plus go test is a verified change: mutated=%v verified=%v", mutated, verified)
	}

	// A persistent shell is as real a place to run the suite as a fresh process.
	_, verified = turnEvidence([]*core.Part{
		callPart("shell_session", map[string]any{"command": "npm test"}),
	}, tools, re)
	if !verified {
		t.Fatal("shell_session must count as running the check")
	}

	// Diagnostics is the check for a repository with no recognisable test command.
	_, verified = turnEvidence([]*core.Part{callPart("get_diagnostics", map[string]any{"path": "a.go"})}, tools, re)
	if !verified {
		t.Fatal("asking for compile errors is a check")
	}

	// A command that failed still counts: the gate asks for evidence, and a hidden
	// red test is worse than an admitted one.
	mutated, verified = turnEvidence([]*core.Part{
		callPart("multi_edit", map[string]any{"path": "a.txt"}),
		&core.Part{Type: core.PartTool, Tool: &core.ToolPart{
			Name: "shell", Input: map[string]any{"command": "cargo test"}, State: core.StateError, Error: "exit status 101",
		}},
	}, tools, re)
	if !mutated || !verified {
		t.Fatalf("a failing test is still evidence: mutated=%v verified=%v", mutated, verified)
	}

	// A part with no tool behind it is a call that never resolved; it proves nothing
	// either way and must not panic the scan.
	turnEvidence([]*core.Part{{Type: core.PartText, Text: "hi"}, nil}, tools, re)
}

// Classify's answer to a command it does not know is "treat it as a write" — the
// right floor for deciding what may run unasked, and the wrong evidence for
// deciding a change must be verified. The incident this pins: a turn that only
// read the project (`find . -mmin -120`, `ruff check`) was told it "改动了工作区
// 的文件", and it spent the whole answer proving it had changed nothing instead
// of delivering the analysis the user asked for. A write counts when it names
// itself — the known critical/high verbs, or a target the parser can point at.
func TestCallMutatedCountsWritesItCanName(t *testing.T) {
	reads := []string{
		"find . -type f -mmin -120",
		"ruff check",
		"git status",
		"stat -f '%Sm %N' download_ltfc.py",
		"ls -a | grep -iE 'test|requirement'",
		"python3 -m py_compile download_ltfc.py",
		"echo nothing 2>/dev/null",
		"rm -rf __pycache__",
		"rm -f .DS_Store",
		"rm -rf ./__pycache__ src/__pycache__",
	}
	for _, cmd := range reads {
		if callMutated("shell", map[string]any{"command": cmd}) {
			t.Errorf("%q counted as a workspace change", cmd)
		}
	}
	writes := []string{
		"rm notes.txt",                 // unknown severity floor, but it names its file
		"touch b.txt && go test ./...", // the compound step the dispatch test uses
		"echo x > out.txt",             // redirection is a write with a name
		"mv a.txt b.txt",               // on the known list at all
		"tar czf archive.tgz .",        // on the known list at all
		"find . -name '*.pyc' -delete", // critical: the delete flag says so
		"rm -rf __pycache__ src/",      // real source hides among the caches
	}
	for _, cmd := range writes {
		if !callMutated("shell", map[string]any{"command": cmd}) {
			t.Errorf("%q did not count as a workspace change", cmd)
		}
	}
}

// The gate's input is what runTools dispatched, not what the model asked for. A call
// the permission layer refused is written on the transcript with its error and never
// reaches the tool — and nothing on the part separates it from a call that ran and
// failed, because the stream stamps both StartedAt and Input while the arguments are
// still arriving. So the exclusion has to happen where the refusal happens.
func TestRunToolsReportsOnlyTheCallsThatRan(t *testing.T) {
	registry := map[string]tool.Tool{
		"write_denied": &editTool{name: "write_denied", action: "edit", mutates: true, tr: &tracker{overlapped: map[string]bool{}}},
		"shell":        &editTool{name: "shell", action: "shell", mutates: true, tr: &tracker{overlapped: map[string]bool{}}},
	}
	// The edit and the check that actually ran, in the order the model asked for
	// them. The check is a compound line because `go test` alone proves nothing
	// about a change — it is the `touch` half that owns the workspace here, and
	// the pair is what the gate must read as one dispatched step.
	newCalls := func() []*core.Part {
		return []*core.Part{
			waveCall("p1", "write_denied", "a.txt"),
			{ID: "p2", Type: core.PartTool, Tool: &core.ToolPart{
				CallID: "call_p2", Name: "shell", State: core.StateStreaming,
				RawInput: `{"command":"touch b.txt && go test ./..."}`,
			}},
		}
	}

	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_partial", workdir: t.TempDir(), denyActions: map[string]bool{"edit": true}}
	calls := newCalls()
	ran, err := e.runTools(context.Background(), h,
		&core.Message{ID: "msg_1", Role: core.RoleAssistant, Parts: calls}, calls, registry, nil)
	if err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if len(ran) != 1 || ran[0] != calls[1] {
		t.Fatalf("the refused edit came back as dispatched: %d parts", len(ran))
	}
	// The refusal still reaches the model as the tool's error: a turn that believes it
	// wrote the file keeps planning on that lie.
	if calls[0].Tool.State != core.StateError || !strings.Contains(calls[0].Tool.Error, "permission denied") {
		t.Fatalf("the refusal did not reach the transcript: %+v", calls[0].Tool)
	}
	// Half a turn refused does not erase the half that landed.
	mutated, verified := turnEvidence(ran, registry, acceptanceRegex(nil))
	if !mutated || !verified {
		t.Fatalf("the call that did run is still a change with evidence: mutated=%v verified=%v", mutated, verified)
	}
	for _, p := range touchedPaths(ran, registry) {
		if p == "a.txt" {
			t.Fatal("the reviewer's brief names a file the permission layer refused")
		}
	}

	// A turn made only of refusals changed nothing and proved nothing: it owes no
	// verification round and there is nothing for a reviewer to look at.
	all := &fakeHost{id: "ses_all", workdir: t.TempDir(), denyActions: map[string]bool{"edit": true, "shell": true}}
	calls = newCalls()
	ran, err = e.runTools(context.Background(), all,
		&core.Message{ID: "msg_2", Role: core.RoleAssistant, Parts: calls}, calls, registry, nil)
	if err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("every call was refused and %d still counted as dispatched", len(ran))
	}
	if len(calls) != 2 || calls[1].Tool.State != core.StateError {
		t.Fatalf("the second refusal did not reach the transcript: %+v", calls[1].Tool)
	}
	mutated, verified = turnEvidence(ran, registry, acceptanceRegex(nil))
	if mutated || verified {
		t.Fatalf("refused calls are neither a change nor evidence: mutated=%v verified=%v", mutated, verified)
	}
	if got := touchedPaths(ran, registry); len(got) != 0 {
		t.Fatalf("a turn of refusals touched %v", got)
	}
}
