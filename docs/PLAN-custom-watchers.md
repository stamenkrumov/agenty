# Plan — Custom watchers (LOCA-48)

Story: *Allow users to add more custom watchers* — users define their own
unattended agent routines (their prompt, their timing), reachable from both
the CLI and the settings panel. This document is the source for the outcome
breakdown (§9) and the doop design (§8); per `docs/STORY-PROCEDURE.md` the
design precedes any implementation task.

## 1. Problem

The framework ships exactly two watchers, both hard-coded:

- **task-rotation** (`watch.sh`) — pulls board work into tmux sessions; its
  prompt logic, board rules and cooldowns are the framework's own.
- **maintenance** (`maintenance.sh`) — weekly dependency/LTS scan; its
  checks and finding shape are the framework's own.

A user who wants any other recurring agent behaviour — "every evening, read
the changelogs of the three repos I follow and file findings", "every Monday
08:00, audit disk usage and report" — has to build it outside the framework:
hand-rolled cron + tmux, with none of the conventions every built-in watcher
inherits (dry-run and status views, per-watcher state + flock, cooldowns,
graceful kill, logs, memory guard, engine probe). Nothing in the settings
panel or the CLI knows such a routine exists.

The story asks for a **third, user-defined tier**: custom watchers with their
own prompts and timing config, configurable from the CLI and from the UI.

## 2. Concept — definitions in, sessions out

A **custom watcher** is one declarative definition: a name, a prompt file, a
schedule, and a small set of behaviour knobs. A single generic **runner
engine** reads every definition and runs the ones that are due: it spawns a
plain agent session (tmux + the `agenty` wrapper, the same spawn machinery
the rotation watcher uses) carrying the user's prompt, records what it did,
and enforces the conventions. The engine never does the watcher's *work* —
that is the spawned session's job, exactly as the rotation watcher's rule
says: the watcher reads state and acts on sessions; the work happens in the
session.

Two faces configure the same definitions:

- **CLI** — `agenty watchers list|add|edit|remove|run|status` (a Go-only
  subcommand family, like `agenty panel` and `agenty tools`: the bash oracle
  gains nothing and the parity harnesses keep ignoring it).
- **Panel** — a new **Custom watchers** screen behind the existing session
  auth, driven by `/api/watchers*` endpoints that write the same files the
  CLI writes (atomic write + `*.bak-pre-panel-*` backup, the panel's
  contract).

Scheduling is a systemd **user timer firing every minute** that invokes
`agenty watchers check-due` (oneshot) — the maintenance watcher's shape
(timer → oneshot), not a new daemon. A missed fire is harmless by design:
due-ness is computed from each watcher's state file, so the next minute's
fire still sees a watcher that is overdue.

## 3. Definition format — `watchers.d/`

`~/.config/agenty/watchers.d/<name>.conf` — one KEY=VALUE file per watcher,
parsed by the same conf engine as `watch.conf` (so panel edits stay
line-preserving and the CLI writes what the engine reads), plus
`~/.config/agenty/watchers.d/<name>.prompt.md` — the full prompt text,
whole-file, like `prompt-*.md`. The directory is seeded empty by the
installer; definitions are always user-created (the framework ships none —
`task-rotation` and `maintenance` stay code, not data).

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

Name rules: slug `^[a-z0-9][a-z0-9-]{1,62}$`; reserved: `task-rotation`,
`maintenance`, `watchers`. The name is the filename stem — there is no
`NAME` key to drift from it.

**First fire.** A watcher with no state never runs "immediately because it
was added": its first fire is the next scheduled time, so a `daily 04:00`
watcher added at 14:00 waits until tomorrow 04:00. `agenty watchers run
<name>` is the explicit immediate path (and the `--dry-run` of it is how a
user tests a definition without spawning).

## 4. The runner engine — `agenty watchers`

One engine package in `go/cmd/agenty`, definitions as data, no per-watcher
code. Subcommands:

- `check-due` — the timer-driven entry: for every enabled definition, compute
  due-ness from its state file, then for each due one: engine probe → memory
  guard → live-session cap → spawn. Skips are logged with the reason and
  pace the retry (`RETRY_MIN`), never spin.
- `list` — name, schedule, enabled, last run, next due, live sessions.
- `status [name]` — read-only: state file, live pane ids, log tail pointer.
- `run <name> [--dry-run]` — run now, bypassing the schedule but never the
  guards (probe, mem, cap); `--dry-run` decides and logs, acts on nothing.
- `add` / `edit` / `remove` — the authoring face (§5).

