package tool

import (
	"regexp"
	"strings"
)

// The outline's second source. A language server is the right answer when one covers
// the file, but a model wants an index whether or not gopls is installed — so the
// fallback matches the lines declarations are written on.
//
// It is a scan, not a parser: a name inside a string literal can turn up and an
// unusual spelling can be missed. The tool says so in its answer instead of letting
// the list look as authoritative as the server's.

// outlineRule is one declaration shape. The pattern must carry a (?P<name>) group.
// kind names what to call the match, and the empty kind takes the word the
// (?P<kind>) group caught, which is how `struct` and `enum` share one pattern.
// depth is the name of a group whose length gives the nesting level, for markdown
// headings; without it, the indentation of the line decides.
type outlineRule struct {
	re      *regexp.Regexp
	kind    string
	name    int
	kindAt  int
	depthAt int
}

func orule(re *regexp.Regexp, kind string, depth ...string) outlineRule {
	o := outlineRule{re: re, kind: kind}
	group := func(what string) int {
		i := re.SubexpIndex(what)
		if i < 1 {
			// A table entry with a typo would quietly drop one language's
			// declarations, which is worse than failing to start.
			panic("outline rule /" + re.String() + "/ has no (?P<" + what + ">) group")
		}
		return i
	}
	o.name = group("name")
	if kind == "" {
		o.kindAt = group("kind")
	}
	if len(depth) > 0 {
		o.depthAt = group(depth[0])
	}
	return o
}

// outlineKeywords are the words that read exactly like a declaration but are control
// flow: `if (name) {` in C, `  for (const x of y) {` in TypeScript. A scan that
// reports them as symbols is worse than one that reports nothing, because the model
// aims its next read straight at them.
//
// Only words that open a parenthesis and a block qualify, because those are the only
// ones a shape-matching rule can mistake for a name. The list stops there: `new`,
// `with` and `case` may be control words somewhere, but `fn new` and `fn with` are
// real declarations that a reader came here to find, and a Rust or Java file is where
// those names live.
var outlineKeywords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields("if else elif for while do switch case catch try finally return throw await yield") {
		out[w] = true
	}
	return out
}()

var goOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^func\s+(?:\([^)]*\)\s*)?(?P<name>[A-Za-z_]\w*)`), "func"),
	// Whether a type is a struct or an interface is the reason a file is being
	// opened, so it is worth a second pattern to keep.
	orule(regexp.MustCompile(`^type\s+(?P<name>[A-Za-z_]\w*)\s+(?P<kind>struct|interface)\b`), ""),
	orule(regexp.MustCompile(`^type\s+(?P<name>[A-Za-z_]\w*)`), "type"),
	orule(regexp.MustCompile(`^(?P<kind>const|var)\s+(?P<name>[A-Za-z_]\w*)`), ""),
}

// jsOutlineRules covers JavaScript and TypeScript: the same lines, with types being
// extra text between the name and the value.
var jsOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+(?P<name>[A-Za-z_$]\w*)`), "function"),
	orule(regexp.MustCompile(`^(?:export\s+)?(?:declare\s+)?(?:abstract\s+)?(?P<kind>class|interface|enum)\s+(?P<name>[A-Za-z_$]\w*)`), ""),
	orule(regexp.MustCompile(`^(?:export\s+)?(?:declare\s+)?type\s+(?P<name>[A-Za-z_$]\w*)`), "type"),
	// A binding whose value is a function is a function by anything that matters:
	// `const run = async () => …` and `const run = function (…) …` alike.
	orule(regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+(?P<name>[A-Za-z_$]\w*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*=>|[A-Za-z_$]\w*\s*=>)`), "function"),
	orule(regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+(?P<name>[A-Za-z_$]\w*)\s*[:=]`), "var"),
	// Members keep their indentation, which is what puts them under their class. A
	// signature that wraps onto more lines is missed: the closing bracket has to be on
	// the same line as the name for a scan to read a declaration here, and the
	// semicolon that ends a call is what keeps a body statement out of the list.
	orule(regexp.MustCompile(`^\s+(?:(?:public|private|protected|static|readonly|async|get|set|override|abstract)\s+)*(?P<name>[A-Za-z_$]\w*)\s*(?:<[^<>]*>)?\s*\([^;{}()]*\)\s*(?::[^;{}]*)?\{[^{}]*\}?\s*$`), "method"),
}

