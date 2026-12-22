package main

import (
	"context"
	"copher/internal/app"
	"copher/internal/attach"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/quest"
	"copher/internal/store"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (m *fullModel) attachArgs(rest string) {
	if strings.TrimSpace(rest) == "" {
		if len(m.attachments) == 0 {
			m.note("还没有附件：/attach <文件路径>，或 /paste 把剪贴板里的图贴上来")
			return
		}
		names := make([]string, 0, len(m.attachments))
		for _, a := range m.attachments {
			names = append(names, firstNonEmptyStr(a.Name, a.Path))
		}
		m.note(fmt.Sprintf("%d 个待发附件：%s", len(names), strings.Join(names, "、")))
		return
	}
	var added []string
	for _, raw := range splitPaths(rest) {
		path, err := expandHome(raw)
		if err != nil {
			m.note("无法解析路径 " + raw + "：" + err.Error())
			continue
		}
		fi, err := os.Stat(path)
		if err != nil {
			m.note("找不到 " + raw + "：" + err.Error())
			continue
		}
		if fi.IsDir() {
			m.note(raw + " 是目录，只能附文件")
			continue
		}
		if fi.Size() > attach.MaxImageBytes {
			m.note(fmt.Sprintf("%s 有 %d 字节，超过 %d 字节的附件上限", raw, fi.Size(), attach.MaxImageBytes))
			continue
		}
		if len(m.attachments) >= attach.MaxImages+8 {
			m.note("附件太多，先 /detach 清空")
			break
		}
		m.attachments = append(m.attachments, core.Attachment{Type: "file", Path: path, Name: path})
		added = append(added, raw)
	}
	if len(added) > 0 {
		m.note("已附加 " + strings.Join(added, "、") + " — 随下一条消息发出")
	}
}

// jobWorkspace is the human name of the workspace a job belongs to: the directory
// its firings run in, and for a row stored before jobs recorded one, the project id
// it does carry. A listing tags a row with it because two rows with the same cron
// expression are only told apart by where they do their work.
func (m *fullModel) jobWorkspace(j core.Job) string {
	switch {
	case j.Workdir != "":
		return displayPath(j.Workdir)
	case j.ProjectID != "":
		return "项目 " + strings.TrimPrefix(j.ProjectID, "prj_")
	default:
		return "工作区未知"
	}
}

// foreignJobCount is how many jobs the schedule holds that this workspace does not
// own. An empty listing has two very different reasons, and this is the one that
// decides whether the answer is "还没有定时任务" or "这里没有，别处有".
func (m *fullModel) foreignJobCount(ctx context.Context) int {
	jobs, err := m.app.Jobs.List(ctx, "")
	if err != nil {
		return 0
	}
	n := 0
	for _, j := range jobs {
		if j.ProjectID != m.app.Cfg.Project {
			n++
		}
	}
	return n
}

// jobProjects counts the distinct tenants a listing spans, so the header's "N 个"
// is not a restatement of the row count.
func (m *fullModel) jobProjects(jobs []core.Job) int {
	seen := map[string]bool{}
	for _, j := range jobs {
		seen[j.ProjectID] = true
	}
	return len(seen)
}

// jobScopeDir is the directory the listing's filter came from. Root is what every
// real run is finalized with; the field is empty only in a process assembled without
// one, and its workdir is the next best thing to name rather than a blank in the
// middle of a sentence.
func (m *fullModel) jobScopeDir() string {
	root := m.app.Cfg.Root
	if root == "" {
		root = m.app.Cfg.Workdir
	}
	return displayPath(root)
}

// jobsArgs reads and changes the stored schedule. The schedule is partitioned by
// project — the workspace a job was created in — so "list" means this workspace and
// "list all" means every one; the verbs that name an id are not partitioned, because
// an id already names the job. A cron pattern is five fields that contain spaces of
// its own, so "create" splits by position rather than by quoting: the five fields
// after it are the expression and everything past them is the prompt.
func (m *fullModel) jobsArgs(rest string) {
	ctx := context.Background()
	fields := strings.Fields(rest)
	op := "list"
	if len(fields) > 0 {
		op = strings.ToLower(fields[0])
	}
	fail := func(err error) {
		if errors.Is(err, store.ErrNotFound) {
			m.note("找不到这个任务 id — 用 /jobs list 查看本工作区（/jobs list all 看全部），run/pause/resume/delete 也可以只打 id 开头几位")
			return
		}
		m.push(errStyle.Render("error: " + err.Error()))
	}
	switch op {
	case "list", "ls":
		// The schedule is partitioned by project — the workspace a job was made in —
		// and not by machine. The header used to print this process's lease stamp
		// ("本机 host-pid") where the filter's name belongs, so two windows on one
		// database read it as "per machine" and then wondered why the other one's
		// schedule was empty. Say the directory, and say what is hidden: `/jobs list
		// all` drops the filter, which is what the desktop panel does by default.
		all := len(fields) > 1 && strings.EqualFold(fields[1], "all")
		scope := m.app.Cfg.Project
		if all {
			scope = ""
		}
		jobs, err := m.app.Jobs.List(ctx, scope)
		if err != nil {
			fail(err)
			return
		}
		if len(jobs) == 0 {
			// An empty list here has always meant "not in this workspace", which is
			// exactly the sentence people misread as "no jobs at all" while the
			// schedule sat one directory away. Say which of the two it is.
			if !all {
				if n := m.foreignJobCount(ctx); n > 0 {
					m.note(fmt.Sprintf("这个工作区没有定时任务（%s），其他工作区有 %d 条 — /jobs list all",
						m.jobScopeDir(), n))
					return
				}
			}
			m.note("还没有定时任务：/jobs create <分 时 日 月 周> <提示词>")
			return
		}
		var b strings.Builder
		switch {
		case all:
			b.WriteString(helpStyle.Render(fmt.Sprintf("定时任务 %d 条（全部工作区 · %d 个）：", len(jobs), m.jobProjects(jobs))))
		default:
			// Naming the directory is the whole point of the header: it is the filter
			// that was applied, where the old text printed a lease stamp. The pointer
			// to `/jobs list all` only appears when there really is somewhere else to
			// look, so a one-workspace machine does not read about a problem it lacks.
			extra := ""
			if n := m.foreignJobCount(ctx); n > 0 {
				extra = fmt.Sprintf("，其他工作区另有 %d 条 — /jobs list all", n)
			}
			b.WriteString(helpStyle.Render(fmt.Sprintf("定时任务 %d 条（工作区 %s%s）：",
				len(jobs), m.jobScopeDir(), extra)))
		}
		for _, j := range jobs {
			marker := "▸ "
			if !j.Enabled {
				marker = "· "
			}
			// A running job keeps its next_run pinned at the minute it was claimed
			// until the firing ends, so printing that past time reads as "stuck".
			// Say it is executing instead, and name the owner when it is not us so
			// two windows sharing one database can tell who holds the claim.
			status := "下次 " + j.NextRun.Local().Format("01-02 15:04 ")
			if j.Enabled && j.LeaseOwner != "" && j.LeaseUntil.After(time.Now()) {
				status = "执行中 "
				if j.LeaseOwner != m.app.Jobs.Owner() {
					status += j.LeaseOwner + " "
				}
			}
			// 补跑策略显示一次就够：任务自己写明的原样显示，没写显示配置里的默认，
			// 因为「这条任务要求怎么补」和「这台机器默认怎么补」是两回事。
			policy := j.CatchUp
			if policy == "" {
				policy = m.app.Cfg.Jobs.CatchUpDefault
			}
			if policy != "" {
				status += "补跑 " + policy + " "
			}
			// The unfiltered view is the one place two rows with the same expression
			// can be confused, so each of them says where it works.
			where := ""
			if all {
				where = " @" + m.jobWorkspace(j) + " "
			}
			line := marker + j.ID + dimStyle.Render("  "+j.Cron+"  "+status+where)
			if !j.Enabled {
				line += dimStyle.Render("已停用 ")
			}
			line += "\n  " + titleFor(j.Prompt)
			if j.LastResult != "" {
				at := ""
				if !j.LastRun.IsZero() {
					at = j.LastRun.Local().Format("01-02 15:04") + " "
				}
				line += "\n" + dimStyle.Render("  上次 "+at+j.LastResult)
			}
			b.WriteString("\n" + line)
		}
		m.push(b.String())
	case "create":
		if len(fields) < 7 {
			m.note("用法：/jobs create <分 时 日 月 周> <提示词>，例如 /jobs create */10 * * * * 汇总今天的提交")
			return
		}
		j, err := m.app.Jobs.Create(ctx, core.Job{
			Cron:      strings.Join(fields[1:6], " "),
			Prompt:    strings.Join(fields[6:], " "),
			Mode:      m.mode,
			Agent:     m.agent,
			ProjectID: m.app.Cfg.Project,
		}, time.Now())
		if err != nil {
			fail(err)
			return
		}
		m.note("已排期 " + j.ID + "：" + j.Cron + "，下次 " + j.NextRun.Local().Format("01-02 15:04") +
			"（以 " + modeOr(j.Mode) + " 模式跑，工作区 " + m.jobScopeDir() + "，桌面版【定时任务】列全部工作区）")
	case "run":
		id := m.jobTarget(ctx, op, jobArg(fields))
		if id == "" {
			return
		}
		// The run goes to the background on purpose: it is a real turn, and blocking
		// here would freeze the interface for as long as the model takes to answer.
		m.note("已触发 " + id + " — 跑完会在转录里报告")
		prog := m.prog
		if prog == nil {
			m.note("当前界面无法接收结果，改用 /jobs list 查看上次运行")
			return
		}
		go func() {
			j, out, err := m.app.Jobs.RunNow(ctx, id)
			title := "定时任务 " + id + " 已运行"
			if j.SessionID != "" {
				title += "（会话 " + j.SessionID + "）"
			}
			body, level := out, "info"
			if err != nil {
				body, level = err.Error(), "error"
			}
			prog.Send(noticeBlockMsg{level: level, title: title, body: body, sid: j.SessionID})
		}()
	case "pause", "resume":
		id := m.jobTarget(ctx, op, jobArg(fields))
		if id == "" {
			return
		}
		j, err := m.app.Jobs.SetEnabled(ctx, id, op == "resume")
		if err != nil {
			fail(err)
			return
		}
		if op == "pause" {
			// A paused job keeps its next_run: switching it back on resumes it rather
			// than making the user wait for a freshly computed minute.
			m.note("已停用 " + j.ID + "（排期保留，resume 即恢复）")
			return
		}
		m.note("已恢复 " + j.ID + "，下次 " + j.NextRun.Local().Format("01-02 15:04"))
	case "delete":
		id := m.jobTarget(ctx, op, jobArg(fields))
		if id == "" {
			return
		}
		if err := m.app.Jobs.Delete(ctx, id); err != nil {
			fail(err)
			return
		}
		m.note("已删除 " + id)
	default:
		m.note("用法：/jobs [list | list all | create <分 时 日 月 周> <提示词> | run <id> | pause|resume <id> | delete <id>]（list 只看本工作区，list all 看全部工作区）")
	}
}

// jobArg is the id the user named after the verb, or "" when they named nothing.
func jobArg(fields []string) string {
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}

// jobTarget resolves the one job a run/pause/resume/delete line names. A full id
// is used as typed; a prefix is expanded against this project's schedule when it
// matches exactly one job — nobody should have to transcribe all of
// job_mvt5t3xvce722db619f0 to delete a weather reminder. An empty or ambiguous
// argument prints the schedule (the ambiguous ones marked) and returns "", so the
// caller acts only when the naming was unambiguous. An argument matching nothing
// here passes through untouched: the operation's own not-found is the honest
// answer for a job scheduled under another project.
func (m *fullModel) jobTarget(ctx context.Context, op, arg string) string {
	jobs, err := m.app.Jobs.List(ctx, m.app.Cfg.Project)
	if err != nil {
		return arg // expansion is a convenience; let the verb report the real error
	}
	if arg == "" {
		var b strings.Builder
		b.WriteString(helpStyle.Render(fmt.Sprintf("/jobs %s 需要指定任务 — 当前排期：", op)))
		if len(jobs) == 0 {
			// "（空）" on its own reads as "there is no schedule", which is the opposite
			// of what a partitioned one means: those rows exist, in another tenant.
			// Listing them here, tagged with where they work, is the point — the verb
			// the person typed takes an id, and the id is what they came to copy.
			if far, err := m.app.Jobs.List(ctx, ""); err == nil && len(far) > 0 {
				b.WriteString("\n" + dimStyle.Render(fmt.Sprintf("  （本工作区没有，其他工作区 %d 条 — /jobs list all）", len(far))))
				for _, j := range far {
					b.WriteString("\n" + m.jobLine(j, true))
				}
			} else {
				b.WriteString("\n" + dimStyle.Render("  （空）"))
			}
		}
		for _, j := range jobs {
			b.WriteString("\n" + m.jobLine(j, false))
		}
		m.push(b.String())
		return ""
	}
	lower := strings.ToLower(arg)
	var matches []core.Job
	for _, j := range jobs {
		if strings.EqualFold(j.ID, arg) {
			return j.ID
		}
		if strings.HasPrefix(strings.ToLower(j.ID), lower) {
			matches = append(matches, j)
		}
	}
	switch len(matches) {
	case 0:
		// The verbs act on an id, not on a partition, so a prefix that only makes
		// sense in another workspace should still resolve rather than bounce off the
		// store as a not-found with 26 characters to retype. Only here: a prefix that
		// is unique at home must not be made ambiguous by somebody else's schedule.
		if far, err := m.app.Jobs.List(ctx, ""); err == nil {
			var hits []core.Job
			for _, j := range far {
				if strings.EqualFold(j.ID, arg) {
					return j.ID
				}
				if strings.HasPrefix(strings.ToLower(j.ID), lower) {
					hits = append(hits, j)
				}
			}
			switch len(hits) {
			case 1:
				return hits[0].ID
			case 0:
			default:
				var b strings.Builder
				b.WriteString(helpStyle.Render(fmt.Sprintf("%q 在其他工作区同时指向 %d 个任务，请再输长一点：", arg, len(hits))))
				for _, j := range hits {
					b.WriteString("\n" + m.jobLine(j, true))
				}
				m.push(b.String())
				return ""
			}
		}
		return arg
	case 1:
		return matches[0].ID
	default:
		var b strings.Builder
		b.WriteString(helpStyle.Render(fmt.Sprintf("%q 同时指向 %d 个任务，请再输长一点：", arg, len(matches))))
		for _, j := range matches {
			b.WriteString("\n" + m.jobLine(j, false))
		}
		m.push(b.String())
		return ""
	}
}

// jobLine is one schedule entry in the terse form the id hints use: id, cron, next
// firing, prompt. The directory goes on it when the listing spans more than this
// workspace, which is the only case where two rows need telling apart by where they
// do their work.
func (m *fullModel) jobLine(j core.Job, showDir bool) string {
	marker := "▸ "
	if !j.Enabled {
		marker = "· "
	}
	next := j.NextRun.Local().Format("01-02 15:04")
	if !j.Enabled {
		next += " 已停用"
	}
	if showDir {
		next += " @" + m.jobWorkspace(j)
	}
	return marker + j.ID + dimStyle.Render("  "+j.Cron+"  下次 "+next) + "\n    " + titleFor(j.Prompt)
}

// questArgs is /quest: the outer loop for this project, started from the tab that asked
// for it. The rounds run in a goroutine and the loop's own notices come back as blocks,
// so the interface stays usable — which is the point of a quest a person can walk away
// from and come back to.
func (m *fullModel) questArgs(rest string) {
	if strings.EqualFold(strings.TrimSpace(rest), "stop") {
		m.stopQuest()
		return
	}
	if m.questRun {
		m.note("这一屏已经有 quest 在跑 — Esc 或 /quest stop 停它")
		return
	}
	if m.busy {
		m.note("回合进行中 — 先按 Esc 中断再起 quest")
		return
	}
	specPath := strings.TrimSpace(rest)
	spec, err := quest.Load(specPath, m.app.Cfg.Root)
	if err != nil {
		m.note(err.Error())
		return
	}
	// A quest's mode is the loop's promise, not the tab's mood: it runs unattended
	// rounds, so it takes acceptEdits. The loosest mode is the one a person chose on
	// purpose, so that carries over; anything narrower than the default does not,
	// because a loop that cannot write is not a quest.
	in := app.QuestInput{Workdir: m.app.Cfg.Workdir, Spec: spec}
	switch modeOr(m.mode) {
	case core.ModeBypass, core.ModeFull:
		in.Mode = m.mode
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := app.NewQuestDriver(m.app, in)
	sid, err := d.EnsureSession(ctx, spec)
	if err != nil {
		cancel()
		m.note(err.Error())
		return
	}
	// The tab follows the session the quest owns, because that is where its turns,
	// its approvals and its todo list are. Switching first is also what makes the
	// approval panel below reachable: a form only shows in the tab holding its
	// session.
	m.switchToSession(sid, spec.Path)
	m.questRun = true
	m.questCancel = cancel
	prog := m.prog
	if prog == nil {
		cancel()
		m.questRun = false
		m.questCancel = nil
		m.note("当前界面无法接收 quest 的报告")
		return
	}
	limits := app.QuestConfig(m.app.Cfg.Quest, spec.Limits)
	m.note(fmt.Sprintf("quest 已起：%s · 会话 %s · 上限 %d 轮 · 墙钟 %s（Esc 停）",
		filepath.Base(spec.Path), sid, limits.MaxRounds, limits.WallClock))
	go func() {
		defer cancel()
		res, err := m.runQuest(ctx, prog, d, sid, spec, limits)
		prog.Send(questEndMsg{res: res, err: err, sid: sid})
	}()
}

// runQuest is the goroutine behind /quest. It holds no interface state: everything it
// says goes through the sink, because nothing but the event loop may touch the model.
func (m *fullModel) runQuest(ctx context.Context, prog msgSink, d *app.QuestDriver, sid string,
	spec *quest.Spec, limits quest.Config) (*quest.Result, error) {
	act, err := m.app.Sessions.Get(ctx, sid)
	if err != nil {
		return nil, err
	}
	judge, err := d.Judge(ctx, sid)
	if err != nil {
		return nil, err
	}
	// The commands are asked about before a round is bought. They come from a file
	// in the project, and a project's files may have arrived from somewhere else:
	// the judge runs only what a person has said yes to, and this tab is where that
	// person is. Esc — cancelling ctx — is a refusal, and the loop stops with the
	// list rather than running on evidence it cannot read.
	pending := make([]string, 0, len(spec.Acceptance.Commands))
	for _, cmd := range spec.Acceptance.Commands {
		if judge.Check("acceptance", []string{cmd}) != policy.Allow {
			pending = append(pending, cmd)
		}
	}
	if len(pending) > 0 {
		opts := make([]core.FormOption, 0, len(pending)+1)
		for _, cmd := range pending {
			opts = append(opts, core.FormOption{Label: cmd, Value: cmd})
		}
		opts = append(opts, core.FormOption{
			Label:       "都不批准：停在这里",
			Description: "判定不会跑任何一条，quest 也就不会开始",
			Value:       questRefuse,
		})
		f := &core.Form{
			Title: fmt.Sprintf("%s 的验收命令 — 判定会真的执行选中的这些", filepath.Base(spec.Path)),
			Questions: []core.FormQuestion{{
				ID:       "acceptance",
				Header:   "在这台机器上运行？",
				Prompt:   "按命令钉住：改一条命令，那条就要重新批准。没选中的不会被判定运行，quest 会在缺它的地方停下。",
				Options:  opts,
				Multiple: true,
			}},
		}
		ans, err := act.Form(ctx, f)
		if err != nil {
			return nil, err
		}
		choices, _ := ans["acceptance"].([]string)
		var refused bool
		for _, cmd := range choices {
			if cmd == questRefuse {
				refused = true
				break
			}
			if err := d.Approve(ctx, sid, cmd); err != nil {
				return nil, err
			}
		}
		if refused {
			return nil, fmt.Errorf("%d 条验收命令一条也没有批准，quest 没有开始：%s\n"+
				"要跑它们请先起一次并批准，或改 spec 里的命令。",
				len(pending), "\n  - "+strings.Join(pending, "\n  - "))
		}
		rest := make([]string, 0, len(pending))
		for _, cmd := range pending {
			if !containsStr(choices, cmd) {
				rest = append(rest, cmd)
			}
		}
		if len(rest) > 0 {
			return nil, fmt.Errorf("还有 %d 条验收命令没有批准，判定读不到它们的证据，quest 没有开始：%s\n"+
				"要继续：批准剩下的这些，或把它们从 spec 里去掉。",
				len(rest), "\n  - "+strings.Join(rest, "\n  - "))
		}
	}

	// The rounds are unattended, so a permission request inside one has nobody to ask
	// — but this tab is attached, unlike the CLI's detached run. Nothing is installed
	// here: the request reaches the panel that the tab is already watching, and the
	// answer is the user's rather than a default. That is also why a quest started from
	// the interface can be trusted with a mode it would not pick for itself.
	runner := quest.NewRunner(d, judge, limits, m.app.Log, func(n quest.Notice) {
		prog.Send(noticeBlockMsg{
			level: n.Level,
			title: fmt.Sprintf("quest 第 %d/%d 轮", n.Round, n.MaxRounds),
			body:  n.Text,
			sid:   sid,
		})
	})
	return runner.Run(ctx, spec)
}

const questRefuse = "\x00refuse"

func containsStr(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

// stopQuest ends the loop between rounds. The loop itself interrupts the round that is
// in flight, so this returns immediately and the report arrives when the turn lets go.
func (m *fullModel) stopQuest() {
	if !m.questRun || m.questCancel == nil {
		m.note("没有正在跑的 quest")
		return
	}
	m.questCancel()
	m.note("已请求停止 quest — 当前回合打断后不再开下一轮")
	m.render()
}

// questBlock is the loop's ending as two strings the transcript can show: the line the
// block is headed with, and what happened.
func questBlock(res *quest.Result, err error) (string, string) {
	if err != nil {
		return "quest 没有跑成", err.Error()
	}
	if res == nil {
		return "quest 没有跑成", "循环没有给出结果"
	}
	title := fmt.Sprintf("quest 结束：%s · %d 轮 · 用时 %s · 成本 %.4f",
		res.Status, res.Rounds, res.Elapsed, res.Usage.Cost)
	var b strings.Builder
	if res.Message != "" {
		b.WriteString(res.Message + "\n")
	}
	b.WriteString(verdictBlock(res.Verdict))
	if res.Review != "" {
		b.WriteString("整份 spec 复核：" + res.Review + "\n")
	}
	if res.Findings != "" {
		b.WriteString("复核意见：\n" + res.Findings + "\n")
	}
	// The ledger the user sees in the panel belongs to this session, and only to it:
	// saying so at the end is the honest footnote to "the quest is done".
	b.WriteString("会话：" + res.SessionID + "（这一条的 todo 面板就是本项目的台账）")
	return title, strings.TrimRight(b.String(), "\n")
}

// pasteFromClipboard reads what the system clipboard holds: a picture becomes an
// attachment, text goes where the cursor is. The read is synchronous on purpose —
// one clipboard call per keypress is cheap next to the turn it is preparing, and
// keeping it out of the event loop means no message can arrive after the user has
// moved on.
