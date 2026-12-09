// Command copher runs the agent server, one-shot sessions, and small clients.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/quest"
	"copher/internal/secret"
	"copher/internal/session"
	"copher/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		if os.Getenv("CI") != "" || os.Getenv("COPHER_NO_TUI") != "" {
			if err := tui([]string{}); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		}
		if err := tuiFull([]string{}); err != nil {
			// fallback to old tui
			if err2 := tui([]string{}); err2 != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		}
		return
	}
	var err error
	if strings.HasPrefix(os.Args[1], "-") {
		// A bare flag is not always a UI flag: --version must not reach the TUI,
		// which would reject it and then try to start an interface.
		switch os.Args[1] {
		case "-v", "--version":
			fmt.Println(version.Version)
			return
		case "-h", "--help":
			usage(os.Stdout)
			return
		}
		// `copher -plan` is the same as `copher tui -plan`: the UI is the default
		// command, so its flags must not need the subcommand in front of them.
		if err = tuiFull(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "tui", "ui":
		err = tuiFull(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	case "quest":
		err = questCmd(os.Args[2:])
	case "sessions":
		err = listSessions(os.Args[2:])
	case "prune":
		err = prune(os.Args[2:])
	case "backup":
		err = backupCmd(os.Stdout, os.Args[2:])
	case "secrets":
		err = secretsCmd(os.Args[2:])
	case "models":
		err = listModels(os.Args[2:])
	case "tools":
		err = listTools(os.Args[2:])
	case "skills":
		err = listSkills(os.Args[2:])
	case "mcp":
		err = mcpCmd(os.Args[2:])
	case "sandbox":
		err = sandbox(os.Args[2:])
	case "daemon":
		err = daemon(os.Args[2:])
	case "workflow":
		err = workflowCmd(os.Args[2:])
	case "update":
		err = updateCmd(os.Args[2:])
	case "version":
		fmt.Println(version.Version)
	case "help":
		usage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `copher %s - a concurrent coding agent

Usage:
  copher        Start interactive terminal UI (default)
  copher tui    Start interactive terminal UI
                [-dir DIR] [-agent NAME] [-model REF] [-session ID]
                [-mode default|acceptEdits|bypassPermissions|fullAccess|plan] [-plan] [-yolo]
                [-non-interactive deny|ask]
  copher serve  [-addr HOST:PORT] [-dir DIR] [-token TOKEN] [-db FILE]
  copher run    [-dir DIR] [-agent NAME] [-model REF] [-session ID] [-json]
                [-mode NAME] [-plan] [-yolo] [-non-interactive deny|ask] <prompt>
  copher quest  [-dir DIR] [-spec PATH] [-agent NAME] [-model REF] [-mode NAME]
                [-yolo] [-approve] [-dry-run] [-max-rounds N] [-json] [-db FILE]
                Drive a project to a spec from outside the turn: rounds keep going until
                the approved acceptance commands all exit 0 and the task ledger is clear.
                -approve walks the commands and asks a person about each one; -yolo does
                not bypass that. Use -mode fullAccess to include acceptance commands.
  copher sessions [-addr URL] [-token TOKEN] [-dir DIR] [-limit N] [-all]
  copher prune   [-dir DIR] [-db FILE] [-json]
                Run one retention pass now and report what it removed
  copher backup  [-dir DIR] [-db FILE] [-to PATH] [-json]
                Write one consistent copy of the session database. The -wal file beside a
                live database holds the writes that have not been checkpointed yet, so
                copying the .db alone gives a copy that is behind, or one that will not
                open. What this writes needs no -wal to be read.
  copher secrets status [-dir DIR] [-db FILE]
                Report where this machine's master key is and which sealed values it
                cannot open. A configuration copied without its state directory, or a
                reinstalled keychain, is the case: the providers behind an unreadable
                key start unconfigured instead of the program refusing to start.
  copher secrets rekey  [-dir DIR] [-db FILE] [-to KEY_FILE] [-dry-run]
                Move every readable sealed value onto a new key, or onto the key file
                copied from the machine that still opens them. Writes nothing unless
                every value opened first, and keeps master.key.pre-rekey plus a .bak
                beside each file it touches.
  copher models  [-addr URL] [-token TOKEN] [-dir DIR]
  copher tools   [-addr URL] [-token TOKEN] [-dir DIR]
  copher skills  [-addr URL] [-token TOKEN] [-dir DIR]
  copher mcp     [-dir DIR] [-allow TOOLS|*] [-mode NAME] [-http HOST:PORT]
                Serve Copher itself as an MCP server (stdio by default)
  copher mcp auth <server>   Finish OAuth for a configured remote MCP server
  copher mcp list           [-dir DIR] [-json]
  copher mcp resources      [-dir DIR] [-json] [SERVER]
  copher mcp prompts        [-dir DIR] [-json] [SERVER]
  copher mcp read    <server> <uri>
  copher mcp prompt  <server> <name> [arg=value ...]
                Ask the configured servers what they actually offer
  copher sandbox [-mode workspace|strict] [-workspace DIR] [-allow-write PATH]...
                [-net] [-cpu N] [-address-space BYTES] [-procs N] -- <program> [args]
                Run one program confined, the way the shell tool confines its commands
  copher sandbox --probe
                Report what this kernel can confine, as JSON
  copher daemon [-dir DIR] [-db FILE] [-serve] [-log-level LEVEL]
                Keep the schedule firing with no terminal attached
  copher daemon status
                Report whether the daemon is running, from its pid file
  copher daemon install [-target user|system|launchd] [-dir DIR] [-serve]
                        [--print-only|--yes]
                Print, and only with --yes write, a unit file for this platform
  copher daemon uninstall [-target user|system|launchd] [--yes]
                Remove the unit file copher wrote, and no other
  copher workflow list   [-dir DIR] [-db FILE] [-json]
  copher workflow show   [-dir DIR] [-db FILE] <name|id>
  copher workflow add    [-dir DIR] [-db FILE] <file>
  copher workflow run    [-dir DIR] [-db FILE] [-agent NAME] [-mode NAME] [-model REF]
                         [-json] <name|id|file>
  copher workflow runs   [-dir DIR] [-db FILE] [-json] [-limit N] [name|id]
  copher workflow delete [-dir DIR] [-db FILE] <name|id>
                Run a named recipe of agent, shell and verify steps from
                .copher/workflows/. Shell steps run as you, so a recipe is
                trusted in the same sense a Makefile is.
  copher version
  copher update [-check] [-url URL] [-json]
                Check the release manifest and replace this binary when a newer
                version exists; -check only looks. The new version runs on the
                next launch.

Permission modes:
  default            ask whenever policy has no rule for the action
  acceptEdits        edits inside the workspace are approved without asking
  bypassPermissions  approve every tool action; hard policies still apply
  fullAccess         no permission prompts, including turn and acceptance gates
  plan               read and search only; writing requires approving the plan

Environment:
  COPHER_DB      SQLite path (default: user config dir /copher/copher.db)
  COPHER_ADDR    default server address
  COPHER_TOKEN   default API token
  COPHER_MODEL   default model reference

Examples:
  copher
  copher run -dir . "explain the repository layout"
  copher serve -dir .
`, version.Version)
}

func level(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func logger(l string) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level(l)}))
}

