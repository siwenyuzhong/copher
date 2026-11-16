//go:build darwin

package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// securityPath is the macOS command-line interface to the login keychain. It is
// spelled as an absolute path on purpose: a binary found on PATH could be anything.
const securityPath = "/usr/bin/security"

// errNoKeychain answers "the keychain is there but this process cannot use it right
// now" — a locked keychain, no login session, or a headless run. The caller falls
// back to the key file and says so once.
var errNoKeychain = errors.New("secret: the keychain is not available to this process")

// keychainOff is the escape hatch for a machine where asking the keychain is wrong:
// a CI box with no login keychain, or a test run that must not leave items behind.
// The switch is an environment variable rather than a config entry because it has to
// be readable before the configuration that would carry it has been unlocked.
func keychainOff() bool { return os.Getenv("COPHER_KEYCHAIN") == "off" }

func keychainGet(service string) (string, bool, error) {
	if keychainOff() {
		return "", false, errUnsupported
	}
	out, err := run("find-generic-password", "-a", "copher", "-s", service, "-w")
	switch {
	case err == nil:
		return strings.TrimSpace(out), true, nil
	case isMissingItem(out):
		// Not having an item yet is not a failure to report: the key file is the
		// answer and keychainPut will offer the keychain next time.
		return "", false, nil
	case errors.Is(err, fs.ErrNotExist):
		return "", false, errNoKeychain
	default:
		return "", false, fmt.Errorf("%w: %s", errNoKeychain, oneLine(out+" "+err.Error()))
	}
}

// keychainPut stores the key. -U replaces an existing item rather than failing,
// because an item left by an older install is not a reason to keep using a file.
//
// The value is not passed as an argument: argv of a running process is readable by
// any process of the same user (and by anyone running as root), so a key handed to
// `security -w <key>` is on display for the lifetime of that short command. With a
// trailing -w and no value, security reads the password from stdin instead.
// keychainRun is the seam the tests replace to watch what reaches the security
// command without touching a real keychain.
var keychainRun = runWithStdin

func keychainPut(service, value string) error {
	if keychainOff() {
		return errUnsupported
	}
	args := []string{"add-generic-password", "-U", "-a", "copher", "-s", service, "-w"}
	// The command's own output is never carried: on a pty it can hold the
	// echoed key, and an error is logged where the key must not go.
	_, err := keychainRun(strings.NewReader(value+"\n"), args...)
	if err != nil {
		return fmt.Errorf("%w: %v", errNoKeychain, err)
	}
	return nil
}

func run(args ...string) (string, error) {
	return runWithStdin(nil, args...)
}

// runWithStdin executes /usr/bin/security. security writes its password prompts
// to /dev/tty, not to stderr, so with the interface's terminal still attached
// they land on the alt screen and tear the frame — the ghost composer rows.
// The read path therefore runs detached (Setsid): a prompt it cannot show fails
// into errNoKeychain and the key file answers instead. The write path gets a
// private pty: security reads the password from stdin but the retype
// confirmation from the controlling terminal, so both are fed on the pty and
// nothing reaches the interface's screen.
func runWithStdin(stdin *strings.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// #nosec G204 -- the program is a fixed absolute path and none of the arguments
	// are shell-interpreted; -w is the flag being looked up or set.
	cmd := exec.CommandContext(ctx, securityPath, args...)
	if stdin == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	value, err := io.ReadAll(stdin)
	if err != nil {
		return "", err
	}
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return "", err
	}
	defer ptmx.Close()
	// Best effort: security turns echo off itself before reading, but the pty
	// must not echo the key into the collected output in the meantime.
	if t, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TIOCGETA); err == nil {
		t.Lflag &^= unix.ECHO
		_ = unix.IoctlSetTermios(int(ptmx.Fd()), unix.TIOCSETA, t)
	}
	var out bytes.Buffer
	buf := make([]byte, 256)
	sentPW, sentRE := false, false
	// Answer each prompt as it arrives rather than writing both values up front:
	// security flushes pending input when it switches to the retype confirmation,
	// so a value buffered ahead of that prompt is discarded and the command waits
	// forever (the context then kills it). The loop ends on EOF when security
	// exits, or when the context kills it for taking too long.
	for {
		s := out.String()
		if !sentPW && strings.Contains(s, "password data for new item") {
			_, _ = ptmx.Write(value)
			sentPW = true
		}
		if !sentRE && strings.Contains(s, "retype password for new item") {
			_, _ = ptmx.Write(value)
			sentRE = true
		}
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	err = cmd.Wait()
	return out.String(), err
}

func isMissingItem(out string) bool {
	return strings.Contains(out, "could not be found") || strings.Contains(out, "specified item")
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
