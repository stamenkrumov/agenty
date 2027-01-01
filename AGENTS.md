# AGENTS.md — working in this repository

Instructions for AI coding agents (and for humans) working in the **agenty**
repository: the framework that opens tmux-hosted agent sessions against a local
LLM engine and rotates them around task boards.

This is the **public instructions file** — the canonical instruction file of
this repository, and the one every supported agent CLI (Claude Code ≥ 2.1,
OpenCode, Pi) loads natively. It carries the same rules each machine
follows through its local `CLAUDE.md`, with every private identifier removed:
no board pins, no remote URLs, no machine specifics. Those values live on each
machine (the local `CLAUDE.md`, `~/.config/agenty/`) and are deliberately not
part of the public tree — a contributor's machine pins its own board the same
way. The local `CLAUDE.md` is a machine-private overlay, never a parallel
instruction file: when both files exist Claude Code reads `CLAUDE.md` and
drops `AGENTS.md` (OpenCode and Pi do the reverse), so a watcher-managed
project keeps `AGENTS.md` alone — the full model and the migration path are in
the README's "Project instruction files" section.

## What this repository is

A wrapper CLI (`agenty`) plus a watcher daemon, in one Go binary built from
`go/`: the wrapper opens or re-attaches one agent session per project with a
lean tool allowlist and context caps; the watcher rotates those sessions around
Paca task boards so a project picks up its next task, works it to a strict Done
gate, and hands off. Plain bash + tmux + systemd user services; the repo is the
source of truth and the machine runs deployed copies of it.
[`README.md`](README.md) is the public face; `docs/DESIGN.md` is the watcher's
authoritative design.

## Worker types — how a spawn finds its workflow

A **worker type** is a named kind of worker session. It links the catalog
workflows that define its behavior, keyed by spawn mode where there is more
than one; the spawn machinery resolves a session's workflow through the
registry instead of a hardcoded constant. The shipped set is exactly
`task-rotation` — it links `pull → worker` and `resume → worker-resume`, the
two workflows every rotation spawn composes. Inspect with `agenty workers
list` / `show`; adding a kind of worker or rebinding a workflow is a catalog
entry (`~/.config/agenty/workers/`, seeded from `templates/workers/`), never
a Go edit.

Worker types are orthogonal to the agent-adapter layer (`agents/`, selected
through `agents.json`): a type defines *what behavior* a session follows, the
adapter defines *which CLI runs it* — any worker type runs on the selected
agent. Custom watchers keep their direct `PROMPT=workflow:<name>` references
(documented against the model, not routed through the registry); the
`maintenance` and `single` workflows stay catalog-only extension points with
no type until a spawn surface wires them.

## The process rules live in the skills

The common development process — board workflow, task adoption and selection,
the per-task loop and its Done gate, branch and version mechanics, handoff
behavior, blocked parking, verification discipline, test-quality rules, the
quality-baseline contract, context economy, the story procedure, code review
and dependency hygiene — is **not** restated here. It ships with the framework
as the agenty skills catalog (`templates/skills/`), attached to every worker
session's prompt by `templates/workflows/worker*.md` (quality-baseline also
rides the maintenance workflow). Those skills are the single source of truth
for process rules; a process change lands there.

This file carries only the project-specific values the skills read.

## Board and the per-task loop

- **Lanes:** Backlog → Todo → In Progress → Blocked → Done. Work only concrete
  items (Task / Story / Bug); an Epic is a container, never work.
- **One task at a time.** Adopt it, move it to In Progress immediately, and read
  its comment thread first — the description is a snapshot; the thread wins.
- **Selection order:** walk active sprints first (newest-first within the
  class), then other non-completed sprints (e.g. the maintenance sprint)
  newest-first; In Progress before Todo; highest importance first; then
  oldest.
- **The loop:** reproduce / inspect → implement with TDD (targeted checks while
  iterating, the full gate once at the end) → conventional commits on a
  per-task branch → version bump → merge → deploy → verify → resolution comment
  → Done. A task is Done only when implementation, the green gate, the branch
  flow, the deploy and the deployed health checks all hold.
- **Blocked is for external gates only** — a human decision, a missing
  credential, an ambiguous request. Post the question once, move the task to
  Blocked, take the next workable item. Never leave a stuck task in In Progress.
- **Handoff:** `HANDOFF.md` at the repo root (untracked, never committed) records
  the in-flight task, branch, queue and environment; it is rewritten after every
  completed task and before any mid-task turn end.

## Git flow

- `main` is integration **and the source every deploy copies from**; it must stay
  green. Task work happens on `feature/<task>-<slug>` branches, merged `--no-ff`
  with the message `Merge feature/<…> into main (<task>)`. Never bypass the
  pre-commit hooks.
- The version lives in `VERSION` (single source of truth) with the matching top
  `CHANGELOG.md` entry; the bump commits on the per-task branch before any merge
  — patch for fixes and small work, minor for a meaningful feature, major only
  when the task states it.
- Push the per-task branch first, then `main`, then delete the merged remote
  branch. The remote and its authentication are machine-local; never embed
  credentials in a remote URL.

## Verification gate

`tests/smoke.sh` is the gate, with three roles: the per-commit safety net (the
hook), the iteration tool, and the authoritative task-end run — once, clean, at
the end of the task; a targeted green run is never a substitute. The suite is
hermetic by construction (throwaway `$HOME` sandboxes, never the live install or
credentials). New behavior lands together with its check.

## Deploy

Exactly once per task, at the Done gate, from `main`: `./install.sh` (copy mode
is the deployment; replaced files are backed up) plus
`systemctl --user restart agenty-watch`, then the health checks: the watcher
service active, `agenty watch --status` renders, no new errors in the watcher
log, and `VERSION` matches the top `CHANGELOG.md` entry. `--link` mode (symlinks
back into the repo) is a development mode, not the machine's.

## Code conventions

- New shell scripts: `#!/usr/bin/env bash` + `set -euo pipefail`. (The original
  bash watcher predates that and uses `set -u` on purpose — do not "modernize"
  its error handling casually.)
- systemd user units use specifiers for portability; no inline comments after a
  value in unit files.
- Comments explain **why**, with dated incident notes where a line exists because
  of a past failure.
- **No secrets in git.** Credentials live in `~/.config/agenty/` only; the repo
  carries templates with placeholders, and the smoke suite scans every tracked
  file for credential-shaped strings on each commit.
- **Documentation reflects the current state.** A doc that contradicts the
  running system is a defect to fix in the same task.

## Ground rules

- Idempotence is a hard requirement for anything touching the live layout:
  re-running must be a no-op or a clean refresh, never a destructive surprise.
- The watcher daemon is a running service; restart it only as part of a deploy
  step or when a change must go live immediately.
- Session artifacts (screenshots, captures) go into `.mcp/` — git-ignored, never
  committed.
- Follow-up findings become board tasks, never only handoff notes.

## Design work

Design is produced in **doop** (the shared design canvas) before implementing any
UI — the frames are the implementation reference.

## Writing for humans

Everything a person reads — task titles and descriptions, comments, review
findings, summaries — is high-level first, in plain language; low-level terms
(paths, IDs, commands) only where they carry useful information.