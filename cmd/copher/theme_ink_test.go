package main

import (
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// A dark canvas has to spell out its own ink for every piece of text the
// transcript shows, not only for the brand. The strings a model's answer is
// made of — a bold "**18/18 断言通过**", a table's header row, the todo panel's
// "▦ Tasks 5/6" and its open steps — were bold or italic with no colour of
// their own, so they leaned on the terminal's default foreground. A terminal
// that answers an OSC 11 background request but ignores the OSC 10 foreground
// one turned the page dark and left that text black on it.
func TestThemeInkReachesEveryAnswerStyle(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	// The styles are package values, so the theme the test ends on would
	// otherwise stay painted for the rest of the package.
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })

	for _, th := range []struct{ name, ink string }{
		{"dark", "#E4E4E7"},
		{"monokai", "#F8F8F2"},
	} {
		m.setTheme(th.name)
		for name, style := range map[string]lipgloss.Style{
			"the todo header": taskHeadStyle,
			"an open step":    pendingTaskStyle,
			"bold":            mdStrongStyle,
			"italic":          mdEmphStyle,
			"struck":          mdStrikeStyle,
			"a code block":    mdCodeBlockStyle,
			"unmarked text":   mdInkStyle,
		} {
			if got := style.Render("X"); !strings.Contains(got, inkCode(th.ink)) {
				t.Fatalf("%s left %s in the terminal's default ink: %q", th.name, name, got)
			}
		}
		// Weight survives the repaint: the ink is added to the bold, not traded
		// for it. lipgloss merges the two into one sequence when both are set.
		if got := taskHeadStyle.Render("X"); !carriesBold(got) {
			t.Fatalf("%s painted the todo header out of its weight: %q", th.name, got)
		}
	}

	// On paper the terminal's own ink is already the dark one, so a light theme
	// has to leave these colourless again rather than stain them off-white.
	m.setTheme("light")
	for name, style := range map[string]lipgloss.Style{"bold": mdStrongStyle, "unmarked text": mdInkStyle} {
		if got := style.Render("X"); strings.Contains(got, "38;2;") {
			t.Fatalf("the light theme painted %s: %q", name, got)
		}
	}
}

// An answer's plain runs sit beside spans that carry their own colour — an
// inline `code`, a link — and the ink must reach the plain ones without
// brushing the coloured ones aside. Painting the whole line at once would not
// have done it: a style laid over text that already holds escapes emits its
// colour once and never brings it back after the inner reset.
func TestAnswerInkLeavesInnerColoursAlone(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })
	m.setTheme("monokai")

	ink := inkCode("#F8F8F2")
	line := mdInline("检查 18/18 `断言通过` 与 **加粗**")
	if !strings.HasPrefix(line, "\x1b[38;2;") {
		t.Fatalf("the plain run of an answer carries no ink: %q", line)
	}
	if !strings.Contains(line, ink) {
		t.Fatalf("the plain run lost the theme ink: %q", line)
	}
	// The code span keeps its own orange, the bold keeps its own ink but adds
	// weight: neither is flattened into the line's colour.
	if !strings.Contains(line, inkCode("#EA580C")) {
		t.Fatalf("the theme ink overwrote the code span's colour: %q", line)
	}
	if !carriesBold(line) {
		t.Fatalf("the theme ink overwrote the bold: %q", line)
	}
	// Splitting a line into runs must not lose the spaces between them.
	if got := ansi.Strip(line); got != "检查 18/18 断言通过 与 加粗" {
		t.Fatalf("the runs lost their spacing: %q", got)
	}

	// A table's header row is the same bold-only style the report named. The
	// frame's top border comes first, so the header is found by its text.
	rows, _ := renderMDTable([]string{"| 检查 | 命令 | 结果 |", "|---|---|---|", "| a | b | c |"}, 0, 60)
	header := ""
	for _, r := range rows {
		if strings.Contains(ansi.Strip(r), "检查") {
			header = r
			break
		}
	}
	if !strings.Contains(header, ink) {
		t.Fatalf("the table header went uncoloured: %q", header)
	}

	// The todo panel's header and its open steps.
	m.tasks = []core.Task{
		{ID: "t1", Status: core.TaskDone},
		{ID: "t2", Status: core.TaskPending},
	}
	panel := m.taskPanel()
	if !strings.Contains(panel, ink) {
		t.Fatalf("the todo panel carries no theme ink: %q", panel)
	}
}

