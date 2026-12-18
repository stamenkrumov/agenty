# Plan — Maintenance watcher autonomy boundary (LOCA-138)

**Story:** LOCA-138 "Maintanance agents block so many tasks for operator
decision" (Web UI sprint). **Operator approval:** comment `c30bd3a9` (2026-12-18
13:24 UTC): *"Ok, lets implement it the way you formulated it in the last
comment"* — the boundary formulated in analysis comment `efa7bd24` (12:54 UTC),
answering the operator's 11:36 rule: *"automatically upgrade and fix which can
be verified, for everything else ask and block. This all should be on a
framework level."*

This plan is the source of the outcome breakdown (STORY-PROCEDURE.md); the
breakdown lands in the Web UI sprint's Todo lane in dependency order, with the
verification task created last.

## Problem

The first real maintenance-watcher run (2026-12-17 06:00, three projects)
filed **58 tasks** — one per finding — of which at least **19 hit an explicit
park rule** (5 pre-release targets, 14 framework-level majors) and **8 more
carry ambiguity that invites parking**. Only about half are workable without an
operator decision. The blocks are the rules working as written:

* **"Latest stable" ≠ "compatible with the current stack."** The watcher files
  the registry's newest stable per coordinate. For a Spring Boot 3.5 /
  Hibernate 6-7 / Jackson 2 era stack the newest stable is routinely Spring
  Boot 4.2 / Hibernate 8 / Jackson 3 — a different stack line.
* **One finding = one task, but a stack migration is one change.** Spring Boot
  3.5.6 → 4.2.0 became 13 separate tasks; a worker pulling one starter task
  alone cannot complete an atomic migration, so self-containment parks it.
* **"Framework-level" is undefined.** The skeleton and the filed-task template
  say framework-level majors await operator review but never say what counts,
  and the ambiguity itself is a park trigger.
* The operator's model (task description): upgrades land on **the last stable
  version compatible with the current main stack**; when the stack itself should
  move, the other dependencies become **linked tasks waiting on the main
  task** — never started individually, never blocked per-coordinate.

## The approved boundary (the concept)

Replace *"park and ask"* with *"take the compatible path, and concentrate the
real decisions into one reviewable artifact."* The safety rails that make
autonomy acceptable stay exactly as they are: gate suite, full local
verification before the production merge, self-containment, critical-security
mail, the idle gate and the activation gate, the stable-only filter.

**Auto class — no operator gate.** A change is auto when ALL of:

1. it is fully exercised by the project's gate suite;
2. it is verified locally before the production merge (existing workflow);
3. it is revertible with git alone — no production-state surgery;
4. it involves no license change.

Minors/patches and within-major-line upgrades almost always qualify; breaking
upgrades of ordinary libraries qualify when all four hold. The agent
implements, verifies, merges and **reports asynchronously** (task comment +
spark-mail) — the veto is after-the-fact via revertibility, not a pre-gate.

**Ask and block — operator gate.** A change blocks with a specific question
when it is:

* a **framework-level major** — concentrated into **one stack-migration plan
  per stack** (the main task + linked dependents below), so operator approval
  is one plan per migration, not thirteen per starter;
* anything with **production-incompatibility risk** — data/schema impact,
  license change, irreversible production state;
* a **pre-release-only** target;
* anything needing **credentials or external input**.

**"Framework-level" — definition (P3, adopted with the boundary).** The
application framework and build stack: Spring Boot, the Gradle plugin,
Hibernate ORM, the JDK/Node LTS line. Majors of ordinary libraries (MySQL
Connector/J, rest-assured, liquibase, springdoc, …) are **not**
framework-level: they follow the auto class when the four criteria hold, with
the planning step and asynchronous report.

