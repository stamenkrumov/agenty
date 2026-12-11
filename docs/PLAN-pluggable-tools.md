# Plan — Categorized pluggable tools (LOCA-39)

**Status:** plan for operator review; implementation lands through the outcome
tasks it breaks into (see §9). **Author:** worker session, 2026-12-11.
**Grounds:** LOCA-39 story text; `docs/ROADMAP.md` §3 (tool-agnostic adapters —
future); the current hardcoded tool references in `templates/prompt-pull.md`,
`templates/prompt-continue.md`, `templates/CLAUDE.skeleton.md` and the built-in
prompts (`go/cmd/agenty/prompts.go`).

## 1. Problem

The framework names concrete tools in several places: the design tool is
hardcoded to **doop** (LOCA-13 replaced penpot), the board tool to **paca**, and
the session prompts / project CLAUDE.md skeletons carry those names as fixed
prose. Swapping a tool today means editing prompt text in four places, keeping
the Go built-in fallback byte-identical to the bash oracle, and re-deploying —
and a project that prefers a different board or design tool has no supported
way to say so.

## 2. Concept — categories, not tools

The framework stops naming tools and starts naming **tool categories**. A
category is a capability slot the framework needs filled; each category holds
an **ordered list of tools**. Order is priority: the framework picks the first
tool in the list that is **available** on the machine, so a list of two or more
tools is a fallback chain, and a single-tool list is the common simple case.

Two categories are **core** to the framework (shipped with adapters, §4):

| category | example tools | required? |
|---|---|---|
| `project-management` | paca (shipped adapter) | **yes** — the framework cannot read or update a board without it; sessions refuse to spawn when it is unresolvable |
| `design` | doop (shipped adapter) | no — optional; when empty the prompts simply omit the design rule |

Further categories may be added by config and the catalog (browser, research,
testing, …) — the three capability slots ROADMAP §3 already anticipated are
board / browser / design.

## 3. Configuration — `~/.config/agenty/tools.json`

User config, seeded by `install.sh` **only when missing** (existing
never-overwrite convention), template shipped in the repo as
`config/tools.json`:

```json
{
  "$schema-note": "order = priority; first available tool wins",
  "categories": {
    "project-management": ["paca"],
    "design": ["doop"],
    "browser": []
  }
}
```

Rules:

- A category maps to an **ordered array of tool ids** (the catalog id, §6).
  `["doop", "stitch-mcp"]` means: prefer doop; fall back to stitch-mcp.
- `project-management` is **required**: an empty or fully-unavailable list makes
  the watcher refuse to spawn new sessions, with a clear error in the watcher
  state/panel (the board is unreachable without it).
- Other categories may be empty arrays; the rendered prompts then omit the
  corresponding rule block instead of failing.
- Tool ids must exist in the catalog or the adapters registry (§4/§6); an
  unknown id is a config error reported at resolve time, not silently ignored.

Format note: ROADMAP §3 sketched `tools.toml`; this plan uses **JSON** for
consistency with the existing config files (`mcp-keep*.json`,
`paca-projects.json`) and because Go's stdlib parses JSON without a dependency.
The deviation is deliberate and recorded here.

## 4. Adapters registry — `adapters/<tool-id>/`

ROADMAP §3's directory idea, kept thin. Each shipped tool is a directory:

```
adapters/paca/
  meta.json        # { "id": "paca", "category": "project-management",
                    #   "mcp-server": "paca", "required": true }
  rules.md         # the prompt block naming this tool (board workflow prose)
adapters/doop/
  meta.json
  rules.md         # the design-tool rule prose (current LOCA-13 text)
```

- `meta.json` carries the MCP server name (as registered in the local Claude
  instance) and the category default membership.
- `rules.md` is the tool's prompt fragment — exactly the prose that is
  hardcoded today, moved out of the templates.
- Third-party tools do **not** need an adapter directory in the framework repo:
  the catalog entry (§6) supplies the same two facts (mcp-server name + a
  short rule line). Adapters exist for the tools the framework itself depends
  on and ships with.

## 5. Prompt placeholder rendering

Templates carry placeholders instead of tool names:

```
{{TOOLS.project-management}}   →  rendered from adapters/paca/rules.md
{{TOOLS.design}}               →  rendered from adapters/doop/rules.md
```

Rendering happens where prompts are produced today:

1. `install.sh` seeding of `templates/CLAUDE.skeleton.md` → project CLAUDE.md.
2. The watcher writing `prompt-pull.md` / `prompt-continue.md` into
   `$PROMPT_DIR` at session spawn (re-rendered from config every spawn, so a
   config change reaches the next session with no redeploy).
3. The built-in fallback prompts (`go/cmd/agenty/prompts.go`) stay **static**
   last-resort copies naming the shipped defaults (paca/doop) — they exist for
   the "no prompt dir" case only; the smoke parity check keeps them byte-identical
   to the bash oracle as today. The placeholder rendering itself follows the
   repo's dual-implementation convention: Go implementation + bash-oracle copy,
   covered by the existing parity harnesses.

Resolution algorithm (per category, at render time):

```
for tool in category list (priority order):
    if tool is available → use it, stop
→ required category with no available tool: spawn refusal + clear error
→ optional category with no available tool: omit the rule block
```

**Availability signal:** the tool's MCP server is present in the local Claude
instance config (`~/.claude.json` → `mcpServers`). That is a file check — fast,
no server launch, no side effects. A live health probe is an optional deeper
check (`agenty tools check --probe`) but never the default availability signal.

## 6. Tool catalog — `config/tool-catalog.json`

