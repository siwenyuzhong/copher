package main

import (
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// 唤醒模式的窗口形态，和 Tauri 的 ambient.rs 保持一致：快捷键不再恢复 1240×820
// 的主窗口，而是打开顶部居中的透明命令栏；任务中心复用同一个浮窗尺寸语言。
const (
	wakeW       = 520
	wakeH       = 72
	wakeReportH = 420
	tasksW      = 520
	tasksH      = 420
	wakeTopY    = 92
)

// 页面事件名与 Tauri 壳一致，desktop.ts 两端走同一套订阅。
var (
	ambientWakeEvent   = mygo.NewEvent[string]("ambient://wake")
	ambientFormEvent   = mygo.NewEvent[string]("ambient://form")
	ambientTasksEvent  = mygo.NewEvent[string]("ambient://tasks")
	ambientResumeEvent = mygo.NewEvent[string]("ambient://resume")
)

// AmbientSettings is the shape desktop.ts expects from ambient_get_mode.
type AmbientSettings struct {
	Wake       bool   `json:"wake"`
	WakeHotkey string `json:"wake_hotkey"`
}

// wakeController owns the wake/tasks floating windows and the global shortcut.
// It is deliberately separate from Shell: Shell is the page-facing API, this is
// the window/process side of the same feature.
type wakeController struct {
	mu       sync.Mutex
	store    SettingsStore
	main     *mygo.Window
	sidecar  *startedSidecar
	wakeWin  *mygo.Window
	tasksWin *mygo.Window
	// registered is the accelerator MyGo accepted, already normalized to its
	// own spelling (CmdOrCtrl rather than Tauri's CommandOrControl). Empty means
	// no shortcut is live.
	registered string
	origin     string
	// formGen cancels a collapse that is still waiting to hide the window when
	// restore/hide arrives first; collapseTimer is that pending hide.
	formGen       uint64
	collapseTimer *time.Timer
}

// collapseHideDelay is the page animation's 1400ms plus a margin. The page
// calls ambientHide when its own timer ends; this is the fallback for a page
// timer the system throttled while the window was losing focus.
const collapseHideDelay = 1520 * time.Millisecond

func newWakeController(store SettingsStore, main *mygo.Window, sidecar *startedSidecar, settings Settings) *wakeController {
	c := &wakeController{store: store, main: main, sidecar: sidecar}
	if u, err := url.Parse(sidecar.URL()); err == nil {
		c.origin = u.Scheme + "://" + u.Host
	}
	c.apply(settings)
	return c
}

// ambientURL puts the ambient page marker before the token fragment, so the
// wake window renders WakeBar rather than the full application. Unlike the
// main window, the wake page has no login gate: it calls /api/ambient/*, so it
// keeps the master token in the fragment.
func (c *wakeController) ambientURL(page string) string {
	u := c.sidecar.tokenURL()
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i] + "&ambient=" + url.QueryEscape(page) + u[i:]
	}
	return u + "?ambient=" + url.QueryEscape(page)
}

func (c *wakeController) pageOptions() mygo.PageOptions {
	return mygo.PageOptions{TrustedOrigins: []string{c.origin}}
}

func (c *wakeController) ensureWake() *mygo.Window {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wakeWin != nil {
		return c.wakeWin
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title:        "Copher Wake",
		Width:        wakeW,
		Height:       wakeH,
		Hidden:       true,
		Transparent:  true,
		Frameless:    true,
		AlwaysOnTop:  true,
		CornerRadius: 36,
		URL:          c.ambientURL("wake"),
		Page:         c.pageOptions(),
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if e.Quitting {
			return
		}
		e.PreventDefault()
		w.Hide()
	})
	c.wakeWin = w
	return w
}

func (c *wakeController) ensureTasks() *mygo.Window {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tasksWin != nil {
		return c.tasksWin
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title:        "Copher Tasks",
		Width:        tasksW,
		Height:       tasksH,
		Hidden:       true,
		Transparent:  true,
		Frameless:    true,
		AlwaysOnTop:  true,
		CornerRadius: 18,
		URL:          c.ambientURL("tasks"),
		Page:         c.pageOptions(),
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if e.Quitting {
			return
		}
		e.PreventDefault()
		w.Hide()
	})
	c.tasksWin = w
	return w
}

