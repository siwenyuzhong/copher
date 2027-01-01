package httpapi

import (
	"errors"
	"net/http"
	"time"

	"copher/internal/core"
	"copher/internal/job"
	"copher/internal/store"
)

// The job endpoints are the schedule seen from outside: what is planned, what ran,
// and what firing it looks like right now.
//
// A job belongs to a project the same way a session does, so the same rule applies
// here: a client that names a project only ever sees and touches that project's
// schedule, and "*" is the one query that asks for every tenant. The desktop and web
// panels do ask for it, because one database holds the schedule of every workspace
// the person has opened and an empty panel is read as "nothing is scheduled" rather
// than "nothing here": the rows carry the directory they fire in, which is what a
// listing labels them with. A key scoped to one tenant gets a 403 for the same query,
// and the panel falls back to its own project.

// derefStr and derefInt read the two kinds of optional field a PATCH may carry: a
// nil means "leave it alone", which for a schedule is a different sentence from "".
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// ownJob reads one job and refuses a request aimed at another tenant's schedule.
// On top of the tenant rule sits the user rule: a logged-in account only touches
// jobs it created, and the account named admin sees them all. A master token or
// a tenant key carries no account and keeps the old visibility, as does a row
// that predates the user_id column (empty owner) — those were nobody's and
// therefore everybody's.
func (s *Server) ownJob(w http.ResponseWriter, r *http.Request) (core.Job, bool) {
	if s.d.Jobs == nil {
		s.bad(w, "the scheduler is not available")
		return core.Job{}, false
	}
	j, err := s.d.Store.GetJob(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return core.Job{}, false
	}
	if !s.sameTenant(r, j.ProjectID) {
		// Another tenant's job does not exist as far as this request is concerned:
		// saying so would confirm which ids are in use.
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return core.Job{}, false
	}
	if !s.canSeeJob(r, j) {
		// Same answer as the tenant miss: a foreign user's job id is not confirmed
		// to exist.
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return core.Job{}, false
	}
	return j, true
}

// canSeeJob reports whether this request's account may see one job. See ownJob
// for the whole rule; this half is the user dimension only.
func (s *Server) canSeeJob(r *http.Request, j core.Job) bool {
	if j.UserID == "" {
		return true // a job from before isolation, or a master token's: nobody's row
	}
	u, ok := userFromRequest(r)
	if !ok {
		return true // no account behind the credential (master token / key): old behaviour
	}
	return u.Username == "admin" || u.ID == j.UserID
}

// jobOwnerID is the account a new job is attributed to, empty when the request
// has no account behind it.
func jobOwnerID(r *http.Request) string {
	if u, ok := userFromRequest(r); ok {
		return u.ID
	}
	return ""
}

