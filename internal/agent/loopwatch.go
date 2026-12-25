package agent

import (
	"strings"
)

// errRepetition is what consume reports when the model's output degenerates into
// saying the same thing over and over. It is not a provider failure: the stream
// was cut on purpose, and the turn loop answers it with a correction and another
// ask instead of a retry ladder. The cause carries what the model repeated, so the
// correction can name it instead of being a vague warning the model has to guess
// at.
type repetitionError struct {
	kind string // "long" | "short" — which test fired
	unit string // the fragment the model kept saying
}

func (e *repetitionError) Error() string {
	return "model output degenerated into a repetition loop"
}

// Is lets errors.Is match any *repetitionError against the bare type, so the turn
// loop can write errors.Is(cerr, &repetitionError{}) without holding a pointer to
// the exact instance consume built.
func (e *repetitionError) Is(target error) bool {
	_, ok := target.(*repetitionError)
	return ok
}

// loopWatch watches one growing text channel — the answer or the reasoning — for
// the shape a stuck model falls into: "让我读 X。继续。让我读 X。继续。" said
// dozens of times, or the same half-written tool markup echoed until the output
// cap. The step and failure guards in the turn loop never see this, because it
// all happens inside one stream that keeps producing tokens.
//
// The test is deliberately blunt, in two shapes. A sentence of at least 8 runes
// appearing 8 or more times inside the last 1500 runes is a loop, not prose.
// That misses the short-phrase cycle — "好。执行。我执行。让我执行。" — where
// every segment is under the length floor, so a second test counts diversity:
// two dozen sentences drawn from a handful of distinct ones is the same echo.
// Legitimate writing almost never repeats this densely, and the remedy for a
// false positive is only a nudge and one re-ask, not a lost turn.
type loopWatch struct {
	// checked is the byte length at the last check, so the scan runs at most once
	// per kilobyte of growth instead of once per delta.
	checked int
	// recyclable is set by a cut: the next stream may be judged from a clean slate
	// again, so the unit this watch found is remembered once and reused rather than
	// rescanned from the same tail on the very first byte of the new stream.
	recyclable bool
	// unit is the fragment the model was repeating when it was cut, held for the
	// next stream's correction.
	unit string
	// kind is "long" or "short", the shape the unit came from.
	kind string
}

// looping reports whether this stream has degenerated, together with the fragment
// it was repeating. The cause matters as much as the verdict: a correction that
// says "you are repeating yourself" leaves the model to guess which words, and
// guessing is exactly what it is bad at.
func (w *loopWatch) looping(text string) (bool, string, string) {
	if len(text)-w.checked < 1024 {
		return false, "", ""
	}
	w.checked = len(text)
	r := []rune(text)
	if len(r) < 400 {
		return false, "", ""
	}
	tail := string(r[max(0, len(r)-1500):])
	segs := strings.FieldsFunc(tail, isSentenceEnd)
	counts := map[string]int{}
	for i, seg := range segs {
		// The window cuts mid-sentence at both ends: a fragment is a piece of
		// prose, not a sentence the model chose to say again. The first segment
		// may have lost its head and the last is still being written, so only
		// segments terminated on both sides inside the window are counted.
		if i == 0 || i == len(segs)-1 {
			continue
		}
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		counts[seg]++
		if len([]rune(seg)) >= 8 {
			if n := strings.Count(tail, seg); n >= 8 {
				return true, "long", clipUnit(seg)
			}
		}
	}
	// The short-phrase cycle never clears the length floor above, so judge the
	// window by diversity instead: dozens of sentences drawn from a handful of
	// distinct ones is an echo, however short each piece is.
	total, top := 0, 0
	var topUnit string
	for seg, n := range counts {
		total += n
		if n > top {
			top, topUnit = n, seg
		}
	}
	if total >= 24 && len(counts) <= 6 && top >= 10 {
		return true, "short", clipUnit(topUnit)
	}
	return false, "", ""
}

// clipUnit keeps the correction short enough to read and cheap to send: the
// fragment is a quote of what the model said, not the whole tail it said it in.
func clipUnit(seg string) string {
	if u := []rune(seg); len(u) > 200 {
		return string(u[:200]) + "…"
	}
	return seg
}

// reuse carries the repeat unit found in the previous stream into the next one, so
// the correction that follows names the same fragment without a fresh scan. The
// new stream is judged on its own growth; only the unit is inherited.
func (w *loopWatch) reuse() (string, string) {
	w.recyclable = false
	return w.kind, w.unit
}

// hold records a repeat unit found in this stream, for the next stream to reuse.
func (w *loopWatch) hold(kind, unit string) {
	if w.recyclable {
		return
	}
	w.kind, w.unit = kind, unit
	w.recyclable = true
}

// isSentenceEnd splits a stream into candidate repeated units.
func isSentenceEnd(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '!', '?', ';', '.', '\n':
		return true
	}
	return false
}
