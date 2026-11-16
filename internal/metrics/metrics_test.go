package metrics

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func render(m *Metrics) string {
	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		panic(err)
	}
	return b.String()
}

func TestOutcomeClassesAnError(t *testing.T) {
	tbl := []struct {
		err  error
		want string
	}{
		{nil, OK},
		{context.DeadlineExceeded, Timeout},
		{fmt.Errorf("tool timed out: %w", context.DeadlineExceeded), Timeout},
		{context.Canceled, Canceled},
		{fmt.Errorf("interrupted: %w", context.Canceled), Canceled},
		{errors.New("provider returned 500"), Failed},
	}
	for _, row := range tbl {
		if got := Outcome(row.err); got != row.want {
			t.Errorf("Outcome(%v) = %s, want %s", row.err, got, row.want)
		}
	}
}

// The counters exist to be scraped, so the text is the contract: a HELP line per
// metric, the right TYPE, and values that add up.
func TestCountersRenderPrometheusText(t *testing.T) {
	m := New()
	m.Turn("build", 3*time.Second, nil)
	m.Turn("build", 30*time.Second, nil)
	m.Turn("plan", 1200*time.Millisecond, errors.New("provider refused"))
	m.ToolCall("read", 12*time.Millisecond, nil)
	m.ToolCall("shell", 5*time.Second, context.DeadlineExceeded)
	m.ProviderRequest("openai", "openai/gpt-4o", nil)
	m.ProviderRequest("openai", "openai/gpt-4o", errors.New("429"))
	m.Tokens("openai/gpt-4o", Usage{Input: 1000, Output: 250, CacheRead: 512, CacheWrite: 7})
	m.Cost("openai/gpt-4o", 0.0123)

	text := render(m)
	for _, want := range []string{
		`# TYPE copher_turns_total counter`,
		`copher_turns_total{agent="build",outcome="ok"} 2`,
		`copher_turns_total{agent="plan",outcome="failed"} 1`,
		`# TYPE copher_tool_calls_total counter`,
		`copher_tool_calls_total{tool="read",outcome="ok"} 1`,
		`copher_tool_calls_total{tool="shell",outcome="timeout"} 1`,
		`# TYPE copher_provider_requests_total counter`,
		`copher_provider_requests_total{provider="openai",model="openai/gpt-4o",outcome="ok"} 1`,
		`copher_provider_requests_total{provider="openai",model="openai/gpt-4o",outcome="failed"} 1`,
		`copher_tokens_total{model="openai/gpt-4o",kind="input"} 1000`,
		`copher_tokens_total{model="openai/gpt-4o",kind="cache_read"} 512`,
		`copher_tokens_total{model="openai/gpt-4o",kind="cache_write"} 7`,
		// A cost is formatted without an exponent: 1.23e-02 is not a number a
		// billing dashboard reads.
		`copher_cost_usd_total{model="openai/gpt-4o"} 0.0123`,
		`# TYPE copher_turn_duration_seconds histogram`,
		`# TYPE copher_tool_duration_seconds histogram`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text is missing %q\n---\n%s", want, text)
		}
	}
	// The turn histogram has to see both a three second turn and a thirty second one
	// in the same series, cumulatively: one bucket set that only fits either is the
	// reason turns and tools are measured apart.
	if !strings.Contains(text, `copher_turn_duration_seconds_bucket{agent="build",le="5"} 1`) ||
		!strings.Contains(text, `copher_turn_duration_seconds_bucket{agent="build",le="30"} 2`) {
		t.Errorf("turn buckets wrong:\n%s", text)
	}
	if !strings.Contains(text, `copher_tool_duration_seconds_bucket{tool="read",le="0.05"} 1`) {
		t.Errorf("tool buckets wrong:\n%s", text)
	}
}

