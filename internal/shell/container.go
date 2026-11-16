package shell

import (
	"time"

	"copher/internal/sandbox"
)

// A container is a different kind of confinement from the process sandbox. The
// sandbox keeps the interpreter here and restricts what it may open; a container
// moves the interpreter somewhere else, where the restrictions are the image's
// and the kernel's rather than anything drawn per command. Two consequences reach
// the code below: the argv has to be rewritten at the point of use, and the
// descriptor trick that gives a running command standard input of its own cannot
// cross the boundary, because a container is entered with three streams and no
// others.

// WithContainer returns a launcher that reaches the same interpreter through m
// instead of on this host. The receiver is left alone: it is shared by every
// session.
//
// dir is where a command stands. The machine's workspace is bind-mounted at the
// same absolute path it has here, so a path a file tool returned is already valid
// inside; a directory outside the mount is one the container cannot see at all,
// which is why the caller checks rather than letting the command find out. scope
// names the conversation, which is the only thing a command in there is told about
// the caller that started it, and timeout is the deadline the container is asked
// to enforce as well as the harness — a command that swallows the host's
// cancellation still dies in there.
//
// What the move costs is the fd 3 trick that lets a running command have standard
// input of its own: there is no way to hand the process a fourth descriptor, so a
// command reads from nowhere and nothing can be typed into it. That is recorded on
// the launcher rather than discovered at spawn time, because the alternative is a
// shell whose Write quietly goes nowhere.
func (l *Launcher) WithContainer(m sandbox.Machine, dir, scope string, timeout time.Duration) *Launcher {
	if l == nil || m == nil {
		return l
	}
	c := *l
	c.Container = m
	c.ContainerRun = sandbox.RunOptions{
		Dir:     dir,
		Env:     sandbox.CommandEnv(scope),
		Timeout: timeout,
	}
	c.NoCommandFD3 = true
	return &c
}

// InContainer reports whether this launcher's interpreter is reached through a
// machine. A launcher that answers true ignores the process sandbox it is handed:
// the two are alternatives, and putting the weaker one on top of the stronger
// would only add a way for a command to fail to start — the profile applies to the
// client on this side of the boundary, which is the one thing that has to be able
// to reach the daemon.
func (l *Launcher) InContainer() bool { return l != nil && l.Container != nil }

// wrap is the argv that runs exe and args inside the launcher's container, under
// the standing policy the launcher carries plus what this one command needs.
func (l *Launcher) wrap(exe string, args []string, interactive, tty bool) (string, []string) {
	opt := l.ContainerRun
	opt.Interactive = interactive
	opt.TTY = tty
	return l.Container.Wrap(exe, args, opt)
}

// sessionLauncher is the confined argv for a shell that will be driven command by
// command: kept open on standard input, because that is where the next command
// arrives, and deliberately without a terminal, because the marker protocol reads
// the shell's own output and a tty would answer it with echoed input and carriage
// returns in the middle.
//
// The result carries no container of its own. Its Exe and Args *are* the entry into
// the machine now, and a launcher that wrapped them again would produce a docker
// command line inside a docker command line.
func (l *Launcher) sessionLauncher() *Launcher {
	exe, args := l.wrap(l.Exe, l.Args, true, false)
	return &Launcher{
		Exe:           exe,
		Args:          args,
		Persistent:    l.Persistent,
		MarkerCommand: l.MarkerCommand,
		Home:          l.Home,
		NoCommandFD3:  true,
	}
}
