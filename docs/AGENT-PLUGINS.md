# Agent plugins — run the agents the catalog does not have yet

The framework ships three **agent adapters** — `claude-code`, `opencode`
and `pi` — one directory each under the registry's shipped tree. A
**plugin** is your own adapter directory: the same `meta.json` contract,
placed under `~/.config/agenty/agents/<id>/`, where the registry merges it
**after** the shipped tree. A plugin may add an agent id the catalog does
not have, or override a shipped one — for that id, your file wins.

Two registries, never mixed: this doc is about **agent** adapters (how to
run and observe a coding-agent CLI). The **tool** adapters under
`adapters/` (which MCP tools to inject) are a different tree with their
own contract — unlike tool adapters, the agent registry reads only
`meta.json`; extra files in an adapter directory (a README, notes) are
ignored by the loader.

## How an agent resolves (30-second version)

- `~/.config/agenty/agents.json` lists ordered `candidates` and a
  `selected` pin. (Set `AGENTY_CONFIG_DIR` to move the whole config
  directory.)
- Resolution — ONE algorithm every surface asks through (wrapper,
  watcher, CLI, wizard, panel): `selected` if available → else the first
  available candidate → else a refusal naming every candidate with its
  reason. Never silence, never a guess.
- An unknown id in `selected` is a hard config error naming the id; an
  unknown id in `candidates` is reported (and skipped), never fatal. A
  missing `agents.json` is a refusal naming the path — the installer seeds
  it; nothing resolves until then.
- Changes need no restart: the watcher reloads the registry on every pass;
  the CLI, panel and wizard read on demand; the wrapper on every spawn.

## Adding a plugin — the walkthrough

The framework ships a worked example, `agents/_template/` (inert where it
ships — see "The `_` rule" below). Copy it and fill it in:

1. `cp -r <share>/agents/_template ~/.config/agenty/agents/my-agent`
   (the share tree is `~/.local/share/agenty/agents` in a normal install).
2. Edit `meta.json`: `id` (match the directory name), `display-name`,
   `binary` — the CLI your agent runs.
3. Add `my-agent` to the `candidates` list in `agents.json`, and pin it
   with `selected` if you want it to win over the fallback chain.
4. Verify with the CLI — the catalog, the availability report, the pin:

   ```
   agenty agents list        # your row: source "plugin", state "ok"
   agenty agents check       # per-agent availability (check --probe adds versions)
   agenty agents select my-agent
   agenty agents current     # the resolved agent and the resolution reason
   ```

   The panel's **Agents** screen shows the same catalog rows (with the
   source and availability) and pins through the same write path.

Availability is a **PATH check** (`exec.LookPath`) — the binary is never
launched to decide it. `check --probe` is the deeper check: it runs
`<binary> --version` and reports the first line; a binary that never
answers, or answers nothing, is reported as a probe failure — never a
guessed version.

## The contract — `meta.json`, field for field

Every key the loader accepts. The validation is strict on both trees: an
unknown key is an error, a missing required key is an error, a wrong type
is an error — and every error **names the offending file**. A
half-loaded adapter is never acceptable.

### Required — non-empty strings

| key | meaning |
|---|---|
| `id` | the agent's registry id. By convention it matches the directory name; the loader reads it from the file, not the directory. |
| `display-name` | the human-readable name (CLI, panel, startup banner). |
| `binary` | the CLI to run — resolved on PATH, never launched for availability. |

### Optional strings

