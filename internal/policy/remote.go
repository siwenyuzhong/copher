package policy

import (
	"strings"
)

// The remote actions are separate from "shell" for one reason: a person's
// "always allow" is stored as an exact action-plus-resource pair, and an approval
// given while looking at a test box must never be the answer for the same command
// on production. A distinct action makes that impossible rather than merely
// unlikely, because a `shell` approval cannot match a `shell_remote` request at
// all — no rule ordering or wildcard has to be gotten right for it to hold.
const (
	// ActionShellRemote is a command on another machine that is not provably
	// read-only. It asks, by default, in every mode.
	ActionShellRemote = "shell_remote"
	// ActionShellRemoteRead is a command on another machine that has been shown to
	// read state and write nothing. It is quiet, and still recorded.
	ActionShellRemoteRead = "shell_remote_read"
	// ActionShellRemoteOpaque is a command whose effect cannot be judged from its
	// text: an interpreter, a substitution, a heredoc. No allowlist quiets it.
	ActionShellRemoteOpaque = "shell_remote_opaque"

	// ActionAttachRemote is the ask for watching another conversation's live
	// terminal that is attached to a machine this process can reach.
	ActionAttachRemote = "attach_remote"

	// ActionRemoteRestore is the write-back of the copy taken before a change. It is
	// its own action rather than another shell_remote because the approval a person
	// gave covered a command they read, and putting the disk back overwrites whatever
	// that command and everything since has done. Nobody is served by an approval
	// that quietly means both.
	ActionRemoteRestore = "remote_restore"
)

// remoteSeparator splits the host from the command inside a resource. A host name
// carrying it would be misread as part of the command, so ValidHost refuses one.
const remoteSeparator = ":"

// ValidHost reports whether a host may be used as the first part of a remote
// resource.
func ValidHost(host string) bool {
	if host == "" || strings.ContainsAny(host, remoteSeparator+" \t\n") {
		return false
	}
	return !strings.Contains(host, "..")
}

// RemoteResource names which machine a command is about.
func RemoteResource(host, command string) string {
	return host + remoteSeparator + command
}

// SplitRemoteResource reads the host back out of a resource a rule or an approval
// names. It reports false for a resource that carries no host, including one a
// person typed a colon into.
func SplitRemoteResource(resource string) (host, command string, ok bool) {
	i := strings.Index(resource, remoteSeparator)
	if i <= 0 {
		return "", "", false
	}
	h := resource[:i]
	if !ValidHost(h) {
		return "", "", false
	}
	return h, resource[i+1:], true
}

// transportCommands are the programs whose only job is to run something on, or move
// bytes to, another machine. A line that starts with one of them is a remote command
// typed into the local shell, and it has to be authorized as the remote command it
// is: the same actions, the same host-named resource, the same per-machine "always
// allow". Without this, `ssh prod 'systemctl restart x'` is approved as a local
// string and every guarantee the remote inventory exists to give — labels, auditing
// on the machine itself, an approval that cannot cross from staging to prod — is
// bypassed by a line the classifier cannot read anyway.
var transportCommands = map[string]bool{"ssh": true, "scp": true, "sftp": true, "rsync": true}

// sshValueOpts are the ssh and sftp flags that consume the token after them. A
// parser that misses one mistakes the key file for the destination. Flags that are
// boolean for ssh (-f, -N, -t, -X) are not here; the few whose meaning differs
// across the two programs (-s, -u) take values for sftp, where getting the host
// right matters more than the rare flag.
var sshValueOpts = map[string]bool{
	"-b": true, "-c": true, "-D": true, "-d": true, "-E": true, "-F": true,
	"-i": true, "-J": true, "-l": true, "-L": true, "-m": true, "-O": true,
	"-o": true, "-p": true, "-P": true, "-Q": true, "-R": true, "-S": true,
	"-s": true, "-u": true, "-w": true, "-W": true,
}

