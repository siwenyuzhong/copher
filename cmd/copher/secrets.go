package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/secret"
)

// The secrets subcommand is here for the one failure a sealed configuration cannot talk
// itself out of: the key that opens it belongs to a machine, not to the file. A
// configuration copied to a new host, a reinstalled macOS whose login keychain outlived
// the program, a restored backup of one file and not the key beside it — each of those
// used to leave a person with a config they could read but not run.
//
// Two commands, then: status says where the key is and which values it cannot open;
// rekey moves every value it can still read onto a key this machine holds, keeping the
// old key and every file it touches beside itself first. Neither of them prints a
// plaintext: a status line lands in a scrollback, a paste into an issue, a log.
//
// The report goes to a writer rather than to the standard output because the useful
// part of a rotation is which files it rewrote, and that is worth a test.

func secretsCmd(args []string) error {
	if len(args) == 0 {
		return secretsUsage
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "status":
		return secretsStatus(os.Stdout, rest)
	case "rekey":
		return secretsRekey(os.Stdout, rest)
	default:
		return fmt.Errorf("%w (unknown subcommand %q)", secretsUsage, sub)
	}
}

var secretsUsage = errors.New("usage: copher secrets status [-dir DIR] [-db PATH]\n" +
	"       copher secrets rekey  [-dir DIR] [-db PATH] [-to KEY_FILE] [-dry-run]")

// sealedValue is one string in one configuration file that the secret store sealed,
// with the dotted place it came from and a setter that puts a new value back exactly
// there. Its file is the sealedFile holding it, which is where a report gets the name.
type sealedValue struct {
	// dotted is where inside the file the string sits: providers.demo.apiKey,
	// server.keys[1].token. A list of lost keys that names neither the file nor the
	// entry is not an answer to "which key do I re-enter".
	dotted string
	value  string
	set    func(string)
}

// sealedFile is a configuration file, its decoded document, and the sealed values inside
// it. The document is kept because rewriting means marshalling the whole thing back out:
// a rewrite that rebuilt a file from a list of dotted paths would drop every entry it
// was not told about.
type sealedFile struct {
	path     string
	doc      map[string]any
	values   []sealedValue
	writable bool
}

