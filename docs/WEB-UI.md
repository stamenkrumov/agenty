# Web UI — access guide

How to turn on, reach and safely operate the web UI (`agenty ui`) — the
browser face over the whole framework: what is running, what the daemon
decided, and steering it when needed. The runtime design section is
`docs/DESIGN.md` §17. This guide is the map for whoever runs the machine:
**read the security sections before you expose the port.**

## What it is

`agenty ui` is the same Go binary as everything else (`agenty`,
`agenty watch`, `agenty panel`) running a second face: an embedded web
app — three static assets, no network fetches — serving the operational
API. Sign-in is the machine's own OS account through the system PAM
stack; sessions are in-memory tokens (a restart signs everyone out).

It is **additive**: `agenty watch --status` stays the authoritative
decision table, the CLI stays, and `agenty panel` (localhost-first
settings) keeps its own port, its own cookie and its own sessions. A
panel token never authorizes the UI, and vice versa.

## Enabling it

The service is **OFF by default** — enabling it is a deliberate act
because the default bind is a network bind (see below):

```bash
AGENTY_ENABLE_UI=1 ./install.sh     # seeds + enables agenty-ui.service
systemctl --user start agenty-ui     # or: enable --now in one step
```

Without that opt-in `install.sh` deploys nothing UI-related and nothing
starts at boot. An existing `agenty-ui.service` is never overwritten —
a differing file is left in place for you to resolve. To run it
without systemd at all: `agenty ui` in a terminal (same bind policy
applies), or `agenty ui -d` as a background session that survives a
dropped ssh connection (The background session, below).

## The knobs

All knobs live in `~/.config/agenty/ui.conf`, with the same precedence
the watcher gives `watch.conf`: **ui.conf wins over the environment,
which wins over the built-in defaults.** The file need not exist ahead
of time — the Settings → Access & security card creates it on the first
save (header comment included) — but hand-writing it before the first
start works too. A bind change takes effect only on restart.

| Knob | Default | Meaning |
|---|---|---|
| `UI_BIND` | `0.0.0.0` | bind address — the default is a NETWORK bind |
| `UI_PORT` | `8421` | port to listen on |
| `UI_SESSION_MINUTES` | `480` | session-token lifetime (8 h) |
| `UI_TLS_CERT` / `UI_TLS_KEY` | — | TLS certificate + key (both files or neither) |
| `UI_ALLOW_INSECURE` | — | legacy — kept so existing configs keep parsing |

Two **command-line flags** narrow the bind scope for one run, and they
override `UI_BIND` from the file and the environment (the most explicit
input wins):

| Flag | Effect |
|---|---|
| `agenty ui --local` | bind `127.0.0.1` — loopback only; nothing beyond this machine can reach the UI |
| `agenty ui --network <addr>` | bind one address (an IP or `localhost`), e.g. `--network 192.168.1.50` — the box's LAN address |

A third flag, `-d` (`--detach`), changes *how* the server runs rather
than where it binds — see The background session below.

The Settings → Access & security card edits the knobs through the same
line-preserving writer the rest of the panel uses (comments and
untouched keys survive; re-saving the same values is a no-op). Saving a
bind/port/TLS change answers `restart_required` — the bind policy reacts
on the next start, never live.

## The background session

A plain `agenty ui` lives and dies with the terminal that started it —
fine on a console, not sustainable over ssh from a phone, where a dropped
connection takes the server down with it. `agenty ui -d` (`--detach`)
starts the server as a **detached child of the binary**: it has its own
session and no controlling terminal, and survives the launcher's terminal
closing. The launcher confirms only once the port really answers, so a
confirmation always names a session that is up.

The session keeps a small record under `~/.local/state/agenty/ui/`:

| File | What it is |
|---|---|
| `ui.pid` | the session's pid — written by the child, removed on every exit path |
| `ui.log` | the session's journal: start-up line, bind warning, stop |

The contract the mode keeps:

- **Starting again while one runs is a no-op** — it confirms the running
  session (its pid, the URL, how to stop it) and starts nothing.
