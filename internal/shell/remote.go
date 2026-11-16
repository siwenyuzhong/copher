package shell

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Reaching another machine is done with the system ssh program, not an in-process
// client, on purpose. known_hosts, agent forwarding, ProxyJump and a person's
// ~/.ssh/config are the parts that decide whether a host is trusted at all, and an
// implementation that reimplements them decides quietly when it gets one wrong.
//
// What the far side runs is always a single argument handed to the login shell, so
// the only place the local argv can be injected is the target name — which is why
// every piece of it is checked before it reaches an argument list.

// RemoteOptions names one machine and how to reach it.
type RemoteOptions struct {
	// SSH is the ssh program. "ssh" from PATH when empty.
	SSH string
	// Alias is the name the permission rule, the confirmation dialog and the audit
	// row carry. It is never what ssh resolves.
	Alias string
	// Address is what ssh is given: a host, or an ssh config alias when the
	// configuration declared no address of its own.
	Address string
	User    string
	Port    int
	// ConnectTimeout bounds the handshake, so a host that answers nothing cannot
	// hold a turn open for the length of TCP's own patience.
	ConnectTimeout time.Duration
	// ControlPersist is how long one connection stays open per host. It is what
	// makes the second command on a server cost nothing rather than another
	// handshake, which is the difference between a remote session that feels live
	// and one that feels like a script.
	ControlPersist time.Duration
	// TTY asks the far side for a pseudo-terminal. An interactive program — an
	// editor, a pager, a monitor, anything that reads a password — behaves
	// differently without one, which is why the terminal tool asks and a one-shot
	// command does not: the one-shot's output is read as text and a pty would
	// rewrite every newline in it.
	TTY bool
	// ControlPath overrides where the shared connection is parked. Empty asks for
	// the per-user cache directory and, if that is not writable or the name would not
	// fit the socket, gives up on reuse rather than on the command.
	ControlPath string
	// IdentityFile is the key this machine is reached with, when a person named one.
	// Empty leaves the choice to ssh and the ssh agent, which is right most of the
	// time; naming a key is also what makes IdentitiesOnly meaningful.
	IdentityFile string
	// AskPass is an already-built SSH_ASKPASS value: the environment a passphrase is
	// handed to ssh through without becoming an argument. Nil for a host whose key no
	// passphrase unlocks, which is the common case and the one where BatchMode is the
	// honest setting.
	AskPass *AskPass
}

// RemoteTarget builds the [user@]host argument ssh is given.
func (o RemoteOptions) RemoteTarget() (string, error) {
	target := strings.TrimSpace(o.Address)
	if target == "" {
		target = strings.TrimSpace(o.Alias)
	}
	if target == "" {
		return "", errors.New("remote: no host to reach")
	}
	// A target beginning with "-" is an ssh option wearing a hostname: the classic
	// way `-oProxyCommand=…` arrives is as a value that was supposed to be a name.
	// Whitespace and "=" are refused for the same family of reason.
	if strings.HasPrefix(target, "-") || strings.ContainsAny(target, " \t\n\r=") {
		return "", fmt.Errorf("remote: host %q cannot be used as an ssh target", target)
	}
	user := strings.TrimSpace(o.User)
	if user != "" {
		if strings.HasPrefix(user, "-") || strings.ContainsAny(user, " \t\n\r=@") {
			return "", fmt.Errorf("remote: user %q cannot be used as an ssh user", user)
		}
		target = user + "@" + target
	}
	return target, nil
}

