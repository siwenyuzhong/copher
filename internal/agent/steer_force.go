package agent

import (
	"context"
	"errors"
	"time"

	"copher/internal/core"
)

// errSteerForced is the cancellation cause of work cut short because a prompt
// handed to the running turn went unread for limits.steerForceAfter. It must not
// be confused with a person pressing stop: one is the turn obeying a message,
// the other is the turn being ended, and the transcript says different things
// about each.
var errSteerForced = errors.New("steer went unread")

// steerForce is one piece of work's watchdog: it waits until a steer is
// outstanding, gives the turn the configured window to read it at its next
// boundary, and cancels if the window runs out with the message still unread.
//
// Steering is read at a step boundary, and one long stream — or one delegated
// task — owns a boundary for as long as it likes. So a person who interjects can
// wait out an answer nobody asked for, invisibly from the inside, because the
// turn is busy doing exactly what it was told to do. Waiting it out is the one
// failure speaking louder cannot fix, which is why the work that cannot reach
// the message gets stopped instead.
//
// done is the caller's cancellation (the step's stream, one tool call), so the
// goroutine leaves when the work it guards is over. wake and waiting come from
// the host; with no way to tell when the message arrived, the window is measured
// from the wake, which is later than the keystroke and never earlier. forceNow,
// when non-nil, is the 「立即」 door: a closed channel cuts the work at once
// (after the same re-check that the timed path makes), without waiting out the
// window. A nil channel blocks forever in the select, leaving the timed path as
// the only force.
func steerForce(done <-chan struct{}, force time.Duration, wake func() <-chan struct{}, waiting func() (time.Time, bool), forceNow func() <-chan struct{}, cancel context.CancelCauseFunc) {
	go func() {
		seen := false
		for {
			var fn <-chan struct{}
			if forceNow != nil {
				fn = forceNow()
			}
			wait := force
			if waiting != nil {
				if at, ok := waiting(); ok {
					seen = true
					// The wait a person feels starts at their keystroke, not at
					// the moment this happened to look: a steer that arrived
					// while the previous step's tools were running has already
					// spent part of its patience.
					wait -= time.Since(at)
				}
			}
			if !seen {
				if wake == nil {
					return
				}
				select {
				case <-done:
					return
				case <-wake():
					seen = true
					continue
				case <-fn:
					// A force arrived before this watchdog saw a steer. If one is
					// waiting now, fall through to the cut; otherwise keep listening.
					if waiting != nil {
						if _, ok := waiting(); ok {
							seen = true
							continue
						}
					}
					continue
				}
			}
			if wait < 0 {
				wait = 0
			}
			timer := time.NewTimer(wait)
			select {
			case <-done:
				timer.Stop()
				return
			case <-fn:
				timer.Stop()
				if waiting != nil {
					if _, ok := waiting(); !ok {
						// Read at a boundary after all — never cut a step for a
						// message that has been answered.
						seen = false
						continue
					}
				}
				cancel(errSteerForced)
				return
			case <-timer.C:
			}
			if waiting != nil {
				if _, ok := waiting(); !ok {
					// The turn read it at a boundary after all. Nothing is being
					// ignored now, so go back to listening rather than cancelling
					// a step for a message that has been answered.
					seen = false
					continue
				}
			}
			cancel(errSteerForced)
			return
		}
	}()
}

// steerForceWatch gives this step's model request a context that a person can
// still reach. The tools of the step run under the turn's own context, so a
// forced adoption stops the answer nobody wants without cancelling calls that
// are already doing the work the last answer asked for.
func (e *Engine) steerForceWatch(ctx context.Context, h core.Host) (askCtx context.Context, stop func()) {
	askCtx, cancel := context.WithCancelCause(ctx)
	stop = func() { cancel(nil) }
	if e.cfg.Limits.SteerForce <= 0 {
		return askCtx, stop
	}
	peek, isPeek := h.(core.SteerPeek)
	sw, isWatch := h.(core.SteerWatch)
	if !isPeek || !isWatch {
		return askCtx, stop
	}
	var forceNow func() <-chan struct{}
	if sf, ok := h.(core.SteerForcer); ok {
		forceNow = sf.SteerForceNow
	}
	steerForce(askCtx.Done(), e.cfg.Limits.SteerForce, sw.SteerWake, steerArrival(peek), forceNow, cancel)
	return askCtx, stop
}

// steerArrival turns a host's waiting prompts into the one fact forcing needs:
// whether a message is unread, and since when.
func steerArrival(peek core.SteerPeek) func() (time.Time, bool) {
	return func() (time.Time, bool) {
		st := peek.Steers()
		if len(st) == 0 || st[0].ArrivedAt.IsZero() {
			return time.Time{}, false
		}
		return st[0].ArrivedAt, true
	}
}

// steerWasForced says whether this step ended because a steer waited too long.
// The turn context has to be alive for that to be true: a session that was
// stopped, or a turn whose deadline passed, owns the cancellation instead, and
// its words are the ones the transcript should keep.
func steerWasForced(askCtx, ctx context.Context) bool {
	return ctx.Err() == nil && errors.Is(context.Cause(askCtx), errSteerForced)
}

// adoptForcedSteer closes a step that was cut short for a steer: what streamed
// out is filed without an error, the calls it had asked for are marked as never
// run — so the model cannot read a silent tool as a successful one — the waiting
// is recorded, and the prompts go in before the next request is assembled.
//
// asst is nil when the request never opened, which leaves nothing to file and
// only the message to read.
func (e *Engine) adoptForcedSteer(ctx context.Context, h core.Host, asst *core.Message, agentName, model string) {
	waited := time.Duration(0)
	if peek, ok := h.(core.SteerPeek); ok {
		if at, ok := steerArrival(peek)(); ok {
			waited = time.Since(at).Round(time.Second)
		}
	}
	messageID := ""
	if asst != nil {
		for _, p := range asst.Parts {
			if p == nil || p.Type != core.PartTool || p.Tool == nil {
				continue
			}
			if p.Tool.Output != "" || p.Tool.Error != "" {
				continue
			}
			setToolError(p, "插话已强制采纳，这一步被中断，本调用没有执行。")
		}
		asst.CompletedAt = time.Now().UTC()
		h.UpdateMessage(asst)
		messageID = asst.ID
	}
	e.saveSteerForced(h, messageID, waited)
	e.injectSteers(ctx, h, agentName, model)
}

// saveSteerForced is the one durable record of a forced adoption: the work that
// was ended so a message could be read, and the wait that made ending it right.
// Both doors that force — a step's stream and a call that held steering — say it
// through here, so an interface has exactly one thing to render.
func (e *Engine) saveSteerForced(h core.Host, messageID string, waited time.Duration) {
	h.Save(core.EvSteerForced, map[string]any{
		"sessionID": h.ID(), "messageID": messageID, "waitedMS": waited.Milliseconds(),
	})
}
