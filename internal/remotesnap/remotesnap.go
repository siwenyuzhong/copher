// Package remotesnap copies what a remote write is about to change, before it changes,
// so that "the model restarted nginx on prod-web" can also be answered with "and here is
// the file it overwrote".
//
// The local undo journal cannot do this: it reads and writes paths on this machine, and
// a server's /etc/hosts is not one of them. What is done instead is the same trick in the
// other direction — the far side tars what the command names, the bytes come back here,
// and the sha256 of the tarball is written onto the audit row that recorded the command.
// Restore sends those bytes back.
package remotesnap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"copher/internal/blob"
	"copher/internal/policy"
)

// Runner executes one command on one already-chosen machine.
//
// It is an interface rather than a call into the tool package because the two people who
// need a copy have different doors: a model reaches it through a tool call the permission
// layer has already weighed, and a person reaches it from the audit trail of a write they
// want undone.
//
// Implementations must pass the command's standard output to stdout as it arrives, must
// stop the command if a write to stdout returns an error, and must report that error. The
// size bound this package puts on a copy depends on being able to abort one rather than
// to appraise it afterwards.
type Runner interface {
	// Run executes command, streaming its standard output into stdout. code is the status
	// the far side reported; err says the connection or the transfer failed, which is a
	// different thing from a command that ran and answered non-zero.
	Run(ctx context.Context, command string, stdin io.Reader, stdout io.Writer) (code int, err error)
}

// Snapshot is one copy, named by the sha256 of its bytes.
type Snapshot struct {
	Hash string
	Host string
	// Paths are the locations the copy holds, which is not every location the command
	// named: Absent were not there to take.
	Paths []string
	// Absent are the paths that were asked for and found not to exist, so that a write
	// creating a file is described as what it is instead of looking like a copy that
	// silently left something out.
	Absent []string
	Bytes  int64
}

// maxPaths bounds one copy. A command naming forty locations is a command whose effect
// nobody could review from a confirmation dialog anyway, and a snapshot that turns into a
// scan of the disk is not protection, it is a second problem.
const maxPaths = 16

// topLevelRefuse are the directories whose whole contents are never copied: the cost is
// unbounded, and a copy that big is not one anybody would choose to restore.
var topLevelRefuse = map[string]bool{
	"/": true, "etc": true, "var": true, "usr": true, "bin": true, "sbin": true,
	"lib": true, "lib64": true, "opt": true, "home": true, "root": true, "boot": true,
	"dev": true, "proc": true, "sys": true, "data": true, "srv": true,
}

// Paths reads the file system locations a command line names.
//
// It is conservative in both directions: a token counts only if it starts at the root and
// holds nothing a shell would still expand, and a whole top-level directory is refused
// rather than attempted. The note explains why there is no copy, because a trail row with
// an empty snapshot and no reason has to be read alongside the configuration to mean
// anything.
func Paths(command string) (paths []string, note string) {
	seen := map[string]bool{}
	var out []string
	refused, home := false, false
	for _, seg := range policy.ShellSegments(command) {
		for _, tok := range words(seg) {
			p, ok := asPath(tok)
			if !ok {
				continue
			}
			if p == "~" || strings.HasPrefix(p, "~/") {
				// Which home was meant is the far side's business, and this package copies
				// by absolute path. Saying so beats guessing at it.
				home = true
				continue
			}
			clean, bad := safeAbsolute(p)
			if bad != "" {
				note = bad
				continue
			}
			if clean == "/" || topLevelRefuse[clean[1:]] {
				refused = true
				continue
			}
			if seen[clean] {
				continue
			}
			if len(out) >= maxPaths {
				return out, "the command names more locations than one copy can hold"
			}
			seen[clean] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		switch {
		case refused:
			return nil, "the command names a whole top-level directory, which is not copied"
		case home:
			return nil, "the command names home-relative paths, which are not copied: use an absolute path"
		case note != "":
			return nil, note
		default:
			return nil, "no file system path could be read out of the command"
		}
	}
	sort.Strings(out)
	// A command that names several locations and has one of them refused is only partly
	// covered, and a row that says "copied" when something was left out would be read as
	// a promise it does not make. The reasons are returned beside the paths rather than
	// instead of them, and it is the caller's sentence that says what was covered.
	var skipped []string
	if note != "" {
		skipped = append(skipped, note)
	}
	if refused {
		skipped = append(skipped, "a whole top-level directory was named, which is not copied")
	}
	if home {
		skipped = append(skipped, "home-relative paths were named, which are not copied")
	}
	return out, strings.Join(skipped, "; ")
}

// words splits one command segment into argument-shaped pieces. It is a recogniser, not a
// shell: quotes are taken off and redirections are left attached to whatever they follow,
// so that asPath refuses them.
func words(seg string) []string {
	var out []string
	var cur strings.Builder
	quote := byte(0)
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
				continue
			}
			// An escaped character inside double quotes is still the text of a path, and
			// the substitution forms are what asPath refuses.
			cur.WriteByte(c)
		case c == '\'' || c == '"':
			quote = c
		case c == ' ' || c == '\t':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	// --file=/etc/hosts and --target=/var/lib/app are one path wearing a flag: the value
	// half is the location the command will open.
	for i, w := range out {
		if j := strings.IndexByte(w, '='); j > 0 {
			out[i] = w[j+1:]
		}
	}
	return out
}

