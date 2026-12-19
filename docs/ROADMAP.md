# Roadmap

Where the framework is going. Status legend: **planned** (agreed, not started),
**designed** (design complete, awaiting implementation), **idea** (operator's
note, needs design + sign-off), **future** (on the horizon).

## 1. Dependency-maintenance watcher — designed (LOCA-3; operator redirect 2026-12-07)

A **separate watcher** that keeps the **developed projects'** technology
stacks up to date — gradle/npm/pip dependency updates and vulnerability
patches — **not** the box's infrastructure. It runs on a regular cadence
(**hourly by default since LOCA-119**, period configurable via
`MAINT_ON_CALENDAR`) in time slots with no other product work, and turns its findings
into Paca tasks in a **dedicated maintenance sprint** per project board, so
product sprints stay clean; updates are then implemented by that project's
ordinary worker sessions, with major breaking changes required to be
planned more carefully per the rules.

Full design: **`watchers/maintenance/README.md`**. Status: **design revised
2026-12-07 (LOCA-3)** per the operator's redirect (LOCA-3 comment
`aba1d878`) — supersedes the earlier infrastructure-focused sketch (OS
security updates, LTS currency and image scans are out of scope).
Implementation (LOCA-4) awaits operator activation.

## 2. Housekeeping — planned

- **Git remote + backup** for this repo (Bitbucket, same pattern as the other
  project repos). Until then the repo exists only on this box (LOCA-5).
- **Config-as-code decision**: `watch.conf` and `paca-projects.json` are seeded
  from the repo but live machine-local. Decide whether they should become
  symlinks (fully reproducible box) or stay seeded copies (safer against a bad
  commit breaking a running watcher).
- **Engineering-ruleset generalization** (LOCA-7): extract the workflow /
  TDD / verification-gate / git-flow / deploy rules from this repo's
  CLAUDE.md into a shared skeleton (`templates/CLAUDE.skeleton.md`, per
  PLAN-standalone-distribution.md §5) and apply it to every watcher-managed
  project — vodoravno, value-screener, zasmeni and future ones — keeping each
  project's stack-specific details. Every project's commit hook should run its
  test suite, the way `.githooks/pre-commit` runs `tests/smoke.sh` here.
  **Done (0.2.0):** skeleton landed with a smoke check guarding its
  universal sections; applied to vodoravno (merged `develop`), zasmeni
  (merged `develop`, plus a new `.githooks/pre-commit` running its Gradle
  build — the hook-wiring standard, docs-only commits skip) and
  value-screener (merged `master`: the canonical MCP-first board workflow
  replaced the raw-API/`paca.sh` section, keeping the Screeto project
  facts; Deploy + Ground-rules sections added; the obsolete "no Blocked
  status" workaround retired — the board's Blocked status exists since
  2026-10-03). Future projects get the standard from day one via the
  skeleton.
  **Re-cut (LOCA-159, 2026-12-19):** the skeleton's common process prose
  (board workflow, sprint model, per-task loop, handoff behavior, branch
  mechanics, verification discipline) moved out to the skills catalog, which
  is now the single source of truth for process rules; the skeleton keeps
  only the project-specific half the skills read (board pins, commands,
  conventions, gate, git-flow values, deploy mechanics, release procedure),
  so every skill reference into a project's CLAUDE.md still resolves without
  a skill or prompt re-cut. vodoravno's CLAUDE.md was migrated as the worked
  example (develop `af3e4d70`); projects still carrying the pre-LOCA-159
  process sections re-align on their next touch — the duplicated prose only
  drifts.

## 3. Tool-agnostic adapters — future

From `docs/PLAN-standalone-distribution.md` (§5): make the core free of
concrete tool names by routing the three capability slots (board / browser /
design) through `adapters/<tool>/` directories and placeholder-rendered
prompts, selected by a `tools.toml`. Swapping Paca for another board tool
would become a one-line config change. This repo's layout already leaves room
for an `adapters/` directory; nothing is implemented yet.

