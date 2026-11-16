// Package secret seals the strings a config file should not hold in the clear:
// provider API keys and OAuth tokens.
//
// The design is one AES-256-GCM key per state directory. On macOS the key is asked
// of the login keychain and falls back to a 0600 file when the keychain is
// unavailable; elsewhere it is only ever the file. What that protects is the copy
// that leaves the machine — a backup, a pasted config, a log line — and not an
// attacker who already reads the user's files, because such a reader gets the key
// the same way the program does. Values keep a visible marker so a sealed string
// cannot be mistaken for a key, and anything without the marker is passed through
// untouched: a config written before this package existed keeps working.
package secret

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"copher/internal/core"
)

// Marker is what a sealed value starts with. It is part of the stored bytes, so a
// reader can tell "encrypted, and here is the key to try" from "this is the key".
const Marker = "secret:v1:"

// ErrUnreadable is what Open reports for a sealed value the loaded key cannot
// unlock: a truncated file, a value from another machine, or a state directory that
// has moved. The caller's honest options are to re-enter the secret or to re-authorize.
var ErrUnreadable = errors.New("secret: cannot unlock that value")

// errUnsupported is a platform that has no keychain to ask at all. The key file is
// how a secret is stored there, so it is reported as the design rather than as a
// downgrade that deserves a log line.
var errUnsupported = errors.New("secret: no keychain on this platform")

// Store is the seal for one state directory. It is safe to build several for the
// same directory: they read the same key.
type Store struct {
	dir string
	log *slog.Logger

	mu  sync.Mutex
	key []byte
	// once keeps "I could not use the keychain" to a single log line per store, so
	// a fallback that happens on every startup does not become background noise.
	once sync.Once
}

// New prepares a store rooted at dir, the state directory. Keys are read lazily, so
// constructing a store never creates files or touches the keychain.
func New(dir string, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	return &Store{dir: dir, log: log}
}

// Sealed reports whether a value came from Seal.
func Sealed(value string) bool { return strings.HasPrefix(value, Marker) }

// Seal encrypts a value and returns it in the marked form. An empty string stays
// empty: a provider with no key configured must not gain one on its way through here.
func (s *Store) Seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	key, err := s.keyBytes()
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	out := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return Marker + base64.StdEncoding.EncodeToString(out), nil
}

// Open returns the plaintext for a sealed value and passes anything else through
// unchanged, which is what makes the migration to sealed files invisible to readers
// that have not been updated.
func (s *Store) Open(value string) (string, error) {
	if !Sealed(value) {
		return value, nil
	}
	key, err := s.keyBytes()
	if err != nil {
		return "", err
	}
	return openWith(key, value)
}

// OpenWith unlocks a sealed value with a key handed to it, for the one question a
// rotation has to ask before writing: whether a value already belongs to the key it is
// about to adopt. The directory's own key is not involved, and nothing is written on
// the way.
func OpenWith(key []byte, value string) (string, error) {
	if !Sealed(value) {
		return value, nil
	}
	return openWith(key, value)
}

func openWith(key []byte, value string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, Marker))
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", ErrUnreadable
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return string(plain), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// keyBytes is the directory's key, loaded once. The keychain is tried first because
// a key that only ever exists inside it cannot be copied out of a backup, and the
// file is both the fallback and the pre-existing answer on every other platform.
func (s *Store) keyBytes() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.key) == keySize {
		return s.key, nil
	}
	service := s.service()
	if raw, ok, err := keychainGet(service); err == nil && ok && validKey(raw) {
		key, derr := base64.StdEncoding.DecodeString(raw)
		if derr == nil && len(key) == keySize {
			s.key = key
			return s.key, nil
		}
	} else if err != nil && !errors.Is(err, errUnsupported) {
		// A platform with no keychain at all is the design, not a downgrade; saying so
		// on every startup would train everyone to ignore the line that matters.
		s.warnOnce(err)
	}
	key, err := s.fileKey()
	if err != nil {
		return nil, err
	}
	s.key = key
	// Best effort: a key that also lands in the keychain is a key one fewer copy of
	// which sits on disk. Failing to store it there must not fail the secret itself.
	if err := keychainPut(service, base64.StdEncoding.EncodeToString(key)); err != nil {
		s.warnOnce(err)
	}
	return s.key, nil
}

func (s *Store) warnOnce(err error) {
	s.once.Do(func() {
		s.log.Info("secret: keeping the key in a file instead of the keychain", "dir", s.dir, "err", err)
	})
}

const keySize = 32

// KeyPath is where this directory's key file lives, whether or not it has been
// created yet. It is exported for the command that reports on a state directory the
// way a person reads about their own: by name.
func (s *Store) KeyPath() string { return filepath.Join(s.dir, "master.key") }

// CurrentKey returns the key this store would seal and open with, by the same route
// as every other read: the keychain first, the key file after, and a fresh key
// minted into the file when neither has one.
func (s *Store) CurrentKey() ([]byte, error) { return s.keyBytes() }

