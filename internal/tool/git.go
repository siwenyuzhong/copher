package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"copher/internal/config"
	"copher/internal/vcs"
)

// gitOps are the subcommands the tool offers. Splitting read from write is what
// lets a policy ask before a commit while status stays silent.
var gitOps = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true,
	"commit": true, "branch": true, "checkout": true,
}

// Git is one tool over the workspace repository.
type Git struct{}

func (Git) Name() string { return "git" }
func (Git) Description() string {
	return "Run a git operation in the workspace repository. op is one of status, diff, log, show, commit, branch, checkout. Reads are unprivileged; commit, branch and checkout need approval."
}
func (Git) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"op":{"type":"string","enum":["status","diff","log","show","commit","branch","checkout"]},
"path":{"type":"string","description":"file to diff, or a file to limit show/log to"},
"staged":{"type":"boolean","description":"diff the staged changes instead of the working tree"},
"limit":{"type":"integer","description":"log entries to return (default 20)"},
"message":{"type":"string","description":"commit message"},
"paths":{"type":"array","items":{"type":"string"},"description":"files to stage before committing"},
"name":{"type":"string","description":"branch to create, or revision to check out / show"}
},"required":["op"]}`)
}

// Mutating is true for the whole tool because one of its operations writes. The
// engine batches by tool, so a status call runs in series rather than in
// parallel with the rest of the turn; the split would need a second tool name the
// model has to choose between, which is a worse trade than a few serial reads.
func (Git) Mutating() bool { return true }

func (Git) Authorize(in json.RawMessage) (string, []string, error) {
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
	return "git", []string{"git:" + op}, nil
}

func (g Git) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Op      string   `json:"op"`
		Path    string   `json:"path"`
		Staged  bool     `json:"staged"`
		Limit   int      `json:"limit"`
		Message string   `json:"message"`
		Paths   []string `json:"paths"`
		Name    string   `json:"name"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	a.Op = strings.TrimSpace(a.Op)
	if !gitOps[a.Op] {
		return Result{}, fmt.Errorf("unknown git op %q (want status, diff, log, show, commit, branch, checkout)", a.Op)
	}
	// The only thing this tool reads from the configuration is the VCS section,
	// and reading it does not need a copy of the whole config (which would drag
	// the published-remote's atomic along).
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
	case "status":
		st, err := repo.Status(ctx)
		if err != nil {
			return Result{}, err
		}
		out := "branch " + st.Branch + "\n"
		if st.Upstream != "" {
			out += "upstream " + st.Upstream + "\n"
		}
		if st.Clean {
			return Result{Output: out + "working tree clean"}, nil
		}
		return Result{Output: clamp(env, out+st.Raw, 50<<10)}, nil
	case "diff":
		if err := safeArg(a.Path); err != nil {
			return Result{}, err
		}
		out, err := repo.Diff(ctx, a.Path, a.Staged)
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(out) == "" {
			return Result{Output: "no differences"}, nil
		}
		return Result{Output: clamp(env, out, 100<<10)}, nil
	case "log":
		if a.Limit <= 0 || a.Limit > 500 {
			a.Limit = 20
		}
		if err := safeArg(a.Path); err != nil {
			return Result{}, err
		}
		var args []string
		if a.Path != "" {
			args = []string{"log", "--format=%h %an | %ad | %s", "--date=short", "-" + fmt.Sprint(a.Limit), "--", a.Path}
		} else {
			args = []string{"log", "--format=%h %an | %ad | %s", "--date=short", "-" + fmt.Sprint(a.Limit)}
		}
		return runGit(ctx, repo, env, args...)
	case "show":
		// git show without an argument lists nothing useful, so the revision is
		// required here rather than defaulting to HEAD behind the model's back.
		if err := safeArg(a.Name); err != nil {
			return Result{}, err
		}
		if a.Name == "" {
			head, err := repo.CurrentCommit(ctx)
			if err != nil {
				return Result{}, err
			}
			a.Name = head
		}
		return runGit(ctx, repo, env, "show", "--format=%h %an | %ad | %s", "--stat", a.Name)
	case "branch":
		if a.Name == "" {
			return runGit(ctx, repo, env, "branch", "--all")
		}
		if err := safeArg(a.Name); err != nil {
			return Result{}, err
		}
		return runGit(ctx, repo, env, "branch", a.Name)
	case "checkout":
		if err := safeArg(a.Name); err != nil {
			return Result{}, err
		}
		if a.Name == "" {
			return Result{}, fmt.Errorf("checkout needs a name")
		}
		if a.Staged {
			// Branch creation belongs to op "branch"; an extra flag here would only
			// give the model two ways to say the same thing.
			return Result{}, fmt.Errorf("use op \"branch\" to create branches")
		}
		return runGit(ctx, repo, env, "checkout", a.Name)
	case "commit":
		if strings.TrimSpace(a.Message) == "" {
			return Result{}, fmt.Errorf("commit needs a message")
		}
		var staged []string
		for _, p := range a.Paths {
			if err := safeArg(p); err != nil {
				return Result{}, err
			}
			if p != "" {
				staged = append(staged, p)
			}
		}
		if len(staged) > 0 {
			if _, err := repo.Run(ctx, append([]string{"add", "--"}, staged...)...); err != nil {
				return Result{}, err
			}
		}
		out, err := repo.Run(ctx, append([]string{"commit", "-m", a.Message}, pathArgs(staged)...)...)
		if err != nil {
			return Result{Output: strings.TrimSpace(out)}, err
		}
		return Result{Output: strings.TrimSpace(out)}, nil
	}
	return Result{}, fmt.Errorf("unhandled git op %q", a.Op)
}

// pathArgs turns a possibly empty path list into the git argument suffix that
// limits an operation to those paths.
func pathArgs(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	return append([]string{"--"}, paths...)
}

func runGit(ctx context.Context, repo *vcs.Repo, env *Env, args ...string) (Result, error) {
	out, err := repo.RunLimit(ctx, 200_000, args...)
	out = strings.TrimSpace(out)
	if err != nil {
		if out != "" {
			return Result{Output: out}, err
		}
		return Result{}, err
	}
	if out == "" {
		return Result{Output: "ok"}, nil
	}
	return Result{Output: clamp(env, out, 100<<10)}, nil
}

// safeArg rejects a value git would read as an option. Everything reaches git as
// its own argv entry, so a shell metacharacter is harmless, but a leading dash
// would change the command being run.
func safeArg(s string) error {
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("value %q must not start with a dash", s)
	}
	if strings.ContainsAny(s, "\x00\n") {
		return fmt.Errorf("value %q contains a control character", s)
	}
	return nil
}
