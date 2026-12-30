//go:build windows

package shell

import (
	"os/exec"
	"syscall"
)

// applyRestrictedToken attaches a restricted primary token to an os/exec.Cmd
// before Start. CreateProcessW only honours lpProcessAttributes when
// CREATE_PROCESS_LOGON is set, so the SysProcAttr carries both.
func applyRestrictedToken(cmd *exec.Cmd, tok uintptr) {
	if tok == 0 {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Token: syscall.Token(tok),
		// Token is a restricted copy of the caller's token, so the logon SID and
		// environment belong to the same user; no password is needed.
		CreationFlags: 0x00080000, // CREATE_PROCESS_LOGON
	}
}
