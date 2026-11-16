package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/id"
	"copher/internal/workflow"
)

// WorkflowStore is the recipe store behind the workflow tool. The session store
// implements it; a tool Env without one can still run a file, but cannot list,
// import or remember a run.
type WorkflowStore interface {
	SaveWorkflow(ctx context.Context, def workflow.Definition) error
	GetWorkflow(ctx context.Context, id string) (workflow.Definition, error)
	ListWorkflows(ctx context.Context, projectID string) ([]workflow.Definition, error)
	DeleteWorkflow(ctx context.Context, id string) error
	SaveWorkflowRun(ctx context.Context, run workflow.Run) error
	ListWorkflowRuns(ctx context.Context, projectID, workflowID string, limit int) ([]workflow.Run, error)
}

// Workflow is a named sequence of agent, shell and verify steps.
type Workflow struct{}

func (Workflow) Name() string { return "workflow" }

func (Workflow) Description() string {
	return "Run a named recipe of steps without driving each one by hand. A recipe is a JSONC file with steps of type agent (a prompt run in a child session), shell (a command that must exit 0) and verify (a command whose failure always stops the run). action=list shows the recipes in this project and the files under .copher/workflows, action=show prints one, action=add imports a file (or an inline spec) into the project, action=run executes one and records the result, action=runs reads past results, action=delete removes a recipe.\n\n" +
		"Use a workflow when the same sequence is worth writing down — build, generate, verify, review. Do not use it as a way to run one command (that is shell), and do not claim a run passed: the run's step list is the evidence. Shell and verify steps run as you on this machine, so a recipe is trusted in the same sense a Makefile is."
}

func (Workflow) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"action":{"type":"string","enum":["list","show","add","run","runs","delete"]},
"workflowId":{"type":"string","description":"recipe id or name"},
"path":{"type":"string","description":"recipe file for add/run, relative to the working directory"},
"spec":{"type":"string","description":"inline JSONC recipe for add"},
"limit":{"type":"integer","description":"maximum runs to return (default 10)"}
},"required":["action"]}`)
}

// Mutating is true: a run can execute shell commands and an agent step can write
// files. The action is still named in Authorize so a person can refuse the run
// without refusing the list.
func (Workflow) Mutating() bool { return true }

var workflowActions = map[string]bool{
	"list": true, "show": true, "add": true, "run": true, "runs": true, "delete": true,
}

func (Workflow) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Action string `json:"action"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if !workflowActions[a.Action] {
		return "", nil, fmt.Errorf("unknown workflow action %q (want list, show, add, run, runs or delete)", a.Action)
	}
	return "workflow", []string{"workflow:" + a.Action}, nil
}

