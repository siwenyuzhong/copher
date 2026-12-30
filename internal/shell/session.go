// Package shell keeps command shells alive between tool calls, so a changed
// directory or an exported variable survives the turn that set it.
package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrBusy means another command has not finished in this shell yet.
var ErrBusy = errors.New("the shell is still running another command")

// ErrGone means the shell process has already exited.
var ErrGone = errors.New("the shell has exited")

// ErrNoStdin means a running command cannot be given input, because the shell it
// runs in has no second descriptor to read it from. It is a different answer from
// ErrGone on purpose: the shell is alive and the next command will still run, so
// the way forward is another command line rather than another shell.
var ErrNoStdin = errors.New("this shell cannot type into a running command")

// ErrNotFound means no shell with that ID exists.
var ErrNotFound = errors.New("unknown shell id")

// ringBytes bounds how much output a session keeps. A command that prints more
// than this loses its beginning to readers, which is what the dropped count
// reported alongside a read is for.
const ringBytes = 1 << 20

// State is what a session is doing.
type State string

const (
	StateIdle    State = "idle"
	StateRunning State = "running"
	StateExited  State = "exited"
)

// markerWord heads the line the shell prints after each command. It is a fixed
// word plus a per-session token, so a command that prints the word itself cannot
// be mistaken for the end of that command.
const markerWord = "@@CPHER@@"

// Sessions holds the live shells of every conversation. It outlives a turn: the
// point of a persistent shell is that the next turn inherits its working
// directory and environment.
type Sessions struct {
	mu   sync.Mutex
	seq  int
	byID map[string]*Session
	// order is insertion order, which is what a listing must show: a map hands
	// back shells in an order that changes between two identical calls.
	order []string
}

// NewSessions returns an empty set.
func NewSessions() *Sessions { return &Sessions{byID: map[string]*Session{}} }

// Options configures one session.
type Options struct {
	// Scope is the conversation that owns the session. Listing and cleanup are per
	// scope, so one chat cannot kill another chat's shells.
	Scope string
	Cwd   string
	Env   []string
	// Launcher overrides the interpreter; nil uses the platform default.
	Launcher *Launcher
	// Ring bounds retained output. Zero uses the default.
	Ring int
	// Sandbox confines the interpreter when the configuration asks for it. It is
	// ignored when the launcher already reaches a container, because the two are
	// alternatives and applying the weaker one over the stronger would only add a
	// way for the shell to fail to start.
	Sandbox *Sandbox
}

// Start launches a shell, proves it works by asking it for its own status, and
// registers it. A shell that never answers is not worth handing back: the caller
// would only find out on the first real command.
func (m *Sessions) Start(ctx context.Context, opt Options) (*Session, error) {
	l := opt.Launcher
	if l == nil {
		l = DefaultLauncher()
	}
	if l == nil || l.Exe == "" {
		return nil, errors.New("no command interpreter is available on this platform")
	}
	if !l.Persistent {
		return nil, fmt.Errorf("%s cannot be driven as a live session; use the shell tool for one command at a time",
			filepath.Base(l.Exe))
	}
	// The confinement is applied by withSandbox below, and a sandbox that cannot wrap
	// the interpreter makes it refuse: the silent fallback this used to guard against by
	// hand is now impossible to reach, which is the better answer of the two.
	size := opt.Ring
	if size <= 0 {
		size = ringBytes
	}
	cwd := opt.Cwd
	if cwd == "" {
		cwd = l.DefaultCwd()
	}

	s := &Session{
		r:       ring{max: size},
		Scope:   opt.Scope,
		Env:     opt.Env,
		state:   StateIdle,
		token:   newToken(),
		ch:      make(chan struct{}),
		Started: time.Now().UTC(),
	}
	s.marker = markerWord + " " + s.token + " "
	s.markerCmd = l.MarkerCommand(s.token)

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	sl, err := l.withSandbox(opt.Sandbox)
	if err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	// Whether a command can be handed its own input stream is settled here, once,
	// from the launcher that is about to be confined. Every later command line and
	// every Write has to agree with what the process was actually given, and
	// guessing it from the argv would be guessing at a descriptor.
	s.noFD3 = sl.NoCommandFD3
	stdin, err := s.spawn(sl, cwd, opt.Env, pr, pw)
	if err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	s.in = stdin
	go s.pump(pr)
	go func() {
		// The reaper is what turns "the process is gone" into a state change, and
		// it releases the file descriptors exec holds for us.
		err := s.cmd.Wait()
		s.markExited(err)
	}()

	m.mu.Lock()
	m.seq++
	s.ID = fmt.Sprintf("sh%d", m.seq)
	m.byID[s.ID] = s
	m.order = append(m.order, s.ID)
	m.mu.Unlock()

	probe, err := s.wait(ctx, "", 5*time.Second)
	if err != nil {
		m.Remove(s.ID)
		return nil, err
	}
	// A shell that exits during the probe is not a usable session: the caller would
	// only find out when a command it believed had run turned out never to have.
	if s.State() == StateExited {
		m.Remove(s.ID)
		return nil, fmt.Errorf("the shell %s exited as soon as it started", filepath.Base(l.Exe))
	}
	if probe.Running {
		m.Remove(s.ID)
		return nil, fmt.Errorf("the shell %s started but never answered", filepath.Base(l.Exe))
	}
	return s, nil
}

