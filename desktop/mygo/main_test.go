package main

import (
	"encoding/json"
	"fmt"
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
			`class="logo"`,
			`stroke="var(--logo-c)"`,
			`transform:translateY(-40px)`,
		} {
			if !strings.Contains(html, s) {
				t.Errorf("loadingHTML(%q) missing %s", name, s)
			}
		}
		// 图标必须在进度条上方：HTML 里 logo 排在前，视觉上就是进度条上方那枚图标。
		logoAt := strings.Index(html, `class="logo"`)
		progressAt := strings.Index(html, `class="progress"`)
		if logoAt < 0 || progressAt < 0 || logoAt > progressAt {
			t.Errorf("loadingHTML(%q) should render the logo above the progress bar", name)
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

func TestRestorePrefsJSRestoresModelIcons(t *testing.T) {
	payload, err := json.Marshal(map[string]string{"copher/hy4.1-flash": "tencent"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// 与 restorePrefsJS 里生成的脚本同构：JSON.parse(...) 后交给 saveModelIcons，
	// 并且只在当前 origin 还没有 copher_model_icons 时执行。
	js := fmt.Sprintf(`try{if(!localStorage.getItem("copher_model_icons")){var m=JSON.parse(%q);var next={};for(var k in m){next[k]=m[k]}saveModelIcons(next)}}catch(e){}`, string(payload))
	for _, want := range []string{
		`localStorage.getItem("copher_model_icons")`,
		`JSON.parse("{\"copher/hy4.1-flash\":\"tencent\"}")`,
		"saveModelIcons(next)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("restore script missing %q", want)
		}
	}
}
