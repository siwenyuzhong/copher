package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMain doubles as the dispatcher that lets a test re-execute this binary as a
// program. Two subcommands have to be exercised that way because they are only
// meaningful to a real process: `sandbox` confines whatever it execs next, so the
// confined program has to be a child of the binary that can confine it, and `daemon
// install` writes a unit file naming the path of the binary it found. A test binary
// never runs its own main, so the routing has to happen here — otherwise a re-executed
// binary would answer `sandbox` by running the whole suite again.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		var err error
		switch os.Args[1] {
		case "sandbox":
			err = sandbox(os.Args[2:])
		case "daemon":
			err = daemon(os.Args[2:])
		default:
			fmt.Fprintf(os.Stderr, "dispatch_test: %q is not routed for re-execution\n", os.Args[1])
			os.Exit(2)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		// A successful sandbox never returns here: it replaces the process. Getting
		// this far means the subcommand finished, which is what --probe does.
		os.Exit(0)
	}
	os.Exit(m.Run())
}
