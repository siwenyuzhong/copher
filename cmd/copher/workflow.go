package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"copher/internal/app"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/store"
	"copher/internal/workflow"
)

// workflowCmd is the CLI for the recipes the workflow tool can also run. The two
// surfaces share the same Spec and Runner; only the agent runner differs, because
// the CLI has no parent session to spawn from.
func workflowCmd(args []string) error {
	if len(args) == 0 {
		workflowUsage(os.Stderr)
		return errors.New("workflow needs a subcommand")
	}
	switch args[0] {
	case "list":
		return workflowList(args[1:])
	case "show":
		return workflowShow(args[1:])
	case "add":
		return workflowAdd(args[1:])
	case "run":
		return workflowRun(args[1:])
	case "runs":
		return workflowRuns(args[1:])
	case "delete":
		return workflowDelete(args[1:])
	case "help", "-h", "--help":
		workflowUsage(os.Stdout)
		return nil
	default:
		workflowUsage(os.Stderr)
		return fmt.Errorf("unknown workflow subcommand %q", args[0])
	}
}

func workflowUsage(w *os.File) {
	fmt.Fprint(w, `usage: copher workflow <subcommand> [flags]

  copher workflow list   [-dir DIR] [-db FILE] [-json]
  copher workflow show   [-dir DIR] [-db FILE] <name|id>
  copher workflow add    [-dir DIR] [-db FILE] <file>
  copher workflow run    [-dir DIR] [-db FILE] [-agent NAME] [-mode NAME] [-model REF]
                         [-json] <name|id|file>
  copher workflow runs   [-dir DIR] [-db FILE] [-json] [-limit N] [name|id]
  copher workflow delete [-dir DIR] [-db FILE] <name|id>

A recipe is a JSONC file under .copher/workflows/ with steps of type agent, shell or
verify. `+"`run`"+` records the result; `+"`runs`"+` reads it back. Shell steps run as you,
so a recipe is trusted in the same sense a Makefile is.
`)
}

// workflowStore opens just the database for the subcommands that do not run
// anything. It deliberately does not build an App: listing recipes should not start
// providers, MCP servers or a sandbox.
func workflowStore(dir, db, logLevel string) (*store.SQLite, string, error) {
	cfg, err := loadConfig(dir, "", "", db, logLevel)
	if err != nil {
		return nil, "", err
	}
	st, err := store.OpenSQLite(app.DBPath())
	if err != nil {
		return nil, "", err
	}
	return st, cfg.Project, nil
}

