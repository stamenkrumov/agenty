# Plan — Web UI: the whole experience (LOCA-62)

Story task **LOCA-62** (sprint *Web UI*). This document is the source the
outcome breakdown (§7) is derived from; the design it refers to lives in the
doop canvas **"agenty — settings panel"** (`MgQy45lKWS`), page
**"Web UI (LOCA-62)"**, frames **24 · Dashboard, 25 · Sessions & steering,
26 · Activity, 27 · Watcher & daemon, 28 · Settings & access**.

## 1. Problem

The framework is CLI-first. Monitoring means `agenty watch --status` in a
terminal; steering means touching marker files by hand. The settings panel
(LOCA-30) put *configuration* in a browser but left the operational half —
what is running, what the daemon decided, what happens next — on the terminal,
and it is localhost-only by design. An operator away from the box, or watching
a project they do not administer from the shell, has no way to see the agents'
state or to steer them.

The operator asked for a web UI over the **whole experience**: monitor the
state of the agents, steer them when needed, reachable on the network with the
same OS-credential sign-in the settings panel uses, with the settings panel
folded into it but still its own command.

## 2. Concept — one binary, one sign-in, two faces

- **`agenty ui`** (new): the whole experience. The same server machinery as
  the panel — PAM auth, in-memory session store, JSON guard, the config
  writers — with a new shell (nav: **Dashboard · Sessions · Watcher ·
  Activity · Settings**) and a network bind per the operator's request.
- **`agenty panel`** (unchanged): the settings-only face on localhost. Its ten
  screens stay exactly where they are, and the same screens are reachable
  inside `agenty ui` under **Settings** — one sign-in covers both.
- No new service model: `agenty ui` is the same Go binary (`go/cmd/agenty`),
  the same embed-FS UI (three static assets, no network fetches — the panel's
  offline rule stays), the same state files. The only new artifacts on disk are
  `~/.config/agenty/ui.conf` and one systemd unit.
- Design language: the canvas's existing system (warm near-black ground, brass
  amber, IBM Plex Mono for headings and values, Geist for body). The new
  screens are the same furniture as the settings screens, which is what makes
  "settings folded in" feel like one product rather than two.

## 3. Access & security — the hard part

The panel is localhost-first for a reason: a PAM login over the network is
machine credentials on the wire. The operator's request (reachable on
0.0.0.0) is honored. The plan's original guard was fail-closed (the
LOCA-32 precedent): a non-loopback bind needed a TLS pair or
`UI_ALLOW_INSECURE=1`. **LOCA-96 (2026-12-15, operator ask) replaced
that policy with warn and allow** — the default bind starts with a loud
warning instead of refusing — while TLS stays the recommended posture.

- **Bind.** `ui.conf`: `UI_BIND` (default `0.0.0.0`), `UI_PORT` (default
  `8421`), `UI_SESSION_MINUTES` (default `480`); the environment carries the
  same names and the file wins over the environment, exactly like `watch.conf`.
- **Policy (LOCA-96: warn and allow).** A non-loopback bind — which the
  default IS — starts and logs a loud warning naming the exposure, the
  cleartext case and the ways to narrow the scope (`--local`,
  `--network <addr>`, `UI_BIND=127.0.0.1`). A half-configured or broken TLS
  pair is still a refusal — never a silent downgrade. `UI_ALLOW_INSECURE`
  is kept only so existing configs keep parsing.
- **Auth.** `panel_auth.go` reused verbatim: PAM through setuid sudo, the
  username must equal the invoking OS user, one generic 401 for every
  failure, 32-byte crypto/rand tokens in memory only (a restart signs
  everyone out), cookie + `Authorization: Bearer`, `jsonGuard` on every
  mutation, 1 MiB body cap, request logging of method/path/status only.
- **Unit.** `agenty-ui.service`, opt-in through `AGENTY_ENABLE_UI=1` the way
  `AGENTY_ENABLE_PANEL=1` opts the panel in; the installer seeds it, the
  operator enables it.

## 4. API surface

Read (new; every route auth'd and read-only):

- `GET /api/ui/sessions` — per project: state (`NONE|EXITED|RUNNING|PAUSED|
  RECOVERING`), session name, markers (handoff hash/age/stable/fresh, done,
  pause), state-file counters (noop streak, backoff, last spawn/rotate),
  attached and external flags, engine idle samples.
- `GET /api/ui/trace/<project>` — the decision history for one project,
  newest first: what the daemon decided and why.
- `GET /api/ui/queue` — the read-only board view of the active sprint (lanes
  and tasks), through `board.go`'s reader; a board outage degrades the card,
  never the screen.
- `GET /api/ui/log?lines=N` — the `watch.log` tail; `follow=1` polls it the
  way `/api/status` already serializes passes (one at a time, under the same
  mutex discipline).
- `GET /api/ui/pane/<project>` — `tmux capture-pane` tail of the session's
  pane. Read-only: it never sends keystrokes, attached or not.

Write (new; auth + `jsonGuard` + path-validated exactly like pause/resume —
a folder that is not registered for watching is refused):

- `POST /api/ui/steer/<project>` `{action: pause|resume|rotate|stop|spawn}` —
  the same markers and commands the CLI writes: pause/resume touch
  `.agenty-watch-pause`; rotate is the daemon's own grace chain (C-c, grace
  period, kill, spawn on the continue prompt); stop kills without restart;
  spawn runs one spawn now through the daemon's guard chain (free KV slot,
  memory guard, live cap, cooldowns).
