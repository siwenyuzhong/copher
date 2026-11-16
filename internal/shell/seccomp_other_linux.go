//go:build linux && !(amd64 || arm64 || arm)

package shell

// A Linux architecture the denylist has no number table for (386, riscv, ppc64,
// s390 — the CI matrix is not compiled for them, and golang.org/x/sys has not
// numbered every name on every one of them). Refusing to run a confined command
// over a missing filter would punish the user for a platform nobody shipped for;
// silently claiming "seccomp applied" would be the lie the whole package exists to
// avoid. So: the fs, net and resource gates run exactly as they did before this
// layer, and the probe answers `seccomp: false` so the absence is a reported fact.

func seccompDeniedNumbers() ([]seccompDeny, error) { return nil, nil }

func auditArch() (uint32, bool) { return 0, false }
