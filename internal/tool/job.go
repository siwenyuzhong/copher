package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
)

// JobStore is the schedule the job tool writes through. *job.Scheduler satisfies it:
// the tool package must not import the scheduler, or the store, the session manager
// and the cron parser come along with it.
type JobStore interface {
	Create(ctx context.Context, j core.Job, now time.Time) (core.Job, error)
	List(ctx context.Context, projectID string) ([]core.Job, error)
	Update(ctx context.Context, jid, cron, prompt string, enabled *bool) (core.Job, error)
	Delete(ctx context.Context, jid string) error
}

// EvJobUpdated is what the tool shouts at this session's clients after it changed a
// schedule. It is emitted, not stored: the jobs page reads the database when it opens
// anyway, so a client that was away needs no replay — and a replayed event would
// announce a job the person already knows about.
const EvJobUpdated = "job.updated"

// Job is the scheduled and recurring work a person asks for in a conversation.
type Job struct{}

func (Job) Name() string { return "job" }

// The description has to carry the trigger words in both languages, because the ask
// arrives in whichever one the person is typing in: "每天九点" and "every morning".
// A request that only *sounds* like a schedule — a reminder in prose, a crontab
// written with the shell tool — is the failure this sentence exists to prevent.
func (Job) Description() string {
	return "Read and change the schedule this product fires on its own: what the user sees as 定时任务 / scheduled jobs. Use it whenever work is meant to happen at a time or again and again — 每天、每周、每小时、定时、周期、到时候提醒我、以后每次都 — instead of describing the task in text or writing a crontab with the shell: only a job created here is ever fired, and only the jobs page lists it.\n\n" +
		"action=create takes a five-field cron (minute hour day-of-month month day-of-week) and the prompt each firing runs; it inherits this conversation's agent, permission mode, model and directory. action=list reads the jobs with their ids, action=update changes one job's cron, prompt or enabled flag, action=delete removes one.\n\n" +
		"Nobody is watching a firing, so two things are on you: write the cron for the calendar the user actually named — \"0 9 * * *\" is every day at 09:00, \"*/5 * * * *\" is every five minutes and is almost never what 每天早上 meant — and say back what the schedule will do, in the user's own words."
}

func (Job) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
"action":{"type":"string","enum":["create","list","update","delete"]},
"cron":{"type":"string","description":"five fields: minute hour day-of-month month day-of-week, e.g. \"0 9 * * 1-5\""},
"prompt":{"type":"string","description":"what each firing does, sent to the model as the user's message"},
"jobId":{"type":"string","description":"the job to update or delete, as action=list reports it"},
"enabled":{"type":"boolean","description":"update only: pause with false, resume with true"}
},"required":["action"]}`)
}

// Mutating is true: a schedule is work that happens on this machine after the person
// stopped looking at it, so it never runs in a parallel wave with the reads.
func (Job) Mutating() bool { return true }

func (Job) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Action string `json:"action"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if !jobActions[a.Action] {
		return "", nil, fmt.Errorf("unknown job action %q (want create, list, update or delete)", a.Action)
	}
	return "job", []string{"job:" + a.Action}, nil
}

var jobActions = map[string]bool{"create": true, "list": true, "update": true, "delete": true}

