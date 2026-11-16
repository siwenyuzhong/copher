package shell

import (
	"os"
	"path/filepath"
	"strconv"
)

// Confinement is one command's confinement, spelled the same way whether the kernel
// applies it as a seatbelt profile or as a Landlock ruleset: which directories a write
// may land in, whether sockets are open, and how far the process may grow before the
// kernel stops it.
//
// The limits are kept here rather than assumed by whatever applies them because a
// ceiling nobody can see is indistinguishable from a bug: a build that dies with
// "cannot allocate memory" at 3 a.m. has to be explainable from the configuration.
type Confinement struct {
	// Mode is "workspace" or "strict". Only strict tries to refuse the network.
	Mode      string
	Workspace string
	TmpDir    string
	// AllowWrite names a directory outside the workspace that writes were granted
	// anyway, which is how a build cache or a checkout of a second repository joins in.
	AllowWrite []string
	AllowNet   bool

	// NoSeccomp turns the syscall denylist off. It exists as an escape hatch for
	// the case where a *kernel* bug makes one denied call load-bearing, not as a
	// knob to widen the sandbox from the config file: the filesystem, network and
	// resource gates are unaffected by it, and a confinement whose seccomp layer
	// could not be installed on a kernel that offers it is still a refusal.
	NoSeccomp bool

	// Namespaced says this process already lives in the private user and network
	// namespaces the network gate needs. It is a statement about what the caller
	// did, not a request: the namespaces cannot be created from here (see
	// NeedsNamespaces), so Confine refuses rather than assume they exist.
	Namespaced bool

	// NetGate picks which of strict mode's two network gates to use: "" (auto),
	// NetGateLandlock or NetGateNamespace. It exists because the two gates do not
	// carve the same hole. Landlock's TCP rules bind the process and refuse
	// everything TCP, loopback included, which is the tighter wall and the reason a
	// confined `npm test` cannot reach a database on 127.0.0.1. A private namespace
	// takes the *host's* network away and leaves loopback, which is what a dev
	// server or a local test database needs — and it is the only gate a kernel below
	// ABI 4 has. Picking namespace is a deliberate widening, so it is spelled out in
	// the configuration rather than guessed from the mode; picking a gate the kernel
	// cannot give is a refusal, not a silent swap for the other one.
	NetGate string

	// Zero means the default below. The defaults are deliberately generous: they are a
	// wall against a runaway loop, not a budget a normal toolchain runs close to.
	CPUSeconds   int
	AddressSpace int64
	FileSize     int64
	OpenFiles    int
	Procs        int
}

// The ceilings a confined command gets when the configuration says nothing. RLIMIT_AS
// is the one most likely to surprise: a JVM reserves several gigabytes of address space
// it never touches, so the wall has to sit above that or the sandbox looks broken.
const (
	defaultConfinementCPU       = 3600
	defaultConfinementAddress   = int64(16) << 30
	defaultConfinementFile      = int64(4) << 30
	defaultConfinementOpenFiles = 16384
	defaultConfinementProcs     = 4096
)

// The two names strict mode's network gate can be asked for by hand, plus the empty
// string that means "whichever one this kernel gives me". They are strings rather than
// an enum because they travel through a config file and a command-line flag, and a
// typo has to be readable as one.
const (
	NetGateLandlock  = "landlock"
	NetGateNamespace = "namespace"
)

// netGateIsKnown is the check that turns a typo into a refusal instead of a behaviour
// change: an unrecognised gate name falling back to "auto" would silently pick the other
// wall from under whoever asked for this one.
func netGateIsKnown(gate string) bool {
	switch gate {
	case "", "auto", NetGateLandlock, NetGateNamespace:
		return true
	}
	return false
}

// DefaultConfinement fills in the ceilings this mode was written with.
func DefaultConfinement(mode, workspace string, allowNet bool) Confinement {
	c := Confinement{
		Mode:         mode,
		Workspace:    workspace,
		TmpDir:       os.TempDir(),
		AllowNet:     allowNet,
		CPUSeconds:   defaultConfinementCPU,
		AddressSpace: defaultConfinementAddress,
		FileSize:     defaultConfinementFile,
		OpenFiles:    defaultConfinementOpenFiles,
		Procs:        defaultConfinementProcs,
	}
	if workspace != "" {
		// An empty workspace is left empty rather than absolutised: filepath.Abs("")
		// answers with the current directory, and a confinement that quietly decided the
		// server's own working directory was the boundary would be the widest sandbox
		// that ever looked like a narrow one.
		if abs, err := filepath.Abs(workspace); err == nil {
			c.Workspace = abs
		}
	}
	return c
}

