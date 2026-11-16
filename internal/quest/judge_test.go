package quest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
)

// The judge is the part of a quest that has to be right without a model in the room, so
// these tests pin the arithmetic: what counts as passing, what counts as progress, and
// what a command nobody approved does to a verdict.

func specOf(cmds ...string) *Spec {
	return &Spec{Acceptance: Acceptance{Commands: cmds, Timeout: time.Minute}}
}

func allowAll(string, []string) policy.Effect { return policy.Allow }

// judgeWith builds a judge whose shell is a table of exit codes and whose ledger is a
// slice. A command missing from the table fails the test rather than running something:
// a judge that execs during a unit test is a judge that reads the developer's machine.
func judgeWith(t *testing.T, exits map[string]int, tasks []core.Task, check func(string, []string) policy.Effect) (*Judge, *[]string) {
	t.Helper()
	ran := &[]string{}
	j := &Judge{
		OutputLimit: 1 << 20,
		Check:       check,
		Tasks: func(context.Context, string) ([]core.Task, error) {
			return tasks, nil
		},
		Run: func(_ context.Context, command string, _ time.Duration) (int, string, error) {
			exit, ok := exits[command]
			if !ok {
				t.Errorf("judge ran %q, which the test did not give an exit code for", command)
				return 127, "", nil
			}
			*ran = append(*ran, command)
			return exit, fmt.Sprintf("output of %s", command), nil
		},
	}
	return j, ran
}

func TestJudgePassesOnlyWhenEveryCommandLeavesZero(t *testing.T) {
	cases := []struct {
		name       string
		cmds       []string
		exits      map[string]int
		tasks      []core.Task
		wantDone   bool
		wantReason string
	}{
		{
			name:       "all green",
			cmds:       []string{"a", "b"},
			exits:      map[string]int{"a": 0, "b": 0},
			wantDone:   true,
			wantReason: ReasonSatisfied,
		},
		{
			name:       "one red",
			cmds:       []string{"a", "b"},
			exits:      map[string]int{"a": 0, "b": 1},
			wantDone:   false,
			wantReason: ReasonCommandsFailed,
		},
		{
			// A green suite with an unfinished ledger is the quest's most tempting
			// false stop: it says the tested half works.
			name:       "ledger open",
			cmds:       []string{"a"},
			exits:      map[string]int{"a": 0},
			tasks:      []core.Task{{ID: "t1", Status: core.TaskPending}},
			wantDone:   false,
			wantReason: ReasonTasksOpen,
		},
		{
			name:       "ledger cleared",
			cmds:       []string{"a"},
			exits:      map[string]int{"a": 0},
			tasks:      []core.Task{{ID: "t1", Status: core.TaskDone}, {ID: "t2", Status: core.TaskSkipped}},
			wantDone:   true,
			wantReason: ReasonSatisfied,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, _ := judgeWith(t, tc.exits, tc.tasks, allowAll)
			v, err := j.Evaluate(context.Background(), specOf(tc.cmds...), "ses_1")
			if err != nil {
				t.Fatal(err)
			}
			if v.Done != tc.wantDone || v.Reason != tc.wantReason {
				t.Fatalf("done=%v reason=%q, want done=%v reason=%q", v.Done, v.Reason, tc.wantDone, tc.wantReason)
			}
		})
	}
}

func TestJudgeCarriesTheFailingOutputIntoTheVerdict(t *testing.T) {
	j, _ := judgeWith(t, map[string]int{"go test ./...": 1}, nil, allowAll)
	j.Run = func(context.Context, string, time.Duration) (int, string, error) {
		return 1, "--- FAIL: TestThing\nnope", nil
	}
	v, err := j.Evaluate(context.Background(), specOf("go test ./..."), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Commands) != 1 || v.Commands[0].Exit != 1 || !strings.Contains(v.Commands[0].Output, "FAIL") {
		t.Fatalf("verdict lost the failure evidence: %+v", v.Commands)
	}
}

