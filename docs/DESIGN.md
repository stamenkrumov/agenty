# agenty Watcher — Design (framework extension)

Date: 2026-09-01 (updated; original 2026-08-27)
Status: **LIVE** — the watcher daemon runs on this machine with the §9 defaults;
the §12 open decisions have been resolved to the live values. **2026-09-01:**
added the sprint-scoped board principle (§7.5) — worker sessions pull work only
from the CURRENT ACTIVE SPRINT (its `Todo`/`In Progress` lanes); the product
backlog is a *preparation* area the worker never pulls from.
Supersedes: `/home/i/work/agent-monitor/DESIGN.md` (the Jul-2026 "agmon" design:
single-project, context-threshold-driven agent chains via `report.jsonl` +
`--append-system-prompt`; never implemented — `bin/` there is empty).

> **Update note (LOCA-24, 2026-12-09):** this document describes the original
> bash architecture. The framework is now a **single Go binary** built from
> `go/cmd/agenty`: `agenty` dispatches `watch`/`--watch` to the daemon port and
> everything else to the wrapper CLI port; `install.sh` builds it, deploys it
> at `~/.local/bin/agenty`, and retires the deployed `watch.sh` (backup kept).
> Wherever this document says `watch.sh` or `bin/agenty` (bash), read "the Go
> binary in watcher/wrapper mode". The design decisions below — monitors,
> state machines, board principles, prompts — are unchanged; the wire
> compatibility with the bash oracle is enforced by `tests/go-status-parity.sh`
> and `tests/go-wrapper-parity.sh`.

---

## 1. What was requested

The `agenty` wrapper (`~/.local/bin/agenty`) manages one tmux session
per project, each running Claude Code against a local vLLM model. Per-task
context-window hygiene is handled by a handoff protocol already defined in each
project's AGENTS.md (vodoravno's is the reference):

- after **every completed queue task** the session rewrites `HANDOFF.md` at the
  repo root; when the queue is exhausted it **deletes** it;
- the **Paca board** is the always-accurate source of truth. Work lives in the
  **current active sprint** (its `Todo`/`In Progress` lanes hold the queue and
  the in-flight task); the **product backlog** (tasks with no sprint) is the
  *preparation* area — new tasks are drafted there and, once ready, moved into
  the active sprint. Worker sessions pull only from the active sprint (see
  §7.5). In Progress holds the in-flight (possibly abandoned) task.

Requested: make the per-task session rotation automatic, as part of the
`agenty` wrapper framework (not a separate tool):

- **R1** — a monitoring job per project (daemon), for every tmux claude session
  managed by the wrapper;
- **R2** — the watcher regularly monitors the ongoing session of a project and
  watches for a **left `HANDOFF.md`** (per the project's AGENTS.md protocol);
- **R3** — on detection the watcher **stops the current session** that left the
  handoff and **starts a new one** with a **generic static prompt** telling the
  agent to continue with the handoff;
- **R4** — the restart must go through `agenty` (same session naming,
  marker, model selection);
- **R5** — a second monitor: when a project has **no ongoing session** and the
  **agent is idle**, start a new session with a **generic static prompt** that
  checks the project's **Paca board via MCP** for new tasks and starts working
  on a **Todo** task, or an **In Progress** task if abandoned — **scoped to the
  current active sprint only** (the product backlog is never pulled) —
  following the project's AGENTS.md paca/handoff working instructions.

Non-goals: the watcher does **no board work itself** — it never talks to Paca,
needs no API key, and never edits project files. All board/protocol logic stays
in the agent prompts + the project's AGENTS.md. The watcher only observes: `HANDOFF.md`,
tmux/process state, vLLM load.

## 2. Facts about the current framework (verified 2026-08-27)

| Fact | Evidence / consequence |
|---|---|
| One tmux session per project, name `ag-<base>-<md5(path)[0:8]>` (LOCA-25, 2026-12-09; pre-rename sessions were `lc-…` and are still recognised during the transition) | wrapper derives it; `--session` override exists |
| Marker file `.agenty-session` at project root (fallback `~/.local/state/agenty/<hash>.marker`) | lines: `session=`, `project=`, `model=`, `mode=`, `mcp=`, `started=` (YYYY-MM-DD HH:MM:SS), plus `agent=` on config-driven spawns (LOCA-222: the spawning agent's registry id — the watcher judges that session's liveness under ITS OWN agent's proc-pattern, and `--status` shows the identity as `[agent=<id>]`; the same pin governs the observation family, the per-project tools gate and the respawn lineage — LOCA-224, §4; markers without the line fall back to the global selection). Survives after the session dies — useful for project **discovery** |
| Marker is gitignored in both known projects | `.gitignore`: vodoravno:65, zasmeni:29 |
| Inner pane command: `agenty --in-session … ; read -rp '[agenty] press Enter to close the pane…' _` | after `claude` exits the pane parks at that banner — a reliable **exit signal** in captured pane output; the zombie pane (bash + read) keeps the tmux session alive |
| `agenty` **re-attaches** when the marker's session (or derived name) is alive and ignores extra args | the watcher must `tmux kill-session` **before** re-invoking `agenty`, or the "restart" silently becomes a no-op attach |
| `claude` is a native ELF (aarch64) | process comm is exactly `claude` → process-tree detection is exact |
| `#{pane_current_command}` is **unreliable** as "claude alive" | it shows the foreground *tool* process: the live vodoravno session (claude running a shell tool) reports `cmd=bash`. **Use the pane's process tree instead**: `pstree -p <#{pane_pid}>` contains `claude` (the live binary matches the agent adapter's declared proc-pattern, not a hard-coded name — §4) |
| vLLM serves `/metrics` | `vllm:num_requests_running` + `vllm:num_requests_waiting` → global "is any agent thinking right now" signal; gaps of seconds between tool calls are normal → idle must be **sustained zero** (K consecutive samples), not a single zero |
| Projects on this machine | `~/work/vodoravno`, `~/work/zasmeni` (both have markers) → multi-project is a requirement, not an edge case |
| systemd user manager is running | `~/.config/systemd/user/` usable for the daemon unit |
| `jq`, `flock`, `pstree`, `curl`, `tmux` all present | implementation toolchain |

## 3. Architecture

**One watcher daemon, one independent state machine per project** — that is the
"simple monitoring job per project": each project gets its own state file, its
own decision cycle, its own log lines; projects never interact. A single daemon
process (instead of N daemons) gives one log, one `flock`, and a global
"at most one new spawn per pass" gate that keeps two idle projects from
contending for the single local model.

```
                    ~/.local/bin/agenty          (existing, unchanged except dispatch)
                        │  new first-arg dispatch:  agenty watch …
                        ▼
        ~/.local/share/agenty/watch.sh          (NEW — the watcher daemon)
        │   loop every WATCH_POLL (default 20s)
        │
        │   discovery:  find $WATCH_SCAN_DIRS (default $HOME/work, depth <= 3)
        │               for .agenty-session markers  +  live tmux sessions
        │               named ag-* / lc-* (transition)   (each unique project root → one state machine)
        │               OPT-IN GATE (LOCA-27): a project is managed only when
        │               it sits under a registered scan dir — folders enter
        │               the watched set only via `agenty watch <folder>`
        │   (per project, independent state machine, state in
        │    ~/.local/state/agenty/watch/<sha8(project)>.json )
        │
        ├── Monitor A (handoff rotation)
        │     session RUNNING + handoff new/stable/written-during-this-session
        │     → graceful C-c → (grace) → kill-session → spawn CONTINUE prompt
        │
        ├── Monitor A2 (done rotation)
        │     session RUNNING + .agenty-done new/stable/written-during-
        │     this-session (queue exhausted, unconsumed)
        │     → graceful C-c → (grace) → kill-session → spawn PULL prompt
        │     (rate-limited by WATCH_DONE_COOLDOWN; marker deleted when consumed)
        │
        └── Monitor B (idle spawner)
              no live claude for project + vLLM idle K samples + cooldown ok
              → spawn PULL prompt (board check; resume abandoned / next queue task)

        spawn =  cd <project> && agenty -p "$(cat <prompt file>)"
                 (model detection, tmux mgmt, marker rewrite — all inherited)

        config:  ~/.config/agenty/watch.conf; spawn prompts compose from
                 the catalog (~/.config/agenty/{workflows,skills}/) — the
                 legacy prompt-*.md files were retired in LOCA-158
        state:   ~/.local/state/agenty/watch/<sha8>.json (+ watch.log)
        unit:    ~/.config/systemd/user/agenty-watch.service
```

Why one daemon instead of per-project daemons (systemd template units):
the watcher's cross-project constraint (one spawn/pass, shared vLLM idle
counter) would need inter-daemon locking anyway; per-project daemons add N×
state files to babysit for zero functional gain. The per-project
*independence* the user wants is achieved via the per-project state machines.

## 4. Detection primitives (the live watcher's judgment)

The running watcher is the **Go binary** (`go/cmd/agenty`); everything in this
section describes how the live binary judges. The bash oracle
(`watchers/task-rotation/watch.sh`) stays as the **frozen parity reference** —
the differential harnesses (`tests/go-status-parity.sh`,
`tests/go-wrapper-parity.sh`) pin the Go side to the oracle's observable
behavior. The oracle's own session-state pseudocode (kept below for that
purpose) hard-codes a `claude` process match: that is the ORACLE's semantics,
not the live system's — since LOCA-65 the Go binary judges by the
**process pattern the agent adapter declares**, and since LOCA-222 it judges
**per session**, under the agent the session was spawned with.

**Session state** `S ∈ {RUNNING, EXITED, NONE}` for project `P` with marker
session `Sname` (from `session=` line; fallback: derived name). The agent a
session is judged under is resolved **per session**: the marker's `agent=` pin
(the spawning adapter's registry id) looked up in the registry trees; a missing
pin (legacy marker, unseeded machine) or a dangling pin (the plugin tree lost
the adapter) falls back to the **global selection** — the honest fallback, and
exactly the pre-pin behavior:

```text
agent = registry[marker.agent=] ?? global_selection    # the per-session pin (LOCA-222)
S = NONE     if no tmux session named Sname exists
S = RUNNING  if the agent's proc-pattern matches the pane's process tree
             (pstree -p <first pane pid>, wall-bounded)
S = EXITED   otherwise — including a probe timeout or error
```

(No match in the tree = EXITED even without the banner — covers manually
started sessions and crashes; the banner is only a log aid. A session parked
at "[agenty] press Enter to close" is an EXITED zombie — the reclaim below is
the only path that destroys it, and it no longer trusts the first verdict.)

The frozen oracle's equivalent, for parity reference only (its `grep -qw claude`
is the hard-coded match the live binary replaced):

```bash
tmux has-session -t "$Sname" 2>/dev/null || S=NONE
# if session alive:
pane_pid=$(tmux list-panes -t "$Sname" -F '#{pane_pid}' | head -1)
if pstree -p "$pane_pid" 2>/dev/null | grep -qw claude; then S=RUNNING
else S=EXITED; fi     # zombie: pane parked at "[agenty] press Enter to close"
```

**Zombie reclaim — a second signature before the destructive kill** (LOCA-223):
the EXITED verdict that triggers a reclaim is re-confirmed by a direct,
wall-bounded `/proc` scan of the pane's process subtree (`paneAgentProcAlive`),
matching the adapter's proc-pattern the way pstree does (the `<comm>(<pid>)`
render mimics pstree's output shape so the pattern matches identically). An
unconfirmed scan **refuses the kill**: the timeout verdict is "alive" — a
misfiring probe never licenses a destructive act, and the skip is logged as
"zombie reclaim skipped … liveness-probe misfire". Both signatures judge under
the **same** agent — the session's own pin (LOCA-224): a selection switch
mid-run must not flip a live session's liveness judgment. An adapter that
declares **no** proc-pattern never reaches reclaim at all — the reclaim is
skipped for it (LOCA-82).

**What the pin governs** (LOCA-224 — the same per-session resolution): the
observation family (idle/ready/busy probes — prompt glyph, accepted empty-input
rests and live-activity markers are adapter data; conversation-log
fingerprints; MCP settle; the transcript route; recovery handoff; zombie
confirmation), the custom watchers' session facts, and the per-project
**tools gate** — an agent that declares no MCP registration file makes the
required-category gate UNVERIFIABLE and it fails open, recorded as
`tools_unverifiable` (logged on transitions only). **Respawn lineage**: every
respawn (reclaim, recovery) hands the marker's pin to the wrapper as
`AGENTY_AGENT`, so a session keeps running with the agent it was started with
even if the selection changed mid-run; a dangling pin falls back to the
selection with an honest log line, and a fresh pull never inherits — a dead
session's stale pin must not override the selection forever. **Machine-wide
views** — the status scan, the CLI, the web panels, the pre-spawn renders —
deliberately keep the global selection: they describe the machine, not one
session.

**Handoff** `H` at `P/HANDOFF.md` (name configurable):

```bash
H.present, H.hash=sha256sum, H.mtime=epoch
H.stable  = (hash identical on the previous pass)          # not mid-write
H.fresh   = (H.mtime > marker started= epoch)              # written DURING this session's life
```

**Done marker** `D` at `P/.agenty-done` — the session's declaration that
the queue is exhausted (no work left): written (or refreshed) when it exits
with an empty queue, deleted when a session picks up work. Same
present/hash/stable/fresh machinery as the handoff (a marker older than the
session start is NOT a trigger — it belongs to a previous session):

```bash
D.present, D.hash=sha256sum, D.mtime=epoch
D.stable  = (hash identical on the previous pass)
D.fresh   = (D.mtime > marker started= epoch)
```

A live idle session otherwise blocks the idle spawner (Monitor B only acts
when no live session exists) — A2 turns the done marker into the actionable
"stop me, I have no work" signal, restarting with the PULL prompt (there is
nothing to continue; the board must be re-checked).

**vLLM idle**: each pass, `curl -s $VLLM/metrics` → both counters == 0 →
`idle_run += 1` else `idle_run = 0`; idle ⇔ `idle_run >= WATCH_IDLE_SAMPLES`
(default 10 → ~3.5 min sustained at 20s polls). Metrics fetch failure ⇒
`idle_run = 0` (log once per outage) — never spawn while the model state is
unknown.

**Attached**: `tmux list-attached-clients -t $Sname` non-empty ⇔ a human is
at the session (default: watcher does not rotate attached sessions).

**Pause valve**: file `<P>/.agenty-watch-pause` ⇒ watcher skips the
project entirely (emergency stop; `agenty watch --pause/--resume <P>`).

## 5. Per-project decision table (one pass)

