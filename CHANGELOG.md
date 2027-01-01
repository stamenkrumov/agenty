# Changelog

All notable changes to the agenty framework.

The version lives in `VERSION` (single source of truth); the deploy step at
the end of every task makes the machine run exactly this version (see
the project's instruction file → Deploy). Increment rules follow the sibling
projects: `patch` for fixes/small work, `minor` for a meaningful feature,
`major` only when a task explicitly states it.

## 1.23.4 — 2027-01-02

- **fix: task selection walks ACTIVE sprints first — a newer planned sprint
  can no longer shadow product work (LOCA-284).** In the linux-phone project a
  camera task the operator moved to Todo waited ~70 minutes while two sessions
  adopted maintenance tasks instead: the standing maintenance sprint (status
  `planned`, created 2026-12-31) was NEWER than the project's active product
  sprint (2026-12-19), and the worker rule "walk ALL non-completed sprints
  newest-first" let it outrank the active sprint. The task-pick rule in every
  prompt source — both worker skills and their composed prompt twins, the
  project skeletons, this repo's instruction file, and both builtin fallback
  prompts — now walks active sprints first (newest-first within that class),
  and only then the remaining non-completed sprints newest-first, so product
  work always wins while the planned-sprint fallback keeps maintenance workable when no
  product work exists. The daemon is unchanged (it only detects
  that work exists; the session picks the task), and the new order is guarded
  per source exactly like the priority rule (LOCA-63), with the byte-parity
  contracts (builtin oracle, usage-text extraction, seed composition)
  re-verified.
## 1.23.3 — 2027-01-02

- **fix: record each bootstrap idle-gate deferral (LOCA-283).** The bootstrap
  scan's timer gate deferred a busy box in silence — no journal line, no state
  record — until the bounded retry window expired and the single honest skip
  printed, so an `agenty-bootstrap.service` sitting in "activating (start)" for
  hours left zero evidence in journal or state files and diagnosis meant
  reading the Go source. The gate now mirrors the audit scheduler's: an
  `onDefer` hook wired into `bootstrapTimerCore` emits one journal line per
  deferral (reason plus the next retry time) and writes a
  `bootstrap/scheduler.json` record of the last deferred or skipped pass. The
  window-exhausted skip keeps its honest line and exit code; the gating, retry
  window and pass lock are unchanged. The status table excludes
  `scheduler.json`, so the timer's own record never becomes a project row.
## 1.23.2 — 2027-01-01

- **fix: NVD matching is vendor-gated — family collisions no longer file (SCRE-888).** The
  maintenance watcher's advisory matcher matched an artifact's name FRAGMENT
  against NVD product families, so `org.apache.commons:commons-text` cited
  Fedora Commons / Drupal Commons CVEs, `nl.martijndwars:web-push` cited
  Engeman / Centreon "web" CVEs, and `com.typesafe.netty:netty-reactive-streams`
  cited netty CVEs — false positives that buried the real findings (the
  SCRE-784–803 triage). Product comparison now normalizes `-`≡`_` and exact
  matches fire vendor-agnostic; the family rule fires only when the Maven
  group's second segment agrees with the record's vendor (or no group was
  passed — the old shape). A disagreeing family is suppressed and logged as
  `~CVE-id vendor:product` for manual judgement, never filed. Covered by
  tests/watcher.sh M48, the regression guard against name-fragment matching.

## 1.23.1 — 2027-01-01

- **fix: stop automation stealing the human's tmux client (LOCA-282).** A
  human with two sessions open could have the screen they were typing in yanked
  away mid-prompt by a framework process in the other session. Two holes caused
  it. The attach gate only recognised watcher spawns (`LC_WORKER=1`), so an agent
  running inside a *human*-created session read `LC_WORKER=0` and was treated as
  interactive — and because tmux 3.4's `switch-client` falls back to the server's
  current client when the calling pane has none of its own, that call moved the
  human's client. The gate is now three-way: watcher spawn, anything inside an
  agenty-managed session (the new `AGENTY_SESSION=1` stamp every session the
  wrapper creates carries), or a pane in an agenty-named session (the `ag-`/`lc-`
  backstop for sessions predating the stamp). Separately, `--help` and `-h` were
  not flags — they fell through to the unknown-argument path and ended in the
  attach path, which is exactly what an agent inspecting the tool does; help is
  now first-class and exits before any session resolution, so it works on a
  refusing or unseeded machine too. Both runners carry the same logic; the
  decision table is pinned as a unit test and the tmux semantics end to end
  through real panes (H1 `--help` parity, H2 the gate blocking `switch-client`
  from an agenty-named pane while still attempting it from a human-named one).

## 1.23.0 — 2027-01-01

- **feat: bootstrap audit area, audit faces and dashboard baseline card
  (LOCA-280).** The surfaces half of the bootstrap autosetup (story
  LOCA-273, outcome 4; plan §4.4): the audit store grows a `bootstrap`
  area, and every face that already shows findings now carries them —
  `agenty audit` list/interactive/`--json`, the hint line under
  `agenty watch --status` and the web UI Audit screen (area chip, counts,
  badge). One finding per project per open gap, written by the filing pass
  and the one-shot, with the filed setup task id on the finding so the
  faces can offer "View task" without parsing prose. The dashboard grows
  the one new face (doop frame 64): a baseline card reading the bootstrap
  state store through the new read-only `/api/bootstrap/status` panel
  endpoint — per project analyzed / setup tasks open / baseline met /
  needs-a-decision, with an honest degradation line when the store is
  unreadable. `agenty bootstrap --status` reports what the one-shot
  recorded in the audit store.

## 1.22.0 — 2027-01-01

- **feat: quality-baseline skill — the written contract every session works
  under (LOCA-279).** The baseline half of the bootstrap autosetup (story
  LOCA-273, outcome 3; plan §4.5): a new catalog skill `quality-baseline`
  states the contract every session is held to — the project's pinned gate
  command, what the gate must cover, the ratchet rule (never loosen a
  threshold to make a red build green), the incident-derived-guard-test
  pattern, and "do not duplicate a filed bootstrap task — work it through
  the normal loop". It rides the worker and worker-resume workflows (after
  test-quality) and is the maintenance workflow's first attachment; the pull
  and continue prompts carry a mirrored QUALITY BASELINE paragraph; the AGENTS
  skeleton grows a Quality baseline section with per-stack placeholders (gate,
  coverage floors, lint, arch tests, e2e lane, hook wiring, deploy
  drift-guard); and the context digest grows an optional Bootstrap section
  rendered from the bootstrap state file LOCA-277 produces, so a session sees
  the project's quality state before adopting. Pinned in tests/smoke.sh
  (catalog-seed parity, digest CLI fixtures) and the Go seeds/digest tests.

## 1.21.0 — 2027-01-01

- **feat: bootstrap scan pass — gap filing, status face and timer
  (LOCA-278).** The filing half of the bootstrap autosetup (story LOCA-273,
  outcome 2; plan §4.2/§4.3): `agenty bootstrap scan` analyzes every project
  in the board map whose recorded analysis is stale (default: older than 30
  days) and files each missing prerequisite as ONE setup task in the
  maintenance sprint (ensure-if-missing, LOCA-37 canonical spelling with the
  legacy alias kept), in dependency order — every task carries its
  fingerprint line (BOOT-FP), the project/stack/detection evidence, the
  stack's baseline-profile policy text, a ratchet rule for threshold
  prerequisites and a verification command. Open tasks dedupe by fingerprint
  (silently suppressed — the scan runs daily and must not spam threads);
  closed tasks re-file when the gap re-emerges. Per-project degrade is the
  pass's discipline: one project's board failure or missing directory is
  recorded in its outcome and never aborts the pass, and a failed board read
  fails closed (unknown ≠ empty — nothing is filed). `agenty bootstrap
  --status` renders the decision table from the recorded state. The timer
  (`agenty-bootstrap.timer`, daily 05:00 — after the audit's 04:00) is
  idle-gated with the audit scheduler's bounded retry window and pass lock;
  its knobs live in ~/.config/agenty/bootstrap.conf (seeded once, cadence
  rendered into the unit). The findings-store seam stays with LOCA-280 (it
  owns the `bootstrap` area enum); until then the per-project state's
  AnalyzedAt is the last-pass record. Pinned end to end in tests/smoke.sh
  (hermetic fake board + sandboxed install round-trips).

## 1.20.0 — 2027-01-01

- **feat: bootstrap analysis core — stack detection, baseline profiles, gap
  checks (LOCA-277).** `agenty bootstrap <dir>` is the deterministic analysis
  half of the bootstrap autosetup (story LOCA-273, outcome 1; plan §4.1): it
  detects a project's stack from its manifests (gradle / npm / go / pip /
  shell-script / unknown, fixed precedence), runs the stack's baseline
  prerequisite checklist — gate wired, unit tests, coverage floor, lint,
  architecture tests, pre-commit hook, e2e lane, dependency scanning,
  artifact guards, version single-sourcing — and answers each prerequisite
  present / absent / present-but-not-enforced, so the filed task can say
  "wire it into the gate" instead of "install it". The verdict is honest: a
  project that cannot state a gate (the shell-script shape) gets the
  gate-less verdict, never an invented one. The six policy profiles
  (`templates/baselines/<stack>.md`) deploy beside the adapters, so the
  wording the filing pass (LOCA-278) carries into setup tasks is editable
  without a rebuild. Analysis state lands in
  `~/.local/state/agenty/bootstrap/<slug>.json`, idempotent across re-runs.
  Pinned end to end in `tests/smoke.sh`.

## 1.19.1 — 2026-12-31

- **test + docs: sink-level assertions for the stylized mail, and the docs
  describe what ships (LOCA-275).** `tests/notify.sh` now proves the wire is
  the stylized mail: a shape checker verifies one sink DATA record per send —
  `multipart/alternative` on the fixed boundary, both MIME parts in order,
  the plain body's content and the severity-coloured HTML markup — on an
  event send and on the settings screen's test send, with a pre-stylization
  fixture proving the check is not vacuous (the wiring itself landed with
  1.19.0 / LOCA-274). The notification sections of `docs/DESIGN.md`,
  `docs/WEB-UI.md` and `README.md` describe the shipped multipart mail, and
  `docs/PLAN-stylized-email.md`'s status line reflects the landed outcomes.

## 1.19.0 — 2026-12-31

- **feat: stylized email — the notification mail becomes a designed
  multipart message (LOCA-274).** The email channel's message is now
  `multipart/alternative` with one fixed boundary: the text/plain part stays
  byte-identical to the pre-stylization body (the fallback old clients and
  screen readers get), and a new text/html part carries the designed
  email-safe template — one 600 px table, the dark brand band with the
  amber-"y" wordmark and a severity pill, the 3 px severity rule beneath it,
  the white card with the event's kind/title/detail and meta grid, and the
  footer stream pointers (plan `docs/PLAN-stylized-email.md`; design doop
  canvas `MgQy45lKWS`, page "Stylized email", frames 60–62). The renderer is
  pure: every field HTML-escaped, the severity colour picked per kind (info
  stone `#a09a8b`, warn amber `#e8a33d`, critical oxide red `#e0705f`); the
  "Send test mail" button renders through the same template. Subject lines,
  watch.log audit lines, `notify.conf` knobs, the filter list and the header
  CRLF refusal are unchanged. Sink-level assertions, docs and the end-to-end
  verification land through LOCA-275/276.

## 1.18.0 — 2026-12-31

- **story: project quality baseline — mandatory bootstrap autosetup
  (LOCA-273).** Every project agenty starts managing gets the framework's
  quality baseline as a guarantee, not a project's homework: the plan
  distills the tooling the mature sibling projects (vodorarno,
  value-screener, zasmeni) built by hand — one authoritative gate, a
  per-commit safety net, ratcheted coverage, architecture tests, lint in
  the gate, artifact guards, e2e lanes, dependency scanning — into a
  bootstrap autosetup capability: a deterministic per-project analysis
  (`agenty bootstrap`), mandatory setup tasks filed in the maintenance
  sprint's Todo lane, a mandatory `quality-baseline` skill attached to
  every worker workflow, and findings surfaced on the audit faces (CLI +
  web UI) and a dashboard baseline card. Plan `docs/PLAN-bootstrap-
  autosetup.md`; design doop canvas `MgQy45lKWS`, page "Bootstrap
  autosetup (LOCA-273)"; implementation lands through outcome tasks
  LOCA-277..281 in the active sprint's Todo lane, verification task last.

## 1.17.9 — 2026-12-31

- docs: plan for stylized email notification mail (LOCA-272) — the story's
  plan and its doop design (canvas MgQy45lKWS, page "Stylized email"): the
  email channel's mail becomes a designed multipart HTML+CSS message with the
  plain part preserved; implementation lands through the story's outcome
  tasks.

## 1.17.8 — 2026-12-31

- **fix: the watcher suite's M39 toolgap scenario is hermetic again — CI
  stops failing on runners that ship npm (LOCA-271).** M39 ran the
  maintenance pass with `PATH=/usr/bin:/bin` and expected three toolgap
  findings (npm, go, gradlew), assuming none of those tools exist on the
  base system. GitHub's ubuntu runners ship npm, so the npm ecosystem
  resolved and scanned instead of filing its toolgap — the check failed
  CI-only (expected 3, got 2) while passing on machines without a system
  npm. The scenario now computes the expected toolgap set by probing the
  watcher's own resolver (`tool_resolve` from `ecosystems.sh`, under the
  exact scenario environment) instead of guessing the host, and runs a
  second sub-scenario with a planted resolvable npm so both behavioral
  branches — unresolvable files a gap, resolvable does not — are exercised
  on every machine.

## 1.17.7 — 2026-12-31

- **fix: Go vulnerability findings are no longer silently dropped — the
  maintenance watcher now parses govulncheck v1.11.0's JSON stream (LOCA-269).**
  govulncheck v1.11.0 (golang.org/x/vuln, JSON protocol v1.0.0) replaced the
  `.vulnerabilities[]` / `.findings[]` keys the parser read with a stream of
  `config` / `SBOM` / `progress` / `osv` / `finding` events, so the extraction
  loop iterated zero times and every Go-ecosystem pass reported a false clean
  (measured: the agenty go module's 87 known-vulnerability events produced 0
  findings). The parser now walks the stream, files each `finding` event
  (osv id + fixed_version + package aggregated from the trace), dedupes by osv,
  and logs a toolgap when a stream holds no recognized events — scan
  unavailable is never clean. The watcher suite gains a captured-v1.11.0
  fixture (M38) and a no-recognized-events gap scenario (m47).

## 1.17.6 — 2026-12-31

- **fix: the repo no longer trips its own SAST scanner — the chmod-777
  member of the family is retired and a self-SAST guard now stops the
  family at commit time (LOCA-268).** The maintenance watcher's SAST pass
  flagged this repo on every run: the M40 fixture in `tests/watcher.sh`
  planted a literal world-writable `chmod` (the very shape the scanner
  tests), and the maintenance README spelled the mode out in its rule
  description. The fixture now assembles the literal from quoted
  fragments — byte-identical in the sandbox project, so M40 still tests
  real scanner behavior — and the README describes the rule without
  spelling its match. The suite also gains a self-SAST guard: the shipped
  `sast_scan` (the same code path the deployed watcher runs) runs over
  the repo's tracked files at gate time and requires zero hits. With this
  the self-referential false-positive family is closed end to end —
  LOCA-265 (AWS key), LOCA-266 (shell injection), LOCA-267 (eval), and
  now LOCA-268 (chmod-777) — and any future member fails the gate before
  it can be filed on the board.

## 1.17.5 — 2026-12-31

- **fix: the smoke suite no longer evals the watcher oracle to extract its
  builtin prompts (LOCA-267).** Six scenarios each repeated an
  eval-on-an-expansion idiom to pull the decoded text of watch.sh's two
  `BUILTIN_*_PROMPT` variables out of the bash oracle; the maintenance
  watcher's SAST pass flags that shape on sight — the third of the
  self-referential false-positive family LOCA-265 and LOCA-266 retired
  (those two named this one as LOCA-267). A single helper now feeds the
  same assignment lines to a subshell's stdin as script text, so bash's
  own parser does the ANSI-C decoding: the extracted bytes are
  byte-identical (verified by differential against the old idiom), the
  bash==Go parity checks still guard them, and the tracked tree is clean
  for the rule again.

## 1.17.4 — 2026-12-31

- **fix: the M40 SAST fixture no longer trips the shell-injection scanner
  it tests (LOCA-266).** The fixture's planted injection-shaped Python was
  written as a single literal inside `tests/watcher.sh`, so the fixture's
  own line matched the maintenance scanner's shell-injection pattern — the
  watcher flagged the test file on every pass, the same self-referential
  false positive LOCA-265 retired for the AWS key. The fixture now
  assembles the planted Python at runtime from adjacent quoted fragments,
  so the sandbox project still receives a byte-identical `run.py` and every
  M40 assertion (the scanner fires on the planted file) tests the same
  behavior. The tracked tree is clean for the rule again; the sibling
  false positives (eval-injection, chmod-777) are tracked separately as
  LOCA-267 and LOCA-268.

## 1.17.3 — 2026-12-31

- **fix: the M40 SAST fixture no longer trips the scanner it tests
  (LOCA-265).** The AWS example access key planted in the watcher's SAST
  test fixture was written as a single literal, so the fixture's own line
  matched the maintenance scanner's AWS access-key pattern — the watcher
  flagged `tests/watcher.sh` on every pass, a self-referential false
  positive that dedupe could not retire because closed tasks are treated
  as history. The fixture now assembles the example key at runtime from two
  quoted pieces, so the sandbox project still receives a byte-identical key
  and every M40 assertion (the scanner fires on it; the value is redacted
  from the filed task text) tests the same behavior. No literal key remains
  in any tracked file.

## 1.17.2 — 2026-12-31

- **fix: Monitor C recovers sessions idle behind persistent completion
  lines, and every skip is logged (LOCA-263).** On 2026-12-30 a worker
  session died mid-turn and sat interrupted for 2 h 23 m: Claude Code's
  turn-completion summary ("✻ Cooked for 1m 31s · done 12:11 AM")
  persists in the pane history, and the idle probe read that line as
  live activity, so the session never looked idle and the
  interrupted-session monitor skipped it — without a trace — on every
  pass. The idle probe now drops adapter-declared completion lines from
  the live-marker scan before matching (new optional `idle-done-line`
  meta key; claude-code: `"· done "`), and every in-scope Monitor C
  skip logs its reason to watch.log (`INTERRUPTED-check skip <sess>:
  <reason>`) — once per reason change (state key `int_skip`, survives
  restarts) and cleared on recovery. Both runners carry the fix; new
  parity fixtures cover the completion-line recovery, the
  live-line no-false-positive case, and the 2026-12-30 scenario (an
  idle session recovered across a watcher restart).

## 1.17.1 — 2026-12-31

- **fix: the NVD layer seeds the full history in resumable ≤120-day chunks
  (LOCA-262).** The NVD REST API 2.0 rejects `lastMod` windows over 120 days
  with a bare HTTP 404 (measured 2026-12-30), so the single-window refresh
  could never succeed on a real machine: the corpus stayed empty, and the
  10-page cap would have pinned it to the oldest ~20k CVEs even within a
  valid window — a coverage-hollow corpus that silently reports "clean" for
  modern dependencies. The refresh is now chunked: every window is ≤
  `MAINT_NVD_CHUNK_DAYS` (110) days, the first run seeds the full history
  (`MAINT_NVD_SEED_DAYS`, default ~30 years) NEWEST-FIRST so the corpus is
  useful for modern dependencies immediately, and a page-budget-capped pass
  persists the in-progress window's page index (`seed.json` / `cursor.json`)
  and resumes there next pass — completed slices are never re-fetched, so
  coverage grows across passes instead of repeating the same slice. The
  incremental watermark advances per completed chunk. `status.json` gains
  additive `seeding` / `seed_done` fields (the MCP corpus-status reader is
  lenient by contract). Tests M44–M46 pin the 120-day window ceiling, the
  cross-pass resume and the per-chunk watermark; M34–M37 stay green.

## 1.17.0 — 2026-12-30

- **feat: the maintenance watcher becomes a context-aware AI-powered
  maintainer (LOCA-260).** A pass no longer trusts a fixed manifest list:
  for every target it reads the directory's contents and scans each
  ecosystem it finds — Go modules, Gradle, npm, pip, and Rust (named as an
  honest coverage gap until a scanner is wired). "none" targets became the
  detect face (alias "auto"); a target is inert only when detection
  verifies it holds no ecosystem markers, so the agenty Go module itself is
  no longer invisible to maintenance. A new sourced library
  (`watchers/maintenance/ecosystems.sh`, deployed beside the watcher)
  carries detection, toolchain resolution, the Go proxy client and the
  SAST rule table; a library-absent install logs an install gap instead of
  inventing coverage.
- **feat: blind spots flag themselves — toolgap findings (LOCA-260).** When
  a declared ecosystem's scan tool cannot resolve (npm off PATH, no Gradle
  wrapper, no Go toolchain), the pass files a "toolgap" task with
  remediation guidance instead of a silent zero. Toolchains resolve
  dynamically: the project's declared version first (`.nvmrc` /
  `package.json engines.node` through nvm), then PATH, then the highest
  nvm-installed copy, then well-known candidate directories — the log
  always names the resolved toolchain.
- **feat: Go scanning and code-level security analysis (LOCA-260).** Go
  currency reads the module proxy's version list (direct requires only —
  transitive noise never files) and resolves through the existing LOCA-145
  compatible-line rules, now v-prefix-aware; govulncheck output joins the
  security lane under the existing fingerprint/dedupe rules. A SAST pass
  over every target dir flags committed secrets, injection-prone patterns
  and insecure config — report-and-schedule only: matched values are
  redacted by construction and project code is never edited
  (`MAINT_SAST=off` disables). Hermetic coverage: watcher scenarios
  M38–M43; README and the conf template updated in the same branch.

## 1.16.0 — 2026-12-30

- **feat: integrate the NVD vulnerability API as core framework functionality
  (LOCA-259).** The maintenance watcher and the MCP server now share one CVE
  layer: `watchers/maintenance/nvd.sh` is a sourced library (never executed
  on its own) that maintains a local CVE corpus against the NVD API and
  checks Gradle coordinates against it, and the dependency-maintenance pass
  calls it every cycle. Without an API key the layer skips honestly — the
  pass stays green and no CVE finding is ever invented. Key resolution is
  one contract everywhere: `NVD_API_KEY` from the environment wins, else
  `AGENTY_NVD_KEY_FILE` or `~/.config/agenty/nvd.env` (the last
  `NVD_API_KEY=` line wins). Three tools join the MCP catalog —
  `nvd_cve_lookup`, `nvd_corpus_status`, `nvd_dependency_check` — sixteen
  total, with docs/MCP-SERVER.md updated and drift-checked alongside.
  Hermetic coverage: watcher scenarios M34–M37 (corpus, check and skip
  paths) and Go tests for the tools.
- **feat: the installer optionally asks for the NVD API key (LOCA-259,
  operator revision).** On an interactive terminal `install.sh` offers to
  store the key — input hidden, the read time-bounded so an unattended
  terminal never hangs the install, Enter skips, and a non-interactive
  install skips silently. A provided key is seeded once into
  `~/.config/agenty/nvd.env` (mode 600, never overwritten, never printed or
  logged). The smoke suite pins all five scenarios end-to-end through a
  real pty: silent non-interactive, key stored mode 600 and never echoed,
  Enter-skip carrying the remediation note, seeded-once left untouched, and
  dry-run storing nothing.
- **feat: `agenty audit` reports a missing NVD API key (LOCA-259, operator
  revision).** Every listing run refreshes one deterministic
  misconfiguration check — no model, no scan pass: a machine with no key
  carries a standing `nvd-key-missing` finding (area `config`, severity
  `warning`) whose remediation names both halves — request one at
  https://nvd.nist.gov/developers/request-an-api-key, store it
  machine-wide in `~/.config/agenty/nvd.env` (mode 600). The record is
  standing: a dismissal is respected, an "applied" record that is still
  broken re-files, and a configured key files nothing (not even the store).
  Go unit tests pin every state and tests/audit.sh pins the CLI face
  (filed, standing, dismissed).

## 1.15.0 — 2026-12-30

- **feat: stylize the audit output — pending-only interactive view with
  action keys (LOCA-258).** `agenty audit` on a terminal is now the styled
  triage face instead of a flat dump: the PENDING findings only (status new
  | seen), worst severity first, newest first within a group, numbered,
  detail and fix text wrapped to the terminal (COLUMNS, else 100) so nothing
  overflows, and colored through the cliui palette (error red, warning
  amber, info dim — colour self-gates, a pipe stays plain). Keys: a number
  (or `f`, or Enter) opens that issue for review, Enter applies its stored
  patch through the same deterministic `git apply --check` gate
  `audit apply` runs; `h` opens the HISTORY (applied | dismissed, one
  compact line each — history no longer pollutes the pending view); `q` or
  Esc navigates back and quits. Piped, there are no keys to press, so the
  piped face keeps the full list — pending and history, resolved ones badged
  `status: applied`. The apply path is one core (`auditApplyCore`) both
  faces call; renderers and the state machine are stream-free, so the whole
  view is covered without a pty — including an interactive apply driving a
  real patch into a throwaway git repo.

## 1.14.0 — 2026-12-30

- **feat: detect non-working MCP servers at spawn and flag them
  (LOCA-257).** A session spawned from a seeded agent config now gets a
  bounded health check over its effective MCP config before it starts. A
  declared server that cannot work — a stdio entry whose command is missing
  or whose process never completes the `initialize` handshake, an `http`
  entry whose endpoint does not answer, an entry with neither command nor
  url — is flagged with the server name, the reason and where to fix it, and
  the session still starts: notify, never a spawn failure. The same pass
  reports the registrations `--strict-mcp-config` hides from the session (the
  agent's registration file and the project's `.mcp.json`), so the two
  registration worlds stop being invisible to each other. Every unhealthy
  server is filed into the audit findings store (area `mcp`, one open finding
  per server) and `agenty watch --status` carries a one-line summary of the
  open ones. `AGENTY_MCP_HEALTH=off` is the kill switch and
  `AGENTY_MCP_HEALTH_TIMEOUT` bounds each server's budget (default 5s). The
  pass rides only the config-driven launch path, so the frozen parity
  fixtures are untouched; hermetic tests cover detection without network.

## 1.13.0 — 2026-12-30

- **feat: websearch (SearXNG-backed) joins the mandatory MCP core set
  (LOCA-256).** Every agenty-managed session now carries a `websearch`
  server out of the box — no operator setup. The framework ships the
  stdio server (`mcp-servers/searxng/server.py`: `websearch` + `fetch_url`
  over the host's SearXNG metasearch, stdlib-only Python 3); `install.sh`
  seeds it into the deployed share tree, seed-only-when-missing so a
  customized copy is never overwritten. The wrapper resolves the script
  exe-relative (share tree first, `$AGENTY_SEARXNG_MCP` overrides) and,
  while it exists, injects the core-set entry into every session's
  effective config through LOCA-255's mechanism — a missing script keeps
  the member out entirely, never a broken entry and never a rewrite loop.
  When the backend is unreachable the tools return a readable error naming
  SearXNG and the configured URL (or the fetch target) — the session
  continues, never a spawn failure. `SEARXNG_URL` overrides the backend;
  an operator-registered `websearch` entry always wins. The guide gains a
  websearch section; hermetic tests cover registration, gating and honest
  degradation.

## 1.12.0 — 2026-12-30

- **feat: every agenty-managed session carries the mandatory MCP core set
  (LOCA-255).** The framework's own server (`agenty`), the board (`paca`)
  and the design tool (`doop`) are now guaranteed in every session's
  effective MCP config, whatever the launch kind. The spawn-time injection
  (LOCA-194, worker-only) rides every launch with the MCP gate open —
  `LC_WORKER` no longer gates it — and a lean-file rewrite never drops a
  core entry the previous lean file held. `AGENTY_MCP=off` stays the kill
  switch for all injection; an operator-registered entry of the same name
  always wins; the pinned set and the framework-owned definitions live in
  one place (`go/cmd/agenty/mcp_core.go`) so later servers join by adding a
  member. The registration template ships the `agenty` entry, and the docs,
  worker prompts and awareness skill now describe injection for every
  agenty-managed session.

## 1.11.2 — 2026-12-30

- **fix: the audit collectors no longer report false problems on a healthy
  machine (LOCA-254).** The first production scan stored five findings, and
  every one was the engine's own alarm: the repo-git check never set its ok
  verdict on the success path, so a clean tree always read as a failure; the
  state-dir check looked for the watcher lock one directory below where both
  the daemon and the bash watcher actually write it, calling a running,
  logging watcher one that "never ran"; the config parser rejected the
  maintenance watcher's documented multi-line `MAINT_TARGETS` bash array (nine
  false failures on a healthy file); the parser's file list predated
  `audit.conf`, so the conf the audit scheduler itself reads went unchecked;
  and the prompt size floor flagged the two intentionally minimal
  frontmatter-only catalog templates as truncated. All five are fixed — the
  fixes ride the store's own self-verified patches, applied through
  `agenty audit apply`, and the five findings are recorded applied. The
  audit suite gains a healthy-box fixture that pins the whole set: a healthy
  box now comes back as a clean bill from every collector, while two negative
  controls prove the fixes did not blunt the checks — a malformed
  `audit.conf` is still caught, and a sub-floor prompt with body content is
  still SUSPECT, so the floor keeps its truncation-catching power.

## 1.11.1 — 2026-12-29

- **fix: the audit web UI no longer leaves the "loading…" placeholder up,
  and opening a finding replaces the list instead of stacking under it
  (LOCA-253).** The audit screen's three faces (list, detail, schedule) are
  rendered through one dispatch that only ever appends to `#view`, so the
  shell's "loading…" placeholder — which the navigation helper appends before
  any renderer runs — survived on every audit face, and opening a finding
  stacked the detail below the still-rendered list. The dispatch now clears
  `#view` first, the same way every other screen's renderer replaces the
  placeholder. The UI suite pins both the placeholder premise and the clear,
  so the check cannot go vacuous if either side changes.

## 1.11.0 — 2026-12-29

- **feat: the audit web UI screen and panel API — badge, findings list,
  apply flow, schedule (LOCA-251).** The fourth outcome of the
  self-monitoring story: the audit becomes visible where the operator lives
  — the browser. A new **Audit** screen on both UI faces, composed from the
  canvas's own component system (design reference: doop frames 57–59): the
  sidebar entry carries an unseen-findings badge that clears when findings
  are seen, the list groups findings newest-first by severity with severity
  chips and Apply/Dismiss on every fixable row, and the detail view shows
  the evidence, the stored patch and its two end states (applied /
  stale-at-click). Apply runs exactly the deterministic apply the CLI runs
  — `git apply --check` then apply, no model at click time — so a patch that
  fails the check shows the stale state and changes nothing. The schedule
  card reads and writes `audit.conf` through the panel's line-preserving
  writer, so comments and unknown keys survive the round trip. The panel
  API (`/api/audit/findings`, `/api/audit/scan`, `/api/audit/apply`,
  `/api/audit/dismiss`, `/api/config/audit`) sits behind the existing auth
  and json guards. UI and panel checks land in `tests/ui.sh` and
  `tests/panel.sh`; README, docs/WEB-UI.md and docs/DESIGN.md are updated
  in the same task.

## 1.10.0 — 2026-12-29

- **feat: the audit scheduler — timer pass, idle gate, retry window and
  pass lock (LOCA-250).** The third outcome of the self-monitoring story:
  the framework's own audit now runs on its own. `agenty-audit.timer` fires
  `agenty audit scan --timer` daily at 04:00 by default, behind the same
  busy-deferral idle gate the dependency-maintenance watcher uses — the
  sustained-idle signal, the spawn-backoff condition and a live engine
  probe, with the same fail-safe rule (unknown ≠ idle) and honest skips
  (a metrics-less flavor, a harness instance) — and the same bounded retry
  window (30-minute retries inside 8 hours, both tunable in
  `~/.config/agenty/audit.conf`, seeded once and never overwritten). A
  busy box that exhausts the window skips the cycle honestly (exit 0, the
  reason recorded) instead of hammering; the next fire retries. The pass
  lock (`audit/.pass.lock`, a kernel flock) serialises timer and manual
  passes — the manual pass REFUSES while one is held (a terminal never
  hangs), the timer folds contention into its retry loop, and the scan
  body is now one shared entry (`auditRunPass`) both faces wrap.
  `audit/scheduler.json` records the last pass (kind, outcome, when, why,
  scan id); `agenty audit --status` renders the scheduler read-only and
  subprocess-free — cadence and its source, the timer's state, a drift note
  when the installed unit and the live conf disagree, the idle-gate knobs
  and the last pass. install.sh seeds the conf, installs both units (Go
  mode only — the bash fallback has no audit engine) rendering the cadence
  from the live conf like the maintenance timer, and enables the timer
  only; uninstall.sh disables and removes them like the rest.

## 1.9.0 — 2026-12-29

