//go:build windows

package shell

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Sandbox confines a Windows command with a WRITE_RESTRICTED token whose
// restricting SID is granted write access only on the allowed roots. Writes
// outside those roots are refused by the kernel's access check, not by the shell.
//
// Only the workspace-write boundary is implemented. strict mode's socket gate
// has no equivalent here, so it refuses rather than trading the network wall
// for a write wall.
type Sandbox struct {
	Mode      string // workspace or strict
	Workspace string
	TmpDir    string
	AllowNet  bool
	// Token is the restricted primary token used to start the child process.
	Token windows.Token
	// Reason explains why the confinement cannot be applied.
	Reason string
}

// NewSandbox builds a restricted token for one workspace. mode "off" or an empty
// workspace returns nil, meaning "run the command as it is".
func NewSandbox(mode, workspace string, allowNet bool) *Sandbox {
	if mode == "" || mode == "off" {
		return nil
	}
	sb := &Sandbox{Mode: mode, AllowNet: allowNet, TmpDir: os.TempDir()}
	if workspace == "" {
		sb.Reason = "there is no workspace directory to allow writes to"
		return sb
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		sb.Reason = "the workspace path could not be made absolute: " + err.Error()
		return sb
	}
	sb.Workspace = abs
	if mode != "workspace" {
		sb.Reason = "Windows restricted-token sandbox cannot enforce " + mode + " mode; refusing to run unsandboxed"
		return sb
	}
	sb.Reason = sb.prepareToken()
	return sb
}

func (sb *Sandbox) prepareToken() string {
	cap, err := newCapSid()
	if err != nil {
		return "cannot create a Windows capability SID: " + err.Error()
	}
	base, err := currentProcessToken()
	if err != nil {
		return "cannot duplicate the current Windows token: " + err.Error()
	}
	defer base.Close()
	var logonSid *capSid
	if groups, err := getTokenGroups(base); err == nil {
		logonSid = findLogonSid(groups)
	}
	tok, err := createRestrictedTokenWithCap(base, cap, logonSid)
	if err != nil {
		return err.Error()
	}
	roots := []string{sb.Workspace, sb.TmpDir}
	for _, root := range roots {
		if err := grantWrite(root, cap); err != nil {
			windows.CloseHandle(windows.Handle(tok))
			return "cannot grant sandbox writes on " + root + ": " + err.Error()
		}
	}
	sb.Token = tok
	return ""
}

// Available reports whether the restricted token is ready to start a child.
func (sb *Sandbox) Available() bool {
	return sb != nil && sb.Reason == "" && sb.Token != 0
}

// WithNetGate refuses any named gate on this platform: the restricted-token
// backend has no socket wall, so naming one must not quietly get a write wall.
func (sb *Sandbox) WithNetGate(gate string) *Sandbox {
	if sb == nil {
		return nil
	}
	if gate != "" && gate != "auto" && sb.Reason == "" {
		sb.Reason = "sandboxNetGate names " + gate + ", and the Windows restricted-token sandbox has no network gate"
	}
	return sb
}

// Wrap returns the child argv unchanged and reports the sandbox's readiness.
// The Windows backend carries its boundary in sb.Token (handed to CreateProcessW),
// not in argv: there is no external helper to re-exec, unlike sandbox-exec or
// `copher sandbox` on Linux. Callers check ok and convert a refusal into
// ErrUnconfined rather than running the command free.
func (sb *Sandbox) Wrap(exe string, args []string) (string, []string, bool) {
	if !sb.Available() {
		return exe, args, false
	}
	return exe, args, true
}

// Close releases the restricted token once no more children will be started.
func (sb *Sandbox) Close() {
	if sb != nil && sb.Token != 0 {
		windows.CloseHandle(windows.Handle(sb.Token))
		sb.Token = 0
	}
}
