# agenty — Development Guide

The source of truth for the agenty framework: the wrapper that opens
tmux-hosted Claude Code sessions against the local vLLM model, and the
watcher daemon that rotates those sessions around the Paca boards.

**Stack:** plain bash + tmux + systemd user services; since the LOCA-24
cutover a single Go binary (built from `go/cmd/agenty`) is deployed in place
of the bash scripts; no container, no database. The repo is the source of
truth and the machine runs **deployed copies** of it (copy mode) — see
**Deploy**.

## Nomenclature — everything is **agenty** (LOCA-14, LOCA-5)

The framework was renamed **local-claude → agenty** on 2026-12-07 (LOCA-14,
operator directive) so its name is not tied to Claude and can admit pluggable
agents: the command is `agenty`, the systemd unit `agenty-watch`, the XDG
locations `~/.local/{bin,share,state}/agenty` and `~/.config/agenty`, env vars
`AGENTY_*`, session markers `.agenty-*` (LOCA-14). The operator completed
the rename end to end the same day (LOCA-5): the **Paca project is renamed
`agenty`** (id `7090e5c4-5ade-4dfd-8436-965212c249b0`, pinned — never call
`list_projects` to find it); tasks stay numbered `LOCA-<n>` and commits /
branches keep the LOCA prefix (board identity predates the rename); and the
checkout directory is now **`~/work/agenty`** (moved 2026-12-07,
LOCA-5; it was `~/work/local-claude` before the move). The repo's git remote
is **`public` → github.com/stamenkrumov/agenty** — the push remote `main`
tracks (LOCA-204 reconciled the layout: the placeholder `origin` remote and
the earlier Bitbucket remote are gone from the local config; pushes
authenticate through the gh credential helper — never embed credentials in a
remote URL).

## Process rules live in the skills

The common development process is NOT restated in this file. It is composed
into every worker session's prompt from the **agenty skills** attached to the
project's worker workflow — the board workflow and sprint model, task
adoption and selection, the per-task loop and its Done gate, branch and
version mechanics, handoff behavior, blocked parking, verification
discipline and the test-quality rules, context economy and context-window
monitoring, the story procedure, the code-review workflow and dependency
hygiene (LOCA-160). The skills ship with the framework — for this repo they
ARE this repo's `templates/skills/`, attached by
`templates/workflows/worker*.md` — and are the single source of truth for
process rules: a process change lands there, never in this file.

This file carries only what is project-specific — the values and procedures
those skills read: the board pins below, the commands, the code conventions,
the verification gate, the deploy mechanics and the git-flow values.

**Naming note — agent-native skills are a different thing:** the agent CLIs
have their own native "skills" concept (Claude Code skills). The catalog
units are **agenty skills** — framework-level prompt composition — and the
two are unrelated; every "skills" in this file and in the framework's docs
means the catalog, never the agent's own skills. Mapping one onto the other
is explicitly out of scope.

## Design Tool — doop

The design tool of this framework is **doop**, a multiplayer design-canvas MCP
server (replaced penpot on 2026-12-07, LOCA-13; never present or use penpot as
a live tool). Whenever a task involves design work — UI screens, visuals,
mockups, wireframes, design files — use the doop MCP tools to produce or update
the design **before implementing** it, and treat the resulting design as the
reference for the implementation.

Design work is part of the process the skills carry: whenever a task involves
UI/UX design — screens, visuals, mockups, wireframes — produce the design in
**doop** before implementing it, and treat the result as the implementation
reference.

## Board pins — agenty (LOCA)

The board process itself — sprint model, adoption order, blocked parking,
handoff — is carried by the worker skills; this section pins only the
project's values they read.

- **paca MCP:** user-level config in `~/.claude.json` (`PACA_API_KEY` +
  `PACA_API_URL=http://127.0.0.1:8002`); the project id is pinned below.
  **Board access is MCP-first:** all board operations (statuses, comments,
  task reads/writes) go through the paca MCP tools — never replace them with
  bash/curl. The only sanctioned exception is the task-attachment upload
  flow below. If the paca MCP tools are missing in a session, the connection
  dropped — follow the agenty worker protocol (`mcp-doctor`, the
  `.agenty-mcp-stale` rotation marker), never fall back to bash.
