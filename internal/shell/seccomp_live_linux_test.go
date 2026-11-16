//go:build linux

package shell

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The live filter test installs the real BPF program on the test process and asks
// the kernel to refuse something through it. It is gated behind an environment
// variable because most Linux machines that compile this package are not the
// machine whose kernel the filter is meant to answer for — and unlike the rest of
// the confinement tests, this one cannot undo what it installed: seccomp is
// inherited, so a second `go test` process under it is a worse experience than
// the skip is worth. Run it on the kernel that matters:
//
//	COPHER_SECCOMP_LIVE=1 go test -run TestLive ./internal/shell/

func liveWanted(t *testing.T) {
	t.Helper()
	if os.Getenv("COPHER_SECCOMP_LIVE") == "" {
		t.Skip("COPHER_SECCOMP_LIVE is unset; the installed-filter check needs a real kernel run")
	}
}

// liveProbe is one denied syscall in the shape the test needs: calling it with
// arguments that reach the body of the syscall should answer with the body's own
// error (EINVAL for bad flags, ENOSYS for a kernel feature that is absent, or a
// clean success). A filter that bites replaces all of that with EPERM (or, for
// io_uring, ENOSYS). And if the *unfiltered* call already answers EPERM, some
// wall in this environment — a container runtime's seccomp, a capability
// restriction — is measuring that syscall for us, and asserting on it here would
// prove nothing about ours.
type liveProbe struct {
	name  string
	call  func() error
	after error // what the filter must replace the body's answer with
}

func liveProbes() []liveProbe {
	return []liveProbe{
		{"unshare", func() error { return unix.Unshare(0) }, syscall.EPERM},
		{"userfaultfd", func() error {
			_, _, e := unix.Syscall(unix.SYS_USERFAULTFD, 0, 0, 0)
			if e == 0 {
				return nil
			}
			return e
		}, syscall.EPERM},
		{"io_uring_setup", func() error {
			_, _, e := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
			if e == 0 {
				return nil
			}
			return e
		}, syscall.ENOSYS},
	}
}

// The one claim that only the kernel can arbitrate: the program we compile is a
// program it will accept, and under it a denied syscall answers the refusal we
// chose while everything the runtime breathes goes through untouched.
func TestLiveSeccompFilterIsAcceptedAndEnforced(t *testing.T) {
	liveWanted(t)
	if _, ok := auditArch(); !ok {
		t.Skipf("no seccomp number table for GOARCH=%s", runtime.GOARCH)
	}
	if !seccompAvailable() {
		t.Skip("this kernel offers no seccomp at all")
	}
	arch, _ := auditArch()
	denied, err := seccompDeniedNumbers()
	if err != nil {
		t.Fatal(err)
	}

	// Baseline pass: only a probe the open kernel answers on its own terms can
	// become evidence about the filter.
	var usable []liveProbe
	for _, p := range liveProbes() {
		err := p.call()
		switch {
		case err == nil, errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.EFAULT):
			// The body of the call answered on its own terms: the filter's
			// refusal will be the visible difference.
			usable = append(usable, p)
		default:
			t.Logf("probe %s answers %v before the filter is installed; something else decides it here", p.name, err)
		}
	}
	if len(usable) == 0 {
		t.Skip("every denied probe in this table is already answered by some wall in this environment")
	}

	prog := buildSeccompProgram(arch, denied)
	filter := sockFilterToUnix(prog)
	fprog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	// NO_NEW_PRIVS is what the kernel requires of a filter installed by a process
	// that might otherwise gain privileges across execve; setting it is also the
	// honest shape of the claim — this is what the sandbox does.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatalf("no_new_privs: %v", err)
	}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		t.Fatalf("the kernel rejected the filter we compile: %v", err)
	}

	for _, p := range usable {
		if err := p.call(); !errors.Is(err, p.after) {
			t.Fatalf("denied %s answers %v under the filter, want %v; the filter did not install or did not bite", p.name, err, p.after)
		}
	}
	// And the calls the runtime needs are still theirs: the filter default-ALLOWs
	// everything the denylist does not name, so the process must still be able to
	// read its own pid and clock.
	if unix.Getpid() <= 0 {
		t.Fatal("getpid failed under the filter")
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		t.Fatalf("an allowed syscall was refused: %v", err)
	}
}
