package shell

// The seccomp layer of the Linux sandbox. It is the answer to the question the other
// three gates cannot: rlimits bound growth, Landlock bounds where a write lands, a
// network namespace bounds where a socket goes — none of them bound *what a process
// may ask the kernel to do at all*. `ptrace` of a parent, `bpf` programs, module
// loading, the new mount API: every one of those is a syscall the confined command
// should never need, and the kernel can refuse them by number before the body of the
// call ever runs.
//
// The filter is a classic-BPF program, and it is built here, free of build tags, in
// the same shape as the Landlock access table in confinement.go: the kernel uapi
// numbers are arithmetic, not syscalls, and the program has to be inspectable — and
// testable — on the machine where it was written. Applying it belongs to the linux
// build (confinex_linux.go), because prctl belongs to a kernel.
//
// The policy is a denylist with a default ALLOW. An allowlist of syscalls would be
// tighter and would break every toolchain that is not Go: statically-linked binaries
// reach for syscalls by name that nobody enumerated first. A denylist says "the few
// calls that are only ever an escape route" and lets a build keep building; the
// filesystem and network walls stand independently, so a hole in this list is a hole
// in the *kernel-attack-surface* layer, not a way out of the sandbox proper.
//
// Two shapes of failure are refused rather than warned about: a filter that the
// kernel rejects means the sandbox is not the one that was asked for. A kernel that
// has *no* seccomp at all (CONFIG_SECCOMP off) is a fact the probe reports, and the
// confinement continues on the gates that do exist — that is the whole design of
// "strict needs either of its two network gates", applied one layer down.

// sockFilterWord is struct sock_filter, the eight-byte instruction of classic BPF.
// It mirrors unix.SockFilter field for field so the linux build can reinterpret the
// slice without copying; the types stay separate here because this file compiles
// everywhere and the kernel layout it describes is a fact about Linux only.
type sockFilterWord struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

// The classic-BPF opcodes the builder emits, as the kernel encodes them.
// The numbers are the kernel's (linux/filter.h); bpfW and bpfK are zero because
// in classic BPF the four-byte size and the immediate-operand mode *are* the
// absence of bits. They are named anyway because the builder should read as the
// statements the uapi documents — BPF_LD|BPF_W|BPF_ABS is a word loaded at an
// absolute offset, whatever each half contributes numerically.
const (
	bpfLD  = 0x00 // BPF_LD: load from the seccomp_data buffer
	bpfW   = 0x00 // BPF_W: a four-byte word
	bpfABS = 0x20 // BPF_ABS: an absolute offset into seccomp_data
	bpfJMP = 0x05 // BPF_JMP: a conditional or unconditional jump
	bpfJEQ = 0x10 // BPF_JEQ: jump when A equals the operand
	bpfK   = 0x00 // BPF_K: the operand is the instruction's own constant
	bpfRET = 0x06 // BPF_RET: return the action to the seccomp dispatch

	// The seccomp return actions. ERRNO|data answers the syscall with `data` as
	// errno instead of running it; KILL_PROCESS would be harsher and would turn a
	// toolchain's curiosity into a dead command with half its output unsent.
	seccompRetAllow = 0x7fff0000
	seccompRetErrno = 0x50000
	// errno numbers the filter embeds, spelled as Linux uapi numbers them rather
	// than through golang.org/x/sys, for the same reason the Landlock bits are.
	epERM  = 1
	eNOSYS = 38
)

// Offsets into struct seccomp_data. It is `int nr; __u32 arch; __u64 instruction_pointer;
// __u64 args[6]` — the syscall number is four bytes at zero, and the audit architecture
// is four bytes at four.
const (
	seccompDataNr   = 0
	seccompDataArch = 4
)

// seccompDeny is one denied syscall: its number on the architecture the filter is
// being built for, and the errno the call answers with when reached.
type seccompDeny struct {
	Nr    uint32
	Errno uint32
}

