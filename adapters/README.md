# adapters — the tool registry (LOCA-41)

One directory per known tool id. This tree is the SOURCE OF TRUTH for two
things the runner needs at prompt-production time:

1. **The known tool ids** — `adapters/<id>/meta.json` lists the ids the
   resolver accepts in `~/.config/agenty/tools.json` (`agenty tools set`
   validates against them).
2. **The tool prose** — `adapters/<id>/rules.md` is what a category's
   `{{TOOLS.<category>}}` placeholder renders into a worker prompt (or into a
   project's AGENTS.md at onboarding) when that category resolves to this tool.

## Entry shape — meta.json

```json
{
  "id": "paca",
  "category": "project-management",
  "mcp-server": "paca",
  "required": true
}
```

- `id` — the tool id used in tools.json lists.
- `category` — the tools.json category the tool belongs to (the placeholder
  a rules.md renders into is `{{TOOLS.<category>}}`).
- `mcp-server` — the server name the tool must be registered under in
  `~/.claude.json` `mcpServers` to count as AVAILABLE (the file check, never
  a launch).
- `required` — informational in v1: the required category is the constant
  `project-management` (unresolved → spawn refusal, LOCA-40). Exactly one
  adapter may carry `required: true`, and tests/smoke.sh drift-checks that it
  is the one the seed config lists first.

`rules.md` is plain prose, rendered VERBATIM (trailing newlines trimmed).
Shipped ids: `paca`, `doop`, `playwright`. `taiga`/`unlimited_svg` are
deliberately NOT adapters: their server entries carry machine-specific
absolute paths, so "available" would be luck rather than configuration.

## Catalog declarations — `tools:` frontmatter (LOCA-166)

Skills and workflows catalog entries declare the tools they need with a
`tools:` frontmatter block list — a category name or one of the ids above.
The declarations are validated against the effective categories
(`~/.config/agenty/tools.json`, else the shipped defaults) and this tree's
ids: an unknown reference is a compose/`validate` error, and catalog ids
(`docs/TOOL-CATALOG.md`) are refused — browsing never feeds resolution.
`agenty skills show` / `agenty workflows show` render each declaration with
its resolution status. The declarations feed the story LOCA-164 alignment
outcomes: strict tool pointers in the composed text (O2 — landed, LOCA-167:
each resolved category anchors one pointer line at the end of the declaring
entry's section; a section carrying the category's `{{TOOLS.<category>}}`
placeholder gets no pointer) and the spawn allowlist merge (O3 — landed,
LOCA-168: a declared tool's MCP server missing from the effective config is
merged in from the agent's MCP-server registration file before the lean
write, so the derived lean config carries it; a declared server registered
nowhere warns one line and the session still spawns), per
`docs/PLAN-skills-tools-alignment.md`.

## Where the prose renders — placeholders

Templates carry `{{TOOLS.<category>}}` in two forms; both render at the two
prompt-production points (install.sh seeds templates VERBATIM — rendering
happens per spawn, so a tools.json change reaches the next session without a
redeploy):

- **Block form** — the placeholder alone on a line: the whole line is
  replaced by rules.md. An unresolved OPTIONAL category omits the line;
  an unresolved REQUIRED category cannot happen at spawn (the refusal gate
  wins first) and defensively omits with a logged warning.
- **Inline form** — the placeholder inside a line (`5. {{TOOLS.project-management}}`):
  the substring is replaced by rules.md; an unresolved category removes just
  the substring.

The same rules render `templates/AGENTS.skeleton.md` at onboarding (its
`{{TOOLS.design}}` block); the skeleton's Paca Board Workflow section stays
project-specific in v1 — full board-agnostic prompts are docs/ROADMAP.md §3.

## Lookup order (runner-side, byte-identical in Go and the bash oracle)

1. `$AGENTY_ADAPTERS_DIR` (explicit override — tests and dev layouts)
2. the deployed tree: `~/.local/share/agenty/adapters` (exe-relative for the
   Go binary, script-relative for the bash fallback)
3. the repo tree (`adapters/` next to `go/` and `watchers/`)

When the tree is missing the runners fall back to their shipped registry
constants (Go `toolsRegistry`, bash `TOOLS_KNOWN_IDS`) and rendering omits
placeholder blocks with a `prompt render:` warning in watch.log. All three
sources are drift-checked against this tree by tests/smoke.sh; rendering
parity across the two runners is fixture K of tests/go-status-parity.sh.