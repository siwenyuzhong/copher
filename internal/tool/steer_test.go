package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"copher/internal/config"
)

// The steering vocabulary is a claim about each tool's interruptibility, so the
// four answers that exist today are pinned: only a program can be asked politely
// (soft), only a request or a wait can be dropped without loss (cancel), and
// everything that produces a result worth keeping holds until the step boundary.
func TestSteerModesAreDeclared(t *testing.T) {
	cases := []struct {
		tool Tool
		want string
	}{
		{Shell{}, SteerSoft},
		{Webfetch{}, SteerCancel},
		{Websearch{}, SteerCancel},
		{Question{}, SteerCancel},
		{Read{}, SteerHold},
		{steerUntyped{}, SteerHold},
	}
	for _, c := range cases {
		if got := SteerModeOf(c.tool); got != c.want {
			t.Errorf("SteerModeOf(%s) = %q, want %q", c.tool.Name(), got, c.want)
		}
	}
}

// steerUntyped is a tool that never mentions steering: the default must be the
// safe answer (hold), not a cancellation nobody asked for.
type steerUntyped struct{}

func (steerUntyped) Name() string                                        { return "untyped" }
func (steerUntyped) Description() string                                 { return "test" }
func (steerUntyped) Schema() json.RawMessage                             { return json.RawMessage(`{}`) }
func (steerUntyped) Mutating() bool                                      { return false }
func (steerUntyped) Authorize(json.RawMessage) (string, []string, error) { return "read", nil, nil }
func (steerUntyped) Execute(context.Context, *Env, json.RawMessage) (Result, error) {
	return Result{}, nil
}

// The soft path end to end: a running command receives SIGINT at the steer and
// the call comes back with its partial story instead of burning the five seconds
// the command was written to take — and the error names the signal, which is how
// the model learns it was the user, not the machine.
func TestShellInterruptsARunningCommandOnSteer(t *testing.T) {
	env := &Env{
		Config:  &config.Config{Limits: config.Limits{ToolOutputBytes: 4096}},
		Workdir: t.TempDir(),
	}
	var mu sync.Mutex
	wake := make(chan struct{})
	env.SteerWake = func() <-chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		return wake
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		close(wake)
		wake = make(chan struct{})
		mu.Unlock()
	}()

	raw, _ := json.Marshal(map[string]any{"command": "sleep 5", "timeout": 15000})
	start := time.Now()
	_, err := (Shell{}).Execute(context.Background(), env, raw)
	d := time.Since(start)
	if err == nil {
		t.Fatal("sleep 5 finished although a steer was fired while it ran")
	}
	if d > 4*time.Second {
		t.Fatalf("the steer did not reach the command; it ran %s", d)
	}
	if !strings.Contains(err.Error(), "signal") {
		t.Fatalf("the interruption is not spelled as a signal: %v", err)
	}
}

// The shell exits before the process it backgrounded, but that process keeps
// stdout open. exec has consumed its own watch result by then, so its Cancel is
// disarmed: without the tool's watcher, cancel parks in Wait forever.
func TestShellCancelKillsBackgroundPipeHolder(t *testing.T) {
	env := &Env{
		Config:  &config.Config{Limits: config.Limits{ToolOutputBytes: 4096}},
		Workdir: t.TempDir(),
	}
	raw, _ := json.Marshal(map[string]any{
		"command": "sleep 10 & echo $! > orphan.pid",
		"timeout": 30000,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (Shell{}).Execute(ctx, env, raw)
		done <- err
	}()

	pidPath := filepath.Join(env.Workdir, "orphan.pid")
	var pid int
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		if data, err := os.ReadFile(pidPath); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the background process never started")
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

	cancel()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("cancel blocked on a background process holding the output pipe")
	}
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("background process %d survived cancel", pid)
}
