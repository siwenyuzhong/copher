// Package store persists sessions, messages, events and approvals.
package store

import (
	"context"
	"errors"
	"time"

	"copher/internal/core"
	"copher/internal/memory"
	"copher/internal/workflow"
)

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("not found")

// Store is the persistence contract. The SQLite implementation is used by the
// server; tests may use the same implementation against a temporary database.
type Store interface {
	CreateSession(ctx context.Context, s core.Session) error
	SaveSession(ctx context.Context, s core.Session) error
	GetSession(ctx context.Context, id string) (core.Session, error)
	ListSessions(ctx context.Context, projectID string, limit int, cursor string) ([]core.Session, string, error)
	// ListSessionsUser is the account-scoped variant: one account's rows plus the
	// ownerless ones from before isolation. An empty userID behaves as ListSessions.
	ListSessionsUser(ctx context.Context, projectID, userID string, limit int, cursor string) ([]core.Session, string, error)
	// ListChildSessions names the sessions delegated by one parent. They are kept
	// out of ListSessions on purpose (see the comment there), so this is the way
	// to reach them from the record rather than only from the live registry,
	// which forgets a child the moment it is evicted.
	ListChildSessions(ctx context.Context, parentID string) ([]core.Session, error)
	// ListOpenSessions names every session whose record still says a turn is open.
	// A process that died mid-turn leaves its sessions in that state and nothing
	// ever comes back to close them, so a restart reads this list to find the
	// turns it owes a reconciliation. See Manager.ReapZombies.
	ListOpenSessions(ctx context.Context, limit int) ([]core.Session, error)
	DeleteSession(ctx context.Context, id string) error

	// The cross-process claim on a session's turn. The CLI and the desktop
	// sidecar share the database but not their actors; the claim plus its
	// heartbeat is how a loader tells a turn running elsewhere from one whose
	// process died. See internal/session/own.go.
	SessionOwner(ctx context.Context, id string) (pid int, heartbeat time.Time, err error)
	SaveSessionOwner(ctx context.Context, id string, pid int, heartbeat time.Time) error
	ReleaseSessionOwner(ctx context.Context, id string, pid int) error

	// SetSessionView marks one session pinned or archived for the web sidebar, and
	// ListSessionViews reads the marks for a project. These live beside the sessions
	// table rather than inside a session's own json: see internal/store/views.go.
	SetSessionView(ctx context.Context, sessionID string, pinned, archived *bool) (SessionView, error)
	ListSessionViews(ctx context.Context, projectID string) ([]SessionView, error)

	GetUserByName(ctx context.Context, username string) (User, error)
	GetUserByID(ctx context.Context, id string) (User, error)
	CreateUser(ctx context.Context, u User) error
	UpdateUserAvatar(ctx context.Context, id, avatar string) (User, error)
	UpdateUserNickname(ctx context.Context, id, nickname string) (User, error)
	UpdateUserPassword(ctx context.Context, id, passwordHash string) error
	CreateUserSession(ctx context.Context, sess UserSession) error
	UserForSession(ctx context.Context, token string) (User, UserSession, error)
	UpdateUserSessionPassword(ctx context.Context, token, password string) error
	DeleteUserSession(ctx context.Context, token string) error
	PruneUserSessions(ctx context.Context) error

	// AppendEvent durably writes an event and applies its projection. The event
	// Seq must be unique per session.
	AppendEvent(ctx context.Context, sessionID string, ev core.Event) error
	Events(ctx context.Context, sessionID string, after uint64, limit int) ([]core.Event, error)
	// InboxEvents reads only the queue bookkeeping of one session, in the order it
	// was written. A restart replays it to find the prompts that were queued and
	// never started, and the transcript of a long session holds thousands of events
	// nobody wants to read for that answer — so this is one narrow query rather
	// than a page through Events.
	InboxEvents(ctx context.Context, sessionID string) ([]core.Event, error)
	LastSeq(ctx context.Context, sessionID string) (uint64, error)
	Messages(ctx context.Context, sessionID string) ([]core.Message, error)
	// TodayUsage sums the token usage of every message updated today (local
	// midnight to now). It reads the events table because that is where the
	// timestamp lives; the message JSON is the payload. An empty projectID
	// means every tenant.
	TodayUsage(ctx context.Context, projectID string) (core.Usage, error)
	// SessionNamesPath reports whether a session's own record contains the given text.
	// The file preview routes ask it as the boundary for a path outside the project: a
	// file this conversation named is one the person reading it may open, and a file
	// nowhere in it is not — which is the difference between a viewer and an arbitrary
	// read of this machine.
	SessionNamesPath(ctx context.Context, sessionID, text string) (bool, error)

	SaveApproval(ctx context.Context, a core.Approval) error
	ListApprovals(ctx context.Context, projectID string) ([]core.Approval, error)
	DeleteApproval(ctx context.Context, id string) error

	// The audit trail of permission decisions. ListAudit's empty projectID means
	// every tenant, and DeleteAuditBefore exists because a retention policy belongs
	// to whoever needs the trail, not to the store.
	// Retention. PruneEvents keeps the newest keep durable events per session
	// (non-positive keeps everything); PruneSessions deletes conversations idle
	// before cutoff, skipping any that is mid-turn.
	PruneEvents(ctx context.Context, keep int) (int, error)
	PruneSessions(ctx context.Context, cutoff time.Time, projectID string) (int, error)
	// Compact rebuilds the database in place, returning free pages to the file
	// system so the file actually shrinks. DELETE alone only marks pages free for
	// reuse; with auto_vacuum off the file never gets smaller without this. VACUUM
	// needs an exclusive lock and roughly one database-size of temporary space, so
	// callers must run it only when no turn is open. The returned stats say how
	// many bytes the rebuild gave back.
	Compact(ctx context.Context) (CompactStats, error)

	SaveAudit(ctx context.Context, a core.Audit) error
	// SetAuditOutcome attaches what a command returned to the row its decision was
	// written on. The row is keyed by the tool call id because the decision exists
	// before the work and its result only after.
	SetAuditOutcome(ctx context.Context, sessionID, callID string, o core.AuditOutcome) error
	ListAudit(ctx context.Context, projectID string, limit int) ([]core.Audit, error)
	// ListAuditHost is the trail of the machines rather than of this one: a named
	// host is that server's history, an empty one is every server's.
	ListAuditHost(ctx context.Context, projectID, host string, limit int) ([]core.Audit, error)
	// ListSnapshots reads the writes that left a copy of what they changed, and
	// SnapshotByHash finds the one decision a given copy belongs to. Together they are
	// the difference between a trail that records a bad write and a way back.
	ListSnapshots(ctx context.Context, projectID, host string, limit int) ([]core.Audit, error)
	SnapshotByHash(ctx context.Context, hash string) (core.Audit, error)
	DeleteAuditBefore(ctx context.Context, projectID string, before time.Time) (int, error)

	// The session todo list. SaveTask inserts or updates by ID, so a tool that
	// revises a step does not have to know whether it already exists.
	SaveTask(ctx context.Context, t core.Task) error
	ListTasks(ctx context.Context, sessionID string) ([]core.Task, error)

	// Durable notes that outlive a session. ListMemories' includeGlobal adds the
	// notes that follow the person rather than the repository, and limit <= 0 means
	// every note. MemoryByText is the dedup check an add makes before inserting.
	SaveMemory(ctx context.Context, m memory.Memory) error
	ListMemories(ctx context.Context, projectID string, includeGlobal bool, limit int) ([]memory.Memory, error)
	MemoryByText(ctx context.Context, projectID, scope, text string) (memory.Memory, bool, error)
	DeleteMemory(ctx context.Context, id string) error

	// Named recipes and their run history. A definition is upserted by id; a run is
	// an append-only record that outlives the definition it named.
	SaveWorkflow(ctx context.Context, def workflow.Definition) error
	GetWorkflow(ctx context.Context, id string) (workflow.Definition, error)
	ListWorkflows(ctx context.Context, projectID string) ([]workflow.Definition, error)
	DeleteWorkflow(ctx context.Context, id string) error
	SaveWorkflowRun(ctx context.Context, run workflow.Run) error
	ListWorkflowRuns(ctx context.Context, projectID, workflowID string, limit int) ([]workflow.Run, error)
	GetWorkflowRun(ctx context.Context, id string) (workflow.Run, error)

	// The scheduled prompts. An empty projectID in ListJobs means every tenant:
	// the scheduler needs that, a client browsing the API does not.
	SaveJob(ctx context.Context, j core.Job) error
	ListJobs(ctx context.Context, projectID string) ([]core.Job, error)
	GetJob(ctx context.Context, id string) (core.Job, error)
	DeleteJob(ctx context.Context, id string) error
	// ClaimJobs takes the due jobs and leases them to owner for lease, so two
	// runners cannot fire the same job twice.
	ClaimJobs(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]core.Job, error)
	// ReleaseJob clears a job's lease back to nothing — and only while owner
	// holds it — leaving next_run intact, so the schedule stays live for whoever
	// runs it next. Shutdown and the dead-process sweep hand claims back this way.
	ReleaseJob(ctx context.Context, id, owner string) error

	// External events and what became of them. SaveTrigger inserts or updates by
	// ID so a record travels received → acted/ignored/error without a second row.
	// InsertTriggerIfAbsent is the intake's first write and keeps one sender's dedup
	// key to one row even when two postings arrive together, answering with the row
	// that stands and whether it was already there. ListTriggers' empty source lists
	// every source. LatestTriggerSession answers
	// the sticky-routing question — the session the last acted event for this
	// source+thread was delivered to — and returns "" rather than an error when
	// there is none, because "no conversation yet" is the normal first answer.
	SaveTrigger(ctx context.Context, t core.Trigger) error
	InsertTriggerIfAbsent(ctx context.Context, t core.Trigger) (core.Trigger, bool, error)
	ListTriggers(ctx context.Context, source string, limit int) ([]core.Trigger, error)
	LatestTriggerSession(ctx context.Context, source, thread string) (string, error)

	// The sentry trail: what the bot did while nobody was watching. Append-only,
	// because the row is the record and it has to outlive the session it names.
	// SentrySessionRound reads back the nudges already spent on one session, which
	// is how a bot that keeps finding the same list stays bounded across restarts.
	SaveSentryEvent(ctx context.Context, e core.SentryEvent) error
	ListSentryEvents(ctx context.Context, projectID, userID string, limit int) ([]core.SentryEvent, error)
	DeleteSentryEvent(ctx context.Context, projectID, id string) error
	SentrySessionRound(ctx context.Context, sessionID string) (int, time.Time, error)

	// Hidden Git commits: a log entry the person dismissed from the Git page.
	// The repository stays untouched; this only remembers which hashes not to show.
	HideVcsCommit(ctx context.Context, projectID, repoRoot, hash string) error
	ListHiddenVcsCommits(ctx context.Context, projectID, repoRoot string) (map[string]bool, error)
	UnhideVcsCommit(ctx context.Context, projectID, repoRoot, hash string) error

	// The undo journal. A group is one mutating batch's net effect on the files it
	// touched; head is the newest group still applied.
	RecordUndo(ctx context.Context, g UndoGroup, depth int) error
	UndoHead(ctx context.Context, sessionID string) (int64, error)
	SetUndoHead(ctx context.Context, sessionID string, head int64) error
	UndoTurns(ctx context.Context, sessionID string) ([]int64, error)
	UndoGroupAt(ctx context.Context, sessionID string, turn int64) (UndoGroup, error)
	UndoCount(ctx context.Context, sessionID string) (groups, files int, err error)

	Close() error
}
