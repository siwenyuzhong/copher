package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/app"
	"copher/internal/store"
)

// A WAL database is not the file it is named after: the writes that happened since the
// last checkpoint are in a second file beside it, and the pair is only consistent while
// nobody is writing. So the ordinary backup habit — copy the data file out of the way
// now and then — yields a copy that is either a few hundred transactions behind or a
// file that will not open at all. This command asks the database for one consistent
// image instead, which is SQLite's own answer (VACUUM INTO) rather than a format copher
// would have to keep compatible with itself.
//
// The result is a database on its own with no -wal beside it, so restoring it means
// pointing COPHER_DB at the file. Nothing is printed about the contents: the sessions
// hold prompts, and a backup command whose report leaks a transcript into a scrollback
// is not a backup command anybody wants.

func backupCmd(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	to := fs.String("to", "", "where to write the backup (default: beside the database, named by the second)")
	jsonMode := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// The configuration is loaded rather than the path guessed at, because -db arrives
	// here the way it arrives everywhere else: as the environment the rest of the
	// program reads.
	if _, err := loadConfig(*dir, "", "", *db, "warn"); err != nil {
		return err
	}
	src := app.DBPath()
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		// Opening it anyway would answer "back up my data" by creating an empty
		// database and backing that up.
		return fmt.Errorf("no database at %s yet; nothing to back up", src)
	}
	dest := strings.TrimSpace(*to)
	if dest == "" {
		dest = filepath.Join(filepath.Dir(src), "copher-backup-"+time.Now().UTC().Format("20060102T150405Z")+".db")
		if _, err := os.Stat(dest); err == nil {
			// Two backups in one second. The refusal further down would blame a name
			// nobody chose, so this one says what happened instead.
			return fmt.Errorf("%s is already there; a second backup in the same second needs -to", dest)
		}
	}

	st, err := store.OpenSQLite(src)
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	started := time.Now()
	if err := st.VacuumInto(ctx, dest); err != nil {
		return err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return fmt.Errorf("the backup was written and then could not be seen at %s: %w", dest, err)
	}
	took := time.Since(started).Round(time.Millisecond)

	if *jsonMode {
		data, err := json.Marshal(map[string]any{
			"database": src,
			"backup":   dest,
			"bytes":    info.Size(),
			"tookMs":   took.Milliseconds(),
		})
		if err != nil {
			return err
		}
		fmt.Fprintln(w, string(data))
		return nil
	}
	fmt.Fprintf(w, "database: %s\nbackup:   %s (%s, %s)\n", src, dest, humanBytes(info.Size()), took)
	fmt.Fprintln(w, "The backup is a whole database of its own: restore it by pointing COPHER_DB at the file,")
	fmt.Fprintln(w, "or by copying it over the database. The -wal beside the original is not part of it.")
	return nil
}

// humanBytes keeps a size readable in the one place a backup says what it made. A
// gigabyte printed as 1073741824 is a number a person has to divide by hand.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
