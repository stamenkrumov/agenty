# Plan — project quality baseline: mandatory bootstrap autosetup (LOCA-273)

**Status:** plan for story LOCA-273 — the source of the outcome breakdown in §6.
**Task:** LOCA-273 (Story, "Self-monitoring and autoimprovements" sprint).
**Design:** doop canvas `MgQy45lKWS`, page "Bootstrap autosetup (LOCA-273)"
(frames named in §5 — filled when the design lands, per the story procedure).

## 1. Problem

Every project agenty starts managing begins with its quality tooling at zero
and builds it up by hand, project by project, over however many months the
owner invests. The process rules already travel with the framework — the
worker skills carry TDD, the verification-gate discipline, the Done gate,
the git flow — and `templates/AGENTS.skeleton.md` gives every new project
the same instruction-file shape. What does NOT travel is the *tooling
baseline*: the gate command that is actually wired, the coverage thresholds
that are actually enforced, the lint and architecture tests, the e2e suite,
the commit hook that runs the checks.

The result is visible on this machine today. The operator's mature projects
(vodoravno, value-screener) carry a deep, ratcheted quality stack built over
months; zasmeni carries the same *shape* of machinery at scaffold stage; and
a genuinely new project joins with none of it. The framework's promise —
"when the product tasks start to be developed their quality is measurable and
regression is caught at build time" — currently holds only for the projects
whose owners happened to build the stack.

The operator's ask (LOCA-273): translate the good practices proven on these
projects into a fundamental framework-level capability, mandatory for every
new project, so every user gets the minimum quality baseline out of the box
and can focus on product work.

## 2. Findings — what the sibling projects enforce

Analyzed 2026-12-31 from the repos themselves (worker instructions, build
files, hooks, CI configs, test trees). Four watched projects:

| Project | Stack | Gate of record |
|---|---|---|
| vodoravno | Java 25 / Spring Boot 4.2 (Gradle) + Angular 19, dual white-label variants | `./gradlew clean build` (~4 min, 1914 backend tests) |
| value-screener ("Screeto") | Java 25 / Spring Boot 4.2 (Gradle) + Angular 22 SPA | `./gradlew clean build -PskipMutation` |
| zasmeni | Java 25 / Spring Boot 4.2 (Gradle) + Angular 22, scaffold stage | `./gradlew clean build` |
| linux-phone | shell scripts + vendored pmaports + vendored device binaries, hardware-in-the-loop | none — no repo-wide gate (root unversioned; each task carries its own evidence gate) |

### 2.1 The common pattern — the baseline worth generalizing

Every mature project converges on the same shape, independently:

1. **One authoritative gate.** A single clean-build command is the Done
   gate, run once clean at task end; targeted iteration runs are split out
   into fast lanes (`testFast`, `test -x testAngular`, frontend unit tests)
   so iteration stays cheap but the gate is never substituted by a targeted
   green run.
2. **A per-commit safety net.** A git pre-commit hook (husky or
   `.githooks/` via `core.hooksPath`) runs the fast checks on every commit
   with a timeout; docs-only commits skip; `--no-verify` is forbidden.
3. **Coverage with ratcheted thresholds.** JaCoCo line floors (94–97%) and
   frontend coverage floors (jest/vitest), enforced in `check`, ratcheted
   toward 100% — with the standing rule "never loosen a threshold to make a
   red build green". value-screener also ratchets Checkstyle warning caps
   down to zero.
4. **Architecture tests.** ArchUnit layer-dependency suites (value-screener
   carries 11), frontend conformance suites (vodoravno's
   `jest.architecture.config.js`), design-contract tests — the structure is
   tested, not just the behavior.
5. **Lint and static analysis in the gate.** Checkstyle (main + test source
   sets), ESLint/angular-eslint, `tsc --noEmit` spec type-check as a hard
   binary gate.
6. **In-memory substitution so the gate needs no external services.** H2
   replaces MySQL in tests; Testcontainers integration lanes exist but are
   opt-in (`-Dtestcontainers.enabled=true`).