- `POST /api/ui/daemon` `{action: pass|restart}` — run one pass now; restart
  is `systemctl --user restart agenty-watch`, the one sanctioned mid-flight
  restart.

Every write is logged to `watch.log` with the acting user and the action —
the audit trail an operator reading the log later expects.

The existing routes (config, prompts, MCP, tools, agents, endpoints, setup,
custom watchers, status) are reused as-is: the UI's Settings section is those
routes' faces, not a parallel implementation.

## 5. Shell & screens — the design reference

doop canvas `MgQy45lKWS`, page "Web UI (LOCA-62)":

| Frame | Screen | What it shows |
|---|---|---|
| 24 | Dashboard | engine / sessions / watcher / queue stat cards; the projects table — the `--status` decision table rendered; log tail; machine facts |
| 25 | Sessions & steering | the per-project list; the selected session's pane tail, markers and decision trace; steering actions |
| 26 | Activity | log tail with follow, last-pass counters, read-only board queue, recent decisions |
| 27 | Watcher & daemon | daemon facts, per-folder pause markers, the cadence knobs, run-one-pass / restart-daemon |
| 28 | Settings & access | access & security (bind, TLS, insecure opt-in, session TTL, sign-in method), signed-in sessions, the ten settings screens folded in |

Nav grouping: **Monitor** (Dashboard, Sessions) · **Operate** (Watcher,
Activity) · **Configure** (Settings). Sign-in is the panel's card (canvas
frame 1) plus one line naming the bind — TLS or insecure — so an operator on
the network can see what they are connected to before typing a password.

The embedding rule stays: the shell document, `app.css` and `app.js` are
embedded in the binary; the new screens are additions to `app.js`'s renderer,
not a second frontend.

## 6. What the CLI keeps

Nothing is retired. `agenty watch --status` stays the byte-parity oracle
(`tests/go-status-parity.sh`), the wrapper CLI stays, `agenty panel` stays.
The UI is additive; the parity harnesses never invoke it.

## 7. Outcome breakdown (→ paca tasks, Web UI sprint Todo lane)

Dependency order — task numbers ascend with pull order:

1. **Server + access model** — `agenty ui`, `ui.conf`, the bind/TLS guard,
   the systemd unit, install wiring; hermetic `tests/ui.sh` wired into
   `tests/smoke.sh`. (design: §3)
2. **Monitoring API** — sessions, trace, queue, log tail/follow, pane; tests.
   (design: §4 read routes, §5 frames 24/26)
3. **Steering API** — pause/resume/rotate/stop/spawn, daemon pass/restart;
   guards, audit logging, tests. (design: §4 write routes, §5 frame 25)
4. **UI shell + Dashboard/Sessions/Activity screens** — the embedded webui
   growth; render tests. (design: §5 frames 24/25/26)
5. **Settings folded in** — nav grouping, the ten screens under one sign-in,
   deep links; `agenty panel` unchanged. (design: §5 frame 28)
6. **Docs** — README + `docs/DESIGN.md` section, ROADMAP entry, the access
   guide (TLS, firewall, the insecure opt-in), user guide.

Landed as **LOCA-87 … LOCA-92** in dependency order (the importance values pin
the pull order), with the verification task as **LOCA-93**.

A **verification task is created last** with the highest number and carries the
story procedure's lifecycle rule: at its first run, if any outcome task is
still open it posts the outstanding list once on itself and moves to Blocked;
it is re-run once the outcomes land and may then reach Done.

## 8. Non-goals (v1)

- No multi-user roles: sign-in is the machine account, one operator per box —
  the panel's model, unchanged.
- No live pane streaming beyond the polled tail; no mobile-specific layout
  beyond responsive cards.
- No change to the watcher's decision logic: the UI reads state and writes
  markers, it never re-decides.
- No remote auth provider (LDAP/OIDC): PAM is the OS-credential story.
- No session persistence across restarts.

## 9. Risks / open questions

- **Network exposure of a PAM login.** TLS is the recommended mitigation;
  since LOCA-96 the bind policy warns and allows instead of refusing, so an
  operator who leaves the cleartext default in place on a network owns the
  risk behind a loud log line and the firewall expectation (`docs/WEB-UI.md`).
- **Steering touches live sessions.** Rotate and stop must go through the
  daemon's own grace chain, never a bare `tmux kill-session` from an HTTP
  handler. Decision: the handler performs the graceful stop synchronously with
  the same grace constants and writes the markers, serialized under a steer
  mutex — an async queue would need a daemon-side contract the watcher does not
  have today.
- **`capture-pane` on an attached session.** Read-only by construction: the
  pane tail never injects input.
- **Board reads.** Reuse `board.go`'s reader and its fail-open behavior; the
  queue card degrades, the screen does not.