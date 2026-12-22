package tool

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"copher/internal/id"
)

// SubagentRuns holds the background subagents a conversation started and walked
// away from. A notice tells the person a child finished; this registry is what
// lets the model itself wait for the result and read it, instead of polling a
// listing that never shows children and burning turns on the hope that a notice
// arrives mid-turn.
type SubagentRuns struct {
	mu   sync.Mutex
	runs map[string]*SubagentRun
}

func NewSubagentRuns() *SubagentRuns {
	return &SubagentRuns{runs: map[string]*SubagentRun{}}
}

// maxSubagentRuns bounds the registry the way the background command ring is
// bounded: a finished run is forgotten when a newer one needs the room.
const maxSubagentRuns = 64

// SubagentRun is one detached child. The result fields are written once before
// done closes, so a reader that sees done closed may read them without a lock.
type SubagentRun struct {
	ID      string
	Scope   string
	Agent   string
	Prompt  string
	Started time.Time
	Ended   time.Time

	done   chan struct{}
	cancel context.CancelFunc

	mu     sync.Mutex
	text   string
	err    string
	killed bool
}

// Start registers a running child. cancel stops the child's own context; the
// caller must call Finish exactly once when the work ends.
func (r *SubagentRuns) Start(scope, agent, prompt string, cancel context.CancelFunc) (*SubagentRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.runs) >= maxSubagentRuns {
		// Evict the oldest finished runs first; a registry full of running
		// children is a real limit, not something forgetting history can fix.
		var finished []*SubagentRun
		for _, run := range r.runs {
			if run.Finished() {
				finished = append(finished, run)
			}
		}
		sort.Slice(finished, func(i, j int) bool { return finished[i].Ended.Before(finished[j].Ended) })
		for _, run := range finished {
			delete(r.runs, run.ID)
			if len(r.runs) < maxSubagentRuns {
				break
			}
		}
		if len(r.runs) >= maxSubagentRuns {
			return nil, fmt.Errorf("too many background subagents (%d); wait for or kill some before starting another", len(r.runs))
		}
	}
	run := &SubagentRun{
		ID: id.New("sa"), Scope: scope, Agent: agent, Prompt: prompt,
		Started: time.Now().UTC(), done: make(chan struct{}), cancel: cancel,
	}
	r.runs[run.ID] = run
	return run, nil
}

func (r *SubagentRuns) Get(id string) (*SubagentRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[id]
	if !ok {
		return nil, fmt.Errorf("unknown background subagent %q; op=list shows the ids (a finished one is forgotten when a newer needs the room)", id)
	}
	return run, nil
}

func (r *SubagentRuns) List(scope string) []*SubagentRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*SubagentRun
	for _, run := range r.runs {
		if run.Scope == scope {
			out = append(out, run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// Finish records the outcome and wakes every waiter.
func (run *SubagentRun) Finish(text, errText string) {
	run.mu.Lock()
	run.text, run.err = text, errText
	run.Ended = time.Now().UTC()
	run.mu.Unlock()
	close(run.done)
}

// Kill stops the child's context. The work itself ends when Spawn returns; the
// outcome is recorded by Finish like any other.
func (run *SubagentRun) Kill() bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	select {
	case <-run.done:
		return false
	default:
	}
	run.killed = true
	if run.cancel != nil {
		run.cancel()
	}
	return true
}

func (run *SubagentRun) Finished() bool {
	select {
	case <-run.done:
		return true
	default:
		return false
	}
}

// Wait blocks until the run finishes, the wait elapses, or ctx ends. It reports
// whether the run is finished.
func (run *SubagentRun) Wait(ctx context.Context, wait time.Duration) bool {
	if run.Finished() {
		return true
	}
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-run.done:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// Outcome returns the recorded result. Only meaningful once Finished.
func (run *SubagentRun) Outcome() (text, errText string, killed bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.text, run.err, run.killed
}

// State renders what the child is doing in the words a model acts on.
func (run *SubagentRun) State() string {
	if !run.Finished() {
		return "running"
	}
	_, errText, killed := run.Outcome()
	switch {
	case killed:
		return "killed"
	case errText != "":
		return "failed"
	default:
		return "done"
	}
}
