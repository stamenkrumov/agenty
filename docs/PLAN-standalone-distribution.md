# agenty — Standalone Distribution & Tool-Agnostic Design (plan)

Date: 2026-09-01
Status: plan — not yet implemented. Companion to `DESIGN.md` (runtime design).

> **Update 2026-12-08 (LOCA-21):** penpot — this plan's original design-slot
> tool — left every MCP config on 2026-12-07 (LOCA-13); **Doop** (self-hosted
> HTTP MCP, port 8004) now fills the design slot. Design-slot passages below
> were updated to doop; historical mentions are tagged LOCA-13.
Scope: turn the current host-installed `agenty` framework into a **standalone
git repo installable from a single script**, with the **three core MCP tools
(browser / project-board / design) as swappable, placeholder-based adapters**.

---

## 1. Recommendation (short answer)

**Do NOT make the agent runtime a docker-compose service.** Containerizing the
*agent* (the thing that edits repos, runs builds, drives tmux, and a human
attaches to) fights every property this framework is built on. Use Docker only
optionally and peripherally (e.g. the vLLM model, or a hermetic MCP toolchain
if one ever needs it).

**Do** package the framework the way you described: a **standalone repo** whose
single `install.sh` bootstraps everything into the XDG layout exactly as it runs
today (native on the host), and **make the prompts/CLAUDE.md tool-agnostic via
placeholders** that a general `tools.toml` config fills in at install time.
Swapping `paca` for another project tool = edit one line in `tools.toml` and
re-run install.

Why:
- The framework's core value is a **host tmux session per project that a human
  can attach to and take over**, plus a **watcher daemon** (systemd user unit)
  that polls tmux/vLLM and rotates sessions. tmux + systemd are the *right*
  host primitives; wrapping them in a container adds a layer that degrades the
  human-takeover and attached-detection ergonomics (see §3).
- The agent must act on the **host's repos + host toolchain + host git identity +
  host `docker compose` (the app) + real browsers hitting the host's
  `localhost:3001` + the host's GPU vLLM**. Isolating just the agent means
  mounting almost all of the host into it → "a container that is the host."
- Packaging as a **versioned repo + idempotent installer** gives you the real
  benefits you actually want: reproducible from scratch, tool-swappable,
  upgradable, portable to another machine — without the container tax.

---

## 2. Current-state component inventory (verified 2026-09-01; design slot re-verified 2026-12-08, LOCA-21)

**Framework (the "product" to package):**

| Component | Path | Role |
|---|---|---|
| Wrapper | `~/.local/bin/agenty` | Model select (vLLM) + one tmux session per project + marker; `watch` subcommand dispatch |
| Watcher daemon | `~/.local/share/agenty/watch.sh` | Per-project state machine: handoff rotation (A), done rotation (A2), idle spawner (B). `bash` + `jq` + `flock` |
| Config | `~/.config/agenty/watch.conf` | `WATCH_*` knobs |
| Worker prompts | `~/.config/agenty/prompt-{continue,pull}.md` | The static system prompts seeded into each worker session (built-in fallbacks also live in `watch.sh`) |
| Scheduler | `~/.config/systemd/user/agenty-watch.service` | Runs `agenty watch` (user unit, `Restart=on-failure`) |
| State | `~/.local/state/agenty/watch/<sha8(proj)>.json` + `global.json`, `watch.log`, `watch.lock` | Per-project decision state + log + flock |
| Design doc | `~/.local/share/agenty/DESIGN.md` | Runtime design |
| Per-project | `<repo>/.agenty-session`, `<repo>/.agenty-done`, `<repo>/HANDOFF.md`, `<repo>/CLAUDE.md` | Markers + handoff + project guide |

**Runtime dependencies (installed/managed by the new installer):**

