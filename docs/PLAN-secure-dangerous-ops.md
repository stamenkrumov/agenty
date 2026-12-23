# Plan — secure agenty from dangerous operations (LOCA-233)

**Status:** planned 2026-12-23 — outcome tasks in the Open-Source Release
sprint's Todo lane; the final verification task is the last of them.
**Design:** this story has no UI/UX surface — no screens, visuals or
mockups (the deliverables are prompt content, README text and a design-doc
section) — so per `docs/STORY-PROCEDURE.md` §2 no doop design applies; this
plan document is the design deliverable.

## 1. Problem

agenty runs agent sessions straight on the host — no sandbox, no container
isolation. A session with bash and file tools can reach the whole machine:
the user's files, config, credentials, other projects, services, containers.
The one natural boundary is the **git-tracked workspace**: everything inside
the repo working tree is versioned, reversible and reviewed at the Done gate.
Everything outside it is user data with no undo.

The framework has run months on this machine with no accidents, and the
operator has explicitly said the current way of work must not degrade. The
ask (LOCA-233): before the open-source release, give every agent session
explicit framework-level instructions to **(a) ask the operator before**
destructive operations outside the workspace and **(b) notify them in the
enabled ways** about operations that touch outside it — while autonomous
work inside the workspace stays exactly as autonomous and as fast as it is
today.

Two honest constraints shape the design:

- **No sandbox yet.** The control available today is the prompt layer — what
  the framework composes into every session at spawn. Session isolation
  (container/VM) is a future story; the README disclaimer this plan adds
  recommends exactly that as defense in depth.
- **A prompt is advisory, not enforced.** A capable model follows it; a
  broken or adversarial one might not. That is why the ask-first protocol
  routes through the board — an audit trail that outlives the session —
  and why the disclaimer exists.

## 2. Concept — one boundary, two protocols, existing channels

The safety layer is built entirely on machinery the framework already has.
Nothing is added to the watcher's decision logic, the spawn flow, or the
Done gate:

1. **The boundary model.** The git-tracked workspace is the autonomous
   zone: code, tests, docs, task branches, commits, merges, the gate suite,
   `.mcp/` artifacts and `HANDOFF.md` — all work inside it stays fully
   autonomous, with no confirmation steps added. The framework's own
   documented machinery is pre-authorized: `install.sh` writing the XDG
   locations, the watcher restart at the Done gate, state / handoff / marker
   files under `~/.local/state/agenty` and `~/.config/agenty`. Everything
   else on the machine — the user's files, config, credentials, other
   projects, services, containers, packages, external state — is outside
   the zone.

2. **The ask-first protocol (destructive, outside the zone).** A named
   catalog of destructive or irreversible operations: deleting or
   overwriting user files; touching credentials or user config; disabling or
   removing services; `docker` prune / `rm` of images, containers or
   volumes; removing packages; force-push or history rewrite on shared
   branches; any operation that mutates external state (webhooks, remote
   platforms). Before performing one outside the workspace: in an unattended
   session, post the question as a task comment and park the task
   **Blocked** — the framework's native question channel, which already emits
   a `task.blocked` event that reaches the operator through whatever
   notification channels are enabled (DESIGN.md §18). In an interactive
   session with a human attached, ask directly and wait. Never execute
   first and ask after. A board task that names the work is the authorization
   for in-scope changes to that work (LOCA-232's cross-project rename is
   authorized by its task); destructive operations beyond the task's scope
   still ask.

3. **The notify-after protocol (sanctioned, outside the zone).** The
   framework's own deploy flow needs no per-operation ask — it is the
   documented Done-gate procedure. Any other sanctioned out-of-zone operation
   is recorded in the task's resolution comment (the board is the audit
   surface); significant events ride the existing event stream
   (`task.blocked`, `task.done`, `deploy.failed`, …) and reach the operator
   through the enabled channels. No new agent-side emitter is needed: the
   daemon already emits lifecycle events, and the comment thread is the
   agent-originated channel.

