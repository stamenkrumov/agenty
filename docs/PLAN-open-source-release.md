# Plan — open-source release preparation (LOCA-188)

**Date:** 2026-12-21 · **Story:** LOCA-188 · **Branch:** `feature/loca-188-open-source-audit`
**State audited:** `main` @ f6252e1, v0.93.0

## Problem

The framework runs today for a selected set of users on the operator's private
Bitbucket remote. The operator wants it open-sourced so other developers can
use and extend it. This story delivers the **audit of the current state** and
the **preparation plan**; the preparation work itself lands as outcome tasks
(§Outcome breakdown) pulled from the Open-Source Release sprint.

## Audit — current project state (2026-12-21)

Method: full scan of the tracked tree (224 files), the complete git history
(content scan of every commit), the installer's seeding behavior, and the
test suite's own assertions. No secrets were printed anywhere in this audit.

### Already release-ready

- **Secrets discipline holds.** No credential appears in the tracked tree or
  in any commit in history (full-history content scan clean; the smoke suite
  re-scans every commit). The real MCP allowlist (`config/mcp-keep.json`) is
  git-ignored; the tracked template carries `<REPLACE_ME>` placeholders only.
- **History is publishable.** No sensitive file was ever added
  (`mcp-keep.json`, `.env`, keys, PEMs — none in history), so no rewrite is
  needed before making the repo public.
- **README is accurate and current.** It describes what the system does today
  (Go cutover, copy-mode deploy, watcher rotation, catalogs, builder, MCP
  server) — no stale contradictions found.
- **The test suite is hermetic by construction** (throwaway `$HOME`
  sandboxes, no live daemon, no network) — it can run in CI with no secrets.
- **Portability hygiene:** systemd units use `%h` specifiers; no personal
  paths in `systemd/`, `adapters/`, `agents/`, or `templates/workflows/`.
- **Version discipline:** `VERSION` + `CHANGELOG.md` are the single source of
  truth and match at every deploy.

### Findings — operator-private data in tracked files (fix before publishing)

1. **`config/paca-projects.json` is the operator's real board map** — five
   project directories mapped to private Paca project UUIDs — and it is
   **tracked**. `install.sh` seeds it into `~/.config/agenty/` on every fresh
   install (the `seed_config` call, install.sh:672), so a new user would
   receive the operator's private map. Worse, `tests/smoke.sh` (~line 1134,
   added for LOCA-120) **asserts that the linux-phone entry seeds correctly** —
   the suite currently enforces the leak. The live machine is unaffected by a
   fix (seed-if-missing; its config already exists), but the tracked file, the
   seed source, and the assertion must all change together.
2. **`config/mcp-keep.template.json`** carries machine-specific absolute paths
   as its example server entries (`/home/i/work/taiga/...`,
   `/home/i/ai-server/unlimited-svg-mcp/server.py`). Placeholders, yes — but
   they identify the operator's box.
3. **`templates/watch.conf.example`** seeds `WATCH_SCAN_DIRS` with the
   operator's actual project directories plus a long LOCA incident-history
   comment. A generic example (`$HOME/work/my-project`) is what a new user
   needs.
4. **`CLAUDE.md`** is the internal engineering guide: board pins with real
   UUIDs, the private remote's name, machine-specific notes. It is tracked and
   would publish as-is. **Decision needed:** sanitize and publish (it is
   genuinely useful to contributors who run agenty-managed projects) or keep
   it internal. Recommendation: sanitize the private identifiers, keep the
   process value.
