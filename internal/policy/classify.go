package policy

import (
	"regexp"
	"strings"
)

// Risk is what one command line is expected to do to the machine it runs on.
//
// The three states exist because the question a permission gate has to answer is
// not "is this command on a list of bad ones" — a list cannot enumerate everything
// that writes a file, creates a user or stops a service. It is "can this be shown
// to change nothing", and anything that fails to be shown innocent is treated as
// changing something.
type Risk string

const (
	// RiskReadOnly is proven innocent: every segment starts with a command that
	// reads state, and the line carries nothing that could run something else.
	RiskReadOnly Risk = "readonly"
	// RiskMutating changes state and is recognised as doing so.
	RiskMutating Risk = "mutating"
	// RiskOpaque cannot be judged from its text at all, so no allowlist — however
	// reasonable looking — is allowed to quiet it.
	RiskOpaque Risk = "opaque"
)

// Severity ranks how much a refused-write costs, which is what tells a client how
// loudly to ask. It never decides whether a command is recorded: every remote
// command is recorded regardless.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// Interpreters run code that is carried inside the command line, so the effect of
// the line is whatever that code does. Nothing above them can be classified.
var interpreters = []string{
	"sh", "bash", "zsh", "dash", "ksh", "fish", "powershell", "pwsh", "cmd",
	"python", "python2", "python3", "perl", "ruby", "node", "deno", "php", "lua",
	"jq", "awk", "gawk", "mawk", "sed", "xargs", "env", "time", "nohup", "nice",
	"sudo", "doas", "ssh", "expect", "tmux", "screen",
}

// ExecMarkers are the spellings that make the line's effect depend on text the
// classifier is not being shown: command substitution, an old-style backtick
// substitution, or a heredoc feeding a program a whole script.
var execMarkers = []string{"$(", "${", "`", "<<", "<(", ">("}

// fdDup matches the spellings that point one file descriptor at another: 2>&1,
// >&2, 1>&2. They carry no path and change nothing on disk.
var fdDup = regexp.MustCompile(`\d*>&\d+`)

// stripFdDup replaces those spellings with a space, so a line carrying one is
// judged as the number of commands its writer meant.
func stripFdDup(cmd string) string { return fdDup.ReplaceAllString(cmd, " ") }

// hasRedirection reports whether the line sends output to a place a person named.
//
// A plain search for ">" is not enough: `ps aux 2>/dev/null` and `ls 2>&1` are the
// spelling of a thousand read-only commands, and holding them up would ask about
// every inspection the agent makes. What is left over — a `>` onto a path, or onto
// a device or a program's stdin — is a write.
func hasRedirection(seg string) bool {
	s := seg
	for i := 0; i < len(s); i++ {
		if s[i] != '>' {
			continue
		}
		j := i + 1
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		end := j
		for end < len(s) && s[end] != ' ' && s[end] != '\t' && s[end] != ';' && s[end] != '|' && s[end] != '&' {
			end++
		}
		target := s[j:end]
		switch {
		case strings.HasPrefix(target, "&"): // >&2 and friends
			continue
		case target == "/dev/null" || target == "dev/null":
			continue
		case target == "":
			return true // a trailing `>` with nothing after it is still a truncating write
		}
		return true
	}
	return false
}

// CriticalCommands are the operations that cannot be undone on a machine nobody is
// standing in front of: removal, overwriting a device, ending the host, or
// destroying another tenant's workload.
var CriticalCommands = []string{
	"rm -r*", "rm -f*", "rm --recursive*", "rm --force*", "find *-delete*",
	"dd *", "mkfs*", "fdisk *", "shred *", "truncate *", "diskutil *",
	"chmod -R*", "chown -R*",
	"shutdown*", "reboot*", "halt*", "poweroff*", "init 0*", "init 6*", "telinit 0*",
	"git push *force*", "git reset --hard*", "git clean -*", "git checkout .*", "git branch -D*",
	"kubectl delete*", "helm delete*", "terraform destroy*",
	"docker rm*", "docker system prune*", "docker compose down*", "docker volume rm*",
	"apt remove*", "apt-get remove*", "apt purge*", "yum remove*", "dnf remove*", "apk del*",
}

// HighCommands stop or reconfigure what is already running. They are recoverable in
// principle and disruptive in practice, which is the same tier a destructive write
// would want on a shared machine.
var HighCommands = []string{
	"kill *", "killall *", "pkill *", "kill -9 *",
	"systemctl stop *", "systemctl restart *", "systemctl reload *", "systemctl disable *",
	"systemctl mask *", "systemctl kill *", "systemctl daemon-reload*",
	"service * stop*", "service * restart*", "service * reload*",
	"apt install*", "apt-get install*", "yum install*", "dnf install*", "apk add*", "pip install*", "npm i*", "npm install*",
	"useradd *", "userdel *", "usermod *", "passwd*", "groupadd*", "groupdel*",
	"crontab*", "iptables*", "nft*", "ufw *", "ip link set*", "ip route *",
	"mount *", "umount *", "swapoff*", "sysctl -w *",
	"mv *", "cp -r*", "tee *", "sed -i*", "tar *", "scp *", "rsync *",
	"docker stop*", "docker restart*", "docker kill*", "systemctl start *",
}

