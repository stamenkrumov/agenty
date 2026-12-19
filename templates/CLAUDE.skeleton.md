<!--
templates/CLAUDE.skeleton.md — the shared engineering ruleset for every
watcher-managed project (LOCA-7, 2026-12-07; recorded in docs/ROADMAP.md §2).

One standard everywhere: the watcher rotates worker sessions across projects
on the same board conventions, so the engineering discipline — TDD, a
verification gate, a commit hook that runs the tests, the per-task git flow,
deploying the latest version at the end of each completed task — must not
depend on which project a session happens to land in.

How to apply:
  • NEW project: copy this file to the repo root as CLAUDE.md, fill every
    <PLACEHOLDER> with the project's value (and delete the angle brackets),
    and delete the placeholder sections that do not apply (e.g. the release
    procedure for projects whose deploy is just CI).
  • EXISTING project (LOCA-7 applied this way to vodoravno, value-screener,
    zasmeni): align the universal sections to this skeleton's wording and
    structure, keeping each project's own specifics — commands, ports, stack
    conventions, live-verification paths, deploy mechanics, incident notes —
    in the project's sections. Project specifics are never overridden.
  • {{BOARD_WORKFLOW}} marks where the future tool-agnostic adapter layer
    (docs/ROADMAP.md §3) renders the board section. v0 ships the shared Paca
    rules as the universal section, so the marker is a comment only.
  • {{TOOLS.<category>}} placeholders (v1: {{TOOLS.design}}) render the
    framework's tool prose from the adapters registry (agenty repo
    adapters/<tool-id>/rules.md, deployed to ~/.local/share/agenty/adapters)
    against ~/.config/agenty/tools.json. The watcher renders them into every
    worker prompt at spawn time; apply this file by rendering the block from
    the registry (or keeping the shipped default wording) — never copy a
    literal placeholder into a project's CLAUDE.md.
  • Wire the commit hook so every commit runs the project's test suite (the
    Ground rules section makes this mandatory for every project, including
    future ones): husky `.husky/pre-commit` or `.githooks/pre-commit` plus
    `git config core.hooksPath`. A docs-only skip is allowed; a missing hook
    is not.
-->

# <PROJECT> — Development Guide

<ONE-LINE PROJECT DESCRIPTION — what this project is and does, written for a
reader who has not opened the code.>

**Stack:** <STACK — languages, framework, frontend, database, build tool, and
how the pieces are wired (e.g. the Gradle build compiles the Angular
production build into the boot jar)>.

## Nomenclature — everything is **<PROJECT>** (<PREFIX>)

Paca project "<PROJECT>" (id `<PROJECT-ID>`, pinned — never call
`list_projects` to find it), tasks numbered `<PREFIX>-<n>`, commits/branches/
versions prefixed accordingly. This applies to the repo, the board and every
worker session — one name everywhere.

## Workflow

1. **Plan** — create a todo list before starting any task.
2. **TDD** — write the failing check first, then the minimal implementation
   that passes it. For this repo the "test" is <TEST ENTRY POINT>; a behavior
   change lands together with the check that proves it — red before, green
   after.
3. **Verify** — during iteration, run the checks relevant to what you touched
   (targeted test runs — the affected classes/specs plus frontend unit tests
   where relevant); the **gate** verification is the full `<GATE-COMMAND>`
   run clean **exactly once, at the end of the task** — a targeted green run
   is never a substitute for the gate.
4. **Commit** — Conventional commits: `feat|fix|docs|refactor|test|chore:
   description`. NEVER bypass hooks (`--no-verify`) — if the hook fails, fix
   the underlying issue. The commit hook runs the test suite on every commit.
5. **Merge & Deploy** — per-task branch → `--no-ff` merge into
   `<INTEGRATION-BRANCH>` → deploy so the machine runs the new version (see
   **Deploy**), executed exactly once, at the Done gate.
6. **Long commands** — builds, image builds, e2e suites: run them FOREGROUND
   with a generous Bash timeout; if one must go to the background, wait for it
   in ONE blocking call (`while kill -0 $PID; do sleep 30; done; echo EXIT=$?;
   tail -n 40 <log>`) — never repeated `sleep; tail` polling turns (each is a
   full-context round trip on the local model).
7. **Never stop mid-task** — a session that adopted a task keeps working
   until it reaches its **Done gate** or a legitimate **Blocked** parking
   (see the Paca Board Workflow). Ending the turn is allowed ONLY at a task
   boundary (task Done + `HANDOFF.md` rewritten, or queue exhausted +
   `.agenty-done` written) or mid-task AFTER `HANDOFF.md` is refreshed
   with the exact in-flight state. Waiting on a background build/deploy is NOT
   a task boundary — block on its completion in one call and continue the
   task in the same session; never park the watcher mid-task on a bare
   "ending turn" message.

{{TOOLS.design}}

## Story tasks — plan / design / breakdown

Story-type tasks (and larger multi-session work) follow the standing
framework procedure (agenty `docs/STORY-PROCEDURE.md`, LOCA-39): a plan
document under `docs/` is committed first; any UI/UX design is produced in
doop before implementation starts; the plan is broken into one paca task per
outcome item in the active sprint's Todo lane (type Task, dependency order =
task-number order); and a final verification task is created last in that lane,
parking itself in Blocked at its first run while outcome tasks remain open.
The story reaches Done only when plan + design are committed and every task
exists — the normal per-task Done gate still applies to the story itself.

## Paca Board Workflow (bugs/features → fix → done)

