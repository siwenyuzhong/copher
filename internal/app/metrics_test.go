package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/metrics"
	"copher/internal/session"
)

func scrape(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// counterValue reads the number of one series out of the rendered text, so a test can
// compare against a value that depends on how many steps the turn happened to take.
func counterValue(t *testing.T, text, series string) float64 {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok || name != series {
			continue
		}
		var v float64
		if _, err := fmt.Sscanf(value, "%g", &v); err != nil {
			t.Fatalf("series %q has an unreadable value %q", series, value)
		}
		return v
	}
	t.Fatalf("series %q is absent from the scrape", series)
	return 0
}

// A counter set that only works in its own unit test is a number nobody trusts. This
// drives an actual turn through the actor, the engine, the provider registry and the
// tool runner, and asks what the scrape says afterwards.
func TestATurnShowsUpInTheScrape(t *testing.T) {
	cfg := fakeCfg(t)
	a := newTestApp(t, cfg)
	ctx := context.Background()

	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: "build", Model: "fa/a"})
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	// The fake provider's explicit-call mode runs exactly one tool and finishes, so
	// this is one turn, one tool call, and one provider request per step.
	if err := act.Prompt(ctx, core.Prompt{ID: "p1", Text: `[[tool]] todo {"action":"list"}`}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed before the turn finished")
			}
			if ev.Type == core.EvSessionIdle {
				goto done
			}
		case <-deadline:
			t.Fatal("the turn never finished")
		}
	}
done:
	act.Unsubscribe(sub)

	text := scrape(t, a.Metrics)
	for _, want := range []string{
		`copher_turns_total{agent="build",outcome="ok"} 1`,
		`copher_tool_calls_total{tool="todo",outcome="ok"} 1`,
		`copher_tool_duration_seconds_count{tool="todo"} 1`,
		`copher_turn_duration_seconds_count{agent="build"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("scrape is missing %q\n---\n%s", want, text)
		}
	}
	// Two steps at least: the one that asked for the tool and the one that read its
	// result. The count is a floor rather than an exact number because the session
	// title is generated through the same registry, and whether that happens is not
	// this test's subject.
	if got := counterValue(t, text, `copher_provider_requests_total{provider="fa",model="a",outcome="ok"}`); got < 2 {
		t.Errorf("provider requests = %g, want at least the two steps of the turn\n---\n%s", got, text)
	}
	// Tokens and cost are accounted per step, so the totals are above zero without
	// depending on what the offline provider happened to estimate.
	if !strings.Contains(text, `copher_tokens_total{model="fa/a",kind="output"}`) {
		t.Errorf("no output tokens accounted\n---\n%s", text)
	}
	if !strings.Contains(text, `copher_cost_usd_total{model="fa/a"}`) {
		t.Errorf("no cost accounted\n---\n%s", text)
	}
}

// /metrics is the way in, and it has to answer a scraper with the counters rather
// than only with the process gauges it always had.
func TestMetricsEndpointServesTheCounters(t *testing.T) {
	cfg := fakeCfg(t)
	// 账号体系上线后，有库的服务器一律要求凭据（哪怕配置里没有 token），所以这里
	// 给一个 master token，把这条测试要验的「指标端点本身」与「谁能进来」分开。
	cfg.Server.Token = "metrics-token"
	a := newTestApp(t, cfg)
	a.Metrics.Turn("build", 2*time.Second, nil)
	a.Metrics.ToolCall("read", 5*time.Millisecond, nil)

	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Server.Token)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("content type %q", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{
		"copher_build_info", "copher_uptime_seconds", "copher_sessions_loaded",
		`copher_turns_total{agent="build",outcome="ok"} 1`,
		`copher_tool_calls_total{tool="read",outcome="ok"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("response is missing %q\n---\n%s", want, text)
		}
	}
}
