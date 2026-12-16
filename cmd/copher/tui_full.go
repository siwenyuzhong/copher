package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
	"github.com/muesli/termenv"

	"copher/internal/app"
	"copher/internal/attach"
	"copher/internal/clip"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/event"
	"copher/internal/policy"
	"copher/internal/quest"
	"copher/internal/session"
	"copher/internal/shell"
	"copher/internal/store"
	"copher/internal/undo"
	"copher/internal/update"
	"copher/internal/version"
)

// brandName is the assistant's display name in the interactive UI.
const brandName = "Copher"

var (
	// The brand mark wears no colour of its own: the terminal's text colour is the one
	// shade every theme is readable in, and asking the host how dark its background is
	// only answers when the terminal feels like replying. Weight carries the emphasis,
	// and a colour is something theme.accent decides.
	brandStyle = lipgloss.NewStyle().Bold(true)
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	helpStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	userStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	// Transcript accents are mid-tones rather than the palest shade of each hue:
	// a light-on-dark colour simply disappears on a white terminal theme.
	aiStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#0891B2")).Bold(true)
	// The tool row wore the brand's hue; with the brand uncoloured it keeps
	// weight alone. Unknown tools stay exactly that: bold, no background.
	toolStyle = lipgloss.NewStyle().Bold(true)
	// A tool row reads as: a plain asterisk in the row's own ink (no colour at
	// all), then the tool's uppercased name centred inside a chip of the same hue
	// as the ASK / EDIT / YOLO / PLAN chip but desaturated — the flat colour is
	// calm, not the neon block it. It is not washed out to a pale tint: the ink
	// needs something to sit on, and a near-white chip turns the name into a
	// smudge, which is the one thing on the row a person is looking for.
	// The wash is one set for every canvas: the mid-tones the light theme was
	// signed off with read on paper and on a dark page alike, and stepping them
	// deeper is what turned five calm chips into five heavy blocks. The ink is
	// what follows the canvas, because bold #FFFFFF is the brightest object on a
	// #121417 screen: dark and monokai name the tool in their own text colour —
	// #E4E4E7 and #F8F8F2 (themeChipInk) — so a tool row can never outshine the
	// prose it sits among, which is the glare this is about. Softening the ink
	// against a mid-tone wash costs contrast and that price is knowingly paid:
	// 2.6:1 at the loosest family (amber on dark) against white's 3.3. The guard
	// in tui_chip_theme_test.go measures the real ratios and pins the floor, so
	// the trade cannot quietly get worse, and the way back if it ever needs to —
	// a deeper wash column — is one more colour per family, not a redesign.
	// Both halves are picked for the downgrade, not just for the look on a
	// truecolour terminal. A hue-tinted ink is what came out unreadable, because
	// #1E40AF becomes a *bright* blue the moment the terminal drops to 256 or 16
	// colours, and a bright ink over a wash of its own hue is the same colour
	// twice; white and near-white go to light grey in every profile — and on a
	// 16-colour terminal the soft ink lands on 37, the quiet white, rather than
	// the 97 pure white becomes. The washes are 256-index colours rather than hex
	// for the other half of the same problem: #DBEAFE, #E0E7FF and #E2E8F0
	// collapse to one pale blue on a 256-colour terminal, and three families
	// sharing a colour is the one thing the chip exists to prevent. Indexes
	// render the same on the truecolour and 256 paths, and the five hues stay
	// five there. A 16-colour terminal is past saving: it has nine light colours
	// for the whole UI, and two families collapse together.
	// Width is per name — one cell of air on each side, capped at
	// toolChipWidthMax — because one fixed field wide enough for GET_FILE_OUTLINE
	// left every short name swimming in colour.
	toolChipWidthMax    = 18
	toolDelegationStyle = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("103")).Foreground(toolChipInk) // muted periwinkle
	toolExecStyle       = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("137")).Foreground(toolChipInk) // muted amber
	toolWriteStyle      = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("65")).Foreground(toolChipInk)  // muted green
	toolReadStyle       = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("68")).Foreground(toolChipInk)  // muted blue
	toolFlowStyle       = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("244")).Foreground(toolChipInk) // grey
	errStyle            = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
	busyStyle           = lipgloss.NewStyle().Foreground(lipgloss.Color("#D97706")).Bold(true)
	hintBoxStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	ruleStyle           = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	addStyle            = lipgloss.NewStyle().Foreground(lipgloss.Color("#16A34A"))
	delStyle            = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
	// The context gauge carries its own three tiers because the reading, not the
	// accent, is the message: calm, tightening, then full.
	ctxLowStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#16A34A"))
	ctxMidStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#D97706"))
	ctxHighStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
	reasonStyle  = lipgloss.NewStyle().Italic(true).Foreground(lipgloss.Color("245"))
	barStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("#0891B2"))
	// The todo panel: the header takes the theme's ink, the open steps take it
	// too, and none of them wears a colour the theme has not been told to give.
	// Reasoning is the italic grey block behind a │; the plan of record has to
	// read differently at a glance without going unreadable on a dark canvas.
	//
	// Both styles still keep a fixed neutral ink as their baseline. With no named
	// theme — and on the light one, which deliberately leaves the accent slot
	// empty — applyTheme resets them to that baseline, so the plan never falls
	// back to the terminal's black default. A named dark theme paints over it
	// with its own ink as before.
	taskHeadStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#A1A1AA"))
	pendingTaskStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#71717A"))
	// The plan's progress is a measurement, not a warning light, so it keeps
	// four fixed shades of its own instead of the gauge's theme-painted tiers:
	// the same three-theme-grey, amber and green whoever is looking. The track
	// is a grey that survives both a dark canvas and paper.
	taskBarLow  = lipgloss.NewStyle().Foreground(lipgloss.Color("#71717A"))
	taskBarMid  = lipgloss.NewStyle().Foreground(lipgloss.Color("#D97706"))
	taskBarFull = lipgloss.NewStyle().Foreground(lipgloss.Color("#16A34A"))
	taskBarTrk  = lipgloss.NewStyle().Foreground(lipgloss.Color("#4B5563"))
	// The plan is drawn inside a rounded box whose edges keep a fixed neutral
	// ink, out of applyTheme: the boundary has to read the same under every
	// theme, on paper and on a dark canvas alike, and clearly separate the plan
	// from the italic-grey reasoning block below it.
	taskEdgeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))

	// Chips and markers set an explicit background and white ink instead of
	// relying on the theme's default foreground: the terminal's own ink is dark
	// on a light page, which put black on the grey ASK chip.
	askChipStyle    = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#8A93A0")).Foreground(lipgloss.Color("#FFFFFF")).Padding(0, 1)
	yoloChipStyle   = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#FBBF24")).Foreground(lipgloss.Color("#FFFFFF")).Padding(0, 1)
	acceptChipStyle = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#22C55E")).Foreground(lipgloss.Color("#FFFFFF")).Padding(0, 1)
	planChipStyle   = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#3B82F6")).Foreground(lipgloss.Color("#FFFFFF")).Padding(0, 1)
	// inputPlate is the composer's text field: a grey slab with dark ink,
	// coloured by the host terminal (see plateColours). The slab's ink is
	// fixed with it — the terminal's own foreground would put white on grey
	// on the light shade. Typed text, the cursor line, the placeholder and
	// every composed row of the box (see View) carry it, so the field reads
	// as one slab.
	inputPlateBG  = lipgloss.Color("#D7D7D7")
	inputPlateInk = lipgloss.Color("#1C1C1C")
	// The same slab one notch lighter than a dark terminal's screen: a light
	// grey board over a black canvas is the one thing the eye never misses.
	inputPlateBGDark  = lipgloss.Color("#3F3F46")
	inputPlateInkDark = lipgloss.Color("#E4E4E7")
	inputPlate        = lipgloss.NewStyle().Background(inputPlateBG).Foreground(inputPlateInk)
	quoteStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	// selStyle marks the lines a mouse drag covers. Reverse video inverts to the
	// terminal's own palette, so it shows up on light and dark themes alike.
	selStyle = lipgloss.NewStyle().Reverse(true)

	// Markdown rendering for the model's answers: the syntax characters turn
	// into formatting instead of being shown literally. Weight and colour are
	// separate jobs — every one of these carries the theme's ink as well as its
	// own emphasis, because a terminal that answers an OSC 11 background request
	// but ignores the OSC 10 foreground one would otherwise paint the answer
	// black on the dark page the theme just asked for.
	mdHeadingStyle   = lipgloss.NewStyle().Bold(true)
	mdStrongStyle    = lipgloss.NewStyle().Bold(true)
	mdEmphStyle      = lipgloss.NewStyle().Italic(true)
	mdStrikeStyle    = lipgloss.NewStyle().Strikethrough(true)
	mdCodeStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#EA580C"))
	mdCodeBlockStyle = lipgloss.NewStyle()
	mdLinkStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#0891B2"))
	mdMarkStyle      = lipgloss.NewStyle().Bold(true)
	mdQuoteStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Italic(true)
	// mdInkStyle carries the transcript's own ink into the runs of an answer
	// that have no markup to colour them: a dark canvas whose foreground is
	// spelled out here never depends on the terminal honouring OSC 10.
	mdInkStyle = lipgloss.NewStyle()
	// conclusionEdge is the conclusion panel's frame: built-in grey, stepped up
	// to the palette's info colour when one is named, so the box and its
	// "copher › 结论" header wear the same ink.
	conclusionEdge = lipgloss.Color("241")

	// bodyInk is that same ink for everything the transcript draws without any
	// style at all: a slash command's reply, the tail of a shell run, the user's
	// own message, the composer's echo, the pager's blank rows. Those reach the
	// frame unstyled, so on a dark canvas a terminal that answers the OSC 11
	// background request and ignores the OSC 10 foreground one paints them black.
	// applyTheme fills it from the theme's accent; empty means "no colour", which
	// is what a light page wants — the terminal's own ink is already dark there.
	bodyInk string
)

// themeBaseline remembers the built-in look of every style applyTheme paints.
// The first call snapshots them before any override has touched the package
// values, and every later call hands those defaults back before applying the
// configured colours. That reset is what makes "an empty override keeps the
// built-in" actually true: without it, switching light → dark would leave
// the brand, the bar and the errors wearing the previous theme's ink, since
// "change nothing" over a painted style keeps the paint.
var themeBaseline map[*lipgloss.Style]lipgloss.Style

// applyTheme points the transcript palette at the configured colours. The styles
// are package values because every renderer reads them, and a colour looked up
// per frame would sit on the draw path. Empty settings keep the built-in.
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
type streamMsg struct {
	sid  string
	segs []turnSeg
}
type turnDoneMsg struct {
	errMsg string
	usage  core.Usage
	// segs is the watcher's ordered, full-fidelity activity trail. Each
	// reasoning segment keeps the complete text (no truncation) so it can be
	// collapsed later; it wins over the throttled streaming buffer so fast
	// turns (faster than the flush ticker) never lose their reply.
	segs []turnSeg
	sid  string
}
type permMsg struct {
	req core.PermissionRequest
	sid string
}

// relayPermMsg says, from the parent's watcher, that a child session is parked
// on an approval the person can answer right here. sid is the parent (the tab
// that owns this watcher), childSID the session holding the request. It cannot
// travel as a permMsg: the tab router sends permMsg to the tab showing msg.sid,
// and no tab is showing the child.
type relayPermMsg struct {
	sid       string
	childSID  string
	agent     string
	requestID string
}

// relayPermResolvedMsg says the child's wait ended — answered elsewhere, timed
// out, or cascade-rejected — so the parent re-checks before keeping the panel up.
type relayPermResolvedMsg struct {
	sid      string
	childSID string
}

// termDoneMsg reports the result of one terminal-mode command back to the
// Update thread from the goroutine that ran it. seq names the run: a
// preempted command's late completion must not touch the new run's state.
type termDoneMsg struct {
	seq   int
	cmd   string
	out   string
	code  int
	ms    int64
	trunc bool
	// note replaces the exit-code label when the run ended by our hand:
	// 已终止 (Esc) or 超时 (the shared shell timeout).
	note string
}

// termTickMsg asks for one live-output refresh of a still-running command.
// The chain stops by itself: seq stops matching as soon as the run is
// replaced or has landed.
type termTickMsg struct{ seq int }

func termTick(seq int) tea.Cmd {
	return tea.Tick(300*time.Millisecond, func(t time.Time) tea.Msg { return termTickMsg{seq: seq} })
}

// formMsg carries a question-tool form the runtime is waiting on.
type formMsg struct {
	form core.Form
	sid  string
}

// compactMsg reports context compaction state. active=true when the runtime
// started summarizing the conversation, false when the summary landed. tokens is
// how big the transcript being summarized is (0 when the runtime did not say),
// and on the completion it is the summary's own size.
// n and kept are the message counts the start event reports; occ and window are
// what the context holds afterwards and the model's window on the completion, so
// the footer gauge can be corrected on the spot instead of waiting for a request
// that may not come until the next turn.
type compactMsg struct {
	active bool
	tokens int
	n      int
	kept   int
	occ    int
	window int
	sid    string
}

// compactMsgFromEvent decodes a compaction event's payload into the message the
// UI loop takes. The event arrives as a Go map inside this process and as JSON
// after a reload, so both shapes are read. sid names the conversation being
// compacted: with several open, the progress row belongs to that tab alone.
func compactMsgFromEvent(data any, active bool, sid string) compactMsg {
	msg := compactMsg{active: active, sid: sid}
	d, _ := data.(map[string]any)
	msg.tokens, _ = d["tokens"].(int)
	if active {
		msg.n, _ = d["messages"].(int)
		msg.kept, _ = d["kept"].(int)
		return msg
	}
	msg.occ, _ = d["contextTokens"].(int)
	msg.window, _ = d["window"].(int)
	return msg
}

// noticeMsg is a system status line injected mid-turn (e.g. context compaction).
type noticeMsg struct {
	text string
	sid  string
}

// compactEndMsg closes a compaction row that is not going to hear about itself
// again: the run that owned it is over, and no summary ever landed. text is what
// the row says instead of the bar; an empty one keeps the neutral wording.
type compactEndMsg struct {
	text string
	sid  string
}

// taskMsg is one created or revised todo item. It repaints the task panel and
// touches nothing else: the transcript is not rebuilt, because the panel lives
// outside the viewport.
type taskMsg struct {
	task core.Task
	sid  string
}

// titleMsg is a conversation's title as the session now stores it. The strip
// labels tabs with it, so a title the model wrote after the first prompt has to
// reach the tab that owns the session.
type titleMsg struct {
	sid   string
	title string
}

// usageMsg is the engine's own reading of the session's usage, forwarded while a
// turn is still running. It carries the same struct the end of a turn hands
// over — accumulated spend plus the occupancy of the newest request — and it is
// a separate message because the gauge cannot wait for the answer: a long turn
// fills the window at step boundaries, and the fold that answers for it fires
// there, so a footer that only moves when the turn ends reports yesterday's
// window while the transcript says 正在压缩上下文.
type usageMsg struct {
	sid   string
	usage core.Usage
}

// sessionStatusMsg carries the session's durable status — the actor's own answer
// to "is work in flight". The tab's busy flag is a mirror of it, and the mirror
// is what Esc and the composer read, so it has to follow the session rather than
// the last turn this page happened to watch. A queued prompt picked up after the
// turn it watched ended, a quest round, a fired job or a compaction all start and
// end work without this tab's startTurn, and a mirror that misses any of them
// leaves Esc pressing a key that reaches nobody.
type sessionStatusMsg struct {
	sid  string
	busy bool
}

