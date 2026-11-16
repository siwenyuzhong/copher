package shell

import "testing"

// The shape of the compiled filter is a claim about the kernel's interpreter, so it
// is checked as data rather than trusted as code: the load offsets, the direction of
// each jump, the action on every path. This runs on any platform, which is the whole
// reason the builder lives in a file without a build tag.
func TestBuildSeccompProgramShape(t *testing.T) {
	const native = 0xc000003e
	denied := []seccompDeny{{Nr: 101, Errno: epERM}, {Nr: 425, Errno: eNOSYS}}
	prog := buildSeccompProgram(native, denied)

	if want := 4 + 2*len(denied) + 1; len(prog) != want {
		t.Fatalf("program is %d instructions, want %d", len(prog), want)
	}
	// Pin the canonical instruction numbers the kernel sees, not the constants
	// that produce them: a live run on a real kernel once answered "invalid
	// argument" because these values drifted from linux/filter.h while every
	// constant-against-constant assertion stayed green. BPF_LD|BPF_W|BPF_ABS is
	// 0x20, a jump-if-equal is 0x15, a return is 0x06.
	if prog[0].Code != 0x20 || prog[3].Code != 0x20 {
		t.Fatalf("the load statements are %#x/%#x, want the canonical 0x20", prog[0].Code, prog[3].Code)
	}
	if prog[1].Code != 0x15 || prog[4].Code != 0x15 {
		t.Fatalf("the compares are %#x/%#x, want the canonical 0x15", prog[1].Code, prog[4].Code)
	}
	if prog[2].Code != 0x06 {
		t.Fatalf("the returns are %#x, want the canonical 0x06", prog[2].Code)
	}
	if prog[0] != (sockFilterWord{Code: bpfLD | bpfW | bpfABS, K: seccompDataArch}) {
		t.Fatalf("[0] does not load seccomp_data.arch: %+v", prog[0])
	}
	// A native arch must skip exactly the one refusal that follows the compare;
	// anything else and either the filter never runs or every command dies on
	// `execve` before the denylist is consulted.
	if prog[1].Code != bpfJMP|bpfJEQ|bpfK || prog[1].K != native || prog[1].Jt != 1 || prog[1].Jf != 0 {
		t.Fatalf("[1] arch compare is wrong: %+v", prog[1])
	}
	if prog[2].Code != bpfRET|bpfK || prog[2].K != seccompRetErrno|epERM {
		t.Fatalf("[2] the non-native path must answer EPERM: %+v", prog[2])
	}
	if prog[3] != (sockFilterWord{Code: bpfLD | bpfW | bpfABS, K: seccompDataNr}) {
		t.Fatalf("[3] does not load seccomp_data.nr: %+v", prog[3])
	}
	for i, d := range denied {
		j := 4 + 2*i
		if prog[j].Code != bpfJMP|bpfJEQ|bpfK || prog[j].K != d.Nr || prog[j].Jt != 0 || prog[j].Jf != 1 {
			t.Fatalf("deny[%d] compare is wrong: %+v", i, prog[j])
		}
		if prog[j+1].Code != bpfRET|bpfK || prog[j+1].K != seccompRetErrno|d.Errno {
			t.Fatalf("deny[%d] action is wrong: %+v want ERRNO|%d", i, prog[j+1], d.Errno)
		}
	}
	if last := prog[len(prog)-1]; last.Code != bpfRET|bpfK || last.K != seccompRetAllow {
		t.Fatalf("the fallthrough is not ALLOW: %+v", last)
	}
}

// A jump of more than one instruction would put the skip target past the next entry
// and make the first entry's refusal conditional on the second — the kind of bug a
// kernel reports as "the program is fine, the command mysteriously succeeds". The
// chosen layout never emits a jump wider than one.
func TestBuildSeccompJumpsAreBounded(t *testing.T) {
	prog := buildSeccompProgram(0xc00000b7, []seccompDeny{{Nr: 117, Errno: epERM}})
	for i, w := range prog {
		if w.Code&(bpfJMP) == 0 {
			continue
		}
		if w.Jt > 1 || w.Jf > 1 {
			t.Fatalf("instruction %d jumps %d/%d, wider than this builder's layout", i, w.Jt, w.Jf)
		}
	}
}

// Names are the architecture-independent half of the table; a duplicate here would
// become a duplicate jump pair in the filter — harmless to the kernel, but a sign
// two arches drifted the list apart in ways the resolution test cannot see.
func TestDeniedNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range seccompDeniedNames() {
		if seen[n] {
			t.Fatalf("denylist names %q twice", n)
		}
		seen[n] = true
	}
	if len(seen) < 20 {
		t.Fatalf("the denylist shrank to %d names", len(seen))
	}
}
