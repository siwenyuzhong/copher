package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"net/http"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
	"copher/internal/store"
	"copher/internal/undo"
	"copher/internal/vcs"
)

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	project := s.tenant(r)
	limit := queryInt(r, "limit", 50)
	// 任务按用户隔离：登录账号只见自己的会话与无主的历史会话；admin 与
	// 无账号的凭据（master token / key）看全部。ownerless 即空 user_id。
	userID := ""
	if u, ok := userFromRequest(r); ok && u.Username != "admin" {
		userID = u.ID
	}
	list, next, err := s.d.Sessions.List(r.Context(), project, userID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list, "next": next})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var in session.CreateInput
	if !s.decode(w, r, &in) {
		return
	}
	// A key that names a tenant creates in that tenant, whatever the body asked for:
	// a client cannot put work somewhere it cannot read back.
	if sc := scopeOf(r); sc.project != "" {
		in.ProjectID = sc.project
	}
	// A session with no directory is not an accident of the caller: it is the new
	// task that has not picked a workspace yet. The worker gives it a scratch
	// directory under the system temp folder, a place with no workspace behind it —
	// so the project the caller was created in is the only one it can read back.
	if in.Location != "" {
		loc := in.Location
		if !filepath.IsAbs(loc) {
			loc = filepath.Join(s.d.Cfg.Workdir, loc)
		}
		abs, err := filepath.Abs(loc)
		if err != nil {
			s.bad(w, "invalid location: "+err.Error())
			return
		}
		// 草稿会先把系统临时目录写进 location（输入框在会话存在之前就报出这个路径），
		// 而它要到第一条不带 location 的会话创建时才由 Manager.Create 建出来。所以这个
		// 目录在这里必须由我们自己补建；其它路径仍然要求事先存在，那是用户选的工作区。
		if session.IsScratchLocation(abs) {
			if _, err := session.EnsureScratch(); err != nil {
				s.fail(w, err)
				return
			}
		}
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			s.bad(w, "location must be an existing directory")
			return
		}
		in.Location = abs
		// A session created in another workspace belongs to that workspace's project,
		// not the serving one's — otherwise it lists under the wrong tenant and the
		// sidebar groups it with the directory the user clicked away from. Scoped keys
		// already had their project forced above, so this only fills the empty case.
		if in.ProjectID == "" {
			in.ProjectID = config.ProjectID(config.ProjectRoot(abs))
		}
	}
	if in.Model != "" {
		if _, ok := s.d.Providers.Model(in.Model); !ok {
			s.bad(w, "unknown model "+in.Model)
			return
		}
	}
	// 任务按用户隔离：新建会话记下创建者账号，之后只被该账号与 admin 看到。
	if u, ok := userFromRequest(r); ok {
		in.UserID = u.ID
	}
	meta, err := s.d.Sessions.Create(r.Context(), in)
	if err != nil {
		if strings.Contains(err.Error(), "unknown agent") || strings.Contains(err.Error(), "cannot be used") {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, meta)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.Meta())
}

func (s *Server) updateSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title *string `json:"title"`
		Agent *string `json:"agent"`
		Model *string `json:"model"`
		Mode  *string `json:"mode"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if body.Title == nil && body.Agent == nil && body.Model == nil && body.Mode == nil {
		s.bad(w, "no fields to update")
		return
	}
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The turn running elsewhere owns this record until it ends: editing the session
	// here would write through an actor whose sequence only follows the owner's log,
	// so the write collides (and the update is lost) while the owner keeps writing.
	if a.Observing() {
		s.fail(w, session.ErrForeignBusy)
		return
	}
	if body.Model != nil && *body.Model != "" {
		if _, ok := s.d.Providers.Model(*body.Model); !ok {
			s.bad(w, "unknown model "+*body.Model)
			return
		}
	}
	if body.Mode != nil {
		// Applied first: a rejected mode must not leave the session half-updated,
		// and SetAgent rebuilds the policy from the mode already stored.
		if err := a.SetMode(r.Context(), *body.Mode); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	if body.Agent != nil {
		if err := a.SetAgent(r.Context(), *body.Agent); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	if body.Model != nil {
		a.SetModel(*body.Model)
	}
	if body.Title != nil {
		a.SetTitle(strings.TrimSpace(*body.Title))
	}
	writeJSON(w, http.StatusOK, a.Meta())
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	if err := s.d.Sessions.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	if s.d.Ambient != nil {
		s.d.Ambient.ReconcileSession(r.PathValue("id"))
	}
	w.WriteHeader(http.StatusNoContent)
}

// usageToday returns the total token usage for today. It sums the usage of every
// message updated since local midnight, across all projects when the caller holds
// a master token, or within the caller's project otherwise.
func (s *Server) usageToday(w http.ResponseWriter, r *http.Request) {
	project := s.tenant(r)
	u, err := s.d.Store.TodayUsage(r.Context(), project)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"input":      u.Input,
		"output":     u.Output,
		"cacheRead":  u.CacheRead,
		"cacheWrite": u.CacheWrite,
		"cost":       u.Cost,
		"total":      u.Input + u.Output + u.CacheRead + u.CacheWrite,
	})
}

func (s *Server) prompt(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID          string            `json:"id"`
		Text        string            `json:"text"`
		Attachments []core.Attachment `json:"attachments"`
		Delivery    string            `json:"delivery"`
		Context     string            `json:"context"`
		Lang        string            `json:"lang"`
		Agent       string            `json:"agent"`
		Model       string            `json:"model"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Text) == "" && len(body.Attachments) == 0 {
		s.bad(w, "prompt text is empty")
		return
	}
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if body.Agent != "" {
		if err := a.SetAgent(r.Context(), body.Agent); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	if body.Model != "" {
		if _, ok := s.d.Providers.Model(body.Model); !ok {
			s.bad(w, "unknown model "+body.Model)
			return
		}
		a.SetModel(body.Model)
	}
	p := core.Prompt{Text: body.Text, Attachments: body.Attachments, Delivery: body.Delivery, Context: body.Context, Lang: body.Lang}
	if p.Lang == "" {
		p.Lang = r.Header.Get("X-Copher-Lang")
	}
	p.ID = body.ID
	if p.ID == "" {
		p.ID = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if p.ID == "" {
		p.ID = id.New("prm")
	}
	if err := a.Prompt(r.Context(), p); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "promptID": p.ID, "sessionID": a.ID()})
}

