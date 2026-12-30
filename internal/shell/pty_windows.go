//go:build windows

package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/charmbracelet/x/ansi"

	"copher/internal/sandbox"
)

// The ConPTY entry points live in kernel32 and only exist from Windows 10 1809
// on, so every handle is looked up lazily and a missing one is reported rather
// than panics on an older system.
var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreatePseudoConsole  = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole  = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole   = kernel32.NewProc("ClosePseudoConsole")
	procInitializePsecList   = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttr = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadList = kernel32.NewProc("DeleteProcThreadAttributeList")
	procCreateProcessW       = kernel32.NewProc("CreateProcessW")
)

const (
	procThreadAttributePseudoConsoleHandle = 0x00020016
	extendedStartupInfoPresent             = 0x00080000
	createUnicodeEnvironment               = 0x00000400
	handleInherit                          = 0x00000002
	invalidHandle                          = ^uintptr(0)
)

type pseudoConsoleAttribute struct {
	Size uint64
	Pc   uintptr
}

type startupInfoW struct {
	Cb          uint32
	Reserved    *uint16
	Desktop     *uint16
	Title       *uint16
	X           uint32
	Y           uint32
	XSize       uint32
	YSize       uint32
	XCountChars uint32
	YCountChars uint32
	FillAttrib  uint32
	Flags       uint32
	ShowWindow  uint16
	CbReserved2 uint8
	Reserved2   *byte
	StdInput    uintptr
	StdOutput   uintptr
	StdErr      uintptr
}

type startupInfoExW struct {
	StartupInfo startupInfoW
	ProcThread  *pseudoConsoleAttribute
	Attribute   unsafe.Pointer
	Reserved8   [8]uintptr
}

type processInformation struct {
	Process   uintptr
	Thread    uintptr
	ProcessId uint32
	ThreadId  uint32
}

// SpawnTerminal starts a program on a new ConPTY. A zero size falls back to
// 80x24, which is what a program assumes when it cannot ask.
//
// extraEnv is merged into the environment the child is started with. It arrives as
// separate variables rather than a changed command line because one of them is a
// passphrase, and a Windows command line is quoted into a string that outlives the
// call in a way nobody can redact.
// Terminal is a program attached to a ConPTY pseudo-console: the child's
// console is rendered by conhost into the pipe we read, and keystrokes written
// to the other pipe arrive as console input.
type Terminal struct {
	ID    string
	Scope string
	// Host names the machine this terminal is a live connection to. See pty_unix.go.
	Host string
	// RemoteSession names the far-side tmux session. See pty_unix.go.
	RemoteSession string

	// cmd carries the command line, which is what a container kill reads to find
	// the far side. It is never started and never given a Process: the process is
	// created by CreateProcessW, and proc is its handle. An os.Process assembled
	// by hand around the pid is not valid on this platform — Wait and Kill both
	// panic on one — so the handle is kept and used directly instead.
	cmd     *exec.Cmd
	proc    uintptr
	pid     int
	hpc     uintptr
	inWrite uintptr
	outRead uintptr

	mu      sync.Mutex
	r       ring
	cols    int
	rows    int
	state   State
	err     error
	exit    int
	ch      chan struct{}
	Started time.Time
}

// supported reports whether this kernel32 has the pseudo-console entry points,
// which arrived with Windows 10 1809.
func supported() error {
	if err := procCreatePseudoConsole.Find(); err != nil {
		return errors.New("ConPTY needs Windows 10 1809 or newer: CreatePseudoConsole is missing")
	}
	if err := procResizePseudoConsole.Find(); err != nil {
		return errors.New("ConPTY needs Windows 10 1809 or newer: ResizePseudoConsole is missing")
	}
	return nil
}

func SpawnTerminal(ctx context.Context, scope, exe string, args []string, cwd string, cols, rows int, extraEnv ...string) (*Terminal, error) {
	return spawnTerminal(ctx, scope, exe, args, cwd, cols, rows, 0, extraEnv...)
}