// screenSafeLogger is the logger for the full-screen interface. The TUI owns
// every row of the terminal: a log line written to stderr while it is on screen
// lands in the middle of the picture and tears the frame — the reports of a
// second "Ask anything..." row or a stray time=... line are exactly that. So
// the log goes to copher.log beside the database instead. slog's package default
// follows, because code that logs through slog.Info without an injected logger
// would otherwise still reach the screen. The returned func closes the file —
// call it only after everything that logs has stopped.
func screenSafeLogger(l string) (*slog.Logger, func()) {
	path := filepath.Join(app.StateDir(), "copher.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			log := slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: level(l)}))
			prev := slog.Default()
			slog.SetDefault(log)
			return log, func() {
				slog.SetDefault(prev)
				_ = f.Close()
			}
		}
	}
	return logger(l), func() {}
}

// modeFlag resolves the session's permission mode from --mode, --plan and --yolo.
// An explicit --mode wins; the two shorthands only apply when nothing more
// specific was given, so "--plan --yolo" does not silently pick the permissive one.
func modeFlag(mode string, plan, yolo bool) (string, error) {
	if mode != "" {
		if !core.ModeValid(mode) {
			return "", fmt.Errorf("unknown permission mode %q (want one of %s)", mode, strings.Join(core.Modes, "|"))
		}
		return mode, nil
	}
	if plan {
		return core.ModePlan, nil
	}
	if yolo {
		return core.ModeBypass, nil
	}
	return "", nil
}

