package vcs

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Three things git describes that this patch dialect cannot carry: a permission, an
// empty file, a binary. They come back as notes rather than being dropped, because a
// session that wrote a picture and then reported nothing changed would be lying.
const (
	noteBinary    = "a binary file changed; its bytes are not in the patch"
	noteMode      = "a file mode changed; the patch carries content, not permissions"
	noteNoNewline = "a new file ends without a newline; applying it adds one"
	noteEmptyFile = "created an empty file"
)

// section is one file's worth of diff, with the body separated from the headers git
// hangs off it.
type section struct {
	kind   string // add, update or delete
	path   string
	body   []string
	binary bool
	mode   bool
	noNL   bool
	added  int
}

// UnifiedToPatch rewrites `git diff` output as the dialect the patch tool reads:
// *** Begin Patch with one Add / Update / Delete File section per file —
// internal/tool/patch.go is what parses it, and it rejects a bare @@ outright.
//
// The two formats already share the body of a hunk, where every line is prefixed
// ' ', '+' or '-', so only the naming changes. The @@ lines are kept on purpose: the
// parser reads one as the end of the hunk before it, and two hunks from opposite ends
// of a file welded into a single sequence match nothing at all.
//
// Paths come out named from `from`, the directory the patch will be applied in. A
// checkout is rooted at the repository and a session at wherever it was opened, so a
// change that starts outside it keeps meaning what a `../` means here instead of
// silently landing on a different file.
func UnifiedToPatch(diff, from string) (string, []string, error) {
	secs, notes, err := parseUnified(diff)
	if err != nil {
		return "", nil, err
	}
	if len(secs) == 0 {
		return "", notes, nil
	}
	var b strings.Builder
	b.WriteString("*** Begin Patch\n")
	for _, s := range secs {
		path := rebase(s.path, from)
		switch s.kind {
		case "add":
			b.WriteString("*** Add File: " + path + "\n")
		case "delete":
			// A delete names the file and that is the whole operation: no body.
			b.WriteString("*** Delete File: " + path + "\n")
			continue
		default:
			b.WriteString("*** Update File: " + path + "\n")
		}
		for _, line := range s.body {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("*** End Patch\n")
	return b.String(), notes, nil
}

// parseUnified splits git's output into per-file sections, keeping what the patch
// dialect needs and reporting what it cannot take.
func parseUnified(diff string) ([]section, []string, error) {
	var (
		secs  []section
		notes []string
		cur   *section
	)
	flush := func() {
		if cur == nil {
			return
		}
		s := *cur
		cur = nil
		switch {
		case s.binary:
			notes = append(notes, noteBinary+": "+s.path)
			return
		case s.kind == "add" && s.added == 0:
			notes = append(notes, noteEmptyFile+": "+s.path)
			return
		case s.path == "":
			notes = append(notes, "a changed file was never named; skipped")
			return
		}
		if s.mode {
			notes = append(notes, noteMode+": "+s.path)
		}
		if s.kind == "add" && s.noNL {
			notes = append(notes, noteNoNewline+": "+s.path)
		}
		if len(s.body) == 0 {
			// A permission was all this section carried: there is nothing to write.
			return
		}
		secs = append(secs, s)
	}
	// A diff ends with a newline, and that terminator is not a line of content:
	// splitting it off would put an empty context line at the end of every section.
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(diff, "\r\n", "\n"), "\n"), "\n")
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			// git names both sides here, and they are the same unless something was
			// renamed — which is refused below. The +++ line refines the one case git
			// spells differently: a file that did not exist before.
			_, after := pathPair(strings.TrimPrefix(line, "diff --git "))
			cur = &section{kind: "update", path: named(after)}
		case cur == nil:
			// A commit header, when one was asked for.
			continue
		case strings.HasPrefix(line, "similarity index "), strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "rename to "):
			return nil, nil, fmt.Errorf("the diff reports a rename, which was not asked for and cannot be patched here")
		case strings.HasPrefix(line, "new file mode "):
			cur.kind = "add"
		case strings.HasPrefix(line, "deleted file mode "):
			cur.kind = "delete"
		case strings.HasPrefix(line, "old mode "), strings.HasPrefix(line, "new mode "):
			cur.mode = true
		case strings.HasPrefix(line, "index "), strings.HasPrefix(line, "GIT binary patch"):
			continue
		case strings.HasPrefix(line, "Binary files "):
			cur.binary = true
		case strings.HasPrefix(line, "--- "):
			// The pre-image name. A deletion spells it /dev/null, which is why the
			// post image is the one worth reading.
			continue
		case strings.HasPrefix(line, "+++ "):
			if p := named(line[4:]); p != "" {
				cur.path = p
			}
		case strings.HasPrefix(line, "@@"):
			if cur.path == "" {
				return nil, nil, fmt.Errorf("a diff section reached a hunk without naming a file")
			}
			// A created file has no hunk to locate — its body is the whole file and
			// the dialect reads an Add File section straight through — so the range
			// that only means "from line zero" is dropped with the headers.
			if cur.kind == "update" {
				cur.body = append(cur.body, line)
			}
		case strings.HasPrefix(line, `\`):
			cur.noNL = true
			cur.body = append(cur.body, line)
		default:
			if strings.HasPrefix(line, "+") {
				cur.added++
			}
			// An unchanged empty line arrives as nothing at all; the dialect wants a
			// space to say "this line is context".
			if line == "" {
				line = " "
			}
			cur.body = append(cur.body, line)
		}
	}
	flush()
	return secs, dedupe(notes), nil
}

// pathPair is the two names git puts on a `diff --git` line.
func pathPair(s string) (string, string) {
	s = strings.TrimPrefix(s, "a/")
	i := strings.Index(s, " b/")
	if i < 0 {
		return s, s
	}
	return s[:i], s[i+3:]
}

// named is a path out of a git header: the a/ or b/ prefix goes, and so does the C
// quoting git puts around a name that would otherwise be ambiguous. /dev/null, which
// stands for the side of a change that does not exist, comes back empty.
func named(s string) string {
	s = strings.TrimSpace(s)
	if s == "/dev/null" || s == "" {
		return ""
	}
	if len(s) > 2 && (s[0] == 'a' || s[0] == 'b') && s[1] == '/' {
		s = s[2:]
	}
	if strings.HasPrefix(s, `"`) {
		if un, err := strconv.Unquote(s); err == nil {
			return un
		}
	}
	return s
}

// rebase names a repository-rooted path from the directory the patch is applied in.
func rebase(p, from string) string {
	if from == "" || from == "." {
		return filepath.ToSlash(p)
	}
	rel, err := filepath.Rel(from, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

func dedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
