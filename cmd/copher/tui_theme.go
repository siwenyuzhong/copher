package main

import (
	"context"
	"copher/internal/app"
	"copher/internal/core"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func applyTheme(a *app.App) {
	t := a.Cfg.Theme
	paint := func(c string, ss ...*lipgloss.Style) {
		for _, s := range ss {
			if themeBaseline == nil {
				themeBaseline = map[*lipgloss.Style]lipgloss.Style{}
			}
			b, ok := themeBaseline[s]
			if !ok {
				b = *s
				themeBaseline[s] = b
			}
			*s = b
			if c != "" {
				*s = s.Foreground(lipgloss.Color(c))
			}
		}
	}
	paint(t.Accent, &brandStyle, &toolStyle, &mdHeadingStyle, &mdMarkStyle, &welcomeInk,
		&taskHeadStyle, &pendingTaskStyle, &mdInkStyle, &mdStrongStyle, &mdEmphStyle,
		&mdStrikeStyle, &mdCodeBlockStyle)
	paint(t.Info, &userStyle, &aiStyle, &barStyle, &mdLinkStyle)
	paint(t.OK, &addStyle, &ctxLowStyle)
	paint(t.Warn, &busyStyle, &ctxMidStyle)
	paint(t.Error, &errStyle, &delStyle, &ctxHighStyle)
	paint(t.Muted, &dimStyle, &helpStyle, &ruleStyle, &quoteStyle, &reasonStyle, &hintBoxStyle)
	paint(t.Muted, &tabIdleStyle, &tabPlusStyle)
	// The accent doubles as the page's own foreground, and the text that arrives
	// with no colour of its own has to be given one here: by the time a frame is
	// drawn there is nothing left that knows which theme is worn.
	bodyInk = t.Accent
	conclusionEdge = lipgloss.Color("241")
	if t.Info != "" {
		conclusionEdge = lipgloss.Color(t.Info)
	}
}

// plateDark records which shade the slab took (see applyInputPlate); the
// placeholder's own grey is picked from it, and tests flip it to pin both.
var plateDark bool

// welcomeInk is the greeting under the logo: weight, no colour. The terminal draws
// its own text colour in whatever its theme uses, which is the one shade that cannot
// go unread, while the background query that used to guess between black and white
// only answers when the terminal feels like replying.
var welcomeInk = lipgloss.NewStyle().Bold(true)

// applyInputPlate swaps the composer plate between the light and dark shades.
// It must run before the textarea's styles are composed — those copy the
// style by value — and View reads the live one every frame, so a swap lands
// on the very next repaint.
func applyInputPlate(dark bool) {
	plateDark = dark
	if dark {
		inputPlateBG, inputPlateInk = inputPlateBGDark, inputPlateInkDark
	} else {
		inputPlateBG, inputPlateInk = lipgloss.Color("#D7D7D7"), lipgloss.Color("#1C1C1C")
	}
	inputPlate = inputPlate.Background(inputPlateBG).Foreground(inputPlateInk)
	applyUserPlate()
}

// applyUserPlate swaps the slab behind the user's own words between the same two
// shades as the composer plate. It follows the plate because the board is the
// same one either way: the user's words sit on the field that produced them.
func applyUserPlate() {
	if plateDark {
		userPlateBG, userPlateInk = inputPlateBGDark, inputPlateInkDark
	} else {
		userPlateBG, userPlateInk = lipgloss.Color("#D7D7D7"), lipgloss.Color("#1C1C1C")
	}
	userPlate = userPlate.Background(userPlateBG).Foreground(userPlateInk).Padding(0, 1).Bold(true)
}

// The tool chip's two ink points. Light canvases keep pure white; a dark one
// with no named theme to borrow a text colour from takes the built-in soft
// white, which sits at the brightness of a dark page's own text.
const (
	toolChipInkLight = lipgloss.Color("#FFFFFF")
	toolChipInkDark  = lipgloss.Color("#E9E9ED")
)

// toolChipInk is the live name colour; applyToolChipInk sets it. White until a
// canvas is known — see themeChipInk.
var toolChipInk = toolChipInkLight

// applyToolChipInk gives the five chips the ink the canvas asks for: white on
// paper, the theme's own text colour on a dark page. The washes are deliberately
// not touched — one set of desaturated mid-tones is worn everywhere, and the
// note above the styles is why. The styles are package values for the same
// reason the plate is: every renderer reads them, so a swap lands on the next
// repaint in every tab at once.
func applyToolChipInk(ink lipgloss.Color) {
	toolChipInk = ink
	for _, s := range []*lipgloss.Style{&toolDelegationStyle, &toolExecStyle,
		&toolWriteStyle, &toolReadStyle, &toolFlowStyle} {
		*s = s.Foreground(ink)
	}
}

// terminalDarkBackground asks the host terminal how dark its own background is,
// once. A terminal with no colour profile has nothing to ask — the light shade
// stands as the default there (tests, piped output). The answer is cached because
// a new tab opened mid-run must not re-probe: by then bubbletea owns stdin, and a
// query's reply would land in the composer instead of being read here. The probe
// itself (probeDarkBackground) consumes the whole reply before the program starts,
// where termenv's reader left the tail of an ST-terminated answer to be typed in.
var (
	bgProbeOnce sync.Once
	bgProbeDark bool
)

func terminalDarkBackground() bool {
	bgProbeOnce.Do(func() {
		if termenv.ColorProfile() == termenv.Ascii {
			return
		}
		bgProbeDark = probeDarkBackground()
	})
	return bgProbeDark
}

// applyPlaceholder gives the composer's empty-state hint a colour that stays
// legible on the input plate. The plate is a fixed grey for the terminal's
// shade — light or dark (see applyInputPlate) — so the hint's contrast is
// picked to match the shade it sits on; the host terminal's bare background
// no longer decides it. An explicit theme muted colour still wins.
func applyPlaceholder(ta *textarea.Model, muted string) {
	c := lipgloss.Color("#4B5563") // mid-dark grey, readable on the light plate
	if plateDark {
		c = lipgloss.Color("#A1A1AA") // mid-light grey, readable on the dark plate
	}
	if muted != "" {
		c = lipgloss.Color(muted)
	}
	// The plate travels with the hint: a placeholder without the background
	// would cut a hole through the row it sits on.
	ph := lipgloss.NewStyle().Foreground(c).Background(inputPlateBG)
	for _, s := range []*textarea.Style{&ta.FocusedStyle, &ta.BlurredStyle} {
		s.Placeholder = ph
	}
}

// bindNewline adds the configured newline chord to the composer while keeping the
// built-ins, so a remap can only widen what inserts a line break.
func bindNewline(ta *textarea.Model, keys map[string]string) {
	chords := []string{"alt+enter", "ctrl+j"}
	if k := strings.ToLower(strings.TrimSpace(keys["newline"])); k != "" {
		chords = append([]string{k}, chords...)
	}
	ta.KeyMap.InsertNewline.SetKeys(chords...)
}

// keyDefaults are the chords the handlers speak. A keys entry in the config
// aliases a different chord to the same action; the built-in keeps working.
var keyDefaults = map[string]tea.KeyMsg{
	"interrupt": {Type: tea.KeyEscape},
	"thinking":  {Type: tea.KeyCtrlO},
	"tasks":     {Type: tea.KeyCtrlT},
	"quit":      {Type: tea.KeyCtrlC},
	"copy":      {Type: tea.KeyCtrlS},
	"yolo":      {Type: tea.KeyShiftTab},
	"pageUp":    {Type: tea.KeyPgUp},
	"pageDown":  {Type: tea.KeyPgDown},
	"newline":   {Type: tea.KeyEnter, Alt: true},
}

// remapKey turns a configured shortcut into the key the handlers already know.
func (m *fullModel) remapKey(msg tea.KeyMsg) tea.KeyMsg {
	pressed := strings.ToLower(msg.String())
	for action, want := range m.app.Cfg.Keys {
		if strings.ToLower(strings.TrimSpace(want)) != pressed {
			continue
		}
		if canonical, ok := keyDefaults[action]; ok {
			return canonical
		}
	}
	return msg
}

// A mouse report torn across TTY read boundaries loses its escape prefix:
// bubbletea hands the rest — "64;61;27M<64;61;" and friends — to the model as
// typed runes, which is how the composer filled with coordinate soup while a
// turn ran. No human types that shape, so a burst made only of the characters
// an SGR report is built from, carrying a digit and one of its markers, is
// dropped before it reaches the field, and the field is scrubbed of any of it
// that landed there before this check existed. A tear can also cut the report
// before its closing mark, leaving a bare coordinate run ("65;46;28"): two or
// more semicolon-separated numbers with nothing else are dropped the same way.
var mouseGarbageRe = regexp.MustCompile(`(?:\x1b+)?\[?<?(?:\d+;){2,}\d+[Mm]|(?:\x1b+)?\]1[012](?:;rgb:[0-9a-fA-F/]+)?|(?:\x1b+)?\[?\d{1,4};\d{1,4}R|(?:\d+;){2,}\d+;?`)

// isMouseResidue reports the burst as one whole key: three semicolon-separated
// numbers ending in the report's mark. A colour-query reply ("11;rgb:fefe/ffff")
// and a cursor-position report ("49;1R") are the other two answers terminals
// send back to a query, and they are what the composer kept eating while a
// theme was being picked, so their classes count too — but only when no real
// word can hide in them: the burst must carry a digit and one of the report
// marks, and letters are allowed only in the exact set the replies spell.
func isMouseResidue(k tea.KeyMsg) bool {
	if k.Type != tea.KeyRunes || len(k.Runes) < 2 || k.Paste {
		return false
	}
	digit, mark, semis, plain := false, false, 0, true
	for _, r := range k.Runes {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r == ';':
			semis++
		case r == 'M' || r == 'm' || r == 'R' || r == ']' || r == '<':
			mark, plain = true, false
		case r == '[' || r == '\x1b' || r == ':' || r == '/':
			plain = false
		case r == 'r' || r == 'g' || r == 'b' || r == 'f':
			// the letters a rgb: reply spells; hex digits arrive as 0-9/a-f,
			// and a lone a-e cannot mark anything, so no real word of only
			// these classes exists at report length.
			plain = false
		case r >= 'a' && r <= 'f':
			plain = false
		default:
			return false
		}
	}
	// A coordinate run torn before its mark: digits and semicolons only.
	if digit && semis >= 2 && plain {
		return true
	}
	return digit && mark
}