```
P paused?  → skip
S = RUNNING:
  gate = H.present && H.fresh && H.stable && H.hash != st.consumed_hash
  gate && attached && !WATCH_ALLOW_ATTACHED_ROTATION → log "handoff left, attached — skipped" ; keep gate pending (do not consume)
  gate && now - st.rotated_at < WATCH_ROTATE_COOLDOWN (60s) → wait
  gate && st.gentle_at == 0            → tmux send-keys -t S C-c ; st.gentle_at=now ; log "gentle stop"
  gate && now - st.gentle_at < WATCH_ROTATE_GRACE (180s)    → wait (agent may finish turn)
  gate && now - st.gentle_at >= GRACE  → ROTATE:
        tmux kill-session -t S
        spawn CONTINUE (R3/R4)
        st.consumed_hash = H.hash ; st.rotated_at = now ; st.gentle_at = 0
  !gate → st.gentle_at = 0   (reset; a rewritten handoff starts a new cycle)

  done-gate (Monitor A2) = D.present && D.fresh && D.stable && D.hash != st.consumed_done_hash
      (evaluated only when `gate` is false — a pending handoff C-c takes priority;
       a done C-c is never started while st.gentle_at is set)
  done-gate && attached && !WATCH_ALLOW_ATTACHED_ROTATION → skip (human at the wheel)
  done-gate && now - st.done_rotated_at < WATCH_DONE_COOLDOWN (1800s) → wait (churn guard)
  done-gate && st.done_gentle_at == 0      → tmux send-keys -t S C-c ; st.done_gentle_at=now
  done-gate && now - st.done_gentle_at < WATCH_ROTATE_GRACE → wait
  done-gate && now - st.done_gentle_at >= GRACE → ROTATE:
        tmux kill-session -t S
        spawn PULL (re-check the board)
        st.consumed_done_hash = D.hash ; st.done_rotated_at = now ; st.done_gentle_at = 0
        rm P/.agenty-done   (the consumed marker is deleted)

S = EXITED:  zombie reclaim — re-confirmed by a /proc scan under the session's
             pinned agent (LOCA-223/224): confirmed alive → leave alone;
             adapter declares no proc-pattern → reclaim skipped (LOCA-82);
             else tmux kill-session → treat as NONE   (§4)
S = NONE:
  if H.present:                       # R5a — handoff left by a dead session
     spawn CONTINUE   (gated by spawn cooldown/backoff)
     st.consumed_hash = H.hash ; st.spawned_at = now
  elif vllm_idle && spawn_allowed:    # R5b — no session + agent idle
     spawn PULL
     st.spawned_at = now
  else: log "waiting (idle_run=…/cooldown/backoff)"  (every ~15 passes, not spam)

spawn_allowed = now >= max(st.backoff_until, st.spawned_at + WATCH_SPAWN_COOLDOWN (300s))
               AND at most one spawn this pass across all projects

after a spawned session dies (detected next pass: S=NONE and st.spawned_at>0 and marker
session no longer matches spawn):
  life = now - st.spawned_at
  if life < 300s && H.hash unchanged since spawn && `git -C P log --since=@-300 --oneline` empty:
      → "no-op check" (queue was empty): st.backoff_until = now + backoff; backoff = min(backoff*2, WATCH_SPAWN_BACKOFF_MAX 1800s)
  else: backoff = 0
```

Notes:
- `H.fresh` (mtime > session start) is the key anti-false-positive: a new
  session that merely **reads** an old handoff must not be rotated; only a
  handoff **written during** the current session's life is a rotation trigger.
- In `print` mode (§6) the spawned session is instructed to *stop after
  writing the handoff*, so it usually self-terminates at the boundary — the
  next pass sees `S=NONE + fresh handoff` and spawns the continuation. The
  C-c/kill path is then only a fallback (interactive-mode sessions, or agents
  that ignore "stop").
- A session that **crashed mid-task** (no handoff written) lands in
  `S=NONE`, board still has In Progress → Monitor B's PULL prompt resumes the
  abandoned task (R5's "in progress if abandoned").
- A handoff left by a **killed/crashed** session (S=NONE) is still consumed
  via the CONTINUE prompt — the reader protocol (verify vs ground truth)
  handles a stale or truncated file.

## 6. Spawning — always through `agenty` (R4)

```bash
spawn() {  # $1=project  $2=prompt_file
  local p="$1" prompt; prompt="$(cat "$2")"
  ( cd "$p" && eval "agenty ${WATCH_NEW_SESSION_MODE} \"\$prompt\"" ) 2>&1 | log
  # wrapper validates model against vLLM, creates the tmux session, rewrites
  # the marker (session=/project=/model=/started=) — watcher re-reads it next pass
}
```

`WATCH_NEW_SESSION_MODE` (default **interactive**, prompt seeded as the first
message):
- `` (default, since 2026-08-27): a regular interactive claude REPL started
  detached in the background — the user can open it later via
  `agenty --list` → select → attach (or `tmux attach -t …`) exactly like
  a manual session, and take over the typing. The prompt is passed as the CLI
  positional arg (verified: `claude [options] [prompt]` = interactive with the
  prompt as first message). For project dirs claude has never seen, the REPL
  first shows a "trust this folder" menu — the watcher detects it in the pane
  and sends Enter (accept). The rotation's C-c → grace → kill path stops these
  sessions at handoff boundaries.
- `-p` (print/headless): self-terminating, no REPL; the pane shows raw output
  only (including the benign `[claude-code:unrecognized_model]` SDK telemetry
  line for non-Anthropic model ids). Available if unattended-only operation is
  ever preferred.

Long prompt text is safe: the wrapper quotes args with `printf '%q'` into the
pane command.

**MCP health pass at spawn (LOCA-257).** When a session is spawned from a
seeded agent config (the `configDriven` path — never on an unseeded machine,
so the parity fixtures are untouched), the wrapper runs a bounded health check
over the session's effective MCP config before the session starts. A declared
server that cannot work is *flagged, never fatal*: a stdio entry whose command
is missing or whose process does not complete the `initialize` handshake, an
`http` entry whose endpoint does not answer, and an entry with neither command
nor url are each reported with the server name, the reason, and where to fix
it — the session still starts. The same pass reports the registrations
`--strict-mcp-config` hides from the session (the agent's registration file and
the project's `.mcp.json`) so the two registration worlds stop being invisible
to each other. Every unhealthy server is also filed into the audit findings
store (area `mcp`, one open finding per server), and `agenty watch --status`
carries a one-line summary of the open ones. Kill switch `AGENTY_MCP_HEALTH=off`;
per-server budget `AGENTY_MCP_HEALTH_TIMEOUT` (seconds, default 5). The pass
never aborts a spawn and swallows its own store errors.

## 7. The two static prompts (generic — no project name, no task number, no date)

> **LOCA-152 note (2026-12-19):** the live resolution source is the skills
> catalog, not this section's texts. At spawn the watcher composes the
> `worker` / `worker-resume` workflows (`templates/workflows/`, seeded to the
> share tree; user edits live in `~/.config/agenty/workflows/`) and writes
> the composed text to the prompt file the spawn machinery consumes — the
> quoted texts below are a historical snapshot of what shipped before the
> catalog (and before the rich production templates that `install.sh` seeds
> to `~/.config/agenty/prompt-*.md` today). Fallback chain: compose → legacy
> prompt file → builtin, one warning line to watch.log on fallback.
> **LOCA-157 reconciliation (2026-12-19):** the shipped seeds compose
> byte-identically to the rich production templates
> (`templates/prompt-{pull,continue}.md` — what sessions actually receive;
> pinned by the suite). The original LOCA-150/156 seeds were cut from the
> *condensed* builtin fallbacks instead, which had silently downgraded
> production spawns from the rich ~17 KB lineage to the ~7 KB builtins;
> LOCA-157 re-cut them onto the rich lineage. **Consistency pass
> (LOCA-155, 2026-12-19): completed** — the quoted texts and the rule
> bullets below are the pre-catalog snapshot (the live prompts are whatever
> the catalog composes), and the live prompts carry the project's instruction-file (AGENTS.md/CLAUDE.md)
> rules — a per-task Git Flow where one is defined, the current-branch rule
> where none is. No other line of this section claims live behavior.
>
> **Worker-type resolution (LOCA-214, 2026-12-23):** the two workflows named
> in this note are what the shipped `task-rotation` **worker type** links
> (`pull → worker`, `resume → worker-resume`); since LOCA-214 the spawn
> machinery resolves them through the worker-type registry — the
> `workflowPromptPull` / `workflowPromptResume` constants are retired. §22
> describes the model.

All specifics resolve at runtime from the project's instruction file (AGENTS.md/CLAUDE.md) + board + handoff; the paca MCP
is already pinned to the project via `~/.claude.json`.

Both prompts carry, beyond the texts below:
- a BRANCH rule — work on the CURRENT branch (the git-context "Current branch:"
  line); commit/push directly to it; never create or switch branches. The
  git-context line "Main branch (you will usually use this for PRs)" is generic
  CLI boilerplate, NOT the project flow (it contradicted the vodoravno flow,
  which pushes directly to the current feature branch).
- a board-pull rule that defers to the project's CLAUDE.md board rules (for
  vodoravno: Backlog, highest importance (priority), then oldest by date —
  "Todo first" was a deviation from CLAUDE.md and is no longer in the prompts).
- a scoped REST-API ban: the paca REST API via bash/curl is forbidden for board
  operations (statuses, comments, task reads/writes), with the CLAUDE.md
  documented task-attachment upload flow (initiate-upload → PUT →
  complete-upload) as the sanctioned exception — there is no MCP upload tool.
- a PATHS rule: if the session's starting directory no longer exists (repo
  renamed mid-session), re-derive the live repo root from the .agenty-
  session marker's project= field or from git, and use the live path.

