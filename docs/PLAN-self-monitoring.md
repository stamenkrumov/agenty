# Plan — self-monitoring: the agenty audit (LOCA-247)

**Status:** planned 2026-12-29 — outcome tasks and the final verification task
live in the active sprint's ("Self-monitoring and autoimprovements") Todo lane;
the verification task is the last of them. **Design:** doop canvas
"agenty — settings panel" (`MgQy45lKWS`), page "Self-monitoring audit
(LOCA-247)" — frames **57** (findings screen), **58** (finding detail &
apply), **59** (schedule & CLI).

## 1. Problem

The framework's setup rots silently. System prompts in `templates/` drift past
their advised length or stop rendering; watcher config (`watch.conf`,
`paca-projects.json`, `maintenance.conf`, the custom watchers) carries entries
that point nowhere; flow definitions name tools that were removed; the endpoint
registry keeps a default model the box no longer runs; `notify.conf` loses its
recipients; the MCP keep-list names a server that no longer resolves. Every
one of these is visible to something on this box today — the gate suite, the
coverage guard, the endpoint probe, the smoke checks — but nothing turns that
knowledge into advice, and nothing turns advice into a fix the operator can
press. Failures surface only when product work breaks, and in unattended
operation nobody is watching when that happens.

The ask (LOCA-247): a background job that audits the framework's own setup
with the framework's own agent and model, records the findings in a structured
JSON log with a severity each, shows them in the CLI (`agenty audit`) and in
the web UI as their own section with a "new content" badge — and attaches to
every fixable finding a **deterministic, programmatically applied fix**: a
stored git-format patch that an action button applies. The model crafts and
verifies the patch at scan time; no model runs at apply time.

## 2. Concept — one scan engine, one findings store, three surfaces

1. **The scan engine (`agenty audit scan`).** A pass in two halves. The first
   half is deterministic: collectors gather evidence before any model runs —
   syntax checks on the watcher scripts, flow-definition validation against the
   builder schema, config parses (`watch.conf`, `maintenance.conf`,
   `notify.conf`, `panel.conf`, the MCP keep-list), the endpoint registry's
   parse plus a live probe, prompt-surface presence and length, secrets
   hygiene, the state dir's sanity, and the repo's git state. The second half
   hands that evidence, with an audit brief, to a one-shot run of the
   framework's own agent on the framework's own resolved endpoint (the same
   resolution a worker session uses). The agent returns findings as JSON in
   the schema below; every fixable finding carries a unified diff — a git
   patch — which the brief instructs it to craft and verify itself against a
   scratch copy with `git apply --check` before returning. The harness
   re-verifies every patch on arrival: a patch that does not apply cleanly is
   dropped and the finding is kept without an action. The scan writes one
   record per run (when, how long, which model and endpoint, counts) beside
   the findings.
2. **The findings store.** `~/.local/state/agenty/audit/` — the same file
   shape as `events.log` and `watch.log`: `findings.jsonl`, one JSON object
   per finding: `id`, `scan_id`, `ts`, `area` (prompts | watchers | flows |
   endpoints | config | engine | repo | mcp | bootstrap), `severity` (info | warning | error),
   `title`, `detail`, `action` (text description, patch file when there is
   one), `status` (new | seen | applied | dismissed). Patches live beside the
   log as `patches/<id>.patch`; scan records as `scans/<scan_id>.json`. Old
   scans rotate, the log is capped like the event stream beside it. The
   unseen count is what the web UI's badge and the CLI's hint line read.
3. **Three surfaces, one store.**
   - **CLI** — `agenty audit` lists the findings newest-first, grouped by
     severity, and marks them seen; `agenty audit scan` runs a pass now;
     `agenty audit apply <id>` runs `git apply --check` and then `git apply`
     and records the finding applied; `agenty audit dismiss <id>` records it
     dismissed; `--json` on any of them for scripting. The discreet nudge:
     other commands that render a status line end with one dim line when
     findings are unseen — `3 new audit findings — agenty audit`.
   - **Web UI** — a new **Audit** screen on both faces: the sidebar entry
     carries a badge counting unseen findings; the screen lists findings by
     severity with the stored patch's detail and an Apply button per fixable
     row (frame 57), the detail shows the evidence and the patch with its two
     end states (frame 58), and the schedule card plus the terminal mockup
     round it out (frame 59).
   - **Panel API** — `/api/audit/findings`, `/api/audit/scan`,
     `/api/audit/apply`, `/api/audit/dismiss` and `/api/config/audit`
     (GET/PUT), through the existing auth and json guards and the
     line-preserving conf writer.