- **Project:** "agenty", id `7090e5c4-5ade-4dfd-8436-965212c249b0` (pinned —
  never call `list_projects`), tasks numbered `LOCA-<n>`.
- **Lanes** (from `list_task_statuses`): `Backlog → Todo → In Progress →
  Blocked → Done`. Status IDs (pinned **cross-check only** — confirm against
  `list_task_statuses` at boot and use the live values; if the live result
  disagrees, live wins and the pinned list is stale — say so in one line;
  copy every `statusId` verbatim from the live output, never from memory):
  Backlog `81bbd98f-e3d0-4606-afdd-99c0819fbf1e`, Todo
  `d2034a04-4899-433f-b918-159cdb91cb52`, In Progress
  `3570fdef-79bf-4e3d-928b-0eef7e002186`, Blocked
  `6d165cb1-92c3-4c07-b322-6786341fa9e5`, Done
  `c82d3c08-6ea3-4aa1-b908-63a57d2b5333`. Task types: Bug
  `b85414f3-b3f8-4a2d-b465-2a28229b2639`, Epic
  `59c5a106-7c71-47f2-b4ea-e1371efef205`, Story
  `c28a2867-a73f-44cf-bf26-0f6d7e0db21b`, Task
  `d4284ee4-666d-487c-934f-ee5801cf93c6`.
- **Selection order** (the skills follow this project's rule): newest active
  sprint first, In Progress before Todo, highest importance (priority)
  first, then oldest by date.
- **Reproduce / verify at** the CLI, not a web app: `agenty watch --status`
  (watcher decision table), `systemctl --user status agenty-watch`,
  `tail ~/.local/state/agenty/watch.log`; behavior checks through
  `tests/smoke.sh` (**Verification**).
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
2. Reproduce/inspect via the CLI paths above (artifacts into `.mcp/`).
3. Implement (TDD, repo conventions) — targeted runs (`bash -n` on the
   touched scripts, the affected checks of `tests/smoke.sh`) during
   iteration, then ONE full `tests/smoke.sh` green at the gate; commit on
   the per-task branch + version bump (`VERSION` + `CHANGELOG.md`) + merge
   per **Git Flow**.
4. Redeploy — exactly once per task, at the Done gate, from `main`:
   `./install.sh` + `systemctl --user restart agenty-watch` (full mechanics
   and health checks in **Deploy**).
5. Verify: every Deploy health check passes and `cat VERSION` matches the
   top `CHANGELOG.md` entry; `add_task_comment` + Done.
6. Cleanup on finish — kill any helper processes you spawned (headless
   browsers, background jobs); the watcher service stays running.

**Done gate (extended)** — a task is Done only when ALL of these are true:
implementation complete and fully verified (`tests/smoke.sh` green once at
the task end + the deployed health checks pass), committed on the per-task
branch, merged `--no-ff` into `main` and pushed, version bumped, and the
machine deployed and health-checked from `main`. Never move to Done without
green gate + deployed verification + comment. Follow-up findings become
board tasks in the newest active sprint's Backlog lane (never only
`HANDOFF.md` notes).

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
- Last completed task: <LOCA-n> (Done — verified, deployed) | none yet
- Previous session: <sessionId>
- Branch / HEAD: <per-task branch> @ <sha> — a resumed task CONTINUES this branch, never creates a new one
- Working tree: clean | <files and which task each belongs to>
- Queue: <n> tasks left — next: <LOCA-m> (status) | EMPTY
- Paca board: <one line per non-Done task: number, status, state>
- In-flight task: <LOCA-n> — where it is, what's left | none
- Next steps: 1) ... 2) ...
- Environment: deploy state (install mode, watcher state), anything the new session must know
```

The reading session verifies the handoff against ground truth (git status,
git log, board) before acting — ground truth wins, and a discrepancy is noted
in one line.

## Commands

```bash
tests/smoke.sh                          # THE verification gate (also runs per commit via .githooks/pre-commit)
bash -n bin/agenty               # quick syntax pass on one script
./install.sh --dry-run                  # preview the deploy plan, change nothing
./install.sh                            # deploy (copy mode; backs up replaced files)
./install.sh --link                      # dev mode: live system runs from this repo
./uninstall.sh --dry-run                 # conservative removal preview (config/state kept)
agenty --list-models              # wrapper still talks to the engine
agenty watch --status             # watcher decision table (read-only)
agenty context [dir]              # per-project context digest (board + git summary) workers read before adopting
systemctl --user status agenty-watch
tail -f ~/.local/state/agenty/watch.log
cat VERSION                              # framework version (single source of truth)
```

## Code Conventions

- New scripts: `#!/usr/bin/env bash` + `set -euo pipefail`. **Exception:**
  `watchers/task-rotation/watch.sh` predates that and uses `set -u` on
  purpose — it must survive individual command failures; do not "modernize"
  its error handling casually.
