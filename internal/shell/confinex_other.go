//go:build !linux

package shell

import "errors"

// Confine belongs to the Linux sandbox, which applies its rules from inside the process
// that is about to become the command. Everywhere else there is nothing to apply here:
// macOS hands a profile to sandbox-exec instead, and returning nil would let
// `copher sandbox` run the command unconfined while looking like it had confined it.
func Confine(Confinement) error {
	return errors.New("this platform does not confine a process from the inside; the sandbox needs Linux Landlock")
}

// ProbeConfinement reports that there is nothing on this platform for the re-exec path to
// use. The answer is a fact about the kernel, not a failure to look — and the ceilings
// are reported as unread rather than as zero, because "the limit is no bytes" and "this
// platform does not have the limits" are different sentences.
func ProbeConfinement() ConfinementProbe {
	return ConfinementProbe{
		AddressSpace: -1,
		Procs:        -1,
		OpenFiles:    -1,
		Reason:       "no in-process confinement mechanism on this platform",
	}
}