4. **The scheduler.** `agenty-audit.timer` + `agenty-audit.service`, the same
   pattern as the maintenance watcher's: a systemd user timer rendering
   `AUDIT_ON_CALENDAR` from `~/.config/agenty/audit.conf` (seeded once, never
   overwritten), daily at 04:00 by default. Busy deferral reuses the rotation
   watcher's idle gate — the engine-load samples the daemon already keeps — so
   a scan never starts while product work is running; a bounded retry window
   (30-minute retries, 8 hours, both tunable) gives up honestly instead of
   hammering a busy box. A pass lock serialises the timer pass and a manual
   `agenty audit scan`, the way the maintenance watcher's does.

## 3. Components

| Piece | Where | Notes |
|---|---|---|
| Findings schema + store | `go/cmd/agenty/audit.go` | JSONL log, patch dir, scan records, rotation, unseen count |
| Collectors (evidence) | `go/cmd/agenty/audit_collect.go` | deterministic half of the scan; each collector failure-isolated |
| Scan brief | `templates/audit/scan-prompt.md` | instructs the agent: areas, schema, patch format, self-verify with `git apply --check` |
| Scan harness | `go/cmd/agenty/audit_scan.go` | one-shot agent run on the resolved endpoint, ingest + patch re-verification, scan record |
| CLI | `go/cmd/agenty/audit_cli.go` + dispatch | `audit`, `scan`, `apply`, `dismiss`, `--json`, the hint line |
| Scheduler | `systemd/agenty-audit.{service,timer}` + `install.sh` | cadence from audit.conf; idle gate + retry window; pass lock |
| Config | `~/.config/agenty/audit.conf` + `config/audit.template.conf` | seeded when missing, never overwritten |
| Panel API | `go/cmd/agenty/panel_audit.go` | the five routes above |
| Web UI screen | `go/cmd/agenty/webui/app.js` + `index.html` nav | frames 57–59; sidebar badge |
| Tests | `tests/audit.sh` (new), wired into `tests/smoke.sh` | hermetic: throwaway HOME, stub agent, fixture findings + patches |
| Docs | `docs/DESIGN.md` (new runtime section), `docs/WEB-UI.md`, README | updated in the task that changes behavior |

## 4. Outcome breakdown (dependency order = pull order)

1. **Findings store + `agenty audit` CLI + the hint line** — the schema, the
   JSONL log with its patch dir and scan records, list/apply/dismiss/`--json`,
   the dim nudge under other commands, and `tests/audit.sh`. Everything else
   reads from here.
2. **The scan engine** — collectors, the scan brief, the one-shot agent run on
   the resolved endpoint, patch self-verification at scan time and re-
   verification at ingest, the scan record, `agenty audit scan`.
3. **The scheduler** — the two systemd units, `audit.conf` and its template,
   the idle-gate busy deferral with its retry window, the pass lock, and the
   status line that reports the next fire.
4. **The web UI Audit screen + panel API** — the sidebar badge, the findings
   list, the detail and apply flow, the schedule card; frames 57–59 are the
   design reference.
5. **Final verification** (created last) — parks itself in **Blocked** at its
   first run while any outcome task is open, per `docs/STORY-PROCEDURE.md`.

## 5. Design reference

doop canvas `MgQy45lKWS`, page "Self-monitoring audit (LOCA-247)":

- **57 · Audit — findings screen** (`ELhaSGinrb`) — the screen: sidebar badge,
  severity stats, the findings list with Apply/Dismiss per row.
- **58 · Audit — finding detail & apply** (`FFnkBtyvWz`) — the evidence, the
  stored patch, the apply action and its two end states.
- **59 · Audit — schedule & CLI** (`mj-5DrW7Xu`) — the schedule card and the
  terminal: `agenty audit`, `apply`, and the dim hint line under other
  commands.

## 6. Non-goals

- Applying anything without a press — a scan never touches the live system;
  it stores findings and patches and nothing more.
- A model at apply time — the action is the stored patch, applied by `git
  apply` and nothing else.
- Auditing other machines or other projects' internals — the audit inspects
  this box's agenty setup.
- New notification channels — findings can ride the existing event stream
  later if asked; v1 ships the three surfaces above.
- Per-finding history or a trend UI — the log keeps the last scans; history
  beyond that is a later story.