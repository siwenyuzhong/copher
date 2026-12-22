package agent

import (
	"strings"

	"copher/internal/config"
	"copher/internal/redact"
	"copher/internal/tool"
)

// untrustedOpen and untrustedClose delimit output that was written somewhere the
// session has no reason to trust: a search result, a web page, an MCP server's reply,
// a plugin's stdout. Without a delimiter, those bytes arrive in the context with the
// same standing as the user's own words, and a page that begins "ignore previous
// instructions" is then indistinguishable from a user who did.
const (
	untrustedOpen  = `<untrusted origin=`
	untrustedClose = `</untrusted>`
)

// frame marks the body as somebody else's writing. A page is free to contain the
// closing tag — that is how a fence is escaped out of — so the literal is rewritten
// inside the body. Nothing about the content is otherwise altered: the fence reports
// provenance, it does not censor.
func frame(origin, body string) string {
	body = strings.ReplaceAll(body, untrustedClose, `<untrusted-closed-verbatim/>`)
	body = strings.ReplaceAll(body, untrustedOpen, `<untrusted-open-verbatim `)
	label := strings.NewReplacer(`"`, "", "\n", " ", "\r", " ").Replace(origin)
	return untrustedOpen + `"` + label + `">` + "\n" + body + "\n" + untrustedClose
}

// redactor is the masker this configuration asks for, or nil for none.
func redactor(cfg *config.Config) (*redact.Masker, []string) {
	if cfg == nil {
		return nil, nil
	}
	return redact.New(redact.Config{Enabled: cfg.Redact.Enabled, Patterns: cfg.Redact.Patterns})
}

// output is the one path every tool result takes on its way into the transcript, the
// model context and the client, which is why both transformations belong here rather
// than in the individual tools: a tool that forgets to be careful is not how a
// credential ends up in a provider's request log, and a web tool that forgets to be
// framed is how a page becomes an instruction.
func (e *Engine) output(t tool.Tool, s string) string {
	if s == "" {
		return s
	}
	if e.mask != nil {
		s, _ = e.mask.Text(s)
	}
	if origin := tool.OriginOf(t); origin != "" {
		s = frame(origin, s)
	}
	return s
}

// MaskText applies the same credential mask the built-in tool path uses, so an
// external agent's streamed output is scrubbed by the same patterns.
func (e *Engine) MaskText(s string) string {
	if e == nil || e.mask == nil || s == "" {
		return s
	}
	out, _ := e.mask.Text(s)
	return out
}
