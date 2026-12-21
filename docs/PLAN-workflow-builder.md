# PLAN — Visual workflow builder (LOCA-177)

Status: proposed — plan for the Workflow Builder story (LOCA-177); the outcome
breakdown in §5 became the implementation tasks of the Workflow Builder sprint.
Author: worker session, 2026-12-20. Research basis: the current workflow/skill
catalog (`templates/workflows/`, `templates/skills/`, `go/cmd/agenty/
workflows_cli.go`, `skills_cli.go`), the web UI face (`docs/WEB-UI.md`,
`go/cmd/agenty/webui/`), and the standalone panel precedent
(`agenty panel`, localhost-first, own port 8420).

## 1. Problem

Today a workflow is **prose**: a markdown file with YAML frontmatter listing the
skills to attach (`templates/workflows/worker.md` is the worked example), and a
session's behaviour is the composition of that base body plus the skill texts.
That is flexible and cheap — but every multi-step flow is expressed as natural
language the worker session must re-interpret on every run:

- **No structure for branches.** "If the queue is empty, stop; otherwise pick
  the next task" lives inside a paragraph. There is no way to see, check or
  reuse the branch logic itself.
- **No conditional loops.** Retry/iterate-until logic can only be described in
  prose, with no bound and no deterministic stop signal.
- **No authoring face.** Composing a complex flow means hand-editing markdown
  and frontmatter; there is no way to lay steps out visually, and the web UI's
  workflows screen only curates the existing catalog (attach/detach skills).
- **No portable artifact.** A workflow cannot be exported and shared as one
  file the way a design or a script can; skills and workflows have no
  export/import story at all.

## 2. Concept

A **flow** is a directed graph of blocks, stored as a versioned **JSON file**,
that composes into the framework's existing prompt format:

- **Block types** — `start`, `step` (a prompt/behaviour block: title, body
  text, optional skill attachments), `condition` (free-text criteria an LLM
  evaluates into a deterministic verdict; fans out into named branches),
  `loop` (free-text criteria; the body repeats until the verdict says stop or
  a maximum-iteration cap is hit), `end`.
- **Edges** are directed connections between blocks. A condition block's edges
  carry the verdict labels from its branch contract (e.g. `met` / `not met`),
  so the graph shows exactly which outcome drives which next block.
- **Two faces, one core** — the same editor assets and the same Go core serve
  (a) a **section of the web UI** (`agenty ui` → Configure → Builder: list,
  open, create, delete, export flows in place) and (b) a **standalone command,
  `agenty builder`**, which serves the builder-only screen on its own
  localhost port and opens the browser (the `agenty panel` precedent: own
  port, own sign-in boundary, clean SIGTERM/SIGINT stop; default port 8422 —
  panel is 8420, the UI 8421).
- **Scopes** — flows save as JSON files either **project-level** (under the
  config dir, `<confDir>/projects/<key>/flows/`, keyed by the project's path
  and overridable with `AGENTY_FLOWS_DIR` — LOCA-185 moved it out of the
  checkout so creating a flow never dirties a repo) or **machine-global**
  (`~/.config/agenty/flows/`, overridable with the same variable's
  counterpart), mirroring the seed/user-catalog split the skill and workflow
  catalogs already use.
- **Export & share** — any flow, and also any workflow or skill, exports to a
  single portable JSON bundle (`agenty flows export`, `agenty workflows
  export`, `agenty skills export`) and imports back with validation — the
  sharing mechanism is the file, no cloud involved.
- **Compile** — a flow compiles to the existing workflow format (markdown +
  frontmatter, skills attach as usual), so `agenty workflows compose` and the
  watcher's spawn path consume compiled flows unchanged. The conditional
  semantics travel inside the compiled prompt as a **verdict protocol** (§3.3):
  the session evaluates the free-text criteria and emits exactly one
  machine-parseable verdict line per condition; the flow follows the verdict.

