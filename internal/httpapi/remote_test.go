package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/remotesnap"
)

// The outside doors to the servers: the inventory a page reads before it offers a
// terminal, the reach test a person presses, and the copies a write left behind with the
// one route that puts a machine back.
//
// Two things are checked in every test here. Nothing a listing says may name the
// passphrase it was configured with, and nothing that changes a server may run without a
// decision being weighed and recorded.

// remoteAPI is the app behind a test server plus the fake ssh the hosts are reached with.
type remoteAPI struct {
	*jobAPI
	dir string
	// argv is where the fake records what it was asked to run, one invocation per line.
	argv string
}

// fakeSSH writes a program that answers like an ssh that got through: it records the
// arguments it was handed, prints the lines named, and exits zero.
func fakeSSH(t *testing.T, dir, output string) (bin, argv string) {
	t.Helper()
	argv = filepath.Join(dir, "argv.log")
	bin = filepath.Join(dir, "ssh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + argv + "\n"
	for _, line := range strings.Split(output, "\n") {
		body += "echo '" + line + "'\n"
	}
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argv
}

func newRemoteAPI(t *testing.T, mutate func(*config.Config)) *remoteAPI {
	t.Helper()
	dir := t.TempDir()
	bin, argv := fakeSSH(t, dir, "Linux")
	a := &remoteAPI{
		jobAPI: newJobAPI(t, func(cfg *config.Config) {
			cfg.Remote.SSHBin = bin
			cfg.Remote.Hosts = map[string]config.RemoteHost{
				"prod-web": {
					Address: "10.0.0.8", User: "deploy", Env: "prod",
					Key: filepath.Join(dir, "id_ed25519"), Passphrase: "correct horse",
				},
				"lab-box": {Env: "lab", SessionMode: "raw"},
			}
			cfg.Remote.Snapshot = "auto"
			cfg.Remote.HostAuditLog = true
			cfg.Remote.AuditLogPath = "/var/log/copher-audit.log"
			if mutate != nil {
				mutate(cfg)
			}
		}),
		dir: dir, argv: argv,
	}
	// The agent is a fact about the machine running the test, not about the code under
	// test: with a real SSH_AUTH_SOCK the listing would report whatever the developer has
	// unlocked this morning.
	t.Setenv("SSH_AUTH_SOCK", "")
	return a
}

// seedCopy writes the pair of rows one snapshot is: the decision that caused the copy,
// finished with the handle the copy is kept under.
func (a *remoteAPI) seedCopy(hash, host, sessionID, callID string) {
	a.t.Helper()
	ctx := context.Background()
	if err := a.app.Store.SaveAudit(ctx, core.Audit{
		ID: "aud_" + sessionID, ProjectID: a.app.Cfg.Project, SessionID: sessionID,
		Action: policy.ActionShellRemote, Resource: policy.RemoteResource(host, "systemctl restart nginx"),
		Host: host, Decision: string(core.DecisionOnce), Origin: "client", CallID: callID,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		a.t.Fatal(err)
	}
	if err := a.app.Store.SetAuditOutcome(ctx, sessionID, callID,
		core.AuditOutcome{SnapshotID: hash, SnapshotNote: "3 files copied"}); err != nil {
		a.t.Fatal(err)
	}
}

type hostsResponse struct {
	Hosts []struct {
		Alias         string `json:"alias"`
		Label         string `json:"label"`
		Credential    string `json:"credential"`
		CredentialKey string `json:"credentialNote"`
		SessionMode   string `json:"sessionMode"`
		HasSnapshots  bool   `json:"hasSnapshots"`
		SnapshotCount int    `json:"snapshotCount"`
		LiveTerminals int    `json:"liveTerminals"`
	} `json:"hosts"`
	Agent struct {
		Socket string `json:"socket"`
		Keys   int    `json:"keys"`
	} `json:"agent"`
	Policy map[string]string `json:"policy"`
	Remote struct {
		Snapshot      string `json:"snapshot"`
		HostAuditLog  bool   `json:"hostAuditLog"`
		AllowUnlisted bool   `json:"allowUnlisted"`
		SessionMode   string `json:"sessionMode"`
	} `json:"remote"`
}

func TestRemoteHostsSayWhatWouldBeTriedWithNoSecret(t *testing.T) {
	a := newRemoteAPI(t, nil)
	a.seedCopy(strings.Repeat("ab", 32), "prod-web", "ses_1", "call_1")

	code, data := a.call(http.MethodGet, "/api/remote/hosts", a.owner, nil)
	if code != http.StatusOK {
		t.Fatalf("listing the hosts -> %d: %s", code, data)
	}
	var out hostsResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Hosts) != 2 || out.Hosts[0].Alias != "lab-box" || out.Hosts[1].Alias != "prod-web" {
		t.Fatalf("hosts = %+v, want both declared machines in alias order", out.Hosts)
	}
	prod := out.Hosts[1]
	if !strings.Contains(prod.Label, "prod") || !strings.Contains(prod.Label, "10.0.0.8") {
		t.Errorf("the label does not name what the machine is: %q", prod.Label)
	}
	if prod.Credential != "identity+passphrase" {
		t.Errorf("credential = %q", prod.Credential)
	}
	// The key is declared and not on this disk, which is the single most common reason a
	// configured server refuses, and the most annoying one to discover from an error.
	if !strings.Contains(prod.CredentialKey, "not readable here") {
		t.Errorf("the listing does not say the declared key is missing: %q", prod.CredentialKey)
	}
	if !strings.Contains(prod.CredentialKey, "no ssh agent is running") {
		t.Errorf("the listing does not say what this machine has to answer with: %q", prod.CredentialKey)
	}
	if out.Hosts[0].SessionMode != "raw" || prod.SessionMode != "auto" {
		t.Errorf("session modes = %q and %q, want the host's own override and the default",
			out.Hosts[0].SessionMode, prod.SessionMode)
	}
	if !prod.HasSnapshots || prod.SnapshotCount != 1 || out.Hosts[0].HasSnapshots {
		t.Errorf("snapshot counts = %+v, want the undo to be found on the machine it belongs to", prod)
	}
	if out.Agent.Keys != -1 || out.Agent.Socket != "" {
		t.Errorf("agent = %+v, want no agent rather than the test runner's own", out.Agent)
	}
	// The floor is what a page says it will ask about before anybody has approved a thing.
	for action, effect := range map[string]string{
		policy.ActionShellRemote: "ask", policy.ActionShellRemoteRead: "allow",
		policy.ActionAttachRemote: "ask", policy.ActionRemoteRestore: "ask",
	} {
		if out.Policy[action] != effect {
			t.Errorf("floor for %s = %q, want %q", action, out.Policy[action], effect)
		}
	}
	if out.Remote.Snapshot != "auto" || !out.Remote.HostAuditLog || out.Remote.AllowUnlisted {
		t.Errorf("settings = %+v", out.Remote)
	}
	// The one assertion this file exists for: a screen that lists a machine must not be a
	// way of reading the phrase that unlocks it.
	if strings.Contains(string(data), "correct horse") {
		t.Fatal("the listing carried the passphrase")
	}
}

type probeResponse struct {
	Host  string `json:"host"`
	Probe struct {
		Reached  bool   `json:"reached"`
		Tmux     bool   `json:"tmux"`
		Output   string `json:"output"`
		Note     string `json:"note"`
		Error    string `json:"error"`
		ExitCode int    `json:"exitCode"`
	} `json:"probe"`
}

func TestCheckReachesADeclaredHostAndAsksItAboutTmux(t *testing.T) {
	a := newRemoteAPI(t, nil)
	var out probeResponse
	a.must(http.MethodPost, "/api/remote/hosts/prod-web/check", a.owner, nil, &out)
	if !out.Probe.Reached || out.Probe.Tmux {
		t.Fatalf("probe = %+v, want a machine that answered and said nothing about tmux", out.Probe)
	}
	if !strings.Contains(out.Probe.Output, "Linux") {
		t.Errorf("the answer is not in the probe: %+v", out.Probe)
	}
	logged, err := os.ReadFile(a.argv)
	if err != nil {
		t.Fatal(err)
	}
	// The reach test is a read: no session wrapper, no markers, nothing written on the far
	// side. What it names is the machine and the question.
	if !strings.Contains(string(logged), "uname -s") || strings.Contains(string(logged), "COPHER") {
		t.Errorf("what ssh was asked to run: %s", logged)
	}
	// A host nobody declared is refused before a connection is made, exactly as the shell
	// tool refuses it: the listing is the boundary.
	if code, data := a.call(http.MethodPost, "/api/remote/hosts/somebody-elses-box/check", a.owner, nil); code != http.StatusBadRequest {
		t.Fatalf("checking an undeclared host -> %d: %s", code, data)
	}
}

// The session mode a machine will actually get is decided by whether it has tmux, so the
// reach test is where a person learns which of the two a server is.
func TestCheckReportsAMachineThatHasTmux(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeSSH(t, dir, "Linux\n/usr/bin/tmux")
	a := &remoteAPI{jobAPI: newJobAPI(t, func(cfg *config.Config) {
		cfg.Remote.SSHBin = bin
		cfg.Remote.Hosts = map[string]config.RemoteHost{"lab-box": {Env: "lab"}}
	})}
	var out probeResponse
	a.must(http.MethodPost, "/api/remote/hosts/lab-box/check", a.owner, nil, &out)
	if !out.Probe.Reached || !out.Probe.Tmux {
		t.Fatalf("a server with tmux was reported as one without: %+v", out.Probe)
	}
}

func TestAHostThatRefusesIsAnsweredWithTheReason(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ssh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"deploy@10.0.0.8: Permission denied (publickey).\" >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &remoteAPI{jobAPI: newJobAPI(t, func(cfg *config.Config) {
		cfg.Remote.SSHBin = bin
		cfg.Remote.Hosts = map[string]config.RemoteHost{"prod-web": {Address: "10.0.0.8", User: "deploy"}}
	}), dir: dir}
	t.Setenv("SSH_AUTH_SOCK", "")

	var out probeResponse
	a.must(http.MethodPost, "/api/remote/hosts/prod-web/check", a.owner, nil, &out)
	if out.Probe.Reached {
		t.Fatalf("a connection that never happened was reported as a machine that answered: %+v", out.Probe)
	}
	if !strings.Contains(out.Probe.Output, "Permission denied") {
		t.Errorf("ssh's own sentence is missing: %+v", out.Probe)
	}
	// A button that says "unreachable" tells a person nothing. The three arrangements that
	// could have been missing are three different things to fix.
	if !strings.Contains(out.Probe.Note, "no ssh agent is running") {
		t.Errorf("the reason was not said: %+v", out.Probe)
	}
}