- **feat: the audit scan engine — evidence collectors, the one-shot agent
  pass and patch re-verification (LOCA-249).** The second outcome of the
  self-monitoring story: `agenty audit scan` now runs a pass on demand —
  eight failure-isolated collectors (script syntax, flow schema, config
  parsing, the endpoint registry, prompt surfaces, secrets hygiene, the state
  directory, the repository's git state) gather evidence, then a one-shot run
  of the framework's own agent on the framework's own resolved endpoint turns
  it into findings. The launch path is the wrapper itself (`--in-session`,
  headless `-p`, `AGENTY_MCP=off`) — reused, not reinvented — with the agent
  working in a throwaway scratch copy of the apply root that the pass removes
  at the end. The brief (`templates/audit/scan-prompt.md`, deployed with the
  code) demands every patch as diff text self-verified with `git apply
  --check`; on arrival the harness re-verifies each one against the apply
  root and drops a patch that fails — the finding is kept without the patch
  action and the reason is logged in the finding and the scan record. One
  record per pass (`scans/<scan_id>.json`): when, how long, the resolved
  model and endpoint, the agent, the collector outcomes, the run's outcome,
  the counts and every drop with its reason. Exit 0 when the agent half ran
  and parsed (zero findings is a clean bill); 1 with the reason recorded when
  it could not. `tests/audit.sh` proves it hermetically end to end (stub
  engine + stub agent: good and bad patches, a broken collector, an empty
  array, unparseable output, nothing hardcoded, nothing touched outside the
  store); README and DESIGN.md §25 document the surface.

## 1.8.0 — 2026-12-29

- **feat: the audit findings store, `agenty audit` and the unseen-findings
  hint (LOCA-248).** The first outcome of the self-monitoring story: the
  framework now keeps what it notices about its own setup in a capped,
  rotated findings store (`~/.local/state/agenty/audit/` — `findings.jsonl`
  plus `patches/` and `scans/`), exposes it through `agenty audit` (list
  grouped by severity, `apply` that verifies the stored patch with
  `git apply --check` before anything is touched, `dismiss`, `--json` on any
  of them) and shows one dim line under other status-rendering commands —
  `N new audit findings — agenty audit` — only while findings are unseen.
  Malformed store lines are rejected at ingest with a logged reason, never
  silently dropped; the new `tests/audit.sh` behavior suite runs inside
  `tests/smoke.sh` (hermetic: throwaway HOME, fixture findings, a real patch
  in a temp dir). README and DESIGN.md §24 document the surface.

## 1.7.4 — 2026-12-29

- **docs: the self-monitoring story plan — the agenty audit (LOCA-247).** A
  plan for the daily self-audit the story asks for: an LLM scan of the
  framework's own setup (prompts, watchers, flows, endpoints, config) that
  records findings with a severity each into a structured JSON store, every
  fixable finding carrying a stored git-format patch that a deterministic
  button applies — `git apply --check` first, no model at apply time — shown
  in the CLI (`agenty audit`, plus a discreet hint line under other commands)
  and in a new web UI section with an unseen-findings badge. The scan runs on
  a daily systemd timer that defers while the box is busy. Design produced in
  doop (canvas "agenty — settings panel", page "Self-monitoring audit
  (LOCA-247)", frames 57–59) before any implementation task. Outcome tasks
  LOCA-248…251 and the final verification task LOCA-252 sit in the active
  sprint's Todo lane in dependency order.

## 1.7.3 — 2026-12-24

- **fix: the S50 drain scenario no longer turns red on a loaded gate run
  (LOCA-246).** The scenario's 30 s redelivery window only had to outlast
  pass 1's tail, because pass 1 stamps `last_attempt` before its ~15 s
  verify window runs. On a loaded run pass 1 exceeded 30 s total, pass 2
  legitimately fell outside the window and re-injected, and five honest
  assertions went red — an occasional false red on the authoritative gate
  that blocked unrelated Done gates and forced 30+ min gate re-runs. The
  window is now 120 s (the assertions stay strict: any re-injection inside
  the window is still a real regression), and the pre-pass-3 wait is
  elapsed-aware from the recorded `last_attempt`, so pass 3 fires just
  after expiry however long the earlier passes took. Verified red-first:
  the slow-pass-1 condition that turned the old scenario red is green
  under the new window (tolerance demonstrated for a 60+ s gap), and a
  bypassed backoff check still turns the scenario red.

## 1.7.2 — 2026-12-24

- **chore: the shipped prompt surfaces are clean for a public clone
  (LOCA-245).** The worker prompts (pull + continue), the skill and workflow
  templates and the Go-built-in prompt prose carried this repo's internal
  content into every clone and every spawned session: LOCA task refs in
  prose and machine-specific operator overrides (hardware specifics, the
  mutation-suspension ruling, sibling-project names). All of it is stripped
  or genericized. The mutation-suspension policy file leaves the tracked
  tree — it is operator-private machine state that lives only in
  `~/.config/agenty/`; `install.sh` no longer seeds or touches it, and the
  shipped prompts only consult that path (the discipline binds when the file
  exists, and is inert when it does not). The repo screenshot's hostname is
  masked. A new gate section pins the contract: no task refs and no
  unconditional mutation ruling may re-enter the shipped prompts.

## 1.7.1 — 2026-12-24

- **docs: the public face of the repo — README and guides rewritten for a
  stranger's first read (LOCA-244).** The task asked for the readme and the
  other public docs to be understandable to everyone; the rewrite drops the
  internal-development narration — task-number refs, dated verification-run
  history, this machine's own setup, design-doc back-references — and keeps
  every fact a new reader needs: what the framework does, how work flows,
  what to install, how to reach it safely. The guides (WEB-UI, ROADMAP,
  MCP-SERVER, TOOL-CATALOG, AGENT-PLUGINS, LLM-ENDPOINTS), the public
  instruction file, the adapters registry guide and the project skeleton lose
  their LOCA/doop-frame refs and operator-voice phrasing; ROADMAP is cut back
  to what comes next. The gate's pinned doc contracts (safety-callout
  markers, adapter-status citation, OS position, ROADMAP cadence) are kept —
  restored in public-friendly wording and self-verified against the suite's
  own patterns before the gate ran. Deliberately left internal: DESIGN.md,
  the PLAN-*/RESEARCH design docs and the frozen prompt templates (the last
  one filed as a follow-up, LOCA-245).

## 1.7.0 — 2026-12-24

- **feat: the config-files mechanism — Pi engine wiring becomes
  framework-injected (LOCA-236).** The file variant of the LOCA-227
  option-A ruling: one new optional meta.json block, `config-files`
  (`dir-var` + `dir` + `files` — declared together; half a block is a
  validation error), for agents whose config can only arrive as FILES under
  a config dir. At spawn the wrapper substitutes `{{MODEL}}`, `{{BASE_URL}}`
  and `{{API_KEY}}` into each declared template, writes the results under a
  framework-owned dir (rewritten with the same bytes on every spawn) and
  exports that dir under the declared var; a write failure warns and skips
  the export, and harness mode keeps endpoint wiring unset (LOCA-107). The
  user's own config files are never touched. The shipped Pi adapter declares
  it — a `models.json` provider entry plus `settings.json` defaults under
  `PI_CODING_AGENT_DIR` — so a framework-spawned pi session needs ZERO hand
  config (measured 2026-12-23: pi has no base-URL or model env var and no
  inline-config env; operator decision: the LOCA-227 thread, option a).
  The first e2e window proved the wiring (the dir var in the pane process's
  environ, the rendered files on disk, pi reading the framework dir as its
  own) and caught that pi REJECTS an empty apiKey in its provider config —
  pi now declares `api-key-default: "vllm"`, the same dummy fact opencode
  declares, so `{{API_KEY}}` always renders non-empty (the endpoint's key
  env overrides it whenever one is named). Docs in the same task: the README
  adapter table, `docs/AGENT-PLUGINS.md`,
  `agents/README.md` and the O2 addendum in
  `docs/PLAN-adapter-verification.md`.

## 1.6.0 — 2026-12-24

- **feat: the config-content env-roles pair — opencode engine wiring becomes
  framework-injected (LOCA-235).** Env construction grows one optional adapter
  pair: `config-content-var` + `config-content-template`. For an agent that
  takes its model ONLY from its config document — opencode 1.19.6 has no model
  env var at all (measured) — the framework substitutes `{{MODEL}}`,
  `{{BASE_URL}}` and `{{API_KEY}}` into the template meta.json declares and
  exports the rendered document under the declared var. The template is data,
  so env construction stays adapter-generic; an exported value still wins (the
  parity contract); harness mode keeps endpoint roles unset (LOCA-107); half a
  pair is a validation error, never a silent skip. The shipped opencode adapter
  now declares it — `OPENAI_BASE_URL` + `OPENAI_API_KEY` (default `vllm`) under
  the standard provider names, plus the O1-proven config rendered into
  `OPENCODE_CONFIG_CONTENT` — so a framework-spawned opencode session needs
  ZERO hand config (operator decision: the LOCA-227 thread, option A). Docs in
  the same task: the README adapter table, `docs/AGENT-PLUGINS.md`,
  `agents/README.md` and the LOCA-235 addendum in
  `docs/PLAN-adapter-verification.md`.

## 1.5.2 — 2026-12-24

- **Docs: DESIGN.md §23 — the safety model (LOCA-241, O3 of story
  LOCA-233).** The design document now carries the safety model the way
  §18 carries the event stream: the threat model (the LLM session on an
  unsandboxed host is the risk surface; the daemon and watchers are
  deterministic, gate-tested code), the boundary model (the git-tracked
  workspace is the autonomous zone; the framework's own machinery is
  pre-authorized; everything else is outside), the two protocols and
  their channels (ask-first: task comment + Blocked park → `task.blocked`
  → the operator's enabled channels; notify-after: resolution comment +
  lifecycle events), the sanctioned carve-outs, and why the control is
  prompt-level now with session sandboxing as the later enforcement
  layer. It cross-references the machinery it builds on — §18, blocked
  parking, the dependency-hygiene autonomy boundary — and a new smoke
  section pins the section and its ten content markers. Zero changes to
  any runtime code.

## 1.5.1 — 2026-12-24

- **Docs: README safety disclaimer — a visible VM/container recommendation
  (LOCA-240, O2 of story LOCA-233).** The README now carries the
  operator-requested safety posture right below the badge row, before
  "What you get": running agenty in a virtual machine or a container is
  recommended for maximum safety, and even without a sandbox the risk is
  minimal when a capable model is used together with the framework's
  safety layer — the `safe-operations` skill, which asks before and
  notifies after destructive operations outside the git-tracked workspace
  (the framework's own deploy and handoff machinery is pre-authorized).
  A new smoke section pins the callout — five content markers plus its
  placement above "What you get" — so removing or gutting it fails the
  gate. Zero changes to any runtime code.

## 1.5.0 — 2026-12-24

- **Feature: the safe-operations skill — the framework's safety layer for
  worker sessions (LOCA-239, O1 of story LOCA-233).** Every worker session
  now receives the `safe-operations` skill at spawn: the git-tracked
  workspace is the autonomous zone (in-zone work stays fully autonomous —
  no confirmation steps added), the framework's own documented machinery is
  pre-authorized, and anything outside the workspace follows two protocols:
  **ask first** (unattended — post the question as a task comment and park
  the task Blocked; interactive — ask directly and wait; never execute
  first and ask after; a board task that names the work authorizes
  in-scope changes to it) and **notify after** (sanctioned out-of-zone
  operations are recorded in the task's resolution comment — the board is
  the audit surface — and significant events ride the existing event stream
  to the operator's enabled notification channels). The named
  destructive-operations catalog covers deleting/overwriting user files,
  credentials and user config, services, `docker` prune/rm, package removal,
  force-push or history rewrite on shared branches, and mutations of
  external state. Attached to both worker workflows — the production spawn
  lineage; zero changes to the watcher's decision logic or the Done gate.
  The README disclaimer (LOCA-240) and DESIGN.md §23 (LOCA-241) complete
  the story.

## 1.4.10 — 2026-12-23

- **Fix: transcript tool chips speak pi (LOCA-238).** pi's tool calls —
  lowercase `bash`, `read`, `edit`, `write` carrying pi's own argument keys
  — fell through to the compact-JSON fallback, so a pi session's chips
  showed raw input JSON (`{"command":"echo hi"}`) instead of the one-line
  summary claude-code's tools get. The summary switch now knows pi's known
  tools: bash shows its command, read/edit/write show their path (keys
  confirmed against pi's real tool definitions in `~/.pi/agent/sessions/`).
  The JSON fallback still covers anything unknown, and claude-code's
  summaries are byte-identical.

## 1.4.9 — 2026-12-23

- **Fix: the autopark retry valve no longer resurrects a moved task
  (LOCA-237).** A task the churn guard parked could be completed (or moved
  by a human) while it sat parked; when the retry window elapsed the valve
  PATCHed it back to the Todo lane regardless — a Done task reappeared as
  workable. The valve now reads the task's current status before the
  un-park and returns it to Todo only when it is still in the Blocked lane;
  a task that moved on is left alone (its park record is cleared, the retry
  is moot), and a board-read failure keeps the park for the next pass — the
  valve never guesses. The check lands in the bash oracle and the Go binary
  alike, with byte-identical log lines; pinned hermetically in the watcher
  suite (S22b drives the completed-while-parked case through both
  implementations, S22 keeps the still-Blocked case pinned).

## 1.4.8 — 2026-12-23

- **Fix: deploy now refreshes a running background `agenty ui` (LOCA-234).** A
  detached UI session holds the old binary's inode, so after `install.sh`
  replaced the binary the live panel kept serving the previous version's code
  and routes until someone restarted the process by hand (observed live:
  `/api/workers`, shipped in 1.4.0, answered 404 across three deploys).
  `install.sh` now applies the same identity gate the binary itself uses (pid
  record + the `--__serve-bg` cmdline marker — a reused pid is never treated as
  a session): a live session is stopped and relaunched detached on the
  just-deployed binary, and an installed `agenty-ui.service` is restarted in
  the same step when it is running. With no session — including a stale record
  or a foreign pid — the step is a clean no-op: no error, no spawn, and it
  never writes the state dir. Pinned hermetically in `tests/smoke.sh`
  (sandboxed pid record + a fake marker process; the refresh, the no-op, the
  stale/foreign record and dry-run paths all covered). README and DESIGN.md
  state the behavior.

## 1.4.7 — 2026-12-23

- **Docs: the safety-layer story plan (LOCA-233).** `docs/PLAN-secure-dangerous-ops.md`
  defines the framework-level safety control the operator asked for before the
  open-source release: a boundary model (the git-tracked workspace is the
  autonomous zone; the framework's own machinery is pre-authorized; everything
  else on the machine is outside it), an ask-first protocol for destructive
  operations outside the zone (task comment + park Blocked — the native question
  channel, which already notifies the operator's enabled channels), a notify-after
  protocol (resolution comments + the existing event stream), and the single
  `safe-operations` skill that carries it to every worker spawn. No behavior
  changes in this release — the plan's outcome tasks (the skill + attachment +
  smoke pin, the README disclaimer, DESIGN.md §23, and the final verification)
  are filed in the Open-Source Release sprint's Todo lane.

## 1.4.6 — 2026-12-23

- **Docs: the adapter story's final verification (LOCA-212).** The README's
  Pi status no longer calls the two conversation-reading defects "open" —
  both are fixed and shipped (LOCA-230 in v1.4.4, LOCA-231 in v1.4.5) — and
  the plan document's O2 report carries a dated follow-up note to the same
  effect, superseding its "until LOCA-230 lands" method note. The story's
  final verification verdict is recorded on the task.

## 1.4.5 — 2026-12-23

- **Fix: the transcript reader reads pi sessions — turns, tool calls and
  tool results surface in the panel (LOCA-231).** The transcript reader's
  line whitelist accepted only claude-code's JSONL shape (top-level `type`
  user/assistant/system), so every pi conversation line — `type:"message"`
  with the role inside the message object — was dropped as junk and the
  transcript surfaces (`GET /api/ui/transcript/<project>`, the Sessions
  screen) showed an empty stream for a working pi session, even though the
  adapter declares a conversation channel. The reader now decodes pi's
  shape under the same whitelist discipline: `message.role` maps onto the
  event role (user / assistant / system, plus pi's `toolResult` — pi
  records every tool result as its own message line, unlike claude, which
  carries them as blocks inside user lines), the event id comes from the
  top-level `id` field, pi's `toolCall` blocks become the same tool_use
  event (key `arguments` instead of `input`), and `toolResult` lines
  become tool_result events (`toolCallId` link, `isError` verdict,
  `toolName` fallback when the tool call predates the cursor). Thinking
  blocks stay skipped as internal reasoning; pi's bookkeeping lines
  (`session`, `model_change`, `thinking_level_change`) and unknown roles
  remain dropped. claude-code's parsing is byte-identical (the existing
  transcript tests stay green); new reader-level and endpoint-level tests
  pin the pi shape end to end through the real route.

## 1.4.4 — 2026-12-23

- **Fix: the conversation verify channel is format-aware — pi turns
  confirm instead of being re-typed (LOCA-230).** The spawn verify
  channel (`convPromptFresh` and its custom-watcher twin) matched only
  claude-code's JSONL shape, so a pi session — which records a turn as
  `type:"message"` + `message.role` with array content — could never
  confirm a submission: every verify window expired "not confirmed" and
  the loop cleared and re-typed the prompt up to three times (one
  framework spawn produced two identical user messages and two model
  answers in the pi transcript). A shared format-aware matcher
  (`convUserEvidence` / `convEnvelope`, transcript.go) now accepts both
  shapes with per-shape content rules — claude's typed prompt stays a
  bare string (array content remains tool results, never evidence), pi's
  text items concatenate as written — so the steered-message path
  (which shares the matcher) confirms pi deliveries too. claude-code and
  opencode behavior is unchanged; regression tests pin the pi-format
  evidence on both verify channels (red on a claude-only matcher).

## 1.4.3 — 2026-12-23

- **Test: the reclaim scan's pin wiring gets an end-to-end pin (LOCA-229).**
  New watcher-suite scenario s66: a session whose marker pins one adapter
  while the global selection points at another, behind a deliberately
  failing liveness probe (the EXITED-misfire shape). The zombie reclaim
  must confirm liveness through the pane-tree `/proc` scan under the
  session's OWN pinned agent and withhold the kill — a revert to global
  selection at the call site now fails the suite. The call-site fix itself
  shipped with LOCA-224 (v1.0.10); this scenario keeps it from silently
  regressing. Teeth-verified red-on-break, green-on-fix. Test-only — no
  runtime behavior change; the full suite and both parity harnesses stay
  green.

## 1.4.2 — 2026-12-23

- **Documentation: DESIGN.md §4 describes the live watcher's judgment
  (LOCA-228).** The detection-primitives section still documented session
  liveness as the frozen bash oracle's hard-coded `claude` process match. It
  now describes the running Go binary: the agent adapter's proc-pattern
  (LOCA-65), the per-session marker pin with its honest fallback to the
  selection (LOCA-222), the zombie-reclaim second signature — the misfire-
  refusing `/proc` confirmation under the session's own pin (LOCA-223/224) —
  and the surfaces the pin governs per LOCA-224 (observation family,
  per-project tools gate failing open as `tools_unverifiable`, respawn
  lineage via `AGENTY_AGENT`), with machine-wide views deliberately keeping
  the selection. The oracle's pseudocode stays, labeled as the frozen parity
  reference. Coordinated one-liners: the §5 decision table's EXITED row now
  carries the reclaim guard, the marker-table row notes the pin's wider
  governance, and §2's pane-tree advice points at the adapter pattern.
  Docs-only — no behavior change; the full suite and both parity harnesses
  stay green.

## 1.4.1 — 2026-12-23

- **Documentation: the worker-type ↔ workflow model as current state (LOCA-218,
  O5 of story LOCA-208).** The README's Prompts section now describes the
  worker-type registry as the spawn machinery's resolution mechanism — the
  hardcoded `worker`/`worker-resume` relation is gone — and its instruction-file
  reference follows LOCA-213 (`AGENTS.md`, not `CLAUDE.md`). The README also
  gains the `agenty workers` CLI line, the Worker types card note on the
  panel's Workflows screen, the `templates/workers/` seeds in the repository
  layout, and the worker-type extension path. `AGENTS.md` gains a
  "Worker types — how a spawn finds its workflow" section: the model, its
  orthogonality to the agent-adapter layer, and the custom-watcher /
  maintenance-single decisions. `docs/DESIGN.md` gains §22 (the model, the
  LOCA-215 surface decisions, the CLI/panel faces) and a LOCA-214 note on §7's
  resolution; `docs/PLAN-skills-catalog.md` gains a pointer to the registry.
  Docs-only — no behavior change; both Go parity harnesses and the full suite
  stay green.

## 1.4.0 — 2026-12-23

- **The worker-type registry on the settings panel (LOCA-217, O4 of story
  LOCA-208).** The Workflows screen now carries a Worker types card (doop
  frame 56): every worker type in the catalog — sorted by id, with its
  display name, a source badge that makes a user override visible, and its
  spawn-mode links as chips — the same document `agenty workers list`
  renders, served by a new read-only `GET /api/workers` mounted on both the
  panel and the ui face. The CLI's honesty rule holds on this face too: a
  link whose workflow is not in the union is marked per-link and collected
  as a problem line naming the offending file, and a catalog built without
  worker dirs answers with an empty list and a problem line — never a panic,
  never a silent default. Read-only by design: a worker type ships with its
  spawn surface. Pinned by `TestPanelWorkersList` /
  `TestPanelWorkersNoRegistry`, a panel e2e block and gate pins on the
  renderer.

## 1.3.0 — 2026-12-23

- **`agenty workers` — the worker-type registry's terminal face (LOCA-216,
  O3 of story LOCA-208).** The registry LOCA-214 added is now inspectable
  from the CLI: `agenty workers list` renders every worker type (sorted by
  id, deterministic) with its display name, the workflows it links keyed by
  the spawn mode each serves, and a source badge that makes a user override
  visible; `agenty workers show <name>` renders one type in full. A linked
  workflow that is not in the workflow union is reported, never papered over
  — marked inline and collected as a problem line naming the offending file
  — and an unparseable entry is collected, never rendered as a row. Read-only
  by design (a worker type ships with its spawn surface); reference integrity
  stays `agenty skills validate`'s contract. Pinned by
  `TestWorkerTypesCLIList` / `TestWorkerTypesCLIShow`.

## 1.2.1 — 2026-12-23

- **Worker-type model: the remaining spawn surfaces accounted for (LOCA-215,
  O2 of story LOCA-208).** Two decisions recorded, neither changing observable
  behavior. Custom watchers stay direct catalog references — their conf's
  `PROMPT=workflow:<name>` composes through the catalog engine without a
  worker-type hop, documented against the model: the registry exists for the
  framework's own spawn kinds (whose workflow choice used to be a Go
  constant), and a hop would re-compose watcher prompts through the
  declared-server merge. `maintenance` / `single` stay catalog-only extension
  points — a worker type ships with its spawn surface, never ahead of one,
  so the registry ships exactly `task-rotation` (pinned by
  `TestSkillsSeedsWorkerTypesShippedSet`). The rationale lives in the plan
  document (§O2 decisions) and at the code sites it binds.

## 1.2.0 — 2026-12-23

