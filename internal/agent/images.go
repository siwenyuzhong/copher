package agent

import (
	"fmt"
	"path/filepath"
	"time"

	"copher/internal/attach"
	"copher/internal/core"
	"copher/internal/id"
)

// attachImages turns the pictures a tool produced into a message the model can see.
//
// It exists because of the shape of a tool answer: the output is a string and it goes
// to the provider as the reply to a call, so nothing in it is ever an image. The only
// path from bytes to a model's eyes is a file part on a message, which is what user
// attachments already use — this reuses that door rather than inventing a second one
// the providers would have to learn separately.

func (e *Engine) attachImages(h core.Host, agentName, model string, calls []*core.Part) {
	var paths []string
	for _, p := range calls {
		if p == nil || p.Tool == nil {
			continue
		}
		paths = appendUnique(paths, p.Tool.Images)
	}
	if len(paths) == 0 {
		return
	}
	var parts []*core.Part
	var dropped []string
	for _, path := range paths {
		if len(parts) >= attach.MaxImages {
			dropped = append(dropped, fmt.Sprintf("%s（超出一次最多 %d 张）", path, attach.MaxImages))
			continue
		}
		a := core.Attachment{Path: path, Name: filepath.Base(path)}
		c := attach.Read(a, h.Workdir())
		if c.Picture == nil {
			note := c.Note
			if note == "" {
				note = "不是一张能读的图片"
			}
			dropped = append(dropped, fmt.Sprintf("%s（%s）", path, note))
			continue
		}
		part, err := e.picturePart(a, h.Workdir(), *c.Picture)
		if err != nil {
			dropped = append(dropped, fmt.Sprintf("%s（%v）", path, err))
			continue
		}
		parts = append(parts, part)
	}
	text := fmt.Sprintf("[系统] 上面的工具产生了图片，已附在本条消息里：%d 张。这就是画面真正呈现的样子，请按它判断，不要按你设想的样子。", len(parts))
	if len(dropped) > 0 {
		text += "\n没有附上的：" + joinLines(dropped)
	}
	if len(parts) == 0 {
		h.Emit(core.EvNotice, map[string]any{"level": "warn", "message": "工具产生的图片没能附上：" + joinLines(dropped)})
		return
	}
	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
		Agent: agentName, Model: model,
		Parts:     append([]*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: text}}, parts...),
		CreatedAt: time.Now().UTC(),
	}
	h.AppendMessage(msg)
	h.UpdateMessage(msg)
}

func joinLines(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += "、"
		}
		out += s
	}
	return out
}
