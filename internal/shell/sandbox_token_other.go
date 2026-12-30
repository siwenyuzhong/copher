//go:build !windows

package shell

func sandboxToken(sb *Sandbox) uintptr { return 0 }
