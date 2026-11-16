// The remote machines, seen from outside: which ones this process may reach, whether one
// of them answers, what it would be reached with, and how a change can be put back.
// Nothing here runs a command a person could not have read the label of first, and no
// response carries a passphrase — a listing says which arrangement is in place, which is
// the most a screen is allowed to know.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/policy"
	"copher/internal/shell"
	"copher/internal/tool"
)

func (s *Server) registerRemote(m *http.ServeMux) {
	m.HandleFunc("GET /api/remote/hosts", s.remoteHosts)
	m.HandleFunc("POST /api/remote/hosts", s.addRemoteHost)
	m.HandleFunc("PUT /api/remote/hosts/{alias}", s.saveRemoteHost)
	m.HandleFunc("DELETE /api/remote/hosts/{alias}", s.deleteRemoteHost)
	m.HandleFunc("POST /api/remote/hosts/{alias}/check", s.checkRemoteHost)
	m.HandleFunc("GET /api/remote/snapshots", s.remoteSnapshots)
	m.HandleFunc("POST /api/remote/snapshots/{hash}/restore", s.restoreRemoteSnapshot)
}

// remoteViewCfg is the inventory this page reads. It loads the configuration from disk
// again instead of taking the one this process started with, for one ordinary reason:
// a host you save here has to appear here. Answering from the startup copy would show
// a page that disagrees with the file behind it, and the next write — named against
// what the screen said — could take an alias the last write had already used.
//
// What this does *not* do is hand the new list to the parts that enforce it. The agent's
// permission gate and the terminal manager hold the config this process booted with, and
// nothing swaps those maps under a running engine — the models page made the same call
// for the same reason (a concurrent map write is a panic, not a race). The cost is said
// out loud in the note on a saved row: a new machine is testable now and enforced from
// the next start.
func (s *Server) remoteViewCfg() *config.Config {
	if s.d.Cfg == nil {
		return nil
	}
	cfg2, err := config.Load(s.d.Cfg.Workdir)
	if err != nil {
		return s.d.Cfg
	}
	if s.d.Secrets != nil {
		// The problems are not logged here: this reads the disk again on every request
		// to the servers page, and a key this machine lost is worth one startup
		// warning, not one per poll. An emptied passphrase then fails the way a wrong
		// one does, and the page says so.
		cfg2.OpenSecrets(s.d.Secrets)
	}
	return cfg2
}

// publishRemoteView hands the remote list as the disk now reads it to every
// holder of the running config. Without it the servers page would answer one
// question ("saved") while the agent answers another ("not declared"), and the
// bridge the person has to build between them is a restart nobody asked for.
// Best-effort: a failed reread leaves the previous list in place, and a hand
// reload or restart still catches up.
func (s *Server) publishRemoteView() {
	if s.d.Cfg == nil {
		return
	}
	view := s.remoteViewCfg()
	if view == nil {
		return
	}
	s.d.Cfg.PublishRemote(view.Remote)
}

// remoteHostsSettings is the arrangement every machine shares, named once instead of
// repeated on each row: a page that shows "snapshots are off" should show it as the state
// of the deployment rather than as a property of prod-web.
type remoteHostsSettings struct {
	SSHBin                string `json:"sshBin,omitempty"`
	SessionMode           string `json:"sessionMode"`
	HostAuditLog          bool   `json:"hostAuditLog"`
	AuditLogPath          string `json:"auditLogPath,omitempty"`
	Snapshot              string `json:"snapshot"`
	SnapshotMaxBytes      int64  `json:"snapshotMaxBytes"`
	ConnectTimeout        string `json:"connectTimeout,omitempty"`
	ControlPersistMinutes int    `json:"controlPersistMinutes"`
	TerminalCols          int    `json:"terminalCols"`
	TerminalRows          int    `json:"terminalRows"`
	// AllowUnlisted says whether a host outside the list is sent to ssh anyway, which is
	// the difference between "these are the machines" and "these are the machines plus
	// whatever your ~/.ssh/config resolves".
	AllowUnlisted bool `json:"allowUnlisted"`
}