- systemd user units use specifiers (`%h` = home) for portability; inline
  comments after a value are NOT allowed in unit files — put them on their
  own line.

## Verification — project gate

The gate is `tests/smoke.sh` — one suite, three roles: per-commit safety net
(the hook), iteration tool, and the authoritative task-end gate (this whole
gate run once, clean, at the end of the task — a targeted green run is never
a substitute for it). Targeted iteration runs: `bash -n` on the touched
scripts and the affected checks of the suite.

- The suite is **hermetic by construction**: it runs against the repo files
  and throwaway `$HOME` sandboxes only — never the live install, the running
  watcher daemon, real config or real credentials — so it is safe on every
  commit.
- The pre-commit hook runs the fast checks only — it sets
  `AGENTY_SKIP_WATCHER_SUITE=1` to skip the watcher behavior suite and the Go
  parity suites; the task-end gate runs everything in one command.
- Current checks:
  - **Syntax** — `bash -n` on every script in the repo.
  - **Executable bits** — all entry points executable.
  - **Secrets hygiene** — no credential-shaped strings in tracked files
    (`paca_*` keys, private keys, `sk-*`), and the real MCP allowlists
    (`config/mcp-keep*.json`) are never tracked.
  - **Installer/uninstaller functional tests** — full sandboxed round trip:
    copy-mode install seeds config and code, second run is idempotent (no new
    backups), `--link` mode symlinks at the repo, uninstall removes only
    repo links and keeps config.
  - **Live probe (optional)** — wrapper `--list-models` against the engine,
    SKIPs cleanly when no engine is reachable.
  - **Watcher behavior suite** — `tests/watcher.sh` (LOCA-10): hermetic
    integration scenarios for the task-rotation watcher (spawn gating, board
    reads, handoff/done-marker rotation, zombie/stuck/stall reclaim, pause,
    `--status`), run as part of this suite so the task-end gate covers
    watcher behavior.
  - **Go port parity (LOCA-24)** — two differential harnesses against the
    bash oracle: `tests/go-status-parity.sh` (watcher daemon, fixtures A–G,
    state writes and log lines compared byte-for-byte) and
    `tests/go-wrapper-parity.sh` (wrapper CLI vs `bin/agenty`, output
    parity). Both SKIP cleanly when no Go toolchain is reachable; both sit
    behind the same skip flag as the watcher suite, so the pre-commit hook
    stays fast.
- The minutes-long sections are the watcher suite and the two Go harnesses —
  the hook skips all three, keeping commits on the fast checks.
- New watchers (e.g. the maintenance watcher) add their checks to this
  suite, not to a separate parallel framework.

## Deploy — the end of every completed task

The framework's "latest version on the machine": after the merge, make the
running system the version `main` just became. Never deploy mid-iteration —
the deploy happens **once per task, at the Done gate**.