<!-- {{BOARD_WORKFLOW}} — adapter-rendered for non-Paca boards
     (docs/ROADMAP.md §3); v0 ships the shared Paca rules as the universal
     section. -->

Use the `paca` MCP server (pinned to project `<PROJECT-ID>`; config:
`PACA_API_KEY` + `PACA_API_URL=http://127.0.0.1:8002` + `PACA_PROJECT_ID`, in
<CONFIG LOCATION — `~/.claude.json` or the repo's `.mcp.json`>). Project
"<PROJECT>", tasks numbered `<PREFIX>-<n>`. **Board access is MCP-first:** all
board operations (statuses, comments, task reads/writes) go through the paca
MCP tools — never replace them with bash/curl. The only sanctioned exception
is the task-attachment upload flow (initiate-upload → PUT bytes →
complete-upload; there is no MCP upload tool). If the paca MCP tools are
missing in a session, the connection dropped — follow the agenty worker
protocol (`mcp-doctor`, the `.agenty-mcp-stale` rotation marker), never
fall back to bash.

Lanes (from `list_task_statuses`): `Backlog → Todo → In Progress → Blocked →
Done`. Status IDs (pinned **cross-check only** — confirm against
`list_task_statuses` at boot and use the live values; if the live result
disagrees, live wins and the pinned list is stale — say so in one line):
Backlog `<ID>`, Todo `<ID>`, In Progress `<ID>`, Blocked `<ID>` (parked,
non-workable — if it is ever missing on a fresh board, create it, category
`inprogress`, before parking a task), Done `<ID>`. Task types: <TYPES — Bug /
Story / Task / Epic ids>.

**Sprint model — the product backlog is preparation, the active sprint is the
queue.** Every task has a `sprintId`; `sprintId = null` is the **product
backlog**, where new tasks are *created and prepared* (drafted; descriptions,
reproduction steps and acceptance criteria written out) but not yet worked.
When a task is ready it is **activated** by moving it into the **newest active
sprint** — its `sprintId` is set to that sprint and its status set to `Todo`
(this is a human step; the worker never does it). The **worker (watcher
sessions and this board workflow) only ever works tasks that are in an active
(non-completed) sprint AND in `Todo` or `In Progress`**, scanning **all**
active sprints **newest first** (In Progress lane before Todo; within a lane,
highest importance (priority) first, then oldest by date) and taking the first
workable item — it **never pulls from the product backlog**. An **active
sprint** is any sprint whose status is **not** `completed` — find them with
`list_sprints` (a freshly created sprint is `planned`; a finished one is
`completed` via `complete_sprint`). The worker works **all** active sprints:
an older active sprint with work must never be orphaned while a newer one sits
empty. If no active sprint has a `Todo`/`In Progress` work item (or there are
no active sprints), there is nothing to work — the queue is empty. **New work
is always placed in the NEWEST active sprint** — task selection scans all of
them, but activation targets only the newest. Sprints are created and
completed by the human; the worker only reads the board and moves tasks
`Todo → In Progress → Done`. **Activating a prepared task is a single MCP
call:** `update_task(taskId, sprintId=<newest-active-sprint-id>,
statusId=<Todo id>)`. **Only concrete work items are pullable — a `Task`,
`Story` or `Bug`; `Epic`-type tasks are containers (they do not render on the
board and are not workable), so the worker always skips them when picking or
adopting a task, and a lane whose only candidate is an Epic counts as empty.**

**Board queries — query the active sprint's lanes directly, keep the boot
call budget tight, and never dump the whole project.** Boot check =
`list_task_statuses` (once) + `list_sprints` (once) + per active
(non-completed) sprint, its `In Progress` then `Todo` lane (**newest first,
stop at the first non-empty lane**; `pageSize ≤ 20`) + `get_task_by_number`
for the adopted task. Do **not** call `list_projects` (the project ID is
pinned in this section and enforced by the MCP), but **`list_task_statuses`
is mandatory, not optional**: a `list_tasks` call filtered by a `statusId`
that does not exist in this project returns `success: true` with an **empty**
item list — indistinguishable from a genuinely empty lane — so a remembered,
guessed or hand-typed UUID silently reads as "nothing to do" (2026-10-23:
watcher sessions typed status UUIDs from memory, got `success: true / items:
[]` back, declared "queue exhausted" and parked the top-priority project while
7 `Todo` tasks sat in the active sprint). Every `statusId` passed to
`list_tasks` or `update_task` must be copied **verbatim from this session's
`list_task_statuses` output**; the pinned IDs above are a cross-check, not a
substitute. Check the queue by querying each active sprint's `In Progress`
and `Todo` lanes **separately** — one small call per lane, **stopping at the
first non-empty lane** (**drop any `Epic` from each result**). Do **not**
query `sprintId=null` (the product backlog) for work, and never dump the
whole project (oversized, gets truncated). Only when **every** active sprint's
**ID-verified** lane query comes back empty is that the definitive "nothing to
do" check: before writing `.agenty-done`, confirm each lane query that
returned 0 used a `statusId` seen in this session's `list_task_statuses`
output, and re-run any that did not.

**One task at a time, strictly sequential — never start several tasks at
once.** Pick exactly one task, **move it to In Progress immediately upon
adopting it (before reproducing/inspecting)** — never leave an adopted task in
`Todo` while you work it (the old "as soon as implementation starts" wording
deferred this flip and it kept getting forgotten through the front-loaded
research phase) — see it through to the Done gate, mark it Done — and only
then pick the next task. If **no active sprint's** `In Progress` or `Todo`
lane holds a **non-Epic** work item, the queue is exhausted — even if the
product backlog still holds prepared-but-unactivated tasks.

**Blocked lane — the parked, non-workable state.** A task that genuinely
cannot progress *right now* for a reason that **will not be resolved by
re-attempting** — a **human decision** is required, an **external dependency**
is missing, a needed **input/credential/info** is absent, or the request is
**ambiguous** and only the requester can resolve it — is parked in
**`Blocked`**, **never left in `In Progress`**. When parking: (1) post the
specific blocking question / what's missing as a comment **once**; (2)
`update_task(taskId, statusId=Blocked)`; (3) in a later session do **not**
re-investigate it or re-post the same question; (4) proceed to the next
workable task (the `In Progress` lane is now empty → the next `Todo`) or, if
none, treat the queue as exhausted. **`Blocked` is NOT a workable lane** — it
is neither `In Progress` (so it is not re-adopted) nor `Todo` (so it is not
re-pulled) — so the worker never loops on it until a human moves it back to a
working lane. Never unilaterally mark a `Blocked` task `Done`. **Why this
exists:** leaving a genuinely-blocked task in `In Progress` is the root cause
of the watcher's rotation loop — each rotated session re-adopts the same
In-Progress task, re-investigates it, re-writes `HANDOFF.md` (new hash →
"fresh"), and the watcher rotates again; a `Blocked` task parks out of both
working lanes and breaks the cycle.

**The board IS the handover marker.** The Paca board is the single source of
truth for "which task is current": whatever sits in an active (non-completed)
sprint's **In Progress** lane is the in-flight task (it persists across
sessions); when no such lane holds work, the current task is the next pull
from the active sprints' **Todo** lanes, **newest sprint first** (highest
importance; equal importance → task number order). Leave the board accurate
at every session end — in-flight work In Progress, finished work Done — so the
next session adopts the task without guessing. `HANDOFF.md` (session handoff
protocol below) is refreshed after every completed queue task and deleted when
the queue is exhausted; its absence with an empty queue is normal, not a
missing marker.

