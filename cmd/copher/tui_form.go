package main

import (
	"context"
	"copher/internal/core"
	"fmt"
	"strings"
)

type paletteItem struct {
	cmd  string
	desc string
}

type pickerItem struct {
	value string
	label string
	desc  string
	// free marks a model the provider charges nothing for; the picker paints
	// a green Free tag at the row's end. Config-side it is `"free": true`.
	free bool
	// current marks the model or conversation the picker is already on. The
	// picker paints its name in the accent and hangs a coloured tag at the
	// row's end, so the entry in use stands apart from its neighbours before
	// the highlight moves.
	current bool
}

type picker struct {
	kind  string // "model" | "session" | "theme"
	all   []pickerItem
	items []pickerItem
	sel   int
	// pendingDel is a picker's half-armed delete: d sets it, y on the
	// confirmation line runs the deletion, and any other keystroke — or
	// any move of the highlight — cancels it. A destructive key that stays
	// armed across a scroll would delete the wrong row.
	pendingDel bool
}

// inputPlaceholder is the empty-input hint inside the composer box.
const inputPlaceholder = `Ask anything... "Analyze project code"`

// formState walks through one question-tool form, a question at a time.
// qi is the current question, sel the highlighted option (one past the last
// option is the "type your own" row), chosen the toggled options of a multiple
// question and answers everything collected so far.
type formState struct {
	form    core.Form
	qi      int
	sel     int
	chosen  []string
	answers map[string]any
	typing  bool
}

func (s *formState) q() (core.FormQuestion, bool) {
	if s.qi >= len(s.form.Questions) {
		return core.FormQuestion{}, false
	}
	return s.form.Questions[s.qi], true
}

// rows is the option list plus the free-text row a single-choice question gets.
func (s *formState) rows(q core.FormQuestion) int {
	if len(q.Options) == 0 || q.Multiple {
		return len(q.Options)
	}
	return len(q.Options) + 1
}

func (s *formState) move(d int) {
	q, ok := s.q()
	if !ok {
		return
	}
	if n := s.rows(q); n > 0 {
		s.sel = (s.sel + d + n) % n
	}
}

// toggle picks or unpicks the highlighted option of a multiple question.
func (s *formState) toggle() bool {
	q, ok := s.q()
	if !ok || !q.Multiple || s.sel >= len(q.Options) {
		return false
	}
	v := q.Options[s.sel].Value
	for i, c := range s.chosen {
		if c == v {
			s.chosen = append(s.chosen[:i], s.chosen[i+1:]...)
			return true
		}
	}
	s.chosen = append(s.chosen, v)
	return true
}

// submit records the answer for the current question. It reports whether the
// key was consumed; a free-text question with nothing typed keeps waiting.
func (s *formState) submit(typed string) bool {
	q, ok := s.q()
	if !ok {
		return false
	}
	v := strings.TrimSpace(typed)
	switch {
	case len(q.Options) == 0:
		if v == "" {
			return false
		}
		s.setAnswer(q, splitList(v, q.Multiple))
	case q.Multiple:
		if len(s.chosen) == 0 {
			return true
		}
		s.setAnswer(q, append([]string(nil), s.chosen...))
	case s.sel == len(q.Options):
		if !s.typing {
			s.typing = true
			return true
		}
		if v == "" {
			return true
		}
		s.typing = false
		s.setAnswer(q, v)
	default:
		s.setAnswer(q, q.Options[s.sel].Value)
	}
	s.qi++
	s.sel, s.chosen, s.typing = 0, nil, false
	return true
}

func (s *formState) setAnswer(q core.FormQuestion, v any) {
	if q.ID == "" {
		q.ID = fmt.Sprintf("q%d", s.qi+1)
	}
	s.answers[q.ID] = v
}

func (s *formState) done() bool { return s.qi >= len(s.form.Questions) }

func splitList(v string, multiple bool) any {
	if !multiple {
		return v
	}
	parts := strings.Split(v, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func answerText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []string:
		return strings.Join(t, ", ")
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// advanceForm replies to the runtime once every question has an answer.
func (m *fullModel) advanceForm() {
	f := m.form
	if f == nil || !f.done() {
		return
	}
	m.form = nil
	var lines []string
	for _, q := range f.form.Questions {
		lines = append(lines, q.Prompt+" → "+answerText(f.answers[q.ID]))
	}
	if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
		_ = act.ReplyForm(f.form.ID, f.answers)
	}
	m.push(dimStyle.Render("⚙ answered\n") + strings.Join(lines, "\n"))
}

// cancelForm tells the runtime the user is not answering.
func (m *fullModel) cancelForm() {
	f := m.form
	m.form = nil
	m.textarea.Reset()
	if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
		_ = act.ReplyForm(f.form.ID, map[string]any{"cancelled": true})
	}
	m.push(dimStyle.Render("⚙ question cancelled"))
}

// permDecisions maps the panel's three rows to their answers, top to bottom.
var permDecisions = [3]core.Decision{core.DecisionOnce, core.DecisionAlways, core.DecisionReject}

var permDecisionLabels = [3]string{"允许一次", "总是允许", "已拒绝"}

// replyPerm answers the pending request. The request itself only lived in the
// modal panel; the outcome is what earns a line in the transcript, so the
// scrollback records decisions rather than prompts.
// raiseOrQueuePerm puts a request in the panel slot, or queues it if the slot
// already holds a different one. Both the session's own permMsg and a child's
// relayed request come through here, so neither can silently replace the other.
