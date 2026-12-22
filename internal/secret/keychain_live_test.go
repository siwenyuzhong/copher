//go:build darwin

package secret

import (
	"os"
	"os/exec"
	"testing"
)

// TestLiveKeychainRoundTrip exercises the real /usr/bin/security path — including
// the private pty the put uses — against the login keychain. It is skipped unless
// COPHER_LIVE_KEYCHAIN=1 so the normal suite never touches a real keychain, and it
// removes the item it creates. Run it from a logged-in session, not a detached pty
// (which has no keychain access and would only prove the file fallback).
func TestLiveKeychainRoundTrip(t *testing.T) {
	if os.Getenv("COPHER_LIVE_KEYCHAIN") != "1" {
		t.Skip("set COPHER_LIVE_KEYCHAIN=1 to exercise the real keychain")
	}
	os.Unsetenv("COPHER_KEYCHAIN")
	dir := t.TempDir()
	s := New(dir, nil)
	svc := s.service()
	t.Cleanup(func() {
		if out, err := exec.Command("/usr/bin/security", "delete-generic-password",
			"-a", "copher", "-s", svc).CombinedOutput(); err != nil {
			t.Logf("cleanup of %s: %v: %s", svc, err, out)
		}
	})

	sealed, err := s.Seal("live-probe-value")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	// A fresh store reads the keychain first, so a successful open here means the
	// key the put stored is the key the get reads back.
	got, err := New(dir, nil).Open(sealed)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got != "live-probe-value" {
		t.Fatalf("round trip = %q", got)
	}
	if out, err := exec.Command("/usr/bin/security", "find-generic-password",
		"-a", "copher", "-s", svc, "-w").CombinedOutput(); err != nil {
		t.Fatalf("the put did not land in the keychain (file fallback only): %v: %s", err, out)
	}
	t.Logf("keychain round trip ok for %s", svc)
}
