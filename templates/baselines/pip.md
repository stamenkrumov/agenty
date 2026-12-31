# Baseline profile — Python / pip

Policy text for the Python quality baseline (agenty bootstrap — docs/PLAN-bootstrap-autosetup.md §4.1).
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

One authoritative command — `pytest` (plus the project's build/lint step) — is
the Done gate, run once clean at task end. Targeted `pytest -k` iterations keep
the loop cheap but never substitute for the gate.

## Prerequisites

### gate — Gate command wired
A pytest configuration (`pytest.ini`, `pyproject.toml [tool.pytest]`, or the
project's runner of record) exists and the suite runs clean. Wire it as the
project's Done gate in its instructions.

### unit-tests — Unit tests
Test files exist (`test_*.py`, `*_test.py`, or a `tests/` tree). Absent: stand
up the test layout and a first meaningful test.

### coverage — Coverage floor
Coverage tooling (coverage.py or pytest-cov) with a floor enforced in the
gate. Ratchet rule: floors ratchet toward 100% and are never loosened to make
a red build green. A coverage run present without a floor is
present-but-not-enforced — wire the floor.

### lint — Lint
A linter of record (ruff, flake8, or the project's choice) run inside the
gate. Absent: wire one and keep its warnings at zero.

### hook — Pre-commit hook
A git pre-commit hook (`.githooks/` via `core.hooksPath`, or pre-commit) runs
the fast checks on every commit with a timeout; docs-only commits skip;
`--no-verify` is forbidden. Present-but-not-enforced means the hook file
exists but is not executable or `core.hooksPath` is not set — wire it.

### e2e — E2E setup
End-to-end tests against a live stack, run manually or MCP-driven — not inside
the gate. Absent: stand up the first e2e path.

### deps — Dependency scanning
`pip-audit` (or the project's scanner) wired into the maintenance routine,
plus the framework's maintenance watcher for stable-only upgrade targets.

### version — Version single-sourcing
The version is single-sourced (`pyproject.toml`, `VERSION`, or the package
metadata), bumped before push with a `chore: bump version to X (PRJ-n)`
commit; merges are `--no-ff`.