# Plan — Configuration wizard (LOCA-46)

**Status:** plan for operator review; implementation lands through the outcome
tasks it breaks into (see §9). **Author:** worker session, 2026-12-12.
**Grounds:** LOCA-46 story text; `install.sh` config-seeding steps; the
credential placeholders in `config/mcp-keep.template.json`; the panel's
existing config-write API (`go/cmd/agenty/panel_config.go`, LOCA-30) and its
six webui screens (`go/cmd/agenty/panel_ui.go`); `docs/STORY-PROCEDURE.md`.

## 1. Problem

Getting the framework from "installed" to "running and working" is a manual,
error-prone scavenger hunt for a new end user. `install.sh` deploys the code
and seeds templates that are only when missing, but several values a healthy
system needs must then be filled in **by hand**:

- the Paca API key and agent id, and the Doop token — `<REPLACE_ME>`
  placeholders in `~/.config/agenty/mcp-keep*.json` (the smoke suite forbids
  the real file from ever entering the repo);
- the repo-directory → Paca-project-id mapping in `paca-projects.json`;
- the engine endpoint and model (`AGENTY_VLLM_URL`, `AGENTY_MODEL`);
- the watcher knobs in `watch.conf` (scan dirs, project filter);
- whether the settings panel runs at all, and on which port.

Nothing walks the user through these in order, nothing validates that what
they typed actually works (engine reachable? key accepted? project found?),
and there is no single place to revisit one setting later without re-running
the installer or hand-editing JSON again. The framework has a settings panel
that can already read and write most of this surface — but only for users who
already know it exists and what it means.

## 2. Concept — one wizard, three entry modes

A **setup wizard**: a step-by-step guided conversation that takes a user from
a fresh install to a working system, with clear instructions at every step and
validation before moving on. One step engine, three faces:

| mode | entry | who it is for |
|---|---|---|
| **CLI** | `agenty setup` — also offered at the end of `install.sh`, and re-runnable any time to reconfigure | the default; works over SSH, on headless machines, in scripts (non-TTY → never prompts, see §3) |
| **GUI** | `agenty setup --gui`, or a special key (`g`) at any CLI prompt when a monitor is present; opens the wizard in a browser | the nicer experience when a display exists; the CLI step keeps driving and the two share one state (§3) |
| **Settings menu** | the panel's sidebar gains a **Setup wizard** entry (`/ui/setup`) plus a card on the General screen; the wizard is also invokable from inside the panel UI for both CLI-era and UI-era reconfiguration | the user who is already living in the panel and wants to change one thing, not run a ceremony |

The wizard is the **CLI/GUI face of the config surface the panel already owns**:
every value it writes, it writes through the same helpers the panel uses —
atomic writes, `*.bak-pre-wizard-*` backups, secret masking, mode-600 for
credential files. Secrets are never echoed to logs or to the GUI after entry.

## 3. The step engine (shared core)

A Go subcommand `agenty setup` (Go-only, like `agenty panel` — the bash oracle
has no panel and gains no wizard; the parity harnesses keep ignoring it). The
engine is an ordered list of **steps**; each step is a question set, a
validator, and an applier:

1. **Welcome / mode** — what the wizard will do; run guided, skip to a single
   setting, or hand over to GUI mode (§5).
