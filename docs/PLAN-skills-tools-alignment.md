# Plan — Align the skills catalog with the tools system (LOCA-164)

Status: **complete** — **O1 landed** (LOCA-166, `tools:` metadata: parse,
validation, CLI show/validate, panel entry JSON); **O2 landed** (LOCA-167,
strict pointer injection in Compose: pinned pointer shape, cross-entry
dedupe, placeholder-aware skip, seed adoption at zero byte cost, walker
mirror + panel/CLI labelling); **O3 landed** (LOCA-168, spawn allowlist
alignment: declared-server merge before the lean write so the derived lean
config carries the servers, one-warning absent path, `tools check`
declaring-entry annotation, Go-only — the oracle untouched); **O4 verified**
(LOCA-169: end-to-end on the machine — pointer composition + `--sections`
labelling, tools.json swap changes the next compose's resolution, the derived
lean config carries the declared servers with the stub-agent spawn argv under
`--strict-mcp-config`, the registered-nowhere server warns exactly one line
and the spawn proceeds, `tools check` annotates declaring entries, both
parity harnesses + the full gate suite green, docs state current). Story plan
dated 2026-12-19. Story: LOCA-164 "Align workflows
and skills with the tools catalog", Skills Catalog sprint. Procedure:
`docs/STORY-PROCEDURE.md`. **No doop deliverable** — the story changes no
UI/UX; the reasoning is recorded in §6 so the procedure's design-first rule
is visibly satisfied, not silently skipped.

## 1. Problem

Two features were built recently and never connected:

- **The pluggable tools system** (LOCA-39→44, `docs/PLAN-pluggable-tools.md`):
  `~/.config/agenty/tools.json` maps tool **categories** to ordered tool ids;
  `adapters/<id>/{meta.json,rules.md}` is the registry (MCP-server name + the
  prompt prose each tool renders); `{{TOOLS.<category>}}` placeholders render
  from the registry at prompt-consumption time; the browsing catalog
  (`docs/TOOL-CATALOG.md`) answers "what exists that I could plug in?"; the
  panel's Tools screen configures categories.
- **The skills & workflows catalog** (LOCA-148→161,
  `docs/PLAN-skills-catalog.md`): markdown entries with frontmatter (`name`,
  `extends`, `description`, `skills:`); `Compose(workflow)` resolves to the
  one string the session receives; CLI + panel screens manage both catalogs.

A skill's tool dependency is today **implicit only**: `design-tool.md` happens
to carry `{{TOOLS.design}}`, `work-process-pull.md` / `work-process-resume.md`
carry the inline `{{TOOLS.project-management}}` — but nothing *declares* which
tools an entry needs. Consequences:

- **No strict pointer.** The agent gets rendered prose (or nothing, for an
  unresolved category) and must interpret what tool to use. There is no
  framework-generated statement "for this skill the resolved tool is X, its
  MCP server is Y" — the story's "strict pointer" the agent can follow without
  interpreting.
- **No validation.** An entry can reference a category or tool that does not
  exist; nothing complains until a placeholder silently omits its block.
- **The allowlist conflict.** Sessions receive their MCP config under
  `--strict-mcp-config` (the wrapper picks `$AGENTY_MCP_CONFIG` → the project's
  `.agenty-mcp.json` → `~/.config/agenty/mcp-keep.json`, then derives a lean
  copy). A workflow's skills can require a tool whose MCP server is **not in
  that allowlist** — the strict session then *cannot use the tool the prompt
  tells it to use*. Nothing reflects declared tools into the allowlist; the
  two systems have never spoken to each other.

## 2. Concept

One new metadata key and two alignment behaviors, all built on the existing
resolution machinery — no new resolution path:

**`tools:` frontmatter** (skills and workflows — the format is uniform): a
block list of category names or adapter tool ids the entry declares.

```markdown
---
name: design-tool
description: Design tool rule — the {{TOOLS.design}} placeholder
tools:
- design
---
```

- A workflow's effective tool set = its own declarations ∪ the resolved
  attached skills' declarations, in attachment order.
