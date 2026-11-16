package shell

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The socket name is the thing that used to break every remote command on a Mac: ssh's
// own `%C` digest is forty characters, the per-user cache directory is another forty-odd,
// and ssh adds a random suffix when it binds — a hundred and nine bytes against a kernel
// that allows a hundred and four. The failure came out as `unix_listener: path … too long
// for Unix domain socket` with exit 255, which reads like a server refusing a key.
func TestDefaultSocketPathStaysInsideTheBudget(t *testing.T) {
	o := RemoteOptions{Address: "203.0.113.7", User: "root", Port: 22}
	got := o.controlPath()
	if got == "" {
		t.Skip("neither the cache directory nor /tmp would take a socket here")
	}
	if n := len(got); n > socketBudget() {
		t.Fatalf("socket path is %d bytes, over the %d-byte budget: %s", n, socketBudget(), got)
	}
	if strings.ContainsAny(got, "%") {
		t.Errorf("the built-in name should be concrete, not a template: %s", got)
	}
	base := filepath.Base(got)
	if len(base) > 16 {
		t.Errorf("the socket's own name should be short, got %q (%d bytes)", base, len(base))
	}
	if !strings.HasPrefix(base, "m-") {
		t.Errorf("the socket name should say what it is: %q", base)
	}

	// One socket per connection: ssh will not share a name between two destinations, and
	// a digest that hid the port would let two services on one host claim each other.
	other := RemoteOptions{Address: "203.0.113.7", User: "root", Port: 2222}
	if o.controlPath() == other.controlPath() {
		t.Fatal("different ports must not share a control socket")
	}
	sameUser := RemoteOptions{Address: "203.0.113.8", User: "root", Port: 22}
	if o.controlPath() == sameUser.controlPath() {
		t.Fatal("different hosts must not share a control socket")
	}
	if got := o.controlPath(); got != o.controlPath() {
		t.Fatalf("the name must be stable across calls, otherwise nothing is ever reused: %s vs %s", got, o.controlPath())
	}
}

// A configured location is honoured, and what makes it worth configuring is ssh's own
// tokens: they are how one line in a configuration covers every host. The person's text
// is therefore passed through untouched — substituting our own digest here would fold
// every host onto one socket, which is the failure ssh's manual warns about.
func TestConfiguredSocketKeepsItsTokens(t *testing.T) {
	o := RemoteOptions{Address: "203.0.113.7", User: "root", Port: 22, ControlPath: "/tmp/ctl-%C"}
	if got := o.controlPath(); got != "/tmp/ctl-%C" {
		t.Fatalf("configured path = %q, want it passed through", got)
	}

	// A `~` names a home directory and ssh does not read a configuration the way a shell
	// does, so it has to become a path before it goes on the command line.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory to expand into")
	}
	o.ControlPath = "~/sockets/ctl-%h"
	got := o.controlPath()
	if strings.HasPrefix(got, "~") {
		t.Fatalf("`~` should have been expanded: %s", got)
	}
	if !strings.HasPrefix(got, filepath.Join(home, "sockets")) {
		t.Errorf("expanded path should sit in the home directory, got %s", got)
	}

	// A value with no token in it names one file for every machine, so the
	// per-destination digest is appended rather than leaving it to whoever connected last.
	o.ControlPath = "/tmp/copher-ctl"
	first := o.controlPath()
	if first == "/tmp/copher-ctl" {
		t.Fatal("a tokenless path needs the per-destination suffix or two hosts share one socket")
	}
	if !strings.HasPrefix(first, "/tmp/copher-ctl-m-") {
		t.Errorf("the suffix should be the short digest, got %s", first)
	}
	if len(expandSocketTokens(first, o, "m-0123456789ab")) > socketBudget() {
		t.Errorf("the filled-in name is over budget: %s", first)
	}
	other := RemoteOptions{Address: "203.0.113.9", User: "root", Port: 22, ControlPath: "/tmp/copher-ctl"}
	if other.controlPath() == first {
		t.Fatal("a tokenless configured path still has to differ per destination")
	}
}

