//go:build linux && (amd64 || arm64 || arm)

package shell

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"
)

// seccompDeniedNumbers resolves the denylist names into this build architecture's
// syscall numbers. The table is keyed by name so the same list is read on x86_64 and
// aarch64 — a name with no number on both is a compile-time absence, and the check
// below turns even a *silent* zero (a constant that exists but was not filled in)
// into an error nobody can misread as "that call is simply not denied".
//
// io_uring gets ENOSYS rather than EPERM because the runtimes that use it (libuv,
// newer glibc resolvers) branch on "the kernel has no io_uring" and fall back to
// ordinary syscalls cleanly; EPERM reads as "you tried and were refused" and turns a
// confined node process into a stack of errors.
func seccompDeniedNumbers() ([]seccompDeny, error) {
	numbers := map[string]uint32{
		"ptrace":            unix.SYS_PTRACE,
		"process_vm_readv":  unix.SYS_PROCESS_VM_READV,
		"process_vm_writev": unix.SYS_PROCESS_VM_WRITEV,
		"bpf":               unix.SYS_BPF,
		"init_module":       unix.SYS_INIT_MODULE,
		"finit_module":      unix.SYS_FINIT_MODULE,
		"delete_module":     unix.SYS_DELETE_MODULE,
		"kexec_load":        unix.SYS_KEXEC_LOAD,
		"kexec_file_load":   unix.SYS_KEXEC_FILE_LOAD,
		"mount":             unix.SYS_MOUNT,
		"umount2":           unix.SYS_UMOUNT2,
		"pivot_root":        unix.SYS_PIVOT_ROOT,
		"open_tree":         unix.SYS_OPEN_TREE,
		"move_mount":        unix.SYS_MOVE_MOUNT,
		"fsopen":            unix.SYS_FSOPEN,
		"fsconfig":          unix.SYS_FSCONFIG,
		"fsmount":           unix.SYS_FSMOUNT,
		"mount_setattr":     unix.SYS_MOUNT_SETATTR,
		"setns":             unix.SYS_SETNS,
		"unshare":           unix.SYS_UNSHARE,
		"perf_event_open":   unix.SYS_PERF_EVENT_OPEN,
		"userfaultfd":       unix.SYS_USERFAULTFD,
		"io_uring_setup":    unix.SYS_IO_URING_SETUP,
		"io_uring_enter":    unix.SYS_IO_URING_ENTER,
		"io_uring_register": unix.SYS_IO_URING_REGISTER,
		"add_key":           unix.SYS_ADD_KEY,
		"request_key":       unix.SYS_REQUEST_KEY,
		"keyctl":            unix.SYS_KEYCTL,
		"reboot":            unix.SYS_REBOOT,
		"swapon":            unix.SYS_SWAPON,
		"swapoff":           unix.SYS_SWAPOFF,
		"acct":              unix.SYS_ACCT,
	}
	uring := map[string]bool{
		"io_uring_setup": true, "io_uring_enter": true, "io_uring_register": true,
	}
	var out []seccompDeny
	for _, name := range seccompDeniedNames() {
		nr, ok := numbers[name]
		if !ok || nr == 0 {
			return nil, fmt.Errorf("the seccomp denylist names %q but this architecture has no number for it", name)
		}
		errno := uint32(epERM)
		if uring[name] {
			errno = eNOSYS
		}
		out = append(out, seccompDeny{Nr: nr, Errno: errno})
	}
	return out, nil
}

// auditArch is the AUDIT_ARCH_* value seccomp_data.arch carries for this
// architecture. The file carrying it is built only where every denied name has a
// number to look up (x86_64, aarch64, arm); the other Linux architectures get the
// skip branch in seccomp_other_linux.go instead of a filter assembled from a table
// with holes in it.
func auditArch() (uint32, bool) {
	switch runtime.GOARCH {
	case "amd64":
		return unix.AUDIT_ARCH_X86_64, true
	case "arm64":
		return unix.AUDIT_ARCH_AARCH64, true
	case "arm":
		return unix.AUDIT_ARCH_ARM, true
	}
	return 0, false
}