**The machine runs DEPLOYED COPIES of this repo (copy-mode install): the repo
is the source of truth, not the live system.** `install.sh` copies the
wrapper, the watcher and DESIGN.md into the XDG locations; updating the
machine is `./install.sh` + a watcher restart (steps 3–4 below). `--link`
mode (symlinks back into this repo) exists for development but is NOT the
machine's mode — do not switch to it without an explicit operator decision.
Check the wiring before editing anything. Since the LOCA-24 cutover the
machine runs a **single Go binary** (built from `go/cmd/agenty`); a
`watch.sh` still sitting at `~/.local/share/agenty/` is a bash-era leftover
that Go-mode installs retire with a backup:

```bash
ls -l ~/.local/bin/agenty ~/.local/share/agenty/watch.sh
```

Regular files → copy mode (normal): edit the repo, deploy at the end of each
task (step 3 below; `install.sh` rebuilds the Go binary). Symlinks into this
repo → link mode (dev): saved **bash** code is live immediately — `bash -n`
everything you touch, keep `main` green, and switch the machine back with
`./install.sh` when done. **Go sources are the exception:** the live binary
is a build artifact (`go/agenty`, git-ignored), so after editing Go code
re-run `./install.sh --link` to rebuild it.

1. **Gate** — `tests/smoke.sh` green, run once, clean, at the task end.
2. **Merge + bump** — per Git Flow (branch merged `--no-ff` into `main`;
   `VERSION` + `CHANGELOG.md` bumped and committed on the branch before the
   merge).
