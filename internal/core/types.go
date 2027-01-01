package core

import (
	"context"
	"time"
)

// Session lifecycle states.
const (
	StatusIdle    = "idle"
	StatusRunning = "running"
	StatusWaiting = "waiting"
	StatusError   = "error"
)

// Durable outcomes distinguish a stopped turn from a completed one after restart.
const (
	TurnOutcomeCompleted = "completed"
	TurnOutcomeFailed    = "failed"
	TurnOutcomeCancelled = "cancelled"
)

// Message roles.
const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleSystem     = "system"
	RoleTool       = "tool"
	RoleSynthetic  = "synthetic"
	RoleCompaction = "compaction"
)

// Part kinds.
const (
	PartText      = "text"
	PartReasoning = "reasoning"
	PartTool      = "tool"
	PartFile      = "file"
)

// Part / tool states.
//
// A tool call walks streaming → queued → running → done|error. The line between
// queued and running is the one a reader cannot guess from the outside: queued
// means the arguments are complete and the call is allowed, but its wave has not
// started — a shell waiting behind four file edits sits here for as long as those
// edits take, and calling that "running" both hides the queue and charges the
// waiting to the call's own duration.
const (
	StateStreaming = "streaming"
	StateQueued    = "queued"
	StateRunning   = "running"
	StateDone      = "done"
	StateError     = "error"
)

// Permission modes. A mode is orthogonal to the agent: the plan agent under the
// plan mode is still a plan agent, and the mode decides what the session may
// touch at all.
const (
	ModeDefault = "default"
	ModeAccept  = "acceptEdits"
	ModePlan    = "plan"
	ModeBypass  = "bypassPermissions"
	ModeFull    = "fullAccess"
)

// Modes lists every valid mode.
var Modes = []string{ModeDefault, ModeAccept, ModePlan, ModeBypass, ModeFull}

// ClipBytes cuts a string to n bytes without splitting a character. Every summary,
// title and trail line in this program is measured in bytes and every one of them is
// text a Chinese or emoji-bearing file can supply, so a plain s[:n] would routinely
// end the line in a broken rune — an argument trail reading "…é" is worse than the
// one-byte-shorter cut that keeps the character whole.
func ClipBytes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// ModeValid reports whether s names a permission mode. The empty string counts
// as default: sessions persisted before modes existed have no field at all.
func ModeValid(s string) bool {
	if s == "" || s == ModeDefault {
		return true
	}
	for _, m := range Modes {
		if m == s {
			return true
		}
	}
	return false
}

// Durable event types. Every event with one of these types is written to the
// store before being published, and the store applies a projection for
// session.updated / message.updated.
const (
	EvSessionCreated = "session.created"
	EvSessionUpdated = "session.updated"
	EvSessionDeleted = "session.deleted"
	EvMessageUpdated = "message.updated"
	// EvMessageDeleted removes a message from the materialized transcript and from
	// every client that has it. It is durable: a withdrawn message must not come
	// back on restart, and must not reach the model on the next turn.
	EvMessageDeleted      = "message.deleted"
	EvTurnStarted         = "turn.started"
	EvTurnFinished        = "turn.finished"
	EvTurnFailed          = "turn.failed"
	EvTurnUndone          = "turn.undone"
	EvTurnRedone          = "turn.redone"
	EvPermissionRequested = "permission.requested"
	EvPermissionReplied   = "permission.replied"
	EvFormCreated         = "form.created"
	EvFormReplied         = "form.replied"
	EvSessionIdle         = "session.idle"
	EvInboxEnqueued       = "inbox.enqueued"
	EvInboxSteered        = "inbox.steered"
	EvInboxInjected       = "inbox.injected"
	// EvInboxConsumed is the queue handing one prompt to a run. Without it a
	// restart could not tell a prompt still waiting from one that already ran,
	// and it would either lose the queue or run it out twice.
	EvInboxConsumed = "inbox.consumed"
	// EvSteerForced says a prompt handed to the running turn was adopted by force:
	// it went unread for limits.steerForceAfter, so the step that was ignoring it
	// was cut short. It is durable because it is the only record that a half
	// answer in the transcript is a person's interruption, not a stalled stream —
	// and a client that redraws later has to say the same sentence.
	EvSteerForced  = "steer.forced"
	EvPlanProposed = "plan.proposed"
	EvPlanAccepted = "plan.accepted"
	// EvPreviewOpened records that a finished turn left a browser open for the
	// user to inspect, and is waiting on the "验证完毕" button. It is durable so
	// a client reconnecting mid-wait sees the same preview prompt.
	EvPreviewOpened = "preview.opened"
	// EvPreviewClosed records that the user finished inspecting the result (or
	// the preview timed out / was interrupted) and the browser was closed.
	EvPreviewClosed       = "preview.closed"
	EvTaskUpdated         = "task.updated"
	EvCompactionStarted   = "compaction.started"
	EvCompactionCompleted = "compaction.completed"

	// Why a turn ended, carried in turn.finished's payload. The two that matter are
	// told apart by nothing else: a turn that stopped asking for tools and a turn that
	// was stripped of tools both end with a message.
	//
	// TurnReasonClean is the first one. TurnReasonConcluded prefixes the bound that
	// forced the second, so a driver of many turns can hand the next one a smaller ask
	// instead of the same one it just ran out of room on.
	//
	// TurnReasonFiltered is the third: the provider's own content filter refused to
	// deliver this reply. No ceiling ran out and a smaller ask would not help — what
	// the gateway withheld is the same text it withheld the first time.
	TurnReasonClean     = "clean"
	TurnReasonConcluded = "concluded"
	TurnReasonFiltered  = "filtered"

	// Ephemeral events (not persisted).
	EvPartDelta = "message.part.delta"
	EvToolDelta = "tool.delta"
	// EvSubagentDelta carries one child session's progress into the parent's event
	// stream. It is ephemeral on purpose: a subagent's every token would otherwise
	// land in the parent's log and the transcript would be rebuilt on each one.
	EvSubagentDelta = "subagent.delta"
	EvNotice        = "session.notice"
	// EvBackgroundUpdated reports a detached command or wait changing state. It is
	// ephemeral; the current snapshot is available from the session background route.
	EvBackgroundUpdated = "background.updated"
	EvResync            = "session.resync"
	EvPing              = "ping"
	// EvCompactionProgress reports how far the summarizer has gotten while a fold
	// is running. Ephemeral: a progress reading is only true the moment it is
	// taken, and replaying stale ones into a reconnecting client would draw a
	// bar for work that already finished.
	EvCompactionProgress = "compaction.progress"
)

