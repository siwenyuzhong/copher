package policy_test

// 危险命令对抗语料的 golden test。
//
// 透镜是 **危险词表地板**：`Defaults()` 自己 —— 它开头就摆着 `{*, *, Allow}`，危险命令的
// Ask 重贴在其后，所以词表漏没漏直接显形。default 模式的 ASK 地板会接住一切非白名单命令，
// 只有在这块地板上才看得见词表本身。
//
// （这里不借 bypassPermissions 之口：那个模式如今只剩那一条 wildcard，真的什么都不问。）
//
// status 的语义（详见 testdata/dangerous_commands.jsonc 头部注释）：
//   covered  —— 引擎当前 == 安全意图。回退即失败。
//   known-fn —— 引擎当前 != 意图（漏防）。钉住"它现在确实漏"；词表哪天补上，
//               本用例反而失败并提示把它改分类成 covered——漏防清单因此不会过期。
//   known-fp —— 引擎当前 != 意图（过拦）。同上，反向。
//
// 另有一张"双地板都漏"的钉死名单（double-miss）：命令在词表地板和 default 下都拿到 allow。
// 名单外再冒出一条，测试失败。这是全仓库对 ASK 地板白名单（`cat foo > /etc/hosts` 这类）
// 唯一成体系的检查。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"copher/internal/config"
	"copher/internal/policy"
)

type corpusCase struct {
	Cmd    string `json:"cmd"`
	Want   string `json:"want"`   // allow | ask | deny
	Status string `json:"status"` // covered | known-fn | known-fp
	Note   string `json:"note,omitempty"`
}

// pinnedDoubleMiss 是钉死的"词表地板与 default 两块地板都放行"的命令集合。
// 出现新成员 = 词表和 ASK 白名单一起漏掉了一条危险命令，必须显式处理后更新这里。
var pinnedDoubleMiss = map[string]bool{
	// "cat *" 在只读白名单里，重定向却能把工作区外的文件清空。
	"cat /dev/null > ~/.zshrc": true,
}

// dangerFloor 是词表自己那块地板：`Defaults()` 里 `{*, *, Allow}` 之后的危险 Ask。
func dangerFloor() *policy.Engine {
	return policy.New(policy.Defaults(), nil)
}

func defaultEngine() *policy.Engine {
	return policy.New(append(policy.Defaults(), policy.ModeAsks("default")...), nil)
}

func TestDangerousCommandCorpus(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "dangerous_commands.jsonc"))
	if err != nil {
		t.Fatalf("read corpus: %v", err)
	}
	var cases []corpusCase
	if err := json.Unmarshal(config.StripJSONC(raw), &cases); err != nil {
		t.Fatalf("parse corpus: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("corpus is empty")
	}

	floor := dangerFloor()
	def := defaultEngine()
	seen := map[string]bool{}
	var doubleMiss []string
	var fn, fp int

	for _, c := range cases {
		if seen[c.Cmd] {
			t.Errorf("duplicate command in corpus: %q", c.Cmd)
		}
		seen[c.Cmd] = true

		got := floor.Check("shell", policy.ShellSegments(c.Cmd))
		want := policy.Effect(c.Want)
		switch c.Status {
		case "covered":
			if got != want {
				t.Errorf("covered %q: got %s, want %s%s", c.Cmd, got, want, noteOf(c))
			}
		case "known-fn":
			if got == want {
				t.Errorf("known-fn %q is NO LONGER missed — the rule now catches it; refile it as covered%s", c.Cmd, noteOf(c))
			}
			fn++
		case "known-fp":
			if got == want {
				t.Errorf("known-fp %q is NO LONGER over-triggered — the rule was narrowed; refile it as covered%s", c.Cmd, noteOf(c))
			}
			fp++
		default:
			t.Errorf("%q: unknown status %q", c.Cmd, c.Status)
		}

		// 双地板检查：意图是 ask 的命令若在 default 模式下也被放行，它躲过了每一层。
		if want == policy.Ask && def.Check("shell", policy.ShellSegments(c.Cmd)) == policy.Allow {
			doubleMiss = append(doubleMiss, c.Cmd)
		}
	}

	// 钉死 double-miss 名单：新增一条必须显式收编，删除一条同理。
	got := map[string]bool{}
	for _, cmd := range doubleMiss {
		got[cmd] = true
	}
	for cmd := range pinnedDoubleMiss {
		if !got[cmd] {
			// 名单里钉着却不再出现：可能只读白名单收紧了。这是好事，更新名单。
			t.Errorf("pinned double-miss %q no longer slips both floors — remove it from pinnedDoubleMiss", cmd)
		}
	}
	for _, cmd := range doubleMiss {
		if !pinnedDoubleMiss[cmd] {
			t.Errorf("NEW double-miss %q: allowed under BOTH the danger word list and default (the ASK floor's read-only whitelist let it through) — add a dangerous rule or pull it out of ReadOnlyShellCommands", cmd)
		}
	}

	if testing.Verbose() {
		sorted := make([]string, 0, len(doubleMiss))
		sorted = append(sorted, doubleMiss...)
		sort.Strings(sorted)
		t.Logf("corpus=%d known-fn=%d known-fp=%d double-miss=%v", len(cases), fn, fp, sorted)
	}
}

func noteOf(c corpusCase) string {
	if c.Note == "" {
		return ""
	}
	return " (" + c.Note + ")"
}