- **`agenty ui stop`** stops the session and waits for its graceful
  shutdown, or reports that no session is running (exit 0 — a report, not
  a failure).
- A **stale record never reads as a session**: a dead pid is cleaned up on
  sight, and a pid the kernel reused for another process is never
  signalled — `stop` only signals a process whose command line carries the
  background marker.
- A **port already held** (a foreground `agenty ui`, any other listener)
  is refused up front with a message naming the port — the launcher never
  spawns a child that would die on the bind.

The bind policy applies unchanged: `-d` warns on a non-loopback bind
exactly like the foreground start, and the confirmation carries the same
URL and sign-in guidance. The foreground path is untouched — `agenty ui`
without `-d` registers no record and stops with Ctrl-C as before.

## The bind policy — warn and allow

The default bind is `0.0.0.0`, so a plain `agenty ui` on a reachable
network **starts and logs a loud warning** — it no longer refuses. (This
replaced an earlier fail-closed guard: such tools typically run on
machines not directly reachable from the internet, and the refusal
blocked legitimate use.) The warning names the exposure, says so when
the UI serves cleartext (no TLS pair configured), and lists the ways to
narrow the scope: `--local`, `--network <addr>` or `UI_BIND=127.0.0.1` —
plus the firewall expectation below.

What is still a refusal: a half-configured or broken TLS pair — never a
silent downgrade to cleartext, even on a loopback bind. TLS remains the
recommended posture for a network bind; the warning says so.

## TLS setup (the recommended posture)

1. Get a certificate the browser you will use trusts — an internal CA
   or `mkcert`-style local CA works well on a home/lab network; a real
   domain cert works if the box has one.
2. Point the UI at the pair (in `ui.conf` or the environment):

   ```ini
   UI_TLS_CERT=/home/you/.config/agenty/ui.crt
   UI_TLS_KEY=/home/you/.config/agenty/ui.key
   ```

3. Restart (`systemctl --user restart agenty-ui`) and open
   `https://<host>:8421`. The TLS port does not answer plain HTTP, and
   the HTTP port does not answer TLS — one listener, one transport.

Keep the key readable only by the invoking user (`chmod 600`); the
server refuses a pair it cannot read, so a permissions mistake is a
visible refusal, not a fallback.

## Firewall expectation

The bind policy protects the *process*; the firewall protects the *port*.
Both are expected:

- **Put the box behind a firewall before enabling the service.** The
  start-up warning says this; treat it as instructions.
- Allow `8421` (or your `UI_PORT`) only from the networks and hosts that
  genuinely need it — your LAN segment, a VPN, your admin workstation.
  On a default-deny firewall that is one rule; on an open one the UI is
  reachable from anywhere that can route to the box, TLS or not.
- **Never expose the port to the public internet.** The sign-in is the
  machine account; a network-reachable PAM login is an attack surface
  even over TLS. If remote access is genuinely needed, use a VPN or an
  SSH tunnel to loopback, not an open port.

Check what is actually exposed after enabling:

```bash
ss -tlnp | grep 8421        # who is listening, on which address
```

## Cleartext on the network — what it exposes, stated plainly

A non-loopback bind without a TLS pair is the default and starts with the
loud warning, so this section is about the situation the warning
describes. What serving cleartext beyond this machine means in practice:

- **Your machine password travels in cleartext** at sign-in — anyone
  on the network path between you and the box can read it, and the
  password is a login credential for the machine itself, not just this
  app.
- **Everything the UI can do is reachable in cleartext**: session
  state, pane tails, decision traces, the board queue — and the
  steering actions (pause, rotate, stop, spawn, daemon restart) that
  can kill and start work on your projects.
- The log carries a loud warning at every start saying the UI serves
  cleartext beyond this machine.

Keep the bind on a trusted, segmented LAN you control, prefer a loopback
bind plus an SSH tunnel when the client and server are yours, and
configure the TLS pair when the network is not yours to trust.
`UI_ALLOW_INSECURE=1` is the old opt-in's knob — it still parses
(existing configs and environments keep working) but no longer gates
anything: the bind starts with the warning either way.

## Sign-in and sessions

