# Plan — verify the shipped agent adapters before the open-source release (LOCA-206)

- **Story:** LOCA-206 "Verify supported adapters for famous ai agents work"
  (sprint: Open-Source Release)
- **Date:** 2026-12-22
- **Status:** plan committed on `feature/loca-206-adapter-verification`

## Problem

The framework ships **three agent adapters** — `claude-code`, `opencode` and
`pi` (`agents/<id>/meta.json`, contract in `docs/AGENT-PLUGINS.md`). Only
`claude-code` has ever been exercised end to end on this machine: every
battle-tested path — spawn, prompt delivery, tmux observation, transcript
capture — has run against the Claude Code CLI and the local vLLM engine.

The open-source release is imminent, and the README already tells the world
that other agents "plug in through the agent registry" (README,
Requirements). If `opencode` or `pi` cannot actually run a framework session
against the local engine — or run but the watcher cannot see them — the
release ships a claim the framework cannot keep. Nobody has run those
adapters against the engine on a real machine; the adapters' observation
patterns, transcript wiring and engine plumbing are untested assumptions.

Two concrete gaps make this more than a formality:

1. **Engine wiring is adapter-specific and only claude-code has it.** The
   wrapper injects the engine URL, API key and model into the agent process
   only through the adapter's `env-roles` block (`go/cmd/agenty/wrapper.go`,
   env construction). `agents/claude-code/meta.json` carries a full
   `env-roles`; `agents/opencode/meta.json` and `agents/pi/meta.json` carry
   **none**. So for opencode and pi the framework injects no engine
   endpoint at all — each agent must be pointed at `http://localhost:8000`
   through its own configuration (opencode: provider config; pi:
   provider/model flags or its own config), or the session fails at the
   first model call. Whether that native-config path works, and what it
   requires, is exactly what has never been checked.
2. **Observation is pattern-matched per adapter and untested for both.** The
   watcher decides spawn/ready/busy/idle from adapter regexes (`ready-pattern`,
   `busy-pattern`, `idle-markers`, `idle-prompt`, `proc-pattern`) and reads
   transcripts from `conv-log-dir`. opencode's meta declares a ready pattern
   (`ctrl+p commands`) and no busy pattern; pi declares a ready pattern
   (a `───` rule) and one idle marker. Whether those match what the real TUIs
   print today (opencode 1.19.6, pi 1.10.0 — versions verified on this
   machine 2026-12-22) is unverified. A mismatch means the watcher parks,
   re-spawns or misreads the session even when the agent itself works.

## Concept

Verify each non-Claude adapter **end to end against the live local vLLM
engine** (`http://localhost:8000`, model
`local-inference-lab/Qwen4-35B-A3B-NVFP4`), through the framework's own
machinery — not by hand-running the agent CLI. "Verified" means all four
layers hold, or every failure is written down as a follow-up bug task:

1. **Engine wiring** — the agent process actually talks to the local engine.
   For opencode/pi this is their native configuration path (the framework
   injects nothing); the outcome task determines and documents what config
   each agent needs, and whether the framework should grow `env-roles` for
   them (a design question for a follow-up task, not an assumption here).
2. **Spawn** — `agenty agents select <id>` pins the adapter; the wrapper
   spawns a real tmux session; the agent starts and reaches its ready state
   (adapter `ready-pattern` matches real output); the framework prompt is
   delivered (`prompt-mode: file`).
3. **Turn + observation** — a real prompt gets a real model answer; the
   watcher's busy/idle signals behave (no phantom idle, no stuck busy);
   `agenty watch --status` tells the truth about the session.
4. **Transcript capture** — the session's conversation is captured where the
   adapter declares it (pi: `~/.pi/agent/sessions/...`; opencode: its own
   session store — the adapter meta declares no `conv-log-dir` today, which
   the verification must resolve as "works via X" or "missing, bug task").

The verification runs on this machine, artifacts (session captures,
screenshots of the TUI state, `watch --status` output) into `.mcp/` at the
repo root (git-ignored). Findings are recorded as a short report appended to
the plan document by the outcome task that found them, and **every defect
becomes a `Bug` task in the sprint's Todo lane** with a full description
(where / what / impact / suggested fix / acceptance criteria) — bugs never
stay as private notes.

## Components

- **Adapter contract** — `agents/<id>/meta.json`: launch args/env/flags,
  `env-roles` (engine URL, API key, model vars, caps), observation patterns,
  `conv-log-dir`, `prompt-mode`. Loader and resolver:
  `go/cmd/agenty/agents.go`; shipped registry: `agents/`.