// IsEphemeral reports whether an event type is published to the live bus only and
// never written to the event log. Such an event describes a moment — a delta, a
// notice, a progress reading — so it is meaningful at the instant it is emitted and
// must not be replayed to a client that subscribes later: replaying it claims the
// thing just happened, which to a UI means a second toast or a progress bar for work
// that already finished.
func IsEphemeral(typ string) bool {
	switch typ {
	case EvPartDelta, EvToolDelta, EvSubagentDelta, EvNotice, EvBackgroundUpdated,
		EvResync, EvPing, EvCompactionProgress:
		return true
	}
	return false
}

// SpawnOptions configures one subagent run.
type SpawnOptions struct {
	// RootCallID tags the streamed progress with the parent's tool call, so two
	// children running at once do not blur into one feed.
	RootCallID string
	// OnDelta receives the child's ephemeral events. Nil means nobody is watching.
	OnDelta func(SubagentDelta)
	// Attach carries pictures and documents into the child's first prompt.
	Attach []Attachment
	// Isolate gives the child a working tree of its own: a private copy of the
	// caller's tree as it stands, so two children writing at once cannot reach the
	// same bytes. What the child changed comes back as Patch, and its checkout is
	// gone by the time the call returns.
	Isolate bool
	// Mode overrides the permission mode the child inherits. Empty means the
	// parent's mode, which is the ordinary rule; a workflow step that names a mode
	// is the one caller that has a reason to differ.
	Mode string
	// Model names the model the child answers on, as "provider/model". Empty
	// means the model the caller is already on, which is the ordinary rule. It is
	// a capability the caller cannot assume: a task that has to look at a picture
	// has to be delegated to a model whose catalog entry says it receives them,
	// whichever model that conversation happens to be using.
	Model string
	// FreshLine detaches the child from the caller's subagent budget: it is a new
	// top-level line rather than one the caller's spent budget limits. Background
	// skills such as @watch-task use it: they watch work elsewhere on their own line
	// and must not inherit a depth budget the caller has already spent. The child is
	// still stamped one level below its caller, because the hard nesting ceiling
	// counts the real tree — a skill must not be able to descend forever by
	// re-spawning itself.
	FreshLine bool
	// SkillLine marks the child as the execution line of a background skill. Its
	// prompt carries the skill body, and any @id quoted there is documentation, not
	// a request to run that skill again.
	SkillLine bool
}

// SpawnResult is what a finished subagent hands back.
type SpawnResult struct {
	SessionID string
	Text      string
	// Trail is one line per tool the child called. The parent's model sees how an
	// answer was reached without the child's whole transcript being pasted in.
	Trail []string
	// Patch is what an isolated child changed, in the dialect the patch tool reads,
	// with the private tree already deleted. The parent applies it in its own turn:
	// that is the turn the user can undo, and the one that asks permission.
	Patch string
	// PatchNotes names what no patch can carry — a permission, a binary file — so an
	// omission is never how the parent finds out.
	PatchNotes []string
}

// SubagentTask is one entry of a fan-out.
type SubagentTask struct {
	Agent   string       `json:"agent"`
	Prompt  string       `json:"prompt"`
	Attach  []Attachment `json:"attach,omitempty"`
	Isolate bool         `json:"isolate,omitempty"`
	Model   string       `json:"model,omitempty"`
}

// SpawnOutcome is one task's result, error included: a fan-out that fails halfway
// still reports what it did get.
type SpawnOutcome struct {
	Task   SubagentTask `json:"task"`
	Result SpawnResult  `json:"result"`
	Err    string       `json:"error,omitempty"`
}

