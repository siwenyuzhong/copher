//go:build !darwin && !linux && !windows

package shell

// Sandbox stands in for the confinement this platform cannot provide. Everything reports
// unavailable, so a configuration that asked for a sandbox gets an error instead of an
// unconfined command.
type Sandbox struct {
	Mode    string
	Profile string
	Exe     string
	Reason  string
}

func (*Sandbox) Available() bool { return false }

// WithNetGate has nothing to choose between: this platform refuses every confinement,
// named gate or not.
func (sb *Sandbox) WithNetGate(string) *Sandbox { return sb }

// Wrap refuses to wrap anything. The callers treat a refusal as fatal for the command
// rather than as permission to run it as it was, which is the only answer that keeps
// "shell.sandbox: strict" meaning something on a platform with no sandbox at all.
func (sb *Sandbox) Wrap(exe string, args []string) (string, []string, bool) {
	return exe, args, false
}

// NewSandbox says that this platform cannot confine anything. It is not nil,
// because a nil sandbox means "no confinement was asked for": a configuration that
// did ask must get a refusal rather than a process running free.
func NewSandbox(mode, workspace string, allowNet bool) *Sandbox {
	if mode == "" || mode == "off" {
		return nil
	}
	return &Sandbox{Mode: mode, Reason: "command confinement needs macOS sandbox-exec or Linux Landlock, and this platform has neither"}
}
