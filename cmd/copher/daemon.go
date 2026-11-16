package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"copher/internal/app"
	"copher/internal/job"
	"copher/internal/version"
)

// The daemon is the schedule's home: a resident process that fires stored prompts
// without a terminal attached, and without the TUI that would otherwise be the only
// way to keep the server up long enough. `copher serve` keeps a schedule too, but it
// is reachable and meant to be opened by a client; a daemon is nobody's server unless
// --serve says so.

// daemonMarker names the files this command wrote, so uninstall can tell its own
// unit from a hand-written one and refuse to delete the latter.
const daemonMarker = "copher:managed"

func daemonPIDPath() string { return filepath.Join(app.StateDir(), "copher-daemon.pid") }

// runningDaemon reports the pid of a live daemon that wrote its own pid file, or 0
// when there is no such thing. A stale file is not a running daemon: a machine that
// rebooted over it would otherwise never start again.
func runningDaemon() int {
	data, err := os.ReadFile(daemonPIDPath())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	// The same probe the scheduler's lease sweep uses on the pid inside a job's
	// claim: is the process that wrote this still here.
	if !job.ProcessAlive(pid) {
		return 0
	}
	return pid
}

func daemon(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "status":
			return daemonStatus(args[1:])
		case "install":
			return daemonInstall(args[1:])
		case "uninstall":
			return daemonUninstall(args[1:])
		}
	}
	return daemonRun(args)
}

func daemonRun(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	addr := fs.String("addr", "", "listen address, with --serve")
	token := fs.String("token", "", "API bearer token, with --serve")
	serveIt := fs.Bool("serve", false, "also answer HTTP on the configured address")
	logLevel := fs.String("log-level", "info", "debug|info|warn|error")
	force := fs.Bool("force", false, "start even if a pid file says a daemon is already running")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if pid := runningDaemon(); pid != 0 && !*force {
		return fmt.Errorf("a copher daemon is already running (pid %d, %s); stop it first or pass --force", pid, daemonPIDPath())
	}
	cfg, err := loadConfig(*dir, *addr, *token, *db, *logLevel)
	if err != nil {
		return err
	}
	// The daemon has no screen to spoil, but it also has no terminal to read a log in
	// after the fact, so the log goes to the file beside the database like the TUI's.
	log, closeLog := screenSafeLogger(*logLevel)
	defer closeLog()

	a, err := app.New(cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	pidPath := daemonPIDPath()
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		return err
	}
	defer os.Remove(pidPath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Both of these are the server's housekeeping rather than one request's work: the
	// schedule fires whatever is due and retention drops what the policy says is old.
	a.StartJobs(ctx)
	a.StartRetention(ctx)
	// A private working tree left by a process that died holding one is the same kind
	// of tidy-up.
	a.SweepWorktrees()

	var (
		srv   *http.Server
		ln    net.Listener
		errCh = make(chan error, 1)
	)
	if *serveIt {
		l, err := net.Listen("tcp", cfg.Server.Addr)
		if err != nil {
			return err
		}
		ln = l
		srv = &http.Server{
			Handler:           a.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			err := srv.Serve(ln)
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			errCh <- err
		}()
	}

	// stdout is the service manager's log pipe under systemd or launchd, so one line
	// naming what this process decided is worth more than silence.
	fmt.Printf("copher %s daemon started (pid %d, project %s, db %s", version.Version, os.Getpid(), cfg.Project, app.DBPath())
	if *serveIt {
		fmt.Printf(", listening on http://%s", ln.Addr())
	}
	fmt.Println(")")
	log.Info("daemon started", "pid", os.Getpid(), "dir", cfg.Workdir, "db", app.DBPath(), "serve", *serveIt)

	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			return err
		}
	}
	if srv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}
	// Closing the app stops the schedule and waits for the firings it started, which
	// is what hands an interrupted run's claim back instead of leaving the job locked
	// for the length of its lease.
	log.Info("daemon stopping")
	return nil
}

func daemonStatus(args []string) error {
	fs := flag.NewFlagSet("daemon status", flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pid := runningDaemon()
	state := "stopped"
	if pid != 0 {
		state = "running"
	}
	if *jsonMode {
		fmt.Printf("{\"state\":%q,\"pid\":%d,\"pidFile\":%q}\n", state, pid, daemonPIDPath())
		return nil
	}
	fmt.Printf("copher daemon: %s\n", state)
	if pid != 0 {
		fmt.Printf("  pid     %d\n", pid)
	}
	fmt.Printf("  pid file %s\n", daemonPIDPath())
	fmt.Printf("  log      %s\n", filepath.Join(app.StateDir(), "copher.log"))
	if pid == 0 {
		fmt.Println("  start with: copher daemon")
	}
	return nil
}
