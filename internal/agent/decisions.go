package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The decision log is the third memory pillar the context articles describe:
// state that lives outside the window entirely, in a file the next turn can read.
// The objective and the plan are anchored from the first message and the todo
// store; a decision and its rationale ("chose B over A because…") have no such
// source — they only ever existed in the prose that compaction erodes. Writing
// them to <workdir>/.copher/decisions.md gives them a home that no fold touches.
//
// It is deliberately not the resident <project_memory> block. That one is paid
// for on every turn; this one follows progressive disclosure — a tiny index sits
// in the prompt (path, count, a few titles) and the full rationale is loaded on
// demand with the read tool, the same way a skill's metadata is resident while
// its body is fetched only when triggered.

// decisionLogPath is where a workdir's decisions live. Per working directory, as
// the project's other .copher artifacts (spec, workflows, skills) are.
func decisionLogPath(workdir string) string {
	return filepath.Join(workdir, ".copher", "decisions.md")
}

// summaryHeadings are the fixed headings the compaction template requires. The
// parser uses them to find section boundaries; the order matches the template.
var summaryHeadings = []string{
	"OBJECTIVE", "PLAN & STATUS", "DONE", "DECISIONS", "IN FLIGHT",
	"NEXT", "FILES & ARTIFACTS", "CONSTRAINTS", "OPEN QUESTIONS",
}

// headingToken reports which summary heading a line opens, or "" for an ordinary
// line. Markdown decoration (#, *) and the case the model chose are ignored, and
// a bullet ("- …") is never a heading because its leading dash is preserved.
func headingToken(line string) string {
	s := strings.Trim(strings.TrimSpace(line), "#* \t")
	up := strings.ToUpper(strings.TrimSpace(s))
	for _, h := range summaryHeadings {
		if up == h {
			return h
		}
		for _, sep := range []string{" ", "—", "-", ":", "\t"} {
			if strings.HasPrefix(up, h+sep) {
				return h
			}
		}
	}
	return ""
}

// extractDecisions pulls the DECISIONS section out of a compaction summary. It
// returns "" when the heading is absent or the section is empty/"none", so a
// model that deviates from the template simply persists nothing rather than
// garbage. Content on the heading line itself ("DECISIONS — …") is kept too.
func extractDecisions(summary string) string {
	lines := strings.Split(summary, "\n")
	start := -1
	for i, ln := range lines {
		if headingToken(ln) == "DECISIONS" {
			start = i
			break
		}
	}
	if start < 0 {
		return ""
	}
	var b strings.Builder
	// The heading word is the same letters in any case, so its length slices the
	// line correctly whether the model wrote DECISIONS or Decisions. Trailing
	// emphasis (**DECISIONS**) is stripped so it is not mistaken for content.
	head := strings.Trim(strings.TrimSpace(lines[start]), "#* \t")
	if rest := strings.TrimSpace(head[len("DECISIONS"):]); rest != "" {
		rest = strings.TrimLeft(rest, "—-: \t")
		if rest != "" {
			b.WriteString(rest)
			b.WriteString("\n")
		}
	}
	for _, ln := range lines[start+1:] {
		if headingToken(ln) != "" {
			break
		}
		b.WriteString(ln)
		b.WriteString("\n")
	}
	out := strings.TrimSpace(b.String())
	if out == "" || strings.EqualFold(out, "none") {
		return ""
	}
	return out
}

// fileBullet reads an entry from the log file, whose format this package owns:
// every decision is a "- " line. Header prose is not an entry.
func fileBullet(line string) string {
	s := strings.TrimSpace(line)
	if strings.HasPrefix(s, "- ") {
		return strings.TrimSpace(s[2:])
	}
	return ""
}

// blockEntry reads one decision from the summarizer's section, which may or may
// not carry a bullet marker. "none" and blank lines are not decisions.
func blockEntry(line string) string {
	s := strings.TrimSpace(line)
	for _, p := range []string{"- ", "* ", "• "} {
		s = strings.TrimPrefix(s, p)
	}
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "none") {
		return ""
	}
	return s
}

func normDecision(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// decisionLogCap bounds the file so a very long project cannot grow it without
// limit; the most recent decisions are the ones worth keeping.
const decisionLogCap = 500

const decisionLogHeader = "# Decision log\n\n" +
	"Durable decisions and their rationale, recorded automatically when the conversation is compacted. " +
	"Read on demand; settled decisions stay settled unless the user reopens them.\n\n"

// appendDecisionLog merges a summary's DECISIONS section into the workdir's log,
// deduplicating by normalized text so repeated folds do not pile up the same
// choice. It is best-effort: the caller logs a failure and the fold still lands.
func appendDecisionLog(workdir, block string) error {
	if strings.TrimSpace(block) == "" {
		return nil
	}
	path := decisionLogPath(workdir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// The read-modify-write below must be atomic across processes: two sessions
	// folding at once would otherwise each read the same old file and the second
	// write would drop the first's decisions. Best-effort still applies — a lock
	// we cannot take in time is logged by the caller and the fold is not undone.
	release, err := acquireFileLock(decisionLogLockPath(workdir), 5*time.Second, 30*time.Second)
	if err != nil {
		return err
	}
	defer release()

	existing, _ := os.ReadFile(path)
	var bullets []string
	seen := map[string]bool{}
	add := func(text string) {
		k := normDecision(text)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		bullets = append(bullets, text)
	}
	for _, ln := range strings.Split(string(existing), "\n") {
		if t := fileBullet(ln); t != "" {
			add(t)
		}
	}
	before := len(bullets)
	for _, ln := range strings.Split(block, "\n") {
		if t := blockEntry(ln); t != "" {
			add(t)
		}
	}
	if len(bullets) == before {
		return nil // nothing new; leave the file untouched
	}
	if len(bullets) > decisionLogCap {
		bullets = bullets[len(bullets)-decisionLogCap:]
	}

	var b strings.Builder
	b.WriteString(decisionLogHeader)
	for _, t := range bullets {
		b.WriteString("- ")
		b.WriteString(t)
		b.WriteString("\n")
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// decisionLogPointer builds the resident index: enough to know the log exists and
// what it covers, never the full rationale. The body is a read tool call away.
// Returns "" when there is no log yet, so a fresh project pays nothing.
func decisionLogPointer(workdir string) string {
	data, err := os.ReadFile(decisionLogPath(workdir))
	if err != nil || len(data) == 0 {
		return ""
	}
	var bullets []string
	for _, ln := range strings.Split(string(data), "\n") {
		if t := fileBullet(ln); t != "" {
			bullets = append(bullets, t)
		}
	}
	if len(bullets) == 0 {
		return ""
	}
	idx := bullets
	if len(idx) > 12 {
		idx = idx[len(idx)-12:]
	}
	var b strings.Builder
	b.WriteString("<decision_log>\n")
	fmt.Fprintf(&b, "This project keeps a durable decision log at .copher/decisions.md (%d decisions), written automatically when the conversation is compacted so it survives context loss. The lines below are only an index; use the read tool on that path when you need the rationale behind a past choice. Treat settled decisions as decided unless the user reopens them, and verify against the repository before acting — a decision may be stale.\n", len(bullets))
	for _, t := range idx {
		b.WriteString("- ")
		b.WriteString(clipRunes(t, 200))
		b.WriteString("\n")
	}
	b.WriteString("</decision_log>")
	return b.String()
}
