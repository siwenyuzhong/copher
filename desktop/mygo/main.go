// Command copher-desktop-mygo is a MyGo-based desktop shell for copher.
//
// It is intentionally a separate Go module from the repository root and from
// desktop/src-tauri: it only owns a window, a port, a token and the lifecycle
// of a `copher serve` sidecar. The Go backend and the Web UI it serves are the
// exact same ones the Tauri shell, the CLI and the TUI use — there is no second
// frontend and no second session store here.
//
// The window loads http://127.0.0.1:<port>/#token=<token> from the sidecar,
// which is the same address the Tauri shell hands to its webview. The two
// desktop shells can therefore be built and shipped side by side; users pick
// whichever one they want to run.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// appVersion is the version stamped into the window title and the `?v=` cache
// buster. Keep it in sync with the root module's version; there is deliberately
// no import from the root module so this stays an independent build.
const appVersion = "1.11.9"

func main() {
	// Resolve the app's own state directory before anything else: every file
	// this shell writes (settings, logs, token) lives under it and never under
	// the directory the Tauri shell uses.
	stateDir, err := resolveStateDir()
	if err != nil {
		log.Fatalf("[copher-mygo] 无法定位状态目录: %v", err)
	}
	store := NewSettingsStore(stateDir)
	settings := store.Load()
	shell := &Shell{store: store}

	// Bind a small Go object the page can call. The Web UI itself needs none of
	// this — it talks to the copher HTTP API — but a MyGo window can only call
	// Go methods from its own page, and having one here keeps the door open for
	// shell-only features without touching the Tauri code.
	mygo.Bind(shell)

	mygo.App.WhenReady(func() {
		// Show the window immediately with a loading page, then bring up the
		// sidecar in the background. Waiting for `copher serve` before creating
		// the window left several seconds of blank screen on every cold start.
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Copher Pure",
			Width:     1323,
			Height:    716,
			MinWidth:  640,
			MinHeight: 480,
			// Hidden-inset puts the macOS traffic lights on top of the page,
			// level with the app's own top bar. The frontend reads ?shell=mygo
			// and keeps the sidebar toggle in that same row, hiding the product
			// name, so the toggle sits right next to the system buttons.
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TrafficLightPosition: &mygo.Point{X: 16, Y: 16},
			// Native backing color before the page paints: matches the saved
			// theme, or the dark desktop default on first run.
			BackgroundColor: themeCanvasColor(settings.Theme),
			// Trust the sidecar's loopback origins so bound Go methods
			// (Shell.PickWorkspace) work once the page navigates there. Trust only
			// 127.0.0.1, never "*", and only the port range this shell uses.
			Page: mygo.PageOptions{TrustedOrigins: loopbackOrigins()},
		})
		win.Page().LoadHTML(loadingHTML(settings.Theme), "")
		// Clicking the traffic light's close button hides the window instead of
		// quitting, exactly like the Tauri build's close-to-tray behaviour: the
		// app (and its Dock icon) stays alive, the sidecar keeps serving, and a
		// click on the Dock icon brings the window back. Only a real quit
		// (Cmd+Q, app menu Quit, OS session end) closes it for good; e.Quitting
		// distinguishes that case, and preventing a quit would cancel it.
		win.OnClose(func(e *mygo.CloseEvent) {
			if e.Quitting {
				return
			}
			e.PreventDefault()
			if shell.ambient != nil {
				shell.ambient.hide()
			} else {
				win.Hide()
			}
		})
		mygo.App.OnWindowAllClosed(func() {}) // stay in the Dock with no window
		mygo.App.OnActivate(func(hasVisibleWindows bool) {
			if hasVisibleWindows {
				return
			}
			if shell.ambient != nil {
				// Dock click after a wake-mode collapse: cancel the pending hide,
				// restore the normal window and tell the page to resume its stream.
				shell.ambient.restore()
				return
			}
			win.Show()
		})
		// The sidecar is stopped when the app quits (see OnClosed in bootSidecar)
		// so no bearer token outlives the app that minted it.

		// Relaunch (settings page "restart after update"): start an independent
		// copy of this executable, then quit so the new one takes over the
		// Dock icon and the port. The old sidecar is stopped by OnClosed above.
		shell.restart = func() {
			exe, err := os.Executable()
			if err != nil {
				log.Printf("[copher-mygo] 重启失败: %v", err)
				return
			}
			cmd := exec.Command(exe)
			cmd.Env = os.Environ()
			if err := cmd.Start(); err != nil {
				log.Printf("[copher-mygo] 重启失败: %v", err)
				return
			}
			// Let the new process settle before the old window disappears.
			time.Sleep(200 * time.Millisecond)
			mygo.App.Quit()
		}

		go bootSidecar(win, stateDir, store, shell)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// Shell is the small set of shell-only methods the page may call. It is kept
// deliberately tiny: the copher HTTP API remains the source of truth.
type Shell struct {
	store SettingsStore
	// restart, when set, replaces the running app with a fresh copy of itself.
	// main installs it; tests leave it nil.
	restart func()
	// ambient owns the wake-mode windows and global shortcut.
	ambient *wakeController
}

// Relaunch is the MyGo pendant of Tauri's restart_app: after a self-update the
// sidecar on disk is new while the running one is still the old inode, so the
// shell has to come back up. It returns at once and the relaunch happens a
// moment later, so the page's call promise settles before the window goes away.
func (s Shell) Relaunch() {
	if s.restart != nil {
		go s.restart()
	}
}

// Version returns the shell version.
func (Shell) Version() string { return appVersion }

// StateDir returns the absolute path of this shell's own state directory.
// Useful for a settings page that wants to show where logs and config live.
func (s Shell) StateDir() string { return s.store.Dir() }

// SyncTheme remembers the web UI theme so the next cold start's loading page
// and native window background use the same palette, before the webview's
// localStorage is available.
func (s Shell) SyncTheme(theme string) {
	if _, ok := themePalettes[theme]; !ok {
		return
	}
	settings := s.store.Load()
	if settings.Theme == theme {
		return
	}
	settings.Theme = theme
	if err := s.store.Save(settings); err != nil {
		log.Printf("[copher-mygo] 主题没能保存: %v", err)
	}
}

// SyncPrefs mirrors web UI preferences that must survive a sidecar port change.
// The webview's localStorage belongs to http://127.0.0.1:<port>, so a new port
// (e.g. while an update leaves the old sidecar running) starts with an empty
// store. This copy lives in the shell's own state file and is restored on load.
func (s Shell) SyncPrefs(prefs map[string]string) {
	settings := s.store.Load()
	changed := false
	if tagline, ok := prefs["tagline"]; ok && tagline != settings.Tagline {
		settings.Tagline = tagline
		changed = true
	}
	if theme, ok := prefs["theme"]; ok {
		if _, valid := themePalettes[theme]; valid && theme != settings.Theme {
			settings.Theme = theme
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := s.store.Save(settings); err != nil {
		log.Printf("[copher-mygo] 偏好没能保存: %v", err)
	}
}

// SyncModelIcons mirrors the web UI's per-model icon overrides (copher_model_icons)
// into the shell's own state file, same reason as SyncPrefs: a fresh webview
// origin after an update would otherwise lose them.
func (s Shell) SyncModelIcons(prefs map[string]string) {
	settings := s.store.Load()
	if modelIconsEqual(settings.ModelIcons, prefs) {
		return
	}
	settings.ModelIcons = prefs
	if err := s.store.Save(settings); err != nil {
		log.Printf("[copher-mygo] 模型图标没能保存: %v", err)
	}
}

// modelIconsEqual compares two icon maps; a nil map equals an empty one.
func modelIconsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// StoredPrefs returns the mirrored preferences so the page can restore them
// when its own localStorage does not have them yet (a fresh webview origin).
func (s Shell) StoredPrefs() map[string]string {
	settings := s.store.Load()
	return map[string]string{
		"tagline": settings.Tagline,
		"theme":   settings.Theme,
	}
}

// StoredModelIcons returns the mirrored icon overrides for the same reason.
func (s Shell) StoredModelIcons() map[string]string {
	settings := s.store.Load()
	if settings.ModelIcons == nil {
		return map[string]string{}
	}
	return settings.ModelIcons
}

// PickWorkspace opens a native directory picker and, when a directory is
// chosen, saves it as the workspace for the next launch. It returns the chosen
// path (or an empty string when the user cancels).
func (s Shell) PickWorkspace() (string, error) {
	current := s.store.Load().Workspace
	chosen, err := chooseWorkspace(current)
	if err != nil {
		return "", err
	}
	if chosen == "" {
		return "", nil
	}
	settings := s.store.Load()
	settings.Workspace = chosen
	if err := s.store.Save(settings); err != nil {
		return "", err
	}
	return chosen, nil
}

func sidecarBinary() string {
	// An explicit override wins (used by `go run` and smoke tests).
	if bin := os.Getenv("COPHER_SIDECAR"); bin != "" {
		return bin
	}
	// A packaged app ships copher as an auxiliary executable under the
	// resources directory, which mygo signs along with the app.
	if dir, err := mygo.App.Path(mygo.PathResources); err == nil {
		candidate := filepath.Join(dir, "bin", "copher")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	// Last resort: whatever `copher` is on PATH.
	return "copher"
}

// loopbackOrigins lists the exact sidecar origins this shell may ever navigate
// to. The window is created before the port is chosen so that LoadURL can be
// trusted without widening TrustedOrigins to "*".
func loopbackOrigins() []string {
	out := make([]string, 0, portHi-portLo+1)
	for p := portLo; p <= portHi; p++ {
		out = append(out, fmt.Sprintf("http://127.0.0.1:%d", p))
	}
	return out
}

// Theme colors mirror web/src/app/globals.css so the loading screen matches the
// theme the user last selected in the web UI (stored in localStorage as copher_theme).
type themeColors struct {
	Name       string
	Canvas     string
	Surface    string
	Line       string
	Fg         string
	Muted      string
	Accent     string
	AccentSoft string
}

var themePalettes = map[string]themeColors{
	"dark": {
		Name: "dark", Canvas: "#0b0d11", Surface: "#12151a", Line: "#232830",
		Fg: "#e6e9ee", Muted: "#98a2b0", Accent: "#5b8cff", AccentSoft: "rgb(91 140 255 / 0.14)",
	},
	"light": {
		Name: "light", Canvas: "#f7f8fa", Surface: "#ffffff", Line: "#e2e6ec",
		Fg: "#14171c", Muted: "#5b6472", Accent: "#2f6bed", AccentSoft: "rgb(47 107 237 / 0.10)",
	},
	"beige": {
		Name: "beige", Canvas: "#e8e4d9", Surface: "#f1eee4", Line: "#cfc9b8",
		Fg: "#2a2620", Muted: "#5b5546", Accent: "#2f54a3", AccentSoft: "rgb(47 84 163 / 0.10)",
	},
	"monokai": {
		Name: "monokai", Canvas: "#1d1e19", Surface: "#272822", Line: "#3b3c32",
		Fg: "#f8f8f2", Muted: "#a6a59b", Accent: "#66d9ef", AccentSoft: "rgb(102 217 239 / 0.16)",
	},
	"pink": {
		Name: "pink", Canvas: "#fdf2f7", Surface: "#fff7fb", Line: "#f0d3e1",
		Fg: "#3a202c", Muted: "#7a5568", Accent: "#d64078", AccentSoft: "rgb(214 64 120 / 0.10)",
	},
}

func themePalette(name string) themeColors {
	if p, ok := themePalettes[name]; ok {
		return p
	}
	return themePalettes["dark"]
}

func themeCanvasColor(name string) string {
	return themePalette(name).Canvas
}

// loadingHTML is shown during the brief sidecar boot so the window appears
// right away instead of flashing an empty WebView. The bar follows the theme's
// canvas, accent and foreground colors via CSS custom properties.
func loadingHTML(name string) string {
	t := themePalette(name)
	return fmt.Sprintf(`<!doctype html><html lang="zh-CN" data-theme="%s"><head><meta charset="utf-8">
<title>Copher</title><style>
:root{--c-canvas:%s;--c-surface:%s;--c-line:%s;--c-fg:%s;--c-muted:%s;--c-accent:%s;--c-accent-soft:%s;--logo-tile:#12151a;--logo-line:#2f353f;--logo-c:#5b8cff;--logo-dot:#40c483}
*{box-sizing:border-box}
html,body{margin:0;height:100%%;background:var(--c-canvas);color:var(--c-fg);font:14px/1.6 -apple-system,BlinkMacSystemFont,"SF Pro Text","PingFang SC",sans-serif;transition:background-color .2s ease,color .2s ease}
.wrap{height:100%%;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:18px;transform:translateY(-40px)}
.logo{display:block;width:64px;height:64px;filter:drop-shadow(0 6px 18px rgb(0 0 0 / .28));animation:pop .5s cubic-bezier(.34,1.56,.64,1) both}
.progress{position:relative;width:min(360px,60vw);height:6px;border-radius:999px;background:var(--c-line);overflow:hidden}
.progress::after{content:"";position:absolute;inset:0 auto 0 0;width:40%%;border-radius:999px;background:linear-gradient(90deg,transparent,var(--c-accent),transparent);animation:slide 1.5s ease-in-out infinite}
.label{color:var(--c-muted);letter-spacing:.04em;font-size:13px}
@keyframes slide{0%%{transform:translateX(-100%%)}100%%{transform:translateX(350%%)}}
@keyframes pop{0%%{opacity:0;transform:scale(.55)}100%%{opacity:1;transform:scale(1)}}
</style></head><body><div class="wrap"><svg class="logo" viewBox="0 0 64 64" aria-hidden="true"><rect width="64" height="64" rx="15" fill="var(--logo-tile)"/><rect x="4.5" y="4.5" width="55" height="55" rx="12" fill="none" stroke="var(--logo-line)" stroke-width="3"/><path d="M29 22a11 11 0 1 0 0 20" fill="none" stroke="var(--logo-c)" stroke-width="7" stroke-linecap="round"/><circle cx="42" cy="32" r="4.5" fill="var(--logo-dot)"/></svg><div class="progress" role="progressbar" aria-label="正在启动 Copher"></div><div class="label">正在启动 Copher…</div></div></body></html>`,
		t.Name, t.Canvas, t.Surface, t.Line, t.Fg, t.Muted, t.Accent, t.AccentSoft)
}

// bootSidecar starts copher serve off the UI thread and navigates the window as
// soon as /healthz answers. Any failure replaces the loading page with an
// explanation rather than leaving a spinner forever.
func bootSidecar(win *mygo.Window, stateDir string, store SettingsStore, shell *Shell) {
	// Resolve the sidecar now that the App (and its resource paths) is ready.
	// A packaged app ships copher under <resources>/bin/copher; a bare
	// `go run`/`go test` falls back to COPHER_SIDECAR or `copher` on PATH.
	cfg := sidecarConfig{
		Binary:   sidecarBinary(),
		StateDir: stateDir,
		LogPath:  filepath.Join(stateDir, "copher-serve.log"),
		Version:  appVersion,
	}

	fail := func(title, message string) {
		log.Printf("[copher-mygo] %s: %s", title, message)
		win.Page().LoadHTML(messageWindowHTML(title, message), "")
	}

	settings := store.Load()

	// First run has no workspace saved: ask for one with a native dialog
	// instead of guessing. A saved workspace is reused as-is, so restarts
	// are silent.
	workspace := settings.Workspace
	if workspace == "" {
		workspace = os.Getenv("COPHER_WORKSPACE")
	}
	if workspace == "" {
		chosen, err := chooseWorkspace("")
		if err != nil || chosen == "" {
			fail("尚未选择工作目录", "重新启动 Copher Pure 并在对话框中选择一个工作目录即可开始。")
			return
		}
		workspace = chosen
		settings.Workspace = workspace
		if err := store.Save(settings); err != nil {
			log.Printf("[copher-mygo] 工作目录没能保存: %v", err)
		}
	}

	started, err := startSidecar(cfg, settings, workspace)
	if err != nil {
		fail("Copher Pure 启动失败", err.Error())
		return
	}

	// Remember the port and token so a restart keeps the same webview
	// origin (localStorage, theme, language and token survive).
	settings.Port = started.Port
	settings.Token = started.Token
	if err := store.Save(settings); err != nil {
		log.Printf("[copher-mygo] 端口/令牌没能保存: %v", err)
	}

	// The token travels in the fragment, exactly as in the Tauri shell, so it
	// never reaches the server's access log.
	pageURL := started.URL()

	win.OnClosed(func() {
		started.Stop()
	})
	// 唤醒模式：设置页通过 Shell.Ambient* 读写开关与快捷键，热键由
	// GlobalShortcut 注册，浮窗和 Tauri 壳一样是独立的透明窗口。
	shell.ambient = newWakeController(store, win, started, settings)
	// Restore mirrored preferences into this origin's localStorage. A sidecar
	// port change gives the webview a brand-new origin whose storage starts
	// empty, and the JS bridge may not be ready yet at first paint, so the shell
	// writes the mirror itself once the DOM is up. Never overwrite values the
	// page already has.
	win.Page().OnDOMReady(func() {
		restorePrefsJS(win.Page(), settings)
	})
	if err := win.Page().LoadURL(pageURL); err != nil {
		log.Printf("[copher-mygo] 加载主页面失败: %v", err)
	}
}

// restorePrefsJS seeds only the keys missing from the current origin's
// localStorage, so an existing user choice wins and a fresh origin inherits
// the mirror kept in copher-mygo.json.
func restorePrefsJS(page *mygo.Page, settings Settings) {
	// 旧版本把 master token 写在 #token= 里，页面把它存进 localStorage。现在
	// 主窗口不再自动登录，那枚残留的 master token 会让人以为"没有登录页"——
	// 启动时清掉它，但只清与壳记录的那枚相同的值：用户登录后写入的是会话
	// token，不能误删。
	if settings.Token != "" {
		js := fmt.Sprintf(`try{if(localStorage.getItem("copher_token")===%q)localStorage.removeItem("copher_token")}catch(e){}`, settings.Token)
		if _, err := page.Eval(js); err != nil {
			log.Printf("[copher-mygo] 清理旧 master token 失败: %v", err)
		}
	}
	if settings.Tagline != "" {
		js := fmt.Sprintf(`try{if(null===localStorage.getItem("copher_tagline"))localStorage.setItem("copher_tagline",%q)}catch(e){}`, string(jsonMustMarshal(settings.Tagline)))
		if _, err := page.Eval(js); err != nil {
			log.Printf("[copher-mygo] 恢复品牌标语失败: %v", err)
		}
	}
	if settings.Theme != "" {
		js := fmt.Sprintf(`try{if(null===localStorage.getItem("copher_theme"))localStorage.setItem("copher_theme",%q)}catch(e){}`, string(jsonMustMarshal(settings.Theme)))
		if _, err := page.Eval(js); err != nil {
			log.Printf("[copher-mygo] 恢复主题失败: %v", err)
		}
	}
	// 模型图标是一整个 JSON 对象，不能像标语/主题那样用 %q 塞一个字符串：
	// 这里生成一段调用页面自己的 loadModelIcons/saveModelIcons 的 JS，键值
	// 由 json.Marshal 转义，保证 ref 里带引号或反斜杠时也不会破坏脚本。
	if len(settings.ModelIcons) > 0 {
		payload, err := json.Marshal(settings.ModelIcons)
		if err != nil {
			log.Printf("[copher-mygo] 模型图标序列化失败: %v", err)
			return
		}
		js := fmt.Sprintf(`try{if(!localStorage.getItem("copher_model_icons")){var m=JSON.parse(%q);var next={};for(var k in m){next[k]=m[k]}saveModelIcons(next)}}catch(e){}`, string(payload))
		if _, err := page.Eval(js); err != nil {
			log.Printf("[copher-mygo] 恢复模型图标失败: %v", err)
		}
	}
}

func jsonMustMarshal(v string) []byte {
	b, _ := json.Marshal(v)
	return b
}

func messageWindowHTML(title, message string) string {
	return fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:system-ui,sans-serif;display:grid;place-content:center;height:100vh;margin:0;text-align:center;padding:24px;color:#444}
h1{font-size:20px}p{color:#666}</style></head><body><h1>%s</h1><p>%s</p></body></html>`, htmlEscape(title), htmlEscape(title), htmlEscape(message))
}

func openMessageWindow(title, message string) {
	w := mygo.NewWindow(mygo.WindowOptions{Title: title, Width: 480, Height: 300})
	w.Page().LoadHTML(messageWindowHTML(title, message), "")
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