// place centers a floating window horizontally and keeps it near the top of the
// display's work area, which is where the Tauri wake bar sits.
func place(w *mygo.Window, width, height int) {
	wa := mygo.Screen.PrimaryDisplay().WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		return
	}
	x := wa.X + (wa.Width-width)/2
	y := wa.Y + wakeTopY
	if height >= tasksH {
		y = wa.Y + 116
	}
	w.SetSize(width, height)
	w.SetPosition(x, y)
}

func (c *wakeController) showWake() {
	log.Printf("[copher-mygo] 唤醒热键触发")
	w := c.ensureWake()
	place(w, wakeW, wakeH)
	w.Show()
	w.Focus()
	_ = ambientWakeEvent.Emit(w, "wake")
}

func (c *wakeController) setWakeView(expanded bool) {
	c.mu.Lock()
	w := c.wakeWin
	c.mu.Unlock()
	if w == nil {
		return
	}
	h := wakeH
	if expanded {
		h = wakeReportH
	}
	place(w, wakeW, h)
}

func (c *wakeController) openTasks() {
	w := c.ensureTasks()
	place(w, tasksW, tasksH)
	w.Show()
	w.Focus()
	_ = ambientTasksEvent.Emit(w, "refresh")
}

func (c *wakeController) closeWindow(label string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch label {
	case "wake":
		if c.wakeWin != nil {
			c.wakeWin.Hide()
		}
	case "ambient-tasks", "tasks":
		if c.tasksWin != nil {
			c.tasksWin.Hide()
		}
	}
}

// collapse plays the same page-side orb animation as the Tauri shell: the main
// window stays visible (and on top) while Ambient.tsx runs the 1400ms collapse,
// then the page asks to hide it. Hiding it here instead would make the animation
// invisible, which is exactly what the MyGo build used to do.
func (c *wakeController) collapse() {
	if c.main == nil {
		return
	}
	c.mu.Lock()
	c.formGen++
	gen := c.formGen
	if c.collapseTimer != nil {
		c.collapseTimer.Stop()
	}
	c.collapseTimer = nil
	c.mu.Unlock()

	c.main.SetAlwaysOnTop(true)
	c.main.SetSkipTaskbar(true)
	c.main.Show()
	_ = ambientFormEvent.Emit(c.main, "orb")

	c.mu.Lock()
	c.collapseTimer = time.AfterFunc(collapseHideDelay, func() {
		c.mu.Lock()
		stale := c.formGen != gen
		c.collapseTimer = nil
		c.mu.Unlock()
		if stale {
			return
		}
		if c.main != nil && c.main.IsVisible() {
			c.main.Hide()
		}
	})
	c.mu.Unlock()
}

func (c *wakeController) restore() {
	if c.main == nil {
		return
	}
	c.mu.Lock()
	c.formGen++ // invalidate a pending fallback hide
	if c.collapseTimer != nil {
		c.collapseTimer.Stop()
		c.collapseTimer = nil
	}
	c.mu.Unlock()

	c.main.SetAlwaysOnTop(false)
	c.main.SetSkipTaskbar(false)
	c.main.Show()
	c.main.Focus()
	_ = ambientFormEvent.Emit(c.main, "full")
	// The main window's SSE died while it was hidden; the page uses this to
	// resume from its last sequence instead of trusting a throttled visibility
	// event.
	_ = ambientResumeEvent.Emit(c.main, "resume")
}

func (c *wakeController) hide() {
	c.mu.Lock()
	c.formGen++
	if c.collapseTimer != nil {
		c.collapseTimer.Stop()
		c.collapseTimer = nil
	}
	c.mu.Unlock()
	if c.main != nil {
		c.main.Hide()
	}
}

func (c *wakeController) notifyTasksChanged() {
	if c.main != nil {
		_ = ambientTasksEvent.Emit(c.main, "refresh")
	}
}

// apply reconciles the registered shortcut with the stored settings. It only
// unregisters the key this controller registered, never UnregisterAll, so a
// future shell-level shortcut is not taken down with wake mode.
func (c *wakeController) apply(settings Settings) {
	c.mu.Lock()
	old := c.registered
	c.registered = ""
	c.mu.Unlock()
	if old != "" {
		mygo.GlobalShortcut.Unregister(old)
	}
	if !settings.Wake {
		c.closeWindow("wake")
		return
	}
	key := strings.TrimSpace(settings.WakeHotkey)
	if key == "" {
		key = DefaultWakeHotkey
	}
	acc := mygoAccelerator(key)
	if err := mygo.GlobalShortcut.Register(acc, c.showWake); err != nil {
		log.Printf("[copher-mygo] 注册唤醒快捷键失败（%s）: %v", acc, err)
		return
	}
	log.Printf("[copher-mygo] 唤醒快捷键已注册: %s", acc)
	c.mu.Lock()
	c.registered = acc
	c.mu.Unlock()
}

