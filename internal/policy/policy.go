// Package policy implements OpenCode-style ordered permission rules.
package policy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Effect is the result of evaluating a rule.
type Effect string

const (
	Allow Effect = "allow"
	Ask   Effect = "ask"
	Deny  Effect = "deny"
)

// Rule maps an action and resource pattern to an effect.
type Rule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   Effect `json:"effect"`
}

// Engine evaluates rules. Later rules win; policies are evaluated last and can
// only deny. Approvals sit between configured rules and policies.
type Engine struct {
	mu        sync.RWMutex
	rules     []Rule
	approvals []Rule
	policies  []Rule
}

// New builds an engine. Rules are evaluated in the given order.
func New(rules, policies []Rule) *Engine {
	e := &Engine{}
	e.rules = append(e.rules, rules...)
	e.policies = append(e.policies, policies...)
	return e
}

// Defaults is the base policy applied to every agent before configured rules.
// Its remote half (see RemoteRules) is deliberately stricter than the local one:
// a command on another machine is only quiet when it can be shown to read.
func Defaults() []Rule {
	return append([]Rule{
		{Action: "*", Resource: "*", Effect: Allow},
		{Action: "read", Resource: "*.env", Effect: Ask},
		{Action: "read", Resource: "*.env.*", Effect: Ask},
		{Action: "read", Resource: "*.env.example", Effect: Allow},
		// A browser is a program that reaches the network and renders a page the model
		// chose, so the wildcard above would let it through unseen. Asking names the
		// address first: opening an intranet page, a logged-in session, or a local
		// dev server are all things a person should see before they happen.
		{Action: "browser", Resource: "*", Effect: Ask},
		// "acceptance" is the action a quest's judge asks about before running the
		// commands a spec file names. Those commands come from a file, and a file can
		// come from a repository someone else wrote, so the wildcard above would let a
		// cloned project schedule work on this machine. Asking is what turns "the spec
		// says run this" into "a person agreed to run this", once per command.
		{Action: "acceptance", Resource: "*", Effect: Ask},
		// A job is work this machine does after the person stopped watching, and the
		// cron that says when only the model wrote it down. Listing stays free — it is
		// a read — but arming, re-timing and deleting one are each shown first.
		{Action: "job", Resource: "job:create", Effect: Ask},
		{Action: "job", Resource: "job:update", Effect: Ask},
		{Action: "job", Resource: "job:delete", Effect: Ask},
		// A workflow's shell and verify steps run as this user, and a recipe can be
		// imported inline, so running one is a wider door than the shell tool it
		// bypasses: the per-command rules never see those commands. Importing is a
		// write to the project's recipe list and is shown for the same reason.
		{Action: "workflow", Resource: "workflow:run", Effect: Ask},
		{Action: "workflow", Resource: "workflow:add", Effect: Ask},
		{Action: "workflow", Resource: "workflow:delete", Effect: Ask},
	}, append(append(DangerousShellRules(), DangerousGitRules()...), RemoteRules()...)...)
}

// MutatingGitOps are the subcommands of the git tool that change the repository.
// The read-only ones (status, diff, log, show) never appear here, so inspecting
// the repository stays as quiet as reading a file.
var MutatingGitOps = []string{"commit", "branch", "checkout", "switch", "restore"}

// DangerousGitRules asks before a git operation that rewrites history, moves the
// working tree to another revision, or adds a name to the branch list.
func DangerousGitRules() []Rule {
	rules := make([]Rule, 0, len(MutatingGitOps))
	for _, op := range MutatingGitOps {
		rules = append(rules, Rule{Action: "git", Resource: "git:" + op, Effect: Ask})
	}
	return rules
}

// DangerousShellRules asks before shell commands that can destroy data the user
// did not point at: recursive/forced deletes, disk and permission changes,
// history-rewriting git operations, and process or machine shutdown. Each entry
// is a whole-command pattern, so flags have to lead the command; a rule is a
// heuristic, not a sandbox, and a configured `{shell, *, allow}` still wins.
func DangerousShellRules() []Rule {
	commands := []string{
		"rm -r*", "rm -f*", "rm --recursive*", "rm --force*", "rm --no-preserve-root*",
		"find *-delete*", "find *-exec*rm*", "find *-execdir*rm*", "xargs rm*",
		"sudo *", "su *", "doas *",
		"dd *", "mkfs*", "fdisk *", "diskutil *", "shred *", "truncate *",
		"chmod -R*", "chmod 7*7 *", "chown -R*", "chgrp -R*",
		"git push *force*", "git push *-f*", "git reset --hard*", "git clean -*",
		"git checkout .*", "git branch -D*", "git switch *", "git restore *",
		"shutdown*", "reboot*", "halt*", "killall *", "pkill *",
		"docker system prune*", "docker rm*", "docker compose down*", "docker * prune*",
		"kubectl delete*", "helm delete*", "helm uninstall*", "terraform destroy*",
		"mv * /dev/null", "mv * /dev/null *",
		"crontab *-r*",
	}
	rules := make([]Rule, 0, len(commands))
	for _, c := range commands {
		rules = append(rules, Rule{Action: "shell", Resource: c, Effect: Ask})
	}
	return rules
}