// asPath decides whether a token names a location on the far machine.
func asPath(tok string) (string, bool) {
	tok = strings.TrimSuffix(tok, ";")
	if tok == "" || tok == "-" {
		return "", false
	}
	if strings.HasPrefix(tok, "~") {
		return tok, true
	}
	if !strings.HasPrefix(tok, "/") {
		return "", false
	}
	// Anything a shell is still about to expand is not a location, it is a plan for
	// getting one.
	if strings.ContainsAny(tok, "*?[]{}$`'\"\\") || strings.ContainsAny(tok, "\n\r\t =|<>&;()") {
		return "", false
	}
	return tok, true
}

// safeAbsolute cleans a path and refuses one that climbs out of the root it started at.
//
// The refusal reads the path as it was written rather than as filepath.Clean would leave
// it, because cleaning resolves "/app/../../etc/passwd" to "/etc/passwd" — which is a real
// location, and not the one the command named. A copy taken from a resolved path and put
// back at a different one is not an undo; it is a second write nobody approved.
func safeAbsolute(p string) (string, string) {
	for _, part := range strings.Split(strings.Trim(p, "/"), "/") {
		if part == ".." {
			return "", "path " + p + " climbs out of the directory it names"
		}
	}
	clean := filepath.Clean(p)
	if !strings.HasPrefix(clean, "/") {
		return "", "path " + p + " does not start at the root"
	}
	return clean, ""
}

// tarCommand is what the far machine runs to hand a copy back.
//
// Paths go in relative to / so unpacking at / puts them where they came from, and "--" so
// a file called "-z" stays a file.
func tarCommand(paths []string) string {
	rel := make([]string, 0, len(paths))
	for _, p := range paths {
		rel = append(rel, strings.TrimPrefix(p, "/"))
	}
	return "tar -czf - -C / -- " + strings.Join(rel, " ")
}

// existCommand asks which of the named paths are there.
//
// The question is asked before the copy rather than answered by tar's exit status, because
// a file a command is about to create cannot be copied in advance and tar treats that as an
// error of its own: without the check, every write that makes a new file would be blocked
// for a reason that has nothing to do with safety. The names are quoted as they were read,
// and asPath has already refused a path carrying a quote, so nothing here can be reinterpreted
// by the far shell.
func existCommand(paths []string) string {
	rel := make([]string, 0, len(paths))
	for _, p := range paths {
		rel = append(rel, "'"+strings.TrimPrefix(p, "/")+"'")
	}
	return "for p in " + strings.Join(rel, " ") +
		"; do if [ -e \"/$p\" ]; then printf '%s\\n' \"$p\"; fi; done"
}

// untarCommand puts a copy back. -p keeps the modes the server had, and -C / is the other
// half of tarCommand's choice to store paths relative to the root.
const untarCommand = "tar -xzpf - -C /"

