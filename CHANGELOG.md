# Changelog

All notable changes to the local-claude framework.

The version lives in `VERSION` (single source of truth); the deploy step at
the end of every task makes the machine run exactly this version (see
CLAUDE.md → Deploy). Increment rules follow the sibling projects: `patch`
for fixes/small work, `minor` for a meaningful feature, `major` only when a
task explicitly states it.

## 0.1.0 — 2026-12-06

- **Initial packaging.** The wrapper and the task-rotation watcher imported
  into git as the source of truth; modular layout (`bin/`, `watchers/`,
  `templates/`, `config/`, `systemd/`, `docs/`).
- **`install.sh`** (copy / `--link` modes; idempotent; config seeded only
  when missing; secret files never installed; systemd step skipped gracefully
  when no user manager is reachable) and **`uninstall.sh`**.
- **Live cutover**: the installed framework now runs from this repo in link
  mode; originals backed up as `*.bak-pre-repo-*`.
- **Verification pipeline**: `tests/smoke.sh` (syntax, executable bits,
  secrets hygiene, sandboxed installer/uninstaller functional tests, optional
  live-engine probe) and `.githooks/pre-commit` running it on every commit
  (docs-only commits skip).
- **CLAUDE.md**: git flow, TDD, verification pipeline, end-of-task deploy
  rules, board workflow, handoff protocol — aligned with the sibling
  watcher-managed projects.
- **Docs**: DESIGN.md, the standalone-distribution plan, ROADMAP.md;
  `watchers/maintenance/` design sketch for the planned idle security/LTS
  watcher.