4. **One skill carries it.** A new agenty skill **`safe-operations`**
   (`templates/skills/safe-operations.md`), attached to both worker
   workflows (`worker`, `worker-resume`) — the production spawn lineage.
   Skills are the framework's single source of truth for process rules and
   are composed into every worker's prompt at spawn; that is exactly the
   "framework-level system prompts" the ask names. The skill stays lean
   (the other skills run 10–40 body lines) to respect the context-economy
   discipline, and it explicitly instructs **never to ask about in-zone
   work**, so the current way of work is not degraded.

Why not elsewhere: not in per-project `AGENTS.md`/`CLAUDE.md` (those carry
project-specific values; the skill is framework-level and reaches every
managed project at once); not in the watcher daemon (deterministic,
gate-tested code — the risk surface is the LLM session, not the daemon); not
forced onto the `single` / `maintenance` workflows (both are deliberately
empty extension points, and `single` is interactive with a human present —
an operator may still attach `safe-operations` to any single session through
the normal opt-in mechanism).

## 3. Components

| # | Component | Lands in |
|---|-----------|----------|
| C1 | `safe-operations` skill — boundary model, destructive catalog, ask-first + notify-after protocols, sanctioned carve-outs, autonomy preservation | `templates/skills/safe-operations.md` |
| C2 | Attachment to the production spawn lineage | `skills:` lists in `templates/workflows/worker.md` + `worker-resume.md` |
| C3 | Smoke pin — skill exists and parses; attached to both worker workflows; README disclaimer present | `tests/smoke.sh` |
| C4 | README disclaimer, visible placement — VM/container recommended for maximum safety; risk minimal with a capable model even without a sandbox; pointer to the mechanism | `README.md`, callout near the top |
| C5 | Design doc — DESIGN.md §23: threat model, boundary model, the two protocols, the channels, why prompt-level now / sandbox later | `docs/DESIGN.md` |

## 4. Outcome breakdown

Dependency order; tasks in the Open-Source Release sprint's Todo lane; task
numbers ascend with pull order, so the normal selection implements them in
this order.

- **O1 — `safe-operations` skill + attachment + pin (C1–C3).** TDD: the
  smoke check lands red first, then the skill and the attachments, then
  green. Dependency: none.
- **O2 — README disclaimer + pin (C4).** Dependency: none; sequenced after
  O1 because the disclaimer points at the mechanism.
- **O3 — DESIGN.md §23 (C5).** Dependency: O1 (it documents what O1 builds).
- **O4 — Final verification (created last, highest number).** Lifecycle rule
  per STORY-PROCEDURE.md §4: at its first verification run, if any outcome
  task is still open, it posts the outstanding list once on itself and moves
  to **Blocked**; it is re-run once the outcomes land and may then reach
  Done — never Done while outcome tasks remain open.

## 5. Non-degradation guarantee (the operator's constraint)

- Zero changes to the watcher's decision logic, the spawn flow, the Done
  gate or any board machinery — the skill is additive prompt text; C3–C5
  are tests and docs.
- The skill's own text instructs sessions never to ask about in-zone work;
  the per-task loop, verification discipline and handoff behavior are
  unchanged.
- Proof at every outcome's gate: both Go parity harnesses stay green (the
  watcher and wrapper oracles are untouched), `tests/smoke.sh` green,
  `agenty watch --status` renders, deploy health checks pass.
- Context cost: one lean skill added to the worker prompt (roughly 1–2k
  tokens), in line with the other attached skills.

## 6. Out of scope — recorded for later

- **Session sandboxing** (container/VM isolation) — the enforcement layer a
  prompt cannot be; the disclaimer points users there today. Its own story.
- **Agent-originated notification events** — a CLI/MCP tool letting a session
  push directly into the event stream. Today the comment thread plus the
  daemon's lifecycle events cover the ask; a dedicated channel is its own
  story.