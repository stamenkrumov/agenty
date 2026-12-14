# agents — the agent adapter registry (LOCA-64)

One directory per known coding agent. This tree is the SOURCE OF TRUTH for
the agent ids the framework can run — `~/.config/agenty/agents.json` lists
them as ordered candidates, and the resolver (`go/cmd/agenty/agents.go`)
refuses an id the registry does not know. It is deliberately a separate
tree from the tool adapters' `adapters/`: tool adapters say which MCP tools
to inject, agent adapters say how to run and observe a coding-agent CLI.
The two registries never mix.

## Entry shape — meta.json

```json
{
  "id": "claude-code",
  "display-name": "Claude Code",
  "binary": "claude",
  "launch-args": [],
  "launch-env": {},
  "ready-pattern": "",
  "proc-pattern": "",
  "idle-markers": [],
  "conv-log-dir": "",
  "prompt-mode": "file",
  "strip-pasted": false
}
```

- `id`, `display-name`, `binary` — REQUIRED, non-empty. The binary is a
  PATH check, never a launch (availability has no side effects).
- `launch-args` / `launch-env` — optional: the argv pieces and environment
  the wrapper hands the agent at spawn.
- `ready-pattern` / `proc-pattern` / `idle-markers` — optional: how the
  watcher recognizes the agent's REPL ready state, its process tree and its
  idle prompts.
- `conv-log-dir` — OPTIONAL capability: where the agent keeps its
  conversation log. An agent without one makes session verify degrade
  honestly (a logged skip), never a fake ready.
- `prompt-mode` / `strip-pasted` — optional: how prompts reach the agent
  and whether `<pasted_content>` blocks are stripped from them.

Unknown keys, missing required keys and wrong types are validation errors
naming the offending file — a half-loaded adapter is never acceptable.

## User plugins

Users add agents the catalog does not have yet under
`~/.config/agenty/agents/<id>/` in the same format. The plugin tree merges
AFTER this one, so a plugin may add a new id or override a shipped one.
The plugin contract and a worked example land with LOCA-70
(`docs/AGENT-PLUGINS.md`, `agents/_template/`).

## What ships today

LOCA-64 lands the mechanism (interface, registry, resolution, seeding).
The `claude-code` adapter is extracted from the wrapper in LOCA-65 — until
then this tree intentionally holds no adapters, and `agents.json` (seeded
from `config/agents.json`) names the ids the story adds: `claude-code`
(LOCA-65), `opencode` and `pi` (LOCA-66).