func spawnTerminal(ctx context.Context, scope, exe string, args []string, cwd string, cols, rows int, token uintptr, extraEnv ...string) (*Terminal, error) {
	if exe == "" {
		return nil, errors.New("a terminal needs a program to run")
	}
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	if err := supported(); err != nil {
		return nil, err
	}
	path, err := exec.LookPath(exe)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, exe)
	}

	inRead, inWrite, err := createPipe()
	if err != nil {
		return nil, fmt.Errorf("input pipe: %w", err)
	}
	outRead, outWrite, err := createPipe()
	if err != nil {
		_ = syscall.CloseHandle(inRead)
		_ = syscall.CloseHandle(inWrite)
		return nil, fmt.Errorf("output pipe: %w", err)
	}
	inR, inW, outR, outW := uintptr(inRead), uintptr(inWrite), uintptr(outRead), uintptr(outWrite)

	// The COORD is passed by value packed into one argument: X (width) in the
	// low half, Y (height) in the high half.
	size := uintptr(uint32(cols)<<16 | uint32(rows))
	hpc, _, rerr := procCreatePseudoConsole.Call(size, inR, outW, 0)
	if rerr != syscall.Errno(0) || hpc == 0 || hpc == invalidHandle {
		closeAll(inR, inW, outR, outW)
		return nil, fmt.Errorf("create pseudo-console: %w", rerr)
	}
	// The child holds the conhost ends now; our copies must go or the pipes
	// would never see the close.
	_ = syscall.CloseHandle(inRead)
	_ = syscall.CloseHandle(outWrite)

	// The command line is assembled here rather than by exec.Cmd.Start, which
	// cannot attach a child to a pseudo-console. cmd keeps the argv for the
	// container kill; the process itself arrives from CreateProcessW below.
	cmd := &exec.Cmd{}
	cmd.Path = path
	cmd.Args = append([]string{path}, args...)

	var listSize uintptr
	if _, _, errno := procInitializePsecList.Call(0, 1, 0, uintptr(unsafe.Pointer(&listSize))); errno != syscall.Errno(0) {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, fmt.Errorf("attribute list size: %w", errno)
	}
	list := make([]byte, listSize)
	if _, _, errno := procInitializePsecList.Call(uintptr(unsafe.Pointer(&list[0])), 1, 0, uintptr(unsafe.Pointer(&listSize))); errno != syscall.Errno(0) {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, fmt.Errorf("attribute list: %w", errno)
	}
	defer procDeleteProcThreadList.Call(uintptr(unsafe.Pointer(&list[0])))
	attr := pseudoConsoleAttribute{Size: uint64(unsafe.Sizeof(pseudoConsoleAttribute{})), Pc: hpc}
	if _, _, errno := procUpdateProcThreadAttr.Call(
		uintptr(unsafe.Pointer(&list[0])),
		uintptr(procThreadAttributePseudoConsoleHandle),
		uintptr(unsafe.Pointer(&attr)),
		uintptr(unsafe.Sizeof(attr)),
		0, 0, 0,
	); errno != syscall.Errno(0) {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, fmt.Errorf("pseudo-console attribute: %w", errno)
	}

	siEx := startupInfoExW{}
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	siEx.StartupInfo.Flags = handleInherit
	siEx.ProcThread = &attr
	siEx.Attribute = unsafe.Pointer(&list[0])

	cmdLine := quoteArgs(cmd.Path, cmd.Args[1:]...)
	var exePath *uint16
	exePath, err = syscall.UTF16PtrFromString(cmd.Path)
	if err != nil {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, err
	}
	var cwdPtr *uint16
	if cwd != "" {
		if cwdPtr, err = syscall.UTF16PtrFromString(cwd); err != nil {
			procClosePseudoConsole.Call(hpc)
			closeAll(inW, outR)
			return nil, err
		}
	}
	var cmdLinePtr *uint16
	cmdLinePtr, err = syscall.UTF16PtrFromString(cmdLine)
	if err != nil {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, err
	}

	// nil is passed through variables because a syscall.Syscall argument of a
	// bare 0 is fine for the optional parameters, but Go wants the pointer
	// conversions anchored to real values.
	var null1 uintptr
	var pi processInformation
	// An empty block means "inherit", which is what every program started on this
	// machine is; only a connection to a server asks for variables of its own.
	envBlock, err := windowsEnvBlock(extraEnv)
	if err != nil {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, err
	}
	var envPtr *uint16
	if len(envBlock) > 0 {
		envPtr = &envBlock[0]
	}
	defer runtime.KeepAlive(envBlock)
	var envArg uintptr
	// A block of wide characters is only read as one when the flag says so; without
	// it the same bytes would be taken for ANSI and the helper variable ssh looks for
	// would simply be missing.
	var flags uintptr = extendedStartupInfoPresent
	if envPtr != nil {
		envArg = uintptr(unsafe.Pointer(envPtr))
		flags |= createUnicodeEnvironment
	}
	// CreateProcessW only uses lpProcessAttributes when CREATE_PROCESS_LOGON
	// (0x00080000) is set; otherwise it starts the child with the parent's token.
	var tokenPtr uintptr
	if token != 0 {
		flags |= 0x00080000
		tokenPtr = uintptr(token)
	}
	_, _, rerr = procCreateProcessW.Call(
		uintptr(unsafe.Pointer(exePath)),
		uintptr(unsafe.Pointer(cmdLinePtr)),
		tokenPtr, // restricted primary token when confined
		null1,
		1, // inherit, which is how conhost reaches the pipes
		flags,
		envArg, // the environment this program was assembled for
		uintptr(unsafe.Pointer(cwdPtr)),
		uintptr(unsafe.Pointer(&siEx)),
		uintptr(unsafe.Pointer(&pi)),
	)
	if rerr != syscall.Errno(0) {
		procClosePseudoConsole.Call(hpc)
		closeAll(inW, outR)
		return nil, fmt.Errorf("create process: %w: %s", err, cmd.Path)
	}
	_ = syscall.CloseHandle(syscall.Handle(pi.Thread))

	t := &Terminal{
		Scope:   scope,
		cmd:     cmd,
		proc:    pi.Process,
		pid:     int(pi.ProcessId),
		hpc:     hpc,
		inWrite: inW,
		outRead: outR,
		cols:    cols,
		rows:    rows,
		state:   StateIdle,
		ch:      make(chan struct{}),
		Started: time.Now().UTC(),
		r:       ring{max: 1 << 20},
	}
	go t.pump(outR)
	go func() {
		// The wait goes through the handle CreateProcessW returned, which carries
		// every right the wait and the kill need. cmd.Wait cannot be used: it would
		// ask an os.Process built by hand around the pid, and on Windows such a
		// Process panics rather than waits — which took the whole server down with
		// it the first time a terminal was opened.
		h := syscall.Handle(pi.Process)
		_, _ = syscall.WaitForSingleObject(h, syscall.INFINITE)
		var code uint32
		_ = syscall.GetExitCodeProcess(h, &code)
		// The handle is closed here, once, under the same lock Kill takes before
		// it terminates: a kill racing the close would otherwise aim at a handle
		// value the system may already have handed to something else.
		t.mu.Lock()
		_ = syscall.CloseHandle(h)
		t.proc = 0
		t.mu.Unlock()
		// ClosePseudoConsole belongs here rather than in Kill: it blocks until
		// conhost has finished, which is only guaranteed once the child is gone.
		procClosePseudoConsole.Call(t.hpc)
		t.markExited(nil, int(code))
	}()
	return t, nil
}

