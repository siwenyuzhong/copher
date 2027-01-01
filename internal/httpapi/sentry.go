package httpapi

import (
	"net/http"

	"copher/internal/core"
)

// sentryUserID is the account filter for the sentry trail: a logged-in non-admin
// reads only rows about their own sessions plus the ownerless ones; admin and
// account-less credentials read everything.
func sentryUserID(r *http.Request) string {
	if u, ok := userFromRequest(r); ok && u.Username != "admin" {
		return u.ID
	}
	return ""
}

// The sentry endpoints are the bot seen from outside: whether it is on, what its
// last pass saw, and the trail of every conversation it picked up.
//
// The trail is read from the store rather than from the runner's memory, for the
// same reason it is written there: "what did it do while I was away" is a question
// asked after a restart at least as often as during one run. A panel that only knew
// what this process had done would answer a shorter question.

// sentryState is GET /api/sentry: the switch, the bounds, the last pass and the
// trail together, because the panel draws all of it at once.
func (s *Server) sentryState(w http.ResponseWriter, r *http.Request) {
	events, err := s.d.Store.ListSentryEvents(r.Context(), s.tenant(r), sentryUserID(r), 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	if events == nil {
		events = []core.SentryEvent{}
	}
	out := map[string]any{"events": events}
	if s.d.Sentry != nil {
		cfg := s.d.Sentry.Config()
		last := s.d.Sentry.Last()
		out["enabled"] = cfg.Enabled
		out["tick"] = cfg.Tick.String()
		out["cooldown"] = cfg.Cooldown.String()
		out["maxNudges"] = cfg.MaxNudges
		out["last"] = last
	} else {
		// Everything the panel needs to draw itself in its "unavailable" shape. A
		// nil runner is a server built without the bot, not an error: saying so lets
		// the panel explain itself instead of showing an empty list.
		out["enabled"] = false
		out["available"] = false
	}
	writeJSON(w, http.StatusOK, out)
}

// patchSentry is PATCH /api/sentry: only the switch. The bounds are deployment
// settings, and a panel that could change the clock at runtime would be a second
// source for a number the config file already owns.
func (s *Server) patchSentry(w http.ResponseWriter, r *http.Request) {
	if s.d.Sentry == nil {
		s.bad(w, "the sentry bot is not available")
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		s.bad(w, "nothing to change")
		return
	}
	s.d.Sentry.SetEnabled(r.Context(), *in.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"enabled": *in.Enabled})
}

// sentryRun is POST /api/sentry/run: one pass now, instead of waiting for the next
// tick. It answers with what the pass saw, which is the only way a person can check
// the bot is looking at the right thing without reading the log.
func (s *Server) sentryRun(w http.ResponseWriter, r *http.Request) {
	if s.d.Sentry == nil {
		s.bad(w, "the sentry bot is not available")
		return
	}
	rep := s.d.Sentry.Pass(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"report": rep})
}

// sentryForSession is GET /api/sessions/{id}/sentry: the rows this bot wrote about
// one conversation. The panel's session view wants them beside the task list, and
// filtering the whole trail in the browser would page it through unrelated rows.
func (s *Server) sentryForSession(w http.ResponseWriter, r *http.Request) {
	all, err := s.d.Store.ListSentryEvents(r.Context(), s.tenant(r), sentryUserID(r), 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	id := r.PathValue("id")
	out := []core.SentryEvent{}
	for _, e := range all {
		if e.SessionID == id {
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// deleteSentryEvent removes one row from the trail. The id lives in the path and
// the tenant comes from the key or query, so a scoped key cannot reach another
// project's record by guessing its id.
func (s *Server) deleteSentryEvent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.d.Store.DeleteSentryEvent(r.Context(), s.tenant(r), id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}
