# Roadmap

Where the framework is going. Status legend: **planned** (agreed, not started),
**idea** (operator's note, needs design + sign-off), **future** (on the horizon).

## 1. Idle maintenance watcher — idea (operator, 2026-12-06)

A **separate watcher** that uses the machine's idle time: when the
task-rotation watcher has no project with live work, a maintenance pass runs
that (a) scans the stack for vulnerabilities and (b) checks whether the
components are on current LTS versions, so the box stays secure and
up-to-date without stealing GPU/CPU from agent sessions.

Full design sketch, open questions and proposed safety rails:
**`watchers/maintenance/README.md`**. Status: **idea recorded, not
implemented** — needs operator sign-off on scope before code.

## 2. Housekeeping — planned

- **Git remote + backup** for this repo (Bitbucket, same pattern as the other
  project repos). Until then the repo exists only on this box (LOCA-5).
- **Config-as-code decision**: `watch.conf` and `paca-projects.json` are seeded
  from the repo but live machine-local. Decide whether they should become
  symlinks (fully reproducible box) or stay seeded copies (safer against a bad
  commit breaking a running watcher).
- **Engineering-ruleset generalization** (LOCA-7): extract the workflow /
  TDD / verification-gate / git-flow / deploy rules from this repo's
  CLAUDE.md into a shared skeleton (`templates/CLAUDE.skeleton.md`, per
  PLAN-standalone-distribution.md §5) and apply it to every watcher-managed
  project — vodoravno, value-screener, zasmeni and future ones — keeping each
  project's stack-specific details. Every project's commit hook should run its
  test suite, the way `.githooks/pre-commit` runs `tests/smoke.sh` here.

## 3. Tool-agnostic adapters — future

From `docs/PLAN-standalone-distribution.md` (§5): make the core free of
concrete tool names by routing the three capability slots (board / browser /
design) through `adapters/<tool>/` directories and placeholder-rendered
prompts, selected by a `tools.toml`. Swapping Paca for another board tool
would become a one-line config change. This repo's layout already leaves room
for an `adapters/` directory; nothing is implemented yet.

## 4. Self-watch policy — decision needed

Should the task-rotation watcher also work on **this** repo's tasks (i.e. add
`~/work/local-claude` to `WATCH_SCAN_DIRS` + `paca-projects.json`)? The risk:
the watcher would edit, commit and rotate the very code it runs from — a bad
edit breaks the rotation machinery mid-flight. Current default: **no** — this
repo is maintained by human-driven sessions; tasks are tracked on the board
for visibility only. Needs an explicit operator decision (LOCA-6).

## Done in v0 (2026-12-06)

- Repo initialized: wrapper + task-rotation watcher imported verbatim from
  the live install; modular layout (`watchers/`, `templates/`, `config/`,
  `systemd/`, `docs/`).
- `install.sh` (copy + `--link` modes, idempotent, config-seed-only-when-
  missing, secret files never installed, systemd step skipped gracefully
  without a user bus) and `uninstall.sh`.
- Live install cut over to the repo via `install.sh --link` (originals backed
  up as `*.bak-pre-repo-*`).
- Roadmap + maintenance-watcher design sketch recorded.
- Verification pipeline: `tests/smoke.sh` (hermetic — syntax, executable
  bits, secrets hygiene, sandboxed installer/uninstaller round trip, optional
  live-engine probe) + `.githooks/pre-commit` running it on every commit
  (docs-only commits skip).
- Engineering rules written down: dedicated `CLAUDE.md` (workflow, TDD,
  board protocol, handoff, git flow, end-of-task deploy) + `VERSION` /
  `CHANGELOG.md` discipline.
- Paca project **local-claude** created (project id `7090e5c4…`), tasks
  LOCA-1…LOCA-7 for visibility; `Blocked` lane added to match the sibling
  boards.