// RemoteTransport reads the machine a locally-typed command line reaches, and what
// it runs there. It answers for one segment; a caller holding a compound line walks
// the segments.
//
// ok names a line whose head is a transport, after sshpass and the privilege
// wrappers are peeled in front of it. remote is the command line the far shell
// runs — empty for the shapes whose effect the text cannot show: an interactive
// ssh or sftp, or a file mover where either end may be the machine. label is a
// credential-free rendering of the line: sshpass and the password it was handed
// are dropped from it, so a stored approval never carries a secret. user is the
// login the line asks for, from `user@host`, `-l` or `-o User=`, empty when the
// line names none; it is not part of the resource an approval signs, but a caller
// that runs the line on somebody else's behalf has to know when it asked for a
// different person than the one on file.
//
// A head the parser cannot step over ends the line as not-a-transport rather than
// a guess: a misread host would mislabel the approval a person signs, and the
// local path already asks for a line it cannot read.
func RemoteTransport(cmd string) (host, remote, label, user string, ok bool) {
	_, host, remote, label, user, ok = TransportLine(cmd)
	return
}

// TransportLine is RemoteTransport with the transport program named: head is the
// word the line reaches through — "ssh", "scp", "sftp", "rsync" — after sshpass and
// the privilege wrappers are peeled. A caller that only labels or weighs a line
// needs host and remote; a caller that decides *how* to run it needs to know which
// program the model typed, because the shapes that move bytes between machines have
// no far command line to run at all.
func TransportLine(cmd string) (head, host, remote, label, user string, ok bool) {
	words := strings.Fields(cmd)
	head = ""
	for {
		if len(words) == 0 {
			return "", "", "", "", "", false
		}
		head = baseName(words[0])
		if transportCommands[head] {
			break
		}
		switch head {
		case "sshpass":
			// Drop sshpass and every password option it was handed, whatever spelling
			// carried the secret: `-p pw`, glued `-ppw`, `--password=pw`, `-f file`.
			rest := words[1:]
			for len(rest) > 0 && isSSHPassOpt(rest[0]) {
				if sshPassOptTakesArg(rest[0]) {
					if len(rest) < 2 {
						return "", "", "", "", "", false
					}
					rest = rest[2:]
				} else {
					rest = rest[1:]
				}
			}
			words = rest
		default:
			if !isWrapperName(head) {
				return "", "", "", "", "", false
			}
			// Drop the wrapper and its leading flags. A flag that eats the word after
			// it (`sudo -u root ssh …`) leaves that word at the head, which is neither
			// a wrapper nor a transport: the parse ends there and the line is answered
			// locally, which for these lines means it asks anyway.
			rest := words[1:]
			for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
				rest = rest[1:]
			}
			words = rest
		}
	}

	switch head {
	case "ssh", "sftp":
		h, r, l, u, ok := sshDestination(head, words)
		if !ok {
			return "", "", "", "", "", false
		}
		return head, h, r, l, u, true
	case "scp", "rsync":
		h, r, l, u, ok := fileMoverDestination(words)
		if !ok {
			return "", "", "", "", "", false
		}
		return head, h, r, l, u, true
	}
	return "", "", "", "", "", false
}

// unquote drops the quote characters strings.Fields keeps but the shell would eat.
// A host or a command read through them mislabels everything behind it.
func unquote(word string) string {
	return strings.Trim(word, "'\"")
}

// joinWords renders peeled words the way the far shell will read them, which is
// also what makes an approval stored here match the same command typed through the
// `host` argument.
func joinWords(words []string) string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if u := unquote(w); u != "" {
			out = append(out, u)
		}
	}
	return strings.Join(out, " ")
}

