package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"copher/internal/tool"
)

// blockedGlob is a call that holds until something ends it: the whole of a
// forced steer is a decision about when to end it, and these three tests read
// that decision where it is made rather than through a whole turn.
type blockedGlob struct{}

func (blockedGlob) Name() string        { return "glob" }
func (blockedGlob) Description() string { return "test stand-in" }
func (blockedGlob) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (blockedGlob) Mutating() bool { return false }
func (blockedGlob) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}

func (blockedGlob) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	<-ctx.Done()
	return tool.Result{}, ctx.Err()
}

// held starts one blocked call under a context the test ends when it is done,
// so a call that was right not to interrupt does not outlive the test.
func held(t *testing.T, e *Engine, env *tool.Env) chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := e.runToolSteered(ctx, blockedGlob{}, env, json.RawMessage(`{}`))
		done <- err
	}()
	return done
}

// steerForce arms a watchdog on a cancel handle; this checks the arming itself,
// with the host's arrival clock supplied by hand.
func TestForcingInterruptsAHeldCallFromTheArrivalClock(t *testing.T) {
	e := ceiling(t, time.Minute)
	e.cfg.Limits.SteerForce = 100 * time.Millisecond
	arrived := time.Now().UTC()
	wake := make(chan struct{})
	done := held(t, e, &tool.Env{
		SteerWake:    func() <-chan struct{} { return wake },
		SteerWaiting: func() (time.Time, bool) { return arrived, true },
	})
	time.Sleep(20 * time.Millisecond)
	close(wake)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the held call came back clean")
		}
		// The cause is what the turn reads to tell a forced adoption from a
		// person's stop, so the cancellation has to carry it.
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the call ended by itself: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the held call outlived the window")
	}
}

// The same, with only a wake to go on: a host that cannot say when the message
// arrived still gets the wait, measured from the wake.
func TestForcingWithoutAnArrivalClockStillInterrupts(t *testing.T) {
	e := ceiling(t, time.Minute)
	e.cfg.Limits.SteerForce = 100 * time.Millisecond
	wake := make(chan struct{})
	done := held(t, e, &tool.Env{SteerWake: func() <-chan struct{} { return wake }})
	time.Sleep(20 * time.Millisecond)
	close(wake)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the held call outlived the window")
	}
}

// An answered steer is not a reason to interrupt: the watchdog reads the host
// again when its window closes.
func TestForcingStandsDownWhenTheSteerWasRead(t *testing.T) {
	e := ceiling(t, time.Minute)
	e.cfg.Limits.SteerForce = 80 * time.Millisecond
	var mu sync.Mutex
	pending := true
	wake := make(chan struct{})
	done := held(t, e, &tool.Env{
		SteerWake: func() <-chan struct{} { return wake },
		SteerWaiting: func() (time.Time, bool) {
			mu.Lock()
			defer mu.Unlock()
			if pending {
				return time.Now().UTC().Add(-time.Second), true
			}
			return time.Time{}, false
		},
	})
	close(wake)
	mu.Lock()
	pending = false
	mu.Unlock()
	select {
	case err := <-done:
		t.Fatalf("the call was interrupted for a message that had been read: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
