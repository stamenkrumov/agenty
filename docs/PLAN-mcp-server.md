# PLAN — The agenty MCP server (LOCA-189)

Status: proposed — plan for the MCP server story (LOCA-189); the outcome
breakdown in §6 became the implementation tasks of the Agenty MCP server
sprint. Author: worker session, 2026-12-21. Research basis: the CLI faces
(`go/cmd/agenty/main.go` dispatch, `workflows_cli.go`, `skills_cli.go`,
`flows_cli.go`, `watch` status), the spawn-time MCP injection path
(`wrapper.go` mcp-keep → lean merge, `agentfacts.go` mcp-servers-file), the
builder core (`builder_core.go`, `builder_schema.go`, PLAN-workflow-builder.md)
and the export bundles (LOCA-183).

## 1. Problem

The framework is operated through faces that all assume a person at a
keyboard, or an agent that can shell out:

- **The terminal CLI** (`agenty`, `agenty watch --status`, `agenty flows`, …)
  prints human-formatted text. An agent can run these commands, but it gets
  stdout it must parse, and to do any of it the agent needs a full shell —
  all-or-nothing power to check a watcher's state.
- **The web UI / panel / builder** are browser screens; an agent cannot use
  them at all.
- **Worker sessions cannot author their own working material.** A flow or a
  workflow is hand-written JSON/markdown, curated by the operator. A worker
  that hits a task needing a specific throw-away flow has no protocol-level
  way to create one — it waits for the operator, or edits files blind.

Meanwhile the framework already talks to agents through MCP — it injects
third-party servers (paca, doop, playwright) into worker sessions at spawn
time. The framework itself has no MCP face: nothing an agent can call
*structured* about agenty.

## 2. Concept

A new subcommand **`agenty mcp`**: a stdio MCP server that exposes the
framework's operational surface as MCP tools, built entirely on cores that
already exist — watcher state, the catalog engine, the builder core, the
export bundles. No new engine, no new storage, no new runtime.

Two intended audiences, one server:

- **Operators with their own AI agent.** The operator registers `agenty mcp`
  in the agent they already use (Claude Code, opencode — a one-line
  registration, printed by `agenty mcp --print-config`) and then works in
  plain language: *"is the watcher healthy? what sessions are running?"*,
  *"what flows exist for the agenty project? compile review-then-fix"*,
  *"build me a flow that does X and land it in the catalog."* The agent gets
  typed tools with structured results — no shell, no stdout parsing.
- **Worker agents, automatically.** The watcher's spawn path already merges
  declared MCP servers into the lean config each session runs with
  (mcp-keep → `mergeDeclaredServersForSpawn` → lean file). The `agenty`
  server entry joins that merge, so every worker session gets it with zero
  operator setup. A worker that needs a task-specific flow creates it as a
  project-scoped flow (`flows_save`), compiles it (`flows_compile`), and
  lands it as a catalog workflow (`workflows_new`) — the next spawn of that
  project composes it like any other catalog entry. Throw-away is the normal
  case: the flow file lives in the project scope and is deleted when done.

**Transport: stdio only (v1).** Local process, no network listener, no port,
no auth — consistent with the framework's no-container, local-first posture
(the panel/UI/builder ports exist because they host screens; a protocol
server does not need one). Streamable HTTP is a possible later face, not a
v1 goal.

**Implementation: stdlib-only, minimal pinned surface.** `go.mod` has zero
dependencies today and the repo's culture is plain Go. MCP is JSON-RPC 2.0
over stdio; v1 implements exactly the methods a tool server needs —
`initialize`, `notifications/initialized`, `tools/list`, `tools/call`,
`ping` — with protocol-version negotiation and spec-shaped errors. The server
dispatches in `main.go` under the established Go-only precedent (panel,
tools, setup, watchers, agents, endpoints, ui, notify, workflows, skills,
flows, builder — each a `return`-ing branch that never falls through to the
wrapper).

**Every tool maps to an existing verb.** The CLI verbs (`agenty flows
compile`, `agenty skills list`, `agenty workflows compose`, `agenty watch
--status`) are thin faces over library functions; the MCP tools call the same
functions. The MCP face invents no new behaviour in v1 — it is a new door
into the same rooms, which is what keeps it small and testable.

