<!--
templates/AGENTS.skeleton.md — the shared project ruleset for every
watcher-managed project.

One standard everywhere: the watcher rotates worker sessions across projects
on the same board conventions, so the engineering discipline — TDD, a
verification gate, a commit hook that runs the tests, the per-task git flow,
deploying the latest version at the end of each completed task — must not
depend on which project a session happens to land in.

This file was re-cut to that end: the common development
process — board workflow, sprint model, task adoption, the per-task loop and
its Done gate, handoff behavior, branch mechanics, verification discipline —
now lives in ONE place: the agenty skills attached to the worker workflows
(templates/skills/, composed into every worker session's prompt at spawn).
What stays HERE is only what is project-specific: the board pins, commands,
conventions, verification gate, git-flow values, deploy mechanics and release
procedure that the skills read. A project's AGENTS.md points at the process;
it does not copy it.

AGENTS.md is the canonical
project-instruction file: every supported agent CLI (claude-code ≥2.1,
opencode, pi) reads AGENTS.md natively, and when a project carries BOTH
AGENTS.md and CLAUDE.md the agents diverge — claude-code reads CLAUDE.md and
drops AGENTS.md, opencode/pi read AGENTS.md and drop CLAUDE.md — so a project
keeps ONE instruction file (AGENTS.md), never a parallel CLAUDE.md. The only
exception is the agenty repo itself: a public, sanitized AGENTS.md
plus a git-ignored, machine-local CLAUDE.md overlay carrying the operator's
private pins, which claude sessions read in preference (it is a superset).

How to apply:
  • NEW project: copy this file to the repo root as AGENTS.md, fill every
    <PLACEHOLDER> with the project's value (and delete the angle brackets),
    and delete the placeholder sections that do not apply (e.g. the release
    procedure for projects whose deploy is just CI).
  • EXISTING project: align the project-specific sections to this skeleton's
    wording and structure, keeping each project's own specifics — commands,
    ports, stack conventions, live-verification paths, deploy mechanics,
    incident notes — in the project's sections. Project specifics are never
    overridden. Projects still carrying the old process sections
    re-align on their next touch: the process prose they duplicate is now
    delivered by the skills at spawn, so the copy in AGENTS.md only drifts.
    A project whose instruction file is still named CLAUDE.md migrates it by
    renaming — `git mv CLAUDE.md AGENTS.md` plus an internal-reference sweep
    — and then keeps no CLAUDE.md at all: the two-file shape makes
    the agents read different instructions for the same project. The agenty
    repo itself is the only exception (its git-ignored CLAUDE.md is the
    machine-private overlay, not a parallel instruction file).
  • {{BOARD_WORKFLOW}} marks where the future tool-agnostic adapter layer
    (docs/ROADMAP.md — "Tool-agnostic adapters") renders the board section.
    v0 ships the shared Paca
    pins as the universal section, so the marker is a comment only.
  • {{TOOLS.<category>}} placeholders (v1: {{TOOLS.design}}) render the
    framework's tool prose from the adapters registry (agenty repo
    adapters/<tool-id>/rules.md, deployed to ~/.local/share/agenty/adapters)
    against ~/.config/agenty/tools.json. The watcher renders them into every
    worker prompt at spawn time; apply this file by rendering the block from
    the registry (or keeping the shipped default wording) — never copy a
    literal placeholder into a project's AGENTS.md.
  • Wire the commit hook so every commit runs the project's test suite (the
    Ground rules section makes this mandatory for every project, including
    future ones): husky `.husky/pre-commit` or `.githooks/pre-commit` plus
    `git config core.hooksPath`. A docs-only skip is allowed; a missing hook
    is not.
-->

# <PROJECT> — Development Guide

<ONE-LINE PROJECT DESCRIPTION — what this project is and does, written for a
reader who has not opened the code.>

**Stack:** <STACK — languages, framework, frontend, database, build tool, and
how the pieces are wired (e.g. the Gradle build compiles the Angular
production build into the boot jar)>.

