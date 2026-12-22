package lsp

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"copher/internal/config"
)

// maxSyncFile bounds what is handed to a language server or a formatter. A
// larger file is left untouched: neither diagnostics nor formatting are worth
// stalling a write on it.
const maxSyncFile = 2 << 20

// builtinServers are tried in order per extension. Every entry is optional: a
// missing binary is detected with LookPath and never spawned.
var builtinServers = map[string][]config.LanguageServer{
	".rs": {{Command: "rust-analyzer", Extensions: []string{".rs"},
		RootMarkers: []string{"Cargo.toml"}}},
	".go": {{Command: "gopls", Extensions: []string{".go"},
		RootMarkers: []string{"go.mod"}}},
	".c": {{Command: "clangd", Extensions: []string{".c", ".h"}, RootMarkers: []string{"compile_commands.json", "CMakeLists.txt"}}},
	".h": {{Command: "clangd", Extensions: []string{".c", ".h"}, RootMarkers: []string{"compile_commands.json", "CMakeLists.txt"}}},
	".cpp": {{Command: "clangd", Extensions: []string{".cpp", ".cc", ".cxx", ".hpp"},
		RootMarkers: []string{"compile_commands.json", "CMakeLists.txt"}}},
	".ts": {{Command: "typescript-language-server", Args: []string{"--stdio"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}, RootMarkers: []string{"tsconfig.json", "package.json"}}},
	".js": {{Command: "typescript-language-server", Args: []string{"--stdio"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}, RootMarkers: []string{"tsconfig.json", "package.json"}}},
	".py": {{Command: "pyright-langserver", Args: []string{"--stdio"}, Extensions: []string{".py"},
		RootMarkers: []string{"pyproject.toml", "setup.py", "requirements.txt"}},
		{Command: "jedi-language-server", Extensions: []string{".py"},
			RootMarkers: []string{"pyproject.toml", "setup.py", "requirements.txt"}}},
}

// builtinFormatters read the buffer on stdin and write the formatted result on
// stdout. They are the fallback when no language server covers the file, and
// also run after a server that has no formatter.
var builtinFormatters = map[string][]string{
	".go":    {"gofmt"},
	".rs":    {"rustfmt", "--emit=stdout"},
	".c":     {"clang-format"},
	".h":     {"clang-format"},
	".cpp":   {"clang-format"},
	".cc":    {"clang-format"},
	".hpp":   {"clang-format"},
	".py":    {"black", "-"},
	".js":    {"prettier", "--stdin-filepath", "{path}"},
	".jsx":   {"prettier", "--stdin-filepath", "{path}"},
	".ts":    {"prettier", "--stdin-filepath", "{path}"},
	".tsx":   {"prettier", "--stdin-filepath", "{path}"},
	".json":  {"prettier", "--stdin-filepath", "{path}"},
	".sh":    {"shfmt"},
	".swift": {"swift-format"},
}

// Manager maps a file path onto a language server and a fallback formatter.
// It is safe for concurrent use; one subprocess per server name is shared by
// every session in the process.
type Manager struct {
	cfg     config.LSP
	workdir string

	mu      sync.Mutex
	cand    map[string][]config.LanguageServer
	active  map[string]*server
	formats map[string][]string
}