// Every _bucket line with le="+Inf" must equal _count, and each bucket must be at
// least the one before it: those two properties are what make a rendered histogram
// readable by anything other than this test.
func TestHistogramBucketsAreCumulativeAndAddUp(t *testing.T) {
	m := New()
	for _, d := range []time.Duration{time.Millisecond, 100 * time.Millisecond, 2 * time.Second, 40 * time.Second} {
		m.ToolCall("grep", d, nil)
	}
	text := render(m)

	var prev uint64
	var inf uint64
	re := regexp.MustCompile(`copher_tool_duration_seconds_bucket\{tool="grep",le="([^"]+)"\} (\d+)`)
	for _, line := range strings.Split(text, "\n") {
		g := re.FindStringSubmatch(line)
		if g == nil {
			continue
		}
		var v uint64
		fmt.Sscanf(g[2], "%d", &v)
		if g[1] == "+Inf" {
			inf = v
			continue
		}
		if v < prev {
			t.Fatalf("bucket le=%s is %d after %d: buckets must be cumulative", g[1], v, prev)
		}
		prev = v
	}
	if inf != 4 {
		t.Fatalf("+Inf bucket = %d, want the four observations", inf)
	}
	if !strings.Contains(text, `copher_tool_duration_seconds_count{tool="grep"} 4`) {
		t.Fatalf("count line missing:\n%s", text)
	}
	// The sum is what a rate() of _sum/_count turns into an average, so it has to be
	// the real total of the observed durations.
	wantSum := (time.Millisecond + 100*time.Millisecond + 2*time.Second + 40*time.Second).Seconds()
	if !strings.Contains(text, fmt.Sprintf("copher_tool_duration_seconds_sum{tool=\"grep\"} %s", format(wantSum))) {
		t.Fatalf("sum line missing or wrong:\n%s", text)
	}
}

// A scrape compares two renderings, so an unchanged process must produce the same
// bytes rather than the same numbers in a different order.
func TestRenderingIsStable(t *testing.T) {
	m := New()
	for _, name := range []string{"zed", "alpha", "middle"} {
		m.ToolCall(name, time.Second, nil)
		m.Turn(name, time.Second, nil)
	}
	first := render(m)
	for range 20 {
		if got := render(m); got != first {
			t.Fatalf("two renders of an unchanged process differ:\n%s\n---\n%s", first, got)
		}
	}
}

// A label value with a quote in it would otherwise corrupt every line after it, and
// a metric name is not the place to discover that a tool was registered oddly.
func TestLabelValuesAreEscaped(t *testing.T) {
	m := New()
	m.ToolCall(`we"ird\tool`, time.Second, nil)
	text := render(m)
	if !strings.Contains(text, `copher_tool_calls_total{tool="we\"ird\\tool",outcome="ok"} 1`) {
		t.Fatalf("label not escaped:\n%s", text)
	}
	// The invariant a parser actually depends on: every line carries a balanced,
	// closed set of quotes. An unescaped " would end a value early and corrupt the
	// rest of the scrape.
	quoted := regexp.MustCompile(`(^|[^\\])"`)
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if n := len(quoted.FindAllStringIndex(line, -1)); n%2 != 0 {
			t.Fatalf("line %q has %d unescaped quotes", line, n)
		}
	}
}

// Nothing is measured until something happens, and a scrape of a fresh process should
// not claim a zero for a series that has no labels to hang it on.
func TestAFreshProcessRendersNothing(t *testing.T) {
	if got := render(New()); got != "" {
		t.Fatalf("an unused metric set rendered:\n%s", got)
	}
}

// Every call site guards on nil or not at all; both have to work, because the engine
// is constructed in tests that never wire a counter set.
func TestNilMetricsTolerateEveryCall(t *testing.T) {
	var m *Metrics
	m.Turn("build", time.Second, nil)
	m.ToolCall("read", time.Second, nil)
	m.ProviderRequest("openai", "openai/gpt", nil)
	m.Tokens("openai/gpt", Usage{Input: 1})
	m.Cost("openai/gpt", 0.1)
	var b strings.Builder
	n, err := m.WriteTo(&b)
	if n != 0 || err != nil || b.Len() != 0 {
		t.Fatalf("nil metrics rendered %d bytes (err %v)", n, err)
	}
}

// Turns, tool calls and provider attempts all land from different goroutines, so a
// lost update would show up as a count that quietly under-reports load.
func TestConcurrentRecordingKeepsEveryObservation(t *testing.T) {
	m := New()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 50 {
				m.ToolCall(fmt.Sprintf("tool%d", j%5), time.Millisecond, nil)
				m.Turn("build", time.Second, nil)
				m.ProviderRequest("fa", "fa/a", nil)
				m.Tokens("fa/a", Usage{Input: i})
			}
		}(i)
	}
	wg.Wait()
	text := render(m)
	if !strings.Contains(text, `copher_turns_total{agent="build",outcome="ok"} 2000`) {
		t.Fatalf("turn total wrong:\n%s", text)
	}
	if !strings.Contains(text, `copher_provider_requests_total{provider="fa",model="fa/a",outcome="ok"} 2000`) {
		t.Fatalf("provider total wrong:\n%s", text)
	}
	// 40 goroutines × 50 iterations, spread over five tool names.
	if !strings.Contains(text, `copher_tool_duration_seconds_count{tool="tool0"} 400`) {
		t.Fatalf("tool histogram total wrong:\n%s", text)
	}
}
