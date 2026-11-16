package tool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"copher/internal/shell"
)

// grepInput is the decoded argument set for the grep tool.
type grepInput struct {
	Pattern       string `json:"pattern"`
	Path          string `json:"path"`
	Include       string `json:"include"`
	Literal       bool   `json:"literal"`
	CaseSensitive bool   `json:"caseSensitive"`
	Limit         int    `json:"limit"`
}

// rgEvent is one record of `rg --json` output, with only the fields used here.
// The shape differs per record type, so the scalars that can be absent are
// pointers.
type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		LineNumber *int64 `json:"line_number"`
		Lines      struct {
			Text string `json:"text"`
		} `json:"lines"`
	} `json:"data"`
}

// grepRipgrep searches with ripgrep when it is installed. The second result says
// whether rg answered at all: when it is false the caller runs the walker, so a
// missing binary, a failed start or unparsable output never loses a search.
//
// rg is not a faster copy of the walker. It respects .gitignore and skips hidden
// files, which is why a tree full of build output returns fewer irrelevant hits.
func grepRipgrep(ctx context.Context, env *Env, a grepInput, base string) (Result, bool, error) {
	if env.Config != nil && !env.Config.Grep.UseRipgrep {
		return Result{}, false, nil
	}
	rg, err := exec.LookPath("rg")
	if err != nil {
		return Result{}, false, nil
	}
	args := []string{"--json", "--no-messages", "-g", "!.git", "-g", "!node_modules", "-g", "!.copher"}
	if a.Literal {
		args = append(args, "--fixed-strings")
	}
	if a.CaseSensitive {
		args = append(args, "--case-sensitive")
	} else {
		args = append(args, "--smart-case")
	}
	if a.Include != "" {
		args = append(args, "-g", a.Include)
	}
	args = append(args, "--", a.Pattern, base)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, rg, args...)
	shell.SetProcGroup(cmd)
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, false, nil
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return Result{}, false, nil
	}

	var b strings.Builder
	matches, files := 0, 0
	limited := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var ev rgEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "begin":
			files++
		case "match":
			matches++
			text := strings.TrimRight(ev.Data.Lines.Text, "\r\n")
			if len(text) > 400 {
				text = text[:400] + "…"
			}
			line := int64(0)
			if ev.Data.LineNumber != nil {
				line = *ev.Data.LineNumber
			}
			fmt.Fprintf(&b, "%s:%d: %s\n", relPath(env, ev.Data.Path.Text), line, strings.TrimSpace(text))
			if matches >= a.Limit {
				limited = true
				cancel()
			}
		}
		if limited {
			break
		}
	}
	readErr := sc.Err()
	waitErr := cmd.Wait()
	if readErr != nil && !limited {
		return Result{}, false, nil
	}
	if waitErr != nil && !limited {
		var exitErr *exec.ExitError
		// rg exits 1 when it simply found nothing, which is a result, not a
		// failure. Anything else is reported as output rather than an error: the
		// model needs to learn the pattern was bad, and a broken rg must not
		// break the turn.
		if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = waitErr.Error()
			}
			return Result{Output: "ripgrep failed: " + msg}, true, nil
		}
	}
	if matches == 0 {
		return Result{Output: fmt.Sprintf("No matches (searched %d files).", files)}, true, nil
	}
	out := b.String()
	if limited {
		out += fmt.Sprintf("\n... limited to %d matches\n", a.Limit)
	}
	return Result{Output: clamp(env, out, 50<<10)}, true, nil
}