// taskFromEvent decodes a task.updated payload. The same event arrives as a Go
// value inside this process and as a JSON object after a reload, so it is read
// through JSON either way instead of asserting on one shape.
func taskFromEvent(data any) (core.Task, bool) {
	if data == nil {
		return core.Task{}, false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return core.Task{}, false
	}
	var payload struct {
		Task core.Task `json:"task"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Task.ID == "" {
		return core.Task{}, false
	}
	return payload.Task, true
}

// mergeTask puts one task into the cache, keeping list order.
func mergeTask(in []core.Task, t core.Task) []core.Task {
	for i, cur := range in {
		if cur.ID == t.ID {
			in[i] = t
			return in
		}
	}
	in = append(in, t)
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Position != in[j].Position {
			return in[i].Position < in[j].Position
		}
		return in[i].ID < in[j].ID
	})
	return in
}

// noticeBlockMsg is a durable notice that arrives outside a turn, such as a
// background subagent finishing minutes after the answer it was started in.
type noticeBlockMsg struct {
	level string
	title string
	body  string
	sid   string
}

// pendingMsg says the session's holding area changed: a steer was handed to the
// running turn, a prompt joined the queue behind it, or one of them was read.
// It carries nothing but the session, because the actor's own lists are the
// truth and this frame has to reread them rather than tally which promptID went
// where — a bulk injection names several at once, and getting one of them wrong
// leaves a wait on screen that already ended.
type pendingMsg struct {
	sid string
}

// observedMsg says a turn running in another process wrote new progress. This page
// is watching, not running, so the transcript is rebuilt from the actor's snapshot
// rather than appended to a live trail. It is throttled at the source.
type observedMsg struct {
	sid string
}

// questEndMsg is the outer loop's own report: it stopped, and this is what the judge
// said when it did. The tab needs it because a quest is not a turn — the interface is
// free the whole time it runs, so nothing else would tell the user where it ended.
type questEndMsg struct {
	res *quest.Result
	err error
	sid string
}

// watchIdle keeps a subscription alive between turns. Notices carrying a body, todo
// updates, the compaction progress and anything the runtime is waiting on are
// forwarded; the rest belongs to the turn watcher, which has the full timeline.
// Without this the result of a background subagent would be emitted into an empty bus
// the moment the turn ended, a task revised outside a turn would leave a stale panel,
// and a /compact on an idle session would run with nothing on screen to show it.
func watchIdle(prog msgSink, act *session.Actor, sub *event.Sub) {
	defer act.Unsubscribe(sub)
	sid := act.ID()
	lastObserved := time.Time{}
	for ev := range sub.C {
		// Anything the runtime is blocked on has to reach the screen from here too:
		// a turn this page did not start — a quest round, a fired job — never arms the
		// turn watcher, so an approval or a question it raises would sit unanswered
		// until the runtime gave up on it.
		switch ev.Type {
		case core.EvPermissionRequested:
			if req, ok := ev.Data.(core.PermissionRequest); ok {
				prog.Send(permMsg{req: req, sid: sid})
			}
		case core.EvFormCreated:
			switch f := ev.Data.(type) {
			case *core.Form:
				if f != nil {
					prog.Send(formMsg{form: *f, sid: sid})
				}
			case core.Form:
				prog.Send(formMsg{form: f, sid: sid})
			}
		case core.EvInboxSteered, core.EvInboxEnqueued, core.EvInboxConsumed, core.EvInboxInjected, core.EvSteerForced:
			// The waiting area. A steer lives in neither the transcript nor the
			// queue the user can see: it is handed to the turn already running and
			// sits in the actor until the next step boundary reads it, so without
			// this the interjection leaves no trace at all until the answer comes.
			prog.Send(pendingMsg{sid: sid})
			if ev.Type == core.EvSteerForced {
				// Being cut short for a message is the news a person is waiting
				// for, and the panel above the input says it only for as long as
				// the wait lasts.
				prog.Send(noticeMsg{text: "⟶ " + steerForcedNote(ev.Data), sid: sid})
			}
		}
		if ev.Type == core.EvTaskUpdated {
			if t, ok := taskFromEvent(ev.Data); ok {
				prog.Send(taskMsg{task: t, sid: sid})
			}
			continue
		}
		if ev.Type == core.EvSessionUpdated {
			// The title is what a tab is named in the strip, and it lands a
			// moment after the first prompt: the run that made it may already be
			// a conversation the user is not looking at.
			if t := titleFromEvent(ev.Data); t != "" {
				prog.Send(titleMsg{sid: sid, title: t})
			}
			// The same payload carries the usage, which is what the context gauge
			// and the spend are read from: a session worked on from another tab, a
			// quest round or a fired job moves its window without this page ever
			// starting the turn.
			if u, ok := usageFromEvent(ev.Data); ok {
				prog.Send(usageMsg{usage: u, sid: sid})
			}
			// And the status, which is the only report of work this page did not
			// start. A busy tab refuses to send a plain prompt and turns the next
			// Enter into a steer; one that thinks it is idle starts a turn nobody
			// can see. Both answers have to come from the session, not from the
			// turn watcher that may not exist.
			if st, ok := statusFromEvent(ev.Data); ok {
				prog.Send(sessionStatusMsg{sid: sid, busy: st == core.StatusRunning || st == core.StatusWaiting})
			}
			continue
		}
		if ev.Type == core.EvMessageUpdated {
			// A turn running in another process checkpoints its progress to the
			// durable log about once a second; the observer relays it here. Refresh
			// the watching page, but no faster than the rebuild is worth.
			if act.Observing() && time.Since(lastObserved) >= 1200*time.Millisecond {
				lastObserved = time.Now()
				prog.Send(observedMsg{sid: sid})
			}
			continue
		}
		if ev.Type == core.EvCompactionStarted || ev.Type == core.EvCompactionCompleted {
			prog.Send(compactMsgFromEvent(ev.Data, ev.Type == core.EvCompactionStarted, sid))
			continue
		}
		// A run that ends without a summary still has to stop the progress row it
		// left behind — which is what happens to a /compact whose summarizer
		// fails, since no completion event is ever emitted for it. Both branches
		// say only that the compaction did not land: the error itself belongs to
		// whichever watcher owns the turn that failed, if there is one.
		if ev.Type == core.EvTurnFailed {
			prog.Send(compactEndMsg{text: "上下文压缩未完成", sid: sid})
			continue
		}
		if ev.Type == core.EvSessionIdle {
			prog.Send(compactEndMsg{sid: sid})
			continue
		}
		if ev.Type != core.EvNotice {
			continue
		}
		d, _ := ev.Data.(map[string]any)
		body, _ := d["body"].(string)
		if body == "" {
			continue
		}
		title, _ := d["title"].(string)
		if title == "" {
			title, _ = d["message"].(string)
		}
		level, _ := d["level"].(string)
		prog.Send(noticeBlockMsg{level: level, title: title, body: body, sid: sid})
	}
}

// titleFromEvent reads a session.updated payload's title. The event arrives as a
// Go struct inside this process and as JSON after a reload, so both shapes work.
func titleFromEvent(data any) string {
	raw, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	var payload struct {
		Title string `json:"title"`
		ID    string `json:"id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Title)
}

// usageFromEvent decodes the usage a session.updated payload carries — the same
// struct the end of a turn hands over. It arrives as a Go value inside this
// process and as JSON after a reload, so it is read through JSON either way, and
// an all-zero usage is refused: a payload with nothing spent has nothing to
// correct, and the gauge would rather keep the reading it has.
func usageFromEvent(data any) (core.Usage, bool) {
	if data == nil {
		return core.Usage{}, false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return core.Usage{}, false
	}
	var payload struct {
		Usage core.Usage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return core.Usage{}, false
	}
	u := payload.Usage
	return u, u.Input+u.Output+u.ContextTokens > 0
}

// statusFromEvent reads the status a session.updated payload carries. Like the
// title and the usage beside it, the payload arrives as a Go value inside this
// process and as JSON after a reload, so both shapes are read through JSON.
func statusFromEvent(data any) (string, bool) {
	if data == nil {
		return "", false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", false
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Status == "" {
		return "", false
	}
	return payload.Status, true
}

// steerForcedNote says how long an interjection went unread before the turn was
// cut to read it. Like every payload that reaches an interface it arrives as a
// Go value inside this process and as JSON after a reload, so both are read.
func steerForcedNote(data any) string {
	raw, err := json.Marshal(data)
	if err != nil {
		return "插话已强制采纳"
	}
	var payload struct {
		WaitedMS int64 `json:"waitedMS"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.WaitedMS <= 0 {
		return "插话已强制采纳"
	}
	waited := time.Duration(payload.WaitedMS) * time.Millisecond
	return fmt.Sprintf("插话已强制采纳（等了 %s）", waited.Round(time.Second))
}

// watchSession (re)attaches the idle watcher to the session on screen.
func (m *fullModel) watchSession() {
	if m.idleSub != nil {
		m.idleAct.Unsubscribe(m.idleSub)
		m.idleSub, m.idleAct = nil, nil
	}
	if m.prog == nil {
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	// A tab opened mid-run subscribes from the head of the bus and would hear
	// nothing until the run ended. The session record is where the run already
	// says it is running, so the mirror starts from it instead of from idle.
	meta := act.Meta()
	m.title = meta.Title
	m.busy = meta.Status == core.StatusRunning || meta.Status == core.StatusWaiting
	if m.busy && m.turnStart.IsZero() {
		m.turnStart = time.Now()
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		return
	}
	m.idleSub, m.idleAct = sub, act
	go watchIdle(m.prog, act, sub)
}

// tickMsg drives the busy-state spinner in the hint line.
type tickMsg time.Time

func spinTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// dragScrollMsg keeps pulling the transcript while a drag is held on the edge of
// its window. A pointer pressed against the terminal's own border stops sending
// motion events, so without this the rows past the edge stayed out of reach.
type dragScrollMsg time.Time

func dragScrollTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return dragScrollMsg(t) })
}

// tb is one block of the visible transcript. Most blocks store their final,
// already-styled body text verbatim; reasoning blocks store the raw thinking
// so they can be collapsed (open=false) or expanded on demand.
type tb struct {
	body     string
	isReason bool
	open     bool
	meta     string // reasoning duration label, e.g. "for 12s"
	live     bool   // reasoning that has not finished yet
	// head replaces the label a collapsed block is opened under. Reasoning leaves
	// it empty and reads "✻ Thought"; a compaction summary says what it folded,
	// because the one thing a reader must not have to guess is whether the history
	// above them is missing or was rolled up on purpose.
	head string
}

// ephemeralBlock is a transcript line that is drawn for a while and then taken
// back. A @watch-task report states one instant; once it has been read it is
// worth nothing and is still costing rows of the running task's content.
type ephemeralBlock struct {
	body string
	at   time.Time
}

// turnSeg is one ordered segment of a completed assistant turn, carrying the
// full text so reasoning survives the end of a turn.
type turnSeg struct {
	kind string // "reason" | "text" | "tool"
	text string // raw for reason/text; pre-styled line for tool
	meta string // display metadata, e.g. "for 12s" on reasoning segments
	// state is the tool state, and only ever set for a tool segment. The heart-
	// beat row needs it to count what is running against what is waiting: the
	// styled text has already lost the difference.
	state string
}

// lineRange maps a stretch of rendered viewport lines back to a transcript
// block, so a mouse click can find the reasoning block under the pointer.
type lineRange struct {
	start, end int // inclusive viewport content line indices
	isReason   bool
	idx        int // index into m.messages, or a sentinel below
	// reason is which thought of the in-flight trail this range is, so a click
	// lands on the one under the pointer instead of on every thought of the turn.
	// Only an idx of liveReasonIdx reads it; -1 everywhere else.
	reason int
}

// Sentinels for lineRange.idx: a reasoning block belongs to the in-flight trail
// rather than to m.messages, any other block of the trail is not toggleable.
const (
	liveReasonIdx = -2
	liveBlockIdx  = -3
	// notLiveReason is the reason ordinal of every range that is not one of the
	// in-flight trail's thoughts.
	notLiveReason = -1
)

// ---- /connect wizard ----

type connectWizard struct {
	step    int
	id      string
	baseURL string
	apiKey  string
	modelID string
	effort  string
}

func (w *connectWizard) question() string {
	switch w.step {
	case 0:
		return "Provider id (e.g. qwen, deepseek, ollama):"
	case 1:
		return "OpenAI-compatible base URL (e.g. https://dashscope.aliyuncs.com/compatible-mode/v1):"
	case 2:
		return "API key (leave empty for local servers like Ollama):"
	case 3:
		return "Model id (e.g. qwen-plus):"
	case 4:
		return "Thinking effort off/minimal/low/medium/high (empty = model default):"
	}
	return ""
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

// msgSink is where a watcher's messages go. In the running program that is the
// bubbletea program itself; a test hands its own sink and then feeds the model
// what arrives, one message at a time, on a single goroutine — which is what
// makes the routing between tabs something a test can actually pin down.
type msgSink interface {
	Send(tea.Msg)
}

// fullModel is one conversation's whole interface state: the transcript on
// screen, the composer, the todo panel, the context gauge, and the watchers that
// feed them. A tab owns one of these and shares nothing but the app and the
// program with its neighbours, so a turn running in one conversation cannot
// paint itself into another one or spend another one's context.
type fullModel struct {
	app      *app.App
	prog     msgSink
	cfgDir   string
	dbPath   string
	logLevel string
	sid      string
	agent    string
	model    string

	// tabs is the strip this conversation sits in, and tid the number this tab's
	// own scheduled commands come back tagged with. A model driven directly —
	// the tests, or anything without a strip — has neither.
	tabs *tabbedModel
	tid  int
	// parked says this tab is not the one on screen. Its state still takes every
	// event, because switching back has to show where the run really got to, but
	// the frame it would have painted is not worth wrapping while nobody is
	// looking at it; needsRender is what the strip replays on arrival.
	parked      bool
	needsRender bool
	// title is the conversation's name as the session last reported it, which is
	// what the strip labels the cell with. It is refreshed by titleMsg, the same
	// event that renames the row in /sessions.
	title string

	// idleSub keeps the session bus open between turns so background work can
	// still report in. idleAct is the actor it belongs to.
	idleSub *event.Sub
	idleAct *session.Actor

	// viewport is the transcript window: the rows render() produced, scrolled to
	// the place the user left it.
	viewport pager

	// compText, compWidth and compRows memoise the composer's height: the value and
	// the width are the only things that decide it, and a frame that changed neither
	// must not wrap the message again.
	compText  string
	compWidth int
	compRows  int
	textarea  textarea.Model

	width  int
	height int
	ready  bool

	messages []tb
	// watchTail holds the @watch-task reports. They draw under the in-flight
	// trail like everything else sent into a running turn, but they expire
	// instead of becoming history: the report answers a question about one
	// instant, and the rows it borrows belong to the task still running.
	watchTail []ephemeralBlock
	// attachments are the files handed to the next prompt. They live on the model
	// rather than in the text area because a picture has no textual form, and they
	// are cleared the moment a turn accepts them.
	attachments []core.Attachment
	// tasks is the session todo list as last reported by task.updated. The panel
	// draws from this cache only: reading the store on every frame would put a
	// query inside the render path.
	tasks []core.Task
	// pendSteers and pendQueue are the prompts this session is holding: the
	// interjections already handed to the running turn, waiting for the next step
	// boundary to read them, and the prompts queued behind that turn. They cache
	// the actor's own lists — refreshed when an inbox event says they moved, not
	// read inside the frame — and they are deliberately kept out of the
	// transcript: those blocks are rebuilt from persisted messages when a session
	// is switched or a quest round ends, and a wait that lived only there would
	// disappear long before it was over.
	pendSteers []core.Prompt
	pendQueue  []core.Prompt
	// taskPanelOpen is the ctrl+t toggle: the panel shows a five-row window by
	// default and the whole list while expanded.
	taskPanelOpen bool
	// taskScroll is the wheel position inside the panel's window: a plan longer
	// than five rows stays readable row by row instead of cut off at the cap.
	// taskScrollable, panelTop and panelRows say where the last frame drew the
	// panel, so a wheel landing on the list is not mistaken for one landing on
	// the transcript behind it.
	taskScroll     int
	taskScrollable bool
	panelTop       int
	panelRows      int
	// liveTrail is the in-flight activity trail of the current turn. Its thoughts
	// fold per block: liveDefault is what a thought the pointer has not touched
	// draws as, liveOpens records the ones it has, keyed by thought order.
	liveTrail   []turnSeg
	liveDefault bool
	liveOpens   map[int]bool
	busy        bool
	usage       core.Usage
	// pendingPerm is a permission request shown as the bottom modal panel;
	// form is a question tool's form being answered — the turn waits on either.
	pendingPerm *core.PermissionRequest
	permSel     int
	// permBacklog holds the requests that arrived while the slot was occupied.
	// Overwriting the slot would drop one person's decision without a trace;
	// the panel takes them one at a time, in arrival order.
	permBacklog []core.PermissionRequest
	// permAgents remembers which child each relayed request came from, for the
	// panel's title line; answers route by the request's own SessionID.
	permAgents map[string]string
	form       *formState
	wizard     *connectWizard
	// questRun owns the outer loop this tab started with /quest. It runs in a
	// goroutine that outlives the command, so stopping it needs the cancel func
	// rather than anything on the turn: Esc ends the loop between rounds, and the
	// loop interrupts whatever round is in flight.
	questRun    bool
	questCancel context.CancelFunc

	// Terminal mode: /terminal hands the composer to the raw shell. Enter runs
	// the line as a command with no model and no approval; Esc (or /terminal
	// again) leaves. termCwd is where the next command starts — cd is applied
	// model-side because the one-shot shell exits after every line.
	termMode   bool
	termCwd    string
	termRun    bool
	termCmd    *exec.Cmd
	termCancel context.CancelFunc
	// A running command streams into termOut, and the live transcript block
	// at termBlock shows its tail every tick. termSeq numbers the runs so the
	// late completion of a preempted command is discarded.
	termSeq   int
	termOut   *capWriter
	termBlock int
	termLabel string
	termStart time.Time

	// expandReason drives the collapsed/expanded state of reasoning blocks.
	// New reasoning blocks inherit the current setting, and so does every block
	// the pointer has not put its own choice on.
	expandReason bool
	// stickBottom auto-scrolls the viewport to the newest content. It is
	// cleared when the user scrolls up so history stays readable while a
	// turn keeps streaming.
	stickBottom bool

	// busy-turn animation: spinIdx advances the braille spinner while a turn
	// runs, turnStart anchors the elapsed counter in the footer's working marker.
	spinIdx   int
	turnStart time.Time
	// lastReply is the newest assistant answer in plain text, for /copy.
	lastReply string
	// mouseOn tracks the mouse reporting mode: on means cell motion, so drags
	// reach the app and it can highlight and copy; off means /select handed the
	// drags to the terminal while button and wheel events still come to us.
	mouseOn bool
	// copyHint is a transient status message shown in the hint line.
	copyHint string
	copyAt   time.Time
	// status is a transient one-line notice shown in the hint row. Short system
	// messages (mode toggles, command feedback) go there instead of into the
	// transcript, so they never pile up between the model's turns.
	status statusNotice
	// statusArmed says an expiry repaint is already scheduled. Only one is ever in
	// flight; see armStatusTick for what happens when every message arms another.
	statusArmed bool
	// watchArmed is the same single-flight guard for the report expiry frame.
	watchArmed bool

	// ranges and plainLines describe the rendered viewport content: index i of
	// plainLines is viewport content line i (ANSI-free, so it can be copied),
	// and ranges says which transcript block each line belongs to.
	ranges     []lineRange
	plainLines []string
	// blockMemo keeps each transcript block's wrapped lines and their plain text at
	// the width they were made for. render runs on every stream chunk and every
	// selection drag, and re-wrapping a long history is dominated by ANSI width
	// measurement, so a block that has not changed is never wrapped again.
	blockMemo []blockMemo
	// liveMemo is the same idea for the in-flight trail: wrapped rows kept by
	// block position, so a spinner frame re-wraps only what actually moved.
	liveMemo []liveMemoEntry
	// A session's transcript is a window over its history, not a copy of it.
	// histMsgs is the persisted messages as they were at the last load, histDurs
	// their turn durations, and histOld the number of them, counted from the
	// front, that have not been turned into blocks yet — so scrolling up to the
	// top of the page is what reaches back for more. A long session used to be cut
	// to its last 120 blocks instead, silently, and the reader who paged to the
	// top of one had no way to tell their own history from a deleted one. See
	// histPageSize and loadOlder.
	histMsgs   []*core.Message
	histDurs   map[string]time.Duration
	histConcl  map[string]conclusionInfo
	histOld    int
	histMarker int // index in messages of the "older exists" row, or -1
	// vpTop is the screen row the viewport starts on, set by View; selStart and
	// selEnd track a left-button drag's two rows inside it, selX and selEndX the
	// columns the button went down and came up on.
	vpTop     int
	selStart  int
	selEnd    int
	selX      int
	selEndX   int
	selActive bool
	// selHold keeps a finished drag's highlight on screen after the release.
	// Clearing it with the copy left only "已复制 N 行" in the hint row, so the
	// rows the clipboard took were invisible the moment they were taken. The
	// range now stays inverted until the next press or keystroke.
	selHold bool
	// dragY is the screen row of a transcript drag's last motion. Held on the
	// window's edge it keeps the scroll going on the tick, because a pointer
	// pressed against the edge of the terminal stops reporting movement.
	dragY int
	// A click probe remembers where a /select-mode press landed: the terminal
	// owns drags there, but press and release still reach us, so a stationary
	// pair is a click and keeps the thinking block clickable.
	clickProbe bool
	clickX     int
	clickY     int

	// Dialog (overlay) interaction. The overlay is not part of the transcript
	// viewport, so drag-copy could never reach it: ovPlain holds the overlay's
	// current content lines with styling stripped, ovMap says which of them is a
	// selectable list row (-1 for decoration), and ovTop is the screen row the
	// first content line sits on. selOv marks a drag started inside the overlay.
	ovPlain []string
	ovMap   []int
	ovTop   int
	selOv   bool

	// The composer plate is not part of the transcript either, and a drag under
	// the viewport used to fall through with nothing selectable: taPlain holds
	// the field's rows with the styling stripped and composerFieldTop the screen
	// row the first of them lands on, both set by View. selComposer marks a drag
	// started there; selStart/selEnd then number the field's rows.
	composerFieldTop int
	taPlain          []string
	selComposer      bool

	// compaction state: compacting drives the animated progress row, compactStart
	// anchors the simulated percentage and compactEst is how long that run was
	// expected to take. n and kept are what the run folds up, and compactBlock is
	// the transcript row the progress is drawn into — -1 when no row is live, the
	// same sentinel the terminal block uses.
	compacting   bool
	compactStart time.Time
	compactEst   time.Duration
	compactN     int
	compactKept  int
	compactBlock int
	// autoCompactAt is the occupancy the idle auto-compaction last fired on, so
	// a fold that could not open the window is not retried every frame.
	autoCompactAt int

	// permission mode, mirrored from the session: default asks, acceptEdits trusts
	// file writes, plan refuses them, bypass answers tool permissions, and fullAccess
	// answers every gate. It lives on the session so every client sees the same thing.
	mode string

	// git change stats shown in the footer (+added -deleted vs HEAD)
	gitAdd  int
	gitDel  int
	gitRepo bool

	// Session-level file tally for the hint row: distinct paths this session's
	// tool calls have read, edited, or deleted. Rebuilt from the durable
	// messages, never incremented by hand.
	fileReadSet map[string]struct{}
	fileEditSet map[string]struct{}
	fileDelSet  map[string]struct{}

	// Session-level line-change tally for the hint row, in the git idiom: lines
	// added and deleted by the session's write, edit, multi_edit and delete
	// calls. Estimated from the calls' own old/new text, so it moves as the
	// turn does rather than only when git is consulted.
	fileAdd int
	fileDel int

	// updating guards /update against a second run while the first is still
	// downloading; two concurrent replaces of one binary would race.
	updating bool

	// pendingUpdate is the manifest a check found waiting for the person's
	// yes. A download replaces the binary the whole app runs from, so it is
	// asked for the same way a tool asks permission: the panel owns the
	// keyboard until y or Esc answers it, and the download only starts after.
	pendingUpdate *update.Check
	// updateAccept is which answer the update panel's cursor sits on; Enter
	// takes it, y and n jump straight to theirs. A yes is the default the
	// cursor starts on — the command was typed to update.
	updateAccept bool

	// command palette
	paletteVisible   bool
	paletteDismissed bool
	paletteSel       int
	paletteItems     []paletteItem
	paletteLast      string
	// palClickRow/palClickAt remember the last palette row a stationary click
	// landed on and when. A second click on that same row inside the double-click
	// window confirms it, the way Enter does; the first click only aims.
	palClickRow int
	palClickAt  time.Time

	// generic picker overlay (/models, /session)
	picker *picker

	// pendingCmd is set by runCommand for actions that need a tea.Cmd back in
	// the event loop (e.g. /select toggling mouse reporting).
	pendingCmd tea.Cmd
}

type paletteItem struct {
	cmd  string
	desc string
}

type pickerItem struct {
	value string
	label string
	desc  string
	// free marks a model the provider charges nothing for; the picker paints
	// a green Free tag at the row's end. Config-side it is `"free": true`.
	free bool
	// current marks the model or conversation the picker is already on. The
	// picker paints its name in the accent and hangs a coloured tag at the
	// row's end, so the entry in use stands apart from its neighbours before
	// the highlight moves.
	current bool
}

type picker struct {
	kind  string // "model" | "session" | "theme"
	all   []pickerItem
	items []pickerItem
	sel   int
	// pendingDel is a picker's half-armed delete: d sets it, y on the
	// confirmation line runs the deletion, and any other keystroke — or
	// any move of the highlight — cancels it. A destructive key that stays
	// armed across a scroll would delete the wrong row.
	pendingDel bool
}

// inputPlaceholder is the empty-input hint inside the composer box.
const inputPlaceholder = `Ask anything... "Analyze project code"`

// formState walks through one question-tool form, a question at a time.
// qi is the current question, sel the highlighted option (one past the last
// option is the "type your own" row), chosen the toggled options of a multiple
// question and answers everything collected so far.
type formState struct {
	form    core.Form
	qi      int
	sel     int
	chosen  []string
	answers map[string]any
	typing  bool
}

func (s *formState) q() (core.FormQuestion, bool) {
	if s.qi >= len(s.form.Questions) {
		return core.FormQuestion{}, false
	}
	return s.form.Questions[s.qi], true
}

// rows is the option list plus the free-text row a single-choice question gets.
func (s *formState) rows(q core.FormQuestion) int {
	if len(q.Options) == 0 || q.Multiple {
		return len(q.Options)
	}
	return len(q.Options) + 1
}

func (s *formState) move(d int) {
	q, ok := s.q()
	if !ok {
		return
	}
	if n := s.rows(q); n > 0 {
		s.sel = (s.sel + d + n) % n
	}
}

// toggle picks or unpicks the highlighted option of a multiple question.
func (s *formState) toggle() bool {
	q, ok := s.q()
	if !ok || !q.Multiple || s.sel >= len(q.Options) {
		return false
	}
	v := q.Options[s.sel].Value
	for i, c := range s.chosen {
		if c == v {
			s.chosen = append(s.chosen[:i], s.chosen[i+1:]...)
			return true
		}
	}
	s.chosen = append(s.chosen, v)
	return true
}

// submit records the answer for the current question. It reports whether the
// key was consumed; a free-text question with nothing typed keeps waiting.
func (s *formState) submit(typed string) bool {
	q, ok := s.q()
	if !ok {
		return false
	}
	v := strings.TrimSpace(typed)
	switch {
	case len(q.Options) == 0:
		if v == "" {
			return false
		}
		s.setAnswer(q, splitList(v, q.Multiple))
	case q.Multiple:
		if len(s.chosen) == 0 {
			return true
		}
		s.setAnswer(q, append([]string(nil), s.chosen...))
	case s.sel == len(q.Options):
		if !s.typing {
			s.typing = true
			return true
		}
		if v == "" {
			return true
		}
		s.typing = false
		s.setAnswer(q, v)
	default:
		s.setAnswer(q, q.Options[s.sel].Value)
	}
	s.qi++
	s.sel, s.chosen, s.typing = 0, nil, false
	return true
}

func (s *formState) setAnswer(q core.FormQuestion, v any) {
	if q.ID == "" {
		q.ID = fmt.Sprintf("q%d", s.qi+1)
	}
	s.answers[q.ID] = v
}

func (s *formState) done() bool { return s.qi >= len(s.form.Questions) }

func splitList(v string, multiple bool) any {
	if !multiple {
		return v
	}
	parts := strings.Split(v, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func answerText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []string:
		return strings.Join(t, ", ")
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// advanceForm replies to the runtime once every question has an answer.
func (m *fullModel) advanceForm() {
	f := m.form
	if f == nil || !f.done() {
		return
	}
	m.form = nil
	var lines []string
	for _, q := range f.form.Questions {
		lines = append(lines, q.Prompt+" → "+answerText(f.answers[q.ID]))
	}
	if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
		_ = act.ReplyForm(f.form.ID, f.answers)
	}
	m.push(dimStyle.Render("⚙ answered\n") + strings.Join(lines, "\n"))
}

// cancelForm tells the runtime the user is not answering.
func (m *fullModel) cancelForm() {
	f := m.form
	m.form = nil
	m.textarea.Reset()
	if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
		_ = act.ReplyForm(f.form.ID, map[string]any{"cancelled": true})
	}
	m.push(dimStyle.Render("⚙ question cancelled"))
}

// permDecisions maps the panel's three rows to their answers, top to bottom.
var permDecisions = [3]core.Decision{core.DecisionOnce, core.DecisionAlways, core.DecisionReject}

var permDecisionLabels = [3]string{"允许一次", "总是允许", "已拒绝"}

// replyPerm answers the pending request. The request itself only lived in the
// modal panel; the outcome is what earns a line in the transcript, so the
// scrollback records decisions rather than prompts.
// raiseOrQueuePerm puts a request in the panel slot, or queues it if the slot
// already holds a different one. Both the session's own permMsg and a child's
// relayed request come through here, so neither can silently replace the other.
func (m *fullModel) raiseOrQueuePerm(req core.PermissionRequest, agent string) {
	if agent != "" {
		if m.permAgents == nil {
			m.permAgents = map[string]string{}
		}
		m.permAgents[req.ID] = agent
	}
	if m.pendingPerm != nil {
		if m.pendingPerm.ID == req.ID {
			return
		}
		for _, r := range m.permBacklog {
			if r.ID == req.ID {
				return
			}
		}
		m.permBacklog = append(m.permBacklog, req)
		return
	}
	r := req
	m.pendingPerm = &r
	m.permSel = 0
}

// promotePerm answers the next queued request once the slot is free.
func (m *fullModel) promotePerm() {
	if m.pendingPerm != nil || len(m.permBacklog) == 0 {
		return
	}
	r := m.permBacklog[0]
	m.permBacklog = m.permBacklog[1:]
	m.pendingPerm = &r
	m.permSel = 0
}

// clearPerm drops every trace of the panel and its queue: the turn is over, so
// nothing is waiting on these any more — an Esc-ended turn leaves no replied
// event behind, and a stale slot would eat the next turn's first frame.
func (m *fullModel) clearPerm() {
	m.pendingPerm = nil
	m.permSel = 0
	m.permBacklog = nil
	m.permAgents = nil
}

func (m *fullModel) replyPerm(d core.Decision) {
	req := m.pendingPerm
	if req == nil {
		return
	}
	m.pendingPerm = nil
	delete(m.permAgents, req.ID)
	// The answer goes to the session that asked, which for a relayed child
	// request is the child — not the tab this panel sits in.
	target := req.SessionID
	if target == "" {
		target = m.sid
	}
	if act, err := m.app.Sessions.Get(context.Background(), target); err == nil {
		if err := act.ReplyPermission(req.ID, d); err != nil {
			m.push(dimStyle.Render("⚙ 该请求已过期"))
		}
	} else {
		m.push(dimStyle.Render("⚙ 该请求已过期"))
	}
	res := strings.Join(req.Resources, " ")
	if len(res) > 60 {
		res = res[:60] + "…"
	}
	label := "已拒绝"
	style := errStyle
	switch d {
	case core.DecisionOnce:
		label, style = permDecisionLabels[0], addStyle
	case core.DecisionAlways:
		label, style = permDecisionLabels[1], addStyle
	}
	head := "⚙ 权限 "
	if target != m.sid {
		head = "⚙ 子会话权限 "
	}
	m.push(dimStyle.Render(head+label+" → ") + style.Render(req.Action+" ") + res)
	m.promotePerm()
	m.render()
}

// permView renders the pending permission request as a modal panel between the
// transcript and the composer: the action, its resources and a three-row
// choice. Clicking a row only aims; Enter (or the shortcuts) still confirms,
// matching the question form.
func (m *fullModel) permView() string {
	req := m.pendingPerm
	if req == nil {
		return ""
	}
	w := min(m.width-4, 80)
	selRow := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	var rows, plain []string
	var rowMap []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, max(1, w-4), "")
		row = m.selOvRow(len(plain), row)
		rows = append(rows, row)
		plain = append(plain, ansi.Strip(row))
		rowMap = append(rowMap, idx)
	}
	head := "需要你的确认"
	if req.SessionID != "" && req.SessionID != m.sid {
		// Whose question this is has to be on the panel itself: answering here
		// decides for the child, and the person should know whose gate they open.
		agent := m.permAgents[req.ID]
		if agent == "" {
			agent = "子智能体"
		} else {
			agent = "子智能体 " + agent
		}
		head = "来自" + agent + " 的审批"
	}
	push("  "+errStyle.Render(head)+"  "+dimStyle.Render(req.Action), -1)
	for _, l := range wrapRows(strings.Join(req.Resources, " "), max(20, w-8)) {
		push("  "+l, -1)
	}
	push("", -1)
	labels := [3]string{"允许一次  (y)", "总是允许  (a)", "拒绝  (n)"}
	for i, o := range labels {
		if i == m.permSel {
			push(selRow.Render("▶ "+o), i)
		} else {
			push("   "+o, i)
		}
	}
	m.ovPlain, m.ovMap = plain, rowMap
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("212")).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(rows, "\n"))
}

// ---- terminal mode ----

// termPlaceholder replaces the composer hint while /terminal mode is on, so
// the input box itself says that Enter hands the line to the shell.
const termPlaceholder = "终端模式：输入 shell 命令回车执行 · Esc 退出"

// capWriter keeps the first mebibyte of a command's output and flags that more
// arrived. A stray `find /` must not turn the transcript into a memory leak.
// The lock is what lets the live ticks read while the shell keeps writing.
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

func newFullModel(a *app.App, sid, cfgDir, dbPath, logLevel string) *fullModel {
	ta := textarea.New()
	ta.Placeholder = inputPlaceholder
	ta.Focus()
	ta.Prompt = ""
	ta.CharLimit = 0
	ta.SetHeight(1)
	ta.ShowLineNumbers = false
	// The plate shade is settled before any style copies it: a light grey
	// slab on a dark terminal glared like a hole in the screen, so dark
	// terminals get a dark grey slab with light ink instead (applyInputPlate).
	// A theme /theme picked outranks the probe outright — the theme already
	// says what the slab, the tool chips and the canvas wear, and asking the
	// terminal a question it cannot answer before the reply lands in the
	// composer was how "]11;rgb:…" typed itself in. The probe runs only when
	// nothing was picked, and the palette must be on the config before
	// applyTheme and the placeholder read it a few lines below.
	themeName := readLastTheme(app.StateDir())
	if th, ok := themePalette(themeName); ok {
		a.Cfg.Theme = th
	}
	if dark, forced := themeForcedPlate(themeName); forced {
		applyInputPlate(dark)
		applyToolChipInk(themeChipInk(themeName, dark))
		applyTerminalTheme(themeName)
	} else {
		dark := terminalDarkBackground()
		applyInputPlate(dark)
		applyToolChipInk(themeChipInk("", dark))
	}
	// Text and the cursor line carry the plate — the cursor line style paints
	// the whole typed row (and the placeholder row), so giving it the plate
	// also buries textarea's default orange highlight, which used to bleed
	// across the field. The ink is fixed with the shade because the terminal's
	// own foreground would put white on grey on the light one. The >_ marker
	// (see View) identifies the prompt.
	for _, s := range []*textarea.Style{&ta.FocusedStyle, &ta.BlurredStyle} {
		s.Text = inputPlate
		s.CursorLine = inputPlate
	}
	applyPlaceholder(&ta, a.Cfg.Theme.Muted)
	bindNewline(&ta, a.Cfg.Keys)
	applyTheme(a)

	var vp pager

	agent := a.Cfg.DefaultAgent
	model := a.Cfg.Model
	mode := core.ModeDefault
	var usage core.Usage
	var act *session.Actor
	if got, err := a.Sessions.Get(context.Background(), sid); err == nil {
		act = got
		mm := act.Meta()
		if mm.Agent != "" {
			agent = mm.Agent
		}
		if mm.Model != "" {
			model = mm.Model
		}
		if mm.Mode != "" {
			mode = mm.Mode
		}
		// The gauge has to read true before the first turn of a resumed session,
		// not only after it.
		usage = mm.Usage
	}

	m := &fullModel{
		app:       a,
		cfgDir:    cfgDir,
		dbPath:    dbPath,
		logLevel:  logLevel,
		sid:       sid,
		agent:     agent,
		model:     model,
		mode:      mode,
		usage:     usage,
		textarea:  ta,
		viewport:  vp,
		messages:  []tb{},
		termBlock: -1,
		// The compaction row is looked up by index, and no transcript on start
		// has one waiting for it.
		compactBlock: -1,
		stickBottom:  true,
		mouseOn:      true,
	}
	// The component holds a pointer to the style table it renders with, and
	// Focus aimed it at the local ta above; copying ta into this struct left
	// the pointer behind, so later swaps of m.textarea.FocusedStyle — /theme's
	// plate, placeholder and cursor-line colours among them — would never
	// reach the View. Re-running Focus anchors it to the live copy, and the
	// composer was focused when ta was built, so the state needs no change.
	m.textarea.Focus()
	if act != nil {
		m.loadHistory(act)
		m.hoistPending(act)
	}
	return m
}

// switchToSession takes the user to another conversation. With a strip open that
// is the strip's decision — an open tab is raised, an idle tab is reloaded in
// place, and a tab with a run in flight is left alone so its answer stays with
// it. Driven directly there is nowhere to put the running turn, so switching
// still waits for it.
func (m *fullModel) switchToSession(sid, label string) {
	if m.tabs != nil {
		m.tabs.openSession(sid, label)
		return
	}
	if m.busy {
		m.note("回合进行中 — 先按 Esc 中断再切换")
		return
	}
	m.loadSession(sid, label)
}

// hoistPending raises whatever this session is parked on into the new screen.
// A session parked on a person has to be answerable the moment it is opened.
// The request was emitted before this tab subscribed, so nothing arrives to
// raise the panel: opening the session would show a transcript that simply
// stops, and the wait would go on with the answer nobody can hand over. This
// is the door a subagent's approval walks out through, and every entry point
// that builds a screen for a session (loadSession, addTab's newFullModel) has
// to open it.
func (m *fullModel) hoistPending(act *session.Actor) {
	if act == nil {
		return
	}
	if reqs := act.PendingPermissions(); len(reqs) > 0 {
		req := reqs[len(reqs)-1]
		if m.pendingPerm == nil {
			m.pendingPerm = &req
			m.permSel = 0
		}
	} else if forms := act.PendingForms(); len(forms) > 0 && m.form == nil {
		m.form = &formState{form: forms[len(forms)-1], answers: map[string]any{}}
	}
}

// loadSession replaces this tab's conversation with another one's, rebuilding
// the transcript from what the session has persisted.
func (m *fullModel) loadSession(sid, label string) {
	act, err := m.app.Sessions.Get(context.Background(), sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	meta := act.Meta()
	m.sid = meta.ID
	m.title = meta.Title
	m.agent = meta.Agent
	m.model = meta.Model
	m.mode = modeOr(meta.Mode)
	m.usage = meta.Usage
	m.watchSession()

	m.loadHistory(act)
	m.hoistPending(act)
	m.note("switched to session: " + label)
	m.stickBottom = true
	m.render()
}

// tabLabel names the conversation in the strip. A session that has never been
// asked anything has no title, and neither has a tab whose row is still
// deferred: both are a new conversation as far as the user is concerned.
func (m *fullModel) tabLabel() string {
	if t := strings.TrimSpace(m.title); t != "" {
		return oneLine(t, tabTitleRunes)
	}
	if m.sid == "" {
		return "新会话"
	}
	return "会话 " + shortSID(m.sid)
}

// shortSID is the tail of a session id, which is all the strip has room for.
func shortSID(sid string) string {
	if i := strings.LastIndex(sid, "_"); i >= 0 && len(sid)-i >= 6 {
		return sid[len(sid)-6:]
	}
	if len(sid) > 8 {
		return sid[len(sid)-8:]
	}
	return sid
}

// detach releases what this tab was watching. The conversation itself keeps
// running: closing a tab has never been an interrupt, and the answer is written
// to the store whether or not anybody is left to read it here.
func (m *fullModel) detach() {
	if m.idleSub != nil && m.idleAct != nil {
		m.idleAct.Unsubscribe(m.idleSub)
		m.idleSub, m.idleAct = nil, nil
	}
	// A raw shell command the user typed into this tab has no screen left to
	// report to, so it goes with it. A model turn is different: it belongs to the
	// session and finishes on its own.
	if m.termCancel != nil {
		m.termCancel()
		m.termCancel = nil
	}
	m.termRun = false
}

// histPageSize is how many transcript blocks a loaded session starts with. The
// number bounds the first frame, not the history: render turns every block it is
// given into rows, so opening a session of a thousand turns would re-wrap all of
// them to show a screenful. Blocks are one per reasoning part, per answer, and
// per tool call, so this is a handful of turns — which is where the reader is
// when they open a session. The older ones come in when they ask.
const histPageSize = 200

// loadHistory rebuilds the transcript from a session's persisted messages,
// preserving reasoning (collapsed) so nothing silently disappears on startup
// or when switching sessions. Only the newest page of blocks is built here; the
// rest stays in histMsgs until the reader scrolls back into it.
func (m *fullModel) loadHistory(act *session.Actor) {
	m.blockMemo = nil // every block is about to be replaced
	// The rebuilt transcript numbers its rows from scratch, so a highlight
	// held from the previous conversation would land on other text.
	m.clearSel()
	m.title = act.Meta().Title
	// The rebuilt transcript numbers its rows from scratch, so a compaction row
	// remembered from the previous session would point at whatever block happens
	// to sit at that index now.
	m.compactBlock = -1
	msgs := act.Messages()
	// The file tally follows the conversation on screen, so a session
	// switch or a start rebuilds it from this actor's messages — and from the
	// delegated children, which is where most of the reading happens.
	m.refreshFileStats(msgs)
	// A turn's wall time is only visible across its messages: the per-call
	// stamps pair the question with the turn's last completion. Durations are
	// taken from the whole history rather than the page, because a turn's last
	// completion is frequently the message the window starts at.
	m.histMsgs = msgs
	m.histDurs = turnDurations(msgs)
	m.histConcl = turnConclusions(msgs, m.histDurs)
	m.histOld = len(msgs)
	m.histMarker = -1
	page, more := m.takeOlderPage()
	var blocks []tb
	if more {
		m.histMarker = 0
		blocks = append(blocks, m.histRow())
	}
	blocks = append(blocks, page...)
	m.messages = blocks
	m.watchTail = nil
	// The waiting area belongs to the conversation on screen, so it is taken
	// from this actor in the same breath as the transcript: a switch that left
	// the previous session's interjections cached would keep counting a wait
	// somebody was never in.
	m.pendSteers, m.pendQueue = act.Steers(), act.Inbox()
	// The panel reads from the cache, and a session switch has to fill it in one
	// go; live updates then arrive as task.updated events.
	m.tasks = nil
	m.refreshTasks()
}

// takeOlderPage turns one page of the messages above the loaded window into
// blocks, oldest first, and moves the boundary. It says whether any older
// messages are left, which is what the marker row and loadOlder both count on.
func (m *fullModel) takeOlderPage() ([]tb, bool) {
	// The page is built newest-first and then stitched back, because the
	// messages arrive from the boundary upwards while the transcript reads
	// downwards. One message can be several blocks, so a page can overshoot the
	// size by a turn: that is the unit a reader scrolls in, not a line count.
	var pages [][]tb
	n := 0
	i := m.histOld
	for i > 0 && n < histPageSize {
		msg := m.histMsgs[i-1]
		// The concluding message of a tool-using turn carries the whole turn's
		// step count and wall time, so its card reads like the live trail's;
		// every other message keeps its own header duration and no frame.
		dur, tools := m.histDurs[msg.ID], 0
		if c, ok := m.histConcl[msg.ID]; ok {
			dur, tools = c.dur, c.tools
		}
		bs := blocksFromMessage(msg, m.expandReason, dur, m.width, tools)
		pages = append(pages, bs)
		n += len(bs)
		i--
	}
	out := make([]tb, 0, n)
	for j := len(pages) - 1; j >= 0; j-- {
		out = append(out, pages[j]...)
	}
	m.histOld = i
	return out, i > 0
}

// histRow is the line that says history exists above this page. It is a
// transcript block rather than a notice because it belongs to the conversation
// and to the scroll: a hint row would expire, and the fact that the oldest turn
// of a session is not yet on screen does not stop being true in six seconds.
func (m *fullModel) histRow() tb {
	return tb{body: dimStyle.Render(fmt.Sprintf("— 更早还有 %d 条消息 · PgUp 或滚轮向上加载 —", m.histOld))}
}

// loadOlder pulls the next page of history onto the top of the transcript and
// keeps the reader where they were: the line at the top of the window before the
// page came in is still at the top after, so a scroll that reaches the past does
// not move the present out from under them. Every field that addresses a block
// by number has to follow the shift — the rows the compaction progress and a
// live terminal command are drawn into are the two that are still being written
// to from below, and a page that lands above them without telling them is a
// progress bar that starts updating somebody else's turn.
func (m *fullModel) loadOlder() bool {
	if m.histOld <= 0 {
		return false
	}
	page, more := m.takeOlderPage()
	if len(page) == 0 {
		return false
	}
	// The marker is the transcript's first row while older messages remain, so
	// dropping the old one is a question of whether one is there at all, not of
	// re-finding it.
	wasMarked := m.histMarker >= 0
	if wasMarked {
		m.messages = m.messages[1:]
		m.histMarker = -1
	}
	m.messages = append(page, m.messages...)
	shift := len(page)
	if more {
		m.messages = append([]tb{m.histRow()}, m.messages...)
		m.histMarker = 0
		shift++
	}
	if wasMarked {
		shift--
	}
	if m.compactBlock >= 0 {
		m.compactBlock += shift
	}
	if m.termBlock >= 0 {
		m.termBlock += shift
	}
	// Prepending invalidates every remembered position: the memo is indexed by
	// block, and an entry that has slid four hundred places is not the block it
	// was made for. Rebuilding it is the point — a page is a user action, not a
	// stream chunk, and it is the same one-time wrap the first frame already pays.
	m.blockMemo = nil
	// The page landed above the rows a held highlight was counted in.
	m.clearSel()
	// What was on screen ends up just below the new page: the reader asked for
	// older content, so older content is what fills the screen, and the block they
	// were looking at begins on the first row past its bottom edge instead of
	// being pushed a page further down. The offset is read off the rendered
	// ranges rather than counted out, because a block's row count is exactly what
	// an arithmetic guess gets wrong — the marker, for one, is not one line.
	firstOld := len(page)
	if more {
		firstOld++ // the marker row sits above the page it is pointing at
	}
	m.stickBottom = false
	m.render()
	if start, ok := m.blockStart(firstOld); ok {
		m.viewport.SetYOffset(max(0, start-m.viewport.Height))
	}
	m.stickBottom = m.viewport.AtBottom()
	return true
}

// blockStart is the content line a transcript block begins on.
func (m *fullModel) blockStart(idx int) (int, bool) {
	for _, r := range m.ranges {
		if r.idx == idx {
			return r.start, true
		}
	}
	return 0, false
}

// push appends a plain (non-reasoning) transcript block.
//
// It repaints because pushing is how a slash command reports back: the viewport
// text is only rebuilt here, so without the render the new line would stay
// invisible until some unrelated event happened to draw a frame.
func (m *fullModel) push(s string) {
	m.messages = append(m.messages, tb{body: s})
	m.render()
}

// statusNotice is a one-line notice shown in the hint row for a few seconds,
// then repainted away by the status tick it schedules.
type statusNotice struct {
	text string
	at   time.Time
}

// note shows a one-line system notice in the hint row. Command feedback
// belongs there, not in the transcript: pushed between turns it reads like
// conversation and pushes real content out of view.
// echoTurn is what the transcript shows for a message about to be sent: the text
// plus one line per attachment, because a picture has nothing else to say.
func (m *fullModel) echoTurn(text string) string {
	if len(m.attachments) == 0 {
		return text
	}
	names := make([]string, 0, len(m.attachments))
	for _, a := range m.attachments {
		names = append(names, "📎 "+firstNonEmptyStr(a.Name, a.Path))
	}
	return text + "\n" + strings.Join(names, "\n")
}

// attachArgs takes the paths the user named — one drag-and-drop hands over several
// at once — and holds them for the next message. Nothing is read here: a file the
// model cannot use is reported when the turn reads it, with the reason.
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
func (m *fullModel) pasteFromClipboard() {
	data, clipErr := clip.Read()
	if clipErr == nil && len(data) > 0 {
		mime, ok := attach.Sniff(data)
		if !ok {
			m.note("剪贴板里的图片不是 png / jpeg / gif / webp，模型收不到它")
			return
		}
		if len(data) > attach.MaxImageBytes {
			m.note(fmt.Sprintf("剪贴板图片有 %d 字节，超过 %d 字节的附件上限", len(data), attach.MaxImageBytes))
			return
		}
		name := "clipboard." + strings.TrimPrefix(mime, "image/")
		m.attachments = append(m.attachments, core.Attachment{
			Type: "image", Name: name, Mime: mime,
			Data: base64.StdEncoding.EncodeToString(data),
		})
		m.note("已贴上剪贴板里的图片（" + name + "，" + fmt.Sprintf("%d 字节", len(data)) + "）")
		return
	}
	text, err := clipboard.ReadAll()
	if err != nil {
		m.note("剪贴板里既没有可用的图片（" + clipErr.Error() + "），文字也读不出来：" + err.Error())
		return
	}
	if strings.TrimSpace(text) == "" {
		m.note("剪贴板是空的")
		return
	}
	m.textarea.InsertString(text)
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// splitPaths breaks one argument list into paths, honouring shell-style quoting
// and the backslash-escaped spaces a terminal writes when a file is dropped.
func splitPaths(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '\\' && i+1 < len(s) && s[i+1] == ' ':
			i++
			cur.WriteByte(' ')
		case c == ' ' || c == '\t':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func expandHome(p string) (string, error) {
	if p == "" {
		return "", errors.New("空路径")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return filepath.Clean(p), nil
}

func (m *fullModel) note(s string) {
	m.status = statusNotice{text: s, at: time.Now()}
}

// statusLine returns the fresh notice for the hint row, or "" once it expires.
func (m *fullModel) statusLine() string {
	n := m.status
	if n.text == "" || time.Since(n.at) > noticeAfter {
		return ""
	}
	return addStyle.Render("● ") + dimStyle.Render(n.text)
}

// statusTickMsg repaints the composer frame once a notice has expired.
type statusTickMsg time.Time

// statusTickEvery is how often the frame is redrawn while a notice is on screen,
// so the row it expires out of gets repainted. noticeAfter is how long a notice
// stays. Both are variables because a test has to watch several expiry cycles
// without waiting half a second for each one.
var (
	statusTickEvery = 500 * time.Millisecond
	noticeAfter     = 6 * time.Second
)

func statusTick() tea.Cmd {
	return tea.Tick(statusTickEvery, func(t time.Time) tea.Msg { return statusTickMsg(t) })
}

// armStatusTick schedules the frame that lets a notice expire off the hint row, but
// only while none is in flight.
//
// This cannot be "arm one on every message": the notice keeps the defer in Update
// arming, the tick that arrives is itself a message that arms the next one, and a
// second one comes out of the case that answered it — so the pending timers doubled
// every cycle while a notice showed, measured at 2, 4, 8 … 512 messages per half
// second from a single notice and one keystroke. Every one of those is a full
// Update and View, so the event loop stops keeping up with the keyboard, and that
// is the lag: not the transcript, but a timer that multiplied itself. Each notice
// refills the window it lives in, which is why switching sessions a few times made
// the interface stutter and then recover.
func (m *fullModel) armStatusTick() tea.Cmd {
	if m.statusArmed || m.statusLine() == "" {
		return nil
	}
	m.statusArmed = true
	return statusTick()
}

// watchReportAfter is how long a @watch-task report stays on screen, and
// watchTickEvery how often the frame is redrawn while one is. Both are
// variables because a test has to watch one expire without waiting ten seconds.
var (
	watchReportAfter = 10 * time.Second
	watchTickEvery   = 500 * time.Millisecond
)

// watchTickMsg repaints the frame once a report has expired, which is what
// hands the rows it borrowed back to the task still running.
type watchTickMsg time.Time

func watchTick() tea.Cmd {
	return tea.Tick(watchTickEvery, func(t time.Time) tea.Msg { return watchTickMsg(t) })
}

// pruneWatchTail drops the reports past their window and repaints if any went.
// It runs from Update's defer, so a frame drawn for any other reason never ends
// up showing a reading that has already expired either.
func (m *fullModel) pruneWatchTail() {
	keep := m.watchTail[:0]
	for _, b := range m.watchTail {
		if time.Since(b.at) <= watchReportAfter {
			keep = append(keep, b)
		}
	}
	if len(keep) == len(m.watchTail) {
		return
	}
	m.watchTail = keep
	m.render()
}

// armWatchTick schedules the frame that lets a report expire off screen, but only
// while none is in flight. The single-flight rule is armStatusTick's, and the
// reason there is the same: a tick armed by every message re-arms itself from the
// case that answers it, and the pending timers double each cycle.
func (m *fullModel) armWatchTick() tea.Cmd {
	if m.watchArmed || len(m.watchTail) == 0 {
		return nil
	}
	m.watchArmed = true
	return watchTick()
}

// rawTerm writes a control sequence straight to the terminal. bubbletea has no
// command for X10 button-event tracking (mode 1000) and its renderer exposes no
// writer, so mouse modes that it does not model have to be set by hand; a frame
// torn by the concurrent write is repaired by the next repaint.
func rawTerm(seq string) tea.Cmd {
	return func() tea.Msg {
		_, _ = os.Stdout.WriteString(seq)
		return nil
	}
}

// The mouse reporting modes this app writes by hand. bubbletea models cell motion
// (1002) and the SGR coordinate encoding (1006) and has no command for button
// events (1000) or all-motion (1003), which is what /select needs: it swaps the
// drags the app draws for the drags the terminal selects.
const (
	mouseButtonOn  = "\x1b[?1000h"
	mouseButtonOff = "\x1b[?1000l"
	mouseCellOff   = "\x1b[?1002l"
	mouseAnyOff    = "\x1b[?1003l"
	mouseSGROn     = "\x1b[?1006h"
	mouseSGROff    = "\x1b[?1006l"
)

// resetMouseModes releases every mouse reporting mode this app or bubbletea can
// switch on: button events (1000), cell motion (1002), any motion (1003) and the
// SGR encoding (1006).
//
// bubbletea only undoes what it enabled itself, and /select turns 1000 on by hand,
// so a mode could outlive the program. A terminal still reporting then writes its
// coordinates into the shell, which reads them as commands — the "zsh: command
// not found: 4" report is exactly that. Resetting a mode that is already off is a
// no-op, so all four go out on every way out of the interface.
func resetMouseModes() {
	_, _ = os.Stdout.WriteString(mouseButtonOff + mouseCellOff + mouseAnyOff + mouseSGROff)
}

// takePendingCmd returns and clears the command queued by runCommand.
func (m *fullModel) takePendingCmd() tea.Cmd {
	c := m.pendingCmd
	m.pendingCmd = nil
	return c
}

// copyLastReply puts the newest assistant answer on the system clipboard.
func (m *fullModel) copyLastReply() {
	if m.lastReply == "" {
		m.copyHint = "还没有可复制的回复"
		m.copyAt = time.Now()
		return
	}
	m.setClipboard(m.lastReply, "已复制最新回复到剪贴板")
}

// turnDurLabel is the reply header's wall-time suffix: "用时 12.3s", rounded to
// tenths of a second. A blink shorter than a tenth is not a duration worth a
// label, and the live trail passes zero for the same reason.
func turnDurLabel(d time.Duration) string {
	if d < 100*time.Millisecond {
		return ""
	}
	return "用时 " + d.Round(100*time.Millisecond).String()
}

// conclusionPanel frames the answer a turn ends on. A tool-using turn buries
// that answer under its own steps, so it gets a header with the wall time and
// the step count right-aligned over a themed rounded box; width is the
// terminal's, and the markdown is laid out inside what the border and the
// padding leave.
func conclusionPanel(src string, width int, dur time.Duration, tools int) string {
	// A border is drawn once and never reflowed, so a width that is not really
	// known yet (a transcript built before the terminal reported its size) has
	// to fall back to the soft-wrapped block rather than a stub box.
	if width < 44 {
		return replyHead(dur) + renderMarkdown(strings.TrimRight(src, "\n"), max(width, 20))
	}
	// lipgloss's Width is the cell without its border, and the padding is spent
	// inside it. Two cells are then left to the terminal's own last column,
	// which a line that reaches it wraps onto a row of its own.
	block := width - 3
	head := aiStyle.Render("◆ " + brandName + " › 结论")
	meta := turnDurLabel(dur)
	if tools > 0 {
		if meta != "" {
			meta += " · "
		}
		meta += strconv.Itoa(tools) + " 步操作"
	}
	if meta != "" {
		right := dimStyle.Render(meta)
		// The meta sits flush with the box's right edge — block plus the two
		// border cells — when the head leaves room, and beside it otherwise.
		if gap := block + 2 - lipgloss.Width(head) - lipgloss.Width(right); gap >= 2 {
			head += strings.Repeat(" ", gap) + right
		} else {
			head += "  " + right
		}
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(conclusionEdge).
		Padding(1, 2).
		Width(block).
		Render(renderMarkdown(strings.TrimRight(src, "\n"), block-4))
	return head + "\n" + box
}

// replyHead renders the transcript header for a reply's first text block: the
// brand with the turn's wall time beside it, when one is known.
func replyHead(dur time.Duration) string {
	h := aiStyle.Render(brandName + " ›")
	if l := turnDurLabel(dur); l != "" {
		h += dimStyle.Render("  " + l)
	}
	return h + "\n"
}

// turnDurations rebuilds each turn's wall time from a persisted transcript, so a
// reload shows what the live view showed. The stamps are per model call, which a
// tool-using turn repeats; the number the user watched tick in the footer was
// the time from their question to the last answer of that turn, and that is what
// belongs on the header. The duration keys the turn's first assistant message.
func turnDurations(msgs []*core.Message) map[string]time.Duration {
	out := map[string]time.Duration{}
	var (
		start time.Time // the user message that opened the turn
		first string    // the turn's first assistant message id
		end   time.Time // the latest completion seen in the turn
	)
	flush := func() {
		if first != "" && !start.IsZero() && end.After(start) {
			out[first] = end.Sub(start)
		}
		first, start, end = "", time.Time{}, time.Time{}
	}
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case core.RoleUser:
			flush()
			start = msg.CreatedAt
		case core.RoleAssistant:
			if start.IsZero() {
				continue // an assistant message with no question ahead of it
			}
			if first == "" {
				first = msg.ID
			}
			done := msg.CompletedAt
			if done.IsZero() {
				done = msg.CreatedAt
			}
			if done.After(end) {
				end = done
			}
		}
	}
	flush()
	return out
}

// conclusionInfo is what a turn's final answer card wears: the number of tool
// steps the whole turn ran and its wall time. A persisted turn is split into one
// message per model call, so the last call — the conclusion — is usually text
// only and carries no tools of its own; the count and the duration have to be
// gathered from the turn, not read off the message.
type conclusionInfo struct {
	tools int
	dur   time.Duration
}

// turnConclusions marks the message each tool-using turn ends on: its last
// text-bearing assistant message, keyed to the turn's tool count and wall time.
// A turn that never ran a tool is conversation, not a conclusion, and is left
// out. durs is turnDurations' output, keyed to each turn's first assistant msg.
func turnConclusions(msgs []*core.Message, durs map[string]time.Duration) map[string]conclusionInfo {
	out := map[string]conclusionInfo{}
	tools, lastText, firstAsst := 0, "", ""
	flush := func() {
		if tools > 0 && lastText != "" {
			out[lastText] = conclusionInfo{tools: tools, dur: durs[firstAsst]}
		}
		tools, lastText, firstAsst = 0, "", ""
	}
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case core.RoleUser:
			flush()
		case core.RoleAssistant:
			if firstAsst == "" {
				firstAsst = msg.ID
			}
			hasText := false
			for _, p := range msg.Parts {
				if p == nil {
					continue
				}
				if p.Type == core.PartTool && p.Tool != nil {
					tools++
				}
				if p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
					hasText = true
				}
			}
			if hasText {
				lastText = msg.ID
			}
		}
	}
	flush()
	return out
}

// trailBlocks turns an activity trail into transcript blocks. The live trail and
// the finished one go through here, so nothing reflows when a turn ends. The
// turn's wall time rides on the first header: "Copher ›  用时 12.3s".
func trailBlocks(segs []turnSeg, live bool, dur time.Duration, width int) []tb {
	var out []tb
	firstText := true
	// Only the trail's newest segment can still be streaming. A thought the trail
	// has moved past is finished, and it has to stop spinning — and stop wearing
	// the working colour — as soon as an answer or the next step follows it.
	newest := -1
	tools := 0
	lastText := -1
	for i, s := range segs {
		if strings.TrimSpace(s.text) != "" {
			newest = i
		}
		if s.kind == "tool" {
			tools++
		}
		if s.kind == "text" && strings.TrimSpace(s.text) != "" {
			lastText = i
		}
	}
	// The frame belongs to the finished turn only. Boxing an answer that is
	// still arriving would redraw the border on every flush, and a trail that
	// never ran a tool has nothing to stand between the answer and the question.
	framed := !live && tools > 0
	for i, s := range segs {
		switch s.kind {
		case "reason":
			if reasonSeg(s) {
				out = append(out, tb{body: s.text, isReason: true, meta: s.meta, live: live && i == newest})
			}
		case "text":
			if strings.TrimSpace(s.text) == "" {
				continue
			}
			if framed && i == lastText {
				out = append(out, tb{body: conclusionPanel(s.text, width, dur, tools)})
				firstText = false
				continue
			}
			head := "    "
			if firstText {
				head = replyHead(dur)
			}
			out = append(out, tb{body: head + renderMarkdown(s.text, width)})
			firstText = false
		case "tool":
			out = append(out, tb{body: s.text})
		}
	}
	return out
}

// reasonSeg is a trail segment that becomes a thinking block. An empty one draws
// nothing, so it also owns no place in the trail's thought order — the numbering
// a click has to agree with, which is why both halves read this instead of each
// keeping their own rule.
func reasonSeg(s turnSeg) bool {
	return s.kind == "reason" && strings.TrimSpace(s.text) != ""
}

// reasonSegs are a trail's segments in the order their thinking blocks are
// numbered, so an ordinal from the screen finds the text it was drawn from.
func reasonSegs(segs []turnSeg) []turnSeg {
	var out []turnSeg
	for _, s := range segs {
		if reasonSeg(s) {
			out = append(out, s)
		}
	}
	return out
}

// gitStatMsg carries line-change counts (vs HEAD) for the footer.
type gitStatMsg struct {
	added, deleted int
	repo           bool
}

// gitStatsCmd reads `git diff --numstat HEAD` off the UI thread.
func gitStatsCmd(dir string) tea.Cmd {
	return func() tea.Msg {
		add, del, repo := gitDiffStats(dir)
		return gitStatMsg{added: add, deleted: del, repo: repo}
	}
}

func gitDiffStats(dir string) (add, del int, repo bool) {
	if dir == "" {
		return 0, 0, false
	}
	out, err := exec.Command("git", "-C", dir, "diff", "--numstat", "HEAD").Output()
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		a, err1 := strconv.Atoi(f[0])
		d, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue // binary files show "-"
		}
		add += a
		del += d
	}
	return add, del, true
}

// displayPath abbreviates the home directory as ~ so the workspace the hint row
// names fits the width it has.
func displayPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home) {
		p = "~" + p[len(home):]
	}
	return p
}

// contextWindow returns the context size the catalog holds for the active model,
// so the footer's occupancy bar and the agent's compaction threshold read the
// same number.
func (m *fullModel) contextWindow() int {
	if m.app != nil && m.app.Providers != nil {
		if mi, ok := m.app.Providers.Model(m.model); ok && mi.Context > 0 {
			return mi.Context
		}
	}
	if published, ok := config.ContextWindow(m.model); ok {
		return published
	}
	return config.DefaultContextWindow
}

func (m *fullModel) Init() tea.Cmd {
	dir := m.app.Cfg.Workdir
	return tea.Batch(textarea.Blink, gitStatsCmd(dir))
}

func (m *fullModel) Update(msg tea.Msg) (res tea.Model, cmd tea.Cmd) {
	defer func() {
		m.updatePalette()
		// A visible notice needs a frame when it expires, and an idle model gets
		// none otherwise. One timer is enough for that, and one is all that may be
		// scheduled: see armStatusTick.
		if c := m.armStatusTick(); c != nil {
			if cmd == nil {
				cmd = c
			} else {
				cmd = tea.Batch(cmd, c)
			}
		}
		// The same for a @watch-task report: it is taken back when its window
		// passes, and a transcript that is otherwise idle would keep drawing it
		// until something else happened to move the frame.
		m.pruneWatchTail()
		if c := m.armWatchTick(); c != nil {
			if cmd == nil {
				cmd = c
			} else {
				cmd = tea.Batch(cmd, c)
			}
		}
	}()
	return m.update(msg)
}

// updatePalette refreshes the picker overlay and command palette from the current input.
func (m *fullModel) updatePalette() {
	// generic picker filtering
	if m.picker != nil {
		q := strings.ToLower(m.textarea.Value())
		var out []pickerItem
		for _, it := range m.picker.all {
			if q == "" || strings.Contains(strings.ToLower(it.label+" "+it.desc), q) {
				out = append(out, it)
			}
		}
		// The full match list is kept: pickerView draws a scrolling window
		// with "… N 项以上/以下" markers. Cutting it to a cap here used to
		// hide entries past the limit with no way to reach them.
		m.picker.items = out
		if m.picker.sel >= len(out) {
			m.picker.sel = 0
		}
	}

	v := m.textarea.Value()
	if v != m.paletteLast {
		m.paletteLast = v
		m.paletteDismissed = false
	}
	vis := !m.paletteDismissed && m.wizard == nil && m.picker == nil && !m.busy && !m.termMode &&
		strings.HasPrefix(v, "/") && !strings.ContainsAny(v, " \t\n") && m.ready
	var items []paletteItem
	if vis {
		for _, c := range m.slashNames() {
			if strings.HasPrefix(c, v) {
				items = append(items, paletteItem{c, m.slashDesc(c)})
			}
		}
		// hoist an exact match to the top, keep list order otherwise
		if len(items) > 1 && items[0].cmd != v {
			for i := range items {
				if items[i].cmd == v {
					items[0], items[i] = items[i], items[0]
					break
				}
			}
		}
	}
	if len(items) == 0 {
		vis = false
	}
	// The whole match list is stored, however long: paletteView renders a
	// scrolling window inside a constant-height box, and ↑↓ walk the full
	// list. The old cut to overlayMaxRows is what made `/` look like it was
	// missing commands — /terminal sat below the 12th line until typing
	// "te" pulled it into the head of the list.
	m.paletteVisible = vis
	m.paletteItems = items
	if m.paletteSel >= len(items) {
		m.paletteSel = 0
	}
}

func (m *fullModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	var cmd tea.Cmd

	switch msg := msg.(type) {
	case tickMsg:
		// Busy-state animation tick: advance the hint spinner and keep the
		// loop alive while a turn or a compaction is running.
		if !m.busy && !m.compacting {
			return m, nil
		}
		m.spinIdx++
		// A live thinking header and the tool rows still in flight are viewport
		// content, not chrome, so the frame has to be rebuilt for them to move.
		// Finished blocks are memoised; only the in-flight trail re-wraps. The
		// heartbeat above the composer is the opposite — View reads it fresh from
		// spinIdx, so it needs no part of this.
		// A compaction moves its own row, which is the only thing to repaint when
		// the run is a /compact on an idle session with no trail below it.
		if m.compacting {
			m.placeCompactBlock(m.compactRow())
		}
		if m.busy || m.compacting {
			m.render()
		}
		return m, spinTick()

	case dragScrollMsg:
		// A drag parked on its window's edge keeps pulling rows under it until
		// the pointer moves back inside or the button comes up.
		if !m.selActive || m.selOv || m.selComposer {
			return m, nil
		}
		line, scrolled := m.dragScroll(m.dragY)
		if !scrolled {
			return m, nil
		}
		m.selEnd = line
		m.render()
		return m, dragScrollTick()

	case statusTickMsg:
		// The timer that just fired is no longer in flight. Re-arm one if the
		// notice is still on screen, and stop the chain when it is not.
		m.statusArmed = false
		return m, m.armStatusTick()

	case watchTickMsg:
		m.watchArmed = false
		m.pruneWatchTail()
		return m, m.armWatchTick()

	case tea.WindowSizeMsg:
		// The strip re-announces the unchanged size on its heal tick to force a
		// full repaint; that must not clear a selection the user is holding or
		// re-wrap a transcript whose width did not change.
		changed := m.width != msg.Width || m.height != msg.Height
		m.width = msg.Width
		m.height = msg.Height
		// status(1) + hint(1) + notice(?) + composer grey top row + rows + grey bottom row
		// + footer(1) + IME row(1)
		// A narrower or wider terminal needs no memo clearing: every entry keeps
		// the width it was wrapped at and simply misses on the next frame.
		// One column short of the terminal so the assembled frame can be cropped to
		// width-1 (see tabbedModel.View) without cutting a wrapped transcript row.
		m.viewport.Width = max(1, msg.Width-1)
		m.viewport.Height = max(1, msg.Height-7)
		m.textarea.SetWidth(msg.Width - 8)
		m.ready = true
		if changed {
			// A re-wrap renumbers every row, so a highlight held from before the
			// resize would now cover whatever text happens to sit at those rows.
			m.clearSel()
			m.render()
		}
		return m, nil

	case streamMsg:
		dbg(fmt.Sprintf("UI streamMsg handled segs=%d", len(msg.segs)))
		m.liveTrail = msg.segs
		m.render()
		return m, nil

	case taskMsg:
		m.tasks = mergeTask(m.tasks, msg.task)
		return m, nil

	case titleMsg:
		// The name the strip shows for this tab. Nothing in the conversation's
		// own frame changes, so there is no reason to rebuild it.
		m.title = msg.title
		return m, nil

	case usageMsg:
		// The gauge, the ctx warning and the spend all read m.usage, and none of
		// them is transcript, so the frame is not rebuilt for it — the next tick
		// repaints the row while a turn runs, and View reads the number fresh.
		// An unchanged reading is dropped rather than redone: the engine emits a
		// session update for a title, a mode change and a revision as well, and a
		// repaint per revision is a frame for nothing.
		if msg.sid != m.sid || m.usage == msg.usage {
			return m, nil
		}
		m.usage = msg.usage
		return m, nil

	case sessionStatusMsg:
		if msg.sid != m.sid {
			return m, nil
		}
		wasBusy := m.busy
		m.syncBusy(msg.busy)
		// A run this page did not start has no spin chain of its own; without one
		// the heartbeat and the footer's clock would sit frozen while the session
		// is plainly working. An already-busy or compacting tab owns its chain.
		if msg.busy && !wasBusy && !m.compacting {
			return m, spinTick()
		}
		return m, nil

	case noticeMsg:
		m.push(msg.text)
		return m, nil

	case noticeBlockMsg:
		head := dimStyle.Render("⚑ " + msg.title)
		if msg.level == "error" {
			head = errStyle.Render("⚑ " + msg.title)
		}
		body := strings.ReplaceAll(msg.body, "\n", "\n  ")
		m.push(head + "\n  " + body)
		m.stickBottom = true
		m.render()
		return m, nil

	case pendingMsg:
		// The holding area moved: a steer is waiting, or the running turn just
		// read one. Nothing in the transcript changes here — the folded-in
		// message arrives through its own path — so this is the panel's row only.
		m.refreshPending()
		return m, nil

	case observedMsg:
		// A turn another process runs wrote new progress. Rebuild the transcript
		// from the actor's snapshot — but only for a page that is following the
		// bottom, so a reader scrolled up into history is never yanked back down.
		if msg.sid != m.sid {
			return m, nil
		}
		if !m.stickBottom && !m.viewport.AtBottom() {
			return m, nil
		}
		act, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil || !act.Observing() {
			return m, nil
		}
		m.loadHistory(act)
		m.stickBottom = true
		m.render()
		return m, nil

	case questEndMsg:
		// The other half of Esc: the loop is over, its cancel is spent, and the next
		// Esc belongs to a turn again. Leaving questRun up would mean a keypress that
		// interrupts nothing while a ordinary prompt waits behind it.
		m.questRun = false
		m.questCancel = nil
		// The rounds wrote their answers into this session while the page showed
		// nothing but round notices: the turn watcher belongs to a turn the tab
		// started itself. Rebuilding from the store is what hands the conversation
		// back — including whatever the model said when it was asked.
		if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
			m.loadHistory(act)
		}
		title, body := questBlock(msg.res, msg.err)
		head := dimStyle.Render("⚑ " + title)
		if msg.err != nil || (msg.res != nil && msg.res.Status != quest.StatusSatisfied) {
			head = errStyle.Render("⚑ " + title)
		}
		m.push(head + "\n  " + strings.ReplaceAll(body, "\n", "\n  "))
		m.stickBottom = true
		m.render()
		return m, nil

	case compactMsg:
		if msg.active {
			// Either watcher can report one compaction — the idle subscription
			// stays open while a turn runs too — so a start that is already on
			// screen is ignored rather than given a second progress row.
			if m.compacting {
				return m, nil
			}
			m.compacting = true
			m.compactStart = time.Now()
			m.compactEst = compactionSeconds(msg.tokens)
			m.compactN, m.compactKept = msg.n, msg.kept
			m.stickBottom = true
			m.placeCompactBlock(m.compactRow())
			m.render()
			return m, spinTick()
		}
		// The footer's gauge is corrected from the runtime's own reading instead of
		// waiting for some later request to report one: the window a compaction
		// just opened is the whole point of the bar that just finished. A duplicate
		// from the second watcher re-reads the same number and changes nothing.
		if msg.occ > 0 {
			m.usage.ContextTokens = msg.occ
		}
		if !m.compacting && m.compactBlock < 0 {
			// Nothing on screen to finish: a completion for a run this page never
			// saw the start of — switching sessions mid-fold, or the second copy of
			// one the other watcher already closed.
			return m, nil
		}
		m.finishCompactRow(compactDoneRow(msg.tokens, msg.occ, msg.window))
		return m, nil

	case compactEndMsg:
		// The run is over and no summary ever arrived to say anything about it.
		// Only a row that is still live is touched, so the ordinary end of a turn
		// — whose compaction reported itself — leaves the transcript alone.
		if m.compactBlock >= 0 {
			text := msg.text
			if text == "" {
				text = "上下文压缩已结束"
			}
			m.finishCompactRow(dimStyle.Render("⚙ " + text))
		}
		m.compacting = false
		return m, nil

	case gitStatMsg:
		m.gitAdd, m.gitDel, m.gitRepo = msg.added, msg.deleted, msg.repo
		return m, nil

	case formMsg:
		if m.form != nil {
			return m, nil
		}
		m.form = &formState{form: msg.form, answers: map[string]any{}}
		m.render()
		return m, nil
	case permMsg:
		// Both watchers forward the same request while a turn runs; dedupe and
		// queueing live in raiseOrQueuePerm — the panel's cursor is the user's,
		// and a request must never replace one already on screen.
		// Nothing here decides on the user's behalf: a request only reaches the
		// TUI when the session's policy had no answer for it, so the mode has
		// already been applied server-side and what is left is a real choice.
		// The request surfaces as the modal panel above the composer (permView),
		// not as transcript text; the outcome is logged there once answered.
		before := m.pendingPerm
		m.raiseOrQueuePerm(msg.req, "")
		if before != m.pendingPerm || before == nil {
			m.render()
		}
		return m, nil

	case relayPermMsg:
		if msg.sid != m.sid {
			return m, nil
		}
		// The relay carried the id so an answer could find its way back; the
		// full request is looked up now, on the thread that may touch the panel.
		act, err := m.app.Sessions.Get(context.Background(), msg.childSID)
		if err != nil {
			return m, nil
		}
		for _, req := range act.PendingPermissions() {
			if req.ID == msg.requestID {
				m.raiseOrQueuePerm(req, msg.agent)
				m.render()
				return m, nil
			}
		}
		return m, nil // already answered in the child: nothing to raise

	case relayPermResolvedMsg:
		if msg.sid != m.sid {
			return m, nil
		}
		touched := false
		if m.pendingPerm != nil && m.pendingPerm.SessionID == msg.childSID {
			touched = true
		}
		for _, r := range m.permBacklog {
			if r.SessionID == msg.childSID {
				touched = true
			}
		}
		if !touched {
			return m, nil
		}
		// Re-check rather than trust the message: a resumed event for a parked
		// question form says nothing about the approval, which may still wait.
		// A child that cannot be read any more holds nothing live — but only
		// its own entries go; a request the session asked for itself stays up.
		live := map[string]bool{}
		if act, err := m.app.Sessions.Get(context.Background(), msg.childSID); err == nil {
			for _, r := range act.PendingPermissions() {
				live[r.ID] = true
			}
		}
		changed := false
		if m.pendingPerm != nil && m.pendingPerm.SessionID == msg.childSID && !live[m.pendingPerm.ID] {
			delete(m.permAgents, m.pendingPerm.ID)
			m.pendingPerm = nil
			m.permSel = 0
			changed = true
		}
		kept := m.permBacklog[:0]
		for _, r := range m.permBacklog {
			if r.SessionID == msg.childSID && !live[r.ID] {
				delete(m.permAgents, r.ID)
				changed = true
				continue
			}
			kept = append(kept, r)
		}
		m.permBacklog = kept
		if changed {
			m.promotePerm()
			m.render()
		}
		return m, nil

	case termTickMsg:
		if !m.termRun || msg.seq != m.termSeq {
			return m, nil // the run has landed or been replaced: stop the chain
		}
		m.refreshTermLive()
		return m, termTick(msg.seq)

	case termDoneMsg:
		if msg.seq != m.termSeq {
			// A preempted run: its live block was closed when the new command
			// took over. Nothing here belongs to the visible state.
			return m, nil
		}
		m.termRun, m.termCmd, m.termCancel, m.termOut = false, nil, nil, nil
		out := strings.TrimRight(ansi.Strip(msg.out), "\n")
		head := dimStyle.Render(fmt.Sprintf("⚟ %s · %.1fs", msg.cmd, float64(msg.ms)/1000))
		switch {
		case msg.note != "":
			head = errStyle.Render(fmt.Sprintf("⚟ %s · %s", msg.cmd, msg.note))
		case msg.code != 0:
			head = errStyle.Render(fmt.Sprintf("⚟ %s · exit %d", msg.cmd, msg.code))
		}
		body := head
		if out == "" {
			body += "\n" + dimStyle.Render("(无输出)")
		} else {
			body += "\n" + tailLines(out, 200)
		}
		if msg.trunc {
			body += "\n" + dimStyle.Render("…输出超过 1 MiB 已截断")
		}
		if m.termBlock >= 0 && m.termBlock < len(m.messages) {
			m.messages[m.termBlock].body = body
		} else {
			m.push(body)
		}
		m.termBlock = -1
		m.render()
		return m, nil

	case watchReportMsg:
		if msg.sid != m.sid {
			return m, nil
		}
		// The markdown is rendered on arrival at the width the person is
		// looking at now, not the width the goroutine happened to see. It goes
		// to the expiring tail rather than to the record: the report is a
		// reading of one instant, and the rows it borrows are the running
		// task's, so they come back on their own.
		m.watchTail = append(m.watchTail, ephemeralBlock{
			body: renderMarkdown(msg.md, m.width),
			at:   time.Now(),
		})
		m.render()
		return m, nil

	case fileStatsMsg:
		if msg.sid != m.sid {
			return m, nil
		}
		// The tree answer replaces the in-memory one it was sent alongside: same
		// buckets, plus whatever the delegated children read and wrote.
		m.fileReadSet, m.fileEditSet, m.fileDelSet = msg.read, msg.edit, msg.del
		m.fileAdd, m.fileDel = msg.add, msg.delLines
		m.render()
		return m, nil

	case updateMsg:
		if !msg.done {
			// A download in flight draws its bar in the notice row: the bytes
			// are the only honest progress a binary swap has.
			m.note(updateBarText(msg.progress, msg.text))
			return m, nil
		}
		m.updating = false
		if msg.err != nil {
			m.push(errStyle.Render("更新失败: " + msg.err.Error()))
			m.render()
			return m, nil
		}
		c := msg.check
		switch {
		case !c.Newer:
			m.note("已是最新版本 " + c.Current)
		case msg.applied:
			m.push(addStyle.Render("已更新到 "+c.Latest) +
				dimStyle.Render(" — 退出并重新启动 copher 生效"))
		default:
			// A newer version waits for a yes: the panel below asks for it, the
			// transcript records what was found and how to answer.
			m.pendingUpdate = c
			m.updateAccept = true
			var b strings.Builder
			b.WriteString(addStyle.Render("发现新版本 "+c.Latest) + dimStyle.Render("（当前 "+c.Current+"）"))
			if c.Notes != "" {
				b.WriteString("\n" + dimStyle.Render(c.Notes))
			}
			m.push(b.String())
		}
		m.render()
		return m, nil

	case updateAnswerMsg:
		// The panel's y/Esc has spoken: the guard comes down either way, and a
		// yes starts the download it was guarding.
		m.pendingUpdate = nil
		m.updating = false
		if msg.accept && msg.check != nil {
			m.startUpdateDownload(msg.check)
		} else {
			m.note("已取消，本次不更新")
		}
		m.render()
		return m, nil

	case turnDoneMsg:
		dbg(fmt.Sprintf("UI turnDoneMsg handled err=%q segs=%d", msg.errMsg, len(msg.segs)))
		m.busy = false
		// A compaction row that is still live here never heard its own completion:
		// the summarizer failed or the turn was interrupted. Stop the bar rather
		// than leave a row animating over a run that is gone.
		if m.compactBlock >= 0 {
			m.finishCompactRow(dimStyle.Render("⚙ 上下文压缩已结束"))
		}
		m.compacting = false
		// The reading has to be the turn that just ended. m.usage is the only place
		// the gauge comes from and it is otherwise written at the end of this
		// branch, so deciding here on what was there before would ask whether the
		// *previous* turn filled the window — a fold decided one turn late, which
		// is how a session keeps looking roomy while it is not.
		m.usage = msg.usage
		// A turn that ends with the window full should not make the user the
		// one who decides to fold it: compact now, in the background, so the
		// next question starts on a window that has room.
		m.autoCompactAfterTurn()
		m.clearPerm()
		// The turn's wall time, kept for the header label. Guarded against a
		// zero anchor (a done message with no matching start is a fault, not a
		// nine-hour answer).
		var dur time.Duration
		if !m.turnStart.IsZero() {
			dur = time.Since(m.turnStart)
		}
		// The turn can change the session itself — an approved plan leaves plan
		// mode and hands the agent back — so the badges read the stored truth
		// instead of what was last set from here.
		if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
			meta := act.Meta()
			m.mode = modeOr(meta.Mode)
			m.agent = meta.Agent
			m.model = meta.Model
			// A title generated during the turn is what the strip's cell says
			// from now on; the watcher for a parked tab reports the same thing as
			// a titleMsg, so this only covers the tab being read.
			if meta.Title != "" {
				m.title = meta.Title
			}
			// The turn's tool calls are durable now; fold them into the footer
			// tally from the actor's messages rather than the display blocks,
			// which only carry styled text.
			m.refreshFileStats(act.Messages())
		}
		// What the pointer folded during the turn is what stays folded now that the
		// turn is history: the blocks arrive in the same thought order the trail
		// drew them in, so the ordinals carry over.
		blocks := trailBlocks(msg.segs, false, dur, m.width)
		applyTrailOpens(blocks, m.liveOpens, m.expandReason)
		m.messages = append(m.messages, blocks...)
		var reply []string
		for _, s := range msg.segs {
			if s.kind == "text" && strings.TrimSpace(s.text) != "" {
				reply = append(reply, s.text)
			}
		}
		if len(reply) > 0 {
			m.lastReply = strings.Join(reply, "\n\n")
		}
		// Fallback: the watcher sent no segments at all, but the live trail it
		// built moments earlier had content (e.g. the last delta raced past the
		// snapshot).
		hadLive := len(m.liveTrail) > 0
		if len(msg.segs) == 0 && hadLive {
			blocks := trailBlocks(m.liveTrail, false, dur, m.width)
			applyTrailOpens(blocks, m.liveOpens, m.expandReason)
			m.messages = append(m.messages, blocks...)
		}
		// What was sent into the turn keeps its place underneath it: the trail
		// lands first, then any error line.
		m.liveTrail = nil
		m.liveOpens = nil
		if msg.errMsg != "" {
			m.push(errStyle.Render("error: " + msg.errMsg))
		}
		if len(msg.segs) == 0 && !hadLive && msg.errMsg == "" {
			m.push(dimStyle.Render("(no response)"))
		}
		m.stickBottom = true
		// Whatever the turn never got round to reading goes back to the queue
		// the moment it ends, so the waiting area is reread rather than left
		// claiming an interjection is still inside a turn that has finished.
		m.refreshPending()
		// The plan of record lives in the store. Events bring every step as it
		// changes, but a subscription that started late, a burst the bus dropped
		// or a tab opened mid-turn can leave the cached list behind. Reading it
		// back here is what makes the header's count and the bar answer the truth
		// at the end of a turn rather than the last message that happened to land.
		m.refreshTasks()
		m.render()
		return m, gitStatsCmd(m.app.Cfg.Workdir)

	case tea.MouseMsg:
		dbg(fmt.Sprintf("MOUSE btn=%v action=%v y=%d appSelect=%v yOff=%d", msg.Button, msg.Action, msg.Y, !m.mouseOn, m.viewport.YOffset))
		switch msg.Action {
		case tea.MouseActionPress:
			switch msg.Button {
			case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
				dir := 1
				if msg.Button == tea.MouseButtonWheelUp {
					dir = -1
				}
				// With a dialog on screen the wheel belongs to it: scrolling the
				// transcript behind a picker nobody asked to move is just noise.
				// Its row window moves with the wheel, so a highlight held from
				// a copy above it would land on other rows.
				if m.overlayActive() {
					m.clearSel()
					m.overlayMove(dir)
					return m, nil
				}
				// The wheel parked over the todo panel scrolls the plan, not the
				// transcript behind it: the pointer is already on the list, and
				// rows outside the five-line window are what it came to read.
				if m.taskScrollable && m.panelRows > 0 && msg.Y >= m.panelTop && msg.Y < m.panelTop+m.panelRows {
					m.taskScroll += dir * 3
					return m, nil
				}
				if dir < 0 {
					// The wheel reaches back the same way PgUp does: an old session
					// is not something you wait at the top of for its earlier turns.
					if m.viewport.YOffset == 0 {
						m.loadOlder()
					}
					m.viewport.ScrollUp(3)
				} else {
					m.viewport.ScrollDown(3)
				}
				m.stickBottom = m.viewport.AtBottom()
			case tea.MouseButtonLeft:
				// A new press retires the highlight the previous copy left up.
				if m.selHold {
					m.clearSel()
					m.render()
				}
				// In /select mode drags belong to the terminal, but its press and
				// release still reach us; remember the spot so a stationary pair
				// can be read back as a click.
				if !m.mouseOn {
					m.clickProbe, m.clickX, m.clickY = true, msg.X, msg.Y
					return m, nil
				}
				// A press inside the dialog drags a selection over it, because the
				// dialog's lines are not part of the transcript's plainLines.
				if m.overlayActive() {
					if ol := m.overlayLineAt(msg.Y); ol >= 0 {
						m.selActive, m.selOv = true, true
						m.selStart, m.selEnd, m.selX, m.selEndX = ol, ol, msg.X, msg.X
						return m, nil
					}
				}
				// A press on the composer drags a selection over its rows, for
				// the same reason: the plate is outside the transcript.
				if cl := m.composerLineAt(msg.Y); cl >= 0 {
					m.selActive, m.selComposer = true, true
					m.selStart, m.selEnd, m.selX, m.selEndX = cl, cl, msg.X, msg.X
					return m, nil
				}
				// Start a drag; where it ends decides whether this was a click.
				if line := m.dragLineAt(msg.Y); line >= 0 {
					m.selActive, m.selStart, m.selEnd, m.selX, m.selEndX = true, line, line, msg.X, msg.X
					m.render()
				}
			case tea.MouseButtonRight:
				// Right-click copies the whole block under the pointer, which is
				// far easier to aim at than dragging over it. On a dialog it
				// copies the dialog itself.
				if m.selHold {
					m.clearSel()
					m.render()
				}
				if m.overlayActive() {
					if ol := m.overlayLineAt(msg.Y); ol >= 0 {
						m.copyOverlay()
						return m, nil
					}
				}
				// On the composer it copies what has been typed, which is the
				// whole field rather than a block of it.
				if m.composerLineAt(msg.Y) >= 0 {
					m.copyComposerLines(0, len(m.taPlain)-1, false)
					return m, nil
				}
				m.copyBlockAt(m.contentLineAt(msg.Y))
			}
		case tea.MouseActionMotion:
			if !m.selActive {
				return m, nil
			}
			if m.selOv {
				end := m.clampOverlayLine(msg.Y)
				if end < 0 {
					// Above the dialog: the drag stops extending instead of
					// storing -1, which the highlight pass used to index.
					return m, nil
				}
				if end == m.selEnd && msg.X == m.selEndX {
					return m, nil
				}
				m.selEnd, m.selEndX = end, msg.X
				return m, nil
			}
			if m.selComposer {
				end := m.clampComposerLine(msg.Y)
				if end < 0 || (end == m.selEnd && msg.X == m.selEndX) {
					return m, nil
				}
				m.selEnd, m.selEndX = end, msg.X
				return m, nil
			}
			end := m.visibleLineAt(msg.Y)
			m.dragY = msg.Y
			line, scrolled := m.dragScroll(msg.Y)
			if scrolled {
				end = line
			}
			if end < 0 {
				return m, nil
			}
			// Motion events arrive many times a second; rebuilding the transcript
			// for one that moved neither edge of the selection only added lag.
			if end == m.selEnd && msg.X == m.selEndX && !scrolled {
				return m, nil
			}
			m.selEnd, m.selEndX = end, msg.X
			m.render()
			if scrolled {
				return m, dragScrollTick()
			}
		case tea.MouseActionRelease:
			if !m.selActive {
				// A press and release on the same line is a click, not one of the
				// terminal's own selections.
				if m.clickProbe {
					m.clickProbe = false
					if m.overlayActive() {
						ol := m.overlayLineAt(msg.Y)
						if ol >= 0 && ol == m.overlayLineAt(m.clickY) && abs(msg.X-m.clickX) <= 3 && ol < len(m.ovMap) {
							return m, m.overlaySelect(m.ovMap[ol])
						}
						return m, nil
					}
					if line := m.contentLineAt(msg.Y); line >= 0 && line == m.contentLineAt(m.clickY) &&
						abs(msg.X-m.clickX) <= 3 {
						m.clickAtLine(line)
					}
				}
				return m, nil
			}
			if m.selOv {
				m.selActive = false
				start, end := m.selStart, m.clampOverlayLine(msg.Y)
				if end < 0 && m.selEnd != m.selStart {
					end = m.selEnd
				} else if end >= 0 {
					m.selEnd, m.selEndX = end, msg.X
				}
				if start < 0 || end < 0 {
					m.clearSel()
					return m, nil
				}
				if start == end && abs(msg.X-m.selX) <= 1 {
					// A stationary pair is a click on the row, not a drag.
					m.clearSel()
					if start < len(m.ovMap) {
						return m, m.overlaySelect(m.ovMap[start])
					}
					return m, nil
				}
				if start > end {
					start, end = end, start
				}
				// The highlight stays up (selHold) so the rows the copy took
				// remain visible instead of only being counted.
				m.selHold = true
				if !m.copyOverlayLines(start, end, true) {
					m.clearSel()
				}
				return m, nil
			}
			if m.selComposer {
				m.selActive = false
				start, end := m.selStart, m.clampComposerLine(msg.Y)
				if end < 0 && m.selEnd != m.selStart {
					end = m.selEnd
				} else if end >= 0 {
					m.selEnd, m.selEndX = end, msg.X
				}
				if start < 0 || end < 0 {
					m.clearSel()
					return m, nil
				}
				if start == end && abs(msg.X-m.selX) <= 1 {
					// A stationary pair stays a click; the plate keeps no click
					// action of its own.
					m.clearSel()
					return m, nil
				}
				if start > end {
					start, end = end, start
				}
				m.selHold = true
				if !m.copyComposerLines(start, end, true) {
					m.clearSel()
				}
				return m, nil
			}
			m.selActive = false
			start, end := m.selStart, m.visibleLineAt(msg.Y)
			if end < 0 && m.selEnd != m.selStart {
				// A drag released above the frame keeps its last covered
				// row instead of losing the whole selection.
				end = m.selEnd
			} else if end >= 0 {
				m.selEnd, m.selEndX = end, msg.X
			}
			if start < 0 || end < 0 {
				m.clearSel()
				m.render()
				return m, nil
			}
			if start == end && abs(msg.X-m.selX) <= 1 {
				// A stationary pair is a click, not a drag: no copy, and the
				// highlight the press began is taken back down with it.
				m.clearSel()
				m.render()
				m.clickAtLine(start)
				return m, nil
			}
			if start > end {
				start, end = end, start
			}
			// The ends are final, so one rebuild paints exactly the rows the
			// clipboard is about to take; the highlight then stays up until
			// the next press or keystroke clears selHold.
			m.selHold = true
			if !m.copyLines(start, end, true) {
				m.clearSel()
			}
			m.render()
		}
		return m, nil

	case tea.KeyMsg:
		// Mouse-report residue never reaches the composer; everything else
		// scrubs the field first, so fragments that landed during an earlier
		// frame are gone before Enter reads the line.
		if isMouseResidue(msg) {
			m.scrubComposer()
			return m, nil
		}
		m.scrubComposer()
		// Typing moves on from the copy: the held highlight marks what the
		// last drag took, so the first keystroke after it takes it down.
		if m.selHold {
			m.clearSel()
			m.render()
		}
		msg = m.remapKey(msg)
		// global keys
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if msg.Type == tea.KeyCtrlS {
			m.copyLastReply()
			return m, nil
		}
		if msg.Type == tea.KeyShiftTab {
			m.setMode(nextMode(m.mode))
			return m, nil
		}
		if msg.Type == tea.KeyEscape {
			if m.form != nil {
				m.cancelForm()
				return m, nil
			}
			if m.pendingPerm != nil {
				m.replyPerm(core.DecisionReject)
				return m, nil
			}
			if m.pendingUpdate != nil {
				m.pendingUpdate = nil
				m.updating = false
				m.note("已取消，本次不更新")
				m.render()
				return m, nil
			}
			if m.picker != nil {
				// Esc backs out of the armed delete first, then the picker.
				if m.picker.pendingDel {
					m.picker.pendingDel = false
					return m, nil
				}
				m.picker = nil
				m.textarea.Reset()
				return m, nil
			}
			if m.paletteVisible {
				m.paletteDismissed = true
				return m, nil
			}
			if m.wizard != nil {
				m.wizard = nil
				m.textarea.Reset()
				m.textarea.Placeholder = inputPlaceholder
				m.note("provider setup cancelled")
				m.render()
				return m, nil
			}
			// In terminal mode Esc is the shell's own "stop": it kills a
			// running command, or leaves the mode when the line is idle. It
			// never interrupts a model turn here — there is not one.
			if m.termMode {
				if m.termRun && m.termCancel != nil {
					m.termCancel()
					m.note("已终止当前命令…")
				} else {
					m.exitTerm()
				}
				return m, nil
			}
			if m.questRun {
				// A quest's round is not this tab's turn: m.busy belongs to a turn the
				// tab started itself. Esc here stops the loop, and the loop interrupts
				// the round it is waiting on.
				m.stopQuest()
				return m, nil
			}
			// Esc asks the session, not this page's mirror. The actor is the only
			// thing that knows whether a run is in flight — a queued turn, a
			// compaction or a round started elsewhere all run without this tab
			// having watched one begin — and a mirror that says idle is exactly
			// the state where the stop key used to reach nobody and the task
			// looked unstoppable.
			if m.sid != "" {
				if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
					if act.Interrupt() {
						m.syncBusy(true)
						m.note("已请求中断…")
					} else if m.busy {
						// Nothing is running, so the mirror was the only thing
						// still saying it was. Hand it back to the session.
						m.syncBusy(false)
						m.note("回合已经结束")
					}
					m.render()
				}
				return m, nil
			}
		}

		// The permission panel is modal: the turn is blocked on the answer, so
		// the list cursor and the y/a/n shortcuts live here and stray keystrokes
		// stay out of the composer.
		if m.pendingPerm != nil {
			switch msg.Type {
			case tea.KeyUp:
				m.permSel = (m.permSel + 2) % 3
			case tea.KeyDown:
				m.permSel = (m.permSel + 1) % 3
			case tea.KeyEnter:
				m.replyPerm(permDecisions[m.permSel])
			case tea.KeyRunes:
				if len(msg.Runes) == 1 {
					switch string(msg.Runes) {
					case "y":
						m.replyPerm(core.DecisionOnce)
					case "a":
						m.replyPerm(core.DecisionAlways)
					case "n":
						m.replyPerm(core.DecisionReject)
					}
				}
			}
			return m, nil
		}

		// The update confirmation is modal the same way: the binary a future
		// launch runs is behind these keys, so they answer it and nothing else
		// reaches the composer while it is up.
		if m.pendingUpdate != nil {
			switch msg.Type {
			case tea.KeyUp, tea.KeyDown:
				m.updateAccept = !m.updateAccept
			case tea.KeyLeft:
				m.updateAccept = true
			case tea.KeyRight:
				m.updateAccept = false
			case tea.KeyEnter:
				accept := m.updateAccept
				check := m.pendingUpdate
				m.pendingUpdate = nil
				m.updating = false
				if accept && check != nil {
					m.startUpdateDownload(check)
				} else {
					m.note("已取消，本次不更新")
					m.render()
				}
				return m, nil
			case tea.KeyRunes:
				if len(msg.Runes) == 1 {
					switch strings.ToLower(string(msg.Runes)) {
					case "y":
						check := m.pendingUpdate
						m.pendingUpdate = nil
						m.updating = false
						if check != nil {
							m.startUpdateDownload(check)
						}
						return m, nil
					case "n":
						m.pendingUpdate = nil
						m.updating = false
						m.note("已取消，本次不更新")
						m.render()
						return m, nil
					}
				}
			}
			return m, nil
		}

		// A question-tool form owns the keyboard until it is answered; the turn
		// is blocked on it, so nothing else should be reachable while it is up.
		if m.form != nil {
			q, _ := m.form.q()
			consumed := false
			switch msg.Type {
			case tea.KeyUp:
				m.form.move(-1)
				consumed = true
			case tea.KeyDown:
				m.form.move(1)
				consumed = true
			case tea.KeySpace:
				consumed = m.form.toggle()
			case tea.KeyEnter:
				if !msg.Alt {
					fromComposer := len(q.Options) == 0 || m.form.typing
					consumed = m.form.submit(m.textarea.Value())
					if consumed && fromComposer {
						m.textarea.Reset()
					}
				}
			}
			if consumed {
				m.advanceForm()
				m.render()
				return m, nil
			}
			// free-text answers are typed in the composer, which the form reads
			m.textarea, cmd = m.textarea.Update(msg)
			cmds = append(cmds, cmd)
			return m, tea.Batch(cmds...)
		}

		// /connect wizard input
		if m.wizard != nil {
			switch msg.Type {
			case tea.KeyEnter:
				v := strings.TrimSpace(m.textarea.Value())
				m.textarea.Reset()
				cmd := m.wizardInput(v)
				m.render()
				return m, cmd
			default:
				m.textarea, cmd = m.textarea.Update(msg)
				cmds = append(cmds, cmd)
				return m, tea.Batch(cmds...)
			}
		}

		// Terminal mode owns Enter: the line runs in the shell with no model
		// and no approval. Only plain Enter triggers; Alt+Enter still inserts
		// a newline so a multi-line paste can be reviewed first.
		if m.termMode {
			if msg.Type == tea.KeyEnter && !msg.Alt {
				v := strings.TrimSpace(m.textarea.Value())
				if v == "" || v == "/terminal" || v == "exit" {
					m.exitTerm()
					return m, nil
				}
				m.textarea.Reset()
				if m.termCd(v) {
					m.render()
					return m, nil
				}
				if r := termForbiddenFor(v); r != "" {
					// System-harmful commands get no pass at all: this mode
					// has no approval layer between the keyboard and the
					// shell, and unlike the tty set there is no batch flag
					// that makes them safe here.
					m.push(dimStyle.Render("⚟ $ ") + v + "\n" +
						errStyle.Render("⚟ 危险命令已禁止") + " — " + r + "\n" +
						dimStyle.Render("此类操作请交给模型在对话模式执行（有审批弹窗），或到系统终端手动操作"))
					m.render()
					return m, nil
				}
				if r := termBlockedFor(v); r != "" {
					// No point launching a program this mode cannot drive:
					// say so and hand back the keyboard immediately. Checked
					// before preemption so a refused line never kills the
					// command that is legitimately running.
					m.push(dimStyle.Render("⚟ $ ") + v + "\n" +
						errStyle.Render("⚟ 拒绝执行") + " — " + r)
					m.render()
					return m, nil
				}
				if m.termRun {
					// A real terminal gives the keyboard back with Ctrl-C;
					// here Enter on a busy prompt kills the running command
					// and runs the new line, so a long run never locks the UI.
					if m.termCancel != nil {
						m.termCancel()
					}
					m.closeTermLive("… 已终止（改跑新命令）")
				}
				cmd := m.termExec(v)
				if cmd == nil {
					m.render()
					return m, nil
				}
				m.render()
				return m, tea.Batch(cmd, termTick(m.termSeq))
			}
			m.textarea, cmd = m.textarea.Update(msg)
			cmds = append(cmds, cmd)
			return m, tea.Batch(cmds...)
		}

		switch msg.Type {
		case tea.KeyEnter:
			if msg.Alt {
				// newline
				m.textarea, cmd = m.textarea.Update(msg)
				cmds = append(cmds, cmd)
				return m, tea.Batch(cmds...)
			}
			// generic picker selection takes top priority
			if m.picker != nil {
				// Enter next to an armed delete is a misfire, not a confirm:
				// disarm and let the key go unanswered rather than switching
				// away from under it.
				if m.picker.pendingDel {
					m.picker.pendingDel = false
					return m, nil
				}
				m.applyPicker()
				m.render()
				return m, nil
			}
			v := strings.TrimSpace(m.textarea.Value())
			if v == "" {
				return m, nil
			}
			// command palette selection takes priority
			if m.paletteVisible && len(m.paletteItems) > 0 {
				return m, m.confirmPalette()
			}
			m.textarea.Reset()
			if strings.HasPrefix(v, "/") {
				if handled := m.runCommand(v); handled != "" {
					if handled == "exit" {
						return m, tea.Quit
					}
				}
				m.render()
				return m, m.takePendingCmd()
			}
			m.startTurn(v)
			m.render()
			return m, spinTick()

		case tea.KeyTab:
			if m.picker != nil {
				m.applyPicker()
				m.render()
				return m, nil
			}
			if m.paletteVisible && len(m.paletteItems) > 0 {
				c := m.paletteItems[m.paletteSel].cmd
				if c == "/model" || c == "/agent" {
					m.textarea.SetValue(c + " ")
				} else {
					m.textarea.SetValue(c)
				}
				return m, nil
			}
			if v, ok := m.completeSkill(); ok {
				m.textarea.SetValue(v)
				return m, nil
			}
			if v, ok := m.completeCommand(); ok {
				m.textarea.SetValue(v)
				return m, nil
			}
			return m, nil

		case tea.KeyUp, tea.KeyDown:
			if m.picker != nil && len(m.picker.items) > 0 {
				// Moving the highlight off a half-armed delete disarms it:
				// the confirmation always speaks of the row it is on now.
				m.picker.pendingDel = false
				if msg.Type == tea.KeyUp {
					m.picker.sel = (m.picker.sel - 1 + len(m.picker.items)) % len(m.picker.items)
				} else {
					m.picker.sel = (m.picker.sel + 1) % len(m.picker.items)
				}
				return m, nil
			}
			if m.paletteVisible && len(m.paletteItems) > 0 {
				if msg.Type == tea.KeyUp {
					m.paletteSel = (m.paletteSel - 1 + len(m.paletteItems)) % len(m.paletteItems)
				} else {
					m.paletteSel = (m.paletteSel + 1) % len(m.paletteItems)
				}
				return m, nil
			}
			m.textarea, cmd = m.textarea.Update(msg)
			cmds = append(cmds, cmd)
			return m, tea.Batch(cmds...)

		case tea.KeyPgUp:
			// At the top of the page, scrolling up means loading: the rest of a
			// long session is reached for rather than waited on, and one screenful
			// is moved through either way.
			if m.viewport.YOffset == 0 {
				m.loadOlder()
			}
			m.viewport.PageUp()
			m.stickBottom = m.viewport.AtBottom()
			return m, nil
		case tea.KeyPgDown:
			m.viewport.PageDown()
			m.stickBottom = m.viewport.AtBottom()
			return m, nil
		case tea.KeyCtrlO:
			m.toggleReasoning()
			return m, nil
		case tea.KeyCtrlT:
			m.taskPanelOpen = !m.taskPanelOpen
			return m, nil
		}

		// Both pickers carry one verb of their own: d arms a delete for the
		// highlighted row, y on the confirmation runs it, and any other
		// keystroke disarms first and then acts as it always did. "d" is
		// spent on the verb while a picker is open — filtering by that letter
		// is the rarer need, and saying so on the title line is the whole
		// disclosure.
		if m.picker != nil {
			r := ""
			if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 {
				r = string(msg.Runes)
			}
			if m.picker.pendingDel {
				if r == "y" {
					if m.picker.kind == "model" {
						m.deletePickedModel()
					} else {
						m.deletePickedSession()
					}
					return m, nil
				}
				m.picker.pendingDel = false
			} else if r == "d" {
				m.picker.pendingDel = true
				return m, nil
			}
		}

		m.textarea, cmd = m.textarea.Update(msg)
		cmds = append(cmds, cmd)
		return m, tea.Batch(cmds...)
	}

	m.textarea, cmd = m.textarea.Update(msg)
	cmds = append(cmds, cmd)
	return m, tea.Batch(cmds...)
}

// ---- commands ----

func (m *fullModel) runCommand(v string) string {
	name := v
	rest := ""
	if i := strings.IndexAny(v, " \t\n"); i >= 0 {
		name = v[:i]
		rest = strings.TrimSpace(v[i+1:])
	}
	switch name {
	case "/exit", "/quit":
		return "exit"
	case "/help":
		m.push(helpStyle.Render("Commands:") + `
  /help            show this help
  /models          pick a model from a list (d 删除, y 确认)
  /model <ref>     switch model (e.g. /model qwen/qwen-plus)
  /sessions        list, switch & delete conversations (picker; d 删除, y 确认)
  /session <id>    switch conversation by id or prefix
  /connect         add a provider interactively (id, base URL, api key, model, thinking effort)
  /reload          reload config + providers from disk
  /config          show config file location
  /theme [name]    switch colour theme: dark | light | monokai | beige | pink (bare /theme picks from a list)
  /agents          list agents
  /agent <name>    switch agent
  /new             open a new conversation in a new tab (the running one keeps going)
  /close           close this tab
  /clear           clear the screen
  /compact         summarize the older context now (frees up the window)
  /copy            copy the last reply (or: /copy all)
  /memory-export [路径]  导出本会话的用户输入与结论为文本文件（默认在工作区，不覆盖已有文件）
  /update [check]  检查新版本并自动更新（check 只检查不安装；重启后生效）
  /undo [-force]   roll back the files the last answer changed
  /redo [-force]   re-apply what /undo rolled back
  /plan [on|off]   plan-only mode: read and search, no writes until you approve
  /mode <name>     default | acceptEdits | bypassPermissions | fullAccess | plan
  /steer <text>    hand the message to the running turn instead of waiting
  /cancel [n]      drop a queued message — n lists them when left out; a steer is
                   already inside the turn and cannot be taken back
  /attach <path>   send a file or picture with the next message (/attach lists, /detach drops)
  @<skill-id>      load one skill in this turn without asking the model to pick it
                   (type @ and the choices appear above the input; ⇥ completes the one match)
  /paste           attach the image on the clipboard, or insert its text
  /select          hand drags to the terminal's own text selection (wheel and clicks still work)
  /quest [spec]    run the project to completion against .copher/spec.jsonc (Esc stops it)
  /terminal        enter terminal mode: commands run in the shell, Esc exits
  /exit            quit

Keys:
  PgUp / PgDown    scroll the conversation up / down
  mouse wheel      scroll (auto-follow resumes at the bottom); over the task panel it
                   scrolls the plan through its window instead
  mouse click      click a ✻ Thinking header to expand / collapse it (works while
                   the turn is still running)
  mouse drag       select transcript lines and copy them to the clipboard
                   (/select hands drags to the terminal; wheel and clicks still work)
  mouse right-click copy the whole block under the pointer
  question popups   ↑↓ pick · Enter confirm · Space multi-select · Esc cancel
  Ctrl+O           expand / collapse all thinking blocks
  Ctrl+T           expand / collapse the task panel (the wheel scrolls its window)
  Ctrl+S           copy the last reply to the clipboard
  Shift+Tab        cycle permission mode: ASK → EDIT → YOLO → FULL → PLAN
  Esc              interrupt / close overlays
  Alt+N            new tab (also: click the + at the end of the tab strip)
  Alt+W            close this tab (also: click its × box)
  Ctrl+→ / Ctrl+←  next / previous tab (Alt+1…9 jumps, clicking a tab switches)

  Colors and these chords can be changed in the config file ("theme" / "keys").`)
		var names []string
		for _, c := range m.app.Commands.List() {
			if _, builtIn := fullCmdDesc["/"+c.Name]; builtIn {
				continue
			}
			names = append(names, "/"+c.Name)
		}
		if len(names) > 0 {
			m.push(helpStyle.Render("Custom commands:") + "\n  " + strings.Join(names, "  ") + "\n" +
				dimStyle.Render("  write them as markdown in .copher/commands/<name>.md, then /reload"))
		}
	case "/models":
		m.openModelPicker()
	case "/model":
		if rest != "" {
			if m.sid == "" {
				// No conversation yet — the choice simply rides into the row
				// the first prompt creates.
				m.recordModel(rest)
				m.note("switched to " + rest)
				return "done"
			}
			if act, err := m.app.Sessions.Get(context.Background(), m.sid); err != nil {
				m.push(errStyle.Render("error: " + err.Error()))
			} else {
				act.SetModel(rest)
				m.recordModel(rest)
				m.note("switched to " + rest)
			}
			return "done"
		}
		m.openModelPicker()
	case "/reload":
		if err := m.reloadConfig(); err != nil {
			m.push(errStyle.Render("reload failed: " + err.Error()))
			return "done"
		}
		m.note(fmt.Sprintf("config reloaded — %d models available", len(m.app.Providers.Models())))
	case "/config":
		path, _ := config.GlobalProviderConfigPath()
		m.push(dimStyle.Render("config file: " + path + "\ncustom providers go in {\"providers\":{...}}; run /reload after editing"))
	case "/theme":
		// Colour is view state, not conversation state: it rides no session
		// and needs no busy check — a repaint is never work to interrupt.
		if rest != "" {
			m.setTheme(rest)
			return "done"
		}
		m.openThemePicker()
	case "/agents":
		var b strings.Builder
		b.WriteString(helpStyle.Render("Agents:"))
		for name, ag := range m.app.Cfg.Agents {
			if ag.Mode == "internal" {
				continue
			}
			marker := "  "
			if name == m.agent {
				marker = "▸ "
			}
			b.WriteString("\n" + marker + name + dimStyle.Render("  "+ag.Description))
		}
		m.push(b.String())
	case "/agent":
		if rest != "" {
			if m.sid == "" {
				if _, ok := m.app.Cfg.Agents[rest]; !ok {
					m.push(errStyle.Render("error: unknown agent: " + rest))
				} else {
					m.agent = rest
					m.note("switched to " + rest)
				}
				return "done"
			}
			if act, err := m.app.Sessions.Get(context.Background(), m.sid); err != nil {
				m.push(errStyle.Render("error: " + err.Error()))
			} else {
				if err := act.SetAgent(context.Background(), rest); err != nil {
					m.push(errStyle.Render("error: " + err.Error()))
				} else {
					m.agent = rest
					m.note("switched to " + rest)
				}
			}
			return "done"
		}
		var lines []string
		for n, ag := range m.app.Cfg.Agents {
			if ag.Mode == "internal" {
				continue
			}
			lines = append(lines, "  "+n)
		}
		m.push(helpStyle.Render("Usage: /agent <name>\n") + strings.Join(lines, "\n"))
	case "/session", "/sessions":
		if rest != "" {
			// accept a session id (or unique prefix) directly
			list, _, err := m.app.Sessions.List(context.Background(), "", 50, "")
			if err != nil {
				m.push(errStyle.Render("error: " + err.Error()))
				return "done"
			}
			var match []core.Session
			for _, s := range list {
				if s.ID == rest || strings.HasPrefix(s.ID, rest) {
					match = append(match, s)
				}
			}
			if len(match) == 1 {
				if m.tabs == nil && m.busy {
					m.note("回合进行中 — 先按 Esc 中断再切换")
					return "done"
				}
				lbl := match[0].Title
				if lbl == "" {
					lbl = match[0].ID
				}
				m.switchToSession(match[0].ID, lbl)
			} else if len(match) == 0 {
				m.note("no session matching " + rest)
			} else {
				m.note("ambiguous session id — " + fmt.Sprintf("%d matches", len(match)))
			}
			return "done"
		}
		m.openSessionPicker()
	case "/new":
		// With a strip, a new conversation is a new tab and the one being left
		// keeps whatever it was doing: the turn belongs to its session's actor,
		// not to this screen.
		if m.tabs != nil {
			m.tabs.newTab()
			return "done"
		}
		// The mode is user intent rather than session content, so a fresh session
		// starts where the previous one was left; the chip must not silently reset.
		// Nothing is stored yet either: like startup, the row waits for the first
		// prompt (ensureSession in startTurn), so /new alone never pollutes
		// /sessions with an empty history.
		m.sid = ""
		m.title = ""
		m.agent = m.app.Cfg.DefaultAgent
		m.model = m.app.Cfg.Model
		m.usage = core.Usage{}
		m.tasks = nil
		m.note("新会话将在第一次提问时创建")
	case "/close":
		// Close this conversation's tab. A turn it was running is not stopped by
		// it — see tabbedModel.closeTab.
		if m.tabs == nil {
			m.note("当前界面没有标签可关闭")
			return "done"
		}
		m.tabs.closeCurrent()
		return "done"
	case "/clear":
		m.messages = nil
		m.watchTail = nil
		m.clearSel()
		// The row the compaction progress is drawn into went with them.
		m.compactBlock = -1
		// And so did the page of history on screen, with the way back to the rest
		// of it: a cleared transcript is a blank screen, not a window that still
		// remembers an older conversation above its first row.
		m.histMsgs, m.histDurs, m.histConcl, m.histOld, m.histMarker = nil, nil, nil, 0, -1
	case "/compact":
		// Asking for the fold by hand, rather than waiting for the next turn to
		// find the window too small: what the footer's gauge says is full is the
		// user's business, not something to decide on their behalf.
		switch {
		case m.sid == "":
			m.note("还没有对话 — 没有可压缩的上下文")
			return "done"
		case m.compacting:
			// Compaction runs the session too, so it is checked before the busy
			// gate — the fold is what has the floor, and saying "回合进行中"
			// would name the wrong work.
			m.note("上下文正在压缩中（按 Esc 可以中止）")
			return "done"
		case m.busy:
			m.note("回合进行中 — 等它结束（Esc 中断）后再压缩")
			return "done"
		}
		act, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return "done"
		}
		if err := act.Compact(context.Background()); err != nil {
			// A session with nothing to fold up, or one a turn already owns. The
			// progress row is the runtime's to write, so nothing is shown here.
			m.note(err.Error())
			return "done"
		}
	case "/copy":
		if rest == "all" {
			m.copyTranscript()
		} else {
			m.copyLastReply()
		}
	case "/memory-export":
		m.exportMemory(rest)
	case "/update":
		m.updateArgs(rest)
	case "/undo", "/redo":
		if m.sid == "" {
			m.note("还没有对话 — 没有可撤销的回合")
			return "done"
		}
		if m.busy {
			m.note("回合进行中，先等它结束（Esc 中断）再撤销")
			return "done"
		}
		act, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return "done"
		}
		force := rest == "-force" || rest == "--force"
		var res undo.Result
		if name == "/undo" {
			res, err = act.Undo(context.Background(), force)
		} else {
			res, err = act.Redo(context.Background(), force)
		}
		word := "撤销"
		if name == "/redo" {
			word = "重做"
		}
		switch {
		case errors.Is(err, undo.ErrNothing):
			m.note("没有可" + word + "的改动了")
		case err != nil:
			m.note(err.Error())
		default:
			names := make([]string, 0, len(res.Files))
			for _, p := range res.Files {
				names = append(names, filepath.Base(p))
			}
			m.note(fmt.Sprintf("已%s %d 个文件：%s", word, len(names), strings.Join(names, ", ")))
		}
	case "/steer":
		if strings.TrimSpace(rest) == "" {
			m.note("用法：/steer 要插话的内容")
		} else {
			m.steerTurn(rest)
		}
	case "/cancel":
		m.cancelQueued(strings.TrimSpace(rest))
	case "/plan":
		on := !strings.EqualFold(strings.TrimSpace(rest), "off")
		if strings.EqualFold(strings.TrimSpace(rest), "on") {
			on = true
		}
		m.setPlan(on)
	case "/mode":
		v := strings.TrimSpace(rest)
		if v == "" {
			m.note("当前权限模式：" + modeOr(m.mode) +
				"（可选 " + strings.Join(core.Modes, " | ") + "）")
			return "done"
		}
		m.setMode(v)
	case "/jobs":
		m.jobsArgs(rest)
	case "/quest":
		m.questArgs(rest)
	case "/attach":
		m.attachArgs(rest)
	case "/detach":
		if len(m.attachments) == 0 {
			m.note("没有待发送的附件")
			return "done"
		}
		m.attachments = nil
		m.note("已清空附件")
	case "/paste":
		m.pasteFromClipboard()
	case "/select":
		if m.mouseOn {
			m.mouseOn = false
			m.clearSel()
			// Swap cell-motion (which reports drags, so the terminal hands them
			// to us) for button-event tracking: press, release and wheel still
			// arrive but drags do not, so the terminal can select text natively
			// while the wheel keeps scrolling the transcript.
			m.pendingCmd = rawTerm(mouseCellOff + mouseAnyOff + mouseButtonOn + mouseSGROn)
			m.note("已开启原生文本选择：拖拽选中归终端复制，滚轮翻阅与点击展开思考仍可用；再输 /select 恢复应用内选中")
		} else {
			m.mouseOn = true
			// Back to cell motion: drags and the wheel come to us again. All-motion
			// is deliberately not restored — its no-button reports are what flooded
			// the input parser while a turn ran.
			m.pendingCmd = tea.Sequence(rawTerm(mouseButtonOff+mouseAnyOff), tea.EnableMouseCellMotion)
			m.note("已恢复应用内拖拽选中（滚轮照旧）· /select 改用终端原生文本选择")
		}
	case "/terminal":
		// Toggle: entering hands the composer to the shell, typing /terminal
		// again takes it back. runCommand is reached from the palette and from
		// normal-mode Enter; in terminal mode Enter is intercepted earlier.
		if m.termMode {
			m.exitTerm()
		} else {
			m.enterTerm()
		}
		return "done"
	default:
		if name == "/connect" || name == "/conect" {
			m.wizard = &connectWizard{}
			m.textarea.Reset()
			m.textarea.Placeholder = m.wizard.question()
			m.note("provider setup — Esc to cancel")
			return "done"
		}
		if m.runCustomCommand(name, rest) {
			return "done"
		}
		m.note("unknown command " + name + " — type /help")
	}
	return "done"
}

// runCustomCommand expands a command defined by a markdown file and sends it as
// the turn's prompt. It reports whether the name resolved to one.
func (m *fullModel) runCustomCommand(name, args string) bool {
	cmd, ok := m.app.Commands.Get(strings.TrimPrefix(name, "/"))
	if !ok {
		return false
	}
	text, _, ok, err := m.app.Commands.Text(context.Background(), cmd.Name, args)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return true
	}
	if !ok {
		return false
	}
	// A command's frontmatter may ask for a specific persona. The switch stays
	// visible because the status line mirrors the session, not the command.
	if cmd.Agent != "" || cmd.Model != "" {
		// The command is about to run, so the conversation is about to exist:
		// making the row here is not the pollution a bare /model or /new avoids.
		if err := m.ensureSession(); err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return true
		}
		act, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return true
		}
		if cmd.Agent != "" {
			if err := act.SetAgent(context.Background(), cmd.Agent); err != nil {
				m.note("命令 " + name + " 指定的 agent 无效：" + err.Error())
			} else {
				m.agent = cmd.Agent
			}
		}
		if cmd.Model != "" {
			act.SetModel(cmd.Model)
			m.recordModel(cmd.Model)
		}
	}
	m.startTurn(text)
	return true
}

// ---- /connect wizard input ----

func validProviderID(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func (m *fullModel) wizardInput(v string) tea.Cmd {
	w := m.wizard
	echo := v
	switch w.step {
	case 0:
		if !validProviderID(v) {
			m.textarea.SetValue(v)
			return nil
		}
		w.id = strings.ToLower(v)
	case 1:
		if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
			m.textarea.SetValue(v)
			return nil
		}
		w.baseURL = strings.TrimRight(v, "/")
	case 2:
		w.apiKey = v
		if v == "" {
			echo = "(no key)"
		} else {
			echo = maskKey(v)
		}
	case 3:
		if v == "" || strings.ContainsAny(v, " \t\n") {
			return nil
		}
		w.modelID = v
	case 4:
		effort, ok := config.NormalizeReasoningEffort(v)
		if !ok {
			m.textarea.SetValue(v)
			return nil
		}
		w.effort = effort
		if effort == "" {
			echo = "thinking: model default"
		} else {
			echo = "thinking: " + effort
		}
		m.wizard = nil
		m.textarea.Placeholder = inputPlaceholder
		path, err := config.SaveProvider(app.StateDir(), w.id, w.baseURL, w.apiKey, w.modelID, w.effort, nil, nil)
		if err != nil {
			m.push(errStyle.Render("could not save provider: " + err.Error()))
			return nil
		}
		cfg2, err := loadConfig(m.cfgDir, "", "", m.dbPath, m.logLevel)
		if err == nil {
			_ = m.app.Providers.Reload(cfg2)
			m.app.Cfg = cfg2
		}
		ref := w.id + "/" + w.modelID
		m.push(dimStyle.Render("  ✓ "+ref+"\n") + "saved to " + path +
			"\n" + dimStyle.Render("switch with: ") + hintBoxStyle.Render("/model "+ref))
		return nil
	}
	m.push(dimStyle.Render("  ✓ " + echo))
	w.step++
	m.textarea.Placeholder = w.question()
	return nil
}

// ---- generic picker (models / sessions) ----

func (m *fullModel) openModelPicker() {
	var all []pickerItem
	sel := 0
	for i, mm := range m.app.Providers.Models() {
		// The row states what the model is, not its plumbing: no ctx/out
		// numbers (the footer gauge already reads the window). A config name
		// that the reference already contains is not repeated either.
		var bits []string
		if !strings.Contains(mm.Ref, mm.Name) {
			bits = append(bits, mm.Name)
		}
		if mm.ReasoningEffort != "" {
			bits = append(bits, "reasoning:"+mm.ReasoningEffort)
		} else if mm.Reasoning {
			bits = append(bits, "reasoning")
		}
		cur := mm.Ref == m.model
		if cur {
			sel = i
		}
		all = append(all, pickerItem{value: mm.Ref, label: mm.Ref, desc: strings.Join(bits, "  "), free: mm.Free, current: cur})
	}
	if len(all) == 0 {
		m.note("no models configured — run /connect to add a provider")
		return
	}
	if sel >= len(all) {
		sel = 0
	}
	m.picker = &picker{kind: "model", all: all, items: all, sel: sel}
	m.textarea.Reset()
}

// oneLine folds a value into a single overlay row: a stored title can carry
// newlines, and the picker's row-to-screen mapping counts rows, so a multi-line
// label would make the wheel and clicks point at the wrong entry.
func oneLine(s string, width int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\r", " ")), " ")
	if width > 0 && runewidth.StringWidth(s) > width {
		s = ansi.Truncate(s, width, "…")
	}
	return s
}

func (m *fullModel) openSessionPicker() {
	list, _, err := m.app.Sessions.List(context.Background(), "", 50, "")
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	var all []pickerItem
	sel := 0
	for i, s := range list {
		label := oneLine(s.Title, max(12, m.width-46))
		if strings.TrimSpace(label) == "" {
			label = "(untitled) " + s.ID
		}
		desc := fmt.Sprintf("%s@%s  %s ago  %s", s.Agent, s.Model, relTime(time.Now().UTC().Sub(s.UpdatedAt)), s.ID)
		if s.ID == m.sid {
			desc += "  ● current"
			sel = i
		}
		all = append(all, pickerItem{value: s.ID, label: label, desc: desc})
	}
	if len(all) == 0 {
		m.note("no sessions")
		return
	}
	m.picker = &picker{kind: "session", all: all, items: all, sel: sel}
	m.textarea.Reset()
}

// dbg appends a timestamped line to the file named by COPHER_TUI_DEBUG, if set.
func dbg(s string) {
	p := os.Getenv("COPHER_TUI_DEBUG")
	if p == "" {
		return
	}
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "%s %s\n", time.Now().Format("15:04:05.000"), s)
		f.Close()
	}
}

// recordModel is the single place a model the user chose becomes the default:
// the status line, the next /new session, the agent fallbacks and — across
// processes — the state file the next start reads.
func (m *fullModel) recordModel(model string) {
	m.model = model
	if model == "" {
		return
	}
	m.app.Cfg.Model = model
	saveLastModel(app.StateDir(), model)
}

func (m *fullModel) applyPicker() {
	p := m.picker
	m.picker = nil
	m.textarea.Reset()
	if p == nil || len(p.items) == 0 {
		return
	}
	it := p.items[p.sel]
	switch p.kind {
	case "model":
		if m.sid == "" {
			m.recordModel(it.value)
			m.note("switched to " + it.value)
			return
		}
		act, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return
		}
		dbg("applyPicker model: sid=" + m.sid + " value=" + it.value + " before=" + act.Meta().Model)
		act.SetModel(it.value)
		dbg("applyPicker done: after=" + act.Meta().Model)
		m.recordModel(it.value)
		m.note("switched to " + it.value)
	case "session":
		// The strip decides what switching means: raise the tab that already has
		// the conversation, reload this one if nothing is running in it, or open a
		// new tab and leave the running turn to its own screen.
		if m.tabs == nil && m.busy {
			m.note("回合进行中 — 先按 Esc 中断再切换")
			return
		}
		m.switchToSession(it.value, it.label)
	case "theme":
		m.setTheme(it.value)
	}
}

// reloadConfig rereads the config files and swaps them into the running app.
// /reload takes this path, and so does a model delete: writing the config back
// only changes the catalog once every layer has re-read it.
func (m *fullModel) reloadConfig() error {
	cfg2, err := loadConfig(m.cfgDir, "", "", m.dbPath, m.logLevel)
	if err != nil {
		return err
	}
	if err := m.app.Providers.Reload(cfg2); err != nil {
		return err
	}
	m.app.Cfg = cfg2
	applyTheme(m.app)
	applyPlaceholder(&m.textarea, cfg2.Theme.Muted)
	bindNewline(&m.textarea, cfg2.Keys)
	// The catalogs keep their own config pointer and only re-read the files, so
	// the engine and HTTP layer never see a swapped-out instance.
	m.app.Skills.Rescan()
	if m.app.Commands != nil {
		m.app.Commands.Rescan()
	}
	return nil
}

// deletePickedSession runs the /session picker's armed delete. The current
// conversation refuses: the engine, the watch loop and m.sid all point at it,
// and deleting the floor under your own feet to then fall onto a picker is
// not what "switch conversation" was ever for. Everything else goes through
// session.Manager.Delete, which stops a live actor before dropping the row.
func (m *fullModel) deletePickedSession() {
	p := m.picker
	if p == nil || p.kind != "session" || len(p.items) == 0 {
		return
	}
	p.pendingDel = false
	it := p.items[p.sel]
	if it.value == m.sid {
		m.note("当前会话不可删除 — 先 Enter 切到别的会话或 /new")
		return
	}
	if err := m.app.Sessions.Delete(context.Background(), it.value); err != nil {
		m.push(errStyle.Render("删除会话失败: " + err.Error()))
		return
	}
	// Another tab may be showing the conversation that just stopped existing.
	if m.tabs != nil {
		m.tabs.dropSID(it.value)
	}
	var keep, keepAll []pickerItem
	for _, x := range p.items {
		if x.value != it.value {
			keep = append(keep, x)
		}
	}
	for _, x := range p.all {
		if x.value != it.value {
			keepAll = append(keepAll, x)
		}
	}
	p.items, p.all = keep, keepAll
	if len(p.all) == 0 {
		m.picker = nil
		m.textarea.Reset()
		m.note("已删除会话: " + it.label + "（列表已空）")
		return
	}
	if p.sel >= len(p.items) {
		p.sel = max(0, len(p.items)-1)
	}
	m.note("已删除会话: " + it.label)
}

// deletePickedModel runs the /models picker's armed delete. The catalogue is
// config, so a row is removed by rewriting the global JSON file /connect writes
// and reloading it. A model that comes from a hand-authored .jsonc, from a
// project config or from an API key in the environment has no entry here to
// delete, and the note says so rather than pretending it went away.
func (m *fullModel) deletePickedModel() {
	p := m.picker
	if p == nil || p.kind != "model" || len(p.items) == 0 {
		return
	}
	p.pendingDel = false
	it := p.items[p.sel]
	if it.value == m.model {
		m.note("当前模型不可删除 — 先 Enter 选一个别的模型")
		return
	}
	pid, mid, _ := strings.Cut(it.value, "/")
	path, removed, err := config.RemoveModel(pid, mid)
	if err != nil {
		m.push(errStyle.Render("删除模型失败: " + err.Error()))
		return
	}
	if !removed {
		m.note(it.label + " 不在全局配置 " + path + " 中 — 来自 .jsonc、项目配置或环境变量,请手动删除后 /reload")
		return
	}
	if err := m.reloadConfig(); err != nil {
		m.push(errStyle.Render("已从 " + path + " 删除 " + it.label + ",但重载配置失败: " + err.Error()))
		return
	}
	// Rebuilt from the reloaded catalogue instead of splicing the row out: a
	// model the other config files also define has to stay on screen, because
	// it is still selectable.
	m.picker = nil
	m.openModelPicker()
	if _, still := m.app.Providers.Model(it.value); still {
		m.note(it.label + " 已从 " + path + " 移除,但仍由 .jsonc 或项目配置定义")
		return
	}
	m.note("已删除模型: " + it.label + "(已写入 " + path + ")")
}

func relTime(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// completeCommand expands the current input if it uniquely matches one command.
func (m *fullModel) completeCommand() (string, bool) {
	v := m.textarea.Value()
	if !strings.HasPrefix(v, "/") || strings.ContainsAny(v, " \t\n") {
		return "", false
	}
	var matches []string
	for _, c := range m.slashNames() {
		if strings.HasPrefix(c, v) {
			matches = append(matches, c)
		}
	}
	if len(matches) == 1 {
		return matches[0] + " ", true
	}
	return "", false
}

// skillIDRune is one character of a skill ID, and it is ASCII on purpose: a
// Chinese sentence continuing after the ID must end the mention there rather
// than swallow the next word. It has to agree with the server's scanner, or a
// completion would produce an @id the mention parser reads differently.
func skillIDRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '-' || r == '_' || r == '.'
}

// skillMention returns the @token the input ends with and the byte offset of its
// @. The boundary is the server's: an @ stuck onto an ASCII identifier is an
// email address, and the empty token after a bare @ is somebody asking what
// exists.
func skillMention(v string) (token string, at int, ok bool) {
	i := len(v)
	for i > 0 {
		r, size := utf8.DecodeLastRuneInString(v[:i])
		if !skillIDRune(r) {
			break
		}
		i -= size
	}
	if i == 0 || v[i-1] != '@' {
		return "", 0, false
	}
	if i > 1 {
		if prev, _ := utf8.DecodeLastRuneInString(v[:i-1]); skillIDRune(prev) {
			return "", 0, false
		}
	}
	return v[i:], i - 1, true
}

// skillIDs lists the installed skills a trailing @token could still become. The
// ID is the path-derived one and stays case-sensitive, because that is what the
// server looks up; the display name is matched loosely so typing @Release still
// finds the skill whose folder is release.
func (m *fullModel) skillIDs(token string) []string {
	if m.app == nil || m.app.Skills == nil {
		return nil
	}
	var out []string
	for _, s := range m.app.Skills.List() {
		id := s.ID
		if id == "" {
			id = s.Name
		}
		if token == "" ||
			strings.HasPrefix(id, token) ||
			strings.HasPrefix(strings.ToLower(s.Name), strings.ToLower(token)) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// completeSkill expands the trailing @token when exactly one skill carries it.
// A mention is the person deciding which procedure runs, so it is worth the same
// Tab a slash command gets.
func (m *fullModel) completeSkill() (string, bool) {
	token, at, ok := skillMention(m.textarea.Value())
	if !ok {
		return "", false
	}
	matches := m.skillIDs(token)
	if len(matches) != 1 {
		return "", false
	}
	return m.textarea.Value()[:at] + "@" + matches[0] + " ", true
}

// skillHint is the row shown while an @token is being typed: the choices, rather
// than a list a person has to go and read somewhere else first.
func (m *fullModel) skillHint(token string) string {
	ids := m.skillIDs(token)
	if len(ids) == 0 {
		return dimStyle.Render("没有匹配的技能 · 装好的看 `copher skills`")
	}
	if len(ids) > 6 {
		ids = ids[:6]
	}
	chips := make([]string, 0, len(ids))
	for _, id := range ids {
		chips = append(chips, "@"+id)
	}
	return addStyle.Render("技能 ") + hintBoxStyle.Render(strings.Join(chips, "  ")) + dimStyle.Render("  ⇥ 补全")
}

// cwd is the workspace the page names: the configured workdir, or the
// process's own directory when no -dir was given.
func (m *fullModel) cwd() string {
	if m.app != nil && m.app.Cfg.Workdir != "" {
		return m.app.Cfg.Workdir
	}
	wd, _ := os.Getwd()
	return wd
}

// statusPath is the directory the hint row should name. Terminal mode keeps its
// own — cd moves it there and the app's workdir does not follow, so a row that
// read the config would point somewhere the next command does not run.
func (m *fullModel) statusPath() string {
	if m.termMode {
		if m.termCwd != "" {
			return m.termCwd
		}
		return m.cwd()
	}
	return m.cwd()
}

// hintTail hangs the workspace path and the file tally off the end of a hint.
// Both used to sit at the end of the footer, and the footer is the row that runs
// out of width first — model, ctx gauge, spend, git counts and the working
// marker all claim it before anything else — so on a narrow terminal the two
// pieces that went were the ones nobody had decided to put last. The hint row
// has the room: while a turn runs it says one short sentence and when the
// session is idle it says nothing at all.
//
// What does not fit is given up from the front of the tail: the path first, then
// the tally, because the counts are the glance that decides whether to ask for a
// diff and a path is something the person already knows. The hint itself is
// never traded away — it is why the row exists, and View truncates it the way it
// always has if even that is too wide. Rows that carry a full-screen overlay's
// text (the form, the picker, the palette, a skill list), a compaction bar, a
// copy receipt or the ctx warning show no tail: those rows are the interface at
// that moment and they get the whole width.
func (m *fullModel) hintTail(hint string) string {
	sep := dimStyle.Render(" · ")
	base := []string{}
	if hint != "" {
		base = append(base, hint)
	}
	tail := []string{}
	if p := displayPath(m.statusPath()); p != "" {
		tail = append(tail, dimStyle.Render(p))
	}
	if files := m.fileStatsPiece(); files != "" {
		tail = append(tail, files)
	}
	// View cuts every single-row part one cell short of the edge (a row that
	// fills the terminal exactly trips its pending-wrap and adds a line), so the
	// budget is the same one. A model with no width set — a test, a headless
	// frame — is not trimmed at all.
	room := m.width - 1
	for drop := 0; ; drop++ {
		parts := append(append([]string{}, base...), tail[min(drop, len(tail)):]...)
		line := strings.Join(parts, sep)
		if drop >= len(tail) || room <= 0 || lipgloss.Width(line) <= room {
			return line
		}
	}
}

// liveHints returns the hint text shown above the input box.
func (m *fullModel) liveHints() string {
	if m.form != nil {
		q, _ := m.form.q()
		if len(q.Options) == 0 || m.form.typing {
			return addStyle.Render("输入答案 · Enter 提交") + dimStyle.Render("   Esc 取消")
		}
		keys := "↑↓ 选择 · Enter 确认 · Esc 取消"
		if q.Multiple {
			keys = "↑↓ 选择 · Space 勾选 · Enter 提交 · Esc 取消"
		}
		return addStyle.Render(keys)
	}
	if m.pendingPerm != nil {
		return addStyle.Render("↑↓ 选择 · Enter 确认 · y/a/n 快捷键") + dimStyle.Render("   Esc 拒绝")
	}
	if m.termMode {
		// Terminal mode gets the tail too, and gets it most: the directory is the
		// one thing that changes under it (cd), and the tally is what the model did
		// before handing the shell over.
		if m.termRun {
			return m.hintTail(errStyle.Render("⚟ TERM") +
				busyStyle.Render(" 执行中… Enter 换跑新命令 · Esc 中断"))
		}
		return m.hintTail(errStyle.Render("⚟ TERM") +
			dimStyle.Render(" 命令直达 shell · Enter 执行 · Esc 退出"))
	}
	if m.selActive && m.selStart >= 0 {
		n := max(m.selStart, m.selEnd) - min(m.selStart, m.selEnd) + 1
		return addStyle.Render(fmt.Sprintf("已选中 %d 行 · 松开鼠标即复制", n)) +
			dimStyle.Render("   拖拽复制 · 右键复制整段 · ⌃O 折叠/展开思考")
	}
	if m.wizard != nil {
		return dimStyle.Render(fmt.Sprintf("[%d/4] ", m.wizard.step+1)) + hintBoxStyle.Render(m.wizard.question())
	}
	if m.picker != nil {
		return dimStyle.Render("type to filter   ↑↓ select   Enter ok   d 删除   Esc close")
	}
	if m.paletteVisible {
		return dimStyle.Render("↑↓ select   ⇥ complete   Enter run   Esc close")
	}
	v := m.textarea.Value()
	if !strings.HasPrefix(v, "/") {
		// 光标停在一段 @token 上时，这一行属于那些能选的技能：先摊开选项，而不是
		// 让人凭记忆打 id。回合在跑时也照给——插话里点名的技能，正是这一轮最可能
		// 要用到的东西。
		if token, _, ok := skillMention(v); ok {
			return m.skillHint(token)
		}
		if m.compacting {
			// The bar itself is drawn in the transcript, where the eye already is.
			// This row keeps the short form so a compaction stays visible when the
			// conversation has been scrolled away from it, or the composer has.
			f := spinFrames[m.spinIdx%len(spinFrames)]
			return busyStyle.Render(f+" 正在压缩上下文…") +
				dimStyle.Render("  "+strconv.Itoa(m.compactPct())+"% · 进度见对话区")
		}
		if m.busy {
			// The spinner and the elapsed counter moved to the footer's ● working
			// marker, where the eye already rests while a turn runs. The hint row
			// keeps only what the keys can do mid-turn, and the workspace with the
			// file tally after it (see hintTail) — a turn touching files is exactly
			// when the count is worth watching.
			return m.hintTail(dimStyle.Render("Esc 中断 · 点击或 ⌃O 折叠/展开思考"))
		}
		if m.selHold && m.selStart >= 0 {
			// The copied rows are still inverted on screen; this line says what
			// the highlight is instead of only counting what went to the
			// clipboard, and how to take it down.
			n := max(m.selStart, m.selEnd) - min(m.selStart, m.selEnd) + 1
			taken := "已复制到剪贴板"
			if strings.HasPrefix(m.copyHint, "复制失败") {
				taken = m.copyHint
			}
			return addStyle.Render(fmt.Sprintf("已选中 %d 行 · %s", n, taken)) +
				dimStyle.Render("   任意键或点击取消选中")
		}
		if m.copyHint != "" && time.Since(m.copyAt) < 6*time.Second {
			return addStyle.Render("✓ " + m.copyHint)
		}
		// A window that is nearly full is worth saying out loud while the composer
		// is idle: the compaction it forces happens when the next turn starts, where
		// the user would otherwise see only a wait before the first token. The line
		// is the engine's own, not 100% — past it the runtime has stopped taking
		// questions as they are, and asking a person to read a gauge that still says
		// 96% as "room left" is how the wait gets blamed on something else.
		if p := m.contextPct(); m.contextOccupancy() >= m.foldLine() {
			return busyStyle.Render("ctx 已用 "+strconv.Itoa(p)+"%") +
				dimStyle.Render("  ·  /compact 压缩上下文，腾出可用窗口")
		}
		// The idle row has no affordance to advertise any more — the copy/select
		// hints were noise on every transcript — but it is not empty: the workspace
		// and the session's file tally ride here, where a narrow terminal still has
		// the width for them. A session that has touched no files shows the path
		// alone, and View turns a path-less frame into a blank row.
		return m.hintTail("")
	}
	if i := strings.IndexAny(v, " \t\n"); i >= 0 {
		name, rest := v[:i], strings.TrimSpace(v[i+1:])
		switch name {
		case "/model":
			var refs []string
			for _, mm := range m.app.Providers.Models() {
				if rest == "" || strings.Contains(strings.ToLower(mm.Ref), strings.ToLower(rest)) {
					refs = append(refs, mm.Ref)
				}
				if len(refs) >= 6 {
					break
				}
			}
			if len(refs) == 0 {
				return dimStyle.Render("no match — /models")
			}
			return dimStyle.Render("→ ") + hintBoxStyle.Render(strings.Join(refs, "  "))
		case "/agent":
			var names []string
			for n, ag := range m.app.Cfg.Agents {
				if ag.Mode == "internal" {
					continue
				}
				if rest == "" || strings.HasPrefix(strings.ToLower(n), strings.ToLower(rest)) {
					names = append(names, n)
				}
			}
			if len(names) == 0 {
				return dimStyle.Render("no match — /agents")
			}
			return dimStyle.Render("→ ") + hintBoxStyle.Render(strings.Join(names, "  "))
		}
		return ""
	}
	var matches []string
	for _, c := range m.slashNames() {
		if strings.HasPrefix(c, v) {
			matches = append(matches, c)
		}
	}
	if len(matches) == 0 {
		return dimStyle.Render("no such command")
	}
	if len(matches) > 8 {
		matches = matches[:8]
	}
	return dimStyle.Render("→ ") + hintBoxStyle.Render(strings.Join(matches, "  ")) + dimStyle.Render("  ⇥ complete")
}

// ---- turn streaming ----

// syncBusy makes the tab's mirror agree with the session. Busy is a property of
// the actor — a run it is holding — and the tab only draws it; letting the tab's
// own last turn decide it is what let a queued run keep working while Esc and the
// composer both believed the conversation was idle.
func (m *fullModel) syncBusy(busy bool) {
	if m.busy == busy {
		return
	}
	m.busy = busy
	if busy {
		// A run this page never watched has no start time of its own on screen.
		m.turnStart = time.Now()
	}
	m.render()
}

// steerTurn hands the message to the turn already running. The engine folds it
// into the conversation at the next step boundary, so the model reads it without
// waiting for the current answer to finish.
func (m *fullModel) steerTurn(text string) {
	if rest, fired := m.interceptInstantSkills(text); fired {
		if rest == "" {
			return
		}
		text = rest
	}
	// Whether there is a turn to steer is the actor's answer, not the mirror's:
	// a run picked up from the queue, a compaction or a round started elsewhere
	// all make this a steer even though no startTurn on this page ran. Asking the
	// mirror instead queued the message behind the very work it was meant to
	// redirect, which reads exactly like the interjection going nowhere.
	var act *session.Actor
	if m.sid != "" {
		a, err := m.app.Sessions.Get(context.Background(), m.sid)
		if err != nil {
			m.push(errStyle.Render("error: " + err.Error()))
			return
		}
		act = a
	}
	if act == nil || act.Idle() {
		m.startTurn(text)
		return
	}
	m.syncBusy(true)
	p := core.Prompt{ID: fmt.Sprintf("prm_%d", time.Now().UnixNano()), Text: text,
		Delivery: "steer", Attachments: m.attachments}
	if err := act.Prompt(context.Background(), p); err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	m.attachments = nil
	m.stickBottom = true
	// The interjection lands in the transcript as what it is: a user message at
	// the point the person spoke. The running turn's live trail draws after the
	// transcript (View), so the work passes this line and keeps arriving below
	// it instead of the line sitting under content that never moves past it.
	// The wait itself is said by the waiting area, which survives the turn.
	m.push(userStyle.Render("You ›") + " " + m.echoTurn(text))
	m.refreshPending()
}

// cancelQueued takes one prompt back out of the queue waiting behind the
// running turn. An interjection is never in it: /steer has already handed that
// to the turn, and the runtime is reading it or has read it — there is nothing
// left to withdraw, which is why the waiting panel words the two apart.
func (m *fullModel) cancelQueued(arg string) {
	if m.sid == "" {
		m.note("还没有对话 — 没有可撤销的排队消息")
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		m.note(err.Error())
		return
	}
	queue, steers := act.Inbox(), act.Steers()
	if len(queue) == 0 {
		if len(steers) > 0 {
			m.note("没有排队中的消息；插话已经交给当前回合，撤不回")
		} else {
			m.note("没有排队中的消息")
		}
		return
	}
	if arg == "" {
		// The number is the only way to point at one of them, so the list has to
		// show it before it can be used.
		lines := make([]string, 0, len(queue)+1)
		lines = append(lines, dimStyle.Render("排队中的消息（/cancel <序号> 撤销）："))
		for i, p := range queue {
			lines = append(lines, fmt.Sprintf("  %d. %s", i+1, oneline(p.Text)))
		}
		m.push(strings.Join(lines, "\n"))
		return
	}
	idx := -1
	if n, convErr := strconv.Atoi(arg); convErr == nil && n >= 1 && n <= len(queue) {
		idx = n - 1
	} else {
		for i, p := range queue {
			if p.ID == arg || strings.HasPrefix(p.ID, arg) {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		m.note("找不到排队中的消息：" + arg + "（/cancel 列出序号）")
		return
	}
	if !act.CancelQueued(queue[idx].ID) {
		// A turn that started in the meantime already took it; the queue is what
		// says so, and the panel has to agree with it.
		m.note("这条已经被回合读走了，撤不回")
		m.refreshPending()
		return
	}
	m.note(fmt.Sprintf("已撤销排队的第 %d 条：%s", idx+1, oneline(queue[idx].Text)))
	m.refreshPending()
}

// oneline is what a row of the frame shows of text that was typed over several
// lines: the whole thing, on one row.
func oneline(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ensureSession creates the conversation on first use. A window that opens,
// reads its history and closes again must not leave an empty row behind, so
// startup and /new keep sid empty until there is something to ask; the row
// then appears the moment the first prompt is about to run.
func (m *fullModel) ensureSession() error {
	if m.sid != "" {
		return nil
	}
	in := session.CreateInput{Agent: m.agent, Model: m.model, Mode: modeOr(m.mode)}
	meta, err := m.app.Sessions.Create(context.Background(), in)
	if err != nil {
		return err
	}
	m.sid = meta.ID
	m.watchSession()
	return nil
}

func (m *fullModel) startTurn(text string) {
	dbg(fmt.Sprintf("startTurn enter: sid=%s busy=%v text=%q", m.sid, m.busy, text))
	m.stickBottom = true
	// An instant mention is answered here, in parallel, before the busy gate:
	// "no reaction" while a turn runs was this message being dropped on the
	// floor. Whatever text remains continues as a normal send.
	if rest, fired := m.interceptInstantSkills(text); fired {
		if rest == "" && len(m.attachments) == 0 {
			return
		}
		text = rest
	}
	m.push(m.echoTurn(text))
	// The gate reads the session before it reads the mirror. A mirror stuck on
	// busy would refuse to send to an idle conversation, and one stuck on idle
	// would start a second turn nobody can see behind a run that is still
	// going — the second one being what made Esc and the composer lie.
	if m.sid != "" {
		if act, err := m.app.Sessions.Get(context.Background(), m.sid); err == nil {
			if act.Idle() && m.busy {
				m.syncBusy(false)
			} else if !act.Idle() && !m.busy {
				m.syncBusy(true)
			}
		}
	}
	if m.busy {
		m.note("回合进行中 — 等待、按 Esc 中断，或用 /steer 把这句话插进当前回合")
		return
	}
	if err := m.ensureSession(); err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	sub, replay, ok := act.Subscribe(act.BusLast())
	dbg(fmt.Sprintf("startTurn subscribe: ok=%v busLast=%d replay=%d", ok, act.BusLast(), len(replay)))
	if !ok {
		m.push(errStyle.Render("could not subscribe to session events"))
		return
	}
	p := core.Prompt{ID: fmt.Sprintf("prm_%d", time.Now().UnixNano()), Text: text,
		Attachments: m.attachments}
	dbg("startTurn prompting: " + p.ID)
	if err := act.Prompt(context.Background(), p); err != nil {
		act.Unsubscribe(sub)
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	m.attachments = nil
	m.busy = true
	m.turnStart = time.Now()
	m.spinIdx = 0
	m.liveTrail = nil
	m.liveDefault = true
	m.liveOpens = nil
	go watchTurn(m.prog, act, sub)
}

func watchTurn(prog msgSink, act *session.Actor, sub *event.Sub) {
	defer act.Unsubscribe(sub)
	// sid tags everything this watcher emits: with several conversations open,
	// it is what keeps an answer in the tab whose session produced it.
	sid := act.ID()
	// 16ms paces the screen; the reveal counters below pace the words. A burst
	// that lands in one network read (DashScope delivers thinking-mode answers
	// in blocks of a few lines) is drip-fed across frames instead of being
	// painted as one wall of text.
	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()

	lastMsgErr := ""
	dirty := false

	// Per-message timeline: one turn can contain several assistant steps
	// (reasoning → text → tool calls → …). Keeping each message's content in
	// its own slot means tool lines survive across steps and the final block
	// shows the whole activity trail instead of only the last text.
	// Tools are kept as structured parts so the live view can animate a
	// spinner in front of still-running calls and show final durations.
	type step struct {
		reason   string
		reasonT0 time.Time // first reasoning delta, for the "thought for Ns" label
		reasonT1 time.Time // last reasoning delta
		text     string
		tools    []*core.ToolPart
	}
	var order []string
	steps := map[string]*step{}
	getStep := func(id string) *step {
		if id == "" {
			id = "?"
		}
		s, ok := steps[id]
		if !ok {
			s = &step{}
			steps[id] = s
			order = append(order, id)
		}
		return s
	}

	// The screen shows a revealed prefix of each step's reasoning and text, not
	// whatever has arrived: revReason/revText count runes already painted per
	// message. ending parks the final handoff until the prefixes have caught up,
	// so even a turn that finishes faster than the flush cadence plays its
	// thinking out instead of hanging the whole block on screen at once.
	revReason := map[string]int{}
	revText := map[string]int{}
	ending := false
	endErr := ""

	// spin counts animation ticks; the ticker advances it and re-flushes
	// while any tool is still running so the spinner keeps turning.
	spin := 0
	spinN := 0
	frame := func() string { return spinFrames[spin%len(spinFrames)] }
	hasRunning := func() bool {
		for _, id := range order {
			for _, t := range steps[id].tools {
				if t.State != core.StateDone && t.State != core.StateError {
					return true
				}
			}
		}
		return false
	}
	reasonDur := func(s *step) string {
		if s.reasonT0.IsZero() {
			return ""
		}
		end := s.reasonT1
		if end.IsZero() {
			end = time.Now()
		}
		d := end.Sub(s.reasonT0)
		if d < time.Second {
			return ""
		}
		return fmt.Sprintf("for %.0fs", d.Seconds())
	}

	// reveal advances one field's shown prefix by max(6, gap/12) runes per
	// frame: a token-at-a-time stream keeps its native rhythm (6 runes a frame
	// is faster than they arrive), a burst closes its gap geometrically in well
	// under a second. The counters only grow, so a snapshot arriving through
	// refreshFromMessage can lengthen the full text but never regress what is
	// already on screen.
	reveal := func(m map[string]int, id string, full string) string {
		r := []rune(full)
		shown := m[id]
		if shown >= len(r) {
			return full
		}
		gap := len(r) - shown
		step := gap / 12
		if step < 6 {
			step = 6
		}
		if step > gap {
			step = gap
		}
		m[id] = shown + step
		return string(r[:m[id]])
	}
	pending := func() bool {
		for _, id := range order {
			s := steps[id]
			if revReason[id] < len([]rune(s.reason)) || revText[id] < len([]rune(s.text)) {
				return true
			}
		}
		return false
	}

	// segs builds the ordered activity trail with full-fidelity text: reasoning
	// is kept intact (never tail-truncated) so it can be collapsed and expanded
	// later without losing the model's thinking, and the UI quotes and wraps it at
	// the viewport width — which is what keeps every row behind the │ border.
	// liveSubs tracks each running child session's latest activity, keyed by its
	// session id. It is deliberately not part of any Message: the deltas were never
	// persisted, and a feed that grew with the child's speech would stretch the
	// frame on every token.
	type subFeed struct {
		callID string
		agent  string
		text   string
		tool   string
		// toolState is kept apart from the name because the row is assembled at
		// draw time: the mark in front says whether the child is inside the call
		// or past it, and a done mark folded into the name would be a word to
		// colour rather than the mark itself.
		toolState string
		// wait is what the child is stopped for, in the person's words: a child
		// parked on an approval is not working, and saying so is the difference
		// between a delegation that looks slow and one that looks abandoned.
		wait string
	}
	var liveMu sync.Mutex
	liveSubs := map[string]*subFeed{}
	liveLines := func(callID, spin string) []string {
		liveMu.Lock()
		defer liveMu.Unlock()
		var out []string
		for _, f := range liveSubs {
			if f.callID != callID {
				continue
			}
			head := dimStyle.Render("│ " + f.agent + " ")
			if f.wait != "" {
				// The wait outranks whatever the child said last: it is the reason
				// nothing else is moving, and the session id travels with it
				// because that is where the answer has to be given.
				out = append(out, "    "+busyStyle.Render("│ "+f.agent+" "+f.wait))
				continue
			}
			if f.tool != "" {
				// A tool call the child is inside reads as a tool row of the
				// same family colour the parent's own rows use, and wears the
				// same mark in front: turning while the child is in the call,
				// green once it is out. One ⚙, on the name only — the parent's
				// row is the only other place the glyph appears, and this line
				// sits directly under it.
				state := f.toolState
				if state == "" {
					state = core.StateRunning
				}
				out = append(out, "    "+head+toolGlyph(state, spin)+" "+
					toolLabel(f.tool))
				continue
			}
			what := f.text
			if what == "" {
				continue
			}
			r := []rune(what)
			if len(r) > 60 {
				what = "…" + string(r[len(r)-60:])
			}
			out = append(out, "    "+head+dimStyle.Render(what))
		}
		sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
		return out
	}

	// noteSub folds one child delta into its feed and says whether the frame has
	// anything new to show. The caller holds liveMu, and this answers by return
	// rather than with the `continue` the switch used to reach for: that continue
	// skipped the unlock, so the first delta carrying nothing worth showing left
	// every child feed after it locked out of the screen.
	noteSub := func(d core.SubagentDelta, payload map[string]any) bool {
		f := liveSubs[d.SessionID]
		if f == nil {
			f = &subFeed{callID: d.RootCallID, agent: d.Agent}
			liveSubs[d.SessionID] = f
		}
		switch d.Kind {
		case "tool":
			name, _ := payload["tool"].(string)
			state, _ := payload["state"].(string)
			if name == "" {
				return false
			}
			// The delta that says a child's tool finished arrives as the same
			// kind ("tool") with state done, so the running line needs no
			// separate end event: recording the state it carries is enough.
			f.tool, f.toolState = name, state
		case "waiting":
			what, _ := payload["kind"].(string)
			summary, _ := payload["summary"].(string)
			ask := "在等你回答"
			if what == "permission" {
				ask = "在等你批准"
			}
			if r := []rune(summary); len(r) > 40 {
				summary = string(r[:40]) + "…"
			}
			if summary != "" {
				ask += "：" + summary
			}
			// The answer can be given right here — the relay above this line
			// raises the panel — and /sessions <id> still opens the child itself.
			f.wait = ask + "（本窗口弹窗可答，或 /sessions " + d.SessionID + "）"
		case "resumed":
			f.wait = ""
		default:
			field, _ := payload["field"].(string)
			delta, _ := payload["delta"].(string)
			if delta == "" || (field != "text" && field != "reasoning") {
				return false
			}
			f.text += delta
			if r := []rune(f.text); len(r) > 400 {
				f.text = string(r[len(r)-400:])
			}
		}
		return true
	}

	// While the turn is still running the tool lines carry the spinner frame and
	// reasoning has no final duration yet.
	segs := func(active bool) []turnSeg {
		var out []turnSeg
		frameArg := ""
		if active {
			frameArg = frame()
		}
		for _, id := range order {
			s := steps[id]
			if s.reason != "" {
				rt := s.reason
				if active {
					rt = reveal(revReason, id, s.reason)
				}
				// The clock runs while the thought does too: a reasoning block
				// that grows for minutes without a number looks indistinguishable
				// from one stuck on its first token. reasonT1 moves with every
				// delta, so a finished thought keeps the duration it ended with.
				out = append(out, turnSeg{kind: "reason", text: rt, meta: reasonDur(s)})
			}
			if s.text != "" {
				tx := s.text
				if active {
					tx = reveal(revText, id, s.text)
				}
				out = append(out, turnSeg{kind: "text", text: tx})
			}
			for _, t := range s.tools {
				out = append(out, turnSeg{kind: "tool", text: toolLine(t, frameArg), state: t.State})
				// A running subagent gets one live line under its card: the child's
				// latest activity, not its transcript. More would grow the frame
				// height as the child talks, which is the one thing the layout
				// cannot tolerate.
				if t.Name == "subagent" && t.State != core.StateDone && t.State != core.StateError {
					for _, l := range liveLines(t.CallID, frameArg) {
						out = append(out, turnSeg{kind: "tool", text: l})
					}
				}
			}
		}
		return out
	}
	lastFlush := time.Time{}
	flush := func() {
		if ss := segs(true); len(ss) > 0 {
			prog.Send(streamMsg{segs: ss, sid: sid})
		}
		dirty = false
		lastFlush = time.Now()
	}
	finishReal := func(errMsg string) {
		dbg(fmt.Sprintf("watchTurn finish: err=%q segs=%d", errMsg, len(segs(false))))
		prog.Send(turnDoneMsg{errMsg: errMsg, usage: act.Meta().Usage, segs: segs(false), sid: sid})
	}
	// finish defers the handoff to the ticker: once the turn is over the reveal
	// counters keep being advanced each frame, and only when the whole streamed
	// text has been played out does finishReal deliver the final full-fidelity
	// segs. The handoff itself is unchanged — segs(false) ignores the counters.
	finish := func(errMsg string) {
		ending = true
		if endErr == "" {
			endErr = errMsg
		}
	}

	refreshFromMessage := func(msg *core.Message) {
		if msg == nil {
			return
		}
		s := getStep(msg.ID)
		var texts, reasons []string
		var tl []*core.ToolPart
		for _, p := range msg.Parts {
			if p == nil {
				continue
			}
			switch p.Type {
			case core.PartText:
				if strings.TrimSpace(p.Text) != "" {
					texts = append(texts, p.Text)
				}
			case core.PartReasoning:
				if strings.TrimSpace(p.Text) != "" {
					reasons = append(reasons, p.Text)
				}
			case core.PartTool:
				if p.Tool == nil {
					continue
				}
				cp := *p.Tool
				tl = append(tl, &cp)
			}
		}
		// Snapshot saves can lag behind live deltas; only overwrite when the
		// saved copy is at least as long, so streamed tails never regress.
		if j := strings.Join(texts, "\n\n"); len(j) >= len(s.text) {
			s.text = j
		}
		if j := strings.Join(reasons, "\n\n"); len(j) >= len(s.reason) {
			if !s.reasonT0.IsZero() && j != s.reason {
				s.reasonT1 = time.Now()
			}
			s.reason = j
		}
		if len(tl) > 0 {
			s.tools = tl
		}
		if msg.Error != "" {
			lastMsgErr = msg.Error
		}
		dirty = true
	}

	for {
		select {
		case ev, open := <-sub.C:
			dbg("watchTurn event: " + string(ev.Type))
			if !open {
				// An external teardown closed the subscription; nobody is left
				// to watch the playback, so hand off in full straight away.
				finishReal(lastMsgErr)
				return
			}
			switch ev.Type {
			case core.EvPartDelta:
				d, _ := ev.Data.(map[string]any)
				field, _ := d["field"].(string)
				delta, _ := d["delta"].(string)
				mid, _ := d["messageID"].(string)
				if delta == "" {
					continue
				}
				s := getStep(mid)
				switch field {
				case "text":
					first := s.text == ""
					s.text += delta
					// The first token of an answer is a phase change, not a
					// continuation: the reply header and its first words go on
					// screen on the spot instead of waiting out the tick.
					if first {
						flush()
						continue
					}
				case "reasoning":
					first := s.reason == ""
					if s.reasonT0.IsZero() {
						s.reasonT0 = time.Now()
					}
					s.reasonT1 = time.Now()
					s.reason += delta
					// Same for the start of a thinking step: the spinner line
					// appears with the first token, not one beat later.
					if first {
						flush()
						continue
					}
				default:
					continue
				}
				dirty = true
			// A call stops waiting on an ephemeral delta and nothing else: the engine
			// writes the durable copy of the message only when the call finishes (its
			// begin/apply pair in internal/agent/tools.go says so), so the message
			// refreshFromMessage reads still calls a running subagent "queued" for
			// the whole of its life. Without this case the one line that proves the
			// child is working — the card's own state — never changes.
			case core.EvToolDelta:
				d, _ := ev.Data.(map[string]any)
				state, _ := d["state"].(string)
				if state != core.StateRunning {
					// A finish arrives with the durable message, which also carries
					// the real end time; the delta alone would guess at the duration.
					continue
				}
				mid, _ := d["messageID"].(string)
				callID, _ := d["callID"].(string)
				changed := false
				for _, t := range getStep(mid).tools {
					if t.CallID != callID {
						continue
					}
					if t.State != core.StateRunning {
						t.State = core.StateRunning
						if t.StartedAt.IsZero() {
							t.StartedAt = time.Now().UTC()
						}
						changed = true
					}
					break
				}
				// A state change is a phase change: the card turns from 待执行 to a
				// spinning line on the spot, the way a reply's first token does.
				if changed {
					flush()
					continue
				}
				dirty = true
			case core.EvSubagentDelta:
				d, _ := ev.Data.(core.SubagentDelta)
				// A grandchild's delta arrives wrapped, so unwrap to the innermost
				// step: one line per session at any depth, no rows growing with the
				// nesting.
				for d.Kind == "subagent" {
					inner, ok := d.Payload.(core.SubagentDelta)
					if !ok {
						break
					}
					d = inner
				}
				payload, _ := d.Payload.(map[string]any)
				if d.SessionID == "" {
					continue
				}
				if payload == nil && d.Kind != "resumed" {
					continue
				}
				// The relay line in the feed tells; the panel answers. A child
				// parked on an approval is the one wait the person can end from
				// here, so the request walks into this screen instead of being a
				// sentence about a screen nobody has open.
				switch d.Kind {
				case "waiting":
					if k, _ := payload["kind"].(string); k == "permission" {
						if rid, _ := payload["requestID"].(string); rid != "" {
							prog.Send(relayPermMsg{sid: sid, childSID: d.SessionID, agent: d.Agent, requestID: rid})
						}
					}
				case "resumed":
					prog.Send(relayPermResolvedMsg{sid: sid, childSID: d.SessionID})
				}
				liveMu.Lock()
				seen := noteSub(d, payload)
				liveMu.Unlock()
				if !seen {
					continue
				}
				dirty = true
			case core.EvMessageUpdated:
				msg, _ := ev.Data.(*core.Message)
				if msg != nil && msg.Role == core.RoleAssistant {
					refreshFromMessage(msg)
				}
			case core.EvPermissionRequested:
				if req, ok := ev.Data.(core.PermissionRequest); ok {
					prog.Send(permMsg{req: req, sid: sid})
				}
			case core.EvFormCreated:
				switch f := ev.Data.(type) {
				case *core.Form:
					if f != nil {
						prog.Send(formMsg{form: *f, sid: sid})
					}
				case core.Form:
					prog.Send(formMsg{form: f, sid: sid})
				}
			case core.EvSessionUpdated:
				// The engine accounts every model request, and a turn makes several:
				// tool results land at step boundaries, the window fills there, and
				// the fold that answers for it fires there. Forwarding the reading
				// mid-turn is what keeps the footer's gauge from telling the story of
				// the previous turn — a 30% bar over a transcript that says
				// 正在压缩上下文 is the gauge being read as a decoration rather than a
				// measurement. turnDoneMsg brings the same struct at the end, so the
				// two paths agree by construction.
				if u, ok := usageFromEvent(ev.Data); ok {
					prog.Send(usageMsg{usage: u, sid: sid})
				}
			case core.EvCompactionStarted:
				// The live progress row in the transcript carries what these lines
				// used to say, and the completion rewrites that same row.
				prog.Send(compactMsgFromEvent(ev.Data, true, sid))
			case core.EvCompactionCompleted:
				prog.Send(compactMsgFromEvent(ev.Data, false, sid))
			case core.EvTaskUpdated:
				if t, ok := taskFromEvent(ev.Data); ok {
					prog.Send(taskMsg{task: t, sid: sid})
				}
			case core.EvNotice:
				d, _ := ev.Data.(map[string]any)
				level, _ := d["level"].(string)
				note, _ := d["message"].(string)
				// A notice with a body belongs to the idle watcher, which shows it
				// as a durable block; showing it twice would be noise.
				if body, _ := d["body"].(string); body != "" {
					continue
				}
				if note != "" {
					txt := dimStyle.Render("⚠ " + note)
					if level != "warn" && level != "info" {
						txt = errStyle.Render("⚠ " + note)
					}
					prog.Send(noticeMsg{text: txt, sid: sid})
				}
			case core.EvTurnFailed:
				d, _ := ev.Data.(map[string]any)
				e, _ := d["error"].(string)
				if e == "" {
					e = lastMsgErr
				}
				if !act.Idle() {
					// A prompt already in the queue took over the moment this run
					// failed; the session never went idle and this subscription is
					// the only one the new turn's events have. Trading that for an
					// error line would leave the work running with no screen.
					lastMsgErr = e
					dirty = true
					continue
				}
				finish(e)
			case core.EvSessionIdle:
				if !act.Idle() {
					// This run ended, but the session did not: finishRun starts the
					// next queued prompt on the same subscription. Handing off here
					// is how a turn kept executing behind a page that had called it
					// over — and how Esc, gated on that page's mirror, stopped
					// reaching it.
					dirty = true
					continue
				}
				finish(lastMsgErr)
			}
		case <-ticker.C:
			// The spinner turns at ~10fps, not once per 16ms tick, and a tick
			// only repaints when something actually moved: a full transcript
			// rebuild every 16ms for a slowly turning glyph is what saturated
			// the event loop while a tool ran, and the input queue paid for it.
			spinN++
			frameChanged := spinN%6 == 0
			if frameChanged {
				spin++
			}
			if (dirty || pending() || (frameChanged && hasRunning())) &&
				time.Since(lastFlush) >= 30*time.Millisecond {
				flush()
			}
			// The turn is over, but the screen still owes the reader whatever
			// the reveal counters have not painted yet.
			if ending && !pending() {
				// The idle that armed this handoff may have been followed by a
				// queued prompt starting before this frame. The actor is asked
				// again at the last moment so the handoff cannot outlive the
				// session it was about.
				if !act.Idle() {
					ending = false
					continue
				}
				finishReal(endErr)
				return
			}
		case <-time.After(30 * time.Minute):
			finishReal("turn timed out")
			return
		}
	}
}

// ---- rendering ----

// toggleReasoning expands or collapses every reasoning block at once, the single
// keystroke a click deliberately is not. It overrules the per-block choices of a
// turn still running, and blocks created after it inherit the new preference.
func (m *fullModel) toggleReasoning() {
	m.expandReason = !m.expandReason
	m.liveDefault = m.expandReason
	m.liveOpens = nil
	for i := range m.messages {
		if m.messages[i].isReason {
			m.messages[i].open = m.expandReason
		}
	}
	m.render()
}

// liveReasonOpen is how the trail's nth thought draws: what the pointer put
// there if it has been there, the turn's default if it has not.
func (m *fullModel) liveReasonOpen(n int) bool {
	if v, ok := m.liveOpens[n]; ok {
		return v
	}
	return m.liveDefault
}

// toggleLiveReason folds the trail's nth thought and only that one. Thoughts the
// pointer never landed on keep following the turn's default, which is what keeps
// a fold of the third one from deciding the fate of the first two.
func (m *fullModel) toggleLiveReason(n int) {
	if n < 0 {
		return
	}
	if m.liveOpens == nil {
		m.liveOpens = make(map[int]bool)
	}
	m.liveOpens[n] = !m.liveReasonOpen(n)
}

// applyTrailOpens gives a finished turn's thinking blocks the folding the pointer
// put on them while the turn was still running. The trail can hand over more
// thoughts than the screen ever showed (the last flush may add a step nobody saw
// stream in), and those take the default rather than a stale ordinal.
func applyTrailOpens(blocks []tb, opens map[int]bool, def bool) {
	n := 0
	for i := range blocks {
		if !blocks[i].isReason {
			continue
		}
		if v, ok := opens[n]; ok {
			blocks[i].open = v
		} else {
			blocks[i].open = def
		}
		n++
	}
}

// viewportScreenTop is the row the transcript starts on when View has not run
// yet (rule, status bar, rule, blank line above it).
const viewportScreenTop = 4

// contentLineAt maps a mouse row to a line of the rendered transcript, or -1
// when the pointer is outside the transcript.
func (m *fullModel) contentLineAt(screenY int) int {
	rel := screenY - m.lineTop()
	if rel < 0 {
		return -1
	}
	ln := m.viewport.YOffset + rel
	if ln < 0 || ln >= len(m.plainLines) {
		return -1
	}
	return ln
}

// visibleLineAt is contentLineAt for the end of a drag: releasing below the last
// line of content means "select to the end", so it clamps there instead of being
// rejected.
func (m *fullModel) visibleLineAt(screenY int) int {
	if ln := m.contentLineAt(screenY); ln >= 0 {
		return ln
	}
	if len(m.plainLines) == 0 || screenY < m.lineTop() {
		return -1
	}
	return len(m.plainLines) - 1
}

// dragScroll pulls the transcript under a drag that has reached the top or the
// bottom edge of its window, and answers with the line the pointer now selects.
// A resumed session's history is longer than the screen, and a drag stopped at
// that edge: without pulling the rows by it, the ones out of view cannot be
// selected at all.
func (m *fullModel) dragScroll(screenY int) (int, bool) {
	top := m.lineTop()
	bottom := top + m.viewport.Height - 1
	if m.viewport.Height <= 0 || len(m.plainLines) == 0 || screenY < top || screenY > bottom {
		return 0, false
	}
	rel := screenY - top
	atBottom := screenY == bottom && m.viewport.YOffset+m.viewport.Height < len(m.plainLines)
	atTop := screenY == top && m.viewport.YOffset > 0
	if !atBottom && !atTop {
		return 0, false
	}
	// The drag owns the window now: auto-follow would snap it back to the bottom
	// on the next chunk and pull the rows out from under the pointer.
	m.stickBottom = false
	if atBottom {
		m.viewport.ScrollDown(1)
	} else {
		m.viewport.ScrollUp(1)
	}
	return m.viewport.YOffset + rel, true
}

func (m *fullModel) lineTop() int {
	if m.vpTop > 0 {
		return m.vpTop
	}
	return viewportScreenTop
}

// dragLineAt is contentLineAt for the start of a drag. Pressing below the
// last content row is still inside the transcript — a session with a short
// history shows a screen of empty space under its few lines, and a drag
// starting there wanted to select exactly those. So the row is clamped to the
// end of the content. Above the viewport, or below it (the composer, the
// footer), the pointer is not in the transcript and nothing starts.
func (m *fullModel) dragLineAt(screenY int) int {
	if ln := m.contentLineAt(screenY); ln >= 0 {
		return ln
	}
	top := m.lineTop()
	if screenY < top || len(m.plainLines) == 0 {
		return -1
	}
	if m.viewport.Height > 0 && screenY >= top+m.viewport.Height {
		return -1
	}
	return len(m.plainLines) - 1
}

// clickAtLine toggles the one thinking block the clicked line belongs to — the
// same answer whether the turn is still streaming or long in the history.
func (m *fullModel) clickAtLine(line int) {
	for _, r := range m.ranges {
		if !r.isReason || line < r.start || line > r.end {
			continue
		}
		switch {
		case r.idx == liveReasonIdx:
			m.toggleLiveReason(r.reason)
		case r.idx >= 0 && r.idx < len(m.messages):
			m.messages[r.idx].open = !m.messages[r.idx].open
		}
		m.render()
		return
	}
}

// copyBlockAt copies the whole block under the pointer. For a reasoning block
// the visible rows are the wrong answer when it is collapsed — a header and a
// "… +N rows" stub — so the raw thinking text is copied instead. And a block
// list is never complete coverage of the screen: the welcome panel belongs to
// no range, so a right-click outside every block copies the whole transcript
// rather than doing nothing.
func (m *fullModel) copyBlockAt(line int) {
	if line < 0 {
		return
	}
	for _, r := range m.ranges {
		if line < r.start || line > r.end {
			continue
		}
		if r.isReason {
			if body := strings.TrimRight(m.reasonBody(r), " \t\n"); body != "" {
				m.setClipboard(body, fmt.Sprintf("已复制整段思考（%d 行）到剪贴板", strings.Count(body, "\n")+1))
				return
			}
		}
		m.copyLines(r.start, r.end, false)
		return
	}
	m.copyLines(0, len(m.plainLines)-1, false)
}

// reasonBody returns the raw text of the thinking block a range was drawn from,
// the streaming ones of the live trail included. The trail is addressed by the
// ordinal the click came with: a right-click on the second thought of a turn has
// to copy the second thought, not whatever thought happens to be newest.
func (m *fullModel) reasonBody(r lineRange) string {
	switch {
	case r.idx == liveReasonIdx:
		thoughts := reasonSegs(m.liveTrail)
		if r.reason >= 0 && r.reason < len(thoughts) {
			return thoughts[r.reason].text
		}
	case r.idx >= 0 && r.idx < len(m.messages) && m.messages[r.idx].isReason:
		return m.messages[r.idx].body
	}
	return ""
}

// ---- dialog (overlay) interaction ----

// overlayActive reports that a dialog sits on top of the transcript: the wheel
// and the drag have to talk to it instead of to the message list.
func (m *fullModel) overlayActive() bool {
	return m.form != nil || m.pendingPerm != nil || m.picker != nil || m.paletteVisible
}

// selOvRow highlights one of a dialog's content rows while a drag covers it.
// i is the row's index in the ovPlain space the press recorded — dialogs that
// draw a title line count it as row 0, so their item rows start one below.
// A dialog's view is rebuilt on every frame, so painting inside the row
// builders is what makes an overlay drag visible at all.
func (m *fullModel) selOvRow(i int, row string) string {
	if !m.selPainted() || !m.selOv {
		return row
	}
	lo, hi := min(m.selStart, m.selEnd), max(m.selStart, m.selEnd)
	if i >= lo && i <= hi {
		from, to := m.selCols(i, overlayColOff)
		return selRenderRange(row, from, to)
	}
	return row
}

// overlayLineAt maps a screen row to the dialog's content lines; the border and
// any row outside the dialog answer -1.
func (m *fullModel) overlayLineAt(screenY int) int {
	if m.ovTop <= 0 || len(m.ovPlain) == 0 {
		return -1
	}
	i := screenY - m.ovTop
	if i < 0 || i >= len(m.ovPlain) {
		return -1
	}
	return i
}

// clampOverlayLine is overlayLineAt for the end of a drag: releasing below the
// dialog means "select to its last line".
func (m *fullModel) clampOverlayLine(screenY int) int {
	if i := m.overlayLineAt(screenY); i >= 0 {
		return i
	}
	if len(m.ovPlain) == 0 || screenY < m.ovTop {
		return -1
	}
	return len(m.ovPlain) - 1
}

// composerFieldRow is where the typed rows start inside the composer's plate:
// past its top padding row (the plate is built as [padding][rows][padding]).
// The notice line that used to sit inside it is a row of the frame now, above
// the hint, so the hint sits against the plate it describes.
const composerFieldRow = 1

// composerLineAt maps a screen row to the composer field's own row, which the
// transcript's line numbering never covers: it is what lets a drag select and
// copy the typed text. The plate sits outside the viewport, so View records the
// row the field lands on. The notice line above it belongs to no row: only what
// the user typed is selectable.
func (m *fullModel) composerLineAt(screenY int) int {
	if len(m.taPlain) == 0 {
		return -1
	}
	if i := screenY - m.composerFieldTop; i >= 0 && i < len(m.taPlain) {
		return i
	}
	return -1
}

// clampComposerLine is composerLineAt for the end of a drag: below the plate
// the selection clamps to its last row instead of being rejected.
func (m *fullModel) clampComposerLine(screenY int) int {
	if i := m.composerLineAt(screenY); i >= 0 {
		return i
	}
	if len(m.taPlain) == 0 || screenY < m.composerFieldTop {
		return -1
	}
	return len(m.taPlain) - 1
}

// copyComposerLines puts the plate's selected rows on the clipboard. With cols
// the rows are cut to the cells the drag crossed, which is what a release
// means; a right-click takes the whole field. Trailing spaces are the slab
// stretching to the frame's width, not text the user typed.
func (m *fullModel) copyComposerLines(from, to int, cols bool) bool {
	if len(m.taPlain) == 0 {
		return false
	}
	from, to = max(0, from), min(len(m.taPlain)-1, to)
	var sel []string
	for i := from; i <= to; i++ {
		row := strings.TrimRight(m.taPlain[i], " ")
		if cols {
			row = m.cutSelRow(row, i, composerColOff)
		}
		sel = append(sel, row)
	}
	for len(sel) > 0 && strings.TrimSpace(sel[0]) == "" {
		sel = sel[1:]
	}
	for len(sel) > 0 && strings.TrimSpace(sel[len(sel)-1]) == "" {
		sel = sel[:len(sel)-1]
	}
	if len(sel) == 0 {
		return false
	}
	m.setClipboard(strings.Join(sel, "\n"), fmt.Sprintf("已复制输入框 %d 行到剪贴板", len(sel)))
	return true
}

// overlayMove scrolls a dialog's highlight with the mouse wheel.
func (m *fullModel) overlayMove(d int) {
	switch {
	case m.form != nil:
		m.form.move(d)
	case m.pendingPerm != nil:
		m.permSel = (m.permSel + d + 3) % 3
	case m.picker != nil && len(m.picker.items) > 0:
		m.picker.pendingDel = false
		n := len(m.picker.items)
		m.picker.sel = max(0, min(n-1, m.picker.sel+d))
	case m.paletteVisible && len(m.paletteItems) > 0:
		n := len(m.paletteItems)
		m.paletteSel = max(0, min(n-1, m.paletteSel+d))
	}
}

// confirmPalette takes the highlighted palette row the way Enter does: the
// argument-taking commands (/model, /agent) are filled into the composer for
// completion, everything else runs at once. It returns the tea.Cmd the command
// asked for (tea.Quit on exit, a pending cmd otherwise), so both the Enter key
// and a confirming double-click hand the same thing back to the event loop.
func (m *fullModel) confirmPalette() tea.Cmd {
	c := m.paletteItems[m.paletteSel].cmd
	m.textarea.Reset()
	if c == "/model" || c == "/agent" {
		m.textarea.SetValue(c + " ")
		m.render()
		return nil
	}
	if h := m.runCommand(c); h == "exit" {
		return tea.Quit
	}
	m.render()
	return m.takePendingCmd()
}

// overlaySelect moves a dialog's highlight onto a clicked list row. For the
// pickers a click only aims — Enter still confirms, so a stray press cannot
// switch the model away under the user. The command palette is the exception:
// a second stationary click on the same row inside the double-click window
// confirms it outright, because a palette row is a command the user typed "/"
// to reach and clicking it twice is an unambiguous "run this".
func (m *fullModel) overlaySelect(i int) tea.Cmd {
	switch {
	case m.form != nil:
		if q, ok := m.form.q(); ok {
			if n := m.form.rows(q); i >= 0 && i < n {
				m.form.sel = i
			}
		}
	case m.pendingPerm != nil:
		if i >= 0 && i < len(permDecisions) {
			m.permSel = i
		}
	case m.picker != nil:
		if i >= 0 && i < len(m.picker.items) {
			m.picker.pendingDel = false
			m.picker.sel = i
		}
	case m.paletteVisible:
		if i >= 0 && i < len(m.paletteItems) {
			now := time.Now()
			dbl := i == m.palClickRow && now.Sub(m.palClickAt) < 600*time.Millisecond
			m.paletteSel = i
			m.palClickRow, m.palClickAt = i, now
			if dbl {
				m.palClickRow = -1
				return m.confirmPalette()
			}
		}
	}
	return nil
}

// copyOverlayLines puts a dragged range of dialog lines on the clipboard. With
// cols only the cells the pointer passed over are taken. It reports whether
// anything reached the clipboard, so a drag over blank dialog rows does not
// leave a highlight claiming a copy.
func (m *fullModel) copyOverlayLines(from, to int, cols bool) bool {
	if len(m.ovPlain) == 0 {
		return false
	}
	from, to = max(0, from), min(len(m.ovPlain)-1, to)
	var sel []string
	for i := from; i <= to; i++ {
		row := m.ovPlain[i]
		if cols {
			row = m.cutSelRow(row, i, overlayColOff)
		}
		sel = append(sel, row)
	}
	for len(sel) > 0 && strings.TrimSpace(sel[0]) == "" {
		sel = sel[1:]
	}
	for len(sel) > 0 && strings.TrimSpace(sel[len(sel)-1]) == "" {
		sel = sel[:len(sel)-1]
	}
	if len(sel) == 0 {
		return false
	}
	m.setClipboard(strings.Join(sel, "\n"), fmt.Sprintf("已复制对话框 %d 行到剪贴板", len(sel)))
	return true
}

// copyOverlay copies the whole dialog, which is far easier to aim at than a drag.
func (m *fullModel) copyOverlay() {
	m.copyOverlayLines(0, len(m.ovPlain)-1, false)
}

// overlayMaxRows is how many list rows a dialog shows at most, and — together
// with overlayRows — how many it shows at *least* while it is open. The list is
// padded to that height with blank rows: a box that grew and shrank as the user
// typed moved the composer and the viewport with it, so every keystroke rewrote
// two dozen screen rows. That repaint, not CPU time, is what made the palette
// feel laggy on a resumed session.
const overlayMaxRows = 12

// paletteMaxRows is the command palette's own height cap — set above the
// built-in command count so that typing `/` lists every command at once on a
// tall terminal, with the existing "… N 项以下" window serving short ones.
// A new command needs this raised: a palette that cuts the list off hides the
// last entries, and the last entry is /exit.
const paletteMaxRows = 30

// paletteRoom is how many command rows the screen has room for: the same margin
// overlayRows keeps for the composer and the status row, but without its 24-row
// clamp. That clamp is for a picker listing dozens of sessions; the palette is the
// one overlay that is supposed to show everything it knows.
func paletteRoom(height int) int {
	return max(4, height-24)
}

// dialogRows is the padded list height for a dialog: the height its list has
// when it opens (all entries, up to overlayMaxRows) clamped to the space the
// terminal allows. It depends only on what the dialog offers, never on how much
// of it the current filter happens to match, so typing cannot resize the frame.
func (m *fullModel) dialogRows(total, room int) int {
	return max(1, min(room, min(overlayMaxRows, total)))
}

// overlayRows bounds a dialog so the frame never grows past the terminal: long
// lists (/models with dozens of entries, a many-option question) get a
// scrolling window instead of pushing the composer off screen.
func (m *fullModel) overlayRows() int {
	rows := m.height - 24
	if rows > 24 {
		rows = 24
	}
	if rows < 4 {
		rows = 4
	}
	return rows
}

// copyLines puts the selected transcript lines, stripped of styling, on the
// system clipboard. With cols the rows are cut to the cells a drag crossed, so
// three characters of a sentence do not copy the sentence. It reports whether
// anything reached the clipboard.
func (m *fullModel) copyLines(from, to int, cols bool) bool {
	if len(m.plainLines) == 0 {
		return false
	}
	from, to = max(0, from), min(len(m.plainLines)-1, to)
	var sel []string
	for i := from; i <= to; i++ {
		row := m.plainLines[i]
		if cols {
			row = m.cutSelRow(row, i, 0)
		}
		sel = append(sel, row)
	}
	for len(sel) > 0 && strings.TrimSpace(sel[0]) == "" {
		sel = sel[1:]
	}
	for len(sel) > 0 && strings.TrimSpace(sel[len(sel)-1]) == "" {
		sel = sel[:len(sel)-1]
	}
	if len(sel) == 0 {
		return false
	}
	m.setClipboard(strings.Join(sel, "\n"), fmt.Sprintf("已复制 %d 行到剪贴板", len(sel)))
	return true
}

// copyTranscript puts the whole conversation, including collapsed thinking, on
// the clipboard.
func (m *fullModel) copyTranscript() {
	var b strings.Builder
	for _, blk := range m.messages {
		if blk.isReason {
			b.WriteString("Thinking:\n")
		}
		b.WriteString(strings.TrimRight(ansi.Strip(blk.body), " \t"))
		b.WriteString("\n\n")
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		m.copyHint = "还没有可复制的内容"
		m.copyAt = time.Now()
		return
	}
	m.setClipboard(text, fmt.Sprintf("已复制整段对话（%d 行）到剪贴板", strings.Count(text, "\n")+1))
}

// clipboardWrite is the one clipboard exit of the TUI; tests swap it so the
// host machine's real clipboard stays untouched.
var clipboardWrite = clipboard.WriteAll

func (m *fullModel) setClipboard(text, ok string) {
	if err := clipboardWrite(text); err != nil {
		m.copyHint = "复制失败: " + err.Error()
	} else {
		m.copyHint = ok
	}
	m.copyAt = time.Now()
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// blockMemo is one transcript block's rendering: the rows it becomes at a given
// width plus their markup-free twin, which is what a copy hands out.
//
// The memo used to be a map keyed by the block's whole text. That cost twice a
// frame: every block had to be hashed to find its own entry, and past its bound
// the map was dropped in one go, so a session with more than about four hundred
// blocks re-wrapped its entire history on every repaint — a measured 13ms per
// frame just below the bound and 95ms just above it. Indexed by block and compared
// against the fields that decide the rendering, an unchanged block costs a handful
// of pointer compares, nothing is ever discarded, and the memo's size is the
// transcript's own length.
type blockMemo struct {
	w      int
	body   string
	open   bool
	meta   string
	live   bool
	reason bool
	head   string
	lines  []string // display lines, styling included
	plain  []string // the same lines with the markup stripped, for copying
}

// liveMemoEntry is one in-flight trail block's wrapped rows, kept by position
// so a spinner frame does not re-wrap reasoning that has not moved.
type liveMemoEntry struct {
	w     int
	ink   string
	disp  string
	lines []string
	plain []string
}

// same reports whether the block still renders the way it was last drawn. A
// finished block's text never changes, so the compares hit the pointer fast path
// and never look at the bytes; the width and the reasoning state are what a
// resize or an ⌃O toggle actually moves.
func (e *blockMemo) same(w int, b tb) bool {
	return len(e.lines) > 0 && e.w == w && e.reason == b.isReason && e.body == b.body &&
		e.open == b.open && e.meta == b.meta && e.live == b.live && e.head == b.head
}

// store remembers how a block renders at this width.
func (e *blockMemo) store(w int, b tb, disp string, wrapStyle lipgloss.Style, inkSeq string) {
	// A pasted Windows line ending used to be folded by the viewport on every
	// frame; the block is folded once here instead, which is the same result
	// without the per-frame pass over the whole history.
	disp = strings.ReplaceAll(disp, "\r\n", "\n")
	bl := strings.Split(reink(wrapStyle.Render(strings.TrimRight(disp, "\n")), inkSeq), "\n")
	e.w, e.body, e.open, e.meta, e.live, e.reason, e.head =
		w, b.body, b.open, b.meta, b.live, b.isReason, b.head
	e.lines, e.plain = bl, plainLinesOf(bl)
}

func plainLinesOf(lines []string) []string {
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	return plain
}

// reink re-establishes the page's foreground after every full reset in a
// rendered run. A lipgloss foreground painted over text that already holds
// escapes emits its colour once and never brings it back after an inner reset
// (see mdInline), so a span rendered under the light theme — bold, no colour,
// because light's accent is empty — fell through to the terminal's black on the
// dark canvas a later /theme switch asked for. Re-emitting the ink after each
// reset hands every following run the page's foreground without touching the
// colours spans carry themselves: the insert lands after their reset, not over
// their text. seq is empty on a light page (the terminal's own ink is already
// dark there) or an Ascii profile, and the run passes through untouched.
func reink(s, seq string) string {
	if seq == "" {
		return s
	}
	return strings.ReplaceAll(s, "\x1b[0m", "\x1b[0m"+seq)
}

// selRender paints a rendered line in reverse video so a drag selection is
// visible on it. One enclosing reverse SGR is not enough: every styled span
// inside — the dim │ of a quoted thought, a markdown heading, an inline code
// colour — closes with a full reset that cancels the outer attribute, so a
// thinking row showed two inverted cells and lost the highlight for the rest
// of the line. Re-enabling reverse after every reset keeps the inner colours
// and the highlight at once, so every content line on screen answers a drag.
func selRender(s string) string {
	const reset = "\x1b[0m"
	if !strings.Contains(s, reset) {
		return selStyle.Render(s)
	}
	return "\x1b[7m" + strings.ReplaceAll(s, reset, reset+"\x1b[7m") + reset
}

// selPainted reports whether a selection should be drawn: a drag is in flight,
// or a finished copy left its highlight behind (selHold).
func (m *fullModel) selPainted() bool {
	return (m.selActive || m.selHold) && m.selStart >= 0 && m.selEnd >= 0
}

// clearSel forgets a selection — the drag in flight or the highlight a release
// left on screen. It does not repaint: the callers are presses, keystrokes and
// transcript rebuilds, all of which draw their own next frame.
func (m *fullModel) clearSel() {
	m.selActive, m.selHold = false, false
	m.selOv, m.selComposer = false, false
}

// A dialog's rows start behind its border and one cell of padding; the
// composer's text starts behind the plate's padding and its >_ marker. Those
// are the cells a pointer sits over before the row's own first character.
const (
	overlayColOff  = 2
	composerColOff = 4
)

// selCols gives the cells a drag covers on one of the current surface's rows,
// counted in that row's own text: the row the press landed on keeps everything
// from the press column to its end, the row the pointer was released on keeps
// everything up to the release column, and a row between the two is covered
// whole. to is -1 for "to the row's end". colOff is the surface's own left
// margin, because msg.X counts screen cells.
func (m *fullModel) selCols(row, colOff int) (from, to int) {
	lo, hi := min(m.selStart, m.selEnd), max(m.selStart, m.selEnd)
	switch {
	case row < lo || row > hi:
		return 0, 0
	case m.selStart == m.selEnd:
		a, b := m.selX-colOff, m.selEndX-colOff
		from, to = min(a, b), max(a, b)
	case row == m.selStart:
		from, to = m.selX-colOff, -1
	case row == m.selEnd:
		from, to = 0, m.selEndX-colOff
	default:
		return 0, -1
	}
	if from < 0 {
		from = 0
	}
	if to >= 0 && to < from {
		to = from
	}
	return from, to
}

// selRenderRange paints only the [from,to) cells of a rendered row and leaves
// the rest of it as it was, so a drag highlights the characters it crossed
// instead of the whole line. The cut is made with the ANSI-aware helpers, which
// carry the row's escape sequences along with the cells they keep: the colours
// either side of the window come out as they went in, and the window itself
// gets the reverse video.
func selRenderRange(row string, from, to int) string {
	total := ansi.StringWidth(row)
	if to >= 0 && to <= from {
		return row
	}
	if from <= 0 && (to < 0 || to >= total) {
		return selRender(row)
	}
	if to > total || to < 0 {
		to = total
	}
	var b strings.Builder
	if from > 0 {
		b.WriteString(ansi.Truncate(row, from, ""))
		// The left piece also carries every escape sequence the row closes with
		// further along; resetting here stops them from styling the window.
		b.WriteString("\x1b[0m")
	}
	b.WriteString(selRender(ansi.Cut(row, from, to)))
	if to < total {
		b.WriteString(ansi.TruncateLeft(row, to, ""))
	}
	return b.String()
}

// cutSelRow keeps the cells of a plain row the drag covered, which is what a
// release copies.
func (m *fullModel) cutSelRow(row string, line, colOff int) string {
	from, to := m.selCols(line, colOff)
	if to < 0 || to > ansi.StringWidth(row) {
		to = ansi.StringWidth(row)
	}
	return ansi.Cut(row, from, to)
}

func (m *fullModel) render() {
	// A parked tab is not on screen, so wrapping its transcript would be the most
	// expensive thing a stream chunk could ask for and buy nothing. The frame is
	// rebuilt when the tab is shown; the count of missed frames is not remembered
	// because the content, not the position, is what needs re-wrapping.
	if m.parked {
		m.needsRender = true
		return
	}
	m.needsRender = false
	w := m.viewport.Width
	if w <= 0 {
		w = m.width
	}
	w = max(w, 20)
	wrapStyle := lipgloss.NewStyle().Width(w)
	inkSeq := ""
	if bodyInk != "" {
		// Every transcript row passes through this one style, so this is where
		// the page's ink belongs: a run that already carries a colour keeps it,
		// and only the unstyled ones — command output, shell tails, the user's
		// own words — get the theme's foreground.
		wrapStyle = wrapStyle.Foreground(lipgloss.Color(bodyInk))
		// The same foreground as the escape sequence reink re-emits after every
		// inner reset. Render a sentinel and keep the prefix so the sequence
		// matches lipgloss's own colour profile exactly; an Ascii profile yields
		// no prefix and reink stays a no-op.
		styled := lipgloss.NewStyle().Foreground(lipgloss.Color(bodyInk)).Render("X")
		if k := strings.IndexByte(styled, 'X'); k > 0 {
			inkSeq = styled[:k]
		}
	}

	// The content is assembled line by line so that a viewport line can be
	// mapped back to the block that produced it: that is what makes a mouse
	// click on a thinking header toggle exactly that block.
	// Wrapping and stripping is dominated by ANSI width measurement, so a
	// finished block's lines are memoised: without it a selection drag or a
	// stream chunk re-wrapped the whole history and cost ~140ms per frame.
	var lines []string
	var plain []string
	var ranges []lineRange
	// emit appends one block's rows plus the blank separator under it. reason is
	// the block's place in the in-flight trail's thought order, notLiveReason for
	// everything that comes from the finished history.
	emit := func(bl, pl []string, isReason bool, idx, reason int) {
		start := len(lines)
		lines = append(lines, bl...)
		plain = append(plain, pl...)
		ranges = append(ranges, lineRange{start: start, end: len(lines) - 1, isReason: isReason, idx: idx, reason: reason})
		lines = append(lines, "")
		plain = append(plain, "")
	}
	// draw wraps an in-flight block and emits it. The trail's text is new every
	// reveal frame, but while a tool runs the reasoning and text blocks sit
	// unchanged between spinner frames — so the wrapped rows are kept by
	// position, the same trick blockMemo plays for history, and an unchanged
	// block costs a string compare instead of a full ANSI wrap.
	liveIdx := 0
	draw := func(disp string, isReason bool, idx, reason int) {
		disp = strings.TrimRight(disp, "\n")
		var bl, pl []string
		if liveIdx < len(m.liveMemo) && m.liveMemo[liveIdx].w == w &&
			m.liveMemo[liveIdx].ink == inkSeq && m.liveMemo[liveIdx].disp == disp {
			bl, pl = m.liveMemo[liveIdx].lines, m.liveMemo[liveIdx].plain
		} else {
			bl = strings.Split(reink(wrapStyle.Render(disp), inkSeq), "\n")
			pl = plainLinesOf(bl)
			e := liveMemoEntry{w: w, ink: inkSeq, disp: disp, lines: bl, plain: pl}
			if liveIdx < len(m.liveMemo) {
				m.liveMemo[liveIdx] = e
			} else {
				m.liveMemo = append(m.liveMemo, e)
			}
		}
		liveIdx++
		emit(bl, pl, isReason, idx, reason)
	}

	// The memo is one entry per block, so it follows the transcript's shape. An
	// entry left over from a shorter transcript still carries text to compare
	// against, which is what makes a stale hit impossible.
	if len(m.blockMemo) != len(m.messages) {
		if len(m.blockMemo) > len(m.messages) {
			m.blockMemo = m.blockMemo[:len(m.messages)]
		} else {
			m.blockMemo = append(m.blockMemo, make([]blockMemo, len(m.messages)-len(m.blockMemo))...)
		}
	}
	// Every block's row count is already known, so the three slices are sized up
	// front instead of being grown by reallocation on every frame.
	rows := 64 + 4*len(m.liveTrail)
	for i := range m.blockMemo {
		rows += len(m.blockMemo[i].lines) + 1
	}
	lines = make([]string, 0, rows)
	plain = make([]string, 0, rows)
	ranges = make([]lineRange, 0, len(m.messages)+8)
	for i := range m.messages {
		b := m.messages[i]
		e := &m.blockMemo[i]
		if !e.same(w, b) {
			disp := b.body
			if b.isReason {
				disp = m.thinkingBlock(b, w)
			}
			e.store(w, b, disp, wrapStyle, inkSeq)
		}
		emit(e.lines, e.plain, b.isReason, i, notLiveReason)
	}
	// The in-flight trail is rendered by the same path as a finished one, so its
	// reasoning is quoted and wrapped at the viewport width while it streams and
	// each thought can be collapsed on its own before the turn ends. The ordinal
	// a thought is drawn under is the one a click later folds back.
	thoughts := 0
	for _, b := range trailBlocks(m.liveTrail, true, 0, m.width) {
		if b.isReason {
			b.open = m.liveReasonOpen(thoughts)
			draw(m.thinkingBlock(b, w), true, liveReasonIdx, thoughts)
			thoughts++
			continue
		}
		draw(b.body, false, liveBlockIdx, notLiveReason)
	}
	// The reports go under the running turn's live content and are taken back
	// from there. A message sent mid-turn is not one of them: it belongs to the
	// transcript, where it is drawn above this trail.
	for _, b := range m.watchTail {
		draw(b.body, false, liveBlockIdx, notLiveReason)
	}
	// Between steps — every tool finished, the next model response not yet
	// started — the transcript has nothing moving on it and reads as a hang.
	// The heartbeat above the composer is chrome the eye has to leave the
	// content to find; this row puts the same assurance under the last block,
	// and only while nothing else on the page is already spinning.
	if row := m.quietTrailRow(); row != "" {
		draw(row, false, liveBlockIdx, notLiveReason)
	}
	// Entries past this frame's trail belong to a shape that no longer exists.
	m.liveMemo = m.liveMemo[:liveIdx]

	// Every block is followed by a blank separator line; the one after the last
	// block would be the bottom line the transcript auto-scrolls to.
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
		plain = plain[:n-1]
	}

	if len(m.messages) == 0 && len(m.liveTrail) == 0 && len(m.watchTail) == 0 {
		box := m.welcomeBox(w)
		pad := max(0, (m.viewport.Height-lipgloss.Height(box))/2)
		lines = strings.Split(strings.Repeat("\n", pad)+box, "\n")
		ranges = nil
		plain = make([]string, len(lines))
		for i, l := range lines {
			plain[i] = strings.TrimRight(ansi.Strip(l), " ")
		}
	}
	// The turn's heartbeat is not drawn here: it is a fixed row of chrome above
	// the composer (see View), so it stays where the eye left it while the
	// transcript underneath it keeps growing. Nothing appended to these lines
	// every frame — the newest paragraph used to push it off the bottom of the
	// viewport, which is what made a long turn look like it kept restarting.

	// Show what a drag has covered: without it the selection is invisible
	// until the button is released and the copy is done. Highlighting the
	// source lines rather than the joined string keeps the markup in the
	// content the viewport actually displays. The pass runs for the welcome
	// panel too — an empty transcript is selectable like any other — and a
	// drag that ended above its start orders its own ends here.
	if m.selPainted() && !m.selOv && !m.selComposer {
		lo, hi := max(0, min(m.selStart, m.selEnd)), min(max(m.selStart, m.selEnd), len(lines)-1)
		for i := lo; i <= hi; i++ {
			from, to := m.selCols(i, 0)
			lines[i] = selRenderRange(lines[i], from, to)
		}
	}

	m.plainLines = plain
	m.ranges = ranges

	m.viewport.SetLines(lines)
	// Only snap to the newest line when the user is following the stream; if
	// they scrolled up to read history, keep their position stable. A manual
	// scroll that reaches the bottom re-arms auto-follow.
	if m.stickBottom || m.viewport.AtBottom() {
		m.viewport.GotoBottom()
		m.stickBottom = true
	}
}

// welcomeBox is the empty-session panel: a rounded box holding the launch
// identity, the greeting, and the two facts worth checking before the first
// prompt. The model row can be changed in place, so its command is shown next
// to the value.
// copherLogo is the brand name in solid block capitals — five rows of 4-cell
// glyphs, single space between letters. It replaces the rounded panel: a
// bordered "welcome dialog" on an empty screen read like something the user
// had to dismiss, while a big-font mark is simply the app's face.
var copherLogo = []string{
	"████ ████ ████ █  █ ████ ████",
	"█    █  █ █  █ █  █ █    █  █",
	"█    █  █ ████ ████ ███  ███ ",
	"█    █  █ █    █  █ █    █  █",
	"████ ████ █    █  █ ████ █  █",
}

// welcomeBox is the empty-screen panel: the big mark and the greeting. The
// old panel's model-and-directory line went on request — the footer already
// names the model, the hint row already names the directory, and the logo page
// should be just the face of the app.
func (m *fullModel) welcomeBox(w int) string {
	center := lipgloss.NewStyle().Width(w).Align(lipgloss.Center)
	var rows []string
	if w >= lipgloss.Width(copherLogo[0])+2 {
		for _, g := range copherLogo {
			rows = append(rows, center.Render(brandStyle.Render(g)))
		}
	} else {
		// A terminal narrower than the mark would clip its last letters;
		// the plain name keeps the identity readable at any width.
		rows = append(rows, center.Render(brandStyle.Render(brandName+" Code")))
	}
	rows = append(rows, "",
		center.Render(welcomeInk.Render("Copher brings AI power, Empowering you.")))
	return strings.Join(rows, "\n")
}

// liveTailRow is the turn's own heartbeat: the words saying the app is working,
// a row of squares breathing in place of a spinner, and what the turn is
// waiting on and how long it has been waiting. A tool call or a slow first
// token can leave the screen with nothing moving on it for minutes, and the
// footer marker at the other end of the page does not read as progress from a
// transcript the user is already staring at. liveRow puts these words in a fixed
// slot above the composer, where they stay for the whole turn.
func (m *fullModel) liveTailRow() string {
	phase := "等待模型响应"
	if n := len(m.liveTrail); n > 0 {
		switch m.liveTrail[n-1].kind {
		case "reason":
			phase = "思考中"
		case "tool":
			phase = "执行工具中"
		case "text":
			phase = "输出回答中"
		}
	}
	// One phase word for the whole turn is not merely vague once several calls are
	// in flight — it names whichever call happens to be last in the trail, and the
	// reader cannot tell whether the other three are finished, running, or waiting
	// behind a write. The count says all three, in the same words the tabs use for
	// N sessions working at once.
	if run, wait := m.liveToolCounts(); run+wait > 1 {
		phase = fmt.Sprintf("并行 %d · %d 执行中", run+wait, run)
		if wait > 0 {
			phase += fmt.Sprintf(" · %d 待执行", wait)
		}
	}
	el := ""
	if !m.turnStart.IsZero() {
		el = "  ·  " + time.Since(m.turnStart).Truncate(time.Second).String()
	}
	// An unread interjection is the one wait the person can watch close, and it
	// belongs on the row they are reading: without it, the turn changing course
	// looks like the tool giving up on its own.
	forced := ""
	if left, ok := m.steerForceCountdown(); ok {
		forced = dimStyle.Render(fmt.Sprintf("  ·  插话 %ds 后强制采纳", left))
	}
	// The app says it is on the job in its own words, then a row of squares
	// breathes in place, then what the turn is waiting on: a shade travelling
	// through the row reads as something alive, which is the more honest
	// picture of a tool call that has been running for four minutes than a
	// spinner turning at a fixed rate. The row has a fixed width, so the phase
	// words beside it never slide.
	return busyStyle.Render("Copher Working") + "  " + breathRow(m.spinIdx) + "  " +
		dimStyle.Render(phase+el) + forced
}

// liveRow is that heartbeat as fixed chrome: the breathing block a turn leaves
// above the composer while it runs, and the blank the frame is drawn with when
// it does not. A block in the transcript would be the worst place for it — the
// paragraph arriving every frame carries it off the bottom of the viewport, so
// the rows the user is watching to know the program is alive are the rows
// that keep moving. Each row is cut rather than wrapped: a row that took a
// second line would shift the composer and the mouse's line mapping with it.
func (m *fullModel) liveRow() string {
	if !m.busy {
		return ""
	}
	row := m.liveTailRow()
	if m.width > 1 {
		lines := strings.Split(row, "\n")
		for i, ln := range lines {
			lines[i] = ansi.Truncate(ln, m.width-1, "")
		}
		row = strings.Join(lines, "\n")
	}
	return row
}

// liveToolCounts splits the calls still in flight this turn into the ones the
// engine has taken up and the ones still waiting their wave.
func (m *fullModel) liveToolCounts() (run, wait int) {
	for _, s := range m.liveTrail {
		if s.kind != "tool" {
			continue
		}
		switch s.state {
		case core.StateRunning:
			run++
		case core.StateQueued, core.StateStreaming:
			wait++
		}
	}
	return run, wait
}

// quietTrailRow is the spinner under the last block for the stretch of a turn
// where nothing on the page moves: the tools all landed, the model has not
// started its next step, and the transcript would otherwise sit frozen until
// the next chunk arrives. A running tool spins on its own row, a live thought
// spins in its header, and a compaction or a question owns the screen — each
// of those already says the turn is alive, so this row stays out of their way.
func (m *fullModel) quietTrailRow() string {
	if !m.busy || m.compacting || m.pendingPerm != nil || m.form != nil {
		return ""
	}
	newest := -1
	for i, s := range m.liveTrail {
		if s.kind == "tool" {
			switch s.state {
			case core.StateRunning, core.StateQueued, core.StateStreaming:
				return ""
			}
		}
		if strings.TrimSpace(s.text) != "" {
			newest = i
		}
	}
	phase := "等待模型响应"
	if newest >= 0 {
		switch m.liveTrail[newest].kind {
		case "reason":
			return ""
		case "text":
			phase = "输出回答中"
		}
	}
	f := spinFrames[m.spinIdx%len(spinFrames)]
	row := busyStyle.Render(f + " " + phase + "…")
	if !m.turnStart.IsZero() {
		row += dimStyle.Render("  ·  " + time.Since(m.turnStart).Truncate(time.Second).String())
	}
	return row
}

// thinkingBlock renders one reasoning block the way the reference client does:
// a header plus │-bordered rows. A collapsed block keeps its first row and
// reports how many rows are hidden instead of dropping them. While a turn runs,
// a live block may sit for minutes without its row count changing — so the
// header carries the same braille spinner the busy state uses, the one thing on
// the row that proves the task underneath is still alive.
func (m *fullModel) thinkingBlock(b tb, w int) string {
	rows := wrapRows(strings.TrimSpace(b.body), max(20, w-4))
	label := "✻ Thought"
	if b.live {
		label = "✻ Thinking…"
	}
	if b.meta != "" {
		// A live thought keeps the word that says it is still going; only a
		// finished one swaps it for the past tense and its duration.
		if b.live {
			label += " " + b.meta
		} else {
			label = "✻ Thought " + b.meta
		}
	}
	// A block that names itself is not a thought: the same arithmetic below (one
	// row shown while closed, the count of what is hidden, ⌃O beside it) is what a
	// folded-history summary wants too, and only the label differs.
	if b.head != "" {
		label = b.head
	}
	hint := "点击折叠"
	if !b.open {
		// The hint promises an expansion; a block with nothing hidden behind it
		// must not make that promise. One row shown is the whole block, and an
		// empty one is not clickable content either.
		if len(rows) > 1 {
			hint = "点击展开"
			rows = append([]string{strings.TrimRight(rows[0], " ")}, fmt.Sprintf("… +%d rows", len(rows)-1))
		} else {
			hint = ""
		}
	}
	if len(rows) == 0 {
		rows = []string{""}
	}
	var head string
	if b.live {
		f := spinFrames[m.spinIdx%len(spinFrames)]
		head = busyStyle.Render(f+" ") + reasonStyle.Render(label)
	} else {
		// A finished thought wears the amber the working state uses: the label is
		// the record that reasoning happened. The live one is told apart by its
		// spinner and the "Thinking…" word, not by this colour.
		head = busyStyle.Render(label)
	}
	if hint == "" {
		// Nothing hidden, so nothing promised: the row that is visible is the
		// whole block, drawn exactly as an open one would draw it.
		return head + "\n" + quoteRows(rows)
	}
	return head + dimStyle.Render("  ("+hint+" · ⌃O)") + "\n" + quoteRows(rows)
}

// quoteRows prefixes every row with a │ border, the reference client's marker
// for thinking text.
func quoteRows(rows []string) string {
	var b strings.Builder
	for i, r := range rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("  " + quoteStyle.Render("│") + " " + reasonStyle.Render(r))
	}
	return b.String()
}

// wrapRows greedily wraps plain text to a cell width. One oversized word is
// split rather than allowed to overflow, because an overflowing row would break
// the │ border alignment of the block it belongs to.
//
// The width of the row under construction is carried along instead of being
// re-measured for every word: this runs on the composer on every frame and on
// every reasoning block, and measuring the growing row from scratch made the cost
// rise with the square of the text — a pasted four thousand character prompt cost
// ~700µs a frame on its own.
func wrapRows(s string, limit int) []string {
	if limit < 8 {
		limit = 8
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		flush := func() {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				curW = 0
			}
		}
		for _, word := range strings.Fields(para) {
			ww := runewidth.StringWidth(word)
			if curW > 0 && curW+1+ww <= limit {
				cur.WriteString(" ")
				cur.WriteString(word)
				curW += 1 + ww
				continue
			}
			flush()
			// A single word wider than the row is split rather than allowed to
			// overflow, which would break the │ border alignment. The halves are
			// measured rune by rune, which is the only way to cut a long token
			// (a path, a base64 blob) without quadratic re-measurement.
			for ww > limit {
				r := []rune(word)
				n, acc := 1, runewidth.RuneWidth(r[0])
				for n < len(r) && acc+runewidth.RuneWidth(r[n]) <= limit {
					acc += runewidth.RuneWidth(r[n])
					n++
				}
				out = append(out, string(r[:n]))
				word = string(r[n:])
				ww = runewidth.StringWidth(word)
			}
			cur.WriteString(word)
			curW = ww
		}
		flush()
	}
	return out
}

// freeTag is the green Free marker a free model's picker row ends with.
// Empty for paid models so the unmarked row is byte-identical to before.
func freeTag(it pickerItem) string {
	if !it.free {
		return ""
	}
	return addStyle.Render("  Free")
}

// currentTag marks the entry already in use. It lives outside the row's dim
// description for the same reason the Free tag does: a reset planted inside a
// dim stretch would repaint the tail in default colours. The tag is green so it
// stands apart from its neighbours, while the model name keeps the same ink as
// every other row.
func currentTag(it pickerItem) string {
	if !it.current {
		return ""
	}
	return addStyle.Render("  ● current")
}

func (m *fullModel) pickerView() string {
	p := m.picker
	if p == nil {
		return ""
	}
	title := "Select model"
	if p.kind == "session" {
		title = "Select conversation"
	} else if p.kind == "theme" {
		title = "Select theme"
	}
	w := min(m.width-4, 80)
	innerW := max(1, w-4)
	n := len(p.items)
	// Show a window of the list around the highlight so a long catalog cannot
	// grow the frame past the terminal; the wheel and clicks move inside it. The
	// height is the one the list has when the dialog opens, so filtering down to
	// two entries does not pull the composer up by ten rows.
	room := m.dialogRows(len(p.all), max(1, m.overlayRows()-1))
	// The "… above / … below" markers are part of the box, not rows on top of it:
	// reserving their space is what keeps the height identical whether fifty
	// entries match or three.
	vis := room
	if n > room {
		vis = max(1, room-2)
	}
	off := 0
	if n > vis {
		off = max(0, min(p.sel-vis/2, n-vis))
	}
	end := min(n, off+vis)
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	dimBg := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("245"))
	var lines []string
	var plain []string
	var maps []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain)+1, row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		maps = append(maps, idx)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		it := p.items[i]
		lbl := fmt.Sprintf("%-26s", it.label)
		// A reference longer than the column would butt straight into the
		// description; the pad only ever fills up to 26, so long labels
		// need their gap explicitly.
		if lipgloss.Width(it.label) >= 26 {
			lbl = it.label + "  "
		}
		// The Free tag lives in its own span outside the desc: folding a
		// coloured word into desc would plant a reset inside the dim or
		// dimBg stretch and repaint that tail in default colours. The current
		// marker follows the same rule; the name itself keeps the plain ink
		// every row uses, so only the tag marks the model in use.
		suffix := freeTag(it) + currentTag(it)
		if i == p.sel {
			row := selStyle.Render("▶ "+lbl) + dimBg.Render(it.desc)
			row = ansi.Truncate(row, max(1, innerW-lipgloss.Width(suffix)), "")
			push(row+suffix, i)
		} else {
			row := "   " + hintBoxStyle.Render(lbl) + dimStyle.Render(it.desc)
			row = ansi.Truncate(row, max(1, innerW-lipgloss.Width(suffix)), "")
			push(row+suffix, i)
		}
	}
	if n == 0 {
		push(dimStyle.Render("   no match"), -1)
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	// Hold the opened height: the leftover rows stay blank and map to no entry.
	for len(lines) < room {
		push("", -1)
	}
	count := ""
	if n > 0 {
		count = fmt.Sprintf("  (%d/%d)", p.sel+1, n)
	}
	// The picker spends the letter d on delete; the confirmation names the row
	// it points at, because an unnamed "confirm?" invites a blind y. The line
	// stays one row either way — the title row is where the mode lives, so
	// arming a delete cannot shift the row mappings.
	head := "  " + title
	if p.pendingDel && len(p.items) > 0 {
		dead := oneLine(p.items[p.sel].label, max(8, w/3))
		head += errStyle.Render("  按 y 确认删除「" + dead + "」 · 其他键取消")
	} else {
		head += dimStyle.Render(count + "  输入过滤 · 滚轮/点击选择 · 右键复制 · d 删除")
	}
	head = ansi.Truncate(head, max(20, w-4), "")
	m.ovPlain, m.ovMap = append([]string{ansi.Strip(head)}, plain...), append([]int{-1}, maps...)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(w).
		Render(head + "\n" + strings.Join(lines, "\n"))
}

// formView is the question-tool overlay: the current question, its options, and
// the answer keys. The turn is blocked until it is answered or cancelled. The
// option list is windowed like the picker so a long question cannot push the
// composer off screen, and its plain rows are recorded for drag-copy.
func (m *fullModel) formView() string {
	f := m.form
	if f == nil {
		return ""
	}
	q, ok := f.q()
	if !ok {
		return ""
	}
	w := min(m.width-4, 80)
	innerW := max(1, w-4)
	selRow := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	var pre []string
	if q.Header != "" {
		pre = append(pre, "  "+dimStyle.Render(q.Header))
	}
	for _, l := range wrapRows(q.Prompt, min(m.width-8, 76)) {
		pre = append(pre, "  "+brandStyle.Render(l))
	}
	opts := make([]string, 0, len(q.Options)+1)
	optMap := make([]int, 0, len(q.Options)+1)
	for i, o := range q.Options {
		picked := false
		for _, c := range f.chosen {
			if c == o.Value {
				picked = true
			}
		}
		mark := "   "
		if q.Multiple {
			if picked {
				mark = " ◉ "
			} else {
				mark = " ◯ "
			}
		}
		txt := mark + o.Label
		if o.Description != "" {
			txt += dimStyle.Render(" — " + o.Description)
		}
		if i == f.sel {
			opts = append(opts, selRow.Render("▶ "+txt))
		} else {
			opts = append(opts, "   "+txt)
		}
		optMap = append(optMap, i)
	}
	if !q.Multiple && len(q.Options) > 0 {
		txt := "其他（在输入框里自己写）"
		if f.typing {
			txt = "其他：" + m.textarea.Value()
		}
		if f.sel == len(q.Options) {
			opts = append(opts, selRow.Render("▶ "+txt))
		} else {
			opts = append(opts, "   "+dimStyle.Render(txt))
		}
		optMap = append(optMap, len(q.Options))
	}
	if len(q.Options) == 0 {
		opts = append(opts, "   "+dimStyle.Render("输入答案 · Enter 提交"))
		optMap = append(optMap, -1)
	}
	room := max(1, m.overlayRows()-1-len(pre))
	n := len(opts)
	off := 0
	if n > room {
		off = max(0, min(f.sel-room/2, n-room))
	}
	end := min(n, off+room)
	var lines []string
	var plain []string
	var rowMap []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain)+1, row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		rowMap = append(rowMap, idx)
	}
	for _, l := range pre {
		push(l, -1)
	}
	if len(q.Options) > 0 {
		push("", -1)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		push(opts[i], optMap[i])
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	head := ""
	if len(f.form.Questions) > 1 {
		head = dimStyle.Render(fmt.Sprintf("问题 %d/%d", f.qi+1, len(f.form.Questions)))
	}
	if f.form.Title != "" {
		head = dimStyle.Render(f.form.Title) + "  " + head
	}
	if head != "" {
		head += dimStyle.Render("  滚轮浏览 · 右键复制")
	}
	m.ovPlain, m.ovMap = append([]string{ansi.Strip(head)}, plain...), append([]int{-1}, rowMap...)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("212")).
		Padding(0, 1).
		Width(w).
		Render(head + "\n" + strings.Join(lines, "\n"))
}

func (m *fullModel) paletteView() string {
	if !m.paletteVisible || len(m.paletteItems) == 0 {
		m.ovPlain, m.ovMap = nil, nil
		return ""
	}
	const nameW = 10
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	// The selected description wears the same white as the name, minus the bold.
	selDesc := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255"))
	w := min(m.width-4, 64)
	innerW := max(1, w-4)
	n := len(m.paletteItems)
	// Constant height while filtering — see dialogRows. The palette gets its
	// own taller cap (paletteMaxRows): the point of `/` is to show every
	// command at once, not the twelve a picker settles for.
	room := max(1, min(paletteRoom(m.height), min(len(m.slashNames()), paletteMaxRows)))
	vis := room
	if n > room {
		vis = max(1, room-2)
	}
	off := 0
	if n > vis {
		off = max(0, min(m.paletteSel-vis/2, n-vis))
	}
	end := min(n, off+vis)
	var lines []string
	var plain []string
	var maps []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain), row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		maps = append(maps, idx)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		it := m.paletteItems[i]
		cmdCol := fmt.Sprintf("%-*s", nameW, it.cmd)
		if i == m.paletteSel {
			push(selStyle.Render("▶ "+cmdCol)+selDesc.Render(" "+it.desc), i)
		} else {
			push("   "+hintBoxStyle.Render(cmdCol)+dimStyle.Render(it.desc), i)
		}
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	// Hold the opened height with blank rows that map to no command.
	for len(lines) < room {
		push("", -1)
	}
	m.ovPlain, m.ovMap = plain, maps
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(lines, "\n"))
}

// taskPanel draws the session's todo list, or "" when the session has no
// tasks. The window is five rows by default — a longer plan counts what it
// hides and says which keys buy the rest — because a panel that lists every
// step squeezes the transcript out of the screen. ctrl+t expands the window to
// the whole list the frame can spare, and the wheel scrolls either window
// through the rows it cannot show at once. The height is decided here and View
// budgets the rows it actually drew, so the frame stays exactly the terminal
// height whatever the list looks like.
func (m *fullModel) taskPanel() string {
	if len(m.tasks) == 0 {
		m.taskScrollable, m.taskScroll = false, 0
		return ""
	}
	done := 0
	var open []core.Task
	for _, t := range m.tasks {
		if t.Status == core.TaskDone || t.Status == core.TaskSkipped {
			done++
			continue
		}
		open = append(open, t)
	}
	// How many steps a terminal of this height can show. The chrome below the
	// panel (composer, footer, hints, the viewport's minimum) costs about
	// eighteen rows; what the window has beyond two spare rows of that buys a
	// line of the list, up to five.
	maxRows := 2
	switch {
	case m.height >= 28:
		maxRows = 5
	case m.height >= 26:
		maxRows = 4
	case m.height >= 24:
		maxRows = 3
	}
	if m.taskPanelOpen {
		// ctrl+t hands the panel the rest of the frame: the chrome keeps its
		// rows and the list gets everything left over.
		maxRows = max(m.height-18, 6)
	}
	// The window is the list, not the whole plan: rows outside it stay one
	// wheel notch away. Everything done leaves the full list scrollable too —
	// a finished plan is worth reading back.
	full := open
	if len(open) == 0 {
		full = m.tasks
	}
	rows, tail, scrollable := full, "", len(full) > maxRows
	if scrollable {
		m.taskScroll = max(0, min(m.taskScroll, len(full)-maxRows))
		rows = full[m.taskScroll : m.taskScroll+maxRows]
		segs := make([]string, 0, 3)
		if m.taskScroll > 0 {
			segs = append(segs, fmt.Sprintf("▲%d", m.taskScroll))
		}
		if below := len(full) - maxRows - m.taskScroll; below > 0 {
			segs = append(segs, fmt.Sprintf("▼%d", below))
		}
		if !m.taskPanelOpen {
			segs = append(segs, "滚轮/ctrl+t")
		} else {
			segs = append(segs, "滚轮")
		}
		tail = strings.Join(segs, " · ")
	} else {
		m.taskScroll = 0
		if len(open) == 0 {
			// The plan fits its window: saying all done is the whole report.
			tail = "all done"
		} else {
			// With room left, the in-flight step says what finishing it means.
			for _, t := range open {
				if t.Status == core.TaskDoing && t.Description != "" {
					tail = t.Description
					break
				}
			}
		}
	}
	m.taskScrollable = scrollable

	pct := done * 100 / max(1, len(m.tasks))
	// The header wears the theme's ink at the brand's weight; the bar beside it
	// measures the plan in its own three fixed shades. Reasoning is the italic
	// grey block with the │ border — the plan of record should never read like it.
	head := taskHeadStyle.Render("▦ Tasks "+fmt.Sprintf("%d/%d", done, len(m.tasks))) +
		" " + taskProgressBar(pct, 10)

	// The plan is drawn as a rounded box: the header sits in the top edge like a
	// fieldset legend, the scroll hint (or "all done") in the bottom, and the
	// steps between them behind │ on both sides. That boundary is what separates
	// the plan from the reasoning block's single left bar, and it costs no extra
	// rows — the two edges take the place the header and the hint already held,
	// so the viewport below loses nothing and the list keeps its window. The
	// edge ink is fixed and neutral, out of applyTheme, so the box reads the
	// same on paper and on a dark canvas.
	boxW := max(20, m.width-1) // one column free at the edge: pending-wrap
	innerW := max(1, boxW-4)   // │ + a space on each side
	edge := taskEdgeStyle
	vbar := edge.Render("│")
	hbar := func(n int) string {
		return edge.Render(strings.Repeat("─", max(0, n)))
	}

	// Top edge: ╭─ head ────╮. The header keeps its own coloured runs (the bar's
	// shades, the theme's ink) while the rule wears the neutral edge colour.
	head = ansi.Truncate(head, max(1, boxW-5), "")
	out := []string{edge.Render("╭─") + " " + head + " " +
		hbar(boxW-5-lipgloss.Width(head)) + edge.Render("╮")}
	for _, t := range rows {
		line := ansi.Truncate("  "+taskMark(t), innerW, "")
		out = append(out, vbar+" "+line+strings.Repeat(" ", max(0, innerW-lipgloss.Width(line)))+" "+vbar)
	}
	// Bottom edge: the window's hint set into the rule, or a plain rule when
	// there is nothing to say. Either way the box is closed on all four sides.
	if tail != "" {
		styled := ansi.Truncate(dimStyle.Render(tail), max(1, boxW-5), "")
		out = append(out, edge.Render("╰─")+" "+styled+" "+
			hbar(boxW-5-lipgloss.Width(styled))+edge.Render("╯"))
	} else {
		out = append(out, edge.Render("╰"+strings.Repeat("─", boxW-2)+"╯"))
	}
	return strings.Join(out, "\n")
}

// taskMark renders one task row: a state glyph plus its subject.
func taskMark(t core.Task) string {
	switch t.Status {
	case core.TaskDoing:
		return busyStyle.Render("● " + t.Subject)
	case core.TaskDone:
		return addStyle.Render("✓ " + t.Subject)
	case core.TaskSkipped:
		return helpStyle.Render("– " + t.Subject)
	default:
		// The theme's own ink, unbolded: the list is the plan of record, readable
		// without the reasoning block's italic grey and without a slate that a
		// dark canvas would swallow.
		return pendingTaskStyle.Render("○ " + t.Subject)
	}
}

// refreshTasks rereads the todo list from the store. taskMsg keeps the cache
// current through the event stream, but a plan is durable state: a turn that
// ended while this tab was parked, a subscription that started a moment too
// late or a burst the bounded bus dropped would otherwise leave the header's
// count and the progress bar describing an older plan. Asking at the boundaries
// — a turn ending, a session being loaded — is what makes the panel honest.
func (m *fullModel) refreshTasks() {
	if m.app == nil || m.sid == "" {
		return
	}
	tasks, err := m.app.Store.ListTasks(context.Background(), m.sid)
	if err != nil {
		return // a failed read keeps the cache, which is better than an empty plan
	}
	m.tasks = tasks
}

// refreshPending rereads the session's holding area. The actor keeps the two
// lists apart and knows what is still in them — the engine takes the steers at
// a step boundary and a turn takes the queue when it starts — so the frame asks
// rather than remembering, and a wait cannot outlive the prompt it belongs to.
func (m *fullModel) refreshPending() {
	m.pendSteers, m.pendQueue = nil, nil
	if m.sid == "" {
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	m.pendSteers, m.pendQueue = act.Steers(), act.Inbox()
}

// steerForceCountdown is how many whole seconds the running turn still has to
// read an interjection before limits.steerForceAfter ends the work that cannot
// hear it. The oldest unread one is what the window belongs to, and a wait that
// is already over is not a countdown: the forced line in the transcript takes
// over the moment the clock runs out.
func (m *fullModel) steerForceCountdown() (int, bool) {
	// A frame with no app behind it has no configured window, so there is no
	// deadline to count down to.
	if m.app == nil {
		return 0, false
	}
	force := m.app.Cfg.Limits.SteerForce
	if force <= 0 || len(m.pendSteers) == 0 || m.pendSteers[0].ArrivedAt.IsZero() {
		return 0, false
	}
	left := force - time.Since(m.pendSteers[0].ArrivedAt)
	if left <= 0 {
		return 0, false
	}
	// Round keeps nanoseconds; the panel prints seconds.
	sec := int(left.Round(time.Second) / time.Second)
	if sec < 1 {
		sec = 1
	}
	return sec, true
}

// pendingPanel is the waiting area: what the user has handed over that the
// model has not read yet. An interjection already sits in the transcript as a
// user message, so this panel is what says it is still waiting to be read —
// without it the message looks delivered the moment it is sent, when the model
// may not look at it until the next step boundary.
//
// The two kinds are kept apart on purpose. A steer is already inside the turn
// and cannot be taken back; a queued prompt waits for the turn to end and can
// be cancelled. Saying "排队中" for both would tell someone their interjection
// did nothing, which is the opposite of what happened.
func (m *fullModel) pendingPanel() string {
	n := len(m.pendSteers) + len(m.pendQueue)
	if n == 0 {
		return ""
	}
	counts := make([]string, 0, 2)
	if len(m.pendSteers) > 0 {
		counts = append(counts, userStyle.Render(fmt.Sprintf("插话待读 %d", len(m.pendSteers))))
		if left, ok := m.steerForceCountdown(); ok {
			counts = append(counts, dimStyle.Render(fmt.Sprintf("%ds 后强制采纳", left)))
		}
	}
	if len(m.pendQueue) > 0 {
		counts = append(counts, dimStyle.Render(fmt.Sprintf("排队 %d（/cancel 可撤）", len(m.pendQueue))))
	}
	lines := []string{taskHeadStyle.Render("⚑ ") + strings.Join(counts, dimStyle.Render(" · "))}
	// Three rows is what a wait can claim before it is a wall of text: the
	// newest of each kind is what someone is checking, and the count above
	// already says how many more there are.
	const maxRows = 3
	shown := 0
	for _, group := range []struct {
		items  []core.Prompt
		prefix string
		style  lipgloss.Style
	}{
		{m.pendSteers, "  ‹ ", userStyle},
		{m.pendQueue, "  › ", dimStyle},
	} {
		for _, p := range group.items {
			if shown == maxRows {
				break
			}
			shown++
			text := oneline(p.Text)
			if text == "" {
				// An older record kept the id alone; naming that is better than
				// drawing an empty row that looks like a broken render.
				text = p.ID
			}
			lines = append(lines, group.style.Render(group.prefix+text))
		}
	}
	if left := n - shown; left > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("  …还有 %d 条", left)))
	}
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], m.width, "")
	}
	return strings.Join(lines, "\n")
}

func (m *fullModel) View() string {
	if !m.ready {
		return "loading…"
	}

	rule := ruleStyle.Render(strings.Repeat("─", max(1, m.width)))

	// top bar: brand + permission mode chip at left, MCP / skills counts at right
	chip, tip := modeChip(m.mode, nextMode(m.mode))
	left := brandStyle.Render(brandName) + " " + dimStyle.Render(version.Version)
	for _, p := range []string{chip, tip} {
		if lipgloss.Width(left)+1+lipgloss.Width(p) > m.width {
			break
		}
		left += " " + p
	}
	nMCP := len(m.app.Cfg.MCP.Servers)
	nSkills := 0
	if m.app.Skills != nil {
		nSkills = len(m.app.Skills.List())
	}
	right := dimStyle.Render(fmt.Sprintf("%d MCP · %d skill%s", nMCP, nSkills, plural(nSkills)))
	// The counts must survive the frame pipeline: JoinVertical below pads this
	// row out to the rule's full width, and tabbedModel.View then crops every
	// row one cell short of the edge. Laid out at width-1 the crop would eat
	// the last glyph — the plural "s" of "skills" — and a row reaching the edge
	// trips the terminal's pending-wrap, which repaints that glyph over and
	// over ("skill" ending as "skillll"). Two cells short keep the word whole
	// after the pad-and-crop. The right group is ellipsized, not dropped whole.
	top := left
	if avail := m.width - 2 - lipgloss.Width(left) - 1; avail > 1 {
		if lipgloss.Width(right) > avail {
			right = ansi.Truncate(right, avail, "…")
		}
		if gap := m.width - 2 - lipgloss.Width(left) - lipgloss.Width(right); gap > 0 {
			top = left + strings.Repeat(" ", gap) + right
		}
	}

	// the composer: a >_ marker in the plate's own ink, no rules around
	// it. Its height follows the rows the textarea actually renders, so the
	// caret row is never clipped — a clipped caret would make the terminal
	// compose input land somewhere else entirely.
	want := m.composerHeight()
	if m.textarea.Height() != want {
		m.textarea.SetHeight(want)
	}
	taLines := strings.Split(m.textarea.View(), "\n")
	if len(taLines) > want {
		taLines = taLines[:want]
	}
	for len(taLines) < want {
		taLines = append(taLines, "")
	}
	mark := ">_"
	gap := inputPlate.Render(" ")
	// The field's own rows, before the plate's colouring: what a drag on the
	// composer copies, and how many rows the drag can cover. The marker and the
	// slab's width padding are chrome, so they stay out of here. An empty field
	// shows only the placeholder, which is nobody's text to copy.
	m.taPlain = nil
	if m.textarea.Value() != "" {
		m.taPlain = make([]string, len(taLines))
		for i, l := range taLines {
			m.taPlain[i] = strings.TrimRight(ansi.Strip(l), " ")
		}
	}
	// Every row is stretched to the full width in the plate colour. Two holes
	// had to be closed for the slab to read as one piece: the textarea's
	// viewport pads each row to its width with UNSTYLED spaces (the value view
	// pads with styled ones, the placeholder view does not pad at all), so the
	// fill is trimmed and slab's own padding — which does carry the background —
	// repaints it grey; and the box's colourless side padding is gone, slab's
	// padding(0,1) sits inside the plate instead.
	slab := inputPlate.Width(m.width).Padding(0, 1)
	for i, l := range taLines {
		l = strings.TrimRight(l, " ")
		if i == 0 {
			taLines[i] = slab.Render(mark + gap + l)
		} else {
			taLines[i] = slab.Render("   " + l)
		}
	}
	// no rules any more: the grey plate is the frame itself. A grey row above
	// and below gives the field height even while it holds a single input row
	// — and the frame's line count is unchanged (two borders traded for two
	// padding rows), so every line mapping above it still holds.
	box := inputPlate.Width(m.width).Padding(1, 0).Render(strings.Join(taLines, "\n"))

	// The plate's rows in screen order are: the slab's top padding row, the
	// field's rows, the slab's bottom padding row. A drag covers the field only,
	// so the highlight lands one row into the box.
	if m.selComposer && m.selPainted() {
		boxRows := strings.Split(box, "\n")
		lo, hi := max(0, min(m.selStart, m.selEnd)), min(max(m.selStart, m.selEnd), len(m.taPlain)-1)
		for i := lo; i <= hi; i++ {
			if j := composerFieldRow + i; j < len(boxRows) {
				from, to := m.selCols(i, composerColOff)
				boxRows[j] = selRenderRange(boxRows[j], from, to)
			}
		}
		box = strings.Join(boxRows, "\n")
	}

	hint := m.liveHints()
	if hint == "" {
		hint = " "
	}
	footer := m.footerLine()
	// Any single-row part that is wider than the terminal would wrap and add a
	// row to the frame, so it is cut one cell short of the edge instead: the
	// last column is where the terminal's pending-wrap marker bites.
	rowW := max(1, m.width-1)
	top, hint, footer = ansi.Truncate(top, rowW, ""), ansi.Truncate(hint, rowW, ""), ansi.Truncate(footer, rowW, "")

	// An overlay (question / picker / palette / update confirm) sits between the
	// transcript and the composer.
	overlay := ""
	if m.form != nil {
		overlay = m.formView()
	} else if m.pendingPerm != nil {
		overlay = m.permView()
	} else if m.pendingUpdate != nil {
		overlay = m.updatePanelView()
	} else if m.picker != nil {
		overlay = m.pickerView()
	} else if m.paletteVisible {
		overlay = m.paletteView()
	}

	// The frame has to be exactly as tall as the screen: bubbletea drops the
	// first lines of an over-tall frame, which would shift every row that mouse
	// clicks are mapped to. Whatever is left after the fixed chrome belongs to
	// the viewport, and on a very short terminal the optional rows go away in a
	// fixed order — the blank line, the answer gap, the IME row, the overlay,
	// the hint.
	footerH, hintH, imeH, boxH := lipgloss.Height(footer), lipgloss.Height(hint), 1, lipgloss.Height(box)
	// panelH is the todo panel, which is the first chrome to go on a short
	// terminal: the transcript is what the user came to read.
	panel := m.taskPanel()
	panelH := 0
	if panel != "" {
		panelH = lipgloss.Height(panel)
	}
	// The waiting area goes before the plan does: it says what a message the
	// person just sent is doing, but the plan of record is what the panel is
	// there for, and a terminal too short for both keeps the one that lasts.
	pend := m.pendingPanel()
	pendH := 0
	if pend != "" {
		pendH = lipgloss.Height(pend)
	}
	// Four slots sit between the transcript and the plate: the blank that keeps
	// an answer's last line off whatever follows it, the turn's heartbeat (one
	// breathing row while a turn runs, and no rows at all when it does not), the
	// notice, and the hint — the hint last, so the keys and the workspace sit
	// against the composer they describe. Their row numbers are the same for the
	// whole turn: a frame one row taller than the terminal has its first line
	// dropped by the event loop, which shifts the mouse's mapping of every row
	// under it.
	live := m.liveRow()
	liveH := 0
	if live != "" {
		liveH = lipgloss.Height(live)
	}
	// The notice rides a row that is in the frame either way, so it can neither
	// move the composer nor shift the rows the mouse maps onto; the leading cell
	// is the one column the frame keeps free of ink, and rowW is where the
	// terminal's pending-wrap would bite.
	notice := ansi.Truncate(" "+m.statusLine(), rowW, "")
	gapH, noticeH := 1, 1
	overlayH := 0
	if overlay != "" {
		overlayH = lipgloss.Height(overlay)
	}
	header := []string{rule, top, rule, ""}
	// chrome is how many rows the frame joins with a one-row transcript, which is
	// the height the drop ladder is testing against.
	chrome := func() int {
		return len(header) + panelH + pendH + 1 + overlayH + gapH + liveH + noticeH + hintH + boxH + footerH + imeH
	}
	if chrome() > m.height && pend != "" {
		pend, pendH = "", 0
	}
	if chrome() > m.height && panel != "" {
		panel, panelH = "", 0
	}
	if chrome() > m.height {
		header = header[:3]
	}
	if chrome() > m.height && gapH == 1 {
		gapH = 0
	}
	if chrome() > m.height && imeH == 1 {
		imeH = 0
	}
	if chrome() > m.height && overlay != "" {
		overlay, overlayH = "", 0
	}
	// The hint row goes before the heartbeat does, not after it: the keys it
	// lists still work either way, while the rows that say the task is
	// alive rather than hung are the thing nobody can substitute for.
	if chrome() > m.height && liveH > 0 && hintH == 1 {
		hint, hintH = "", 0
	}
	if chrome() > m.height && hintH == 1 {
		hint, hintH = "", 0
	}
	if chrome() > m.height && liveH > 0 {
		live, liveH = "", 0
	}
	vpTop := len(header) + panelH + pendH
	h := max(1, m.height-vpTop-gapH-liveH-noticeH-footerH-hintH-imeH-boxH-overlayH)
	if m.viewport.Height != h {
		// Only the width decides how the transcript is wrapped: rebuilding it
		// because a row appeared or disappeared cost ~140ms on a long history,
		// which is what made the pickers and the composer feel laggy. The centred
		// welcome panel is the one piece laid out against the height.
		m.viewport.Height = h
		if len(m.messages) == 0 && len(m.liveTrail) == 0 && len(m.watchTail) == 0 {
			m.render()
		} else if m.stickBottom {
			m.viewport.GotoBottom()
		}
	}
	m.vpTop = vpTop
	// Where the todo panel actually sits in this frame: the header's rows, then
	// the panel, then the waiting area, then the transcript. The wheel needs the
	// plan's own range — and only that — to tell a scroll over the plan from a
	// scroll over the transcript.
	if panel != "" {
		m.panelTop, m.panelRows = len(header), panelH
	} else {
		m.panelTop, m.panelRows = 0, 0
	}
	// The rows between the viewport and the plate are the blank, the heartbeat
	// while a turn runs, the notice and the hint; inside the plate the slab's own
	// top padding comes first. composerFieldTop is the first typed row, which is
	// what a drag maps onto.
	m.composerFieldTop = vpTop + h + overlayH + gapH + liveH + noticeH + hintH + composerFieldRow
	// Record where the dialog actually landed so the mouse can map onto it: the
	// first content row sits just under the viewport and the overlay's border.
	if overlay != "" {
		m.ovTop = vpTop + h + 1
	} else {
		m.ovPlain, m.ovMap, m.ovTop = nil, nil, 0
	}

	parts := append([]string{}, header...)
	if panel != "" {
		parts = append(parts, panel)
	}
	if pend != "" {
		parts = append(parts, pend)
	}
	parts = append(parts, m.viewport.View())
	if overlay != "" {
		parts = append(parts, overlay)
	}
	if gapH == 1 {
		parts = append(parts, "")
	}
	// The turn's heartbeat, on its own rows, with the blank above it kept blank:
	// that separation is what makes the block read as the page's own status
	// instead of more of the answer it follows.
	if liveH > 0 {
		parts = append(parts, live)
	}
	if noticeH == 1 {
		parts = append(parts, notice)
	}
	if hint != "" {
		parts = append(parts, hint)
	}
	parts = append(parts, box, footer)
	// The blank last row is where the terminal parks its cursor, so an IME
	// composition window opens below the status line instead of over the
	// transcript.
	if imeH == 1 {
		parts = append(parts, "")
	}
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// composerMaxRows is the tallest the composer ever grows: a longer message scrolls
// inside it rather than taking the screen away from the transcript.
const composerMaxRows = 6

// composerHeight is the composer's row count, kept across frames. The text and
// the width are what decide it, and neither of them moves while a turn streams,
// so a pasted page of text would otherwise be re-wrapped every stream
// flush — and, before wrapRows measured a row once instead of once per word, that
// cost grew with the square of the message.
func (m *fullModel) composerHeight() int {
	v, w := m.textarea.Value(), m.textarea.Width()
	if v != m.compText || w != m.compWidth {
		m.compText, m.compWidth = v, w
		m.compRows = min(composerMaxRows, max(1, composerRows(v, w)))
	}
	return m.compRows
}

// composerRows counts the screen rows a composer value needs when soft-wrapped
// at the given width. It stops as soon as the ceiling is reached: the caller can
// not tell six rows from sixty, and a pasted page should not be wrapped row by
// row to find that out.
func composerRows(value string, w int) int {
	rows := 0
	for _, l := range strings.Split(value, "\n") {
		rows += max(1, len(wrapRows(l, w)))
		if rows >= composerMaxRows {
			return rows
		}
	}
	return max(1, rows)
}

// fmtTokenTotal spells the session's token spend the way a bill does: exact,
// grouped by thousands, and named. An arrow in front of a rounded 12.8k reads as
// decoration rather than as a count.
func fmtTokenTotal(n int) string {
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	b.WriteString(" tokens")
	return b.String()
}

// contextOccupancy is what the model's window holds for the next request: the
// occupancy the runtime last reported, which a compaction moves, and a session
// whose rows predate occupancy tracking falls back to the cumulative total.
func (m *fullModel) contextOccupancy() int {
	if m.usage.ContextTokens > 0 {
		return m.usage.ContextTokens
	}
	return m.usage.Input
}

// contextPct is that occupancy as a percentage of the model's window.
func (m *fullModel) contextPct() int {
	return min(100, max(0, m.contextOccupancy()*100/max(1, m.contextWindow())))
}

// shouldFoldAfterTurn is the after-turn decision, apart from the act of folding:
// a window the engine would not ask the next question with, a policy that allows
// the runtime to fold on its own, and an occupancy this page has not already
// tried to fold. Anything still folding, or no session to fold, rules it out.
func (m *fullModel) shouldFoldAfterTurn() bool {
	// compaction.auto off means the person asked to decide every fold; this page
	// does not get to overrule that from a gauge reading.
	if m.sid == "" || m.compacting || !m.app.Cfg.Compaction.Auto {
		return false
	}
	occ := m.contextOccupancy()
	return occ >= m.foldLine() && m.autoCompactAt != occ
}

// foldLine is the occupancy at which the runtime starts folding history, in
// tokens: the model's window minus the answer reserve the engine keeps for
// itself. It is copied from agent.Engine.contextLimit rather than reinvented
// here because the gauge, the idle hint and this page's own after-turn fold all
// have to mean the same line the turn acts on. Reading 100% instead — as this
// file used to — leaves the whole band between the two unclaimed: the turn is
// over, the window is effectively gone, and nothing folds until the next prompt
// pays for a fold before it asks the model. That wait is the "I have to type
// something for it to compact" the user feels.
func (m *fullModel) foldLine() int {
	window := m.contextWindow()
	reserve := m.app.Cfg.Compaction.Buffer
	if reserve <= 0 {
		reserve = 16000
	}
	if reserve > window/2 {
		reserve = window / 2
	}
	return max(1, window-reserve)
}

// autoCompactAfterTurn folds the history when a turn has just ended on a window
// the engine would not have asked the next question with. The footer's hint told
// the user to run /compact; making them type it after every long turn is the same
// command written twice, so the fold happens on its own here — asynchronously,
// through the same path /compact drives, so the progress row and the corrected
// gauge come over the watcher. The attempt is remembered by the occupancy it
// fired on: a session that cannot fold any further is not compacted again until
// something new fills it.
func (m *fullModel) autoCompactAfterTurn() {
	if !m.shouldFoldAfterTurn() {
		return
	}
	m.autoCompactAt = m.contextOccupancy()
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	// An actor that already owns a run (a queued prompt that started the moment
	// this turn ended) refuses the fold; the next turn's pre-turn check compacts
	// before it asks the model, so nothing is lost by not insisting here.
	if err := act.Compact(context.Background()); err != nil {
		m.autoCompactAt = 0
		return
	}
	m.note("上下文快满了 — 正在自动压缩，下一次提问直接开始")
}

// rebuildFileStats tallies the files the session's own tool calls touched,
// deduplicated by path, into read/edit/delete buckets for the hint row. The
// transcript's tool lines are pre-styled text whose arguments are truncated
// and quoted, so the tally reads the durable structured parts instead; a
// full rebuild from the actor's messages keeps it idempotent across turns,
// session switches and restarts.
//
// This is the in-memory pass, and it is deliberately only half the answer: a
// delegated child's tool calls live in the child's own messages, never in the
// parent's, so a session that spent its turn in subagents would report the few
// files the parent touched itself. refreshFileStats follows it with the tree.
func (m *fullModel) rebuildFileStats(msgs []*core.Message) {
	read, edit, del := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	add, delLines := 0, 0
	for _, msg := range msgs {
		tallyFiles(msg, read, edit, del)
		a, d := tallyLineChanges(msg)
		add, delLines = add+a, delLines+d
	}
	m.fileReadSet, m.fileEditSet, m.fileDelSet = read, edit, del
	m.fileAdd, m.fileDel = add, delLines
}

// tallyFiles folds one message's tool calls into the three buckets.
func tallyFiles(msg *core.Message, read, edit, del map[string]struct{}) {
	if msg == nil || msg.Role != core.RoleAssistant {
		return
	}
	for _, p := range msg.Parts {
		if p == nil || p.Type != core.PartTool || p.Tool == nil {
			continue
		}
		var set map[string]struct{}
		switch p.Tool.Name {
		case "read", "list_dir", "read_many":
			set = read
		case "edit", "write", "move_file":
			set = edit
		case "delete_file":
			set = del
		default:
			continue
		}
		for _, path := range toolFilePaths(p.Tool) {
			set[path] = struct{}{}
		}
	}
}

// fileStatsWalkBudget bounds one tree walk. A delegation that outlives it is
// tallied as far as it was read, which is the same bargain as the bound on the
// children consulted: the footer answers "roughly what did this touch", and it
// answers late rather than not at all.
const fileStatsWalkBudget = 10 * time.Second

// fileStatsMaxSessions caps the nodes consulted, because a breadth-first walk
// over a session that delegated in waves reaches hundreds of children and the
// newest ones are the ones that say what the turn was about.
const fileStatsMaxSessions = 200

// fileStatsMsg carries the delegation tree's tally back to the UI thread. It is
// keyed by the session it was taken for: a walk that finishes after a switch
// describes a conversation nobody is looking at.
type fileStatsMsg struct {
	sid             string
	read, edit, del map[string]struct{}
	add, delLines   int
}

// refreshFileStats tallies what is on screen at once and then hands the wider
// answer to a goroutine: reading every delegated session's messages out of the
// store is work that cannot happen between two frames, and a footer that
// arrives a moment late still arrives.
func (m *fullModel) refreshFileStats(msgs []*core.Message) {
	m.rebuildFileStats(msgs)
	if m.sid == "" || m.prog == nil {
		return
	}
	sid, application := m.sid, m.app
	// The caller's slice is a deep copy of the actor's messages, so the walk
	// owns it for as long as it needs it.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fileStatsWalkBudget)
		defer cancel()
		m.prog.Send(tallyFileTree(ctx, application, sid, msgs))
	}()
}

// tallyFileTree walks the delegation tree breadth-first from the root and
// tallies every session's tool calls into one set of buckets, so a file read by
// the parent and again by a child is still one file. Children come from the
// record rather than the live registry because the registry forgets a child when
// it evicts it, and by then the reading is the whole point: what did the turn
// look at.
func tallyFileTree(ctx context.Context, a *app.App, rootID string, rootMsgs []*core.Message) fileStatsMsg {
	read, edit, del := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	add, delLines := 0, 0
	for _, msg := range rootMsgs {
		tallyFiles(msg, read, edit, del)
		ad, dl := tallyLineChanges(msg)
		add, delLines = add+ad, delLines+dl
	}
	seen := map[string]bool{rootID: true}
	frontier, walked := []string{rootID}, 0
	for len(frontier) > 0 && walked < fileStatsMaxSessions {
		var next []string
		for _, cur := range frontier {
			if ctx.Err() != nil || walked >= fileStatsMaxSessions {
				break
			}
			kids, err := a.Store.ListChildSessions(ctx, cur)
			if err != nil {
				continue
			}
			for _, k := range kids {
				if seen[k.ID] {
					continue
				}
				seen[k.ID] = true
				walked++
				next = append(next, k.ID)
				// A child whose messages cannot be read is a child that is
				// counted as having touched nothing; the walk carries on.
				msgs, err := a.Store.Messages(ctx, k.ID)
				if err != nil {
					continue
				}
				for i := range msgs {
					tallyFiles(&msgs[i], read, edit, del)
					ad, dl := tallyLineChanges(&msgs[i])
					add, delLines = add+ad, delLines+dl
				}
			}
		}
		frontier = next
	}
	return fileStatsMsg{sid: rootID, read: read, edit: edit, del: del, add: add, delLines: delLines}
}

// tallyLineChanges estimates the session's added and deleted lines from the
// mutating calls' own arguments: a write replaces whole content, an edit's
// old/new strings are the lines it removed and added, a delete removes whatever
// the file had (its size at call time is unknown, so a deletion is one line
// until git says otherwise). It is an estimate by design — the footer answers
// "roughly how big was the change" — and it moves with the turn instead of
// waiting for a git consult, which is why the hint row reads it rather than
// the footer's numstat.
func tallyLineChanges(msg *core.Message) (add, del int) {
	if msg == nil || msg.Role != core.RoleAssistant {
		return 0, 0
	}
	for _, p := range msg.Parts {
		if p == nil || p.Type != core.PartTool || p.Tool == nil {
			continue
		}
		t := p.Tool
		input := t.Input
		if len(input) == 0 && t.RawInput != "" {
			var mm map[string]any
			if json.Unmarshal([]byte(t.RawInput), &mm) == nil {
				input = mm
			}
		}
		switch t.Name {
		case "write":
			if c, ok := input["content"].(string); ok {
				add += countLines(c)
			}
		case "edit", "multi_edit":
			add += countLines(editField(input, "newString"))
			del += countLines(editField(input, "oldString"))
			if edits, ok := input["edits"].([]any); ok {
				for _, e := range edits {
					em, ok := e.(map[string]any)
					if !ok {
						continue
					}
					add += countLines(editField(em, "newString"))
					del += countLines(editField(em, "oldString"))
				}
			}
		case "delete_file":
			del++
		}
	}
	return add, del
}

// editField reads one edit call's old/new text under either spelling the wire
// has used: the schema says oldString/newString, and transcripts written before
// that spelling settled carry old_string/new_string.
func editField(input map[string]any, camel string) string {
	if s, ok := input[camel].(string); ok {
		return s
	}
	lower := strings.ToLower(camel[:1]) + camel[1:]
	lower = lower[:1] + strings.ReplaceAll(lower[1:], "S", "_s")
	if s, ok := input[lower].(string); ok {
		return s
	}
	return ""
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// toolFilePaths pulls the file arguments out of one tool call. Parts written
// before Input was persisted only carry RawInput, so the JSON is decoded as
// the fallback the transcript preview already uses.
func toolFilePaths(t *core.ToolPart) []string {
	input := t.Input
	if len(input) == 0 && t.RawInput != "" {
		var mm map[string]any
		if json.Unmarshal([]byte(t.RawInput), &mm) == nil {
			input = mm
		}
	}
	var out []string
	add := func(s string) {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	if s, ok := input["path"].(string); ok {
		add(s)
	}
	// A move renames both ends; counting only the source would hide the file
	// that now exists.
	if s, ok := input["to"].(string); ok {
		add(s)
	}
	if ps, ok := input["paths"].([]any); ok {
		for _, v := range ps {
			if s, ok := v.(string); ok {
				add(s)
			}
		}
	}
	return out
}

// fileStatsPiece renders the session's change tally in the git idiom: +lines
// added in the green the answer uses for additions, −lines deleted in the red
// deletions wear everywhere else. The numbers come from the mutating calls'
// own old/new text (see tallyLineChanges), so they show as the turn edits
// rather than only after git is consulted. A session that has touched nothing
// shows nothing at all. It rides the hint row (see hintTail).
func (m *fullModel) fileStatsPiece() string {
	if m.fileAdd <= 0 && m.fileDel <= 0 {
		return ""
	}
	pieces := make([]string, 0, 2)
	if m.fileAdd > 0 {
		pieces = append(pieces, addStyle.Render("+"+strconv.Itoa(m.fileAdd)))
	}
	if m.fileDel > 0 {
		pieces = append(pieces, delStyle.Render("-"+strconv.Itoa(m.fileDel)))
	}
	return strings.Join(pieces, " ")
}

// footerLine builds the status line under the composer: the model, the context
// gauge, what the session has spent, the git counts and, mid-turn, the working
// marker. Pieces are dropped from the right when the terminal is too narrow,
// because a wrapped footer would add a row to the frame — and that is also why
// the workspace and the file tally are no longer on it (see hintTail): they sat
// last, so they were always the first two to be cut.
func (m *fullModel) footerLine() string {
	name := m.model
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	// The gauge reads how full the window is right now, not what the session has
	// spent over its lifetime, so a compaction can bring it back down.
	pct := m.contextPct()
	sep := dimStyle.Render("  ·  ")
	tok := func(s string) string { return dimStyle.Render(s) }
	// The model ID wears the brand's weight, because it is the one footer piece worth
	// spotting at a glance. The trailing " Model" word stays dim.
	model := brandStyle.Render(name) + tok(" Model")
	ctx := tok("ctx") + " " + progressBarWidth(pct, 10) + " " + tok(strconv.Itoa(pct)+"%")
	// What the conversation has spent over its lifetime, input plus output,
	// accumulated turn by turn. A session nobody has answered yet shows no piece
	// at all; compaction rewrites the context but never refunds what was already
	// generated.
	spend := ""
	if in, out := m.usage.Input, m.usage.Output; in+out > 0 {
		spend = tok(fmtTokenTotal(in + out))
	}
	git := ""
	if m.gitRepo {
		git = addStyle.Render("+"+strconv.Itoa(m.gitAdd)) + " " + delStyle.Render("-"+strconv.Itoa(m.gitDel))
	}
	status := ""
	if m.busy {
		// The busy turn's elapsed timer lives here: the footer marker already says
		// work is running, so the counter belongs beside it rather than on the
		// hint row. The spin tick repaints this every frame.
		el := time.Since(m.turnStart).Truncate(time.Second)
		status = busyStyle.Render("● working " + el.String())
	}

	// What the row used to carry: the workspace path and the file tally. Both
	// moved up to the hint row (see hintTail), which has the width they need on
	// an idle screen — this line was long enough that a narrow terminal cut those
	// two off every time, and they are the two pieces nobody picks a fight over.
	pieces := []string{model, ctx}
	if spend != "" {
		pieces = append(pieces, spend)
	}
	if git != "" {
		pieces = append(pieces, git)
	}
	if status != "" {
		pieces = append(pieces, status)
	}
	for lipgloss.Width(strings.Join(pieces, sep)) > m.width && len(pieces) > 1 {
		pieces = pieces[:len(pieces)-1]
	}
	return strings.Join(pieces, sep)
}

// progressBarWidth renders a determinate bar of the given number of cells. The
// fill darkens as the window fills up: the gauge is a warning light before it is
// a measurement.
func progressBarWidth(pct, cells int) string {
	pct = max(0, min(100, pct))
	fill := ctxLowStyle
	switch {
	case pct > 80:
		fill = ctxHighStyle
	case pct >= 50:
		fill = ctxMidStyle
	}
	filled := (pct*cells + 50) / 100
	return fill.Render(strings.Repeat("▓", filled)) +
		dimStyle.Render(strings.Repeat("░", cells-filled))
}

// taskProgressBar renders the plan's own bar of the given number of cells. It is
// a measurement, not a warning light, so the shades go the other way from the
// context gauge: grey while only the first third is done, amber once more than
// that has landed, green when nothing is left. These four styles sit out of
// applyTheme on purpose — the plan's progress has to read identically under
// dark, light, monokai, beige and pink.
func taskProgressBar(pct, cells int) string {
	pct = max(0, min(100, pct))
	fill := taskBarLow
	switch {
	case pct >= 100:
		fill = taskBarFull
	case pct > 33:
		fill = taskBarMid
	}
	filled := (pct*cells + 50) / 100
	return fill.Render(strings.Repeat("▓", filled)) +
		taskBarTrk.Render(strings.Repeat("░", cells-filled))
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// spinFrames animates running work (tool calls, busy hint) like ⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏.
var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// compactionSeconds guesses how long one context compaction takes from the size
// of the transcript it has to read. The runtime reports start and finish only, so
// this is what the progress bar is measured against; an unknown size keeps the
// old flat guess.
func compactionSeconds(tokens int) time.Duration {
	if tokens <= 0 {
		return 8 * time.Second
	}
	secs := 3 + tokens/1500
	if secs < 4 {
		secs = 4
	}
	if secs > 30 {
		secs = 30
	}
	return time.Duration(secs) * time.Second
}

// compactPct is how far the running compaction has got. The runtime reports the
// start and the finish only, so the bar fills against compactionSeconds' guess at
// how long a transcript this size takes, and stops just short of done until the
// summary actually lands.
func (m *fullModel) compactPct() int {
	secs := compactionSeconds(0).Seconds()
	if m.compactEst > 0 {
		secs = m.compactEst.Seconds()
	}
	return min(95, int(time.Since(m.compactStart).Seconds()*100/secs))
}

// compactRow is the transcript's live compaction row: the spinner, the bar, the
// percentage, and what the run is folding up. It is redrawn in place on every
// animation tick, so a compaction reads as a step of the conversation on the page
// the user is looking at rather than as a status blip at the other end of it.
func (m *fullModel) compactRow() string {
	f := spinFrames[m.spinIdx%len(spinFrames)]
	pct := m.compactPct()
	row := busyStyle.Render(f+" 正在压缩上下文…") + "  " + progressBar(pct) + " " +
		dimStyle.Render(strconv.Itoa(pct)+"%")
	if m.compactN > 0 {
		row += dimStyle.Render(fmt.Sprintf("  (%d 条对话折叠为摘要 · 逐字保留 %d 条)", m.compactN, m.compactKept))
	}
	return row
}

// placeCompactBlock puts the live compaction row at the end of the transcript, or
// rewrites the row already sitting there, without building a frame: the caller
// decides when one is worth rendering, so a tick that moves both the trail and the
// bar paints once.
func (m *fullModel) placeCompactBlock(body string) {
	if m.compactBlock < 0 || m.compactBlock >= len(m.messages) {
		m.compactBlock = len(m.messages)
		m.messages = append(m.messages, tb{body: body})
		return
	}
	m.messages[m.compactBlock].body = body
}

// finishCompactRow turns the live row into its final text and releases the index:
// after this the transcript keeps the line as history and a tick can no longer
// repaint it. With no live row to rewrite — a completion for a compaction that
// started before the screen was cleared — the line is pushed as a fresh block,
// because what the context is reading now is worth the row.
func (m *fullModel) finishCompactRow(row string) {
	m.compacting = false
	idx := m.compactBlock
	m.compactBlock = -1
	if idx >= 0 && idx < len(m.messages) {
		m.messages[idx].body = row
		m.render()
		return
	}
	m.push(row)
}

// fmtTokensShort is the status-line form of a token count: 12.3k rather than
// 12345, the plain number below a thousand.
func fmtTokensShort(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return strconv.Itoa(n)
}

// compactDoneRow is what the live row becomes once the summary lands. The number
// that matters there is not the summary's size but the space the window has got
// back: a compaction the footer still reads as 100% full looks to the user like a
// compaction that did nothing.
func compactDoneRow(summaryTokens, occ, window int) string {
	row := addStyle.Render("✓ 上下文已压缩")
	if summaryTokens > 0 {
		row += dimStyle.Render(" · 摘要 ~" + fmtTokensShort(summaryTokens))
	}
	if occ > 0 && window > 0 {
		pct := min(100, max(0, occ*100/max(1, window)))
		row += dimStyle.Render(fmt.Sprintf(" · ctx %d%% · 剩余可用 ~%s tokens", pct, fmtTokensShort(max(0, window-occ))))
	}
	return row
}

// progressBar renders a 12-cell determinate bar for a percentage.
func progressBar(pct int) string {
	const cells = 12
	pct = max(0, min(100, pct))
	filled := (pct*cells + 50) / 100
	return barStyle.Render(strings.Repeat("▓", filled)) +
		dimStyle.Render(strings.Repeat("░", cells-filled))
}

// toolChipStyle picks the background chip for one tool by family: what a
// person must watch (delegation), what touches the machine (execution), what
// touches the files (write), what only reads (lookup), and what steers the
// turn itself (flow). The names follow internal/tool; the bool says whether the
// name belongs to a family at all — an unknown tool, an MCP server's or one
// added later, keeps the unchipped bold row rather than being filed under a
// guessed colour.
func toolChipStyle(name string) (lipgloss.Style, bool) {
	switch name {
	case "subagent", "workflow":
		return toolDelegationStyle, true
	case "shell", "execute", "terminal", "git", "job", "background", "shellsession":
		return toolExecStyle, true
	case "edit", "write", "multi_edit", "patch", "delete_file", "move_file":
		return toolWriteStyle, true
	case "read", "read_many", "list_dir", "glob", "grep", "inspect_file", "get_file_outline",
		"lsp", "lsp_rename", "get_diagnostics", "webfetch", "websearch", "browser":
		return toolReadStyle, true
	case "todo", "question", "skill", "memory":
		return toolFlowStyle, true
	}
	return toolStyle, false
}

// toolLabel renders a tool's label: a plain asterisk in the row's own ink, then
// the uppercased name centred inside a chip that claims only the cells the name
// needs plus one of air on each side. Past the cap the name gives way with an
// ellipsis rather than widening the row.
func toolLabel(name string) string {
	label := strings.ToUpper(name)
	st, ok := toolChipStyle(name)
	if !ok {
		return "* " + label
	}
	w := min(runewidth.StringWidth(label)+2, toolChipWidthMax)
	label = runewidth.Truncate(label, w, "…")
	return "* " + st.Width(w).Align(lipgloss.Center).Render(label)
}

// toolGlyph is the state mark at the front of a tool row: a turning spinner
// while the call has the floor (spin is the current frame), then a ✓/✗ status
// mark. A child session's live line wears the same mark under its parent's card,
// so both rows are read with one legend — which is why it takes the state rather
// than the part.
func toolGlyph(state, spin string) string {
	switch state {
	case core.StateDone:
		return addStyle.Render("✓")
	case core.StateError:
		return delStyle.Render("✗")
	case core.StateQueued:
		// A call that has not been handed the floor does not spin, and it says so in
		// words. The spinner is the one thing on the row that proves work is happening
		// to *this* call, and spending it on a queue taught the reader to blame the
		// tool for the wait in front of it — a shell behind four edits used to look
		// busy for forty seconds and then report forty seconds it never worked.
		return dimStyle.Render("…")
	default:
		if spin != "" {
			return busyStyle.Render(spin)
		}
		return dimStyle.Render("…")
	}
}

// toolLine renders one tool activity line: a turning spinner while running
// (spin is the current frame), then a ✓/✗ status mark with the duration.
func toolLine(t *core.ToolPart, spin string) string {
	glyph := toolGlyph(t.State, spin)
	arg := toolArgPreview(t)
	if arg != "" {
		arg = dimStyle.Render(arg) + " "
	}
	line := "  " + glyph + " " + toolLabel(t.Name) + " " + arg
	if t.State == core.StateQueued {
		line += dimStyle.Render("· 待执行")
	}
	if t.State == core.StateDone && !t.StartedAt.IsZero() && !t.EndedAt.IsZero() {
		if d := t.EndedAt.Sub(t.StartedAt); d >= 100*time.Millisecond {
			line += dimStyle.Render(fmt.Sprintf(" · %.1fs", d.Seconds()))
		}
	}
	if t.State == core.StateError && t.Error != "" {
		e := t.Error
		if r := []rune(e); len(r) > 80 {
			e = string(r[:80]) + "…"
		}
		line += errStyle.Render(" " + e)
	}
	return line
}

// blocksFromMessage converts a persisted message into ordered transcript
// blocks, keeping reasoning text intact (collapsed to open per the caller's
// preference) so history never silently loses the model's thinking. The turn
// duration belongs to the turn's first assistant message — see turnDurations —
// and rides the header exactly as the live view put it there. tools is the whole
// turn's tool count, passed in by the caller (turnConclusions): a turn is split
// across one message per model call, so the concluding message is usually text
// only and cannot count the steps itself. It is non-zero only on the message a
// tool-using turn ends on, which is the one framed as a conclusion card.
func blocksFromMessage(msg *core.Message, open bool, dur time.Duration, width int, tools int) []tb {
	if msg == nil {
		return nil
	}
	var out []tb
	switch msg.Role {
	case core.RoleUser:
		var txts []string
		var files []string
		for _, p := range msg.Parts {
			if p == nil {
				continue
			}
			if p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				txts = append(txts, p.Text)
			}
			// A picture is a line saying it was there: the bytes themselves are no
			// more useful on screen than a path the reader cannot open.
			if p.Type == core.PartFile {
				files = append(files, "📎 "+firstNonEmptyStr(p.Text, filepath.Base(p.URL)))
			}
		}
		body := strings.Join(txts, "\n\n")
		if len(files) > 0 {
			if body != "" {
				body += "\n"
			}
			body += strings.Join(files, "\n")
		}
		if body != "" {
			out = append(out, tb{body: userStyle.Render("You ›") + " " + body})
		}
	case core.RoleAssistant:
		// A finished turn's answer is framed as one conclusion card, the same
		// deal the live trail makes (trailBlocks): the last text part of a
		// tool-using turn gets the panel, so the prose, its tables and any
		// divider inside read as a single whole rather than loose rows with a
		// full-width rule slicing them. tools comes from the whole turn (the
		// caller passes it only on the concluding message); the earlier text
		// parts keep the plain reply head.
		lastText := -1
		for i, p := range msg.Parts {
			if p != nil && p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				lastText = i
			}
		}
		firstText := true
		for i, p := range msg.Parts {
			if p == nil {
				continue
			}
			switch p.Type {
			case core.PartReasoning:
				if strings.TrimSpace(p.Text) != "" {
					out = append(out, tb{body: p.Text, isReason: true, open: open})
				}
			case core.PartText:
				if strings.TrimSpace(p.Text) != "" {
					if tools > 0 && i == lastText {
						out = append(out, tb{body: conclusionPanel(p.Text, width, dur, tools)})
						firstText = false
						continue
					}
					head := "    "
					if firstText {
						head = replyHead(dur)
					}
					out = append(out, tb{body: head + renderMarkdown(p.Text, width)})
					firstText = false
				}
			case core.PartTool:
				if p.Tool != nil {
					out = append(out, tb{body: toolLine(p.Tool, "")})
				}
			}
		}
		if msg.Error != "" {
			out = append(out, tb{body: errStyle.Render("error: " + msg.Error)})
		}
	case core.RoleCompaction:
		// The fold has to be readable from the transcript, or scrolling back
		// through an old session looks like a deletion: this message is the only
		// place a person can see that everything above it was rolled up on purpose
		// rather than lost. It borrows the thinking block's collapsing — one row
		// until clicked — because a summary is the longest single body in a long
		// session and the reader is usually looking for something else.
		var txts []string
		for _, p := range msg.Parts {
			if p != nil && p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				txts = append(txts, p.Text)
			}
		}
		body := strings.Join(txts, "\n\n")
		label := fmt.Sprintf("⚙ 已压缩 %d 条较早的消息", msg.SummaryOf)
		if body == "" {
			// A summary that never arrived is still a fact about the history, and
			// the marker is the part the reader needs.
			out = append(out, tb{body: dimStyle.Render(label)})
			return out
		}
		out = append(out, tb{body: body, isReason: true, head: label})
	}
	return out
}

// toolArgPreview picks the most identifying argument for a tool status line.
func toolArgPreview(t *core.ToolPart) string {
	input := t.Input
	if len(input) == 0 && t.RawInput != "" {
		var m map[string]any
		if json.Unmarshal([]byte(t.RawInput), &m) == nil {
			input = m
		}
	}
	for _, k := range []string{"path", "file_path", "file", "command", "cmd", "pattern", "query", "url"} {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			v = strings.TrimSpace(v)
			if r := []rune(v); len(r) > 60 {
				v = string(r[:60]) + "…"
			}
			return v
		}
	}
	return ""
}

// ---- markdown rendering ----

var (
	mdHeadRe = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	// Models that answer in Chinese often type the bullet itself (•, ·) instead
	// of the markdown dash, and the line then reads as a paragraph with no
	// hanging indent and no mark. Both spellings are the same list.
	mdTaskRe   = regexp.MustCompile(`^(\s*)[-*+•·‧◦‣]\s+\[([ xX])\]\s+(.*)$`)
	mdBulletRe = regexp.MustCompile(`^(\s*)[-*+•·‧◦‣]\s+(.*)$`)
	mdOrderRe  = regexp.MustCompile(`^(\s*)(\d{1,9})[.)]\s+(.*)$`)
	mdQuoteRe  = regexp.MustCompile(`^(\s*)>+\s?(.*)$`)
	// A fence is three or more backticks or tildes; what follows names the
	// language.
	mdFenceRe = regexp.MustCompile("^(\\s{0,3})(`{3,}|~{3,})(.*)$")
)

// renderMarkdown styles the model's markdown for the terminal instead of
// showing its syntax: heading markers become coloured headings, list dashes
// become bullets, fenced code is indented and emphasis is applied rather than
// printed as asterisks. width is the column budget the lines are drawn in;
// rules and tables are laid out against it so nothing a model writes —
// however wide its own idea of a table — overflows the terminal and wraps.
func renderMarkdown(src string, width int) string {
	if width < 20 {
		width = 20
	}
	lines := strings.Split(src, "\n")
	var out []string
	fence := "" // the fence character of an open code block
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimRight(raw, " \t")

		if m := mdFenceRe.FindStringSubmatch(trimmed); m != nil {
			mark := m[2][:1]
			switch {
			case fence == "":
				fence = mark
				// The fences themselves vanish, but naming the language helps.
				if lang := strings.TrimSpace(m[3]); lang != "" {
					out = append(out, "  "+dimStyle.Render(lang))
				}
			case mark == fence:
				fence = ""
			default:
				out = append(out, "  "+mdCodeBlockStyle.Render(strings.TrimRight(raw, " ")))
			}
			continue
		}
		if fence != "" {
			out = append(out, "  "+mdCodeBlockStyle.Render(strings.TrimRight(raw, " ")))
			continue
		}
		if trimmed == "" {
			out = append(out, "")
			continue
		}
		if isMDTable(lines, i) {
			block, next := renderMDTable(lines, i, width)
			out = append(out, block...)
			i = next - 1
			continue
		}
		if m := mdHeadRe.FindStringSubmatch(trimmed); m != nil {
			out = append(out, mdMarkStyle.Render("▌ ")+mdHeadingStyle.Render(mdInline(m[2])))
			continue
		}
		if isMDRule(trimmed) {
			// A thematic break spans the width the reader has, not the 48 cells
			// one terminal happened to like.
			out = append(out, ruleStyle.Render(strings.Repeat("─", max(8, width-2))))
			continue
		}
		if m := mdQuoteRe.FindStringSubmatch(trimmed); m != nil {
			if body := strings.TrimSpace(m[2]); body != "" {
				out = append(out, mdMarkStyle.Render("│ ")+mdQuoteStyle.Render(mdInline(body)))
			}
			continue
		}
		if m := mdTaskRe.FindStringSubmatch(raw); m != nil {
			box := "☐"
			if strings.TrimSpace(m[2]) != "" {
				box = "☑"
			}
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render(box+" ")+"  "+mdInline(m[3]))
			continue
		}
		if m := mdBulletRe.FindStringSubmatch(raw); m != nil {
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render("•")+" "+mdInline(m[2]))
			continue
		}
		if m := mdOrderRe.FindStringSubmatch(raw); m != nil {
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render(m[2]+".")+" "+mdInline(m[3]))
			continue
		}
		out = append(out, mdInline(trimmed))
	}
	return strings.Join(out, "\n")
}

