# agents — the agent adapter registry (LOCA-64 mechanism; LOCA-65 claude-code; LOCA-66 opencode + pi; LOCA-67 capability-driven operations)

One directory per known coding agent. This tree is the SOURCE OF TRUTH for
the agent ids the framework can run — `~/.config/agenty/agents.json` lists
them as ordered candidates, and the resolver (`go/cmd/agenty/agents.go`)
refuses an id the registry does not know. It is deliberately a separate
tree from the tool adapters' `adapters/`: tool adapters say which MCP tools
to inject, agent adapters say how to run and observe a coding-agent CLI.
The two registries never mix.

Since LOCA-65 the wrapper and every observation surface (spawn gating,
REPL/idle probes, MCP settle, conversation-log checks) read their agent
facts from the resolved adapter — no agent-shaped literal is hardcoded in
the launch or observe path anymore. The compiled-in defaults in
`go/cmd/agenty/agentfacts.go` mirror `claude-code/meta.json` exactly;
`tests/go-agent-defaults.sh` case 1 is the drift guard (a run against the
defaults and a run against the shipped tree must record a byte-identical
invocation).

## Entry shape — meta.json

```json
{
  "id": "claude-code",
  "display-name": "Claude Code",
  "binary": "claude",
  "launch-args": [],
  "launch-env": {},
  "launch-flags": {
    "bare": "--bare",
    "mcp-strict": "--strict-mcp-config",
    "mcp-config": "--mcp-config",
    "tools": "--tools",
    "disallowed-tools": "--disallowedTools",
    "no-skills": "--disable-slash-commands",
    "exclude-dynamic": "--exclude-dynamic-system-prompt-sections",
    "skip-permissions": "--dangerously-skip-permissions"
  },
  "env-roles": {
    "base-url-var": "ANTHROPIC_BASE_URL",
    "api-key-var": "ANTHROPIC_API_KEY",
    "api-key-default": "vllm",
    "model-vars": ["ANTHROPIC_MODEL"],
    "caps": [
      { "var": "CLAUDE_CODE_AUTO_COMPACT_WINDOW", "default": "230000", "clamp": true },
      { "var": "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "default": "230000", "clamp": true, "model-derived": true },
      { "var": "CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS", "env-from": "AGENTY_MAX_SUBAGENTS", "default": "2" }
    ]
  },
  "unset-env": [],
  "ready-pattern": "",
  "proc-pattern": "",
  "idle-markers": [],
  "idle-prompt": "",
  "idle-blank-rests": [],
  "idle-done-line": "",
  "conv-log-dir": "",
  "mcp-cache-dir": "",
  "mcp-servers-file": "",
  "mcp-settle-marker": "",
  "trust-prompt": "",
  "prompt-mode": "file",
  "strip-pasted": false
}
```

- `id`, `display-name`, `binary` — REQUIRED, non-empty. The binary is a
  PATH check, never a launch (availability has no side effects).
