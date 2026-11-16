package agent

import (
	"encoding/json"
	"regexp"
	"strings"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/tool"
)

// The verification gate decides one question from what a turn actually ran: did
// anything execute that could have failed the change? It reads the tool calls the
// loop already has, so it needs no cooperation from the model and no new tool the
// model could simply decline to call.

// builtinAcceptance are the commands that count as acceptance evidence when the
// configuration names none of its own. The list is by ecosystem rather than by
// repository because a gate that only fires on a perfectly recognised command is a
// gate that stays silent on the project the user is actually building.
var builtinAcceptance = []string{
	`\bgo\s+(test|build|vet)\b`,
	`\b(?:npm|pnpm|yarn|bun|corepack)\s+(?:run\s+)?(?:test|build|lint|check|type-?check|verify|ci|e2e|playwright)\b`,
	`\b(?:npx\s+)?(?:tsc|vitest|jest|mocha|eslint|playwright)\b`,
	`\bcargo\s+(test|build|check|clippy)\b`,
	`\bpytest\b|\bpython3?\s+-m\s+(?:unittest|pytest)\b`,
	// A plain-Python project's whole test chain can be py_compile and a linter.
	// The gate already accepts "格式化、构建、跑测试"; refusing to count these
	// is what made a verified turn look unverified to the model, which then
	// spent the answer reporting on its cleanup instead of on the change.
	`\b(?:python3?|pypy)\s+-m\s+(?:py_compile|compileall)\b`,
	`\b(?:ruff|flake8|mypy|autopep8)\b`,
	`\bmake\s+(?:-C\s+\S+\s+)?(?:test|check|build|all|ci)\b`,
	`\bgolangci-lint\b`,
	`\b(?:\./)?gradlew?\b|\bgradle\s+(?:test|build|check)\b|\bmvn\b`,
	`\bdotnet\s+(test|build)\b`,
	`\b(?:rspec|mix\s+test|prove)\b`,
	`\b(?:deno|bun)\s+test\b`,
	`\bcmake\s+--build\b`,
	`\bprettier\s+--check\b`,
}

// acceptanceRegex is compiled once per turn from the built-in set plus whatever
// the project configured. The two are unioned rather than replaced: a project that
// lists its own gate has not thereby told the runtime that `go test` proves nothing.
func acceptanceRegex(custom []string) *regexp.Regexp {
	pats := append(append([]string{}, custom...), builtinAcceptance...)
	// An unparseable pattern from configuration must not take the whole gate down,
	// and must not be dropped in silence either: it is compiled alone to find out.
	kept := make([]string, 0, len(pats))
	for _, p := range pats {
		if _, err := regexp.Compile(p); err != nil {
			continue
		}
		kept = append(kept, p)
	}
	re, err := regexp.Compile(`(?i)(?:` + strings.Join(kept, "|") + `)`)
	if err != nil {
		// Every pattern above is a literal, so this is unreachable unless the list
		// itself is malformed; falling back to the built-ins keeps the gate on.
		re = regexp.MustCompile(`(?i)(?:` + strings.Join(builtinAcceptance, "|") + `)`)
	}
	return re
}

// turnEvidence reads the calls this turn executed and reports two things: whether
// any of them could have changed the workspace, and whether any of them was an
// acceptance command that ran.
//
// What it is handed is the output of runTools, not the model's request list: a call
// the permission gate refused never reached a tool, and treating it as a mutation
// would hold that turn at the exit demanding it verify changes it was not allowed to
// make, while treating a refused `go test` as evidence would let a turn certify itself
// with a check that did not happen. Neither marker on the part itself can tell the two
// cases apart — the stream stamps StartedAt and Input as the arguments arrive, before
// anybody decides whether they may run.
//
// A command that ran and failed still counts. The gate's job is to make the turn
// produce evidence it can be judged on; whether that evidence is green is what the
// prompt and the reviewer agent are for, and a gate that only counts passing tests
// teaches the model to hide the failing ones.
//
// get_diagnostics counts too: type and compile errors are exactly what "could have
// failed the change" means, and asking for them is a real check even when the
// project has no test command the pattern would recognise.
func turnEvidence(calls []*core.Part, tools map[string]tool.Tool, re *regexp.Regexp) (mutated, verified bool) {
	for _, p := range calls {
		if p == nil || p.Tool == nil {
			continue
		}
		name := p.Tool.Name
		if t, ok := tools[name]; ok && t.Mutating() && callMutated(name, callArgs(p)) {
			mutated = true
		}
		if name == "get_diagnostics" {
			verified = true
			continue
		}
		// shell, shell_session and terminal all carry the command under "command",
		// and all three are places a test suite genuinely gets run.
		switch name {
		case "shell", "shell_session", "terminal":
			cmd, _ := callArgs(p)["command"].(string)
			if cmd != "" && re.MatchString(cmd) {
				verified = true
			}
		}
	}
	return mutated, verified
}

// callArgs returns the arguments the call was dispatched with. Input is assembled
// as the stream arrives and can be absent on a reloaded session; RawInput is the
// bytes as the model sent them, and decoding it is what keeps a gate reading a
// restored transcript answering the same questions as one reading a live stream.
func callArgs(p *core.Part) map[string]any {
	if len(p.Tool.Input) > 0 {
		return p.Tool.Input
	}
	if p.Tool.RawInput == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(p.Tool.RawInput), &m); err != nil {
		return nil
	}
	return m
}

