// Package clip reads the picture on the system clipboard, which the text-only
// clipboard library this app already uses cannot do.
package clip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// MaxBytes caps what is read back: a clipboard holding a 500 MB TIFF is a mistake
// or an attack, and neither is worth paging into memory.
const MaxBytes = 24 << 20

// ErrEmpty says the clipboard holds no picture. It is a value rather than a nil
// result because the caller has to be able to tell "no image" from "no clipboard"
// and say which one it tried.
var ErrEmpty = errors.New("no image on the clipboard")

// read returns the bytes a helper wrote, refusing anything over the cap rather
// than truncating: half a PNG is not an image.
func read(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() == 0 {
		return nil, ErrEmpty
	}
	if fi.Size() > MaxBytes {
		return nil, fmt.Errorf("the clipboard image is %d bytes, over the %d byte cap", fi.Size(), MaxBytes)
	}
	return io.ReadAll(io.LimitReader(f, MaxBytes+1))
}

// tempPath names a file this package created itself, so no caller-supplied text
// reaches a script or a command line.
func tempPath(ext string) (string, error) {
	dir, err := os.MkdirTemp("", "copher-clip-")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "clip."+ext), nil
}

// run limits how long a clipboard helper may take: a hung windowing tool should
// cost a note, not the input loop.
func run(argv ...string) error {
	if len(argv) == 0 {
		return errors.New("no command")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %s", firstLine(string(out)), err)
	}
	return nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	if s == "" {
		return "the clipboard helper said nothing"
	}
	return s
}

// has reports whether a helper program exists, so an unsupported desktop is
// answered with a sentence instead of a stack of spawn errors.
func has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
