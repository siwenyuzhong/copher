package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"copher/internal/core"
	"copher/internal/provider"
)

// consume reads a provider stream, mutating the assistant message in place and
// emitting token deltas. Durable checkpoints are written at most once a second.
// It reports truncated when the provider stopped because the reply hit the output
// cap, so the caller can continue the turn instead of reading the cut-off answer
// as complete.
func (e *Engine) consume(ctx context.Context, h core.Host, asst *core.Message, st provider.Stream) (calls []*core.Part, usage *provider.Usage, outLen int, truncated bool, err error) {
	// cause is the repetition verdict with its evidence: which fragment the
	// model kept saying. The turn loop reads it to write a correction that names
	// the words instead of warning vaguely.
	var cause *repetitionError
	defer func() {
		if f, ok := st.(provider.Finisher); ok {
			truncated = provider.Truncated(f.Finish())
		}
	}()
	var textPart, reasonPart *core.Part
	tools := map[int]*core.Part{}
	var order []int
	lastSave := time.Now()
	started := time.Now()
	var textWatch, reasonWatch loopWatch

	ensureText := func() *core.Part {
		if textPart == nil {
			textPart = &core.Part{ID: newPartID(), Type: core.PartText, State: core.StateStreaming}
			asst.Parts = append(asst.Parts, textPart)
		}
		return textPart
	}
	ensureReasoning := func() *core.Part {
		if reasonPart == nil {
			reasonPart = &core.Part{ID: newPartID(), Type: core.PartReasoning, State: core.StateStreaming}
			asst.Parts = append(asst.Parts, reasonPart)
		}
		return reasonPart
	}
	ensureTool := func(idx int, id, name string) *core.Part {
		if p, ok := tools[idx]; ok {
			if id != "" {
				p.Tool.CallID = id
			}
			if name != "" {
				p.Tool.Name = name
			}
			return p
		}
		callID := id
		if callID == "" {
			callID = fmt.Sprintf("call_%s_%d", asst.ID, idx)
		}
		p := &core.Part{
			ID:   newPartID(),
			Type: core.PartTool,
			Tool: &core.ToolPart{
				CallID:    callID,
				Name:      name,
				State:     core.StateStreaming,
				StartedAt: time.Now().UTC(),
			},
		}
		asst.Parts = append(asst.Parts, p)
		tools[idx] = p
		order = append(order, idx)
		return p
	}

	// settle closes out the parts this stream produced. complete=false is the
	// cut-stream exit: a call whose arguments never arrived keeps its empty
	// RawInput (not "{}") and its streaming state, so the engine can tell an
	// unfinished call from a genuine no-argument one and drop it instead of
	// running it with nothing inside.
	settle := func(complete bool) {
		if textPart != nil {
			textPart.State = core.StateDone
		}
		if reasonPart != nil {
			reasonPart.State = core.StateDone
		}
		// The watches measure the whole part, not the delta: their check is
		// throttled by growth, and a delta can be shorter than the 1024-byte
		// step it would take to notice anything. Measuring the accumulated
		// text means the first check after a burst of small deltas sees the
		// whole reply at once.
		if textPart != nil {
			textWatch.checked = len(textPart.Text)
		}
		if reasonPart != nil {
			reasonWatch.checked = len(reasonPart.Text)
		}
		for _, p := range tools {
			if complete && p.Tool.State == core.StateStreaming {
				p.Tool.State = core.StateQueued
			}
			if complete && p.Tool.RawInput == "" {
				p.Tool.RawInput = "{}"
			}
			var input map[string]any
			if json.Unmarshal([]byte(p.Tool.RawInput), &input) == nil {
				p.Tool.Input = input
			}
		}
	}

	// The provider stream is read on its own goroutine so a stalled Recv can be
	// bounded by the idle timer and by the turn context without leaking a reader
	// per delta: one loop owns the channel for the whole stream and exits when the
	// consumer's done channel closes.
	type recv struct {
		d   provider.Delta
		err error
	}
	ch := make(chan recv)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			d, err := st.Recv()
			select {
			case ch <- recv{d: d, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	idle := e.streamIdleTimeout()
	recvTimer := time.NewTimer(idle)
	defer recvTimer.Stop()
loop:
	for {
		if err := ctx.Err(); err != nil {
			settle(false)
			return collectTools(tools, order), usage, outLen, false, err
		}
		var (
			d   provider.Delta
			err error
		)
		if idle > 0 {
			recvTimer.Reset(idle)
			select {
			case r := <-ch:
				d, err = r.d, r.err
			case <-ctx.Done():
				settle(false)
				return collectTools(tools, order), usage, outLen, false, ctx.Err()
			case <-recvTimer.C:
				// No bytes from the provider for too long. Close the stream so the
				// blocked Recv goroutine drains, then report a real error the turn
				// loop can name instead of silently waiting until the turn times out.
				_ = st.Close()
				settle(false)
				waited := time.Since(started).Round(time.Second)
				if outLen == 0 && len(tools) == 0 && reasonPart == nil {
					return collectTools(tools, order), usage, outLen, false, fmt.Errorf("model stream produced no output for %s (waited %s); the provider may be stalled or the model is taking too long to start — try a faster model, lower reasoning effort, or narrow the prompt", idle, waited)
				}
				return collectTools(tools, order), usage, outLen, false, fmt.Errorf("model stream went idle for %s after producing output (waited %s total); the provider may have stalled mid-reply", idle, waited)
			}
		} else {
			r := <-ch
			d, err = r.d, r.err
		}
		recvTimer.Stop()
		if err == io.EOF {
			break
		}
		if err != nil {
			settle(false)
			return collectTools(tools, order), usage, outLen, false, err
		}

		switch d.Kind {
		case provider.DeltaText:
			if d.Text == "" {
				continue
			}
			p := ensureText()
			p.Text += d.Text
			outLen += len(d.Text)
			h.Delta(asst.ID, p.ID, "text", d.Text)
			if len(tools) == 0 {
				if looping, kind, unit := textWatch.looping(p.Text); looping {
					cause = &repetitionError{kind: kind, unit: unit}
					break loop
				}
			}
		case provider.DeltaReasoning:
			if d.Text == "" {
				continue
			}
			p := ensureReasoning()
			p.Text += d.Text
			h.Delta(asst.ID, p.ID, "reasoning", d.Text)
			if len(tools) == 0 {
				if looping, kind, unit := reasonWatch.looping(p.Text); looping {
					cause = &repetitionError{kind: kind, unit: unit}
					break loop
				}
			}
		case provider.DeltaToolStart:
			p := ensureTool(d.ToolIndex, d.ToolID, d.ToolName)
			if p.Tool.Name == "" && d.ToolName == "" {
				p.Tool.Name = "unknown"
			}
			// Persist the tool start so reconnecting clients see it.
			h.UpdateMessage(asst)
			h.Emit(core.EvToolDelta, map[string]any{
				"sessionID": h.ID(), "messageID": asst.ID, "partID": p.ID,
				"tool": p.Tool.Name, "callID": p.Tool.CallID, "state": core.StateStreaming,
			})
		case provider.DeltaToolArgs:
			p := ensureTool(d.ToolIndex, "", "")
			if d.Args == "" {
				continue
			}
			p.Tool.RawInput += d.Args
			h.Emit(core.EvToolDelta, map[string]any{
				"sessionID": h.ID(), "messageID": asst.ID, "partID": p.ID,
				"delta": d.Args,
			})
		case provider.DeltaToolEnd:
			if p, ok := tools[d.ToolIndex]; ok {
				// The arguments are complete, which is not the same as the call having
				// started: it still has to clear the gate and, for anything that shares
				// a step with a write, wait its wave. Running arrives from the engine
				// when the wave actually takes it up.
				p.Tool.State = core.StateQueued
			}
		case provider.DeltaUsage:
			if d.Usage != nil {
				usage = d.Usage
			}
		case provider.DeltaDone:
			if cause != nil {
				break loop
			}
			goto finished
		}
		if time.Since(lastSave) >= time.Second && (textPart != nil || reasonPart != nil) {
			h.UpdateMessage(asst)
			lastSave = time.Now()
		}
	}

finished:
	settle(true)
	if cause != nil {
		return collectTools(tools, order), usage, outLen, false, cause
	}
	return collectTools(tools, order), usage, outLen, false, nil
}

func collectTools(tools map[int]*core.Part, order []int) []*core.Part {
	if len(order) == 0 {
		return nil
	}
	out := make([]*core.Part, 0, len(order))
	for _, idx := range order {
		out = append(out, tools[idx])
	}
	return out
}