`~/.config/agenty/prompt-continue.md` (R3 — "continue with the handoff";
retired in LOCA-158 — the text lives on in the catalog's `worker-resume`
seed, and the historical file is kept as the parity harness's reference):

```
A previous session left a HANDOFF.md at the repository root. Follow the "session
handoff protocol (reader)" in this project's CLAUDE.md exactly:
1. Read HANDOFF.md in full before doing anything else.
2. Verify its claims against ground truth: git status, git log --oneline -5, and
   the Paca board (list_tasks). If they disagree, ground truth wins; note the
   discrepancy.
3. Announce in one line the state you adopted, then continue from the handoff's
   "Next steps" — scoped to the active sprints first (list_sprints → the
   newest sprint whose status is `active`; only when no active sprint holds
   work, the newest sprint whose status is not completed — LOCA-284; the
   product backlog is never pulled), working only concrete work items (a Task, Story or Bug — never an
   Epic, which is a container that does not render on the board; a lane with only
   an Epic counts as empty): if a concrete work item is in that sprint's In
   Progress lane, adopt it (first
   verify with git that the work is actually unfinished); otherwise take the next
   open task from its Todo lane per CLAUDE.md (highest importance (priority) first, then oldest by date) — then move it to In Progress immediately (adopt → In
   Progress before reproducing/inspecting; never leave an adopted task in Todo
   while you work it).
4. Work strictly one task at a time, following the full per-task loop and Done
   gate in CLAUDE.md.
5. After the queue task is done, rewrite HANDOFF.md per the writer rules in
   CLAUDE.md and then stop this session.
   If the queue is exhausted (the active sprint has no In Progress / Todo task;
   the product backlog is never pulled), delete HANDOFF.md per CLAUDE.md, write
   the .agenty-done marker (done=/
   last_task=/reason=, untracked) and EXIT the session (/exit) — do not
   linger at the prompt; the watcher reclaims the pane and schedules the
   next board check. If .agenty-done exists at start, delete it —
   a handoff means work continues; whenever you pick up work, delete it.
Never start several tasks at once. Never mark a task Done before its Done gate.
```

`~/.config/agenty/prompt-pull.md` (R5 — "check the board, pick up work";
retired in LOCA-158 — the text lives on in the catalog's `worker` seed,
and the historical file is kept as the parity harness's reference):

```
Check this project's Paca board (per the "Paca Board Workflow" in this project's
CLAUDE.md) and pick up work if there is any:
1. If HANDOFF.md exists at the repository root, read it in full first and verify
   its claims against git/board per the CLAUDE.md reader rules.
2. Scope the check to the active sprints first (list_sprints → the newest
   sprint whose status is `active`; only when no active sprint holds work,
   the newest sprint whose status is not completed — LOCA-284; the product
   backlog is never pulled).
   If a task sits in that sprint's In Progress lane (possibly abandoned by a
   previous session), resume it — verify with git status / git log that the work
   is actually unfinished first.
3. Otherwise, if the sprint has open work items, take exactly one from its Todo
   lane (a concrete Task, Story or Bug — never an Epic, a container that does
   not render on the board; a lane with only an Epic counts as empty) per this
   project's CLAUDE.md board rules (highest importance (priority) first, then oldest by date), dropping any Epic from the result — move it to In
   Progress immediately upon adopting it (before reproducing/inspecting), then
   start the per-task loop per CLAUDE.md.
4. If there is no active sprint, or it has no open tasks (no In Progress, no
   Todo), do nothing more: confirm in one line that the queue is empty,
   write/refresh the .agenty-done marker and EXIT the session (/exit) —
   do not linger at the prompt.
Work strictly one task at a time through the full per-task loop and Done gate in
CLAUDE.md. After completing a queue task, rewrite HANDOFF.md per the writer rules
in CLAUDE.md and stop; if the queue is exhausted, delete HANDOFF.md, write the
.agenty-done marker (untracked) and EXIT the session (/exit). Whenever you
pick up or resume a task, delete .agenty-done.
```

Missing prompt files ⇒ built-in defaults (the two texts above) — the daemon
never dies on config loss.

### 7.5 The sprint-scoped board principle (added 2026-09-01)

**Why.** Before this change both prompts told the worker to "pull from the
Backlog". So a worker idling in PULL mode would snatch up *any* `Todo` /
`In Progress` task the moment one appeared — including a task a human was still
drafting (writing its description / acceptance criteria) that had not been
readied for work. There was no way to "stage" a task before a worker grabbed it.

**The principle.** The board is split into two roles:

- **Product backlog** (`sprintId = null`, the `Backlog` lane) — a *preparation*
  area. New tasks are **created and prepared here** (title + full description,
  repro steps, acceptance criteria). The worker **never pulls from here**.
- **Active sprint** (`sprintId = <active-sprint>`) — the *working queue*. When
  a task is ready it is **activated**: its `sprintId` is set to the active
  sprint and its status set to `Todo`. The worker works **only** `Todo` /
  `In Progress` tasks **inside the active sprint**.

This gives the human a clean "prepare, then release" flow: draft freely in the
backlog at leisure, then move the ready tasks into the active sprint; the
watcher picks them up from the sprint exactly as before — but only when they
have been released.

**LOCA-284 refinement (2027-01-02).** "The active sprint" means sprints whose
status is `active` — not every non-completed sprint. The maintenance watcher
files tasks into a standing `planned` maintenance sprint; when that sprint is
newer than the project's active sprint, the old newest-non-completed-first
walk let it shadow product work (the linux-phone camera task sat in the
active sprint's Todo lane for ~70 minutes while two maintenance tasks were
adopted instead — the operator filed LOCA-284). Selection now walks **active
sprints first** (newest-first within the class), then the remaining
non-completed sprints (newest-first): product work always wins, and the
planned-sprint fallback keeps maintenance workable when there is no product
work.

**Workable item types.** The worker pulls and works **only concrete work items
— a `Task`, `Story` or `Bug`.** An `Epic` is a *container*: it does not render
on the kanban board and is not itself workable, so the worker always skips it
when picking or adopting a task, and a lane whose only candidate is an Epic
counts as **empty**. (The board *hides* Epics, but `list_tasks` does not — so
the worker must filter them out to stay in agreement with what the human sees
on the board.)

**Identifying the active sprint.** `list_sprints(projectId)` returns every
sprint with a `status` (`planned` when created, `completed` after
`complete_sprint`). The **active sprint is the newest sprint whose status is
not `completed`** (ties broken by newest start date). Sprints are created and
completed **by the human** (Paca UI or MCP); the worker only *reads* the board
and moves tasks `Todo → In Progress → Done`. If there is **no** active sprint
(none exist, or all are `completed`), there is nothing to work.

**Queue semantics.** "Queue exhausted" = the active sprint has **no `In
Progress` and no `Todo` task**. Prepared-but-unactivated tasks left in the
product backlog do **not** count as queue, and an exhausted queue does **not**
wait for the backlog to drain. When exhausted (or with no active sprint) the
worker deletes `HANDOFF.md`, writes `.agenty-done` and `/exit`s; the
watcher's idle spawner (Monitor B) re-checks later and will pick up whatever
the human has since activated into the sprint.

**When to flip `Todo` → `In Progress` (added 2026-09-01).** Flip a task to
`In Progress` **immediately upon adopting/picking it — before reproducing or
inspecting** — not "as soon as implementation starts." Rationale: a worker
session works exactly one task at a time, so the instant a task is adopted it
is the in-flight task and the board must reflect that. The old wording ("as soon
as implementation starts") made the flip a late, subjective step, so through the
long front-loaded phase (reading attachments, reproducing, inspecting, building
previews) the board showed `Todo` even though a task was actively being worked —
and the flip kept getting forgotten. Pinning it to adoption keeps the board
accurate at every step of development. (If the adopted task is already
`In Progress` it is an abandoned in-flight task being resumed — leave it there.)

**The `Blocked` lane — a parked, non-workable state (added 2026-09-01).** The
queue semantics above assume every open task is *workable*. The flaw this fixes:
a task that genuinely **cannot progress** (waiting on a human decision, a missing
external dependency, an ambiguous spec) had no terminal state other than
*In Progress*. Left *In Progress*, each rotated session re-adopted it (the
CONTINUE prompt is In-Progress-first), re-investigated it, and re-wrote
`HANDOFF.md` — a **new hash** → "fresh" — so Monitor A rotated again: a
perpetual loop (observed 2026-09-01 on VODO-107, parked human-gated and
re-rotated roughly every 25 min for hours). The fix is a **`Blocked`** status:
a worker that hits a genuine external block posts the specific question
**once**, moves the task to `Blocked`, and **does not re-investigate or re-post
it** in a later session. `Blocked` is **neither `In Progress` nor `Todo`**, so
neither CONTINUE (In-Progress-first) nor PULL (Todo) re-selects it — the queue
advances past it, and Monitor A has no fresh in-flight handoff to rotate on.
A `Blocked` task counts toward *neither* the in-flight task *nor* the Todo
queue; a human unblocks it by moving it back to `Todo`/`In Progress` when the
block clears. (This is the "second terminal state" the one-task-at-a-time model
was missing: Done = work finished, Blocked = work parked pending an external
input — and In Progress is reserved for work that is actually progressing.)

**Board queries a worker runs** (all via the paca MCP, `projectId` required):

```
list_sprints(projectId)                                  # find the active sprint
list_tasks(sprintId=<active>, statusId=In Progress)       # resume in-flight
list_tasks(sprintId=<active>, statusId=Todo)              # next ready task (drop any Epic — a container, never worked)
# (never) list_tasks(sprintId=null)                        # product backlog — not a work source

# "releasing" a prepared backlog task is a HUMAN step (the worker never does it):
update_task(taskId, sprintId=<active>, statusId=Todo)      # backlog → active-sprint queue
```

Status IDs (example board — every project's IDs differ; copy them verbatim
from `list_task_statuses`): In Progress `<status-uuid>`,
Todo `<status-uuid>`, Done `<status-uuid>`.
Workable task types: Task `<type-uuid>`, Story `<type-uuid>`, Bug `<type-uuid>`;
**not workable:** Epic `<type-uuid>` (a container —
always skipped when picking/adopting; a lane with only an Epic counts as empty).
This principle is enforced in the worker skills composed at spawn (LOCA-152;
§7's quoted texts are the pre-catalog snapshot), in the builtin fallback
prompts (`watch.sh` both `BUILTIN_*_PROMPT` + the Monitor B header comment),
and in each project's `AGENTS.md` — the "Paca Board Workflow" section that
carried it pre-LOCA-159 is now the "Board pins" section (vodoravno is the
reference, migrated 2026-12-19).

## 8. Framework layout & CLI

```
~/.local/bin/agenty                     existing; +4-line dispatch at the top:
                                              [[ "${1:-}" == watch* ]] && exec "$HOME/.local/share/agenty/watch.sh" "$@"
                                              (existing session-management path: zero changes)
~/.local/share/agenty/
  DESIGN.md                                   this document
  watch.sh                                    the watcher (NEW, ~300 lines bash+jq,
                                              same style/flags conventions as the wrapper)
~/.config/agenty/
  watch.conf                                  sourced if present (all WATCH_* knobs)
  prompt-continue.md / prompt-pull.md         retired in LOCA-158 — spawns compose from
                                              the catalog; the parity fixtures keep the
                                              legacy hop as a frozen reference
~/.local/state/agenty/                  (wrapper's existing state dir)
  watch/<sha8(project)>.json                  per-project state machine
  watch.log                                   single append-only log
  watch.lock                                  flock guard (single instance)
~/.config/systemd/user/agenty-watch.service
  ExecStart=%h/.local/bin/agenty watch
  Restart=on-failure, RestartSec=15, WantedBy=default.target
```

Per-project state JSON:

```json
{ "project": "/home/<user>/work/my-project",
  "session": "ag-my-project-325f3c2e",
  "prev_handoff_hash": "…", "consumed_hash": "…",
  "gentle_at": 0, "rotated_at": 0, "spawned_at": 0, "backoff_until": 0,
  "vllm_idle_run": 0 }
```

CLI (all part of the wrapper):

```
agenty watch                  run the daemon (foreground; unit runs it)
agenty watch --once           single pass (cron/debug)
agenty watch --dry-run        decide & log, act on nothing   (WATCH_DRY_RUN=1)
agenty watch --status         table: per project — session state (RUNNING/EXITED/
                                    NONE), attached?, handoff (age, hash, stable?),
                                    idle_run, last rotate/spawn, next action pending
agenty watch --project <P>    restrict one pass to one project
agenty watch --pause <P> | --resume <P>   manage the pause file
```

`--status` is also the human-facing dashboard: one line per project, e.g.

```
vodoravno  RUNNING  ag-vodoravno-325f3c2e  attached:-  handoff:-  idle:0/10  last: rotate 11:42
zasmeni    NONE     —                     attached:-  handoff:-  idle:12/10 → would spawn PULL (cooldown 14:02)
```

## 9. Configuration (defaults, all `WATCH_*`, via watch.conf or env)

| Knob | Default | Meaning |
|---|---|---|
| `WATCH_POLL` | 20s | loop interval |
| `WATCH_ROTATE_COOLDOWN` | 60s | min time between rotations of one project |
| `WATCH_DONE_COOLDOWN` | 1800s | min time between done-marker (A2) rotations — churn guard |
| `WATCH_ROTATE_GRACE` | 180s | C-c sent → hard kill if still alive |
| `WATCH_SPAWN_COOLDOWN` | 300s | min time between spawns of one project |
| `WATCH_SPAWN_BACKOFF_MAX` | 1800s | cap of the ×2 backoff after no-op checks |
| `WATCH_IDLE_SAMPLES` | 10 | consecutive all-zero vLLM samples needed for "idle" |
| `WATCH_SCAN_DIRS` | `$HOME/work` | where to `find` markers (depth ≤ 3) — **also the opt-in registration** (LOCA-27): a project is watcher-managed only when it sits under one of these dirs; `agenty watch <folder>` appends to this list |
| `WATCH_HANDOFF_NAME` | `HANDOFF.md` | handoff filename |
| `WATCH_NEW_SESSION_MODE` | `""` | `""` = interactive REPL (live default), `-p` = headless print mode |
| `WATCH_ALLOW_ATTACHED_ROTATION` | 0 | 1 = rotate even if a human is attached |
| `WATCH_DRY_RUN` | 0 | log decisions, no actions |
| `WATCH_PRIORITY` | `""` | `name=score` pairs; higher = higher priority (see §13) |
| `WATCH_PRIORITY_DEFAULT` | 5 | score for unlisted projects |
| `WATCH_TOP_IDLE_SAMPLES` | 3 | quiet samples before the TOP-priority project may spawn |
| `WATCH_PREEMPT` | 1 | 1 = top project reclaims a lower-priority watcher session |

Reuses wrapper env where sensible: `AGENTY_VLLM_URL` for the metrics URL.

## 10. Failure modes & edge cases

| Situation | Handling |
|---|---|
| `HANDOFF.md` mid-write / truncated | stability gate (unchanged for 2 passes) + reader-side ground-truth verification in the new session |
| Old handoff, new session just adopted it | `H.fresh` gate (mtime > session start) → no rotation |
| Rotation loop (handoff rewritten in a tight cycle) | each rewrite = one completed task; `ROTATE_COOLDOWN` + spawn cooldown bound the rate; `consumed_hash` guarantees each handoff is consumed exactly once |
| `agenty` re-attach no-op on live zombie | watcher kills the zombie session **before** invoking `agenty` |
| Human attached, agent left a handoff | skip rotation (default), log; the user's manual flow wins; after the session ends, Monitor B picks up per cooldown |
| vLLM down / metrics unreachable | `idle_run` pinned to 0 (no B spawns); A unaffected; spawns that fail model validation are logged and retried next pass under cooldown |
| Two idle projects at once | at most one spawn per pass; the spawned session makes vLLM busy → the other waits naturally |
| Queue exhausted, empty-check sessions churn | no-op backoff ×2 (cap 30 min): one short check session per 5→10→…→30 min |
| No-work session lingers at the REPL (a live session blocks the idle spawner forever) | protocol: sessions **exit** (`/exit`) when no work remains → pane parks at the exit banner (EXITED) → Monitor B reclaims → PULL spawn; A2 backstop: a lingering RUNNING session with a fresh/stable/unconsumed `.agenty-done` marker is C-c/killed and restarted with PULL, rate-limited by `WATCH_DONE_COOLDOWN` (30 min) so an empty queue cannot churn a rotate loop |
| Done marker stale (written by an older session) | `D.fresh` gate (mtime > session start) → no trigger; sessions delete the marker when they pick up work; a new session rewrites it on its own no-work exit |
| Handoff and done marker both fresh | handoff C-c takes priority (`done` machine waits while `gentle_at` is set); the CONTINUE prompt deletes the stale marker on start |
| `--status` must stay read-only | the done-marker `rm` is gated on `SIM_STATE` (0 under `--status`); all staging state writes too |
| Agent ignores "stop after handoff" (print mode) | session stays RUNNING with fresh handoff → C-c/kill path fires after grace |
| Session crashes mid-task, no handoff | S=NONE + board In Progress → PULL prompt resumes the abandoned task |
| **The watcher's own bring-up session** (e.g. this session runs inside `ag-vodoravno-*` unattached) | (a) ship with `WATCH_DRY_RUN=1` first; (b) pause file as emergency stop; (c) `H.fresh` gate — currently no `HANDOFF.md` exists in vodoravno, so nothing triggers today |
| Marker exists but project dir deleted | discovery skips unreadable roots, logs once |
| Watcher double-started | `flock` on `watch.lock`; second instance exits |
| Zombie panes piling up (user-interactive sessions that died long ago) | Monitor B reclaims them as a side effect (EXITED → kill) — no separate cleanup needed |

## 11. Rollout

1. **Implement** `watch.sh` + dispatch + prompts + unit (dry-run flag wired).
2. **Dry-run validation** (unit with `WATCH_DRY_RUN=1`, enabled):
   - `agenty watch --status` must show `vodoravno RUNNING` (proves the
     process-tree detector works where `pane_current_command` says `bash`) and
     `zasmeni NONE`;
   - simulated zombie: throwaway dir with marker + `tmux new-session -d`
     parking at the banner + fresh fake `HANDOFF.md` → `--once` logs
     "would ROTATE/CONTINUE" with the right session;
   - simulated idle: same throwaway, no handoff, `WATCH_IDLE_SAMPLES=2` →
     "would spawn PULL";
   - 24–48 h on the real projects: only expected "waiting/idle" lines.
3. **Supervised live**: enable real actions; watch the first CONTINUE rotation
   and the first PULL spawn end-to-end (marker rewritten, new pane shows the
   static prompt as first message, agent announces handoff adoption / queue
   check, board stays accurate). Do this on the lower-stakes project first.
4. **Unattended**: remove dry-run; keep `--pause` documented as the stop valve.

Acceptance: one full task cycle on a live board with zero human interaction —
session N leaves `HANDOFF.md` → watcher rotates → session N+1 adopts, finishes
the task to the Done gate, rewrites the handoff → … → queue exhausted →
`HANDOFF.md` deleted → empty-check sessions back off to the 30-min cap.

## 12. Decisions (resolved to the live values)

1. **New-session mode**: **interactive REPL** (live default,
   `WATCH_NEW_SESSION_MODE=""`). A spawned pane is a normal interactive claude
   session the user can open via `agenty --list` and take over; the
   rotation's C-c → grace → kill path stops these at handoff boundaries, and a
   session that ends mid-thought parks at the exit banner (reclaimed as EXITED).
   (`-p` headless remains available for unattended-only operation if ever
   preferred.)
2. **Attached guard**: default = watcher never rotates a session with a human
   attached. (Alternative: rotate regardless.)
3. **Empty-queue cadence**: first check right after the previous session dies
   + model idle (~4 min), then 5 min, doubling to 30 min.
4. **Scope**: all projects found via markers under `~/work` (vodoravno +
   zasmeni today). Opt-out = `--pause` (or delete the marker).
5. **Housekeeping**: add `HANDOFF.md` to the projects' `.gitignore` (the
   protocol says never commit; the marker is already ignored, the handoff is
   not listed). Trivial, optional — the agent already obeys the rule.

## 13. Per-project priority, quiet gate & preemption (added 2026-09-30)

### Context
The vLLM server was reconfigured (2026-09-29 ~19:08) to `--max-model-len 262140`
with a KV cache of ~507 988 tokens → `kv_cache_max_concurrency` ≈ 1.94 → the
watcher's concurrency cap is **1**: the box can serve ~one full-context request
at a time. The old box-wide live-session-count guard then let a single *parked*
manual session (an idle REPL, holding no KV) block **every** spawn forever, and
projects were processed in `find` order with no notion of priority.

### What changed
1. **Per-project priority** (`WATCH_PRIORITY="name=score …"`). The pass
   processes projects in descending priority (tie → name asc), so the top
   project gets the one-per-pass spawn and the free slot first. Live config:
   `vodoravno=10` (highest), `value-screener=1 zasmeni=1 work=1` (lowest).
2. **Per-priority quiet gate** (replaces the live-count guard in `do_spawn`).
   A project may spawn only when vLLM has been quiet
   (`num_requests_running + num_requests_waiting == 0`) for:
   * **top-priority project**: `WATCH_TOP_IDLE_SAMPLES` (3 × 20 s = 60 s) — it
     starts as soon as the **manual sessions have finished computing**; an
     idle REPL / lingering claude holds no KV and does not block it;
   * **everyone else**: `WATCH_IDLE_SAMPLES` (10 × 20 s = 200 s) — they use the
     bandwidth only when the machine is sustained-idle.
   The MemAvailable guard in `do_spawn` is unchanged.
3. **Preemption** (`WATCH_PREEMPT=1`). The top-priority project with **real
   work** (a `HANDOFF.md` left behind) and vLLM busy right now (`IDLE_RUN==0`)
   may gently reclaim a RUNNING **lower-priority watcher-owned** session:
   C-c → `WATCH_ROTATE_GRACE` (180 s) → `tmux kill-session` (staged in
   `preempt_gentle_at`, one C-c total). It **refuses** when any manual/
   external/attached session is RUNNING — that may be what is computing, so
   the watcher waits for the manual session to finish instead.
4. **External (manual) session detection.** `do_spawn` now records
   `spawned_marker_started` (the `.agenty-session` start epoch of the
   session the watcher actually spawned). A RUNNING session whose marker start
   differs is **external** (a human started it via `agenty`) and is
   exempt from ALL watcher actions: handoff/done/mcp rotations, stuck/stall
   reclaims and preemption. This also fixes a latent hazard: the old
   attached-only guard could not see a *detached* manual session and would
   have C-c'd + killed it on a fresh `HANDOFF.md` (manual sessions write
   HANDOFF.md during normal git flow).

### Resulting behavior (live values)
* **vodoravno** (10): starts within 60 s of the machine going quiet whenever it
  has work — and preempts a low-priority watcher session if one is what keeps
  vLLM busy. A running vodoravno session (manual or watcher-owned) is rotated
  only by markers (unchanged); a manual one is never touched.
* **value-screener / zasmeni / work** (1): spawn only after 200 s of vLLM
  quiet — i.e. when the machine is idle.
* **Manual sessions**: always waited on (their computing = vLLM busy = the
  quiet counter resets to 0 for everyone); never rotated, killed or preempted.
* A lingering (idle-at-REPL) manual session does **not** block anyone: it
  holds no KV. When its claude process exits, the watcher reclaims the zombie
  tmux pane and the project's normal CONTINUE/PULL path resumes.

## 14. Interrupted-session auto-recovery & orphan marker recovery (added 2026-11-27)

### Context
Worker sessions have been dying **mid-turn** — a failed tool call, an API
error, a model abort — and sitting in the empty REPL input box with no
`HANDOFF.md`, no done marker, no mcp-stale marker. The existing guards could
not see this state:
* **Stuck/stall guards** only fire when the conversation is *not* fresh vs the
  spawn baseline — i.e. when the session did **no** work. An interrupted
  session had worked hard (that's how it got long enough to die); it looks
  "normal" to them.
* **Handoff/done rotation** requires a marker the dead session never left.
* **Preemption** only touches a session when the box is full and the top
  project has a handoff.

So the session sat idle **forever**, holding the box's single KV slot, until
someone manually attached and closed it. Two sub-issues: (a) the watcher had
no "interrupted" detection at all, and (b) in the live case the project was
invisible entirely — the repo dir had been deleted and recreated, so the
untracked `.agenty-session` marker was lost, the session became an
**orphan** (`lc-*` session with no marker anywhere), and no monitor ran for
it at all.

The requirement (2026-11-27): the watcher must **resolve** this state
automatically — kill the dead session, respawn, and leave a marker with the
previous session's context so the fresh session does **not** start blank.
No human step.

### What changed
1. **Monitor C — interrupted-session auto-recovery.** For a RUNNING,
   watcher-owned, non-attached session the pass now checks, in addition to
   the marker triggers — **all must hold**:
   * `pane_idle`: the REPL input line (3rd line from the bottom of the pane)
     is empty (`❯` + NBSP only) **and** none of the last 16 pane lines shows
     live activity — the `✻ <turn>` line (present while the turn is active,
     with or without the generation timing), `Compacting…`, `Retrying…` or a
     `⎿ Running…` tool status. (Wide window on purpose: while a tool runs the
     `✻` line can sit 10+ lines above the bottom edge; a compacting session
     must never look idle. The input box stays empty even while the model
     generates — the live line, not the box, is the signal.) Finished-turn
     completion summaries are NOT live activity: lines carrying the adapter's
     `idle-done-line` token (claude-code: `"· done "`, as in the persistent
     `✻ Cooked for 1m 31s · done 12:11 AM`) are dropped from the marker scan
     before it runs — a completion line sharing the spinner's glyph would
     otherwise read an idle session as working forever (2026-12-30 incident,
     LOCA-263; the input-box check still sees the raw window).
   * `conv_quiet`: the newest `.jsonl` in
     `~/.claude/projects/<proj-esc>/` is older than `WATCH_INTERRUPT_MIN`
     (live: **10 min**) — claude appends per message/tool result, so real
     work is always fresh.
   * `!pane_work_in_flight`: no **descendant** of the pane process is in
     state R (on-CPU) or D (uninterruptible I/O). This catches the one
     false-quiet case the pane cannot see: a **background** build/test
     running under the pane while the REPL looks idle. An idle session's
     whole process tree is sleeping (S). One `/proc` sweep + BFS.
   * **did-work**: the conversation is fresh vs the spawn-time
     `conv_baseline` (only checked when a baseline exists). Mutual-exclusion
     key: Monitor C requires did-work; the stuck/stall guards require the
     opposite. A session can never match both.
   * **no marker triggers**: a fresh `HANDOFF.md` / done / mcp-stale marker
     means the session *declared* its next step — the correct recovery is the
     normal rotation, not a reconstruction.

   No skip is ever silent: whenever a gate above holds the session back, the
   pass logs `INTERRUPTED-check skip <session>: <reason>` to `watch.log` —
   `attached`, `pane-not-idle`, `conversation-active`, `work-in-flight`,
   `no-baseline`, `no-work-since-baseline` or `rotation-pending`. The line is
   written only when the reason CHANGES (per-session state key `int_skip`),
   because the pass polls every 20 s — a stable skip is logged once, never
   flooded; state survives watcher restarts, so a restart does not re-log it.
   A recovered session clears the key (LOCA-263 — the 2026-12-30 skip went
   unseen for 2 h 23 m precisely because it was silent).
2. **The recovery action** (when all hold): the watcher
   * writes a **recovery `HANDOFF.md`** at the repo root, reconstructed from
     what it can see — the conversation log tail (last 2 substantial
     assistant text blocks, verbatim), the last user message, the pane's
     task list at interruption, and git state (branch, `status --short`,
     last 5 commits) — explicitly marked *watcher-written, verify against
     ground truth*;
   * **kills the dead session** (`tmux kill-session` — no C-c grace: the
     pane is verified idle, the conversation verified quiet, the process
     tree verified sleeping);
   * logs the event to `watch.log` (no email — the recovery is automatic;
     added 2026-11-27 after the operator asked to drop the per-episode mail).
   The marker is written **before** the kill on purpose: if the kill fails
   (or the pass dies mid-way), the next pass sees a RUNNING session with a
   fresh, unconsumed handoff and the standard Monitor A rotation completes
   the recovery.
3. **The replacement spawn** is the unmodified Monitor B path: no session +
   `H_PRESENT` → spawn with the **CONTINUE prompt** when a free KV slot
   exists. The CONTINUE prompt already tells the session to *read the
   handoff and verify its claims against ground truth* (git/board) — so the
   reconstructed context flows through the existing protocol unchanged. The
   session continues the in-flight task from the handoff's task list and
   conversation pointer, instead of starting blank.
4. **Preemption guard**: `preempt_check` now skips a target session that is
   `pane_idle` **and** `conv_quiet 5` — an idle session holds no KV (so it is
   not what fills the slot) and killing it would lose in-flight context that
   Monitor C could still recover.
5. **Orphan-session marker recovery** (`adopt_orphan_sessions`). Every pass,
   before marker discovery, each live `ag-*` tmux session — or a pre-rename
   `lc-*` one during the LOCA-25 transition — whose name does not
   match any marker's session is checked: the pane process's cwd
   (`readlink /proc/<pid>/cwd`, trailing " (deleted)" stripped) must exist as
   a directory, contain **no** `.agenty-session`, and the session name
   must match `ag-<basename>-<md5(project path)[0:8]>` (or the old `lc-…`
   form while pre-rename sessions live) — the name proves the
   framework created it for that exact path (the path hash, not just the
   basename, is the ownership proof: a repo recreated at the same path
   re-hashes identically). The marker is then **restored** with the session's
   real `session_created` epoch as `started=` plus a `restored=<now>` field,
   so `spawned_marker_started` still equals it and the session counts as
   watcher-owned (not external). Idempotent; runs on `--status` too.

### Resulting behavior (live values)
* A session that died mid-turn and idles at the empty input box is
  **recovered automatically ~10 min after it goes quiet**: recovery
  HANDOFF.md written → dead session killed → replacement CONTINUE session
  spawned when a free KV slot exists (event logged to watch.log, no email).
  The box's KV slot is freed immediately; no human action needed.
* The replacement session **does not start blank**: it reads the recovery
  handoff (last words, task list, git state, conversation-log pointer),
  verifies it against ground truth, and resumes the in-flight task.
* **Safety gates** that keep a live session from being recovered by
  mistake: attached (human at the wheel) or external (manual) sessions are
  never touched; a session with ANY live pane activity, conversation write
  in the last 10 min, or R/D descendant process is never a candidate; a
  session that left a marker takes the normal rotation instead.
* A repo deleted + recreated at the same path (2026-11-25 → 27 vodoravno
  incident) no longer strands its session: the orphan is adopted on the next
  pass, the marker is restored, and the session is managed (and recoverable)
  as normal.
* Verified live 2026-11-27: detection + keep/clear cycle on the sitting
  vodoravno session (repeatedly cleared when the user attached and worked,
  re-fired when they left — the user-activity gate works), value-screener's
  normal handoff rotation (genuine marker → C-c → grace → kill → CONTINUE
  spawn) ran alongside without interference.
* DRY mode: detection runs and the table shows `RECOVERING` with a
  "would RECOVER …" action, but no handoff is written and nothing is killed.

## 15. Opt-in watching — `agenty watch <folder>` (added 2026-12-09, LOCA-27)

### Context
Starting a project with `agenty` used to make the watcher daemon manage it:
discovery adopted ANY live `ag-*`/`lc-*` tmux session by its project path, and
orphan-marker recovery restored markers for sessions whose `.agenty-session`
had been lost — whether or not anyone ever asked for that folder to be
watched. The 2026-12-08 doop incident is the shape this task exists to kill:
the watcher picked up `/home/i/ai-server/doop` (a folder nobody registered)
through a live session and spawned it with the PULL prompt, although
`agenty watch` had never been used for it.

### What changed
* **The registration IS `WATCH_SCAN_DIRS`** (the `watch.conf` list; precedence
  conf > env > built-in). `agenty watch <folder>…` appends the folder to that
  list — existing entries and trailing comments survive, relative paths
  resolve against the cwd, trailing slashes are stripped, a missing folder
  dies before any write, and re-registering an already-watched folder is a
  no-op that reports `already watched` (idempotence is a hard repo
  requirement). The conf is only rewritten when something was added.
* **Every discovery path is gated** against the registered set: the marker
  loop in one pass (covers the `find` sweep AND the tmux adoption path) and
  `adopt_orphan_sessions` (a lost marker is never restored for an unregistered
  folder). A project outside the scan dirs is invisible: no adoption, no
  recovery, no state file, no decision row, no spawn.
* **Starting a project with `agenty` registers nothing** — a new project runs
  as an ordinary agenty session until someone opts it in. The pause valve
  (`.agenty-watch-pause`) stays as the operator-level override on top.
* Both implementations carry the same surface byte-for-byte: the bash oracle
  (`watchers/task-rotation/watch.sh`) and the Go binary (`go/cmd/agenty`)
  produce identical exit codes, stdout and conf bytes — pinned by the
  CLI-parity block and fixture I in `tests/go-status-parity.sh`, and by
  scenarios S24–S26 in `tests/watcher.sh` (unregistered ignored, registered
  fully managed, registration CLI).

### Resulting behavior
* The already-managed projects stay managed without re-registration: they are
  already listed in the live `watch.conf` `WATCH_SCAN_DIRS` — the conf *is*
  the registration, so grandfathering is the default, not a migration step.
* A folder enters the watched set only after `agenty watch <folder>`;
  `agenty watch --status` lists exactly those folders.
* Orphan recovery still works for registered folders whose session or marker
  was lost (the S25 guard against the gate over-blocking recovery).

## 16. Settings panel — a localhost-first web UI over the config surface (added 2026-12-09, LOCA-30/31/32)

### Context

The framework's configuration surface is files (`watch.conf`, the two prompt
files, `mcp-keep.json`, `panel.conf`) and the `agenty` CLI. That works for
operators who live in a terminal, but it leaves two gaps: there is no way to
see the watcher's live state without running a command, and editing config
means hand-editing files whose format tooling later has to preserve
(line-preserving edits, backups, secret masking). The settings panel closes
both gaps as a local web app: the backend shipped as LOCA-30 (0.10.0), the
designed six-screen UI as LOCA-31 (0.11.0), and LOCA-32 made it documented,
hardened and covered by the gate suite.

### What it serves

`agenty panel` starts an HTTP server with everything embedded in the binary —
the shell document, the css/js design system and the API — so it renders on a
machine with no internet at all (zero network fetches; system font stacks).
Screens: Login, Overview, General, Watcher, MCP Servers (the Agent &
Prompts screen was retired in LOCA-158 — the catalog screens are the
prompt face now).
The API behind them:

- `GET /api/health` — liveness, unauthenticated.
- `POST /api/login`, `POST /api/logout`, `GET /api/session` — the PAM
  sign-in (below).
- `GET /api/status` — the read-only `agenty watch --status` sequence run
  in-process: per-project decisions and sessions, engine probe, watcher
  configuration, machine facts, log tail. Serialized, panic-guarded, one
  pass at a time, no artifact left on disk.
- `GET|PUT /api/config/watch` — the watch.conf knobs (line-preserving edits).
- `GET|PUT /api/config/mcp` — the MCP allowlist, secrets masked.
- `GET|PUT /api/config/panel` — the panel's own knobs (a PORT/BIND change
  answers `restart_required`).
- `POST /api/watcher/pause|resume|register` — the same `.agenty-watch-pause`
  marker and `WATCH_SCAN_DIRS` registration the CLI touches; pause/resume
  only for folders already registered for watching.
- `POST /api/prompts/restore` — stock prompt files, compare-then-write.

### Sign-in and sessions

Verification goes through the system's own PAM stack the one way an
unprivileged local tool can reach it: setuid sudo authenticates the invoking
machine user (common-auth → pam_unix) and then runs `true`. The password
travels only through the stdin pipe — never stored, never logged, never an
argument. Fail-closed by construction: the submitted username must equal the
invoking OS user; a host without a usable sudo answers 503 (never an implicit
pass); every failure path is one generic 401 — no detail that could aid
enumeration. Sessions are in-memory tokens (32 random bytes from
`crypto/rand`): a restart signs everyone out and nothing credential-shaped
ever reaches disk. The token rides in a `SameSite=Strict` + `HttpOnly` cookie
or a Bearer header, and every session lookup — valid, expiry, drop — scans
the live tokens in constant time (LOCA-32), so neither the lookup's work nor
its timing depends on which token matched, or whether one did.

### What it edits (and how)

Every write goes through one line-preserving conf writer: existing entries
and trailing comments survive, writes are atomic, and the replaced file is
backed up as `*.bak-pre-panel-<UTC>` first. An unchanged save is a full
no-op (no backup, no rewrite). The MCP allowlist keeps its secret contract:
GET masks secret-shaped values, the `********` sentinel in a PUT means "keep
the stored value", a rotated secret is never echoed, and a freshly created
file is 0600.

### Port, bind and precedence

Defaults: port **8420**, bind **127.0.0.1**, session TTL **480 minutes**;
precedence mirrors watch.conf exactly — `panel.conf` > environment
(`PANEL_PORT` / `PANEL_BIND` / `PANEL_SESSION_MINUTES`) > built-in defaults.
The panel is deliberately NOT autostarted. It is packaged as a systemd user
service (`systemd/agenty-panel.service`, LOCA-33) — `Restart=on-failure`
with the watcher's house style — but `install.sh` installs and enables that
unit ONLY with an explicit `AGENTY_ENABLE_PANEL=1`; the default is OFF,
because the panel serves a config-write API on localhost and autostarting
it would be a surprising attack-surface change. An existing unit file is
never overwritten (a differing file is left in place for the operator to
resolve); `uninstall.sh` removes the unit with a backup, like the other
units. Enable it deliberately with:

```bash
AGENTY_ENABLE_PANEL=1 ./install.sh        # seeds + enables the unit
systemctl --user start agenty-panel       # or just: enable --now
```

### Hardening (LOCA-32)

- **Bind-address guard** — the panel is localhost-first. A non-loopback bind
  is refused unless the operator opts in with `PANEL_ALLOW_NON_LOOPBACK=1`
  (only `1`/`true` count — anything else fails closed); with the opt-in it
  proceeds behind a loud warning. The guard checks the RESOLVED bind, so
  `panel.conf` and the environment alike are covered, and every restart
  path — the only way a bind change takes effect — passes through it.
- Request bodies capped at 1 MiB; mutations require
  `Content-Type: application/json` (415 otherwise), so a cross-site form
  post cannot reach them without a CORS preflight.
- No secret material in logs or error bodies: the password never leaves the
  stdin pipe, request lines are logged without bodies, and the hermetic
  suite greps every log for its fixture secrets after each run.
- Constant-time session lookup (above).

### Resulting behavior

- The panel is safe by default: loopback-only unless explicitly opted in,
  PAM-verified, fail-closed, and every edit it makes is backed up.
- It is covered by the gate: `tests/panel.sh` runs hermetically (sandboxed
  HOME, a fake sudo first on PATH, throwaway loopback ports, `env -i`
  launches; the binary carries no test backdoor — between suite and
  production only PATH differs) and skips cleanly when no Go toolchain is
  reachable.
- The design source is the Doop canvas `MgQy45lKWS` (Login, Overview,
  General, Watcher, MCP Servers frames).

## 17. Web UI — the whole experience over the network (added 2026-12-15, LOCA-87…92)

### Context

The settings panel (§16) put *configuration* in a browser but left the
operational half — what is running, what the daemon decided, what happens
next — on the terminal, and it is localhost-only by design. The web-UI
story (LOCA-62, `docs/PLAN-web-ui.md`) answers the operator's ask: monitor
the agents' state and steer them when needed, reachable on the network,
with the settings panel folded in but still its own command. Landed as
five outcomes: server + access (LOCA-87, 0.42.0), monitoring API
(LOCA-88, 0.43.0), steering API (LOCA-89, 0.44.0), shell + Dashboard /
Sessions / Activity screens (LOCA-90, 0.45.0), settings folded in
(LOCA-91, 0.46.0), docs (LOCA-92). The Watcher & daemon operational screen
(doop frame 27) is a separate outcome (LOCA-94) and is not implemented.

### What it serves

`agenty ui` — the same Go binary, the same embedded shell and assets
(zero network fetches), the same server machinery as the panel: PAM auth
through setuid sudo, the in-memory session store, the JSON guard, the
config writers. New read routes (`/api/ui/sessions`, `/trace/<project>`,
`/queue`, `/log`, `/pane/<project>` — every one auth'd and read-only; the
pane route never injects input) and two new write routes
(`/api/ui/steer/<project>` with pause/resume/rotate/stop/spawn, and
`/api/ui/daemon` with pass/restart), serialized under one steer mutex and
audit-logged to `watch.log` with the acting user. The panel's existing
routes ride the ui server under the ui sign-in — faces of those routes,
not a parallel implementation.

### Access model — warn and allow, TLS as the recommended posture

The default bind is **0.0.0.0** (the operator's ask), and LOCA-96 moved
the guard's policy at the operator's ask: a plain `agenty ui` on a
reachable network **starts** and logs a loud warning — the LOCA-87
fail-closed refusal is retired. The warning names the exposure, says so
when it serves cleartext (no TLS pair), and points at the ways to narrow
the scope: the run-scoped flags `--local` (loopback only) and
`--network <addr>` (one address), or `UI_BIND=127.0.0.1` in the config.
A half-configured or broken TLS pair is still a refusal — never a silent
downgrade — and every non-loopback start logs a loud warning, TLS or
not. `UI_ALLOW_INSECURE` is kept only so existing configs and
environments keep parsing; a non-loopback bind no longer needs it. Knobs
(`UI_BIND`, `UI_PORT` 8421, `UI_SESSION_MINUTES` 480, TLS, legacy opt-in)
live in `~/.config/agenty/ui.conf` with the watch.conf precedence (file >
environment > defaults), and the bind-scope flags override both for one
run; the Settings → Access & security card edits the knobs through the
line-preserving writer and says plainly that the policy reacts on the
next start. Sessions stay per-command: a panel token never authorizes
the ui and vice versa. The unit `agenty-ui.service` is OFF by default
like the panel's — `AGENTY_ENABLE_UI=1 ./install.sh` seeds and enables
it.

`agenty ui -d` (LOCA-139) adds a **background session** for the ssh-
from-phone case: the server runs as a detached child of the binary with
its own session, so a dropped connection takes nothing down; it journals
to `~/.local/state/agenty/ui/ui.log` with a pid record beside it. Starting
again while one runs is a no-op that confirms the running session;
`agenty ui stop` stops it or reports that none is running — signalling
only a process whose command line carries the background marker (a pid the
kernel reused is never killed) and cleaning a stale record on sight. The
deploy refreshes the session too (LOCA-234): `install.sh` applies the same
identity gate, stops a live session and relaunches it detached on the
just-deployed binary — a stale record reads as no session and the step
stays a clean no-op — and an installed `agenty-ui.service` is restarted in
the same step when it is running. The bind policy, the warning and the
sign-in model are unchanged; the foreground path registers no record and
stops with Ctrl-C as before.

### What it steers (and how)

Steering writes the same markers and runs the same commands the CLI
writes — pause/resume touch `.agenty-watch-pause`; rotate is the
daemon's own grace chain (C-c, grace period, kill, spawn on the continue
prompt); stop kills without restart; spawn runs one spawn now through
the daemon's guard chain (free KV slot, memory guard, live cap,
cooldowns); daemon restart is the one sanctioned mid-flight
`systemctl --user restart agenty-watch`. The screens expose
pause/resume/rotate/stop on Sessions; spawn and the daemon's
pass/restart are API-only until the Watcher & daemon screen (LOCA-94)
lands. Every action is audit-logged
**before** it runs (`steer: <action> by <user> (ui)` in `watch.log`),
path-validated to registered folders, and refused with 400/404/409 on
bad input or closed guards. Nothing is cached client-side beyond the
selected project in the URL; the UI never re-decides — the decision
logic is the watcher's alone.

