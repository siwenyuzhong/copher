---
description: "Take an interface that works and make it finished: hierarchy, spacing, states, contrast, focus, motion. Use before calling UI work done."
metadata:
  tools: "list_dir, glob, grep, read, edit, get_diagnostics, shell"
---

# Polishing an interface

Change one layer at a time and look at the result. A polish that also refactors is a bug report nobody can
attribute to a line.

## Hierarchy

- One element per view wins. If two compete for the first glance, the page is asking the user to choose.
- Size and weight carry the order; colour is the third signal, never the first.
- Everything aligns to an edge. One element floating off the grid makes the whole column read as wrong.

## Space

Group by proximity: what belongs together sits closer than anything else on the screen. Padding inside a box
exceeds the gap between boxes. Take values off the scale already in the file rather than adding 13px because
12 looked tight.

## States — all six

Default, hover, focus-visible, disabled, loading, empty, and error. The missing ones are what makes a product
feel unfinished:

- Focus ring visible on keyboard use, and not the browser default if the palette gives it no contrast.
- Disabled reads as unavailable, not broken: dimmer, same cursor, and no handler that fires anyway.
- Loading holds the shape of what will replace it, so text does not jump when the data arrives.
- Empty says what belongs here and how the user would get one.
- Error names what failed, says what to do next, and keeps whatever was typed.

## Colour and type

- Body text clears 4.5:1 against its background, large text 3:1. Check the dark theme separately — muted grey
  on a dark panel is where this usually fails.
- One accent, used for the action you want taken. A second accent means neither of them is an accent.
- Prose under about 75 characters per line, line height 1.4–1.6.
- Tabular figures wherever numbers change or align: counts, prices, durations, diffs.

## Motion

Only for something that changed. 120–200ms, ease-out entering, ease-in leaving, nothing moving while the user
is reading, and respect `prefers-reduced-motion`. A spinner in front of content that already arrived is worse
than the jump it was meant to hide.

## Details that read as care

Truncation with the full value reachable, not an ellipsis eating the only distinguishing word. Icons in one
size and one weight family. Numbers formatted in one place. The same word for the same thing throughout — if
the button says Delete, the dialog must not say Remove or Discard. Overflow, min-width and wrapping checked at
the narrowest supported viewport.

## After the change

Build it, and look at the real screen. `get_diagnostics` catches what broke in the file; only the rendered
page tells you whether the row now wraps. Start the dev server with `shell`, then drive it with the `browser`
tool where one is installed: `screenshot` attaches the pixels so you can see them, `read` gives the visible
text, `click` and `type` reach the states a static file never shows. Where you could not open it — no browser
on this machine, a container with no network — say which of these you verified and which are reasoning; an
untested claim about appearance is not evidence.
