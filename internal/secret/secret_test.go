package secret

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newTestStore roots a store in a fresh directory with the keychain out of the way:
// these tests are about the sealing, and on macOS the keychain path would otherwise
// leave an item behind in the login keychain of whoever runs them.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("COPHER_KEYCHAIN", "off")
	return New(filepath.Join(t.TempDir(), "state"), slog.New(slog.NewTextHandler(&syncBuf{}, nil)))
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncBuf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func TestSealOpenRoundTrip(t *testing.T) {
	s := newTestStore(t)
	const key = "sk-test-abcdef-0123456789"
	sealed, err := s.Seal(key)
	if err != nil {
		t.Fatal(err)
	}
	if !Sealed(sealed) {
		t.Fatalf("a sealed value must say so, got %q", sealed)
	}
	if strings.Contains(sealed, "sk-test") {
		t.Fatalf("the ciphertext still holds the key: %q", sealed)
	}
	got, err := s.Open(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if got != key {
		t.Fatalf("want %q back, got %q", key, got)
	}
}

func TestSealUsesAFreshNonceEachTime(t *testing.T) {
	s := newTestStore(t)
	a, err := s.Seal("same")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Seal("same")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two sealings of one value came out identical: the nonce is reused")
	}
	for _, v := range []string{a, b} {
		if got, err := s.Open(v); err != nil || got != "same" {
			t.Fatalf("open(%q) = %q, %v", v, got, err)
		}
	}
}

func TestOpenLeavesUnsealedValuesAlone(t *testing.T) {
	s := newTestStore(t)
	for _, v := range []string{"", "sk-plain", "{env:OPENAI_API_KEY}", "secret:v2:somethingnewer"} {
		got, err := s.Open(v)
		if err != nil || got != v {
			t.Fatalf("Open(%q) = %q, %v — want it passed through", v, got, err)
		}
	}
	if _, err := s.Seal(""); err != nil {
		t.Fatalf("sealing nothing must stay nothing: %v", err)
	}
}

func TestOpenRefusesWhatTheKeyCannotUnlock(t *testing.T) {
	s := newTestStore(t)
	sealed, err := s.Seal("a credential")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, Marker))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"a flipped byte":       Marker + base64.StdEncoding.EncodeToString(flip(raw, len(raw)-1)),
		"a truncated body":     Marker + base64.StdEncoding.EncodeToString(raw[:len(raw)/2]),
		"not base64 at all":    Marker + "%%%",
		"shorter than a nonce": Marker + base64.StdEncoding.EncodeToString(raw[:4]),
	}
	for name, v := range cases {
		if _, err := s.Open(v); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("%s: want ErrUnreadable, got %v", name, err)
		}
	}
}

func TestAnotherStoreInSameDirectoryReadsTheSameKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("COPHER_KEYCHAIN", "off")
	first := New(dir, slog.New(slog.NewTextHandler(&syncBuf{}, nil)))
	sealed, err := first.Seal("shared")
	if err != nil {
		t.Fatal(err)
	}
	second := New(dir, slog.New(slog.NewTextHandler(&syncBuf{}, nil)))
	if got, err := second.Open(sealed); err != nil || got != "shared" {
		t.Fatalf("a second store in the same state directory should agree: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "master.key")); err != nil {
		t.Fatalf("the key file is where it should be: %v", err)
	}
}

func TestKeysArePerStateDirectory(t *testing.T) {
	t.Setenv("COPHER_KEYCHAIN", "off")
	log := slog.New(slog.NewTextHandler(&syncBuf{}, nil))
	root := t.TempDir()
	a := New(filepath.Join(root, "one"), log)
	b := New(filepath.Join(root, "two"), log)
	sealed, err := a.Seal("only here")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(sealed); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("another state directory must not unlock this one's value, got %v", err)
	}
}

func TestKeyFileIsReadableOnlyByTheOwner(t *testing.T) {
	t.Setenv("COPHER_KEYCHAIN", "off")
	dir := filepath.Join(t.TempDir(), "state")
	s := New(dir, slog.New(slog.NewTextHandler(&syncBuf{}, nil)))
	if _, err := s.Seal("x"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if p := fi.Mode().Perm(); p != 0o600 {
		t.Fatalf("the key file is mode %o, want 600", p)
	}
	if fi.Mode().IsRegular() == false {
		t.Fatal("the key should be an ordinary file")
	}
}

func TestAKeyFileThatIsNotAKeyIsRefused(t *testing.T) {
	t.Setenv("COPHER_KEYCHAIN", "off")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir, slog.New(slog.NewTextHandler(&syncBuf{}, nil)))
	if _, err := s.Seal("x"); err == nil || !strings.Contains(err.Error(), "usable key") {
		t.Fatalf("want a complaint about the key file, got %v", err)
	}
}

func TestSealIsSafeFromManyGoroutines(t *testing.T) {
	s := newTestStore(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.Seal("concurrent")
			if err != nil {
				t.Error(err)
				return
			}
			if got, err := s.Open(v); err != nil || got != "concurrent" {
				t.Errorf("round trip under contention: %q, %v", got, err)
			}
		}()
	}
	wg.Wait()
}

func flip(b []byte, i int) []byte {
	out := append([]byte{}, b...)
	out[i] ^= 0xFF
	return out
}
