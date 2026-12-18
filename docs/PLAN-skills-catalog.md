# PLAN — Skills & Workflows catalog (LOCA-148)

Status: planned (story plan, 2026-12-19). Story: LOCA-148 "Develop skills
catalog", Skills Catalog sprint. Procedure: `docs/STORY-PROCEDURE.md`.
Design reference: doop canvas **MgQy45lKWS** (the panel's design home), new
frames "Workflows screen" and "Skills screen" — created by the story session,
linked in the story's resolution comment.

## 1. Problem

The framework's behavior is defined by two monolithic prompt blobs —
`builtinPullPrompt` / `builtinContinuePrompt` (`go/cmd/agenty/prompts.go`,
mirrored byte-for-byte in the bash oracle `watchers/task-rotation/watch.sh`
and seeded to `~/.config/agenty/prompt-{pull,continue}.md` by `install.sh`).
Each is a single multi-thousand-character paragraph covering board workflow,
git flow, handoff, blocked parking, documentation state, operator messages,
the design-tool rule and the mutation suspension — all in one piece.

Consequences:

- **No granular configuration.** Changing one behavior rule means editing the
  whole blob; there is no way to attach, detach or override a single rule.
- **No workflow types.** Every watcher spawn uses the same two prompts. The
  framework already runs several session kinds (interactive single session,
  rotation worker, rotation resume, custom-watcher sessions, panel steering)
  but they cannot be configured per kind.
- **Duplication.** The two blobs repeat most sections verbatim; a rule fixed
  in one prompt is easy to forget in the other (the extraction history in
  `prompts.go` shows exactly this: "re-extracted 2026-12-11 … cross-checked
  byte-for-byte").
- **Not portable or user-extensible.** Prompts are framework-internal text;
  users cannot add their own workflow kinds or share behavior packs.

## 2. Concept

Two catalogs of **markdown files** — the portable unit of the framework's
behavior:

- **Workflows** — a *session kind*: a plain-text prompt definition (the base
  body, written for the agent to interpret) plus a named list of **attached
  skills** rendered on top of it. A workflow may `extends:` another workflow,
  inheriting its base and skill list without duplicating content.
- **Skills** — a *reusable behavior unit*: a named md file with one
  self-contained rule set (e.g. "board workflow", "git flow", "blocked
  parking"). Skills attach to workflows; a skill may `extends:` another
  skill.

**Composition is plain text.** The engine resolves a workflow to one string —
base body (following the `extends` chain) followed by each attached skill's
resolved body, in attachment order — and that string is what the agent
receives. Nothing is hardcoded into the spawn machinery: the watcher still
passes a prompt *file*; the file's content is simply produced by composition
instead of being a frozen blob.

**Shipped seeds + user overlay** (the tool-catalog precedent,
`go/cmd/agenty/catalog.go` / `docs/PLAN-pluggable-tools.md` §6):

- **Shipped seeds** live in the repo (`templates/workflows/`,
  `templates/skills/`) and deploy to the share tree
  (`~/.local/share/agenty/{workflows,skills}/`). They are refreshed by
  `install.sh` and never hand-edited.
- **User catalog** lives in `~/.config/agenty/{workflows,skills}/`. Lookup is
  user dir first, share dir second: a same-named user entry **overrides** the
  shipped one (override by identity), and `extends:` lets a user entry build
  on the shipped one instead of replacing it (compose by reference). User
  files are never overwritten by an upgrade.
- Test/dev override: `AGENTY_WORKFLOWS_DIR` / `AGENTY_SKILLS_DIR` (mirrors
  `$AGENTY_TOOL_CATALOG`).

### File format

Markdown with an optional YAML-ish frontmatter block; the body is the prompt
text (plain prose, no templating — the agent interprets it):

```markdown
---
name: worker
extends: single            # optional: inherit base + skill list
description: Worker session spawned by the task-rotation watcher
skills:                    # attachment order = render order
  - board-workflow
  - git-flow
---

Base prompt body — plain text for the agent.
```

Resolution rules (the engine contract):

1. `extends:` chains resolve parent-first; a cycle is an error.
2. A workflow without `skills:` inherits the parent's attachment list; a
   declared list replaces it (documented, deliberate — simplest semantics).
3. A missing `extends`/skill reference is an error at compose time.
4. Composition joins resolved bodies with a blank line, in order: base
   chain (outermost ancestor first) → attached skills in order.
5. **Fail-safe:** a compose error never spawns an empty prompt — the watcher
   falls back to the legacy prompt file / builtin and logs a warning
   (the existing spawn contract is preserved).

### Shipped workflow types (pre-added on install)

| Workflow | Kind | Today's equivalent |
|---|---|---|
| `single` | interactive session (user runs `agenty …` by hand) | no prompt sent today; the workflow exists so skills can be attached and injected opt-in — default behavior unchanged |
| `worker` | task-rotation watcher, pull spawn | `builtinPullPrompt` / `prompt-pull.md` |
| `worker-resume` | task-rotation watcher, continue spawn (HANDOFF.md present) | `builtinContinuePrompt` / `prompt-continue.md` |
| `maintenance` | maintenance worker session | the headless maintenance watcher spawns no sessions today; the type ships as the named extension point for maintenance-lane work (e.g. stack-migration skills) |

The shipped seeds are **self-contained** — no `extends` among them (each
composes byte-identically to today's blob on its own); `extends` is how user
compositions build on the seeds (`review-session extends worker`), and
`single` ships with an empty base body, so a user workflow extending it
inherits nothing and injects nothing until skills are attached.

Custom watchers (LOCA-54) keep `PROMPT=<path>` working unchanged; the
watcher-integration outcome adds `PROMPT=workflow:<name>` resolution.

### Naming note — agent-native skills are a different thing

The agent CLIs have their own "skills" concept (Claude Code skills;
`agents/*/meta.json` `no-skills` flag, `AGENTY_NO_SKILLS` in `wrapper.go`).
This catalog is framework-level prompt composition and is unrelated; docs
call these **agenty skills** / the **workflow catalog** and say so
explicitly, to avoid confusion. Mapping agenty skills onto agent-native
skills is a possible future step, **not** in scope.

## 3. Components

1. **Catalog engine (Go)** — `go/cmd/agenty/catalog_skills.go` (name chosen
   to sit beside `catalog.go`): md parsing (frontmatter + body), seed/overlay
   lookup, `extends` resolution with cycle detection, skill attachment,
   `Compose(workflow) (string, error)`, and `Validate()` for the CLI/UI.
   Unit tests + smoke checks.
2. **Shipped seeds** — `templates/workflows/{single,worker,worker-resume,
   maintenance}.md` and `templates/skills/*.md`: the two builtin blobs split
   into their existing sections (each section today = one skill; shared text
   becomes one skill attached to both workflows). **Byte-identity contract:**
   `Compose("worker") == builtinPullPrompt` and
   `Compose("worker-resume") == builtinContinuePrompt`, byte for byte,
   asserted by a smoke check. Sharing rule: a skill is shared between the two
   workflows **only where the shipped text is identical**; where the texts
   differ (e.g. the board-scoping sentence), they are separate skills —
   byte-identity first, DRY second.
3. **Install / deploy** — `install.sh` deploys the seed catalogs to the share
   tree and creates the user catalog dirs; re-runs are no-ops (seed only when
   missing, never overwrite — the framework's hard idempotence rule).
   **One-shot migration:** if a legacy `prompt-{pull,continue}.md` in the
   config dir differs from the shipped seed (a user customized it), it is
   copied into the user workflow catalog as that workflow's base body, so
   existing customizations keep working through the new mechanism; the copy
   happens once and is never repeated over a later user edit.
4. **Watcher integration** — the Go engine resolves `worker` / `worker-resume`
   at spawn (and steering reuses the same resolution, `ui_steer.go`): the
   composed text is written to the prompt file the spawn machinery already
   consumes; on compose error the legacy file/builtin fallback applies with a
   warning line in the watch log. The **bash oracle is not touched** — it
   keeps its builtins as the legacy fallback, and the parity harnesses stay
   green because the composed bytes equal the oracle's builtins.
5. **CLI** — `agenty skills` and `agenty workflows` (Go-only subcommand
   precedent: LOCA-30/40/49/54/68/75/87 — the bash oracle and parity
   harnesses never invoke them):
   - `agenty workflows list | show <name> | compose <name> | new <name> |
     delete <name> | attach <workflow> <skill> | detach <workflow> <skill>`
   - `agenty skills list | show <name> | new <name> | delete <name> |
     validate`
   - `new` opens `$EDITOR`; `attach`/`detach` copy-on-write a shipped
     workflow into the user catalog (the override-by-identity rule) and edit
     its `skills:` list.
6. **Web UI** — the panel gains a **Configure**-group screen pair:
   **Workflows** (list with source badge shipped/user, `extends` chain,
   attached-skill chips; detail pane with the composed-prompt preview, each
   section highlighted by its skill, and attach/detach controls) and
   **Skills** (list with description and used-by workflows; body preview;
   `extends` chain). API routes follow the panel's existing pattern
   (`requireAuth` + `jsonGuard`): `GET/PUT/DELETE /api/workflows[/{name}]`,
   same for `/api/skills`, `GET /api/workflows/{name}/compose` (preview),
   `POST /api/workflows/{name}/attach|detach`. Writes land in the user
   catalog only — shipped seeds are never modified through the API.
   **Design reference: the doop frames (canvas MgQy45lKWS), built to the
   panel's existing design system** (dark warm palette `--color-ground
   #100f0d` … `--color-accent #e8a33d`, Geist / IBM Plex Mono — see
   `go/cmd/agenty/webui/app.css`).
7. **Docs** — `README.md`, `docs/WEB-UI.md` (screens table + API),
   `docs/DESIGN.md`, and the shared project skeleton get the catalog section;
   each outcome task updates the docs it touches (framework rule).

## 4. Behavior-preservation contract

The task requires existing behavior preserved **100% accurately**, with the
rules refactored *into* the new mechanism rather than duplicated beside it:

- Composed `worker` / `worker-resume` prompts are **byte-identical** to today's
  builtins (smoke check + the existing parity harnesses stay green).
- Spawn mechanics unchanged: the watcher still writes/uses a prompt file;
  only its content's origin changes.
- The bash oracle keeps working as the legacy fallback; no parity-harness
  expectation changes.
- Legacy user edits of `prompt-{pull,continue}.md` keep working via the
  one-shot migration (§3.3).
- `single` sessions: default behavior unchanged (no prompt injected unless
  the user opts a workflow in); the workflow type ships for customization.

## 5. Outcome breakdown

Created in dependency order in the Skills Catalog sprint's Todo lane (task
numbers ascend with pull order); each carries its dependency line. Final
verification task created last with the Blocked-parking rule.

| # | Outcome | Depends on | Plan § |
|---|---|---|---|
| O1 | Catalog engine: md format, seed/overlay lookup, extends + skill composition, errors | — | §2, §3.1 |
| O2 | Shipped seeds: builtin blobs split into 4 workflows + category skills; byte-identity smoke check | O1 | §2, §3.2 |
| O3 | Install/deploy: share-tree seeds, user dirs, one-shot legacy-edit migration, idempotence | O2 | §3.3 |
| O4 | Watcher integration: spawn/steering compose `worker`/`worker-resume`, fail-safe fallback, `PROMPT=workflow:<name>` for custom watchers, parity green | O2, O3 | §3.4 |
| O5 | CLI: `agenty skills` / `agenty workflows` | O1, O2 | §3.5 |
| O6 | Web UI: Workflows + Skills screens and API, per the doop design frames | O1, O2 | §3.6 |
| O7 | Final verification (Blocked-parking rule) | all | — |

## 6. Non-goals (v1)

- Per-project workflow catalogs (global only; per-project scoping is a later
  story if ever needed).
- Mapping agenty skills onto agent-native skills (`--no-skill` territory).
- Remote catalog sync / sharing packs over the network (md portability means
  users can copy files by hand).
- Changing the spawn transport (tmux send-keys etc.) or the panel's other
  screens.
- Templating/variables inside prompt bodies (plain text only — the agent
  interprets it).