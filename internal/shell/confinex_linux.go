//go:build linux

package shell

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Confine restricts this process and stops there: the caller exec's the command once it
// returns, so everything the confinement promised has already been handed to the kernel
// by then. Nothing here falls back. A confinement that could not be applied is an error
// the user sees, not a command that runs free and looks confined.
//
// The order is the one the kernel forces. Resource ceilings go first because they cost
// nothing. The network namespace is finished next — it was created by the parent before
// this process existed, and raising loopback is the last thing that needs the rights that
// namespace gave us. Landlock goes after that because once the ruleset is in force this
// process cannot open anything outside the allowed trees to prepare itself any more.
// Seccomp goes last — it is the only gate that binds the *exec'd program's* future
// syscalls rather than this process's present ones, so everything the installer itself
// needs (open, prctl, the landlock calls) must still be callable when the filter is
// written, and the filter is the last thing standing between this pid and execve.
func Confine(c Confinement) error {
	c = c.withDefaults()
	probe := ProbeConfinement()
	if reason := confinementRefusal(probe, c); reason != "" {
		return fmt.Errorf("refusing to run unconfined: %s", reason)
	}
	if err := applyLimits(c); err != nil {
		return fmt.Errorf("resource ceilings: %w", err)
	}
	if c.NeedsNamespaces(probe) {
		if !c.Namespaced {
			// unshare(CLONE_NEWUSER) answers EINVAL to a multithreaded process, and a Go
			// program is always multithreaded. The caller has to clone into the
			// namespaces before this process starts; guessing that it did would hand the
			// command a network gate that was never installed.
			return errors.New("network isolation: this kernel needs a private user and network namespace, " +
				"and it has to be created before this process starts")
		}
		if err := bringUpLoopback(); err != nil {
			return fmt.Errorf("network isolation: %w", err)
		}
	}
	if err := applyLandlock(c, probe.LandlockABI); err != nil {
		return fmt.Errorf("filesystem confinement: %w", err)
	}
	if err := applySeccomp(c, probe); err != nil {
		return fmt.Errorf("syscall filter: %w", err)
	}
	return nil
}

// applySeccomp installs the denylist filter. Three outcomes are distinguished on
// purpose: a kernel that has no seccomp at all is a reported fact the probe already
// told the caller (the fs/net/resource gates still stand, and refusing to run over it
// would turn every old kernel into an unsupported one); a *tableless architecture* is
// the same sentence from the other side; and a kernel that offers seccomp but rejects
// this filter is a bug or a tampered environment, and it kills the command before it
// starts, because the confinement that was measured out is not the one applied.
func applySeccomp(c Confinement, probe ConfinementProbe) error {
	if c.NoSeccomp || !probe.Seccomp {
		return nil
	}
	arch, ok := auditArch()
	if !ok {
		return nil
	}
	denied, err := seccompDeniedNumbers()
	if err != nil {
		return err
	}
	if len(denied) == 0 {
		return nil
	}
	prog := buildSeccompProgram(arch, denied)
	filter := sockFilterToUnix(prog)
	fprog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		// The probe just said this kernel does have seccomp, so a refusal here is
		// the filter itself: length, layout, or a kernel policy (some
		// CONFIG_SECCOMP configurations gate the action values). Nothing about the
		// command is safe to trust from here — it was promised this wall.
		return err
	}
	return nil
}

// sockFilterToUnix reinterprets the built program as the kernel's own instruction
// type. The two layouts are field-for-field identical (struct sock_filter: __u16
// code, __u8 jt, __u8 jf, __u32 k); the local spelling exists so the builder in
// seccomp.go compiles — and is tested — on every platform.
func sockFilterToUnix(prog []sockFilterWord) []unix.SockFilter {
	out := make([]unix.SockFilter, len(prog))
	for i, w := range prog {
		out[i] = unix.SockFilter{Code: w.Code, Jt: w.Jt, Jf: w.Jf, K: w.K}
	}
	return out
}

