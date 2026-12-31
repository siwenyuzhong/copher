package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/egoist/mygo"
)

// PORT_RANGE is deliberately different from the Tauri shell's 42090..=42109
// so both desktop builds can run at the same time without stealing each
// other's port. A health check below confirms the process answering there is
// really copher before the window is pointed at it.
const (
	portLo = 42110
	portHi = 42129
)

type sidecarConfig struct {
	Binary   string // path to the copher binary (or "copher" on PATH)
	StateDir string
	LogPath  string
	Version  string
}

// startedSidecar is the live process plus the address the window sits on.
type startedSidecar struct {
	cmd     *exec.Cmd
	Port    int
	Token   string
	Version string
}

// URL is the address handed to the main webview. It deliberately carries NO
// token: this app signs in with its own username/password account (one month
// session), so the page must land on the login gate rather than arrive as the
// master owner. The sidecar still gets its master token on the command line —
// the wake window needs it — but the main window never sees it in the URL.
//
// `shell=mygo` is a non-secret marker the frontend reads on first paint to
// apply this shell's title-bar layout (hide the product name, keep the
// sidebar toggle beside the system traffic lights).
func (s *startedSidecar) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/?v=%s&shell=mygo", s.Port, s.Version)
}

// tokenURL is the same address with the master token in the fragment. Only the
// ambient (wake) windows use it: they call /api/ambient/* and have no login
// gate of their own.
func (s *startedSidecar) tokenURL() string {
	return fmt.Sprintf("%s#token=%s", s.URL(), s.Token)
}

// Stop terminates the sidecar. Idempotent: a second call is harmless.
func (s *startedSidecar) Stop() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Kill()
	// Do not reap here if the process was started with Start(): Kill sends
	// SIGKILL and Wait would block only briefly. Best effort is enough — the
	// process is a loopback server whose token dies with this app.
	_ = s.cmd.Wait()
}

// startSidecar chooses a port and token, starts `copher serve` and waits until
// /healthz answers before returning. On failure it kills whatever it started.
func startSidecar(cfg sidecarConfig, settings Settings, workspace string) (*startedSidecar, error) {
	port := choosePort(settings.Port)
	if port == 0 {
		return nil, fmt.Errorf("端口 %d–%d 都被占用了", portLo, portHi)
	}
	token := settings.Token
	if token == "" {
		var err error
		token, err = newToken()
		if err != nil {
			return nil, fmt.Errorf("生成令牌失败: %w", err)
		}
	}

	args := []string{
		"serve",
		"-addr", fmt.Sprintf("127.0.0.1:%d", port),
		"-dir", workspace,
		"-token", token,
		"-terminals",
	}
	cmd := exec.Command(cfg.Binary, args...)
	// COPHER_DESKTOP makes the server watch its parent and exit if the shell
	// dies abruptly, so a stray token never keeps listening on its own.
	cmd.Env = append(os.Environ(), "COPHER_DESKTOP=1")
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := os.MkdirAll(filepath.Dir(cfg.LogPath), 0o700); err == nil {
		if f, err := os.OpenFile(cfg.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			cmd.Stdout = f
			cmd.Stderr = f
			defer f.Close()
		}
	}
	log.Printf("[copher-mygo] 启动 sidecar: %s %v (日志 %s)", cfg.Binary, args, cfg.LogPath)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法启动 copher serve（%s）: %w", cfg.Binary, err)
	}

	started := &startedSidecar{cmd: cmd, Port: port, Token: token, Version: cfg.Version}
	if err := waitHealthy(port, 12*time.Second); err != nil {
		started.Stop()
		return nil, fmt.Errorf("copher serve 没能就绪（日志 %s）: %w", cfg.LogPath, err)
	}
	return started, nil
}

// waitHealthy polls /healthz until it answers or the deadline passes.
func waitHealthy(port int, timeout time.Duration) error {
	url := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(timeout)
	var last error
	// Poll quickly while the sidecar boots; a slow 150ms sleep adds up to 150ms
	// of latent window time on every launch (and up to 600ms on a cold start).
	const interval = 20 * time.Millisecond
	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			last = fmt.Errorf("/healthz 返回 %d", resp.StatusCode)
		} else {
			last = err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		if remaining < interval {
			time.Sleep(remaining)
		} else {
			time.Sleep(interval)
		}
	}
	if last == nil {
		last = fmt.Errorf("超时")
	}
	return last
}

// choosePort prefers last launch's port when it is free (stable webview
// origin), otherwise takes the first free one in the range.
func choosePort(preferred int) int {
	if preferred >= portLo && preferred <= portHi && isFree(preferred) {
		return preferred
	}
	for p := portLo; p <= portHi; p++ {
		if isFree(p) {
			return p
		}
	}
	return 0
}

func isFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// newToken returns a 32-byte random hex bearer token.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// mygoPath returns MyGo's per-user data directory for this app. It is in a
// separate file from settings.go only so the mygo import stays in one place.
func mygoPath() (string, error) {
	return mygo.App.Path(mygo.PathUserData)
}

// goos is kept for build-time diagnostics in README/tests.
var goos = runtime.GOOS
