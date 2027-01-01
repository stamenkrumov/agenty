<p align="center">
  <img src="assets/agenty-icon.svg" width="96" alt="agenty logo — an amber diamond with a terminal caret">
</p>

# agenty

**Run AI coding sessions against your own LLM engine — and let a watcher daemon
keep the work moving without a human at the keyboard.**

agenty opens tmux-hosted agent sessions (Claude Code, or any registered agent)
against a local OpenAI-compatible engine (vLLM by default), and rotates those
sessions around Paca task boards: a project picks up its next task, works it
through to a strict definition of done, and hands off — task after task, day
after day.

<p align="center">
  <a href="https://github.com/stamenkrumov/agenty/actions/workflows/ci.yml"><img src="https://github.com/stamenkrumov/agenty/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0">
</p>

> **Safety note — run it in a VM or a container if you can.** agenty gives an
> AI agent room to run commands on your machine, so for maximum safety run it
> in a virtual machine or a container. Even without a sandbox, the risk stays
> small with a capable model plus the framework's safety layer (the
> safe-operations skill): it asks before destructive operations outside the
> project workspace and notifies you after sanctioned ones. The sandbox,
> though, is the real protection.

<p align="center">
  <img src="assets/ui-screenshot.png" alt="The agenty web UI, overview screen: engine reachable, two live sessions, the watcher live, and per-project state with the next action the watcher would take">
</p>

## What you get

- **The wrapper (`agenty`)** — run it from any project directory and it picks a
  model the local engine serves, opens (or re-attaches to) one tmux session per
  project, and keeps every session lean enough for a single-box machine: a
  curated tool allowlist instead of the full CLI toolset, an MCP allowlist,
  and context caps derived from the model's real limits.
- **The watcher (`agenty watch`)** — a daemon that rotates those sessions
  around your boards. A session that finishes a task leaves a handoff note
  (`HANDOFF.md`) and the watcher starts a fresh one for the next task; a
  project with no live session and an idle engine gets the next task pulled
  from its active sprint; sessions that died mid-turn are reclaimed. The
  watcher never touches a session a human is attached to.
- **A web UI (`agenty ui`)** — a browser face over the whole experience: what
  is running, what the watcher decided, and steering (pause / resume / rotate /
  stop), with the settings panel folded in under one sign-in. Opt-in.
- **A prompt catalog** — workflows and skills compose every session's prompt;
  a visual builder authoring flow graphs compiles into the same catalog.
- **An MCP server (`agenty mcp`)** — the framework's structured face for
  agents: observability reads, catalog reads, flow authoring.
- **Notifications** — notable events (a task parked Blocked, an exhausted
  queue, a stalled session, the engine down) reach you by browser notification
  or SMTP mail while you are away.

Everything ships as **one static Go binary** built from `go/` — the wrapper CLI
and the watcher in one file. The original bash implementation stays in-repo as
the fallback for machines without a Go toolchain. The runtime needs plain tmux
and systemd user services: no container, no database.

## How the work flows

1. **You prepare the board** — tasks wait in the product Backlog until you
   activate them into a sprint.
2. **The watcher adopts work** — it picks the next task from the newest active
   sprint (in-flight work before fresh, highest priority first), one concrete
   work item at a time.
3. **A session works it** — the session's prompt carries the project's process
   rules (composed from the skills catalog); the project's own values live in
   its `AGENTS.md` (seeded per project from `templates/AGENTS.skeleton.md` —
   board details, commands, conventions, the verification gate, the deploy
   mechanics). The session reproduces the problem, implements with tests,
   verifies, commits on a per-task branch, merges, deploys, and only then marks
   the task Done with a resolution comment.
4. **The session hands off** — it rewrites `HANDOFF.md` (what is in flight, the
   branch, the queue, the environment) and ends its turn; the watcher rotates
   to a fresh session. When the queue is exhausted the session marks itself
   done and the watcher re-checks the board later.

The board is the handover marker: whatever sits In Progress is the in-flight
task and survives session rotation. A task that cannot progress without an
external input is parked in **Blocked** with the question posted once — never
left spinning in In Progress.

## Requirements

- Linux with a systemd **user** manager, `bash`, `tmux`, `git`.
- A coding-agent CLI. Claude Code (`claude`) is the reference; other agents
  (opencode, pi, …) plug in through the agent registry (`agents/`,
  `docs/AGENT-PLUGINS.md`).
- A local OpenAI-compatible engine — vLLM by default
  (`http://localhost:8000`), serving a model with a generous context window.
