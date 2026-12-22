package main

import (
	"bytes"
	"context"
	"copher/internal/policy"
	"copher/internal/shell"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type capWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	max     int
	Dropped bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rest := w.max - w.buf.Len(); rest > 0 {
		if len(p) > rest {
			w.buf.Write(p[:rest])
			w.Dropped = true
			return len(p), nil
		}
		w.buf.Write(p)
		return len(p), nil
	}
	w.Dropped = true
	return len(p), nil
}

// String snapshots what has arrived so far.
func (w *capWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// enterTerm switches the composer to raw shell execution. The starting directory
// is the app's workdir so the mode agrees with what the agent sees.
func (m *fullModel) enterTerm() {
	m.termMode = true
	m.termCwd = m.app.Cfg.Workdir
	if m.termCwd == "" {
		m.termCwd, _ = os.Getwd()
	}
	m.textarea.Placeholder = termPlaceholder
	// Each line is rendered on its own: lipgloss pads every line of a
	// multi-line block to its widest line, which turned the short
	// "当前目录:" label into a canyon before the path landed. One line per
	// Render means no padding, so the path sits right after the label.
	m.push(dimStyle.Render("⚟ 终端模式 — 输入的命令直达 shell，不经过模型审批") + "\n" +
		dimStyle.Render("再次 /terminal 或按 Esc 退出；cd 改变后续命令的目录") + "\n" +
		dimStyle.Render("危险系统命令（reboot/sudo/mkfs/dd 写磁盘/rm -rf 根目录 等）已禁止") + "\n" +
		dimStyle.Render("当前目录:") + " " + m.termCwd)
	m.render()
}

// exitTerm leaves terminal mode, killing a running command if there is one.
func (m *fullModel) exitTerm() {
	if m.termRun && m.termCancel != nil {
		m.termCancel()
	}
	m.termMode, m.termRun, m.termCmd, m.termCancel = false, false, nil, nil
	m.termOut = nil
	m.textarea.Reset()
	m.textarea.Placeholder = inputPlaceholder
	m.push(dimStyle.Render("⚟ 退出终端模式"))
	m.render()
}

// termCd handles `cd …` on the model side: the one-shot shell exits after each
// command, so a cd inside it would be forgotten. Reports whether the line was
// a cd at all.
func (m *fullModel) termCd(v string) bool {
	field, arg := v, ""
	if i := strings.IndexAny(v, " \t"); i >= 0 {
		field, arg = v[:i], strings.TrimSpace(v[i+1:])
	}
	if field != "cd" {
		return false
	}
	if strings.ContainsAny(arg, "&|;\n") {
		// `cd x && ls` is one pipeline, not a bare cd: let the shell run it
		// whole. The cd inside will not persist, which is exactly what a
		// one-shot shell would do; the user's next line starts from termCwd.
		return false
	}
	if len(arg) > 1 {
		// A quoted path is what people actually type once a directory has
		// spaces; the one-shot shell is not there to unquote it for us.
		arg = strings.Trim(arg, `"'`)
	}
	target := m.termCwd
	switch {
	case arg == "" || arg == "~":
		if home, err := os.UserHomeDir(); err == nil {
			target = home
		}
	case strings.HasPrefix(arg, "~/"):
		if home, err := os.UserHomeDir(); err == nil {
			target = filepath.Join(home, arg[2:])
		}
	case filepath.IsAbs(arg):
		target = arg
	default:
		target = filepath.Join(m.termCwd, arg)
	}
	target = filepath.Clean(target)
	st, err := os.Stat(target)
	if err != nil || !st.IsDir() {
		m.push(errStyle.Render("⚟ cd: ") + arg + " — 不是目录")
		return true
	}
	m.termCwd = target
	m.push(dimStyle.Render("⚟ cd → ") + target)
	return true
}

// tailLines keeps the end of a command's output for display. The useful part
// of a flood — a build log, a stack trace — is its tail, and a transcript that
// grew one viewport row per printed line would be unscrollable. Full output
// belongs in a file, so the omission says how to get it.
func tailLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return dimStyle.Render(fmt.Sprintf("…前 %d 行已省略（完整输出请用 > 重定向到文件）", len(lines)-n)) +
		"\n" + strings.Join(lines[len(lines)-n:], "\n")
}