- The submitted username **must equal the invoking OS user**; PAM
  verification goes through setuid sudo, and the password only ever
  travels through a stdin pipe — never stored, never logged, never an
  argument. Every failure is one generic 401 (no enumeration detail).
- The login card **names the bind and the transport before you type a
  password**, so a network visitor can see what they are connected to.
- Tokens are 32 random bytes in memory only: **a restart signs everyone
  out**, nothing credential-shaped reaches disk, and the Settings →
  Signed-in sessions card lists the live tokens (oldest first, this one
  flagged) without ever echoing token material.
- Mutations require a JSON body (`Content-Type: application/json`, else
  415) and are path-validated: steering a folder that is not registered
  for watching is refused.

## The screens

Nav groups: **Monitor** · **Operate** · **Configure**.

| Screen | Shows | Can steer |
|---|---|---|
| **Dashboard** | engine / sessions / watcher / queue stat cards; the projects table (the `--status` decision table rendered); the project baselines card (per-project bootstrap verdict, open gaps, filed setup tasks); log tail; machine facts | — |
| **Sessions** | the per-project list; the selected session's chat-style transcript (the raw pane tail one toggle away), markers and decision trace | pause / resume / rotate / stop |
| **Audit** | the self-audit's findings, worst-first, with the unseen count the sidebar badge carries; the detail view with the evidence and the stored patch; the schedule card (cadence, idle gate, retry window) | apply a finding's patch, dismiss one, start a pass now, edit the audit schedule |
| **Activity** | log tail with follow, last-pass counters, read-only board queue, recent decisions | — |
| **Settings** | the access & security card, signed-in sessions, and the panel screens folded in under one sign-in — including the Notifications screen | whatever the panel screens edit (config writes) |
| **Workflows** | the **prompt face** — every session kind with its protection badge (`shipped · protected`, `overlay of …`, `yours`), extends chain, attached skills, and the compose preview: the exact bytes a spawn receives, cut into its parts | attach / detach a skill, create a workflow, reset an overlay to factory, delete your own entries |
| **Skills** | the skill catalog with the same protection badges, descriptions and the workflows each skill is used by; detail pane with body, extends line and overlay note | edit a skill (your catalog; shipped names get an overlay), reset an overlay, delete your own entries |
| **Builder** | the flows list over both scopes — All / Project / Global filter, rows with the block summary (blocks, conditions, loops), the origin chip and open / export / delete; the flow editor embedded from the same assets `agenty builder` serves | create a flow, open it in the editor, export it, delete it (the editor saves, validates and compiles) |

## The skills catalog screens

The **Workflows** and **Skills** screens are the browser face of the
catalog the CLI already drives (`agenty workflows`, `agenty skills`). On
the ui face they lead the **Configure** group, ahead of Settings; on the
panel face they are nav entries of their own, the way Notifications is.
The "Skills" in these screens are **agenty skills** — the catalog's
prompt-composition units — not the agent CLIs' native skills concept
(Claude Code skills): agent-native skills are a different thing, and the
two are unrelated.

The Workflows screen is the **prompt face**: every fresh session's prompt
is composed from a workflow and the skills attached to it — so this screen
shows the exact bytes a spawn receives, part by part.

- **Workflows** lists every session kind — shipped seeds and your own — with
  its protection badge (`shipped · protected`, `overlay of <name>`, or
  `yours`), the chain it extends, and the skills attached to it. The compose
  preview cuts the composed bytes into boxed sections — the base body first,
  then each attached skill, each header naming the entry and its size — and
  the CLI prints the same cut: `agenty workflows compose <name> --sections`.
  A declared tool category that resolves adds its own green-ruled pointer
  section (category → resolved tool → MCP server) where the declaring entry
  ends. From there you attach or detach a skill, or create a new workflow.
- **Skills** lists the catalog with one-line descriptions and the workflows
  each skill is attached to; the detail pane shows the body, the extends
  line, the file the entry lives in, and — for a shipped seed — where your
  overlay would land. An overlay's detail offers **Reset to factory**; an
  entry of your own offers **Delete**.

