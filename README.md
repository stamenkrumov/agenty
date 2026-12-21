# agenty

A framework for running AI coding-agent sessions (Claude Code, or any
registered agent) against a **local LLM engine** (vLLM), and for keeping the
work moving **without a human at the keyboard**: a watcher daemon rotates
those sessions around Paca task boards, so a project picks up its next task,
works it to a strict Done gate, and hands off — task after task, day after
day.

Two pieces, one command:

- **The wrapper (`agenty`)** — run it from any project directory and it picks
  a model the local engine serves, opens (or re-attaches to) one tmux session
  per project, and keeps every session lean enough for a single-box machine:
  a measured tool allowlist instead of the full CLI toolset, an MCP
  allowlist, and context caps derived from the model's real limits.
- **The watcher (`agenty watch`)** — a daemon that rotates those sessions
  around the boards. A session that finishes a task leaves a handoff note
  (`HANDOFF.md`) and the watcher starts a fresh one for the next task; a
  project with no live session and an idle engine gets the next task pulled
  from its active sprint; sessions that died mid-turn are reclaimed. The
  watcher never touches a session a human is attached to.

Since the Go cutover the machine runs **one static Go binary** built from
`go/` — the wrapper CLI and the watcher in one file — with the original bash
code kept in-repo as the oracle and the no-toolchain fallback. Everything is
plain bash + tmux + systemd user services: no container, no database.

## Requirements

- Linux with a systemd **user** manager, `bash`, `tmux`, `git`.
- A coding-agent CLI. Claude Code (`claude`) is the reference; other agents
  (opencode, pi, …) plug in through the agent registry (`agents/`,
  `docs/AGENT-PLUGINS.md`).
- A local OpenAI-compatible engine — vLLM by default
  (`http://localhost:8000`), serving a model with a generous context window.
- A **Paca** board (REST API + MCP server) for the task queues — **required**:
  the board integration is Paca-specific today (the paca adapter is
  `required: true`; a pluggable board adapter is roadmap material). Any
  reachable Paca instance works — self-hosted or otherwise.
- A design tool (**doop**) for design work — **optional**. Both are declared
  per machine in the MCP allowlist (`config/mcp-keep.template.json`).
- Optionally, a Go toolchain: `install.sh` builds the single binary with one.
  Without it the installer deploys the bash code and says so.

## Install

```bash
./install.sh --dry-run     # preview the plan, change nothing
./install.sh                # deploy (copy mode; anything replaced is backed up)
./install.sh --wizard      # deploy, then run the interactive setup wizard
```

**Copy mode is the deployment**: the repo is the source of truth, and the
installer copies the runnable pieces into the standard XDG locations
(`~/.local/bin`, `~/.local/share/agenty`, `~/.config/agenty`,
`~/.config/systemd/user`). Re-running is idempotent — live config is seeded
only when missing and never overwritten. (`--link` mode symlinks the live
paths back into the repo for development; it is not the normal mode.)

After installing, three things are yours to fill in:

1. **Secrets** — never shipped, never in git. Copy
   `config/mcp-keep.template.json` to `~/.config/agenty/mcp-keep.json` and
   replace the `<REPLACE_ME:...>` placeholders (Paca API key, design-tool
   token). The smoke suite scans every commit for credential-shaped strings.
2. **Project map** — `~/.config/agenty/paca-projects.json` maps project
   directories to their Paca projects; `watch.conf` lists the scan dirs the
   watcher pulls boards from.
3. **Engines and agents** (optional) — `endpoints.json` registers LLM
   endpoints, `agents.json` registers pluggable agents; both have a setup
   wizard (`agenty setup`) and CLI surfaces. The registry's `instance` key
   picks the **instance source** — a configured endpoint (the default) or
   the agent's own subscription (the cloud instance, opt-in); the guide's
   instance-source section explains the modes and the honesty rules
   (`docs/LLM-ENDPOINTS.md`).

The watcher runs as a systemd user service:

```bash
systemctl --user status agenty-watch
```