## 3. Tool surface (v1)

### 3.1 Observability & catalog reads (outcome 2)

| Tool | Maps to | Returns |
|---|---|---|
| `agenty_status` | `agenty watch --status` data sources (state files, daemon liveness) | structured snapshot: watcher active/paused, per-project sessions + last decisions, state-dir paths |
| `skills_list` | catalog engine | every skill: name, origin (seed/user), one-line description |
| `skills_show` | catalog engine | full skill markdown |
| `workflows_list` | catalog engine | every workflow: name, origin, attached skills |
| `workflows_show` | catalog engine | full workflow markdown |
| `workflows_compose` | the watcher's compose path | the assembled prompt a spawn would get for a named workflow |

### 3.2 Flow authoring (outcome 3)

| Tool | Maps to | Returns |
|---|---|---|
| `flows_list` | builder core | both scopes with origin markers |
| `flows_show` | builder core | graph JSON + validation findings |
| `flows_save` | builder core save | create/update a flow graph (project or global scope); the schema validator's findings come back as structured results; seeds are never edited in place (copy-on-write rule) |
| `flows_delete` | builder core | user copies only |
| `flows_compile` | builder core compile | compiled workflow markdown + the verdict-protocol section + validation verdict |
| `flows_export` | export bundles (LOCA-183) | the portable `agenty.export/v1` bundle JSON as the tool result |
| `workflows_new` | catalog engine | land a compiled (or hand-written) workflow in the user catalog; the worker throw-away loop's last step |

### 3.3 What is deliberately NOT a tool (v1)

- **No session spawning, no watcher control** (`--pause`/`--resume`/`--once`):
  an agent must not be able to steer the daemon that manages it. Status is
  read-only.
- **No board (paca) tools.** Worker sessions already receive the paca MCP
  server through the same injection path, and an operator who wants board
  access registers paca MCP directly; a second board path inside agenty MCP
  would mean a second credential route for no new capability.
- **No skill authoring** — skills stay read-only in v1; authoring is flows +
  compiled workflows (a skill is prose the operator curates).

## 4. Components

- **`mcp_cli.go`** — the `agenty mcp` dispatch branch in `main.go` (Go-only
  precedent, LOCA-35 `return` lesson), `--print-config` client-snippet mode,
  its own usage text (never a `usageText` line — same rule as flows/builder).
- **`mcp_server.go`** — JSON-RPC 2.0 framing over stdio: line-delimited
  messages, `initialize` negotiation (pin the served protocol version,
  echo the client's when supported), lifecycle notifications, `ping`,
  protocol-error shapes; sequential tool execution on the single stream.
- **`mcp_tools.go`** — the tool registry: name → handler, input schema,
  result shaping. Tool errors surface as MCP tool-result errors
  (`isError: true` + a human-readable message), never as protocol errors or
  stack traces.
- **Integration (outcome 4)** — the wrapper's lean-merge injection adds the
  `agenty` entry (`command: agenty`, `args: ["mcp"]`) to every worker
  session's merged MCP config; the existing `AGENTY_MCP=off` is the kill
  switch. `agenty mcp --print-config` prints ready-to-paste registrations
  for the resolved agent (claude-code: `claude mcp add` / `.mcp.json`;
  opencode: its config file) so the operator face is copy-paste, not
  research.
- **Tests** — hermetic, in the repo's suite style: handshake against a
  synthetic client, `tools/list` shape, a tool-call round trip, unknown
  tool, malformed request, and the injection path's merge behaviour (the
  lean-merge tests already exist; the new entry rides them).

## 5. Intended use — the two loops

**Operator loop** (agent + `agenty mcp`, registered once):

1. *"Watcher, what's the state of the machine?"* → `agenty_status` → the
   agent answers in plain language from structured data.
2. *"What flows do I have?"* → `flows_list` (both scopes, origins marked).
3. *"Draft a flow for triaging maintenance findings and compile it."* →
   `flows_save` (validator findings back before save), `flows_compile` →
   the compiled workflow markdown.
4. *"Land it."* → `workflows_new` → it is a catalog workflow; the watcher
   composes it on the next spawn like any entry.

