# Baseline profile — shell-script projects (the linux-phone shape)

Policy text for the shell-script quality baseline (agenty bootstrap,
docs/PLAN-bootstrap-autosetup.md §2.1 and §4.1). A project with no manifest — scripts plus vendored
trees — gets the honest equivalent of the managed-stack baseline, not a copy
of it: **a bootstrap that cannot state a gate for such a project must say so —
a profile that invents a gate the project cannot run is worse than an honest
verdict.** When the gate prerequisite is absent, the verdict is gate-less, and
the report says so plainly.

`agenty bootstrap <dir>` detects the stack and reports which prerequisites are
missing; the filing pass turns each gap into a setup task carrying
this text. Editing this file changes the wording of filed tasks without a
rebuild — the adapters pattern.

## How to read a gap

- **absent** — nothing is wired; the task installs and wires it.
- **present** — met; no task is filed.

(This profile's prerequisites are binary; the tri-state distinction belongs to
the managed stacks.)

## Prerequisites

### gate — Gate command wired
A smoke harness for the recurring operations: a `tests/` tree or a script
named for testing/smoke that exercises the project's repeatable steps.
Absent: the verdict is **gate-less** — say so, and file the harness as the
first setup task; do not pretend a gate exists.

### static-checks — Static checks (shellcheck)
shellcheck is actually set up: a `.shellcheckrc` config, or shellcheck
invoked from a runnable file (script, makefile, CI config). A
`# shellcheck disable=` directive comment or a prose mention is **not** a
setup — the analysis deliberately does not count comments, because a verdict
carried by comments is the dishonesty this profile exists to prevent.
Absent: add `.shellcheckrc` and wire `shellcheck` over the scripts into the
gate.

### unit-tests — Unit tests
Test scripts exist (`tests/`, `*_test.sh`, `test_*.sh`). Absent: stand up a
tests tree with a first harness script.

### vcs — Version control at the root
The root tree is under version control (history, diffability, review). An
explicit operator decision to keep it unversioned is acceptable — record the
decision rather than fight it. Absent: `git init` the root (or file the
operator decision).

### evidence — Evidence discipline pinned
The project's own instructions (AGENTS.md / CLAUDE.md / README.md) pin the
evidence discipline: what proof each task carries, against what baseline.
This is the honest substitute for a machine gate where one cannot run.
Absent: write the discipline into the project's instructions.