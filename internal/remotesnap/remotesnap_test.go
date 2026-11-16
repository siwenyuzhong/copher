package remotesnap

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"copher/internal/blob"
)

// A fake machine is enough to test this package, because the package's job is the
// arrangement around a copy rather than the copy: which paths are worth taking, what a
// failure means for the write that asked for it, and whether the bytes that come back are
// the ones that will be put back.
//
// A copy is two questions in order — what is there, then send it — so the fake answers the
// first from `exist` and treats everything else as the copy, which is what `out` is for.
type fake struct {
	code   int
	err    error
	askErr error
	out    []byte
	exist  string
	got    string
	calls  []string
	stdin  []byte
}

func (f *fake) Run(ctx context.Context, command string, stdin io.Reader, stdout io.Writer) (int, error) {
	f.got = command
	f.calls = append(f.calls, command)
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		f.stdin = b
	}
	if strings.HasPrefix(command, "for p in ") {
		if f.askErr != nil {
			return -1, f.askErr
		}
		if stdout != nil && stdout != io.Discard {
			stdout.Write([]byte(f.exist))
		}
		return 0, nil
	}
	if f.err != nil {
		return -1, f.err
	}
	if stdout != nil && stdout != io.Discard {
		stdout.Write(f.out)
	}
	return f.code, nil
}

func TestPathsReadsOnlyWhatIsBounded(t *testing.T) {
	cases := []struct {
		command string
		want    []string
		notes   string
	}{
		// Both halves of a copy are named: the file that will be overwritten is the reason
		// for the copy, and the one being read is the one that fits in it.
		{"cp /etc/hosts /tmp/hosts.bak", []string{"/etc/hosts", "/tmp/hosts.bak"}, ""},
		{"rm -f /var/log/app/server.log", []string{"/var/log/app/server.log"}, ""},
		// A flag's value is the location the program opens, so it counts.
		{"sed -i --backup /tmp/x", []string{"/tmp/x"}, ""},
		// A whole top-level directory is a request for the disk, not for a file.
		{"rm -rf /var", nil, "top-level"},
		// Something a shell is still about to expand is a plan for a path, not one.
		{"rm -rf /var/log/*.log", nil, "no file system path"},
		// A home-relative path belongs to whoever is on the far side, and this package
		// copies by absolute location.
		{"rm -f ~/notes.txt", nil, "home-relative"},
		// Redirections write, so the target of one is a location being changed.
		{"echo hi > /etc/hosts", []string{"/etc/hosts"}, ""},
	}
	for _, c := range cases {
		got, note := Paths(c.command)
		if len(got) != len(c.want) {
			t.Errorf("%q: paths %q, want %q (note %q)", c.command, got, c.want, note)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%q: path %d is %q, want %q", c.command, i, got[i], c.want[i])
			}
		}
		if c.notes != "" && !strings.Contains(note, c.notes) {
			t.Errorf("%q: note %q does not say %q", c.command, note, c.notes)
		}
		if len(got) > 0 && note != "" {
			t.Errorf("%q: a copy that was found still explains itself: %q", c.command, note)
		}
	}
}

// A path that climbs out of the directory it names would be copied as one location and
// unpacked at another, which is the opposite of what an undo copy is for.
func TestPathsRefusesOneThatClimbsOut(t *testing.T) {
	got, note := Paths("cp /etc/hosts /app/../../tmp/evil")
	if len(got) != 1 || got[0] != "/etc/hosts" {
		t.Fatalf("paths %q, want only the one that stays where it says", got)
	}
	// The honest path is still copied, and the row says the copy is not the whole of what
	// the command changes.
	if !strings.Contains(note, "climbs out") {
		t.Fatalf("note %q does not say what was left out", note)
	}
	if _, note := Paths("rm -f /app/../etc/passwd"); !strings.Contains(note, "climbs out") {
		t.Errorf("a climbing path was not refused: %q", note)
	}
}

