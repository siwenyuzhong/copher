// Package codemode runs JavaScript written by the model in a node subprocess
// that has no tools of its own except the ones Copher hands it over a socket.
package codemode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/sandbox"
)

// MaxConsoleBytes caps what a script may print. The engine truncates and stores
// what a tool returns, but the accumulation happens here first, and a loop that
// prints forever would otherwise fill memory before anyone could cut it short.
const MaxConsoleBytes = 1 << 20

// ToolInfo is one tool a script is allowed to call.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Outcome is what a proxied tool call came back with.
type Outcome struct {
	Text    string          `json:"text"`
	JSON    json.RawMessage `json:"json,omitempty"`
	IsError bool            `json:"isError"`
}

// Host is the half of Copher a script talks to. It is an interface so this
// package never has to import the tool registry, which would close a cycle.
type Host interface {
	List() []ToolInfo
	Do(ctx context.Context, name string, args map[string]any) (Outcome, error)
}

// Config tunes a single run.
type Config struct {
	// Node is the interpreter; empty means whatever PATH resolves.
	Node string
	// Workdir is the directory a tool call resolves relative paths against. It
	// is not the script's directory: the script lives in a temporary one.
	Workdir string
	// Timeout bounds the whole run, including the tool calls it makes.
	Timeout time.Duration
	// MemoryMB becomes --max-old-space-size. Zero leaves node's default.
	MemoryMB int
	// Box is the machine the script runs inside, or nil to run node here. It is
	// the narrow interface rather than a container type because all a script needs
	// from the boundary is a scratch directory, a way to put files in it, and a
	// process whose streams the harness owns.
	//
	// What it changes is those three things and one more: which node is the
	// interpreter. A host path handed to a script that cannot see it is a wrong
	// answer of the kind nobody notices until a tool call fails on it, so the
	// scratch directory and the binary are both asked for on the far side.
	Box sandbox.Box
	// Scope names the conversation the script belongs to. On the host it is only a
	// label; inside a machine it is the whole reason a script can be told where it
	// is, because nothing else of this process's environment travels.
	Scope string
	Log   *slog.Logger
}

// Result is what a run produced.
type Result struct {
	// Console is everything the script printed, in order.
	Console string
	// Value is the module's default export, JSON-encoded, or nil.
	Value json.RawMessage
	// Elapsed is how long the subprocess lived.
	Elapsed time.Duration
}

// Available reports whether a node binary can be found. Code Mode degrades to
// "not offered" rather than pretending a missing runtime is the model's error.
func Available() (string, bool) {
	path, err := exec.LookPath("node")
	if err != nil {
		return "", false
	}
	return path, true
}

var envAllow = core.EnvAllowList()

func childEnv() []string {
	out := make([]string, 0, len(envAllow)+2)
	for _, k := range envAllow {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return append(out, "CODEMODE=1", "NODE_OPTIONS=")
}

// Run executes one script. A non-zero exit is returned as an error together
// with whatever the script managed to print, because that is the only diagnosis
// a model can act on.
func Run(ctx context.Context, cfg Config, host Host, code string) (*Result, error) {
	if host == nil {
		return nil, errors.New("codemode: no host")
	}
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("codemode: no code")
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	// The scratch directory is made on whichever side the script will run on. A
	// host directory is not visible inside a container, and a container directory
	// is not a path the harness can open here, so every file operation below goes
	// through the same pair of helpers rather than through os directly.
	box := cfg.Box
	dir, err := scratchDir(ctx, box)
	if err != nil {
		return nil, err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = removeDir(ctx, box, dir)
	}()
	for name, src := range map[string]string{"shim.mjs": shimSource, "user.mjs": code, "main.mjs": entrySource} {
		if err := writeFile(ctx, box, scratchJoin(box, dir, name), []byte(src), 0o600); err != nil {
			return nil, err
		}
	}

	node, err := interpreter(ctx, cfg)
	if err != nil {
		return nil, err
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if cfg.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}

	args := []string{}
	if cfg.MemoryMB > 0 {
		args = append(args, fmt.Sprintf("--max-old-space-size=%d", cfg.MemoryMB))
	}
	args = append(args, scratchJoin(box, dir, "main.mjs"))

	cmd, err := startProcess(runCtx, cfg, node, args, dir)
	if err != nil {
		return nil, err
	}
	stdin, stdout, stderr := cmd.stdin, cmd.stdout, cmd.stderr
	start := time.Now()

	// The reply pipe has one writer: tool calls that finish in parallel would
	// otherwise interleave bytes inside a single JSON line.
	var writeMu sync.Mutex
	write := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err := stdin.Write(b)
		return err
	}

	r := &run{ctx: runCtx, host: host, log: log, write: write}
	var out consoleBuffer
	var failed string
	var value json.RawMessage

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.serve(bufio.NewScanner(stdout))
	}()
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			kind, text, ok := decodeRecord(sc.Bytes())
			if !ok {
				// Anything node wrote itself (a syntax error, a V8 OOM report) is
				// still the script's output as far as the model is concerned.
				out.write(text + "\n")
				continue
			}
			switch kind {
			case "console":
				out.write(text + "\n")
			case "error":
				failed = text
			case "result":
				value = json.RawMessage(text)
			}
		}
	}()

	// The readers have to finish before the wait: the wait closes the pipes, and a
	// last console line lost to that close is a line the model never gets to see.
	// The script exits by itself once its top level is done, so EOF is not a wait.
	wg.Wait()
	waitErr := cmd.wait()

	res := &Result{Console: out.String(), Value: value, Elapsed: time.Since(start)}
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return res, fmt.Errorf("codemode: timed out after %s", cfg.Timeout)
	case failed != "":
		return res, fmt.Errorf("codemode: %s", failed)
	case waitErr != nil:
		return res, fmt.Errorf("codemode: node exited with an error: %w", waitErr)
	}
	return res, nil
}