func (s *Server) remoteHosts(w http.ResponseWriter, r *http.Request) {
	cfg := s.remoteViewCfg()
	if cfg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"hosts": []tool.RemoteHostInfo{}})
		return
	}
	// The agent is asked once for the page. It is a program outside this process, so the
	// answer belongs to this machine rather than to each server listed, and asking per row
	// would be a spawn per server for the same sentence.
	agent := tool.RemoteAgentStatus(r.Context(), cfg)
	hosts := tool.DescribeHosts(cfg, agent)
	if hosts == nil {
		hosts = []tool.RemoteHostInfo{}
	}

	live := map[string]int{}
	if s.d.Terminals != nil {
		for _, t := range s.d.Terminals.ListAll() {
			if t.Host == "" || t.State() == shell.StateExited {
				continue
			}
			live[t.Host]++
		}
	}
	// One query for every copy, counted per machine afterwards. A restore starts from
	// "what is there to go back to on this box", so a listing that cannot say which hosts
	// have an undo is a page that has to ask the question server by server.
	snapCount := map[string]int{}
	if list, err := s.d.Store.ListSnapshots(r.Context(), s.tenant(r), "", 1000); err == nil {
		for _, a := range list {
			snapCount[a.Host]++
		}
	}
	for i := range hosts {
		hosts[i].LiveTerminals = live[hosts[i].Alias]
		hosts[i].SnapshotCount = snapCount[hosts[i].Alias]
		hosts[i].HasSnapshots = snapCount[hosts[i].Alias] > 0
	}

	floor := map[string]string{}
	for action, effect := range policy.RemoteFloor() {
		floor[action] = string(effect)
	}
	settings := remoteHostsSettings{
		SSHBin:                cfg.Remote.SSHBin,
		SessionMode:           cfg.Remote.SessionMode,
		HostAuditLog:          cfg.Remote.HostAuditLog,
		AuditLogPath:          cfg.Remote.AuditLogPath,
		Snapshot:              cfg.Remote.Snapshot,
		SnapshotMaxBytes:      cfg.Remote.SnapshotMaxBytes,
		ConnectTimeout:        cfg.Remote.ConnectTimeoutText,
		ControlPersistMinutes: cfg.Remote.ControlPersistMinutes,
		TerminalCols:          cfg.Remote.TerminalCols,
		TerminalRows:          cfg.Remote.TerminalRows,
		AllowUnlisted:         cfg.Remote.AllowUnlisted,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hosts":  hosts,
		"agent":  agent,
		"policy": floor,
		"remote": settings,
	})
}

// checkRemoteHost asks one declared machine whether it answers. It is a person's button
// rather than a model's call: the command it runs is read-only, which the policy floor
// allows without asking, and the tool layer refuses a host the configuration does not
// declare, so nothing here can be pointed at a machine nobody wrote down.
func (s *Server) checkRemoteHost(w http.ResponseWriter, r *http.Request) {
	view := s.remoteViewCfg()
	if view == nil {
		s.bad(w, "no remote hosts are configured")
		return
	}
	alias := r.PathValue("alias")
	probe, err := tool.ProbeHost(r.Context(), view, alias)
	if err != nil {
		s.bad(w, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": alias, "probe": probe})
}

// remoteHostWrite is the form the servers page posts. It never carries a passphrase
// back out: the listing describes the credential arrangement, and a screen that cannot
// read the phrase must still be able to re-save the host it belongs to, which is what
// the empty-passphrase-means-keep rule on the write side is for. Renaming is not on
// this form either — an alias is a label on other people's permission rules and on the
// audit trail, so a rename is a delete plus an add, said deliberately.
type remoteHostWrite struct {
	Alias           string `json:"alias"`
	Address         string `json:"address"`
	User            string `json:"user"`
	Port            int    `json:"port"`
	Env             string `json:"env"`
	Description     string `json:"description"`
	Key             string `json:"key"`
	SessionMode     string `json:"sessionMode"`
	Passphrase      string `json:"passphrase"`
	ClearPassphrase bool   `json:"clearPassphrase"`
}

func (s *Server) addRemoteHost(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	var body remoteHostWrite
	if !s.decode(w, r, &body) {
		return
	}
	alias := strings.TrimSpace(body.Alias)
	if view := s.remoteViewCfg(); view != nil {
		if _, exists := view.Remote.Hosts[alias]; exists {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": fmt.Sprintf("主机 %q 已存在 — 要修改它请用它自己的编辑", alias),
			})
			return
		}
	}
	// No existing entry to carry a passphrase over from: what the form says is all
	// there is.
	body.Passphrase = strings.TrimSpace(body.Passphrase)
	s.writeRemoteHost(w, http.StatusCreated, alias, body, "")
}

