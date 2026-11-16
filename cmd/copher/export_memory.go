package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/core"
)

// exportMemory writes this session's exchange to a text file: the user's prompts
// and steers interleaved with the assistant's spoken conclusions, in the order
// they happened. Tool calls, reasoning, runtime injections and compaction
// summaries stay out — they are the machinery, not the exchange. An optional
// argument names the file; without one it lands in the workspace as
// copher-memory-<second>.txt. An existing file is never overwritten: the export
// is a keepsake, and silently clobbering the last one is not what was asked.
func (m *fullModel) exportMemory(arg string) {
	if m.sid == "" {
		m.note("还没有对话 — 没有可导出的内容")
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	msgs := act.Messages()
	var b strings.Builder
	n, nUser, nReply := 0, 0, 0
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		var label string
		switch msg.Role {
		case core.RoleUser:
			label = "用户"
		case core.RoleAssistant:
			label = "结论"
		default:
			continue
		}
		text := strings.TrimSpace(msg.Text())
		var files []string
		if msg.Role == core.RoleUser {
			for _, p := range msg.Parts {
				if p != nil && p.Type == core.PartFile {
					files = append(files, "📎 "+firstNonEmptyStr(p.Text, filepath.Base(p.URL)))
				}
			}
		}
		if text == "" && len(files) == 0 {
			continue
		}
		if n == 0 {
			meta := act.Meta()
			fmt.Fprintf(&b, "# Copher 会话导出\n# 会话: %s", m.sid)
			if meta.Title != "" {
				fmt.Fprintf(&b, " · %s", meta.Title)
			}
			fmt.Fprintf(&b, "\n# 导出时间: %s\n\n", time.Now().Format("2006-01-02 15:04:05"))
		}
		n++
		if msg.Role == core.RoleUser {
			nUser++
		} else {
			nReply++
		}
		fmt.Fprintf(&b, "[%d] %s · %s\n", n, msg.CreatedAt.Local().Format("2006-01-02 15:04:05"), label)
		if text != "" {
			b.WriteString(text)
			b.WriteString("\n")
		}
		if len(files) > 0 {
			b.WriteString(strings.Join(files, "\n"))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if n == 0 {
		m.note("这条会话还没有可导出的内容")
		return
	}

	dest := strings.TrimSpace(arg)
	if dest == "" {
		dest = filepath.Join(m.cwd(), "copher-memory-"+time.Now().Format("20060102-150405")+".txt")
	} else if !filepath.IsAbs(dest) {
		dest = filepath.Join(m.cwd(), dest)
	}
	dest = filepath.Clean(dest)
	if _, err := os.Stat(dest); err == nil {
		m.note("文件已存在，未覆盖：" + dest + "（换个名字再导出）")
		return
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		m.push(errStyle.Render("memory-export: " + err.Error()))
		return
	}
	if err := os.WriteFile(dest, []byte(b.String()), 0o644); err != nil {
		m.push(errStyle.Render("memory-export: " + err.Error()))
		return
	}
	m.note(fmt.Sprintf("已导出 %d 条用户输入、%d 条结论 → %s", nUser, nReply, dest))
}