- **Worker-type registry — the rotation spawn resolves its workflow through
  catalog data, not code constants (LOCA-214).** The catalog gains a third
  family: a **worker type** is a named kind of worker session declaring
  linked workflows keyed by spawn mode (`pull` / `resume`, or a single
  `default`). The shipped `task-rotation` seed links `pull → worker` and
  `resume → worker-resume`, replacing the retired `workflowPromptPull` /
  `workflowPromptResume` constants — the watcher (and the panel's steering)
  now walk *worker type → workflow → compose → builtin*, and the declared-
  server merge walks the registry's union in declaration order. The change
  is behavior-preserving: the composed prompts are byte-identical (the
  LOCA-157 contract is untouched, and a seed test pins the binding so it
  cannot silently drift), a registry fault warns once and falls back to the
  builtin, and an empty prompt never reaches a session. `templates/workers/`
  ships with the seed tree (deployed to `~/.local/share/agenty/workers`;
  user entries override by identity in `~/.config/agenty/workers/`), and
  install, uninstall and the parity harnesses know the new family.

## 1.1.0 — 2026-12-23

- **AGENTS.md is the canonical project-instruction file (LOCA-213).** Every
  supported agent CLI reads `AGENTS.md` natively — Claude Code (≥ 2.1),
  OpenCode and Pi were each verified empirically on this machine on
  2026-12-23 — so a managed project carries ONE instruction file and never a
  parallel `CLAUDE.md`: when both exist the agents diverge (Claude Code reads
  `CLAUDE.md` and drops `AGENTS.md`; OpenCode and Pi read `AGENTS.md` and drop
  `CLAUDE.md`), handing different agents different instructions for the same
  project. The README gains a "Project instruction files" section stating the
  model; the agenty repo itself stays the LOCA-200 exception (public,
  sanitized `AGENTS.md` + git-ignored private `CLAUDE.md` overlay with the
  operator's pins, which Claude sessions read in preference).
- **The shared skeleton is renamed** `templates/CLAUDE.skeleton.md` →
  `templates/AGENTS.skeleton.md`: new projects seed their `AGENTS.md` from
  it, and an existing project whose instruction file is still `CLAUDE.md`
  migrates by renaming (`git mv CLAUDE.md AGENTS.md` + an internal-reference
  sweep), with the steps recorded in the skeleton's how-to-apply.
- **The prompt surfaces are file-agnostic.** The builtin fallback prompts
  (the `watch.sh` oracle + the verbatim `prompts.go` copies), the work-process
  skills and the frozen lineage anchors (`templates/prompt-*.md`, re-cut in
  the same commit per the LOCA-190 pattern, so the byte-identity pin holds)
  now reference the project's instruction file as `AGENTS.md/CLAUDE.md`
  instead of naming `CLAUDE.md` alone; the adapter rules and the living docs
  (README, `docs/DESIGN.md`, `docs/STORY-PROCEDURE.md`, `CONTRIBUTING.md`,
  `adapters/`) follow the same model.
- **The suite gains an instruction-file-model guard (LOCA-213):** skeleton
  naming (new present, old gone), the file-agnostic wording in the builtins
  and the work-process skills, and the README's model statement; the
  board-reference guard's marker moves to the new wording.

## 1.0.14 — 2026-12-23

- **The README now states what it runs and where (LOCA-211).** A new
  "Supported agents" section lists the three shipped adapters with honest
  verification status — Claude Code as the reference adapter, OpenCode
  verified end to end (all four observation layers pass on the re-verified
  run), Pi with its core loop verified and two open conversation-reading
  defects — plus the engine-wiring path per adapter and the plugin
  mechanism (`docs/AGENT-PLUGINS.md`). An "Operating systems" subsection
  in Requirements states the position: Linux with a systemd user manager
  supported today; Windows/macOS unsupported and untested; the barrier to a
  port is the tmux/systemd coupling, not the language, and nothing is
  scheduled. The suite gains a guard that derives the adapter list from the
  registry, so the README cannot drift from what ships.

## 1.0.13 — 2026-12-23

- **The pi adapter is verified end to end against the local engine
  (LOCA-210).** The native engine wiring is documented as the requirement:
  the `models.json` vllm provider entry plus the `defaultProvider` /
  `defaultModel` defaults in `settings.json` (a bare `pi` otherwise resolves
  the ambient anthropic provider and gets a 401 from the engine's
  compatibility layer). Spawn, turn and observation verified working — the
  ready pattern matches the real TUI, the proc-pattern matches the pane tree
  (pi sets its process title), the `Working` busy marker behaves, and the
  watch surfaces told the truth across the window. Two defects found and
  filed, one root cause (conversation reading assumes claude-code's JSONL
  line format): LOCA-230 (a pi spawn re-submits the prompt up to three times
  — the verify channel never matches pi's lines) and LOCA-231 (the
  transcript reader extracts zero events from pi sessions). Both are Bug
  tasks in the Open-Source Release sprint; the findings report is appended
  to `docs/PLAN-adapter-verification.md`.

## 1.0.12 — 2026-12-23

- **The opencode adapter is re-verified end to end on the fixed stack
  (LOCA-209, reopened by the operator with "Reverify after all fixes").**
  The original verification found LOCA-221 (the prompt delivered twice for
  agents that declare no conversation log) and LOCA-222 (switching the agent
  selection made the daemon reclaim other agents' live sessions). This re-run
  confirms both fixes under live conditions and re-runs all four verification
  layers against the local vLLM engine on build v1.0.11: engine wiring
  (native provider config — the documented requirement), spawn (wrapper → tmux
  → ready pattern → file-mode prompt), turn + observation (a real model
  answer; the busy signal is read inside the verify window, so the prompt is
  delivered exactly once — one user message in the session store, versus two
  in the original bug run), and transcript capture (the SQLite store holds
  the full turn; the absent conv channel degrades honestly). Switching the
  selection with the daemon running no longer disturbs other agents' live
  sessions — the per-session agent pin holds across the decision surfaces —
  so the old "stop the daemon for the test window" workaround is retired. No
  new defects; findings appended to `docs/PLAN-adapter-verification.md`.

## 1.0.11 — 2026-12-23

- **The test suite can no longer pollute the host repository when the gate
  runs from a git worktree (LOCA-226).** When git runs the pre-commit hook it
  exports `GIT_DIR` into the hook's environment — from a worktree checkout
  that points at the worktree's git directory *inside the host repo* — so
  every git command the suite ran resolved against the host regardless of
  `-C`. A 2026-12-22 worktree run set `core.bare=true` and a fixture
  identity (`t <t@e>`) into the host's config and stacked fixture commits on
  the checked-out branch. The suite now strips the git redirection variables
  at entry, every fixture git call goes through a per-invocation-stripping
  runner, and the Go test binary does the same. A new regression scenario
  reproduces the hook shape against a scratch host + worktree and proves the
  fixtures stay sandboxed — with a bare-git control proving the simulation
  really pollutes — and a host-repo guard (fixture-trace canary at suite
  start, config/HEAD diff at suite end) catches any residual pollution at
  the gate instead of after the fact.

## 1.0.10 — 2026-12-23

- **A running session keeps the agent it was started with; the tools
  gate fails open when an agent declares no registration file (LOCA-224).**
  On 2026-12-22 — twice — moving the selection to an adapter that
  declares no MCP registration file made every required category
  resolve against an empty file ("paca: missing" forever), and every
  new spawn on the board was refused until a human flipped the
  selection back. Three fixes. (1) A missing registration file is now
  UNVERIFIABLE: the gate skips its required-category check, logs one
  honest line and records `tools_unverifiable` in the project state —
  absence of evidence, never a refusal; shape verdicts (unreadable,
  not-configured, empty required list) and a declared-but-unresolvable
  file still refuse. (2) Each project's spawn gate scans under the
  project's own session agent (the marker pin), not the machine-wide
  selection. (3) Every respawn — rotation, continue, done-marker,
  MCP-reconnect, stuck/stall reclaim, UI rotate and UI handoff
  continuation — inherits the agent its session was started with and
  hands it to the wrapper as `AGENTY_AGENT`; fresh pulls never inherit,
  and a pin the registry no longer knows falls back to the selection
  with one logged line. Every observation surface — idle, ready, busy,
  conversation fingerprints, MCP settle, the transcript route, the
  recovery handoff, the zombie confirmation — judges under the
  session's own agent too. Verified with a red-first watcher scenario
  for each half (s64, s65), Go unit pins for the scan verdicts and the
  override resolution, and the full smoke suite (731 checks green).

## 1.0.9 — 2026-12-23

- **Wall-bounded external execution (LOCA-220).** The daemon's poll loop
  could stall indefinitely on a single external command: a `pstree` child
  wedged in the kernel (D-state under the GPU memory pre-commitment) held
  its stdout pipe, and `Cmd.Output()` blocked forever even after the context
  timeout SIGKILLed the child — no rotation, no status, until a manual
  restart. Every probe and action that shells out now runs behind a
  wall-clock deadline the loop itself enforces: the context kill is the
  best-effort first line, and the wall (timeout + grace) abandons the call
  when a descendant keeps the pipe open. Destructive decisions fail closed
  (a timed-out liveness probe refuses the reclaim; a timed-out work check
  defers the monitor). Verified with a red-first watcher scenario
  reproducing the hang hermetically (s63), Go unit pins for the
  bounded-output contract, and the full smoke suite (731 checks green).

## 1.0.8 — 2026-12-23

- **A session is judged under the agent it was spawned with (LOCA-222).**
  On 2026-12-22 19:11 `agenty agents select opencode` — a sanctioned op —
  made every live claude-code session fail the NEW agent's process pattern;
  all were judged exited and the zombie reclaim mass-killed three healthy
  sessions, including the verification session. Config-driven spawns now
  record the spawning agent in the session marker (`agent=<id>`), and the
  liveness decisions — session state, zombie reclaim, replacement spawn —
  read that pin; a marker without a pin (every existing session) keeps the
  old global-selection behavior, and a pin the registry no longer knows
  degrades the same way instead of failing. `agenty watch --status` shows
  the recorded identity as `[agent=<id>]` on pinned rows. Verified with a
  red-first watcher scenario reproducing the incident hermetically, a
  legacy-fallback scenario pinning both directions, Go unit pins for the
  marker wire format and pin resolution, and the full smoke suite (731
  checks green).

## 1.0.7 — 2026-12-22

- **Zombie reclaim no longer kills a session whose agent is still alive
  (LOCA-223).** The EXITED verdict that triggers the reclaim rides on probes
  that can fail transiently — a pstree timeout or error, a tmux hiccup — and
  the reclaim acted on that verdict alone, killing the pane's process tree
  with the agent still running (exit 137; the 2026-12-22 fleet incident lost
  three live sessions this way). The destructive kill now requires an
  independent second signature: a direct /proc scan of the pane's process
  subtree — no external command to time out or misfire — matching the
  selected adapter's proc-pattern against a "<comm>(<pid>)" render of every
  descendant, the same output shape pstree -p feeds the matcher. When the
  scan confirms a live agent, the kill is withheld and the log records the
  misfire; a true zombie (pane tree matching nothing, e.g. a bare shell or
  `sleep`) is still reclaimed — the suite's zombie scenario stays green.
  Mirrored in the bash oracle with byte-identical log strings to keep the
  parity contract.
- **Automation spawns no longer steal the tmux client of a session a human
  is watching (LOCA-225).** `attachSession` switched the tmux client whenever
  TMUX was set — a watcher or worker started inside a watched session
  inherited TMUX and dragged the human's screen to the new session mid-task
  (reproduced in vivo: the 20:19 e2e spawn from inside the worker's session).
  The switch is now skipped under `LC_WORKER=1`, the automation marker both
  spawn paths already set (the same gating the model-pick prompt uses);
  interactive runs keep switching exactly as before. Both fixes verified with
  the full gate: 731 checks, 0 failures.

## 1.0.6 — 2026-12-22

- **Capability-less agents no longer receive every task prompt twice
  (LOCA-221).** The submission verify window could never confirm a prompt
  for an agent that declares no `conv-log-dir` (opencode is one): with no
  conversation evidence to find, every window ran out, and the busy guard
  after it then read a turn that had already **finished** as "the Enter was
  lost" — the next attempt re-typed the prompt into a session that already
  had it. The verify window now polls the pane's busy signal **during** the
  window for such agents: a running turn is proof the Enter landed, so fast
  turns (1–4 s against the local engine) complete inside the window and the
  prompt is never re-typed. One shared decision rule drives both spawn
  surfaces (watcher rotation and interactive wrapper); the conversation
  channel stays the authority for agents that declare one, so claude-code
  and pi behave exactly as before (both parity harnesses green). The final
  "not confirmed" error now states honestly what was missing and what was
  observed instead of promising a reclaim it cannot see. Verified with a
  new watcher-suite scenario (a fast turn delivers exactly once), a
  hardened deterministic test stub, Go unit pins for the poll rule and
  opencode's busy channel, and a dedicated smoke-suite section; the full
  gate ran 731 checks, 0 failures.

## 1.0.5 — 2026-12-22

- **OpenCode adapter verified end to end (LOCA-209, O1 of LOCA-206).**
  The opencode adapter now has a recorded end-to-end verification against
  the local vLLM engine: engine wiring through opencode's native provider
  config (the exact wiring is documented in
  `docs/PLAN-adapter-verification.md` — the framework injects nothing for
  this adapter), framework spawn, busy/idle signal characterization, and
  transcript capture (opencode keeps its conversation in SQLite at
  `~/.local/share/opencode/opencode.db`; the adapter's missing `conv-log-dir`
  is a shipped fact, not a gap). Two defects found under control and filed
  as bug tasks: **LOCA-221** — without a `conv-log-dir` the submission
  verify can never succeed and the busy guard misses fast turns, so the
  prompt is delivered twice and the log misreports submission status;
  **LOCA-222** — switching agent selection makes the daemon judge other
  agents' live sessions EXITED and reclaim them, so adapter verification
  must stop the daemon for its test window until fixed. No framework code
  changes in this release; the findings report is appended to the plan
  document.

## 1.0.4 — 2026-12-22

- **Worker-type ↔ workflow relation story plan (LOCA-208).** A story plan
  that makes the framework's implicit worker↔workflow relation explicit: a
  **worker type** is a named kind of worker that owns one or more linked
  catalog workflows which fully define its behavior. Today the rotation
  watcher hardcodes its two workflows, custom watchers reference workflows
  through a separate mechanism, and two catalog workflows (`maintenance`,
  `single`) are wired to nothing; the plan turns the relation into a
  data-driven registry the spawn machinery resolves through, preserving
  existing behavior 100%. The story breaks into outcome tasks (registry +
  spawn migration, remaining-surface unification, a CLI surface, a Web UI
  surface, a docs pass, and a final verification task); no behavior change
  in this release.

## 1.0.3 — 2026-12-22

- **Agenty MCP awareness for worker sessions (LOCA-207).** The agenty MCP
  server was already registered for every watcher-spawned session (the
  built-in entry injected at spawn, LOCA-194) — worker sessions now also
  receive an awareness note in their prompt (the new `agenty-mcp` skill,
  attached to the worker and worker-resume workflows): the server is
  registered for them, and its authoring tools can create custom and
  single-use workflows for complex tasks. The note is pinned into both
  frozen prompt-lineage anchors and guarded by a new seed test, so the
  awareness cannot silently disappear; `docs/MCP-SERVER.md` documents it.

## 1.0.2 — 2026-12-22

- **Adapter-verification story plan (LOCA-206).** Before the open-source
  release, the framework's other agent adapters — OpenCode and Pi — get
  verified end to end against the local vLLM engine: engine wiring,
  framework spawn, watcher observation signals and transcript capture, per
  `docs/PLAN-adapter-verification.md`. The story breaks into outcome tasks
  (one per adapter, a README pass listing supported adapters and OS support
  status, and a final verification task); defects found become follow-up
  bug tasks in the sprint's Todo lane. No behavior change in this release.

## 1.0.1 — 2026-12-22

- **CI badge repaired (LOCA-205).** Every push showed a red badge from two
  independent test-fixture bugs. The suite's rule guards grepped the repo's
  CLAUDE.md unconditionally, but since the public-readiness pass that file is
  machine-local (gitignored), so a fresh checkout — exactly what CI runs —
  failed four guards; a guard now skips a source that is absent and
  untracked, and still fails a source that is tracked but missing. The tmux
  fixtures built their fake agent as a copy of /bin/sleep renamed to the
  agent's name; GitHub's runner image ships /bin/sleep as a multi-call
  coreutils binary that dispatches on the program name, so the renamed copy
  died instantly and every fixture session collapsed on the runner host
  (while staying green in containers with GNU sleep); the fixture is now a
  renamed python3 copy — single-purpose, rename-safe on every host, and
  already a suite dependency. Both fixes are test-side only: no framework
  behavior changed.

## 1.0.0 — 2026-12-22

- **First public release (LOCA-202).** agenty 1.0.0 is the cut the repository
  goes public as. The 0.94.x preparation line landed every outcome this
  release needed: the Apache-2.0 license, seed configurations sanitized of
  operator data, community health files (CONTRIBUTING, CODE_OF_CONDUCT,
  SECURITY), the README public-readiness pass, and a secret-free CI workflow
  that runs the smoke suite on every push. The remote layout was reconciled
  onto the single `public` remote (github.com/stamenkrumov/agenty): pushes
  authenticate through the gh credential helper, and no credential appears in
  any remote URL or CI config. History is published as-is — the pre-public
  audit found no secrets in any commit, so nothing was rewritten.
  The release itself: agenty opens tmux-hosted agent sessions against a local
  OpenAI-compatible engine and rotates them around Paca task boards — adopt a
  task, work it to a strict Done gate, hand off, repeat — with a watcher
  daemon, a skills catalog, a web UI and an MCP server around the same core.
  The framework ships as a single Go binary; `./install.sh` deploys it in
  copy mode and `tests/smoke.sh` is the verification gate.

## 0.94.6 — 2026-12-22

- **Public-readiness pass (LOCA-200).** The repository is now shaped for
  going public, per the operator's decisions of 2026-12-22. The README is a
  stranger's first read: a hero with the logo, the CI badge and a screenshot
  of the web UI's overview screen, guide-style sections, and the internal
  task ids taken out of the public prose. A new `AGENTS.md` carries the
  working rules for contributors and agents with every private identifier
  removed; the machine-local `CLAUDE.md` (board pins, remote URLs, machine
  specifics) is git-ignored from here on and never reaches the public tree.
  The brand mark designed for the UI panel — the Facet tile, an amber
  diamond with a terminal caret on a warm dark tile — ships as one file on
  every surface: the panel's brand mark, the favicon, the README logo and
  the source for the repo icon, plus a social preview PNG for the repo page.
  The smoke suite gains checks for the private-tree boundary, the mark on
  every surface, and the hero assets, so a later edit cannot silently drop
  any of it.

## 0.94.5 — 2026-12-22

- **Git remote reconciliation (LOCA-204).** The local git config no longer
  matched what the docs described. The placeholder `origin` remote — an
  unfilled template URL whose credential part was the literal string `USER`,
  so no real secret was ever in the live config — is removed, along with its
  stale tracking ref and the dead `branch.feature/*` tracking entries that
  pointed at it. The one remaining remote is `public`
  (github.com/stamenkrumov/agenty), the push remote `main` tracks; pushes
  authenticate through the gh credential helper, never an embedded credential
  in a remote URL. CLAUDE.md's Git Flow and Nomenclature sections now
  describe that real layout, and the operator's public-home confirmation
  (the repo is theirs, private until they decide to open it) is recorded on
  LOCA-202.

## 0.94.4 — 2026-12-22

- **CI workflow (LOCA-201).** The repository now runs the hermetic
  verification gate on every push and PR to `main`: a GitHub Actions
  workflow (`.github/workflows/ci.yml`) with two secret-free jobs — the
  normal runner (Go toolchain present, the parity harnesses run) and a
  minimal Go-free container leg (the parity harnesses must SKIP cleanly
  without a toolchain; the run doubles as the clean-environment
  CI-compatibility proof). Fifth outcome of the open-source release
  preparation (LOCA-188).

## 0.94.3 — 2026-12-21

- **Community health files (LOCA-199).** The repository now carries
  `CONTRIBUTING.md` (development environment, the hermetic verification
  gate, the change process), `CODE_OF_CONDUCT.md` (Contributor Covenant
  2.1, with a real contact path for reports) and `SECURITY.md` (private
  vulnerability disclosure, plus the project's secret-hygiene rules).
  A new smoke-suite check asserts the three files exist at the repo root
  with substantive content. Third outcome of the open-source release
  preparation (LOCA-188).

## 0.94.2 — 2026-12-21

- **Apache-2.0 license grant (LOCA-197).** The repository now carries a
  `LICENSE` file with the canonical Apache-2.0 text — the operator's
  choice, recorded in the LOCA-197 thread — and the README gains a
  License section naming it, so the grant is visible from both the
  file and the front door. A new smoke-suite check asserts the LICENSE
  exists with the Apache-2.0 text and the README references it. First
  outcome of the open-source release preparation (LOCA-188).

## 0.94.1 — 2026-12-21

- **Sanitize operator-private seed data (LOCA-198).** Fresh installs no
  longer receive the operator's private data: the board map
  (`config/paca-projects.json`) ships as an empty map (the setup wizard
  fills it in per machine), the maintenance seed carries no project
  targets, and the MCP-allowlist template and `watch.conf.example` use
  placeholder paths instead of machine-specific ones. The smoke suite's
  seeding assertions now prove the mechanism generically, and a new
  seed-hygiene check fails the suite if a board UUID or `/home/i` path
  ever re-enters a tracked config or template. The live machine is
  unaffected — seeding is seed-if-missing, and its config already exists.

## 0.94.0 — 2026-12-21

- **Open-source release audit and preparation plan (LOCA-188).**
  A full audit of the project's open-source readiness — tracked tree,
  complete git history, the installer's seeding behavior and the test
  suite's own assertions — and the preparation plan derived from it.
  Key findings: the tracked board map (`config/paca-projects.json`)
  carries the operator's private Paca UUIDs and `install.sh` seeds it
  into every fresh install (the smoke suite enforced that seeding);
  no LICENSE, community health files or CI exist; the README lacks
  public-reader sections; shipped templates carry personal example
  paths. The git history itself is clean — no secrets in any commit,
  no rewrite needed before publishing. Plan:
  `docs/PLAN-open-source-release.md`; outcome tasks LOCA-197…LOCA-202
  and the final verification task LOCA-203 sit in the Open-Source
  Release sprint's Todo lane.

## 0.93.0 — 2026-12-21

- **Context-aware watcher scans (LOCA-190).**
  Watchers no longer scan a stateless view of the project. The framework
  now builds a small, bounded **context digest** per watched project from
  the two sources the task names — recent board history (completed tasks,
  outcomes and operator decisions in comments) and the project's git log —
  and every watcher consumes it. The task-rotation watcher refreshes the
  digest at rotation and attaches a project-context skill to the workers it
  spawns; the maintenance watcher refreshes it before each scan and
  cross-checks a dependency coordinate against recent git bumps before
  filing (the LOCA-143 phantom-"current" churn class of false filings);
  custom watcher spawns receive the same digest. Plan document:
  `docs/PLAN-context-aware-scans.md`; design section: `docs/DESIGN.md` §21.

## 0.92.3 — 2026-12-21

- **Web UI flow export emits the portable bundle (LOCA-186).**
  The web UI's two export buttons (the Builder list row's and the embedded
  editor's) predated the `agenty.export/v1` bundle format and downloaded
  the raw flow document, so a browser-exported flow was refused by
  `agenty flows import` — the same user action produced two different file
  shapes depending on the face. Both buttons now download the bundle, with
  the server as the one definition of the envelope: the list row rides
  `GET /api/flows/<name>?bundle=1` (the saved flow as a bundle; the
  flag-less default is still the raw document the editor loads), and the
  editor rides `POST /api/flows/<name>/export` with the graph as it stands
  in memory — unsaved edits included — byte-faithful under `item`, and a
  document that does not parse or whose name does not match the route is a
  400. Both faces carry the routes (standalone builder and the panel's two
  muxes, behind sign-in and the JSON content-type guard). Two Go tests pin
  the payload the browser downloads — the envelope's face and that
  `agenty flows import` takes it back — and the smoke suite's export &
  share section requires both names.

## 0.92.2 — 2026-12-21

- **Builder project scope moves out of the checkout (LOCA-185).**
  Project-scoped flows lived in `<repo>/.agenty/flows/`, so every flow
  created inside a watcher-managed repo left an untracked `.agenty/`
  directory behind — tree pollution with nowhere to commit. The project
  scope now lives under the config dir, keyed by the project's directory:
  `~/.config/agenty/projects/<key>/flows/`, where `<key>` is the project's
  basename plus a short path hash (the same sha256 truncation the watcher
  state files use, so two checkouts sharing a basename stay distinct).
  Creating a flow never writes into the checkout anymore. `AGENTY_FLOWS_DIR`
  still overrides the project directory; with no config dir to key by (no
  HOME, no override) the project scope is unconfigured and writes refuse
  cleanly, like the global scope. Flows created before this change stay in
  `<repo>/.agenty/flows/` and are no longer listed — move them by hand if
  you want them back. The CLI help, the web UI's builder copy and the docs
  (MCP-SERVER, WEB-UI, README, the builder and MCP-server plans) carry the
  new location; two Go tests pin the resolution (the default path, the
  clean checkout after `flows new`, the key's determinism and
  collision-freedom, and the unconfigured edge), and the smoke suite's
  builder-core section pins both test names.

## 0.92.1 — 2026-12-21

- **MCP server documentation — the user guide + drift check (LOCA-195).**
  The fifth outcome of the MCP server story (LOCA-189,
  `docs/PLAN-mcp-server.md` §6.5): `docs/MCP-SERVER.md` — the guide every
  `--print-config` snippet and the usage text already pointed at. It covers
  what the server is (stdio-only JSON-RPC 2.0, protocol `2025-06-18`) and
  the v1 tool table — all thirteen tools with their real input schemas and
  result shapes — plus what is deliberately NOT a tool in v1 and why; the
  operator guide (registration + example prompts per tool family); the
  worker guide (the throw-away flow loop end to end, including the LOCA-185
  note on project-scope storage); the security posture (stdio only, no
  shell, no daemon control, seeds protected, `AGENTY_MCP=off`); and
  troubleshooting. The README gains a command line and a section pointing
  at the guide. The guide cannot silently rot: a new gate section runs the
  built binary's `tools/list` and compares it — both directions — against
  the doc's table between the `mcp-tool-table` sentinels, including every
  tool's input-schema properties; a tool added, renamed or re-argumented
  without a doc update now fails `tests/smoke.sh`. Every guide example was
  run against the built binary (evidence in the task comment).

## 0.92.0 — 2026-12-21

- **MCP integration — worker injection + operator registration (LOCA-194).**
  The fourth outcome of the MCP server story (LOCA-189,
  `docs/PLAN-mcp-server.md` §4/§5) — the two registration paths that make
  `agenty mcp` real for its audiences. **Workers, automatically:** the
  spawn-time lean merge now appends a built-in `agenty` server entry
  (`command: agenty`, `args: ["mcp"]`) for every watcher-spawned session
  (`LC_WORKER=1`, the framework's existing marker), so worker sessions get
  the status/authoring tools with zero operator setup. The entry rides the
  same merge step and write path as the declared servers — config-resolution
  order inherited, never overwrites an operator-registered entry — and the
  existing `AGENTY_MCP=off` stays the kill switch for all injection.
  Interactive and parity-harness runs get nothing: the byte-diff harness
  scrubs `LC_WORKER`, so the frozen oracle path stays byte-identical.
  **Operators, copy-paste:** `agenty mcp --print-config` prints a
  ready-to-paste registration snippet for the resolved agent — claude-code
  (the `claude mcp add` line, the project `.mcp.json`, the user-config
  `mcpServers` entry at the adapter's declared registration file) and
  opencode (its config file); any other agent degrades with a readable note
  that still carries the agent-agnostic command+args facts. The mcp usage
  text documents the new flag.

## 0.91.0 — 2026-12-21

- **MCP flow-authoring tools (LOCA-193).** The authoring half of the MCP
  server story (LOCA-189, `docs/PLAN-mcp-server.md` §3.2): the served
  registry grows from the six read tools to thirteen. `flows_list` and
  `flows_show` cover both flow scopes (project + global) with origin
  markers, `show` returning the graph JSON plus the schema validator's
  findings; `flows_save` creates or updates a flow in either scope and
  refuses an invalid graph with the validator's path+reason findings,
  writing nothing; `flows_delete` removes user copies only — seeds are
  never edited in place (copy-on-write rides along untouched, and scopes
  resolve through the builder core's env knobs); `flows_compile` renders
  the graph as compiled workflow markdown (frontmatter + ordered step
  bodies + the verdict-protocol section + attached skills) with the
  validation verdict; `flows_export` returns the portable
  `agenty.export/v1` bundle JSON; and `workflows_new` lands a compiled
  (or hand-written) workflow in the user catalog — the last step of the
  worker throw-away-flow loop. Hermetic tests pin the acceptance round
  trip (save → show → compile → land), the invalid-graph refusal and the
  seed refusal; the smoke MCP section grows the test-name pin list and
  checks all thirteen tools in a real pipe handshake.

## 0.90.0 — 2026-12-21

- **MCP observability & catalog tools (LOCA-192).** The second outcome of
  the MCP server story (LOCA-189, `docs/PLAN-mcp-server.md` §3.1): the
  LOCA-191 registry now serves six read tools. `agenty_status` renders
  the `watch --status` decision table as JSON — per-project state,
  session, handoff and next action, plus daemon liveness probed
  read-only through the watcher's lock file — reusing the exact code path
  the CLI faces call, so the tool never invents behaviour of its own.
  `skills_list`/`skills_show` and `workflows_list`/`workflows_show`/
  `workflows_compose` read the skills-catalog engine: names, origins
  (user overrides vs shipped), descriptions, and for a workflow the
  fully composed prompt the watcher would hand a worker. Hermetic tests
  pin the wire shapes, the paused/running/no-daemon states and catalog
  origins; the smoke MCP section grows the test-name pin list and
  checks all six tools in a real pipe handshake. Flow-authoring tools
  follow in LOCA-193.
- **Watcher daemon lock keep-alive (LOCA-192).** The new `agenty_status`
  daemon-liveness probe exposed a long-standing defect: Go's `os.File`
  finalizer closes the descriptor when the object becomes unreachable, and
  the daemon's lock-acquisition local goes dead right after the flock — the
  GC closed the lock fd within seconds of every start (measured live: fd at
  t=0, gone by t=12s, daemon still running), silently releasing the
  "another watcher is already running" guard. The descriptor is now parked
  in the watcher for the daemon's whole life, pinned by a hermetic
  GC-survival test.

## 0.89.0 — 2026-12-21

- **MCP server core: `agenty mcp` (LOCA-191).** The first outcome of the
  MCP server story (LOCA-189, `docs/PLAN-mcp-server.md`). `agenty mcp` is
  a stdio Model Context Protocol server — line-delimited JSON-RPC 2.0 on
  stdin/stdout, Go standard library only (`go.mod` stays dependency-free).
  v1 serves `initialize` (protocol-version negotiation, pin 2025-06-18),
  `notifications/initialized`, `tools/list`, `tools/call` and `ping`. The
  error contract keeps the two shapes distinct: a malformed request gets a
  spec-shaped JSON-RPC error, while a failing, panicking or unknown tool
  returns an `isError: true` result with a human-readable message — never a
  protocol error, never a stack trace. The tool registry ships empty for
  now; the observability/catalog reads (LOCA-192) and the flow-authoring
  tools (LOCA-193) register onto this machinery, and the worker injection +
  operator registration snippets (LOCA-194) make the server reachable for
  both audiences. Hermetic protocol tests (in-process synthetic client) and
  a CLI-level handshake pin run as part of `tests/smoke.sh`.

## 0.88.2 — 2026-12-21

- **Story: the agenty MCP server is planned (LOCA-189).** The framework's
  first protocol face for AI agents. `docs/PLAN-mcp-server.md` designs
  `agenty mcp` — a stdio MCP server, stdlib-only, built on cores that already
  exist — exposing watcher status, the skills/workflows catalog and the
  builder core's flow-authoring verbs as typed MCP tools. Operators register
  it in their own agent (one printed snippet) and work in plain language;
  worker sessions get it automatically through the existing spawn-time
  lean-MCP merge (`AGENTY_MCP=off` stays the kill switch) and can author
  throw-away flows/workflows for their own tasks. v1 is read-heavy plus
  authoring: no daemon control, no session spawning, no board bridging, no
  HTTP transport. The plan's outcome breakdown became the implementation
  tasks of the Agenty MCP server sprint, ending in the story's
  Blocked-parking verification task.

## 0.88.1 — 2026-12-21

- **Maintenance watcher: premise repair before a currency task is filed
  (LOCA-187).** The versions plugin reports a bogus "current" for BOM-managed
  versionless dependencies — its resolution does not apply the platform BOM's
  constraint — and the cross-check compared the real resolution against the
  RAW reported target, so LOCA-145 re-anchored the target within the bogus
  current's major line. The watcher therefore filed dead-end tasks like
  SCRE-689 (junit-platform-launcher "1.14.4 → 1.14.5": a false premise on the
  legacy JUnit 5 line that no worker could act on without breaking the
  BOM-managed engine — parked Blocked per protocol). Now, when the resolved
  dump holds the coordinate, the finding's current is repaired to the actual
  resolution before target resolution — a currency task is only ever filed
  against a premise the build lives by, or drops as up-to-date. Unknown never
  drops: a coordinate absent from the dump keeps the reported current (the
  LOCA-143/145 fallback is preserved). Covered by the M30 watcher test — the
  exact SCRE-689 shape never reaches the board.

## 0.88.0 — 2026-12-21

- **Export & share: flows, workflows and skills as portable bundles
  (LOCA-183).** One file now ships any catalog entry between machines and
  projects: `agenty flows export`, `agenty workflows export` and
  `agenty skills export` write an `agenty.export/v1` JSON bundle — the whole
  content inline (the flow graph or the entry's markdown) plus the name, the
  exported-at timestamp and the framework version — to stdout or, with
  `--out`, to a file; a shipped seed exports as itself and stays untouched.
  `agenty flows import` (and the import verb of both catalog faces) validates
  the bundle and copy-writes it into the target catalog under the same
  copy-on-write rule the catalogs live by; an existing name imports as
  `<name> (imported)` and never overwrites, and a refused import leaves
  nothing behind. Round-trip tests per kind pin the contract.

## 0.87.0 — 2026-12-21

- **Builder section of the web UI (LOCA-182).** The builder joined the
  operational UI operators already sign into: the **Builder** screen (doop
  frame drLBP4nMzr) in the Configure group — a nav entry of its own on the
  panel face — lists every flow in both scopes under an All / Project /
  Global filter, one row per flow with its block summary (blocks,
  conditions, loops), the origin chip and open / export / delete, and a
  **New flow** action that creates the starter skeleton and opens the
  editor on it. **Open** embeds the flow-canvas editor (LOCA-181) as a
  screen from the same embedded assets `agenty builder` serves: an iframe
  on the same origin, so its fetches carry the session cookie and both
  faces render the same editor unchanged; **Export** downloads the flow
  document as one JSON file. The flows API mounts the standalone face's
  routes verbatim — list / new / get / put / delete / validate / compile —
  behind each face's own sign-in, mutations JSON-guarded; the editor
  document and its two assets serve without auth, inert without the API. A
  flow that does not parse stays listed with its error (only Delete is
  offered). See docs/WEB-UI.md.

## 0.86.0 — 2026-12-21

- **Workflow builder — the flow-canvas editor (LOCA-181).** The builder's
  screen stopped being read-only and became the editor: blocks drag in from
  the palette onto a snap grid, connect into directed edges (a condition
  exposes one labelled handle per declared branch — the first carries the
  failure-target tint), and the inspector edits the selected block (title,
  body, criteria, branch labels, max iterations, skill attachments from the
  catalog). The keyboard carries the whole core loop — Tab to a block, Enter
  selects, C starts a connect (number keys pick the branch, Enter completes
  it, Escape cancels), arrows move, Delete removes, Ctrl+S saves — and a
  live region announces each step, so create → connect → save never needs a
  mouse. The toolbar carries new/open over the project⇄global scope switch,
  validate with its findings banner, export (the flow document as JSON — the
  bundle format lands with LOCA-183) and save, with an unsaved indicator;
  pan and ctrl+wheel zoom move the canvas. A read-only `GET /api/skills`
  feeds the inspector's attachments from the catalog. The web UI's Builder
  section (LOCA-182) mounts these same assets, so both faces render one
  editor.

## 0.85.12 — 2026-12-21

- **Workflow builder — the standalone builder face (LOCA-180).** `agenty
  builder` opens the builder in a browser on its own port (default 8422 — the
  panel is 8420, the web UI 8421): a builder-only screen over the flow catalog
  `agenty flows` manages — command bar with the live server state, the block
  palette, the open flow's canvas (blocks, labelled directed edges) and a
  compile preview — with no framework navigation on it. Under it a thin JSON
  API over the builder core: list, new, save, load, validate, compile and
  delete, so the screen and (later) the web UI's Builder section are the same
  face over the same core. The lifecycle is the settings panel's, end to end:
  the server binds before it announces itself, SIGTERM/SIGINT stop it cleanly
  with one stop line and exit 0, and `-d` / `agenty builder stop` give it the
  web UI's background-session mechanics (own pid record, own marker, so the
  two families never stop each other). It is localhost-first: the default bind
  is this machine only, a network bind is an explicit `--bind` opt-in that
  warns loudly on every start, and mutations require the JSON content type
  under a 1 MiB body cap. The browser opens on start unless `--no-browser`;
  the port reads from `--port` or `BUILDER_PORT` (a `builder.conf` knob wins
  over the environment, exactly like the watcher's own config).

## 0.85.11 — 2026-12-20

- **Workflow builder — core library and compile (LOCA-179).** The bridge that
  keeps the framework's running machinery untouched: a flow graph compiles to
  a normal catalog workflow, so `agenty workflows compose` and the watcher's
  spawn path consume it without knowing a graph ever existed. The core ships
  two storage scopes — project (`<repo>/.agenty/flows/`) and machine-global
  (`~/.config/agenty/flows/`, both env-overridable) — with list/show/new/delete
  under the seed-never-edited-in-place rule, and a compiler that turns a
  validated graph into frontmatter + ordered step bodies + the condition/loop
  protocol section. The verdict protocol is what makes free text drive the
  flow deterministically: the compiled prompt instructs the session to emit
  exactly one line per evaluation — `{"verdict":"<label>","reason":"…"}` —
  with the label from the block's declared set; an unparseable or off-label
  verdict follows the declared failure target (a condition's first branch, a
  loop's fixed "stop"), and a loop repeats its body until its stop label or
  `maxIterations`, whichever comes first. The format is pinned with parser
  tests, a golden-file compile test, a compose round-trip through the catalog
  engine and a reference walker whose loop-cap test proves termination when
  the verdict never flips. New terminal face: `agenty flows`
  (list/show/new/delete/compile).

## 0.85.10 — 2026-12-20

- **Workflow builder — flow graph schema and validation (LOCA-178).** The
  foundation every builder face shares: a flow is a versioned JSON document
  (`agenty.flow/v1`) of blocks — start, step, condition, loop, end — with
  layout positions, and directed edges that may carry a condition branch
  label. The schema ships with a tolerant reader (unknown fields at every
  level survive a load → save round-trip, so a future schema version can add
  fields without a silent rename) and a byte-stable writer (fixed key
  order, so the same flow always saves identically). The validator reports
  every problem with a node/edge path and a reason: orphan nodes, unknown
  branch labels on an edge, unreachable end, missing start, cycles through
  non-loop blocks, duplicate ids — while a cycle made only of loop blocks
  stays silent, because that is the loop's own repetition mechanism. One
  source of truth means a flow that saves in the editor cannot fail
  validation in the CLI, the web UI or the exporter.

## 0.85.9 — 2026-12-20

- **Visual workflow builder — story plan and design (LOCA-177).** A flow
  becomes a directed graph of blocks (start / step / condition / loop / end)
  stored as versioned JSON, with condition and loop blocks judging free text
  through a one-line deterministic verdict protocol
  (`{"verdict":"…","reason":"…"}`) so the flow's next block is machine-driven,
  not model-mood-driven. Two faces share one core: a Builder section in the
  web UI and a standalone `agenty builder` command on its own localhost port
  (8422); flows save project-level or machine-global and export as portable
  bundles alongside workflows and skills. Plan
  `docs/PLAN-workflow-builder.md`; design in doop canvas `ZAHruZdqj0`
  (five frames, phosphor-console system). Implementation broken into
  LOCA-178…LOCA-183 plus verification LOCA-184 in the Workflow Builder sprint.

## 0.85.8 — 2026-12-20

- **The spawn decision skips scanned dirs with no board mapping
  (LOCA-176).** A project dir that is not in `paca-projects.json` can
  never do board-driven work — a spawned worker has no board to adopt
  from — yet the watcher PULL-spawned it routinely (pmaports: 47 spawns
  in ~24 h, surfaced by LOCA-174). Every PULL spawn decision now skips
  an unmapped dir with one honest log line (noted once per mapping
  episode, so a fast poll cannot spam watch.log) and an explicit
  status-table reason: the idle spawner, the done-pull follow-up (the
  marker is still consumed and the session rotated — only the respawn is
  skipped), and the stuck/stall reclaim respawns (the reclaim kill
  stands; the respawn is what the waste loop is made of). Fail-open
  stays for the other unknowns — REST disabled or a missing/corrupt map
  file are config errors, not a per-dir verdict (the vodoravno
  2026-10-23 incident). The pmaports mapping itself (linux-phone's board
  or its own) is the operator's call; until then the watcher stays quiet
  about it. Mirrored in the bash oracle and the Go port; coverage: S07
  rewritten (skip + once-per-episode log), new S56 (Go runner) and S57
  (done-pull skip), red-first.

## 0.85.7 — 2026-12-20

- **The watcher daemon heals the per-restart prompt temp-file residue
  (LOCA-175).** LOCA-172 stopped the per-invocation leak, but every
  daemon restart still orphaned the previous run's two spawn prompt
  files. The daemon now records its prompt paths in the state dir at
  startup; the next startup — after the lock proves the previous run is
  gone — removes the recorded files, guarded to never touch a file newer
  than the current start or held open (or as cwd) by any visible process.
  Coverage: new scenario S55 (red-first, then green); read-only modes
  still create nothing, so the LOCA-172 fix is untouched.

## 0.85.6 — 2026-12-20

- **pmaports worker sessions now submit their prompt (LOCA-174).**
  claude 2.1.337 opens an untrusted folder with its trust menu
  highlighting "No, exit" — the watcher's blind Enter selected it, the
  agent died before the REPL/MCP/conv-log existed, the prompt was typed
  into the wrapper's close-read pane (whose Enter closed the pane), and
  every spawn ended in a misleading "idling at the input box" ERROR on a
  1800 s no-op backoff (~24 h, streak=47, all on pmaports — the only
  folder claude had never seen). Two fixes, mirrored in all three
  interactive paths (bash oracle, Go spawn path, Go custom-engine path):
  the trust menu is answered with Down + Enter ("Yes, I trust this
  folder"), and every submission attempt first checks the pane for the
  wrapper's "exited with code N" marker — a dead agent now gets a
  distinct diagnosis line, its pane is killed (so the next spawn can't
  attach to it), and nothing is typed into it. Coverage: new scenarios
  S51–S54 (oracle + Go binary, red-first); the parity harness pins the
  healthy path byte-identical.

## 0.85.5 — 2026-12-20

- **The /tmp prompt temp-file leak is fixed (LOCA-172).** Every `agenty
  watch` invocation resolved the spawn prompt into two temp files that
  nothing ever removed, and the parity harnesses' sandboxed runs carried
  no TMPDIR — so the files piled up in the host's real /tmp (roughly
  24,000 orphans in days, two writers: the Go binary for every
  invocation including read-only `--status`, and the bash watcher's
  mktemp fallback). Now only the modes that can spawn (`--once`, the
  daemon) resolve the prompt; `--status`, `--pause`/`--resume` and
  folder registration create nothing. The bash watcher removes its
  mktemp'd prompt files on exit. Harness fixture runs redirect TMPDIR
  into their suite, so they can no longer leak onto the host.
  Regression check: the parity harness asserts one `--status` per side
  leaves zero `tmp.*` files (red before this fix, green after).

## 0.85.4 — 2026-12-20

- **This repo's own CLAUDE.md re-cut to the fleet skeleton shape (LOCA-163,
  operator option a).** The framework's home guide still carried the full
  pre-LOCA-159 ruleset while the same process prose now reaches every worker
  session from `templates/skills/` at spawn — the duplication was drift
  waiting to happen. The file now carries only project-specifics in the
  skeleton's shape: board pins (now pinning all four task types), commands,
  code conventions, the verification gate, the deploy mechanics, git-flow
  values and ground rules; the process prose (board workflow, per-task loop
  mechanics, handoff behavior, generic test-quality rules) is no longer
  restated here — it lives in the skills. Two stale facts fixed in passing:
  the "merges stay local until LOCA-5" push rule (the Bitbucket remote
  exists) and the "Sprint 1 is the first active sprint" sprint-model note.

## 0.85.3 — 2026-12-20

- **Sessions now read a task's comment thread before judging or parking it
  (LOCA-173).** Operator answers were invisible to rotating sessions: a task
  parked Blocked, answered in the comments and moved back to Todo by the
  operator, was re-adopted, re-posted and re-parked Blocked again from the
  stale description (agenty board #163, twice). Every worker-prompt lineage
  now carries the comment-thread rule — read the thread on adoption
  (`list_task_activities`), check it before parking, never re-post an
  answered question, and treat a human's move out of Blocked as the
  operator's action: the rich templates and their work-process skills, the
  builtin fallback prompts (Go + bash oracle, byte-identical), CLAUDE.md's
  per-task loop and Blocked-lane rule, the fleet skeleton, and the paca
  adapter's tool list. A new per-source smoke check guards the rule the
  same way the design-tool, task-pick and board-reference rules are
  guarded.

## 0.85.2 — 2026-12-20

- **Smoke-suite sandbox leak fixed (LOCA-170).** `tests/smoke.sh` created
  its throwaway installer sandboxes behind a hand-maintained chain of EXIT
  traps — one per scenario — so a re-trap silently dropped the variables it
  did not list (TMPHOME7, TMPHOME8) and a reassignment orphaned the old
  directory (TMPHOME6, TMPHOME8), leaking one or more `/tmp/tmp.*`
  directories per run. Every sandbox directory is now created through
  `smoke_sandbox()`, which registers it in `SMOKE_SANDBOXES`; a single EXIT
  trap removes the whole list, so reassignment is safe and no creation site
  can be forgotten. A new suite hygiene check keeps the regression out:
  every `mktemp -d` must go through the helper, and the suite must carry
  exactly one EXIT trap.

## 0.85.1 — 2026-12-20

- **Final verification of the skills/tools alignment story (LOCA-169,
  outcome O4 of LOCA-164).** Verified end to end on the machine: a user
  workflow + skill declaring `tools:` compose with the strict pointer
  block (category → resolved tool → MCP server), labelled as `TOOL
  POINTERS` sections in `compose --sections`; swapping a category's tool
  in `tools.json` changes the next compose's resolution; the derived
  lean config carries the declared servers (stub-agent spawn argv under
  `--strict-mcp-config` points at it); a declared server registered
  nowhere warns exactly one line and the spawn proceeds; `tools check`
  annotates each resolved tool with its declaring entries. Docs state
  brought current: the README gains the spawn-alignment paragraph,
  `adapters/README.md`'s O3 note says landed, and the alignment plan's
  status line is complete. No code changes — the verification is the
  deliverable.

## 0.85.0 — 2026-12-19

- **Spawn merges declared tool servers into the MCP allowlist (LOCA-168,
  outcome O3 of the skills/tools alignment story LOCA-164).** A session
  that spawns with an MCP config now actually reaches the tools its
  workflow declares: after the effective config is chosen, each tool
  server the rotation workflows declare but the allowlist lacks is copied
  from the agent's MCP-server registration file — before the lean write —
  so the derived lean config carries the servers. A declared server
  registered nowhere produces exactly one warning line and the session
  still spawns (the fail-safe invariant untouched; the tool is simply
  unavailable — the optional-category semantics the resolver already
  has). `agenty tools check` annotates each resolved tool with the
  workflows / skills that declare it, making the alignment contract
  visible from the tools side. The alignment is Go-only: the bash oracle
  is untouched (LOCA-152 precedent), and a machine with no catalog
  deployed merges nothing silently — byte-identical lean output — so the
  parity harnesses stay green. The merged document lands in the same
  derived config location as the existing lean file: no new file location,
  no secret values in any log line.

## 0.84.0 — 2026-12-19

- **Compose injects strict tool pointers for declared tools (LOCA-167,
  outcome O2 of the skills/tools alignment story LOCA-164).** A catalog
  entry that declares a tool category which resolves to an available tool
  now contributes a strict pointer to the composed prompt: one pinned line
  per category — category → resolved tool → MCP server, declared by entry —
  anchored at the end of the declaring entry's section, so the agent
  receives the pointer instead of interpreting the prose. Each category
  appears at most once per composed text (cross-entry dedupe — first
  declaration wins; a workflow's own declarations anchor after the base
  body). A section that already carries the category's
  `{{TOOLS.<category>}}` placeholder injects nothing — no double pointer —
  which is what lets the shipped seeds adopt the metadata at zero byte
  cost (`design-tool` declares `design`, the two work-process skills
  declare `project-management`; all three stay byte-identical to the rich
  production templates). Unresolved optional categories are omitted
  silently (mirroring the render contract); a known-but-unavailable
  required category warns once on stderr without ever failing the compose —
  the spawn refusal gate still owns that failure. `agenty workflows compose
  --sections` and the panel compose preview label the pointer block as its
  own section (green-ruled in the web UI); the section walker now also
  mirrors the engine's tool-reference check.

## 0.83.0 — 2026-12-19

- **Catalog entries declare their tools — `tools:` frontmatter (LOCA-166,
  outcome O1 of the skills/tools alignment story LOCA-164).** Skills and
  workflows entries can now declare the tool categories or adapter ids they
  need with a `tools:` block list in frontmatter, parsed with the same
  strictness as `skills:` (an inline value is an error). Every declaration is
  validated against the effective categories — `~/.config/agenty/tools.json`
  when present and valid, else the shipped defaults — plus the adapters-tree
  ids; browsing-catalog ids are refused (the browse-only contract of
  `docs/TOOL-CATALOG.md` holds). An unknown reference is a compose error —
  own or inherited through `extends` — and `agenty skills validate` reports
  them one line per problem. `agenty skills show` / `agenty workflows show`
  render each declaration with its resolution status (resolved tool,
  unresolved category, missing server, unknown reference); the panel's entry
  JSON carries the declared tools (the screens do not render it yet — a
  recorded non-goal of the plan). Composed bytes are unchanged: the shipped
  seeds declare no tools yet, so the byte-identity contract
  (`Compose("worker") == templates/prompt-pull.md` and
  `worker-resume == prompt-continue.md`) holds untouched. The declarations
  are the input for the story's next outcomes — strict tool pointers in the
  composed text (LOCA-167) and the spawn MCP-allowlist merge (LOCA-168) —
  per `docs/PLAN-skills-tools-alignment.md`.

## 0.82.0 — 2026-12-19

- **Skills & workflows catalog — story plan (LOCA-164).** The framework's two
  recently built subsystems — the skills/workflows catalog (LOCA-148) and the
  pluggable tools system (LOCA-39) — get aligned. Catalog entries will declare
  their tool requirements with a new `tools:` frontmatter key (a category or
  an adapter id, validated against the effective tools.json and the adapters
  tree; catalog ids stay non-resolvable), `Compose` will inject resolved
  **strict tool pointers** (category → resolved tool → MCP server) into the
  composed text so the agent gets a concrete pointer instead of an
  interpretation, and the spawn path will reflect declared tools' MCP servers
  into the effective allowlist so `--strict-mcp-config` never blocks a tool
  the prompt declares. The byte-identity contract and the parity harnesses stay
  green — the alignment is Go-side only, the bash oracle untouched; the shipped
  seeds adopt the metadata at zero byte cost (placeholder-aware skip). Plan:
  `docs/PLAN-skills-tools-alignment.md`; outcome tasks LOCA-166–LOCA-168 plus
  the final verification task LOCA-169, all in the Skills Catalog sprint.
- **Install backups are per-process unique (LOCA-164, found by its gate run).**
  `install.sh` stamped every backup with a second-precision timestamp, so two
  install runs completing within the same wall-clock second produced identical
  backup names — and the second run's `mv`/`cp` silently overwrote the first
  run's backup (retirement data loss). The timestamp now carries the process
  id (`<ts>.<pid>`) at its single point of definition, covering all six
  backup paths (repo, rename, retire). A new deterministic smoke scenario
  freezes the clock with a `date` shim so two same-second installs must both
  keep their backups — red without the fix, green with it.

## 0.81.1 — 2026-12-19

- **Builtin fallback prompts no longer name a retired CLAUDE.md section
  (LOCA-161).** The builtin CONTINUE/PULL fallback prompts (the last-resort
  path used only when the catalog cannot compose and the legacy prompt file
  is absent) told the session to follow "the Paca Board Workflow in this
  project's CLAUDE.md" — a section name that re-aligned projects dropped at
  LOCA-159 in favor of "Board pins". Both builtins now say "the board rules
  in this project's CLAUDE.md", section-name-free so the reference resolves
  in both pre- and post-LOCA-159 project shapes. Re-worded byte-identically
  in both lineages (the Go `prompts.go` copies and the `watch.sh` oracle),
  and a new smoke section pins the wording per lineage — a stale section
  name in only one lineage fails the suite.

## 0.81.0 — 2026-12-19

- **The catalog screens become the prompt face; the legacy Agent & Prompts
  screen is retired (LOCA-158).** Operator decision (task comment
  2026-12-19): for a local framework working with files there is no need
  for a fallback to the legacy prompt files, so the Workflows screen is now
  the **prompt face** — it shows the exact bytes every fresh session's
  spawn receives, composed from the workflow and the skills attached to it,
  with each part strongly separated: the compose preview cuts the bytes
  into boxed sections (base body first, then each attached skill in order,
  each header naming the entry and its size), and the CLI prints the same
  cut with `agenty workflows compose <name> --sections`. The retired
  screen's nav entry, renderer, hub deep link and API routes are gone, and
  the product spawn chain is **compose → builtin** — the Go binary no
  longer reads `~/.config/agenty/prompt-{pull,continue}.md`. `install.sh`
  no longer seeds those files; copies a previous install left behind are
  retired with a backup (`*.bak-pre-retire-<ts>`), after the customization
  migration has preserved any edits. The templates stay in `templates/` as
  the frozen lineage anchors of the byte-identity contract, and the bash
  oracle keeps its legacy file hop as the parity harness's frozen reference
  (bash cannot compose; a fresh install never seeds the files, so the hop
  never fires on a new machine).
- **Protection made visible, with reset to factory (LOCA-158).** Shipped
  catalog seeds can never be deleted or edited in place, and the screens now
  say so: the source badge reads `shipped · protected`, an entry you
  overrode reads `overlay of <name>` and offers **Reset to factory**, and an
  entry of your own reads `yours` and offers **Delete** — on both the
  Workflows and the Skills screens. The delete endpoint already refused
  shipped-only names; the UI surfaces the same rule and the reset it
  implies (removing an overlay reveals the seed again).
- **The rotation knobs move to the Watcher screen (LOCA-158).** The two real
  policy knobs (`WATCH_ALLOW_ATTACHED_ROTATION`, `WATCH_DRY_RUN`) now live
  in a "Rotation policy" card on the Watcher screen, beside the always-on
  behaviors stated plainly, instead of the retired prompts screen; they
  write straight to watch.conf and the running watcher picks them up on its
  next pass. The ui face's Configure group is reordered Workflows → Skills
  → Settings, the catalog pair leading. Design source: doop frames 51/52.

## 0.80.0 — 2026-12-19

- **Catalog skills for the five process areas the LOCA-159 re-cut left
  uncovered (LOCA-160).** The skeleton re-cut dropped the common process
  prose that had no skill home, so five areas reached sessions only while a
  project still carried its pre-LOCA-159 CLAUDE.md. Five new skill seeds now
  carry them for the whole fleet, attached to both worker workflows and
  composed into every worker session's prompt at spawn: **context-window**
  (milestone measurements, the 150k/300k bands, compact-or-fresh hygiene),
  **test-quality** (a check must fail when the behavior it guards is broken,
  TDD red-first, hermetic and fast suites), **story-procedure** (plan doc
  first, design before implementation, outcome tasks in dependency order,
  final verification task last), **code-review-workflow** (review pass
  first, one board task per finding, dated review doc, no double-tracking)
  and **dependency-hygiene** (stable-only targets, security priority,
  breaking-change planning, deployability, the auto-class/ask-and-block
  boundary). The sections are mirrored byte-for-byte into
  `templates/prompt-pull.md` / `prompt-continue.md`, so the LOCA-157
  byte-identity contract holds, and the Go catalog seed test is re-pinned
  red-first onto the twelve-skill split. The skeleton's "Process rules live
  in the skills" enumeration lists the new areas.
- **Legacy-prompt migration: a stale seed is not a customization
  (LOCA-160 fix-forward).** The one-shot migration compared the config
  `prompt-{pull,continue}.md` against the CURRENT shipped seed; seeding never
  refreshes an existing file, so the first template evolution after seeding
  (LOCA-160's own) made an unedited config file differ from the seed — the
  migration misread it as a user customization and copied the stale prompt
  into the user workflow catalog, where it then shadowed the new seeds by
  identity (compose served the old prompt on this machine). The pristine
  test is now version-aware: a legacy file matching ANY git version of the
  seed is a stale seed and is left alone; only a file matching no version
  (a true edit) migrates. Pinned by a new smoke case (a stale-seed install
  creates no user entry).

## 0.79.0 — 2026-12-19

- **Project skeleton re-cut: the process rules live in the skills
  (LOCA-159).** `templates/CLAUDE.skeleton.md` dropped from 794 to 327
  lines. The common development process — board workflow, sprint model, task
  adoption, the per-task loop and its Done gate, handoff behavior, branch
  mechanics, verification discipline — is no longer duplicated into every
  project's CLAUDE.md; the agenty skills attached to the worker workflows
  remain the single source of truth for process rules, composed into every
  worker session's prompt at spawn (the byte-identity contract with the rich
  production templates is untouched — no skill or prompt re-cut). The
  skeleton keeps only the project-specific half the skills read: board pins
  (project ID, lane status IDs, selection order, MCP-first board access and
  the screenshot-upload flow), per-task loop values, the HANDOFF writer
  structure, commands, conventions, the project gate, git-flow values, deploy
  mechanics and the release procedure. The smoke checks were re-cut red-first
  (LOCA-7 markers plus negative guards for the retired sections; the
  maintenance checks now target the filed-task template that carries the
  policy). Docs follow the new shape (README, ROADMAP §2, DESIGN §7.5,
  PLAN-skills-catalog §3.7), and vodoravno's CLAUDE.md was migrated as the
  worked example — project specifics kept, three stale references fixed —
  with the remaining projects re-aligning on their next touch.

## 0.78.0 — 2026-12-19

- **Rich production prompt lineage reconciled into the catalog
  (LOCA-157).** The shipped catalog seeds had been cut from the *condensed*
  builtin fallbacks, so the compose path LOCA-152 introduced silently
  downgraded production worker spawns from the rich ~17 KB prompt lineage
  (`templates/prompt-pull.md` / `prompt-continue.md` — the files
  install.sh seeds as the legacy prompt files, and what sessions received
  before the catalog) to the ~7 KB builtins. This release re-cuts the seeds
  onto the rich lineage: the worker and worker-resume workflows now carry
  the session-intent paragraph as their base body plus seven ordered
  category skills (communication style, context economy, documentation
  state, operator messages, the design-tool placeholder, the mutation
  suspension, and the whole numbered-rules block per variant), and
  `agenty workflows compose worker` / `worker-resume` reproduce the rich
  templates byte-for-byte — the `{{TOOLS.*}}` placeholders render at spawn
  exactly as they did before the catalog existed. The byte-identity
  contract is re-pinned against the template files (red before, green
  after), the seven superseded condensed skills are deleted, and the plan
  and design docs drop the false premise that install.sh seeds the
  builtins. The builtins themselves are unchanged — they remain the
  degraded fallback for when the legacy prompt files are missing.

## 0.77.7 — 2026-12-19

- **Worker catalog seeds attach their category skills (LOCA-156).** An
  operator report found two things: the settings UI still presented the
  legacy prompt files as the prompt face, and the worker workflows read
  "no skills attached". The assessment showed why: the shipped seeds
  carried each builtin prompt as ONE section with no attachments — the
  category skills existed but were orphaned — and attaching them onto the
  unbroken blobs would have broken the byte-identity contract, because
  the engine joins sections with a blank line the blobs never contained.
  This release re-cuts both oracle blobs (bash watcher and Go constant,
  re-extracted together, still byte-identical) into paragraphs aligned
  with the skill spans, so the worker and worker-resume workflows now
  attach their nine ordered category skills over an empty base body —
  the PLAN-skills-catalog.md §3.2 intent, live — and the Workflows
  screen's compose preview shows the real attachments. The Agent &
  Prompts screen copy is reframed: the legacy files are the fallback
  used only when the catalog cannot compose. Follow-ups filed in the
  sprint's Todo lane: reconcile the rich production prompt lineage into
  the catalog (LOCA-157), rework or retire the Agent & Prompts screen
  (LOCA-158), and move common process rules out of project CLAUDE.md
  skeletons into skills (LOCA-159).

## 0.77.6 — 2026-12-19

- **Skills-catalog docs consistency pass (LOCA-155, story LOCA-148).** The
  final verification task for the skills-catalog story found the plan's
  documentation promise only partly landed, and closed the gap on every
  surface. The shared project skeleton — the ruleset every managed project
  is built from — gains a "Skills & workflows catalog" section: the catalog
  as the framework's prompt-composition surface, its terminal and browser
  faces, copy-on-write writes that never edit a shipped seed in place, and
  the next-spawn effect of an edit. The **naming note** lands with it and in
  README and docs/WEB-UI.md: the catalog's units are **agenty skills**,
  unrelated to the agent CLIs' native skills concept (Claude Code skills) —
  agent-native skills are a different thing, and mapping one onto the other
  is out of scope. DESIGN §7 marks its quoted prompt texts as the
  pre-catalog snapshot and retires its own consistency-pass debt, including
  a stale branch-rule bullet. The smoke suite pins the skeleton's
  naming-note markers so the note cannot silently disappear. Live
  verification of the deployed build found no behavior defect: the CLI
  compose is byte-identical to the panel's preview, and the Workflows and
  Skills screens match the doop design frames in layout and prose — the
  frame's attached-skill and user entries are hypothetical mock data
  against the seed-only catalog, which ships no attachments by design.

## 0.77.5 — 2026-12-19

- **Skills catalog Web UI — Workflows + Skills screens and API (LOCA-154,
  story LOCA-148).** The catalog gets its browser face (doop frames 47/48):
  the **Workflows** screen lists every session kind with its source badge,
  extends chain and attached skills, and previews the composed prompt
  section by section under the engine's own labels — attach, detach and
  new-workflow from the same card; the **Skills** screen pairs the catalog
  (description, used-by workflows) with a detail pane showing the body, the
  extends line, the file and where an overlay would land. On the ui face the
  pair joins the Configure group; on the panel face they are nav entries of
  their own. Behind them, eight API routes follow the panel's pattern —
  every one authenticates and JSON-guards: list / read / write / delete for
  both kinds, the compose preview (byte-identical to `agenty workflows
  compose`), and copy-on-write attach / detach. Shipped seeds stay
  read-only through the API exactly as in the CLI: a write to a shipped
  name creates the user overlay and leaves the seed byte-identical;
  deleting the overlay reveals the seed again.

## 0.77.4 — 2026-12-19

- **Skills catalog CLI — `agenty workflows` / `agenty skills` (LOCA-153,
  story LOCA-148).** The skills & workflows catalog gets its terminal face:
  `agenty workflows` (list / show / compose / new / delete / attach / detach)
  and `agenty skills` (list / show / new / delete / validate). Every read goes
  through the LOCA-149 engine — `compose` prints the exact bytes the watcher
  sends a spawn (LOCA-152), `list` shows the effective skill count per
  workflow with its inherit chain, `validate` is the engine's consistency
  report (missing references, cycles), one line per problem and exit 1 on any
  problem. Every write is copy-on-write into the user catalog
  (`~/.config/agenty/{workflows,skills}/`): attach and detach first copy a
  shipped seed into the user catalog and edit the copy, so the seeds stay
  byte-identical (hash-pinned in the suite) and an upgrade can never eat a
  user's change. The format's inherit rule (no `skills:` list = inherit the
  parent's) is handled, not tripped: attaching to an inheriting workflow
  materializes the full effective list instead of silently dropping the
  inherited skills, detaching the last inherited skill is refused with an
  explanation, and detaching to empty removes the `skills:` key and says
  inheritance resumes. `new` writes a skeleton and runs `$EDITOR` (refused
  off a terminal); `delete` removes user entries only. Verified by seven
  pinned Go tests plus a smoke.sh section that runs the real binary under
  `env -i` against a fixture catalog; README and DESIGN.md §20 document the
  commands and the rules.

## 0.77.3 — 2026-12-19

- **Skills catalog — watcher integration: prompts composed at spawn, with a
  fail-safe fallback chain (LOCA-152, story LOCA-148).** The rotation
  watcher and the panel's steering face now resolve the worker /
  worker-resume prompts from the skills catalog: at startup (and on the
  first steer) each workflow is composed and the text written into the
  prompt file the spawn machinery already consumes — the transport is
  untouched, and the shipped seeds compose byte-identically to the builtins
  (LOCA-150 contract), so both parity harnesses stay green. The fallback is
  explicit — compose → the legacy prompt file (`~/.config/agenty/
  prompt-*.md`) → the builtin — and every fallback drops one warning line
  into the watch log; an empty prompt never reaches a session on any branch
  (pinned by a hermetic matrix test). Warning lines are gated on a catalog
  directory existing on disk, so sandboxes without one (the parity
  harnesses) stay in silent legacy mode and their byte-compared watch.logs
  cannot drift. Custom watchers gain `PROMPT=workflow:<name>` alongside
  `PROMPT=<path>`: the reference survives validation verbatim, composes at
  spawn (fresh per spawn — catalog edits take effect without a restart),
  and a failed or empty compose refuses the spawn (logged, retried on the
  existing pacing) rather than sending nothing. The bash oracle is not
  touched. Seven pinned tests plus a new smoke.sh section guard the chain;
  README "How the work flows" and DESIGN.md §7 carry a dated note.

## 0.77.2 — 2026-12-19

- **Skills & workflows catalog — install seeding + one-shot legacy prompt
  migration (LOCA-151).** The catalog is now part of the deploy:
  `install.sh` refreshes the shipped seed catalogs into the share tree
  (`~/.local/share/agenty/{workflows,skills}/`, the same tree-refresher
  idiom as adapters/agents), creates the empty user catalog dirs
  (`~/.config/agenty/{workflows,skills}/`), and migrates a *customized*
  legacy `prompt-{pull,continue}.md` into the user workflow catalog as that
  workflow's base body — exactly once, gated on "legacy differs from the
  shipped seed AND no user workflow entry exists yet", so a pristine legacy
  file is left alone and no copy ever repeats over a later user edit.
  `uninstall.sh` removes only the share-tree catalog dirs (the user catalog
  is machine config and stays). Pinned end to end by the new sandboxed
  installer section in `tests/smoke.sh` (both migration paths + re-run
  idempotence).

## 0.77.1 — 2026-12-19

- **Skills & workflows catalog — shipped seeds (LOCA-150).** The two
  monolithic builtin prompts are split into the shipped catalog:
  `templates/workflows/{single,worker,worker-resume,maintenance}.md` plus
  `templates/skills/` — category skills extracted mechanically from the
  prompt sections (spans byte-identical in both blobs become one shared
  skill; spans that differ stay separate — byte-identity first, DRY
  second). Core contract pinned by `TestSkillsSeeds*` and the
  "skills catalog seeds" smoke section: `Compose("worker")` ==
  `builtinPullPrompt` and `Compose("worker-resume")` ==
  `builtinContinuePrompt` byte for byte (each worker ships its blob as one
  section — the engine joins sections with a blank line and the blobs have
  no newlines), every seed passes `Validate()`, `single`/`maintenance`
  compose to the empty string, and the skill spans are pinned lossless
  against the builtins. `prompts.go` stays untouched as the parity oracle;
  nothing spawns from the seeds yet — install seeding is LOCA-151, the
  watcher integration LOCA-152.

## 0.77.0 — 2026-12-19

- **Skills & workflows catalog — engine (LOCA-149).** The catalog engine the
  whole feature sits on lands in `go/cmd/agenty/catalog_skills.go`: markdown
  entries with optional frontmatter (`name` / `extends` / `description` /
  `skills` plus a plain-text prompt body), user-catalog-first / shipped-seed-
  second lookup (a same-named user entry overrides the shipped one;
  `AGENTY_WORKFLOWS_DIR` / `AGENTY_SKILLS_DIR` override the user dirs),
  `extends:` chains with cycle detection, ordered skill attachment with
  parent-list inheritance, `Compose()` resolving a workflow to the single
  plain-text prompt the agent receives, and `Validate()` for missing
  references and cycles. The engine is pure — no tmux, no network — so it is
  unit-tested in isolation and pinned by the "skills catalog engine" section
  of `tests/smoke.sh`. Shipped seeds, install seeding, watcher integration,
  the CLI and the web UI land in LOCA-150 → 154 (plan
  `docs/PLAN-skills-catalog.md`).

## 0.76.0 — 2026-12-19

- **Skills & workflows catalog — story plan (LOCA-148).** The framework's two
  monolithic session prompts (pull / continue) become a catalog of markdown
  files: **workflow types** (`single`, `worker`, `worker-resume`,
  `maintenance`) each defined as a plain-text base body plus attached
  **skills**, extendable and overridable by reference so users compose new
  session kinds without duplicating content; shipped seeds deploy to the share
  tree, user entries live in the config dir and never get clobbered by
  upgrades; management lands on both the CLI (`agenty skills` /
  `agenty workflows`) and the web UI (Workflows + Skills screens). The core
  contract: the composed prompt stays byte-identical to today's builtins, so
  existing behavior is preserved 100% while the rules move into the new
  mechanism. Plan: `docs/PLAN-skills-catalog.md`; doop design: canvas
  MgQy45lKWS, page "Skills catalog (LOCA-148)" (frames 47–49); outcome tasks
  LOCA-149–LOCA-154 plus the final verification task LOCA-155, all in the
  Skills Catalog sprint.

## 0.75.0 — 2026-12-18

- **The maintenance watcher choreographs stack migrations as ONE piece of
  work — LOCA-146, component 4 of the LOCA-138 autonomy boundary.** The stack
  signals LOCA-145 holds (coordinates whose newer stables are all
  cross-major) are grouped into **stack families** — Spring Boot, Hibernate
  ORM, Jackson (gradle group-ids), `@angular` (npm scope) — and each family
  files ONE migration main task: `stack(<eco>): <name> <A> → <B> migration`,
  at breaking importance, straight in the Todo lane, carrying the planning
  step (impact analysis + migration plan + rollback path), the approval gate
  (one approval per migration — framework-level decisions concentrate into
  one stack-migration plan) and the plan-document reference. Each coordinate
  becomes a **linked dependent** (`parent_task_id` = the main) whose first
  line is the WAITING-ON gate: do not start until the migration plan is
  approved and merged; it closes with the main.
- **A stack migration is never silently dropped.** A coordinate matching no
  rule names its own family (gradle: the group-id; npm scoped: the scope;
  pip: the package name). `MAINT_STACKS` in `maintenance.conf`
  (`"prefix|Family Name"` entries) is checked first and overrides the
  built-ins; the same family name **merges** several groups into one family.
- **Dedupe rides the main only.** The family fingerprint
  (`MAINT-FP: maint:<base>:stack:<eco>:<name>`) lives on the main: a re-scan
  with the main open comments on it (naming the current coordinates); a Done
  main is closed history — the family re-files fresh and the old linked set
  stays behind as history. The report mirrors the families
  (`## Stack families`), and the board phase covers the union of finding
  bases and family bases — a project whose only output is a stack signal
  still reaches the board.
- **Verification**: `tests/watcher.sh` **M27** (the family core: one main per
  family with the planning / approval / plan-document markers at breaking
  importance in Todo, plus linked dependents carrying the parent and the
  WAITING-ON line), **M28** (re-scan with the main open → one comment, zero
  new tasks; Done main → fresh re-file) and **M29** (the `MAINT_STACKS`
  override merges groups; a single-coordinate family still files; an
  unmatched coordinate self-names). **M25** evolved with this revision (its
  signals now materialize as family mains + linked dependents). Docs:
  `watchers/maintenance/README.md` §LOCA-146 revision.

## 0.74.0 — 2026-12-18

- **The maintenance watcher files compatible-line upgrade targets — LOCA-145,
  component 3 of the LOCA-138 autonomy boundary** (operator rule: upgrades
  land on "the last stable version compatible with the current main stack").
  Every currency finding's target now resolves to the **highest stable
  version within the current major line** instead of the registry's newest
  stable: gradle reads Maven Central `maven-metadata.xml` per coordinate,
  npm reads `npm view <pkg> versions --json`, pip reads the PyPI JSON API.
  Pre-releases never win the selection (the LOCA-121 stable-only rule
  applies to the full list too), and LTS/security findings are untouched —
  their targets are not registry versions. On the first real run's 58
  findings this is structural: jackson stays on 2.x, junit-platform on 1.x,
  Spring Boot starters on the current line — routine minors a worker lands
  autonomously instead of cross-major noise that floods the Todo lane.
- **Cross-major-only coordinates become stack signals.** When no stable newer
  than the installed version exists within the line and every newer stable is
  cross-major, the coordinate files **no per-coordinate task** — it is logged
  and held as an internal stack signal (`STACK_SIGNALS`, listed in the report
  mirror) that LOCA-146's choreography groups into ONE stack-migration main
  task with linked dependents. A simply-current coordinate produces nothing.
- **Unknown never drops — the conservative fallback.** A version-list fetch
  failure (or an unusable current version) keeps the registry target exactly
  as reported — the pre-LOCA-145 shape, the LOCA-143 discipline. The
  fallback is logged, never emits a stack signal, and never aborts the pass;
  a transient registry outage cannot silently empty an hour's findings.
- **The registries are tunables**: `MAINT_MAVEN_BASE` / `MAINT_PYPI_BASE` in
  `maintenance.conf` (mirrors, or a `file://` fixture tree — how the suite
  stubs them hermetically; no test touches the live network).
- **Verification**: `tests/watcher.sh` **M24** (within-line selection in all
  three ecosystems, pre-releases never selected, controls keep filing),
  **M25** (cross-major-only → no task + logged signal; dry-run stays
  write-free) and **M26** (fetch failure → registry target kept, no signals,
  pass completes); the suite stub's npm gained the `view` branch. Existing
  checks M02/M04/M06/M19 stay green on the fallback path by design. Docs:
  `watchers/maintenance/README.md` §LOCA-145 revision.

## 0.73.2 — 2026-12-18

- **The maintenance gradle dump is Gradle 9-compatible — LOCA-143's phantom
  suppression now actually works in production** (LOCA-143 follow-up): the
  first version of the resolved-version dump read `d.module.version` and
  walked only `compileClasspath`/`runtimeClasspath`. On Gradle 9 — which
  every live target runs — both were wrong: `ResolvedDependency.module` is
  an internal type whose `.group/.name/.version` are not Groovy-accessible,
  so the per-configuration catch swallowed the exception and wrote an
  **empty-but-valid** dump the watcher read as "nothing to cross-check";
  and the value-screener phantom is a `testImplementation` dependency no
  main-configurations dump could ever see. A live dry-run against
  value-screener caught the phantom surviving the deployed 0.73.1. The
  fixed dump walks **every resolvable configuration** and the **full
  dependency graph** (children, depth-capped), and extracts coordinates
  through a fallback chain proven on Gradle 8 and 9. An empty dump is now
  **logged** (`resolved-version dump EMPTY`) so the silent-empty state can
  never ship unnoticed again. Verified: a value-screener dry-run now logs
  `dropped phantom finding: io.micrometer:micrometer-observation — actual
  resolution 1.18.1 already meets target 1.18.1` and the project's gradle
  findings go to zero.

## 0.73.1 — 2026-12-18

- **The maintenance watcher no longer re-files phantom gradle findings**
  (LOCA-143): the versions-plugin's own resolution does not apply a platform
  BOM's constraints, so a versionless dependency managed by e.g. Spring
  Boot's dependency-management plugin reported a stale "current"
  (value-screener's `io.micrometer:micrometer-observation` at 1.18.0 while
  the real resolution had been 1.18.1 since SCRE-639) and every pass
  regenerated the same "update available" task — a churn loop of 6 filings
  in under 48 hours, each closed with zero real work done. The watcher's
  init script now dumps the build's **actual resolved versions**
  (`build/maint-resolved.json`, BOM constraints applied) alongside the
  report, and `scan_gradle` drops a currency finding whose real resolution
  already meets the target (new `ver_ge()`: dot-separated numeric segment
  compare). Unknown never drops — a missing dump or an absent coordinate
  keeps the finding exactly as reported (the pre-LOCA-143 shape); the
  LOCA-141 dedupe / fail-closed behavior and the LTS/security findings are
  untouched. Covered by hermetic **M23**; documented in
  `watchers/maintenance/README.md`.

## 0.73.0 — 2026-12-18

- **The maintenance autonomy boundary lands in the skeleton and the
  filed-task template** (LOCA-144, outcome 1 of the LOCA-138 story): the
  operator-approved boundary from `docs/PLAN-maint-autonomy-boundary.md`
  now travels with every worker-facing surface, so a worker classifies from
  the task text alone. A change is **auto class — no operator gate** when
  it is fully exercised by the project's gate suite, verified locally
  before the production merge, revertible with git alone and carries no
  license change — implemented, verified, merged and reported
  asynchronously (task comment + spark-mail). Everything else is **ask and
  block** (park in Blocked with a specific question): framework-level
  majors — now DEFINED as the application framework and build stack
  (Spring Boot, the Gradle plugin, Hibernate ORM, the JDK/Node LTS line;
  majors of ordinary libraries are not framework-level) —
  production-incompatibility risk, pre-release-only targets, credentials or
  external input. Framework-level decisions concentrate into one
  stack-migration plan per stack — one operator approval per migration.
  The skeleton's undefined "framework-level majors additionally await
  operator review" sentence is replaced; every maintenance task the watcher
  files carries an "Autonomy boundary (LOCA-144)" line and its BREAKING line
  carries the defined boundary; the maintenance watcher README reflects the
  new rule. New checks: M22 (tests/watcher.sh — the boundary rides every
  filed task; the BREAKING line carries the definition) and a rule-presence
  marker block in tests/smoke.sh guarded per source (skeleton + task
  template — a boundary landing in only one still fails). Stable-only,
  self-containment and workflow lines unchanged.

## 0.72.3 — 2026-12-18

- **Plan: the maintenance autonomy boundary** (LOCA-138, story): the plan
  document `docs/PLAN-maint-autonomy-boundary.md` records the operator-approved
  boundary for maintenance watchers — a change is **auto** (no operator gate)
  when it is gate-green, locally verified before the production merge, git-
  revertible with no production-state surgery and no license change; everything
  else (framework-level majors — defined as the application framework and build
  stack — production-incompatibility risk, pre-release-only targets, credentials
  or external input) blocks with a specific question, with framework-level
  decisions concentrated into one stack-migration plan per stack. The story is
  broken into outcome tasks LOCA-144 (boundary in the skeleton + filed-task
  template), LOCA-145 (compatible-line upgrade targets), LOCA-146 (stack
  upgrades as one main task with linked dependents) and the verification task
  LOCA-147.

## 0.72.2 — 2026-12-18

- **The maintenance watcher fails closed and runs one pass at a time**
  (LOCA-141): the dedupe read of the maintenance sprint substituted an empty
  set when the board read failed, then proceeded to create — filing the
  2026-12-18 hourly duplicate pile-up. It now skips creation for that project
  this pass and logs it, the same "unknown ≠ empty" rule the activation gate
  already honors. A `flock` on `.pass.lock` serializes the timer pass and any
  manual run, so two passes can never dedupe against the same stale set, and
  the matched task id is logged on every dedupe hit for auditability. Covered
  by M20 (a simulated read failure creates nothing) and M21 (a concurrent
  pass blocks on the lock).

## 0.72.1 — 2026-12-18

- **The maintenance watcher's stable-only filter knows Maven's CR channel**
  (LOCA-140): `is_prerelease()` missed `cr` in its dot-separated and PEP 440
  glued marker lists, so a target like `8.0.0.CR3` passed as stable — the
  vodoravno hibernate-jcache coordinate survived the LOCA-121 filter and was
  re-commented into a worker session hourly. `cr` now joins both lists (the
  hyphen form already had it), M19 covers the shape end to end and on the
  function itself, and the maintenance README documents the form.

## 0.72.0 — 2026-12-18

- **The web ui runs in the background** (LOCA-139): `agenty ui -d`
  (`--detach`) starts the server as a detached child of the binary — it
  survives a dropped ssh connection — and journals to
  `~/.local/state/agenty/ui/ui.log` with a pid record beside it. Starting
  again while one runs is a no-op that confirms the running session;
  `agenty ui stop` stops it or reports that none is running (a stale
  record is cleaned up, and a pid the kernel reused is never signalled).
  The foreground path is unchanged. Pinned by the ui behaviour suite
  (tests/ui.sh) and Go unit tests for the record and flag parse.

## 0.71.3 — 2026-12-18

- **The web ui no longer hands out the machine username** (LOCA-137):
  the login form was prefilled with the machine account name through a
  server-side `value`, and the same name sat in the hidden app scaffold
  (`<user> @ <host>` sidebar line) — the shell document is served to
  unauthenticated visitors, so anyone who could reach the page learned
  the username without signing in. The username is now absent from the
  served document entirely: the login form carries no prefill (the user
  types it), and the signed-in sidebar takes the name from the
  authenticated `/api/session` probe, keeping its `<user> @ <host>`
  shape from the body's `data-hostname` attribute. Pinned by a
  render-level Go test for both faces and two static smoke checks on
  the template source.

## 0.71.2 — 2026-12-18

- **Sessions screen fits a phone** (LOCA-136): at 390px the screen panned
  sideways — 606px of document, the meta line cut mid-word, the pinned
  composer wider than the viewport. The 1100px collapse set the sessions
  grid to a bare `1fr`, and a `1fr` track's automatic minimum is
  min-content: the detail column's widest unbreakable token (tmux tail
  lines, marker paths, tool-chip summaries) set the column width, and
  nothing inside clipped or scrolled. The collapse is now
  `minmax(0, 1fr)` with `min-width: 0` on the grid children, and the
  long-line containers keep their wide content in their own box: the
  terminal tail scrolls (`overflow-x`), decision-trace rows and marker
  values wrap (`overflow-wrap: anywhere`), tool chips shrink into their
  ellipsis. Verified live at 360/390/412px (document width equals the
  viewport, drawer nav and sticky composer intact) and unchanged on
  desktop; six static smoke checks pin the mechanism.

## 0.71.1 — 2026-12-18

- **Operator messages stop re-injecting mid-turn** (LOCA-135): the live
  watch.log showed the drain re-sending the same queued message every
  ~90 s, each pass logging a false "the REPL is idle" verdict. Root
  cause: the ready footer ("bypass permissions on · shift+tab to cycle")
  is persistent chrome — claude shows it mid-turn too — so the drain's
  mid-turn gate could not see that a turn was running, the verify's
  busy-REPL guard never fired on the same blind spot, and nothing
  rate-limited the retries. The drain now gates on the TRUE busy signal
  (new `busy-pattern` meta key — "esc to interrupt" in the shipped
  claude-code adapter — plus the existing `idle-markers`), records every
  injection attempt ON the message (`attempts` + `last_attempt`, which
  survives a watcher restart) and rate-limits redelivery to one attempt
  per `WATCH_MSG_REDELIVER_MIN` seconds per message (default 300), the
  verify's conversation-log read is bounded to the last MiB per file per
  pass (a multi-MB log once stalled a whole pass ~90 s), and the
  "not confirmed" audit line names what was observed instead of the
  false idle claim. Watcher suite S49/S50 reproduce the flood and pin
  the fix end to end; the drain rules also carry Go unit pins
  (TestMsgDrain135*).

## 0.71.0 — 2026-12-18

- **Mid-turn operator messages: the watcher-tick inbox drain** (LOCA-133):
  a message the operator posts while a session is mid-turn now finds its
  way in without a rotation. The watcher's own tick drains the
  operator-message inbox (LOCA-131): when the session sits at its idle
  REPL footer — watcher-owned, not attached to by a human, no gentle
  timer armed — the oldest `queued` message is injected through the
  chunked send, wrapped in the marker protocol `[operator message — read
  and keep in mind] … [/operator message]`, and verified with the
  conversation-log freshness check (the spawn verify's machinery, the
  busy-REPL guard included). Confirmed deliveries are stamped
  `delivered` + RFC3339 atomically; an unconfirmed delivery is never
  stamped — the message stays queued for the next pass. Every step
  audits to watch.log before it acts, and the pull/continue prompts
  carry the matching standing-guidance sentence (all six sources,
  bash/Go byte parity enforced), so a message that lands between turns
  shapes the work it interrupts. Watcher suite S45–S48 cover the four
  truths: idle delivery, mid-turn no-op, busy-REPL guard,
  unconfirmed-stays-queued.

## 0.70.0 — 2026-12-18

- **Session chat, part 3: the chat-style transcript UI** (LOCA-132): the
  Sessions screen's detail pane now renders the agent's own conversation
  log as a live chat (doop frames 43–46): operator turns as accent cards,
  assistant text as the stream, tool calls as chips whose dot and state
  follow the reader's done / failed / running truth, and framework and
  system notices as hairline banners interleaved in time order. It polls
  the LOCA-131 transcript route on the ~2 s rhythm and dedupes by stable
  event id; auto-scroll yields the moment the operator scrolls up and a
  jump-to-latest button resumes following. The raw pane tail is never
  lost — a "Raw terminal" toggle shows it (with its own way back), and in
  a capability gap it is the only conversation view, with an honest note
  naming the gap. Below the stream, the composer posts to the message
  route and shows the inbox's queued / delivered stamps with one plain
  line about where the words land (queued for the turn boundary while a
  tool runs, at the next idle boundary otherwise). A page reload replays
  the tab's cached events: the reader's cursor is server-side state and
  `since` is advisory, so a reloaded tab would otherwise watch an empty
  stream while the conversation lives on.

## 0.69.0 — 2026-12-18

- **Session chat, part 2: the transcript + message API** (LOCA-131): the
  monitoring UI gained the three routes that carry a session's
  conversation. `GET /api/ui/transcript/<project>` answers with the
  transcript reader's incremental event batch (only what is new since the
  last poll, plus the cursor to send back), the session's liveness flag,
  and an honest capability gap when no conversation log is available —
  the gap is announced in watch.log exactly once per project+session.
  `GET`/`POST /api/ui/message/<project>` expose the operator-message
  inbox: one JSON file per message under
  `~/.local/state/agenty/messages/<escaped project path>/`, written
  atomically and audited **before** the file exists (`message: queued by
  <user> (ui) — <first line>`); the watcher's drain (LOCA-133) stamps
  each message `delivered` when it reaches the session. Empty, oversized
  and malformed messages are refused with 400, non-JSON writes with 415.
  The chat screen that renders these routes is LOCA-132.

## 0.68.0 — 2026-12-18

- **Session chat, part 1: the transcript reader** (LOCA-130): the watcher
  can now read the agent's own conversation log and turn it into a clean
  chat event stream — operator turns, assistant text, tool calls (name,
  one-line input summary, running/done/failed status), tool results and
  system notices, each timestamped. It tails each project's log from a
  byte cursor, so a poll returns only what is new; a half-written last line
  is skipped, never fatal, and a rotated or truncated log file restarts
  cleanly. An adapter that keeps its history outside a conversation log
  (opencode) reports an honest capability gap instead of faking events —
  the fallback decision in the UI keys off it. Backend only: the API
  routes and the chat UI are the next outcome tasks of the story.

## 0.67.2 — 2026-12-18

- **The session chat story is planned and designed** (LOCA-129): the story
  that turns the Sessions screen's plain pane-tail text into a chat
  experience lands as a plan and a doop design before any code. The plan
  (`docs/PLAN-session-chat-ui.md`) breaks the feature into four outcomes —
  a transcript reader over the agent's own conversation log (the adapters
  already declare `conv-log-dir`), a streaming + message API on the
  monitoring mux, the stylized transcript UI, and the mid-turn message
  pipeline (marker inbox, turn-boundary delivery, prompt-level instruction)
  — plus a final verification task. The design lives on doop canvas
  `MgQy45lKWS`, page "Session chat (LOCA-129)": frames 43 (desktop
  transcript view), 44 (mid-turn injection states), 45 (phone) and 46
  (honest fallback for adapters with no conversation log). No code changed;
  the outcome tasks sit in the Web UI sprint's Todo lane.

## 0.67.1 — 2026-12-17

- **Docs: the notifications story is recorded as shipped** (LOCA-128): the
  story's end-to-end verification found the docs had drifted from the
  running system — `docs/ROADMAP.md` §7 still listed the four outcomes as
  remaining after all of them had landed, the plan's status line still
  read "planned", and the README never mentioned the feature. The roadmap
  entry now tells the story end to end (stream, settings screen, browser
  channel, email channel, verification), the plan records the ship, and
  the README gains a Notifications section (one event stream, two
  delivery channels, one filter). `docs/WEB-UI.md` and `docs/DESIGN.md`
  §18 were checked against the deployed behavior and needed only a header
  credit. No code changed.

## 0.67.0 — 2026-12-17

- **The email notification channel is live** (LOCA-127): the notifications
  story's second delivery channel ships — every event on the stream gets an
  SMTP delivery attempt when the channel is enabled and the kind passes the
  shared filter, so browser and mail differ only in transport. The sender is
  `net/smtp` with STARTTLS or implicit TLS and bounded deadlines (10 s dial,
  30 s conversation — a dead mail host can never stall a watcher decision);
  TLS is required unless `security=none` is explicit, and a server that does
  not offer STARTTLS fails the send rather than silently downgrading to
  cleartext. The password lives only in the 0600 `notify.conf` (the
  template's placeholders read as unset), is never echoed, logged or carried
  in a message body, and the sink-side checks pin that. Every send —
  automatic or the screen's test mail — leaves one audit line in
  `watch.log`'s steering format (`notify: email <kind> → N recipients`, or
  `FAILED: <reason>`), and the hook is failure-isolated: a broken mail path
  never turns a successful stream append into a failed decision. The new
  `POST /api/notify/test` face powers the Notifications screen's test mail:
  200 with the recipient count, 400 naming the knob that is still a
  placeholder, 502 with the SMTP reason — never a silent drop — and
  deliberately not gated by the enabled knob or the filter (verify before
  switching on). Checks: `tests/notify.sh` drives a python SMTP sink on
  loopback (no-downgrade refusal, plaintext / STARTTLS / implicit-TLS
  deliveries, refused connection, automatic delivery with filter and enabled
  gating, credential-hygiene scan); `go test -run Notify` pins the parser,
  message building (including header-injection refusals) and the transport
  against an in-process fake SMTP server.

## 0.66.0 — 2026-12-17

- **The browser notification channel is live** (LOCA-126): the notifications
  story's second layer ships — while a web UI tab is open, filtered events
  arrive as real notifications. A service worker is served at `/sw.js` (root
  scope, so a notification click can reach every screen, `/` included); the
  signed-in page polls the event stream through `/api/notify/events`, applies
  the shared filter list, and messages the worker to show each new event as
  "agenty · <kind label>" — the body names the project and the task and says
  where to look, and a click opens the screen the event came from (a Blocked
  task on Activity, an engine event on the Dashboard, a reclaimed session on
  Sessions). The card restates the four permission states (doop frame 41):
  permission is asked for on the "Enable notifications" press alone — never
  on page load — querying first and raising the browser's dialog only from
  `prompt`; a refusal is explained, not nagged, and an unsupported browser
  or a cleartext origin disables the button with the reason. The new
  `GET /api/notify/browser` face reports the origin truth (a secure context:
  loopback or TLS, with a stated reason otherwise), the enabled knob and the
  effective kinds the tab delivers (empty filter = every kind); the test
  button now fires a real sample notification. Delivery baselines on the
  stream's newest event when armed, so a reload never replays history, and
  the screen keeps stating its honest scope: in-tab delivery, not Web Push —
  a closed tab means the event waits in `events.log`. Checks: `tests/ui.sh`
  pins the worker route on both faces, the permission face (auth'd,
  loopback-supported, cleartext-unsupported, filter-governed) and the served
  app's single-ask invariant; `go test -run Notify` pins the filter parse.

## 0.65.0 — 2026-12-17

- **A Notifications settings screen — the second layer of framework
  notifications** (LOCA-125): the panel and web UI gain a **Notifications**
  screen (doop frame 40) where the two delivery channels and the filter
  they share live. The **browser** card shows the permission state this
  browser allows for the origin and offers the one press that asks for it
  (nothing is requested on page load); the **email** card carries the SMTP
  host, port, security, from, recipient chips and a write-only password;
  the **filter** list is one set of event kinds both channels read, with
  each row badged by the most serious severity it covers. It reads and
  writes `~/.config/agenty/notify.conf` through the existing
  `/api/config/notify` API — the same line-preserving writer as every conf
  face (comments and untouched keys survive, a no-op re-save rewrites
  nothing) and the same write-only password semantics (masked on every
  read, the `********` sentinel keeps the stored value, never echoed, never
  logged). On the panel face it is a nav entry of its own; on the ui face
  it hangs off the Settings hub. The General screen's old read-only
  Notifications card — the one pointing at a user-level mail utility
  outside the framework — is replaced by a link to this screen. Honest
  scope, stated on the screen: browser delivery needs an open tab (in-tab,
  not Web Push), and the two test buttons say "not configured yet" until
  their delivery channels land (LOCA-126 browser, LOCA-127 email). Plan:
  `docs/PLAN-notifications.md`; design: `docs/DESIGN.md` §18; access guide:
  `docs/WEB-UI.md`; tests: `tests/ui.sh`.

## 0.64.0 — 2026-12-17

- **The machine keeps an event stream — the first layer of framework
  notifications** (LOCA-124): notable events — tasks autoparked into
  Blocked, exhausted queues, sessions reclaimed from stalls, engine
  up/down flips, watcher spawn failures, failed deploys — are appended
  as single JSON lines to `~/.local/state/agenty/events.log`, nine
  kinds with fixed severities and the same eight fields on every line.
  The stream rotates at 1 MiB into one backup, grows only on machines
  that opted in (`~/.config/agenty/notify.conf`, seeded from a
  placeholder-only template at mode 0600 and never overwritten), and a
  failing emitter never fails the decision around it — every call site
  drops its error after the decision already happened. New CLI
  `agenty notify emit|tail|kinds`; the panel and web UI gain an events
  tail and a knobs API for the config (the SMTP password masks on every
  read, and sending the mask back keeps the stored value).
  `install.sh` seeds the config and reports its own failures into the
  stream. The delivery channels (browser, SMTP) and the settings screen
  build on this — LOCA-125…127. Plan: `docs/PLAN-notifications.md`;
  runtime design: `docs/DESIGN.md` §18; tests: `tests/notify.sh`.

## 0.63.9 — 2026-12-17

- **Plan for framework-level notifications** (LOCA-123): the story behind
  hearing about important events without watching for them — one event
  stream (`~/.local/state/agenty/events.log`, one JSON line per notable
  event), two channels (in-tab browser notifications the operator opts into,
  and SMTP mail to named recipients), and one settings screen that controls
  both from a shared filter list. The breakdown is outcome tasks LOCA-124…127
  with the verification task LOCA-128 behind them. Plan:
  `docs/PLAN-notifications.md`; design: doop canvas "agenty — settings
  panel", page "Notifications (LOCA-123)" (frames 40–42).

## 0.63.8 — 2026-12-17

- **The web UI renders on phones** (LOCA-122): an operator opened the UI on
  a phone and got the desktop shell crushed into the viewport — the fixed
  240px sidebar ate sixty percent of the width and the screen beside it was
  clipped mid-heading. The shell now answers the phone: below 900px the
  sidebar leaves the flow and becomes a drawer that a topbar menu button
  slides in over a tap-to-close scrim (doop frames 38/39 on the design
  canvas), the screen takes the full width, and below 640px the stat cards
  stack into a single column so their long notes keep one reading lane.
  Wide tables swipe inside their card; desktop above 900px is unchanged.

## 0.63.7 — 2026-12-17

- **The config seeds catch up with the live linux-phone onboarding**
  (LOCA-120): linux-phone was added to the live config on 2026-12-15
  (operator request; OnePlus 6T → Nura project, Paca board LNXPH), but the
  repo seeds — the source of truth for what a fresh install reproduces —
  never carried the entry. `templates/watch.conf.example` now registers it
  in `WATCH_SCAN_DIRS` (template `$HOME/work/...` form, house style; same
  directory as the live conf's absolute-path entry) and gives it
  `linux-phone=9` in `WATCH_PRIORITY`, matching the live conf;
  `config/paca-projects.json` maps it to its board id, byte-identical to
  the live map. Before this, a fresh machine or a config restore could not
  reproduce the Dec-15 onboarding: linux-phone would have had no
  scan-dir registration for rotation and no board mapping. New hermetic
  smoke checks read the copy-mode sandbox's seeded config and prove the
  scan-dir registration, priority, board-map entry and JSON validity carry
  linux-phone (red before the fix, green after). Config only — no watcher
  code; the maintenance-side seed already carried an inert linux-phone
  entry (LOCA-117), so the board map and `MAINT_TARGETS` stay consistent
  with the coverage guard (LOCA-47).

## 0.63.6 — 2026-12-17

- **The maintenance watcher files stable upgrade targets only** (LOCA-121,
  operator ruling on vodoravno VODO-584): upgrade targets are resolved to
  stable releases in every scanned ecosystem (gradle / npm / pip). A currency
  finding whose target is a pre-release — `rc`, `alpha`, `beta`, `-M`,
  `-SNAPSHOT`, `dev`, `preview`, `canary`, `next`, `nightly`, `ea`, PEP 440
  glued (`1.0rc1`) or dot-separated (`2024.1.dev1`) forms, or a bare numeric
  semver suffix (`1.2.3-0`) — is dropped in `add_finding`, the single funnel
  every scanner writes through, and logged for auditability. Stable
  platform/classifier suffixes pass through (`-jre`, `-android`,
  `-redhat-1`, `.Final`, `.post1`). The trigger was real: Maven Central
  reports `jackson-annotations` `3.0-rc5` as both `<latest>` and `<release>`
  (the 3.0 line was never finalized), so a pass filed a finding proposing an
  rc for a security-critical coordinate. If no stable newer version exists,
  no finding is filed; the MAINT-FP dedupe handles repeats when a stable
  later appears. The policy travels with every filed currency task and is
  documented in the shared skeleton prompt and the maintenance design doc.
  New hermetic scenario M19 covers all three ecosystems (red before the
  fix, green after), plus smoke checks for the documentation surfaces.

## 0.63.5 — 2026-12-17

- **The no-op backoff can no longer overflow int64** (LOCA-118): the no-op
  retry backoff computed `SpawnCooldown * 2^(streak-1)` with no bound on the
  streak. At high streaks the 64-bit product overflows and wraps negative;
  the `> SpawnBackoffMax` clamp does not catch a negative, so `backoff_until`
  landed in the past — the backoff silently did not apply, and the
  no-op protection disabled itself exactly when it was most needed. Real
  evidence on this box: zasmeni has carried `noop_streak=61` since Oct 28,
  and that day's pass logged "backoff -5764607523034234880s". Both engines
  now bound the doublings at `SpawnBackoffMax` — above that point the clamp
  makes every further streak equivalent anyway — with an identical loop, so
  the parity harnesses stay byte-for-byte green. New hermetic check S44
  drives the bash oracle and the Go daemon with streak 61 and requires
  exactly the capped value into the future, never a negative.

## 0.63.4 — 2026-12-17

- **The maintenance seed now covers linux-phone** (LOCA-117): linux-phone
  joined the live board map on 2026-12-15 (LNXPH), but the seed template
  carried no `MAINT_TARGETS` entry for it — the coverage guard (LOCA-47)
  flagged the drift on every pass and the project was silently skipped by
  every maintenance scan. Its real stack — shell scripts, a vendored
  postmarketOS pmaports checkout, vendored adb/fastboot binaries — has no
  package-manager manifest anywhere, so the honest entry is the inert
  `none` ecosystem. The entry now lives in the seed template and in this
  box's live conf, and a new hermetic smoke check fails if the entry goes
  missing or names an ecosystem the scanners cannot handle.

## 0.63.3 — 2026-12-17

- **The maintenance watcher's engine resolver honors the instance key**
  (LOCA-115): the bash resolver mirror predated the `instance` key
  (LOCA-106) — under `"instance": "harness"` it resolved the selected
  catalog endpoint anyway. On a subscription machine that endpoint is
  plausibly dead, so the idle gate probed it, the unreachable probe read as
  fail-safe BUSY, and maintenance starved forever (or an unrelated live
  engine's load gated the subscription's sessions). The resolver now
  short-circuits under harness to a no-engine result — mirroring the
  LOCA-108 Go contract: no catalog probe, no refusal path, one logged honest
  decision per run, the gate resting on the backoff state. Endpoint mode and
  unseeded machines resolve exactly as before; new hermetic scenario M18
  pins both sides (red before / green after).

## 0.63.2 — 2026-12-17

- **The maintenance watcher runs hourly by default; maintenance tasks are
  self-contained** (LOCA-119; operator task 2026-12-17): the shipped timer
  default moved daily 04:00 → **hourly, every hour at :00** — product work
  plugged in between attempts can finish shortly, and a daily cadence
  delayed maintenance findings by up to 24 h. The period stays configurable
  via `MAINT_ON_CALENDAR` (LOCA-81), and the idle gate still decides at run
  time whether the box is free: product work keeps priority. The same task
  adds the rule behind the cadence to task content: every maintenance task
  the watcher files carries a **self-containment rule** — once picked up it
  must be completed so the project is deployable to production at any time,
  never left broken mid-change. The rule travels with the task description,
  lives in the shared skeleton prompt (which also drops its stale "weekly
  Sunday 04:00" cadence claim — LOCA-81 drift, fixed here), and is
  documented in the maintenance design doc. Proven by the smoke suite: the
  cadence block updated to the hourly default — including the pre-key conf
  fallback this box's live conf relies on — plus a new self-containment-rule
  block (TDD, red first: 8 checks).

## 0.63.1 — 2026-12-16

- **The maintenance idle gate no longer mistakes waiting for working**
  (LOCA-116; operator decision 2026-12-16 — fix directions 1 + 3, direction
  2 rejected): the rotation watcher now tags every backoff it writes with
  `backoff_kind` — `noop` (no-op retry) and `board-empty` (recheck cooldown)
  are waiting states, idle not product work — and the maintenance gate's
  "spawn pending" condition closes only on backoffs that are NOT a tagged
  waiting state. An untagged (legacy-shape) or unknown-kind future backoff
  still closes the gate, fail-safe, and the skip reason now names the
  unknown origin instead of a bare "spawn pending". A failed engine probe
  also no longer zeroes the sustained-idle counter: a failed sample neither
  increments nor resets `idle_run` — only a confirmed busy sample resets,
  only a confirmed zero-load sample ticks (bash oracle and Go daemon change
  identically; the parity harnesses stay byte-for-byte green). Both defects
  made the daily 04:00 maintenance pass skip on every run since enablement
  (the Dec 13/16 evidence lives in the task). Proven by hermetic checks
  M14–M17 in `tests/watcher.sh` (TDD, red first): an armed board-empty
  cooldown and an armed no-op backoff open the gate; untagged state fails
  safe with an honest reason; a dead metrics endpoint keeps the counter.

## 0.63.0 — 2026-12-16

- **The brand mark leads every CLI surface** (LOCA-114): the agenty banner
  was visible only on the main invocation; every other CLI output from
  agenty now carries the same mark in the same style. The `watch`
  subcommand (status table, pause/resume notices, folder registration,
  usage), `tools`, `agents`, `endpoints` and `watchers` each lead their
  output with the banner exactly once per run. The mark stays R3's single
  implementation (cliui.go) behind its two guarantees: once per run, and
  never in a pipe, a log file or the journal — the parity harnesses and
  every piped pin read the same bytes as before. The wrapper keeps its
  stricter brand gate (a seeded config drove the launch AND stdout is a
  terminal), and panel, ui and setup already led their interactive
  terminal surfaces with the banner. Proven by `TestBannerEverySurface`
  plus a binary-level pty run in the smoke suite (TDD, red first).

## 0.62.0 — 2026-12-16

- **The instance source documented in every related place** (LOCA-112,
  outcome 7 of the cloud-instance toggle, LOCA-105): the operator guide
  (`docs/LLM-ENDPOINTS.md`) gains the instance-source section — the two
  equivalent modes with the shipped card wording, where the mode lives
  (`endpoints.json`; a missing key means `endpoint`), how to switch from
  the CLI, the wizard, the panel and the Web UI, what changes under
  `harness` per surface, and the honesty rules (nothing of the
  subscription stored or copied; no faked facts; the switch never
  rewrites the catalog; the override stays above everything). The CLI
  block gains the `endpoints instance` verb; the wizard and panel
  paragraphs describe the shipped flows. README names the toggle and
  points at the guide section. The doc-drift guard
  (`TestAgentsEndpointsDocFields`) now covers the new key — the mode's
  verb, both accepted values single-sourced from the parser's constants,
  the section and the honesty anchors — so guide and schema cannot drift
  apart silently, and the smoke suite gained the matching checks (TDD,
  red first).

## 0.61.0 — 2026-12-16

- **The browser screens own the instance-source switch** (LOCA-111,
  outcome 6 of the cloud-instance toggle, LOCA-105): the Endpoints screen
  opens with the mode banner (design frame 34) — the two-option switch,
  the active mode named in one plain-language line, and the catalog
  beneath dimmed with its idle badge while the subscription instance is
  on, so nothing there pretends to be a live endpoint. The Web UI's
  settings Engine card (frame 35) carries the same switch with an
  Endpoint row that reads idle under `harness` and a State row that says
  plainly "cloud — no local engine to probe" instead of a liveness
  badge; the Overview's engine card hides its probe numbers under the
  subscription instance too. The wizard face renders the two-card choice
  from LOCA-110 with the card wording carried by the server, so no face
  can drift from the terminal wizard's. Under the hood the Endpoints API
  exposes the mode on `GET /api/endpoints` and takes it on a new
  `POST /api/endpoints/instance` through the shared write path
  (LOCA-106) — the same refusals as the CLI's (an unknown value names
  the accepted ones; a missing endpoints.json refuses by name) — and
  every switch answers with the reloaded document, so the screens
  re-render from the server's answer, never from a client guess. The
  switch never rewrites the catalog: the pin and the candidate order
  resume untouched when you switch back.

## 0.60.0 — 2026-12-16

- **The setup wizard asks where the sessions' model comes from first**
  (LOCA-110, outcome 5 of the cloud-instance toggle, LOCA-105): the engine
  step — the configuration stage the story names — opens with the
  instance-source choice: two equivalent option cards, the configured
  endpoint marked "default" and the agent subscription "opt-in", each
  carrying what it means in one plain-language paragraph (design frame 33).
  Picking subscription explains the consequences (no endpoint injected, no
  engine probe, login and quota stay the agent's), writes `instance:
  harness` through the shared write path — the wizard seeds endpoints.json
  when missing, being the one surface allowed to create it — and finishes
  the step with the catalog waiting dimmed beneath, noted to resume on
  switch-back. Picking endpoint is today's catalog flow, byte-identical. A
  resumed wizard re-asks nothing already answered; `--yes` never writes a
  guess — an invalid recorded answer is a live refusal naming the accepted
  ones. The GUI wizard twin carries the same choice as the step's first
  field.

## 0.59.0 — 2026-12-16

- **The endpoints CLI owns the instance source** (LOCA-109, outcome 4 of
  the cloud-instance toggle, LOCA-105): a new `agenty endpoints instance`
  verb shows the mode — `endpoint` or `harness` — in plain language
  alongside the registry's state (under harness, the pinned endpoint is
  named as kept waiting untouched and the probe line is the honest
  "none"), and `instance endpoint|harness` switches through the shared
  write path from LOCA-106, preserving every other key. An unknown value
  refuses, naming the accepted ones; a missing endpoints.json refuses by
  name on both paths — the file is never invented here. `endpoints
  current` names the instance beside the resolved endpoint, and under
  harness reports the absence as a healthy answer (the resolver's own
  reason, exit 0) instead of a refusal. The catalog verbs (list, add,
  select, check) keep working unchanged under either instance, and the
  `AGENTY_VLLM_URL` override stays above the mode — `instance show` says
  so when it is set.

## 0.58.0 — 2026-12-16

- **The watcher observes honestly under the harness instance source**
  (LOCA-108, outcome 3 of the cloud-instance toggle, LOCA-105): with
  `"instance": "harness"` in the endpoint registry the watcher's engine
  contract becomes the subscription world — no probe path, no metrics, no
  endpoint identity. The capacity gate takes its existing logged-skip path
  (the configured cap, named honestly: "no engine to probe", never a
  fabricated busy count or a kv claim), and the engine-reachability spawn
  gate does not apply — there is no engine to reach, and blocking spawns on a
  probe that can never succeed would be a fake gate; the non-application is
  logged, in the rotation watcher's journal and the custom-watchers engine
  journal alike. Session observation (tmux scraping, idle markers, rotation)
  is harness-shaped and unchanged. The status header and the decision lines
  name the instance instead of an endpoint, and the daemon's startup line
  rides the same naming. The escape hatch stays above the mode, the catalog
  waits untouched, and under `endpoint` — and on the unseeded machine — every
  byte is today's (both parity harnesses pass unmodified).

## 0.57.0 — 2026-12-16

- **The wrapper spawns under the harness instance source** (LOCA-107,
  outcome 2 of the cloud-instance toggle, LOCA-105): with
  `"instance": "harness"` in the endpoint registry the wrapper injects no
  endpoint — the adapter's base URL, key and model variables stay unset, so
  the agent CLI's own subscription serves the sessions with its own login,
  its own model, its own quota. The served-model fetch, validation and pin are
  skipped; the operator's own `AGENTY_MODEL` export passes through untouched.
  The startup banner names the instance ("cloud instance — the agent's own
  subscription") beside the agent banner, and `--list-models` refuses
  honestly, naming the subscription, instead of probing an engine that is not
  there. The static launch-env, the unset list, the timeouts and the caps
  still ride — the clamp simply has no `max_model_len` to bite against, so
  exported values pass through unclamped and unset caps keep their static
  defaults. Under `endpoint` — and on the unseeded machine, where the registry
  is never consulted — the invocation is unchanged, byte for byte (both
  parity harnesses pass unmodified).

## 0.56.0 — 2026-12-16

- **The endpoint registry gains the instance source** (LOCA-106, outcome 1 of
  the cloud-instance toggle, LOCA-105): `endpoints.json` grows one top-level
  key — `"instance"` — answering "where does a session's model come from?":
  `"endpoint"` (the default — today's behavior, byte for byte) or
  `"harness"` (the agent CLI's own subscription serves the sessions — its own
  login, its own model, its own quota; the framework injects no endpoint,
  probes no engine, and never reads, stores or copies a credential).
  Resolution grows one step between the `AGENTY_VLLM_URL` escape hatch (still
  above everything, `harness` included) and the catalog: under `harness` the
  catalog waits untouched — no probe, no model pin, no refusal — and under
  `endpoint` the algorithm is unchanged. One shared writer
  (`endpointsSetInstance`) mirrors the pin-write path for the CLI, the wizard
  and the panel to switch through (the surfaces themselves land in
  LOCA-109…111): it validates the value, preserves every other key, and
  refuses a missing file by name. The shipped template states its default
  explicitly (`"instance": "endpoint"`), the guide's schema table and resolve
  order follow, and the doc-drift guard covers the new key. A machine that
  never touches the feature has no key and resolves exactly as today — both
  parity harnesses pass unmodified.

## 0.55.0 — 2026-12-16

- **The cloud-instance toggle is planned and designed** (LOCA-105, story):
  the framework gains one named setting — the **instance source** — with two
  equivalent answers to "where does a session's model come from?": the
  configured **local endpoint** (today's behavior, default) or the agent
  CLI's **own subscription** (opt-in: its own login, its own model, its own
  quota; the framework injects no endpoint, probes no engine, and never
  reads, stores or copies a credential). The choice lives in the endpoint
  registry (`endpoints.json` grows one top-level `instance` key) and is
  offered at the configuration stage where the LLM endpoint is configured —
  the install wizard's engine step, the CLI (`agenty endpoints instance`),
  the settings panel and the Web UI — so the two arrangements read as
  equivalent settings for the same user feature. The plan
  (`docs/PLAN-cloud-llm-toggle.md`) settles the schema, the resolve order
  (override → instance → pin → candidates → refusal), the honest
  degradation under the subscription (no faked probe, metrics or model
  facts; logged skips, never invented zeros) and the parity contract (a
  machine that never touches the feature resolves byte-identically to
  today). The design is on the doop canvas "agenty — settings panel"
  (frames 33–37: wizard engine step, Endpoints screen, Web UI engine card,
  CLI, resolution flow). No runtime behavior changes in this release —
  design precedes implementation; the feature lands through outcome tasks
  LOCA-106 … LOCA-112 with verification LOCA-113, all in the Web UI
  sprint's Todo lane.

## 0.54.1 — 2026-12-16

- **The story's final verification audits every surface** (LOCA-103, the
  verification task of the CLI UX story LOCA-97): every user-facing surface —
  `agenty ui` and `agenty panel` start-up and bind warnings, their help, the
  wrapper, the setup wizard, the tools/agents/endpoints/watchers CLIs, the
  watcher notices and the web UI — was captured on throwaway HOMEs and
  ephemeral ports and checked against the plan's rules R1–R5
  (docs/PLAN-cli-ux-guidance.md §2). The audit found the internal register
  leaking into three places the per-surface renderer pins did not cover —
  the setup wizard's own copy, the tools usage text and the knob documents
  (the wizard echoes them at the prompt, the browser setup screen shows them
  as field hints); all nine strings now speak to the person, while the
  journal copies, the pinned technical bind warning, the config-file headers
  and the agent-facing prompts keep their register by the plan's split. A
  package-wide guard (`TestVoiceAuditNoInternalRefs`, run by the smoke
  section "terminal voice audit") fails whenever a task reference
  reappears in user-facing copy, so the rule holds for surfaces added after
  this audit. No behaviour, journal-format or parity change; the gate ran
  clean at 385 passed.

## 0.54.0 — 2026-12-16

- **The web face speaks with the framework's voice** (LOCA-102, the fifth
  outcome of the CLI UX story LOCA-97): the sign-in card gains a one-line
  statement of what the product does — "Monitor and steer your local agent
  sessions from anywhere." — before the password is typed, and keeps its
  bind/transport line and brand mark. The wording audit removes the internal
  register from the screens: the machine account is named in plain words
  instead of "PAM" (login note, sidebar role line, access card), and the
  parenthesised story reference on the watcher-folders screen is gone. The
  brand mark is now the CLI banner's identity — an amber diamond under an
  amber mono wordmark on both brand rows — so the terminal and web faces
  read as one product. No information-architecture, behaviour or API change;
  the existing ui/panel suites stay green.

## 0.53.0 — 2026-12-16

- **The remaining terminal surfaces speak with the framework's voice**
  (LOCA-101, the fourth outcome of the CLI UX story LOCA-97): the wrapper's
  model-select prompt and session notices, the setup wizard, the watcher's
  pause/resume notices and the tools/agents/endpoints/watchers CLIs now
  carry the same banner, guidance and semantic colour `agenty ui` and
  `agenty panel` got in LOCA-99/100. A branded wrapper run (a machine whose
  config is seeded, on a terminal) opens with the brand banner — once per
  run — and its session-start card states how to detach (Ctrl-B D) and how
  to come back (`agenty`); the empty-session list says to start one. The
  setup wizard opens with the banner on an interactive terminal run, gives
  each step a highlighted header over a faint why-line, and colours its
  confirmations green, its failures red and the commands to run amber. The
  watcher's pause notice puts the exact resume command in amber; the
  terminal echo of `watch` log notices is coloured by meaning — a spawn or
  a recovery green, a backoff or an autopark red, the routine "nothing to
  do" lines plain — while the journal copy (`watch.log`) is never coloured,
  so machine readers see byte-identical files. The config-gated brand rule
  (LOCA-68/75) protects every compatibility surface: an unseeded machine,
  or any piped output, shows exactly today's bytes — the banner and guide
  lines exist only on a seeded terminal run — so the parity harnesses and
  every smoke pin are unaffected. The rules pin as pure renderers
  (`TestTerminalVoice*`), a new `tests/smoke.sh` section runs them over the
  gate, and a pty check in the wizard section proves a terminal run shows
  the banner once, arrowed question and coloured copy.

## 0.52.0 — 2026-12-16

- **`agenty panel` now speaks to the person at the terminal** (LOCA-100, the
  third outcome of the CLI UX story LOCA-97): starting the panel in a
  terminal shows the framework's brand banner, a one-line "agenty panel is
  up." status, the exact URL to open with the port, how to sign in (your
  machine account — the user you log in with on this machine), and how to
  stop (Ctrl-C). When the panel is deliberately exposed beyond this machine
  — PANEL_BIND pointed off loopback together with PANEL_ALLOW_NON_LOOPBACK=1
  — the card also warns in plain words that it is reachable from other
  machines, and names the config-level ways to narrow it: PANEL_BIND=
  127.0.0.1 keeps it on this machine, and dropping PANEL_ALLOW_NON_LOOPBACK
  makes it refuse to listen anywhere else again. The internal start-up
  detail (listening address, settings source, session TTL, config path and
  the PAM login state) surfaces only under `--verbose` — a flag the panel
  now carries, the same one `agenty ui` got in LOCA-99 — and the hint
  points at that flag instead of filling the screen. `agenty panel --help`
  leads with what the command does and how to open it, then the flags, then
  the settings knobs — no story references, no policy names. The journal
  side is unchanged by design: a non-terminal launch (pipes, the test
  suites) still writes exactly the same log lines, including the technical
  bind warning, because the person/machine split is a content gate on the
  terminal, not a second code path. The start-up checks land in
  `tests/panel.sh` (a pty section asserting the card, the colour gate, the
  warning's plain words and the `--verbose` detail, with the log polled
  until the card's last line so the check can never read a half-flushed
  file) and in a new `tests/smoke.sh` section running the voice rules over
  the gate.

## 0.51.0 — 2026-12-16

- **`agenty ui` now speaks to the person at the terminal** (LOCA-99, the
  second outcome of the CLI UX story LOCA-97): starting the UI in a
  terminal shows the framework's brand banner, a one-line "agenty ui is
  up." status, the exact URL to open with the port, how to sign in (your
  machine account — the user you log in with on this machine), and how to
  stop (Ctrl-C). When the UI binds beyond this machine, the card also
  warns in plain words that it is reachable from other machines — and not
  encrypted without a TLS pair — naming the two commands that narrow it,
  `--local` and `--network <addr>`. The internal start-up detail (settings
  source, session TTL, config path, TLS and PAM state) surfaces only under
  `--verbose`, and the hint now points at that flag instead of filling the
  screen. `agenty ui --help` leads with what the command does and how to
  open it, then the flags, then the settings knobs — no story references,
  no policy names. The journal side is unchanged by design: a non-terminal
  launch (systemd, pipes, the test suites) still writes exactly the same
  log lines, because the person/machine split is a content gate on the
  terminal, not a second code path. The start-up checks land in
  `tests/ui.sh` (a pty section asserting the card, the colour gate and the
  warning's plain words, with the log polled until the card's last line so
  the check can never read a half-flushed file) and in a new
  `tests/smoke.sh` section running the voice rules over the gate.

## 0.50.0 — 2026-12-16

- **The framework's terminal voice is now one shared layer** (LOCA-98, the
  first outcome of the CLI UX story LOCA-97): `go/cmd/agenty/cliui.go`
  carries the discrete ASCII brand banner, the single colour gate (colour
  only when stdout is a terminal, `NO_COLOR` is unset and `TERM` is not
  `dumb`) over the four semantic colours the design names — amber for brand
  and action, sage for healthy, oxide red for exposure, faint for meta — the
  arrow-led guidance block renderer, and the `--verbose` escape hatch for
  the internal start-up detail. Nothing a user sees changes yet: this is the
  foundation the next four outcomes build on, so `agenty ui`, `agenty
  panel`, the wrapper and the web UI each reuse one implementation instead
  of hand-rolling a banner, and piped output, log files and the journal stay
  plain by construction. `tests/smoke.sh` gains a CLI presentation layer
  section running the package's own unit test over the gate, the banner's
  shape and alignment, the guidance carrying its port, and the start-up
  detail staying silent without `--verbose`.

## 0.49.1 — 2026-12-16

- **The CLI UX guidance story is planned and designed** (LOCA-97):
  `docs/PLAN-cli-ux-guidance.md` lays out the framework's terminal and web
  voice — an end-user voice (internal identifiers stay out of the default
  surface), actionable guidance (the URL with its port, the sign-in model,
  the next action), a small discrete ASCII brand banner, colour gated on
  TTY/`NO_COLOR`, and UI-mode parity. The split it commits to: the terminal
  is for the person, the journal for the machine — the structured start-up
  detail moves to the journal log and a `--verbose` flag. The design lives in
  the doop canvas "agenty — settings panel" (page "CLI UX (LOCA-97)", frames
  29–32: start, network warning, help, UI-mode sign-in), and the story is
  broken into five outcome tasks plus a final verification task in the Web UI
  sprint (LOCA-98…103). No code ships in this release — the outcome tasks
  carry it.

## 0.49.0 — 2026-12-15

- **Web UI bind policy: warn and allow** (LOCA-96): the operator's ask,
  replacing the LOCA-87 fail-closed bind guard. A plain `agenty ui` on a
  reachable network now STARTS on the default `0.0.0.0` bind and logs a
  loud warning naming the exposure, the cleartext case (no TLS pair) and
  the ways to narrow the scope. New run-scoped flags `--local` (bind
  `127.0.0.1`) and `--network <addr>` (bind one address) override
  `UI_BIND` for the run (cli > ui.conf > environment > defaults). A
  broken or half-configured TLS pair is still a refusal — never a silent
  downgrade. `UI_ALLOW_INSECURE` is kept as a legacy knob so existing
  configs and environments keep parsing. The guides (WEB-UI.md,
  DESIGN.md §17, PLAN-web-ui.md), README, installer help and the
  agenty-ui.service comment follow the new policy; the panel's own
  localhost-first guard is unchanged.

## 0.48.0 — 2026-12-15

- **Documentation-state rule** (LOCA-95): general framework behavior — the
  project documentation of every agenty-managed project must reflect the
  current project state; a task that changes behavior updates the affected
  docs in the same task, and a doc that contradicts the running system is a
  defect to fix. Stated in every system-prompt source: both worker prompt
  templates, the shared engineering-ruleset skeleton, this repo's CLAUDE.md,
  and both builtin-prompt fallbacks (watch.sh oracle + the Go verbatim
  copies). New smoke section guards each source individually (red first).
- **README rewritten for external users** (LOCA-95): what agenty is and how
  the work flows, requirements, install and first-run setup (secrets,
  project map, engine/agent registries), the command surface, the opt-in
  web UI, repository layout and runtime locations, and how to extend the
  framework. Also corrects stale claims the rewrite surfaced: the
  maintenance watcher ships real code and updates the projects' technology
  stacks (dependency maintenance), and the deployed system is the single Go
  binary — not the bash watcher script.

## 0.47.0 — 2026-12-15

- **Watcher & daemon screen** (LOCA-94, the web-UI story's last outcome):
  doop frame 27 lands in the browser — the ui face's Operate → Watcher
  entry now serves `/ui/daemon`: the daemon's facts (live/dry-run badge,
  uptime from the daemon's own last "watcher started" log line, poll
  cadence, idle counters, the concurrency cap and how it was derived, the
  lock file), the per-folder pause markers with their Resume buttons, and
  the cadence knobs in the panel's setting-row idiom, saved through the
  same line-preserving watch.conf writer. The header's "Run one pass now"
  and "Restart daemon" wire the already-audited `POST /api/ui/daemon`
  route (LOCA-89) into a screen for the first time. The sessions payload
  gains `watcher.live`, `watcher.lock` and `watcher.daemon_started_at` —
  config and log reads, no new probe. The panel's Watcher settings screen
  is untouched (still reachable from the Settings hub).

## 0.46.1 — 2026-12-15

- **Web UI docs** (LOCA-92, the web-UI story's docs outcome): the access
  guide `docs/WEB-UI.md` — enabling the service, the `ui.conf` knobs and
  precedence, the fail-closed bind guard, TLS setup, the firewall
  expectation, and what `UI_ALLOW_INSECURE=1` exposes in plain terms —
  plus `docs/DESIGN.md` §17 (the web-UI runtime design), a README section
  carrying the command and the security posture, and the ROADMAP story
  entry updated from "designed" to implemented. Docs-only: no code
  changed.

## 0.46.0 — 2026-12-15

- **Settings folded into the whole experience** (LOCA-91): the web UI's
  Configure → Settings screen is the settings panel's ten screens under one
  sign-in (`docs/PLAN-web-ui.md` §5, doop frame 28). Deep links keep working:
  an unauthenticated visit stashes its target and returns there after
  sign-in. `agenty panel` still serves the same screens on localhost,
  unchanged.
- **Access & security card.** Bind and port, the TLS pair, the insecure
  opt-in and the session lifetime save straight into `ui.conf` through the
  line-preserving writer (comments and untouched keys survive; re-saving
  the same values is a no-op), and the card says plainly that the bind guard
  reacts on the next start. The login card names the bind and the transport
  before sign-in.
- **Signed-in sessions.** A card lists the live in-memory tokens — oldest
  first, this session flagged — without ever echoing token material.
- **One API surface, two commands.** The ui server mounts the panel's
  settings and steering routes under the ui sign-in — the panel's routes'
  faces, not a parallel implementation. Sessions and cookies stay
  per-command, so neither command's token authorizes the other.
- **Fix:** clearing a conf knob wrote a bare empty value that the reader
  took for the writer's marker comment; empty values are now quoted and
  round-trip.

## 0.45.0 — 2026-12-15

- **The operational screens — the web UI can now watch the machine**
  (LOCA-90): the fourth outcome of the web-UI story
  (`docs/PLAN-web-ui.md` §5/§7), built on the doop frames 24–26. Three
  screens ride the embedded shell over the monitoring and steering APIs:
  **Dashboard** (stat cards for engine, sessions, watcher and board queue,
  the projects table with the daemon's own next action per folder, the
  last log lines and the machine facts), **Sessions** (the project list,
  the live pane tail, the marker grid — handoff, done, pause, watcher
  state — the decision trace newest-first, and the steering buttons:
  pause/resume, force rotate, stop, spawn now) and **Activity** (the log
  tail with an optional follow, the "right now" counters and the
  read-only board queue).
- **One shell, two faces.** The `agenty ui` face groups its nav — Monitor /
  Operate / Configure — and names itself in the title, the login card and
  the sidebar; the `agenty panel` face keeps its flat settings nav exactly
  as it was. The face is a server-side marker (`data-face`) on the same
  embedded document, so a route stays auditable from the served HTML.
- **Steering from the browser.** Every action button posts to the steering
  API and reloads, so what the screen shows after an action is the
  server's fresh answer — markers, counters and trace included. A refusal
  (a gated spawn, an unregistered folder) shows the daemon's own wording,
  the message an operator needs is the refusal's.
- **Degrades, never breaks.** A board outage degrades the queue card with
  the daemon's reason; a dead pane shows "no live session"; the screens
  render on a machine with no internet — the only assets are the three
  embedded files, and the suite asserts no network fetch beyond them.

## 0.44.0 — 2026-12-15

- **Steering API — `agenty ui` can now act on the machine** (LOCA-89): the
  third outcome of the web-UI story (`docs/PLAN-web-ui.md` §4/§9), and the
  first place the UI writes. Two routes hang on the monitoring mux, both
  auth'd and JSON-guarded: `POST /api/ui/steer/<project>` and
  `POST /api/ui/daemon`.
- **The five project actions.** `pause`/`resume` touch and remove the same
  `.agenty-watch-pause` marker the CLI does, so a UI pause pauses exactly
  what a CLI pause pauses. `rotate` runs the daemon's own grace chain
  synchronously — C-c, the configured grace window, then the chain's hard
  kill — and on exit spawns the continue prompt, writing the state tail
  (consumed hash, rotated-at, grace reset) the rotation would have written;
  a session that survives its grace window is killed by the chain, and
  every step lands in `watch.log`. `stop` runs the same chain and nothing
  after it: no spawn, no consumed handoff. `spawn` pre-checks the
  daemon's guard chain — free KV slot, spawn cooldown, backoff window,
  memory guard — and refuses a gated spawn (409) in the decision table's
  own wording, so an operator sees what the watcher would have said.
- **The daemon's own controls.** `pass` runs one live pass right now
  (the watcher's `onePass`, unmodified — every guard and decision exactly
  as the scheduled pass would make them); `restart` is the sanctioned
  `systemctl --user restart agenty-watch`, and a failing unit answers 500
  naming the failure rather than a false success.
- **Safety shape (PLAN §9).** Rotate and stop never fire a bare
  `tmux kill-session` from an HTTP handler and never queue asynchronously:
  all steering actions serialize under one mutex, run in the handler, and
  are audit-logged to `watch.log` with the acting user BEFORE the action
  runs — a refusal or a mid-chain crash still leaves the operator's trace.
  Unregistered folders are refused (404), as on the monitoring routes.
- **Tests.** Go unit tests cover the action whitelists and the spawn-guard
  refusal wording; the `tests/ui.sh` steering section drives every action
  end to end against a sandboxed HOME — engine stub serving the vLLM
  probe/metrics shapes, fake agenty wrapper recording spawns, fake
  systemctl recording restarts, and the fake-tmux shim's new write mode —
  including the graceful and hard-kill rotate paths, all four guard
  refusals, the audit lines and the failing-restart 500.

## 0.43.0 — 2026-12-15

- **Monitoring API — `agenty ui` grows its read routes** (LOCA-88): the
  second outcome of the web-UI story (`docs/PLAN-web-ui.md` §4). Five
  read-only routes, every one auth'd through the ui's session model:
  `GET /api/ui/sessions` runs the `--status` pass under the panel's status
  mutex and returns the decision table's full per-project picture — state,
  session name, handoff/done/mcp-stale markers with hash, age, stable and
  fresh, state-file counters, engine idle samples, watcher and adapter
  facts; `GET /api/ui/trace/<project>` returns the project's decision
  history from `watch.log`, newest first; `GET /api/ui/queue` mirrors
  `boardWork`'s walk — the newest sprint with work, its workable lanes and
  their non-Epic tasks — and **degrades** (200 + reason, never a 500) on any
  board failure; `GET /api/ui/log?lines=N` tails `watch.log` and echoes
  `follow=1`; `GET /api/ui/pane/<project>` tails the session pane via
  `capture-pane` and **never writes to tmux** (read-only by contract).
  `<project>` in a path is the project's base name — the key the decision
  table, the log and the screens all use. `tests/ui.sh` gains the
  monitoring section: a fake tmux shim that logs every call and marks write
  attempts, sandboxed watcher fixtures, a board REST stub, and a dedicated
  server with a dead engine URL so the engine assertions stay hermetic.

## 0.42.0 — 2026-12-15

- **`agenty ui` — the web-UI server ships** (LOCA-87): the first outcome of
  the web-UI story (`docs/PLAN-web-ui.md` §3) — a new subcommand serving the
  whole-experience operational face over HTTP(S). Same machinery as
  `agenty panel` (PAM auth through setuid sudo, in-memory session store) but
  its own config `~/.config/agenty/ui.conf` (`UI_PORT` 8421, `UI_BIND`
  0.0.0.0, `UI_SESSION_MINUTES` 480, `UI_TLS_CERT`/`UI_TLS_KEY`,
  `UI_ALLOW_INSECURE`) and its own session cookie — a panel session never
  authorizes the UI and vice versa. The bind guard fails closed on the
  LOCA-32 precedent: a non-loopback bind — which the default is — refuses
  without a readable TLS pair or the explicit opt-in, and every non-loopback
  start logs a loud warning. `systemd/agenty-ui.service` is opt-in via
  `AGENTY_ENABLE_UI=1` and wired into install/uninstall; a new hermetic
  `tests/ui.sh` (bind guard, TLS, login, health, config precedence) is wired
  into the smoke suite. `agenty panel` and the parity harnesses are
  untouched.

## 0.41.8 — 2026-12-15

- **The web UI story is planned and designed** (LOCA-62):
  `docs/PLAN-web-ui.md` lays out `agenty ui` — the whole-experience face:
  monitor the agents and steer them over the network with the settings
  panel's OS-credential sign-in, with the panel's ten screens folded in under
  Settings while `agenty panel` stays its own localhost-first command. The
  design lives in the doop canvas "agenty — settings panel" (page "Web UI
  (LOCA-62)", frames 24–28: Dashboard, Sessions & steering, Activity, Watcher
  & daemon, Settings & access), and the story is broken into six outcome
  tasks plus a final verification task in the Web UI sprint (LOCA-87…93). No
  code ships in this release — the outcome tasks carry it.

## 0.41.7 — 2026-12-15

- **The Go `--help` text is now guarded byte-for-byte against the bash
  oracle** (LOCA-86): `usageText` in `go/cmd/agenty/usage.go` is a
  mechanical extraction of `watch.sh` lines 2-26 and its header says "do
  not edit by hand: change watch.sh and re-extract" — but nothing
  enforced that contract until now, so an edit landing in only one
  surface (or a botched re-extraction) could ship a binary whose `--help`
  silently diverged from the oracle operators read. A new smoke section
  decodes the Go literal with the real toolchain (`strconv.Unquote` —
  the literal carries `\n` / `\uXXXX` escapes, unlike prompts.go's
  raw-string constants, so a bash re-scrape would be fragile) and
  compares it byte-for-byte against the oracle extraction, following the
  prompts.go parity idiom (LOCA-38). The check fails when either surface
  is edited without the other (both directions demonstrated red), passes
  on a clean tree, and SKIPs cleanly with no Go toolchain reachable.

## 0.41.6 — 2026-12-15

- **Maintenance watcher runs daily by default; the period is
  configurable** (LOCA-81): the systemd timer driving the
  dependency-maintenance watcher fired weekly (Sunday 04:00, the original
  design proposal). The operator wants maintenance attempts frequent
  enough to keep projects up to date, so the shipped default is now
  **daily 04:00**. The period stays tunable: a new `MAINT_ON_CALENDAR`
  key in `maintenance.conf` (a systemd OnCalendar expression) is
  rendered into the installed timer by `install.sh` — edit the live conf
  (seeded once, never overwritten) and re-run the installer. A conf
  without the key (predating this change) keeps the shipped daily
  default, and re-runs stay idempotent (the rendered unit is compared,
  not blindly re-installed). The watcher design doc, the roadmap and the
  installer's notes now state the daily default; a new smoke section
  proves the shipped default, the conf-driven override, the key-less
  fallback and re-run stability (red before, green after).

## 0.41.5 — 2026-12-15

- **The tools resolver reads the adapter's declared registration file**
  (LOCA-80): the pluggable-tools resolver (`agenty tools check` / `list`,
  the watcher's spawn gating, the panel's tools screen) was hardcoded to
  `~/.claude.json` for MCP-server availability — the last claude-shaped
  literal left in the launch/observe paths after LOCA-65/66 moved every
  other agent fact into adapter declarations. A new optional meta key
  `mcp-servers-file` declares it per adapter; the shipped claude-code
  adapter declares `{{HOME}}/.claude.json`, and the compiled-in default
  mirrors it (the drift guard pins the mirror), so machine behaviour is
  unchanged. Adapters that declare no file (opencode, pi) and plugins
  without the key degrade honestly: every tool reads as missing, never
  guessed, and `tools check --probe` names the gap ("agent declares no
  MCP-servers file") instead of confirming a server. The key is documented
  in `agents/README.md` and `docs/AGENT-PLUGINS.md`, and a new smoke check
  drives a plugin adapter end to end through its own registration file.

## 0.41.4 — 2026-12-15

- **Watch help text speaks agent-neutrally** (LOCA-79): the `agenty watch
  --help` text — extracted verbatim from watch.sh's header comment block
  into the Go binary's `usageText` — described Monitor B as spawning for
  "a project with no live claude session". Since LOCA-65 the framework
  launches any registered agent (claude-code, opencode, pi — LOCA-66), so
  on a machine that resolved a non-claude agent the sentence was simply
  wrong to the operator reading it. One-word rewording in the oracle
  ("no live agent session"), re-extracted into usage.go per the file's own
  contract; no behavior change, and both parity harnesses stay unmodified
  (they compare `--status` output, not `--help`). New smoke check guards
  both surfaces — the oracle block and the Go copy — against a hardcoded
  agent name (red before, green after).

## 0.41.3 — 2026-12-15

- **Maintenance engine check consumes the endpoint registry** (LOCA-85):
  the bash maintenance watcher's idle gate hardcoded a vLLM-shaped
  `$VLLM_URL/metrics` read — LOCA-83's defect class on the bash side. When
  the registry selected a flavor whose profile declares no metrics surface
  (openai, anthropic), the read could never succeed, the gate failed safe to
  BUSY, and the maintenance cycle was silently skipped forever with no
  honest line saying the selected endpoint simply has no metrics. The gate
  now resolves the engine once per run with the Go resolver's precedence
  (`AGENTY_VLLM_URL` override → registry's selected endpoint → built-in
  default) and branches on the profile's metrics path — never on
  flavor-name strings. A metrics-less flavor is an **honest skip**: one log
  line naming the endpoint and the reason, the sustained-idle threshold (a
  signal that can never accumulate for such a flavor) does not close the
  gate, and the gate rests on the spawn-pending state instead. An
  *unreachable* engine still reads fail-safe BUSY — a structural absence of
  metrics is not an outage. `--status` now names the resolved engine and
  renders the honest skip; the maintenance README's idle-gate section
  documents both. New M13 scenario in the watcher behavior suite proves it
  (red before, green after); the existing M scenarios keep the env pin and
  are unmodified, and the Go parity contract stays untouched.

## 0.41.2 — 2026-12-15

- **Replacement spawn skips on cannot-judge EXITED** (LOCA-84): the spawn
  side of LOCA-82's fix. Monitor B's zombie reclaim already left a session
  alone when the resolved agent adapter declares no `proc-pattern`
  (absence of evidence, not evidence of death), but the spawn branch below
  it still read the same EXITED as "no live session" and attempted a
  replacement (CONTINUE/PULL) once the spawn cooldown elapsed. Against a
  session that is actually alive, that replacement lands on the wrapper's
  live-session pre-check — tmux has-session is direct evidence,
  adapter-independent — which attaches and reports with rc=0, so the
  watcher recorded a false spawn success every cooldown period and, in
  interactive mode, typed the prompt into the live pane. The replacement
  spawn is now skipped with one honest log line per session episode (the
  LOCA-67 degradation pattern); NONE — tmux has-session, direct evidence of
  death — still spawns. A genuinely dead but lingering session under a
  degraded adapter has no automatic recovery: the log line says why, and
  the operator kills it. New S41 scenario in the watcher behavior suite
  proves it (red before, green after); the shipped-adapter paths and both
  parity harnesses stay green and unmodified.

## 0.41.1 — 2026-12-15

- **Watcher task-pick respects priority, then oldest by date** (LOCA-63):
  the worker task-pick rule — the natural-language rule a rotating session
  follows when it adopts a task (the daemon only detects that work exists;
  the session picks the task through the board MCP) — read "highest
  importance first, then task number", so an operator-set priority could be
  outranked by task number, and the no-priority fallback was task order
  rather than date. The rule now reads "highest importance (priority) first,
  then oldest by date": priority wins where it is set, otherwise the oldest
  task by date. Updated in every source that states it — CLAUDE.md, the
  shared skeleton, both worker prompt templates and both builtin prompts
  (the watch.sh oracle and its Go verbatim copies in prompts.go, kept
  byte-identical) — plus the DESIGN.md and STORY-PROCEDURE.md references. A
  new LOCA-63 smoke check guards the rule in each source (red before, green
  after).

## 0.41.0 — 2026-12-15

- **Custom-watchers engine gate consumes the endpoint registry** (LOCA-83):
  the custom-watchers engine check judged "is the engine up?" with a
  hardcoded read of `/metrics` at the configured URL — a vLLM-shaped probe
  that ignored the endpoint registry entirely. With the registry pointing at
  an openai endpoint (which serves no `/metrics` at all) the gate misjudged
  silently: it probed a URL the registry never named. The gate now reuses the
  LOCA-74 engine contract — the contract derives from the registry's ONE
  resolve call, once per run and lazily (the every-minute check-due timer
  never touches the registry when nothing is due; the CLI run and the
  panel's run-now each resolve once per request) — and reachability is judged
  by the profile's FIELDS: the profile's HTTP probe path when it has one
  (2xx = reachable), else a TCP dial of the URL's host. Never a hardcoded
  `/metrics` read, never a flavor-name string (the LOCA-67 capability rule);
  a registry refusal or misconfiguration is journalled once to stderr and
  the run falls back to the compiled-in default instead of dying. New smoke
  scenario S40 proves it with the stub server's request log as the witness:
  the engine check probes the registry endpoint's own path — red on the
  unfixed binary, green after, across both the openai probe branch and the
  anthropic dial branch.

## 0.40.2 — 2026-12-14

- **Zombie reclaim never fires for adapters without a proc-pattern**
  (LOCA-82): an agent adapter that declares no `proc-pattern` — a supported
  degraded shape since LOCA-67 — gave the process tree nothing to match, so
  every one of its live tmux sessions read as EXITED and Monitor B's zombie
  reclaim destroyed a REPL that was alive, possibly mid-turn, on the first
  pass after spawn. "Cannot judge" is not "EXITED": with no proc-pattern the
  reclaim is now skipped with one honest log line (the LOCA-67 degradation
  pattern), noted once per session episode so a fast poll does not spam
  watch.log, and the note clears when the session is truly gone. The shipped
  adapters all declare a proc-pattern, so the path is plugin-only — every
  parity fixture and claude-shaped scenario is untouched. New smoke scenario
  S39 proves it: a degraded stub adapter's session survives two passes and
  the skip is logged — red before the fix, green after.

## 0.40.1 — 2026-12-14

- **Endpoints end-to-end journey** (LOCA-78, outcome 7 of 7 in the
  configurable-endpoint story): `tests/go-endpoints-e2e.sh` proves the story
  end to end — a stub openai-compatible endpoint is added and selected through
  the CLI in a throwaway sandbox, then every surface proves it resolves and
  uses THAT registry: the spawn env through the agent adapter, the watcher
  probe with its honest degradation for a flavor without metrics, the wizard
  engine step, the panel Endpoints screen, and `endpoints current` / `check`.
  The refusal phase is the fixture's built-in negative control: stub down,
  every surface refuses naming every candidate and why, and the anthropic row
  still reads *unprobed*. Both parity harnesses stay unmodified and green —
  the default machine is byte-identical.

## 0.40.0 — 2026-12-14

- **LLM endpoint guide** (LOCA-77, outcome 6 of the configurable-endpoint
  story): `docs/LLM-ENDPOINTS.md` is the operator's face of the endpoint
  registry — what the file holds (every shipped key, field for field), the
  three flavors and what each can be probed for (including why `anthropic`
  shows *unprobed* rather than inventing a probe), the key contract (a key
  is named as an environment variable, never stored in the file — the same
  contract as the MCP allowlists), the resolution algorithm and its honesty
  rules, the override chain (`AGENTY_VLLM_URL` / `AGENTY_MODEL` as the
  escape hatch that always wins), and the add/select/switch journey across
  the CLI, the wizard and the panel.
- **Doc-matches-code drift guard**: `TestAgentsEndpointsDocFields` fails
  the build when the guide and the shipped schema move apart — the
  accepted-key lists are single-sourced in the parser
  (`endpointTopKeys` / `endpointEntryKeys`), so the doc check reads the
  same set the parser validates against (the LOCA-70 rule, applied to
  endpoints).
- **Fixture journey check**: a smoke check adds an endpoint through the
  CLI in a throwaway test HOME, selects it, and sees the wrapper's spawn
  path resolve it — the guide's documented journey, proven on the shipped
  code.

## 0.39.0 — 2026-12-14

- **Wizard engine step + panel Endpoints screen** (LOCA-76, outcome 5 of
  the configurable-endpoint story): the setup wizard's engine step stops
  asking for a bare URL and becomes endpoint-aware — it lists the
  registered endpoints with reachability, lets the operator pick one or
  add a new one (name, flavor, base URL, the env var holding the key,
  optional model pin) with live validation, and pins through the same
  one resolver and `endpoints.json` write path the CLI uses, so wizard,
  panel and CLI can never disagree (one file, one resolver — LOCA-72).
  The step's internal key stays `engine`, so recorded wizard state and
  the step catalog do not churn. The panel gains an Endpoints screen in
  the existing design language: catalog rows with flavor badge, base
  URL, reachability badge (honest "unprobed" for dial-only flavors),
  the selected mark, an add action, and the fallback explanation in
  plain language — reached by a nav item carrying the new `endpoint`
  glyph; the status screen's engine stats now name the resolved
  endpoint id.
- **Test hermeticity**: the wizard unit tests run against a throwaway
  HOME (a unit run could otherwise pin the live `endpoints.json`), and
  the suites' `wpty` helper carries a 25s deadline + SIGKILL, so a
  re-prompting legacy wizard no longer deadlocks the suite.

## 0.38.0 — 2026-12-14

- **Endpoints CLI + startup endpoint banner** (LOCA-75, outcome 4 of
  the configurable-endpoint story): `agenty endpoints
  list|add|select|current|check [--probe]` gives the operator the
  registry from the terminal — the same ONE resolve call (LOCA-72)
  the wrapper and watcher use, so the surfaces can never disagree.
  `add` validates the shape and probes the endpoint live before
  writing (the served model count is reported; the API key is stored
  as the env var NAME only, never its value, and an add never
  selects); `select` pins through the one write path (the agents
  CLI's LOCA-68 contract, copied) and refuses unknown, unreachable
  or key-less ids before writing anything; `current` reports the
  resolver's own reason, the key source and the model pin; `check`
  gives per-flavor honest facts — a dial-only flavor is "unprobed"
  (never faked), a flavor without metrics says so in the LOCA-74
  wording. The startup banner names the resolved endpoint
  (`endpoint: <id> (<name>, <flavor>)`) beside the agent banner,
  ONLY when the seeded registry drove the resolution — the override
  and unseeded worlds keep byte-identical output, and both parity
  harnesses pass unmodified.

## 0.37.0 — 2026-12-14

- **Watcher probes the resolved endpoint, degrades honestly** (LOCA-74,
  outcome 3 of the configurable-endpoint story): the watcher's engine
  probe and the panel's engine-stats block now consume the registry's
  one resolve call (LOCA-72) instead of reading `AGENTY_VLLM_URL`
  directly. The engine contract is derived once per watcher run and
  every consumer branches on the flavor profile's *fields* — never a
  flavor-name string. Honesty rules (LOCA-67, applied to the engine):
  an endpoint whose flavor declares no metrics (openai, anthropic)
  gets **no vLLM-shaped facts** — the capacity gate falls back to the
  configured cap (`WATCH_MAX_SESSIONS_FALLBACK`) with a logged skip,
  decision lines say `load unmeasured`, and the status header shows
  `[metrics unavailable — using configured cap]` or `[unprobed — using
  configured cap]` for connect-only flavors. Reachability for a
  metrics-less flavor is its probe path (2xx) or a TCP dial — never a
  fabricated busy count, never an invented kv number. A seeded
  registry that refuses (or misconfigures) warns once on stderr and
  falls back to the compiled-in default: the watcher is an OBSERVATION
  surface, it never dies. The panel names the resolved endpoint
  (`endpoint_id`, `flavor`, `probe`) and reports `busy: null` — never
  a fake 0 — when the flavor has no metrics. The override and the
  unseeded default keep byte-identical output (no endpoint id in the
  header, today's kv bracket, today's startup line); both parity
  harnesses pass UNMODIFIED (192 status, 91 wrapper). New: watcher
  scenarios S36–S38 (logged skip + configured cap, *unprobed*
  anthropic, refusal falls back) and the `TestAgentsWatcherEngine*`
  unit suite.

## 0.36.0 — 2026-12-14

- **Endpoint-driven agent environment** (LOCA-73, outcome 2 of the
  configurable-endpoint story): the wrapper's spawn environment is now
  fed by the *resolved* LLM endpoint — the registry's one resolve call
  (LOCA-72) — instead of a raw `AGENTY_VLLM_URL` read. The agent
  adapter's env-roles still own the variable *names*; the resolved
  endpoint supplies the *values*: the base URL, the key read from the
  env var the endpoint names at resolve time (never stored in the file,
  so no new exposure surface), and the model pin — which stands in for
  an explicit `AGENTY_MODEL` and is validated against the served list
  like any explicit choice, never guessed. An unseeded machine (no
  `endpoints.json`) is today's machine and keeps the compiled-in
  default; a seeded registry that refuses kills the launch naming every
  candidate and why; `--list` is an observation surface and degrades
  honestly; and the `AGENTY_VLLM_URL` override still wins before any
  file is read. Both parity harnesses pass unmodified. New gate suite
  `tests/go-endpoint-env.sh`: a stub endpoint drives the env block end
  to end (URL, key, pin into every model-var and the context caps), a
  refusal is honest, the override wins, and a key-less endpoint is
  refused by name.

## 0.35.0 — 2026-12-14

- **LLM endpoint registry** (LOCA-72, outcome 1 of the configurable-
  endpoint story): `~/.config/agenty/endpoints.json` is now the
  framework's persistent list of LLM API endpoints — each entry an id,
  display name, flavor (`vllm` / `openai` / `anthropic`), base URL,
  optional model pin and the *name* of the env var holding its key,
  never the key itself. The shipped seed is exactly one endpoint
  (`local-vllm`), so a machine that never touches the feature behaves
  byte-identically to today; `install.sh` seeds the file only when
  missing. Flavor profiles (reachability probe, what may be read for
  metrics) live in one place and code branches on the profile, never on
  flavor-name strings at call sites. `endpointsResolve` is the one
  resolution call every surface will use: the `AGENTY_VLLM_URL` /
  `AGENTY_MODEL` override wins first (backward compat), else the
  selected endpoint if reachable, else the first reachable candidate,
  else a refusal naming every candidate and why. Schema validation is
  strict — unknown keys, missing fields and credential-shaped values
  where a key env name belongs are errors naming the offending file —
  pinned by hermetic Go unit tests and smoke checks (template shape,
  seeding, never-overwrite). No consumer is rewired yet; the watcher,
  wrapper, CLI and panel adopt the registry in the story's next
  outcomes (LOCA-73…75), and both parity harnesses pass unmodified.

## 0.34.0 — 2026-12-14

- **Agent plugin docs and worked example** (LOCA-70): the plugin
  contract is documented field for field in `docs/AGENT-PLUGINS.md`
  — every `meta.json` key, the strict validation rules, the merge
  order (the plugin tree merges after the shipped one and may add or
  override ids), the `_template` walkthrough and the honesty rules a
  degraded adapter gets for free — and `agents/_template/` ships as
  the worked example users copy and fill in. Registry loading now
  skips `_`-prefixed directories before reading them, so the example
  stays inert wherever it ships and a half-filled template can never
  break loading; a Go test pins the template to the schema and the
  doc to the contract field for field, and the smoke and panel suites
  load the filled-in example as a fixture plugin (catalog rows on the
  CLI and the panel, and the bad-meta error naming the offending
  file).

## 0.33.0 — 2026-12-14

- **Wizard Agent step and panel Agents screen** (LOCA-69): the setup
  wizard is now eight steps — the new Agent step (3, after engine)
  shows the adapter catalog with live availability and pins the pick
  into agents.json; it is the one surface that seeds the file when
  missing (candidates = the whole catalog, the installer template's
  note). The settings panel gains the Agents screen (doop frame 16):
  catalog rows with availability and the resolved agent, plus a pin
  button. `agenty agents select <id>` and the screen pin through one
  write path — only `selected` ever changes, the candidates order and
  every other key survive, and a missing agents.json stays a refusal
  naming the path everywhere except the wizard step.

## 0.32.0 — 2026-12-14

- **agents CLI and startup banner** (LOCA-68): `agenty agents
  list|select|current|check` is the operator's terminal surface for the
  agent registry — see the catalog, pin a selection, read the resolved
  agent and its reason, report availability and optionally probe versions.
  The CLI shares the watcher's and panel's single resolve call, so it can
  never disagree with them. The wrapper prints `agent: <id> (<name>)` at
  session start when a seeded agents.json drove the resolution; an
  unseeded machine (the parity harnesses' world) keeps today's
  byte-identical output. A refusal still dies naming every candidate with
  its reason.

## 0.31.0 — 2026-12-14

- **Watcher honesty — capability-driven operations proven end to end**
  (LOCA-67): the rotation watcher's spawn, verify and reclaim operations are
  now proven honest on a foreign agent. New `tests/watcher.sh` scenarios
  S33–S35 drive the Go watcher with a plugin-only stub adapter (its own
  ready/process/idle/conversation facts, no claude directory anywhere)
  through the full loop — spawn, ready, Monitor C idle reclaim, CONTINUE
  rotate — plus the two degraded shapes: required keys only, and ready but
  no conversation-log directory. Since the bash oracle has no adapter
  support, these scenarios run against the Go binary (SKIP cleanly without
  a toolchain). Two honesty fixes land with them: a verify the adapter
  cannot support is logged once per spawn ("submission verify skipped —
  agent … declares no conversation-log dir") instead of failing silently,
  and the not-submitted error names the missing capability instead of
  promising a stuck-guard reclaim that cannot see the adapter — the
  claude-default wording stays byte-identical. A static smoke guard pins
  that no id-keyed conditionals remain in the watcher paths: operations
  branch on capabilities, never on agent ids.

## 0.30.0 — 2026-12-14

- **opencode and pi adapters — researched against the real CLIs** (LOCA-66):
  the two agent ids the registry has named since LOCA-64 now ship as
  first-class adapters, encoding only live-verified facts (opencode 1.19.6,
  pi 1.10.0 — tmux pane captures, `pstree -p` and the on-disk storage trees,
  2026-12-14). Each declares its process-tree and ready patterns and its
  work marker; opencode keeps its history in SQLite, so it honestly declares
  no conversation-log directory (session verify degrades instead of
  faking), while pi's JSONL session directory is encoded as a template that
  expands onto the real on-disk layout. Both take prompts file-mode (typed
  into the TUI) and declare no launch flags or env contract yet — the
  engine wiring lands with LOCA-73. Red-first proofs: `TestAgentsShipped*`
  pins every fact and runs the patterns against the recorded evidence;
  `tests/go-agent-defaults.sh` case 3 proves the launch path consumes the
  shipped metas (bare exec, no claude-shaped leakage); the smoke registry
  block pins the tree's presence.

## 0.29.0 — 2026-12-14

- **Pluggable coding agents — the claude-code extraction** (LOCA-65, second
  outcome of the LOCA-59 story): every Claude-shaped fact now lives behind
  the agent adapter interface, and no agent-id branch remains in the launch
  or observation path. The first shipped adapter, `agents/claude-code/
  meta.json`, carries the full fact set the framework used to hardcode: the
  binary and launch argv/flags/env, the environment roles (base-url /
  api-key / model vars) and the context-window caps (including the
  framework-knob shape `AGENTY_MAX_SUBAGENTS` and the model-derived
  max-context default), the env vars stripped before exec and in the pane's
  inner shell (one list, both surfaces), the ready and process-tree
  patterns, the idle prompt glyph / live-activity markers / blank-rest
  strings, the conversation-log directory, the MCP log cache with its
  settle marker, the folder-trust prompt text, the prompt mode and the
  `<pasted_content>` strip rule. Path-bearing keys accept only the
  `{{HOME}}` / `{{PROJECT_ESC}}` placeholders, validated at load time.
  Resolution is honest on both surfaces: the wrapper dies naming the reason
  on a config error or a refusal (a launch surface never guesses), while the
  watchers warn once on stderr and fall back to the compiled-in defaults —
  re-resolved at the top of every pass, so a config change lands without a
  restart. An adapter that declares no capability degrades honestly (never
  "ready", never faked evidence) and the one new log line it can produce
  says so. The parity harnesses pass UNMODIFIED (91/91 wrapper, 192/192
  status) — the proof that nothing changes for today's users: the shipped
  adapter and the compiled-in default are pinned identical by a behavioral
  drift guard (`tests/go-agent-defaults.sh` case 1: a run against the
  defaults and a run against the shipped tree must record a byte-identical
  invocation), a fixture-adapter consumption check (case 2: no claude-shaped
  name leaks), unit tests for every new key's validation, and a
  shipped-meta == compiled-default pin.

## 0.28.0 — 2026-12-14

- **Pluggable coding agents — agent registry** (LOCA-64, first outcome of
  the LOCA-59 story): the mechanism every later outcome builds on. The agent
  adapter interface lands as data — `agents/<id>/meta.json` carries the
  capabilities the framework needs from a coding agent (binary plus a
  no-launch availability check, launch argv/env, ready and process
  patterns, idle markers, the OPTIONAL conversation-log location, prompt
  mode and paste handling). The registry loads the shipped `agents/` tree
  plus user plugins from `~/.config/agenty/agents/<id>/`; plugins merge
  after shipped and may add or override ids. Resolution lives in ONE place
  (`agentsResolveAgent`, the algorithm every surface — spawn gate, CLI,
  wizard, panel — will ask): the selected pin when available, else the first
  available candidate, else a refusal naming every candidate with its
  reason. Honesty rules: an unknown selected id, a malformed config or a
  meta.json that fails validation is a clear error naming the offending
  file or id — never silence; an unknown candidate id is reported in the
  outcome, never silently skipped. `~/.config/agenty/agents.json` (ordered
  candidates + selected pin) is seeded by install.sh only when missing, and
  the `agents/` tree deploys through the same generic tree refresher as the
  tool adapters. No runtime behavior changes: nothing consumes the registry
  yet — LOCA-65 extracts the claude-code facts behind this interface, with
  the parity harnesses passing unmodified as the proof of no drift.

## 0.27.0 — 2026-12-14

- **Configurable LLM API endpoints — plan and design** (LOCA-60): the
  framework's first step toward letting an operator choose which LLM API the
  sessions talk to. This release carries the story's plan
  (`docs/PLAN-llm-api.md`: the endpoint registry `~/.config/agenty/endpoints.json`,
  the `vllm` / `openai` / `anthropic` flavor profiles, keys named as
  environment variables and never stored, the resolution algorithm with the
  env-override escape hatch and an honest refusal that names every candidate,
  the CLI, wizard and panel journey) and its doop design (canvas "agenty —
  settings panel", frames 20–23: the Endpoints panel screen, the
  endpoint-aware engine wizard step, the endpoints CLI, the resolution flow),
  plus the NavItem `endpoint` glyph. No runtime behavior changes: the machine
  keeps talking to the same single engine URL exactly as before. The
  implementation lands through the outcome tasks the plan breaks into
  (LOCA-72…LOCA-78, dependency order), created in the active sprint's Todo
  lane.

## 0.26.0 — 2026-12-14

- **Pluggable coding agents — plan and design** (LOCA-59): the framework's
  first step toward agents other than Claude Code. This release carries the
  story's plan (`docs/PLAN-plugin-agents.md`: the agent-adapter interface,
  the `agents.json` resolution algorithm, the plugin contract, the CLI,
  wizard and panel journey) and its doop design (canvas "agenty — settings
  panel", frames 16–19: the Agents panel screen, the wizard's Agent step,
  the agents CLI, the adapter resolution flow). No runtime behavior changes:
  the machine keeps running claude-code exactly as before. The implementation
  lands through the outcome tasks the plan breaks into (LOCA-64…LOCA-71,
  dependency order), created in the active sprint's Todo lane.

## 0.25.1 — 2026-12-13

- **gofmt-clean invariant** (LOCA-61): the Go tree is now formatting-checked
  at commit time. `tests/smoke.sh` gains a fast gofmt cleanliness check (the
  pre-commit hook runs it; it skips cleanly when no Go toolchain is
  reachable), and the eight drifted files in `go/cmd/agenty/` — the four the
  task named (adapters, catalog) plus the watchers files that drifted in
  LOCA-54…57 after the task was filed — were formatted with `gofmt -w`.
  `go vet` and `go test ./...` stay green; no behavior changes.

## 0.25.0 — 2026-12-13

- **Custom watchers — systemd timer wiring + user guide** (LOCA-57): the
  deployment half that makes the custom-watcher tier live on the machine. Two
  new user units — `agenty-custom.service` (oneshot; `ExecStart` runs `agenty
  watchers check-due` through the `%h`-portable binary, Nice=19 / CPUWeight=10 /
  MemoryMax, and no `[Install]`: only the timer or a hand starts it) and
  `agenty-custom.timer` (every minute, `Persistent=false` — a missed fire is
  absorbed by due-ness) — installed and enabled by install.sh with the
  maintenance timer's exact pattern, and disabled + removed by uninstall.sh. The
  installer seeds `~/.config/agenty/watchers.d/` **empty** (the framework ships
  no definitions; `mkdir -p` is idempotent and never overwrites a user's
  definitions). `watchers/README.md` grows a **Custom watchers** user guide —
  definition keys, schedule syntax, the first-fire rule, one complete example
  definition and the CLI face — and the ROADMAP records the story (LOCA-48…57) as
  shipped. 26 new smoke checks drive the sandboxed installer round trip through
  the systemctl shim: both units land matching the repo templates, the timer is
  enabled while the service never is, `watchers.d/` is seeded empty, a re-run is
  idempotent, the deployed `check-due` is a clean no-op on the empty dir, and
  uninstall disables + removes the units while keeping the config.

## 0.24.0 — 2026-12-13

- **Custom watchers — panel API + Custom watchers screen** (LOCA-56): the
  settings panel grows a browser face over `watchers.d`. Six JSON endpoints
  (`GET/POST /api/watchers`, `GET/PUT/DELETE /api/watchers/<name>`,
  `POST /api/watchers/<name>/run`) ride the panel's session and JSON guards
  unchanged, and every write runs through the one validator the CLI and the
  engine share (`cwValidateVals`) before anything lands — refusals (reserved
  name, bad schedule, missing or nonexistent DIR, empty prompt, unknown
  key) arrive as 400s with the CLI's own reasons and leave no file behind.
  Creates and edits write the conf + prompt pair atomically with
  `.bak-pre-panel-*` backups tagged like every other conf-writing face;
  removal keeps the state file for audit; `run` mirrors `agenty watchers
  run` (dry decides and writes nothing, a real run records the attempt,
  a failed spawn reports why in the body). The screen (doop frame 13) shows
  the stat row, one row per definition with state chip and
  Run/Edit/Remove, an inline edit form and the add form whose fields mirror
  `agenty watchers add`. 21 new smoke checks in `tests/panel.sh`.

## 0.23.0 — 2026-12-13

- **Custom watchers — CLI authoring face** (LOCA-55): `agenty watchers
  add|edit|remove` completes the custom-watcher tier — definitions are
  created and maintained through the same validator the engine loads them
  with (`cwValidateVals`, the one validator shared by both faces; LOCA-56's
  panel runs through it too). `add <name> --dir <d> --schedule <spec>`
  writes `<name>.conf` + `<name>.prompt.md`, the prompt coming from
  `--prompt-file`, `--prompt -` (stdin) or `$EDITOR`; a scripted (non-TTY)
  call with no prompt source is refused with the usage line — the
  framework never prompts from a script. `edit <name>` applies
  `--set KEY=VALUE` (allowlisted keys, revalidated on save, conf backed up
  under `.bak-pre-cli-*` like every other conf-writing face) or `$EDITOR`
  on a temp copy; `remove <name>` deletes conf + prompt but keeps the state
  file for audit. Reserved names, invalid schedules and missing DIRs are
  refused before anything is written. Also fixes a latent double-append in
  `cwLoadDefs` when a knob value is invalid. 11 new smoke checks.

## 0.22.0 — 2026-12-13

- **Custom watcher engine** (LOCA-54): the runtime half of
  `docs/PLAN-custom-watchers.md` — `agenty watchers` with `check-due`,
  `list`, `status [name]` and `run <name> [--dry-run]` (Go-only dispatch,
  same precedent as `panel`/`tools`/`setup`). Definitions are plain files in
  `~/.config/agenty/watchers.d/` — `<name>.conf` (KEY=VALUE, the same conf
  engine as `watch.conf`) plus `<name>.prompt.md` — so no new config format;
  schedules are durations (`30m`/`6h`/`2d`) or wall-clock times
  (`daily HH:MM`, `weekly DAY HH:MM`). Every spawn is gated by the guard
  chain — engine probe, MemAvailable, MAX_LIVE cap, RETRY_MIN retry pace
  (paced skips are silent, never spinning) — and goes through the wrapper
  `--new --session agcw-<name>-<epoch>` in the definition's own DIR with the
  `.agenty-custom-<name>` marker namespace, which the rotation scan ignores
  by construction, so a custom session in a scanned repo can never be
  adopted as a project session. Per-watcher state, log and lock live under
  `~/.local/state/agenty/watchers/`; `run --dry-run` decides and logs
  without writing anything; `TIMEOUT_MIN` is enforced by check-due with a
  graceful-first kill. Slug + reserved-name validation is shared with the
  authoring face to come. New smoke section
  `== custom watchers engine (LOCA-54) ==` pins CW1–CW4 (empty no-op,
  invalid defs refused, dead engine + retry pace, full spawn) hermetically
  in throwaway HOME sandboxes; `TestCWMarkerNamespace` pins the rotation
  isolation criterion in the unit tests.

## 0.21.0 — 2026-12-12

- **Install-time wizard hook — TTY hint and `--wizard` flag** (LOCA-52):
  the installer's Done step now suggests the guided setup —
  `tip: run the guided setup wizard: agenty setup` — and only on an
  interactive TTY, so CI and scripted installs never see it; the
  non-interactive contract is pinned by the new smoke section
  `== install-time wizard hook (LOCA-52) ==` (non-TTY deploy carries no
  hint, a PTY run shows it, `--dry-run --wizard` stays plan-only, and
  `--wizard` non-TTY rides the wizard's own guard: plan printed, exit 0,
  no state written). `./install.sh --wizard` launches the wizard right
  after the deploy; a missing binary (no toolchain, bash-fallback
  deploy) warns instead of failing the deploy. The settings-menu face of
  the story — the sidebar Setup wizard nav item and the General-screen
  entry card with live per-value status (danger badge on a missing paca
  key) — shipped in 0.20.0 and is verified here against its pinned Go
  unit test and panel-suite checks, not rebuilt.

## 0.20.0 — 2026-12-12

- **GUI wizard face — `/ui/setup`, setup API and the `[g]` handoff**
  (LOCA-51): the settings wizard gains the browser face. `/ui/setup` renders
  the step rail with one step card at a time and inline validation, built
  against the doop design frames; the General screen gains the entry card —
  per-value status (engine ok, paca key missing, doop not set, watcher
  defaults), the unset count and a Run / Resume pointer, read from the same
  state file the engine writes. `/api/setup/*` stays thin: current state,
  answer, skip, probe — every answer validated and applied through the CLI's
  own primitives (probe, knob validation, masked credential merge), so the
  two faces can never disagree. `agenty setup --gui` opens the browser on a
  headful machine and prints "no display — continuing in the terminal" on a
  headless one; `[g]` at any CLI prompt hands the run to the browser; the
  wizard lock answers a concurrent CLI+GUI run with a refusal (409 over the
  API). Panel security carries over unchanged — PAM login, session TTL,
  localhost-first bind, auth-gated API — and no secret ever leaves the state
  file in a wizard document or a log.

## 0.19.0 — 2026-12-12

- **Setup wizard steps 4–7 — the chain completes** (LOCA-50): `agenty setup`
  now walks all seven steps. **Design** merges the optional doop server into
  `mcp-keep.json` (URL validated, token entered masked, single-entry merge at
  mode 600 with `.bak-pre-wizard-*` backups, idempotent — skipping never
  refuses the run). **Watcher** reuses the panel's own knob catalog
  (`watchKnobs` + `validateKnobValue` — one list, no second copy): an
  unattended run refuses when the existing `watch.conf` carries an invalid
  value, quoted with the panel's own message and writing nothing; guided runs
  edit scan dirs or any known `KEY=VALUE` knob through the same validation.
  **Panel** offers the opt-in unit enable (never enabled unattended), port
  and bind prompts, and the localhost-first warning of LOCA-32 without
  touching its guard. **Finish** runs the three health checks read-only
  (service active, decision table renders, log tail) and prints a plain
  summary of what was applied vs skipped with the first command to run.
  `--reconfigure` shows every current value as the step default and names
  `--step <n|name>` for jumping anywhere; wizard-written conf lines are
  attributed to `agenty setup` (panel output byte-identical).

## 0.18.0 — 2026-12-12

- **Setup wizard core — `agenty setup`** (LOCA-49): the first face of the
  configuration wizard (PLAN-config-wizard §3–4) ships as a Go-only
  subcommand: a resumable 7-step engine with steps 1–3 live — guided
  welcome, vLLM endpoint + model pick (validated against the live engine
  probe), and Paca credentials + live project mapping (masked key entry,
  validated against the board before anything is written, single-entry
  merge into `mcp-keep.json` at mode 600 with `.bak-pre-wizard-*`
  backups). Steps 4–7 are scaffold — listed and resolved, refused
  politely until LOCA-50. Non-TTY starts never prompt (plan printed, exit
  0); `--yes` is the unattended face and a step that cannot validate
  refuses the run with nothing written; `--status` is read-only; a lock
  file refuses concurrent runs; the state file never carries secrets.

## 0.17.4 — 2026-12-12

- **Custom watchers — plan and design** (LOCA-48): the story plan for a
  third, user-defined watcher tier — `~/.config/agenty/watchers.d/<name>.conf`
  plus a prompt file, a generic runner engine (`agenty watchers
  check-due|list|status|run`, Go-only like `panel` and `tools`), an
  authoring CLI, panel API + a **Custom watchers** screen, and an
  every-minute systemd timer that fires each definition when due. Design
  produced before implementation on the "agenty — settings panel" canvas
  (frames 13–15; the component system grew additively with a clock glyph on
  NavItem and a WatcherRow). Outcome tasks LOCA-54…58 sit in the active
  sprint's Todo lane in dependency order; LOCA-58 is the final verification
  with the story procedure's Blocked-parking rule.

## 0.17.3 — 2026-12-12

- **Maintenance watcher coverage guard** (LOCA-47): the watcher secures a
  project only when it appears in both the board map (`paca-projects.json`)
  and `MAINT_TARGETS` (`maintenance.conf`). Drift in either direction was
  silent — a mapped project with no target never scans, a target with no
  board map can never file its findings. Every pass and `--status` now
  reports both directions (inert targets exempt), naming the file and the
  one-line fix; hermetic scenario M12 covers the guard. Enablement state
  verified on the machine: weekly timer enabled (first live fire Sunday
  04:00), all four registered projects covered, live conf refreshed with
  the LOCA-37 LTS floors.

## 0.17.2 — 2026-12-12

- **Plan for the configuration wizard** (LOCA-46): a step-by-step guided
  setup that takes a user from a fresh install to a working system — CLI
  (`agenty setup`, offered at install time and re-runnable to reconfigure),
  GUI (`agenty setup --gui`, or `[g]` at any CLI prompt, served by the panel
  backend with its existing PAM login and localhost-first guard), and a
  settings-menu face (`/ui/setup` plus a General-screen card) — all three
  faces driving one step engine over the config surface the panel already
  owns. Plan: `docs/PLAN-config-wizard.md`; design: doop canvas
  "agenty — settings panel" (frames 10 · Setup wizard — GUI, 11 · Setup
  wizard — CLI, 12 · Setup wizard — entry; new WizardStep component and a
  wizard glyph on NavItem); implementation split into LOCA-49…53 in the
  active sprint's Todo lane, ending in the verification task that parks
  itself in Blocked while the outcomes remain open.

## 0.17.1 — 2026-12-11

- **Panel sidebar footer matches the design frames** (LOCA-45): the footer's
  username line now renders `<user> @ <host>` and the role line `signed in via
  PAM`, per the doop Sidebar component's slot content (canvas "agenty —
  settings panel"). The shipped shell showed the bare machine username and a
  role line that hid the PAM-authenticated session; the fix is shell-only —
  all six screens share the one shell document — and `tests/panel.sh` now
  pins both footer lines on every screen's served shell, plus the absence
  of the old role markup.

## 0.17.0 — 2026-12-11

- **Panel Tools screen: categories, catalog browsing and refresh** (LOCA-43,
  fourth outcome of the plan in `docs/PLAN-pluggable-tools.md`): the settings
  panel gains a sixth screen, built against the doop design (canvas "agenty —
  settings panel", frame "7 · Tools") — tool categories as ordered chips with
  availability dots and the required mark, an Add-tool picker over the
  adapters' known ids, the browsing catalog (stars / license / verified per
  entry) whose Add buttons stay disabled for entries no registered adapter
  knows, and Refresh catalog wired to the collector. New API behind the
  session: `GET/PUT /api/tools`, `GET /api/tools/catalog`,
  `POST /api/tools/refresh`. Saves ride the shared `toolsSetContent` builder
  (CLI and panel validate verdict-for-verdict) and the panel's backup /
  idempotence contract; refresh failures are error bodies and never touch
  the local overlay. `tests/panel.sh` grows 18 hermetic checks for the new
  surface.

## 0.16.0 — 2026-12-11

- **Tool catalog: collector, committed curated data and CLI browse/refresh**
  (LOCA-42, third outcome of the plan in `docs/PLAN-pluggable-tools.md`):
  `bin/collect-tool-catalog` gathers real open-source MCP tools per category
  from the GitHub search API (stars ranking, per-category keyword filter,
  license rule, dedupe by repo) and publishes the catalog JSON atomically —
  offline-clean by contract: every fetch lands before anything is written,
  so a failed or offline run never leaves a partial file, and re-runs carry
  the `verified` date of existing entries forward (the date marks the last
  human pass, not the last collection). `config/tool-catalog.json` ships the
  first curated pass — 20 entries across project-management, design and
  browser, refined by hand because the collector is crude by design (PLAN
  §11); the smoke suite pins the entry shape and that the file's categories
  never drift from the collector's. New Go-only CLI: `agenty tools catalog
  [category]` browses the committed catalog merged with the local overlay
  (same-id entries replaced in place, overlay-only entries appended, the
  category marked `[overlay]`); `agenty tools refresh [--category <c>]`
  re-runs the collector into `~/.config/agenty/tool-catalog.local.json`.
  THE CONTRACT: the catalog and its overlay feed BROWSING only — resolution
  stays tools.json → adapters tree → MCP registration, and `tools set`
  keeps validating ids against the adapters alone (pinned by a smoke check).
  `install.sh` deploys the catalog to the share dir and the collector beside
  the binary; `uninstall.sh` removes both conservatively. Usage and the
  maintenance/curation procedure live in `docs/TOOL-CATALOG.md`.

## 0.15.0 — 2026-12-11

- **Pluggable tools: adapters registry and prompt placeholder rendering**
  (LOCA-41, second outcome of the plan in `docs/PLAN-pluggable-tools.md`):
  tool prose moves out of the prompt templates into the `adapters/` tree —
  each tool carries a `meta.json` (id, category, mcp-server, required flag)
  and a `rules.md` with the prose the templates used to hardcode (paca,
  doop, playwright ship). The templates (`prompt-pull.md`,
  `prompt-continue.md`, `CLAUDE.skeleton.md`) now hold
  `{{TOOLS.<category>}}` placeholders rendered at the prompt-production
  points (per spawn), so a `tools.json` or adapters-tree change reaches
  the next session without a redeploy. Two placeholder forms: block (the
  whole line becomes the resolved tool's rules) and inline (a substring
  inside the line, e.g. a numbered list item). An unresolved optional
  category omits its block silently; an unresolved required category still
  hits the LOCA-40 spawn refusal. A missing adapters tree, a missing
  rules.md or a malformed config logs a pinned warning to `watch.log` and
  never fails a spawn. Rendering lands in both runners (Go + bash oracle)
  behind byte-identical output, pinned by watcher suite s30–s32, parity
  fixture K and Go unit tests for the render contract plus shipped-data
  drift checks. `install.sh` deploys the adapters tree beside the binary
  and keeps seeding the templates verbatim (placeholders survive seeding).

## 0.14.0 — 2026-12-11

- **Categorized pluggable tools: resolver, spawn refusal and tools CLI**
  (LOCA-40, first outcome of the plan in `docs/PLAN-pluggable-tools.md`):
  `~/.config/agenty/tools.json` maps capability categories to ordered
  tool-id lists — order is priority, the first *available* tool wins, so a
  multi-tool list is a fallback chain. Availability is a file check (the
  tool's MCP server registered in `~/.claude.json`), never a launch.
  `project-management` is the required category: when it cannot resolve,
  the watcher refuses NEW sessions with the reason in the decision table,
  `watch.log` and per-project state — kills and rotations are unaffected.
  New Go-only CLI: `agenty tools list | set <category> <tool,…> | check
  [--probe]`; `set` validates ids, preserves the rest of the config and
  refuses emptying the required category without `--force`. `install.sh`
  seeds the config only when missing; a missing `tools.json` leaves the
  whole feature inactive, so installs that never opt in see no change.
  The resolver lands in both runners (Go + bash oracle) behind byte-identical
  refusal strings, pinned by watcher suite s27–s29, parity fixture J and the
  smoke CLI section.

## 0.13.2 — 2026-12-11

- **Story tasks get a standing procedure** (LOCA-39): plan document first,
  doop design before implementation, outcome tasks in the active sprint's Todo
  lane in dependency order, and a final verification task that parks itself in
  Blocked at its first run while outcomes remain open — recorded in
  `docs/STORY-PROCEDURE.md` and referenced from `CLAUDE.md` and the shared
  project skeleton, so larger stories never need restating.
- **Plan for categorized pluggable tools** (LOCA-39): the framework moves from
  hardcoded tool names to tool *categories* — ordered lists with priority
  fallback, a required `project-management` category, an optional `design`
  category, a committed open-source catalog with a collection script and
  local refresh, and `{{TOOLS.*}}` placeholders rendered into new sessions'
  prompts. Plan: `docs/PLAN-pluggable-tools.md`; design: doop canvas
  "agenty — settings panel" (frames 7 · Tools, 8 · Tools — CLI, 9 · Tools —
  resolution flow); implementation split into LOCA-40…44 in the active
  sprint's Todo lane.

## 0.13.1 — 2026-12-11

- **Every system prompt now names doop as the design tool and requires
  design-before-implementation** (LOCA-38): the worker prompts
  (`templates/prompt-pull.md`, `templates/prompt-continue.md` and both builtin
  fallbacks in `watchers/task-rotation/watch.sh` / `go/cmd/agenty/prompts.go`),
  the shared engineering ruleset (`templates/CLAUDE.skeleton.md`) and this
  repo's `CLAUDE.md` all carry a DESIGN TOOL rule — doop (which replaced
  penpot on 2026-12-07, LOCA-13) is the framework's design tool, and whenever
  a task involves design work (UI screens, visuals, mockups, wireframes,
  design files) the agent must use the doop MCP tools to produce or update
  the design **before implementing** it, treating the result as the reference
  for the code. The live `~/.config/agenty/prompt-*.md` copies were refreshed
  from the new templates at deploy (previous copies kept as
  `*.bak-pre-doop-*`). New smoke section **design-tool prompts (LOCA-38)**
  guards all six sources, checks each builtin individually and keeps the Go
  copies byte-identical to the bash oracle (TDD: red on all six sources
  before the rule landed).

## 0.13.0 — 2026-12-10

- **Maintenance watcher: one dedicated sprint per board, critical findings
  straight to Todo** (LOCA-37, operator directive): the watcher now always
  searches each watched project's board for the **Maintanance** sprint
  (case-insensitive exact-name match) and **creates it when missing**, so
  every project complies automatically on its next scheduled pass. Boards
  that already carry the LOCA-4-era **Maintenance** sprint keep it as a
  legacy alias — no rename, no duplicate, no orphaned tasks. Findings are
  routed by criticality: security-vulnerability fixes, dependency updates
  and tech-stack LTS upgrades are created **directly in the sprint's Todo
  lane**; everything else stays in **Backlog** under the unchanged idle
  activation gate.
- **Tech-stack LTS currency is back in scope** (LOCA-37): the watcher files
  `lts` findings for declared runtimes below the configured LTS floors —
  Node (`.nvmrc` / `package.json` `engines.node`, floor default 22) and the
  JVM (root `build.gradle(.kts)` toolchain declarations, floor default 21;
  floors tunable via `MAINT_NODE_LTS_MAJOR` / `MAINT_JAVA_LTS_MAJOR`). Pure
  file reads, no toolchain needed; unparseable declarations file nothing.
- **Git-flow guidance travels with every filed task** (LOCA-37): critical
  tasks carry the rule — full local verification FIRST (the project's gate
  suite green **and** the service verified fully working and compatible),
  then merge to the production branch; DigitalOcean App Platform projects
  (vodoravno, letterplop, future screeto and others) deploy automatically on
  merge to `master`, so an unverified change must never reach production.
  Regular watcher tasks keep the standard flow: full verification, merge to
  the integration branch (`develop` where it exists), operator-triggered
  deploy via a Paca task. Maintenance scope now also explicitly includes
  finding and fixing bugs that do not change the project in product
  perspective.
- Pinned hermetically: sprint lookup covers canonical / legacy / case
  variants and creation-on-missing (M09); LTS scans have their own
  scenarios for both stacks including the floor-not-met boundary (M10,
  M11); the critical-routing and idle-activation scenarios were reworked to
  the new lanes (M02, M03, M05). The shared project ruleset skeleton
  (`templates/CLAUDE.skeleton.md`) carries the new sprint, lane and
  git-flow wording, inherited by every project's CLAUDE.md.

## 0.12.3 — 2026-12-09

- **Panel failures speak in the panel's voice** (LOCA-36): every fatal on the
  panel path used to be printed through the watcher's error helper, so a
  panel refusal read `agenty watch: error: agenty panel: refusing to bind …` —
  a panel problem misattributed as a watcher problem in the logs, including
  the LOCA-32 bind-guard refusal that operators are told to act on. Panel
  fatals now have their own helper and read `agenty panel: error: …`, with
  the previously hand-written bind/serve failure lines brought into the same
  voice. The watcher's output is untouched (byte-identical, as the parity
  harnesses pin); the panel suite pins the new prefix on the bind-guard
  refusal and on an unknown option.

## 0.12.2 — 2026-12-09

- **Stopping the panel now ends the process** (LOCA-35): `agenty panel` used to
  fall through to the wrapper CLI after a graceful SIGINT/SIGTERM stop, so the
  stop line was followed by the wrapper running on the panel's leftover
  arguments. On a machine without `claude` on PATH that logged a confusing
  `agenty: error: claude not found in PATH` and exited non-zero — which the
  panel's systemd unit (opt-in, LOCA-33) turns into a restart loop on every
  clean stop, because its policy restarts on failure. On a machine that does
  have `claude`, the same path would have launched a Claude session after the
  panel had already stopped. The dispatch now returns, so a stopped panel exits
  0 and logs nothing but its own stop line. Pinned hermetically: the panel suite
  stops a running panel with each signal and asserts the exit code and the
  absence of any output after the stop line.

## 0.12.1 — 2026-12-09

- **The panel now shows the framework version it is actually running**
  (LOCA-34): `install.sh` stamps the `VERSION` file's value into the binary at
  build time (`-ldflags -X main.frameworkVersion`), and the About card on the
  General screen renders it beside the git build revision — so an operator can
  see from the browser which framework version the running panel carries,
  without SSHing in to read `VERSION`. The stamp is stable per checkout, so the
  cmp-based install idempotence is unaffected (a version bump changes the
  binary and triggers exactly one reinstall). Builds made outside the repo's
  install path — a plain `go build`, the test suites — carry no stamp and keep
  the honest `dev` fallback. Pinned hermetically: the panel suite proves a
  default build reports `dev`, a stamped build reports the injected value, and
  the About card reads it off the shell; the installer suite proves the deployed
  copy-mode binary is stamped with the repo's `VERSION`.

## 0.12.0 — 2026-12-09

- **The settings panel can run as a systemd user service — off by default**
  (LOCA-33): a new `agenty-panel.service` unit packages `agenty panel` with
  the watcher's house style (`%h`-portable paths, `Restart=on-failure`).
  Because the panel serves a PAM login and a config-write API on localhost,
  `install.sh` neither seeds nor enables the unit unless the operator opts in
  with `AGENTY_ENABLE_PANEL=1` — autostarting it would be a surprising
  attack-surface change, so the default is OFF (the decision is recorded in
  `docs/DESIGN.md` §16). An existing unit file is never overwritten: a file
  that differs from the repo template is left in place for the operator to
  resolve. `uninstall.sh` disables, backs up and removes the unit like the
  others, and keeps `~/.config/agenty`. The hermetic installer suite grows a
  fourth sandboxed HOME whose PATH carries a fake `systemctl` shim (the
  `tests/panel.sh` fake-sudo pattern), pinning: default install leaves the
  panel uninstalled and unenabled (with a watcher-enable control line proving
  the shim records enables), opt-in installs the template and enables it,
  re-runs are no-ops, a modified existing unit is never overwritten, and
  uninstall removes it with a backup while keeping config.

## 0.11.1 — 2026-12-09

- **The panel is localhost-first by enforcement, not by convention** (LOCA-32
  hardening): a non-loopback bind is refused unless the operator opts in
  explicitly with `PANEL_ALLOW_NON_LOOPBACK=1` (only `1`/`true` count — it
  fails closed), and even then it starts behind a loud warning. The guard
  checks the resolved bind, so `panel.conf` and the environment alike are
  covered and every restart path — the only way a bind change takes effect —
  passes through it. Session token lookups (valid / expiry / drop) are now
  constant-time: a full scan with `crypto/subtle` instead of a map's
  early-exit, so neither the work nor the timing of a lookup depends on which
  token matched, or whether one did.
- **The panel is documented as part of the framework**: `docs/DESIGN.md`
  gains section 16 — what it serves (screens and API surface), how the
  PAM-via-sudo sign-in and the in-memory sessions work, the line-preserving
  write/backup contract, the port/bind/TTL defaults and precedence, and the
  hardening list. The hermetic panel suite grows from 52 to 55 checks: the
  bind-guard refusal, the opt-in proceed-with-warning, and a loopback bind
  never tripping the guard.

## 0.11.0 — 2026-12-09

- **The settings panel gets its designed face** (LOCA-31, the UI half of the
  LOCA-26 design; the backend shipped as 0.10.0). Six screens — Login,
  Overview, General, Agent & Prompts, Watcher, MCP Servers — ship embedded in
  the binary as one shell document plus `app.css`/`app.js`, so the panel
  renders on a machine with no internet at all (zero network fetches; the
  font stacks fall back to system faces). The look is the phosphor-console
  system from the design canvas: warm-neutral dark ground, amber accent,
  mono for data. Deep links work: an unauthenticated visit to `/ui/watcher`
  returns there after sign-in.
- **A live status surface the config API never had** (`GET /api/status`):
  the exact read-only `agenty watch --status` sequence run in-process and
  serialized as JSON — per-project decisions and sessions, engine probe,
  watcher configuration, machine and panel facts, log tail. It leaves no
  artifact on disk (the panel skips even the CLI's state-dir mkdir), and one
  pass at a time, so a refresh storm cannot fan out probe bursts.
- **The watcher is operable from the panel**: pause/resume touch and remove
  the same `.agenty-watch-pause` marker `agenty watch --pause/--resume`
  uses — but only for folders already registered for watching, so the marker
  can never land on an arbitrary path — and register appends to
  `WATCH_SCAN_DIRS` through the same line-preserving writer the config API
  uses, backups and quoting included.
- **Stock prompts are one click away to restore**: the Prompts screen
  compares before writing and leaves a `*.bak-pre-panel-*` backup, the same
  idempotence contract the rest of the panel holds.
- **MCP servers are editable inline**, with the backend's secret contract
  intact: masked values everywhere, the `********` sentinel meaning "keep
  the stored value", rotated secrets never echoed. The editor shows the
  headers where the secrets actually live (an http server's Bearer token),
  which the masked list view had hidden.
- **Twenty new smoke checks** pin the UI surface (asset types, the
  `data-screen` route markers, the login form), the status contract, the
  registry ops including the unregistered-folder refusal, and prompt
  restore.

## 0.10.0 — 2026-12-09

- **The settings-panel backend lands: `agenty panel`** (LOCA-30, the
  backend for the LOCA-26 design; the UI ships as LOCA-31). A localhost-first
  HTTP server over the framework's config surface — watcher knobs, prompt
  files and the MCP allowlist — with a PAM login for the machine user and a
  read/write API behind it. Defaults: port 8420, bind 127.0.0.1, session
  lifetime 480 min, each overridable in `panel.conf` (file > environment >
  built-in defaults, the same precedence the watcher gives `watch.conf`).
- **Login verifies against the real PAM stack** (common-auth → pam_unix).
  The build is stdlib-only with CGO disabled, so libpam cannot be linked;
  instead verification goes through setuid `sudo -S -k true` — the password
  travels only on the stdin pipe, is never stored, logged or passed as an
  argument, and `-k` forces a fresh verification on every login. Foreign
  usernames and every failure answer one generic 401; a host without sudo
  fails closed with 503. Sessions are in-memory tokens (HttpOnly,
  SameSite=Strict cookie or bearer header) — a panel restart signs everyone
  out by design.
- **Writes preserve the config files' own grammar.** `watch.conf` edits go
  through a line-preserving writer: untouched lines keep their comments and
  quoting byte-for-byte, changed values keep their inline comment, and what
  the panel writes is pinned to parse through the watcher's own loader
  (unit test + live `agenty watch --status` check). Saving an unchanged
  value is a full no-op — no write, no backup — the same idempotence
  contract `install.sh` holds itself to; actual changes are atomic
  (temp+rename) and back up the old file as `*.bak-pre-panel-<UTC>`.
- **Secrets never leave the box.** MCP allowlist reads mask any
  secret-shaped key (TOKEN/SECRET/PASSWORD/APIKEY/…) as `********`; that
  sentinel on write means "keep the stored value", so rotating a secret is
  the only path that touches one, and a rotated value is never echoed back.
  Validation errors name the key, never the submitted value. Request logs
  carry method, path and status only — no bodies.
- **`tests/panel.sh` joins the gate**: a hermetic behavior suite (sandboxed
  HOME, a fake `sudo` on PATH — the binary carries no test backdoor — and a
  throwaway port) covering login, every config endpoint, backup and
  idempotence behaviour, secret hygiene in responses AND logs, and refusal
  of a second bind on a taken port. Like the watcher and parity suites it
  runs only in the full gate, never in the fast pre-commit pass.

## 0.9.0 — 2026-12-09

- **The two bash quirks the Go port mirrored in 0.7.0 are fixed, on both
  implementations** (LOCA-29, operator decision 2026-12-09). (1) Model
  validation: `AGENTY_MODEL=<id>` is now checked against the WHOLE served
  list — the old `jq -e '.data[].id == $m'` emitted one boolean per served
  model and its exit status followed the LAST one, so a valid model that was
  not last in the list died with a spurious "not served" error (the Go port
  mirrored the semantics until this release). (2) `agenty --list` shortens
  `$HOME`-relative session paths to `~/…` — the old `"${path/#$HOME/~}"` was
  an identity, because bash tilde-expands the REPLACEMENT of a parameter
  expansion, so the list always printed raw absolute paths; the fix escapes
  the tilde and the Go side mirrors the prefix replacement byte-for-byte.
- **An interactive start with more than one served model now asks which to
  use** (LOCA-29, same operator decision): a TTY-to-TTY start that is not
  watcher-automated (`LC_WORKER!=1`) prints the numbered list of served
  models and takes a pick — Enter (or EOF) takes the default (largest
  `max_model_len`, first wins ties), an invalid entry warns and re-asks.
  Watcher spawns, non-TTY runs and an explicit `AGENTY_MODEL` never prompt
  and stay deterministic. The resolved model rides into the tmux pane
  (`-e AGENTY_MODEL`), so the pane's inner `--in-session` run uses this
  process's choice instead of re-deriving one. The wrapper header comment
  now documents the real default — largest `max_model_len`, which is what
  `default_model_id` has always computed; the old "first entry" wording was
  stale.
- **Parity harness**: the two quirk pins flipped to pin the FIXED behavior
  (D11a whole-list validation, L1 `~/…` rendering with raw paths outside
  `$HOME`), and the picker is pinned end-to-end (D25a–e: pick-by-number with
  caps following the picked model, Enter→default, invalid re-ask,
  `LC_WORKER=1` never prompts, explicit model never prompts) with
  byte-identical pane text between the bash oracle and the Go binary. The
  picker cases run the runner under `timeout --foreground`: a plain
  `timeout` setpgid's the command out of the pane's tty-foreground process
  group, where its terminal read is stopped with SIGTTIN (found and verified
  during this task; production paths are unaffected).

## 0.8.0 — 2026-12-09

- **Watcher management is now opt-in per folder** (LOCA-27). A folder becomes
  watcher-managed only when the operator runs `agenty watch <folder>` for
  it: the command appends the folder to `WATCH_SCAN_DIRS` in `watch.conf`
  (append, idempotent — existing entries and trailing comments preserved,
  relative paths resolved, a missing folder dies before any write), and
  every discovery path — the marker sweep, tmux-session adoption and
  orphan-marker recovery — is gated against that registered set. Starting a
  project with `agenty` registers nothing; a folder nobody opted in is
  invisible to the watcher (no adoption, no recovery, no state file, no
  spawn, no decision row). This closes the 2026-12-08 doop incident, where an
  unregistered folder was adopted through a live session and spawned with
  the PULL prompt although nobody asked for it to be watched. The
  already-managed projects stay managed without re-registration — they are
  already listed in the live `watch.conf`, which *is* the registration.
  Orphan recovery still works for registered folders whose session or marker
  was lost. The pause valve (`.agenty-watch-pause`) stays as the
  operator-level override on top. Both implementations (the bash oracle and
  the Go binary) carry the same CLI surface byte-for-byte — identical exit
  codes, stdout and conf bytes — pinned by `tests/go-status-parity.sh`
  (fixture I + the CLI-registration parity block) and watcher scenarios
  S24–S26 (`tests/watcher.sh`: unregistered ignored, registered fully
  managed, registration CLI). `docs/DESIGN.md` §15 documents the model.

## 0.7.1 — 2026-12-09

- **Session names now use the `ag-` prefix** (LOCA-25). New tmux sessions
  are named `ag-<project>-<path hash>`, completing the rename away from the
  old framework name (renamed in v0.3.0). Sessions created before this
  release keep their `lc-` name and stay fully managed: the watcher and the
  wrapper recognise both prefixes wherever a session is matched, so a live
  `lc-` session is never double-spawned and its lost marker is still
  recovered. `agenty --new` refuses to start a second session for a project
  that already has one under either name. No operator action is needed at
  upgrade — existing sessions simply keep their old names until they are
  next rotated or recreated.

## 0.7.0 — 2026-12-09

- **Go port: the framework is now a single Go binary** (LOCA-24). The
  wrapper CLI and the watcher daemon were ported from bash to Go
  (`go/cmd/agenty`), one binary that dispatches `watch`/`--watch` to the
  daemon and everything else to the wrapper. Wire compatibility with the
  bash oracle is enforced by two differential parity harnesses in the smoke
  suite: `tests/go-status-parity.sh` (119 checks — state files, watch.log,
  board writes and typed prompts compared byte-for-byte across fixtures
  A–G, including live tmux scenarios) and `tests/go-wrapper-parity.sh`
  (84 checks — CLI output parity against `bin/agenty`). Both skip cleanly
  when no Go toolchain is reachable.
- **Cutover**: `install.sh` now detects a Go toolchain, builds the binary
  and deploys it at `~/.local/bin/agenty` in place of `bin/agenty` + the
  watcher script; the deployed `watch.sh` is retired with a backup.
  Identical rebuilds leave the live file untouched (cmp-based idempotence);
  with no toolchain the installer falls back to the bash code, with a
  warning. Link mode builds the git-ignored `go/agenty` and symlinks the
  live path at it, rebuilding only when Go sources are newer.
- **Watcher startup parity gap fixed**: the daemon now resolves `~/.local/bin`
  and the newest nvm node dir into PATH at startup, mirroring watch.sh's
  source-time block — the daemon's PATH flows into the tmux server and the
  panes it spawns.
- Two bash quirks are deliberately **mirrored, not fixed** (documented in
  code; the operator decides on real fixes, tracked on the board): the
  model-validation `jq -e` last-output semantics, and `--list`'s "~ path"
  substitution, which bash's tilde-expansion of the replacement turns into
  an identity no-op (raw absolute paths are always printed).

## 0.6.0 — 2026-12-08

- **Autopark churn guard: repeated deferrals now park the task instead of
  looping forever** (LOCA-28): when a worker is gated on an external
  condition (a quiet window in a sibling repo, an upstream merge), it defers
  by rewriting HANDOFF.md — and each rewrite reads as a fresh handoff, so the
  watcher killed and respawned the session every few minutes with zero
  progress on the task. The 2026-12-08 incident burned 35 deferral sessions
  in 5.5 hours while the In Progress lane stayed frozen and Todo tasks waited
  behind it. The rotation watcher now counts consecutive handoff rotations
  that produced no repo progress (git HEAD + working-tree fingerprint, with
  session artifacts filtered out) and, at `WATCH_AUTOPARK_STREAK` (default 3)
  of them, parks the project's single In Progress task to the Blocked lane
  with one audit comment. The rotation itself still proceeds, so the
  replacement session adopts the next workable task. A parked task is never
  orphaned: after `WATCH_AUTOPARK_RETRY` (default 2 h; the interval doubles
  per park of the same task, capped at 24 h) a valve returns it to Todo, so a
  false positive — design work that leaves no repo trace, say — self-heals.
  The guard fails open everywhere: no git repo, unmapped project, API failure
  or an ambiguous lane (zero or several In Progress tasks) means no park.
  This is the operator-approved deviation from "the watcher never does board
  work itself" (documented in watchers/README.md), limited to
  park/unparking the task the rotating session holds; selection, comments and
  completion remain worker work. New behavior scenarios S21/S22 in
  tests/watcher.sh; new knobs WATCH_AUTOPARK_STREAK / WATCH_AUTOPARK_RETRY /
  WATCH_AUTOPARK_RETRY_MAX (the built-in defaults are the recommended values,
  so no live config change is needed).

## 0.5.5 — 2026-12-08

- **mcp-doctor is repo-managed** (LOCA-16): the rotation-defense MCP
  diagnostic (`mcp-doctor <project-root> [--missing]`) moves from a
  hand-maintained live file into the repo as `bin/mcp-doctor`, and
  `install.sh` deploys it to `~/.local/bin/mcp-doctor` like the other
  entry points (copy mode, backed up on replace); `uninstall.sh` removes
  its repo link the same conservative way. New smoke checks cover syntax
  and the executable bit, its place in the installer matrix (copy mode,
  link mode, uninstall, link→copy transition), and a dry-run probe that
  runs the tool against a throwaway project dir — a marker-raising path
  can never land `.agenty-mcp-stale` in the repo (asserted) — and SKIPs
  cleanly when there is no live-session context. Why: the 2026-12-07
  rename (LOCA-14) had to edit the tool by hand to follow the new marker
  names; everything the repo deploys is versioned, tested and
  reproducible, and this tool was the exception.

## 0.5.4 — 2026-12-08

- **Language-migration research: Go recommended** (LOCA-23): new
  `docs/RESEARCH-language-migration.md` evaluates Go, Rust, Zig, Nim,
  Crystal and JVM/.NET-native AOT options against the framework's real
  workload (tmux process control, JSON state, vLLM metrics polling,
  CLI + daemon) and the task's requirements — typesafe, compiled,
  cross-platform, long-term support, easier maintenance. Recommendation:
  **Go** — stdlib covers the entire external footprint (os/exec,
  net/http, encoding/json replace tmux/curl/jq call sites), trivial
  cross-compilation to dependency-free static binaries serves the
  standalone-distribution goal, and the support/maintenance story is the
  strongest of the lightweight options; Rust is the runner-up where
  maximum typesafety outweighs iteration speed. The doc also records the
  honest limit — cross-platform reach is bounded by the tmux/systemd
  coupling, not the language — and sketches a phased, wire-compatible,
  reversible migration with open questions for the operator. ROADMAP
  gained a pointer section. Docs-only; no behavior change, no smoke
  check added. Patch bump.

## 0.5.3 — 2026-12-08

- **The mcp-keep template seeds the doop design slot** (LOCA-22): the
  2026-12-07 penpot→doop swap (LOCA-13) updated the live mcp-keep.json
  but not `config/mcp-keep.template.json`, so a fresh box created from
  the template silently lost the design slot and the operator had to
  hand-add the entry. The template now carries a doop entry
  (`type: http`, `headers.Authorization: <REPLACE_ME:DOOP_TOKEN>`) with
  the fleet's self-hosted URL `http://10.10.0.2:8004/mcp` hardcoded —
  stable shared infrastructure (the fleet hub's LAN IP, documented as
  canonical in docs/PLAN-standalone-distribution.md), unlike the
  per-machine token, which stays a placeholder. A new "mcp-keep template
  capability slots" smoke check guards one server per core capability
  slot (board paca / browser playwright / design doop) plus the
  placeholder pin — red before the entry, green after. Patch bump:
  config-template fix, no behavior change.

## 0.5.2 — 2026-12-08

- **Stale penpot references purged from the docs** (LOCA-21): penpot left
  every MCP config on 2026-12-07 (LOCA-13) and Doop — self-hosted HTTP MCP
  on port 8004 — replaced it for design work, but two docs still presented
  penpot as live: CLAUDE.md's credentials example ("Penpot password") and
  `docs/PLAN-standalone-distribution.md`'s design-slot passages (adapter
  dir, `PENPOT_*` env vars, `{{DESIGN_TOOL}}` → Penpot, tools.toml,
  milestones). The design-slot examples now reflect Doop's real shape;
  historical mentions stay as dated LOCA-13-tagged notes. A new
  "penpot hygiene" smoke check follows the nomenclature-check convention —
  no tracked doc presents penpot as live — red before the purge, green
  after. Patch bump: docs-only fix, no behavior change.

## 0.5.1 — 2026-12-08

- **`.mcp/` session artifacts are now git-ignored** (LOCA-20): the session
  workflow treats `.mcp/` as a gitignored session-artifacts directory
  (screenshots, MCP captures, reference diffs), but no ignore rule existed —
  `git status` showed it as untracked and a careless `git add -A` could
  commit them. The rule landed together with a smoke check guarding the
  actual ignore behavior (`git check-ignore`), red before the rule, green
  after. Patch bump: hygiene fix, no behavior change.

## 0.5.0 — 2026-12-07

- **Repo moved to `~/work/agenty`, off-machine backup added** (LOCA-5,
  operator directive): the checkout left its deliberately-unrenamed
  pre-rename directory (`~/work/local-claude`) for `~/work/agenty` — the
  decision the 2026-12-07 rename had left open — and `origin` now points at
  the Bitbucket remote `stamenkrumov/agenty` (credentialed URL, the
  sibling-project pattern), so the source of truth is backed up off-machine
  for the first time. Full history moved with it. The rename is now
  end-to-end: the Paca project is renamed `agenty` (project id and
  `LOCA-<n>` numbering unchanged), the live watcher config (scan dirs,
  project map, maintenance targets) and every tracked reference follow. The
  nomenclature-hygiene check lost its checkout-path exemption — an untagged
  old-path reference now fails like any other stray old-name string. Minor
  bump: a meaningful operational change (new home, new remote), not a fix.

## 0.4.1 — 2026-12-07

- **Dead penpot MCP plumbing removed** (LOCA-13): with penpot gone from
  every MCP config (Doop, self-hosted, replaced it for design work), the
  watcher's on-demand `needs_penpot` mount, the `AGENTY_PENPOT` env
  pass-through and the penpot entry in the informational MCP-settle loop
  were dead code; removed with dated comments. The lean-config pop is kept
  as a documented no-op because `mcp-keep.lean.json` is still generated
  from there. No behavior change.

## 0.4.0 — 2026-12-07

- **Dependency-maintenance watcher shipped** (LOCA-4, design signed off in
  LOCA-3): `agenty-maintenance.timer` fires weekly (Sun 04:00) and runs
  `maintenance.sh --once` behind the rotation watcher's idle signals
  (sustained zero-load engine samples + per-project backoff + a live
  `/metrics` probe as fail-safe backstop; bounded retry window, then the
  cycle is skipped). A pass scans the configured targets — Gradle via the
  versions-plugin injected through an init-script (no project-file edits),
  npm `outdated`/`audit`, pip — and files **one Paca task per finding** in
  the dedicated **Maintenance** sprint: fingerprint-deduped (a re-scan
  comments on the still-open task instead of duplicating), semver-major
  jumps flagged `BREAKING CHANGE` for a planning step before code, landed
  in Backlog and activated to Todo only when the product lanes are empty
  (human tasks never touched). Critical security findings also go out by
  mail; every pass mirrors a report to the state dir. The watcher is
  report-and-schedule only — it never edits code, commits, upgrades,
  restarts services or spawns sessions. New tunables and the target list
  live in `~/.config/agenty/maintenance.conf` (seeded by `install.sh`,
  never overwritten); `maintenance.sh --status` renders the plan and idle
  signal read-only, `--dry-run` proves a pass with zero board writes.
  Proven by 8 hermetic scenarios (m01–m08) in the watcher suite. Minor
  bump: a shipped capability, not a fix.

## 0.3.0 — 2026-12-07

- **Framework renamed local-claude → agenty** (LOCA-14, operator directive):
  the name is no longer tied to Claude and can admit pluggable agents later.
  The command is `agenty`, the watcher unit `agenty-watch`, the XDG locations
  `~/.local/{bin,share,state}/agenty` and `~/.config/agenty`, env vars
  `AGENTY_*`, protocol markers `.agenty-*`. The contract is preserved: same
  flags, prompts and board protocol; the Paca project keeps its historical
  name and `LOCA-<n>` numbering; the checkout directory is deliberately not
  renamed (a separate operator decision). `install.sh` gains a one-shot
  cut-over migration: stop + retire the old watcher unit, move the
  config/state/share dirs, rename protocol markers (state dir + every
  scanned project), refresh template-derived config from the renamed
  templates (secrets untouched; replaced artifacts kept as
  `*.bak-pre-rename-*`), retire the old command — idempotent, silent no-op
  once migrated; the marker rename re-runs on every install, so a straggler
  pre-rename marker heals on the next deploy. The watcher honours pre-rename markers through a
  transitional read-only fallback (after cut-over any old-name marker is a
  fresh pre-rename session's) and consumes markers from their actual path.
  New checks: nomenclature-hygiene guard, sandboxed migration test, watcher
  scenario S20 (legacy done marker). Minor bump: a shipped capability
  (rename + migration), not a fix.

## 0.2.1 — 2026-12-07

- **Dependency-maintenance watcher design revised** (LOCA-3): the design in
  `watchers/maintenance/README.md` is rewritten per the operator's redirect
  (LOCA-3 comment `aba1d878`, 2026-12-07) — the watcher now targets
  **dependency updates of the developed projects** (gradle/npm/pip: version
  currency + vulnerability patches) instead of box infrastructure. It runs
  on a weekly cadence in idle slots (idle state checked at run time against
  the rotation watcher's state), files its findings as Paca tasks in a
  **dedicated long-running Maintenance sprint** per project board —
  activated only when that project's product lanes are empty, so product
  work always wins and sprints stay clean — updates are implemented by
  ordinary worker sessions through each project's normal flow, and major
  breaking changes get a mandatory planning step written into the shared
  ruleset skeleton. `docs/ROADMAP.md` §1 updated to match. Docs-only: no
  code ships; implementation is LOCA-4, awaiting operator activation.
  Patch bump: a design-document revision, not a shipped capability.

## 0.2.0 — 2026-12-07

- **Shared engineering-ruleset skeleton** (LOCA-7): the workflow, board
  protocol, code-review, context-monitoring, handoff, TDD/test-quality,
  git-flow and deploy rules that were written per-project are extracted
  into `templates/CLAUDE.skeleton.md` — universal sections with
  `<PROJECT>` / `{{BOARD_WORKFLOW}}` placeholders plus explicit
  project-specific slots, so every watcher-managed project is built from
  the same standard and new projects inherit it from day one. A new
  hermetic smoke section guards the skeleton (red first, then the
  template): every universal section marker and the board-query and
  handoff anchors must survive, because a skeleton that silently loses a
  section under-specifies every project derived from it. Minor bump: a
  new shared capability (the skeleton + its check), not a fix.
- **Applied to vodoravno**: provenance note, canonical verification
  pipeline section (mutation guard noted as VODO-438), and new Deploy +
  Ground rules & safety sections, merged into `develop` (45a54427 →
  13379adc).
- **Applied to zasmeni**: full alignment of the shared sections
  (cross-check-only status IDs, canonical board-queries paragraph,
  never-stop-mid-task rule, code-review workflow, canonical context
  bands and handoff reader protocol, verification pipeline, Deploy +
  Ground rules & safety) — merged into `develop` (f11312f) — **and
  wired the commit-hook standard**: a new `.githooks/pre-commit` runs
  the incremental Gradle build on every commit (docs-only commits
  skip; one-time `git config core.hooksPath .githooks` per clone),
  proven by its own docs-only skip firing on the alignment commit.
- **Applied to value-screener**: deferred at first (a live worker
  session owned its `master` mid-SCRE-524), then applied once the
  project went quiet — the worker finished SCRE-524's verification and
  exited cleanly: the canonical MCP-first board workflow replaced the
  raw-API/`paca.sh` section (Screeto project facts kept; the obsolete
  "no Blocked status" workaround retired — the board's Blocked status
  exists since 2026-10-03), workflow steps 6–7 and the box-wide
  mutation-suspension note added, Deploy + Ground rules & safety
  sections appended — merged into `master` locally (8ea739d), not
  pushed (operator reviews sibling remotes).

## 0.1.4 — 2026-12-07

- **Prompt-submission verify fix for claude 2.1.337's `<pasted_content>`
  wrapper** (LOCA-11): since the 2026-12-06 CLI update, every prompt the
  watcher typed into a spawned session is recorded wrapped in
  `<pasted_content id="…">` tags, so the session-scoped prefix check never
  matched — every spawn logged "prompt not confirmed submitted after 3
  attempts" (51 such errors on Dec 6–7, every single one a false alarm)
  and the retry loop re-typed the full prompt into the already-working
  REPL, queueing up to two duplicate copies per worker. The check now
  strips the wrapper header and compares whitespace-normalised on both
  sides; a second guard ends the retry loop when the verify is
  inconclusive but the REPL is busy — a running turn means the Enter
  landed, so re-typing into it is always the harmful branch. New hermetic
  scenarios S18/S19 drive the interactive type/verify path end to end
  against a fake REPL that records the claude-2.1.337 wrapped shape
  (red first: 8 of the 9 new checks failed against the unfixed
  watcher), plus
  an `LC_WATCHER_ONLY` scenario filter for targeted iteration. Patch
  bump: a fix to the deployed watcher's spawn verification; the deploy
  surface (wrapper, watcher) is the point of the task.

## 0.1.3 — 2026-12-07

- **Hermetic watcher behavior test suite** (LOCA-10): `tests/watcher.sh` —
  71 checks over 17 scenarios exercising the task-rotation watcher's full
  behavioral surface without touching the live machine: discovery + PULL
  spawn, board-empty / Blocked-only / Epic-only / no-active-sprint decisions,
  fail-open spawns (API down, project unmapped), busy-engine gate,
  external-session exemption, handoff rotation (C-c → grace → kill →
  CONTINUE), done-marker rotation (board with work AND empty → PULL/backoff),
  zombie/stuck/stall reclaim, pause file, read-only `--status`. Everything
  is stubbed: per-scenario throwaway `$HOME`, a private tmux server (with
  the `$TMUX` scrub that keeps a suite run from killing the real server —
  the 2026-12-07 overnight incident), a stubbed `claude`/wrapper, and a
  stubbed board-REST + vLLM-metrics server. Wired into `tests/smoke.sh`, so
  the task-end gate runs it with the single gate command; the pre-commit
  hook skips it (`LOCAL_CLAUDE_SKIP_WATCHER_SUITE=1`) to keep commits on
  the fast checks. Patch bump: no runtime behavior changed — the deploy
  surface (wrapper, watcher, DESIGN.md) is untouched by this task.

## 0.1.2 — 2026-12-07

- **Smoke-suite hermeticity fix** (LOCA-12): the sandboxed
  installer/uninstaller tests could reach the real systemd user bus —
  `systemctl --user` prefers the inherited `DBUS_SESSION_BUS_ADDRESS` over
  the sandbox's empty `XDG_RUNTIME_DIR`, and a pre-commit gate run thereby
  stopped the live watcher (2026-12-07 11:54, rotation dead for every
  project until restarted by hand). Both sandboxes now scrub the variable;
  a new regression check asserts the bus is unreachable from inside the
  sandbox (red first via a read-only repro, green after).

## 0.1.1 — 2026-12-06

- **Copy-mode deploy restored** (operator request, LOCA-9): the repo is
  source-only again — the machine runs deployed copies, never the repo tree.
  `install.sh` is now mode-aware: a copy-mode run replaces leftover `--link`
  symlinks with real copies (backed up first); the old "already in place"
  check silently kept the repo tree live in copy mode. New smoke check
  covers the link→copy transition (red first, then green).
- **Watcher-managed** (LOCA-6 resolved = yes, LOCA-9): `~/work/local-claude`
  added to `WATCH_SCAN_DIRS` + `paca-projects.json` (repo seed and live
  config), priority pinned; Sprint 1 created and the prepared backlog
  activated into Todo so watcher sessions can implement it.
- Docs: CLAUDE.md / README / ROADMAP synced to copy-mode deployment and
  watcher management.

## 0.1.0 — 2026-12-06

- **Initial packaging.** The wrapper and the task-rotation watcher imported
  into git as the source of truth; modular layout (`bin/`, `watchers/`,
  `templates/`, `config/`, `systemd/`, `docs/`).
- **`install.sh`** (copy / `--link` modes; idempotent; config seeded only
  when missing; secret files never installed; systemd step skipped gracefully
  when no user manager is reachable) and **`uninstall.sh`**.
- **Live cutover**: the installed framework now runs from this repo in link
  mode; originals backed up as `*.bak-pre-repo-*`.
- **Verification pipeline**: `tests/smoke.sh` (syntax, executable bits,
  secrets hygiene, sandboxed installer/uninstaller functional tests, optional
  live-engine probe) and `.githooks/pre-commit` running it on every commit
  (docs-only commits skip).
- **CLAUDE.md**: git flow, TDD, verification pipeline, end-of-task deploy
  rules, board workflow, handoff protocol — aligned with the sibling
  watcher-managed projects.
- **Docs**: DESIGN.md, the standalone-distribution plan, ROADMAP.md;
  `watchers/maintenance/` design sketch for the planned idle security/LTS
  watcher.