| Dependency | Today's form | Notes |
|---|---|---|
| `claude` CLI | **versioned native binary**: `~/.local/share/claude/versions/<ver>` (currently `2.1.247`), symlink `~/.local/bin/claude`; `~/.claude.json` `installMethod:"native"`, `autoUpdates:false` | The "bundled claude CLI for latest" — installer fetches latest (or pinned) |
| Model backend | **vLLM at `http://localhost:8000`** serving `qwen/qwen3.8-27b`; `ANTHROPIC_BASE_URL` + `ANTHROPIC_API_KEY=vllm` (from `~/.bashrc`) | External; framework only needs the OpenAI-compatible endpoint + `/metrics` |
| Node (nvm) | `v24.15.0` | Needed by node-based MCP servers |
| Python 3 / pip | system | Was needed by penpot-mcp, the old design-slot server (removed 2026-12-07, LOCA-13); kept for the installer preflight (§6) and optional extras |
| **playwright** (browser slot) | `@playwright/mcp@0.0.79` (npm-global bin `playwright-mcp`), run `playwright-mcp --headless --isolated`; browsers via `playwright install` | `~/.claude.json` mcpServers `playwright` |
| **paca** (board slot) | `@paca-ai/paca-mcp@0.13.3` (npm-global bin `paca`), run `paca`; env `PACA_API_URL=http://127.0.0.1:8002`, `PACA_API_KEY`, `PACA_PROJECT_ID` | The tool you want swappable |
| **doop** (design slot) | self-hosted HTTP MCP: `~/.claude.json` mcpServers `doop` — type `http`, url `http://10.10.0.2:8004/mcp`, auth via `headers.Authorization` (token kept in `~/.config/agenty/mcp-keep*.json`, never in the repo) | Replaced penpot — the design slot's pip server (`penpot-mcp`) — which left every config on 2026-12-07 (LOCA-13) |
| MCP registration | `~/.claude.json` → `mcpServers.{playwright,paca,doop}` (also extras in `~/.claude/settings.json`) | Installer merges selected adapters' `mcp.json` here (idempotent) |

**Three *capability slots*** the framework actually depends on (this is the
abstraction the placeholders encode):

| Slot | Capability | Default tool | Swappable with (examples) |
|---|---|---|---|
| `board` | project/task management: queue, statuses, sprint/prep model, comments, attachment upload | `paca` | any PM board with an MCP server (Linear, Plane, OpenProject, Jira-bridge, …) |
| `browser` | E2E / live UI verification + screenshots | `playwright` | `chrome-devtools-mcp`, browser-use, … |
| `design` | read design source / tokens / components | `doop` | `figma` (MCP/Code Connect), … |

---

## 3. Why docker-compose is the wrong backbone (concrete, for THIS workload)

1. **tmux-in-a-container degrades the human-takeover model.** The whole loop is
   "spawn a tmux session, a human can `tmux attach` and type, the watcher
   detects a human via `tmux list-attached-clients` and backs off." In a
   container the human does `docker exec -it agent tmux attach` — fragile, and
   attached-detection across the docker exec boundary is unreliable. The
   feature the framework exists for gets worse.
2. **The agent must operate the host's repos and toolchain.** It runs
   `./gradlew clean build` (vodoravno's pre-commit hook alone runs a full
   build), `npm`/`ng build`, real `git commit/push` with the user's identity +
   credential helpers/SSH agent, and `docker compose build app` for the app.
   Mounting repos + the JDK/gradle/node chains + git config into a container
   reproduces most of the host inside the container.
3. **Verification reaches host localhost.** Playwright renders against the
   *host-deployed* app at `localhost:3001` and its DB; from a container that
   becomes `host.docker.internal:3001`/`:3306`, plus the host's vLLM at
   `host.docker.internal:8000`. You'd be threading `host.docker.internal`
   through every verification path — more plumbing, not isolation.
4. **vLLM (GPU) is already a host service.** Containerizing the agent still
   points `ANTHROPIC_BASE_URL` at the host model. You aren't isolating the heavy
   part; you're only isolating the cheap part.
5. **The unit of work is a host session, not a container.** "One session per
   project, rotated by a host daemon, attachable by a human" is exactly what
   tmux + systemd do well. A container around it inverts the layers.

**Where Docker IS appropriate (optional, peripheral):**
- The **vLLM model server** (GPU, hermetic) — a `docker compose` service is a
  fine home for it. (Out of scope for packaging the *agent* framework.)
