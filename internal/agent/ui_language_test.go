package agent

import (
	"strings"
	"testing"
)

func TestWithUILangDirectiveFollowsTheInterface(t *testing.T) {
	base := "You are copher. Language: answer in the language the user wrote in, and think in it too."
	zh := withUILangDirective(base, "zh")
	if !strings.Contains(zh, "<ui_language>") || !strings.Contains(zh, "都必须只使用中文") {
		t.Fatalf("missing Chinese directive: %q", zh)
	}
	if strings.Contains(zh, uiLangDirectiveEn) {
		t.Fatal("Chinese directive also contains the English one")
	}
	// A steer to English replaces the Chinese block rather than stacking two
	// conflicting language instructions.
	en := withUILangDirective(zh, "en")
	if !strings.Contains(en, "Every reasoning step and every output") || strings.Contains(en, "都必须只使用中文") {
		t.Fatalf("switching to English did not replace the Chinese block: %q", en)
	}
	if strings.Count(en, "<ui_language>") != 1 {
		t.Fatalf("expected exactly one language block, got %d", strings.Count(en, "<ui_language>"))
	}
	if got := withUILangDirective(base, "fr"); got != base {
		t.Fatalf("unrecognized language must leave the prompt untouched, got %q", got)
	}
	if got := normalizeUILang("zh-CN"); got != "zh" {
		t.Fatalf("normalizeUILang(zh-CN) = %q, want zh", got)
	}
}
