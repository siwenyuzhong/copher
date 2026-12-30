package agent_test

import (
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// 只有出现可见成果（browser 工具打开了页面）才值得给用户起浏览器等待「验证完毕」。
// 只读写文件的简单任务没有预览 URL，不会触发预览门。
func TestPreviewURLFromMessages(t *testing.T) {
	msgs := []*core.Message{
		{Role: core.RoleTool, Parts: []*core.Part{{Tool: &core.ToolPart{
			Name: "browser", Input: map[string]any{"action": "navigate", "url": "http://127.0.0.1:3000/"},
		}}}},
		{Role: core.RoleTool, Parts: []*core.Part{{Tool: &core.ToolPart{
			Name: "browser", Input: map[string]any{"action": "snapshot"},
		}}}},
	}
	if got := tool.PreviewURLFromMessages(msgs); got != "http://127.0.0.1:3000/" {
		t.Fatalf("preview url = %q", got)
	}
	if got := tool.PreviewURLFromMessages(nil); got != "" {
		t.Fatalf("simple answer-only turn produced preview url %q", got)
	}
	msgs = []*core.Message{
		{Role: core.RoleTool, Parts: []*core.Part{{Tool: &core.ToolPart{
			Name: "edit", Input: map[string]any{"path": "README.md"},
		}}}},
	}
	if got := tool.PreviewURLFromMessages(msgs); got != "" {
		t.Fatalf("file-only turn produced preview url %q", got)
	}
}
