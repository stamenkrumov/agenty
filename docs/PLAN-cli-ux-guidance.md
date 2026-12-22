# Plan — CLI UX guidance: brand, colour, and end-user voice (LOCA-97)

Story task **LOCA-97** (sprint *Web UI*). This document is the source the
outcome breakdown (§6) is derived from; the design it refers to lives in the
doop canvas **"agenty — settings panel"** (`MgQy45lKWS`), page
**"CLI UX (LOCA-97)"**, frames **29 · `agenty ui` — start, 30 · `agenty ui` —
network warning, 31 · `agenty ui` — help, 32 · UI mode — sign-in & guidance**.

## 1. Problem

`agenty ui` starts a server the operator then has to *guess* how to reach.
What the terminal shows today is one log-style line:

    agenty ui listening on 127.0.0.1:8421 (settings from cli; session TTL
    480m; config dir /home/<user>/.config/agenty; TLS: no; PAM oracle:
    /usr/bin/sudo)

That line answers questions the operator did not ask (where the settings
came from, what the PAM oracle path is) and omits the one they do: **what URL
do I open, and what do I type to get in?** The port is buried inside an
address; the sign-in model (machine account + password) is never mentioned;
there is no "how do I stop this" hint.

The bind warning that follows a network start has the same problem inverted:
it is thorough but reads like an internal policy document — it names the
task that introduced it ("LOCA-96 bind policy: warn and allow") and describes
mechanism ("fail-closed refusal is gone") instead of telling a person what is
exposed and the two commands that narrow it.

The `--help` text is a wall of the same register: LOCA references, internal
story history, and knob tables before the user-facing sentence "open
http://…:8421".

None of the framework's terminal surfaces carry any brand: no banner, no
colour, no visual signature — every command prints plain muted text, so the
terminal cannot tell at a glance which tool spoke.

The operator's ask (LOCA-97): the CLI must show enough guidance to use the
product — the port, the URL, how to sign in — the disclaimers must read as
information for a person, not internal notes, and the terminal should look
branded: a small discrete ASCII banner, with colour. And these rules apply to
**every user-facing place in the framework**, the web UI mode included.

## 2. Concept — four rules, one shared presentation layer

The story is not four copy edits; it is a small set of conceptual rules that
every user-facing surface then follows. They are stated once here and
implemented once, as a shared presentation layer in the Go binary
(`go/cmd/agenty`), so "apply everywhere" is a property of the code, not a
per-command effort.

- **R1 — End-user voice.** Every user-facing message answers *what happened*
  and *what do I do next* in plain language. Internal identifiers (LOCA-n
  references, policy names, mechanism history, "fail closed", oracle paths)
  belong in code comments, docs and the journal log — never in the default
  terminal surface or the help text a person reads first.
- **R2 — Actionable guidance.** When the next step is a human action, the
  message states it with the concrete value: the URL **with the port**, the
  sign-in model, the exact commands that change behaviour. A warning that
  names a risk must name the command that removes it.
- **R3 — Brand.** A small, discrete ASCII banner marks the framework's
  presence on start-up surfaces, in the canvas's design language (brass amber
  on the warm near-black ground). Discrete means two or three lines, never a
  wall of figlet.
- **R4 — Colour with discipline.** ANSI colour only when stdout is a TTY and
  `NO_COLOR` is unset; piped output, log files and the journal stay plain.
  Colour carries meaning the way the canvas tokens do: amber = brand/action,
  sage = healthy, oxide red = exposure/error, faint = meta.
- **R5 — UI-mode parity.** The web UI follows the same rules in its own
  medium: sign-in guidance before the password is typed, end-user wording on
  every screen, the same brand mark.

The split that makes R1 work without losing information: **the terminal is
for the person, the journal is for the machine.** The structured start-up
line (settings source, TTL, config dir, PAM oracle) keeps going to the journal
via `logf` exactly as today — operators and `watch.log` readers lose nothing —
while the terminal gets the banner plus a guidance block instead. Internal
detail stays one `--verbose` flag away for the rare person who wants it.

## 3. Components

All in the Go binary; no new services, no new config knobs.

1. **`cliui` presentation layer** (new, `go/cmd/agenty/cliui.go`):
   - `Banner(version string)` — the discrete ASCII wordmark, amber when
     colour is on.
   - Colour helpers (`amber/sage/red/dim/bold`) gated by a single
     `colourOn()` check: stdout is a TTY **and** `NO_COLOR` is unset **and**
     `TERM != dumb`. One gate, reused everywhere, so R4 has one implementation.
   - `Guide(lines)` — the guidance block renderer: each line is a verb phrase
     with its concrete value (R2), indented under the banner.
   - A `--verbose` escape hatch for the internal start-up detail (which
     surfaces keep it is per-command; `agenty ui` is the first).
