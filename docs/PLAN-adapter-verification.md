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

## O1 findings report — opencode adapter verified end to end (LOCA-209)

- **Date:** 2026-12-22 · **opencode:** 1.19.6 · **engine:**
  `http://localhost:8000` serving `local-inference-lab/Qwen4-35B-A3B-NVFP4`
- **Verdict:** the opencode adapter works end to end through the framework's
  own machinery. Two defects found and filed: **LOCA-221** (prompt delivered
  twice) and **LOCA-222** (selection switch kills other agents' sessions).
  Both are in this sprint's Todo lane; O4's re-run accounts for them.

### Layer 1 — engine wiring: PASS

opencode has no `env-roles`; the framework injects no engine endpoint. The
native config path works and is the documented requirement — this is the
exact wiring (`~/.config/opencode/opencode.json`):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "model": "openai/local-inference-lab/Qwen4-35B-A3B-NVFP4",
  "provider": {
    "openai": {
      "name": "Local vLLM",
      "options": { "baseURL": "http://localhost:8000/v1", "apiKey": "vllm" },
      "models": {
        "local-inference-lab/Qwen4-35B-A3B-NVFP4": { "name": "Qwen4-35B-A3B" }
      }
    }
  }
}
```

The local engine's auth is a fixed dummy key (`vllm`), so any non-empty value
satisfies it. Proof at two levels: opencode's own log shows
`loading path=…/opencode.json` and the model call streaming through
`providerID=openai modelID=local-inference-lab/Qwen4-35B-A3B-NVFP4`; the TUI
footer shows `Local vLLM` / `Qwen4-35B-A3B`. Whether the framework should grow
`env-roles` for opencode (so the engine URL/key arrive without hand config)
remains a design question for a follow-up, as the plan states.

### Layer 2 — spawn: PASS

`agenty agents select opencode` + a framework session spawn (custom watcher
`opencode-e2e`, throwaway dir): wrapper → tmux → ready-pattern `ctrl+p
commands` matched → prompt-mode file delivery. The spawn is clean; the only
defect is in submission *confirmation* (LOCA-221, layer 3).

### Layer 3 — turn + observation: PASS with one defect (LOCA-221)

A real prompt got a real model answer (`OPENCODE-E2E-OK`, token records in
the session store). Signal characterization for the adapter:

- **Busy marker `esc interrupt` is real and mid-turn** — opencode's TUI shows
  `esc interrupt` next to the progress footer while generating; the pane
  timeline captured it during a 3.9 s turn.
- **The ready pattern `ctrl+p commands` is persistent chrome** — it is on
  screen mid-turn and at idle alike, so ready alone cannot distinguish the
  two; only the busy marker can.

**Defect (LOCA-221):** without a `conv-log-dir` the submission verify can
never succeed, and the busy guard is consulted once, after the 15 s window —
so a fast turn (this engine answers in 1–4 s) looks idle at check time and the
loop re-types, delivering the prompt **twice**. Reproduced under control
(20:19 run: two identical user messages in the session store, 30 s apart; the
final log line falsely reports "not confirmed after 3 attempts"). The fix
direction — poll the busy signal during the window — is in the bug task.
claude-code and pi declare `conv-log-dir` and are unaffected.

### Layer 4 — transcript capture: PASS (SQLite, by design)

opencode keeps its conversation in SQLite — `~/.local/share/opencode/opencode.db`
(tables `session` / `message` / `part`; message bodies are JSON in `data`, so
queries need `json_extract(m.data,'$.role')`). The adapter meta declares no
`conv-log-dir`, and that is accurate: the framework treats it as "a shipped
fact, not a gap" and skips transcript reading honestly with logged lines. The
plan's open question resolves as **"works via the SQLite store"** — no bug
task; the store's location is now documented here as the reference for anyone
auditing an opencode session after the fact.

### Method notes (for LOCA-210, pi)

Selection switching is **unsafe with the daemon running** until LOCA-222 is
fixed: with opencode selected, the daemon judged three healthy claude-code
sessions EXITED and reclaimed them (observed 19:11:34–37). The safe procedure
used here: `systemctl --user stop agenty-watch` for the test window → run the
verification → restore selection to claude-code → restart the daemon. The
watcher daemon's state is file-based, so stopping it disturbs nothing; live
sessions are untouched.

### Restore + cleanup (per plan §Verification step 6)

`selected` restored to `claude-code` (19:38); test session killed; custom
watcher `opencode-e2e` removed (`agenty watchers remove`); `/tmp` throwaway
dirs deleted; daemon active and healthy (`watch --status` renders, live
sessions RUNNING). Evidence artifacts kept in `.mcp/loca209-*` and the
watcher state dir for audit; the operator's `opencode.json` stays in place as
the documented wiring.

## O1 reverify report — opencode re-verified after the watcher fixes (LOCA-209, reopened)

- **Date:** 2026-12-23 · **opencode:** 1.19.6 · **engine:**
  `http://localhost:8000` serving `local-inference-lab/Qwen4-35B-A3B-NVFP4`
  · **framework build:** v1.0.11 (the fixes below all shipped in ≤ v1.0.11).
