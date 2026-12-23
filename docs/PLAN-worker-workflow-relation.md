# Plan — the worker-type ↔ workflow relation (LOCA-208)

- **Story:** LOCA-208 "Imolement relation between a defined worker and a workflow"
  (sprint: Open-Source Release)
- **Date:** 2026-12-22
- **Status:** plan committed on `feature/loca-208-worker-workflow-relation`

## Problem

The framework spawns **worker sessions** — tmux-hosted agent runs that pick up
board work and carry it to the Done gate. Every spawned worker is given a
**workflow** (a catalog entry under `templates/workflows/`) whose composition is
the prompt that defines the session's behavior. But the relation between *the
kind of worker being spawned* and *the workflow that defines it* is implicit and
scattered — never a first-class concept:

1. **The rotation watcher hardcodes its two workflows.** A pull spawn composes
   `worker` and a resume spawn composes `worker-resume` — but only because
   `go/cmd/agenty/catalog_prompt.go` pins `workflowPromptPull = "worker"` and
   `workflowPromptResume = "worker-resume"`, which `main.go` and `ui_steer.go`
   feed to `resolveCatalogPromptFile`. Nothing records *why* those two workflows
   belong to the rotation worker; the binding is a compile-time constant. Adding
   a spawn mode or swapping a workflow means editing Go.
2. **Custom watchers reference workflows through a separate mechanism.** A
   user-defined watcher (`~/.config/agenty/watchers.d/<name>.conf`) carries
   `PROMPT=`, either an absolute prompt-file path or `workflow:<name>` (a catalog
   reference resolved in `watchers.go`). That is already data-driven — but it is
   a *different* resolution path from the rotation watcher's, and nothing ties a
   custom watcher to a "worker type".
3. **Two catalog workflows are wired to nothing.** `maintenance` ("extension
   point for maintenance-lane work", empty body) and `single` ("interactive
   single session", empty body on purpose) ship in the catalog, but no spawn path
   composes them. They are workflows without a worker.

So the framework has workflows (behavior definitions) and agent adapters (the
`claude-code` / `opencode` / `pi` plugins that run the CLI), but no explicit
notion of **the kind of worker** that owns a set of workflows. The operator's
ask: make that relation explicit — a **worker type** for each defined kind of
work, each owning one or more linked workflows that fully define its behavior,
with every affected component migrated to the design out of the box and existing
behavior preserved 100%.

## Concept

Introduce a **worker type** as a first-class, data-driven concept:

> A **worker type** is a named kind of worker session. It declares one or more
> **linked catalog workflows** that fully define its behavior — keyed by spawn
> mode where the worker has more than one (pull vs. resume), a single default
> otherwise. The spawn machinery resolves a worker's workflow through its worker
> type instead of a hardcoded constant.

Properties:

- **Behavior-preserving by construction.** The shipped worker types reproduce
  today's resolutions byte-for-byte. The rotation worker's type (`task-rotation`)
  links `pull → worker` and `resume → worker-resume` — exactly the two constants
  this refactor removes from `catalog_prompt.go`. The composed prompt of every
  spawn is unchanged; both Go parity harnesses stay green.
- **Agent-orthogonal.** A worker type defines *what behavior* a session follows,
  not *which CLI runs it*. The agent adapter (`agents/<id>/meta.json`, selected
  through `agents.json`) stays the orthogonal "how to run" layer: any worker type
  runs on the selected agent. (A future per-type default-agent hint is possible
  but out of scope here — adding one would change resolution and break the 100%
  preservation rule.)
- **Catalog-shaped lookup.** Worker types follow the catalog's existing
  precedent — shipped seeds, a user entry overriding by identity, deterministic
  resolution — so the mechanism stays consistent with workflows/skills and an
  operator can add or rebind a worker type without touching Go.
- **Extensible without code changes.** A new kind of work is a new worker type
  (data), not a new constant in the spawn machinery.

### Shape of a worker type (O1 fixes the exact format)

A worker type entry carries an id, a display name and its workflow bindings. For
the rotation worker:

```yaml
id: task-rotation
display-name: Task-rotation worker
workflows:
  pull:   worker
  resume: worker-resume
```

A single-workflow worker type declares one default workflow. The spawn machinery
asks the registry: *for a `task-rotation` pull spawn, which workflow?* →
`worker`. Today that answer is the constant `workflowPromptPull`; after the
refactor it is a registry lookup returning the same string.

### Shipped worker types

- `task-rotation` — the only worker type spawned today. Links `pull → worker`,
  `resume → worker-resume`. O1 ships it and migrates the rotation spawn to it.
- `maintenance`, `interactive` — their workflows exist but no spawn path uses
  them. O2 decides, without changing observable behavior, whether to define these
  as worker types now (harmless metadata over catalog entries that already exist)
  or leave them as catalog-only extension points. Wiring a *new* spawn for them
  is a feature, explicitly out of this refactor's scope. *(Decided 2026-12-23 —
  see §O2 decisions: they stay catalog-only extension points.)*