// Argv assembles the ssh invocation for one command line on the far side. An empty
// command opens the login shell itself, which is what an interactive remote
// terminal is.
func (o RemoteOptions) Argv(command string) (exe string, args []string, err error) {
	target, err := o.RemoteTarget()
	if err != nil {
		return "", nil, err
	}
	exe = o.SSH
	if exe == "" {
		exe = "ssh"
	}
	args = []string{
		// BatchMode: no prompt ssh has no way to answer. A passphrase-protected key
		// that is not in the agent is a visible failure rather than a turn waiting
		// on a keyboard nobody is at.
		//
		// A configured passphrase is the one exception, and it is narrow: ssh is
		// handed an askpass program that answers with that passphrase and nothing
		// else, so a host that wants a password is handed the wrong secret and
		// refuses. Password authentication stays unsupported rather than becoming a
		// way for a credential to reach a command line.
		"-o", batchMode(o.AskPass != nil),
		"-o", "StrictHostKeyChecking=accept-new",
	}
	if o.IdentityFile != "" {
		if !ValidLocalPath(o.IdentityFile) {
			return "", nil, fmt.Errorf("remote: identity file %q cannot be passed to ssh", o.IdentityFile)
		}
		args = append(args, "-i", o.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	timeout := o.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	args = append(args, "-o", "ConnectTimeout="+strconv.Itoa(int(timeout.Seconds())))
	if path := o.controlPath(); path != "" {
		persist := o.ControlPersist
		if persist <= 0 {
			persist = time.Hour
		}
		args = append(args,
			"-o", "ControlMaster=auto",
			"-o", "ControlPath="+path,
			"-o", "ControlPersist="+strconv.Itoa(int(persist.Minutes()))+"m",
		)
	}
	if o.TTY {
		args = append(args, "-tt")
	} else {
		args = append(args, "-T")
	}
	if o.Port > 0 {
		args = append(args, "-p", strconv.Itoa(o.Port))
	}
	args = append(args, target)
	if strings.TrimSpace(command) == "" {
		return exe, args, nil
	}
	return exe, append(args, command), nil
}

// batchMode is the ssh option that decides whether the program may stop and ask.
func batchMode(askPass bool) string {
	if askPass {
		return "BatchMode=no"
	}
	return "BatchMode=yes"
}

// ValidRemotePath reports whether a path can be written on the far side inside a
// script: it is put between single quotes, where a quote, a backslash or a space is
// not a cosmetic problem but the end of the string and the start of the shell's
// reading of whatever follows.
//
// config.Validate refuses a configured one at load; this is the same check at the
// place the string actually becomes part of a script, so a caller that built the
// options by hand cannot be the one that got it wrong.
func ValidRemotePath(p string) bool {
	if p == "" || len(p) > 512 {
		return false
	}
	if p[0] != '/' && !strings.HasPrefix(p, "~/") {
		return false
	}
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		switch r {
		case '_', '-', '/', '.', '~', '+', '@', ',':
			continue
		}
		return false
	}
	return true
}

// ValidLocalPath reports whether a path this program was handed can be passed to ssh
// as its own argument. Leading "-" is the whole of the worry: it is how an option
// arrives wearing the shape of a filename.
func ValidLocalPath(p string) bool {
	if p == "" || len(p) > 4096 {
		return false
	}
	if strings.HasPrefix(p, "-") {
		return false
	}
	return !strings.ContainsAny(p, "\n\r\x00")
}

// ExtraEnv is the environment one ssh invocation needs beyond the caller's own: the
// passphrase helper and nothing else. It is kept out of Argv because an argument is
// visible to every process on the machine, and out of any log because the transcript is
// read back by people who never needed the secret.
func (o RemoteOptions) ExtraEnv() []string {
	if o.AskPass == nil {
		return nil
	}
	return o.AskPass.Env()
}

// sunPathBytes is the budget a Unix socket name is given: the kernel is handed a
// sockaddr_un whose sun_path is a fixed array, and a name that does not fit inside it
// is refused outright rather than truncated. macOS allows 104 bytes including the
// terminator, Linux 108.
//
// This is not a theoretical limit. The socket name used to be ssh's own `%C` — a
// forty-character digest — parked in a cache directory that on an ordinary home path is
// already forty-four bytes long, and ssh appends a randomised suffix when it binds the
// listening socket, so the whole thing reached a hundred and nine bytes. Every remote
// command then died with `unix_listener: path … too long for Unix domain socket` before
// it had authenticated anything, exit 255, and the sentence was easy to misread as the
// server refusing a key when it was this machine's directory layout refusing a filename.
func sunPathBytes() int {
	if runtime.GOOS == "darwin" {
		return 104
	}
	return 108
}

// socketHeadroom is what ssh puts after the name it was given when it binds: observed
// as a dot and sixteen characters. It is rounded up because the cost of guessing low is
// the failure described above, and the cost of guessing high is one fewer reused
// connection.
const socketHeadroom = 24

// socketBudget is the longest name this program may hand to ssh.
func socketBudget() int {
	if n := sunPathBytes() - socketHeadroom; n > 0 {
		return n
	}
	return 0
}

// controlPath is where the shared connection to this machine is parked, and "" when
// there is nowhere it fits. Reuse is a latency optimisation, so a directory that cannot
// be made or a name that cannot be held is answered by leaving the options out: a
// command that handshakes twice is still a command that runs, and one that cannot bind
// its socket is not.
//
// A configured path is honoured — with `~` expanded, the directory created, and its
// length judged after ssh's own tokens are filled in, because the person who wrote it
// chose the place and we do not get to pretend we know their filesystem better. What it
// is not allowed to do is fail: a configured name too long for the socket is dropped in
// favour of the built-in short one, which reaches the same machine.
func (o RemoteOptions) controlPath() string {
	name, err := o.socketName()
	if err != nil {
		return ""
	}
	budget := socketBudget()
	if p, ok := o.configuredSocket(name, budget); ok {
		return p
	}
	for _, dir := range socketDirs() {
		if len(dir)+1+len(name) > budget {
			continue
		}
		if made := takeSocketPath(dir); made != "" {
			full := filepath.Join(dir, name)
			reapDeadSocket(full)
			return full
		}
	}
	return ""
}

// configuredSocket is the person's own answer for where the socket goes, when they gave
// one and it can actually be used: `~` expanded, ssh's tokens left in place for ssh to
// fill — their meaning is what makes one socket per connection, and a concrete name
// computed here would throw that away — the directory made because ssh does not make it,
// and the length judged on what ssh will end up binding.
//
// A value with no token in it names one file for every machine, and ssh will not share a
// socket between two destinations, so the per-destination digest is appended rather than
// leaving a name quietly held by whichever host was reached first.
func (o RemoteOptions) configuredSocket(name string, budget int) (string, bool) {
	p := expandHome(strings.TrimSpace(o.ControlPath))
	if p == "" {
		return "", false
	}
	if !strings.Contains(p, "%") {
		p = strings.TrimRight(p, "/") + "-" + name
	}
	full := expandSocketTokens(p, o, name)
	if len(full) > budget {
		return "", false
	}
	if takeSocketPath(filepath.Dir(full)) == "" {
		return "", false
	}
	reapDeadSocket(full)
	return p, true
}

// expandHome is the `~/…` a person writes in a configuration file. ssh does not read the
// configuration the way a shell does, so the tilde has to become a path here or it names
// a directory literally called "~".
func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~"))
}

