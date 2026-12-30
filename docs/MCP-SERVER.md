# The agenty MCP server — `agenty mcp`

Guide for the MCP face of the agenty framework. Written for both audiences
the server serves: **users** who register it with their own agent, and
**worker sessions** that receive it automatically from the watcher's spawn
path.

The tool table below is **drift-checked**: `tests/smoke.sh` runs the built
binary's `tools/list` and compares it — both directions — against the table
between the `mcp-tool-table` sentinels in this file, including every tool's
input-schema properties. A tool cannot be added, renamed or re-argumented
without this guide moving in the same commit.

## 1. What the server is

`agenty mcp` is a **stdio MCP server**: line-delimited JSON-RPC 2.0 on stdin,
responses on stdout. It exposes the framework's operational surface as MCP
tools, built entirely on cores that already exist — the watcher's state
files, the catalog engine, the builder core, the export bundles. No new
engine, no new storage, no new runtime; every tool is a new door into a room
the CLI already has (`agenty watch --status`, `agenty skills list`,
`agenty flows compile`, …).

- **Protocol (v1):** `initialize` (version negotiation, served version
  `2025-06-18`), `notifications/initialized`, `tools/list`, `tools/call`,
  `ping`. Tool execution is sequential on the single stream.
- **Transport:** stdio only. No network listener, no port, no auth — the
  peer is whatever process spawned it.
- **Error contract:** a failing or unknown tool comes back as a successful
  response carrying `isError: true` and a readable message — never a protocol
  error, never a stack trace. A handler that panics is contained and fails
  the same way. Malformed requests get spec-shaped JSON-RPC errors.
- **Registration:** `command: agenty`, `args: ["mcp"]` — the same two facts
  for every agent. Every agenty-managed session gets the entry injected at
  spawn time, interactive and watcher-spawned alike (LOCA-255: the
  mandatory core set — `agenty`, `websearch`, `paca`, `doop` — is guaranteed
  in every session's effective config, and the lean rewrite never drops a
  core entry); operators register it once by hand (§2). Worker-session prompts
  also carry an awareness note — the `agenty-mcp` skill attached to the
  worker and worker-resume workflows — so sessions know the server is
  registered for them and that its authoring tools can create custom and
  single-use workflows for complex tasks.

### The v1 tool surface

Sixteen tools: six observability/catalog reads, seven flow-authoring tools,
and three NVD vulnerability-layer tools (LOCA-259 — the local CVE corpus the
maintenance watcher refreshes, read through the same server). Results are
structured JSON — an agent
consumes data, never formatted stdout.