Two more timers ship with it, both installed but distinct from the watcher
itself: an **hourly dependency-maintenance** pass that updates the developed
projects' technology stacks — gradle/npm dependencies and the like, on a
regular cadence, in a dedicated sprint (`watchers/maintenance/`) — and a
**custom-watchers** tick (`agenty watchers`).

## Using it

```bash
cd ~/work/any-project
agenty                 # attach to (or start) this project's session
agenty --list          # list live sessions; pick one to resume
agenty --list-models   # what the engine serves

agenty watch --status  # read-only decision table: what the watcher is doing
agenty watch --once    # one evaluation pass, then exit
agenty watch --pause / --resume   # hold or release the watcher

agenty context [dir]   # the project's context digest — recent board history
                       # + git log, what worker sessions read before adopting
                       # (design: docs/DESIGN.md §21)

agenty notify tail     # the recent event stream — what the framework noticed

agenty setup           # configuration wizard (endpoints, agents, board map)
agenty tools           # pluggable-tools registry; `tools refresh` rebuilds the catalog
agenty agents          # agent adapter registry
agenty endpoints       # LLM endpoint registry + instance source
agenty watchers        # custom watcher definitions (watchers.d/)

agenty workflows list   # the prompt catalog: workflows and their attached skills
agenty workflows compose worker   # what a spawn would actually send
agenty skills list      # the skill catalog
agenty skills validate  # consistency check — missing refs, cycles
agenty flows list       # the visual-builder flows: project + global scopes
agenty flows compile review-then-fix   # validate a flow graph, write the
                                       # compiled workflow, print it
agenty flows export review-then-fix --out review.json
                                       # the flow as a portable bundle
                                       # (agenty.export/v1; same for
                                       # workflows and skills)
agenty builder          # the standalone workflow builder (localhost:8422)
agenty mcp              # the MCP server for agents — register it with your
                        # own agent; guide: docs/MCP-SERVER.md
```

Everything the wrapper does not recognize is forwarded verbatim to the
underlying agent CLI, so you keep the native experience.

### Web UI (`agenty ui`) — opt-in

A browser face over the whole experience: what is running, what the watcher
decided, and steering (pause / resume / rotate / stop), with the settings
panel's screens folded in under one sign-in. **Off by default.** Sign-in is
the machine's OS account through PAM; every steering action is audit-logged.
The default bind is a network bind, so enabling the service is a deliberate
opt-in; the bind policy is warn and allow (LOCA-96) — a non-loopback bind
starts with a loud warning, and `agenty ui --local` / `--network <addr>`
narrow the scope for a run. `agenty ui -d` (`--detach`) runs it as a
background session that survives a dropped ssh connection; `agenty ui
stop` stops it, or reports that none is running.

```bash
AGENTY_ENABLE_UI=1 ./install.sh   # seeds + enables agenty-ui.service
systemctl --user start agenty-ui
```

**Read `docs/WEB-UI.md` before exposing the port** — TLS setup, the firewall
expectation, and what cleartext on the network exposes in plain terms. The
settings panel (`agenty panel`, `AGENTY_ENABLE_PANEL=1`) is the same idea for
localhost-only configuration.

### Notifications — the machine speaks up

Notable events — a task parked in **Blocked**, an exhausted queue, a
stalled session, the engine going down, a failed deploy — are appended to
one stream (`~/.local/state/agenty/events.log`, one JSON line each) and
can reach you two ways while you are away from the keyboard: an in-tab
browser notification (opt-in with one press, while a UI tab is open) or
SMTP mail. Both channels deliver the events your filter list names,
configured together on the Notifications settings screen; every event is
audited there, so nothing depends on a channel being on. Design:
`docs/DESIGN.md` §18; the screen: `docs/WEB-UI.md`.

### The agenty MCP server (`agenty mcp`) — agents, structured

