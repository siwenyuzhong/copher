//go:build evals

package evals

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// scripted is a provider endpoint that replays a canned answer per request. It
// speaks the OpenAI Chat Completions protocol over SSE on purpose: the scenario
// then runs the real transport, the real rate-limit ladder, the real truncation
// continuation and the real tool dispatch, instead of a stub that agrees with
// whatever the code currently does.
type scripted struct {
	mu        sync.Mutex
	steps     []mark
	bodies    []string
	calls     int
	turnCalls int
	peakIn    int
	totalIn   int
	totalOut  int
	// missed records that a request arrived with no unconsumed step left, which
	// is a scenario asking for more rounds than it scripted.
	missed int
}

type mark struct {
	step     Step
	consumed bool
}

func newScripted(steps []Step) *scripted {
	s := &scripted{}
	for _, st := range steps {
		s.steps = append(s.steps, mark{step: st})
	}
	return s
}

// ServeHTTP answers one provider request.
func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	_ = json.Unmarshal(raw, &req)

	s.mu.Lock()
	s.bodies = append(s.bodies, body)
	s.calls++
	in := (len(raw) + 3) / 4
	// An internal call — naming the session, folding the transcript — asks for no
	// tools, so the tool list says it is not a turn and must not eat a scripted step.
	answer := Step{Text: "SUMMARY: earlier work folded."}
	if len(req.Tools) > 0 {
		// A token count has to come from somewhere, and the request's own size is the
		// only figure that tracks what the engine chose to pack in. One token per four
		// bytes is the usual rule of thumb; a scenario bounds this number, so it
		// compares the shape of a request against itself rather than against a
		// tokenizer nobody here agrees on.
		//
		// Only a turn is counted. A title or a fold is an internal call on the same
		// model, and whether one lands, and when, is a scheduling detail — leaving it
		// in would make the baseline record the clock instead of the behaviour.
		s.turnCalls++
		s.totalIn += in
		if in > s.peakIn {
			s.peakIn = in
		}
		if step := s.take(body); step != nil {
			answer = *step
		} else {
			s.missed++
			answer = Step{Text: "(script exhausted)"}
		}
	}
	if answer.Status == 0 {
		s.totalOut += answerTokens(answer)
	}
	status, errText, retry := answer.Status, answer.Error, answer.RetryAfter
	s.mu.Unlock()

	if status != 0 {
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"message":%q}}`, orText(errText, "scripted failure"))
		return
	}
	writeAnswer(w, answer, in)
}

// take returns the first unconsumed step the request is allowed to see: one whose
// When appears in the body, if it names one, and whose WhenNot does not.
func (s *scripted) take(body string) *Step {
	for i := range s.steps {
		m := &s.steps[i]
		if m.consumed {
			continue
		}
		if m.step.When != "" && !strings.Contains(body, m.step.When) {
			continue
		}
		if m.step.WhenNot != "" && strings.Contains(body, m.step.WhenNot) {
			continue
		}
		m.consumed = true
		out := m.step
		return &out
	}
	return nil
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// writeAnswer streams one canned answer and closes the message.
func writeAnswer(w http.ResponseWriter, st Step, in int) {
	out := answerTokens(st)
	finish := st.Finish
	if finish == "" {
		finish = "stop"
		if len(st.Tools) > 0 {
			finish = "tool_calls"
		}
	}
	w.Header().Set("content-type", "text/event-stream")
	calls := []any{}
	for i, t := range st.Tools {
		calls = append(calls, map[string]any{
			"index": i,
			"id":    fmt.Sprintf("call_%d", i+1),
			"type":  "function",
			"function": map[string]any{
				"name":      t.Name,
				"arguments": argsJSON(t),
			},
		})
	}
	delta := map[string]any{}
	if st.Reasoning != "" {
		delta["reasoning_content"] = st.Reasoning
	}
	if st.Text != "" {
		delta["content"] = st.Text
	}
	if len(calls) > 0 {
		delta["tool_calls"] = calls
	}
	chunk(w, map[string]any{
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		}},
	})
	// Usage travels on its own chunk, the way a gateway that reports it does.
	chunk(w, map[string]any{
		"usage": map[string]any{"prompt_tokens": in, "completion_tokens": out},
	})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func chunk(w io.Writer, fields map[string]any) {
	body := map[string]any{"id": "chatcmpl-eval", "object": "chat.completion.chunk"}
	for k, v := range fields {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	fmt.Fprintf(w, "data: %s\n\n", raw)
}

func argsJSON(t ToolCall) string {
	if t.RawArgs != "" {
		return t.RawArgs
	}
	if t.Args == nil {
		return "{}"
	}
	raw, err := json.Marshal(t.Args)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func tokens(s string) int {
	if s == "" {
		return 0
	}
	return int(math.Ceil(float64(len(s)) / 4))
}

// answerTokens is the size of what this endpoint streams, counted the same way a
// request is counted: bytes over four.
func answerTokens(st Step) int {
	out := tokens(st.Text) + tokens(st.Reasoning)
	for _, t := range st.Tools {
		out += tokens(t.RawArgs) + tokens(t.Name) + tokens(fmt.Sprint(t.Args))
	}
	return out
}

// stats is what the harness reads back after a run.
type stats struct {
	Calls    int
	Turns    int
	PeakIn   int
	TotalIn  int
	TotalOut int
	Missed   int
	Bodies   []string
	// Consumed is how many scripted steps were actually answered, which is the
	// number maxSteps is compared against.
	Consumed int
}

func (s *scripted) snapshot() stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	used := 0
	for _, m := range s.steps {
		if m.consumed {
			used++
		}
	}
	return stats{
		Calls:    s.calls,
		Turns:    s.turnCalls,
		PeakIn:   s.peakIn,
		TotalIn:  s.totalIn,
		TotalOut: s.totalOut,
		Missed:   s.missed,
		Bodies:   append([]string(nil), s.bodies...),
		Consumed: used,
	}
}

// server hosts the scripted endpoint for one scenario.
type server struct {
	srv *httptest.Server
	api *scripted
}

func newServer(steps []Step) *server {
	api := newScripted(steps)
	return &server{srv: httptest.NewServer(api), api: api}
}

func (sv *server) url() string { return sv.srv.URL + "/v1" }

func (sv *server) close() { sv.srv.Close() }