// decodeRecord splits the stderr stream into Copher's own JSON lines and the
// rest. A record must be recognisable on its own, since a crashed script
// interleaves plain text with it.
func decodeRecord(line []byte) (kind, text string, ok bool) {
	if len(line) == 0 || line[0] != '{' {
		return "", string(line), false
	}
	var rec struct {
		Copher string `json:"__copher"`
		Text   string `json:"text"`
		Value  json.RawMessage
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Copher == "" {
		return "", string(line), false
	}
	if rec.Copher == "result" {
		encoded, err := json.Marshal(rec.Value)
		if err != nil {
			return "", string(line), false
		}
		return "result", string(encoded), true
	}
	return rec.Copher, rec.Text, true
}

// run answers the requests a script writes on stdout.
type run struct {
	ctx   context.Context
	host  Host
	log   *slog.Logger
	write func([]byte) error
}

func (r *run) serve(sc *bufio.Scanner) {
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			r.reply(nil, nil, fmt.Errorf("malformed request: %w", err))
			continue
		}
		// A tool call can take as long as the tool takes; answering them one after
		// another would make `await Promise.all([...])` a serial loop.
		if req.ID != nil {
			go r.handle(req)
		}
	}
}

func (r *run) handle(req request) {
	switch req.Method {
	case "tools/list":
		r.reply(req.ID, map[string]any{"tools": r.host.List()}, nil)
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			r.reply(req.ID, nil, fmt.Errorf("bad params: %w", err))
			return
		}
		out, err := r.host.Do(r.ctx, p.Name, p.Arguments)
		if err != nil {
			r.reply(req.ID, Outcome{Text: err.Error(), IsError: true}, nil)
			return
		}
		r.reply(req.ID, out, nil)
	default:
		r.reply(req.ID, nil, fmt.Errorf("unknown method %q", req.Method))
	}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (request) Ctx() context.Context { return context.Background() }

func (r *run) reply(id json.RawMessage, result any, rerr error) {
	if len(id) == 0 {
		return
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if rerr != nil {
		msg["error"] = map[string]any{"code": -32000, "message": rerr.Error()}
	} else {
		msg["result"] = result
	}
	b, err := json.Marshal(msg)
	if err != nil {
		r.log.Warn("codemode: unencodable reply", "err", err)
		return
	}
	if err := r.write(append(b, '\n')); err != nil {
		r.log.Debug("codemode: reply write failed", "err", err)
	}
}

// consoleBuffer keeps the printed output under MaxConsoleBytes without holding
// two copies of it.
type consoleBuffer struct {
	mu   sync.Mutex
	sb   strings.Builder
	drop bool
}

func (c *consoleBuffer) write(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drop {
		return
	}
	if c.sb.Len()+len(s) > MaxConsoleBytes {
		c.sb.WriteString(s[:max(0, MaxConsoleBytes-c.sb.Len())])
		c.sb.WriteString("\n… output truncated at 1 MiB …\n")
		c.drop = true
		return
	}
	c.sb.WriteString(s)
}

func (c *consoleBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sb.String()
}