- Validation follows the existing reference rule (compose rule 3): an entry
  must be a known category (effective tools.json, else the shipped defaults)
  or a known adapter id. **Catalog ids are refused** — the browsing catalog
  never feeds resolution (`docs/TOOL-CATALOG.md`'s one contract).
- Resolution reuses the existing algorithm unchanged: category → ordered id
  walk → first tool whose MCP server is registered in the agent's MCP-server
  registration file wins.

**Injection at compose time — the strict pointer.** `Compose(workflow)` adds,
for each declared category, a resolved pointer block: concrete text naming the
resolved tool and its MCP server, anchored to the declaring entry. Because the
pointer is part of the composed text, the CLI `compose`, the panel preview and
the spawn prompt all carry the same bytes. Placement + dedupe rules: §3.2.

**Allowlist alignment at spawn.** The workflow being spawned has its declared
tool set reflected into the effective MCP config: a declared tool's MCP server
that is missing from the allowlist is merged in from the agent's MCP-server
registration file (when the server is registered there); a server registered
nowhere warns instead of silently missing. The result: in every spawn mode
where the framework hands the agent an MCP config, `--strict-mcp-config` never
blocks a tool the prompt declares.

## 3. Components

### 3.1 Engine — `tools:` metadata (outcome O1)

- `catalog_skills.go`: parse `tools:` (block list; the same strictness as
  `skills:` — an inline value is an error); `skillDoc.Tools`; `Validate()`
  reports unknown category/id references per entry.
- Validation vocabulary: effective categories = tools.json's when present and
  valid, else the shipped defaults (the same fallback `toolsRenderPrompt`
  uses); ids = the adapters tree. An unknown reference is a compose/validate
  error — the missing-reference rule, extended to tool references.
- CLI: `agenty skills show` / `agenty workflows show` print the declared tools
  with their resolution status; `agenty skills validate` includes tool
  references (`skills_cli.go`, `workflows_cli.go`).
- Panel: the entry view (`skillsEntryView` in `panel_catalog.go`) carries
  `tools` in the entry JSON — forward-compatible, no visual change (§6).
- Docs: `adapters/README.md` (declarations feed validation + alignment),
  `docs/PLAN-skills-catalog.md` §2 (the file format gains `tools:`).
- Smoke: parse + validation checks in the "skills catalog engine" section of
  `tests/smoke.sh` — unknown category refused, unknown id refused, catalog id
  refused, valid declaration accepted.

### 3.2 Injection — strict pointers in Compose (outcome O2)

- For each declared category that resolves to an available tool, Compose adds
  a pointer block naming **category → resolved tool → MCP server** and the
  declaring entry. The exact text shape is pinned by a smoke check (the
  composition is deterministic — no map iteration feeds it).
- **Placement:** the block is appended at the end of the section of the entry
  that first declared the category; each category appears at most once per
  composed text (cross-skill dedupe — first declaration wins). A workflow's
  own declarations anchor after the base body, before the first skill section.
- **Placeholder-aware skip:** when the section's text already carries
  `{{TOOLS.<category>}}` (block or inline), injection skips that category —
  no double pointer. This is what lets the shipped seeds adopt the metadata at
  zero byte cost: `design-tool` declares `design`, the two work-process skills
  declare `project-management`; all three carry the placeholder, all three stay
  byte-identical.
- **Unresolved categories:** an optional category with no available tool is
  omitted silently (mirrors the render contract); a *known-but-unavailable*
  required category warns (one line) — the spawn refusal gate owns that
  failure, and injection must not turn it into a compose error (the fail-safe
  chain stays intact). An *unknown* reference is the §3.1 error instead.
- **Byte-identity contract:** `Compose("worker") == templates/prompt-pull.md`
  and `Compose("worker-resume") == templates/prompt-continue.md` still hold —
  the seed adoption above changes no bytes, and the existing byte-identity
  smoke check enforces it. Seeds **without** a placeholder for a category do
  not declare it (declaring would change the composed bytes); migrating them
  is a follow-up candidate, not v1.
- `compose --sections` (CLI) and the panel compose preview label the pointer
  block as its own labelled section — the same labelling machinery the skill
  sections use.

### 3.3 Spawn alignment — the MCP allowlist (outcome O3)

- The engine exposes a workflow's declared tool set next to `Compose` (a new
  method; `Compose` itself keeps its contract).
