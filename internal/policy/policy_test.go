package policy

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"*", "anything/at/all", true},
		{"src/*", "src/a/b.go", true},
		{"src/*", "lib/a.go", false},
		{"*.env", "a/.env", true},
		{"*.env", "a/.env.example", false},
		{"*.env.*", "a/.env.local", true},
		{"read ?", "read a", true},
		{"read ?", "read ab", false},
		{"git status *", "git status", true},
		{"git status *", "git status --short", true},
		{"git status *", "git push", false},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.value); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.value, got, c.want)
		}
	}
}

func TestCheckOrderAndApprovals(t *testing.T) {
	e := New([]Rule{
		{Action: "*", Resource: "*", Effect: Allow},
		{Action: "read", Resource: "*.env", Effect: Ask},
		{Action: "shell", Resource: "rm *", Effect: Deny},
	}, []Rule{
		{Action: "read", Resource: "private/*", Effect: Deny},
	})

	if got := e.Check("read", []string{"config/.env"}); got != Ask {
		t.Fatalf("env read = %v, want ask", got)
	}
	if got := e.Check("read", []string{"main.go"}); got != Allow {
		t.Fatalf("normal read = %v, want allow", got)
	}
	if got := e.Check("read", []string{"main.go", "config/.env"}); got != Ask {
		t.Fatalf("mixed read = %v, want ask", got)
	}
	if got := e.Check("shell", []string{"rm -rf dist"}); got != Deny {
		t.Fatalf("rm = %v, want deny", got)
	}
	if got := e.Check("read", []string{"private/key"}); got != Deny {
		t.Fatalf("policy deny = %v, want deny", got)
	}

	e.AddApproval(Rule{Action: "read", Resource: "*.env"})
	if got := e.Check("read", []string{"config/.env"}); got != Allow {
		t.Fatalf("approved env read = %v, want allow", got)
	}
	// Policies still win over approvals.
	e.AddApproval(Rule{Action: "read", Resource: "private/key"})
	if got := e.Check("read", []string{"private/key"}); got != Deny {
		t.Fatalf("approval over policy = %v, want deny", got)
	}
}

func TestCheckNoMatchAsks(t *testing.T) {
	e := New(nil, nil)
	if got := e.Check("write", []string{"x"}); got != Ask {
		t.Fatalf("no rules = %v, want ask", got)
	}
}

func TestDefaultDangerousShell(t *testing.T) {
	e := New(Defaults(), nil)
	asks := []string{
		"rm -rf ./scratch",
		"rm -r build",
		"sudo rm -rf /",
		"dd if=/dev/zero of=/dev/sda",
		"chmod -R 777 /",
		"git push origin --force",
		"git reset --hard HEAD~1",
		"find . -name '*.log' -delete",
		"shutdown -h now",
		"go build ./... && rm -rf dist",
	}
	for _, cmd := range asks {
		if got := e.Check("shell", ShellSegments(cmd)); got != Ask {
			t.Errorf("Check(shell, %q) = %v, want ask", cmd, got)
		}
	}

	quiet := []string{
		"ls -la",
		"go test ./...",
		"git status --short",
		"rm report.txt",
		"cat README.md",
		"grep -r TODO .",
	}
	for _, cmd := range quiet {
		if got := e.Check("shell", ShellSegments(cmd)); got != Allow {
			t.Errorf("Check(shell, %q) = %v, want allow", cmd, got)
		}
	}

	// An explicit allow rule is later than the defaults, so it still wins.
	permissive := New(append(Defaults(), Rule{Action: "shell", Resource: "*", Effect: Allow}), nil)
	if got := permissive.Check("shell", ShellSegments("rm -rf ./scratch")); got != Allow {
		t.Errorf("configured allow = %v, want allow", got)
	}
}

// TestPathSpellingsCannotDodgeRules covers the case NormalizePath exists for: the
// resource a tool reports is whatever string the model wrote, while the write
// itself happens at the cleaned, absolute path. Matching only the first lets any
// subtree rule be walked around with a `..`.
func TestPathSpellingsCannotDodgeRules(t *testing.T) {
	const workdir = "/repo"
	e := New([]Rule{
		{Action: "*", Resource: "*", Effect: Allow},
		{Action: "edit", Resource: "vendor/**", Effect: Deny},
	}, nil)

	cases := []struct {
		name string
		in   []string
		want Effect
	}{
		{"plain path inside the allowed tree", []string{"src/a.go"}, Allow},
		{"traversal out of src and into vendor", []string{"src/../vendor/x.go"}, Deny},
		{"redundant segments", []string{"./vendor/./sub/../x.go"}, Deny},
		{"absolute spelling of a relative rule", []string{"/repo/vendor/x.go"}, Deny},
		{"parent escape that lands back inside", []string{"../repo/vendor/x.go"}, Deny},
		{"a different file is unaffected", []string{"src/b.go"}, Allow},
	}
	for _, c := range cases {
		if got := e.CheckIn("edit", c.in, workdir); got != c.want {
			t.Errorf("%s: CheckIn(edit, %v) = %v, want %v", c.name, c.in, got, c.want)
		}
	}

	// The same engine without a workspace still closes the lexical hole, because
	// cleaning does not need to know where the root is.
	if got := e.Check("edit", []string{"src/../vendor/x.go"}); got != Deny {
		t.Errorf("cleaned form without workdir = %v, want deny", got)
	}

	// Only path actions get expanded: a shell segment is a command line, and
	// cleaning it would change what the rule was written against.
	if got := e.CheckIn("shell", []string{"cat src/../vendor/x.go"}, workdir); got != Allow {
		t.Errorf("shell segment was rewritten: %v, want allow", got)
	}

	// A rule written relative to the workspace must not turn every write into an
	// ask now that the absolute spelling is also considered: a spelling no rule
	// speaks to is not an answer.
	relative := New([]Rule{{Action: "edit", Resource: "src/*", Effect: Allow}}, nil)
	if got := relative.CheckIn("edit", []string{"src/a.go"}, workdir); got != Allow {
		t.Errorf("relative allow rule broke = %v, want allow", got)
	}
	if got := relative.CheckIn("edit", []string{"lib/a.go"}, workdir); got != Ask {
		t.Errorf("path outside the allowed tree = %v, want ask", got)
	}
}

func TestShellSegments(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"go test ./... && rm -rf dist; echo ok", []string{"go test ./...", "rm -rf dist", "echo ok"}},
		{`echo "a;b" | grep a`, []string{`echo "a;b"`, "grep a"}},
		{"a || b", []string{"a", "b"}},
		{"echo $(a; b)", []string{"echo $(a; b)"}},
		{"  ls  ", []string{"ls"}},
		{"", []string{""}},
	}
	for _, c := range cases {
		got := ShellSegments(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("ShellSegments(%q) = %#v, want %#v", c.in, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("ShellSegments(%q)[%d] = %q, want %q", c.in, i, got[i], c.want[i])
			}
		}
	}
}
