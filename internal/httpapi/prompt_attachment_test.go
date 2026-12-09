package httpapi_test

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/core"
)

// The desktop app and the web page both send an attachment as a name and a payload
// with no path, and the model answers that by calling read on a file that was never
// there. The prompt has to arrive with the copy already written.
func TestAPromptAttachmentIsWrittenWhereTheToolsCanFollow(t *testing.T) {
	// 会话特意落在 app 的工作区里：不带 location 的会话会去系统临时目录下的 scratch
	// 工作区，而这条测试读的是工作区里那份副本。
	a := newJobAPI(t, nil)

	var meta core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"title": "upload", "location": a.app.Cfg.Workdir}, &meta)
	body := "the report says forty-two"
	a.must(http.MethodPost, "/api/sessions/"+meta.ID+"/prompt", a.owner, map[string]any{
		"text": "analyse this",
		"attachments": []map[string]any{{
			"type": "file", "name": "report.txt", "mime": "text/plain",
			"data": base64.StdEncoding.EncodeToString([]byte(body)),
		}},
	}, nil)
	a.must(http.MethodPost, "/api/sessions/"+meta.ID+"/wait?timeout=30s", a.owner, nil, nil)

	var msgs struct {
		Messages []core.Message `json:"messages"`
	}
	a.must(http.MethodGet, "/api/sessions/"+meta.ID+"/messages", a.owner, nil, &msgs)
	if len(msgs.Messages) == 0 {
		t.Fatal("the turn left nothing behind")
	}
	var prompt string
	for _, p := range msgs.Messages[0].Parts {
		if p.Type == core.PartText {
			prompt = p.Text
		}
	}
	if !strings.Contains(prompt, `path=".copher/uploads/report.txt"`) {
		t.Fatalf("the model was not told where the upload went: %q", prompt)
	}
	// The body still rides along inside the marker: the copy is for the tools, not a
	// substitute for what the model was handed.
	if !strings.Contains(prompt, body) {
		t.Fatalf("the attachment text went missing: %q", prompt)
	}
	got, err := os.ReadFile(filepath.Join(a.app.Cfg.Workdir, ".copher", "uploads", "report.txt"))
	if err != nil {
		t.Fatalf("the workspace has no copy of the upload: %v", err)
	}
	if string(got) != body {
		t.Fatalf("the copy holds %q, want %q", got, body)
	}
	// An upload of a picture is not a file in the workspace: its bytes belong to the
	// vision pipeline, and a screenshot dropped beside the user's sources is not what
	// anybody asked for.
	a.must(http.MethodPost, "/api/sessions/"+meta.ID+"/prompt", a.owner, map[string]any{
		"text": "and this one",
		"attachments": []map[string]any{{
			"type": "image", "name": "shot.png", "mime": "image/png",
			"data": base64.StdEncoding.EncodeToString(
				append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 'x')),
		}},
	}, nil)
	a.must(http.MethodPost, "/api/sessions/"+meta.ID+"/wait?timeout=30s", a.owner, nil, nil)
	a.must(http.MethodGet, "/api/sessions/"+meta.ID+"/messages", a.owner, nil, &msgs)
	if _, err := os.Stat(filepath.Join(a.app.Cfg.Workdir, ".copher", "uploads", "shot.png")); err == nil {
		t.Fatal("a pasted picture was written into the workspace")
	}
	var picture string
	for _, m := range msgs.Messages {
		for _, p := range m.Parts {
			if p.Type == core.PartText && strings.Contains(p.Text, "and this one") {
				picture = p.Text
			}
		}
	}
	if !strings.Contains(picture, `<image name="shot.png" />`) {
		t.Fatalf("the picture was not marked the way a pathless one should be: %q", picture)
	}
	if strings.Contains(picture, `path=""`) {
		t.Fatalf("an empty path is the read-tool error this replaces: %q", picture)
	}
}
