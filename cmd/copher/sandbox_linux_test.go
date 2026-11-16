//go:build linux

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"copher/internal/shell"
	"copher/internal/testenv"
)

// These run the sandbox subcommand of the test binary itself: the confinement is applied
// by re-executing the program, so the only way to test it is to be a program that has
// that subcommand. Package main is the one place in the repository that does.
func sandboxCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exec.Command(self, append([]string{"sandbox"}, args...)...)
}

func probeSandbox(t *testing.T) shell.ConfinementProbe {
	t.Helper()
	out, err := sandboxCommand(t, "--probe").CombinedOutput()
	if err != nil {
		t.Fatalf("copher sandbox --probe: %v: %s", err, out)
	}
	var p shell.ConfinementProbe
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("the probe is not the JSON a caller can branch on: %v: %s", err, out)
	}
	return p
}

// The probe is what decides whether a session promises confinement at all, so it has to
// answer with the facts a kernel reports rather than with an opinion: the ABI number is
// the thing that decides which rights a ruleset may handle.
func TestSandboxProbeReportsTheKernel(t *testing.T) {
	p := probeSandbox(t)
	if p.Landlock != (p.LandlockABI > 0) {
		t.Fatalf("Landlock = %v with ABI %d, and one of those is a lie", p.Landlock, p.LandlockABI)
	}
	if p.Landlock && p.Reason != "" {
		t.Fatalf("a kernel with Landlock reported a refusal: %q", p.Reason)
	}
	if p.AddressSpace == 0 || p.OpenFiles == 0 {
		t.Fatalf("the ceilings already in force were not read: %+v", p)
	}
}

// The point of the whole feature: the kernel refuses the write, not the tool. Everything
// else about a sandbox is bookkeeping.
func TestSandboxRefusesWritesOutsideTheWorkspace(t *testing.T) {
	p := probeSandbox(t)
	if !p.Landlock {
		testenv.Skip(t, "this kernel has no Landlock ("+p.Reason+")", "confinement of a real command outside the workspace")
	}
	touch, err := exec.LookPath("touch")
	if err != nil {
		testenv.Skip(t, "there is no touch to confine", "the write this probe would have checked")
	}
	workspace := t.TempDir()
	// The other directory cannot be another temporary one: /tmp and /var/tmp are allowed
	// by the confinement on purpose, so a refusal there would be a refusal of the wrong
	// thing. The home directory is where a stray write actually hurts.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, ".copher-sandbox-probe")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(outside) })

	// First prove the probe directory is writable at all, so a refusal below means the
	// confinement worked rather than that something else is read-only.
	free := filepath.Join(outside, "free")
	if out, err := exec.Command(touch, free).CombinedOutput(); err != nil {
		testenv.Skip(t, "cannot write outside the workspace even unconfined: "+string(out),
			"the denial this probe would have checked")
	}

	inside := filepath.Join(workspace, "allowed")
	if out, err := sandboxCommand(t, "--workspace", workspace, "--", touch, inside).CombinedOutput(); err != nil {
		t.Fatalf("a write inside the workspace was refused: %v: %s", err, out)
	}

	confined := filepath.Join(outside, "confined")
	out, err := sandboxCommand(t, "--workspace", workspace, "--", touch, confined).CombinedOutput()
	if err == nil {
		t.Fatalf("the confined command wrote outside the workspace: %s", out)
	}
	if _, statErr := os.Stat(confined); statErr == nil {
		t.Fatal("the file exists, so the write was not refused")
	}
	// The refusal has to reach the caller as a complaint, not as a bare exit status: an
	// unexplained failure is indistinguishable from a command that was never confined.
	if msg := string(out); msg == "" {
		t.Fatal("the confined command failed without saying anything")
	}

	// /dev is ruled as one directory with the write-to-an-existing-file right, which is
	// what the usual redirect needs. Losing it would break every build tool that has ever
	// piped noise away, so it is part of the contract rather than a concession.
	if out, err := sandboxCommand(t, "--workspace", workspace, "--", "/bin/sh", "-c",
		"echo thrown away > /dev/null").CombinedOutput(); err != nil {
		t.Fatalf("the confined command could not redirect to /dev/null: %v: %s", err, out)
	}
}

