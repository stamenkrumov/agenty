# Baseline profile — unknown stack

Policy text for projects whose stack the analysis cannot detect (agenty
bootstrap, docs/PLAN-bootstrap-autosetup.md §4.1).

## The honest verdict

When no manifest is recognized — no Gradle build, no `package.json`, no
`go.mod`, no `pyproject.toml`/`requirements*.txt`, and no shell scripts —
the analysis reports stack **unknown** and verdict **unknown**, and files
nothing. The baseline cannot be stated for a project whose shape is not
recognized, and inventing one would be the dishonesty this capability exists
to prevent.

## What resolves it

- The project grows a manifest (any recognized stack) — the next analysis
  detects it and states that stack's baseline.
- The operator records the stack and its gate of record in the project's own
  instructions (AGENTS.md), which is where a human decision about a
  non-standard project belongs.
- The project is genuinely script-only — it will be detected as the shell
  stack once any `.sh` file is present, and the shell profile's honest
  verdict applies.