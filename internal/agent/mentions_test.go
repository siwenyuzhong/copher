package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/skills"
	"copher/internal/tool"
)

// mentionHost records what the engine appends. fakeHost deliberately drops it,
// because the wave tests only care about the calls it schedules.
type mentionHost struct {
	*fakeHost
	mu       sync.Mutex
	appended []*core.Message
	notices  []map[string]any
}

func (h *mentionHost) AppendMessage(m *core.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.appended = append(h.appended, m)
}

func (h *mentionHost) Emit(evType string, data any) {
	if evType != core.EvNotice {
		return
	}
	d, ok := data.(map[string]any)
	if !ok {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notices = append(h.notices, d)
}

func (h *mentionHost) waitNotices(t *testing.T, n int) []map[string]any {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		got := len(h.notices)
		h.mu.Unlock()
		if got >= n {
			h.mu.Lock()
			defer h.mu.Unlock()
			out := make([]map[string]any, len(h.notices))
			copy(out, h.notices)
			return out
		}
		select {
		case <-deadline:
			t.Fatalf("only %d notices arrived, want %d", got, n)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// mentionEngine installs one skill and builds the smallest engine that can read
// it. The file is written before the catalog is loaded so the snapshot contains
// it; a rescan window would otherwise hide a skill installed in the same test.
func mentionEngine(t *testing.T, id, header, body string) (*Engine, *mentionHost, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	writeSkill(t, dir, id, header, body)
	cfg := &config.Config{Workdir: dir, Root: dir}
	sc, err := skills.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, nil, tool.Catalog(nil), sc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return e, &mentionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}, dir
}

func writeSkill(t *testing.T, dir, id, header, body string) {
	t.Helper()
	path := filepath.Join(dir, ".copher", "skills", id, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\n"+header+"\n---\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A mention is the person deciding, so the body must reach the model without
// the model first choosing to call the skill tool.
func TestAtMentionLoadsTheSkillBody(t *testing.T) {
	e, h, _ := mentionEngine(t, "brief", "description: Use when a mention test needs a body.", "# Brief\n\nMENTION-BODY\n")

	e.appendSkillMentions(context.Background(), h, "please follow @brief now")

	if len(h.appended) != 1 {
		t.Fatalf("want one synthetic message, got %d", len(h.appended))
	}
	if h.appended[0].Role != core.RoleSynthetic {
		t.Fatalf("role = %q, want synthetic", h.appended[0].Role)
	}
	text := h.appended[0].Parts[0].Text
	if !strings.Contains(text, "MENTION-BODY") || !strings.Contains(text, "@brief") {
		t.Fatalf("the body did not arrive: %q", text)
	}
}

// The skill action keeps its rule: a deny leaves the procedure out instead of
// turning an explicit mention into a way around the permission layer.
func TestAtMentionHonoursADeny(t *testing.T) {
	e, h, _ := mentionEngine(t, "brief", "description: Use when a mention test needs a body.", "# Brief\n\nMENTION-BODY\n")
	h.denyActions = map[string]bool{"skill": true}

	e.appendSkillMentions(context.Background(), h, "please follow @brief now")

	if len(h.appended) != 1 {
		t.Fatalf("want one synthetic message, got %d", len(h.appended))
	}
	text := h.appended[0].Parts[0].Text
	if strings.Contains(text, "MENTION-BODY") {
		t.Fatalf("a denied skill must not be loaded: %q", text)
	}
	if !strings.Contains(text, "权限") {
		t.Fatalf("the refusal must be visible to the model: %q", text)
	}
}

// An email address is not a mention. The boundary is what keeps a prompt full
// of addresses from loading skills nobody asked for.
func TestEmailAddressesAreNotMentions(t *testing.T) {
	e, h, _ := mentionEngine(t, "example", "description: Use when a mention test needs a body.", "# Example\n\nMENTION-BODY\n")

	e.appendSkillMentions(context.Background(), h, "mail me at a@example.com")

	if len(h.appended) != 0 {
		t.Fatalf("an email loaded a skill: %q", h.appended[0].Parts[0].Text)
	}
}

// The ID is the path, so a frontmatter display name does not break the @ the
// panel advertises.
func TestMentionUsesThePathIDAfterARename(t *testing.T) {
	e, h, _ := mentionEngine(t, "release", "name: Release Helper\ndescription: Use when a release needs notes.", "# Release\n\nMENTION-BODY\n")

	e.appendSkillMentions(context.Background(), h, "run @release")

	if len(h.appended) != 1 || !strings.Contains(h.appended[0].Parts[0].Text, "MENTION-BODY") {
		t.Fatalf("the path ID must still load the renamed skill: %+v", h.appended)
	}
}

// A Chinese sentence has no space before the @; the boundary must still see the
// mention, or the composer's suggestion would insert text the server ignores.
func TestMentionAfterCJKText(t *testing.T) {
	e, h, _ := mentionEngine(t, "brief", "description: Use when a mention test needs a body.", "# Brief\n\nMENTION-BODY\n")

	e.appendSkillMentions(context.Background(), h, "帮我@brief")

	if len(h.appended) != 1 || !strings.Contains(h.appended[0].Parts[0].Text, "MENTION-BODY") {
		t.Fatalf("a mention after CJK text was missed: %+v", h.appended)
	}
}

// The ID stops at its last ASCII character. Without this, "帮我@brief然后" would
// ask for a skill called "brief然后" and load nothing, because Chinese has no
// spaces to end the token.
func TestMentionEndsBeforeCJKText(t *testing.T) {
	for _, in := range []string{"帮我@brief然后", "帮我@brief，好吗"} {
		got := FindSkillMentions(in)
		if len(got) != 1 || got[0].ID != "brief" {
			t.Errorf("FindSkillMentions(%q) = %+v, want one mention \"brief\"", in, got)
		}
	}
}

// Several mentions in one prompt are several loads, in the order typed.
func TestSeveralMentionsLoadInOrder(t *testing.T) {
	e, h, _ := mentionEngine(t, "brief", "description: Use when a mention test needs a body.", "# Brief\n\nMENTION-BODY\n")

	e.appendSkillMentions(context.Background(), h, "@brief and @brief again @nosuch")

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.appended) != 1 {
		t.Fatalf("want one synthetic message, got %d", len(h.appended))
	}
	text := h.appended[0].Parts[0].Text
	if strings.Count(text, "MENTION-BODY") != 1 {
		t.Fatalf("a repeated mention must load once: %q", text)
	}
}

// A skill that declares run: background keeps its body out of the parent's
// prompt entirely: the procedure belongs to a child session of its own, and
// the parent is left with a one-line note, a start notice, and the finished
// report as a notice — which is what makes watching never disturb the work.
func TestBackgroundSkillRunsOnItsOwnLine(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nBACKGROUND-BODY\n")
	type spawnCall struct {
		agent, prompt string
		freshLine     bool
		skillLine     bool
	}
	spawned := make(chan spawnCall, 1)
	e.SetSpawner(func(_ context.Context, _ core.Session, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		spawned <- spawnCall{agent: agent, prompt: prompt, freshLine: opts.FreshLine, skillLine: opts.SkillLine}
		return core.SpawnResult{SessionID: "sub_1", Text: "BACKGROUND-REPORT"}, nil
	})
	type pushedNotice struct {
		title, input, result string
		failed               bool
	}
	pushed := make(chan pushedNotice, 1)
	e.SetNoticeSink(func(title, input, result string, failed bool) {
		pushed <- pushedNotice{title: title, input: input, result: result, failed: failed}
	})

	e.appendSkillMentions(context.Background(), h, "check on the job @watcher")

	h.mu.Lock()
	if len(h.appended) != 1 {
		h.mu.Unlock()
		t.Fatalf("want one synthetic message, got %d", len(h.appended))
	}
	note := h.appended[0].Parts[0].Text
	h.mu.Unlock()
	if strings.Contains(note, "BACKGROUND-BODY") {
		t.Fatalf("a backgrounded skill must not paste its body into the parent: %q", note)
	}
	if !strings.Contains(note, "后台") {
		t.Fatalf("the parent must learn the run left its transcript: %q", note)
	}

	select {
	case got := <-spawned:
		if got.agent != "general" {
			t.Fatalf("child agent = %q, want general", got.agent)
		}
		if !strings.Contains(got.prompt, "BACKGROUND-BODY") || !strings.Contains(got.prompt, "check on the job @watcher") {
			t.Fatalf("the child got neither the procedure nor the request: %q", got.prompt)
		}
		// 后台技能必须是全新的执行线，不能继承调用方的深度预算，否则在预算
		// 已用尽的会话里 @watch-task 会在动手前就被 depth limit 拒绝。
		if !got.freshLine {
			t.Fatal("background skill must spawn as a fresh line, not a nested delegation")
		}
		// 子会话的正文里带着技能原文，正文用它自己的 @id 举例；必须打上 skillLine，
		// 否则引擎会把说明书里的 @ 当成新请求，层层派生出新的后台会话。
		if !got.skillLine {
			t.Fatal("background skill child must be marked as a skill line")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the background skill never spawned a child")
	}

	notices := h.waitNotices(t, 2)
	if body, _ := notices[0]["body"].(string); body != "" {
		t.Fatalf("the start notice must be a single line: %q", body)
	}
	body, _ := notices[1]["body"].(string)
	if !strings.Contains(body, "BACKGROUND-REPORT") {
		t.Fatalf("the completion notice lost the report: %q", body)
	}

	// 会话内的 notice 只在那个对话页上看得见；后台跑完时人多半已经离开，
	// 结果还得交给桌面通知队列，才会从右下角弹出来。
	select {
	case got := <-pushed:
		if !strings.Contains(got.title, "watcher") {
			t.Fatalf("the desktop notice does not name the skill: %q", got.title)
		}
		if !strings.Contains(got.result, "BACKGROUND-REPORT") {
			t.Fatalf("the desktop notice lost the report: %q", got.result)
		}
		if got.failed {
			t.Fatal("a clean run was filed as a failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the result never reached the desktop notice queue")
	}
}

// A background skill's body is pasted into the child prompt, and a skill that
// describes how it is invoked quotes its own @id. The child's engine must not
// read that mention as a new request: doing so spawns another background line
// with the same body, then another, until the nesting ceiling refuses the last
// one — so one command produces the start notice, a depth-limit error and a
// notification from every level in between.
func TestSkillLineDoesNotRespawnItself(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nUse `@watcher` to start this line.\n")
	h.skillLine = true
	spawned := make(chan struct{}, 1)
	e.SetSpawner(func(_ context.Context, _ core.Session, _, _ string, _ core.SpawnOptions) (core.SpawnResult, error) {
		spawned <- struct{}{}
		return core.SpawnResult{SessionID: "sub_2", Text: "unexpected"}, nil
	})
	e.SetNoticeSink(func(_, _, _ string, _ bool) {})

	e.appendSkillMentions(context.Background(), h, "本会话是技能 watcher 的后台执行线\n\n# Watcher\n\nUse `@watcher` to start this line.\n")

	h.mu.Lock()
	appended := len(h.appended)
	h.mu.Unlock()
	if appended != 0 {
		t.Fatalf("a skill line loaded another copy of its own body: %d synthetic messages", appended)
	}
	select {
	case <-spawned:
		t.Fatal("a skill line spawned another background line from its own body")
	case <-time.After(150 * time.Millisecond):
	}
}

// A child that fails before doing the work sometimes echoes its own prompt. That
// text is an instruction, not a report: the desktop card and the task centre must
// show the error instead of pages of raw skill markdown.
func TestBackgroundSkillDropsPromptEcho(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nBACKGROUND-BODY\n")
	var childPrompt string
	e.SetSpawner(func(_ context.Context, _ core.Session, _, prompt string, _ core.SpawnOptions) (core.SpawnResult, error) {
		childPrompt = prompt
		return core.SpawnResult{SessionID: "sub_1", Text: prompt},
			errors.New("subagent failed")
	})
	type pushedNotice struct {
		result string
		failed bool
	}
	pushed := make(chan pushedNotice, 1)
	e.SetNoticeSink(func(_, _, result string, failed bool) {
		pushed <- pushedNotice{result: result, failed: failed}
	})

	e.appendSkillMentions(context.Background(), h, "check on the job @watcher")

	select {
	case got := <-pushed:
		if !got.failed {
			t.Fatal("a run with no report must be filed as a failure")
		}
		if strings.Contains(got.result, "BACKGROUND-BODY") || strings.Contains(got.result, childPrompt) {
			t.Fatalf("the raw prompt leaked into the failure result: %q", got.result)
		}
		if !strings.Contains(got.result, "subagent failed") {
			t.Fatalf("the real error was replaced by the echo: %q", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the result never reached the desktop notice queue")
	}
}

// A child that wrote its report and then hit the depth budget on a last-step
// delegation is not a failed watch: filing it as one made the notice card show
// an error first and the same task's success afterwards.
func TestBackgroundSkillTrailingStopIsStillASuccess(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nBACKGROUND-BODY\n")
	e.SetSpawner(func(_ context.Context, _ core.Session, _, _ string, _ core.SpawnOptions) (core.SpawnResult, error) {
		return core.SpawnResult{SessionID: "sub_1", Text: "BACKGROUND-REPORT"},
			errors.New("subagent depth limit reached: general sits at depth 1 and may open 1 level(s)")
	})
	type pushedNotice struct {
		title  string
		result string
		failed bool
	}
	pushed := make(chan pushedNotice, 1)
	e.SetNoticeSink(func(title, _, result string, failed bool) {
		pushed <- pushedNotice{title: title, result: result, failed: failed}
	})

	e.appendSkillMentions(context.Background(), h, "check on the job @watcher")

	select {
	case got := <-pushed:
		if got.failed {
			t.Fatalf("a report written before the depth refusal was filed as a failure: %q", got.title)
		}
		if !strings.Contains(got.result, "BACKGROUND-REPORT") || !strings.Contains(got.result, "depth limit") {
			t.Fatalf("the notice must keep the report and footnote the stop: %q", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the result never reached the desktop notice queue")
	}
}

// The background run is a promise about the child's permissions, not just its
// seat: a skill whose declared tools can write may not be pushed onto a line
// where an approval nobody watches would park it. Such a mention falls back
// to the ordinary inline load.
func TestBackgroundSkillWithWriteToolsFallsBack(t *testing.T) {
	e, h, _ := mentionEngine(t, "fixer",
		"description: Use when a background mention writes.\nmetadata:\n  run: \"background\"\n  tools: \"read, write\"",
		"# Fixer\n\nWRITE-CAPABLE-BODY\n")
	spawned := make(chan string, 1)
	e.SetSpawner(func(_ context.Context, _ core.Session, _, prompt string, _ core.SpawnOptions) (core.SpawnResult, error) {
		spawned <- prompt
		return core.SpawnResult{Text: "should not run"}, nil
	})

	e.appendSkillMentions(context.Background(), h, "please follow @fixer now")

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.appended) != 1 || !strings.Contains(h.appended[0].Parts[0].Text, "WRITE-CAPABLE-BODY") {
		t.Fatalf("a write-capable background skill must load inline: %+v", h.appended)
	}
	select {
	case p := <-spawned:
		t.Fatalf("a write-capable skill must not spawn: %q", p)
	default:
	}
}

// A prompt that is nothing but @mentions of a background skill must be answered
// right away, without becoming a turn. This is the desktop counterpart of the
// TUI's local interception: waiting in the inbox until the current turn ends
// would make "watch current progress" useless.
func TestInstantSkillHandlesPureMention(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nBACKGROUND-BODY\n")
	spawned := make(chan string, 1)
	e.SetSpawner(func(_ context.Context, _ core.Session, agent, prompt string, _ core.SpawnOptions) (core.SpawnResult, error) {
		spawned <- agent + "\n" + prompt
		return core.SpawnResult{SessionID: "sub_1", Text: "BACKGROUND-REPORT"}, nil
	})

	if !e.InstantSkill(context.Background(), h, "用 @watcher 看看后台任务完成得怎么样了") {
		t.Fatal("a framed background-skill mention must be handled instantly")
	}
	select {
	case got := <-spawned:
		if agent, _, _ := strings.Cut(got, "\n"); agent != "general" {
			t.Fatalf("child agent = %q, want general", agent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the instant skill never spawned a child")
	}
}

// A mention inside a real request still belongs to a turn: the rest of the text
// must not be swallowed by the instant path.
func TestInstantSkillSkipsMixedPrompt(t *testing.T) {
	e, h, _ := mentionEngine(t, "watcher",
		"description: Use when a background mention runs.\nmetadata:\n  run: \"background\"\n  tools: \"read\"",
		"# Watcher\n\nBACKGROUND-BODY\n")
	spawned := make(chan string, 1)
	e.SetSpawner(func(_ context.Context, _ core.Session, _, prompt string, _ core.SpawnOptions) (core.SpawnResult, error) {
		spawned <- prompt
		return core.SpawnResult{SessionID: "sub_1", Text: "BACKGROUND-REPORT"}, nil
	})

	if e.InstantSkill(context.Background(), h, "请修改 @watcher 现在到哪了") {
		t.Fatal("a mixed prompt must not be handled by the instant path")
	}
	select {
	case p := <-spawned:
		t.Fatalf("a mixed prompt must not spawn here: %q", p)
	default:
	}
}
