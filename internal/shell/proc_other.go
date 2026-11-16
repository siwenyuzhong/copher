//go:build !unix && !windows

package shell

import (
	"os/exec"

	"copher/internal/sandbox"
)

// InterruptGroup does nothing where there is no group-wide polite stop to send;
// the steered command finishes and the steer is read at the step boundary.
func InterruptGroup(cmd *exec.Cmd) {}

// SetProcGroup does nothing where process groups are not the way to reach a
// program's children.
func SetProcGroup(cmd *exec.Cmd) {}

// KillGroup kills the single process, and on the far side of a container the command
// that process was carrying: without that second half a killed command keeps running
// in the machine until the session's container is torn down.
func KillGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	sandbox.KillPeer(cmd)
	_ = cmd.Process.Kill()
}
