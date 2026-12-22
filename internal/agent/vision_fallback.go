package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/attach"
	"copher/internal/core"
	"copher/internal/id"
)

// describeAttachedImages is the fallback for a prompt that carries pictures to a
// model that cannot see them. The provider gate strips such pictures and leaves a
// note saying they were left out, which on its own makes the model answer from the
// file name. Here the same reading inspect_file gives is fetched up front: a
// configured vision model reads the pictures in a child session, and its reading
// rides into this turn as a synthetic message. The pictures stay on the user
// message, so the transcript still shows them and a later switch to a visual model
// sends the originals.
//
// A failure never blocks the turn: with no vision model configured, or a child
// that could not answer, the user is told why and the turn runs on the stripped
// request, exactly as it did before any of this existed.
func (e *Engine) describeAttachedImages(ctx context.Context, h core.Host, model string, parts []*core.Part) {
	var pics []*core.Part
	for _, p := range parts {
		if p != nil && p.Type == core.PartFile && strings.HasPrefix(p.Mime, "image/") {
			pics = append(pics, p)
		}
	}
	if len(pics) == 0 {
		return
	}
	// The same fact the provider gate reads: a model the catalog does not vouch
	// for as visual gets the pictures stripped, so it is the one that needs this.
	if info, ok := e.providers.Model(model); ok && info.Vision {
		return
	}

	var paths, names, skipped []string
	var tmp []string
	defer func() {
		for _, p := range tmp {
			os.Remove(p)
		}
	}()
	for _, p := range pics {
		name := p.Text
		if name == "" {
			name = filepath.Base(p.URL)
		}
		if len(paths) >= attach.MaxImages {
			skipped = append(skipped, name)
			continue
		}
		path := p.URL
		if strings.HasPrefix(path, "data:") {
			// Bytes that arrived with nowhere to be put have no path a child could
			// open; a temporary copy is enough, because the reading — not the
			// picture — is what outlives this call.
			data, err := readPicture(path)
			if err != nil {
				skipped = append(skipped, name)
				continue
			}
			f, err := os.CreateTemp("", "copher-vision-*")
			if err != nil {
				skipped = append(skipped, name)
				continue
			}
			_, werr := f.Write(data)
			f.Close()
			if werr != nil {
				os.Remove(f.Name())
				skipped = append(skipped, name)
				continue
			}
			path = f.Name()
			tmp = append(tmp, path)
		}
		if st, err := os.Stat(path); err != nil || st.IsDir() {
			// A missing picture is already reported to the model when the request
			// is built; there is nothing here to read.
			skipped = append(skipped, name)
			continue
		}
		paths = append(paths, path)
		names = append(names, name)
	}
	if len(paths) == 0 {
		return
	}

	h.Emit(core.EvNotice, map[string]any{
		"level":   "info",
		"message": fmt.Sprintf("当前模型（%s）不支持图片，正在自动识别 %d 张附件图片…", model, len(paths)),
	})
	env := e.EnvFor(h)
	env.Model = model
	res, err := env.LookAt(ctx, paths, strings.Join(names, ", "), "")
	if err != nil {
		h.Emit(core.EvNotice, map[string]any{
			"level":   "warn",
			"message": "附件图片自动识别失败：" + err.Error(),
		})
		return
	}
	text := "[系统] 附件图片的自动识别结果（本条会话的模型无法直接看图片）：\n\n" + res.Output
	if len(skipped) > 0 {
		text += "\n\n未能识别的图片：" + strings.Join(skipped, ", ")
	}
	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
		Agent: h.Meta().Agent, Model: model,
		Parts:     []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: text}},
		CreatedAt: time.Now().UTC(),
	}
	h.AppendMessage(msg)
	h.UpdateMessage(msg)
}
