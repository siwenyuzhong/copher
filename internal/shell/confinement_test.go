package shell

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Which rights a ruleset handles is the whole shape of the boundary, and it has to be
// derived from the ABI the kernel reports: asking a 5.13 kernel for a right it does not
// know is a refused syscall rather than an ignored wish, and a refused ruleset is a
// command that runs unconfined.
func TestHandledAccessFollowsTheKernelABI(t *testing.T) {
	if got := handledFS(0); got != 0 {
		t.Fatalf("a kernel without Landlock was handed %d rights to handle", got)
	}
	v1 := handledFS(1)
	if v1&landlockFSWriteFile == 0 {
		t.Fatal("ABI 1 does not restrict writes, which is the entire point")
	}
	if v1&landlockFSTruncate != 0 {
		t.Fatal("ABI 1 was asked to handle TRUNCATE, a right that ABI does not have")
	}
	if v1&landlockFSMakeBlock != 0 || v1&landlockFSRefer != 0 {
		t.Fatal("ABI 1 was asked to handle rights from ABI 2")
	}
	// Without REFER, a rename or a hard link out of the workspace is not covered by the
	// rule at all: `mv secret /tmp/elsewhere` is exactly the write the sandbox is for.
	if handledFS(2)&landlockFSRefer == 0 {
		t.Fatal("ABI 2 has REFER and the ruleset did not take it")
	}
	// A shell redirect truncates a file it never opens for writing, so a ruleset without
	// TRUNCATE lets `> /etc/hosts` through.
	if handledFS(3)&landlockFSTruncate == 0 {
		t.Fatal("ABI 3 has TRUNCATE and the ruleset did not take it")
	}
	if handledFS(4)&landlockFSIoctlDev != 0 {
		t.Fatal("ioctl is how a terminal is driven: handling it would make a confined command non-interactive for no safety gain")
	}
	for _, abi := range []int{1, 2, 3, 4, 5, 6} {
		if got := handledFS(abi) & (landlockFSReadFile | landlockFSReadDir | landlockFSExecute); got != 0 {
			t.Fatalf("ABI %d refuses reads or execution (%b), so nothing could compile", abi, got)
		}
		// A kernel newer than anything this table knows still gets the newest set it has
		// rather than an empty one: the confinement should not quietly disappear.
		if abi > 3 && handledFS(abi) != handledFS(3) {
			t.Fatalf("ABI %d handled a different set than ABI 3", abi)
		}
	}
	if got := handledNet(3); got != 0 {
		t.Fatalf("ABI %d has no TCP rights and the ruleset asked for %b", 3, got)
	}
	if got := handledNet(4); got != landlockNetBindTCP|landlockNetConnectTCP {
		t.Fatalf("ABI 4 should refuse both directions of TCP, got %b", got)
	}
}

// The ruleset attribute is written by hand, and the kernel checks its size against the
// ABI: too long is a refusal.
func TestRulesetAttributeIsTheSizeTheKernelExpects(t *testing.T) {
	for _, tc := range []struct {
		abi  int
		size int
	}{{0, 0}, {1, 8}, {2, 8}, {3, 8}, {4, 16}, {5, 24}, {6, 24}} {
		if got := rulesetAttrSize(tc.abi); got != tc.size {
			t.Errorf("ABI %d: size = %d, want %d", tc.abi, got, tc.size)
		}
	}
}

// A path that reaches the workspace through a symlink has to be ruled twice, once as it
// was written and once as the kernel resolves it: Landlock never follows a link when it
// checks a rule, so naming only the lexical path is how a configured sandbox ends up
// refusing the directory it was pointing at.
func TestWritableNamesBothSpellings(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfinement("workspace", link, false)
	c.AllowWrite = []string{filepath.Join(dir, "does-not-exist")}
	got := c.writable()
	if !contains(got, link) {
		t.Fatalf("%q is missing from %v", link, got)
	}
	// The resolved form is what the kernel reaches the workspace by. It is compared to
	// realPath rather than to the directory that was created, because on macOS the
	// temporary root itself is a symlink and both answers are honest about that.
	if real := realPath(link); real != "" && !contains(got, real) {
		t.Fatalf("the resolved form of the workspace (%q) is missing from %v", real, got)
	}
	if !contains(got, "/tmp") {
		t.Fatalf("a confined command cannot use /tmp: %v", got)
	}
	seen := map[string]bool{}
	for _, p := range got {
		if seen[p] {
			t.Fatalf("%q was ruled twice in %v", p, got)
		}
		seen[p] = true
	}
	// A path that is not there yet is not a reason to refuse to confine: it simply has
	// no resolved form to rule.
	if !contains(got, filepath.Join(dir, "does-not-exist")) {
		t.Fatalf("the allow-write path was dropped for not existing: %v", got)
	}
	for _, p := range got {
		if strings.Contains(p, "does-not-exist") {
			continue
		}
		if real := realPath(p); real != "" && !contains(got, real) {
			t.Fatalf("%q was ruled without the path the kernel reaches it by (%q)", p, real)
		}
	}
}