// windowsEnvBlock is the argument CreateProcessW wants in place of an inherited
// environment: every variable this process has, with extra merged in, as one
// double-NUL-terminated run of UTF-16 strings.
//
// A nil result means "inherit", which is what a program started on this machine asks
// for; only a connection assembled elsewhere names variables of its own. The block is
// sorted and case-folded because that is how the environment behaves here: a variable
// spelled two ways is two variables to the child, and one of them would be the wrong
// answer to the question the program is about to ask.
func windowsEnvBlock(extra []string) ([]uint16, error) {
	if len(extra) == 0 {
		return nil, nil
	}
	by := map[string]string{}
	var keys []string
	keep := func(kv string) {
		key := strings.ToUpper(kvName(kv))
		if _, seen := by[key]; !seen {
			keys = append(keys, key)
		}
		by[key] = kv
	}
	for _, kv := range os.Environ() {
		keep(kv)
	}
	for _, kv := range extra {
		keep(kv)
	}
	sort.Strings(keys)
	var b []uint16
	for _, key := range keys {
		s, err := syscall.UTF16FromString(by[key])
		if err != nil {
			return nil, fmt.Errorf("environment variable %s cannot be handed to the program", key)
		}
		b = append(b, s...)
	}
	return append(b, 0), nil
}