// termNoTty are the programs this mode cannot run at all: full-screen
// monitors that never exit, editors and pagers that sit waiting for
// keystrokes. The one-shot shell gives them no terminal to draw into and no
// keyboard to read, so running one only produces escape-sequence garbage and
// a hung prompt — refuse outright and name the batch-friendly alternative.
var termNoTty = map[string]string{
	"htop":  "htop 需要全屏终端且不会退出 — 进程快照用 ps aux 或 top -l 1（macOS）/ top -b -n 1（Linux）",
	"vim":   "vim 需要终端输入，这里收不到按键 — 看文件用 cat，改文件交给模型（有审批弹窗）",
	"vi":    "vi 需要终端输入，这里收不到按键 — 看文件用 cat，改文件交给模型（有审批弹窗）",
	"nvim":  "nvim 需要终端输入，这里收不到按键 — 看文件用 cat，改文件交给模型（有审批弹窗）",
	"nano":  "nano 需要终端输入，这里收不到按键 — 看文件用 cat，改文件交给模型（有审批弹窗）",
	"emacs": "emacs 需要终端输入，这里收不到按键 — 看文件用 cat，改文件交给模型（有审批弹窗）",
	"less":  "less 在等待按键翻页 — 一次打印全部用 cat 文件",
	"more":  "more 在等待按键翻页 — 一次打印全部用 cat 文件",
	"man":   "man 经分页器等待按键 — 快速帮助用 命令 --help，看全文用 man 页名 | cat 需要放行时交给模型执行",
}

// termNoTtyBare are interactive only with no arguments; `python x.py`
// or `ssh host cmd` is fine.
var termNoTtyBare = map[string]string{
	"top":     "裸 top 持续刷屏且收不到 q 退出 — 单次快照用 top -l 1（macOS）/ top -b -n 1（Linux）",
	"python":  "python 不带参数进入 REPL 等待输入 — 跑脚本用 python x.py 或 python -c '…'",
	"python3": "python3 不带参数进入 REPL 等待输入 — 跑脚本用 python3 x.py 或 python3 -c '…'",
	"node":    "node 不带参数进入 REPL 等待输入 — 跑脚本用 node x.js 或 node -e '…'",
	"ssh":     "裸 ssh 需要交互终端 — 跑单条远程命令用 ssh 主机 '命令'",
	"telnet":  "裸 telnet 需要交互终端 — 连通性检查用 curl -v 或 nc 主机 端口",
	"gdb":     "gdb 交互界面收不到按键 — 批处理用 gdb -batch -ex run ./程序",
	"mysql":   "交互式客户端收不到输入 — 单条语句用 mysql -e 'SQL'",
	"psql":    "交互式客户端收不到输入 — 单条语句用 psql -c 'SQL'",
}

// termForbidden are commands that harm the machine itself — power state,
// partition tables, the process table, privilege escalation — rather than
// just the workspace. Terminal mode hands the keyboard straight to the shell
// with no approval layer between them, so these are refused outright; the
// model path already gates the same class behind the permission modal.
var termForbidden = map[string]string{
	"reboot":   "reboot 会立即重启整机",
	"restart":  "restart 在部分发行版即重启整机",
	"shutdown": "shutdown 会关机或断电",
	"halt":     "halt 会停止系统",
	"poweroff": "poweroff 会直接断电",
	"telinit":  "telinit 会改变系统运行级别",
	"init":     "init 会改变系统运行级别",
	"kexec":    "kexec 会加载新内核",
	"sudo":     "sudo 需要密码交互且完全提权，本模式没有终端可输入密码",
	"doas":     "doas 需要密码交互且完全提权，本模式没有终端可输入密码",
	"su":       "su 切换用户需要交互输入密码",
	"fdisk":    "fdisk 会直接改动分区表 — 查看用 df -h",
	"parted":   "parted 会直接改动分区表 — 查看用 df -h",
	"wipefs":   "wipefs 会清除文件系统签名",
	"newfs":    "newfs 会重建文件系统",
}