type snapshotsResponse struct {
	Snapshots []struct {
		Hash        string `json:"hash"`
		Host        string `json:"host"`
		SessionID   string `json:"sessionID"`
		Command     string `json:"command"`
		Note        string `json:"note"`
		Restoreable bool   `json:"restoreable"`
	} `json:"snapshots"`
}

func TestSnapshotsAreListedByMachine(t *testing.T) {
	a := newRemoteAPI(t, nil)
	hash := strings.Repeat("cd", 32)
	a.seedCopy(hash, "prod-web", "ses_1", "call_1")
	a.seedCopy(strings.Repeat("ef", 32), "lab-box", "ses_2", "call_2")

	var all, one snapshotsResponse
	a.must(http.MethodGet, "/api/remote/snapshots", a.owner, nil, &all)
	if len(all.Snapshots) != 2 {
		t.Fatalf("copies = %+v, want both", all.Snapshots)
	}
	a.must(http.MethodGet, "/api/remote/snapshots?host=prod-web", a.owner, nil, &one)
	if len(one.Snapshots) != 1 || one.Snapshots[0].Hash != hash {
		t.Fatalf("copies on prod-web = %+v", one.Snapshots)
	}
	got := one.Snapshots[0]
	if got.Command != "systemctl restart nginx" || got.Note != "3 files copied" || !got.Restoreable {
		t.Errorf("the row does not carry what a person needs to choose it: %+v", got)
	}
	// The trail of one machine is the same question from the other end, and it already
	// has a door: it is named here so the inventory and the trail cannot drift.
	var trail struct {
		Audit []core.Audit `json:"audit"`
	}
	a.must(http.MethodGet, "/api/audit?host=prod-web", a.owner, nil, &trail)
	if len(trail.Audit) != 1 || trail.Audit[0].SnapshotID != hash {
		t.Fatalf("host trail = %+v", trail.Audit)
	}
}

