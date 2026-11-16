package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/update"
	"copher/internal/version"
)

// updateCmd implements `copher update`: read the release manifest and, when a
// newer version exists, ask before downloading — a binary swap is not something
// a command does unasked. -check only looks; -y answers the question itself for
// scripts. The bar draws on stderr so `copher update -y > log` stays clean.
func updateCmd(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "only check, do not download")
	yes := fs.Bool("y", false, "answer the download prompt with yes (for scripts)")
	url := fs.String("url", "", "manifest URL (default: COPHER_UPDATE_URL or "+update.DefaultManifestURL+")")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *url == "" {
		*url = update.ManifestURL()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c, err := update.CheckManifest(ctx, version.Version, *url)
	if err != nil {
		return err
	}
	if *jsonOut && (*checkOnly || !c.Newer) {
		return printJSON(c)
	}
	if !c.Newer {
		fmt.Printf("已是最新版本 %s\n", c.Current)
		return nil
	}
	fmt.Printf("发现新版本 %s（当前 %s）\n", c.Latest, c.Current)
	if c.Notes != "" {
		fmt.Println(c.Notes)
	}
	if *checkOnly {
		fmt.Println("运行 copher update 下载并安装")
		return nil
	}
	if c.Platform == nil {
		return fmt.Errorf("清单里没有 %s 平台的下载地址", update.PlatformKey())
	}
	if !*yes && !confirmUpdate(c.Latest) {
		fmt.Println("已取消，本次不更新")
		return nil
	}
	if err := update.ApplyProgress(ctx, c, "",
		func(s string) { fmt.Fprintln(os.Stderr, s) },
		func(p update.Progress) { drawBar(os.Stderr, p) },
	); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(map[string]any{"updated": true, "version": c.Latest})
	}
	fmt.Printf("已更新到 %s，重新启动 copher 生效\n", c.Latest)
	return nil
}

// confirmUpdate asks the person whether this update should run. The default is
// yes on a bare Enter — a new version is why the command was typed — but any
// other answer, n included, cancels.
func confirmUpdate(latest string) bool {
	fmt.Printf("是否下载并安装 %s？[Y/n] ", latest)
	var line string
	if _, err := fmt.Scanln(&line); err != nil {
		// An empty Enter arrives as an error on some platforms; it is a yes.
		line = ""
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "y", "yes":
		return true
	default:
		return false
	}
}

// barWidth is the bar's cell count inside the brackets.
const barWidth = 24

// drawBar repaints one terminal line with the download's progress. A total of
// zero (no Content-Length, chunked transfer) falls back to bytes-so-far; the
// carriage return keeps it a one-line meter instead of a page of lines.
func drawBar(w *os.File, p update.Progress) {
	frac := 0.0
	label := fmt.Sprintf(" %s", humanBytes(p.Done))
	if p.Total > 0 {
		frac = float64(p.Done) / float64(p.Total)
		label += " / " + humanBytes(p.Total)
	} else {
		label += "（大小未知）"
	}
	filled := int(frac * float64(barWidth))
	if filled > barWidth {
		filled = barWidth
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)
	fmt.Fprintf(w, "\r下载中 [%s]%3d%%%s", bar, int(frac*100), label+"   ")
	if p.Done >= p.Total && p.Total > 0 {
		fmt.Fprintln(w)
	}
}

// updateMsg carries update progress and the final answer back to the UI thread.
// A download takes seconds to minutes; none of it may happen between two frames.
type updateMsg struct {
	text    string // progress line, when done is false
	check   *update.Check
	err     error
	done    bool
	applied bool
	// progress fills the bar in the notice row: total may be 0 when the release
	// host sends no Content-Length, in which case the bar shows bytes alone.
	progress update.Progress
}