func (s *Server) forkSession(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	var in session.ForkInput
	if !s.decode(w, r, &in) {
		return
	}
	meta, err := s.d.Sessions.Fork(r.Context(), r.PathValue("id"), in)
	if err != nil {
		if strings.Contains(err.Error(), "not found in session") {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, meta)
}

func (s *Server) moveSession(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	var body struct {
		Location string `json:"location"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	// The new task is created before its workspace is picked (that is the one thing
	// it may do without one), and it moves itself once a directory is chosen. Moving
	// into a workspace makes it a session of that workspace's project, exactly as
	// creating it there would have: leaving the project behind would file the turn's
	// usage under the directory it started in. An empty location is the scratch
	// directory, which has no workspace behind it — that one keeps the project it was
	// created in, so it is handled below.
	body.Location = strings.TrimSpace(body.Location)
	var meta core.Session
	var err error
	if meta, err = s.d.Sessions.Move(r.Context(), r.PathValue("id"), body.Location); err != nil {
		if errors.Is(err, session.ErrBusy) || errors.Is(err, session.ErrClosed) {
			s.fail(w, err)
			return
		}
		s.bad(w, err.Error())
		return
	}
	if sc := scopeOf(r); sc.project == "" && body.Location != "" {
		if next := config.ProjectID(config.ProjectRoot(meta.Location)); next != meta.ProjectID {
			if moved, err := s.d.Sessions.SetProject(r.Context(), meta.ID, next); err == nil {
				meta = moved
			}
		}
	}
	writeJSON(w, http.StatusOK, meta)
}

// adoptSession creates a session for the draft prompt that was written before a
// workspace was picked. The draft is a placeholder so the prompt is not lost; this
// is the real session, created in the workspace the person then chose and owned by
// that workspace, so the transcript, the usage and the sidebar all agree.
func (s *Server) adoptSession(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	var in session.CreateInput
	if !s.decode(w, r, &in) {
		return
	}
	if sc := scopeOf(r); sc.project != "" {
		in.ProjectID = sc.project
	}
	loc := strings.TrimSpace(in.Location)
	if loc == "" {
		s.bad(w, "location is required")
		return
	}
	if !filepath.IsAbs(loc) {
		loc = filepath.Join(s.d.Cfg.Workdir, loc)
	}
	abs, err := filepath.Abs(loc)
	if err != nil {
		s.bad(w, "invalid location: "+err.Error())
		return
	}
	if session.IsScratchLocation(abs) {
		if _, err := session.EnsureScratch(); err != nil {
			s.fail(w, err)
			return
		}
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		s.bad(w, "location must be an existing directory")
		return
	}
	in.Location = abs
	if in.ProjectID == "" {
		in.ProjectID = config.ProjectID(config.ProjectRoot(abs))
	}
	if in.Model != "" {
		if _, ok := s.d.Providers.Model(in.Model); !ok {
			s.bad(w, "unknown model "+in.Model)
			return
		}
	}
	meta, err := s.d.Sessions.Create(r.Context(), in)
	if err != nil {
		if strings.Contains(err.Error(), "unknown agent") || strings.Contains(err.Error(), "cannot be used") {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	// The placeholder has done its job. It was created in the project the caller could
	// already read back, so it is still reachable after the new session moved away.
	if err := s.d.Sessions.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, meta)
}

func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// 插话排在排队前面报出去：它等的是下一个步骤边界，队列等的是这一回合结束。
	// 顺序和 finishRun 把未读的插话退回队列时一致。
	prompts := append(a.Steers(), a.Inbox()...)
	writeJSON(w, http.StatusOK, map[string]any{"prompts": prompts})
}

func (s *Server) cancelInbox(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !a.CancelQueued(r.PathValue("promptID")) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "queued prompt not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

func (s *Server) backgroundTasks(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": s.d.Engine.BackgroundTasks(a.ID())})
}

func (s *Server) compactionSnapshot(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.CompactionSnapshot())
}

func (s *Server) interrupt(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"interrupted": a.Interrupt()})
}

// forceSteer adopts the waiting steers now, cutting the step that is ignoring
// them instead of waiting out limits.steerForceAfter. It is the 「立即」 button
// beside a pending steer: the turn keeps going and answers the message, unlike
// interrupt which ends the turn. forced=false means there was nothing waiting.
func (s *Server) forceSteer(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forced": a.ForceSteer()})
}

// interruptTool ends one running tool call without ending the turn. It exists
// because the turn-wide stop can only stop what the harness cancels, and a
// person watching a model walk a whole home directory with one glob wants the
// smaller door: end that call, keep the conversation. A callID that is not
// running right now is answered as nothing-to-do rather than accepted in
// silence, because the stop button would otherwise always "work".
func (s *Server) interruptTool(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.d.Engine.KillTool(a.ID(), r.PathValue("callID")) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "this call is not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": true})
}

func (s *Server) compact(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The fold runs in a goroutine that outlives this response; the request's
	// own context would cancel the summarizer the moment we reply 202. The
	// actor applies its own turn timeout on top.
	if err := a.Compact(context.WithoutCancel(r.Context())); err != nil {
		if strings.Contains(err.Error(), "not supported") {
			s.bad(w, err.Error())
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

// summarizeTitle turns a session's own dialogue into a short title. It is the
// workgroup form's 「从对话总结」: the user drops the hand-written description and
// the title comes from what the conversation already says. Only the user and
// assistant turns are read — compaction folds, tool traces and system notes are
// machinery, not the exchange, so naming them would misdescribe the task.
func (s *Server) summarizeTitle(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var body struct {
		Model string `json:"model"`
	}
	// A body is optional: an empty POST just titles with the session's own model.
	if r.Body != nil && r.ContentLength != 0 {
		if !s.decode(w, r, &body) {
			return
		}
	}
	text := transcriptText(a.Messages())
	if strings.TrimSpace(text) == "" {
		s.bad(w, "nothing to summarize yet")
		return
	}
	model := body.Model
	if model == "" {
		model = a.Meta().Model
	}
	title, err := s.d.Engine.Title(r.Context(), text, model)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"title": title})
}

// transcriptText joins the readable turns of a transcript into one body of text.
// Caption length is bounded by the engine's own truncation, so a long session
// still names what it is about rather than the tail alone.
func transcriptText(msgs []*core.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m == nil || (m.Role != core.RoleUser && m.Role != core.RoleAssistant) {
			continue
		}
		t := strings.TrimSpace(m.Text())
		if t == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(t)
	}
	return b.String()
}

// undo steps the session's file journal back one group; redo re-applies it. A
// group whose files were edited outside the journal is refused, so the caller has
// to ask for force before anything is overwritten.
func (s *Server) undo(w http.ResponseWriter, r *http.Request) { s.revert(w, r, false) }

// redo re-applies a group that undo rolled back.
func (s *Server) redo(w http.ResponseWriter, r *http.Request) { s.revert(w, r, true) }

func (s *Server) revert(w http.ResponseWriter, r *http.Request, redo bool) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var body struct {
		Force *bool `json:"force"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	force := body.Force != nil && *body.Force
	var res undo.Result
	if redo {
		res, err = a.Redo(r.Context(), force)
	} else {
		res, err = a.Undo(r.Context(), force)
	}
	if err != nil {
		switch {
		case errors.Is(err, undo.ErrNothing):
			word := "undo"
			if redo {
				word = "redo"
			}
			s.bad(w, "nothing to "+word)
		case errors.Is(err, undo.ErrExternal):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		default:
			s.fail(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// messages reports the session's transcript. A long session holds thousands of
// messages and megabytes of text, and a client that is opening it only draws the
// tail to begin with — so the whole transcript is not the answer the first request
// needs. `limit` asks for the newest N, and `before` walks backwards from a message
// id the client already holds when it reaches the top of what it has. Without a
// limit the whole transcript is returned, which is what the CLI and older clients
// still read.
func (s *Server) messages(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	limit := queryInt(r, "limit", 0)
	if limit <= 0 {
		// Older clients (and the CLI) still read the whole transcript.
		writeJSON(w, http.StatusOK, map[string]any{"messages": a.Messages(), "hasMore": false})
		return
	}
	// Clone only the requested window: the paged path used to deep-copy the
	// entire transcript before slicing off everything but the last N messages.
	page, hasMore := a.MessagesPage(limit, strings.TrimSpace(r.URL.Query().Get("before")))
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": page,
		"hasMore":  hasMore,
	})
}

// deleteMessage withdraws one message. The message leaves the actor's transcript
// and the durable projection, so it neither reaches the model on the next turn nor
// returns after a restart.
func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if a.Observing() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "another process owns this session"})
		return
	}
	id := r.PathValue("messageID")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing message id"})
		return
	}
	if !a.DeleteMessage(id) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "message not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "messageID": id})
}

