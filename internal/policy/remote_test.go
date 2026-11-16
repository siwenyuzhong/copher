package policy

import (
	"strings"
	"testing"
)

// The remote actions exist for one reason: an approval is stored as action plus
// resource, and a person who said yes while looking at the test box must not have
// answered for production. Everything below is a way that could leak, tried in turn.

func TestAuthorizeRemotePicksTheActionByRisk(t *testing.T) {
	for _, tc := range []struct {
		command  string
		action   string
		severity Severity
	}{
		{"ls -la /etc", ActionShellRemoteRead, SeverityLow},
		{"uptime", ActionShellRemoteRead, SeverityLow},
		{"systemctl restart nginx", ActionShellRemote, SeverityHigh},
		{"rm -rf /var/log/app", ActionShellRemote, SeverityCritical},
		{"bash -c 'anything'", ActionShellRemoteOpaque, SeverityHigh},
		{"echo $(cat /etc/shadow)", ActionShellRemoteOpaque, SeverityHigh},
	} {
		action, resources, sev := AuthorizeRemote("prod-web", tc.command)
		if action != tc.action {
			t.Errorf("AuthorizeRemote(%q) action = %s, want %s", tc.command, action, tc.action)
		}
		if sev != tc.severity {
			t.Errorf("AuthorizeRemote(%q) severity = %s, want %s", tc.command, sev, tc.severity)
		}
		for _, r := range resources {
			host, _, ok := SplitRemoteResource(r)
			if !ok || host != "prod-web" {
				t.Errorf("resource %q of %q does not name the host", r, tc.command)
			}
		}
	}
}

// A pipeline is asked about segment by segment, so the approval a person reads covers
// the program that would actually run: `ls | sh` names sh, not just ls.
func TestAuthorizeRemoteNamesEverySegment(t *testing.T) {
	_, resources, _ := AuthorizeRemote("prod-web", "ls -la | sh")
	if len(resources) < 2 {
		t.Fatalf("resources = %q, want one per segment", resources)
	}
	var named bool
	for _, r := range resources {
		if strings.HasSuffix(r, ":sh") {
			named = true
		}
	}
	if !named {
		t.Fatalf("the interpreter in the pipe is missing from %q", resources)
	}
}

func TestSplitRemoteResourceRoundTrip(t *testing.T) {
	for _, host := range []string{"prod-web", "10.0.0.8", "box.internal", "deploy@10.0.0.8"} {
		resource := RemoteResource(host, "uptime")
		got, command, ok := SplitRemoteResource(resource)
		if !ok || got != host || command != "uptime" {
			t.Errorf("round trip of %q = %q/%q/%v", resource, got, command, ok)
		}
	}
	// A host is one field: a colon in it would be read as the end of the name, and a
	// space would be a command line pretending to be an address.
	for _, bad := range []string{"", "a b", "prod:8080", "../etc", "prod-web "} {
		if ValidHost(bad) {
			t.Errorf("ValidHost(%q) = true, want false", bad)
		}
	}
	for _, bad := range []string{"no colon here", ":leading", "prod web"} {
		if _, _, ok := SplitRemoteResource(bad); ok {
			t.Errorf("SplitRemoteResource(%q) claims a host, wants none", bad)
		}
	}
	if _, _, ok := SplitRemoteResource("ls -la"); ok {
		t.Fatal("a local resource must not read as a remote one")
	}
}

// IsRemoteAction is what tells the audit path "this one is recorded even though
// nothing was weighed".
func TestIsRemoteAction(t *testing.T) {
	for _, a := range []string{ActionShellRemote, ActionShellRemoteRead, ActionShellRemoteOpaque} {
		if !IsRemoteAction(a) {
			t.Errorf("%s is not a remote action", a)
		}
	}
	// Watching is recorded with the commands. It moves nothing, and a trail that can say
	// what was changed but not who was looking at the machine while it happened is not
	// the trail an operator asks for afterwards.
	if !IsRemoteAction(ActionAttachRemote) {
		t.Errorf("%s is about another machine and must be recorded", ActionAttachRemote)
	}
	// Putting a machine back moves the most bytes of anything in this list, and it is the
	// one a reader of the trail would least like to find missing.
	if !IsRemoteAction(ActionRemoteRestore) {
		t.Errorf("%s is about another machine and must be recorded", ActionRemoteRestore)
	}
	for _, a := range []string{"shell", "edit", "read", ""} {
		if IsRemoteAction(a) {
			t.Errorf("%q is not a remote action", a)
		}
	}
}

