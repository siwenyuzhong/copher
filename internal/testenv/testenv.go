// Package testenv gives a test that cannot run here a way to say what it leaves
// unproven, and gives the suite a way to refuse that.
//
// A skip is a coverage hole with a green check next to it. `go test ./...` prints
// nothing about it, so the subsystem it hides — the seatbelt sandbox, the plugin host,
// the ripgrep path — can stay unexercised for as long as nobody looks at `-v` output.
// Running the suite with COPHER_REQUIRE_TESTED=1 turns every such skip into a failure:
// a machine that is meant to be complete then has to prove it, and a machine that
// deliberately lacks a dependency still runs green.
package testenv

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// required is what the run promises to have tested. Only a skip that this host could
// have satisfied counts against it; a Windows path on macOS is not a missing
// dependency, it is a different operating system.
func strict() bool {
	v := strings.TrimSpace(os.Getenv("COPHER_REQUIRE_TESTED"))
	return v != "" && v != "0" && !strings.EqualFold(v, "false")
}

// Binary returns the path to an executable the test needs. When it is missing, the
// capability it provides is reported as untested rather than quietly dropped.
func Binary(t *testing.T, name, provides string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err == nil {
		return path
	}
	Skip(t, name+" is not installed", provides)
	return ""
}

// Skip stops this test and names the capability the run therefore did not check.
func Skip(t *testing.T, reason, provides string) {
	t.Helper()
	if strict() {
		t.Fatalf("%s: %s — %s went untested and COPHER_REQUIRE_TESTED forbids that", t.Name(), reason, provides)
	}
	t.Skipf("%s: %s — %s untested in this run", t.Name(), reason, provides)
}

// OnlyOn skips unless this is the operating system the test was written for. It is not
// a coverage debt: no install turns a macOS box into Windows, so a strict run accepts
// it too.
func OnlyOn(t *testing.T, goos string, what string) {
	t.Helper()
	if runtime.GOOS == goos {
		return
	}
	t.Skipf("%s is only exercised on %s (this is %s)", what, goos, runtime.GOOS)
}

// NotOn skips the platforms where the thing under test does not exist, and says what
// therefore went unchecked.
func NotOn(t *testing.T, goos string, what string) {
	t.Helper()
	if runtime.GOOS != goos {
		return
	}
	t.Skipf("%s does not exist on %s", what, goos)
}