- **Resolution** — `~/.config/agenty/agents.json` (`candidates` +
  `selected`); one algorithm on every surface; `agenty agents list/check/
  select/current` are the CLI surfaces. Availability is a PATH check;
  `check --probe` runs `<binary> --version`.
- **Wrapper spawn + env construction** — `go/cmd/agenty/wrapper.go`: static
  `launch-env`, `env-roles` injection (only outside harness mode), caps
  clamping against the engine's `max_model_len`, tmux `-e` env list,
  prompt-mode file delivery.
- **Watcher observation** — ready/busy/idle regexes, proc patterns,
  transcript readers (`go/cmd/agenty/transcript.go`), decision table
  (`agenty watch --status`).
- **Agent-native configuration** — opencode's provider/credential management
  (`opencode providers`, `opencode models`) and pi's provider/model options
  (`--provider`, `--model`, `--api-key`, env-var defaults) are the only
  engine-wiring paths for these two adapters today.
- **README** — Requirements section: the adapter list is a parenthetical
  ("opencode, pi, …"); no per-adapter status; no operating-system support
  statement beyond "Linux with a systemd user manager"; no Windows/macOS
  position or future plan.
- **Test surface** — `tests/smoke.sh` covers the registry/loader (seeded
  config, shipped adapters drift-checked) but no runtime session for
  opencode/pi; the Go suites (`agents_test.go`, `agents_shipped_test.go`,
  `transcript_test.go`) cover contract and parsing, not live behavior. The
  verification is therefore necessarily live, and its reusable residue
  (checks that should gate future changes) lands with each defect fix.

## Outcome breakdown

One task per outcome, created in the Open-Source Release sprint's Todo lane
in dependency order (task numbers ascend with pull order); each carries its
own dependency line. This story has **no UI/UX** — no doop design step
(story procedure step 2 does not apply).

- **O1 — Verify the `opencode` adapter end to end against the local vLLM**
  (plan §Concept layers 1–4). Engine wiring through opencode's native
  provider config, framework spawn via `agenty`, observation signals,
  transcript capture; report appended to this document; every defect filed
  as a Bug task. *Depends on: nothing (first pull).*
- **O2 — Verify the `pi` adapter end to end against the local vLLM**
  (same layers). *Depends on: nothing — but runs after O1 by task order so
  the engine stays uncontended and O1's findings (e.g. env or config shape)
  inform it.*
- **O3 — README: supported adapters, OS support status, future plans**
  (plan §Components/README). List the supported agent adapters with their
  verification status, state the operating systems the framework supports
  today (Linux + systemd user manager; Windows/macOS unsupported and
  untested) and the future plan for them. *Depends on: O1, O2 — the status
  column must reflect the verification results, not guesses.*
- **O4 — Final verification (created last, highest task number).**
  Lifecycle rule: at its first verification run, if any outcome task (O1–O3,
  plus any Bug tasks the verification filed) is still open, the verification
  task posts the outstanding list once on itself and moves to **Blocked**;
  it is re-run once the outcomes land and may then reach Done — never Done
  while outcome tasks remain open.

Bug-fix tasks discovered by O1/O2 are filed in the same Todo lane as they
are found and are picked up through the normal loop; O4's re-run accounts
for them.

## Verification approach (for the outcome tasks)

Per adapter, on this machine, against the live engine:

1. Preflight: `agenty agents list` / `check --probe` show the adapter; the
   engine answers `/v1/models`.
2. Point the agent at the engine through its native config (document the
   exact config used — it becomes the documented requirement).
3. `agenty agents select <id>`; spawn a framework session on a throwaway
   project dir; deliver a prompt; capture the TUI state and the model's
   answer (`.mcp/` artifacts).
4. Watch the watcher: `agenty watch --status` and `watch.log` — ready
   detected, turn observed, idle detected, no spurious re-spawn.
5. Confirm transcript capture matches the adapter declaration.
6. Restore `selected` to `claude-code` when done (the machine's pinned
   agent) — the outcome task must not leave the machine's agent selection
   changed.

## Risks / notes

- The engine is shared with the live watcher-managed sessions; verification
  sessions are short, on throwaway dirs, and selected is restored.
- If an adapter cannot be made to work at all (e.g. its TUI never matches
  the ready pattern), that is a finding, not a dead end: file the Bug task
  with the observed behavior; O3 records the honest status.
- Version drift: opencode and pi are fast-moving CLIs; the report records
  the exact versions verified (`opencode 1.19.6`, `pi 1.10.0`,
  `claude 2.1.337` at plan time) so a later failure has a baseline.