// socketName is the built-in socket's file name: a fixed-length digest of the
// connection it stands for. It has to be per-destination — ssh will not share one
// socket between two different machines — and it has to be short, which is the whole
// reason `%C` is not used: forty hex characters is a quarter of the budget above.
func (o RemoteOptions) socketName() (string, error) {
	target, err := o.RemoteTarget()
	if err != nil {
		return "", err
	}
	user := strings.TrimSpace(o.User)
	if user == "" {
		user = "-"
	}
	sum := sha256.Sum256([]byte(user + "@" + target + ":" + strconv.Itoa(o.Port)))
	return "m-" + hex.EncodeToString(sum[:])[:12], nil
}

// expandSocketTokens fills in ssh's own tokens well enough to measure the name it
// builds. The values are known here — this is the same connection — so the estimate is
// the real length for the tokens that matter rather than a guess with a fudge factor.
func expandSocketTokens(p string, o RemoteOptions, name string) string {
	target, err := o.RemoteTarget()
	if err != nil {
		target = "host"
	}
	user := strings.TrimSpace(o.User)
	if user == "" {
		user = "user"
	}
	port := o.Port
	if port <= 0 {
		port = 22
	}
	p = expandHome(p)
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '%' || i+1 >= len(p) {
			b.WriteByte(p[i])
			continue
		}
		i++
		switch p[i] {
		case '%':
			b.WriteByte('%')
		case 'C':
			// ssh's own digest of the connection parameters: sha1, printed as hex.
			b.WriteString(strings.Repeat("0", 40))
		case 'h', 'n':
			b.WriteString(target)
		case 'r':
			b.WriteString(user)
		case 'p':
			b.WriteString(strconv.Itoa(port))
		case 'l', 'L':
			if hn, err := os.Hostname(); err == nil {
				b.WriteString(hn)
			} else {
				b.WriteString("localhost")
			}
		case 'd':
			b.WriteString(filepath.Dir(p))
		case 'u':
			b.WriteString(strconv.Itoa(os.Getuid()))
		default:
			// A token this measure does not know still has to be counted. The ssh
			// manual keeps them short — a name, an id, a port — so the per-destination
			// digest, which is what a real one would cost here, is the estimate.
			b.WriteString(name)
		}
	}
	return b.String()
}

// socketDirs are the places a socket may be parked, shortest first: the per-user cache
// directory, which is the right home for this, and a system temp directory that is
// there for the machine whose home path is long enough to have already spent the budget
// twice over. A container's long home directory is not a reason a command cannot reach
// a server.
func socketDirs() []string {
	out := make([]string, 0, 2)
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = filepath.Join(dir, "copher", "ssh")
		for _, seen := range out {
			if seen == dir {
				return
			}
		}
		out = append(out, dir)
	}
	if base, err := os.UserCacheDir(); err == nil {
		add(base)
	}
	// /tmp rather than os.TempDir(): on macOS the per-user temp directory is itself a
	// hundred-byte path under /private/var/folders, which is the thing being escaped.
	add("/tmp")
	return out
}

