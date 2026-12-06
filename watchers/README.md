# Watchers

One directory per watcher. Each contains its entry script(s), a README, and
whatever it needs (prompts, conf examples). `install.sh` maps each watcher's
entry script into the live layout; systemd user units or timers live in
`../systemd/`.

| Watcher | Entry | Status |
|---|---|---|
| `task-rotation/` | `watch.sh` → installed as `~/.local/share/local-claude/watch.sh`, run by `local-claude watch` and the `local-claude-watch.service` unit | **live** |
| `maintenance/` | — (design sketch only) | **planned** — idle-time security scan + LTS update checks |

## Conventions every watcher inherits

These come from `../docs/DESIGN.md` (the authoritative runtime design); a new
watcher should follow them unless it deliberately deviates and says so in its
README:

- **The watcher never does board work itself.** It reads state (tmux, markers,
  vLLM metrics) and acts on sessions; task selection, comments and status
  changes belong to the worker sessions it spawns. (A maintenance watcher that
  only *reports* findings is the planned exception — see its README.)
- **Never rotate a session a human is attached to** (unless an explicit opt-in
  knob is set). Human presence wins.
- **State is per-project files**, not a database:
  `~/.local/state/local-claude/<watcher>/…` plus a `flock` lock; the log is
  `~/.local/state/local-claude/<watcher>.log`.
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