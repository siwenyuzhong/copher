package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
	"github.com/mattn/go-isatty"
	"github.com/muesli/termenv"

	"copher/internal/core"
	"copher/internal/session"
)

// eventPrinter turns a headless run's event stream into a readable page. Raw
// deltas used to land on stdout as unstyled prose, which threw away the markup
// the model had written; now every text block is rendered with the same
// markdown engine the TUI uses, and the turn's closing answer — the conclusion
// — is framed so it is the one thing the reader cannot miss.
type eventPrinter struct {
	jsonMode bool
	in       *bufio.Reader
	width    int
	styled   bool
	// text buffers the answer still streaming. It is flushed at the next tool
	// completion so the blocks never interleave, and the last buffer is what
	// gets the frame. tools counts completed tool steps: a tool-using turn ends
	// with a conclusion worth framing, a one-shot answer is shown with the
	// header alone. start is when the run began, because the wall time the
	// header quotes is the reader's question to the answer, as in the TUI.
	text  strings.Builder
	tools int
	start time.Time
}

func newEventPrinter(jsonMode bool, in *bufio.Reader) *eventPrinter {
	width := 100
	if w, _, err := term.GetSize(os.Stdout.Fd()); err == nil && w > 20 {
		width = w
	}
	styled := isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd())
	if styled {
		// Spell the profile out: left to itself termenv fires OSC 11 and a
		// cursor-position query at the terminal, and the replies land in the
		// output the reader is trying to read. The background is pinned the
		// same way — every style here carries its own ink.
		lipgloss.SetColorProfile(termenv.TrueColor)
		lipgloss.SetHasDarkBackground(true)
	}
	return &eventPrinter{
		jsonMode: jsonMode,
		in:       in,
		width:    width,
		styled:   styled,
		start:    time.Now(),
	}
}

// bodyLine is the width an unframed block is laid out at: one cell short of the
// terminal, because a line that ends in the last column makes some terminals
// wrap.
func (p *eventPrinter) bodyLine() int { return max(p.width-1, 20) }

// handleEvent consumes one event and reports whether the caller should stop
// reading (the session went idle).
func (p *eventPrinter) handleEvent(ctx context.Context, a *session.Actor, ev core.Event) (bool, error) {
	if p.jsonMode {
		data, _ := json.Marshal(ev)
		fmt.Println(string(data))
		return ev.Type == core.EvSessionIdle, nil
	}
	switch ev.Type {
	case core.EvPartDelta:
		m := asMap(ev.Data)
		if f, _ := m["field"].(string); f == "text" {
			if d, ok := m["delta"].(string); ok && d != "" {
				p.text.WriteString(d)
			}
		}
	case core.EvToolDelta:
		m := asMap(ev.Data)
		state, _ := m["state"].(string)
		if state == core.StateDone || state == core.StateError {
			p.tools++
			name, _ := m["tool"].(string)
			p.flushText(false)
			mark := "ok"
			if state == core.StateError {
				mark = "error"
			}
			fmt.Fprintf(os.Stderr, "\n[tool] %s: %s\n", name, mark)
		}
	case core.EvPermissionRequested:
		p.flushText(false)
		req, ok := ev.Data.(core.PermissionRequest)
		if !ok {
			fmt.Fprintf(os.Stderr, "\n[permission] %v\n", ev.Data)
			break
		}
		fmt.Fprintf(os.Stderr, "\n[permission] %s\n  action: %s\n  resources: %s\n",
			req.Title, req.Action, strings.Join(req.Resources, ", "))
		fmt.Fprint(os.Stderr, "  allow? [y]es/[a]lways/[N]o: ")
		line, _ := p.in.ReadString('\n')
		d := core.DecisionReject
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			d = core.DecisionOnce
		case "a", "always":
			d = core.DecisionAlways
		}
		if err := a.ReplyPermission(req.ID, d); err != nil {
			return false, err
		}
	case core.EvFormCreated:
		p.flushText(false)
		var form *core.Form
		switch f := ev.Data.(type) {
		case *core.Form:
			form = f
		case core.Form:
			form = &f
		}
		if form == nil {
			break
		}
		answers := askForm(p.in, form)
		if err := a.ReplyForm(form.ID, answers); err != nil {
			return false, err
		}
	case core.EvTurnFailed:
		p.flushText(false)
		m := asMap(ev.Data)
		msg, _ := m["error"].(string)
		fmt.Fprintf(os.Stderr, "\n[turn failed] %s\n", msg)
	case core.EvNotice:
		p.flushText(false)
		m := asMap(ev.Data)
		msg, _ := m["message"].(string)
		if msg != "" {
			fmt.Fprintf(os.Stderr, "\n[notice] %s\n", msg)
		}
	case core.EvCompactionStarted:
		p.flushText(false)
		fmt.Fprint(os.Stderr, "\n[compaction] summarizing context...\n")
	case core.EvCompactionCompleted:
		p.flushText(false)
		// The reading the window is left with is the point of the run, and the one
		// thing a headless client cannot work out for itself.
		m := asMap(ev.Data)
		if failed, _ := m["failed"].(bool); failed {
			// A fold that did not land closes its banner with this event too; the
			// reason itself was already printed as a warning notice.
			fmt.Fprint(os.Stderr, "[compaction] failed\n")
			break
		}
		occ, _ := m["contextTokens"].(int)
		win, _ := m["window"].(int)
		if occ > 0 && win > 0 {
			fmt.Fprintf(os.Stderr, "[compaction] done — context %d/%d tokens (%d%%), %d free\n",
				occ, win, occ*100/max(1, win), max(0, win-occ))
			break
		}
		fmt.Fprint(os.Stderr, "[compaction] done\n")
	case core.EvSessionIdle:
		p.flushText(true)
		return true, nil
	}
	return false, nil
}

// flushText paints the buffered answer. A mid-turn block gets the reply header
// only; the idle block of a tool-using turn is the conclusion and gets the
// panel.
func (p *eventPrinter) flushText(final bool) {
	txt := strings.TrimRight(p.text.String(), "\n")
	p.text.Reset()
	if strings.TrimSpace(txt) == "" {
		return
	}
	if final && p.styled && p.tools > 0 {
		fmt.Println()
		fmt.Println(conclusionPanel(txt, p.width, time.Since(p.start), p.tools))
		return
	}
	body := renderMarkdown(txt, p.bodyLine())
	fmt.Println()
	if !p.styled {
		fmt.Println(body)
		return
	}
	fmt.Println(aiStyle.Render(brandName + " ›"))
	fmt.Println(body)
}