// takeSocketPath makes the directory a socket is going to live in and reports whether
// it got there. ssh does not create the directory of a configured ControlPath, so a
// place that does not exist would be a failure of the connection rather than of the
// preference, and the caller's answer to that is the next candidate.
func takeSocketPath(dir string) string {
	if dir == "" || dir == "/" || dir == "." {
		return dir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

// reapDeadSocket removes a control socket that nothing is listening on.
//
// A master connection that was killed rather than closed leaves its socket file
// behind, and ssh refuses to bind over a name that already exists — which would make
// one crash the last time this machine could be reached, until somebody found and
// deleted a file under a cache directory. Only a socket is removed, only when a dial
// says no listener answered, and only once it is older than a minute, because a master
// that is being started this second is the same shape from here and is not stale.
func reapDeadSocket(path string) {
	if strings.ContainsRune(path, '%') {
		return // an unexpanded template names nothing we are allowed to delete
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return
	}
	if time.Since(fi.ModTime()) < time.Minute {
		return
	}
	conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return
	}
	_ = os.Remove(path)
}

// SentinelMarker is the prefix of the two lines the remote side is asked to print
// around a command. The names are checked for the characters a shell would treat
// as something other than a word before one is ever embedded in a script.
const sentinelMarker = "__CPHER_REMOTE__"

// ValidToken reports whether a call identifier can be safely placed inside the
// remote script line.
func ValidToken(token string) bool {
	if token == "" || len(token) > 64 {
		return false
	}
	for _, r := range token {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// RemoteScript wraps a command so its exit status survives the trip.
//
// ssh's own exit status describes the connection, not the command: a host key
// refused, a shell that refused to start and a program that failed all arrive as a
// non-zero ssh. The status that matters is the one the far shell printed, and it can
// only be asked for in the same line of script, before anything else overwrites it.
func RemoteScript(command, token string) (string, error) {
	return RemoteScriptWith(ScriptOptions{Command: command, Token: token})
}

// ScriptOptions is one wrapped remote command: what to run, how to recognise its
// boundaries, and whether the machine should keep a copy of what it was asked to do.
type ScriptOptions struct {
	Command string
	Token   string
	// Log is a path on the far machine. Empty writes nothing there.
	Log string
	// Header names who asked, for the far-side log line. It is written by this
	// program rather than by a model, and it is still checked, because a string that
	// breaks the quoting breaks the record it was meant to protect.
	Header string
}

// RemoteScriptWith wraps a command, and optionally makes the far shell append its own
// copy of what happened.
//
// The local audit row is this program's account of the command. The far log is the
// machine's: what it was asked to run, everything it printed and the status it gave
// back, written by the shell that ran it. It survives a database that is rotated,
// wiped or left on a laptop that was replaced, and it is the copy to compare the
// account against when the two disagree about what happened.
//
// With a log to keep, the output is written to a file first and then sent both to this
// connection and to the log. A command that filled the screen as it ran now fills it
// when it finishes, which is the price of a record that cannot be forged by whoever
// reads it; a command whose output is wanted live belongs in a terminal.
func RemoteScriptWith(o ScriptOptions) (string, error) {
	if !ValidToken(o.Token) {
		return "", fmt.Errorf("remote: call id %q cannot be used as a marker", o.Token)
	}
	if strings.TrimSpace(o.Command) == "" {
		return "", errors.New("remote: no command to run")
	}
	if o.Log == "" {
		// The status is read on the line after the command, so a command ending without
		// a separator still cannot run into the capture.
		return fmt.Sprintf("echo %s%s:begin\n%s\n__copher_rc=$?\necho %s%s:end:$__copher_rc\nexit $__copher_rc",
			sentinelMarker, o.Token, o.Command, sentinelMarker, o.Token), nil
	}
	if !ValidRemotePath(o.Log) {
		return "", fmt.Errorf("remote: log path %q cannot be written on the far side", o.Log)
	}
	header := strings.TrimSpace(o.Header)
	if header == "" {
		header = "call=" + o.Token
	}
	if !validLogField(header) {
		return "", fmt.Errorf("remote: log header %q cannot be written on the far side", header)
	}
	marker := sentinelMarker + o.Token
	// The command goes into the far log encoded rather than as it was written: it is
	// text with newlines in it, and a log whose records are not lines is a log nobody
	// can read back after the fact. Decoding it is one command, and the verbatim text is
	// in the local row as well.
	cmdB64 := base64.StdEncoding.EncodeToString([]byte(o.Command))
	if len(cmdB64) > 8192 {
		// A command long enough to be a payload is not worth a line in a log; the
		// hash still ties the record to the one the client kept.
		sum := sha256.Sum256([]byte(o.Command))
		cmdB64 = "sha256:" + hex.EncodeToString(sum[:])
	}
	// One record, three parts: who asked and what for, everything the command printed,
	// and the status it gave. Each is a line, so the log can be read with the tools a
	// person already has on that machine.
	record := "{ printf '%s\\n' '" + header + "' 'cmd_b64=" + cmdB64 + "' 'end'; cat \"$__copher_f\"; printf 'rc=%s end\\n' \"$__copher_rc\"; } >>\"$__copher_log\" 2>/dev/null"
	return strings.Join([]string{
		`__copher_log=` + logExpression(o.Log),
		`mkdir -p "$(dirname "$__copher_log" 2>/dev/null)" 2>/dev/null`,
		// mktemp is not on every far shell, and a fixed name would collide with the
		// command that ran before it; the call id is unique per command already.
		`__copher_f="${TMPDIR:-/tmp}/copher-$$.` + o.Token + `"`,
		`echo '` + marker + `:begin'`,
		// The command runs with its output collected, so the same bytes can be handed
		// to this connection and appended to the log without either being a summary of
		// the other.
		"{ " + o.Command + "; } >\"$__copher_f\" 2>&1",
		`__copher_rc=$?`,
		`cat "$__copher_f"`,
		record,
		`rm -f "$__copher_f"`,
		`echo ` + marker + `:end:$__copher_rc`,
		`exit $__copher_rc`,
	}, "\n"), nil
}

// logExpression is the path as the far shell should see it.
//
// A leading "~" only expands outside quotes, and quoting is the only thing that makes a
// path with a comma or a plus in it survive — so the home directory is spelled the way
// the shell can be given either. Embedding the rest in double quotes is safe because
// ValidRemotePath ruled out every character that could expand or close them.
func logExpression(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return `"$HOME/` + rest + `"`
	}
	return `"` + p + `"`
}

// validLogField is the same rule as a path, with the extra allowance a readable header
// needs: spaces to separate its fields.
func validLogField(s string) bool {
	if s == "" || len(s) > 512 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '-', r == '/', r == '.', r == '~', r == '+', r == '@', r == ',', r == ':', r == '=', r == ' ':
		default:
			return false
		}
	}
	return true
}

