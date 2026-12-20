# agenty — Development Guide

The source of truth for the agenty framework: the wrapper that opens
tmux-hosted Claude Code sessions against the local vLLM model, and the
watcher daemon that rotates those sessions around the Paca boards. Plain
bash + tmux + systemd user services; no container, no database.

**The machine runs DEPLOYED COPIES of this repo (copy-mode install): the repo
is the source of truth, not the live system.** `install.sh` copies the
wrapper, the watcher and DESIGN.md into the XDG locations; updating the
machine is `./install.sh` + a watcher restart (Deploy section). `--link` mode
(symlinks back into this repo) exists for development but is NOT the
machine's mode — do not switch to it without an explicit operator decision.
Check the wiring before editing anything. Since the LOCA-24 cutover the
machine runs a **single Go binary** (built from `go/cmd/agenty`); a
`watch.sh` still sitting at `~/.local/share/agenty/` is a bash-era leftover
that Go-mode installs retire with a backup:

```bash
ls -l ~/.local/bin/agenty ~/.local/share/agenty/watch.sh
```

Regular files → copy mode (normal): edit the repo, deploy at the end of each
task per the Deploy section (`install.sh` rebuilds the Go binary). Symlinks
into this repo → link mode (dev): saved **bash** code is live immediately —
`bash -n` everything you touch, keep `main` green, and switch the machine
back with `./install.sh` when done. **Go sources are the exception:** the
live binary is a build artifact (`go/agenty`, git-ignored), so after editing
Go code re-run `./install.sh --link` to rebuild it.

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
LOCA-5; it was `~/work/local-claude` before the move), with the repo backed
up to its Bitbucket remote `stamenkrumov/agenty`.

## Workflow

1. **Plan** — create a todo list before starting any task.
2. **TDD** — write the failing check first, then the minimal implementation
   that passes it. For this repo the "test" is usually a new check in
   `tests/smoke.sh` (see Verification pipeline): a behavior change lands
   together with the smoke check that proves it — red before, green after.
3. **Verify** — during iteration, run the checks relevant to what you touched
   (`bash -n <script>` for a quick syntax pass, `tests/smoke.sh` for the
   whole gate). The **gate** verification is the full `tests/smoke.sh` suite
   run clean **exactly once, at the end of the task** — a targeted green run
   is never a substitute for the gate. The pre-commit hook runs the same
   suite on every commit as a safety net; it does not replace the gate.
4. **Commit** — Conventional commits: `feat|fix|docs|refactor|test|chore:
   description`. NEVER bypass hooks (`--no-verify`) — if the hook fails, fix
   the underlying issue.
5. **Merge & Deploy** — per-task branch → `--no-ff` merge into `main` →
   deploy so the machine runs the new version (Deploy section below).
6. **Long commands** — run them FOREGROUND with a generous Bash timeout; if
   one must go to the background, wait for it in ONE blocking call — never
   repeated `sleep; tail` polling turns (each is a full-context round trip on
   the local model). The smoke suite takes seconds, so this rarely bites.
7. **Never stop mid-task** — a session that adopted a task keeps working
   until it reaches its **Done gate** or a legitimate **Blocked** parking
   (see the board workflow below). Ending the turn is allowed ONLY at a task
   boundary (task Done + `HANDOFF.md` rewritten, or queue exhausted +
   `.agenty-done` written) or mid-task AFTER `HANDOFF.md` is refreshed
   with the exact in-flight state.

**Story-type tasks** (and anything the operator flags as a larger story)
follow the standing procedure in `docs/STORY-PROCEDURE.md` (LOCA-39): plan
document under `docs/` first, doop design before any implementation, outcome
tasks created in the active sprint's Todo lane in dependency order, and a
final verification task (created last) that parks itself in Blocked at its
first run while outcome tasks remain open. This shape is the default — it is
never restated per task.

## Design Tool — doop

The design tool of this framework is **doop**, a multiplayer design-canvas MCP
server (replaced penpot on 2026-12-07, LOCA-13; never present or use penpot as
a live tool). Whenever a task involves design work — UI screens, visuals,
mockups, wireframes, design files — use the doop MCP tools to produce or update
the design **before implementing** it, and treat the resulting design as the
reference for the implementation.

## Paca Board Workflow (tasks → fix → done)