- A **Paca** board (REST API + MCP server) for the task queues — **required**:
  the board integration is Paca-specific today; a pluggable board adapter is
  roadmap material. Any reachable Paca instance works — self-hosted or
  otherwise.
- A design tool (**doop**) for design work — **optional**. Both integrations
  are declared per machine in the MCP allowlist
  (`config/mcp-keep.template.json`).
- Optionally, a Go toolchain: `install.sh` builds the single binary with one.
  Without it the installer deploys the bash code and says so.

### Operating systems

- **Linux, with a systemd user manager — supported today.** The watcher runs
  as a systemd *user* service and sessions live in tmux; those are design
  assumptions, not accident.
- **Windows and macOS — unsupported and untested.** Nothing in the framework
  targets them, and no port is scheduled: macOS would still need a service
  manager other than systemd (e.g. launchd), and Windows would need tmux and
  systemd replaced outright — both future plans at best. Until then, plan on
  Linux.

## Supported agents

The framework runs any coding-agent CLI declared in the agent registry
(`agents/` — one `meta.json` per adapter: how to launch it, how to observe it,
where its conversation log lives). Three adapters ship today:

| Agent | Status | Engine configuration |
|---|---|---|
| **Claude Code** (`claude-code`) | The reference adapter — the framework's baseline | The engine URL, API key and model arrive in the session's environment (the adapter declares `env-roles`) |
| **OpenCode** (`opencode`) | Verified end to end against the local engine | The engine URL and API key arrive under the standard provider env names; the model rides in a rendered config document (OpenCode takes the model only from its config, never an env var) |
| **Pi** (`pi`) | Verified end to end against the local engine | Pi takes its config only as files, so the framework renders the model, URL and key into provider config files under a framework-owned dir and points Pi at them — zero hand configuration |

The status column comes from the adapter verification reports
(`docs/PLAN-adapter-verification.md`) — the reports, not guesses, are the
source of what each adapter is claimed to do.

Adding an agent the catalog does not have is a **plugin**: one adapter
directory under `~/.config/agenty/agents/<id>/`, merged after the shipped tree.
The contract and the walkthrough live in
[`docs/AGENT-PLUGINS.md`](docs/AGENT-PLUGINS.md); the registry's own guide is
`agents/README.md` and a starter adapter is `agents/_template/`.

### Project instruction files

Every managed project carries one **canonical instruction file**: `AGENTS.md`
at the repository root (the agents.md standard). All supported agent CLIs read
it natively — Claude Code (≥ 2.1), OpenCode and Pi each load `AGENTS.md` with
no configuration — so one file gives every agent the same project rules: board
details, commands, conventions, the verification gate, the deploy mechanics.
New projects are seeded from `templates/AGENTS.skeleton.md`.

A project must NOT keep a parallel `CLAUDE.md` beside it. When both files
exist the agents diverge — Claude Code reads `CLAUDE.md` and drops `AGENTS.md`;
OpenCode and Pi read `AGENTS.md` and drop `CLAUDE.md` — so the two-file shape
hands different agents different instructions for the same project. The single
exception is the agenty repo itself: its tracked `AGENTS.md` is the public
instruction file, while each machine may add a git-ignored private `CLAUDE.md`
overlay carrying machine-specific values — Claude Code sessions read the
overlay in preference, and it is a superset of the public file. Projects
migrating from the old `CLAUDE.md`-only shape rename it
(`git mv CLAUDE.md AGENTS.md`, sweep the internal references) and keep no
`CLAUDE.md` behind.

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
only when missing and never overwritten. (`--link` mode symlinks the live paths
back into the repo for development; it is not the normal mode.)

After installing, four things are yours to fill in:

1. **Secrets** — never shipped, never in git. Copy
   `config/mcp-keep.template.json` to `~/.config/agenty/mcp-keep.json` and
   replace the `<REPLACE_ME:...>` placeholders (Paca API key, design-tool
   token).
2. **Project map** — `~/.config/agenty/paca-projects.json` maps project
   directories to their Paca projects; `watch.conf` lists the scan dirs the
   watcher pulls boards from.
3. **Engines and agents** (optional) — `endpoints.json` registers LLM
   endpoints, `agents.json` registers pluggable agents; both have a setup
   wizard (`agenty setup`) and CLI surfaces. The registry's `instance` key
   picks the **instance source** — a configured endpoint (the default) or the
   agent's own subscription (the cloud instance, opt-in); the guide's
   instance-source section explains the modes (`docs/LLM-ENDPOINTS.md`).