<!-- mcp-tool-table:start -->
| Tool | Input | Result |
|------|-------|--------|
| `agenty_status` | — | Read-only machine snapshot: daemon liveness (lock probe), watcher config (state/log dirs, scan dirs, engine URL, session cap, new-session mode), and one row per project — name, priority, state, paused, session, handoff, next decision. The data behind `agenty watch --status`, unformatted. |
| `skills_list` | — | Every skill in the catalog (shipped seeds + user skills): name, origin, one-line description — plus any `problems` the list could not read. |
| `skills_show` | `name` | One skill as the catalog engine sees it: origin, extends, attached skills, declared tools, description, file path, and the full markdown body. |
| `workflows_list` | — | Every workflow (seeds + user): name, origin, description, attached skills — plus `problems`. |
| `workflows_show` | `name` | One workflow's parsed entry and full markdown body (the same doc view as `skills_show`). |
| `workflows_compose` | `name` | The assembled prompt a spawn of that workflow would receive — the catalog engine's compose output, exactly the bytes the watcher's compose path writes. Includes origin and char count. |
| `flows_list` | — | Every flow in both scopes (project + global): name, scope, path, block count and per-type breakdown, description — or its `parse_error`. Also names the two scope directories. |
| `flows_show` | `name` | One flow: scope, path, block and edge counts, the full graph JSON, and the schema validator's findings (empty list when valid). |
| `flows_save` | `name`, `graph` (required); `scope` (optional: `project` \| `global`, default `project`) | Upsert of an `agenty.flow/v1` graph (schema, nodes, edges) — `{saved, name, scope, path, created}`. An invalid graph comes back as a tool error carrying the validator's code+path+reason findings and **nothing is written**. |
| `flows_delete` | `name` (required); `scope` (optional — default: project first, then global) | `{deleted, report}`. Flows are user territory — there are no shipped flow seeds to protect. |
| `flows_compile` | `name` | The saved flow rendered as workflow markdown (frontmatter, blocks in walk order, a verdict-protocol section per condition and loop) — `{name, scope, path, markdown, chars, valid}`. **Writes nothing**; a flow with validator findings comes back as a tool error carrying them. |
| `flows_export` | `name` | The portable `agenty.export/v1` bundle JSON with the graph inline — the same bytes `agenty flows export` writes, so a bundle copied out of a tool result imports unchanged. |
| `workflows_new` | `name`, `markdown` | Lands compiled (or hand-written) workflow markdown in the **user** catalog — `{name, origin, path}`. The last step of the throw-away loop (§3). |
| `nvd_cve_lookup` | `cveId` (required) | One CVE from the NVD vulnerability layer: the local corpus first, a live NVD API 2.0 call on a miss — `{source, cve}` with the trimmed record (id, severity, score, summary, CPE match records). The id must look like `CVE-<year>-<number>`; a malformed id is a tool error, never a request. |
| `nvd_dependency_check` | `artifact`, `version` (both required) | An artifact+version checked against the local corpus — offline: every covering CVE (exact or product-family match, CPE version ranges judged as the record states) plus the corpus's freshness (`{matches, corpus}`). |
| `nvd_corpus_status` | — | The layer's own state: `key_configured`, the corpus size and its watermark, the last refresh's stats and its last error. Read-only — this tool never refreshes. |
<!-- mcp-tool-table:end -->

### What is deliberately NOT a tool in v1

These are decisions, written down so the boundary stays one (plan §3.3/§7):

- **No daemon control, no session spawning** (`--pause`/`--resume`/`--once`):
  an agent must not be able to steer the daemon that manages it. Status is
  read-only; steering stays with the human, the CLI, or the UI's audited
  actions.
- **No board (paca) tools.** Worker sessions already receive the paca MCP
  server through the same injection path, and an operator who wants board
  access registers paca MCP directly — a second board path inside agenty MCP
  would mean a second credential route for no new capability.
- **No skill authoring.** Skills stay read-only in v1; authoring is flows +
  compiled workflows. A skill is prose the operator curates.
- **No HTTP/SSE transport.** stdio only; a network face is a later decision
  with its own auth story.
- **No MCP resources/prompts primitives.** Tools only; the framework's
  prompts stay in the catalog, not the protocol.

## 2. Operator guide

### Registering the server

`agenty mcp --print-config` resolves your agent the same way the observation
surfaces do and prints a ready-to-paste registration snippet — claude-code
(the `claude mcp add` line, the project `.mcp.json`, the user-config
`mcpServers` entry) and opencode (its config file); any other agent degrades
with a readable note that still carries the agent-agnostic facts. Nothing
starts; stdout is the snippet.

```bash
agenty mcp --print-config
```

The manual form, for any MCP client that can spawn a stdio process:

```json
{
  "mcpServers": {
    "agenty": { "command": "agenty", "args": ["mcp"] }
  }
}
```

For Claude Code specifically: `claude mcp add agenty -- agenty mcp`
(current project) or with `--scope user` (every project).

### Example prompts, per tool family

Work in plain language — the agent picks the tool:

- **Observability** — *"is the watcher healthy?"*, *"what sessions are
  running?"*, *"which project is paused and why?"* → `agenty_status`.
- **Catalog reads** — *"what skills exist?"*, *"show me the worker skill"* →
  `skills_list` / `skills_show`. *"what does a spawn of the worker workflow
  actually get sent?"* → `workflows_compose`.
- **Flows** — *"what flows do I have?"* → `flows_list`. *"draft a flow that
  triages maintenance findings — intake, then a fix step, then a verify
  condition — and compile it"* → `flows_save` + `flows_compile` (validator
  findings come back before anything is written). *"land it"* →
  `workflows_new` — it is a catalog workflow from the next spawn on.
