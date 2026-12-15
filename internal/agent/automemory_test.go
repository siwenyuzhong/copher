package agent

import (
	"testing"

	"copher/internal/memory"
)

func TestParseAutoNote(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantKind string
		wantText string
		wantOK   bool
	}{
		{"fact", "fact|The deploy key lives in vault, not .env", memory.KindFact, "The deploy key lives in vault, not .env", true},
		{"decision", "decision|Use Landlock for process sandbox", memory.KindDecision, "Use Landlock for process sandbox", true},
		{"unknown kind falls back to fact", "opini|User prefers concise answers", memory.KindFact, "User prefers concise answers", true},
		{"none", "NONE", "", "", false},
		{"none with period", "none.", "", "", false},
		{"no separator", "just a sentence", "", "", false},
		{"empty text", "gotcha|", "", "", false},
		{"extra lines ignored", "preference|answer in Chinese\nand more text here", memory.KindPreference, "answer in Chinese", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, text, ok := parseAutoNote(tc.in)
			if ok != tc.wantOK || kind != tc.wantKind || text != tc.wantText {
				t.Fatalf("parseAutoNote(%q) = (%q,%q,%v), want (%q,%q,%v)",
					tc.in, kind, text, ok, tc.wantKind, tc.wantText, tc.wantOK)
			}
		})
	}
}
