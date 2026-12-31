package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// A background command is the one kind of process the model starts and then walks
// away from. The shells in Sessions and the terminals in Terminals both answer to an
// ID; a detached command that answers only to a pid in a line of text can be neither
// read back nor stopped, so nothing about it is recoverable once the turn that
// printed it is gone. This registry is what makes it reachable again.

// BgRunning and BgExited are the two states a detached command is ever in: it
// either still holds a process or it has been reaped.
const (
	BgRunning = "running"
	BgExited  = "exited"

	TaskCommand = "command"
	TaskWait    = "wait"
)

// ExitKind classifies how a detached command ended, which is what a notice and a
// listing both have to render. The string a reader sees is composed by the caller,
// because only the caller knows the deadline it asked for and whether the model
// itself asked for the kill.
type ExitKind int

const (
	ExitRunning ExitKind = iota
	// ExitClean is an exit status of zero.
	ExitClean
	// ExitError is any Wait failure that was not a kill, with Detail() as the reason.
	ExitError
	// ExitTimeout is the deadline taking the group down.
	ExitTimeout
	// ExitKilled is a kill somebody asked for by name.
	ExitKilled
)

// maxFinishedKept bounds how many finished commands stay listed. Their rings are
// the expensive part, and a command that ended an hour ago is worth less than the
// one the model is about to start; the oldest finished entry is forgotten when the
// list needs room.
const maxFinishedKept = 8

// ErrNoBackground means no detached command with that ID is kept any more: either
// it was never started or it finished and a newer command needed its room. Both
// answers are the same to the caller, and neither of them is "it printed nothing".
var ErrNoBackground = errors.New("unknown background command")

// Background is one detached command.
type Background struct {
	ID       string
	Scope    string
	TaskKind string
	Command  string
	Dir      string
	Started  time.Time
	PID      int
	// Timeout is the deadline the command was started with, kept because a reader
	// deciding whether to wait wants to know how much of it is left. For a wait it is
	// the requested duration.
	Timeout time.Duration
	// Seconds is the requested duration for a wait task.
	Seconds float64

	mu       sync.Mutex
	state    string
	out      ring
	kind     ExitKind
	detail   string    // the error text, when the command failed on its own
	finished time.Time // zero until the command is reaped
	readAt   time.Time // zero until the finished result is read with the background tool
	killed   bool      // set before the kill, so the reaper can tell it from a timeout
	ch       chan struct{}

	cmd  *exec.Cmd
	stop context.CancelFunc
}

// BackgroundOptions configures one detached command.
type BackgroundOptions struct {
	// Scope is the conversation that owns the command. Listing, reading and killing
	// are all per scope, so one chat cannot stop another chat's server.
	Scope   string
	Command string // the command line as the model wrote it, for listings
	Exe     string
	Args    []string
	Dir     string
	Env     []string
	// Timeout is the only lever a detached command has against becoming an orphan,
	// so it is required: without one the command outlives the program as well as
	// the turn.
	Timeout time.Duration
	// Output is an extra sink the bytes are copied to — the tool's spill-aware
	// preview. It is written from the command's own goroutine and must be safe.
	Output io.Writer
	// Ring bounds the retained log. Zero uses the default.
	Ring int
	// Max bounds how many commands are running per scope. Zero means unbounded.
	Max int
	// Sandbox confines the command when the configuration asks for it. It is
	// checked, not applied: the command line is expected to be wrapped already, the
	// way Launcher.SandboxOneShot wraps it, and a profile that was asked for but
	// cannot be applied is an error rather than a free pass.
	Sandbox *Sandbox
}

