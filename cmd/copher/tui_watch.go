package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"copher/internal/agent"
	"copher/internal/app"
	"copher/internal/core"
)

// watchReportMsg carries an immediately computed status report back to the UI
// thread. The numbers are read off the live process on a goroutine the moment
// the mention is submitted — no model turn, no child session, no probing —
// because a person watching a delegated task asked a question the process can
// answer directly, and waiting on a model to read a manual first is how the
// answer took longer than the task.
type watchReportMsg struct {
	sid string
	md  string
}

// instantSkills are the @mentions the TUI answers by itself. The engine's
// background-skill route stays untouched for serve and web, where nothing
// intercepts the mention; a TUI that answers locally simply never forwards the
// token, so the two routes cannot double-fire in one process.
var instantSkills = map[string]bool{"watch-task": true}

// interceptInstantSkills handles every instant mention in the submitted text
// and returns the text with those tokens removed. rest=="" and fired==true mean
// the send was nothing but mentions: it is answered, not started as a turn.
func (m *fullModel) interceptInstantSkills(text string) (rest string, fired bool) {
	if !strings.ContainsRune(text, '@') {
		return text, false
	}
	var parts []string
	pos := 0
	for _, me := range agent.FindSkillMentions(text) {
		if !instantSkills[me.ID] {
			continue
		}
		parts = append(parts, text[pos:me.Start])
		pos = me.End
		fired = true
		m.fireWatchTask(text)
	}
	if !fired {
		return text, false
	}
	parts = append(parts, text[pos:])
	return strings.TrimSpace(strings.Join(parts, "")), true
}

// fireWatchTask shows the send where it belongs (under whatever is running)
// and hands the computation to a goroutine: the submit itself never blocks.
//
// The echo goes to the expiring tail with the report it asks for, not to the
// record. A @watch-task send is a question about one instant, and nothing about
// it is worth a row later: pushed as a message it survives the turn into the
// history, so every person who checks twice pays for the check in content that
// stopped meaning anything seconds after it was drawn.
func (m *fullModel) fireWatchTask(full string) {
	sid, busy, start := m.sid, m.busy, m.turnStart
	echo := userStyle.Render("You › 任务观察（即时统计）") + " " + full
	m.watchTail = append(m.watchTail, ephemeralBlock{body: echo, at: time.Now()})
	m.render()
	go func() {
		m.prog.Send(watchReportMsg{sid: sid, md: buildWatchReport(m.app, sid, busy, start)})
	}()
}

