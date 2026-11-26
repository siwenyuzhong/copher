package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"copher/internal/config"
	"copher/internal/vcs"
)

// Worktree is one tool over git worktrees, letting a session create a separate
// checkout on a branch without disturbing the current working directory.
type Worktree struct{}

func (Worktree) Name() string { return "worktree" }
func (Worktree) Description() string {
	return "Manage git worktrees in the workspace repository. op=create makes a new worktree at a path, " +
		"optionally on a new branch; op=list shows all linked worktrees; op=remove detaches and deletes one. " +
		"Use this to run a subagent in an isolated checkout without affecting the current directory. " +
		"create and remove need approval; list is a read."
}
func (Worktree) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"op":{"type":"string","enum":["create","list","remove"],"description":"create makes a new worktree; list shows all; remove deletes one"},
"path":{"type":"string","description":"op=create: target directory for the new worktree; op=remove: path of the worktree to delete"},
"branch":{"type":"string","description":"op=create: branch name to create and check out (optional; omits --new-branch if empty)"},
"force":{"type":"boolean","description":"op=create: allow overwriting an existing path; op=remove: force removal even if dirty"}
},"required":["op"]}`)
}

// Mutating is true because create and remove write. The engine batches by tool,
// so list shares that serialization.
func (Worktree) Mutating() bool { return true }

func (Worktree) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Op string `json:"op"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	op := strings.TrimSpace(a.Op)
	if op == "" {
		return "", nil, fmt.Errorf("op is required")
	}
	return "worktree", []string{"worktree:" + op}, nil
}

func (Worktree) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Op     string `json:"op"`
		Path   string `json:"path"`
		Branch string `json:"branch"`
		Force  bool   `json:"force"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	a.Op = strings.TrimSpace(a.Op)

	vcsCfg := config.VCS{}
	if env.Config != nil {
		vcsCfg = env.Config.VCS
	}
	repo := vcs.Open(env.Workdir, vcsCfg)
	if !repo.Available() {
		if !vcsCfg.Enabled {
			return Result{}, fmt.Errorf("version control is disabled in configuration")
		}
		return Result{}, fmt.Errorf("%s is not a git repository", env.Workdir)
	}

	switch a.Op {
	case "create":
		return worktreeCreate(ctx, repo, env, a.Path, a.Branch, a.Force)
	case "list":
		return worktreeList(ctx, repo, env)
	case "remove":
		return worktreeRemove(ctx, repo, env, a.Path, a.Force)
	}
	return Result{}, fmt.Errorf("unknown worktree op %q (want create, list, remove)", a.Op)
}

func worktreeCreate(ctx context.Context, repo *vcs.Repo, env *Env, path, branch string, force bool) (Result, error) {
	if err := safeArg(path); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(path) == "" {
		return Result{}, fmt.Errorf("create needs a path")
	}
	args := []string{"worktree", "add"}
	if force {
		args = append(args, "--force")
	}
	if strings.TrimSpace(branch) != "" {
		if err := safeArg(branch); err != nil {
			return Result{}, err
		}
		args = append(args, "--new-branch", branch)
	}
	args = append(args, path)
	return runGit(ctx, repo, env, args...)
}

func worktreeList(ctx context.Context, repo *vcs.Repo, env *Env) (Result, error) {
	// Parse the porcelain output into a readable listing. Each entry starts with
	// "worktree <path>" and optionally has a HEAD line with the branch and commit.
	out, err := repo.Run(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return Result{}, err
	}
	return Result{Output: clamp(env, formatWorktreeList(out), 50<<10)}, nil
}

func formatWorktreeList(porcelain string) string {
	var lines []string
	var current struct{ path, branch string }
	flush := func() {
		if current.path != "" {
			label := current.path
			if current.branch != "" {
				label += "  (" + current.branch + ")"
			}
			lines = append(lines, label)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(porcelain), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			flush()
			current = struct{ path, branch string }{path: strings.TrimPrefix(line, "worktree ")}
		} else if strings.HasPrefix(line, "HEAD ") {
			current.branch = strings.TrimPrefix(line, "HEAD ")
		} else if strings.HasPrefix(line, "branch ") {
			// git < 2.55 used "branch refs/heads/xxx"; newer uses HEAD. Extract the short name.
			ref := strings.TrimPrefix(line, "branch ")
			if idx := strings.LastIndex(ref, "refs/heads/"); idx >= 0 {
				current.branch = ref[idx+len("refs/heads/"):]
			} else if current.branch == "" {
				current.branch = ref
			}
		}
	}
	flush()
	if len(lines) == 0 {
		return "no worktrees"
	}
	return strings.Join(lines, "\n")
}

func worktreeRemove(ctx context.Context, repo *vcs.Repo, env *Env, path string, force bool) (Result, error) {
	if err := safeArg(path); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(path) == "" {
		return Result{}, fmt.Errorf("remove needs a path")
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, path)
	return runGit(ctx, repo, env, args...)
}