// scrubComposer removes mouse-report fragments from the input field. It only
// ever deletes what it matched, and the caret — which sits after the just
// typed text in the common case — lands at the end of what is left.
func (m *fullModel) scrubComposer() {
	v := m.textarea.Value()
	if !strings.ContainsRune(v, ';') {
		return
	}
	nv := mouseGarbageRe.ReplaceAllString(v, "")
	if nv == v {
		return
	}
	m.textarea.SetValue(nv)
}

// modeChip renders the top-bar badge for a permission mode plus the hint naming
// the mode Shift+Tab leads to next.
func modeChip(mode, next string) (string, string) {
	chips := map[string]string{
		core.ModeAccept: acceptChipStyle.Render(" EDIT "),
		core.ModeBypass: yoloChipStyle.Render(" YOLO "),
		core.ModeFull:   yoloChipStyle.Render(" FULL "),
		core.ModePlan:   planChipStyle.Render(" PLAN "),
	}
	chip, ok := chips[mode]
	if !ok {
		chip = askChipStyle.Render(" ASK ")
	}
	return chip, dimStyle.Render("Shift+Tab to " + next)
}

// modeOr normalizes a stored mode: sessions written before modes existed carry an
// empty string, which means the default.
func modeOr(s string) string {
	if s == "" {
		return core.ModeDefault
	}
	return s
}

