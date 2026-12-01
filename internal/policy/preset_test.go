package policy

import "testing"

// engineFor assembles the layers the session actor uses: base defaults, the
// ASK floor, the configured rules, the mode's widening rules, then the mode's
// hard denials.
func engineFor(mode string, extra []Rule) *Engine {
	rules := append(Defaults(), ModeAsks(mode)...)
	rules = append(rules, extra...)
	rules = append(rules, Preset(mode)...)
	return New(rules, PresetPolicies(mode))
}

func TestPresetDefaultAsksEveryMutation(t *testing.T) {
	e := engineFor("default", nil)
	if got := e.Check("edit", []string{"a/b.go"}); got != Ask {
		t.Fatalf("default edit = %v, want ask (the ASK floor covers every mutation)", got)
	}
	if got := e.Check("shell", ShellSegments("rm 1.txt")); got != Ask {
		t.Fatalf("default rm = %v, want ask", got)
	}
	// Read-only exploration stays quiet; that is what the whitelist is for.
	if got := e.Check("shell", ShellSegments("ls -la")); got != Allow {
		t.Fatalf("default plain ls = %v, want allow", got)
	}
	if got := e.Check("shell", ShellSegments("cat main.go")); got != Allow {
		t.Fatalf("default cat = %v, want allow", got)
	}
	// A chain is only as safe as its riskiest segment.
	if got := e.Check("shell", ShellSegments("ls -la && rm 1.txt")); got != Ask {
		t.Fatalf("default chained ls&&rm = %v, want ask", got)
	}
	if got := e.Check("git", []string{"git:commit"}); got != Ask {
		t.Fatalf("default git:commit = %v, want ask", got)
	}
	// Read-only tools stay quiet; ASK means "ask before you change things".
	if got := e.Check("read", []string{"main.go"}); got != Allow {
		t.Fatalf("default read = %v, want allow", got)
	}
	// The floor sits under the configured rules, so a configured allow wins
	// even over a command the whitelist does not cover.
	permissive := engineFor("default", []Rule{{Action: "shell", Resource: "*", Effect: Allow}})
	if got := permissive.Check("shell", ShellSegments("rm 1.txt")); got != Allow {
		t.Fatalf("configured shell allow = %v, want allow", got)
	}
	if r := PresetPolicies("default"); r != nil {
		t.Fatalf("default hard layer = %v, want none", r)
	}
}

func TestPresetAcceptEdits(t *testing.T) {
	e := engineFor("acceptEdits", nil)
	if got := e.Check("edit", []string{"src/main.go"}); got != Allow {
		t.Fatalf("acceptEdits edit = %v, want allow", got)
	}
	// Trusting edits says nothing about running commands.
	if got := e.Check("shell", ShellSegments("rm -rf build")); got != Ask {
		t.Fatalf("acceptEdits dangerous shell = %v, want ask", got)
	}
	if got := e.Check("external_directory", []string{"/tmp/x"}); got != Allow {
		t.Fatalf("acceptEdits outside path = %v, want allow from the base rule", got)
	}
}

// The mode is named bypassPermissions, so nothing it governs may still ask: a person who
// picked it is not going to read a re-stated danger list as part of the deal. What keeps
// its teeth are the layers that are not permissions — see TestPresetBypassStillDenies.
func TestPresetBypassAsksNothing(t *testing.T) {
	e := engineFor("bypassPermissions", nil)
	if got := e.Check("edit", []string{"src/main.go"}); got != Allow {
		t.Fatalf("bypass edit = %v, want allow", got)
	}
	if got := e.Check("external_directory", []string{"/etc/hosts"}); got != Allow {
		t.Fatalf("bypass outside path = %v, want allow", got)
	}
	if got := e.Check("shell", ShellSegments("ls -la")); got != Allow {
		t.Fatalf("bypass ordinary shell = %v, want allow", got)
	}
	for _, cmd := range []string{
		"rm -rf build", "sudo chmod -R 777 /", "git reset --hard HEAD~1", "git push --force origin main",
		"docker rm -v everything", "kubectl delete namespace prod",
	} {
		if got := e.Check("shell", ShellSegments(cmd)); got != Allow {
			t.Errorf("bypass %q = %v, want allow", cmd, got)
		}
	}
	if got := e.Check("read", []string{".env"}); got != Allow {
		t.Fatalf("bypass reading an env file = %v, want allow", got)
	}
}

// What the mode cannot reach: the hard deny layer is evaluated after rules and after every
// stored approval, so a configured `policies` denial survives the switch to bypass.
func TestPresetBypassStillDenies(t *testing.T) {
	e := New(append(Defaults(), Preset("bypassPermissions")...), []Rule{
		{Action: "shell", Resource: "rm -rf / *", Effect: Deny},
	})
	if got := e.Check("shell", ShellSegments("rm -rf / etc")); got != Deny {
		t.Fatalf("configured deny under bypass = %v, want deny", got)
	}
	if got := e.Check("shell", ShellSegments("ls -la")); got != Allow {
		t.Fatalf("bypass ls = %v, want allow", got)
	}
}

func TestPresetFullAccessAllowsEverythingButHardDenials(t *testing.T) {
	e := engineFor("fullAccess", nil)
	for _, tc := range []struct {
		action string
		args   []string
	}{
		{"edit", []string{"src/main.go"}},
		{"read", []string{"app/.env"}},
		{"external_directory", []string{"/etc/hosts"}},
		{"shell", ShellSegments("rm -rf build")},
		{"git", []string{"git:commit"}},
		{"browser", []string{"https://example.com"}},
		{"acceptance", []string{"go test ./..."}},
	} {
		if got := e.Check(tc.action, tc.args); got != Allow {
			t.Errorf("fullAccess %s %v = %v, want allow", tc.action, tc.args, got)
		}
	}

	e = New(append(Defaults(), Preset("fullAccess")...), []Rule{
		{Action: "shell", Resource: "rm -rf / *", Effect: Deny},
	})
	if got := e.Check("shell", ShellSegments("rm -rf / etc")); got != Deny {
		t.Fatalf("configured deny under fullAccess = %v, want deny", got)
	}
}