// The plan's bar is a measurement, not a warning light: grey for the first
// third, amber past it, green only when nothing is left — and the same four
// shades under all three themes, because these styles stay out of applyTheme.
func TestTaskBarTiersAndThemeIndependence(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })

	third := taskProgressBar(33, 10)
	twoThirds := taskProgressBar(66, 10)
	full := taskProgressBar(100, 10)
	for _, c := range []struct {
		name, want string
		bar        string
	}{
		{"one third done", inkCode("#71717A"), third},
		{"two thirds done", inkCode("#D97706"), twoThirds},
		{"all done", inkCode("#16A34A"), full},
	} {
		if !strings.Contains(c.bar, c.want) {
			t.Fatalf("%s is not the shade the plan asks for: %q", c.name, c.bar)
		}
	}
	// A completed plan is green and has no amber left in it; an unfinished one
	// is never green, so the colour really does mean "nothing left".
	if strings.Contains(full, inkCode("#D97706")) {
		t.Fatalf("a finished bar still shows the working shade: %q", full)
	}
	if strings.Contains(twoThirds, inkCode("#16A34A")) {
		t.Fatalf("an open plan already shows green: %q", twoThirds)
	}
	// The gauge keeps its warning-light reading: a full window is red, and that
	// is a different function from the plan's bar.
	if !strings.Contains(progressBarWidth(90, 10), inkCode("#EF4444")) {
		t.Fatalf("the context gauge stopped turning red as it filled")
	}

	for _, name := range themeNames() {
		m.setTheme(name)
		for i, want := range []string{third, twoThirds, full} {
			if got := taskProgressBar([]int{33, 66, 100}[i], 10); got != want {
				t.Fatalf("%s repainted the plan's bar: %q, want %q", name, got, want)
			}
		}
		// The cyan the bar used to be wrapped in came from barStyle, which every
		// theme paints; the panel now has none of it.
		m.tasks = []core.Task{{ID: "t1", Status: core.TaskDone}, {ID: "t2", Status: core.TaskDone},
			{ID: "t3", Status: core.TaskDone}}
		if panel := m.taskPanel(); strings.Contains(panel, inkCode("#0891B2")) {
			t.Fatalf("%s left the plan's bar wearing the info colour: %q", name, panel)
		}
	}
}

// carriesBold reads the weight out of a rendered run. lipgloss puts bold and a
// foreground into one sequence when a style has both, so "\x1b[1m" alone is not
// what comes back.
func carriesBold(s string) bool {
	return strings.Contains(s, "\x1b[1m") || strings.Contains(s, "\x1b[1;")
}

// A whole class of what the transcript shows has no style of its own at all: a
// slash command's reply, the tail of a `! ls`, the user's own words, the composer
// echo. Those rows leaned on the terminal's default foreground, and a terminal
// that answers an OSC 11 background request but ignores the OSC 10 foreground one
// drew them black on the dark canvas a named theme had just asked for. They are
// not chased one by one: every transcript row passes through render()'s single
// wrap style, and that is where the page's ink is handed out.
func TestThemeInkReachesTheUnstyledBody(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })

	user := blocksFromMessage(&core.Message{
		Role:  core.RoleUser,
		Parts: []*core.Part{{Type: core.PartText, Text: "看看服务器磁盘"}},
	}, false, 0, 100, 0)
	shell := tailLines("total 8\ndrwxr-xr-x  3 chen  staff  96 Nov  1 12:00 demo\n-rw-r--r--  1 chen  staff   512 Nov  1 12:00 main.go", 15)

	for _, th := range []struct{ name, ink, err string }{
		{"dark", "#E4E4E7", "#EF4444"},
		{"monokai", "#F8F8F2", "#F92672"},
	} {
		m.setTheme(th.name)
		m.messages = nil
		m.push("> /sessions\n两个会话")
		m.messages = append(m.messages, user...)
		m.messages = append(m.messages, tb{body: shell})
		m.messages = append(m.messages, tb{body: errStyle.Render("磁盘 89% 满，需要我清理吗")})
		m.render()
		rows := strings.Split(m.viewport.View(), "\n")

		for _, want := range []string{"两个会话", "看看服务器磁盘", "main.go"} {
			if !rowCarries(rows, want, inkCode(th.ink)) {
				t.Fatalf("%s left %q in the terminal's own ink:\n%s", th.name, want, strings.Join(rows, "\n"))
			}
		}
		// A row that already names its colour keeps it: the page's ink fills the
		// runs that had none, it does not flatten the ones that did.
		if !rowCarries(rows, "磁盘 89% 满", inkCode(th.err)) {
			t.Fatalf("%s overwrote the error's own colour:\n%s", th.name, strings.Join(rows, "\n"))
		}
	}

	// On paper the terminal's ink is already the dark one, so an unstyled row has
	// to go back to carrying no colour at all rather than a pale off-white.
	m.setTheme("light")
	m.messages = nil
	m.push("> /sessions\n两个会话")
	rows := strings.Split(m.viewport.View(), "\n")
	for _, r := range rows {
		if strings.Contains(r, "两个会话") && strings.Contains(r, "38;2;") {
			t.Fatalf("the light theme stained the command's reply: %q", r)
		}
	}

	// A finished block is memoised with the rows it was drawn into, ink included,
	// and nothing else notices that the page underneath it changed.
	m.messages = nil
	m.push("> /sessions\n两个会话")
	m.setTheme("monokai")
	if !rowCarries(strings.Split(m.viewport.View(), "\n"), "两个会话", inkCode("#F8F8F2")) {
		t.Fatal("the remembered rows kept the previous theme's ink")
	}
}

// rowCarries finds a visible row holding both the text and the colour — a row is
// one string, so the two have to arrive together rather than somewhere on the page.
func rowCarries(rows []string, text, code string) bool {
	for _, r := range rows {
		if strings.Contains(ansi.Strip(r), text) && strings.Contains(r, code) {
			return true
		}
	}
	return false
}