## Nomenclature — everything is **<PROJECT>** (<PREFIX>)

Paca project "<PROJECT>" (id `<PROJECT-ID>`, pinned — never call
`list_projects` to find it), tasks numbered `<PREFIX>-<n>`, commits/branches/
versions prefixed accordingly. This applies to the repo, the board and every
worker session — one name everywhere.

## Process rules live in the skills

The common development process is NOT restated in this file. It is composed
into every worker session's prompt from the **agenty skills** attached to the
project's worker workflow — the board workflow and sprint model, task
adoption and selection, the per-task loop and its Done gate, branch and
version mechanics, handoff behavior, blocked parking, verification
discipline, the test-quality rules and the quality-baseline contract, context
economy and context-window monitoring, the story procedure, the code-review
workflow and dependency hygiene. The skills ship with the framework (agenty
repo `templates/skills/`, attached by `templates/workflows/worker*.md`;
quality-baseline also rides the maintenance workflow) and are the single
source of truth for process rules: a process change lands there, never in a
project's AGENTS.md.

This file carries only what is project-specific — the values and procedures
those skills read: the board pins below, the commands, the code conventions,
the verification gate, the git-flow values, the deploy mechanics and the
release procedure.

**Naming note — agent-native skills are a different thing:** the agent CLIs
have their own native "skills" concept (Claude Code skills). The catalog
units are **agenty skills** — framework-level prompt composition — and the
two are unrelated; every "skills" in this file and in the framework's docs
means the catalog, never the agent's own skills. Mapping one onto the other
is explicitly out of scope.

{{TOOLS.design}}

Design work is part of the process the skills carry: whenever a task involves
UI/UX design — screens, visuals, mockups, wireframes — produce the design in
**doop** before implementing it, and treat the result as the implementation
reference.

## Board pins — <PROJECT> (<PREFIX>)

<!-- {{BOARD_WORKFLOW}} — adapter-rendered for non-Paca boards
     (docs/ROADMAP.md — "Tool-agnostic adapters"); v0 ships the shared Paca pins as the universal
     section. -->

The board process itself — sprint model, adoption order, blocked parking,
handoff — is carried by the worker skills; this section pins only the
project's values they read.

- **paca MCP:** config at <CONFIG LOCATION — `~/.claude.json` or the repo's
  `.mcp.json`>; `PACA_API_KEY` + `PACA_API_URL=http://127.0.0.1:8002` +
  `PACA_PROJECT_ID`. **Board access is MCP-first:** all board operations
  (statuses, comments, task reads/writes) go through the paca MCP tools —
  never replace them with bash/curl. The only sanctioned exception is the
  task-attachment upload flow below. If the paca MCP tools are missing in a
  session, the connection dropped — follow the agenty worker protocol
  (`mcp-doctor`, the `.agenty-mcp-stale` rotation marker), never fall back
  to bash.
- **Project:** "<PROJECT>", id `<PROJECT-ID>` (pinned — never call
  `list_projects`), tasks numbered `<PREFIX>-<n>`.
- **Lanes** (from `list_task_statuses`): `Backlog → Todo → In Progress →
  Blocked → Done`. Status IDs (pinned **cross-check only** — confirm against
  `list_task_statuses` at boot and use the live values; if the live result
  disagrees, live wins and the pinned list is stale — say so in one line;
  copy every `statusId` verbatim from the live output, never from memory):
  Backlog `<ID>`, Todo `<ID>`, In Progress `<ID>`, Blocked `<ID>`, Done
  `<ID>`. Task types: <TYPES — Bug / Story / Task / Epic ids>.