// applyLimits sets the ceilings. A non-root process may lower its own soft limit and may
// not raise a hard one, so every value is clamped to what the caller already had rather
// than asked for: Setrlimit with a ceiling above the existing hard limit is EPERM, and a
// sandbox that failed to build because the shell was started with `ulimit -u 512` would
// be a sandbox that refused to run anything at all.
func applyLimits(c Confinement) error {
	set := func(resource int, soft, hard uint64) error {
		var old unix.Rlimit
		if err := unix.Getrlimit(resource, &old); err != nil {
			return err
		}
		if old.Max != rlimitInfinity && hard > old.Max {
			hard = old.Max
		}
		if old.Cur != rlimitInfinity && soft > old.Cur {
			soft = old.Cur
		}
		if soft > hard {
			soft = hard
		}
		return unix.Setrlimit(resource, &unix.Rlimit{Cur: soft, Max: hard})
	}
	if err := set(unix.RLIMIT_AS, uint64(c.AddressSpace), uint64(c.AddressSpace)); err != nil {
		return err
	}
	// The CPU ceiling gets a grace period rather than a wall, because SIGXCPU is the
	// signal a runner can report and SIGKILL at the same instant is only a dead shell.
	cpu := uint64(c.CPUSeconds)
	if err := set(unix.RLIMIT_CPU, cpu, cpu+30); err != nil {
		return err
	}
	if err := set(unix.RLIMIT_FSIZE, uint64(c.FileSize), uint64(c.FileSize)); err != nil {
		return err
	}
	if err := set(unix.RLIMIT_NOFILE, uint64(c.OpenFiles), uint64(c.OpenFiles)); err != nil {
		return err
	}
	// RLIMIT_NPROC is the only one of these that stops `:(){ :|:& };:`: RLIMIT_CPU
	// bounds one process's time and RLIMIT_AS one process's memory, and a fork bomb
	// spends neither before it has spent the machine. It counts every process of this
	// real uid, the ones outside the sandbox included, which is why the default sits
	// high enough that an ordinary desktop session never notices it.
	return set(unix.RLIMIT_NPROC, uint64(c.Procs), uint64(c.Procs))
}

const rlimitInfinity = ^uint64(0)

// bringUpLoopback is not a convenience. A new network namespace contains one interface,
// `lo`, and it comes up down — so without this, localhost is unreachable too, and every
// command that talks to a local database, a dev server or a test runner fails with
// something that looks like the sandbox refusing the network rather than a namespace that
// was never finished.
//
// The rights for this come from the user namespace the wrapper cloned into with the
// network namespace: the process is uid 0 there, and that is the only reason the ioctl is
// not EPERM. Ubuntu 24.04 says otherwise — its AppArmor `unprivileged_userns` profile
// starts `audit deny capability,`, so a process that made an unprivileged user namespace
// has no capabilities at all and cannot raise the interface. By default that kernel never
// gets here (its Landlock ABI 4 refuses TCP by itself, so no namespace is asked for), but
// `sandboxNetGate: namespace` is an explicit request to come here anyway — and the honest
// answer on that machine is this ioctl's EPERM surfaced as a refusal, not a command that
// quietly kept the host's network.
func bringUpLoopback() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("the new namespace has no loopback and it could not be raised: %w", err)
	}
	return nil
}

// applyLandlock is the filesystem half, and on a kernel from ABI 4 onwards the network
// half too — unless the confinement named the namespace gate, in which case the ruleset
// deliberately handles no network rights at all and loopback stays usable.
func applyLandlock(c Confinement, abi int) error {
	handled := handledFS(abi)
	if handled == 0 {
		return fmt.Errorf("Landlock ABI %d handles no write rights at all", abi)
	}
	net := uint64(0)
	if c.NeedsNetworkGate() {
		net = c.netHandled(abi)
	}
	attr := [3]uint64{handled, net, 0}
	fd, err := createRuleset(&attr[0], rulesetAttrSize(abi))
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	// NO_NEW_PRIVS is a precondition of landlock_restrict_self, not good hygiene: the
	// kernel refuses otherwise because a confinement that a setuid program could shed is
	// no confinement. The consequence is visible — `sudo` inside a confined command
	// fails here, where on macOS it would merely lose its write access — so it is
	// written down rather than left to be discovered.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	for _, p := range c.writable() {
		if err := addPathRule(fd, p, handled); err != nil {
			return err
		}
	}
	for _, p := range c.deviceWrites() {
		if err := addPathRule(fd, p, landlockFSWriteFile&handled); err != nil {
			return err
		}
	}
	return restrictSelf(fd)
}

