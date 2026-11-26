package provider

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// Fake is a deterministic offline provider. It is useful for development,
// demos and tests. It can demonstrate a tool round-trip when the prompt asks to
// list files.
type Fake struct {
	id string
}

// NewFake builds an offline provider.
func NewFake(id string) *Fake { return &Fake{id: id} }

func (f *Fake) ID() string { return f.id }

func (f *Fake) Stream(ctx context.Context, req Request) (Stream, error) {
	// Queued steers arrive as several user messages before one Stream call; a
	// real model reads them all, so execute every trailing explicit call in
	// order instead of only the last one.
	var calls []string
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role != "user" || !strings.HasPrefix(m.Text, toolMarker) {
			break
		}
		calls = append(calls, strings.TrimPrefix(m.Text, toolMarker))
	}
	if len(calls) > 0 {
		for i, j := 0, len(calls)-1; i < j; i, j = i+1, j-1 {
			calls[i], calls[j] = calls[j], calls[i]
		}
		return fakeToolStream(ctx, calls), nil
	}
	last := ""
	lastRole := ""
	for _, m := range req.Messages {
		if m.Role == "user" && m.Text != "" {
			last = m.Text
			lastRole = m.Role
		}
	}
	// After a tool result, summarize it.
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "tool" {
			lastRole = "tool"
			last = req.Messages[i].Text
			break
		}
		if req.Messages[i].Role == "user" {
			break
		}
	}

	var reply string
	switch {
	case lastRole == "tool":
		reply = "Tool finished. Here is the result:\n\n```\n" + clip(last, 1500) + "\n```\n\n" +
			"This is the offline `fake/echo` provider. Configure a real provider in `~/.config/copher/copher.jsonc` for actual reasoning."
	case strings.Contains(strings.ToLower(last), "name this conversation"):
		reply = titleOf(last)
	case strings.Contains(strings.ToLower(last), "list files"):
		reply = "I'll list the files in the working directory."
	case strings.TrimSpace(last) == "":
		reply = "Hello. I am the offline echo provider. Send a prompt, or configure a real model."
	default:
		reply = "You said:\n\n> " + clip(strings.TrimSpace(last), 2000) + "\n\n" +
			"_(offline `fake/echo` provider — no model call was made)_"
	}

	return &fakeStream{ctx: ctx, text: reply, callTool: strings.Contains(strings.ToLower(last), "list files") && lastRole != "tool"}, nil
}

type fakeStream struct {
	ctx      context.Context
	text     string
	callTool bool
	pos      int
	stage    int
	queue    []Delta
}

func (s *fakeStream) Recv() (Delta, error) {
	for len(s.queue) == 0 {
		select {
		case <-s.ctx.Done():
			return Delta{}, s.ctx.Err()
		case <-time.After(time.Millisecond):
		}
		switch s.stage {
		case 0:
			if s.callTool {
				s.queue = append(s.queue,
					Delta{Kind: DeltaToolStart, ToolIndex: 0, ToolID: "call_fake_1", ToolName: "glob"},
					Delta{Kind: DeltaToolArgs, ToolIndex: 0, Args: `{"pattern":"*"}`},
					Delta{Kind: DeltaToolEnd, ToolIndex: 0},
				)
				s.stage = 3
				continue
			}
			s.stage = 1
		case 1:
			if s.pos >= len(s.text) {
				s.queue = append(s.queue,
					Delta{Kind: DeltaUsage, Usage: &Usage{Input: EstimateTokens(s.text), Output: len(s.text)/4 + 1}},
					Delta{Kind: DeltaDone})
				s.stage = 2
				continue
			}
			n := 12
			if s.pos+n > len(s.text) {
				n = len(s.text) - s.pos
			}
			chunk := s.text[s.pos : s.pos+n]
			s.pos += n
			s.queue = append(s.queue, Delta{Kind: DeltaText, Text: chunk})
		case 2:
			return Delta{}, io.EOF
		case 3:
			s.stage = 2
		}
	}
	d := s.queue[0]
	s.queue = s.queue[1:]
	return d, nil
}

func (s *fakeStream) Close() error { return nil }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// toolMarker starts a prompt that names a tool to call, for example
// `[[tool]] todo {"action":"list"}`. The rest of the prompt becomes the tool's
// JSON arguments and the turn ends right after the call, so a test asserts on one
// tool round-trip instead of a whole conversation.
const toolMarker = "[[tool]] "

func fakeToolStream(ctx context.Context, rests []string) *fakeStream {
	s := &fakeStream{ctx: ctx, stage: 2}
	names := make([]string, 0, len(rests))
	for i, rest := range rests {
		name, args := rest, "{}"
		if j := strings.IndexByte(rest, ' '); j >= 0 {
			name, args = rest[:j], rest[j+1:]
		}
		names = append(names, name)
		s.queue = append(s.queue,
			Delta{Kind: DeltaToolStart, ToolIndex: i, ToolID: fmt.Sprintf("call_fake_%d", i+1), ToolName: name},
			Delta{Kind: DeltaToolArgs, ToolIndex: i, Args: args},
			Delta{Kind: DeltaToolEnd, ToolIndex: i},
		)
	}
	s.text = "Called " + strings.Join(names, ", ") + "."
	return s
}

// titleOf answers a titling request offline with the first few words of the
// prompt the agent wrapped in <prompt> tags.
func titleOf(s string) string {
	if i := strings.Index(s, "<prompt>"); i >= 0 {
		rest := s[i+len("<prompt>"):]
		if j := strings.Index(rest, "</prompt>"); j >= 0 {
			s = rest[:j]
		}
	}
	words := strings.Fields(strings.ReplaceAll(s, "\n", " "))
	if len(words) > 6 {
		words = words[:6]
	}
	return strings.Join(words, " ")
}