- The wrapper's MCP-config step (selection → **merge** → lean): after the
  effective config is chosen, for each declared tool's `mcp-server` name that
  is absent from it, copy that server's definition from the agent's
  MCP-server registration file (`agentMcpServersFile`) when present there;
  the merge lands **before** the lean write, so the derived lean config
  carries the servers.
- A declared server registered nowhere: one warning line in the spawn/watch
  log — the session still spawns. The fail-safe invariant (never an empty
  prompt) is untouched; the tool is simply unavailable, which is exactly the
  optional-category semantics the resolver already has.
- **Go-side only** — the bash oracle is not touched (the LOCA-152 precedent:
  the oracle is the parity harness's frozen reference, not the product). The
  parity harnesses stay green: their sandboxed Go runs deploy no catalog
  (silent legacy mode), so no byte-compared output can drift.
- `agenty tools check` annotates each resolved tool with the workflows /
  skills that declare it — the alignment contract becomes visible from the
  tools side.
- Security note: server definitions copied from the registration file may
  carry env secrets; the merged document is written to the same derived config
  location as today's lean file, so permissions and the exposure class are
  unchanged from the existing lean trim. The implementer must not widen it —
  no new file location, no secret values in any log line.
- Smoke: merge behavior on fixture configs (server present in the registration
  file, absent from it, warning path, lean output carries the merge), plus a
  check that the oracle-side files are unchanged.

### 3.4 Docs (every outcome)

Repo convention — each outcome task updates the docs it touches in the same
commit: this plan's status line as outcomes land, `README.md` and
`docs/WEB-UI.md` where the API surface note changes (the entry JSON gains a
field), CLI help text. The docs-state rule applies at the story's verification
task too.

## 4. Behavior-preservation contract

- Shipped `worker` / `worker-resume` compose **byte-identically** to the rich
  production templates — the seed adoption is placeholder-carrying only, and
  the existing byte-identity smoke check enforces it.
- The fail-safe spawn chain is unchanged: compose → builtin, never an empty
  prompt.
- The parity harnesses stay green — the alignment is Go-only; the oracle is
  untouched.
- The tools contracts are untouched: catalog ids stay non-resolvable;
  `agenty tools set` validation unchanged; the required-category refusal gate
  unchanged.
- Spawn modes that pass no MCP config at all are unaffected (nothing to
  align); the implementer documents exactly which modes carry the merge.

## 5. Outcome breakdown

Created in dependency order in the Skills Catalog sprint's Todo lane (task
numbers ascend with pull order); each outcome task carries its own dependency
line. The final verification task is created last, with the Blocked-parking
rule from `docs/STORY-PROCEDURE.md` step 4.

| # | Outcome | Depends on | Plan § |
|---|---|---|---|
| O1 | `tools:` metadata — engine parse + validation, CLI show/validate, panel entry JSON, smoke checks, docs | — | §3.1 |
| O2 | Strict-pointer injection in Compose — dedupe, placeholder-aware skip, seed adoption, identity guard, smoke checks | O1 | §3.2 |
| O3 | Spawn allowlist alignment — declared-server merge into the effective MCP config, warning path, `tools check` annotation, parity green, smoke checks | O1 | §3.3 |
| O4 | Final verification (Blocked-parking rule) | O1–O3 | — |

## 6. Non-goals (v1)

- **UI surface.** No visual change to the Workflows / Skills / Tools screens:
  the entry JSON carries `tools` but the screens do not render it, the Tools
  screen does not show "required by skills", and the panel editor does not
  expose `tools` as a structured field (file + `$EDITOR` + the CLI remain the
  authoring surface). UI visibility is a follow-up candidate — and because it
  would be a UI/UX change, it would need a doop design first per
  `docs/STORY-PROCEDURE.md` step 2.
- **Why there is no doop deliverable for this story:** the story touches no
  screen, visual, mockup or wireframe — it is engine, compose and spawn
  plumbing plus CLI. The procedure's design-first rule is satisfied by this
  recorded reasoning.
- Per-project catalogs; catalog-driven resolution (browsing stays browsing);
  migrating placeholder-free seeds to declarations; remote workflow/skill
  pack sharing.