- `launch-args` / `launch-env` — optional: the argv pieces (before the
  framework's own flags) and static environment the wrapper hands the
  agent at spawn. Runtime exports (engine URL, model, timeouts) always win
  over `launch-env` on a key conflict.
- `launch-flags` — optional: the flag STRINGS for the roles the wrapper
  decides on (bare, mcp-strict, mcp-config, tools, disallowed-tools,
  no-skills, exclude-dynamic, skip-permissions). An unknown role is a
  validation error; an absent role means "no flag for it" — never a guess.
- `env-roles` — optional: the agent's environment contract.
  `base-url-var` / `api-key-var` name the variables the engine URL and key
  are exported under; `api-key-default` is the fallback key value when
  nothing is exported — and the `{{API_KEY}}` fact for `config-content` /
  `config-files` rendering (Pi declares the dummy `vllm`: Pi rejects an
  empty apiKey in its provider config even against an unauthenticated
  engine); `model-vars` lists every model
  variable; `caps` lists the context-window knobs: `var` (required),
  `default`, `clamp` (an exported value above the model's max_model_len is
  staleness — clamped with a warning), `model-derived` (the default is
  computed as max_model_len − max_model_len/8), `env-from` (the value comes
  from a framework knob instead, e.g. `AGENTY_MAX_SUBAGENTS`). The
  `config-content-var` / `config-content-template` pair (LOCA-235) serves
  agents that take their model ONLY from a config document: the framework
  substitutes `{{MODEL}}` / `{{BASE_URL}}` / `{{API_KEY}}` into the template
  and exports the rendered document under the declared var; half a pair is
  a validation error. The shipped OpenCode adapter is the worked example.
- `config-files` — optional: the file variant of engine wiring (LOCA-236),
  for agents whose config can only arrive as FILES under a config dir.
  `dir-var` names the variable the framework-owned dir is exported under,
  `dir` is that dir (a path template), `files` maps file names to templates
  — the framework substitutes `{{MODEL}}` / `{{BASE_URL}}` / `{{API_KEY}}`,
  rewrites the dir on every spawn (idempotent by construction) and never
  touches the user's own config. The three keys declare together — half a
  block is a validation error. The shipped Pi adapter is the worked example
  (it exports `PI_CODING_AGENT_DIR`).
- `unset-env` — optional: environment variables stripped before exec (and
  in the pane's inner shell string — one list, both surfaces).
- `ready-pattern` / `proc-pattern` / `busy-pattern` / `idle-markers` —
  optional: how the watcher recognizes the agent's REPL ready state, its
  process tree, its mid-turn busy state and its live-activity markers. The
  patterns are Go regexps, compiled at parse time (a bad pattern is a
  validation error naming the file). `busy-pattern` is what the drain's
  mid-turn gate reads (LOCA-135) — the ready footer is persistent chrome, so
  a footer match alone cannot tell "a turn is running" from "waiting for
  input"; `idle-markers` feed the busy signal too.
- `idle-prompt` / `idle-blank-rests` — optional: the prompt glyph the idle
  probe trims and the trailing-rest strings that count as an EMPTY input
  box. No blank-rests declared → the agent is never idle (honest).
- `idle-done-line` — optional: the substring marking FINISHED-turn summary
  lines that persist in pane history (claude-code: `"· done "`). The idle
  probe drops those lines from the live-marker scan — without it a persistent
  completion line sharing a glyph with the live spinner reads an idle session
  as working forever (LOCA-263). Not declared → no filtering.
- `conv-log-dir` — OPTIONAL capability: where the agent keeps its
  conversation log. `{{HOME}}` and `{{PROJECT_ESC}}` are the only accepted
  placeholders (an unknown one is a validation error). An agent without one
  makes session verify degrade honestly, never a fake ready — and since
  LOCA-67 the spawn LOGS the gap once ("submission verify skipped — agent
  … declares no conversation-log dir"), never silently.
- `mcp-cache-dir` / `mcp-settle-marker` — OPTIONAL capabilities: where the
  agent caches its per-server MCP logs and what "connected" looks like
  inside them (same placeholders as `conv-log-dir`). Without them the spawn
  logs one honest skip and sends the prompt.
- `mcp-servers-file` — OPTIONAL capability: where the agent registers its
  MCP servers; the tools resolver (`agenty tools check` / `list`) reads it
  to judge availability (LOCA-80). Same placeholders, but the file is
  machine-wide, so `{{PROJECT_ESC}}` expands to empty. Without it every
  tool reads as missing (honest, never guessed) and the probe names the gap.
- `trust-prompt` — optional: the folder-trust menu text the spawn accepts
  with Enter. Absent → the check never fires.
- `prompt-mode` / `strip-pasted` — optional: how prompts reach the agent
  and whether `<pasted_content>` blocks are stripped from them.

Unknown keys, missing required keys and wrong types are validation errors
naming the offending file — a half-loaded adapter is never acceptable.

## Resolution — two surfaces, one honesty rule

- **Launch** (the wrapper): no `agents.json` seeded → the compiled-in
  claude-code defaults (an unseeded machine is today's world). A config
  error or a refusal is a hard die naming the reason — a launch surface
  never guesses.
- **Observation** (probes, spawn gating, the custom-watcher engine, the
  rotation watcher's per-pass refresh): the same defaults with no config,
  but a broken config or a refusal warns ONCE on stderr and falls back —
  the watcher must keep observing, and logging honestly about what it
  cannot see, rather than die.

## User plugins

Users add agents the catalog does not have yet under
`~/.config/agenty/agents/<id>/` in the same format. The plugin tree merges
AFTER this one, so a plugin may add a new id or override a shipped one.
The full contract — every meta.json field, the validation rules, the merge
order — is `docs/AGENT-PLUGINS.md` (LOCA-70); `agents/_template/` is the
worked example users copy and fill in. A directory whose name starts with
`_` is NEVER loaded — the loader skips it before reading its meta.json —
which is what keeps `_template/` itself inert in this tree (and a
half-filled template in a user's plugin tree from breaking loading).

## What ships today

LOCA-64 landed the mechanism (interface, registry, resolution, seeding);
LOCA-65 extracted every Claude-shaped fact into the first shipped adapter,
`claude-code/` — the wrapper's launch path and the observation path both
run through it, with the parity harnesses passing UNMODIFIED as the proof.

LOCA-66 ships the two remaining ids `agents.json` names, researched against
the real CLIs (opencode 1.19.6 and pi 1.10.0 — live tmux + `pstree` captures
on 2026-12-14; pinned by `TestAgentsShipped*` and harness case 3):

- `opencode/` — the persistent-footer ready pattern (`ctrl+p commands`,
  present in every state) and the `esc interrupt` work marker (present while
  a request is in flight, gone after). NO `conv-log-dir`: opencode keeps its
  history in SQLite (`~/.local/share/opencode/opencode.db`), so session
  verify degrades honestly instead of scanning a log tree that does not
  exist. Its `▣ agent · model` line is message metadata — it persists after
  work with a frozen duration — and is deliberately NOT a marker.
- `pi/` — the editor border as ready chrome (`^──{10,}`: drawn once the TUI
  is up and present idle AND mid-work, since the bottom border stays bare —
  it is not an idle gate), the `Working` work marker, and the conversation
  directory `~/.pi/agent/sessions/--<cwd>--/` (one flat JSONL per session —
  exactly what the verify probes scan). Known edge: pi folds `\` and `:`
  into that directory name too, while `{{PROJECT_ESC}}` folds only `/` — a
  project path containing those characters diverges (never seen on this
  framework's projects; revisit if one appears).

LOCA-67 made the honesty rule operational: the watcher's operations branch
on capabilities, never on agent ids (a static smoke guard pins the watcher
paths), and a verify the adapter cannot support is logged once per spawn —
"submission verify skipped" — instead of failing silently or promising a
stuck-guard reclaim that cannot see the adapter. The non-claude end-to-end
proof is `tests/watcher.sh` S33–S35: a plugin-only stub adapter (its own
ready/proc/idle/conv facts, no claude directory anywhere) driven through
the Go watcher — spawn, ready, Monitor C idle reclaim, CONTINUE rotate —
plus the two degraded shapes (required keys only; ready but no conv-log-dir).

Both declare `prompt-mode: file` (the spawn types the prompt into the TUI)
and nothing else: no launch flags and no env contract yet (the engine
wiring lands with LOCA-73), and no idle-prompt/blank-rests — their input
boxes do not fit the fixed 3rd-from-bottom idle geometry. Since LOCA-67 the
watcher's operations are proven capability-driven end to end (the S33–S35
stub-adapter scenarios drive a foreign REPL through spawn, ready, idle
reclaim and CONTINUE rotation), so "never idle" for opencode and pi is now
purely adapter data: declare the geometry once their input boxes are
researched and the watcher picks it up with no code change.