Shipped seeds are protected here exactly as they are in the CLI: a write to a
shipped name creates your overlay and leaves the seed byte-identical; a
shipped row can never be deleted — the engine refuses it and the UI never
offers it. An overlay's **Reset to factory** (or deleting it) removes your
overlay and reveals the seed again. Writes land only in
`~/.config/agenty/{workflows,skills}/`, never in the shipped seeds.

The routes follow the panel's pattern — every one authenticates (401 without
a session) and JSON-guards its body (415 without `Content-Type:
application/json`):

| Route | Does |
|---|---|
| `GET /api/workflows` · `GET /api/skills` | the list: source, extends chain, attached skills, declared tools, and (for skills) the workflows using each |
| `GET /api/workflows/{name}` · `GET /api/skills/{name}` | one entry in full, body included |
| `PUT` / `DELETE /api/workflows/{name}` · `…/skills/{name}` | write or delete — a write to a shipped name creates the user overlay, never touches the seed |
| `GET /api/workflows/{name}/compose` | the composed text section by section — byte-identical to `agenty workflows compose <name>` |
| `POST /api/workflows/{name}/attach` · `…/detach` | copy-on-write: the overlay gains or loses the skill, the seed untouched |

The entry JSON carries the declared `tools:` — forward-compatible metadata;
the screens do not render it yet, and the editor does not expose it as a
structured field (file + `$EDITOR` + the CLI remain the authoring surface).

## The Builder section

The **Builder** screen brings the visual flow builder into the signed-in
web UI. It joins the **Configure** group after Skills (on the panel face it
is a nav entry of its own); the standalone builder face (`agenty builder`)
stays as it is — the section mounts the same embedded assets, so both faces
render the same editor.

- The list shows every flow in both scopes — project
  (`~/.config/agenty/projects/<key>/flows/`) and global (`~/.config/agenty/flows/`) — with
  an All / Project / Global filter and one row per flow: name, block
  summary (blocks, conditions, loops), the origin chip, and **Open**,
  **Export** and **Delete**. A flow that does not parse stays listed with
  its error (only Delete is offered). **New flow** creates the starter
  skeleton (start → end) in the chosen scope and opens the editor on it.
- **Open** embeds the editor as a screen: the same canvas the standalone
  face serves, in an iframe on the same origin — its fetches carry the
  session cookie. **Export** (both the list row's button and the editor's)
  downloads the flow as an `agenty.export/v1` bundle — the one portable
  file shape `agenty flows import` accepts; the server stamps the
  envelope, so the browser never re-defines the bundle shape. Saving,
  validating and compiling happen in the editor, exactly as on the
  standalone face.

The routes follow the panel's pattern — the flows API authenticates like
every other panel route (401 without a session) and its mutations
JSON-guard their body (415 without `Content-Type: application/json`). The
editor document and its two assets (`/builder/`, `/builder/app.css`,
`/builder/app.js`) serve without auth, like the standalone face's: the
document is inert without the API.

| Route | Does |
|---|---|
| `GET /api/flows` | the list: every flow in both scopes, project first, with the block summary — or the parse error |
| `POST /api/flows` | create the starter skeleton (`{name, scope?}` — project by default; 409 if it already exists) |
| `GET /api/flows/{name}?scope=` | one flow in full — with `?bundle=1` the `agenty.export/v1` bundle instead |
| `PUT /api/flows/{name}?scope=` | save the flow document (schema-parsed; its name must match the route's) |
| `DELETE /api/flows/{name}?scope=` | delete the flow |
| `POST /api/flows/{name}/validate` · `…/compile` | the validator's findings; compile writes the workflow to the user catalog and returns its text and path |
| `POST /api/flows/{name}/export` | the body's flow document as an `agenty.export/v1` bundle (the editor's export button) |

## The self-audit screen

The **Audit** screen is the browser face of the self-audit — the pass that
reads this framework's own setup and files findings about it. It joins the
**Operate** group between Watcher and Activity (on the panel face it is a nav
entry of its own). Nothing here re-derives the analysis: the screen reads the
findings store the CLI writes — `~/.local/state/agenty/audit/`, with the
patches beside it — and performs the same three things the terminal does, so a
click and a command stay the same operation.