// sshDestination reads [user@]host and the command behind it out of ssh or sftp
// arguments. Without a trailing command the line opens a shell on the far machine,
// and what happens there is not written anywhere in the line: that answer is the
// interactive shape, remote empty.
//
// The `-o` options are read as well, because models write this line in two pieces:
// `ssh -o HostName=203.0.113.10 "df -h"` puts the command where ssh reads a machine
// and names the machine in a flag instead. OpenSSH lets `-o HostName=` stand for the
// destination — the positional word is what the configuration is matched against and
// HostName says what is actually connected to — so a parser that reads only the
// positional half of such a line names the wrong machine in the approval a person
// signs, and misses the command entirely. What this answers is the machine the
// connection reaches and everything the model meant to run on it.
func sshDestination(head string, words []string) (host, remote, label, user string, ok bool) {
	rest := words[1:]
	var cfgHost, cfgUser, flagUser string
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		if sshValueOpts[rest[0]] {
			if len(rest) < 2 {
				return "", "", "", "", false
			}
			switch rest[0] {
			case "-o":
				noteSSHOption(rest[1], &cfgHost, &cfgUser)
			case "-l":
				noteLogin(rest[1], &flagUser)
			}
			rest = rest[2:]
			continue
		}
		// `-oHostName=…` glued into one word is the same option: getopt hands the
		// rest of the word to `-o` when no space separates them.
		if opt, glued := strings.CutPrefix(rest[0], "-o"); glued && opt != "" {
			noteSSHOption(opt, &cfgHost, &cfgUser)
			rest = rest[1:]
			continue
		}
		rest = rest[1:]
	}
	if len(rest) == 0 {
		// `ssh` naming no machine at all: nothing to route, nothing to label.
		// An option that named one is a different line: ssh has an address and no
		// command, which is a session opened on that machine.
		if ValidHost(cfgHost) {
			return cfgHost, "", joinWords(words), sshUser(cfgUser, flagUser, ""), true
		}
		return "", "", "", "", false
	}
	// The destination slot, split the way ssh splits it: a login in front of an @
	// and the machine's name behind it. sftp takes host:/starting-directory; ssh
	// takes no colon at all — an unbracketed IPv6 address or a malformed line is
	// not worth an approval under a guessed host.
	slot := rest[0]
	tok := unquote(slot)
	slotUser, name := "", tok
	if head == "sftp" {
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = name[:i]
		}
		if strings.ContainsAny(name, "/=") {
			name = ""
		}
	} else if strings.ContainsAny(name, ":/=") {
		name = ""
	}
	if i := strings.LastIndexByte(name, '@'); i >= 0 {
		slotUser, name = name[:i], name[i+1:]
	}
	user = sshUser(cfgUser, flagUser, slotUser)
	named := ValidHost(name) && !unclosedQuote(slot)
	addressed := ValidHost(cfgHost)
	quotedSlot := slot != "" && (slot[0] == '"' || slot[0] == '\'')
	switch {
	case head == "ssh" && addressed && (!named || (quotedSlot && len(rest) == 1)):
		// The machine is named by the option, so what is left is the work: either it
		// is not a machine's name at all — a quoted run with a space in it, which
		// ssh itself refuses with "hostname contains invalid characters" — or it is
		// one quoted string and nothing after it, and people quote commands.
		//
		// A slot that said only a login (`root@`) is the user, not work.
		tail := rest
		if name == "" && slotUser != "" {
			tail = rest[1:]
		}
		return cfgHost, joinWords(tail), joinWords(words), user, true
	case addressed && named:
		// Both halves present: the connection goes where HostName says and the
		// slot's word is the name the configuration was matched by, which ssh does
		// not run. Approving the address is the point — an alias that reaches
		// another machine is exactly what an approval must not miss.
		return cfgHost, joinWords(rest[1:]), joinWords(words), user, true
	case named:
		return name, joinWords(rest[1:]), joinWords(words), user, true
	case addressed:
		// A machine named by an option with a destination slot that says nothing
		// readable: the line opens a session there, which is the shape whose effect
		// the text cannot show — and for sftp there is no command line to show.
		return cfgHost, "", joinWords(words), user, true
	}
	// The word in the slot is not a machine's name and no option named one: this
	// line does not reach anywhere the parser can say.
	return "", "", "", "", false
}

// unclosedQuote says the word opens a quote it does not close in the same word,
// which is the mark strings.Fields leaves behind on one shell argument carrying a
// space inside it.
func unclosedQuote(word string) bool {
	if word == "" {
		return false
	}
	q := word[0]
	if q != '"' && q != '\'' {
		return false
	}
	return !strings.ContainsRune(word[1:], rune(q))
}

// sshUser is the login a line asks for, in the order ssh reads them: the option,
// then the flag, then the `user@` written in front of the machine's name.
func sshUser(option, flag, slot string) string {
	if option != "" {
		return option
	}
	if flag != "" {
		return flag
	}
	return slot
}

// noteSSHOption picks the two ssh options that say where a line goes and who logs in
// there. Option names are case-insensitive, as ssh_config's are, and the first
// obtained value is the one ssh uses — a later `-o HostName=` does not replace it.
func noteSSHOption(word string, host, user *string) {
	key, value, found := strings.Cut(unquote(word), "=")
	if !found || value == "" {
		return
	}
	value = unquote(value)
	if strings.ContainsAny(value, "%`$") {
		// A token, not a name: `%h` stands for the destination word and a backquote
		// or `$` asks the local shell or ssh to expand something first. A host cannot
		// be read off such a value, and pretending otherwise would put an
		// unexpandable string in front of a person signing an approval.
		return
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "hostname":
		if *host == "" {
			*host = value
		}
	case "user":
		if *user == "" {
			*user = value
		}
	}
}

