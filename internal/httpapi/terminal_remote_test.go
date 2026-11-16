package httpapi_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/shell"
)

// A terminal carrying an ssh session is a live connection to somebody else's machine,
// and the frame protocol types into it. Watching one belongs to the conversation that
// opened it unless a person approved that host, so these tests put the gate in front
// of the socket rather than in front of a function.

// remoteTermAPI is a whole application with the terminal routes on: the gate reads
// sessions and approvals, so a bare router cannot answer any of this.
func remoteTermAPI(t *testing.T) *jobAPI {
	t.Helper()
	return newJobAPI(t, func(cfg *config.Config) { cfg.Server.Terminals = true })
}

// openTerminal registers a live terminal in one conversation's scope. The program is
// a local cat: what is under test is the label on the terminal, not whether ssh ran.
func (a *jobAPI) openTerminal(t *testing.T, scope, host string) *shell.Terminal {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	term, err := a.app.Terminals.Spawn(ctx, shell.SpawnOptions{
		Scope:   scope,
		Program: &shell.Program{Exe: "/bin/cat"},
		Host:    host,
		Cols:    80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("spawn in %q: %v", scope, err)
	}
	t.Cleanup(func() { a.app.Terminals.Remove(term.ID) })
	return term
}

func (a *jobAPI) session(t *testing.T, id, project string) {
	t.Helper()
	if err := a.app.Store.CreateSession(context.Background(), core.Session{
		ID: id, ProjectID: project, Location: a.app.Cfg.Workdir, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func (a *jobAPI) approval(t *testing.T, id, project, action, resource string) {
	t.Helper()
	if err := a.app.Store.SaveApproval(context.Background(), core.Approval{
		ID: id, ProjectID: project, Action: action, Resource: resource,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

// attach is the socket dial, answered either with a connection or with the refusal.
func (a *jobAPI) attach(path string) (*websocket.Conn, *http.Response) {
	wsURL := "ws://" + strings.TrimPrefix(a.srv.URL, "http://") + path
	conn, res, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		return conn, res
	}
	return nil, res
}

func (a *jobAPI) attachPath(term *shell.Terminal) string {
	return "/api/terminals/" + term.ID + "/attach?token=" + a.owner + "&scope=" + term.Scope
}

// Watching another conversation's remote shell, with nothing said about that machine,
// is refused — while the same request for a local terminal still works, because the
// new gate must not cost a person the live view they already had.
func TestRemoteTerminalNeedsAnApprovalToWatch(t *testing.T) {
	a := remoteTermAPI(t)
	a.session(t, "ses_agent", "prj_a")
	remote := a.openTerminal(t, "ses_agent", "prod-web")

	conn, res := a.attach(a.attachPath(remote))
	if conn != nil {
		conn.Close()
		t.Fatal("a stranger to the conversation attached to a live ssh session")
	}
	if res == nil || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("refusal = %+v, want 400", res)
	}
	if res.Body != nil {
		res.Body.Close()
	}

	local := a.openTerminal(t, "ses_agent", "")
	conn, _ = a.attach(a.attachPath(local))
	if conn == nil {
		t.Fatal("a local terminal in another scope lost its viewer to the remote gate")
	}
	conn.Close()
}

// The browser's own tabs are the person's machine and their decision; the gate is
// about one conversation's shell reaching another.
func TestRemoteTerminalInTheBrowsersOwnScopeIsNotGated(t *testing.T) {
	a := remoteTermAPI(t)
	// "http" is the scope a tab of this server's own uses, which is what makes the
	// terminal the person opened, not the agent's.
	term := a.openTerminal(t, "http", "prod-web")
	conn, res := a.attach(a.attachPath(term))
	if conn == nil {
		t.Fatalf("the person's own tab was refused: %+v", res)
	}
	defer conn.Close()

	var frame terminalFrame
	if err := conn.ReadJSON(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.Type != "ready" {
		t.Fatalf("first frame = %+v, want ready", frame)
	}
	// A tab that shows a server's shell has to say which one, and who owns it.
	if frame.Host != "prod-web" || frame.Owner != "http" {
		t.Fatalf("ready frame carries no machine: %+v", frame)
	}
}

// An approval is looked for in the decisions a person already made: allowing commands
// on prod-web makes a live view of prod-web the same decision, and a person who wants
// to grant the watching without the running has its own action.
func TestRemoteTerminalApprovalsGrantTheWatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		action   string
		resource string
	}{
		{"a shell approval for the host", policy.ActionShellRemote, policy.RemoteResource("prod-web", "systemctl restart nginx")},
		{"a read approval for the host", policy.ActionShellRemoteRead, policy.RemoteResource("prod-web", "uptime")},
		{"an opaque approval for the host", policy.ActionShellRemoteOpaque, policy.RemoteResource("prod-web", "bash -c x")},
		{"a dedicated watching approval", policy.ActionAttachRemote, "prod-web"},
		{"a wildcard watching approval", policy.ActionAttachRemote, "*"},
		{"a whole-host watching approval", policy.ActionAttachRemote, "prod-web:*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := remoteTermAPI(t)
			a.session(t, "ses_agent", "prj_a")
			a.approval(t, "per_1", "prj_a", tc.action, tc.resource)
			term := a.openTerminal(t, "ses_agent", "prod-web")
			conn, res := a.attach(a.attachPath(term))
			if conn == nil {
				t.Fatalf("the approval did not reach the socket: %+v", res)
			}
			defer conn.Close()
			var frame terminalFrame
			if err := conn.ReadJSON(&frame); err != nil {
				t.Fatal(err)
			}
			if frame.Host != "prod-web" || frame.Owner != "ses_agent" {
				t.Fatalf("ready frame = %+v, want the machine and its conversation", frame)
			}
		})
	}
}

// The approval is about a machine, so a different machine is a different decision:
// saying yes to staging buys nothing on prod-web, and a local `shell` approval buys
// nothing remotely at all.
func TestRemoteTerminalApprovalForAnotherHostDoesNotReach(t *testing.T) {
	a := remoteTermAPI(t)
	a.session(t, "ses_agent", "prj_a")
	a.approval(t, "per_shell", "prj_a", policy.ActionShellRemote, policy.RemoteResource("staging", "systemctl restart nginx"))
	a.approval(t, "per_attach", "prj_a", policy.ActionAttachRemote, "staging")
	a.approval(t, "per_local", "prj_a", "shell", "systemctl restart nginx")
	a.approval(t, "per_read", "prj_a", policy.ActionShellRemoteRead, "uptime") // no host in the resource
	term := a.openTerminal(t, "ses_agent", "prod-web")
	conn, res := a.attach(a.attachPath(term))
	if conn != nil {
		conn.Close()
		t.Fatal("an approval for another machine opened prod-web")
	}
	if res != nil {
		res.Body.Close()
	}
}

// A terminal whose conversation cannot be found has no approvals to consult, and the
// absence of a decision is not an approval.
func TestRemoteTerminalOfAnUnknownConversationIsNotAttached(t *testing.T) {
	a := remoteTermAPI(t)
	term := a.openTerminal(t, "ses_missing", "prod-web")
	conn, res := a.attach(a.attachPath(term))
	if conn != nil {
		conn.Close()
		t.Fatal("a remote terminal with no conversation was attached")
	}
	if res != nil {
		res.Body.Close()
	}
}

// The listing is where a tab decides what to show, so the machine has to be on it —
// and a terminal the agent opened is only listed to the scope that names it.
func TestRemoteTerminalIsListedWithItsHost(t *testing.T) {
	a := remoteTermAPI(t)
	a.session(t, "ses_agent", "prj_a")
	term := a.openTerminal(t, "ses_agent", "prod-web")

	var out []struct {
		ID    string `json:"id"`
		Scope string `json:"scope"`
		Host  string `json:"host"`
	}
	a.must(http.MethodGet, "/api/terminals?scope=ses_agent", a.owner, nil, &out)
	if len(out) != 1 || out[0].ID != term.ID {
		t.Fatalf("the owning scope sees %+v", out)
	}
	if out[0].Host != "prod-web" {
		t.Fatalf("the listing hides the machine: %+v", out)
	}
	// Only its own conversation sees it at all.
	a.must(http.MethodGet, "/api/terminals?scope=ses_other", a.owner, nil, &out)
	if len(out) != 0 {
		t.Fatalf("another scope listed it: %+v", out)
	}
}

// ------------------------------------------------------------ the byte projection

// remoteProgramTerminal opens a terminal labelled as a machine, running a program that
// paints: a colour, a title request, a mode switch, a cursor hide and a line that is
// one of our own command markers.
func remoteProgramTerminal(t *testing.T, a *jobAPI, scope, host string) *shell.Terminal {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	term, err := a.app.Terminals.Spawn(ctx, shell.SpawnOptions{
		Scope: scope,
		Host:  host,
		Cols:  80, Rows: 24,
		Program: &shell.Program{Exe: "/bin/sh", Args: []string{"-c",
			`printf '\033[31mred-word\033[0m\033]0;evil title\007\033[?2004h\033[?25l` +
				`\n__CPHER_REMOTE__call7:end:0\nlast line\n'; sleep 30`}},
	})
	if err != nil {
		t.Fatalf("spawn in %q: %v", scope, err)
	}
	t.Cleanup(func() { a.app.Terminals.Remove(term.ID) })
	return term
}

// painted is what the socket sent before the screen filled: the ready frame plus every
// output byte.
func painted(t *testing.T, conn *websocket.Conn) (terminalFrame, string) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready terminalFrame
	if err := conn.ReadJSON(&ready); err != nil {
		t.Fatalf("ready: %v", err)
	}
	var b strings.Builder
	for i := 0; i < 40; i++ {
		var f terminalFrame
		if err := conn.ReadJSON(&f); err != nil {
			break
		}
		switch f.Type {
		case "output":
			b.WriteString(f.bytes())
		case "exit":
			return ready, b.String()
		}
		if strings.Contains(b.String(), "last line") {
			return ready, b.String()
		}
	}
	return ready, b.String()
}

// A terminal on another machine is that machine's program writing into this one's
// renderer. The drawing survives the socket; the requests do not.
func TestRemoteTerminalSocketIsSanitized(t *testing.T) {
	a := remoteTermAPI(t)
	term := remoteProgramTerminal(t, a, "http", "prod-web")

	conn, res := a.attach(a.attachPath(term))
	if conn == nil {
		t.Fatalf("attach: %+v", res)
	}
	defer conn.Close()

	ready, got := painted(t, conn)
	if !ready.Sanitized {
		t.Fatal("the socket did not say which projection it was sending")
	}
	for _, want := range []string{"red-word", "\x1b[31m", "\x1b[?25l", "last line"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing from the painted stream: %q", want, got)
		}
	}
	// A title, a hyperlink target, a clipboard write: none of these are things a page
	// should be asked to act on because a server said so.
	for _, refuse := range []string{"evil title", "\x1b]0;", "\x1b[?2004h"} {
		if strings.Contains(got, refuse) {
			t.Errorf("%q reached the renderer: %q", refuse, got)
		}
	}
	// The marker is ours, and this stream is evidence: a person seeking back to the
	// boundary of a command has to be able to see it.
	if !strings.Contains(got, "__CPHER_REMOTE__call7:end:0") {
		t.Errorf("the raw stream lost its command marker: %q", got)
	}
}

// The raw projection is still there for a client that needs it, and it is the one a
// local terminal has always sent: the new default must not cost anybody their colours.
func TestTerminalSocketRawProjectionIsAskedFor(t *testing.T) {
	a := remoteTermAPI(t)
	remote := remoteProgramTerminal(t, a, "http", "prod-web")
	conn, _ := a.attach(a.attachPath(remote) + "&sanitize=0")
	if conn == nil {
		t.Fatal("the raw attach was refused")
	}
	defer conn.Close()
	ready, got := painted(t, conn)
	if ready.Sanitized {
		t.Error("the frame claims a projection it did not apply")
	}
	if !strings.Contains(got, "evil title") {
		t.Fatalf("raw was asked for and the sequences are gone anyway: %q", got)
	}

	local := remoteProgramTerminal(t, a, "http", "")
	conn2, _ := a.attach(a.attachPath(local))
	if conn2 == nil {
		t.Fatal("a local terminal could not be attached")
	}
	defer conn2.Close()
	ready2, got2 := painted(t, conn2)
	if ready2.Sanitized {
		t.Error("a local terminal was filtered without being asked")
	}
	if !strings.Contains(got2, "evil title") {
		t.Fatalf("a local program's own output was rewritten: %q", got2)
	}
}

// The keys of the opening frame are the contract a page reads before it decides how to
// render. They are checked off the wire, by name, rather than through the struct this
// package's own tests share with the server.
func TestReadyFrameKeysAreWhatAClientReads(t *testing.T) {
	a := remoteTermAPI(t)
	term := remoteProgramTerminal(t, a, "http", "prod-web")
	conn, _ := a.attach(a.attachPath(term))
	if conn == nil {
		t.Fatal("attach failed")
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var raw map[string]any
	if err := conn.ReadJSON(&raw); err != nil {
		t.Fatal(err)
	}
	// `drive` is left out of the list: it is absent exactly when nobody has claimed the
	// keyboard, which is an answer rather than a missing key. The takeover test is what
	// proves it appears once somebody has.
	for _, key := range []string{"type", "id", "cols", "rows", "state", "host", "owner", "sanitized", "writable"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("the ready frame carries no %q: %+v", key, raw)
		}
	}
	if raw["host"] != "prod-web" || raw["owner"] != "http" || raw["sanitized"] != true {
		t.Fatalf("the opening frame answers the wrong questions: %+v", raw)
	}
	if raw["writable"] != true {
		t.Fatalf("a tab of the person's own was opened read-only: %+v", raw)
	}
}

// ------------------------------------------------------------ who may type

// A watcher of another conversation's remote shell sees it and does not drive it. The
// socket is a second keyboard, and the commands that go through it would be the ones the
// permission engine never saw.
func TestRemoteTerminalWatchIsReadOnly(t *testing.T) {
	a := remoteTermAPI(t)
	a.session(t, "ses_agent", "prj_a")
	a.approval(t, "per_1", "prj_a", policy.ActionAttachRemote, "prod-web")
	term := a.openTerminal(t, "ses_agent", "prod-web")

	conn, res := a.attach(a.attachPath(term))
	if conn == nil {
		t.Fatalf("the approval did not reach the socket: %+v", res)
	}
	defer conn.Close()

	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready terminalFrame
	if err := conn.ReadJSON(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Writable {
		t.Fatal("a viewer of somebody else's live ssh session was handed a keyboard")
	}
	if ready.Drive != "" {
		t.Fatalf("the frame claims a driver nobody claimed: %+v", ready)
	}

	if err := conn.WriteJSON(terminalFrame{Type: "input", Data: base64.StdEncoding.EncodeToString([]byte("rm -rf /\n"))}); err != nil {
		t.Fatal(err)
	}
	var n terminalFrame
	if err := conn.ReadJSON(&n); err != nil {
		t.Fatal(err)
	}
	if n.Type != "notice" {
		t.Fatalf("the refusal arrived as %q, want a sentence explaining the takeover", n.Type)
	}
	if !strings.Contains(n.Data, "read-only") || !strings.Contains(n.Data, "take=1") {
		t.Fatalf("the refusal does not say what to do instead: %q", n.Data)
	}
	// The proof is the byte that is not there: the far shell never saw the keystroke.
	echoed, _, _, _ := term.Read(0, 1<<20)
	if strings.Contains(echoed, "rm -rf") {
		t.Fatal("a refused keystroke still reached the terminal")
	}
}

// Taking the keyboard is the way a person types into a session the agent opened: it is
// said out loud, it stops the conversation driving it, and it leaves a mark the agent's
// own tool calls can see.
func TestRemoteTerminalTakeoverHandsTheKeyboard(t *testing.T) {
	a := remoteTermAPI(t)
	a.session(t, "ses_agent", "prj_a")
	a.approval(t, "per_1", "prj_a", policy.ActionAttachRemote, "prod-web")
	term := a.openTerminal(t, "ses_agent", "prod-web")

	conn, res := a.attach(a.attachPath(term) + "&take=1")
	if conn == nil {
		t.Fatalf("takeover: %+v", res)
	}
	defer conn.Close()

	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready terminalFrame
	if err := conn.ReadJSON(&ready); err != nil {
		t.Fatal(err)
	}
	if !ready.Writable {
		t.Fatalf("the socket took the keyboard and was still told to watch: %+v", ready)
	}
	var n terminalFrame
	if err := conn.ReadJSON(&n); err != nil {
		t.Fatal(err)
	}
	if n.Type != "notice" || !strings.Contains(n.Data, "keyboard") {
		t.Fatalf("the handover was not said: %+v", n)
	}
	if got := a.app.Terminals.Drive(term.ID); got != shell.DrivePage {
		t.Fatalf("drive = %q, want the page holding it", got)
	}

	// The listing is where a second tab decides what to show, so it has to say the same
	// thing the socket does.
	var out []struct {
		ID    string `json:"id"`
		Drive string `json:"drive"`
		Host  string `json:"host"`
	}
	a.must(http.MethodGet, "/api/terminals?scope=ses_agent", a.owner, nil, &out)
	if len(out) != 1 || out[0].Drive != shell.DrivePage || out[0].Host != "prod-web" {
		t.Fatalf("the listing hides who is driving: %+v", out)
	}

	if err := conn.WriteJSON(terminalFrame{Type: "input",
		Data: base64.StdEncoding.EncodeToString([]byte("typed-now\n"))}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		echoed, _, _, _ := term.Read(0, 1<<20)
		if strings.Contains(echoed, "typed-now") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a keystroke from the person who took the keyboard did not land")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Handing it back is the other half: the claim goes, and the next keystroke is
	// refused again.
	if err := conn.WriteJSON(terminalFrame{Type: "release"}); err != nil {
		t.Fatal(err)
	}
	if err := conn.ReadJSON(&n); err != nil {
		t.Fatal(err)
	}
	if n.Type != "notice" || !strings.Contains(n.Data, "conversation") {
		t.Fatalf("the hand-back was not acknowledged: %+v", n)
	}
	if got := a.app.Terminals.Drive(term.ID); got != "" {
		t.Fatalf("drive = %q after a release, want nobody", got)
	}

	// Closing the socket without handing it back leaves the claim nowhere: a person who
	// walked away must not keep the agent from its own terminal. The release happens when
	// the handler notices the socket went, which is a moment later than Close.
	conn.Close()
	deadline = time.Now().Add(5 * time.Second)
	for a.app.Terminals.Drive(term.ID) != "" {
		if time.Now().After(deadline) {
			t.Fatal("a closed socket still holds the keyboard")
		}
		time.Sleep(20 * time.Millisecond)
	}
	conn2, _ := a.attach(a.attachPath(term))
	if conn2 == nil {
		t.Fatal("re-attach after a takeover failed")
	}
	defer conn2.Close()
	conn2.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready2 terminalFrame
	if err := conn2.ReadJSON(&ready2); err != nil {
		t.Fatal(err)
	}
	// Asked without `take`, which is how the next tab finds out the keyboard is free.
	if ready2.Drive != "" {
		t.Fatalf("the keyboard was still claimed when the next tab looked: %+v", ready2)
	}
	if ready2.Writable {
		t.Fatalf("a fresh viewer was handed a keyboard it did not ask for: %+v", ready2)
	}
}

// A tab of the person's own is their machine and their decision: the read-only rule is
// about one conversation's session reaching another, and it must not cost anybody the
// terminal they opened.
func TestOwnTerminalKeepsItsKeyboard(t *testing.T) {
	a := remoteTermAPI(t)
	term := a.openTerminal(t, "http", "prod-web")
	conn, res := a.attach(a.attachPath(term))
	if conn == nil {
		t.Fatalf("attach: %+v", res)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var ready terminalFrame
	if err := conn.ReadJSON(&ready); err != nil {
		t.Fatal(err)
	}
	if !ready.Writable {
		t.Fatalf("the person's own tab was made a viewer: %+v", ready)
	}
	if err := conn.WriteJSON(terminalFrame{Type: "input",
		Data: base64.StdEncoding.EncodeToString([]byte("mine\n"))}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		echoed, _, _, _ := term.Read(0, 1<<20)
		if strings.Contains(echoed, "mine") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a tab's own keystroke did not land")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