- **Selection order** (the skills follow this project's rule): walk
  active sprints first (newest-first within the class), then other
  non-completed sprints (e.g. the maintenance sprint) newest-first; In
  Progress before Todo, highest importance (priority) first, then oldest by date.
- **Reproduce / verify at** `<REPRODUCE-URL>`.
- **Screenshot upload** (no MCP upload tool — raw API, `K` = `X-API-Key:
  <PACA_API_KEY>`; gateway `http://127.0.0.1:8002`):
  `POST /api/v1/projects/{pid}/tasks/{tid}/attachments/initiate-upload`
  {file_name,content_type,file_size} → the returned `data.upload_url` is a
  **relative** path — **prefix the gateway host** before PUTing → **assert
  the PUT returned `200` BEFORE calling `complete-upload`** (on anything
  else: abort and re-initiate) → `POST .../attachments/complete-upload`
  {file_id}. `complete-upload` does NOT validate object presence —
  completing after a failed PUT leaves an orphaned attachment whose bytes
  are missing.

## Per-task loop — project specifics

The loop's rules — one task at a time, adopt → `In Progress` immediately,
TDD (targeted runs during iteration, the full gate once at the end),
conventional commits, long commands in the foreground — are carried by the
worker skills (step 4). The project's values slot into them:

1. Read: `get_task_by_number(taskNumber)` — and read the task's comment
   thread (`list_task_activities`): the description is a snapshot; a human
   may have answered a parked question or left a decision in the comments,
   and the thread wins over the description; adopt → `update_task(taskId,
   statusId=In Progress)` before anything else.
2. Reproduce/inspect at `<REPRODUCE-URL>` (before-screenshot if useful;
   artifacts into `.mcp/`).
3. Implement (TDD, repo conventions) — targeted runs (`<TARGETED TEST
   COMMAND>`) during iteration, then ONE full `<GATE-COMMAND>` green at the
   gate; commit on the per-task branch + version bump + merge per **Git
   Flow**.
4. Redeploy with the rebuild flag — exactly once per task, at the Done gate,
   from `<INTEGRATION-BRANCH>`: `<DEPLOY MECHANICS>`.
5. Verify at `<REPRODUCE-URL>`, capture the after-state screenshot; upload +
   `add_task_comment` + Done.
6. Cleanup on finish — kill any helper processes you spawned (headless
   browsers, background jobs); the app services stay running.

**Done gate (extended)** — a task is Done only when ALL of these are true:
implementation complete and fully verified (gate `<GATE-COMMAND>` green +
after-state confirmed on the redeployed app), committed on the per-task
branch, merged `--no-ff` into `<INTEGRATION-BRANCH>` (and pushed where a
remote exists), version bumped, and the machine deployed and health-checked
from `<INTEGRATION-BRANCH>`. Never move to Done without build green +
deployed verification + comment. Follow-up findings become board tasks in
the newest active sprint's Backlog lane (never only `HANDOFF.md` notes).

## Session handoff (writer rules)

The handoff behavior is carried by the skills (steps 6–7): rewrite
`HANDOFF.md` after every completed queue task, refresh it before any mid-task
turn end, and on an exhausted queue delete it, write the `.agenty-done`
marker and exit with `/exit`. What this file pins is the **structure** the
writer rules refer to — `HANDOFF.md` lives at repo root, UNTRACKED, never
committed (all work is already committed; the file is a pointer and
summary):

```markdown
# Session Handoff — <YYYY-MM-DD HH:MM>
- Last completed task: <PREFIX-n> (Done — verified, deployed) | none yet
- Previous session: <sessionId>
- Branch / HEAD: <per-task branch> @ <sha> — a resumed task CONTINUES this branch, never creates a new one
- Working tree: clean | <files and which task each belongs to>
- Queue: <n> tasks left — next: <PREFIX-m> (status) | EMPTY
- Paca board: <one line per non-Done task: number, status, state>
- In-flight task: <PREFIX-n> — where it is, what's left | none
- Next steps: 1) ... 2) ...
- Environment: deploy state, seeded test data, anything the new session must know
```

The reading session verifies the handoff against ground truth (git status,
git log, board) before acting — ground truth wins, and a discrepancy is noted
in one line.

## Commands

```bash
<PROJECT COMMANDS — one line each, with what they do:
  <GATE-COMMAND>            # full build + all tests (the Done gate)
  targeted test command      # backend tests only / affected classes
  frontend test command     # frontend unit tests only
  e2e command                # Playwright e2e (notes on browser binaries)
  <DEPLOY MECHANICS>        # redeploy with the rebuild flag
  container/app logs         # logs
  health/version check       # curl/CLI proving the running version>
```

<PROJECT COMMAND NOTES — e2e specifics (browser-binary provisioning,
config caps, Chromium-only specs), variant/feature builds, CI pipeline
checks, ratchet policies for quality gates. Keep every project-specific
detail that belongs to the build, not to the standard.>

## Local dev env files

The credential-bearing local env files (`.env`<PROJECT ENV FILE(S) — e.g. a
second file per variant>) are **git-ignored** — never commit them. The
committed templates (`.env.example`<PROJECT TEMPLATES>) hold local-dev
defaults only, **no real secrets**. <PROJECT ENV SPECIFICS — how the stack
consumes them: copy commands, compose auto-load, `set -a; . ./.env; set +a`
for bootRun, inline compose defaults, which variables the app resolves and
their defaults.>

## Code Conventions

### Java (Spring Boot)

- Lombok: `@Getter`, `@Setter`, `@RequiredArgsConstructor`.
- **Dependency injection: ALWAYS constructor injection** (explicit constructor
  or `@RequiredArgsConstructor` final fields), and **records for small
  value/config types**. **No `@Autowired` field injection, no `@Value`
  fields** — `@Value` is only allowed on constructor parameters (or `@Bean`
  factory methods).
- <PROJECT LAYOUT RULES — package architecture (domain vs application vs
  persistence vs web), ArchUnit rules, entity/repository visibility, API
  versioning, config file split.>
- Fix checkstyle/lint violations in new code — never suppress project rules.

### Angular (Frontend)

- Standalone components, proper subscription cleanup; signals for reactive
  state where appropriate.
- <PROJECT FRONTEND RULES — unit-test runner (Jest/Vitest) and its config,
  Playwright for E2E on critical user flows, lint gates, generated static
  dirs that must never be edited by hand, animation-test specifics.>

## Verification — project gate

The gate is `<GATE-COMMAND>` — one suite, three roles: per-commit safety net
(the hook), iteration tool, and the authoritative task-end gate (this whole
gate run once, clean, at the end of the task — a targeted green run is never
a substitute for it). Targeted iteration runs: `<TARGETED TEST COMMAND>`.

- <PROJECT QUALITY-GATE SPECIFICS — coverage/ratchet floors and their policy
  ("never loosen a threshold to make a red build green"), mutation gates if
  the project has any (follow the machine-wide policy in the session prompt).>

## Quality baseline

The **quality-baseline** skill (attached to every worker workflow and to the
maintenance workflow) carries the baseline CONTRACT — the pinned gate command
is the only verification pipeline, the ratchet rule ("never loosen a threshold
to make a red build green"), the incident-derived guard-test pattern and the
no-duplicated-bootstrap-tasks rule. This section carries the per-project
VALUES the skill reads, filled per stack from the bootstrap baseline profile:
`agenty bootstrap <dir>` detects the project's stack and reports its gaps
against that stack's prerequisites, and the context digest shows the project's
baseline state (stack, verdict, open gaps) before any task is adopted.

- **Gate:** the gate command is pinned under **Verification** above — the
  skill reads it from there, never from a second place.
- **Coverage floors:** `<COVERAGE FLOORS — per stack: e.g. jacoco
  verification rates, nyc thresholds, go cover wiring — or "none pinned">`
- **Lint:** `<LINT CONFIG — e.g. checkstyle/spotless, eslint, golangci-lint,
  ruff, shellcheck — or "none pinned">`
- **Architecture tests:** `<ARCH-TEST SUITES — e.g. ArchUnit, dependency-fit,
  or "none pinned">`
- **E2E lane:** `<E2E LANE — e.g. the playwright suite, an integration
  harness, or "none pinned">`
- **Hook wiring:** `<HOOK WIRING — e.g. core.hooksPath set to .githooks,
  husky — the gate's per-commit half>`
- **Deploy drift-guard:** `<DRIFT-GUARD — what proves the deployed system
  matches the repo: e.g. the copy-mode install + health checks, or "none">`

Open gaps against these prerequisites are filed as board tasks by the
bootstrap scan (`agenty bootstrap scan`, daily timer) — work them through the
normal loop; never file the same gap twice.

## Git Flow (project specifics)

The branch mechanics — one branch per task 1:1, syncing the integration
branch, the version bump committed before any push, the push order, deleting
the merged remote branch — are carried by the worker skills (step 3). The
project's values:

- **Branches:** `<PRODUCTION-BRANCH>` — production; `<INTEGRATION-BRANCH>` —
  integration (the local environment is ALWAYS built from it; it must be
  green at all times — every deploy copies from it, so a failed or abandoned
  task never leaves it broken). `feature/*` / `release/*` — all new work.
  NEVER bypass pre-commit hooks (`--no-verify`) — if a hook fails, fix the
  underlying issue.
- **Version source of truth:** `<VERSION SOURCE OF TRUTH — e.g. a VERSION
  file, build.gradle version = 'x.y.z'>`. `patch` for fixes/small work,
  `minor` for a meaningful feature; **`major` ONLY if the task description
  states it**. Bump commit on the per-task branch before any push:
  `chore: bump version to <x.y.z> (<PREFIX-n>)`, with the `CHANGELOG.md`
  entry in the same commit.
- **Deploy:** from `<INTEGRATION-BRANCH>` (never from the feature branch),
  exactly once per task at the Done gate: `<DEPLOY MECHANICS — exact rebuild
  + recreate commands; include every stack the project runs>`.
- **Health checks:** <PROJECT HEALTH CHECKS — service/container up, app
  responds, running version matches the bumped version>.

**Failure rules** — if the build is red or a merge conflicts: do NOT
push/merge; the task stays In Progress; record the branch + failed step in
`HANDOFF.md`; the next session resumes the SAME branch. A BLOCKED task's
branch is kept (work preserved) but not merged.

### Release tasks (production builds)

<PROJECT RELEASE PROCEDURE — keep the project's existing release section here
when it has one (release branch carrying the bump through the integration
branch → merge into the production branch and push → build + verify the
release artifacts into `builds/` → working tree back on the integration
branch). Omit this subsection entirely for projects whose deploy is just CI.>

## Ground rules & safety

- **No secrets in git.** Credentials (paca API key, design-tool passwords)
  live only outside the repo; tracked templates carry `<REPLACE_ME:...>`
  placeholders. Where a smoke suite exists, it enforces this on every commit.
  Never copy a real credential file into the repo.
- **The commit hook runs the project's test suite** on every commit — wire
  it in every project, including future ones (husky or `.githooks/` +
  `core.hooksPath`); a docs-only skip is allowed, a silent no-hook is not.
- **Idempotence is a hard requirement** for anything that touches the live
  layout: re-running must be a no-op (or a clean refresh), never a destructive
  surprise. Config is seeded only when missing and never overwritten.
- Comments explain **why**, with dated incident notes when a line exists
  because of a past failure (the codebase convention).
- MCP artifacts (screenshots, design exports, read attachments) go into
  `.mcp/` at the repo root — git-ignored, never committed; evidence for a
  task is uploaded as a task attachment (flow above), then the local copy
  may be deleted.
- **Project documentation must reflect the current project state.** README,
  design docs and guides describe what the system does today, not what it
  used to do; when a task changes behavior, update the affected docs in the
  same task, and treat a doc that contradicts the running system as a defect
  to fix.
- **Maintenance tasks** (dependency/security/LTS work, filed by the agenty
  maintenance watcher) carry their own policy in the task description —
  stable-only targets, the autonomy boundary, the self-containment rule;
  work them through the normal loop.
- **Story-type tasks** follow the standing framework procedure (agenty repo
  `docs/STORY-PROCEDURE.md`): plan document first, design before
  implementation, outcome tasks in dependency order, final verification task
  last.