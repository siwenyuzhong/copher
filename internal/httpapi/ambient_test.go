package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/ambient"
	copherapp "copher/internal/app"
	"copher/internal/config"
)

func TestDeleteAmbientTaskEndpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "ambient-delete.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{
			{"id": "amb_failed", "mode": "wake", "sessionID": "ses_failed", "input": "failed fixture", "status": "error", "createdAt": now, "updatedAt": now},
			{"id": "amb_done", "mode": "wake", "sessionID": "ses_done", "input": "done fixture", "status": "done", "createdAt": now, "updatedAt": now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "secret", http: ts.Client()}

	res, data := c.do(http.MethodDelete, "/api/ambient/tasks/amb_failed", "secret", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete failed task -> %d: %s", res.StatusCode, data)
	}
	var report ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog", nil, &report)
	if len(report.Failed) != 0 || len(report.Completed) != 1 || report.Completed[0].ID != "amb_done" {
		t.Fatalf("report after deletion = %+v", report)
	}
	res, data = c.do(http.MethodDelete, "/api/ambient/tasks/amb_failed", "secret", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("repeat deletion -> %d: %s", res.StatusCode, data)
	}
}

func TestWakeWatchdogBriefOmitsOnlyTheFullResult(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "watchdog.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{{
			"id": "amb_done", "mode": "wake", "sessionID": "ses_done",
			"input": "fixture", "status": "done",
			"result": "# 完整结果\n正文", "resultBrief": "完整结果 正文",
			"createdAt": now, "updatedAt": now,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "secret", http: ts.Client()}

	var full ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog", nil, &full)
	if len(full.Completed) != 1 || full.Completed[0].Result != "# 完整结果\n正文" {
		t.Fatalf("full report = %+v", full)
	}
	var brief ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog?brief=1", nil, &brief)
	if len(brief.Completed) != 1 {
		t.Fatalf("brief report = %+v", brief)
	}
	if brief.Completed[0].Result != "" {
		t.Fatalf("brief response retained full result: %q", brief.Completed[0].Result)
	}
	if brief.Completed[0].ResultBrief != "完整结果 正文" {
		t.Fatalf("brief response lost summary: %q", brief.Completed[0].ResultBrief)
	}
}

// done=1 carries the whole finished history for the task centre, which groups it
// by 已完成 / 失败. brief=1 不能和它一起用：brief=1 会把终态任务的 Result 清空，
// 而任务中心按「有没有 result」判断可展开性，于是列表上那些成功记录既没有正文
// 也没有摘要，看起来就是丢了；壳早期没写 result/progress 的老任务同理。
func TestAllDoneKeepsCompletedBucket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "all-done.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{
			{"id": "amb_done", "mode": "wake", "sessionID": "ses_done", "input": "done fixture", "status": "done",
				"result": "# 完整结果\n正文", "resultBrief": "完整结果 正文", "createdAt": now, "updatedAt": now},
			{"id": "amb_failed", "mode": "wake", "sessionID": "ses_failed", "input": "failed fixture", "status": "error",
				"progress": "任务失败", "createdAt": now, "updatedAt": now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "[redacted assigned secret]"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "[redacted assigned secret]", http: ts.Client()}

	var report ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog?done=1", nil, &report)
	if len(report.Running) != 0 || len(report.Completed) != 1 || len(report.Failed) != 1 {
		t.Fatalf("done=1 report = %+v, want 1 completed + 1 failed and nothing running", report)
	}
	if report.Completed[0].ID != "amb_done" || report.Failed[0].ID != "amb_failed" {
		t.Fatalf("done=1 report kept the wrong buckets: %+v", report)
	}
	// 任务中心不带 brief=1，所以成功那条必须带得回全文与摘要：展开正文靠 Result，
	// 列表那一行靠 ResultBrief，缺一个这条就从视觉上消失了。
	if report.Completed[0].Result == "" || report.Completed[0].ResultBrief == "" {
		t.Fatalf("done=1 dropped the successful task's content: %+v", report.Completed[0])
	}
}

// 壳的唤醒哨兵取通知用 ?brief=1&scope=notice：它只从 completed / failed 里取，
// 状态 done 的通知一旦落到 running 就永远弹不出来，只剩 active 的被看到。
func TestNoticeBriefKeepsCompletedBucket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "notice.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{
			{"id": "ntc_done", "mode": "notice", "sessionID": "ses_ntc_done", "input": "done notice", "status": "done",
				"result": "# 完整结果\n正文", "resultBrief": "完整结果 正文", "createdAt": now, "updatedAt": now},
			{"id": "ntc_failed", "mode": "notice", "sessionID": "ses_ntc_failed", "input": "failed notice", "status": "error",
				"progress": "任务失败", "createdAt": now, "updatedAt": now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "[redacted assigned secret]"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "[redacted assigned secret]", http: ts.Client()}

	var notice ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog?brief=1&scope=notice", nil, &notice)
	if len(notice.Running) != 0 {
		t.Fatalf("brief=1&scope=notice put terminal notices in running: %+v", notice.Running)
	}
	if len(notice.Completed) != 1 || notice.Completed[0].ID != "ntc_done" {
		t.Fatalf("shell-shaped notice report lost the completed notice: %+v", notice)
	}
	if len(notice.Failed) != 1 || notice.Failed[0].ID != "ntc_failed" {
		t.Fatalf("shell-shaped notice report lost the failed notice: %+v", notice)
	}
	if notice.Completed[0].Result != "" || notice.Completed[0].ResultBrief == "" {
		t.Fatalf("brief=1 should keep the summary and drop the full result: %+v", notice.Completed[0])
	}
}

// 旧任务里 result 和 progress 可能都是空的：任务中心分组的正是这份 done=1 报告，
// 这种任务不能从列表里消失，否则成功记录只剩带摘要的那几条。
func TestAllDoneKeepsTasksWithoutSummary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "bare.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{
			{"id": "amb_bare", "mode": "wake", "sessionID": "ses_bare", "input": "旧任务", "status": "done",
				"createdAt": now, "updatedAt": now},
			{"id": "amb_failed", "mode": "wake", "sessionID": "ses_failed", "input": "failed fixture", "status": "error",
				"progress": "任务失败", "createdAt": now, "updatedAt": now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "[redacted assigned secret]"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "[redacted assigned secret]", http: ts.Client()}

	var report ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog?done=1", nil, &report)
	if len(report.Completed) != 1 || report.Completed[0].ID != "amb_bare" {
		t.Fatalf("a finished task without a summary dropped from the history: %+v", report)
	}
}
