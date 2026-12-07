# Maintenance watcher — design finalized, pending operator sign-off (no code yet)

**Origin:** operator idea, 2026-12-06 — *"a separate watcher which, in the
idle state when no watcher is doing tasks, scans for vulnerabilities and
updates to the latest LTS versions of the stack, for better security and
up-to-date technologies."*

**Status:** design finalized 2026-12-07 (LOCA-3) — proposed v0 decisions
recorded below, **awaiting operator sign-off** on scope, cadence and
severity thresholds before any code. Nothing here is implemented; the
task-rotation watcher is unaffected by this document.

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

## Proposed decisions — sign-off requested (LOCA-3, 2026-12-07)

Each open question with a recommended v0 answer. **None of this is in
effect until the operator signs off** — the answers are proposals for a
yes/no/adjust decision, grounded in what the box actually runs (verified
2026-12-07: Node v24.15.0 via nvm, claude CLI 2.1.337, ~15 local Docker
images, no trivy/grype/pip-audit installed, no unattended-upgrades).

1. **Scope (v0):** OS security updates (`apt` security pocket; an
   unattended-upgrades status check runs only if that package is present —
   it is not today) + LTS currency of Node (nvm version vs current LTS from
   nodejs.org dist metadata) and of the `claude` CLI + container images of
   the serving stack (`eugr/spark-vllm`, `eugr/spark-vllm-b12x`,
   `vllm-node`, `mysql:8.4`) via trivy. App images (value-screener-app,
   vodoravno-app-en/bg, doop, open-webui, …) and per-project dependency
   audits (`npm audit` / `pip-audit`) are **v0.1** — the tracked-component
   list lives in its own conf, so each is a one-line addition once its
   tooling is approved.
2. **Cadence:** a dedicated systemd **user timer**, nightly at 03:30,
   running `Nice=19` / low CPU weight so a scan never competes with agent
   sessions or the GPU; a 45-minute wall-clock budget after which the scan
   stops and reports partial results. Not idle-triggered in v0: the idle
   signal lives inside the rotation daemon's pass, and hooking it couples
   the two lifecycles (this sketch's own objection); a nightly timer with
   nice already satisfies "use idle time without stealing resources". An
   idle-probe trigger can be added in v1 if nightly ever proves disruptive.
3. **Severity thresholds (mail):** **critical → spark-mail immediately**
   (fixed single recipient, per the global rule); **high → Paca task
   only**; medium/low → Paca task, no mail. Dedupe by fingerprint
   (component + advisory ID): a repeat finding comments on the existing
   open task instead of creating a duplicate.
4. **Auto-prepare phase:** **deferred — v0 is strictly report-only.** No
   branch/PR preparation, no auto-merge, nothing applied to a running
   service. Revisit as a separate operator decision once v0 has a track
   record.
5. **Where findings live:** Paca tasks on the **local-claude** project,
   Backlog lane (prepared work, activated by the operator), tagged
   `maintenance` + severity — one finding = one task, never touching
   another project's board or statuses. Plus a local audit artifact
   `~/.local/state/local-claude/maintenance/last-report.md` (human-readable
   mirror; not the source of truth).

**Tooling sign-off (needed for the image scans in Q1):** trivy (arm64
static binary → `~/.local/bin`, vulnerability DB cached locally and
refreshed only by the scan) is **not installed today** and must be for v0;
installing it is read-only tooling, not a change to the stack. grype is
the alternative; trivy is proposed for its single-binary arm64 support and
image-scan focus. `pip-audit` (v0.1) likewise needs install approval when
its phase lands.

## Relationship to DESIGN.md rules

The task-rotation watcher's cardinal rule is "the watcher never does board
work itself." A maintenance watcher that *creates reporting tasks* deviates
from that by design — the deviation is deliberate and limited to read-only
scans plus board reporting; it never changes task statuses of other projects
and never spawns or kills sessions. If this watcher grows any corrective
action, that rule must be revisited explicitly.