func (s *Server) permissions(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": a.PendingPermissions()})
}

// pendingAll answers one question for the whole process: which sessions are parked
// on a permission request or a form nobody has answered. The web client has a single
// event stream, so a session that is not the one on screen cannot show its own
// dialog — and since an unwatched request no longer times out into a rejection, it
// needs somewhere else to be visible. The sidebar's "在等你回答" mark reads this.
func (s *Server) pendingAll(w http.ResponseWriter, r *http.Request) {
	if s.d.Sessions == nil {
		writeJSON(w, http.StatusOK, map[string]any{"waiting": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"waiting": s.d.Sessions.Waiting()})
}

func (s *Server) replyPermission(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Decision string `json:"decision"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	var d core.Decision
	switch body.Decision {
	case string(core.DecisionOnce), "approve", "allow":
		d = core.DecisionOnce
	case string(core.DecisionAlways):
		d = core.DecisionAlways
	case string(core.DecisionReject), "deny":
		d = core.DecisionReject
	default:
		s.bad(w, "decision must be once, always or reject")
		return
	}
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := a.ReplyPermission(r.PathValue("requestID"), d); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) forms(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forms": a.PendingForms()})
}

func (s *Server) replyForm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Answers map[string]any `json:"answers"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := a.ReplyForm(r.PathValue("formID"), body.Answers); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	sid := r.PathValue("id")
	if _, err := s.d.Store.GetSession(r.Context(), sid); err != nil {
		s.fail(w, err)
		return
	}
	after, _ := queryUint(r, "after")
	limit := queryInt(r, "limit", 1000)
	events, err := s.d.Store.Events(r.Context(), sid, after, limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	last, _ := s.d.Store.LastSeq(r.Context(), sid)
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "lastSeq": last})
}

