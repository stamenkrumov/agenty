# agenty

A small framework for running Claude Code sessions against the local vLLM
model on this machine, and for keeping the work moving without a human at
the keyboard. Two pieces:

- **The wrapper (`agenty`)** — run it from any project directory and it
  picks the model the local engine serves, opens (or re-attaches to) one tmux
  session per project, and keeps every session lean enough for a single-GPU
  box: trimmed tool list, MCP allowlist, context-window caps derived from the
  model's real limits.
- **The watcher (`agenty watch`)** — a small daemon that rotates those
  sessions around the Paca boards. When a worker session finishes a task it
  leaves a handoff note and the watcher starts a fresh session for the next
  one; when a project has no live session and the engine has a free slot, the
  watcher pulls the next task from the project's active sprint. It also
  recovers sessions that died mid-turn.

Everything is plain bash + tmux + systemd user services — no container, no
database. **This repo is the source of truth**: `install.sh` deploys the
pieces into the standard XDG locations as real copies — the machine always
runs deployed copies, never the repo tree. (`--link` mode, which symlinks the
live paths back into the repo, exists for development; it is not the
machine's mode.)

## Quick start

```bash
./install.sh --dry-run     # see exactly what would change
./install.sh                # deploy (copy mode; backs up anything replaced)
./install.sh --link          # development mode: live paths become symlinks
                             # to this repo — edits here take effect at once
```

Then:

```bash
cd ~/work/any-project
agenty                # attach to (or start) this project's session
agenty --list         # list open sessions and pick one to resume
agenty watch --status # read-only view of what the watcher is doing
```

The watcher daemon runs as a systemd user service:

```bash
systemctl --user status agenty-watch
```

## Web UI (`agenty ui`)

A browser face over the whole experience: what is running, what the
watcher decided, and steering (pause / resume / rotate / stop on the
Sessions screen; spawn and the daemon's pass / restart ride the same
API, with their dedicated screen pending — LOCA-94) — with the settings
panel's screens folded in under one sign-in. **OFF by default**: the default bind is a network
bind, so enabling the service is a deliberate opt-in, and the bind guard
is fail closed — a non-loopback bind starts only with a TLS pair
(`UI_TLS_CERT` / `UI_TLS_KEY`) or `UI_ALLOW_INSECURE=1`, otherwise it
refuses naming both knobs, and every non-loopback start logs a loud
warning. Sign-in is the machine's OS account through PAM; sessions are
in-memory (a restart signs everyone out); every steering action is
audit-logged to `watch.log` with the acting user. `agenty watch --status`
stays the decision oracle and `agenty panel` stays a separate,
localhost-first command.

```bash
AGENTY_ENABLE_UI=1 ./install.sh   # seeds + enables agenty-ui.service
systemctl --user start agenty-ui
# knobs: ~/.config/agenty/ui.conf — UI_BIND, UI_PORT (8421), UI_SESSION_MINUTES,
#        UI_TLS_CERT/UI_TLS_KEY, UI_ALLOW_INSECURE (file > env > defaults)
```

**Read `docs/WEB-UI.md` before exposing the port**: TLS setup, the
firewall expectation (the bind guard protects the process, the firewall
protects the port — never expose 8421 to the public internet), and what
`UI_ALLOW_INSECURE=1` exposes in plain terms (your machine password
crosses the network in cleartext at sign-in).

## Repository layout

```
bin/agenty                  the wrapper (session entry point)
bin/collect-tool-catalog    tool-catalog collector (LOCA-42; the command
                                  `agenty tools refresh` runs it)
watchers/
  task-rotation/watch.sh          the rotation daemon (installed as
                                  ~/.local/share/agenty/watch.sh)
  maintenance/                    planned: idle-time security/update watcher
                                  (design sketch only — no code yet)
adapters/                     the tool registry (LOCA-41) — one dir per tool
                              id: meta.json (id/category/mcp-server/required)
                              + rules.md (the prompt-rendered tool prose)
templates/
  prompt-continue.md              worker prompt: resume from HANDOFF.md
  prompt-pull.md                  worker prompt: pull the next board task
  watch.conf.example              default WATCH_* knobs
config/
  paca-projects.json              project directory → Paca project mapping
  tools.json                      categorized pluggable-tools config (LOCA-40;
                                  seeded to ~/.config/agenty/, never overwrite)
  tool-catalog.json              curated BROWSING catalog of MCP tools
                                  (LOCA-42; never feeds resolution)
  MUTATION-SUSPENDED.md          operator policy note referenced by prompts
  mcp-keep.template.json          MCP allowlist template — placeholders only;
                                  the real file with API keys stays out of git
systemd/agenty-watch.service
systemd/agenty-panel.service    settings-panel unit (opt-in:
                                AGENTY_ENABLE_PANEL=1 — default OFF)
systemd/agenty-ui.service       web-UI unit (opt-in: AGENTY_ENABLE_UI=1 —
                                default OFF; the bind guard refuses a
                                network bind without TLS or the opt-in)
tests/smoke.sh                    the verification gate — hermetic suite that
                                  the pre-commit hook runs on every commit
.githooks/pre-commit              commit hook: runs the gate (docs-only skip)
docs/
  DESIGN.md                       watcher runtime design (authoritative)
  WEB-UI.md                       web-UI access guide — TLS, firewall,
                                  the insecure opt-in (LOCA-92)
  PLAN-web-ui.md                   the web-UI story plan (LOCA-62)
  PLAN-pluggable-tools.md         the pluggable-tools story plan (LOCA-39)
  TOOL-CATALOG.md                 the catalog: browse, refresh, curation pass
  PLAN-standalone-distribution.md the packaging/tool-agnostic plan (future)
  ROADMAP.md                      next features, incl. the maintenance watcher
CLAUDE.md                         the engineering rules for agent sessions
                                  (workflow, TDD, git flow, deploy)
VERSION / CHANGELOG.md            framework version — single source of truth
install.sh / uninstall.sh
```

## Where things live at runtime

| Thing | Location |
|---|---|
| Wrapper command | `~/.local/bin/agenty` |
| Watcher daemon | `~/.local/share/agenty/watch.sh` |
| Tool adapters registry + tool catalog + collector (LOCA-41/42) | `~/.local/share/agenty/adapters/`, `~/.local/share/agenty/tool-catalog.json`, `~/.local/bin/collect-tool-catalog` |
| Catalog overlay (local, written by `agenty tools refresh`) | `~/.config/agenty/tool-catalog.local.json` |
| Machine config (knobs, prompts, board map, MCP allowlist) | `~/.config/agenty/` |
| Watcher state + log | `~/.local/state/agenty/` |
| Per-project markers (`HANDOFF.md`, `.agenty-done`, session marker) | inside each project repo, git-ignored there |

`install.sh` **seeds config only when the file is missing** — a live config is
never overwritten. Secret-bearing files (`mcp-keep*.json`) are never installed
from this repo; fill in `config/mcp-keep.template.json` by hand on a fresh box.

## Adding a new feature

The framework is deliberately modular — one directory per watcher, one file
per template:

1. **New watcher** → `watchers/<name>/` with its entry script and a README.
   Wire it into `install.sh` (deploy mapping) and give it a systemd unit or
   timer. See `watchers/README.md` for the runtime conventions every watcher
   inherits (state under `~/.local/state/`, never kill attached sessions, …).
2. **New worker behavior** → templates in `templates/`; the watcher seeds them
   into `~/.config/agenty/`.
3. **Wrapper knobs** → `bin/agenty` reads `AGENTY_*` env vars;
   document new ones in its header comment.

Whatever you add, the rules in `CLAUDE.md` apply: TDD (new behavior lands
with a new check in `tests/smoke.sh`), the suite green at the task-end
gate, the per-task branch flow, and the deploy step at the end — so the
machine always runs the latest merged version.

Planned work lives in `docs/ROADMAP.md` — including the operator's idea for an
**idle maintenance watcher** that scans for vulnerabilities and proposes LTS
stack updates whenever the task-rotation watcher has nothing to do.

## Ground rules

- Never commit secrets. Credentials live in `~/.config/agenty/` only —
  the smoke suite scans every tracked file for credential-shaped strings on
  each commit.
- Every commit runs the verification gate (`.githooks/pre-commit` →
  `tests/smoke.sh`); never bypass with `--no-verify`.
- The machine runs deployed copies: after merging to `main`, deploy with
  `./install.sh` + `systemctl --user restart agenty-watch` (see
  CLAUDE.md → Deploy), then verify with `agenty watch --status`.
  In `--link` mode (development), saving an edit here edits the running
  system — check `git status` and `bash -n` before committing.
- This repo's Paca board (LOCA tasks) is watcher-managed like the sibling
  projects — worker sessions implement the active sprint (LOCA-9).
- The watcher never does board work itself and never rotates a session a human
  is attached to (full rules in `docs/DESIGN.md`).