// updateArgs runs /update in the background: check the manifest, and hand a
// newer version to the person as a question rather than replacing the binary
// unasked. The running binary is replaced by rename only after a yes, so this
// process keeps its old inode until it exits — the update takes effect on the
// next launch, never mid-conversation.
func (m *fullModel) updateArgs(rest string) {
	checkOnly := strings.EqualFold(strings.TrimSpace(rest), "check")
	if m.updating {
		m.note("更新已在进行中")
		return
	}
	m.updating = true
	m.note("正在检查更新…")
	prog := m.prog
	go func() {
		send := func(msg updateMsg) {
			if prog != nil {
				prog.Send(msg)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		c, err := update.CheckManifest(ctx, version.Version, update.ManifestURL())
		if err != nil {
			send(updateMsg{err: err, done: true})
			return
		}
		if !c.Newer || checkOnly {
			send(updateMsg{check: c, done: true})
			return
		}
		send(updateMsg{check: c, done: true}) // the check's answer; the panel asks
	}()
}

// updateAnswerMsg is the panel's answer: accept=true means the person said yes
// to downloading the check the panel was carrying.
type updateAnswerMsg struct {
	check  *update.Check
	accept bool
}

// startUpdateDownload runs the install in the background after the yes: the
// bar lives in the notice row, one repaint per chunk, and the transcript gets
// the outcome either way.
func (m *fullModel) startUpdateDownload(c *update.Check) {
	if m.updating {
		m.note("更新已在进行中")
		return
	}
	m.updating = true
	prog := m.prog
	go func() {
		send := func(msg updateMsg) {
			if prog != nil {
				prog.Send(msg)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := update.ApplyProgress(ctx, c, "",
			func(s string) { send(updateMsg{text: s}) },
			func(p update.Progress) { send(updateMsg{text: "正在下载 " + c.Latest, progress: p}) },
		)
		send(updateMsg{check: c, err: err, done: true, applied: err == nil})
	}()
}

// updateBarText renders the notice row while the download runs: a fixed-width
// bar where the server said how big the artifact is, bytes alone where it did
// not. progress.Done==0 means the milestone strings (下载完成，正在替换…) and
// the text rides alone.
func updateBarText(p update.Progress, text string) string {
	if p.Done <= 0 {
		return text
	}
	frac := 0.0
	label := humanBytes(p.Done)
	if p.Total > 0 {
		frac = float64(p.Done) / float64(p.Total)
		label += " / " + humanBytes(p.Total)
	}
	filled := int(frac * float64(barWidth))
	if filled > barWidth {
		filled = barWidth
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)
	return fmt.Sprintf("正在下载 [%s] %d%%  %s", bar, int(frac*100), label)
}

// updatePanelView is the confirmation the check parks over the composer until
// the person answers: the version found, and the two keys that decide. It
// keeps the permission panel's shape — border, y/n keys, modal keyboard —
// because the question is of the same weight: the next frame replaces the
// binary every future launch runs.
func (m *fullModel) updatePanelView() string {
	c := m.pendingUpdate
	if c == nil {
		return ""
	}
	w := min(m.width-4, 60)
	rows := []string{
		"  " + addStyle.Render("发现新版本 "+c.Latest) + dimStyle.Render("（当前 "+c.Current+"）"),
	}
	if c.Notes != "" {
		rows = append(rows, "  "+dimStyle.Render(ansi.Truncate(c.Notes, max(20, w-4), "…")))
	}
	rows = append(rows, "",
		"  下载并安装吗？替换在重启后生效",
		"  "+m.updatePanelSelRow(true),
		"  "+m.updatePanelSelRow(false),
	)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("212")).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(rows, "\n"))
}

// updatePanelSelRow draws one of the panel's two answers, highlighted when it
// is the one Enter would take.
func (m *fullModel) updatePanelSelRow(accept bool) string {
	selRow := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	label := "下载并安装  (y)"
	if !accept {
		label = "暂不更新  (n)"
	}
	if m.updateAccept == accept {
		return selRow.Render("▶ " + label)
	}
	return "   " + label
}