5. **`config/MUTATION-SUSPENDED.md`** is a machine-specific operator policy
   (this box's memory budget) that is tracked and seeded as config. It should
   not ship as a repo seed for other machines.
6. **Local `.git/config` (untracked, not repo content):** the `origin` remote
   URL embeds a Bitbucket app-password token. It never reaches a published
   tree — but the public-remote setup must not repeat the pattern (use a
   credential helper or SSH), and the token is worth rotating if the repo
   directory is ever shared.
7. **Cosmetic personal references:** `/home/i/...` example paths appear in
   shipped templates (`templates/prompt-continue.md`, `templates/prompt-pull.md`,
   `templates/skills/context-window.md`), Go test fixtures, and doc examples
   (`docs/DESIGN.md`). Not private per se, but they identify the operator's
   home directory in files that ship to strangers.

### Findings — missing release essentials

8. **No LICENSE** (and no license notice in the README). Nothing currently
   grants anyone rights to the code.
9. **No community files:** no `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, or
   `SECURITY.md`.
10. **No CI.** No workflow config exists. `tests/smoke.sh` is hermetic and
    ready to run as-is in CI with no secrets.
11. **README gaps for an external reader:** no License / Contributing /
    Security sections; the Requirements list names Paca and doop without
    spelling out that the board integration is Paca-specific today (see
    limitation 13) and that doop is optional.
12. **No public home or tag plan.** The repo exists only on the private
    Bitbucket remote; the public host, the repo name, a `v1.0.0` tag and
    release notes are all undecided.

### Known limitations (recorded, not blockers)

13. **Board integration is Paca-specific.** The watcher reads the Paca REST
    API and `PACA_API_KEY` is baked into the Go board client
    (`go/cmd/agenty/board.go`); the paca adapter is `required: true` in
    `adapters/paca/meta.json`. A pluggable board adapter is a roadmap-level
    product decision, explicitly **out of scope** for release preparation —
    but the README should state the dependency plainly.
14. **The doc corpus is internal development history.** `docs/DESIGN.md`,
    the `PLAN-*.md` files and `ROADMAP.md` carry operator paths, LOCA
    references and incident notes. They are honest history; the plan
    genericizes obvious personal paths in a sanitization pass and leaves the
    historical record intact.

## Concept

Make `git clone` + README a complete onboarding for a stranger: the license
grants rights, the seed configs carry no operator data, the community files
set expectations, and CI proves the gate green on every push. The publish
step itself (public remote, tag) comes last, after everything else has
merged — an open-source repo that still leaks private seeds would have to be
rewritten in public.

No UI/UX work is involved → no doop design phase (story procedure step 2 is
not applicable; recorded here per the procedure).

## Components → outcome breakdown

One task per outcome, created in dependency order in the Open-Source
Release sprint's Todo lane; task numbers ascend with pull order.

| # | Outcome task (title) | Depends on | Acceptance criteria (summary) |
|---|---|---|---|
| 1 | Add LICENSE + license notice | — (operator confirms choice; recommendation: Apache-2.0) | LICENSE at repo root; README License section; suite checks both; smoke green |
| 2 | Sanitize operator-private seed data | — | `config/paca-projects.json` tracked as a generic template (no real UUIDs/paths); install seeds the template; smoke assertion rewritten; `mcp-keep.template.json` + `watch.conf.example` genericized; live machine unaffected; smoke green |
| 3 | Community health files | — | `CONTRIBUTING.md` (dev setup, gate, branch flow), `CODE_OF_CONDUCT.md`, `SECURITY.md` (private disclosure path); README links them; suite checks presence |
| 4 | README + docs public-readiness pass | 1, 2, 3 | README gains License/Contributing/Security sections + explicit Paca/doop requirement note; `/home/i` examples genericized in shipped templates; CLAUDE.md disposition decided and executed; doc paths genericized |
| 5 | CI workflow | — | Workflow runs `tests/smoke.sh` on push/PR; no secrets needed (suite is hermetic); validated locally |
| 6 | Public remote + v1.0.0 tag | 1–5 | Operator decides host/visibility; remote configured without embedded tokens; `v1.0.0` tagged; release notes drafted from CHANGELOG |

Final **verification task** (created last, highest number): re-runs this
audit's checklist against the prepared repo — license present, no operator
private data in tracked files or seeds, community files exist, CI config
present, README complete. Lifecycle rule (per story procedure): at its first
run, if any outcome task is still open, it posts the outstanding list once on
itself and moves to **Blocked**; it is re-run once the outcomes land and may
then reach Done. It is never marked Done while outcome tasks remain open.

## Operator decisions needed

- **License** — recommendation: Apache-2.0 (patent grant); MIT acceptable if
  simplicity is preferred. The outcome task parks Blocked for confirmation if
  no answer arrives before it is pulled.
- **Public host + repo name** — GitHub (recommended: it has the CI ecosystem
  the workflow assumes) vs a Bitbucket mirror; move vs mirror of the private
  repo.
- **CLAUDE.md disposition** — sanitize-and-publish (recommended) vs keep
  internal.
- **History published as-is** — the audit found it clean; confirm no
  squash/rewrite is wanted.

## Out of scope

- Pluggable board adapters beyond Paca (limitation 13 — roadmap material).
- Git-history rewriting (history is clean; nothing to rewrite).
- Behavior changes of any kind — preparation touches license, docs, seed
  data, and CI only; the gate suite stays green throughout.

## Verification

The story's own gate: this plan committed on the story branch, merged,
deployed per the normal flow. The prepared repo's gate: the final
verification task above, which re-runs the audit checklist end to end.