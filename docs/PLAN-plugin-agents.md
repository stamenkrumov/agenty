# Plan — Pluggable coding agents (LOCA-59)

**Status:** plan for operator review; implementation lands through the outcome
tasks it breaks into (see §9). **Author:** worker session, 2026-12-14.
**Grounds:** LOCA-59 story text; the LOCA-14 rename rationale (the framework
name is not tied to Claude "so it can admit pluggable agents"); the
LOCA-39..43 tool-adapter precedent (`adapters/<id>/`, ordered resolution,
required/optional categories); a code survey of the Claude-specific seams,
recorded below.

## 1. Problem

The framework runs exactly one coding agent — Claude Code — and that fact is
welded into every layer:

- **Launch.** `go/cmd/agenty/wrapper.go:566` resolves `claude` via
  `exec.LookPath`; the CLI's argv and env blocks are assembled inline
  (wrapper.go:575-598, 683-695).
- **Process detection.** `probe.go:84` matches the claude process tree
  (`claudeProcRe`); pane-idle markers are claude REPL prompts
  (probe.go:133-171, 250, 282, 291).
- **Session operations.** The REPL-ready regex (`actions.go:157`), the
  conversation-JSONL verify dir, MCP settle logs and `<pasted_content>`
  stripping (actions.go:92-165, 215-257, 364-384, 448-612, 650, 852-971).
- **Watcher decisions.** Readiness, stall and zombie logic in
  `decide.go:662-1273`, `watchers.go:592-595, 657-790, 840-1016`,
  `board.go:159-267`, `detect.go:45-57` all assume claude's observable
  behavior.
- **Setup + panel.** The seven-step wizard catalog (`setup.go:88-112,
  156-185`, pinned by `TestSetupStepCatalog`) and the panel screens have no
  notion of "which agent".
- **Tests.** The parity harnesses (`tests/go-wrapper-parity.sh`,
  `tests/go-status-parity.sh`) and the stub-claude fixture pin today's claude
  behavior.

Adding opencode or pi today means editing dozens of sites and hoping none of
them were claude-shaped. The operator cannot choose an agent, and the LOCA-14
rename promised pluggability the code does not yet deliver.

## 2. Concept — agent adapters behind one interface

The tools story (LOCA-39..43) established the pattern this story extends: a
**named adapter directory**, an **ordered candidate list** resolved to the
first **available** member, and a **refusal with a clear error** when nothing
resolves. An *agent* adapter is the same shape, except the adapter describes
**how to run and observe a coding-agent CLI**, not which MCP tools to inject.

The **AgentAdapter interface** covers exactly the seams the framework needs
(the survey above is the seam list):

| capability | today's claude-shaped fact | consumed by |
|---|---|---|
| `ID`, `DisplayName` | "claude" / "Claude Code" | CLI, panel, banner |
| `Binary` + `Available()` | `exec.LookPath("claude")` | wrapper launch, agents list |
| `LaunchArgs` / `LaunchEnv` | the argv/env blocks | wrapper spawn |
| `ReadyPattern` | the REPL-ready regex (actions.go:157) | spawn gating, watcher |
| `ProcPattern` | `claudeProcRe` (probe.go:84) | process detection |
| `IdleMarkers` | claude prompt idle markers (probe.go) | stall/zombie reclaim |
| `ConvLogDir` *(optional)* | the conversation JSONL dir | session verify |
| `PromptMode` | prompt file handed to the REPL | prompt injection |
| `StripPasted` | `<pasted_content>` handling | prompt rendering |

Rules:

- Watcher and wrapper code branches on **capabilities**, never on agent id.
  Id-keyed conditionals are removed or reduced to shipped defaults; a
  capability the adapter marks optional (e.g. `ConvLogDir`) makes the
  dependent operation degrade **honestly** — skip and log, never fake success.
- Shipped adapters live in **`agents/<agent-id>/`** — a separate tree from the
  tool adapters' `adapters/`, so the two registries never mix. Each holds
  `meta.json` (the facts above) plus an optional `rules.md` (agent-specific
  prompt fragment, rendered through a new `{{AGENT.*}}` placeholder family
  alongside `{{TOOLS.*}}`).
