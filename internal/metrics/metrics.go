// Package metrics accumulates the process-lifetime counters copher exposes as
// Prometheus text at /metrics.
//
// These numbers are not a substitute for the durable event log: they reset when the
// process restarts, and they exist because a scrape cannot ask SQLite what the
// ninety-ninth percentile of a grep was at three in the morning. Labels are kept to
// things with a bounded set of values — a tool name, an agent name, a model
// reference, an outcome class — because a counter labelled with a session ID is a
// memory leak that pretends to be observability.
package metrics

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// Usage is the token counts of one model response. It mirrors the provider's usage
// record without importing the provider package, so nothing else has to know that a
// metric exists.
type Usage struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
}

// Outcome classes. A canceled turn is its own class rather than a failure: an
// interrupt is a user decision, and counting it as an error would make the error
// rate meaningless.
const (
	OK       = "ok"
	Failed   = "failed"
	Canceled = "canceled"
	Timeout  = "timeout"
)

// Outcome classifies an error the way every counter in this package labels it, in
// one place, so the turn, tool and provider counters cannot disagree about what a
// timeout was.
func Outcome(err error) string {
	switch {
	case err == nil:
		return OK
	case errors.Is(err, context.DeadlineExceeded):
		return Timeout
	case errors.Is(err, context.Canceled):
		return Canceled
	default:
		return Failed
	}
}

// The two histograms need different boundaries: a turn runs for minutes and a tool
// call for milliseconds, so one bucket set would be too coarse to see the tool and
// too fine to bound the turn.
var (
	turnBuckets = []float64{0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 900, 1800}
	toolBuckets = []float64{0.005, 0.01, 0.05, 0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}
)

// Metrics holds every registered counter. Each method tolerates a nil receiver, so a
// caller that was never wired keeps working instead of panicking on the first turn.
type Metrics struct {
	turns     *counter // copher_turns_total{agent,outcome}
	toolCalls *counter // copher_tool_calls_total{tool,outcome}
	providers *counter // copher_provider_requests_total{provider,model,outcome}
	tokens    *counter // copher_tokens_total{model,kind}
	cost      *counter // copher_cost_usd_total{model}
	turnDur   *histogram
	// toolDur is labelled rather than one metric per tool, because the question it
	// answers is which tool got slower, not whether some tool exists.
	toolDur *histogram
}

// New returns an empty set of counters.
func New() *Metrics {
	return &Metrics{
		turns: newCounter("copher_turns_total",
			"Turns that reached an end, by agent and outcome.", "agent", "outcome"),
		toolCalls: newCounter("copher_tool_calls_total",
			"Tool calls that ran, by tool and outcome.", "tool", "outcome"),
		providers: newCounter("copher_provider_requests_total",
			"Model requests sent to a provider, retries included, by provider, model and outcome.",
			"provider", "model", "outcome"),
		tokens: newCounter("copher_tokens_total",
			"Tokens accounted for by model, by kind.", "model", "kind"),
		cost: newCounter("copher_cost_usd_total",
			"Cumulative model cost in US dollars, by model.", "model"),
		turnDur: newHistogram("copher_turn_duration_seconds",
			"How long a turn took, by agent.", "agent", turnBuckets),
		toolDur: newHistogram("copher_tool_duration_seconds",
			"How long a single tool call took, by tool.", "tool", toolBuckets),
	}
}

// Turn records one finished turn.
func (m *Metrics) Turn(agent string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.turns.add(1, agent, Outcome(err))
	m.turnDur.add(d.Seconds(), agent)
}

// ToolCall records one executed tool call, including the calls the model-free MCP
// front door runs, which are otherwise invisible to anyone watching agent activity.
func (m *Metrics) ToolCall(name string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.toolCalls.add(1, name, Outcome(err))
	m.toolDur.add(d.Seconds(), name)
}

// ProviderRequest records one attempt at a model endpoint. Counting attempts rather
// than calls is the point: a provider that is failing and being retried shows up as
// a rate rather than as a missing number.
func (m *Metrics) ProviderRequest(provider, model string, err error) {
	if m == nil {
		return
	}
	m.providers.add(1, provider, model, Outcome(err))
}

// Tokens adds one response's usage to the per-model totals. The cache counts are
// their own kinds because they are priced differently, and because a model that
// never hits its cache is a cost problem rather than a latency one.
func (m *Metrics) Tokens(model string, u Usage) {
	if m == nil {
		return
	}
	m.tokens.add(float64(u.Input), model, "input")
	m.tokens.add(float64(u.Output), model, "output")
	m.tokens.add(float64(u.CacheRead), model, "cache_read")
	m.tokens.add(float64(u.CacheWrite), model, "cache_write")
}

// Cost adds one response's price to the per-model total.
func (m *Metrics) Cost(model string, dollars float64) {
	if m == nil {
		return
	}
	m.cost.add(dollars, model)
}

// WriteTo renders every counter in Prometheus exposition format. A metric that has
// never been observed renders nothing: an empty series would claim a number the
// process never measured.
func (m *Metrics) WriteTo(w io.Writer) (int64, error) {
	if m == nil {
		return 0, nil
	}
	var b strings.Builder
	m.turns.write(&b)
	m.turnDur.write(&b)
	m.toolCalls.write(&b)
	m.toolDur.write(&b)
	m.providers.write(&b)
	m.tokens.write(&b)
	m.cost.write(&b)
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}