What this is **not**: a new runtime engine. The watcher still spawns sessions
and the compiled prompt still drives them — the builder adds authoring
structure, deterministic condition semantics and portability on top of the
format that already exists.

## 3. Components

### 3.1 Flow graph schema (`builder_schema.go`)

A versioned JSON document:

```jsonc
{
  "schema": "agenty.flow/v1",
  "name": "review-then-fix",
  "description": "…",
  "nodes": [
    {"id": "n1", "type": "start"},
    {"id": "n2", "type": "step", "title": "Inspect", "body": "…", "skills": ["test-quality"], "x": 120, "y": 40},
    {"id": "n3", "type": "condition", "title": "Tests green?", "criteria": "…",
     "branches": [{"label": "met"}, {"label": "not met"}], "x": 320, "y": 40},
    {"id": "n4", "type": "loop", "title": "Fix until green", "criteria": "…", "maxIterations": 5, "x": 520, "y": 40}
  ],
  "edges": [{"from": "n1", "to": "n2"}, {"from": "n3", "to": "n4", "branch": "met"}]
}
```

- Every node carries `id`, `type`, layout position (`x`, `y`); steps carry
  `title`/`body`/`skills`; conditions carry `criteria` (free text) and the
  `branches` label set; loops carry `criteria` and `maxIterations`.
- **Validation** reports every problem with a node/edge path and a reason
  (orphan nodes, unknown branch label on an edge, unreachable `end`, missing
  `start`, cycles through non-loop blocks, duplicate ids). The same validator
  runs in the CLI, the editor and the importer — one source of truth.
- Tolerant reader: a future `schema` version may add fields; unknown fields
  are preserved on load/save round-trips.

### 3.2 Builder core (`builder_core.go`)

Load / save / list / validate / compile, shared by every face:

- **Storage**: global `~/.config/agenty/flows/` and project
  `<confDir>/projects/<key>/flows/` (env overrides `AGENTY_FLOWS_DIR` for the project
  scope, `AGENTY_FLOWS_GLOBAL_DIR` for global); `list` shows both scopes with
  an origin marker, `show` prints the graph summary, `new`/`delete` manage the
  user copies — the shipped-seed rule from `workflows_cli.go` applies: seeds
  are never edited in place.
- **Compile**: graph → workflow markdown (frontmatter `name`/`description` +
  the ordered step bodies + the condition/loop protocol section + the attached
  skills list). The compiled file is a normal catalog workflow: `compose`,
  attach/detach and the web UI workflows screen keep working on it.

### 3.3 Condition & loop semantics — the verdict protocol

The piece that makes a free-text condition **drive the flow deterministically**:

- The compiled prompt instructs the session that each condition block is
  evaluated by reading its `criteria` against the current situation, and the
  session must emit **exactly one line**, nothing else around it:
  `{"verdict":"<label>","reason":"<one short sentence>"}` where `<label>` is
  one of the block's declared branch labels.
- **Deterministic contract**: fixed label set per block (declared in the
  schema, shown as branch handles in the editor), one verdict per evaluation,
  strict JSON parseable by machine; an unparseable or off-label verdict is a
  **failed evaluation** and follows the block's declared failure branch (the
  schema's first branch is the default/failure target).
- **Loops** repeat their body block until the verdict flips to the declared
  stop label or `maxIterations` is reached — the cap makes termination
  deterministic even when the LLM misreads the criteria; the compiled prompt
  states the cap and requires the verdict line each pass.
- The protocol is prompt-level (no code executes it): the watcher and session
  mechanics are untouched; a human or a later harness can parse the verdict
  lines from a transcript, which is why the format is pinned with parser tests
  now.

### 3.4 CLI faces

- **`agenty flows`** — `list`, `show <name>`, `new <name>`, `delete <name>`,
  `compile <name>` (prints/validates the compiled workflow), `export <name>
  [--out FILE]`, `import FILE [--scope global|project]` — same dispatch,
  usage and banner conventions as `workflows_cli.go`.
