---
description: "Use when a skill is missing from the index or will not load: find the file problem and fix it without restarting."
metadata:
  tools: "list_dir, glob, grep, read, skill, shell"
---

# When a skill does not show up

Three failures look the same from the outside: the file exists, the index does not list it, and the
`skill` tool answers `unknown skill`. Work through them in order.

## 1. Is it a shape that is discovered?

A folder yields a skill only as `<dir>/<name>/SKILL.md` or `<dir>/<name>/skill.md`; a loose file only
as `<dir>/<name>.md`. Anything else — a `README.md` in the folder, a skill nested one directory too
deep, a file named after the procedure but living in `docs/` — is a file that exists and is not a skill.

    list_dir <one of the skill directories>
    glob **/SKILL.md

## 2. Does the header parse?

The block is two `---` lines at the very first byte of the file, enclosing valid YAML. A missing fence,
a leading blank line, or tabs instead of spaces leaves the whole file as body and no name. The keys read
are `name`, `description` and `metadata`; a typo in one of them shows up as an index entry you did not
write, or a description that is the first line of the body.

## 3. Which layer did it land in?

Layers are scanned lowest precedence first: the compiled-in skills, then `$XDG_CONFIG_HOME/copher/skills`,
`~/.copher/skills`, `<project root>/.copher/skills`, `<working directory>/.copher/skills`, then any
directory named by the `skills` config key. **The last layer holding a name wins** — so a project skill
replaces an operator skill of the same name, and a configured directory replaces both. Nothing warns you.

`GET /api/skills` answers every name with the path it came from, and the skills panel shows the same. That
is the answer to "which copy did I just load".

## 4. Was it dropped for size?

One megabyte is the cap. A file over it is skipped without a message, and there is no partial load to
notice — so a body padded with pasted documentation disappears rather than degrading.

## 5. Is the snapshot simply newer than the write?

The catalog re-reads its sources when a name misses, and at most once every couple of seconds, so a skill
written a moment ago loads in this turn without restarting anything. If it still misses after that window,
the problem is 1 through 4, not staleness. Two ways to force the read: the refresh button in the skills
panel re-requests the list from disk, and `/reload` in the terminal rebuilds the config and the catalog.

## 6. It loads, but the model never picks it

The index shows one line per skill. A description that names the subject instead of the situation is
invisible at the moment of choice: "Release notes generator" competes with nothing, "Use when a release
needs notes, a version bump and a tag" is picked. Rewrite the description around the trigger.

The person can bypass the choice entirely: type `@<id>` in the composer. The ID is the file or folder
name (case-sensitive, ASCII), not the frontmatter `name`, and the body is loaded with that message. If
`@id` does not find the skill, the ID is wrong even though the panel shows the skill — check the path,
not the display name. Two boundary rules bite: an `@` glued onto an ASCII word is read as an email
address, and a non-ASCII ID cannot be typed at all, because the token stops at the first byte the
scanner does not know.

## What not to do

Do not move the file to an invented "standard" location; the layers listed above are the whole rule. Do not
keep two directories with the same skill name expecting both to load — one is invisible, and the way to see
it is `list_dir` on each layer. Do not restart the process to fix a path: a restart re-reads the same wrong
path.
