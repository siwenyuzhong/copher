package testenv

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// The value of the strict switch is only in what it catches, so the mechanism gets a
// test of its own: a marked child re-runs this binary with the switch on and must fail.
// The marker is what keeps the check honest inside a strict run itself — without it the
// parent would take the child's branch and fail for the deliberate gap it is testing.
func TestStrictModeTurnsASkipIntoAFailure(t *testing.T) {
	if os.Getenv("COPHER_TESTENV_CHILD") == "1" {
		Skip(t, "deliberately unavailable", "the capability only a strict run demands")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestStrictModeTurnsASkipIntoAFailure", "-test.v")
	cmd.Env = append(os.Environ(), "COPHER_TESTENV_CHILD=1", "COPHER_REQUIRE_TESTED=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a strict run passed although a capability went untested:\n%s", out)
	}
	if !strings.Contains(string(out), "went untested") {
		t.Fatalf("a strict run failed without naming the coverage hole:\n%s", out)
	}
}

func TestASkipIsNotAFailureByDefault(t *testing.T) {
	t.Setenv("COPHER_REQUIRE_TESTED", "")
	if !t.Run("child", func(t *testing.T) {
		Skip(t, "deliberately unavailable", "nothing")
	}) {
		t.Error("an ordinary run records the gap and moves on")
	}
}

func TestPlatformGuardsDoNotDemandAnImpossibleHost(t *testing.T) {
	other := "riscos"
	if runtime.GOOS == other {
		other = "beos"
	}
	OnlyOn(t, other, "the other platform's shell")
	OnlyOn(t, runtime.GOOS, "this platform")
	NotOn(t, other, "a thing that exists everywhere else")
	if t.Failed() {
		t.Error("a platform guard must not fail even where the capability is wanted")
	}
}