// RemoteResult is what a wrapped command came back as.
type RemoteResult struct {
	// Body is the output with the two marker lines taken out.
	Body string
	// Code is the exit status the far shell reported. -1 when the marker never
	// arrived, which means the connection or the shell failed rather than the
	// command, and ssh's own status is the only answer there is.
	Code int
	// Completed says the closing marker was seen.
	Completed bool
}

// ParseRemoteResult reads the markers out of raw output.
//
// The markers are searched for rather than expected at the start of a line: a
// pseudo-terminal doubles every break, and a program that prints its last line
// without one runs that line into the closing marker. Both are the far shell
// answering exactly as it was asked.
func ParseRemoteResult(raw, token string) RemoteResult {
	marker := sentinelMarker + token
	startTag, endTag := marker+":begin", marker+":end"
	carrier := strings.ReplaceAll(raw, "\r\n", "\n")

	code, completed := -1, false
	body := carrier
	// The status is read from the last closing marker in the stream. A program that
	// printed the marker itself — a log of an earlier run, a file being read — must
	// not answer for the command that is still running.
	if i := strings.LastIndex(carrier, endTag); i >= 0 {
		rest := carrier[i+len(endTag):]
		if j := strings.IndexByte(rest, '\n'); j >= 0 {
			rest = rest[:j]
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(rest), ":")); err == nil {
			code, completed = n, true
		}
		body = carrier[:i]
	}
	// Whatever came before the opening marker is not this command's output: ssh's own
	// words, a banner the login shell printed.
	if j := strings.Index(body, startTag); j >= 0 {
		body = strings.TrimPrefix(body[j+len(startTag):], "\n")
	}
	// The break the marker's own line ended on belongs to the capture, not to the
	// program, and goes whether or not the status arrived.
	return RemoteResult{Body: strings.TrimSuffix(body, "\n"), Code: code, Completed: completed}
}