Use the `paca` MCP server (`PACA_API_URL=http://127.0.0.1:8002`, project
pinned as above). Lanes: `Backlog → Todo → In Progress → Blocked → Done`.

Status IDs (**cross-check only** — confirm against `list_task_statuses` at
boot and use the live values; if the live result disagrees, the live result
wins and this list is stale — say so in one line): Backlog
`81bbd98f-e3d0-4606-afdd-99c0819fbf1e`, Todo
`d2034a04-4899-433f-b918-159cdb91cb52`, In Progress
`3570fdef-79bf-4e3d-928b-0eef7e002186`, Blocked
`6d165cb1-92c3-4c07-b322-6786341fa9e5`, Done
`c82d3c08-6ea3-4aa1-b908-63a57d2b5333`. Task types: Story
`c28a2867-a73f-44cf-bf26-0f6d7e0db21b`, Task `d4284ee4-666d-487c-934f-ee5801cf93c6`.

**Sprint model — watcher-managed since 2026-12-06 (operator decision,
LOCA-6/LOCA-9; see `docs/ROADMAP.md` §4).** This repo is in `WATCH_SCAN_DIRS`
+ `paca-projects.json`, so the watcher pulls this board exactly like the
sibling projects. Prepared tasks live in the product **Backlog** until
activated; **Sprint 1** is the first active sprint. Worker rule (sibling
projects, unchanged): pull only from active (non-completed) sprints, newest
first — In Progress lane before Todo, highest importance (priority) first, then oldest by date — and never from the product backlog. Activating work (moving a task
into the newest active sprint) is the operator's step. The watcher never
rotates a session a human started by hand (external/manual sessions are
left alone).

**Board queries — verify every status ID against this session's
`list_task_statuses` output.** A `list_tasks` call filtered by a `statusId`
that does not exist returns `success: true` with an **empty** item list —
indistinguishable from a genuinely empty lane — so a remembered or
hand-typed UUID silently reads as "nothing to do" (this exact failure parked
a top-priority project in vodoravno on 2026-10-23). Copy status UUIDs
verbatim from the live output; never invent or reuse them from memory. Keep
the boot call budget tight: `list_task_statuses` once, then per-lane
queries with `pageSize ≤ 20`; never dump the whole project.

**One task at a time, strictly sequential.** Pick exactly one task, move it
to `In Progress` **immediately upon adopting it** (before reproducing or
inspecting), see it through to the Done gate, mark it Done — then pick the
next. **The board IS the handover marker:** whatever sits in `In Progress`
is the in-flight task and persists across sessions; leave the board
accurate at every session end.

**Blocked lane — the parked, non-workable state.** A task that genuinely
cannot progress *right now* for a reason that will not be resolved by
re-attempting — a human decision, a missing external dependency, absent
input/credential, or an ambiguous request — is parked in `Blocked`, never
left in `In Progress`. When parking: (1) post the specific blocking question
as a comment **once**; (2) move to `Blocked`; (3) in a later session do not
re-investigate it or re-post the same question — that rule covers a task
STILL in `Blocked` with no human answer since the park: a human who comments
an answer, or moves the task back to a workable lane, has acted — read the
thread (`list_task_activities`), find the decision, do the work; never
re-park a task a human returned; (4) proceed to the next
workable task or treat the queue as exhausted. Never unilaterally mark a
`Blocked` task Done. (A genuinely-blocked task left in `In Progress` is the
root cause of the watcher's rotation loop — each rotated session
re-adopts it and rewrites `HANDOFF.md`.)

**Per-task loop** (all MCP tools take `projectId`):

0. Plan — todo list for the task's steps before touching code.
1. Read: `get_task_by_number(taskNumber)` — and read the task's comment
   thread (`list_task_activities` on it): the description is a snapshot; a
   human may have answered a parked question or left a decision in the
   comments, and the thread wins over the description.
2. `update_task(taskId, statusId=In Progress)` immediately upon adopting.
3. Implement (TDD; repo conventions below) — targeted runs during iteration,
   then **one** clean full `tests/smoke.sh` gate run at the end.
4. Git flow: per-task branch, version bump, merge `--no-ff` into `main`
   (Git Flow section), then **Deploy**.
5. Verify the deployed state (Deploy section health checks).
6. Comment the outcome: `add_task_comment(taskId, content)` — what changed /
   how verified + commit.