## 4. Self-watch policy — DECIDED (2026-12-06): yes, watcher-managed

The operator decided the task-rotation watcher also works on **this** repo's
board: `~/work/agenty` is in `WATCH_SCAN_DIRS` + `paca-projects.json`
(priority pinned), and Sprint 1 activates the prepared backlog tasks
(LOCA-6 resolved; implemented by LOCA-9). The original risk — the watcher
editing and rotating the very code it runs from — is mitigated by the
**copy-mode deploy boundary**: the machine runs deployed copies of this repo,
so a bad repo edit cannot reach the running machinery until the gate suite is
green and a deploy actually happens. Remaining rule: never switch the machine
to `--link` mode (repo tree live) without an explicit operator decision.

## 5. Language migration — researched, awaiting operator sign-off (LOCA-23)

Full research: **`docs/RESEARCH-language-migration.md`** (2026-12-08).
Evaluated Go, Rust, Zig, Nim, Crystal and JVM/.NET-native AOT options
against the framework's real workload (tmux process control, JSON
state, vLLM metrics polling, CLI + daemon) and the task's requirements
(typesafe / compiled / cross-platform / long-term support / easier
maintenance). **Recommendation: Go** — stdlib covers the whole external
footprint, cross-compiles to dependency-free static binaries
(linux/arm64, linux/amd64, darwin), strongest support story among the
lightweight options; Rust is the runner-up where maximum typesafety
outweighs iteration speed. The doc also records the honest limit:
cross-platform reach is bounded by the tmux/systemd coupling, not by the
language — and sketches a phased, wire-compatible, reversible migration.
Implementation awaits operator activation.

## 6. Web UI — designed (story LOCA-62)

A browser face over the **whole experience**: monitor the agents' state and
steer them when needed, reachable on the network (`agenty ui`, default
`0.0.0.0:8421` behind a TLS-or-opt-in guard) with the settings panel's
OS-credential sign-in, and the panel's screens folded into it under
Settings — `agenty panel` itself stays a separate, localhost-first command.

Full design: **`docs/PLAN-web-ui.md`**; frames in the doop canvas "agenty —
settings panel" (`MgQy45lKWS`), page "Web UI (LOCA-62)" (frames 24–28).
Status: **implemented 2026-12-15** — the five outcome tasks landed in
dependency order (server + access LOCA-87 / 0.42.0, monitoring API LOCA-88 /
0.43.0, steering API LOCA-89 / 0.44.0, shell + Dashboard/Sessions/Activity
LOCA-90 / 0.45.0, settings folded in LOCA-91 / 0.46.0) with the docs task
LOCA-92; the verification task (LOCA-93) parks in Blocked until the outcomes
land, and the Watcher & daemon operational screen (doop frame 27, LOCA-94)
awaits activation. Access guide: **`docs/WEB-UI.md`**; runtime design:
`docs/DESIGN.md` §17.

## 7. Framework-level notifications — story complete (LOCA-123, v0.64.0–0.67.0)

The machine speaks up about what needs a human instead of the operator
watching for it. Story planned in LOCA-123: **one event stream**
(`~/.local/state/agenty/events.log`, one JSON line per notable event),
**two delivery channels** (in-tab browser notifications and SMTP mail),
**one settings screen** over a shared filter list. Full plan:
**`docs/PLAN-notifications.md`**; frames in the doop canvas "agenty —
settings panel", page "Notifications (LOCA-123)" (frames 40–42). Runtime
design: **`docs/DESIGN.md` §18**; access guide: **`docs/WEB-UI.md`**.