// buildWatchReport aggregates the live state of this process into one markdown
// table. Every row states a reading, never a guess: a source that is missing is
// named as missing.
func buildWatchReport(a *app.App, sid string, busy bool, turnStart time.Time) string {
	if sid == "" {
		return "**任务健康报告** · 即时统计\n\n还没有会话 — 没有可观察的执行状态。先发一条消息，再 @watch-task。\n"
	}
	ctx := context.Background()
	clean := func(s string) string {
		return strings.TrimSpace(strings.NewReplacer("|", "／", "\n", " ", "\r", " ").Replace(s))
	}

	who := []string{fmt.Sprintf("本会话 `%s` · %s", sid, orBusy(busy, turnStart))}

	// The delegation tree: children of children included, one standing BFS over
	// the live registry (the store hides them by design).
	kids := map[string]bool{}
	frontier := []string{sid}
	for len(frontier) > 0 {
		cur := frontier[0]
		frontier = frontier[1:]
		for _, k := range a.Sessions.Children(cur) {
			if kids[k.ID] {
				continue
			}
			kids[k.ID] = true
			frontier = append(frontier, k.ID)
			who = append(who, fmt.Sprintf("子会话 `%s`（%s）· %s", k.ID,
				clean(firstNonEmptyStr(k.Title, "subagent: "+k.Agent)), kidState(k, cur != sid)))
		}
	}
	if len(kids) == 0 {
		who = append(who, "当前没有驻留的子会话（已完成并卸载的不算）")
	}

	// Progress: the plan ledger of this session and every live child.
	var prog []string
	ids := []string{sid}
	for id := range kids {
		ids = append(ids, id)
	}
	sort.Strings(ids[1:])
	for _, id := range ids {
		tasks, err := a.Store.ListTasks(ctx, id)
		if err != nil {
			prog = append(prog, fmt.Sprintf("`%s` 计划读不到：%s", id, clean(err.Error())))
			continue
		}
		if len(tasks) == 0 {
			continue
		}
		done := 0
		for _, t := range tasks {
			if t.Status == core.TaskDone || t.Status == core.TaskSkipped {
				done++
			}
		}
		label := "本会话"
		if id != sid {
			label = "`" + id + "`"
		}
		prog = append(prog, fmt.Sprintf("%s 计划 **%d/%d**", label, done, len(tasks)))
	}
	if len(prog) == 0 {
		prog = append(prog, "没有计划清单")
	}

	// What blocks: parked approvals and forms inside this tree, with the honest
	// watching flag (a relay subscription does not count).
	var stuck, next []string
	for _, w := range a.Sessions.Waiting() {
		if w.SessionID != sid && !kids[w.SessionID] {
			continue
		}
		ask := clean(w.Asking)
		if ask == "" {
			ask = "（未给出问题原文）"
		}
		if w.Permissions > 0 {
			stuck = append(stuck, fmt.Sprintf("`%s` 在等你批准：**%s**（%d 项审批，%s）",
				w.SessionID, ask, w.Permissions, watchWord(w.Watching)))
			next = append(next, fmt.Sprintf("在本窗口答弹窗，或 `/sessions %s` 打开回答", w.SessionID))
		}
		if w.Forms > 0 {
			stuck = append(stuck, fmt.Sprintf("`%s` 在等你回答表单（%d 份，%s）",
				w.SessionID, w.Forms, watchWord(w.Watching)))
			next = append(next, fmt.Sprintf("`/sessions %s` 打开作答", w.SessionID))
		}
	}
	if len(stuck) == 0 {
		stuck = append(stuck, "无阻塞")
		switch {
		case len(kids) > 0:
			next = append(next, "等子会话返回即可；不要 interrupt")
		case busy:
			next = append(next, "本回合仍在跑，无需干预")
		default:
			next = append(next, "一切正常，无需干预")
		}
	}

	var b strings.Builder
	b.WriteString("**任务健康报告** · 即时统计（本地进程，未走模型）\n\n")
	b.WriteString("| 项 | 结论 |\n|---|---|\n")
	cell := func(rows []string) string {
		return strings.NewReplacer("|", "／", "\n", " ", "\r", " ").Replace(strings.Join(rows, "；"))
	}
	fmt.Fprintf(&b, "| 谁在跑 | %s |\n", cell(who))
	fmt.Fprintf(&b, "| 进度 | %s |\n", cell(prog))
	fmt.Fprintf(&b, "| 卡在哪 | %s |\n", cell(stuck))
	fmt.Fprintf(&b, "| 下一步 | %s |\n", cell(next))
	return b.String()
}

func orBusy(busy bool, turnStart time.Time) string {
	switch {
	case busy && !turnStart.IsZero():
		return fmt.Sprintf("回合运行中，已 `%s`", time.Since(turnStart).Truncate(time.Second))
	case busy:
		return "回合运行中"
	default:
		return "空闲"
	}
}

// kidState words a child session's status the way a person reads it, and says
// how long ago it last moved. Nested lines are marked so a grandchild is not
// mistaken for a direct delegation.
func kidState(s core.Session, nested bool) string {
	st := map[string]string{
		core.StatusRunning: "运行中",
		core.StatusWaiting: "在等人",
		core.StatusIdle:    "空闲",
		"error":            "出错",
	}[s.Status]
	if st == "" {
		st = s.Status
	}
	word := fmt.Sprintf("%s · agent `%s` · 最后更新 %s", st, firstNonEmptyStr(s.Agent, "?"), agoCN(time.Since(s.UpdatedAt)))
	if nested {
		word = "（嵌套）" + word
	}
	return word
}

func watchWord(watching bool) string {
	if watching {
		return "已有人在查看"
	}
	return "且无人查看"
}

func agoCN(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d小时前", int(d.Hours()))
	default:
		return fmt.Sprintf("%d天前", int(d.Hours()/24))
	}
}
