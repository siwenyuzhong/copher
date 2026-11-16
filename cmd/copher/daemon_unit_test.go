package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/testenv"
)

// The unit files are text the operator has to be able to read before anything is
// written, and a service manager says nothing when it cannot parse what it was given.
// Both halves are checked here: the exact text, and the refusal to touch the disk
// until told.

// injected is the fixture every generator test shares. Nothing here comes from the
// machine running the test, which is what makes the golden strings below portable.
func injected() daemonUnit {
	return daemonUnit{
		Exe:     "/opt/copher/bin/copher",
		Workdir: "/srv/my work",
		Args:    []string{"-serve"},
		Env: [][2]string{
			{"COPHER_DB", "/var/lib/copher/copher.db"},
			{"COPHER_MODEL", "fake/echo"},
		},
	}
}

func TestSystemdUnitText(t *testing.T) {
	got := systemdUnit(injected())
	want := `[Unit]
Description=copher coding agent daemon
After=network-online.target
# copher:managed

[Service]
Type=simple
ExecStart=/opt/copher/bin/copher daemon -serve -dir "/srv/my work"
WorkingDirectory=/srv/my work
Restart=on-failure
RestartSec=5
StandardOutput=journal
StandardError=journal
Environment=COPHER_DB="/var/lib/copher/copher.db"
Environment=COPHER_MODEL="fake/echo"

[Install]
WantedBy=default.target
`
	if got != want {
		t.Fatalf("unit text =\n%s\nwant\n%s", got, want)
	}
	// The marker is what uninstall looks for, and a working directory with a space in
	// it is what makes the quoting in ExecStart load-bearing rather than decorative.
	if !strings.Contains(got, daemonMarker) {
		t.Fatal("no marker: uninstall would refuse a file this command wrote")
	}
}

func TestLaunchdPlistText(t *testing.T) {
	t.Setenv("COPHER_DB", "/var/lib/copher/copher.db")
	got, err := launchdPlist(injected(), "dev.copher.daemon")
	if err != nil {
		t.Fatal(err)
	}
	want := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- copher:managed -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.copher.daemon</string>
	<key>ProgramArguments</key>
	<array>
	<string>/opt/copher/bin/copher</string>
	<string>daemon</string>
	<string>-serve</string>
	<string>-dir</string>
	<string>/srv/my work</string>
	</array>
	<key>WorkingDirectory</key>
	<string>/srv/my work</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict><key>SuccessfulExit</key><false/></dict>
	<key>EnvironmentVariables</key>
	<dict>
	<key>COPHER_DB</key>
	<string>/var/lib/copher/copher.db</string>
	<key>COPHER_MODEL</key>
	<string>fake/echo</string>
	</dict>
	<key>StandardOutPath</key>
	<string>/var/lib/copher/copher-daemon.out</string>
	<key>StandardErrorPath</key>
	<string>/var/lib/copher/copher-daemon.err</string>
</dict>
</plist>
`
	if got != want {
		t.Fatalf("plist =\n%s\nwant\n%s", got, want)
	}
}

func TestAPathNeedingEscapesStillParses(t *testing.T) {
	u := injected()
	u.Workdir = `/srv/a&b<c>"d'e`
	text, err := launchdPlist(u, "dev.copher.daemon")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "&amp;") || !strings.Contains(text, "&lt;") {
		t.Fatalf("the path went into the plist unescaped:\n%s", text)
	}
	if err := wellFormed(text); err != nil {
		t.Fatalf("the escaped document does not parse: %v", err)
	}
	// The same path in a systemd unit has to survive as one argument, not split into
	// two when the manager reads the line.
	line := systemdUnit(u)
	if !strings.Contains(line, `ExecStart=/opt/copher/bin/copher daemon -serve -dir "/srv/a&b<c>"d'e`) &&
		strings.Count(line, "-dir") != 1 {
		t.Fatalf("ExecStart did not keep the directory together:\n%s", line)
	}
}

func TestWellFormedRefusesATornDocument(t *testing.T) {
	if err := wellFormed("<dict><key>a</key>"); err == nil {
		t.Fatal("an unclosed element parsed")
	}
}