// SubagentDelta is one forwarded step of a child session's progress, tagged with
// the parent tool call that started it so several children at once stay separable.
type SubagentDelta struct {
	// RootCallID is the parent's tool call that spawned this child.
	RootCallID string `json:"rootCallID,omitempty"`
	SessionID  string `json:"sessionID"`
	Agent      string `json:"agent"`
	// Kind is "text" (a token), "tool" (a call's state change), "waiting" or
	// "resumed" (the child stopped for a person, and started again: the payload is
	// a waitNote naming what it asks for and which request to answer), "state" (the
	// child's own session status) or "subagent" (a grandchild's delta, forwarded
	// through unchanged so nesting reports all the way up).
	Kind    string `json:"kind"`
	PartID  string `json:"partID,omitempty"`
	Payload any    `json:"payload,omitempty"`
}

// Event is the unit carried by the session bus and, for durable events, by the
// event log.
type Event struct {
	Seq  uint64    `json:"seq"`
	Type string    `json:"type"`
	Time time.Time `json:"time"`
	Data any       `json:"data,omitempty"`
}

// Usage tracks token accounting for a session.
type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheRead  int     `json:"cacheRead"`
	CacheWrite int     `json:"cacheWrite"`
	Cost       float64 `json:"cost"`
	// ContextTokens is how much the single most recent request carried, i.e. how
	// full the model's window is right now. Unlike the fields above it is
	// overwritten rather than accumulated, so it drops back down when the
	// conversation is compacted.
	ContextTokens int `json:"contextTokens,omitempty"`
}