// nonInteractive installs a permission responder for runs with no client to ask.
// "deny" refuses every request instead of waiting out the approval timeout;
// anything else leaves the interactive flow in charge and returns nil.
func nonInteractive(kind string) func(core.PermissionRequest) core.Decision {
	if !strings.EqualFold(strings.TrimSpace(kind), "deny") {
		return nil
	}
	return func(core.PermissionRequest) core.Decision { return core.DecisionReject }
}

func loadConfig(dir, addr, token, db, logLevel string) (*config.Config, error) {
	if db != "" {
		_ = os.Setenv("COPHER_DB", db)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return nil, err
	}
	// A key the config file keeps sealed is unlocked at the load, so every place that
	// reads a configuration — startup, a reload, the remote bridge — hands the same
	// plaintext to whatever builds providers next. A key this machine cannot unlock
	// becomes empty and a note on the Config rather than a failed load: losing the
	// state directory is a common thing to happen to a copied configuration, and a
	// program that will not start tells the person nothing about which key to re-enter.
	// The notes are left on the Config for whoever holds a logger, since startup gets
	// one later than the load.
	cfg.OpenSecrets(secret.New(app.StateDir(), nil))
	if addr != "" {
		cfg.Server.Addr = addr
	}
	if token != "" {
		cfg.Server.Token = token
	}
	_ = logLevel
	return cfg, nil
}

// checkBind is the boundary a server cannot talk itself past: an address that
// answers beyond this machine has to carry a credential, or it is an open door with a
// sign on it saying "copher".
//
// The decision is made on the address the listener actually bound rather than the
// string that was typed, because ":4096", "0.0.0.0:4096" and an empty host all mean
// every interface. Serving anyway is possible through an environment variable and not
// through a configuration field: a network-isolated deployment is a real choice, but
// it has to be made in the room where the process starts, not left in a file that a
// backup or a pasted config carries off the machine.
func checkBind(addr net.Addr, cfg *config.Config, getenv func(string) string, log *slog.Logger) error {
	if core.AddrIsLoopback(addr) {
		return nil
	}
	if strings.TrimSpace(cfg.Server.Token) != "" || len(cfg.Server.Keys) > 0 {
		if cfg.Server.Terminals {
			log.Warn("/api/terminals is enabled on an address that reaches beyond this machine: "+
				"whoever holds the token can run any program in this workspace from a browser tab",
				"addr", addr.String())
		}
		return nil
	}
	if getenv("COPHER_ALLOW_INSECURE") == "1" {
		log.Warn("serving with no token on an address that reaches beyond this machine, "+
			"because COPHER_ALLOW_INSECURE=1; anyone who can route to this port owns this workspace",
			"addr", addr.String())
		return nil
	}
	return fmt.Errorf("%s reaches beyond this machine and no token is configured, so every endpoint would "+
		"be open to anyone who can route to the port: set server.token or server.keys (or pass -token), "+
		"bind to 127.0.0.1, or set COPHER_ALLOW_INSECURE=1 to serve without a token deliberately",
		addr)
}