The framework's structured face for AI agents: a stdio MCP server (no port,
no auth) serving thirteen tools over the watcher's state, the skill/workflow
catalog and the flow builder — observability reads (*"is the watcher
healthy?"*), catalog reads, and flow authoring (draft → compile → land a
workflow: the worker's throw-away loop). Worker sessions get it injected
automatically at spawn; operators register it once with
`agenty mcp --print-config`. Full guide: `docs/MCP-SERVER.md` — its tool
table is drift-checked against the served registry on every commit.

## How the work flows

1. **You prepare the board** — tasks live in the product Backlog until they
   are activated into a sprint; activating work is the operator's step.
2. **The watcher adopts work** — newest active sprint first, In Progress
   before Todo, highest importance first; one concrete work item at a time
   (Epics are containers, never work).
3. **A session works it** — the common process rules (board workflow,
   per-task loop, handoff, branch mechanics, verification discipline) arrive
   with the session's prompt, composed from the agenty skills catalog
   (LOCA-152); the project's own values live in its `CLAUDE.md` (seeded per
   project from `templates/CLAUDE.skeleton.md` — board pins, commands,
   conventions, gate, deploy mechanics). The session reproduces, TDDs,
   verifies, commits on a per-task branch, merges, deploys, and only then
   marks the task Done with a resolution comment.
4. **The session hands off** — it rewrites `HANDOFF.md` (what is in flight,
   the branch, the queue, the environment) and ends its turn; the watcher
   rotates to a fresh session. When the queue is exhausted the session marks
   itself done (`.agenty-done`) and the watcher re-checks the board later.

The board is the handover marker: whatever sits In Progress is the in-flight
task and survives session rotation. A task that cannot progress without an
external input is parked in **Blocked** with the question posted once — never
left spinning in In Progress.

**Where the prompt comes from** (LOCA-152): the watcher composes a session's
prompt from the skills catalog at spawn time — the `worker` and
`worker-resume` workflows are the pull and resume prompts. Composed text is
written to the prompt file the spawn machinery already consumes, so the
transport is untouched; the fallback chain is explicit — compose → the legacy
prompt file (`~/.config/agenty/prompt-*.md`) → the builtin — and any fallback
lands one warning line in the watch log. An empty prompt never reaches a
session. Custom watchers can reference the catalog with `PROMPT=
workflow:<name>` in their `.conf` alongside plain `PROMPT=<path>`; a failed
compose there refuses the spawn (logged, retried) rather than sending
nothing. Editing a workflow file changes the next spawn — no restart needed.
Entries declare the tools they need with a `tools:` frontmatter key (a
category or an adapter id, LOCA-166): `show` renders each declaration with
its resolution status and `validate` refuses unknown references. Compose
then injects a strict tool pointer for each declared category that resolves
— one line naming category → resolved tool → MCP server, anchored to the
declaring entry, each category at most once per composed text (LOCA-167):
the agent receives the pointer instead of interpreting the prose. A section
that already carries the category's `{{TOOLS.<category>}}` placeholder
keeps its rendered prose and gets no pointer; an unresolved optional
category is omitted silently, and an unavailable required category warns
without ever failing the compose.
Declared tools also align the MCP allowlist at spawn (LOCA-168): a declared
tool's MCP server missing from the effective config is merged in from the
agent's MCP-server registration file before the lean write, so the derived
lean config carries it — the strict session never lacks a tool the prompt
declares; a declared server registered nowhere warns one line and the
session still spawns. `agenty tools check` annotates each resolved tool
with the workflows / skills that declare it.
Both catalogs are browsable and curatable from the terminal (LOCA-153):
`agenty workflows` (list / show / compose / new / delete / attach / detach /
export / import) and `agenty skills` (list / show / new / delete / validate /
export / import). Writes always land in the user catalog
(`~/.config/agenty/{workflows,skills}/`) — attach and detach are
copy-on-write, so a shipped seed is never edited in place.
The same catalogs are curatable in the browser (LOCA-154): the **Workflows**
and **Skills** screens join the Configure group of the web UI (doop frames
47/48), with a compose preview showing the exact text a spawned session
receives — see `docs/WEB-UI.md`.

