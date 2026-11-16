---
description: "Use when a page is about to be built or redesigned: settle audience, temperament, type, palette and spacing before writing code."
metadata:
  tools: "list_dir, glob, grep, read, question"
---

# Choosing a design direction

Generic output comes from starting at the third question. Answer these in order; the rest follows.

## 1. Who is reading, and what do they need in ten seconds

Name the person and the single decision this page serves. "A developer picking a plan" and "an accountant
approving a purchase" do not share a palette. If the audience really is unknown, ask once — `question`, for
the audience and the temperament, never for a colour.

## 2. What it should feel like

One sentence, and not from the list of adjectives: "a receipt", "a lab notebook", "a well-lit workshop". A
concrete referent decides more than a mood board does. Then say what it must not resemble — a dashboard
template, the marketing page of a font.

## 3. The four numbers everything else inherits

- **Type.** One family, or two that differ in purpose. Fix a scale you can name a ratio for — 12/14/16/20/28
  — and use at most three weights in a view.
- **Colour.** One neutral ramp, one accent, one semantic set. Define the dark values on purpose; a theme made
  by inverting looks like one.
- **Space.** A scale of multiples of four: 4/8/12/16/24/32/48. Padding, gaps and margins come from it and
  from nowhere else.
- **Edges.** One corner radius and one shadow recipe. A card carrying three radii is a card nobody designed.

## Anti-patterns that read as machine-made

Three equal cards under a centred hero. A gradient behind a heading. Emoji standing in for icons. Every
section opened by a small-caps eyebrow. A border on everything. Text at full measure with no column width.
Heading and body separated only by weight 700 versus 400. None of these is a crime; together they are a
template, and a template is what a reader recognises as nobody's opinion.

## Before writing the code

Say the direction in two sentences at the top of your answer, then build it. If the repository already has
tokens, a scale, or a component set, use them: consistency with the code you were given outranks better taste
introduced alone. `grep` for the existing spacing values before inventing a number — a second scale added to
the first is how a design system starts rotting.

## Where this does not apply

A fix to an existing screen's alignment, contrast or states is not a direction decision; `ui-polish` is that
job, and it should not reopen what this skill would settle.