// tasks 报出会话当前的待办清单，读的是存储里的持久状态而不是事件回放。
// 清单只会累积、不会删，历史会话打开时要知道的是"现在这版计划长什么样"，
// 事件流里那扇窗口给不了这个答案。
func (s *Server) tasks(w http.ResponseWriter, r *http.Request) {
	if !s.ownSession(w, r) {
		return
	}
	list, err := s.d.Store.ListTasks(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": list})
}

func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	timeout := 120 * time.Second
	if v := r.URL.Query().Get("timeout"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			timeout = d
		}
	}
	if timeout > 10*time.Minute {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if err := a.WaitIdle(ctx); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// approvals

func (s *Server) approvals(w http.ResponseWriter, r *http.Request) {
	project := s.tenant(r)
	list, err := s.d.Sessions.Approvals(r.Context(), project)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": list})
}

func (s *Server) deleteApproval(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Sessions.DeleteApproval(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// vcs

// vcsRepo resolves the repository a VCS request should use. When the request
// names a session, that session's working directory wins: the Git page follows
// the conversation the person is looking at, which may sit in a repository
// other than the one the daemon was started in. Without a session the call
// keeps the server's startup repo, so old clients and API callers behave as
// before. A session held by another tenant is reported as not found, never as
// "not a git repository" — the two answers leak different things.
//
// The lookup is deliberately cheap: vcs.Open runs one `git rev-parse` with a
// short timeout, the same work the git tool already does on every call.
func (s *Server) vcsRepo(w http.ResponseWriter, r *http.Request) *vcs.Repo {
	sid := r.URL.Query().Get("session")
	if sid == "" {
		if !s.d.VCS.Available() {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "not a git repository"})
			return nil
		}
		return s.d.VCS
	}
	a, err := s.d.Sessions.Get(r.Context(), sid)
	if err != nil {
		s.fail(w, err)
		return nil
	}
	if !s.sameTenant(r, a.Meta().ProjectID) {
		s.fail(w, store.ErrNotFound)
		return nil
	}
	loc := a.Workdir()
	if loc == "" {
		return s.d.VCS
	}
	repo := vcs.Open(loc, s.d.Cfg.VCS)
	if repo.Available() {
		return repo
	}
	// An unavailable config is a different answer from a directory that is not
	// a repository; both are already what the git tool reports to the model.
	if !s.d.Cfg.VCS.Enabled {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "version control is disabled in configuration"})
		return nil
	}
	writeJSON(w, http.StatusConflict, map[string]any{"error": loc + " is not a git repository"})
	return nil
}

