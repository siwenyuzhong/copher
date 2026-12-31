package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
)

// CurrTime returns the current date and time.
type CurrTime struct{}

func (CurrTime) Name() string { return "curr_time" }
func (CurrTime) Description() string {
	return "Get the current date and time. Returns both the local timezone and UTC, in ISO 8601 format, " +
		"plus the Unix timestamp. Use this when a task needs to know the current time (scheduling, logging, timestamps)."
}
func (CurrTime) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"timezone":{"type":"string","description":"IANA timezone name (e.g. 'Asia/Shanghai'); defaults to local time"}}}`)
}
func (CurrTime) Mutating() bool { return false }
func (CurrTime) Authorize(in json.RawMessage) (string, []string, error) {
	return "curr_time", []string{"time"}, nil
}
func (CurrTime) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Timezone string `json:"timezone"`
	}
	_ = decode(in, &a) // all fields optional; decode errors are not fatal

	now := time.Now()
	local := now.Format(time.RFC3339)
	utc := now.UTC().Format(time.RFC3339)
	unix := now.Unix()

	tzName, _ := now.Zone()
	if strings.TrimSpace(a.Timezone) != "" {
		if loc, err := time.LoadLocation(a.Timezone); err == nil {
			local = now.In(loc).Format(time.RFC3339)
			tzName = a.Timezone
		}
	}

	out := map[string]any{
		"local":    local,
		"utc":      utc,
		"unix":     unix,
		"timezone": tzName,
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	return Result{Output: string(raw), Data: out}, nil
}

// Sleep waits for a given duration.
type Sleep struct{}

const sleepBackgroundAfter = 30 * time.Second

func (Sleep) Name() string { return "sleep" }
func (Sleep) Description() string {
	return "Wait for a specified duration in seconds. Useful for short pacing or deliberate delays. " +
		"Waits longer than 30 seconds automatically become background tasks and return immediately, so the conversation can continue with other questions. " +
		"Do not call sleep again to wait for the same background task; check it with the background tool (op=list/read) or continue with other work. Maximum 3600 seconds (1 hour) per call."
}
func (Sleep) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"seconds":{"type":"number","description":"Number of seconds to wait (max 3600); waits over 30 seconds run in the background"}},"required":["seconds"]}`)
}
func (Sleep) Mutating() bool { return false }
func (Sleep) Authorize(in json.RawMessage) (string, []string, error) {
	return "sleep", []string{"time:wait"}, nil
}
func (Sleep) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Seconds float64 `json:"seconds"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Seconds <= 0 {
		return Result{}, fmt.Errorf("seconds must be positive")
	}
	if a.Seconds > 3600 {
		return Result{}, fmt.Errorf("seconds must not exceed 3600 (1 hour); use a scheduled job for longer waits")
	}
	if a.Seconds > sleepBackgroundAfter.Seconds() {
		if env.Background == nil {
			return Result{}, fmt.Errorf("background tasks are not configured")
		}
		b, err := env.Background.StartWait(ctx, env.SessionID, a.Seconds, env.Config.Shell.MaxBackground)
		if err != nil {
			return Result{}, err
		}
		emitBackgroundUpdate(env, b)
		go func() {
			_ = b.Wait(context.WithoutCancel(ctx), 0)
			emitBackgroundUpdate(env, b)
			backgroundFinished(env, b)
			if env.Notify != nil {
				title := "后台等待已结束：" + b.Command
				env.Notify(core.EvNotice, map[string]any{
					"level": "info", "message": title, "title": title,
					"body": fmt.Sprintf("%s (%s)", backgroundState(b), b.ID),
				})
			}
		}()
		out := map[string]any{
			"background":   true,
			"id":           b.ID,
			"seconds":      a.Seconds,
			"state":        "running",
			"elapsedMs":    0,
			"instructions": "This wait is now in the background and no longer blocks the turn. Do not call sleep again for it. Check it with background op=list/read, or continue with other work and answer now.",
		}
		raw, _ := json.MarshalIndent(out, "", "  ")
		return Result{Output: string(raw), Data: out}, nil
	}
	start := time.Now()
	// Sleep in small increments so context cancellation is noticed promptly.
	remaining := time.Duration(a.Seconds * float64(time.Second))
	for remaining > 0 {
		step := 500 * time.Millisecond
		if remaining < step {
			step = remaining
		}
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{}, ctx.Err()
		case <-timer.C:
			remaining -= step
		}
	}
	elapsed := time.Since(start)
	out := map[string]any{
		"sleptSeconds": a.Seconds,
		"elapsedMs":    elapsed.Milliseconds(),
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	return Result{Output: string(raw), Data: out}, nil
}
