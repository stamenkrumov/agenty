# Dependency-maintenance watcher — design (revised per operator redirect, 2026-12-07)

**Status:** design revised 2026-12-07 (LOCA-3) per the operator's redirect
(LOCA-3 comment `aba1d878`, 13:54 UTC). This **supersedes the same-day
morning design**, which was infrastructure-focused (OS security updates,
Node/CLI LTS currency, trivy image scans) and was parked awaiting sign-off;
the operator re-scoped it instead of answering its questions. Implementation
shipped in LOCA-4 (2026-12-07); revised again on 2026-12-10 by **LOCA-37**
(operator directive — see "LOCA-37 revision" below, which is the current
truth where the design text below it disagrees). Revised once more on
2026-12-15 by **LOCA-81** (operator directive: the timer cadence moved
weekly → daily), then on 2026-12-17 by **LOCA-119** (cadence daily → **hourly**
by default — see §When it runs) and by **LOCA-121** (operator ruling: the
watcher files **stable upgrade targets only** — see "LOCA-121 revision"
below), and on 2026-12-30 by **LOCA-260** (the context-aware, AI-powered
maintainer — see "LOCA-260 revision" below, which is the current truth where
the design text disagrees about what a target's ecosystems ARE). The
task-rotation watcher is unaffected by this document.

## Goal (the operator redirect)

> "The intention of this functionality is to update the technology stack of
> the developed projects, not the infrastructure — gradle dependencies, npm
> dependencies, etc. … scheduled and implemented on a regular basis — e.g.
> once a week … In a special sprint for this kind of activities to not
> polute the product sprints. … For major breaking changes please also make
> sure the rules state these changes should be planned more carefuly."

Concretely, the system must guarantee:

1. **Scope** — dependency updates of the developed projects (gradle, npm,
   pip): version currency + vulnerability patches. **Out of scope**
   (superseded): OS packages, Node/CLI LTS currency, container-image scans.
2. **Timing** — the work happens only in time slots with no other product
   work (idle windows), never while product development is live.
3. **Cadence** — regular, e.g. weekly.
4. **Output** — the watcher uses Paca to create tasks for such activities
   (updates, vulnerability patches, etc.) in a **dedicated maintenance
   sprint** per project board, so product sprints stay clean.
5. **Goal state** — the developed software always runs up-to-date
   dependencies: low security risk, current apps.
6. **Breaking changes** — major/breaking updates are planned more carefully;
   the rules must say so (§Implementation of updates).

## LOCA-37 revision (2026-12-10, operator directive)

Four behaviors changed (the sections below are kept as design history; this
section is the current truth):

1. **Sprint naming and ensure-if-missing.** The per-board dedicated sprint is
   named **Maintanance** (the operator's canonical spelling). The watcher
   always searches for it — case-insensitive exact-name match — and
   **creates it when missing**, so every watched project complies with the
   mechanism automatically on its next pass. Boards that already carry the
   LOCA-4-era **Maintenance** sprint keep it as a legacy alias: no rename, no
   duplicate sprint, no orphaned tasks.
2. **Lane routing replaces "every finding starts in Backlog".** Critical
   maintenance tasks — **security-vulnerability fixes, dependency updates,
   tech-stack LTS upgrades** — are created **directly in the maintenance
   sprint's Todo lane**. Nice-to-have findings go to the **Backlog lane**,
   where the idle-activation gate (Backlog → Todo only when the product
   lanes are empty) still governs them. The run-time idle gate is unchanged:
   the watcher still scans only while the box is idle. Accepted consequence:
   a freshly created maintenance sprint is the *newest* sprint on boards
   whose product sprints are older, so critical findings can be pulled ahead
   of those older product sprints; where product sprints are newer, sprint
   ordering keeps maintenance last.
3. **Tech-stack LTS currency is back in scope** — as the projects' own
   runtimes, not OS/infrastructure: Node (`.nvmrc` / `package.json`
   `engines.node`) and the JVM (root `build.gradle(.kts)` toolchain
   declarations) below the configurable LTS floors (`MAINT_NODE_LTS_MAJOR`,
   default 22; `MAINT_JAVA_LTS_MAJOR`, default 21) file `lts` findings —
   critical, with the major-jump planning-step rule applying as usual.
4. **Git-flow and deploy guidance travel with every filed task.** Critical
   tasks carry: verify fully on the local environment FIRST (gate suite green
   **and** the service verified fully working and compatible), then merge to
   the **production branch** — DigitalOcean App Platform projects deploy
   automatically on merge to `master`, so an unverified change must never
   reach production. Regular watcher tasks keep the standard flow: full
   verification, merge to the integration branch (`develop` where the
   project has one), then the operator triggers the deploy manually via a
   Paca task. Maintenance scope also explicitly includes **finding and
   fixing bugs that do not change the project in product perspective**.

## LOCA-121 revision (2026-12-17, operator ruling): stable-only upgrade targets

Operator ruling on vodoravno **VODO-584** (2026-12-17): *"Please always use
stable lts releases. … this should be part of the framework, not just for this
project."* The watcher's version resolution now files **stable releases only**:

1. **Pre-release targets are never filed.** A currency finding whose target is
   a pre-release — Maven/semver/npm suffixes (`rc`, `alpha`, `beta`, `-M`,
   `-SNAPSHOT`, `dev`, `preview`, `canary`, `next`, `nightly`, `ea`, …),
   dot-separated marker segments (`1.0.rc2`, `8.0.0.CR3` — the LOCA-140 fix,
   2026-12-18: Maven's CR channel was missing from the marker list, so the
   vodoravno hibernate-jcache target passed as stable) or PEP 440 glued forms
   (`1.0rc1`, `2.0b2`, `1.0dev12`) — is dropped in every ecosystem the watcher
   scans (gradle / npm / pip), in `add_finding`, the single funnel every
   scanner writes through. Stable platform/classifier suffixes pass through
   (`-jre`, `-android`, `-redhat-1`, `.Final`, `.post1` — a post-release is a
   stable release).
2. **No stable newer version → no finding.** The real trigger: Maven Central
   reports `com.fasterxml.jackson.core:jackson-annotations` `3.0-rc5` as both
   `<latest>` and `<release>` (the 3.0 line exists only as release candidates
   and was never finalized), so a raw "latest version" check proposed an rc as
   the upgrade target for a coordinate shared by Spring's Jackson 2 stack and
   webauthn4j's security-critical Jackson 3 stack. With the filter such a
   coordinate produces nothing; the MAINT-FP dedupe handles repeats when a
   stable later appears.
3. **The policy travels with every filed currency task** (same pattern as the
   LOCA-119 self-containment rule): a worker who meets an update that appears
   to need a pre-release parks the task in Blocked and asks the operator —
   never acts on it. Dropped findings are logged (`dropped pre-release
   target: …`) so an operator can see why a coordinate produced nothing.
4. **The rule is framework-wide**, not per-project: it lives in the watcher
   (all ecosystems), in the shared skeleton prompt every project inherits, and
   here. Behavior is covered by `tests/watcher.sh` **M19** (npm `latest` rc,
   the jackson-annotations gradle case, the hibernate-jcache `8.0.0.CR3`
   case, pip `2.0.0rc1`, plus a stable control per ecosystem and a
   pre-release CURRENT that still files its stable target).

## LOCA-143 revision (2026-12-18): the phantom "current" — resolution cross-check

The gradle scan trusted the versions-plugin's own view of a dependency's
current version. That view does not apply a platform BOM's constraints: for a
versionless dependency managed by e.g. Spring Boot's dependency-management
plugin, the plugin reported a **stale** current (value-screener's
`io.micrometer:micrometer-observation` at 1.18.0 while the real resolution had
been 1.18.1 ever since SCRE-639 bumped the platform), so every pass re-filed
the same phantom "update available" finding — a churn loop of six filings on
value-screener in under 48 hours, each closed by a worker session as "stale
finding — already satisfied" with zero real work done.

The fix, in the watcher's own init script and `scan_gradle`:

1. **The init script dumps the ACTUAL resolution.** A `doLast` appended to
   `dependencyUpdates` writes `build/maint-resolved.json` — every
   resolvable configuration's FULL dependency graph (first-level plus
   transitives, BOM constraints applied) as coordinate → resolved versions.
   Best-effort by contract: a failure there only means the cross-check is
   skipped; it never fails the build or the report.
2. **`scan_gradle` drops findings reality contradicts.** A currency finding
   whose coordinate appears in the dump with a resolved version that already
   **meets the target** (numeric segment compare — `ver_ge`, "1.10.0" beats
   "1.9.0") produces no finding; the drop is logged with the coordinate
   (`dropped phantom finding: …`) so an operator can see why. The "available"
   side keeps coming from the plugin.
3. **Unknown never drops.** No dump (old Gradle, failed doLast, unreadable
   file) or a coordinate absent from it → the finding is kept exactly as
   reported — the pre-LOCA-143 behavior is the conservative fallback.
   Dedupe and fail-closed behavior (LOCA-141) are untouched.

**Gradle 9 follow-up (same day).** The first version of the dump read
`d.module.version` and walked only `compileClasspath`/`runtimeClasspath`.
Both were wrong on Gradle 9 — every live target runs 9.x: `ResolvedDependency
.module` became an internal type whose `.group/.name/.version` are not
Groovy-accessible (the exception was swallowed per configuration, producing an
**empty-but-valid** dump the watcher read as "nothing to cross-check"), and
the value-screener phantom is a `testImplementation` dependency no main-config
dump could ever see. The fixed dump walks **every resolvable configuration**
and the full graph, and extracts coordinates through a fallback chain proven
on Gradle 8 and 9 (`module.group/.name/.version` → `module.id` accessors →
`module.id.toString()` split). An empty dump is now **logged**
(`resolved-version dump EMPTY`) so the silent-empty state can never ship
unnoticed again; the live dry-run against value-screener is what caught it.

Behavior is covered by `tests/watcher.sh` **M23** (the micrometer phantom
dropped; real update, resolution-below-target and absent-from-dump controls
still filed; `ver_ge` semantics checked directly; dump-less pass keeps the
old shape). LTS and security findings never pass through the cross-check —
their targets are not registry versions.

## LOCA-145 revision (2026-12-18): compatible-line upgrade targets

The operator's rule (LOCA-138 story, plan
`docs/PLAN-maint-autonomy-boundary.md`): upgrades land on **the last stable
version compatible with the current main stack** — "the highest stable version
within the current major line" — not the registry's newest stable. The first
real run's 58 findings showed why: for a Spring Boot 3.5 / Jackson 2 era stack
the registry newest is routinely a different stack line (Spring Boot 4.2 /
Jackson 3), and filing it per coordinate floods the Todo lane with breaking
tasks no worker can land alone.

