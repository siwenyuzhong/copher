package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"copher/internal/config"
	"copher/internal/secret"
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

// addModelBody is the addition form. The API key is accepted here and nowhere
// else: it is sealed on the way to the file and never written to a log or a
// response. reasoningEffort pins the thinking level ("" = provider default).
// Vision is a pointer for the same reason ReasoningEffort is: absent leaves whatever
// the file (and the published table behind it) already answers, while an explicit
// false is a model the operator knows is blind.
type addModelBody struct {
	Provider        string  `json:"provider"`
	BaseURL         string  `json:"baseURL"`
	APIKey          string  `json:"apiKey"`
	Model           string  `json:"model"`
	ReasoningEffort string  `json:"reasoningEffort"`
	Vision          *bool   `json:"vision"`
	Proxy           *string `json:"proxy"`
	// Context is the context window override. nil leaves the auto-detection
	// alone, a positive value overrides it, and an explicit 0 clears a written
	// override so the catalog answers with its published table again.
	Context *int `json:"context"`
}

// updateModelBody carries the edit form. ReasoningEffort is a pointer so an absent
// field leaves the thinking settings alone while an explicit "" clears the pin —
// a client that never learned the field must not silently unpin a model.
type updateModelBody struct {
	Provider        string  `json:"provider"`
	NewProvider     string  `json:"newProvider"`
	OldModelID      string  `json:"oldModel"`
	BaseURL         string  `json:"baseURL"`
	APIKey          string  `json:"apiKey"`
	NewModelID      string  `json:"model"`
	ReasoningEffort *string `json:"reasoningEffort"`
	Vision          *bool   `json:"vision"`
	Proxy           *string `json:"proxy"`
	Context         *int    `json:"context"`
}

// reasoningEffortOrBad normalizes the effort field and answers the request itself
// when the value is outside the ladder every surface shares.
func (s *Server) reasoningEffortOrBad(w http.ResponseWriter, raw string) (string, bool) {
	effort, ok := config.NormalizeReasoningEffort(raw)
	if !ok {
		s.bad(w, "思考强度只支持 off/minimal/low/medium/high（留空用模型默认）")
		return "", false
	}
	return effort, true
}

// validContextWindow checks a manually supplied window before it reaches the
// file: a negative or absurd value would be written and then make every
// compaction decision against a nonsense number.
func validContextWindow(raw *int) error {
	if raw == nil {
		return nil
	}
	if *raw < 0 || *raw > 100_000_000 {
		return fmt.Errorf("context 窗口需在 0–100000000 之间（留空自动识别）")
	}
	return nil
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
	kind, existingBaseURL, configured, err := config.GlobalProviderSettings(pid)
	if err != nil {
		s.fail(w, err)
		return
	}
	if baseURL == "" {
		if !configured {
			s.bad(w, "新增 provider 时必须填写 Base URL；已有 provider 可留空沿用原配置")
			return
		}
		baseURL = existingBaseURL
	}
	if err := validBaseURL(baseURL); err != nil {
		s.bad(w, err.Error())
		return
	}
	// Taking over an entry that speaks another protocol would quietly drop whatever
	// that protocol needs (its key source, its headers) and leave a broken provider
	// behind. Refuse and say which one it is.
	if configured && kind != "" && kind != "openai-compatible" {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("provider %q 在全局配置里是 %s 类型，这里只能编辑 openai-compatible 的条目，请手动修改配置文件", pid, kind),
		})
		return
	}
	key := strings.TrimSpace(in.APIKey)
	effort, ok := s.reasoningEffortOrBad(w, in.ReasoningEffort)
	if !ok {
		return
	}
	if in.Proxy != nil {
		if err := validProxy(*in.Proxy); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	if err := validContextWindow(in.Context); err != nil {
		s.bad(w, err.Error())
		return
	}

	path, err := config.SaveProvider(s.d.StateDir, pid, baseURL, key, modelID, effort, in.Vision, in.Context, in.Proxy)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.d.Log.Info("模型已新增", "provider", pid, "model", modelID, "path", path, "key", key != "", "effort", effort)

	ref := pid + "/" + modelID
	s.finish(w, http.StatusCreated, ref, path, s.reloadCatalog(), "")
}

