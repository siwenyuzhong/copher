package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

// The desktop shell loads this server's page into a webview that has been given IPC
// permissions, so script injected into the page here reaches further than script
// injected into a browser tab would. A policy is therefore written for the page this
// binary actually serves and nothing else: the web build is a static export whose
// bootstrap inline scripts are part of the generator's output, and whose styles are
// inlined by React, so those two 'unsafe-inline' entries describe a constraint rather
// than a shortcut.
//
// It goes out as Report-Only. Every rule here would be the first time anybody had
// measured what the UI actually loads — a remote avatar, a worker blob, a font from
// somewhere — and a policy that breaks the page to make a point is not a security
// feature. The reports land at /api/csp-report and are written to the log; making the
// header enforcing is a one-word change once a build has been watched being clean.
const cspDocument = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; " +
	"font-src 'self' data:; " +
	"connect-src 'self' ws: wss:; " +
	"worker-src 'self' blob:; " +
	"frame-ancestors 'none'; " +
	"base-uri 'none'; " +
	"form-action 'self'; " +
	"object-src 'none'; " +
	"report-uri /api/csp-report"

const cspHeader = "Content-Security-Policy-Report-Only"

// setCSP labels an HTML document response. It is called where a page's bytes are
// written instead of from middleware because the responses it needs to cover are three
// separate writes, and a wrapper around every response would have to reimplement
// Flusher for the event stream to avoid breaking it.
func setCSP(w http.ResponseWriter) {
	w.Header().Set(cspHeader, cspDocument)
}

// cspLogged caps how many distinct violations one process writes to the log. The
// intake is unauthenticated by necessity — a browser posts a report with no header of
// its own to attach one to — so on a public bind an attacker who could make the page
// violate a rule would otherwise grow the map, and the log, without limit.
const cspLogged = 100

// cspState remembers which reports have already been written. A browser resends an
// identical violation on every navigation, and one line per navigation would bury the
// thing worth reading in the noise of it.
type cspState struct {
	mu     sync.Mutex
	seen   map[string]bool
	logged int
}

// isFirst reports whether this violation has been written before, and whether this
// process still has room in its budget for writing it.
func (c *cspState) isFirst(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	if c.seen[key] {
		return false
	}
	if c.logged >= cspLogged {
		return false
	}
	c.seen[key] = true
	c.logged++
	return true
}

// cspReport takes what a browser posts about a violation and says it in the log.
// report-uri carries an object wrapped in "csp-report"; report-to sends the same
// fields bare, so both shapes are read and neither is insisted upon.
func (s *Server) cspReport(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reading the report: " + err.Error()})
		return
	}
	var msg struct {
		Fields map[string]any `json:"csp-report"`
	}
	fields := map[string]any{}
	if json.Unmarshal(raw, &msg) == nil && msg.Fields != nil {
		fields = msg.Fields
	} else {
		_ = json.Unmarshal(raw, &fields)
	}
	// The names differ per browser: Chrome writes blocked-url, Firefox blocked-uri.
	field := func(names ...string) string {
		for _, n := range names {
			if v, ok := fields[n].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	directive := field("violated-directive", "effective-directive")
	blocked := field("blocked-url", "blocked-uri", "referrer")
	if directive == "" && blocked == "" {
		// A body that is not a report is still a body that was sent here, and the
		// answer a reporter can drop on the floor is the answer for all of them.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The page's own URL is the useful half of "which build did this happen in", and
	// the file that held the script is where the fix goes.
	key := directive + "|" + blocked + "|" + field("document-url")
	if s.csp.isFirst(key) {
		s.d.Log.Warn("a content security policy violation was reported",
			"directive", directive,
			"blocked", blocked,
			"document", field("document-url"),
			"script", field("script-url", "source-file"))
	}
	w.WriteHeader(http.StatusNoContent)
}
