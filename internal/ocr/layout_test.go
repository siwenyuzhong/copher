package ocr

import (
	"strings"
	"testing"
)

// A code line Vision split into three observations is one line of text again, and
// the three stay in the order they are read, not the order they were emitted.
func TestLayoutJoinsBlocksThatShareALine(t *testing.T) {
	out := strings.Join([]string{
		"E 18.3 85.0 313.4 102.0\t0.300\terror: cannot find symbol 'X'",
		"E 311.3 85.0 480.2 100.0\t0.300\tat line 102 column 9",
		"E 18.3 24.0 480.2 41.0\t0.300\terrOr: cannot find symbol 'X' at line 100",
		"E 18.3 115.0 480.2 132.0\t0.300\terror: cannot find symbol 'X' at line 103",
	}, "\n")

	got := readVision(out)
	want := "errOr: cannot find symbol 'X' at line 100\n" +
		"error: cannot find symbol 'X' at line 102 column 9\n" +
		"error: cannot find symbol 'X' at line 103"
	if got != want {
		t.Fatalf("layout =\n%q\nwant\n%q", got, want)
	}
}

// Lines come back top to bottom even when the engine emits them out of order.
func TestLayoutOrdersLinesTopToBottom(t *testing.T) {
	out := strings.Join([]string{
		"E 0 100 100 120\t0.9\tsecond",
		"E 0 10 100 30\t0.9\tfirst",
		"E 0 200 100 220\t0.9\tthird",
	}, "\n")
	if got := readVision(out); got != "first\nsecond\nthird" {
		t.Fatalf("order = %q", got)
	}
}

// The gap between two boxes is the only evidence of a space: welded words make a
// model misread the line, so a real gap has to survive.
func TestLayoutKeepsTheSpacesVisionDropped(t *testing.T) {
	out := strings.Join([]string{
		"E 10 10 60 26\t0.9\tTotal:",
		"E 75 10 140 26\t0.9\t1234.00",
		"E 150 10 200 26\t0.9\tUSD",
	}, "\n")
	if got := readVision(out); got != "Total: 1234.00 USD" {
		t.Fatalf("spacing = %q", got)
	}
}

// Chinese is written without spaces between characters, so two adjacent CJK boxes
// must not acquire one.
func TestLayoutDoesNotSpaceBetweenChinese(t *testing.T) {
	out := strings.Join([]string{
		"E 10 10 40 26\t0.9\t视觉",
		"E 44 10 60 26\t0.9\t开启",
	}, "\n")
	if got := readVision(out); got != "视觉开启" {
		t.Fatalf("cjk spacing = %q", got)
	}
}

// A block that came back garbled by the English pass is replaced by the Chinese
// pass's reading of the same box; an English block keeps the English reading.
func TestMergePassesKeepsEachBlockInItsOwnScript(t *testing.T) {
	out := strings.Join([]string{
		// the same two boxes, read by both orderings
		"E 10 10 60 26\t0.9\tAENE",
		"E 70 10 160 26\t0.9\tProvider: xiaomi",
		"Z 10 10 60 26\t0.9\t模型配置",
		"Z 70 10 160 26\t0.9\tProvider: xiaomi",
	}, "\n")
	if got := readVision(out); got != "模型配置 Provider: xiaomi" {
		t.Fatalf("merge = %q", got)
	}
}

// An engine that answered in plain text is still an answer.
func TestReadVisionFallsBackToPlainText(t *testing.T) {
	if got := readVision("just words\nand more\n"); got != "just words\nand more" {
		t.Fatalf("plain = %q", got)
	}
}
