#!/usr/bin/env bash
#
# agenty watch — per-project session watcher (part of the agenty
# framework). Design: ~/.local/share/agenty/DESIGN.md
#
# One independent state machine per project (state: ~/.local/state/agenty/watch/):
#
#   Monitor A (handoff rotation): a RUNNING session that left a fresh, stable
#     HANDOFF.md (written during this session's life, not yet consumed) is
#     stopped — graceful C-c, grace period, then tmux kill-session — and
#     restarted through `agenty` with the static continue-prompt.
#
#   Monitor A2 (done rotation): a RUNNING session that left a fresh, stable
#     .agenty-done marker (queue exhausted, declared by the session
#     during its life, not yet consumed) is stopped the same way and
#     restarted with the static PULL prompt (nothing to continue — the board
#     must be re-checked). Done rotations are rate-limited by
#     WATCH_DONE_COOLDOWN so an empty queue cannot churn a rotate loop.
#     The marker is deleted when consumed.
#
#   Monitor B (idle spawner): a project with no live agent session gets a new
#     `agenty` session when a handoff is left behind (CONTINUE prompt) or,
#     with none present, when the vLLM model is sustained-idle (PULL prompt:
#     check the project's Paca board — ACTIVE SPRINTS FIRST (newest sprint
#     whose status is active; only when no active sprint holds work, the
#     newest sprint whose status is not completed — a newer planned
#     maintenance sprint must never shadow active-sprint work; the product
#     backlog is the preparation area and is never pulled) — resume an
#     abandoned In-Progress task or take the next Todo task from that sprint,
#     or stop). Both prompts
#     work on the CURRENT branch (git context) — commit/
#     push directly to it, never create or switch branches — and scope the
#     paca REST-API ban to board operations (the AGENTS.md/CLAUDE.md attachment upload
#     flow is the sanctioned exception).
#
#   Monitor C (interrupted-session auto-recovery, 2026-11-27): a watcher-owned
#     session that died mid-turn (tool-call failure, API error, abort) and sits
#     idle at an empty input box with no marker left behind is RECOVERED
#     automatically after WATCH_INTERRUPT_MIN minutes: the watcher writes a
#     recovery HANDOFF.md reconstructed from the conversation log, the pane
#     task list and git state (so the replacement does not start blank),
#     kills the dead session, and the next pass spawns a fresh session with
#     the CONTINUE prompt once a free KV slot exists. Related:
#     adopt_orphan_sessions() restores a lost
#     .agenty-session marker when the repo dir was deleted/recreated,
#     so such a session is visible to discovery at all.
#
# CLI (invoked as `agenty watch …`):
#   (no args)        run the daemon (foreground; the systemd unit runs it)
#   --once           single pass, then exit
#   --status         print per-project state (decisions simulated, no actions,
#                    no state writes, no log spam)
#   --dry-run        decide and log only, act on nothing (WATCH_DRY_RUN=1)
#   --project <P>    restrict the pass to one project root
#   --pause <P>      write <P>/.agenty-watch-pause (watcher skips it)
#   --resume <P>     remove the pause file
#   <folder>…       register folder(s) for watching (opt-in, LOCA-27):
#                   appends to WATCH_SCAN_DIRS in the conf, idempotent;
#                   a folder is managed ONLY once registered here
#
# Config: ~/.config/agenty/watch.conf (WATCH_* vars). Env overrides the
# built-in defaults and the conf (e.g. the unit forces WATCH_DRY_RUN=1).
# Prompts: ~/.config/agenty/prompt-{continue,pull}.md (built-in fallback).
# State:   ~/.local/state/agenty/watch/<sha8(project)>.json + global.json
# Log:     ~/.local/state/agenty/watch.log   Lock: watch.lock (flock)

set -u

# The daemon runs under a systemd user service (minimal env): make sure the
# framework bin dir resolves for the daemon itself AND keep the wrapper's
# inner-pane PATH export authoritative for spawned sessions.
export PATH="$HOME/.local/bin:${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"
# npx-based MCP servers (paca, playwright) need node; it is nvm-managed and
# only on the PATH of interactive shells, so resolve the newest nvm node dir.
_nvm_node_dir="$HOME/.nvm/versions/node/$(ls "$HOME/.nvm/versions/node" 2>/dev/null | sort -V | tail -n 1)/bin"
[[ -d "$_nvm_node_dir" ]] && export PATH="$_nvm_node_dir:$PATH"
AGENTY_BIN="${AGENTY_BIN:-$HOME/.local/bin/agenty}"

LC_STATE="$HOME/.local/state/agenty"
LC_CONF="${AGENTY_CONFIG:-$HOME/.config/agenty/watch.conf}"
PROMPT_DIR="${AGENTY_CONFIG_DIR:-$HOME/.config/agenty}"
WATCH_STATE_DIR="$LC_STATE/watch"
LOG_FILE="$LC_STATE/watch.log"
# Lock file. Generation 2 (2026-09-04, VODO-130 review): the gen-1 lock
# (watch.lock) was held forever by an ORPHANED tmux server that inherited the
# lock fd from an older daemon generation (do_spawn's child kept fd 9 open;
# flock survives the daemon's death and every restart failed with "another
# watcher is already running" — systemd crash loop, restart counter 1016).
# The orphan could not be ptraced (YAMA ptrace_scope=1, no root), so gen-1 is
# abandoned here: the daemon locks gen-2, which no live process holds. The
# PERMANENT fix is the `9>&-` in do_spawn (spawned children no longer inherit
# the lock fd). If a future incident pins a new generation again, bump the
# suffix once more and record it here.
LOCK_FILE="$LC_STATE/watch.lock.gen2"
VLLM_URL="${AGENTY_VLLM_URL:-http://localhost:8000}"

# ------------------------------------------------------- defaults
# precedence: conf file (sourced last) > environment > built-in values.
# NOTE: WATCH_DRY_RUN must be left unset in the conf file so that the
# systemd unit's Environment=WATCH_DRY_RUN=1 (dry-run phase) can take effect.
WATCH_POLL="${WATCH_POLL:-20}"
WATCH_ROTATE_COOLDOWN="${WATCH_ROTATE_COOLDOWN:-60}"
WATCH_ROTATE_GRACE="${WATCH_ROTATE_GRACE:-180}"
WATCH_SPAWN_COOLDOWN="${WATCH_SPAWN_COOLDOWN:-300}"
WATCH_SPAWN_BACKOFF_MAX="${WATCH_SPAWN_BACKOFF_MAX:-1800}"
WATCH_IDLE_SAMPLES="${WATCH_IDLE_SAMPLES:-10}"
WATCH_SCAN_DIRS="${WATCH_SCAN_DIRS:-$HOME/work}"
WATCH_HANDOFF_NAME="${WATCH_HANDOFF_NAME:-HANDOFF.md}"
WATCH_NEW_SESSION_MODE="${WATCH_NEW_SESSION_MODE:-}"   # "" = interactive REPL, "-p" = headless
WATCH_ALLOW_ATTACHED_ROTATION="${WATCH_ALLOW_ATTACHED_ROTATION:-0}"
WATCH_DRY_RUN="${WATCH_DRY_RUN:-0}"
WATCH_DONE_COOLDOWN="${WATCH_DONE_COOLDOWN:-1800}"   # min seconds between done-marker rotations of one project (churn guard)
WATCH_STUCK_MIN="${WATCH_STUCK_MIN:-10}"             # a RUNNING session whose conversation has NO submitted prompt for this many minutes is reclaimed (the first prompt was typed into the input box but never submitted)
WATCH_STALL_MIN="${WATCH_STALL_MIN:-120}"            # a RUNNING session with no markers and no conversation activity since its spawn baseline for this many minutes is reclaimed (e.g. finished work under an unrecognized marker name, or lingered at the prompt instead of /exit)
WATCH_FAST_DONE_MIN="${WATCH_FAST_DONE_MIN:-3}"       # a .agenty-done written sooner than this after the session was spawned is a SUSPECT "queue exhausted" verdict (a real board read takes longer) — logged and counted, deliberately never used to change rotation or throttling
# --- Monitor C — interrupted-session auto-recovery (2026-11-27) -------------
# A watcher-owned session can die MID-TURN (a failed tool call, an API error,
# the model aborting) and sit back at an EMPTY input box with no handoff/done
# marker — "interrupted, awaiting manual intervention". The stuck/stall guards
# never see it: it DID work, so its conversation dir is fresh against the spawn
# baseline. Without Monitor C it would hold its project forever. Detection
# (all must hold): pane_idle (empty input box, no live status line — a working
# or compacting session never matches) AND conv_quiet (no conversation entry
# for WATCH_INTERRUPT_MIN minutes) AND no in-flight descendant work
# (pane_work_in_flight — a background build/test shows up as R/D processes
# under the pane even while the REPL looks idle) AND did-work (conversation
# changed since the spawn baseline — a session that never worked is the stuck
# guard's) AND no pending handoff/done/mcp marker trigger (a marker means the
# session declared its next step — rotation is the correct recovery). Once
# detected the watcher RECOVERS automatically: it writes a recovery HANDOFF.md
# (reconstructed from the conversation log tail, the pane task list and git
# state, so the replacement session does not start blank), kills the dead
# session, and the next pass spawns a fresh session with the CONTINUE prompt
# when a free KV slot exists. 0 disables detection.
WATCH_INTERRUPT_MIN="${WATCH_INTERRUPT_MIN:-10}"
# --- paca REST board pre-check (PULL-spawn gate, 2026-10-28) ----------------
# Before spending a whole LLM session on "check the board and stop", ask the
# Paca REST API directly whether the active sprint has any Todo/In-Progress
# non-Epic task at all. Confirmed-empty → skip the PULL spawn entirely (each
# skipped check saves a tmux+claude start, 3 MCP warm-ups and a multi-KB
# prefill; zasmeni's 58 no-op spawns were all skippable this way). Any
# inability to query → UNKNOWN → old behavior (spawn unverified) — an API
# error must never read as an empty board. See board_work() for semantics.
WATCH_BOARD_REST="${WATCH_BOARD_REST:-1}"
WATCH_BOARD_EMPTY_COOLDOWN="${WATCH_BOARD_EMPTY_COOLDOWN:-900}"  # recheck interval after an "empty" verdict (rides on the per-project spawn backoff)
WATCH_BOARD_API="${WATCH_BOARD_API:-}"                 # default: PACA_API_URL from mcp-keep.json
WATCH_BOARD_MCP_CFG="${WATCH_BOARD_MCP_CFG:-$HOME/.config/agenty/mcp-keep.json}"
WATCH_BOARD_MAP="${WATCH_BOARD_MAP:-$HOME/.config/agenty/paca-projects.json}"
# --- autopark churn guard (2026-12-08) ----------------------------------------
# Repeated deferral rotations on the same task: a worker gated on an external
# condition (a quiet window, an upstream merge) rewrites HANDOFF.md to defer,
# and each rewrite reads as a fresh handoff → the watcher kills and respawns
# every cooldown, burning full model startups with zero repo progress (the
# agenty 2026-12-08 incident: 35 deferral sessions in 5.5 h while the gate was
# hours away, with the Todo lane starved behind the frozen In Progress task).
# The guard counts consecutive handoff rotations that produced NO repo
# progress — git HEAD + working-tree fingerprint, session artifacts
# (HANDOFF.md, .agenty-* markers) filtered out — and at WATCH_AUTOPARK_STREAK
# parks the project's single In Progress task to the Blocked lane with one
# audit comment (the loop ends, the board tells the truth). A parked task is
# never orphaned: WATCH_AUTOPARK_RETRY seconds later the valve returns it to
# Todo (the interval doubles per park of the same task, capped at
# WATCH_AUTOPARK_RETRY_MAX), so a false positive — design work that leaves no
# repo trace, say — self-heals. This is a deliberate, operator-approved
# deviation from "the watcher never does board work itself" (watchers/README):
# it only parks/unparks the task the rotating session holds; selection,
# comments and completion stay worker work. The guard fails open everywhere:
# no git repo, no baseline, unmapped project, API down or an ambiguous board
# (zero or several In Progress tasks) → count stays at 0 / park skipped.
WATCH_AUTOPARK_STREAK="${WATCH_AUTOPARK_STREAK:-3}"    # consecutive no-progress handoff rotations before the auto-park; 0 disables the guard
WATCH_AUTOPARK_RETRY="${WATCH_AUTOPARK_RETRY:-7200}"   # seconds after the park before the task returns to Todo (valve); 0 disables the valve — parked stays parked until a human acts
WATCH_AUTOPARK_RETRY_MAX="${WATCH_AUTOPARK_RETRY_MAX:-86400}"  # cap of the doubling retry interval
# --- per-project priority (2026-09-30) --------------------------------------
# WATCH_PRIORITY: whitespace-separated "name=score" pairs (name = project dir
# basename). Higher score = higher priority. Unlisted projects get
# WATCH_PRIORITY_DEFAULT. The pass processes projects in descending priority,
# so the top project gets the one-per-pass spawn and the free slot first.
#
# Spawn gate: a project may spawn only when there is a FREE KV slot, i.e. the
# engine's live full-context requests (VLLM_BUSY = num_requests_running +
# num_requests_waiting) are below SESS_CAP (vLLM's kv_cache_max_concurrency
# floor — the OOM bound). busy counts REQUESTS, not sessions, so a parked idle
# REPL (human away, a lingering claude) holds 0 and does not block a spawn —
# this both fixes the old box-wide session-COUNT guard (which let a parked
# session block every spawn forever under cap=1) AND lets the box actually use
# its full concurrency: with SESS_CAP=2 a second project starts into the free
# slot immediately, instead of waiting for the whole machine to be
# sustained-idle (which a busy top session never allows — the old
# WATCH_IDLE_SAMPLES/WATCH_TOP_IDLE_SAMPLES gate starved the lower-priority
# project, e.g. value-screener after a restart). Priority ordering above still
# hands the top project the free slot first (one-per-pass).
#
# WATCH_PREEMPT=1: the top-priority project, when it has REAL work (a
# HANDOFF.md left behind) and the box is FULL (no free KV slot, FREE_SLOT==0),
# may gently reclaim (C-c → WATCH_ROTATE_GRACE → kill) a RUNNING lower-priority
# WATCHER-OWNED session to free a slot. When there IS headroom it just spawns
# into the free slot (no kill). Manual/external/attached sessions are NEVER
# touched — the watcher waits for the manual session to finish computing.
# (WATCH_IDLE_SAMPLES / WATCH_TOP_IDLE_SAMPLES are no longer used to gate
# spawns — kept only for backward compatibility / manual reference.)
WATCH_PRIORITY="${WATCH_PRIORITY:-}"
WATCH_PRIORITY_DEFAULT="${WATCH_PRIORITY_DEFAULT:-5}"
WATCH_TOP_IDLE_SAMPLES="${WATCH_TOP_IDLE_SAMPLES:-3}"
WATCH_PREEMPT="${WATCH_PREEMPT:-1}"
# --- resource guards (protect the box from OOM under spawn churn) -------------
# WATCH_MAX_SESSIONS is the ceiling on concurrent live claude sessions. "auto"
# (default) makes the ceiling vLLM's KV-cache max concurrency — the number of
# FULL-context (max_model_len) requests the KV cache can actually hold before it
# is exhausted (the real OOM bound, exposed live on /metrics as the
# kv_cache_max_concurrency label of the vllm:cache_config_info gauge). This is
# deliberately MORE conservative than --max-num-seqs, which is just a hard cap
# the operator sets and can sit well above what the memory can serve. The
# effective cap is also never allowed to exceed --max-num-seqs (a genuine engine
# limit). A positive integer is a hard ceiling that can only LOWER the
# vLLM-derived number (never raise it above what the model can actually serve,
# so the box is never overwhelmed).
WATCH_MAX_SESSIONS="${WATCH_MAX_SESSIONS:-auto}"
WATCH_MAX_SESSIONS_FALLBACK="${WATCH_MAX_SESSIONS_FALLBACK:-3}"  # ceiling used only if neither vLLM metric can be read
WATCH_MIN_FREE_MEM_KB="${WATCH_MIN_FREE_MEM_KB:-8000000}"  # don't spawn if system MemAvailable < this (KB); ~7.6GiB default

[[ -f "$LC_CONF" ]] && source "$LC_CONF"

# ------------------------------------------------------- built-in prompt fallbacks
# LOCA-156: both blobs are re-cut into blank-line-separated paragraphs at the
# skill-span boundaries, so the catalog seeds can attach the category skills
# byte-identically (PLAN-skills-catalog.md §3.2). The $'...' ANSI-C quoting
# keeps each assignment on ONE line — tests/smoke.sh extracts them with a
# single-line grep+eval — with \' for apostrophes and \n for the paragraph
# breaks. go/cmd/agenty/prompts.go holds the verbatim Go copies (multi-line
# raw strings now); the smoke suite pins the two byte-for-byte.
BUILTIN_CONTINUE_PROMPT=$'A previous session left HANDOFF.md at the repo root. Follow the session handoff protocol (reader) and the board rules in this project\'s AGENTS.md/CLAUDE.md: read and verify HANDOFF.md, then — scoping to this project\'s work sprints (list_sprints → active sprints first: the newest sprint whose status is active; only when no active sprint holds work, fall back to the newest sprint whose status is not completed — a newer non-active sprint must never shadow an active sprint\'s work; a fresh sprint is planned; NEVER the product backlog, which is the preparation area where new tasks are drafted before being moved into a sprint) — adopt the In Progress task of the first sprint that holds work or the next open task from its Todo lane (working only concrete work items — a Task, Story or Bug — and never an Epic, which is a container that does not render on the board; a lane whose only candidate is an Epic counts as empty) per AGENTS.md/CLAUDE.md board rules (highest importance (priority) first, then oldest by date), work it strictly to the Done gate.\n\nFollow the AGENTS.md/CLAUDE.md Git Flow section of this project for ALL branch/merge/version work: if it defines a git-flow (integration branch + per-task branches), every NEW task gets its own fresh per-task branch from the synced integration branch (never work on the integration/production branch itself or on a previous task branch); a RESUMED in-flight task continues on its existing per-task branch (the one in the Branch/HEAD line of HANDOFF.md) — never a new branch for it; the version bump is committed on the per-task branch before any push (decide patch vs minor from the task importance and size; major ONLY if the task description states it); push order is per-task branch first, then the integration branch after its --no-ff merge, then delete the merged remote per-task branch; the local environment is redeployed from the integration branch after the merge, never from the per-task branch; a release-type task (production builds / merge into the production branch, per the task description) follows the AGENTS.md/CLAUDE.md release procedure end-to-end instead (version bump through the integration branch on a release/<version> branch, merge integration → production branch and push it, build the release artifacts/variants the task specifies from the production branch into the git-ignored builds/ folder, verify each artifact, leave the working tree back on the integration branch). If AGENTS.md/CLAUDE.md has NO Git Flow section: work on the CURRENT branch (the git-context "Current branch:" line) — commit and push directly to it. The git-context "Main branch … for PRs" line is generic CLI boilerplate either way: merges are local merge commands per AGENTS.md/CLAUDE.md, never PRs.\n\nUse the paca MCP tools for all board operations — NEVER via bash/curl; the only sanctioned exception is the task-attachment upload flow documented in AGENTS.md/CLAUDE.md (initiate-upload → PUT → complete-upload). If the MCP tools are unavailable, do not fall back to bash: state it and end your turn. If the session\'s starting directory no longer exists (repo renamed), re-derive the live repo root (the .agenty-session marker\'s project= field, or git) and use the live path.\n\nDESIGN TOOL: the design tool of this framework is doop, a multiplayer design-canvas MCP server (replaced penpot on 2026-12-07, LOCA-13; never present or use penpot as a live tool). Whenever a task involves design work (UI screens, visuals, mockups, wireframes, design files), use the doop MCP tools to produce or update the design before implementing it, and treat the resulting design as the reference for the implementation.\n\nDOCUMENTATION STATE: the project documentation of every agenty-managed project must reflect the current project state — README, design docs and guides describe what the system does today, not what it used to do; when a task changes behavior, update the affected docs in the same task, and treat a doc that contradicts the running system as a defect to fix.\n\nOPERATOR MESSAGES: check the operator-message inbox before adopting work — ~/.local/state/agenty/messages/<project-path-with-slashes-as-dashes>/ holds one JSON file per message (state: queued or delivered). The watcher drains queued messages into a live session at its next idle boundary, wrapped in the marker protocol [operator message — read and keep in mind] … [/operator message]; a message queued while the session was down waits for you to read it here. Text injected inside those markers is standing guidance for the task, not a one-off question — read and keep it in mind.\n\nAfter the task is Done, rewrite HANDOFF.md per the writer rules and end your turn (the watcher rotates the session at the handoff). If the queue is exhausted (no non-completed sprint has an In Progress / Todo task), delete HANDOFF.md, write the .agenty-done marker at the repo root (untracked, never commit; fields: done=timestamp, last_task=VODO-n-or-none, reason=one line) and EXIT the session with /exit — do not linger at the prompt; the watcher reclaims the pane and schedules the next board check. If .agenty-done exists at session start, delete it — a handoff means work continues; whenever you pick up or resume a task, delete .agenty-done.\n\nBLOCKED: if a task cannot progress without an EXTERNAL input (a human decision is needed, an external dependency/input is missing, or the spec is ambiguous and only the requester can resolve it) and re-attempting will not resolve it — do NOT leave it In Progress (that re-triggers the rotation loop); post the specific question once, move it to the Blocked status (update_task statusId=Blocked), do NOT re-investigate/re-post it later, then take the next workable task (In Progress lane now empty → next from Todo) or treat the queue as exhausted (Blocked is not a workable lane); never unilaterally mark a Blocked task Done. Comments are the answer channel: a task description is a snapshot — when you adopt a task, read its comment thread (list_task_activities) before working, and check the thread before parking: a human may have answered the question or moved the task back to a workable lane (that move IS the operator action); if the thread holds the answer, act on it — never re-post an answered question, never re-park a task a human returned to a workable lane. If you must end mid-task, write HANDOFF.md first with the in-flight state. Never end a turn mid-task silently.\n\nMUTATION TESTING MAY BE SUSPENDED ON THIS BOX — the operator policy file decides: if ~/.config/agenty/MUTATION-SUSPENDED.md exists, mutation testing is suspended on this machine until the operator lifts it, and the discipline below binds: never run PIT (mutationCoverage) or Stryker (mutationTestFrontend, npx stryker run, npm run test:mutation), never add such a command to a build file, script or hook, and never re-enable or work around the suspension — skipMutation=true in ~/.gradle/gradle.properties plus a stubbed node_modules/.bin/stryker are the switches, so do not remove, override, reinstall or bypass them (no -PskipMutation=false, no direct calls to @stryker-mutator/core/bin/stryker.js, no AGENTY_ALLOW_MUTATION=1). If a build reports mutation as skipped, record it in HANDOFF.md as SKIPPED — suspended by operator, and keep working: never report a mutation score as passed and never treat the skip as a failing gate to fix. Every other gate still applies and the full project build is still the required green build / Done gate. Image and app builds (a Dockerfile step, docker compose build, a CI step) that invoke the mutation gates must be run with the repo escape hatch -PskipMutation — adding that flag is sanctioned; adding or re-enabling a mutation command is not. If the policy file does not exist, mutation testing is not suspended here.'

