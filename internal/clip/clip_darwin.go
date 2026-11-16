//go:build darwin

package clip

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// AppleScript hands over the clipboard as raw picture bytes, which is more than the
// text-only clipboard library this app uses can do. The bytes arrive as PNG when
// the source app wrote PNG and as TIFF when it wrote a bitmap, so a TIFF is
// converted with sips, which ships with macOS.
//
// The path in the script is written by this package and never by a caller, so the
// only thing that can reach the script is a temporary directory of our own making.
const script = `
set outPath to POSIX file "%s"
set fp to open for access outPath with write permission
try
	try
		write (the clipboard as «class PNGf») to fp starting at 1
	on error
		write (the clipboard as «class TIFF») to fp starting at 1
	end try
on error
	close access fp
	error "no image"
end try
close access fp
`

func Read() ([]byte, error) {
	if !has("osascript") {
		return nil, fmt.Errorf("osascript is not available: %w", ErrEmpty)
	}
	path, err := tempPath("bin")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(filepath.Dir(path))
	if err := run("osascript", "-e", fmt.Sprintf(script, path)); err != nil {
		// A clipboard holding text fails exactly like one holding no picture, so the
		// two are not told apart here.
		return nil, ErrEmpty
	}
	data, err := read(path)
	if err != nil {
		return nil, err
	}
	if !isTIFF(data) {
		return data, nil
	}
	png := filepath.Join(filepath.Dir(path), "clip.png")
	if err := exec.Command("sips", "-s", "format", "png", path, "--out", png).Run(); err != nil {
		return data, nil
	}
	out, err := read(png)
	if err != nil {
		return data, nil
	}
	return out, nil
}

// isTIFF recognises both byte orders of the format's 8-byte header.
func isTIFF(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	return (data[0] == 'I' && data[1] == 'I') || (data[0] == 'M' && data[1] == 'M')
}