func TestDeviceWritesIsOneDirectoryNotAList(t *testing.T) {
	c := DefaultConfinement("workspace", t.TempDir(), false)
	got := c.deviceWrites()
	if len(got) == 0 {
		t.Fatal("/dev is not writable anywhere, so `> /dev/null` fails and every build tool complains")
	}
	for _, p := range got {
		if filepath.Clean(p) != "/dev" {
			t.Fatalf("%q: the device allowance is one directory, not a list of nodes (null and friends are below it)", p)
		}
	}
}

// The re-executed child is driven by flags alone, so a ceiling it was not told about is a
// ceiling it would have to guess — and two copies of a default drift apart the moment one
// of them is edited.
func TestArgvFlagsCarryEveryCeiling(t *testing.T) {
	c := DefaultConfinement("strict", "/work", false)
	c.AllowWrite = []string{"/cache"}
	flags := c.ArgvFlags()
	for _, want := range []string{"--mode", "strict", "--workspace", "/work", "--allow-write", "/cache",
		"--cpu", "--address-space", "--file-size", "--open-files", "--procs"} {
		if !contains(flags, want) {
			t.Fatalf("%q is missing from %v", want, flags)
		}
	}
	if contains(flags, "--net") {
		t.Fatal("strict mode asked for the network to be refused and the flag says otherwise")
	}
	net := DefaultConfinement("strict", "/work", true).ArgvFlags()
	if !contains(net, "--net") {
		t.Fatalf("sandboxAllowNetwork was lost on the way to the child: %v", net)
	}
}

func TestWithDefaultsKeepsWhatItWasTold(t *testing.T) {
	c := Confinement{Mode: "workspace", Workspace: t.TempDir(), CPUSeconds: 7}.withDefaults()
	if c.CPUSeconds != 7 {
		t.Fatalf("CPU ceiling = %d, want the 7 that was given", c.CPUSeconds)
	}
	if c.AddressSpace != defaultConfinementAddress || c.Procs != defaultConfinementProcs {
		t.Fatalf("untouched ceilings = %d/%d, want the defaults", c.AddressSpace, c.Procs)
	}
	if !filepath.IsAbs(c.Workspace) {
		t.Fatalf("workspace %q is not absolute, so the child would resolve it somewhere else", c.Workspace)
	}
}

// The refusal is the only answer a user gets for a sandbox that cannot be built, so it
// has to name the thing that is missing rather than the category.
func TestConfinementRefusalSaysWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	base := DefaultConfinement("workspace", dir, false)
	probe := ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}
	if got := confinementRefusal(probe, base); got != "" {
		t.Fatalf("a kernel that can do everything was refused: %q", got)
	}
	if got := confinementRefusal(probe, DefaultConfinement("workspace", "", false)); !strings.Contains(got, "workspace") {
		t.Fatalf("empty workspace = %q", got)
	}
	noLandlock := ConfinementProbe{}
	if got := confinementRefusal(noLandlock, base); !strings.Contains(got, "Landlock") {
		t.Fatalf("without Landlock = %q, want it to name the kernel feature", got)
	}
	// The filesystem half has no substitute. Everything else being unavailable is what
	// makes a refusal honest rather than a weaker promise.
	if got := confinementRefusal(ConfinementProbe{}, base); got == "" {
		t.Fatal("a kernel with nothing was accepted")
	}
	// Strict mode promises something about sockets, and it has two independent ways to
	// keep that promise. Having neither is a refusal; having either is not.
	strict := DefaultConfinement("strict", dir, false)
	if !strict.NeedsNetworkGate() {
		t.Fatal("strict mode does not think it has to refuse sockets")
	}
	if DefaultConfinement("workspace", dir, false).NeedsNetworkGate() {
		t.Fatal("workspace mode promised the network away")
	}
	if DefaultConfinement("strict", dir, true).NeedsNetworkGate() {
		t.Fatal("sandboxAllowNetwork was ignored")
	}
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 3}, strict); got == "" {
		t.Fatal("an ABI 3 kernel with no user namespaces cannot refuse sockets and said nothing")
	} else if !strings.Contains(got, "socket") {
		t.Fatalf("refusal = %q, want it to say what strict mode cannot keep", got)
	}
	// Either gate alone is enough, and saying so is what keeps strict mode usable on the
	// kernels that give one and not the other.
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4}, strict); got != "" {
		t.Fatalf("Landlock's TCP rules are a confinement: %q", got)
	}
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 1, UserNamespaces: true}, strict); got != "" {
		t.Fatalf("a private network namespace is a confinement: %q", got)
	}
}