4. **NVD API key** (optional) — the maintenance watcher's vulnerability layer
   and the MCP NVD tools stay inert without a personal NVD API key. An
   interactive install offers to store it (`~/.config/agenty/nvd.env`,
   mode 600, seeded once); otherwise request the free instant key at
   https://nvd.nist.gov/developers/request-an-api-key and store it there.
   `agenty audit` reports the machine while it is missing.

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
                       # + git log + the bootstrap baseline state (stack,
                       # verdict, open gaps), what worker sessions read before
                       # adopting

agenty bootstrap [dir] # analyze a project's quality baseline: detect its
                       # stack from the manifests, check the stack's baseline
                       # prerequisites, report the gaps and the honest verdict
                       # (gate-less projects get an honest verdict, never an
                       # invented gate); open gaps are also recorded as audit
                       # findings (area: bootstrap); --json for the machine
                       # face

agenty bootstrap scan  # analyze every project in the board map on a cadence
                       # and file each missing prerequisite as a
                       # maintenance-sprint setup task (policy text from the
                       # stack's baseline profile, detection evidence, a
                       # verification command; open tasks dedupe by
                       # fingerprint, closed ones re-file); every pass also
                       # records the open gaps as audit findings (area:
                       # bootstrap), linked to the filed setup tasks; --timer
                       # is the idle-gated unit entry (agenty-bootstrap.timer,
                       # daily 05:00)
agenty bootstrap --status
                      # the decision table from the recorded state: every
                      # analyzed project with its stack, verdict, gap and
                      # filed-task counts, and when it was last analyzed

agenty notify tail     # the recent event stream — what the framework noticed

agenty audit           # the self-audit: findings about the framework's own
                       # setup. On a terminal it is the interactive face: the
                       # PENDING findings only, numbered — pick one (or f),
                       # review it, Enter applies its stored patch (git only,
                       # no model); h opens the applied/dismissed history;
                       # q/Esc navigates back. Piped: the full plain list.
                       # `audit apply <id>` / `audit dismiss <id>` remain the
                       # non-interactive paths; the same findings have a
                       # screen face: the Audit screen in the web UI and the
                       # settings panel (docs/WEB-UI.md). Every run also
                       # refreshes the deterministic misconfiguration checks
                       # — a machine with no NVD API key carries that finding
                       # until the key is stored or the finding dismissed
agenty audit scan      # run one audit pass now: deterministic evidence
                       # collectors, then a one-shot agent run on the
                       # resolved endpoint — every patch it returns is
                       # re-verified with git apply --check before it is
                       # stored; writes scans/<scan_id>.json
agenty audit scan --timer
                      # the scheduled pass (agenty-audit.timer, daily 04:00
                      # by default): the same pass behind the busy gate and
                      # its bounded retry window; a busy box that exhausts
                      # the window skips the cycle honestly (exit 0)
agenty audit --status # the scheduler's status: cadence + next fire, the
                       # timer's state, idle-gate knobs, last pass
agenty audit --json    # machine-readable on any of the above

agenty setup           # configuration wizard (endpoints, agents, board map)
agenty tools           # pluggable-tools registry; `tools refresh` rebuilds the catalog
agenty agents          # agent adapter registry
agenty endpoints       # LLM endpoint registry + instance source
agenty watchers        # custom watcher definitions (watchers.d/)

agenty workers list    # worker types: the kinds of worker session and the
                       # workflows each links — what a spawn resolves through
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

The screenshot at the top of this page is this face: the overview screen, with
the engine, the live sessions and the watcher's view of each project. A browser
face over the whole experience — what is running, what the watcher decided, and
steering (pause / resume / rotate / stop), with the settings panel's screens
folded in under one sign-in. **Off by default.** Sign-in is the machine's OS
account through PAM; every steering action is audit-logged. The default bind is
a network bind, so enabling the service is a deliberate opt-in; the bind policy
is warn and allow — a non-loopback bind starts with a loud warning, and
`agenty ui --local` / `--network <addr>` narrow the scope for a run.
`agenty ui -d` (`--detach`) runs it as a background session that survives a
dropped ssh connection; `agenty ui stop` stops it, or reports that none is
running. A deploy refreshes a live background session — `install.sh` stops it
and relaunches it on the new binary; with no session running the step is a
clean no-op, and an installed `agenty-ui.service` is restarted in the same step
when it is running.

```bash
AGENTY_ENABLE_UI=1 ./install.sh   # seeds + enables agenty-ui.service
systemctl --user start agenty-ui
```

**Read `docs/WEB-UI.md` before exposing the port** — TLS setup, the firewall
expectation, and what cleartext on the network exposes in plain terms. The
settings panel (`agenty panel`, `AGENTY_ENABLE_PANEL=1`) is the same idea for
localhost-only configuration.

### Notifications — the machine speaks up