// A ceiling nobody can see is indistinguishable from a bug, so the limits have to be
// readable from inside the confined process — and a shell that answers "unlimited" is
// what a sandbox that did nothing looks like.
func TestSandboxTightensTheResourceCeilings(t *testing.T) {
	p := probeSandbox(t)
	if !p.Landlock {
		testenv.Skip(t, "this kernel has no Landlock ("+p.Reason+")", "the ceilings a confined command runs under")
	}
	workspace := t.TempDir()
	const (
		addressSpace = int64(2) << 30
		cpuSeconds   = 1234
		procs        = 1000
	)
	out, err := sandboxCommand(t, "--workspace", workspace,
		"--address-space", itoa(addressSpace), "--cpu", itoa(cpuSeconds), "--procs", itoa(procs),
		"--", "/bin/sh", "-c", "ulimit -v; ulimit -u; ulimit -t").CombinedOutput()
	if err != nil {
		t.Fatalf("a confined command could not read its own ceilings: %v: %s", err, out)
	}
	var got []int64
	for _, line := range splitLines(string(out)) {
		if line == "" {
			continue
		}
		got = append(got, numberOr(line, -1))
	}
	if len(got) != 3 {
		t.Fatalf("ulimit said:\n%s", out)
	}
	// The shell reports RLIMIT_AS in kilobytes. What matters is that a number came back
	// at all and that it is not above what was asked: a soft limit the caller already had
	// is allowed to be lower, and clamping to it is the documented behaviour rather than a
	// failure of the ceiling.
	if as := got[0]; as <= 0 || as > addressSpace/1024 {
		t.Fatalf("address space ceiling = %d KB, want a finite bound at or below %d", as, addressSpace/1024)
	}
	if procsGot := got[1]; procsGot <= 0 || procsGot > procs {
		t.Fatalf("process ceiling = %d, want a finite bound at or below %d", procsGot, procs)
	}
	if cpu := got[2]; cpu <= 0 || cpu > cpuSeconds {
		t.Fatalf("CPU ceiling = %d, want a finite bound at or below %d", cpu, cpuSeconds)
	}
}

// Strict mode's promise is that a socket is refused, and on a kernel with Landlock ABI 4
// that promise has no local exception: the TCP rules bind the process, and an address like
// 127.0.0.1 is not one of the things they can carve out. The pair of assertions below is
// what makes that readable — the same bind, refused under strict and allowed under
// `--net`, so a failure can never be "this machine does not let you bind anyway".
func TestSandboxStrictRefusesSockets(t *testing.T) {
	p := probeSandbox(t)
	if !p.Landlock || p.LandlockABI < 4 {
		testenv.Skip(t, "the network gate here is the private namespace, not Landlock's TCP rules",
			"loopback is expected to work under the namespace leg and needs a kernel where that leg runs")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "there is no python3 to confine", "the bind this probe would have checked")
	}
	workspace := t.TempDir()
	const script = `import socket; socket.socket().bind(("127.0.0.1", 0)); print("BOUND")`

	out, err := sandboxCommand(t, "--mode", "strict", "--workspace", workspace, "--", py, "-c", script).CombinedOutput()
	if err == nil || strings.Contains(string(out), "BOUND") {
		t.Fatalf("strict mode let a socket be bound: %v: %s", err, out)
	}
	if msg := strings.TrimSpace(string(out)); msg == "" {
		t.Fatal("the refusal reached the caller as a bare exit status")
	}

	if out, err := sandboxCommand(t, "--mode", "strict", "--net", "--workspace", workspace, "--", py, "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("--net did not open the gate it names: %v: %s", err, out)
	}
}

