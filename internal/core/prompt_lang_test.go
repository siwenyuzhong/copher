package core

import "testing"

// The prompt carries the UI language so the engine's reasoning and answer can
// follow the interface rather than whichever language the prompt text happens
// to be written in.
func TestPromptCarriesUILanguage(t *testing.T) {
	p := Prompt{Text: "hello", Lang: "zh"}
	if p.Lang != "zh" {
		t.Fatalf("Prompt.Lang = %q, want zh", p.Lang)
	}
}
