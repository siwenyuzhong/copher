//go:build !windows

package shell

import "os/exec"

// applyRestrictedToken is a no-op on platforms whose confinement does not use
// a Windows restricted primary token.
func applyRestrictedToken(cmd *exec.Cmd, tok uintptr) {}