1. **Every currency target resolves through the full version list** — gradle
   via Maven Central `maven-metadata.xml` per coordinate, npm via
   `npm view <pkg> versions --json`, pip via the PyPI JSON API. The selected
   target is the **highest stable within the current major line**; pre-releases
   never win the selection (LOCA-121's stable-only rule applies to the list
   too). LTS and security findings are untouched — their targets are not
   registry versions.
2. **Cross-major-only coordinates file no per-coordinate task.** When no
   stable newer than the installed version exists within the line and every
   newer stable is cross-major, the coordinate becomes a **stack signal**:
   logged, listed in the report mirror, and held as an internal marker
   (`STACK_SIGNALS`) that LOCA-146's choreography groups into ONE
   stack-migration main task with linked dependents. A coordinate that is
   simply current produces nothing at all.
3. **Unknown never drops — the conservative fallback.** When the version list
   is unavailable (fetch failure, no usable versions) or the current version
   is unusable, the coordinate keeps the registry target exactly as reported —
   the pre-LOCA-145 shape (the LOCA-143 discipline). A transient registry
   outage must not silently empty an hour's findings. The fallback never emits
   a stack signal (the list said nothing) and never aborts the pass; the
   fallback is logged (`keeping registry target … as reported`).
4. **The registries are tunables**: `MAINT_MAVEN_BASE` / `MAINT_PYPI_BASE` in
   the conf (mirrors or fixture trees — a `file://` base is how the suite
   stubs them hermetically; no test ever touches the live network).