func TestTakeKeepsWhatTheFarSideSent(t *testing.T) {
	store := blob.New(t.TempDir())
	payload := []byte("the bytes a tar of /etc/hosts would be")
	r := &fake{out: payload, exist: "etc/hosts\n"}
	snap, err := Take(context.Background(), r, store, "prod-web", []string{"/etc/hosts"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Hash == "" || snap.Host != "prod-web" || snap.Bytes != int64(len(payload)) {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	// The command is a tar of the paths relative to the root, so unpacking at the root
	// puts every file back where it was found.
	if !strings.HasPrefix(r.got, "tar -czf - -C / -- ") || !strings.Contains(r.got, "etc/hosts") {
		t.Fatalf("the far side was asked to run %q", r.got)
	}
	back, err := store.Get(snap.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if string(back) != string(payload) {
		t.Fatalf("the copy kept is not the copy sent: %q", back)
	}
}

// A file the command is about to create has nothing to copy, and that is the shape of the
// answer rather than a reason to stop the write: taking the change back is a deletion.
func TestTakeOfANewFileCopiesNothingAndSaysSo(t *testing.T) {
	store := blob.New(t.TempDir())
	r := &fake{out: []byte("x"), exist: "\n"}
	snap, err := Take(context.Background(), r, store, "prod-web", []string{"/srv/app/new.conf"}, 1<<20)
	if err != nil {
		t.Fatalf("a write that creates a file was blocked: %v", err)
	}
	if snap.Hash != "" {
		t.Fatalf("a copy of a file that is not there was made: %+v", snap)
	}
	if len(snap.Absent) != 1 || snap.Absent[0] != "/srv/app/new.conf" {
		t.Fatalf("the absent path is not named: %+v", snap)
	}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "tar ") {
			t.Fatalf("a tar was asked for when nothing existed to copy: %q", c)
		}
	}
}

// A path that exists and a path that does not are both reported, because a partial copy is
// a fact somebody reading the row later needs in front of them.
func TestTakeCopiesWhatIsThere(t *testing.T) {
	store := blob.New(t.TempDir())
	r := &fake{out: []byte("bytes"), exist: "srv/app/state.json\n"}
	snap, err := Take(context.Background(), r, store, "h", []string{"/srv/app/state.json", "/srv/app/new.log"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Hash == "" || len(snap.Paths) != 1 || snap.Paths[0] != "/srv/app/state.json" {
		t.Fatalf("the copy is not described: %+v", snap)
	}
	if len(snap.Absent) != 1 || snap.Absent[0] != "/srv/app/new.log" {
		t.Fatalf("the missing half is not named: %+v", snap)
	}
	if !strings.Contains(r.got, "srv/app/state.json") || strings.Contains(r.got, "new.log") {
		t.Fatalf("the tar was asked for the wrong things: %q", r.got)
	}
}

// Only a name this side asked about counts as an answer. A far shell that prints a banner
// or a warning would otherwise be read as a location on the server.
func TestTakeIgnoresWhatTheFarSidePrintsBesideTheQuestion(t *testing.T) {
	store := blob.New(t.TempDir())
	r := &fake{out: []byte("x"), exist: "Welcome to prod-web\netc/hosts\n"}
	snap, err := Take(context.Background(), r, store, "h", []string{"/etc/hosts"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Paths) != 1 || snap.Paths[0] != "/etc/hosts" {
		t.Fatalf("a banner was read as a path: %+v", snap)
	}
}

// The handle is the hash of the bytes, so a store that had been tampered with is caught
// where it is read rather than after the damaged copy has been unpacked on a server.
func TestTakeNamesTheCopyByItsOwnBytes(t *testing.T) {
	store := blob.New(t.TempDir())
	payload := []byte("same bytes")
	snap, err := Take(context.Background(), &fake{out: payload, exist: "srv/app/state.json\n"}, store, "h", []string{"/srv/app/state.json"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := Hash(payload); got != snap.Hash {
		t.Fatalf("the handle %s is not the hash %s of what was copied", snap.Hash, got)
	}
}

// Every failure means the write does not happen. This is the arrangement the whole
// package exists to hold: nobody is allowed to be told a change can be taken back when
// nothing was saved to take it back with.
func TestTakeFailuresAreFailures(t *testing.T) {
	store := blob.New(t.TempDir())
	ctx := context.Background()
	paths := []string{"/etc/hosts"}
	cases := []struct {
		name string
		r    *fake
		max  int64
		want string
	}{
		{"the question could not be asked", &fake{askErr: errors.New("ssh: connection refused")}, 1 << 20, "could not be asked"},
		{"the copy could not be sent", &fake{exist: "etc/hosts\n", err: errors.New("connection reset")}, 1 << 20, "could not be taken"},
		{"tar itself failed", &fake{exist: "etc/hosts\n", code: 2, out: []byte("x")}, 1 << 20, "exit 2"},
		{"nothing arrived", &fake{exist: "etc/hosts\n", out: nil}, 1 << 20, ""},
		{"it was too big", &fake{exist: "etc/hosts\n", out: []byte(strings.Repeat("b", 4096))}, 1024, "larger than"},
	}
	for _, c := range cases {
		_, err := Take(ctx, c.r, store, "prod-web", paths, c.max)
		if err == nil {
			t.Errorf("%s: the copy was accepted", c.name)
			continue
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q does not say %q", c.name, err, c.want)
		}
	}
	// A store that was never wired is the same kind of failure: the write has no way
	// back, and continuing would hide that.
	if _, err := Take(ctx, &fake{out: []byte("x"), exist: "etc/hosts\n"}, nil, "prod-web", paths, 1<<20); err == nil {
		t.Error("a copy with nowhere to be kept was taken anyway")
	}
}

// Restore sends the kept bytes back and trusts the far side's status, not its silence.
func TestRestorePutsTheBytesBack(t *testing.T) {
	store := blob.New(t.TempDir())
	payload := []byte("a copy of something")
	hash, _, err := store.Put(payload)
	if err != nil {
		t.Fatal(err)
	}
	r := &fake{}
	if err := Restore(context.Background(), r, store, "prod-web", hash); err != nil {
		t.Fatal(err)
	}
	if r.got != "tar -xzpf - -C /" {
		t.Fatalf("the far side was asked to run %q", r.got)
	}
	if string(r.stdin) != string(payload) {
		t.Fatalf("the bytes sent back are not the bytes kept: %q", r.stdin)
	}
	if err := Restore(context.Background(), &fake{code: 1}, store, "prod-web", hash); err == nil {
		t.Error("a far side that refused the restore was reported as having done it")
	}
	// The handle arrived from a request. Bytes that do not hash to it are not that copy,
	// and they must not be unpacked on a server.
	if err := Restore(context.Background(), r, store, "prod-web", Hash([]byte("something else"))); err == nil {
		t.Error("a handle nobody kept was restored anyway")
	}
}