// printAccessAddrs tells a person who just started a server how to reach it from another
// device on the same network. A loopback bind is reachable only on this machine, so there
// is nothing to print; a bind that reaches beyond it (0.0.0.0, a LAN IP, a wildcard) means
// the port is answering on every interface, and the useful thing to read is which of those
// interfaces a phone on the same Wi-Fi can dial. The token reminder follows because a
// non-loopback address is exactly the case where one is required.
func printAccessAddrs(addr net.Addr, token string) {
	if core.AddrIsLoopback(addr) {
		return
	}
	port := 0
	if ta, ok := addr.(*net.TCPAddr); ok {
		port = ta.Port
	} else {
		fmt.Printf("access:  http://%s (reachable beyond this machine)\n", addr.String())
		if token != "" {
			fmt.Println("          open the page on a phone, then add it to the home screen")
		}
		return
	}
	ips := lanIPs()
	if len(ips) == 0 {
		fmt.Printf("access:  http://%s (reachable beyond this machine)\n", addr.String())
	} else {
		fmt.Println("access:  reachable from the local network —")
		for _, ip := range ips {
			fmt.Printf("          http://%s:%d\n", ip, port)
		}
	}
	if token != "" {
		fmt.Println("          open the page on a phone, then add it to the home screen")
	} else {
		fmt.Println("          no token configured: anyone who can route to this port owns this workspace")
	}
}

