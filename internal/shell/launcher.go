package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"copher/internal/sandbox"
)

// Launcher describes the program that reads commands from a pipe and the line it is
// asked to echo back when a command finishes. The marker is the only way to recover
// an exit status and a working directory from a shell that keeps running, so it is
// spelled per interpreter instead of assumed.
type Launcher struct {
	Exe  string
	Args []string
	// Persistent is whether this interpreter can be driven as a live session, which
	// means it reads one command at a time from standard input. PowerShell reads the
	// whole of stdin as one script before running any of it, so a marker line would
	// only ever be printed after the caller stopped talking to it.
	Persistent bool
	// MarkerCommand prints "<exit code> <working directory>" after the marker word.
	MarkerCommand func(token string) string
	// Home is where a session starts when the caller does not name a directory.
	Home func() string
	// OneShotArgs wraps a single command line for a shell that exits afterwards.
	OneShotArgs func(command string) []string
	// Container is the machine this launcher's interpreter is reached through, and
	// ContainerRun the policy every command it starts is given. Together they make
	// the launcher produce a `docker exec` argv instead of an interpreter argv.
	Container    sandbox.Machine
	ContainerRun sandbox.RunOptions
	// NoCommandFD3 records that a running command cannot be handed a descriptor of
	// its own, which is what the container boundary costs a persistent shell: its
	// commands read from nowhere, and typing into one has no way to arrive.
	NoCommandFD3 bool
	// Sandbox carries the Windows restricted token into process creation, since
	// that boundary is a token on the child rather than an argv wrapper.
	Sandbox *Sandbox
}

// posixShells are the interpreters this package can drive: they read a script from
// standard input when started with -s, and they expand $? and $PWD inside a printf
// argument.
var posixShells = []string{"sh", "dash", "ksh", "bash", "zsh"}

// ntShells are the Windows command interpreters, split by the marker syntax each
// one needs.
var ntShells = []string{"cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe"}

// LauncherFor builds the launcher for one configured interpreter. An empty name is
// the platform default, which is /bin/sh rather than $SHELL: a session whose marker
// syntax depends on whose login shell happens to be configured is not something
// that can be written once and tested the same way everywhere.
func LauncherFor(interpreter string) (*Launcher, error) {
	if interpreter == "" {
		if runtime.GOOS == "windows" {
			return ntLauncher(defaultNtShell()), nil
		}
		return posixLauncher("/bin/sh"), nil
	}
	base := strings.ToLower(filepath.Base(interpreter))
	for _, name := range posixShells {
		if base == name {
			return posixLauncher(interpreter), nil
		}
	}
	for _, name := range ntShells {
		if base == name {
			return ntLauncher(interpreter), nil
		}
	}
	return nil, fmt.Errorf("shell.interpreter %q is not supported; use one of %s",
		base, strings.Join(append(append([]string{}, posixShells...), ntShells...), ", "))
}

// SupportedInterpreters names what LauncherFor accepts, for a message that has to
// say what could be written instead.
func SupportedInterpreters() []string {
	return append(append([]string{}, posixShells...), ntShells...)
}

// posixLauncher drives a shell that reads a script from standard input.
func posixLauncher(exe string) *Launcher {
	return &Launcher{
		Exe:        exe,
		Args:       []string{"-s"},
		Persistent: true,
		MarkerCommand: func(token string) string {
			return "printf '\\n" + markerWord + " " + token + " %s %s\\n' \"$?\" \"$PWD\""
		},
		Home:        wd,
		OneShotArgs: func(command string) []string { return []string{"-c", command} },
	}
}

// defaultNtShell is cmd.exe, which is the interpreter guaranteed to be on every
// Windows install; PowerShell is only ever used when the configuration asks.
func defaultNtShell() string {
	if comspec := os.Getenv("ComSpec"); comspec != "" {
		return comspec
	}
	return "cmd.exe"
}

