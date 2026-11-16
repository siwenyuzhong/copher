---
description: "Use when a procedure is worth keeping: write a SKILL.md, install it where copher reads skills, and confirm it loads."
metadata:
  tools: "list_dir, glob, read, write, edit, skill"
---

# Writing a skill

A skill is one markdown file: a frontmatter block the model reads to decide whether to open it, and
a body that is the procedure itself. Both halves are written for a reader who is in the middle of a
task and does not have time for an essay.

## Where it goes

Skills are discovered in two shapes, and layers are read lowest precedence first — a later layer
holding the same name replaces what came before:

1. `builtin:skills/<name>/SKILL.md` — compiled into the binary, not writable.
2. `$XDG_CONFIG_HOME/copher/skills` and `~/.copher/skills` — this operator, every project.
3. `<project root>/.copher/skills` — shared with the repository, so it belongs in version control.
4. `<working directory>/.copher/skills` — this workspace only.
5. Any directory named by the `skills` config key.

Default to 4 while the procedure is unproven and to 3 once the team should carry it. Both sit inside
the workspace, so writing there needs no out-of-tree approval.

A loose file is `<dir>/<name>.md`; a folder is `<dir>/<name>/SKILL.md` (or `skill.md`). Prefer the
folder — it is the shape that can grow a companion file later.

## The header

    ---
    description: "Use when <the situation the reader is in>: <what this does for them>."
    metadata:
      tools: "read, edit, skill"
    ---

Only `name`, `description` and `metadata` are read; anything else is dropped without a word. The name
comes from the file or folder unless `name:` overrides it. `description` is the entire sales pitch: it
is the only line visible before the decision to load, so it names the trigger rather than the virtue.
Start it with "Use when…" (or "当…时用" in Chinese) and describe the moment the reader is in, not the
topic of the file. "Use when a release needs notes, a version bump and a tag" is a description.
"Helps you write great skills" is not. Keep it to one line under 160 bytes: every prompt pays for it.

The folder or file name is the skill's ID — what a person types after `@` in the composer. It is
case-sensitive, ASCII only, and should stay lowercase kebab-case: a mention stops at the first
non-ASCII character, so Chinese can sit right against it (`帮我@brief`) without being read as part of
the name. A frontmatter `name:` changes only the display name; the ID remains the path, and both load
the same skill.

## The body

- Steps in the order they are performed, each naming the tool or file it touches.
- What to check before moving on, and what it means when the check fails.
- The boundary: when this skill does not apply is as useful as when it does.
- Commands exactly as they should be run, real flags included. A paraphrased command is a bug the
  reader has to find.
- Under a megabyte. Past that the file is skipped when scanned, and a prompt that carries a document
  is a cost paid on every turn.

Do not restate general guidelines or describe the agent's own capabilities — the body is only for what
is specific to this procedure.

## Install and check

1. `write` the file.
2. `skill` with its name; the body comes back and the catalog re-reads disk when a name misses, so no
   restart is involved.
3. If it will not load, `skill-doctor` gives the diagnosis order.

One procedure per skill. Two procedures in one file means the model loads the second when it wanted
the first, and neither gets followed.