Notable events — a task parked in **Blocked**, an exhausted queue, a stalled
session, the engine going down, a failed deploy — are appended to one stream
(`~/.local/state/agenty/events.log`, one JSON line each) and can reach you two
ways while you are away from the keyboard: an in-tab browser notification
(opt-in with one press, while a UI tab is open) or styled SMTP mail — a
designed HTML render with the plain-text body as its fallback. Both channels
deliver the events your filter list names, configured together on the
Notifications settings screen; every event is audited there, so nothing depends
on a channel being on. The screen is documented in `docs/WEB-UI.md`.

### The agenty MCP server (`agenty mcp`) — agents, structured

The framework's structured face for AI agents: a stdio MCP server (no port, no
auth) serving thirteen tools over the watcher's state, the skill/workflow
catalog and the flow builder — observability reads (*"is the watcher healthy?"*),
catalog reads, and flow authoring (draft → compile → land a workflow). Worker
sessions get it injected automatically at spawn; register it once with
`agenty mcp --print-config`. Full guide: `docs/MCP-SERVER.md`.

## Prompts: workflows, skills and flows

Every session's prompt is composed from a **catalog** — the process rules ship
as catalog entries, and a project's own values live in its instruction file
(`AGENTS.md`; see *Project instruction files*). Browse and edit the catalog
with `agenty workflows` and `agenty skills`; writes land in your user catalog
(`~/.config/agenty/{workflows,skills}/`) and never overwrite a shipped seed.

- **Workflows and skills** — a workflow defines what a session does; a skill
  is a reusable process rule attached to workflows. `agenty workflows compose
  worker` shows the exact text a spawned session receives.
- **Worker types** — a named kind of worker session, linked to the workflows it
  composes (`agenty workers list` / `show`). Adding a kind of worker or
  rebinding a workflow is a catalog entry (`~/.config/agenty/workers/`), never
  a code edit. A worker type defines *what behavior* a session follows; the
  selected agent defines *which CLI runs it* — the same worker type runs
  unchanged on claude-code, opencode and pi.
- **Declared tools** — entries declare the tools they need with a `tools:`
  frontmatter key; `agenty skills validate` refuses unknown references, and a
  resolved declaration's MCP server is merged into the session's allowlist
  before the session spawns — a strict session never lacks a tool the prompt
  declares.
- **Visual flow builder** — `agenty flows` (list / show / new / delete /
  compile) manages flow graphs (start / step / condition / loop / end blocks
  with free-text criteria) in project and global scopes. **Compile** turns a
  validated graph into a normal catalog workflow with a deterministic verdict
  protocol, so the compose and spawn paths consume it unchanged. The
  standalone builder face (`agenty builder`, localhost:8422) adds a command
  bar, block palette, canvas and compile preview; the web UI's **Builder**
  screen embeds the same editor behind its sign-in.
- **Export & share** — every catalog entry (flow, workflow or skill) exports to
  one portable JSON bundle (`agenty.export/v1`, whole content inline) and
  imports back with validation; an existing name imports as
  `<name> (imported)` and never overwrites. One file ships an entry between
  machines and projects.

**Naming note:** these are **agenty skills** — the framework's own
prompt-composition units — and are unrelated to the agent CLIs' native "skills"
concept (Claude Code skills): the two are explicitly not mappable onto each
other.

## Repository layout