func (s *Server) vcsStatus(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	st, err := repo.Status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) vcsDiff(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	diff, err := repo.Diff(r.Context(), r.URL.Query().Get("path"), queryBool(r, "staged"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diff": diff})
}

func (s *Server) vcsLog(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	commits, err := repo.Log(r.Context(), queryInt(r, "n", 20))
	if err != nil {
		s.fail(w, err)
		return
	}
	hidden, err := s.d.Store.ListHiddenVcsCommits(r.Context(), s.tenant(r), repo.Root)
	if err != nil {
		s.fail(w, err)
		return
	}
	shown := make([]vcs.Commit, 0, len(commits))
	for _, c := range commits {
		if hidden[c.Hash] {
			continue
		}
		shown = append(shown, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": shown, "hidden": len(commits) - len(shown)})
}

// deleteVcsCommit hides one commit from the Git page's history. It deliberately
// does not touch the repository: the hash is only remembered per tenant and repo
// so the log stays clean while git history stays intact.
func (s *Server) deleteVcsCommit(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	var body struct {
		Hash string `json:"hash"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if body.Hash == "" {
		s.bad(w, "commit hash is required")
		return
	}
	if err := s.d.Store.HideVcsCommit(r.Context(), s.tenant(r), repo.Root, body.Hash); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hidden": body.Hash})
}

func (s *Server) vcsSnapshot(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	if !s.d.Cfg.VCS.Snapshots {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "snapshots are disabled"})
		return
	}
	var body struct {
		Label string `json:"label"`
	}
	if r.ContentLength != 0 {
		if !s.decode(w, r, &body) {
			return
		}
	}
	if body.Label == "" {
		body.Label = "manual"
	}
	hash, err := repo.Snapshot(r.Context(), body.Label)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hash": hash, "clean": hash == ""})
}

// vcsPush is the Git page's one button: stage, commit when there is something to
// commit, and push to the branch's upstream.
func (s *Server) vcsPush(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if r.ContentLength != 0 {
		if !s.decode(w, r, &body) {
			return
		}
	}
	res, err := repo.Push(r.Context(), body.Message)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// vcsPushOnly pushes existing commits without staging or committing. It backs
// the per-commit push buttons on the log tab, used to retry a push that failed
// after the commit had already succeeded.
func (s *Server) vcsPushOnly(w http.ResponseWriter, r *http.Request) {
	repo := s.vcsRepo(w, r)
	if repo == nil {
		return
	}
	res, err := repo.PushOnly(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// fs

type fsEntry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Dir      bool      `json:"dir"`
	Symlink  bool      `json:"symlink,omitempty"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

func (s *Server) fsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// ?root= is the directory the browser is browsing, for a workspace that has no
	// session yet (a draft): it is the only description of that directory the server has.
	p, root, err := s.fsTarget(r.Context(), q.Get("path"), q.Get("sid"), q.Get("root"))
	if err != nil {
		s.fsRefused(w, p, err)
		return
	}
	// 没有任何根接受它的目录，就是它自己的根：条目只能按绝对路径报出去。相对某个项目
	// 的路径属于一个它并不属于的目录，浏览器原样喂回来时已经找不到这里了。
	outside := root == ""
	if outside {
		root = p
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			s.fsMissing(w, p)
			return
		}
		s.fail(w, err)
		return
	}
	if !st.IsDir() {
		s.bad(w, "path is not a directory")
		return
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]fsEntry, 0, len(entries))
	// safePath 交回的是解析过符号链接的目录，root 未必是同一个形状（macOS 的
	// /tmp 就是例子）。两边都解析过再算相对路径，界面拿到才能原样喂回来。
	prefix := ""
	if outside {
		prefix = filepath.ToSlash(p)
	} else if dirRel, err := filepath.Rel(realPath(root), p); err == nil && dirRel != "." {
		prefix = filepath.ToSlash(dirRel)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		path := e.Name()
		if prefix != "" {
			path = strings.TrimSuffix(prefix, "/") + "/" + path
		}
		out = append(out, fsEntry{
			Name: e.Name(), Path: filepath.ToSlash(path), Dir: e.IsDir(),
			Symlink: e.Type()&os.ModeSymlink != 0, Size: info.Size(), Modified: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	if outside {
		writeJSON(w, http.StatusOK, map[string]any{"path": filepath.ToSlash(p), "entries": out})
		return
	}
	rel, _ := filepath.Rel(root, p)
	writeJSON(w, http.StatusOK, map[string]any{"path": filepath.ToSlash(rel), "entries": out})
}

// fsResolve turns an entry path back into the absolute path on disk. The tree the
// transcript path opens is listed against a project root, so its entries come back
// relative to that root; the shell that opens a file with the system default
// application needs the real path. Resolving here reuses the same boundary as every
// other fs route (fsTarget) rather than trusting the path the browser hands back.
func (s *Server) fsResolve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, _, err := s.fsTarget(r.Context(), q.Get("path"), q.Get("sid"), q.Get("root"))
	if err != nil {
		s.fsRefused(w, p, err)
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			s.fsMissing(w, p)
			return
		}
		s.fail(w, err)
		return
	}
	if st.IsDir() {
		s.bad(w, "path is a directory")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": p})
}

// fsReveal shows a path in the system file manager: a file is selected inside its
// parent directory, a directory is opened. The command is fixed per platform and
// the path arrives resolved through fsTarget, so this opens the file manager on a
// path the conversation named — never a program or argument the browser chose.
//
// 一个例外是「工作区目录分类」：分类头右击要定位到那个目录，而分类常落在 serve 的
// 项目根之外（另一个仓库）。reveal 不读文件内容，只把已有目录交给本机文件管理器，
// 所以显式带了绝对路径 + ?dir=1 时越过 fsTarget 的项目根白名单：仍然是绝对路径、
// 仍然必须真实存在（不存在的目录给 404，不落任何东西），只是不再要求它属于某个
// 会话或项目。相对路径与 `~` 永远走原边界 —— 那种越界请求仍然被拒。
func (s *Server) fsReveal(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("path"))
	var p string
	if q.Get("dir") == "1" && filepath.IsAbs(raw) {
		abs, err := filepath.Abs(raw)
		if err != nil {
			s.bad(w, err.Error())
			return
		}
		p = filepath.Clean(abs)
	} else {
		var err error
		p, _, err = s.fsTarget(r.Context(), raw, q.Get("sid"), q.Get("root"))
		if err != nil {
			s.fsRefused(w, p, err)
			return
		}
	}
	if st, err := os.Stat(p); err != nil {
		if os.IsNotExist(err) {
			s.fsMissing(w, p)
			return
		}
		s.fail(w, err)
		return
	} else if q.Get("dir") == "1" && !st.IsDir() {
		// 分类定位只给目录，给了文件不弹文件管理器也不报错。
		s.bad(w, "path is not a directory")
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		// -R for directories too: an .app bundle is a directory, and plain `open`
		// would launch it as an application instead of showing it in Finder.
		cmd = exec.Command("open", "-R", p)
	case "windows":
		cmd = exec.Command("explorer.exe", "/select,"+p)
	default:
		cmd = exec.Command("xdg-open", filepath.Dir(p))
	}
	if err := cmd.Start(); err != nil {
		s.fail(w, err)
		return
	}
	// The file manager outlives the request; reap it so it does not stay a zombie.
	go func() { _ = cmd.Wait() }()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": p})
}

func (s *Server) fsFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, _, err := s.fsTarget(r.Context(), q.Get("path"), q.Get("sid"), q.Get("root"))
	if err != nil {
		s.fsRefused(w, p, err)
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			s.fsMissing(w, p)
			return
		}
		s.fail(w, err)
		return
	}
	if st.IsDir() {
		s.bad(w, "path is a directory")
		return
	}
	const max = 2 << 20
	f, err := os.Open(p)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, int64(max)+1))
	truncated := len(data) > max
	if truncated {
		data = data[:max]
	}
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"path": r.URL.Query().Get("path"), "binary": true, "size": st.Size(), "content": "",
		})
		return
	}
	content := string(data)
	offset := queryInt(r, "offset", 1)
	limitLines := queryInt(r, "limit", 0)
	lines := strings.Split(content, "\n")
	total := len(lines)
	if offset < 1 {
		offset = 1
	}
	if offset > total {
		offset = total
	}
	selected := lines[offset-1:]
	if limitLines > 0 && limitLines < len(selected) {
		selected = selected[:limitLines]
		truncated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": r.URL.Query().Get("path"), "content": strings.Join(selected, "\n"),
		"offset": offset, "lines": total, "size": st.Size(), "truncated": truncated, "binary": false,
	})
}

