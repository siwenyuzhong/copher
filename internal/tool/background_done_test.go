package tool

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"copher/internal/shell"
	"copher/internal/testenv"
)

// A detached command that ends while the conversation is quiet has to reach the
// host, not just the person's notice popup: the notice says "the build finished"
// and only the host can start the turn that reads the output and answers.
func TestFinishedBackgroundCommandReportsToHost(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell through the tool layer")
	env := shellEnv(t, t.TempDir())
	done := make(chan shell.BackgroundInfo, 2)
	env.BackgroundDone = func(info shell.BackgroundInfo) { done <- info }

	raw, err := json.Marshal(map[string]any{
		"command": "echo stale output; exit 0", "background": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Shell{}).Execute(context.Background(), env, raw); err != nil {
		t.Fatal(err)
	}

	select {
	case info := <-done:
		if info.ID == "" {
			t.Fatal("the follow-up cannot name the task it is about")
		}
		if info.State != "finished" {
			t.Fatalf("state = %q, want the command's final state", info.State)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the host was never told the background command ended")
	}
}