Behavior is covered by `tests/watcher.sh` **M24** (within-line selection in
all three ecosystems — the highest stable in line, not the registry newest,
not the in-line pre-release; controls keep filing the in-line latest), **M25**
(cross-major-only → no standalone per-coordinate task + logged stack signal —
evolved by LOCA-146, see below; an up-to-date coordinate is silent; dry-run
stays write-free) and **M26** (fetch failure → registry target kept, no
signals, pass completes). M02/M04/M06/M19 — fixture-less scenarios — stay
green on the fallback path by design.

## LOCA-146 revision (2026-12-18): stack-migration choreography

Component 4 of the LOCA-138 story (plan `docs/PLAN-maint-autonomy-boundary.md`):
the stack signals LOCA-145 holds are no longer dead weight — the watcher
**choreographs a stack migration as ONE piece of work** instead of leaving
cross-major coordinates unfiled:

1. **Every signal joins a stack family.** A family is the framework/stack a
   coordinate belongs to: built-in rules cover Spring Boot, Hibernate ORM and
   Jackson (gradle group-ids, dot-boundary matching) and `@angular` (npm
   scope). A coordinate matching no rule names its own family (gradle: the
   group-id; npm scoped: the scope without `@`; npm unscoped: the coordinate;
   pip: the package name) — **a stack migration is never silently dropped**.
   `MAINT_STACKS` in the conf (`"prefix|Family Name"` entries) is checked
   first and overrides the built-ins; the same family name **merges** several
   groups into one family. Family identity is the name.
2. **One main per family; the per-coordinate upgrades are linked.** The main
   — `stack(<eco>): <name> <A> → <B> migration`, A/B the migration's two major
   lines — is filed at breaking importance, straight in Todo, and carries the
   planning step (impact analysis + migration plan + rollback path), the
   approval gate (**one approval per migration** — a framework-level decision
   that concentrates into one stack-migration plan), and the plan-document
   reference. Each coordinate becomes a **linked dependent**
   (`deps(<eco>): <coord> <cur> → <latest>`, `parent_task_id` = the main) whose
   first line is the WAITING-ON gate: do not start until the migration plan is
   approved and merged; it closes with the main.
3. **Dedupe rides the main only.** The family fingerprint
   (`MAINT-FP: maint:<base>:stack:<eco>:<name>`) lives on the main: a re-scan
   with the main open comments on it (naming the current coordinates) and never
   files a duplicate; a Done main is closed history — the family re-files fresh
   and the old linked set stays behind as history. Linked tasks follow the
   main's lifecycle and are never re-filed on their own.
4. **The report mirrors the families** (`## Stack families`), replacing the
   LOCA-145 signals section — a dry-run shows exactly the shape a real pass
   would schedule. The board phase covers the union of finding bases and
   family bases, so a project whose only output is a stack signal still
   reaches the board.

Behavior is covered by `tests/watcher.sh` **M27** (the core: two families —
gradle Spring Boot, npm angular — each filing ONE main with the planning /
approval / plan-document markers at breaking importance in Todo, plus linked
dependents carrying the parent and the WAITING-ON line; no standalone
currency task), **M28** (re-scan with the main open → one comment, zero new
tasks; Done main → fresh re-file) and **M29** (the `MAINT_STACKS` override
merges two group-ids into one family; a single-coordinate family still files;
an unmatched coordinate self-names). **M25** evolved with this revision: its
signals now materialize as family mains + linked dependents instead of "zero
tasks".

## LOCA-187 revision (2026-12-21): premise repair — the creator verifies doability

