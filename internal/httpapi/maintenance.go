package httpapi

import (
	"errors"
	"net/http"
)

// errCompactBusy is returned when a turn is still open. VACUUM takes an
// exclusive lock, so running it mid-turn would stall every reader and writer
// for the duration — the settings button is deliberately disabled in that
// state, and this guard keeps a direct POST honest too.
var errCompactBusy = errors.New("有任务正在运行，等任务结束后再清理")

// compactDatabase shrinks the database file in place. It refuses while any
// session is mid-turn (running or waiting), then runs one VACUUM. The whole
// operation is operator-triggered and synchronous: the caller waits for the
// response and shows a toast when it completes.
func (s *Server) compactDatabase(w http.ResponseWriter, r *http.Request) {
	open, err := s.d.Store.ListOpenSessions(r.Context(), 1)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(open) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{"error": errCompactBusy.Error()})
		return
	}
	stats, err := s.d.Store.Compact(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	// freed is what the rebuild gave back; the settings page shows it next to
	// the button so "it ran" and "it helped" are the same sentence.
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "freed": stats.Freed})
}
