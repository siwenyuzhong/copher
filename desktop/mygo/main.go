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
	"fmt"
	"log"
	"net/url"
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
const appVersion = "1.10.11"

func main() {
	// Resolve the app's own state directory before anything else: every file
	// this shell writes (settings, logs, token) lives under it and never under
	// the directory the Tauri shell uses.
	stateDir, err := resolveStateDir()
	if err != nil {
		log.Fatalf("[copher-mygo] 无法定位状态目录: %v", err)
	}
	store := NewSettingsStore(stateDir)
	shell := &Shell{store: store}

	// Bind a small Go object the page can call. The Web UI itself needs none of
	// this — it talks to the copher HTTP API — but a MyGo window can only call
	// Go methods from its own page, and having one here keeps the door open for
	// shell-only features without touching the Tauri code.
	mygo.Bind(shell)

	mygo.App.WhenReady(func() {
		// Resolve the sidecar now that the App (and its resource paths) is ready.
		// A packaged app ships copher under <resources>/bin/copher; a bare
		// `go run`/`go test` falls back to COPHER_SIDECAR or `copher` on PATH.
		cfg := sidecarConfig{
			Binary:   sidecarBinary(),
			StateDir: stateDir,
			LogPath:  filepath.Join(stateDir, "copher-serve.log"),
			Version:  appVersion,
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
				// No directory chosen: there is nothing for the sidecar to
				// serve. Show a short-lived page explaining that rather than
				// opening an empty window.
				openMessageWindow("尚未选择工作目录", "重新启动 Copher Pure 并在对话框中选择一个工作目录即可开始。")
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
			openMessageWindow("Copher Pure 启动失败", err.Error())
			return
		}

		// Remember the port and token so a restart keeps the same webview
		// origin (localStorage, theme, language and token survive).
		settings.Port = started.Port
		settings.Token = started.Token
		if err := store.Save(settings); err != nil {
			log.Printf("[copher-mygo] 端口/令牌没能保存: %v", err)
		}

		// The window is a packaged app's page served from the local sidecar, not
		// one of MyGo's own frontend pages. In release builds MyGo only trusts
		// its own content by default, so window.mygo.call (used by the "new task"
		// directory picker) is refused unless this origin is listed. Trust only
		// the exact sidecar origin -- never "*" -- since the port is random.
		pageURL := started.URL()
		origin := ""
		if u, err := url.Parse(pageURL); err == nil {
			origin = u.Scheme + "://" + u.Host
		}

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
			// URL with a scheme is loaded as-is; only relative URLs are treated
			// as app frontend pages. The token travels in the fragment, exactly
			// as in the Tauri shell, so it never reaches the server's access log.
			URL: pageURL,
			// Trust this exact sidecar origin so bound Go methods (Shell.PickWorkspace)
			// can be called from the page. Without it every call fails with
			// "this page is not allowed to call Go methods (TrustedOrigins)".
			Page: mygo.PageOptions{TrustedOrigins: []string{origin}},
		})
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
		// The sidecar must die with the window: no bearer token should outlive
		// the app that minted it. OnClose hides instead of closing, so this only
		// runs on a genuine quit (see above).
		win.OnClosed(func() {
			started.Stop()
		})

		// 唤醒模式：设置页通过 Shell.Ambient* 读写开关与快捷键，热键由
		// GlobalShortcut 注册，浮窗和 Tauri 壳一样是独立的透明窗口。
		shell.ambient = newWakeController(store, win, started, settings)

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

func openMessageWindow(title, message string) {
	body := fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:system-ui,sans-serif;display:grid;place-content:center;height:100vh;margin:0;text-align:center;padding:24px;color:#444}
h1{font-size:20px}p{color:#666}</style></head><body><h1>%s</h1><p>%s</p></body></html>`, htmlEscape(title), htmlEscape(title), htmlEscape(message))
	w := mygo.NewWindow(mygo.WindowOptions{Title: title, Width: 480, Height: 300})
	w.Page().LoadHTML(body, "")
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