// Which leg carries the network gate decides what the confinement has to ask of its
// caller, and the two are not interchangeable. Landlock's TCP rules bind the process and
// refuse loopback with everything else; a namespace is what leaves loopback usable on an
// older kernel, and it cannot be made from inside a running Go program at all
// (unshare(CLONE_NEWUSER) answers EINVAL to a multithreaded caller). So the namespace is
// asked for only when Landlock cannot do the job — and then it *has* to be asked for.
func TestNamespacesAreOnlyTheFallback(t *testing.T) {
	strict := DefaultConfinement("strict", "/work", false)
	workspace := DefaultConfinement("workspace", "/work", false)
	openNet := DefaultConfinement("strict", "/work", true)
	userns := ConfinementProbe{Landlock: true, UserNamespaces: true}

	for _, tc := range []struct {
		name  string
		c     Confinement
		probe ConfinementProbe
		want  bool
	}{
		{"ABI 4 refuses TCP by itself", strict, ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}, false},
		{"ABI 3 has no TCP rules", strict, ConfinementProbe{Landlock: true, LandlockABI: 3, UserNamespaces: true}, true},
		{"ABI 1 has no TCP rules", strict, ConfinementProbe{Landlock: true, LandlockABI: 1, UserNamespaces: true}, true},
		{"no userns means no namespace to ask for", strict, ConfinementProbe{Landlock: true, LandlockABI: 1}, false},
		{"workspace mode never gates the network", workspace, userns, false},
		{"an allowed network needs no gate", openNet, userns, false},
		// Named gates: the choice is the caller's, so the fallback logic is not applied
		// over it — in either direction.
		{"a named namespace is asked for even on ABI 4", withGate(strict, NetGateNamespace), ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}, true},
		{"a named landlock gate does not boot the fallback", withGate(strict, NetGateLandlock), ConfinementProbe{Landlock: true, LandlockABI: 1, UserNamespaces: true}, false},
		{"a named namespace the kernel forbids is refused, not cloned", withGate(strict, NetGateNamespace), ConfinementProbe{Landlock: true, LandlockABI: 1}, false},
		{"auto still means whichever gate is tighter", withGate(strict, "auto"), ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}, false},
	} {
		if got := tc.c.NeedsNamespaces(tc.probe); got != tc.want {
			t.Errorf("%s: NeedsNamespaces = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func withGate(c Confinement, gate string) Confinement {
	c.NetGate = gate
	return c
}

// A named gate is a request for a *specific* wall, so every way of not being able to
// give it has to be a refusal with a readable reason — never a swap for the other one,
// which would leave the caller holding a confinement whose loopback behaviour is the
// opposite of the one they configured for.
func TestNamedGateIsRefusedWhenItDoesNotExist(t *testing.T) {
	dir := t.TempDir()
	strict := DefaultConfinement("strict", dir, false)

	// A typo is the most likely named-gate failure and the least allowed to pass:
	// "namespac" falling back to auto means loopback quietly stops working (or starts
	// working) depending on the kernel under it.
	for _, gate := range []string{"namespac", "Landlock", "none", "off"} {
		got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}, withGate(strict, gate))
		if !strings.Contains(got, "sandboxNetGate") {
			t.Errorf("gate %q: refusal = %q, want it to name the setting that was wrong", gate, got)
		}
	}
	// Even in workspace mode, where the gate would never be used: a value this program
	// does not know is a bug in a configuration file either way, and refusing in strict
	// only would make the behaviour depend on a *different* setting.
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true},
		withGate(DefaultConfinement("workspace", dir, false), "namespac")); got == "" {
		t.Fatal("an unknown gate name passed in workspace mode, where nothing checks it later")
	}

	// The landlock gate on a kernel without its TCP rules: refusal, and the sentence has
	// to say what is missing rather than point at the other gate.
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 3, UserNamespaces: true},
		withGate(strict, NetGateLandlock)); !strings.Contains(got, "6.7") {
		t.Fatalf("landlock gate on ABI 3: %q, want it to name the kernel version the rules need", got)
	}
	// The namespace gate where unprivileged namespaces are forbidden.
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4},
		withGate(strict, NetGateNamespace)); !strings.Contains(got, "namespace") {
		t.Fatalf("namespace gate without userns: %q, want it to name namespaces", got)
	}

	// Both gates, both kernels, every combination that exists: accepted.
	for _, probe := range []ConfinementProbe{
		{Landlock: true, LandlockABI: 4, UserNamespaces: true},
		{Landlock: true, LandlockABI: 1, UserNamespaces: true},
	} {
		abi := strconv.Itoa(probe.LandlockABI)
		if got := confinementRefusal(probe, withGate(strict, NetGateNamespace)); got != "" {
			t.Errorf("ABI %s allows namespaces and was refused the namespace gate: %q", abi, got)
		}
	}
	if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4}, withGate(strict, NetGateLandlock)); got != "" {
		t.Fatalf("ABI 4 has the TCP rules and was refused them: %q", got)
	}
	// "auto" and "" are the same request, and both keep the older one's wording alive
	// so a config file can be read by whoever wrote it.
	for _, gate := range []string{"", "auto"} {
		if got := confinementRefusal(ConfinementProbe{Landlock: true, LandlockABI: 4, UserNamespaces: true}, withGate(strict, gate)); got != "" {
			t.Errorf("gate %q: %q", gate, got)
		}
	}
	if c := withGate(strict, "auto").withDefaults(); c.NetGate != "" {
		t.Fatalf("withDefaults left %q alive, so every comparison downstream has to remember two spellings", c.NetGate)
	}
}

