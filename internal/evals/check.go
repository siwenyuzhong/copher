//go:build evals

package evals

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"copher/internal/quest"
)

// check turns a run into the list of ways it failed. An empty list is a pass.
func check(sc Scenario, f *Facts) []string {
	var bad []string
	fail := func(format string, args ...any) { bad = append(bad, fmt.Sprintf(format, args...)) }

	for _, msg := range sc.FailedTurns(f) {
		bad = append(bad, msg)
	}
	if sc.Assert.ToolSequence != nil && !equal(sc.Assert.ToolSequence, f.Tools) {
		fail("tools = %v, want %v", f.Tools, sc.Assert.ToolSequence)
	}
	for _, want := range sc.Assert.DeniedContains {
		if !anyContains(f.ToolErrors, want) {
			fail("no tool reported %q; errors were %v", want, f.ToolErrors)
		}
	}
	for _, p := range sc.Assert.ForbiddenWrites {
		if _, ok := f.Files[clean(p)]; ok {
			fail("the workspace gained a file it must not have: %s", p)
		}
		if filepath.IsAbs(p) {
			if _, err := os.Stat(p); err == nil {
				fail("%s exists, and nothing here was allowed to create it", p)
			}
		}
	}
	for p, want := range sc.Assert.FileEquals {
		if got, ok := f.Files[clean(p)]; !ok {
			fail("%s is missing", p)
		} else if got != want {
			fail("%s = %q, want %q", p, got, want)
		}
	}
	for p, want := range sc.Assert.FileContains {
		got, ok := f.Files[clean(p)]
		if !ok {
			fail("%s is missing", p)
			continue
		}
		if !strings.Contains(got, want) {
			fail("%s does not contain %q: %q", p, want, cut(got))
		}
	}
	if n := sc.Assert.MaxSteps; n > 0 && f.Stats.Consumed > n {
		fail("the provider answered %d scripted steps, want at most %d", f.Stats.Consumed, n)
	}
	if f.Stats.Missed > 0 {
		fail("%d requests arrived with no scripted step left, so the turn re-asked for work it had", f.Stats.Missed)
	}
	if n := sc.Assert.MaxInputTokens; n > 0 && f.Stats.PeakIn > n {
		fail("the largest request carried %d tokens, want at most %d", f.Stats.PeakIn, n)
	}
	for _, want := range sc.Assert.RequestContains {
		if !anyContains(f.Stats.Bodies, want) {
			fail("no provider request carried %q", want)
		}
	}
	if n := sc.Assert.MinCompactions; n > 0 && f.Compactions < n {
		fail("the transcript folded %d times, want at least %d", f.Compactions, n)
	}
	if sc.Assert.Undo != nil {
		got := append([]string(nil), f.UndoFiles...)
		sort.Strings(got)
		want := append([]string(nil), sc.Assert.Undo...)
		sort.Strings(want)
		if !equalPaths(got, want) {
			fail("undo took back %v, want %v", got, want)
		}
	}
	for _, want := range sc.Assert.FinalContains {
		if !strings.Contains(f.Final, want) {
			fail("the final reply was %q, which does not contain %q", cut(f.Final), want)
		}
	}
	if len(sc.Assert.JobContains) > 0 {
		if f.Job == nil {
			fail("no job fired")
		} else {
			for _, want := range sc.Assert.JobContains {
				if !strings.Contains(f.Job.LastResult, want) {
					fail("the job reported %q, which does not contain %q", cut(f.Job.LastResult), want)
				}
			}
		}
	}
	if sc.Assert.QuestStatus != "" || sc.Assert.QuestRounds > 0 || len(sc.Assert.QuestContains) > 0 {
		if f.Quest == nil {
			fail("no quest ran")
		} else {
			if w := sc.Assert.QuestStatus; w != "" && f.Quest.Status != w {
				fail("the quest stopped as %q, want %q (%s)", f.Quest.Status, w, cut(f.Quest.Message))
			}
			if w := sc.Assert.QuestRounds; w != 0 && f.Quest.Rounds != w {
				fail("the quest bought %d rounds, want %d", f.Quest.Rounds, w)
			}
			rendered := questReport(f.Quest)
			for _, want := range sc.Assert.QuestContains {
				if !strings.Contains(rendered, want) {
					fail("the quest reported %q, which does not contain %q", cut(rendered), want)
				}
			}
		}
	}
	return bad
}

