//go:build windows

package clip

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Read asks .NET for the bitmap on the clipboard. It is written for the platform
// but was not run on one: what proves it here is compilation, not observation.
func Read() ([]byte, error) {
	exe, err := exec.LookPath("powershell")
	if err != nil {
		if exe, err = exec.LookPath("powershell.exe"); err != nil {
			return nil, fmt.Errorf("powershell is not available: %w", ErrEmpty)
		}
	}
	target, err := tempPath("png")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(filepath.Dir(target))
	// The path this package generated is quoted twice over: once as a PowerShell
	// string and once as a .NET one, so a temp directory name cannot break out of
	// either.
	script := "Add-Type -AssemblyName System.Windows.Forms,System.Drawing; " +
		"$img = [System.Windows.Forms.Clipboard]::GetImage(); " +
		"if ($null -eq $img) { exit 3 } " +
		"$img.Save('" + strings.ReplaceAll(target, "'", "''") + "', " +
		"[System.Drawing.Imaging.ImageFormat]::Png)"
	cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-Command", script)
	if err := cmd.Run(); err != nil {
		return nil, ErrEmpty
	}
	return read(target)
}