// mdIndent turns the source indentation of a list item into display spaces.
func mdIndent(prefix string) string {
	n := 0
	for _, c := range prefix {
		if c == '\t' {
			n += 2
		} else {
			n++
		}
	}
	return strings.Repeat(" ", min(8, n))
}

// isMDRule reports whether a line is a thematic break (---, ***, ___).
func isMDRule(s string) bool {
	for _, r := range []rune{'-', '*', '_'} {
		if strings.Count(s, string(r)) < 3 {
			continue
		}
		only := true
		for _, c := range s {
			if c != r && c != ' ' && c != '\t' {
				only = false
				break
			}
		}
		if only {
			return true
		}
	}
	return false
}

// mdCell splits a pipe-table line into its cells.
func mdCell(line string) []string {
	s := strings.Trim(strings.TrimSpace(line), "|")
	var cells []string
	for _, c := range strings.Split(s, "|") {
		cells = append(cells, strings.TrimSpace(c))
	}
	return cells
}

// isMDTable reports whether line i starts a table, which markdown spells out
// with an all-dashes separator row.
func isMDTable(lines []string, i int) bool {
	if i+1 >= len(lines) {
		return false
	}
	head, sep := strings.TrimSpace(lines[i]), strings.TrimSpace(lines[i+1])
	if !strings.HasPrefix(head, "|") || !strings.HasPrefix(sep, "|") || !strings.Contains(sep, "-") {
		return false
	}
	for _, c := range sep {
		if c != '|' && c != '-' && c != ':' && c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

// renderMDTable lays out the table starting at line i and returns its rows plus
// the index of the first line after it. The table is a full rounded frame —
// top, header rule, sides and bottom — with every cell padded to its column's
// exact display width, so the verticals line up even when CJK double-width
// cells sit beside ASCII ones. When the content is wider than width allows,
// the columns shrink together and an overlong cell is folded over extra rows
// of the same column — never cut with an ellipsis. These are the tables the
// model ends an answer with, so the tail of a cell is the part of the answer
// that was asked for; a row that needs three lines costs three lines.
func renderMDTable(lines []string, i int, width int) ([]string, int) {
	head := mdCell(lines[i])
	widths := make([]int, len(head))
	for j, c := range head {
		widths[j] = lipgloss.Width(c)
	}
	var rows [][]string
	r := i + 2
	for ; r < len(lines); r++ {
		t := strings.TrimSpace(lines[r])
		if !strings.HasPrefix(t, "|") {
			break
		}
		cells := mdCell(t)
		for j, c := range cells {
			if j < len(widths) && lipgloss.Width(c) > widths[j] {
				widths[j] = lipgloss.Width(c)
			}
		}
		rows = append(rows, cells)
	}
	// Fit the columns into the line. Every row spends the same overhead: the
	// two-space indent, the two outer verticals with their inner spaces, and
	// the " │ " between cells — 3n+3 cells for n columns. The border rows spend
	// exactly the same (corners and junctions stand in for the verticals), so
	// frame and content always come out the same width. Shaving goes to the
	// widest column until the sum fits, floor of four cells apiece; a table
	// with more columns than that still has to fit, so a second pass takes the
	// floor down to one rather than let a row overrun the terminal. What a
	// column cannot show is folded under itself, so the shave is about the
	// shape of the table and never about what it says.
	n := len(widths)
	budget := max(4*n, width-(3*n+3))
	total := 0
	for _, w := range widths {
		total += w
	}
	for _, floor := range []int{4, 1} {
		for total > budget {
			bi := 0
			for j := range widths {
				if widths[j] > widths[bi] {
					bi = j
				}
			}
			if widths[bi] <= floor {
				break
			}
			widths[bi]--
			total--
		}
	}
	padTo := func(s string, w int) string {
		return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
	}
	cell := func(cells []string, j int) string {
		if j < len(cells) {
			return cells[j]
		}
		return ""
	}
	// wrapCell lays one cell out over as many rows as its column needs, each of
	// them padded to the column's exact display width. The fold happens after
	// the styling so it works on display cells rather than bytes, and
	// WordwrapWc keeps the SGR state intact across the break. A run with no
	// break in it at all — a path, a base64 blob, an unspaced CJK clause — is
	// then cut at the column edge and carried onto the next row: content is
	// never dropped, only moved, and a row that ran past the frame would
	// auto-wrap and tear the whole table.
	wrapCell := func(c string, render func(string) string, w int) []string {
		s := render(c)
		if lipgloss.Width(s) <= w {
			return []string{padTo(s, w)}
		}
		var rows []string
		for _, seg := range strings.Split(ansi.WordwrapWc(s, w, ""), "\n") {
			for lipgloss.Width(seg) > w {
				rows = append(rows, padTo(ansi.Truncate(seg, w, ""), w))
				seg = ansi.TruncateLeft(seg, w, "")
			}
			// A cut that lands exactly on the column edge leaves the cell's
			// trailing SGR reset behind, and a leftover with no cells to draw
			// is not a row of its own: it goes onto the row before it, or the
			// record would gain a blank line inside the frame.
			if len(rows) > 0 && lipgloss.Width(seg) == 0 {
				rows[len(rows)-1] += seg
				continue
			}
			rows = append(rows, padTo(seg, w))
		}
		return rows
	}
	hline := func(left, mid, right string) string {
		segs := make([]string, n)
		for j, w := range widths {
			segs[j] = strings.Repeat("─", w+2)
		}
		return ruleStyle.Render("  " + left + strings.Join(segs, mid) + right)
	}
	// row is one logical row of the table, which is one screen row when every
	// cell fits its column and several when one of them is folded. The folded
	// rows carry no separator between them: they belong to the same record, and
	// a rule through the middle would read as two rows of the table.
	row := func(cells []string, render func(string) string) []string {
		cols := make([][]string, n)
		height := 1
		for j := range cols {
			cols[j] = wrapCell(cell(cells, j), render, widths[j])
			if len(cols[j]) > height {
				height = len(cols[j])
			}
		}
		out := make([]string, 0, height)
		for k := 0; k < height; k++ {
			parts := make([]string, n)
			for j := range parts {
				if k < len(cols[j]) {
					parts[j] = cols[j][k]
				} else {
					parts[j] = strings.Repeat(" ", widths[j])
				}
			}
			out = append(out, "  │ "+strings.Join(parts, " │ ")+" │")
		}
		return out
	}
	out := make([]string, 0, len(rows)+4)
	out = append(out, hline("╭", "┬", "╮"))
	// The header is one bold run over the raw cell text, not over mdInline's
	// output: a style laid on text that already holds escapes never brings its
	// colour back after the inner reset (see mdInline).
	out = append(out, row(head, func(s string) string { return mdStrongStyle.Render(s) })...)
	out = append(out, hline("├", "┼", "┤"))
	for _, cells := range rows {
		out = append(out, row(cells, mdInline)...)
	}
	out = append(out, hline("╰", "┴", "╯"))
	return out, r
}

// mdInline applies code spans, emphasis and links within one line.
//
// A run of text with no markup of its own is written through the ink style
// rather than left colourless, and the runs are flushed one by one instead of
// the whole line being wrapped at the end: a style painted over a string that
// already holds escapes emits its colour once and never brings it back after
// the inner reset, so the tail of the line would fall through to the terminal's
// default ink — which is black on a terminal that answers an OSC 11 background
// request but ignores the OSC 10 foreground one.
func mdInline(s string) string {
	var b strings.Builder
	var pend strings.Builder
	flush := func() {
		if pend.Len() == 0 {
			return
		}
		b.WriteString(mdInkStyle.Render(pend.String()))
		pend.Reset()
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("*_`[]()#<>~", s[i+1]) >= 0:
			pend.WriteByte(s[i+1])
			i += 2
		case s[i] == '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			tick := s[i : i+n]
			end := strings.Index(s[i+n:], tick)
			if end < 0 {
				pend.WriteString(tick)
				i += n
				continue
			}
			flush()
			b.WriteString(mdCodeStyle.Render(strings.TrimSpace(s[i+n : i+n+end])))
			i += n + end + n
		case strings.HasPrefix(s[i:], "~~"):
			end := strings.Index(s[i+2:], "~~")
			if end <= 0 {
				pend.WriteString("~~")
				i += 2
				continue
			}
			flush()
			b.WriteString(mdStrikeStyle.Render(mdInline(s[i+2 : i+2+end])))
			i += 2 + end + 2
		case strings.HasPrefix(s[i:], "**"):
			end := strings.Index(s[i+2:], "**")
			if end <= 0 {
				pend.WriteString("**")
				i += 2
				continue
			}
			flush()
			b.WriteString(mdStrongStyle.Render(mdInline(s[i+2 : i+2+end])))
			i += 2 + end + 2
		case s[i] == '*' || s[i] == '_':
			// An underscore inside an identifier (snake_case) is not emphasis.
			if s[i] == '_' && i > 0 && isWordByte(s[i-1]) {
				pend.WriteByte(s[i])
				i++
				continue
			}
			end := strings.IndexByte(s[i+1:], s[i])
			body := ""
			if end > 0 {
				body = s[i+1 : i+1+end]
			}
			if body == "" || body[0] == ' ' || body[len(body)-1] == ' ' {
				pend.WriteByte(s[i])
				i++
				continue
			}
			flush()
			b.WriteString(mdEmphStyle.Render(mdInline(body)))
			i += end + 2
		case s[i] == '[' || strings.HasPrefix(s[i:], "!["):
			txt, url, n, ok := mdLink(s[i:])
			if !ok {
				pend.WriteByte(s[i])
				i++
				continue
			}
			flush()
			b.WriteString(mdLinkStyle.Render(txt) + dimStyle.Render(" "+url))
			i += n
		default:
			pend.WriteByte(s[i])
			i++
		}
	}
	flush()
	return b.String()
}

// mdLink reads a [text](url) or ![alt](url) span at the start of s and reports
// how many bytes it covers. A link keeps its label and shows the target beside
// it; an image can only be named.
func mdLink(s string) (text, url string, n int, ok bool) {
	open := 0
	if s[0] == '!' {
		open = 1
	}
	closing := strings.IndexByte(s, ']')
	if closing <= open+1 || closing+1 >= len(s) || s[closing+1] != '(' {
		return "", "", 0, false
	}
	end := strings.IndexByte(s[closing+2:], ')')
	if end < 0 {
		return "", "", 0, false
	}
	text = s[open+1 : closing]
	if open == 1 {
		text = "图片 " + text
	}
	return text, s[closing+2 : closing+2+end], closing + end + 3, true
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// ---- entry ----

func tuiFull(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	agent := fs.String("agent", "", "agent name")
	model := fs.String("model", "", "model reference (e.g. qwen/qwen-plus)")
	sessionID := fs.String("session", "", "continue an existing session")
	mode := fs.String("mode", "", "permission mode: default|acceptEdits|bypassPermissions|fullAccess|plan")
	plan := fs.Bool("plan", false, "start in plan mode: read and search, ask before writing")
	yolo := fs.Bool("yolo", false, "start in bypassPermissions mode")
	nonInt := fs.String("non-interactive", "ask", "deny|ask: answer permission requests without a client")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	wantMode, err := modeFlag(*mode, *plan, *yolo)
	if err != nil {
		return err
	}

	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	if *agent != "" {
		cfg.DefaultAgent = *agent
	}
	if *model != "" {
		cfg.Model = *model
	}
	// The picker writes a state file rather than the config, so an explicit flag
	// or environment choice still wins over what was last picked in the interface.
	if *model == "" && os.Getenv("COPHER_MODEL") == "" {
		if lm := readLastModel(app.StateDir()); lm != "" {
			cfg.Model = lm
		}
	}
	if cfg.Model == "" {
		if os.Getenv("OPENAI_API_KEY") != "" {
			cfg.Model = "openai/gpt-4o-mini"
		} else if os.Getenv("ANTHROPIC_API_KEY") != "" {
			cfg.Model = "anthropic/claude-sonnet-4-5-20250929"
		} else {
			cfg.Model = "fake/echo"
		}
	}
	if _, ok := cfg.Agents[cfg.DefaultAgent]; !ok {
		cfg.DefaultAgent = "build"
	}

	// The alt screen owns the whole terminal, so the log goes to a file instead of
	// stderr: a line written mid-frame scrolls the alt screen out from under
	// bubbletea and leaves a ghost composer row — the "two Ask anything..." and the
	// stray time=... line the user saw. closeLog is registered before appInst.Close,
	// so under LIFO it runs last, after the scheduler has handed back its claims and
	// logged, and after the store has closed. Nothing writes to the screen.
	log, closeLog := screenSafeLogger(*logLevel)
	defer closeLog()
	appInst, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer appInst.Close()
	appInst.Sessions.SetAutoDecision(nonInteractive(*nonInt))

	// A window that has never been asked anything owns no conversation: creating
	// the session row on startup is what filled /sessions with empty histories
	// every time somebody opened copher and left again. The row appears with
	// the first prompt instead (see ensureSession in startTurn), so what the
	// picker lists is what was actually talked about.
	sid := strings.TrimSpace(*sessionID)
	if sid != "" && wantMode != "" {
		act, err := appInst.Sessions.Get(context.Background(), sid)
		if err != nil {
			return err
		}
		if err := act.SetMode(context.Background(), wantMode); err != nil {
			return err
		}
	}

	r := newTabbedModel(appInst, sid, wantMode, *dir, *db, *logLevel)
	// The strip is the program now: every tab is one conversation on it, and a
	// second /new does not take the first one's screen away from it.
	// Cell motion, not all-motion: mode 1003 reports every cell the pointer
	// crosses even with no button held, and a busy turn made those reports pile
	// up faster than the input parser read them — torn SGR sequences then landed
	// in the composer as coordinate soup and the wheel jumped the transcript.
	// Drags and the wheel still arrive; the strip's hover × degrades to the
	// active tab's ×, and closing a tab never depended on hover (see clickStrip).
	p := tea.NewProgram(r, tea.WithAltScreen(), tea.WithMouseCellMotion())
	r.attach(p)
	// A full-screen session lives long enough to keep a schedule, so this is where the
	// stored jobs start firing — and the notifier goes in first, so the very first
	// tick already reports where the later ones do. An automatic firing runs in the
	// job's own conversation; without this the window that created the job would
	// never learn it fired.
	appInst.Jobs.SetNotifier(func(j core.Job, out string, err error) {
		title := "定时任务 " + j.ID + " 已触发"
		if j.SessionID != "" {
			title += "（会话 " + j.SessionID + "）"
		}
		level, body := "info", out
		if err != nil {
			level, body = "error", err.Error()
		}
		// The notice names the conversation the job ran in, so a tab holding it
		// takes the report and the user reading another tab is not interrupted.
		p.Send(noticeBlockMsg{level: level, title: title, body: body, sid: j.SessionID})
	})
	appInst.StartJobs(context.Background())
	appInst.StartRetention(context.Background())
	appInst.SweepWorktrees()
	// Registered before the run so every way out restores the terminal: the error
	// branch below used to return first, and so did a session switch that ends the
	// process, which is how mouse reporting survived into the shell.
	defer resetMouseModes()
	// Same bargain for the canvas: a theme set over OSC 10/11/12 comes back
	// down over 110/111/12 on every way out, so the shell gets the terminal
	// colours it started with.
	defer resetTerminalTheme()
	// A plain `kill` sends SIGTERM, which runs no defers: without this the
	// mouse reporting modes outlive the process and the shell echoes every
	// wheel turn as coordinate soup. Restore the terminal first, then ask the
	// program to quit so the normal shutdown path still runs.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		if _, ok := <-sigCh; ok {
			resetMouseModes()
			resetTerminalTheme()
			p.Quit()
		}
	}()
	if _, err := p.Run(); err != nil {
		return err
	}
	r.shutdown()
	return nil
}
