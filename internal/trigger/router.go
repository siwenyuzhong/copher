// Package trigger turns external events — webhooks, alerts, CI callbacks — into
// agent work: each event is stored the moment it lands, filtered by the source's
// policy, judged by a small model when the policy says candidate, and delivered
// into a session when the answer is to act.
package trigger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
)

// Store is what the router needs of persistence. A trigger row is written at
// intake and updated at the outcome, so the record is the audit trail.
type Store interface {
	// InsertTriggerIfAbsent keeps one sender's dedup key to one row and answers with
	// the row that stands, plus whether it was already there when this event tried
	// to add it.
	InsertTriggerIfAbsent(ctx context.Context, t core.Trigger) (core.Trigger, bool, error)
	SaveTrigger(ctx context.Context, t core.Trigger) error
	ListTriggers(ctx context.Context, source string, limit int) ([]core.Trigger, error)
	LatestTriggerSession(ctx context.Context, source, thread string) (string, error)
}

// Sessions is the conversation side: the router opens a session for an event it
// acted on and hands the prompt to it. The signatures match session.Manager.
type Sessions interface {
	Create(ctx context.Context, in session.CreateInput) (core.Session, error)
	Prompt(ctx context.Context, sid string, p core.Prompt) error
}

// Decider answers whether one candidate event deserves a turn. The reason is a
// short line for the record, not an error string.
type Decider interface {
	Decide(ctx context.Context, t core.Trigger) (act bool, reason string, err error)
}

// Router ingests events and routes the ones worth acting on.
type Router struct {
	store    Store
	sessions Sessions
	decide   Decider
	cfg      *config.Config
}

func NewRouter(st Store, s Sessions, d Decider, cfg *config.Config) *Router {
	return &Router{store: st, sessions: s, decide: d, cfg: cfg}
}

// Ingest takes one event through its whole life and returns the final record.
//
// The context is detached from cancellation on purpose: the caller is an HTTP
// handler, and a webhook client that hangs up after sending should not leave the
// event half-routed — either the work starts or the record says what stopped it.
//
// An error comes back only when the record itself could not be written. A failed
// judgement or a failed session start is not one: it lands in the row as
// status=error with the reason, so the event is never lost, only answered.
func (r *Router) Ingest(ctx context.Context, t core.Trigger) (core.Trigger, error) {
	ctx = context.WithoutCancel(ctx)

	if t.ID == "" {
		t.ID = id.New("trg")
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	t.Status = core.TriggerReceived
	t.Reason = ""
	t.SessionID = ""
	stored, duplicate, err := r.store.InsertTriggerIfAbsent(ctx, t)
	if err != nil {
		return t, err
	}
	if duplicate {
		// The sender said this event had been here before, and it had. Answering with
		// the record that stands is the whole of idempotency: no second judgement, no
		// second session, and nothing to update, because the row already says what
		// became of the posting that won.
		return stored, nil
	}

	switch r.policy(t.Source) {
	case core.TriggerPolicyIgnore:
		// The source itself said never: no model call, no session.
		t.Status = core.TriggerIgnored
		t.Reason = "策略"
		if err := r.store.SaveTrigger(ctx, t); err != nil {
			return t, err
		}
		return t, nil
	case core.TriggerPolicyAllow:
		return r.route(ctx, t)
	default:
		if r.decide == nil {
			return r.fail(ctx, t, errors.New("no decider configured to judge this event"))
		}
		act, reason, err := r.decide.Decide(ctx, t)
		if err != nil {
			// An unjudgeable event is not a dropped event: error keeps it
			// findable and says why nothing ran.
			return r.fail(ctx, t, err)
		}
		if !act {
			t.Status = core.TriggerIgnored
			t.Reason = reason
			if err := r.store.SaveTrigger(ctx, t); err != nil {
				return t, err
			}
			return t, nil
		}
		t.Reason = reason
		return r.route(ctx, t)
	}
}

// List reads back what happened, newest first.
func (r *Router) List(ctx context.Context, source string, limit int) ([]core.Trigger, error) {
	return r.store.ListTriggers(ctx, source, limit)
}

// policy is the source's configured gate; an unlisted source is a candidate,
// because the whole point of the model is that nobody has to whitelist events
// one source at a time to get anything done.
func (r *Router) policy(source string) string {
	if p, ok := r.cfg.Triggers.Policy[source]; ok {
		return p
	}
	return core.TriggerPolicyCandidate
}

// route delivers the event: the newest acted session for this source+thread when
// there is one, a fresh session otherwise.
func (r *Router) route(ctx context.Context, t core.Trigger) (core.Trigger, error) {
	prompt := core.Prompt{Text: eventText(t), Delivery: "queue"}
	if t.Thread != "" {
		sid, err := r.store.LatestTriggerSession(ctx, t.Source, t.Thread)
		if err != nil {
			// A sticky read that fails is not a reason to refuse the event: the
			// lookup is a convenience, delivery is the job.
			sid = ""
		}
		if sid != "" {
			if err := r.sessions.Prompt(ctx, sid, prompt); err == nil {
				t.Status = core.TriggerActed
				t.SessionID = sid
				return r.finish(ctx, t)
			}
			// The conversation may have been deleted since the last event. The
			// fallback is the new session below, not an error: the event was
			// judged worth acting on, and a vanished inbox does not change that.
		}
	}

	title := "trigger: " + t.Source
	if t.Thread != "" {
		title += "/" + t.Thread
	}
	sess, err := r.sessions.Create(ctx, session.CreateInput{
		Agent: r.cfg.Triggers.Agent,
		Title: title,
		// An empty Location is the workspace default: a trigger is machine
		// traffic on this machine, not somebody's second checkout.
		Location: "",
	})
	if err != nil {
		return r.fail(ctx, t, err)
	}
	if err := r.sessions.Prompt(ctx, sess.ID, prompt); err != nil {
		return r.fail(ctx, t, err)
	}
	t.Status = core.TriggerActed
	t.SessionID = sess.ID
	return r.finish(ctx, t)
}

// finish records the outcome.
func (r *Router) finish(ctx context.Context, t core.Trigger) (core.Trigger, error) {
	if err := r.store.SaveTrigger(ctx, t); err != nil {
		return t, err
	}
	return t, nil
}

// fail records a dead end: the event ran into something that stopped it, and the
// row says what.
func (r *Router) fail(ctx context.Context, t core.Trigger, cause error) (core.Trigger, error) {
	t.Status = core.TriggerError
	t.Reason = cause.Error()
	if err := r.store.SaveTrigger(ctx, t); err != nil {
		return t, err
	}
	return t, nil
}

// eventText stamps the source on the prompt so the model inside the session can
// tell machine traffic from a person typing: the words arrive over an endpoint,
// and nobody on this machine vouched for them.
func eventText(t core.Trigger) string {
	tag := "[trigger:" + t.Source + "]"
	if t.Thread != "" {
		tag = "[trigger:" + t.Source + "/" + t.Thread + "]"
	}
	return fmt.Sprintf("%s\n%s", tag, t.Text)
}