// termForbiddenFor returns why a line must never run in terminal mode, or ""
// when it may. Each ; && || | separated segment is judged on its own —
// `echo hi && sudo rm -rf /` is still dangerous — and the same class of
// leading-command heuristic as the policy engine applies: a segment that
// *starts* with a safe word is trusted.
func termForbiddenFor(line string) string {
	if strings.Contains(line, ":(){") {
		return "fork 炸弹（:(){ :|:& };:）会耗尽系统进程表"
	}
	for _, seg := range policy.ShellSegments(line) {
		fields := strings.Fields(seg)
		i := 0
		// `FOO=1 reboot` still reboots: leading env assignments are skipped.
		for i < len(fields) && strings.Contains(fields[i], "=") && !strings.HasPrefix(fields[i], "-") {
			i++
		}
		if i >= len(fields) {
			continue
		}
		base := filepath.Base(fields[i])
		if r, ok := termForbidden[base]; ok {
			return r
		}
		args := strings.Join(fields[i+1:], " ")
		switch {
		case strings.HasPrefix(base, "mkfs"):
			return "mkfs 会格式化/重建文件系统"
		case base == "dd" && strings.Contains(args, "of=/dev/"):
			return "dd 写向 /dev 磁盘设备会毁掉整块盘"
		case (base == "systemctl" || base == "service") && termPowerWord(args):
			return base + " 的电源/运行级操作会改变整机状态"
		case base == "diskutil" && (strings.Contains(args, "erase") || strings.Contains(args, "reformat")):
			return "diskutil erase 会抹掉卷宗上的全部数据 — 查看用 diskutil list"
		case base == "rm" && termRmWipesTree(args):
			return "递归强删根目录/家目录会毁掉系统与个人文件"
		case base == "crontab" && strings.Contains(" "+args, " -r"):
			return "crontab -r 会清空全部定时任务"
		case base == "launchctl" && (strings.Contains(args, "bootout") || strings.Contains(args, "unload")):
			return "launchctl bootout/unload 会停掉系统级服务"
		}
	}
	return ""
}

func termPowerWord(args string) bool {
	for _, w := range strings.Fields(args) {
		switch w {
		case "poweroff", "reboot", "halt", "kexec", "isolated", "exit.target":
			return true
		}
	}
	return false
}

// termRmWipesTree catches the `rm -rf /` family — recursive and forced
// against root, home, or their globs. `rm -rf ./dist` is ordinary cleanup
// and stays allowed.
func termRmWipesTree(args string) bool {
	fields := strings.Fields(args)
	recursive, force := false, false
	for _, f := range fields {
		switch {
		case f == "--recursive":
			recursive = true
		case f == "--force":
			force = true
		case strings.HasPrefix(f, "--"):
			// other long flags: harmless to the check
		case strings.HasPrefix(f, "-"):
			if strings.ContainsRune(f, 'r') || strings.ContainsRune(f, 'R') {
				recursive = true
			}
			if strings.ContainsRune(f, 'f') {
				force = true
			}
		}
	}
	if !recursive || !force {
		return false
	}
	home := os.Getenv("HOME")
	for _, f := range fields {
		if strings.HasPrefix(f, "-") {
			continue
		}
		switch f {
		case "/", "/*", "~", "~/*", "$HOME", "${HOME}":
			return true
		}
		if home != "" && (f == home || f == home+"/*") {
			return true
		}
	}
	return false
}

// termBlockedFor returns why a command cannot run in this mode, or "" when
// it can. The command still appears in the transcript, so the alternative
// has to be in the returned line.
func termBlockedFor(line string) string {
	field, rest := line, ""
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		field, rest = line[:i], strings.TrimSpace(line[i+1:])
	}
	base := filepath.Base(field)
	if r, ok := termNoTty[base]; ok {
		return r
	}
	// `top -l 1` asked for a snapshot; only the endless form is blocked.
	if rest == "" || (base == "top" && !strings.Contains(rest, "-l") && !strings.Contains(rest, "-b")) {
		if r, ok := termNoTtyBare[base]; ok {
			return r
		}
	}
	return ""
}

