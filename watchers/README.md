# Watchers

One directory per watcher. Each contains its entry script(s), a README, and
whatever it needs (prompts, conf examples). `install.sh` maps each watcher's
entry script into the live layout; systemd user units or timers live in
`../systemd/`.

| Watcher | Entry | Status |
|---|---|---|
| `task-rotation/` | `watch.sh` → installed as `~/.local/share/agenty/watch.sh`, run by `agenty watch` and the `agenty-watch.service` unit | **live** |
| `maintenance/` | — (design sketch only) | **planned** — idle-time security scan + LTS update checks |

A third tier — **custom watchers** — has no directory here: its definitions are
user-created under `~/.config/agenty/watchers.d/` and run by the generic engine.
See **Custom watchers** below.

## Conventions every watcher inherits

These come from `../docs/DESIGN.md` (the authoritative runtime design); a new
watcher should follow them unless it deliberately deviates and says so in its
README:

- **The watcher never does board work itself.** It reads state (tmux, markers,
  vLLM metrics) and acts on sessions; task selection, comments and status
  changes belong to the worker sessions it spawns. Two deliberate exceptions,
  each an operator decision documented in its code:
  - **Autopark churn guard** (rotation watcher, 2026-12-08): after
    `WATCH_AUTOPARK_STREAK` consecutive deferral rotations with **no repo
    progress** (git HEAD + working-tree fingerprint, session files filtered),
    the watcher parks the project's single In Progress task to the Blocked
    lane with one audit comment — ending the kill/respawn loop a gated worker
    would otherwise run forever — and a timed valve (`WATCH_AUTOPARK_RETRY`,
    doubling per park, capped) returns it to Todo so false positives
    self-heal. It never guesses: an unmapped project, an API failure or an
    ambiguous lane (zero or several In Progress tasks) means no park.
  - **Maintenance watcher**: files dependency findings as tasks — see its
    README.
- **Never rotate a session a human is attached to** (unless an explicit opt-in
  knob is set). Human presence wins.
- **State is per-project files**, not a database:
  `~/.local/state/agenty/<watcher>/…` plus a `flock` lock; the log is
  `~/.local/state/agenty/<watcher>.log`.
- **Every decision path has a dry-run and a status view** (`--dry-run`,
  `--status`) — read-only, no state writes, no log spam.
- **Graceful first**: `C-c` to the pane, grace period, then hard kill.
- **Cooldowns on everything that can churn** (rotations, spawns, backoffs) —
  an empty queue must never spin a loop.

## Adding a watcher

1. `mkdir watchers/<name>`; add the entry script (bash, `set -euo pipefail`
   for new code) and a README explaining trigger, actions, state, and
   escape hatches.
2. Add the deploy mapping to `install.sh` (source path → live path).
3. Add a systemd user unit in `systemd/` (daemon) or a timer (periodic job).
4. Document it in `../README.md` and `../docs/ROADMAP.md` (move the roadmap
   entry to "Done" when it ships).

## Custom watchers — user-defined routines

The third watcher tier (`docs/PLAN-custom-watchers.md`): routines **you** define
— your prompt, your timing — run by one generic engine (`agenty watchers`) on an
every-minute systemd timer (`agenty-custom.timer`). The framework ships **no**
definitions; `install.sh` only creates the empty definition dir
`~/.config/agenty/watchers.d/`. Everything else is yours, from the CLI or the
panel's **Custom watchers** screen. A custom watcher inherits every convention
above — dry-run + status on every decision path, per-watcher state + flock,
cooldowns, graceful-first kill, and Nice=19 / CPUWeight=10 / MemoryMax on its
unit.

### A definition

One file per watcher under `~/.config/agenty/watchers.d/`:

- `<name>.conf` — KEY=VALUE, the same conf engine as `watch.conf`;
- `<name>.prompt.md` — the full prompt text, whole-file.

The name is the filename stem (a slug `^[a-z0-9][a-z0-9-]{1,62}$`) — there is no
`NAME` key to drift from it. Reserved names: `task-rotation`, `maintenance`,
`watchers`.

| key | meaning | default |
|---|---|---|
| `ENABLED` | `1`/`0` — a disabled watcher is listed but never fired | `1` |
| `SCHEDULE` | a duration (`30m`, `6h`, `2d`) or `daily HH:MM` / `weekly DAY HH:MM` (DAY = Sun…Sat) | required |
| `PROMPT` | prompt file, relative to the definition dir | `<name>.prompt.md` |
| `DIR` | working directory of the spawned session (must exist; absolute) | required |
| `MODEL` | engine model override for the session | wrapper default |
| `TIMEOUT_MIN` | wall-clock cap per session; past it, graceful C-c → kill (`0` = uncapped) | `0` |
| `MAX_LIVE` | concurrent live sessions this watcher may hold | `1` |
| `RETRY_MIN` | minutes between attempts when a run was skipped (engine down, mem guard) | `30` |

### First fire

A watcher with no state never runs "immediately because it was added": its first
fire is the next **scheduled** time, so a `daily 04:00` watcher added at 14:00
waits until tomorrow 04:00. The every-minute timer only picks the attempt —
due-ness comes from each watcher's state file. To act on a definition now, use
the explicit immediate path: `agenty watchers run <name> --dry-run` decides and
logs without spawning, then `agenty watchers run <name>` runs it (guards still
apply).

### One example

`~/.config/agenty/watchers.d/changelog-scan.conf`:

```ini
SCHEDULE=daily 09:00
DIR=/home/you/work/notes
TIMEOUT_MIN=45
```

`~/.config/agenty/watchers.d/changelog-scan.prompt.md`:

```text
Read the changelogs listed in repos.txt, file any notable upstream changes as
findings, and summarise them in a short report.
```

### The CLI

```text
agenty watchers list                     # name, schedule, enabled, last run, next due, live
agenty watchers add nightly \
    --dir ~/work/notes --schedule "daily 04:00" \
    --prompt-file ~/notes/nightly.prompt.md
agenty watchers run nightly --dry-run     # decide without spawning
agenty watchers run nightly              # run now (schedule bypassed, guards intact)
agenty watchers status nightly           # state, live panes, log tail (read-only)
agenty watchers edit nightly --set MAX_LIVE=2
agenty watchers remove nightly           # delete conf + prompt; state kept for audit
```

A scripted `add`/`edit` never prompts: give the prompt with `--prompt-file <f>`
or `--prompt -` (stdin), or run on a terminal for `$EDITOR`. Sessions the engine
spawns carry the `.agenty-custom-<name>` marker namespace, so the rotation
watcher's scan never adopts them, and every spawn passes the same guard chain
rotation uses — engine probe, memory guard, live-session cap, retry pace.