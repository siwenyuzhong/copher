---
description: "Draw architecture, data flow or org structure as a real HTML topology, not an ASCII tree. Use for 架构 / 拓扑 / 组织 / 调用关系 / 部署图."
metadata:
  tools: "write, read, shell"
---

# Topology, not an ASCII tree

A tree drawn with `├─` / `└─` in a code fence is text pretending to be a picture. It hides the shape of the
system — who talks to whom, what is a peer and what is a layer, where the one writer sits. When the question is
about how parts connect, deliver a **topology**: a real diagram with nodes, labelled edges and a clear visual
hierarchy.

## Decide the shape first

Name the nodes and edges before writing any markup:

- **Layered architecture** — nodes grouped into horizontal bands (client / service / storage), edges mostly top to
  bottom. Use for 总体架构 and 分层设计.
- **Deployment topology** — nodes are machines or processes, grouped by host/region; edges cross boundaries with a
  label for the protocol (HTTP, SSH, stream). Use for 部署 / sidecar / 本地-云端.
- **Call flow / data flow** — nodes ordered left to right or top to bottom, edges numbered when order matters. Use
  for 调用链 / 数据流 / 时序.
- **Org / dependency graph** — one root with branches, or a small directed graph. Use for 组织架构 / 模块依赖.

Aim for 5–12 nodes. Collapse detail into a node's subtitle instead of adding a node for every file. If there are
more than ~15 edges, split into two diagrams rather than drawing spaghetti.

## Output

Write **one self-contained `.html` file** under the working directory (for example `docs/<subject>-topology.html`)
and tell the user its path. The UI previews `.html` files in a sandboxed iframe, so the diagram appears as a real
picture right in the conversation — no external CDN, no network fetch, no build step. Everything (CSS, SVG, JS)
lives in that one file.

## Layout rules

- Draw edges as SVG paths **behind** the nodes; nodes are HTML `<div>`s positioned on top so text stays crisp and
  selectable. Put `<svg class="edges">` first inside a relatively positioned canvas, with nodes after it.
- Give every node a role: `entry`, `service`, `store`, `external`, `client`, `note`. One role = one colour from a
  small palette (at most 5 accents). Use colour for category, never as the only signal — each node also has a
  short label and a subtitle naming the concrete thing (file, process, table).
- Layers read top to bottom; within a layer, left to right. Align nodes to a grid: equal-width cards, consistent
  gaps, one edge radius. A single card floating off-grid makes the whole diagram look broken.
- Edges are straight or gently rounded, with an arrowhead at the target and a small label for the protocol or the
  payload. A dashed edge means async / event / watch; a solid edge means a synchronous call. Show this in a legend.
- Add a compact legend at the top: role colours, solid vs dashed edges. Add a one-line caption under the title
  saying what the diagram covers.
- Cards: ~150–190px wide, 12px radius, 1px border, title in 13–14px semibold, subtitle in 11–12px monospace,
  padding 10–14px. Background panels for layers are subtly tinted and labelled on the left.
- Text contrast: body text ≥ 4.5:1 against its card; the subtitle can be muted but still legible on a dark panel.

## Behaviour

- Nodes are hoverable: highlight the node and its directly connected edges on hover, dim the rest. This is what
  makes a topology more useful than a picture — the user can trace one part without reading every line.
- Responsive: the canvas has a `min-width` of ~720px and scrolls horizontally on narrow screens; do not shrink
  cards until labels wrap into illegibility.
- Respect `prefers-reduced-motion`: transitions are 120–200ms ease-out and vanish when the user asks for less.

## After writing it

Open the file in the UI preview (or a browser) and look at it. Check: no overlapping nodes, no edges crossing a
card body, labels readable at the default zoom, legend matches the actual colours and line styles. If it fails any
of those, fix the file before reporting it. Then in the chat reply, name the file path and summarise the topology in
two or three sentences — do **not** paste an ASCII version of the same diagram.