// Naming the gate turns "whichever wall the kernel gives" into a contract with the
// configuration, and the contract is testable in three places without needing two
// kernels: an unknown name must not confine; `landlock` on a kernel that lacks its TCP
// rules must refuse rather than quietly become the namespace leg; and `namespace` on a
// kernel that gives it must keep loopback *usable* — the one property the Landlock gate
// cannot offer, which is the only reason anyone names it.
//
// Each promise is a subtest because they fail differently per machine: on Ubuntu 24.04
// the two refusal branches pass while the loopback branch has to report the kernel's
// own policy, and a single SKIP over the whole test would erase the evidence the
// refusals produced.
func TestSandboxNetGateChoice(t *testing.T) {
	p := probeSandbox(t)
	if !p.Landlock {
		testenv.Skip(t, "this kernel has no Landlock", "a confinement to ask about gates")
	}
	workspace := t.TempDir()

	t.Run("unknown gate is refused by name", func(t *testing.T) {
		sentinel := filepath.Join(workspace, "typo_ran")
		out, err := sandboxCommand(t, "--mode", "strict", "--workspace", workspace, "--net-gate", "namespac",
			"--", "/bin/sh", "-c", "touch "+sentinel).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "sandboxNetGate") {
			t.Fatalf("an unknown gate name was not refused by name: %v: %s", err, out)
		}
		if _, statErr := os.Stat(sentinel); statErr == nil {
			t.Fatal("the command ran under a gate that does not exist")
		}
	})

	t.Run("named landlock gate is obeyed or refused as named", func(t *testing.T) {
		if p.LandlockABI >= 4 {
			// Naming a gate the kernel *can* give must be obeyed as named: on ABI ≥ 4 the
			// landlock gate has to build the same wall `auto` builds, loopback refusal
			// included — that is this leg's signature and the reason it is ever named.
			py, lookErr := exec.LookPath("python3")
			if lookErr != nil {
				testenv.Skip(t, "there is no python3 to confine", "the loopback bind this gate refuses")
			}
			const bind = `import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print("BOUND")`
			if out, err := sandboxCommand(t, "--mode", "strict", "--workspace", workspace,
				"--net-gate", "landlock", "--", py, "-c", bind).CombinedOutput(); err == nil {
				t.Fatalf("the named landlock gate let a loopback bind through on ABI %d: %s", p.LandlockABI, out)
			}
			return
		}
		// Asking for Landlock's rules on a kernel that does not have them is a refusal
		// that says what is missing — not a namespace the caller did not ask for.
		sentinel := filepath.Join(workspace, "landlock_ran")
		out, err := sandboxCommand(t, "--mode", "strict", "--workspace", workspace, "--net-gate", "landlock",
			"--", "/bin/sh", "-c", "touch "+sentinel).CombinedOutput()
		if err == nil {
			t.Fatalf("the landlock gate ran on ABI %d, which has no TCP rules: %s", p.LandlockABI, out)
		}
		if !strings.Contains(string(out), "6.7") {
			t.Fatalf("refusal does not say what the kernel lacks: %s", out)
		}
		if _, statErr := os.Stat(sentinel); statErr == nil {
			t.Fatal("the refused landlock gate ran the command anyway")
		}
	})

	t.Run("named namespace gate keeps loopback usable", func(t *testing.T) {
		// The namespace gate's probe runs on *every* ABI. The machine this leg exists for —
		// ABI 1..3 with unrestricted userns, Ubuntu 22.04 or Debian 12 — must not be able to
		// pass this branch by skipping it, because on that kernel the namespace leg is the
		// default wall, not an opt-in curiosity. Loopback stays reachable even where the same
		// kernel *could* have refused it through Landlock. Where kernel policy raises the
		// namespace but forbids raising loopback inside it (Ubuntu 24.04's
		// unprivileged_userns AppArmor profile), the wrapper's honest refusal is the correct
		// ending and the branch reports the environment rather than pretending.
		if !p.UserNamespaces {
			testenv.Skip(t, "this kernel forbids unprivileged namespaces, and the wrapper refuses the gate it was named",
				"loopback through the namespace leg")
		}
		py, lookErr := exec.LookPath("python3")
		if lookErr != nil {
			testenv.Skip(t, "there is no python3 to confine", "the loopback bind this gate exists to allow")
		}
		const bind = `import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); s.listen(1); print("BOUND")`
		out, err := sandboxCommand(t, "--mode", "strict", "--workspace", workspace, "--net-gate", "namespace",
			"--", py, "-c", bind).CombinedOutput()
		msg := strings.TrimSpace(string(out))
		if err != nil {
			if strings.Contains(msg, "namespace") || strings.Contains(msg, "loopback") ||
				strings.Contains(msg, "Operation not permitted") {
				testenv.Skip(t, "this kernel's own policy forbids the private namespace the gate needs: "+lastLine(msg),
					"loopback through the namespace leg")
			}
			t.Fatalf("--net-gate namespace refused for a reason that is not the namespace: %s", msg)
		}
		if !strings.Contains(msg, "BOUND") {
			t.Fatalf("the namespace gate ran the bind probe without saying it worked: %s", msg)
		}
	})
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return strings.TrimSpace(s)
}

// The wrapper is a program like any other: given no command it has to say so and refuse,
// because a sandbox that exits 0 while confining nothing is what a silent fallback looks
// like from the outside.
func TestSandboxWithoutAProgramRefuses(t *testing.T) {
	if err := sandboxCommand(t, "--workspace", t.TempDir()).Run(); err == nil {
		t.Fatal("the wrapper succeeded with no program to confine")
	}
}

