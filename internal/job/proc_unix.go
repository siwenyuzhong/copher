//go:build unix

package job

import "syscall"

// ProcessAlive reports whether a pid on this machine still names a running
// process. Signal 0 delivers nothing but still fails with ESRCH when the
// process is gone, so it is the cheap liveness probe. EPERM means the process
// is there but owned by someone else: alive either way, and not ours to reap.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