2. **Engine** — detect the vLLM endpoint (default `http://localhost:8000`,
   reusing the wrapper's existing reachability probe), list models, let the
   user pick; validate with a real `--list-models`-style call, not a guess.
3. **Board (paca)** — API key + agent id (masked entry), validated against a
   live board call; then project registration: walk the user's repo
   directories, offer to map each to a Paca project (fetched live, not typed).
4. **Design tool (doop)** — optional: token + URL, or skip.
5. **Watcher** — scan dirs, project filter, pause/resume state; the knob
   catalog already exists in the panel (`watchKnobs` in `panel_config.go`) —
   the wizard reuses it instead of inventing a second list of settings.
6. **Panel** — enable the service or not; port/bind (defaults 8420 /
   127.0.0.1, localhost-first guard untouched); PAM login reminder.
7. **Finish** — run the health checks the framework already defines
   (`systemctl --user is-active`, `agenty watch --status`, log tail) and print
   a plain-language summary: what is set, what was skipped, what to run first.

Engine rules:

- **Resume + reconfigure.** Progress lives in a state file
  (`~/.local/state/agenty/setup.json`); re-running `agenty setup` shows current
  values as defaults and lets the user jump to any step. A lock file rejects a
  second concurrent run (CLI or GUI).
- **Non-TTY safety.** Like the wrapper, a non-interactive start never prompts:
  it prints the remaining steps and exits (so CI and scripted installs stay
  green); `--yes` accepts defaults for unattended runs.
- **Validation before advance.** Every step validates its own answer (probe,
  live API call, schema check) before writing; nothing half-applied survives —
  writes go through the panel's atomic-write + backup helpers.

## 4. CLI mode

`agenty setup` runs the steps in a terminal, one question at a time, with the
current value as default and a `why` note per step (what this setting does and
when it is read — the "clear instructions" the story asks for). Flags:

- `agenty setup` — guided run (resume if state exists);
- `agenty setup --reconfigure` — same, but framed as "change one thing later";
- `agenty setup --gui` — GUI mode (§5);
- `agenty setup --step <n|name>` — jump straight to one step;
- `agenty setup --status` — print wizard state without changing anything
  (read-only, like `agenty watch --status`).

`install.sh` integration: the final **Done** step ends with a hint to run
`agenty setup` (interactive TTY only — scripted installs just print the hint),
and a new `--wizard` flag runs it immediately after deploy. The installer
itself keeps its current non-interactive contract; the wizard is additive.

## 5. GUI mode

GUI mode is the same step engine rendered in a browser, served by the panel
backend so all existing security carries over unchanged: localhost-first bind,
PAM login, session TTL, the config-write API and its secret masking.

- **Start:** `agenty setup --gui` boots the panel in wizard mode (or attaches
  to a running panel), opens the browser (`xdg-open`), and waits; the terminal
  shows the same step summary as it progresses. On a headless machine it says
  so and falls back to CLI mode — no error, no dead end.
- **Key combination:** during a CLI run, pressing `g` at any prompt (documented
  in the prompt line, e.g. `[g] open GUI wizard`) hands the current step to the
  browser; the user finishes there or returns to the terminal. State is shared
  through the state file, so either side can continue where the other stopped.
- **UI:** the wizard renders as a new panel screen (§6) — step list in the
  sidebar of the wizard page, one step per card, progress and validation
  inline. Design reference: the doop frames named in §8.

## 6. Settings-menu integration (panel)

The panel's six screens gain the wizard as a first-class citizen:

- **New route `/ui/setup`** added to the `uiScreens` allowlist, with a
  **Setup wizard** nav item in the sidebar (between General and Prompts, or as
  its own top-level entry — per the design frames);
- **General screen card** — "First time here? Run the setup wizard" with
  status (last run, what is still unset, e.g. "Paca key missing"), deep-linking
  to `/ui/setup`;
- the wizard screen drives the same step-engine API the CLI uses
  (`/api/setup/*`: current state, step answers, advance) — one engine, no
  second implementation to keep in sync;
- re-invocation from the UI covers the story's "settings menu for potential
  invocation in both cli and ui mode": a user in the panel can run or resume
  the wizard exactly as from a terminal.

## 7. What the wizard writes (config surface)

| value | file | mechanism (existing) |
|---|---|---|
| engine URL / model | wrapper env defaults (`.config/agenty` seed or shell profile hint) | seeded config, never overwritten — wizard edits the live file with backup |
| Paca key / agent id, Doop token | `~/.config/agenty/mcp-keep*.json` | panel's MCP merge + secret-mask helpers (`maskMCP`/`mergeMCP`), mode 600 |
| project mapping | `~/.config/agenty/paca-projects.json` | atomic write + backup |
| watcher knobs | `~/.config/agenty/watch.conf` | `setConfValue` + knob validation (`validateKnobValue`) |
| panel knobs | panel config | existing panel API |
| systemd services | user units | existing install.sh enable logic (the wizard offers, install.sh does) |

No new secret storage, no new config format: the wizard is a guided front end
over the surface that already exists — which is also why it stays maintainable
as the framework grows.

## 8. Design (doop)

Design produced before implementation, per the framework rule. Canvas
**"agenty — settings panel"** (`MgQy45lKWS`), matching the existing panel
design language (same tokens, sidebar and card components as the six current
screens):

- **10 · Setup wizard — GUI** — the browser wizard screen: step rail
  (WizardStep rows), the Engine step card with live probe result and model
  pick-list, why-this-step note, Back / Skip / Continue footer.
- **11 · Setup wizard — CLI** — terminal walkthrough: prompt line with
  current-value default, masked credential entry, the `[g]` handoff hint,
  validation feedback, finish summary and `--status`.
- **12 · Setup wizard — entry** — the settings-menu face: sidebar nav item
  plus a General-screen card with per-value unset status and Run / Resume.

The component system grew with the screens: **WizardStep** (one step-rail
row: number / ✓ / active) and a **wizard glyph on NavItem** (additive enum
value — the 36 existing instances are untouched). The frames are the design
reference for the implementation tasks below and are named again in the
story's resolution comment.

## 9. Outcome breakdown (→ paca tasks, this sprint's Todo lane)

Dependency order = task-number order = pull order. Each task lands with its
smoke checks in the same commit (TDD), per repo convention.

| task | outcome | scope | depends on |
|---|---|---|---|
| LOCA-49 | **wizard core — `agenty setup` CLI engine** | step engine + state file + lock; steps 2–3 (engine probe/model, paca credentials + live project mapping); non-TTY guard, `--status`, `--step`; writes via panel config helpers; smoke checks (state round-trip, non-TTY never prompts, validation refuses bad values) | — |
| LOCA-50 | **wizard steps 4–7 + finish summary** | doop token (optional), watcher knobs (reuse `watchKnobs`), panel enable/port, health-check finish summary, `--reconfigure` framing; smoke checks (knob validation, finish-summary content) | LOCA-49 |
| LOCA-51 | **GUI mode — panel wizard session** | `/ui/setup` screen + `/api/setup/*` endpoints on the panel backend; `agenty setup --gui` + `g` key handoff + headless fallback; built against the doop design frames; checks in `tests/panel.sh` (auth-gated API, state handoff CLI↔GUI) | LOCA-49, LOCA-50 |
| LOCA-52 | **settings-menu entry + install-time hook** | sidebar nav item + General-screen card with unset-status; `install.sh` Done-step hint + `--wizard` flag (non-interactive contract kept); smoke checks (installer round trip unaffected, hint present) | LOCA-51 |
| LOCA-53 | **final verification** | end-to-end in a sandbox HOME: fresh install → CLI wizard run → GUI wizard run → panel entry resumes the same state; all health checks; design frames match the shipped screens | LOCA-49…52 |

Task **LOCA-53** carries the lifecycle rule from the story procedure: at its
first verification run, if any outcome task is still open, it posts the
outstanding list once on itself and moves to **Blocked**; it is re-run once the
outcomes land and may then reach Done. It is never marked Done while outcome
tasks remain open. All five sit in the active sprint's Todo lane in
task-number order, which is the watcher's pull order. (Numbers 49–53: the
board assigned them after LOCA-47/48 were drafted the same morning.)

## 10. Risks / open questions

- **GUI security surface.** Wizard mode reuses the panel's PAM login and
  localhost-first bind; a wizard session must not widen what the config API
  can write (the step engine writes only through existing helpers). A
  non-loopback bind keeps the existing LOCA-32 guard and warning.
- **Concurrent CLI and GUI runs.** The lock file makes the second run refuse;
  state-file writes are atomic. Resuming mid-step from the other face is
  allowed by design (shared state), but a step's in-flight validation is not
  shared — the resuming side re-validates.
- **Secrets in the browser.** Credentials are typed once into the panel and
  masked thereafter (existing `maskMCP`); the wizard never renders a stored
  secret back, in GUI or CLI.
- **Live validation needs the backends up.** The paca project pick-list and
  engine probe fail cleanly with "backend unreachable — retry or skip" rather
  than blocking the wizard; a user can finish setup and fix connectivity later.
- **Scope creep guard.** The wizard guides the settings that exist today; it
  does not invent new config. New knobs land in the panel knob catalog first
  and appear in the wizard automatically (§3, step 5).