### Relationship to the CLI and the panel

Nothing is retired: `agenty watch --status` stays the byte-parity oracle
(`tests/go-status-parity.sh`), `agenty panel` stays a separate
localhost-first command with its own sessions, and the parity harnesses
never invoke the ui. The ui face groups its nav — Monitor (Dashboard,
Sessions) · Operate (Watcher, Activity) · Configure (Settings) — while
the panel face keeps its flat settings nav; the panel screens are
deep-linked under Settings with one sign-in.

### Verification

`tests/ui.sh` (wired into `tests/smoke.sh`) runs hermetically: sandboxed
HOME, fake PAM oracle, throwaway loopback ports — and covers the bind
policy's warn-and-allow start and warning, the `--local` / `--network`
flags and their refusals, the TLS pair's refusals and transport split,
every route's 401s, the steer/daemon audit lines, the settings fold-in
and the cross-command session isolation. The access guide — TLS setup,
the firewall expectation, what cleartext on the network exposes — is
`docs/WEB-UI.md` (LOCA-92, updated by LOCA-96).

## 18. The notification event stream — one JSON line per notable event (added 2026-12-17, LOCA-124)

### Context

The framework already reacts to everything — parks stalled tasks,
reclaims zombies, notices a dead engine — but it only *says* so in logs
and boards nobody is watching. The notifications story (LOCA-123,
`docs/PLAN-notifications.md`) adds the way for the machine to **speak
up**: one event stream, two delivery channels (in-tab browser
notifications and SMTP mail), one settings screen over a shared filter
list. This section is the first outcome (LOCA-124) — the stream itself
and its config file. The channels read from here and have landed: the
browser channel is LOCA-126, the email channel is LOCA-127, the settings
screen is LOCA-125 — all four outcomes are in.