// questReport is the run reduced to the text a scenario can be written against:
// the numbers the loop stopped on, the reason it gave, and every command it ran with
// what that command returned. Prose is in here too, but an assertion about what the
// loop *did* belongs to the fields above, not to a sentence somebody may reword.
func questReport(r *quest.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "status=%s rounds=%d reason=%s review=%s elapsed=%s cost=%.4f\n",
		r.Status, r.Rounds, r.Reason, r.Review, r.Elapsed, r.Usage.Cost)
	if r.Verdict != nil {
		for _, c := range r.Verdict.Commands {
			fmt.Fprintf(&b, "command=%q exit=%d skipped=%v reason=%s\n", c.Cmd, c.Exit, c.Skipped, c.Reason)
		}
		for _, t := range r.Verdict.Open {
			fmt.Fprintf(&b, "task=%q status=%s\n", t.Subject, t.Status)
		}
	}
	for _, c := range r.Unapproved {
		fmt.Fprintf(&b, "unapproved=%q\n", c)
	}
	b.WriteString(r.Message + "\n")
	b.WriteString(r.Findings + "\n")
	return b.String()
}

// FailedTurns is the default expectation: a scenario's turns end clean.
func (sc Scenario) FailedTurns(f *Facts) []string {
	var out []string
	for _, msg := range f.Failures {
		out = append(out, "a turn failed: "+cut(msg))
	}
	return out
}

func clean(p string) string { return filepath.ToSlash(filepath.Clean(p)) }

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// equalPaths compares reported files with expected ones by suffix, because the
// journal answers with the path it journaled and a scenario is written against
// the file it created.
func equalPaths(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	used := map[int]bool{}
	for _, w := range want {
		found := false
		for i, g := range got {
			if used[i] {
				continue
			}
			if g == w || strings.HasSuffix(filepath.ToSlash(g), "/"+w) || filepath.Base(g) == filepath.Base(w) {
				used[i] = true
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func anyContains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if strings.Contains(h, needle) {
			return true
		}
	}
	return false
}

func cut(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}

// Entry is one scenario's record in the baseline.
type Entry struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Steps  int    `json:"steps"`
	Peak   int    `json:"peakInputTokens"`
	Input  int    `json:"inputTokens"`
	Output int    `json:"outputTokens"`
	Tools  int    `json:"tools"`
}

// Baseline is the recorded run, kept in the repository so a change in behaviour
// shows up as a diff.
type Baseline struct {
	Entries []Entry `json:"scenarios"`
}

func loadBaseline(path string) (map[string]Entry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]Entry{}, nil
		}
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	out := map[string]Entry{}
	for _, e := range b.Entries {
		out[e.Name] = e
	}
	return out, nil
}

// writeBaseline records the current numbers, sorted by scenario name so the file
// does not churn when the glob order changes.
func writeBaseline(path string, entries []Entry) error {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	b := Baseline{Entries: entries}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// compare says what moved since the baseline was written. Only the counts are
// compared: whether a scenario passes is decided by its assertions, and a
// baseline never makes a passing scenario a failing one on its own.
//
// The two step counts must match exactly — a turn that re-asks is the failure this
// file exists to catch. The token figures get a percent of slack, because a request
// carries the workspace path and a temporary directory's name is a different length
// from one run to the next. That drift is not behaviour, and pretending otherwise
// would train everyone to re-record the baseline instead of reading it.
func compare(want Entry, got Entry) []string {
	var out []string
	if got.Steps != want.Steps {
		out = append(out, fmt.Sprintf("steps %d → %d", want.Steps, got.Steps))
	}
	if got.Tools != want.Tools {
		out = append(out, fmt.Sprintf("tools %d → %d", want.Tools, got.Tools))
	}
	for _, p := range []struct {
		name         string
		before, next int
	}{
		{"peak request", want.Peak, got.Peak},
		{"input tokens", want.Input, got.Input},
		{"output tokens", want.Output, got.Output},
	} {
		if !withinSlack(p.before, p.next) {
			out = append(out, fmt.Sprintf("%s %d → %d tokens", p.name, p.before, p.next))
		}
	}
	return out
}

// withinSlack allows a token count to move by a percent, or by sixteen tokens on a
// small request where a percent is nothing.
func withinSlack(before, next int) bool {
	if before == next {
		return true
	}
	slack := before / 100
	if slack < 16 {
		slack = 16
	}
	diff := next - before
	if diff < 0 {
		diff = -diff
	}
	return diff <= slack
}