// spawn wires the child's descriptors and starts it. The write end of the output
// pipe belongs to the child alone: keeping our own copy open would mean the reader
// never sees the shell exit.
func (s *Session) spawn(l *Launcher, cwd string, env []string, pr, pw *os.File) (io.WriteCloser, error) {
	cmd := exec.Command(l.Exe, l.Args...)
	cmd.Dir = cwd
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	// The command stream is the shell's standard input; a second pipe becomes fd 3,
	// which is what a running command reads when it reads a line.
	//
	// A shell inside a container is not given one: a container is entered with the
	// three standard streams and no others, so the descriptor would belong to the
	// docker client on this side and mean nothing on that one. Such a shell's
	// commands read from nowhere instead, which is what commandLine arranges and
	// Write refuses.
	var feedIn, feedOut *os.File
	var err error
	if !l.NoCommandFD3 {
		feedIn, feedOut, err = os.Pipe()
		if err != nil {
			return nil, err
		}
		cmd.ExtraFiles = []*os.File{feedIn}
	}
	SetProcGroup(cmd)
	applyRestrictedToken(cmd, sandboxToken(l.Sandbox))
	in, err := cmd.StdinPipe()
	if err != nil {
		closeBoth(feedIn, feedOut)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		in.Close()
		closeBoth(feedIn, feedOut)
		return nil, err
	}
	pw.Close()
	if feedIn != nil {
		feedIn.Close()
	}
	s.feed = feedOut
	s.cmd = cmd
	return in, nil
}

// closeBoth releases a pipe whose other end was never handed to anybody. A nil
// end, which is what a container shell has, is not a thing to close.
func closeBoth(a, b *os.File) {
	if a != nil {
		a.Close()
	}
	if b != nil {
		b.Close()
	}
}

// commandLine is what a command becomes on the shell's stdin. The brace group gives
// the command a standard input of its own, which is the pipe Write feeds: without it
// a program that reads a line would take the marker line for its input, and the
// shell would never get to report the command finished.
//
// A body with a line starting in a closing brace would end the group early, and a
// command ending on a line continuation would swallow the line after it, so both are
// sent unwrapped with a blank line between instead: the marker then stays in the
// command stream, which nothing but the shell reads.
func (s *Session) commandLine(command string) string {
	if oddBackslashes(command) {
		command += "\n"
	}
	if s.noFD3 {
		// No descriptor to read from, so the command is given the empty one. This
		// is the same answer a one-shot command already gets on the host, and it is
		// the only one that keeps the marker line in the shell's own stream: a
		// command that read a line would otherwise take the marker for its input
		// and the shell would never report the command finished.
		if !groupable(command) {
			return command + "\n\n" + s.markerCmd
		}
		return "{ \n" + command + "\n\n} < /dev/null\n" + s.markerCmd
	}
	if !groupable(command) {
		return command + "\n\n" + s.markerCmd
	}
	return "{ \n" + command + "\n\n} 0<&3\n" + s.markerCmd
}

// groupable is whether a command can be wrapped in a brace group without the wrapper
// changing what the command says.
func groupable(command string) bool {
	for _, line := range strings.Split(command, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "}") {
			return false
		}
	}
	return true
}

// oddBackslashes is whether a command ends on a line continuation: an odd run of
// backslashes means the last one escaped the newline rather than itself.
func oddBackslashes(command string) bool {
	tail := strings.TrimRight(command, " \t\r")
	n := 0
	for i := len(tail) - 1; i >= 0 && tail[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// without drops one element from an ID list.
func without(ids []string, id string) []string {
	out := ids[:0]
	for _, v := range ids {
		if v != id {
			out = append(out, v)
		}
	}
	return out
}

func newToken() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.Itoa(os.Getpid()%100000)
}

// Get returns one session.
func (m *Sessions) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}

// List returns the sessions of one scope.
func (m *Sessions) List(scope string) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, id := range m.order {
		if s := m.byID[id]; s != nil && s.Scope == scope {
			out = append(out, s)
		}
	}
	return out
}

