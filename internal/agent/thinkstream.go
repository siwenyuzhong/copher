package agent

import (
	"io"
	"strings"
	"unicode"

	"copher/internal/provider"
)

// Some small and mid models write their thinking inline in the answer field —
// "…<think>…" style markers, here the chat-template dialect "<" + "think" + ">" —
// instead of on the reasoning channel their server would provide, and quite a few
// of them then say the finished answer *again*, because the model has no idea it
// already said it. Typed into one text stream that is both a visible closing tag
// sitting in the answer and the same paragraph twice. This wrapper reads the text
// stream and re-files it: prose outside the markers is answer, prose between them
// is reasoning the interface already has a column for, and a closing tag followed
// only by a repeat of what was already said is nothing at all.
//
// The re-filing is done here rather than in the providers because every provider
// parses its own wire format, while this shape — one text stream the model can
// write anything into — belongs to the turn loop. What the wrapper emits is also
// what the transcript keeps, so a reloaded conversation and a live stream agree.
//
// The markers are matched with the spaces between their symbols allowed, because
// some templates emit "< /think >" and readers of the output still mean a closing
// tag by it. Any other "<" — a redirect, a comparison, a tag of another program's
// — is text, untouched.

const (
	thinkOpenTag  = "<" + "think" + ">"
	thinkCloseTag = "<" + "/" + "think" + ">"
)

type thinkMode int

const (
	thinkProse  thinkMode = iota // outside any inline think block: answer
	thinkInside                  // between an open and a close: reasoning
	thinkAfter                   // just after a close: watch for a re-echo. A
	// close with no open starts the watch too — that is the template that eats
	// its own opening tag, says the answer, and is prone to saying it twice.
)

// thinkStream wraps a provider stream and hands out re-filed Deltas.
type thinkStream struct {
	inner provider.Stream
	queue []provider.Delta
	head  int
	// mode is where in the model's essay the text stream currently is.
	mode thinkMode
	// held is a "<"-led tail that could still grow into a think tag on the next
	// delta; markers split across chunks are what it is for.
	held string
	// said is everything already emitted as answer or reasoning, for the echo
	// test below.
	said strings.Builder
	// span is the answer stretch held back while the modes watch for a re-echo.
	span strings.Builder
	// finish carries through the Finisher of whatever the provider returned.
	finish provider.Finisher
}

func newThinkStream(st provider.Stream) provider.Stream {
	ts := &thinkStream{inner: st}
	if f, ok := st.(provider.Finisher); ok {
		ts.finish = f
	}
	return ts
}

func (ts *thinkStream) Recv() (provider.Delta, error) {
	for {
		if ts.head < len(ts.queue) {
			d := ts.queue[ts.head]
			ts.head++
			if ts.head == len(ts.queue) {
				ts.queue = ts.queue[:0]
				ts.head = 0
			}
			return d, nil
		}
		d, err := ts.inner.Recv()
		if err != nil {
			if err == io.EOF {
				ts.flush()
				if ts.head < len(ts.queue) {
					continue
				}
			}
			return d, err
		}
		if d.Kind != provider.DeltaText || d.Text == "" {
			ts.queue = append(ts.queue, d)
			continue
		}
		ts.feed(d.Text)
	}
}

func (ts *thinkStream) Close() error { return ts.inner.Close() }

// Finish keeps the truncation answer honest: whoever asks is asking the provider.
func (ts *thinkStream) Finish() string {
	if ts.finish != nil {
		return ts.finish.Finish()
	}
	return ""
}

// feed takes one raw text delta and re-emits it under the right kind.
func (ts *thinkStream) feed(s string) {
	buf := ts.held + s
	ts.held = ""
	for i := 0; i < len(buf); {
		j := strings.IndexByte(buf[i:], '<')
		if j < 0 {
			ts.push(buf[i:])
			break
		}
		if j > 0 {
			ts.push(buf[i : i+j])
		}
		k := i + j
		tag, n, definite := scanThinkTag(buf[k:])
		switch {
		case tag != "":
			ts.handleTag(tag)
			i = k + n
		case definite:
			// Not a think tag and never will be: the "<" goes out as the text
			// it is, and the scan resumes after it.
			ts.push("<")
			i = k + 1
		default:
			// The buffer ran out mid-candidate; hold it for the next delta.
			ts.held = buf[k:]
			i = len(buf)
		}
	}
}

// flush ends the stream: a tail that never completed into a tag was the model's
// own truncation, not a marker, and goes out as the text it looks like. Then the
// span watch closes wherever the modes left it.
func (ts *thinkStream) flush() {
	if ts.held != "" {
		// A held candidate can still be a complete tag whose trailing space was
		// the last thing the model typed.
		if tag, n, _ := scanThinkTag(ts.held); tag != "" {
			ts.handleTag(tag)
			if rest := ts.held[n:]; rest != "" {
				ts.push(rest)
			}
		} else {
			ts.push(ts.held)
		}
		ts.held = ""
	}
	ts.closeSpan()
}

