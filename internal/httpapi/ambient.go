package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"copher/internal/ambient"
)

// ambientGuard answers with 503 when ambient modes were not constructed. The
// routes are always registered so a client can discover them, but a degraded
// server must say so rather than pretend a switch worked.
func (s *Server) ambientGuard(w http.ResponseWriter) bool {
	if s.d.Ambient == nil {
		http.Error(w, "ambient modes unavailable", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *Server) ambientState(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.d.Ambient.State())
}

func (s *Server) ambientSetMode(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	var body struct {
		Mode    string  `json:"mode"`
		Enabled *bool   `json:"enabled"`
		Model   *string `json:"model"`
		Hotkey  *string `json:"hotkey"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	body.Mode = strings.TrimSpace(body.Mode)
	if !ambient.IsMode(body.Mode) {
		s.bad(w, "mode must be wake")
		return
	}
	if body.Enabled == nil && body.Model == nil && body.Hotkey == nil {
		s.bad(w, "no fields to update")
		return
	}
	if err := s.d.Ambient.SetMode(body.Mode, body.Enabled, body.Model, body.Hotkey); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.d.Ambient.State())
}

func (s *Server) ambientJudge(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	var body struct {
		Text string `json:"text"`
		// Mode is optional for old clients. It selects which mode's task model
		// answers; empty falls back to the default model.
		Mode string `json:"mode"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		s.bad(w, "text is required")
		return
	}
	body.Mode = strings.TrimSpace(body.Mode)
	if body.Mode != "" && !ambient.IsMode(body.Mode) {
		s.bad(w, "mode must be wake")
		return
	}
	suggestion, err := s.d.Ambient.Judge(r.Context(), body.Mode, body.Text)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, suggestion)
}

func (s *Server) ambientCreateTask(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	var body struct {
		Mode  string `json:"mode"`
		Input string `json:"input"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if !ambient.IsMode(body.Mode) {
		s.bad(w, "mode must be wake")
		return
	}
	task, err := s.d.Ambient.CreateTask(r.Context(), body.Mode, body.Input)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) ambientTasks(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	s.d.Ambient.Reconcile()
	writeJSON(w, http.StatusOK, map[string]any{"tasks": s.d.Ambient.Tasks()})
}

func (s *Server) ambientDeleteTask(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	if err := s.d.Ambient.DeleteTask(r.PathValue("id")); err != nil {
		if errors.Is(err, ambient.ErrTaskRunning) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) ambientWakeWatchdog(w http.ResponseWriter, r *http.Request) {
	if !s.ambientGuard(w) {
		return
	}
	report := s.d.Ambient.WakeWatchdog(r.URL.Query().Get("scope"))
	// scope=batch 是「只看这一轮」：没有任务在跑时它就是全部。侧栏里的失败任务用它，
	// 停掉唤醒模式之后旧的成功记录不该混进当前这一轮。
	if r.URL.Query().Get("scope") == "batch" {
		report = s.d.Ambient.ScopeToBatch()
	}
	// done=1 是任务中心每一行都要的那份完整历史。用 scope=batch 去凑，只要有一个任务
	// 还在跑，它之前跑完的那些就全被切掉——人看到 4 条失败、几十条成功不翼而飞，
	// 而卡片上写的「N 项」又是另一个数，两个地方对不上。
	if r.URL.Query().Get("done") == "1" {
		report = s.d.Ambient.AllDone()
	}
	// 卡片只放得下一行摘要，完整结果要靠任务中心展开看；brief=1 是给卡片的，
	// 它要摘要，不该顺手把结果一起抹掉。
	//
	// 抹正文只发生在序列化之前：分桶由 WakeWatchdog / AllDone 按 Status 决定，
	// 与 Result 是否为空无关，所以这里动 Result 不会让任何一条换组。Tasks() 给的是
	// 副本，抹掉也不影响 Manager 里的记录。
	brief := r.URL.Query().Get("brief") == "1"
	if brief {
		for _, tasks := range [][]*ambient.Task{report.Running, report.Completed, report.Failed} {
			for _, task := range tasks {
				task.Result = ""
			}
		}
	}
	writeJSON(w, http.StatusOK, report)
}