// Remove kills and forgets one session.
func (m *Sessions) Remove(id string) {
	m.mu.Lock()
	s, ok := m.byID[id]
	if ok {
		delete(m.byID, id)
		m.order = without(m.order, id)
	}
	m.mu.Unlock()
	if ok {
		s.Kill()
	}
}

// RemoveScope kills every shell of one conversation and reports how many went. The
// shells of other conversations keep their place in the listing.
func (m *Sessions) RemoveScope(scope string) int {
	m.mu.Lock()
	var gone []*Session
	var keep []string
	for _, id := range m.order {
		if s := m.byID[id]; s != nil && s.Scope == scope {
			gone = append(gone, s)
			delete(m.byID, id)
			continue
		}
		keep = append(keep, id)
	}
	m.order = keep
	m.mu.Unlock()
	for _, s := range gone {
		s.Kill()
	}
	return len(gone)
}

// RemoveAll kills every shell, which is what shutting the program down means: a
// conversation's shells are not ours to leave running after it is gone.
func (m *Sessions) RemoveAll() int {
	m.mu.Lock()
	gone := make([]*Session, 0, len(m.byID))
	for _, id := range m.order {
		if s := m.byID[id]; s != nil {
			gone = append(gone, s)
		}
	}
	m.byID = map[string]*Session{}
	m.order = nil
	m.mu.Unlock()
	for _, s := range gone {
		s.Kill()
	}
	return len(gone)
}

// Count is the number of live shells, so a leaked one is at least visible.
func (m *Sessions) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byID)
}

// Session is one long-lived shell process.
type Session struct {
	ID      string
	Scope   string
	Env     []string
	Started time.Time

	token     string
	marker    string // the line prefix this shell prints, searched for in its output
	markerCmd string // the line written to stdin to make it print that
	// noFD3 is the shell's own record that a running command was not given a
	// descriptor to read its input from, which is what a container shell looks
	// like from here.
	noFD3 bool

	cmd *exec.Cmd
	in  io.WriteCloser
	// feed is the write end of the pipe a running command reads its own standard
	// input from, which is fd 3 in the shell. It is nil for a shell that was
	// started inside a container, where there is no way to hand the process a
	// fourth descriptor at all.
	feed *os.File

	mu    sync.Mutex
	cwd   string
	state State
	err   error
	exit  int
	r     ring
	mark  int64         // offset of the last marker applied, so an old one cannot end a new command
	ch    chan struct{} // closed and replaced on every output or state event
}

// Cwd is the working directory the shell last reported.
func (s *Session) Cwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cwd
}

// State reports what the shell is doing.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Exit is the status of the last finished command, -1 before there was one.
func (s *Session) Exit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exit
}

// Pid is the shell process ID, which is how a person finds it with ps.
func (s *Session) Pid() int {
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Run writes a command and waits up to wait for the shell to finish it. A wait of
// zero returns as soon as the command is handed over, which is what a program that
// never exits needs: the caller keeps polling.
func (s *Session) Run(ctx context.Context, command string, wait time.Duration) (*Result, error) {
	return s.wait(ctx, command, wait)
}

func (s *Session) wait(ctx context.Context, command string, wait time.Duration) (*Result, error) {
	s.mu.Lock()
	if s.state == StateExited {
		err := s.err
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %v", ErrGone, err)
	}
	if s.state == StateRunning {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	start := s.r.total
	s.state = StateRunning
	s.exit = -1
	s.mu.Unlock()

	line := s.markerCmd
	if command != "" {
		line = s.commandLine(command)
	}
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.mu.Lock()
		s.state = StateIdle
		s.mu.Unlock()
		return nil, err
	}
	if wait <= 0 {
		return s.snapshot(start), nil
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		done := s.state != StateRunning
		ch := s.ch
		s.mu.Unlock()
		if done {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return s.snapshot(start), ctx.Err()
		case <-deadline.C:
			// Still running, and that is the answer: a server started here keeps
			// serving and the caller can poll it.
			return s.snapshot(start), nil
		}
	}
	return s.snapshot(start), nil
}

// snapshot collects everything produced since start. The running flag comes from
// the shell's own state, not from what the caller hoped for.
func (s *Session) snapshot(start int64) *Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := &Result{
		Exit:    s.exit,
		Cwd:     s.cwd,
		Running: s.state == StateRunning,
	}
	res.Output, res.Dropped = s.r.since(start)
	res.Cursor = s.r.total
	return res
}

// Result is what one command produced.
type Result struct {
	Output string
	// Dropped counts bytes the ring already forgot, so a caller can tell "nothing
	// happened" from "it printed four megabytes and the start is gone".
	Dropped int64
	Exit    int
	Cwd     string
	Running bool
	Cursor  int64
}