- Availability is a **file/PATH check** (binary resolvable; a version probe is
  the optional deeper check behind `--probe`) — the tools precedent: no
  launch, no side effects.

## 3. Built-in adapters

| agent | binary | notes |
|---|---|---|
| `claude-code` | `claude` | extracted from today's code — every fact moves unchanged; the parity harnesses passing **unmodified** is the proof of extraction |
| `opencode` | `opencode` | OpenCode CLI; ready/idle/log-dir facts researched and encoded at authoring time (LOCA-66) |
| `pi` | `pi` | pi coding-agent CLI; same shape |

The catalog is extensible through user plugins (§5); these three are what
ships.

## 4. Configuration — `~/.config/agenty/agents.json`

Seeded by `install.sh` **only when missing** (the never-overwrite convention),
template shipped as `config/agents.json`:

```json
{
  "$schema-note": "selected pins an agent; candidates = priority order; first available wins",
  "candidates": ["claude-code", "opencode", "pi"],
  "selected": "claude-code"
}
```

Resolution algorithm (at every resolve point — spawn, CLI, panel, wizard):

```
if selected is set and available → use it
else first available in candidates
→ none available: startup banner + spawn refusal with a clear error
  (same shape as the required-category refusal in tools.json)
```

An unknown id in either field is a config error reported at resolve time, not
silently ignored (tools precedent).

## 5. User plugins — `~/.config/agenty/agents/<id>/`

Story requirement: users add agents that are not in the catalog. A plugin is a
directory with `meta.json` (plus optional `rules.md`) in the shipped format;
the registry merges the plugin dir **after** the shipped tree, so a plugin can
add a new agent id or override a shipped one. Load-time validation: missing or
unknown keys, an unresolvable binary declaration → an error naming the
offending file (the same honesty as catalog id validation in tools). Worked
example: `agents/_template/` plus `docs/AGENT-PLUGINS.md` (LOCA-70).

## 6. Operations — every operation, every agent (story requirement 4)

The operation inventory and what each becomes:

| operation | today | after |
|---|---|---|
| spawn session | `LookPath("claude")` + inline argv/env | adapter `Binary`/`LaunchArgs`/`LaunchEnv` |
| readiness gate | claude REPL regex | adapter `ReadyPattern`/`ProcPattern` |
| idle / stall / zombie reclaim | claude idle markers | adapter `IdleMarkers` |
| session verify | claude JSONL dir + MCP settle | adapter `ConvLogDir` (optional → honest skip) |
| prompt injection | prompt-pull/continue + built-ins | tool side unchanged; agent fragments via `{{AGENT.*}}` |
| board reads / handoff / done-marker | file + MCP based | already agent-agnostic — untouched |
| setup wizard | 7 steps, no agent notion | 8 steps with an **Agent** step (§7) |
| panel | no agent screen | **Agents** screen (§7) |

Reviewer rule: a diff that reintroduces an agent-id branch into watcher or
wrapper logic fails review — capabilities only.

## 7. User journey — CLI, startup, wizard, panel (story requirements 1, 3)

```
agenty agents list                 # catalog: id, display name, availability, selected, source (shipped|plugin)
agenty agents select <id>          # pin selection; validates availability; refuses unknown id
agenty agents current              # resolved active agent + the resolution reason
agenty agents check [--probe]      # availability report per agent
```

- **Startup banner:** the wrapper prints the active agent (id + display name)
  at session start; when none is available it prints the refusal reason and
  exits non-zero — the spawn refusal is already the gate.
- **Wizard:** a new **Agent** step (after engine, before board tools): lists
  candidates with availability, lets the user pick, writes `agents.json`. The
  wizard grows 7→8 steps; `setup_test.go` `TestSetupStepCatalog` updates in
  the same commit (the pin *is* the behavior — TDD red first).
- **Panel:** an **Agents** screen in the existing design language (dark ground
  `#100f0d`, amber accent `#e8a33d`), navigated by a nav item using the new
  `agent` glyph (doop NavItem rev 9 adds it).

