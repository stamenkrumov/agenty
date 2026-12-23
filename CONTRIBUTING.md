# Contributing to agenty

Thanks for your interest in improving agenty! This guide covers what you need
to get a development environment running, how to verify your changes, and the
process every change follows.

agenty is a framework for running local LLM coding agents: a wrapper that
opens tmux-hosted agent-CLI sessions against a local vLLM engine, plus a
watcher daemon that rotates those sessions around a task board. The
[README](README.md) is the best overview of what the system does today; this
guide is about changing it.

## Development environment

- **Linux** with `systemd` user services — the watcher and its companions run
  as `systemctl --user` units.
- **bash** — the scripts are bash with `set -euo pipefail` (one legacy script
  deliberately keeps the older error handling; the code says why).
- **git** — `install.sh` sets `core.hooksPath` to `.githooks/`, so the
  verification gate runs on every commit once you install.
- **tmux** — the wrapper hosts agent sessions in tmux panes.
- **Go toolchain (optional)** — `install.sh` builds a single Go binary from
  `go/cmd/agenty` when one is reachable (`$AGENTY_GO`, `go` on PATH,
  `~/.local/go/bin/go` or `/usr/local/go/bin/go`) and deploys it in place of
  the bash scripts. Without a toolchain it deploys the bash code as a
  fallback; both modes work, and the Go binary is what a Go-mode machine
  runs.

## Getting started

```bash
git clone https://github.com/stamenkrumov/agenty.git
cd agenty
./install.sh --dry-run   # preview the deploy plan, change nothing
./install.sh              # deploy (copy mode; backs up replaced files)
```

`install.sh` deploys the code to the XDG locations
(`~/.local/{bin,share,state}/agenty`) and seeds `~/.config/agenty/` — but
only when a file is missing; a live config is never overwritten. The MCP
allowlist (`~/.config/agenty/mcp-keep.json`) carries API keys and is **never**
installed from the repo: fill in
`config/mcp-keep.template.json` by hand on a fresh box. Board integration
needs a reachable Paca board (`PACA_API_KEY` + `PACA_API_URL`); the doop
design tools are optional.

Verify the install:

```bash
agenty watch --status               # the watcher decision table (read-only)
systemctl --user status agenty-watch
```

## The verification gate

`tests/smoke.sh` is the single verification gate. It is **hermetic by
construction**: every check runs against the repo files and throwaway `$HOME`
sandboxes — never the live install, the running watcher daemon, real config
or real credentials. It needs no secrets and no network (the one optional
live-engine probe SKIPs cleanly when no engine is reachable), so it is safe to
run on every commit.

```bash
bash tests/smoke.sh    # the full gate: syntax, secrets hygiene, installer
                       # round trips, watcher behavior, Go parity harnesses
```

The pre-commit hook runs the fast checks on every commit — the watcher
behavior suite and the Go parity harnesses are skipped there via
`AGENTY_SKIP_WATCHER_SUITE=1` to keep commits fast. The full suite runs once
at the end of every change, and must be green before the merge.

**New behavior lands with a check** (TDD): write the check in
`tests/smoke.sh` first, watch it fail, then implement until it passes. A
check that passes against a broken implementation is a bug in the check.

## The change process

Every change — human or agent — follows the same short flow:

1. **One branch per change**: `feature/<short-slug>` from `main`.
2. **Conventional commits** (`feat:`, `fix:`, `chore:`, `docs:`), carrying
   the task reference in the message.
3. **Version bump**: the `VERSION` file and the top `CHANGELOG.md` entry —
   `patch` for fixes and small work, `minor` for meaningful features. The
   bump commits on the branch before any push.
4. **Gate green**, then merge with `--no-ff` into `main`. Never bypass the
   hook (`--no-verify`); `main` must be green at all times, because the
   machine deploys from it.
5. **Deploy**: `./install.sh` + `systemctl --user restart agenty-watch`, then
   the health checks — `agenty watch --status` renders without error, the
   watcher log shows no new errors, and `cat VERSION` matches the top
   `CHANGELOG.md` entry.

That is the shape of the flow, not the whole policy: the full internal rules
(the task-board workflow, the per-task loop and its Done gate, the deploy
mechanics, the version rules) live in the project's `AGENTS.md` — the engineering rules the
agenty-managed agent sessions follow — and in the skills they compose.

## Project documentation

- `docs/` holds the design docs, plans and guides; the README's
  **Repository layout** section maps the tree.
- `docs/STORY-PROCEDURE.md` — the procedure for larger, multi-session
  stories: plan document first, design before implementation, outcome tasks
  in dependency order, final verification task last.
- `docs/DESIGN.md` — the authoritative watcher runtime design.

## Code of conduct and security

Participation in this project is governed by the [Code of
Conduct](CODE_OF_CONDUCT.md). Please report security vulnerabilities
privately — see [SECURITY.md](SECURITY.md); never file them as public issues.

## License

By submitting a contribution, you agree that it is licensed under the
[Apache License, Version 2.0](LICENSE), the license this project ships under.