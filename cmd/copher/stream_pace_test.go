package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// watchTurn paces a stream two ways: a segment's first token flushes on the
// spot, and later tokens join the screen within one 25ms tick. The old beat
// was 50ms with no immediate flush, and DashScope delivers thinking-mode
// answers in bursts — every burst waited a full extra beat before appearing.
// These tests drive the real pipeline: a paced provider, a real actor, the
// real event bus, watchTurn, and a headless bubbletea pump.

// pacedProvider hands the engine fixed 12-byte text chunks on a controlled
// cadence and records when each one was emitted, so screen-side timing can
// be measured against provider-side timing.
type pacedProvider struct {
	id     string
	chunks int
	gap    time.Duration

	mu     sync.Mutex
	emitAt []time.Time
}

type pacedStream struct {
	p     *pacedProvider
	i     int
	usage bool
	done  bool
}

func (p *pacedProvider) ID() string { return p.id }

func (p *pacedProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return &pacedStream{p: p}, nil
}

func (s *pacedStream) Recv() (provider.Delta, error) {
	if s.done {
		return provider.Delta{}, io.EOF
	}
	if s.i > 0 && s.i <= s.p.chunks {
		time.Sleep(s.p.gap)
	}
	if s.i >= s.p.chunks {
		if !s.usage {
			s.usage = true
			return provider.Delta{Kind: provider.DeltaUsage,
				Usage: &provider.Usage{Input: 10, Output: s.p.chunks}}, nil
		}
		s.done = true
		return provider.Delta{Kind: provider.DeltaDone}, nil
	}
	s.i++
	s.p.mu.Lock()
	s.p.emitAt = append(s.p.emitAt, time.Now())
	s.p.mu.Unlock()
	return provider.Delta{Kind: provider.DeltaText, Text: fmt.Sprintf("%012d", s.i)}, nil
}

func (s *pacedStream) Close() error { return nil }

// spyModel wraps the live fullModel, timestamping every stream frame that the
// pump delivers and catching the turn's final handoff.
type spyModel struct {
	inner  *fullModel
	mu     sync.Mutex
	frames []time.Time
	trails []int
	doneCh chan turnDoneMsg
}

func (s *spyModel) Init() tea.Cmd { return s.inner.Init() }

func (s *spyModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case streamMsg:
		total := 0
		for _, seg := range m.segs {
			total += len(seg.text)
		}
		s.mu.Lock()
		s.frames = append(s.frames, time.Now())
		s.trails = append(s.trails, total)
		s.mu.Unlock()
	case turnDoneMsg:
		select {
		case s.doneCh <- m:
		default:
		}
	}
	// Never hand back the inner model: bubbletea adopts whatever Update
	// returns, and fullModel returns itself — the spy would be dropped after
	// the first message and see none of the rest.
	_, cmd := s.inner.Update(msg)
	return s, cmd
}

func (s *spyModel) View() string { return s.inner.View() }

// streamFixture starts a real turn over the paced provider and a headless
// program, and hands back the spy plus the provider.
func streamFixture(t *testing.T, chunks int, gap time.Duration) (*spyModel, *pacedProvider) {
	t.Helper()
	m := appModel(t)
	p := &pacedProvider{id: "paced", chunks: chunks, gap: gap}
	m.app.Providers.Register(p, config.Provider{
		Type:   "fake",
		Models: []config.ModelConfig{{ID: "p", Name: "Paced"}},
	})
	ctx := context.Background()
	meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
		Agent: m.app.Cfg.DefaultAgent, Model: "paced/p", Location: m.app.Cfg.Workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := &spyModel{inner: m, doneCh: make(chan turnDoneMsg, 1)}
	prog := tea.NewProgram(spy, tea.WithoutRenderer(), tea.WithInput(nil))
	m.prog = prog

	// The same three steps startTurn performs, kept out of the model so the
	// test goroutine never races the pump's Update loop.
	act, err := m.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("could not subscribe")
	}
	if err := act.Prompt(ctx, core.Prompt{ID: "prm_pace_test", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	go watchTurn(prog, act, sub)
	go prog.Run()
	t.Cleanup(func() { prog.Quit() })
	return spy, p
}

func (s *spyModel) waitDone(t *testing.T) turnDoneMsg {
	t.Helper()
	select {
	case d := <-s.doneCh:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never finished")
		return turnDoneMsg{}
	}
}

// The full text must arrive in order through watchTurn, every frame, and in
// the final handoff — the immediate flush must not skip or duplicate bytes.
func TestStreamArrivesCompleteThroughWatchTurn(t *testing.T) {
	spy, _ := streamFixture(t, 10, 15*time.Millisecond)
	done := spy.waitDone(t)
	var want strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&want, "%012d", i)
	}
	var got strings.Builder
	for _, seg := range done.segs {
		if seg.kind == "text" {
			got.WriteString(seg.text)
		}
	}
	if got.String() != want.String() {
		t.Fatalf("the final trail lost text:\n got %q\nwant %q", got.String(), want.String())
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.frames) < 2 {
		t.Fatalf("the stream showed in %d frames, not %d chunks", len(spy.frames), 10)
	}
}

// The first token of an answer is a phase change, not a continuation: it must
// reach the pump immediately, not at the next tick. With the old 50ms beat a
// quiet stream could hold the first burst for the whole tick.
func TestFirstTokenReachesTheScreenOnEmission(t *testing.T) {
	spy, p := streamFixture(t, 6, 60*time.Millisecond)
	spy.waitDone(t)
	p.mu.Lock()
	first := p.emitAt[0]
	p.mu.Unlock()
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.frames) == 0 {
		t.Fatal("no stream frames")
	}
	if d := spy.frames[0].Sub(first); d > 25*time.Millisecond {
		t.Fatalf("the first token took %v to reach the screen: it waited for a tick", d)
	}
}

// The 25ms tick: chunks every 15ms must be coarsened at most 2:1. The old
// 50ms beat at this cadence delivered roughly 3:1, and a thinking-mode
// answer — bursts of tens of bytes — visibly lagged the stream behind it.
func TestStreamPacingFollowsTheTick(t *testing.T) {
	spy, _ := streamFixture(t, 12, 15*time.Millisecond)
	spy.waitDone(t)
	spy.mu.Lock()
	frames := len(spy.frames)
	maxTrail := 0
	for _, n := range spy.trails {
		if n > maxTrail {
			maxTrail = n
		}
	}
	spy.mu.Unlock()
	// The final chunk may be beaten to the finish line by the idle event, so
	// judge the stream by how much it showed mid-flight, not the last frame.
	// At 15ms the old 50ms beat coalesced roughly 3 chunks per frame and
	// managed 4-5 frames for this stream; the 25ms tick plus the emission
	// flush keeps it at 2:1 or better.
	if frames < 6 || maxTrail < 120 {
		t.Fatalf("%d frames, max trail %d of 144 bytes for 12 chunks at 15ms", frames, maxTrail)
	}
}