- **`agenty builder`** — standalone server face (§3.5).
- **`agenty workflows export <name>` / `agenty skills export <name>`** —
  export a catalog entry as a portable bundle (§3.8).

### 3.5 `agenty builder` — the standalone command

- Serves the builder-only UI (editor assets + a thin server API: list/save/
  validate/compile flows) on its own localhost-first port (default **8422**,
  `--port` flag, config knob `BUILDER_PORT`), reuses the panel's stop
  semantics (SIGTERM/SIGINT clean shutdown, `--no-browser`, background mode
  parity with `agenty ui -d` where it matters).
- The screen shows **only the builder**: canvas, palette, inspector, scope
  switcher, save/export — no framework navigation. A minimal header carries
  the flow name, the scope (project/global) and the server state.
- Security posture follows the panel: localhost bind by default; a network
  bind is an explicit opt-in flag, never the default.

### 3.6 Editor UI (shared assets, `webui/builder/`)

Vanilla JS + CSS, no external dependencies — the same constraint the existing
three-asset web UI keeps:

- **Canvas**: pan/zoom, draggable blocks with a snap grid, directed edges
  drawn as SVG with arrowheads; condition blocks expose one handle per branch
  label so edges are visibly labelled by outcome.
- **Palette**: drag in a block of each type; `start`/`end` are singletons,
  step/condition/loop are unlimited.
- **Inspector**: edit the selected block — title, body (step), criteria
  (condition/loop, free text), branch labels (condition), max iterations
  (loop), skill attachments (step, from the catalog); delete/duplicate.