// lanIPs lists the IPv4 addresses of this machine's non-loopback, non-link-local
// interfaces — the ones a phone on the same Wi-Fi can dial. IPv6 link-local and loopback
// are skipped: they do not reach a phone.
func lanIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			// Skip the 169.254/16 link-local range: it is not routable to a phone.
			if ip4[0] == 169 && ip4[1] == 254 {
				continue
			}
			out = append(out, ip4.String())
		}
	}
	return out
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "", "listen address")
	dir := fs.String("dir", ".", "working directory")
	token := fs.String("token", "", "API bearer token")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "info", "debug|info|warn|error")
	terminals := fs.Bool("terminals", false, "expose /api/terminals: a browser-attached shell, for a loopback server only")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, *addr, *token, *db, *logLevel)
	if err != nil {
		return err
	}
	// Only ever switched on: a configuration file that said no must not be talked out
	// of it by one more flag on the command line.
	if *terminals {
		cfg.Server.Terminals = true
	}
	log := logger(*logLevel)
	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	ln, err := net.Listen("tcp", cfg.Server.Addr)
	if err != nil {
		return err
	}
	if err := checkBind(ln.Addr(), cfg, os.Getenv, log); err != nil {
		_ = ln.Close()
		return err
	}
	srv := &http.Server{
		Handler:           a.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	fmt.Printf("copher %s listening on http://%s\n", version.Version, ln.Addr())
	fmt.Printf("workdir: %s\nmodel:   %s\nproject: %s\ndb:      %s\n", cfg.Workdir, cfg.Model, cfg.Project, app.DBPath())
	if cfg.Server.Token != "" {
		fmt.Println("auth:    bearer token required")
	}
	// A server bound beyond loopback is exactly the case where a phone on the same
	// network can dial it; print the addresses that reach, so the user does not have
	// to dig for the machine's IP before opening the page on a phone.
	printAccessAddrs(ln.Addr(), cfg.Server.Token)
	// The warning in app.New names which secret failed; this says the thing a person
	// reading the banner needs first: the server is up, and some of it is not configured.
	if n := len(cfg.SecretProblems); n > 0 {
		fmt.Printf("secrets: %d sealed value(s) could not be unlocked here, so those providers start\n"+
			"         unconfigured — see `copher secrets status`, then enter the keys again\n", n)
	}
	// What a person reads when the server comes up has to be the boundary that is
	// actually in force. With the container on, the process profile is not applied,
	// so promising "confined by shell.sandbox" would name a wall that is not there.
	if cfg.Container.Enabled {
		fmt.Printf("container: commands run in %s, not on this machine\n", cfg.Container.Image)
	}
	if cfg.Server.Terminals {
		if cfg.Container.Enabled {
			fmt.Println("terminals: /api/terminals serves browser shells opened inside that container")
		} else {
			fmt.Println("terminals: /api/terminals serves browser shells, confined by shell.sandbox")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The desktop shell starts this process and kills it on exit. If it died some
	// other way there is nobody left to kill us, and a bearer token on a listening
	// port should not outlive the app that minted it.
	if os.Getenv("COPHER_DESKTOP") != "" {
		watchParent(log, stop)
	}
	// A server is where a schedule belongs: it is up longer than any one client, and
	// the jobs' next firing times are in the database rather than in this process.
	a.StartJobs(ctx)
	// The same argument covers the retention policy: it is a housekeeping task for
	// the database the server shares with every client, not a step of one request.
	a.StartRetention(ctx)
	// And the private working trees a delegated session was holding when the last
	// server for this workspace ended go the same way.
	a.SweepWorktrees()
	// A process that died mid-turn left its sessions — including the children
	// nobody will ever open again — saying "running". Nothing else closes those
	// records, so this sweep does, before the port starts answering.
	if n, err := a.Sessions.ReapZombies(ctx); err != nil {
		a.Log.Warn("could not reclaim abandoned turns", "err", err)
	} else if n > 0 {
		a.Log.Info("reclaimed abandoned turns", "sessions", n)
	}
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			return err
		}
		return nil
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return nil
}

// watchParent shuts the server down once the process that started it is gone.
//
// A unix child is re-parented when its parent dies, so a changed getppid is the
// evidence. Windows reports the creator pid from a value cached at process
// creation, which never changes, so the check is skipped there rather than
// guessed at: the shell still kills the child when it exits normally.
func watchParent(log *slog.Logger, stop context.CancelFunc) {
	if runtime.GOOS == "windows" {
		return
	}
	parent := os.Getppid()
	go func() {
		for {
			time.Sleep(2 * time.Second)
			if now := os.Getppid(); now != parent {
				log.Warn("parent process is gone, shutting down", "parent", parent, "now", now)
				stop()
				return
			}
		}
	}()
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	agent := fs.String("agent", "", "agent name")
	model := fs.String("model", "", "model reference")
	sessionID := fs.String("session", "", "continue an existing session")
	mode := fs.String("mode", "", "permission mode: default|acceptEdits|bypassPermissions|fullAccess|plan")
	plan := fs.Bool("plan", false, "plan only: read and search, then ask before writing")
	yolo := fs.Bool("yolo", false, "approve every permission request")
	nonInt := fs.String("non-interactive", "ask", "deny|ask: answer requests without a client, or wait for stdin")
	db := fs.String("db", "", "SQLite database path")
	jsonMode := fs.Bool("json", false, "print raw events as JSON lines")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	wantMode, err := modeFlag(*mode, *plan, *yolo)
	if err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		prompt = strings.TrimSpace(string(data))
	}
	if prompt == "" {
		return errors.New("prompt is empty")
	}

	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	log := logger(*logLevel)
	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()
	a.Sessions.SetAutoDecision(nonInteractive(*nonInt))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var actor *session.Actor
	if *sessionID != "" {
		actor, err = a.Sessions.Get(ctx, *sessionID)
		if err != nil {
			return err
		}
		if *agent != "" {
			if err := actor.SetAgent(ctx, *agent); err != nil {
				return err
			}
		}
		if *model != "" {
			actor.SetModel(*model)
		}
		if wantMode != "" && wantMode != actor.Meta().Mode {
			if err := actor.SetMode(ctx, wantMode); err != nil {
				return err
			}
		}
	} else {
		meta, err := a.Sessions.Create(ctx, session.CreateInput{
			Agent: *agent, Model: *model, Title: titleFor(prompt), Mode: wantMode,
		})
		if err != nil {
			return err
		}
		actor, err = a.Sessions.Get(ctx, meta.ID)
		if err != nil {
			return err
		}
	}

	sub, replay, ok := actor.Subscribe(actor.BusLast())
	if !ok {
		return errors.New("could not subscribe to session events")
	}
	defer actor.Unsubscribe(sub)
	_ = replay

	p := core.Prompt{Text: prompt}
	if err := actor.Prompt(ctx, p); err != nil {
		return err
	}

	printer := newEventPrinter(*jsonMode, bufio.NewReader(os.Stdin))
	var runErr error
loop:
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				break loop
			}
			done, err := printer.handleEvent(ctx, actor, ev)
			if err != nil {
				runErr = err
			}
			if done {
				break loop
			}
		case <-ctx.Done():
			actor.Interrupt()
			wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = actor.WaitIdle(wctx)
			cancel()
			return ctx.Err()
		}
	}
	if runErr != nil {
		return runErr
	}
	msgs := actor.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == core.RoleAssistant {
			if msgs[i].Error != "" {
				return errors.New(msgs[i].Error)
			}
			break
		}
	}
	if actor.Meta().Status == core.StatusError {
		return errors.New("turn failed")
	}
	return nil
}