// New wires the effective configuration onto a manager. With lsp.enabled false
// the manager still answers, but every method is a no-op.
func New(cfg *config.Config) *Manager {
	m := &Manager{
		cfg:     cfg.LSP,
		workdir: cfg.Workdir,
		cand:    map[string][]config.LanguageServer{},
		active:  map[string]*server{},
		formats: map[string][]string{},
	}
	if !m.cfg.Enabled {
		return m
	}
	// A config built in code (an embedder, a test) often leaves the parsed
	// durations at zero. Zero would mean "no time at all", so the first
	// initialize runs with an already-expired context and every command answers
	// "context deadline exceeded" instead of using the formatter fallback. Fall
	// back to the same values config.Default() writes.
	if m.cfg.InitTimeout <= 0 {
		m.cfg.InitTimeout = 20 * time.Second
	}
	if m.cfg.WaitTimeout <= 0 {
		m.cfg.WaitTimeout = 12 * time.Second
	}
	if m.cfg.Quiet <= 0 {
		m.cfg.Quiet = 400 * time.Millisecond
	}
	for ext, list := range builtinServers {
		m.cand[ext] = append(m.cand[ext], list...)
	}
	for ext, f := range builtinFormatters {
		m.formats[ext] = f
	}
	// Configured servers and formatters win over the built-in candidates. An
	// entry may hold several candidates; their order is preserved, so the first
	// one that exists on PATH is the one used.
	for name, list := range m.cfg.Servers {
		var ready []config.LanguageServer
		for _, s := range list {
			if s.Disabled {
				for _, ext := range s.Extensions {
					m.cand[ext] = without(m.cand[ext], s.Command)
				}
				continue
			}
			srv := s
			if srv.Command == "" {
				srv.Command = name
			}
			ready = append(ready, srv)
		}
		for i := len(ready) - 1; i >= 0; i-- {
			for _, ext := range ready[i].Extensions {
				ext = strings.ToLower(ext)
				if !strings.HasPrefix(ext, ".") {
					ext = "." + ext
				}
				m.cand[ext] = append([]config.LanguageServer{ready[i]}, m.cand[ext]...)
			}
		}
	}
	for ext, argv := range m.cfg.Formatters {
		m.formats[strings.ToLower(ext)] = argv
	}
	return m
}

func without(list []config.LanguageServer, command string) []config.LanguageServer {
	out := list[:0]
	for _, s := range list {
		if s.Command != command {
			out = append(out, s)
		}
	}
	return out
}

// serverFor picks the first candidate for the extension whose binary exists,
// starting it lazily on the first use.
func (m *Manager) serverFor(ext string) *server {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cand := range m.cand[ext] {
		key := cand.Command
		if s, ok := m.active[key]; ok {
			if s.unavailable() {
				continue
			}
			return s
		}
		if _, err := exec.LookPath(cand.Command); err != nil {
			s := newServer(cand.Command, cand, m.rootFor(cand), m.cfg)
			s.markBroken(err)
			m.active[key] = s
			continue
		}
		s := newServer(cand.Command, cand, m.rootFor(cand), m.cfg)
		m.active[key] = s
		return s
	}
	return nil
}

// rootFor walks up from the working directory looking for a root marker, so a
// monorepo sub-project is opened at its own root rather than the repo top.
func (m *Manager) rootFor(cand config.LanguageServer) string {
	dir := m.workdir
	if dir == "" {
		dir = "."
	}
	for i := 0; i < 12; i++ {
		for _, marker := range cand.RootMarkers {
			if marker == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return m.workdir
}

// Format returns the bytes to write plus a note for the tool output. It never
// fails the write: when a formatter errors, the original content is kept and
// the reason comes back as the note, which is how a broken edit still reaches
// the model.
func (m *Manager) Format(ctx context.Context, path string, content []byte) ([]byte, string) {
	if !m.cfg.Enabled || len(content) > maxSyncFile {
		return content, ""
	}
	ext := strings.ToLower(filepath.Ext(path))
	if m.cfg.Format {
		// A language server that rejects the buffer (a syntax error, a server
		// that has no formatter for this language) is not the last word: the
		// configured formatter is the documented fallback, so its answer — which
		// names the file and quotes the parser — is tried before the language
		// server's error is surfaced.
		lspNote := ""
		if s := m.serverFor(ext); s != nil {
			out, ok, err := s.format(ctx, path, string(content))
			if ok && out != string(content) {
				return []byte(out), "formatted by " + filepath.Base(s.name)
			}
			if err != nil && !isBroken(err) {
				lspNote = "formatter note: " + oneLine(err.Error())
			}
		}
		if argv, ok := m.formats[ext]; ok && len(argv) > 0 {
			out, note, err := runFormatter(ctx, argv, path, content)
			if err == nil && len(out) > 0 {
				return out, note
			} else if err != nil {
				// A formatter that rejects the buffer is reporting a real
				// syntax error, so surface it rather than swallowing it.
				return content, note
			}
		}
		if lspNote != "" {
			return content, lspNote
		}
	} else if s := m.serverFor(ext); s != nil {
		// Formatting is off but diagnostics still need the buffer synced.
		_ = s.sync(ctx, path, string(content))
	}
	return content, ""
}

func runFormatter(ctx context.Context, argv []string, path string, content []byte) ([]byte, string, error) {
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, "", err
	}
	args := make([]string, 0, len(argv)-1)
	for _, a := range argv[1:] {
		args = append(args, strings.ReplaceAll(a, "{path}", path))
	}
	fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(fctx, bin, args...)
	cmd.Stdin = bytes.NewReader(content)
	var out, errbuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errbuf
	err = cmd.Run()
	note := "formatted by " + argv[0]
	if err != nil {
		msg := strings.TrimSpace(errbuf.String())
		if msg == "" {
			msg = err.Error()
		}
		// stdin-based formatters report the error against "<standard input>",
		// so name the file the model was editing.
		return nil, fmt.Sprintf("%s (%s): %s", argv[0], filepath.Base(path), oneLine(msg)), err
	}
	return out.Bytes(), note, nil
}

// Enabled reports whether the LSP integration is switched on at all. A tool
// needs to know the difference between "no problems" and "nobody looked".
func (m *Manager) Enabled() bool { return m != nil && m.cfg.Enabled }

// Supports reports whether a language server is configured for an extension,
// with or without a leading dot. Unlike a real query it starts nothing: it only
// answers "could a server look at this file", which is what a caller needs when
// it filters a directory down to the files worth checking.
func (m *Manager) Supports(ext string) bool {
	if !m.Enabled() {
		return false
	}
	ext = strings.ToLower(ext)
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.cand[ext]) > 0
}

