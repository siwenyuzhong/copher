package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"copher/internal/core"
	"copher/internal/id"
)

// SQLite is a WAL-backed event store with materialized session/message
// projections. Writes for one session are serialized by its actor; across
// sessions SQLite's single-writer model applies, with the driver's busy timeout
// and the retries beside it (busy.go) absorbing bursts.
type SQLite struct {
	db *sql.DB
}

// OpenSQLite opens (and migrates) the database at path.
func OpenSQLite(path string) (*SQLite, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		// The driver's own hold on a lock, stated once in busy.go and turned into the
		// milliseconds this pragma wants.
		"&_pragma=busy_timeout(" + strconv.Itoa(int(busyDriverTimeout/time.Millisecond)) + ")" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	s := &SQLite{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLite) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id         TEXT PRIMARY KEY,
			project_id TEXT NOT NULL DEFAULT '',
			parent_id  TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			data       BLOB NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_status ON sessions(status)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id         TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			seq        INTEGER NOT NULL,
			data       BLOB NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, seq)`,
		`CREATE TABLE IF NOT EXISTS events (
			session_id TEXT NOT NULL,
			seq        INTEGER NOT NULL,
			type       TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			data       BLOB NOT NULL,
			PRIMARY KEY (session_id, seq)
		)`,
		// Which process is running a session's turn right now. The CLI and the
		// desktop sidecar share this database but not their actors, so a loader
		// needs a way to tell "a turn is in flight elsewhere" from "the process
		// that owned it died": the claim plus its heartbeat is that way. See
		// internal/session/own.go.
		`CREATE TABLE IF NOT EXISTS session_owners (
			session_id TEXT PRIMARY KEY,
			pid        INTEGER NOT NULL,
			heartbeat  INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS approvals (
			id         TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			action     TEXT NOT NULL,
			resource   TEXT NOT NULL,
			created_by TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_project ON approvals(project_id)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id          TEXT PRIMARY KEY,
			session_id  TEXT NOT NULL,
			subject     TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'pending',
			position    INTEGER NOT NULL DEFAULT 0,
			blocked_by  TEXT NOT NULL DEFAULT '[]',
			created_at  INTEGER NOT NULL DEFAULT 0,
			updated_at  INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_session ON tasks(session_id, position)`,
		// Durable notes that outlive the session that learned them. A project note is
		// read by the next turn in the same repository; a global note follows the
		// person. See internal/memory for the vocabulary and the prompt budget.
		`CREATE TABLE IF NOT EXISTS memories (
			id         TEXT PRIMARY KEY,
			project_id TEXT NOT NULL DEFAULT '',
			scope      TEXT NOT NULL DEFAULT 'project',
			kind       TEXT NOT NULL DEFAULT 'fact',
			text       TEXT NOT NULL,
			tags       TEXT NOT NULL DEFAULT '[]',
			source     TEXT NOT NULL DEFAULT '',
			pinned     INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memories_project ON memories(project_id, scope, pinned DESC, updated_at DESC)`,
		// Named recipes and what running them left behind. A definition is the file
		// somebody wrote; a run is a record of one execution and outlives the
		// definition it named.
		`CREATE TABLE IF NOT EXISTS workflows (
			id          TEXT PRIMARY KEY,
			project_id  TEXT NOT NULL DEFAULT '',
			name        TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			spec        BLOB NOT NULL,
			created_at  INTEGER NOT NULL DEFAULT 0,
			updated_at  INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_workflows_project ON workflows(project_id, name)`,
		`CREATE TABLE IF NOT EXISTS workflow_runs (
			id          TEXT PRIMARY KEY,
			workflow_id TEXT NOT NULL DEFAULT '',
			project_id  TEXT NOT NULL DEFAULT '',
			name        TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL,
			started_at  INTEGER NOT NULL DEFAULT 0,
			finished_at INTEGER NOT NULL DEFAULT 0,
			data        BLOB NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_workflow_runs_workflow ON workflow_runs(workflow_id, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_workflow_runs_project ON workflow_runs(project_id, started_at DESC)`,
		// Scheduled prompts. next_run and the lease are queried, so they are
		// columns rather than something unpacked out of a blob.
		`CREATE TABLE IF NOT EXISTS jobs (
			id          TEXT PRIMARY KEY,
			cron        TEXT NOT NULL,
			prompt      TEXT NOT NULL,
			session_id  TEXT NOT NULL DEFAULT '',
			mode        TEXT NOT NULL DEFAULT '',
			agent       TEXT NOT NULL DEFAULT '',
			model       TEXT NOT NULL DEFAULT '',
			project_id  TEXT NOT NULL DEFAULT '',
			workdir     TEXT NOT NULL DEFAULT '',
			enabled     INTEGER NOT NULL DEFAULT 1,
			next_run    INTEGER NOT NULL DEFAULT 0,
			last_run    INTEGER NOT NULL DEFAULT 0,
			last_result TEXT NOT NULL DEFAULT '',
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_until INTEGER NOT NULL DEFAULT 0,
			catch_up    TEXT NOT NULL DEFAULT '',
			max_missed  INTEGER NOT NULL DEFAULT 0,
			created_at  INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_due ON jobs(enabled, next_run)`,
		// What a permission decision cost: one row each time a rule or a human had to
		// weigh something. See internal/store/audit.go for what is deliberately absent.
		// exit_code is nullable on purpose: a row whose command never reported is not
		// the same statement as a row whose command reported zero.
		`CREATE TABLE IF NOT EXISTS audit (
			id           TEXT PRIMARY KEY,
			project_id   TEXT NOT NULL DEFAULT '',
			session_id   TEXT NOT NULL DEFAULT '',
			action       TEXT NOT NULL,
			resource     TEXT NOT NULL DEFAULT '',
			decision     TEXT NOT NULL,
			origin       TEXT NOT NULL DEFAULT '',
			host         TEXT NOT NULL DEFAULT '',
			agent        TEXT NOT NULL DEFAULT '',
			model        TEXT NOT NULL DEFAULT '',
			call_id      TEXT NOT NULL DEFAULT '',
			exit_code    INTEGER,
			terminal_id  TEXT NOT NULL DEFAULT '',
			offset_start INTEGER NOT NULL DEFAULT 0,
			offset_end   INTEGER NOT NULL DEFAULT 0,
			host_log     TEXT NOT NULL DEFAULT '',
			snapshot_id  TEXT NOT NULL DEFAULT '',
			snapshot_note TEXT NOT NULL DEFAULT '',
			remote_session TEXT NOT NULL DEFAULT '',
			created_at   INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_project ON audit(project_id, created_at)`,
		// The undo journal. existed_before/after keep "no such file" apart from an
		// empty file, which is what makes a create or delete reversible.
		`CREATE TABLE IF NOT EXISTS undo_files (
			session_id     TEXT NOT NULL,
			turn           INTEGER NOT NULL,
			path           TEXT NOT NULL,
			existed_before INTEGER NOT NULL DEFAULT 0,
			existed_after  INTEGER NOT NULL DEFAULT 0,
			before_blob    BLOB,
			after_blob     BLOB,
			mode           INTEGER NOT NULL DEFAULT 420,
			label          TEXT NOT NULL DEFAULT '',
			created_at     INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (session_id, turn, path)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_undo_session_turn ON undo_files(session_id, turn DESC)`,
		`CREATE TABLE IF NOT EXISTS undo_meta (
			session_id TEXT PRIMARY KEY,
			next_turn  INTEGER NOT NULL DEFAULT 1,
			head       INTEGER NOT NULL DEFAULT 0
		)`,
		// External events and their fate: one row per webhook, alert or callback,
		// updated as it walks from received to acted/ignored/error.
		`CREATE TABLE IF NOT EXISTS triggers (
			id         TEXT PRIMARY KEY,
			source     TEXT NOT NULL,
			thread     TEXT NOT NULL DEFAULT '',
			text       TEXT NOT NULL,
			meta       TEXT NOT NULL DEFAULT '',
			session_id TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL,
			reason     TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_triggers_source ON triggers(source, created_at DESC, id DESC)`,
		// How the web sidebar sorts a session: pinned to the top or filed away. A
		// separate table because the session row is one json blob the actor owns, and
		// project membership comes from a join so nothing here can drift or outlive
		// the session it points at. See internal/store/views.go.
		`CREATE TABLE IF NOT EXISTS session_views (
			session_id TEXT PRIMARY KEY,
			pinned     INTEGER NOT NULL DEFAULT 0,
			archived   INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		)`,
		// 哨兵 Bot 的留痕。它在一段没人看着的时间里做事，所以“它做了什么”不能只
		// 存在于内存里：一条值守记录必须活过写下它的那个进程。
		`CREATE TABLE IF NOT EXISTS sentry_events (
			id            TEXT PRIMARY KEY,
			project_id    TEXT NOT NULL DEFAULT '',
			session_id    TEXT NOT NULL,
			session_title TEXT NOT NULL DEFAULT '',
			kind          TEXT NOT NULL,
			open_tasks    TEXT NOT NULL DEFAULT '[]',
			text          TEXT NOT NULL DEFAULT '',
			round         INTEGER NOT NULL DEFAULT 0,
			created_at    INTEGER NOT NULL DEFAULT 0,
			user_id       TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sentry_events_created ON sentry_events(created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sentry_events_session ON sentry_events(session_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS hidden_vcs_commits (
			project_id TEXT NOT NULL DEFAULT '',
			repo_root  TEXT NOT NULL DEFAULT '',
			hash       TEXT NOT NULL,
			PRIMARY KEY(project_id, repo_root, hash)
		)`,
		// Copher 自己的账号体系（不对接第三方）。users 是一张用户名表，user_sessions
		// 是登录后签发的一枚长寿命 token，一个月后过期。见 internal/store/auth.go。
		`CREATE TABLE IF NOT EXISTS users (
			id            TEXT PRIMARY KEY,
			username      TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			avatar        TEXT NOT NULL DEFAULT '',
			nickname      TEXT NOT NULL DEFAULT '',
			created_at    INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS user_sessions (
			token      TEXT PRIMARY KEY,
			user_id    TEXT NOT NULL,
			created_at INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_user_sessions_expires ON user_sessions(expires_at)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// 任务按用户隔离：会话的创建者账号，与 data 里的 userID 同值单列存放，
	// 让列表查询能在 SQL 里过滤。老会话无归属（空串），对所有账号保持可见。
	if err := s.ensureColumn("sessions", "user_id", `user_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 哨兵记录跟随会话归属：老记录无主（空串），对所有账号保持可见。
	if err := s.ensureColumn("sentry_events", "user_id", `user_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// Columns the earliest rounds of jobs did not have. A CREATE TABLE IF NOT
	// EXISTS above is a no-op against an existing database, so a job stored before
	// these existed needs them added rather than re-created — see ensureColumn.
	for _, col := range []struct{ name, ddl string }{
		{"catch_up", `catch_up TEXT NOT NULL DEFAULT ''`},
		{"max_missed", `max_missed INTEGER NOT NULL DEFAULT 0`},
		{"model", `model TEXT NOT NULL DEFAULT ''`},
		// 任务按用户隔离：创建者账号。老任务没有归属（空串），对所有登录用户保持可见。
		{"user_id", `user_id TEXT NOT NULL DEFAULT ''`},
	} {
		if err := s.ensureColumn("jobs", col.name, col.ddl); err != nil {
			return err
		}
	}
	// Steps saved before dependencies existed simply had none, which is the empty
	// list, so the added column needs no backfill.
	if err := s.ensureColumn("tasks", "blocked_by", `blocked_by TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	// The machine one row's command ran on. A trail written before the column
	// existed is a trail of local commands, which is exactly what an empty host
	// means, so there is nothing to backfill either.
	if err := s.ensureColumn("audit", "host", `host TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 昵称是后加的列：老库里的账号没有昵称，读出来为空，界面按用户名兜底。
	if err := s.ensureColumn("users", "nickname", `nickname TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// What the decision was worth after the work: who asked (agent, model), which tool
	// call it belonged to (the key the outcome is written back onto), and what came
	// back. A row from before these existed simply has no outcome attached, which is
	// the same answer as a command whose status never arrived, so nothing is backfilled.
	for _, col := range []struct{ name, ddl string }{
		{"agent", `agent TEXT NOT NULL DEFAULT ''`},
		{"model", `model TEXT NOT NULL DEFAULT ''`},
		{"call_id", `call_id TEXT NOT NULL DEFAULT ''`},
		{"exit_code", `exit_code INTEGER`},
		{"terminal_id", `terminal_id TEXT NOT NULL DEFAULT ''`},
		{"offset_start", `offset_start INTEGER NOT NULL DEFAULT 0`},
		{"offset_end", `offset_end INTEGER NOT NULL DEFAULT 0`},
		// Where the machine kept its own copy, what was copied back in case the write
		// has to be undone, and the far-side session the call belongs to. All four are
		// written after the row exists, by the same UPDATE that fills in the status.
		{"host_log", `host_log TEXT NOT NULL DEFAULT ''`},
		{"snapshot_id", `snapshot_id TEXT NOT NULL DEFAULT ''`},
		{"snapshot_note", `snapshot_note TEXT NOT NULL DEFAULT ''`},
		{"remote_session", `remote_session TEXT NOT NULL DEFAULT ''`},
	} {
		if err := s.ensureColumn("audit", col.name, col.ddl); err != nil {
			return err
		}
	}
	// An index names its columns, so this one is built only after the column is
	// certain to exist: against an audit table from before host, creating it inside
	// the schema loop above failed the whole open with "no such column: host".
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_audit_host ON audit(project_id, host, created_at)`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// The outcome arrives by call id, one UPDATE per finished tool call, so the read
	// is keyed the way the write is rather than scanning the whole trail each time.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_audit_call ON audit(call_id)`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// "Which of the writes on that server can still be undone?" is asked with a snapshot
	// id, from the restore path and from the listing that offers it.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_audit_snapshot ON audit(snapshot_id)`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// Today's token spend is asked by event type and time window; without this the
	// question scans every event the process has ever written.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_events_type_created ON events(type, created_at)`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return s.migrateVersioned()
}

// ------------------------------------------------------------ schema versions

// schemaBaseline is the version a database reaches with no step from migrations at all.
// The statements above declare every table and every column this build knows and run on
// every open, so by the time the version number is read an old database has been brought
// forward and a new one has been created. A step that only restated them would be a step
// that must never run twice, which is why the baseline is stamped rather than replayed.
const schemaBaseline = 1

// A migration is what those statements cannot say: an ALTER against a table that already
// exists, an index over a column that is not in the CREATE above, a value that used to be
// hard-coded in the program and now has to be written into the rows. Nothing else belongs
// here — a table added whole is one more statement above, and the baseline covers it.
//
// The numbers are append-only, the way a changelog is: the same version has to mean the
// same step in every build, or one build's step runs in the place of another's and the
// only repair left is a file nobody can open.
type migration struct {
	version int
	// note is what the step was for. It is in the error a failed step produces, because
	// "cannot open the database" is not a thing a person can act on and "version 2, the
	// dedup column on triggers" is.
	note string
	// apply is nil for the baseline. A step runs on its own transaction and nowhere
	// else: the pool here is sixteen connections wide and takes locks immediately, so a
	// statement sent through s.db while a step held its transaction would be a second
	// connection waiting on the lock the first one holds.
	apply func(*SQLite, *sql.Tx) error
}

// migrations is the changelog, oldest step first, every number above schemaBaseline.
// pendingMigrations is what keeps that honest on the way past.
var migrations = []migration{
	{
		version: 2,
		note:    "the dedup column on triggers and the index that makes one sender's key one row",
		apply: func(s *SQLite, tx *sql.Tx) error {
			// The column is not in the CREATE above on purpose: a new database runs this
			// step too, and a column both the baseline and a step declare is a step that
			// fails on the second of the two. DEFAULT '' is what makes the ALTER immediate
			// rather than a rewrite of every row.
			if _, err := tx.Exec(`ALTER TABLE triggers ADD COLUMN dedup TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
			// Partial, because the empty key is the ordinary case and a unique index over
			// it would let a database hold exactly one event from a source that never
			// names them.
			_, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS triggers_dedup
				ON triggers(source, dedup) WHERE dedup <> ''`)
			return err
		},
	},
	{
		version: 3,
		note:    "the current_password column on user_sessions",
		apply: func(s *SQLite, tx *sql.Tx) error {
			_, err := tx.Exec(`ALTER TABLE user_sessions ADD COLUMN current_password TEXT NOT NULL DEFAULT ''`)
			return err
		},
	},
}

// migrateVersioned brings the database up to the newest step this build knows. It runs
// after the statements above on purpose: a step that ran before them would be migrating a
// schema that was about to be changed underneath it anyway.
func (s *SQLite) migrateVersioned() error {
	current, err := s.userVersion()
	if err != nil {
		return err
	}
	pending, latest, err := pendingMigrations(current, migrations)
	if err != nil {
		return err
	}
	// A number above every step known here was written by a newer copher. Opening it
	// additively is how two builds take turns on one file: the older one adds back what
	// the newer one removed, stamps nothing, and leaves the newer one to undo it again on
	// its own next start — with the rows of a session nobody can read in between.
	if current > latest {
		return fmt.Errorf("migrate: this database is at schema version %d, which is newer than version %d that this build knows; "+
			"open it with the copher that wrote it", current, latest)
	}
	for _, m := range pending {
		if err := s.runMigration(m); err != nil {
			return err
		}
	}
	return nil
}

// pendingMigrations is the list this database still needs, oldest first, beside the
// highest number in the changelog it was given.
func pendingMigrations(current int, steps []migration) (pending []migration, latest int, err error) {
	latest = schemaBaseline
	if current < schemaBaseline {
		pending = append(pending, migration{version: schemaBaseline, note: "the schema every open declares"})
	}
	for i, m := range steps {
		if m.version <= latest {
			return nil, 0, fmt.Errorf("migrate: the step at index %d (%s) is numbered %d, which does not follow %d; "+
				"schema versions are append-only", i, m.note, m.version, latest)
		}
		latest = m.version
		if m.version > current {
			pending = append(pending, m)
		}
	}
	return pending, latest, nil
}

// runMigration applies one step and stamps its number in the same transaction. Together
// is the point: a step that ran without being recorded runs again at the next open, which
// is harmless for the idempotent kind and fatal for an ALTER, and a number written with no
// step behind it is a promise about a schema that is not there.
func (s *SQLite) runMigration(m migration) error {
	tx, err := s.beginWrite(context.Background())
	if err != nil {
		return fmt.Errorf("migrate: version %d (%s): %w", m.version, m.note, err)
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction has nothing left to undo
	if m.apply != nil {
		if err := m.apply(s, tx); err != nil {
			return fmt.Errorf("migrate: version %d (%s): %w", m.version, m.note, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
		return fmt.Errorf("migrate: version %d (%s): stamping: %w", m.version, m.note, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate: version %d (%s): committing: %w", m.version, m.note, err)
	}
	return nil
}

// userVersion reads the number out of the database header. The pragma takes no argument,
// so there is nothing here for a value to escape from.
func (s *SQLite) userVersion() (int, error) {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("migrate: reading user_version: %w", err)
	}
	return v, nil
}

// ensureColumn adds one column to a table that an older build of copher created without
// it. It is the baseline's additive path: a column both the old code and this one read the
// same way needs no number and no backfill, and CREATE TABLE IF NOT EXISTS cannot reach a
// table that already exists, so the check against pragma_table_info is there because ALTER
// TABLE cannot be re-run idempotently and migrate() runs on every open.
//
// A step that cannot be said this way — one that changes what a column means, an index over
// a column named here for the first time, a value that has to be written into the rows that
// are already there — belongs in migrations above, with a version of its own.
func (s *SQLite) ensureColumn(table, column, ddl string) error {
	rows, err := s.db.Query(`SELECT 1 FROM pragma_table_info(?) WHERE name=?`, table, column)
	if err != nil {
		return fmt.Errorf("migrate: inspecting %s: %w", table, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		found = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("migrate: inspecting %s: %w", table, err)
	}
	if found {
		return nil
	}
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + ddl); err != nil {
		return fmt.Errorf("migrate: adding %s.%s: %w", table, column, err)
	}
	return nil
}

// CreateSession inserts a new session.
func (s *SQLite) CreateSession(ctx context.Context, sess core.Session) error {
	return s.SaveSession(ctx, sess)
}

// SaveSession upserts a session.
func (s *SQLite) SaveSession(ctx context.Context, sess core.Session) error {
	data, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions(id, project_id, parent_id, status, updated_at, data, user_id)
		 VALUES(?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   project_id=excluded.project_id,
		   parent_id=excluded.parent_id,
		   status=excluded.status,
		   updated_at=excluded.updated_at,
		   data=excluded.data,
		   user_id=CASE WHEN excluded.user_id<>'' THEN excluded.user_id ELSE sessions.user_id END`,
		sess.ID, sess.ProjectID, sess.ParentID, sess.Status, sess.UpdatedAt.UnixNano(), data, sess.UserID)
	return err
}

// GetSession loads one session.
func (s *SQLite) GetSession(ctx context.Context, id string) (core.Session, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM sessions WHERE id=?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Session{}, ErrNotFound
	}
	if err != nil {
		return core.Session{}, err
	}
	var sess core.Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return core.Session{}, err
	}
	return sess, nil
}

// ListSessions returns sessions ordered by most recently updated.
func (s *SQLite) ListSessions(ctx context.Context, projectID string, limit int, cursor string) ([]core.Session, string, error) {
	return s.listSessionsUser(ctx, projectID, "", limit, cursor)
}

// ListSessionsUser is ListSessions scoped to one account: their own rows plus
// the ownerless ones from before isolation. Empty userID lists everything.
func (s *SQLite) ListSessionsUser(ctx context.Context, projectID, userID string, limit int, cursor string) ([]core.Session, string, error) {
	return s.listSessionsUser(ctx, projectID, userID, limit, cursor)
}

func (s *SQLite) listSessionsUser(ctx context.Context, projectID, userID string, limit int, cursor string) ([]core.Session, string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	args := []any{}
	// Children never enter the list: a session spawned for a review or a
	// delegation is one turn's working material, not a conversation anybody
	// opened. Left visible they surface as "subagent: review" entries that bump
	// the newest ones to the top of every project each time the gate runs, and a
	// person who never asked for a second dialog keeps finding them there.
	// Reading one directly still works — the parent names the child it is about —
	// it is the standing-in-a-list-of-its-own that this takes away.
	where := "WHERE parent_id=''"
	if projectID != "" {
		where += " AND project_id=?"
		args = append(args, projectID)
	}
	if userID != "" {
		// 任务按用户隔离：登录用户看到自己创建的会话与无主的历史会话。
		where += " AND (user_id=? OR user_id='')"
		args = append(args, userID)
	}
	if nano, cid, ok := id.ParseCursor(cursor); ok {
		where += " AND (updated_at < ? OR (updated_at = ? AND id < ?))"
		args = append(args, nano, nano, cid)
	}
	q := `SELECT data FROM sessions ` + where + ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err = s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []core.Session
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, "", err
		}
		var sess core.Session
		if err := json.Unmarshal(data, &sess); err != nil {
			return nil, "", err
		}
		out = append(out, sess)
	}
	var next string
	if len(out) > limit {
		last := out[limit-1]
		next = id.Cursor(last.UpdatedAt.UnixNano(), last.ID)
		out = out[:limit]
	}
	return out, next, rows.Err()
}

// ListOpenSessions names every session whose record still says a turn is open,
// newest first, across all projects and including children. A process that died
// mid-turn leaves the record in that state and nothing ever comes back to close
// it, so this is the query a restart uses to find what it owes a reconciliation.
// The bound is a backstop against a runaway delegation tree, not a page.
func (s *SQLite) ListOpenSessions(ctx context.Context, limit int) ([]core.Session, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM sessions
		 WHERE status IN (?, ?)
		 ORDER BY updated_at DESC, id DESC LIMIT ?`,
		core.StatusRunning, core.StatusWaiting, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []core.Session
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var sess core.Session
		if err := json.Unmarshal(data, &sess); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// ListChildSessions names the sessions one parent delegated, newest first.
// ListSessions hides them (see the comment there), so this is the way to reach
// a child from the record rather than only from the live registry, which
// forgets one as soon as it is evicted: what a delegation tree did stays
// answerable after the tree is gone. The bound is a backstop against a session
// that delegated without end, not a window anybody pages through.
func (s *SQLite) ListChildSessions(ctx context.Context, parentID string) ([]core.Session, error) {
	if parentID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM sessions WHERE parent_id=? ORDER BY updated_at DESC, id DESC LIMIT 200`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []core.Session
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var sess core.Session
		if err := json.Unmarshal(data, &sess); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// DeleteSession removes a session and all of its messages and events.
func (s *SQLite) DeleteSession(ctx context.Context, sid string) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM events WHERE session_id=?`,
		`DELETE FROM messages WHERE session_id=?`,
		`DELETE FROM undo_files WHERE session_id=?`,
		`DELETE FROM undo_meta WHERE session_id=?`,
		`DELETE FROM session_views WHERE session_id=?`,
		`DELETE FROM sessions WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, sid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AppendEvent writes an event and updates materialized projections.
func (s *SQLite) AppendEvent(ctx context.Context, sessionID string, ev core.Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// An event belongs to a session that exists. Without this check every projection
	// below could conjure one back: deleting a conversation whose turn is still
	// winding down leaves that turn writing session.updated as it goes, and the
	// upsert put the row — and the conversation in every list — straight back. The
	// turn's own tail then lands nowhere, which is what a deleted session means.
	// ErrNotFound is the answer the actor already expects here.
	if ev.Type != core.EvSessionCreated {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id=?`, sessionID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO events(session_id, seq, type, created_at, data) VALUES(?,?,?,?,?)`,
		sessionID, ev.Seq, ev.Type, ev.Time.UnixNano(), data); err != nil {
		return err
	}

	switch ev.Type {
	case core.EvSessionCreated, core.EvSessionUpdated:
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		var sess core.Session
		if err := json.Unmarshal(raw, &sess); err != nil {
			return err
		}
		sdata, err := json.Marshal(sess)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions(id, project_id, parent_id, status, updated_at, data)
			 VALUES(?,?,?,?,?,?)
			 ON CONFLICT(id) DO UPDATE SET
			   project_id=excluded.project_id, parent_id=excluded.parent_id,
			   status=excluded.status, updated_at=excluded.updated_at, data=excluded.data`,
			sess.ID, sess.ProjectID, sess.ParentID, sess.Status, sess.UpdatedAt.UnixNano(), sdata); err != nil {
			return err
		}
	case core.EvMessageUpdated:
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		var msg core.Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			return err
		}
		mdata, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO messages(id, session_id, seq, data) VALUES(?,?,?,?)
			 ON CONFLICT(id) DO UPDATE SET data=excluded.data`,
			msg.ID, msg.SessionID, ev.Seq, mdata); err != nil {
			return err
		}
	case core.EvMessageDeleted:
		data, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		var payload struct {
			MessageID string `json:"messageID"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		if payload.MessageID == "" {
			return fmt.Errorf("message.deleted without messageID")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id=? AND session_id=?`, payload.MessageID, sessionID); err != nil {
			return err
		}
	case core.EvSessionDeleted:
		if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id=?`, sessionID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Events returns events after the given sequence.
func (s *SQLite) Events(ctx context.Context, sessionID string, after uint64, limit int) ([]core.Event, error) {
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM events WHERE session_id=? AND seq>? ORDER BY seq ASC LIMIT ?`,
		sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.Event, 0, 32)
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev core.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// InboxEvents reads the queue bookkeeping of one session and nothing else. The types
// are passed as bind arguments rather than spelled into the statement, so a caller
// cannot turn this into a query for whatever it liked.
func (s *SQLite) InboxEvents(ctx context.Context, sessionID string) ([]core.Event, error) {
	types := []string{
		core.EvInboxEnqueued, core.EvInboxSteered,
		core.EvInboxConsumed, core.EvInboxInjected,
	}
	args := append([]any{sessionID}, stringsToArgs(types)...)
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM events WHERE session_id=? AND type IN (`+placeholders(len(types))+`) ORDER BY seq ASC`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]core.Event, 0, 8)
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev core.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func stringsToArgs(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func placeholders(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("?")
	}
	return b.String()
}

// LastSeq returns the highest persisted sequence for a session.
func (s *SQLite) LastSeq(ctx context.Context, sessionID string) (uint64, error) {
	var seq sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM events WHERE session_id=?`, sessionID).Scan(&seq)
	if err != nil {
		return 0, err
	}
	if !seq.Valid {
		return 0, nil
	}
	return uint64(seq.Int64), nil
}

// LastAssistantText returns the text of the newest assistant message in a session
// without loading the whole transcript. Sentry uses it to tell a conversation
// waiting on the person's answer from one that stopped mid-task.
func (s *SQLite) LastAssistantText(ctx context.Context, sessionID string) (string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM messages WHERE session_id=? ORDER BY seq DESC`, sessionID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return "", err
		}
		var m core.Message
		if err := json.Unmarshal(data, &m); err != nil {
			return "", err
		}
		if m.Role == core.RoleAssistant {
			return m.Text(), nil
		}
	}
	return "", rows.Err()
}

// Messages loads the materialized messages for a session.
func (s *SQLite) Messages(ctx context.Context, sessionID string) ([]core.Message, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT data FROM messages WHERE session_id=? ORDER BY seq ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Message
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var m core.Message
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// TodayUsage sums the token usage of every message updated today. It reads the
// events table because that is where the timestamp lives (messages table has no
// created_at column). An empty projectID means every tenant.
//
// One message is updated many times — every streaming checkpoint and every tool
// result re-files it with the same cumulative usage — so summing the events
// directly would count one model call once per update. Only the newest usage per
// message is kept, which is the call's final bill.
func (s *SQLite) TodayUsage(ctx context.Context, projectID string) (core.Usage, error) {
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	startNanos := start.UnixNano()

	// Join events to sessions to filter by project. Only message.updated events
	// carry usage in their payload. Both tables have a data column, so the select
	// has to name its table.
	query := `SELECT events.data FROM events
		JOIN sessions ON events.session_id = sessions.id
		WHERE events.type = ? AND events.created_at >= ?`
	args := []any{core.EvMessageUpdated, startNanos}
	if projectID != "" {
		query += ` AND sessions.project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY events.session_id, events.seq`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return core.Usage{}, err
	}
	defer rows.Close()

	latest := map[string]core.Usage{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return core.Usage{}, err
		}
		var ev core.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			continue
		}
		// The event Data is the message JSON. Extract usage if present.
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			continue
		}
		var msg struct {
			ID    string      `json:"id"`
			Usage *core.Usage `json:"usage"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil || msg.Usage == nil {
			continue
		}
		// Rows arrive in seq order, so a later update of the same message
		// overwrites the earlier bill instead of adding to it.
		latest[msg.ID] = *msg.Usage
	}
	if err := rows.Err(); err != nil {
		return core.Usage{}, err
	}
	var total core.Usage
	for _, u := range latest {
		total.Input += u.Input
		total.Output += u.Output
		total.CacheRead += u.CacheRead
		total.CacheWrite += u.CacheWrite
		total.Cost += u.Cost
	}
	return total, nil
}

// SessionNamesPath reports whether one session's own record — the stored JSON of any of
// its messages, on either side of a tool call — contains the given text.
//
// /api/fs asks this instead of trusting a path the browser types, and the difference is
// the whole boundary: the file a person is clicking is a file this conversation named,
// and one nowhere in it is not. The search is byte-for-byte over the stored rows rather
// than a parse of every message, because a long session is thousands of rows and a click
// should not cost decoding all of them.
//
// Both the plain text and its JSON-escaped form are looked for: the record is JSON, so a
// path holding a quote or a backslash is stored with those escaped, and knowing only the
// plain form would refuse a file the transcript really does name.
func (s *SQLite) SessionNamesPath(ctx context.Context, sessionID, needle string) (bool, error) {
	if sessionID == "" || needle == "" {
		return false, nil
	}
	escaped := needle
	if b, err := json.Marshal(needle); err == nil && len(b) > 1 {
		escaped = string(b[1 : len(b)-1])
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM messages WHERE session_id=? AND (instr(data, ?)>0 OR instr(data, ?)>0) LIMIT 1`,
		sessionID, needle, escaped).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// SaveApproval stores a durable allow rule.
func (s *SQLite) SaveApproval(ctx context.Context, a core.Approval) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO approvals(id, project_id, action, resource, created_by, created_at)
		 VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
		 action=excluded.action, resource=excluded.resource`,
		a.ID, a.ProjectID, a.Action, a.Resource, a.CreatedBy, a.CreatedAt.UnixNano())
	return err
}

// ListApprovals returns approvals for a project.
func (s *SQLite) ListApprovals(ctx context.Context, projectID string) ([]core.Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, project_id, action, resource, created_by, created_at
		 FROM approvals WHERE project_id=? ORDER BY created_at ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Approval
	for rows.Next() {
		var a core.Approval
		var nano int64
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.Action, &a.Resource, &a.CreatedBy, &nano); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(0, nano).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteApproval removes one approval.
func (s *SQLite) DeleteApproval(ctx context.Context, aid string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM approvals WHERE id=?`, aid)
	return err
}

// SaveTask inserts or updates one todo item.
func (s *SQLite) SaveTask(ctx context.Context, t core.Task) error {
	if t.ID == "" || t.SessionID == "" {
		return errors.New("store: task needs an id and a session")
	}
	blocked := "[]"
	if len(t.BlockedBy) > 0 {
		b, err := json.Marshal(t.BlockedBy)
		if err != nil {
			return fmt.Errorf("store: encoding blockedBy: %w", err)
		}
		blocked = string(b)
	}
	// An insert takes the next free position here: two creates in one parallel tool
	// batch read the same list snapshot, so a position the caller computed would
	// land on the same number twice. An update keeps the position its row already
	// has, which also means no caller can silently reorder the list.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO tasks(id, session_id, subject, description, status, position, blocked_by, created_at, updated_at)
		 SELECT ?,?,?,?,?,(SELECT COALESCE(MAX(position),0)+1 FROM tasks WHERE session_id=?),?,?,?
		 ON CONFLICT(id) DO UPDATE SET
		 subject=excluded.subject, description=excluded.description,
		 status=excluded.status, blocked_by=excluded.blocked_by, updated_at=excluded.updated_at`,
		t.ID, t.SessionID, t.Subject, t.Description, t.Status, t.SessionID,
		string(blocked), t.CreatedAt.UnixNano(), t.UpdatedAt.UnixNano())
	return err
}

// DeleteTask removes one todo item. It is scoped by session so an id from another
// session's list cannot be deleted by a call that only knows the id.
func (s *SQLite) DeleteTask(ctx context.Context, sessionID, taskID string) error {
	if taskID == "" || sessionID == "" {
		return errors.New("store: deleting a task needs an id and a session")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM tasks WHERE id=? AND session_id=?`, taskID, sessionID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("store: no task %s in session %s", taskID, sessionID)
	}
	return nil
}

// ListTasks returns a session's todo items in list order.
func (s *SQLite) ListTasks(ctx context.Context, sessionID string) ([]core.Task, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, subject, description, status, position, blocked_by, created_at, updated_at
		 FROM tasks WHERE session_id=? ORDER BY position ASC, created_at ASC, id ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Task
	for rows.Next() {
		var t core.Task
		var created, updated int64
		var blocked string
		if err := rows.Scan(&t.ID, &t.SessionID, &t.Subject, &t.Description, &t.Status, &t.Position, &blocked, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(blocked), &t.BlockedBy); err != nil {
			return nil, fmt.Errorf("store: decoding blockedBy for task %s: %w", t.ID, err)
		}
		t.CreatedAt = time.Unix(0, created).UTC()
		t.UpdatedAt = time.Unix(0, updated).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// Close closes the database.
func (s *SQLite) Close() error { return s.db.Close() }

// VacuumInto writes a consistent copy of the whole database to dest, and refuses to
// touch a file that is already there.
//
// This is the only backup shape a live WAL database has. The files beside it are not
// the database in any state a reader could use: `-wal` holds committed transactions
// that have not been written back, and a plain copy of a file whose writer is still
// running gives a person a `.db` that opens, answers a query, and is silently behind
// — or torn, which is worse, because it does not open at all. SQLite's own answer is
// to ask the connection for a snapshot, which is what VACUUM INTO is: one statement,
// one consistent image, no `-wal` beside it.
//
// The destination is a parameter rather than text inside the statement because it is a
// path somebody typed, and the refusal above is SQLite's own rule moved one layer out
// so that the message names the file instead of the C library that noticed.
func (s *SQLite) VacuumInto(ctx context.Context, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("backup: %s already exists, and a backup is never written over one — name a new file", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup: checking %s: %w", dest, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("backup: creating %s: %w", filepath.Dir(dest), err)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("backup: writing %s: %w", dest, err)
	}
	return nil
}

// CompactStats reports what one in-place VACUUM did to the database file.
// Before and After are page_count × page_size — the size SQLite itself sees —
// so Freed is the space the rebuild handed back, not the WAL's transient
// bytes (that file is truncated at the end and holds no database of its own).
type CompactStats struct {
	Before int64 `json:"before"`
	After  int64 `json:"after"`
	Freed  int64 `json:"freed"`
}

// Compact runs an in-place VACUUM so the database file itself shrinks. Unlike
// VacuumInto it rewrites the live database, so it must hold a dedicated
// connection: a pooled Exec could land on a connection with a lingering
// statement and SQLite refuses VACUUM inside a transaction. The HTTP layer
// checks that no turn is open before calling this; VACUUM takes an exclusive
// lock and would otherwise stall every reader for the duration.
func (s *SQLite) Compact(ctx context.Context) (CompactStats, error) {
	var stats CompactStats
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return stats, fmt.Errorf("compact: taking a connection: %w", err)
	}
	defer conn.Close()
	// A size that cannot be read is not a reason to refuse the cleanup: count
	// from zero instead, and the caller simply reports no freed bytes.
	stats.Before, _ = databaseBytes(ctx, conn)
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return stats, fmt.Errorf("compact: VACUUM: %w", err)
	}
	// VACUUM in WAL mode writes the rebuilt database into the -wal file; the main
	// file keeps its old size until a checkpoint copies the pages back. TRUNCATE
	// both checkpoints and truncates the WAL, which is what actually makes the
	// main file shrink on disk.
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return stats, fmt.Errorf("compact: wal_checkpoint: %w", err)
	}
	stats.After, _ = databaseBytes(ctx, conn)
	if stats.Before > stats.After {
		stats.Freed = stats.Before - stats.After
	}
	return stats, nil
}

// databaseBytes is page_count × page_size on one connection: the database the
// connection is looking at, whether or not the file on disk has caught up.
func databaseBytes(ctx context.Context, conn *sql.Conn) (int64, error) {
	var pages, size int64
	if err := conn.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil {
		return 0, err
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&size); err != nil {
		return 0, err
	}
	return pages * size, nil
}

const jobColumns = `id, cron, prompt, session_id, mode, agent, model, project_id, user_id, workdir, enabled,
	next_run, last_run, last_result, lease_owner, lease_until, catch_up, max_missed, created_at`

func scanJob(row interface{ Scan(...any) error }) (core.Job, error) {
	var (
		j                core.Job
		enabled          int
		next, last, leas int64
		maxMissed        int
		created          int64
	)
	err := row.Scan(&j.ID, &j.Cron, &j.Prompt, &j.SessionID, &j.Mode, &j.Agent, &j.Model, &j.ProjectID, &j.UserID,
		&j.Workdir, &enabled, &next, &last, &j.LastResult, &j.LeaseOwner, &leas,
		&j.CatchUp, &maxMissed, &created)
	j.Enabled = enabled != 0
	j.NextRun = unixSec(next)
	j.LastRun = unixSec(last)
	j.LeaseUntil = unixSec(leas)
	j.MaxMissed = maxMissed
	j.CreatedAt = time.Unix(created, 0).UTC()
	return j, err
}

// unixSec turns a stored second back into a time; 0 means "never", which has to
// stay the zero value rather than becoming 1970.
func unixSec(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

func secOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// SaveJob inserts or updates a scheduled prompt by ID.
func (s *SQLite) SaveJob(ctx context.Context, j core.Job) error {
	if j.ID == "" {
		return errors.New("store: job needs an id")
	}
	if strings.TrimSpace(j.Cron) == "" || strings.TrimSpace(j.Prompt) == "" {
		return errors.New("store: job needs a cron and a prompt")
	}
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO jobs(`+jobColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		 cron=excluded.cron, prompt=excluded.prompt, session_id=excluded.session_id,
		 mode=excluded.mode, agent=excluded.agent, model=excluded.model,
		 project_id=excluded.project_id, user_id=excluded.user_id,
		 workdir=excluded.workdir, enabled=excluded.enabled, next_run=excluded.next_run,
		 last_run=excluded.last_run, last_result=excluded.last_result,
		 lease_owner=excluded.lease_owner, lease_until=excluded.lease_until,
		 catch_up=excluded.catch_up, max_missed=excluded.max_missed`,
		j.ID, j.Cron, j.Prompt, j.SessionID, j.Mode, j.Agent, j.Model, j.ProjectID, j.UserID, j.Workdir,
		enabled, secOf(j.NextRun), secOf(j.LastRun), j.LastResult, j.LeaseOwner,
		secOf(j.LeaseUntil), j.CatchUp, j.MaxMissed, secOf(j.CreatedAt))
	return err
}

// FinishJob writes what a firing produced onto the stored row. It is an UPDATE,
// not the whole-job upsert SaveJob performs, and it never touches cron, prompt,
// enabled or the catch-up policy: a job the user switched off, edited or deleted
// while a prompt was still working keeps that edit instead of being overwritten by
// the copy the scheduler claimed before the run. Rows that are gone are left gone,
// and an update that matched nothing is not an error.
//
// next_run and the disable flag are guarded by the cron the outcome was computed
// from: if the schedule was edited mid-run, that edit's own next_run stands.
func (s *SQLite) FinishJob(ctx context.Context, o core.JobOutcome) error {
	var hasLast, hasNext int64
	var lastRun, nextRun int64
	if o.LastRun != nil {
		hasLast, lastRun = 1, o.LastRun.Unix()
	}
	if o.NextRun != nil {
		hasNext, nextRun = 1, o.NextRun.Unix()
	}
	disable := int64(0)
	if o.Disable {
		disable = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET
		 last_run=CASE WHEN ? THEN ? ELSE last_run END,
		 last_result=?,
		 session_id=CASE WHEN ?<>'' THEN ? ELSE session_id END,
		 next_run=CASE WHEN ? AND cron=? THEN ? ELSE next_run END,
		 enabled=CASE WHEN ? AND cron=? THEN 0 ELSE enabled END,
		 lease_owner='', lease_until=0
		 WHERE id=?`,
		hasLast, lastRun,
		o.LastResult,
		o.SessionID, o.SessionID,
		hasNext, o.Cron, nextRun,
		disable, o.Cron,
		o.ID,
	)
	return err
}

// ListJobs returns the scheduled prompts, most soon to fire first. An empty
// projectID lists every tenant's jobs; a scheduled run is a write on someone's
// behalf, so a client that names a project only ever sees its own.
func (s *SQLite) ListJobs(ctx context.Context, projectID string) ([]core.Job, error) {
	query := `SELECT ` + jobColumns + ` FROM jobs`
	args := []any{}
	if projectID != "" {
		query += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	query += ` ORDER BY next_run ASC, created_at ASC, id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// GetJob reads one scheduled prompt. ErrNotFound means the id is not scheduled.
func (s *SQLite) GetJob(ctx context.Context, id string) (core.Job, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id)
	j, err := scanJob(row)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return core.Job{}, ErrNotFound
	case err != nil:
		return core.Job{}, err
	}
	return j, nil
}

// DeleteJob takes a scheduled prompt out.
func (s *SQLite) DeleteJob(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id=?`, id)
	return err
}

// ClaimJobs atomically takes the jobs that are due, giving each a lease so a
// second runner cannot pick the same one up. A job whose lease has not expired yet
// is left for whoever holds it: a long prompt should not be run twice because the
// scheduler ticked again while the first firing was still going.
func (s *SQLite) ClaimJobs(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]core.Job, error) {
	if limit <= 0 {
		return nil, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	at := now.Unix()
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM jobs
		 WHERE enabled=1 AND next_run<=? AND (lease_until=0 OR lease_until<=?)
		 ORDER BY next_run ASC LIMIT ?`, at, at, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	out := make([]core.Job, 0, len(ids))
	for _, id := range ids {
		res, err := tx.ExecContext(ctx,
			`UPDATE jobs SET lease_owner=?, lease_until=?
			 WHERE id=? AND enabled=1 AND next_run<=? AND (lease_until=0 OR lease_until<=?)`,
			owner, now.Add(lease).Unix(), id, at, at)
		if err != nil {
			return nil, err
		}
		// Someone else got there first: the guarded update is what makes this a
		// claim rather than a read, on a store where two processes share the file.
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			continue
		}
		j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// ReleaseJob hands back one job's claim — clearing only the lease columns and
// leaving next_run alone — but only while owner still holds it. The owner guard
// means a shutdown release cannot clobber a fresh claim a different runner took
// in the meantime. An interrupted run returns its lease this way so the schedule
// is live again at once rather than frozen until the lease would have expired.
func (s *SQLite) ReleaseJob(ctx context.Context, id, owner string) error {
	if owner == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET lease_owner='', lease_until=0 WHERE id=? AND lease_owner=?`, id, owner)
	return err
}

const triggerColumns = `id, source, thread, text, meta, dedup, session_id, status, reason, created_at`

// SaveTrigger inserts or updates one event record by ID. The router writes the
// row at intake and again at the outcome, so the mutable columns — status,
// reason, session_id — are what an upsert replaces; the event itself never
// changes once received.
func (s *SQLite) SaveTrigger(ctx context.Context, t core.Trigger) error {
	if t.ID == "" || t.Source == "" {
		return errors.New("store: trigger needs an id and a source")
	}
	meta := ""
	if len(t.Meta) > 0 {
		b, err := json.Marshal(t.Meta)
		if err != nil {
			return fmt.Errorf("store: encoding trigger meta: %w", err)
		}
		meta = string(b)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO triggers(`+triggerColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		 session_id=excluded.session_id, status=excluded.status, reason=excluded.reason`,
		t.ID, t.Source, t.Thread, t.Text, meta, t.Dedup, t.SessionID, t.Status, t.Reason, secOf(t.CreatedAt))
	return err
}

// InsertTriggerIfAbsent writes a new event only if no earlier posting of the same
// one is already recorded, and reports which of the two happened together with the
// row that stands.
//
// The dedup key is a promise from the sender that two postings are one event, and a
// promise is only worth what the storage makes of it: two webhook retries arriving
// at the same instant would otherwise both find nothing there and both open a
// session. So the insert and the partial unique index over (source, dedup) are the
// mechanism, and the read that follows a refused insert is the answer — the winner's
// row, as it was recorded, which is exactly what the loser's caller wants back.
//
// An empty dedup takes the ordinary path, because there is nothing to conflict with:
// that is what every source that never names its events gets, and what every row
// written before the column existed keeps getting.
func (s *SQLite) InsertTriggerIfAbsent(ctx context.Context, t core.Trigger) (core.Trigger, bool, error) {
	if t.ID == "" || t.Source == "" {
		return t, false, errors.New("store: trigger needs an id and a source")
	}
	if t.Dedup == "" {
		if err := s.SaveTrigger(ctx, t); err != nil {
			return t, false, err
		}
		return t, false, nil
	}
	meta := ""
	if len(t.Meta) > 0 {
		b, err := json.Marshal(t.Meta)
		if err != nil {
			return t, false, fmt.Errorf("store: encoding trigger meta: %w", err)
		}
		meta = string(b)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO triggers(`+triggerColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT DO NOTHING`,
		t.ID, t.Source, t.Thread, t.Text, meta, t.Dedup, t.SessionID, t.Status, t.Reason, secOf(t.CreatedAt))
	if err != nil {
		return t, false, err
	}
	ins, err := res.RowsAffected()
	if err != nil {
		return t, false, err
	}
	if ins > 0 {
		return t, false, nil
	}
	// Nothing was written: either this exact row is already there or another posting
	// with the same (source, dedup) is. The second is the interesting one, and the
	// first is answered by the same query, since a row's own id matches its own key.
	row := s.db.QueryRowContext(ctx,
		`SELECT `+triggerColumns+` FROM triggers WHERE source=? AND (dedup=? OR id=?)
		 ORDER BY created_at DESC, id DESC LIMIT 1`, t.Source, t.Dedup, t.ID)
	existing, err := scanTrigger(row)
	if errors.Is(err, sql.ErrNoRows) {
		// The insert refused itself for a reason this query cannot see — the row was
		// deleted in between, most likely. Saying so is better than answering with an
		// event nobody recorded.
		return t, false, fmt.Errorf("store: trigger %s was refused as a duplicate of %s/%q, which is no longer there",
			t.ID, t.Source, t.Dedup)
	}
	if err != nil {
		return t, false, err
	}
	return existing, true, nil
}

func scanTrigger(row interface{ Scan(...any) error }) (core.Trigger, error) {
	var (
		t       core.Trigger
		meta    string
		created int64
	)
	err := row.Scan(&t.ID, &t.Source, &t.Thread, &t.Text, &meta, &t.Dedup, &t.SessionID, &t.Status, &t.Reason, &created)
	if meta != "" {
		if err := json.Unmarshal([]byte(meta), &t.Meta); err != nil {
			return t, fmt.Errorf("store: decoding trigger meta for %s: %w", t.ID, err)
		}
	}
	t.CreatedAt = time.Unix(created, 0).UTC()
	return t, err
}

// ListTriggers returns the newest events first. An empty source lists every
// source's: the console wants one feed, a filtering client wants one lane.
func (s *SQLite) ListTriggers(ctx context.Context, source string, limit int) ([]core.Trigger, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	query := `SELECT ` + triggerColumns + ` FROM triggers`
	args := []any{}
	if source != "" {
		query += ` WHERE source=?`
		args = append(args, source)
	}
	// created_at holds whole seconds, so the id is the tie-break inside one second:
	// id.New embeds a millisecond timestamp, which makes it sortable on its own.
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Trigger
	for rows.Next() {
		t, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LatestTriggerSession is the sticky route: the session the last acted event for
// this exact source+thread was delivered to. "acted" only — an ignored or failed
// event delivered nothing, and treating its empty destination as a real session
// would route work into nowhere. No match is an empty string with no error: the
// first event on a thread is the normal case, not a missing row.
func (s *SQLite) LatestTriggerSession(ctx context.Context, source, thread string) (string, error) {
	var sid string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_id FROM triggers
		 WHERE source=? AND thread=? AND status='acted' AND session_id<>''
		 ORDER BY created_at DESC, id DESC LIMIT 1`, source, thread).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sid, nil
}