// prune runs one retention pass and says what it removed. A long-lived process has
// a timer for this; a cron outside the process needs the same policy from the same
// config, because a hand-written DELETE does not know which events a reconnecting
// client still expects to replay.
// questCmd drives a whole project from a spec file. This is the outer loop: the part that
// decides whether another turn happens, with a judge that re-runs the acceptance commands
// between rounds. Nothing here asks the model whether it is finished.
func questCmd(args []string) error {
	fs := flag.NewFlagSet("quest", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	specPath := fs.String("spec", "", "spec file (default .copher/spec.jsonc in the project)")
	agent := fs.String("agent", "", "agent for the rounds (default build, whose evidence gates are on)")
	model := fs.String("model", "", "model reference")
	mode := fs.String("mode", "", "permission mode: default|acceptEdits|bypassPermissions|fullAccess|plan")
	yolo := fs.Bool("yolo", false, "approve every permission request (never the acceptance commands)")
	approve := fs.Bool("approve", false, "walk through the acceptance commands and ask for each one")
	dryRun := fs.Bool("dry-run", false, "judge once and stop: run no rounds")
	maxRounds := fs.Int("max-rounds", 0, "outer round ceiling (0 takes the spec, then the config)")
	db := fs.String("db", "", "SQLite database path")
	jsonMode := fs.Bool("json", false, "print raw events as JSON lines")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	wantMode, err := modeFlag(*mode, false, *yolo)
	if err != nil {
		return err
	}
	wd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	log := logger(*logLevel)
	sp, err := quest.Load(*specPath, cfg.Root)
	if err != nil {
		return err
	}
	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d := app.NewQuestDriver(a, app.QuestInput{
		Workdir: wd, Spec: sp, Agent: *agent, Mode: wantMode, Model: *model,
	})
	sid, err := d.EnsureSession(ctx, sp)
	if err != nil {
		return err
	}
	judge, err := d.Judge(ctx, sid)
	if err != nil {
		return err
	}
	if *approve {
		return approveAcceptance(ctx, d, judge, sid, sp, bufio.NewReader(os.Stdin), *jsonMode)
	}

	limits := app.QuestConfig(cfg.Quest, sp.Limits)
	if *maxRounds > 0 {
		limits.MaxRounds = *maxRounds
	}

	if *dryRun {
		v, err := judge.Evaluate(ctx, sp, sid)
		if err != nil {
			return err
		}
		if *jsonMode {
			data, _ := json.Marshal(v)
			fmt.Println(string(data))
		} else {
			printVerdict(v)
		}
		if v.Done {
			return nil
		}
		return fmt.Errorf("验收未过：%s", v.Reason)
	}

	// The rounds are unattended, so a permission request has nobody to answer it. The
	// policy still has the last word — Ask checks it before this hook is consulted — and
	// what would have been asked is allowed once instead of left to time out. The hook is
	// put back on the way out: a quest that runs inside a server someone is using must not
	// keep answering for them after it ends.
	prev := a.Sessions.AutoDecision()
	a.Sessions.SetAutoDecision(func(core.PermissionRequest) core.Decision { return core.DecisionOnce })
	defer a.Sessions.SetAutoDecision(prev)

	actor, err := a.Sessions.Get(ctx, sid)
	if err != nil {
		return err
	}
	sub, _, ok := actor.Subscribe(actor.BusLast())
	if !ok {
		return errors.New("could not subscribe to session events")
	}
	defer actor.Unsubscribe(sub)
	go func() {
		printer := newEventPrinter(*jsonMode, bufio.NewReader(os.Stdin))
		// `handleEvent` says done at EvSessionIdle, which is what `copher run` wants: one
		// turn, then exit. A quest is many turns on one session and the actor goes idle
		// between every pair of them, so honouring that flag here would print round one
		// and then stop watching — the rounds that matter most would arrive silent. Keep
		// reading until the subscription itself closes, on the way out at Unsubscribe.
		for ev := range sub.C {
			if _, err := printer.handleEvent(ctx, actor, ev); err != nil && !*jsonMode {
				fmt.Fprintln(os.Stderr, "[turn]", err)
			}
		}
	}()

	runner := quest.NewRunner(d, judge, limits, log, func(n quest.Notice) {
		if *jsonMode {
			data, _ := json.Marshal(n)
			fmt.Println(string(data))
			return
		}
		fmt.Fprintf(os.Stderr, "\n[quest] 第 %d/%d 轮 · %s\n", n.Round, n.MaxRounds, n.Text)
	})

	if !*jsonMode {
		fmt.Fprintf(os.Stderr, "[quest] spec %s · 会话 %s · 上限 %d 轮 · 墙钟 %s\n",
			sp.Path, sid, limits.MaxRounds, limits.WallClock)
	}
	res, err := runner.Run(ctx, sp)
	if err != nil {
		return err
	}
	if *jsonMode {
		data, _ := json.Marshal(res)
		fmt.Println(string(data))
	} else {
		printQuestResult(res)
	}
	if res.Status != quest.StatusSatisfied {
		// A quest that did not converge is a non-zero exit even though it answered: a
		// script that runs quests must not read a stop as a success because the process
		// was polite about it.
		return fmt.Errorf("quest 以 %s 结束", res.Status)
	}
	return nil
}

// approveAcceptance walks the spec's acceptance commands and asks a person about each one
// that has not been approved yet. The approval is pinned to the exact command string, so
// editing a command in the spec brings the question back.
func approveAcceptance(ctx context.Context, d *app.QuestDriver, judge *quest.Judge, sid string, sp *quest.Spec, in *bufio.Reader, jsonMode bool) error {
	fmt.Fprintf(os.Stderr, "%s 的验收命令（判定会真的执行它们）：\n\n", sp.Path)
	asked := 0
	for _, cmd := range sp.Acceptance.Commands {
		if judge.Check("acceptance", []string{cmd}) == policy.Allow {
			fmt.Fprintf(os.Stderr, "  已批准  %s\n", cmd)
			continue
		}
		asked++
		fmt.Fprintf(os.Stderr, "  待批准  %s\n  允许这条命令在这台机器上运行？[y]es / [N]o: ", cmd)
		line, _ := in.ReadString('\n')
		if !strings.EqualFold(strings.TrimSpace(line), "y") && !strings.EqualFold(strings.TrimSpace(line), "yes") {
			fmt.Fprintln(os.Stderr, "  跳过：判定不会跑它，quest 会在缺这条证据的地方停下。")
			continue
		}
		if err := d.Approve(ctx, sid, cmd); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "  已记录（这个项目有效，按命令钉住）")
	}
	if jsonMode {
		data, _ := json.Marshal(map[string]any{"approved": asked})
		fmt.Println(string(data))
	}
	if asked == 0 {
		fmt.Fprintln(os.Stderr, "\n没有需要批准的命令。")
	}
	return nil
}

