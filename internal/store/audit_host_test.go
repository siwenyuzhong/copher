package store

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// Remote commands are the one exception to "a plain allow is not worth a row", and
// the trail is only a trail if the question "what has been done to prod-web" has an
// answer. These are the two readers of that column.

func remoteAudit(id, project, host, action string, at time.Time) core.Audit {
	a := audit(id, project, action, at)
	a.Host = host
	a.Resource = host + ":systemctl restart nginx"
	return a
}

func TestAuditKeepsTheHostItWasGiven(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveAudit(ctx, remoteAudit("aud_1", "prj_a", "  prod-web  ", "shell_remote", time.Now())); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// The name is a machine, and a machine's name does not have leading spaces.
	if list[0].Host != "prod-web" {
		t.Fatalf("host = %q, want the trimmed name", list[0].Host)
	}
}

func TestListAuditHostReadsOneMachine(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	rows := []core.Audit{
		audit("aud_local", "prj_a", "edit", base),
		remoteAudit("aud_prod_1", "prj_a", "prod-web", "shell_remote", base.Add(time.Minute)),
		remoteAudit("aud_prod_2", "prj_a", "prod-web", "shell_remote_read", base.Add(2*time.Minute)),
		remoteAudit("aud_stage", "prj_a", "staging", "shell_remote", base.Add(3*time.Minute)),
		remoteAudit("aud_other_tenant", "prj_b", "prod-web", "shell_remote", base.Add(4*time.Minute)),
	}
	for _, a := range rows {
		if err := st.SaveAudit(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	prod, err := st.ListAuditHost(ctx, "prj_a", "prod-web", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(prod) != 2 || prod[0].ID != "aud_prod_2" {
		t.Fatalf("prod-web trail = %+v, want its two rows newest first", prod)
	}
	for _, a := range prod {
		if a.Host != "prod-web" {
			t.Fatalf("another machine leaked into the host trail: %+v", a)
		}
	}

	// No host named is the other question: everything done on a server, and no local
	// rows, which is what makes the remote trail auditable at all.
	every, err := st.ListAuditHost(ctx, "prj_a", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(every) != 3 {
		t.Fatalf("remote trail = %+v, want the three server rows and no local one", every)
	}
	for _, a := range every {
		if a.Host == "" {
			t.Fatalf("a local row answered for a server: %+v", a)
		}
	}

	// A tenant's key still cannot read another tenant's servers.
	other, err := st.ListAuditHost(ctx, "prj_b", "prod-web", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other[0].ID != "aud_other_tenant" {
		t.Fatalf("prj_b trail = %+v, want only its own row", other)
	}

	// The local view is unchanged by any of this: it is the whole trail, hosts
	// included.
	all, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("ListAudit = %d rows, %v; want the four of this project", len(all), err)
	}
}

// A limit is a page of one machine's history, not a sample of the whole trail: the
// rows a caller is not shown are the older ones on that same host.
func TestListAuditHostPagesOneMachineOnly(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		if err := st.SaveAudit(ctx, remoteAudit("aud_prod_"+string(rune('0'+i)), "prj_a", "prod-web", "shell_remote", at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveAudit(ctx, remoteAudit("aud_stage", "prj_a", "staging", "shell_remote", base)); err != nil {
		t.Fatal(err)
	}
	page, err := st.ListAuditHost(ctx, "prj_a", "prod-web", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("page = %+v, want two rows", page)
	}
	for _, a := range page {
		if a.Host != "prod-web" {
			t.Fatalf("the paging read across machines: %+v", a)
		}
	}
}
