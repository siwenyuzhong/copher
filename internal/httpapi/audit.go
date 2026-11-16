package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"copher/internal/core"
)

// The audit trail, read from outside and trimmed by whoever runs the server. Both
// halves are scoped to the tenant the presented key names: a trail that shows
// another project's denials is a leak dressed as observability, and a retention
// decision is the operator's — what one deployment must keep for a year another
// must not keep at all.

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 200)
	if limit > 1000 {
		limit = 1000
	}
	// host=prod-web is that machine's history; host= (present but empty) is every
	// machine's and no local rows. The parameter has to be read from the query
	// rather than inferred from the value, because "the servers" and "everything"
	// are two different questions and only one of them is the default.
	var list []core.Audit
	var err error
	if _, wanted := r.URL.Query()["host"]; wanted {
		list, err = s.d.Store.ListAuditHost(r.Context(), s.tenant(r), strings.TrimSpace(r.URL.Query().Get("host")), limit)
	} else {
		list, err = s.d.Store.ListAudit(r.Context(), s.tenant(r), limit)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []core.Audit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": list})
}

// trimAudit deletes the trail older than the number of days the caller names and
// reports how many rows went. days=0 is "keep nothing": a trail of only this
// week's rows is still a trail the operator can ask to see gone, and a page that
// must wait thirty days before its clear button does anything is a bug report
// waiting to happen.
func (s *Server) trimAudit(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("days"))
	if raw == "" {
		s.bad(w, "days is required")
		return
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		s.bad(w, "days must be a non-negative number of days")
		return
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	n, err := s.d.Store.DeleteAuditBefore(r.Context(), s.tenant(r), cutoff)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}