// Session is the durable session record.
type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectID"`
	// UserID is the account that opened the session. Empty means it predates user
	// isolation: those rows stay visible to every account, as they always were.
	UserID string `json:"userID,omitempty"`
	// GroupID changes history grouping without changing the ProjectID permission tenant.
	GroupID  string `json:"groupID,omitempty"`
	Location string `json:"location"`
	// SandboxRoot is the widest directory this session's tools may touch without
	// leaving the workspace: it bounds both the shell sandbox and the
	// external_directory permission. Empty means the project root, which is what every
	// session a person opens gets. A subagent working in a private copy of the
	// repository has that copy here instead, because a tree you can still write to from
	// the outside with an absolute path is not a copy of anything.
	SandboxRoot string `json:"sandboxRoot,omitempty"`
	ParentID    string `json:"parentID,omitempty"`
	// Depth counts the subagent chain above this session: 0 for a session the user
	// opened, 1 for a child, and so on. It is stored rather than walked because the
	// tool list needs it on every request, and walking would mean reading the store.
	Depth int `json:"depth,omitempty"`
	// SkillLine marks a session spawned to run a background skill's body. Its
	// prompt is machine text — the skill body often quotes its own @id in prose —
	// so a mention found there must not be read as a new request. Without this a
	// body quoting "@watch-task" makes the child spawn another watch line, which
	// spawns another, until the nesting ceiling refuses the last one: one person's
	// single command then arrives as a start notice, the depth-limit error and a
	// stack of notifications from every level in between.
	SkillLine bool   `json:"skillLine,omitempty"`
	Title     string `json:"title"`
	Agent     string `json:"agent"`
	Model     string `json:"model"`
	Mode      string `json:"mode,omitempty"`
	// PlanReturn is the agent an approved plan hands the work back to. Planning
	// usually swaps the persona, and the session that started on a custom agent
	// must come back to it rather than to the built-in default.
	PlanReturn string `json:"planReturn,omitempty"`
	// Quest is set on the one session a quest drives: the loop that keeps opening
	// turns until a judge made of code — not the model — says the spec is met.
	//
	// It lives here rather than in a table because the session record is stored as
	// a single JSON blob, so the loop's bookkeeping survives a restart and a process
	// that was never the one that started it, with no schema change. It also means
	// the quest's task ledger needs no new scope: the todo list is keyed by session,
	// and a quest keeps one session for the whole project.
	Quest  *QuestState `json:"quest,omitempty"`
	Status string      `json:"status"`
	// LastTurnOutcome lets restart reconciliation tell cancellation from completion.
	LastTurnOutcome string    `json:"lastTurnOutcome,omitempty"`
	Revision        int64     `json:"revision"`
	Usage           Usage     `json:"usage"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// QuestState is what the outer loop remembers about its own progress. Every field
// exists to answer a question that a person will ask after a long unattended run.
type QuestState struct {
	// Spec is the file the loop is working against, resolved at the time it started.
	Spec string `json:"spec"`
	// SpecHash pins the spec the acceptance commands were approved for. A changed
	// file is a different promise, so the judge compares this before running anything.
	SpecHash string `json:"specHash,omitempty"`
	// Round counts the turns this quest has opened, so a report can say how much of
	// the ceiling was used rather than only that it finished.
	Round int `json:"round,omitempty"`
	// LastSignature and Stalls are the progress detector: the loop stops when the
	// verdict repeats itself, because a round that changed nothing will be followed
	// by another one that changes nothing.
	LastSignature string    `json:"lastSignature,omitempty"`
	Stalls        int       `json:"stalls,omitempty"`
	StartedAt     time.Time `json:"startedAt,omitempty"`
	// Status is why the loop is in the state it is in: running, satisfied, stalled,
	// budget, cancelled. It is a person's first line, not the loop's control input.
	Status string `json:"status,omitempty"`
}

// ToolPart is the state of a single tool invocation.
type ToolPart struct {
	CallID   string         `json:"callID"`
	Name     string         `json:"name"`
	Input    map[string]any `json:"input,omitempty"`
	RawInput string         `json:"rawInput,omitempty"`
	Output   string         `json:"output,omitempty"`
	Error    string         `json:"error,omitempty"`
	State    string         `json:"state"`
	// Images are files this call produced that the model is meant to see rather than
	// read: a browser screenshot, a picture an MCP server returned. Tool output is a
	// string, and only a file part on a message reaches a provider as an image, so
	// without this field the pixels would stop at the transcript.
	Images []string `json:"images,omitempty"`
	// Terminal names the live session this call moved or looked at, so a turn that ran
	// something on a server carries the pointer to the page that shows it. The output
	// string says which machine and which command; this says which tab and which bytes,
	// which is what a reader needs to stop guessing when more than one is open.
	Terminal *TerminalRef `json:"terminal,omitempty"`
	// Subagents are the child sessions this call spawned. They live on the durable
	// message, not on the live feed, so a person can still open a child to read its
	// result after the app restarts — the feed itself is rebuilt only from stream
	// events and is empty on a cold load.
	Subagents []SubagentRef `json:"subagents,omitempty"`
	StartedAt time.Time     `json:"startedAt"`
	EndedAt   time.Time     `json:"endedAt,omitempty"`
}

// SubagentRef points at one child session a subagent call opened.
type SubagentRef struct {
	SessionID string `json:"sessionID"`
	Agent     string `json:"agent"`
	// ID is the background registry id (sa...); empty for a child that was
	// awaited in the same turn. It is the address for subagent op=wait, not a
	// session id, so it is kept separate from SessionID.
	ID string `json:"id,omitempty"`
}

// TerminalRef is a seek into a running program's own byte stream.
//
// It names a range rather than carrying the bytes: the ring behind a terminal holds the
// control sequences a renderer needs and a transcript does not, and a second copy of a
// server's screen would go out of date the moment the screen did. A client that wants to
// show the range reads it from the same stream the terminal page is fed.
//
// The scope is included because a terminal a person is being pointed at may belong to a
// different conversation from the one that wrote the line, which is exactly the case the
// ref exists to make visible.
type TerminalRef struct {
	TerminalID string `json:"terminalID"`
	Scope      string `json:"scope,omitempty"`
	// Host names the machine the session is a live shell on, empty for a program on this
	// one. It is the field a card is labelled with.
	Host string `json:"host,omitempty"`
	// State is the program's own: running, exited. A pointer at a screen nobody is
	// producing any more has to say so.
	State string `json:"state,omitempty"`
	// RemoteSession is the tmux session on the far machine, when the shell is held open
	// by one. A reader who has the name can attach from their own terminal, which is the
	// point of the whole arrangement.
	RemoteSession string    `json:"remoteSession,omitempty"`
	OffsetStart   int64     `json:"offsetStart"`
	OffsetEnd     int64     `json:"offsetEnd"`
	Columns       int       `json:"cols,omitempty"`
	Rows          int       `json:"rows,omitempty"`
	StartedAt     time.Time `json:"startedAt,omitempty"`
}

// Part is the smallest streamable unit of a message.
type Part struct {
	ID    string    `json:"id"`
	Type  string    `json:"type"`
	Text  string    `json:"text,omitempty"`
	State string    `json:"state,omitempty"`
	Tool  *ToolPart `json:"tool,omitempty"`
	Mime  string    `json:"mime,omitempty"`
	URL   string    `json:"url,omitempty"`
}

// Message groups parts produced by one participant.
type Message struct {
	ID          string    `json:"id"`
	SessionID   string    `json:"sessionID"`
	Role        string    `json:"role"`
	Agent       string    `json:"agent,omitempty"`
	Model       string    `json:"model,omitempty"`
	Parts       []*Part   `json:"parts"`
	Error       string    `json:"error,omitempty"`
	SummaryOf   int       `json:"summaryOf,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	CompletedAt time.Time `json:"completedAt,omitempty"`
	// Usage is what this one assistant step cost, so a transcript can show per-step
	// tokens and duration instead of only the session total. Nil on user messages
	// and on steps that never reached a provider.
	Usage *Usage `json:"usage,omitempty"`
}