func (s *Server) saveRemoteHost(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	alias := r.PathValue("alias")
	var body remoteHostWrite
	if !s.decode(w, r, &body) {
		return
	}
	body.Passphrase = strings.TrimSpace(body.Passphrase)
	view := s.remoteViewCfg()
	if view == nil {
		s.bad(w, "尚未配置任何远程主机")
		return
	}
	existing, ok := view.Remote.Hosts[alias]
	if !ok {
		// Refused rather than created: this route is reached from a row that was
		// on the screen a second ago, and an alias that matches nothing is a typo
		// or a stale tab, neither of which should quietly mint a new machine.
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": fmt.Sprintf("主机 %q 不在当前清单里（可能已被删除），请刷新后重试", alias),
		})
		return
	}
	// An empty passphrase on an edit means "keep what is stored". When the stored
	// value lives in this file the merge preserves it untouched; when the host was
	// declared elsewhere the opened value this process can see is re-sealed into
	// the override, so editing an address cannot silently drop the key's unlock.
	keep := ""
	if s.d.Secrets != nil && body.Passphrase == "" && !body.ClearPassphrase {
		keep = existing.Passphrase
	}
	s.writeRemoteHost(w, http.StatusOK, alias, body, keep)
}

// writeRemoteHost is the shared tail of the two write routes: validate, merge into
// the file this program owns, and answer with the inventory as the disk now reads.
func (s *Server) writeRemoteHost(w http.ResponseWriter, status int, alias string, body remoteHostWrite, keepPassphrase string) {
	if alias == "" {
		s.bad(w, "别名不能为空")
		return
	}
	if body.Passphrase == "" && keepPassphrase != "" {
		body.Passphrase = keepPassphrase
	}
	path, err := config.SaveRemoteHost(s.d.StateDir, alias, config.RemoteHost{
		Address:     body.Address,
		User:        body.User,
		Port:        body.Port,
		Env:         body.Env,
		Description: body.Description,
		Key:         body.Key,
		Passphrase:  body.Passphrase,
		SessionMode: body.SessionMode,
	}, body.ClearPassphrase)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.d.Log.Info("远程主机已保存", "alias", alias, "path", path)
	s.publishRemoteView()
	// The note is part of the answer, not decoration. Without it the next sentence
	// a person writes is "why can't the agent use it yet".
	writeJSON(w, status, map[string]any{
		"alias": alias,
		"path":  path,
		"note": fmt.Sprintf("已写入 %s。页面、【测试连接】和 agent 的远程工具都立刻按新清单工作——"+
			"下一条消息就能用这台主机，不需要重启；只有已经开着的远程终端沿用旧连接。", path),
	})
}

func (s *Server) deleteRemoteHost(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	alias := r.PathValue("alias")
	path, removed, err := config.RemoveRemoteHost(alias)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !removed {
		if view := s.remoteViewCfg(); view != nil {
			if _, exists := view.Remote.Hosts[alias]; exists {
				// The entry is real but lives where this writer will not touch: a
				// hand-authored .jsonc whose comments are nobody's to discard, or a
				// project config. Saying which file beats pretending the row vanished.
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": fmt.Sprintf("主机 %q 来自手写配置或项目配置，不在本程序拥有的 %s 中 — 请手动编辑对应文件后重启", alias, path),
				})
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": fmt.Sprintf("没有名为 %q 的主机", alias),
		})
		return
	}
	s.d.Log.Info("远程主机已删除", "alias", alias, "path", path)
	s.publishRemoteView()
	writeJSON(w, http.StatusOK, map[string]any{
		"alias": alias,
		"path":  path,
		"note":  fmt.Sprintf("已从 %s 删除。已启动的远程终端不受影响；agent 工具的下一条命令起就找不到这台主机了，不需要重启。", path),
	})
}