- **Portability** — *"export that flow as a bundle I can hand to another
  machine"* → `flows_export`.
- **NVD vulnerability layer** — *"is log4j-core 2.14.1 affected by anything
  in the NVD?"* → `nvd_dependency_check`. *"tell me about CVE-2021-44228"* →
  `nvd_cve_lookup`. *"how fresh is the local CVE corpus, and is the key
  configured?"* → `nvd_corpus_status`.

## 3. Worker guide — the throw-away flow loop

A worker session already has this server (the watcher's spawn path injects
the `agenty` entry; §4 covers the kill switch). The loop it enables: a
repeatable sub-shape noticed mid-task becomes a flow, compiles to a
workflow, and lands in the catalog — so the **next spawn** of the project
composes it like any other entry.

1. **Notice the shape.** A verification sequence, a repo-specific procedure,
   a triage routine you have now run twice.
2. **`flows_save`** a project-scoped flow (the default scope). The graph is
   an `agenty.flow/v1` document — node types `start`, `step`, `condition`,
   `loop`, `end`, edges `{from, to}`. Minimal shape:

   ```json
   {
     "schema": "agenty.flow/v1",
     "name": "triage-maintenance",
     "nodes": [
       {"id": "n1", "type": "start"},
       {"id": "n2", "type": "step"},
       {"id": "n3", "type": "end"}
     ],
     "edges": [{"from": "n1", "to": "n2"}, {"from": "n2", "to": "n3"}]
   }
   ```

   An invalid graph comes back as a tool error carrying the validator's
   findings (code, path, reason) — and nothing is written; fix and retry.
3. **`flows_compile`** renders the saved flow as workflow markdown:
   frontmatter, the blocks in walk order with their bodies, and a
   verdict-protocol section for every condition and loop. It writes nothing —
   you see the compiled prompt before it becomes a catalog entry.
4. **`workflows_new`** lands the markdown in the user catalog. Next spawn
   composes it. (A user entry of the same name is never overwritten — the
   error says delete first or choose another name.)
5. **Delete the throw-away flow when the task ends** (`flows_delete`).
   Throw-away is the normal case: the flow file was scaffolding for one task;
   the compiled workflow is the durable artifact.

**Project-scope storage.** Project-scoped flows live under the
config dir: `~/.config/agenty/projects/<key>/flows/`, where `<key>`
identifies the project's directory (its basename plus a short path hash).
Creating a flow never writes into the checkout — the old `<repo>/.agenty/`
location is gone, so a worker-managed repo stays clean. `AGENTY_FLOWS_DIR`
still overrides the project directory.

## 4. Security posture

- **stdio only** — no network listener, no port, no auth token. The server
  is a child process of the agent that spawned it; nothing is exposed on a
  socket.
- **No shell execution.** Every tool maps to an existing core function
  (state-file readers, catalog engine, builder core, export bundles); no
  tool runs a command, and none can be asked to.
- **No daemon control.** `agenty_status` runs the watcher's read-only pass
  (the same quiet/dry config as `agenty watch --status`); nothing writes
  state beyond the sanctioned state-dir create, and no control verb is
  served.
- **Seeds are protected.** Flows have no shipped seeds (user territory
  only). Catalog seeds stay read-only: `workflows_new` shadows a same-named
  seed by identity without touching it, never overwrites a user entry, and
  undoes its write if the markdown does not parse back.
- **Kill switch.** `AGENTY_MCP=off` disables the injection for worker
  sessions entirely (they get no MCP config from the framework). Your own
  operator registration is yours — removing it is the operator's act.
- **Contained failures.** Tool errors are readable messages
  (`isError: true`), never protocol errors or stack traces; a panicking
  handler is recovered and fails the same way.

## 5. Troubleshooting

- **Handshake fails / no response.** The server's stdout IS the protocol
  channel — nothing but JSON-RPC ever goes there (the command deliberately
  prints no banner). Check the binary is the current build
  (`agenty --version`), and that whatever spawned it is reading stdout as a
  pipe, not a terminal. `agenty mcp --help` is the one human-facing exit —
  if even that misbehaves, the binary is broken.