**Worker loop** (inside a watcher-managed session, server already injected):

1. Mid-task, the worker sees a repeatable sub-shape worth keeping (a
   verification sequence, a repo-specific procedure).
2. `flows_save` a project-scoped flow; `flows_compile` to check the
   verdict protocol; `workflows_new` if it should survive the session.
3. Next spawn of the project composes the compiled workflow; the throw-away
   flow file is deleted when the task ends (or kept project-scoped).

Project-scope flows landed in `<repo>/.agenty/flows/` per the builder core's
rule at the time of writing — LOCA-185 has since settled where project scope
lives (the config dir, keyed by the project: `~/.config/agenty/projects/<key>/flows/`),
so a throw-away flow never dirties a managed repo. See docs/MCP-SERVER.md.

## 6. Outcome breakdown (→ paca tasks, Agenty MCP server sprint, Todo lane)

One task per outcome item, created in dependency order (task numbers ascend
with pull order, so normal selection implements them in sequence). Each task
carries its dependency line and references the plan section it implements.
Docs live inside the outcome task that changes behaviour — except the
dedicated user guide (§6.5), which the story explicitly asks for.

1. **MCP server core** (§2, §4) — `agenty mcp` dispatch branch, JSON-RPC
   framing, `initialize` negotiation, `tools/list` + `tools/call`, `ping`,
   error contract, the tool-registry machinery; hermetic protocol tests
   against synthetic tools. Depends on: nothing.
2. **Observability & catalog-read tools** (§3.1) — `agenty_status`,
   `skills_list/show`, `workflows_list/show/compose` wired to the existing
   state-file readers and catalog engine. Depends on: 1.
3. **Flow-authoring tools** (§3.2) — `flows_list/show/save/delete/compile/
   export`, `workflows_new` wired to the builder core and export bundles;
   validator findings and seed-protection surfaced through tool results.
   Depends on: 1.
4. **Integration: operator + worker registration** (§4, §5) — the
   built-in `agenty` entry in the spawn-time lean merge (on by default,
   `AGENTY_MCP=off` kill switch), `agenty mcp --print-config` client
   snippets, merge-path tests. Depends on: 1, 2, 3.
5. **Documentation** — `docs/MCP-SERVER.md`: what the server is, the tool
   table, the operator guide (registration + example prompts), the worker
   guide (the throw-away flow loop), security posture (stdio-only, no
   shell, no daemon control, seeds protected), troubleshooting; plus the
   README section and per-task CHANGELOG/usage-text hygiene. Depends on:
   1–4.
6. **Final verification** — created last, highest task number; carries the
   story lifecycle rule (posts the outstanding list once and parks Blocked
   if any outcome is still open at its first run; Done only when every
   outcome task is Done). Depends on: all of the above.

## 7. Non-goals (v1)

- **No HTTP/SSE transport.** stdio only; a network face is a later decision
  with its own auth story.
- **No MCP resources/prompts primitives.** Tools only in v1; the framework's
  prompts stay in the catalog, not the protocol.
- **No daemon control, no session spawning.** Status reads only — see §3.3.
- **No board bridging.** See §3.3.
- **No skill authoring.** See §3.3.
- **No new runtime.** Compile stays prompt-level exactly as the builder core
  defines it; the verdict protocol is untouched.

## 8. Risks / open questions

- **Tool-surface sprawl.** Every future verb invites a tool. v1 is
  deliberately read-heavy plus authoring; control verbs stay out until the
  read face proves useful, and §3.3's exclusions are written down so the
  boundary is a decision, not a default.
- **Every worker session sees the new server.** The injection point is the
  existing lean merge, the entry is one server with a small tool list, and
  `AGENTY_MCP=off` already kills all injection. The docs position the split
  explicitly: MCP is the status/authoring face, the CLI stays the execution
  face — workers should not start preferring MCP for things the CLI does
  better (interactive session control).
- **Protocol drift.** The served protocol version is pinned in
  `initialize` negotiation and the handshake is parser-tested now; a future
  version bump is a schema question, not a rewrite.
- **LOCA-185 interaction.** Project-scoped flow storage is a known sore
  point; this story rides the existing rule and does not redefine it.