## 8. Design reference (doop)

Canvas **"agenty — settings panel"** (`MgQy45lKWS`), new frames built from the
existing token and component system:

- **16 · Agents — catalog & selection** — panel screen: candidate cards,
  availability badges, the selected mark, plugin rows.
- **17 · Setup wizard — Agent step** — the wizard step component with a
  candidate picker.
- **18 · Agents — CLI** — `agenty agents list/select/current/check` terminal
  mock.
- **19 · Agent adapter resolution flow** — the §4 algorithm (selected →
  candidates → availability → refusal) as a flow diagram.

The implementation tasks treat these frames as the reference — the same
contract LOCA-39's panel frames carry.

## 9. Outcome breakdown (→ paca tasks, this sprint's Todo lane)

Dependency order = task-number order = pull order (equal importance). Each
task lands with its smoke checks in the same commit (TDD).

| task | outcome | scope | depends on |
|---|---|---|---|
| LOCA-64 | **agent interface + registry + agents.json** | AgentAdapter interface (§2 capabilities); registry loading shipped `agents/` + the plugin dir (§5); `config/agents.json` template + install.sh seeding; resolution algorithm (§4) incl. fallback + refusal; smoke checks (schema, resolution) | — |
| LOCA-65 | **claude-code adapter extraction, byte parity** | move today's claude facts behind the interface into `agents/claude-code/`; wrapper/probe/actions/decide/watchers consume the adapter; parity harnesses pass **unmodified**; smoke check proving default behavior identical | LOCA-64 |
| LOCA-66 | **opencode + pi adapters** | research + encode both adapters' facts (§3); stub-binary smoke checks for spawn/ready/idle/verify | LOCA-65 |
| LOCA-67 | **watcher honesty — capability-driven ops** | remaining id-branches removed; optional capabilities degrade honestly (no fake ready/verify); watcher suite covers a non-claude stub-adapter scenario | LOCA-65, LOCA-66 |
| LOCA-68 | **agents CLI + startup banner** | §7 CLI (list/select/current/check) + banner + `--list-agents`; smoke checks | LOCA-64 |
| LOCA-69 | **wizard Agent step + panel Agents screen** | wizard 7→8 steps (TestSetupStepCatalog updated same commit); panel screen per doop frames 16–17 | LOCA-64, LOCA-68 |
| LOCA-70 | **plugin docs + example adapter** | `docs/AGENT-PLUGINS.md`; `agents/_template/`; plugin-dir merge + validation; fixture-plugin smoke check | LOCA-64 |
| LOCA-71 | **final verification** | end-to-end: a stub opencode selected → spawn/ready/idle/verify/rotate all honest; a user plugin loads and appears in the catalog; CLI, panel and wizard agree on the resolved agent | LOCA-64…70 |

LOCA-71 carries the story lifecycle rule (STORY-PROCEDURE §4): at its first
verification run, if any outcome task is still open, it posts the outstanding
list once on itself and moves to **Blocked**; it is re-run once the outcomes
land and may then reach Done. It is never marked Done while outcome tasks
remain open.

## 10. Risks / open questions

- **Per-agent facts are research, not guesswork:** opencode/pi ready patterns,
  idle markers and session-log dirs must be verified against the real CLIs (or
  faithful stubs) at authoring time; a wrong pattern fails the stub smoke
  checks by design.
- **Agents without a conversation log:** the interface marks `ConvLogDir`
  optional; the watcher must skip verify honestly rather than report false
  readiness — the honesty rule in §2/§6 is the guard.
- **Extraction parity is the hard proof:** LOCA-65's acceptance is "parity
  harnesses unmodified and green" — any behavior drift shows up there first.
- **Two registries, one word:** tool adapters (`adapters/`, LOCA-39) and agent
  adapters (`agents/`, this story) are distinct trees; docs keep "tool
  adapter" vs "agent adapter" explicit to avoid drift.
- **MCP/tool side untouched:** paca/doop resolution is orthogonal; swapping the
  agent never changes tool categories.