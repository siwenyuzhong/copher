//go:build !unix

package main

// probeDarkBackground has no colour query to make on a platform without a unix
// tty; the light shade stands, the same default the colourless path uses.
func probeDarkBackground() bool { return false }