### The stream

`~/.local/state/agenty/events.log` — append-only, **one JSON line per
event**, written by the deployed binary from the watcher, the
maintenance engine and the installer. Every line carries the same eight
fields, always present, never omitted: `ts` (RFC3339 UTC), `kind`,
`severity`, `project`, `task`, `title`, `detail`, `source`. v1 has nine
kinds with fixed severities — `task.blocked`, `engine.down` and
`deploy.failed` are critical; `queue.exhausted`, `session.stalled` and
`watcher.error` warn; `task.done`, `session.reclaimed` and `engine.up`
are info. `source` names the writer (`watch`, `maintenance`, `ui`,
`cli`). The emitter validates kind and source before appending, so a
malformed line never enters the stream.

Rotation keeps the file bounded: at the cap (1 MiB by default,
overridable with `AGENTY_NOTIFY_MAX_BYTES`) the stream moves to
`events.log.1` — exactly **one** backup generation, rotate-before-
append, no `.2` pile-up. A line is never split: the fresh file may
overshoot the cap by at most one line.

### The gate — an unconfigured machine grows nothing

Automatic emission is gated on the existence of
`~/.config/agenty/notify.conf`. The file is seeded from
`config/notify.template.conf` by `install.sh` (mode 0600 — the real one
carries the SMTP password) and by the panel's config API on first read;
it is **never overwritten**. A machine that never opens notifications
grows neither `events.log` nor the engine state file — which is also
what keeps the parity harnesses' byte-identical state snapshots honest
(their sandboxes never have the file). The explicit CLI is never gated:
`agenty notify emit` is the operator's own intent, stated out loud.

### Emission points (additive only)

Nothing changed about what the watcher *decides*; emission is a call
site that drops its error after the decision already happened: autopark
(`task.blocked`), done-marker rotation (`task.done`, `queue.exhausted`),
stuck and stall reclaims (`session.reclaimed`, `session.stalled`),
maintenance-watcher spawn failures (`watcher.error`) and an
`install.sh` failure (`deploy.failed`, from an ERR trap that fires only
after the new binary is deployed and only when a real run happened). A
third emission is the **engine transition tracker**: `engine.state` in
the watch state dir records the last known up/down and a pass emits
`engine.down` / `engine.up` on flips only — a first pass or a corrupt
state file re-baselines silently, so a restart never re-announces a
stable engine.

### The email channel (added LOCA-127)

