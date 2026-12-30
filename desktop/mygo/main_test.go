package main

import (
	"strings"
	"testing"
)

func TestLoadingHTMLUsesThemedProgressBar(t *testing.T) {
	for name, want := range themePalettes {
		html := loadingHTML(name)
		for _, s := range []string{
			`data-theme="` + want.Name + `"`,
			`--c-canvas:` + want.Canvas,
			`--c-accent:` + want.Accent,
			`class="progress" role="progressbar"`,
			`正在启动 Copher…`,
		} {
			if !strings.Contains(html, s) {
				t.Errorf("loadingHTML(%q) missing %s", name, s)
			}
		}
		if strings.Contains(html, "spinner") {
			t.Errorf("loadingHTML(%q) still contains the old spinner", name)
		}
	}
}

func TestThemePaletteFallsBackToDark(t *testing.T) {
	if got := themePalette("unknown"); got != themePalettes["dark"] {
		t.Fatalf("themePalette(unknown) = %+v, want dark", got)
	}
}