// updateModel edits an existing model that was added through this same global
// config file. It can change the model id, the provider it belongs to, the baseURL
// and the API key. A model defined in a hand-authored .jsonc or a project config
// cannot be edited here — the same guard as delete, for the same reason.
func (s *Server) updateModel(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	var in updateModelBody
	if !s.decode(w, r, &in) {
		return
	}
	pid := strings.ToLower(strings.TrimSpace(in.Provider))
	npid := strings.ToLower(strings.TrimSpace(in.NewProvider))
	if npid == "" {
		npid = pid
	}
	oldModelID := strings.TrimSpace(in.OldModelID)
	newModelID := strings.TrimSpace(in.NewModelID)
	baseURL := strings.TrimSpace(in.BaseURL)
	for _, p := range []string{pid, npid} {
		if !providerIDPattern.MatchString(p) {
			s.bad(w, "provider 名称只能是字母、数字、点、下划线和短横线，以字母或数字开头，最长 32 个字符")
			return
		}
		if p == config.OfflineProviderID {
			s.bad(w, "provider 名称 fake 是内置的离线 provider，不能占用")
			return
		}
	}
	if oldModelID == "" {
		s.bad(w, "oldModel 不能为空")
		return
	}
	if err := validModelID(newModelID); err != nil {
		s.bad(w, err.Error())
		return
	}
	// Only validate the baseURL when the caller actually sends one; an empty
	// baseURL means "leave it as it is", not "clear it".
	if baseURL != "" {
		if err := validBaseURL(baseURL); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	// Same kind guard as addModel: replacing a provider entry that speaks another
	// protocol would drop whatever that protocol needs. The move target gets the
	// same check — a model cannot be moved into an entry this writer may not rewrite.
	for _, p := range []string{pid, npid} {
		kind, configured, err := config.GlobalProviderKind(p)
		if err != nil {
			s.fail(w, err)
			return
		}
		if configured && kind != "" && kind != "openai-compatible" {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": fmt.Sprintf("provider %q 在全局配置里是 %s 类型，这里只能编辑 openai-compatible 的条目，请手动修改配置文件", p, kind),
			})
			return
		}
	}
	// A ref change strands the same readers a delete would: cfg.Model is not
	// hot-reloaded, and a turn in flight re-reads its model per call. Editing only
	// the baseURL or the key keeps the ref valid, so those stay allowed.
	oldRef := pid + "/" + oldModelID
	newRef := npid + "/" + newModelID
	if newRef != oldRef {
		if oldRef == s.d.Cfg.Model {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": fmt.Sprintf("默认模型 %s 不可改名或更换 provider — 先在配置里换一个默认模型", oldRef),
			})
			return
		}
		for _, busy := range s.d.Sessions.BusyModels() {
			if busy == oldRef {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": fmt.Sprintf("%s 正在被一个运行中的任务使用 — 等这一轮结束再编辑", oldRef),
				})
				return
			}
		}
	}
	key := strings.TrimSpace(in.APIKey)
	var effort *string
	if in.ReasoningEffort != nil {
		normalized, ok := s.reasoningEffortOrBad(w, *in.ReasoningEffort)
		if !ok {
			return
		}
		effort = &normalized
	}
	if in.Proxy != nil {
		if err := validProxy(*in.Proxy); err != nil {
			s.bad(w, err.Error())
			return
		}
	}
	if err := validContextWindow(in.Context); err != nil {
		s.bad(w, err.Error())
		return
	}

	path, updated, err := config.UpdateModel(s.d.StateDir, pid, oldModelID, npid, baseURL, key, newModelID, effort, in.Vision, in.Context, in.Proxy)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !updated {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("%s/%s 不在全局配置 %s 中 — 来自 .jsonc、项目配置或环境变量，请手动编辑后重启", pid, oldModelID, path),
		})
		return
	}
	s.d.Log.Info("模型已编辑", "provider", pid, "newProvider", npid, "oldModel", oldModelID, "newModel", newModelID, "path", path, "key", key != "")

	s.finish(w, http.StatusOK, newRef, path, s.reloadCatalog(), "")
}

// modelDetail answers the edit form's prefill: the provider-level baseURL and the
// API key in plaintext, read from the one file the editor writes. Owner-only for the
// same reason the mutations are — a scoped key must not be able to read a provider's
// key out of this process. A key this machine cannot unlock comes back empty, which
// the form reads as "ask for it again", never as ciphertext.
func (s *Server) modelDetail(w http.ResponseWriter, r *http.Request) {
	if !s.ownerOnly(w, r) {
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	pid, modelID, ok := strings.Cut(ref, "/")
	if !ok || pid == "" || modelID == "" {
		s.bad(w, "ref 需要是 provider/model 的形式")
		return
	}
	m, found, path, err := config.GlobalModelEntry(pid, modelID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !found {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("%s 不在全局配置 %s 中 — 来自 .jsonc、项目配置或环境变量，请手动编辑后重启", ref, path),
		})
		return
	}
	apiKey := m.APIKey
	if secret.Sealed(apiKey) {
		plain := ""
		if s.d.Secrets != nil {
			if opened, err := s.d.Secrets.Open(apiKey); err == nil {
				plain = opened
			} else {
				s.d.Log.Warn("模型详情里的 apiKey 无法解密，按未配置返回", "provider", pid, "err", err)
			}
		}
		apiKey = plain
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":        pid,
		"model":           modelID,
		"baseURL":         m.BaseURL,
		"apiKey":          apiKey,
		"proxy":           m.Proxy,
		"reasoning":       m.Reasoning,
		"reasoningEffort": m.ReasoningEffort,
		// The file's own answer, so a form that sends it back cannot turn a model
		// the table publishes as multimodal into a blind one by accident.
		"vision": m.Vision,
		// nil when the file never wrote a window: the form reads that as
		// auto-detect rather than zero.
		"context": m.Context,
		"path":   path,
	})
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

// validProxy checks a provider's proxy before it reaches the file: an unparsable one
// would otherwise be written and then fail every reload, leaving the panel with a
// saved-looking entry that cannot build a client. Empty is fine — it clears the field.
func validProxy(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("代理地址需要像 http://127.0.0.1:7897 或 socks5://127.0.0.1:1080 这样")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
		return nil
	}
	return fmt.Errorf("代理只支持 http、https 或 socks5，收到的是 %q", u.Scheme)
}
