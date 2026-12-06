# Maintenance watcher — planned (design sketch, no code yet)

**Origin:** operator idea, 2026-12-06 — *"a separate watcher which, in the
idle state when no watcher is doing tasks, scans for vulnerabilities and
updates to the latest LTS versions of the stack, for better security and
up-to-date technologies."*

**Status:** design sketch only. Nothing here is implemented; the task-rotation
watcher is unaffected by this document.

## When it runs (the "idle state")

The trigger is the same signal the task-rotation watcher already computes:
no project has a live worker session **and** the engine has free KV slots
**and** no spawn is pending — i.e. the box is waiting for work. Two
implementation options:

- **Hook** into the task-rotation daemon's idle branch (no second process,
  but couples the two lifecycles and risks a long scan blocking a spawn —
  would need to fork and never block the pass).
- **Own systemd user timer** (e.g. nightly, or "on idle" via a small probe) —
  preferred: isolated, restartable, easy to disable, and a scan can run long
  without touching rotation. Leaning this way; operator to confirm.

## What it checks

**Vulnerability scans (read-only):**

- OS packages: pending security updates (`apt list --upgradable`, security
  pocket), unattended-upgrades status.
- Project dependencies of the repos the box serves: `npm audit`,
  `pip-audit` — reported per project, never auto-fixed.
- Container images in the stack (vLLM image, app images): `trivy`/`grype`
  filesystem scan of the local image store.

**LTS currency checks:**

- Node (the nvm-managed version the MCP servers run on) vs current Node LTS.
- `claude` CLI version vs latest installed/available.
- Base images and serving-stack recipes vs current LTS equivalents.
- The tracked-component list lives in its own conf (e.g.
  `maintenance.conf`), so adding a component is a one-line edit.

## What it does with findings

**Report, don't repair** (default safety posture):

- Findings are written up and posted to the Paca **local-claude** project as
  tasks (or comments on an existing tracking task), one finding = one task,
  with severity and the exact upgrade path.
- New *critical* findings also trigger a spark-mail notification (respecting
  the fixed single-recipient rule).
- An "update" is proposed as a task/branch a human (or an explicitly enabled
  later phase) applies — the watcher itself never upgrades a running stack,
  never restarts services, and never commits to a project repo.

## Open questions for the operator

1. Scope: which components/projects to track first (OS + Node + claude CLI +
   vLLM image seems the natural v0).
2. Cadence: nightly timer vs idle-triggered; and a scan budget (time/IO cap so
   a slow scan can't outrun its welcome).
3. Severity thresholds for mail notifications.
4. Whether a later phase may auto-prepare update branches/PRs (still no
   auto-merge, no auto-apply to running services).
5. Where findings live: Paca tasks in the local-claude project (proposed) vs
   a local report file.

## Relationship to DESIGN.md rules

The task-rotation watcher's cardinal rule is "the watcher never does board
work itself." A maintenance watcher that *creates reporting tasks* deviates
from that by design — the deviation is deliberate and limited to read-only
scans plus board reporting; it never changes task statuses of other projects
and never spawns or kills sessions. If this watcher grows any corrective
action, that rule must be revisited explicitly.