The second channel hangs inside the emitter itself: after a successful
append, the delivery attempt runs for the event just written. It reads the
same `notify.conf` (SMTP host, port, security, from, recipients, password
— the template's `<REPLACE_ME:…>` placeholders read as *unset*, so a
seeded-but-untouched file configures nothing), is gated on
`NOTIFY_EMAIL_ENABLED=1` plus the shared filter list (empty = every kind),
and never returns an error: a broken mail path audits itself to
`watch.log` and the decision that produced the event stands. TLS is
required unless `security=none` is explicit — no silent cleartext
downgrade — and bounded deadlines (10 s dial, 30 s conversation) keep a
dead SMTP host from stalling the decision loop. The password exists only
in the 0600 config: never echoed by any response, never logged, never in
a message body. The message is a `multipart/alternative` (LOCA-274,
`docs/PLAN-stylized-email.md`): the `text/plain` part is byte-identical
to the pre-stylization body — the fallback old clients and screen readers
get — and the `text/html` part is the designed template render: a 600 px
table under the dark brand band with the severity pill (info stone, warn
amber, critical oxide red), the event's meta grid and the stream pointer,
email-safe by construction (inline styles, hex colours, no external
resources). Both send sites render through the same template, so the test
mail verifies the real path; a render failure is visible — audited on the
event path, a 500 on the test button — never a plain-only fallback. Every
send — automatic or the settings screen's test mail — leaves one audit
line in `watch.log`'s steering format (`[<ts>] [<project|*>] notify:
email <kind> → N recipients`, or `FAILED: <reason>`).

### Faces

- **CLI** — `agenty notify emit | tail | kinds` (`emit` takes the event
  fields as flags and always writes; `tail` prints the newest N parsed
  lines oldest-first and counts corrupt ones on stderr; `kinds` lists
  the v1 catalog with severities). Its own usage text — the wrapper's
  usage stays oracle-verbatim for the parity harnesses.
- **Panel / UI API** — `GET /api/notify/events` (the stream tail,
  `?lines=N` window; corrupt lines are skipped and counted, never fatal)
  and `GET/PUT /api/config/notify` (the knob catalog;
  `NOTIFY_SMTP_PASSWORD` masks as `********` on every read and sending
  the sentinel back keeps the stored value — LOCA-30's rule; writes go
  through the same line-preserving writer at mode 0600 with a
  `.bak-pre-panel-*` backup). LOCA-126 adds the browser channel's face:
  `GET /api/notify/browser` reports whether this request's origin is a
  secure context (loopback or TLS — a cleartext non-loopback origin is
  refused the Notification API and says why), the enabled knob and the
  effective filter kinds (empty = every kind) — plus the service worker
  itself at `/sw.js`, root scope, a display the signed-in page messages
  rather than an API reader. LOCA-127 adds the email channel's face:
  `POST /api/notify/test` — one sample mail to the configured recipients,
  deliberately not gated by the enabled knob or the filter (verifying the
  channel before switching it on is the point), answering 200 with the
  recipient count, 400 naming the knob that is still a placeholder, or 502
  with the SMTP reason — never a silent drop. All routes refuse
  unauthenticated callers like the rest of the API.

### Verification

`tests/notify.sh` (wired into `tests/smoke.sh` behind
`AGENTY_SKIP_WATCHER_SUITE`) covers the CLI catalog and refusals, the
rotation shape, gated daemon emission against a stub engine (baseline
silence, down/up flips only), emitter failure isolation on a real
decision path (the stream *as a directory* — EISDIR for whoever runs the
suite), and the panel API end to end including the sentinel and the
masking. The email section (LOCA-127) drives a python SMTP sink on
loopback through the panel's test endpoint: the no-downgrade refusal,
plaintext / STARTTLS / implicit-TLS deliveries with one RCPT per address,
the refused-connection 502, the audit lines, automatic delivery with its
filter and enabled gating, and a credential-hygiene scan over every API
body, sink record and log. Since LOCA-275 the sink record itself is
asserted to BE the stylized mail — `multipart/alternative` with both
parts, the plain body's content and the severity-coloured HTML markup, on
an event send and on the test send — with a pre-stylization fixture
proving the shape check is not vacuous. `go test -run Notify` pins the emitter internals
(template ↔ tracked file byte-identity, line shape and field order, gate,
rotation, tail, marker parsing) and — under the same `TestNotify*` naming
convention — the email channel's parser, message building (including the
header-injection refusals) and transport against an in-process fake SMTP
server. The `tests/smoke.sh` installer section proves the
seeded `notify.conf` is template-identical at mode 0600 and survives a
second install run.

## 20. Skills & workflows catalog CLI (LOCA-153)

The catalog engine (LOCA-149, `docs/PLAN-skills-catalog.md`) and the watcher's
compose integration (LOCA-152) get their terminal face here: two Go-only
subcommands (the panel/tools/agents precedent — the bash oracle and the parity
harnesses never invoke them, and the wrapper's usage text stays
oracle-verbatim).

Naming note (plan §2): the catalog's units are **agenty skills** —
framework-level prompt composition — and are unrelated to the agent CLIs'
native skills concept (Claude Code skills); agent-native skills are a
different thing, and the docs say so explicitly to avoid confusion.

```
agenty workflows list|show|compose|new|delete|attach|detach
agenty skills    list|show|new|delete|validate
```

The rules the CLI lives by:

- **Every read goes through the engine** — `list`/`show` render what
  `skillsResolve` sees, `compose` prints the same bytes `Compose()` gives the
  watcher, `validate` is the engine's `Validate()` one line per problem
  (exit 1) or an ok line (exit 0). The CLI never re-implements resolution.
- **Every write is copy-on-write into the user catalog** — `attach`/`detach`
  on a shipped workflow first copy the seed into
  `~/.config/agenty/workflows/` and edit the copy; the seed stays
  byte-identical (the smoke suite pins it with a hash). `new` writes a
  skeleton and runs `$EDITOR` (refused off a terminal — the `cwPromptText`
  precedent); `delete` removes user entries only and says when a shipped seed
  becomes visible again.
- **Rule 2 is handled, not tripped over** — attaching to a workflow that
  inherits its parent's skill list materializes the full effective list
  (inherited + new) instead of a one-item list that would silently drop the
  inherited skills; detaching the last inherited skill is refused with an
  explanation (the format has no empty list — removing the declaration would
  re-inherit everything); detaching to empty removes the `skills:` key and
  says inheritance resumes.
- **The list table shows the effective truth** — source badge
  (shipped|user), the extends chain, the effective attachment count (an
  inheriting entry shows what it composes with, not what it declares).

Verification: the "skills catalog CLI" section of `tests/smoke.sh` — seven
named Go tests (`TestSkillsCli*`, pinned individually so "no tests to run"
is never green) plus an end-to-end run of the real binary under `env -i`
against a fixture catalog: usage, list rendering, compose, the attach
overlay with the seed hash-pinned, the unknown-name and unknown-skill
refusals, and validate's missing-reference/cycle report against a clean
catalog.

## 21. Context-aware scans — the per-project context digest (added 2026-12-21, LOCA-190)

Every watcher scans with knowledge of the project's recent history, so the
workers it rotates neither repeat done work, nor repeat past mistakes, nor
contradict decisions already taken. Design and delivery record:
`docs/PLAN-context-aware-scans.md`.

**One digest per project**: `~/.local/state/agenty/context/<slug>.md`, the
slug being the project root path with `/` and `.` replaced by `-` (the same
convention as the agent CLIs' session-transcript directories). Bounded
markdown, hard-capped at 8192 bytes — over the cap, sections drop bottom-up
with a truncation marker:

- **board half** — recently completed (the Done lane, top 8 by board number
  descending), the in-flight and blocked lanes (top 10 each), decision-bearing
  comments of the three most recent tasks (a 14-day window, two comments per
  task, 240 characters each, BlockNote JSON flattened to text), and attachment
  pointers (metadata only — the bytes are never fetched).
- **git half** — the branch, the VERSION file, the last 15 commit oneliner.

The builder **degrades section by section, never aborts**: an unmapped
project, a failed board read or disabled board reads leave a one-line note in
the digest ("git history only"); a git failure degrades the same way. The
digest is advisory and time-bounded — the live board and git are ground truth,
and a session that finds them disagreeing follows the board.

**Who consumes it:**

- **Rotation watcher** — refreshes every watched project's digest before the
  decision pass of each tick (TTL-gated, default 15 minutes; silent by
  contract: no watch.log lines, a failure never fails the pass). Workers read
  their project's digest at session start, before adopting: the
  `project-context` skill attached to both worker workflows carries that
  instruction, and the paragraph is mirrored verbatim into the two frozen
  prompt anchors — the byte-identity compose==anchor contract is unchanged.
- **Maintenance watcher** — refreshes the digest before each project scan via
  `agenty context <dir> --path` (TTL-gated, failure never fatal; an absent
  binary skips silently — no hourly noise on boxes without the digest face),
  and its currency findings gain the **git-bump cross-check**: a coordinate a
  commit inside the window (default 14 days) already bumped in the ecosystem's
  manifests is dropped with a logged reason and a report line. The
  unknown-never-drops discipline holds (no repo, no commits in the window, no
  manifest evidence → the finding stays), and LTS/security findings never pass
  through the cross-check.
- **CLI** — `agenty context [<dir>]` builds and prints the digest (`<dir>`
  defaults to the cwd); `--path` prints just the file path (building when
  missing); `--force` rebuilds regardless of age; `--quiet` suppresses the
  print. An explicit call always builds, even with `WATCH_CONTEXT=off`.

**Config** — `WATCH_CONTEXT` (unset = on; `off` disables the daemon refresh)
and `WATCH_CONTEXT_TTL_MINUTES` (default 15) in watch.conf; the maintenance
side reads `MAINT_CONTEXT`, `MAINT_CONTEXT_WINDOW_DAYS` and `MAINT_AGENTY_BIN`
from `~/.config/agenty/maintenance.conf`.

**Non-goals (v1)** — no spawn-time prompt splice (file delivery first), no
semantic search over history (structured and bounded, not a retrieval
system), no change to the rotation decision table, the maintenance dedupe
semantics or the autopark machinery, no `--status`/panel freshness column.

Verification: the digest builder's unit tests (sections, ordering, the
comment window, the cap, degradation, TTL, kill switch), the
"context digest" section of `tests/smoke.sh` (the CLI face over a throwaway
git repo under a throwaway HOME, the skill delivery and the mirrored anchors,
the documented conf keys), the watcher suite's S58/S59 (the real binary's
tick building the digest from a stub board + git, the TTL gate, the kill
switch) and M31–M33 (the cross-check dropping a bumped coordinate while the
unbumped and no-git controls still file; the maintenance kill switch
restores the old behavior). Both parity harnesses stay green — the digest
writes land outside every compared surface.

## 22. Worker types — data-driven workflow resolution for spawns (added 2026-12-23, LOCA-214…218)

### Context

The relation between *the kind of worker being spawned* and *the workflow that
defines it* was implicit and scattered: the rotation watcher's two workflows
were compile-time constants (`workflowPromptPull` / `workflowPromptResume` in
`catalog_prompt.go`), custom watchers referenced workflows through a separate
mechanism (`PROMPT=` with an absolute path or `workflow:<name>`), and the
`maintenance` / `single` workflows were wired to no spawn path. Adding a spawn
mode or swapping a workflow meant editing Go. Story LOCA-208 made the relation
explicit — a **worker type** for each defined kind of work, owning the linked
workflows that fully define its behavior — with existing behavior preserved
100%. Plan and rationale: `docs/PLAN-worker-workflow-relation.md`.

### The model

A **worker type** is a named kind of worker session. It links one or more
catalog workflows that fully define its behavior — keyed by spawn mode where
the worker has more than one (`pull` / `resume`), a single default otherwise.
The spawn machinery asks the registry *for this spawn mode, which workflow?*
and resolves through it; the composed prompt is unchanged.

- **Catalog-shaped lookup.** Worker types follow the catalog's precedent:
  shipped seeds (`templates/workers/`, deployed to the share tree), a user
  entry overriding by identity (`~/.config/agenty/workers/`), deterministic
  resolution. Adding a kind of worker or rebinding a workflow is data, never a
  Go edit.
- **Shipped set: exactly `task-rotation`** (pinned by
  `TestSkillsSeedsWorkerTypesShippedSet`) — it links `pull → worker` and
  `resume → worker-resume`, reproducing the retired constants byte-for-byte;
  both Go parity harnesses stay green (composed prompts identical).
- **Agent-orthogonal.** A worker type defines *what behavior* a session
  follows, not *which CLI runs it*. The agent-adapter layer (`agents/`,
  selected through `agents.json`) stays the orthogonal "how to run" layer: any
  worker type runs on the selected agent. Binding workflows to adapters was
  the rejected alternative — it would imply opencode does not use `worker`.

### The remaining spawn surfaces (LOCA-215 decisions)

- **Custom watchers stay direct catalog references** (`PROMPT=`, resolved in
  `watchers.go`). The registry exists because the built-in spawn kinds could
  not express "which workflow" in data; a conf already carries its reference,
  and unifying would change behavior (a new conf surface or synthesized
  entries). Both faces share the catalog engine (`Compose`): the registry
  governs framework-defined spawn kinds, the conf governs operator-defined
  ones. Pinned by `cwPromptBytes` + `TestCWWorkflowPromptBytes`.
- **`maintenance` / `single` stay catalog-only extension points** — no worker
  types ship for them. A type with no spawn surface is metadata nothing
  resolves; when a surface is wired, its type ships with it (data, not Go).

### Faces

- **CLI** (LOCA-216): `agenty workers list` / `show <name>` — the registry's
  terminal face, mirroring the catalog CLI; a link whose workflow is not in
  the union is marked per-link and collected as a problem line, never a
  silent default.
- **Web UI** (LOCA-217, doop design first): the settings panel's Workflows
  screen carries a Worker types card, served by a read-only `GET
  /api/workers`.
- **Docs** (LOCA-218): README, `AGENTS.md` and this document describe the
  model as the current state.

### Resulting behavior

A rotation pull spawn resolves `worker` and a resume spawn `worker-resume`
through the `task-rotation` type — the same composed text as before the
refactor, now data-driven. A new kind of worker is a catalog entry plus its
workflows; no spawn surface changes code.

## 23. The safety model — ask-first / notify-after outside the workspace (added 2026-12-24, LOCA-241)

### Context

agenty runs agent sessions straight on the host — no sandbox, no container
isolation — and a session holding bash and file tools can reach the whole
machine: the user's files, config, credentials, other projects, services,
containers. Story LOCA-233 (`docs/PLAN-secure-dangerous-ops.md`) asked for
explicit framework-level instructions to **ask the operator before**
destructive operations outside the workspace and **notify them in the
enabled ways** about operations that touch outside it — while autonomous
work inside the workspace stays exactly as autonomous as it is today. This
section documents the safety model that story built, the way §18 documents
the event stream the model reuses; the plan is the problem-and-rationale
document, this section the current-state description.

### Threat model

The risk surface is the **LLM session**, not the machinery around it. The
daemon and the watchers are deterministic, gate-tested code — the parity
harnesses and `tests/smoke.sh` guard them on every commit — while a session
is a probabilistic actor with shell access on an unsandboxed host. The
control that exists today is therefore the **prompt layer**: the skill
content the framework composes into every worker session at spawn — not a
change to the watcher's decision logic, the spawn flow or the Done gate
(the safety layer is additive prompt text plus docs and pins; the
machinery is byte-identical). Two honest constraints follow from this and
shape the whole model:

- **A prompt is advisory, not enforced.** A capable model follows it; a
  broken or adversarial one might not. That is why the ask-first protocol
  routes through the board — an audit trail that outlives the session —
  and why the README carries the safety posture visibly (LOCA-240).
- **There is no sandbox yet.** Session isolation (container/VM) is the
  enforcement layer a prompt cannot be; it is future work recorded in the
  plan's §6, and the README disclaimer recommends exactly that as defense
  in depth today. Prompt-level control is the now-layer; sandboxing is
  the later one.

### The boundary

One boundary, drawn where the machinery already draws it — the git-tracked
workspace is the **autonomous zone**:

- **Inside the zone — fully autonomous, no confirmation added:** code,
  tests, docs, task branches, commits, merges, the gate suite, `.mcp/`
  artifacts and `HANDOFF.md`. The skill's own text instructs sessions to
  **never ask about in-zone work** — the per-task loop, the Done gate and
  the handoff behavior are unchanged by the safety layer.
- **Pre-authorized — the framework's own documented machinery:**
  `install.sh` writing the XDG locations, the watcher restart at the Done
  gate, and the agenty state / handoff / marker files under
  `~/.local/state/agenty` and `~/.config/agenty`.
- **Outside the zone — everything else on the machine:** the user's
  files, config, credentials, other projects, services, containers,
  packages, external state. No undo lives there; ask-first applies.

A board task that names the work is the authorization for in-scope changes
to that work; destructive operations beyond the task's scope still ask.

### The two protocols and their channels

Both protocols ride machinery that already exists — no agent-side emitter
was added, and nothing changed in the watcher:

- **Ask-first (destructive, outside the zone).** The skill names the
  destructive or irreversible catalog: deleting or overwriting user files;
  touching credentials or user config; disabling or removing services;
  `docker` prune / `rm` of images, containers or volumes; removing
  packages; force-push or history rewrite on shared branches; any
  operation that mutates external state (webhooks, remote platforms).
  Before performing one outside the workspace: an unattended session posts
  the question as a task comment and parks the task **Blocked** — the
  framework's native question channel, which already emits a
  `task.blocked` event (§18) that reaches the operator through whatever
  notification channels are enabled; an interactive session with a human
  attached asks directly and waits. Never execute first and ask after. The
  park doubles as the answer to the advisory-prompt constraint: the board,
  not the model, carries the question and the decision, and the record
  outlives the session.
- **Notify-after (sanctioned, outside the zone).** The **sanctioned
  carve-outs** need no per-operation ask: the framework's own deploy flow
  (the documented Done-gate procedure) and the pre-authorized machinery of
  the boundary above. Any other sanctioned out-of-zone operation is
  recorded in the
  significant events ride the existing event stream — `task.blocked`,
  `task.done`, `deploy.failed` (§18) — to the enabled channels. The daemon
  already emits the lifecycle events; the comment thread is the
  agent-originated channel.

### Where it lives, and why

The whole model is carried by **one skill — `safe-operations`**
(`templates/skills/safe-operations.md`, LOCA-239), attached to both worker
workflows (`worker`, `worker-resume`) — the production spawn lineage —
because skills are the framework's single source of truth for process rules
and are composed into every worker's prompt at spawn. Why not elsewhere:
not in per-project `AGENTS.md` / `CLAUDE.md` (those carry project-specific
values; the skill is framework-level and reaches every managed project at
once); not in the watcher daemon (the risk surface is the LLM session, not
deterministic gate-tested code); not forced onto the `single` /
`maintenance` workflows (both are deliberately empty extension points, and
`single` is interactive with a human present — an operator may still attach
the skill to any single session through the normal opt-in mechanism). The
README carries the operator-facing posture (LOCA-240): a virtual machine or
container is recommended for maximum safety, and even without a sandbox the
risk is minimal with a capable model plus the safety layer.

The model stands on three pieces of existing machinery, so it reads as one
system rather than a new one: the **notification event stream** (§18)
carries the ask and the notify to the operator's enabled channels;
**blocked parking** is the question channel both protocols use; and the
**dependency-hygiene autonomy boundary** (the `dependency-hygiene` skill)
is the same ask/block shape applied to one domain — auto class when the
gate suite exercises the change, it is git-revertible and involves no
license change; ask and park when the change is production-incompatible,
credential-bearing or pre-release-only. The safety model generalizes that
boundary to everything outside the workspace.

### Resulting behavior

Worker sessions compose the skill at spawn and run the per-task loop
unchanged: in-zone work stays as autonomous and as fast as before;
destructive out-of-zone work stops at a board question that reaches the
operator through the enabled channels; sanctioned out-of-zone work is
recorded in the resolution comment and rides the event stream. The
watcher, the spawn flow and the Done gate are untouched. The model is
pinned by the smoke suite: the skill and its attachment (LOCA-239), the
README disclaimer (LOCA-240), and this section (LOCA-241).

## 24. The self-audit — findings store, `agenty audit` CLI and the hint line (added 2026-12-29, LOCA-248)

### Context

Story LOCA-247 (`docs/PLAN-self-monitoring.md`) asked for a background job
that audits the framework's own setup with the framework's own agent and
model, records the findings in a structured log, shows them in the CLI and
the web UI, and attaches to every fixable finding a deterministic,
programmatically applied fix: a stored git-format patch an action button
applies — no model at apply time. This section is the first outcome's
current-state description: the store and the terminal face. The scan engine
that fills the store, the daily timer and the web UI screen land as the
story's later outcomes and read from the same store.

### The store

`~/.local/state/agenty/audit/` — the same file shape as the event stream
beside it (§18): `findings.jsonl`, one JSON object per finding, every key
always present: `id`, `scan_id`, `ts` (RFC3339 UTC), `area`
(prompts | watchers | flows | endpoints | config | engine | repo | mcp |
bootstrap), `severity` (info | warning | error), `title`, `detail`, `action`
(`{text, patch}` — the patch is a path inside the store, `patches/<id>.patch`,
empty when the finding carries no deterministic fix), `status`
(new | seen | applied | dismissed). One key is optional (LOCA-280): `task`
— the board task the finding is tracked by; only the bootstrap area fills
it (the filed setup task for the gap), and `omitempty` keeps every line
written before LOCA-280 marshalling byte-identically. Patches live as
`patches/<id>.patch`;
one scan record per pass as `scans/<scan_id>.json`, the oldest rotating out
past 30. The log is size-capped (1 MiB; `AGENTY_AUDIT_MAX_BYTES` overrides)
and at the cap becomes `findings.jsonl.1` — ONE backup generation — with a
fresh file after it, exactly like `events.log`.

Ingest is strict: a malformed finding is refused with a reason naming the
bad field and writes nothing — not even the directory. A corrupt line that
reaches the file anyway (hand edit, a crash mid-write) is never silently
dropped either: every read reports it with its line number and reason, and
a status rewrite carries the raw line forward.

### The bootstrap writer (added 2027-01-01, LOCA-280)

The bootstrap analysis (story LOCA-273, `docs/PLAN-bootstrap-autosetup.md`)
writes its findings into this store as area `bootstrap`: one finding per
project per OPEN gap, so a project's missing prerequisites surface beside
the framework's own audit findings instead of in a separate report. The
title is the prerequisite, the detail is the detection evidence plus the
filed setup task once the scan pass has one (the machine-readable id rides
the optional `task` key), and the severity is warning — error only when the
gate itself cannot run, i.e. a gate-less project. Both bootstrap faces sync
through the same writer: `agenty bootstrap <dir>` records the gaps (it files
no task), `agenty bootstrap scan` links each gap to the setup task it filed.
The writer is an upsert against deterministic finding ids
(`boot-<slug>-<prereq>`), so a re-sync of an unchanged store writes nothing
and a dismissal is never re-litigated: a dismissal means "this project
deliberately skips that prerequisite" and holds while its gap stays open;
when the gap closes the close is recorded on the finding's detail and the
finding resolves applied, and a gap that re-emerges afterwards comes back as
new — the regression is fresh information. A finding id another area already
holds is never overwritten; the gap simply goes without a finding that
round. The dashboard's baseline card reads the same state store through
`GET /api/bootstrap/status` (§27), one row per watched project.

### The CLI

```
agenty audit                 on a terminal: the interactive view below; piped: the full plain list
agenty audit apply <id>      verify the stored patch with git apply --check, then apply it; record applied
agenty audit dismiss <id>    record a finding dismissed
agenty audit --json          machine-readable output on any of the above
```

Apply is deterministic and nothing else: the stored patch runs through
`git apply` in the target tree — the framework repository, resolved from
`AGENTY_AUDIT_REPO` or the repository the command runs inside — and no model
is involved. The check comes first: a patch that fails `git apply --check`
changes nothing, records nothing, and says why. On success the finding is
recorded applied and the patch file is left in place. Listing marks every
unseen finding seen; the unseen count is what the hint line and (later) the
web UI's badge read.

### The terminal face (LOCA-258)

`agenty audit` on a terminal (stdout and stdin both) renders the store the
way a person reads it — and splits it the way a triage list should. The
**pending** half (status new | seen) is what the view shows: worst severity
first, newest first within a group, every finding numbered, detail and fix
text wrapped to the terminal (COLUMNS, else 100) so nothing overflows, the
cliui palette doing the styling (error reads red, warning amber, info dim;
colour self-gates, so a pipe stays plain). Keys: a **number** (or `f`, or
Enter) opens that issue for review — Enter then applies its stored patch
through the same deterministic `git apply --check` gate `audit apply` runs;
**h** opens the **history** (applied | dismissed, one compact line each,
newest first — history never pollutes the pending view); **q** or **Esc**
navigates back, and quits from the list. Input is line-based like the setup
wizard's; the loop ends quietly at EOF.

Piped (or `--json`), there are no keys to press, so the piped face lists
EVERY finding — pending and history, resolved ones badged `status: applied`
— grouped worst-first; `--json` stays pure. The interactive state machine
lives in `go/cmd/agenty/audit_view.go` beside the renderers, and the apply
path is one core (`auditApplyCore`) both faces call — the CLI turns its
verdict into an exit code, the view into a notice.

### The hint line

The discreet nudge: one dim line under the other status-rendering commands
(`agenty watch --status` and friends) when findings are unseen —
`3 new audit findings — agenty audit`. It appears only when the count is
above zero, never on `agenty audit` itself, and never in `--json` output.
The read is read-only: an absent store renders nothing, so the daemon's
byte-parity contract with the bash oracle (§verification) holds — the
parity fixtures' HOMEs carry no findings.

### Verification

`tests/audit.sh` (wired into `tests/smoke.sh`) proves the behavior
hermetically: throwaway HOMEs, fixture findings written straight into the
store, a throwaway git repo with a real patch for the apply paths — success,
failed `--check` (nothing changes, nothing recorded), patchless and unknown
ids refused, the malformed-line reporting and preservation, the seen
marking, `--json` shapes, the hint line's three rules, and (LOCA-258) the
piped face's contract: pending and history both present, resolved findings
badged, nothing overflowing the wrap width, no interactive keys in a pipe.
The store's internals — validation, ingest rejection, rotation, the
scan-record cap, the apply-root resolution — ride Go unit tests behind the
same suite, and so does the terminal face: the renderers' content, the
pending/history split, the wrapping, and the interactive state machine
driven through a scripted reader (number → review → Enter applies a real
patch in a throwaway repo; decline, history, patchless, unknown key, EOF) —
no pty needed.

## 25. The scan engine — evidence collectors, the one-shot agent pass and patch re-verification (added 2026-12-29, LOCA-249)

### Context

§24 shipped the first outcome of the self-monitoring story
(`docs/PLAN-self-monitoring.md`): the findings store and the terminal face.
This section is the second outcome's current-state description — the engine
that fills the store. A scan is one pass in two halves: deterministic
collectors gather evidence about the machine's agenty setup, then a one-shot
run of the framework's own agent on the framework's own resolved endpoint
turns that evidence into findings, each fixable one carrying a git-format
patch. The harness re-verifies every patch on arrival and writes one scan
record per pass. The daily timer (outcome 3) and the web UI screen (outcome
4) build on this engine; nothing here schedules or displays.

### The collectors

`audit_collect.go` — eight failure-isolated blocks, run in plan order:
script syntax (the repo's bash inventory under `bash -n`), flow schema
(every `*.json` under both flow scopes through the loader), config parsing
(the seeded `.conf` files' `KEY=VALUE` shape and the MCP allowlist's JSON
validity), the endpoint registry (the one `endpointsResolve` call, with its
outcome and skipped candidates), prompt surfaces (the brief templates' size
bounds and the deployed catalog's presence), secrets hygiene (the credential
shape scan over tracked files), the state directory (its files' presence),
and the repository's git state (branch, working tree, VERSION against the
changelog's top entry). Each collector returns one evidence block
(`name`, `ok`, `note`, `items`); a collector that fails — or panics — yields
its block with the reason and never aborts the pass. The registry is a
parameter, so tests inject stubs.

### The one-shot agent run

The launch path is reused, not reinvented: the scan spawns the framework's
own wrapper (`AGENTY_BIN`, falling back to the installed `agenty`) with
`--in-session`, the headless `-p` mode and the brief as the prompt — the
same shape the watcher's headless spawns use. The wrapper owns agent
resolution, endpoint resolution, the env-roles exports and the exec; the
scan resolves both itself only to name them in the record and to fail
honestly before spawning, with the same calls the wrapper makes, so the
record can never disagree with the run. The child runs with `LC_WORKER=1`
and `AGENTY_MCP=off` (the audit agent needs no MCP servers, and off keeps
the wrapper from writing any config beside the scan's own store).

The brief is `templates/audit/scan-prompt.md`, deployed with the code and
resolved env-first (`AGENTY_AUDIT_SCAN_PROMPT`) then exe-relative: it hands
the agent the collected evidence as JSON, a scratch copy of the apply root
to work in, and the output contract — exactly one JSON array of findings,
each with a patch as full diff text (never a path) that the agent must
self-verify with `git apply --check` inside the scratch copy before returning.
The scratch copy (`cp -a` of the apply root under the store's `scratch/`) is
removed when the pass ends; stale dirs from killed passes are cleaned at the
start of the next. A timeout bound (`AGENTY_AUDIT_SCAN_TIMEOUT`, default
900 s) keeps a wedged run from hanging the pass.

### Ingest — the harness has the last word

The agent's output is parsed leniently (fences stripped, the outermost array
extracted) but never trusted: every patch is re-verified with the same
`git apply --check` the apply button runs (§24), against the apply root —
the scratch copy's check is the agent's, the ingest's is the harness's, and
both are the same check. A patch that fails is dropped and the finding is
kept WITHOUT the patch action, with the reason appended to the action text
and logged in the record; the dropped patch file is removed, so a drop
never leaves an orphan. Store refusals (a finding the schema rejects) are
logged the same way. A missing apply root drops every patch with its reason
but still runs the evidence half.

### The scan record

One record per pass, `scans/<scan_id>.json` (the store's 30-record cap
rotates oldest first): when and how long, the resolved model and endpoint
(id, URL, source — registry | override | harness), the agent (id, binary)
and the launch binary, the scratch path, the collector blocks verbatim (a
failed collector is visible here), the agent run's outcome (ran, ok, reason,
exit code, output size, stderr tail), the counts (blocks, returned, stored,
patches kept/dropped, rejected) and every drop and rejection with its
reason. Exit discipline: 0 when the agent half ran and its output parsed —
zero findings is a clean bill, not a failure; 1 when the pass could not
complete it (no launch path, no agent, no endpoint, no brief, a failed run,
unparseable output), each with the reason recorded.

### Verification

`tests/audit.sh`'s scan section (wired into `tests/smoke.sh`) proves the
behavior hermetically end to end: a stub engine answers the vllm probe, a
stub agent binary records what the wrapper actually launched it with and
returns fixture findings — one with a patch that applies, one with a patch
that cannot. The suite pins: the good patch stored and referenced, the bad
one dropped with no orphan file and the reason logged, the resolved
endpoint and model pin reaching the agent through the adapter's env roles
(nothing hardcoded), the brief rendered with its placeholders substituted,
the agent running inside the scratch copy and the copy removed after, the
broken collector's failure visible in the record without aborting the pass,
the apply target untouched (ingest only verifies), the throwaway HOME
holding nothing but the scan's own store, an empty findings array a clean
bill (exit 0), and unparseable output failing the pass honestly (exit 1,
the record says why). The engine's pure functions — the parser, id
generation, the timeout knob, the collector isolation, the record shape —
ride Go unit tests behind the same suite.

## 26. The audit scheduler — timer pass, idle gate, retry window, pass lock (added 2026-12-29, LOCA-250)

### Context

§25 shipped the scan engine — the pass itself. This section is the third
outcome of the self-monitoring story (`docs/PLAN-self-monitoring.md` §2.4):
the schedule that runs the pass on its own. `agenty-audit.timer` fires
`agenty audit scan --timer` (daily at 04:00 by default) and everything
around the pass lives in `go/cmd/agenty/audit_sched.go`: the conf, the busy
gate, the bounded retry window, the pass lock, the scheduler state and the
read-only status face. The design mirrors the dependency-maintenance
watcher end to end — same knobs renamed `AUDIT_*`, same three-condition idle
gate, same skip semantics — because the audit pass is agent-heavy and must
never compete with product work for the box.

### The conf — `~/.config/agenty/audit.conf`

Seeded once by `install.sh` from `config/audit.template.conf` and NEVER
overwritten — edit the live file in place. `AUDIT_ON_CALENDAR` (default
`*-*-* 04:00:00`) is a systemd OnCalendar expression rendered into the
installed timer's single `OnCalendar=` line by install.sh (the maintenance
timer's LOCA-81 pattern: no key, or an empty value, keeps the shipped
default). `AUDIT_IDLE_SAMPLES` (10), `AUDIT_RETRY_MIN` (30) and
`AUDIT_RETRY_WINDOW_MIN` (480; 0 = skip immediately) bound the gate and its
retry loop. The Go parser reads `KEY=value` / `KEY="value"` lines with
inline comments the way bash sources them (a quoted value keeps everything
up to its closing quote; an unquoted one loses everything after ` #`), so
both faces read the conf identically. `AGENTY_AUDIT_CONF` overrides the
path (tests, dev layouts).