func workflowList(args []string) error {
	fs := flag.NewFlagSet("workflow list", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	jsonMode := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, project, err := workflowStore(*dir, *db, *logLevel)
	if err != nil {
		return err
	}
	defer st.Close()
	defs, err := st.ListWorkflows(context.Background(), project)
	if err != nil {
		return err
	}
	files, _ := workflow.Discover(projectRoot(*dir))
	names := map[string]bool{}
	for _, d := range defs {
		names[d.Spec.Name] = true
	}
	if *jsonMode {
		out := struct {
			Workflows []workflow.Definition `json:"workflows"`
			Files     []string              `json:"files,omitempty"`
		}{Workflows: defs, Files: files}
		data, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	if len(defs) == 0 && len(files) == 0 {
		fmt.Println("No workflows. Write one under .copher/workflows/ or run `copher workflow add <file>`.")
		return nil
	}
	for _, d := range defs {
		fmt.Printf("%s  %-30s %d step(s)", d.ID, d.Spec.Name, len(d.Spec.Steps))
		if d.Spec.Description != "" {
			fmt.Printf("  — %s", d.Spec.Description)
		}
		fmt.Println()
	}
	for _, f := range files {
		state := "not imported"
		if spec, lerr := workflow.Load(f, ""); lerr == nil && names[spec.Name] {
			state = "imported"
		}
		fmt.Printf("(file) %-48s %s\n", relTo(*dir, f), state)
	}
	return nil
}

func workflowShow(args []string) error {
	fs := flag.NewFlagSet("workflow show", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	jsonMode := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("show needs a workflow name or id")
	}
	st, project, err := workflowStore(*dir, *db, *logLevel)
	if err != nil {
		return err
	}
	defer st.Close()
	def, err := findWorkflow(context.Background(), st, project, fs.Arg(0), *dir)
	if err != nil {
		return err
	}
	if *jsonMode {
		data, _ := json.MarshalIndent(def, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	raw, _ := json.MarshalIndent(def.Spec, "", "  ")
	fmt.Printf("%s  (%s)\n%s\n", def.Spec.Name, def.ID, raw)
	return nil
}

func workflowAdd(args []string) error {
	fs := flag.NewFlagSet("workflow add", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("add needs a recipe file")
	}
	st, project, err := workflowStore(*dir, *db, *logLevel)
	if err != nil {
		return err
	}
	defer st.Close()
	path := fs.Arg(0)
	if !filepath.IsAbs(path) {
		path = filepath.Join(*dir, path)
	}
	spec, err := workflow.Load(path, "")
	if err != nil {
		return err
	}
	def := workflow.Definition{ID: id.New("wf"), ProjectID: project, Spec: *spec}
	if existing, err := st.ListWorkflows(context.Background(), project); err == nil {
		for _, e := range existing {
			if e.Spec.Name == spec.Name {
				def.ID = e.ID
				def.CreatedAt = e.CreatedAt
				break
			}
		}
	}
	if err := st.SaveWorkflow(context.Background(), def); err != nil {
		return err
	}
	fmt.Printf("Saved workflow %s as %s with %d step(s).\n", spec.Name, def.ID, len(spec.Steps))
	return nil
}

func workflowRun(args []string) error {
	fs := flag.NewFlagSet("workflow run", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	agent := fs.String("agent", "", "agent for agent steps (default build)")
	mode := fs.String("mode", "", "permission mode for agent steps (default acceptEdits)")
	model := fs.String("model", "", "model reference")
	jsonMode := fs.Bool("json", false, "print the run as JSON")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("run needs a workflow name, id or file")
	}
	wantMode, err := modeFlag(*mode, false, false)
	if err != nil {
		return err
	}
	wd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(*dir, "", "", *db, *logLevel)
	if err != nil {
		return err
	}
	a, err := app.New(cfg, logger(*logLevel))
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	target := fs.Arg(0)
	var def workflow.Definition
	if path, ok := workflowFile(target, *dir); ok {
		spec, err := workflow.Load(path, "")
		if err != nil {
			return err
		}
		def = workflow.Definition{Spec: *spec, ProjectID: cfg.Project}
	} else {
		def, err = findWorkflow(ctx, a.Store, cfg.Project, target, *dir)
		if err != nil {
			return err
		}
	}

	// An agent step has nobody at the keyboard. The mode already accepts edits; this
	// is the remaining case — a command the policy would have asked about — and it is
	// allowed once because the person who typed `workflow run` is the one asking.
	prev := a.Sessions.AutoDecision()
	a.Sessions.SetAutoDecision(func(core.PermissionRequest) core.Decision { return core.DecisionOnce })
	defer a.Sessions.SetAutoDecision(prev)

	runner := a.WorkflowRunner(wd, *agent, wantMode, *model)
	run := runner.Run(ctx, &def.Spec)
	run.WorkflowID = def.ID
	run.ProjectID = cfg.Project
	if def.ID != "" {
		if err := a.Store.SaveWorkflowRun(ctx, run); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not record the run: %v\n", err)
		}
	}
	if *jsonMode {
		data, _ := json.MarshalIndent(run, "", "  ")
		fmt.Println(string(data))
	} else {
		fmt.Println(run.Summary())
	}
	if run.Status != workflow.RunOK {
		return fmt.Errorf("workflow %s ended %s", run.Name, run.Status)
	}
	return nil
}

func workflowRuns(args []string) error {
	fs := flag.NewFlagSet("workflow runs", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	limit := fs.Int("limit", 10, "maximum runs to print")
	jsonMode := fs.Bool("json", false, "print JSON")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, project, err := workflowStore(*dir, *db, *logLevel)
	if err != nil {
		return err
	}
	defer st.Close()
	workflowID := ""
	if fs.NArg() > 0 {
		def, err := findWorkflow(context.Background(), st, project, fs.Arg(0), *dir)
		if err != nil {
			return err
		}
		workflowID = def.ID
	}
	runs, err := st.ListWorkflowRuns(context.Background(), project, workflowID, *limit)
	if err != nil {
		return err
	}
	if *jsonMode {
		data, _ := json.MarshalIndent(runs, "", "  ")
		fmt.Println(string(data))
		return nil
	}
	if len(runs) == 0 {
		fmt.Println("No workflow runs yet.")
		return nil
	}
	for _, r := range runs {
		fmt.Printf("%s  %-8s %-10s %s\n", r.ID, r.Status, r.Finished.Sub(r.Started).Round(time.Millisecond), r.Name)
	}
	return nil
}

func workflowDelete(args []string) error {
	fs := flag.NewFlagSet("workflow delete", flag.ContinueOnError)
	dir := fs.String("dir", ".", "working directory")
	db := fs.String("db", "", "SQLite database path")
	logLevel := fs.String("log-level", "warn", "debug|info|warn|error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("delete needs a workflow name or id")
	}
	st, project, err := workflowStore(*dir, *db, *logLevel)
	if err != nil {
		return err
	}
	defer st.Close()
	def, err := findWorkflow(context.Background(), st, project, fs.Arg(0), *dir)
	if err != nil {
		return err
	}
	if err := st.DeleteWorkflow(context.Background(), def.ID); err != nil {
		return err
	}
	fmt.Printf("Deleted workflow %s.\n", def.Spec.Name)
	return nil
}

// findWorkflow resolves a name/id, falling back to a file path so the CLI accepts
// the same three spellings the tool does.
func findWorkflow(ctx context.Context, st *store.SQLite, project, idOrName, dir string) (workflow.Definition, error) {
	def, err := st.GetWorkflow(ctx, idOrName)
	if err == nil {
		return def, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return workflow.Definition{}, err
	}
	if path, ok := workflowFile(idOrName, dir); ok {
		spec, lerr := workflow.Load(path, "")
		if lerr != nil {
			return workflow.Definition{}, lerr
		}
		return workflow.Definition{Spec: *spec, ProjectID: project}, nil
	}
	return workflow.Definition{}, fmt.Errorf("no workflow %q in this project", idOrName)
}

// workflowFile reports whether the argument names a readable recipe file.
func workflowFile(arg, dir string) (string, bool) {
	path := arg
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		return path, true
	}
	return "", false
}

func projectRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

func relTo(dir, path string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return path
	}
	if r, err := filepath.Rel(abs, path); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}