// mygoAccelerator translates the Tauri spelling the settings page uses into the
// one MyGo's shortcut parser accepts.
func mygoAccelerator(key string) string {
	replacer := strings.NewReplacer(
		"CommandOrControl", "CmdOrCtrl",
		"commandorcontrol", "CmdOrCtrl",
		"CommandOrCtrl", "CmdOrCtrl",
		"commandorctrl", "CmdOrCtrl",
	)
	return replacer.Replace(strings.TrimSpace(key))
}

func (c *wakeController) settings() AmbientSettings {
	s := c.store.Load()
	hotkey := s.WakeHotkey
	if hotkey == "" {
		hotkey = DefaultWakeHotkey
	}
	return AmbientSettings{Wake: s.Wake, WakeHotkey: hotkey}
}

func (c *wakeController) setMode(enabled bool, hotkey *string) AmbientSettings {
	s := c.store.Load()
	s.Wake = enabled
	if hotkey != nil && strings.TrimSpace(*hotkey) != "" {
		s.WakeHotkey = strings.TrimSpace(*hotkey)
	}
	if s.WakeHotkey == "" {
		s.WakeHotkey = DefaultWakeHotkey
	}
	if err := c.store.Save(s); err != nil {
		log.Printf("[copher-mygo] 唤醒设置未能保存: %v", err)
	}
	c.apply(s)
	return AmbientSettings{Wake: s.Wake, WakeHotkey: s.WakeHotkey}
}

func (c *wakeController) String() string { return fmt.Sprintf("wake(registered=%q)", c.registered) }

// ---- page-facing Shell methods (desktop.ts maps ambient_* onto these) ----

type ambientSetModeArgs struct {
	Mode    string  `json:"mode"`
	Enabled bool    `json:"enabled"`
	Hotkey  *string `json:"hotkey"`
}

func (s *Shell) AmbientSetMode(a ambientSetModeArgs) AmbientSettings {
	if s.ambient == nil {
		return AmbientSettings{}
	}
	return s.ambient.setMode(a.Enabled, a.Hotkey)
}

func (s *Shell) AmbientGetMode() AmbientSettings {
	if s.ambient == nil {
		return AmbientSettings{}
	}
	return s.ambient.settings()
}

type ambientCollapseArgs struct {
	Mode string `json:"mode"`
}

func (s *Shell) AmbientCollapse(ambientCollapseArgs) {
	if s.ambient != nil {
		s.ambient.collapse()
	}
}

func (s *Shell) AmbientRestore() {
	if s.ambient != nil {
		s.ambient.restore()
	}
}

func (s *Shell) AmbientHide() {
	if s.ambient != nil {
		s.ambient.hide()
	}
}

type ambientCloseArgs struct {
	Label string `json:"label"`
}

func (s *Shell) AmbientClose(a ambientCloseArgs) {
	if s.ambient != nil {
		s.ambient.closeWindow(a.Label)
	}
}

type ambientWakeViewArgs struct {
	Expanded bool `json:"expanded"`
}

func (s *Shell) AmbientWakeView(a ambientWakeViewArgs) {
	if s.ambient != nil {
		s.ambient.setWakeView(a.Expanded)
	}
}

func (s *Shell) AmbientOpenTasks() {
	if s.ambient != nil {
		s.ambient.openTasks()
	}
}

// AmbientTasksChanged lets the wake bar tell the main window to refresh its
// task list; desktop.ts calls it where the Tauri shell emits an event.
func (s *Shell) AmbientTasksChanged() {
	if s.ambient != nil {
		s.ambient.notifyTasksChanged()
	}
}

// AmbientTaskDeleted is the MyGo pendant of signalTaskDeleted. The wake bar
// already deleted the task server-side; the main window's next list fetch is
// enough, and this keeps the API symmetric with Tauri.
func (s *Shell) AmbientTaskDeleted(string) {}