// redactionMarker is what a masked credential leaves in the stored copy of a
// call. Evidence reads that copy, and a marker is three words where the secret
// was one — the transport parser would trip over the gap and read a remote query
// as a local write. Normalising the marker back to a single placeholder word
// keeps the line parseable for what it is: a secret that is not there.
var redactionMarker = regexp.MustCompile(`\[redacted [^\]\n]*\]`)

func unmarkSecrets(s string) string {
	return redactionMarker.ReplaceAllString(s, "masked")
}

// callMutated answers, for one call, whether it could have changed the workspace.
// The tool's static Mutating() says which door admits writes; it cannot say whether
// this call walked through one, and two doors carry both kinds of traffic: shell
// runs `ls` and `rm` through the same tool, and git reads through status as
// honestly as it writes through commit. A turn that only asked the repository or a
// server questions has nothing to verify and nothing to review, and holding it at
// the exit for evidence of a change that did not happen teaches it to manufacture
// one.
//
// It reads command text, so it is a heuristic in exactly the non-adversarial
// spirit as the gates above it. Where the text cannot be trusted — an interpreter,
// a substitution — the call is not counted as a change either: the gate asks for
// evidence that can be named, and an effect nobody can name has no target to point
// the reviewer at. What a turn really left behind stays the workspace's own
// answer, which the reviewer can read with git when there is a repository to ask.
func callMutated(name string, args map[string]any) bool {
	switch name {
	case "shell", "shell_session", "terminal":
		if host, _ := args["host"].(string); strings.TrimSpace(host) != "" {
			// The call ran on another machine. It may have written there, and that
			// is governed by the remote rules and the per-host ask — it changed no
			// workspace this gate can point a reviewer at.
			return false
		}
		cmd, _ := args["command"].(string)
		cmd = unmarkSecrets(strings.TrimSpace(cmd))
		if cmd == "" {
			return true
		}
		segments := policy.ShellSegments(cmd)
		if len(segments) == 0 {
			segments = []string{cmd}
		}
		for _, seg := range segments {
			if _, _, _, _, isTransport := policy.RemoteTransport(seg); isTransport {
				// The payload runs on the far machine — with the exceptions the
				// line itself keeps. A redirect is parsed by THIS shell, so
				// `ssh prod df > out.txt` lands out.txt here; and a file mover
				// whose last operand is a directory next door pulls bytes down
				// into it. Both name themselves to the gates like any other write.
				if len(writeTargets(seg)) > 0 {
					return true
				}
				continue
			}
			// Sweeping away what a toolchain spits out by itself is cleanup,
			// not a change: `python3 -m py_compile` drops a `__pycache__` for
			// merely reading a file, and the turn that tidies up behind it left
			// nothing a reviewer could be pointed at.
			if debrisOnlySweep(seg) {
				continue
			}
			// Classify's fallback calls any command it does not recognise
			// mutating, and that floor is for what may run unasked, not for what
			// gets verified: `find . -mtime -1` and `ruff check` changed nothing,
			// and holding the turn to verify them teaches it to report changes
			// that did not happen. A write counts when it is known by name (the
			// critical and high lists, redirection) or when it names the file it
			// touched; an unnamed leftover of the fallback does not.
			risk, sev := policy.Classify(seg)
			if risk == policy.RiskMutating && (sev != policy.SeverityLow || len(writeTargets(seg)) > 0) {
				return true
			}
		}
		return false
	case "git":
		op, _ := args["op"].(string)
		switch strings.TrimSpace(op) {
		case "status", "diff", "log", "show":
			return false
		}
		return true
	}
	return true
}

// workspaceDebris is what a toolchain spits out by itself and regenerates on the
// spot: bytecode caches, Finder droppings, lint scratch. These name themselves
// like any other write to the classifier — `rm -rf __pycache__` is Critical by
// the letter of the list — so the sweep that undoes them needs its own veto.
// Without it, the analysis turn that ran py_compile and tidied up behind it gets
// held at the exit to verify a change that never happened.
var workspaceDebris = []string{"__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".DS_Store"}

// isWorkspaceDebris reads one path by its last segment: the cache under a
// project directory is the same debris as the one next to this file. A glob over
// compiled bytecode (`*.pyc`) belongs here as much as the single file does — it
// is the name being swept that matters, not the wildcard.
func isWorkspaceDebris(target string) bool {
	target = strings.TrimSuffix(strings.TrimSpace(target), "/")
	base := target
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".pyo") {
		return true
	}
	for _, d := range workspaceDebris {
		if base == d {
			return true
		}
	}
	return false
}

// sweepWrappers change only who runs the rm; a privileged cleanup still just
// removed a cache.
var sweepWrappers = map[string]bool{
	"sudo": true, "doas": true, "env": true, "nohup": true,
	"time": true, "nice": true, "ionice": true, "setsid": true,
}

// debrisOnlySweep answers whether one segment is an `rm` whose every target is
// workspace debris. One real file in the list flips the answer — `rm -rf
// __pycache__ src` deletes source, and that is a change this gate exists to
// verify — and so does a target too wild to name what it reaches.
func debrisOnlySweep(seg string) bool {
	words := shellWords(seg)
	i := 0
	for ; i < len(words); i++ {
		if !sweepWrappers[baseCommand(words[i])] {
			break
		}
	}
	if i >= len(words) || baseCommand(words[i]) != "rm" {
		return false
	}
	swept := 0
	for _, w := range words[i+1:] {
		if strings.HasPrefix(w, "-") {
			continue
		}
		if !isWorkspaceDebris(w) {
			return false
		}
		swept++
	}
	return swept > 0
}