// Clone returns a deep copy so callers can mutate without racing readers.
func (m *Message) Clone() *Message {
	if m == nil {
		return nil
	}
	cp := *m
	if m.Usage != nil {
		u := *m.Usage
		cp.Usage = &u
	}
	cp.Parts = make([]*Part, len(m.Parts))
	for i, p := range m.Parts {
		if p == nil {
			continue
		}
		pp := *p
		if p.Tool != nil {
			t := *p.Tool
			if t.Input != nil {
				t.Input = make(map[string]any, len(p.Tool.Input))
				for k, v := range p.Tool.Input {
					t.Input[k] = v
				}
			}
			pp.Tool = &t
		}
		cp.Parts[i] = &pp
	}
	return &cp
}

// Text returns the concatenated text parts of a message.
func (m *Message) Text() string {
	if m == nil {
		return ""
	}
	var b []byte
	for _, p := range m.Parts {
		if p != nil && p.Type == PartText {
			b = append(b, p.Text...)
		}
	}
	return string(b)
}

// Attachment is an input file or image attached to a prompt.
type Attachment struct {
	Type string `json:"type"` // file | image | text
	Path string `json:"path,omitempty"`
	Name string `json:"name,omitempty"`
	Mime string `json:"mime,omitempty"`
	Text string `json:"text,omitempty"`
	// Data holds the file's bytes as base64. It is how a picture reaches the agent
	// over a transport that has no other way to carry them, and it is read before
	// Text and Path, so an inline payload never loses to a stale path.
	Data string `json:"data,omitempty"`
}

// Prompt is user input submitted to a session.
type Prompt struct {
	ID          string       `json:"id,omitempty"`
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Delivery    string       `json:"delivery,omitempty"` // queue | steer
	// Context is background the turn needs but the person did not type: the
	// workgroup brief (workdir, who plays which role) is the one that exists
	// today. It is filed as a synthetic message rather than prepended to Text —
	// Text is the bubble the transcript shows, and a role table pasted in front
	// of "查看天气" reads as the person having typed a system prompt. Empty for
	// an ordinary prompt.
	Context string `json:"context,omitempty"`
	// Lang is the UI language the person is currently viewing (zh | en). It is
	// carried from the browser so the model's reasoning and answer follow the
	// interface language, not just the language of the prompt text.
	Lang string `json:"lang,omitempty"`
	// ArrivedAt is when a steer was handed to the running turn, which is what
	// makes limits.steerForceAfter measurable: the wait a person experiences
	// starts at their keystroke, not at the step that finally reads it. A prompt
	// that is not steering has no arrival, and an old one has none either — a
	// client that reloads mid-turn sees the countdown start over.
	ArrivedAt time.Time `json:"arrivedAt,omitempty"`
}

// Decision is the result of a permission check.
type Decision string

const (
	DecisionOnce   Decision = "once"
	DecisionAlways Decision = "always"
	DecisionReject Decision = "reject"
)