// writable is every directory a confined command may write to, each spelled both as it
// was given and as the kernel resolves it. The second spelling is not decoration: a
// path that goes through a symlink is refused by a rule naming only the lexical path,
// which is how /tmp on macOS and a symlinked home directory both managed to look
// configured and behave broken.
func (c Confinement) writable() []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		for _, v := range []string{p, realPath(p)} {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	add(c.Workspace)
	for _, p := range c.AllowWrite {
		add(p)
	}
	for _, p := range []string{c.TmpDir, "/tmp", "/var/tmp"} {
		add(p)
	}
	return out
}

// deviceWrites is the one directory a confined command may write into besides the ones
// in writable(), and it is granted only the right to write to a file that is already
// there. The redirect `> /dev/null` is how a command throws output away, so refusing
// /dev outright breaks almost everything a build does; limiting the grant to that one
// right is what keeps it from also allowing nodes to be created there. This draws the
// same boundary the macOS profile draws with its regex over /dev, and draws it
// narrower: file-write* there is a wider door than WRITE_FILE here.
func (c Confinement) deviceWrites() []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range []string{"/dev", realPath("/dev")} {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// withDefaults is the confinement with the ceilings the mode was written with filled
// in, which is what lets the re-executed child be driven by flags alone: a ceiling it
// was not told about is a ceiling it would have to guess.
func (c Confinement) withDefaults() Confinement {
	d := DefaultConfinement(c.Mode, c.Workspace, c.AllowNet)
	c.TmpDir = d.TmpDir
	if c.CPUSeconds <= 0 {
		c.CPUSeconds = d.CPUSeconds
	}
	if c.AddressSpace <= 0 {
		c.AddressSpace = d.AddressSpace
	}
	if c.FileSize <= 0 {
		c.FileSize = d.FileSize
	}
	if c.OpenFiles <= 0 {
		c.OpenFiles = d.OpenFiles
	}
	if c.Procs <= 0 {
		c.Procs = d.Procs
	}
	if abs, err := filepath.Abs(c.Workspace); err == nil && c.Workspace != "" {
		c.Workspace = abs
	}
	if c.NetGate == "auto" {
		// "auto" is the spelling a config file may use to say the thing that the code
		// calls absence; keeping both alive past this point means every comparison has
		// to remember two ways of saying the same thing.
		c.NetGate = ""
	}
	return c
}

// ArgvFlags is the confinement spelled as the flags the re-executed child reads. Every
// ceiling is passed explicitly rather than left to the child's defaults, because two
// copies of the same default drift the moment one of them is edited.
func (c Confinement) ArgvFlags() []string {
	flags := []string{"--mode", c.Mode, "--workspace", c.Workspace}
	for _, p := range c.AllowWrite {
		flags = append(flags, "--allow-write", p)
	}
	if c.AllowNet {
		flags = append(flags, "--net")
	}
	if c.NoSeccomp {
		flags = append(flags, "--no-seccomp")
	}
	if c.NetGate != "" {
		flags = append(flags, "--net-gate", c.NetGate)
	}
	flags = append(flags,
		"--cpu", strconv.Itoa(c.CPUSeconds),
		"--address-space", strconv.FormatInt(c.AddressSpace, 10),
		"--file-size", strconv.FormatInt(c.FileSize, 10),
		"--open-files", strconv.Itoa(c.OpenFiles),
		"--procs", strconv.Itoa(c.Procs),
	)
	return flags
}

// The Landlock access bits, written as the kernel uapi numbers them. They live in this
// file rather than coming from golang.org/x/sys/unix because which rights belong to
// which ABI is arithmetic, not a syscall, and the table needs to be testable on the
// machine where it was written.
const (
	landlockFSExecute     = 1 << 0
	landlockFSWriteFile   = 1 << 1
	landlockFSReadFile    = 1 << 2
	landlockFSReadDir     = 1 << 3
	landlockFSRemoveDir   = 1 << 4
	landlockFSRemoveFile  = 1 << 5
	landlockFSMakeChar    = 1 << 6
	landlockFSMakeDir     = 1 << 7
	landlockFSMakeReg     = 1 << 8
	landlockFSMakeSock    = 1 << 9
	landlockFSMakeFIFO    = 1 << 10
	landlockFSMakeBlock   = 1 << 11
	landlockFSMakeSym     = 1 << 12
	landlockFSRefer       = 1 << 13
	landlockFSTruncate    = 1 << 14
	landlockFSIoctlDev    = 1 << 15
	landlockNetBindTCP    = 1 << 0
	landlockNetConnectTCP = 1 << 1

	// landlockRulePathBeneath and landlockRuleNetTCP are the two rule types there are.
	// A path rule carries only an access mask and an opened directory fd: Landlock
	// never follows a symlink or a mount when it checks one, which is exactly why
	// writable() has to hand out the resolved path as its own rule rather than trust
	// the lexical one.
	landlockRulePathBeneath = 1
	landlockRuleNetTCP      = 2
)

// landlockWritesV1 is every write-shaped right the first Landlock ABI knows about.
// Reads and execution are absent on purpose: a confined build still has to read
// /usr/include and run /bin/sh, and a right that is *handled* but unruled is refused
// everywhere, which would turn the sandbox into a machine nothing can compile on.
const landlockWritesV1 = landlockFSWriteFile |
	landlockFSRemoveDir | landlockFSRemoveFile |
	landlockFSMakeChar | landlockFSMakeDir | landlockFSMakeReg |
	landlockFSMakeSock | landlockFSMakeFIFO

// handledFS is what a ruleset on this kernel ABI should restrict. Each ABI added
// write-shaped rights, and asking for one the kernel does not know is an error rather
// than a no-op, so the set has to be cut to the version the kernel reports.
//
// The two additions worth naming: ABI 2 brought the making of block devices and
// symlinks and REFER, which is the right a rename or hard link across directories
// needs (without it, `mv a b` out of the workspace is simply allowed). ABI 3 brought
// TRUNCATE, and a shell redirect that truncates a file `> /etc/hosts` does not write to
// it in the sense ABI 1 understands.
func handledFS(abi int) uint64 {
	switch {
	case abi <= 0:
		return 0
	case abi == 1:
		return landlockWritesV1
	case abi == 2:
		return landlockWritesV1 | landlockFSMakeBlock | landlockFSMakeSym | landlockFSRefer
	default:
		// ABI 3 adds TRUNCATE; ABI 4 adds IOCTL_DEV, which is left unhandled because a
		// terminal is driven by ioctl on /dev/tty and restricting it would make a
		// confined command non-interactive for no safety gain.
		return landlockWritesV1 | landlockFSMakeBlock | landlockFSMakeSym | landlockFSRefer | landlockFSTruncate
	}
}

// handledNet is the second gate on the network. TCP rights only exist from ABI 4, and
// on an older kernel the private network namespace is the only thing refusing sockets,
// which is why strict mode needs one of the two rather than both optionally.
func handledNet(abi int) uint64 {
	if abi >= 4 {
		return landlockNetBindTCP | landlockNetConnectTCP
	}
	return 0
}

// rulesetAttrSize is how many bytes of struct landlock_ruleset_attr the given ABI
// understands. The kernel rejects a size it has not seen for that ABI, so the
// attribute is written out by hand and truncated to exactly this.
func rulesetAttrSize(abi int) int {
	switch {
	case abi <= 0:
		return 0
	case abi <= 3:
		return 8 // supported_access_fs
	case abi == 4:
		return 16 // + supported_access_net
	default:
		return 24 // + scopes
	}
}

// ConfinementProbe is what this kernel was found to offer, read once when a sandbox is
// built so that the answer to "is this confined?" is a fact rather than an experiment.
type ConfinementProbe struct {
	// LandlockABI is 0 when the syscall is refused, which on a kernel older than 5.13
	// is a plain ENOSYS.
	LandlockABI    int  `json:"landlockAbi"`
	Landlock       bool `json:"landlock"`
	UserNamespaces bool `json:"userNamespaces"`
	// Seccomp is whether this kernel was found to offer the syscall-filter layer at
	// all (the proc file that carries the action names only exists when CONFIG_SECCOMP
	// is compiled in). It gates a promise the other fields gate differently: absence
	// is reported, not refused, because fs/net/resource still confine — but a filter
	// the kernel *could* install and refuses to is an error, not a report.
	Seccomp bool `json:"seccomp"`
	// The ceilings already in force on this process. A negative one means it was not
	// read, which is what a platform without these limits reports — kept distinct from
	// zero, which would mean the process may allocate nothing at all.
	AddressSpace int64  `json:"addressSpaceBytes"`
	Procs        int64  `json:"procs"`
	OpenFiles    int64  `json:"openFiles"`
	Reason       string `json:"reason,omitempty"`
}

// NeedsNetworkGate is whether this confinement has to refuse sockets, which only
// "strict" ever tries to do.
func (c Confinement) NeedsNetworkGate() bool {
	return !c.AllowNet && c.Mode == "strict"
}

// asksForNamespaceGate is whether the gate was named rather than left to the kernel:
// namespace, and nothing else, is the one that keeps loopback usable.
func (c Confinement) asksForNamespaceGate() bool {
	return c.NeedsNetworkGate() && c.NetGate == NetGateNamespace
}

// netHandled is the network mask this confinement wants in the Landlock ruleset. It is
// zero in two different situations that must not be conflated by the caller: nothing
// needs refusing (the mode is workspace, or `--net` opened it), and the gate was asked
// for somewhere else (namespace). The second one matters on its own: a handled-but-
// unruled right is refused everywhere by Landlock, so naming the namespace gate on an
// ABI 4 kernel while still handing the ruleset the TCP rights would give back exactly the
// loopback hole the caller was trying to keep.
func (c Confinement) netHandled(abi int) uint64 {
	if !c.NeedsNetworkGate() || c.NetGate == NetGateNamespace {
		return 0
	}
	return handledNet(abi)
}

// NeedsNamespaces is whether the network gate has to come from a private user and
// network namespace rather than from Landlock.
//
// Landlock's TCP rules are the better gate when the kernel has them: they bind the
// process itself and they refuse loopback too, which a namespace cannot do (a namespace
// has to leave loopback reachable or every local database and dev server breaks). A
// namespace is therefore the fallback for a kernel older than ABI 4 — unless the caller
// named it, which is how a workspace that needs localhost keeps working on a new kernel.
//
// It also has to be created by the *parent*, with clone(2) and CLONE_NEWUSER: unshare(2)
// refuses CLONE_NEWUSER from a multithreaded process with EINVAL, and a Go program is
// always multithreaded. That is why this is a question the caller asks before the
// confinement runs, not something Confine does for itself.
func (c Confinement) NeedsNamespaces(probe ConfinementProbe) bool {
	if !c.NeedsNetworkGate() || !probe.UserNamespaces {
		return false
	}
	switch c.NetGate {
	case NetGateNamespace:
		return true
	case NetGateLandlock:
		// A kernel that cannot give the named gate is answered by confinementRefusal,
		// not by cloning a namespace nobody asked for: booting the fallback first would
		// make the refusal arrive from inside a private network instead of from the
		// sentence that explains it.
		return false
	}
	return handledNet(probe.LandlockABI) == 0
}

// confinementRefusal is why this kernel cannot apply the confinement, or "" when it
// can. The filesystem half has no substitute: without Landlock the writes would be
// refused by nobody, so a request for confinement is answered with a refusal rather
// than with rlimits and a hopeful comment.
//
// The network half does have two independent ways to be applied, and either is enough.
// Saying so is what keeps strict mode honest on a kernel that gives one and not the
// other — and having neither is a refusal, not "strict minus the sockets".
func confinementRefusal(probe ConfinementProbe, c Confinement) string {
	if c.Workspace == "" {
		return "there is no workspace directory to allow writes to"
	}
	if !netGateIsKnown(c.NetGate) {
		// A name this program does not know must not become "auto": whoever wrote it
		// asked for a specific wall, and the answer they get has to be that the wall is
		// not here, not a different wall with the same exit status.
		return "sandboxNetGate is " + strconv.Quote(c.NetGate) +
			", and the only gates there are is auto, " + NetGateLandlock + " and " + NetGateNamespace
	}
	if !probe.Landlock {
		if probe.Reason != "" {
			return probe.Reason
		}
		return "Landlock is not available, and writes outside the workspace would be refused by nobody"
	}
	if c.NeedsNetworkGate() {
		have := handledNet(probe.LandlockABI) != 0
		switch c.NetGate {
		case NetGateNamespace:
			if !probe.UserNamespaces {
				return "strict mode was told to gate the network with a private namespace, and this kernel " +
					"does not allow unprivileged user namespaces"
			}
		case NetGateLandlock:
			if !have {
				return "strict mode was told to gate the network with Landlock's TCP rules, and Landlock ABI " +
					strconv.Itoa(probe.LandlockABI) + " does not have them (they need kernel 6.7+)"
			}
		default:
			if !probe.UserNamespaces && !have {
				return "strict mode has to refuse sockets: this kernel offers neither a user and network namespace (ABI " +
					strconv.Itoa(probe.LandlockABI) + " Landlock has no TCP rules)"
			}
		}
	}
	return ""
}

// realPath resolves p the way the kernel will reach it, or "" when it cannot be
// resolved. A path that does not exist yet is not a mistake, so its absence is not an
// error: only the lexical spelling of it can be ruled, and the rule is still useful.
func realPath(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return ""
}