// A preference is allowed to be wrong and is not allowed to break the connection: a name
// that will not fit, or a directory that cannot be made, is replaced by the built-in one
// rather than becoming an exit 255 nobody can explain.
func TestUnusableConfiguredSocketFallsBack(t *testing.T) {
	o := RemoteOptions{Address: "203.0.113.7", User: "root", Port: 22}
	built := o.controlPath()
	if built == "" {
		t.Skip("there is no built-in socket here to fall back to")
	}

	o.ControlPath = "/tmp/" + strings.Repeat("d", 300)
	got := o.controlPath()
	if got == o.ControlPath {
		t.Fatalf("a name over the socket budget should be replaced, not handed to ssh: %s", got)
	}
	if len(got) > socketBudget() {
		t.Fatalf("whatever is used instead has to fit: %s", got)
	}

	// A path whose parent is a regular file: MkdirAll cannot create anything under it,
	// and ssh does not create the directory of a ControlPath at all.
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.ControlPath = filepath.Join(blocker, "ctl-%C")
	if got := o.controlPath(); got != built {
		t.Fatalf("a socket directory that cannot be made should fall back, got %s", got)
	}
}

// A master connection that was killed rather than closed leaves its socket file behind,
// and ssh refuses to bind over a name that already exists. Without this, one crash would
// be the last time a machine could be reached until somebody found the file by hand.
func TestReapDeadSocket(t *testing.T) {
	const stale = 2 * time.Hour
	dir := t.TempDir()

	// A stale socket with nobody listening: removed, so ssh can bind again. This is what
	// a killed master leaves behind, so the listener is closed without unlinking.
	dead := filepath.Join(dir, "dead")
	raw, err := net.Listen("unix", dead)
	if err != nil {
		t.Fatal(err)
	}
	ln := raw.(*net.UnixListener)
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(dead, now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	reapDeadSocket(dead)
	if _, err := os.Lstat(dead); !os.IsNotExist(err) {
		t.Fatalf("a dead socket older than the grace period should be gone, Lstat said %v", err)
	}

	// A live master: left alone, because the reuse is the point.
	alive := filepath.Join(dir, "alive")
	live, err := net.Listen("unix", alive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	if err := os.Chtimes(alive, now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	reapDeadSocket(alive)
	if _, err := os.Lstat(alive); err != nil {
		t.Fatalf("a socket something is listening on must survive: %v", err)
	}

	// A master being started this second is the same shape from here — a socket file with
	// no listener yet — so the grace period is what keeps this from deleting a live
	// connection out from under the command that is opening it.
	young := filepath.Join(dir, "young")
	youngRaw, err := net.Listen("unix", young)
	if err != nil {
		t.Fatal(err)
	}
	youngLn := youngRaw.(*net.UnixListener)
	youngLn.SetUnlinkOnClose(false)
	if err := youngLn.Close(); err != nil {
		t.Fatal(err)
	}
	reapDeadSocket(young)
	if _, err := os.Lstat(young); err != nil {
		t.Fatalf("a socket younger than the grace period must survive: %v", err)
	}

	// Not a socket at all: nothing here is ours to delete.
	plain := filepath.Join(dir, "regular")
	if err := os.WriteFile(plain, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(plain, now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	reapDeadSocket(plain)
	if _, err := os.Lstat(plain); err != nil {
		t.Fatalf("a regular file is not a stale socket: %v", err)
	}

	// An unexpanded template names no file; deleting by its literal text would be a guess
	// about somebody else's directory.
	template := filepath.Join(dir, "ctl-%C")
	if err := os.WriteFile(template, []byte("keep me too"), 0o600); err != nil {
		t.Fatal(err)
	}
	reapDeadSocket(template)
	if _, err := os.Lstat(template); err != nil {
		t.Fatalf("a template must not be reaped: %v", err)
	}
}
