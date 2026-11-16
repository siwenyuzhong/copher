package main

import (
	"context"
	"strings"
	"testing"
)

// The verbs that act on one job must be usable without transcribing a
// 26-character id, and an empty or ambiguous argument must answer with the
// schedule rather than acting on a guess or shrugging.
func TestJobsVerbsResolveIDPrefix(t *testing.T) {
	m := overlayModel(t)
	ctx := context.Background()
	m.jobsArgs("create */10 * * * * 提醒我查看天气")
	jobs, err := m.app.Jobs.List(ctx, m.app.Cfg.Project)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("create left %d jobs (%v)", len(jobs), err)
	}
	id := jobs[0].ID

	m.jobsArgs("delete " + id[:9])
	if !strings.Contains(m.status.text, "已删除") {
		t.Fatalf("delete by prefix did not confirm: %q", m.status.text)
	}
	if jobs, _ = m.app.Jobs.List(ctx, m.app.Cfg.Project); len(jobs) != 0 {
		t.Fatalf("the job survived a prefix delete: %+v", jobs)
	}

	// Two jobs whose ids share the leading "job_" — a bare prefix must pick none.
	m.jobsArgs("create */10 * * * * 提醒喝水")
	m.jobsArgs("create */20 * * * * 提醒看报")
	m.jobsArgs("delete job")
	if jobs, _ = m.app.Jobs.List(ctx, m.app.Cfg.Project); len(jobs) != 2 {
		t.Fatalf("an ambiguous prefix deleted anyway: %+v", jobs)
	}
	if last := m.messages[len(m.messages)-1].body; !strings.Contains(last, "同时指向") {
		t.Fatalf("the ambiguity report is missing: %q", last)
	}

	// An empty argument lists the schedule instead of touching it.
	m.jobsArgs("pause")
	if jobs, _ = m.app.Jobs.List(ctx, m.app.Cfg.Project); len(jobs) != 2 {
		t.Fatalf("pause with no id changed the schedule: %+v", jobs)
	}
	for _, j := range jobs {
		if !j.Enabled {
			t.Fatalf("pause without an id disabled %s", j.ID)
		}
	}
	if last := m.messages[len(m.messages)-1].body; !strings.Contains(last, "当前排期") {
		t.Fatalf("the empty-argument hint is missing: %q", last)
	}

	// A made-up id gets the friendly not-found, not a raw store error.
	m.jobsArgs("delete job_nosuchthing")
	if !strings.Contains(m.status.text, "找不到") {
		t.Fatalf("unknown id report = %q", m.status.text)
	}
}