// noteLogin keeps `-l deploy`, ssh's own flag for the login name.
func noteLogin(word string, user *string) {
	if u := unquote(word); u != "" && *user == "" {
		*user = u
	}
}

// fileMoverDestination reads the far machine out of scp or rsync arguments: one
// host:path, or an rsync:// URL, anywhere in the words names it, and a line with
// neither is a local copy that belongs to the local classifier. Which end is read
// and which is written cannot be told from the words with confidence —
// `scp host:/x ./y` pulls, `scp ./y host:/x` pushes — so the effect stays opaque
// (remote empty) and the label carries the whole peeled line.
func fileMoverDestination(words []string) (host, remote, label, user string, ok bool) {
	for _, tok := range words[1:] {
		tok = unquote(tok)
		if strings.HasPrefix(tok, "-") {
			continue
		}
		var h string
		if strings.HasPrefix(tok, "rsync://") {
			h, _, _ = strings.Cut(strings.TrimPrefix(tok, "rsync://"), "/")
			if i := strings.LastIndexByte(h, '@'); i >= 0 {
				user, h = h[:i], h[i+1:]
			}
		} else {
			var pathPart string
			var found bool
			h, pathPart, found = strings.Cut(tok, ":")
			if !found || pathPart == "" {
				continue
			}
			h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
			if i := strings.LastIndexByte(h, '@'); i >= 0 {
				user, h = h[:i], h[i+1:]
			}
		}
		if i := strings.LastIndexByte(h, ':'); i >= 0 {
			h = h[:i] // rsync://host:port/path
		}
		if h == "" || strings.Contains(h, "/") || !ValidHost(h) || isLocalName(h) {
			continue
		}
		return h, "", joinWords(words), user, true
	}
	return "", "", "", "", false
}

// baseName strips the directory from a program word, so /usr/bin/ssh is still ssh.
func baseName(word string) string {
	if i := strings.LastIndexByte(word, '/'); i >= 0 {
		return word[i+1:]
	}
	return word
}

// isWrapperName recognizes the privilege wrappers that may stand in front of a
// transport. It reads the same list the local classifier peels, so the two cannot
// disagree about who is standing in front of a command.
func isWrapperName(head string) bool {
	for _, w := range wrappers {
		if head == w {
			return true
		}
	}
	return false
}

// isLocalName rejects the host-shaped tokens that are actually local: `scp a:2 b`
// is not reaching a machine named "a", and `scp C:file host:/x` has a Windows drive
// letter, not a hostname, in front.
func isLocalName(h string) bool {
	if len(h) == 1 {
		return true
	}
	switch strings.ToLower(h) {
	case "localhost":
		return true
	}
	return false
}

// isSSHPassOpt reports whether the token after sshpass is one of its password
// options.
func isSSHPassOpt(tok string) bool {
	switch {
	case tok == "-e", tok == "-d", tok == "-a": // env / fd / argument-file, no following word
		return true
	case strings.HasPrefix(tok, "-p") && len(tok) > 2: // -pPASSWORD glued
		return true
	case strings.HasPrefix(tok, "--password="): // long form carries the secret itself
		return true
	case tok == "-p", tok == "-f", tok == "-P": // password / password-file / prompt regex
		return true
	}
	return false
}

func sshPassOptTakesArg(tok string) bool {
	return tok == "-p" || tok == "-f" || tok == "-P"
}

// AuthorizeRemote decides what a command line on another machine has to be asked
// about, and under which of the three remote actions.
//
// Every segment is named so that an approval covers the command a person read, not
// a pipeline that happened to begin with it: `ls | sh` asks about `sh`.
func AuthorizeRemote(host, command string) (action string, resources []string, severity Severity) {
	segments := ShellSegments(command)
	if len(segments) == 0 {
		segments = []string{strings.TrimSpace(command)}
	}
	risk, severity := Classify(command)
	resources = make([]string, 0, len(segments))
	for _, s := range segments {
		resources = append(resources, RemoteResource(host, s))
	}
	switch risk {
	case RiskReadOnly:
		return ActionShellRemoteRead, resources, severity
	case RiskOpaque:
		return ActionShellRemoteOpaque, resources, severity
	default:
		return ActionShellRemote, resources, severity
	}
}

