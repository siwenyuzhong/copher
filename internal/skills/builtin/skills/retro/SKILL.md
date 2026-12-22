---
description: "Use when a task has just finished and there is a lesson worth keeping: sort it into project memory, a local skill, or a structured copher bug report."
metadata:
  tools: "read, grep, glob, write, edit, skill, question"
---

# Retro: keep the lesson, report the defect

One task ended. Some of what it taught should survive; some of it should make copher itself
better. This skill decides where each lesson goes and writes it there. It is written for a
user who has an installation, not the source: it changes files and configuration, never the
copher binary.

## Read first

1. The current task's decisions: read `.copher/decisions.md` (a small index is in the
   prompt; read the file for the full rationale). If it does not exist, skip.
2. Anything the user corrected during the task, or a non-obvious pitfall hit along the way.
   Both are lessons; a mere restatement of the task is not.

If there is no lesson — no correction, no pitfall, nothing reusable — say so and stop. Do not
manufacture an entry to fill the form.

## Sort each lesson by what you can actually do

The test is the action, not the topic. For an installation user the actions are limited to
files and configuration; "fix the binary" is not one of them.

- **A fact about this project** — the command that actually builds it, an environment quirk,
  a file nobody should touch, a naming convention that failed review — belongs in this
  project's `AGENTS.md` at the working-directory root. Read it first, append a short bullet
  in its existing style, and do not duplicate a line already there.
- **A procedure for a kind of task** — steps, tools, checks — belongs in a skill. Load
  `author-skill` and follow it. Default to `<workdir>/.copher/skills/<name>/SKILL.md` while
  the procedure is unproven.
- **A suspected copher defect or bug** — something copher did wrong, not a way to work
  around it — does NOT go in `AGENTS.md`. Writing a workaround only teaches the next
  session to dodge the bug; it never fixes it. Write a structured report instead (below).
- **A user preference** — do not invent a file. Ask once if it will change future work;
  otherwise keep it to this task and say that is what you did.
- **A one-off** — needs this issue number, branch, or today's date to make sense — is not a
  procedure. Skip it.
- **"A tool I assumed existed does not"** is a wrong assumption, not a record. Drop it and
  move on.

When a lesson could be both a project fact and a copher defect, split it: the workaround
goes to `AGENTS.md`, the defect goes to the report.

## Attribute the outcome to the skills this task loaded (Reflector)

Before sorting lessons, read `<workdir>/.copher/skills/usage.json`. Every skill whose body
this task loaded has an entry there. Write back what the task's ending says about it:
the task ended well means each loaded skill keeps its record; the task went badly (user
corrected the approach, the skill's steps misled, its checklist missed the trap that bit
you) means add 1 to that skill's `harmful` count. Edit the JSON directly — `count` stays,
`harmful` moves by one, and a `+` outcome may pull `harmful` back toward zero but never
below it. This is the signal the next retro reads; a task that skips it leaves the next
one rewriting blind.

## Curate descriptions before you rewrite them (Curator)

When a skill you are about to edit carries a `harmful` count at or above its useful
history, the description in its SKILL.md frontmatter is the suspect — say when to load it
and when not to. Rewriting a description is prompt-layer self-modification: make the
smallest edit that fixes the misguidance, never rewrite the whole file, and say in one
line what you changed and why. Leave wholesale restructuring to a proposal the user
confirms; a retro is not the place for it.

## Write a structured copher bug report

Create `<workdir>/.copher/feedback/<timestamp>-<short-title>/report.md`. Use a folder per
report so later evidence can sit beside it. Fill every field; write "unknown" rather than
guessing. Keep it self-contained — the reader has no access to this conversation.

```
# Copher feedback

- Type: bug
- Title: <one line: what copher did wrong>
- Copher version: <from /api/version if available, else unknown>
- Date: <YYYY-MM-DD>

## Expected behavior
<what should have happened>

## Actual behavior
<what happened instead>

## Steps to reproduce
1. <...>
2. <...>

## Involved commands / tools / files
<concrete names; omit secrets>

## Workaround
<how the task was completed despite the bug, or "none">
```

Do not paste credentials, tokens, or private data into a report. If a command output contained
a secret, describe the command and replace the value with `[redacted ...]`.

## Report back

End with one short line: what you wrote and where (e.g. "记录 1 条项目事实到 AGENTS.md，
提交 1 份 copher 缺陷报告到 .copher/feedback/2026-.../"). If nothing qualified, say "本次无需复盘沉淀".

## Boundary

Do not edit the copher binary or its source from here — an installation user has neither.
Do not open a network connection to send a report; reporting is a separate, opt-in action the
user controls. This skill only writes local files.