**Stack migration choreography (P2 — the operator's model).** When a stack
should move (Spring Boot 3 → 4, Hibernate 7 → 8, Jackson 2 → 3): file **one
main task** carrying the breaking flag and the planning step (impact
analysis, migration plan, rollback path); the operator approves **the plan** —
one approval per migration. The per-coordinate upgrades become **linked tasks**
(`parentTaskId`), priority-ordered, waiting on the main — never pulled
individually, and they close with it.

**Compatible-line targets (P1).** Each filed currency target resolves to the
**highest stable version within the current major line** (all three ecosystems
expose full version lists; the stable-only filter already exists). A coordinate
whose newer stables all live in a different major line files **no**
per-coordinate task — it contributes to a stack-upgrade finding instead. Effect
on the first run's 58 findings: jackson stays on 2.x, junit-platform on 1.x,
hibernate-jcache on 7.x, Spring Boot starters on the current 4.1.x line — most
filed tasks become routine minors a worker lands autonomously, and the real
decisions concentrate into a handful of stack plans.

**What stays human (the irreducible minimum):** first enablement of a new
project on the loop; approval of a stack-migration plan; new tooling installs
and anything needing credentials. (The analysis's optional 48 h auto-landing
window is **superseded** — the operator's rule is the verifiability boundary
itself, no timer.)

### Decision flow (the design reference for this story)

```
currency finding for coordinate C (current cur → registry newest stable tgt)
│
├─ stable-only filter (LOCA-121/140): tgt is a pre-release?
│    └─ yes → no finding (or, if already filed: park in Blocked, ask)
│
├─ tgt within cur's major line?
│    ├─ YES → file "deps(eco): C cur → tgt' " (tgt' = highest stable in line)
│    │         │
│    │         ├─ auto class (gate-green + locally verified +
│    │         │   git-revertible + no license change)?
│    │         │    └─ YES → worker implements autonomously;
│    │         │              reports async (comment + spark-mail)
│    │         │    └─ NO  → block with the specific question
│    │         │              (production-state / license red flag)
│    │         └─ BREAKING (major jump within the line, e.g. 1.x→2.x of an
│    │             ordinary library): planning step + async report; auto
│    │             when the four criteria hold — NOT framework-level
│    └─ NO (newer stables all cross-major) → no per-coordinate task
│              └─ contributes to the stack finding for C's stack family
│                   └─ ONE main task "stack(eco): <family> A → B migration"
│                        (breaking flag; plan = impact + migration + rollback;
│                         operator approves the plan — one approval per stack)
│                        └─ linked per-coordinate tasks (parentTaskId),
│                           priority-ordered, WAITING ON the main —
│                           never pulled individually; close with it
```

## Components — what changes

| # | Component | Where | Change |
|---|-----------|-------|--------|
| 1 | Skeleton classification | `templates/CLAUDE.skeleton.md` → *Dependency maintenance* | New "auto class vs ask-and-block" subsection carrying the approved boundary; the undefined "framework-level majors additionally await operator review" sentence is replaced by the defined term + the concentrated plan approval; stable-only, self-containment and workflow rules unchanged |
| 2 | Task-template policy line | `watchers/maintenance/maintenance.sh` → description builder | Every filed task carries the boundary (auto-class criteria + block triggers + the compatible-line target note), so a worker classifies from the task text alone — the policy-travels-with-the-task pattern of LOCA-119/121 |
| 3 | P1 compatible-line resolution | `watchers/maintenance/maintenance.sh` → scanners + `add_finding` | Per-ecosystem full version lists (gradle → Maven Central `maven-metadata.xml` per coordinate; npm → `npm view <pkg> versions --json`; pip → PyPI JSON API); target = highest stable within the current major line; cross-major-only coordinates file no per-coordinate task and emit a stack signal instead. LTS/security findings untouched (their targets are not registry versions) |
| 4 | P2 stack choreography | `watchers/maintenance/maintenance.sh` → filing loop + conf | Stack families: automatic grouping by group-id family (Maven `org.springframework.boot:*` → Spring Boot; npm scoped `@angular/*` → angular), with an optional `MAINT_STACKS` conf override; one main task per stack per project per pass (breaking importance, plan + approval gate); linked tasks via `parentTaskId` + a "WAITING ON" description line |
| 5 | Smoke checks | `tests/watcher.sh` (M family, M20+) + `tests/smoke.sh` rule-presence markers | Red-first TDD per the repo's test-quality rules: each behavior lands together with the check that proves it |

## Outcome breakdown (dependency order → task numbers ascend with pull order)

1. **Outcome 1 — policy boundary in skeleton + task template** (components 1,
   2, part of 5). No dependencies. The classification text lands in both places
   the worker reads; marker checks prove each source carries it.
2. **Outcome 2 — P1 compatible-line targets** (component 3, part of 5).
   Depends on outcome 1 (the task template states compatible-line targets).
3. **Outcome 3 — P2 stack choreography** (component 4, part of 5). Depends on
   outcome 2 (consumes its stack signals; landing it first would have nothing
   to group).
4. **Verification task — created last**, same Todo lane, highest task number:
   the story's lifecycle check (parks itself Blocked at its first run while any
   outcome task is open; re-runs once they land; never Done while outcomes are
   open).

Each outcome task carries its own dependency line, the plan section it
implements, and acceptance criteria including the smoke checks that must flip
red→green and the existing checks (M02/M04/M06/M19 and the full gate suite)
that must stay green.

## Out of scope / follow-ups (noted, not built here)

* **Re-filing the already-parked tasks** after P1/P2 land (analysis discussion
  question 4 — the operator's call; the watcher's dedupe re-files naturally on
  the next scan when a finding truly persists, and the LOCA-140 filter already
  closed the hibernate-jcache CR3 leak).
* **Skeleton re-sync for existing managed projects** — their CLAUDE.md was
  seeded at onboarding; the task-template line reaches their workers now, and
  a re-sync mechanism is a separate concern.
* **The phantom "current" version** for BOM-managed versionless deps (LOCA-142
  findings, follow-up LOCA-143) — scan-side fix, independent of this boundary.

## Design reference

No UI/UX surface: the story changes policy text and watcher logic, with no
screens, visuals or mockups. Per STORY-PROCEDURE.md step 2 the doop design step
applies to stories that involve UI/UX; the design reference for this story is
the decision flow above, and the boundary itself was reviewed and approved by
the operator as text in the LOCA-138 comments.