func (Job) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Action  string `json:"action"`
		Cron    string `json:"cron"`
		Prompt  string `json:"prompt"`
		JobID   string `json:"jobId"`
		Enabled *bool  `json:"enabled"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if !jobActions[a.Action] {
		return Result{}, fmt.Errorf("unknown job action %q (want create, list, update or delete)", a.Action)
	}
	if env.Jobs == nil {
		return Result{}, fmt.Errorf("no scheduler is attached to this runtime, so nothing could be scheduled")
	}
	// Writing a job the process will never fire is worse than refusing: the person
	// sees an entry on the page, waits for a morning that does not come, and has no
	// way to tell that config switched the schedule off.
	if env.Config != nil && !env.Config.Jobs.Enabled {
		return Result{}, fmt.Errorf("jobs are switched off in config (jobs.enabled), so a schedule would never fire — tell the user to enable it first")
	}

	switch a.Action {
	case "list":
		jobs, err := env.Jobs.List(ctx, projectOf(env))
		if err != nil {
			return Result{}, err
		}
		return Result{Output: renderJobs(jobs)}, nil
	case "create":
		if strings.TrimSpace(a.Cron) == "" {
			return Result{}, fmt.Errorf("create needs a cron: five fields, minute hour day-of-month month day-of-week")
		}
		if strings.TrimSpace(a.Prompt) == "" {
			return Result{}, fmt.Errorf("create needs a prompt: what each firing is meant to do")
		}
		j, err := env.Jobs.Create(ctx, core.Job{
			Cron:      strings.TrimSpace(a.Cron),
			Prompt:    strings.TrimSpace(a.Prompt),
			Agent:     env.Agent,
			Mode:      env.Mode,
			Model:     env.Model,
			ProjectID: projectOf(env),
			Workdir:   env.Workdir,
		}, time.Now())
		if err != nil {
			return Result{}, err
		}
		announce(env, "create", j)
		return Result{Output: fmt.Sprintf(
			"Scheduled %s — %q, next firing %s. It runs in %s as agent %q with model %q, and each firing starts its own conversation.\n"+
				"%s\n"+
				"Tell the user what this schedule means in their words, and that they can change or stop it on the scheduled jobs page.",
			j.ID, j.Cron, j.NextRun.Format(time.RFC3339), orNone(j.Workdir), orNone(j.Agent), orNone(j.Model),
			renderJobs([]core.Job{j}),
		)}, nil
	case "update":
		if a.JobID == "" {
			return Result{}, fmt.Errorf("update needs a jobId (action=list reports them)")
		}
		if strings.TrimSpace(a.Cron) == "" && strings.TrimSpace(a.Prompt) == "" && a.Enabled == nil {
			return Result{}, fmt.Errorf("update needs at least one of cron, prompt, enabled")
		}
		j, err := env.Jobs.Update(ctx, a.JobID, strings.TrimSpace(a.Cron), a.Prompt, a.Enabled)
		if err != nil {
			return Result{}, err
		}
		announce(env, "update", j)
		return Result{Output: fmt.Sprintf("Updated %s (enabled=%v).\n%s", j.ID, j.Enabled, renderJobs([]core.Job{j}))}, nil
	case "delete":
		if a.JobID == "" {
			return Result{}, fmt.Errorf("delete needs a jobId (action=list reports them)")
		}
		// Read it first: the id may be mistyped, and deleting the wrong schedule on
		// the strength of a typo is not something a later message can undo.
		before, err := env.Jobs.List(ctx, projectOf(env))
		if err != nil {
			return Result{}, err
		}
		var gone core.Job
		found := false
		for _, j := range before {
			if j.ID == a.JobID {
				gone, found = j, true
			}
		}
		if !found {
			return Result{}, fmt.Errorf("no job %s in this workspace — action=list shows what is there", a.JobID)
		}
		if err := env.Jobs.Delete(ctx, a.JobID); err != nil {
			return Result{}, err
		}
		announce(env, "delete", gone)
		return Result{Output: fmt.Sprintf("Deleted job %s (%q).", gone.ID, gone.Cron)}, nil
	}
	return Result{}, fmt.Errorf("unhandled job action %q", a.Action)
}

// projectOf is the tenant a job belongs to. It is the same value the HTTP door
// stamps, so a schedule made in a conversation lands on the page that conversation's
// workspace shows rather than in a bucket nobody lists.
func projectOf(env *Env) string {
	if env == nil || env.Config == nil {
		return ""
	}
	return env.Config.Project
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(default)"
	}
	return s
}

// announce is the one line the client needs to refetch the page. The job itself is
// in the database, so this is a hint, not a copy of state: a payload that could not
// reach the client only costs a reload.
func announce(env *Env, action string, j core.Job) {
	if env.Notify == nil {
		return
	}
	env.Notify(EvJobUpdated, map[string]any{"action": action, "job": j})
}

// renderJobs is what the model reads back: ids it can act on next, the schedule,
// whether it is armed, and when it is due. A list without the ids would leave the
// following update call guessing, and a guess at a job id is a guess at somebody
// else's schedule.
func renderJobs(in []core.Job) string {
	if len(in) == 0 {
		return "There are no scheduled jobs in this workspace."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d scheduled job(s):\n", len(in))
	for _, j := range in {
		state := "paused"
		if j.Enabled {
			state = "enabled"
		}
		due := j.NextRun.Format(time.RFC3339)
		if !j.Enabled || j.NextRun.IsZero() {
			due = "—"
		}
		fmt.Fprintf(&b, "%s  [%s] %s  next=%s  %s", j.ID, state, j.Cron, due, clipOneLine(j.Prompt, 90))
		if j.LastResult != "" {
			fmt.Fprintf(&b, "  last=%s", clipOneLine(j.LastResult, 40))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// clipOneLine keeps a prompt or an outcome to one row of the list: the model has to
// see which job is which, and a multi-paragraph prompt would push the other rows off.
func clipOneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