func (Workflow) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Action     string `json:"action"`
		WorkflowID string `json:"workflowId"`
		Path       string `json:"path"`
		Spec       string `json:"spec"`
		Limit      int    `json:"limit"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if !workflowActions[a.Action] {
		return Result{}, fmt.Errorf("unknown workflow action %q (want list, show, add, run, runs or delete)", a.Action)
	}
	project := env.ProjectID
	if project == "" && env.Config != nil {
		project = env.Config.Project
	}

	switch a.Action {
	case "list":
		return listWorkflows(ctx, env, project)
	case "show":
		def, err := resolveWorkflow(ctx, env, project, a.WorkflowID, a.Path)
		if err != nil {
			return Result{}, err
		}
		raw, err := json.MarshalIndent(def.Spec, "", "  ")
		if err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("%s  (%s)\n%s", def.Spec.Name, def.ID, raw)}, nil
	case "add":
		def, err := importWorkflow(ctx, env, project, a.Path, a.Spec)
		if err != nil {
			return Result{}, err
		}
		return Result{Output: fmt.Sprintf("Saved workflow %s as %s with %d step(s).", def.Spec.Name, def.ID, len(def.Spec.Steps))}, nil
	case "delete":
		if env.Workflows == nil {
			return Result{}, fmt.Errorf("the workflow store is not available in this session")
		}
		def, err := resolveWorkflow(ctx, env, project, a.WorkflowID, "")
		if err != nil {
			return Result{}, err
		}
		if err := env.Workflows.DeleteWorkflow(ctx, def.ID); err != nil {
			return Result{}, err
		}
		return Result{Output: "Deleted workflow " + def.Spec.Name + "."}, nil
	case "runs":
		if env.Workflows == nil {
			return Result{}, fmt.Errorf("the workflow store is not available in this session")
		}
		workflowID := ""
		if a.WorkflowID != "" || a.Path != "" {
			def, err := resolveWorkflow(ctx, env, project, a.WorkflowID, a.Path)
			if err != nil {
				return Result{}, err
			}
			workflowID = def.ID
		}
		limit := a.Limit
		if limit <= 0 {
			limit = 10
		}
		runs, err := env.Workflows.ListWorkflowRuns(ctx, project, workflowID, limit)
		if err != nil {
			return Result{}, err
		}
		if len(runs) == 0 {
			return Result{Output: "No workflow runs yet."}, nil
		}
		var b strings.Builder
		for _, r := range runs {
			fmt.Fprintf(&b, "%s  %-7s %s  %s\n", r.ID, r.Status, r.Started.Format(time.RFC3339), r.Name)
		}
		return Result{Output: strings.TrimRight(b.String(), "\n")}, nil
	case "run":
		def, err := resolveWorkflow(ctx, env, project, a.WorkflowID, a.Path)
		if err != nil {
			return Result{}, err
		}
		if env.RunWorkflow == nil {
			return Result{}, fmt.Errorf("workflows cannot run in this session")
		}
		run := env.RunWorkflow(ctx, &def.Spec)
		run.WorkflowID = def.ID
		run.ProjectID = project
		if env.Workflows != nil {
			if err := env.Workflows.SaveWorkflowRun(ctx, run); err != nil {
				// The run happened; a failure to record it is reported beside the
				// result rather than pretending the run did not.
				return Result{Output: run.Summary() + "\n(recording the run failed: " + err.Error() + ")"}, nil
			}
		}
		return Result{Output: run.Summary()}, nil
	}
	return Result{}, fmt.Errorf("unhandled workflow action %q", a.Action)
}

// resolveWorkflow loads a recipe by id/name from the store, or from a path when one
// was named. A path wins because the file is what the person just edited.
func resolveWorkflow(ctx context.Context, env *Env, project, idOrName, path string) (workflow.Definition, error) {
	if strings.TrimSpace(path) != "" {
		abs := path
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(env.Workdir, abs)
		}
		spec, err := workflow.Load(abs, "")
		if err != nil {
			return workflow.Definition{}, err
		}
		return workflow.Definition{Spec: *spec, ProjectID: project}, nil
	}
	if strings.TrimSpace(idOrName) == "" {
		return workflow.Definition{}, fmt.Errorf("name a workflowId or a path")
	}
	if env.Workflows == nil {
		return workflow.Definition{}, fmt.Errorf("the workflow store is not available in this session")
	}
	return env.Workflows.GetWorkflow(ctx, idOrName)
}

// importWorkflow reads a file or an inline spec and upserts it into the project.
func importWorkflow(ctx context.Context, env *Env, project, path, inline string) (workflow.Definition, error) {
	if env.Workflows == nil {
		return workflow.Definition{}, fmt.Errorf("the workflow store is not available in this session")
	}
	var spec *workflow.Spec
	var err error
	switch {
	case strings.TrimSpace(inline) != "":
		spec, err = workflow.Parse([]byte(inline))
	case strings.TrimSpace(path) != "":
		abs := path
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(env.Workdir, abs)
		}
		spec, err = workflow.Load(abs, "")
	default:
		return workflow.Definition{}, fmt.Errorf("add needs a path or an inline spec")
	}
	if err != nil {
		return workflow.Definition{}, err
	}
	// Re-importing the same name updates the recipe rather than growing a second
	// copy: the file is the source of truth and the database is the index of it.
	def := workflow.Definition{ID: id.New("wf"), ProjectID: project, Spec: *spec}
	if existing, err := env.Workflows.ListWorkflows(ctx, project); err == nil {
		for _, e := range existing {
			if e.Spec.Name == spec.Name {
				def.ID = e.ID
				def.CreatedAt = e.CreatedAt
				break
			}
		}
	}
	if err := env.Workflows.SaveWorkflow(ctx, def); err != nil {
		return workflow.Definition{}, err
	}
	return def, nil
}

func listWorkflows(ctx context.Context, env *Env, project string) (Result, error) {
	var b strings.Builder
	names := map[string]bool{}
	if env.Workflows != nil {
		defs, err := env.Workflows.ListWorkflows(ctx, project)
		if err != nil {
			return Result{}, err
		}
		for _, d := range defs {
			names[d.Spec.Name] = true
			fmt.Fprintf(&b, "%s  %-30s %d step(s)", d.ID, d.Spec.Name, len(d.Spec.Steps))
			if d.Spec.Description != "" {
				fmt.Fprintf(&b, "  — %s", d.Spec.Description)
			}
			b.WriteString("\n")
		}
	}
	// Files are listed too: a recipe the person wrote but has not imported is still
	// the recipe they are about to ask for, and hiding it would make `add` the only
	// discoverable next move. A file whose name is already stored says so rather than
	// claiming it is missing from a list that just printed it.
	if env.Workdir != "" {
		root := env.Root
		if env.Config != nil && env.Config.Root != "" {
			root = env.Config.Root
		}
		files, err := workflow.Discover(root)
		if err == nil {
			for _, f := range files {
				rel, rerr := filepath.Rel(env.Workdir, f)
				if rerr != nil {
					rel = f
				}
				state := "not imported"
				if spec, lerr := workflow.Load(f, ""); lerr == nil && names[spec.Name] {
					state = "imported"
				}
				fmt.Fprintf(&b, "(file) %-48s %s\n", rel, state)
			}
		}
	}
	if b.Len() == 0 {
		return Result{Output: "No workflows. Write one under .copher/workflows/ or pass a path to action=add."}, nil
	}
	return Result{Output: strings.TrimRight(b.String(), "\n")}, nil
}
