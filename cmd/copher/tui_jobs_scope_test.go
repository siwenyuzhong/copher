package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// One database holds the schedule of every workspace that has ever written to it, and
// a job belongs to a project — the directory it was created in — the same way a
// session does. The listing used to print this process's lease stamp ("本机
// host-pid") in the place where the filter's name belongs, so a terminal in one
// directory and a desktop in another both believed the schedule was per machine and
// each saw the other's jobs as missing. The header now names the directory it
// filtered on, `/jobs list all` drops the filter and tags every row with where it
// works, and a job made elsewhere is still reachable by id — the verbs act on ids,
// not on partitions.
func TestJobsListingNamesTheWorkspaceItFilteredOn(t *testing.T) {
	m := overlayModel(t)
	ctx := context.Background()
	m.app.Cfg.Root = "/home/me/notes"
	m.app.Cfg.Project = "prj_notes"

	m.jobsArgs("create 0 9 * * * 生成当天的速览")
	home, err := m.app.Jobs.List(ctx, "prj_notes")
	if err != nil || len(home) != 1 {
		t.Fatalf("the workspace's own schedule = %+v (%v)", home, err)
	}
	if home[0].Workdir == "" {
		t.Fatal("a job made here has to record the directory it fires in, or no listing can say where it belongs")
	}

	far, err := m.app.Jobs.Create(ctx, core.Job{
		Cron: "0 8 * * *", Prompt: "另一个工作区的日报", ProjectID: "prj_elsewhere", Workdir: "/home/me/other",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// The default listing is this workspace's, and it says so in the header — the
	// sentence that used to be a hostname.
	m.jobsArgs("list")
	own := m.messages[len(m.messages)-1].body
	if !strings.Contains(own, "工作区 /home/me/notes") {
		t.Fatalf("the listing does not say which directory it filtered on: %q", own)
	}
	if !strings.Contains(own, home[0].ID) {
		t.Fatalf("this workspace's job is missing: %q", own)
	}
	if strings.Contains(own, far.ID) {
		t.Fatalf("the filtered listing showed another workspace's job: %q", own)
	}

	// `list all` is the other window's schedule in the same view, and each row says
	// where it works: two rows with the same shape are only told apart by that.
	m.jobsArgs("list all")
	every := m.messages[len(m.messages)-1].body
	for _, want := range []string{home[0].ID, far.ID, "@/home/me/other", "全部工作区 · 2 个"} {
		if !strings.Contains(every, want) {
			t.Fatalf("the unfiltered listing is missing %q:\n%s", want, every)
		}
	}

	// An empty schedule here does not mean an empty schedule: saying only "还没有"
	// is how a person concludes the other window lost their jobs.
	m.jobsArgs("delete " + home[0].ID)
	m.jobsArgs("list")
	if !strings.Contains(m.status.text, "其他工作区有 1 条") || !strings.Contains(m.status.text, "list all") {
		t.Fatalf("the empty listing hid the rest of the schedule: %q", m.status.text)
	}

	// Pausing a job from another workspace by prefix is the point of the id hints
	// reaching past this project: the verb was never partitioned, only the listing.
	m.jobsArgs("pause " + far.ID[:12])
	if !strings.Contains(m.status.text, "已停用") || !strings.Contains(m.status.text, far.ID) {
		t.Fatalf("a foreign job's prefix did not resolve: %q", m.status.text)
	}
	if j, err := m.app.Store.GetJob(ctx, far.ID); err != nil || j.Enabled {
		t.Fatalf("the pause did not take: %+v (%v)", j, err)
	}

	// A verb with no id prints the schedule to choose from, and when this workspace
	// has none it prints the rows that are somewhere else, tagged, rather than a
	// bare "（空）" over a database that does have jobs.
	m.jobsArgs("pause")
	hint := m.messages[len(m.messages)-1].body
	if !strings.Contains(hint, far.ID) || !strings.Contains(hint, "@/home/me/other") {
		t.Fatalf("the id hint gave up on another workspace's schedule:\n%s", hint)
	}
}