**Spawn.** Reuses the rotation watcher's path: `runAgenty`-style launch of
the wrapper in the definition's `DIR` with the prompt file, honouring
`WATCH_NEW_SESSION_MODE` semantics (headless `-p` passes the prompt as an
argument; interactive types it into the REPL after the settle waits — the
same `spawnInteractive` guards). Session markers use the **`.agenty-custom-
<name>`** namespace so a custom session is never mistaken for a project
session by the rotation watcher's scan (a smoke check pins this — §11).
The engine probes engine reachability before spawning (a dead engine means
skip + retry pace, never a queued pile), applies the same `MemAvailable`
guard as rotation spawns, and records the spawned session in the state file.

**State and conventions.** Per-watcher files under
`~/.local/state/agenty/watchers/`: `<name>.json` (last_run, last_attempt,
last_spawn, live sessions, last error) plus a `flock` lock per run and
`<name>.log` — the watchers/README.md conventions verbatim: dry-run and
status on every decision path, cooldowns on everything that can churn,
graceful-first kill (C-c, grace, then hard kill), Nice=19/CPUWeight=10 and a
MemoryMax on the unit so a long pass cannot starve the box.

## 5. CLI config face

- `agenty watchers add <name> --dir <dir> --schedule <spec>` — validates
  name/schedule, creates the `.conf` and the prompt. Prompt text comes from
  `--prompt-file <f>`, stdin (`--prompt -`), or `$EDITOR`; **non-TTY never
  prompts** (the setup wizard's guard): a scripted `add` without a prompt
  source is refused with the usage line, exit 0-safe.
- `agenty watchers edit <name>` — `$EDITOR` on the conf (or
  `--set KEY=VALUE`), revalidating on save; `remove <name>` — refuses an
  unknown name, deletes conf + prompt, keeps the state file for audit.
- `list` / `status` / `run --dry-run` — the read/verify face from §4.

## 6. Panel / GUI config face

New endpoints, all behind `requireAuth` + `jsonGuard` (the panel's existing
session and LOCA-32 localhost-first guards carry over untouched):

- `GET /api/watchers` — every definition with its state (live sessions,
  last run, next due, enabled).
- `POST /api/watchers` — create (name, schedule, dir, prompt text, knobs);
  refuses an invalid name/schedule or a `DIR` that does not exist, before
  anything is written.
- `GET/PUT/DELETE /api/watchers/<name>` — read / edit / delete one
  definition; edits write through the panel's atomic + backup helpers and
  re-run the same validation the CLI runs (one validator, both faces).
- `POST /api/watchers/<name>/run` — run once now (dry-run flag honoured).

New webui screen **Custom watchers** (`uiScreens` allowlist + a sidebar
NavItem with a new additive clock glyph — the LOCA-46 precedent for growing
NavItem): a stat row (defined / enabled / live now / last error), the
watcher list as rows (name, schedule badge, enabled toggle, last run, Run /
Edit / Remove actions), and an Add card (name, schedule, dir, prompt
textarea). Built against the doop frames named in §8.

## 7. Install wiring

- `systemd/agenty-custom.service` — oneshot, `ExecStart=<bin> watchers
  check-due`, Nice=19, CPUWeight=10, MemoryMax, no `[Install]` (started only
  by the timer or by hand — the maintenance service's pattern).
- `systemd/agenty-custom.timer` — every minute (`OnCalendar=*-*-* *:*:00`),
  `Persistent=false` (a missed fire is absorbed by due-ness, §2).
- `install.sh` — creates `~/.config/agenty/watchers.d/` empty (never seeds
  definitions), installs + enables the timer with the existing maintenance
  unit's enable logic; `uninstall.sh` disables the timer. The Go binary
  already carries the engine — no new deploy mapping beyond the units.

## 8. Design (doop)

Design produced before implementation, per the framework rule. Canvas
**"agenty — settings panel"** (`MgQy45lKWS`), matching the established
panel design language (same tokens, sidebar and card components as the
twelve existing frames):

- **13 · Custom watchers — panel** — the GUI screen: sidebar with the new
  nav item, stat row, the watcher list (rows with schedule badge, enabled
  toggle, last run, Run/Edit/Remove), the Add-a-watcher card.
- **14 · Custom watchers — CLI** — terminal walkthrough: `list` table,
  `add` with schedule + prompt entry, `run --dry-run`, `status`.
- **15 · Custom watchers — run flow** — the timer → check-due → per-definition
  decision path (due? → probe → mem guard → live cap → spawn), with the
  refusal paths as FlowBoxes.

The component system grows additively with the screens: a **clock glyph on
NavItem** (a new enum value — the 50 existing instances are untouched, the
same way LOCA-46 added the wizard glyph) and a **WatcherRow** component for
the list rows. The frames are the design reference for the implementation
tasks below and are named again in the story's resolution comment.

## 9. Outcome breakdown (→ paca tasks, this sprint's Todo lane)

Dependency order = task-number order = pull order. Each task lands with its
smoke checks in the same commit (TDD), per repo convention.

| task | outcome | scope | depends on |
|---|---|---|---|
| LOCA-54 | **custom watcher engine core** | `watchers.d` definition format + conf/prompt parsing; `agenty watchers` subcommand skeleton (`check-due`, `list`, `status`, `run --dry-run`); due computation (interval + daily/weekly); state files + flock; spawn via the rotation path with `.agenty-custom-` markers; engine probe, mem guard, live cap, retry pace; smoke checks (sandbox: definition round-trip, bad name/schedule refused, empty `watchers.d` no-op, rotation watcher ignores custom markers) | — |
| LOCA-55 | **CLI authoring face** | `add` / `edit` / `remove` with the shared validator; prompt from file/stdin/`$EDITOR`; non-TTY guard; `run` honours guards; smoke checks (add→edit→remove round trip, non-TTY add refused without a prompt source, dry-run writes nothing) | LOCA-54 |
| LOCA-56 | **panel API + Custom watchers screen** | `/api/watchers*` endpoints (auth-gated, atomic writes + backups, one validator with the CLI); new screen built against doop frames 13–15; NavItem clock glyph + WatcherRow component; checks in `tests/panel.sh` (auth gate, create→list→run→delete round trip, invalid values refused) | LOCA-54, LOCA-55 |
| LOCA-57 | **systemd wiring + user guide** | `agenty-custom.{service,timer}` units; install.sh seeds `watchers.d/` empty + enables the timer, uninstall disables it; `watchers/README.md` user section + example definition; ROADMAP entry; smoke checks (sandboxed installer round trip, `check-due` clean no-op with the timer disabled) | LOCA-54 |
| LOCA-58 | **final verification** | end-to-end in a sandbox HOME: CLI-created watcher fires via `check-due`, panel edits the same definition, dry-run/status views agree, refusals hold from both faces; design frames 13–15 match the shipped screens; full gate suite once | LOCA-54…57 |

Task **LOCA-58** carries the lifecycle rule from the story procedure: at its
first verification run, if any outcome task is still open, it posts the
outstanding list once on itself and moves to **Blocked**; it is re-run once
the outcomes land and may then reach Done. It is never marked Done while
outcome tasks remain open. All five sit in the active sprint's Todo lane in
task-number order, which is the watcher's pull order.

## 10. Non-goals (v1)

- **No setup-wizard step.** The wizard (LOCA-46 chain, LOCA-49…53) guides
  first-run configuration; custom watchers are an ongoing settings area with
  their own screen and CLI. A wizard integration, if ever wanted, is a
  follow-up story.
- **No cron parser.** Durations and daily/weekly times cover the operator's
  examples; a full cron expression is a later extension of `SCHEDULE`, not
  a v1 dependency.
- **Custom watchers do not rotate or touch each other's sessions.** The
  engine only spawns and time-kills its own sessions; board work, task
  selection and comments belong to the sessions themselves.

## 11. Risks / open questions

- **Marker namespace collision.** A custom session whose `DIR` is a scanned
  repo must not be picked up as a project session by the rotation watcher.
  Mitigation: the `.agenty-custom-<name>` marker namespace + a smoke check
  that the rotation scan ignores it (LOCA-54's acceptance criteria name it).
- **Prompt is user-authored — so is the blast radius.** A custom watcher
  runs with the user's own engine credentials and its prompt's authority.
  The engine adds no privileges (it spawns, never edits code or the board);
  the panel/CLI refuse secrets-shaped content in prompts? No — prompts are
  plain text like `prompt-*.md`; the rule stays: secrets never enter the
  repo, and `watchers.d/` is config dir, mode-checked like the rest.
- **Timer every minute = 1440 wakeups/day.** Each fire is a tiny oneshot
  (read definitions, compare timestamps, exit) — the maintenance watcher's
  idle-gate reasoning applies even harder here; if the box is loaded, the
  fire is cheap. If this ever matters, the timer can back off to 5 minutes
  without a design change (due-ness is state-based, §2).
- **Concurrency between faces.** CLI `add` and a panel save racing on the
  same name: both validate, both write atomically; last writer wins with a
  backup — same contract as every other panel-edited file. The per-watcher
  flock covers runs, not authoring; authoring races are accepted at the
  panel's existing contract level.
- **`DIR` lifecycle.** A definition whose `DIR` disappears between add and
  fire: the spawn fails, the state records the error, the watcher retries at
  the retry pace and surfaces the error in `list`/`status` and the panel
  row — it never deletes the definition.