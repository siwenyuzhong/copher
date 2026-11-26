package tool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/shell"
	"copher/internal/testenv"
	"time"
)

// A background subagent answers with a notice instead of a tool result, so what
// it found reaches the user when it finishes rather than when it was started.
func TestBackgroundSubagentReportsBack(t *testing.T) {
	cases := []struct {
		name    string
		spawn   func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error)
		level   string
		body    string
		inTitle bool
	}{
		{
			name: "finished",
			spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
				return core.SpawnResult{Text: "结论在这里"}, nil
			},
			level: "info", body: "结论在这里",
		},
		{
			name: "failed",
			spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
				return core.SpawnResult{}, errors.New("boom")
			},
			level: "error", body: "boom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			notices := make(chan map[string]any, 1)
			env := &Env{
				Spawn: tc.spawn,
				Notify: func(typ string, data any) {
					if typ != core.EvNotice {
						return
					}
					if m, ok := data.(map[string]any); ok {
						notices <- m
					}
				},
			}
			raw, err := json.Marshal(map[string]any{
				"agent": "scout", "prompt": "看一下", "background": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := Subagent{}.Execute(context.Background(), env, raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(res.Output, "background") {
				t.Fatalf("starting in the background should return immediately: %q", res.Output)
			}
			select {
			case got := <-notices:
				if got["level"] != tc.level {
					t.Fatalf("level = %v, want %s", got["level"], tc.level)
				}
				if got["body"] != tc.body {
					t.Fatalf("body = %v, want %s", got["body"], tc.body)
				}
				for _, field := range []string{"message", "title"} {
					if !strings.Contains(asString(got[field]), "scout") {
						t.Fatalf("%s = %v, want the agent name in it", field, got[field])
					}
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the background result never arrived")
			}
		})
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// A background command is asked to keep running after the turn that started it, and
// a notice is only a block in the transcript when it carries a body.
func TestBackgroundShellOutlivesItsTurn(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell through the tool layer")
	env := shellEnv(t, t.TempDir())
	notices := make(chan map[string]any, 1)
	env.Notify = func(typ string, data any) {
		if typ != core.EvNotice {
			return
		}
		if m, ok := data.(map[string]any); ok {
			notices <- m
		}
	}
	raw, err := json.Marshal(map[string]any{
		"command": "sleep 0.4; echo survived-the-turn", "background": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	res, err := Shell{}.Execute(ctx, env, raw)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Started background command") {
		t.Fatalf("output = %q", res.Output)
	}
	// The turn ends here, which is where a command inheriting the turn's context
	// would be killed instead of finishing.
	cancel()

	select {
	case got := <-notices:
		body, _ := got["body"].(string)
		if !strings.Contains(body, "survived-the-turn") {
			t.Fatalf("the notice body is missing what the command printed: %q", body)
		}
		if strings.Contains(body, "killed") {
			t.Fatalf("the command was killed with the turn: %q", body)
		}
		if !strings.Contains(body, "finished") {
			t.Fatalf("body = %q, want it to say how the command ended", body)
		}
		// The notice is a summary of a log the registry still holds, so it names the
		// handle the reader needs to go ask for the rest of it.
		list := env.Background.List(env.SessionID)
		if len(list) != 1 || !strings.Contains(body, list[0].ID) {
			t.Fatalf("body = %q, want it to name the command the log belongs to", body)
		}
		for _, field := range []string{"title", "message"} {
			if !strings.Contains(asString(got[field]), "survived-the-turn") {
				t.Fatalf("%s = %v, want the command named in it", field, got[field])
			}
		}
		if got["level"] != "info" {
			t.Fatalf("level = %v", got["level"])
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the background command never reported back")
	}
}

// The door back in. A command the model started and walked away from used to be
// nothing but a pid printed in a line of text: its output could not be read, and the
// only thing that ever stopped it was its own deadline.
func TestBackgroundCommandIsReadableAndStoppable(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell through the tool layer")
	env := shellEnv(t, t.TempDir())
	notices := make(chan map[string]any, 1)
	env.Notify = func(typ string, data any) {
		if typ != core.EvNotice {
			return
		}
		if m, ok := data.(map[string]any); ok {
			notices <- m
		}
	}
	raw, err := json.Marshal(map[string]any{
		"command": "sleep 30; echo should-never-print", "background": true, "timeout": 60000,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Shell{}.Execute(context.Background(), env, raw)
	if err != nil {
		t.Fatal(err)
	}
	list := env.Background.List(env.SessionID)
	if len(list) != 1 {
		t.Fatalf("the command was not registered: %q", res.Output)
	}
	b := list[0]
	if !strings.Contains(res.Output, b.ID) || !strings.Contains(res.Output, "background tool") {
		t.Fatalf("the answer did not name the handle the next call needs: %q", res.Output)
	}

	// One screen shows the detached command beside the shells and terminals, so a
	// kill is aimed at a name the model can see rather than at a guess.
	res, err = call(t, Background{}, env, map[string]any{"op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, b.ID) || !strings.Contains(res.Output, "running") {
		t.Fatalf("list = %q", res.Output)
	}
	if !strings.Contains(res.Output, "Persistent shells") || !strings.Contains(res.Output, "Terminals") {
		t.Fatalf("list left out the other kinds of live process: %q", res.Output)
	}
	// The deadline and the ceiling are both in the listing: "will it still be alive
	// when I come back" and "may I start another" are the two questions a model has
	// to answer before it plans around a detached command.
	if !strings.Contains(res.Output, "of its 1m0s left") || !strings.Contains(res.Output, "(limit 8)") {
		t.Fatalf("list left out the deadline or the ceiling: %q", res.Output)
	}

	// Reading what it has printed so far must not disturb it.
	res, err = call(t, Background{}, env, map[string]any{"op": "read", "id": b.ID, "waitMs": 100})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Still running") {
		t.Fatalf("read = %q", res.Output)
	}
	if b.State() != shell.BgRunning {
		t.Fatal("a read stopped the command it was only supposed to look at")
	}

	res, err = call(t, Background{}, env, map[string]any{"op": "kill", "id": b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Killed "+b.ID) {
		t.Fatalf("kill = %q", res.Output)
	}
	if b.Kind() != shell.ExitKilled {
		t.Fatalf("kind = %v, want the kill to be reported as a kill", b.Kind())
	}
	// The command is a sleep, so the kill has to reach it before the echo does: a
	// registry entry marked dead while the process carried on would print this line.
	select {
	case got := <-notices:
		body, _ := got["body"].(string)
		if strings.Contains(body, "should-never-print") {
			t.Fatalf("the command ran on after being killed: %q", body)
		}
		if !strings.Contains(body, "killed") {
			t.Fatalf("the notice did not say the command was killed: %q", body)
		}
		if got["level"] != "info" {
			t.Fatalf("a kill the model asked for is news, not a failure: %v", got["level"])
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a killed command never reported back")
	}
	// Killing twice is not a failure and not a lie either: the second answer says the
	// command had already gone.
	res, err = call(t, Background{}, env, map[string]any{"op": "kill", "id": b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "already") {
		t.Fatalf("second kill = %q", res.Output)
	}
	// And the log of a finished command stays readable.
	res, err = call(t, Background{}, env, map[string]any{"op": "read", "id": b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "killed") || !strings.Contains(res.Output, "command is done") {
		t.Fatalf("read after kill = %q", res.Output)
	}
	// The tool is a door onto processes, so a socket with nobody behind it must not
	// open it by default.
	if action, resources, err := (Background{}).Authorize(multiInput(t, map[string]any{"op": "kill", "id": "bg1"})); err != nil || action != "shell" || resources[0] != "background:kill" {
		t.Fatalf("authorize = %q %v %v", action, resources, err)
	}
	if (Background{}).Mutating() || !CanExecute(Background{}) {
		t.Fatal("background reads and stops processes without touching the workspace")
	}
	if _, err := call(t, Background{}, env, map[string]any{"op": "nope"}); err == nil {
		t.Fatal("an unknown op was accepted")
	}
}

// A background command that outlives its caller has to be bounded some way or other,
// since "start a server per tool call" is one mistake away from filling the machine.
func TestBackgroundCommandsAreBounded(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell through the tool layer")
	env := shellEnv(t, t.TempDir())
	env.Config.Shell.MaxBackground = 1
	// The bound comes from the configuration and is passed on by the tool, so the
	// tool is where the test proves it works.
	start := map[string]any{"command": "sleep 30", "background": true, "timeout": 60000}
	if _, err := call(t, Shell{}, env, start); err != nil {
		t.Fatal(err)
	}
	_, err := call(t, Shell{}, env, start)
	if err == nil || !strings.Contains(err.Error(), "kill one") {
		t.Fatalf("the second command was accepted: %v", err)
	}
	// A different conversation is a different budget.
	env.SessionID = "ses_other"
	if _, err := call(t, Shell{}, env, start); err != nil {
		t.Fatalf("another session should not be charged for this one's processes: %v", err)
	}
	// A command cannot be read or killed by a conversation that did not start it,
	// however precisely it names the id, and a listing does not reach across either.
	if _, err := call(t, Background{}, env, map[string]any{"op": "read", "id": "bg1"}); err == nil {
		t.Fatal("another session's command was readable")
	}
	if _, err := call(t, Background{}, env, map[string]any{"op": "kill", "id": "bg1"}); err == nil {
		t.Fatal("another session's command was killable")
	}
	res, err := call(t, Background{}, env, map[string]any{"op": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "bg1 ") {
		t.Fatalf("the listing reached across conversations: %q", res.Output)
	}
	// Nothing to run is not a command, and no deadline is not a background command:
	// the deadline is the last lever against an orphan.
	if _, err := env.Background.Start(context.Background(), shell.BackgroundOptions{
		Scope: env.SessionID, Timeout: time.Minute,
	}); err == nil {
		t.Fatal("an empty command line was accepted")
	}
	if _, err := env.Background.Start(context.Background(), shell.BackgroundOptions{
		Scope: env.SessionID, Exe: "/bin/sh",
	}); err == nil {
		t.Fatal("an unbounded background command was accepted")
	}
}

// Deleting a conversation must not leave its servers running under a handle nobody
// can reach any more.
func TestBackgroundScopeIsRemoved(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell through the tool layer")
	env := shellEnv(t, t.TempDir())
	b, err := env.Background.Start(context.Background(), shell.BackgroundOptions{
		Scope: env.SessionID, Command: "sleep 30", Exe: "/bin/sh", Args: []string{"-c", "sleep 30"},
		Dir: env.Workdir, Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := env.Background.RemoveScope(env.SessionID); got != 1 {
		t.Fatalf("RemoveScope = %d", got)
	}
	if len(env.Background.List(env.SessionID)) != 0 {
		t.Fatal("the command is still listed")
	}
	// And reading an id that is gone says so rather than returning an empty log, which
	// a model would read as "the command printed nothing".
	if _, err := call(t, Background{}, env, map[string]any{"op": "read", "id": b.ID}); err == nil {
		t.Fatal("an unknown id was accepted")
	}
	if _, err := call(t, Background{}, env, map[string]any{"op": "read"}); err == nil {
		t.Fatal("a read without an id was accepted")
	}
}

func TestLongSleepWithoutBackgroundRegistryFailsImmediately(t *testing.T) {
	env := &Env{SessionID: "ses_sleep", Config: config.Default()}
	start := time.Now()
	_, err := call(t, Sleep{}, env, map[string]any{"seconds": 60})
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("long sleep without a registry = %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the unavailable background path blocked for %s", elapsed)
	}
}

func TestLongSleepStartsBackgroundTask(t *testing.T) {
	env := &Env{
		SessionID:  "ses_sleep",
		Config:     config.Default(),
		Background: shell.NewBackgrounds(),
	}
	t.Cleanup(func() { env.Background.RemoveAll() })
	events := make(chan shell.BackgroundInfo, 4)
	env.Notify = func(typ string, data any) {
		if typ != core.EvBackgroundUpdated {
			return
		}
		if d, ok := data.(map[string]any); ok {
			if task, ok := d["task"].(shell.BackgroundInfo); ok {
				events <- task
			}
		}
	}
	start := time.Now()
	res, err := call(t, Sleep{}, env, map[string]any{"seconds": 60})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("long sleep blocked for %s", elapsed)
	}
	if !strings.Contains(res.Output, "background") || !strings.Contains(res.Output, "Do not call sleep again") {
		t.Fatalf("background sleep result = %q", res.Output)
	}
	var task shell.BackgroundInfo
	select {
	case task = <-events:
	case <-time.After(time.Second):
		t.Fatal("no background.updated event")
	}
	if task.Kind != shell.TaskWait || task.State != shell.BgRunning {
		t.Fatalf("started task = %+v", task)
	}
	read, err := call(t, Background{}, env, map[string]any{"op": "read", "id": task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read.Output, "Still running") {
		t.Fatalf("read = %q", read.Output)
	}
	if _, err := call(t, Background{}, env, map[string]any{"op": "kill", "id": task.ID}); err != nil {
		t.Fatal(err)
	}
	select {
	case task = <-events:
		if task.State != "killed" {
			t.Fatalf("killed task = %+v", task)
		}
	case <-time.After(time.Second):
		t.Fatal("no kill event")
	}
}
