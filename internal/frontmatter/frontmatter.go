// Package frontmatter splits the leading YAML header from a markdown file. Every
// markdown format the config directories hold — skills, commands, agents — reads
// its header through this one parser so they cannot drift apart.
package frontmatter

import "strings"

// Parse returns the header text and the body. ok is false when the file carries
// no header, in which case the whole text is the body.
func Parse(text string) (front, body string, ok bool) {
	// The opening fence is a line of exactly three dashes. A longer rule — markdown's
	// own separator — must not be read as a header, or a document that opens with one
	// loses everything up to its next "---" to a header that was never there.
	line, _, _ := strings.Cut(text, "\n")
	if strings.TrimRight(line, " \t\r") != "---" {
		return "", text, false
	}
	rest := strings.TrimPrefix(text, "---")
	i := strings.Index(rest, "\n---")
	if i < 0 {
		return "", text, false
	}
	return rest[:i], strings.TrimLeft(rest[i+4:], "\n"), true
}
