//go:build !windows

package ocr

import (
	"context"
	"fmt"
	"runtime"
)

// recognizeWindows exists only to keep Recognize compiling on every platform:
// on non-Windows systems the Windows OCR engine is unreachable, and this stub
// says so rather than pretending.
func recognizeWindows(ctx context.Context, path string) (text, engine string, err error) {
	return "", "", fmt.Errorf("windows OCR is unavailable on %s", runtime.GOOS)
}