### The busy-deferral idle gate — a Go mirror of `box_idle`

`auditBoxIdle` asks the same three conditions in the same order, with the
same fail-safe cardinal rule (unknown ≠ idle) and the same honest skips:

1. the rotation watcher's sustained-idle signal (`watch/global.json`
   `idle_run` ≥ `AUDIT_IDLE_SAMPLES`) — only when the resolved engine has a
   metrics surface (a metrics-less flavor can never accumulate the signal;
   LOCA-85);
2. no project state file with a FUTURE `backoff_until` that is not a tagged
   waiting state — `noop`/`board-empty` pass (LOCA-116); an untagged or
   unknown-kind future backoff closes the gate, fail-safe;
3. a live engine probe (one GET of the resolved contract's metrics path,
   never a hardcoded vLLM read — LOCA-74): an unreachable engine reads as
   BUSY (the gate exists to protect product work), a load above zero reads
   as BUSY, and a flavor that DECLARES no metrics surface is an honest
   skip, never a fail-safe busy.

The harness instance (LOCA-115) has no engine at all: the engine evidence
abstains and the gate rests on condition 2 alone. The engine contract is
resolved once per check through `resolveEngineProbe` — never re-derived
mid-pass (the LOCA-83 precedent).

### The bounded retry window and the skip