- An MCP server whose toolchain is **impossible to install natively** — could
  run as its own container exposing a stdio/SSE bridge. Not needed for the three
  current tools (playwright/paca install via npm; doop is a self-hosted HTTP service).

---

## 4. Target architecture: a standalone repo + single installer

`git clone <agenty-framework> && cd agenty-framework && ./install.sh`

The repo **is** the framework (templates + adapters + installer), installed
into the standard XDG locations (matching today's layout so nothing about the
running system changes):

```
agenty-framework/
├─ install.sh                     # single entry point (also works: curl -fsSL …/install.sh | bash)
├─ uninstall.sh
├─ bin/agenty               # the wrapper (verbatim; already $HOME-relative)
├─ share/watch.sh                 # the watcher daemon (verbatim)
├─ templates/
│  ├─ prompt-continue.md          # {{PLACEHOLDER}}-ized worker prompt
│  ├─ prompt-pull.md              # {{PLACEHOLDER}}-ized worker prompt
│  ├─ CLAUDE.skeleton.md          # per-project CLAUDE.md skeleton (board section is a placeholder)
│  └─ watch.conf.example          # default WATCH_* knobs
├─ adapters/                      # ONE DIR PER CONCRETE TOOL
│  ├─ paca/         mcp.json  install.sh  board-workflow.md  prompt-fragments.md  README.md
│  ├─ linear/       (stub)     # example alternative board tool
│  ├─ playwright/   mcp.json  install.sh  README.md
│  ├─ chrome-devtools/ (stub)  # example alternative browser tool
│  ├─ doop/         mcp.json  install.sh  README.md
│  └─ figma/        (stub)     # example alternative design tool
├─ config/
│  ├─ tools.toml                  # THE general config: slot -> tool + credentials
│  └─ tools.toml.example
├─ system/agenty-watch.service   # systemd user unit template
├─ docs/{DESIGN.md, PLAN-standalone-distribution.md}
└─ vendor/claude/                 # optional: pinned claude installer/version
```

Install target mapping (XDG, matches the live layout):

| Repo path | Installed to |
|---|---|
| `bin/agenty` | `~/.local/bin/agenty` |
| `share/watch.sh` | `~/.local/share/agenty/watch.sh` |
| `templates/prompt-*.md` (rendered) | `~/.config/agenty/prompt-*.md` |
| `system/*.service` (rendered) | `~/.config/systemd/user/agenty-watch.service` (+ `systemctl --user enable`) |
| `config/watch.conf.example` | `~/.config/agenty/watch.conf` |
| selected `adapters/*/mcp.json` | merged into `~/.claude.json` `mcpServers` (idempotent) |
| (deps) `claude`, node MCPs, pip MCP | installed by `vendor/claude/` + each `adapters/*/install.sh` |

---

## 5. Tool-agnostic layering + the placeholder system (the core ask)

**Principle:** the framework core (wrapper, watcher, prompt *skeletons*, unit)
contains **zero concrete tool names**. Prompts and CLAUDE.md reference
**capability slots** and **placeholders**; the concrete tool is supplied by an
**adapter** chosen in `tools.toml`, and materialized by the installer.

Two levels of coupling must both be broken:

1. **Name coupling** — the literal tool name ("paca"). → placeholders.
2. **API/surface coupling** — the tool-specific *how* (MCP function names like
   `list_sprints` / `list_tasks(sprintId=…)` / `update_task`, the status IDs,
   the sprint/prep model). You can't text-replace `paca→linear` and keep the
   function names meaningful. → **capability blocks** injected from the adapter.

### 5.1 Placeholders

Short name placeholders (substituted everywhere, including CLAUDE.md):
- `{{PM_TOOL}}` → `paca`  (or `Linear`, …)
- `{{BROWSER_TOOL}}` → `Playwright`
- `{{DESIGN_TOOL}}` → `Doop`
- `{{MCP_SERVERS}}` → the comma list of registered MCP server names, e.g. `paca, playwright, doop`

Capability-block placeholders (whole-sentence/section substitution, sourced from
the active adapter):
- `{{BOARD_PICK_RULE}}` — the compact "how to find the active sprint and pick
  one Todo/In-Progress task" instruction (uses that tool's real functions).
