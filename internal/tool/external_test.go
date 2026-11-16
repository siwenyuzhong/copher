package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

func TestReadOutsideWorkspaceAsks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	file := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(file, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var asked []string
	env := &Env{
		Workdir: root,
		Root:    root,
		CallID:  "call_read",
		Config:  &config.Config{},
		Ask: func(_ context.Context, check core.PermissionCheck) (core.Decision, error) {
			asked = append(asked, check.Action+" "+check.Resources[0])
			// The call id travels with the check: a mid-execution ask is a decision the
			// trail has to attach an outcome to later, and only this call says which.
			if check.CallID != "call_read" {
				t.Errorf("the permission check carries no tool call: %+v", check)
			}
			return core.DecisionReject, nil
		},
	}
	in, _ := json.Marshal(map[string]string{"path": file})
	if _, err := (Read{}).Execute(context.Background(), env, in); err == nil {
		t.Fatal("expected rejection")
	}
	if len(asked) != 1 || asked[0] != "external_directory "+file {
		t.Fatalf("asked = %#v", asked)
	}

	env.Ask = func(context.Context, core.PermissionCheck) (core.Decision, error) {
		return core.DecisionOnce, nil
	}
	if _, err := (Read{}).Execute(context.Background(), env, in); err != nil {
		t.Fatalf("approved read failed: %v", err)
	}
}

func TestReadInsideWorkspaceDoesNotAsk(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "ok.txt")
	if err := os.WriteFile(file, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &Env{
		Workdir: root,
		Root:    root,
		Config:  &config.Config{},
		Ask: func(_ context.Context, check core.PermissionCheck) (core.Decision, error) {
			t.Fatalf("unexpected permission request: %s %v", check.Action, check.Resources)
			return core.DecisionReject, nil
		},
	}
	in, _ := json.Marshal(map[string]string{"path": file})
	if _, err := (Read{}).Execute(context.Background(), env, in); err != nil {
		t.Fatal(err)
	}
}