- **Why:** the operator reopened the task on 2026-12-22 20:33 — "Reverify
  after all fixes." The original O1 run (above) found LOCA-221 (double
  prompt) and LOCA-222 (selection switch reclaims other agents' sessions);
  both are fixed, and with them the watcher criticals LOCA-223/224/225.
  This re-run exercises all four layers again on the fixed stack, with the
  two fixes as explicit test targets.
- **Verdict: all four layers PASS; both fixes confirmed under live
  conditions. No new defects found — no Bug tasks filed from this run.**

### LOCA-221 fix (no double prompt) — CONFIRMED

The submission verify now polls the pane's busy signal **during** the window
when the adapter declares no `conv-log-dir` (a running turn is proof the
Enter landed). Live evidence from the reverify spawn (04:32:30):

- watcher log: `spawn attempt 1: REPL is BUSY during the verify window (turn
  running) — treating the prompt as submitted (duplicate-prompt guard,
  LOCA-11/221)` — attempt 1, no retries, no "not confirmed" line.
- opencode session store: **exactly one user message + one assistant message**
  for the reverify session (`ses_d5f41c6…`); the original bug run had two
  user messages 30 s apart. The assistant part's text is the requested
  marker line, verbatim.

The honest degradation lines remain for the no-conv-channel case
("submission verify skipped — agent declares no conversation-log dir"), and
the busy channel is what closes the gap. claude-code/pi behavior is unchanged
(they have a conv channel; the fix's poll rule only applies without one).

### LOCA-222 fix (per-session agent judgment) — CONFIRMED

The original run's method note required stopping the daemon for the test
window: with opencode selected, the daemon judged three healthy claude-code
sessions EXITED and reclaimed them within seconds. **That procedure is now
superseded.** This reverify switched the selection to opencode with the
daemon **running** (the real operating condition) and observed:

- both live claude-code sessions (`ag-linux-phone`, `ag-agenty`) stayed
  `RUNNING [agent=claude-code]` across poll cycles — judged under their own
  pinned agent, never under the selected opencode pattern;
- `watch.log` shows no reclaim/kill of any session in the whole window
  (04:31–04:35); the only stops are ordinary handoff rotations of the
  linux-phone project (grace path, fresh handoff hashes).

LOCA-224 extends the same pin to the idle and conversation-log decision
surfaces; the reverify exercised both sides — the opencode e2e session was
judged under opencode (custom-watcher state: live, pane pid), the rotation
watcher's sessions under claude-code. The e2e session showed no phantom
idle, no stuck busy (`watchers status`: live, `last attempt: never`), and
the next-due schedule untouched (30d).

### Layers 1–4 on the fixed build — all PASS

1. **Engine wiring** — unchanged from O1: the native provider config
   (`~/.config/opencode/opencode.json`, quoted in the O1 report) is the
   documented requirement; the reverify run's TUI footer shows
   `Local vLLM / Qwen4-35B-A3B` and the answer streamed through the local
   provider. The open design question (should the framework grow
   `env-roles` for opencode/pi?) is untouched by this reverify — it stays
   with LOCA-227.
2. **Spawn** — `agenty agents select opencode` → throwaway custom watcher
   (`opencode-e2e`, dir `/tmp/agenty-opencode-e2e`, 30d schedule) →
   `agenty watchers run` → wrapper → tmux → ready pattern `ctrl+p commands`
   matched → prompt-mode file delivery (flattened to 263 chars), rc=0.
3. **Turn + observation** — real prompt, real answer (`OPENCODE-E2E-REVERIFY-OK`,
   3.9 s turn, `Thought · 982ms`); busy signal real (the verify window's
   in-window BUSY read proves it mid-turn); idle state reached normally.
4. **Transcript capture** — unchanged: opencode's conversation lives in
   SQLite (`~/.local/share/opencode/opencode.db`); the adapter's missing
   `conv-log-dir` remains accurate by design, and the store holds the full
   turn (user message, reasoning, the marker text, step records).

### Method notes update (for LOCA-210, pi)

The O1 report's safety rule ("stop the daemon for the test window") was a
workaround for LOCA-222, not a property of opencode. With the fix deployed
and confirmed here, selection switching with the daemon running is the
normal operating condition — the reverify ran exactly that way and no live
session was disturbed. LOCA-210 may use the same procedure (daemon up,
selection switched for the test window, restored after); the stop-the-daemon
procedure remains available as a conservative option.

### Restore + cleanup (reverify)

Test session killed; watcher `opencode-e2e` removed; its state files
archived to `.mcp/loca209-reverify/old-state/` then deleted (the leftover
the earlier cleanup note asked to remove); `/tmp/agenty-opencode-e2e`
deleted; `selected` restored to `claude-code` (verified with
`agenty agents current`); all pre-existing live sessions survived the whole
window. Evidence artifacts in `.mcp/loca209-reverify/` (baseline status,
spawn log, pane capture, watchers status, DB dumps, reclaim scan).

### LOCA-235 addendum — opencode engine wiring becomes framework-injected (2026-12-24)

The open design question in the O1 report ("should the framework grow
`env-roles` for opencode?") is decided and shipped. The operator's ruling on
the LOCA-227 thread (option A, 2026-12-23) adds one optional env-roles pair —
`config-content-var` + `config-content-template` — for agents whose model can
only arrive through their config document: the framework substitutes
`{{MODEL}}`/`{{BASE_URL}}`/`{{API_KEY}}` into the template and exports the
rendered document under the declared var. The template is data in meta.json,
so env construction stays adapter-generic; an exported value still wins over
the rendered document (the parity contract); harness mode keeps endpoint roles
unset (LOCA-107). Half a pair is a validation error, never a silent skip.

The shipped opencode adapter now declares it (`agents/opencode/meta.json`):
`OPENAI_BASE_URL` + `OPENAI_API_KEY` (default `vllm`) under the standard
provider names — both measured read by opencode 1.19.6, and the key gates
provider selection — plus the O1 config above rendered into
`OPENCODE_CONFIG_CONTENT`: model as `openai/{{MODEL}}`, baseURL
`{{BASE_URL}}/v1` (the OpenAI SDK's convention; the resolved engine URL
carries no `/v1`), and the model registry entry keyed by the resolved model.
A framework-spawned opencode session needs ZERO hand config (LOCA-235's e2e
window — evidence in the task thread). The hand config above stays the
fallback for an operator who exports their own `OPENCODE_CONFIG_CONTENT` —
that export wins over the rendered template.

## O2 findings report — pi adapter verified end to end (LOCA-210)

- **Date:** 2026-12-23 · **pi:** 1.10.0 (`@earendil-works/pi-coding-agent`)
  · **engine:** `http://localhost:8000` serving
  `local-inference-lab/Qwen4-35B-A3B-NVFP4` · **framework build:** v1.0.12.
- **Method:** the LOCA-209 reverify procedure, unchanged — selection switched
  to pi with the daemon **running**, throwaway custom watcher `pi-e2e`
  (dir `/tmp/agenty-pi-e2e`, 30d schedule) + `agenty watchers run`, selection
  restored after. The reverify's method note held again under pi: all live
  claude-code sessions stayed `RUNNING [agent=claude-code]` across the window,
  no spurious reclaim of anything (the linux-phone project's own flapping —
  repeated kill-rotations from 04:41, zombie reclaim at 05:15:27, streak=3 —
  predates the 05:09 selection switch and is unrelated to this run).
- **Verdict: layers 1–3 verified working; layer 4's parsing half fails. Two
  defects found and filed — LOCA-230 (spawn verify submits the prompt up to
  3 times) and LOCA-231 (transcript reader extracts zero events from pi
  sessions). Both share one root cause: the conversation-reading code paths
  assume claude-code's JSONL line format.**

### Layer 1 — engine wiring: PASS (native config documented below)

The adapter declares no `env-roles` and no `launch-args`: the framework spawns
a bare `pi` with no arguments. A bare `pi` does **not** use the `vllm`
provider in `models.json` by default — it resolves the ambient anthropic
provider (this machine exports `ANTHROPIC_API_KEY` /
`ANTHROPIC_BASE_URL=http://localhost:8000`) and the engine's
Anthropic-compatible layer rejects it: `401 invalid x-api-key`. The working
wiring is fully native, two files under `~/.pi/agent/`:

1. `models.json` — the provider entry (present on this machine since the
   2026-12-14 probe):

   ```json
   { "providers": { "vllm": {
       "baseUrl": "http://localhost:8000/v1",
       "api": "openai-completions",
       "apiKey": "vllm",
       "models": [ { "id": "local-inference-lab/Qwen4-35B-A3B-NVFP4" } ] } } }
   ```

2. `settings.json` — the per-machine defaults (added by this run; the prior
   file is kept as `settings.json.bak-loca210`):

   ```json
   { "defaultProvider": "vllm",
     "defaultModel": "local-inference-lab/Qwen4-35B-A3B-NVFP4" }
   ```

   (The TUI's `/model` + `Ctrl+S` saves the same defaults.) With both in
   place, bare `pi` answered `PI-E2E-DEFAULT-OK` through the local engine,
   and the framework-spawned session's footer showed
   `local-inference-lab/Qwen4-35B-A3B-NVFP4`. The open design question
   (should the framework inject this wiring via `env-roles` instead?) stays
   with LOCA-227; this run's measurement was posted there as a comment.

### Layer 2 — spawn: PASS (with the verify defect below)

`agenty agents select pi` → `agenty watchers add pi-e2e` →
`agenty watchers run pi-e2e` → wrapper → tmux session
`agcw-pi-e2e-1797995439`, rc=0 in 50 s. The adapter's ready pattern
(`(?m)^──{10,}`) matched the real TUI at spawn — no "REPL not confirmed
ready" line; the pattern matches pi's full-width editor borders (verified
both idle and mid-turn). Prompt-mode file delivery landed: the flattened
239-char prompt appeared in the pane and in the session transcript. The
spawn's own verify then misfired — see LOCA-230 — but the session itself
spawned, connected to the engine and answered.

### Layer 3 — turn + observation: PASS (with the duplicate-prompt defect below)

- **Real prompt → real answer:** `PI-E2E-OK` returned by the model through
  the framework's typed prompt; two further observation turns
  (`TURN2-OK`, a poem, a 400-word essay) all answered.
- **Proc pattern:** VERIFIED — pstree renders the pane tree
  `bash(1951615)---pi(1951616)-+-{pi}(…)` (pi sets its process title, so
  comm is `pi`, not `node`); the adapter's `pi\(` pattern matched the pstree
  output and the /proc-subtree scan shape alike.
- **Idle markers:** VERIFIED as the busy signal they are — mid-turn the pane
  shows `── ⠴ Working ──…` (the editor's top border), which
  `paneIndicators` reads as busy; after the turn the marker is gone. The
  marker string exists in pi's bundle (`Working`, rendered by the working
  status indicator).
- **`agenty watch --status` / `watchers status` told the truth:** the
  rotation table correctly does not list the custom-watcher session;
  `agenty watchers status pi-e2e` reported the session live with its pane
  pid; the rotation daemon's log shows nothing but ordinary operations for
  the other projects across the window.
- **Defect (LOCA-230):** the spawn verify never confirmed the submission —
  `convPromptFresh` matches only claude-format conv lines (`type:"user"` +
  string content) while pi writes `type:"message"` + `message.role` + array
  content; the LOCA-221 busy fallback is gated to adapters WITHOUT a conv
  channel; and the busy-REPL guard misses because the ready pattern matches
  the editor's bottom border mid-turn (captured: the `Working` top border and
  one `^──{10,}` line present simultaneously). The loop therefore re-typed
  and re-submitted: the transcript holds TWO identical user messages and TWO
  model answers from the single framework spawn, logged as "prompt submission
  not confirmed after 3 attempts".

### Layer 4 — transcript capture: PARTIAL — finds the files, parses nothing (LOCA-231)

The adapter's `conv-log-dir` declaration is accurate: for
`/tmp/agenty-pi-e2e` the template `-{{PROJECT_ESC}}--` expands to pi's real
session directory (`~/.pi/agent/sessions/--tmp-agenty-pi-e2e--/`), and the
reader's `*.jsonl` glob finds the session file. Parsing is the failing half:
`parseConvLine` whitelists only claude-code's line types (`user` /
`assistant` / `system`) and drops every pi line (`type:"message"` plus
bookkeeping types) as junk — the transcript event stream is always empty for
a pi session. The Web UI transcript surface therefore shows nothing for a
working pi session. (The mtime-based surfaces — `convNewestEpoch` / Monitor C
— are format-agnostic and unaffected.)

### Method notes (for any future pi run)

- The framework spawns bare `pi`; the engine wiring MUST be the two-file
  native config above, or the session talks to the anthropic provider and
  gets a 401 from the engine's compatibility layer.
- Expect the spawn's verify loop to report "not confirmed after 3 attempts"
  and the transcript to hold duplicate submissions until LOCA-230 lands —
  judge the session by the model's actual answers, not the verify line.
- Selection switching with the daemon running is again safe (per-session
  agent pin); the procedure from the O1 reverify was reused as-is.

### Restore + cleanup

Test session killed; watcher `pi-e2e` removed (definition deleted, state
kept for audit); `/tmp/agenty-pi-e2e`, `/tmp/pi-e2e-probe` and the pi probe
session dirs deleted; `selected` restored to `claude-code` (verified with
`agenty agents current`); daemon active, `watch --status` renders. The
pi wiring config stays in place as the documented requirement (the
`settings.json` backup is `~/.pi/agent/settings.json.bak-loca210`). Evidence
artifacts in `.mcp/loca210/` (baseline status, pane captures incl. the
mid-turn Working capture, transcript with the duplicate submission, watcher
log + conf, pi config files, watch.log tail).

### O2 follow-up (2026-12-23) — both defects fixed (LOCA-230, LOCA-231 Done)

The two defects this run filed are fixed, merged and deployed: the spawn
verify channel is now format-aware (LOCA-230, v1.4.4 — pi-format user lines
confirm a submission, so the re-typing loop never fires; the steered-message
path shares the matcher), and the transcript reader parses pi sessions
(LOCA-231, v1.4.5 — `type:"message"` lines map onto user/assistant/system/
toolResult events, pi `toolCall` blocks and `toolResult` lines included).
Both fixes are pinned by regression tests (a claude-only matcher fails
them). The method notes above say "until LOCA-230 lands" — that guidance is
superseded; a live pi re-run on the fixed stack rides the next
framework-spawned pi e2e window (LOCA-236's wiring verification), per
LOCA-230's resolution comment.

### LOCA-236 addendum — pi engine wiring becomes framework-injected (2026-12-24)

The open design question in the O2 report ("should the framework inject this
wiring via `env-roles` instead?") is decided and shipped. The operator's
ruling on the LOCA-227 thread (option a, 2026-12-23) chose the file variant
for pi: a new optional meta.json block `config-files` — `dir-var` + `dir` +
`files` — for agents whose config can only arrive as FILES under a config
dir (measured 2026-12-23: pi 1.10.0 has no base-URL or model env var and no
inline-config env — the two-file native config above is the only channel).
The framework substitutes `{{MODEL}}`/`{{BASE_URL}}`/`{{API_KEY}}` into each
declared template, writes the results under a framework-owned dir
(`{{HOME}}/.local/state/agenty/agents/pi`) — idempotent on every spawn — and
exports that dir under `PI_CODING_AGENT_DIR` (verified: pi reads the var as
the command-line form of `--agent-dir`). The user's own config files are
never touched; a write failure warns and skips the export (the session runs
on the agent's own defaults); harness mode keeps endpoint wiring unset
(LOCA-107). Half a block is a validation error — LOCA-235's discipline.

The shipped pi adapter now declares it (`agents/pi/meta.json`): the
`models.json` provider entry (baseUrl `{{BASE_URL}}/v1`, api
`openai-completions`, apiKey `{{API_KEY}}`, one `{{MODEL}}` entry) plus
`settings.json` (defaultProvider `vllm`, defaultModel `{{MODEL}}`) — the O2
config rendered from the framework's own facts. The first e2e window
(2026-12-24) proved the wiring itself end to end — `PI_CODING_AGENT_DIR` in
the pane process's environ, the rendered files on disk, pi reading the
framework dir as its own (it rewrote `settings.json` with its changelog key) —
and caught one defect: pi REJECTS an empty `apiKey` in its provider config
("No API key found for the selected model") even though the engine serves
unauthenticated. The fix: pi declares `env-roles.api-key-default: "vllm"` —
the same dummy fact opencode declares — so `{{API_KEY}}` renders a non-empty
placeholder; no export NAMES are declared (pi reads no env vars, and exporting
to names it never reads would be dead data). The endpoint's key env overrides
the default whenever one is named. The second window (same task) verified the
model's actual answer through the injected config. That same window caught a
second interaction: pi's sessions tree FOLLOWS the agent dir — the session
JSONL landed under the framework-owned dir's `sessions/`, while the adapter's
`conv-log-dir` still pointed at `~/.pi/agent/sessions/`, so the spawn verify
scanned an empty root and logged "not confirmed after 3 attempts" even though
the model had answered. The framework only observes framework-spawned
sessions, so the declaration is data-fixable: `conv-log-dir` re-rooted to
`{{HOME}}/.local/state/agenty/agents/pi/sessions/-{{PROJECT_ESC}}--` (the
same folding convention, the framework root). A bare pi run outside the
framework keeps `~/.pi/agent` — never observed by framework probes.

This supersedes the method note above ("the engine wiring MUST be the
two-file native config") for framework-spawned sessions — that config stays
the requirement for a bare `pi` run outside the framework. The live pi re-run
on the fixed stack promised above (the wiring verification) rides LOCA-236;
its evidence is in that task's resolution comment.