Per-task loop, all MCP tools take `projectId`:

0. **Plan** — build a todo list for the current task's steps before touching
   code. Use subagents where applicable (independent research, parallel file
   edits, test runs) to speed the task up.
1. Read: `get_task_by_number(taskNumber)`.
2. `update_task(taskId, statusId=In Progress)` **immediately upon
   adopting/picking the task, before step 3** — an adopted task is the
   in-flight task and the board must show `In Progress` from that moment.
3. Reproduce/inspect the current state (Playwright MCP against
   `<REPRODUCE-URL>`; before-screenshot if useful; artifacts into `.mcp/`).
4. Implement (TDD, repo conventions) — targeted build/test runs during
   iteration, then **one** full `<GATE-COMMAND>` green at the gate; commit on
   the task's per-task branch + version bump + push/merge per **Git Flow**.
5. Redeploy **with the rebuild flag** — **exactly once per task, at the Done
   gate, after the final green gate build** (no intermediate iteration
   deploys), **from `<INTEGRATION-BRANCH>`** (never from the feature branch):
   `<DEPLOY MECHANICS>`.
6. Verify on `<REPRODUCE-URL>`, capture after-state screenshot.
7. Attach screenshot + resolution comment, then Done:
   - Screenshot upload (no MCP upload tool — raw API, `K` = `X-API-Key:
     <PACA_API_KEY>`; gateway `http://127.0.0.1:8002`):
     `POST /api/v1/projects/{pid}/tasks/{tid}/attachments/initiate-upload`
     {file_name,content_type,file_size} → the returned `data.upload_url` is a
     **relative** path — **prefix the gateway host** before PUTing → **assert
     the PUT returned `200` BEFORE calling `complete-upload`** (on anything
     else: abort and re-initiate) → `POST .../attachments/complete-upload`
     {file_id}. `complete-upload` does NOT validate object presence —
     completing after a failed PUT leaves an orphaned attachment whose bytes
     are missing (download yields an S3 `NoSuchKey`).
   - `add_task_comment(taskId, content)` — what was wrong / what changed /
     how verified + commit.
   - `update_task(taskId, statusId=Done)`.
8. **Done gate** — a task moves to Done only when ALL of these are true:
   implementation complete, fully verified and tested (gate build
   `<GATE-COMMAND>` green + after-state confirmed on the redeployed app),
   committed on the per-task branch, the branch merged `--no-ff` into
   `<INTEGRATION-BRANCH>` (and pushed, where a remote exists — per **Git
   Flow**), and the app redeployed with the rebuild flag **from
   `<INTEGRATION-BRANCH>`**. Never move to Done without build green +
   deployed verification + comment.
9. **Follow-up findings → create a board task** (never leave them only in
   `HANDOFF.md`): if completing the task surfaced any distinct follow-up
   finding that was out of scope for it, create a paca task for each in the
   **newest active sprint's** Backlog lane (right type — Bug/Task/Story — with
   a full description: where / what / impact / suggested fix + acceptance
   criteria), and reference the new task number(s) in the resolution comment
   and in `HANDOFF.md`.
10. **Cleanup on finish** — kill any helper processes you spawned (headless
    browsers, npx/node helpers, background jobs, leftover shells); leave no
    zombies or memory-hogging stragglers. The app services themselves stay
    running.
11. **Handoff on completion** — once the task is Done, write/replace
    `HANDOFF.md` per the session handoff protocol below (task completion is
    the trigger — not token usage); if this was the last task in the queue,
    delete `HANDOFF.md`, write the `.agenty-done` marker and **exit the
    session with `/exit`** (see "Closing a session with no work left" below).