// PermissionRequest is a pending approval shown to clients.
type PermissionRequest struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionID"`
	Action    string    `json:"action"`
	Resources []string  `json:"resources"`
	Title     string    `json:"title,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Approval is a durable, project-scoped allow rule.
type Approval struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectID"`
	Action    string    `json:"action"`
	Resource  string    `json:"resource"`
	CreatedBy string    `json:"createdBy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Audit is one recorded permission decision. The rows that matter are the ones a
// human or a policy had to weigh: a plain allow is the expected path and is not kept.
type Audit struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectID"`
	SessionID string `json:"sessionID"`
	Action    string `json:"action"`
	Resource  string `json:"resource,omitempty"`
	// Host names the machine a remote command ran on, empty for one that ran here.
	// It is its own column rather than something read out of the resource because
	// the question an operator asks is "what has been done to prod-web", and a
	// prefix inside a joined string is not a field.
	Host     string `json:"host,omitempty"`
	Decision string `json:"decision"`
	// Origin says who decided: "policy" for a rule that answered without asking, and
	// "client" for an answer that came from a UI — or from the configured
	// non-interactive policy standing in for one.
	Origin string `json:"origin"`
	// Agent and Model name the persona and the machine that asked, because a trail
	// that says "prod-web was restarted" is a different fact depending on whether it
	// was a person at a terminal or a model one of its own subagents delegated to.
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
	// CallID is the tool call this decision belongs to. It is what lets the outcome
	// — which only exists after the work — be written onto this same row.
	CallID    string    `json:"callID,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// ExitCode is the status the command reported, filled in after the row was
	// written. It is nil while nothing has come back, which is also what a row for a
	// denied action keeps forever: nothing ran. It is a pointer rather than a -1
	// because a command stopped by a signal really does report a negative status, and
	// one value meaning both "unknown" and "killed" is a trail that has to be read
	// with a legend.
	ExitCode *int `json:"exitCode,omitempty"`
	// TerminalID and the offsets name the bytes the action moved on a live session's
	// raw stream. They are a pointer into the evidence rather than a copy of it: the
	// ring holds the control sequences a person watching needs and a model does not,
	// and a trail row that duplicated them would be a second copy nobody keeps in
	// step. An empty TerminalID says the action was a one-shot command with no
	// session of its own.
	TerminalID  string `json:"terminalID,omitempty"`
	OffsetStart int64  `json:"offsetStart,omitempty"`
	OffsetEnd   int64  `json:"offsetEnd,omitempty"`
	// HostLog is where, on the machine that was operated, that machine wrote its own
	// account of the same command. It is a path rather than a copy: the local row says
	// what this program believes happened, and the file on the server says what the
	// server was asked to do. Empty when the configuration keeps no record there.
	HostLog string `json:"hostLog,omitempty"`
	// SnapshotID is the sha256 of the copy taken of what a write was about to change.
	// It names the bytes in the local store, and it is the whole of the difference
	// between a trail that can say what happened and one that can undo it. Empty means
	// nothing was copied, and the reason is either SnapshotNote or a command this side
	// could not read paths out of.
	SnapshotID string `json:"snapshotID,omitempty"`
	// SnapshotNote explains an empty SnapshotID — "no paths in the command", "snapshot
	// switched off" — so a row that cannot be rolled back does not have to be explained
	// by somebody who remembers the configuration.
	SnapshotNote string `json:"snapshotNote,omitempty"`
	// RemoteSession is the tmux session on the far machine this call belongs to. A
	// session that outlives the connection needs a name a person can attach to, or a
	// leftover needs one they can kill.
	RemoteSession string `json:"remoteSession,omitempty"`
}

// AuditOutcome is what one tool call did, reported after the permission layer has
// written its row for it. The call id is deliberately not in here: the engine knows
// which call it is finishing, and a value it takes from its own bookkeeping cannot be
// stamped onto somebody else's row by the tool that reported it.
type AuditOutcome struct {
	ExitCode *int
	// TerminalID and the offsets name the bytes this call moved on a live session's
	// raw stream, so the trail points at the output instead of copying it.
	TerminalID  string
	OffsetStart int64
	OffsetEnd   int64
	// HostLog, SnapshotID, SnapshotNote and RemoteSession complete the row with the
	// three things only known after the work: where the machine wrote its own copy, what
	// was copied back in case it has to be undone, and the session left running there.
	HostLog       string
	SnapshotID    string
	SnapshotNote  string
	RemoteSession string
}

// PermissionCheck is one tool call put to the permission layer: what it wants to do
// (Action), to what (Resources), the line a person is shown (Title) and the tool call
// the answer belongs to (CallID), which is how the row it writes can be found again
// when the outcome comes in.
//
// It is a struct rather than four parameters because the gate is the one place a
// decision is recorded and a call that cannot say which tool call it answers for
// would have to leave that out of the trail.
type PermissionCheck struct {
	Action    string
	Resources []string
	Title     string
	CallID    string
}

// Task states. A task is one step of the work the agent is doing in this session.
const (
	TaskPending = "pending"
	TaskDoing   = "in_progress"
	TaskDone    = "done"
	TaskSkipped = "skipped"
)

// Tasks lists every valid task state, for schema and validation.
var TaskStatuses = []string{TaskPending, TaskDoing, TaskDone, TaskSkipped}

// TaskValid reports whether s names a task state.
func TaskValid(s string) bool {
	for _, v := range TaskStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// Task is one item of the session's todo list. It is durable state, not a scratch
// note: a client that reconnects mid-turn has to be able to draw the same list.
type Task struct {
	ID          string `json:"id"`
	SessionID   string `json:"sessionID"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	Position    int    `json:"position"`
	// BlockedBy lists the tasks that must finish before this one can be worked.
	// It is the list's only ordering signal: position says where a step is drawn,
	// blockers say when it may start.
	BlockedBy []string  `json:"blockedBy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Sentry event kinds. A sentry event is one thing the sentry bot did about one
// conversation, and the trail exists because the whole point of the bot is that
// nobody was watching while it worked.
const (
	// SentryNudged: a conversation was idle with an unfinished list, and it was
	// told to go on.
	SentryNudged = "nudged"
	// SentryResolved: a list it had nudged came back finished, so the trail closes
	// rather than leaving only the complaint behind.
	SentryResolved = "resolved"
	// SentryFailed: the continuation could not be delivered.
	SentryFailed = "failed"
)

// SentryEvent is one row of that trail. It is append-only: "what did it do while
// I was away" has to survive the process that did the doing, so nothing here is
// ever updated in place.
type SentryEvent struct {
	ID           string `json:"id"`
	ProjectID    string `json:"projectID"`
	SessionID    string `json:"sessionID"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	// UserID mirrors the session's owner, so the trail can be filtered by account
	// like the sessions it points at. Empty for rows from before isolation.
	UserID string `json:"userID,omitempty"`
	// Kind is one of the Sentry* constants.
	Kind string `json:"kind"`
	// Open is the unfinished list as it stood when the event was written, so the
	// trail says what the nudge was about without replaying the session.
	Open []Task `json:"open,omitempty"`
	// Text is the line a person reads: what was said, or why nothing could be.
	Text string `json:"text,omitempty"`
	// Round counts the nudges this session has had, so a conversation that keeps
	// falling back to pending is visible as a number rather than as a pattern
	// somebody has to notice.
	Round     int       `json:"round"`
	CreatedAt time.Time `json:"createdAt"`
}

