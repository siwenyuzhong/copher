//go:build windows

package shell

func sandboxToken(sb *Sandbox) uintptr {
	if sb == nil {
		return 0
	}
	return uintptr(sb.Token)
}