// listJobs reads the schedule straight from the store, so it answers even where
// nothing is firing: a schedule is a thing you can look at, not only a thing that runs.
// Jobs are filtered to the account's own rows unless the account is admin; rows
// without an owner are common property and stay in every list.
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.d.Store.ListJobs(r.Context(), s.tenant(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	u, hasUser := userFromRequest(r)
	isAdmin := hasUser && u.Username == "admin"
	if hasUser && !isAdmin {
		own := make([]core.Job, 0, len(jobs))
		for _, j := range jobs {
			if j.UserID == "" || j.UserID == u.ID {
				own = append(own, j)
			}
		}
		jobs = own
	}
	if jobs == nil {
		jobs = []core.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *Server) createJob(w http.ResponseWriter, r *http.Request) {
	if s.d.Jobs == nil {
		s.bad(w, "the scheduler is not available")
		return
	}
	var in struct {
		Cron      string `json:"cron"`
		Prompt    string `json:"prompt"`
		SessionID string `json:"sessionID"`
		Mode      string `json:"mode"`
		Agent     string `json:"agent"`
		Model     string `json:"model"`
		Workdir   string `json:"workdir"`
		CatchUp   string `json:"catchUp"`
		MaxMissed *int   `json:"maxMissed"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if in.Mode != "" && !core.ModeValid(in.Mode) {
		s.bad(w, "unknown permission mode "+in.Mode)
		return
	}
	// A job outlives the process that wrote it and fires with nobody watching, so a
	// ref that does not resolve has to be refused here rather than at the next tick.
	if in.Model != "" {
		if _, ok := s.d.Providers.Model(in.Model); !ok {
			s.bad(w, "unknown model "+in.Model)
			return
		}
	}
	if !job.ValidCatchUp(in.CatchUp) {
		s.bad(w, "unknown catch-up policy "+in.CatchUp+" (collapse, last, all, none)")
		return
	}
	project := s.d.Cfg.Project
	if sc := scopeOf(r); sc.project != "" {
		project = sc.project
	}
	j, err := s.d.Jobs.Create(r.Context(), core.Job{
		Cron:      in.Cron,
		Prompt:    in.Prompt,
		SessionID: in.SessionID,
		Mode:      in.Mode,
		Agent:     in.Agent,
		Model:     in.Model,
		Workdir:   in.Workdir,
		ProjectID: project,
		UserID:    jobOwnerID(r),
		CatchUp:   in.CatchUp,
		MaxMissed: derefInt(in.MaxMissed),
	}, time.Now())
	if err != nil {
		if errors.Is(err, job.ErrBadSpec) || errors.Is(err, job.ErrNoPrompt) {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, j)
}

// updateJob changes the schedule, the prompt, or whether it fires at all. Fields
// left out stay as they were.
func (s *Server) updateJob(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownJob(w, r)
	if !ok {
		return
	}
	var in struct {
		Cron      *string `json:"cron"`
		Prompt    *string `json:"prompt"`
		Enabled   *bool   `json:"enabled"`
		CatchUp   *string `json:"catchUp"`
		MaxMissed *int    `json:"maxMissed"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	cron, prompt := derefStr(in.Cron), derefStr(in.Prompt)
	// A patch that names only the missed-firing budget must leave the policy the job
	// already has: an absent field means "unchanged", not "back to the default".
	policy := j.CatchUp
	if in.CatchUp != nil {
		policy = *in.CatchUp
	}
	if in.CatchUp != nil && !job.ValidCatchUp(policy) {
		s.bad(w, "unknown catch-up policy "+policy+" (collapse, last, all, none)")
		return
	}
	if cron == j.Cron && prompt == j.Prompt && in.Enabled == nil && in.CatchUp == nil && in.MaxMissed == nil {
		writeJSON(w, http.StatusOK, j)
		return
	}
	updated, err := s.d.Jobs.Update(r.Context(), j.ID, cron, prompt, in.Enabled)
	if err == nil && (in.CatchUp != nil || in.MaxMissed != nil) {
		// The policy lives beside the schedule rather than in it: changing what a late
		// tick owes does not change when the next one is, so it is a second write with
		// its own validation instead of another argument on Update.
		maxMissed := updated.MaxMissed
		if in.MaxMissed != nil {
			maxMissed = *in.MaxMissed
		}
		updated, err = s.d.Jobs.SetCatchUp(r.Context(), j.ID, policy, maxMissed)
	}
	if err != nil {
		if errors.Is(err, job.ErrBadSpec) || errors.Is(err, job.ErrNoPrompt) || errors.Is(err, store.ErrNotFound) {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownJob(w, r)
	if !ok {
		return
	}
	if err := s.d.Jobs.Delete(r.Context(), j.ID); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": j.ID})
}

// runJob fires one job now and answers with the outcome, which is the whole point of
// the endpoint: a user setting up a schedule wants to see one firing, not wait for
// the next minute that matches.
//
// The run is not cancelled when the request is: the scheduler detaches it, and the
// lease it takes keeps the tick loop off the same job meanwhile.
func (s *Server) runJob(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownJob(w, r)
	if !ok {
		return
	}
	updated, out, err := s.d.Jobs.RunNow(r.Context(), j.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, err)
			return
		}
		// The firing itself failed. The job still recorded what happened, so the
		// answer is the outcome rather than a bare 500.
		writeJSON(w, http.StatusOK, map[string]any{"job": updated, "result": out, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": updated, "result": out})
}