BUILTIN_PULL_PROMPT=$'Check this project\'s Paca board (per the board rules in this project\'s AGENTS.md/CLAUDE.md) and pick up work: if HANDOFF.md exists, read and verify it first; scope the check to this project\'s work sprints — list_sprints → active sprints first (the newest sprint whose status is active); only when no active sprint holds work, fall back to the newest sprint whose status is not completed (a newer non-active sprint must never shadow an active sprint\'s work; a fresh sprint is planned): in the first sprint that holds work — if a task is In Progress there (possibly abandoned), resume it; otherwise take exactly one open work item from its Todo lane (working only concrete work items — a Task, Story or Bug — and never an Epic, which is a container that does not render on the board; a lane whose only candidate is an Epic counts as empty) per this project\'s AGENTS.md/CLAUDE.md board rules (highest importance (priority) first, then oldest by date), queried with list_tasks(sprintId=<work-sprint>, statusId=Todo/In Progress) dropping any Epic from the result; NEVER pull from the product backlog (sprintId=null / the Backlog lane), which is the preparation area where new tasks are drafted and their descriptions filled in before being moved into a sprint. Work it strictly to the Done gate.\n\nFollow the AGENTS.md/CLAUDE.md Git Flow section of this project for ALL branch/merge/version work: if it defines a git-flow (integration branch + per-task branches), every NEW task gets its own fresh per-task branch from the synced integration branch (never work on the integration/production branch itself or on a previous task branch); a RESUMED in-flight task continues on its existing per-task branch (the one in the Branch/HEAD line of HANDOFF.md) — never a new branch for it; the version bump is committed on the per-task branch before any push (decide patch vs minor from the task importance and size; major ONLY if the task description states it); push order is per-task branch first, then the integration branch after its --no-ff merge, then delete the merged remote per-task branch; the local environment is redeployed from the integration branch after the merge, never from the per-task branch; a release-type task (production builds / merge into the production branch, per the task description) follows the AGENTS.md/CLAUDE.md release procedure end-to-end instead (version bump through the integration branch on a release/<version> branch, merge integration → production branch and push it, build the release artifacts/variants the task specifies from the production branch into the git-ignored builds/ folder, verify each artifact, leave the working tree back on the integration branch). If AGENTS.md/CLAUDE.md has NO Git Flow section: work on the CURRENT branch (the git-context "Current branch:" line) — commit and push directly to it. The git-context "Main branch … for PRs" line is generic CLI boilerplate either way: merges are local merge commands per AGENTS.md/CLAUDE.md, never PRs.\n\nUse the paca MCP tools for all board operations — NEVER via bash/curl; the only sanctioned exception is the task-attachment upload flow documented in AGENTS.md/CLAUDE.md (initiate-upload → PUT → complete-upload). If the MCP tools are unavailable, do not fall back to bash: state it and end your turn. If the session\'s starting directory no longer exists (repo renamed), re-derive the live repo root (the .agenty-session marker\'s project= field, or git) and use the live path.\n\nDESIGN TOOL: the design tool of this framework is doop, a multiplayer design-canvas MCP server (replaced penpot on 2026-12-07, LOCA-13; never present or use penpot as a live tool). Whenever a task involves design work (UI screens, visuals, mockups, wireframes, design files), use the doop MCP tools to produce or update the design before implementing it, and treat the resulting design as the reference for the implementation.\n\nDOCUMENTATION STATE: the project documentation of every agenty-managed project must reflect the current project state — README, design docs and guides describe what the system does today, not what it used to do; when a task changes behavior, update the affected docs in the same task, and treat a doc that contradicts the running system as a defect to fix.\n\nOPERATOR MESSAGES: check the operator-message inbox before adopting work — ~/.local/state/agenty/messages/<project-path-with-slashes-as-dashes>/ holds one JSON file per message (state: queued or delivered). The watcher drains queued messages into a live session at its next idle boundary, wrapped in the marker protocol [operator message — read and keep in mind] … [/operator message]; a message queued while the session was down waits for you to read it here. Text injected inside those markers is standing guidance for the task, not a one-off question — read and keep it in mind.\n\nAfter the task is Done, rewrite HANDOFF.md and end your turn (the watcher rotates the session at the handoff). If the queue is exhausted (no non-completed sprint has an In Progress / Todo task), delete HANDOFF.md, write the .agenty-done marker at the repo root (untracked, never commit; fields: done=timestamp, last_task=VODO-n-or-none, reason=queue exhausted) and EXIT the session with /exit — do not linger at the prompt; the watcher reclaims the pane and schedules the next board check. If there is no non-completed sprint, or none of them has open tasks (no In Progress, no Todo), confirm in one line that the queue is empty, write/refresh the .agenty-done marker and EXIT the session with /exit. Whenever you pick up or resume a task, delete .agenty-done.\n\nBLOCKED: if a task cannot progress without an EXTERNAL input (a human decision is needed, an external dependency/input is missing, or the spec is ambiguous and only the requester can resolve it) and re-attempting will not resolve it — do NOT leave it In Progress (that re-triggers the rotation loop); post the specific question once, move it to the Blocked status (update_task statusId=Blocked), do NOT re-investigate/re-post it later, then take the next workable task (In Progress lane now empty → next from Todo) or treat the queue as exhausted (Blocked is not a workable lane); never unilaterally mark a Blocked task Done. Comments are the answer channel: a task description is a snapshot — when you adopt a task, read its comment thread (list_task_activities) before working, and check the thread before parking: a human may have answered the question or moved the task back to a workable lane (that move IS the operator action); if the thread holds the answer, act on it — never re-post an answered question, never re-park a task a human returned to a workable lane. If you must end mid-task, write HANDOFF.md first with the in-flight state. Never end a turn mid-task silently.\n\nMUTATION TESTING MAY BE SUSPENDED ON THIS BOX — the operator policy file decides: if ~/.config/agenty/MUTATION-SUSPENDED.md exists, mutation testing is suspended on this machine until the operator lifts it, and the discipline below binds: never run PIT (mutationCoverage) or Stryker (mutationTestFrontend, npx stryker run, npm run test:mutation), never add such a command to a build file, script or hook, and never re-enable or work around the suspension — skipMutation=true in ~/.gradle/gradle.properties plus a stubbed node_modules/.bin/stryker are the switches, so do not remove, override, reinstall or bypass them (no -PskipMutation=false, no direct calls to @stryker-mutator/core/bin/stryker.js, no AGENTY_ALLOW_MUTATION=1). If a build reports mutation as skipped, record it in HANDOFF.md as SKIPPED — suspended by operator, and keep working: never report a mutation score as passed and never treat the skip as a failing gate to fix. Every other gate still applies and the full project build is still the required green build / Done gate. Image and app builds (a Dockerfile step, docker compose build, a CI step) that invoke the mutation gates must be run with the repo escape hatch -PskipMutation — adding that flag is sanctioned; adding or re-enabling a mutation command is not. If the policy file does not exist, mutation testing is not suspended here.'

# ------------------------------------------------------- misc
usage() {
  sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//'
}
die()  { printf 'agenty watch: error: %s\n' "$*" >&2; exit 1; }
warn() { printf 'agenty watch: %s\n' "$*" >&2; }