7. **Build-artifact guards.** Single-jar guard + `Start-Class` manifest
   assertion (zasmeni's Dockerfile), boot-jar-contains-SPA verification
   (value-screener), appVersion drift-guard between build files and the
   running stacks (vodoravno's `en-drift-guard.sh`).
8. **E2E against a live stack.** Playwright suites with smoke grep lanes,
   visual regression and axe accessibility (vodorarno: 4 projects, 35
   specs; value-screener: 35 specs) — run manually/MCP-driven, not inside
   the gate, because they need the live stack.
9. **Dependency security.** OWASP dependency-check (CVSS ≥ 7 fails the
   build), `npm audit --audit-level=high`, plus the framework's own
   maintenance watcher for NVD triage and stable-only upgrade targets.
10. **Incident-derived assertions.** Dated failures become permanent tests
    (zasmeni's `ComposeRestartPolicyTest` after the 2026-10-24 reboot
    failure; vodoravno's `SpellingGuardTest`).
11. **Version single-sourced, bumped before push.** `VERSION`/build-file
    version as the source of truth; `chore: bump version to X (PRJ-n)`
    commits; `--no-ff` merges; untracked `HANDOFF.md` session pointers.

The process half of this list (TDD, targeted-vs-gate runs, Done gate, git
flow, handoff, board discipline) already lives in the agenty skills and the
AGENTS skeleton. The **tooling half** — items 1, 3–10 as *configured,
enforcing machinery* — is what each project built by hand and what a new
project starts with none of.

**The outlier — linux-phone.** The hardware-in-the-loop project fits none of
the eleven: the root is deliberately unversioned, pmbootstrap builds are
per-task work, and the Done gate is per-task prose plus attached evidence
(measurement files against a pinned baseline, build logs, screenshots). Its
quality discipline is real but lives in conversation memory (the HANDOFF
technique corpus) and skill discipline — nothing machine-checkable would
catch a regression: ~50 shell scripts with zero shellcheck, no test framework,
no hooks. The baseline profile for this shape is therefore not "wire the
gate" but the honest equivalent: static checks over the scripts (shellcheck),
a smoke harness for the recurring operations, version control for the root
tree (or an explicit operator decision to keep it unversioned), and the
evidence discipline pinned in the project's own instructions. A bootstrap
that cannot state a gate for such a project must say so — a profile that
invents a gate the project cannot run is worse than an honest verdict.

### 2.2 Gaps observed everywhere

- **No remote CI on any project** — enforcement is the local hook + the
  Done gate; nothing verifies a push. (Accepted locally: "we build only
  locally" — value-screener SCRE-540 retired Bitbucket Pipelines.)
- **Mutation gates suspended machine-wide** by operator policy
  (`MUTATION-SUSPENDED.md`); configured floors are aspirational on this box.
- **E2E is never inside the gate** (needs a live stack) — a regression in a
  critical flow can pass a green build.
- **zasmeni has no coverage tooling at all yet**; frontend unit tests are
  deliberately outside its gate (green-on-browserless-hosts trade-off).
- **Guard scripts are per-task discipline, not aggregated** (vodorarno's
  13 `test/` scripts run ad hoc except the CI-wired api-contract guard).
- **linux-phone has no machine-checkable quality at all** — no VCS at the
  root (no history, no diffability, no review), no lint, no tests, no hooks;
  its dependency/license review is manual and lives in conversation memory.

## 3. Concept — bootstrap autosetup

The framework gains a **project bootstrap** capability with four moving
parts, built on machinery that already exists:

1. **Analysis** — for every project the machine watches, a deterministic
   pass reads the project's manifests and tooling configs, detects its stack
   against a baseline profile, and lists the quality prerequisites the
   project is missing. Deterministic, not agent-driven: the scan is fast,
   hermetic, testable in the suite, and the detection questions (is there a
   gate? a coverage config? a lint config? a hook? an e2e suite?) are
   manifest questions. The deep, judgment-heavy review stays where it
   already lives — the agent-driven audit scan — and bootstrap findings join
   that store (§3.4).
2. **Mandatory setup tasks** — every missing prerequisite becomes a task in
   the project board's **maintenance sprint's Todo lane**, filed by the
   existing ensure-if-missing sprint mechanism (LOCA-37), deduplicated
   against open tasks, and carrying the stack-specific policy text (the
   target tool, the wiring point, the ratchet rule, the verification
   command). These are mandatory: a new project's board has no product
   sprints yet, so the maintenance sprint — created at first filing, hence
   the newest — is pulled first; on boards whose product sprints are newer,
   sprint ordering lets bootstrap catch up behind live work, which is the
   honest behavior for an existing project.
3. **The mandatory skill** — a framework-level skill (`quality-baseline`)
   attached to every worker workflow, telling each worker session what its
   project's baseline contract is and holding it to it: the pinned gate
   command, what the gate must cover, the ratchet rule, and the
   incident-derived-guard-test pattern. The project-specific values (gate
   command, thresholds, ports) land in the project's own AGENTS.md via an
   extended skeleton — process in the skill, values in the project file, the
   split the skeleton already establishes.
4. **Surfacing** — bootstrap findings land in the **audit findings store**
   (a new `bootstrap` area), so they appear where findings already appear:
   the `agenty audit` CLI face, the hint line under status commands, and the
   web UI Audit screen. The dashboard grows a per-project **baseline card**:
   analyzed / setup tasks open / baseline met, with the warnings a project
   carries. CLI mode gets the same through `agenty bootstrap --status` and
   the audit face.

The operator's framing, kept: the minimum quality baseline is a *framework
guarantee*, not a project's homework. A project joins agenty; the framework
analyzes it, files the setup, tracks it in the audit, and holds every worker
session to the baseline contract until the stack is real.

## 4. Components

### 4.1 The analysis core (`agenty bootstrap`)

- Stack detection from manifests: Gradle (`build.gradle*` + settings),
  npm/Angular (`package.json`, `angular.json`), Go (`go.mod`), pip
  (`pyproject.toml`/`requirements*.txt`), shell-script projects (no manifest
  — the linux-phone shape: scripts + vendored trees), plus "unknown".
- Baseline profiles: one per stack, defining the prerequisite checklist —
  gate command wired, unit tests, coverage floor, lint, architecture tests,
  pre-commit hook, e2e setup, dependency scanning, artifact guards, version
  single-sourcing. Detection is a small declarative table per profile in Go;
  the policy text that travels with filed tasks lives in markdown profiles
  (`templates/baselines/<stack>.md`, deployed beside the adapters), so the
  task wording is editable without a rebuild — the adapters pattern.
- Gap checks answer, per prerequisite: present / absent / present-but-not-
  enforced (e.g. a jest config exists but no coverage floor; a Playwright
  config exists but no smoke lane). The distinction matters: filed tasks say
  "wire it into the gate", not "install it".
- State: `~/.local/state/agenty/bootstrap/<slug>.json` — last analysis,
  detected stack, gaps, filed task ids, baseline-met verdict. Idempotent:
  re-running refreshes, never duplicates (the task-filing dedupe covers the
  board side; the state file covers the local side).

### 4.2 The scan pass and its scheduling

- `agenty bootstrap scan` — walks every mapped project (the same map the
  watcher and the maintenance watcher read), analyzes the never-analyzed and
  the stale, files setup tasks, records findings. Same idle gating as the
  maintenance watcher (a box busy with product work is not interrupted);
  same "failure never aborts the pass, degrade per project" discipline.
- `agenty bootstrap <dir>` — the same path for one project, on demand: the
  manual trigger for "I just added this project".
- `agenty bootstrap --status` — the decision table: per project, stack,
  last pass, open gaps, filed tasks, baseline verdict.
- Scheduling: a dedicated systemd user timer (`agenty-bootstrap.timer`),
  daily by default — bootstrap is a rare event (a project joins), and the
  on-demand path covers everything between passes. The maintenance watcher
  is NOT extended: dependency currency and project onboarding are different
  jobs with different cadences, and the timer pattern is established.

### 4.3 Task filing

- Target: the project board's maintenance sprint — ensure-if-missing by the
  operator's canonical name (`Maintanance`, case-insensitive exact match;
  the LOCA-4-era `Maintenance` legacy alias is kept, no rename, no
  duplicate), Todo lane, per LOCA-37's routing rule (mandatory setup is
  critical, never Backlog).
- One task per missing prerequisite, in dependency order (the gate wiring
  before the thresholds that ride on it), each carrying: the stack profile's
  policy text, the detection evidence (what was checked and found absent),
  the verification command that proves the prerequisite, and the ratchet
  rule where a threshold is involved.
- Dedupe: an open task already covering a prerequisite suppresses a repeat
  filing (the MAINT-FP pattern); a prerequisite that reappears after a task
  was closed re-files.
- Board access stays MCP-first for the worker side; the filing side is the
  framework's own API client (the maintenance watcher's existing path).

### 4.4 Audit integration and the faces

- The audit findings store grows a `bootstrap` area (the ingest enum takes
  the new value; old findings stay valid). One finding per project per open
  gap: title = the prerequisite, detail = the evidence + the filed task
  number once filed, severity warning (error only for a project whose gate
  cannot run at all), status lifecycle as today (new → seen → applied →
  dismissed — dismissal is how an operator says "this project deliberately
  skips that prerequisite", recorded, not argued with).
- The faces are the existing ones — that is the point: `agenty audit` (list,
  interactive view, `--json`), the hint line under `agenty watch --status`
  and friends, the web UI Audit screen (area chip, counts, badge). No new
  screen to maintain; the baseline card on the dashboard is the one new
  face, reading the bootstrap state store through the panel API.
- The CLI warnings: `agenty bootstrap --status` renders the per-project
  table; the audit face carries the findings; both are covered by the
  existing audit CLI patterns (hermetic tests with throwaway HOMEs).

### 4.5 The skill, the skeleton, the digest

- `templates/skills/quality-baseline.md` — attached to the worker and
  maintenance workflows: the baseline contract (pinned gate command, what
  the gate must cover, ratchet rule, guard-test pattern, "do not duplicate a
  filed bootstrap task — work it through the normal loop").
- `templates/AGENTS.skeleton.md` grows a **Quality baseline** section: the
  per-project values the skill reads (gate command, coverage floors, lint
  config, arch-test suites, e2e lane, hook wiring, deploy drift-guard) —
  placeholders filled per stack from the baseline profile, the skeleton's
  existing fill-in flow.
- The context digest (`agenty context`) carries the project's bootstrap
  state — a baseline line (stack, verdict, open gaps) — so a worker session
  sees the project's quality state before adopting, the same way it sees the
  board and git state today.

## 5. Design reference (doop)

Canvas `MgQy45lKWS`, page "Bootstrap autosetup (LOCA-273)" — frames:

- **63 · Bootstrap — audit screen, bootstrap findings** (`p3tSXBDXXK`) —
  the existing Audit screen carrying `bootstrap` findings: area chip,
  severity stats, per-finding row with the filed setup task and
  View-task/Dismiss actions. Design reference for LOCA-280.
- **64 · Bootstrap — dashboard, project baselines card** (`_kRkfAL0_u`) —
  the one new dashboard face: per-project baseline rows (analyzed / setup
  open / needs-a-decision) plus the four summary stat cards. Design
  reference for LOCA-280.
- **65 · Bootstrap — CLI: status, analyze, hint line** (`aaRcF88F1f`) —
  `agenty bootstrap --status` decision table, the one-shot `agenty
  bootstrap <dir>` invocation, and the audit hint line under status
  commands. Design reference for LOCA-278 and LOCA-280.

## 6. Outcome breakdown

Created in the active sprint's Todo lane per the story procedure, in
dependency order (task numbers ascend with pull order); the verification
task is created last and carries the Blocked-parking lifecycle rule.

- **LOCA-277** — analysis core: stack detection, baseline profiles, gap
  checks, `agenty bootstrap <dir>`, state file (§4.1). No dependency.
- **LOCA-278** — filing + `scan`/`--status` + daily timer: maintenance
  sprint ensure-if-missing, Todo lane, dedupe, dependency-ordered filing
  (§4.2, §4.3). Depends on LOCA-277.
- **LOCA-279** — mandatory `quality-baseline` skill, `AGENTS.skeleton.md`
  Quality-baseline section, context-digest bootstrap line (§4.5). Depends
  on LOCA-277; parallel with LOCA-278.
- **LOCA-280** — audit `bootstrap` area + audit faces + dashboard
  baseline card (§4.4), per design frames 63/64/65. Depends on LOCA-278.
- **LOCA-281** — verification: whole path on the deployed system (§7),
  created last, carries the Blocked-parking lifecycle rule. Depends on
  LOCA-277–280.

## 7. Verification

Per outcome task, the project's gate applies (one full `tests/smoke.sh`
green at each task's end, deployed health checks pass). The bootstrap
machinery is hermetic by construction: stack detection and gap checks run
against fixture repos in throwaway dirs; the scan pass runs against a fake
board and a fake state dir; the filing dedupe is tested with an open-task
fixture. The audit faces ride the existing `tests/audit.sh` patterns. The
final verification task exercises the whole path on the deployed system:
a fixture project joins the map, the pass files its setup tasks into the
maintenance sprint, the findings surface on the audit screen and the CLI,
and the baseline card reflects the state.