- **Toolbar**: new/open (scope switcher project ⇄ global), validate (banner
  with the validator's findings), save, export; unsaved-change indicator.
- **Keyboard & a11y**: blocks reachable by tab, edge creation by keyboard
  (select source → select target), inspector fields labelled; the canvas is
  usable without a mouse for the core loop (create → connect → save).

### 3.7 Web UI integration

- New nav item **Builder** under Configure (next to Workflows/Skills).
- **Flows list screen**: All / Project / Global filter (the list shows both
  scopes at once; the editor keeps the two-way scope toggle), rows with name,
  type summary (n blocks, n conditions), origin chip, actions
  open-in-editor / export / delete; "New flow" starts an empty graph.
- The editor is embedded as a screen (same assets as `agenty builder`), so
  both faces render identically; the web UI's PAM sign-in and session model
  are untouched.

### 3.8 Export & share — flows, workflows, skills

- **Bundle format**: one JSON file per exported item — `{"bundle":
  "agenty.export/v1", "kind": "flow|workflow|skill", "item": {…}}` with the
  full content inline (a skill's markdown, a workflow's markdown, a flow's
  graph) plus metadata (name, version, exported-at, framework version).
- **Import** validates the bundle and copy-writes into the target catalog
  (`~/.config/agenty/{flows,workflows,skills}/`) — the existing
  copy-on-write rule; an existing name imports as `<name> (imported)` rather
  than overwriting.
- Exporting is read-only and always works on seeds too (a seed exports as
  itself); this is the "share a skill or a workflow" option the story asks
  for, with the same verb shape across all three kinds.

## 4. Design reference (doop)

Design produced in doop **before any implementation task** (framework rule;
story procedure step 2). Canvas: **"Workflow Builder (LOCA-177)"**, id
`ZAHruZdqj0` (open `/c/ZAHruZdqj0` on the team's doop server). The canvas
tokens are the web UI's phosphor-console design system copied 1:1 (dark warm
ground, amber accent, IBM Plex Mono + Geist) so the new faces read as the
same product; the component system (Button, Badge, TextField, NavItem,
ScopeToggle, PaletteItem, FlowBlock, FlowRow) lives on its Components page.
Frames:

| Frame | id | Shows |
|---|---|---|
| Builder canvas — full editor | `Qp3gy0u8rv` | palette, graph canvas with labelled condition branches and the loop feedback edge, condition inspector, toolbar with scope toggle and save state |
| Block inspectors — condition & loop | `2Gf_Mc1tmq` | the two judging blocks side by side: free-text criteria, branches → targets, failure-target rule, verdict contract |
| Standalone builder — agenty builder | `McdMbtEv49` | the `agenty builder` screen — builder only under a command bar with server state, plus the compiled-workflow preview panel |
| Web UI — Builder list | `drLBP4nMzr` | the flows list screen inside the existing web UI nav (Configure group), All/Project/Global filter, origin chips |
| Export & share dialog | `EOYuy87KJH` | the bundle dialog shared by flows, workflows and skills: kind, item, bundle preview, import with collision rule |

The frames are the implementation reference: §3.6/§3.7/§3.8 describe
behaviour, the frames carry the visual decisions.

## 5. Outcome breakdown (→ paca tasks, Workflow Builder sprint, Todo lane)

One task per outcome item, created in dependency order (task numbers ascend
with pull order, so normal selection implements them in sequence). Each task
carries its dependency line and references the plan section it implements.
Docs (README / WEB-UI.md / DESIGN.md §17) are updated **inside** the outcome
task that changes behaviour — no separate docs task.

1. **Flow graph schema + validation** (§3.1) — schema types, storage layout,
   validator with path+reason findings. Depends on: nothing.
2. **Builder core: load/save/compile** (§3.2, §3.3) — core library, compile
   to the workflow format, verdict-protocol prompt section, parser tests for
   the deterministic verdict contract. Depends on: 1.
3. **`agenty builder` standalone command** (§3.4, §3.5) — the server face:
   localhost-first port 8422, builder-only screen host, stop semantics,
   server API for list/save/validate/compile. Depends on: 2.
4. **Editor UI — the flow canvas** (§3.6) — palette, draggable blocks,
   labelled directed edges, inspector, toolbar, keyboard/a11y. Depends on: 2,
   3.
5. **Web UI — Builder section** (§3.7) — nav item, flows list screen, embedded
   editor. Depends on: 4.
6. **Export & share: flows, workflows, skills** (§3.8) — bundle format,
   export/import verbs for all three kinds, copy-on-write import. Depends on:
   2.
7. **Final verification** — created last, highest task number; carries the
   story lifecycle rule (posts the outstanding list once and parks Blocked if
   any outcome is still open at its first run; Done only when every outcome
   task is Done). Depends on: all of the above.

## 6. Non-goals (v1)

- **No new runtime engine.** The watcher's spawn path is untouched; a flow
  runs as its compiled prompt. A transcript-level verdict harness comes later
  if the protocol proves too soft.
- **No code blocks.** Every block is prompt text or an LLM-judged criterion —
  the builder stays inside the framework's "prompts compose behaviour" model.
- **No visual editing of skill/workflow markdown bodies** beyond export —
  the catalogs stay markdown-first; the builder authorises *flows*.
- **No collaboration.** One editor at a time; sharing happens through export
  files, not live sync.
- **No auto-layout / edge routing engine.** Manual placement with a snap grid;
  edges are straight or one-bend polylines.

## 7. Risks / open questions

- **LLM verdict softness.** A free-text criterion can still be misread. The
  contract bounds the damage: fixed labels, one line, parse-or-fail to the
  declared failure branch, loop caps. Mitigation is the deterministic format +
  parser tests, not a smarter model.
- **Vanilla-JS editor scope.** A no-dependency canvas editor is the largest
  single build here; v1 scope is deliberately linear-plus-branch graphs
  (no parallel forks beyond condition branches, no sub-flows).
- **Port and sign-in sprawl.** Three localhost faces now exist (panel 8420,
  UI 8421, builder 8422). Kept deliberate: each has its own boundary and the
  builder reuses the panel's stop semantics rather than inventing new ones.
- **Schema drift.** `schema` version field + tolerant round-trip from day
  one; a v2 adds fields, never renames silently.