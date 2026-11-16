package agent

import (
	"io"
	"strings"
	"testing"

	"copher/internal/provider"
)

// srcStream feeds canned deltas — the model's wire, as text chunks the way
// streaming actually arrives, marker split across boundaries included.
type srcStream struct {
	deltas []provider.Delta
	i      int
}

func (s *srcStream) Recv() (provider.Delta, error) {
	if s.i >= len(s.deltas) {
		return provider.Delta{}, io.EOF
	}
	d := s.deltas[s.i]
	s.i++
	return d, nil
}
func (s *srcStream) Close() error { return nil }

// drain reads the wrapper to EOF and returns what came out, per channel.
func drain(t *testing.T, parts ...string) (answer, reasoning string) {
	t.Helper()
	var a, r strings.Builder
	deltas := make([]provider.Delta, 0, len(parts))
	for _, p := range parts {
		deltas = append(deltas, provider.Delta{Kind: provider.DeltaText, Text: p})
	}
	st := newThinkStream(&srcStream{deltas: deltas})
	for {
		d, err := st.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		switch d.Kind {
		case provider.DeltaText:
			a.WriteString(d.Text)
		case provider.DeltaReasoning:
			r.WriteString(d.Text)
		}
	}
	return a.String(), r.String()
}

// A stray close without an open is the template eating its opening tag. What
// preceded the close was already told as the answer, live — the retype after
// the close is the duplicate, and the duplicate is what goes. The marker
// itself never reaches anybody.
func TestInlineThinkIsFiledAsReasoningAndTheReEchoDropped(t *testing.T) {
	first := "服务器磁盘情况如下：\n\n表格……\n\n主要问题：数据盘 89%。需要我进一步查看吗？"
	answer, reasoning := drain(t, first+"\n\n", "<"+" /think"+">", "\n\n"+first)
	if strings.Contains(answer, "think") || strings.Contains(reasoning, "think") {
		t.Fatalf("a marker survived into the stream: %q %q", answer, reasoning)
	}
	if answer != first+"\n\n" {
		t.Fatalf("the answer was not kept once while its re-echo was: %q", answer)
	}
	if strings.Contains(answer, "89") && strings.Count(answer, "服务器磁盘情况如下") != 1 {
		t.Fatalf("the paragraph was said twice: %q", answer)
	}
}

// Tags split across two deltas and written with spaces between the symbols —
// the shapes a chunking provider actually produces.
func TestSplitAndSpacedTagsStillRead(t *testing.T) {
	answer, reasoning := drain(t,
		"thinking words ",
		"< thi",
		"nk>",
		" and ",
		"the answer ends here, at least long enough to be a sentence.\n\n",
		"</think>",
		"thinking words and the answer ends here, at least long enough to be a sentence.",
	)
	if strings.Contains(reasoning, "<") || strings.Contains(answer, "<") {
		t.Fatalf("a tag leaked into the text: %q %q", answer, reasoning)
	}
	if answer != "thinking words " {
		t.Fatalf("text before the open tag is the answer: %q", answer)
	}
	if reasoning != " and the answer ends here, at least long enough to be a sentence.\n\n" {
		t.Fatalf("text between the tags is reasoning: %q", reasoning)
	}
}

// An open tag mid-answer is a model losing its thread: what came before stays
// the answer, what follows becomes reasoning, nothing is swallowed.
func TestAnswerThenInlineThinkKeepsBothInTheirPlaces(t *testing.T) {
	answer, reasoning := drain(t,
		"磁盘情况如下，这是正文回答。",
		thinkOpenTag,
		"这里又在思考别的事情了，一段足够长的反思文字。",
		thinkCloseTag,
	)
	if answer != "磁盘情况如下，这是正文回答。" {
		t.Fatalf("the answer before the block moved: %q", answer)
	}
	if reasoning != "这里又在思考别的事情了，一段足够长的反思文字。" {
		t.Fatalf("the inline think was not reasoning: %q", reasoning)
	}
}

// Ordinary text with angle brackets is nobody's marker and must not be touched —
// a shell redirect, a comparison, another tag.
func TestAngleBracketsThatAreNotMarkersPassThrough(t *testing.T) {
	all := "echo hi < file\nif a < b then\n</thinking>\nthe <b> tag in html"
	answer, reasoning := drain(t, all)
	if answer != all {
		t.Fatalf("not-markers were altered: %q", answer)
	}
	if reasoning != "" {
		t.Fatalf("ordinary text was demoted to reasoning: %q", reasoning)
	}
}

// The stream ends with a half-typed tag: the held bytes are text after all, and
// a truncated answer must not silently lose characters.
func TestATruncatedMarkerGoesOutAsText(t *testing.T) {
	answer, _ := drain(t, "the answer trails off with a half mar", "k <")
	if answer != "the answer trails off with a half mark <" {
		t.Fatalf("the held tail vanished or was swallowed: %q", answer)
	}
}

// A closed block followed by genuinely NEW prose is not an echo: withholding
// what the model has not said yet would be a quieter corruption.
func TestNewProseAfterTheCloseIsStillSaid(t *testing.T) {
	long := "first the thinking, a reasonably long piece of it indeed."
	answer, reasoning := drain(t, thinkOpenTag+"\n", long, "\n"+thinkCloseTag,
		"\n\n顺带提醒：那个密码早就泄露了，记得轮换服务器口令，这条得说给主人听。")
	if reasoning != "\n"+long+"\n" {
		t.Fatalf("wrong reasoning: %q", reasoning)
	}
	if !strings.HasPrefix(answer, "\n\n顺带提醒") || !strings.Contains(answer, "轮换服务器口令") {
		t.Fatalf("new text after the close was mistaken for an echo: %q", answer)
	}
}

// The echo test survives the model retyping the same paragraph with different
// punctuation and spacing, which is exactly how a retyped paragraph looks.
func TestAnEchoWithRewrittenPunctuationIsStillAnEcho(t *testing.T) {
	first := "The disk is 89% full. Consider cleaning /System/Volumes/Data!"
	again := "The disk is 89% full — consider cleaning /System/Volumes/Data."
	answer, reasoning := drain(t, first, "  ", "</think>", again)
	if answer != first+"  " {
		t.Fatalf("the answer area holds more than the live prose: %q", answer)
	}
	if reasoning != "" {
		t.Fatalf("nothing here was thinking: %q", reasoning)
	}
}

// An echo that only looks like one until the paragraph finishes — a genuine
// continuation that starts with the same words — must still be said whole.
func TestAContinuationSharingItsOpeningWordsIsNotAnEcho(t *testing.T) {
	long := "the report covers every partition in detail and finds two problems"
	answer, reasoning := drain(t, long, "</think>", long+", and the second one needs attention tonight")
	if reasoning != "" {
		t.Fatalf("nothing here was thinking: %q", reasoning)
	}
	if !strings.Contains(answer, "needs attention tonight") {
		t.Fatalf("a continuation was dropped as an echo: %q", answer)
	}
}
