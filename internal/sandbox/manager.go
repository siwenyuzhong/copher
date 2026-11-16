package sandbox

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"copher/internal/config"
)

// Manager owns the containers of one process. Containers are per session and
// per workspace: a delegated session working in a private git worktree gets its
// own container, because its writable root is that worktree, not the parent
// workspace.
type Manager struct {
	opts Options
	log  *slog.Logger

	mu     sync.Mutex
	byKey  map[string]*Docker
	closed bool
}

// New validates the policy and checks that Docker is reachable. A configuration
// that asks for a container and a machine that cannot provide one is a startup
// error, not a tool call that silently runs on the host.
func New(opts Options, log *slog.Logger) (*Manager, error) {
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{opts: opts, log: log, byKey: map[string]*Docker{}}
	if !opts.Enabled {
		return m, nil
	}
	if strings.TrimSpace(opts.Image) == "" {
		return nil, fmt.Errorf("container.image is required when container.enabled is true")
	}
	if runtime.GOOS == "windows" {
		// The workspace is mounted at the *same absolute path* on both sides, which
		// is what lets a path a file tool returned be used unchanged, and there is no
		// such path on Windows: a container's /C:/… is not the host's C:\…. Reaching
		// for a different convention here would be a redesign, and running the
		// commands on the host instead is the answer this project has already refused.
		return nil, fmt.Errorf("container.enabled is true, but a container cannot mount a Windows workspace at its own path; run copher inside the container instead (see deploy/container)")
	}
	if opts.Docker == "" {
		opts.Docker = "docker"
	}
	bin, err := exec.LookPath(opts.Docker)
	if err != nil {
		return nil, fmt.Errorf("container.enabled is true but %q is not on PATH: %w", opts.Docker, err)
	}
	m.opts.Docker = bin
	m.opts.applyDefaults()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "version", "--format", "{{.Server.Version}}")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("container.enabled is true but the Docker daemon did not answer: %w: %s",
			err, strings.TrimSpace(stderr.String()))
	}
	return m, nil
}

func (o *Options) applyDefaults() {
	if o.Network == "" {
		o.Network = "none"
	}
	if o.Memory == "" {
		o.Memory = "4g"
	}
	if o.CPUs <= 0 {
		o.CPUs = 2
	}
	if o.PidsLimit <= 0 {
		o.PidsLimit = 512
	}
	if o.User == "" && runtime.GOOS != "windows" {
		// Running as the caller keeps files created in the bind mount owned by
		// the person, not by root. The numeric form works in an image with no
		// matching /etc/passwd entry.
		o.User = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	}
}

// Enabled reports whether a container should be used at all.
func (m *Manager) Enabled() bool { return m != nil && m.opts.Enabled }

// Image is the configured image, for a startup log line.
func (m *Manager) Image() string {
	if m == nil {
		return ""
	}
	return m.opts.Image
}

