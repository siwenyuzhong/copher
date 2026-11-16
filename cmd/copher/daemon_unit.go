package main

import (
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"copher/internal/app"
)

// Unit files are the bridge to whoever keeps the daemon alive. The generator writes
// the text and, only when told to, the file — a service manager is shared state, and
// a surprising ExecStart in /etc is not something a command should discover it wrote.

// daemonEnvKeys are the environment entries worth carrying into a unit file. The list
// is the ones copher itself reads plus the two that decide where state lives, because
// a service manager starts a process with a different environment than a terminal has
// and a schedule that silently runs against a different database is worse than one
// that fails to start.
//
// COPHER_TOKEN is deliberately absent: a unit file is world-readable on most
// installs, and a bearer token written into it is a published secret. The config
// file's sealed key, or the service manager's own credential mechanism, is where a
// token belongs.
var daemonEnvKeys = []string{"COPHER_DB", "COPHER_MODEL", "COPHER_ADDR", "XDG_DATA_HOME", "XDG_CONFIG_HOME"}

// daemonUnit is everything the text generators need, taken as values rather than read
// from the machine, so a test can compare a whole unit file without knowing where this
// one happens to live.
type daemonUnit struct {
	// Exe is the absolute path of the binary that will be started.
	Exe string
	// Workdir is the directory the daemon is told to serve.
	Workdir string
	// Args are the flags passed after `daemon`.
	Args []string
	// Env is carried through, in the order the list above names it.
	Env [][2]string
}

func (u daemonUnit) execArgs() []string {
	out := append([]string{u.Exe, "daemon"}, u.Args...)
	if u.Workdir != "" {
		out = append(out, "-dir", u.Workdir)
	}
	return out
}

