//go:build linux

package shell

import (
	"os"
)

// Sandbox confines a command with what the Linux kernel offers: a Landlock ruleset for
// the filesystem, rlimits for resources, and a user plus network namespace for sockets.
//
// It is applied by re-executing this same binary, because Landlock can only restrict a
// process from the inside once the ruleset fds exist, and a Go program cannot hand a
// ruleset to a child it has already exec'd: the confinement has to be set up in the
// fork of the parent that is about to become the command. `copher sandbox` is that fork.
//
// An unavailable sandbox is reported as such rather than silently ignored, exactly as on
// macOS: a command that was supposed to be confined must not run unconfined.
type Sandbox struct {
	Mode      string // workspace or strict
	Workspace string
	TmpDir    string
	AllowNet  bool
	// Confine is what will be handed to the re-executed child, ceilings included.
	Confine Confinement
	// Exe is this binary: the program that applies the confinement before exec'ing the
	// command it was given.
	Exe string
	// Reason explains why the confinement cannot be applied.
	Reason string
	// Probe is what this kernel was found to offer, so that a refusal can be read
	// without running the experiment again.
	Probe ConfinementProbe
}

// NewSandbox builds the confinement for one workspace. mode "off" or an empty workspace
// returns nil, meaning "run the command as it is".
//
// The kernel is asked before anything is promised: Landlock's ABI number and whether
// unprivileged user namespaces are allowed decide both what is enforced and whether
// strict mode can keep its word about sockets.
func NewSandbox(mode, workspace string, allowNet bool) *Sandbox {
	if mode == "" || mode == "off" {
		return nil
	}
	c := DefaultConfinement(mode, workspace, allowNet)
	c.TmpDir = os.TempDir()
	sb := &Sandbox{
		Mode:      mode,
		Workspace: c.Workspace,
		TmpDir:    c.TmpDir,
		AllowNet:  allowNet,
		Confine:   c,
		Probe:     ProbeConfinement(),
	}
	self, err := os.Executable()
	if err != nil {
		sb.Reason = "the confinement is applied by re-executing this program, and its own path could not be read: " + err.Error()
		return sb
	}
	sb.Exe = self
	sb.Reason = confinementRefusal(sb.Probe, sb.Confine)
	return sb
}

// Available reports whether the confinement can actually be applied.
func (sb *Sandbox) Available() bool {
	return sb != nil && sb.Reason == "" && sb.Exe != "" && sb.Probe.Landlock
}

// WithNetGate picks which of strict mode's two network gates this confinement uses, and
// re-asks the kernel whether that one exists. Naming a gate the kernel cannot give is
// recorded as a Reason — the same refusal path as any other unavailable sandbox — rather
// than quietly getting the other wall, because "I asked for loopback and got loopback
// refused" and "I asked for loopback and got an error" are different things to debug.
//
// "auto" and "" both mean: take the tighter gate this kernel offers.
func (sb *Sandbox) WithNetGate(gate string) *Sandbox {
	if sb == nil {
		return nil
	}
	sb.Confine.NetGate = gate
	sb.Reason = confinementRefusal(sb.Probe, sb.Confine.withDefaults())
	return sb
}

// Wrap is the argv that runs the given program confined: this binary with the
// confinement spelled as flags, then "--" and the program's own argv. The profile text
// macOS hands to sandbox-exec has no equivalent here, which is the point of returning
// argv rather than a string — the rules are kernel objects, not a language.
func (sb *Sandbox) Wrap(exe string, args []string) (string, []string, bool) {
	if !sb.Available() {
		return exe, args, false
	}
	flags := sb.Confine.ArgvFlags()
	wrapped := make([]string, 0, len(flags)+len(args)+3)
	wrapped = append(wrapped, "sandbox")
	wrapped = append(wrapped, flags...)
	wrapped = append(wrapped, "--")
	wrapped = append(wrapped, exe)
	wrapped = append(wrapped, args...)
	return sb.Exe, wrapped, true
}