The visual workflow builder (story LOCA-177) sits on the same catalogs:
`agenty flows` (list / show / new / delete / compile) manages flow graphs —
start / step / condition / loop / end blocks with free-text criteria — in two
scopes (`~/.config/agenty/projects/<key>/flows/` and `~/.config/agenty/flows/`). **Compile**
turns a validated graph into a normal catalog workflow: the ordered step
bodies plus a verdict protocol that makes conditions and loops deterministic
(one strict-JSON verdict line per evaluation, a declared failure target, and
a hard iteration cap for loops). The compiled file is a plain workflow, so
`agenty workflows compose` and the watcher's spawn path consume it unchanged.
The standalone builder face has landed (LOCA-180): `agenty builder` opens the
builder-only screen on localhost:8422 — command bar with the server state,
block palette, the open flow's canvas and a compile preview — over a thin JSON
API on the same core (list / new / save / validate / compile / delete). It is
localhost-first (a network bind is an explicit `--bind` opt-in), opens the
browser unless `--no-browser`, and `-d` / `agenty builder stop` give it the
web UI's background-session mechanics. The interactive canvas editor landed
in LOCA-181 (drag, connect, inspect, save on the standalone screen), and
LOCA-182 brought the Builder into the web UI: a **Builder** screen in the
Configure group lists the flows over both scopes (filter, open / export /
delete, new) and embeds the same editor behind the web UI's sign-in — see
`docs/WEB-UI.md`. **Export & share** landed in LOCA-183: every catalog entry
— a flow, a workflow or a skill — exports to one portable JSON bundle
(`agenty.export/v1`, the whole content inline: the flow graph or the entry's
markdown) and imports back with validation; an existing name imports as
`<name> (imported)` and never overwrites, and a shipped seed exports as
itself, untouched. One file ships an entry between machines and projects.
LOCA-186 brought the web UI's Builder in line: the list row's and the
editor's export buttons download the same `agenty.export/v1` bundle, so a
flow exported from the browser imports with `agenty flows import`.

**Naming note:** these are **agenty skills** — the framework's own
prompt-composition units — and are unrelated to the agent CLIs' native
"skills" concept (Claude Code skills): agent-native skills are a different
thing, and mapping one onto the other is explicitly out of scope.

## Repository layout

```
go/                        the single Go binary: wrapper CLI + watcher
                           (built by install.sh; bash code is the fallback)
bin/agenty                 bash wrapper (oracle + no-toolchain fallback)
bin/mcp-doctor            MCP child-process doctor (dead-vs-transient diagnosis)
watchers/
  task-rotation/watch.sh   the rotation daemon's bash oracle (retired in
                           Go-mode deploys; deployed as the fallback)
  maintenance/             dependency-maintenance watcher (hourly timer)
  README.md                runtime conventions every watcher inherits
adapters/                  tool registry — one dir per tool id: meta.json
                           (id/category/mcp-server/required) + rules.md
                           (the prompt-rendered tool prose)
agents/                    agent adapter registry (pluggable agents)
templates/
  prompt-continue.md       frozen lineage anchors — the historical worker
  prompt-pull.md           prompts; retired from the config in LOCA-158
                           (spawns compose from the catalog seeds below)
  workflows/               shipped workflow catalog seeds (install deploys
  skills/                  them to the share tree; the user catalog lives
                           in ~/.config/agenty and is never overwritten)
  CLAUDE.skeleton.md       the shared template for the project-specific
                           half of every managed project's CLAUDE.md
                           (process rules live in the skills catalog)
  watch.conf.example        default WATCH_* knobs
config/
  paca-projects.json       project directory → Paca project mapping
  tools.json                pluggable-tools config (seeded, never overwritten)
  agents.json               agent registry config
  endpoints.json            LLM endpoint registry
  tool-catalog.json         curated BROWSING catalog of MCP tools
                           (never feeds tool resolution)
  mcp-keep.template.json    MCP allowlist template — placeholders only; the
                           real file with API keys stays out of git
systemd/                   user units: agenty-watch, maintenance + custom
                           timers, panel and ui (both opt-in)
tests/smoke.sh             the verification gate — hermetic suite the
                           pre-commit hook runs on every commit
docs/
  DESIGN.md                watcher runtime design (authoritative)
  WEB-UI.md                web-UI access guide — TLS, firewall, opt-ins
  AGENT-PLUGINS.md        pluggable-agent adapters
  LLM-ENDPOINTS.md        endpoint registry + instance source
  TOOL-CATALOG.md         the catalog: browse, refresh, curation
  ROADMAP.md              next features and design sketches
CLAUDE.md                  the engineering rules for agent sessions
VERSION / CHANGELOG.md     framework version — single source of truth
LICENSE / CONTRIBUTING.md / CODE_OF_CONDUCT.md / SECURITY.md
                           open-source essentials — the grant, the
                           contributor guide, the conduct, the private
                           disclosure path
install.sh / uninstall.sh
```

