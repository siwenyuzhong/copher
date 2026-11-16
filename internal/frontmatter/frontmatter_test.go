package frontmatter

import "testing"

// Skills, commands and agents all read their header through this one function, so a
// file that is not split the way every caller expects shows up as a silently missing
// description in three places at once.
func TestParseSplitsHeaderFromBody(t *testing.T) {
	front, body, ok := Parse("---\nname: pdf\ndescription: Reads PDFs\n---\n# PDF\n\nUse it on demand.\n")
	if !ok {
		t.Fatal("a closed header must be recognised")
	}
	if front != "\nname: pdf\ndescription: Reads PDFs" {
		t.Fatalf("front = %q", front)
	}
	if body != "# PDF\n\nUse it on demand.\n" {
		t.Fatalf("body = %q", body)
	}
}

func TestParseReportsNoHeaderRatherThanGuessing(t *testing.T) {
	// An unterminated fence is a markdown file that happens to start with three
	// dashes, not a header that got cut off: the whole text has to stay the body,
	// because losing the body is how a skill becomes an empty instruction.
	for _, text := range []string{
		"",
		"# Just a heading\n",
		"---\nname: never closed\n",
		"----\nname: a rule, not a fence\n----\n",
		"Text before ---\nname: x\n---\n",
	} {
		front, body, ok := Parse(text)
		if ok || front != "" || body != text {
			t.Fatalf("Parse(%q) = (%q, %q, %v), want no header and the whole text as body", text, front, body, ok)
		}
	}
}

func TestParseTrimsTheBlankLineBetweenFenceAndBody(t *testing.T) {
	_, body, ok := Parse("---\nname: x\n---\n\nbody starts here\n")
	if !ok {
		t.Fatal("header not recognised")
	}
	if body != "body starts here\n" {
		t.Fatalf("body = %q, want the leading blank lines trimmed", body)
	}
}

// An empty header is legal — "---\n---\n" — and must not swallow the body, and a
// header-only file has an empty body rather than a missing one.
func TestParseEmptyShapes(t *testing.T) {
	front, body, ok := Parse("---\n---\nbody\n")
	if !ok || front != "" || body != "body\n" {
		t.Fatalf("Parse(empty header) = (%q, %q, %v)", front, body, ok)
	}
	front, body, ok = Parse("---\nname: x\n---\n")
	if !ok || front != "\nname: x" || body != "" {
		t.Fatalf("Parse(header only) = (%q, %q, %v)", front, body, ok)
	}
}
