package main

import (
	"os"

	"github.com/egoist/mygo"
)

// chooseWorkspace asks the user for a directory to run copher in. A native
// directory picker is used, matching the Tauri shell's "choose workspace"
// flow. The environment variable COPHER_WORKSPACE, when set, bypasses the
// dialog entirely — that is the documented way to script a launch.
func chooseWorkspace(current string) (string, error) {
	if fromEnv := os.Getenv("COPHER_WORKSPACE"); fromEnv != "" {
		return fromEnv, nil
	}
	opts := mygo.OpenDialogOptions{
		Title:       "选择 Copher 工作目录",
		Directory:   true,
		ButtonLabel: "选择",
	}
	if current != "" {
		opts.DefaultPath = current
	}
	chosen, err := mygo.Dialog.Open(opts)
	if err != nil {
		return "", err
	}
	if len(chosen) == 0 {
		return "", nil
	}
	return chosen[0], nil
}
