# Plan — notifications: browser + email, framework-level (LOCA-123)

**Status:** planned 2026-12-17, shipped the same day — all outcomes
landed (0.64.0–0.67.0) and LOCA-128 verified the story end to end on the
deployed system. **Design:** doop canvas "agenty — settings
panel" (`MgQy45lKWS`), page "Notifications (LOCA-123)" — frame **40**
(settings screen), **41** (opt-in & permission), **42** (what arrives).
Outcome tasks live in the Web UI sprint's Todo lane; the final verification
task is the last of them.

## 1. Problem

Agents run unattended for hours: the watcher rotates sessions around the
boards and the LLMs inside them decide what happens next. When something
genuinely needs a human — a task parked in **Blocked** with a question, the
queue running out, a session stalled and reclaimed, the engine going down, a
deploy step failing — the knowledge dies in `watch.log` text. The operator
finds out by opening the board, if they think to.

The web UI already carries a "Notifications" card on the General screen, and
it is honest but read-only: it points at `~/.config/spark-mail/notify.sh`, a
*user-level* utility with one fixed recipient that lives outside the
framework. Nothing in the framework sends mail, and there is no browser
notification at all. The ask (LOCA-123) is a **framework-level** feature the
operator can **control from Settings**: opt in to browser notifications while
using the web UI, and/or to email, for the important events the agents' work
surfaces.

## 2. Concept — one event stream, two channels, one screen

Three layers, each independently verifiable and each additive to what runs
today (the watcher's decision logic is untouched):

1. **The event stream.** The daemon and the watchers already know when
   something happened; today that knowledge is prose in `watch.log`. Add a
   small emitter that appends **one JSON line per notable event** to
   `~/.local/state/agenty/events.log` — size-capped and rotated like the log
   beside it. v1 kinds: `task.blocked`, `task.done`, `queue.exhausted`,
   `session.stalled`, `session.reclaimed`, `engine.down`, `engine.up`,
   `watcher.error`, `deploy.failed`. Each line carries `ts`, `kind`,
   `severity` (info / warn / critical), `project`, `task` (LOCA-n when
   known), `title`, `detail` and `source` (watch / maintenance / ui / cli).
   Emission is failure-isolated: a broken emitter never breaks a rotation.
   *Why a file and not a bus:* the framework is files + tmux + systemd by
   design; the file is the same shape as `watch.log`, readable by the CLI,
   survives a restart, and is testable hermetically.
2. **Two delivery channels, one filter.**
   - **Browser** — the web UI registers a service worker, asks for
     `Notification` permission **only on an explicit press** (never on page
     load), and shows notifications for filtered events **while a tab is
     open**. Honest scope: this is in-tab delivery, *not* Web Push — a
     self-hosted push relay (VAPID + a push service) is out of scope for a
     LAN box and would be its own story. The screen says so (frame 40).
   - **Email** — a framework-owned SMTP sender (`net/smtp`, STARTTLS or
     implicit TLS, credentials from the config file at mode 0600), to a
     list of named recipients in `~/.config/agenty/notify.conf`. Same shape
     as the box's `spark-mail` utility — config outside the repo, tracked
     template with `<REPLACE_ME:…>` placeholders — but framework-owned and
     multi-recipient.
   Both channels consume the **same** stream and the **same** filter, so
   browser and mail differ only in transport.
3. **One settings screen.** A new **Notifications** screen in the UI's
   Settings section (and the panel's), replacing the read-only card on
   General: the browser channel (permission state, the opt-in press, a test
   notification), the email channel (host / port / security / from /
   recipients / password / a test mail), and the shared filter list (frame
   40). Every write goes through the panel's line-preserving writer; secrets
   never enter the repo; every send appends an audit line to `watch.log`
   (`notify: email task.blocked → 1 recipient`), the convention the steering
   actions already use.

## 3. Components

| Piece | Where | Notes |
|---|---|---|
| Event kinds + emitter | `go/cmd/agenty/notify.go` | append + rotate + filter evaluation |
| Email channel | `go/cmd/agenty/notify_email.go` | SMTP send, test send, audit line |
| Service worker | `go/cmd/agenty/webui/sw.js` | static asset; registration + notification display |
| Browser channel | `go/cmd/agenty/webui/app.js` | permission flow, event tail, rendering |
| Settings screen | `go/cmd/agenty/panel_notify.go` + `webui/app.js` | frames 40–42 |
| API | `/api/notify/events`, `/api/config/notify` (GET/PUT), `/api/notify/test`, `/api/notify/browser` | read state, write config, test a channel |
| Config | `~/.config/agenty/notify.conf` + `config/notify.template.conf` | seeded when missing, never overwritten |
| Emission points | watcher decisions, engine probe, maintenance watcher, deploy steps | additive only |
| Tests | `tests/notify.sh` (new), wired into `tests/smoke.sh` behind `AGENTY_SKIP_WATCHER_SUITE`; browser checks in `tests/ui.sh` | hermetic: throwaway HOME, a localhost SMTP sink |
| Docs | `docs/WEB-UI.md`, `docs/DESIGN.md` (new runtime section), `docs/ROADMAP.md` | updated in the same task that changes behavior |

## 4. Outcome breakdown (dependency order = pull order)

1. **Event stream + `notify.conf`** — the emitter, the config file with its
   template and line-preserving writer, the events API, and the smoke checks.
   Everything else reads from here.
2. **Notifications settings screen** — the screen and its config read/write,
   the filter list, the permission-state display, and test buttons that
   degrade honestly ("not configured yet") until their channel lands.
3. **Browser notification channel** — service worker, permission opt-in,
   in-tab delivery from the event stream, per-event filtering.
4. **Email notification channel** — SMTP sender, recipients, test mail,
   delivery audit.
5. **Final verification** (created last) — parks itself in **Blocked** at its
   first run while any outcome task is open, per `docs/STORY-PROCEDURE.md`.

## 5. Design reference

doop canvas `MgQy45lKWS`, page "Notifications (LOCA-123)":

- **40 · Notifications — settings screen** (`Dda7Cb4Dpm`) — the screen:
  browser card, email card, shared filter list.
- **41 · Notifications — opt-in & permission** (`yohG-WEoDr`) — the opt-in
  path and the four permission states the card restates.
- **42 · Notifications — what arrives** (`FoZynK1WqM`) — the notification
  stack, the event line both channels read, and where each kind sends you.

## 6. Non-goals

- Web Push / a push relay (needs VAPID and a reachable push service; its own
  story if ever wanted).
- Per-project routing, quiet hours, digests — later, if asked.
- Any change to what the watcher decides; emission is additive.
- Channels beyond browser and email — the stream and filter leave room, but
  v1 ships these two.