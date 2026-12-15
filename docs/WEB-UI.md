# Web UI — access guide (LOCA-92)

How to turn on, reach and safely operate the web UI (`agenty ui`) — the
browser face over the whole framework: what is running, what the daemon
decided, and steering it when needed. Design rationale and the API
reference live in `docs/PLAN-web-ui.md`; the runtime design section is
`docs/DESIGN.md` §17. This guide is the operator's map: **read the
security sections before you expose the port.**

## What it is

`agenty ui` is the same Go binary as everything else (`agenty`,
`agenty watch`, `agenty panel`) running a second face: an embedded web
app — three static assets, no network fetches — serving the operational
API. Sign-in is the machine's own OS account through the system PAM
stack; sessions are in-memory tokens (a restart signs everyone out).

It is **additive**: `agenty watch --status` stays the decision oracle,
the CLI stays, and `agenty panel` (localhost-first settings) keeps its
own port, its own cookie and its own sessions. A panel token never
authorizes the UI, and vice versa.

## Enabling it

The service is **OFF by default** — enabling it is a deliberate act
because the default bind is a network bind (see below):

```bash
AGENTY_ENABLE_UI=1 ./install.sh     # seeds + enables agenty-ui.service
systemctl --user start agenty-ui     # or: enable --now in one step
```

Without that opt-in `install.sh` deploys nothing UI-related and nothing
starts at boot. An existing `agenty-ui.service` is never overwritten —
a differing file is left in place for the operator to resolve. To run it
without systemd at all: `agenty ui` in a terminal (same guard applies).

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
| `UI_ALLOW_INSECURE` | — | `1` = opt in to a non-loopback bind without TLS |

The Settings → Access & security card edits these through the same
line-preserving writer the rest of the panel uses (comments and
untouched keys survive; re-saving the same values is a no-op). Saving a
bind/port/TLS change answers `restart_required` — the guard reacts on
the next start, never live.

## The bind guard — fail closed

The default bind is `0.0.0.0`, so a plain `agenty ui` on a reachable
network **refuses to start** until the operator either configures a TLS
pair or opts in with `UI_ALLOW_INSECURE=1`. The refusal names both
knobs. A half-configured or broken TLS pair is also a refusal — never a
silent downgrade to cleartext — even on a loopback bind. Every
non-loopback start, TLS or not, logs a loud warning to the log, and the
cleartext case says so in the same line.

This is the LOCA-32 panel precedent applied to a network service: the
secure posture is the default, the escape hatch is the opt-in, and the
opt-in is loud.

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

The bind guard protects the *process*; the firewall protects the *port*.
Both are expected:

- **Put the box behind a firewall before enabling the service.** The
  refusal message says this verbatim; treat it as instructions.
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

## `UI_ALLOW_INSECURE=1` — what it exposes, stated plainly

Setting it satisfies the bind guard for a non-loopback bind **without
TLS**. What that means in practice:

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

Use it only on a trusted, segmented LAN you control, only as long as
you need it, and prefer a loopback bind plus an SSH tunnel when the
client and server are the same operator. There is no partial mode: the
flag is all-or-nothing for the bind guard, and TLS remains the default
posture for a reason.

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
| **Dashboard** | engine / sessions / watcher / queue stat cards; the projects table (the `--status` decision table rendered); log tail; machine facts | — |
| **Sessions** | the per-project list; the selected session's pane tail, markers and decision trace | pause / resume / rotate / stop |
| **Activity** | log tail with follow, last-pass counters, read-only board queue, recent decisions | — |
| **Settings** | the access & security card, signed-in sessions, and the ten panel screens folded in under one sign-in | whatever the panel screens edit (config writes) |

Two steering capabilities live on the API but not on a screen yet:
**spawn** (one spawn now through the daemon's guard chain) and the
**daemon controls** (run one pass now / restart, `POST
/api/ui/daemon`) — the dedicated *Watcher & daemon* operational screen
from the design (doop frame 27) is the separate outcome task **LOCA-94**
and is not implemented yet; until it lands, those actions are reachable
only from the CLI and the API. The nav's **Watcher** entry opens the
panel's Watcher settings screen (cadence knobs and valves), not that
screen. Nothing on the UI re-decides: the watcher's decision logic is
untouched; the UI reads state and writes the same markers the CLI writes.

## The audit trail

Every steering action is written to `~/.local/state/agenty/watch.log`
**before** the action runs, with the acting user and the action —
`steer: pause by <user> (ui)`, `daemon: pass by <user> (ui)` — so an
operator reading the log later can see who did what when. The Activity
screen's log tail reads the same file. Request logging is method/path/
status only: no bodies, no credentials.

## Relationship to the CLI and the panel

- `agenty watch --status` stays the byte-parity oracle for watcher
  decisions; the parity harnesses never invoke the UI.
- `agenty panel` is unchanged: its own localhost face on port 8420, its
  own ten screens, its own sessions. The UI's Settings section is those
  screens' faces on the same routes — one sign-in covers both, but the
  two commands never share a session.
- Everything the UI steers, the CLI can also do by writing the same
  marker files; the UI is a convenience with an audit trail, not a
  second source of truth.