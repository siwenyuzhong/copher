package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/quest"
)

// The quest's front end in the interface: a person types /quest, a panel asks them
// about the commands the judge will run, the rounds report themselves as blocks, and
// Esc stops it. The loop's arithmetic has its own tests; what can only be checked
// here is that the parts the loop depends on — the form, the approval, the report —
// actually reach a screen.

const questGate = `test -f made.txt`

// questSpec writes a spec whose gate cannot pass, so one round is all the loop can do
// before its own ceiling stops it. The ceiling is in the spec rather than the test
// because the spec is what a person writes, and this checks the reading of it.
func questSpec(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, ".copher", "spec.jsonc")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"goal":"make the file the gate asks for",` +
		`"acceptance":{"commands":["` + questGate + `"]},` +
		`"tasks":[{"subject":"write made.txt"}],` +
		`"limits":{"maxRounds":1}}`)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// questModel is a tab pointed at a project with a spec in it, with a sink attached so
// what the watchers and the loop report can be read back.
func questModel(t *testing.T) (*fullModel, chan tea.Msg) {
	t.Helper()
	m := appModel(t)
	// config.Default() resolves no project; the quest binds its session to one.
	m.app.Cfg.Root = m.app.Cfg.Workdir
	m.app.Cfg.Project = config.ProjectID(m.app.Cfg.Root)
	questSpec(t, m.app.Cfg.Workdir)
	ch := make(chan tea.Msg, 256)
	m.prog = chanSink{ch}
	return m, ch
}

// collect feeds messages to the model until one matches, and returns everything it saw.
func collect(t *testing.T, m *fullModel, ch chan tea.Msg, stop func(tea.Msg) bool) []tea.Msg {
	t.Helper()
	var seen []tea.Msg
	deadline := time.After(30 * time.Second)
	for {
		select {
		case msg := <-ch:
			seen = append(seen, msg)
			if stop(msg) {
				return seen
			}
			m.Update(msg)
		case <-deadline:
			t.Fatalf("quest fell silent; saw %d messages, last %T", len(seen), last(seen))
			return seen
		}
	}
}

func last(msgs []tea.Msg) tea.Msg {
	if len(msgs) == 0 {
		return nil
	}
	return msgs[len(msgs)-1]
}

// The trust boundary in the interface: no acceptance command runs on a machine until
// the person at it says so, and the saying happens in a panel this tab can answer.
func TestQuestAsksBeforeItRunsAnAcceptanceCommand(t *testing.T) {
	m, ch := questModel(t)
	ctx := context.Background()

	m.runCommand("/quest")
	if !m.questRun {
		t.Fatal("/quest did not take hold")
	}
	if m.sid == "" {
		t.Fatal("the quest opened no session")
	}
	act, err := m.app.Sessions.Get(ctx, m.sid)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Quest == nil {
		t.Fatal("the session on screen carries no quest binding")
	}

	seen := collect(t, m, ch, func(msg tea.Msg) bool {
		_, ok := msg.(formMsg)
		return ok
	})
	fm := seen[len(seen)-1].(formMsg)
	var opts []string
	for _, o := range fm.form.Questions[0].Options {
		opts = append(opts, o.Value)
	}
	if !strings.Contains(fm.form.Questions[0].Prompt, "判定") {
		t.Errorf("the question does not say what the commands are for: %q", fm.form.Questions[0].Prompt)
	}
	if opts[0] != questGate {
		t.Errorf("the panel offers %v, want the spec's command first", opts)
	}
	if opts[len(opts)-1] != questRefuse {
		t.Errorf("the panel has no way to refuse: %v", opts)
	}

	// Nothing has been approved yet, so the judge would not run it either.
	if got := act.CheckAcceptance(questGate); got != policy.Ask {
		t.Fatalf("before the answer the command checks as %v, want Ask", got)
	}

	if err := act.ReplyForm(fm.form.ID, map[string]any{"acceptance": []string{questGate}}); err != nil {
		t.Fatal(err)
	}

	seen = collect(t, m, ch, func(msg tea.Msg) bool {
		_, ok := msg.(questEndMsg)
		return ok
	})
	end := seen[len(seen)-1].(questEndMsg)
	if end.err != nil {
		t.Fatalf("the round failed: %v", end.err)
	}
	if end.res.Status != quest.StatusMaxRounds || end.res.Rounds != 1 {
		t.Errorf("loop ended as %q after %d rounds, want max-rounds after 1", end.res.Status, end.res.Rounds)
	}
	// A round really ran, and the ledger really got the spec's task.
	tasks, err := m.app.Store.ListTasks(ctx, end.res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Subject != "write made.txt" {
		t.Errorf("the spec's task never reached the ledger: %+v", tasks)
	}
	apps, err := m.app.Store.ListApprovals(ctx, m.app.Cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 1 || apps[0].Action != "acceptance" || apps[0].Resource != questGate {
		t.Errorf("the answer was not recorded as an approval: %+v", apps)
	}

	// The block the user is left reading: why it stopped, what the judge saw.
	var round bool
	for _, msg := range seen {
		if n, ok := msg.(noticeBlockMsg); ok && strings.Contains(n.title, "第 1/1 轮") {
			round = true
		}
	}
	if !round {
		t.Error("no notice block reported the round")
	}
	m.Update(end)
	if m.questRun {
		t.Error("the tab still thinks a quest is running after it ended")
	}
	text := tabTranscript(m)
	if !strings.Contains(text, "quest 结束") || !strings.Contains(text, questGate) {
		t.Errorf("the ending block does not say where it stopped:\n%s", text)
	}
}

// Saying no is an answer too: the loop must not buy a round on evidence it cannot
// read, and it must not quietly drop the command that was refused.
func TestQuestRefusalStartsNothing(t *testing.T) {
	m, ch := questModel(t)
	ctx := context.Background()

	m.runCommand("/quest")
	seen := collect(t, m, ch, func(msg tea.Msg) bool {
		_, ok := msg.(formMsg)
		return ok
	})
	fm := seen[len(seen)-1].(formMsg)
	act, err := m.app.Sessions.Get(ctx, fm.form.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := act.ReplyForm(fm.form.ID, map[string]any{"acceptance": []string{questRefuse}}); err != nil {
		t.Fatal(err)
	}

	seen = collect(t, m, ch, func(msg tea.Msg) bool {
		_, ok := msg.(questEndMsg)
		return ok
	})
	end := seen[len(seen)-1].(questEndMsg)
	if end.err == nil {
		t.Fatal("a refused approval let the quest run anyway")
	}
	if !strings.Contains(end.err.Error(), questGate) {
		t.Errorf("the refusal does not name what was not approved: %v", end.err)
	}
	if got := act.CheckAcceptance(questGate); got != policy.Ask {
		t.Fatalf("a refusal must leave the command unapproved, it checks as %v", got)
	}
	// No round, so no turn: the loop stopped before spending anything on a model.
	evs, err := m.app.Store.Events(ctx, fm.form.SessionID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == core.EvTurnFinished {
			t.Fatal("a quest that was refused still ran a turn")
		}
	}
	for _, msg := range seen {
		if _, ok := msg.(questEndMsg); ok {
			continue
		}
		if n, ok := msg.(noticeBlockMsg); ok && strings.Contains(n.title, "轮") {
			t.Errorf("a round was announced for a quest that never started: %q", n.title)
		}
	}

	m.Update(end)
	text := tabTranscript(m)
	if !strings.Contains(text, questGate) {
		t.Errorf("the refusal is not readable in the transcript:\n%s", text)
	}
}

// Esc is the only way out of a loop a person watched start, so it has to reach the
// goroutine that owns it — and the loop, not the tab, is what interrupts the round.
func TestEscStopsTheQuestRatherThanTheTab(t *testing.T) {
	m, _ := questModel(t)
	ctx, cancel := context.WithCancel(context.Background())
	m.questRun = true
	m.questCancel = cancel

	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	select {
	case <-ctx.Done():
	default:
		t.Fatal("Esc left the quest running")
	}
	if !strings.Contains(m.status.text, "已请求停止 quest") {
		t.Errorf("Esc said nothing about stopping: %q", m.status.text)
	}

	// With no loop to stop, the key goes to the session's run — a real one here,
	// not just a mirror that says busy. The quest model's session has no turn in
	// flight, so a mirror stuck on busy is corrected instead of being answered
	// with a fake "requested".
	m.questRun = false
	m.questCancel = nil
	m.busy = true
	m.status = statusNotice{}
	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	if m.busy {
		t.Errorf("a mirror with nothing behind it survived Esc: %q", m.status.text)
	}
	if !strings.Contains(m.status.text, "回合已经结束") {
		t.Errorf("Esc did not say the session had nothing running: %q", m.status.text)
	}
}