// IsRemoteAction says whether an action reaches across the network, so that the
// audit trail knows to keep it. A local command a rule allowed is the expected path
// and is not recorded, while a remote one is, however innocent the classifier judged
// it.
//
// Watching is in this list alongside the commands. It is the one remote action with
// no command text to record, and it still answers the question a trail is read to
// answer afterwards, which is who was looking at that machine while it was being
// driven.
func IsRemoteAction(action string) bool {
	switch action {
	case ActionShellRemote, ActionShellRemoteRead, ActionShellRemoteOpaque,
		ActionAttachRemote, ActionRemoteRestore:
		return true
	}
	return false
}

// RemoteRules is the remote floor: inspecting a server stays as quiet as reading a
// file, and everything else asks. It sits in the defaults, so a configuration can
// still narrow it for a named host — `{shell_remote, "staging-*:systemctl restart *",
// allow}` is a thing a team should be able to write — and the hard policy layer can
// still forbid a host outright.
func RemoteRules() []Rule {
	return []Rule{
		{Action: ActionShellRemote, Resource: "*", Effect: Ask},
		{Action: ActionShellRemoteOpaque, Resource: "*", Effect: Ask},
		{Action: ActionShellRemoteRead, Resource: "*", Effect: Allow},
		// Watching a server's live shell is not a read of the repository, and the frame
		// protocol that carries it also carries keystrokes. So it asks, once, per host —
		// and the answer is storable, because a person who has said "let me see prod-web"
		// should not be asked again for the next tab on the same machine.
		{Action: ActionAttachRemote, Resource: "*", Effect: Ask},
		// Putting a machine back is a write the person has to see the handle for: the
		// copy's hash is what says which moment they are returning to, and it is the
		// only thing in the request that could be confused.
		{Action: ActionRemoteRestore, Resource: "*", Effect: Ask},
	}
}

// RemoteFloor is what each remote action is answered with before a configuration rule
// or a stored approval says otherwise. It exists so a listing can name the promise
// rather than have each reader re-read RemoteRules and guess which of the four actions
// a row belongs to.
func RemoteFloor() map[string]Effect {
	floor := make(map[string]Effect, 5)
	for _, r := range RemoteRules() {
		floor[r.Action] = r.Effect
	}
	return floor
}

// DangerousRemoteRules is what a permissive mode is not allowed to quiet.
//
// `bypassPermissions` means a person stopped wanting to be asked about their own
// working tree. It has never meant that every server the person can reach should
// accept writes without anybody looking: a remote machine has no undo journal, no
// workspace boundary and no sandbox around it, so the only check it gets is this
// one. The two catch-alls are restated after the mode's `{*, *, Allow}`, which is
// where the local dangerous-command list is restated for the same reason.
//
// Watching a live shell is not restated here. A permissive mode has said it will not
// be asked about this machine's files, and a view of a server is nearer to reading a
// file than to writing one — and the row it still writes, because IsRemoteAction
// covers the action, says who was looking.
func DangerousRemoteRules() []Rule {
	return []Rule{
		{Action: ActionShellRemote, Resource: "*", Effect: Ask},
		{Action: ActionShellRemoteOpaque, Resource: "*", Effect: Ask},
		// A restore is restated because it is a write, and a permissive mode said
		// nothing about writes on somebody else's machine. It is also the action most
		// likely to be reached for in a hurry, which is when a mistake is made.
		{Action: ActionRemoteRestore, Resource: "*", Effect: Ask},
	}
}

// RemoteDenials is plan mode's answer: nothing runs anywhere, including the read
// half of it, which is what the local shell is denied under as well.
func RemoteDenials() []Rule {
	return []Rule{
		{Action: ActionShellRemote, Resource: "*", Effect: Deny},
		{Action: ActionShellRemoteRead, Resource: "*", Effect: Deny},
		{Action: ActionShellRemoteOpaque, Resource: "*", Effect: Deny},
		// A live view of a server is not a read-only inspection of the repository.
		{Action: ActionAttachRemote, Resource: "*", Effect: Deny},
		// A plan is allowed to say what a machine would look like before a change, and
		// is not allowed to make one — which is what going back to a copy is.
		{Action: ActionRemoteRestore, Resource: "*", Effect: Deny},
	}
}
