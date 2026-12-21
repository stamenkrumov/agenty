# Plan — Context-aware watcher scans (LOCA-190)

**Status:** design settled on the feature branch `feature/loca-190-context-aware-scans`;
implementation follows this document.

The task (Workflow Builder sprint) asks for a framework-level feature: watchers
of all types — especially the maintenance watcher — should do their scans based
on the context of previous tasks in the project-management tool and the project's
git history, so worker sessions neither repeat done work nor repeat past
mistakes and understand the decisions taken on the project (from task
descriptions, comments, attachments and git history).

## 1. Problem

Every watcher today scans a *stateless* view of the project:

- The **task-rotation watcher** (Go daemon) reads the board's lane state and
  decides spawn/rotate/keep; the spawned worker starts cold — it reads
  HANDOFF.md and the adopted task's thread, but nothing tells it what the
  project recently *did*: which tasks completed with which outcomes, which
  decisions the operator recorded in comments, what the git history shows. A
  worker can redo work a recent task already finished or walk into a mistake a
  previous session already paid for.
- The **maintenance watcher** (bash, hourly) scans dependency currency and
  files tasks. Its dedupe knows *open* tasks (fingerprint comment) but not the
  project's recent history: a coordinate a commit bumped yesterday can still
  produce a filing, because the evidence of the bump lives in git, not in any
  board field the watcher reads.
- The **custom watchers** (`agenty watchers check-due`) spawn user-defined
  sessions with no project history either.