// remoteSnapshotView is one kept copy with the decision it came from beside it. The row is
// what a person needs to choose: the command that was approved, when, and by which
// conversation. Whether the copy is still restorable is only known by reading it back, so
// the restore says so when it cannot.
type remoteSnapshotView struct {
	Hash        string    `json:"hash"`
	Host        string    `json:"host"`
	SessionID   string    `json:"sessionID"`
	ProjectID   string    `json:"projectID"`
	Command     string    `json:"command"`
	Decision    string    `json:"decision"`
	Note        string    `json:"note,omitempty"`
	TerminalID  string    `json:"terminalID,omitempty"`
	ExitCode    *int      `json:"exitCode,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	Restoreable bool      `json:"restoreable"`
}

func snapshotView(a core.Audit) remoteSnapshotView {
	_, command, _ := policy.SplitRemoteResource(a.Resource)
	return remoteSnapshotView{
		Hash:        a.SnapshotID,
		Host:        a.Host,
		SessionID:   a.SessionID,
		ProjectID:   a.ProjectID,
		Command:     command,
		Decision:    a.Decision,
		Note:        a.SnapshotNote,
		TerminalID:  a.TerminalID,
		ExitCode:    a.ExitCode,
		CreatedAt:   a.CreatedAt,
		Restoreable: policy.ValidHost(a.Host) && len(a.SnapshotID) == 64,
	}
}

func (s *Server) remoteSnapshots(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 200)
	if limit > 1000 {
		limit = 1000
	}
	list, err := s.d.Store.ListSnapshots(r.Context(), s.tenant(r), strings.TrimSpace(r.URL.Query().Get("host")), limit)
	if err != nil {
		s.fail(w, err)
		return
	}
	views := make([]remoteSnapshotView, 0, len(list))
	for _, a := range list {
		views = append(views, snapshotView(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": views})
}

// restoreRemoteSnapshot puts a machine back to the moment a copy was taken.
//
// It is the one route in this file that changes something, so it is weighed rather than
// merely authenticated. The approval a person gave covered the command they read, not the
// overwriting of everything that has happened since, so the answer has to be given again —
// through the conversation the write belongs to when it is live, because that is where a
// question can actually be asked and answered, or from the stored grants when it is not.
func (s *Server) restoreRemoteSnapshot(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	row, err := s.d.Store.SnapshotByHash(r.Context(), hash)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The copy is addressed by its contents, which are the same bytes in every tenant's
	// database. Without the trail row it belongs to, a handle is a way to reach another
	// project's machine.
	tenant := s.tenant(r)
	if tenant != "" && row.ProjectID != "" && row.ProjectID != tenant {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	if !policy.ValidHost(row.Host) {
		s.bad(w, fmt.Sprintf("the copy %s is not tied to a machine that can be named", shortHash(hash)))
		return
	}
	if s.d.Snapshots == nil {
		s.bad(w, "this runtime keeps no snapshots, so there is nothing to restore")
		return
	}

	callID := id.New("call")
	decision, err := s.gateRestore(r, row, callID)
	if err != nil {
		s.fail(w, err)
		return
	}
	switch decision {
	case core.DecisionOnce, core.DecisionAlways:
	default:
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": fmt.Sprintf("restoring %s on %s was not allowed", shortHash(hash), row.Host),
			"needs": map[string]string{
				"action":   policy.ActionRemoteRestore,
				"resource": policy.RemoteResource(row.Host, "*"),
			},
		})
		return
	}

	if err := tool.RestoreHost(r.Context(), s.d.Cfg, s.d.Snapshots, row.Host, hash); err != nil {
		s.recordRestoreOutcome(r, row.SessionID, callID, core.AuditOutcome{SnapshotID: hash, SnapshotNote: err.Error()})
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": err.Error(), "host": row.Host, "hash": hash,
		})
		return
	}
	zero := 0
	note := fmt.Sprintf("restored the copy taken before %s", clipForView(row.Resource, 120))
	s.recordRestoreOutcome(r, row.SessionID, callID,
		core.AuditOutcome{ExitCode: &zero, SnapshotID: hash, SnapshotNote: note})
	writeJSON(w, http.StatusOK, map[string]any{
		"restored": hash, "host": row.Host, "sessionID": row.SessionID,
		"decision": string(decision), "note": note,
	})
}

// gateRestore puts a restore in front of the permission layer. The call id is the
// handler's rather than a tool call's: the row this writes is finished by
// recordRestoreOutcome below, which is the same arrangement a turn's tool call has with
// the engine, so a trail read afterwards shows one line saying who allowed it and whether
// the bytes went back.
func (s *Server) gateRestore(r *http.Request, row core.Audit, callID string) (core.Decision, error) {
	check := core.PermissionCheck{
		Action:    policy.ActionRemoteRestore,
		Resources: []string{policy.RemoteResource(row.Host, "restore "+row.SnapshotID)},
		Title: fmt.Sprintf("restore %s on %s — putting back the copy taken before: %s",
			shortHash(row.SnapshotID), row.Host, clipForView(row.Resource, 120)),
		CallID: callID,
	}
	if a, err := s.d.Sessions.Get(r.Context(), row.SessionID); err == nil {
		return a.Ask(r.Context(), check)
	}
	// The conversation that made this copy is not loaded, so there is nobody to ask and
	// nothing that could answer later. The grant has to be one already given: an approval
	// for this action on this machine, held by this project.
	if row.ProjectID == "" {
		return core.DecisionReject, errors.New("the copy belongs to no project, so an approval for restoring it cannot be found")
	}
	approvals, err := s.d.Store.ListApprovals(r.Context(), row.ProjectID)
	if err != nil {
		return core.DecisionReject, err
	}
	for _, ap := range approvals {
		if ap.Action != policy.ActionRemoteRestore {
			continue
		}
		if ap.Resource == "*" || ap.Resource == row.Host || ap.Resource == policy.RemoteResource(row.Host, "*") {
			s.recordRestoreDecision(r, row, check, core.DecisionOnce, "client")
			return core.DecisionOnce, nil
		}
	}
	s.recordRestoreDecision(r, row, check, core.DecisionReject, "policy")
	return core.DecisionReject, nil
}

// recordRestoreDecision writes the row the conversation's own gate would have written, for
// the case where there is no conversation left to write it.
func (s *Server) recordRestoreDecision(r *http.Request, row core.Audit, check core.PermissionCheck, d core.Decision, origin string) {
	ctx, cancel := auditContext(r.Context())
	defer cancel()
	audit := core.Audit{
		ID:        id.New("aud"),
		ProjectID: row.ProjectID,
		SessionID: restoreSessionKey(row.SessionID),
		Action:    check.Action,
		Resource:  strings.Join(check.Resources, " "),
		Host:      row.Host,
		Decision:  string(d),
		Origin:    origin,
		CallID:    check.CallID,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.d.Store.SaveAudit(ctx, audit); err != nil && s.d.Log != nil {
		s.d.Log.Warn("audit: could not record a restore decision", "host", row.Host, "err", err)
	}
}

func (s *Server) recordRestoreOutcome(r *http.Request, sessionID, callID string, o core.AuditOutcome) {
	ctx, cancel := auditContext(r.Context())
	defer cancel()
	if err := s.d.Store.SetAuditOutcome(ctx, restoreSessionKey(sessionID), callID, o); err != nil {
		if a, err2 := s.d.Sessions.Get(r.Context(), sessionID); err2 == nil {
			a.RecordAuditOutcome(r.Context(), callID, o)
			return
		}
		if s.d.Log != nil {
			s.d.Log.Warn("audit: could not record what a restore did", "call", callID, "err", err)
		}
	}
}

// restoreSessionKey keeps an outcome attached to the row that recorded it. A copy taken by
// a conversation with no session id — a library call, a front door that never named one —
// still needs its trail row to be findable, and the column that says who did it cannot be
// the empty string two such rows would share.
func restoreSessionKey(sid string) string {
	if strings.TrimSpace(sid) == "" {
		return httpTerminalScope
	}
	return sid
}

func shortHash(h string) string {
	h = strings.TrimSpace(h)
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func clipForView(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// auditContext keeps a trail row writable after the request that asked for it is gone: a
// restore that succeeded is recorded even when the client closed the connection the moment
// it saw the answer.
func auditContext(ctx context.Context) (context.Context, func()) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
