//go:build windows

package ocr

import (
	"os"
	"testing"
)

// TestWindowsHelperIsWrittenOut lets a person read the PowerShell that will run
// on Windows. It is not an assertion; the script cannot be parsed without
// PowerShell, so it is printed for review when the suite runs with -v.
func TestWindowsHelperIsWrittenOut(t *testing.T) {
	if os.Getenv("COPHER_SHOW_HELPER") == "" {
		t.Skip("set COPHER_SHOW_HELPER=1 to print the PowerShell helper")
	}
	t.Log("\n" + windowsHelper)
}