// Take copies the named paths off the far machine and keeps the result.
//
// A failure is returned as an error and means the caller must not let the write through.
// The one arrangement that must not happen quietly is the one where a person approved a
// change believing it could be undone and nothing was saved; "snapshot switched off" is a
// configuration the operator chose, and this is not that.
//
// A path that is not there yet is not a failure: a command that creates a file has nothing
// to copy first, and it comes back named in Absent rather than blocking a write whose undo
// is a deletion.
func Take(ctx context.Context, r Runner, store *blob.Store, host string, paths []string, maxBytes int64) (Snapshot, error) {
	if store == nil {
		return Snapshot{}, errors.New("snapshot: nowhere to keep the copy")
	}
	if len(paths) == 0 {
		return Snapshot{}, errors.New("snapshot: no path to copy")
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	dir := store.Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: cannot open a place for the copy: %w", err)
	}

	present, err := whichExist(ctx, r, host, paths)
	if err != nil {
		return Snapshot{}, err
	}
	var absent []string
	have := map[string]bool{}
	for _, p := range present {
		have[p] = true
	}
	for _, p := range paths {
		if !have[p] {
			absent = append(absent, p)
		}
	}
	if len(present) == 0 {
		// Nothing to copy. The write stands on its own, and the row says so with the names
		// rather than with a handle that would promise a restore of an empty tarball.
		return Snapshot{Host: host, Paths: paths, Absent: absent}, nil
	}

	f, err := os.CreateTemp(dir, "incoming-*.tgz")
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: cannot open a place for the copy: %w", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()

	capped := &cappedWriter{f: f, max: maxBytes}
	code, err := r.Run(ctx, tarCommand(present), nil, capped)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: the copy of %s could not be taken: %w", host, err)
	}
	if capped.over {
		return Snapshot{}, fmt.Errorf("snapshot: the copy of %s would be larger than %s, so nothing was written",
			strings.Join(present, ", "), human(maxBytes))
	}
	if code != 0 {
		// tar answers 1 when it could not read something and 2 on a fatal error. Either
		// way this is not the copy the write was supposed to be protected by.
		return Snapshot{}, fmt.Errorf("snapshot: the far side reported exit %d while copying %s",
			code, strings.Join(present, ", "))
	}
	if err := f.Sync(); err != nil {
		return Snapshot{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if info.Size() == 0 {
		return Snapshot{}, errors.New("snapshot: the copy arrived empty")
	}
	hash, _, err := store.PutFile(f.Name())
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: the copy could not be kept: %w", err)
	}
	return Snapshot{Hash: hash, Host: host, Paths: present, Absent: absent, Bytes: info.Size()}, nil
}

// whichExist asks the far side which of the paths are there, and takes the answer as the
// list of what it printed rather than as an assumption about what should be.
func whichExist(ctx context.Context, r Runner, host string, paths []string) ([]string, error) {
	var out bytes.Buffer
	code, err := r.Run(ctx, existCommand(paths), nil, &out)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %s could not be asked what it holds: %w", host, err)
	}
	if code != 0 {
		return nil, fmt.Errorf("snapshot: %s reported exit %d while being asked what it holds", host, code)
	}
	var present []string
	want := map[string]bool{}
	for _, p := range paths {
		want[strings.TrimPrefix(p, "/")] = true
	}
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		// Only a name this call asked about counts. A far shell that printed something
		// else — a login banner in a profile, a warning — is not a path being reported.
		if line != "" && want[line] {
			present = append(present, "/"+line)
		}
	}
	return present, nil
}

// Restore sends a kept copy back to the machine it came from.
//
// The bytes are re-hashed before they leave, because the handle arrived from a request and
// a store that is content-addressed is only honest if the reader checks it. The far side's
// own status is what answers whether the write-back worked; a tar that could not open a
// file it is restoring is a failure somebody has to be told about.
func Restore(ctx context.Context, r Runner, store *blob.Store, host, hash string) error {
	if store == nil {
		return errors.New("snapshot: nowhere to read the copy from")
	}
	data, err := store.Get(hash)
	if err != nil {
		return fmt.Errorf("snapshot: the copy %s cannot be read back: %w", short(hash), err)
	}
	if got := Hash(data); got != strings.ToLower(hash) {
		return fmt.Errorf("snapshot: the bytes kept as %s are not those: they hash to %s", short(hash), short(got))
	}
	var sink io.Writer = io.Discard
	code, err := r.Run(ctx, untarCommand, bytes.NewReader(data), sink)
	if err != nil {
		return fmt.Errorf("snapshot: the copy could not be sent back to %s: %w", host, err)
	}
	if code != 0 {
		return fmt.Errorf("snapshot: %s reported exit %d while putting %s back", host, code, short(hash))
	}
	return nil
}

// Hash is the handle a set of bytes is kept under: the sha256 the store addresses it by,
// spelled the same way in either direction.
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// cappedWriter counts the bytes arriving and refuses the transfer at the bound, which is
// the only way a copy of a directory nobody meant to fill can be stopped rather than
// measured afterwards.
type cappedWriter struct {
	f    *os.File
	max  int64
	n    int64
	over bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	if w.n > w.max {
		w.over = true
		return len(p), fmt.Errorf("snapshot: the copy passed its %s bound", human(w.max))
	}
	return w.f.Write(p)
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
