package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/provider"
)

// The history archive is compaction's external memory: every fold writes the
// summary it produced plus the transcript it replaced to <workdir>/.copher/history/,
// so details older than the rolling summary stay recoverable from disk instead
// of eroding fold by fold. Only a lightweight index is resident in the prompt
// (historyArchivePointer); the bodies are a read tool call away — the same
// progressive disclosure as the decision log.

func historyDir(workdir string) string {
	return filepath.Join(workdir, ".copher", "history")
}

// historyTranscriptCap bounds one archive's transcript on disk. Older bytes are
// not lost: each fold's transcript already carries the previous fold's summary,
// so the archive chain reaches back to the session's start.
const historyTranscriptCap = 400000

// appendHistoryArchive persists one fold and returns the archive's path relative
// to the workdir. Best-effort: the caller logs a failure and the fold still lands.
func appendHistoryArchive(workdir, sessionID string, folded []*core.Message, summary string, kept int) (string, error) {
	dir := historyDir(workdir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	seq := len(historyIndexLines(workdir)) + 1
	now := time.Now().UTC()
	name := fmt.Sprintf("%s-%03d.md", now.Format("20060102-150405"), seq)
	tok := approxTokens(provider.EstimateTokens(summary))

	var b strings.Builder
	fmt.Fprintf(&b, "# Context fold %d · %s\n\n", seq, now.Format("2006-01-02 15:04 UTC"))
	fmt.Fprintf(&b, "- session: %s\n", sessionID)
	fmt.Fprintf(&b, "- folded: %d messages · kept %d verbatim\n", len(folded), kept)
	fmt.Fprintf(&b, "- summary: ~%s tokens\n", tok)
	b.WriteString("\n## Summary\n\n")
	b.WriteString(strings.TrimSpace(summary))
	b.WriteString("\n\n## Folded transcript\n\n")
	b.WriteString(buildTranscript(folded, historyTranscriptCap))
	b.WriteString("\n")
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644); err != nil {
		return "", err
	}

	index := filepath.Join(dir, "INDEX.md")
	old, _ := os.ReadFile(index)
	var ib strings.Builder
	if len(old) == 0 {
		ib.WriteString("# Context archive index\n\nOne line per compaction fold. Read the named file for that fold's summary and the transcript it replaced.\n\n")
	} else {
		ib.Write(old)
		if !strings.HasSuffix(string(old), "\n") {
			ib.WriteString("\n")
		}
	}
	fmt.Fprintf(&ib, "- %s · %s · %d messages · ~%s tokens\n", now.Format("2006-01-02 15:04"), name, len(folded), tok)
	if err := os.WriteFile(index, []byte(ib.String()), 0o644); err != nil {
		return "", err
	}
	return filepath.Join(".copher", "history", name), nil
}

// historyIndexLines reads the archive index's entry lines, oldest first.
func historyIndexLines(workdir string) []string {
	data, err := os.ReadFile(filepath.Join(historyDir(workdir), "INDEX.md"))
	if err != nil {
		return nil
	}
	var out []string
	for _, ln := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "- ") {
			out = append(out, strings.TrimSpace(ln))
		}
	}
	return out
}

// historyArchivePointer builds the resident index: enough to know which folds
// exist and what they cover, never their bodies. Returns "" when nothing was
// archived yet, so a fresh project pays nothing.
func historyArchivePointer(workdir string) string {
	lines := historyIndexLines(workdir)
	if len(lines) == 0 {
		return ""
	}
	idx := lines
	if len(idx) > 6 {
		idx = idx[len(idx)-6:]
	}
	var b strings.Builder
	b.WriteString("<context_archive>\n")
	fmt.Fprintf(&b, "Older conversation history is archived under .copher/history/ (%d folds; index: .copher/history/INDEX.md). Only this index is resident. When you need details older than <conversation_summary> — an earlier decision's exact wording, a file's prior content, a command's full output — read the named archive file with the read tool instead of guessing or asking the user to repeat.\n", len(lines))
	for _, ln := range idx {
		b.WriteString(ln)
		b.WriteString("\n")
	}
	b.WriteString("</context_archive>")
	return b.String()
}

func approxTokens(n int) string {
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}