The screen has three views, all reached from the list:

- **The list** carries the findings worst-first — errors, then warnings, then
  info, newest first inside a group — one row per finding with an area chip,
  its title and its status. Bootstrap findings (area `bootstrap`, the chip
  accented) say whether their setup task is filed and carry a **View task**
  button. Opening the screen marks everything unseen as seen, which is what
  clears the sidebar badge; the findings stay listed, so dismissing one is a
  decision, not a disappearance.
- **The detail** shows what the pass found and the fix in words, then the
  stored patch as a diff. **Apply fix** runs `git apply --check` and then
  `git apply` against the tree the audit resolves as its apply root — the
  repository the process runs in, or `AGENTY_AUDIT_REPO` — with no model in
  the loop: the bytes the pass verified, applied as they are. A patch that no
  longer fits is refused and the finding stays open for the next pass; the
  card spells out both end states (**applied** and **stale**) before you click.
  **Dismiss** records the decision not to act. A bootstrap finding carries no
  patch — its detail shows **The filed setup task** card instead: the board
  task the gap is tracked by, or the note that `agenty bootstrap scan` has not
  filed one yet.
- **The schedule** card round-trips `~/.config/agenty/audit.conf` through the
  line-preserving writer the other config cards use: the timer cadence
  (`AUDIT_ON_CALENDAR`), how long the box must stay idle before a pass runs
  (`AUDIT_IDLE_SAMPLES`), the retry interval (`AUDIT_RETRY_MIN`) and the
  bounded retry window (`AUDIT_RETRY_WINDOW_MIN`). Comments and keys the
  screen does not know survive a save, and a save that changes nothing writes
  nothing. **Scan now** starts one pass — the same path the timer takes — and
  the card polls until it finishes, then reports what it concluded.

The routes follow the panel's pattern — every one authenticates (401 without
a session) and its mutations JSON-guard their body (415 without
`Content-Type: application/json`) — and are mounted verbatim on both faces,
`agenty panel` and `agenty ui` alike:

| Route | Does |
|---|---|
| `GET /api/audit/findings` | the store: findings worst-first, the unseen count, the per-severity counts, the malformed lines skipped, and when the last pass ran. `?mark=seen` marks everything new as seen; `?full=1` inlines each patch's text for the detail view |
| `POST /api/audit/scan` · `GET /api/audit/scan` | start one pass now (202; 409 while one runs) and poll it — running, exit code, what it concluded, its output tail |
| `POST /api/audit/apply` | `{id}` — check then apply the stored patch; 400 without an id, 404 for an unknown one, 409 when it carries no patch or no longer applies |
| `POST /api/audit/dismiss` | `{id}` — record the dismissal |
| `GET /api/config/audit` · `PUT /api/config/audit` | the four knobs plus the scheduler's live status (cadence and where it came from, the timer's installed state, drift, the last pass); the PUT writes them line-preservingly, seeding the template first when the file is absent |

## Notifications settings

The **Notifications** screen is where the two delivery channels and their
shared filter live: the browser card (permission state, the one-press
opt-in, a test notification), the email card (host, port, security, from,
recipients, password, test mail) and the filter list of event kinds that
both channels read. It reads and writes `~/.config/agenty/notify.conf`
through `/api/config/notify` — the same line-preserving writer as every
other conf face: comments and untouched keys survive, re-saving the same
values is a no-op, and the password is write-only (masked on every read,
the `********` sentinel keeps the stored value, never echoed and never
logged).

On the panel face it is a nav entry of its own; on the ui face it hangs off
the Settings hub. The General screen's old read-only Notifications card —
the one pointing at a user-level mail utility outside the framework — is
replaced by a link to this screen.

### The browser channel

