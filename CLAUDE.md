# CLAUDE.md — local-claude repository

## What this repo is

The source of truth for the local-claude framework: the wrapper that opens
tmux-hosted Claude Code sessions against the local vLLM model, and the
watcher daemon that rotates those sessions around the Paca boards. Plain
bash + tmux + systemd user services; no container, no database.

## Before editing anything — check the live wiring

```bash
ls -l ~/.local/bin/local-claude ~/.local/share/local-claude/watch.sh
```

If they are **symlinks into this repo** (install mode `--link`), then saving
an edit changes the running system immediately. Treat every edit as a
production change: `bash -n` the script, commit only green, and verify with
`local-claude watch --status` plus a tail of
`~/.local/state/local-claude/watch.log`. If they are plain files, the repo is
a staging copy — re-run `./install.sh` to deploy changes.

## Ground rules

- **No secrets in git.** Credentials (Paca API key, Penpot password) live only
  in `~/.config/local-claude/mcp-keep*.json`; the repo carries
  `config/mcp-keep.template.json` with `<REPLACE_ME>` placeholders. Never copy
  the real file into the repo.
- **Shell style:** new scripts use `#!/usr/bin/env bash` + `set -euo pipefail`.
  `watchers/task-rotation/watch.sh` predates that (uses `set -u` on purpose —
  it must survive individual command failures); do not "modernize" its error
  handling casually.
- **Idempotence:** `install.sh` must stay re-runnable; config files are seeded
  only when missing and never overwritten.
- **The watcher daemon is a running service** (`systemctl --user
  local-claude-watch`). Restarting it mid-flight is allowed (state is in
  files) but only do it when a change must go live immediately; otherwise the
  next natural restart picks it up.
- **Never add this repo to `WATCH_SCAN_DIRS` / `paca-projects.json`** without
  an explicit operator decision — the watcher must not edit and rotate the
  code it runs from (see `docs/ROADMAP.md` §4).

## Board workflow

Tasks for this repo are tracked in the Paca project **local-claude**
(create a task when you start work; handoff protocol as usual: rewrite
`HANDOFF.md` after a completed task, write `.local-claude-done` when the
queue is empty). This repo currently has no active sprint convention — tasks
sit in the backlog until the operator schedules them.

## Verifying changes

```bash
bash -n bin/local-claude watchers/task-rotation/watch.sh install.sh uninstall.sh
local-claude --list-models        # wrapper still talks to the engine
local-claude watch --status       # watcher decision table (read-only)
./install.sh --dry-run            # installer plan is still sane
```