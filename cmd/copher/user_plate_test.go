package main

import (
	"copher/internal/core"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// A submitted user turn must read as one grey slab with a >_ marker: the
// marker and the words share the plate's background and the words keep it
// after lipgloss's inner resets. Without that the "你好" above a Thought
// block was bare text, indistinguishable from the model's reasoning.
func TestUserTurnRendersAsOneGreyPlate(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	prevWidth := transcriptWidth
	transcriptWidth = 100
	defer func() { transcriptWidth = prevWidth }()

	applyInputPlate(false)
	body := renderUserTurn("你好")
	if got := ansi.Strip(body); !strings.Contains(got, " >_ 你好") || !strings.HasSuffix(strings.TrimRight(got, " "), "你好") {
		t.Fatalf("user turn lost its >_ marker: %q", got)
	}
	// Every reset inside the line must be followed by the plate's background
	// again, so neither the marker nor the words ever sit on the page itself.
	wantBG := "\x1b[48;2;215;215;215m"
	for i := 0; i < len(body); {
		if strings.HasPrefix(body[i:], "\x1b[0m") {
			rest := body[i+4:]
			if !strings.HasPrefix(rest, wantBG) && !strings.HasPrefix(rest, "\x1b[38;2;228;228;231m") {
				t.Fatalf("reset dropped the plate background: %q", body)
			}
			i += 4
			continue
		}
		i++
	}
	if strings.Count(body, wantBG) < 3 {
		t.Fatalf("plate background missing under marker or words: %q", body)
	}

	// The persisted transcript path must agree with the live echo.
	blocks := blocksFromMessage(&core.Message{
		Role:  core.RoleUser,
		Parts: []*core.Part{{Type: core.PartText, Text: "你好"}},
	}, false, 0, 100, 0)
	if len(blocks) != 1 || !strings.Contains(blocks[0].body, wantBG) || !strings.Contains(ansi.Strip(blocks[0].body), ">_ 你好") {
		t.Fatalf("history user turn not on the plate: %+v", blocks)
	}
}