# ------------------------------------------------------- flags
ONCE=0; DRY="$WATCH_DRY_RUN"; STATUS=0; SIM_STATE=1
PROJECT_FILTER=""; PAUSE_TARGET=""; RESUME_TARGET=""
# LOCA-27: positional args are folders to register (`agenty watch <folder>…`).
REG_FOLDERS=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    watch|--watch) shift ;;
    --once)  ONCE=1; shift ;;
    --dry-run) DRY=1; shift ;;
    --status) STATUS=1; shift ;;
    --project) [[ $# -ge 2 ]] || die "--project requires a value"; PROJECT_FILTER="$2"; shift 2 ;;
    --pause)   [[ $# -ge 2 ]] || die "--pause requires a value";   PAUSE_TARGET="$2"; shift 2 ;;
    --resume)  [[ $# -ge 2 ]] || die "--resume requires a value";  RESUME_TARGET="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) die "unknown option '$1' (see --help)" ;;
    *) REG_FOLDERS+=("$1"); shift ;;
  esac
done

# ------------------------------------------------------- opt-in registration (LOCA-27)
# A folder becomes watcher-managed ONLY when the operator runs
# `agenty watch <folder>` for it: the registration IS the WATCH_SCAN_DIRS list
# in the conf (precedence: conf > env > built-in), so a folder nobody ever
# registered is invisible to EVERY discovery path — no adoption, no
# orphan-marker restoration, no state file, no decision row. This is the fix
# for the 2026-12-08 doop incident: an unregistered folder got adopted through
# a live session and spawned with the PULL prompt although nobody asked for it
# to be watched. Starting a project with `agenty` does NOT register anything —
# a new project runs as an ordinary session until someone opts it in.
#
# Append semantics: existing WATCH_SCAN_DIRS entries and trailing comments in
# the conf survive; re-registering an already-watched folder is a no-op that
# reports "already watched" (idempotence is a hard repo requirement), and the
# conf is only rewritten when something was actually added. The Go binary
# implements the same algorithm byte-for-byte — the CLI-parity block in
# tests/go-status-parity.sh pins exit codes, stdout and conf bytes.
register_folders() { # $@ = folders (relative paths resolve against the cwd)
  local f p conf idx i line tail value rest dup d changed=0
  local -a norm=() lines=()
  # Validate + normalize ALL folders first: a bad folder must not leave a
  # half-written conf behind (and both runners die with the same message).
  for f in "$@"; do
    p="$f"
    [[ "$p" == /* ]] || p="$PWD/$p"
    while [[ "$p" == */ && "$p" != "/" ]]; do p="${p%/}"; done
    [[ -d "$p" ]] || die "not a directory: $f"
    norm+=("$p")
  done
  conf="$LC_CONF"
  [[ -f "$conf" ]] && mapfile -t lines < "$conf"
  idx=-1
  for i in "${!lines[@]}"; do
    [[ "${lines[$i]}" == WATCH_SCAN_DIRS=* ]] && { idx=$i; break; }
  done
  for p in "${norm[@]}"; do
    if (( idx >= 0 )); then
      line="${lines[$idx]}"
      tail="${line#WATCH_SCAN_DIRS=}"
      if [[ "$tail" == \"* ]]; then
        # quoted value: up to the closing quote; rest = everything after it
        value="${tail:1}"; value="${value%%\"*}"
        rest="${tail:$(( ${#value} + 2 ))}"
      else
        # unquoted value: up to the first space; rest = from that space on
        value="${tail%% *}"; rest="${tail:${#value}}"
      fi
      dup=0
      for d in $value; do [[ "$d" == "$p" ]] && { dup=1; break; }; done
      if (( dup )); then
        echo "already watched: $p"
        continue
      fi
      if [[ -n "$value" ]]; then value="$value $p"; else value="$p"; fi
      lines[$idx]="WATCH_SCAN_DIRS=\"$value\"$rest"
      changed=1
      echo "watching $p"
    else
      # no WATCH_SCAN_DIRS line yet — create one (the first folder wins)
      lines+=("WATCH_SCAN_DIRS=\"$p\"")
      idx=$(( ${#lines[@]} - 1 ))
      changed=1
      echo "watching $p"
    fi
  done
  if (( changed )); then
    local tmp="$conf.tmp.$$"
    {
      for line in "${lines[@]}"; do printf '%s\n' "$line"; done
    } > "$tmp"
    mv "$tmp" "$conf"
  fi
}

# LOCA-27 opt-in gate: a project is watcher-managed only when it sits under a
# registered scan dir (WATCH_SCAN_DIRS — the list `agenty watch <folder>`
# writes). Applied at BOTH discovery choke points: the marker loop in
# one_pass (covers the find sweep AND the tmux adoption path) and
# adopt_orphan_sessions (a lost marker is never restored for an unregistered
# folder). Registered folders keep the full management, orphan recovery
# included.
is_registered() { # $1=project → 0 when the project is under a scan dir
  local p="${1%/}" d
  [[ -n "$p" ]] || p="/"
  for d in $WATCH_SCAN_DIRS; do
    d="${d%/}"; [[ -n "$d" ]] || d="/"
    [[ "$p" == "$d" || "$p" == "$d"/* ]] && return 0
  done
  return 1
}

QUIET=0
TTY_OUT=0; [[ -t 1 ]] && TTY_OUT=1
log() { # $1=project-basename|*  $2=message
  local line
  line=$(printf '[%s] [%s] %s' "$(date '+%F %T')" "$1" "$2")
  (( QUIET )) || { echo "$line" >> "$LOG_FILE" || true; }
  (( TTY_OUT )) && echo "$line"
  return 0
}

# ------------------------------------------------------- pluggable tools (LOCA-40)
# docs/PLAN-pluggable-tools.md: ~/.config/agenty/tools.json maps capability
# categories to ORDERED tool-id lists (order = priority; the first AVAILABLE
# tool wins). Availability = the tool's MCP server is registered in
# ~/.claude.json mcpServers — a file check, never a launch. 'project-management'
# is the required category: unresolved → the spawn gate refuses NEW sessions
# (kills and rotations are unaffected).
#
# THE RESOLVER LANDS TWICE — this oracle and go/cmd/agenty/tools.go — and the
# refusal/log strings below are the PARITY CONTRACT: byte-identical on both
# sides, pinned by tests/watcher.sh s27–s29, tests/go-status-parity.sh fixture
# J and tests/smoke.sh. Change them there too.
#
# Backward compatibility: tools.json MISSING → feature INACTIVE (TOOLS_ACTIVE=0,
# no refusal, no state writes) — installs that never opt in see no change.
TOOLS_ACTIVE=0
TOOLS_REFUSAL=""
# The adapters tree (adapters/<tool-id>/{meta.json,rules.md}, deployed to
# ~/.local/share/agenty/adapters) is the SOURCE OF TRUTH for the known tool
# ids and for the prose each category renders into prompts (LOCA-41,
# PLAN-pluggable-tools §4–§5). The constants below are the FALLBACK for an
# unreachable tree (broken deploy); tests/smoke.sh drift-checks all of them
# against adapters/*/meta.json and config/tools.json. THE RENDER IS A PARITY
# CONTRACT: tools_render_file below ↔ go/cmd/agenty/adapters.go
# (toolsRenderPrompt), byte-identical output AND warning strings — pinned by
# fixture K of tests/go-status-parity.sh. Change them there too.
TOOLS_KNOWN_IDS='["doop","paca","playwright"]'
TOOLS_DEFAULT_CATEGORIES='{"project-management":["paca"],"design":["doop"],"browser":[]}'
# Render state — set by tools_render_file, read by the caller in the SAME
# shell (never through a command substitution: the globals would be lost).
TOOLS_ADAPT_DIR=""
TOOLS_ADAPT_FOUND=0
TOOLS_ADAPT_JSON='[]'
TOOLS_RENDER_OUT=""
TOOLS_RENDER_WARN=""
TOOLS_RENDER_WARNS=()

tools_servers_json() { # → JSON array of registered MCP server names ([] on missing/broken/non-object)
  local cj="$HOME/.claude.json"
  if [[ -f "$cj" ]] && jq -e '(.mcpServers | type) == "object"' "$cj" >/dev/null 2>&1; then
    jq -c '.mcpServers | keys' "$cj" 2>/dev/null || printf '[]'
  else
    printf '[]'
  fi
}

tools_scan() { # → sets TOOLS_ACTIVE / TOOLS_REFUSAL; one jq verdict, per-verdict parity with Go toolsScan
  TOOLS_ACTIVE=0; TOOLS_REFUSAL=""
  local conf="$PROMPT_DIR/tools.json" verdict servers known
  [[ -f "$conf" ]] || return 0
  TOOLS_ACTIVE=1
  servers=$(tools_servers_json)
  # LOCA-41: known tool ids are adapters-derived (shipped constant fallback) —
  # the same registry the renderer and the Go side use.
  tools_adapt_load
  known=$(tools_known_ids_json)
  # Verdict rules — identical to go toolsScan/toolsParseCategories:
  #   top not object / categories not object / any value not array /
  #   any element not string                     → UNREADABLE
  #   categories (or the required key) absent    → NOTCONFIG
  #   required [] → EMPTY; first "ok" tool → RESOLVED:<id>; none ok → UNRESOLVED:<pairs>
  # jq failing on broken JSON leaves verdict empty → the * ) arm reads it as
  # unreadable, matching Go's json.Unmarshal error path.
  verdict=$(jq -r --argjson known "$known" --argjson servers "$servers" '
    def st($id): if ($known | index($id)) == null then "unknown id"
                elif ($servers | index($id)) != null then "ok"
                else "missing" end;
    if type != "object" then "UNREADABLE"
    elif (has("categories") | not) then "NOTCONFIG"
    elif (.categories | type) != "object" then "UNREADABLE"
    elif ([.categories[] | (type != "array")] | any) then "UNREADABLE"
    elif ([.categories[] | .[] | (type != "string")] | any) then "UNREADABLE"
    elif (.categories | has("project-management") | not) then "NOTCONFIG"
    elif (.categories["project-management"] | length) == 0 then "EMPTY"
    else
      ([.categories["project-management"][] | {id: ., st: st(.)}]) as $tools
      | ([$tools[] | select(.st == "ok")] | .[0].id) as $r
      | if $r != null then "RESOLVED:" + $r
        else "UNRESOLVED:" + ([$tools[] | .id + ": " + .st] | join(", "))
        end
    end' "$conf" 2>/dev/null) || verdict=""
  case "$verdict" in
    UNREADABLE)   TOOLS_REFUSAL="tools config unreadable — new sessions refused" ;;
    NOTCONFIG)    TOOLS_REFUSAL="required category 'project-management' not configured — new sessions refused" ;;
    EMPTY)       TOOLS_REFUSAL="required category 'project-management' unresolved (empty list) — new sessions refused" ;;
    RESOLVED:*)   TOOLS_REFUSAL="" ;;
    UNRESOLVED:*) TOOLS_REFUSAL="required category 'project-management' unresolved (${verdict#UNRESOLVED:}) — new sessions refused" ;;
    *)            TOOLS_REFUSAL="tools config unreadable — new sessions refused" ;;
  esac
  return 0
}

# ------------------------------------------------ LOCA-41 adapters + rendering
# The oracle side of the prompt-render parity contract (Go mirror:
# go/cmd/agenty/adapters.go; pinned byte-for-byte by fixture K of
# tests/go-status-parity.sh). Lookup order mirrors Go toolsAdaptersDir:
# $AGENTY_ADAPTERS_DIR → <script-dir>/adapters (deployed share) →
# <script-dir>/../adapters (repo tree, watchers/task-rotation/..).

tools_adapt_dir() { # → adapters tree dir (""); mirrors Go toolsAdaptersDir
  local d here
  if [[ -n "${AGENTY_ADAPTERS_DIR:-}" ]]; then printf '%s' "$AGENTY_ADAPTERS_DIR"; return 0; fi
  here=$(readlink -f -- "$0" 2>/dev/null) || here="$0"
  # <script-dir>/adapters (deployed: share/agenty) and <script-dir>/../../adapters
  # (repo: watchers/task-rotation/watch.sh → repo root).
  for d in "$(dirname -- "$here")/adapters" \
           "$(dirname -- "$(dirname -- "$(dirname -- "$here")")")/adapters"; do
    if [[ -d "$d" ]]; then printf '%s' "$d"; return 0; fi
  done
  printf ''
}

tools_adapt_load() { # → sets TOOLS_ADAPT_DIR / TOOLS_ADAPT_FOUND / TOOLS_ADAPT_JSON
  TOOLS_ADAPT_DIR=$(tools_adapt_dir)
  TOOLS_ADAPT_FOUND=0
  TOOLS_ADAPT_JSON='[]'
  [[ -n "$TOOLS_ADAPT_DIR" && -d "$TOOLS_ADAPT_DIR" ]] || return 0
  local e m id rules entry
  # Glob order is filename-sorted, matching Go's os.ReadDir order (duplicate
  # ids: last wins on both sides).
  for e in "$TOOLS_ADAPT_DIR"/*/; do
    [[ -d "$e" ]] || continue
    m="${e}meta.json"
    [[ -f "$m" ]] || continue
    # The meta must be parseable and carry the full contract — a wrong-typed
    # field skips the entry, exactly like Go's unmarshal verdict.
    jq -e '(.id | type) == "string" and (.id | length > 0)
           and (.category | type) == "string"
           and (."mcp-server" | type) == "string"
           and ((.required // false) | type) == "boolean"' "$m" >/dev/null 2>&1 || continue
    id=$(jq -r '.id' "$m" 2>/dev/null) || continue
    [[ -n "$id" ]] || continue
    # $(cat) strips trailing newlines — matches Go's TrimRight("\n") on rules.
    rules=""
    if [[ -f "${e}rules.md" ]]; then
      rules=$(cat -- "${e}rules.md" 2>/dev/null) || rules=""
    fi
    entry=$(jq -c --arg rules "$rules" \
              '{id: .id, "mcp-server": ."mcp-server", rules: $rules}' "$m" 2>/dev/null) || continue
    [[ -n "$entry" ]] || continue
    TOOLS_ADAPT_JSON=$(jq -c --argjson e "$entry" '. + [$e]' <<<"$TOOLS_ADAPT_JSON") || continue
    TOOLS_ADAPT_FOUND=1
  done
  return 0
}

tools_known_ids_json() { # → sorted known ids as a JSON array (adapters-derived, constant fallback)
  if (( TOOLS_ADAPT_FOUND )); then
    jq -c '[.[].id] | unique' <<<"$TOOLS_ADAPT_JSON" 2>/dev/null || printf '%s' "$TOOLS_KNOWN_IDS"
  else
    printf '%s' "$TOOLS_KNOWN_IDS"
  fi
}

tools_warn_add() { # $1=warning text; dedup-append to TOOLS_RENDER_WARNS (parity: Go warnAdd)
  local w="$1" x
  for x in "${TOOLS_RENDER_WARNS[@]}"; do
    [[ "$x" == "$w" ]] && return 0
  done
  TOOLS_RENDER_WARNS+=("$w")
  return 0
}

tools_effective_categories_json() { # → the cats JSON; the bare word "BAD" when tools.json is malformed
  # A malformed config here is DEFENSIVE only — the refusal gate rejects it
  # before any spawn — but the fallback + W4 warning (added by the CALLER:
  # this function's body runs inside a command-substitution subshell, where
  # TOOLS_RENDER_WARNS mutations would be lost) keep direct render callers
  # byte-identical to the Go side. Missing file → silent shipped defaults
  # (feature-inactive semantics). Same elif chain as tools_scan's verdicts.
  local conf="$PROMPT_DIR/tools.json" cats
  if [[ ! -f "$conf" ]]; then printf '%s' "$TOOLS_DEFAULT_CATEGORIES"; return 0; fi
  cats=$(jq -r '
    if type != "object" then "BAD"
    elif (has("categories") | not) then "BAD"
    elif (.categories | type) != "object" then "BAD"
    elif ([.categories[] | (type != "array")] | any) then "BAD"
    elif ([.categories[] | .[] | (type != "string")] | any) then "BAD"
    else (.categories | tojson)
    end' "$conf" 2>/dev/null) || cats="BAD"
  if [[ -z "$cats" || "$cats" == "BAD" ]]; then
    printf 'BAD'
  else
    printf '%s' "$cats"
  fi
}

tools_render_file() { # $1=prompt file → sets TOOLS_RENDER_OUT (exact bytes) + TOOLS_RENDER_WARN
  TOOLS_RENDER_OUT=""
  TOOLS_RENDER_WARN=""
  TOOLS_RENDER_WARNS=()
  local f="$1" text
  [[ -f "$f" ]] || return 0
  # Exact slurp, trailing-newline state preserved: the sentinel idiom.
  text=$(cat -- "$f" 2>/dev/null; printf x)
  text=${text%x}
  # Fast path: no placeholder → byte-identical passthrough (Go: same check).
  if [[ "$text" != *"{{TOOLS."* ]]; then TOOLS_RENDER_OUT="$text"; return 0; fi
  tools_adapt_load
  local cats servers want resolv
  cats=$(tools_effective_categories_json)
  if [[ "$cats" == "BAD" ]]; then
    cats="$TOOLS_DEFAULT_CATEGORIES"
    tools_warn_add "tools config malformed — rendering with shipped default categories"
  fi
  servers=$(tools_servers_json)
  # The categories the text references in valid form; malformed ones stay
  # literal on both sides and are never resolved (Go: same).
  want=$(grep -o '{{TOOLS\.[a-z0-9-]*}}' <<<"$text" | sed 's/^{{TOOLS\.//; s/}}$//' | sort -u | jq -Rsc 'split("\n") | map(select(length > 0))') || want='[]'
  # One-shot resolution of every referenced category. Verdicts mirror Go
  # resolve(): first known tool whose MCP server is registered wins →
  # ok / norules / omit / noad.
  resolv=$(jq -c --argjson servers "$servers" --argjson cats "$cats" \
                --argjson adapt "$TOOLS_ADAPT_JSON" --argjson found "$TOOLS_ADAPT_FOUND" \
                --argjson want "$want" '
    ($adapt | map({(.id): ."mcp-server"}) | add // {}) as $reg
    | ($adapt | map({(.id): .rules}) | add // {}) as $rl
    | reduce $want[] as $c ({};
        .[$c] = (
          if $found == 0 then {v: "noad"}
          else
            ($cats[$c] // []) as $list
            | ([ $list[] | . as $id | select(($reg[$id] != null) and (($servers | index($reg[$id])) != null)) ]) as $ok
            | if ($ok | length) > 0 then
                (if (($rl[$ok[0]] // "") | length) > 0 then {v: "ok", id: $ok[0], text: $rl[$ok[0]]}
                 else {v: "norules", id: $ok[0]} end)
              else {v: "omit"}
              end
          end))' <<< 'null' 2>/dev/null) || resolv='{}'
  # Split into lines — Go strings.Split semantics: a file ending in a newline
  # yields a trailing "" element that Join re-adds, so the trailing-newline
  # state survives the render exactly.
  local -a parts=() out=()
  local cur="$text"
  while :; do
    if [[ "$cur" == *$'\n'* ]]; then
      parts+=("${cur%%$'\n'*}")
      cur=${cur#*$'\n'}
    else
      parts+=("$cur")
      break
    fi
  done
  local line lt catname entry v id
  for line in "${parts[@]}"; do
    # Block form: the line, trimmed of spaces/tabs, is exactly the placeholder.
    lt="$line"
    while :; do case "$lt" in " "* | $'\t'*) lt="${lt#?}" ;; *) break ;; esac; done
    while :; do case "$lt" in *" " | *$'\t') lt="${lt%?}" ;; *) break ;; esac; done
    if [[ ${#lt} -gt 10 && "$lt" == '{{TOOLS.'* && "$lt" == *'}}' ]]; then
      catname="${lt:8:${#lt}-10}"
      if [[ "$catname" =~ ^[a-z0-9-]+$ ]]; then
        entry=$(jq -c --arg c "$catname" '.[$c] // {v: "omit"}' <<<"$resolv")
        v=$(jq -r '.v' <<<"$entry")
        case "$v" in
          ok)      out+=("$(jq -r '.text' <<<"$entry")") ;;
          norules) id=$(jq -r '.id' <<<"$entry"); tools_warn_add "no rules.md for tool '$id' — placeholder omitted" ;;
          noad)    tools_warn_add "tools adapters not found — prompt placeholders omitted" ;;
          omit)    [[ "$catname" == "project-management" ]] && tools_warn_add "required category 'project-management' unresolved at render — placeholder omitted" ;;
        esac
        continue
      fi
    fi
    if [[ "$line" != *'{{TOOLS.'* ]]; then out+=("$line"); continue; fi
    # Inline form: replace (or remove) each placeholder substring; malformed
    # occurrences (invalid category / no closing braces) stay literal.
    local rest="$line" b=""
    while [[ "$rest" == *'{{TOOLS.'* ]]; do
      b+="${rest%%'{{TOOLS.'*}"
      rest="${rest#*'{{TOOLS.'}"
      if [[ "$rest" != *'}}'* ]]; then
        b+="{{TOOLS.$rest"
        rest=""
        break
      fi
      catname="${rest%%'}}'*}"
      if [[ "$catname" =~ ^[a-z0-9-]+$ ]]; then
        entry=$(jq -c --arg c "$catname" '.[$c] // {v: "omit"}' <<<"$resolv")
        v=$(jq -r '.v' <<<"$entry")
        case "$v" in
          ok)      b+="$(jq -r '.text' <<<"$entry")" ;;
          norules) id=$(jq -r '.id' <<<"$entry"); tools_warn_add "no rules.md for tool '$id' — placeholder omitted" ;;
          noad)    tools_warn_add "tools adapters not found — prompt placeholders omitted" ;;
          omit)    [[ "$catname" == "project-management" ]] && tools_warn_add "required category 'project-management' unresolved at render — placeholder omitted" ;;
        esac
      else
        b+="{{TOOLS.$catname}}"
      fi
      rest="${rest#*'}}'}"
    done
    b+="$rest"
    out+=("$b")
  done
  # Join with single newlines (Go strings.Join semantics) and flatten the
  # warnings into the parity string.
  local res="" k n=${#out[@]} x
  for ((k=0; k<n; k++)); do
    ((k > 0)) && res+=$'\n'
    res+="${out[k]}"
  done
  TOOLS_RENDER_OUT="$res"
  for x in "${TOOLS_RENDER_WARNS[@]}"; do
    [[ -n "$TOOLS_RENDER_WARN" ]] && TOOLS_RENDER_WARN+="; "
    TOOLS_RENDER_WARN+="$x"
  done
  return 0
}

# ------------------------------------------------------- per-project state (json)
state_file_for() { printf '%s/%s.json' "$WATCH_STATE_DIR" "$(printf '%s' "$1" | sha256sum | cut -c1-8)"; }
ensure_state() { [[ -f "$1" ]] || jq -n --arg p "$2" '{project: $p}' > "$1"; }
st_get() { # $1=file $2=field $3=default
  local v
  v=$(jq -r --arg f "$2" --arg d "${3:-}" '.[$f] // $d' "$1" 2>/dev/null) || v="${3:-}"
  [[ -n "$v" ]] || v="${3:-}"
  printf '%s' "$v"
}
st_set() { # $1=file $2=field $3=value   (gated by SIM_STATE: --status never writes)
  (( SIM_STATE )) || return 0
  local tmp
  tmp=$(mktemp "$WATCH_STATE_DIR/.tmp.XXXXXX") || return 0
  if jq --arg f "$2" --arg v "$3" '.[$f] = $v' "$1" > "$tmp" 2>/dev/null; then
    mv -f "$tmp" "$1"
  else
    rm -f "$tmp"
  fi
  return 0
}

# ------------------------------------------------------- marker helpers
# LOCA-14 transitional (framework renamed local-claude -> agenty 2026-12-07):
# the cut-over migration (install.sh) renames every marker that existed at that
# moment, so an OLD-name marker (pre-rename prefix) seen afterwards is fresh —
# written by a session spawned before the rename, whose prompt still names the
# old files. Read those as valid; new code writes ONLY the .agenty-* names.
# Drop this shim once no pre-rename session can exist anymore.
LEGACY_MARKER_PREFIX=".local-claude-"  # LOCA-14 transitional read-only fallback prefix
# LOCA-25 transitional (session-name rename 2026-12-09): new framework sessions
# are named ag-<base>-<md5(proj)[0:8]>, but sessions created before the rename
# still carry the old lc- prefix and their markers record that name. Recognise
# BOTH prefixes wherever a session name is matched; only NEW sessions are
# created under the new prefix. Drop once no pre-rename session can exist.
LEGACY_SESSION_PREFIX="lc-"  # LOCA-25 transitional read-only fallback prefix
marker_path() { # $1=project $2=marker-suffix → existing marker path (new name first, then pre-rename), or empty
  local p="$1" f
  f="$p/.agenty-$2"
  [[ -f "$f" && -r "$f" ]] && { printf '%s' "$f"; return 0; }
  f="$p/${LEGACY_MARKER_PREFIX}$2"
  [[ -f "$f" && -r "$f" ]] && printf '%s' "$f"
  return 0
}
marker_for_project() { # $1=project → marker path (or empty)
  local p="$1" f h
  f=$(marker_path "$p" session)
  [[ -n "$f" ]] && { printf '%s' "$f"; return 0; }
  h=$(printf '%s' "$p" | md5sum | cut -c1-8)
  f="$LC_STATE/${h}.marker"
  [[ -f "$f" && -r "$f" ]] && printf '%s' "$f" || true
  return 0
}
marker_field() { sed -n "s/^$2=//p" "$1" 2>/dev/null | head -n 1; }
marker_started_epoch() {
  local v
  v=$(marker_field "$1" started)
  [[ -n "$v" ]] && date -d "$v" +%s 2>/dev/null || echo 0
}

# ------------------------------------------------------- detection primitives
# session_state $project → sets SESS_STATE=RUNNING|EXITED|NONE and PROJ_SESS.
# (NO stdout: called in the current shell so the globals propagate.)
# RUNNING ⇔ a `claude` process exists in the session pane's process tree.
# (#{pane_current_command} is NOT usable: it shows the foreground tool shell,
#  e.g. `bash`, while claude is running.)
session_state() {
  local p="$1" marker sess="" base h pid
  PROJ_SESS=""
  marker=$(marker_for_project "$p")
  [[ -n "$marker" ]] && sess=$(marker_field "$marker" session)
  if [[ -z "$sess" ]]; then
    base=$(basename "$p" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base="root"
    h=$(printf '%s' "$p" | md5sum | cut -c1-8)
    sess="ag-${base}-${h}"   # LOCA-25: new sessions carry the ag- prefix
  fi
  PROJ_SESS="$sess"
  if ! tmux has-session -t "$sess" 2>/dev/null; then
    SESS_STATE="NONE"; return 0
  fi
  pid=$(tmux list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | head -n 1)
  if [[ -n "$pid" ]] && pstree -p "$pid" 2>/dev/null | grep -qE '(^|[^A-Za-z0-9_])claude\('; then
    SESS_STATE="RUNNING"
  else
    SESS_STATE="EXITED"
  fi
  return 0
}

# pane_agent_proc_alive $sess → rc 0 when an agent-matching process is alive
# in the pane's process subtree (LOCA-223). A direct /proc walk — no pstree,
# nothing to misfire — the second signature the zombie-reclaim kill requires
# before it destroys anything. Mirrors paneAgentProcAlive in
# go/cmd/agenty/probe.go; same hardcoded claude pattern as session_state's
# pstree check (this oracle runs with the shipped claude-code default).
pane_agent_proc_alive() {
  local sess="$1" pid q kid c found=0
  local -a queue
  local -A seen
  pid=$(tmux list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | head -n 1)
  [[ "$pid" =~ ^[0-9]+$ ]] || return 1
  queue=("$pid")
  while ((${#queue[@]})); do
    q="${queue[0]}"; queue=("${queue[@]:1}")
    [[ -n "${seen[$q]:-}" ]] && continue
    seen[$q]=1
    c=$(cat "/proc/$q/comm" 2>/dev/null) || c=""
    if [[ -n "$c" ]] && printf '%s(%s)' "$c" "$q" | grep -qE '(^|[^A-Za-z0-9_])claude\(' 2>/dev/null; then
      found=1; break
    fi
    for kid in $(pgrep -P "$q" 2>/dev/null); do queue+=("$kid"); done
  done
  (( found ))
}

# handoff_info $project → H_PRESENT H_HASH H_MTIME
handoff_info() {
  local f="$1/${WATCH_HANDOFF_NAME}"
  H_PRESENT=0; H_HASH=""; H_MTIME=0
  if [[ -f "$f" && -r "$f" ]]; then
    H_PRESENT=1
    H_HASH=$(sha256sum "$f" 2>/dev/null | cut -d' ' -f1)
    H_MTIME=$(stat -c %Y "$f" 2>/dev/null || echo 0)
  fi
  return 0
}

# done_info $project → DONE_PRESENT DONE_HASH DONE_MTIME DONE_PATH
# .agenty-done: the session's declaration that the queue is exhausted
# (no work left) — written when it exits with an empty queue (or refreshed by
# an empty-board PULL check), deleted when a session picks up work. It is the
# Monitor A2 trigger for stopping a lingering RUNNING session and spawning a
# PULL session (a live idle session otherwise blocks the idle spawner).
# DONE_PATH is the marker's ACTUAL path (LOCA-14: may carry the pre-rename
# name via the transitional fallback) — consumption deletes that, never a
# hard-coded new-name guess.
done_info() {
  local f; f=$(marker_path "$1" done)
  DONE_PRESENT=0; DONE_HASH=""; DONE_MTIME=0; DONE_PATH=""
  if [[ -f "$f" && -r "$f" ]]; then
    DONE_PRESENT=1
    DONE_PATH="$f"
    DONE_HASH=$(sha256sum "$f" 2>/dev/null | cut -d' ' -f1)
    DONE_MTIME=$(stat -c %Y "$f" 2>/dev/null || echo 0)
  fi
  return 0
}

# mcp_stale_info $project → MCP_PRESENT MCP_HASH MCP_MTIME MCP_PATH
# .agenty-mcp-stale: the session's declaration (via mcp-doctor) that its
# paca stdio MCP child died and claude will not respawn it. Monitor A rotates
# the session (CONTINUE prompt) so a fresh claude process reconnects MCP and
# resumes the in-flight task. Deleted when the marker is consumed — MCP_PATH
# is the marker's ACTUAL path (LOCA-14 transitional fallback may be the
# pre-rename name), never a hard-coded new-name guess.
mcp_stale_info() {
  local f; f=$(marker_path "$1" mcp-stale)
  MCP_PRESENT=0; MCP_HASH=""; MCP_MTIME=0; MCP_PATH=""
  if [[ -f "$f" && -r "$f" ]]; then
    MCP_PRESENT=1
    MCP_PATH="$f"
    MCP_HASH=$(sha256sum "$f" 2>/dev/null | cut -d' ' -f1)
    MCP_MTIME=$(stat -c %Y "$f" 2>/dev/null || echo 0)
  fi
  return 0
}

# vLLM load: sustained zero of num_requests_running + num_requests_waiting
metric_sum() { # $1=metric-suffix $2=metrics text
  awk -v pat="^vllm:$1[ {]" '$0 ~ pat { s += $NF } END { printf "%d", s + 0 }' <<<"$2"
}
update_idle_run() {
  local g="$WATCH_STATE_DIR/global.json" cur m running waiting
  cur=$(st_get "$g" idle_run 0)
  VLLM_UP=0; VLLM_BUSY=0
  if m=$(curl -fsS --max-time 5 "$VLLM_URL/metrics" 2>/dev/null); then
    running=$(metric_sum num_requests_running "$m")
    waiting=$(metric_sum num_requests_waiting "$m")
    VLLM_BUSY=$(( running + waiting ))   # full-context KV slots the engine holds right now
    VLLM_UP=1
    if [[ "$running" == "0" && "$waiting" == "0" ]]; then cur=$((cur + 1)); else cur=0; fi
  else
    # LOCA-116 (option 3, operator decision 2026-12-16): a FAILED sample is
    # evidence of nothing — cur stays as it is: it neither increments nor
    # resets (Dec 13: a degraded metrics surface held idle_run at 0 for a
    # whole quiet Sunday). Only a confirmed busy sample resets; only a
    # confirmed zero-load sample ticks. Mirror: go/cmd/agenty/decide.go
    # updateIdleRun().
    :
  fi
  IDLE_RUN=$cur
  (( SIM_STATE )) && jq -n --argjson v "$cur" '{idle_run: $v}' > "$g.tmp" 2>/dev/null && mv -f "$g.tmp" "$g"
  return 0
}

# ------------------------------------------------------- resource guards
# mem_available_kb: system MemAvailable in KB (0 on failure).
mem_available_kb() { awk '/^MemAvailable:/ {print $2+0; exit}' /proc/meminfo; }

# live_claude_sessions: count distinct live tmux sessions that have a `claude`
# process in the pane's process tree (same detection as session_state). Used to
# cap the number of concurrent worker sessions (each can reach multi-GB).
live_claude_sessions() {
  local n=0 s pid
  while IFS= read -r s; do
    [[ -n "$s" ]] || continue
    pid=$(tmux list-panes -t "$s" -F '#{pane_pid}' 2>/dev/null | head -n 1)
    if [[ -n "$pid" ]] && pstree -p "$pid" 2>/dev/null | grep -qE '(^|[^A-Za-z0-9_])claude\('; then
      n=$((n + 1))
    fi
  done < <(tmux list-sessions -F '#{session_name}' 2>/dev/null)
  printf '%s' "$n"
}

# vllm_kv_cache_max_concurrency → the engine's own MEMORY-BOUND concurrency
# ceiling: how many FULL-context (max_model_len) requests fit in the KV cache
# before it is exhausted. This is the real OOM bound for concurrent worker
# sessions, and unlike --max-num-seqs (a hard cap the operator sets, which can
# sit far above what the memory can hold) it is what vLLM itself computes from
# the KV-cache capacity. It is exposed LIVE and deterministically on the
# Prometheus /metrics endpoint as the `kv_cache_max_concurrency` label of the
# `vllm:cache_config_info` gauge (== kv_cache_size_tokens / max_model_len), so
# no log parsing is needed. Prints the float (e.g. "3.27"); prints "" on
# failure (vLLM down, metric absent, old vLLM build). Always returns 0.
vllm_kv_cache_max_concurrency() {
  local m line val
  m=$(curl -fsS --max-time 5 "$VLLM_URL/metrics" 2>/dev/null) || m=""
  [[ -n "$m" ]] || { printf ''; return 0; }
  line=$(grep -m1 '^vllm:cache_config_info{' <<<"$m") || line=""
  val=$(grep -oE 'kv_cache_max_concurrency="[0-9]+(\.[0-9]+)?"' <<<"$line" 2>/dev/null \
        | grep -oE '[0-9]+(\.[0-9]+)?' | head -n 1) || val=""
  printf '%s' "$val"
  return 0
}

# ------------------------------------------------------- repo progress signal
# git_fingerprint $proj → "HEAD12|porcelain16", or empty when the dir is not a
# git repo (or has no commits yet). The autopark churn guard's progress
# signal: HEAD catches commits (merged work, branch moves), the porcelain
# digest catches uncommitted edits. Session artifacts are filtered out —
# HANDOFF.md and the .agenty-*/.local-claude-* markers (LOCA-14 transitional:
# old-name marker files still exist on disk) are what a deferring
# worker rewrites, and counting them as change would make every rotation look
# like progress, which is exactly the churn being measured.
git_fingerprint() { # $1=proj
  local head por
  head=$(git -C "$1" rev-parse HEAD 2>/dev/null) || { printf ''; return 0; }
  [[ -n "$head" ]] || { printf ''; return 0; }
  # LOCA-14 transitional read-filter: pre-rename sessions left .local-claude-* marker files on disk
  local fp_pat='(^|/)HANDOFF\.md$|\.(agenty|local-claude)-|(^|/)\.mcp/'  # LOCA-14 transitional read-filter
  por=$(git -C "$1" status --porcelain 2>/dev/null | grep -vE "$fp_pat" | sha256sum | cut -c1-16)
  printf '%s|%s' "${head:0:12}" "${por:-0000000000000000}"
  return 0
}

# ------------------------------------------------------- paca REST board check
# paca_api $path → GET with the same auth the paca MCP uses (build/api/client
# .js: X-API-Key + X-Agent-ID from mcp-keep.json); echoes the body on 2xx.
paca_api() { # $1=path (relative to WATCH_BOARD_API)
  [[ -n "${_PACA_KEY:-}" ]] || _PACA_KEY=$(jq -r '.mcpServers.paca.env.PACA_API_KEY // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  [[ -n "$_PACA_KEY" ]] || return 1
  [[ -n "${_PACA_AGENT:-}" ]] || _PACA_AGENT=$(jq -r '.mcpServers.paca.env.PACA_AGENT_ID // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  curl -fsS --max-time 8 -H "X-API-Key: $_PACA_KEY" ${_PACA_AGENT:+-H "X-Agent-ID: $_PACA_AGENT"} \
    "${WATCH_BOARD_API}${1}" 2>/dev/null || return 1
}

# paca_api_m $method $path [$json-body] — the writing sibling of paca_api
# (PATCH a task, POST a comment; same auth). The body, when given, is sent
# verbatim as application/json. Echoes the body on 2xx, rc!=0 otherwise.
paca_api_m() { # $1=method $2=path [$3=json-body]
  [[ -n "${_PACA_KEY:-}" ]] || _PACA_KEY=$(jq -r '.mcpServers.paca.env.PACA_API_KEY // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  [[ -n "$_PACA_KEY" ]] || return 1
  [[ -n "${_PACA_AGENT:-}" ]] || _PACA_AGENT=$(jq -r '.mcpServers.paca.env.PACA_AGENT_ID // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  if [[ -n "${3:-}" ]]; then
    curl -fsS --max-time 8 -X "$1" -H "X-API-Key: $_PACA_KEY" ${_PACA_AGENT:+-H "X-Agent-ID: $_PACA_AGENT"} \
      -H "Content-Type: application/json" --data-binary "$3" "${WATCH_BOARD_API}$2" 2>/dev/null || return 1
  else
    curl -fsS --max-time 8 -X "$1" -H "X-API-Key: $_PACA_KEY" ${_PACA_AGENT:+-H "X-Agent-ID: $_PACA_AGENT"} \
      "${WATCH_BOARD_API}$2" 2>/dev/null || return 1
  fi
}

# board_work $proj → echoes "work:.." / "empty:.." / "unknown:..", rc 0/1/2.
# work   = ANY sprint whose status != completed (walked newest-created-first —
#          the same scope as the worker prompt, which walks ALL non-completed
#          sprints newest-first and adopts even from an OLDER active sprint
#          while the newest one sits empty; backlog is never pulled) has >= 1
#          non-Epic task in a workable lane (category todo, or category
#          inprogress with a non-Blocked name — Blocked shares the inprogress
#          category here and is NOT a workable lane per the board rules).
# empty  = all sprint+lane queries SUCCEEDED and every workable lane of every
#          non-completed sprint is empty. Only then may the caller skip a
#          PULL spawn.
# unknown= any inability to decide (project unmapped, API down, auth error,
#          unexpected response shape). Callers MUST keep the old spawn
#          behavior — never treat an API failure as an empty board (the
#          vodoravno 2026-10-23 incident: a bogus statusId read returned an
#          empty page and the box concluded "queue exhausted" for days).
# NOTE (vodoravno 2026-11-01): the single-sprint version of this check only
# looked at the NEWEST non-completed sprint. A newer `planned` sprint with
# only Done/Backlog tasks then shadowed the older `active` sprint holding the
# Todo items, the check answered "empty", and PULL never spawned. The worker
# prompt (prompt-pull.md, multisprint update 2026-10-16) never had that
# restriction — this check must stay in lockstep with it.
# unmapped_skip $proj → rc 0 when a PULL spawn must be SKIPPED (LOCA-176,
# 2026-12-20): the board map exists (the operator opted into board-driven
# work) but the project is not in it — a spawned worker could never adopt or
# read a task (the pmaports 47-spawns-in-24h waste LOCA-174 surfaced).
# Fail-open stays for the OTHER unknowns: REST disabled (legacy mode) or the
# map file missing/corrupt — those are config errors, not a per-dir verdict
# (the vodoravno 2026-10-23 incident: an API failure must never read as "no
# work"). Mirror: go/cmd/agenty (unmappedSkip — same rule, same values).
unmapped_skip() { # $1=proj
  [[ "$WATCH_BOARD_REST" == "1" ]] || return 1
  [[ -f "$WATCH_BOARD_MAP" ]] || return 1
  # A corrupt (non-object) map is a config error — fail open like a missing file.
  jq -e 'type == "object"' "$WATCH_BOARD_MAP" >/dev/null 2>&1 || return 1
  local pid
  pid=$(jq -r --arg p "$1" '.[$p] // empty' "$WATCH_BOARD_MAP" 2>/dev/null)
  [[ -n "$pid" ]] && return 1   # mapped — normal flow
  return 0                     # unmapped (key absent or empty) — skip the PULL spawn
}

board_work() { # $1=proj
  local proj="$1" pid sp sps body n st epic ids tried=0
  [[ "$WATCH_BOARD_REST" == "1" ]] || { echo "unknown:disabled"; return 2; }
  [[ -f "$WATCH_BOARD_MAP" ]] || { echo "unknown:no-map-file"; return 2; }
  pid=$(jq -r --arg p "$proj" '.[$p] // empty' "$WATCH_BOARD_MAP" 2>/dev/null)
  [[ -n "$pid" ]] || { echo "unknown:unmapped"; return 2; }
  [[ -n "$WATCH_BOARD_API" ]] || WATCH_BOARD_API=$(jq -r '.mcpServers.paca.env.PACA_API_URL // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  [[ -n "$WATCH_BOARD_API" ]] || { echo "unknown:no-api-url"; return 2; }
  body=$(paca_api "/api/v1/projects/$pid/sprints") || { echo "unknown:sprints-http"; return 2; }
  jq -e '.success == true' <<<"$body" >/dev/null 2>&1 || { echo "unknown:sprints-shape"; return 2; }
  sps=$(jq -r '[.data.items[]? | select(.status != "completed")] | sort_by(.created_at) | reverse | .[].id' <<<"$body" 2>/dev/null)
  [[ -n "$sps" ]] || { echo "empty:no-active-sprint"; return 1; }   # worker prompt agrees: no active sprint = queue exhausted
  body=$(paca_api "/api/v1/projects/$pid/task-statuses") || { echo "unknown:statuses-http"; return 2; }
  ids=$(jq -r '[.data.items[]? | select((.category == "todo") or (.category == "inprogress" and ((.name | ascii_downcase) | test("blocked") | not)))] | .[].id' <<<"$body" 2>/dev/null)
  [[ -n "$ids" ]] || { echo "unknown:no-workable-lanes"; return 2; }
  epic=$(paca_api "/api/v1/projects/$pid/task-types" | jq -r '.data.items[]? | select((.name | ascii_downcase) == "epic") | .id' 2>/dev/null | head -n1)
  for sp in $sps; do
    for st in $ids; do
      body=$(paca_api "/api/v1/projects/$pid/tasks?sprint_id=$sp&status_id=$st&page_size=100") || { echo "unknown:tasks-http"; return 2; }
      jq -e '.success == true and (.data.items | type == "array")' <<<"$body" >/dev/null 2>&1 || { echo "unknown:tasks-shape"; return 2; }
      if [[ -n "$epic" ]]; then
        n=$(jq --arg e "$epic" '[.data.items[]? | select(.task_type_id != $e)] | length' <<<"$body" 2>/dev/null)
      else
        n=$(jq '.data.items | length' <<<"$body" 2>/dev/null)
      fi
      [[ "$n" =~ ^[0-9]+$ ]] || { echo "unknown:tasks-count"; return 2; }
      tried=$(( tried + 1 ))
      (( n > 0 )) && { echo "work:sprint=${sp:0:8} lane=$st n=$n"; return 0; }
    done
  done
  (( tried == 0 )) && { echo "unknown:no-lanes-queried"; return 2; }
  echo "empty:sprints=$(echo $sps | tr ' ' ',')"; return 1
}

# ------------------------------------------------------- autopark (churn guard)
# autopark_target $proj → echoes "pid<TAB>taskid<TAB>title<TAB>blocked_lane"
# when the board holds EXACTLY ONE non-Epic task in an In Progress lane across
# the project's non-completed sprints (the same newest-first walk as
# board_work). rc!=0 + empty output whenever the board cannot decide: guard
# disabled, project unmapped, API down, no Blocked/Todo lane, zero candidates
# or several (an ambiguous lane is never guessed — parking the wrong task is
# worse than not parking).
autopark_target() { # $1=proj
  local proj="$1" pid body sps inprog blocked epic sp body2 cnt tid title found=""
  [[ "$WATCH_BOARD_REST" == "1" ]] || return 1
  [[ -f "$WATCH_BOARD_MAP" ]] || return 1
  pid=$(jq -r --arg p "$proj" '.[$p] // empty' "$WATCH_BOARD_MAP" 2>/dev/null) || return 1
  [[ -n "$pid" ]] || return 1
  [[ -n "$WATCH_BOARD_API" ]] || WATCH_BOARD_API=$(jq -r '.mcpServers.paca.env.PACA_API_URL // empty' "$WATCH_BOARD_MCP_CFG" 2>/dev/null)
  [[ -n "$WATCH_BOARD_API" ]] || return 1
  body=$(paca_api "/api/v1/projects/$pid/task-statuses") || return 1
  jq -e '.success == true' <<<"$body" >/dev/null 2>&1 || return 1
  inprog=$(jq -r '[.data.items[]? | select(.category == "inprogress" and ((.name | ascii_downcase) | test("blocked") | not)) | .id] | .[0] // empty' <<<"$body" 2>/dev/null)
  blocked=$(jq -r '[.data.items[]? | select((.name | ascii_downcase) | test("blocked")) | .id] | .[0] // empty' <<<"$body" 2>/dev/null)
  [[ -n "$inprog" && -n "$blocked" ]] || return 1
  body=$(paca_api "/api/v1/projects/$pid/sprints") || return 1
  jq -e '.success == true' <<<"$body" >/dev/null 2>&1 || return 1
  sps=$(jq -r '[.data.items[]? | select(.status != "completed")] | sort_by(.created_at) | reverse | .[].id' <<<"$body" 2>/dev/null)
  [[ -n "$sps" ]] || return 1
  epic=$(paca_api "/api/v1/projects/$pid/task-types" | jq -r '.data.items[]? | select((.name | ascii_downcase) == "epic") | .id' 2>/dev/null | head -n1)
  for sp in $sps; do
    body2=$(paca_api "/api/v1/projects/$pid/tasks?sprint_id=$sp&status_id=$inprog&page_size=100") || return 1
    jq -e '.success == true and (.data.items | type == "array")' <<<"$body2" >/dev/null 2>&1 || return 1
    if [[ -n "$epic" ]]; then
      cnt=$(jq --arg e "$epic" '[.data.items[]? | select(.task_type_id != $e)] | length' <<<"$body2" 2>/dev/null)
      tid=$(jq -r --arg e "$epic" '[.data.items[]? | select(.task_type_id != $e)] | .[0].id // empty' <<<"$body2" 2>/dev/null)
    else
      cnt=$(jq '.data.items | length' <<<"$body2" 2>/dev/null)
      tid=$(jq -r '.data.items[0].id // empty' <<<"$body2" 2>/dev/null)
    fi
    [[ "$cnt" =~ ^[0-9]+$ ]] || return 1
    if (( cnt > 0 )); then
      (( cnt > 1 )) && return 1        # ambiguous lane — never guess which task to park
      [[ -n "$tid" ]] || return 1
      title=$(jq -r --arg t "$tid" '.data.items[]? | select(.id == $t) | .title // .name // ""' <<<"$body2" 2>/dev/null)
      found="$pid"$'\t'"$tid"$'\t'"$title"$'\t'"$blocked"
      break
    fi
  done
  [[ -n "$found" ]] || return 1
  printf '%s' "$found"
  return 0
}

# autopark_comment_body $line... → BlockNote content array (one paragraph per
# line), the shape POST .../tasks/<id>/activities/comments stores (verified
# against paca 0.15.0: paragraph blocks with id/props/content/children).
autopark_comment_body() {
  local line uid arr="[]"
  for line in "$@"; do
    uid=$(cat /proc/sys/kernel/random/uuid 2>/dev/null) \
      || uid=$(printf '%s' "$line$RANDOM" | sha256sum | cut -c1-32 | sed -E 's/(.{8})(.{4})(.{4})(.{4})(.{12}).*/\1-\2-\3-\4-\5/')
    arr=$(jq -c --argjson a "$arr" --arg t "$line" --arg id "$uid" \
      '$a + [{id:$id, type:"paragraph", props:{textColor:"default",textAlignment:"left",backgroundColor:"default"}, content:[{type:"text",text:$t,styles:{}}], children:[]}]' <<<"$arr") \
      || return 1
  done
  printf '%s' "$arr"
}

# autopark_try_park $proj $sf $streak — the guard's action: park the project's
# single In Progress task to Blocked (PATCH + one audit comment) and record the
# park in state (task, count for the doubling retry interval, valve deadline).
# rc 0 = parked (or would-park under DRY), rc!=0 = nothing done, caller keeps
# the streak so the next rotation retries. The comment is best-effort: a failed
# PATCH means no park at all (state untouched, retry next rotation); a failed
# comment still leaves the task parked (the log line is the fallback record).
autopark_try_park() { # $1=proj $2=sf $3=streak
  local proj="$1" sf="$2" streak="$3" base line pid tid title blocked secs count now next body cbody
  base=$(basename "$proj")
  if ! line=$(autopark_target "$proj"); then
    log "$base" "autopark: streak=$streak reached WATCH_AUTOPARK_STREAK=$WATCH_AUTOPARK_STREAK but the board could not identify exactly one In Progress task — NOT parking (guard retries next rotation)"
    return 1
  fi
  IFS=$'\t' read -r pid tid title blocked <<<"$line"
  now=$(date +%s)
  # Retry interval: WATCH_AUTOPARK_RETRY doubling per park OF THE SAME TASK
  # (autopark_last_task), capped at WATCH_AUTOPARK_RETRY_MAX.
  count=$(( $(st_get "$sf" autopark_count 0) + 1 ))
  [[ "$(st_get "$sf" autopark_last_task "")" == "$tid" ]] || count=1
  secs=$WATCH_AUTOPARK_RETRY
  if (( secs > 0 )); then
    local i=1
    while (( i < count )) && (( secs < WATCH_AUTOPARK_RETRY_MAX )); do
      secs=$(( secs * 2 )); (( secs > WATCH_AUTOPARK_RETRY_MAX )) && secs=$WATCH_AUTOPARK_RETRY_MAX
      i=$(( i + 1 ))
    done
    next=$(( now + secs ))
  else
    next=0   # valve disabled: parked stays parked until a human acts
  fi
  if (( DRY )); then
    log "$base" "autopark: would park task $tid ('$title') to the Blocked lane after $streak no-progress rotations (count=$count, auto-retry after ${secs}s) — dry run, no board writes"
    st_set "$sf" autopark_task "$tid"
    st_set "$sf" autopark_title "$title"
    st_set "$sf" autopark_at "$now"
    st_set "$sf" autopark_count "$count"
    st_set "$sf" autopark_last_task "$tid"
    st_set "$sf" autopark_next "$next"
    st_set "$sf" autopark_streak "0"
    return 0
  fi
  body=$(jq -cn --arg s "$blocked" '{status_id: $s}')
  if ! paca_api_m PATCH "/api/v1/projects/$pid/tasks/$tid" "$body"; then
    log "$base" "autopark: PATCH failed parking task $tid — NOT recording the park (guard retries next rotation)"
    return 1
  fi
  local retry_note
  if (( next > 0 )); then
    retry_note="It returns to Todo automatically after $(( next - now ))s when the retry window elapses (the interval doubles per park of the same task, capped at ${WATCH_AUTOPARK_RETRY_MAX}s) unless a worker completes it first."
  else
    retry_note="Auto-retry is DISABLED (WATCH_AUTOPARK_RETRY=0): it stays parked until a human returns it to a workable lane."
  fi
  cbody=$(autopark_comment_body \
    "Watcher autopark (churn guard): parked after $streak consecutive deferral rotations with no repo progress (git fingerprint unchanged since the last spawn)." \
    "The task leaves the In Progress lane, so the rotation loop ends and the rest of the board becomes adoptable again. $retry_note Knobs: WATCH_AUTOPARK_STREAK / WATCH_AUTOPARK_RETRY / WATCH_AUTOPARK_RETRY_MAX in watch.conf." \
    "Audit trail: this comment is the record of the automatic park. Incident pattern: agenty 2026-12-08 (LOCA-17 — 35 deferral rotations, zero progress).") \
    || cbody=""
  if [[ -n "$cbody" ]] && ! paca_api_m POST "/api/v1/projects/$pid/tasks/$tid/activities/comments" "$(jq -cn --argjson c "$cbody" '{content: $c}')"; then
    log "$base" "autopark: parked task $tid but the audit comment failed to post (non-fatal)"
  fi
  st_set "$sf" autopark_task "$tid"
  st_set "$sf" autopark_title "$title"
  st_set "$sf" autopark_at "$now"
  st_set "$sf" autopark_count "$count"
  st_set "$sf" autopark_last_task "$tid"
  st_set "$sf" autopark_next "$next"
  st_set "$sf" autopark_streak "0"
  log "$base" "autopark: parked task $tid ('$title') to the Blocked lane after $streak no-progress rotations (count=$count${next:+, auto-retry in $(( next - now ))s})"
  return 0
}

# autopark_valve $proj $sf now — the un-park half of the guard (Monitor B):
# when the retry window elapsed, PATCH the parked task back to the Todo lane so
# it is adoptable again (a false positive self-heals; a gated task gets another
# try). LOCA-237: the task may have MOVED while parked (a worker completed it,
# a human re-adopted it) — before the un-park PATCH the valve reads the task's
# current status and un-parks ONLY a task that is still in the Blocked lane; a
# task that moved on is left alone (park state cleared — the retry is moot).
# Clears the park state on success; on failure keeps it and retries next
# pass. No-op unless the state says a task is parked and WATCH_AUTOPARK_RETRY > 0.
autopark_valve() { # $1=proj $2=sf $3=now
  local proj="$1" sf="$2" now="$3" base ap_task ap_next ap_pid ap_body ap_statuses ap_lane ap_blocked ap_sprints ap_sps ap_sp ap_body2 ap_hit ap_found rc=0
  base=$(basename "$proj")
  ap_task=$(st_get "$sf" autopark_task "")
  ap_next=$(st_get "$sf" autopark_next 0)
  [[ "$ap_next" =~ ^[0-9]+$ ]] || ap_next=0
  (( WATCH_AUTOPARK_RETRY > 0 )) || return 0   # valve disabled by the operator
  [[ -n "$ap_task" && "$ap_next" -gt 0 && "$ap_next" -le "$now" ]] || return 0
  ap_pid=$(jq -r --arg p "$proj" '.[$p] // empty' "$WATCH_BOARD_MAP" 2>/dev/null) || ap_pid=""
  [[ -n "$ap_pid" ]] || { log "$base" "autopark valve: project unmapped — cannot return parked task $ap_task (will retry)"; return 1; }
  ap_statuses=$(paca_api "/api/v1/projects/$ap_pid/task-statuses") || { log "$base" "autopark valve: task-statuses unreadable — keeping task $ap_task parked (will retry)"; return 1; }
  ap_lane=$(jq -r '[.data.items[]? | select(.category == "todo") | .id] | .[0] // empty' <<<"$ap_statuses" 2>/dev/null)
  if [[ -z "$ap_lane" ]]; then
    log "$base" "autopark valve: no Todo lane found — keeping parked task $ap_task parked (will retry)"
    return 1
  fi
  # LOCA-237: the resurrection guard. The Blocked-lane derivation matches
  # autopark_target (first lane whose name contains "blocked"); the status
  # walk reuses board_work's proven read shape (sprint_id + status_id +
  # page_size) over the non-completed sprints, newest first. Any read failure
  # keeps the park and retries next pass — the valve never guesses a status.
  ap_blocked=$(jq -r '[.data.items[]? | select((.name | ascii_downcase) | test("blocked")) | .id] | .[0] // empty' <<<"$ap_statuses" 2>/dev/null)
  if [[ -z "$ap_blocked" ]]; then
    log "$base" "autopark valve: no Blocked lane found — keeping parked task $ap_task parked (will retry)"
    return 1
  fi
  ap_sprints=$(paca_api "/api/v1/projects/$ap_pid/sprints") || { log "$base" "autopark valve: Blocked-lane check failed for parked task $ap_task — keeping it parked (will retry)"; return 1; }
  jq -e '.success == true' <<<"$ap_sprints" >/dev/null 2>&1 || { log "$base" "autopark valve: Blocked-lane check failed for parked task $ap_task — keeping it parked (will retry)"; return 1; }
  ap_sps=$(jq -r '[.data.items[]? | select(.status != "completed")] | sort_by(.created_at) | reverse | .[].id' <<<"$ap_sprints" 2>/dev/null)
  ap_found=""
  for ap_sp in $ap_sps; do
    ap_body2=$(paca_api "/api/v1/projects/$ap_pid/tasks?sprint_id=$ap_sp&status_id=$ap_blocked&page_size=100") || { log "$base" "autopark valve: Blocked-lane check failed for parked task $ap_task — keeping it parked (will retry)"; return 1; }
    jq -e '.success == true and (.data.items | type == "array")' <<<"$ap_body2" >/dev/null 2>&1 || { log "$base" "autopark valve: Blocked-lane check failed for parked task $ap_task — keeping it parked (will retry)"; return 1; }
    ap_hit=$(jq -r --arg t "$ap_task" '[.data.items[]? | select(.id == $t)] | length' <<<"$ap_body2" 2>/dev/null)
    [[ "$ap_hit" =~ ^[0-9]+$ ]] || { log "$base" "autopark valve: Blocked-lane check failed for parked task $ap_task — keeping it parked (will retry)"; return 1; }
    (( ap_hit > 0 )) && { ap_found=1; break; }
  done
  if [[ -z "$ap_found" ]]; then
    # The task moved on while parked — leave it alone, and the rc==0 block
    # below clears the park record (the retry is moot).
    log "$base" "autopark valve: parked task $ap_task was not found in the Blocked lane — leaving it alone (no un-park)"
  elif (( DRY )); then
    log "$base" "autopark valve: would return parked task $ap_task to Todo (retry window elapsed)"
    rc=0
  else
    ap_body=$(jq -cn --arg s "$ap_lane" '{status_id: $s}')
    if paca_api_m PATCH "/api/v1/projects/$ap_pid/tasks/$ap_task" "$ap_body"; then
      log "$base" "autopark valve: returned parked task $ap_task to Todo — retry window elapsed (interval doubles per park, capped at ${WATCH_AUTOPARK_RETRY_MAX}s)"
    else
      log "$base" "autopark valve: PATCH failed returning $ap_task to Todo — keeping the park (will retry next pass)"
      rc=1
    fi
  fi
  if (( rc == 0 )); then
    st_set "$sf" autopark_task ""
    st_set "$sf" autopark_next 0
    st_set "$sf" autopark_title ""
  fi
  return $rc
}

# (needs_penpot removed 2026-12-07: the penpot MCP server left every config —
# Doop replaced it for design work — so the on-demand mount has nothing to
# mount. Watchers no longer scan tasks/handoffs for design keywords.)

# vllm_max_num_seqs → the engine's hard sequence cap (`--max-num-seqs`, the
# exact value it was started with). A genuine limit (never schedule more
# concurrent sequences than this), but NOT the OOM bound — kept only as a
# secondary ceiling. vLLM does not expose it on /metrics, so it is read from the
# running `vllm serve` process's command line (the container shares the host PID
# namespace). The discriminator is "which candidate process actually carries
# --max-num-seqs <int>", so incidental/self matches (a shell whose command line
# merely mentions 'vllm serve') are ignored. Prints the int; falls back to
# WATCH_MAX_SESSIONS_FALLBACK if it can't be determined.
vllm_max_num_seqs() {
  local p cmd n
  for p in $(pgrep -f 'vllm( |/)serve' 2>/dev/null); do
    cmd=$(tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null) || continue
    n=$(sed -nE 's/.*--max-num-seqs[ =]([0-9]+).*/\1/p' <<<"$cmd" | head -n 1)
    if [[ "$n" =~ ^[0-9]+$ && "$n" -gt 0 ]]; then
      printf '%s' "$n"; return 0
    fi
  done
  printf '%s' "${WATCH_MAX_SESSIONS_FALLBACK:-3}"
}

# compute_sess_cap → sets the globals VLLM_MAX_CONCURRENCY, VLLM_MAX_SEQS and
# SESS_CAP for this pass. SESS_CAP is the effective concurrent-session ceiling:
#   floor(kv_cache_max_concurrency)   — the memory-bound OOM ceiling (primary)
#   capped by max_num_seqs            — the hard engine limit (never exceed it)
#   capped by WATCH_MAX_SESSIONS      — an optional operator ceiling (lower only)
# Recomputed each pass so a vLLM restart with different memory/config is picked
# up. If the KV metric is unreadable (vLLM down / old build) the max_num_seqs
# fallback is used instead.
compute_sess_cap() {
  local conc seq raw v base ceil_note
  conc=$(vllm_kv_cache_max_concurrency)   # float, e.g. "3.27" ("" on failure)
  seq=$(vllm_max_num_seqs)                # int,   e.g. "8"    (fallback on failure)
  VLLM_MAX_CONCURRENCY="$conc"
  VLLM_MAX_SEQS="$seq"

  # Raw capability = the memory-bound KV ceiling when readable (floor the float:
  # 3.27 -> 3); otherwise the --max-num-seqs fallback.
  if [[ "$conc" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
    raw="${conc%%.*}"; [[ -z "$raw" ]] && raw=0
    base="vllm kv_cache_max_concurrency=${conc}, max_num_seqs=${seq}"
  else
    raw="$seq"
    base="vllm max_num_seqs=${seq} (kv concurrency unreadable, using fallback)"
  fi
  v="$raw"
  # Never run more concurrent sequences than the engine's hard cap allows.
  if [[ "$seq" =~ ^[0-9]+$ && "$seq" -gt 0 && "$seq" -lt "$v" ]]; then v="$seq"; fi
  # Operator hard ceiling (can only lower, never raise).
  ceil_note=""
  if [[ "$WATCH_MAX_SESSIONS" =~ ^[0-9]+$ && "$WATCH_MAX_SESSIONS" -gt 0 ]] \
     && [[ "$WATCH_MAX_SESSIONS" -lt "$v" ]]; then
    v="$WATCH_MAX_SESSIONS"
    ceil_note=", ceiling=${WATCH_MAX_SESSIONS}"
  fi
  (( v < 1 )) && v=1        # never a zero-session ceiling
  SESS_CAP="$v"

  # FREE_SLOT: is there KV headroom for ONE more full-context request? busy =
  # full-context requests the engine currently holds (VLLM_BUSY, from
  # update_idle_run). A parked idle REPL holds 0, so — unlike a raw live
  # session count — a lingering claude does NOT block a spawn. Requires a
  # readable /metrics (vLLM up). This is what lets the box actually use its full
  # concurrency: with SESS_CAP=2 a second project starts into the free slot
  # instead of waiting for the whole machine to be sustained-idle (which a busy
  # top session never allows, so the lower-priority project was starved).
  FREE_SLOT=0
  if [[ "${VLLM_UP:-0}" == "1" && "${VLLM_BUSY:-0}" =~ ^[0-9]+$ ]] \
     && (( VLLM_BUSY < SESS_CAP )); then
    FREE_SLOT=1
  fi

  # Log only when the effective cap changes (not every 20 s pass).
  if [[ "${_LAST_SESS_CAP:-}" != "$SESS_CAP" ]]; then
    log "*" "concurrency cap -> ${SESS_CAP} session(s) (${base}${ceil_note})"
    _LAST_SESS_CAP="$SESS_CAP"
  fi
  return 0
}

# ------------------------------------------------------- per-project priority
# project_priority <project-dir> → score (int). Higher = higher priority.
# WATCH_PRIORITY holds whitespace-separated "name=score" pairs; name is the
# project dir basename. Unlisted projects get WATCH_PRIORITY_DEFAULT.
project_priority() {
  local p="$1" name key score
  name=$(basename "$p" | tr -cd 'A-Za-z0-9_-'); [[ -n "$name" ]] || name="root"
  for kv in $WATCH_PRIORITY; do
    key="${kv%%=*}"; score="${kv#*=}"
    if [[ "$key" == "$name" && "$score" =~ ^[0-9]+$ ]]; then
      printf '%s' "$score"; return 0
    fi
  done
  printf '%s' "$WATCH_PRIORITY_DEFAULT"
  return 0
}

# Pre-scan (read-only): per-project session facts for the priority gate and
# preemption. Filled for EVERY discovered project before any pass_project runs,
# so the top-priority project's decision can see the lower-priority sessions.
declare -A SCAN_STATE=() SCAN_SESS=() SCAN_PRIO=() SCAN_EXT=() SCAN_ATTACHED=()
pre_scan_project() { # $1=project
  local proj="$1" marker sf sess started rec n
  session_state "$proj"; sess="$PROJ_SESS"
  SCAN_STATE["$proj"]="$SESS_STATE"
  SCAN_SESS["$proj"]="$sess"
  SCAN_PRIO["$proj"]="$(project_priority "$proj")"
  SCAN_EXT["$proj"]="0"; SCAN_ATTACHED["$proj"]="0"
  if [[ "$SESS_STATE" == "RUNNING" ]]; then
    n=$(tmux display -p -t "$sess" '#{session_attached}' 2>/dev/null)
    [[ "${n:-0}" == "1" ]] && SCAN_ATTACHED["$proj"]=1
    marker=$(marker_for_project "$proj")
    started=0; [[ -n "$marker" ]] && started=$(marker_started_epoch "$marker")
    sf=$(state_file_for "$proj")
    rec=$(st_get "$sf" spawned_marker_started "")
    # external ⇔ the watcher did not spawn THIS session (a human started it
    # via agenty): the marker's start epoch differs from the watcher's
    # own spawn record (or there is no record). External sessions are never
    # rotated, stuck/stall-reclaimed or preempted.
    [[ -n "$rec" && "$rec" == "$started" ]] || SCAN_EXT["$proj"]=1
  fi
  return 0
}

# preempt_check <top-project> — the top-priority project needs a slot and the
# box is FULL (no free KV slot, FREE_SLOT==0): if a LOWER-priority watcher-owned
# session is what fills the last slot, gently reclaim it (C-c → grace → kill,
# reusing WATCH_ROTATE_GRACE). Refuses outright when a manual/external/
# attached session is RUNNING (that — not the low-priority session — may be
# what is computing; wait for the manual session to finish instead).
preempt_check() { # $1=top project
  local top="$1" now q sf2 pg g
  now=$(date +%s)
  for q in "${!SCAN_STATE[@]}"; do
    [[ "$q" == "$top" ]] && continue
    if [[ "${SCAN_STATE["$q"]}" == "RUNNING" ]] \
       && { (( SCAN_EXT["$q"] )) || (( SCAN_ATTACHED["$q"] )); }; then
      return 0   # possibly a manual session computing — wait, don't kill
    fi
  done
  for q in "${!SCAN_STATE[@]}"; do
    [[ "$q" == "$top" ]] && continue
    [[ "${SCAN_STATE["$q"]}" == "RUNNING" ]] || continue
    (( SCAN_EXT["$q"] )) && continue
    # Never preempt a session that is NOT computing: it holds no KV (so it is
    # not what fills the slot) and killing it would lose in-flight context
    # that Monitor C could still recover. An idle-at-REPL session with a
    # quiet conversation is exactly that.
    if pane_idle "${SCAN_SESS["$q"]}" && conv_quiet "${q//\//-}" 5; then
      continue
    fi
    (( SCAN_PRIO["$q"] < SCAN_PRIO["$top"] )) || continue
    sf2=$(state_file_for "$q")
    g=$(st_get "$sf2" gentle_at 0)
    (( g != 0 )) && continue    # its own rotation is already in flight
    pg=$(st_get "$sf2" preempt_gentle_at 0)
    if (( pg == 0 )); then
      if (( DRY )); then
        log "$(basename "$q")" "preempt (for $(basename "$top"), prio ${SCAN_PRIO["$q"]}<${SCAN_PRIO["$top"]}): would C-c ${SCAN_SESS["$q"]}"
      else
        tmux send-keys -t "${SCAN_SESS["$q"]}" C-c 2>/dev/null || true
        log "$(basename "$top")" "preempt: C-c sent to ${SCAN_SESS["$q"]} ($(basename "$q"), prio ${SCAN_PRIO["$q"]}<${SCAN_PRIO["$top"]}) to free the slot"
      fi
      st_set "$sf2" preempt_gentle_at "$now"
      return 0
    elif (( now - pg >= WATCH_ROTATE_GRACE )); then
      if (( DRY )); then
        log "$(basename "$q")" "preempt (for $(basename "$top")): would kill ${SCAN_SESS["$q"]}"
      else
        tmux kill-session -t "${SCAN_SESS["$q"]}" 2>/dev/null || true
        log "$(basename "$top")" "preempt: killed ${SCAN_SESS["$q"]} ($(basename "$q"))) — slot freed for $(basename "$top")"
      fi
      st_set "$sf2" preempt_gentle_at "0"
      return 0
    fi
    return 0
  done
  return 0
}

# ------------------------------------------------------- discovery
discover_markers() {
  local d name path mp
  for d in $WATCH_SCAN_DIRS; do
    # LOCA-14 transitional: discover both the new and the pre-rename marker names.
    find "$d" -maxdepth 3 \( -name .agenty-session -o -name "${LEGACY_MARKER_PREFIX}session" \) 2>/dev/null
  done
  while IFS=$'\t' read -r name path; do
    mp=$(marker_path "$path" session)
    if [[ ( "$name" == "${LEGACY_SESSION_PREFIX}"* || "$name" == ag-* ) && -n "$path" && -n "$mp" ]]; then
      printf '%s\n' "$mp"
    fi
  done < <(tmux list-sessions -F $'#{session_name}\t#{session_path}' 2>/dev/null)
  return 0
}

# adopt_orphan_sessions — recovery for a live session whose project marker file
# was LOST. The marker is untracked; a repo dir that gets deleted and recreated
# (a rename/re-clone in place) loses it, and the pane's shell keeps the deleted
# inode as its cwd (readlink shows " (deleted)"). With no marker the project is
# invisible to discovery — the session just sits there, unmanaged (vodoravno
# 2026-11-27: the session worked fine from the recreated dir for two days while
# the watcher could not even see it).
#
# The pane's live cwd (readlink /proc/<pane_pid>/cwd, " (deleted)" stripped)
# plus the session name are the identification pair: a framework session is
# always named ag-<basename>-<md5(project)[0:8]> for its project path (or the
# pre-rename lc- form during the LOCA-25 transition), so a name match against
# the live path proves the session belongs to that project.
# The marker is then RESTORED (started= from tmux's session_created — the true
# spawn time, within seconds of the wrapper's own stamp — plus a restored=
# audit line). Restoring is repair of live bookkeeping the wrapper itself
# rewrites on every attach, not watcher decision state, so it runs in every
# pass INCLUDING --status: a sitting session must be visible in the decision
# table. Idempotent: existing markers are never touched; a path that does not
# exist again is left alone (logged) — there is no project to re-attach to.
adopt_orphan_sessions() {
  local sess p cwd derived legacy base h created
  local -A seenp=()
  while IFS= read -r sess; do
    # LOCA-25 transitional: both the new ag- and the pre-rename lc- prefix.
    [[ "$sess" == "${LEGACY_SESSION_PREFIX}"* || "$sess" == ag-* ]] || continue
    local pid
    pid=$(tmux list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | head -n 1)
    [[ -n "$pid" ]] || continue
    cwd=$(readlink "/proc/$pid/cwd" 2>/dev/null) || continue
    [[ -n "$cwd" ]] || continue
    p="${cwd% (deleted)}"
    [[ -d "$p" ]] || { log "*" "orphan session $sess: pane cwd '$cwd' no longer exists — nothing to re-attach; the session is unmanaged until a human handles it"; continue; }
    # LOCA-27 opt-in gate: never restore a marker for an unregistered folder
    # (this is the doop-incident path — recovery must not pull in folders
    # nobody opted in). Registered folders keep the full recovery.
    is_registered "$p" || continue
    [[ -n "${seenp["$p"]:-}" ]] && continue
    [[ -f "$p/.agenty-session" ]] && continue
    base=$(basename "$p" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base="root"
    h=$(printf '%s' "$p" | md5sum | cut -c1-8)
    derived="ag-${base}-${h}"
    legacy="${LEGACY_SESSION_PREFIX}${base}-${h}"
    [[ "$sess" == "$derived" || "$sess" == "$legacy" ]] || continue   # not a framework session for this path
    created=$(tmux display -p -t "$sess" '#{session_created}' 2>/dev/null)
    [[ "$created" =~ ^[0-9]+$ ]] || continue
    {
      printf 'session=%s\n' "$sess"
      printf 'project=%s\n' "$p"
      printf 'started=%s\n' "$(date -d "@$created" '+%Y-%m-%d %H:%M:%S' 2>/dev/null || date '+%Y-%m-%d %H:%M:%S')"
      printf 'restored=%s\n' "$(date '+%Y-%m-%d %H:%M:%S')"
    } > "$p/.agenty-session"
    seenp["$p"]=1
    log "*" "restored lost session marker for $p (session $sess alive, .agenty-session was gone — the repo dir was probably deleted/recreated)"
  done < <(tmux list-sessions -F '#{session_name}' 2>/dev/null)
  return 0
}

# ------------------------------------------------------- MCP settle wait
# Claude Code connects its stdio MCP servers ASYNCHRONOUSLY at process start
# (measured settle: ~0.65–0.7 s healthy; longer under memory pressure). A
# first prompt queued at process start (CLI argument) becomes the
# conversation's first request from the PRE-settle tool pool — builtins only,
# ZERO MCP tools (measured 2026-09-08 through a request-logging proxy: 3 tools
# on the arg-prompt turn 1 vs 155–184 once settled; a later TYPED user turn
# always carried the full set). The session then cannot call paca/playwright
# at all (a tool absent from the request cannot be retried) and idles until
# rotation — tasks picked up late or not at all. Fix: spawn with NO prompt,
# wait for the paca MCP log of this project to show "Successfully connected",
# then type the prompt into the REPL so turn 1 deterministically has the full
# toolset.
#
# Only paca is a gating requirement: it is the board API every prompt depends
# on; playwright settles in the same pass and is reported for
# information. Bounded wait (~20 s): on timeout we proceed anyway (degraded;
# the mcp-doctor --missing rotation defense then catches a missing tool pool).
# The -mmin -3 window can, in a narrow rotation race, match a previous
# session's successful log file; that false-positive is harmless (the new
# process still gets the prompt typed, and a truly unregistered pool is
# caught by mcp-doctor --missing in-session).
# paca_log_epoch <logfile> → epoch of the log file's OWN start. The filename is
# an ISO-UTC timestamp written when that session's paca connected, so it is
# stable per-session. A PREVIOUS session's log file is re-touched (mtime) when
# that session is killed, so mtime alone cannot tell the two apart — the old
# `-mmin -3` window false-positived on the just-killed session's log and let us
# "type the prompt" ~5 s into a brand-new (not-yet-ready) REPL.
paca_log_epoch() {
  local fn="${1%.jsonl}"   # YYYY-MM-DDTHH-MM-SS-MSZ
  date -d "${fn:0:10} ${fn:11:2}:${fn:14:2}:${fn:17:2} UTC" +%s 2>/dev/null || echo 0
}

mcp_wait_settled() { # $1=project $2=session $3=label
  local proj="$1" sess="$2" label="$3" cache esc i s newest fe on
  esc="${proj//\//-}"
  cache="$HOME/.cache/claude-cli-nodejs/$esc"
  # Only THIS session's paca log counts: the newest paca log whose embedded
  # start-time is >= this session's own start. Gate on the filename timestamp
  # (not mtime) so a rotation cannot pass on the previous session's log.
  local mk start_epoch=0
  mk=$(marker_for_project "$proj")
  [[ -n "$mk" ]] && start_epoch=$(marker_started_epoch "$mk")
  local paca_ok=0
  if [[ -d "$cache/mcp-logs-paca" ]]; then
    for i in $(seq 1 40); do   # ~20 s bound
      newest=$(ls -1 "$cache/mcp-logs-paca" 2>/dev/null | grep -E '\.jsonl$' | sort | tail -n 1)
      if [[ -n "$newest" ]]; then
        fe=$(paca_log_epoch "$newest")
        if (( fe >= start_epoch - 3 )) && grep -q 'Successfully connected' "$cache/mcp-logs-paca/$newest" 2>/dev/null; then
          paca_ok=1; break
        fi
      fi
      sleep 0.5
    done
  fi
  local others=""
  for s in playwright; do
    if [[ -d "$cache/mcp-logs-$s" ]]; then
      on=$(ls -1 "$cache/mcp-logs-$s" 2>/dev/null | grep -E '\.jsonl$' | sort | tail -n 1)
      if [[ -n "$on" ]] && (( $(paca_log_epoch "$on") >= start_epoch - 3 )) \
         && grep -q 'Successfully connected' "$cache/mcp-logs-$s/$on" 2>/dev/null; then
        others="$others $s"
      fi
    fi
  done
  if (( paca_ok )); then
    log "$(basename "$proj")" "spawn[$label] MCP settle: paca connected (this session's log, start>=session start)${others:+, also settled:$others} — safe to type the prompt"
  else
    log "$(basename "$proj")" "spawn[$label] MCP settle TIMEOUT (this session's paca log not 'Successfully connected' within ~20 s) — sending the prompt anyway; mcp-doctor --missing will rotate if the tool pool is missing"
  fi
  return 0
}

# REPL ready = the interactive idle-input footer is on screen. A fixed sleep
# after spawn is racy: under CPU contention (e.g. two sessions starting close
# together) the ink REPL may not yet be capturing keystrokes a few seconds in,
# so a bulk send-keys + Enter is dropped and the prompt is left sitting in the
# input box (the "empty session with copied text" state). Gate on the footer.
# tmux 3.4 rejects any single command argument longer than 16383 bytes with
# "command too long" (rc=1) — this limit applies to BOTH `send-keys -l` and
# `set-buffer`, so paste-buffer is not a way around it either. The worker
# prompts are ~17 KB flattened, so a single bulk send typed NOTHING at all
# (rc=1, "command too long") while the caller's `|| true` swallowed the error:
# every spawned session idled at an empty input box with 0 tokens until the
# stuck-session guard reclaimed it 10 minutes later. Send word-aligned chunks.
# Chunks are cut at spaces only, so a multibyte UTF-8 sequence can never be
# split even when the daemon runs under a C/POSIX locale (byte-based ${var:off:len}).
# ---------------------------------------------------------------------------
# tmux <= 3.4 rejects any command whose encoded form exceeds ~16 KiB with
# "command too long" (rc=1) -- and the budget shrinks as the target string
# grows (measured on tmux 3.4: a 16339 B payload is accepted against a 5-char
# target, the same payload is rejected against a 41-char target; two 9000 B
# arguments are also rejected, so it is the whole command that is capped).
# A flattened prompt is a single send-keys argument, so once the governed
# prompts grew past ~16 KB every spawn silently typed nothing (the call was
# wrapped in `|| true`), the worker sat at an empty input box, and the
# stuck-reclaim guard respawned it every ~10 minutes. Send word-aligned
# chunks with wide headroom instead of one oversized argument.
# ---------------------------------------------------------------------------
LC_SEND_CHUNK_MAX_BYTES=12000      # headroom under the ~16 KiB command cap
LC_SEND_CHUNK_MIN_BYTES=64
LC_SEND_CHUNK="${LC_SEND_CHUNK:-6000}"
if ! [[ "$LC_SEND_CHUNK" =~ ^[0-9]+$ ]] || (( LC_SEND_CHUNK < LC_SEND_CHUNK_MIN_BYTES )); then
  LC_SEND_CHUNK=$LC_SEND_CHUNK_MIN_BYTES
elif (( LC_SEND_CHUNK > LC_SEND_CHUNK_MAX_BYTES )); then
  LC_SEND_CHUNK=$LC_SEND_CHUNK_MAX_BYTES
fi
SEND_CHUNKS=0
_bytes_of() { printf '%s' "$1" | wc -c | tr -d ' '; }   # byte length (bash counts chars)

send_text_chunked() { # $1=tmux target  $2=text  -> rc 0 = everything sent
  local tgt="$1" txt="$2"
  local total=${#2} off=0 piece n=0 rc=0
  local win=$LC_SEND_CHUNK trimmed blen ascii=1
  local tgtname="${tgt%%:*}"; tgtname="${tgtname##*/}"
  SEND_CHUNKS=0
  (( total == 0 )) && return 0
  # bash slices by characters, tmux counts bytes: only re-measure per chunk
  # when the text holds multibyte characters (these prompts carry em-dashes).
  (( $(_bytes_of "$txt") == total )) && ascii=0
  while (( off < total )); do
    piece="${txt:off:win}"
    if (( off + win < total )); then
      trimmed="${piece% *}"                       # break at the last word boundary
      [[ -n "$trimmed" ]] && piece="$trimmed"
    fi
    (( ${#piece} == 0 )) && piece="${txt:off:win}"   # no space inside the window
    if (( ascii == 1 )); then
      blen=$(_bytes_of "$piece")
      while (( blen > LC_SEND_CHUNK_MAX_BYTES )); do
        piece="${piece:0:${#piece} * LC_SEND_CHUNK_MAX_BYTES / blen}"
        (( ${#piece} == 0 )) && break
        blen=$(_bytes_of "$piece")
      done
      if (( ${#piece} == 0 )); then
        log "$tgtname" "send_text_chunked: cannot shrink chunk at ${off}/${total} - giving up"
        rc=1; break
      fi
    fi
    # `--` is required: a chunk that happens to begin with a hyphen (e.g.
    # "-PskipMutation=false") is otherwise parsed by tmux as its own flags.
    if ! tmux send-keys -l -t "$tgt" -- "$piece" 2>/dev/null; then
      if (( win > LC_SEND_CHUNK_MIN_BYTES )); then
        win=$(( win / 2 )); (( win < LC_SEND_CHUNK_MIN_BYTES )) && win=$LC_SEND_CHUNK_MIN_BYTES
        log "$tgtname" "send_text_chunked: send rejected at ${off}/${total} (${#piece} chars) - halving chunk window to ${win}"
        continue
      fi
      log "$tgtname" "send_text_chunked: tmux send-keys FAILED at ${off}/${total} (${#piece} chars, window ${win}) - giving up"
      rc=1; break
    fi
    n=$((n + 1)); off=$((off + ${#piece}))
    (( off < total )) && sleep 0.03
  done
  SEND_CHUNKS=$n
  if (( rc == 0 )) && (( off != total )); then
    log "$tgtname" "send_text_chunked: stopped early at ${off}/${total} after $n chunks"
    rc=1
  fi
  return $rc
}
repl_ready() { # $1=session
  tmux capture-pane -p -t "$1" 2>/dev/null \
    | grep -qiE 'bypass permissions on|shift\+tab to cycle'
}

# pane_idle $session → rc 0 ⇔ the REPL is sitting at an EMPTY input box with NO
# live activity. The bottom pane lines are the fixed REPL layout:
#
#   <history>                task list / tool lines / code / text — and a
#                            PERSISTENT turn-completion summary line (since
#                            the 2026-12-30 observation): "✻ Cooked for 1m
#                            31s · done 12:11 AM" (✻ = e2 9c bb). It stays in
#                            history after the turn ends — a FINISHED-turn
#                            record, not live activity.
#   <turn line>              LIVE while the turn is active: the spinner line
#                            with "(5m 52s · ↓ N tok)" while the model
#                            generates, WITHOUT the timing while a tool is
#                            running (verified 2026-11-27; the glyph itself
#                            varies with the CLI version — a frozen ◻ was
#                            observed 2026-12-30)
#   <tokens line>            "134396 tokens" / "3% until auto-compact"
#   ──────────────────────────
#   ❯ <input box>            always exactly 4 lines from the bottom
#   ──────────────────────────
#   footer                   "⏵⏵ bypass permissions on · esc to interrupt"
#
# Live-activity markers, all observed in the bottom-16 window while working:
#   "✻"                     the turn line (generation AND tool-running phases)
#   "Compacting"            "* Compacting conversation… (45s)" — auto-compact
#   "Retrying"              API retry banners
#   "Running…"              the live tool status "⎿ Running…" (covers a tool
#                           whose output has pushed the "✻" line out of the
#                           window)
#
# INCIDENT 2026-12-30 (LOCA-263): the completion summary carries the SAME ✻
# glyph as the live turn line, so the whole-window marker grep read an
# idle-at-REPL session as "working" — forever: value-screener sat unrecovered
# for 2h23m while Monitor C skipped it in silence (the skip-reason logging
# that ships with LOCA-263 is the other half of that fix). Lines carrying
# the fixed-string "· done " token are FINISHED-turn summaries and are
# dropped from the marker scan; live lines never carry the token (live
# timing renders "(5m 52s · ↓ N tok)", never "· done "). The input-line
# check still sees the raw window.
#
# The empty input box is "❯" (e2 9d af) + a single NBSP (c2 a0); a box with
# typed text in it means a human is intervening, which must never read as idle
# (a multi-line draft likewise displaces the ❯ line and fails the check).
# All byte-based on purpose: the daemon runs under systemd with no locale, so
# regex character classes are not trustworthy for multibyte glyphs.
pane_idle() { # $1=session
  local c input rest scan
  c=$(tmux capture-pane -p -t "$1" 2>/dev/null | tail -n 16) || return 1
  [[ -n "$c" ]] || return 1
  input=$(printf '%s\n' "$c" | sed -n '14p')         # 3 lines from the bottom
  rest=$(printf '%s' "$input" | sed 's/^❯//')
  [[ -z "$rest" || "$rest" == $'\xc2\xa0' || "$rest" == " " || "$rest" == $'\xc2\xa0 ' ]] || return 1
  # LOCA-263: finished-turn completion summaries are not live activity —
  # drop them (fixed-string "· done ") before the marker scan.
  scan=$(printf '%s\n' "$c" | grep -vF '· done ')
  grep -qE '✻|Compacting|Retrying|Running…' <<<"$scan" && return 1
  return 0
}

# pane_work_in_flight $session → rc 0 ⇔ a DESCENDANT of the pane process is
# actively working (state R on-CPU or D in uninterruptible I/O). Catches the
# case pane_idle + conv_quiet cannot see: a background bash task / build /
# test suite running under the pane while the REPL sits at an empty input box
# (no ✻ line, no conversation writes). An idle session's whole tree is
# sleeping (S). One /proc sweep builds the parent→children map, then BFS.
pane_work_in_flight() { # $1=session
  local pane_pid p line st ppid q c
  pane_pid=$(tmux list-panes -t "$1" -F '#{pane_pid}' 2>/dev/null | head -n1)
  [[ -n "$pane_pid" ]] || return 1
  local -A kids_of=() state_of=()
  for p in /proc/[0-9]*; do
    p=${p#/proc/}
    line=$(head -n1 "/proc/$p/stat" 2>/dev/null) || continue
    [[ "$line" == *"("*")"* ]] || continue
    line=${line##*) }                       # strip "pid (comm) " — comm may hold spaces
    read -r st ppid _ <<< "$line" || continue
    [[ "$ppid" =~ ^[0-9]+$ ]] || continue
    kids_of[$ppid]+=" $p"
    state_of[$p]="$st"
  done
  local -a queue=("$pane_pid")
  local -A seen=()
  while ((${#queue[@]})); do
    q="${queue[0]}"; queue=("${queue[@]:1}")
    [[ -n "${seen[$q]:-}" ]] && continue
    seen[$q]=1
    [[ "${state_of[$q]:-S}" == "R" || "${state_of[$q]:-S}" == "D" ]] && return 0
    for c in ${kids_of[$q]:-}; do queue+=("$c"); done
  done
  return 1
}

# SUPERSEDED by conv_prompt_fresh (below) — the "newest file" check
# false-positives on the just-killed previous session's conversation file
# (same static prompt prefix; mtime re-touched by its exit write). Kept for
# reference/rollback only; not called from the spawn path anymore.
# True if the newest conversation file for a project already contains a real
# user message that starts with the given one-line prompt prefix.
claude_prompt_submitted() { # $1=proj-esc $2=prompt(one-line)
  local esc="$1" prompt="$2"
  [[ -n "$prompt" ]] || return 1
  python3 - "$esc" "${prompt:0:60}" <<'PY' 2>/dev/null
import json, glob, os, sys
esc, prefix = sys.argv[1], sys.argv[2]
d = os.path.expanduser("~/.claude/projects/" + esc)
files = sorted(glob.glob(d + "/*.jsonl"), key=os.path.getmtime)
if not files or not prefix:
    sys.exit(1)
newest = files[-1]
for line in open(newest, encoding="utf-8", errors="replace"):
    try:
        o = json.loads(line)
    except Exception:
        continue
    if o.get("type") == "user":
        c = o.get("message", {}).get("content")
        if isinstance(c, str) and c.strip() and c.startswith(prefix):
            sys.exit(0)
sys.exit(1)
PY
}

# SUPERSEDED by conv_dir_fresh (below) — the "newest file" check was blinded
# by the just-killed previous session's conversation file (which HAS user
# messages), so the stuck-guard never fired. Kept for reference/rollback only;
# not called from Monitor A anymore.
# True if the newest conversation file for a project has ANY real user message.
claude_has_user_message() { # $1=proj-esc
  local esc="$1"
  python3 - "$esc" <<'PY' 2>/dev/null
import json, glob, os, sys
esc = sys.argv[1]
d = os.path.expanduser("~/.claude/projects/" + esc)
files = sorted(glob.glob(d + "/*.jsonl"), key=os.path.getmtime)
if not files:
    sys.exit(1)
newest = files[-1]
for line in open(newest, encoding="utf-8", errors="replace"):
    try:
        o = json.loads(line)
    except Exception:
        continue
    if o.get("type") == "user":
        c = o.get("message", {}).get("content")
        if isinstance(c, str) and c.strip():
            sys.exit(0)
sys.exit(1)
PY
}

# --- session-scoped conversation verification --------------------------------
# Why these exist: "newest conversation file for the project" is NOT a reliable
# "did THIS session submit the prompt" check. A fresh claude session creates its
# JSONL only when it first logs a message — a session whose first Enter was
# dropped creates NO file — while the just-KILLED previous session's file is
# re-touched (mtime) by its exit write at kill time, making it the "newest".
# With the static per-project prompt (same first 60 chars across spawns) that
# then satisfies the prefix check: a false "typed + VERIFIED" and a disarmed
# stuck-guard (both observed 2026-09-20: vodoravno 2026-09-19 08:48, zasmeni
# 2026-09-20 14:07 — 30 h / 29 min stuck with the prompt in the input box).
# The fix mirrors the paca_log_epoch one for MCP logs: judge files relative to
# a per-spawn baseline (size+mtime of the .jsonl set) and/or recency.

# Fingerprint the project conversation dir: "<size> <name>" lines, sorted.
# A killed session's exit write GROWS its file (appended entry), and this
# session's first logged message either grows a file or creates a new one —
# so a baseline taken at spawn (after the previous session's exit write)
# changes only when THIS session logs conversation. Size is an exact integer
# in both find and python, so the keys match format-for-format.
conv_dir_fingerprint() { # $1=proj-esc
  local esc="$1" d
  d="$HOME/.claude/projects/$esc"
  [[ -d "$d" ]] || { printf ''; return 0; }
  find "$d" -maxdepth 1 -name '*.jsonl' -printf '%s %f\n' 2>/dev/null | sort
  return 0
}

# True if a user message starting with $2 (one-line prompt prefix) exists in a
# conversation file FRESH since the $3 baseline — one the baseline does not
# contain, or that changed (size or mtime) after it. $2="" skips the prefix
# check (any real user message counts). Fresh means the message line itself
# carries a timestamp no older than WATCH_VERIFY_FRESH_WINDOW (default 120 s)
# — a second line of defense: even if the fingerprint cannot be taken, the
# previous session's message (hours old) cannot pass.
# Since claude 2.1.337 the recorded message is the typed prompt WRAPPED in
# <pasted_content> tags, so the prefix match strips the wrapper header and
# compares whitespace-normalised (LOCA-11, 2026-12-07).
conv_prompt_fresh() { # $1=proj-esc $2=prompt $3=baseline
  local esc="$1" prompt="$2" base="$3"
  python3 - "$esc" "${prompt:0:60}" "$base" "${WATCH_VERIFY_FRESH_WINDOW:-120}" <<'PY' 2>/dev/null
import json, glob, os, sys
esc, prefix, base, win = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4] or 120)

def prompt_matches(c, prefix):
    # claude >= 2.1.337 records pasted input wrapped (LOCA-11, 2026-12-07 —
    # every watcher spawn reported "not confirmed submitted" because the raw
    # prefix never sat at position 0 anymore, and attempts 2/3 then re-typed
    # the whole prompt into the already-working REPL):
    #   "\n\n<pasted_content id=\"…\">\n<typed text>\n</pasted_content …>"
    # Strip a leading wrapper tag, compare whitespace-normalised on both
    # sides (the typed prompt is newline-folded by the watcher while the
    # recorded copy may re-wrap), and accept the prefix leading the message
    # or appearing within its first 200 normalised chars (slack for wrapper
    # headers longer than the observed ~30).
    if not prefix:
        return True
    s = c.lstrip()
    if s.startswith("<pasted_content"):
        end = s.find(">")
        if end >= 0:
            s = s[end + 1:]
    p = " ".join(prefix.split())
    s = " ".join(s.split())
    return s.startswith(p) or p in s[:200]

d = os.path.expanduser("~/.claude/projects/" + esc)
files = sorted(glob.glob(d + "/*.jsonl"), key=os.path.getmtime)
if not files:
    sys.exit(1)
base = set(base.split())
now = __import__("time").time()
for f in files:
    # key format must match conv_dir_fingerprint: "<size> <name>"
    key = "%s %s" % (os.path.getsize(f), os.path.basename(f))
    fresh = key not in base
    if not fresh:
        try:
            fresh = os.path.getmtime(f) > now - win
        except OSError:
            fresh = False
    if not fresh:
        continue
    for line in open(f, encoding="utf-8", errors="replace"):
        try:
            o = json.loads(line)
        except Exception:
            continue
        if o.get("type") != "user":
            continue
        c = o.get("message", {}).get("content")
        if isinstance(c, str) and c.strip() and prompt_matches(c, prefix):
            import datetime
            ts = o.get("timestamp")
            if not ts:
                sys.exit(0)
            try:
                t = datetime.datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()
            except Exception:
                continue
            if now - t <= win:
                sys.exit(0)
sys.exit(1)
PY
}

# True if the project conversation dir changed relative to the $2 baseline
# (a new .jsonl appeared, or one grew / was rewritten) — i.e. this session
# actually logged conversation activity. Used by the stuck-session guard.
conv_dir_fresh() { # $1=proj-esc $2=baseline
  local esc="$1" base="$2"
  [[ -n "$base" ]] || return 0   # no baseline — cannot judge, fail open
  [[ "$(conv_dir_fingerprint "$esc")" != "$base" ]]
}

# conv_quiet $proj-esc $minutes → rc 0 ⇔ NO conversation activity for
# >= $minutes minutes (the NEWEST .jsonl in the project's conversation dir was
# last touched more than $minutes ago). claude appends an entry per message /
# tool result, so a genuinely working session is always fresh. The one false-
# quiet case — a LONG-running tool (a 30-min build writes no entries while it
# runs) — is covered by the pane check: a running tool keeps the live status
# line on screen, so pane_idle fails first. No conversation files at all also
# counts as quiet (the did-work baseline check then keeps Monitor C from
# firing; the stuck guard owns the "prompt never submitted" case).
conv_quiet() { # $1=proj-esc $2=minutes
  local esc="$1" min="$2" newest now mt
  newest=$(find "$HOME/.claude/projects/$esc" -maxdepth 1 -name '*.jsonl' -printf '%T@\n' 2>/dev/null | sort -n | tail -n 1)
  [[ -n "$newest" ]] || return 0
  now=$(date +%s)
  mt="${newest%%.*}"
  (( now - mt >= min * 60 ))
}

# write_recovery_handoff $proj $sess $last-activity-epoch — the previous
# session died mid-turn WITHOUT leaving a HANDOFF.md. Reconstruct one from
# what the watcher can see: the conversation log tail (last assistant texts),
# the pane's task list at interruption, and git state. Written atomically to
# $proj/HANDOFF.md so the replacement session (CONTINUE prompt) reads it and
# continues from there instead of starting blank. The file is explicitly
# marked watcher-written: the CONTINUE prompt tells the session to verify the
# handoff against ground truth (git/board) anyway, ground truth wins.
write_recovery_handoff() { # $1=proj $2=sess $3=last-activity-epoch
  local proj="$1" sess="$2" act="$3" esc newest last_asst last_user tasks branch status log5 tmp act_ts
  esc="${proj//\//-}"
  newest=$(find "$HOME/.claude/projects/$esc" -maxdepth 1 -name '*.jsonl' -printf '%T@ %p\n' 2>/dev/null | sort -n | tail -n 1 | cut -d' ' -f2-)
  last_asst=""
  if [[ -n "$newest" ]]; then
    # last 2 substantial assistant text blocks (what it was doing, last words)
    last_asst=$(jq -rs '[.[] | select(.type=="assistant") | .message.content[]? | select(.type=="text") | select((.text|length) > 20) | .text] | .[-2:] | join("\n---\n")' "$newest" 2>/dev/null | tail -c 2500)
  fi
  last_user=""
  if [[ -n "$newest" ]]; then
    # last real user message (skip tool_result payloads; content may be a string)
    last_user=$(jq -rs '[.[] | select(.type=="user") | (.message.content | if type=="string" then . else [ .[]? | select(.type=="text") | .text ] end) | select(length > 10) | .] | last // ""' "$newest" 2>/dev/null | tail -c 800)
  fi
  tasks=$(tmux capture-pane -p -t "$sess" 2>/dev/null | grep -aE 'tasks? done|✔|⏳|✳|◼|◻' | tail -n 12 | sed 's/^[[:space:]]*//')
  branch=$(git -C "$proj" branch --show-current 2>/dev/null)
  status=$(git -C "$proj" status --short 2>/dev/null | head -n 30)
  log5=$(git -C "$proj" log --oneline -5 2>/dev/null)
  act_ts="unknown"
  [[ "$act" =~ ^[0-9]+$ ]] && act_ts=$(date -d "@$act" '+%F %T' 2>/dev/null || echo "unknown")
  tmp=$(mktemp "$proj/.HANDOFF.md.XXXXXX") || { log "$(basename "$proj")" "recovery handoff: mktemp failed — NOT written"; return 1; }
  {
    echo "# HANDOFF — recovery after interrupted session (written by the watcher)"
    echo
    echo "> This handoff was NOT written by the previous session — it died mid-turn"
    echo "> without leaving one. It was reconstructed by the agenty watcher on"
    echo "> $(date '+%F %T') from the conversation log, the task list and git state."
    echo "> Verify everything below against ground truth before acting; ground truth wins."
    echo
    echo "## Previous session"
    echo "- session: \`$sess\` — interrupted (idle at the empty REPL, no conversation activity since $act_ts, no handoff/done marker)"
    if [[ -n "$newest" ]]; then
      echo "- conversation log: \`$newest\` (read its TAIL if you need the exact state of the in-flight work)"
    fi
    echo
    if [[ -n "$last_asst" ]]; then
      echo "## Last words of the previous session (assistant text, verbatim)"
      echo
      echo "$last_asst"
      echo
    fi
    if [[ -n "$last_user" ]]; then
      echo "## Last user message in that session"
      echo
      echo "$last_user"
      echo
    fi
    if [[ -n "$tasks" ]]; then
      echo "## Task list at interruption (pane capture)"
      echo
      echo '```'
      echo "$tasks"
      echo '```'
      echo
    fi
    echo "## Git state at recovery time"
    echo "- branch: \`${branch:-detached/unknown}\`"
    echo "- git status:"
    if [[ -n "$status" ]]; then
      echo '```'
      echo "$status"
      echo '```'
    else
      echo "(clean working tree)"
    fi
    echo
    echo "- recent commits:"
    if [[ -n "$log5" ]]; then
      echo '```'
      echo "$log5"
      echo '```'
    else
      echo "(no commits / not a git repo)"
    fi
    echo
    echo "## Instructions"
    echo "1. Verify the repo state above against ground truth (git status, git log, the Paca board). If they disagree, ground truth wins — note the discrepancy in your first task comment."
    echo "2. Resume the IN-FLIGHT task(s) from the task list above; do NOT redo the done ones."
    echo "3. If the previous session left a half-finished operation (uncommitted work, a stale background build, a branch mid-rework), check and repair it before continuing."
    echo "4. Update this HANDOFF.md as you make progress (standard protocol)."
  } > "$tmp"
  mv -f "$tmp" "$proj/HANDOFF.md"
  log "$(basename "$proj")" "recovery HANDOFF.md written ($(wc -c < "$proj/HANDOFF.md") bytes; conv=$(basename "${newest:-none}") branch=${branch:-?} status-lines=$(grep -c '' <<<"${status:-}"))"
  return 0
}

# ------------------------------------------------------- spawn (always through agenty)
GLOBAL_SPAWNED=0
# LOCA-174: the agent's exit code as seen in the pane, "" when the pane shows
# no exit marker. The wrapper prints "[agenty] <bin> exited with code N" and
# parks the pane at a close-read prompt when the agent process dies — the pane
# does NOT vanish (attach-if-alive would attach the next spawn to it).
# Detecting the marker before typing anything is the difference between a
# diagnosis and 30 minutes of no-op spins (pmaports streak=45, 2026-12-19..20).
pane_agent_exit_code() { # $1=tmux target → echoes the exit code, "" if none
  tmux capture-pane -p -t "$1" 2>/dev/null \
    | grep -oE 'exited with code [0-9]+' | head -1 | awk '{print $NF}'
}

do_spawn() { # $1=project $2=prompt-file $3=label $4=state-file
  local proj="$1" pf="$2" label="$3" sf="$4" now out rc=0 new_sess baseline
  local args=()
  now=$(date +%s)
  # --- resource guards: protect the box from OOM under spawn churn ----------
  # (a) system RAM: if MemAvailable is below the threshold, don't pile on another
  #     multi-GB session right now; pace the retry via last_spawn_at (300s).
  # (b) concurrency: cap the number of live claude sessions across all projects.
  # Either skip sets GLOBAL_SPAWNED so no project spawns this pass (box-wide).
  local avail
  avail=$(mem_available_kb)
  if [[ "$avail" =~ ^[0-9]+$ && "$avail" -lt "$WATCH_MIN_FREE_MEM_KB" ]]; then
    log "$(basename "$proj")" "spawn[$label] SKIPPED (mem guard): MemAvailable ${avail}KB < ${WATCH_MIN_FREE_MEM_KB}KB"
    st_set "$sf" last_spawn_at "$now"
    GLOBAL_SPAWNED=1
    return 0
  fi
  # (b) concurrency: the per-project QUIET GATE (pass_project; WATCH_PRIORITY /
  # WATCH_TOP_IDLE_SAMPLES / WATCH_IDLE_SAMPLES) replaced this old box-wide
  # live-session-count guard. The count could not tell a COMPUTING manual
  # session from an IDLE REPL one (a parked claude holds no KV, but blocked
  # every spawn forever under cap=1). vLLM-quiet (num_requests_running +
  # num_requests_waiting == 0 for N samples) is the real "nobody is
  # computing" signal and is enforced per-priority BEFORE this call.
  [[ -n "$WATCH_NEW_SESSION_MODE" ]] && args+=("$WATCH_NEW_SESSION_MODE")
  log "$(basename "$proj")" "spawn[$label] via $AGENTY_BIN ${WATCH_NEW_SESSION_MODE:-interactive} prompt=$(basename "$pf")"
  if (( DRY )); then
    log "$(basename "$proj")" "spawn[$label] (dry) — not started"
  else
    # The prompt is NOT a CLI argument in interactive mode: see mcp_wait_settled —
    # an arg-queued prompt becomes turn 1 from the pre-MCP-settle tool pool
    # (no MCP tools; the session idles and tasks are picked up late or never).
    # Headless mode (-p) has no REPL to type into and keeps the arg behavior.
    local prompt_args=()
    # LOCA-41: render {{TOOLS.<category>}} placeholders from the adapters
    # registry at consumption time (byte-parity with Go toolsRenderPrompt —
    # fixture K). Warnings are logged, never fail the spawn. The headless arg
    # keeps the old $(cat "$pf") semantics: ALL trailing newlines stripped.
    if [[ -n "$WATCH_NEW_SESSION_MODE" ]]; then
      tools_render_file "$pf"
      [[ -n "$TOOLS_RENDER_WARN" ]] && log "$(basename "$proj")" "prompt render: $TOOLS_RENDER_WARN"
      local pr="$TOOLS_RENDER_OUT"
      while [[ "$pr" == *$'\n' ]]; do pr="${pr%$'\n'}"; done
      prompt_args+=("$pr")
    fi
    # Close the lock fd (9) for the child: the tmux server it starts is long-lived
    # and outlives the daemon — an INHERITED lock fd would keep the flock held
    # forever after the daemon dies, and every restart would then fail with
    # "another watcher is already running" (crash-loop root cause, VODO-130 review).
    # LC_WORKER=1: marks the session as watcher-spawned (diagnostics; the lean
    # tool trim now applies to ALL lean sessions — see agenty's trim block).
    out=$( (cd "$proj" && 9>&- env LC_WORKER=1 "$AGENTY_BIN" "${args[@]}" "${prompt_args[@]}" 2>&1) ) || rc=$?
    if (( rc != 0 )); then
      # Failed spawn: no session was created — do NOT set spawned_at (that
      # would trip the no-op backoff); only the spawn cooldown paces retries.
      log "$(basename "$proj")" "spawn[$label] FAILED (rc=$rc) — retrying next cooldown :: $(head -c 200 <<<"$out" | tr '\n' ' ')"
      st_set "$sf" last_spawn_at "$now"
      GLOBAL_SPAWNED=1
      return 0
    fi
    new_sess=$(marker_field "$(marker_for_project "$proj")" session)
    # Record WHICH session this spawn produced (its marker start epoch). A
    # later RUNNING session whose marker start differs is EXTERNAL (a human
    # started it via agenty) and is never rotated/preempted by the
    # watcher (see pre_scan_project).
    st_set "$sf" spawned_marker_started "$(marker_started_epoch "$(marker_for_project "$proj")")"
    log "$(basename "$proj")" "spawn[$label] rc=$rc session=${new_sess:-?} :: $(head -c 200 <<<"$out" | tr '\n' ' ')"
    if [[ -z "$WATCH_NEW_SESSION_MODE" && -n "$new_sess" ]] && tmux has-session -t "$new_sess" 2>/dev/null; then
      # Baseline the conversation dir NOW (the previous session — killed in an
      # earlier rotation stage — has already written its exit entry, so its
      # file is stable; this session has not logged anything yet). Submission
      # verification and the stuck-guard must only count files that change
      # AFTER this baseline: judging by "newest file" false-positives on the
      # just-killed sibling's file (re-touched by its exit write; same static
      # prompt prefix), which left sessions idling with the prompt in the
      # input box (vodoravno 2026-09-19 08:48 for 30 h, zasmeni 2026-09-20
      # 14:07 for 29 min, both found only after an external kill).
      local proj_esc_b="${proj//\//-}"
      baseline=$(conv_dir_fingerprint "$proj_esc_b")
      st_set "$sf" conv_baseline "$baseline"
      # interactive mode: a project dir claude has never seen shows a
      # "trust this folder" menu before the REPL starts — accept it.
      # LOCA-174: the menu's DEFAULT highlight is "No, exit" — a bare Enter
      # selects it and the agent dies before the REPL/MCP/conv-log exist.
      # Navigate down to "Yes, I trust this folder" first, then Enter.
      sleep 5
      if tmux capture-pane -p -t "$new_sess" 2>/dev/null | grep -q "trust this folder"; then
        tmux send-keys -t "$new_sess" Down 2>/dev/null || true
        sleep 0.3
        tmux send-keys -t "$new_sess" Enter 2>/dev/null || true
        log "$(basename "$proj")" "spawn[$label] folder-trust menu: selected 'Yes, I trust this folder' (LOCA-174: a bare Enter takes the highlighted 'No, exit')"
      fi
      # Wait for THIS session's MCP servers to settle (see mcp_wait_settled):
      # the typed turn 1 deterministically carries the full toolset (paca/
      # playwright included).
      mcp_wait_settled "$proj" "$new_sess" "$label"
      # Wait for the REPL to actually be ready to accept a typed message (the
      # idle input footer is on screen). A fixed sleep is racy under CPU
      # contention — the prompt can be dropped and left sitting in the input box.
      local ready=0 k
      for k in $(seq 1 60); do   # ~30 s bound
        if repl_ready "$new_sess"; then ready=1; break; fi
        tmux has-session -t "$new_sess" 2>/dev/null || break
        sleep 0.5
      done
      if (( ready )); then
        log "$(basename "$proj")" "spawn[$label] REPL ready (idle input footer present)"
      else
        log "$(basename "$proj")" "spawn[$label] REPL not confirmed ready within ~30 s — typing anyway (verify+retry below is the safety net)"
      fi
      # Type the prompt. Newlines folded to spaces so the whole prompt enters the
      # input box as one message; a single trailing Enter submits it. LOCA-41:
      # placeholders are rendered BEFORE flattening (byte-parity with Go —
      # fixture K), so the flattened char count reflects the rendered text.
      local prompt_one
      tools_render_file "$pf"
      [[ -n "$TOOLS_RENDER_WARN" ]] && log "$(basename "$proj")" "spawn[$label] prompt render: $TOOLS_RENDER_WARN"
      prompt_one="${TOOLS_RENDER_OUT//$'\n'/ }"
      prompt_one="${prompt_one//$'\r'/ }"
      prompt_one="${prompt_one//$'\t'/ }"
      log "$(basename "$proj")" "spawn[$label] prompt flattened to ${#prompt_one} chars from $pf (tmux ~16 KiB command cap → chunked at ${LC_SEND_CHUNK} B, max ${LC_SEND_CHUNK_MAX_BYTES} B)"
      # Verify the prompt was actually SUBMITTED — SESSION-SCOPED
      # (conv_prompt_fresh vs the $baseline fingerprint): only a user message
      # in a conversation file that did not exist / did not change before
      # typing counts, plus a fresh timestamp on the message itself. The old
      # "newest file with the prompt prefix" check false-positived on the
      # just-killed previous session's file (re-touched by its exit write;
      # same static prompt prefix) and logged "typed + VERIFIED" while the
      # prompt sat un-submitted in the input box.
      # Enter is a SEPARATE step after the paste: the idle footer can be on
      # screen while the REPL input handler is not yet attached (MCP settle,
      # model probe), and a back-to-back bulk paste + Enter gets the Enter
      # dropped. Re-confirm the footer before sending Enter; if the REPL got
      # busy (footer gone) wait for it to come back first.
      local sub_ok=0 sub_busy=0 sub_dead=0 attempt j k last_send_ok=1 exit_code
      for attempt in 1 2 3; do
        # LOCA-174: the agent may already be gone when the spawn starts (a
        # trust-menu "No, exit", a crash, an engine failure) — its exit marker
        # is on the pane, and typing into it means typing into the wrapper's
        # close-read prompt (whose Enter then closes the pane). Diagnose, kill
        # the dead pane (attach-if-alive would attach the next spawn to it),
        # and stop: no retry can help a dead agent.
        exit_code=$(pane_agent_exit_code "$new_sess")
        if [[ -n "$exit_code" ]]; then
          log "$(basename "$proj")" "spawn[$label] agent process exited (code $exit_code) before the prompt was submitted — no REPL to type into; dead pane killed, no further submission attempts (LOCA-174)"
          tmux kill-session -t "$new_sess" 2>/dev/null || true
          sub_dead=1
          break
        fi
        if [[ $attempt -eq 1 ]]; then
          if send_text_chunked "$new_sess" "$prompt_one"; then
            last_send_ok=1
          else
            last_send_ok=0
            log "$(basename "$proj")" "spawn[$label] attempt 1: chunked send incomplete (${SEND_CHUNKS} chunks, ${#prompt_one} B) — will clear and retype, not re-Enter"
          fi
        elif [[ $attempt -eq 2 ]]; then
          if (( last_send_ok )); then
            # text fully in the box but the Enter was dropped — just re-Enter
            :
          else
            # A chunk was lost mid-send, so the box holds a TRUNCATED prompt:
            # re-Entering would submit half a prompt. Clear and retype instead.
            tmux send-keys -t "$new_sess" C-u 2>/dev/null || true
            sleep 0.3
            if send_text_chunked "$new_sess" "$prompt_one"; then last_send_ok=1; else last_send_ok=0; fi
          fi
        else
          # still not submitted — clear the line and retype from scratch
          tmux send-keys -t "$new_sess" C-u 2>/dev/null || true
          sleep 0.3
          if send_text_chunked "$new_sess" "$prompt_one"; then last_send_ok=1; else last_send_ok=0; fi
        fi
        k=0
        while (( k < 20 )); do   # ~10 s bound per attempt
          repl_ready "$new_sess" && break
          tmux has-session -t "$new_sess" 2>/dev/null || break
          k=$((k + 1)); sleep 0.5
        done
        tmux send-keys -t "$new_sess" Enter 2>/dev/null || true
        for j in $(seq 1 30); do   # ~15 s bound per attempt
          conv_prompt_fresh "$proj_esc_b" "$prompt_one" "$baseline" && { sub_ok=1; break; }
          sleep 0.5
        done
        (( sub_ok )) && break
        # LOCA-11 busy-REPL guard: the verify window expired but the REPL is
        # NOT at its idle footer — a turn is RUNNING, so the Enter was
        # received and the prompt submitted; C-u + re-type would queue a
        # duplicate copy into the already-working session (2026-12-07: the
        # wrapper regression made this fire on every spawn, queueing up to
        # two duplicate prompts per worker). Stop here instead — the
        # stuck-session guard watches real progress from now on. An idle
        # REPL (footer on screen) means Enter was dropped: retry as before.
        if ! repl_ready "$new_sess" && tmux has-session -t "$new_sess" 2>/dev/null; then
          sub_busy=1
          log "$(basename "$proj")" "spawn[$label] submission check inconclusive but the REPL is BUSY (turn running) — treating the prompt as submitted, not re-typing into a working session (duplicate-prompt guard, LOCA-11)"
          break
        fi
        log "$(basename "$proj")" "spawn[$label] prompt not yet submitted (attempt $attempt/3) — retrying"
      done
      if (( sub_ok )); then
        log "$(basename "$proj")" "spawn[$label] typed + VERIFIED $(wc -c < "$pf")B prompt into $new_sess (submitted, session-scoped check)"
      elif (( sub_dead )); then
        # LOCA-174: the distinct agent-exit diagnosis is already logged —
        # never the "idling at the input box" ERROR for a dead agent.
        :
      elif (( ! sub_busy )); then
        log "$(basename "$proj")" "spawn[$label] ERROR: prompt not confirmed submitted after 3 attempts — session may be idling at the input box; the stuck-session guard (Monitor A) will reclaim it"
      fi
    fi
  fi
  st_set "$sf" last_spawn_at "$now"
  st_set "$sf" spawned_at "$now"
  st_set "$sf" hash_at_spawn "$H_HASH"
  # Autopark churn guard: the repo-progress baseline for THIS session (HEAD +
  # filtered porcelain at spawn time). The handoff rotation compares against
  # it: unchanged → the session deferred without doing repo work.
  st_set "$sf" git_base "$(git_fingerprint "$proj")"
  GLOBAL_SPAWNED=1
  return 0
}

# ------------------------------------------------------- per-project pass
declare -A NEXT_ACTION=() D_STATE=() D_SESS=() D_HANDOFF=() D_NEXT=()

pass_project() {
  local proj="$1" base sf now st sess marker started prev_hash consumed
  local hash_at_spawn noop_streak backoff_until last_spawn_at rotated_at gentle_at
  local stable fresh attached spawned_at
  local prev_done_hash consumed_done done_rotated_at done_gentle_at
  local done_stable done_fresh handoff_trigger done_trigger
  local fd_note=""                     # "SUSPECT fast done-marker …" when flagged this pass (status-table prefix)
  local prev_mcp_hash consumed_mcp mcp_rotated_at mcp_gentle_at
  local mcp_stable mcp_fresh mcp_trigger

  base=$(basename "$proj")
  local pause_f; pause_f=$(marker_path "$proj" watch-pause)
  if [[ -n "$pause_f" ]]; then
    NEXT_ACTION["$proj"]="paused (pause file present)"
    D_STATE["$proj"]="PAUSED"; D_SESS["$proj"]="-"
    session_state "$proj"; D_SESS["$proj"]="$PROJ_SESS"
    D_HANDOFF["$proj"]="-"
    D_NEXT["$proj"]="${NEXT_ACTION["$proj"]}"
    return 0
  fi

  session_state "$proj"; st="$SESS_STATE"; sess="$PROJ_SESS"
  handoff_info "$proj"
  done_info "$proj"
  mcp_stale_info "$proj"
  sf=$(state_file_for "$proj"); ensure_state "$sf" "$proj"

  marker=$(marker_for_project "$proj")
  started=0; [[ -n "$marker" ]] && started=$(marker_started_epoch "$marker")

  # --- slot-aware spawn gate -----------------------------------------------
  # is_top ⇔ this project holds the highest priority among the projects
  # discovered this pass (pre-scan). The gate = a FREE KV slot (busy < SESS_CAP).
  # Priority ordering gives the top project the free slot first (one-per-pass);
  # a parked idle REPL holds no KV (busy=0) so it never blocks a spawn.
  local is_top=0 GATE_IDLE="$WATCH_IDLE_SAMPLES" gate_ok=1 gate_why="" maxp q
  if (( ${#SCAN_PRIO[@]} > 0 )); then
    maxp=0
    for q in "${!SCAN_PRIO[@]}"; do (( ${SCAN_PRIO["$q"]} > maxp )) && maxp=${SCAN_PRIO["$q"]}; done
    (( $(project_priority "$proj") == maxp )) && is_top=1
  fi
  # Slot-aware spawn gate (replaces the old per-priority "sustained-idle" gate):
  # a new session needs a FREE KV slot (headroom under SESS_CAP, the OOM bound).
  # busy = full-context requests the engine holds now; a parked idle REPL holds
  # 0, so a lingering claude does not block a spawn (a raw session count would).
  # With SESS_CAP=2 a second project starts into the free slot immediately — the
  # old gate waited for WATCH_IDLE_SAMPLES sustained-idle (200 s), which a busy
  # top session never allows, so the lower-priority project was starved and never
  # auto-started (e.g. value-screener after a restart). Priority ordering above
  # still hands the top project the free slot first (one-per-pass).
  if (( FREE_SLOT == 0 )); then gate_ok=0; gate_why="no free slot (busy ${VLLM_BUSY:-?}/${SESS_CAP:-?})"; fi
  # LOCA-40: an unresolved required tools category gates NEW spawns exactly
  # like a full box (kills and rotations are unaffected). INACTIVE (no
  # tools.json) never overrides — backward compatibility. Mirror of go decide.go.
  if (( TOOLS_ACTIVE )) && [[ -n "$TOOLS_REFUSAL" ]]; then gate_ok=0; gate_why="$TOOLS_REFUSAL"; fi
  # Refusal transition bookkeeping: log + state write happen ONLY on a 0→1 /
  # 1→0 edge and ONLY while the config is active, so a resolved install never
  # sees a tools_refused field at all and a stable refusal never spams the
  # log. Mirror of go decide.go (parity contract).
  local prev_refused
  if (( TOOLS_ACTIVE )); then
    if [[ -n "$TOOLS_REFUSAL" ]]; then
      prev_refused=$(st_get "$sf" tools_refused "")
      if [[ "$prev_refused" != "1" ]]; then
        log "$base" "SPAWN REFUSED: $TOOLS_REFUSAL — see: agenty tools check"
        st_set "$sf" tools_refused "1"
      fi
    elif [[ "$(st_get "$sf" tools_refused "")" == "1" ]]; then
      log "$base" "spawn refusal cleared — required tool category resolves again (agenty tools list)"
      st_set "$sf" tools_refused "0"
    fi
  fi
  local external=${SCAN_EXT["$proj"]:-0}

  now=$(date +%s)
  prev_hash=$(st_get "$sf" prev_handoff_hash "")
  consumed=$(st_get "$sf" consumed_hash "")
  hash_at_spawn=$(st_get "$sf" hash_at_spawn "")
  noop_streak=$(st_get "$sf" noop_streak 0)
  backoff_until=$(st_get "$sf" backoff_until 0)
  last_spawn_at=$(st_get "$sf" last_spawn_at 0)
  rotated_at=$(st_get "$sf" rotated_at 0)
  gentle_at=$(st_get "$sf" gentle_at 0)
  prev_done_hash=$(st_get "$sf" prev_done_hash "")
  consumed_done=$(st_get "$sf" consumed_done_hash "")
  done_rotated_at=$(st_get "$sf" done_rotated_at 0)
  done_gentle_at=$(st_get "$sf" done_gentle_at 0)
  prev_mcp_hash=$(st_get "$sf" prev_mcp_hash "")
  consumed_mcp=$(st_get "$sf" consumed_mcp_hash "")
  mcp_rotated_at=$(st_get "$sf" mcp_rotated_at 0)
  mcp_gentle_at=$(st_get "$sf" mcp_gentle_at 0)

  stable=0;  [[ -n "$H_HASH" && "$H_HASH" == "$prev_hash" ]] && stable=1
  fresh=0;   (( H_PRESENT == 1 && started > 0 && H_MTIME > started )) && fresh=1
  done_stable=0;  [[ -n "$DONE_HASH" && "$DONE_HASH" == "$prev_done_hash" ]] && done_stable=1
  done_fresh=0;   (( DONE_PRESENT == 1 && started > 0 && DONE_MTIME > started )) && done_fresh=1
  mcp_stable=0;  [[ -n "$MCP_HASH" && "$MCP_HASH" == "$prev_mcp_hash" ]] && mcp_stable=1
  mcp_fresh=0;   (( MCP_PRESENT == 1 && started > 0 && MCP_MTIME > started )) && mcp_fresh=1
  attached=0
  if [[ -n "$sess" ]] && tmux has-session -t "$sess" 2>/dev/null; then
    # "human at the wheel" = the session has >=1 attached terminal client.
    # The previous call `tmux list-attached-clients` is NOT a real tmux
    # command (it errors to empty), so this guard was dead and attached was
    # always 0 — the rotation could run with a human attached. #{session_attached}
    # is the stable primitive: prints "1" if any client is attached, else "0".
    local n_attached
    n_attached=$(tmux display -p -t "$sess" '#{session_attached}' 2>/dev/null)
    [[ "${n_attached:-0}" == "1" ]] && attached=1
  fi

  D_STATE["$proj"]="$st"
  D_SESS["$proj"]="${sess:--}"
  if (( H_PRESENT == 1 )); then
    D_HANDOFF["$proj"]="${H_HASH:0:8} age=$(((now - H_MTIME) / 60))m stable=$stable fresh=$fresh"
  else
    D_HANDOFF["$proj"]="-"
  fi
  if (( DONE_PRESENT == 1 )); then
    D_HANDOFF["$proj"]+=" done=${DONE_HASH:0:8} dstable=$done_stable dfresh=$done_fresh"
  fi
  if (( MCP_PRESENT == 1 )); then
    D_HANDOFF["$proj"]+=" mcp=${MCP_HASH:0:8} mstable=$mcp_stable mfresh=$mcp_fresh"
  fi
  # The autopark valve's pending task, so --status shows a guard-parked board
  # without anyone opening the Paca UI.
  local ap_parked; ap_parked=$(st_get "$sf" autopark_task "")
  [[ -n "$ap_parked" ]] && D_HANDOFF["$proj"]+=" parked=$ap_parked(next=$(st_get "$sf" autopark_next 0))"

  # ------------------------------------------------ Monitor A — RUNNING
  # A2 (done rotation) reuses the same stop machinery (C-c → grace → kill)
  # for a fresh/stable/unconsumed .agenty-done marker, but restarts
  # with the PULL prompt (nothing to continue — the board must be re-checked)
  # and is rate-limited by WATCH_DONE_COOLDOWN (churn guard). A pending
  # handoff C-c (gentle_at) takes priority; the done machine never starts
  # while one is in flight.
  if [[ "$st" == "RUNNING" ]]; then
    # External (manually started) sessions are exempt from ALL rotations: the
    # human's session writes HANDOFF.md during normal git flow too, and the
    # old attached-only guard could not see a DETACHED manual session — it
    # would have C-c'd and killed it on a fresh handoff.
    handoff_trigger=0; done_trigger=0; mcp_trigger=0
    (( external == 0 )) && (( H_PRESENT == 1 && fresh == 1 && stable == 1 )) && [[ "$H_HASH" != "$consumed" ]] && handoff_trigger=1
    (( external == 0 )) && (( DONE_PRESENT == 1 && done_fresh == 1 && done_stable == 1 )) && [[ "$DONE_HASH" != "$consumed_done" ]] && done_trigger=1
    # mcp-stale: rotate with the CONTINUE prompt so a fresh process reconnects
    # MCP and resumes the in-flight task. Lower priority than handoff/done (a
    # handoff already implies a CONTINUE rotation, which reconnects MCP anyway).
    (( external == 0 )) && (( MCP_PRESENT == 1 && mcp_fresh == 1 && mcp_stable == 1 )) && [[ -n "$MCP_HASH" && "$MCP_HASH" != "$consumed_mcp" ]] && mcp_trigger=1

    # ------------------------------------------------ Monitor C — interrupted
    # session auto-recovery (2026-11-27). A worker session can die MID-TURN — a
    # tool call fails, an API error hits, the model aborts — and sit back at an
    # EMPTY input box with no marker left behind: "interrupted, awaiting manual
    # intervention". The stuck/stall guards never see it (it DID work, so its
    # conversation dir is fresh against the spawn baseline) and the
    # marker-triggered rotations have nothing to trigger on, so without this
    # monitor the session would hold its project forever and the watcher would
    # keep looking for a live session that is neither working nor dying.
    #
    # Detection (all must hold): pane_idle — empty input box, no live status
    # line (a working, tool-running or COMPACTING session never matches);
    # conv_quiet — no conversation entry for WATCH_INTERRUPT_MIN minutes
    # (claude appends per message/tool result, so real work is always fresh);
    # !pane_work_in_flight — no descendant of the pane process in R/D state
    # (a background build/test leaves the REPL looking idle while the tree is
    # busy — the false-quiet case); did-work — the conversation dir changed
    # since THIS session's spawn baseline (a session that never worked is a
    # broken-spawn artifact — the stuck guard's territory, where
    # reclaim+respawn is right); and no pending marker trigger (handoff/done/
    # mcp rotations are the CORRECT recovery for those cases — a marker is the
    # session declaring what to do next, which is not "interrupted"). Skipped
    # while a human is attached (they are already intervening) and for
    # external sessions.
    #
    # Recovery (automatic, no human step): write a recovery HANDOFF.md
    # (reconstructed from the conversation log tail, the pane task list and
    # git state — so the replacement does not start blank), then kill the dead
    # session. The marker is written BEFORE the kill on purpose: if the kill
    # fails (or this pass dies mid-way), the next pass sees a RUNNING session
    # with a fresh unconsumed handoff and the standard Monitor A rotation
    # completes the recovery. Once the session is gone, Monitor B spawns the
    # replacement with the CONTINUE prompt when a free KV slot exists.
    local int_idle=0 recovered_now=0 int_reason="" conv_base_c="" int_prev=""
    if (( ${WATCH_INTERRUPT_MIN:-0} > 0 && external == 0 )); then
      # LOCA-263 (2026-12-30 incident): every in-scope skip records its
      # reason — state key int_skip, logged to watch.log only when the
      # reason CHANGES (the 20 s poll must not flood, and the state file
      # survives restarts, so a restarted watcher does not re-log the same
      # skip). The incident's session was skipped for 2h23m with no trace
      # at all. Out of scope, never logged: the monitor disarmed
      # (WATCH_INTERRUPT_MIN=0 — deliberate config) and external sessions
      # (not the watcher's to recover).
      if (( attached == 1 )); then
        int_reason="attached"
      elif ! pane_idle "$sess"; then
        int_reason="pane-not-idle"
      elif ! conv_quiet "${proj//\//-}" "$WATCH_INTERRUPT_MIN"; then
        int_reason="conversation-active"
      elif pane_work_in_flight "$sess"; then
        int_reason="work-in-flight"
      else
        # did_work: the conversation dir changed since THIS session's spawn
        # baseline
        conv_base_c=$(st_get "$sf" conv_baseline "")
        if [[ -z "$conv_base_c" ]]; then
          int_reason="no-baseline"
        elif ! conv_dir_fresh "${proj//\//-}" "$conv_base_c"; then
          int_reason="no-work-since-baseline"
        elif (( handoff_trigger == 1 || done_trigger == 1 || mcp_trigger == 1 )); then
          int_reason="rotation-pending"
        fi
      fi
      if [[ -n "$int_reason" ]]; then
        int_prev=$(st_get "$sf" int_skip "")
        if [[ "$int_prev" != "$int_reason" ]]; then
          log "$base" "INTERRUPTED-check skip $sess: $int_reason"
        fi
        st_set "$sf" int_skip "$int_reason"
      else
        int_idle=1
      fi
    fi
    if (( int_idle == 1 )); then
      # int_reason=="" already proved: pane idle, conversation quiet, no work
      # in flight, did-work since the spawn baseline, no pending marker
      # trigger — the recovery path.
      local act_epoch
      act_epoch=$(find "$HOME/.claude/projects/${proj//\//-}" -maxdepth 1 -name '*.jsonl' -printf '%T@\n' 2>/dev/null | sort -n | tail -n 1 | cut -d. -f1)
      # LOCA-263: recovery invalidates the skip reason — clear it (only when
      # set; a clean run never creates the key).
      int_prev=$(st_get "$sf" int_skip "")
      [[ -n "$int_prev" ]] && st_set "$sf" int_skip ""
      if (( DRY )); then
        D_STATE["$proj"]="RECOVERING"
        NEXT_ACTION["$proj"]="would RECOVER interrupted session $sess: write recovery HANDOFF.md + kill + respawn CONTINUE when a slot is free (idle at REPL, no work >${WATCH_INTERRUPT_MIN}m, no marker)"
      else
        write_recovery_handoff "$proj" "$sess" "${act_epoch:-0}"
        recovered_now=1
        log "$base" "INTERRUPTED session detected + auto-recovered: $sess idle at REPL, no work for >${WATCH_INTERRUPT_MIN}m, no marker — recovery HANDOFF.md written, killing the dead session; the next pass spawns CONTINUE when a free slot exists"
        tmux kill-session -t "$sess" 2>/dev/null || true
        D_STATE["$proj"]="RECOVERING"
        NEXT_ACTION["$proj"]="interrupted session killed — recovery handoff written; CONTINUE spawn pending (free KV slot / one-per-pass)"
      fi
    fi

    # Stuck-session guard (highest priority — a stuck session has no markers,
    # so the triggers above are all 0 anyway): RUNNING but the project
    # conversation dir has NOT changed since this session's spawn baseline
    # for > WATCH_STUCK_MIN → the first prompt was typed into the input box
    # but never submitted (Enter dropped) — a fresh session creates/logs its
    # conversation only once a message is submitted. It will never leave a
    # handoff/done/mcp marker, so normal rotation never fires and it idles
    # until a human touches it. Reclaim it: kill + respawn. The baseline check
    # is SESSION-SCOPED (conv_dir_fresh): the previous "newest file has a
    # user message" check was blinded by the just-killed previous session's
    # file (same static prompt; mtime re-touched by its exit write) and never
    # fired (vodoravno 2026-09-19 08:48, stuck 30 h; zasmeni 2026-09-20 14:07,
    # stuck 29 min). Not armed for the first WATCH_STUCK_MIN after spawn (a
    # fresh session legitimately has no user message while the prompt is being
    # typed/verified). Skipped while a human is attached
    # (WATCH_ALLOW_ATTACHED_ROTATION).
    stuck_trigger=0
    if (( attached == 0 && external == 0 )) && (( started > 0 )) && (( now - started > WATCH_STUCK_MIN * 60 )); then
      local proj_esc_st="${proj//\//-}" conv_base
      conv_base=$(st_get "$sf" conv_baseline "")
      if ! conv_dir_fresh "$proj_esc_st" "$conv_base"; then
        stuck_trigger=1
      fi
    fi

    # Recovered this pass (Monitor C wrote the recovery handoff and killed the
    # session) → the rest of the RUNNING action chain is moot: the session is
    # dead, the triggers above were all 0 by detection, and Monitor B spawns
    # the CONTINUE replacement next pass. The hash bookkeeping at the end of
    # the pass still runs (it seeds the recovery handoff's "stable" state).
    if (( recovered_now == 1 )); then
      :   # recovered — Monitor C set NEXT_ACTION above
    elif (( stuck_trigger == 1 )); then
      if (( DRY )); then
        NEXT_ACTION["$proj"]="stuck (prompt never submitted >${WATCH_STUCK_MIN}m) — would reclaim $sess + respawn PULL"
      else
        tmux kill-session -t "$sess" 2>/dev/null || true
        log "$base" "reclaimed stuck session $sess (RUNNING but no prompt submitted for >${WATCH_STUCK_MIN}m)"
        st_set "$sf" rotated_at "$now"
        if (( gate_ok )); then
          # LOCA-176: the reclaim (kill) still happens — the stuck session is
          # dead weight either way — but an unmapped dir must not get a PULL
          # respawn: it could never do board work, and the
          # reclaim→respawn→stuck loop is the waste itself.
          if unmapped_skip "$proj"; then
            log "$base" "PULL respawn SKIPPED (no board mapping) — session reclaimed, nothing to respawn into"
            NEXT_ACTION["$proj"]="reclaimed stuck session — PULL skipped (no board mapping)"
          else
            do_spawn "$proj" "$PROMPT_PULL_FILE" "stuck-reclaim" "$sf"
            NEXT_ACTION["$proj"]="reclaimed stuck session → respawn PULL"
          fi
        else
          NEXT_ACTION["$proj"]="reclaimed stuck session — PULL pending (${gate_why})"
        fi
      fi
    elif (( handoff_trigger == 1 )); then
      if (( attached == 1 && WATCH_ALLOW_ATTACHED_ROTATION == 0 )); then
        NEXT_ACTION["$proj"]="handoff ready but session attached — skipped (human at the wheel)"
      elif (( now - rotated_at < WATCH_ROTATE_COOLDOWN )); then
        NEXT_ACTION["$proj"]="rotate pending (cooldown ${WATCH_ROTATE_COOLDOWN}s)"
      elif (( gentle_at == 0 )); then
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would C-c $sess (hard kill after ${WATCH_ROTATE_GRACE}s grace)"
        else
          tmux send-keys -t "$sess" C-c 2>/dev/null || true
          log "$base" "gentle stop: C-c sent to $sess (handoff=${H_HASH:0:8})"
          NEXT_ACTION["$proj"]="C-c sent — waiting for exit"
        fi
        st_set "$sf" gentle_at "$now"   # dry runs mirror state so stages advance
      elif (( now - gentle_at < WATCH_ROTATE_GRACE )); then
        NEXT_ACTION["$proj"]="waiting for exit (grace $((WATCH_ROTATE_GRACE - (now - gentle_at)))s)"
      else
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would kill $sess + spawn CONTINUE (handoff=${H_HASH:0:8})"
        else
          tmux kill-session -t "$sess" 2>/dev/null || true
          log "$base" "killed $sess (handoff left: ${H_HASH:0:8})"
        fi
        st_set "$sf" consumed_hash "$H_HASH"
        st_set "$sf" rotated_at "$now"
        st_set "$sf" gentle_at "0"
        # --- autopark churn guard: count this deferral rotation ---------------
        # A handoff rotation with NO repo progress since the last spawn is one
        # more deferral of the same gate. WATCH_AUTOPARK_STREAK of those in a
        # row → park the In Progress task (Blocked) so the loop ends; the
        # rotation itself still proceeds (the replacement session reads the
        # board and adopts the next workable task). Any progress clears the
        # streak; a missing baseline (first rotation after a pre-guard install,
        # non-git dir) counts as no evidence either way → streak resets.
        local ap_fp ap_base ap_streak
        ap_fp=$(git_fingerprint "$proj")
        ap_base=$(st_get "$sf" git_base "")
        ap_streak=$(st_get "$sf" autopark_streak 0)
        [[ "$ap_streak" =~ ^[0-9]+$ ]] || ap_streak=0
        if [[ -n "$ap_base" && "$ap_fp" == "$ap_base" ]]; then
          ap_streak=$(( ap_streak + 1 ))
          st_set "$sf" autopark_streak "$ap_streak"
          if (( WATCH_AUTOPARK_STREAK > 0 && ap_streak >= WATCH_AUTOPARK_STREAK \
                 && attached == 0 && external == 0 )); then
            autopark_try_park "$proj" "$sf" "$ap_streak" || true
          fi
        else
          if (( ap_streak > 0 )); then
            log "$base" "repo progress since the last spawn — autopark streak cleared (was $ap_streak)"
          fi
          st_set "$sf" autopark_streak "0"
        fi
        if (( gate_ok )); then
          do_spawn "$proj" "$PROMPT_CONTINUE_FILE" "rotate" "$sf"
          NEXT_ACTION["$proj"]="rotated → CONTINUE"
        else
          # killed but the quiet gate is closed: the next pass's idle-spawner
          # (Monitor B) picks the handoff up and spawns CONTINUE when quiet.
          NEXT_ACTION["$proj"]="rotated (killed) — CONTINUE pending (${gate_why})"
        fi
      fi
    elif (( done_trigger == 1 && gentle_at == 0 )); then
      # --- fast-done guard (2026-10-23) -----------------------------------
      # A .agenty-done appearing within WATCH_FAST_DONE_MIN of the spawn is
      # almost never a genuine "queue exhausted" verdict — a real board read
      # (list_sprints + per-sprint In Progress/Todo lane queries + the Epic drop)
      # cannot finish that fast. It is the signature of a session that never read
      # the board at all: the incident this guards (vodoravno, 2026-10-23) was
      # list_tasks filtered by a statusId that does not exist in the project —
      # paca answers success:true / items:[] (NOT an error), the session declares
      # an empty queue ~60 s in, writes the marker, and the project then burns
      # spawn after spawn in the no-op backoff while 7 Todo tasks wait. Logged
      # once per marker hash and counted into fast_done_streak; it deliberately
      # has NO effect on rotation or the backoff — a session that read nothing
      # must still be paced. Only the DIAGNOSIS is added, never the throttle.
      # NB: read spawned_at from state here — the local of that name is only
      # assigned in the Monitor B (no session) branch, and this branch runs
      # while the session is still RUNNING (set -u would abort on the unset local).
      local fd_spawned; fd_spawned=$(st_get "$sf" spawned_at 0)
      [[ "$fd_spawned" =~ ^[0-9]+$ ]] || fd_spawned=0
      if (( fd_spawned > 0 && DONE_MTIME > 0 )); then
        local fd_age=$(( DONE_MTIME - fd_spawned )) fd_thr=$(( WATCH_FAST_DONE_MIN * 60 ))
        if (( fd_age >= 0 && fd_age < fd_thr )); then
          if [[ "$(st_get "$sf" done_suspect_hash "")" != "$DONE_HASH" ]]; then
            local fds=$(( $(st_get "$sf" fast_done_streak 0) + 1 ))
            st_set "$sf" done_suspect_hash "$DONE_HASH"
            st_set "$sf" fast_done_streak "$fds"
            if (( fds >= 3 )); then
              log "$base" "SUSPECT done-marker x${fds}: declared ${fd_age}s after spawn (<${fd_thr}s) — REPEAT PATTERN: the board is probably being MIS-READ, not empty. Check the session's list_tasks statusIds against list_task_statuses (an unknown statusId returns an empty page, not an error), and whether tasks sit in the active sprint's Todo lane"
            else
              log "$base" "SUSPECT done-marker: declared ${fd_age}s after spawn (<${fd_thr}s) — too fast for a real board read; verify the session's list_tasks statusIds against list_task_statuses (an unknown statusId returns an empty page, not an error)"
            fi
          fi
          fd_note="SUSPECT fast done-marker ${fd_age}s"
        elif (( fd_age >= fd_thr )) && [[ "$(st_get "$sf" done_suspect_hash "")" != "$DONE_HASH" ]]; then
          # a verdict that took a realistic amount of time is believed: clear the
          # streak so an old mis-read cannot keep stamping later verdicts
          (( $(st_get "$sf" fast_done_streak 0) > 0 )) && log "$base" "done-marker after ${fd_age}s — plausible, fast-done streak cleared"
          st_set "$sf" fast_done_streak "0"
          st_set "$sf" done_suspect_hash "$DONE_HASH"
        fi
      fi
      if (( attached == 1 && WATCH_ALLOW_ATTACHED_ROTATION == 0 )); then
        NEXT_ACTION["$proj"]="done marker ready but session attached — skipped (human at the wheel)"
      elif (( now - done_rotated_at < WATCH_DONE_COOLDOWN )); then
        NEXT_ACTION["$proj"]="done rotate pending (cooldown ${WATCH_DONE_COOLDOWN}s, $((WATCH_DONE_COOLDOWN - (now - done_rotated_at)))s left)"
      elif (( done_gentle_at == 0 )); then
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would C-c $sess (hard kill after ${WATCH_ROTATE_GRACE}s grace) [done]"
        else
          tmux send-keys -t "$sess" C-c 2>/dev/null || true
          log "$base" "gentle stop: C-c sent to $sess (done marker=${DONE_HASH:0:8})"
          NEXT_ACTION["$proj"]="C-c sent [done] — waiting for exit"
        fi
        st_set "$sf" done_gentle_at "$now"   # dry runs mirror state so stages advance
      elif (( now - done_gentle_at < WATCH_ROTATE_GRACE )); then
        NEXT_ACTION["$proj"]="waiting for exit [done] (grace $((WATCH_ROTATE_GRACE - (now - done_gentle_at)))s)"
      else
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would kill $sess + spawn PULL (done marker=${DONE_HASH:0:8})"
        else
          tmux kill-session -t "$sess" 2>/dev/null || true
          log "$base" "killed $sess (done marker: ${DONE_HASH:0:8})"
        fi
        st_set "$sf" consumed_done_hash "$DONE_HASH"
        st_set "$sf" done_rotated_at "$now"
        st_set "$sf" done_gentle_at "0"
        # A done marker means a task COMPLETED — the autopark streak measured
        # deferrals of whatever the session held; the next task starts clean.
        st_set "$sf" autopark_streak "0"
        # delete the consumed marker (mirrored with state writes; --status
        # runs with SIM_STATE=0 and never touches the real file)
        (( SIM_STATE )) && rm -f "$DONE_PATH"
        if (( gate_ok )); then
          # LOCA-176: the marker is consumed and the session rotated either way
          # (that part is the session lifecycle) — only the follow-up PULL is
          # skipped for an unmapped dir: a respawn there could never do board
          # work (the pmaports waste). One honest line; this path fires once per
          # done marker, so no episode note is needed.
          if unmapped_skip "$proj"; then
            log "$base" "done marker consumed; PULL SKIPPED (no board mapping) — no session spawned"
            NEXT_ACTION["$proj"]="done marker consumed — PULL skipped (no board mapping)"
          else
            # REST board pre-check: the just-killed session declared the queue
            # exhausted — cheaply CONFIRM that via the API before spending a
            # fresh PULL session. empty → defer recheck; unknown → spawn
            # unverified (old behavior; a false "done" deserves the benefit of
            # the doubt).
            local bv brc
            bv=$(board_work "$proj"); brc=$?
            if (( brc == 1 )); then
              st_set "$sf" backoff_until "$(( now + WATCH_BOARD_EMPTY_COOLDOWN ))"
              st_set "$sf" backoff_kind "board-empty" # LOCA-116: a recheck wait, not a queued spawn
              NEXT_ACTION["$proj"]="done marker consumed — board empty (REST ${bv#empty:}), PULL deferred ${WATCH_BOARD_EMPTY_COOLDOWN}s"
              log "$base" "done marker consumed; PULL deferred (REST board check: ${bv#empty:})"
            else
              (( brc == 2 )) && log "$base" "done-pull: REST board check unavailable (${bv#unknown:}) — spawning unverified"
              do_spawn "$proj" "$PROMPT_PULL_FILE" "done-pull" "$sf"
              NEXT_ACTION["$proj"]="done marker consumed → PULL (${bv})"
            fi
          fi
        else
          NEXT_ACTION["$proj"]="done marker consumed — PULL pending (${gate_why})"
        fi
      fi
    elif (( mcp_trigger == 1 && gentle_at == 0 )); then
      # mcp-stale rotation: C-c → grace → kill → spawn CONTINUE. A fresh claude
      # process respawns all its stdio MCP children (the real "reconnect"); the
      # CONTINUE prompt resumes the in-flight task (or re-checks the board).
      if (( attached == 1 && WATCH_ALLOW_ATTACHED_ROTATION == 0 )); then
        NEXT_ACTION["$proj"]="mcp-stale but session attached — skipped (human at the wheel)"
      elif (( now - mcp_rotated_at < WATCH_ROTATE_COOLDOWN )); then
        NEXT_ACTION["$proj"]="mcp rotate pending (cooldown ${WATCH_ROTATE_COOLDOWN}s)"
      elif (( mcp_gentle_at == 0 )); then
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would C-c $sess (hard kill after ${WATCH_ROTATE_GRACE}s grace) [mcp]"
        else
          tmux send-keys -t "$sess" C-c 2>/dev/null || true
          log "$base" "gentle stop: C-c sent to $sess (mcp stale)"
          NEXT_ACTION["$proj"]="C-c sent [mcp] — waiting for exit"
        fi
        st_set "$sf" mcp_gentle_at "$now"
      elif (( now - mcp_gentle_at < WATCH_ROTATE_GRACE )); then
        NEXT_ACTION["$proj"]="waiting for exit [mcp] (grace $((WATCH_ROTATE_GRACE - (now - mcp_gentle_at)))s)"
      else
        if (( DRY )); then
          NEXT_ACTION["$proj"]="would kill $sess + spawn CONTINUE [mcp reconnect]"
        else
          tmux kill-session -t "$sess" 2>/dev/null || true
          log "$base" "killed $sess (mcp stale: ${MCP_HASH:0:8})"
        fi
        st_set "$sf" consumed_mcp_hash "$MCP_HASH"
        st_set "$sf" mcp_rotated_at "$now"
        st_set "$sf" mcp_gentle_at "0"
        (( SIM_STATE )) && rm -f "$MCP_PATH"
        if (( gate_ok )); then
          do_spawn "$proj" "$PROMPT_CONTINUE_FILE" "mcp-reconnect" "$sf"
          NEXT_ACTION["$proj"]="mcp marker consumed → CONTINUE (reconnect)"
        else
          NEXT_ACTION["$proj"]="mcp marker consumed — CONTINUE pending (${gate_why})"
        fi
      fi
    else
      # No marker trigger is active. Last-resort backstop — stall reclaim:
      # a RUNNING session with no conversation activity since its spawn
      # baseline for > WATCH_STALL_MIN is stalled. Normal rotation is
      # marker-driven and can never see a session that finished its work but
      # wrote the done marker under a variant filename the watcher does not
      # read (.local-cleanup-done — vodoravno 2026-09-22 13:17, stalled
      # 7.3 h), or that lingered at the prompt instead of /exit, or that died
      # leaving a live pane. A genuinely working session is always fresh
      # (claude appends to its conversation JSONL per message), so this
      # cannot reclaim real work. Not armed for the first WATCH_STALL_MIN
      # after spawn; skipped while a human is attached or a rotation is in
      # flight; fails open when no conv_baseline is stored.
      local stall_trigger=0
      if (( attached == 0 && external == 0 )) && (( started > 0 )) && (( now - started > WATCH_STALL_MIN * 60 )) \
         && (( gentle_at == 0 )) && (( done_gentle_at == 0 )) && (( mcp_gentle_at == 0 )); then
        local proj_esc_stall="${proj//\//-}" conv_base_stall
        conv_base_stall=$(st_get "$sf" conv_baseline "")
        if ! conv_dir_fresh "$proj_esc_stall" "$conv_base_stall"; then
          stall_trigger=1
        fi
      fi
      (( gentle_at != 0 )) && st_set "$sf" gentle_at "0"
      (( mcp_gentle_at != 0 )) && st_set "$sf" mcp_gentle_at "0"
      if (( stall_trigger == 1 )); then
        if (( DRY )); then
          NEXT_ACTION["$proj"]="stalled (no markers, no conversation activity >${WATCH_STALL_MIN}m) — would reclaim $sess + respawn PULL"
        else
          tmux kill-session -t "$sess" 2>/dev/null || true
          log "$base" "reclaimed stalled session $sess (RUNNING, no markers, no conversation activity for >${WATCH_STALL_MIN}m)"
          st_set "$sf" rotated_at "$now"
          if (( gate_ok )); then
            # LOCA-176: as in the stuck guard — the reclaim stands, but an
            # unmapped dir gets no PULL respawn (it could never do board work;
            # reclaim→respawn→stall is the waste loop itself).
            if unmapped_skip "$proj"; then
              log "$base" "PULL respawn SKIPPED (no board mapping) — session reclaimed, nothing to respawn into"
              NEXT_ACTION["$proj"]="reclaimed stalled session — PULL skipped (no board mapping)"
            else
              do_spawn "$proj" "$PROMPT_PULL_FILE" "stall-reclaim" "$sf"
              NEXT_ACTION["$proj"]="reclaimed stalled session → respawn PULL"
            fi
          else
            NEXT_ACTION["$proj"]="reclaimed stalled session — PULL pending (${gate_why})"
          fi
        fi
      else
        if (( external == 1 )); then
          NEXT_ACTION["$proj"]="running (external/manual session) — watcher never rotates it; waits for it to finish"
        else
          NEXT_ACTION["$proj"]="running — no fresh/unconsumed handoff/done/mcp marker"
        fi
      fi
    fi
  # ------------------------------------------- Monitor B — EXITED / NONE
  else
    # the session is not RUNNING: any pending C-c staging is moot (a session
    # that exited on its own between C-c and grace must not skip the next
    # rotation's gentle stage via a stale timer)
    (( gentle_at != 0 )) && st_set "$sf" gentle_at "0"
    (( done_gentle_at != 0 )) && st_set "$sf" done_gentle_at "0"
    local pg
    pg=$(st_get "$sf" preempt_gentle_at 0)
    (( pg != 0 )) && st_set "$sf" preempt_gentle_at "0"
    # Autopark retry valve: a task parked by the churn guard goes back to the
    # Todo lane once its retry window elapsed (interval doubles per park of the
    # same task, capped) — so a false positive self-heals and a gated task gets
    # another try instead of sitting Blocked forever. Runs BEFORE the spawn
    # logic so the returned task is visible to this pass's board pre-check.
    autopark_valve "$proj" "$sf" "$now" || true
    if [[ "$st" == "EXITED" ]]; then
      if (( DRY )); then
        NEXT_ACTION["$proj"]="would reclaim zombie $sess"
      elif pane_agent_proc_alive "$sess"; then
        # LOCA-223: independent /proc confirmation found a live agent process
        # in the pane's tree — the EXITED verdict was a probe misfire; the
        # kill is withheld and the session is left alone.
        log "$base" "zombie reclaim skipped for $sess — agent process alive in the pane tree; the EXITED verdict was a liveness-probe misfire, session left alone (LOCA-223)"
      else
        tmux kill-session -t "$sess" 2>/dev/null || true
        log "$base" "reclaimed zombie session $sess"
      fi
    fi

    # no-op bookkeeping: a previously spawned session that has now died
    spawned_at=$(st_get "$sf" spawned_at 0)
    if (( spawned_at > 0 )); then
      local life=$(( now - spawned_at ))
      local no_change=1; [[ -n "$hash_at_spawn" && "$hash_at_spawn" != "$H_HASH" ]] && no_change=0
      local commits
      commits=$(git -C "$proj" log --since="@${spawned_at}" --oneline 2>/dev/null | head -n 1)
      if [[ -z "$commits" && "$no_change" == "1" ]]; then
        noop_streak=$((noop_streak + 1))
        # LOCA-118 (2026-12-17): bound the exponential BEFORE it overflows.
        # The 64-bit product wrapped negative past ~streak 56 and the >max
        # clamp cannot catch a negative, so backoff_until landed in the PAST
        # and the no-op protection disabled itself exactly when it mattered
        # most (zasmeni carried noop_streak=61; the 2026-10-28 pass logged
        # "backoff -5764607523034234880s"). Bound the doublings at
        # SpawnBackoffMax — above that point the clamp makes every further
        # streak equivalent anyway. Mirror: go/cmd/agenty/decide.go (same
        # loop, same values, so the parity harnesses stay byte-for-byte).
        local backoff=$WATCH_SPAWN_COOLDOWN bexp=$((noop_streak - 1))
        # The 62 cap only ever binds for the degenerate cooldown<=0 shapes
        # (where the doubling bound never triggers); for any real cooldown
        # the loop stops after at most log2(max/cooldown)+1 doublings.
        (( bexp > 62 )) && bexp=62
        while (( bexp > 0 && backoff <= WATCH_SPAWN_BACKOFF_MAX / 2 )); do
          backoff=$(( backoff * 2 ))
          bexp=$(( bexp - 1 ))
        done
        if (( bexp > 0 )); then backoff=$WATCH_SPAWN_BACKOFF_MAX; fi
        (( backoff > WATCH_SPAWN_BACKOFF_MAX )) && backoff=$WATCH_SPAWN_BACKOFF_MAX
        st_set "$sf" noop_streak "$noop_streak"
        st_set "$sf" backoff_until "$(( now + backoff ))"
        # LOCA-116 (option 1, operator decision 2026-12-16): tag every backoff
        # flavor. The maintenance gate's condition 2 closes ONLY on a backoff
        # that is NOT a tagged waiting state — "noop" and "board-empty" are
        # waits (idle, not product work); an untagged or unknown kind fails
        # safe busy there. Mirror: watchers/maintenance/maintenance.sh box_idle().
        st_set "$sf" backoff_kind "noop"
        local fds_now suspect_note=""
        fds_now=$(st_get "$sf" fast_done_streak 0)
        [[ "$fds_now" =~ ^[0-9]+$ ]] && (( fds_now > 0 )) && suspect_note=" — last verdict was a SUSPECT fast done-marker (fast_done_streak=$fds_now): suspect a mis-read board, not an empty queue"
        log "$base" "spawned session was a no-op (life=${life}s) — backoff ${backoff}s (streak=$noop_streak)${suspect_note}"
      else
        (( noop_streak > 0 )) && log "$base" "progress detected — backoff cleared"
        st_set "$sf" noop_streak "0"
        st_set "$sf" backoff_until "0"
        st_set "$sf" backoff_kind "" # LOCA-116: the tag dies with the backoff
        st_set "$sf" fast_done_streak "0"
        st_set "$sf" done_suspect_hash ""
      fi
      st_set "$sf" spawned_at "0"
    fi

    local spawn_ok=1
    (( now - last_spawn_at < WATCH_SPAWN_COOLDOWN )) && spawn_ok=0
    (( now < backoff_until )) && spawn_ok=0
    (( GLOBAL_SPAWNED == 1 )) && spawn_ok=0

    if (( H_PRESENT == 1 )); then
      if (( spawn_ok )) && (( gate_ok )); then
        do_spawn "$proj" "$PROMPT_CONTINUE_FILE" "continue" "$sf"
        NEXT_ACTION["$proj"]="spawned CONTINUE (handoff=${H_HASH:0:8})"
      else
        local why=""
        (( spawn_ok == 0 )) && why="cooldown/backoff/one-per-pass"
        (( gate_ok == 0 )) && why+="${why:+/}${gate_why}"
        NEXT_ACTION["$proj"]="handoff left — spawn pending (${why:-cooldown/backoff/one-per-pass})"
        # Preemption: the top-priority project has REAL work (a handoff left
        # behind). Preempt ONLY when the box is FULL (no free KV slot,
        # FREE_SLOT==0): with SESS_CAP=2 a running lower-priority session does
        # NOT need to be killed to "free a slot" — there is headroom, so the top
        # just spawns into the free slot. Killing a lower-priority WATCHER
        # session is only warranted when there is genuinely no room (this is
        # what was killing value-screener at 2x). Manual sessions are never
        # touched (the watcher waits for the manual session to finish).
        if (( WATCH_PREEMPT == 1 && is_top == 1 && FREE_SLOT == 0 )); then
          preempt_check "$proj"
        fi
      fi
    elif (( gate_ok )) && (( spawn_ok == 1 )); then
      # LOCA-176 (2026-12-20): a scanned dir with NO board mapping can never
      # do board-driven work — skip with one honest log line, noted once per
      # mapping episode (the LOCA-84 pattern) so a fast poll does not spam
      # watch.log. Fail-open stays for the other unknowns (see unmapped_skip).
      if unmapped_skip "$proj"; then
        if (( ! DRY )) && [[ "$(st_get "$sf" unmapped_skip_noted)" != "1" ]]; then
          log "$base" "PULL SKIPPED (no board mapping) — $proj is not in WATCH_BOARD_MAP; no session spawned"
          st_set "$sf" unmapped_skip_noted "1"
        fi
        NEXT_ACTION["$proj"]="no board mapping — PULL skipped (add to WATCH_BOARD_MAP to enable)"
      else
        [[ "$(st_get "$sf" unmapped_skip_noted)" == "1" ]] && st_set "$sf" unmapped_skip_noted "0"
        # REST board pre-check (see board_work): no LLM session unless the API
        # says the active sprint has work. empty → skip + recheck cooldown;
        # unknown → spawn unverified (old behavior).
        local bv brc
        bv=$(board_work "$proj"); brc=$?
        if (( brc == 1 )); then
          st_set "$sf" backoff_until "$(( now + WATCH_BOARD_EMPTY_COOLDOWN ))"
          st_set "$sf" backoff_kind "board-empty" # LOCA-116: a recheck wait, not a queued spawn
          NEXT_ACTION["$proj"]="board empty (REST ${bv#empty:}) — PULL skipped, recheck ${WATCH_BOARD_EMPTY_COOLDOWN}s"
          log "$base" "PULL SKIPPED (REST board check: ${bv#empty:}) — no session spawned"
        elif (( brc == 2 )); then
          log "$base" "PULL: REST board check unavailable (${bv#unknown:}) — spawning unverified"
          do_spawn "$proj" "$PROMPT_PULL_FILE" "pull" "$sf"
          NEXT_ACTION["$proj"]="spawned PULL unverified (busy ${VLLM_BUSY:-?}/${SESS_CAP:-?})"
        else
          do_spawn "$proj" "$PROMPT_PULL_FILE" "pull" "$sf"
          NEXT_ACTION["$proj"]="spawned PULL (REST ${bv}, busy ${VLLM_BUSY:-?}/${SESS_CAP:-?})"
        fi
      fi
    else
      local why=""
      # gate_why carries the ACTUAL gate cause — a slot reason (byte-identical
      # to the old hardcoded string) or, since LOCA-40, the tools refusal.
      (( gate_ok == 0 )) && why="$gate_why"
      (( now - last_spawn_at < WATCH_SPAWN_COOLDOWN )) && why+="${why:+, }spawn cooldown"
      (( now < backoff_until )) && why+="${why:+, }backoff"
      (( GLOBAL_SPAWNED == 1 )) && why+="${why:+, }spawn this pass"
      NEXT_ACTION["$proj"]="no session — ${why}, waiting"
    fi
  fi

  st_set "$sf" prev_handoff_hash "$H_HASH"
  st_set "$sf" prev_done_hash "$DONE_HASH"
  st_set "$sf" prev_mcp_hash "$MCP_HASH"
  D_NEXT["$proj"]="${fd_note:+$fd_note — }${NEXT_ACTION["$proj"]:-}"
  return 0
}

one_pass() {
  update_idle_run
  compute_sess_cap
  # LOCA-40: resolve the categorized tools config once per pass — a refusal
  # gates every NEW spawn below. Missing tools.json → INACTIVE, no change.
  tools_scan
  NEXT_ACTION=(); D_STATE=(); D_SESS=(); D_HANDOFF=(); D_NEXT=()
  GLOBAL_SPAWNED=0
  local -A seen=()
  local marker proj line
  local -a ordered=()
  # Recover lost markers BEFORE discovery, so an orphaned live session (repo
  # dir deleted/recreated, .agenty-session gone) is visible to this pass
  # and to --status alike.
  adopt_orphan_sessions
  while IFS= read -r marker; do
    [[ -n "$marker" && -f "$marker" ]] || continue
    proj=$(marker_field "$marker" project)
    [[ -n "$proj" ]] || proj=$(dirname "$marker")
    [[ -d "$proj" ]] || continue
    # LOCA-27 opt-in gate: only registered folders are managed — a marker
    # (or a tmux-adopted session) for an unregistered project is invisible.
    is_registered "$proj" || continue
    [[ -n "${seen["$proj"]:-}" ]] && continue
    seen["$proj"]=1
    [[ -n "$PROJECT_FILTER" && "$proj" != "$PROJECT_FILTER" ]] && continue
    ordered+=("$(project_priority "$proj")"$'\t'"$proj")
  done < <(discover_markers)
  # Pre-scan every project (read-only) BEFORE any pass acts, so the
  # top-priority project's decision (preemption) can see the lower-priority
  # sessions.
  SCAN_STATE=(); SCAN_SESS=(); SCAN_PRIO=(); SCAN_EXT=(); SCAN_ATTACHED=()
  for line in "${ordered[@]}"; do
    pre_scan_project "${line#*$'\t'}"
  done
  # Process in DESCENDING priority (tie → name asc, deterministic): the top
  # project gets the one-per-pass spawn and the free slot first.
  if (( ${#ordered[@]} > 0 )); then
    while IFS=$'\t' read -r _prio proj; do
      pass_project "$proj"
    done < <(printf '%s\n' "${ordered[@]}" | sort -t$'\t' -k1,1nr -k2,2)
  fi
  return 0
}

print_status() {
  local maxp=0 q
  for q in "${!SCAN_PRIO[@]}"; do (( ${SCAN_PRIO["$q"]} > maxp )) && maxp=${SCAN_PRIO["$q"]}; done
  printf 'agenty watch — %s (live=%s idle_run=%s/%s top_idle=%s vllm=%s mode=%s cap=%s [vllm kv_cache_max_concurrency=%s])\n' \
    "$(date '+%F %T')" "$(( ${DRY_EFFECTIVE:-$DRY} == 1 ? 0 : 1 ))" "$IDLE_RUN" "$WATCH_IDLE_SAMPLES" "$WATCH_TOP_IDLE_SAMPLES" "$VLLM_URL" "${WATCH_NEW_SESSION_MODE:-interactive}" "${SESS_CAP:-?}" "${VLLM_MAX_CONCURRENCY:-?}"
  printf '%-14s %-5s %-9s %-24s %-36s %s\n' "PROJECT" "PRIO" "STATE" "SESSION" "HANDOFF" "NEXT ACTION"
  local p pr
  for p in "${!D_STATE[@]}"; do
    pr="${SCAN_PRIO["$p"]:-?}"
    [[ "$pr" == "$maxp" ]] && pr+="$"
    printf '%-14s %-5s %-9s %-24s %-36s %s\n' \
      "$(basename "$p")" "$pr" "${D_STATE["$p"]}" "${D_SESS["$p"]}" "${D_HANDOFF["$p"]}" "${D_NEXT["$p"]}"
  done
  if (( ${#D_STATE[@]} == 0 )); then
    echo "(no projects discovered — scanning: $WATCH_SCAN_DIRS)"
  fi
  return 0
}

# ------------------------------------------------------- main
main() {
  mkdir -p "$WATCH_STATE_DIR"

  PROMPT_CONTINUE_FILE="$PROMPT_DIR/prompt-continue.md"
  PROMPT_PULL_FILE="$PROMPT_DIR/prompt-pull.md"
  local tmpf
  # LOCA-172 (2026-12-20, the /tmp leak): the mktemp fallback files below used
  # to outlive the process — every oracle invocation without seeded prompt
  # files (every parity-harness --status comparison, every fresh-install run)
  # left two orphans in /tmp, and thousands piled up on the host in days. They
  # are recorded here and removed by an EXIT trap (which also covers the
  # TERM/INT handler's `exit 0` and every die() path). The seeded legacy files
  # are never touched — only mktemp output is listed.
  ORACLE_PROMPT_TMP=""
  if [[ ! -f "$PROMPT_CONTINUE_FILE" ]]; then
    tmpf=$(mktemp); printf '%s\n' "$BUILTIN_CONTINUE_PROMPT" > "$tmpf"; PROMPT_CONTINUE_FILE="$tmpf"
    ORACLE_PROMPT_TMP="$ORACLE_PROMPT_TMP $tmpf"
  fi
  if [[ ! -f "$PROMPT_PULL_FILE" ]]; then
    tmpf=$(mktemp); printf '%s\n' "$BUILTIN_PULL_PROMPT" > "$tmpf"; PROMPT_PULL_FILE="$tmpf"
    ORACLE_PROMPT_TMP="$ORACLE_PROMPT_TMP $tmpf"
  fi
  if [[ -n "$ORACLE_PROMPT_TMP" ]]; then
    # Unquoted on purpose: the recorded paths are mktemp output (no spaces),
    # so word-splitting is how both files reach one rm -f.
    # shellcheck disable=SC2086
    trap 'rm -f $ORACLE_PROMPT_TMP 2>/dev/null || true' EXIT
  fi

  if [[ -n "$PAUSE_TARGET" ]]; then
    [[ -d "$PAUSE_TARGET" ]] || die "not a directory: $PAUSE_TARGET"
    touch "$PAUSE_TARGET/.agenty-watch-pause"
    echo "watcher will skip $PAUSE_TARGET — resume with: agenty watch --resume $PAUSE_TARGET"
    exit 0
  fi
  if [[ -n "$RESUME_TARGET" ]]; then
    [[ -d "$RESUME_TARGET" ]] || die "not a directory: $RESUME_TARGET"
    # LOCA-14 transitional: clear whichever pause marker exists (a pre-rename
    # session may still have written the old-name one).
    pause_f=$(marker_path "$RESUME_TARGET" watch-pause)
    [[ -n "$pause_f" ]] && rm -f "$pause_f"
    echo "watcher will manage $RESUME_TARGET again"
    exit 0
  fi
  if [[ -n "$PROJECT_FILTER" && ! -d "$PROJECT_FILTER" ]]; then
    die "project dir not found: $PROJECT_FILTER"
  fi

  # LOCA-27: `agenty watch <folder>…` registers folders for watching and
  # exits — it never runs a pass (the registration takes effect from the
  # next daemon pass / --status on).
  if (( ${#REG_FOLDERS[@]} > 0 )); then
    register_folders "${REG_FOLDERS[@]}"
    exit 0
  fi

  if (( STATUS )); then
    DRY_EFFECTIVE="$DRY"
    QUIET=1; DRY=1; SIM_STATE=0   # read-only view
    one_pass
    print_status
    exit 0
  fi
  if (( ONCE )); then
    one_pass
    print_status
    exit 0
  fi

  # daemon
  exec 9>"$LOCK_FILE"
  if ! flock -n 9; then
    # Distinguish a real second daemon from an orphaned lock holder (e.g. a tmux
    # server that inherited the lock fd from a previous daemon generation): the
    # latter keeps the flock alive after its daemon is gone and blocks every
    # restart. List the holders so the operator can close fd 9 in them (gdb
    # 'call (int)close(9)') or kill the holder.
    local holders="" d hpid
    for d in /proc/[0-9]*/fd; do
      [[ -r "$d" ]] || continue
      if ls -l "$d" 2>/dev/null | grep -q 'watch\.lock'; then
        hpid="${d#/proc/}"; hpid="${hpid%%/*}"
        holders+="pid ${hpid} ($(tr '\0' ' ' < "/proc/${hpid}/cmdline" 2>/dev/null | head -c 60)), "
      fi
    done
    die "another watcher is already running (lock: $LOCK_FILE) — lock holders: ${holders:-none scannable; held by a process outside /proc access}"
  fi
  trap 'log "*" "watcher stopping (signal)"; exit 0' TERM INT
  compute_sess_cap   # so the startup line reports the live ceiling
  log "*" "watcher started (poll=${WATCH_POLL}s dry=$DRY mode=${WATCH_NEW_SESSION_MODE:-interactive} concurrency cap=${SESS_CAP} [vllm kv_cache_max_concurrency=${VLLM_MAX_CONCURRENCY:-?}])"
  while :; do
    one_pass
    sleep "$WATCH_POLL"
  done
}
main