// Machine returns the container for one session and workspace, creating it on
// first use. The same pair always gets the same container, so `cd`, exported
// variables and installed packages survive between tool calls.
func (m *Manager) Machine(ctx context.Context, sessionID, workspace string) (Machine, error) {
	if !m.Enabled() {
		return nil, nil
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("a container needs a session id")
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, fmt.Errorf("container workspace %q: %w", workspace, err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("container workspace %q: %w", abs, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("container workspace %q is not a directory", abs)
	}
	key := sessionID + "\x00" + abs

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, fmt.Errorf("the container manager is closing")
	}
	if d := m.byKey[key]; d != nil {
		return d, nil
	}
	d, err := m.create(ctx, key, sessionID, abs)
	if err != nil {
		return nil, err
	}
	m.byKey[key] = d
	m.log.Info("sandbox container started",
		"container", d.ID(), "session", sessionID, "workspace", abs, "image", m.opts.Image)
	return d, nil
}

// create runs one `docker run`. It is called with the manager lock held so two
// first commands in the same session cannot race into two containers.
func (m *Manager) create(ctx context.Context, key, sessionID, workspace string) (*Docker, error) {
	if strings.Contains(workspace, ",") {
		// --mount is the form that survives a path with a colon; its own
		// separator is the comma, and a path containing one has no escaping.
		return nil, fmt.Errorf("container workspace %q contains a comma, which --mount cannot represent", workspace)
	}
	name := "copher-" + shortHash(key)
	args := []string{
		"run", "-d", "--rm", "--init",
		"--name", name,
		"--label", "copher.managed=1",
		"--label", "copher.session=" + sessionID,
		"--label", "copher.workspace=" + workspace,
		"--network", m.opts.Network,
		"--pids-limit", strconv.Itoa(m.opts.PidsLimit),
		"--memory", m.opts.Memory,
		"--cpus", strconv.FormatFloat(m.opts.CPUs, 'f', -1, 64),
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--workdir", workspace,
		"--mount", "type=bind,source=" + workspace + ",target=" + workspace,
		// A locale the image is trusted to have, set once here rather than on every
		// exec: without one, coreutils in a C-locale container turns every non-ASCII
		// filename into question marks, and the model reads that back as the name.
		"--env", "HOME=/tmp",
		"--env", "TMPDIR=/tmp",
		"--env", "LANG=C.UTF-8",
		"--env", "LC_ALL=C.UTF-8",
	}
	if m.opts.User != "" {
		args = append(args, "--user", m.opts.User)
	}
	if m.opts.ReadOnly {
		args = append(args,
			"--read-only",
			"--tmpfs", "/tmp:rw,nosuid,nodev",
			"--tmpfs", "/var/tmp:rw,nosuid,nodev",
		)
	}
	for _, kv := range m.opts.Env {
		args = append(args, "--env", kv)
	}
	args = append(args, m.opts.ExtraArgs...)
	args = append(args, "--entrypoint", "/bin/sh", m.opts.Image,
		"-c", "while :; do sleep 3600; done")

	// The container outlives the command that asked for it, so the request's own
	// context is the wrong deadline: a turn aborted halfway through would tear
	// down a machine its shells are still using. It is bounded the other way
	// instead, because the manager lock is held while this waits and a daemon that
	// never answers would otherwise stop every other session's first command too.
	startCtx, cancelStart := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancelStart()
	cmd := exec.CommandContext(startCtx, m.opts.Docker, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("container start failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	id := strings.TrimSpace(stdout.String())
	if id == "" {
		return nil, fmt.Errorf("container start returned no id: %s", strings.TrimSpace(stderr.String()))
	}
	d := &Docker{bin: m.opts.Docker, id: id, workspace: workspace}

	// A container that exits immediately (a missing shell, an image without
	// `sleep`, a bad user) looks like success to `docker run -d`. Ask it.
	running, err := m.dockerOutput(startCtx, "inspect", "-f", "{{.State.Running}}", id)
	if err != nil {
		_ = d.Close(context.Background())
		return nil, err
	}
	if strings.TrimSpace(running) != "true" {
		logs, _ := m.dockerOutput(startCtx, "logs", "--tail", "40", id)
		_ = d.Close(context.Background())
		return nil, fmt.Errorf("container %s exited immediately: %s", id, strings.TrimSpace(logs))
	}
	// Whether the image has coreutils `timeout` decides if a command can be given
	// a deadline the container enforces. Its absence costs a convenience and not
	// the isolation — the harness still cancels the client, and the machine is
	// torn down with the session it belongs to — so this is probed instead of
	// required, and what the probe found is recorded rather than guessed per call.
	if _, ok := d.LookPath(startCtx, "timeout"); ok {
		d.hasTimeout = true
	} else {
		m.log.Warn("container image has no timeout command; commands are bounded by the harness alone",
			"image", m.opts.Image)
	}
	return d, nil
}

// dockerOutput runs a docker subcommand that is not an exec, such as inspect or
// logs, and returns its stdout.
func (m *Manager) dockerOutput(ctx context.Context, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, m.opts.Docker, argv...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s",
			strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// CloseSession stops the containers of one session, including the containers of
// its private worktrees.
func (m *Manager) CloseSession(sessionID string) {
	if !m.Enabled() {
		return
	}
	prefix := sessionID + "\x00"
	m.mu.Lock()
	var gone []*Docker
	for key, d := range m.byKey {
		if strings.HasPrefix(key, prefix) {
			gone = append(gone, d)
			delete(m.byKey, key)
		}
	}
	m.mu.Unlock()
	for _, d := range gone {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := d.Close(ctx); err != nil {
			m.log.Warn("sandbox container close failed", "container", d.ID(), "err", err)
		}
		cancel()
	}
}

// Close stops every container this process owns.
func (m *Manager) Close() {
	if !m.Enabled() {
		return
	}
	m.mu.Lock()
	m.closed = true
	gone := make([]*Docker, 0, len(m.byKey))
	for _, d := range m.byKey {
		gone = append(gone, d)
	}
	m.byKey = map[string]*Docker{}
	m.mu.Unlock()
	for _, d := range gone {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := d.Close(ctx); err != nil {
			m.log.Warn("sandbox container close failed", "container", d.ID(), "err", err)
		}
		cancel()
	}
}

// shortHash is a stable, filesystem-safe name for a container. The key holds both
// the session and the workspace, so two sessions in one directory, and two
// directories for one session, each get a container of their own.
//
// Every byte of the key takes part. A name built from only its beginning would hand
// a session's second worktree the container of its first — the session id and the
// first bytes of the path being identical for two checkouts side by side — and the
// answer would be Docker refusing a duplicate --name for what is really two
// different sandboxes.
func shortHash(s string) string {
	// FNV-1a over 64 bits, which for the handful of keys one process holds is a
	// name rather than a guard: a collision means Docker refuses the second
	// container's name, and the message says so.
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	var sum [8]byte
	for i := range sum {
		sum[i] = byte(h >> (8 * i))
	}
	return hex.EncodeToString(sum[:])
}

// CommandEnv is the environment a command inside a container is given.
//
// The host's environment is deliberately not forwarded: a copher server's
// environment is where its provider API keys live, and a command the model wrote
// is exactly the thing that must not be able to print them. So a container
// command keeps the image's own environment plus what is named here, all of
// which is safe to say out loud.
func CommandEnv(scope string) []string {
	out := []string{
		"HOME=/tmp",
		"TMPDIR=/tmp",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TERM=xterm-256color",
		"COPHER_SANDBOX=1",
	}
	if scope != "" {
		out = append(out, "COPHER_SESSION="+scope)
	}
	return out
}

// OptionsOf is the container policy a configuration asks for. It lives here rather
// than at each call site because the two halves have to agree on which empty value
// means "use the built-in default" and which means "no default at all", and a
// policy that drifts between them is a policy nobody read correctly.
func OptionsOf(c config.Container) Options {
	return Options{
		Enabled:   c.Enabled,
		Image:     strings.TrimSpace(c.Image),
		Docker:    strings.TrimSpace(c.Docker),
		Network:   strings.TrimSpace(c.Network),
		Memory:    strings.TrimSpace(c.Memory),
		CPUs:      c.CPUs,
		PidsLimit: c.PidsLimit,
		User:      strings.TrimSpace(c.User),
		ReadOnly:  c.ReadOnly,
		Env:       c.Env,
		ExtraArgs: c.ExtraArgs,
	}
}