**Landed, outcome by outcome:** LOCA-124 (0.64.0) the stream and its
config — the emitter with nine fixed-severity kinds, 1 MiB rotation into
one backup, the `notify.conf` gate (seeded from the template at mode
0600, never overwritten — an unconfigured machine grows nothing), the
engine transition tracker, the CLI (`agenty notify emit|tail|kinds`), the
events and config API behind the panel/UI auth, the `deploy.failed` hook
in `install.sh`, and the hermetic `tests/notify.sh`. LOCA-125 (0.65.0)
the Notifications settings screen — the two channels and the shared
filter list in one place, over the existing conf face. LOCA-126 (0.66.0)
the browser channel — in-tab delivery through a service worker, a
one-press opt-in that is the only permission ask, the filter governing
what a tab shows. LOCA-127 (0.67.0) the email channel — SMTP with an
explicit security choice, the write-only password, one audit line per
send in `watch.log`. LOCA-128 verified the story end to end on the
deployed system (real events through a sandboxed HOME, both channels
against a localhost sink and an open tab, restart persistence, credential
hygiene) and corrected this entry, which still described the story as
open — 0.67.1.

## Done in v0 (2026-12-06)

- Repo initialized: wrapper + task-rotation watcher imported verbatim from
  the live install; modular layout (`watchers/`, `templates/`, `config/`,
  `systemd/`, `docs/`).
- `install.sh` (copy + `--link` modes, idempotent, config-seed-only-when-
  missing, secret files never installed, systemd step skipped gracefully
  without a user bus) and `uninstall.sh`.
- Live install cut over to the repo via `install.sh --link` (originals backed
  up as `*.bak-pre-repo-*`).
- Roadmap + maintenance-watcher design sketch recorded.
- Verification pipeline: `tests/smoke.sh` (hermetic — syntax, executable
  bits, secrets hygiene, sandboxed installer/uninstaller round trip, optional
  live-engine probe) + `.githooks/pre-commit` running it on every commit
  (docs-only commits skip).
- Engineering rules written down: dedicated `CLAUDE.md` (workflow, TDD,
  board protocol, handoff, git flow, end-of-task deploy) + `VERSION` /
  `CHANGELOG.md` discipline.
- Paca project **agenty** created (project id `7090e5c4…`), tasks
  LOCA-1…LOCA-7 for visibility; `Blocked` lane added to match the sibling
  boards.

## Done in 0.1.1 (2026-12-06)

- **Watcher init for this repo** (LOCA-6 resolved = yes, LOCA-9): scan dirs
  + board map updated (repo seed template and live config), priority
  pinned; Sprint 1 created and the prepared backlog (LOCA-3/4/5/7)
  activated into Todo so watcher sessions can implement it.
- **Copy-mode deploy restored** (LOCA-9): the repo is source-only again —
  `~/.local/bin/agenty` and friends are deployed copies. `install.sh`
  is mode-aware: a copy-mode run replaces leftover `--link` symlinks with
  real copies (backed up first); the old "already in place" check silently
  kept the repo tree live. New smoke check covers the link→copy transition
  (written red first, then green).

## Custom watchers — shipped (story LOCA-48; outcomes LOCA-54…57, v0.22.0–0.25.0)

A **third, user-defined watcher tier** (`docs/PLAN-custom-watchers.md`): routines
users define — their prompt, their timing — run by one generic engine
(`agenty watchers`) on an every-minute systemd timer. Definitions are plain files
in `~/.config/agenty/watchers.d/` (`<name>.conf` + `<name>.prompt.md`), so no new
config format; the framework ships none — the installer seeds the dir empty and
users add their own. Two faces author the same definitions — the CLI
(`agenty watchers add|edit|remove|list|status|run`) and the panel's **Custom
watchers** screen — through one shared validator; every spawn passes the rotation
watcher's guard chain (engine probe, memory guard, live-session cap, retry pace)
and carries the `.agenty-custom-<name>` marker namespace the rotation scan
ignores. Outcome order: LOCA-54 engine, LOCA-55 CLI authoring face, LOCA-56 panel
API + screen, LOCA-57 systemd timer wiring + user guide (this release — the half
that makes the feature live on the machine). Full guide:
`watchers/README.md` § "Custom watchers".