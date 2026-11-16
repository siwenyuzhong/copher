package httpapi

import (
	"net/http"

	"copher/internal/store"
)

// The sidebar's marks: which sessions sit on top and which are filed away. These
// are the two session facts that are not about the session, so they live in their
// own table and their own endpoints rather than in the session json the actor owns
// — see internal/store/views.go for what would go wrong the other way.

func (s *Server) listSessionViews(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Store.ListSessionViews(r.Context(), s.tenant(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []store.SessionView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"views": list})
}

// patchSessionView sets either mark. A field left out stays as it was, so the two
// buttons in the sidebar cannot tread on each other.
func (s *Server) patchSessionView(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	var in struct {
		Pinned   *bool `json:"pinned"`
		Archived *bool `json:"archived"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if in.Pinned == nil && in.Archived == nil {
		s.bad(w, "nothing to change: pass pinned and/or archived")
		return
	}
	view, err := s.d.Store.SetSessionView(r.Context(), r.PathValue("id"), in.Pinned, in.Archived)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
