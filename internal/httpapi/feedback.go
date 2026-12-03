package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"copher/internal/config"
	"copher/internal/feedback"
)

var errFeedbackConsentRequired = errors.New("feedback: consent is required")

// The feedback endpoints are the user-controlled side of defect reporting. Listing
// local reports is always available — the user can see what retro wrote without
// sending anything. Sending is a separate action and stays subject to every gate in
// feedback.Send, so a stray click cannot turn on network traffic.

func (s *Server) registerFeedback(m *http.ServeMux) {
	m.HandleFunc("GET /api/feedback", s.listFeedback)
	m.HandleFunc("POST /api/feedback/send", s.sendFeedback)
	m.HandleFunc("PATCH /api/feedback/consent", s.setFeedbackConsent)
}

func (s *Server) listFeedback(w http.ResponseWriter, r *http.Request) {
	reports, err := feedback.List(s.d.Cfg.Workdir)
	if err != nil {
		s.fail(w, err)
		return
	}
	if reports == nil {
		reports = []feedback.Report{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reports":   reports,
		"enabled":   s.d.Cfg.Feedback.Enabled,
		"consent":   s.d.Cfg.Feedback.Consent,
		"redact":    s.d.Cfg.Feedback.Redact,
		"canSend":   feedback.CanSend(s.d.Cfg.Feedback) == "",
		"blockedBy": feedback.CanSend(s.d.Cfg.Feedback),
	})
}

func (s *Server) setFeedbackConsent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Consent *bool `json:"consent"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Consent == nil {
		s.fail(w, errFeedbackConsentRequired)
		return
	}
	path, err := config.SaveFeedbackConsent(s.d.Cfg, *in.Consent)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"consent": *in.Consent, "path": path})
}

func (s *Server) sendFeedback(w http.ResponseWriter, r *http.Request) {
	n, err := feedback.Send(r.Context(), s.d.Cfg.Workdir, s.d.Cfg.Feedback, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": n})
}