```
go/                        the single Go binary: wrapper CLI + watcher
                           (built by install.sh; the bash code is the fallback)
bin/agenty                 bash wrapper (no-toolchain fallback)
bin/mcp-doctor             MCP child-process doctor (dead-vs-transient diagnosis)
.github/workflows/ci.yml   CI — the suite the badge above reports
watchers/
  task-rotation/watch.sh   the rotation daemon's bash implementation (the
                           fallback; Go-mode deploys use the binary)
  maintenance/             dependency-maintenance watcher (hourly timer)
  README.md                runtime conventions every watcher inherits
adapters/                  tool registry — one dir per tool id: meta.json
                           (id/category/mcp-server/required) + rules.md
                           (the prompt-rendered tool prose)
agents/                    agent adapter registry (pluggable agents)
templates/
  prompt-continue.md       historical worker prompts, kept as frozen reference
  prompt-pull.md           (spawns compose from the catalog seeds below)
  workflows/               shipped workflow catalog seeds (install deploys
  skills/                  them to the share tree; the user catalog lives
                           in ~/.config/agenty and is never overwritten)
  workers/                 shipped worker-type seeds — the registry the spawn
                           machinery resolves each spawn's workflow through
  AGENTS.skeleton.md       the shared template for the project-specific half
                           of every managed project's AGENTS.md (process rules
                           live in the skills catalog)
  watch.conf.example       default WATCH_* knobs
assets/                    the public face's own files: the logo tile
                           (agenty-icon.svg), the web-UI screenshot and the
                           social preview for the repo page
config/
  paca-projects.json       project directory → Paca project mapping
  tools.json               pluggable-tools config (seeded, never overwritten)
  agents.json              agent registry config
  endpoints.json           LLM endpoint registry
  tool-catalog.json        curated BROWSING catalog of MCP tools
                           (never feeds tool resolution)
  mcp-keep.template.json   MCP allowlist template — placeholders only; the
                           real file with API keys stays out of git
  audit.template.conf      audit scheduler knobs (seeded to the live conf,
                           never overwritten)
  bootstrap.template.conf  bootstrap scan knobs (same seed-and-keep rule)
systemd/                   user units: agenty-watch, maintenance + custom
                           timers, audit (daily 04:00) and bootstrap (daily
                           05:00) schedulers, panel and ui (both opt-in)
tests/smoke.sh             the verification gate — hermetic suite the
                           pre-commit hook runs on every commit
docs/
  DESIGN.md                watcher runtime design (authoritative)
  WEB-UI.md                web-UI access guide — TLS, firewall, opt-ins
  AGENT-PLUGINS.md        pluggable-agent adapters
  LLM-ENDPOINTS.md        endpoint registry + instance source
  TOOL-CATALOG.md          the catalog: browse, refresh, curation
  ROADMAP.md              next features and design sketches
AGENTS.md                  the public instructions file — the rules agents and
                           contributors follow in this repository
VERSION / CHANGELOG.md     framework version — single source of truth
LICENSE / CONTRIBUTING.md / CODE_OF_CONDUCT.md / SECURITY.md
                           open-source essentials — the grant, the
                           contributor guide, the conduct, the private
                           disclosure path
install.sh / uninstall.sh
```

A machine's private values (board ids, remote URLs, machine specifics) live in
a local `CLAUDE.md` on that machine and in `~/.config/agenty/` — they are
deliberately not part of the public tree.

## Where things live at runtime

| Thing | Location |
|---|---|
| The command (wrapper + watcher in one binary) | `~/.local/bin/agenty` |
| Watcher design doc, adapters, agents, tool catalog, workflow + skill catalog seeds | `~/.local/share/agenty/` |
| Machine config (knobs, board map, registries, MCP allowlist, workflow + skill user catalog) | `~/.config/agenty/` |
| Watcher state + log | `~/.local/state/agenty/` |
| Per-project context digests (board + git + bootstrap-state summaries, `agenty context`) | `~/.local/state/agenty/context/` |
| Per-project markers (`HANDOFF.md`, `.agenty-done`, session marker) | inside each project repo, git-ignored there |

`install.sh` **seeds config only when the file is missing** — a live config is
never overwritten. Secret-bearing files (`mcp-keep*.json`) are never installed
from the repo; fill in the template by hand on a fresh box.

## Extending it

The framework is deliberately modular — one directory per watcher, one file per
template:

1. **New watcher** → `watchers/<name>/` with its entry script and a README,
   wired into `install.sh` and given a systemd unit or timer. See
   `watchers/README.md` for the conventions every watcher inherits. Custom
   definitions can also ride `~/.config/agenty/watchers.d/` (user-created; the
   framework ships none).
2. **New worker behavior** → templates in `templates/`; the watcher seeds them
   into `~/.config/agenty/`. A new *kind* of worker session is data too: a
   worker-type entry (`templates/workers/` ships the seed; user entries live in
   `~/.config/agenty/workers/`) linking its workflows — the spawn machinery
   resolves through the registry, never a code edit.
3. **New tool or agent** → an entry in `adapters/` or `agents/` plus its
   registry config (`tools.json` / `agents.json`); the agent-adapter guide is
   [`docs/AGENT-PLUGINS.md`](docs/AGENT-PLUGINS.md).
4. **Wrapper knobs** → `AGENTY_*` env vars; document new ones in the command
   header.

See [CONTRIBUTING.md](CONTRIBUTING.md) and [`AGENTS.md`](AGENTS.md) for the
rules a change follows — the verification gate, the branch flow and the
end-of-change deploy.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for the development environment, the
verification gate (`tests/smoke.sh`) and the branch flow. Participation is
governed by the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Found a vulnerability? Report it privately per [SECURITY.md](SECURITY.md) —
never through a public issue.

## License

Licensed under the Apache License, Version 2.0 — see [LICENSE](LICENSE) for
the full text.