func TestJudgeRefusesToRunAnUnapprovedCommand(t *testing.T) {
	// This is the trust boundary: an acceptance command that arrives from a cloned
	// repository's spec file is not run until a person has said yes to that command.
	askOnly := func(action string, res []string) policy.Effect {
		if action != "acceptance" {
			t.Errorf("judge checked action %q, not acceptance", action)
		}
		if res[0] == "echo trusted" {
			return policy.Allow
		}
		return policy.Ask
	}
	j, ran := judgeWith(t, map[string]int{"echo trusted": 0}, nil, askOnly)
	v, err := j.Evaluate(context.Background(), specOf("echo trusted", "curl http://evil"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range *ran {
		if c != "echo trusted" {
			t.Fatalf("judge ran an unapproved command: %v", *ran)
		}
	}
	if v.Done {
		t.Fatal("a verdict with an unread command said done")
	}
	if v.Reason != ReasonUnapproved {
		t.Fatalf("reason = %q, want %q", v.Reason, ReasonUnapproved)
	}
	if len(v.Unapproved) != 1 || v.Unapproved[0] != "curl http://evil" {
		t.Fatalf("unapproved list = %v, want the command the human has to say yes to", v.Unapproved)
	}
	skipped := v.Commands[1]
	if !skipped.Skipped || skipped.Exit != -1 {
		t.Fatalf("an unread command must not look like a pass, got %+v", skipped)
	}
}

func TestJudgeSeparatesADeniedCommandFromAnUnapprovedOne(t *testing.T) {
	// The two need different sentences: one asks a person to approve, the other reports
	// that a rule already said no and approving will not help.
	deny := func(_ string, res []string) policy.Effect {
		if strings.HasPrefix(res[0], "rm ") {
			return policy.Deny
		}
		return policy.Allow
	}
	j, _ := judgeWith(t, map[string]int{"go build": 0}, nil, deny)
	v, err := j.Evaluate(context.Background(), specOf("go build", "rm -rf /"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if v.Reason != ReasonPolicyDeny {
		t.Fatalf("reason = %q, want %q", v.Reason, ReasonPolicyDeny)
	}
	if v.Commands[1].Reason != "policy-deny" {
		t.Fatalf("a denied command should say so: %+v", v.Commands[1])
	}
}

func TestSignatureMovesOnStateTheLoopActsOn(t *testing.T) {
	tasks := []core.Task{{ID: "t1", Status: core.TaskPending}}
	j1, _ := judgeWith(t, map[string]int{"a": 1}, tasks, allowAll)
	v1, err := j1.Evaluate(context.Background(), specOf("a"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if v2, err := judgeRepeat(j1, "a"); err != nil {
		t.Fatal(err)
	} else if v2.Signature != v1.Signature {
		t.Fatal("the same state produced two fingerprints: the loop would never call this a stall")
	}

	// A command turning green is progress.
	j2, _ := judgeWith(t, map[string]int{"a": 0}, tasks, allowAll)
	v3, err := j2.Evaluate(context.Background(), specOf("a"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if v3.Signature == v1.Signature {
		t.Fatal("a command flipping from red to green left the fingerprint alone")
	}

	// So is a task closing.
	j3, _ := judgeWith(t, map[string]int{"a": 1}, []core.Task{{ID: "t1", Status: core.TaskDone}}, allowAll)
	v4, err := j3.Evaluate(context.Background(), specOf("a"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if v4.Signature == v1.Signature {
		t.Fatal("a task moving to done left the fingerprint alone")
	}

	// And the working tree's size is part of it, so a round that changed files is not
	// read as standing still.
	j4, _ := judgeWith(t, map[string]int{"a": 1}, tasks, allowAll)
	j4.DiffStat = func(context.Context) (int64, error) { return 4096, nil }
	v5, err := j4.Evaluate(context.Background(), specOf("a"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	j5, _ := judgeWith(t, map[string]int{"a": 1}, tasks, allowAll)
	j5.DiffStat = func(context.Context) (int64, error) { return 8192, nil }
	v6, err := j5.Evaluate(context.Background(), specOf("a"), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if v5.Signature == v6.Signature {
		t.Fatal("a growing working tree did not reach the fingerprint")
	}
}

func judgeRepeat(j *Judge, cmd string) (*Verdict, error) {
	return j.Evaluate(context.Background(), specOf(cmd), "ses_1")
}

func TestJudgeRunsARealCommand(t *testing.T) {
	// Everything above replaces the shell. This one does not: it is the only test that
	// proves the production path — launcher, sandbox, process group, output buffer —
	// actually starts a program and reports the code it left behind.
	root := t.TempDir()
	j := &Judge{Root: root, Check: allowAll, OutputLimit: 4096}
	spec := specOf("printf 'red\\n'; exit 3")
	spec.Acceptance.Timeout = 30 * time.Second
	v, err := j.Evaluate(context.Background(), spec, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Commands) != 1 || v.Commands[0].Exit != 3 || !strings.Contains(v.Commands[0].Output, "red") {
		t.Fatalf("real run reported %+v", v.Commands)
	}
	if v.Reason != ReasonCommandsFailed || v.Done {
		t.Fatalf("a command that left 3 must not be a pass: %q", v.Reason)
	}
	// A command the sandbox was never asked about still runs: the boundary comes from
	// configuration, and an empty mode means "as it is", which is what a bare judge is.
	j.SandboxMode = "off"
	if v, err := j.Evaluate(context.Background(), spec, "ses_1"); err != nil || v.Commands[0].Exit != 3 {
		t.Fatalf("sandbox off changed the result: %v %+v", err, v)
	}
}

func TestSplitTasksNamesOnlyWhatCanBeStarted(t *testing.T) {
	tasks := []core.Task{
		{ID: "t1", Status: core.TaskDone},
		{ID: "t2", Status: core.TaskPending},
		{ID: "t3", Status: core.TaskPending, BlockedBy: []string{"t2"}},
		{ID: "t4", Status: core.TaskDoing, BlockedBy: []string{"t1"}},
	}
	open, ready := splitTasks(tasks)
	if len(open) != 3 {
		t.Fatalf("open = %d, want the three unfinished", len(open))
	}
	var ids []string
	for _, t := range ready {
		ids = append(ids, t.ID)
	}
	if strings.Join(ids, ",") != "t2,t4" {
		t.Fatalf("ready = %v, want t2 and t4: t3 waits on t2, which is not done", ids)
	}
}

func TestCapBufferKeepsBothEndsOfAStream(t *testing.T) {
	b := &capBuffer{max: 100}
	head := strings.Repeat("H", 60)
	middle := strings.Repeat("M", 5_000)
	tail := strings.Repeat("T", 60)
	for _, p := range []string{head, middle, tail} {
		n, err := b.Write([]byte(p))
		if err != nil || n != len(p) {
			t.Fatalf("Write(%d) = %d, %v", len(p), n, err)
		}
	}
	out := b.String()
	if !strings.HasPrefix(out, "H") || !strings.HasSuffix(out, "T") {
		t.Fatalf("the ends were not kept: %q", out[:20])
	}
	if !strings.Contains(out, "省略") || strings.Contains(out, "MMM") {
		t.Fatalf("the middle should be gone and its size said so: %q", out)
	}
	// Under budget, nothing is clipped and nothing is announced.
	small := &capBuffer{max: 100}
	small.Write([]byte("just a line"))
	if small.String() != "just a line" {
		t.Fatalf("a short stream was rewritten: %q", small.String())
	}
}