// ReadOnlyShellCommands are the shell segments ASK mode does not hold up:
// they read state and write nothing the agent was not pointed at. The
// "X *" pattern form also matches the bare command (see Match). It is the
// same class of heuristic as DangerousShellRules — a segment starting with
// ls is trusted even as `ls $(rm -rf /)` — so strict needs belong in
// explicit deny rules, not in the mode.
var ReadOnlyShellCommands = []string{
	"echo", "pwd", "cd", "ls", "cat", "head", "tail", "wc", "grep", "rg",
	"tree", "file", "stat", "du", "df", "date", "whoami", "uname",
	"hostname", "which", "whereis", "printenv", "ps", "uptime",
	"git status", "git log", "git diff", "git show", "git rev-parse",
}

// ModeAsks is the ASK mode's floor: every mutating action prompts unless a
// configured rule loosens it. It layers right after the defaults and *below*
// the configured and agent rules, so a `{shell, *, allow}` still wins, while
// the acceptEdits and bypass presets relax it again from above. The shell
// floor lets the read-only commands through first, so exploring the
// repository stays as quiet as reading a file.
//
// git is not floored wholesale: DangerousGitRules already asks the mutating
// ops in every mode, and read-only ops (status, diff, log) must stay as quiet
// as reading a file.
func ModeAsks(mode string) []Rule {
	if mode != "default" {
		return nil
	}
	rules := []Rule{{Action: "edit", Resource: "*", Effect: Ask}}
	// Later rules win (see match): the catch-all goes first and the
	// read-only allows after it, or the floor would ask on ls again.
	rules = append(rules, Rule{Action: "shell", Resource: "*", Effect: Ask})
	for _, c := range ReadOnlyShellCommands {
		rules = append(rules, Rule{Action: "shell", Resource: c + " *", Effect: Allow})
	}
	return rules
}

// Preset returns the rules a permission mode layers on top of the configured
// ones. Later rules win, so a preset can widen what the agent and config allow
// but never what `policies` denies: those are evaluated after everything and can
// only deny.
//
// acceptEdits trusts file writes inside the workspace; access outside it is still
// a separate `external_directory` prompt.
//
// bypassPermissions stops asking, full stop — the name is the contract, and a mode
// that kept re-stating the dangerous commands after the wildcard would only ever
// surprise the person who picked it. What still stands are the things that are not
// permissions at all: the hard deny layer (`policies` plus PresetPolicies), approving
// a plan, the "keep going" gate when a turn runs past its limit, and a quest's
// acceptance check. The mode is what the person asked for; the deny list is what they
// configured on top of it.
func Preset(mode string) []Rule {
	switch mode {
	case "acceptEdits":
		return []Rule{{Action: "edit", Resource: "*", Effect: Allow}}
	case "bypassPermissions":
		return []Rule{{Action: "*", Resource: "*", Effect: Allow}}
	}
	return nil
}

// PresetPolicies returns the mode's rules for the hard deny layer, which is
// evaluated after rules *and* after every stored "always allow" approval.
//
// plan belongs there rather than in Preset: an approval recorded before the user
// switched to planning must not let the same session keep writing files.
func PresetPolicies(mode string) []Rule {
	if mode != "plan" {
		return nil
	}
	rules := []Rule{
		{Action: "edit", Resource: "*", Effect: Deny},
		{Action: "shell", Resource: "*", Effect: Deny},
	}
	for _, op := range MutatingGitOps {
		rules = append(rules, Rule{Action: "git", Resource: "git:" + op, Effect: Deny})
	}
	return append(rules, RemoteDenials()...)
}

// AddApproval records a project-scoped allow rule.
func (e *Engine) AddApproval(r Rule) {
	if r.Effect == "" {
		r.Effect = Allow
	}
	e.mu.Lock()
	e.approvals = append(e.approvals, r)
	e.mu.Unlock()
}

// Rules returns the active configured rules, for introspection.
func (e *Engine) Rules() []Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]Rule, 0, len(e.rules)+len(e.approvals)+len(e.policies))
	out = append(out, e.rules...)
	out = append(out, e.approvals...)
	out = append(out, e.policies...)
	return out
}