// The seccomp layer is tested the way the other gates are: the kernel refuses the
// call, not the tool. `unshare` is the chosen probe because it has exactly one job —
// create a namespace, the first denied syscall — and the sandbox's own namespace work
// (strict mode only) does not pass through the filter: seccomp is installed after the
// namespaces, immediately before the exec, so only the exec'd program is under it.
//
// The flag spelling carries real weight. util-linux's `-u` unshares the *UTS*
// namespace, which an unprivileged process cannot do anyway — the kernel's own
// permission check would refuse it and the test would credit seccomp with someone
// else's wall. `-U` is the user namespace, and it is used *without* `-r`: mapping ids
// writes /proc/self/uid_map, and Landlock would then be a second candidate for the
// refusal. What is left is a call that only the filter can be breaking.
func TestSandboxRefusesDeniedSyscalls(t *testing.T) {
	p := probeSandbox(t)
	if !p.Landlock {
		testenv.Skip(t, "this kernel has no Landlock, so workspace confinement refuses to run at all",
			"the seccomp filter layered onto it")
	}
	if !p.Seccomp {
		testenv.Skip(t, "this kernel has no seccomp (/proc/sys/kernel/seccomp/actions_avail is absent)",
			"the syscall denylist")
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		testenv.Skip(t, "there is no unshare to confine", "the denied syscall")
	}
	workspace := t.TempDir()

	// First prove the call is reachable unconfined, so a refusal below means the
	// filter worked rather than that this container forbids namespaces anyway.
	if out, err := exec.Command(unshare, "-U", "true").CombinedOutput(); err != nil {
		testenv.Skip(t, "unshare -U fails even unconfined: "+strings.TrimSpace(string(out)),
			"the baseline the filter is supposed to break")
	}

	run := func(extra ...string) (string, error) {
		args := append([]string{"--mode", "workspace", "--workspace", workspace}, extra...)
		args = append(args, "--", unshare, "-U", "true")
		out, err := sandboxCommand(t, args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}

	if out, err := run(); err == nil {
		t.Fatalf("the confined unshare succeeded; the seccomp filter refused nothing: %s", out)
	} else if !strings.Contains(strings.ToLower(out), "operation not permitted") {
		t.Fatalf("unshare was refused by something other than the filter (%v): %s", err, out)
	}

	// The escape hatch has to actually open the gate it claims to, otherwise
	// `--no-seccomp` is a comment in a flag table and a toolchain load-bearing on a
	// kernel bug has no way to run confined-but-executing. The other gates are
	// untouched by the flag, which is the promise the flag's own text makes.
	if out, err := run("--no-seccomp"); err != nil {
		t.Fatalf("--no-seccomp did not restore the denied call to its unconfined behavior: %v: %s", err, out)
	}
}

// The probe above can only measure the filter on a machine that lets the call through
// unconfined; a kernel policy that already forbids namespaces — Ubuntu 24.04's AppArmor
// `unprivileged_userns` profile — leaves nothing to compare against, and saying "refused"
// then would be claiming someone else's wall. This one needs no privileged call at all:
// /proc/self/status is the kernel's own answer about what is attached to the reading
// process, and mode 2 is only there because the sandbox put a filter on the program that
// exec'd. It is also the assertion that survives `--no-seccomp`, where it has to be absent.
func TestSandboxAttachesTheFilterToTheProgram(t *testing.T) {
	p := probeSandbox(t)
	if !p.Seccomp {
		testenv.Skip(t, "this kernel reports no seccomp at all", "a filter to attach")
	}
	workspace := t.TempDir()
	status := func(extra ...string) string {
		t.Helper()
		args := append([]string{"--mode", "workspace", "--workspace", workspace}, extra...)
		out, err := sandboxCommand(t, append(args, "--", "sh", "-c",
			"grep '^Seccomp:' /proc/self/status")...).CombinedOutput()
		if err != nil {
			t.Fatalf("confining a grep of /proc/self/status: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := status(); !strings.HasSuffix(got, "2") {
		t.Fatalf("the confined program is not in seccomp filter mode, it says %q — 0 is no filter, 1 is the old strict mode", got)
	}
	if got := status("--no-seccomp"); strings.HasSuffix(got, "2") {
		t.Fatalf("--no-seccomp left the filter attached, so the escape hatch is a comment: %q", got)
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// numberOr reads the digits of an ulimit answer and reports the fallback for a word like
// "unlimited", which is the answer this test exists to catch.
func numberOr(s string, fallback int64) int64 {
	var n int64
	digits := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			continue
		}
		n = n*10 + int64(r-'0')
		digits++
	}
	if digits == 0 {
		return fallback
	}
	return n
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