- `{{BOARD_WORKFLOW}}` — the full tool-specific board-workflow section that is
  inlined into a project's `CLAUDE.md` (functions, statuses, sprint/prep model,
  status IDs, attachment-upload flow).
- `{{BROWSER_VERIFY}}` / `{{DESIGN_READ}}` — tool-specific verification/reading
  notes (optional; default to generic wording).

Example — `templates/prompt-pull.md` after generalization (contrast the current
version, which says "paca MCP", "list_sprints", "list_tasks(sprintId=…)",
"Playwright MCP"):

```
2. CHECK THE BOARD via {{PM_TOOL}} (MCP server: paca) — scoped to the CURRENT
   ACTIVE SPRINT ONLY. {{BOARD_PICK_RULE}}
   {{BROWSER_TOOL}} artifacts go to .mcp/ .
4. WORK THE TASK ...
   c. Reproduce/inspect current state via {{BROWSER_TOOL}} MCP (screenshots/artifacts → .mcp/).
   ...
5. BOARD ACCESS: use the {{PM_TOOL}} MCP tools ({{MCP_SERVERS}}) for ALL board ops — never bash/curl.
```

and the paca adapter's `prompt-fragments.md` supplies:

```
{{BOARD_PICK_RULE}} =
   Find the active sprint: `list_sprints(projectId)` → the newest sprint whose
   status is not `completed`. If a task is in that sprint's In Progress lane,
   resume it (verify with git first); otherwise take one Todo task from that
   sprint via `list_tasks(sprintId=<active>, statusId=Todo)` (highest importance,
   then oldest). NEVER pull the product backlog (sprintId=null).
```

So the *framework* never says "paca"; the *paca adapter* does. Swap `board =
"linear"` and re-install → the same prompts now carry Linear's functions and the
board section of every CLAUDE.md is re-rendered from `adapters/linear/`.

### 5.2 The general config — `config/tools.toml`

This is the single file the user edits to swap tools **before** running install
(or re-run install with `--tool board=linear`).

```toml
# Capability slots. `tool` selects the adapter dir under adapters/.
# The framework never hardcodes a tool; this file is the only place tools are named.

[board]                       # project/task-management (default: paca)
tool    = "paca"
display = "the board"
mcp_name = "paca"             # name registered in mcpServers

[browser]
tool    = "playwright"
display = "the browser tool"
mcp_name = "playwright"

[design]
tool    = "doop"
display = "the design tool"
mcp_name = "doop"

# Model backend (framework talks OpenAI-compatible API + /metrics)
[model]
base_url = "http://localhost:8000"      # vLLM / LM Studio / etc.
api_key  = "vllm"
auto_model = true                       # pick the served model with the largest max_model_len

# claude CLI
[claude]
install = "native"                      # "native" (curl installer) | "npm"
version = "latest"                      # or a pinned "2.1.247"
```

Credentials/credentials-per-tool are resolved at install from the environment or
a git-ignored `config/secrets.env` (see §8) — they are **never** committed.

### 5.3 An adapter (what makes a tool "pluggable")

`adapters/<tool>/` provides:
- **`mcp.json`** — the `mcpServers` fragment (command/args/env, with `${ENV}`
  tokens the installer expands from `secrets.env`/env). Example, `paca/mcp.json`:
  ```json
  { "paca": { "command": "paca", "args": [],
    "env": { "PACA_API_URL": "${PACA_API_URL}",
             "PACA_API_KEY": "${PACA_API_KEY}",
             "PACA_PROJECT_ID": "${PACA_PROJECT_ID}" } } }
  ```
- **`install.sh`** — install + healthcheck (e.g. `npm i -g @paca-ai/paca-mcp &&
  paca --version`, then `curl ${PACA_API_URL}` reachable).
- **`board-workflow.md`** — the tool-specific board section (→ `{{BOARD_WORKFLOW}}`).
- **`prompt-fragments.md`** — the compact tool-specific prompt bits (→
  `{{BOARD_PICK_RULE}}`, …).
- **`README.md`** — human docs: what env/creds it needs, how to point it at the
  user's instance.