// Job is a prompt scheduled to fire on a cron pattern. It outlives the process
// that created it: the next run time is stored, not remembered, so a restart
// reschedules rather than drops.
type Job struct {
	ID     string `json:"id"`
	Cron   string `json:"cron"`
	Prompt string `json:"prompt"`
	// SessionID runs the prompt into an existing conversation. Empty means each
	// firing starts its own session, which is what a recurring report wants.
	SessionID string `json:"sessionID,omitempty"`
	// Mode and Agent are applied to the session the job runs in, so a job can plan
	// or use a different persona than whatever the UI happens to be showing.
	Mode  string `json:"mode,omitempty"`
	Agent string `json:"agent,omitempty"`
	// Model is the model a firing runs with, in the same "provider/id" ref a session
	// names. Empty leaves the choice where it always was: a fresh session takes the
	// configured default, a bound one keeps whatever it is already using.
	Model string `json:"model,omitempty"`
	// ProjectID is the job's tenant: sessions created by a firing inherit it.
	ProjectID string `json:"projectID,omitempty"`
	// UserID is the account that created the job. Empty means it predates user
	// isolation (or was made by a master token, which owns no account): those
	// rows stay visible to everyone, as they always were.
	UserID  string `json:"userID,omitempty"`
	Workdir string `json:"workdir,omitempty"`
	Enabled   bool      `json:"enabled"`
	NextRun   time.Time `json:"nextRun"`
	LastRun   time.Time `json:"lastRun,omitempty"`
	// LastResult is the outcome of the last firing: "ok", whatever the run reported,
	// or "error: …". A firing that is still going holds the job's lease, so it is
	// never described as skipped: the next tick simply leaves it alone.
	LastResult string    `json:"lastResult,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`

	// CatchUp is what a schedule owes the minutes it slept through: "collapse" (the
	// default, and what a job stored before this existed) drops them, "last" returns to
	// the grid, "all" replays them one per tick, "none" skips a firing that started too
	// late to be the one that was planned. See job.Scheduler.reschedule.
	CatchUp string `json:"catchUp,omitempty"`
	// MaxMissed bounds "all", because a laptop closed for a week owes that week's
	// minutes to nobody. Zero means the configured default.
	MaxMissed int `json:"maxMissed,omitempty"`

	// A firing is claimed rather than read, so a second node (or a second tick of
	// a slow one) cannot run the same job twice. Neither is part of the JSON a
	// client sees: they are the store's business.
	LeaseOwner string    `json:"-"`
	LeaseUntil time.Time `json:"-"`
}

// JobOutcome is what a finished firing writes back to a stored job. It is applied
// in place rather than as a whole-job read-modify-write: the scheduler's copy of a
// job is as old as its claim, so writing all of it back would resurrect a schedule
// the user switched off while the run was going.
type JobOutcome struct {
	ID string
	// Cron is the expression this outcome was computed from. NextRun, and the
	// Disable below, only apply while the stored cron still matches: a schedule
	// edited mid-run keeps the next firing that edit computed and keeps its switch.
	Cron string
	// LastRun nil keeps the stored last_run; a skipped minute is not a run.
	LastRun    *time.Time
	LastResult string
	// NextRun nil keeps the stored next_run; a manual run does not move the clock.
	NextRun *time.Time
	// SessionID empty keeps the conversation already bound to the job.
	SessionID string
	// Disable takes the job out of the schedule because its expression can never
	// fire again. It is ignored when the stored cron no longer equals Cron.
	Disable bool
}

// FormOption is one choice in a question.
type FormOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Value       string `json:"value,omitempty"`
}

// FormQuestion is a single question.
type FormQuestion struct {
	ID       string       `json:"id"`
	Header   string       `json:"header"`
	Prompt   string       `json:"prompt"`
	Options  []FormOption `json:"options,omitempty"`
	Multiple bool         `json:"multiple,omitempty"`
}

// Form is a blocking user interaction.
type Form struct {
	ID        string         `json:"id"`
	SessionID string         `json:"sessionID"`
	Title     string         `json:"title,omitempty"`
	Questions []FormQuestion `json:"questions"`
	CreatedAt time.Time      `json:"createdAt"`
}

// FormReply carries answers keyed by question ID.
type FormReply struct {
	Answers map[string]any `json:"answers"`
}

// Host is implemented by a session actor and consumed by the agent runtime.
type Host interface {
	ID() string
	Meta() Session
	Messages() []*Message
	Workdir() string

	// AppendMessage persists a new message and emits message.updated.
	AppendMessage(m *Message)
	// UpdateMessage persists changes to an existing message.
	UpdateMessage(m *Message)
	// SetStatus updates the durable session status.
	SetStatus(status string)
	// SetTitle updates the session title (used for the first prompt).
	SetTitle(title string)
	// AddUsage accumulates token usage and cost.
	AddUsage(u Usage)

	// Emit publishes an ephemeral event.
	Emit(typ string, data any)
	// Save publishes a durable custom event.
	Save(typ string, data any)
	// Events returns the durable event log for this session, in sequence order.
	Events() []Event

	// Delta publishes a token delta (ephemeral).
	Delta(messageID, partID, field, delta string)
	// Ask resolves a permission check. It blocks for "ask" decisions.
	Ask(ctx context.Context, check PermissionCheck) (Decision, error)
	// Form blocks until the client answers or the deadline expires.
	Form(ctx context.Context, f *Form) (map[string]any, error)
	// Spawn starts a subagent session and returns its session ID.
	Spawn(ctx context.Context, agent, prompt string, opts SpawnOptions) (SpawnResult, error)
	// TakeSteers removes and returns the prompts the client handed to the running
	// turn. They are answered inside this turn instead of becoming a later one.
	TakeSteers() []Prompt
}