// closeSpan ends the current answer stretch. In thinkAfter the span was withheld
// while it grew; whether it was a re-echo is decided at the end, not on the first
// character — a paragraph that repeats what has already been said needed no
// saying, and one that only looks like a repeat until it is finished has to be
// seen whole before it is dropped or kept. Anywhere else the span is live prose
// whose bytes already went out as they came.
func (ts *thinkStream) closeSpan() {
	if ts.mode == thinkAfter {
		s := ts.span.String()
		ts.span.Reset()
		if s != "" && !isEcho(s, ts.said.String()) {
			ts.emitAnswer(s)
		}
		return
	}
	ts.span.Reset()
}

// scanThinkTag reads a think tag at the head of s, which begins with "<". It
// returns the tag when one is complete (n bytes consumed), or definite=true when
// the bytes rule one out for good; otherwise the candidate may still grow.
// Spaces between the symbols are allowed at every position.
func scanThinkTag(s string) (tag string, n int, definite bool) {
	openAt, closeAt := 0, 0
	openLive, closeLive := true, true
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == ' ' {
			continue
		}
		if openLive {
			if openAt < len(thinkOpenTag) && thinkOpenTag[openAt] == b {
				openAt++
				if openAt == len(thinkOpenTag) {
					return thinkOpenTag, i + 1, false
				}
			} else {
				openLive = false
			}
		}
		if closeLive {
			if closeAt < len(thinkCloseTag) && thinkCloseTag[closeAt] == b {
				closeAt++
				if closeAt == len(thinkCloseTag) {
					return thinkCloseTag, i + 1, false
				}
			} else {
				closeLive = false
			}
		}
		if !openLive && !closeLive {
			return "", i, true
		}
	}
	return "", 0, false
}

// handleTag moves the machine between modes; the markers themselves are
// swallowed, because the interface draws the thinking column and does not need
// the model's fences.
func (ts *thinkStream) handleTag(tag string) {
	if tag == thinkOpenTag {
		if ts.mode == thinkAfter {
			// The held stretch ends here too — whatever it was, the model has
			// moved on to thinking again.
			ts.closeSpan()
		}
		if ts.mode != thinkInside {
			ts.mode = thinkInside
		}
		return
	}
	// A close without an open is a template that signs off after the answer —
	// which is exactly the model that then repeats the answer. The span watch
	// starts either way; whatever the previous mode was, its stretch is over.
	ts.closeSpan()
	ts.mode = thinkAfter
}

// push emits text under the current mode. Prose and reasoning go out as they
// come; the stretch that follows a closing tag is held instead, because it is
// the one stretch that can turn out to be a repeat of what was already said.
func (ts *thinkStream) push(text string) {
	if text == "" {
		return
	}
	switch ts.mode {
	case thinkInside:
		ts.queue = append(ts.queue, provider.Delta{Kind: provider.DeltaReasoning, Text: text})
		ts.said.WriteString(text)
	case thinkAfter:
		// Held, not sent: this stretch is the one that can turn out to be the
		// answer told twice, and only closeSpan knows.
		ts.span.WriteString(text)
	default:
		ts.emitAnswer(text)
	}
}

// emitAnswer sends answer text and remembers it: said is what the turn has
// already told the person, and it is what an echo is measured against. span
// belongs to the held stretch alone — live prose never enters it.
func (ts *thinkStream) emitAnswer(text string) {
	ts.queue = append(ts.queue, provider.Delta{Kind: provider.DeltaText, Text: text})
	ts.said.WriteString(text)
}

// isEcho says whether candidate is only a repeat of what said already holds:
// the same letters and digits from the start, once everything else — spaces,
// punctuation, the width of their typing — is ignored, and long enough that
// "yes" does not match the "yesterday…". A retyped paragraph is never
// byte-identical; this is the comparison that a paragraph retyped actually is.
func isEcho(candidate, said string) bool {
	c := normEcho(candidate)
	s := normEcho(said)
	if len(c) < 20 || len(s) < 20 {
		return false
	}
	if strings.HasPrefix(s, c) {
		return true
	}
	shared := 0
	for shared < len(c) && shared < len(s) && c[shared] == s[shared] {
		shared++
	}
	shorter := len(c)
	if len(s) < shorter {
		shorter = len(s)
	}
	// A copy that trails off into a lightly reworded ending is the retyped
	// paragraph too — that is how these models sign off when they repeat
	// themselves. The overlap must be at least half of what is common, the
	// leftover must fit in a phrase's worth of retyping, and the candidate must
	// not be much bigger than what was said: a longer new answer that merely
	// opens with the same sentence is not an echo.
	return shared*2 >= shorter && shorter-shared <= 24 && len(c) <= len(s)+24
}

func normEcho(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}
