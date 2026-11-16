// Package redact removes credential-shaped text from tool output.
//
// A tool result is copied everywhere the credential was never meant to go: the model
// provider's request log, the session database, the terminal, and whatever the client
// does with the event stream. The turn that prints an environment file to explain a
// config mistake therefore leaks a key four times over, and the transcript keeps it
// after the key is rotated.
//
// The patterns are deliberately credential formats rather than "high-entropy strings":
// a mask that fires on ordinary text makes the model blind on purpose and teaches the
// reader to distrust the tool. What survives the mask says what was there, so a
// redaction is a fact in the transcript instead of an unexplained gap.
package redact

import (
	"fmt"
	"regexp"
	"strings"
)

// Marker is what a masked credential becomes. The label names the family so a reader
// can tell a rotated GitHub token from a missing value.
const Marker = "[redacted %s]"

type pattern struct {
	label string
	re    *regexp.Regexp
	// group keeps the surrounding syntax — a JSON field name, a `Bearer ` prefix —
	// and masks only the secret inside it. Zero masks the whole match.
	group int
	// skipGroup names a group whose presence means this is not a credential: an
	// assignment whose value is immediately followed by "(" is a call —
	// `password := os.Getenv(…` hands the model a name, and masking the name would
	// blind it on the code it was asked to read.
	skipGroup int
}

var builtins = []pattern{
	{"private key", regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), 0, 0},
	{"openai key", regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{16,}`), 0, 0},
	{"github token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`), 0, 0},
	{"gitlab token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}\b`), 0, 0},
	{"slack token", regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}`), 0, 0},
	// An AWS access key id is deliberately not masked: it is half a pair, the
	// username side of it, and the number an operator needs in order to find and
	// rotate the key that leaked. The secret beside it is what "aws secret key" below
	// removes, and it is what makes the identifier harmless on its own.
	{"aws secret key", regexp.MustCompile(`(?i)\baws_secret_access_key\b\s*[:=]\s*"?([A-Za-z0-9/+=]{30,})`), 1, 0},
	{"google api key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`), 0, 0},
	{"stripe key", regexp.MustCompile(`\b(?:sk|rk|pk)_live_[A-Za-z0-9]{16,}\b`), 0, 0},
	{"npm token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{30,}`), 0, 0},
	{"huggingface token", regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}`), 0, 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0, 0},
	{"basic auth url", regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^/\s:@]+:([^/@\s]{4,})@[^\s/]+`), 1, 0},
	{"bearer token", regexp.MustCompile(`(?i)\b(bearer\s+[A-Za-z0-9._~+/=-]{12,})`), 1, 0},
	{"authorization header", regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*)["']?([A-Za-z0-9._~+/=-]{12,})`), 2, 0},
	// Two shapes of the same mistake: an unquoted value, and a quoted one, which may
	// hold spaces and so is a passphrase rather than a token.
	{"assigned secret", regexp.MustCompile(`(?i)\b((?:api[_-]?key|apikey|access[_-]?token|auth[_-]?token|client[_-]?secret|secret|password|passwd|token)["']?\s*[:=]\s{0,1})([A-Za-z0-9_\-./+=]{8,})(\()?`), 2, 3},
	{"assigned secret", regexp.MustCompile(`(?i)\b((?:api[_-]?key|apikey|access[_-]?token|auth[_-]?token|client[_-]?secret|secret|password|passwd|token)["']?\s*[:=]\s{0,1})["']([^"'\n]{6,})["']`), 2, 0},
	// The password sshpass carries to ssh on the command line. No credential-shaped
	// pattern sees it: a bare `-p 5Ms2...` is a flag and a word, not a token anyone
	// would recognise. The prefix survives because the transcript should still show
	// that a password was handed here, by which program — the secret itself is the
	// only part that has to go. The `--password=` spelling is already caught by the
	// assigned-secret word list above.
	{"ssh password", regexp.MustCompile(`\bsshpass\s+-p\s*=?\s*('[^'\n]{2,}'|"[^"\n]{2,}"|[^\s'"]{2,})`), 1, 0},
}

// Masker rewrites credential-shaped text. It is safe for concurrent use.
type Masker struct {
	patterns []pattern
}

// New builds a masker from the additional regular expressions in cfg and returns the
// ones that do not compile. A bad rule is reported rather than silently dropped,
// because the operator asked for it and an ignored rule is a leak they believe is
// closed. A disabled configuration returns a nil masker, which masks nothing.
func New(cfg Config) (m *Masker, invalid []string) {
	if !cfg.Enabled {
		return nil, nil
	}
	m = &Masker{patterns: append([]pattern(nil), builtins...)}
	for _, raw := range cfg.Patterns {
		re, err := regexp.Compile(raw)
		if err != nil {
			invalid = append(invalid, raw)
			continue
		}
		m.patterns = append(m.patterns, pattern{label: "configured", re: re, group: secretGroup(re)})
	}
	return m, invalid
}

// secretGroup picks the group holding the credential: a lone capture group is the
// value, and with several the longest-named one is the secret rather than the prefix
// wrapped around it.
func secretGroup(re *regexp.Regexp) int {
	n := re.NumSubexp()
	if n == 0 {
		return 0
	}
	if n == 1 {
		return 1
	}
	best, bestLen := 1, len(re.SubexpNames()[1])
	for i := 2; i <= n; i++ {
		if l := len(re.SubexpNames()[i]); l > bestLen {
			best, bestLen = i, l
		}
	}
	return best
}

// Config is the switch and the extra patterns. Enabled is the default: masking output
// is what makes it safe to keep a transcript at all, and the case for turning it off is
// a session where the literal credential is the thing being debugged.
type Config struct {
	Enabled  bool
	Patterns []string
}

// Text masks s and reports how much it removed. The count is returned because a
// transcript that says nothing about a redaction cannot be audited afterwards.
func (m *Masker) Text(s string) (string, int) {
	if m == nil || s == "" {
		return s, 0
	}
	n := 0
	for _, p := range m.patterns {
		s = p.re.ReplaceAllStringFunc(s, func(match string) string {
			sub := p.re.FindStringSubmatch(match)
			if p.skipGroup > 0 && p.skipGroup < len(sub) && sub[p.skipGroup] != "" {
				return match
			}
			if p.group == 0 {
				n++
				return fmt.Sprintf(Marker, p.label)
			}
			if p.group >= len(sub) || sub[p.group] == "" {
				return match
			}
			marked := fmt.Sprintf(Marker, p.label)
			loc := strings.LastIndex(match, sub[p.group])
			if loc < 0 {
				return match
			}
			n++
			return match[:loc] + marked + match[loc+len(sub[p.group]):]
		})
	}
	return s, n
}