// Problems renders the errors and warnings a language server reports for the
// given paths. header labels the block for the model; checked counts the files
// a server actually looked at, which is what lets a caller distinguish a clean
// file from a file no server understands. Empty text means nothing to report.
//
// Only the first eight paths and twelve problems per file are rendered: a
// cascade of type errors from one broken import is not worth the context it
// would take.
func (m *Manager) Problems(ctx context.Context, base string, paths []string, header string) (string, int) {
	if !m.Enabled() {
		return "", 0
	}
	var lines []string
	checked := 0
	for i, p := range paths {
		if i >= 8 {
			lines = append(lines, fmt.Sprintf("… %d more files not checked", len(paths)-i))
			break
		}
		abs := p
		if !filepath.IsAbs(abs) {
			if dir := m.workdir; dir != "" {
				base = dir
			}
			abs = filepath.Join(base, p)
		}
		ext := strings.ToLower(filepath.Ext(abs))
		s := m.serverFor(ext)
		if s == nil || s.unavailable() {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil || len(data) > maxSyncFile {
			continue
		}
		if err := s.sync(ctx, abs, string(data)); err != nil {
			continue
		}
		checked++
		diags := s.collect(ctx, abs)
		if len(diags) == 0 {
			continue
		}
		for j, d := range diags {
			if j >= 12 {
				lines = append(lines, fmt.Sprintf("… %d more in %s", len(diags)-j, relDisplay(m.workdir, abs)))
				break
			}
			if d.Severity >= 3 {
				continue
			}
			lines = append(lines, fmt.Sprintf("%s:%d:%d %s: %s",
				relDisplay(m.workdir, abs), d.Range.Start.Line+1, d.Range.Start.Character+1,
				severity(d.Severity), oneLine(trunc(d.Message, 200))))
		}
	}
	if len(lines) == 0 {
		return "", checked
	}
	if header == "" {
		header = "Problems:"
	}
	return header + "\n" + strings.Join(lines, "\n"), checked
}

// Diagnostics renders the post-write problems for the given paths as text the
// model can act on. Empty means nothing to report.
func (m *Manager) Diagnostics(ctx context.Context, base string, paths []string) string {
	text, _ := m.Problems(ctx, base, paths, "Diagnostics after these edits:")
	return text
}

func relDisplay(root, path string) string {
	if r, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}

func severity(n int) string {
	switch n {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	default:
		return "hint"
	}
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return trunc(strings.TrimSpace(s[:i]), 200)
	}
	return trunc(s, 200)
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func isBroken(err error) bool { return err == errBroken }

// Close stops every language server.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.active {
		s.close()
	}
	m.active = map[string]*server{}
}