// nextMode cycles Shift+Tab from limited trust to full access, then planning last.
func nextMode(cur string) string {
	switch cur {
	case core.ModeDefault:
		return core.ModeAccept
	case core.ModeAccept:
		return core.ModeBypass
	case core.ModeBypass:
		return core.ModeFull
	case core.ModeFull:
		return core.ModePlan
	}
	return core.ModeDefault
}

// setMode writes the mode onto the session, not just onto this model: the chip in
// the top bar has to survive a restart and be readable over HTTP.
func (m *fullModel) setMode(mode string) {
	if m.sid == "" {
		// No row to write the intent onto yet: the window keeps it and
		// ensureSession hands it to the session created with the first prompt.
		// The same validation the actor would have applied — a typo'd /mode
		// must not park an unknown string in the window and leak it into the
		// created row, where no policy preset matches and the ask floor is
		// silently gone.
		if !core.ModeValid(mode) {
			m.push(errStyle.Render(fmt.Sprintf("unknown mode %q (want one of %s)", mode, strings.Join(core.Modes, ", "))))
			return
		}
		m.mode = modeOr(mode)
		m.note("权限模式：" + m.mode)
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	if err := act.SetMode(context.Background(), mode); err != nil {
		m.push(errStyle.Render("mode: " + err.Error()))
		return
	}
	m.mode = modeOr(mode)
	m.note("权限模式：" + m.mode)
	// No render(): the chip in the top bar and the notice row are both drawn by
	// View, which the event loop calls after every message. The transcript, which
	// is what render rebuilds, did not change.
}

// setPlan switches planning on or off. The actor owns the switch because the same
// decision has to hold for the CLI, the HTTP API and a session reopened after a
// restart.
func (m *fullModel) setPlan(on bool) {
	if m.sid == "" {
		if on {
			m.mode = core.ModePlan
			m.note("计划模式已开启 · 只读调研，方案完成后会请求批准执行")
		} else if m.mode == core.ModePlan {
			m.mode = core.ModeDefault
			m.note("计划模式已关闭")
		}
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	if err := act.Plan(context.Background(), on); err != nil {
		m.push(errStyle.Render("plan: " + err.Error()))
		return
	}
	meta := act.Meta()
	m.mode = modeOr(meta.Mode)
	m.agent = meta.Agent
	if on {
		m.note("计划模式已开启 · 只读调研，方案完成后会请求批准执行")
	} else {
		m.note("计划模式已关闭 · 恢复 " + m.agent)
	}
	// View draws the chip and the notice, so the transcript needs no rebuild here.
}

// fullCommands lists slash commands for the command palette and Tab completion.
// A markdown file in a commands directory adds more; see slashNames.
var fullCommands = []string{
	"/help", "/models", "/model", "/connect", "/reload", "/config", "/theme",
	"/agents", "/agent", "/sessions", "/session", "/new", "/close", "/clear", "/compact",
	"/copy", "/select", "/undo", "/redo", "/steer", "/cancel", "/plan", "/mode", "/jobs", "/quest", "/terminal", "/memory-export", "/update", "/exit",
}

var fullCmdDesc = map[string]string{
	"/help":          "show this help",
	"/models":        "pick a model (d 删除)",
	"/model":         "switch model",
	"/connect":       "add provider with API key",
	"/reload":        "reload config & providers",
	"/config":        "show config file path",
	"/theme":         "switch colour theme (dark|light|monokai|beige|pink)",
	"/agents":        "list agents",
	"/agent":         "switch agent",
	"/sessions":      "pick a conversation (d 删除)",
	"/session":       "switch conversation by id",
	"/new":           "open a new conversation in a new tab",
	"/close":         "close this tab (a running turn keeps going in the background)",
	"/clear":         "clear the screen",
	"/compact":       "summarize the older context now, freeing window space",
	"/copy":          "copy last reply (or: /copy all)",
	"/memory-export": "导出本会话的用户输入与结论为文本（/memory-export [路径]）",
	"/update":        "检查新版本并自动更新（/update check 只检查；重启后生效）",
	"/select":        "toggle native mouse text selection",
	"/undo":          "roll back the files the last answer changed (or: /undo -force)",
	"/redo":          "re-apply what /undo rolled back (or: /redo -force)",
	"/steer":         "hand this to the running turn; forced in once it goes unread too long",
	"/cancel":        "撤掉一条还在排队的消息（/cancel 列出，/cancel 2 撤销；插话已交给回合，撤不回）",
	"/plan":          "design first, execute after you approve (plan on|off)",
	"/mode":          "set the permission mode: default|acceptEdits|plan|bypassPermissions|fullAccess",
	"/jobs":          "scheduled prompts: /jobs list [all] · create <cron> <提示词> · run/pause/resume/delete <id>（list 只看本工作区，all 看全部）",
	"/quest":         "drive the whole project from a spec: /quest [spec路径] · 判定由代码跑验收命令，不是模型的自述（Esc 停）",
	"/terminal":      "run shell commands directly, bypassing the model (Esc exits)",
	"/exit":          "quit copher",
}

// slashNames lists the built-ins plus every custom command file that is not
// shadowed by a built-in of the same name.
func (m *fullModel) slashNames() []string {
	names := make([]string, len(fullCommands), len(fullCommands)+8)
	copy(names, fullCommands)
	for _, c := range m.app.Commands.List() {
		n := "/" + c.Name
		if _, builtIn := fullCmdDesc[n]; builtIn {
			continue
		}
		names = append(names, n)
	}
	return names
}

// slashDesc is the one-line help shown next to a name in the palette.
func (m *fullModel) slashDesc(name string) string {
	if d, ok := fullCmdDesc[name]; ok {
		return d
	}
	if c, ok := m.app.Commands.Get(strings.TrimPrefix(name, "/")); ok {
		return c.Description
	}
	return ""
}

// ---- bubbletea messages pushed from background goroutines ----

// streamMsg carries the in-flight activity trail of the current turn. It is
// structured rather than a pre-rendered string so the UI can wrap and quote the
// reasoning at the viewport width, and collapse it, exactly like a finished one.
//
// Every one of these messages names the session it came from (sid). A watcher
// reports the events of the session it subscribed to, and with several tabs
// streaming at once that id is what keeps an answer in the conversation that
// earned it — see tabbedModel.Update.