## Skills & workflows catalog (agenty skills)

The framework composes every session's prompt from the **skills catalog**:
plain-text workflow definitions (`worker`, `worker-resume`, …) with skills
attached on top — no hardcoded prompt logic. The shipped seeds and your own
entries are managed from the terminal (`agenty workflows` / `agenty skills`:
list / show / compose / new / delete / attach / detach / validate) or in the
browser (the Workflows + Skills screens of the web UI). Writes always land
in the user catalog (`~/.config/agenty/{workflows,skills}/`) — attach and
detach are copy-on-write, so a shipped seed is never edited in place, and
editing a workflow changes the next spawn (no restart needed).

**Naming note — agent-native skills are a different thing:** the agent CLIs
have their own native "skills" concept (Claude Code skills). The catalog
units are **agenty skills** — framework-level prompt composition — and the
two are unrelated; every "skills" in this file and in the framework's docs
means the catalog, never the agent's own skills. Mapping one onto the other
is explicitly out of scope.

## Dependency maintenance

The agenty framework runs a **dependency-maintenance watcher** on this machine
(`agenty-maintenance.timer`, hourly by default — every hour at :00; LOCA-119,
the earlier cadences were weekly, then daily). When the box is idle it
scans the configured projects for outdated dependencies (Gradle, npm, pip),
tech-stack LTS currency (Node, JVM) and known security advisories, and files
**one board task per finding** in the project's dedicated **Maintanance**
sprint — boards created before 2026-12-10 may still carry the older
**Maintenance** name; the watcher keeps whichever exists and never creates a
duplicate. Critical security findings also get an email. The watcher
**reports and schedules only** — it never edits code, commits, upgrades
dependencies, restarts services or spawns sessions. Everything below is how
a worker session handles what it files.

