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
  project repos). Until then the repo exists only on this box.
- **Config-as-code decision**: `watch.conf` and `paca-projects.json` are seeded
  from the repo but live machine-local. Decide whether they should become
  symlinks (fully reproducible box) or stay seeded copies (safer against a bad
  commit breaking a running watcher).
- **Smoke checks**: a `tests/smoke.sh` running `bash -n` over every script,
  `local-claude --list-models`, `local-claude watch --status`, and
  `install.sh --dry-run` against a throwaway `$HOME` — run before commits that
  touch `bin/` or `watchers/`.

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
for visibility only. Needs an explicit operator decision (tracked as a task
on the local-claude Paca project).

## Done in v0 (2026-12-06)

- Repo initialized: wrapper + task-rotation watcher imported verbatim from
  the live install; modular layout (`watchers/`, `templates/`, `config/`,
  `systemd/`, `docs/`).
- `install.sh` (copy + `--link` modes, idempotent, config-seed-only-when-
  missing, secret files never installed) and `uninstall.sh`.
- Live install cut over to the repo via `install.sh --link` (originals backed
  up as `*.bak-pre-repo-*`).
- Roadmap + maintenance-watcher design sketch recorded.