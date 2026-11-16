//go:build darwin

package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SandboxExec is the system binary that applies a confinement profile.
const SandboxExec = "/usr/bin/sandbox-exec"

// Sandbox wraps a command in a macOS seatbelt profile. It is a real boundary — the
// kernel refuses the write — but it is a coarse one: the profile talks about paths
// and sockets, not about what the program means.
//
// An unavailable sandbox is reported as such rather than silently ignored: a command
// that was supposed to be confined must not run unconfined.
type Sandbox struct {
	Mode      string // workspace or strict
	Workspace string
	TmpDir    string
	AllowNet  bool
	Profile   string
	Exe       string
	// Reason explains why the sandbox is not available.
	Reason string
}

// NewSandbox builds a profile for one workspace. mode "off" or an empty workspace
// returns nil, meaning "run the command as it is".
func NewSandbox(mode, workspace string, allowNet bool) *Sandbox {
	if mode == "" || mode == "off" {
		return nil
	}
	sb := &Sandbox{Mode: mode, Workspace: workspace, AllowNet: allowNet, TmpDir: os.TempDir()}
	if _, err := os.Stat(SandboxExec); err != nil {
		sb.Reason = "sandbox-exec is not present"
		return sb
	}
	sb.Exe = SandboxExec
	if workspace == "" {
		sb.Reason = "there is no workspace directory to allow writes to"
		return sb
	}
	if abs, err := filepath.Abs(workspace); err == nil {
		sb.Workspace = abs
	}
	sb.Profile = sb.render()
	return sb
}

// Available reports whether the profile can actually be applied. The Reason counts
// even when the profile text exists: WithNetGate records a refusal for a gate this
// platform does not have, and a wrapper that checked only Exe and Profile would run
// the other wall under the name of the one that was asked for.
func (sb *Sandbox) Available() bool {
	return sb != nil && sb.Reason == "" && sb.Exe != "" && sb.Profile != ""
}

// WithNetGate refuses a named gate on this platform, because there is exactly one
// network gate here — the seatbelt profile's `(deny network*)`, which takes loopback with
// everything else — and no namespace to trade it for. A configuration that asked to pick
// is a configuration written for a different kernel, and the honest answer is the sentence
// that says so; silently rendering the same profile as "auto" would let the config claim
// a property of the confinement that nobody applied.
func (sb *Sandbox) WithNetGate(gate string) *Sandbox {
	if sb == nil {
		return nil
	}
	switch gate {
	case "", "auto":
		return sb
	}
	if sb.Reason == "" {
		sb.Reason = "sandboxNetGate names " + gate + ", and macOS has one network gate: the seatbelt profile's deny of all sockets"
	}
	return sb
}

// Wrap is the argv that runs the given program under this profile: sandbox-exec with the
// profile first, then the program and its own arguments. It is the whole reason the
// callers ask for argv instead of knowing the flag spelling — a Linux confinement is a
// set of kernel objects with no profile text to pass, and neither ought to leak into the
// code that runs commands.
func (sb *Sandbox) Wrap(exe string, args []string) (string, []string, bool) {
	if !sb.Available() {
		return exe, args, false
	}
	wrapped := make([]string, 0, len(args)+3)
	wrapped = append(wrapped, "-p", sb.Profile, exe)
	wrapped = append(wrapped, args...)
	return sb.Exe, wrapped, true
}

// render builds the profile text. Writes are refused everywhere except the workspace
// and the temporary directories, which every compiler and test harness needs; strict
// mode additionally refuses network sockets.
func (sb *Sandbox) render() string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	for _, p := range sb.writable() {
		fmt.Fprintf(&b, "(allow file-write* (subpath %q))\n", p)
	}
	// Devices are written through names like /dev/null rather than the directory, so
	// the subpath above is not enough for the usual redirect.
	b.WriteString("(allow file-write* (regex #\"^/dev/\"))\n")
	if !sb.AllowNet && sb.Mode == "strict" {
		b.WriteString("(deny network*)\n")
	}
	return b.String()
}

// writable is every directory a confined command may write to, each spelled both as
// it was given and as the kernel resolves it: /var is a symlink to /private/var on
// macOS, so a profile naming only the lexical path refuses writes that look like
// they work in a terminal.
func (sb *Sandbox) writable() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range []string{sb.Workspace, sb.TmpDir, "/tmp", "/var/tmp", "/dev"} {
		for _, v := range []string{p, realPath(p)} {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
