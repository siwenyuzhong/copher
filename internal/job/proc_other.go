//go:build !unix

package job

// ProcessAlive cannot cheaply probe the process table here, so it always answers
// "alive". That is the safe direction: the startup sweep then reclaims nothing,
// and a leftover lease still clears itself when it expires. Graceful shutdown
// hands claims back regardless, and that is the path this binary uses on macOS
// and Linux.
func ProcessAlive(pid int) bool { return true }