7. `update_task(taskId, statusId=Done)` — only when the **Done gate** holds:
   implementation complete, gate suite green at the task end, committed,
   merged into `main`, deployed and health-checked, comment posted.
8. Handoff — rewrite `HANDOFF.md` per the protocol below; if the queue is
   exhausted, delete `HANDOFF.md`, write `.agenty-done` and exit with
   `/exit`.

**Code review findings** on this repo become `Bug`/`Task` items on this same
board (LOCA-n), fixed through the normal loop — review findings never stay
as private chat notes.

## Session handoff protocol (`HANDOFF.md`)

`HANDOFF.md` (repo root, gitignored) is the between-sessions memory: what is
in flight, what is queued, and how to resume without re-deriving anything.
Rewrite it **after every completed task** (not on token pressure), with:

- **Current task** — LOCA number, title, lane, and the exact next step.
- **Branch / HEAD** — the per-task branch and its last commit, so a resumed
  session checks out the SAME branch and never creates a new one.
- **Queue** — the remaining work list in pull order (or "exhausted").
- **Environment** — install mode (`--link` vs copy), watcher service state,
  anything a fresh session must know (paused lanes, pending decisions).
- **Verification state** — whether the gate suite has been run clean for the
  current task yet.

**Closing a session with no work left** (watcher rule, apply whenever this
repo becomes watcher-managed): delete `HANDOFF.md`, write the
`.agenty-done` marker, and exit with `/exit` — never park on a bare
"ending turn" message.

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
systemctl --user status agenty-watch
tail -f ~/.local/state/agenty/watch.log
cat VERSION                              # framework version (single source of truth)
```

## Verification pipeline & Test Quality

The pipeline is `tests/smoke.sh` — one suite, three roles: per-commit safety
net (pre-commit hook), iteration tool, and the authoritative task-end gate.
The hook runs the fast checks only — it sets
`AGENTY_SKIP_WATCHER_SUITE=1` to skip the watcher behavior suite and the Go
parity suites; the task-end gate runs everything in one command.
It is **hermetic by construction**: it runs against the repo files and
throwaway `$HOME` sandboxes only — never the live install, the running
watcher daemon, real config or real credentials — so it is safe on every
commit. Current checks:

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
  `--status`), run as part of this suite so the task-end gate covers watcher
  behavior.
- **Go port parity (LOCA-24)** — two differential harnesses against the bash
  oracle: `tests/go-status-parity.sh` (watcher daemon, fixtures A–G, state
  writes and log lines compared byte-for-byte) and
  `tests/go-wrapper-parity.sh` (wrapper CLI vs `bin/agenty`, output parity).
  Both SKIP cleanly when no Go toolchain is reachable; both sit behind the
  same skip flag as the watcher suite, so the pre-commit hook stays fast.
  The minutes-long sections are the watcher suite and the two Go harnesses —
  the hook skips all three (see above), keeping commits on the fast checks.

Test quality rules (sibling-project standard):

- A check must **fail when the behavior it guards is broken** — a smoke check
  that passes against a broken implementation is a bug in the check.
- Every new behavior, script or install step lands **together with** its
  smoke check (TDD: red first, then implementation, then green).
- The suite must stay hermetic and fast (seconds). Anything requiring a live
  daemon, real HOME or network goes behind an optional probe that SKIPs.
- New watchers (e.g. the maintenance watcher) add their checks to this suite,
  not to a separate parallel framework.

## Code Conventions (bash)

- New scripts: `#!/usr/bin/env bash` + `set -euo pipefail`. **Exception:**
  `watchers/task-rotation/watch.sh` predates that and uses `set -u` on
  purpose — it must survive individual command failures; do not "modernize"
  its error handling casually.
- **Idempotence is a hard requirement** for anything that touches the live
  layout: re-running must be a no-op (or a clean refresh), never a
  destructive surprise.
- Config is seeded only when missing and never overwritten; secrets never
  enter the repo — tracked templates carry `<REPLACE_ME:...>` placeholders.
- Comments explain **why**, with dated incident notes when a line exists
  because of a past failure (the codebase convention).
- systemd user units use specifiers (`%h` = home) for portability; inline
  comments after a value are NOT allowed in unit files — put them on their
  own line.

