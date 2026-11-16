//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"copher/internal/shell"

	"golang.org/x/sys/unix"
)

// enterNamespaces is the parent half of strict mode's network gate on a kernel whose
// Landlock is too old to refuse TCP: it clones a child directly into a private user and
// network namespace, and that child finishes the confinement — loopback up, ceilings on,
// ruleset in force, filter written — and becomes the command.
//
// The extra process is not decoration. unshare(CLONE_NEWUSER) answers EINVAL when the
// caller has more than one thread, and a Go program always does, so the namespaces have
// to exist before the process that needs them starts. Mapping our own ids to the top of
// the new namespace is what grants the CAP_NET_ADMIN that raises loopback; it changes
// nothing about which files the command may touch, because the kernel checks those
// against the uid as it is seen *outside* — still the one the workspace belongs to.
//
// Nothing here waits for a confined-looking child and then reports success: the child's
// exit status is the caller's, and a command that was killed says so instead of arriving
// as a generic failure.
func enterNamespaces(c shell.Confinement, rest []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("the namespaces are created by re-executing this program, and its own path could not be read: %w", err)
	}
	argv := append([]string{"sandbox"}, c.ArgvFlags()...)
	argv = append(argv, "--")
	argv = append(argv, rest...)

	cmd := exec.Command(self, argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), namespacesEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNET,
		UidMappings: idMappings(os.Getuid(), os.Geteuid()),
		GidMappings: idMappings(os.Getgid(), os.Getegid()),
		// The kernel will not let the group map be written at all while setgroups is
		// allowed, so that a process cannot keep the parent namespace's supplementary
		// groups while claiming to be root in its own.
		GidMappingsEnableSetgroups: false,
	}
	err = cmd.Run()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		// The child never started: the clone was refused, or the program could not be
		// executed under it. That is a failure of the sandbox, and it is said as one.
		return err
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		sig := ws.Signal()
		signal.Reset(sig)
		if killErr := syscall.Kill(os.Getpid(), sig); killErr != nil {
			return fmt.Errorf("the confined command was killed by %s: %w", sig, killErr)
		}
		// A signal this process somehow survived still has to be counted the way a shell
		// counts it, or "it crashed" and "someone interrupted it" arrive as one
		// indistinguishable number.
		os.Exit(128 + int(sig))
	}
	os.Exit(exit.ExitCode())
	return nil
}

// idMappings puts the caller's own ids at the top of a new namespace: root there is the
// real uid here, and the effective uid follows when it differs, so a command that was
// started setuid keeps the identity it had.
func idMappings(real, effective int) []syscall.SysProcIDMap {
	m := []syscall.SysProcIDMap{{ContainerID: 0, HostID: real, Size: 1}}
	if effective != real {
		m = append(m, syscall.SysProcIDMap{ContainerID: 1, HostID: effective, Size: 1})
	}
	return m
}