// jvmOutlineRules covers Java and Kotlin, whose declarations differ by adjective
// rather than by shape.
var jvmOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^(?:@\w+(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|internal|open|abstract|final|sealed|data|enum|annotation)\s+)*(?:@\s*)?(?P<kind>@interface|class|interface|object|record|trait)\s+(?P<name>[A-Za-z_]\w*)`), ""),
	orule(regexp.MustCompile(`^(?:@\w+(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|internal|open|abstract|final|sealed|data|enum)\s+)*fun\s+interface\s+(?P<name>[A-Za-z_]\w*)`), "interface"),
	orule(regexp.MustCompile(`^(?:@\w+(?:\([^)]*\))?\s+)*(?:(?:public|private|protected|internal|open|final|abstract|override|static|suspend|inline|companion)\s+)*(?P<kind>fun|val|var)\s+(?P<name>[A-Za-z_]\w*)`), ""),
	// A Java method is a type, a name and an argument list, with nothing to key on
	// but that shape; requiring the access modifier is what stops a call inside a
	// body from being listed as a declaration.
	orule(regexp.MustCompile(`^\s*(?:public|private|protected)\s+(?:static\s+)?(?:final\s+)?[\w<>[\].,?]+\s+(?P<name>[A-Za-z_]\w*)\s*\(`), "method"),
}

// cOutlineRules covers the C family, including Objective-C, where a declaration is
// recognised by starting at column zero rather than by a keyword.
var cOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^(?P<kind>class|struct|union|enum)\s+(?P<name>[A-Za-z_]\w*)`), ""),
	orule(regexp.MustCompile(`^namespace\s+(?P<name>[\w:]+)`), "namespace"),
	orule(regexp.MustCompile(`^@(?P<kind>interface|implementation|protocol)\s+(?P<name>[A-Za-z_]\w*)`), ""),
	// A definition at column zero whose bracket is on the same line: the column is
	// what separates `int main(void) {` from a call buried in a body, and the brace
	// may open and close on that very line.
	orule(regexp.MustCompile(`^\S[^(;{]*\s(?P<name>[A-Za-z_~]\w*)\s*\([^;)]*\)?\s*\{[^{}]*\}?\s*$`), "function"),
	// A header declares with a semicolon and no body.
	orule(regexp.MustCompile(`^\S[^(;{]*\s(?P<name>[A-Za-z_~]\w*)\s*\([^;)]*\);`), "prototype"),
}

var shellOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^function\s+(?P<name>[\w-]+)`), "function"),
	orule(regexp.MustCompile(`^(?P<name>[\w-]+)\s*\(\s*\)`), "function"),
}

// sectionRules are the config files, whose outline is the list of section headers.
var sectionRules = []outlineRule{
	orule(regexp.MustCompile(`^\[\[?(?P<name>[\w."'-]+)\]?\]?\s*$`), "section"),
}

var yamlOutlineRules = []outlineRule{
	// A key whose value is on the same line, or a parent key with nothing after the
	// colon. A block scalar (`|` or `>`) holds prose, not the outline.
	orule(regexp.MustCompile(`^\s*-\s+(?P<name>[A-Za-z_][\w.-]*):(?:\s+[^|>]|$)`), "item"),
	orule(regexp.MustCompile(`^\s*(?P<name>[A-Za-z_][\w.-]*):(?:\s+[^|>]|$)`), "key"),
}

// mdOutlineRules: a heading is the outline of a document, and the hashes are its
// nesting. Setext headings (an underline of === or ---) are not matched — a line of
// punctuation under the text is the shape a scan reads as a rule, not as a heading.
var mdOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^(?P<hashes>#{1,6})\s+(?P<name>\S.*?)\s*#*$`), "heading", "hashes"),
}

var sqlOutlineRules = []outlineRule{
	// The name may be quoted with a backtick, a double quote or brackets, which is
	// why this one pattern is written as a quoted string instead of a raw one.
	orule(regexp.MustCompile("(?i)^\\s*CREATE\\s+(?:OR\\s+REPLACE\\s+)?"+
		"(?P<kind>TABLE|VIEW|INDEX|TRIGGER|FUNCTION|PROCEDURE|SCHEMA)\\s+(?:IF\\s+(?:NOT\\s+)?EXISTS\\s+)?"+
		"(?P<name>[\\w.\"`\\[\\]]+)"), ""),
}

// outlineRules is the table the scan consults. An extension that is not here gets no
// fallback: the tool says there are no patterns for it instead of inventing a list
// out of indentation.
var outlineRules = map[string][]outlineRule{
	".go":       goOutlineRules,
	".js":       jsOutlineRules,
	".jsx":      jsOutlineRules,
	".mjs":      jsOutlineRules,
	".cjs":      jsOutlineRules,
	".ts":       jsOutlineRules,
	".tsx":      jsOutlineRules,
	".mts":      jsOutlineRules,
	".cts":      jsOutlineRules,
	".py":       pyOutlineRules,
	".rs":       rsOutlineRules,
	".java":     jvmOutlineRules,
	".kt":       jvmOutlineRules,
	".kts":      jvmOutlineRules,
	".scala":    jvmOutlineRules,
	".c":        cOutlineRules,
	".h":        cOutlineRules,
	".cpp":      cOutlineRules,
	".cc":       cOutlineRules,
	".cxx":      cOutlineRules,
	".hpp":      cOutlineRules,
	".hh":       cOutlineRules,
	".m":        cOutlineRules,
	".mm":       cOutlineRules,
	".sh":       shellOutlineRules,
	".bash":     shellOutlineRules,
	".zsh":      shellOutlineRules,
	".ksh":      shellOutlineRules,
	".toml":     sectionRules,
	".ini":      sectionRules,
	".cfg":      sectionRules,
	".yaml":     yamlOutlineRules,
	".yml":      yamlOutlineRules,
	".md":       mdOutlineRules,
	".markdown": mdOutlineRules,
	".sql":      sqlOutlineRules,
}

var pyOutlineRules = []outlineRule{
	// Indented, because a method is exactly as interesting as the class it sits in
	// and Python puts it one level deeper.
	orule(regexp.MustCompile(`^\s*(?:async\s+)?def\s+(?P<name>[A-Za-z_]\w*)`), "function"),
	orule(regexp.MustCompile(`^\s*class\s+(?P<name>[A-Za-z_]\w*)`), "class"),
	orule(regexp.MustCompile(`^(?P<name>[A-Z][A-Z0-9_]{2,})\s*(?::[^=]*)?=`), "constant"),
}

var rsOutlineRules = []outlineRule{
	orule(regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:unsafe\s+)?(?:async\s+)?fn\s+(?P<name>[A-Za-z_]\w*)`), "fn"),
	orule(regexp.MustCompile(`^macro_rules!\s*(?P<name>[A-Za-z_]\w*)`), "macro"),
	orule(regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?P<kind>struct|enum|union|trait|impl|type|mod)\s+(?P<name>[A-Za-z_]\w*)`), ""),
}

// fenceLine opens or closes a code block, whose contents are another language's
// declarations, not this document's outline.
var fenceLine = regexp.MustCompile("^(```|~~~)")

// hasOutlineRules reports whether an extension has a text fallback at all, which is
// the difference between "this file declares nothing" and "nothing knows how to look
// inside a file like this".
func hasOutlineRules(ext string) bool { return len(outlineRules[ext]) > 0 }

// scanOutline returns the declarations a text scan can find, in the order they
// appear, or nil when the extension has no patterns.
func scanOutline(ext string, lines []string) []outlineEntry {
	rules := outlineRules[ext]
	if len(rules) == 0 {
		return nil
	}
	document := ext == ".md" || ext == ".markdown"
	var out []outlineEntry
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if document && fenceLine.MatchString(trimmed) {
			inFence = !inFence
			continue
		}
		if inFence || outlineNoise(ext, trimmed) {
			continue
		}
		for _, r := range rules {
			m := r.re.FindStringSubmatchIndex(line)
			if m == nil {
				continue
			}
			// A group that did not participate reads back as "", which is a
			// rule the table got wrong rather than a declaration.
			part := func(at int) string {
				if at < 1 || m[2*at] < 0 {
					return ""
				}
				return line[m[2*at]:m[2*at+1]]
			}
			name := part(r.name)
			if name == "" || outlineKeywords[name] {
				break
			}
			kind := r.kind
			if r.kindAt > 0 {
				kind = strings.ToLower(part(r.kindAt))
			}
			depth := indentWidth(line)
			if r.depthAt > 0 {
				depth = max(len(part(r.depthAt))-1, 0)
			}
			out = append(out, outlineEntry{Line: i + 1, Kind: kind, Name: name, Depth: depth})
			break
		}
	}
	if !document {
		// A document says how deep a heading is with its own markers; code only
		// says how many columns it is indented by.
		normalizeDepths(out)
	}
	return out
}

// outlineNoise reports whether a trimmed line is a comment or a preprocessor line,
// and therefore not a declaration. Markdown is the exception: there the leading #
// *is* the outline, so it is the fenced blocks that get skipped instead.
func outlineNoise(ext, trimmed string) bool {
	if trimmed == "" {
		return true
	}
	if ext != ".md" && ext != ".markdown" && strings.HasPrefix(trimmed, "#") {
		return true
	}
	for _, p := range [...]string{"//", "/*", "*", "--", ";"} {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

// indentWidth counts the columns a line is indented by, one per tab. It is a width,
// not a level: only the file's own cheapest indent says what a level costs.
func indentWidth(line string) int {
	w := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\t', ' ':
			w++
		default:
			return w
		}
	}
	return w
}

// normalizeDepths turns those widths into levels by dividing through the cheapest
// indent the scan saw: a two-space TypeScript file and a four-space Python file both
// put a method one level under its class, and that relation is the fact the answer is
// trying to show. A file with no indented declarations has nothing to divide by and
// stays as flat as it was.
func normalizeDepths(entries []outlineEntry) {
	unit := 0
	for _, e := range entries {
		if e.Depth > 0 && (unit == 0 || e.Depth < unit) {
			unit = e.Depth
		}
	}
	if unit == 0 {
		return
	}
	for i := range entries {
		entries[i].Depth = min(entries[i].Depth/unit, 6)
	}
}