// kvName is the left half of a variable, which is the only half an error may quote:
// the right half of the one this path exists for is a passphrase.
func kvName(kv string) string {
	if i := strings.IndexByte(kv, '='); i >= 0 {
		return kv[:i]
	}
	return kv
}

func createPipe() (read, write syscall.Handle, err error) {
	var sa syscall.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	sa.InheritHandle = 1
	err = syscall.CreatePipe(&read, &write, &sa, 64<<10)
	return
}

func closeAll(handles ...uintptr) {
	for _, h := range handles {
		if h != 0 && h != invalidHandle {
			_ = syscall.CloseHandle(syscall.Handle(h))
		}
	}
}

func (t *Terminal) pump(h uintptr) {
	buf := make([]byte, 32<<10)
	for {
		n, err := syscall.Read(syscall.Handle(h), buf)
		if n > 0 {
			t.mu.Lock()
			t.r.append(buf[:n])
			t.signalLocked()
			t.mu.Unlock()
		}
		if err != nil {
			_ = syscall.CloseHandle(syscall.Handle(h))
			return
		}
	}
}

// quoteArgs builds a command line the way CreateProcessW reads one back:
// an argument is wrapped in quotes when it holds a space, a tab or a quote,
// and the backslashes before a quote double while the quote itself escapes.
// This is the rule Microsoft's own argv parser documents, and the child does
// the same splitting, so the two ends agree without Go's help.
func quoteArgs(name string, args ...string) string {
	out := quoteOne(name)
	for _, a := range args {
		out += " " + quoteOne(a)
	}
	return out
}

func quoteOne(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slash := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slash++
			b.WriteByte(c)
		case '"':
			b.WriteString(strings.Repeat("\\", slash))
			b.WriteByte('"')
			slash = 0
		default:
			slash = 0
			b.WriteByte(c)
		}
	}
	// trailing backslashes would escape the closing quote
	b.WriteString(strings.Repeat("\\", slash))
	b.WriteByte('"')
	return b.String()
}

func (t *Terminal) markExited(err error, code int) {
	t.mu.Lock()
	if t.state != StateExited {
		t.err = err
		t.exit = code
		t.state = StateExited
		t.signalLocked()
	}
	t.mu.Unlock()
}

func (t *Terminal) signalLocked() {
	close(t.ch)
	t.ch = make(chan struct{})
}

// State reports what the program is doing.
func (t *Terminal) State() State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// Pid is the program's process ID.
func (t *Terminal) Pid() int {
	return t.pid
}

// Send writes keystrokes. An empty send is how a caller nudges a prompt, so
// "\n" and "y\n" are the usual forms.
func (t *Terminal) Send(text string) error {
	t.mu.Lock()
	exited := t.state == StateExited
	h := t.inWrite
	t.mu.Unlock()
	if exited || h == 0 {
		return ErrGone
	}
	_, err := syscall.Write(syscall.Handle(h), []byte(text))
	return err
}