A new/alternative tool = add a new `adapters/<tool>/` dir. No framework code
changes. (The `board` slot is the one the user cares about most: the sprint/prep
model, the function names and status IDs all live in that adapter, so a different
PM tool with a different board model slots in cleanly.)

---

## 6. Install script design (`install.sh`)

Phases (each idempotent; `--dry-run` prints actions):

1. **Preflight** — require `bash jq tmux curl git node npm python3 pip`; check
   the model endpoint is reachable (`[model].base_url/v1/models`); warn (not
   fail) on missing optional deps.
2. **Read config** — parse `config/tools.toml`; validate each `tool` has an
   adapter dir; resolve `${…}` creds from `config/secrets.env` / env (fail with a
   clear message if a required cred is missing).
3. **Install the `claude` CLI** — `native` (documented `curl -fsSL
   https://claude.ai/install.sh | bash`) or `npm i -g @anthropic-ai/claude-code`;
   honor pinned `[claude].version`; ensure `~/.local/bin/claude` on PATH; set
   `~/.claude.json` `autoUpdates:false` so the framework controls versions.
4. **Install selected tools** — for each slot's `tool`, run
   `adapters/<tool>/install.sh`; run its healthcheck; on failure, report which
   slot/tool failed (don't install a broken tool silently).
5. **Register MCP servers** — idempotently merge each selected adapter's
   `mcp.json` into `~/.claude.json` `mcpServers` (JSON merge; preserve existing
   keys; back up the file first). This is the "tools as placeholders before
   install, actual tools after" step.
6. **Render prompts** — substitute placeholders in `templates/prompt-*.md`
   (names from `[slot].display`, capability blocks from the active adapter's
   `prompt-fragments.md`) → `~/.config/agenty/prompt-*.md`.
7. **Install framework files** — wrapper → `~/.local/bin/agenty`; watcher
   → `~/.local/share/agenty/`; `watch.conf`; systemd unit →
   `~/.config/systemd/user/` + `systemctl --user daemon-reload && enable --now
   agenty-watch.service` (honoring the existing `WATCH_DRY_RUN` rollout).
8. **(optional) `--init-project <path>`** — render `<path>/CLAUDE.md` from
   `templates/CLAUDE.skeleton.md`, inlining the active board adapter's
   `{{BOARD_WORKFLOW}}`, so a new project gets the tool-specific board rules.
9. **Report** — what was installed, which slots/tools are active, how to attach
   (`agenty --list`), how to re-check a project board, and next steps.

Flags: `--dry-run`, `--tool <slot>=<tool>` (override one slot),
`--claude-version <v>`, `--init-project <path>`, `--no-service` (skip systemd),
`--reinstall-prompts` (re-render prompts after editing adapters).

---

## 7. Secrets & credentials

- `config/secrets.env` (git-ignored; `install.sh` copies it from
  `config/secrets.env.example` if absent): `PACA_API_URL/PACA_API_KEY/PACA_PROJECT_ID`,
  `DOOP_URL/DOOP_TOKEN` (design-slot HTTP MCP auth), model creds, etc.
- The installer expands `${…}` in `mcp.json` from `secrets.env`/env; **raw
  secrets never enter the repo or the rendered prompts** (prompts carry tool
  *names*, not keys).
- On a fresh machine the user fills `secrets.env` (or exports them) before
  `install.sh`; the installer validates presence and gives a per-missing-key hint.

---

## 8. Repo layout & the swap workflow (end-to-end)

The "replace paca with another project tool" flow the user wants:

1. `git clone agenty-framework && cd agenty-framework`
2. `cp config/tools.toml.example config/tools.toml`
3. Edit `config/tools.toml`: `[board] tool = "linear"` (point `[board]` at the
   adapter you added under `adapters/linear/`; fill its creds in `secrets.env`).
4. `./install.sh` (or `./install.sh --tool board=linear`) → installs the Linear
   adapter, registers its `mcpServers`, and re-renders the prompts so the worker
   now drives Linear's functions instead of paca's.
5. `./install.sh --init-project ~/work/<repo>` (per project) → rewrites that
   project's `CLAUDE.md` board section from the Linear adapter.

Same architecture, different board — no framework edits. The watcher, rotation,
handoff, done-marker and idle-spawner logic are untouched (they are tool-agnostic
by construction: they only look at tmux state, `HANDOFF.md`,
`.agenty-done`, and vLLM load).

---

## 9. What stays native vs. (optional) Docker

| Piece | Approach |
|---|---|
| Wrapper / watcher / prompts / unit / state | **Native** (XDG) — the packaged product |
| `claude` CLI | **Native** binary (versioned), installed by installer |
| MCP servers (playwright/paca/doop) | **Native** — npm/pip for playwright/paca; doop runs as a self-hosted HTTP service; Docker only if a tool can't be installed natively |
| Model (vLLM/LM Studio, GPU) | **Docker compose is fine** as its own service; the framework just needs the endpoint URL |
| The app under test (vodoravno) | stays on the host (`docker compose`) as today; Playwright hits `localhost:3001` |

---

## 10. Migration from the current live setup

1. Freeze the current `agenty`, `watch.sh`, `watch.conf`, `prompt-*.md`,
   `*.service`, `DESIGN.md` as the seed of the repo (they already use `$HOME` /
   XDG paths — mostly copy-in-place).
2. Generalize the two prompts + extract the tool-specific board content out of
   the vodoravno `CLAUDE.md` into `adapters/paca/{board-workflow.md,prompt-fragments.md}`;
   the remaining CLAUDE.md becomes `templates/CLAUDE.skeleton.md`.
3. Author `adapters/{playwright,doop}/mcp.json` from the verified `mcpServers`
   entries; add `install.sh` + healthchecks.
4. Write `tools.toml(.example)`, `install.sh`, `uninstall.sh`, unit template.
5. Roll out: `./install.sh --dry-run` on this machine, compare the rendered
   outputs against the current live files (prompts must be byte-equivalent to
   the hand-edited ones except for the now-templated tokens), then live.
6. **Note:** the currently *running* worker session still carries the pre-change
   prompt (spawned earlier); the next rotation/spawn picks up the newly rendered
   prompt automatically.

---

## 11. Milestones & acceptance

- **M0** repo scaffold + `install.sh --dry-run` green on this box (no changes
  made).
- **M1** `install.sh` reproduces the *current* live system exactly (paca +
  playwright + doop) from a clean XDG home: `agenty --list` shows the
  session, `agenty watch --status` runs, MCP tools connect in a fresh
  `claude` session.
- **M2** placeholder system proven: flip `[board]` to a second adapter (even a
  minimal `linear` stub) and confirm prompts + one CLAUDE.md re-render with that
  tool's functions and no residual "paca" strings in the framework core.
- **M3** `--init-project` scaffolds a new repo's `CLAUDE.md` with the active
  board adapter.
- **M4** docs + `uninstall.sh` + a from-scratch install on a second machine.

Acceptance: `git clone` + `./install.sh` on a clean machine (with vLLM + the
three backends reachable) yields a working watcher that spawns a worker session
which adopts from the active-sprint board, with **no tool name present in the
framework core** (grep the rendered framework files: only the adapter files may
name a tool).

---

## 12. Open decisions

1. **MCP registration target**: `~/.claude.json` (current, project-pinned) vs
   `~/.claude/settings.json` (user scope) vs project-scope `.mcp.json` per repo.
   Suggest: installer writes **user scope** (`~/.claude.json`/settings) for the
   three core tools, and supports per-project overrides later.
2. **Pinned vs latest claude**: default `latest` but keep a `vendor/claude/`
   pin + `[claude].version` override (reproducibility vs freshness).
3. **Adapter contract versioning**: add `adapters/<tool>/meta.toml` (schema
   version, required env keys) so `install.sh` can validate an adapter before
   rendering (prevents a half-baked third-party adapter from shipping broken
   prompts).
4. **Multiple projects**: one repo install serves N projects (as today);
   `--init-project` per repo. Confirm no per-project tool divergence needed
   (today all projects share the same tools).
5. **qwen/other agent CLIs**: the wrapper is claude-specific; if the agent CLI
   itself should become a slot (claude vs qwen-code), that's a second
   capability slot (`[agent]`) — out of scope now but the layering already
   supports it.
