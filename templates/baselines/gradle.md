# Baseline profile — Gradle / JVM (Spring Boot shape)

Policy text for the Gradle quality baseline (agenty bootstrap — docs/PLAN-bootstrap-autosetup.md §4.1).
`agenty bootstrap <dir>` detects the stack and reports which prerequisites are
missing; the filing pass turns each gap into a setup task carrying
this text. Editing this file changes the wording of filed tasks without a
rebuild — the adapters pattern.

## How to read a gap

Every prerequisite answers one of three states:

- **absent** — nothing is wired; the task installs and wires the tool.
- **present-but-not-enforced** — the tool exists but the gate does not run it;
  the task wires it into the gate, never re-installs it.
- **present** — met; no task is filed.

The verdict stays honest: a project whose gate cannot run at all is told so,
never handed an invented gate.

## The gate of record

One authoritative command — `./gradlew clean build` — is the Done gate, run
once clean at task end. Targeted iteration runs (`testFast`, single-module
test tasks) are split out so iteration stays cheap, but a targeted green run
never substitutes for the gate.

## Prerequisites

### gate — Gate command wired
The Gradle wrapper is the gate. Verify `./gradlew clean build` runs clean;
wire it as the project's Done gate in its instructions.

### unit-tests — Unit tests
Test sources exist next to the code (`src/test/java`, `src/test/kotlin`).
Absent: stand up the test source set and a first meaningful test.

### coverage — Coverage floor
JaCoCo (or equivalent) with a line floor enforced in `check`. Ratchet rule:
floors ratchet toward 100% and are never loosened to make a red build green.
Absent: add the coverage plugin and an initial floor at the measured level.

### lint — Lint
Checkstyle (main + test source sets) or the project's lint of record, run
inside the gate. Warning caps ratchet down to zero where the project sets them.

### arch-tests — Architecture tests
ArchUnit (or equivalent) layer-dependency suites: the structure is tested,
not just the behavior. Absent: add a first suite pinning the project's
layering rules.

### hook — Pre-commit hook
A git pre-commit hook (`.githooks/` via `core.hooksPath`, or husky) runs the
fast checks on every commit with a timeout; docs-only commits skip;
`--no-verify` is forbidden. Present-but-not-enforced means the hook file
exists but is not executable or `core.hooksPath` is not set — wire it.

### e2e — E2E setup
Playwright (or the project's e2e of record) with smoke grep lanes, run
manually or MCP-driven — not inside the gate, because e2e needs the live
stack. Absent: stand up the e2e project and a first smoke spec.

### deps — Dependency scanning
OWASP dependency-check (CVSS ≥ 7 fails the build) or the project's scanner,
plus the framework's maintenance watcher for NVD triage and stable-only
upgrade targets.

### artifacts — Artifact guards
Build-artifact guards: single-jar guard, `Start-Class` manifest assertion,
boot-jar-contains-frontend verification, version drift-guard between build
files and the running stacks — whichever shape the project's artifacts take.

### version — Version single-sourcing
The version is single-sourced (build file or `VERSION`), bumped before push
with a `chore: bump version to X (PRJ-n)` commit; merges are `--no-ff`.