The channel is live. While a UI tab is open, a loop (every 15 s, and again
whenever the tab becomes visible) reads the event stream through
`/api/notify/events` and shows the filtered events as notifications: title
`agenty · <kind label>`, body naming the project and the task and saying
where to look, click opening the screen the event came from — a Blocked
task lands on Activity, an engine event on the Dashboard, a reclaimed
session on Sessions. Delivery runs through the service worker served at
`/sw.js` (root scope, so a notification click can reach every screen, `/`
included); the worker is a display only — it never reads the API, the
signed-in page messages it what passed the filter. A reload never replays
history: delivery baselines on the stream's newest event the first time the
channel is armed, and a key set in `localStorage` keeps the same event from
showing twice.

The card restates the four permission states: **not asked yet**,
**allowed**, **blocked**, **unsupported**. Permission is asked for in
exactly one place — the "Enable notifications" press — and never on page
load; the press first queries `navigator.permissions.query` (no dialog)
and raises the browser's own dialog only from `prompt`. A refusal is
explained, not nagged: the card names the site-settings re-allow path and
points at mail, which keeps working. An unsupported browser or a cleartext
origin disables the button with the reason — `GET /api/notify/browser`
reports whether this request's origin is a secure context at all (loopback
and https are; a cleartext LAN address is not, and says why), the enabled
knob, and the effective filter kinds the open tab delivers (an empty filter
means every kind). Once permission is granted the test button fires a real
sample notification through the channel.

Honest scope, stated on the screen itself: browser delivery needs an open
tab (in-tab delivery, not Web Push — a closed tab means the event waits in
`events.log`), which is exactly what the email channel below is for.

### The email channel

The channel is live. Every event that lands on the stream gets a delivery
attempt when the email card is enabled and the kind passes the shared
filter — the same stream and the same filter list the browser channel
reads, so the two channels differ only in transport. A mail's subject is
`[agenty] <kind> — <title>`; the message is a `multipart/alternative`:
the event's prose, its fields (project, task, severity, source, time) and
a pointer to the stream ride as the `text/plain` fallback — byte-identical
to the pre-stylization mail — and the designed `text/html` part renders a
600 px card under the dark brand band: severity pill, meta grid, stream
pointer, email-safe by construction (inline styles, hex colours, no
external resources). Old clients and screen readers get the plain part;
nothing else about the channel changes.

