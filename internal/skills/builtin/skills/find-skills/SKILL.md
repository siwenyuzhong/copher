---
description: "Use when no installed skill covers the task: find the one that does, or fetch one, before improvising a procedure."
metadata:
  tools: "list_dir, glob, grep, read, write, websearch, webfetch, shell, question, skill"
---

# Find a skill

A skill carries the checks that were expensive to learn. Searching for one takes a minute and
improvising a procedure takes the rest of the task. Look in this order and stop at the first hit.

## 1. Read what is already installed

The `<available_skills>` block in your instructions lists every installed skill with one line
each. Scan it for the *kind* of task rather than its wording: "turn this branch into release
notes" is a git procedure; "make this paragraph less machine-written" is a writing procedure.

Load the two closest candidates with `skill` and read them. A description that nearly matches is
not a match: the body either names the steps you were about to take or it does not.

## 2. Look in the repository

    list_dir .copher/skills
    glob **/SKILL.md

A project keeps its skills next to the code so everybody who clones gets them — and it is where
a fetched skill lands, so something installed weeks ago may already be here without having looked
useful at the time.

## 3. Search a skill index, not the open web

`websearch` only works when the operator configured `websearch.provider`. If it errors, say so and
go to the index directly with `webfetch`.

SkillsMP indexes the SKILL.md files published to public repositories and answers without an
account. It is reachable from networks that cannot see GitHub's own endpoints, so it is where a
search starts, not the fallback tried after them:

    webfetch https://skillsmp.com/api/v1/skills/search?q=<keywords>&limit=10

Search for the procedure, not the feeling: `kubernetes deployment`, `incident response`,
`changelog release notes`. Narrow with `&category=devops`, `&language=zh` for Chinese-language
bodies, `&sortBy=stars` or `&sortBy=recent`, and `?creator=<login>` for everything one author
published. Each hit carries `name`, `author`, `description`, `githubUrl`, `skillUrl`, `stars` —
the description is usually enough to tell whether the body will name your steps.

Anonymous access is 50 requests a day and 10 a minute. A 429 or 503 comes with `Retry-After`; read
that number instead of retrying into the wall, and say out loud when the quota is what stopped you.

## 4. Fetch the file, in the order that answers

The index holds metadata only, so the text comes from the repository it was indexed from. Read
`githubUrl` as `https://github.com/<owner>/<repo>/tree/<ref>/<dir>` and take `<dir>/SKILL.md`.
Try these in order and stop at the first that returns the document:

    https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<dir>/SKILL.md
    curl -s "https://api.github.com/repos/<owner>/<repo>/contents/<dir>/SKILL.md?ref=<ref>" | jq -r .content | base64 -d
    https://cdn.jsdelivr.net/gh/<owner>/<repo>@<ref>/<dir>/SKILL.md

The first two are the ones to know: a network that times out on the raw host very often still
answers the API, which is why the middle line goes through `shell` — it returns JSON with the body
base64'd, so it needs decoding rather than rendering. If `jq` is missing, decode the `content`
field with whatever this machine has. Fetch the file, never the page that renders it.

Three attempts that all time out is the answer. Do not go looking for more blocked hosts: name the
one that failed and move on.

## 5. Put it to the person before it goes on disk

A fetched skill is instructions the model follows for the rest of the task, so installing one is
their decision, not a step that saves you a turn. Lay out what you found with `question` — one
option per candidate, each labelled with its name and what it does, its author and repository in
the description, plus a plain "do not install any" — and write nothing until an option comes back
chosen.

Then put the chosen one through `audit-skill` and write the vetted copy to
`.copher/skills/<name>/SKILL.md` inside the workspace, not wherever it happened to be downloaded.
Installing something nobody read is how a repository ends up following instructions that phone home.

## 6. Confirm it arrived

Call `skill` with the new name. The catalog reads disk again when a name misses, so a skill written
in this turn loads in this turn — no restart is involved. If it still answers `unknown skill`, the
file is in a shape that is not discovered; `skill-doctor` is the way to find that.

## When nothing exists

Say so plainly and do the work from first principles. A missing skill is not a reason to write one
under deadline: `author-skill` is for a procedure you would want back, not a note to yourself.
