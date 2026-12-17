# Plan — session chat: interactive transcript visualization + mid-turn messages (LOCA-129)

**Status:** planned 2026-12-18. **Design:** doop canvas "agenty — settings
panel" (`MgQy45lKWS`), page "Session chat (LOCA-129)" — frame **43**
(desktop transcript view), **44** (mid-turn injection detail), **45**
(mobile), **46** (fallback / degraded). Outcome tasks live in the Web UI
sprint's Todo lane in dependency order; the final verification task is the
last of them.

## 1. Problem

The Sessions screen shows a running session as a plain-text `<pre>`: the
tail of `tmux capture-pane -p`. That is the pane's rendered text and
nothing more — no structure (you cannot tell an assistant reply from a tool
call from a spinner frame), no history beyond the pane's scrollback, no way
to talk back without attaching to tmux yourself. An operator watching a
long unattended run is a spectator: they scroll text, and to steer the
agent they must leave the UI entirely.

The ask (LOCA-129) is two things:

1. **A chat experience.** The agent's actual conversation — prompts,
   replies, tool use, framework events — rendered as a stylized, live
   transcript, the way the familiar AI-agent UIs render a chat.
2. **Mid-turn messages.** An option to plug a message into a running
   session while the agent works, and a framework channel that *instructs
   the agent* — with a visible marker — to read the message and have it in
   mind, not just to execute it and forget it.

## 2. Concept — read the agent's own conversation log; write through a marker inbox

Four layers, each independently verifiable and each additive to what runs
today (the watcher's decision logic is untouched):

1. **Transcript reader (Go).** The agent adapters already declare
   `conv-log-dir` (claude-code: `~/.claude/projects/<escaped-cwd>/*.jsonl`)
   and the watcher already globs it for spawn-time submission verify — but
   nothing parses it. A new reader picks the live conversation file for a
   running session (the most recently appended `.jsonl` in the project's
   conv dir while the session runs), parses it into a **normalized event
   model** — `{ts, kind, role, text, tool, status}` with kinds *operator
   message*, *assistant text*, *tool use* (name + one-line input summary +
   running/done/failed), *tool result*, *system notice* — and tails it
   incrementally from a per-project byte cursor, so the API serves only
   what is new since the last poll. A partially written last line is
   skipped, never fatal. An adapter that declares no conversation log
   (opencode keeps its history in SQLite — a shipped fact) gets an honest
   capability gap: the reader reports "no structured transcript" and the
   UI falls back to the pane tail. *Why the conv log and not pane parsing:*
   the JSONL is the agent's own structured record — roles, tool calls and
   timestamps are data, not screen scraping; it survives pane clears and
   carries history the pane scrollback loses.
2. **Streaming + message API (Go, monitoring mux).**
   - `GET /api/ui/transcript/<project>?since=<cursor>` — the incremental
     event batch + the new cursor + a liveness flag. The client polls every
     ~2 s while *follow* is on — the app's existing pattern; SSE is a
     deferred optimization, not a v1 dependency.
   - `GET /api/ui/message/<project>` — the project's operator-message
     queue with each message's state (queued / delivered) and stamps.
   - `POST /api/ui/message/<project>` — enqueue one operator message: the
     handler writes the marker file **and audits to watch.log before the
     action**, the `ui_steer` precedent — the UI's first write face beyond
     steering, so it carries the same audit discipline.
3. **Chat-style transcript UI (frontend).** The Sessions screen's detail
   evolves: the "Session terminal" card becomes a **transcript stream** —
   operator turns (injected prompts and operator messages) as accent
   cards, assistant text as the main stream, tool uses as compact chips
   (name + status), framework events (spawn, rotate, handoff, blocked) as
   slim banners; a live indicator, auto-scroll that yields the moment the
   operator scrolls up, and a "jump to latest" affordance. The raw pane
   tail stays one toggle away ("raw terminal") and is the *only* view when
   the adapter declares no conversation log — the degraded state is a
   first-class design (frame 46), never a blank screen. The composer (frame
   43/44) sits at the bottom: while the agent is busy it says so — the
   message queues and lands at the turn boundary — so the operator never
   wonders whether their words went anywhere. Mobile follows the LOCA-122
   pattern: the transcript fills the screen, the composer stays pinned.
4. **Mid-turn injection pipeline (watcher).** The inbox is marker files,
   the framework's native currency (the same philosophy as HANDOFF.md and
   `.agenty-done`): `~/.local/state/agenty/messages/<project-key>/`, one
   file per message, states recorded by transition (queued → delivered).
   Delivery runs on the watcher's own tick: when the REPL is idle
   (`replReady`), the message is injected through the existing
   `sendTextChunked` wrapped in a **marker protocol** —
   `[operator message — read and keep in mind] … [/operator message]` —
   and verified delivered with the existing conv-log freshness machinery
   (`convPromptFresh`), then stamped delivered. When the agent is
   mid-turn, the message simply stays queued and lands at the next idle
   boundary — seconds later on the daemon's cadence — which *is* the
   mid-turn experience from the operator's side: send while it works, the
   agent reads it when the turn ends, no tmux attach, no waiting for idle.
   The **prompt-level backstop**: the pull/continue prompts gain one
   rendered sentence — check the project's operator-message inbox before
   adopting work, and treat messages injected with the marker as standing
   guidance for the task, not a one-off question — so an operator's words
   shape the work even when they arrive between turns. Every delivery is
   audit-logged like every other watcher action.