// refreshTermLive rewrites the running command's transcript block with
// whatever output has landed, and — once a silent command has run on long
// enough — with the reason it may never print anything (top and friends have
// no terminal to draw into here). The block only re-renders when the body
// actually changed, so a quiet run costs a string compare per tick.
func (m *fullModel) refreshTermLive() {
	if !m.termRun || m.termBlock < 0 || m.termBlock >= len(m.messages) {
		return
	}
	out := ""
	if m.termOut != nil {
		// Stripped: raw escapes from colourful commands would bleed their
		// style into the transcript lines under them.
		out = strings.TrimRight(ansi.Strip(m.termOut.String()), "\n")
	}
	body := dimStyle.Render("⚟ $ "+m.termLabel+" · ") + busyStyle.Render("执行中… Esc 中断")
	switch {
	case out != "":
		body += "\n" + tailLines(out, 15)
	case time.Since(m.termStart) > 3*time.Second:
		body += "\n" + dimStyle.Render("(仍在运行 · 暂无输出 — 按 Esc 终止；长任务可用 > 文件 2>&1 落盘再看)")
	}
	if m.messages[m.termBlock].body != body {
		m.messages[m.termBlock].body = body
		m.render()
	}
}

// closeTermLive freezes the running command's block when a new command
// takes over: the killed run's completion message is discarded by its seq, so
// this line is the last word the old block ever gets.
func (m *fullModel) closeTermLive(label string) {
	if m.termBlock >= 0 && m.termBlock < len(m.messages) {
		m.messages[m.termBlock].body += "\n" + dimStyle.Render(label)
		m.termBlock = -1
	}
}

// termExec starts one command in the background and returns its completion as
// a termDoneMsg. Same one-shot mechanics as the shell tool: the configured
// interpreter, its own process group so Esc can kill children, and the shared
// timeout budget.
func (m *fullModel) termExec(v string) tea.Cmd {
	launch, err := shell.LauncherFor(m.app.Cfg.Shell.Interpreter)
	if err != nil {
		m.push(errStyle.Render("⚟ 终端: ") + err.Error())
		return nil
	}
	timeout := m.app.Cfg.Limits.ShellTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(context.Background(), timeout)
	exe, args := launch.OneShot(v)
	c := exec.CommandContext(runCtx, exe, args...)
	c.Dir = m.termCwd
	c.Env = os.Environ()
	shell.SetProcGroup(c)
	// The context killer must take the whole group down, or `npm run dev`
	// outlives the shell that started it.
	c.Cancel = func() error {
		shell.KillGroup(c)
		return nil
	}
	c.WaitDelay = 2 * time.Second
	w := &capWriter{max: 1 << 20}
	m.termSeq++
	seq := m.termSeq
	m.termCmd, m.termCancel, m.termRun = c, cancel, true
	m.termOut, m.termLabel, m.termStart = w, v, time.Now()
	// Echo the line as a live block right away: a command that runs for a
	// minute must leave the transcript showing what is in flight. Ticks
	// rewrite this block in place until the run lands.
	m.push(dimStyle.Render("⚟ $ ") + v)
	m.termBlock = len(m.messages) - 1
	return func() tea.Msg {
		defer cancel()
		start := time.Now()
		c.Stdout, c.Stderr = w, w
		err := c.Run()
		// runCtx is read before the deferred cancel runs, so "we killed it"
		// stays distinguishable from "it died on its own".
		code, note := 0, ""
		if c.ProcessState != nil {
			code = c.ProcessState.ExitCode()
		}
		switch {
		case runCtx.Err() == context.DeadlineExceeded:
			code, note = 124, "超时"
		case runCtx.Err() == context.Canceled:
			code, note = 130, "已终止"
		case c.ProcessState == nil:
			code, note = 127, err.Error()
		case code < 0:
			note = "被信号终止"
		}
		// seq is the captured run number, not the live field: a preemption
		// has already moved m.termSeq on by the time this fires.
		return termDoneMsg{seq: seq, cmd: v, out: w.buf.String(), code: code,
			ms: time.Since(start).Milliseconds(), trunc: w.Dropped, note: note}
	}
}