The card's knobs write through the same conf face: host, port, security
(`starttls`, `tls` or `none`), from address, comma-separated recipients and
the password (write-only like every secret — masked on every read, the
`********` sentinel keeps the stored value). TLS is required unless you
explicitly pick `none`: a server that does not offer STARTTLS fails the
send rather than silently downgrading to cleartext, and bounded deadlines
(10 s dial, 30 s conversation) keep a dead mail host from ever stalling a
watcher decision. Every send — the test mail included — is audited to
`watch.log` in the steering lines' format (`[<ts>] [<project|*>] notify:
email <kind> → N recipients`, or `FAILED: <reason>`); a broken mail path
can never turn a successful stream append into a failed decision.

**Send test mail** fires one sample mail — rendered through the same
template as real events, so verifying the channel verifies the real path —
to the configured recipients, and answers honestly: 200 with the recipient
count, 400 naming the knob that is still a template placeholder, 502
carrying the SMTP reason — never a silent drop. The button deliberately ignores the enabled knob and the
filter list: verifying the channel before switching it on is the point.
The password never leaves `notify.conf` — no response, log or message body
ever carries it.

Two steering capabilities live on the API but not on a screen yet:
**spawn** (one spawn now through the daemon's guard chain) and the
**daemon controls** (run one pass now / restart, `POST
/api/ui/daemon`) — a dedicated *Watcher & daemon* operational screen is
planned; until it lands, those actions are reachable only from the CLI
and the API. The nav's **Watcher** entry opens the panel's Watcher
settings screen (cadence knobs, valves, and the rotation-policy knobs
`WATCH_ALLOW_ATTACHED_ROTATION` and `WATCH_DRY_RUN`), not that screen.
Nothing on the UI re-decides: the watcher's decision logic is untouched;
the UI reads state and writes the same markers the CLI writes.

The **session chat API** is API-first in the same way: `GET
/api/ui/transcript/<project>` serves the session's conversation log as an
incremental event batch — each poll returns only what is new since the last,
with the cursor to send back, the session's liveness flag, and an honest
capability gap (`no-conv-log` / `no-conv-files`) when the transcript is not
available. `GET`/`POST /api/ui/message/<project>` read and write the
project's operator-message inbox: one JSON file per message under
`~/.local/state/agenty/messages/<escaped project path>/`, each stamped
`queued` at the POST and `delivered` when the watcher's drain hands it to
the session.

The drain itself runs on the watcher's own tick, in the pass where nothing
else acts on the session, and only when the session sits at its idle REPL
boundary — watcher-owned, not attached to by a human, and no busy marker on
screen. The busy signal is what makes "idle boundary" mean that: the ready
footer is persistent chrome — claude shows it mid-turn too — so the gate
carries the adapter's busy indicator (`busy-pattern`, e.g. "esc to
interrupt", plus the `idle-markers` list) to tell "a turn is running" from
"waiting for input". A mid-turn message simply waits for the next idle
boundary; that wait *is* the mid-turn experience. Delivery injects the
oldest queued message through the watcher's existing chunked send, wrapped
in the marker protocol `[operator message — read and keep in mind] …
[/operator message]`, verifies it with the conversation-log freshness check
(the spawn verify's machinery, with a bounded read — the last MiB of each
log per pass — and the busy-REPL guard on the true busy signal), and
stamps `delivered` + RFC3339 atomically. An unconfirmed delivery is never
stamped — the message stays queued, and a per-message redelivery backoff
(`WATCH_MSG_REDELIVER_MIN`, default 300 s) paces the next attempt, so an
unconfirmable message can never flood; every attempt is recorded ON the
message (attempts + timestamp), which survives a watcher restart. Every
step audits to watch.log before it acts (the `message: delivering …` line
precedes the injection), and the pull/continue prompts carry the matching
standing-guidance sentence, so a message that lands between turns shapes
the work it interrupts.

The chat-style Sessions screen that consumes these routes renders the
transcript as a live conversation: your turns as accent cards, assistant
text as the stream, tool calls as chips whose dot and state follow the
reader's own done / failed / running truth, framework and system notices
as hairline banners interleaved with the conversation in time order. It
polls on the app's ~2 s rhythm, dedupes by stable event id, and yields
auto-scroll the moment you scroll up (a jump-to-latest button resumes
following). The pane tail is never lost: a "Raw terminal" toggle shows it
(with its own way back), and in a capability gap (`no-conv-log` /
`no-conv-files`) it is the only conversation view — an honest note names
the gap and the tail carries the screen. Below the stream sits the
composer: it posts to the message route, shows the inbox's queued /
delivered stamps under the box, and one line says plainly where the words
land — queued for the turn boundary while a tool runs, at the next idle
boundary otherwise. A page reload replays the tab's cached events (the
reader's cursor is server-side state and `since` is advisory, so a reloaded
tab would otherwise watch an empty stream) and then follows live from there.

## The audit trail

Every steering action is written to `~/.local/state/agenty/watch.log`
**before** the action runs, with the acting user and the action —
`steer: pause by <user> (ui)`, `daemon: pass by <user> (ui)` — so anyone
reading the log later can see who did what when. The session chat's writes
follow the same discipline: queuing an operator message
(`POST /api/ui/message/<project>`) appends `message: queued by <user> (ui)
— <the message's first line>` **before** the inbox file exists, so a
refusal and a mid-write crash both leave the trace of who asked for what.
Only the first line rides in the log (capped, ellipsis marked) — the full
text stays in the inbox file, never in watch.log. The Activity screen's log
tail reads the same file. Request logging is method/path/status only: no
bodies, no credentials.

## Relationship to the CLI and the panel

- `agenty watch --status` stays the authoritative view of what the watcher
  decides; the test suite's parity harnesses never invoke the UI.
- `agenty panel` is unchanged: its own localhost face on port 8420, its
  own screens, its own sessions. The UI's Settings section is those
  screens' faces on the same routes — one sign-in covers both, but the
  two commands never share a session.
- Everything the UI steers, the CLI can also do by writing the same
  marker files; the UI is a convenience with an audit trail, not a
  second source of truth.