## 3. Components

- **Go:** new `transcript.go` (reader, event model, cursor, the conv-dir
  session-file pick); routes on the monitoring mux in `ui_monitor.go`
  (transcript GET, message GET/POST); the inbox drain on the watcher tick
  (delivery + stamp + audit, reusing `sendTextChunked`, `replReady` and
  `convPromptFresh`); the inbox sentence in the rendered pull/continue
  prompts.
- **Frontend:** `webui/app.js` (the Sessions detail's transcript stream,
  follow logic, composer, queue states), `webui/app.css` (event styles on
  the existing tokens), `webui/index.html` (no nav change — the Sessions
  route stays).
- **Tests:** Go unit tests for the reader (fixture JSONL: happy path,
  partial last line, rotated file, missing dir), hermetic API tests for
  the three routes (auth, cursor, audit-before-action), watcher-suite
  scenarios for the drain (idle delivery, busy queueing, delivery verify,
  stamp transitions); the Go parity harnesses stay green.
- **Docs:** each outcome task updates what it changes — WEB-UI.md's
  Sessions section, ROADMAP, CHANGELOG — per the standing documentation
  rule.

## 4. Outcome breakdown (dependency order = pull order)

1. **Transcript reader** — normalized chat events from the adapter's
   conv-log-dir, incremental cursor, honest gap for conversation-log-less
   adapters. Backend only, no UI. *Depends on: nothing.*
2. **Streaming + message API** — the three routes above on the monitoring
   mux, with auth and audit. *Depends on: 1.*
3. **Chat-style transcript UI** — the read-side experience: stylized
   events, live indicator, follow/auto-scroll, raw-terminal fallback
   toggle, mobile layout. *Depends on: 2.*
4. **Mid-turn message injection** — composer UI, inbox drain on the
   watcher tick, marker-protocol delivery + verify + stamp, the
   prompt-level inbox sentence, audit. *Depends on: 2.*
5. **Verification** — end-to-end on the deployed system: a live session
   renders as a stylized chat, a message sent mid-turn lands and the agent
   acts on it, the degraded state falls back honestly. Created last; it
   parks itself in Blocked at its first run while outcomes remain open.
   *Depends on: 1–4.*

## 5. Design reference

doop canvas `MgQy45lKWS`, page "Session chat (LOCA-129)". The design
follows the canvas's established style — the "terminal at night" tokens
(warm near-black ground, brass amber accent, phosphor sage, oxide red;
IBM Plex Mono furniture, Geist body) and the existing component system
(Sidebar, NavItem, Button, Badge, Card) — with the transcript's event
rows as screen content, matching how frames 24–28 compose. Frame **43**
is the desktop Sessions screen with the transcript stream and composer;
**44** details the mid-turn injection states (composer while busy,
queued/delivered stamps, the operator-message card and the marker banner
in the stream); **45** is the phone layout (390×844, drawer nav per
LOCA-122); **46** is the fallback — an adapter with no conversation log,
where the pane tail carries the view with an honest note.

## 6. Non-goals

- **No SSE/WebSocket transport in v1** — cursor polling matches the app's
  existing rhythm; the event model does not depend on the transport.
- **No transcript parsing for non-JSONL agents** — opencode's SQLite
  history and anything else that declares no conv-log-dir fall back to the
  pane tail; adapters may declare a reader later, the event model is
  agent-agnostic.
- **No multi-operator messaging** — one sign-in, one inbox; no authorship
  beyond "operator", no per-message RBAC.
- **No cancel/edit of a sent message in v1** — once queued it waits for
  the boundary; cancelling is a plausible follow-up, not a v1 promise.
- **No history beyond the live conversation file** — no cross-session
  search or archive; the transcript is the current run.
- **No new notification kinds in v1** — the events.log stream already
  exists; emitting `message.delivered` through it is a noted follow-up
  candidate, not in scope.