// loadSealedFiles reads every configuration file this location reads, in the order Load
// reads them, and pulls the sealed values out of the ones that hold any. A path that is
// simply absent is not an error — a location has a dozen candidates and usually two
// exist — but a file that exists and will not parse is, because a rotation cannot leave
// a configuration it could not read alone.
func loadSealedFiles(dir string) ([]sealedFile, error) {
	rewritable := map[string]bool{}
	for _, p := range config.RewritableConfigFiles(dir) {
		rewritable[filepath.Clean(p)] = true
	}
	var out []sealedFile
	seen := map[string]bool{}
	for _, p := range allConfigFiles(dir) {
		path := filepath.Clean(p)
		if seen[path] {
			continue
		}
		seen[path] = true
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		writable := rewritable[path]
		doc, err := decodeConfigJSON(raw, !writable)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		f := sealedFile{path: path, doc: doc, writable: writable}
		collectSealed(doc, "", &f.values)
		if len(f.values) > 0 {
			slices.SortFunc(f.values, func(a, b sealedValue) int { return strings.Compare(a.dotted, b.dotted) })
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b sealedFile) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// allConfigFiles is both kinds of configuration file in one sorted list. Sorted by path
// is the presentation a report needs; the writable flag is what decides which of them
// anything here may rewrite.
func allConfigFiles(dir string) []string {
	out := append([]string{}, config.RewritableConfigFiles(dir)...)
	out = append(out, config.HandAuthoredConfigFiles(dir)...)
	slices.Sort(out)
	return out
}

// decodeConfigJSON unmarshals a configuration file, or hands back nil when the bytes
// hold nothing at all. The hand-authored .jsonc files are stripped of their comments by
// the same function Load uses: reading one is not the same as rewriting it, and nothing
// here ever writes a file it did not parse.
func decodeConfigJSON(raw []byte, jsonc bool) (map[string]any, error) {
	if jsonc {
		raw = config.StripJSONC(raw)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	return doc, nil
}

// collectSealed walks a decoded document for sealed strings, keeping a setter with each
// so a rewrite touches the value where it lives.
func collectSealed(v any, dotted string, out *[]sealedValue) {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			path := k
			if dotted != "" {
				path = dotted + "." + k
			}
			if s, ok := child.(string); ok && secret.Sealed(s) {
				key, parent := k, node
				*out = append(*out, sealedValue{dotted: path, value: s,
					set: func(nv string) { parent[key] = nv }})
				continue
			}
			collectSealed(child, path, out)
		}
	case []any:
		for i, child := range node {
			path := fmt.Sprintf("%s[%d]", dotted, i)
			if s, ok := child.(string); ok && secret.Sealed(s) {
				idx, parent := i, node
				*out = append(*out, sealedValue{dotted: path, value: s,
					set: func(nv string) { parent[idx] = nv }})
				continue
			}
			collectSealed(child, path, out)
		}
	}
}

func secretsStatus(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("secrets status", flag.ContinueOnError)
	fs.SetOutput(w)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path (its directory holds the master key)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// The store is rooted at the state directory and asked nothing: a status line that
	// read the key would create one in a directory nobody has sealed anything in yet.
	store := secret.New(stateDirFor(*db), nil)

	fmt.Fprintf(w, "state directory: %s\n", stateDirFor(*db))
	fmt.Fprintf(w, "master key:      %s\n", keyFileState(store.KeyPath()))
	for _, note := range store.Check() {
		fmt.Fprintf(w, "note:            %s\n", note)
	}
	files, err := loadSealedFiles(*dir)
	if err != nil {
		return err
	}
	var lost []string
	total := 0
	for _, f := range files {
		for i := range f.values {
			v := &f.values[i]
			total++
			if !store.Opens(v.value) {
				lost = append(lost, fmt.Sprintf("%s  (%s)", v.dotted, f.path))
				fmt.Fprintf(w, "  UNREADABLE  %s  (%s)\n", v.dotted, f.path)
				continue
			}
			hand := ""
			if !f.writable {
				hand = "  (hand-authored: never rewritten)"
			}
			fmt.Fprintf(w, "  readable    %s  (%s)%s\n", v.dotted, f.path, hand)
		}
	}
	if total == 0 {
		fmt.Fprintln(w, "no sealed values in the configuration files this location reads")
		return nil
	}
	fmt.Fprintf(w, "\n%d of %d sealed value(s) cannot be unlocked with this machine's key.\n", len(lost), total)
	for _, name := range lost {
		fmt.Fprintf(w, "  %s\n", name)
	}
	if len(lost) == 0 {
		return nil
	}
	// The consequence is the useful part: an unreadable key is a provider that starts
	// with nothing configured, which is a thing to fix in the models page rather than a
	// mystery error late in a turn.
	fmt.Fprintln(w, "\nThose are treated as not configured. Enter them again in the models page, or")
	fmt.Fprintln(w, "rotate onto a key this machine holds:")
	fmt.Fprintln(w, "  copher secrets rekey              # a new key, and re-seal what still opens")
	fmt.Fprintln(w, "  copher secrets rekey -to FILE     # the master.key copied from the other machine")
	return nil
}

func secretsRekey(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("secrets rekey", flag.ContinueOnError)
	fs.SetOutput(w)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path (its directory holds the master key)")
	to := fs.String("to", "", "rotate onto the key in this master.key-format file instead of a new one")
	dryRun := fs.Bool("dry-run", false, "report what would change and write nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	store := secret.New(stateDirFor(*db), nil)
	oldKey, err := store.CurrentKey()
	if err != nil {
		return err
	}
	target, err := targetKey(*to)
	if err != nil {
		return err
	}
	if string(target) == string(oldKey) {
		fmt.Fprintln(w, "that is already the key in use; nothing to do")
		return nil
	}
	files, err := loadSealedFiles(*dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		fmt.Fprintln(w, "no sealed values to move")
		return nil
	}
	// Everything is looked at before anything is written. A rotation that stopped
	// halfway would leave some values under the old key and some under the new one,
	// which is the same loss this command is here to repair, arrived at by a longer
	// route and with less to go back to.
	plain := map[*sealedValue]string{}
	adopted := map[*sealedValue]bool{}
	var blocked []string
	for fi := range files {
		for i := range files[fi].values {
			v := &files[fi].values[i]
			if secret.OpensWith(target, v.value) {
				// The value already belongs to the key being adopted. That is the repair
				// arriving rather than an obstacle to it, and the file holding it is not
				// rewritten to prove the point.
				adopted[v] = true
				continue
			}
			opened, err := store.Open(v.value)
			here := files[fi].path + " " + v.dotted
			switch {
			case err != nil:
				// A value under neither key cannot be moved and cannot be kept readable by
				// a rotation; leaving it alone would only say so later, as a wrong-key
				// error from a provider.
				blocked = append(blocked, fmt.Sprintf(
					"%s: %v (it is sealed under a key this machine does not hold, and not under the "+
						"one being adopted either)", here, err))
			case !files[fi].writable:
				blocked = append(blocked, fmt.Sprintf("%s is in a hand-authored file, which is never "+
					"rewritten: move that entry into the JSON config, or re-enter the key afterwards", here))
			default:
				plain[v] = opened
			}
		}
	}
	if len(blocked) > 0 {
		// An unreadable value is the one thing a rotation cannot do anything about, and
		// a hand-authored file is the one thing it must not do anything to. Either way
		// the answer is to stop, not to write the half that was easy.
		fmt.Fprintln(w, "rekey stopped with nothing written. These are in the way:")
		for _, b := range blocked {
			fmt.Fprintf(w, "  - %s\n", b)
		}
		return errors.New("rekey aborted")
	}
	fmt.Fprintf(w, "rotating the master key in %s onto %s\n", store.KeyPath(), keyDescription(*to))
	for _, f := range files {
		fmt.Fprintf(w, "  %s\n", f.path)
		for i := range f.values {
			v := &f.values[i]
			tail := ""
			if adopted[v] {
				tail = "  (already sealed under that key: left as it is)"
			}
			fmt.Fprintf(w, "    %s%s\n", v.dotted, tail)
		}
	}
	if len(plain) == 0 {
		fmt.Fprintf(w, "nothing to re-seal: %d value(s) already belong to that key\n", len(adopted))
	} else {
		fmt.Fprintf(w, "%d value(s) will be re-sealed under the new key\n", len(plain))
	}
	if *dryRun {
		fmt.Fprintln(w, "dry run: nothing written")
		return nil
	}
	// The key is backed up before it is replaced: the copy about to stop working is the
	// only thing that can still open a value somebody decides not to move later.
	if err := backup(store.KeyPath(), store.KeyPath()+".pre-rekey", 0o600); err != nil {
		return err
	}
	// The key changes before the files do, because resealing needs a store that already
	// holds the new one, and a file written under a key the write of which was refused
	// would be one more unreadable value rather than a repair.
	if _, err := store.SetKey(target); err != nil {
		return err
	}
	for fi := range files {
		f := &files[fi]
		moved := 0
		for i := range f.values {
			v := &f.values[i]
			opened, ok := plain[v]
			if !ok {
				continue
			}
			sealed, err := store.Seal(opened)
			if err != nil {
				return fmt.Errorf("resealing %s %s: %w", f.path, v.dotted, err)
			}
			v.set(sealed)
			moved++
		}
		if moved == 0 {
			// A file whose values already belong to the adopted key, or whose readable
			// values are all in someone's hand-authored file, is not touched at all.
			continue
		}
		out, err := json.MarshalIndent(f.doc, "", "  ")
		if err != nil {
			return err
		}
		if err := backup(f.path, f.path+".bak", 0o600); err != nil {
			return err
		}
		// The lock is held for the rewrite, not for the whole run: a rotation that
		// outlasted its own lock would only hide the process saving a provider beside it.
		if err := core.WithLock(f.path, func() error {
			return core.AtomicWrite(f.path, append(out, '\n'), 0o600, 0o755)
		}); err != nil {
			return fmt.Errorf("writing %s: %w", f.path, err)
		}
		fmt.Fprintf(w, "re-sealed %d value(s) in %s (previous copy kept at %s.bak)\n",
			moved, f.path, f.path)
	}
	fmt.Fprintln(w, "done. A value this machine could not open stays unconfigured until you enter it again.")
	return nil
}

// targetKey resolves what the new key is: the contents of a key file somebody still has
// from the machine that worked, or a fresh random one.
func targetKey(to string) ([]byte, error) {
	if to == "" {
		fresh := make([]byte, 32)
		if _, err := rand.Read(fresh); err != nil {
			return nil, err
		}
		return fresh, nil
	}
	raw, err := os.ReadFile(to)
	if err != nil {
		return nil, fmt.Errorf("reading -to: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a base64 key: %w", to, err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("%s holds %d bytes; a master key is 32", to, len(key))
	}
	return key, nil
}

// backup keeps a copy of a file beside itself before this command replaces it. A file
// that is not there is not a failure: a state directory with no key file yet has nothing
// to keep, and the rotation is about to make the first one.
func backup(path, dest string, mode os.FileMode) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return core.AtomicWrite(dest, raw, mode, 0o700)
}

// keyFileState describes the key file in the words a person needs: there, missing, or
// there and unusable. It reads the file rather than the store because the store creates
// a key on the way to reporting on it.
func keyFileState(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "none here yet (the first sealed value creates one)"
		}
		return "unreadable: " + err.Error()
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != 32 {
		return path + " exists but does not hold a usable key"
	}
	return path
}

// stateDirFor is the state directory a -db flag points at. Leaving the flag alone leaves
// the environment alone too, which is how a test roots the whole thing in a temporary
// directory.
func stateDirFor(db string) string {
	if strings.TrimSpace(db) == "" {
		return app.StateDir()
	}
	return filepath.Dir(db)
}

func keyDescription(keyFile string) string {
	if keyFile == "" {
		return "a newly generated key"
	}
	return "the key from " + filepath.Clean(keyFile)
}