- **Tools missing from `tools/list`.** Stale binary: the registry is static
  and built at startup. Rebuild/redeploy (`./install.sh` from the repo on
  `main`) and restart the client session.
- **Injection not appearing in a session.** Three facts, in order: the
  session must be agenty-managed (launched through the `agenty` wrapper —
  interactive and watcher-spawned alike, since LOCA-255); `AGENTY_MCP`
  must not be `off` (the kill switch removes all injection); and the entry
  rides the spawn-time lean-merge write path, never overwriting an
  operator-registered entry of the same name. A core entry missing from an
  up-to-date lean file forces a rewrite to refresh it; to genuinely remove
  a core entry, delete the lean file (`~/.config/agenty/mcp-keep.lean.json`)
  — the next spawn rebuilds it from the source alone.
  `agenty mcp --print-config` prints the registration facts for the resolved
  agent.
- **Catalog collisions.** `workflows_new` on an existing user workflow name
  is refused — delete it first (`agenty workflows delete <name>`) or choose
  another name; a same-named shipped seed is shadowed by identity, the seed
  itself stays read-only. `flows_save` refusals carry the validator's
  findings as code+path+reason lines — the graph, not the tool, is what to
  fix.
- **Unknown tool or bad arguments.** A spec-shaped JSON-RPC error for
  malformed requests; a readable tool-result error (`isError: true`) for
  unknown names and unusable arguments — the message names what was
  expected.

## 6. The websearch server — SearXNG-backed research (LOCA-256)

The framework ships a second stdio MCP server alongside `agenty mcp`: one
exposing the host's **SearXNG** metasearch instance as two tools —
`websearch` (ranked title/url/snippet results) and `fetch_url` (readable page
text, HTML stripped). It gives every agenty-managed session web research out
of the box, on the same engine OpenWebUI's web search uses (including
Bulgarian-language coverage), without the public search engines blocking or
rate-limiting automated access from this host.

- **Where it lives:** `mcp-servers/searxng/server.py` in the repo;
  `install.sh` seeds it into the deployed share tree
  (`~/.local/share/agenty/mcp/searxng/server.py`), **seed-only-when-missing**
  — a customized deployed copy is never overwritten (to take a repo update,
  remove the deployed file and re-run `install.sh`). Stdlib-only Python 3, no
  dependencies.
- **How a session gets it:** the mandatory core set (LOCA-255's mechanism)
  injects the `websearch` entry into every agenty-managed session's effective
  config — `command: python3`, `args: [<deployed script>]`. The wrapper
  resolves the script exe-relative (share tree first, then the repo tree in
  dev layouts; `$AGENTY_SEARXNG_MCP` overrides the path). When the script is
  missing the member stays out entirely — never a broken entry, never a
  rewrite-on-every-spawn loop.
- **Backend configuration:** the server reads `SEARXNG_URL` from its
  environment (default `http://127.0.0.1:8081`, the host's SearXNG). The
  injected entry carries no env of its own, so an override flows through from
  the session's environment.
- **Honest degradation:** when the backend is unreachable, `websearch`
  returns a readable error naming SearXNG and the configured URL; `fetch_url`
  names the target. Both come back as a tool-result error (`isError: true`) —
  the session continues, never a spawn failure.
- **Operator registration wins:** an operator-registered `websearch` entry in
  the source config always takes precedence — the injected entry lands only
  when absent (the core set's no-overwrite rule).

## Quick reference

| Fact | Value |
|------|-------|
| Command | `agenty mcp` (register as `command: agenty`, `args: ["mcp"]`) |
| Transport | stdio, line-delimited JSON-RPC 2.0 — no port, no auth |
| Protocol version | `2025-06-18` (negotiated in `initialize`) |
| Methods | `initialize`, `notifications/initialized`, `tools/list`, `tools/call`, `ping` |
| Tools | 16 — §1's table (drift-checked by `tests/smoke.sh`) |
| Kill switch | `AGENTY_MCP=off` (worker injection only) |
| Guide | this file — `docs/MCP-SERVER.md`; design: `docs/PLAN-mcp-server.md` |