// BackgroundInfo is the stable, JSON-facing view of one detached task.
type BackgroundInfo struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope,omitempty"`
	Kind       string    `json:"kind"`
	Label      string    `json:"label"`
	State      string    `json:"state"`
	PID        int       `json:"pid,omitempty"`
	TimeoutMS  int64     `json:"timeoutMs,omitempty"`
	Seconds    float64   `json:"seconds,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	// ReadAt is when the finished output was last read with the background tool.
	// Zero means nobody has read the result yet; it is the signal that decides
	// whether a finished task still owes the person a conclusion.
	ReadAt time.Time `json:"readAt,omitempty"`
}

// Backgrounds holds the detached commands of every conversation. It outlives a
// turn by design: that is the whole reason a background command exists.
type Backgrounds struct {
	mu    sync.Mutex
	seq   int
	byID  map[string]*Background
	order []string
}

// NewBackgrounds returns an empty set.
func NewBackgrounds() *Backgrounds { return &Backgrounds{byID: map[string]*Background{}} }

// Start launches the command and registers it. The caller's context is deliberately
// dropped: a command asked to run in the background is supposed to outlive the turn
// that started it, and the turn's context ends as soon as the answer is in — so
// without detaching, the very first thing a background command would do is get
// killed.
func (m *Backgrounds) Start(ctx context.Context, opt BackgroundOptions) (*Background, error) {
	if opt.Exe == "" {
		return nil, errors.New("no command to run")
	}
	if opt.Timeout <= 0 {
		return nil, errors.New("a background command needs a timeout")
	}
	// withSandbox would hand back the unconfined launcher, which is exactly the
	// silent fallback a confinement request cannot afford.
	if sb := opt.Sandbox; sb != nil && !sb.Available() {
		return nil, fmt.Errorf("the command is not confined: %s", sb.Reason)
	}
	size := opt.Ring
	if size <= 0 {
		size = ringBytes
	}

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opt.Timeout)
	cmd := exec.CommandContext(runCtx, opt.Exe, opt.Args...)
	cmd.Dir = opt.Dir
	if len(opt.Env) > 0 {
		cmd.Env = opt.Env
	}
	SetProcGroup(cmd)
	applyRestrictedToken(cmd, sandboxToken(opt.Sandbox))

	b := &Background{
		Scope:    opt.Scope,
		TaskKind: TaskCommand,
		Command:  opt.Command,
		Dir:      opt.Dir,
		Started:  time.Now().UTC(),
		Timeout:  opt.Timeout,
		state:    BgRunning,
		out:      ring{max: size},
		ch:       make(chan struct{}),
		cmd:      cmd,
		stop:     cancel,
	}
	// The deadline is the last lever, so it has to take the whole group down rather
	// than just the shell.
	cmd.Cancel = func() error {
		KillGroup(cmd)
		return nil
	}
	sink := io.Writer(b)
	if opt.Output != nil {
		sink = io.MultiWriter(b, opt.Output)
	}
	cmd.Stdout = sink
	cmd.Stderr = sink

	if err := m.register(b, opt.Max); err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		m.Remove(b.ID)
		cancel()
		return nil, err
	}
	b.PID = cmd.Process.Pid

	// exec disarms Cancel once the direct child exits, so a command that
	// backgrounded its real work would leave the deadline and op=kill reaching
	// nothing while the orphan holds the output pipes. Watch the context here too.
	wstop := make(chan struct{})
	go func() {
		select {
		case <-wstop:
		case <-runCtx.Done():
			KillGroup(cmd)
		}
	}()
	go func() {
		// The reaper is what turns "the process is gone" into a state change, and it
		// releases the descriptors exec holds for us.
		err := cmd.Wait()
		close(wstop)
		m.reap(b, err, runCtx.Err())
		cancel()
	}()
	return b, nil
}

// StartWait registers a timer as detached work. It uses the same ids, listing,
// waiting and kill path as a command, but owns no process and survives the turn
// that asked for the wait.
func (m *Backgrounds) StartWait(ctx context.Context, scope string, seconds float64, max int) (*Background, error) {
	if seconds <= 0 {
		return nil, errors.New("a background wait needs a positive duration")
	}
	wait := time.Duration(seconds * float64(time.Second))
	if wait <= 0 {
		return nil, errors.New("background wait duration is too small")
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	b := &Background{
		Scope:    scope,
		TaskKind: TaskWait,
		Command:  fmt.Sprintf("sleep %.3gs", seconds),
		Started:  time.Now().UTC(),
		Timeout:  wait,
		Seconds:  seconds,
		state:    BgRunning,
		ch:       make(chan struct{}),
		stop:     cancel,
	}
	if err := m.register(b, max); err != nil {
		cancel()
		return nil, err
	}
	go func() {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
			m.reap(b, nil, nil)
		case <-runCtx.Done():
			m.reap(b, nil, context.Canceled)
		}
		cancel()
	}()
	return b, nil
}

// register assigns the ID and enforces the per-scope bound. Only a running command
// counts against Max: a finished one is a log, not a process holding CPU.
func (m *Backgrounds) register(b *Background, max int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if max > 0 {
		running := 0
		for _, id := range m.order {
			if e := m.byID[id]; e.Scope == b.Scope && e.State() == BgRunning {
				running++
			}
		}
		if running >= max {
			// The sentence has to read correctly for one command as well as for
			// eight, and it has to say what to do about it.
			return fmt.Errorf("this conversation's background tasks are at their limit of %d; kill one with the background tool first", max)
		}
	}
	for {
		m.seq++
		b.ID = fmt.Sprintf("bg%d", m.seq)
		if _, taken := m.byID[b.ID]; !taken {
			break
		}
	}
	m.byID[b.ID] = b
	m.order = append(m.order, b.ID)
	m.evictLocked(b.ID)
	return nil
}

// evictLocked forgets the finished commands beyond the bound, oldest first. Running
// commands are never dropped: forgetting one the model is still waiting on would be a
// lie about a live process. Neither is `protect`, the command whose own start or exit
// made the trim necessary — it would be a poor deal to read a command's log the
// moment after it ended and be told it had already been forgotten.
func (m *Backgrounds) evictLocked(protect string) {
	for m.countFinishedLocked() > maxFinishedKept {
		drop := ""
		for _, id := range m.order {
			if id != protect && m.byID[id].State() != BgRunning {
				drop = id
				break
			}
		}
		if drop == "" {
			return
		}
		delete(m.byID, drop)
		for i, id := range m.order {
			if id == drop {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
}

func (m *Backgrounds) countFinishedLocked() int {
	n := 0
	for _, id := range m.order {
		if m.byID[id].State() != BgRunning {
			n++
		}
	}
	return n
}

// reap records how the command ended and trims the finished logs, both under the
// registry's lock and before the waiters are woken. A reader that learns a command
// has finished must not learn it at the same moment as finding its log is gone, and
// the command whose own exit made the room is never the one that loses it.
func (m *Backgrounds) reap(b *Background, waitErr, ctxErr error) {
	kind, detail := ExitClean, ""
	switch {
	case b.wasKilled():
		kind = ExitKilled
	case ctxErr == context.DeadlineExceeded:
		kind = ExitTimeout
	case waitErr != nil:
		kind, detail = ExitError, waitErr.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b.setExited(kind, detail)
	m.evictLocked(b.ID)
}

// setExited records how the command ended unless a kill has already said so, and
// wakes the readers. The caller holds the registry's lock, which is the only order in
// which the two locks are ever taken together.
func (b *Background) setExited(kind ExitKind, detail string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == BgExited {
		return
	}
	b.state = BgExited
	b.kind, b.detail = kind, detail
	b.finished = time.Now().UTC()
	b.signalLocked()
}

func (b *Background) wasKilled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.killed
}

// Write is where the command's output lands before anyone reads it. It never fails:
// a log nobody is watching yet is worth keeping, and the ring forgets its own
// beginning.
func (b *Background) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out.append(p)
	return len(p), nil
}

// Read returns the log since cursor, at most max bytes of it, plus how much the
// ring already forgot.
func (b *Background) Read(cursor int64, max int) (text string, next, dropped int64, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	text, next, dropped = b.out.read(cursor, max)
	// A read of a finished result is what closes the loop with the person: the
	// follow-up only asks about tasks whose output nobody has looked at yet.
	if b.state != BgRunning {
		b.readAt = time.Now().UTC()
	}
	return text, next, dropped, b.state
}

// ReadAt reports when the finished result was last read, zero if never.
func (b *Background) ReadAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readAt
}

// Bytes reports how much of the command's output the ring still holds.
func (b *Background) Bytes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.out.buf)
}

// State is BgRunning or BgExited.
func (b *Background) State() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

// Status is the user-facing state: a clean exit, a failure, a timeout and a
// requested kill are different facts even though all four are BgExited inside.
func (b *Background) Status() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == BgRunning {
		return BgRunning
	}
	switch b.kind {
	case ExitError:
		return "failed"
	case ExitTimeout:
		return "timeout"
	case ExitKilled:
		return "killed"
	default:
		return "finished"
	}
}

// Info snapshots the fields shared by the HTTP listing and live task events.
func (b *Background) Info() BackgroundInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	state := BgRunning
	switch b.kind {
	case ExitError:
		state = "failed"
	case ExitTimeout:
		state = "timeout"
	case ExitKilled:
		state = "killed"
	default:
		if b.state != BgRunning {
			state = "finished"
		}
	}
	return BackgroundInfo{
		ID:         b.ID,
		Scope:      b.Scope,
		Kind:       b.TaskKind,
		Label:      b.Command,
		State:      state,
		PID:        b.PID,
		TimeoutMS:  b.Timeout.Milliseconds(),
		Seconds:    b.Seconds,
		Detail:     b.detail,
		StartedAt:  b.Started,
		FinishedAt: b.finished,
		ReadAt:     b.readAt,
	}
}

// Kind classifies how the command ended; it is ExitRunning while it still runs.
func (b *Background) Kind() ExitKind {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.kind
}

// Detail is the error text a command that failed on its own reported, and empty for
// every other way an exit can happen.
func (b *Background) Detail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.detail
}

// Finished is when the command was reaped, or the zero time while it runs.
func (b *Background) Finished() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.finished
}

// Wait blocks until the command is reaped, the timeout passes, or ctx is done. It
// is how a turn checks on a build without burning itself on a sleep loop, so a
// timeout here is not an error: the caller reads the state and moves on.
func (b *Background) Wait(ctx context.Context, timeout time.Duration) error {
	var due <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		due = t.C
	}
	for {
		b.mu.Lock()
		state, ch := b.state, b.ch
		b.mu.Unlock()
		if state != BgRunning {
			return nil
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

// Kill stops the command and everything it started, and reports whether there was
// anything to stop. The state changes here rather than waiting for the reaper,
// because "is it dead yet" has to be answered correctly the moment the caller asked
// for it to die. The whole decision happens under one lock, so a command that
// exited on its own a microsecond earlier cannot be reclassified as killed.
func (b *Background) Kill() bool {
	b.mu.Lock()
	if b.state == BgExited {
		b.mu.Unlock()
		return false
	}
	b.killed = true
	b.state = BgExited
	b.kind = ExitKilled
	b.finished = time.Now().UTC()
	b.signalLocked()
	cmd := b.cmd
	stop := b.stop
	b.mu.Unlock()

	if cmd != nil {
		KillGroup(cmd)
	}
	// The context still holds the deadline; releasing it keeps a cancel func from
	// outliving the process it was set for.
	if stop != nil {
		stop()
	}
	return true
}

// signalLocked closes the current channel so waiters wake. The caller holds b.mu.
func (b *Background) signalLocked() {
	select {
	case <-b.ch:
	default:
		close(b.ch)
	}
	b.ch = make(chan struct{})
}

// Kill stops one command and trims the finished logs, since its exit is one more of
// them. Killing through the registry rather than the command is what keeps the bound
// true after a manual stop as well as after a natural one.
func (m *Backgrounds) Kill(b *Background) bool {
	if !b.Kill() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evictLocked(b.ID)
	return true
}

// Get finds a command by ID.
func (m *Backgrounds) Get(id string) (*Background, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w %q; it may have been forgotten when a newer command needed the room", ErrNoBackground, id)
	}
	return b, nil
}

// List returns the commands of one scope in the order they started. An empty scope
// matches nothing rather than everything: a listing that leaks every conversation's
// commands because a field was left out is the wrong kind of forgiving.
func (m *Backgrounds) List(scope string) []*Background {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Background
	for _, id := range m.order {
		if b := m.byID[id]; b != nil && b.Scope == scope {
			out = append(out, b)
		}
	}
	return out
}

// Infos returns JSON-facing snapshots for one conversation in start order.
func (m *Backgrounds) Infos(scope string) []BackgroundInfo {
	list := m.List(scope)
	out := make([]BackgroundInfo, 0, len(list))
	for _, b := range list {
		out = append(out, b.Info())
	}
	return out
}

// Remove drops one command from the registry, stopping it first if it still runs.
func (m *Backgrounds) Remove(id string) {
	m.mu.Lock()
	b, ok := m.byID[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	delete(m.byID, id)
	for i, other := range m.order {
		if other == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	// The kill is a signal, so it happens after the lock is down: the entry is
	// already unreachable, which is what the caller asked for.
	b.Kill()
}

// RemoveScope stops every command of one conversation, which is what deleting a
// session must do: a server left running by a chat that no longer exists is an
// orphan nobody has a handle to any more.
func (m *Backgrounds) RemoveScope(scope string) int {
	m.mu.Lock()
	var ids []string
	for _, id := range m.order {
		if m.byID[id].Scope == scope {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Remove(id)
	}
	return len(ids)
}

// RemoveAll stops every command, for shutdown.
func (m *Backgrounds) RemoveAll() int {
	m.mu.Lock()
	ids := append([]string{}, m.order...)
	m.mu.Unlock()
	for _, id := range ids {
		m.Remove(id)
	}
	return len(ids)
}

// Count is how many commands are registered, running or recently finished.
func (m *Backgrounds) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byID)
}
