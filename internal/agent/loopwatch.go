package agent

import (
	"errors"
	"strings"
)

// errRepetition is what consume reports when the model's output degenerates into
// saying the same thing over and over. It is not a provider failure: the stream
// was cut on purpose, and the turn loop answers it with a correction and another
// ask instead of a retry ladder.
var errRepetition = errors.New("model output degenerated into a repetition loop")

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
}

func (w *loopWatch) looping(text string) bool {
	if len(text)-w.checked < 1024 {
		return false
	}
	w.checked = len(text)
	r := []rune(text)
	if len(r) < 400 {
		return false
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
		if len([]rune(seg)) >= 8 && strings.Count(tail, seg) >= 8 {
			return true
		}
	}
	// The short-phrase cycle never clears the length floor above, so judge the
	// window by diversity instead: dozens of sentences drawn from a handful of
	// distinct ones is an echo, however short each piece is.
	total, top := 0, 0
	for _, n := range counts {
		total += n
		if n > top {
			top = n
		}
	}
	return total >= 24 && len(counts) <= 6 && top >= 10
}

func isSentenceEnd(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '!', '?', ';', '.', '\n':
		return true
	}
	return false
}