// TestPresetPlanBeatsStoredApproval is the reason planning lives in the hard deny
// layer: an "always allow edit" recorded in an earlier session must not survive
// the switch to plan.
func TestPresetPlanBeatsStoredApproval(t *testing.T) {
	e := engineFor("plan", nil)
	if got := e.Check("edit", []string{"src/main.go"}); got != Deny {
		t.Fatalf("plan edit = %v, want deny", got)
	}
	if got := e.Check("shell", ShellSegments("ls -la")); got != Deny {
		t.Fatalf("plan shell = %v, want deny", got)
	}
	e.AddApproval(Rule{Action: "edit", Resource: "*"})
	e.AddApproval(Rule{Action: "shell", Resource: "*"})
	if got := e.Check("edit", []string{"src/main.go"}); got != Deny {
		t.Fatalf("plan edit over approval = %v, want deny", got)
	}
	if got := e.Check("shell", ShellSegments("ls -la")); got != Deny {
		t.Fatalf("plan shell over approval = %v, want deny", got)
	}
	// Reading is untouched: planning is a research mode, not a locked one.
	if got := e.Check("read", []string{"src/main.go"}); got != Allow {
		t.Fatalf("plan read = %v, want allow", got)
	}
	// The gate action is not a policy concern: nothing denies it, and the actor
	// asks the client for it without consulting this engine at all.
	if got := e.Check("plan", []string{"switch:build"}); got != Allow {
		t.Fatalf("plan gate through the engine = %v, want the base allow (the gate must bypass it)", got)
	}
}

func TestPresetUnknownModeAddsNothing(t *testing.T) {
	if r := Preset("nonsense"); r != nil {
		t.Errorf("Preset(nonsense) = %v, want none", r)
	}
	if r := PresetPolicies("nonsense"); r != nil {
		t.Errorf("PresetPolicies(nonsense) = %v, want none", r)
	}
}

func TestPresetGitWritesAskAndPlanDenies(t *testing.T) {
	// Inspecting the repository is as quiet as reading a file, in every mode.
	for _, mode := range []string{"default", "acceptEdits", "plan", "bypassPermissions", "fullAccess"} {
		e := engineFor(mode, nil)
		for _, op := range []string{"git:status", "git:diff", "git:log", "git:show"} {
			if got := e.Check("git", []string{op}); got != Allow {
				t.Fatalf("%s %s = %v, want allow", mode, op, got)
			}
		}
	}
	for _, op := range MutatingGitOps {
		if got := engineFor("default", nil).Check("git", []string{"git:" + op}); got != Ask {
			t.Fatalf("default git:%s = %v, want ask", op, got)
		}
		// The mode says nobody is asked again, so a branch being moved is the agent's
		// business; only a configured denial can hold it back.
		if got := engineFor("bypassPermissions", nil).Check("git", []string{"git:" + op}); got != Allow {
			t.Fatalf("bypass git:%s = %v, want allow", op, got)
		}
	}

	// Planning cannot commit — not even over an approval recorded earlier.
	e := engineFor("plan", nil)
	e.AddApproval(Rule{Action: "git", Resource: "git:commit", Effect: Allow})
	for _, op := range MutatingGitOps {
		if got := e.Check("git", []string{"git:" + op}); got != Deny {
			t.Fatalf("plan git:%s over approval = %v, want deny", op, got)
		}
	}
}

// A quest's acceptance command is a person's decision about running repository text in
// this machine's shell, and bypassPermissions' `{*, *, Allow}` answers it as if somebody
// had made that decision. Check is therefore the wrong question, which is what
// ApprovedExactly exists to ask: it reads the approval records and nothing else.
func TestApprovedExactlyIgnoresTheBypassCatchAll(t *testing.T) {
	const cmd = `go test ./...`
	e := engineFor("bypassPermissions", nil)
	if got := e.Check("acceptance", []string{cmd}); got != Allow {
		t.Fatalf("bypass acceptance = %v, want allow: that is the widening, not the point", got)
	}
	if e.ApprovedExactly("acceptance", cmd) {
		t.Fatal("the mode's catch-all was read as a person's approval")
	}

	e.AddApproval(Rule{Action: "acceptance", Resource: cmd})
	if !e.ApprovedExactly("acceptance", cmd) {
		t.Fatal("the recorded approval is not visible")
	}
	// Pinned to the string: an approval for one command says nothing about its neighbour.
	if e.ApprovedExactly("acceptance", cmd+" -count=1") {
		t.Fatal("an approval covered a different command")
	}
	// And a wildcard rule is not somebody's yes about this command either.
	wild := engineFor("bypassPermissions", []Rule{{Action: "acceptance", Resource: "*", Effect: Allow}})
	if wild.ApprovedExactly("acceptance", cmd) {
		t.Fatal("a configuration rule was read as an approval")
	}

	// A plain mode with no approval asks, exactly as the widened one does: the answer
	// does not come from the mode at all.
	if engineFor("acceptEdits", nil).ApprovedExactly("acceptance", cmd) {
		t.Fatal("acceptEdits supplied an approval")
	}
}
