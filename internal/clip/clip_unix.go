//go:build !darwin && !windows

package clip

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Read pulls a PNG off the clipboard with whatever the desktop provides: wl-paste
// on Wayland, xclip on X11. Both answer with nothing at all when the clipboard
// holds text, which is what ErrEmpty is for; a machine with neither is a headless
// one, and the note says so.
func Read() ([]byte, error) {
	path, err := tempPath("png")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(filepath.Dir(path))
	switch {
	case has("wl-paste"):
		f, err := os.Create(path)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command("wl-paste", "-t", "image/png", "--no-newline")
		cmd.Stdout = f
		if err := cmd.Run(); err != nil {
			f.Close()
			return nil, ErrEmpty
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		return read(path)
	case has("xclip"):
		out, err := exec.Command("xclip", "-selection", "clipboard", "-t", "image/png", "-o").Output()
		if err != nil || len(out) == 0 {
			return nil, ErrEmpty
		}
		if len(out) > MaxBytes {
			return nil, fmt.Errorf("the clipboard image is %d bytes, over the %d byte cap", len(out), MaxBytes)
		}
		return out, nil
	}
	return nil, fmt.Errorf("no clipboard helper found (need wl-paste or xclip): %w", ErrEmpty)
}
