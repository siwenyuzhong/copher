package agent

import (
	"strings"
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// Shell runs `ls` and `rm` through one door, and git reads through status as
// honestly as it writes through commit. The static Mutating() flag therefore
// cannot answer what the gates ask — did THIS call change the workspace — and a
// turn whose only traffic was questions (the disk check that goes and runs
// `df -h` over ssh) must owe neither a verification round nor a review.
func TestTurnEvidenceReadsPerCallNotPerTool(t *testing.T) {
	re := acceptanceRegex(nil)
	tools := map[string]tool.Tool{}
	for _, tl := range tool.Catalog(nil).List(nil, nil) {
		tools[tl.Name()] = tl
	}
	cases := []struct {
		name        string
		tool        string
		args        map[string]any
		wantMutated bool
	}{
		{"ls is a read", "shell", map[string]any{"command": "ls -la"}, false},
		{"df is a read", "shell", map[string]any{"command": "df -h"}, false},
		{"git status is a read", "git", map[string]any{"op": "status"}, false},
		{"git log is a read", "git", map[string]any{"op": "log"}, false},
		{"git commit writes", "git", map[string]any{"op": "commit", "message": "x"}, true},
		{
			"the remote query typed through ssh changes nothing here",
			"shell",
			map[string]any{"command": "sshpass -p 'hunter2' ssh root@10.0.0.8 'df -h && df -i'"},
			false,
		},
		{
			"ssh without the wrapper is still a line about the far shell",
			"shell",
			map[string]any{"command": "ssh prod-web uptime"},
			false,
		},
		{
			"a command aimed at the host argument writes nothing here",
			"shell",
			map[string]any{"command": "rm -rf /var/tmp/x", "host": "prod-web"},
			false,
		},
		{
			"a masked credential still parses as the read it was",
			"shell",
			map[string]any{"command": "sshpass -p [redacted ssh password] ssh root@10.0.0.8 df -h"},
			false,
		},
		{"a redirect writes", "shell", map[string]any{"command": "echo built > report.txt"}, true},
		{"rm writes", "shell", map[string]any{"command": "rm -f old.txt"}, true},
		{"cp writes", "shell", map[string]any{"command": "cp a.txt b.txt"}, true},
		{
			"a remote read chained to a local write is still a write turn",
			"shell",
			map[string]any{"command": "ssh prod-web uptime && echo ok > note.txt"},
			true,
		},
		{
			"an unreadable interpreter is not counted as a named change",
			"shell",
			map[string]any{"command": "bash install.sh"},
			false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mutated, _ := turnEvidence([]*core.Part{callPart(c.tool, c.args)}, tools, re)
			if mutated != c.wantMutated {
				t.Fatalf("mutated = %v, want %v (%v)", mutated, c.wantMutated, c.args)
			}
		})
	}
}

// The reviewer is pointed at names. A remote query names no workspace file, a
// read names none, and what the turn really overwrote — the file after the `>`
// and the arguments of rm/touch — has to survive without a write tool, or the
// gate goes blind on exactly the turns that scribbled on the tree.
func TestTouchedPathsNamesShellWritesNotRemoteQueries(t *testing.T) {
	byName := map[string]tool.Tool{}
	for _, tl := range tool.Catalog(nil).List(nil, nil) {
		byName[tl.Name()] = tl
	}
	calls := []*core.Part{
		callPart("shell", map[string]any{"command": "df -h"}),
		callPart("shell", map[string]any{"command": "sshpass -p 'hunter2' ssh prod-web 'df -h'"}),
		callPart("git", map[string]any{"op": "status"}),
		callPart("shell", map[string]any{"command": "cat notes.txt > report.md"}),
		callPart("shell", map[string]any{"command": "rm -f stale.txt"}),
		callPart("shell", map[string]any{"command": "echo noise > /dev/null 2>&1"}),
		callPart("shell", map[string]any{"command": "touch NOTES.md"}),
	}
	got := strings.Join(touchedPaths(calls, byName), ",")
	for _, want := range []string{"report.md", "stale.txt", "NOTES.md"} {
		if !strings.Contains(got, want) {
			t.Fatalf("touched %q lost %q", got, want)
		}
	}
	for _, bad := range []string{"hunter2", "/dev/null", "notes.txt", "df", "prod-web"} {
		if strings.Contains(got, bad) {
			t.Fatalf("touched %q names %q, which the turn did not write to", got, bad)
		}
	}
}

// A mover line's effect lives on whichever side its words put the colon: a pull
// lands bytes on this disk, and the reviewer has to be pointed at the directory
// they landed in; a push writes over there, which the remote rules and the
// per-machine ask already govern. And a redirect inside quotes is parsed by the
// far shell, not this one — reading the line as a shell reads it is what keeps
// `ssh prod 'df > /tmp/x'` out of the local gates.
func TestEvidenceReadsMoversByWhichSideTheyWrite(t *testing.T) {
	re := acceptanceRegex(nil)
	byName := map[string]tool.Tool{}
	for _, tl := range tool.Catalog(nil).List(nil, nil) {
		byName[tl.Name()] = tl
	}
	cases := []struct {
		name        string
		cmd         string
		wantMutated bool
		wantTouched string // a touched entry that must appear, "" for none required
	}{
		{"a pull writes here", "scp -r prod:/var/log ./logs", true, "logs"},
		{"an rsync mirror writes here", "rsync -az rsync://mirror.example/debian ./mirror", true, "mirror"},
		{"a pull with a quoted local end writes here", "scp prod:/etc/hosts 'hosts.backup'", true, "hosts.backup"},
		{"a push writes over there", "scp report.txt prod:/tmp/", false, ""},
		{"an ssh with a payload writes over there", "ssh prod 'df -h'", false, ""},
		{"a redirect inside the payload is the far shell's", "ssh prod 'df > /tmp/x.txt'", false, ""},
		{"a redirect outside the quotes lands here", "ssh prod df > out.txt", true, "out.txt"},
		{"an interactive ssh names nothing here", "ssh prod-web", false, ""},
		{"a pull past a swallowed device still names its end", "scp prod:/x ./y 2>/dev/null", true, "y"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			part := callPart("shell", map[string]any{"command": c.cmd})
			mutated, _ := turnEvidence([]*core.Part{part}, byName, re)
			if mutated != c.wantMutated {
				t.Fatalf("mutated = %v, want %v (%q)", mutated, c.wantMutated, c.cmd)
			}
			touched := strings.Join(touchedPaths([]*core.Part{part}, byName), ",")
			if !c.wantMutated && touched != "" {
				t.Fatalf("a turn that wrote nothing here touched %q", touched)
			}
			if c.wantTouched != "" && !strings.Contains(touched, c.wantTouched) {
				t.Fatalf("touched %q lost %q", touched, c.wantTouched)
			}
		})
	}
}

// Quoted arguments are files too: the reviewer's list gains the name a shell
// would hand to rm, and a redirect written inside quotes gains nothing, because
// no local file was pointed at.
func TestWriteTargetsReadsQuotesAsShellsDo(t *testing.T) {
	got := strings.Join(writeTargets(`rm -rf 'old dir'`), "|")
	if got != "old dir" {
		t.Errorf("writeTargets(%q) = %q, want the one quoted name", `rm -rf 'old dir'`, got)
	}
	if got := writeTargets(`echo 'a > b'`); len(got) != 0 {
		t.Errorf("a redirect inside quotes wrote nothing here, got %q", got)
	}
	if got := strings.Join(writeTargets(`echo built > "report.txt"`), "|"); got != "report.txt" {
		t.Errorf("a quoted target was lost: %q", got)
	}
}
