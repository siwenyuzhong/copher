package agent

import (
	"strconv"
	"strings"

	"copher/internal/core"
	"copher/internal/provider"
)

// The repetition state of a task lives across turns. A fresh "继续" prompt is
// another Run of the same prompt thread; without carrying these counters over,
// every continuation bought itself a brand-new loopBreaks budget and the model
// walked straight back into the same degenerate stream.

const (
	evLoopBreak     = "loop.break"
	evLoopExhausted = "loop.exhausted"

	loopCutMarker        = "上一条输出陷入重复循环，已中断"
	loopCorrectionMarker = "检测到上一条输出陷入重复循环"
	loopExhaustedMsg     = "输出反复陷入重复循环"
)

type repetitionEventState struct {
	promptID   string
	breaks     int
	cuts       int
	exhausted  bool
	wasATurn   bool
	prevPrompt string
}

// eventInt reads a numeric field from an event payload. Events saved through
// SQLite come back from JSON with numbers decoded as float64, while freshly
// emitted events in memory still carry ints.
func eventInt(data map[string]any, key string) (int, bool) {
	switch v := data[key].(type) {
	case int:
		return v, true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}


// repetitionTurnState replays the durable loop markers for this prompt thread and
// returns the correction budget already spent, the total cuts so far, and whether
// the previous turn burned through the budget. A new task prompt (a different
// promptID than the last turn's) starts clean, so a deliberate new ask is never
// punished for a loop in an earlier task.
//
// Sessions created before loop.break/loop.exhausted existed have no such events,
// yet their turn.finished carries "concluded: 输出反复陷入重复循环。" and their
// transcript carries the cut placeholder and the delivery synthetic. Recognize
// that shape too, or "继续" on an old stuck task would buy a fresh budget and
// walk straight back into the same loop.
func repetitionTurnState(h core.Host, promptID string) (breaks, cuts int, exhausted bool) {
	evs := h.Events()
	var st repetitionEventState
	st.promptID = promptID
	for _, ev := range evs {
		data, ok := ev.Data.(map[string]any)
		if !ok {
			continue
		}
		switch ev.Type {
		case core.EvTurnStarted:
			st.prevPrompt, _ = data["promptID"].(string)
			if st.promptID == "" {
				st.promptID = st.prevPrompt
			}
			st.wasATurn = true
			if st.prevPrompt != st.promptID {
				// A new task prompt: the loop counters from the old one do not apply.
				st.breaks, st.cuts, st.exhausted = 0, 0, false
			}
		case evLoopBreak:
			pid, _ := data["promptID"].(string)
			if pid != "" && pid != st.promptID {
				continue
			}
			if b, ok := eventInt(data, "breaks"); ok {
				st.breaks = b
			}
			if c, ok := eventInt(data, "cuts"); ok && c > st.cuts {
				st.cuts = c
			}
		case evLoopExhausted:
			pid, _ := data["promptID"].(string)
			if pid != "" && pid != st.promptID {
				continue
			}
			if c, ok := eventInt(data, "cuts"); ok && c > st.cuts {
				st.cuts = c
			}
			st.exhausted = true
		case core.EvTurnFinished:
			reason, _ := data["reason"].(string)
			if strings.Contains(reason, loopExhaustedMsg) {
				if c, ok := eventInt(data, "loopCuts"); ok && c > st.cuts {
					st.cuts = c
				}
				st.exhausted = true
			}
		}
	}
	if !st.wasATurn {
		return 0, 0, false
	}
	// A new task prompt that is not the immediately preceding turn (the person
	// switched tasks and came back) also starts with a clean budget.
	if st.prevPrompt != "" && st.promptID != "" && st.prevPrompt != st.promptID {
		return 0, 0, false
	}
	// A continuation of an exhausted prompt whose events predate loop.exhausted
	// still has to inherit the spent budget so the next step cannot re-enter it.
	if st.exhausted && st.breaks == 0 {
		st.breaks = st.cuts
	}
	return st.breaks, st.cuts, st.exhausted
}

// lastTurnPromptID returns the promptID of the last turn.started event.
func lastTurnPromptID(h core.Host) string {
	var id string
	for _, ev := range h.Events() {
		if ev.Type != core.EvTurnStarted {
			continue
		}
		if data, ok := ev.Data.(map[string]any); ok {
			id, _ = data["promptID"].(string)
		}
	}
	return id
}

// promptIsContinuation recognizes the bare "继续" a person sends after a turn
// ended on "输出反复陷入重复循环，已在此收尾。". Only that reply gets the narrow
// one-shot delivery path; a new question in the same session keeps its full tools.
func promptIsContinuation(text string) bool {
	s := strings.TrimSpace(text)
	return s == "继续" || s == "continue" || s == "Continue"
}

// deliveryTools keeps only the tools that can write or deliver a result, dropping
// the search/read exploration that drove the previous turn into a repetition loop.
func deliveryTools(tools []provider.ToolSpec) []provider.ToolSpec {
	readOnly := map[string]bool{
		"read": true, "read_file": true, "glob": true, "grep": true, "search": true,
		"list_dir": true, "list": true, "bash": true, "shell": true, "exec": true,
		"webfetch": true, "websearch": true, "browser": true, "view_image": true,
	}
	out := make([]provider.ToolSpec, 0, len(tools))
	for _, t := range tools {
		if !readOnly[t.Name] {
			out = append(out, t)
		}
	}
	return out
}

// foldLoopCuts compresses consecutive repetition-cut placeholders in the prompt
// sent to the model. Left unfurled, four "上一条输出陷入重复循环，省略约 3000 字"
// placeholders look like four more reasons to repeat; one summary line carries
// the same warning at a fraction of the tokens.
func foldLoopCuts(msgs []provider.Message) []provider.Message {
	if len(msgs) < 2 {
		return msgs
	}
	addSummary := func(out []provider.Message, n int) []provider.Message {
		text := "[系统] 此前有 " + strconv.Itoa(n) + " 条输出因陷入重复循环被中断并省略。"
		if len(out) > 0 && out[len(out)-1].Role == "user" {
			out[len(out)-1].Text += "\n\n" + text
			return out
		}
		return append(out, provider.Message{Role: "user", Text: text})
	}
	out := make([]provider.Message, 0, len(msgs))
	n := 0
	for _, m := range msgs {
		// A cut assistant message or one of the synthetic correction notices that
		// followed it belongs to the same repetition cluster. Keeping every notice
		// in the request turns a handful of corrections into self-reinforcing
		// history; one summary line carries the warning and the count.
		if m.Role == "assistant" && strings.Contains(m.Text, loopCutMarker) {
			n++
			continue
		}
		if m.Role == "user" && n > 0 && strings.Contains(m.Text, loopCorrectionMarker) {
			continue
		}
		if n > 0 {
			out = addSummary(out, n)
			n = 0
		}
		out = append(out, m)
	}
	if n > 0 {
		out = addSummary(out, n)
	}
	return out
}