func printVerdict(v *quest.Verdict) {
	for _, line := range verdictBlockLines(v) {
		fmt.Fprintln(os.Stderr, line)
	}
}

// verdictBlockLines renders one judgement the way both front ends say it: the CLI's
// -dry-run, and the TUI's closing block. Two copies of this wording would drift, and
// the difference between "未运行" and "退出 0" is the one thing a reader must not guess.
func verdictBlockLines(v *quest.Verdict) []string {
	if v == nil {
		return []string{"没有判定记录"}
	}
	var out []string
	for _, c := range v.Commands {
		switch {
		case c.Skipped:
			out = append(out, fmt.Sprintf("未运行  %s（%s）", c.Cmd, c.Reason))
		case c.Exit != 0:
			out = append(out, fmt.Sprintf("退出 %d  %s", c.Exit, c.Cmd))
		default:
			out = append(out, fmt.Sprintf("通过    %s", c.Cmd))
		}
	}
	for _, t := range v.Open {
		out = append(out, fmt.Sprintf("台账未清  %s（%s）", t.Subject, t.Status))
	}
	out = append(out, "判定："+v.Reason)
	return out
}

// verdictBlock is the same report as one string, for a transcript block.
func verdictBlock(v *quest.Verdict) string {
	var b strings.Builder
	for _, line := range verdictBlockLines(v) {
		b.WriteString("  " + line + "\n")
	}
	return b.String()
}