// LangSetter and LangReader let a steer that switched the UI language update
// the running turn's system prompt without adding a new event to the protocol.
type LangSetter interface {
	SetUILanguage(lang string)
}

type LangReader interface {
	UILanguage() string
}

// SteerWatch is the running turn's ear for steering. An Actor closes a channel
// the moment a prompt is steered into the live turn, so work that could stop
// early learns about it without waiting for the next step boundary. It is an
// optional interface rather than a Host method because most hosts are answering
// a person who types between turns anyway, and a tool that cannot hear a wake
// simply finishes what it started — the behaviour from before steering reached
// the tools, not a broken one.
//
// SteerWake returns the *current* generation: closed on the next steer and
// replaced by a fresh channel, so a waiter that wants the one after that must
// call SteerWake again after each wake. No one drains messages from it; the
// prompts themselves still come from TakeSteers.
type SteerWatch interface {
	SteerWake() <-chan struct{}
}

// SteerPeek is a host that can say which prompts the running turn is holding
// without taking them. TakeSteers is the only door a turn has to its steering,
// and it is a consuming one; forcing needs to know that a prompt is waiting, and
// since when, at a moment the turn has not reached yet. An Actor implements it.
type SteerPeek interface {
	Steers() []Prompt
}

// SteerForcer is a host whose running turn can be told to adopt its waiting
// steers now, without waiting out limits.steerForceAfter. The channel it returns
// is closed while a force is pending and replaced once the steers are taken, so
// a watchdog that arms after the request still sees it closed and cuts at once.
// An Actor implements it; the 「立即」 button beside a pending steer drives it.
type SteerForcer interface {
	SteerForceNow() <-chan struct{}
}

// Runner is implemented by the agent engine.
type Runner interface {
	Run(ctx context.Context, h Host, p Prompt) error
}

// OutcomeRecorder is a host that can add what happened to a decision it already
// recorded. The trail row is written when the decision is made and an exit status only
// exists after the work, so the two halves come through two doors: Ask is the one every
// call passes, and this is the one a call that finished knocks.
//
// It is optional rather than a Host method because a host with no trail to keep — an
// embedder, a test double — has nothing to update, and a call that ran with no row to
// write onto is not a failure worth telling the model about.
type OutcomeRecorder interface {
	RecordAuditOutcome(ctx context.Context, callID string, o AuditOutcome)
}

// Compactor is optionally implemented by a Runner.
type Compactor interface {
	Compact(ctx context.Context, h Host) error
}

// Titler is optionally implemented by a Runner. It names a session from its
// first prompt; it takes no Host because the answer must not be persisted as
// part of the conversation.
type Titler interface {
	Title(ctx context.Context, text, model string) (string, error)
}

// PlanGate is optionally implemented by a Host. The runtime calls it when a turn
// running in plan mode has produced its plan: the client decides whether that
// plan may be executed. Approval is an ordinary permission request, so every
// transport that answers permissions answers it too.
type PlanGate interface {
	ApprovePlan(ctx context.Context) (Decision, error)
}

// TurnGate is optionally implemented by a Host. The runtime calls it when a turn
// has run long — many tool calls, or a long wall clock — and has no ceiling left to
// stop it with: a person decides whether it keeps going. This is the check that
// replaces ending a long turn by taking its tools away, so the answer is a decision
// rather than an error: Always stops the asking for the rest of the session, Once
// buys another stretch, and Reject is the one that sends the turn into its ending.
// Like plan approval it is an ordinary permission request, so every transport that
// answers permissions answers it too.
type TurnGate interface {
	ContinueTurn(ctx context.Context, reason string) (Decision, error)
}

// PreviewGate is optionally implemented by a Host. The runtime calls it once a
// substantive turn has finished, after opening a browser on the finished result:
// the user inspects what was built and answers "验证完毕" to close the browser.
// The wait is an ordinary permission request (action "preview"), so every
// transport that answers permissions answers it too; a simple answer-only turn
// does not call this gate.
type PreviewGate interface {
	WaitPreview(ctx context.Context, url string) (Decision, error)
}

// ModeSwitcher is optionally implemented by a Host that can retarget the session.
// Leaving plan is one call rather than a mode change plus an agent change
// because the actor owns which agent the session should return to.
type ModeSwitcher interface {
	SetMode(ctx context.Context, mode string) error
	Plan(ctx context.Context, on bool) error
}