## Git Flow

Branches: `main` — integration **and the source every deploy copies from**;
`feature/*` — all task work. **Never bypass pre-commit hooks
(`--no-verify`).** Because deployment copies from this tree, `main` must be
green at all times: if a task is abandoned or fails mid-flight, the machine
still runs the last deployed green version — never leave `main` broken.

### Every task (the worker's per-task branch flow)

One branch per task, 1:1 — never work two tasks on one branch, never start a
task on `main`, never start a task on a previous task's branch.

1. **Gate** — working tree clean (only gitignored session files:
   `HANDOFF.md`, `.agenty-*`, `.mcp/`).
2. **Branch** — `git checkout -b feature/<loca-n>-<slug> main` (e.g.
   `feature/loca-7-engineering-ruleset`). A task being **resumed** (In
   Progress lane / `HANDOFF.md` Branch line) instead checks out its
   EXISTING branch and never creates a new one.
3. **Implement** — TDD loop; all commits on the per-task branch; the
   pre-commit hook runs the smoke suite on each.
4. **Version bump** — `VERSION` file (single source of truth), incremented
   per the rule in `CHANGELOG.md`: `patch` for fixes/small work, `minor` for
   a meaningful feature; **`major` ONLY if the task states it**. Commit on
   the per-task branch BEFORE any merge: `chore: bump version to <x.y.z>
   (LOCA-n)`. Add the release entry to `CHANGELOG.md` in the same bump
   commit.
5. **Merge** — `git checkout main && git merge --no-ff feature/<loca-n>-<slug>
   -m "Merge feature/<loca-n>-<slug> into main (LOCA-n)"`, then delete the
   branch (`git branch -d`).
6. **Push** — until a git remote exists (tracked by LOCA-5), merges stay
   local; once LOCA-5 lands, the sibling-project order applies: push the
   per-task branch first, then `main`, then delete the remote branch.
7. **Deploy** — per the Deploy section below, from `main`, exactly once, at
   the Done gate.

**Done gate (extended)** — a task is Done only when its branch is committed,
merged `--no-ff` into `main`, version bumped, and the machine is deployed
and health-checked at that version.

**Failure rules** — if the suite is red or a merge conflicts: do NOT merge;
the task stays In Progress; record the branch + failed step in `HANDOFF.md`;
the next session resumes the SAME branch. A BLOCKED task's branch is kept
(work preserved, pushed once a remote exists) but not merged.

## Deploy — the end of every completed task

The framework's "latest version on the machine": after the merge, make the
running system the version `main` just became. Never deploy mid-iteration —
the deploy happens **once per task, at the Done gate**.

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

## Ground rules & safety

- **No secrets in git.** Credentials (Paca API key, Doop auth token) live only
  in `~/.config/agenty/mcp-keep*.json`; the repo carries
  `config/mcp-keep.template.json` with `<REPLACE_ME>` placeholders. The smoke
  suite enforces this on every commit. Never copy the real file into the repo.
- **The watcher daemon is a running service** (`systemctl --user
  agenty-watch`). Restart it only as part of a Deploy step or when a
  change must go live immediately; state lives in files, so a restart is
  safe — but do not restart mid-iteration.
- **This repo IS watcher-managed** (operator decision 2026-12-06, LOCA-6 /
  LOCA-9, `docs/ROADMAP.md` §4). The self-watch risk is mitigated by the
  copy-mode deploy boundary: the daemon runs deployed copies, so a bad repo
  edit cannot reach the running machinery before the gate suite approved it.
  Do NOT switch the machine to `--link` mode (repo tree live) without an
  explicit operator decision.
- **`install.sh` must stay re-runnable**; config files are seeded only when
  missing and never overwritten; the systemd step is skipped gracefully when
  no user manager is reachable.
- Writing for humans: everything the user reads — Paca task titles and
  descriptions, task comments, review findings, summaries — is high-level
  first, plain language, with low-level terms (paths, IDs, commands) only
  where they carry useful information.
- **Project documentation must reflect the current project state.** README,
  design docs and guides describe what the system does today, not what it
  used to do; when a task changes behavior, update the affected docs in the
  same task, and treat a doc that contradicts the running system as a defect
  to fix. The framework states this in every worker prompt — it is general
  framework behavior for all agenty-managed projects (LOCA-95).