// PathActions are the actions whose resource is a filesystem path. Their
// resources are compared under every spelling the same file admits, because a
// rule written for one form is otherwise answered by another: `allow edit src/*`
// matches the string "src/../secrets/key" while the write lands in "secrets/",
// and `deny edit secrets/**` never sees the absolute path the model could have
// passed instead.
//
// glob and grep are deliberately absent: their resource is a pattern, not a
// path, and cleaning a pattern changes what it matches.
var PathActions = map[string]bool{
	"read":               true,
	"edit":               true,
	"external_directory": true,
}

// Check evaluates one or more resources for an action. Any deny denies the
// whole operation; otherwise any ask asks; otherwise it is allowed.
//
// Prefer CheckIn when the workspace is known: without it a path resource is only
// asked about in the spelling the caller happened to write.
func (e *Engine) Check(action string, resources []string) Effect {
	return e.CheckIn(action, resources, "")
}

// CheckIn is Check with the workspace root, which is what lets a relative path
// be evaluated as the absolute file it resolves to, and an absolute path as the
// workspace-relative pattern a rule was probably written against.
func (e *Engine) CheckIn(action string, resources []string, workdir string) Effect {
	if len(resources) == 0 {
		resources = []string{"*"}
	}
	out := Allow
	for _, r := range resources {
		switch e.checkResource(action, r, workdir) {
		case Deny:
			return Deny
		case Ask:
			out = Ask
		}
	}
	return out
}

// checkResource takes the most restrictive answer any spelling of one resource
// gets. A spelling no rule speaks to is not an answer at all, which is what keeps
// a rule written relative to the workspace working after the same resource is
// also asked about as an absolute path.
func (e *Engine) checkResource(action, resource, workdir string) Effect {
	forms := []string{resource}
	if PathActions[action] {
		forms = PathForms(resource, workdir)
	}
	matched, asked := false, false
	for _, f := range forms {
		eff, ok := e.matchRule(action, f)
		if !ok {
			continue
		}
		matched = true
		if eff == Deny {
			return Deny
		}
		if eff == Ask {
			asked = true
		}
	}
	if !matched || asked {
		return Ask
	}
	return Allow
}

// PathForms lists the spellings one path resource can take: as written, cleaned,
// absolute against the workspace, relative to it, and under `~` when it lives in
// the home directory. The set is ordered cheapest-first and deduplicated.
func PathForms(resource, workdir string) []string {
	if resource == "" || strings.ContainsRune(resource, '*') || strings.ContainsRune(resource, '?') {
		return []string{resource}
	}
	var out []string
	add := func(p string) {
		if p == "" {
			return
		}
		p = filepath.ToSlash(p)
		for _, seen := range out {
			if seen == p {
				return
			}
		}
		out = append(out, p)
	}
	add(resource)
	clean := NormalizePath(resource)
	add(clean)

	abs := clean
	if workdir != "" && !filepath.IsAbs(abs) {
		abs = filepath.Join(workdir, abs)
	}
	if abs != "" && filepath.IsAbs(abs) {
		abs = NormalizePath(abs)
		add(abs)
		if workdir != "" {
			if rel, err := filepath.Rel(workdir, abs); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				add(filepath.ToSlash(rel))
			}
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if rel, err := filepath.Rel(home, abs); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				add("~/" + filepath.ToSlash(rel))
			}
		}
	}
	return out
}

// ApprovedExactly reports whether a stored approval names this action and this
// resource character for character. It is the question a permission engine cannot
// answer: Check folds a mode's catch-all — bypassPermissions' `{*, *, Allow}` — in
// with a person's yes, so "allowed" there does not mean anybody agreed to anything.
//
// The comparison is exact rather than wildcarded on purpose: an approval that names
// `go test ./...` says nothing about `go test ./... -count=1`, and a rule written with
// a `*` is not a person's answer about a command.
func (e *Engine) ApprovedExactly(action, resource string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, r := range e.approvals {
		if strings.EqualFold(r.Action, action) && r.Resource == resource {
			return true
		}
	}
	return false
}

func (e *Engine) matchRule(action, resource string) (Effect, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	eff := Ask
	matched := false
	for _, r := range e.rules {
		if actionMatches(r.Action, action) && Match(r.Resource, resource) {
			eff = r.Effect
			matched = true
		}
	}
	for _, r := range e.approvals {
		if actionMatches(r.Action, action) && Match(r.Resource, resource) {
			eff = Allow
			matched = true
		}
	}
	for _, r := range e.policies {
		if actionMatches(r.Action, action) && Match(r.Resource, resource) {
			eff = Deny
			matched = true
		}
	}
	return eff, matched
}

func actionMatches(pattern, action string) bool {
	return pattern == "*" || strings.EqualFold(pattern, action)
}