// fsRaw streams one file as bytes. The JSON endpoint above deliberately refuses
// binaries, so a picture in the transcript — which arrives as a file part holding a path
// under <state>/blobs, by design outside the workspace — needs a route that can carry the
// bytes themselves. Same resolution and the same boundary as every other fs route, and
// still behind the token.
// fsPickResult exposes the folder chosen by the native workspace picker. The picker dialog
// runs in the Tauri shell (outside the web origin), so the result is both emitted as an event
// and written to a small file in the system temp dir. This route reads that file only; it does
// not accept an arbitrary path from the browser and does not open anything inside the workspace.
func (s *Server) fsPickResult(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(os.TempDir(), "copher-workspace-picker.txt")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"content": ""})
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": strings.TrimSpace(string(data))})
}

func (s *Server) fsRaw(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, _, err := s.fsTarget(r.Context(), q.Get("path"), q.Get("sid"), q.Get("root"))
	if err != nil {
		s.fsRefused(w, p, err)
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			s.fsMissing(w, p)
			return
		}
		s.fail(w, err)
		return
	}
	if st.IsDir() {
		s.bad(w, "path is a directory")
		return
	}
	// ?name= exists because a blob is named by its hash: the extension the browser would
	// otherwise read off the URL is not there. It only ever labels the media type — it is
	// never joined to a path, so it cannot point at a different file. No nosniff either:
	// the extensionless blob is exactly the case ServeContent's sniffing has to catch.
	if ext := strings.ToLower(filepath.Ext(r.URL.Query().Get("name"))); ext != "" {
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeFile(w, r, p)
}