// ntLauncher builds a Windows launcher. cmd.exe expands %ERRORLEVEL% and %CD% when
// it reads the line, which happens after the command above it has run; PowerShell
// needs $LASTEXITCODE and a one-shot -Command argument instead.
func ntLauncher(exe string) *Launcher {
	l := &Launcher{Exe: exe, Home: func() string {
		if d := os.Getenv("USERPROFILE"); d != "" {
			return d
		}
		return wd()
	}}
	base := strings.ToLower(filepath.Base(exe))
	if strings.Contains(base, "powershell") || strings.Contains(base, "pwsh") {
		l.MarkerCommand = func(token string) string {
			return "Write-Output \"" + markerWord + " " + token + " $LASTEXITCODE $($pwd.ProviderPath)\""
		}
		l.OneShotArgs = func(command string) []string {
			return []string{"-NoProfile", "-NonInteractive", "-Command", command}
		}
		return l
	}
	l.Persistent = true
	l.MarkerCommand = func(token string) string {
		return "@echo " + markerWord + " " + token + " %ERRORLEVEL% %CD%"
	}
	l.OneShotArgs = func(command string) []string { return []string{"/c", command} }
	return l
}

// DefaultLauncher picks the interpreter for this platform. A POSIX shell started
// with -s reads its commands from standard input and prints no prompt, which is what
// makes a pipe-driven session usable; the same flag is honoured by sh, bash and zsh.
func DefaultLauncher() *Launcher {
	l, err := LauncherFor("")
	if err != nil { // LauncherFor only fails on a name it was handed
		return nil
	}
	return l
}

func wd() string {
	d, err := os.Getwd()
	if err != nil {
		return "."
	}
	return d
}

// DefaultCwd is where a session starts when the caller does not name one.
func (l *Launcher) DefaultCwd() string {
	if l == nil || l.Home == nil {
		return wd()
	}
	return l.Home()
}

// OneShot is the invocation that runs one command line and exits: the mode the
// non-persistent shell tool uses.
func (l *Launcher) OneShot(command string) (exe string, args []string) {
	if l == nil {
		l = DefaultLauncher()
	}
	if l.OneShotArgs == nil {
		return l.Exe, append(append([]string{}, l.Args...), "-c", command)
	}
	return l.Exe, l.OneShotArgs(command)
}

// withSandbox returns a launcher that runs the same interpreter confined. The receiver
// is left alone, because it is shared by every session.
//
// What the confinement is made of is the sandbox's business: this asks for argv and does
// not care whether the profile is a string handed to sandbox-exec or a set of kernel
// rules applied by re-executing the program itself. A launcher that already reaches a
// container answers with the entry into that machine and leaves the profile unapplied,
// because the two are alternatives rather than layers.
func (l *Launcher) withSandbox(sb *Sandbox) (*Launcher, error) {
	if l.Container != nil {
		return l.sessionLauncher(), nil
	}
	if sb == nil {
		return l, nil
	}
	exe, args, ok := sb.Wrap(l.Exe, l.Args)
	if !ok {
		return nil, ErrUnconfined{Reason: sb.Reason}
	}
	return &Launcher{
		Exe:           exe,
		Args:          args,
		Persistent:    l.Persistent,
		MarkerCommand: l.MarkerCommand,
		Home:          l.Home,
		OneShotArgs:   l.OneShotArgs,
		Sandbox:       sb,
	}, nil
}

// SandboxOneShot wraps a one-shot interpreter invocation in the confinement, which is
// how a non-persistent command gets the same boundary as a session.
func (l *Launcher) SandboxOneShot(sb *Sandbox, command string) (string, []string, error) {
	e, a := l.OneShot(command)
	if l.Container != nil {
		exe, args := l.wrap(e, a, false, false)
		return exe, args, nil
	}
	if sb == nil {
		return e, a, nil
	}
	exe, args, ok := sb.Wrap(e, a)
	if !ok {
		return "", nil, ErrUnconfined{Reason: sb.Reason}
	}
	return exe, args, nil
}

// ErrUnconfined is the answer to a command that was asked to be confined and cannot be.
// It exists as a type because every caller of Wrap has to make the same choice, and the
// wrong one — running the command anyway — is the one a user cannot see.
type ErrUnconfined struct {
	Reason string
}

func (e ErrUnconfined) Error() string {
	if e.Reason == "" {
		return "the command is not confined"
	}
	return "the command is not confined: " + e.Reason
}