// Resize changes the window the program sees. A full-screen program redraws on
// its own because conhost reports the new size.
func (t *Terminal) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("bad terminal size %dx%d", cols, rows)
	}
	t.mu.Lock()
	t.cols, t.rows = cols, rows
	exited := t.state == StateExited
	t.mu.Unlock()
	if exited {
		return ErrGone
	}
	size := uintptr(uint32(cols)<<16 | uint32(rows))
	_, _, errno := procResizePseudoConsole.Call(t.hpc, size)
	if errno != syscall.Errno(0) {
		return errno
	}
	return nil
}

// Size is what the program currently believes its window is.
func (t *Terminal) Size() (cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cols, t.rows
}

// Wait blocks until the program exits or timeout passes.
func (t *Terminal) Wait(ctx context.Context, timeout time.Duration) error {
	var timer *time.Timer
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
	}
	for {
		t.mu.Lock()
		state := t.state
		ch := t.ch
		t.mu.Unlock()
		if state == StateExited {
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

// Snapshot renders what the program has last printed.
//
// This is the tail of the console's byte stream with escape sequences removed,
// not a redrawn screen: a full-screen program that repaints in place will come
// back with its cursor and clear sequences folded into text. Anything that
// needs a faithful screen has to be read from the program itself, which is why
// the raw bytes stay available through Read.
func (t *Terminal) Snapshot(maxBytes int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if maxBytes <= 0 {
		maxBytes = 8 << 10
	}
	start := t.r.total - int64(maxBytes)
	text, _, _ := t.r.read(start, maxBytes)
	// Only a window that begins partway through the stream can start in the
	// middle of a word, and only then is the first fragment worth dropping.
	if start > t.r.base {
		if i := strings.Index(text, "\n"); i >= 0 && i < len(text)-1 {
			text = text[i+1:]
		}
	}
	return strings.TrimRight(ansi.Strip(text), "\r\n")
}

// Settle waits for the program to draw past an offset the caller names, and reports where
// the stream has got to. See pty_unix.go: a keystroke and its echo are two moments, and a
// range taken at the first one points at nothing.
func (t *Terminal) Settle(ctx context.Context, from int64, timeout time.Duration) int64 {
	var due <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		due = timer.C
	}
	for {
		t.mu.Lock()
		total, state, ch := t.r.total, t.state, t.ch
		t.mu.Unlock()
		if due == nil || state == StateExited || total > from {
			return total
		}
		select {
		case <-ch:
		case <-due:
			return t.End()
		case <-ctx.Done():
			return total
		}
	}
}

// End is the offset the next byte the program writes will be given. See pty_unix.go.
func (t *Terminal) End() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.r.total
}

// Read delivers the raw console bytes from cursor onward, control sequences
// included.
func (t *Terminal) Read(cursor int64, max int) (text string, next int64, dropped int64, state State) {
	t.mu.Lock()
	defer t.mu.Unlock()
	text, next, dropped = t.r.read(cursor, max)
	state = t.state
	return
}

// Kill terminates the program. The pseudo-console and the output pipe are
// released by the wait goroutine once the child is really gone, because
// ClosePseudoConsole blocks until conhost has drained its output.
func (t *Terminal) Kill() {
	// The container's far side is killed by the token in the argv, which needs
	// nothing from the process handle. It is a docker exec of its own and can
	// take a while, so it runs outside the lock the handle is kept under.
	if t.cmd != nil {
		sandbox.KillPeer(t.cmd)
	}
	t.mu.Lock()
	// Zeroed so a second kill cannot close the handle again: a closed handle
	// value may already belong to something else by then.
	if t.inWrite != 0 {
		_ = syscall.CloseHandle(syscall.Handle(t.inWrite))
		t.inWrite = 0
	}
	if t.proc != 0 {
		_ = syscall.TerminateProcess(syscall.Handle(t.proc), 1)
	}
	if t.state != StateExited {
		t.err = errors.New("killed")
		t.exit = -1
		t.state = StateExited
		t.signalLocked()
	}
	t.mu.Unlock()
}
