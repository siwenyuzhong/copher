package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"copher/internal/config"
)

// The panel writes the one file the TUI also writes — the user-level JSON config
// that /connect produces — so both interfaces add and remove the same entries, and
// neither has to learn a second storage format. What that means out loud: a model
// defined in a hand-authored .jsonc, in a project config, or through an environment
// variable cannot be deleted from here, because rewriting those would destroy
// comments the user wrote on purpose.

// providerIDPattern is the shape a provider id may take: it becomes a JSON object
// key and the first half of every model ref, so a slash or a leading punctuation
// mark would make a ref nobody can parse back.
var providerIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// addModelBody is the four-field form. The API key is accepted here and nowhere
// else: it is sealed on the way to the file and never written to a log or a response.
type addModelBody struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"baseURL"`
	APIKey   string `json:"apiKey"`
	Model    string `json:"model"`
}

func (s *Server) addModel(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	var in addModelBody
	if !s.decode(w, r, &in) {
		return
	}
	pid := strings.ToLower(strings.TrimSpace(in.Provider))
	modelID := strings.TrimSpace(in.Model)
	baseURL := strings.TrimSpace(in.BaseURL)
	if !providerIDPattern.MatchString(pid) {
		s.bad(w, "provider 名称只能是字母、数字、点、下划线和短横线，以字母或数字开头，最长 32 个字符")
		return
	}
	if pid == config.OfflineProviderID {
		s.bad(w, "provider 名称 fake 是内置的离线 provider，不能占用")
		return
	}
	if err := validModelID(modelID); err != nil {
		s.bad(w, err.Error())
		return
	}
	if err := validBaseURL(baseURL); err != nil {
		s.bad(w, err.Error())
		return
	}
	kind, configured, err := config.GlobalProviderKind(pid)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The writer replaces the whole provider entry, keeping only its model list, so
	// taking over an entry that speaks another protocol would quietly drop whatever
	// that protocol needs (its key source, its headers) and leave a broken provider
	// behind. Refuse and say which one it is.
	if configured && kind != "" && kind != "openai-compatible" {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("provider %q 在全局配置里是 %s 类型，这里只能编辑 openai-compatible 的条目，请手动修改配置文件", pid, kind),
		})
		return
	}
	key := strings.TrimSpace(in.APIKey)

	path, err := config.SaveProvider(s.d.StateDir, pid, baseURL, key, modelID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.d.Log.Info("模型已新增", "provider", pid, "model", modelID, "path", path, "key", key != "")

	ref := pid + "/" + modelID
	s.finish(w, http.StatusCreated, ref, path, s.reloadCatalog(), "")
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	pid, modelID, ok := strings.Cut(ref, "/")
	if !ok || pid == "" || modelID == "" {
		s.bad(w, "ref 需要是 provider/model 的形式")
		return
	}
	// Two guards, both about the config this process is still running on. The
	// catalog is hot-reloaded but cfg.Model, which the session creation path reads,
	// is not, so deleting the default would leave every 新建会话 pointing at a model
	// that no longer resolves. A turn in flight re-reads its model per call, so it
	// would strand itself mid-conversation.
	if ref == s.d.Cfg.Model {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("默认模型 %s 不可删除 — 先在配置里换一个默认模型", ref),
		})
		return
	}
	for _, busy := range s.d.Sessions.BusyModels() {
		if busy == ref {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": fmt.Sprintf("%s 正在被一个运行中的任务使用 — 等这一轮结束再删除", ref),
			})
			return
		}
	}

	path, removed, err := config.RemoveModel(pid, modelID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !removed {
		// Spelled out rather than reported as a success: the model stays in the
		// catalog, and the user needs to know which file to open.
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("%s 不在全局配置 %s 中 — 来自 .jsonc、项目配置或环境变量，请手动删除后重启", ref, path),
		})
		return
	}
	s.d.Log.Info("模型已删除", "ref", ref, "path", path)
	s.finish(w, http.StatusOK, ref, path, s.reloadCatalog(), shadowNote(s.d.Cfg.Workdir, pid, modelID))
}

// finish answers a mutation with the catalog as this process now sees it. A write
// that landed but could not be reloaded is reported as 2xx with the reason attached:
// the config is saved, which is what was asked for, and pretending otherwise would
// tell the user to try again and write it twice. A warning is something the write did
// not accomplish on its own, said with the success it earned.
func (s *Server) finish(w http.ResponseWriter, status int, ref, path string, reloadErr error, warning string) {
	body := map[string]any{
		"ref":    ref,
		"path":   path,
		"models": s.d.Providers.VisibleModels(),
	}
	if reloadErr != nil {
		body["reloadError"] = fmt.Sprintf("已写入 %s，但模型列表没有热更新：%v — 重启后生效", path, reloadErr)
	}
	if warning != "" {
		body["warning"] = warning
	}
	writeJSON(w, status, body)
}

// shadowNote names the file a delete from the config this program owns did not delete
// from. The reloaded catalog would show the model back on the list either way; this is
// the part that says why, and which file to open.
func shadowNote(workdir, pid, modelID string) string {
	path, found := config.ShadowedByJSONC(workdir, pid, modelID)
	if !found {
		return ""
	}
	return fmt.Sprintf("已从全局配置删除，但 %s 里也定义了 %s/%s — 下次加载会从那一份合并回来，请在该文件里删除",
		path, pid, modelID)
}

// reloadCatalog reads the configuration again and hands the provider registry the
// result. It builds a *new* config instead of editing the one every other service
// holds a pointer to: cfg.Providers is read concurrently by the config endpoint and
// by auth, and writing the same map from here is a panic rather than a race. The
// price is that this process keeps answering with the old defaults — which is why
// the delete guard above refuses anything that would make those defaults wrong.
func (s *Server) reloadCatalog() error {
	cfg2, err := config.Load(s.d.Cfg.Workdir)
	if err != nil {
		return fmt.Errorf("读取配置失败: %w", err)
	}
	if s.d.Secrets != nil {
		// A secret this machine cannot unlock is emptied and reported, not a failed
		// reload: the file was written before this ran, and refusing to reread it would
		// leave the server answering with a catalog the disk no longer has.
		for _, problem := range cfg2.OpenSecrets(s.d.Secrets) {
			s.d.Log.Warn("a sealed secret cannot be unlocked with this machine's key; it is treated as not configured",
				"problem", problem)
		}
	}
	if err := s.d.Providers.Reload(cfg2); err != nil {
		return fmt.Errorf("重建 provider 失败: %w", err)
	}
	return nil
}

// ownerOnly keeps the catalog-writable routes on the master token. A scoped key
// could point a provider's baseURL at a server of its owner's choosing, and every
// later session in that project would send its prompts there — that is a way out of
// the machine, not an ordinary write.
func (s *Server) ownerOnly(w http.ResponseWriter, r *http.Request) bool {
	if sc := scopeOf(r); sc.project != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": fmt.Sprintf("只有主令牌能修改模型列表：这个 key 只属于项目 %q", sc.project),
		})
		return false
	}
	return true
}

// validModelID checks the model half of a ref. Slashes are allowed here — vendor
// catalogs name models like "anthropic/claude-3.5" — because a ref is split at its
// first slash only (config.ModelRef, the delete route, the panel's grouping), and
// the provider half cannot contain one (providerIDPattern), so the split always
// recovers exactly this id.
func validModelID(id string) error {
	switch {
	case id == "":
		return fmt.Errorf("model 名称不能为空")
	case len(id) > 128:
		return fmt.Errorf("model 名称过长（最多 128 个字符）")
	case strings.IndexFunc(id, unicode.IsSpace) >= 0:
		return fmt.Errorf("model 名称不能包含空格")
	}
	return nil
}

// validBaseURL insists on a scheme and a host. An empty baseURL is not rejected as
// empty-but-fine, because the provider that gets built from it would silently talk
// to api.openai.com.
func validBaseURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("baseURL 不能为空")
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return fmt.Errorf("baseURL 需要以 http:// 或 https:// 开头")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("baseURL 不是一个可用的地址")
	}
	return nil
}