type restoreResponse struct {
	Restored string `json:"restored"`
	Host     string `json:"host"`
	Note     string `json:"note"`
	Error    string `json:"error"`
	Needs    struct {
		Action   string `json:"action"`
		Resource string `json:"resource"`
	} `json:"needs"`
}

func TestRestoringACopyIsWeighedOnItsOwn(t *testing.T) {
	data := []byte("a tarball of what nginx.service looked like before")
	hash := remotesnap.Hash(data)
	a := newRemoteAPI(t, nil)
	if _, _, err := a.app.RemoteSnaps.Put(data); err != nil {
		t.Fatal(err)
	}
	a.seedCopy(hash, "prod-web", "ses_gone", "call_gone")

	// Nobody has said this may happen: the conversation that made the copy is not loaded,
	// and there is no stored grant. The refusal is the answer, and it says what to grant.
	code, body := a.call(http.MethodPost, "/api/remote/snapshots/"+hash+"/restore", a.owner, nil)
	if code != http.StatusForbidden {
		t.Fatalf("restoring without a decision -> %d: %s", code, body)
	}
	var refused restoreResponse
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatal(err)
	}
	if refused.Needs.Action != policy.ActionRemoteRestore ||
		refused.Needs.Resource != policy.RemoteResource("prod-web", "*") {
		t.Errorf("the refusal does not name the grant that would answer it: %+v", refused)
	}
	// A denial is a decision, and the trail is where a denial of something on a server
	// has to be findable afterwards.
	var trail struct {
		Audit []core.Audit `json:"audit"`
	}
	a.must(http.MethodGet, "/api/audit?host=prod-web", a.owner, nil, &trail)
	if len(trail.Audit) != 2 || trail.Audit[0].Decision != string(core.DecisionReject) {
		t.Fatalf("the refused restore left no row: %+v", trail.Audit)
	}

	// The grant is host-scoped, because an approval that covers one machine is not an
	// approval of every machine a copy happens to name.
	if err := a.app.Store.SaveApproval(context.Background(), core.Approval{
		ID: "apv_1", ProjectID: a.app.Cfg.Project, Action: policy.ActionRemoteRestore,
		Resource: policy.RemoteResource("lab-box", "*"), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := a.call(http.MethodPost, "/api/remote/snapshots/"+hash+"/restore", a.owner, nil); code != http.StatusForbidden {
		t.Fatalf("an approval for another machine was accepted: %d: %s", code, body)
	}
	if err := a.app.Store.SaveApproval(context.Background(), core.Approval{
		ID: "apv_2", ProjectID: a.app.Cfg.Project, Action: policy.ActionRemoteRestore,
		Resource: policy.RemoteResource("prod-web", "*"), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	var done restoreResponse
	a.must(http.MethodPost, "/api/remote/snapshots/"+hash+"/restore", a.owner, nil, &done)
	if done.Restored != hash || done.Host != "prod-web" {
		t.Fatalf("restore = %+v", done)
	}
	logged, err := os.ReadFile(a.argv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "tar -xzpf - -C /") {
		t.Errorf("the copy was not sent back to the machine it came from: %s", logged)
	}

	// Both halves of the record: the row the grant answered, and the status the write
	// gave back, on the same row rather than two the reader has to join.
	a.must(http.MethodGet, "/api/audit?host=prod-web", a.owner, nil, &trail)
	var rest *core.Audit
	for i := range trail.Audit {
		if trail.Audit[i].Action == policy.ActionRemoteRestore && trail.Audit[i].Decision == string(core.DecisionOnce) {
			rest = &trail.Audit[i]
		}
	}
	if rest == nil {
		t.Fatalf("the restore that ran is not in the trail: %+v", trail.Audit)
	}
	if rest.ExitCode == nil || *rest.ExitCode != 0 || rest.SnapshotID != hash {
		t.Errorf("the restore's row was never finished: %+v", rest)
	}
}

func TestACopyOfAnotherTenantIsNotAFindableFile(t *testing.T) {
	data := []byte("somebody else's server")
	hash := remotesnap.Hash(data)
	a := newRemoteAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})
	if _, _, err := a.app.RemoteSnaps.Put(data); err != nil {
		t.Fatal(err)
	}
	// The copy belongs to a project this key cannot read. The handle is the sha256 of the
	// bytes, which is the same string in every tenant's trail, so the row it names is the
	// only thing that says whose machine it would be put back on.
	ctx := context.Background()
	if err := a.app.Store.SaveAudit(ctx, core.Audit{
		ID: "aud_other", ProjectID: "prj_other", SessionID: "ses_other",
		Action: policy.ActionShellRemote, Resource: policy.RemoteResource("prod-web", "rm -rf /srv"),
		Host: "prod-web", Decision: string(core.DecisionOnce), Origin: "client", CallID: "call_other",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.app.Store.SetAuditOutcome(ctx, "ses_other", "call_other",
		core.AuditOutcome{SnapshotID: hash}); err != nil {
		t.Fatal(err)
	}

	if code, body := a.call(http.MethodPost, "/api/remote/snapshots/"+hash+"/restore", "tenant-a", nil); code != http.StatusNotFound {
		t.Fatalf("a copy belonging to another project -> %d: %s", code, body)
	}
	var mine snapshotsResponse
	a.must(http.MethodGet, "/api/remote/snapshots", "tenant-a", nil, &mine)
	for _, s := range mine.Snapshots {
		if s.Hash == hash {
			t.Fatalf("another tenant's copy is listed for this key: %+v", mine.Snapshots)
		}
	}
}

func TestRemoteRoutesAnswerWhenNothingIsConfigured(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) { cfg.Remote.Hosts = nil })
	var out hostsResponse
	a.must(http.MethodGet, "/api/remote/hosts", "owner-token", nil, &out)
	if len(out.Hosts) != 0 {
		t.Fatalf("hosts = %+v, want an empty list rather than a null one", out.Hosts)
	}
	if b, err := json.Marshal(out); err != nil || strings.Contains(string(b), "null") {
		t.Fatalf("a page should not have to special-case anything: %s", b)
	}
	if code, body := a.call(http.MethodPost, "/api/remote/hosts/prod-web/check", "owner-token", nil); code != http.StatusBadRequest {
		t.Fatalf("checking with no hosts declared -> %d: %s", code, body)
	}
	// The restore needs a store to read from. A runtime without one says so rather than
	// offering a button that can only fail.
	if code, body := a.call(http.MethodPost, "/api/remote/snapshots/"+strings.Repeat("0", 64)+"/restore", "owner-token", nil); code != http.StatusNotFound {
		t.Fatalf("restoring a handle nobody holds -> %d: %s", code, body)
	}
}