func printQuestResult(res *quest.Result) {
	fmt.Fprintf(os.Stderr, "\n[quest] 结束：%s · %d 轮 · 用时 %s · 成本 %.4f\n",
		res.Status, res.Rounds, res.Elapsed, res.Usage.Cost)
	if res.Message != "" {
		fmt.Fprintln(os.Stderr, res.Message)
	}
	if res.Verdict != nil {
		printVerdict(res.Verdict)
	}
	if res.Findings != "" {
		fmt.Fprintf(os.Stderr, "复核意见：\n%s\n", res.Findings)
	}
	if len(res.Unapproved) > 0 {
		fmt.Fprintf(os.Stderr, "先跑 copher quest -approve 批准：\n")
		for _, c := range res.Unapproved {
			fmt.Fprintf(os.Stderr, "  %s\n", c)
		}
	}
	fmt.Fprintf(os.Stderr, "会话：%s\n", res.SessionID)
}

func prune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	jsonMode := fs.Bool("json", false, "print the report as JSON")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	a, err := app.New(cfg, logger(*logLevel))
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	r, err := a.Prune(ctx)
	if err != nil {
		return err
	}
	if *jsonMode {
		data, _ := json.Marshal(r)
		fmt.Println(string(data))
		return nil
	}
	if r.Disabled {
		fmt.Println("retention is switched off (retention.enabled = false): nothing removed")
		return nil
	}
	fmt.Printf("events pruned:   %d\nsessions deleted: %d\nrefs removed:    %d\nblobs removed:   %d files, %d bytes\nin %s\n",
		r.Events, r.Sessions, r.Refs, r.BlobFiles, r.BlobBytes, r.Elapsed.Round(time.Millisecond))
	return nil
}

func askForm(in *bufio.Reader, f *core.Form) map[string]any {
	answers := map[string]any{}
	if f.Title != "" {
		fmt.Fprintf(os.Stderr, "\n[question] %s\n", f.Title)
	}
	for _, q := range f.Questions {
		fmt.Fprintf(os.Stderr, "\n%s\n%s\n", q.Header, q.Prompt)
		for i, o := range q.Options {
			fmt.Fprintf(os.Stderr, "  %d) %s", i+1, o.Label)
			if o.Description != "" {
				fmt.Fprintf(os.Stderr, " - %s", o.Description)
			}
			fmt.Fprintln(os.Stderr)
		}
		fmt.Fprint(os.Stderr, "> ")
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(q.Options) == 0 {
			if q.Multiple {
				parts := strings.Split(line, ",")
				for i := range parts {
					parts[i] = strings.TrimSpace(parts[i])
				}
				answers[q.ID] = parts
			} else {
				answers[q.ID] = line
			}
			continue
		}
		var values []string
		for _, token := range strings.Split(line, ",") {
			token = strings.TrimSpace(token)
			idx := -1
			fmt.Sscanf(token, "%d", &idx)
			if idx >= 1 && idx <= len(q.Options) {
				o := q.Options[idx-1]
				if o.Value != "" {
					values = append(values, o.Value)
				} else {
					values = append(values, o.Label)
				}
			} else {
				for _, o := range q.Options {
					if strings.EqualFold(o.Label, token) || strings.EqualFold(o.Value, token) {
						values = append(values, token)
					}
				}
			}
		}
		if len(values) == 0 {
			continue
		}
		if q.Multiple {
			answers[q.ID] = values
		} else {
			answers[q.ID] = values[0]
		}
	}
	return answers
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	return m
}

func titleFor(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