// projectRoot is the directory this server's project is: the configured root, or the
// working directory of a runtime that never named one.
func (s *Server) projectRoot() string {
	if s.d.Cfg.Root != "" {
		return s.d.Cfg.Root
	}
	return s.d.Cfg.Workdir
}

// fsRoots are the directories a file route may serve on sight, in the order they are
// tried: the directory the asking conversation actually works in — a person running two
// projects in one app should be able to open the files of the one they are looking at,
// and a relative path the transcript carries belongs to that directory — this project,
// and the blob store, which holds the pictures a transcript names by design outside the
// workspace.
func (s *Server) fsRoots(ctx context.Context, sid string) []string {
	return s.fsRootsWith(ctx, sid, "")
}

// fsRootsWith is fsRoots plus a directory the browser names as the one it is browsing. A
// workspace picked in the sidebar is a draft: it has no session yet, so the store has no
// location to look up and the only evidence of what the person is looking at travels with
// the request. It is tried first and held to the same safePath as every other root, so it
// widens what is served to one directory the caller named — and the panel is asking for
// that directory's own listing, not a file.
func (s *Server) fsRootsWith(ctx context.Context, sid, loc string) []string {
	out := make([]string, 0, 3)
	add := func(p string) {
		if p == "" {
			return
		}
		for _, seen := range out {
			if seen == p {
				return
			}
		}
		out = append(out, p)
	}
	// The conversation's own directory comes first: a task created under another
	// category (or when the server was started somewhere else) has relative paths —
	// `.copher/uploads/x.png` — that only mean something in that directory. Joining
	// them to the serving project first names a file in a workspace this conversation
	// never touched.
	add(loc)
	if sid != "" && s.d.Store != nil {
		if sess, err := s.d.Store.GetSession(ctx, sid); err == nil {
			add(sess.Location)
		}
	}
	add(s.projectRoot())
	// An unconfigured store reports "", and safePath("") falls back to the process's
	// working directory — a root nobody named. Only a real blob directory is a root.
	if s.d.Blobs != nil {
		add(s.d.Blobs.Dir())
	}
	if len(out) == 0 {
		// Nothing was named: the old single-root behaviour of the process's own
		// directory, rather than a server that refuses everything it is asked for.
		add(".")
	}
	return out
}

// errFSOutside and errFSNoTarget are the two reasons a path is not served, and they are
// deliberately different: a file this machine does not have and a file it has but will
// not show are different things for the person reading the message to do anything about.
var (
	errFSOutside  = errors.New("path escapes the project root")
	errFSNoTarget = errors.New("no such file")
)

// fsTarget resolves the ?path= a file route was handed for the conversation named by
// ?sid=. It reports which root accepted the path — empty when none did, which is also how
// the caller tells an outside-but-named file from an ordinary one — and it reports the
// resolved path even when it refuses, because the refusal is about a file the reader has
// to be able to identify.
//
// What the roots do not cover is the case these routes exist for. The agent reads files:
// another repository, a dotfile, something under /tmp. When a person clicks one of those
// paths in the transcript, a viewer that answers "path escapes the project root" is not
// drawing a boundary they can act on, it is breaking a link to a file the conversation
// itself opened — and the agent could open it, with a decision the person approved. So
// the session's own record is asked instead: a path this conversation wrote down is a
// path it handled, and one nowhere in it is not. That is why the claim is checked against
// the stored session and never against what the URL asserts.
//
// A `~/` is expanded first, the way the file tools expand one, so the viewer and the tool
// that produced the path agree on what it names.
func (s *Server) fsTarget(ctx context.Context, raw, sid, loc string) (string, string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		// No path at all is the root itself, which is what the file panel asks for when
		// it opens on the project: empty is a location, not a missing argument.
		text = "."
	}
	p := expandHome(text)
	// A relative path may be inside more than one root (the project and the
	// conversation's own directory are often nested). The one that exists is the file
	// the transcript meant; the first lexical match is only the name to report when
	// none of them has it.
	var fallback, fallbackRoot string
	for _, base := range s.fsRootsWith(ctx, sid, loc) {
		got, err := safePath(base, p)
		if err != nil {
			continue
		}
		if _, statErr := os.Stat(got); statErr == nil {
			return got, base, nil
		}
		if fallback == "" {
			fallback, fallbackRoot = got, base
		}
	}
	if fallback != "" {
		return fallback, fallbackRoot, nil
	}
	// A relative path no root accepted is a traversal, not a location: it is refused
	// where it stands, without going to find out whether climbing out of the project
	// happens to land on something. The whitelist below is for paths named as places —
	// absolute, or `~` expanded into one — which is also what the transcript holds.
	if !filepath.IsAbs(p) {
		return "", "", outsideRoots(errFSOutside, s.projectRoot())
	}
	// Nothing joined it to a root, so it is somewhere else on this machine. Whether it is
	// somewhere that exists is settled before whether it may be read: a person told a file
	// is off-limits, for a file that is not on the disk at all, goes looking in the wrong
	// place.
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", "", err
	}
	abs = filepath.Clean(abs)
	if _, statErr := os.Stat(abs); statErr != nil {
		if os.IsNotExist(statErr) {
			// The resolved path travels with this error: "no such file" is only useful to
			// a reader when they can see which file the tilde turned into.
			return abs, "", errFSNoTarget
		}
		return abs, "", statErr
	}
	if sid == "" || s.d.Store == nil {
		return abs, "", outsideRoots(errFSOutside, s.projectRoot())
	}
	named, err := s.d.Store.SessionNamesPath(ctx, sid, abs)
	if err != nil {
		return abs, "", err
	}
	if !named && text != abs {
		// The record may hold the path as it was typed — `~/.ssh/config` — rather than as
		// the file it expands to, and both name the same read.
		named, err = s.d.Store.SessionNamesPath(ctx, sid, text)
		if err != nil {
			return abs, "", err
		}
	}
	if !named {
		return abs, "", outsideRoots(errFSOutside, s.projectRoot())
	}
	return abs, "", nil
}