// netHandled is where the named gate actually changes the kernel's rules: Landlock
// refuses every *handled* right the ruleset does not grant, so handing it the TCP rights
// under the namespace gate would block loopback again — the exact hole the caller named
// the gate to keep open.
func TestNamedNamespaceGateLeavesLoopbackToTheKernelRules(t *testing.T) {
	strict := DefaultConfinement("strict", "/work", false)
	if got := strict.netHandled(4); got != landlockNetBindTCP|landlockNetConnectTCP {
		t.Fatalf("auto on ABI 4: netHandled = %d, want the TCP rights handled (and so refused)", got)
	}
	if got := withGate(strict, NetGateLandlock).netHandled(4); got == 0 {
		t.Fatal("the named landlock gate handed Landlock no network rights: the wall would not exist")
	}
	if got := withGate(strict, NetGateNamespace).netHandled(4); got != 0 {
		t.Fatalf("the namespace gate still let Landlock handle TCP, which refuses loopback: %d", got)
	}
	if got := withGate(DefaultConfinement("workspace", "/work", false), NetGateNamespace).netHandled(4); got != 0 {
		t.Fatal("workspace mode gained a network ruleset")
	}
	if got := withGate(DefaultConfinement("strict", "/work", true), NetGateLandlock).netHandled(4); got != 0 {
		t.Fatal("an allowed network is refused by the rules anyway")
	}
}

func TestArgvFlagsCarryTheGateChoice(t *testing.T) {
	c := withGate(DefaultConfinement("strict", "/work", false), NetGateNamespace)
	flags := c.ArgvFlags()
	for i, f := range flags {
		if f == "--net-gate" && i+1 < len(flags) && flags[i+1] == NetGateNamespace {
			return
		}
	}
	t.Fatalf("the re-executed child was never told which gate to apply: %v", flags)
}

func contains(hay []string, needle string) bool {
	for _, v := range hay {
		if v == needle {
			return true
		}
	}
	return false
}