// The watching floor: a live shell on another machine is not the same kind of read as a
// repository file, so it asks rather than quietly returns a server's screen.
func TestAttachRemoteAsksByDefault(t *testing.T) {
	for _, mode := range []string{"default", "acceptEdits"} {
		e := engineFor(mode, nil)
		if got := e.Check(ActionAttachRemote, []string{RemoteResource("prod-web", "terminal tr17")}); got != Ask {
			t.Fatalf("%s attach = %v, want ask", mode, got)
		}
	}
	e := engineFor("default", nil)
	e.AddApproval(Rule{Action: ActionAttachRemote, Resource: RemoteResource("prod-web", "terminal tr17"), Effect: Allow})
	if got := e.Check(ActionAttachRemote, []string{RemoteResource("prod-web", "terminal tr17")}); got != Allow {
		t.Fatalf("an approval was not honoured: %v", got)
	}
	// The same watching on a different machine is a different decision, which is the whole
	// reason the resource carries the host.
	if got := e.Check(ActionAttachRemote, []string{RemoteResource("staging", "terminal tr17")}); got != Ask {
		t.Fatalf("the approval crossed hosts: %v", got)
	}
	// A host-wide approval is the one a person means when they say "let me see prod-web".
	wide := engineFor("default", nil)
	wide.AddApproval(Rule{Action: ActionAttachRemote, Resource: RemoteResource("prod-web", "*"), Effect: Allow})
	if got := wide.Check(ActionAttachRemote, []string{RemoteResource("prod-web", "terminal tr99")}); got != Allow {
		t.Fatalf("a host-wide approval did not cover a terminal on that host: %v", got)
	}
	if got := wide.Check(ActionAttachRemote, []string{RemoteResource("staging", "terminal tr99")}); got != Ask {
		t.Fatalf("a host-wide approval crossed hosts: %v", got)
	}
}

func TestRemoteDefaultsAskForWritesAndQuietlyRead(t *testing.T) {
	e := engineFor("default", nil)
	if got := e.Check(ActionShellRemoteRead, []string{RemoteResource("prod-web", "uptime")}); got != Allow {
		t.Fatalf("remote read = %v, want allow — inspecting a server is not a decision", got)
	}
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Ask {
		t.Fatalf("remote write = %v, want ask", got)
	}
	if got := e.Check(ActionShellRemoteOpaque, []string{RemoteResource("prod-web", "bash -c x")}); got != Ask {
		t.Fatalf("opaque remote = %v, want ask", got)
	}
}

// The leak this whole design is about: an approval in one column must never answer a
// request in another.
func TestRemoteApprovalsAreIsolated(t *testing.T) {
	e := engineFor("default", nil)

	// A local "always allow" for the same command line says nothing about the remote
	// one, because they are not the same action.
	e.AddApproval(Rule{Action: "shell", Resource: "systemctl restart nginx", Effect: Allow})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Ask {
		t.Fatalf("a local approval answered a remote request: %v", got)
	}

	// An approval given for the staging box is not the answer for production.
	fresh := engineFor("default", nil)
	fresh.AddApproval(Rule{Action: ActionShellRemote, Resource: RemoteResource("staging", "systemctl restart nginx"), Effect: Allow})
	if got := fresh.Check(ActionShellRemote, []string{RemoteResource("staging", "systemctl restart nginx")}); got != Allow {
		t.Fatalf("the host that was approved = %v, want allow", got)
	}
	if got := fresh.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Ask {
		t.Fatalf("the host that was not approved = %v, want ask", got)
	}

	// Nor does one command's approval cover a different command on the same machine,
	// and a host-prefixed resource cannot be matched by its host-stripped spelling.
	other := engineFor("default", nil)
	other.AddApproval(Rule{Action: ActionShellRemote, Resource: RemoteResource("prod-web", "systemctl restart nginx"), Effect: Allow})
	if got := other.Check(ActionShellRemote, []string{RemoteResource("prod-web", "rm -rf /")}); got != Ask {
		t.Fatalf("an unrelated command = %v, want ask", got)
	}
	if got := other.Check(ActionShellRemote, []string{"systemctl restart nginx"}); got != Ask {
		t.Fatalf("the same text without a host = %v, want ask", got)
	}
}

// A team is allowed to decide once, in configuration, that a named host may take a
// named operation without a dialog. The rule is written against the host, which is
// the point: it cannot be read as permission for every machine.
func TestRemoteCanBeAllowedByConfigurationForOneHost(t *testing.T) {
	e := engineFor("default", []Rule{
		{Action: ActionShellRemote, Resource: "staging-*:systemctl restart *", Effect: Allow},
	})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("staging-1", "systemctl restart nginx")}); got != Allow {
		t.Fatalf("configured staging allow = %v", got)
	}
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Ask {
		t.Fatalf("the same rule reached production: %v", got)
	}
}