| key | meaning |
|---|---|
| `ready-pattern` | Go regexp matching the REPL's ready state (the TUI is drawn). Compiled at parse time — a bad pattern is a load error naming the file. No pattern → the agent is never judged "ready" (honest, never faked). |
| `proc-pattern` | Go regexp matching the agent's process tree (compiled at parse time, same error rule). No pattern → the watcher can never see the agent as RUNNING. **Known limitation (open):** without a proc-pattern, zombie reclaim currently cannot distinguish "dead" from "cannot judge" and may reclaim live sessions — declare one whenever your agent has a stable process name. |
| `busy-pattern` | Go regexp matching the REPL's BUSY state — text that is on screen ONLY while a turn is running (compiled at parse time, same error rule). The drain's mid-turn gate and the submission window's in-window busy channel need it: the ready footer is persistent chrome — claude shows it mid-turn too — so a footer match alone cannot tell "idle boundary" from "a turn is running". No pattern → the busy signal falls back to `idle-markers`. |
| `idle-prompt` | the prompt glyph the idle probe trims from the pane's last line. |
| `idle-done-line` | the substring marking FINISHED-turn summary lines that PERSIST in the pane history after the turn ends (claude-code: `"· done "`, as in the persistent `"✻ Cooked for 1m 31s · done 12:11 AM"`). The idle probe drops the lines carrying the token from the live `idle-markers` scan — without it, a persistent completion line sharing a glyph with the live spinner reads an idle session as "working" forever (LOCA-263, the 2026-12-30 incident). Not declared → no filtering: every marker scans the whole window (honest for agents whose completion summaries share no glyph with a live marker). |
| `conv-log-dir` | where the agent keeps its conversation log — an OPTIONAL capability. Accepts the `{{HOME}}` and `{{PROJECT_ESC}}` placeholders. No directory → session verify degrades honestly: the spawn logs one line ("submission verify skipped — agent … declares no conversation-log dir"), and the verify window instead watches the pane's busy signal — a running turn counts as proof the Enter landed, so a fast turn no longer reads as a lost Enter and the prompt is never re-typed into a working session. Only when no evidence appears at all does the not-submitted error name the missing capability and what was observed, instead of promising a reclaim that cannot see it. |
| `mcp-cache-dir` | the agent's per-server MCP log cache root (same placeholders) — OPTIONAL capability. |
| `mcp-servers-file` | where the agent registers its MCP servers — the tools resolver reads it for availability (the shipped claude-code adapter declares `{{HOME}}/.claude.json`). Same placeholders, but the file is machine-wide, so `{{PROJECT_ESC}}` expands to empty. Not declared → every tool reads as missing (honest, never guessed) and `tools check --probe` reports the gap instead of confirming a server. |
| `mcp-settle-marker` | the log line inside that cache that means "connected". Without cache dir + marker, the spawn logs one honest "settle skipped" line and sends the prompt. |
| `trust-prompt` | the folder-trust menu text the spawn accepts with Enter. Absent → the check never fires. |
| `prompt-mode` | how prompts reach the agent; the shipped adapters declare `file` (the prompt-file mode — the spawn types the prompt into the TUI). |

### Optional lists — arrays of strings

| key | meaning |
|---|---|
| `launch-args` | static argv pieces handed to the binary, right after it and before the framework's own flags. |
| `idle-markers` | markers of LIVE activity — what separates work from rest in the pane. |
| `idle-blank-rests` | post-glyph suffixes that mean an EMPTY input box. The ONE list where empty members are legal: `""` is the blank input box itself. No blank-rests declared → the agent is never judged idle. |
| `unset-env` | environment variables stripped before exec — and in the pane's inner shell string (one list, both surfaces). No empty members. |

### Optional objects

**`launch-env`** — an object of string→string: static environment handed
to the agent at spawn. Runtime exports (engine URL, model, timeouts) always
win over `launch-env` on a key conflict.

**`launch-flags`** — the flag STRINGS for the roles the wrapper decides
on. An unknown role is a validation error; an absent role means "no flag
for it" — the framework skips that feature for your agent instead of
inventing an argument. The eight accepted roles:

| role | what it is for |
|---|---|
| `bare` | the agent's minimal/no-extras mode flag |
| `mcp-strict` | strict-mode flag paired with `mcp-config` |
| `mcp-config` | takes the MCP config path as its value |
| `tools` | takes the tool list as its value |
| `disallowed-tools` | takes the denied-tools list as its value |
| `no-skills` | turns the agent's slash-commands off |
| `exclude-dynamic` | turns dynamic prompt sections off |
| `skip-permissions` | turns permission prompts off |

**`env-roles`** — the agent's environment contract: which env NAMES the
framework's runtime facts are exported under. Accepted keys:

| key | meaning |
|---|---|
| `base-url-var` | the variable the engine base URL is exported under (`${VAR:-engine URL}`). |
| `api-key-var` | the variable the API key is exported under. |
| `api-key-default` | the fallback key value when nothing is exported (`${VAR:-default}`) — and the `{{API_KEY}}` fact for `config-content` / `config-files` rendering when the endpoint names no key env. Pi declares the dummy `vllm` for exactly that: pi REJECTS an empty apiKey in its provider config, even against an engine that needs no auth. The endpoint's key env overrides the default whenever one is named. |
| `model-vars` | array of non-empty strings — every model variable the resolved model is exported to. |
| `caps` | array of context-window knobs — see below. |
| `config-content-var` | the variable the rendered config document is exported under (`${VAR:-rendered document}`). |
| `config-content-template` | the config document as a template — `{{MODEL}}`, `{{BASE_URL}}` and `{{API_KEY}}` are substituted with the resolved facts (an unknown placeholder rides through). Declared together with `config-content-var` — half a pair is a validation error. For agents that take their model ONLY from a config document, never an env var (OpenCode's wiring is `OPENCODE_CONFIG_CONTENT`). |

Each `caps` entry accepts exactly: `var` (required, non-empty — the
exported name), `default` (required, non-empty — the value when nothing is
exported), `env-from` (optional — read `${ENV_FROM:-default}` instead of
the var itself, e.g. a framework knob like `AGENTY_MAX_SUBAGENTS`),
`clamp` (optional bool — an exported value ABOVE the model's
`max_model_len` is staleness: clamped to the default, with a warning),
`model-derived` (optional bool — the default is computed as
`max_model_len − max_model_len/8` when `max_model_len` is known).

**`config-files`** — the file variant of engine wiring: for
agents whose config can only arrive as FILES under a config dir (Pi: the
`models.json` provider entry plus the `settings.json` defaults — no
base-URL or model env var exists, and no inline-config env).
The framework renders its three runtime facts into each template, writes them
under a framework-owned dir and exports that dir under `dir-var` — zero hand
config for a framework-spawned session, and the user's own config files are
never touched. All three keys declare together — half a block is a validation
error, the same discipline as the config-content pair:

| key | meaning |
|---|---|
| `dir-var` | the variable the framework-owned dir is exported under (`${VAR:-dir}`). |
| `dir` | the framework-owned config dir — a path template (`{{HOME}}`/`{{PROJECT_ESC}}`), rewritten with the same bytes on every spawn. |
| `files` | object of file name → template content — `{{MODEL}}`, `{{BASE_URL}}` and `{{API_KEY}}` are substituted with the resolved facts. At least one entry. |

The shipped Pi adapter is the worked example (it exports `PI_CODING_AGENT_DIR`).

### Optional boolean

| key | meaning |
|---|---|
| `strip-pasted` | whether `<pasted_content>` blocks are stripped from prompts at render time. |

### Path placeholders

The path-bearing keys (`conv-log-dir`, `mcp-cache-dir`, `mcp-servers-file`,
`config-files.dir`) accept exactly two placeholders: `{{HOME}}` (the user's home directory) and
`{{PROJECT_ESC}}` (the project path as the agent's own session naming
folds it). An unknown placeholder, or an unterminated `{{`, is a
validation error naming the file — a path template that silently
mis-expands would point the probes at the wrong directory. (`mcp-servers-file`
is machine-wide — `{{PROJECT_ESC}}` expands to empty there.)

## Validation and loading rules

- **Strict schema, both trees.** Malformed JSON, a non-object top level,
  unknown keys, missing or empty required keys, wrong types, unknown
  `launch-flags` roles, unknown `env-roles` keys, unknown `caps` keys,
  unknown `config-files` keys — all errors naming the offending file.
- **Patterns compile at parse time.** A bad `ready-pattern` or
  `proc-pattern` regexp is a load error, never a nil dereference in a
  probe later.
- **A subdirectory without a parseable `meta.json` is a hard error**
  naming the path — a typo'd plugin can never half-load. A tree-level
  file (a README at the tree's top) is not an adapter and is skipped.
- **A missing tree is normal** — no plugins installed yet yields no
  adapters, not an error.
- **The `_` rule:** a directory whose name starts with `_` is a
  template/scratch entry and is NEVER loaded — the skip happens before
  its `meta.json` is even read. That is why `agents/_template/` can ship
  inside the registry tree without becoming an adapter, and why a
  half-filled template in your plugin tree can never break loading.
- **Merge order:** the plugin tree merges AFTER the shipped tree, entry
  directories in filename order (deterministic). For a given id the LAST
  tree wins — a plugin may add a new id or override a shipped one, and
  the catalog's `source` column (`agenty agents list`, the panel) shows
  which tree an id came from: `shipped` or `plugin`.

## What a plugin gets for free — the honesty rules

The watcher and wrapper branch on the adapter's CAPABILITIES, never on
agent ids, so a plugin's missing capabilities degrade honestly instead of
faking success:

- no `ready-pattern` → never "ready";
- no `proc-pattern` → never RUNNING (and see the known-limitation note above);
- no `conv-log-dir` → verify skipped with one logged line at spawn;
- no `mcp-cache-dir` / `mcp-settle-marker` → settle skipped, logged once;
- no `mcp-servers-file` → tool availability cannot be judged: every tool
  reads as missing (never guessed) and `tools check --probe` names the gap;
  the spawn gate skips its required-category check as UNVERIFIABLE — an
  absent registration file is absence of evidence, never a
  fleet-wide spawn refusal;
- no `idle-blank-rests` → never idle;
- no `idle-done-line` → no completion-line filtering: the live-marker scan
  reads the whole window;
- no `launch-flags` role → that feature is skipped for your agent;
- no `env-roles` key → that export is skipped — with one exception: the
  `config-content` pair is one mechanism, so declaring half of it
  is a validation error, never a silent skip;
- no `config-files` → the agent runs on its own defaults; no dir is written
  or exported. The block itself is one mechanism — half a
  declaration is a validation error, never a silent skip;

The shipped `claude-code` adapter's facts are the reference for what a
fully-declared adapter looks like; `agents/README.md` documents the
registry tree itself.