// systemdUnit writes the service text. Restart=on-failure rather than always: a
// daemon that was stopped on purpose is not a failure, and a manager that starts it
// back up turns a stop into a loop.
func systemdUnit(u daemonUnit) string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=copher coding agent daemon\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("# " + daemonMarker + "\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("ExecStart=" + systemdExec(u.execArgs()) + "\n")
	if u.Workdir != "" {
		b.WriteString("WorkingDirectory=" + u.Workdir + "\n")
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5\n")
	// The log file the daemon already writes to is the one place a reader will look;
	// journal duplication is welcome but the file is what survives a rotated terminal.
	b.WriteString("StandardOutput=journal\n")
	b.WriteString("StandardError=journal\n")
	for _, kv := range u.Env {
		b.WriteString("Environment=" + kv[0] + "=" + quoteValue(kv[1]) + "\n")
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

// systemdExec quotes an ExecStart the way systemd's parser reads it: an argument with
// a space in it has to be quoted inside the line, because systemd splits on
// whitespace before it hands anything to exec.
func systemdExec(args []string) string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.ContainsAny(a, " \t\"") {
			out = append(out, quoteValue(a))
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// quoteValue wraps one value in double quotes with the backslash escapes both systemd and a
// shell reader expect.
func quoteValue(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// launchdPlist writes the property list macOS reads out of ~/Library/LaunchAgents.
// Every value goes through xml.EscapeString, because a path with an angle bracket or
// an ampersand in it is legal in a filename and would otherwise write a plist that
// never parses.
func launchdPlist(u daemonUnit, label string) (string, error) {
	// The plist shape launchd expects is a dict of typed values, so the text is built
	// as an element list rather than by making a struct look like one: a wrong key
	// name here means the daemon never starts and says nothing about why.
	var items []string
	add := func(kv ...string) { items = append(items, kv...) }
	add("<key>Label</key>", "<string>"+escapeXML(label)+"</string>")
	add("<key>ProgramArguments</key>", "<array>")
	for _, a := range u.execArgs() {
		add("<string>" + escapeXML(a) + "</string>")
	}
	add("</array>")
	if u.Workdir != "" {
		add("<key>WorkingDirectory</key>", "<string>"+escapeXML(u.Workdir)+"</string>")
	}
	add("<key>RunAtLoad</key>", "<true/>")
	// KeepAlive with SuccessfulExit false restarts a crash but honours a clean exit,
	// which is the same rule Restart=on-failure states for systemd.
	add("<key>KeepAlive</key>", "<dict><key>SuccessfulExit</key><false/></dict>")
	if len(u.Env) > 0 {
		add("<key>EnvironmentVariables</key>", "<dict>")
		for _, kv := range u.Env {
			add("<key>"+escapeXML(kv[0])+"</key>", "<string>"+escapeXML(kv[1])+"</string>")
		}
		add("</dict>")
	}
	add("<key>StandardOutPath</key>", "<string>"+escapeXML(filepath.Join(app.StateDir(), "copher-daemon.out"))+"</string>")
	add("<key>StandardErrorPath</key>", "<string>"+escapeXML(filepath.Join(app.StateDir(), "copher-daemon.err"))+"</string>")

	body := strings.Join(items, "\n\t")
	text := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- ` + daemonMarker + ` -->
<plist version="1.0">
<dict>
	` + body + `
</dict>
</plist>
`
	if err := wellFormed(text); err != nil {
		return "", fmt.Errorf("the generated plist does not parse: %w", err)
	}
	return text, nil
}

// wellFormed reads a document to its end without caring what it says. Writing a unit
// file that the service manager will reject silently is the failure mode worth
// spending a parse on.
func wellFormed(text string) error {
	dec := xml.NewDecoder(strings.NewReader(text))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// escapeXML writes the five predefined entities. A path may contain an ampersand, and
// a plist with a bare one never parses.
func escapeXML(s string) string {
	return strings.NewReplacer(
		"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;",
	).Replace(s)
}

// unitPath is where a target's unit file lives. The two systemd paths are the
// conventional ones rather than something this command can be talked into.
func unitPath(target string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch target {
	case "user":
		return filepath.Join(home, ".config", "systemd", "user", "copher.service"), nil
	case "system":
		return filepath.Join("/etc", "systemd", "system", "copher.service"), nil
	case "launchd":
		return filepath.Join(home, "Library", "LaunchAgents", "dev.copher.daemon.plist"), nil
	}
	return "", fmt.Errorf("unknown unit target %q (user, system, launchd)", target)
}

// daemonUnitInput assembles what the generators need from this machine: where the
// binary is, what directory it was asked to serve, and which of the listed variables
// are actually set.
func daemonUnitInput(dir string, serve bool) (daemonUnit, error) {
	exe, err := os.Executable()
	if err != nil {
		return daemonUnit{}, fmt.Errorf("finding this binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return daemonUnit{}, err
	}
	u := daemonUnit{Exe: exe, Workdir: abs}
	if serve {
		u.Args = append(u.Args, "-serve")
	}
	for _, k := range daemonEnvKeys {
		if v := os.Getenv(k); v != "" {
			u.Env = append(u.Env, [2]string{k, v})
		}
	}
	// A database path that only came from the default rather than from the
	// environment still has to be pinned: a service manager's HOME may not be the
	// user's, and the state directory follows it.
	if _, ok := lookupEnvPair(u.Env, "COPHER_DB"); !ok {
		u.Env = append(u.Env, [2]string{"COPHER_DB", app.DBPath()})
		sortEnvPairs(u.Env)
	}
	return u, nil
}

func lookupEnvPair(pairs [][2]string, key string) (string, bool) {
	for _, p := range pairs {
		if p[0] == key {
			return p[1], true
		}
	}
	return "", false
}

func sortEnvPairs(pairs [][2]string) {
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
}

func renderUnit(target string, u daemonUnit) (string, error) {
	switch target {
	case "user", "system":
		return systemdUnit(u), nil
	case "launchd":
		return launchdPlist(u, "dev.copher.daemon")
	}
	return "", fmt.Errorf("unknown unit target %q (user, system, launchd)", target)
}

// daemonInstallRefusal is the platform decision that no file can fix: what this command
// generates is a systemd unit or a launchd plist, and Windows reads neither. The
// replacement is one the person registers by hand, so the answer has to name it rather
// than just say unsupported. It takes the platform as an argument because the rule is
// worth testing on a machine that is not Windows.
func daemonInstallRefusal(goos, dir string) error {
	if goos != "windows" {
		return nil
	}
	return fmt.Errorf("daemon install writes a systemd unit or a launchd plist, and Windows reads neither, "+
		"so there is nothing to install here. Register the same thing yourself: in Task Scheduler create a task "+
		"that runs at sign-in with the action `copher serve -dir %s`, and pass it any flags you would pass to "+
		"copher serve on another platform", dir)
}

func daemonInstall(args []string) error {
	fs := flag.NewFlagSet("daemon install", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory the daemon serves")
	target := fs.String("target", "", "user, system or launchd (default: this platform's own)")
	serveIt := fs.Bool("serve", false, "have the unit start the daemon with HTTP enabled")
	printOnly := fs.Bool("print-only", false, "print the unit file and write nothing")
	yes := fs.Bool("yes", false, "write the file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Before anything is rendered: a Windows user who asks for a unit file is about to
	// be handed a systemd document, which is worse than no answer at all.
	if err := daemonInstallRefusal(runtime.GOOS, *dir); err != nil {
		return err
	}
	name := *target
	if name == "" {
		if runtime.GOOS == "darwin" {
			name = "launchd"
		} else {
			name = "user"
		}
	}
	u, err := daemonUnitInput(*dir, *serveIt)
	if err != nil {
		return err
	}
	text, err := renderUnit(name, u)
	if err != nil {
		return err
	}
	path, err := unitPath(name)
	if err != nil {
		return err
	}
	fmt.Print(text)
	if *printOnly || !*yes {
		fmt.Fprintf(os.Stderr, "\nnot written: rerun with --yes to create %s\n", path)
		fmt.Fprint(os.Stderr, installHint(name)+"\n")
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nwrote %s\n%s\n", path, installHint(name))
	return nil
}

func installHint(name string) string {
	switch name {
	case "user":
		return "then run: systemctl --user daemon-reload && systemctl --user enable --now copher.service"
	case "system":
		return "then run (as root): systemctl daemon-reload && systemctl enable --now copher.service"
	case "launchd":
		return "then run: launchctl load ~/Library/LaunchAgents/dev.copher.daemon.plist"
	}
	return ""
}

func daemonUninstall(args []string) error {
	fs := flag.NewFlagSet("daemon uninstall", flag.ContinueOnError)
	target := fs.String("target", "", "user, system or launchd (default: this platform's own)")
	yes := fs.Bool("yes", false, "remove the file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name := *target
	if name == "" {
		if runtime.GOOS == "darwin" {
			name = "launchd"
		} else {
			name = "user"
		}
	}
	path, err := unitPath(name)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Printf("%s is not there\n", path)
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.Contains(string(data), daemonMarker) {
		// A unit file this command did not write may say something the operator needs,
		// and deleting it on a guess is not how that gets back.
		return fmt.Errorf("%s carries no %s marker, so copher did not write it: leaving it alone", path, daemonMarker)
	}
	if !*yes {
		fmt.Printf("would remove %s\nrerun with --yes\n%s\n", path, uninstallHint(name))
		return nil
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Printf("removed %s\n%s\n", path, uninstallHint(name))
	return nil
}

func uninstallHint(name string) string {
	switch name {
	case "user":
		return "then run: systemctl --user disable --now copher.service && systemctl --user daemon-reload"
	case "system":
		return "then run (as root): systemctl disable --now copher.service && systemctl daemon-reload"
	case "launchd":
		return "then run: launchctl unload ~/Library/LaunchAgents/dev.copher.daemon.plist"
	}
	return ""
}