**Stable-only upgrade targets (framework rule, LOCA-121).** The watcher files
**stable releases only** — it never proposes rc/beta/alpha/SNAPSHOT versions as
upgrade targets (operator ruling on vodoravno VODO-584, 2026-12-17: "always use
stable lts releases … this should be part of the framework, not just for this
project"). A coordinate whose newest version is only a pre-release produces no
finding; a filed task that appears to need a pre-release is parked in
**Blocked** for the operator — never acted on.

**Where findings land — critical vs nice-to-have.** Routing rule (operator
directive 2026-12-10): **critical** maintenance tasks — security-vulnerability
fixes, dependency updates, tech-stack LTS upgrades — are created **directly in
the sprint's Todo lane**. **Nice-to-have** findings land in the sprint's
**Backlog** and are **activated (moved to Todo) by the watcher only once the
product lanes are empty** — a Backlog maintenance task while product work is
still open is expected, not broken. The watcher activates only tasks it
created itself (each carries a `MAINT-FP:` fingerprint in its description) and
never touches human tasks. Pulling follows the normal sprint rules: newest
active sprint, In Progress before Todo, highest importance (priority) first, then oldest by date.

**Critical maintenance reaches production through the full git flow.** Every
filed task carries its own workflow guidance; the rule behind it: **verify
fully on the local environment first** — the project's gate suite green AND
the service verified fully working and compatible (a build that only compiles
is not verified) — **then merge to the project's production branch**. Projects
deployed on **DigitalOcean App Platform** (today vodoravno and letterplop;
future projects like screeto the same) deploy a new version automatically on
merge to **master**, so an unverified change must never reach production.
**Regular (non-critical) watcher tasks keep the standard flow**: full
verification, merge to the integration branch (`develop` where the project
has one), then the operator triggers the deploy manually via a Paca task.

**Maintenance tasks are self-contained — the project stays deployable.**
Product work always takes priority over maintenance, but a maintenance task,
once picked up, must be completed so the project is
**deployable to production at any time** — never left broken mid-change,
whatever the outcome of individual steps. A session that cannot finish cleanly
restores the project to its last good state, or parks the task Blocked with
the state documented.

**Bugs are part of maintenance too.** Alongside dependency, security and LTS
work, maintenance sessions also **find and fix bugs that do not change the
project in product perspective** (internal defects, latent bugs, code-health
issues). Fix what you meet while doing maintenance work, or file it as a task
in the Maintanance sprint.

**Breaking changes get a planning step.** A task whose description carries a
`BREAKING CHANGE:` flag is a semver-major jump. Before writing any code,
record an **impact analysis + migration plan** as a comment on the task
(what breaks, what the upgrade touches, the rollback path), then proceed
through the normal flow. Minors and patches need no planning step.

**Autonomy boundary — auto class vs ask-and-block (LOCA-144, LOCA-138
story).** The operator-approved boundary for maintenance work (plan
`docs/PLAN-maint-autonomy-boundary.md`): a change is **auto class — no
operator gate** when ALL of these hold: (a) it is fully exercised by the
project's gate suite; (b) it is verified locally before the production
merge; (c) it is revertible with git alone — no production-state surgery;
(d) it involves no license change. Auto-class changes are implemented,
verified, merged and **reported asynchronously** (task comment +
spark-mail) — the veto is after-the-fact through revertibility, not a
pre-gate. **Ask and block** (park in Blocked with a specific question) when
the change is: a **framework-level major** — framework-level means the
application framework and build stack (Spring Boot, the Gradle plugin,
Hibernate ORM, the JDK/Node LTS line); majors of ordinary libraries (MySQL
Connector/J, rest-assured, liquibase, springdoc, …) are **not**
framework-level — framework-level decisions concentrate into
**one stack-migration plan per stack** and await the operator's approval of
that plan (one approval per migration, not thirteen per starter); anything with
**production-incompatibility risk** (data/schema impact, license change,
irreversible production state); **pre-release-only** targets; anything
needing **credentials or external input**.

**Dedupe is the watcher's job.** On re-scan, a finding that is still open
gets a comment on the existing task instead of a duplicate — so closing a
maintenance task is safe: the next scan files it again only if the problem
truly persists.

**Acceptance.** A maintenance task is Done exactly like any other:
implemented, the project's full gate suite green at task end, committed and
merged per the project's git flow, outcome commented on the task, then Done.
A dependency upgrade must keep the project's own tests passing — an upgrade
that only compiles is not done.

## Code Review → Paca Board Workflow

When the user asks for **any kind of code review** of this project (whole
project, a branch diff, a component, a commit range — any scope):

**All code-review tasks MUST be created under the <PROJECT> project** —
`<PROJECT-ID>` (task prefix `<PREFIX>`)<PROJECT BOARD/VIEW SPECIFICS — e.g.
the Bugs board view id>. Never create them in any other project or board.
After creating, verify they are visible via `list_tasks` and tell the user
the new `<PREFIX>-<n>` range so they can find them.

1. **Review pass first — findings only.** Do the review and produce findings;
   do NOT start fixing anything during the review pass unless the user
   explicitly asks to fix in the same request.
2. **Create one paca task per finding** (type **Bug**, status **Backlog**):
   - **Title:** `[Code Review] <short, specific description of the issue>` —
     the `[Code Review]` tag is ALWAYS the first part of the title.
   - **Description** (markdown), in this order: **Where** (file(s) and
     line(s)/symbol(s), plus branch/commit reviewed); **What** (what the code
     currently does and why it is a problem; quote the offending code if
     short); **Impact** (who/what is affected and how); **Suggested fix**
     (direction, not necessarily full code); **Acceptance criteria** (a
     checklist of concrete, verifiable conditions that must ALL be true for
     the issue to be accepted as fixed — the Done-gate criteria).
3. **Write a dated Markdown review doc** — `docs/<YYYY-MM-DD>-code-review-
   <topic>.md`. Contents: metadata (date, branch/commit range reviewed),
   verification status (build / tests / lint results actually run), all
   findings grouped by severity with location (file:line), what/why, impact,
   suggested fix, and a prioritized fix order. This doc + the paca tasks are
   the review's deliverables.
4. **No double-tracking** — before creating, check the board: if an existing
   open task already covers the finding, reference it instead of creating a
   new one.
5. Reply with a summary: one line per finding with its new `<PREFIX>-<n>`
   number and severity, and note that the findings await work.
6. **Commit before implementing** — when the user asks to work on the
   findings, first commit the review doc (and any CLAUDE.md changes); only
   then start the sequential per-task implementation loop.

**Working on the findings:** treat them exactly like general board bugs —
strictly sequential, one task at a time, highest priority first, pulled from
the **active sprints**, full per-task loop and Done gate.

## MCP Artifacts — Temp Files in `.mcp/`

All files downloaded or generated by MCP servers during a session — Playwright
screenshots, design exports, read attachments, saved network bodies, etc. — go
into the **`.mcp/`** temp directory at the repo root (`mkdir -p .mcp` first;
e.g. Playwright `browser_take_screenshot` with `filename: ".mcp/<task>-<what>.png"`).
Rules:

- **Never** drop MCP artifacts at the repo root or inside source dirs — only
  inside `.mcp/`.
- `.mcp/` is git-ignored — **never commit or track anything under it**.
- If a file must serve as evidence on a paca task, upload it as a task
  attachment (raw-API flow above) — then the local copy may be deleted.
- **Clean up:** delete the task's artifacts when the task reaches Done
  (`rm .mcp/<task>-*`); the whole dir may be wiped between sessions.

## Context Window Monitoring (compact / fresh-session hygiene)

The assistant has no direct usage tool, but the live session transcript
carries per-call `usage` blocks — measure the current window after each
**meaningful milestone**: a task marked Done, a bug reproduced, a build/
deploy/verification completed, a large diff or build output reviewed, or
BEFORE starting the next task.

```bash
f=$(ls -t ~/.claude/projects/$(pwd | sed 's|[/.]|-|g')/*.jsonl | head -1)
jq -s '[.[] | select(.type=="assistant") | .message.usage // empty] |
  {tokens: (last | .input_tokens + .cache_read_input_tokens), calls: length,
   out_total: ([.[].output_tokens] | add)}' "$f"
```

(`$(pwd | sed 's|[/.]|-|g')` maps the project path to the transcript dir slug,
e.g. `/home/i/work/<project>` → `-home-i-work-<project>`; most-recent `.jsonl`
= current session. If two sessions run in the same project, match the file by
`sessionId` instead.) Report one line per milestone in the reply, e.g.
`Context: ~116k (39% of the 300k band) after <PREFIX>-7 Done`. Bands — the
hard band is **300k tokens of used context (huge work)**:

- **< 150k** — normal, no action.
- **150–300k** — tighten context discipline: targeted `grep`/`Read` with
  `limit` instead of whole files, pipe big outputs through `head`/`tail`,
  never re-dump a file that's already in context, push long research/build
  runs to subagents so their output doesn't land in the main context. Past
  ~250k, proactively recommend the user run `/compact` with a focus line
  (what to keep: current task, working-tree state, open threads).
- **≥ 300k (huge work)** — recommend the user either `/compact` (if the
  remaining work is small and the session can still do it cheaply) or end the
  session FRESH and start a new one. Token usage does NOT trigger the handoff
  protocol — `HANDOFF.md` is maintained per completed queue task and the
  board is always accurate, so a fresh session adopts from the handoff or the
  board with nothing lost.

If the runtime context window is hard-capped below 300k (check with `/context`),
scale the bands down: hard trigger at 85% of the cap.

Constraint: the assistant cannot run `/compact` or `/clear` — the assistant
measures, reports, and prepares the handoff; the USER triggers compact/clear.

### Session handoff protocol (`HANDOFF.md`)

**Triggered by completed paca tasks from the queue — never by session token
usage.** After every queue task passes the Done gate and is marked Done, the
session rewrites the handoff, so it is always current at every task boundary
(a session may end, compact, or die at any task boundary without losing
state). It is also written whenever a session is about to end mid-task.
**When ALL queue tasks are done (queue exhausted — no active sprint has an In
Progress or Todo task; prepared-but-unactivated tasks left in the product
backlog do not count), the handoff MUST be deleted (`rm HANDOFF.md`), the
`.agenty-done` marker MUST be written, and the session MUST exit with
`/exit`** before the end of the session that finishes the last task. The
handoff lives at repo root as **`HANDOFF.md`, UNTRACKED — never commit it**:
all work must already be committed, so the file is a pointer and summary, not
a carrier of code.

**Writer — in this order (after each completed queue task, or at a mid-task
session ending):**

1. Commit all work; make the paca board statuses accurate (Done only when the
   Done gate is met; In Progress only for what is actually in flight).
2. Write/replace `HANDOFF.md` at repo root, exactly this structure:

   ```markdown
   # Session Handoff — <YYYY-MM-DD HH:MM>
   - Last completed task: <PREFIX-n> (Done — verified, deployed) | none yet
   - Previous session: <sessionId> (transcript: ~/.claude/projects/<slug>/<sessionId>.jsonl)
   - Branch / HEAD: <per-task branch, e.g. feature/<prefix>-170-slug> @ <sha> — for a resumed task this line names the branch to CONTINUE on (never create a new branch for an in-flight task)
   - Working tree: clean | <files and which task each belongs to>
   - Queue: <n> tasks left — next: <PREFIX-m> (status) | EMPTY — all queue tasks done
   - Paca board: <one line per non-Done task: number, status, state>
   - In-flight task: <PREFIX-n> — where it is (repro/fix/verify/Done gate), what's left | none
   - Next steps: 1) ... 2) ...
   - Environment: deploy state, seeded test data, anything the new session must know
   - Context at exit: ~<N>k tokens
   ```

3. **Queue exhausted → delete the handoff, declare done, exit:** verify via
   per-lane `list_tasks` that **no active sprint** has an In Progress or Todo
   task (both `statusId`s copied verbatim from this session's
   `list_task_statuses` — an unverified `statusId` returns an empty list and
   proves nothing), delete `HANDOFF.md` **before the end of this session**,
   write the `.agenty-done` marker at repo root (untracked, never
   commit; fields: `done=<UTC timestamp>`, `last_task=<PREFIX-n or 'none'>`,
   `reason=<one line>`), then **exit the session with `/exit`** — do not
   linger at the prompt (a live idle session blocks the watcher's idle
   spawner).
4. Tell the user the session is ready to end (quote the first next step; if
   the queue is empty, say the queue is done and `HANDOFF.md` was deleted).

**New session (reader) — how it detects the handoff:** CLAUDE.md is loaded at
session start, so this section IS the detection trigger. Before starting any
task (and at the first milestone check):

1. Check for `HANDOFF.md` at repo root. If it exists, it is a handoff from a
   previous session — **read it fully before doing anything else**.
2. Verify its claims against ground truth: `git status`, `git log --oneline
   -5`, paca board (per-lane `statusId` queries per the Board queries note
   above, never an unfiltered dump). The handoff is a summary, not truth — if
   they disagree, ground truth wins; note the discrepancy in the reply.
3. Announce detection in the reply: `Handoff detected from <date/session> —
   adopted state: <one line>`.
4. Continue with the handoff's "Next steps", maintaining the file per the
   writer rules: rewrite it after every completed queue task, and delete it
   once the queue is exhausted — before the end of the session that finishes
   the last task — so a later session cannot adopt stale state.
5. **No `HANDOFF.md`?** Normal when the queue is empty or the previous
   session did no queue work — the board alone is the marker. If the queue is
   NOT empty but the file is missing, adopt from the board instead (active
   sprints' In Progress lanes first — newest first — then the next pull from
   their Todo lanes) and re-establish `HANDOFF.md` after the first completed
   task. When the user says "continue the current / handover task": check the
   **In Progress** lane first (a task there is the in-flight handover task —
   verify its state with `git status`/`git log` before resuming); if the lane
   is empty, the current handover task is the next pull per the
   board-is-the-marker rule. Announce the adopted task in one line (number,
   status, basis) before starting it.

### Closing a session with no work left (agenty watcher)

Sessions in this project are run by the **agenty watcher**
(`~/.local/share/agenty/DESIGN.md` — per-project handoff rotation + idle
spawner). The watcher only spawns a new session when **no live session
exists** for the project, so a finished session that lingers at the REPL prompt
blocks the idle spawner forever. Protocol:

- **No work left** (queue exhausted, or a board check finds no open tasks):
  after deleting `HANDOFF.md`, write the **`.agenty-done`** marker at
  repo root (untracked — git-ignored; fields: `done=<UTC timestamp>`,
  `last_task=<PREFIX-n or 'none'>`, `reason=<one line>`; write/refresh it,
  never commit it) and **exit the session with `/exit`** — do not linger at
  the prompt. The watcher reclaims the pane and schedules the next board-check
  (PULL) session.
- **Watcher backstop:** a lingering RUNNING session with a **fresh**
  (written during this session's life) **stable** (unchanged across a poll)
  **unconsumed** `.agenty-done` marker is stopped (C-c → 180s grace →
  kill) and restarted with the PULL prompt; done-rotations are rate-limited to
  one per `WATCH_DONE_COOLDOWN` so an empty queue cannot churn a rotate loop.
  The marker is deleted when consumed.
- **Work picked up:** whenever a session picks up or resumes a task, it
  **deletes** `.agenty-done` first (work has resumed); a session that
  starts with a `HANDOFF.md` deletes any stale marker before working.
- **"End your turn" (rather than exit) remains correct only** when a fresh
  `HANDOFF.md` is left behind (the watcher's handoff rotation continues the
  work) or when ending mid-task (write `HANDOFF.md` first). Never end a turn
  mid-task silently.

## Commands

```bash
<PROJECT COMMANDS — one line each, with what they do:
  <GATE-COMMAND>            # full build + all tests (the Done gate)
  targeted test command      # backend tests only / affected classes
  frontend test command     # frontend unit tests only
  e2e command                # Playwright e2e (notes on browser binaries)
  <DEPLOY MECHANICS>        # redeploy with the rebuild flag
  container/app logs         # logs
  health/version check       # curl/CLI proving the running version>
```

<PROJECT COMMAND NOTES — e2e specifics (browser-binary provisioning,
config caps, Chromium-only specs), variant/feature builds, CI pipeline
checks, ratchet policies for quality gates. Keep every project-specific
detail that belongs to the build, not to the standard.>

## Local dev env files

The credential-bearing local env files (`.env`<PROJECT ENV FILE(S) — e.g. a
second file per variant>) are **git-ignored** — never commit them. The
committed templates (`.env.example`<PROJECT TEMPLATES>) hold local-dev
defaults only, **no real secrets**. <PROJECT ENV SPECIFICS — how the stack
consumes them: copy commands, compose auto-load, `set -a; . ./.env; set +a`
for bootRun, inline compose defaults, which variables the app resolves and
their defaults.>

## Code Conventions

### Java (Spring Boot)

- Lombok: `@Getter`, `@Setter`, `@RequiredArgsConstructor`.
- **Dependency injection: ALWAYS constructor injection** (explicit constructor
  or `@RequiredArgsConstructor` final fields), and **records for small
  value/config types**. **No `@Autowired` field injection, no `@Value`
  fields** — `@Value` is only allowed on constructor parameters (or `@Bean`
  factory methods).
- <PROJECT LAYOUT RULES — package architecture (domain vs application vs
  persistence vs web), ArchUnit rules, entity/repository visibility, API
  versioning, config file split.>
- Fix checkstyle/lint violations in new code — never suppress project rules.

### Angular (Frontend)

- Standalone components, proper subscription cleanup; signals for reactive
  state where appropriate.
- <PROJECT FRONTEND RULES — unit-test runner (Jest/Vitest) and its config,
  Playwright for E2E on critical user flows, lint gates, generated static
  dirs that must never be edited by hand, animation-test specifics.>

## Verification pipeline & Test Quality

The pipeline is the project's gate command (`<GATE-COMMAND>`) — one suite,
three roles: per-commit safety net (the hook), iteration tool, and the
authoritative task-end gate (this whole gate run once, clean, at the end of
the task). Test quality rules (sibling-project standard):

- A check must **fail when the behavior it guards is broken** — a check that
  passes against a broken implementation is a bug in the check.
- Every new behavior, script or install step lands **together with** its
  check (TDD: red first, then implementation, then green).
- The suite must stay hermetic and fast; anything requiring a live daemon,
  real HOME or network goes behind an optional probe that SKIPs cleanly.
- Assert actual behavior (return values, state changes, mock calls); test
  happy path AND edge cases (empty inputs, nulls, boundaries); tests must
  FAIL if implementation is broken; prefer integration tests over unit tests
  for repository/service interactions; use real data, not empty collections.
- <PROJECT QUALITY-GATE SPECIFICS — coverage/ratchet floors and their policy
  ("never loosen a threshold to make a red build green"), mutation gates if
  the project has any (follow the machine-wide policy in the session prompt).>

## Git Flow

Branches: `<PRODUCTION-BRANCH>` — production; `<INTEGRATION-BRANCH>` —
integration (the local environment is ALWAYS built from it); `feature/*` /
`release/*` — all new work. `<PRODUCTION-BRANCH>` is pushed ONLY by the
release procedure (projects without a release procedure: deploy is the CI
build). NEVER bypass pre-commit hooks (`--no-verify`) — if a hook fails, fix
the underlying issue. Because deployment copies from the integration branch,
**it must be green at all times**: if a task is abandoned or fails mid-flight,
the machine still runs the last deployed green version.

### Every task (the worker's per-task branch flow)

One branch per task, 1:1 — never work two tasks on one branch, never start a
task on `<INTEGRATION-BRANCH>`/`<PRODUCTION-BRANCH>`, never start a task on a
previous task's branch.

1. **Gate** — working tree clean (only gitignored/untracked session files:
   `HANDOFF.md`, `.agenty-*`, `.mcp/`).
2. **Sync the integration branch** — `git fetch origin && git checkout
   <INTEGRATION-BRANCH> && git pull --ff-only origin <INTEGRATION-BRANCH>`
   (skip while `origin` is absent; sync = local `<INTEGRATION-BRANCH>` is
   current).
3. **Branch** — `git checkout -b feature/<prefix-n>-<slug>
   <INTEGRATION-BRANCH>`. A task being **resumed** (In Progress lane /
   `HANDOFF.md`'s Branch line) instead checks out its EXISTING branch and
   never creates a new one.
4. **Implement** — the normal per-task loop (TDD, `<GATE-COMMAND>` green),
   all commits on the per-task branch.
5. **Version bump** — `<VERSION SOURCE OF TRUTH — e.g. build.gradle
   version = 'x.y.z'>`, the single source of truth. `patch` for
   fixes/small work, `minor` for a meaningful feature; **`major` ONLY if the
   task description states it**. Commit on the per-task branch BEFORE any
   push: `chore: bump version to <x.y.z> (<PREFIX-n>)`. Add the release entry
   to `CHANGELOG.md` in the same bump commit.
6. **Push in order** (when `origin` exists) — per-task branch first, then the
   integration branch:
   ```
   git push -u origin feature/<prefix-n>-<slug>
   git checkout <INTEGRATION-BRANCH>
   git merge --no-ff feature/<prefix-n>-<slug> -m "Merge feature/<prefix-n>-<slug> into <INTEGRATION-BRANCH> (<PREFIX-n>)"
   git push origin <INTEGRATION-BRANCH>
   ```
7. **Delete the merged remote branch** — `git push origin --delete
   feature/<prefix-n>-<slug>` (and `git branch -d` locally) so the remote does
   not accumulate stale branches.
8. **Deploy from `<INTEGRATION-BRANCH>`** (NEVER from the feature branch) —
   exactly once, at the Done gate: `<DEPLOY MECHANICS>`, then the project's
   health checks.

**Done gate (extended)** — a task is Done only when its per-task branch is
committed, merged `--no-ff` into `<INTEGRATION-BRANCH>` (and pushed where a
remote exists), version bumped, and the machine is deployed and health-checked
at that version.

**Failure rules** — if the build is red or a merge conflicts: do NOT
push/merge; the task stays In Progress; record the branch + failed step in
`HANDOFF.md`; the next session resumes the SAME branch. A BLOCKED task's
branch is kept (work preserved, pushed once a remote exists) but not merged.

### Release tasks (production builds)

<PROJECT RELEASE PROCEDURE — keep the project's existing release section here
when it has one (release branch carrying the bump through the integration
branch → merge into the production branch and push → build + verify the
release artifacts into `builds/` → working tree back on the integration
branch). Omit this subsection entirely for projects whose deploy is just CI.>

## Deploy — the end of every completed task

The framework's "latest version on the machine": after the merge, make the
running system the version `<INTEGRATION-BRANCH>` just became. Never deploy
mid-iteration — the deploy happens **once per task, at the Done gate**
(immediately before the after-state verification; no intermediate iteration
deploys).

1. **Gate** — `<GATE-COMMAND>` green, run once, clean, at the task end.
2. **Merge + bump** — per Git Flow (branch merged `--no-ff` into
   `<INTEGRATION-BRANCH>`; `VERSION` + `CHANGELOG.md` bumped and committed on
   the branch before the merge).
3. **Deploy** — `<DEPLOY MECHANICS — exact rebuild + recreate commands, from
   <INTEGRATION-BRANCH>; include every stack the project runs>`.
4. **Health checks** — <PROJECT HEALTH CHECKS — service/container up, app
   responds, running version matches the bumped version>.

If a health check fails: the task is NOT Done — record the failure in
`HANDOFF.md`, keep the task In Progress, and fix forward (never roll the
integration branch back to a broken state; a bad merge is reverted properly
with a new commit).

## Ground rules & safety

- **No secrets in git.** Credentials (paca API key, design-tool passwords)
  live only outside the repo; tracked templates carry `<REPLACE_ME:...>`
  placeholders. Where a smoke suite exists, it enforces this on every commit.
  Never copy a real credential file into the repo.
- **The commit hook runs the project's test suite** on every commit — wire it
  in every project, including future ones (husky or `.githooks/` +
  `core.hooksPath`); a docs-only skip is allowed, a silent no-hook is not.
  Never bypass it (`--no-verify`).
- **`<INTEGRATION-BRANCH>` must stay green at all times** — every deploy
  copies from it; a failed or abandoned task never leaves it broken.
- **Idempotence is a hard requirement** for anything that touches the live
  layout: re-running must be a no-op (or a clean refresh), never a destructive
  surprise. Config is seeded only when missing and never overwritten.
- Comments explain **why**, with dated incident notes when a line exists
  because of a past failure (the codebase convention).
- Writing for humans: everything the user reads — paca task titles and
  descriptions, task comments, review findings, summaries — is high-level
  first, plain language, with low-level terms (paths, IDs, commands) only
  where they carry useful information.
- **Project documentation must reflect the current project state.** README,
  design docs and guides describe what the system does today, not what it
  used to do; when a task changes behavior, update the affected docs in the
  same task, and treat a doc that contradicts the running system as a defect
  to fix. The framework states this in every worker prompt — it is general
  framework behavior for all agenty-managed projects (LOCA-95).