A curated, committed catalog of open-source tools per category — "high-rating
open-source GitHub tools", gathered by a collection script, refreshed
periodically as part of maintenance tasks, and browsable/selectable by users.

```json
{
  "generated": "2026-12-11",
  "categories": {
    "design": [
      { "id": "doop-example-canvas", "repo": "https://github.com/…",
        "stars": 1234, "mcp-server": "…", "summary": "…",
        "license": "MIT", "verified": "2026-12-11" }
    ]
  }
}
```

- **Collection script** `bin/collect-tool-catalog`: queries the GitHub search
  API per category topic (e.g. `topic:mcp-server design`), ranks by stars,
  filters by a small keyword map per category, dedupes, and writes the JSON.
  Manual/periodic — run by a maintenance task or by the user, never by the
  watcher automatically.
- **Committed** in the repo (part of the framework, per the story) and updated
  through ordinary maintenance tasks.
- **User refresh:** `agenty tools refresh [--category <c>]` re-runs the
  collector into a local overlay (`~/.config/agenty/tool-catalog.local.json`)
  so a user on an older framework version can still get a current list; browse
  reads overlay-then-repo. The overlay never changes resolution — only the
  catalog data.
- Catalog entries carry `verified` dates so staleness is visible in the UI.

## 7. CLI surface — `agenty tools …`

```
agenty tools list                 # categories, resolved tool, availability, required mark
agenty tools set <category> <tool>[,<tool>…]   # ordered list (priority), validates ids
agenty tools check [--probe]      # availability report per category
agenty tools catalog [category]   # browse committed (+ local overlay) catalog
agenty tools refresh [--category <c>]          # re-collect catalog locally
```

All commands operate on `~/.config/agenty/tools.json` (and the catalog);
`set` refuses to empty the required category without an explicit `--force`
warning that spawns will be refused.

## 8. Panel (webui) — "Tools" screen

The settings panel gains a sixth screen, **Tools**, matching the existing
panel design language (dark ground `#100f0d`, amber accent `#e8a33d`, the
current card/chip components):

- one **category card** per category: ordered tool chips (drag/order =
  priority), availability badge per tool (ok / missing), a "required" mark on
  `project-management`, and an add-from-catalog control;
- a **catalog browser** section: per-category entries with stars, license and
  verified date, "add to category" action, and a **Refresh catalog** button
  wired to the local overlay refresh;
- the screen re-renders from the server's answer after every save (existing
  panel contract — never from local state).

**Design reference:** doop canvas frames "Pluggable tools — CLI", "Pluggable
tools — panel", "Pluggable tools — resolution flow" (this task's design
deliverable; the implementation tasks treat them as the reference).

## 9. Outcome breakdown (→ paca tasks, this sprint's Todo lane)

Dependency order = task-number order = pull order. Each task lands with its
smoke checks in the same commit (TDD), per repo convention.

| task | outcome | scope | depends on |
|---|---|---|---|
| LOCA-40 | **tools config + resolver + CLI core** | `config/tools.json` template + install.sh seeding; Go resolver (priority order, availability file check, required refusal) + bash-oracle copy; `agenty tools list/set/check`; smoke checks (schema, resolution incl. fallback + required refusal) | — |
| LOCA-41 | **adapters registry + placeholder rendering** | `adapters/paca`, `adapters/doop` (meta.json + rules.md from today's prose); template placeholders `{{TOOLS.*}}`; render step in install.sh seeding + watcher spawn; prompts.go stays static default; parity harnesses cover rendering | LOCA-40 |
| LOCA-42 | **catalog + collection + refresh** | `bin/collect-tool-catalog`; committed `config/tool-catalog.json`; `agenty tools catalog/refresh`; local overlay; maintenance-task procedure documented | LOCA-40 |
| LOCA-43 | **panel Tools screen** | sixth webui screen + API endpoints per §8, built against the doop design frames | LOCA-40, LOCA-41 |
| LOCA-44 | **final verification** | end-to-end verification of the whole implementation (swap a category tool in config, next session's prompt reflects it; fallback order works; required refusal works; catalog browse/refresh works) | LOCA-40…43 |

Task **LOCA-44** carries the lifecycle rule from the story: at its first
verification run, if any outcome task is still open, it posts the outstanding
list once and moves itself to **Blocked**; it is re-run (and can then reach
Done) once the outcomes land. It is never marked Done while outcome tasks
remain open. All five sit in the active sprint's Todo lane in task-number
order, which is the watcher's pull order — they implement in dependency order.

## 10. Story procedure (meta deliverable)

The story also asks that this shape — *plan + design first, outcome tasks in
the sprint's Todo lane, a final verification task parked in Blocked until the
outcomes land* — become a **standing framework procedure** for story-type work,
so it never has to be restated per task. It is recorded in
`docs/STORY-PROCEDURE.md` and referenced from CLAUDE.md (Workflow) and from
`templates/CLAUDE.skeleton.md` (so onboarded projects inherit it).

## 11. Risks / open questions

- **Availability without launching:** the file-based signal treats "configured
  in `~/.claude.json`" as available; a configured-but-broken server passes.
  Accepted for v1 (the `--probe` flag is the deeper check); revisit if it bites.
- **Catalog quality:** star count ≠ fitness; the keyword filter is crude. The
  committed catalog is curated by humans at refresh time (the `verified` date
  marks the last human pass).
- **Parity burden:** every new resolve/render step lands twice (Go + bash
  oracle) and is covered by the existing parity harnesses — convention already
  in force since LOCA-24, extended here.
- **Placeholder drift:** templates rendered at spawn must stay consistent with
  the static builtins' intent; the parity check keeps the builtins honest.