package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func termEnter() tea.Msg { return tea.KeyMsg{Type: tea.KeyEnter} }

func termEsc() tea.Msg { return tea.KeyMsg{Type: tea.KeyEscape} }

// runTermCmd executes the command bubbletea would run from an Update result,
// expanding a tea.Batch into its parts. The 300ms live tick is one of those
// parts; it just returns a termTickMsg (the re-arming happens in Update, not
// in the cmd), so running it once costs a beat and yields no assertion.
func runTermCmd(c tea.Cmd) []tea.Msg {
	if c == nil {
		return nil
	}
	msg := c()
	if v := reflect.ValueOf(msg); v.Kind() == reflect.Slice {
		var out []tea.Msg
		for i := 0; i < v.Len(); i++ {
			if sub, ok := v.Index(i).Interface().(tea.Cmd); ok {
				out = append(out, runTermCmd(sub)...)
			}
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

// firstTermDone runs the exec cmd behind an Enter and returns its completion.
func firstTermDone(t *testing.T, c tea.Cmd) termDoneMsg {
	t.Helper()
	for _, msg := range runTermCmd(c) {
		if done, ok := msg.(termDoneMsg); ok {
			return done
		}
	}
	t.Fatal("Enter produced no termDoneMsg")
	return termDoneMsg{}
}

// runTermLine hands a line to terminal mode the way the composer does, waits
// for the returned command to finish, and feeds the completion back in.
func runTermLine(t *testing.T, m *fullModel, line string) termDoneMsg {
	t.Helper()
	m.textarea.SetValue(line)
	_, c := m.Update(termEnter())
	if c == nil {
		t.Fatalf("terminal mode: %q returned no command", line)
	}
	done := firstTermDone(t, c)
	m.Update(done)
	return done
}

func TestTerminalModeRunsCommands(t *testing.T) {
	m := appModel(t)

	// The palette opens for a slash prefix in normal mode…
	m.textarea.SetValue("/term")
	m.updatePalette()
	if !m.paletteVisible {
		t.Fatal("baseline: /term should open the palette in normal mode")
	}

	// …and stays out once /terminal has taken the composer over.
	if h := m.runCommand("/terminal"); h != "done" || !m.termMode {
		t.Fatalf("runCommand(/terminal) = %q, termMode = %v", h, m.termMode)
	}
	if m.textarea.Placeholder != termPlaceholder {
		t.Fatalf("placeholder = %q, want the terminal hint", m.textarea.Placeholder)
	}
	m.updatePalette()
	if m.paletteVisible {
		t.Fatal("the palette must stay hidden in terminal mode")
	}
	if !strings.Contains(m.liveHints(), "TERM") {
		t.Fatal("the hint bar should report terminal mode")
	}

	// Enter runs the line through the shell with no model turn involved.
	done := runTermLine(t, m, "echo term-out-42")
	if done.code != 0 || !strings.Contains(done.out, "term-out-42") {
		t.Fatalf("echo done = %+v", done)
	}
	if m.termRun {
		t.Fatal("termDoneMsg must clear the in-flight flag")
	}
	if !strings.Contains(transcriptText(m), "term-out-42") {
		t.Fatal("command output belongs in the transcript")
	}
	// Exit codes reach the header.
	done = runTermLine(t, m, "exit 3")
	if done.code != 3 || done.note != "" {
		t.Fatalf("exit 3 done = %+v", done)
	}

	// A bare cd moves the mode's working directory on the model side instead
	// of spawning a shell, and a failing one changes nothing.
	dir := t.TempDir()
	m.textarea.SetValue("cd " + dir)
	if _, c := m.Update(termEnter()); c != nil {
		t.Fatal("a bare cd must not run a command")
	}
	if m.termCwd != dir {
		t.Fatalf("termCwd = %q, want %q", m.termCwd, dir)
	}
	m.textarea.SetValue("cd /no-such-dir-xyz42")
	if _, c := m.Update(termEnter()); c != nil {
		t.Fatal("a failed cd must not run a command either")
	}
	if m.termCwd != dir {
		t.Fatalf("failed cd moved the directory to %q", m.termCwd)
	}

	// The next command starts from the new directory.
	done = runTermLine(t, m, "pwd")
	want := dir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		want = real // macOS tempdirs are symlinks and pwd resolves them
	}
	if got := strings.TrimSpace(done.out); got != want {
		t.Fatalf("pwd = %q, want %q", got, want)
	}
}

func TestTerminalModeEscAndExit(t *testing.T) {
	m := appModel(t)
	m.runCommand("/terminal")

	// Esc on the idle prompt leaves the mode and restores the composer.
	m.Update(termEsc())
	if m.termMode {
		t.Fatal("Esc should leave terminal mode")
	}
	if m.textarea.Placeholder != inputPlaceholder {
		t.Fatalf("placeholder = %q, want the default", m.textarea.Placeholder)
	}

	// Re-enter; Esc now kills the running command and stays in the mode.
	m.runCommand("/terminal")
	m.textarea.SetValue("sleep 30")
	_, c := m.Update(termEnter())
	if c == nil || !m.termRun {
		t.Fatal("sleep 30 should be in flight")
	}
	m.Update(termEsc())
	if !m.termMode {
		t.Fatal("Esc while a command runs should kill it, not leave the mode")
	}
	done := firstTermDone(t, c)
	if done.note != "已终止" {
		t.Fatalf("killed command note = %q, want 已终止", done.note)
	}
	m.Update(done)
	if m.termRun {
		t.Fatal("the killed command's completion must clear termRun")
	}

	// `exit` is the other door out, and /terminal itself toggles.
	m.textarea.Reset()
	m.textarea.SetValue("exit")
	m.Update(termEnter())
	if m.termMode {
		t.Fatal("`exit` should leave terminal mode")
	}
	m.runCommand("/terminal")
	if !m.termMode {
		t.Fatal("/terminal should re-enter")
	}
	m.runCommand("/terminal")
	if m.termMode {
		t.Fatal("/terminal should toggle out")
	}
}

// Machine-harmful commands are refused outright in terminal mode: there is
// no approval layer between the keyboard and the shell, so reboot/sudo/mkfs
// and the rm -rf / family have to be a hard no, segment by segment.
func TestTerminalModeDangerous(t *testing.T) {
	wanted := []string{
		"reboot", "shutdown -h now", "sudo ls", "su -", "mkfs.ext4 /dev/sda1",
		"dd if=/dev/zero of=/dev/disk4", "systemctl poweroff",
		"rm -rf /", "rm -rf ~", "rm -rf $HOME", "rm -fr /*",
		":(){ :|:& };:", "ls && reboot", "echo hi; init 6", "diskutil eraseDisk JFSVolume",
		"crontab -r", "launchctl bootout system/com.foo", "sudo rm -rf dist",
	}
	for _, c := range wanted {
		if termForbiddenFor(c) == "" {
			t.Fatalf("%q should be forbidden", c)
		}
	}
	fine := []string{
		"ls -la", "rm -rf ./dist", "rm -rf /tmp/copher-scratch", "dd if=a.txt of=b.txt",
		"systemctl status nginx", "systemctl restart nginx", "diskutil list", "docker ps", "go build ./...",
		"echo reboot", "grep -r sudo .", "crontab -l",
	}
	for _, c := range fine {
		if r := termForbiddenFor(c); r != "" {
			t.Fatalf("%q should run, got %q", c, r)
		}
	}

	m := appModel(t)
	m.runCommand("/terminal")
	m.textarea.SetValue("reboot")
	_, c := m.Update(termEnter())
	if c != nil || m.termRun {
		t.Fatal("reboot must be refused, not run")
	}
	tx := transcriptText(m)
	if !strings.Contains(tx, "危险命令已禁止") {
		t.Fatalf("the refusal should be in the transcript:\n%s", tx)
	}
	// A refusal must not disturb terminal mode itself.
	if !m.termMode {
		t.Fatal("still in terminal mode after a refusal")
	}
}

// Commands that need a terminal this mode does not give them — full-screen
// monitors, editors, pagers — are refused outright instead of launching into
// escape-sequence garbage and a hung prompt.
func TestTerminalModeInteractive(t *testing.T) {
	if termBlockedFor("top") == "" {
		t.Fatal("bare top should be refused")
	}
	if termBlockedFor("top -l 1") != "" {
		t.Fatal("a snapshot top should run")
	}
	if termBlockedFor("top -b -n 1") != "" {
		t.Fatal("a batch top should run")
	}
	if termBlockedFor("vim notes.md") == "" {
		t.Fatal("an editor should always be refused")
	}
	if termBlockedFor("python") == "" {
		t.Fatal("a bare REPL should be refused")
	}
	if termBlockedFor("python x.py") != "" {
		t.Fatal("running a script should be allowed")
	}
	if termBlockedFor("ls -la") != "" {
		t.Fatal("ls needs no refusal")
	}

	m := appModel(t)
	m.runCommand("/terminal")
	// Enter vim: refused, nothing runs, and the refusal names the way out.
	m.textarea.SetValue("vim 1.txt")
	_, c := m.Update(termEnter())
	if c != nil || m.termRun {
		t.Fatal("a refused command must not start a run")
	}
	tx := transcriptText(m)
	if !strings.Contains(tx, "拒绝执行") || !strings.Contains(tx, "vim") {
		t.Fatalf("the refusal should be in the transcript:\n%s", tx)
	}

	// Fake an in-flight long run: the state says a run owns the live block,
	// but no process is waiting to be reaped by the test.
	m.termSeq++
	m.termRun = true
	m.termLabel = "make"
	m.termOut = &capWriter{max: 1 << 20}
	m.push(dimStyle.Render("⚟ $ ") + "make")
	m.termBlock = len(m.messages) - 1

	// A refused line must not kill the legitimate run in flight.
	m.textarea.SetValue("vim 2.txt")
	if _, c := m.Update(termEnter()); c != nil {
		t.Fatal("refusal should launch nothing")
	}
	if !m.termRun {
		t.Fatal("a refused command must not preempt the running one")
	}

	// Enter with a runnable command replaces the stuck run instead of
	// refusing.
	m.textarea.SetValue("echo after-make")
	_, c = m.Update(termEnter())
	if c == nil || !m.termRun {
		t.Fatal("Enter on a busy prompt should start the new command")
	}
	if m.termSeq < 2 {
		t.Fatalf("the run number should advance, got %d", m.termSeq)
	}
	done := firstTermDone(t, c)
	if done.code != 0 || !strings.Contains(done.out, "after-make") {
		t.Fatalf("preempted echo = %+v", done)
	}
	m.Update(done)
	tx = transcriptText(m)
	if !strings.Contains(tx, "已终止（改跑新命令）") {
		t.Fatalf("the old block should record the takeover:\n%s", tx)
	}
	if !strings.Contains(tx, "after-make") {
		t.Fatal("the new command's output should land in the transcript")
	}
	if m.termRun || m.termBlock != -1 {
		t.Fatal("state should be idle after the preempting run lands")
	}
}

// The live block grows while a command runs, and says so when a command has
// been silent long enough to suspect it is interactive.
func TestTerminalModeLiveRefresh(t *testing.T) {
	m := appModel(t)
	m.runCommand("/terminal")
	m.termSeq++
	seq := m.termSeq
	m.termRun = true
	m.termLabel = "make"
	m.termOut = &capWriter{max: 1 << 20}
	m.termOut.Write([]byte("cc main.c\ncc util.c\n"))
	m.push(dimStyle.Render("⚟ $ ") + "make")
	m.termBlock = len(m.messages) - 1

	m.Update(termTickMsg{seq: seq})
	body := m.messages[m.termBlock].body
	if !strings.Contains(body, "执行中") || !strings.Contains(body, "cc util.c") {
		t.Fatalf("live block should show the tail and the running state:\n%s", body)
	}

	// Silent for a while: the block starts explaining itself.
	m.termOut = &capWriter{max: 1 << 20}
	m.termStart = time.Now().Add(-4 * time.Second)
	m.Update(termTickMsg{seq: seq})
	if body := m.messages[m.termBlock].body; !strings.Contains(body, "暂无输出") {
		t.Fatalf("a long-silent run should hint at why:\n%s", body)
	}

	// A tick for a replaced run stops the chain without touching the block.
	m.messages[m.termBlock].body = "sentinel"
	if _, c := m.Update(termTickMsg{seq: seq + 1}); c != nil {
		t.Fatal("a stale tick must not re-arm")
	}
	if m.messages[m.termBlock].body != "sentinel" {
		t.Fatal("a stale tick must not rewrite the block")
	}
}

// The composer's hint must survive a dark theme: it used to be hardcoded
// black, which simply disappeared on the terminals people actually use.
func TestComposerPlaceholderReadable(t *testing.T) {
	m := appModel(t)
	fg := m.textarea.FocusedStyle.Placeholder.GetForeground()
	if fg == nil || fg == lipgloss.Color("#000000") || fg == lipgloss.Color("0") || fg == lipgloss.Color("16") {
		t.Fatalf("placeholder colour = %v, want a background-aware grey", fg)
	}
	// The theme muted colour, when set, wins over the adaptive default.
	m.app.Cfg.Theme.Muted = "#123456"
	applyPlaceholder(&m.textarea, m.app.Cfg.Theme.Muted)
	if got := m.textarea.FocusedStyle.Placeholder.GetForeground(); got != lipgloss.Color("#123456") {
		t.Fatalf("theme muted should win, got %v", got)
	}
}