// Read delivers the output from cursor onward, at most max bytes. A partial read
// leaves the cursor behind so the next poll continues where this one stopped.
func (s *Session) Read(cursor int64, max int) (text string, next int64, dropped int64, state State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text, next, dropped = s.r.read(cursor, max)
	state = s.state
	return
}

// WaitIdle blocks until the shell leaves the running state, the deadline passes,
// or ctx is done. A caller that polled a background command uses this instead of
// burning a turn on a sleep loop.
func (s *Session) WaitIdle(ctx context.Context, timeout time.Duration) error {
	var timer *time.Timer
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
	}
	for {
		s.mu.Lock()
		state := s.state
		ch := s.ch
		s.mu.Unlock()
		if state != StateRunning {
			return nil
		}
		var due <-chan time.Time
		if timer != nil {
			due = timer.C
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-due:
			return nil
		}
	}
}

// Write sends raw bytes to the standard input of whatever the shell is running, for
// a program sitting at a prompt rather than for a command line.
func (s *Session) Write(text string) error {
	s.mu.Lock()
	exited := s.state == StateExited
	feed := s.feed
	s.mu.Unlock()
	if exited {
		return ErrGone
	}
	if feed == nil {
		if s.noFD3 {
			return ErrNoStdin
		}
		return ErrGone
	}
	_, err := io.WriteString(feed, text)
	return err
}

// Kill terminates the shell and everything it started. The state changes here
// rather than waiting for the reaper, because "is this shell still usable" has to
// be answered correctly the moment the caller asked for it to stop.
func (s *Session) Kill() {
	if s.in != nil {
		s.in.Close()
	}
	s.mu.Lock()
	feed := s.feed
	s.feed = nil
	s.mu.Unlock()
	if feed != nil {
		// Closing the write end is what unblocks a program waiting on input, so a
		// killed shell does not leave a reader hanging.
		feed.Close()
	}
	if s.cmd != nil {
		KillGroup(s.cmd)
	}
	s.mu.Lock()
	if s.state != StateExited {
		s.err = errors.New("killed")
		s.state = StateExited
		s.signalLocked()
	}
	s.mu.Unlock()
}

func (s *Session) markExited(err error) {
	s.mu.Lock()
	if s.state != StateExited {
		s.err = err
		s.state = StateExited
		s.signalLocked()
	}
	s.mu.Unlock()
}

// pump drains the shell's combined output until it closes.
func (s *Session) pump(r *os.File) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.consume(buf[:n])
		}
		if err != nil {
			r.Close()
			return
		}
	}
}

// consume adds a chunk of output to the ring and looks for the command marker.
func (s *Session) consume(p []byte) {
	s.mu.Lock()
	s.r.append(p)
	s.scanLocked()
	s.signalLocked()
	s.mu.Unlock()
}

// scanLocked finds the marker line the shell was asked to print. It is bookkeeping
// rather than output, so it is cut out of the ring while the ring still holds it,
// and the command's status and directory are recorded.
//
// Only a marker newer than the last one applied counts: if the ring had to forget
// an old marker instead of cutting it, its text stays in the tail and must not be
// mistaken for the end of the command now running.
func (s *Session) scanLocked() {
	const carry = 8 << 10 // a marker line never spans more than this
	tail := s.r.tail(carry)
	i := bytes.Index(tail, []byte(s.marker))
	if i < 0 {
		return
	}
	rest := tail[i+len(s.marker):]
	nl := bytes.IndexByte(rest, '\n')
	if nl < 0 {
		return // the line has not arrived in full yet
	}
	code, cwd := parseMarkerLine(string(rest[:nl]))
	abs := s.r.total - int64(len(tail)) + int64(i)
	if abs <= s.mark {
		return
	}
	s.mark = abs
	if s.r.cut(abs) {
		// cut() also removed the newline that opened the marker line.
		s.mark = s.r.total
	}
	if s.state == StateRunning {
		s.exit = code
		s.state = StateIdle
	}
	if cwd != "" {
		s.cwd = cwd
	}
}

func parseMarkerLine(line string) (int, string) {
	fields := strings.SplitN(strings.TrimSpace(line), " ", 2)
	code := -1
	if len(fields) > 0 {
		if n, err := strconv.Atoi(fields[0]); err == nil {
			code = n
		}
	}
	cwd := ""
	if len(fields) > 1 {
		cwd = strings.TrimSpace(fields[1])
	}
	return code, cwd
}

// signalLocked wakes every waiter with the current state.
func (s *Session) signalLocked() {
	close(s.ch)
	s.ch = make(chan struct{})
}