2. **`agenty ui` start-up** (frame 29): banner → guidance block —
   `Open the UI: http://<bind>:<port>` (the URL is the product; it is the
   first line, in amber), `Sign in with your machine account — the user you
   log in with on this machine`, `Press Ctrl-C to stop` — then nothing else
   on the terminal. The journal line is unchanged.
3. **The bind warning, rewritten** (frame 30): on a non-loopback bind the
   warning keeps its force and gains R1/R2 — what is exposed (the address and
   port, in plain words), whether it is encrypted, and the two commands that
   narrow it (`--local`, `--network <addr>`). No policy names, no mechanism
   history. The journal copy may stay technical; the terminal copy is the
   person-facing one.
4. **`agenty ui --help`, rewritten** (frame 31): the help page leads with
   what the command does in one sentence and how to use it (open the URL,
   sign in), then the flags, then the knobs. LOCA references and story
   history come out; the knob table stays (it is reference material a person
   reads on purpose).
5. **The rest of the framework** (R1–R4 applied per surface):
   - `agenty panel` — the same start-up treatment and warning rewrite as
     `agenty ui` (it is the same server shape with a localhost face).
   - The wrapper (`agenty`), `agenty setup`, `agenty tools/agents/
     endpoints/watchers`, and the watcher's pause/resume/spawn notices —
     banner + colour + guidance where a human reads them at a terminal.
   - **Constraint:** `usageText` (watch `--help`) is byte-guarded against the
     bash oracle (LOCA-86, `tests/go-status-parity.sh`); it changes only as a
     paired edit of both surfaces, or not at all. The plan prefers leaving
     the oracle-guarded watch usage untouched and branding the surfaces that
     are not parity-pinned.
6. **UI mode** (frame 32): the sign-in card keeps its brand mark and gains
   the guidance rule in web form — the card already names bind and transport
   before the password is typed; the wording audit removes any remaining
   internal register from the screens, and the brand mark is the same mark
   the CLI banner carries.

## 4. What does not change

- The bind policy itself (LOCA-96 warn-and-allow) — this story rewrites its
  *wording*, never its behaviour.
- The journal log lines and their formats — `watch.log` readers, the parity
  harnesses and systemd keep seeing today's lines.
- The web UI's information architecture and screens (LOCA-88…91) — the UI
  pass is wording, guidance and brand, not new screens.
- Exit codes, flag names, config precedence — nothing behavioural.

## 5. Verification

Each outcome task lands with its check in the existing suite (the repo's TDD
rule): `tests/smoke.sh` gains a CLI-voice section that fails when a
user-facing surface regresses — the start-up guidance block present with the
port, the banner gated on TTY/NO_COLOR, the warning free of policy names,
`--help` free of LOCA references. The Go parity harnesses stay green
(terminal copy is not journal copy). The final verification task re-runs the
gate and audits every surface against R1–R5.

## 6. Outcome breakdown (→ paca tasks, Web UI sprint Todo lane)

Dependency order — task numbers ascend with pull order:

1. **Shared CLI presentation layer** — `cliui` (banner, colour gate,
   guidance renderer, `--verbose`), the smoke section that pins the rules,
   and the voice convention written down (this §2). Frame 29 is the
   reference. *No user surface changes yet.*
2. **`agenty ui` — start-up, warning, help** — the start-up card (URL with
   port, sign-in, stop), the rewritten bind warning, the rewritten `--help`;
   journal line unchanged. Frames 29–31.
3. **`agenty panel` — same treatment** — start-up card and warning rewrite
   on the panel's localhost face; its help gets the same voice pass.
4. **The rest of the terminal surfaces** — wrapper, setup wizard, tools /
   agents / endpoints / watchers CLIs, watcher notices: banner + colour +
   guidance where a human reads them; the parity-pinned watch usage left
   alone (§3.5).
5. **UI mode** — the web UI pass: wording audit, sign-in guidance, the
   shared brand mark. Frame 32.
6. **Final verification** — created last; parks in Blocked at its first run
   while any outcome above is open, re-runs once they land (the standing
   lifecycle rule).

## 7. Non-goals (v1)

- A colour theme system beyond the four semantic colours (R4).
- Rebranding the web UI's screens or its navigation.
- Changing any bind, TLS or auth behaviour (LOCA-96 stands).
- Touching the bash oracle's usage text (§3.5 constraint).

## 8. Risks / open questions

- **Banner taste.** "Small discrete" is the operator's word; the exact
  glyphs are a design call — frame 29 shows the proposed mark. If the
  operator wants a different mark, it is one constant.
- **Colour in systemd journals.** The daemon's output is not a TTY, so the
  gate makes daemon-side output plain automatically; interactive commands
  get colour. This is the intended split, not a loophole.
- **Scope creep on "everywhere".** The inventory in §3.5 is the boundary; a
  surface not on it does not change in this story.