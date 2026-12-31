package agent_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/provider"
)

// flakyProvider fails the first `faults` inference calls with a transient error,
// then answers normally. It models the gateway timeout / dropped stream that
// freecode waits out instead of killing the turn.
type flakyProvider struct {
	mu     sync.Mutex
	calls  int
	faults int
	err    error
}

func (p *flakyProvider) ID() string { return "flaky" }

func (p *flakyProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Flaky title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n <= p.faults {
		return nil, p.err
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaText, Text: "恢复后的回答"}, {Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func flakyHarness(t *testing.T, faults int, err error) (*harness, *flakyProvider) {
	t.Helper()
	h := newHarness(t)
	// Short pauses keep the test quick while exercising the same ladder.
	h.cfg.Limits.TransientWait = 10 * time.Millisecond
	h.cfg.Limits.TransientWaits = 3
	p := &flakyProvider{faults: faults, err: err}
	h.reg.Register(p, config.Provider{
		Type:   "flaky",
		Models: []config.ModelConfig{{ID: "f1"}},
	})
	return h, p
}

func TestTransientTimeoutWaitsAndContinuesTheTurn(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"deadline", context.DeadlineExceeded},
		{"http504", &provider.HTTPError{Status: 504, Body: "gateway timeout"}},
		{"http500", &provider.HTTPError{Status: 500, Body: "internal server error"}},
		{"eof", errors.New("unexpected EOF")},
		{"reset", errors.New("connection reset by peer")},
		{"idle", errors.New("model stream went idle for 90s after producing output")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, p := flakyHarness(t, 2, tc.err)
			_, fail, _ := modelRun(t, h, "flaky/f1", "继续任务")
			if fail != "" {
				t.Fatalf("a transient fault should be waited out, not kill the turn: %s", fail)
			}
			// 5xx/408 are retried inside Registry.Stream before recoverStream
			// sees them, so the provider-layer retries are counted here too.
			if p.calls < 3 {
				t.Fatalf("provider saw %d calls, want at least 3 (2 faults + recovery)", p.calls)
			}
		})
	}
}

func TestHardProviderErrorStillEndsTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"auth", &provider.HTTPError{Status: 401, Body: "invalid api key"}},
		{"bad_request", &provider.HTTPError{Status: 400, Body: "invalid model parameters"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, p := flakyHarness(t, 5, tc.err)
			_, fail, _ := modelRun(t, h, "flaky/f1", "继续任务")
			if fail == "" {
				t.Fatal("a hard provider error must not be retried")
			}
			if p.calls > 1 {
				t.Fatalf("provider saw %d calls, want 1 for a hard error", p.calls)
			}
		})
	}
}

func TestTransientFaultBudgetEndsTheTurn(t *testing.T) {
	// EOF is not retried by Registry.Stream, so it reaches recoverStream and
	// exercises the wait budget directly.
	h, p := flakyHarness(t, 10, errors.New("unexpected EOF"))
	_, fail, notices := modelRun(t, h, "flaky/f1", "继续任务")
	if fail == "" || !strings.Contains(fail, "重试") {
		t.Fatalf("an unrecoverable outage should report the exhausted retries: %q", fail)
	}
	if p.calls != 4 { // 3 retries + the first failing request
		t.Fatalf("provider saw %d calls, want 4 (initial + 3 retries)", p.calls)
	}
	if len(notices) < 3 {
		t.Fatalf("expected 3 retry notices, got %v", notices)
	}
}