## Where things live at runtime

| Thing | Location |
|---|---|
| The command (wrapper + watcher in one binary) | `~/.local/bin/agenty` |
| Watcher design doc, adapters, agents, tool catalog, workflow + skill catalog seeds | `~/.local/share/agenty/` |
| Machine config (knobs, board map, registries, MCP allowlist, workflow + skill user catalog) | `~/.config/agenty/` |
| Watcher state + log | `~/.local/state/agenty/` |
| Per-project context digests (board + git history summaries, `agenty context`) | `~/.local/state/agenty/context/` |
| Per-project markers (`HANDOFF.md`, `.agenty-done`, session marker) | inside each project repo, git-ignored there |

`install.sh` **seeds config only when the file is missing** — a live config is
never overwritten. Secret-bearing files (`mcp-keep*.json`) are never installed
from the repo; fill in the template by hand on a fresh box.

## Extending it

The framework is deliberately modular — one directory per watcher, one file
per template:

1. **New watcher** → `watchers/<name>/` with its entry script and a README,
   wired into `install.sh` and given a systemd unit or timer. See
   `watchers/README.md` for the conventions every watcher inherits. Custom
   definitions can also ride `~/.config/agenty/watchers.d/` (user-created;
   the framework ships none).
2. **New worker behavior** → templates in `templates/`; the watcher seeds
   them into `~/.config/agenty/`.
3. **New tool or agent** → an entry in `adapters/` or `agents/` plus its
   registry config (`tools.json` / `agents.json`).
4. **Wrapper knobs** → `AGENTY_*` env vars; document new ones in the command
   header.

Whatever you add, the rules in `CLAUDE.md` apply: TDD (new behavior lands
with a new check in `tests/smoke.sh`), the suite green at the task-end gate,
the per-task branch flow, and the deploy step at the end — so the machine
always runs the latest merged version.

## Ground rules

- **Project documentation must reflect the current project state.** README,
  design docs and guides describe what the system does today; a task that
  changes behavior updates the affected docs in the same task. The framework
  states this in every worker prompt — it is general behavior for all
  agenty-managed projects.
- Never commit secrets. Credentials live in `~/.config/agenty/` only — the
  smoke suite scans every tracked file for credential-shaped strings on each
  commit.
- Every commit runs the verification gate (`.githooks/pre-commit` →
  `tests/smoke.sh`); never bypass with `--no-verify`.
- The machine runs deployed copies: after merging, deploy with
  `./install.sh` + `systemctl --user restart agenty-watch`, then verify with
  `agenty watch --status` (see CLAUDE.md → Deploy).
- The watcher never does board work itself and never rotates a session a
  human is attached to (full rules in `docs/DESIGN.md`).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for the development environment, the
verification gate (`tests/smoke.sh`) and the branch flow. Participation is
governed by the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Found a vulnerability? Report it privately per [SECURITY.md](SECURITY.md) —
never through a public issue.

## License

Licensed under the Apache License, Version 2.0 — see [LICENSE](LICENSE) for
the full text. The license choice is the operator's (recorded in the
open-source release plan, `docs/PLAN-open-source-release.md`).