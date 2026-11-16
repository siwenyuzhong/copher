package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"copher/internal/shell"
)

// sandbox is the confinement the shell tool wraps a command in, spelled as a program a
// person can run.
//
// It exists because Landlock can only confine a process from the inside of that process:
// the rules are attached to the task that asks for them, so the way to run somebody
// else's command confined is to become that command — set the ceilings, take the
// namespaces, put the ruleset in force, then replace this process with the program in the
// arguments. Nothing after the exec is copher any more.
//
// On a platform that cannot do this it refuses rather than exec'ing, because a wrapper
// that runs the command anyway when it could not confine it is how a sandbox becomes a
// comment in a config file.
func sandbox(args []string) error {
	fs := flag.NewFlagSet("sandbox", flag.ContinueOnError)
	var writes pathList
	mode := fs.String("mode", "workspace", "workspace (writes only in the workspace) or strict (sockets refused too)")
	workspace := fs.String("workspace", "", "directory writes are allowed in")
	allowNet := fs.Bool("net", false, "keep network access (strict mode refuses it without this)")
	cpu := fs.Int("cpu", 0, "RLIMIT_CPU seconds, 0 for the default")
	addressSpace := fs.Int64("address-space", 0, "RLIMIT_AS in bytes, 0 for the default")
	fileSize := fs.Int64("file-size", 0, "RLIMIT_FSIZE in bytes, 0 for the default")
	openFiles := fs.Int("open-files", 0, "RLIMIT_NOFILE, 0 for the default")
	procs := fs.Int("procs", 0, "RLIMIT_NPROC, 0 for the default; it counts every process of this uid")
	noSeccomp := fs.Bool("no-seccomp", false, "skip the syscall denylist (the fs/net/resource gates still apply; escape-hatch only)")
	netGate := fs.String("net-gate", "auto", "which gate strict mode uses to refuse sockets: auto (the tighter one this kernel gives), landlock (refuses loopback too) or namespace (keeps loopback, drops the host's network)")
	probe := fs.Bool("probe", false, "report what this kernel can confine and exit")
	fs.Var(&writes, "allow-write", "a further directory writes are allowed in (repeatable)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: copher sandbox [flags] -- <program> [arguments...]

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprint(fs.Output(), `
  copher sandbox --probe
prints the kernel's answer as JSON: the Landlock ABI, whether unprivileged user
namespaces are allowed, whether this kernel offers seccomp at all, and the
resource ceilings already in force.
`)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *probe {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(shell.ProbeConfinement())
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return errors.New("there is no program to confine")
	}
	c := shell.Confinement{
		Mode:         *mode,
		Workspace:    *workspace,
		AllowWrite:   writes,
		AllowNet:     *allowNet,
		NoSeccomp:    *noSeccomp,
		NetGate:      *netGate,
		CPUSeconds:   *cpu,
		AddressSpace: *addressSpace,
		FileSize:     *fileSize,
		OpenFiles:    *openFiles,
		Procs:        *procs,
	}
	// The marker is read and removed here, before anything is started: it says this
	// process was cloned into its namespaces by the parent wrapper, and the command that
	// is exec'd below must not inherit it, or a shell that re-runs the wrapper would
	// claim namespaces it never made.
	c.Namespaced = os.Getenv(namespacesEnv) == "1"
	os.Unsetenv(namespacesEnv)
	kernel := shell.ProbeConfinement()
	if c.NeedsNamespaces(kernel) && !c.Namespaced {
		return enterNamespaces(c, rest)
	}
	// Confine is the last thing this program does as itself. A refusal is returned
	// rather than logged: the shell that ran this needs the exit status to know that the
	// command never started, and not a confined-looking failure of the command itself.
	if err := shell.Confine(c); err != nil {
		return err
	}
	// The program is resolved before the confinement goes on, deliberately: once the
	// ruleset is in force a PATH lookup may no longer be able to read the directories it
	// searches, and a command that cannot be found is a mistake in the arguments rather
	// than a broken sandbox.
	exe, err := exec.LookPath(rest[0])
	if err != nil {
		return err
	}
	if err := syscall.Exec(exe, rest, os.Environ()); err != nil {
		return fmt.Errorf("%s: %w", exe, err)
	}
	return nil
}

// namespacesEnv marks the wrapper's child: the process that carries it was cloned
// straight into a private user and network namespace by enterNamespaces, so the
// confinement it applies does not have to create them — and cannot, because unshare(2)
// refuses CLONE_NEWUSER from a multithreaded process, which a Go program always is.
const namespacesEnv = "COPHER_SANDBOX_NAMESPACED"

// pathList is a flag that may be given more than once, which is what a set of allowed
// directories needs: a single comma-separated value would make a path containing a comma
// impossible to write.
type pathList []string

func (p *pathList) String() string { return fmt.Sprintf("%v", []string(*p)) }

func (p *pathList) Set(v string) error {
	*p = append(*p, v)
	return nil
}
