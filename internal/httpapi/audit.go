package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"copher/internal/core"
)

// The audit trail, read from outside and trimmed by whoever runs the server. A
// scoped key is still confined to its own tenant: showing another project's
// denials is a leak dressed as observability. The master token, which owns the
// whole local database, sees every project by default — the desktop operator
// switches workspaces and expects one trail for the machine, not one per folder.
// An explicit projectID narrows the trail back to one tenant.

func (s *Server) auditTenant(r *http.Request) string {
	if sc := scopeOf(r); sc.project != "" {
		return sc.project
	}
	project := r.URL.Query().Get("projectID")
	if project == "" || project == "*" {
		return ""
	}
	return project
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 200)
	if limit > 1000 {
		limit = 1000
	}
	// host=prod-web is that machine's history; host= (present but empty) is every
	// machine's and no local rows. The parameter has to be read from the query
	// rather than inferred from the value, because "the servers" and "everything"
	// are two different questions and only one of them is the default.
	tenant := s.auditTenant(r)
	var list []core.Audit
	var err error
	if _, wanted := r.URL.Query()["host"]; wanted {
		list, err = s.d.Store.ListAuditHost(r.Context(), tenant, strings.TrimSpace(r.URL.Query().Get("host")), limit)
	} else {
		list, err = s.d.Store.ListAudit(r.Context(), tenant, limit)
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
	n, err := s.d.Store.DeleteAuditBefore(r.Context(), s.auditTenant(r), cutoff)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}