## Design decisions

1. **"Worker type" = the kind of work, not the agent adapter.** The operator's
   phrasing ("a worker type for defined types of work … linked workflows which
   fully define its behavior") maps to a *session role* that owns workflows, not
   to an agent plugin. Workflows are agent-agnostic — the same `worker` workflow
   serves claude-code, opencode and pi — so binding workflows to agent adapters
   (the alternative reading) would be wrong: it would imply opencode does not use
   `worker`. The agent adapter stays the orthogonal run layer. *If the operator
   intended the agent-adapter reading, the outcome tasks below would need rework —
   flagged in the story's resolution comment.*
2. **Design-before-implementation (doop): not required at the story level.** The
   story procedure requires a doop design before implementation only when the
   story involves UI/UX. This story's core is a backend / data-model abstraction
   (a registry plus spawn resolution). The settings panel already has `workflows`
   and `agents` screens; surfacing worker types is one outcome (O4), and *that
   task* carries its own doop design step before its implementation (the
   framework rule that design precedes implementation applies per UI-bearing
   task). The story-level deliverable — this plan — is therefore committed
   without a doop canvas, and the resolution comment records the decision.
3. **No new spawn behavior.** The refactor changes *how* a workflow is chosen,
   never *whether* a session spawns or *what* it composes. `maintenance`/`single`
   stay unwired; O2 documents or metadata-defines them but does not spawn them.

## O2 decisions (LOCA-215, recorded 2026-12-23)

The two open questions this plan left to O2 are decided; neither changes
observable behavior.

1. **Custom watchers stay direct catalog references — documented against the
   model, not unified through the registry.** The registry exists because the
   framework's built-in spawn kinds could not express "which workflow" in
   data (it was the `workflowPromptPull` / `workflowPromptResume` constants,
   retired by O1). A custom watcher's conf already carries its reference
   (`PROMPT=workflow:<name>`) — there is no hardcoded knowledge to migrate.
   Unifying would change behavior: a registry hop needs a type entry per
   watcher (a new conf surface) or synthesized entries (new behavior), and it
   would pull watchers into the declared-servers merge that walks the
   worker-type union — re-composing prompts whose workflows declare servers.
   Both faces share the catalog engine (`Compose`): the registry governs
   framework-defined spawn kinds, the conf governs operator-defined ones.
   The decision is pinned in code at `cwPromptBytes` (watchers.go); the
   existing `TestCWWorkflowPromptBytes` proves resolution works on a
   workflow-only catalog, so a silent registry hop would fail it.

2. **`maintenance` / `single` stay catalog-only extension points — no worker
   types ship for them.** A worker type means "the kind of worker session a
   spawn surface resolves through"; a type with no surface is metadata nothing
   resolves, which the CLI/panel would have to qualify ("serves no spawn") —
   a concept the strict format lacks. The model's extensibility story is
   preserved: when a surface is wired, its type ships with it (data, not Go
   edits). `TestSkillsSeedsWorkerTypesShippedSet` pins the shipped set to
   exactly `task-rotation`.

## Components (affected — each migrated in an outcome task)

- **Catalog engine** (`go/cmd/agenty/catalog_skills.go`, `catalog.go`): the
  worker-type registry — a new concept resolved through the catalog's lookup
  precedent. (O1)
- **Spawn machinery** (`catalog_prompt.go`, `main.go`, `ui_steer.go`,
  `wrapper.go`): resolve the rotation prompt through the registry; retire the
  `workflowPromptPull` / `workflowPromptResume` constants. (O1)
- **Custom watchers** (`watchers.go`, the `PROMPT=workflow:<name>` resolution):
  unify under the worker-type model or document why they stay as-is. (O2)
- **CLI** (`workflows_cli.go`, `agents_cli.go`): a surface to list and inspect
  worker types and their links. (O3)
- **Web UI** (`panel_catalog.go`, `panel_agents.go`, `webui/`): surface worker
  types in the panel. (O4 — doop design first)
- **Docs** (`README.md`, `AGENTS.md`, `docs/DESIGN.md`, affected PLAN docs):
  describe the worker-type model as the current state. (O5)
- **Seeds + tests** (`templates/`, `tests/smoke.sh`, the Go test files): the
  shipped worker-type seeds and the checks that pin them plus parity. (folded
  into each outcome)

## Outcome breakdown

Dependency order; task numbers ascend with pull order. All land in the
Open-Source Release sprint's Todo lane. They pull **after** the LOCA-206 outcomes
already queued (LOCA-209…212) and LOCA-213 (the AGENTS.md migration) — those are
older and independent; O5 builds on the docs state those leave behind.

- **O1 — Worker-type registry + rotation-spawn resolution (core,
  behavior-preserving).** Define the worker-type concept in the catalog layer
  (format, lookup, validate, user-overrides-seeds). Ship the `task-rotation` seed
  (`pull → worker`, `resume → worker-resume`). Resolve the rotation watcher's
  prompt through the registry; retire the hardcoded constants. Composed prompts
  byte-identical — both parity harnesses green. Tests: registry resolution, a
  seed test pinning the worker-type → workflow links, parity.
- **O2 — Unify the remaining spawn surfaces.** The custom watchers' `workflow:`
  resolution and the `maintenance` / `single` workflows expressed through (or
  documented against) the worker-type model, so every spawned session is a worker
  of a type. No observable behavior change; the maintenance/single wiring decision
  is made here (define-as-metadata vs. document-as-extension-point), never a new
  spawn.
- **O3 — CLI: inspect worker types.** `agenty workers` (or an extension of
  `agenty workflows`) listing each worker type, its linked workflows and the
  spawn mode each serves. Mirrors the existing catalog CLI.
- **O4 — Web UI: surface worker types (doop design first).** Extend the settings
  panel to show worker types and their workflow links — a minimal surface (extend
  the existing `workflows` / `agents` screens) unless the doop design shows a
  dedicated screen is warranted. Design in doop before implementation; the frames
  are named in the task.
- **O5 — Documentation migration.** README, AGENTS.md, `docs/DESIGN.md` and the
  affected plan docs describe the worker-type model as the current state
  (docs-state rule). Builds on LOCA-213's AGENTS.md / CLAUDE.md state and
  LOCA-211's README adapter list.
- **O6 — Final verification (created last).** Confirm every outcome landed,
  behavior preserved (parity + full `tests/smoke.sh` green), docs consistent,
  machine deployed from `main`. Carries the standing lifecycle rule: at its first
  run, if any outcome is still open it posts the outstanding list once on itself
  and moves to **Blocked**; it is re-run once the outcomes land and may then reach
  Done.

## Behavior preservation (the invariant every outcome must hold)

- The composed prompt for a pull spawn is byte-identical to today's
  `Compose("worker")`; for a resume spawn, `Compose("worker-resume")`. The parity
  harnesses (`tests/go-status-parity.sh`, `tests/go-wrapper-parity.sh`) are the
  proof and stay green.
- No new session spawns; `maintenance` / `single` are not composed by any path
  that did not compose them before.
- The agent selection (`agents.json`) and the adapter layer are untouched.