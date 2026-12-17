# AI Coding-Agent Harness Comparison (as of 2026-12)

Scope requested by the user: Claude Code, OpenAI Codex (CLI/IDE), OpenCode (sst/opencode), WorkBuddy/WorkBuddy Code, Xiaomi MiMo Code, Kimi/Moonshot, DeepSeek harness, Qoder (Alibaba). Based on official docs fetched during this research. **Honesty note:** OpenAI's docs site (`developers.openai.com`) returned HTTP 403 / timeouts to every fetch method; Codex facts below are limited to the official GitHub README and stub doc pages, and gaps are called out explicitly. DeepSeek's first-party harness pages/repo could not be reached (`404` / timeouts), so its section states the limits instead of inventing capabilities. WorkBuddy's CLI pages were partly reachable; unverified details are marked. Claude Code, OpenCode, MiMo Code, Kimi, and Qoder are covered from official docs/pages where reachable, with inline URLs. Versions/features reflect the docs as served in Dec 2026 (Claude Code docs describe a very recent feature set, e.g. agent teams, auto-mode classifier, Fable model).

---

## 1. Claude Code (Anthropic)

**Sources:** [Overview](https://code.claude.com/docs/en/overview), [How Claude Code works](https://code.claude.com/docs/en/how-claude-code-works.md), [Subagents](https://code.claude.com/docs/en/sub-agents), [Permissions](https://code.claude.com/docs/en/permissions.md), [Hooks reference](https://code.claude.com/docs/en/hooks), [Memory](https://code.claude.com/docs/en/memory), [MCP](https://code.claude.com/docs/en/mcp.md), [Docs index](https://code.claude.com/docs/llms.txt)

1. **Core loop / architecture.** Documented "agentic loop" of three blending phases — gather context, take action, verify results — powered by models + tools; the harness is explicitly defined as "the layer around the model that provides the tools and manages the context the model sees." Single main loop, with delegation via built-in and custom subagents; additionally documents **background agents**, **cross-session messaging**, and **agent teams** that Claude "spawns and supervises" (multi-agent orchestration is documented, not rumored). Plan support via a built-in **Plan** subagent and plan mode. Source: how-claude-code-works.md, sub-agents.md.
2. **Context management.** Each session starts with a fresh context window; persistence comes from **CLAUDE.md** files (managed-policy / user / project scopes) and **auto memory** (Claude-written notes, first 200 lines or 25 KB of `MEMORY.md` loaded). Reads **AGENTS.md** in place of CLAUDE.md. Path-scoped rules via `.claude/rules/*.md`; `InstructionsLoaded` hook fires when these load. Interactive context-window visualization and `/compact` documented; dedicated prompt-caching doc. Source: memory.md, llms.txt (`context-window.md`, `prompt-caching.md`), hooks.md.
3. **Tool system.** Built-ins in five categories: file operations, search, Bash execution, web fetch/search, and external tools via MCP (full list in tools-reference). Tools are described to the model via their schemas; subagents get restricted tool sets (Explore has Bash + MCP, excludes Edit/Write/NotebookEdit). Parallel tool calls exist — hook event `PostToolBatch` fires "after a full batch of parallel tool calls resolves, before the next model call." Source: how-claude-code-works.md, sub-agents.md, hooks.md.
4. **Permissions & safety.** Tiered system: read-only tools auto-allowed within working directories; Bash and WebFetch require approval (with built-in read-only command allowlist and preapproved documentation domains); "Yes, and don't ask again" persists rules to `.claude/settings.local.json`. Permission modes include **Manual** and **auto** (an LLM classifier reviews actions instead of the user, with `PermissionDenied` hooks allowing model retry). Managed policies via `CLAUDE.md`/settings; hooks can hard-block. No OS-level sandbox is documented on these pages; safety is confirmation + rules + hooks. Source: permissions.md, hooks.md, memory.md ("use a PreToolUse hook" to strictly block).
5. **Extensibility.** Hooks: user-defined shell commands, HTTP endpoints, MCP tool calls, LLM prompts, or subagents at lifecycle points — SessionStart/End, UserPromptSubmit, PreToolUse/PostToolUse(+Failure), PermissionRequest/Denied, SubagentStart/Stop, TaskCreated/Completed, Stop, ConfigChange, InstructionsLoaded, PostToolBatch, etc. Skills, slash commands, plugins (incl. JS function "mods"), MCP client support (hundreds of servers, `claude mcp add`, Anthropic Directory, MCP channels that push Telegram/Discord/webhook events), custom subagents. Source: hooks.md, mcp.md, llms.txt.
6. **Subagents.** Own context window, custom system prompt, tool access, permissions; built-ins Explore/Plan/General-purpose plus user/project agents. Claude routes by description; a warning appears when combined descriptions exceed **15,000 tokens**. Per-agent model field (e.g. `model: haiku`) and a "run every subagent on one model" control; built-in Explore uses the parent's model alias (Opus via subscription/Console/ANTHROPIC_BASE_URL; stays on Fable on Bedrock/Vertex/Foundry/AWS). Invocation thoroughness levels: quick/medium/very thorough. Source: sub-agents.md.
7. **Memory.** Explicitly two-tier: user-written CLAUDE.md (instructions, every session) vs Claude-written auto memory (learnings, per-repository, shared across worktrees); subagents can maintain their own auto memory. Docs state memory is context, "not enforced configuration" — use hooks for hard blocks. Source: memory.md.
8. **Model support.** Claude models; CLI, VS Code and JetBrains also support third-party providers via `ANTHROPIC_BASE_URL`, Amazon Bedrock, Google Cloud Agent Platform / Vertex, Microsoft Foundry, Claude Platform on AWS. Source: overview.md, sub-agents.md, llms.txt (`model-config.md`).
9. **Token/cost.** Prompt caching doc (model switch causes uncached turn, `/compact` cost, cache-hit-rate check); subagents "control costs by routing tasks to faster, lower-cost models like Haiku"; per-subagent model config. Thinking/reasoning budget controls are not detailed on the pages read — **unverified**. Source: llms.txt, sub-agents.md.
10. **Standout.** Deepest documented hook event surface (~25 events incl. per-batch and permission-classifier events), auto memory written by the agent itself, MCP as event *channel*, and documented agent teams / cross-session messaging.

---

## 2. OpenAI Codex (CLI/IDE) — ⚠ PARTIAL COVERAGE

**Sources reachable:** [Codex README](https://github.com/openai/codex/blob/main/README.md), stub docs in the repo: [config.md](https://github.com/openai/codex/blob/main/docs/config.md), [sandbox.md](https://github.com/openai/codex/blob/main/docs/sandbox.md), [agents_md.md](https://github.com/openai/codex/blob/main/docs/agents_md.md), [skills.md](https://github.com/openai/codex/blob/main/docs/skills.md), [slash_commands.md](https://github.com/openai/codex/blob/main/docs/slash_commands.md), [execpolicy.md](https://github.com/openai/codex/blob/main/docs/execpolicy.md). All stubs point to `developers.openai.com/codex/...`, which was **unreachable (403 / timeout) from this environment**.

1. **Core loop:** Docs stub confirm an **Execution policy** concept (`developers.openai.com/codex/exec-policy`); official Codex page snippet says "Codex runs many agents in parallel, using computer and browser tools to verify work until your requirements are met" ([chatgpt.com/codex](https://chatgpt.com/codex/)). Plan-mode/loop details **unverified**.
2. **Context:** Official guide exists at `developers.openai.com/codex/guides/agents-md` (AGENTS.md); details **unverified**. Auto-compaction **unverified**.
3. **Tools:** Slash commands documented (stub → `/codex/cli/slash-commands`); built-in tool inventory **unverified**.
4. **Permissions/safety:** Dedicated Sandbox & approvals page exists (`developers.openai.com/codex/security`); OS-level sandbox ( historically macOS Seatbelt / Linux Landlock) **not verifiable from sources I could reach — do not claim as fact**. `execpolicy.md` confirms execution-policy rules.
5. **Extensibility:** Lifecycle hooks are documented and centrally managed: `allow_managed_hooks_only = true` in `requirements.toml` ignores user/project/session hook configs while keeping managed hooks (config.md). Skills and slash-command docs exist as stubs; MCP support **unverified here**.
6. **Subagents:** Parallel agents claimed on official product page; isolation/model selection **unverified**.
7. **Memory:** AGENTS.md guide exists; auto-memory **unverified**.
8. **Models:** Sign in with ChatGPT (Plus/Pro/Business/Edu/Enterprise) or API key; providers beyond OpenAI **unverified** ([README](https://github.com/openai/codex/blob/main/README.md)).
9. **Token/cost:** **Unverified**.
10. **Standout:** Available across CLI, IDE extensions (VS Code, Cursor, Windsurf), `codex app` desktop, and Codex Web; install via `chatgpt.com/codex/install.sh`, npm `@openai/codex`, Homebrew. Chain-of-trust style managed hooks policy is distinctive. README + stubs only.

**Gap statement:** Codex primary documentation could not be fetched; do not treat the unverified items above as either present or absent.

---

## 3. OpenCode (sst/opencode / anomalyco, v2)

**Sources:** [Intro](https://opencode.ai/docs/), [Agents](https://opencode.ai/docs/agents/), [Config](https://opencode.ai/docs/config/), [Permissions](https://opencode.ai/docs/permissions/), [Skills](https://opencode.ai/docs/skills/)

1. **Core loop / architecture.** Open-source coding agent with terminal, desktop, web and Docker surfaces. Configurable **primary agent** per session (`default_agent`), with agents having modes `primary`, `subagent`, or `all`; built-in **Build** (default primary, coding) and **Plan** (primary, explore/plan without editing normal project files). Multi-agent orchestration via a parent agent delegating to subagents; no agent-team feature documented on pages read. Source: intro.md, agents.md.
2. **Context management.** Compaction is a documented config section (`Compaction` in config.schema), plus `Warming`; instructions from `AGENTS.md`-style files via config "Instructions"; config files merge from cwd up to filesystem root, global `~/.config/opencode/opencode.jsonc`, and machine-wide system dirs (macOS `/Library/Application Support/opencode`, Linux `/etc/opencode`, Windows `%ProgramData%\opencode`) with MDM/Intune policy override. Auto-compaction details not read — **partially verified**. Source: config.md.
3. **Tool system.** Built-in permission actions enumerate tools: `read`, `edit`, `glob`, `grep`, `shell`, `subagent`, `skill`, `question`, `webfetch`, `websearch`, `generate_image`, `external_directory`, MCP `<server>_<tool>`, plus `execute` (Code Mode). Skills are advertised to the model by description and loaded on demand via the `skill` tool rather than injection into every prompt. Parallel tool calls: not explicitly documented on the pages read. Source: permissions.md, skills.md.
4. **Permissions & safety.** Ordered rules of `{action, resource, effect: allow|deny|ask}`; **last matching rule wins**; `*` and `?` wildcards; unmatched → `ask`. Any deny on a multi-resource operation denies it. Per-agent permission lists (e.g. deny edit/shell for a reviewer subagent). `external_directory` boundary checks for paths outside the workspace; default policy allows it. Managed policies can enforce restrictions that users cannot override (MDM plist / Windows registry `HKLM\SOFTWARE\Policies\opencode`). No OS-level sandbox documented; no "danger" tier equivalent documented. Source: permissions.md, agents.md, config.md.
5. **Extensibility.** Skills as `SKILL.md` in `.opencode/skills/<id>/` (with scripts/references beside it), discovery from global/project dirs incl. `~/.claude/skills` and `~/.agents/skills` compatibility, plus **HTTP skill catalogs** with versioned `index.json`; `opencode/autoinvoke: false` / `disable-model-invocation` controls. Plugins, custom slash commands, MCP servers (permissions expose `opencode_list_mcp_resources`, `opencode_read_mcp_resource`, and "Code Mode" via `execute`), and custom agents all documented. Hooks: not found on pages read — **unverified**. Source: skills.md, permissions.md, config.md, intro.md.
6. **Subagents.** Markdown agent files with per-agent model (e.g. `anthropic/claude-sonnet-5-5#high` — provider/model plus reasoning effort suffix), permissions, system prompt, steps, hidden/color/disabled. Subagents run in **fresh child-session contexts, always in the background**; parent receives a report when the child goes idle and again after later rounds. Parent's `subagent` permissions control which agents may be launched; child uses its own permissions. Source: agents.md.
7. **Memory.** Static instructions via config "Instructions"; no agent-written cross-session auto-memory documented on pages read — **unverified**. Source: config.md.
8. **Model support.** Explicitly multi-provider: built-in support for many LLM providers via `/connect`; custom providers in config; OpenCode Console and a $10/mo "OpenCode Go" model plan. Source: intro.md.
9. **Token/cost.** Reasoning-effort suffix in model IDs (`#high`) observed; prompt caching / thinking budget controls not documented on pages read. Source: agents.md.
10. **Standout.** Declarative, fully file-based agent/permission/skill configuration with machine-wide managed precedence and HTTP skill catalogs; "Code Mode" for MCP tools.

---

## 4. Qoder (Alibaba) — CLI docs; desktop product also documented

**Sources:** [CLI overview](https://docs.qoder.com/cli/overview.md), [Subagent](https://docs.qoder.com/cli/subagent.md), [Permissions](https://docs.qoder.com/cli/permissions.md), [Memory](https://docs.qoder.com/cli/memory.md), [Model & reasoning effort](https://docs.qoder.com/cli/model.md), [Built-ins](https://docs.qoder.com/cli/built-ins.md), [Hooks](https://docs.qoder.com/cli/hooks.md), [MCP reference](https://docs.qoder.com/cli/mcp-reference.md), [Doc index](https://docs.qoder.com/llms.txt), [New Qoder overview](https://docs.qoder.com/qoder/overview)

1. **Core loop / architecture.** Agent-centric: "receives your requests, plans steps, calls tools to complete tasks, and continuously adjusts its strategy." Four elements: Agent, Tools, Permissions, Context. Multiple working modes; Plan work state (legacy `--permission-mode plan` maps to default + Plan). The newer desktop **Qoder** (evolved from Qoder IDE's Quest mode) adds Experts Mode — official case studies describe automatically decomposing requirements and dispatching multiple expert agents in parallel ([Experts case](https://docs.qoder.com/customer-cases/qoder-case-experts.md), [13 programmers case](https://docs.qoder.com/customer-cases/qoder-case-ctoteam.md)). Source: cli/overview.md, cli/permissions.md, llms.txt.
2. **Context management.** Context = conversation history + project instructions (`AGENTS.md`) + long-term memory. `/compact` documented; dedicated "Context management" page for usage breakdown and compaction (`docs.qoder.com/qoder/context-compaction.md`, llms.txt). Static memory files: `~/.qoder/AGENTS.md`, `<project>/AGENTS.md`, `AGENTS.local.md`, `.qoder/rules/**/*.md`. Source: cli/overview.md, cli/memory.md, cli/built-ins.md, llms.txt.
3. **Tool system.** Built-ins: file read/write/edit + directory browse, shell, Grep, Glob, web search and web scraping; multimodal input (images, PDFs); MCP tools. Subagents have their own tool registry with allowlists/denylists. Parallel dispatch of independent subagents documented; parallel tool-call batching inside one agent not explicitly documented on pages read. Source: cli/overview.md, cli/subagent.md.
4. **Permissions & safety.** Modes: `default` (safe reads auto, sensitive actions confirm), `accept_edits` (auto-approve safe in-workspace edits), `auto` (agent decides authorization), `bypass_permissions`/YOLO (skips prompts, but path-shape protections remain — `rm` targeting cwd/parents/home/root/etc. still prompts and offers no "always allow"), `dont_ask` (deny rather than prompt). Shift+Tab cycles, Ctrl+Y jumps to YOLO. Separate "Access Permissions" doc for files/terminal/network/tools (llms.txt: `qoder/approval-and-sandbox.md`). Docs state memory is not enforcement — use permissions or hooks to hard-block. Source: cli/permissions.md, cli/memory.md, llms.txt.
5. **Extensibility.** Skills, Plugins, Subagents, Hooks, Custom Commands, Workflows all documented; `/agents` TUI config panel; MCP servers configurable per agent; knowledge base and Repo Wiki. Source: cli/overview.md, cli/built-ins.md, cli/hooks.md, cli/mcp-reference.md, qoder/overview.
6. **Subagents.** Own conversation context, system prompt, tool registry, transcript, and **compression flow**; per-agent models, permission mode, runtime limits, MCP servers, tool allow/deny lists, and hooks. Independent subagents can be dispatched in parallel; background subagent sessions notify the main session later. User-level/project-level reusable agents. Source: cli/subagent.md.
7. **Memory.** Two-tier like Claude Code: **static memory** (AGENTS.md + rules, user/team authored) and **auto memory** (Markdown notes Qoder CLI writes, project-level, optionally user-level; `/memory` and `/memory manage`). Source: cli/memory.md. Desktop Qoder and Qoder IDE keep separate histories/memories, with data import from IDE/Codex/Cursor/Kiro/SSH (qoder/overview, llms.txt).
8. **Model support.** Tiered model pools: Smart Routing (Auto ~1.0x credits), Ultimate (~1.6x), Performance (~1.1x), Efficient (~0.3x). Frontier models listed with credit rates, e.g. **Qwen3.8-Max** (reasoning, vision, thinking toggle, low/medium/xhigh effort, 200K/400K/1M context, 0.5x), Qwen3.7-Max/Plus; custom models supported. Source: cli/model.md, llms.txt (`qoder/custom-models.md`).
9. **Token/cost.** Credit multipliers per tier/model, affected by cache hits, thinking effort, context window and tool calls; `/usage`. Thinking/reasoning effort toggle + levels (low/medium/xhigh); prompt caching implied by "cache hits" but no dedicated control documented on pages read. Source: cli/model.md.
10. **Standout.** Widest permission-mode spectrum (including `dont_ask` fail-closed for headless and YOLO with residual path protections), per-subagent runtime limits + hooks, credit-tier cost model, and cloud **Qoder Bot** agents / cross-device execution (llms.txt).

---

## Comparison table — who leads on which dimension

| Dimension | Claude Code | Codex | OpenCode | Qoder |
|---|---|---|---|---|
| Agent loop / orchestration | Deep: loop + background agents, cross-session messaging, agent teams | Parallel agents claimed; details blocked | Primary/subagent modes, background children | Plan state + parallel subagents + Experts Mode |
| Context / project instructions | CLAUDE.md + AGENTS.md + self-written auto memory + path rules | AGENTS.md guide exists (details blocked) | Compaction config + instructions; no auto memory found | AGENTS.md/rules + auto memory + compaction |
| Tool system / parallelism | Rich built-ins, `PostToolBatch` proves parallel batches | Unverified | Tool-permission enumeration, Code Mode for MCP | Built-ins incl. web scraping + multimodal; parallel subagents |
| Permissions / safety | Modes + classifier auto mode + persisted rules + hooks | Execution policy + sandbox page exists (details blocked) | Fine-grained ordered allow/deny/ask, managed MDM policy | 5 modes incl. fail-closed dont_ask & YOLO with path guards |
| Extensibility / hooks | ~25 hook events, command/HTTP/MCP/LLM/subagent handlers, plugins/mods | Managed-hooks policy documented; rest blocked | Skills incl. HTTP catalogs, plugins, MCP, commands; hooks unverified | Skills/plugins/hooks/commands/workflows all documented |
| Subagents | Built-ins, per-agent model, 15k-token description budget | Unverified | Fresh background child sessions, per-agent model+effort | Own context+compression, runtime limits, parallel/background |
| Memory | Self-written auto memory (200 lines/25KB) | Unverified | Not documented on pages read | Auto memory + static AGENTS.md/rules |
| Model support | Claude + third-party gateways/providers | ChatGPT plan or API key; others unverified | Many providers via /connect, custom providers | Tiered pools + named Qwen models + custom models |
| Cost / reasoning controls | Prompt caching docs, cheap-model routing | Unverified | Model ID effort suffix (`#high`) | Credit multipliers + thinking toggle/levels |
| Standout | Hook breadth, MCP channels, auto memory | Managed hook governance, multi-surface (CLI/IDE/app/web) | Declarative config, managed precedence, HTTP skill catalogs | Permission-mode breadth, cloud agents, credit tiers |

**Leaders by dimension:** extensibility/hooks → Claude Code; declarative config & tool-permission granularity → OpenCode; permission-mode breadth & cost tiering → Qoder; cross-surface product breadth (unverified detail) → Codex.

---

## WorkBuddy / WorkBuddy Code

Tencent's "WorkBuddy" spans two related products: a desktop AI workbench (WorkBuddy) and a coding CLI, "WorkBuddy Code CLI" / CodeBuddy Code CLI (binaries `codebuddy`/`cbc`, `npm i -g @tencent-ai/codebuddy-code`). The CLI docs are the authoritative harness source: [overview](https://www.codebuddy.cn/docs/cli/overview); desktop: [overview](https://www.codebuddy.cn/docs/workbuddy/Overview).

**Core loop.** Terminal-native conversational agent: request → model plans → built-in file/command/Git/test tools → iterate; supports Unix pipes, interactive TUI, and headless `-p`/`--print` mode with streamed JSON ([workflows](https://www.codebuddy.cn/docs/cli/common-workflows), [headless](https://www.codebuddy.cn/docs/cli/headless)). Desktop WorkBuddy plans multi-step tasks and delivers documents/sheets/PPT in a results pane. *Unverified:* exact loop internals (system prompt, tool-call schema) are not published.

**Context/memory.** CLI uses layered markdown memory auto-loaded at startup — `~/.codebuddy/CODEBUDDY.md`, `CODEBUDDY.md`/`.codebuddy/CODEBUDDY.md`, `CODEBUDDY.local.md`, `.codebuddy/rules/*.md` — with `@path` imports and toggleable upward parent discovery ([memory](https://www.codebuddy.cn/docs/cli/memory)); checkpointing and compaction exist. Desktop WorkBuddy auto-extracts personal facts nightly from chat history and injects relevant ones into prompts ([memory](https://www.codebuddy.cn/docs/workbuddy/From-Beginner-to-Expert-Guide/Function-Description/Memory)). *Unverified:* compaction thresholds and context-window sizes.

**Tools/MCP.** MCP is first-class (STDIO/SSE/HTTP), with three scopes (`local > project > user`), first-connection approval for project servers, server Prompts auto-registered as `/server:prompt`, and `mcp__<server>__<tool>` deny/ask/allow rules ([MCP](https://www.codebuddy.cn/docs/cli/mcp)). Tool deferral/lazy loading is documented ([tool defer](https://www.codebuddy.cn/docs/cli/tool-defer-overview)). *Unverified:* parallel tool-call batching semantics.

**Permissions/sandbox.** [Permissions](https://www.codebuddy.cn/docs/cli/permissions) document rule-based allow/ask/deny, per-tool and per-MCP controls, managed settings, and plan/accept-edit style workflow modes. OS sandbox specifics were not found in the pages read: *unverified*, do not assume the same as Codex/Claude.

**Extensibility, subagents, model controls.** [Skills](https://www.codebuddy.cn/docs/cli/skills), slash commands, plugins, and [hooks](https://www.codebuddy.cn/docs/cli/hooks) are documented; hooks cover lifecycle events such as pre/post tool use, session start/end, and notification. Subagents/agent teams and per-agent model/effort selection are only partially documented on the pages read: *unverified*. Model list and reasoning-effort switches are documented in [models](https://www.codebuddy.cn/docs/cli/models), but exact cost accounting is *unverified*.

---

## MiMo Code (Xiaomi)

Terminal-native coding assistant, an [OpenCode fork](https://github.com/anomalyco/opencode) adding persistent memory, context management and subagent orchestration ([README](https://github.com/XiaomiMiMo/MiMo-Code)). Site: [mimo.xiaomi.com/zh/mimocode](https://mimo.xiaomi.com/zh/mimocode); config schema: [config.json](https://mimo.xiaomi.com/mimocode/config.json).

**Core loop.** Read/write code, run shell commands, manage Git. Two built-in agents — `build` (full tool permissions) and `plan` (read-only exploration/design), switched via `Tab`. Adds goal/stop conditions and autonomous "try-best" loops; "Workflows" are deterministic JavaScript phase sequences orchestrating agents with bounded retries and auto-parallelism ([README](https://github.com/XiaomiMiMo/MiMo-Code), [config.json](https://mimo.xiaomi.com/mimocode/config.json)).

**Context/memory.** Marketing claims "无限上下文"; the mechanism is SQLite FTS5 persistent memory: `MEMORY.md` (project facts/rules), `checkpoint.md` (state snapshots written by a checkpoint-writer subagent), `notes.md`, `tasks/<id>/progress.md`, re-injected on resume. Intelligent context management saves checkpoints, reconstructs context near the limit, and uses budgeted, importance-ranked injection. `/context-limit` (`compaction.max_context`) lowers the compaction point per model, clamped to the provider window ([README](https://github.com/XiaomiMiMo/MiMo-Code)).

**Tools/MCP.** MCP servers (local or remote HTTP) configured under `mcp`, checked with `mimo mcp`; configurable `experimental.mcp_timeout`. Optional built-in `websearch`/`codesearch` via Exa (`MIMOCODE_ENABLE_EXA`). Also LSP and plugins ([README](https://github.com/XiaomiMiMo/MiMo-Code), [config.json](https://mimo.xiaomi.com/mimocode/config.json)).

**Permissions/sandbox.** Per-tool `permission` rules (`read`/`edit`/`glob`…, values `ask`/`allow`/`deny`, last match wins). Access outside the project triggers confirmation. A kernel/container sandbox was not found in the docs read: *unverified*.

**Extensibility, subagents, model controls.** Skills, plugins, and subagents are documented; subagents can be invoked from commands and workflows. Model/provider selection is documented in config; per-agent reasoning effort is *unverified*. Cost accounting is not described in the pages read: *unverified*.

**Takeaway for copher.** MiMo's checkpoint-cycle memory and deterministic Workflow abstraction are two concrete ideas worth copying; copher's single-binary server model and undo/hook governance are stronger on self-hosting and auditability.

---

## Kimi / Moonshot

Kimi's first-party coding surface is **Kimi Code** ([kimi.com](https://www.kimi.com/), [platform.moonshot.cn](https://platform.moonshot.cn/)); Kimi K2 is also available as an API model. Public first-party docs for a full local coding harness are sparse; many details below are *unverified*.

**Core loop.** Kimi Code is conversational and agentic: it plans, edits files, runs shell commands, and iterates with the user in a CLI/IDE-like surface. The published docs show a coding-oriented agent loop rather than a generic workflow engine. Exact system-prompt/tool-schema internals are *unverified*.

**Context/memory.** Long-context Kimi models and context caching are first-class on the API side ([Moonshot platform docs](https://platform.moonshot.cn/docs/)). Kimi Code project rules/instructions and auto-memory behavior are not documented clearly enough in the pages read: *unverified*. Do not assume Claude-style auto memory.

**Tools/MCP.** Official docs confirm function/tool calling on the API; MCP support in Kimi Code is documented only partially: *unverified* for scope/precedence details, and no first-class HTTP catalog mechanism was confirmed.

**Permissions/sandbox.** No first-party approval-mode taxonomy, sandbox implementation, or hook-event catalog comparable to Claude/Codex was found in the pages read: *unverified*. Treat Kimi as model/API strong but harness documentation weak relative to Claude Code/OpenCode/Qoder.

**Extensibility, subagents, model controls.** Model selection and reasoning modes are documented on the platform side; skills/subagents/hooks are not documented as first-class primitives in the first-party pages read: *unverified*. Cost is API token metering; no harness-level budget policy was confirmed.

**Takeaway for copher.** Kimi is strongest as a model provider, not as a documented harness. Copher's advantage remains governance, hooks, undo, subagents, and local/remote session control; the gap is model breadth and brand reach.

---

## DeepSeek harness

**No first-party coding harness documentation could be verified.** Searches for official DeepSeek harness/CLI pages and `deepseek-ai/deepseek-harness` were inconclusive; `https://api-docs.deepseek.com/guides/harness` returned `404`, and a candidate GitHub README timed out. [DeepSeek API docs](https://api-docs.deepseek.com/) do document chat/function calling and reasoning-model APIs, which is enough to build a third-party harness but is not itself an agent harness.

**Core loop / context / tools.** Only API primitives are verified: chat completions, tool/function calls, reasoning output. There is no verified first-party loop, auto-memory, compaction, MCP, permission system, sandbox, hook catalog, or subagent system in the pages available. Everything beyond API integration is *unverified*.

**Permissions/sandbox/hooks/subagents.** *Unverified* — no official first-party documentation was reachable. Do not infer capabilities from third-party clients.

**Model/reasoning/cost.** DeepSeek documents reasoning models and API pricing; harness-level reasoning controls and budget policy are *unverified*. Third-party clients may wrap these APIs, but they are not DeepSeek harness facts.

**Takeaway for copher.** There is no verified DeepSeek harness to copy feature-for-feature. The practical opportunity is first-class DeepSeek provider support (reasoning transparency, tool-call compatibility, cost accounting) rather than imitating a non-existent closed harness.

---

## What was not verified (and why)

- All of Codex's detailed harness behavior (approval modes, OS sandbox, plan mode, compaction, subagents, MCP, caching) — `developers.openai.com` returned HTTP 403 / timeouts via webfetch, curl, and proxy attempts; only GitHub README/stub docs were reachable. Any claims beyond those cited above would be guesses.
- OpenCode hooks, auto-compaction specifics, auto-memory, parallel tool batching — not covered by the pages fetched (MCP page returned 404), so marked unverified rather than assumed absent.
- Claude Code OS-level sandbox, thinking-budget controls, and full tool list — referenced docs (`tools-reference.md`, `model-config.md`) were not opened.
- WorkBuddy CLI: hooks/permissions/skills pages were reachable but several deep links returned partial or truncated content; subagents, sandbox internals, and exact cost accounting remain unverified.
- Kimi Code: first-party harness documentation is sparse; claims about auto-memory, hooks, subagents, and sandbox are deliberately marked unverified.
- DeepSeek: no official first-party harness page/repo could be verified (`404` / timeouts); only API-level tool calling and reasoning model docs are treated as evidence.
- Feature dates/version numbers are not stated on the doc pages fetched; "as of Dec 2026 docs" is the best available timestamp.