The framework's own history shows the cost: the LOCA-143 phantom-"current"
churn (six filings on one coordinate in 48h, each closed as "stale finding —
already satisfied" with zero real work) was exactly a missing-context failure —
the watcher could not see that reality already contradicted its finding.

## 2. Concept — one per-project context digest, every watcher consumes it

A **context digest** per watched project: a small, bounded markdown file the
framework builds from the two sources the task names —

1. **the board**: recently completed tasks, the in-flight and blocked tasks,
   recent decision-bearing comments (activity threads of the most recent
   tasks), attachment *metadata* as pointers; and
2. **the git history**: current branch, the last commits, the version file.

The digest is a *pointer and summary*, not a replacement: bounded (≈8 KB hard
cap) so reading it costs little context — the framework's own context-economy
rule — and the worker still reads full threads and diffs through the paca MCP
and git when the digest says something matters.

Consumers:

- **Worker sessions** (task-rotation pulls/resumes): the digest rides at a
  fixed, derivable path; a new attached skill (`project-context`) makes reading
  it a session-start step — before adopting — and teaches its use: don't repeat
  done work, don't repeat past mistakes, honour recorded decisions; the live
  board stays ground truth. Graceful degradation: no file → behave as today.
- **The maintenance watcher**: keeps the digest fresh before each pass
  (`agenty context <repo> --path`), and its currency funnel gains a conservative
  **git-bump cross-check** — a currency finding whose coordinate a recent commit
  already bumped (in the ecosystem's manifests, inside a configurable window)
  is dropped with a logged reason. The LOCA-143 discipline is the template:
  drop only on positive evidence, log every drop, unknown never drops. LTS and
  security findings never pass through the cross-check (same scope rule as
  LOCA-143/145), and the dedupe *semantics* stay untouched — the operator's
  LOCA-146 re-files-fresh-on-Done ruling is not overridden.
- **Custom watchers / any watcher or script**: the `agenty context` CLI is the
  shared face — build, refresh, print — so any watcher type consumes the same
  digest with one definition of the builder (the Go binary).

**Why the prompt bytes stay untouched (the load-bearing decision).** The
framework's hard-won discipline is the frozen prompt lineage: the builtin blobs
are byte-identical to the bash oracle (smoke extracts and compares them), the
catalog seeds compose byte-identically to the lineage anchors, and the parity
harnesses byte-compare daemon state, log lines and sandbox drift. A
spawn-time splice of digest text into the prompt would put per-project dynamic
bytes on a path the harnesses compare — and the oracle (bash) has no digest to
splice, so parity would break by construction. The digest therefore rides as
**file + skill** (the operator-messages pattern: per-project state dir, a skill
teaching the session, graceful absence) — the worker protocol already has the
worker read a file at session start (HANDOFF.md), so delivery follows an
established, proven pattern with zero parity surface. A spawn-time splice stays
a documented follow-up option, to be revisited only if file delivery proves
unreliable in practice.

## 3. Components — what changes

### 3.1 The digest builder (`go/cmd/agenty/context.go`, new)

- **Path**: `~/.local/state/agenty/context/<slug>.md`, slug = the project root
  path with `/` and `.` replaced by `-` — the same convention as the operator
  inbox (`messages/<proj-path-with-slashes-as-dashes>/`) and the session
  transcript dirs, so a worker can derive it from its own project root.
- **Sources** (all bounded; every failure degrades, never aborts):
  - board (via the existing client in `board.go`, extended): the project's
    board map entry (`WATCH_BOARD_MAP` → pid; unmapped → the board section
    says so), task statuses resolved **by category** (`done` / `inprogress` /
    `blocked`-ish — the live `task-statuses` feed carries `Category`, so no
    status UUID is ever hardcoded), then:
    - `GET /tasks?status_id=<done>&page_size=…` → **Recently completed**:
      newest-first by task number (numbers ascend with work), top 8, one line
      each (`LOCA-n — title (Done)`);
    - same for In Progress and Blocked → **In flight & blocked**, one line
      each, capped;
    - `GET /tasks/<id>/activities` for the top ~3 most recent tasks →
      **Decisions & notes**: the last comment-like entries within a 14-day
      window, BlockNote-flattened, 2 per task, each truncated to ≈240 chars —
      this is where operator rulings and resolution rationale surface;
    - `GET /tasks/<id>/attachments` for the same tasks → **Attachments**:
      name/size metadata only, as pointers (bytes are never fetched).
  - git (local, cheap): current branch, `git log --oneline -15`, the `VERSION`
    file when present → **Git history** section; non-git dirs degrade to a
    "(no git history)" line.
- **Bounds & shape**: ≈8 KB hard cap — sections are dropped bottom-up with a
  truncation marker rather than mid-line cuts; the header names the build time,
  the TTL and the sources. Atomic write (temp + rename). The builder never
  writes the watch log and never fails a caller's pass — errors are returned
  for the CLI to print; the daemon refresh swallows them (best-effort).
- **Config** (WATCH_* family, watch.conf > env > defaults, per §9 of
  DESIGN.md): `WATCH_CONTEXT=off` kill switch (builder + daemon refresh; the
  CLI still builds on demand — an explicit call is an explicit choice),
  `WATCH_CONTEXT_TTL_MINUTES` (default 15) for daemon/CLI staleness.

### 3.2 The CLI face (`agenty context`, main.go dispatch)

New Go-only subcommand on the established precedent chain (panel/tools/setup/
watchers/…/mcp — the oracle and the parity harnesses keep ignoring it):

```
agenty context [<dir>]          # build if stale (TTL), print the digest
agenty context --path [<dir>]  # print just the digest file path (build if missing)
agenty context --force [<dir>] # rebuild regardless of TTL
```

`<dir>` defaults to the cwd. This is the shared face every watcher type calls:
the maintenance watcher, custom-watcher definitions, an operator's terminal,
and (through the daemon) the refresh that keeps spawns fed.

### 3.3 Daemon refresh (`decide.go`)

`onePass()` grows a per-project, TTL-gated, best-effort `refreshContextDigest`
after the project's decision pass — the always-running component keeps every
watched project's digest fresh (board + git) for spawns and for the maintenance
watcher between its own hourly passes. Silent on failure; no watch.log lines;
no compared-state writes (the context dir is outside `watch/`).

### 3.4 The worker skill (`templates/skills/project-context.md`, new seed)

Attached to both worker workflows (`worker.md`, `worker-resume.md`, positioned
in the context cluster after `context-window`), and mirrored paragraph-for-
paragraph into the frozen lineage anchors `templates/prompt-pull.md` /
`templates/prompt-continue.md` so `TestSkillsSeedsByteIdentity` keeps passing —
the LOCA-156/157 re-cut pattern. The builtin blobs (`prompts.go`) and the bash
oracle are **not** touched: a catalog-less machine degrades to no digest
guidance, exactly as the chain always has. The skill tells the session:

- read the digest at the derivable path at session start, **before adopting**;
- use it — never repeat work a recent task completed, never walk into a mistake
  a previous session paid for, honour the decisions recorded there;
- it is advisory and time-bounded: the live board and git are ground truth;
  refresh any time with `agenty context <project-root>`.

### 3.5 The maintenance watcher (`watchers/maintenance/maintenance.sh`)

- Each pass, per project: refresh the digest (`agenty context <repo> --path`,
  TTL-gated, failure non-fatal) so the filed tasks' workers and the operator
  inspecting the report see fresh context.
- **Git-bump cross-check** in the currency funnel (the `add_finding` path only —
  LTS and security findings skip it, the LOCA-143 scope rule): when a currency
  finding's target coordinate appears in the diff of a recent commit that
  touched the ecosystem's manifests (gradle: `build.gradle*`/`settings.gradle*`;
  npm: `package.json`/lockfiles; pip: `requirements*.txt`/`pyproject.toml`),
  the finding is **dropped and logged** (`context drop: <coord> — bumped in
  <sha>, <n>d window`) instead of filed. Unknown never drops: no git repo, no
  commits in the window, no manifest match → the finding is kept exactly as
  reported (the conservative fallback, LOCA-143 rule 3).
- Config (MAINT_* family, maintenance.conf): `MAINT_CONTEXT=off` kill switch,
  `MAINT_CONTEXT_WINDOW_DAYS` (default 14).
- `last-report.md` gains a context line per project: digest path + build time,
  the git window, and the drops (so an operator can see why a coordinate
  produced nothing — the LOCA-121 logging discipline).

### 3.6 Docs

- This plan; `docs/DESIGN.md` §21 (the feature's design record, the section
  convention the doc follows); `watchers/maintenance/README.md` (a LOCA-190
  revision section — the README carries the watcher's truth); the framework
  `README.md` and `CLAUDE.md` Commands section (`agenty context`);
  `templates/watch.conf.example` (the two WATCH_CONTEXT keys) and
  `maintenance.conf` (the two MAINT_CONTEXT keys).

## 4. Tests (TDD — red first, hermetic like the rest of the suite)

- **Go unit tests** (`context_test.go`, new): the digest builder as a pure
  function over fixture board items/activities/git output — section order and
  content, the number-desc ordering, the 8 KB cap dropping bottom-up, BlockNote
  flattening, degraded board (unmapped project / endpoint failure), kill
  switch, TTL staleness. Board-client extensions pinned against httptest
  fixtures (activities + attachments parsing) — the suite's first board-level
  Go tests; `board.go` had none.
- **`tests/watcher.sh`** (stub-server scenarios, the M/S pattern): digest
  scenarios — tick builds the file with the expected sections from fixture
  board+git; TTL refresh rebuilds; `WATCH_CONTEXT=off` writes nothing; and the
  maintenance scenarios — a coordinate bumped inside the window is dropped with
  the logged reason, an unbumped control still files, the no-git control still
  files (unknown never drops), `MAINT_CONTEXT=off` restores the old behavior.
- **`tests/smoke.sh`** (new "context digest (LOCA-190)" section): the CLI face
  (`--path`, default print, `--force`) over a throwaway git repo; the skill is
  attached to both worker workflows and the anchors carry the mirrored
  paragraph (the seed-identity test already pins compose==anchor); the conf
  keys are documented in the examples.
- **Parity harnesses**: both must stay green — the digest writes land outside
  every compared surface (new `context/` state dir; no watch.log lines; prompt
  bytes untouched); the harness stubs that don't serve the new routes exercise
  the degraded path (a "(board unavailable)" section, still silent). Verified
  by running both harnesses at the gate, not assumed.

## 5. Non-goals (v1)

- No spawn-time prompt splice (the parity argument in §2 — documented as the
  follow-up option if file delivery proves unreliable).
- No semantic search/embeddings over history — structured and bounded, not a
  retrieval system.
- No change to the rotation decision table, the maintenance dedupe semantics
  (open-task fingerprint comments; LOCA-146 family lifecycle) or the autopark
  machinery.
- No web-UI/panel surface and no `--status` column for digest freshness in v1
  (follow-up candidates — both touch compared output surfaces).
- Attachment bytes are never fetched — metadata pointers only.

## 6. Outcome notes & follow-ups

Single Task item — no outcome breakdown into subtasks; the components above are
the delivery. Follow-ups filed as board tasks if they surface as distinct work:
the spawn-time splice option, a `--status`/panel freshness column, a web-UI
digest view, and description excerpts in the digest (deliberately left out —
the worker reads the adopted task's description when it adopts; the digest's
job is breadth).

## 7. Risks

- **Parity harnesses** — mitigated by design (§2/§3.6): no prompt-byte, no
  watch.log, no compared-state changes; the context dir is new surface the
  harnesses either ignore or see only through the degraded path. Verified by
  running both harnesses at the gate.
- **Seed identity** — adding the skill changes compose output; the anchors are
  re-cut in the same commit (the LOCA-156/157 pattern) and the existing
  byte-identity test enforces it.
- **Stale digest** — TTL-bounded and advisory by contract; the skill says the
  live board wins and teaches the refresh command.
- **Board API drift** — the digest reads routes the paca MCP client itself
  uses (`/tasks`, `/tasks/<id>/activities`, `/tasks/<id>/attachments`, all
  confirmed against the installed @paca-ai/paca-mcp client); a route change
  degrades the section, never the pass.
- **Digest size on busy boards** — the window slices (top-8 / top-3 / 14-day
  comment window) plus the hard cap keep it bounded regardless of board volume.