// Classify judges a whole command line by its most consequential segment.
func Classify(cmd string) (Risk, Severity) {
	// The fd-dup spellings come out first, because the "&" inside "2>&1" is not a
	// separator and splitting on it would leave "ls 2>" to be judged as a
	// truncating write.
	segments := ShellSegments(stripFdDup(cmd))
	if len(segments) == 0 {
		segments = []string{strings.TrimSpace(cmd)}
	}
	risk, sev := RiskReadOnly, SeverityLow
	for _, s := range segments {
		r, v := ClassifySegment(s)
		if riskRank(r) > riskRank(risk) {
			risk = r
		}
		if sevRank(v) > sevRank(sev) {
			sev = v
		}
	}
	return risk, sev
}

// ClassifySegment judges one command, with no separator left in it.
//
// A wrapper is what a person puts in front of a command to run it as somebody
// else, and it hides nothing about what that command is. Judging the wrapped text
// and then treating the privilege step as a write in its own right is what keeps
// `sudo rm -rf /` a critical operation instead of an anonymous one.
func ClassifySegment(seg string) (Risk, Severity) {
	seg = strings.TrimSpace(seg)
	if seg == "" {
		return RiskReadOnly, SeverityLow
	}
	inner, wrapped := unwrapSegment(seg)
	risk, sev := classifyBare(inner)
	if wrapped {
		if riskRank(RiskMutating) > riskRank(risk) {
			risk = RiskMutating
		}
		if sevRank(SeverityHigh) > sevRank(sev) {
			sev = SeverityHigh
		}
	}
	return risk, sev
}

func classifyBare(seg string) (Risk, Severity) {
	for _, m := range execMarkers {
		if strings.Contains(seg, m) {
			// The line runs or expands text the classifier is not given, so there is
			// no answer to be had from the command name.
			return RiskOpaque, SeverityHigh
		}
	}
	head := seg
	if i := strings.IndexByte(seg, ' '); i >= 0 {
		head = seg[:i]
	}
	if isInterpreter(head) {
		return RiskOpaque, SeverityHigh
	}
	mutating := hasRedirection(seg)
	for _, p := range CriticalCommands {
		if Match(p, seg) {
			return RiskMutating, SeverityCritical
		}
	}
	for _, p := range HighCommands {
		if Match(p, seg) {
			return RiskMutating, SeverityHigh
		}
	}
	if mutating {
		// `cat secret > /tmp/out` starts with an innocent name and writes a file.
		return RiskMutating, SeverityHigh
	}
	for _, p := range ReadOnlyShellCommands {
		// The list holds command names and the segment carries its arguments, so the
		// pattern is written the way a rule would be: `ls *`. Match's trailing " *"
		// also answers the bare name, which is what lets `uptime` through.
		if Match(p+" *", seg) {
			return RiskReadOnly, SeverityLow
		}
	}
	return RiskMutating, SeverityLow
}

// wrappers are the programs whose only job is to change who runs, or when, the
// command behind them.
var wrappers = []string{"sudo", "doas", "env", "nohup", "time", "nice", "ionice", "setsid"}

// unwrapSegment peels the leading wrappers off a segment and reports whether any
// was removed.
func unwrapSegment(seg string) (string, bool) {
	wrapped := false
	for seg != "" {
		head, rest, found := strings.Cut(seg, " ")
		if !found {
			break
		}
		isWrapper := false
		for _, w := range wrappers {
			if head == w {
				isWrapper = true
			}
		}
		if !isWrapper {
			break
		}
		rest = strings.TrimLeft(rest, " \t")
		// A wrapper's own flags belong to the wrapper, not to the command after it.
		for strings.HasPrefix(rest, "-") {
			_, after, more := strings.Cut(rest, " ")
			if !more {
				return "", wrapped
			}
			rest = strings.TrimLeft(after, " \t")
		}
		seg = rest
		wrapped = true
	}
	return seg, wrapped
}

func isInterpreter(head string) bool {
	// A path-qualified program is still that program.
	if i := strings.LastIndexByte(head, '/'); i >= 0 {
		head = head[i+1:]
	}
	for _, in := range interpreters {
		if head == in {
			return true
		}
	}
	return false
}

func riskRank(r Risk) int {
	switch r {
	case RiskReadOnly:
		return 0
	case RiskMutating:
		return 1
	default:
		return 2
	}
}

func sevRank(s Severity) int {
	switch s {
	case SeverityLow:
		return 0
	case SeverityHigh:
		return 1
	default:
		return 2
	}
}