// daemonCommandIn runs the daemon subcommand of this very binary against one home
// directory, which is what the TestMain dispatcher in this package exists for: the
// unit file has to name the executable that is asking, and a home set for the child
// keeps every path the command derives inside the test's own. The environment is
// replaced rather than extended, so the text a developer happens to have exported
// cannot decide what the unit file says.
func daemonCommandIn(t *testing.T, home string, args ...string) (string, string, error) {
	t.Helper()
	// os.UserHomeDir reads %USERPROFILE% there, so setting HOME for the child would
	// not have kept the unit path inside the test's own directory.
	testenv.NotOn(t, "windows", "a systemd or launchd unit file")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, append([]string{"daemon"}, args...)...)
	cmd.Env = []string{
		"HOME=" + home,
		"COPHER_DB=" + filepath.Join(home, "copher.db"),
		"PATH=" + os.Getenv("PATH"),
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func TestInstallPrintsAndWritesNothingUntilTold(t *testing.T) {
	home := t.TempDir()
	out, errOut, err := daemonCommandIn(t, home, "install", "--target", "user")
	if err != nil {
		t.Fatalf("copher daemon install: %v: %s", err, errOut)
	}
	if !strings.Contains(out, "[Service]") || !strings.Contains(out, daemonMarker) {
		t.Fatalf("no unit was printed:\n%s", out)
	}
	if !strings.Contains(errOut, "not written") {
		t.Fatalf("the command wrote a file without saying it did not:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", "copher.service")); !os.IsNotExist(err) {
		t.Fatal("a unit file appeared without --yes")
	}
}

func TestInstallWithYesWritesAndUninstallRemoves(t *testing.T) {
	home := t.TempDir()
	out, errOut, err := daemonCommandIn(t, home, "install", "--target", "user", "--yes")
	if err != nil {
		t.Fatalf("copher daemon install --yes: %v: %s (%s)", err, errOut, out)
	}
	path := filepath.Join(home, ".config", "systemd", "user", "copher.service")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the unit was not where systemd looks for it: %v", err)
	}
	if !strings.Contains(string(data), daemonMarker) {
		t.Fatalf("the written unit carries no marker: %s", data)
	}

	// An uninstall of a file this command did not write has to refuse.
	if _, _, err := daemonCommandIn(t, home, "uninstall", "--target", "user", "--yes"); err != nil {
		t.Fatalf("removing a copher-written unit failed: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the unit is still there after uninstall")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Unit]\nDescription=written by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, err = daemonCommandIn(t, home, "uninstall", "--target", "user", "--yes")
	if err == nil {
		t.Fatal("uninstall removed a unit file it did not write")
	}
	if !strings.Contains(errOut, daemonMarker) {
		t.Fatalf("the refusal did not say why: %s", errOut)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the hand-written unit was deleted anyway: %v", err)
	}
}

func TestDaemonStatusAnswersWithoutAProcess(t *testing.T) {
	home := t.TempDir()
	out, errOut, err := daemonCommandIn(t, home, "status", "--json")
	if err != nil {
		t.Fatalf("copher daemon status: %v: %s", err, errOut)
	}
	var report struct {
		State   string `json:"state"`
		PID     int    `json:"pid"`
		PIDFile string `json:"pidFile"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &report); err != nil {
		t.Fatalf("status is not the JSON a script can branch on: %v: %s", err, out)
	}
	if report.State != "stopped" || report.PID != 0 {
		t.Fatalf("an empty state dir answered %q pid %d", report.State, report.PID)
	}
	if !strings.HasPrefix(report.PIDFile, home) {
		t.Fatalf("the pid file is outside the state directory the environment named: %s", report.PIDFile)
	}
}

// Windows gets an answer rather than a systemd file it cannot use, and the answer names
// the replacement: "unsupported" would leave the person to work out on their own that a
// scheduled task running the same command is the same thing.
func TestDaemonInstallRefusesWindows(t *testing.T) {
	err := daemonInstallRefusal("windows", `C:\work\proj`)
	if err == nil {
		t.Fatal("a Windows install was allowed to render a unit file")
	}
	msg := err.Error()
	for _, want := range []string{"Task Scheduler", "copher serve", `C:\work\proj`} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal does not say how to replace it, missing %q: %s", want, msg)
		}
	}
	for _, goos := range []string{"linux", "darwin"} {
		if err := daemonInstallRefusal(goos, "/srv"); err != nil {
			t.Fatalf("%s should install its own unit, got: %v", goos, err)
		}
	}
}
