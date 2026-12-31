# Plan — stylized email: HTML+CSS notification mail (LOCA-272)

**Status:** planned 2026-12-31 — outcome 1 (template + renderer + multipart
message) landed together with the channel wiring in LOCA-274; outcome 2 (sink-level
assertions + docs) lands in LOCA-275; outcome 3 is the final verification
(LOCA-276). The design and this plan are the story's deliverable, the
implementation landed through the outcome tasks below. **Design:** doop canvas "agenty — settings panel" (`MgQy45lKWS`), page
"Stylized email (LOCA-272)" — frame **60** (`9ZLvL3EKGs`, the full mail),
**61** (`z6JokJdDte`, severity variants), **62** (`0EDqmvhDQx`, anatomy &
email-safe rules).

## 1. Problem

The email notification channel (LOCA-127) delivers `text/plain` only: a header
block, then prose and `key: value` lines. It works, and the plain part is worth
keeping — but in a phone inbox or webmail the mail reads as a wall of text:
severity is a word in a line, the project and task are labels, and nothing says
"this needs you" at a glance. The ask (LOCA-272) is stylized **HTML+CSS** mail
instead of plain text: design the template, and make the framework use it when
the email channel is configured.

**Reading of "core skill":** in this framework the email channel is code, not a
prompt-composition skill — no agent prompt sends mail, the daemon does. The
deliverable is therefore the framework's stylized-mail *capability*: a designed
template, a renderer, and the wiring that makes the configured channel use it.
The design rules that keep future extensions consistent live in frame 62 and in
`docs/DESIGN.md`, which is where a skill-like guide belongs for a code feature.

## 2. Concept — one template, one multipart message, no new knobs

1. **The template** — one 600 px table-based mail: a dark brand header band
   (wordmark with the amber "y", severity pill at right, a 3 px severity rule
   beneath), a white card (kind label, title, detail prose, meta grid: project
   / task / severity / source / when), and a footer (stream pointer, audit
   note, sign-off). Email-safe by construction: tables, inline styles, hex
   colours, no external resources, system font stacks (frame 62 is the spec).
2. **multipart/alternative** — the message gains a second part. The existing
   `text/plain` body stays **byte-identical** to today's (the fallback part,
   and what old clients and screen readers get); the `text/html` part is the
   template render. One fixed boundary string. Subject, headers, watch.log
   audit lines, `notify.conf` knobs and the filter list are **unchanged** —
   there is no new opt-in: the channel is styled the moment it is configured,
   which is what the task asks for.
3. **The renderer** — a pure function mapping `notifyEvent` → HTML: every field
   HTML-escaped, severity colour chosen per kind severity (info → muted stone
   `#a09a8b`, warn → brass amber `#e8a33d`, critical → oxide red `#e0705f`),
   template filled. The "Send test mail" button renders through the same
   template, so verifying the channel verifies the real path.
4. **Why a light body under a dark band** — mail clients force dark mode and
   strip most CSS; a warm paper body with explicit backgrounds on every table
   stays legible everywhere, while the band keeps the mail recognisably agenty
   (a decision recorded on the canvas).

## 3. Components

| Piece | Where | Notes |
|---|---|---|
| Template + renderer | `go/cmd/agenty/email_template.go` (new) | the template as a `text/template` over a raw-string HTML (single source, unit-testable; a `go:embed` asset would be equivalent); the renderer escapes fields and picks the severity colour |
| Multipart message | `go/cmd/agenty/notify_email.go` | `notifyEmailMessage` grows the HTML part: `multipart/alternative`, plain part byte-identical to today, fixed boundary; header CRLF refusal unchanged |
| Event + test mail | `go/cmd/agenty/notify_email.go` | `notifyEmailDeliver` and `handleNotifyTest` render through the template; audit lines and the 400/502 shapes unchanged |
| Tests | `go/cmd/agenty/notify_email_test.go`, `tests/notify.sh` | unit: multipart structure, escaping, severity colours, plain part unchanged; sink-level: both MIME parts present, HTML markup asserted, test mail renders the template |
| Docs | `docs/DESIGN.md`, `docs/WEB-UI.md`, `README.md` | the notification section describes the multipart stylized mail; any settings copy promising plain text is corrected in the same task |

## 4. Outcome breakdown (dependency order = pull order)

1. **Template + renderer + multipart message** — the email-safe HTML template,
   the renderer, and the multipart builder with the plain part frozen. Red
   tests first, then the minimal implementation.
2. **Channel wiring + test mail + docs** — event mail and the test mail go
   through the template; sink-level checks in `tests/notify.sh`; the docs above
   updated in the same task; the full gate green once at the end.
3. **Final verification** (created last) — parks itself in **Blocked** at its
   first run while any outcome task is open, per `docs/STORY-PROCEDURE.md`.

## 5. Design reference

doop canvas `MgQy45lKWS`, page "Stylized email (LOCA-272)":

- **60 · Email template — event notification** (`9ZLvL3EKGs`) — the full mail
  at 600 px: header band, card, meta grid, footer.
- **61 · Email template — severity variants** (`z6JokJdDte`) — info / warn /
  critical: the pill and the 3 px rule are the only severity-shaped parts.
- **62 · Email template — anatomy & rules** (`0EDqmvhDQx`) — structure, the
  literal hex palette the shipped template carries, and the email-safe rules.

## 6. Non-goals

- Per-kind or per-project template variants beyond the severity colour — one
  layout, severity is the only variable axis.
- Tracking pixels, open/click analytics, AMP for Email — operational mail,
  not marketing; a remote image would also be blocked by default in most
  clients.
- Changing which events exist, their severities, the filter list or the config
  knobs; the stream and the filter are untouched.
- Digests, quiet hours, per-project routing — already out of scope in
  `docs/PLAN-notifications.md`.