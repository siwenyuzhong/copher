//go:build darwin

package secret

import (
	"io"
	"strings"
	"testing"
)

// The key must never reach argv, where any same-user process could read it from the
// process table while the short command runs.
func TestKeychainPutPassesTheKeyOnStdin(t *testing.T) {
	const key = "k3y-that-must-not-be-listed-by-ps"
	var gotArgs []string
	var gotStdin string
	orig := keychainRun
	defer func() { keychainRun = orig }()
	keychainRun = func(stdin *strings.Reader, args ...string) (string, error) {
		gotArgs = args
		if stdin != nil {
			b, _ := io.ReadAll(stdin)
			gotStdin = string(b)
		}
		return "", nil
	}

	if err := keychainPut("copher:master:deadbeef", key); err != nil {
		t.Fatalf("keychainPut: %v", err)
	}
	for _, a := range gotArgs {
		if strings.Contains(a, key) {
			t.Errorf("argv leaks the key: %q", gotArgs)
		}
	}
	if last := gotArgs[len(gotArgs)-1]; last != "-w" {
		t.Errorf("the command should end with a valueless -w, got %q", gotArgs)
	}
	if strings.TrimSpace(gotStdin) != key {
		t.Errorf("the key should arrive on stdin, got %q", gotStdin)
	}
}

// A key with no trailing newline would leave security waiting on the prompt, so the
// writer supplies one.
func TestKeychainPutTerminatesTheStdinLine(t *testing.T) {
	var got string
	orig := keychainRun
	defer func() { keychainRun = orig }()
	keychainRun = func(stdin *strings.Reader, _ ...string) (string, error) {
		b, _ := io.ReadAll(stdin)
		got = string(b)
		return "", nil
	}
	if err := keychainPut("svc", "abc"); err != nil {
		t.Fatal(err)
	}
	if got != "abc\n" {
		t.Errorf("stdin = %q, want %q", got, "abc\n")
	}
}

func TestKeychainOffStillShortCircuits(t *testing.T) {
	t.Setenv("COPHER_KEYCHAIN", "off")
	if err := keychainPut("svc", "value"); err != errUnsupported {
		t.Errorf("got %v, want errUnsupported", err)
	}
}