// seccompDeniedNames is the denylist as names, which is the only form that survives
// across architectures (x86_64's ptrace is 101, aarch64's is 17; neither is the
// other's). The linux build resolves every name to the number this machine's kernel
// actually dispatches on; a name that does not resolve there is a build error, which
// is the point of keeping the two halves in one list.
//
// The list is the kernel-escape surface, and it is worth grouping by why each entry
// is on it:
//
//   - Reading another process's memory, the one you ran with: ptrace,
//     process_vm_readv/writev. A confined command's parent — copher, or another
//     confined command of the same server — holds API keys in its address space;
//     this layer, not the Landlock rules, is what keeps them out of reach.
//   - New kernel code: bpf, the three module-loading calls, kexec. Any one of them
//     is a sandbox made of paper: code that runs has no filter until the filter
//     says it does.
//   - Remounting the filesystem from under it: mount, umount2, pivot_root, the new
//     mount API (open_tree, move_mount, fsopen, fsconfig, fsmount, mount_setattr).
//     Landlock rules follow path bytes, not mount trees — a command that can
//     mount /elsewhere over its own workspace chooses its own boundaries.
//   - Leaving or faking namespaces: setns, unshare. The confinement is one
//     namespace pair deep; stepping out of (or into another) one is the escape
//     the user namespace inside strict mode was built to deny.
//   - Kernel objects that bypass everything else: perf_event_open (raw hardware
//     counters and tracepoints), userfaultfd (the classic race primitive),
//     io_uring (it can read and write files through a *different* entry path than
//     the one Landlock's syscall-level checks grew up with — which is exactly why
//     it gets refused with ENOSYS so runtimes fall back cleanly instead of
//     crashing on EPERM), and the keyring (add_key/request_key/keyctl), a
//     credential store the workspace rules say nothing about.
//   - Machine-level switches: reboot, kexec again, swapon/swapoff, acct, and the
//     clock-adjacent personality — the calls are absent from a build's vocabulary
//     and present in an escape artist's.
//
// Deliberately *not* on it: socket syscalls (localhost is the loopback the network
// namespace kept for a reason), the clone family (every process spawn on the machine
// goes through them; namespace escape via clone is closed by the user-namespace
// mapping, not by number), prctl (NO_NEW_PRIVS has to remain settable, and most
// prctl operations are themselves harmless from inside a confinement), and every
// ordinary file/pipe/signal call the toolchain breathes.
func seccompDeniedNames() []string {
	return []string{
		"ptrace", "process_vm_readv", "process_vm_writev",
		"bpf", "init_module", "finit_module", "delete_module",
		"kexec_load", "kexec_file_load",
		"mount", "umount2", "pivot_root",
		"open_tree", "move_mount", "fsopen", "fsconfig", "fsmount", "mount_setattr",
		"setns", "unshare",
		"perf_event_open", "userfaultfd",
		"io_uring_setup", "io_uring_enter", "io_uring_register",
		"add_key", "request_key", "keyctl",
		"reboot", "swapon", "swapoff", "acct",
	}
}

// buildSeccompProgram compiles the denylist into a classic-BPF program for one
// native architecture. The shape is the one every seccomp installer teaches:
//
//	[0] A = seccomp_data.arch
//	[1] if A != native -> execute [2]
//	[2] return ERRNO|EPERM          (a non-native ABI is refused wholesale: its
//	                                  numbers alias native ones, and 32-bit x86
//	                                  calls sneaking past an x86_64 filter is the
//	                                  textbook bypass)
//	[3] A = seccomp_data.nr
//	[4] if A == denied -> execute [5]
//	[5] return ERRNO|errno
//	... one such pair per denied number ...
//	[N] return ALLOW
//
// The two-word-per-entry layout keeps every jump inside one byte (jt=0, jf=1), so no
// entry can outrun the 255-instruction jump reach regardless of denylist length —
// the program is O(n) and readable in a single dump.
func buildSeccompProgram(nativeArch uint32, denied []seccompDeny) []sockFilterWord {
	prog := make([]sockFilterWord, 0, 4+2*len(denied)+1)
	// arch = load seccomp_data.arch
	prog = append(prog,
		sockFilterWord{Code: bpfLD | bpfW | bpfABS, K: seccompDataArch},
		// equal arch: jump one over the ERRNO below; different arch: fall
		// straight into it.
		sockFilterWord{Code: bpfJMP | bpfJEQ | bpfK, Jt: 1, Jf: 0, K: nativeArch},
		sockFilterWord{Code: bpfRET | bpfK, K: seccompRetErrno | epERM},
		sockFilterWord{Code: bpfLD | bpfW | bpfABS, K: seccompDataNr},
	)
	for _, d := range denied {
		prog = append(prog,
			sockFilterWord{Code: bpfJMP | bpfJEQ | bpfK, Jt: 0, Jf: 1, K: d.Nr},
			sockFilterWord{Code: bpfRET | bpfK, K: seccompRetErrno | d.Errno},
		)
	}
	return append(prog, sockFilterWord{Code: bpfRET | bpfK, K: seccompRetAllow})
}