The dead-end-task report (SCRE-689, plus the same-day vodoravno junit churn):
the watcher filed upgrade tasks no worker could act on. The mechanism is a
compound of the two revisions above. The versions-plugin reports a **bogus
"current"** for a BOM-managed versionless dependency (its own resolution does
not apply the platform BOM's constraint): `junit-platform-launcher` at 1.14.4
on value-screener, while the real junit-bom 6.1.3 resolution had been 6.1.3
since the Boot 4.2 migration. The LOCA-143 cross-check only drops a finding
whose resolution **meets the raw report target** — the raw target here was the
milestone 6.2.0-M1 (6.1.3 < 6.2.0-M1, so the finding survived) — and LOCA-145
then re-anchored the target within the **bogus current's** major line, filing
"1.14.4 → 1.14.5": a false premise on the legacy JUnit 5 line. Adopting it
would have been a downgrade breaking the BOM-managed junit-platform-engine;
the worker verified, found the premise false and parked the task Blocked per
protocol — a dead-end task burning operator review time.

The fix — the operator's rule that **the task creator verifies doability
before filing** (agent-agnostic: the check is the watcher's own, not the
worker's):

1. **The dump is the premise's source of truth.** When the resolved dump holds
   the coordinate, the actual resolution is what the build consumes — the
   finding's `current` is **repaired** to it before target resolution (logged:
   `premise repair: <coord> — plugin reported '<cur>', actual resolution
   <v>`). The plugin's "available" side still comes from the plugin.
2. **A repaired premise can only file true work.** With the true current, the
   LOCA-145 line resolution runs against reality: SCRE-689's coordinate
   resolves "uptodate" (6.1.3 is the newest stable; 6.2.0-M1 is a milestone)
   and is never filed. A coordinate that IS genuinely behind still files —
   against its true premise (repair-lib 1.5.0 → 1.6.0, never 1.0.0 → 1.6.0).
3. **Unknown never drops.** A coordinate absent from the dump keeps the
   reported current exactly as before — the LOCA-143/145 conservative fallback
   is untouched. The LOCA-143 "meets the raw target" drop stays as the fast
   path.

The repair also stops the noise on already-parked dead ends: a re-scan no
longer produces the finding at all, so the hourly "MAINT-FP re-scan" comments
on the Blocked tasks cease (the tasks themselves stay for the operator to
close). LTS and security findings never pass through the repair — their
currents are toolchain floors, not registry versions.

Behavior is covered by `tests/watcher.sh` **M30** (the exact SCRE-689 shape
never reaches the board; a stale-but-real coordinate files against its true
premise; a dump-less coordinate files as reported; the repair is logged with
the coordinate).

## LOCA-190 revision (2026-12-21): context-aware scans

The pass is now **context-aware** in two ways (framework feature; design
record `docs/PLAN-context-aware-scans.md`, `docs/DESIGN.md` §21):

1. **Digest refresh before each scan.** Before a project's scan the watcher
   refreshes that project's context digest through the framework CLI
   (`agenty context <dir> --path`, keyed by the repo top when the target sits
   in one). The CLI is TTL-gated (a fresh digest is a no-op) and its failure
   is never fatal: the scan proceeds on whatever digest says, and the workers
   of filed tasks read the same file at startup. An absent binary (no digest
   face on this machine) skips **silently** — no hourly noise; the refresh is
   recorded in the report's `## Context` section (path + build time) when it
   happens.

2. **The git-bump cross-check.** A currency finding whose coordinate a commit
   inside the window already bumped **in the ecosystem's manifests** is
   dropped with a logged reason (`context drop: <eco>/<comp> — bumped in
   <sha>`) and a report line. The evidence rule is the strict one: the
   coordinate must appear in a changed hunk (`git show --unified=0`) of a
   manifest file (`package.json`/lockfiles for npm, `build.gradle(.kts)`/
   `settings.gradle(.kts)` for gradle, `requirements*.txt`/`pyproject.toml`/
   `setup.py`/`setup.cfg` for pip) belonging to that ecosystem — not merely
   "the commit mentioned it somewhere". This targets the LOCA-143 phantom
   churn lesson: a bump landed minutes ago, the registry still reports the
   old coordinate as current for hours, and the raw check files an "update
   available" task for work already done.

The **unknown never drops** discipline (LOCA-143) holds throughout: no git
repo at the target, no commits in the window, no manifest match, an unknown
ecosystem, a degenerate window (`MAINT_CONTEXT_WINDOW_DAYS` not a positive
integer) — the finding is kept exactly as reported. LTS and security findings
never pass through the cross-check (their targets are toolchain floors and
advisory ranges, not registry versions), and the dedupe semantics stay
untouched: a drop never reaches the fingerprint, so a later pass re-evaluates
from scratch.

**Config** (live conf `~/.config/agenty/maintenance.conf`, seeded once by
`install.sh`): `MAINT_CONTEXT="on"` (`off` disables both features and
restores the pre-LOCA-190 behavior exactly), `MAINT_CONTEXT_WINDOW_DAYS=14`
(the bump-lookback window), `MAINT_AGENTY_BIN` (the framework binary the
refresh calls — the test harness points it at a stub).

Behavior is covered by `tests/watcher.sh` **M31–M33**: M31 (a coordinate
bumped inside the window drops with its logged reason while the unbumped
control on the same repo still files; the digest-refresh wiring lands in the
report), M32 (`MAINT_CONTEXT=off` files both findings and the report carries
no context section), M33 (a non-git target files exactly as reported; the
absent digest binary skips silently).

## LOCA-259 revision (2026-12-30): the NVD vulnerability layer

Gradle coordinates are now also checked against the **NVD** (National
Vulnerability Database) — a locally refreshed corpus of CVE records, so
vulnerability findings no longer depend on a live network call at scan time
and the same data backs the MCP tools (`nvd_cve_lookup`,
`nvd_dependency_check`, `nvd_corpus_status` — docs/MCP-SERVER.md). The layer
lives in `watchers/maintenance/nvd.sh` (deployed beside the watcher as
`~/.local/share/agenty/nvd.sh`; sourced, never executed — a missing library
leaves the layer inert, never fails a pass).

**The key** — the layer refreshes only WITH a machine-level NVD API key
(the free instant one at
https://nvd.nist.gov/developers/request-an-api-key). Env `NVD_API_KEY` wins;
otherwise the file `~/.config/agenty/nvd.env` (mode 600, `NVD_API_KEY=<key>`):

    mkdir -p ~/.config/agenty
    printf 'NVD_API_KEY=<key>\n' > ~/.config/agenty/nvd.env
    chmod 600 ~/.config/agenty/nvd.env

`install.sh` **offers to store the key** when it runs on an interactive
terminal — paste to store (input hidden), Enter to skip; the file is seeded
once and an existing `nvd.env` is never overwritten. A non-interactive
install (CI, scripts) skips the offer silently, and the key is never printed
or logged. Without a key the layer is **skipped with a logged note and the
pass stays green** (no CVE findings — never invented coverage);
`maintenance.sh --status` says `NO KEY` and names the file, and `agenty
audit` files a **misconfiguration finding** for it (area `config`, id
`nvd-key-missing`) carrying the request URL and the storage procedure — the
finding stands until a key appears, and a standing dismissal is respected.

**The corpus** — `~/.local/state/agenty/nvd/`: `corpus.ndjson` (one trimmed
CVE per line: id, published, lastMod, severity, score, summary,
sourceIdentifier, and the CPE match records with their version-range
bounds), `seed.json` (the resumable first-run seed state), `cursor.json`
(the incremental refresh's parked mid-chunk resume point), `watermark` (the
`lastModStartDate` the next refresh continues from) and `status.json`
(refresh stats + last error + the seeding flag — the MCP corpus-status tool
reads the same file). **Every `lastMod` window is ≤ `MAINT_NVD_CHUNK_DAYS`
wide** — the live API 2.0 answers a window over 120 days with a bare HTTP
404 (measured 2026-12-30, LOCA-262), so a wide window can simply not be
sent. The first run **seeds the full history** (`MAINT_NVD_SEED_DAYS`,
default ~30 years ≈ all of NVD) in newest-first chunks: the API's bulk
re-analysis stamps recent lastMods across the corpus, so the recent windows
are the huge ones and the old ones answer in one (often empty) page each —
newest-first makes the corpus useful for modern dependencies immediately
instead of pinning it to an ancient slice forever. A page-budget-capped pass
persists the in-progress window's page index (`seed.json` while seeding,
`cursor.json` after) and **resumes there** next pass — a completed slice is
never re-fetched; coverage grows across passes. Later passes refresh
[watermark, now] in ascending chunks, the watermark advancing **per
completed chunk**. Refreshes are **fail-closed**: state advances only on a
successful, merged window, so a failed refresh retries the same window next
pass — unknown never means "no CVEs". Rate limits are respected (50 req/30 s
with a key — 700 ms between pages; 429/503 back off and retry twice).

**Matching** — a corpus product matches an artifact exactly (case-
insensitive) or as a **family** (the artifact starts with the product plus
`-`: `log4j-core` ↔ NVD product `log4j` — the CPE dictionary names families,
Maven names modules). Version ranges are judged with the watcher's own
`ver_ge`; an entry with no range stated matches only its exact CPE version (a
wildcard never matches — the core reports only what it can prove). Findings
ride the **existing security path**: one task per (coordinate, severity),
title `sec(<eco>): <coordinate> — <severity> vulnerability`, fingerprint
`maint:<base>:<eco>:<coordinate>:<severity>` (dedupe + comment-on-open-task
as always), Todo lane, the NVD page of the first covering CVE as the link.

**Config** (live conf, all optional): `MAINT_NVD_ENABLED="on"` (`off`
disables the layer), `MAINT_NVD_KEY_FILE`, `MAINT_NVD_STATE` (corpus dir),
`MAINT_NVD_BASE` (the API 2.0 URL), `MAINT_NVD_PAGE_SIZE=2000`,
`MAINT_NVD_MAX_PAGES=150` (per-pass page budget, spent across all chunks —
a capped pass resumes next pass), `MAINT_NVD_CHUNK_DAYS=110` (max window
width; must stay under the API's hard 120-day limit),
`MAINT_NVD_SEED_DAYS=10950` (the first-run seed span, ~30 years),
`MAINT_NVD_RETRIES=2`, `MAINT_NVD_RETRY_WAIT_S=30`, `MAINT_NVD_PACE_MS=700`.

Behavior is covered by `tests/watcher.sh` **M34–M37 + M44–M46** (hermetic —
the stub server serves the fixtures, no live network): M34 (no key → layer
skipped with a logged note, pass green, currency still files, `--status`
says `NO KEY`), M35 (with a key → refresh writes the corpus and watermark,
the apiKey header rides the request, the range CVE files one security task in
the Todo lane with its fingerprint, and a re-scan comments on both open
tasks — no duplicates), M36 (refresh fails → fail-closed: no CVE findings,
watermark untouched, `status.json` records the error, the pass stays green),
M37 (the pure match core: version ranges, the family rule,
case-insensitivity, exact-version CVEs, a malformed corpus line never fatal),
M44 (no window over 120 days is ever built — pinned by the stub's request
log; a capped seed pass stays active and reports "seeding in progress"),
M45 (the seed resumes across passes at the parked window's page index — a
completed chunk is never re-requested — and the watermark appears only when
the seed completes), M46 (the incremental refresh chunks too and the
watermark advances per completed chunk; a mid-chunk budget park persists a
resumable cursor).

## LOCA-260 revision (2026-12-30): the context-aware AI-powered maintainer

The watcher is an **AI-powered maintainer that runs regularly**: every pass
reads each target's CONTENTS instead of trusting a stale label, resolves its
scan toolchains dynamically, and flags its own blind spots — including its
own missing pieces. What changed:

- **Ecosystem detection from contents** — `auto` targets (the legacy `none`
  spelling keeps working as its alias) are scanned for what they actually
  hold: Go modules (`go.mod`/`go.work`), Gradle (`build.gradle*` /
  `settings.gradle*`), npm (`package.json`), pip (`pyproject.toml`,
  `requirements*.txt`, `setup.py/cfg`, `Pipfile`), Rust (`Cargo.toml`). A
  target is inert ONLY when detection VERIFIES no markers exist — never
  assumed. `agenty` itself is no longer inert: its Go module is detected
  and scanned.
- **Go ecosystem** — currency via the module proxy (`MAINT_GO_PROXY_BASE`,
  overridable for mirrors/tests) against the go.mod's DIRECT requires
  (indirect requires are transitive noise — govulncheck covers their
  vulnerabilities); vulnerabilities via `govulncheck -json`, filed through
  the same add_finding security path as the npm audit findings.
- **Dynamic toolchain resolution** — a scan runs with the toolchain the
  project DECLARATES when there is one (`.nvmrc` / `engines.node` against
  the nvm tree), else the service PATH, else the highest nvm-installed copy,
  else the well-known install locations. Every resolution is logged with
  its winning step — the choice is auditable, never magic.
- **Tool-gap findings** — an ecosystem that is present but unscannable (npm
  off PATH, no Gradle wrapper, no Go toolchain) is a MISCONFIGURATION, never
  a silent "0 findings": the pass files a `toolgap` task (Todo lane) with
  remediation guidance, and re-files it every pass until the tool resolves.
- **Static security analysis (SAST)** — over EVERY target dir, ecosystem or
  not (a bash-only project is exactly the case the old watcher reported as
  "nothing to check"): committed secrets (AWS access keys, private key
  material, GitHub/Slack tokens), injection-prone patterns (`os.system`,
  `shell=True`, `eval` on an expansion), insecure config (world-writable
  permissions, debug flags enabled). Matched VALUES are redacted by
  construction — the scanner emits `rule|severity|file:line` and nothing
  else — and the report-and-schedule hard limit applies in full: the
  analysis reads project code, never writes it. `MAINT_SAST=off` disables
  it. (This bullet deliberately does not spell the world-writable mode
  literally: the SAST pass scans this documentation too, and a spelled-out
  match in any tracked file becomes a finding filed on every pass —
  LOCA-268.)
- **Coverage gaps stay honest** — Rust is detected and named in the
  report's "Coverage gaps" section until a scanner is wired; a framework
  capability gap is never filed as a project task.

The primitives live in `watchers/maintenance/ecosystems.sh` (deployed and
sourced beside the watcher — the LOCA-259 library pattern: a missing library
leaves the LOCA-260 faces inert, every entry point guarded).

## What it watches

Every repo listed in `~/.config/agenty/paca-projects.json` (the operator's
own set lives in their live config, not in this repo — e.g. `web-app`,
`cli-tool`). Each project's
**own board** carries its own maintenance tasks — a project's dependency
updates are implemented by that project's worker sessions, under that
project's conventions and gate suite. Per-project ecosystems are listed in
`watchers/maintenance/maintenance.conf` (repo → gradle / npm / pip / go /
auto), so adding a project or ecosystem is a one-line edit; an `auto` (or
legacy `none`) entry scans whatever the dir's CONTENTS declare (LOCA-260).
`agenty` carries a Go module — its entry detects and scans it; a repo with
no ecosystem markers anywhere is verified inert, and its code-level
security analysis (SAST) still runs.

**Coverage guard (LOCA-47, 2026-12-12):** the watcher secures a project only
when it appears in BOTH files above — the board map and `MAINT_TARGETS`.
Every pass and `--status` reports drift in either direction: a board-map
project with no target never scans, a target with no board map can never
file its findings. Inert (`none`) targets are exempt — they check nothing
and need no board. A project can therefore never silently fall out of the
maintenance loop; the warning names the file and the one-line fix. Since
LOCA-260 the exemption reads precisely: a target whose detection VERIFIES it
holds no ecosystem markers checks nothing and needs no board; an `auto`
target whose detection FINDS ecosystems files through the project's board
map like any declared target.

## When it runs

A dedicated systemd **user timer** (`agenty-maintenance.timer`), **hourly by
default** — every hour at :00 (LOCA-119, 2026-12-17: product work plugged in
between attempts can finish shortly, and the daily cadence delayed maintenance
findings by up to 24h; LOCA-81, 2026-12-15, had moved the default weekly →
daily, superseding the original weekly / Sunday 04:00 proposal) with `Nice=19`
/ low CPU weight so a long pass never competes with agent sessions or the GPU.
**The period stays configurable:** `MAINT_ON_CALENDAR` in
`~/.config/agenty/maintenance.conf` (a systemd OnCalendar expression) is
rendered into the installed timer by install.sh — edit the live conf (seeded
once, never overwritten) and re-run `./install.sh`; a conf without the key
keeps the shipped hourly default. A timer keeps the lifecycles decoupled;
hooking the rotation daemon's idle branch instead would couple them and risk a
long scan blocking a spawn (the morning design's own objection — still valid).

**Idle gate at run time.** The operator's "no other product work" condition
is checked, not assumed from the clock: before scanning, the watcher reads
the rotation watcher's per-project state
(`~/.local/state/agenty/watch/*.json` — live sessions, spawn-pending)
and uses the same sustained-idle engine signal Monitor B relies on (K
consecutive zero samples of the engine's metrics) as a backstop. If the box
is busy at fire time, the pass retries every 30 minutes inside a bounded
window (proposal: 8 h) and then skips the cycle, logging it — the next
fire retries. Scans run per project sequentially with a ~15-minute
wall-clock budget each; partial results are always reported.

**The engine check is registry-aware (LOCA-85).** Which engine the gate
probes is resolved once per run with the same precedence the Go watcher
applies: the `AGENTY_VLLM_URL` env override wins before the registry is
even read (vLLM-shaped, no id), then the selected endpoint of
`~/.config/agenty/endpoints.json`, then the built-in default. The gate reads
the selected flavor's metrics path from the endpoint profile — never a
hardcoded vLLM-shaped `/metrics` read. A flavor whose profile declares **no**
metrics surface (openai, anthropic) is an **honest skip**: the watcher logs
one line naming the endpoint and the reason, the sustained-idle threshold
(the same signal that can never accumulate for such a flavor) does not close
the gate, and the gate rests on the spawn-pending state instead. An
*unreachable* engine still reads as BUSY (fail-safe) — a structural absence
of metrics is not an outage.

## What it checks (read-only)

Per project, per enabled ecosystem:

- **Gradle** — an outdated-dependency report via the
  `com.github.ben-manes.versions` plugin, applied through a
  **watcher-owned init script** (`--init-script`), so no project's build
  file is ever touched; output parsed into current → latest per coordinate.
  The same init script also dumps the build's **actual resolved versions**
  (`build/maint-resolved.json`, LOCA-143), and every currency finding is
  cross-checked against it before filing — a BOM-managed dependency whose
  real resolution already meets the target files nothing (see the LOCA-143
  section above). (Init-script plugin injection is a known Gradle pattern;
  LOCA-4 verifies it against each project's Gradle version.)
- **npm** — `npm outdated` (built-in) for the major/minor/patch buckets and
  `npm audit --json` (built-in) for advisories with severity + fix path.
- **pip** (where present) — `pip list --outdated`; `pip-audit` optional
  (not installed today; its install needs operator approval — deferred to
  v0.1 together with an install-free OSV.dev API cross-check for gradle
  coordinates).
- **Go** (LOCA-260) — module-proxy version lists (`@v/list`) against the
  go.mod's direct requires, resolved to the highest stable within the
  current major line (the LOCA-145 compatible-line rule, shared with every
  other ecosystem); `govulncheck -json ./...` for vulnerabilities, one task
  per advisory id. The currency half is pure file + proxy reads — it runs
  even when the go toolchain is absent (the toolgap finding says so).
  **LOCA-269:** the vulnerability parser reads govulncheck v1.11.0's JSON
  protocol v1.0.0 STREAM — `config`/`SBOM`/`progress`/`osv` events plus one
  `finding` event per hit (`osv` + `fixed_version` + a `trace` of module/
  package frames) — deduped by advisory id with the trace packages
  aggregated into one finding; a stream with no recognized protocol events
  (or no output at all) files the toolgap gap instead of passing silently,
  and a recognized stream with zero `finding` events is honestly clean.
- **Code-level security analysis (SAST, LOCA-260)** — every target dir,
  ecosystem or not: the rule table in `ecosystems.sh` (committed secrets,
  injection-prone patterns, insecure config), one task per rule with the
  first hits named and the rest counted; matched values redacted by
  construction. Report-and-schedule only — the hard limit applies in full.
- **Tool gaps (LOCA-260)** — when a declared ecosystem's scan tool cannot
  resolve, the gap itself is the finding: a `toolgap` task with remediation
  guidance (Todo lane), re-filed every pass until the tool resolves.
  "Scan unavailable" never reads as a silent zero.
- **LTS currency (LOCA-37)** — pure file reads, no toolchain needed: Node
  (`.nvmrc`, or `package.json` `engines.node`) and the JVM (root
  `build.gradle(.kts)` `sourceCompatibility` / `targetCompatibility` /
  `JavaVersion` / `languageVersion` declarations) below the configured LTS
  floors file `lts` findings. Unparseable or missing declarations file
  nothing (conservative).

v0 needs **no new tooling installs**: everything above is either built into
the ecosystems or injected externally. Since LOCA-260 the Go scanner
(`govulncheck`) is an optional external tool — when it is absent the pass
does not fail and does not stay silent: it files the toolgap finding above
and keeps running the currency half, which needs no toolchain.

## What it does with findings — Paca tasks in a maintenance sprint

**One long-running "Maintenance" sprint per project board** — created once
at enablement, never completed, never mixed with product sprints. (The
Paca MCP exposes no sprint-creation tool; LOCA-4 must verify whether the
REST API can create one. If not, the operator creates it once per project
as a two-minute enablement step — the watcher only creates and activates
tasks inside it.)

**One finding = one task**, carrying: component, current → target version,
advisory IDs + severity for vulnerability patches, a **breaking-change
flag** (semver-major or plugin/API break), a suggested upgrade path, and
acceptance criteria = that project's own gate suite green.

**Scheduling — why maintenance only runs when product work is quiet:**
tasks are created in the maintenance sprint's **Backlog** (prepared, not
activated) — LOCA-37: this applies to **nice-to-have** findings only;
critical findings are created directly in Todo (see "LOCA-37 revision"
above). The watcher activates them (Backlog → Todo of the maintenance
sprint) **only when that project's product lanes are empty** — no In
Progress/Todo in any active product sprint — i.e. only in an idle window.
Worker pull rules then order the work correctly on their own: a
newest-sprint-first scan reaches the (older) maintenance sprint only after
newer product sprints are exhausted, and the "current active sprint" prompt
variant sees it only once product sprints are completed. If product work
resumes before a maintenance task is picked up, the task stays in Backlog
until the next idle window. The activation gate is the guarantee; sprint
ordering is the second line of defense.

**Dedupe** by fingerprint (project + ecosystem + component +
advisory/target): a repeat finding comments on the existing open task
instead of creating a duplicate, and the matched task id is logged on every
hit for auditability. **Fail closed (LOCA-141):** when the read of the
sprint's existing tasks fails, the watcher skips creation for that project
this pass and logs it — it never substitutes an empty set, which is what
filed the 2026-12-18 duplicates. This is the same "unknown ≠ empty" rule the
activation gate already honors, applied to the dedupe read.

**One pass at a time (LOCA-141):** a `flock` on
`~/.local/state/agenty/maintenance/.pass.lock` serializes every scanning
pass — the hourly timer run and any manual `--once`/`--dry-run` wait for a
pass already in flight instead of running beside it. Two overlapping passes
used to dedupe against the same stale existing set and create duplicates (the
2026-12-18 10:00 timer + manual pile-up); the lock removes that race. It is
acquired after the idle gate (the retry-window sleeps never hold it) and held
through the scan and board writes to process exit.

**Severity → notice:** critical security patches → spark-mail (fixed
single recipient, per the global rule); everything else → task only. Plus
a local audit mirror at
`~/.local/state/agenty/maintenance/last-report.md` (human-readable;
not the source of truth).

## Implementation of updates — normal worker flow, never watcher auto-repair

The watcher itself stays strictly **report-and-schedule**: it never edits
code or build files, never commits, never runs an upgrade, never restarts a
service, never spawns or kills sessions, and never touches tasks or
statuses outside its own maintenance sprint. Updates are implemented by
ordinary worker sessions that pull maintenance tasks, through each project's
normal per-task flow (per-task branch → implement → full gate suite →
merge → deploy).

**Major breaking changes** get a mandatory **planning step before
implementation**: the task carries the `breaking` flag and elevated
importance, and a worker must record impact analysis + a migration plan in
the task before starting code. **The autonomy boundary (LOCA-144)** decides
what a worker lands without an operator gate: a change is **auto class**
when it is fully exercised by the project's gate suite, verified locally
before the production merge, revertible with git alone and carries no
license change — implemented, verified, merged and reported asynchronously
(task comment + spark-mail). Everything else is **ask and block** (park in
Blocked with a specific question): framework-level majors — framework-level
means the application framework and build stack (Spring Boot, the Gradle
plugin, Hibernate ORM, the JDK/Node LTS line; majors of ordinary libraries
are not framework-level) — production-incompatibility risk (data/schema
impact, license change, irreversible production state), pre-release-only
targets, credentials or external input. Framework-level decisions
concentrate into **one stack-migration plan per stack** — one operator
approval per migration, not one per starter. **Where the rule lives:** a
"Dependency maintenance" subsection of `templates/CLAUDE.skeleton.md` (the
shared ruleset on `main` since LOCA-7), inherited by every project's
CLAUDE.md, and embedded in the maintenance task template the watcher posts
with every filed task. Minor/patch updates proceed through the normal flow
with no planning step.

**Self-containment (LOCA-119, operator task 2026-12-17):** every maintenance
task is self-contained — product work keeps priority, but once a maintenance
task is picked up it must be completed so the project is
**deployable to production at any time**, never left broken mid-change. The
rule travels with every task the watcher files (its description template
carries it) and lives in the shared skeleton prompt; a session that cannot
finish cleanly restores the project to its last good state, or parks the task
Blocked with the state documented.

## Relationship to the rotation watcher's rules

The task-rotation watcher's cardinal rule is "the watcher never does board
work itself." The deviation here is deliberate and bounded: the maintenance
watcher creates and activates tasks **only inside its own maintenance
sprint**, via the same Paca REST auth the rotation watcher already uses
(the `paca_api()` pattern — X-API-Key from `mcp-keep.json`), and it never
changes the status of a task it did not create. Implementation work is the
rotation watcher's ordinary PULL spawn — the maintenance watcher adds no
new session logic.

## Enablement checklist (for LOCA-4)

1. Verify per-project ecosystem detection; write the `maintenance.conf`
   entries.
2. Create the Maintenance sprint per board (watcher-created if the REST API
   allows, else a one-time operator step).
3. Install missing tooling **only with operator approval** — v0 needs none
   (§What it checks).
4. Land the "Dependency maintenance" rules subsection in the shared
   skeleton and the sibling CLAUDE.mds.
5. Ship the timer unit, the idle gate and the report mirror; dry-run the
   first pass before any real task creation.

## Open proposals (not answered by the redirect)

- Timer day/time: **Sunday 04:00** proposed (weekly, per the operator's
  example) — **resolved by LOCA-81 (2026-12-15): daily 04:00 default;
  LOCA-119 (2026-12-17): hourly default**, period configurable via
  `MAINT_ON_CALENDAR`.
- Idle retry window: **8 h / 30-min polls**, then skip the cycle.
- Importance mapping: maintenance tasks default **40**; `breaking` tasks
  **70** + the planning rule. (Ordering within a lane only — maintenance
  can never preempt a newer product sprint.)
- Spark-mail for **critical security patches only** — enough?