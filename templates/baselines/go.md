# Baseline profile — Go

Policy text for the Go quality baseline (agenty bootstrap — docs/PLAN-bootstrap-autosetup.md §4.1).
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

One authoritative command — `go test ./...` plus `go build ./...` (or the
project's gate of record) — is the Done gate, run once clean at task end.
Targeted `go test -run` iterations keep the loop cheap but never substitute
for the gate.

## Prerequisites

### gate — Gate command wired
The module builds and tests clean. Verify `go build ./...` and
`go test ./...` pass; wire them as the project's Done gate in its instructions.

### unit-tests — Unit tests
`*_test.go` files exist next to the code. Absent: stand up the first test
package and a meaningful test.

### coverage — Coverage floor
`go test -coverprofile` with a floor enforced in the gate script. Ratchet
rule: floors ratchet toward 100% and are never loosened to make a red build
green. A coverage run present without a floor is present-but-not-enforced —
wire the floor.

### lint — Lint
`go vet` plus golangci-lint (or the project's linter of record) run inside the
gate. Absent: wire `go vet` at minimum and add the project's linter.

### arch-tests — Architecture tests
Architecture tests pinning the project's layering and dependency direction
(e.g. internal package boundaries). Absent: add a first suite.

### hook — Pre-commit hook
A git pre-commit hook (`.githooks/` via `core.hooksPath`) runs the fast checks
on every commit with a timeout; docs-only commits skip; `--no-verify` is
forbidden. Present-but-not-enforced means the hook file exists but is not
executable or `core.hooksPath` is not set — wire it.

### e2e — E2E setup
End-to-end tests against a live stack (build tags or a separate e2e package),
run manually or MCP-driven — not inside the gate. Absent: stand up the first
e2e path.

### deps — Dependency scanning
`govulncheck` (or the project's scanner) wired into the maintenance routine,
plus the framework's maintenance watcher for stable-only upgrade targets.

### version — Version single-sourcing
The version is single-sourced (`VERSION` or a version file), bumped before
push with a `chore: bump version to X (PRJ-n)` commit; merges are `--no-ff`.