// landlockABIVersion asks the kernel which Landlock it has, with the VERSION flag and no
// attributes instead of a ruleset. A refusal is the answer: the syscall being absent is
// what a kernel older than 5.13 reports.
func landlockABIVersion() int {
	r1, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, uintptr(unix.LANDLOCK_CREATE_RULESET_VERSION))
	if errno != 0 {
		return 0
	}
	return int(r1)
}

func createRuleset(attr *uint64, size int) (int, error) {
	if size <= 0 {
		return 0, errors.New("this Landlock ABI has no ruleset attributes")
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(attr)), uintptr(size), 0)
	if errno != 0 {
		return 0, errno
	}
	return int(fd), nil
}

// pathBeneathRule mirrors struct landlock_path_beneath_attr. Go pads the int32 to the
// eight-byte alignment of the mask on its own, which is exactly the layout the kernel
// checks the size of.
type pathBeneathRule struct {
	allowedAccess uint64
	parentFD      int32
}

func addPathRule(fd int, path string, access uint64) error {
	if access == 0 {
		return nil
	}
	parent, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		// A directory in the allow list that is simply not there is not a hole to plug:
		// /var/tmp is missing on a minimal image, and refusing to confine a command
		// because of that would be worse than not granting the path. Anything else —
		// a permission refusal, a path that is a file — means the confinement is not the
		// one that was asked for, so it is an error.
		if errors.Is(err, syscall.ENOENT) {
			return nil
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	defer unix.Close(parent)
	rule := pathBeneathRule{allowedAccess: access, parentFD: int32(parent)}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE,
		uintptr(fd), uintptr(landlockRulePathBeneath), uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("%s: %w", path, errno)
	}
	return nil
}

func restrictSelf(fd int) error {
	_, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(fd), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// ProbeConfinement reports what this kernel was found to offer.
func ProbeConfinement() ConfinementProbe {
	p := ConfinementProbe{LandlockABI: landlockABIVersion()}
	p.Landlock = p.LandlockABI > 0
	p.UserNamespaces = userNamespacesAllowed()
	p.Seccomp = seccompAvailable()
	p.AddressSpace = currentLimit(unix.RLIMIT_AS)
	p.Procs = currentLimit(unix.RLIMIT_NPROC)
	p.OpenFiles = currentLimit(unix.RLIMIT_NOFILE)
	if !p.Landlock {
		p.Reason = "Landlock is not available, and writes outside the workspace would be refused by nobody"
	}
	return p
}

// seccompAvailable asks the procfs knob CONFIG_SECCOMP creates, rather than prctl:
// PR_GET_SECCOMP on a process already in filter mode answers with the *current*
// mode, which would read as available through a filter someone else installed for
// this pid. The file is created by the kernel config, not by any runtime setting —
// no CONFIG_SECCOMP, no directory, no filter, ever.
func seccompAvailable() bool {
	if _, err := os.Stat("/proc/sys/kernel/seccomp/actions_avail"); err != nil {
		return false
	}
	return true
}

func currentLimit(resource int) int64 {
	var lim unix.Rlimit
	if err := unix.Getrlimit(resource, &lim); err != nil {
		return -1
	}
	if lim.Cur == rlimitInfinity {
		return -1
	}
	return int64(lim.Cur)
}

// userNamespacesAllowed reads the two knobs that gate the syscall. The first is Debian
// and Gentoo's, and mainline kernels do not have the file at all; the second bounds how
// many namespaces any user may make, and zero of them is how a container says no.
//
// Neither can see a seccomp filter that refuses unshare outright, which is the one case
// this probe cannot know about. It is left to fail where it matters — Confine reports the
// error rather than quietly running the command with less confinement than it claimed.
func userNamespacesAllowed() bool {
	if v, ok := readProcInt("/proc/sys/kernel/unprivileged_userns_clone"); ok && v == 0 {
		return false
	}
	if v, ok := readProcInt("/proc/sys/user/max_user_namespaces"); ok && v == 0 {
		return false
	}
	return true
}

func readProcInt(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, false
	}
	return v, true
}