// The mode says nothing further is asked, and it does not draw the line at the edge of the
// working tree: a write to a server, an opaque command through it, and restoring one of its
// snapshots are all answered by the wildcard. This is the deliberate cost of the name — a
// remote machine has no undo journal and no workspace boundary, so what is given up here is
// the last chance to see it happen. What still stops it is a configured denial (see
// TestPresetBypassStillDenies) or planning, which denies the remote actions outright.
func TestBypassAnswersRemoteWritesToo(t *testing.T) {
	e := engineFor("bypassPermissions", nil)
	if got := e.Check("edit", []string{"src/main.go"}); got != Allow {
		t.Fatalf("bypass edit = %v, want allow — the mode is what is being tested", got)
	}
	if got := e.Check("shell", []string{"rm -rf build"}); got != Allow {
		t.Fatalf("bypass local rm = %v, want allow", got)
	}
	for _, tc := range []struct{ action, command string }{
		{ActionShellRemote, "systemctl restart nginx"},
		{ActionShellRemoteOpaque, "bash -c x"},
		{ActionRemoteRestore, "restore 1a2b3c"},
	} {
		if got := e.Check(tc.action, []string{RemoteResource("prod-web", tc.command)}); got != Allow {
			t.Fatalf("bypass %s %s = %v, want allow", tc.action, tc.command, got)
		}
	}
	if got := e.Check(ActionShellRemoteRead, []string{RemoteResource("prod-web", "uptime")}); got != Allow {
		t.Fatalf("bypass remote read = %v, want allow", got)
	}
}

// Planning decides nothing anywhere, including the read half of a remote session:
// there is no version of "let me just look at the server" that a plan promised.
func TestPlanModeDeniesEveryRemoteAction(t *testing.T) {
	e := engineFor("plan", nil)
	for _, a := range []string{ActionShellRemote, ActionShellRemoteRead, ActionShellRemoteOpaque,
		ActionAttachRemote, ActionRemoteRestore} {
		if got := e.Check(a, []string{RemoteResource("prod-web", "uptime")}); got != Deny {
			t.Fatalf("plan %s = %v, want deny", a, got)
		}
	}
	// A stored approval does not reopen what plan mode closed.
	e.AddApproval(Rule{Action: ActionShellRemote, Resource: RemoteResource("prod-web", "uptime"), Effect: Allow})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "uptime")}); got != Deny {
		t.Fatalf("an approval outranked the plan floor: %v", got)
	}
}

// The hard layer can forbid a machine outright, and no approval or configured allow
// is an answer to it.
func TestRemotePolicyDenialBeatsApprovalAndConfig(t *testing.T) {
	rules := append(Defaults(), Rule{Action: ActionShellRemote, Resource: "prod-*:*", Effect: Allow})
	e := New(rules, []Rule{{Action: ActionShellRemote, Resource: "prod-*:*", Effect: Deny}})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Deny {
		t.Fatalf("configured allow over a policy deny = %v, want deny", got)
	}
	e.AddApproval(Rule{Action: ActionShellRemote, Resource: RemoteResource("prod-web", "systemctl restart nginx"), Effect: Allow})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Deny {
		t.Fatalf("an approval over a policy deny = %v, want deny", got)
	}
}

// The remote rules have to be in the base set, or a configuration that names nothing
// would let a remote write through `{*, *, Allow}`.
func TestRemoteRulesAreInTheDefaults(t *testing.T) {
	for _, r := range Defaults() {
		if r.Action == ActionShellRemote && r.Resource == "*" && r.Effect == Ask {
			return
		}
	}
	t.Fatal("Defaults() carries no remote floor")
}

// Going back is its own decision. The approval a person gave was read off a command line,
// and the untar that overwrites everything since then was not on it — so neither that
// approval nor a general remote-write grant can be the answer to a restore.
func TestRestoringIsNotCoveredByTheCommandItUndoes(t *testing.T) {
	e := engineFor("default", nil)
	e.AddApproval(Rule{Action: ActionShellRemote, Resource: RemoteResource("prod-web", "*"), Effect: Allow})
	if got := e.Check(ActionShellRemote, []string{RemoteResource("prod-web", "systemctl restart nginx")}); got != Allow {
		t.Fatalf("the host-wide write approval was not honoured: %v", got)
	}
	if got := e.Check(ActionRemoteRestore, []string{RemoteResource("prod-web", "restore 1a2b3c")}); got != Ask {
		t.Fatalf("a write approval answered a restore: %v", got)
	}

	grant := engineFor("default", nil)
	grant.AddApproval(Rule{Action: ActionRemoteRestore, Resource: RemoteResource("prod-web", "*"), Effect: Allow})
	if got := grant.Check(ActionRemoteRestore, []string{RemoteResource("prod-web", "restore 1a2b3c")}); got != Allow {
		t.Fatalf("a restore approval was not honoured: %v", got)
	}
	if got := grant.Check(ActionRemoteRestore, []string{RemoteResource("staging", "restore 1a2b3c")}); got != Ask {
		t.Fatalf("a restore approval crossed machines: %v", got)
	}
	// The handle is the copy being returned, so a grant widened past the machine is the
	// only widening possible, and it is refused.
	if got := grant.Check(ActionRemoteRestore, []string{"restore 1a2b3c"}); got != Ask {
		t.Fatalf("a restore named without a host was allowed through: %v", got)
	}
}
