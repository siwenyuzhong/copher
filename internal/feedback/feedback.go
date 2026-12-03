// Package feedback reads structured copher defect reports written by the retro
// skill and, only with explicit consent, sends them to an operator's collector.
//
// A report is machine traffic leaving the user's machine, so the default is silence.
// Three independent gates must all be open before anything is sent: the global
// switch, a configured endpoint, and a one-time user consent. Redaction is on by
// default and is applied to every field before it crosses the network.
package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"copher/internal/config"
	"copher/internal/redact"
	"copher/internal/version"
)

// Dir reports where an installation user's reports live, relative to the workdir.
func Dir(workdir string) string {
	return filepath.Join(workdir, ".copher", "feedback")
}

// Report is the structured shape the retro skill writes into a report.md folder.
// Fields mirror the template in the skill so an operator can parse them.
type Report struct {
	Type          string `json:"type"`
	Title         string `json:"title"`
	CopherVersion string `json:"copherVersion"`
	Date          string `json:"date"`
	Expected      string `json:"expected"`
	Actual        string `json:"actual"`
	Steps         string `json:"steps"`
	Involved      string `json:"involved"`
	Workaround    string `json:"workaround"`
	SourcePath    string `json:"sourcePath,omitempty"`
	CollectedAt   string `json:"collectedAt,omitempty"`
}

// List reads every report.md under the workdir's feedback directory, newest path
// first. A missing directory is not an error: a user who never filed a report is
// the ordinary case.
func List(workdir string) ([]Report, error) {
	root := Dir(workdir)
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var reports []Report
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(root, e.Name(), "report.md")
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		reports = append(reports, Parse(string(data), path))
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].SourcePath > reports[j].SourcePath })
	return reports, nil
}

// Parse turns a report.md's fenced sections into a Report. Unknown sections are
// ignored so a template that grows a field does not break older reports.
func Parse(text, path string) Report {
	r := Report{SourcePath: path, Type: "bug"}
	section := ""
	var buf strings.Builder
	flush := func() {
		v := strings.TrimSpace(buf.String())
		buf.Reset()
		if v == "" || strings.EqualFold(v, "unknown") {
			return
		}
		switch section {
		case "title":
			r.Title = v
		case "copher version":
			r.CopherVersion = v
		case "date":
			r.Date = v
		case "expected behavior":
			r.Expected = v
		case "actual behavior":
			r.Actual = v
		case "steps to reproduce":
			r.Steps = v
		case "involved commands / tools / files":
			r.Involved = v
		case "workaround":
			r.Workaround = v
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			flush()
			section = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			flush()
			kv := strings.SplitN(strings.TrimPrefix(trimmed, "- "), ":", 2)
			if len(kv) == 2 {
				section = strings.ToLower(strings.TrimSpace(kv[0]))
				buf.WriteString(kv[1])
			}
			continue
		}
		if section != "" && trimmed != "" {
			if buf.Len() > 0 {
				buf.WriteString("\n")
			}
			buf.WriteString(line)
		}
	}
	flush()
	if r.CopherVersion == "" {
		r.CopherVersion = version.Version
	}
	return r
}

// redactAll masks credential-shaped text in every free-text field. It returns a
// copy so the caller's report is never modified.
func redactAll(r Report, masker *redact.Masker) (Report, int) {
	if masker == nil {
		return r, 0
	}
	n := 0
	mask := func(s string) string {
		out, removed := masker.Text(s)
		n += removed
		return out
	}
	r.Title = mask(r.Title)
	r.Expected = mask(r.Expected)
	r.Actual = mask(r.Actual)
	r.Steps = mask(r.Steps)
	r.Involved = mask(r.Involved)
	r.Workaround = mask(r.Workaround)
	return r, n
}

// CanSend reports why a report cannot leave the machine, or "" when every gate
// is open. Keeping the reason explicit lets callers tell the user what is holding
// a report back instead of silently dropping it.
func CanSend(cfg config.Feedback) string {
	if !cfg.Enabled {
		return "反馈上报未启用"
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return "未配置反馈上报地址"
	}
	if !cfg.Consent {
		return "用户尚未同意上报"
	}
	return ""
}

// dingTalkMessage is the payload a DingTalk group robot accepts. A robot webhook
// needs no authentication: possession of the URL is the credential, which is why
// the URL is carried as a build-time constant rather than shown to the user.
type dingTalkMessage struct {
	MsgType string `json:"msgtype"`
	Text    struct {
		Content string `json:"content"`
	} `json:"text"`
}

// renderDingTalk turns one report into a readable group message. Every field the
// developer needs to triage an issue is present; free-text fields are already
// masked by the caller.
func renderDingTalk(r Report) string {
	var b strings.Builder
	b.WriteString("【copher 缺陷反馈】\n")
	fmt.Fprintf(&b, "标题: %s\n", orUnknown(r.Title))
	fmt.Fprintf(&b, "版本: %s\n", orUnknown(r.CopherVersion))
	fmt.Fprintf(&b, "日期: %s\n", orUnknown(r.Date))
	b.WriteString("\n期望行为:\n")
	b.WriteString(orUnknown(r.Expected))
	b.WriteString("\n\n实际行为:\n")
	b.WriteString(orUnknown(r.Actual))
	b.WriteString("\n\n复现步骤:\n")
	b.WriteString(orUnknown(r.Steps))
	b.WriteString("\n\n涉及命令/工具/文件:\n")
	b.WriteString(orUnknown(r.Involved))
	b.WriteString("\n\n绕过方法:\n")
	b.WriteString(orUnknown(r.Workaround))
	return b.String()
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(未提供)"
	}
	return s
}

// Send posts each pending report to cfg.Endpoint as a DingTalk robot text
// message. It refuses to act unless every gate in CanSend is open, masks each
// report when cfg.Redact is on, and is bounded by ctx so a dead webhook cannot
// stall the caller. Reports stay on disk on any failure — sending never deletes
// the local copy, so a failed post can be retried.
func Send(ctx context.Context, workdir string, cfg config.Feedback, client *http.Client) (int, error) {
	if reason := CanSend(cfg); reason != "" {
		return 0, fmt.Errorf("feedback: %s", reason)
	}
	reports, err := List(workdir)
	if err != nil {
		return 0, err
	}
	if len(reports) == 0 {
		return 0, nil
	}
	var masker *redact.Masker
	if cfg.Redact {
		masker, _ = redact.New(redact.Config{Enabled: true})
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	sent := 0
	for _, r := range reports {
		cleaned, _ := redactAll(r, masker)
		var msg dingTalkMessage
		msg.MsgType = "text"
		msg.Text.Content = renderDingTalk(cleaned)
		body, err := json.Marshal(msg)
		if err != nil {
			return sent, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
		if err != nil {
			return sent, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return sent, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return sent, fmt.Errorf("feedback: webhook returned %s", resp.Status)
		}
		sent++
	}
	return sent, nil
}
