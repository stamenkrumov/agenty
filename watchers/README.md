# Watchers

One directory per watcher. Each contains its entry script(s), a README, and
whatever it needs (prompts, conf examples). `install.sh` maps each watcher's
entry script into the live layout; systemd user units or timers live in
`../systemd/`.

| Watcher | Entry | Status |
|---|---|---|
| `task-rotation/` | `watch.sh` → installed as `~/.local/share/agenty/watch.sh`, run by `agenty watch` and the `agenty-watch.service` unit | **live** |
| `maintenance/` | — (design sketch only) | **planned** — idle-time security scan + LTS update checks |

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