`auditWaitForIdle` retries inside the window (`AUDIT_RETRY_MIN` between
attempts; `AUDIT_RETRY_MIN=0` rides a 100 ms floor, never a hot spin) and
gives up honestly at the deadline: a skipped cycle EXITS 0 — the
maintenance watcher's skip semantics, because the next fire retries either
way. Each deferral is recorded (scheduler state `deferred` + a journal line
naming the retry time); the window exhaustion names the gate's last reason
(`skipped`). A skipped cycle leaves NO scan record — a scan record is one
RUN's record; the deferral lives in the state and the journal.

### The pass lock

`audit/.pass.lock` serialises every pass (the LOCA-141 discipline). WHERE
THE SURFACE DIFFERS, SO DOES THE SEMANTICS: the maintenance watcher BLOCKS
on its lock (a second pass waits); the audit's MANUAL pass REFUSES instead —
a terminal that hangs for the length of a pass is not honest, and the
refusal names what holds the lock (`agenty audit: another audit pass holds
the pass lock …`). The TIMER pass folds lock contention into its retry loop
(a held lock is a not-ready reason like any other; the window bounds it).
The lock is a kernel `flock` on the store file: a killed pass never wedges
the store. The seam that makes this possible: `auditRunPass` (the former
scan body, no exits) is shared by both faces — the manual CLI path wraps it
with its own refuse-if-held lock, the timer path with the gate + wait loop.

### The scheduler state and `agenty audit --status`

`audit/scheduler.json` records the last pass as data — kind
(`timer|manual`), outcome (`ran|deferred|skipped|failed`), when, why and
the scan id when a pass ran. `agenty audit --status` renders it (and
`--json` marshals the same struct): the cadence and its source (installed
timer > audit.conf > shipped default), the timer's installed/enabled state,
a drift note when the installed unit and the live conf disagree (the fix is
`./install.sh`), the idle-gate knobs, the next fire (a pointer to
`systemctl --user list-timers` — the exact timestamp lives in systemd) and
the last pass. The face is read-only and SUBPROCESS-FREE: every line comes
from files under HOME, so it renders identically inside a throwaway HOME —
the test suite's contract — and on the live machine.

### Install and deploy

`install.sh` seeds the conf, installs `agenty-audit.{service,timer}` into
`~/.config/systemd/user/` (rendering the timer's cadence from the live
conf), daemon-reloads once and enables the TIMER only (the service has no
`[Install]` — enabling it standalone would fire an audit pass at every
boot). Both units ship ONLY in Go mode: a bash-fallback deploy has no
audit engine, and a timer firing `agenty audit scan --timer` against the
wrapper would fail on every fire — the installer says so and skips them.
The service carries the house-rule bounds (Type=oneshot, `%h`-portable
ExecStart, Nice=19, CPUWeight=10, TimeoutStartSec=infinity — the retry loop
can hold the pass for hours — MemoryHigh=4G/MemoryMax=8G so a long pass
cannot starve agent sessions). `uninstall.sh` disables, backs up and removes
both units like the rest.

### Verification

`tests/audit.sh`'s scheduler section (wired into `tests/smoke.sh`) proves
the behavior hermetically end to end against the stub engine — which now
also answers `/metrics` from a load file the scenarios flip live: an idle
box runs the timer pass (state `timer/ran`, scan record written); a busy
box with a zero window skips honestly (exit 0, the reason names the load,
NO scan record); an untagged future `backoff_until` closes the gate while a
`noop`-tagged one does not (LOCA-116); a busy box defers (state + journal)
and the flip inside the window runs the pass; a held lock makes the manual
scan refuse (exit 1, names the lock) and the timer fold it into a skip that
a release lets through; `--status` renders the fresh-HOME face (MISSING
conf, shipped default, no timer, no pass — both faces), the post-run face
(the ran pass with its scan id) and the installed-timer cadence with its
drift note. The scheduler's pure logic — conf parse and defaults, the wait
loop's defer/give-up arithmetic against a fake clock, the state round trip,
the three gate conditions, the engine read, the lock — rides Go unit tests
behind the same suite; `tests/smoke.sh` pins the conf seed, the shipped
default cadence, the unit shapes, the render-from-conf, its idempotence and
the never-overwrite contract.

## 27. The audit face — the web UI Audit screen and the panel API (added 2026-12-29, LOCA-251)

### Context

§24–26 shipped the self-audit's substance: the store, the CLI, the scan
engine and the schedule. What an operator actually sits in front of is a
screen. This section is the story's fourth outcome
(`docs/PLAN-self-monitoring.md` §4.4): the Audit screen on both UI faces and
the routes it reads and writes. The design reference is doop canvas
`MgQy45lKWS` frames 57–59; the implementation follows them.

The rule the whole section is built on: **the screen is a face, not a second
implementation.** Every route lands on handlers in
`go/cmd/agenty/panel_audit.go` that read and write the same store the CLI
writes (`~/.local/state/agenty/audit/`), and both faces mount those same
handlers — so a click in the browser and a command in a terminal are the same
operation, and neither can drift from the other.

### The routes

| Route | Guard | Does |
|---|---|---|
| `GET /api/audit/findings` | auth | the store: findings worst-first, the unseen count, the per-severity counts, the malformed lines skipped, when the last pass ran. `?mark=seen` marks everything new as seen (the CLI's list behaviour — the badge clears on the next read); `?full=1` inlines each patch's text, read at answer time so a patch that moved reads as empty rather than as a stale copy |
| `POST /api/audit/scan` | auth + json | start one pass now — 202, or 409 while one is already running |
| `GET /api/audit/scan` | auth | the polled answer: running, the exit code, what the pass concluded, its output tail |
| `POST /api/audit/apply` | auth + json | `{id}` — check then apply the stored patch; 400 without an id, 404 for an unknown one, 409 when it carries no patch, the patch file is gone, or it no longer applies |
| `POST /api/audit/dismiss` | auth + json | `{id}` — record the dismissal |
| `GET /api/config/audit` | auth | the four knobs plus the scheduler's live status |
| `PUT /api/config/audit` | auth + json | write the submitted knobs through the line-preserving writer |

The ui face keeps a route table of its own (`ui.go`) rather than inheriting
the panel's, so the audit routes are registered there explicitly — the same
handlers, the same guards, under the UI's own sign-in. Missing that mount is
what the suite caught: the routes answered `no such endpoint` on one face
while working on the other.

### The order and the counts

`auditOrder` sorts severity (error → warning → info), then newest first, then
id — the same order the CLI's list prints, so the screen and the terminal
agree row for row. The counts the screen shows are computed per read, not
cached: `unseen` is the badge, the severity counts are the stats strip.

### Apply — the stored bytes, no model

Apply is deterministic by construction: `git apply --check` first, then
`git apply`, against the root `auditApplyRoot()` resolves — `AGENTY_AUDIT_REPO`
when set, else the repository the process runs in. No model, no re-derivation:
the patch is the file the pass stored and re-verified at ingest. A patch that
fails the check changes nothing and the finding stays open, reported as
*stale* — the honest answer when the tree moved under the finding. The patch
file is kept either way; only the finding's status changes.

### The scan button — a pass in the background, polled

A pass is agent-heavy and minutes long, so the POST starts it and returns;
the screen polls `GET /api/audit/scan` until it finishes. The subprocess is
this binary's own `audit scan` — the same code path the timer takes — and the
answer is read back from the store (`scheduler.json`, `scans/<id>.json`)
rather than parsed out of the subprocess's output, so what the screen reports
is what the pass concluded, however it was started. The job state is
in-process and deliberately not the store: a panel restart loses it, and the
honest answer then is "not running".

### The schedule card — the conf face

The card round-trips `~/.config/agenty/audit.conf` through the panel's
line-preserving writer: only the submitted keys change, comments and unknown
keys survive, a save that changes nothing writes nothing, and the replaced
file is backed up. The four knobs are the scheduler's own (§26) — cadence,
idle samples, retry minutes, retry window — and the card shows the scheduler's
live status beside them, so the operator edits the file the timer reads and
sees what the timer will do with it. A first save seeds the template first,
never writing a bare file of just the submitted keys.

### Verification

`tests/panel.sh`'s audit section proves the face end to end hermetically: the
401/415 gates over all seven routes, the list's order and counts against a
fixture store (including a malformed line, reported and skipped), `?full=1`'s
patch text, apply against a throwaway git repo on a dedicated panel instance
(`AGENTY_AUDIT_REPO`) — applied, stale with the file unchanged, the 400/404/409
shapes — dismiss, `?mark=seen`, the scan route's gate and polled shape, the
config GET's four knobs and live status, the PUT's line preservation
(comment, unknown key, untouched keys), its no-op re-save, an unknown knob's
400, the cross-face agreement with `agenty audit --status --json`, and the
seed's mode and its never-overwrite contract. `tests/ui.sh` pins the screen
itself: the nav order, the badge, the shell's renderers, and the routes' gate
on the ui face. `panel_audit_test.go` pins the two things a refactor would
silently break — the embedded template against the tracked
`config/audit.template.conf` byte for byte, and the conf round trip through
the writer into the scheduler's own reader.
