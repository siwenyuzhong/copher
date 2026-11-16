//go:build !linux

package main

import (
	"errors"

	"copher/internal/shell"
)

// enterNamespaces belongs to the Linux sandbox: a private network namespace is one of the
// two ways strict mode can refuse sockets there. Nowhere else gets this far — the probe
// on every other platform says there are no user namespaces to make, so the confinement
// never asks for a wrapper — but the reference has to link, and the honest stub is the one
// that refuses rather than the one that pretends to have created a namespace.
func enterNamespaces(shell.Confinement, []string) error {
	return errors.New("this platform does not confine a process from the inside; the sandbox needs Linux Landlock")
}