// SetKey makes key the directory's key from now on, in both places it can be kept,
// and returns the key file's path so a caller can say which file it changed.
//
// Both is not optional. keyBytes asks the keychain first, so a key written only to
// the file would be overwritten in the reader's mind by the old one still sitting in
// the keychain, and every value sealed under the new key would come back unreadable —
// the same loss this is meant to repair, arrived at by a longer route. A platform
// with no keychain is not a failure to store there.
func (s *Store) SetKey(key []byte) (string, error) {
	if len(key) != keySize {
		return "", fmt.Errorf("secret: a key is %d bytes, got %d", keySize, len(key))
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	path := s.KeyPath()
	// The file is written first: it is the copy that has to exist for a machine with no
	// keychain to read the key back, and a keychain put that fails afterwards leaves a
	// usable, if split, arrangement the caller can be told about.
	if err := core.AtomicWrite(path,
		[]byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600, 0o700); err != nil {
		return "", err
	}
	if err := keychainPut(s.service(), base64.StdEncoding.EncodeToString(key)); err != nil &&
		!errors.Is(err, errUnsupported) {
		return path, fmt.Errorf("secret: the key file is written but the keychain still holds the "+
			"old key, which is the one this program reads: %w", err)
	}
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
	return path, nil
}

// Check reports what the two places a key can live actually hold, in words meant to
// be read: which one this program uses, and the disagreement between them that makes
// values unreadable. It creates nothing and unlocks nothing, so a person can run it
// before deciding whether anything needs fixing.
func (s *Store) Check() []string {
	var notes []string
	onDisk, err := readKeyFile(s.KeyPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		notes = append(notes, "no key file at "+s.KeyPath())
		onDisk = nil
	case err != nil:
		notes = append(notes, fmt.Sprintf("key file %s: %v", s.KeyPath(), err))
		onDisk = nil
	}
	raw, ok, kcErr := keychainGet(s.service())
	var inChain []byte
	switch {
	case errors.Is(kcErr, errUnsupported):
		// No keychain on this platform: the file is the whole arrangement, so there is
		// no second copy to disagree with the first and no note worth making.
		return notes
	case kcErr != nil:
		notes = append(notes, fmt.Sprintf("the keychain is not readable by this process: %v", kcErr))
	case !ok:
		notes = append(notes, "no keychain item for this state directory")
	default:
		key, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
		if derr != nil || len(key) != keySize {
			notes = append(notes, "the keychain item does not hold a usable key")
		} else {
			inChain = key
		}
	}
	if len(inChain) > 0 && len(onDisk) > 0 && !bytes.Equal(inChain, onDisk) {
		notes = append(notes, "the keychain and the key file hold different keys, and this program reads "+
			"the keychain first: anything sealed with the file's key is unreadable here")
	}
	return notes
}

// readKeyFile is fileKey without the creating: a report on a state directory must not
// change it.
func readKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if derr != nil || len(key) != keySize {
		return nil, fmt.Errorf("%s does not hold a usable key", path)
	}
	return key, nil
}

// HasKey reports whether this directory has a key yet. A store that has never been
// asked to seal anything holds no key at all, and a status line has to be able to say
// that without creating one by asking.
func (s *Store) HasKey() bool {
	if _, err := os.Stat(s.KeyPath()); err == nil {
		return true
	}
	_, ok, err := keychainGet(s.service())
	return err == nil && ok
}

// fileKey reads the key from the state directory, creating it on first use. The
// permissions are the only access control there is, so they are set on the way in
// rather than tightened afterwards.
func (s *Store) fileKey() ([]byte, error) {
	path := filepath.Join(s.dir, "master.key")
	if raw, err := os.ReadFile(path); err == nil {
		key, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if derr == nil && len(key) == keySize {
			return key, nil
		}
		// A key file that does not hold a key is not something to repair by guessing:
		// every value sealed under the old bytes is already unreadable, and writing
		// over the file would hide that from the user.
		return nil, fmt.Errorf("secret: %s does not hold a usable key", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			// Another process won the race; its key is the directory's key.
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil, rerr
			}
			other, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
			if derr != nil || len(other) != keySize {
				return nil, fmt.Errorf("secret: %s appeared with unusable contents", path)
			}
			return other, nil
		}
		return nil, err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n"); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return key, nil
}

// service names the keychain item after the directory it belongs to, so two state
// directories — a test database and the real one, say — do not fight over one item.
func (s *Store) service() string {
	sum := sha256.Sum256([]byte(s.dir))
	return "copher:master:" + hex.EncodeToString(sum[:8])
}

func validKey(raw string) bool {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	return err == nil && len(key) == keySize
}

// Opens reports whether a sealed value is sealed under this store's key, without
// handing back the plaintext: a report can say "this one belongs to a key you are not
// using" without the secret itself appearing anywhere in the program's output.
func (s *Store) Opens(value string) bool { return OpensWith(s.dirKey(), value) }

// OpensWith reports whether a sealed value is sealed under the given key. A rotation
// needs the question for a key it does not use yet: a value that already belongs to the
// key being adopted is the repair arriving, not an obstacle to it, and the difference
// decides whether anything has to be rewritten.
func OpensWith(key []byte, value string) bool {
	if !Sealed(value) {
		return true
	}
	_, err := openWith(key, value)
	return err == nil
}

// dirKey is the directory's key as far as a report may ask: it reads what is there and
// hands back nil when nothing is, because a status line must not create a key by
// looking for one.
func (s *Store) dirKey() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.key) == keySize {
		return s.key
	}
	if raw, ok, err := keychainGet(s.service()); err == nil && ok && validKey(raw) {
		if key, derr := base64.StdEncoding.DecodeString(raw); derr == nil && len(key) == keySize {
			return key
		}
	}
	key, err := readKeyFile(s.KeyPath())
	if err != nil {
		return nil
	}
	return key
}
