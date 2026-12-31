package agent_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// A fold that ends without a summary — an empty answer, a refusal, a stalled
// stream — used to return its error straight out of compact() and never emit
// compaction.completed. The client clears its compaction spinner on that event
// alone, so the banner spun forever after the fold had already given up.

// emptySummaryProvider answers the fold with a stream that carries no text and
// no reasoning: "compaction produced no summary".
type emptySummaryProvider struct{ scriptProvider }

func (p *emptySummaryProvider) ID() string { return "script" }

func (p *emptySummaryProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if isSummaryRequest(req) {
		return &scriptStream{d: []provider.Delta{{Kind: provider.DeltaDone}}, finish: "stop"}, nil
	}
	return p.scriptProvider.Stream(ctx, req)
}

// idleStream blocks in Recv until Closed: a gateway that accepted the request
// and then went silent. Close is what lets the blocked reader drain, exactly
// like the real provider streams.
type idleStream struct {
	done chan struct{}
	once sync.Once
}

func newIdleStream() *idleStream { return &idleStream{done: make(chan struct{})} }

func (s *idleStream) Recv() (provider.Delta, error) {
	<-s.done
	return provider.Delta{}, io.EOF
}

func (s *idleStream) Close() error {
	s.once.Do(func() { close(s.done) })
	return nil
}

func (s *idleStream) Finish() string { return "" }

// idleSummaryProvider stalls every fold; the turn's own requests behave normally.
type idleSummaryProvider struct{ scriptProvider }

func (p *idleSummaryProvider) ID() string { return "script" }

func (p *idleSummaryProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if isSummaryRequest(req) {
		return newIdleStream(), nil
	}
	return p.scriptProvider.Stream(ctx, req)
}

// seedPrefix drives the session to a state where a fold has an older prefix to
// roll up and returns the bus subscription the completion events arrive on.
func seedPrefix(t *testing.T, h *harness, p provider.Provider) (*session.Actor, <-chan core.Event) {
	t.Helper()
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000}},
	})
	a := limitedSession(t, h)
	pad := strings.Repeat("记录需要被折叠进摘要的上下文 some details. ", 20)
	for i := 1; i <= 4; i++ {
		if fail, _ := limitedPrompt(t, a, pad+fmt.Sprintf(" 第%d步", i)); fail != "" {
			t.Fatalf("seeding turn %d failed: %s", i, fail)
		}
	}
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	t.Cleanup(func() { a.Unsubscribe(sub) })
	return a, sub.C
}

// awaitFailedCompaction waits for the completion event that closes the banner
// and fails the test if the fold reported success or never reported at all.
func awaitFailedCompaction(t *testing.T, evs <-chan core.Event, why string) {
	t.Helper()
	timeout := time.After(15 * time.Second)
	for {
		select {
		case ev, open := <-evs:
			if !open {
				t.Fatalf("subscription closed before the fold reported itself (%s)", why)
			}
			if ev.Type != core.EvCompactionCompleted {
				continue
			}
			m, _ := ev.Data.(map[string]any)
			if failed, _ := m["failed"].(bool); !failed {
				t.Fatalf("%s: a failed fold reported success: %+v", why, ev.Data)
			}
			return
		case <-timeout:
			t.Fatalf("no compaction.completed: %s pins the client spinner forever", why)
		}
	}
}

func TestCompactionWithNoSummaryStillClosesTheBanner(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	p := &emptySummaryProvider{scriptProvider: scriptProvider{turns: []scriptTurn{
		{text: "第一条回答"},
		{text: "第二条回答"},
		{text: "第三条回答"},
	}}}
	a, evs := seedPrefix(t, h, p)
	if err := a.Compact(context.Background()); err != nil {
		t.Fatalf("compact: %v", err)
	}
	awaitFailedCompaction(t, evs, "an empty summary")
}

func TestCompactionOnAStalledStreamStillClosesTheBanner(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	h.cfg.Limits.StreamIdleTimeout = 80 * time.Millisecond
	p := &idleSummaryProvider{scriptProvider: scriptProvider{turns: []scriptTurn{
		{text: "第一条回答"},
		{text: "第二条回答"},
		{text: "第三条回答"},
	}}}
	a, evs := seedPrefix(t, h, p)
	if err := a.Compact(context.Background()); err != nil {
		t.Fatalf("compact: %v", err)
	}
	// The idle guard, not the 15s test deadline, has to end the fold. Before it
	// existed this recursion never returned: the spinner and the turn both hung.
	start := time.Now()
	awaitFailedCompaction(t, evs, "a stalled summarizer stream")
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the stalled fold took %s; the idle guard did not fire", d)
	}
}
