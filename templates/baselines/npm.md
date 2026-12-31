# Baseline profile — npm / Node (Angular or plain SPA shape)

Policy text for the npm quality baseline (agenty bootstrap — docs/PLAN-bootstrap-autosetup.md §4.1).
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

One authoritative command — `npm test` plus `npm run build` (or the project's
gate of record) — is the Done gate, run once clean at task end. Fast lanes
(single test files, `tsc --noEmit`) keep iteration cheap but never substitute
for the gate.

## Prerequisites

### gate — Gate command wired
The package's `test`/`build` scripts are the gate. Verify they run clean;
wire them as the project's Done gate in its instructions.

### unit-tests — Unit tests
Unit test files exist (`*.test.*`, `*.spec.*`, or a `tests/` tree). Absent:
stand up the test runner and a first meaningful test.

### coverage — Coverage floor
Coverage tooling (jest/vitest/c8) with a floor enforced in the test script.
Ratchet rule: floors ratchet toward 100% and are never loosened to make a red
build green. A coverage tool present without a floor is present-but-not-
enforced — wire the floor, do not re-install the tool.

### lint — Lint
ESLint (or the project's lint of record) plus `tsc --noEmit` as a hard binary
gate, run inside the gate.

### arch-tests — Architecture tests
Architecture conformance suites (e.g. `jest.architecture.config.js`): the
structure is tested, not just the behavior. Absent: add a first suite pinning
the project's layering rules.

### hook — Pre-commit hook
A git pre-commit hook (`.githooks/` via `core.hooksPath`, or husky) runs the
fast checks on every commit with a timeout; docs-only commits skip;
`--no-verify` is forbidden. Present-but-not-enforced means the hook file
exists but is not executable or `core.hooksPath` is not set — wire it.

### e2e — E2E setup
Playwright or Cypress with smoke lanes, run manually or MCP-driven — not
inside the gate, because e2e needs the live stack. Absent: stand up the e2e
suite and a first smoke spec.

### deps — Dependency scanning
`npm audit --audit-level=high` (or the project's scanner) wired into the
maintenance routine, plus the framework's maintenance watcher for stable-only
upgrade targets.

### version — Version single-sourcing
The version is single-sourced (`package.json` or `VERSION`), bumped before
push with a `chore: bump version to X (PRJ-n)` commit; merges are `--no-ff`.