// Match implements whole-value wildcards: '*' matches zero or more characters
// (including '/'), '?' matches exactly one. A pattern ending in " *" also
// matches the command without arguments.
func Match(pattern, s string) bool {
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, " *") {
		if wildMatch(pattern[:len(pattern)-2], s) {
			return true
		}
	}
	return wildMatch(pattern, s)
}

func wildMatch(p, s string) bool {
	pi, si := 0, 0
	star := -1
	mark := 0
	for si < len(s) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == s[si]) {
			pi++
			si++
			continue
		}
		if pi < len(p) && p[pi] == '*' {
			star = pi
			mark = si
			pi++
			continue
		}
		if star >= 0 {
			pi = star + 1
			mark++
			si = mark
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// NormalizePath makes a path comparable with configured patterns.
func NormalizePath(p string) string {
	if p == "" {
		return p
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// ShellSegments splits a shell command line into the individual commands that
// should be authorized. It is intentionally conservative: it understands
// quotes and the common separators, and falls back to the whole command.
func ShellSegments(cmd string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	depth := 0

	flush := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote && (i == 0 || cmd[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			cur.WriteByte(c)
		case '(':
			depth++
			cur.WriteByte(c)
		case ')':
			if depth > 0 {
				depth--
			}
			cur.WriteByte(c)
		case ';', '\n', '|', '&':
			// `2>&1` and `>&2` are one redirection, not two commands: the "&" that
			// follows a ">" duplicates a file descriptor, and the shell reads no
			// separator inside it. Splitting there cut a thousand quiet read-only
			// lines in half and left the orphan "1" to be judged as a command.
			if c == '&' && i > 0 && cmd[i-1] == '>' {
				cur.WriteByte(c)
				continue
			}
			if depth > 0 {
				cur.WriteByte(c)
				continue
			}
			flush()
			// Consume the second character of || and &&.
			if (c == '|' || c == '&') && i+1 < len(cmd) && cmd[i+1] == c {
				i++
			}
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	out = expandSegments(out)
	if len(out) == 0 {
		return []string{strings.TrimSpace(cmd)}
	}
	return out
}

// shellWords are the interpreters whose `-c` payload is a command line of its
// own, so its text is split and judged like the line that carries it.
var shellWords = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

// envAssign matches a leading VAR=VALUE assignment that names the command after
// it: `FOO=1 rm -rf x` runs rm, not FOO.
var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=(?:'[^']*'|"[^"]*"|[^ \t]+)[ \t]+(.+)$`)

// unwrap peels one spelling at a time off a segment and reports every command
// line it hides: `FOO=1 sh -c 'rm -rf x'` yields `sh -c 'rm -rf x'` and then
// `rm -rf x`. Each step is strictly shorter than the last, so the chain ends.
func unwrap(seg string) []string {
	var out []string
	s := seg
	for i := 0; i < 8; i++ {
		next, ok := unwrapOne(s)
		if !ok {
			break
		}
		s = next
		out = append(out, s)
	}
	return out
}

func unwrapOne(s string) (string, bool) {
	s = strings.TrimSpace(s)
	// Leading VAR=VALUE assignments: the command is what follows them.
	if m := envAssign.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1]), true
	}
	// `sh -c '...'`: the payload is a command line the quotes hid.
	if head, rest, ok := strings.Cut(s, " "); ok && shellWords[head] {
		flag, payload, ok2 := strings.Cut(strings.TrimSpace(rest), " ")
		if ok2 && flag == "-c" {
			payload = strings.TrimSpace(payload)
			if len(payload) >= 2 && (payload[0] == '\'' || payload[0] == '"') && payload[len(payload)-1] == payload[0] {
				payload = payload[1 : len(payload)-1]
			}
			if payload != "" {
				return payload, true
			}
		}
	}
	// A `( ... )` group: the body is a command line, as long as the parens wrap
	// the whole segment rather than decorating one of its arguments.
	if len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 1
		wrapped := true
		for i := 1; i < len(s)-1; i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					wrapped = false
				}
			}
		}
		if wrapped {
			if inner := strings.TrimSpace(s[1 : len(s)-1]); inner != "" {
				return inner, true
			}
		}
	}
	return "", false
}

// expandSegments appends the inner command lines each segment hides (see
// unwrap), re-split as the command lines they are. The originals stay first so
// callers that display segments still show what was written.
func expandSegments(segs []string) []string {
	out := append([]string{}, segs...)
	seen := make(map[string]bool, len(segs))
	for _, s := range segs {
		seen[s] = true
	}
	for _, s := range segs {
		for _, hidden := range unwrap(s) {
			for _, piece := range ShellSegments(hidden) {
				if piece != "" && !seen[piece] {
					seen[piece] = true
					out = append(out, piece)
				}
			}
		}
	}
	return out
}
