package agent

import (
	"context"
	"errors"
	"sync"
)

// errUserKilled is the cause a call dies from when the person watching the
// session presses that call's stop button. It belongs next to the turn-wide
// Interrupt because it is the smaller door the interface kept needing: a model
// that pointed a glob at the home directory is worth stopping while the turn
// keeps its footing — the person ends one call, not the answer.
var errUserKilled = errors.New("ended by user")

// toolKills tracks the calls this engine is running right now, keyed by
// session and callID, so an interface can end one of them without ending the
// turn. The registry lives exactly as long as the call: register hands back the
// release, and a stale callID answers as a refusal rather than cancelling
// whoever happens to hold that name next.
// killSet is one session's running calls. It is a pointer holder so a release
// can tell "this map is still the session's" from "a newer call already
// replaced it" — maps themselves cannot be compared.
type killSet struct {
	calls map[string]context.CancelCauseFunc
}

type toolKills struct {
	mu sync.Mutex
	m  map[string]*killSet
}

func (k *toolKills) register(sessionID, callID string, cancel context.CancelCauseFunc) func() {
	if sessionID == "" || callID == "" {
		return func() {}
	}
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*killSet{}
	}
	set := k.m[sessionID]
	if set == nil {
		set = &killSet{calls: map[string]context.CancelCauseFunc{}}
		k.m[sessionID] = set
	}
	set.calls[callID] = cancel
	k.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			k.mu.Lock()
			delete(set.calls, callID)
			// Drop the session's set only while it is still the one registered
			// against: a sibling call that started after this release began
			// owns it now, and deleting the slot would orphan its stop button.
			if cur, ok := k.m[sessionID]; ok && cur == set && len(set.calls) == 0 {
				delete(k.m, sessionID)
			}
			k.mu.Unlock()
		})
	}
}

// kill ends one running call and reports whether anything by that name was
// running. Tools that watch their context stop now; a tool that ignores
// cancellation runs to its own end either way, and the part says so honestly —
// inventing a finished result for a call nobody saw complete is how a turn
// starts believing work it never watched happen.
func (k *toolKills) kill(sessionID, callID string) bool {
	k.mu.Lock()
	var cancel context.CancelCauseFunc
	if set := k.m[sessionID]; set != nil {
		cancel = set.calls[callID]
	}
	k.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(errUserKilled)
	return true
}

// KillTool ends one running tool call of a session without ending the turn.
// The interface holds a stop button per running call; this is the door it
// walks through.
func (e *Engine) KillTool(sessionID, callID string) bool {
	return e.kills.kill(sessionID, callID)
}
