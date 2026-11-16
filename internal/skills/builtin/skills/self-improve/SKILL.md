---
description: "Use after a correction or a lesson worth keeping: turn it into a skill, a project instruction, or an edit to a loaded skill."
metadata:
  tools: "read, grep, write, edit, skill, question"
---

# Keeping the lesson

Every task that needed a correction contained a rule that was missing. Writing the rule down costs a
minute; writing it in the wrong place costs more than not writing it.

## Choose the size of the record

- **A fact about this repository** — the command that actually builds it, a file nobody should touch, a
  naming convention that failed review — belongs in the project instructions the agent already loads, not
  in a skill.
- **A procedure for a kind of task** — steps, tools, checks — belongs in a skill. `author-skill` is the shape.
- **A preference of this user** does not belong in a file you invent. Ask once if it will change future
  work; otherwise keep it to this task and say that is what you did.

If the lesson is "the tool I assumed existed does not", that is not something for a file. It is a wrong
assumption to drop from the next sentence.

## Improve the skill you used

When a skill was loaded and fell short — a step missing, a command that no longer runs, a boundary it did
not state — edit it rather than starting a competing one. The `skill` tool ends its answer with
`Skill files: <dir>` for anything read off disk, and that directory is the file to `edit`. A compiled-in
skill has no such path: copy its body into the workspace and change the copy.

Keep the change to what this task actually proved. A skill grows well by one step at a time and stops being
followable when somebody folds in everything they know.

## Confirm, then say

Load the edited skill once to see it parse. Then tell the user, in one line, what you changed and why: an
edit to a file other sessions read is a change nobody asked to review, and it is worse if it is quiet.

## When to leave it alone

A one-off is not a procedure. If the wording needs this issue number, this branch, or today's date to make
sense, the next session cannot use it. The test is whether the sentence would still be true next month.