// outsideRoots says which boundary was reached, naming it, because "escapes the project
// root" without the root is a sentence about a directory nobody can see from the message.
func outsideRoots(err error, root string) error {
	if root == "" {
		return err
	}
	return fmt.Errorf("%w (%s)", err, root)
}

// fsRefused answers a resolution failure with the two cases kept apart: a file that is
// not on this machine gets a 404 that names it, a file that is but outside every root,
// and not in this conversation, gets the boundary and the root it belongs to.
func (s *Server) fsRefused(w http.ResponseWriter, p string, err error) {
	if errors.Is(err, errFSNoTarget) {
		s.fsMissing(w, p)
		return
	}
	s.bad(w, err.Error())
}

// fsMissing names the file that is not there. The path is repeated as it was resolved,
// `~` and all, because the resolution is the thing a reader needs to check: a home
// directory that is not where they expected it explains a dotfile that is not where they
// left it.
func (s *Server) fsMissing(w http.ResponseWriter, p string) {
	if p == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such file: " + p})
}

// expandHome is the `~/…` a person or a model writes for their own directory. It is
// expanded rather than passed on because neither a URL path nor a joined relative path
// can name it: left alone, `~/.ssh/config` becomes a directory literally called "~"
// inside the project, and the answer to that is a file that does not exist.
func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Clean(filepath.Join(home, strings.TrimPrefix(p, "~")))
}

func safePath(base, rel string) (string, error) {
	if base == "" {
		base = "."
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	baseReal := realPath(baseAbs)
	p := rel
	if p == "" {
		p = "."
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseAbs, p)
	}
	p = filepath.Clean(p)
	if !within(baseAbs, p) {
		return "", errEscape
	}
	real, err := filepath.EvalSymlinks(p)
	if err == nil {
		if !within(baseReal, real) {
			return "", errEscape
		}
		return real, nil
	}
	if !os.IsNotExist(err) {
		// A loop or a directory nobody may read is a path that exists and cannot be
		// accounted for, which is the case the check below is standing in for.
		return "", fmt.Errorf("cannot resolve %s: %w", p, err)
	}
	if _, lerr := os.Lstat(p); lerr == nil {
		// The name is there and leads nowhere: a link whose target is missing. The
		// write would go wherever that link points, and nothing read this way can say
		// it is inside the root.
		return "", errEscape
	}
	// Nothing exists at this name yet, which is what every create looks like. The
	// literal path is the only answer, but the directories along the way are not new and
	// are checked — that is where a link out of the root would hide.
	if err := existingAncestorsWithin(baseReal, p); err != nil {
		return "", err
	}
	return p, nil
}

// errEscape is the one answer every path check gives, in the same words whatever the
// shape of the attempt, so a client cannot learn which of its guesses got close.
var errEscape = errors.New("path escapes the project root")

// existingAncestorsWithin resolves the deepest directory above p that is actually there
// and requires it to be inside the already-resolved root. Walking up rather than
// checking only filepath.Dir(p) is what keeps a create into a new directory two levels
// down, where nothing along the way can be resolved at all, working as the create it was.
func existingAncestorsWithin(baseReal, p string) error {
	for dir := filepath.Dir(p); ; {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if !within(baseReal, real) {
				return errEscape
			}
			return nil
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("cannot resolve %s: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			// The whole chain is missing, so there is no link to follow.
			return nil
		}
		dir = parent
	}
}

// realPath resolves the symlinks in an existing directory, falling back to the
// given form when there is nothing to resolve. safePath compares against this
// shape, so anything computing paths relative to a root has to use it too.
func realPath(abs string) string {
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}
