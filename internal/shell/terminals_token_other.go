//go:build !windows

package shell

import "context"

// spawnTerminal adapts the platform's SpawnTerminal to the cross-platform call
// site that passes a Windows restricted token (always zero off Windows).
func spawnTerminal(ctx context.Context, scope, exe string, args []string, cwd string, cols, rows int, _ uintptr, extraEnv ...string) (*Terminal, error) {
	return SpawnTerminal(ctx, scope, exe, args, cwd, cols, rows, extraEnv...)
}
