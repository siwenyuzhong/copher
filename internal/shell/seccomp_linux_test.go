//go:build linux

package shell

import (
	"runtime"
	"testing"
)

// The table is allowed to grow, but not to develop holes or aliases: every name in
// the list must have a number on the architecture being compiled, and two names
// mapping to the same number is a typo with a safety consequence — only one of the
// two calls would ever be refused, and the filter source would look complete.
func TestSeccompDeniedNumbersResolve(t *testing.T) {
	if _, ok := auditArch(); !ok {
		t.Skipf("no seccomp number table for GOARCH=%s", runtime.GOARCH)
	}
	denied, err := seccompDeniedNumbers()
	if err != nil {
		t.Fatalf("a denied name resolved to nothing: %v", err)
	}
	names := seccompDeniedNames()
	if len(denied) != len(names) {
		t.Fatalf("the list has %d names but the table resolves %d numbers", len(names), len(denied))
	}
	seen := map[uint32]string{}
	for i, d := range denied {
		if d.Nr == 0 {
			t.Fatalf("%q resolved to number 0", names[i])
		}
		if prev, dup := seen[d.Nr]; dup {
			t.Fatalf("numbers alias: %d is claimed by both %q and %q", d.Nr, prev, names[i])
		}
		seen[d.Nr] = names[i]
	}
	arch, _ := auditArch()
	prog := buildSeccompProgram(arch, denied)
	if want := 4 + 2*len(denied) + 1; len(prog) != want {
		t.Fatalf("compiled program is %d instructions, want %d", len(prog), want)
	}
}
