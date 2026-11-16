package lsp

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
)

func fileURI(path string) string {
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	return u.String()
}

var languageIDs = map[string]string{
	".go": "go", ".rs": "rust", ".py": "python", ".c": "c", ".h": "c",
	".cpp": "cpp", ".cc": "cpp", ".cxx": "cpp", ".hpp": "cpp", ".hh": "cpp",
	".ts": "typescript", ".tsx": "typescriptreact", ".js": "javascript",
	".jsx": "javascriptreact", ".java": "java", ".rb": "ruby", ".php": "php",
	".swift": "swift", ".kt": "kotlin",
}

func languageID(path string) string {
	if id, ok := languageIDs[strings.ToLower(filepath.Ext(path))]; ok {
		return id
	}
	return "plaintext"
}

// parseSyncKind accepts both shapes of the capability: a bare number, or the
// object with a change field.
func parseSyncKind(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var obj struct {
		Change int `json:"change"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.Change
	}
	return 1
}

// units is the UTF-16 code-unit count LSP uses for character offsets.
func units(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func lineStarts(text string) []int {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// offset maps an LSP position onto a byte index. A character past the end of
// its line clamps, but a line the buffer does not have means the server saw a
// different revision, so ok is false and the caller rejects the edit set.
func offset(text string, p Position) (int, bool) {
	starts := lineStarts(text)
	if p.Line < 0 {
		p.Line = 0
	}
	if p.Line >= len(starts) {
		return 0, false
	}
	// The line's extent stops at its newline.
	end := len(text)
	if nl := strings.IndexByte(text[starts[p.Line]:], '\n'); nl >= 0 {
		end = starts[p.Line] + nl
	}
	line := text[starts[p.Line]:end]
	if p.Character <= 0 {
		return starts[p.Line], true
	}
	seen := 0
	for i, r := range line {
		if seen >= p.Character {
			return starts[p.Line] + i, true
		}
		if r < 0x10000 {
			seen++
		} else {
			seen += 2
		}
	}
	return starts[p.Line] + len(line), true
}

func wholeRange(text string) Range {
	starts := lineStarts(text)
	last := starts[len(starts)-1]
	return Range{
		Start: Position{Line: 0, Character: 0},
		End:   Position{Line: len(starts) - 1, Character: units(text[last:])},
	}
}

// applyEdits rewrites text with the server's edits. They are applied back to
// front so earlier offsets stay valid; a range that does not fit the buffer
// (the server saw a different revision) aborts the whole set.
func applyEdits(text string, edits []TextEdit) (string, bool) {
	if len(edits) == 0 {
		return text, false
	}
	sorted := make([]TextEdit, len(edits))
	copy(sorted, edits)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i].Range.Start, sorted[j].Range.Start
		if a.Line != b.Line {
			return a.Line > b.Line
		}
		return a.Character > b.Character
	})
	out := text
	prevStart := len(out) + 1
	for _, e := range sorted {
		lo, okA := offset(out, e.Range.Start)
		hi, okB := offset(out, e.Range.End)
		if !okA || !okB || hi < lo || hi > prevStart || hi > len(out) {
			return text, false
		}
		out = out[:lo] + e.NewText + out[hi:]
		prevStart = lo
	}
	return out, true
}
