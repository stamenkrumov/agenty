# Changelog

All notable changes to the local-claude framework.

The version lives in `VERSION` (single source of truth); the deploy step at
the end of every task makes the machine run exactly this version (see
CLAUDE.md → Deploy). Increment rules follow the sibling projects: `patch`
for fixes/small work, `minor` for a meaningful feature, `major` only when a
task explicitly states it.

## 0.1.2 — 2026-12-07

- **Smoke-suite hermeticity fix** (LOCA-12): the sandboxed
  installer/uninstaller tests could reach the real systemd user bus —
  `systemctl --user` prefers the inherited `DBUS_SESSION_BUS_ADDRESS` over
  the sandbox's empty `XDG_RUNTIME_DIR`, and a pre-commit gate run thereby
  stopped the live watcher (2026-12-07 11:54, rotation dead for every
  project until restarted by hand). Both sandboxes now scrub the variable;
  a new regression check asserts the bus is unreachable from inside the
  sandbox (red first via a read-only repro, green after).

## 0.1.1 — 2026-12-06

- **Copy-mode deploy restored** (operator request, LOCA-9): the repo is
  source-only again — the machine runs deployed copies, never the repo tree.
  `install.sh` is now mode-aware: a copy-mode run replaces leftover `--link`
  symlinks with real copies (backed up first); the old "already in place"
  check silently kept the repo tree live in copy mode. New smoke check
  covers the link→copy transition (red first, then green).
- **Watcher-managed** (LOCA-6 resolved = yes, LOCA-9): `~/work/local-claude`
  added to `WATCH_SCAN_DIRS` + `paca-projects.json` (repo seed and live
  config), priority pinned; Sprint 1 created and the prepared backlog
  activated into Todo so watcher sessions can implement it.
- Docs: CLAUDE.md / README / ROADMAP synced to copy-mode deployment and
  watcher management.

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