3. **Install** — `./install.sh` from the repo on `main`. Copy mode (the
   machine's mode) IS the deployment: replaced live files are backed up as
   `*.bak-pre-repo-*` before being overwritten. (In link mode the same run
   re-validates the symlinks — an idempotent no-op for bash code; it rebuilds
   `go/agenty` when Go sources are newer.) With a Go toolchain reachable
   (`$AGENTY_GO`, `go` on PATH, `~/.local/go/bin/go` or `/usr/local/go/bin/go`)
   install.sh builds the single binary and deploys it in place of
   `bin/agenty` + the watcher script, retiring the deployed `watch.sh` with a
   backup; identical rebuilds leave the live file untouched (no new backup).
   With no toolchain it falls back to deploying the bash code, with a warning.
   Both modes also (re-)set `core.hooksPath` and print the deployed version.
4. **Restart the watcher** — `systemctl --user restart agenty-watch`.
   The daemon loads its code at start; a restart is what makes it run the
   new watcher code. Sessions are unaffected (state is in files;
   `KillMode=process`). This is also the ONLY sanctioned mid-flight restart
   reason — a change that must go live immediately.
5. **Health checks** — all three, in order:
   - `systemctl --user is-active agenty-watch` → `active`
   - `agenty watch --status` → renders the decision table without error
   - `tail -n 30 ~/.local/state/agenty/watch.log` → no new errors
6. **Version check** — `cat VERSION` matches the top `CHANGELOG.md` entry.

If a health check fails: the task is NOT Done — record the failure in
`HANDOFF.md`, keep the task In Progress, and fix forward (do not roll the
repo back to a broken-merge state; `main` stays green or the merge is
reverted properly with a new commit).

## Git Flow (project specifics)

The branch mechanics — one branch per task 1:1, the version bump committed
before any push, the push order, deleting the merged remote branch — are
carried by the worker skills (step 3). The project's values:

- **Branches:** `main` — integration **and the source every deploy copies
  from** (this repo has no separate production branch); `feature/*` — all
  task work. Merge commit message: `Merge feature/<loca-n>-<slug> into main
  (LOCA-n)`. **Never bypass pre-commit hooks (`--no-verify`).** Because
  deployment copies from this tree, `main` must be green at all times: if a
  task is abandoned or fails mid-flight, the machine still runs the last
  deployed green version — never leave `main` broken.
- **Version source of truth:** the `VERSION` file (single source of truth),
  with the matching top `CHANGELOG.md` entry. `patch` for fixes/small work,
  `minor` for a meaningful feature; **`major` ONLY if the task states it**.
  Bump commit on the per-task branch before any merge: `chore: bump version
  to <x.y.z> (LOCA-n)`, with the release entry in the same commit.
- **Push:** remote `public` (github.com/stamenkrumov/agenty — the repo's git
  home; `main` tracks `public/main`; auth runs through the gh credential
  helper, never embed credentials in remote URLs) — push the per-task branch
  first, then `main`, then delete the merged remote branch.
- **Deploy:** from `main` (never from the feature branch), exactly once per
  task at the Done gate: `./install.sh` + `systemctl --user restart
  agenty-watch` — full mechanics in **Deploy**.
- **Health checks:** `systemctl --user is-active agenty-watch` → `active`;
  `agenty watch --status` renders the decision table without error;
  `tail -n 30 ~/.local/state/agenty/watch.log` → no new errors; `cat
  VERSION` matches the top `CHANGELOG.md` entry.

**Failure rules** — if the suite is red or a merge conflicts: do NOT
merge; the task stays In Progress; record the branch + failed step in
`HANDOFF.md`; the next session resumes the SAME branch. A BLOCKED task's
branch is kept (work preserved, pushed once a remote exists) but not merged.

## Ground rules & safety

- **No secrets in git.** Credentials (Paca API key, Doop auth token) live
  only in `~/.config/agenty/mcp-keep*.json`; the repo carries
  `config/mcp-keep.template.json` with `<REPLACE_ME>` placeholders. The
  smoke suite enforces this on every commit. Never copy the real file into
  the repo.
- **The commit hook runs the project's test suite** on every commit — here
  `.githooks/pre-commit` + `git config core.hooksPath` (installed by
  `install.sh`); a docs-only skip is allowed, a silent no-hook is not.
- **Idempotence is a hard requirement** for anything that touches the live
  layout: re-running must be a no-op (or a clean refresh), never a
  destructive surprise. Config is seeded only when missing and never
  overwritten; `install.sh` must stay re-runnable, and its systemd step is
  skipped gracefully when no user manager is reachable.
- **Comments explain why**, with dated incident notes when a line exists
  because of a past failure (the codebase convention).
- MCP artifacts (screenshots, design exports, read attachments) go into
  `.mcp/` at the repo root — git-ignored, never committed; evidence for a
  task is uploaded as a task attachment (flow above), then the local copy
  may be deleted.
- **The watcher daemon is a running service** (`systemctl --user
  agenty-watch`). Restart it only as part of a Deploy step or when a change
  must go live immediately; state lives in files, so a restart is safe — but
  do not restart mid-iteration.
- **This repo IS watcher-managed** (operator decision 2026-12-06, LOCA-6 /
  LOCA-9, `docs/ROADMAP.md` §4): it sits in `WATCH_SCAN_DIRS` +
  `paca-projects.json`, so the watcher pulls this board exactly like the
  sibling projects, and the watcher never rotates a session a human started
  by hand. The self-watch risk is mitigated by the copy-mode deploy
  boundary: the daemon runs deployed copies, so a bad repo edit cannot reach
  the running machinery before the gate suite approved it. Do NOT switch the
  machine to `--link` mode (repo tree live) without an explicit operator
  decision.
- **Project documentation must reflect the current project state.** README,
  design docs and guides describe what the system does today, not what it
  used to do; when a task changes behavior, update the affected docs in the
  same task, and treat a doc that contradicts the running system as a defect
  to fix. The framework states this in every worker prompt — it is general
  framework behavior for all agenty-managed projects (LOCA-95).
- **Writing for humans:** everything the user reads — Paca task titles and
  descriptions, task comments, review findings, summaries — is high-level
  first, plain language, with low-level terms (paths, IDs, commands) only
  where they carry useful information.
- **Maintenance tasks** (dependency/security/LTS work, filed by the agenty
  maintenance watcher) carry their own policy in the task description —
  stable-only targets, the autonomy boundary, the self-containment rule;
  work them through the normal loop.
- **Story-type tasks** follow the standing framework procedure (this repo's
  `docs/STORY-PROCEDURE.md`): plan document first, design before
  implementation, outcome tasks in dependency order, final verification task
  last.
- **Code review findings** on this repo become `Bug`/`Task` items on this
  same board (LOCA-n), fixed through the normal loop — review findings never
  stay as private chat notes.