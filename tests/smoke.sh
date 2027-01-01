#!/usr/bin/env bash
#
# tests/smoke.sh — the verification gate for the agenty framework.
#
# This suite IS the pipeline: it is what the pre-commit hook runs on every
# commit (minus the watcher behavior suite — the hook sets
# AGENTY_SKIP_WATCHER_SUITE=1 so commits stay on the fast checks), and
# what the task Done gate requires green exactly once at the end of a task
# (CLAUDE.md → Workflow / Verification pipeline).
#
# Hermetic by construction: every check runs against the repo files and
# throwaway $HOME sandboxes. It never touches the live install, the running
# watcher daemon, real config, or real credentials — safe on every commit.
# The only environment-dependent check is the optional live-engine probe,
# which SKIPs cleanly when no model engine is reachable.
#
# TDD rule (CLAUDE.md): a behavior change lands together with a check here
# that fails first, then passes with the implementation.
#
# Exit: 0 = no failures (skips allowed), 1 = at least one FAIL.

set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# LOCA-226: never inherit a git redirection or identity. When the pre-commit
# hook runs, git exports GIT_DIR (and companions) into the hook environment —
# from a worktree checkout GIT_DIR points at the worktree's gitdir INSIDE the
# host repo's .git, and every git command the suite runs then resolves against
# the host repo regardless of -C: a fixture `git init` re-initializes the host
# (setting core.bare=true in its shared config), `git config` writes the
# fixture identity into it, and fixture commits land on the checked-out
# branch (the 2026-12-22 incident: a worktree gate run polluted
# ~/work/agenty — bare=true, user.name=t, orphan fixture commits on the
# branch HEAD). Strip the whole set so every git invocation — the suite's
# own, the fixtures' and the Go test children alike — discovers from cwd/-C
# as usual. The regression scenario below pins this.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
      GIT_PREFIX GIT_CONFIG_PARAMETERS \
      GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE \
      GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

# LOCA-226: the host repo's config and HEAD must survive the run untouched.
# Snapshot now, compare just before the RESULT line; a fixture-trace canary
# fires here when an earlier (pre-fix) run already polluted the host.
hcfg226_name="$(git config --local user.name 2>/dev/null || true)"
hcfg226_email="$(git config --local user.email 2>/dev/null || true)"
hcfg226_bare="$(git config --local core.bare 2>/dev/null || true)"
hcfg226_head="$(git rev-parse HEAD 2>/dev/null || true)"
if [[ "$hcfg226_bare" == "true" ]] || [[ "$hcfg226_name" == "t" && "$hcfg226_email" == "t@e" ]]; then
  bad "host repo carries fixture traces (user.name='$hcfg226_name' core.bare='$hcfg226_bare') — LOCA-226 pollution from an earlier run; restore the config before trusting this gate"
fi

PASS=0; FAIL=0; SKIP=0
ok()   { PASS=$((PASS+1)); printf 'PASS  %s\n' "$*"; }
bad()  { FAIL=$((FAIL+1)); printf 'FAIL  %s\n' "$*"; }
skip() { SKIP=$((SKIP+1)); printf 'SKIP  %s — %s\n' "$1" "$2"; }

# LOCA-170: sandbox registry. Every throwaway directory the suite creates is
# made through smoke_sandbox(), which registers it in SMOKE_SANDBOXES; the
# single EXIT trap below removes the whole list. The pre-LOCA-170 design
# re-trapped per installer scenario and hand-maintained each trap's rm list:
# a re-trap silently dropped the variables it did not list, and a
# reassignment orphaned the old directory — one or more /tmp/tmp.* dirs
# leaked on every run. Registry + one trap: no creation site can be forgotten
# and reassignment is safe (old and new dirs are both registered).
SMOKE_SANDBOXES=()
smoke_sandbox() { local -n __sb_ref="$1"; __sb_ref="$(mktemp -d)"; SMOKE_SANDBOXES+=("$__sb_ref"); }
trap 'for d in "${SMOKE_SANDBOXES[@]}"; do rm -rf "$d"; done' EXIT

# LOCA-226: fixture git runner. Strips the git REDIRECTION variables per
# invocation, so a fixture repo stays inside its sandbox even when the
# environment is re-polluted mid-run (the worktree regression scenario below
# re-exports the hook shape on purpose; the entry-level unset above covers
# the inherited environment, this covers everything after it). Identity
# variables (GIT_AUTHOR_*/GIT_COMMITTER_*) are NOT stripped here — fixtures
# set dates/identities deliberately (m31_seed_repo pins commit dates with
# them) — the entry-level unset covers the inherited ones.
GIT_SANIT_VARS=(GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
                GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE
                GIT_PREFIX GIT_CONFIG_PARAMETERS)
git_fx() {
  local -a _e=(env); local _v
  for _v in "${GIT_SANIT_VARS[@]}"; do _e+=(-u "$_v"); done
  "${_e[@]}" git "$@"
}

# LOCA-267: builtin-prompt extraction without eval. Six scenarios below need
# the decoded text of watch.sh's two BUILTIN_*_PROMPT variables (the
# design-tool / board-reference content guards, and the byte-parity check
# against the Go oracle in prompts.go). The old idiom ran eval over the
# grep'd assignment lines inside a bash -c subshell six times; the
# maintenance watcher's SAST pass flags eval on an expansion on sight (rule
# sast-eval-injection — filed as LOCA-267 against this file). This helper
# feeds the same assignment lines to a subshell's stdin as script text
# instead: bash's own parser does the ANSI-C ($'...') decoding exactly as
# eval did, the trust boundary is unchanged (the repo-tracked oracle is the
# input either way), and the extracted bytes are identical — the parity
# checks below are the guard.
extract_builtin_prompts() {  # $1 = continue-prompt out file, $2 = pull-prompt out file
  { grep -E "^BUILTIN_(CONTINUE|PULL)_PROMPT=" watchers/task-rotation/watch.sh
    printf '%s\n' 'printf "%s" "$BUILTIN_CONTINUE_PROMPT" > "$X"' \
                  'printf "%s" "$BUILTIN_PULL_PROMPT" > "$Y"'
  } | X="$1" Y="$2" bash
}

SCRIPTS=(bin/agenty bin/mcp-doctor bin/collect-tool-catalog watchers/task-rotation/watch.sh watchers/maintenance/maintenance.sh
         watchers/maintenance/nvd.sh watchers/maintenance/ecosystems.sh
         install.sh uninstall.sh tests/smoke.sh tests/watcher.sh tests/notify.sh tests/audit.sh .githooks/pre-commit)

echo "== syntax =="
for f in "${SCRIPTS[@]}"; do
  if [[ ! -f "$f" ]]; then bad "missing script: $f"; continue; fi
  if bash -n "$f" 2>/dev/null; then ok "bash -n $f"; else bad "bash -n $f"; fi
done

echo "== executable bits =="
for f in bin/agenty bin/mcp-doctor bin/collect-tool-catalog watchers/task-rotation/watch.sh watchers/maintenance/maintenance.sh \
         install.sh uninstall.sh .githooks/pre-commit; do
  if [[ -x "$f" ]]; then ok "executable: $f"; else bad "executable: $f"; fi
done

echo "== secrets hygiene =="
# Credential-shaped strings must never be tracked. The template's
# <REPLACE_ME:...> placeholders deliberately do not match these patterns.
leaks="$(git ls-files -z 2>/dev/null | xargs -0 -r grep -lIE 'paca_[A-Za-z0-9]{20,}|BEGIN [A-Z ]*PRIVATE KEY|sk-[A-Za-z0-9]{20,}' 2>/dev/null || true)"
if [[ -z "$leaks" ]]; then
  ok "no credential-shaped strings in tracked files"
else
  bad "possible secrets tracked in: $(echo "$leaks" | tr '\n' ' ')"
fi
if git ls-files --error-unmatch config/mcp-keep.json config/mcp-keep.lean.json >/dev/null 2>&1; then
  bad "real MCP allowlists (mcp-keep*.json) are tracked in git"
else
  ok "mcp-keep*.json not tracked"
fi

echo "== sandbox-cleanup hygiene (LOCA-170) =="
# LOCA-170 sandbox-hygiene checks
# Every throwaway sandbox directory must be created through smoke_sandbox()
# — which registers it in SMOKE_SANDBOXES — and removed by the single EXIT
# trap near the top of this file. The pre-LOCA-170 design re-trapped per
# installer scenario and hand-maintained each trap's rm list: a re-trap
# silently dropped the variables it did not list (TMPHOME7, TMPHOME8) and a
# reassignment orphaned the old directory (TMPHOME6, TMPHOME8), leaking one
# or more /tmp/tmp.* directories per run. The scan removes this very block
# first (sed sentinel), so it never matches its own source lines.
sb_src="$(sed '/^# LOCA-170 sandbox-hygiene checks$/,/^# end LOCA-170 sandbox-hygiene checks$/d' "$ROOT/tests/smoke.sh")"
sb_untracked="$(printf '%s\n' "$sb_src" | grep -n 'mktemp -d' | grep -v '^[0-9]*:smoke_sandbox()' || true)"
if [[ -z "$sb_untracked" ]]; then
  ok "every sandbox directory is created through smoke_sandbox (registered for the EXIT trap)"
else
  bad "unregistered sandbox creation(s) in tests/smoke.sh: $(printf '%s' "$sb_untracked" | head -3 | tr '\n' ';')"
fi
sb_traps="$(printf '%s\n' "$sb_src" | grep -cE '^[[:space:]]*trap .*EXIT' || true)"
if [[ "$sb_traps" -eq 1 ]]; then
  ok "exactly one EXIT trap — the SMOKE_SANDBOXES registry cleanup"
else
  bad "tests/smoke.sh carries $sb_traps EXIT traps (want exactly 1 — per-scenario re-traps drop sandbox variables, LOCA-170)"
fi
# end LOCA-170 sandbox-hygiene checks

echo "== worktree sandbox regression (LOCA-226) =="
# INCIDENT 2026-12-22 (LOCA-226): a gate run from a git worktree checkout
# polluted the HOST repo. git exports GIT_DIR into the pre-commit hook's
# environment — from a worktree, GIT_DIR is the worktree's gitdir inside the
# host's .git — and every fixture git command then resolved against the host
# regardless of -C: the fixture `init` re-initialized the host (core.bare=
# true in its shared config), `config` wrote the fixture identity (t@e) into
# it, and fixture commits landed on the checked-out branch. Two hermetic
# controls pin the fix; both run against scratch repos, never $ROOT:
#   1) the simulation is real — bare git under the hook-shaped environment
#      DOES pollute (the control fails if git's behavior ever stops matching
#      the incident, which would make control 2 vacuous);
#   2) the suite's protected fixture path (git_fx) leaves a scratch host's
#      config, refs and worktree untouched under the same environment.
smoke_sandbox w226_host
smoke_sandbox w226_ctrl
smoke_sandbox w226_fix
w226_seed_host() { # $1=hostdir → a one-commit host repo on main
  git_fx -C "$1" init -q -b main
  printf 'seed\n' > "$1/README.md"
  git_fx -C "$1" add -A
  git_fx -C "$1" -c user.name=h -c user.email=h@e commit -qm "host: seed" >/dev/null 2>&1
}
# The hook shape (verified 2026-12-23): from a worktree, git exports
# GIT_DIR=<host>/.git/worktrees/<name>, GIT_INDEX_FILE=<gitdir>/index,
# GIT_PREFIX= and the committer's GIT_AUTHOR_* into the hook environment.
w226_hook_env() { # $1=gitdir → exports the hook-shape environment
  export GIT_DIR="$1"
  export GIT_INDEX_FILE="$1/index"
  export GIT_PREFIX=""
  export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@e
}
w226_fixture_ops() { # $1=fixture dir → the incident's fixture operation shape
  mkdir -p "$1"
  git_fx -C "$1" init -q -b main
  git_fx -C "$1" config user.name t
  git_fx -C "$1" config user.email t@e
  printf '9.9.9\n' > "$1/VERSION"
  git_fx -C "$1" add -A
  git_fx -C "$1" commit -qm "feat: first commit" >/dev/null 2>&1
}

# -- control 2: the protected path leaves the host untouched ----------------
w226_seed_host "$w226_host"
w226_host_head="$(git_fx -C "$w226_host" rev-parse HEAD)"
git_fx -C "$w226_host" worktree add -q -b w226-wt "$w226_fix/wt"
# the worktree's admin gitdir, queried — never assumed from the branch name
w226_host_gitdir="$(git_fx -C "$w226_fix/wt" rev-parse --absolute-git-dir)"
(
  w226_hook_env "$w226_host_gitdir"
  w226_fixture_ops "$w226_fix/fixture"
)
w226_name="$(git_fx -C "$w226_host" config --local user.name 2>/dev/null || true)"
w226_bare="$(git_fx -C "$w226_host" config --local core.bare 2>/dev/null || true)"
w226_count="$(git_fx -C "$w226_host" rev-list --all --count 2>/dev/null || echo X)"
w226_branch="$(git_fx -C "$w226_host" rev-parse w226-wt 2>/dev/null || echo X)"
w226_status="$(git_fx -C "$w226_fix/wt" status --porcelain 2>&1 || true)"
if [[ "$w226_name" != "t" && "$w226_bare" != "true" && "$w226_count" == "1" \
      && "$w226_branch" == "$w226_host_head" && -z "$w226_status" ]]; then
  ok "worktree regression: fixture git ops under the hook environment left the host config, refs and worktree untouched (LOCA-226)"
else
  bad "worktree regression: host polluted — user.name='$w226_name' core.bare='$w226_bare' commits=$w226_count branch=$w226_branch (want 1/$w226_host_head) worktree-status='$w226_status'"
fi

# -- control 1: the simulation is real — bare git DOES pollute ---------------
w226_seed_host "$w226_ctrl"
git_fx -C "$w226_ctrl" worktree add -q -b w226-ctrl "$w226_fix/ctrlwt"
w226_ctrl_gitdir="$(git_fx -C "$w226_fix/ctrlwt" rev-parse --absolute-git-dir)"
(
  w226_hook_env "$w226_ctrl_gitdir"
  mkdir -p "$w226_fix/ctrlfixture"
  git -C "$w226_fix/ctrlfixture" init -q -b main >/dev/null 2>&1
  git -C "$w226_fix/ctrlfixture" config user.name t >/dev/null 2>&1
  printf '9.9.9\n' > "$w226_fix/ctrlfixture/VERSION"
  git -C "$w226_fix/ctrlfixture" add -A >/dev/null 2>&1
  git -C "$w226_fix/ctrlfixture" commit -qm "feat: first commit" >/dev/null 2>&1
)
w226_ctrl_name="$(git_fx -C "$w226_ctrl" config --local user.name 2>/dev/null || true)"
if [[ "$w226_ctrl_name" == "t" ]]; then
  ok "worktree regression control: bare git under the hook environment pollutes as the incident described — the simulation is real"
else
  bad "worktree regression control: bare git did NOT pollute the scratch host — the hook-shape simulation no longer matches git's behavior; the LOCA-226 pin above would be vacuous"
fi

echo "== session-artifacts hygiene (LOCA-20) =="
# .mcp/ holds per-session MCP artifacts (screenshots, captures, reference
# diffs — e.g. .mcp/loca13-penpot/ from LOCA-13). The session workflow's
# clean-tree gate expects it to be ignorable; with no rule in place a
# careless `git add -A` could commit them (found during LOCA-13, fixed in
# LOCA-20). Guard the actual ignore behavior, not the literal line: red
# until the .gitignore rule lands (TDD, written before it).
if git check-ignore -q .mcp/probe/artifact.png 2>/dev/null; then
  ok ".mcp/ session artifacts are git-ignored"
else
  bad ".mcp/ is not git-ignored — session artifacts could be committed"
fi

echo "== nomenclature hygiene (LOCA-14 rename, LOCA-5 checkout move) =="
# Regression guard for the 2026-12-07 framework rename: no tracked file may
# carry the pre-rename name except CHANGELOG.md (historical entries) and
# lines tagged LOCA-14 (transitional shims, historical quotes) or LOCA-5
# (historical notes about the checkout move). LOCA-14 left the checkout path
# exempt while the repo directory stayed unrenamed (an operator decision
# then pending); LOCA-5 made that decision — the repo lives at
# ~/work/agenty — so the exemption is gone and an untagged reference to the
# old checkout path fails here like any other
# stray old-name string.
OLD_PAT='local-claude|LOCAL_CLAUDE'        # LOCA-14: the pre-rename framework name
legacy="$(git ls-files -z | xargs -0 -r grep -nIE "$OLD_PAT" 2>/dev/null | grep -v '^CHANGELOG\.md:' | grep -vE 'LOCA-(14|5)' || true)"
if [[ -z "$legacy" ]]; then
  ok "no stray pre-rename framework-name strings in tracked files"
else
  bad "stray pre-rename strings (tag transitional/historical lines LOCA-14 or LOCA-5): $(echo "$legacy" | head -3 | tr '\n' ' ')"
fi

echo "== penpot hygiene (LOCA-21) =="
# penpot left every MCP config on 2026-12-07 (LOCA-13); Doop (self-hosted
# HTTP MCP on port 8004) replaced it for design work. No tracked doc may
# present penpot as a live tool or credential — except CHANGELOG.md
# (historical entries) and lines tagged LOCA-13 (the removal) or LOCA-21
# (this purge), the same historical-exemption convention the nomenclature
# check above uses. Code files are out of scope on purpose: bin/agenty
# carries the functional cleanup pop (removes penpot if a stale config
# still has it) and dated benchmark notes, watch.sh and this file carry
# dated historical comments — accurate history, not claims of a live
# penpot. Red until the docs are purged (TDD, written before the fix).
# The catalog seeds (templates/workflows/, templates/skills/, LOCA-150) are
# out of scope for the same reason code files are: they carry the framework's
# prompt rules byte-exactly as the production lineage does (the rich
# templates they are cut from — the design-tool rule there is rendered from
# the adapters tree and says "never present or use penpot as a live tool", a
# prohibition, not a claim), and their bodies must stay byte-identical to
# those templates (the LOCA-157 byte-identity contract), so a line-level tag
# is not available to them.
penpot_docs="$(git ls-files | grep '\.md$' | tr '\n' '\0' | xargs -0 -r grep -niIE 'penpot' 2>/dev/null | grep -v '^CHANGELOG\.md:' | grep -vE '^templates/(workflows|skills)/' | grep -vE 'LOCA-(13|21)' || true)"
if [[ -z "$penpot_docs" ]]; then
  ok "no doc presents penpot as live (historical lines tagged LOCA-13/21)"
else
  bad "stale penpot references in docs (tag historical lines LOCA-13 or LOCA-21): $(echo "$penpot_docs" | head -2 | cut -c1-120 | tr '\n' ' ')"
fi

# LOCA-205: the per-source rule guards below (design-tool, task-pick,
# comment-thread, documentation-state) each grep this repo's own CLAUDE.md —
# but since LOCA-200 that file is MACHINE-LOCAL (gitignored; the boundary
# check further down enforces it stays out of the public tree), so a fresh
# tree and CI never see it and an unconditional grep failed the whole gate
# there ("grep: CLAUDE.md: No such file or directory" — the red badge on
# every push until LOCA-205). A source that is absent AND untracked is
# skipped (nothing to guard; the tracked sources keep their full guard and
# carry the rule everywhere the tree ships); an absent but TRACKED source
# still fails (a broken checkout must not pass). On the operator's box
# CLAUDE.md exists and keeps its full guard.
rule_guard_absent() { # $1=path → rc 0 when the file is absent and untracked
  [[ -f "$1" ]] && return 1
  ! git -C "$ROOT" ls-files --error-unmatch "$1" >/dev/null 2>&1
}

echo "== design-tool prompts (LOCA-38) =="
# The framework's design tool is doop (it replaced penpot on 2026-12-07,
# LOCA-13). LOCA-38: EVERY system-prompt source must state that and carry
# the design-before-implementation rule — whenever a task involves design
# work the agent must use doop before implementing. Sources guarded here:
# the design-tool skill seed (the placeholder carrier since the LOCA-157
# re-cut; the monolithic templates/prompt-*.md are frozen lineage anchors,
# no longer seeded — LOCA-158), the shared engineering ruleset skeleton,
# this repo's own CLAUDE.md, and both builtin-prompt fallback copies (the
# bash oracle in watch.sh and the Go verbatim copies in prompts.go, which
# its header says must never diverge: "change watch.sh and re-extract").
# Each builtin is checked individually (an edit landing in only one of the
# two must still fail) and byte-for-byte against its Go twin. Red until
# the prompts carry the rule (TDD, written before the fix).
dt_fail=0
for f in templates/AGENTS.skeleton.md CLAUDE.md \
         go/cmd/agenty/prompts.go watchers/task-rotation/watch.sh; do
  if rule_guard_absent "$f"; then
    skip "design-tool rule: $f" "absent + untracked (machine-local per LOCA-200)"
    continue
  fi
  if grep -qiE 'doop' "$f" && grep -qF 'before implementing' "$f"; then
    ok "design-tool rule present: $f"
  else
    bad "design-tool rule missing in $f (must name doop and require design before implementing)"
    dt_fail=1
  fi
done
# LOCA-41: the tool-category prose is not inlined — the prompt chain carries
# the {{TOOLS.design}} placeholder, which the runners render from
# adapters/doop/rules.md at spawn time. Since LOCA-157 the placeholder lives
# in the design-tool skill seed (the monolithic templates/prompt-*.md are
# frozen lineage anchors — no longer seeded, LOCA-158). The rule must still
# exist in the prompt chain, so the check follows the prose: placeholder in
# the seed + doop-before-implementing wording in the registry fragment.
for f in templates/skills/design-tool.md; do
  if grep -qxF '{{TOOLS.design}}' "$f" \
     && grep -qiE 'doop' "$ROOT/adapters/doop/rules.md" \
     && grep -qF 'before implementing' "$ROOT/adapters/doop/rules.md"; then
    ok "design-tool rule present: $f (via {{TOOLS.design}} → adapters/doop/rules.md)"
  else
    bad "design-tool rule missing in $f ({{TOOLS.design}} placeholder + adapters/doop/rules.md must carry the rule)"
    dt_fail=1
  fi
done
dt_bc="$(mktemp)"; dt_bp="$(mktemp)"
extract_builtin_prompts "$dt_bc" "$dt_bp"
for v in "$dt_bc" "$dt_bp"; do
  if [[ -s "$v" ]] && grep -qiE 'doop' "$v" && grep -qF 'before implementing' "$v"; then
    ok "builtin prompt carries the design-tool rule ($(basename "$v"))"
  else
    bad "a builtin prompt is missing the design-tool rule (or failed to extract)"
    dt_fail=1
  fi
done
for pair in "builtinContinuePrompt:$dt_bc" "builtinPullPrompt:$dt_bp"; do
  gconst="${pair%%:*}"; bvar="${pair##*:}"
  # LOCA-156: the constants are multi-line raw strings now (paragraph re-cut),
  # so the extraction is a range from the const line to the closing backtick —
  # which still handles the historical single-line form (a line matching both
  # range endpoints is a one-line range).
  gtxt="$(sed -n "/^const $gconst = \`/,/\`\$/p" go/cmd/agenty/prompts.go | sed '1s/^const [^=]* = `//; $s/`$//')"
  if [[ -n "$gtxt" && "$gtxt" == "$(cat "$bvar")" ]]; then
    ok "builtin parity (bash == Go): $gconst"
  else
    bad "builtin parity broken: $gconst in prompts.go differs from the watch.sh oracle"
    dt_fail=1
  fi
done
rm -f "$dt_bc" "$dt_bp"
[[ $dt_fail -eq 0 ]] && ok "all prompt sources carry the doop design-tool rule (LOCA-38)"

echo "== task-selection priority rule (LOCA-63) =="
# The worker task-pick rule the rotating sessions follow — encoded in the
# worker prompts and this repo's CLAUDE.md, not in watcher code (the daemon
# only detects that work exists; the session picks the task): pick by
# priority/importance when a priority is set, otherwise oldest by date.
# LOCA-63 — the old "highest importance first, then task number" had no date
# fallback, so an operator-set priority could be outranked by task number.
# Guarded per source (a rule landing in only some sources must still fail)
# and, for the builtins, per builtin: prompts.go is a verbatim copy of the
# watch.sh oracle (the parity check above ties them byte-for-byte), but each
# side is checked here too. Red until the rule lands (TDD, written first).
sel_fail=0
sel_marker="then oldest by date"
for f in CLAUDE.md templates/AGENTS.skeleton.md \
         templates/skills/work-process-pull.md templates/skills/work-process-resume.md \
         go/cmd/agenty/prompts.go; do
  if rule_guard_absent "$f"; then
    skip "task-pick priority rule: $f" "absent + untracked (machine-local per LOCA-200)"
    continue
  fi
  if grep -qF "$sel_marker" "$f"; then
    ok "task-pick priority rule present: $f"
  else
    bad "task-pick priority rule missing in $f (expect: highest importance (priority) first, then oldest by date)"
    sel_fail=1
  fi
done
sel_bc="$(mktemp)"; sel_bp="$(mktemp)"
extract_builtin_prompts "$sel_bc" "$sel_bp"
for v in "$sel_bc" "$sel_bp"; do
  if [[ -s "$v" ]] && grep -qF "$sel_marker" "$v"; then
    ok "task-pick priority rule present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "task-pick priority rule missing in a watch.sh builtin (or failed to extract)"
    sel_fail=1
  fi
done
rm -f "$sel_bc" "$sel_bp"
[[ $sel_fail -eq 0 ]] && ok "all task-pick sources carry the priority-then-date rule (LOCA-63)"

echo "== task-selection sprint order (LOCA-284) =="
# LOCA-284 — the 2027-01-01 linux-phone incident: the maintenance watcher
# files tasks into a standing PLANNED sprint, and when that sprint is NEWER
# than the project's ACTIVE sprint the old "walk ALL non-completed sprints
# newest-first" rule let it shadow product work sitting in the active
# sprint's Todo lane (the camera task waited ~70 min while two maintenance
# tasks were adopted instead). The fix: walk ACTIVE sprints first (newest-
# first within the class), then the remaining non-completed sprints (e.g.
# `planned`) newest-first — product work always wins, and the planned-sprint
# fallback keeps maintenance workable when there is no product work. Guarded
# per source exactly like the task-pick priority rule (LOCA-63) and the
# comment-thread rule (LOCA-173): a rule landing in only some sources must
# still fail; the builtins are extracted and checked individually, and the
# byte-parity check above ties the bash oracle to the Go copies. Red until
# the rule lands (TDD, written first).
sel284_fail=0
sel284_marker="active sprints first"
# the old ambiguous walk phrase (skills lineage) and the old builtin scope
# phrase — both must be gone from every guarded source after the fix
sel284_stale_walk="walk the active sprints **in newest-first order**"
sel284_stale_scope="CURRENT ACTIVE SPRINT only"
for f in CLAUDE.md AGENTS.md templates/AGENTS.skeleton.md \
         templates/skills/work-process-pull.md templates/skills/work-process-resume.md \
         go/cmd/agenty/prompts.go watchers/task-rotation/watch.sh; do
  if rule_guard_absent "$f"; then
    skip "task-selection sprint order: $f" "absent + untracked (machine-local per LOCA-200)"
    continue
  fi
  if grep -qF "$sel284_marker" "$f"; then
    ok "task-selection sprint order present: $f"
  else
    bad "task-selection sprint order missing in $f (expect: $sel284_marker — active sprints walked before the other non-completed sprints, LOCA-284)"
    sel284_fail=1
  fi
  if grep -qF "$sel284_stale_walk" "$f" || grep -qF "$sel284_stale_scope" "$f"; then
    bad "stale sprint-selection wording still in $f (LOCA-284 — the newest-non-completed-first walk let a newer planned maintenance sprint shadow active-sprint work)"
    sel284_fail=1
  fi
done
sel284_bc="$(mktemp)"; sel284_bp="$(mktemp)"
extract_builtin_prompts "$sel284_bc" "$sel284_bp"
for v in "$sel284_bc" "$sel284_bp"; do
  if [[ -s "$v" ]] && grep -qF "$sel284_marker" "$v" \
     && ! grep -qF "$sel284_stale_scope" "$v"; then
    ok "task-selection sprint order present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "a builtin prompt is missing the active-first sprint order or still carries the old scope wording (or failed to extract) (LOCA-284)"
    sel284_fail=1
  fi
done
rm -f "$sel284_bc" "$sel284_bp"
[[ $sel284_fail -eq 0 ]] && ok "all task-selection sources carry the active-first sprint order (LOCA-284)"

echo "== builtin fallback board-reference wording (LOCA-161) =="
# The builtin fallback prompts must point at the project's CLAUDE.md board
# rules WITHOUT naming a section: pre-LOCA-159 every managed project carried
# a "Paca Board Workflow" section, but a re-aligned project now carries a
# "Board pins" section instead (vodoravno is the reference, migrated
# 2026-12-19), so the named-section reference dangled in degraded spawns of
# re-aligned projects. The re-word drops the section name entirely ("the
# board rules in this project's CLAUDE.md") and resolves in both shapes.
# Guarded per lineage: the watch.sh oracle (extracted by the helper, like the checks
# above — the raw file escapes apostrophes as \') and the verbatim Go copies
# in prompts.go. The byte-parity check above ties the two together, but each
# side is checked individually: a stale name landing in only one lineage must
# still fail. Red until the re-word lands (TDD, written first).
bref_fail=0
bref_marker="board rules in this project's AGENTS.md/CLAUDE.md"
bref_gone="Paca Board Workflow"
for f in go/cmd/agenty/prompts.go; do
  if grep -qF "$bref_gone" "$f"; then
    bad "stale board-workflow section name still referenced in $f (LOCA-161)"
    bref_fail=1
  fi
  if grep -qF "$bref_marker" "$f"; then
    ok "builtin board-reference re-word present: $f"
  else
    bad "builtin board-reference re-word missing in $f (expect: $bref_marker)"
    bref_fail=1
  fi
done
bref_bc="$(mktemp)"; bref_bp="$(mktemp)"
extract_builtin_prompts "$bref_bc" "$bref_bp"
for v in "$bref_bc" "$bref_bp"; do
  if [[ -s "$v" ]] && grep -qF "$bref_gone" "$v"; then
    bad "stale board-workflow section name still referenced in a watch.sh builtin ($(basename "$v")) (LOCA-161)"
    bref_fail=1
  fi
  if [[ -s "$v" ]] && grep -qF "$bref_marker" "$v"; then
    ok "builtin board-reference re-word present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "builtin board-reference re-word missing in a watch.sh builtin (or failed to extract) (LOCA-161)"
    bref_fail=1
  fi
done
rm -f "$bref_bc" "$bref_bp"
[[ $bref_fail -eq 0 ]] && ok "builtins reference the live board rules without a section name (LOCA-161)"

echo "== instruction-file model (LOCA-213) =="
# AGENTS.md is the canonical project-instruction file for every watcher-managed
# project (the agents.md standard; read natively by claude-code >=2.1, opencode
# and pi — verified empirically on this machine 2026-12-23). A project carries
# AGENTS.md and NEVER a parallel CLAUDE.md: when both exist the agents diverge
# (claude-code reads CLAUDE.md and drops AGENTS.md; opencode/pi read AGENTS.md
# and drop CLAUDE.md), so the two-file shape gives different agents different
# instructions for the same project — drift the docs-state rule calls a defect.
# The one exception is this repo (LOCA-200, operator decision): public
# AGENTS.md + git-ignored private CLAUDE.md overlay carrying the operator's
# pins; claude sessions read the overlay (a superset of the public file).
# Guarded: the skeleton carries the new name and the old is gone; the live
# prompt sources (builtins + work-process skills) use the file-agnostic
# wording and no longer name CLAUDE.md alone; the README states the model.
# Red until the migration lands (TDD, written first).
if_fail=0
if [[ -f templates/AGENTS.skeleton.md ]]; then
  ok "instruction skeleton present: templates/AGENTS.skeleton.md"
else
  bad "templates/AGENTS.skeleton.md missing — the skeleton must carry the AGENTS.md name (LOCA-213)"
  if_fail=1
fi
if [[ -e templates/CLAUDE.skeleton.md ]]; then
  bad "templates/CLAUDE.skeleton.md still present — renamed in LOCA-213"
  if_fail=1
fi
for f in go/cmd/agenty/prompts.go watchers/task-rotation/watch.sh \
         templates/skills/work-process-pull.md templates/skills/work-process-resume.md; do
  if grep -qF 'AGENTS.md/CLAUDE.md' "$f"; then
    ok "instruction-file wording present: $f"
  else
    bad "instruction-file wording missing in $f (must reference AGENTS.md/CLAUDE.md — LOCA-213)"
    if_fail=1
  fi
  if grep -qF "this project's CLAUDE.md" "$f"; then
    bad "stale CLAUDE.md-only board reference still in $f (LOCA-213)"
    if_fail=1
  fi
done
if grep -qF 'canonical instruction file' README.md; then
  ok "README states the instruction-file model"
else
  bad "README does not state the AGENTS.md-canonical instruction-file model (LOCA-213)"
  if_fail=1
fi
[[ $if_fail -eq 0 ]] && ok "instruction-file model migrated (LOCA-213)"

echo "== comment-thread rule (LOCA-173) =="
# The comment-thread rule: a task's description is a snapshot — the operator
# answers a parked question in the task's comment thread, and may move the
# task back to a workable lane themselves (that move IS the operator's
# action). So a session must read the thread when it adopts a task, and check
# it before parking: never re-post an answered question, never re-park a
# task a human returned to a workable lane. LOCA-173: sessions re-parked
# answered tasks twice (agenty board #163) because no prompt source told
# them the thread exists and the description goes stale. Guarded per source,
# exactly like the design-tool (LOCA-38), task-pick (LOCA-63) and
# board-reference (LOCA-161) rules — a rule landing in only some sources must
# still fail; the builtins are extracted and checked individually, and the
# parity check above ties the bash oracle to the Go copies. Red until the
# rule lands (TDD, written before the fix).
ct_fail=0
ct_marker="list_task_activities"
for f in CLAUDE.md templates/AGENTS.skeleton.md \
         templates/prompt-pull.md templates/prompt-continue.md \
         templates/skills/work-process-pull.md templates/skills/work-process-resume.md \
         go/cmd/agenty/prompts.go watchers/task-rotation/watch.sh; do
  if rule_guard_absent "$f"; then
    skip "comment-thread rule: $f" "absent + untracked (machine-local per LOCA-200)"
    continue
  fi
  if grep -qF "$ct_marker" "$f"; then
    ok "comment-thread rule present: $f"
  else
    bad "comment-thread rule missing in $f (sessions must read the task's comment thread — LOCA-173)"
    ct_fail=1
  fi
done
ct_bc="$(mktemp)"; ct_bp="$(mktemp)"
extract_builtin_prompts "$ct_bc" "$ct_bp"
for v in "$ct_bc" "$ct_bp"; do
  if [[ -s "$v" ]] && grep -qF "$ct_marker" "$v"; then
    ok "comment-thread rule present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "comment-thread rule missing in a watch.sh builtin (or failed to extract) (LOCA-173)"
    ct_fail=1
  fi
done
rm -f "$ct_bc" "$ct_bp"
[[ $ct_fail -eq 0 ]] && ok "all prompt sources carry the comment-thread rule (LOCA-173)"

echo "== documentation-state rule (LOCA-95) =="
# General framework behavior (LOCA-95): the project documentation of every
# agenty-managed project must reflect the current project state — a task
# that changes behavior updates the affected docs in the same task, and a
# doc that contradicts the running system is a defect, not a note to leave
# behind. The rule is stated in every system-prompt source, exactly like the
# design-tool (LOCA-38) and task-pick (LOCA-63) rules: the docs-state skill
# seed (the lineage carrier since LOCA-157; the monolithic templates are
# frozen anchors, LOCA-158), the shared engineering-ruleset skeleton, this
# repo's CLAUDE.md, and both builtin-prompt fallback copies (the bash oracle
# in watch.sh and
# the Go verbatim copies in prompts.go — the byte-parity check above ties
# them together, so each side is guarded here individually). Each source is
# checked on its own: a rule landing in only some sources must still fail.
# Red until the rule lands (TDD, written before the fix).
doc_fail=0
doc_marker="must reflect the current project state"
for f in CLAUDE.md templates/AGENTS.skeleton.md \
         templates/skills/docs-state.md go/cmd/agenty/prompts.go \
         watchers/task-rotation/watch.sh; do
  if rule_guard_absent "$f"; then
    skip "documentation-state rule: $f" "absent + untracked (machine-local per LOCA-200)"
    continue
  fi
  if grep -qF "$doc_marker" "$f"; then
    ok "documentation-state rule present: $f"
  else
    bad "documentation-state rule missing in $f (expect the docs-must-reflect-current-state rule)"
    doc_fail=1
  fi
done
doc_bc="$(mktemp)"; doc_bp="$(mktemp)"
extract_builtin_prompts "$doc_bc" "$doc_bp"
for v in "$doc_bc" "$doc_bp"; do
  if [[ -s "$v" ]] && grep -qF "$doc_marker" "$v"; then
    ok "documentation-state rule present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "documentation-state rule missing in a watch.sh builtin (or failed to extract)"
    doc_fail=1
  fi
done
rm -f "$doc_bc" "$doc_bp"
[[ $doc_fail -eq 0 ]] && ok "all documentation-state sources carry the rule (LOCA-95)"

echo "== license (LOCA-197) =="
# Open-source release preparation (outcome 1/6, LOCA-197): the project ships
# under Apache-2.0 — the operator's choice, recorded in the LOCA-197 thread
# (2026-12-21, "Lets use Apache 2.0"). Guard the grant itself: the LICENSE
# file exists at the repo root carrying the Apache-2.0 text, and README.md
# names it in a License section, so a stranger sees the license from both
# the file and the front door. Red until the files land (TDD, written first).
if [[ -s "$ROOT/LICENSE" ]] && grep -q "Apache License" "$ROOT/LICENSE" && grep -q "Version 2.0" "$ROOT/LICENSE"; then
  ok "LICENSE present at the repo root with the Apache-2.0 text"
else
  bad "LICENSE missing at the repo root, or not carrying the Apache-2.0 text (operator-confirmed license, LOCA-197)"
fi
if grep -qiE '^#+.*license' "$ROOT/README.md" && grep -q 'LICENSE' "$ROOT/README.md"; then
  ok "README.md carries a License section referencing LICENSE"
else
  bad "README.md lacks a License section referencing the LICENSE file (LOCA-197)"
fi

echo "== community health files (LOCA-199) =="
# Open-source release preparation (outcome 3/6, LOCA-199): the project ships
# community health files — a contributor guide, a code of conduct and a
# private security-disclosure path. Each is guarded twice: present at the
# repo root and substantive (a line floor against empty stubs, plus a
# project-specific marker proving the file carries its actual content — the
# gate reference in CONTRIBUTING, the Contributor Covenant in the CoC, the
# vulnerability-reporting path in SECURITY). A dropped or gutted file must
# fail the gate. Red until the files land (TDD, written first).
community_fail=0
for f in CONTRIBUTING.md CODE_OF_CONDUCT.md SECURITY.md; do
  if [[ ! -s "$ROOT/$f" ]]; then
    bad "$f missing at the repo root (community health file, LOCA-199)"
    community_fail=1
  elif [[ $(wc -l < "$ROOT/$f") -lt 10 ]]; then
    bad "$f is an empty stub (< 10 lines) — community health files must carry substantive content (LOCA-199)"
    community_fail=1
  else
    ok "$f present at the repo root with substantive content"
  fi
done
if grep -q 'tests/smoke.sh' "$ROOT/CONTRIBUTING.md" 2>/dev/null; then
  ok "CONTRIBUTING.md points at the verification gate (tests/smoke.sh)"
else
  bad "CONTRIBUTING.md does not point at the verification gate (tests/smoke.sh) (LOCA-199)"
  community_fail=1
fi
if grep -qi 'contributor covenant' "$ROOT/CODE_OF_CONDUCT.md" 2>/dev/null; then
  ok "CODE_OF_CONDUCT.md carries the Contributor Covenant"
else
  bad "CODE_OF_CONDUCT.md does not carry the Contributor Covenant (LOCA-199)"
  community_fail=1
fi
if grep -qi 'vulnerability' "$ROOT/SECURITY.md" 2>/dev/null; then
  ok "SECURITY.md describes the vulnerability-reporting path"
else
  bad "SECURITY.md does not describe the vulnerability-reporting path (LOCA-199)"
  community_fail=1
fi
[[ $community_fail -eq 0 ]] && ok "all community health files present and substantive (LOCA-199)"

echo "== README public-readiness (LOCA-200) =="
# Open-source release preparation (outcome 4/6, LOCA-200): the README is the
# stranger's first read — it must carry the community sections (Contributing,
# Security, linking the LOCA-199 files) and spell out the requirement split
# (Paca board required — the board integration is Paca-specific today; doop
# optional). It must also stay free of operator-private data itself (the
# LOCA-198 check covers config/templates; this covers the README). A dropped
# section or a re-added personal path must fail the gate. Red until the
# sections land (TDD, written first).
readme_fail=0
if grep -qiE '^#+.*contributing' "$ROOT/README.md" && grep -q 'CONTRIBUTING.md' "$ROOT/README.md"; then
  ok "README.md carries a Contributing section linking CONTRIBUTING.md"
else
  bad "README.md lacks a Contributing section linking CONTRIBUTING.md (LOCA-200)"
  readme_fail=1
fi
if grep -qiE '^#+.*security' "$ROOT/README.md" && grep -q 'SECURITY.md' "$ROOT/README.md"; then
  ok "README.md carries a Security section linking SECURITY.md"
else
  bad "README.md lacks a Security section linking SECURITY.md (LOCA-200)"
  readme_fail=1
fi
REQ_TEXT="$(sed -n '/^## Requirements/,/^## [^R]/p' "$ROOT/README.md")"
# Proximity match (same sentence, no period between): the note must call
# Paca required and doop optional — a loose keyword grep would pass on the
# old text ("Optionally, a Go toolchain" lives in the same section).
if grep -qiE '(paca[^.]*required|required[^.]*paca)' <<<"$REQ_TEXT" \
  && grep -qiE '(doop[^.]*optional|optional[^.]*doop)' <<<"$REQ_TEXT"; then
  ok "README.md Requirements spell out the Paca-required / doop-optional split"
else
  bad "README.md Requirements lack the Paca/doop requirement note (LOCA-200)"
  readme_fail=1
fi
if ! grep -qE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|/home/i' "$ROOT/README.md"; then
  ok "README.md carries no board UUIDs or /home/i paths"
else
  bad "README.md carries operator-private data (LOCA-200)"
  readme_fail=1
fi
[[ $readme_fail -eq 0 ]] && ok "README is public-ready: community sections + requirement note + no private data (LOCA-200)"

echo "== README adapter list + OS support (LOCA-211) =="
# Open-source release preparation (LOCA-206 story, outcome O3): the README is
# the stranger's first read and must not claim more than the framework
# delivers. Two things are guarded: (1) the shipped agent-adapter list —
# derived from the registry (agents/*/meta.json, minus the _template starter)
# so a registry addition the README does not cover, or a README line the
# registry does not back, fails the gate; the section must cite the
# verification reports (docs/PLAN-adapter-verification.md) as its status
# source and point the extension path at docs/AGENT-PLUGINS.md. (2) the
# operating-system position — Linux with a systemd user manager supported
# today, Windows/macOS unsupported and untested, plus a future-plan
# statement. Red until the sections land (TDD, written first).
readme_agents_fail=0
AGENTS_SEC="$(sed -n '/^## Supported agents/,/^## [^S]/p' "$ROOT/README.md")"
if [[ -z "$AGENTS_SEC" ]]; then
  bad "README.md lacks a 'Supported agents' section (LOCA-211)"
  readme_agents_fail=1
else
  for agent_dir in "$ROOT"/agents/*/; do
    agent_name="$(basename "$agent_dir")"
    [[ "$agent_name" == "_template" ]] && continue
    agent_id="$(jq -r '.id // empty' "$agent_dir/meta.json" 2>/dev/null)"
    [[ -z "$agent_id" ]] && continue
    if grep -qF -- "$agent_id" <<<"$AGENTS_SEC"; then
      ok "README 'Supported agents' lists shipped adapter '$agent_id'"
    else
      bad "README 'Supported agents' omits shipped adapter '$agent_id' (LOCA-211)"
      readme_agents_fail=1
    fi
  done
  if grep -qF 'docs/AGENT-PLUGINS.md' <<<"$AGENTS_SEC"; then
    ok "README 'Supported agents' points the extension path at docs/AGENT-PLUGINS.md"
  else
    bad "README 'Supported agents' does not point at docs/AGENT-PLUGINS.md (LOCA-211)"
    readme_agents_fail=1
  fi
  if grep -qF 'docs/PLAN-adapter-verification.md' <<<"$AGENTS_SEC"; then
    ok "README 'Supported agents' cites the verification reports as its status source"
  else
    bad "README 'Supported agents' does not cite docs/PLAN-adapter-verification.md — status words must come from the reports, not guesses (LOCA-211)"
    readme_agents_fail=1
  fi
fi
OS_SEC="$(sed -n '/^### Operating systems/,/^## /p' "$ROOT/README.md")"
if [[ -z "$OS_SEC" ]]; then
  bad "README.md lacks an 'Operating systems' subsection (LOCA-211)"
  readme_agents_fail=1
else
  if grep -qiE 'linux' <<<"$OS_SEC" && grep -qiE 'systemd' <<<"$OS_SEC" \
    && grep -qiE 'supported today|today[^.]*supported|support[^.]*today' <<<"$OS_SEC"; then
    ok "README states Linux + systemd user manager as the supported platform today"
  else
    bad "README's OS position does not state Linux + systemd user manager as supported today (LOCA-211)"
    readme_agents_fail=1
  fi
  if grep -qiE 'windows' <<<"$OS_SEC" && grep -qiE 'macos|mac os|darwin' <<<"$OS_SEC" \
    && grep -qiE 'unsupported|untested' <<<"$OS_SEC"; then
    ok "README states Windows/macOS as unsupported and untested"
  else
    bad "README's OS position does not state Windows/macOS as unsupported and untested (LOCA-211)"
    readme_agents_fail=1
  fi
  if grep -qiE 'future plan|not scheduled|no port is scheduled|await' <<<"$OS_SEC"; then
    ok "README states a future-plan position for Windows/macOS"
  else
    bad "README's OS position lacks a future-plan statement for Windows/macOS (LOCA-211)"
    readme_agents_fail=1
  fi
fi
[[ $readme_agents_fail -eq 0 ]] && ok "README states the adapter list (registry-derived) and the OS-support position (LOCA-211)"

echo "== public instructions + private tree boundary (LOCA-200) =="
# Operator decision (2026-12-22, on LOCA-200): CLAUDE.md carries the board pins
# and machine specifics, so it stays on the machine and never reaches the public
# tree; AGENTS.md is the public instructions file — the same rules, sanitized of
# every private identifier. A re-tracked CLAUDE.md or an AGENTS.md that grows a
# board UUID must fail the gate. Red until the boundary lands (TDD).
if git -C "$ROOT" ls-files --error-unmatch CLAUDE.md >/dev/null 2>&1; then
  bad "CLAUDE.md is still tracked — it must stay out of the public tree (LOCA-200)"
else
  ok "CLAUDE.md is untracked (machine-local by operator decision)"
fi
if grep -q '^/CLAUDE\.md$' "$ROOT/.gitignore"; then
  ok ".gitignore keeps CLAUDE.md out of the tree"
else
  bad ".gitignore lacks the /CLAUDE.md entry (LOCA-200)"
fi
if [[ -s "$ROOT/AGENTS.md" ]]; then
  ok "AGENTS.md exists — the public instructions file"
  if ! grep -qE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|/home/i|stamenkrumov' "$ROOT/AGENTS.md"; then
    ok "AGENTS.md carries no board UUIDs, home paths or remote-owner names"
  else
    bad "AGENTS.md carries operator-private data (LOCA-200)"
  fi
  agents_fail=0
  for sec in 'Board and the per-task loop' 'Git flow' 'Verification gate' 'Deploy'; do
    grep -q "^## $sec" "$ROOT/AGENTS.md" || { bad "AGENTS.md lacks the '$sec' section"; agents_fail=1; }
  done
  [[ $agents_fail -eq 0 ]] && ok "AGENTS.md carries the process substance (loop, git flow, gate, deploy)"
else
  bad "AGENTS.md missing — the public instructions file (LOCA-200)"
fi

echo "== brand mark — Facet tile (LOCA-200) =="
# One mark on every surface: the repo asset (README logo + favicon source), the
# shell's embedded copy (byte-identical, so the panel and the public face never
# drift), and the social-preview raster for the repo icon. Red until the assets
# land (TDD).
brand_fail=0
for f in assets/agenty-icon.svg assets/social-preview.png go/cmd/agenty/webui/brand.svg; do
  if [[ -s "$ROOT/$f" ]]; then
    ok "$f present"
  else
    bad "$f missing (LOCA-200)"; brand_fail=1
  fi
done
if cmp -s "$ROOT/assets/agenty-icon.svg" "$ROOT/go/cmd/agenty/webui/brand.svg"; then
  ok "webui/brand.svg is the byte copy of assets/agenty-icon.svg"
else
  bad "webui/brand.svg drifted from assets/agenty-icon.svg (LOCA-200)"; brand_fail=1
fi
if head -c 8 "$ROOT/assets/social-preview.png" | grep -q 'PNG'; then
  ok "social-preview.png is a real PNG raster"
else
  bad "social-preview.png is not a PNG (LOCA-200)"; brand_fail=1
fi
if grep -q 'brand\.svg' "$ROOT/go/cmd/agenty/webui/index.html" \
   && grep -q '/ui/brand\.svg' "$ROOT/go/cmd/agenty/webui/app.css" \
   && grep -q 'webui/brand\.svg' "$ROOT/go/cmd/agenty/panel_ui.go"; then
  ok "the shell serves the mark (favicon link, brand-mark CSS, asset route)"
else
  bad "the shell does not serve the mark (LOCA-200)"; brand_fail=1
fi
[[ $brand_fail -eq 0 ]] && ok "brand mark wired on every surface (LOCA-200)"

echo "== README hero — logo, screenshot, CI badge (LOCA-200) =="
# Operator ask (2026-12-22): the README leads with the logo and a screenshot of
# the UI mode, and wears the CI badge the LOCA-201 workflow earns. The image
# files must exist in-repo, not hotlink anywhere. Red until the hero lands.
hero_fail=0
for f in assets/agenty-icon.svg assets/ui-screenshot.png; do
  [[ -s "$ROOT/$f" ]] || { bad "README hero asset missing: $f (LOCA-200)"; hero_fail=1; }
done
grep -q 'assets/agenty-icon\.svg' "$ROOT/README.md" || { bad "README does not show the logo (LOCA-200)"; hero_fail=1; }
grep -q 'assets/ui-screenshot\.png' "$ROOT/README.md" || { bad "README does not show the UI screenshot (LOCA-200)"; hero_fail=1; }
grep -q 'actions/workflows/ci\.yml/badge\.svg' "$ROOT/README.md" || { bad "README lacks the CI badge (LOCA-200)"; hero_fail=1; }
[[ $hero_fail -eq 0 ]] && ok "README hero: logo + UI screenshot + CI badge, all in-repo (LOCA-200)"

echo "== operator-message inbox sentence (LOCA-133) =="
# The prompt-level backstop of the mid-turn injection pipeline (plan
# docs/PLAN-session-chat-ui.md §2.4): the operator-messages skill seed (the
# lineage carrier since LOCA-157) and both builtin-prompt fallback copies
# (the bash oracle in watch.sh, the Go verbatim copies in prompts.go — the
# byte-parity check above ties them together) tell the session to check the
# operator-message inbox before
# adopting work and to treat text injected inside the marker protocol
# `[operator message — read and keep in mind] … [/operator message]` as
# standing guidance for the task, not a one-off question. Guarded per source
# and, for the builtins, per builtin: a sentence landing in only some
# sources must still fail. The marker wording is the drain's contract — the
# same string the watcher injects (watcher-suite S45–S48). Red until the
# sentence lands (TDD, written first).
inbox_fail=0
inbox_marker="read and keep in mind"
for f in templates/skills/operator-messages.md \
         go/cmd/agenty/prompts.go watchers/task-rotation/watch.sh; do
  if grep -qF "$inbox_marker" "$f"; then
    ok "operator-message inbox sentence present: $f"
  else
    bad "operator-message inbox sentence missing in $f (expect: check the inbox before adopting + the marker protocol wording)"
    inbox_fail=1
  fi
done
inbox_bc="$(mktemp)"; inbox_bp="$(mktemp)"
extract_builtin_prompts "$inbox_bc" "$inbox_bp"
for v in "$inbox_bc" "$inbox_bp"; do
  if [[ -s "$v" ]] && grep -qF "$inbox_marker" "$v"; then
    ok "operator-message inbox sentence present in a watch.sh builtin ($(basename "$v"))"
  else
    bad "operator-message inbox sentence missing in a watch.sh builtin (or failed to extract)"
    inbox_fail=1
  fi
done
rm -f "$inbox_bc" "$inbox_bp"
[[ $inbox_fail -eq 0 ]] && ok "all prompt sources carry the operator-message inbox sentence (LOCA-133)"

echo "== safe-operations skill (LOCA-239) =="
# The framework-level safety layer (story LOCA-233, plan
# docs/PLAN-secure-dangerous-ops.md §2–§3, C1–C3): every worker session
# receives the safe-operations skill at spawn — the boundary model (the
# git-tracked workspace is the autonomous zone; the framework's own
# documented machinery is pre-authorized), the destructive-operations
# catalog, the ask-first protocol (unattended: task comment + Blocked park;
# interactive: ask directly — never execute first and ask after), the
# notify-after protocol (the resolution comment is the audit surface; the
# existing event stream, DESIGN.md §18, reaches the enabled channels) and
# the autonomy-preservation rule (never ask about in-zone work). The skill
# is attached to both worker workflows — the production spawn lineage; the
# Go seeds section pins the composed prompt carries it verbatim
# (byte-identity + the attachment map). This section pins the pieces the
# byte-identity contract cannot: the seed file's frontmatter, the
# attachment in both workflows, and the protocol sections in the body —
# the anchors move with the skill, so a gutted body would still compose
# byte-identically; the markers are the guard. Red until the skill lands
# (TDD, written first).
so_fail=0
so_skill="templates/skills/safe-operations.md"
if [[ ! -f "$so_skill" ]]; then
  bad "safe-operations skill missing: $so_skill (the worker safety layer — LOCA-239)"
  so_fail=1
else
  # The catalog's parse contract: a frontmatter block carrying name + a
  # non-empty description (Validate() over the seeds pins the full parse).
  if [[ "$(head -1 "$so_skill")" == "---" ]] \
     && sed -n '2,10p' "$so_skill" | grep -qx -- '---' \
     && grep -qE '^name: safe-operations$' "$so_skill" \
     && grep -qE '^description: .+$' "$so_skill"; then
    ok "safe-operations skill: frontmatter carries name + description"
  else
    bad "safe-operations skill: frontmatter missing the name/description parse contract"
    so_fail=1
  fi
  # The body: one marker per protocol section — a removed or gutted section
  # fails its marker (the phrase is what the plan and the task description
  # name as required content).
  for so_m in "SAFE OPERATIONS" \
             "autonomous zone" \
             "pre-authorized" \
             "force-push" \
             "docker" \
             "post the question as a task comment" \
             "Never execute first and ask after" \
             "authorization for in-scope changes" \
             "resolution comment" \
             "event stream" \
             "Done-gate procedure" \
             "never ask about in-zone work"; do
    if grep -qF -- "$so_m" "$so_skill"; then
      ok "safe-operations skill body carries: '$so_m'"
    else
      bad "safe-operations skill body missing protocol content: '$so_m'"
      so_fail=1
    fi
  done
fi
# The attachment: both worker workflows carry it in their skills: lists
# (the position in the list is pinned by the Go seeds' order map).
for so_wf in templates/workflows/worker.md templates/workflows/worker-resume.md; do
  if grep -qxF -- '- safe-operations' "$so_wf"; then
    ok "safe-operations attached: $so_wf"
  else
    bad "safe-operations not attached in $so_wf (both worker workflows must carry it — LOCA-239)"
    so_fail=1
  fi
done
[[ $so_fail -eq 0 ]] && ok "safe-operations skill + attachment pinned (LOCA-239)"

echo "== quality-baseline skill (LOCA-279) =="
# The baseline contract (story LOCA-273, plan docs/PLAN-bootstrap-autosetup.md
# §4.5, O3): every worker session — and the maintenance workflow, the first
# attachment to that extension point — receives the quality-baseline skill at
# spawn: the pinned gate command is the only verification pipeline, the gate
# covers what it pins, the ratchet rule (never loosen a threshold to make a
# red build green), the incident-derived guard-test pattern and the
# no-duplicated-bootstrap-tasks rule. The Go seeds section pins the composed
# prompt carries it verbatim (byte-identity + the attachment map +
# TestSkillsSeedsQualityBaseline); this section pins the pieces the
# byte-identity contract cannot: the seed file's frontmatter and the
# contract markers in the body — the anchors move with the skill, so a gutted
# body would still compose byte-identically; the markers are the guard.
# Red until the skill lands (TDD, written first).
qb_fail=0
qb_skill="templates/skills/quality-baseline.md"
if [[ ! -f "$qb_skill" ]]; then
  bad "quality-baseline skill missing: $qb_skill (the baseline contract — LOCA-279)"
  qb_fail=1
else
  # The catalog's parse contract: a frontmatter block carrying name + a
  # non-empty description (Validate() over the seeds pins the full parse).
  if [[ "$(head -1 "$qb_skill")" == "---" ]] \
     && sed -n '2,10p' "$qb_skill" | grep -qx -- '---' \
     && grep -qE '^name: quality-baseline$' "$qb_skill" \
     && grep -qE '^description: .+$' "$qb_skill"; then
    ok "quality-baseline skill: frontmatter carries name + description"
  else
    bad "quality-baseline skill: frontmatter missing the name/description parse contract"
    qb_fail=1
  fi
  # The body: one marker per contract part — a removed or gutted part fails
  # its marker (the phrases are what the plan and the task description name
  # as required content).
  for qb_m in "QUALITY BASELINE" \
             "pinned gate command" \
             "only verification pipeline" \
             "ratchet rule" \
             "never loosen a threshold" \
             "incident-derived guard-test" \
             "do not duplicate a filed bootstrap task"; do
    if grep -qF -- "$qb_m" "$qb_skill"; then
      ok "quality-baseline skill body carries: '$qb_m'"
    else
      bad "quality-baseline skill body missing contract content: '$qb_m'"
      qb_fail=1
    fi
  done
fi
# The attachment: both worker workflows AND the maintenance workflow carry it
# in their skills: lists (the position in the worker lists is pinned by the
# Go seeds' order map; maintenance's whole prompt is the skill — pinned by
# TestSkillsSeedsSingleEmpty).
for qb_wf in templates/workflows/worker.md templates/workflows/worker-resume.md \
             templates/workflows/maintenance.md; do
  if grep -qxF -- '- quality-baseline' "$qb_wf"; then
    ok "quality-baseline attached: $qb_wf"
  else
    bad "quality-baseline not attached in $qb_wf (worker + maintenance workflows must carry it — LOCA-279)"
    qb_fail=1
  fi
done
[[ $qb_fail -eq 0 ]] && ok "quality-baseline skill + attachment pinned (LOCA-279)"

echo "== README safety disclaimer (LOCA-240) =="
# The operator's ask (story LOCA-233, plan docs/PLAN-secure-dangerous-ops.md
# §3 C4, §4 O2): the README carries the safety posture in a visible place
# near the top — running agenty in a virtual machine or a container is
# recommended for maximum safety, and even without a sandbox the risk is
# minimal with a capable model plus the framework's safety layer (the
# safe-operations skill: ask-before / notify-after for destructive operations
# outside the git-tracked workspace). Placement is part of the requirement —
# the callout must sit BEFORE "## What you get", because a disclaimer buried
# below the fold is not the visible place the operator asked for. Red until
# the callout lands (TDD, written first).
rd_fail=0
# The phrase markers: each one is content the task's acceptance criteria
# name — a removed or gutted callout fails its marker.
for rd_m in "virtual machine or a container" \
           "maximum safety" \
           "capable model" \
           "safety layer" \
           "safe-operations"; do
  if grep -qiF -- "$rd_m" "$ROOT/README.md"; then
    ok "README disclaimer carries: '$rd_m'"
  else
    bad "README disclaimer missing: '$rd_m' (LOCA-240)"
    rd_fail=1
  fi
done
# Placement: the disclaimer's first line must precede the "What you get"
# heading (the top-of-read requirement).
rd_callout_line="$(grep -nF 'virtual machine or a container' "$ROOT/README.md" | head -1 | cut -d: -f1)"
rd_head_line="$(grep -n '^## What you get' "$ROOT/README.md" | head -1 | cut -d: -f1)"
if [[ -n "$rd_callout_line" && -n "$rd_head_line" ]] && (( rd_callout_line < rd_head_line )); then
  ok "README safety disclaimer sits above 'What you get' (line $rd_callout_line < $rd_head_line)"
else
  bad "README safety disclaimer not placed before 'What you get' (LOCA-240)"
  rd_fail=1
fi
[[ $rd_fail -eq 0 ]] && ok "README safety disclaimer pinned (LOCA-240)"

echo "== DESIGN.md §23 safety model (LOCA-241) =="
# Story LOCA-233, plan docs/PLAN-secure-dangerous-ops.md §3 C5, §4 O3: the
# design document carries the safety model the way §18 carries the event
# stream — threat model, boundary model, the ask-first / notify-after
# protocols and their channels, the sanctioned carve-outs, and why the
# control is prompt-level now with sandboxing as the later enforcement
# layer. Red until §23 lands (TDD, written first).
d23_fail=0
d23="$ROOT/docs/DESIGN.md"
if grep -qE '^## 23\.' "$d23"; then
  ok "DESIGN.md carries the §23 heading"
else
  bad "DESIGN.md missing §23 — the safety model (LOCA-241)"
  d23_fail=1
fi
# The markers are scoped to the §23 region (heading → end of file, the
# section is appended last): a phrase that survives only in another
# section would not pin this one. Each marker is content the task's
# acceptance criteria name — a gutted section fails its markers.
d23_region="$(sed -n '/^## 23\./,$p' "$d23" 2>/dev/null)"
for d23_m in "threat model" \
             "unsandboxed" \
             "autonomous zone" \
             "ask-first" \
             "notify-after" \
             "carve-out" \
             "task.blocked" \
             "sandboxing" \
             "safe-operations" \
             "dependency-hygiene"; do
  if printf '%s\n' "$d23_region" | grep -qiF -- "$d23_m"; then
    ok "DESIGN.md §23 carries: '$d23_m'"
  else
    bad "DESIGN.md §23 missing: '$d23_m' (LOCA-241)"
    d23_fail=1
  fi
done
[[ $d23_fail -eq 0 ]] && ok "DESIGN.md §23 safety model pinned (LOCA-241)"

echo "== legacy prompt screen retired (LOCA-158) =="
# The operator's final shape for the catalog screens (task comment
# 2026-12-19): the legacy Agent & Prompts screen is retired — the Workflows
# screen is the prompt face, showing each workflow's full composed prompt
# with its sections separated; shipped seeds are protected from removal and
# can be reset to factory; the rotation knobs live on the Watcher screen.
# The product spawn chain is compose → builtin: the Go binary no longer
# reads the legacy prompt files (the bash oracle keeps its pre-retirement
# file hop as the parity harness's frozen reference — a fresh install does
# not seed the files, so the hop never fires on a new machine). Red until
# the retirement lands (TDD, written before the fix).
ret_fail=0
# 1. The screen is gone from the web UI: no nav entry, no renderer, no hub
#    deep link.
if grep -qF 'data-nav="prompts"' go/cmd/agenty/webui/index.html; then
  bad "LOCA-158: the panel nav still carries the Agent & Prompts entry"
  ret_fail=1
else
  ok "LOCA-158: nav entry retired (index.html)"
fi
if grep -q 'renderPrompts' go/cmd/agenty/webui/app.js; then
  bad "LOCA-158: app.js still carries the prompts screen renderer"
  ret_fail=1
else
  ok "LOCA-158: screen renderer retired (app.js)"
fi
if grep -qE "\['prompts'," go/cmd/agenty/webui/app.js; then
  bad "LOCA-158: the settings hub still deep-links the prompts screen"
  ret_fail=1
else
  ok "LOCA-158: hub deep link retired (app.js)"
fi
# 2. The API routes and handlers are gone from both faces.
if grep -qE 'api/config/prompts|api/prompts/restore|handlePrompts' \
     go/cmd/agenty/ui.go go/cmd/agenty/panel.go go/cmd/agenty/panel_status.go; then
  bad "LOCA-158: prompts API routes/handlers still registered"
  ret_fail=1
else
  ok "LOCA-158: prompts API retired (ui.go, panel.go, panel_status.go)"
fi
# 3. The Go spawn chain is compose → builtin: the legacy-file resolver is
#    gone from catalog_prompt.go.
if grep -qF 'resolveLegacyPromptFile' go/cmd/agenty/catalog_prompt.go; then
  bad "LOCA-158: the legacy prompt-file hop is still in the Go chain"
  ret_fail=1
else
  ok "LOCA-158: Go chain is compose → builtin (catalog_prompt.go)"
fi
# 4. install.sh no longer seeds the legacy prompt files, keeps the
#    customization migration (existing machines keep their edits), and
#    retires the copies a previous install left behind.
if grep -qE 'seed_config .*templates/prompt-(pull|continue)\.md' install.sh; then
  bad "LOCA-158: install.sh still seeds the legacy prompt files"
  ret_fail=1
else
  ok "LOCA-158: legacy prompt files no longer seeded (install.sh)"
fi
if ! grep -qF 'migrate_legacy_prompts' install.sh; then
  bad "LOCA-158: the customization migration must stay (existing edits survive)"
  ret_fail=1
else
  ok "LOCA-158: customization migration kept (install.sh)"
fi
if ! grep -qF 'bak-pre-retire' install.sh; then
  bad "LOCA-158: install.sh does not retire leftover legacy prompt files"
  ret_fail=1
else
  ok "LOCA-158: leftover legacy prompt files retired with a backup (install.sh)"
fi
# 5. The Workflows screen is the prompt face: protected shipped seeds with
#    a Reset to factory, and a compose preview that separates its sections.
if ! grep -qF 'Reset to factory' go/cmd/agenty/webui/app.js; then
  bad "LOCA-158: the catalog screens lack the Reset to factory affordance"
  ret_fail=1
else
  ok "LOCA-158: Reset to factory affordance present (app.js)"
fi
if ! grep -qF 'shipped · protected' go/cmd/agenty/webui/app.js; then
  bad "LOCA-158: shipped seeds lack the protected badge"
  ret_fail=1
else
  ok "LOCA-158: shipped · protected badge present (app.js)"
fi
if ! grep -qF 'csec-h' go/cmd/agenty/webui/app.js; then
  bad "LOCA-158: the compose preview does not separate its sections"
  ret_fail=1
else
  ok "LOCA-158: compose preview sections separated (app.js)"
fi
# 6. The rotation knobs moved to the Watcher screen (renderWatcher), and
#    the CLI grew the opt-in sectioned compose view.
if ! sed -n '/^async function renderWatcher/,/^}/p' go/cmd/agenty/webui/app.js \
     | grep -qF 'WATCH_ALLOW_ATTACHED_ROTATION'; then
  bad "LOCA-158: the rotation knobs are not on the Watcher screen"
  ret_fail=1
else
  ok "LOCA-158: rotation knobs live on the Watcher screen (app.js)"
fi
if ! grep -qF -- '--sections' go/cmd/agenty/workflows_cli.go; then
  bad "LOCA-158: the CLI compose lacks the opt-in --sections view"
  ret_fail=1
else
  ok "LOCA-158: CLI compose --sections present (workflows_cli.go)"
fi
# 7. The ui face's Configure group reads Workflows → Skills → Settings (the
#    catalog pair leads; the settings hub follows).
ui_nav="$(sed -n '/{{if eq .Face "ui"}}/,/{{else}}/p' go/cmd/agenty/webui/index.html)"
w_ln="$(printf '%s\n' "$ui_nav" | grep -n 'data-nav="workflows"' | head -1 | cut -d: -f1)"
s_ln="$(printf '%s\n' "$ui_nav" | grep -n 'data-nav="skills"' | head -1 | cut -d: -f1)"
g_ln="$(printf '%s\n' "$ui_nav" | grep -n 'data-nav="settings"' | head -1 | cut -d: -f1)"
if [[ -n $w_ln && -n $s_ln && -n $g_ln && $w_ln -lt $s_ln && $s_ln -lt $g_ln ]]; then
  ok "LOCA-158: Configure group order is Workflows → Skills → Settings (index.html)"
else
  bad "LOCA-158: Configure group order is not Workflows → Skills → Settings"
  ret_fail=1
fi
# 8. The docs name the new shape.
if ! grep -qF 'prompt face' docs/WEB-UI.md; then
  bad "LOCA-158: WEB-UI.md does not describe the Workflows screen as the prompt face"
  ret_fail=1
else
  ok "LOCA-158: WEB-UI.md describes the prompt face"
fi
[[ $ret_fail -eq 0 ]] && ok "legacy prompt screen fully retired (LOCA-158)"

echo "== worker types on the panel's Workflows screen (LOCA-217) =="
# The Worker types card (doop frame 56) renders the worker-type registry on
# the panel's Workflows screen: the fetch, the card, the per-link missing
# mark and its chip styles. The API half is pinned by the Go suite and the
# panel e2e suite (tests/panel.sh); these pins keep the UI renderer from
# drifting away from the API document it renders.
if grep -qF "api('/api/workers')" go/cmd/agenty/webui/app.js \
   && grep -qF 'Worker types' go/cmd/agenty/webui/app.js \
   && grep -qF 'l.missing' go/cmd/agenty/webui/app.js \
   && grep -qF '.wlink.missing' go/cmd/agenty/webui/app.css; then
  ok "LOCA-217: Worker types card renderer + missing-link mark present (app.js/app.css)"
else
  bad "LOCA-217: Worker types card renderer missing or drifted (app.js/app.css)"
fi

echo "== bootstrap audit area + dashboard baseline card (LOCA-280) =="
# LOCA-280 (story LOCA-273 outcome 4, plan docs/PLAN-bootstrap-autosetup.md
# §4.4): the bootstrap area joins the audit vocabulary (doop frame 63's rows
# carry an area chip and the filed setup task) and the dashboard grows its
# baseline card (frame 64). The writer, the endpoint and the lifecycle are
# pinned by the Go suite; these pins keep the renderers and the wiring from
# drifting away from the design they implement.
bs_fail=0
if grep -qF "api('/api/bootstrap/status')" go/cmd/agenty/webui/app.js \
   && grep -qF 'Project baselines' go/cmd/agenty/webui/app.js \
   && grep -qF 'data-au-task' go/cmd/agenty/webui/app.js \
   && grep -qF 'The filed setup task' go/cmd/agenty/webui/app.js \
   && grep -qF 'area-chip' go/cmd/agenty/webui/app.js \
   && grep -qF '.area-chip.boot' go/cmd/agenty/webui/app.css \
   && grep -qF '.bs-row' go/cmd/agenty/webui/app.css; then
  ok "LOCA-280: baseline card + audit area-chip renderers present (app.js/app.css)"
else
  bad "LOCA-280: baseline card / area-chip renderer missing or drifted (app.js/app.css)"
  bs_fail=1
fi
if grep -qF 'GET /api/bootstrap/status' go/cmd/agenty/panel.go \
   && grep -qF '"bootstrap"' go/cmd/agenty/audit.go \
   && grep -qF 'bootstrapSyncFindings' go/cmd/agenty/bootstrap_audit.go; then
  ok "LOCA-280: bootstrap area + endpoint + findings writer wired (audit.go/panel.go/bootstrap_audit.go)"
else
  bad "LOCA-280: bootstrap area / endpoint / writer missing or drifted"
  bs_fail=1
fi
[[ $bs_fail -eq 0 ]] && ok "bootstrap audit faces fully wired (LOCA-280)"

echo "== maintenance autonomy boundary (LOCA-144) =="
# The operator-approved boundary between what a maintenance worker lands
# autonomously and what needs the operator (LOCA-138 story, plan
# docs/PLAN-maint-autonomy-boundary.md, approval comment c30bd3a9): AUTO
# class — no operator gate — when a change is fully exercised by the gate
# suite, verified locally before the production merge, revertible with git
# alone and carries no license change; ASK AND BLOCK otherwise —
# framework-level majors, production-incompatibility risk, pre-release-only
# targets, credentials/external input. "Framework-level" is DEFINED (the
# application framework and build stack: Spring Boot, the Gradle plugin,
# Hibernate ORM, the JDK/Node LTS line) and its majors concentrate into one
# stack-migration plan per stack — one approval per migration. The
# classification must live where the worker reads it at task time: the
# maintenance task template the watcher posts with every filed task (the
# policy-travels-with-the-task pattern of LOCA-119/121). LOCA-159 re-cut:
# the shared skeleton's Dependency-maintenance copy was retired there — its
# process prose moved to the skills, and the maintenance policy travels with
# each filed task instead. The old undefined wording ("additionally await
# operator review") must be gone from the template. Red until the boundary
# lands (TDD, written first).
bnd_fail=0
for f in watchers/maintenance/maintenance.sh; do
  for marker in 'revertible with git alone' 'no license change' \
                'one stack-migration plan per stack' 'pre-release-only' \
                'credentials or external input' 'framework-level'; do
    if grep -qF "$marker" "$f"; then
      ok "autonomy-boundary marker present: $f — '$marker'"
    else
      bad "autonomy-boundary marker missing in $f: '$marker'"
      bnd_fail=1
    fi
  done
  if grep -qF 'additionally await operator review' "$f"; then
    bad "undefined 'additionally await operator review' wording still in $f — the defined boundary must replace it"
    bnd_fail=1
  fi
done
[[ $bnd_fail -eq 0 ]] && ok "the filed-task template carries the autonomy boundary (LOCA-144, LOCA-159 re-cut)"

echo "== stack-migration choreography markers (LOCA-146) =="
# Component 4 of docs/PLAN-maint-autonomy-boundary.md: the filing template in
# the maintenance watcher must carry the choreography's contract lines — the
# WAITING-ON gate every linked dependent carries, the one-approval-per-
# migration gate on the family main, the planning-step requirement (impact
# analysis + migration plan + rollback path) and the plan-document reference.
# The behavior itself is proven red-first by tests/watcher.sh M25/M27–M29;
# these markers guard the template text so a future edit cannot drop the
# contract wording from what gets filed. Red until component 4 lands.
chk146_fail=0
for marker in 'WAITING ON the main task' 'one approval per migration' \
              'impact analysis' 'rollback path' \
              'docs/PLAN-maint-autonomy-boundary.md'; do
  if grep -qF "$marker" watchers/maintenance/maintenance.sh; then
    ok "stack-choreography marker present in maintenance.sh: '$marker'"
  else
    bad "stack-choreography marker missing in maintenance.sh: '$marker'"
    chk146_fail=1
  fi
done
[[ $chk146_fail -eq 0 ]] && ok "stack-migration choreography markers present (LOCA-146)"

echo "== context-aware maintainer markers (LOCA-260) =="
# The operator's redirect (2026-12-30): the maintenance watcher is an
# AI-powered maintainer that runs regularly, watches each project in its own
# context, flags its own blind spots (including missing tools) and analyzes
# code for security — version currency is one input, not the job. The markers
# guard that the purpose statement, the detection layer, the toolgap findings
# and the SAST scan all live in the shipped code and docs, so a future edit
# cannot silently drop the contract. The behavior itself is proven red-first
# by tests/watcher.sh M38–M43. Red until the evolution lands (TDD).
m260_fail=0
[[ -f watchers/maintenance/ecosystems.sh ]] \
  && ok "LOCA-260: the ecosystems library ships" \
  || { bad "LOCA-260: watchers/maintenance/ecosystems.sh missing"; m260_fail=1; }
for marker in 'toolgap' 'MAINT_SAST' 'eco_detect' 'sast_scan' 'inert ecosystem'; do
  if grep -qF "$marker" watchers/maintenance/maintenance.sh; then
    ok "LOCA-260 marker present in maintenance.sh: '$marker'"
  else
    bad "LOCA-260 marker missing in maintenance.sh: '$marker'"
    m260_fail=1
  fi
done
if grep -qF 'AI-powered maintainer that runs regularly' watchers/maintenance/README.md; then
  ok "LOCA-260: the README states the maintainer purpose from the top"
else
  bad "LOCA-260: README purpose statement missing"
  m260_fail=1
fi
if grep -qF 'detect from contents' watchers/maintenance/maintenance.conf; then
  ok "LOCA-260: the conf template documents content-based detection"
else
  bad "LOCA-260: conf template detection wording missing"
  m260_fail=1
fi
[[ $m260_fail -eq 0 ]] && ok "context-aware maintainer markers present (LOCA-260)"

echo "== self-SAST: the repo must not trip its own scanner (LOCA-268) =="
# The maintenance watcher self-watches this repo (it sits in WATCH_SCAN_DIRS
# and paca-projects.json), and its SAST pass runs `git grep` over the repo's
# TRACKED files. A literal in the repo's own code or docs — a test fixture
# that plants a finding for a scanner scenario, a doc line that spells out a
# rule — is then flagged on EVERY pass: a self-referential false positive
# (LOCA-265 for the AWS key, LOCA-266 for shell injection, LOCA-267 for eval;
# LOCA-268 closed the family for chmod-777). Done tasks are closed history to
# the dedupe, so closing a filed task cannot stop the re-filing — this guard
# stops the family at commit time instead: it runs the SHIPPED scanner
# (sast_scan from watchers/maintenance/ecosystems.sh — the same code path the
# deployed watcher runs) over this repo and requires zero hits. The
# conventions it pins: a fixture that must plant a finding ASSEMBLES the
# literal from quoted fragments (the M40 pattern in tests/watcher.sh), and
# docs describe a rule without spelling its match.
if ! git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  skip "self-SAST scan" "not a git checkout — the scanner's tracked-file branch is the gate's reference"
elif [[ ! -f watchers/maintenance/ecosystems.sh ]]; then
  bad "LOCA-268: watchers/maintenance/ecosystems.sh missing — the self-SAST guard cannot run the shipped scanner"
else
  self_sast_hits="$(bash -c 'source ./watchers/maintenance/ecosystems.sh && sast_scan "$PWD"')"
  self_sast_rc=$?
  if [[ $self_sast_rc -ne 0 ]]; then
    bad "LOCA-268: the shipped scanner failed to run over this repo (rc=$self_sast_rc)"
  elif [[ -z "$self_sast_hits" ]]; then
    ok "LOCA-268: the repo trips none of its own SAST rules (shipped sast_scan over the tracked files)"
  else
    bad "LOCA-268: the repo trips its own SAST scanner — the maintenance watcher would file these on every pass:"
    while IFS= read -r line; do
      [[ -n "$line" ]] && printf '        %s\n' "$line"
    done <<< "$self_sast_hits"
  fi
fi

echo "== skills catalog naming note (LOCA-155) =="
# The skills catalog (story LOCA-148, plan docs/PLAN-skills-catalog.md —
# §2's "Naming note") is framework-level prompt composition: its units are
# "agenty skills" attached to "workflows". The agent CLIs have their own
# native "skills" concept (Claude Code skills; the no-skills flag and
# AGENTY_NO_SKILLS) and the two are unrelated — the plan requires the docs
# to say so explicitly, so neither a human nor a session confuses the
# catalog with the agent's own skills. The shared engineering-ruleset
# skeleton carries the note: every managed project's ruleset is built from
# it, so the distinction reaches every session's CLAUDE.md (LOCA-155's
# docs pass is where it lands). Red until the section lands (TDD, written
# first).
cat_note_fail=0
for marker in 'agenty skills' 'agent-native skills are a different thing'; do
  if grep -qF "$marker" templates/AGENTS.skeleton.md; then
    ok "skills catalog naming-note marker present: '$marker'"
  else
    bad "skills catalog naming-note marker missing in templates/AGENTS.skeleton.md: '$marker'"
    cat_note_fail=1
  fi
done
[[ $cat_note_fail -eq 0 ]] && ok "the skeleton carries the agenty-skills naming note (LOCA-155)"

echo "== watch help text is agent-neutral (LOCA-79) =="
# The `agenty watch --help` text is extracted verbatim from watch.sh's header
# comment block (lines 2-26) into go/cmd/agenty/usage.go — that file's header
# says so ("change watch.sh and re-extract"). Since LOCA-65 the framework
# launches any registered agent (claude-code, opencode, pi — LOCA-66), so a
# help line that hardcodes "claude" is simply wrong to an operator whose
# machine resolved a non-claude agent (LOCA-79). Guard BOTH surfaces — the
# oracle block and the Go copy — each individually: an edit landing in only
# one of the two must still fail. Red until the rewording lands (TDD,
# written before the fix).
help_fail=0
if sed -n '2,26p' watchers/task-rotation/watch.sh | grep -qi 'claude'; then
  bad "watch.sh usage block (lines 2-26) hardcodes 'claude' — the help text must speak agent-neutrally (LOCA-79)"
  help_fail=1
else
  ok "watch.sh usage block carries no hardcoded agent name"
fi
if grep -qi 'claude' go/cmd/agenty/usage.go; then
  bad "usage.go carries 'claude' — the Go copy of the help text must speak agent-neutrally (LOCA-79)"
  help_fail=1
else
  ok "usage.go carries no hardcoded agent name"
fi
[[ $help_fail -eq 0 ]] && ok "watch help text is agent-neutral (LOCA-79)"

echo "== mcp-keep template capability slots (LOCA-22, framework slot LOCA-255) =="
# The template a fresh box's mcp-keep.json is created from (install.sh never
# seeds it — the secret file stays out of the repo) must cover one server per
# core capability slot: framework (agenty — the framework's own MCP server,
# the mandatory core set LOCA-255 pins), board (paca), browser (playwright),
# design (doop).
# The 2026-12-07 penpot->doop swap (LOCA-13) updated the live mcp-keep.json
# but not the template (found during LOCA-21), so a fresh machine silently
# lost the design slot and the operator had to hand-add the entry. Guard the
# slot coverage so a future tool swap cannot leave the template behind again,
# and pin the doop auth value to a placeholder — a doop token need not match
# the credential-shaped patterns the secrets check above greps for. Red until
# the doop entry lands (TDD, written before the fix); the framework slot is
# red until the agenty entry lands in the template (LOCA-255, same TDD).
tpl="config/mcp-keep.template.json"
for pair in "framework:agenty" "board:paca" "browser:playwright" "design:doop"; do
  slot="${pair%%:*}"; srv="${pair##*:}"
  if grep -qE "\"$srv\"[[:space:]]*:" "$tpl"; then
    ok "template registers $srv ($slot slot)"
  else
    bad "template registers no $srv — the $slot slot is absent on a fresh box"
  fi
done
if grep -qE '"Authorization"[[:space:]]*:[[:space:]]*"<REPLACE_ME:[A-Z_0-9]+>"' "$tpl"; then
  ok "template's Authorization value is a <REPLACE_ME> placeholder"
else
  bad "template's Authorization value is missing or not a <REPLACE_ME> placeholder"
fi

echo "== engineering-ruleset skeleton (LOCA-7, re-cut by LOCA-159) =="
# templates/AGENTS.skeleton.md is the shared project ruleset every
# watcher-managed project is built from (LOCA-7). Since
# LOCA-159 the skeleton carries ONLY project-specific content: the common
# development process (board workflow, sprint model, task adoption, the
# per-task loop, handoff behavior, branch mechanics, verification discipline)
# lives in the agenty skills attached to the worker workflows
# (templates/skills/, composed into every worker prompt at spawn), and the
# skeleton points at them instead of duplicating them. This check guards the
# NEW contract: the skeleton exists, carries the pointer section, and keeps
# every project-specific section and placeholder a project application needs
# — a skeleton missing any of them silently under-specifies every project
# derived from it. The negative guards pin the drift the task removed: the
# heavy common-process sections must not creep back. (The pre-LOCA-159
# marker list guarded the old shape; re-cut with the skeleton — TDD, the
# check is red until the re-cut skeleton lands.)
skel="templates/AGENTS.skeleton.md"
if [[ ! -f "$skel" ]]; then
  bad "skeleton template missing: $skel"
else
  for marker in '<PROJECT>' '{{BOARD_WORKFLOW}}' '{{TOOLS.design}}' \
                '## Nomenclature' '## Process rules live in the skills' \
                '## Board pins' '## Per-task loop' '## Session handoff' \
                '## Commands' '## Local dev env files' '## Code Conventions' \
                '## Verification' '## Quality baseline' '## Git Flow' \
                '### Release tasks' \
                '## Ground rules & safety' \
                '<COVERAGE FLOORS' '<DRIFT-GUARD' \
                'list_task_statuses' 'HANDOFF.md'; do
    if grep -qF -- "$marker" "$skel"; then
      ok "skeleton carries: $marker"
    else
      bad "skeleton missing required marker: $marker"
    fi
  done
  for gone in '## Paca Board Workflow' '## Dependency maintenance' \
              '## Context Window Monitoring' '## Verification pipeline & Test Quality'; do
    if grep -qF -- "$gone" "$skel"; then
      bad "skeleton still carries the retired common-process section '$gone' — since LOCA-159 the skills carry it"
    else
      ok "skeleton no longer duplicates: $gone"
    fi
  done
fi

echo "== installer & uninstaller (sandboxed HOME) =="
# LOCA-24: when a Go toolchain is present the installer deploys the single
# Go binary (agenty = wrapper CLI + watcher dispatch in one file) and retires
# the deployed watch.sh. Detection mirrors install.sh's order but probes the
# REAL home (~/.local/go/bin/go — the sandbox HOMEs never carry a toolchain),
# and passes the toolchain to the sandboxes as an explicit AGENTY_GO override;
# hosts without a toolchain exercise install.sh's bash-fallback path and the
# legacy assertions below instead. GOCACHE is suite-shared so the one cold
# build (~7s) is paid once per run and every later build is a warm ~0.5s link.
SMOKE_GO=""
if [[ -n "${AGENTY_GO:-}" && -x "${AGENTY_GO:-}" ]]; then SMOKE_GO="$AGENTY_GO"
elif command -v go >/dev/null 2>&1; then SMOKE_GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then SMOKE_GO="$HOME/.local/go/bin/go"
elif [[ -x /usr/local/go/bin/go ]]; then SMOKE_GO="/usr/local/go/bin/go"
fi

# LOCA-61: gofmt cleanliness is a checked invariant of the tree — formatting
# drift is caught at commit time (the pre-commit hook runs this fast check)
# instead of by hand inside an unrelated diff. Mirrors the other Go checks'
# toolchain convention: silently skipped when no toolchain is reachable.
echo "== gofmt cleanliness (LOCA-61) =="
if [[ -n "$SMOKE_GO" ]]; then
  SMOKE_GOFMT="$(dirname "$SMOKE_GO")/gofmt"
  [[ -x "$SMOKE_GOFMT" ]] || SMOKE_GOFMT="$(command -v gofmt || true)"
  if [[ -z "$SMOKE_GOFMT" || ! -x "$SMOKE_GOFMT" ]]; then
    bad "gofmt not found next to the Go toolchain"
  else
    gofmt_drift="$("$SMOKE_GOFMT" -l go/ 2>/dev/null)"
    if [[ -z "$gofmt_drift" ]]; then
      ok "go tree is gofmt-clean"
    else
      bad "go tree not gofmt-clean: $(echo "$gofmt_drift" | tr '\n' ' ')"
    fi
  fi
fi

echo "== CLI presentation layer (LOCA-98) =="
# docs/PLAN-cli-ux-guidance.md §2/§3.1: the framework's terminal voice is
# implemented ONCE — go/cmd/agenty/cliui.go — so "apply the rules everywhere"
# is a property of the code rather than a per-command effort, and every later
# surface (LOCA-99…102) reuses it instead of hand-rolling its own banner. The
# rules pinned here are R2 (a guidance row carries its concrete value), R3
# (the discrete start-up banner) and R4 (colour only on a terminal — never into
# a pipe, a log file or the journal). The behaviour itself is the package's own
# unit test; the file guard below catches the layer never landing at all,
# which is the failure mode that would leave every surface reinventing it.
# SKIPs cleanly with no toolchain reachable, like the gofmt and parity checks.
# Red until cliui.go lands (TDD, written before it).
if [[ ! -f go/cmd/agenty/cliui.go ]]; then
  bad "go/cmd/agenty/cliui.go missing — the terminal voice has no single implementation"
elif [[ -z "$SMOKE_GO" ]]; then
  skip "cliui presentation layer" "no Go toolchain reachable"
else
  cliui_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestCLIUI' -count=1) >"$cliui_log" 2>&1; then
    ok "cliui pins the banner, the colour gate and the guidance rules"
  else
    bad "cliui rules failed:"
    sed -n '1,12p' "$cliui_log" | sed 's/^/  | /'
  fi
  rm -f "$cliui_log"
fi

echo "== agenty ui voice (LOCA-99) =="
# docs/PLAN-cli-ux-guidance.md §3.2–3.4: `agenty ui` is the first surface to
# speak the framework's voice — the start card carries the openable URL with
# its port, the sign-in model and how to stop; the bind warning names the
# exposure and the commands that narrow it; the help leads with what the
# command does. The rules pin as pure renderers (TestUiVoice*): the port must
# be in the guidance and no policy name or LOCA reference may reappear in the
# terminal copy. The journal side stays byte-identical — tests/ui.sh pins the
# piped startup lines and the terminal card over a pty. SKIPs cleanly with no
# toolchain reachable, like the cliui section above. Red until ui.go carries
# the card (TDD, written before it).
if [[ -z "$SMOKE_GO" ]]; then
  skip "ui voice rules" "no Go toolchain reachable"
else
  uivoice_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestUiVoice' -count=1) >"$uivoice_log" 2>&1; then
    ok "ui start card, bind warning and help carry the end-user voice"
  else
    bad "ui voice rules failed:"
    sed -n '1,12p' "$uivoice_log" | sed 's/^/  | /'
  fi
  rm -f "$uivoice_log"
fi

echo "== agenty panel voice (LOCA-100) =="
# docs/PLAN-cli-ux-guidance.md §3.5: `agenty panel` carries the same
# treatment as `agenty ui` on its localhost face — the start card with the
# openable URL with its port, the sign-in model and how to stop; the bind
# warning in plain words with the config-level ways to narrow it (the panel
# has no --local/--network flags); the help free of LOCA references and
# policy names. The rules pin as pure renderers (TestPanelVoice*): the port
# must be in the guidance and no policy name or LOCA reference may reappear
# in the terminal copy. The journal side stays byte-identical — tests/panel.sh
# pins the piped startup line, the bind-guard refusal and the terminal card
# over a pty. SKIPs cleanly with no toolchain reachable, like the ui voice
# section above. Red until panel.go carries the card (TDD, written before it).
if [[ -z "$SMOKE_GO" ]]; then
  skip "panel voice rules" "no Go toolchain reachable"
else
  panelvoice_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestPanelVoice' -count=1) >"$panelvoice_log" 2>&1; then
    ok "panel start card, bind warning and help carry the end-user voice"
  else
    bad "panel voice rules failed:"
    sed -n '1,12p' "$panelvoice_log" | sed 's/^/  | /'
  fi
  rm -f "$panelvoice_log"
fi

echo "== terminal surfaces voice (LOCA-101) =="
# docs/PLAN-cli-ux-guidance.md §2/§3.5/§6 outcome 4: the remaining terminal
# surfaces carry the framework's voice — the wrapper's model-select and
# session notices, the setup wizard's step header and entry banner, the
# watcher's pause/resume notices, and the terminal echo of watch.log notices
# (the journal copy never gets colour). The rules pin as pure renderers
# (TestTerminalVoice*): byte-identical when piped or unbranded (the parity
# world and every smoke pin ride on that), semantic colour on a terminal,
# and the new lines (banner, guide arrow) exist only on a branded terminal
# run. SKIPs cleanly with no toolchain reachable, like the voice sections
# above. Red until the surfaces carry the voice (TDD, written before it).
if [[ -z "$SMOKE_GO" ]]; then
  skip "terminal surfaces voice rules" "no Go toolchain reachable"
else
  tvoice_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestTerminalVoice' -count=1) >"$tvoice_log" 2>&1; then
    ok "wrapper, wizard and watcher notices carry the voice; piped bytes unchanged"
  else
    bad "terminal surfaces voice rules failed:"
    sed -n '1,12p' "$tvoice_log" | sed 's/^/  | /'
  fi
  rm -f "$tvoice_log"
fi

echo "== terminal voice audit (LOCA-103) =="
# docs/PLAN-cli-ux-guidance.md §2/§5, the story's final verification: the
# surface audit found R1's "no internal identifiers in the default surface"
# leaking into three places the per-surface renderer pins did not cover — the
# setup wizard's own copy, the tools usage text and the knob documents (the
# wizard echoes them at the prompt, the browser setup screen shows them as
# field hints). The fix landed with this guard: every non-test source file is
# scanned for LOCA- references in user-facing string literals, with only the
# machine-facing worlds the plan exempts allowed (comments, journal calls,
# the pinned technical bind warning, the board-comment and config-header
# markers, the agent-facing prompts). Red while any surface leaks (TDD).
# SKIPs cleanly with no Go toolchain reachable, like the sections above.
if [[ -z "$SMOKE_GO" ]]; then
  skip "terminal voice audit" "no Go toolchain reachable"
else
  va103_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestVoiceAudit' -count=1) >"$va103_log" 2>&1; then
    ok "no internal task references in terminal or screen copy"
  else
    bad "terminal voice audit failed:"
    sed -n '1,12p' "$va103_log" | sed 's/^/  | /'
  fi
  rm -f "$va103_log"
fi

echo "== CLI banner on every surface (LOCA-114) =="
# The operator's ask: the brand mark was visible only on the main
# invocation; every CLI output from agenty should carry the same mark in
# the same style. Two guarantees ride with it (R3/R4 in cliui.go, the
# LOCA-98/101 layer): the mark leads a terminal run ONCE, and a pipe, a
# log file or the journal gains no byte — the parity harnesses and every
# piped pin read that. Pinned as the package's own unit test
# (TestBannerEverySurface: the once-per-run rule, the TTY gate, the wiring
# of the watch/tools/agents/endpoints/watchers surfaces, and the wrapper
# keeping its stricter seeded-config gate) plus a binary-level run: the
# same command over a pty leads with the mark, the same command piped
# carries none. SKIPs cleanly with no toolchain reachable (the pty half
# also needs `script`). Red until the surfaces carry the mark (TDD,
# written before it).
if [[ -z "$SMOKE_GO" ]]; then
  skip "cli banner on every surface" "no Go toolchain reachable"
else
  b114_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestBannerEverySurface' -count=1) >"$b114_log" 2>&1; then
    ok "banner gate: once per run on a terminal, never in a pipe, every surface wired"
  else
    bad "banner gate rules failed:"
    sed -n '1,12p' "$b114_log" | sed 's/^/  | /'
  fi
  rm -f "$b114_log"

  # Binary-level run: a real pty (script) against a throwaway HOME, so the
  # gate's terminal side is exercised end to end — and the piped side is
  # exercised next to it, byte for byte the world the parity harnesses
  # pin. A missing `script` skips the half cleanly (ui.sh's convention).
  if ! command -v script >/dev/null 2>&1; then
    skip "cli banner pty run" "script(1) not available"
  else
    smoke_sandbox B114_SB
    if ! (cd go && "$SMOKE_GO" build -o "$B114_SB/agenty" ./cmd/agenty) >"$B114_SB/build.log" 2>&1; then
      bad "cli banner: go build failed: $(sed -n '1,5p' "$B114_SB/build.log" | sed 's/^/ | /' | tr '\n' ';')"
    else
      B114_HOME="$B114_SB/home"
      mkdir -p "$B114_HOME"
      # pty run: `script` gives the command a terminal; `env -i` keeps the
      # sandbox world (no real config, no WATCH_* leaks). timeout is the
      # backstop — every command here is short-lived.
      b114_pty() { # $1 = log; rest = the agenty argv
        local log="$1"; shift
        timeout 30 script -qec "env -i HOME='$B114_HOME' PATH='/usr/bin:/bin' '$B114_SB/agenty' $*" /dev/null >"$log" 2>&1
      }
      b114_pty "$B114_SB/pty-watch.log" watch --status; b114_rc=$?
      if [[ $b114_rc -eq 0 ]] && grep -qF "local agent framework" "$B114_SB/pty-watch.log"; then
        ok "watch --status over a pty leads with the mark"
      else
        bad "watch --status pty run: rc=$b114_rc mark-missing: $(sed -n '1,4p' "$B114_SB/pty-watch.log" | tr '\n' ';')"
      fi
      # The same command piped: the parity world — no mark, real output.
      env -i HOME="$B114_HOME" PATH="/usr/bin:/bin" "$B114_SB/agenty" watch --status >"$B114_SB/pipe-watch.log" 2>&1
      b114_rc2=$?
      if [[ $b114_rc2 -eq 0 ]] && [[ -s "$B114_SB/pipe-watch.log" ]] && ! grep -qF "local agent framework" "$B114_SB/pipe-watch.log"; then
        ok "watch --status piped gains no byte — the parity world is unchanged"
      else
        bad "piped watch --status changed: rc=$b114_rc2 size=$(wc -c <"$B114_SB/pipe-watch.log")"
      fi
      # A second surface family — agents list renders no start card of its
      # own, so the mark must lead it too.
      b114_pty "$B114_SB/pty-agents.log" agents list; b114_rc3=$?
      if [[ $b114_rc3 -eq 0 ]] && grep -qF "local agent framework" "$B114_SB/pty-agents.log"; then
        ok "agents list over a pty leads with the mark"
      else
        bad "agents list pty run: rc=$b114_rc3 mark-missing: $(sed -n '1,4p' "$B114_SB/pty-agents.log" | tr '\n' ';')"
      fi
    fi
    rm -rf "$B114_SB"
  fi
fi

echo "== usage.go <-> watch.sh parity (LOCA-86) =="
# Sister of the LOCA-79 wording guard above: usageText in go/cmd/agenty/
# usage.go is a mechanical extraction of watch.sh's usage block (lines 2-26,
# leading "# "/"#" markers stripped) and the file's header says so ("do not
# edit by hand: change watch.sh and re-extract") — but nothing enforced that
# contract until now: an edit landing in only one surface (or a botched
# re-extraction) ships a binary whose --help silently diverges from the
# oracle, and the help text is operator-facing. The Go literal carries \n /
# \uXXXX escapes (unlike prompts.go's raw-string constants, whose parity
# check above compares them directly), so the literal is decoded with the
# real toolchain (strconv.Unquote) and compared byte-for-byte against the
# oracle extraction — robust to any escape Go itself produces. SKIPs cleanly
# with no toolchain reachable, like the gofmt check. Red until this guard
# lands (TDD, written before the contract it enforces).
if [[ -z "$SMOKE_GO" ]]; then
  skip "usage.go parity" "no Go toolchain reachable"
else
  up_fail=0
  up_lit="$(sed -n 's/^const usageText = \(.*\)$/\1/p' go/cmd/agenty/usage.go)"
  up_helper="$(mktemp)"; up_helper="$up_helper.go"
  up_oracle="$(mktemp)"; up_decoded="$(mktemp)"
  cat > "$up_helper" <<'GOEOF'
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// stdin: one Go string literal; stdout: its decoded value.
func main() {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s, err := strconv.Unquote(strings.TrimRight(string(b), "\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(s)
}
GOEOF
  if [[ -z "$up_lit" ]]; then
    bad "usage.go: no single-line 'const usageText = \"...\"' literal found"
    up_fail=1
  elif ! printf '%s' "$up_lit" | "$SMOKE_GO" run "$up_helper" >"$up_decoded" 2>"$up_helper.err"; then
    bad "usage.go: usageText does not decode as a Go string literal: $(head -1 "$up_helper.err")"
    up_fail=1
  else
    sed -n '2,26p' watchers/task-rotation/watch.sh | sed 's/^# \{0,1\}//' >"$up_oracle"
    if cmp -s "$up_decoded" "$up_oracle"; then
      ok "usage.go usageText is byte-for-byte the watch.sh lines 2-26 extraction"
    else
      bad "usage.go usageText has diverged from the watch.sh lines 2-26 oracle — change watch.sh and re-extract, or fix the Go literal"
      up_fail=1
    fi
  fi
  rm -f "$up_helper" "$up_helper.err" "$up_oracle" "$up_decoded"
  [[ $up_fail -eq 0 ]] && ok "usage.go <-> watch.sh help text parity (LOCA-86)"
fi

smoke_sandbox SMOKE_GOCACHE
smoke_sandbox TMPHOME
# Every sandboxed run gets a throwaway HOME and an empty XDG_RUNTIME_DIR.
# DBUS_SESSION_BUS_ADDRESS must ALSO be scrubbed: systemctl --user prefers it
# over XDG_RUNTIME_DIR, and it is inherited by every shell inside a tmux pane —
# while it is set, the sandboxed runs below can drive the REAL user manager.
# The installer must then skip the systemd step gracefully (that skip path is
# tested too).
sandbox() {
  ( export HOME="$TMPHOME" XDG_RUNTIME_DIR="$TMPHOME/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # INCIDENT 2026-12-07 (LOCA-12): without this unset, a pre-commit gate run
    # issued "systemctl --user stop" from the sandboxed uninstall test against
    # the real manager and killed the live watcher — the user journal shows the
    # gate's daemon-reload at 11:54:46 and "Stopping local-claude-watch" at  # LOCA-14 historical quote
    # 11:54:47, one second after the commit landed.
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    # connection-refused instantly: keeps the preflight probe hermetic+fast
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # LOCA-24: point sandboxed installs at the real toolchain (detection can
    # never find it under a throwaway HOME) with the suite-shared build cache.
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    "$@" )
}

# Regression check (LOCA-12): assert the sandbox cannot reach the real user
# manager at all, through the REAL sandbox() mechanism. Red while the DBUS
# leak exists — demonstrated 2026-12-07 by a read-only repro in which
# show-environment answered from the real manager inside a sandbox-shaped
# environment — green once the variable is scrubbed.
if sandbox systemctl --user show-environment >/dev/null 2>&1; then
  bad "sandbox reaches the real systemd user bus (DBUS_SESSION_BUS_ADDRESS leak)"
else
  ok "sandbox cannot reach the systemd user bus (hermetic)"
fi

# LOCA-24: stage a pre-cutover watch.sh in the share dir so the Go path's
# retirement (back up + remove) is exercised, not just "never deployed".
mkdir -p "$TMPHOME/.local/share/agenty"
printf 'old watcher body\n' > "$TMPHOME/.local/share/agenty/watch.sh"
sandbox "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "copy-mode install exits 0" || bad "copy-mode install exited non-zero"
if [[ -n "$SMOKE_GO" ]]; then
  # Single-binary deployment: the ELF magic proves the deployed entry point is
  # the Go build, not the bash wrapper script (one binary carries wrapper CLI
  # + watcher dispatch).
  if [[ -x "$TMPHOME/.local/bin/agenty" ]] \
     && [[ "$(head -c 4 "$TMPHOME/.local/bin/agenty" | LC_ALL=C tr -d '\177')" == "ELF" ]]; then
    ok "copy mode: Go binary installed (ELF, executable)"
  else
    bad "copy mode: Go binary missing or not an ELF executable"
  fi
  if [[ ! -e "$TMPHOME/.local/share/agenty/watch.sh" ]]; then
    ok "copy mode: pre-cutover watch.sh retired (the binary carries the watcher)"
  else
    bad "copy mode: watch.sh still deployed in Go mode"
  fi
else
  [[ -x "$TMPHOME/.local/bin/agenty" ]] \
    && ok "copy mode: wrapper installed"   || bad "copy mode: wrapper missing/not executable"
  [[ -x "$TMPHOME/.local/share/agenty/watch.sh" ]] \
    && ok "copy mode: watcher installed"   || bad "copy mode: watcher missing/not executable"
fi
# Either mode must have kept the staged watch.sh as a backup before replacing
# it (Go mode: retirement; bash fallback: redeploy over a differing file).
if find "$TMPHOME" -name 'watch.sh.bak-pre-repo-*' 2>/dev/null | grep -q .; then
  ok "copy mode: replaced watch.sh backed up"
else
  bad "copy mode: staged watch.sh was not backed up"
fi
# LOCA-16: mcp-doctor (the rotation-defense MCP diagnostic) is deployed like
# the other entry points — assert it lands executable in the sandbox.
[[ -x "$TMPHOME/.local/bin/mcp-doctor" ]] \
  && ok "copy mode: mcp-doctor installed" || bad "copy mode: mcp-doctor missing/not executable"
[[ -f "$TMPHOME/.config/agenty/watch.conf" ]] \
  && ok "copy mode: watch.conf seeded"  || bad "copy mode: watch.conf not seeded"
# LOCA-120 (2026-12-17): the repo seeds are what a fresh machine (or a config
# restore) reproduces, so the seeded watch.conf and paca-projects.json must
# carry a usable configuration. LOCA-198 (2026-12-21) genericized the seeds —
# they carry NO operator-private entries anymore — so these checks prove the
# seeding mechanism and the genericity of the seeds instead of asserting the
# operator's own board rows.
SCAN_DIRS_SEEDED="$(sed -nE 's/^[[:space:]]*WATCH_SCAN_DIRS=[[:space:]]*"([^"]*)".*/\1/p' "$TMPHOME/.config/agenty/watch.conf" | head -n1)"
[[ -n "$SCAN_DIRS_SEEDED" ]] \
  && ok "LOCA-198: seeded watch.conf carries WATCH_SCAN_DIRS" \
  || bad "LOCA-198: seeded watch.conf lacks WATCH_SCAN_DIRS (a fresh install would have no scan dirs)"
if command -v python3 >/dev/null 2>&1; then
  python3 -c 'import json,sys; sys.exit(0 if isinstance(json.load(open(sys.argv[1])), dict) else 1)' \
    "$TMPHOME/.config/agenty/paca-projects.json" 2>/dev/null \
    && ok "LOCA-198: seeded paca-projects.json is a valid JSON map" \
    || bad "LOCA-198: seeded paca-projects.json missing or not a valid JSON map"
fi
cmp -s "$ROOT/config/paca-projects.json" "$TMPHOME/.config/agenty/paca-projects.json" 2>/dev/null \
  && ok "LOCA-198: board map seeds verbatim from the repo seed" \
  || bad "LOCA-198: seeded board map differs from the repo seed"
# Seed hygiene (LOCA-198) — the acceptance criterion as a regression guard: no
# tracked config or template file may carry a board UUID or a /home/i path.
# Re-adding operator-private data to a seed or template fails the suite here.
PRIVATE_HITS="$(git -C "$ROOT" ls-files -z config templates watchers/maintenance/maintenance.conf 2>/dev/null \
  | xargs -0 -r grep -lE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|/home/i' 2>/dev/null)"
if [[ -z "$PRIVATE_HITS" ]]; then
  ok "LOCA-198: no board UUIDs or /home/i paths in tracked config/templates"
else
  bad "LOCA-198: operator-private data in tracked config/templates: $(echo "$PRIVATE_HITS" | tr '\n' ' ')"
fi
[[ -x "$TMPHOME/.local/share/agenty/maintenance.sh" ]] \
  && ok "copy mode: maintenance watcher installed" || bad "copy mode: maintenance.sh missing/not executable"
[[ -f "$TMPHOME/.config/agenty/maintenance.conf" ]] \
  && ok "copy mode: maintenance.conf seeded" || bad "copy mode: maintenance.conf not seeded"
# LOCA-260: the sourced ecosystems library (detection, toolchain resolution,
# SAST rules) deploys beside maintenance.sh and nvd.sh, non-executable (644).
[[ -f "$TMPHOME/.local/share/agenty/ecosystems.sh" ]] \
  && ok "copy mode: ecosystems library installed" || bad "copy mode: ecosystems.sh missing"
# LOCA-250: the audit scheduler's conf seeds the same way (only when missing,
# never overwritten); its AUDIT_ON_CALENDAR is the render source of the
# installed audit timer's cadence (the maintenance timer's LOCA-81 pattern).
[[ -f "$TMPHOME/.config/agenty/audit.conf" ]] \
  && ok "copy mode: audit.conf seeded" || bad "copy mode: audit.conf not seeded"
# LOCA-158: the legacy prompt files are no longer seeded — the Workflows
# screen is the prompt face and the spawn chain is compose → builtin, so a
# fresh install leaves no prompt-*.md in the config dir.
[[ ! -e "$TMPHOME/.config/agenty/prompt-pull.md" && ! -e "$TMPHOME/.config/agenty/prompt-continue.md" ]] \
  && ok "copy mode: legacy prompt files NOT seeded" || bad "copy mode: legacy prompt files still seeded"
# LOCA-41: the adapters registry deploys with the framework code — rendering
# happens per spawn (watcher/Go runner), never at seed time, so a config
# change reaches the next session without a redeploy. (LOCA-158: the
# {{TOOLS.*}} placeholder now lives in the catalog seeds — pinned in the
# design-tool rule section above; the spawn-time render is pinned by the
# parity harness's fixture K.)
[[ -f "$TMPHOME/.local/share/agenty/adapters/paca/meta.json" ]] \
  && ok "copy mode: adapters registry deployed" || bad "copy mode: adapters registry missing"
[[ -s "$TMPHOME/.local/share/agenty/adapters/doop/rules.md" ]] \
  && ok "copy mode: adapters rules deployed" || bad "copy mode: adapters rules.md missing"
# LOCA-42: the tool catalog (curated BROWSING data) deploys to the share dir
# next to the adapters, and its collector lands executable beside the binary
# (`agenty tools refresh` locates it there in copy mode).
[[ -f "$TMPHOME/.local/share/agenty/tool-catalog.json" ]] \
  && cmp -s "$ROOT/config/tool-catalog.json" "$TMPHOME/.local/share/agenty/tool-catalog.json" \
  && ok "copy mode: tool catalog deployed (matches the repo)" \
  || bad "copy mode: tool catalog missing or differs from the repo"
[[ -x "$TMPHOME/.local/bin/collect-tool-catalog" ]] \
  && ok "copy mode: tool-catalog collector installed" || bad "copy mode: collector missing/not executable"
[[ ! -e "$TMPHOME/.config/agenty/mcp-keep.json" ]] \
  && ok "copy mode: secret file NOT seeded" || bad "copy mode: installer seeded mcp-keep.json"
# LOCA-40: the pluggable-tools config template is seeded like the other
# machine config — only when missing, never overwritten. The marker below
# (a user-edited tools.json) must survive every later install run in this
# sandbox; the never-overwrite contract is proved across them.
[[ -f "$TMPHOME/.config/agenty/tools.json" ]] \
  && ok "copy mode: tools.json seeded" || bad "copy mode: tools.json not seeded"
cmp -s "$ROOT/config/tools.json" "$TMPHOME/.config/agenty/tools.json" 2>/dev/null \
  && ok "copy mode: seeded tools.json matches the repo template" \
  || bad "copy mode: seeded tools.json differs from the repo template"
printf '{"categories":{"design":["doop"]}}\n' > "$TMPHOME/.config/agenty/tools.json"
# LOCA-64: the pluggable-agents config is seeded like the other machine
# config — only when missing, never overwritten — and the shipped agents
# registry tree deploys with the code. The marker below (a user-edited
# agents.json) must survive every later install run in this sandbox,
# exactly like the tools.json marker above.
[[ -f "$TMPHOME/.config/agenty/agents.json" ]] \
  && ok "copy mode: agents.json seeded" || bad "copy mode: agents.json not seeded"
cmp -s "$ROOT/config/agents.json" "$TMPHOME/.config/agenty/agents.json" 2>/dev/null \
  && ok "copy mode: seeded agents.json matches the repo template" \
  || bad "copy mode: seeded agents.json differs from the repo template"
[[ -d "$TMPHOME/.local/share/agenty/agents" ]] \
  && ok "copy mode: agents registry tree deployed" || bad "copy mode: agents registry tree missing"
printf '{"candidates":["claude-code"],"selected":"claude-code"}\n' > "$TMPHOME/.config/agenty/agents.json"
# LOCA-72: the endpoint registry (docs/PLAN-llm-api.md §2) is seeded like the
# other machine config — only when missing, never overwritten. The marker
# below (a user-edited endpoints.json) must survive every later install run
# in this sandbox, exactly like the tools.json / agents.json markers above.
[[ -f "$TMPHOME/.config/agenty/endpoints.json" ]] \
  && ok "copy mode: endpoints.json seeded" || bad "copy mode: endpoints.json not seeded"
cmp -s "$ROOT/config/endpoints.json" "$TMPHOME/.config/agenty/endpoints.json" 2>/dev/null \
  && ok "copy mode: seeded endpoints.json matches the repo template" \
  || bad "copy mode: seeded endpoints.json differs from the repo template"
printf '{"$schema-note":"user marker","candidates":[],"selected":"","endpoints":{}}\n' > "$TMPHOME/.config/agenty/endpoints.json"
# LOCA-124: the notification config is seeded from the template at mode 0600
# (the real file carries the SMTP password), only when missing, never
# overwritten. The marker below (a user-edited notify.conf) must survive
# every later install run in this sandbox, exactly like the markers above.
[[ -f "$TMPHOME/.config/agenty/notify.conf" ]] \
  && ok "copy mode: notify.conf seeded" || bad "copy mode: notify.conf not seeded"
[[ "$(stat -c %a "$TMPHOME/.config/agenty/notify.conf" 2>/dev/null)" == "600" ]] \
  && ok "copy mode: notify.conf mode 0600 (carries the SMTP password)" \
  || bad "copy mode: notify.conf mode is $(stat -c %a "$TMPHOME/.config/agenty/notify.conf" 2>/dev/null || echo absent) (want 600)"
cmp -s "$ROOT/config/notify.template.conf" "$TMPHOME/.config/agenty/notify.conf" 2>/dev/null \
  && ok "copy mode: seeded notify.conf matches the repo template" \
  || bad "copy mode: seeded notify.conf differs from the repo template"
printf 'NOTIFY_BROWSER_ENABLED=1\n' > "$TMPHOME/.config/agenty/notify.conf"

# LOCA-34: the copy-mode deploy stamps the framework version (VERSION file)
# into the binary — install.sh injects `-ldflags -X main.frameworkVersion`,
# and the panel's shell reports it on <body data-fwversion>. Behavioral proof
# (not a grep): launch the DEPLOYED binary as a panel and read the attribute.
# Gated behind the watcher-suite flag so the pre-commit fast path stays fast —
# the full task-end gate runs it, exactly like the panel/parity suites.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" != "1" && -n "$SMOKE_GO" ]] && command -v python3 >/dev/null 2>&1; then
  REPO_VER="$(tr -d '[:space:]' < "$ROOT/VERSION")"
  STAMP_PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
  # GET / serves the shell unauthenticated — no login, so no sudo/PAM needed.
  env -i HOME="$TMPHOME" PATH="/usr/bin:/bin" PANEL_PORT="$STAMP_PORT" PANEL_BIND=127.0.0.1 \
    "$TMPHOME/.local/bin/agenty" panel > "$TMPHOME/stamp.log" 2>&1 &
  DEPLOYED_STAMP_PID=$!
  deployed_stamp_ready=0
  for i in $(seq 1 50); do
    kill -0 "$DEPLOYED_STAMP_PID" 2>/dev/null || break
    dcode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$STAMP_PORT/api/health" 2>/dev/null)"
    [[ "$dcode" == "200" ]] && { deployed_stamp_ready=1; break; }
    sleep 0.1
  done
  deployed_shell="$(curl -s --max-time 5 "http://127.0.0.1:$STAMP_PORT/" 2>/dev/null)"
  kill "$DEPLOYED_STAMP_PID" 2>/dev/null; wait "$DEPLOYED_STAMP_PID" 2>/dev/null
  if [[ "$deployed_stamp_ready" == "1" && "$deployed_shell" == *"data-fwversion=\"$REPO_VER\""* ]]; then
    ok "copy mode: deployed binary is stamped with the framework version ($REPO_VER)"
  else
    bad "copy mode: deployed binary not stamped with VERSION=$REPO_VER (ready=$deployed_stamp_ready; log: $(sed -n '1,3p' "$TMPHOME/stamp.log" 2>/dev/null | tr '\n' ';'))"
  fi
fi

# Before/after backup counting: the FIRST run may legitimately create a
# backup (the staged watch.sh retirement/redeploy above); what must never
# happen is a LATER run creating one — that is the idempotence contract.
bk_before="$(find "$TMPHOME" -name '*.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "second install exits 0" || bad "second install exited non-zero"
bk_after="$(find "$TMPHOME" -name '*.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "second run idempotent (no new backups)" \
  || bad "second run created backups — install is not idempotent"
# LOCA-40: the user-edited tools.json marker survived the second run —
# seed_config never overwrites existing machine config.
grep -q '"design"' "$TMPHOME/.config/agenty/tools.json" 2>/dev/null \
  && ! grep -q 'project-management' "$TMPHOME/.config/agenty/tools.json" 2>/dev/null \
  && ok "second run: user tools.json not overwritten (seed only when missing)" \
  || bad "second run overwrote the user's tools.json"
# LOCA-64: the user-edited agents.json marker survived the second run —
# seed_config never overwrites existing machine config (the template lists
# opencode/pi; the marker lists claude-code only, so an overwrite shows).
grep -q '"claude-code"' "$TMPHOME/.config/agenty/agents.json" 2>/dev/null \
  && ! grep -q 'opencode' "$TMPHOME/.config/agenty/agents.json" 2>/dev/null \
  && ok "second run: user agents.json not overwritten (seed only when missing)" \
  || bad "second run overwrote the user's agents.json"
# LOCA-72: the user-edited endpoints.json marker survived the second run —
# seed_config never overwrites existing machine config.
grep -q 'user marker' "$TMPHOME/.config/agenty/endpoints.json" 2>/dev/null \
  && ok "second run: user endpoints.json not overwritten (seed only when missing)" \
  || bad "second run overwrote the user's endpoints.json"
# LOCA-124: the user-edited notify.conf marker survived the second run —
# seed_config never overwrites existing machine config (the template lists
# NOTIFY_SMTP_HOST; the marker does not, so an overwrite shows).
grep -q 'NOTIFY_BROWSER_ENABLED=1' "$TMPHOME/.config/agenty/notify.conf" 2>/dev/null \
  && ! grep -q 'NOTIFY_SMTP_HOST' "$TMPHOME/.config/agenty/notify.conf" 2>/dev/null \
  && ok "second run: user notify.conf not overwritten (seed only when missing)" \
  || bad "second run overwrote the user's notify.conf"

# LOCA-256: the SearXNG-backed websearch MCP server ships with the framework —
# install.sh seeds it into the share tree (seed-only-when-missing). Assert the
# placement, the verbatim copy, and the never-overwrite rule: a customized
# deployed copy survives a re-install (the config-seeding rule the task names).
WS_SEEDED="$TMPHOME/.local/share/agenty/mcp/searxng/server.py"
if [[ -f "$WS_SEEDED" ]]; then
  ok "copy mode: websearch server seeded into the share tree"
  if cmp -s "$ROOT/mcp-servers/searxng/server.py" "$WS_SEEDED"; then
    ok "copy mode: seeded websearch server is verbatim from the repo seed"
  else
    bad "copy mode: seeded websearch server differs from the repo seed"
  fi
  printf '\n# smoke-never-overwrite marker\n' >> "$WS_SEEDED"
  sandbox "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
    && ok "LOCA-256: re-install after customization exits 0" \
    || bad "LOCA-256: re-install after customization exited non-zero"
  if grep -q 'smoke-never-overwrite marker' "$WS_SEEDED" 2>/dev/null; then
    ok "copy mode: customized websearch server survives re-install (seed only when missing)"
  else
    bad "copy mode: re-install overwrote the customized websearch server"
  fi
else
  bad "copy mode: websearch server not seeded into the share tree"
fi

# LOCA-234 (2026-12-23): the deploy refreshes a LIVE background `agenty ui`
# session. The process holds the replaced binary's inode, so without the
# refresh the panel keeps serving the previous version's code and routes
# until a manual restart — observed live: /api/workers (shipped LOCA-217,
# released 1.4.0) 404'd across the 1.3.0/1.4.0/1.4.1 deploys. Hermetic:
# sandboxed pid record + a fake marker process (`exec -a` puts the
# --__serve-bg marker in the cmdline, SIGTERM kills it); the relaunch is the
# deployed binary's own `ui -d` on a throwaway loopback port. The no-session,
# stale-record, foreign-pid and dry-run paths must never spawn anything.
echo "== background ui refresh (LOCA-234) =="
UI234_PIDFILE="$TMPHOME/.local/state/agenty/ui/ui.pid"
UI234_LOG="$TMPHOME/ui234-install.log"
mkdir -p "$(dirname "$UI234_PIDFILE")"
rm -f "$UI234_PIDFILE"

# A — no session: a clean no-op, and the second run likewise (idempotence).
# Nothing is spawned: a spawned session would have to write the pid record.
rc=0; sandbox "$ROOT/install.sh" --no-enable >"$UI234_LOG" 2>&1 || rc=$?
if [[ $rc -eq 0 ]] && [[ ! -e "$UI234_PIDFILE" ]] && grep -q "no background ui session" "$UI234_LOG"; then
  ok "LOCA-234: no ui session — install is a clean no-op (nothing spawned)"
else
  bad "LOCA-234: no-session install not a clean no-op (rc=$rc; record: $(cat "$UI234_PIDFILE" 2>/dev/null || echo absent); log: $(tail -n 2 "$UI234_LOG" | tr '\n' ';'))"
fi
rc=0; sandbox "$ROOT/install.sh" --no-enable >"$UI234_LOG" 2>&1 || rc=$?
if [[ $rc -eq 0 ]] && [[ ! -e "$UI234_PIDFILE" ]] && grep -q "no background ui session" "$UI234_LOG"; then
  ok "LOCA-234: second no-session run idempotent (still nothing spawned)"
else
  bad "LOCA-234: second no-session run not idempotent (rc=$rc; record: $(cat "$UI234_PIDFILE" 2>/dev/null || echo absent))"
fi

# B — a live session: stopped and relaunched on the deployed binary; the pid
# record then names a process started AFTER the install, carrying the
# background marker, and the panel answers on its port. Gated on the
# toolchain + python3 (the port probe), like the version-stamp check.
if [[ -n "$SMOKE_GO" ]] && command -v python3 >/dev/null 2>&1; then
  UI234_CONF="$TMPHOME/.config/agenty/ui.conf"
  UI234_PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
  printf 'UI_BIND=127.0.0.1\nUI_PORT=%s\n' "$UI234_PORT" > "$UI234_CONF"
  bash -c 'exec -a "agenty ui --__serve-bg" sleep 300' &
  UI234_FAKE=$!
  printf '%s\n' "$UI234_FAKE" > "$UI234_PIDFILE"
  UI234_T0="$(date +%s)"
  rc=0; sandbox "$ROOT/install.sh" --no-enable >"$UI234_LOG" 2>&1 || rc=$?
  UI234_NEW="$(cat "$UI234_PIDFILE" 2>/dev/null || echo 0)"
  if [[ $rc -eq 0 ]] && ! kill -0 "$UI234_FAKE" 2>/dev/null \
     && [[ "$UI234_NEW" =~ ^[1-9][0-9]*$ ]] && kill -0 "$UI234_NEW" 2>/dev/null \
     && [[ "$(tr '\0' ' ' < "/proc/$UI234_NEW/cmdline" 2>/dev/null)" == *"--__serve-bg"* ]] \
     && [[ "$(stat -c %Y "/proc/$UI234_NEW" 2>/dev/null || echo 0)" -ge "$UI234_T0" ]] \
     && grep -q "stopping and relaunching" "$UI234_LOG"; then
    ok "LOCA-234: live session refreshed — pid record names a process started after the install, serving"
  else
    bad "LOCA-234: refresh failed (rc=$rc; fake dead: $(kill -0 "$UI234_FAKE" 2>/dev/null && echo no || echo yes); new=$UI234_NEW; log: $(tail -n 3 "$UI234_LOG" | tr '\n' ';'))"
  fi
  UI234_CODE="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$UI234_PORT/" 2>/dev/null || echo 000)"
  if [[ "$UI234_CODE" =~ ^[23] ]]; then
    ok "LOCA-234: the refreshed panel answers on port $UI234_PORT (HTTP $UI234_CODE)"
  else
    bad "LOCA-234: the refreshed panel did not answer on port $UI234_PORT (HTTP $UI234_CODE)"
  fi
  # cleanup — stop the relaunched session through the SANDBOXED home (the
  # bare binary would read the REAL machine's pid record and stop the real
  # panel — the one thing this check must never do).
  sandbox "$TMPHOME/.local/bin/agenty" ui stop >/dev/null 2>&1 || true
fi

# C — a stale record (dead pid): reads as no session; the record is left for
# the binary's own on-sight cleanup and nothing is spawned over it.
rm -f "$UI234_PIDFILE"
bash -c 'exit 0' & UI234_STALE=$!
wait "$UI234_STALE" 2>/dev/null || true
printf '%s\n' "$UI234_STALE" > "$UI234_PIDFILE"
rc=0; sandbox "$ROOT/install.sh" --no-enable >"$UI234_LOG" 2>&1 || rc=$?
if [[ $rc -eq 0 ]] && [[ "$(cat "$UI234_PIDFILE" 2>/dev/null)" == "$UI234_STALE" ]] \
   && grep -q "no background ui session" "$UI234_LOG"; then
  ok "LOCA-234: stale pid record — clean no-op (record untouched, nothing spawned)"
else
  bad "LOCA-234: stale-record run not a clean no-op (rc=$rc; record now: $(cat "$UI234_PIDFILE" 2>/dev/null || echo absent))"
fi

# C2 — a foreign live pid (the suite shell's own — alive, no marker): never
# treated as a session, never signalled. The script's survival IS the check.
printf '%s\n' "$$" > "$UI234_PIDFILE"
rc=0; sandbox "$ROOT/install.sh" --no-enable >"$UI234_LOG" 2>&1 || rc=$?
if [[ $rc -eq 0 ]] && [[ "$(cat "$UI234_PIDFILE" 2>/dev/null)" == "$$" ]] \
   && grep -q "no background ui session" "$UI234_LOG"; then
  ok "LOCA-234: foreign live pid never signalled (suite shell survived, record untouched)"
else
  bad "LOCA-234: foreign-pid run failed (rc=$rc)"
fi

# D — dry run: reports the refresh and touches nothing (the fake survives).
bash -c 'exec -a "agenty ui --__serve-bg" sleep 300' &
UI234_FAKE2=$!
printf '%s\n' "$UI234_FAKE2" > "$UI234_PIDFILE"
rc=0; sandbox "$ROOT/install.sh" --dry-run --no-enable >"$UI234_LOG" 2>&1 || rc=$?
if [[ $rc -eq 0 ]] && kill -0 "$UI234_FAKE2" 2>/dev/null \
   && [[ "$(cat "$UI234_PIDFILE" 2>/dev/null)" == "$UI234_FAKE2" ]] \
   && grep -q "would stop the background ui session" "$UI234_LOG"; then
  ok "LOCA-234: dry run reports the refresh and touches nothing"
else
  bad "LOCA-234: dry-run scenario failed (rc=$rc; fake alive: $(kill -0 "$UI234_FAKE2" 2>/dev/null && echo yes || echo no))"
fi
kill "$UI234_FAKE2" 2>/dev/null || true
wait "$UI234_FAKE2" 2>/dev/null || true
rm -f "$UI234_PIDFILE"

sandbox "$ROOT/install.sh" --link --no-enable >/dev/null 2>&1 \
  && ok "link-mode install exits 0" || bad "link-mode install exited non-zero"
if [[ -n "$SMOKE_GO" ]]; then
  # A compiled binary cannot be symlinked to source: link mode builds it into
  # the repo tree (go/agenty — git-ignored) and links the live path at that
  # artifact, so uninstall's "remove repo links" rule still applies.
  if [[ -L "$TMPHOME/.local/bin/agenty" ]] \
     && [[ "$(readlink -f "$TMPHOME/.local/bin/agenty")" == "$ROOT/go/agenty" ]]; then
    ok "link mode: Go binary symlinked at go/agenty (repo build output)"
  else
    bad "link mode: Go binary not symlinked at go/agenty"
  fi
else
  if [[ -L "$TMPHOME/.local/bin/agenty" ]] \
     && [[ "$(readlink -f "$TMPHOME/.local/bin/agenty")" == "$ROOT/bin/agenty" ]]; then
    ok "link mode: wrapper symlinked at the repo"
  else
    bad "link mode: wrapper not symlinked at the repo"
  fi
fi
if [[ -L "$TMPHOME/.local/bin/mcp-doctor" ]] \
   && [[ "$(readlink -f "$TMPHOME/.local/bin/mcp-doctor")" == "$ROOT/bin/mcp-doctor" ]]; then
  ok "link mode: mcp-doctor symlinked at the repo"
else
  bad "link mode: mcp-doctor not symlinked at the repo"
fi
# LOCA-40: the link-mode run seeds config the same way — the marker survives.
grep -q '"design"' "$TMPHOME/.config/agenty/tools.json" 2>/dev/null \
  && ! grep -q 'project-management' "$TMPHOME/.config/agenty/tools.json" 2>/dev/null \
  && ok "link mode: user tools.json not overwritten" \
  || bad "link mode overwrote the user's tools.json"
if [[ -z "$SMOKE_GO" ]]; then
  if [[ -L "$TMPHOME/.local/share/agenty/watch.sh" ]] \
     && [[ "$(readlink -f "$TMPHOME/.local/share/agenty/watch.sh")" == "$ROOT/watchers/task-rotation/watch.sh" ]]; then
    ok "link mode: watcher symlinked at the repo"
  else
    bad "link mode: watcher not symlinked at the repo"
  fi
fi
if [[ -L "$TMPHOME/.local/share/agenty/maintenance.sh" ]] \
   && [[ "$(readlink -f "$TMPHOME/.local/share/agenty/maintenance.sh")" == "$ROOT/watchers/maintenance/maintenance.sh" ]]; then
  ok "link mode: maintenance watcher symlinked at the repo"
else
  bad "link mode: maintenance.sh not symlinked at the repo"
fi
# LOCA-41: the adapters registry is framework code — link mode links it at
# the repo like the other pieces (the runner resolves it exe-relative).
if [[ -L "$TMPHOME/.local/share/agenty/adapters" ]] \
   && [[ "$(readlink -f "$TMPHOME/.local/share/agenty/adapters")" == "$ROOT/adapters" ]]; then
  ok "link mode: adapters registry linked at the repo"
else
  bad "link mode: adapters registry not linked at the repo"
fi

sandbox "$ROOT/uninstall.sh" >/dev/null 2>&1 \
  && ok "uninstall exits 0" || bad "uninstall exited non-zero"
[[ ! -e "$TMPHOME/.local/bin/agenty" ]] \
  && ok "uninstall: repo link removed"  || bad "uninstall: wrapper still present"
[[ ! -e "$TMPHOME/.local/bin/mcp-doctor" ]] \
  && ok "uninstall: mcp-doctor link removed" || bad "uninstall: mcp-doctor still present"
[[ ! -e "$TMPHOME/.local/share/agenty/maintenance.sh" ]] \
  && ok "uninstall: maintenance link removed" || bad "uninstall: maintenance.sh still present"
# LOCA-41: the adapters link goes with the other repo links (a copy-mode
# deployment is framework data and stays, like maintenance.sh/DESIGN.md).
[[ ! -e "$TMPHOME/.local/share/agenty/adapters" ]] \
  && ok "uninstall: adapters link removed" || bad "uninstall: adapters link still present"
# LOCA-151: the catalog seed trees go with the other repo links (link mode
# links them at the repo); the USER catalog under ~/.config/agenty is machine
# config and stays — uninstall removes only the share-tree catalog dirs.
[[ ! -e "$TMPHOME/.local/share/agenty/workflows" ]] \
  && ok "uninstall: workflows catalog link removed" || bad "uninstall: share-tree workflows link still present"
[[ ! -e "$TMPHOME/.local/share/agenty/skills" ]] \
  && ok "uninstall: skills catalog link removed" || bad "uninstall: share-tree skills link still present"
[[ -d "$TMPHOME/.config/agenty/workflows" && -d "$TMPHOME/.config/agenty/skills" ]] \
  && ok "uninstall: user catalog kept" || bad "uninstall: user catalog was removed"
[[ -f "$TMPHOME/.config/agenty/watch.conf" ]] \
  && ok "uninstall: config kept"         || bad "uninstall: config was removed"
[[ -f "$TMPHOME/.config/agenty/maintenance.conf" ]] \
  && ok "uninstall: maintenance config kept" || bad "uninstall: maintenance.conf was removed"
# LOCA-40: tools.json is machine config like the two above — uninstall keeps it.
[[ -f "$TMPHOME/.config/agenty/tools.json" ]] \
  && ok "uninstall: tools.json kept" || bad "uninstall: tools.json was removed"

echo "== link→copy transition (sandboxed HOME #2) =="
# The machine's default mode is copy (repo = source only). A copy-mode run
# must REPLACE a correct symlink with a real deployed copy — the old
# "already in place" check accepted the symlink and silently kept the repo
# tree live. Second sandbox so the uninstall semantics above stay intact.
smoke_sandbox TMPHOME2
sandbox2() {
  ( export HOME="$TMPHOME2" XDG_RUNTIME_DIR="$TMPHOME2/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12 (incident 2026-12-07): same DBUS leak vector as sandbox().
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # LOCA-24: same toolchain override + shared build cache as sandbox().
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    "$@" )
}
sandbox2 "$ROOT/install.sh" --link --no-enable >/dev/null 2>&1 \
  && ok "transition setup: link install exits 0" || bad "transition setup: link install exited non-zero"
sandbox2 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "copy-mode re-install over link exits 0" || bad "copy-mode re-install over link exited non-zero"
link_left=0
for f in ".local/bin/agenty" ".local/bin/mcp-doctor" ".local/share/agenty/watch.sh" ".local/share/agenty/maintenance.sh"; do
  [[ -L "$TMPHOME2/$f" ]] && { bad "copy-mode run left a symlink: $f"; link_left=1; }
done
files_ok=1
cmp -s "$ROOT/bin/mcp-doctor" "$TMPHOME2/.local/bin/mcp-doctor" || files_ok=0
cmp -s "$ROOT/watchers/maintenance/maintenance.sh" "$TMPHOME2/.local/share/agenty/maintenance.sh" || files_ok=0
if [[ -n "$SMOKE_GO" ]]; then
  # Go mode: the deployed binary is a real ELF file built from go/ (not the
  # repo's linked artifact), and watch.sh is simply not deployed at all.
  [[ "$(head -c 4 "$TMPHOME2/.local/bin/agenty" | LC_ALL=C tr -d '\177')" == "ELF" ]] || files_ok=0
  [[ ! -e "$TMPHOME2/.local/share/agenty/watch.sh" ]] || files_ok=0
else
  cmp -s "$ROOT/bin/agenty" "$TMPHOME2/.local/bin/agenty" || files_ok=0
  cmp -s "$ROOT/watchers/task-rotation/watch.sh" "$TMPHOME2/.local/share/agenty/watch.sh" || files_ok=0
fi
if (( link_left == 0 )) && (( files_ok == 1 )); then
  ok "link→copy transition deployed real files (no symlinks)"
else
  bad "link→copy transition: deployed files missing or differ from the repo"
fi

echo "== rename migration (LOCA-14, sandboxed HOME #3) =="
# A machine still carrying the pre-rename layout must be migrated by
# install.sh exactly once: the config/state/share dirs move to the agenty
# names, protocol markers rename (state dir + every scanned project), the old
# watcher unit and command retire, template-derived config refreshes from the
# renamed templates, and secrets survive untouched. The old name is derived
# from OLDFW below so this check does not defeat the nomenclature-hygiene
# guard (only its tagged definition line carries the literal).
smoke_sandbox TMPHOME3
OLDFW="local-claude"   # LOCA-14: pre-rename framework name (stages the old layout)
sandbox3() {
  ( export HOME="$TMPHOME3" XDG_RUNTIME_DIR="$TMPHOME3/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # LOCA-24: same toolchain override + shared build cache as sandbox().
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    "$@" )
}
# stage the old layout: config/state/share dirs, old unit, old command, a
# scanned project with old-name markers, and a stale template-derived prompt
mkdir -p "$TMPHOME3/.config/$OLDFW" "$TMPHOME3/.local/state/$OLDFW" \
         "$TMPHOME3/.local/share/$OLDFW" "$TMPHOME3/.config/systemd/user" \
         "$TMPHOME3/.local/bin" "$TMPHOME3/proj"
# stored UNEXPANDED, exactly like the real watch.conf template — the
# migration must expand $HOME itself (LOCA-14 cut-over incident: a verbatim
# parse matched no directory and renamed no marker).
printf 'WATCH_SCAN_DIRS="$HOME/proj"\n' > "$TMPHOME3/.config/$OLDFW/watch.conf"
# A stale-but-unedited legacy prompt: the OLDEST version of the shipped seed
# from git history — the migration's history test (LOCA-160) must recognise
# it as a stale seed, not a customization, and the retirement step (LOCA-158)
# must back it up and remove it instead of refreshing it.
git -C "$ROOT" log --format=%H -- templates/prompt-pull.md | tail -1 \
  | xargs -I{} git -C "$ROOT" show {}:templates/prompt-pull.md \
  > "$TMPHOME3/.config/$OLDFW/prompt-pull.md"
printf '{"server":1}\n'     > "$TMPHOME3/.config/$OLDFW/mcp-keep.json"
printf 'session=lc-x\n'     > "$TMPHOME3/proj/.$OLDFW-session"
printf 'done=1\n'           > "$TMPHOME3/proj/.$OLDFW-done"
printf 'x\n'                > "$TMPHOME3/.local/state/$OLDFW/.$OLDFW-session"
: > "$TMPHOME3/.local/bin/$OLDFW"
: > "$TMPHOME3/.config/systemd/user/$OLDFW-watch.service"
sandbox3 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "migration: install exits 0" || bad "migration: install exited non-zero"
[[ -x "$TMPHOME3/.local/bin/agenty" ]] \
  && ok "migration: agenty wrapper installed" || bad "migration: agenty wrapper missing"
[[ ! -e "$TMPHOME3/.local/bin/$OLDFW" ]] \
  && ok "migration: old command retired" || bad "migration: old command still present"
[[ -d "$TMPHOME3/.config/agenty" && ! -e "$TMPHOME3/.config/$OLDFW" ]] \
  && ok "migration: config dir moved" || bad "migration: config dir not moved"
[[ -d "$TMPHOME3/.local/state/agenty" && ! -e "$TMPHOME3/.local/state/$OLDFW" ]] \
  && ok "migration: state dir moved" || bad "migration: state dir not moved"
[[ -d "$TMPHOME3/.local/share/agenty" && ! -e "$TMPHOME3/.local/share/$OLDFW" ]] \
  && ok "migration: share dir moved" || bad "migration: share dir not moved"
[[ -f "$TMPHOME3/proj/.agenty-session" && ! -e "$TMPHOME3/proj/.$OLDFW-session" ]] \
  && ok "migration: project session marker renamed" || bad "migration: project session marker not renamed"
[[ -f "$TMPHOME3/proj/.agenty-done" && ! -e "$TMPHOME3/proj/.$OLDFW-done" ]] \
  && ok "migration: project done marker renamed" || bad "migration: project done marker not renamed"
[[ -f "$TMPHOME3/.local/state/agenty/.agenty-session" ]] \
  && ok "migration: state-dir marker renamed" || bad "migration: state-dir marker not renamed"
cmp -s <(printf '{"server":1}\n') "$TMPHOME3/.config/agenty/mcp-keep.json" \
  && ok "migration: secret file preserved byte-for-byte" || bad "migration: secret file was touched"
# LOCA-158: the stale legacy prompt is retired (backed up), not refreshed —
# and a stale seed must never become a user overlay (the migration's
# history test keeps it out of the catalog).
[[ ! -e "$TMPHOME3/.config/agenty/prompt-pull.md" ]] \
  && ok "migration: legacy prompt retired" || bad "migration: legacy prompt still in place"
find "$TMPHOME3" -name 'prompt-pull.md.bak-pre-retire-*' | grep -q . \
  && ok "migration: retired legacy prompt backed up" || bad "migration: retired prompt not backed up"
[[ ! -e "$TMPHOME3/.config/agenty/workflows/worker.md" ]] \
  && ok "migration: stale seed did not become an overlay" || bad "migration: stale seed migrated as a customization"
[[ ! -e "$TMPHOME3/.config/systemd/user/$OLDFW-watch.service" ]] \
  && ok "migration: old unit retired" || bad "migration: old unit still present"
find "$TMPHOME3" -name '*.bak-pre-rename-*' | grep -q . \
  && ok "migration: replaced artifacts backed up" || bad "migration: no backups kept"
# idempotent: the second run is a silent no-op and creates no new backups
before="$(find "$TMPHOME3" -name '*.bak-pre-rename-*' | wc -l)"
sandbox3 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "migration: second run exits 0" || bad "migration: second run failed"
after="$(find "$TMPHOME3" -name '*.bak-pre-rename-*' | wc -l)"
[[ "$before" == "$after" ]] \
  && ok "migration: second run idempotent (no new backups)" || bad "migration: second run not idempotent"
# self-healing: a straggler pre-rename marker (a half-migrated machine, or one
# a pre-rename session still writes after the cut-over) is renamed by the next
# install — the marker pass runs on every install, not just the guarded pass.
# The straggler sits in a dir the CURRENT watch.conf lists — the test points
# the scan list at its own $HOME-form fixture dir (the seeded conf is generic
# since LOCA-198), so the heal still proves the $HOME expansion end to end.
sed -i 's|^WATCH_SCAN_DIRS=.*|WATCH_SCAN_DIRS="$HOME/work/test-project"|' \
  "$TMPHOME3/.config/agenty/watch.conf"
mkdir -p "$TMPHOME3/work/test-project"
printf 'session=late\n' > "$TMPHOME3/work/test-project/.$OLDFW-session"
sandbox3 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "migration: heal run exits 0" || bad "migration: heal run failed"
[[ -f "$TMPHOME3/work/test-project/.agenty-session" && ! -e "$TMPHOME3/work/test-project/.$OLDFW-session" ]] \
  && ok "migration: straggler marker healed on re-run" || bad "migration: straggler marker not healed"

echo "== skills catalog deploy + legacy migration (LOCA-151, sandboxed HOME #8) =="
# LOCA-151: the catalog is part of the deploy (docs/PLAN-skills-catalog.md
# §3.3). install.sh refreshes the shipped seed catalogs into the share tree
# (templates/{workflows,skills} -> ~/.local/share/agenty/{workflows,skills},
# the same tree-refresher idiom as adapters/agents), creates the EMPTY user
# catalog dirs (~/.config/agenty/{workflows,skills}/), and runs the one-shot
# legacy migration: a prompt-{pull,continue}.md that DIFFERS from the shipped
# seed is a user customization — its content is copied into the user workflow
# catalog as that workflow's base body, exactly once. This sandbox pins both
# paths end to end: a pristine legacy file is left alone (no user entry
# appears), a customized one migrates once (a later legacy edit and a
# pre-existing user entry never trigger a re-copy), a re-run is a no-op, and
# (LOCA-160) a stale-but-unedited file — an older seed version — is left
# alone too: differing from the CURRENT seed is not by itself a
# customization signal.
smoke_sandbox TMPHOME8
sandbox8() {
  ( export HOME="$TMPHOME8" XDG_RUNTIME_DIR="$TMPHOME8/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # LOCA-24: same toolchain override + shared build cache as sandbox().
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    "$@" )
}
# A) fresh machine: the seed catalogs deploy to the share tree, the user
#    dirs exist, and the freshly seeded (pristine) legacy prompts are left
#    alone — a machine that never customized anything gains no user entries.
sandbox8 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "catalog: install exits 0" || bad "catalog: install exited non-zero"
cmp -s "$ROOT/templates/workflows/worker.md" \
       "$TMPHOME8/.local/share/agenty/workflows/worker.md" \
  && ok "catalog: workflow seeds deployed to the share tree" \
  || bad "catalog: share-tree workflow seeds missing or differ from the repo"
cmp -s "$ROOT/templates/skills/communication-style.md" \
       "$TMPHOME8/.local/share/agenty/skills/communication-style.md" \
  && ok "catalog: skill seeds deployed to the share tree" \
  || bad "catalog: share-tree skill seeds missing or differ from the repo"
[[ -d "$TMPHOME8/.config/agenty/workflows" && -d "$TMPHOME8/.config/agenty/skills" ]] \
  && ok "catalog: user catalog dirs created (empty)" \
  || bad "catalog: user catalog dirs missing"
[[ ! -e "$TMPHOME8/.config/agenty/workflows/worker.md" \
   && ! -e "$TMPHOME8/.config/agenty/workflows/worker-resume.md" ]] \
  && ok "catalog: pristine legacy prompts left alone (no migration)" \
  || bad "catalog: migration fired on a pristine legacy prompt"
# B) upgraded machine with a CUSTOMIZED legacy prompt (the pre-refactor
#    customization the plan must preserve): the next install copies it into
#    the user workflow catalog as that workflow's base body — the user entry
#    then overrides the shipped seed by identity, so the customization keeps
#    working through the new mechanism. LOCA-158: the legacy file itself is
#    then RETIRED — backed up next to itself as *.bak-pre-retire-* and
#    removed, because nothing reads it anymore and a fresh install no longer
#    seeds it; the customization is safe in the user catalog by then.
printf 'MY CUSTOMIZED PULL PROMPT v1\n' > "$TMPHOME8/.config/agenty/prompt-pull.md"
sandbox8 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "catalog: migration-run install exits 0" || bad "catalog: migration-run install exited non-zero"
cmp -s <(printf 'MY CUSTOMIZED PULL PROMPT v1\n') \
       "$TMPHOME8/.config/agenty/workflows/worker.md" \
  && ok "catalog: customized legacy prompt migrated into the user catalog" \
  || bad "catalog: customized legacy prompt was not migrated (or migrated wrong)"
# LOCA-158: after the migration the leftover is retired — original path gone,
# backup present and carrying the customization (the only pull retirement
# backup at this point: this was the first install that saw a legacy file).
[[ ! -e "$TMPHOME8/.config/agenty/prompt-pull.md" ]] \
  && ok "catalog: legacy file retired after migration (LOCA-158)" \
  || bad "catalog: legacy prompt file not retired"
retire_b="$(find "$TMPHOME8/.config/agenty" -maxdepth 1 -name 'prompt-pull.md.bak-pre-retire-*' | head -1)"
[[ -n "$retire_b" ]] \
  && cmp -s <(printf 'MY CUSTOMIZED PULL PROMPT v1\n') "$retire_b" \
  && ok "catalog: retirement backup carries the customization" \
  || bad "catalog: retirement backup missing or not the customized content"
# C) one-shot + never-overwrite gates, in one re-run:
#    * the legacy pull prompt is edited AGAIN after the migration — the
#      migrated entry must NOT be re-copied over (fires exactly once);
#    * the user manages worker-resume themselves (entry pre-created) and the
#      legacy continue prompt differs from the seed — the existing entry must
#      survive untouched (gate: no user workflow entry exists yet).
printf 'MY CUSTOMIZED PULL PROMPT v2 — edited after the migration\n' \
  > "$TMPHOME8/.config/agenty/prompt-pull.md"
printf 'user-owned resume entry\n' \
  > "$TMPHOME8/.config/agenty/workflows/worker-resume.md"
printf 'MY CUSTOMIZED CONTINUE PROMPT\n' > "$TMPHOME8/.config/agenty/prompt-continue.md"
bk8_before="$(find "$TMPHOME8" -name '*.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox8 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "catalog: re-run install exits 0" || bad "catalog: re-run install exited non-zero"
cmp -s <(printf 'MY CUSTOMIZED PULL PROMPT v1\n') \
       "$TMPHOME8/.config/agenty/workflows/worker.md" \
  && ok "catalog: migration fires exactly once (later legacy edit not re-copied)" \
  || bad "catalog: a later legacy edit re-copied over the migrated entry"
cmp -s <(printf 'user-owned resume entry\n') \
       "$TMPHOME8/.config/agenty/workflows/worker-resume.md" \
  && ok "catalog: existing user entry never overwritten (gate: no user entry yet)" \
  || bad "catalog: re-run overwrote the user's worker-resume entry"
bk8_after="$(find "$TMPHOME8" -name '*.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk8_before" == "$bk8_after" ]] \
  && ok "catalog: re-run idempotent (no new backups)" \
  || bad "catalog: re-run created backups — not idempotent"
# D) LOCA-160: a stale-but-unedited legacy prompt — an upgraded machine's
#    config file is an OLDER version of the seed (seeding never refreshes an
#    existing file), so it differs from the current template too. The
#    migration must not misread that as a customization: a legacy file
#    matching ANY git version of the seed is a stale seed — no user entry is
#    created and the share tree keeps the current seeds. Without the guard
#    the first template evolution after seeding fired the false positive and
#    the stale overlay shadowed the new seeds by identity (the LOCA-160
#    deploy defect this check pins). LOCA-158 adds the retirement face: the
#    stale file is still never migrated AND it is not left in place either —
#    it is backed up and removed like any other leftover.
rm -f "$TMPHOME8/.config/agenty/workflows/worker.md"
# Snapshot the retire backups that already exist (from scenarios B/C) so the
# stale seed's backup — the new one this install creates — is identified by
# set difference, not by mtime ordering.
bk8_pull_before="$(find "$TMPHOME8/.config/agenty" -maxdepth 1 -name 'prompt-pull.md.bak-pre-retire-*' 2>/dev/null | sort)"
prev8="$(git -C "$ROOT" log --format=%H -2 -- templates/prompt-pull.md | tail -1)"
if [[ -n "$prev8" ]]; then
  git -C "$ROOT" show "$prev8:templates/prompt-pull.md" \
    > "$TMPHOME8/.config/agenty/prompt-pull.md"
  sandbox8 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
    && ok "catalog: stale-seed install exits 0" || bad "catalog: stale-seed install exited non-zero"
  [[ ! -e "$TMPHOME8/.config/agenty/workflows/worker.md" ]] \
    && ok "catalog: stale (unmodified) legacy prompt not migrated — matches an older seed version" \
    || bad "catalog: stale legacy prompt misread as a customization — the overlay shadows the new seeds"
  [[ ! -e "$TMPHOME8/.config/agenty/prompt-pull.md" ]] \
    && ok "catalog: stale legacy file retired (LOCA-158), never migrated" \
    || bad "catalog: stale legacy prompt file not retired"
  bk8_pull_after="$(find "$TMPHOME8/.config/agenty" -maxdepth 1 -name 'prompt-pull.md.bak-pre-retire-*' 2>/dev/null | sort)"
  retire_d="$(comm -13 <(printf '%s\n' "$bk8_pull_before") <(printf '%s\n' "$bk8_pull_after") | head -1)"
  [[ -n "$retire_d" ]] \
    && cmp -s <(git -C "$ROOT" show "$prev8:templates/prompt-pull.md") "$retire_d" \
    && ok "catalog: stale-seed retirement backup carries the stale seed" \
    || bad "catalog: stale-seed retirement backup missing or wrong content"
else
  skip "catalog: stale-seed migration guard (no older seed version in history)"
fi
# E) LOCA-164 (2026-12-19): two install runs in the SAME second must never
#    clobber each other's retirement backups. That day's gate run failed on
#    exactly this: install.sh stamped backups with a second-precision TS, so
#    two installs completing the retirement step within one wall-clock second
#    produced the SAME backup name and the second `mv` silently overwrote the
#    first — retirement data loss (scenario D's set-difference then found no
#    new backup and went red by coincidence, not by design). This check makes
#    the collision deterministic instead of accidental: a frozen-clock `date`
#    shim (PANEL_SHIM precedent, but for the clock) forces every install here
#    to stamp the same second, and BOTH probes' backups must survive with
#    their own content. install.sh's fix is the single-point TS uniqueness
#    (`<ts>.<pid>`) — red without it, green with it.
E_SHIM="$TMPHOME8/e-shim"
mkdir -p "$E_SHIM"
E_FROZEN="$(date +%Y%m%d-%H%M%S)"
cat > "$E_SHIM/date" <<EOF
#!/bin/bash
printf '%s' '$E_FROZEN'
EOF
chmod +x "$E_SHIM/date"
# Same environment as sandbox8, plus the frozen clock on PATH.
e_install() {
  ( export HOME="$TMPHOME8" XDG_RUNTIME_DIR="$TMPHOME8/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    export PATH="$E_SHIM:$PATH"
    "$ROOT/install.sh" --no-enable )
}
# Count retirement backups whose FIRST line is exactly the probe text.
e_probe_backups() {
  find "$TMPHOME8/.config/agenty" -maxdepth 1 \
       -name 'prompt-pull.md.bak-pre-retire-*' \
       -exec grep -lFx "$1" {} + 2>/dev/null | wc -l
}
printf 'LOCA164 FROZEN PROBE E1\n' > "$TMPHOME8/.config/agenty/prompt-pull.md"
e_install >/dev/null 2>&1 \
  && ok "catalog: frozen-clock install #1 exits 0" \
  || bad "catalog: frozen-clock install #1 exited non-zero"
[[ ! -e "$TMPHOME8/.config/agenty/prompt-pull.md" ]] \
  && ok "catalog: frozen-clock probe E1 retired" \
  || bad "catalog: frozen-clock probe E1 not retired"
[[ "$(e_probe_backups 'LOCA164 FROZEN PROBE E1')" == "1" ]] \
  && ok "catalog: frozen-clock backup carries probe E1" \
  || bad "catalog: frozen-clock backup for probe E1 missing or wrong content"
printf 'LOCA164 FROZEN PROBE E2\n' > "$TMPHOME8/.config/agenty/prompt-pull.md"
e_install >/dev/null 2>&1 \
  && ok "catalog: frozen-clock install #2 exits 0" \
  || bad "catalog: frozen-clock install #2 exited non-zero"
[[ "$(e_probe_backups 'LOCA164 FROZEN PROBE E2')" == "1" ]] \
  && ok "catalog: frozen-clock backup carries probe E2" \
  || bad "catalog: frozen-clock backup for probe E2 missing or wrong content"
[[ "$(e_probe_backups 'LOCA164 FROZEN PROBE E1')" == "1" ]] \
  && ok "catalog: same-second installs never clobber retirement backups (LOCA-164)" \
  || bad "catalog: same-second install clobbered probe E1's backup — TS is not per-process unique"

echo "== panel service packaging (LOCA-33, sandboxed HOME #4) =="
# The panel's systemd unit is OPT-IN (default OFF): install.sh seeds and
# enables agenty-panel.service only with AGENTY_ENABLE_PANEL=1, never
# overwrites an existing unit, and uninstall.sh removes it with a backup.
# The sandbox has no real user bus (the hermetic guard above proves it), so
# a FAKE systemctl stands in — the same PATH-shim pattern tests/panel.sh
# uses for sudo: it records every call to $PANEL_SYSCTL_LOG, claims a
# reachable bus, and answers `list-unit-files` from the sandbox's own
# ~/.config/systemd/user. It is a test double only; nothing here can reach
# the real manager.
smoke_sandbox TMPHOME4
smoke_sandbox PANEL_SHIM
# LOCA-57: the custom-watcher systemd-wiring checks get their own sandbox HOME
# (they reuse the systemctl shim defined above). Registered with the sandbox
# list, so the EXIT trap cleans it up.
smoke_sandbox TMPHOME6
# LOCA-87: the web-UI unit's packaging checks get their own sandbox HOME
# (they reuse the systemctl shim defined below). Registered with the sandbox
# list, so the EXIT trap cleans it up.
smoke_sandbox TMPHOME7
cat > "$PANEL_SHIM/systemctl" <<'EOF'
#!/usr/bin/env bash
# fake systemctl for the hermetic panel-packaging checks (LOCA-33)
printf '%s\n' "$*" >> "${PANEL_SYSCTL_LOG:-/dev/null}"
case "$*" in
  *show-environment*) exit 0 ;;
  *list-unit-files*)
    u="${@: -1}"
    if [[ -e "$HOME/.config/systemd/user/$u" ]]; then exit 0; else exit 1; fi ;;
  *) exit 0 ;;
esac
EOF
chmod +x "$PANEL_SHIM/systemctl"
sandbox4() {
  ( export HOME="$TMPHOME4" XDG_RUNTIME_DIR="$TMPHOME4/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12: same DBUS leak vector as sandbox()/sandbox2()/sandbox3().
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    export PANEL_SYSCTL_LOG="$TMPHOME4/systemctl.log"
    # LOCA-24: same toolchain override + shared build cache as the others.
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    # the fake systemctl shadows the real one for this sandbox only
    export PATH="$PANEL_SHIM:$PATH"
    "$@" )
}
PANEL_UNIT="$TMPHOME4/.config/systemd/user/agenty-panel.service"

# static shape of the template (house rules): %h specifier for portability,
# own-line comments only, [Install] present so `systemctl --user enable`
# can wire it in, and the watcher's restart-on-failure house style
if [[ -f "$ROOT/systemd/agenty-panel.service" ]]; then
  grep -qE '^ExecStart=%h/\.local/bin/agenty panel$' "$ROOT/systemd/agenty-panel.service" \
    && ok "panel unit: ExecStart uses the %h-portable deployed binary" \
    || bad "panel unit: ExecStart missing or not %h-portable"
  if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-panel.service"; then
    bad "panel unit: inline comment after a value (house rule: own line only)"
  else
    ok "panel unit: no inline comments after values"
  fi
  grep -q '^WantedBy=default.target' "$ROOT/systemd/agenty-panel.service" \
    && ok "panel unit: [Install] WantedBy present (enable-able)" \
    || bad "panel unit: no [Install]/WantedBy — enable could not wire it"
  grep -q '^Restart=on-failure' "$ROOT/systemd/agenty-panel.service" \
    && ok "panel unit: restart-on-failure (watcher house style)" \
    || bad "panel unit: no Restart=on-failure"
else
  bad "panel unit: systemd/agenty-panel.service missing"
fi

# 1) DEFAULT install: the panel unit is NOT seeded and NOT enabled —
#    autostart stays OFF unless the operator opts in. The watcher's enable
#    line is the control: it proves the shim records enables at all.
: > "$TMPHOME4/systemctl.log"
sandbox4 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "panel: default install exits 0" || bad "panel: default install exited non-zero"
[[ ! -e "$PANEL_UNIT" ]] \
  && ok "panel: unit NOT installed by default (autostart OFF)" \
  || bad "panel: default install seeded the panel unit"
if grep -q 'enable agenty-panel' "$TMPHOME4/systemctl.log"; then
  bad "panel: default run enabled the panel unit"
else
  ok "panel: default run never enables the panel unit"
fi
if grep -q 'enable agenty-watch' "$TMPHOME4/systemctl.log"; then
  ok "panel: control — watcher enable IS logged (shim records enables)"
else
  bad "panel: control failed — no watcher enable line (shim not recording?)"
fi

# 2) OPT-IN install: the unit lands matching the repo template and is enabled
sandbox4 env AGENTY_ENABLE_PANEL=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "panel: opt-in install exits 0" || bad "panel: opt-in install exited non-zero"
if [[ -e "$PANEL_UNIT" ]] && cmp -s "$ROOT/systemd/agenty-panel.service" "$PANEL_UNIT"; then
  ok "panel: opt-in installed the unit (identical to the repo template)"
else
  bad "panel: opt-in did not install the repo unit template"
fi
grep -q 'enable agenty-panel.service' "$TMPHOME4/systemctl.log" \
  && ok "panel: opt-in enabled the panel unit" \
  || bad "panel: opt-in did not enable the panel unit"

# 3) idempotence: re-running the opt-in install is a no-op (no new backups)
bk_before="$(find "$TMPHOME4" -name 'agenty-panel.service.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox4 env AGENTY_ENABLE_PANEL=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "panel: opt-in re-run exits 0" || bad "panel: opt-in re-run exited non-zero"
bk_after="$(find "$TMPHOME4" -name 'agenty-panel.service.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "panel: opt-in re-run idempotent (no new backups)" \
  || bad "panel: opt-in re-run created backups — not idempotent"

# 4) never overwrite: a differing existing unit is left in place
printf '[Unit]\nDescription=operator-owned panel unit (not the repo template)\n' > "$PANEL_UNIT"
sandbox4 env AGENTY_ENABLE_PANEL=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "panel: run over a modified unit exits 0" || bad "panel: run over a modified unit exited non-zero"
grep -q 'operator-owned panel unit' "$PANEL_UNIT" \
  && ok "panel: modified existing unit left in place (never overwritten)" \
  || bad "panel: install overwrote an existing unit"

# 5) uninstall removes the unit (with a backup) and keeps the config
sandbox4 "$ROOT/uninstall.sh" >/dev/null 2>&1 \
  && ok "panel: uninstall exits 0" || bad "panel: uninstall exited non-zero"
[[ ! -e "$PANEL_UNIT" ]] \
  && ok "panel: uninstall removed the unit" || bad "panel: uninstall left the unit in place"
if find "$TMPHOME4" -name 'agenty-panel.service.bak-uninstall-*' 2>/dev/null | grep -q .; then
  ok "panel: removed unit backed up first"
else
  bad "panel: removed unit was not backed up"
fi
grep -q 'disable agenty-panel.service' "$TMPHOME4/systemctl.log" \
  && ok "panel: uninstall disabled the unit" || bad "panel: uninstall did not disable the unit"
[[ -f "$TMPHOME4/.config/agenty/watch.conf" ]] \
  && ok "panel: uninstall kept the config" || bad "panel: uninstall removed the config"

echo "== web-UI service packaging (LOCA-87, sandboxed HOME #7) =="
# The web-UI unit is OPT-IN too (default OFF), and for a stronger reason:
# `agenty ui` serves a PAM login and the operational API on a NETWORK bind.
# install.sh seeds and enables agenty-ui.service only with
# AGENTY_ENABLE_UI=1, never overwrites an existing unit, and uninstall.sh
# removes it with a backup. Same fake-systemctl shim as the panel block —
# a test double only; nothing here can reach the real manager.
sandbox7() {
  ( export HOME="$TMPHOME7" XDG_RUNTIME_DIR="$TMPHOME7/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12: same DBUS leak vector as the other sandboxes.
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    export PANEL_SYSCTL_LOG="$TMPHOME7/systemctl.log"
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    # the fake systemctl shadows the real one for this sandbox only
    export PATH="$PANEL_SHIM:$PATH"
    "$@" )
}
UI_UNIT="$TMPHOME7/.config/systemd/user/agenty-ui.service"

# static shape of the template (same house rules as the panel unit)
if [[ -f "$ROOT/systemd/agenty-ui.service" ]]; then
  grep -qE '^ExecStart=%h/\.local/bin/agenty ui$' "$ROOT/systemd/agenty-ui.service" \
    && ok "ui unit: ExecStart uses the %h-portable deployed binary" \
    || bad "ui unit: ExecStart missing or not %h-portable"
  if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-ui.service"; then
    bad "ui unit: inline comment after a value (house rule: own line only)"
  else
    ok "ui unit: no inline comments after values"
  fi
  grep -q '^WantedBy=default.target' "$ROOT/systemd/agenty-ui.service" \
    && ok "ui unit: [Install] WantedBy present (enable-able)" \
    || bad "ui unit: no [Install]/WantedBy — enable could not wire it"
  grep -q '^Restart=on-failure' "$ROOT/systemd/agenty-ui.service" \
    && ok "ui unit: restart-on-failure (watcher house style)" \
    || bad "ui unit: no Restart=on-failure"
else
  bad "ui unit: systemd/agenty-ui.service missing"
fi

# 1) DEFAULT install: the ui unit is NOT seeded and NOT enabled — the
#    network face stays OFF unless the operator opts in.
: > "$TMPHOME7/systemctl.log"
sandbox7 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "ui: default install exits 0" || bad "ui: default install exited non-zero"
[[ ! -e "$UI_UNIT" ]] \
  && ok "ui: unit NOT installed by default (network face stays OFF)" \
  || bad "ui: default install seeded the ui unit"
if grep -q 'enable agenty-ui' "$TMPHOME7/systemctl.log"; then
  bad "ui: default run enabled the ui unit"
else
  ok "ui: default run never enables the ui unit"
fi

# 2) OPT-IN install: the unit lands matching the repo template and is enabled
sandbox7 env AGENTY_ENABLE_UI=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "ui: opt-in install exits 0" || bad "ui: opt-in install exited non-zero"
if [[ -e "$UI_UNIT" ]] && cmp -s "$ROOT/systemd/agenty-ui.service" "$UI_UNIT"; then
  ok "ui: opt-in installed the unit (identical to the repo template)"
else
  bad "ui: opt-in did not install the repo unit template"
fi
grep -q 'enable agenty-ui.service' "$TMPHOME7/systemctl.log" \
  && ok "ui: opt-in enabled the ui unit" \
  || bad "ui: opt-in did not enable the ui unit"

# 3) idempotence: re-running the opt-in install is a no-op (no new backups)
bk_before="$(find "$TMPHOME7" -name 'agenty-ui.service.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox7 env AGENTY_ENABLE_UI=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "ui: opt-in re-run exits 0" || bad "ui: opt-in re-run exited non-zero"
bk_after="$(find "$TMPHOME7" -name 'agenty-ui.service.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "ui: opt-in re-run idempotent (no new backups)" \
  || bad "ui: opt-in re-run created backups — not idempotent"

# 4) never overwrite: a differing existing unit is left in place
printf '[Unit]\nDescription=operator-owned ui unit (not the repo template)\n' > "$UI_UNIT"
sandbox7 env AGENTY_ENABLE_UI=1 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "ui: run over a modified unit exits 0" || bad "ui: run over a modified unit exited non-zero"
grep -q 'operator-owned ui unit' "$UI_UNIT" \
  && ok "ui: modified existing unit left in place (never overwritten)" \
  || bad "ui: install overwrote an existing unit"

# 5) uninstall removes the unit (with a backup) and keeps the config
sandbox7 "$ROOT/uninstall.sh" >/dev/null 2>&1 \
  && ok "ui: uninstall exits 0" || bad "ui: uninstall exited non-zero"
[[ ! -e "$UI_UNIT" ]] \
  && ok "ui: uninstall removed the unit" || bad "ui: uninstall left the unit in place"
if find "$TMPHOME7" -name 'agenty-ui.service.bak-uninstall-*' 2>/dev/null | grep -q .; then
  ok "ui: removed unit backed up first"
else
  bad "ui: removed unit was not backed up"
fi
grep -q 'disable agenty-ui.service' "$TMPHOME7/systemctl.log" \
  && ok "ui: uninstall disabled the unit" || bad "ui: uninstall did not disable the unit"

# LOCA-57: the custom-watcher systemd wiring — the deployment half of
# docs/PLAN-custom-watchers.md §7. The every-minute timer (agenty-custom.timer)
# and its oneshot service (agenty-custom.service) are installed + enabled by
# install.sh exactly like the maintenance timer, and uninstall.sh disables +
# removes them. The sandbox has no real user bus (the hermetic guard above
# proves it), so the systemctl shim from the panel block stands in — a test
# double only, nothing here can reach the real manager.
echo "== custom watcher systemd wiring (LOCA-57) =="
CUSTOM_SERVICE="$TMPHOME6/.config/systemd/user/agenty-custom.service"
CUSTOM_TIMER="$TMPHOME6/.config/systemd/user/agenty-custom.timer"
sandbox5() {
  ( export HOME="$TMPHOME6" XDG_RUNTIME_DIR="$TMPHOME6/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12: same DBUS leak vector as the other sandboxes.
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # the shim's call log for this sandbox (the shim binary is shared with panel)
    export PANEL_SYSCTL_LOG="$TMPHOME6/systemctl.log"
    # LOCA-24: same toolchain override + shared build cache as the others.
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    # the fake systemctl shadows the real one for this sandbox only
    export PATH="$PANEL_SHIM:$PATH"
    "$@" )
}

# static shape of the two templates (house rules): the SERVICE is oneshot,
# %h-portable, resource-bounded and carries NO [Install] (only the timer or a
# hand starts it — enabling it standalone would fire a check at every boot);
# the TIMER fires every minute, does not replay missed fires, and IS
# install-able. Same no-inline-comment-after-a-value rule as the panel unit.
if [[ -f "$ROOT/systemd/agenty-custom.service" ]]; then
  grep -qE '^Type=oneshot$' "$ROOT/systemd/agenty-custom.service" \
    && ok "custom unit: service is oneshot" || bad "custom unit: service is not oneshot"
  grep -qE '^ExecStart=%h/\.local/bin/agenty watchers check-due$' "$ROOT/systemd/agenty-custom.service" \
    && ok "custom unit: service ExecStart runs check-due via the %h binary" \
    || bad "custom unit: service ExecStart missing or not the %h check-due path"
  grep -qE '^Nice=19$' "$ROOT/systemd/agenty-custom.service" \
    && ok "custom unit: service Nice=19" || bad "custom unit: service missing Nice=19"
  grep -qE '^CPUWeight=10$' "$ROOT/systemd/agenty-custom.service" \
    && ok "custom unit: service CPUWeight=10" || bad "custom unit: service missing CPUWeight=10"
  grep -qE '^MemoryMax=' "$ROOT/systemd/agenty-custom.service" \
    && ok "custom unit: service MemoryMax set" || bad "custom unit: service missing MemoryMax"
  if grep -q '^\[Install\]' "$ROOT/systemd/agenty-custom.service"; then
    bad "custom unit: service must carry no [Install] (timer-or-hand start only)"
  else
    ok "custom unit: service has no [Install] (never enabled standalone)"
  fi
  if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-custom.service"; then
    bad "custom unit: service has an inline comment after a value (house rule)"
  else
    ok "custom unit: service has no inline comments after values"
  fi
else
  bad "custom unit: systemd/agenty-custom.service missing"
fi
if [[ -f "$ROOT/systemd/agenty-custom.timer" ]]; then
  grep -qE '^OnCalendar=\*-\*-\* \*:\*:[0-9]{2}$' "$ROOT/systemd/agenty-custom.timer" \
    && ok "custom unit: timer fires every minute" || bad "custom unit: timer OnCalendar is not every-minute"
  grep -qE '^Persistent=false$' "$ROOT/systemd/agenty-custom.timer" \
    && ok "custom unit: timer Persistent=false (a missed fire is absorbed by due-ness)" \
    || bad "custom unit: timer missing Persistent=false"
  if grep -q '^\[Install\]' "$ROOT/systemd/agenty-custom.timer" \
     && grep -q '^WantedBy=timers.target' "$ROOT/systemd/agenty-custom.timer"; then
    ok "custom unit: timer [Install] WantedBy=timers.target (enable-able)"
  else
    bad "custom unit: timer missing [Install]/WantedBy=timers.target"
  fi
  if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-custom.timer"; then
    bad "custom unit: timer has an inline comment after a value (house rule)"
  else
    ok "custom unit: timer has no inline comments after values"
  fi
else
  bad "custom unit: systemd/agenty-custom.timer missing"
fi

# 1) default install: both units land matching the repo templates, the TIMER is
#    enabled (the service never is — it has no [Install]), and watchers.d is
#    seeded EMPTY — the framework ships no definitions.
: > "$TMPHOME6/systemctl.log"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "custom: install exits 0" || bad "custom: install exited non-zero"
if [[ -e "$CUSTOM_SERVICE" ]] && cmp -s "$ROOT/systemd/agenty-custom.service" "$CUSTOM_SERVICE"; then
  ok "custom: service installed (identical to the repo template)"
else
  bad "custom: service missing or differs from the repo template"
fi
if [[ -e "$CUSTOM_TIMER" ]] && cmp -s "$ROOT/systemd/agenty-custom.timer" "$CUSTOM_TIMER"; then
  ok "custom: timer installed (identical to the repo template)"
else
  bad "custom: timer missing or differs from the repo template"
fi
grep -q 'enable agenty-custom.timer' "$TMPHOME6/systemctl.log" \
  && ok "custom: timer enabled" || bad "custom: timer not enabled"
if grep -q 'enable agenty-custom.service' "$TMPHOME6/systemctl.log"; then
  bad "custom: the service was enabled (no [Install] — timer-or-hand start only)"
else
  ok "custom: service never enabled standalone"
fi
[[ -d "$TMPHOME6/.config/agenty/watchers.d" ]] \
  && ok "custom: watchers.d seeded" || bad "custom: watchers.d not seeded"
if [[ -d "$TMPHOME6/.config/agenty/watchers.d" ]] \
   && [[ -z "$(ls -A "$TMPHOME6/.config/agenty/watchers.d" 2>/dev/null)" ]]; then
  ok "custom: watchers.d empty (no definitions shipped)"
else
  bad "custom: watchers.d not empty — the framework must ship no definitions"
fi

# 2) idempotence: re-running the install is a no-op (no new unit backups)
bk_before="$(find "$TMPHOME6" -name 'agenty-custom.*.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "custom: re-run exits 0" || bad "custom: re-run exited non-zero"
bk_after="$(find "$TMPHOME6" -name 'agenty-custom.*.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "custom: re-run idempotent (no new backups)" \
  || bad "custom: re-run created backups — not idempotent"

# 3) the DEPLOYED engine is a clean no-op on the seeded-empty watchers.d — the
#    "empty watchers.d / timer disabled" acceptance criterion, exercised
#    against the actual deployed binary (Go mode only; the engine suite's CW1
#    proves the same no-op hermetically with the fixture binary).
if [[ -n "$SMOKE_GO" && -x "$TMPHOME6/.local/bin/agenty" ]]; then
  cw_rc=0
  timeout 30 env HOME="$TMPHOME6" PATH=/usr/bin:/bin \
    "$TMPHOME6/.local/bin/agenty" watchers check-due >/dev/null 2>&1 || cw_rc=$?
  if (( cw_rc == 0 )); then
    ok "custom: deployed check-due is a clean no-op on empty watchers.d"
  else
    bad "custom: deployed check-due was not a clean no-op (rc=$cw_rc)"
  fi
fi

# 4) uninstall disables + removes both units (with backups) and keeps the
#    config — watchers.d is machine config and is never touched.
sandbox5 "$ROOT/uninstall.sh" >/dev/null 2>&1 \
  && ok "custom: uninstall exits 0" || bad "custom: uninstall exited non-zero"
[[ ! -e "$CUSTOM_TIMER" ]] \
  && ok "custom: uninstall removed the timer" || bad "custom: uninstall left the timer in place"
[[ ! -e "$CUSTOM_SERVICE" ]] \
  && ok "custom: uninstall removed the service" || bad "custom: uninstall left the service in place"
grep -q 'disable agenty-custom.timer' "$TMPHOME6/systemctl.log" \
  && ok "custom: uninstall disabled the timer" || bad "custom: uninstall did not disable the timer"
[[ -d "$TMPHOME6/.config/agenty/watchers.d" ]] \
  && ok "custom: uninstall kept watchers.d (config untouched)" \
  || bad "custom: uninstall removed watchers.d"

echo "== maintenance watcher cadence (LOCA-81, hourly default since LOCA-119) =="
# LOCA-81: the cadence is an operator tunable — MAINT_ON_CALENDAR in the live
# maintenance.conf (seeded once, never overwritten) overrides the repo
# template's cadence, and install.sh renders the installed timer from it.
# LOCA-119 (2026-12-17): the shipped DEFAULT moved daily → HOURLY — product
# work plugged in between attempts can finish shortly, and a daily cadence
# delayed maintenance findings by up to 24 h; the idle gate still decides at
# run time whether the box is free (product work keeps priority). Checks: the
# shipped default is hourly, the conf template ships the key at the hourly
# default, a fresh sandbox install lands the hourly default, re-runs stay
# idempotent, a conf cadence wins (and its render is stable across re-runs),
# and a conf predating the key falls back to the hourly default — the upgrade
# path for existing machines (this box's live conf predates the key). Reuses
# the LOCA-57 sandbox (systemctl shim + full install); the custom block's
# uninstall above removed the units, so the first install here is a fresh one.
MAINT_TIMER="$TMPHOME6/.config/systemd/user/agenty-maintenance.timer"
MAINT_CONF_LIVE="$TMPHOME6/.config/agenty/maintenance.conf"

# static shape of the shipped default (house rules as elsewhere): hourly
# (every hour at :00), no inline comment after a value, and the conf template
# ships the key at the same hourly default.
grep -qE '^OnCalendar=\*-\*-\* \*:00:00$' "$ROOT/systemd/agenty-maintenance.timer" \
  && ok "maint cadence: shipped default is hourly" \
  || bad "maint cadence: shipped default is not hourly"
if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-maintenance.timer"; then
  bad "maint cadence: timer has an inline comment after a value (house rule)"
else
  ok "maint cadence: timer has no inline comments after values"
fi
grep -qE '^MAINT_ON_CALENDAR="\*-\*-\* \*:00:00"' "$ROOT/watchers/maintenance/maintenance.conf" \
  && ok "maint cadence: conf template ships MAINT_ON_CALENDAR at the hourly default" \
  || bad "maint cadence: conf template does not ship MAINT_ON_CALENDAR at the hourly default"

# 1) fresh install: the timer lands with the hourly default
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "maint cadence: install exits 0" || bad "maint cadence: install exited non-zero"
grep -qE '^OnCalendar=\*-\*-\* \*:00:00$' "$MAINT_TIMER" \
  && ok "maint cadence: installed timer fires hourly by default" \
  || bad "maint cadence: installed timer is not hourly by default"

# 2) idempotence: a re-run with no conf change adds no unit backups
bk_before="$(find "$TMPHOME6" -name 'agenty-maintenance.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "maint cadence: re-run exits 0" || bad "maint cadence: re-run exited non-zero"
bk_after="$(find "$TMPHOME6" -name 'agenty-maintenance.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "maint cadence: re-run idempotent (no new backups)" \
  || bad "maint cadence: re-run created backups — not idempotent"

# 3) configurable: the live conf's cadence wins, and the render is stable
#    (a second run with the same conf adds no backup)
sed -i 's|^MAINT_ON_CALENDAR=.*|MAINT_ON_CALENDAR="Mon *-*-* 06:00:00"|' "$MAINT_CONF_LIVE"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "maint cadence: conf-cadence run exits 0" || bad "maint cadence: conf-cadence run exited non-zero"
grep -qE '^OnCalendar=Mon \*-\*-\* 06:00:00$' "$MAINT_TIMER" \
  && ok "maint cadence: live-conf cadence installed (period configurable)" \
  || bad "maint cadence: live-conf cadence was ignored"
bk_before="$(find "$TMPHOME6" -name 'agenty-maintenance.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "maint cadence: conf-cadence re-run exits 0" || bad "maint cadence: conf-cadence re-run exited non-zero"
bk_after="$(find "$TMPHOME6" -name 'agenty-maintenance.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
[[ "$bk_before" == "$bk_after" ]] \
  && ok "maint cadence: conf-driven render is stable (no new backups)" \
  || bad "maint cadence: conf-driven render is not stable"

# 4) back-compat: a conf predating the key (or without it) falls back to the
#    shipped hourly default — the upgrade path for existing machines (this
#    box's live conf, seeded 2026-12-12, predates the key)
grep -v '^MAINT_ON_CALENDAR=' "$MAINT_CONF_LIVE" > "$MAINT_CONF_LIVE.new" \
  && mv "$MAINT_CONF_LIVE.new" "$MAINT_CONF_LIVE"
sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
  && ok "maint cadence: pre-key-conf run exits 0" || bad "maint cadence: pre-key-conf run exited non-zero"
grep -qE '^OnCalendar=\*-\*-\* \*:00:00$' "$MAINT_TIMER" \
  && ok "maint cadence: conf without the key falls back to hourly default" \
  || bad "maint cadence: missing key did not fall back to the default"

# LOCA-250: the audit scheduler's cadence tunable and units — the audit
# mirror of the maintenance test above. Checks: the shipped default is DAILY
# 04:00 (an audit pass is a long, agent-heavy run — it belongs overnight; the
# idle gate at run time decides whether the box is free), the conf template
# ships AUDIT_ON_CALENDAR at the same default, the service carries the
# house-rule shape (oneshot, %h-portable, bounded, no [Install]), a sandbox
# install lands both units, re-runs stay idempotent, a conf cadence wins
# (stable render), a conf without the key falls back to the shipped default,
# and the live conf is never overwritten. Skips cleanly without a Go
# toolchain — install.sh then deploys the bash fallback and no audit units
# with it (a timer firing `agenty audit scan --timer` against the wrapper
# would fail on every fire).
AUDIT_TIMER="$TMPHOME6/.config/systemd/user/agenty-audit.timer"
AUDIT_SERVICE="$TMPHOME6/.config/systemd/user/agenty-audit.service"
AUDIT_CONF_LIVE="$TMPHOME6/.config/agenty/audit.conf"

grep -qE '^OnCalendar=\*-\*-\* 04:00:00$' "$ROOT/systemd/agenty-audit.timer" \
  && ok "audit cadence: shipped default is daily 04:00" \
  || bad "audit cadence: shipped default is not daily 04:00"
if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-audit.timer"; then
  bad "audit cadence: timer has an inline comment after a value (house rule)"
else
  ok "audit cadence: timer has no inline comments after values"
fi
grep -qE '^AUDIT_ON_CALENDAR="\*-\*-\* 04:00:00"' "$ROOT/config/audit.template.conf" \
  && ok "audit cadence: conf template ships AUDIT_ON_CALENDAR at the daily default" \
  || bad "audit cadence: conf template does not ship AUDIT_ON_CALENDAR at the daily default"
if [[ ! -f "$ROOT/systemd/agenty-audit.service" ]]; then
  bad "audit cadence: agenty-audit.service is missing from the repo"
else
  grep -qE '^Type=oneshot$' "$ROOT/systemd/agenty-audit.service" \
    && ok "audit unit: service is oneshot" || bad "audit unit: service is not oneshot"
  grep -qE '^ExecStart=%h/\.local/bin/agenty audit scan --timer$' "$ROOT/systemd/agenty-audit.service" \
    && ok "audit unit: service ExecStart runs the timer pass via the %h binary" \
    || bad "audit unit: service ExecStart missing or wrong"
  grep -qE '^Nice=19$' "$ROOT/systemd/agenty-audit.service" \
    && ok "audit unit: service Nice=19" || bad "audit unit: service missing Nice=19"
  grep -qE '^MemoryMax=' "$ROOT/systemd/agenty-audit.service" \
    && ok "audit unit: service MemoryMax set" || bad "audit unit: service missing MemoryMax"
  if grep -q '^\[Install\]' "$ROOT/systemd/agenty-audit.service"; then
    bad "audit unit: service must carry no [Install] (timer-or-hand start only)"
  else
    ok "audit unit: service has no [Install] (never enabled standalone)"
  fi
fi
grep -qE '^Persistent=false$' "$ROOT/systemd/agenty-audit.timer" \
  && ok "audit cadence: timer does not replay missed fires" \
  || bad "audit cadence: timer replays missed fires"

if [[ -z "$SMOKE_GO" ]]; then
  skip "audit cadence" "no Go toolchain — audit units are not installed (bash fallback)"
else
  # 1) install lands both units with the shipped default cadence
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: install exits 0" || bad "audit cadence: install exited non-zero"
  grep -qE '^OnCalendar=\*-\*-\* 04:00:00$' "$AUDIT_TIMER" \
    && ok "audit cadence: installed timer fires daily 04:00 by default" \
    || bad "audit cadence: installed timer is not daily 04:00 by default"
  grep -q 'audit scan --timer' "$AUDIT_SERVICE" \
    && ok "audit cadence: installed service runs the timer pass" \
    || bad "audit cadence: installed service does not run the timer pass"

  # 2) idempotence: a re-run with no conf change adds no unit backups
  bk_before="$(find "$TMPHOME6" -name 'agenty-audit.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: re-run exits 0" || bad "audit cadence: re-run exited non-zero"
  bk_after="$(find "$TMPHOME6" -name 'agenty-audit.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  [[ "$bk_before" == "$bk_after" ]] \
    && ok "audit cadence: re-run idempotent (no new backups)" \
    || bad "audit cadence: re-run created backups — not idempotent"

  # 3) configurable: the live conf's cadence wins, and the render is stable
  #    (a second run with the same conf adds no backup)
  sed -i 's|^AUDIT_ON_CALENDAR=.*|AUDIT_ON_CALENDAR="Mon *-*-* 06:00:00"|' "$AUDIT_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: conf-cadence run exits 0" || bad "audit cadence: conf-cadence run exited non-zero"
  grep -qE '^OnCalendar=Mon \*-\*-\* 06:00:00$' "$AUDIT_TIMER" \
    && ok "audit cadence: live-conf cadence installed (period configurable)" \
    || bad "audit cadence: live-conf cadence was ignored"
  bk_before="$(find "$TMPHOME6" -name 'agenty-audit.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: conf-cadence re-run exits 0" || bad "audit cadence: conf-cadence re-run exited non-zero"
  bk_after="$(find "$TMPHOME6" -name 'agenty-audit.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  [[ "$bk_before" == "$bk_after" ]] \
    && ok "audit cadence: conf-driven render is stable (no new backups)" \
    || bad "audit cadence: conf-driven render is not stable"

  # 4) back-compat: a conf without the key falls back to the shipped default
  grep -v '^AUDIT_ON_CALENDAR=' "$AUDIT_CONF_LIVE" > "$AUDIT_CONF_LIVE.new" \
    && mv "$AUDIT_CONF_LIVE.new" "$AUDIT_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: no-key-conf run exits 0" || bad "audit cadence: no-key-conf run exited non-zero"
  grep -qE '^OnCalendar=\*-\*-\* 04:00:00$' "$AUDIT_TIMER" \
    && ok "audit cadence: conf without the key falls back to the daily default" \
    || bad "audit cadence: missing key did not fall back to the default"

  # 5) the live conf is never overwritten — a user edit survives every re-run
  printf '# user marker — must survive re-installs\n' >> "$AUDIT_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "audit cadence: never-overwrite run exits 0" || bad "audit cadence: never-overwrite run exited non-zero"
  grep -q 'user marker' "$AUDIT_CONF_LIVE" \
    && ok "audit cadence: live conf never overwritten (user edit survives)" \
    || bad "audit cadence: install overwrote the live audit.conf"
fi

# LOCA-278: the bootstrap scan's cadence tunable and units — the bootstrap
# mirror of the audit test above. Checks: the shipped default is DAILY 05:00
# (after the audit's 04:00 — the two scheduled passes never compete for the
# box's idle samples; the idle gate at run time decides whether the box is
# free), the conf template ships BOOTSTRAP_ON_CALENDAR at the same default,
# the service carries the house-rule shape (oneshot, %h-portable, bounded,
# no [Install]), a sandbox install lands both units and seeds the conf,
# re-runs stay idempotent, a conf cadence wins (stable render), a conf
# without the key falls back to the shipped default, and the live conf is
# never overwritten. Skips cleanly without a Go toolchain — install.sh then
# deploys the bash fallback and no bootstrap units with it (a timer firing
# `agenty bootstrap scan --timer` against the wrapper would fail on every
# fire).
BOOTSTRAP_TIMER="$TMPHOME6/.config/systemd/user/agenty-bootstrap.timer"
BOOTSTRAP_SERVICE="$TMPHOME6/.config/systemd/user/agenty-bootstrap.service"
BOOTSTRAP_CONF_LIVE="$TMPHOME6/.config/agenty/bootstrap.conf"

grep -qE '^OnCalendar=\*-\*-\* 05:00:00$' "$ROOT/systemd/agenty-bootstrap.timer" \
  && ok "bootstrap cadence: shipped default is daily 05:00" \
  || bad "bootstrap cadence: shipped default is not daily 05:00"
if grep -qE '^[A-Za-z][A-Za-z0-9-]*=[^#]*#' "$ROOT/systemd/agenty-bootstrap.timer"; then
  bad "bootstrap cadence: timer has an inline comment after a value (house rule)"
else
  ok "bootstrap cadence: timer has no inline comments after values"
fi
grep -qE '^BOOTSTRAP_ON_CALENDAR="\*-\*-\* 05:00:00"' "$ROOT/config/bootstrap.template.conf" \
  && ok "bootstrap cadence: conf template ships BOOTSTRAP_ON_CALENDAR at the daily default" \
  || bad "bootstrap cadence: conf template does not ship BOOTSTRAP_ON_CALENDAR at the daily default"
if [[ ! -f "$ROOT/systemd/agenty-bootstrap.service" ]]; then
  bad "bootstrap cadence: agenty-bootstrap.service is missing from the repo"
else
  grep -qE '^Type=oneshot$' "$ROOT/systemd/agenty-bootstrap.service" \
    && ok "bootstrap unit: service is oneshot" || bad "bootstrap unit: service is not oneshot"
  grep -qE '^ExecStart=%h/\.local/bin/agenty bootstrap scan --timer$' "$ROOT/systemd/agenty-bootstrap.service" \
    && ok "bootstrap unit: service ExecStart runs the timer pass via the %h binary" \
    || bad "bootstrap unit: service ExecStart missing or wrong"
  grep -qE '^Nice=19$' "$ROOT/systemd/agenty-bootstrap.service" \
    && ok "bootstrap unit: service Nice=19" || bad "bootstrap unit: service missing Nice=19"
  grep -qE '^MemoryMax=' "$ROOT/systemd/agenty-bootstrap.service" \
    && ok "bootstrap unit: service MemoryMax set" || bad "bootstrap unit: service missing MemoryMax"
  if grep -q '^\[Install\]' "$ROOT/systemd/agenty-bootstrap.service"; then
    bad "bootstrap unit: service must carry no [Install] (timer-or-hand start only)"
  else
    ok "bootstrap unit: service has no [Install] (never enabled standalone)"
  fi
fi
grep -qE '^Persistent=false$' "$ROOT/systemd/agenty-bootstrap.timer" \
  && ok "bootstrap cadence: timer does not replay missed fires" \
  || bad "bootstrap cadence: timer replays missed fires"

if [[ -z "$SMOKE_GO" ]]; then
  skip "bootstrap cadence" "no Go toolchain — bootstrap units are not installed (bash fallback)"
else
  # 1) install lands both units with the shipped default cadence + seeds the conf
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: install exits 0" || bad "bootstrap cadence: install exited non-zero"
  grep -qE '^OnCalendar=\*-\*-\* 05:00:00$' "$BOOTSTRAP_TIMER" \
    && ok "bootstrap cadence: installed timer fires daily 05:00 by default" \
    || bad "bootstrap cadence: installed timer is not daily 05:00 by default"
  grep -q 'bootstrap scan --timer' "$BOOTSTRAP_SERVICE" \
    && ok "bootstrap cadence: installed service runs the timer pass" \
    || bad "bootstrap cadence: installed service does not run the timer pass"
  [[ -f "$BOOTSTRAP_CONF_LIVE" ]] \
    && ok "bootstrap cadence: install seeds bootstrap.conf" \
    || bad "bootstrap cadence: install did not seed bootstrap.conf"

  # 2) idempotence: a re-run with no conf change adds no unit backups
  bk_before="$(find "$TMPHOME6" -name 'agenty-bootstrap.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: re-run exits 0" || bad "bootstrap cadence: re-run exited non-zero"
  bk_after="$(find "$TMPHOME6" -name 'agenty-bootstrap.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  [[ "$bk_before" == "$bk_after" ]] \
    && ok "bootstrap cadence: re-run idempotent (no new backups)" \
    || bad "bootstrap cadence: re-run created backups — not idempotent"

  # 3) configurable: the live conf's cadence wins, and the render is stable
  #    (a second run with the same conf adds no backup)
  sed -i 's|^BOOTSTRAP_ON_CALENDAR=.*|BOOTSTRAP_ON_CALENDAR="Mon *-*-* 06:30:00"|' "$BOOTSTRAP_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: conf-cadence run exits 0" || bad "bootstrap cadence: conf-cadence run exited non-zero"
  grep -qE '^OnCalendar=Mon \*-\*-\* 06:30:00$' "$BOOTSTRAP_TIMER" \
    && ok "bootstrap cadence: live-conf cadence installed (period configurable)" \
    || bad "bootstrap cadence: live-conf cadence was ignored"
  bk_before="$(find "$TMPHOME6" -name 'agenty-bootstrap.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: conf-cadence re-run exits 0" || bad "bootstrap cadence: conf-cadence re-run exited non-zero"
  bk_after="$(find "$TMPHOME6" -name 'agenty-bootstrap.timer.bak-pre-repo-*' 2>/dev/null | wc -l)"
  [[ "$bk_before" == "$bk_after" ]] \
    && ok "bootstrap cadence: conf-driven render is stable (no new backups)" \
    || bad "bootstrap cadence: conf-driven render is not stable"

  # 4) back-compat: a conf without the key falls back to the shipped default
  grep -v '^BOOTSTRAP_ON_CALENDAR=' "$BOOTSTRAP_CONF_LIVE" > "$BOOTSTRAP_CONF_LIVE.new" \
    && mv "$BOOTSTRAP_CONF_LIVE.new" "$BOOTSTRAP_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: no-key-conf run exits 0" || bad "bootstrap cadence: no-key-conf run exited non-zero"
  grep -qE '^OnCalendar=\*-\*-\* 05:00:00$' "$BOOTSTRAP_TIMER" \
    && ok "bootstrap cadence: conf without the key falls back to the daily default" \
    || bad "bootstrap cadence: missing key did not fall back to the default"

  # 5) the live conf is never overwritten — a user edit survives every re-run
  printf '# user marker — must survive re-installs\n' >> "$BOOTSTRAP_CONF_LIVE"
  sandbox5 "$ROOT/install.sh" >/dev/null 2>&1 \
    && ok "bootstrap cadence: never-overwrite run exits 0" || bad "bootstrap cadence: never-overwrite run exited non-zero"
  grep -q 'user marker' "$BOOTSTRAP_CONF_LIVE" \
    && ok "bootstrap cadence: live conf never overwritten (user edit survives)" \
    || bad "bootstrap cadence: install overwrote the live bootstrap.conf"
fi

echo "== maintenance seed coverage (LOCA-117) =="
# LOCA-117 (2026-12-17, generalized in LOCA-198): the seed template's
# MAINT_TARGETS is what a fresh install's maintenance watcher starts from.
# LOCA-117 proved the seed must reproduce the onboarded projects; since
# LOCA-198 the seed carries NO operator entries (each user adds their own
# targets), so this check proves the mechanism generically: the template
# sources cleanly and declares MAINT_TARGETS as a valid (possibly empty)
# array — the state the coverage guard (LOCA-47) reads on every pass.
MAINT_CONF_TEMPLATE="$ROOT/watchers/maintenance/maintenance.conf"
if ( set -u; source "$MAINT_CONF_TEMPLATE" \
       && [[ "$(declare -p MAINT_TARGETS 2>/dev/null)" == "declare -a MAINT_TARGETS="* ]] ) \
   >/dev/null 2>&1; then
  ok "maint coverage: seed template declares a valid MAINT_TARGETS array"
else
  bad "maint coverage: seed template does not declare a valid MAINT_TARGETS array"
fi

echo "== maintenance self-containment rule (LOCA-119, LOCA-159 re-cut) =="
# LOCA-119 (operator task, 2026-12-17): product work stays higher priority,
# but every maintenance task must be SELF-CONTAINED — after it, the project is
# deployable to production at any time, never left broken mid-change. The rule
# lives where the worker reads it at task time: the task description the
# watcher posts (travels with every finding). The hourly cadence is guarded on
# the roadmap, where it is stated once. LOCA-159 re-cut: the shared
# skeleton's Dependency-maintenance copy was retired there (process prose
# moved to the skills), so its greps — including the stale "weekly Sunday"
# negative — are gone; the skeleton carries no maintenance prose to drift.
grep -q 'deployable to production at any time' "$ROOT/watchers/maintenance/maintenance.sh" \
  && ok "maint rule: watcher task description carries the self-containment rule" \
  || bad "maint rule: watcher task description lacks the self-containment rule"
grep -q 'hourly by default' "$ROOT/docs/ROADMAP.md" \
  && ok "maint rule: roadmap states the hourly cadence" \
  || bad "maint rule: roadmap does not state the hourly cadence"

echo "== maintenance stable-only policy (LOCA-121, LOCA-159 re-cut) =="
# LOCA-121 (operator ruling on vodoravno VODO-584, 2026-12-17): the watcher
# files STABLE upgrade targets only — never rc/beta/alpha/SNAPSHOT. The
# behavior is covered by tests/watcher.sh M19 (npm/gradle/pip rc fixtures +
# stable controls + the jackson-annotations case); these static checks guard
# the surfaces the rule must live on: the watcher's version funnel (the drop
# + its audit log + the policy line that travels with filed currency tasks)
# and the design doc. LOCA-159 re-cut: the shared skeleton's copy was
# retired there (process prose moved to the skills); the policy now travels
# with the filed task and lives in the design doc.
grep -q 'is_prerelease' "$ROOT/watchers/maintenance/maintenance.sh" \
  && grep -q 'dropped pre-release target' "$ROOT/watchers/maintenance/maintenance.sh" \
  && ok "maint stable-only: watcher funnel drops pre-release currency targets" \
  || bad "maint stable-only: watcher funnel lacks the pre-release drop"
grep -q 'Stable-only policy (LOCA-121)' "$ROOT/watchers/maintenance/maintenance.sh" \
  && ok "maint stable-only: filed currency tasks carry the policy" \
  || bad "maint stable-only: filed currency tasks lack the policy line"
grep -q 'LOCA-121 revision' "$ROOT/watchers/maintenance/README.md" \
  && ok "maint stable-only: design doc carries the revision section" \
  || bad "maint stable-only: design doc lacks the revision section"

echo "== live probes (optional) =="
if curl -fsS --max-time 3 "${AGENTY_VLLM_URL:-http://localhost:8000}/v1/models" >/dev/null 2>&1; then
  if bash bin/agenty --list-models >/dev/null 2>&1; then
    ok "wrapper lists models from the live engine"
  else
    bad "wrapper --list-models failed against the live engine"
  fi
else
  skip "wrapper live probe" "no model engine reachable"
fi

echo "== mcp-doctor dry-run probe (LOCA-16) =="
# mcp-doctor is the rotation-defense tool a watcher session runs when its
# paca/playwright MCP tools go missing or error: it diagnoses the stdio MCP
# stack and, on a dead child / missing tool pool, raises .agenty-mcp-stale
# for the watcher to rotate the session. Before LOCA-16 it existed only as a
# hand-maintained live file (the 2026-12-07 rename had to edit it by hand —
# that is how the gap was found); the repo copy is now the source of truth.
# Probe: run the tool in DEFAULT mode against a throwaway project dir, so a
# marker-raising path can never land a marker in the repo (asserted below).
# With no live-session context the tool's own diagnostics decide: backend
# down, no claude ancestor, or a minimal PATH are SKIPs, not failures. A real
# outcome must carry the tool's diagnostic output with a documented exit
# code (0 healthy | 1 marker raised | 2 backend down | 3 environment);
# anything else (crash, 126/127, exit without diagnostics) is a FAIL.
smoke_sandbox probe_proj
repo_marker_before=0; [[ -e "$ROOT/.agenty-mcp-stale" ]] && repo_marker_before=1
probe_out="$( "$ROOT/bin/mcp-doctor" "$probe_proj" 2>&1 )"
probe_rc=$?
repo_marker_after=0; [[ -e "$ROOT/.agenty-mcp-stale" ]] && repo_marker_after=1
case "$probe_rc" in
  0)
    if [[ "$probe_out" == *"HEALTHY"* ]]; then
      ok "mcp-doctor: stdio stack healthy (exit 0)"
    else
      bad "mcp-doctor: exit 0 without a HEALTHY report — $probe_out"
    fi ;;
  1)
    if [[ "$probe_out" == *"rotation marker raised"* ]]; then
      ok "mcp-doctor: rotation path ran (marker raised in the throwaway dir only, exit 1)"
    else
      bad "mcp-doctor: exit 1 without the rotation confirmation — $probe_out"
    fi ;;
  2)
    if [[ "$probe_out" == *"is DOWN"* ]]; then
      skip "mcp-doctor probe" "paca backend unreachable from the suite environment"
    else
      bad "mcp-doctor: exit 2 without the backend-down report — $probe_out"
    fi ;;
  3)
    case "$probe_out" in
      *"could not find a 'claude' ancestor"*|*"node not on PATH"*|*"not on PATH in this session"*)
        skip "mcp-doctor probe" "no live-session context ($(printf '%s' "$probe_out" | head -1))" ;;
      *)
        bad "mcp-doctor: undocumented exit 3 — $probe_out" ;;
    esac ;;
  *)
    bad "mcp-doctor: undocumented exit $probe_rc — $probe_out" ;;
esac
if (( repo_marker_before != repo_marker_after )); then
  bad "mcp-doctor probe touched the repo: .agenty-mcp-stale appeared or changed"
else
  ok "mcp-doctor probe left the repo untouched (no .agenty-mcp-stale change)"
fi
rm -rf "$probe_proj"

echo "== go unit tests + tools CLI (LOCA-40) =="
# The pluggable-tools resolver lands twice — Go (go/cmd/agenty/tools.go) and
# the bash oracle (watch.sh) — with byte-identical refusal strings; the
# watcher-side refusal parity is fixture J of tests/go-status-parity.sh and
# the behavior scenarios are tests/watcher.sh s27–s29. The `agenty tools`
# CLI itself is Go-only (the LOCA-30 `panel` precedent: the bash oracle never
# gets it, the wrapper parity harness never invokes it). Both steps below
# reuse the suite-shared GOCACHE the installer tests already warmed, so they
# stay fast even on the pre-commit path and are NOT behind the watcher-suite
# skip flag — every commit re-checks the CLI surface.
if [[ -z "$SMOKE_GO" ]]; then
  skip "go unit tests + tools CLI" "no Go toolchain reachable"
else
  smoke_sandbox TMPHOME5
  # LOCA-80 sandbox: a second throwaway HOME carrying an agents.json + a
  # plugin adapter that declares its own MCP-registration file.
  # LOCA-170: re-creating TMPHOME8 here (a second scenario's sandbox) is
  # safe — the registry keeps the old directory for the EXIT trap.
  smoke_sandbox TMPHOME8
  TOOLS_CONF5="$TMPHOME5/.config/agenty/tools.json"
  TOOLS_BUILT=0
  TOOLS_BIN="$TMPHOME5/agenty-tools"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" build -o "$TOOLS_BIN" ./cmd/agenty ) >"$TMPHOME5/build.log" 2>&1; then
    TOOLS_BUILT=1
    ok "tools: fixture binary built"
  else
    bad "tools: fixture binary build failed — $(tail -3 "$TMPHOME5/build.log" | tr '\n' ';')"
  fi
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./... ) >"$TMPHOME5/gotest.log" 2>&1; then
    ok "go unit tests green"
  else
    bad "go unit tests failed — $(tail -5 "$TMPHOME5/gotest.log" | tr '\n' ';')"
  fi
  # t5run: the CLI under a throwaway HOME (env -i — nothing leaks in from the
  # suite environment; the resolver reads only $HOME/.config/agenty and
  # $HOME/.claude.json).
  t5run() { env -i HOME="$TMPHOME5" PATH=/usr/bin:/bin "$TOOLS_BIN" tools "$@"; }
  seed5() { printf '{"$schema-note":"order = priority; first available tool wins","categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}\n' > "$TOOLS_CONF5"; }
  seed5_claude() { printf '{"mcpServers":{%s}}\n' "$1" > "$TMPHOME5/.claude.json"; }

  if (( TOOLS_BUILT )); then
  # 1) no config → the resolver is INACTIVE: nothing to refuse, check stays green
  out="$(t5run check 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"resolver inactive"* && "$out" == *"RESULT: ok"* ]]; then
    ok "tools: missing config — check exit 0, resolver inactive"
  else
    bad "tools: missing config — expected inactive/ok, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  mkdir -p "$TMPHOME5/.config/agenty"
  # 2) shipped defaults resolve (paca + doop registered) → green
  seed5; seed5_claude '"paca":{},"doop":{}'
  out="$(t5run check 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"RESULT: ok"* && "$out" == *"resolved paca"* \
                        && "$out" == *"resolved doop"* && "$out" == *"(required)"* ]]; then
    ok "tools: shipped defaults resolve — check green, required mark shown"
  else
    bad "tools: defaults — expected resolved/ok, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(t5run list 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"browser: (empty)"* ]]; then
    ok "tools: list shows the empty optional category"
  else
    bad "tools: list — expected the empty-category row, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 3) fallback order: first MISSING tool is skipped, the second wins.
  # check names the winner; list carries the per-tool statuses ("id(status)"
  # pairs) — both asserted, they are different rows of the same verdict.
  printf '{"categories":{"project-management":["paca"],"design":["doop","playwright"],"browser":[]}}\n' > "$TOOLS_CONF5"
  seed5_claude '"paca":{},"playwright":{}'
  out="$(t5run check 2>&1)"
  outl="$(t5run list 2>&1)"
  if [[ "$out" == *"resolved playwright"* && "$outl" == *"doop(missing), playwright(ok)"* ]]; then
    ok "tools: fallback chain picks the first AVAILABLE tool"
  else
    bad "tools: fallback — expected 'resolved playwright' (check) + 'doop(missing), playwright(ok)' (list), got: $(printf '%s%s' "$out" "$outl" | tr '\n' ';')"
  fi
  # 4) required category unresolved → RESULT: FAIL, exit 1 (the watcher refuses spawns on this)
  seed5; seed5_claude ''
  out="$(t5run check 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"RESULT: FAIL"* && "$out" == *"UNRESOLVED (paca: missing)"* ]]; then
    ok "tools: unresolved required category — check exit 1"
  else
    bad "tools: unresolved required — expected FAIL/exit 1, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 5) unreadable config → FAIL, exit 1 (the watcher refuses on this too)
  printf '{"categories": {\n' > "$TOOLS_CONF5"
  out="$(t5run check 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unreadable"* && "$out" == *"RESULT: FAIL"* ]]; then
    ok "tools: unreadable config — check exit 1"
  else
    bad "tools: unreadable — expected FAIL/exit 1, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  seed5
  # 6) set validates ids against the registry
  out="$(t5run set design zzz 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unknown tool id"* ]]; then
    ok "tools: set rejects an unknown tool id"
  else
    bad "tools: set unknown id — expected exit 1, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 7) set refuses to EMPTY the required category without --force
  out="$(t5run set project-management '' 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"--force"* ]]; then
    ok "tools: set refuses emptying the required category without --force"
  else
    bad "tools: set empty-required — expected exit 1 + --force hint, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 8) set writes the ordered list and preserves everything else
  out="$(t5run set design doop,playwright 2>&1)"; rc=$?
  if (( rc == 0 )) && jq -e '(.categories.design == ["doop","playwright"])
                             and (.["$schema-note"] != null)
                             and (.categories["project-management"] == ["paca"])
                             and (.categories.browser == [])' "$TOOLS_CONF5" >/dev/null 2>&1; then
    ok "tools: set writes the ordered list, preserves the rest of the config"
  else
    bad "tools: set write — expected rc 0 + the merged config, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 9) set --force empties the required category — with a warning on stdout
  out="$(t5run set project-management '' --force 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"warning"* ]] \
     && jq -e '.categories["project-management"] == []' "$TOOLS_CONF5" >/dev/null 2>&1; then
    ok "tools: set --force empties the required category (warned)"
  else
    bad "tools: set --force — expected warned write, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 10) --probe reports per server WITHOUT launching anything
  seed5; seed5_claude '"paca":{"command":"npx"},"doop":{"url":"http://127.0.0.1:9"}'
  out="$(t5run check --probe 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"probe:"* ]]; then
    ok "tools: --probe reports availability depth without launching"
  else
    bad "tools: --probe — expected probe rows, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 11) bare `tools` → usage listing the known ids, exit 1
  out="$(t5run 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *usage* && "$out" == *playwright* ]]; then
    ok "tools: bare invocation prints usage (known ids listed)"
  else
    bad "tools: bare invocation — expected usage/exit 1, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 12) LOCA-80: the MCP-registration file comes from the RESOLVED AGENT
  #     ADAPTER — a plugin adapter declaring "mcp-servers-file" drives the
  #     availability scan and the --probe, and a ~/.claude.json decoy proves
  #     the scan is not still reading the claude-shaped literal. With no
  #     agents.json the compiled-in defaults must still read ~/.claude.json
  #     (the unseeded machine's backward-compat guarantee).
  mkdir -p "$TMPHOME8/bin" "$TMPHOME8/.config/agenty/agents/stub-agent"
  printf '#!/bin/sh\nexit 0\n' > "$TMPHOME8/bin/stubagent"
  chmod +x "$TMPHOME8/bin/stubagent"
  printf '{"id":"stub-agent","display-name":"Stub Agent","binary":"stubagent","mcp-servers-file":"{{HOME}}/.stub-mcp.json"}\n' \
    > "$TMPHOME8/.config/agenty/agents/stub-agent/meta.json"
  printf '{"candidates":["stub-agent"],"selected":"stub-agent"}\n' > "$TMPHOME8/.config/agenty/agents.json"
  printf '{"categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}\n' > "$TMPHOME8/.config/agenty/tools.json"
  printf '{"mcpServers":{"paca":{"command":"true"}}}\n' > "$TMPHOME8/.stub-mcp.json"
  printf '{"mcpServers":{"doop":{}}}\n' > "$TMPHOME8/.claude.json"   # decoy — must NOT be read while an adapter is selected
  t8run() { env -i HOME="$TMPHOME8" PATH="$TMPHOME8/bin:/usr/bin:/bin" \
    AGENTY_AGENTS_DIR="$TMPHOME8/no-such-tree" "$TOOLS_BIN" tools "$@"; }
  out="$(t8run check 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"resolved paca"* && "$out" == *"doop: missing"* ]]; then
    ok "tools: registration file read through the resolved adapter (LOCA-80)"
  else
    bad "tools: LOCA-80 adapter registration — expected paca from the adapter's file + doop: missing despite the ~/.claude.json decoy, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(t8run check --probe 2>&1)"
  if [[ "$out" == *"probe: paca — command 'true' on PATH"* ]]; then
    ok "tools: --probe reads the adapter's registration file (LOCA-80)"
  else
    bad "tools: LOCA-80 probe — expected the probe row from the adapter's file, got: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # Defaults (no agents.json): the compiled-in claude-code facts still point
  # at ~/.claude.json — the decoy resolves, paca is missing, check fails.
  rm -rf "$TMPHOME8/.config/agenty/agents.json" "$TMPHOME8/.config/agenty/agents"
  out="$(t8run check 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"UNRESOLVED (paca: missing)"* && "$out" == *"resolved doop"* && "$out" == *"RESULT: FAIL"* ]]; then
    ok "tools: no agents.json → defaults still read ~/.claude.json (LOCA-80 compat)"
  else
    bad "tools: LOCA-80 defaults — expected the decoy to resolve doop and paca to refuse, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  fi
fi

echo "== agents registry (LOCA-64) =="
# The pluggable-agents mechanism (docs/PLAN-plugin-agents.md §2/§4/§5):
# agents/<id>/ adapters behind one interface, the ~/.config/agenty/agents.json
# registry config and its resolution algorithm. The binary-facing CLI lands
# in LOCA-68, so this section pins the three LOCA-64 surfaces that exist
# today: the shipped template's shape, the shipped adapters tree, and the
# registry's Go unit tests (meta.json schema validation, shipped+plugin
# merge, resolution: selected/fallback/refusal/unknown ids — hermetic, via
# t.TempDir fixtures and stub PATHs). The seeding contract (seed only when
# missing, never overwritten) is pinned by the installer checks above.
if jq -e '."$schema-note" != null
          and (.candidates | type == "array")
          and (.selected | type == "string")' "$ROOT/config/agents.json" >/dev/null 2>&1; then
  ok "agents: template carries the PLAN §4 shape (note, candidates, selected)"
else
  bad "agents: config/agents.json missing or not the PLAN §4 shape"
fi
# LOCA-72: the endpoint registry template (docs/PLAN-llm-api.md §2) ships
# EXACTLY ONE endpoint — local-vllm at http://localhost:8000, flavor vllm,
# selected — so a machine that never touches the feature behaves
# byte-identically to today (§6). The empty api_key_env / model also pin the
# key contract: the file names no credential and no key value (the secrets-
# hygiene check above guards the tracked tree; this pins the shape).
# LOCA-106 (docs/PLAN-cloud-llm-toggle.md §3/§6): the template also STATES
# its instance source explicitly — "instance": "endpoint" — so a fresh
# install says its default instead of implying one. The key is optional at
# load time (a missing key means endpoint, byte-identical to today); this
# check pins the shipped file carries it.
if jq -e '
    (."$schema-note" | type == "string" and length > 0)
    and (.instance == "endpoint")
    and (.candidates == ["local-vllm"])
    and (.selected == "local-vllm")
    and (.endpoints | type == "object" and length == 1)
    and (.endpoints["local-vllm"] | type == "object")
    and (.endpoints["local-vllm"].name | type == "string" and length > 0)
    and (.endpoints["local-vllm"].flavor == "vllm")
    and (.endpoints["local-vllm"].base_url == "http://localhost:8000")
    and (.endpoints["local-vllm"].api_key_env == "")
    and (.endpoints["local-vllm"].model == "")' "$ROOT/config/endpoints.json" >/dev/null 2>&1; then
  ok "endpoints: template carries the PLAN §2 shape (single local-vllm seed)"
else
  bad "endpoints: config/endpoints.json missing or not the PLAN §2 shape"
fi
[[ -d "$ROOT/agents" ]] \
  && ok "agents: shipped agents/ tree present" || bad "agents: repo agents/ tree missing"
# LOCA-66: the tree ships THREE adapters — claude-code plus the two ids the
# registry config already named. Presence is pinned here; their researched
# facts by the TestAgentsShipped* unit tests (same block), and the launch
# path's consumption of them by tests/go-agent-defaults.sh case 3.
for aid in claude-code opencode pi; do
  if [[ -f "$ROOT/agents/$aid/meta.json" ]]; then
    ok "agents: shipped adapter $aid present"
  else
    bad "agents: shipped adapter $aid missing (LOCA-66)"
  fi
done
# LOCA-70: the worked example users copy and fill in — ships inert (the
# loader never reads a `_`-prefixed directory), and its meta.json is pinned
# schema-valid by TestAgentsTemplateMetaValid in the unit block below.
if [[ -f "$ROOT/agents/_template/meta.json" ]]; then
  ok "agents: the worked example agents/_template/ ships (LOCA-70)"
else
  bad "agents: agents/_template/ missing (LOCA-70)"
fi
if [[ -z "$SMOKE_GO" ]]; then
  skip "agents: registry unit tests" "no Go toolchain reachable"
else
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test -count=1 -run 'TestAgents' ./cmd/agenty ) >"$TMPHOME/agents-registry.log" 2>&1; then
    ok "agents: registry schema + resolution unit tests green"
  else
    bad "agents: registry unit tests failed — $(tail -5 "$TMPHOME/agents-registry.log" | tr '\n' ';')"
  fi
fi

# LOCA-72: endpoint registry unit tests (docs/PLAN-llm-api.md §2) — schema
# validation (unknown keys, missing fields, credential-shaped values where a
# key env NAME belongs; every error names the offending file) and the
# resolution order (env override → selected-if-reachable → first-reachable
# candidate → refusal naming every candidate and why; unknown selected id is
# a hard error). The Go test names all start TestAgentsEndpoints so the
# agents block's -run 'TestAgents' filter picks them up too; this block runs
# them explicitly so the endpoints contract is visible in the gate output.
if [[ -z "$SMOKE_GO" ]]; then
  skip "endpoints registry unit tests" "no Go toolchain reachable"
elif [[ ! -f "$ROOT/go/cmd/agenty/endpoints_test.go" ]]; then
  bad "endpoints: endpoints_test.go missing (LOCA-72 — red until the registry lands)"
elif ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
       "$SMOKE_GO" test -count=1 -run 'TestAgentsEndpoints' ./cmd/agenty ) >"$TMPHOME/endpoints-registry.log" 2>&1; then
  ok "endpoints: registry schema + resolution unit tests green (LOCA-72)"
else
  bad "endpoints: registry unit tests failed — $(tail -5 "$TMPHOME/endpoints-registry.log" | tr '\n' ';')"
fi

# LOCA-67 AC#2: no id-keyed conditionals in the watcher paths — every
# operation branches on the adapter's CAPABILITIES, never on the agent id
# (PLAN §2: "Watcher and wrapper code branches on capabilities, never on
# agent id"). The bash oracle has no agent-adapter concept at all (tool
# adapters only — a different registry), so the guard scans the Go files that
# run the rotation passes and the spawn/observe operations. The patterns pin
# the realistic regression shapes: a resolver result compared by id, or an
# agent-id literal compared or switch-cased in a watcher path. (A type-aware
# audit of every `.ID` comparison stays code review's job — paca item/sprint
# ids legitimately flow through board.go/decide.go; this guard pins the
# agent-id forms.) It is a pure grep: fast enough for the pre-commit hook.
idkey_hits=""
for wf in decide.go watchers.go probe.go actions.go state.go detect.go board.go; do
  h=$(grep -nE 'currentAgent\(\)\.ID[[:space:]]*[!=]=|switch[[:space:]]+[A-Za-z_][A-Za-z0-9_]*\.ID|(==|!=)[[:space:]]*"(claude-code|opencode|pi)"|"(claude-code|opencode|pi)"[[:space:]]*(==|!=)|case[[:space:]]+"(claude-code|opencode|pi)"' \
        "$ROOT/go/cmd/agenty/$wf" 2>/dev/null || true)
  [[ -n "$h" ]] && idkey_hits+="  $wf: $(printf '%s' "$h" | head -n 2 | tr '\n' ';')"$'\n'
done
if [[ -z "$idkey_hits" ]]; then
  ok "agents: no id-keyed conditionals in watcher paths (LOCA-67)"
else
  bad "agents: id-keyed conditional(s) in watcher paths (PLAN §2 — branch on capabilities, never on id):${idkey_hits}"
fi

echo "== agents CLI (LOCA-68) =="
# The operator-facing surface of the agent registry (docs/PLAN-plugin-agents.md
# §7): `agenty agents list|select|current|check [--probe]` plus the wrapper's
# startup banner. Go-only subcommand (the LOCA-30 panel / LOCA-40 tools
# precedent — the bash oracle and the parity harnesses never invoke it). Every
# check runs the REAL fixture binary under env -i with a throwaway HOME, a
# stub agent PATH (claude + opencode answer --version; pi is absent — the
# missing case; failprobe exists but never answers — the probe-failure case),
# a plugin adapter under the config dir, and a stub tmux (has-session says
# "not alive", everything else succeeds) so the banner check reaches the
# start report without a real tmux server, a live agent or a live engine.
# Reuses the tools section's binary + GOCACHE — fast on the pre-commit path.
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "agents CLI" "no Go toolchain reachable"
else
  AGHOME="$TMPHOME5/agents-cli"
  AGCONF="$AGHOME/.config/agenty"
  mkdir -p "$AGHOME/bin" "$AGHOME/proj" "$AGHOME/proj2"
  # Stub agent binaries: --version answers a version line (the --probe path);
  # anything else exits 0. failprobe answers nothing and exits non-zero —
  # the honest probe-failure case (a binary on PATH that will not report).
  for stub in "claude:claude 2.1.4" "opencode:opencode 0.9.2"; do
    n="${stub%%:*}"; v="${stub#*:}"
    printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "%s"; fi\nexit 0\n' "$v" > "$AGHOME/bin/$n"
    chmod +x "$AGHOME/bin/$n"
  done
  printf '#!/bin/sh\nexit 1\n' > "$AGHOME/bin/failprobe"
  chmod +x "$AGHOME/bin/failprobe"
  # Stub tmux: has-session reports "not alive" (the spawn path proceeds),
  # every other call succeeds.
  printf '#!/bin/sh\ncase "$1" in has-session) exit 1;; *) exit 0;; esac\n' > "$AGHOME/bin/tmux"
  chmod +x "$AGHOME/bin/tmux"
  # Plugin adapters under the config dir: stub-plugin adds a new id (binary
  # never on PATH → missing) proving the source column; probe-fail proves
  # the probe-failure report.
  mkdir -p "$AGCONF/agents/stub-plugin" "$AGCONF/agents/probe-fail"
  printf '{"id":"stub-plugin","display-name":"Stub Plugin","binary":"stub-plugin"}\n' > "$AGCONF/agents/stub-plugin/meta.json"
  printf '{"id":"probe-fail","display-name":"Probe Fail","binary":"failprobe"}\n' > "$AGCONF/agents/probe-fail/meta.json"
  seed_agents_cfg() { # $1 = selected id
    printf '{"$schema-note":"selected pins an agent; candidates = priority order; first available wins","candidates":["claude-code","opencode","pi"],"selected":"%s"}\n' "$1" > "$AGCONF/agents.json"
  }
  # agRun's env is inert once `agents` dispatches in main() — but pre-
  # implementation (the red state) it keeps the fall-through into wrapperMain
  # from reaching a live engine: MCP off + an unreachable URL that fails fast.
  agRun() { env -i HOME="$AGHOME" PATH="$AGHOME/bin:/usr/bin:/bin" AGENTY_AGENTS_DIR="$ROOT/agents" \
              AGENTY_MCP=off AGENTY_VLLM_URL="http://127.0.0.1:1" "$TOOLS_BIN" agents "$@"; }
  # The spawn-path runs: MCP off (no mcp-keep.json in the sandbox), a model
  # pinned so the unreachable stub engine only warns, and an unreachable URL
  # that fails fast (connection refused — never the live machine's engine).
  agSpawn() { # $1 = project dir, rest = wrapper args
    local d="$1"; shift
    ( cd "$d" && env -i HOME="$AGHOME" PATH="$AGHOME/bin:/usr/bin:/bin" \
        AGENTY_AGENTS_DIR="$ROOT/agents" AGENTY_MCP=off AGENTY_MODEL=fixture-model \
        AGENTY_VLLM_URL="http://127.0.0.1:1" "$TOOLS_BIN" "$@" 2>&1 )
  }
  seed_agents_cfg claude-code

  # 1) list: id, display name, availability, the selected mark, the source.
  out="$(agRun list 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"claude-code"* && "$out" == *"Claude Code"* \
                        && "$out" == *"selected"* && "$out" == *"opencode"* \
                        && "$out" == *"pi"* && "$out" == *"missing"* \
                        && "$out" == *"shipped"* && "$out" == *"stub-plugin"* \
                        && "$out" == *"plugin"* ]]; then
    ok "agents CLI: list shows id, name, availability, selected mark and source"
  else
    bad "agents CLI: list — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 2) select: pins the agent, keeps the candidates, writes agents.json.
  out="$(agRun select opencode 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"selected = opencode"* ]] \
     && jq -e '.selected == "opencode" and (.candidates | index("claude-code") != null)' \
        "$AGCONF/agents.json" >/dev/null 2>&1; then
    ok "agents CLI: select pins the agent, keeps candidates, writes agents.json"
  else
    bad "agents CLI: select — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 3) select refuses an unknown id — and leaves the file untouched.
  out="$(agRun select zzz 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unknown agent id"* ]] \
     && jq -e '.selected == "opencode"' "$AGCONF/agents.json" >/dev/null 2>&1; then
    ok "agents CLI: select refuses an unknown id, file untouched"
  else
    bad "agents CLI: select unknown — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 4) select refuses an unavailable agent (on the registry, binary not on PATH).
  out="$(agRun select pi 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"not available"* ]] \
     && jq -e '.selected == "opencode"' "$AGCONF/agents.json" >/dev/null 2>&1; then
    ok "agents CLI: select refuses an unavailable agent, file untouched"
  else
    bad "agents CLI: select unavailable — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 5) current: the resolved agent and the resolution reason (the resolver's
  # own wording — the CLI shares the watcher's resolve call, never a copy).
  out="$(agRun current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"opencode (OpenCode)"* && "$out" == *"selected agent"* ]]; then
    ok "agents CLI: current reports the resolved agent and the reason"
  else
    bad "agents CLI: current — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 6) current refusal: nothing available — the reason names every candidate.
  printf '{"candidates":["pi"],"selected":"pi"}\n' > "$AGCONF/agents.json"
  out="$(agRun current 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"no agent available"* && "$out" == *"pi"* \
                        && "$out" == *"not found on PATH"* ]]; then
    ok "agents CLI: current refusal names every candidate, exits non-zero"
  else
    bad "agents CLI: current refusal — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 7) current config error: an unknown selected id is fatal, naming the id.
  printf '{"candidates":["claude-code"],"selected":"zzz"}\n' > "$AGCONF/agents.json"
  out="$(agRun current 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unknown agent id"* && "$out" == *"zzz"* ]]; then
    ok "agents CLI: current reports an unknown selected id as a config error"
  else
    bad "agents CLI: current config error — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 8) check: per-agent availability; a missing CANDIDATE is noted as skipped
  # in the fallback chain (a missing non-candidate is not — it never was).
  seed_agents_cfg claude-code
  out="$(agRun check 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"claude-code · ok"* && "$out" == *"opencode · ok"* \
                        && "$out" == *"pi · missing"* \
                        && "$out" == *'pi · missing · binary "pi" not found on PATH (skipped in the fallback chain)'* ]] \
     && ! grep -q 'stub-plugin.*fallback' <<<"$out"; then
    ok "agents CLI: check reports per-agent availability with the fallback note"
  else
    bad "agents CLI: check — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 9) check --probe: the version probe for found binaries, an honest
  # "not probed" for missing ones, and a reported failure for a binary that
  # is on PATH but never answers --version.
  out="$(agRun check --probe 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"claude-code · ok · claude 2.1.4"* \
                        && "$out" == *"opencode · ok · opencode 0.9.2"* \
                        && "$out" == *"pi · not probed — missing"* \
                        && "$out" == *"probe-fail · probe failed"* ]]; then
    ok "agents CLI: check --probe reports versions, not-probed and probe failures honestly"
  else
    bad "agents CLI: check --probe — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 10) startup banner: a seeded config drives the resolution, so the start
  # report names the active agent (id + display name).
  seed_agents_cfg claude-code
  out="$(agSpawn "$AGHOME/proj" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"agent: claude-code (Claude Code)"* \
                        && "$out" == *"Started tmux session"* ]]; then
    ok "agents CLI: startup banner names the active agent at session start"
  else
    bad "agents CLI: startup banner — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 11) no banner without a seeded agents.json: an unseeded machine (the
  # parity harnesses' world) keeps today's byte-identical output.
  rm -f "$AGCONF/agents.json"
  out="$(agSpawn "$AGHOME/proj2" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"Started tmux session"* ]] && ! grep -q '^agent: ' <<<"$out"; then
    ok "agents CLI: no startup banner without a seeded agents.json"
  else
    bad "agents CLI: unseeded banner — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 12) wrapper refusal honesty: with nothing available the wrapper dies
  # naming the reason — the spawn gate's refusal, never silence.
  printf '{"candidates":["pi"],"selected":"pi"}\n' > "$AGCONF/agents.json"
  out="$(agSpawn "$AGHOME/proj2" --new)"; rc=$?
  if (( rc != 0 )) && [[ "$out" == *"no agent available"* && "$out" == *"pi"* \
                        && "$out" == *"not found on PATH"* ]]; then
    ok "agents CLI: wrapper refusal names every candidate and exits non-zero"
  else
    bad "agents CLI: wrapper refusal — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 13) usage: bare `agents` and an unknown verb both print usage, exit 1.
  seed_agents_cfg claude-code
  out="$(agRun 2>&1)"; rc1=$?
  out2="$(agRun bogus 2>&1)"; rc2=$?
  if (( rc1 == 1 && rc2 == 1 )) && [[ "$out" == *"usage:"* && "$out2" == *"usage:"* ]]; then
    ok "agents CLI: usage on a missing or unknown verb"
  else
    bad "agents CLI: usage — got rc=$rc1/$rc2: $(printf '%s%s' "$out" "$out2" | tr '\n' ';')"
  fi

  # 14) LOCA-70 AC1: the SHIPPED worked example, copied into the test HOME's
  # plugin tree and filled in (id + an available stub binary), loads,
  # validates and shows in the catalog as a plugin row — and the example's
  # own directory stays inert in the shipped tree the CLI reads
  # (AGENTY_AGENTS_DIR=$ROOT/agents holds agents/_template/, which must not
  # appear: the loader skips `_`-prefixed directories before reading them).
  printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "tplagent 0.0.0"; fi\nexit 0\n' > "$AGHOME/bin/tplagent"
  chmod +x "$AGHOME/bin/tplagent"
  mkdir -p "$AGCONF/agents/template-fixture"
  # bracket syntax for the hyphenated key: jq reads `.display-name=` as
  # subtraction (.display minus the name/0 function), not a key assignment
  jq --arg id template-fixture --arg bin tplagent --arg name "Template Fixture" \
     '.id=$id | .binary=$bin | .["display-name"]=$name' \
     "$ROOT/agents/_template/meta.json" > "$AGCONF/agents/template-fixture/meta.json"
  out="$(agRun list 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qE 'template-fixture +Template Fixture +tplagent +ok +plugin' <<<"$out" \
     && ! grep -q '_template' <<<"$out"; then
    ok "agents CLI: the _template example fills in as a plugin and shows in list (LOCA-70)"
  else
    bad "agents CLI: template fixture — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 15) LOCA-70 AC2: a bad meta.json in the plugin tree is a hard error that
  # NAMES THE OFFENDING FILE — the list refuses instead of half-loading
  # (runs last: it poisons the plugin tree for every later call in the sandbox).
  mkdir -p "$AGCONF/agents/broken-plugin"
  printf '{"id":"broken-plugin"}\n' > "$AGCONF/agents/broken-plugin/meta.json"
  out="$(agRun list 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"broken-plugin/meta.json"* && "$out" == *"missing required key"* ]]; then
    ok "agents CLI: a bad plugin meta.json errors naming the offending file (LOCA-70)"
  else
    bad "agents CLI: bad plugin meta — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
fi

echo "== endpoints CLI (LOCA-75) =="
# The operator-facing surface of the endpoint registry (docs/PLAN-llm-api.md
# §4): `agenty endpoints list|add|select|current|check [--probe]` plus the
# wrapper's startup endpoint banner. Go-only subcommand (the LOCA-68 agents
# CLI precedent — the bash oracle and the parity harnesses never invoke it).
# Hermetic like the agents section: throwaway HOME under env -i, a python3
# stub engine serving /v1/models (TWO models on purpose) and /metrics on an
# ephemeral port, a stub agent and a stub tmux (has-session says "not alive",
# everything else succeeds) so the banner check reaches the start report —
# no live engine, no real tmux server, no credential-shaped files. Reuses the
# tools section's binary + GOCACHE; runs on the pre-commit path (NOT behind
# the watcher-suite skip flag, like the agents section).
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "endpoints CLI" "no Go toolchain reachable"
elif ! command -v python3 >/dev/null 2>&1; then
  skip "endpoints CLI" "python3 missing — stub engine not run"
else
  EPHOME="$TMPHOME5/endpoints-cli"
  EPCFG="$EPHOME/.config/agenty"
  mkdir -p "$EPHOME/bin" "$EPHOME/proj" "$EPHOME/proj2" "$EPHOME/proj3" \
           "$EPHOME/www/v1" "$EPCFG"
  # Stub agent (--version answers) + stub tmux — the agents section's shapes.
  printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "claude 2.1.4"; fi\nexit 0\n' \
    > "$EPHOME/bin/claude"
  chmod +x "$EPHOME/bin/claude"
  printf '#!/bin/sh\ncase "$1" in has-session) exit 1;; *) exit 0;; esac\n' \
    > "$EPHOME/bin/tmux"
  chmod +x "$EPHOME/bin/tmux"
  # Stub engine: serves $EPHOME/www per request (same shape as the parity
  # harness's stub), ephemeral port in $EPHOME/port.
  cat > "$EPHOME/ep-stub.py" <<'PYEOF'
import http.server, socketserver, os, sys
root, portfile = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        p = os.path.normpath(os.path.join(root, self.path.lstrip("/")))
        if not p.startswith(root) or not os.path.isfile(p):
            self.send_error(404); return
        body = open(p, "rb").read()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
srv = S(("127.0.0.1", 0), H)
open(portfile, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PYEOF
  printf '{"data":[{"id":"small-model","max_model_len":131072},{"id":"qwen-stub-7b","max_model_len":32768}]}\n' \
    > "$EPHOME/www/v1/models"
  printf 'vllm_kv_cache_usage 0.5\n' > "$EPHOME/www/metrics"
  python3 "$EPHOME/ep-stub.py" "$EPHOME/www" "$EPHOME/port" &
  EP_SERVER_PID=$!
  i=0
  while (( i < 50 )) && [[ ! -s "$EPHOME/port" ]]; do sleep 0.1; i=$((i+1)); done
  if [[ ! -s "$EPHOME/port" ]]; then
    bad "endpoints CLI: stub engine server did not start"
    kill "$EP_SERVER_PID" 2>/dev/null
  else
  EP_URL="http://127.0.0.1:$(cat "$EPHOME/port")"
  EP_DEAD_URL="http://127.0.0.1:1"   # instantly refused — deterministic
  # The fixture's key env NAME (the file stores the name, never a value);
  # the value is deliberately NOT credential-shaped (hygiene rule).
  EP_KEY_ENV="AGENTY_EP_TEST_KEY"
  EP_KEY_VALUE="stub-key-42"
  # epRun: the CLI under env -i — the key env is exported so key-gated
  # fixture endpoints are usable; NO AGENTY_VLLM_URL (the registry must
  # resolve, not the override). epRunNoKey: the same run without the key.
  epRun() { env -i HOME="$EPHOME" PATH="$EPHOME/bin:/usr/bin:/bin" \
              AGENTY_MCP=off "$EP_KEY_ENV=$EP_KEY_VALUE" \
              "$TOOLS_BIN" endpoints "$@"; }
  epRunNoKey() { env -i HOME="$EPHOME" PATH="$EPHOME/bin:/usr/bin:/bin" \
                   AGENTY_MCP=off "$TOOLS_BIN" endpoints "$@"; }
  # epSpawn: the wrapper's spawn path (stub tmux, MCP off). The model is a
  # stub-served id: the registry points at the stub, whose list must contain
  # the pin — a model the resolved engine does not serve is a hard refusal
  # (the LOCA-73 validation), which would mask the banner under test. The
  # fixture key env is exported too: the seeded registry's selected endpoint
  # is key-gated, and without the key the resolution would fall through to
  # the next candidate — a different endpoint than the banner under test.
  epSpawn() { # $1 = project dir, rest = env assignments, then wrapper args
    local d="$1"; shift
    local envs=()
    while [[ $# -gt 0 && "$1" == *=* ]]; do envs+=("$1"); shift; done
    ( cd "$d" && env -i HOME="$EPHOME" PATH="$EPHOME/bin:/usr/bin:/bin" \
        AGENTY_AGENTS_DIR="$ROOT/agents" AGENTY_MCP=off AGENTY_MODEL=qwen-stub-7b \
        "$EP_KEY_ENV=$EP_KEY_VALUE" \
        "${envs[@]}" "$TOOLS_BIN" "$@" 2>&1 )
  }
  # The fixture registry: stub-gw (openai, live, key-gated, selected),
  # stub-vllm (vllm, live), anthropic-x (anthropic — reachability is a dial,
  # which reaches the stub server: hermetic, never the network).
  seed_ep_registry() {
    cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-75 endpoints CLI check",
  "candidates": ["stub-gw", "stub-vllm", "anthropic-x"],
  "selected": "stub-gw",
  "endpoints": {
    "stub-gw": {
      "name": "Spark Gateway",
      "flavor": "openai",
      "base_url": "$EP_URL",
      "api_key_env": "$EP_KEY_ENV",
      "model": ""
    },
    "stub-vllm": {
      "name": "Local vLLM",
      "flavor": "vllm",
      "base_url": "$EP_URL",
      "api_key_env": "",
      "model": "qwen-stub-7b"
    },
    "anthropic-x": {
      "name": "Anthropic Native",
      "flavor": "anthropic",
      "base_url": "$EP_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  }
  seed_agents_cfg_ep() {
    printf '{"$schema-note":"fixture","candidates":["claude-code"],"selected":"claude-code"}\n' \
      > "$EPCFG/agents.json"
  }

  # 1) usage: bare `endpoints` and an unknown verb both print usage, exit 1.
  out="$(epRun 2>&1)"; rc1=$?
  out2="$(epRun bogus 2>&1)"; rc2=$?
  if (( rc1 == 1 && rc2 == 1 )) && [[ "$out" == *"usage:"* && "$out2" == *"usage:"* ]]; then
    ok "endpoints CLI: usage on a missing or unknown verb"
  else
    bad "endpoints CLI: usage — got rc=$rc1/$rc2: $(printf '%s%s' "$out" "$out2" | tr '\n' ';')"
  fi

  # 2) list: the catalog — id, name, flavor, base URL, reachability, the
  # selected mark, the model pin. The anthropic row is *unprobed* (its
  # flavor declares no HTTP probe — never faked); the openai row is the live
  # probe's answer, selected-marked.
  seed_ep_registry
  out="$(epRun list 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"ID"* && "$out" == *"FLAVOR"* && "$out" == *"BASE URL"* \
                        && "$out" == *"STATE"* && "$out" == *"MODEL"* ]] \
     && [[ "$out" == *"stub-gw"* && "$out" == *"Spark Gateway"* && "$out" == *"openai"* ]] \
     && grep -qE 'stub-gw .*ok · selected' <<<"$out" \
     && grep -qE 'stub-vllm .*ok' <<<"$out" \
     && grep -qE 'anthropic-x .*unprobed' <<<"$out" \
     && grep -qE 'stub-vllm .*qwen-stub-7b' <<<"$out" \
     && grep -qE 'stub-gw .*default' <<<"$out"; then
    ok "endpoints CLI: list shows the catalog with reachability, selected mark and model pin"
  else
    bad "endpoints CLI: list — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 3) add: validated live against the flavor's probe BEFORE anything is
  # written; the key is stored as the env var NAME only (the value must not
  # appear in the file); the id joins candidates, the selection is untouched.
  # The jq program spans raw newlines on purpose: a literal backslash followed
  # by a newline INSIDE the quoted program is a jq syntax error (rc=3) — the
  # shell continuation must stay outside the quotes (LOCA-75).
  out="$(epRun add extra-gw --url "$EP_URL" --flavor openai \
           --key-env "$EP_KEY_ENV" --model qwen-stub-7b --name "Extra Gateway" 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"validated against /v1/models"* && "$out" == *"(2 models served)"* \
                        && "$out" == *"added to"* ]] \
     && jq -e '.endpoints["extra-gw"].api_key_env == "'"$EP_KEY_ENV"'"
          and .endpoints["extra-gw"].model == "qwen-stub-7b"
          and .endpoints["extra-gw"].name == "Extra Gateway"
          and (.candidates | index("extra-gw") != null)
          and .selected == "stub-gw"' "$EPCFG/endpoints.json" >/dev/null 2>&1 \
     && ! grep -q "$EP_KEY_VALUE" "$EPCFG/endpoints.json"; then
    ok "endpoints CLI: add validates live, writes the key as an env reference only, keeps the selection"
  else
    bad "endpoints CLI: add — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 4) add refusals — unknown flavor, duplicate id, unreachable URL, bad
  # key-env name: each exits 1 and leaves the file EXACTLY as it was.
  before="$(cat "$EPCFG/endpoints.json")"
  out="$(epRun add extra-gw --url "$EP_URL" --flavor openai 2>&1)"; rc=$?
  out2="$(epRun add badfl --url "$EP_URL" --flavor gemini 2>&1)"; rc2=$?
  out3="$(epRun add dead-gw --url "$EP_DEAD_URL" --flavor openai 2>&1)"; rc3=$?
  out4="$(epRun add badkey --url "$EP_URL" --flavor openai --key-env "sk-$(printf 'x%.0s' {1..24})" 2>&1)"; rc4=$?
  after="$(cat "$EPCFG/endpoints.json")"
  if (( rc == 1 && rc2 == 1 && rc3 == 1 && rc4 == 1 )) \
     && [[ "$out" == *"already exists"* && "$out2" == *"unknown flavor"* \
        && "$out3" == *"unreachable"* && "$out4" == *"env var"* ]] \
     && [[ "$before" == "$after" ]]; then
    ok "endpoints CLI: add refuses duplicate, unknown flavor, unreachable URL and bad key-env — file untouched"
  else
    bad "endpoints CLI: add refusals — got rc=$rc/$rc2/$rc3/$rc4: $(printf '%s;%s;%s;%s' "$out" "$out2" "$out3" "$out4" | tr '\n' ';')"
  fi

  # 5) select: pins through the one write path (candidates and every other
  # key preserved), refuses an unknown id, refuses an unreachable id and a
  # missing file (naming the path) — each refusal leaves the file untouched.
  out="$(epRun select extra-gw 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"selected = extra-gw"* && "$out" == *"written to"* ]] \
     && jq -e '.selected == "extra-gw" and (.candidates | index("stub-gw") != null)' \
        "$EPCFG/endpoints.json" >/dev/null 2>&1; then
    ok "endpoints CLI: select pins the endpoint, keeps candidates, writes endpoints.json"
  else
    bad "endpoints CLI: select — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  before="$(cat "$EPCFG/endpoints.json")"
  out="$(epRun select zzz 2>&1)"; rc=$?
  out2="$(epRun select dead-gw 2>&1)"; rc2=$?   # dead-gw never made it in (add refused it)
  after="$(cat "$EPCFG/endpoints.json")"
  if (( rc == 1 && rc2 == 1 )) && [[ "$out" == *"unknown endpoint id"* && "$out2" == *"unknown endpoint id"* ]] \
     && [[ "$before" == "$after" ]]; then
    ok "endpoints CLI: select refuses an unknown id, file untouched"
  else
    bad "endpoints CLI: select unknown — got rc=$rc/$rc2: $(printf '%s;%s' "$out" "$out2" | tr '\n' ';')"
  fi
  # An unreachable id IS in the registry: hand-write it (add would refuse
  # it live), then select must refuse it by reachability, file untouched.
  cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — unreachable select",
  "candidates": ["stub-gw", "dead-gw"],
  "selected": "stub-gw",
  "endpoints": {
    "stub-gw": {
      "name": "Spark Gateway",
      "flavor": "openai",
      "base_url": "$EP_URL",
      "api_key_env": "$EP_KEY_ENV",
      "model": ""
    },
    "dead-gw": {
      "name": "Dead Gateway",
      "flavor": "openai",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  before="$(cat "$EPCFG/endpoints.json")"
  out="$(epRun select dead-gw 2>&1)"; rc=$?
  after="$(cat "$EPCFG/endpoints.json")"
  if (( rc == 1 )) && [[ "$out" == *"dead-gw"* && ( "$out" == *"unreachable"* || "$out" == *"not usable"* )]] \
     && [[ "$before" == "$after" ]]; then
    ok "endpoints CLI: select refuses an unreachable id, file untouched"
  else
    bad "endpoints CLI: select unreachable — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # A missing endpoints.json is a refusal naming the path — never a silent
  # create from the CLI (the agents CLI's LOCA-68 rule, copied).
  rm -f "$EPCFG/endpoints.json"
  out="$(epRun select stub-gw 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"endpoints.json"* && "$out" == *"no endpoints.json"* ]]; then
    ok "endpoints CLI: select on a missing registry refuses, naming the path"
  else
    bad "endpoints CLI: select missing file — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 6) current: the resolved endpoint and the resolver's OWN reason (the CLI
  # shares the watcher's and the panel's resolve call — it can never
  # disagree with them), plus the key and model facts.
  seed_ep_registry
  out="$(epRun current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"stub-gw (Spark Gateway)"* && "$out" == *"selected endpoint"* \
                        && "$out" == *"key from $EP_KEY_ENV"* && "$out" == *"model: engine default"* ]]; then
    ok "endpoints CLI: current reports the resolved endpoint, the reason, key and model"
  else
    bad "endpoints CLI: current — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # A refusal is a report, not a crash: every candidate named with its why,
  # exit 1 (the resolver's wording, shared with every surface).
  cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — refusal",
  "candidates": ["dead-a", "dead-b"],
  "selected": "dead-a",
  "endpoints": {
    "dead-a": {
      "name": "Dead A",
      "flavor": "openai",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    },
    "dead-b": {
      "name": "Dead B",
      "flavor": "vllm",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  out="$(epRun current 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"no endpoint reachable"* && "$out" == *"dead-a"* && "$out" == *"dead-b"* ]]; then
    ok "endpoints CLI: current refusal names every candidate, exits non-zero"
  else
    bad "endpoints CLI: current refusal — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # The fallback reason tells the whole story (the pin fell through, then the
  # first reachable candidate won), and the override is reported as such.
  seed_ep_registry
  cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — fallback",
  "candidates": ["dead-a", "stub-gw"],
  "selected": "dead-a",
  "endpoints": {
    "dead-a": {
      "name": "Dead A",
      "flavor": "openai",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    },
    "stub-gw": {
      "name": "Spark Gateway",
      "flavor": "openai",
      "base_url": "$EP_URL",
      "api_key_env": "$EP_KEY_ENV",
      "model": ""
    }
  }
}
EOF
  out="$(epRun current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"stub-gw"* && "$out" == *"unusable"* && "$out" == *"first reachable candidate"* ]]; then
    ok "endpoints CLI: current reports the fallback reason (pin fell through)"
  else
    bad "endpoints CLI: current fallback — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(env -i HOME="$EPHOME" PATH="$EPHOME/bin:/usr/bin:/bin" AGENTY_MCP=off \
          AGENTY_VLLM_URL="$EP_URL" "$TOOLS_BIN" endpoints current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"env override wins"* ]]; then
    ok "endpoints CLI: current reports the override reason"
  else
    bad "endpoints CLI: current override — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 7) check: per-candidate reachability, honest per flavor — the openai and
  # vllm rows carry the probe's answer, the anthropic row is *unprobed*
  # (connect check only — no models endpoint, never faked), and a key-less
  # run shows the key gate by name.
  seed_ep_registry
  cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — check",
  "candidates": ["stub-vllm", "stub-gw", "anthropic-x", "dead-gw"],
  "selected": "stub-gw",
  "endpoints": {
    "stub-vllm": {
      "name": "Local vLLM",
      "flavor": "vllm",
      "base_url": "$EP_URL",
      "api_key_env": "",
      "model": ""
    },
    "stub-gw": {
      "name": "Spark Gateway",
      "flavor": "openai",
      "base_url": "$EP_URL",
      "api_key_env": "$EP_KEY_ENV",
      "model": ""
    },
    "anthropic-x": {
      "name": "Anthropic Native",
      "flavor": "anthropic",
      "base_url": "$EP_URL",
      "api_key_env": "",
      "model": ""
    },
    "dead-gw": {
      "name": "Dead Gateway",
      "flavor": "openai",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  out="$(epRun check 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qE 'stub-vllm · ok · /v1/models answers$' <<<"$out" \
     && grep -qE 'stub-gw · ok · /v1/models answers$' <<<"$out" \
     && grep -qE 'anthropic-x · unprobed · .*no models endpoint' <<<"$out" \
     && grep -qE 'dead-gw · unreachable' <<<"$out"; then
    ok "endpoints CLI: check reports reachability per candidate, anthropic unprobed"
  else
    bad "endpoints CLI: check — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(epRun check --probe 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qE 'stub-vllm · ok · /v1/models answers \(2 models\) · /metrics ok' <<<"$out" \
     && grep -qE 'stub-gw · ok · /v1/models answers \(2 models\) · no metrics for flavor openai \(capacity gate falls back — logged\)' <<<"$out" \
     && grep -qE 'anthropic-x · unprobed' <<<"$out"; then
    ok "endpoints CLI: check --probe reports model counts and metrics facts per flavor"
  else
    bad "endpoints CLI: check --probe — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(epRunNoKey check 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qE "stub-gw · missing · key env var $EP_KEY_ENV is not set" <<<"$out"; then
    ok "endpoints CLI: check shows the key gate by name when the env var is unset"
  else
    bad "endpoints CLI: check key gate — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 8) startup banner: a seeded registry drives the resolution, so the start
  # report names the active endpoint (id + name + flavor) beside the agent
  # banner — the LOCA-68 config-driven rule, applied to endpoints.
  seed_ep_registry
  seed_agents_cfg_ep
  out="$(epSpawn "$EPHOME/proj" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"agent: claude-code (Claude Code)"* ]] \
     && [[ "$out" == *"endpoint: stub-gw (Spark Gateway, openai)"* ]] \
     && [[ "$out" == *"Started tmux session"* ]]; then
    ok "endpoints CLI: startup banner names the resolved endpoint at session start"
  else
    bad "endpoints CLI: startup banner — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 9) banner honesty: the endpoint banner prints ONLY when the seeded
  # registry drove the resolution. The dead-override run is the unseeded /
  # parity world (the override short-circuits BEFORE any file is read — the
  # registry can never answer, so the output stays today's byte-identical);
  # the seeded run proves a seeded registry under the override still prints
  # nothing (the override won, not the file). Both stay hermetic: the dead
  # override's unreachable engine only WARNS on a pinned model (the agents
  # section's shape) — never the live machine's engine.
  seed_agents_cfg_ep
  rm -f "$EPCFG/endpoints.json"
  out="$(epSpawn "$EPHOME/proj2" "AGENTY_VLLM_URL=$EP_DEAD_URL" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"Started tmux session"* ]] && ! grep -q '^endpoint: ' <<<"$out"; then
    ok "endpoints CLI: no endpoint banner on the override path (unseeded/parity world)"
  else
    bad "endpoints CLI: unseeded banner — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  seed_ep_registry
  out="$(epSpawn "$EPHOME/proj3" "AGENTY_VLLM_URL=$EP_URL" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"Started tmux session"* ]] && ! grep -q '^endpoint: ' <<<"$out"; then
    ok "endpoints CLI: no endpoint banner under the env override (registry not consulted)"
  else
    bad "endpoints CLI: override banner — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 10) wrapper refusal honesty: a seeded registry whose candidates are all
  # unreachable dies naming EVERY candidate and why — never silence (the
  # LOCA-73 spawn gate, now with more than one candidate on the record).
  cat > "$EPCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — wrapper refusal",
  "candidates": ["dead-a", "dead-b"],
  "selected": "dead-a",
  "endpoints": {
    "dead-a": {
      "name": "Dead A",
      "flavor": "openai",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    },
    "dead-b": {
      "name": "Dead B",
      "flavor": "vllm",
      "base_url": "$EP_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  out="$(epSpawn "$EPHOME/proj3" --new)"; rc=$?
  if (( rc != 0 )) && [[ "$out" == *"no endpoint reachable"* && "$out" == *"dead-a"* && "$out" == *"dead-b"* ]]; then
    ok "endpoints CLI: wrapper refusal names every candidate and exits non-zero"
  else
    bad "endpoints CLI: wrapper refusal — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 11) LOCA-77's documented journey, end to end: an endpoint ADDED THROUGH
  # THE CLI (validated live, written by the CLI's own add path — not
  # hand-written), SELECTED, then RESOLVED BY THE WRAPPER'S SPAWN PATH. The
  # guide (docs/LLM-ENDPOINTS.md) promises exactly this add→select→spawn
  # journey; this check proves the promise on the shipped code. (The
  # doc-matches-code guard is the Go unit test TestAgentsEndpointsDocFields
  # in the registry block above.)
  mkdir -p "$EPHOME/proj4"
  seed_ep_registry
  out="$(epRun add doc-gw --url "$EP_URL" --flavor openai --key-env "$EP_KEY_ENV" 2>&1)"; rc=$?
  out2="$(epRun select doc-gw 2>&1)"; rc2=$?
  out3="$(epSpawn "$EPHOME/proj4" --new)"; rc3=$?
  if (( rc == 0 && rc2 == 0 && rc3 == 0 )) \
     && [[ "$out" == *"added to"* ]] && [[ "$out2" == *"selected = doc-gw"* ]] \
     && [[ "$out3" == *"endpoint: doc-gw"* && "$out3" == *"Started tmux session"* ]]; then
    ok "endpoints CLI: an endpoint added via the CLI is resolved by the wrapper's spawn path (LOCA-77)"
  else
    bad "endpoints CLI: CLI-add wrapper journey — got rc=$rc/$rc2/$rc3: $(printf '%s;%s;%s' "$out" "$out2" "$out3" | tr '\n' ';')"
  fi

  kill "$EP_SERVER_PID" 2>/dev/null
  fi
fi

echo "== instance source: wrapper under harness (LOCA-107) =="
# docs/PLAN-cloud-llm-toggle.md §4 (wrapper paragraph): under instance: harness
# the wrapper stops injecting — the adapter's endpoint env-roles stay unset,
# the served-model fetch/validation/pin are skipped, the model-derived caps
# lose their clamp while the static cap defaults still apply, the startup
# banner names the instance beside the agent banner and --list-models
# refuses honestly. Under endpoint (and unseeded): unchanged, byte for byte
# — the parity harnesses' contract, pinned here on the faces the parity
# harnesses do not cover (a seeded endpoint registry's injection and clamp,
# and the override's rise above the mode). Hermetic like the endpoints
# section: throwaway HOME under env -i, a stub agent that dumps its OWN
# environment (the exec-time truth), a stub tmux (has-session "not alive",
# everything else succeeds) and a python3 stub engine for the endpoint-mode
# control. Reuses the tools section's binary; NOT behind the watcher-suite
# skip flag (the endpoints section's placement — fast, every commit).
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "instance source (wrapper)" "no Go toolchain reachable"
elif ! command -v python3 >/dev/null 2>&1; then
  skip "instance source (wrapper)" "python3 missing — stub engine not run"
else
  HWHOME="$TMPHOME5/harness-wrapper"
  HWCFG="$HWHOME/.config/agenty"
  mkdir -p "$HWHOME/bin" "$HWHOME/proj" "$HWHOME/proj2" "$HWHOME/proj3" \
           "$HWHOME/www/v1" "$HWCFG"
  # Stub agent: dumps its OWN environment — what the exec actually carried.
  printf '#!/bin/sh\nenv > "%s/agent-env.txt"\nexit 0\n' "$HWHOME" \
    > "$HWHOME/bin/claude"
  chmod +x "$HWHOME/bin/claude"
  # Stub tmux — the agents/endpoints section's shape.
  printf '#!/bin/sh\ncase "$1" in has-session) exit 1;; *) exit 0;; esac\n' \
    > "$HWHOME/bin/tmux"
  chmod +x "$HWHOME/bin/tmux"
  # Stub engine for the endpoint-mode control — the endpoints section's
  # shape: serves www per request (ONE model: the single-model stub never
  # reaches the interactive picker), ephemeral port in $HWHOME/port.
  cat > "$HWHOME/hw-stub.py" <<'PYEOF'
import http.server, socketserver, os, sys
root, portfile = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        p = os.path.normpath(os.path.join(root, self.path.lstrip("/")))
        if not p.startswith(root) or not os.path.isfile(p):
            self.send_error(404); return
        body = open(p, "rb").read()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
srv = S(("127.0.0.1", 0), H)
open(portfile, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PYEOF
  printf '{"data":[{"id":"qwen-stub-7b","max_model_len":32768}]}\n' \
    > "$HWHOME/www/v1/models"
  python3 "$HWHOME/hw-stub.py" "$HWHOME/www" "$HWHOME/port" &
  HW_SERVER_PID=$!
  i=0
  while (( i < 50 )) && [[ ! -s "$HWHOME/port" ]]; do sleep 0.1; i=$((i+1)); done
  if [[ ! -s "$HWHOME/port" ]]; then
    bad "instance source: stub engine server did not start"
    kill "$HW_SERVER_PID" 2>/dev/null
  else
  HW_URL="http://127.0.0.1:$(cat "$HWHOME/port")"
  HW_DEAD_URL="http://127.0.0.1:1"   # instantly refused — deterministic
  # hwSpawn: the wrapper under env -i — NO AGENTY_VLLM_URL by default (the
  # registry must answer, not the override; the mode is only consulted when
  # the registry is read). $1 = project dir, then env assignments, then
  # wrapper args (the endpoints section's epSpawn shape).
  hwSpawn() { # $1 = project dir, rest = env assignments, then wrapper args
    local d="$1"; shift
    local envs=()
    while [[ $# -gt 0 && "$1" == *=* ]]; do envs+=("$1"); shift; done
    ( cd "$d" && env -i HOME="$HWHOME" PATH="$HWHOME/bin:/usr/bin:/bin" \
        AGENTY_AGENTS_DIR="$ROOT/agents" AGENTY_MCP=off \
        "${envs[@]}" "$TOOLS_BIN" "$@" 2>&1 )
  }
  # The harness fixture: instance harness, and a catalog that WAITS — a dead
  # candidate on purpose: under harness nothing is probed, and a surface that
  # probed it would answer differently (or slowly).
  seed_hw_harness() {
    cat > "$HWCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-107 harness spawn",
  "instance": "harness",
  "candidates": ["idle-gw"],
  "selected": "",
  "endpoints": {
    "idle-gw": {
      "name": "Idle Gateway",
      "flavor": "openai",
      "base_url": "$HW_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  }
  # The endpoint-mode control fixture: instance endpoint (explicit), one
  # LIVE vllm candidate serving qwen-stub-7b (max_model_len 32768 — the
  # clamp arithmetic below pins it).
  seed_hw_endpoint() {
    cat > "$HWCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-107 endpoint control",
  "instance": "endpoint",
  "candidates": ["stub-vllm"],
  "selected": "stub-vllm",
  "endpoints": {
    "stub-vllm": {
      "name": "Local vLLM",
      "flavor": "vllm",
      "base_url": "$HW_URL",
      "api_key_env": "",
      "model": "qwen-stub-7b"
    }
  }
}
EOF
  }
  seed_agents_hw() {
    printf '{"$schema-note":"fixture","candidates":["claude-code"],"selected":"claude-code"}\n' \
      > "$HWCFG/agents.json"
  }

  # 1) the spawn under harness injects NOTHING of the endpoint: the dumped
  # agent environment carries no adapter base-URL/key/model var, the poison
  # unset-list vars are gone, and the framework's own hygiene still rides —
  # the timeouts, the static cap defaults — while the operator's own cap
  # export passes through UNCLAMPED (no max_model_len to clamp against).
  seed_hw_harness
  rm -f "$HWHOME/agent-env.txt"
  out="$(hwSpawn "$HWHOME/proj" CLAUDECODE=poison CLAUDE_CODE_SIMPLE=poison \
           CLAUDE_CODE_CHILD_SESSION=poison CLAUDE_CODE_ENTRYPOINT=poison \
           CLAUDE_CODE_MAX_CONTEXT_TOKENS=999999999 --in-session)"; rc=$?
  dump="$HWHOME/agent-env.txt"
  if (( rc == 0 )) && [[ -s "$dump" ]] \
     && ! grep -q '^ANTHROPIC_BASE_URL=' "$dump" \
     && ! grep -q '^ANTHROPIC_API_KEY=' "$dump" \
     && ! grep -q '^ANTHROPIC_MODEL=' "$dump" \
     && ! grep -q '^ANTHROPIC_DEFAULT_SONNET_MODEL=' "$dump" \
     && ! grep -q '^ANTHROPIC_DEFAULT_OPUS_MODEL=' "$dump" \
     && ! grep -q '^ANTHROPIC_DEFAULT_HAIKU_MODEL=' "$dump" \
     && ! grep -q '^CLAUDECODE=' "$dump" \
     && ! grep -q '^CLAUDE_CODE_SIMPLE=' "$dump" \
     && ! grep -q '^CLAUDE_CODE_CHILD_SESSION=' "$dump" \
     && ! grep -q '^CLAUDE_CODE_ENTRYPOINT=' "$dump" \
     && grep -q '^MCP_TIMEOUT=120000$' "$dump" \
     && grep -q '^API_TIMEOUT_MS=1200000$' "$dump" \
     && grep -q '^CLAUDE_CODE_AUTO_COMPACT_WINDOW=230000$' "$dump" \
     && grep -q '^CLAUDE_CODE_MAX_CONTEXT_TOKENS=999999999$' "$dump" \
     && grep -q '^CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS=2$' "$dump"; then
    ok "instance source: harness spawn injects no endpoint env; unset list, timeouts and static cap defaults still ride; the operator's cap export passes unclamped"
  else
    bad "instance source: harness spawn env — rc=$rc: $(printf '%s' "$out" | tr '\n' ';') dump: $( [[ -s "$dump" ]] && echo present || echo missing)"
  fi

  # 2) --list-models refuses honestly under harness — the subscription
  # serves the sessions; there is no endpoint to list (never an empty list,
  # never a probe of the waiting catalog).
  out="$(hwSpawn "$HWHOME/proj2" --list-models)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"subscription serves the sessions"* && "$out" == *"no endpoint to list"* ]] \
     && ! grep -q 'Models served' <<<"$out"; then
    ok "instance source: --list-models refuses under harness, naming the subscription"
  else
    bad "instance source: --list-models refusal — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 3) the startup banner names the instance beside the agent banner — the
  # registry drove the mode, so the line prints (LOCA-68's config-driven
  # rule, applied to the instance source); no endpoint line rides under
  # harness (nothing resolved).
  seed_hw_harness
  seed_agents_hw
  out="$(hwSpawn "$HWHOME/proj3" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"agent: claude-code (Claude Code)"* ]] \
     && [[ "$out" == *"instance: cloud instance — the agent's own subscription"* ]] \
     && [[ "$out" == *"Started tmux session"* ]] \
     && ! grep -q '^endpoint: ' <<<"$out"; then
    ok "instance source: startup banner names the instance beside the agent banner"
  else
    bad "instance source: instance banner — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 4) the instance line is config-driven ONLY: the unseeded machine and
  # the override never consulted the registry, so the banner keeps today's
  # bytes — and the override wins over the mode exactly as it wins over the
  # catalog (PLAN §5: the escape hatch stays above everything).
  rm -f "$HWCFG/endpoints.json"
  out="$(hwSpawn "$HWHOME/proj2" "AGENTY_VLLM_URL=$HW_DEAD_URL" "AGENTY_MODEL=fixture-model" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"Started tmux session"* ]] && ! grep -q '^instance: ' <<<"$out"; then
    ok "instance source: no instance line unseeded (the parity world)"
  else
    bad "instance source: unseeded banner — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  seed_hw_harness
  out="$(hwSpawn "$HWHOME/proj2" "AGENTY_VLLM_URL=$HW_DEAD_URL" "AGENTY_MODEL=fixture-model" --new)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"Started tmux session"* ]] && ! grep -q '^instance: ' <<<"$out"; then
    ok "instance source: the override wins over the mode — no instance line, no harness behavior"
  else
    bad "instance source: override banner — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 5) the endpoint-mode control: a seeded registry under instance: endpoint
  # injects exactly as today — the adapter's base URL, key fallback and
  # model vars land in the agent's env, and a cap export ABOVE max_model_len
  # is clamped (32768 - 32768/8 = 28672). The contrast with check 1 is the
  # proof the skip is mode-driven, not a blanket removal.
  seed_hw_endpoint
  rm -f "$HWHOME/agent-env.txt"
  out="$(hwSpawn "$HWHOME/proj2" CLAUDE_CODE_MAX_CONTEXT_TOKENS=999999999 --in-session)"; rc=$?
  dump="$HWHOME/agent-env.txt"
  if (( rc == 0 )) && [[ -s "$dump" ]] \
     && grep -q "^ANTHROPIC_BASE_URL=$HW_URL$" "$dump" \
     && grep -q '^ANTHROPIC_API_KEY=vllm$' "$dump" \
     && grep -q '^ANTHROPIC_MODEL=qwen-stub-7b$' "$dump" \
     && grep -q '^CLAUDE_CODE_MAX_CONTEXT_TOKENS=28672$' "$dump"; then
    ok "instance source: endpoint mode unchanged — injection and the max_model_len clamp ride"
  else
    bad "instance source: endpoint control — rc=$rc: $(printf '%s' "$out" | tr '\n' ';') dump: $(sed -n '1,25p' "$dump" 2>/dev/null | tr '\n' ';')"
  fi

  kill "$HW_SERVER_PID" 2>/dev/null
  fi
fi

echo "== instance source: CLI (LOCA-109) =="
# docs/PLAN-cloud-llm-toggle.md §4 (CLI paragraph): one new verb —
# `agenty endpoints instance` shows the mode (the instance, its plain-language
# meaning and the registry's idle state — which endpoints are pinned and kept
# waiting untouched) and switches through the shared writer
# endpointsSetInstance (LOCA-106); `endpoints current` names the instance
# alongside the resolved endpoint (or its absence under harness); the catalog
# verbs (add/select/check) keep working under either instance. Hermetic like
# the endpoints section: throwaway HOME under env -i and a python3 stub engine
# for the catalog verbs' live facts. NOT behind the watcher-suite skip flag
# (the endpoints section's placement — fast, every commit).
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "instance source (CLI)" "no Go toolchain reachable"
elif ! command -v python3 >/dev/null 2>&1; then
  skip "instance source (CLI)" "python3 missing — stub engine not run"
else
  ICHOME="$TMPHOME5/instance-cli"
  ICCFG="$ICHOME/.config/agenty"
  mkdir -p "$ICHOME/www/v1" "$ICCFG"
  # Stub engine for the catalog verbs' live facts (add validates against the
  # flavor's probe, select probes the pin) — the endpoints section's shape:
  # serves www per request, ephemeral port in $ICHOME/port.
  cat > "$ICHOME/ic-stub.py" <<'PYEOF'
import http.server, socketserver, os, sys
root, portfile = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        p = os.path.normpath(os.path.join(root, self.path.lstrip("/")))
        if not p.startswith(root) or not os.path.isfile(p):
            self.send_error(404); return
        body = open(p, "rb").read()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
srv = S(("127.0.0.1", 0), H)
open(portfile, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PYEOF
  printf '{"data":[{"id":"qwen-stub-7b","max_model_len":32768}]}\n' \
    > "$ICHOME/www/v1/models"
  python3 "$ICHOME/ic-stub.py" "$ICHOME/www" "$ICHOME/port" &
  IC_SERVER_PID=$!
  i=0
  while (( i < 50 )) && [[ ! -s "$ICHOME/port" ]]; do sleep 0.1; i=$((i+1)); done
  if [[ ! -s "$ICHOME/port" ]]; then
    bad "instance source (CLI): stub engine server did not start"
    kill "$IC_SERVER_PID" 2>/dev/null
  else
  IC_URL="http://127.0.0.1:$(cat "$ICHOME/port")"
  IC_DEAD_URL="http://127.0.0.1:1"   # instantly refused — deterministic
  icRun() { env -i HOME="$ICHOME" PATH="/usr/bin:/bin" \
              AGENTY_MCP=off "$TOOLS_BIN" endpoints "$@"; }
  # The harness fixture: instance harness and a catalog that WAITS — dead
  # candidates on purpose: under harness nothing is probed, and a surface that
  # probed them would answer differently (or slowly). One endpoint IS pinned
  # (idle-gw): show must name it as kept waiting untouched.
  seed_ic_harness() {
    cat > "$ICCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-109 instance CLI",
  "instance": "harness",
  "candidates": ["idle-gw", "idle-gw2"],
  "selected": "idle-gw",
  "endpoints": {
    "idle-gw": {
      "name": "Idle Gateway",
      "flavor": "openai",
      "base_url": "$IC_DEAD_URL",
      "api_key_env": "",
      "model": ""
    },
    "idle-gw2": {
      "name": "Idle Gateway Two",
      "flavor": "vllm",
      "base_url": "$IC_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  }
  # The endpoint-mode fixture: a LIVE selected endpoint (the stub engine) —
  # current must resolve it and name the instance beside it.
  seed_ic_endpoint() {
    cat > "$ICCFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-109 instance CLI (endpoint)",
  "instance": "endpoint",
  "candidates": ["live-gw", "dead-gw"],
  "selected": "live-gw",
  "endpoints": {
    "live-gw": {
      "name": "Live Gateway",
      "flavor": "openai",
      "base_url": "$IC_URL",
      "api_key_env": "",
      "model": ""
    },
    "dead-gw": {
      "name": "Dead Gateway",
      "flavor": "openai",
      "base_url": "$IC_DEAD_URL",
      "api_key_env": "",
      "model": ""
    }
  }
}
EOF
  }

  # 1) show under harness: the mode, its plain-language meaning, the
  # registry's idle state (the PIN named as kept waiting untouched) and the
  # honest probe line. The dead candidates prove nothing was probed: a
  # probing surface would answer differently (or take five seconds a row).
  seed_ic_harness
  out="$(icRun instance 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance: harness"* \
                        && "$out" == *"the agent's own subscription serves the sessions"* ]] \
     && grep -qE 'registry: 2 endpoints idle — pinned endpoint "idle-gw"' <<<"$out" \
     && [[ "$out" == *"kept waiting untouched"* && "$out" == *"probe: none"* ]]; then
    ok "instance source (CLI): show under harness names the mode, the idle pin and the honest probe line"
  else
    bad "instance source (CLI): show harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 2) show under endpoint mode: the mode, its meaning and the registry
  # state as the FILE holds it (the selection and the candidate order — show
  # never probes; probe facts belong to check).
  seed_ic_endpoint
  out="$(icRun instance 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance: endpoint"* \
                        && "$out" == *"a configured endpoint serves the sessions"* ]] \
     && grep -qE 'registry: 2 endpoints — selected "live-gw" · candidates: live-gw, dead-gw' <<<"$out"; then
    ok "instance source (CLI): show under endpoint names the mode and the registry state"
  else
    bad "instance source (CLI): show endpoint — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 3) the override note: the escape hatch stays above the mode (PLAN §5) —
  # show says so when AGENTY_VLLM_URL is set.
  out="$(env -i HOME="$ICHOME" PATH="/usr/bin:/bin" AGENTY_MCP=off \
          AGENTY_VLLM_URL="$IC_URL" "$TOOLS_BIN" endpoints instance 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"AGENTY_VLLM_URL is set"* \
                        && "$out" == *"override wins over the mode"* ]]; then
    ok "instance source (CLI): show notes the override above the mode"
  else
    bad "instance source (CLI): override note — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 4) set through the shared writer: instance harness from endpoint mode —
  # the file's every other key survives (note, pin, candidate order, the
  # catalog — the switch never rewrites it, PLAN §5) and the answer names the
  # file and the next spawn.
  seed_ic_endpoint
  out="$(icRun instance harness 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance harness"* && "$out" == *"pinned into"* \
                        && "$out" == *"effective at next spawn"* ]] \
     && jq -e '.instance == "harness" and .selected == "live-gw" and (.candidates == ["live-gw","dead-gw"]) and (.endpoints | length == 2) and (."$schema-note" != null)' \
        "$ICCFG/endpoints.json" >/dev/null 2>&1; then
    ok "instance source (CLI): set writes through the shared writer, every other key preserved"
  else
    bad "instance source (CLI): set harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # Round trip back: instance endpoint — lossless (the switch never rewrites
  # the catalog, so switching back resumes exactly what waited).
  out="$(icRun instance endpoint 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance endpoint"* ]] \
     && jq -e '.instance == "endpoint" and .selected == "live-gw" and (.candidates | length == 2)' \
        "$ICCFG/endpoints.json" >/dev/null 2>&1; then
    ok "instance source (CLI): the switch back is lossless"
  else
    bad "instance source (CLI): set endpoint round trip — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 5) refusals: an unknown value refuses naming the accepted ones; a
  # missing endpoints.json refuses by name on show AND set — the wizard stays
  # the one surface that creates it; the file is never touched by a refusal.
  seed_ic_endpoint
  before="$(cat "$ICCFG/endpoints.json")"
  out="$(icRun instance cloud 2>&1)"; rc=$?
  after="$(cat "$ICCFG/endpoints.json")"
  if (( rc == 1 )) && [[ "$out" == *"unknown instance"* && "$out" == *"endpoint, harness"* ]] \
     && [[ "$before" == "$after" ]]; then
    ok "instance source (CLI): unknown value refuses, naming the accepted ones — file untouched"
  else
    bad "instance source (CLI): unknown value — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  rm -f "$ICCFG/endpoints.json"
  out="$(icRun instance 2>&1)"; rc=$?
  out2="$(icRun instance harness 2>&1)"; rc2=$?
  if (( rc == 1 && rc2 == 1 )) && [[ "$out" == *"no endpoints.json"* && "$out2" == *"no endpoints.json"* ]] \
     && [[ ! -f "$ICCFG/endpoints.json" ]]; then
    ok "instance source (CLI): missing registry refuses by name on show and set — never created"
  else
    bad "instance source (CLI): missing file — rc=$rc/$rc2: $(printf '%s;%s' "$out" "$out2" | tr '\n' ';')"
  fi

  # 6) current names the instance alongside the resolved endpoint (endpoint
  # mode) — and under harness it reports the ABSENCE honestly: the instance
  # line plus the resolver's own reason, exit HEALTHY (a subscription state is
  # not a refusal, and the waiting catalog is never probed).
  seed_ic_endpoint
  out="$(icRun current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance: endpoint"* && "$out" == *"live-gw (Live Gateway)"* ]]; then
    ok "instance source (CLI): current names the instance beside the resolved endpoint"
  else
    bad "instance source (CLI): current endpoint — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  seed_ic_harness
  out="$(icRun current 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"instance: harness"* && "$out" == *"no endpoint injected"* ]] \
     && ! grep -q "unreachable" <<<"$out"; then
    ok "instance source (CLI): current under harness reports the absence — no probe of the waiting catalog"
  else
    bad "instance source (CLI): current harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 7) the catalog verbs keep working under harness: add validates LIVE (the
  # stub engine answers) and writes — the mode is untouched and the pin is
  # kept; select pins for its turn; check reports the catalog's honest
  # reachability per endpoint (the dead candidates unreachable — the
  # catalog's facts, never the mode's).
  seed_ic_harness
  out="$(icRun add live-gw --url "$IC_URL" --flavor openai 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"validated against /v1/models"* && "$out" == *"added to"* ]] \
     && jq -e '.instance == "harness" and (.candidates | index("live-gw") != null) and .selected == "idle-gw"' \
        "$ICCFG/endpoints.json" >/dev/null 2>&1; then
    ok "instance source (CLI): add works under harness — live validation, mode untouched, pin kept"
  else
    bad "instance source (CLI): add under harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(icRun select live-gw 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"selected = live-gw"* ]] \
     && jq -e '.instance == "harness" and .selected == "live-gw"' \
        "$ICCFG/endpoints.json" >/dev/null 2>&1; then
    ok "instance source (CLI): select pins for its turn under harness — mode untouched"
  else
    bad "instance source (CLI): select under harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(icRun check 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qE 'live-gw · ok · /v1/models answers$' <<<"$out" \
     && grep -qE 'idle-gw · unreachable' <<<"$out"; then
    ok "instance source (CLI): check reports the catalog's reachability unchanged under harness"
  else
    bad "instance source (CLI): check under harness — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  kill "$IC_SERVER_PID" 2>/dev/null
  fi
fi

echo "== wizard instance source (LOCA-110) =="
# docs/PLAN-cloud-llm-toggle.md §4 (wizard paragraph): the engine step — the
# configuration stage the story names — opens with the instance-source choice:
# two equivalent option cards (design frame 33), subscription writes
# instance: harness through the shared writer (the wizard seeds endpoints.json
# when missing — the one surface allowed to create it), endpoint runs today's
# catalog flow, a resumed wizard re-asks nothing, and --yes never writes a
# guess. The behavior is the package's own unit tests (TestWizardInstanceChoice*);
# this section runs them so the task-end gate covers the mode. SKIPs cleanly
# with no toolchain reachable. Red until the choice lands (TDD, written first).
if [[ -z "${SMOKE_GO:-}" ]]; then
  skip "wizard instance source" "no Go toolchain reachable"
else
  wiz_inst_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestWizardInstanceChoice' -count=1) >"$wiz_inst_log" 2>&1; then
    ok "wizard instance source: choice first on both faces, subscription writes through the shared writer, endpoint flow unchanged, --yes refuses guesses"
  else
    bad "wizard instance source failed:"
    sed -n '1,12p' "$wiz_inst_log" | sed 's/^/  | /'
  fi
  rm -f "$wiz_inst_log"
fi

echo "== instance source: panel + Web UI faces (LOCA-111) =="
# docs/PLAN-cloud-llm-toggle.md §4 (panel/Web UI paragraph; design frames
# 34/35 on the doop canvas): the Endpoints screen and the Web UI's engine
# card switch the mode through the API's one write path —
# POST /api/endpoints/instance over the shared writer (LOCA-106) with the
# CLI's refusals (LOCA-109) — and every face re-renders from the server's
# answer, never a client guess. The behavior is the package's own unit tests
# (TestPanelInstanceSource*); the Web UI checks pin the honest copy the faces
# must show under harness and the wizard face's cards. SKIPs cleanly with no
# toolchain reachable. Red until the faces land (TDD, written first).
if [[ -z "${SMOKE_GO:-}" ]]; then
  skip "instance source (panel + Web UI)" "no Go toolchain reachable"
else
  inst_face_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestPanelInstanceSource|TestWizardInstanceChoiceGUI' -count=1) >"$inst_face_log" 2>&1; then
    ok "instance source: API switch writes losslessly through the shared writer, refusals match the CLI's, the wizard face carries the two-card choice"
  else
    bad "instance source (panel + Web UI) failed:"
    sed -n '1,12p' "$inst_face_log" | sed 's/^/  | /'
  fi
  rm -f "$inst_face_log"
fi
# The served Web UI: the honest State wording under harness, the switch's
# write path and the wizard's card renderer must exist in the app the panel
# serves (frames 34/35's copy and idiom).
if grep -q "cloud — no local engine to probe" "$ROOT/go/cmd/agenty/webui/app.js" \
   && grep -q "/api/endpoints/instance" "$ROOT/go/cmd/agenty/webui/app.js" \
   && grep -q "f.type === 'instance'" "$ROOT/go/cmd/agenty/webui/app.js"; then
  ok "instance source: Web UI faces carry the honest State wording, the switch write path and the wizard's cards"
else
  bad "instance source: a Web UI face is missing its instance-source surface (frames 34/35)"
fi

echo "== instance source: docs in every related place (LOCA-112) =="
# docs/PLAN-cloud-llm-toggle.md §5/§7 + LOCA-112's acceptance criteria: the
# feature lands in every related place — the operator guide carries the
# instance-source section (what the mode means, where it lives, how to
# switch from each surface, the honesty rules in plain language), README
# names the toggle and points at the guide section, the guide names both
# modes with the shipped card wording, and the doc-drift guard covers the
# new key. Red until the docs land (TDD, written first). The Go side runs
# the extended drift guard; SKIPs cleanly with no toolchain reachable.
GUIDE_DOC="$ROOT/docs/LLM-ENDPOINTS.md"
if grep -q "^## Instance source" "$GUIDE_DOC" \
   && grep -q "agenty endpoints instance" "$GUIDE_DOC"; then
  ok "docs: the guide carries the instance-source section and the endpoints instance verb"
else
  bad "docs: the guide is missing the instance-source section or the endpoints instance verb"
fi
if grep -q "Nothing of the subscription is stored or copied" "$GUIDE_DOC" \
   && grep -q "No faked facts" "$GUIDE_DOC" \
   && grep -q "never rewrites the catalog" "$GUIDE_DOC" \
   && grep -q "The override stays above everything" "$GUIDE_DOC"; then
  ok "docs: the guide carries the honesty rules (plan §5) in plain language"
else
  bad "docs: the guide is missing an honesty rule (stored/copied, faked facts, catalog rewrite, override)"
fi
if grep -q "Configured endpoint — local instance" "$GUIDE_DOC" \
   && grep -q "Agent subscription — cloud instance" "$GUIDE_DOC"; then
  ok "docs: the guide names both modes with the shipped card wording"
else
  bad "docs: the guide does not carry the shipped instance-card wording"
fi
if grep -qi "instance source" "$ROOT/README.md" && grep -q "instance-source section" "$ROOT/README.md"; then
  ok "docs: README names the instance source and points at the guide section"
else
  bad "docs: README does not name the instance source / point at the guide section"
fi
if [[ -z "${SMOKE_GO:-}" ]]; then
  skip "docs drift guard (LOCA-112)" "no Go toolchain reachable"
else
  docs_guard_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestAgentsEndpointsDocFields' -count=1) >"$docs_guard_log" 2>&1; then
    ok "docs: the drift guard is green with the new key covered (guide matches the schema field for field)"
  else
    bad "docs: the drift guard failed:"
    sed -n '1,12p' "$docs_guard_log" | sed 's/^/  | /'
  fi
  rm -f "$docs_guard_log"
fi

echo "== custom watchers engine (LOCA-54) =="
# User-defined watcher definitions (~/.config/agenty/watchers.d/<name>.conf +
# <name>.prompt.md) and the generic engine that runs them (`agenty watchers
# check-due|list|status|run`). Go-only subcommand (the LOCA-30 panel
# precedent — the bash oracle and the parity harnesses never invoke it); the
# runtime paths run hermetically here: throwaway HOMEs under env -i, a stub
# engine server (python3, port 0), a fake wrapper — no live daemon, no real
# engine, no credential-shaped files. The marker-namespace acceptance
# criterion (a custom spawn inside a scanned repo is never adopted by the
# rotation watcher) is pinned by TestCWMarkerNamespace in the unit tests
# above. Reuses the fixture binary and GOCACHE the tools section warmed.
if [[ -z "$SMOKE_GO" ]]; then
  skip "custom watchers engine" "no Go toolchain reachable"
elif [[ "${TOOLS_BUILT:-0}" != "1" ]]; then
  skip "custom watchers engine" "fixture binary not built"
else
  CW6="$TMPHOME5/cw6"
  mkdir -p "$CW6"
  cwrun() { # $1 = HOME, rest = argv — env -i so nothing leaks in
    local h="$1"; shift
    env -i HOME="$h" PATH=/usr/bin:/bin "$TOOLS_BIN" watchers "$@"
  }

  # CW1 — no watchers.d at all: check-due is a clean no-op and writes nothing.
  CW6H1="$CW6/h1"
  mkdir -p "$CW6H1"
  out="$(cwrun "$CW6H1" check-due 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ ! -e "$CW6H1/.local" ]]; then
    ok "watchers: empty watchers.d — check-due exit 0, nothing written"
  else
    bad "watchers: empty watchers.d — rc=$rc, wrote: $(find "$CW6H1" -mindepth 1 2>/dev/null | tr '\n' ';')"
  fi

  # CW2 — invalid definitions: listed with their refusal reason, refused by
  # run (exit 1, nothing written), invisible to check-due (stderr only, exit
  # 0); a disabled def is never fired and run refuses it too.
  CW6H2="$CW6/h2"
  mkdir -p "$CW6H2/.config/agenty/watchers.d"
  printf 'SCHEDULE=30x\nDIR=/tmp\n' > "$CW6H2/.config/agenty/watchers.d/badsched.conf"
  printf 'SCHEDULE=6h\nDIR=/tmp\n' > "$CW6H2/.config/agenty/watchers.d/task-rotation.conf"
  printf 'ENABLED=0\nSCHEDULE=6h\nDIR=/tmp\n' > "$CW6H2/.config/agenty/watchers.d/off.conf"
  out="$(cwrun "$CW6H2" list 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"badsched"* && "$out" == *"INVALID"* && "$out" == *"reserved"* ]]; then
    ok "watchers: invalid defs listed with reasons (schedule + reserved name)"
  else
    bad "watchers: list — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cwrun "$CW6H2" run badsched 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ ! -e "$CW6H2/.local" ]]; then
    ok "watchers: run refuses an invalid def (exit 1, no state written)"
  else
    bad "watchers: run invalid — rc=$rc, wrote: $(find "$CW6H2/.local" -mindepth 1 2>/dev/null | tr '\n' ';')"
  fi
  out="$(cwrun "$CW6H2" run off 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"disabled"* ]]; then
    ok "watchers: run refuses a disabled def"
  else
    bad "watchers: run disabled — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cwrun "$CW6H2" check-due 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"badsched"* && "$out" == *"reserved"* ]] \
     && [[ ! -e "$CW6H2/.local" ]]; then
    ok "watchers: check-due reports invalid defs on stderr, fires nothing"
  else
    bad "watchers: check-due invalid — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # CW3 — a due def with a dead engine: the guard chain skips, logs with the
  # retry pace and records last_attempt; the NEXT check-due is silent (paced —
  # never spin). The def is hand-written with a past mtime (the first-fire
  # anchor: a stateless def never fires immediately because it was added).
  CW6H3="$CW6/h3"
  mkdir -p "$CW6H3/.config/agenty/watchers.d" "$CW6H3/proj"
  printf 'SCHEDULE=30m\nDIR=%s\n' "$CW6H3/proj" > "$CW6H3/.config/agenty/watchers.d/nightly.conf"
  printf 'do the thing\n' > "$CW6H3/.config/agenty/watchers.d/nightly.prompt.md"
  touch -d '2 days ago' "$CW6H3/.config/agenty/watchers.d/nightly.conf"
  cw3run() {
    env -i HOME="$CW6H3" PATH=/usr/bin:/bin AGENTY_VLLM_URL="http://127.0.0.1:1" \
      WATCH_MIN_FREE_MEM_KB=1 "$TOOLS_BIN" watchers check-due
  }
  cw3run >"$CW6/out3.txt" 2>&1
  st3="$CW6H3/.local/state/agenty/watchers/nightly.json"
  log3="$CW6H3/.local/state/agenty/watchers/nightly.log"
  if [[ -f "$st3" ]] && jq -e '.created > 0 and .last_attempt > 0' "$st3" >/dev/null 2>&1 \
     && grep -q 'engine unreachable' "$st3" \
     && grep -q 'engine unreachable' "$log3" && grep -q 'retry in 30m' "$log3"; then
    ok "watchers: due + dead engine — skip logged with pace, last_attempt recorded"
  else
    bad "watchers: dead-engine skip — state: $(cat "$st3" 2>/dev/null | tr '\n' ';') log: $(cat "$log3" 2>/dev/null | tr '\n' ';')"
  fi
  before3="$(wc -l < "$log3" 2>/dev/null)"
  cw3run >"$CW6/out3b.txt" 2>&1
  after3="$(wc -l < "$log3" 2>/dev/null)"
  if [[ "$before3" == "$after3" ]] && [[ ! -s "$CW6/out3b.txt" ]]; then
    ok "watchers: paced skip is silent (no spin, no extra log line)"
  else
    bad "watchers: pace — log $before3→$after3, stdout: $(printf '%s' "$(cat "$CW6/out3b.txt" 2>/dev/null)" | tr '\n' ';')"
  fi

  # CW4 — the full spawn path: a stub engine (python3, port 0) passes the
  # probe; the memory guard and live cap are clear; the fake wrapper records
  # its argv. The state records last_run + the agcw- session name; the
  # wrapper saw --new --session (never the attach path — a live rotation
  # session in the same DIR must not be hijacked). The interactive tail
  # (typed prompt) is guarded by tmuxHasSession — with the stub wrapper
  # there is no session, so it is skipped deterministically; the headless
  # (-p) path below carries the prompt as an argument.
  if ! command -v python3 >/dev/null 2>&1; then
    skip "watchers: full spawn path" "no python3 for the stub engine"
  else
    CW6H4="$CW6/h4"
    mkdir -p "$CW6H4/.config/agenty/watchers.d" "$CW6H4/proj"
    printf 'SCHEDULE=30m\nDIR=%s\n' "$CW6H4/proj" > "$CW6H4/.config/agenty/watchers.d/nightly.conf"
    printf 'do the nightly thing\n' > "$CW6H4/.config/agenty/watchers.d/nightly.prompt.md"
    touch -d '2 days ago' "$CW6H4/.config/agenty/watchers.d/nightly.conf"
    cat > "$CW6/fake-wrapper.sh" <<'FW'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$CW4_ARGS_FILE"
exit 0
FW
    chmod +x "$CW6/fake-wrapper.sh"
    CW4_PORT_FILE="$CW6/engine-port"
    python3 - "$CW4_PORT_FILE" <<'PY' &
import http.server, socketserver, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"ok")
    def log_message(self, *a):
        pass
srv = socketserver.TCPServer(("127.0.0.1", 0), H)
with open(sys.argv[1], "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
    CW4_SRV_PID=$!
    for i in $(seq 1 50); do
      [[ -s "$CW4_PORT_FILE" ]] && break
      sleep 0.1
    done
    CW4_PORT="$(cat "$CW4_PORT_FILE" 2>/dev/null)"
    cw4run() {
      env -i HOME="$CW6H4" PATH=/usr/bin:/bin \
        AGENTY_VLLM_URL="http://127.0.0.1:$CW4_PORT" \
        WATCH_MIN_FREE_MEM_KB=1 \
        AGENTY_BIN="$CW6/fake-wrapper.sh" \
        CW4_ARGS_FILE="$CW6/wrapper-args.txt" \
        "$TOOLS_BIN" watchers "$@"
    }
    cw4run check-due >"$CW6/out4.txt" 2>&1
    st4="$CW6H4/.local/state/agenty/watchers/nightly.json"
    log4="$CW6H4/.local/state/agenty/watchers/nightly.log"
    sess4="$(jq -r '.session // ""' "$st4" 2>/dev/null)"
    if [[ "$sess4" == agcw-nightly-* ]] && jq -e '.last_run > 0' "$st4" >/dev/null 2>&1 \
       && grep -q '^--new$' "$CW6/wrapper-args.txt" \
       && grep -q '^--session$' "$CW6/wrapper-args.txt" \
       && grep -q "spawn rc=0 session=$sess4" "$log4"; then
      ok "watchers: full spawn — last_run recorded, agcw- session, wrapper got --new --session"
    else
      bad "watchers: spawn — state: $(cat "$st4" 2>/dev/null | tr '\n' ';') args: $(cat "$CW6/wrapper-args.txt" 2>/dev/null | tr '\n' ';') log: $(cat "$log4" 2>/dev/null | tr '\n' ';')"
    fi
    # the second check-due: the def is no longer due (anchor = last_run) →
    # silent, and the wrapper is NOT invoked again.
    args4="$(cat "$CW6/wrapper-args.txt" 2>/dev/null)"
    cw4run check-due >"$CW6/out4b.txt" 2>&1
    if [[ "$(cat "$CW6/wrapper-args.txt" 2>/dev/null)" == "$args4" ]] && [[ ! -s "$CW6/out4b.txt" ]]; then
      ok "watchers: after a spawn the def is not due again (no re-spawn)"
    else
      bad "watchers: re-spawn — wrapper re-invoked or stdout not silent: $(printf '%s' "$(cat "$CW6/out4b.txt" 2>/dev/null)" | tr '\n' ';')"
    fi
    # --dry-run: decides and reports, spawns nothing, writes nothing.
    st4_before="$(cat "$st4" 2>/dev/null)"
    env -i HOME="$CW6H4" PATH=/usr/bin:/bin \
      AGENTY_VLLM_URL="http://127.0.0.1:$CW4_PORT" \
      WATCH_MIN_FREE_MEM_KB=1 \
      AGENTY_BIN="$CW6/fake-wrapper.sh" \
      CW4_ARGS_FILE="$CW6/wrapper-args-dry.txt" \
      "$TOOLS_BIN" watchers run nightly --dry-run >"$CW6/out4d.txt" 2>&1
    if grep -q 'would spawn' "$CW6/out4d.txt" \
       && [[ "$(cat "$st4" 2>/dev/null)" == "$st4_before" ]] \
       && [[ ! -e "$CW6/wrapper-args-dry.txt" ]]; then
      ok "watchers: --dry-run decides and reports without spawning or writing"
    else
      bad "watchers: --dry-run — out: $(printf '%s' "$(cat "$CW6/out4d.txt" 2>/dev/null)" | tr '\n' ';')"
    fi
    # headless mode: WATCH_NEW_SESSION_MODE=-p passes the rendered prompt as
    # an argument (no REPL to type into) — `run` bypasses the schedule.
    env -i HOME="$CW6H4" PATH=/usr/bin:/bin \
      AGENTY_VLLM_URL="http://127.0.0.1:$CW4_PORT" \
      WATCH_MIN_FREE_MEM_KB=1 \
      AGENTY_BIN="$CW6/fake-wrapper.sh" \
      CW4_ARGS_FILE="$CW6/wrapper-args.txt" \
      WATCH_NEW_SESSION_MODE="-p" \
      "$TOOLS_BIN" watchers run nightly >"$CW6/out4c.txt" 2>&1
    if grep -q '^-p$' "$CW6/wrapper-args.txt" && grep -q '^do the nightly thing$' "$CW6/wrapper-args.txt"; then
      ok "watchers: headless (-p) passes the prompt as an argument"
    else
      bad "watchers: headless prompt — args: $(cat "$CW6/wrapper-args.txt" 2>/dev/null | tr '\n' ';') out: $(printf '%s' "$(cat "$CW6/out4c.txt" 2>/dev/null)" | tr '\n' ';')"
    fi
    kill "$CW4_SRV_PID" 2>/dev/null; wait "$CW4_SRV_PID" 2>/dev/null
  fi
fi

echo "== custom watchers CLI authoring (LOCA-55) =="
# The authoring face for the engine above: `agenty watchers add|edit|remove`
# writes the same watchers.d definitions the engine reads, through the SAME
# validator (cwValidateVals — loader, CLI and, from LOCA-56, the panel all run
# through it): no parallel storage, no second format. Hermetic like the engine
# section: throwaway HOMEs under env -i. stdin is /dev/null so the non-TTY
# contract is deterministic — a scripted add/edit never prompts (the setup
# wizard's guard), it is refused with the usage line.
if [[ -z "$SMOKE_GO" ]]; then
  skip "watchers CLI authoring" "no Go toolchain reachable"
elif [[ "${TOOLS_BUILT:-0}" != "1" ]]; then
  skip "watchers CLI authoring" "fixture binary not built"
else
  CW7="$TMPHOME5/cw7"
  mkdir -p "$CW7"
  cw7run() { # $1 = HOME, rest = argv — env -i, stdin /dev/null (non-TTY)
    local h="$1"; shift
    env -i HOME="$h" PATH=/usr/bin:/bin "$TOOLS_BIN" watchers "$@" < /dev/null
  }
  CW7H="$CW7/h1"
  mkdir -p "$CW7H/proj"          # the DIR add points at (must exist)
  printf 'check the logs\n' > "$CW7/seed.prompt.md"
  CW7D="$CW7H/.config/agenty/watchers.d"

  # A1 — add: conf + prompt written and validated; nothing else touched (no
  # state — a fresh def never fires immediately, first fire is the next
  # scheduled time). watchers.d is created on demand.
  out="$(cw7run "$CW7H" add nightly-digest --dir "$CW7H/proj" --schedule 'daily 04:00' --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ -f "$CW7D/nightly-digest.conf" && -f "$CW7D/nightly-digest.prompt.md" ]] \
     && grep -qx 'SCHEDULE="daily 04:00"' "$CW7D/nightly-digest.conf" \
     && grep -qx "DIR=$CW7H/proj" "$CW7D/nightly-digest.conf" \
     && [[ "$(cat "$CW7D/nightly-digest.prompt.md")" == "check the logs" ]] \
     && [[ ! -e "$CW7H/.local" ]]; then
    ok "watchers add: conf + prompt written, validated, nothing else touched"
  else
    bad "watchers add — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # A2 — non-TTY add without a prompt source: refused with the usage line,
  # nothing written (never prompts from a script).
  out="$(cw7run "$CW7H" add no-source --dir "$CW7H/proj" --schedule 6h 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"no prompt source"* && "$out" == *usage* ]] \
     && [[ ! -e "$CW7D/no-source.conf" ]]; then
    ok "watchers add: non-TTY without a prompt source — refused, nothing written"
  else
    bad "watchers add non-TTY — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # A3 — refusals that write nothing: reserved name, invalid schedule,
  # missing --dir, DIR that does not exist.
  ref_ok=1
  out="$(cw7run "$CW7H" add task-rotation --dir "$CW7H/proj" --schedule 6h --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rc=$?
  if ! (( rc == 1 )) || [[ "$out" != *reserved* ]] || [[ -e "$CW7D/task-rotation.conf" ]]; then
    ref_ok=0; bad "watchers add reserved — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cw7run "$CW7H" add badsched --dir "$CW7H/proj" --schedule 30x --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rc=$?
  if ! (( rc == 1 )) || [[ "$out" != *"unrecognised schedule"* ]] || [[ -e "$CW7D/badsched.conf" ]]; then
    ref_ok=0; bad "watchers add bad schedule — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cw7run "$CW7H" add nodir --schedule 6h --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rc=$?
  if ! (( rc == 1 )) || [[ "$out" != *required* ]] || [[ -e "$CW7D/nodir.conf" ]]; then
    ref_ok=0; bad "watchers add missing --dir — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cw7run "$CW7H" add missdir --dir "$CW7H/nowhere" --schedule 6h --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rc=$?
  if ! (( rc == 1 )) || [[ "$out" != *"does not exist"* ]] || [[ -e "$CW7D/missdir.conf" ]]; then
    ref_ok=0; bad "watchers add missing DIR — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  if (( ref_ok )); then
    ok "watchers add: reserved name / bad schedule / missing DIR refused, nothing written"
  fi

  # A4 — stdin prompt source: --prompt - reads the prompt from stdin.
  out="$(printf 'from stdin\n' | env -i HOME="$CW7H" PATH=/usr/bin:/bin "$TOOLS_BIN" watchers add stdin-w --dir "$CW7H/proj" --schedule 30m --prompt - 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$(cat "$CW7D/stdin-w.prompt.md" 2>/dev/null)" == "from stdin" ]]; then
    ok "watchers add: --prompt - takes the prompt from stdin"
  else
    bad "watchers add stdin — rc=$rc: $(printf '%s' "$out" | tr '\n' ';') prompt: $(cat "$CW7D/stdin-w.prompt.md" 2>/dev/null | tr '\n' ';')"
  fi

  # A5 — edit --set: a changed key is revalidated on save; the edit is backed
  # up like every other conf-writing face (*.bak-pre-cli-*).
  out="$(cw7run "$CW7H" edit nightly-digest --set SCHEDULE='6h' 2>&1)"; rc=$?
  if (( rc == 0 )) && grep -qx 'SCHEDULE=6h' "$CW7D/nightly-digest.conf" \
     && ls "$CW7D"/nightly-digest.conf.bak-pre-cli-* >/dev/null 2>&1; then
    ok "watchers edit: --set revalidated on save, conf backed up"
  else
    bad "watchers edit --set — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # A6 — edit refusals leave the conf byte-identical: unknown key, a value
  # that fails validation, a schedule that fails validation.
  snap5="$(cat "$CW7D/nightly-digest.conf" 2>/dev/null)"
  out="$(cw7run "$CW7H" edit nightly-digest --set BOGUS=1 2>&1)"; rc1=$?
  out2="$(cw7run "$CW7H" edit nightly-digest --set MAX_LIVE=abc 2>&1)"; rc2=$?
  out3="$(cw7run "$CW7H" edit nightly-digest --set SCHEDULE='30x' 2>&1)"; rc3=$?
  after5="$(cat "$CW7D/nightly-digest.conf" 2>/dev/null)"
  if (( rc1 == 1 && rc2 == 1 && rc3 == 1 )) \
     && [[ "$out" == *"unknown key"* && "$out2" == *MAX_LIVE* && "$out3" == *"unrecognised schedule"* ]] \
     && [[ "$snap5" == "$after5" ]]; then
    ok "watchers edit: unknown key / invalid value / invalid schedule refused, conf untouched"
  else
    bad "watchers edit refusals — rc=$rc1/$rc2/$rc3: $(printf '%s' "$out;$out2;$out3" | tr '\n' ';')"
  fi

  # A7 — non-TTY edit without a source: refused with the usage line (never
  # opens $EDITOR from a script).
  out="$(cw7run "$CW7H" edit nightly-digest 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"no edit source"* && "$out" == *usage* ]] \
     && [[ "$(cat "$CW7D/nightly-digest.conf")" == "$snap5" ]]; then
    ok "watchers edit: non-TTY without a source — refused, conf untouched"
  else
    bad "watchers edit non-TTY — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # A8 — remove: conf + prompt deleted, the state file kept for audit;
  # an unknown name is refused.
  mkdir -p "$CW7H/.local/state/agenty/watchers"
  printf '{"created":1700000000}' > "$CW7H/.local/state/agenty/watchers/nightly-digest.json"
  out="$(cw7run "$CW7H" remove nightly-digest 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ ! -e "$CW7D/nightly-digest.conf" && ! -e "$CW7D/nightly-digest.prompt.md" ]] \
     && [[ -f "$CW7H/.local/state/agenty/watchers/nightly-digest.json" ]]; then
    ok "watchers remove: conf + prompt deleted, state kept for audit"
  else
    bad "watchers remove — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(cw7run "$CW7H" remove nosuch 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unknown watcher"* ]]; then
    ok "watchers remove: unknown name refused"
  else
    bad "watchers remove unknown — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # A9 — the round trip leaves the tree clean: add → edit → remove on one
  # name leaves no definition behind (audit backups aside).
  out="$(cw7run "$CW7H" add roundtrip --dir "$CW7H/proj" --schedule 2d --prompt-file "$CW7/seed.prompt.md" 2>&1)"; rcA=$?
  out="$(cw7run "$CW7H" edit roundtrip --set TIMEOUT_MIN=45 2>&1)"; rcB=$?
  out="$(cw7run "$CW7H" remove roundtrip 2>&1)"; rcC=$?
  if (( rcA == 0 && rcB == 0 && rcC == 0 )) \
     && [[ ! -e "$CW7D/roundtrip.conf" && ! -e "$CW7D/roundtrip.prompt.md" ]]; then
    ok "watchers: add → edit → remove round trip leaves the tree clean"
  else
    bad "watchers round trip — rc=$rcA/$rcB/$rcC, left: $(find "$CW7D" -name 'roundtrip*' 2>/dev/null | tr '\n' ';')"
  fi

  # A10 — run --dry-run on a CLI-added def: the decision is the output,
  # nothing is written (state/log untouched) — the engine side is pinned by
  # CW4; this pins it for a definition the authoring face created.
  cw7run "$CW7H" add drycheck --dir "$CW7H/proj" --schedule 30m --prompt-file "$CW7/seed.prompt.md" >/dev/null 2>&1
  out="$(env -i HOME="$CW7H" PATH=/usr/bin:/bin AGENTY_VLLM_URL="http://127.0.0.1:1" WATCH_MIN_FREE_MEM_KB=1 \
    "$TOOLS_BIN" watchers run drycheck --dry-run 2>&1 < /dev/null)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *skip* ]] \
     && [[ ! -e "$CW7H/.local/state/agenty/watchers/drycheck.json" ]] \
     && [[ ! -e "$CW7H/.local/state/agenty/watchers/drycheck.log" ]]; then
    ok "watchers run --dry-run on a CLI-added def — decides, writes nothing"
  else
    bad "watchers dry-run — rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
fi

echo "== adapters registry & prompt rendering (LOCA-41) =="
# adapters/<tool-id>/{meta.json,rules.md} are the SOURCE OF TRUTH for the
# known tool ids and the prose each category renders into worker prompts
# (PLAN-pluggable-tools §4–§5). The templates carry {{TOOLS.<category>}}
# placeholders; the runner renders them per spawn. The v1 registry constant
# still lands in two code paths as a fallback (Go toolsRegistry, bash
# TOOLS_KNOWN_IDS) — the drift checks below pin all sources to the same ids.
for a_id in paca doop playwright; do
  a_meta="$ROOT/adapters/$a_id/meta.json"
  a_rules="$ROOT/adapters/$a_id/rules.md"
  if [[ ! -f "$a_meta" ]]; then
    bad "adapters: $a_id/meta.json missing"
    continue
  fi
  if jq -e --arg id "$a_id" '.id == $id and (.category | type == "string" and length > 0)
         and (."mcp-server" | type == "string" and length > 0)
         and (.required | type == "boolean")' "$a_meta" >/dev/null 2>&1; then
    ok "adapters: $a_id meta.json shape (id/category/mcp-server/required)"
  else
    bad "adapters: $a_id meta.json fails the shape contract"
  fi
  if [[ -s "$a_rules" ]] && grep -q '[^[:space:]]' "$a_rules"; then
    ok "adapters: $a_id rules.md carries prose"
  else
    bad "adapters: $a_id rules.md missing or empty"
  fi
done
# Drift 1 — the bash fallback constant == the adapters tree.
bash_known=$(sed -n "s/^TOOLS_KNOWN_IDS='\(.*\)'/\1/p" "$ROOT/watchers/task-rotation/watch.sh" | jq -c 'sort')
adapt_known=$(jq -cs 'map(.id) | sort' "$ROOT"/adapters/*/meta.json 2>/dev/null)
if [[ -n "$bash_known" && "$bash_known" == "$adapt_known" ]]; then
  ok "adapters: bash fallback registry matches the tree (drift check)"
else
  bad "adapters: bash TOOLS_KNOWN_IDS drifted from the tree ('$bash_known' vs '$adapt_known')"
fi
# Drift 2 — the shipped default categories mirror config/tools.json (the seed).
bash_defaults=$(sed -n "s/^TOOLS_DEFAULT_CATEGORIES='\(.*\)'/\1/p" "$ROOT/watchers/task-rotation/watch.sh" | jq -cS '.')
conf_defaults=$(jq -cS '.categories' "$ROOT/config/tools.json" 2>/dev/null)
if [[ -n "$bash_defaults" && "$bash_defaults" == "$conf_defaults" ]]; then
  ok "adapters: bash default categories mirror config/tools.json (drift check)"
else
  bad "adapters: bash TOOLS_DEFAULT_CATEGORIES drifted from config/tools.json ('$bash_defaults' vs '$conf_defaults')"
fi
# Drift 3 — exactly one required adapter, in the required category, listed in
# the seed config's project-management category.
req_count=$(jq -s '[.[] | select(.required == true)] | length' "$ROOT"/adapters/*/meta.json 2>/dev/null)
req_cat=$(jq -rs '.[] | select(.required == true) | .category' "$ROOT"/adapters/*/meta.json 2>/dev/null)
req_id=$(jq -rs '.[] | select(.required == true) | .id' "$ROOT"/adapters/*/meta.json 2>/dev/null)
if [[ "$req_count" == "1" && "$req_cat" == "project-management" ]] \
   && jq -e --arg id "$req_id" '.categories["project-management"] | index($id) != null' "$ROOT/config/tools.json" >/dev/null 2>&1; then
  ok "adapters: exactly one required adapter ($req_id) and the seed config lists it"
else
  bad "adapters: required-flag drift (count=$req_count category=$req_cat id=$req_id)"
fi
# Drift 4 — the Go registry: the fallback constant AND the adapters-derived
# registry must both list exactly the tree's ids (fixture binary from the
# section above; usage prints the known ids and exits 1).
adapt_sorted=$(jq -r -s 'map(.id) | sort | join(",")' "$ROOT"/adapters/*/meta.json 2>/dev/null)
if [[ -n "$SMOKE_GO" && "${TOOLS_BUILT:-0}" == "1" && -n "$adapt_sorted" ]]; then
  go_ids() { # $1 = adapters dir ("" → the shipped fallback registry)
    if [[ -n "$1" ]]; then
      env -i HOME="$TMPHOME5" PATH=/usr/bin:/bin AGENTY_ADAPTERS_DIR="$1" "$TOOLS_BIN" tools 2>&1
    else
      env -i HOME="$TMPHOME5" PATH=/usr/bin:/bin "$TOOLS_BIN" tools 2>&1
    fi | sed -n 's/^known tool ids: //p' | tr -d ' ' | tr ',' '\n' | sort | paste -sd, -
  }
  go_fb=$(go_ids "")
  go_ad=$(go_ids "$ROOT/adapters")
  if [[ "$go_fb" == "$adapt_sorted" ]]; then
    ok "tools: Go fallback registry matches the adapters tree (drift check)"
  else
    bad "tools: Go fallback registry drifted ('$go_fb' vs '$adapt_sorted')"
  fi
  if [[ "$go_ad" == "$adapt_sorted" ]]; then
    ok "tools: adapters-derived registry matches the tree (drift check)"
  else
    bad "tools: adapters-derived registry drifted ('$go_ad' vs '$adapt_sorted')"
  fi
else
  skip "tools: Go registry drift checks" "no Go toolchain / fixture binary"
fi
# Template checks — the prose moved OUT of the templates and INTO the adapters.
for tpl in prompt-pull prompt-continue; do
  f="$ROOT/templates/$tpl.md"
  if grep -qxF '{{TOOLS.design}}' "$f" && grep -qxF '5. {{TOOLS.project-management}}' "$f"; then
    ok "templates: $tpl carries both {{TOOLS.*}} placeholders"
  else
    bad "templates: $tpl is missing a {{TOOLS.*}} placeholder"
  fi
  if grep -qF '**DESIGN TOOL — doop.**' "$f" || grep -qF '5. BOARD ACCESS: use the paca MCP tools' "$f"; then
    bad "templates: $tpl still carries hardcoded tool prose (must live in adapters/*/rules.md)"
  else
    ok "templates: $tpl carries no hardcoded tool prose"
  fi
done

echo "== prompt-surface sanitization (LOCA-245) =="
# The shipped prompt surfaces are what every clone of the repo gets and what
# every spawned session receives, so they carry no board-internal task
# references and no unconditional machine-specific operator ruling: the
# mutation discipline is conditional on the operator policy file (which lives
# outside the repo — config/MUTATION-SUSPENDED.md is operator-private and must
# stay untracked), and LOCA-* task numbers are board-internal history. Red
# until LOCA-245 lands (TDD).
san_fail=0
if git -C "$ROOT" ls-files --error-unmatch config/MUTATION-SUSPENDED.md >/dev/null 2>&1; then
  bad "config/MUTATION-SUSPENDED.md is still tracked — the machine-specific operator policy must live outside the repo (LOCA-245)"
  san_fail=1
else
  ok "config/MUTATION-SUSPENDED.md is untracked (operator-private policy)"
fi
if grep -rq 'LOCA-[0-9]' "$ROOT/templates/"; then
  bad "templates/ still carries LOCA-* task references in shipped prompt prose (LOCA-245)"
  san_fail=1
else
  ok "templates/ carries no LOCA-* task references"
fi
for f in "$ROOT/templates/prompt-pull.md" "$ROOT/templates/prompt-continue.md" \
         "$ROOT/templates/skills/mutation-suspension.md" \
         "$ROOT/go/cmd/agenty/prompts.go" "$ROOT/watchers/task-rotation/watch.sh"; do
  if grep -q 'MUTATION TESTING IS SUSPENDED' "$f"; then
    bad "$f still asserts the unconditional mutation suspension (LOCA-245)"
    san_fail=1
  fi
done
[[ $san_fail -eq 0 ]] && ok "prompt surfaces sanitized: no task refs, no unconditional mutation ruling (LOCA-245)"

echo "== tool catalog (LOCA-42) =="
# config/tool-catalog.json — the committed, curated BROWSING catalog
# (PLAN-pluggable-tools §6), produced by bin/collect-tool-catalog and refined
# by a human curation pass (the `verified` date marks the last one). The
# catalog and its local overlay (~/.config/agenty/tool-catalog.local.json,
# written by `agenty tools refresh`) feed browsing only — tool resolution
# never reads them, and the resolution-independence check below pins that.
# The collector itself is exercised hermetically against a local fixture API
# server (never the network): full run (dedupe, keyword filter, license
# filter, order preservation), the --category filter, verified carry-forward,
# and a clean offline failure with no partial writes.
smoke_sandbox CAT6
cat > "$CAT6/server.py" <<'PYEOF'
import http.server, sys
PORT_FILE, BODY_FILE = sys.argv[1], sys.argv[2]
BODY = open(BODY_FILE, "rb").read()
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(BODY)))
        self.end_headers()
        self.wfile.write(BODY)
    def log_message(self, *a): pass
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
open(PORT_FILE, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PYEOF
# The fixture deliberately mixes: a duplicate repo (dedupe), a high-star
# repo with no category keyword (filter), a NOASSERTION-license repo (license
# rule), and a low-star entry listed FIRST (order preservation — the collector
# keeps the API's stars-descending order and never re-sorts).
cat > "$CAT6/fixture.json" <<'EOF'
{"total_count": 7, "items": [
 {"full_name": "beta/sketch-mockup", "html_url": "https://github.com/beta/sketch-mockup", "stargazers_count": 42, "description": "Mockup sketching tool", "license": {"spdx_id": "MIT"}, "topics": []},
 {"full_name": "acme/design-canvas-mcp", "html_url": "https://github.com/acme/design-canvas-mcp", "stargazers_count": 500, "description": "Design canvas MCP server", "license": {"spdx_id": "MIT"}, "topics": ["mcp-server", "design"]},
 {"full_name": "acme/design-canvas-mcp", "html_url": "https://github.com/acme/design-canvas-mcp", "stargazers_count": 500, "description": "Design canvas MCP server", "license": {"spdx_id": "MIT"}, "topics": ["mcp-server", "design"]},
 {"full_name": "foo/irrelevant-cooking", "html_url": "https://github.com/foo/irrelevant-cooking", "stargazers_count": 9000, "description": "Cooking recipes for pasta", "license": {"spdx_id": "MIT"}, "topics": ["mcp-server"]},
 {"full_name": "no/licence/noassert-mcp", "html_url": "https://github.com/no/licence/noassert-mcp", "stargazers_count": 8000, "description": "Design tool without a license", "license": {"spdx_id": "NOASSERTION"}, "topics": ["design"]},
 {"full_name": "web/chrome-automation-mcp", "html_url": "https://github.com/web/chrome-automation-mcp", "stargazers_count": 1200, "description": "Headless browser automation over CDP", "license": {"spdx_id": "Apache-2.0"}, "topics": ["browser"]},
 {"full_name": "teams/task-board-mcp", "html_url": "https://github.com/teams/task-board-mcp", "stargazers_count": 800, "description": "Project management board with sprint planning", "license": {"spdx_id": "MIT"}, "topics": ["project-management"]}
]}
EOF

# --- 1) the committed catalog: shape + drift (always; jq only) -------------
CONF_CAT="$ROOT/config/tool-catalog.json"
if jq -e '.generated | test("^\\d{4}-\\d{2}-\\d{2}$")' "$CONF_CAT" >/dev/null 2>&1; then
  ok "catalog: committed catalog is well-formed JSON with a generated date"
else
  bad "catalog: config/tool-catalog.json missing generated date or malformed"
fi
if jq -e '(.categories | type == "object" and length > 0)
     and ([.categories[] | type == "array"] | all)
     and ([.categories[][] | (has("id") and has("repo") and has("stars")
          and has("mcp-server") and has("summary") and has("license")
          and has("verified"))] | all)
     and ([.categories[][] | (.id | type == "string" and length > 0)] | all)
     and ([.categories[][] | (.repo | startswith("https://github.com/"))] | all)
     and ([.categories[][] | (.stars | type == "number" and . >= 0)] | all)
     and ([.categories[][] | (.verified | test("^\\d{4}-\\d{2}-\\d{2}$"))] | all)
     and ([.categories[][] | (.license == null
          or ((.license | type == "string") and . != "NOASSERTION"))] | all)
     and ([.categories[][]] | length > 0)' "$CONF_CAT" >/dev/null 2>&1; then
  ok "catalog: every entry carries the full shape (id/repo/stars/mcp-server/summary/license/verified)"
else
  bad "catalog: committed catalog fails the entry-shape contract"
fi
if jq -e '[.categories[] | (map(.id) | length == (unique | length))] | all' "$CONF_CAT" >/dev/null 2>&1; then
  ok "catalog: ids unique within each category"
else
  bad "catalog: duplicate ids inside a category"
fi
# Drift — every category in the committed catalog must be one the collector
# knows how to search (the collector's map is the source of truth for the
# category set, same shape as the LOCA-41 adapters drift checks).
cat_known="$(sed -n "s/^TOOL_CATALOG_CATEGORIES='\(.*\)'$/\1/p" "$ROOT/bin/collect-tool-catalog" | tr ' ' '\n' | sort -u)"
cat_in_conf="$(jq -r '.categories | keys[]' "$CONF_CAT" 2>/dev/null | sort -u)"
cat_missing="$(comm -23 <(printf '%s\n' "$cat_in_conf") <(printf '%s\n' "$cat_known") || true)"
if [[ -n "$cat_known" && -n "$cat_in_conf" && -z "$cat_missing" ]]; then
  ok "catalog: committed categories are all collector categories (drift check)"
else
  bad "catalog: collector categories drifted ('$cat_missing' unknown to TOOL_CATALOG_CATEGORIES)"
fi

# --- 2) the collector: clean offline failure (always; no server needed) ----
printf '{"generated":"2020-01-01","categories":{"design":[]}}\n' > "$CAT6/sentinel.json"
GITHUB_API_BASE="http://127.0.0.1:9" "$ROOT/bin/collect-tool-catalog" --out "$CAT6/sentinel.json" >/dev/null 2>&1
off_rc=$?
GITHUB_API_BASE="http://127.0.0.1:9" "$ROOT/bin/collect-tool-catalog" --out "$CAT6/not-created.json" >/dev/null 2>&1
off_new_rc=$?
if (( off_rc != 0 )) && cmp -s "$CAT6/sentinel.json" <(printf '{"generated":"2020-01-01","categories":{"design":[]}}\n') \
   && (( off_new_rc != 0 )) && [[ ! -e "$CAT6/not-created.json" ]]; then
  ok "collector: offline — clean failure, existing target untouched, no new file"
else
  bad "collector: offline run wrote something or succeeded (rc=$off_rc/$off_new_rc)"
fi

# --- 3) the collector: full run against the fixture API server -------------
if command -v python3 >/dev/null 2>&1; then
  rm -f "$CAT6/port"
  python3 "$CAT6/server.py" "$CAT6/port" "$CAT6/fixture.json" >"$CAT6/server.log" 2>&1 &
  CAT6_SRV=$!
  for _ in $(seq 1 50); do [[ -s "$CAT6/port" ]] && break; sleep 0.1; done
  CAT6_PORT="$(cat "$CAT6/port" 2>/dev/null || true)"
  if [[ -n "$CAT6_PORT" ]]; then
    GITHUB_API_BASE="http://127.0.0.1:$CAT6_PORT" "$ROOT/bin/collect-tool-catalog" --out "$CAT6/collected.json" >/dev/null 2>&1
    col_rc=$?
    if (( col_rc == 0 )) && jq -e '(.categories | keys | sort) == ["browser","design","project-management"]
      and (.categories.design | map(.id) == ["sketch-mockup","design-canvas-mcp"])
      and (.categories.browser | map(.id) == ["chrome-automation-mcp"])
      and (.categories["project-management"] | map(.id) == ["task-board-mcp"])
      and (.categories.design[1].summary == "Design canvas MCP server")
      and (.categories.design[1].stars == 500)
      and (.categories.design[1]."mcp-server" == "design-canvas-mcp")
      and (.categories.design[1].license == "MIT")
      and (.categories.design[1].verified | test("^\\d{4}-\\d{2}-\\d{2}$"))' "$CAT6/collected.json" >/dev/null 2>&1; then
      ok "collector: fixture run — dedupe, keyword + license filters, order, full entry shape"
    else
      bad "collector: fixture run wrong (rc=$col_rc): $(jq -c '.categories | map_values(map(.id))' "$CAT6/collected.json" 2>/dev/null || cat "$CAT6/collected.json" 2>/dev/null | head -c 300)"
    fi
    # --category narrows the collection to that one category.
    GITHUB_API_BASE="http://127.0.0.1:$CAT6_PORT" "$ROOT/bin/collect-tool-catalog" --out "$CAT6/one.json" --category design >/dev/null 2>&1
    if jq -e '(.categories | keys) == ["design"] and (.categories.design | length == 2)' "$CAT6/one.json" >/dev/null 2>&1; then
      ok "collector: --category design collects only that category"
    else
      bad "collector: --category filter wrong: $(jq -c '.categories | keys' "$CAT6/one.json" 2>/dev/null)"
    fi
    # verified carry-forward — a re-run keeps the human-pass dates of entries
    # already in the target and stamps only brand-new entries with today.
    jq '.categories.design[1].verified = "2020-01-01"' "$CAT6/collected.json" > "$CAT6/carry.json" \
      && mv "$CAT6/carry.json" "$CAT6/collected.json"
    GITHUB_API_BASE="http://127.0.0.1:$CAT6_PORT" "$ROOT/bin/collect-tool-catalog" --out "$CAT6/collected.json" >/dev/null 2>&1
    if jq -e '.categories.design | map(select(.id == "design-canvas-mcp"))[0].verified == "2020-01-01"
      and (map(select(.id == "sketch-mockup"))[0].verified | test("^\\d{4}-\\d{2}-\\d{2}$"))' "$CAT6/collected.json" >/dev/null 2>&1; then
      ok "collector: re-run carries the existing verified date forward"
    else
      bad "collector: verified carry-forward broken"
    fi
  else
    bad "collector: fixture API server did not start ($(head -c 200 "$CAT6/server.log" 2>/dev/null))"
  fi
  kill "$CAT6_SRV" 2>/dev/null || true
  CAT6_SRV=''
else
  skip "collector: fixture API checks" "no python3 for the fixture server"
fi

# --- 4) the CLI: browse + overlay + refresh (Go fixture binary) ------------
cat > "$CAT6/committed.json" <<'EOF'
{"generated":"2026-12-10","categories":{"design":[{"id":"fixture-tool","repo":"https://github.com/f/fixture-tool","stars":10,"mcp-server":"fixture-tool","summary":"fixture summary","license":"MIT","verified":"2026-12-10"}],"browser":[]}}
EOF
cat > "$CAT6/overlay.json" <<'EOF'
{"generated":"2026-12-11","categories":{"design":[{"id":"fixture-tool","repo":"https://github.com/f/fixture-tool-refreshed","stars":99,"mcp-server":"fixture-tool","summary":"refreshed by overlay","license":"MIT","verified":"2026-12-11"},{"id":"overlay-new","repo":"https://github.com/o/overlay-new","stars":1,"mcp-server":"overlay-new","summary":"","license":null,"verified":"2026-12-11"}]}}
EOF
cat > "$CAT6/fake-collector" <<'EOF'
#!/bin/sh
echo "ARGS: $*"
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf '{"generated":"2026-12-11","categories":{"browser":[]}}\n' > "$out"
EOF
chmod +x "$CAT6/fake-collector"
printf '#!/bin/sh\necho "collector: offline" >&2\nexit 1\n' > "$CAT6/fail-collector"
chmod +x "$CAT6/fail-collector"
if [[ -n "${SMOKE_GO:-}" && "${TOOLS_BUILT:-0}" == "1" ]]; then
  mkdir -p "$CAT6/home1/.config/agenty" "$CAT6/home2/.config/agenty"
  # 4a) no catalog anywhere → the refresh hint, exit 0 (a legitimate state).
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/nothing.json" "$TOOLS_BIN" tools catalog 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"none found"* && "$out" == *"refresh"* ]]; then
    ok "catalog CLI: missing catalog → refresh hint, exit 0"
  else
    bad "catalog CLI: missing catalog — expected hint/exit 0, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 4b) committed catalog browses; empty categories show, filter narrows.
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/committed.json" "$TOOLS_BIN" tools catalog 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"(generated 2026-12-10)"* && "$out" == *"categories: browser, design"* \
                        && "$out" == *"fixture-tool  stars=10"* && "$out" == *"browser (0 entries):"* \
                        && "$out" == *"(no entries)"* ]]; then
    ok "catalog CLI: browse renders categories, entries and the empty category"
  else
    bad "catalog CLI: browse wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/committed.json" "$TOOLS_BIN" tools catalog design 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"fixture-tool"* ]] && [[ "$out" != *"browser (0 entries)"* ]]; then
    ok "catalog CLI: category filter narrows to that category"
  else
    bad "catalog CLI: category filter wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/committed.json" "$TOOLS_BIN" tools catalog nope 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"no such category 'nope'"* ]]; then
    ok "catalog CLI: unknown category — exit 1 with the known list"
  else
    bad "catalog CLI: unknown category — expected exit 1, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 4c) the overlay merges per category: same id replaced in place,
  # overlay-only appended, [overlay] marker; and it works WITHOUT a committed
  # catalog (the older-framework-version case refresh exists for).
  cp "$CAT6/overlay.json" "$CAT6/home1/.config/agenty/tool-catalog.local.json"
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/committed.json" "$TOOLS_BIN" tools catalog design 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"design [overlay] (2 entries):"* && "$out" == *"stars=99"* \
                        && "$out" == *"fixture-tool-refreshed"* && "$out" == *"overlay-new"* \
                        && "$out" == *"license=unknown"* ]]; then
    ok "catalog CLI: overlay replaces same-id entries, appends new ones, marks the category"
  else
    bad "catalog CLI: overlay merge wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin AGENTY_TOOL_CATALOG="$CAT6/nothing.json" "$TOOLS_BIN" tools catalog 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"tool catalog overlay:"* && "$out" == *"overlay-new"* ]] \
     && [[ "$out" != *"tool catalog:"* ]]; then
    ok "catalog CLI: overlay-only browse works with no committed catalog"
  else
    bad "catalog CLI: overlay-only browse wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 4d) THE ACCEPTANCE CRITERION — the overlay feeds browsing only: a catalog
  # id is NOT a resolvable tool id; resolution stays tools.json → adapters.
  printf '{"categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}\n' > "$CAT6/home1/.config/agenty/tools.json"
  out="$(env -i HOME="$CAT6/home1" PATH=/usr/bin:/bin "$TOOLS_BIN" tools set design fixture-tool 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"unknown tool id 'fixture-tool'"* ]]; then
    ok "catalog CLI: overlay ids never resolve (set still validates against the adapters tree)"
  else
    bad "catalog CLI: overlay leaked into resolution (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 4e) refresh runs the collector into the overlay — args passed through,
  # success line states the browsing-only contract.
  out="$(env -i HOME="$CAT6/home2" PATH=/usr/bin:/bin AGENTY_COLLECT_TOOL_CATALOG="$CAT6/fake-collector" "$TOOLS_BIN" tools refresh --category design 2>&1)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"refreshed:"* && "$out" == *"never affects resolution"* \
                        && "$out" == *"ARGS: --out"* && "$out" == *"--category design"* ]] \
     && jq -e '.categories.browser == []' "$CAT6/home2/.config/agenty/tool-catalog.local.json" >/dev/null 2>&1; then
    ok "catalog CLI: refresh runs the collector into the overlay (--category passed through)"
  else
    bad "catalog CLI: refresh wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # 4f) a failing collector fails refresh cleanly and leaves the overlay alone.
  printf '{"generated":"2020-01-01","categories":{}}\n' > "$CAT6/home2/.config/agenty/tool-catalog.local.json"
  out="$(env -i HOME="$CAT6/home2" PATH=/usr/bin:/bin AGENTY_COLLECT_TOOL_CATALOG="$CAT6/fail-collector" "$TOOLS_BIN" tools refresh 2>&1)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"refresh failed"* ]] \
     && cmp -s "$CAT6/home2/.config/agenty/tool-catalog.local.json" <(printf '{"generated":"2020-01-01","categories":{}}\n'); then
    ok "catalog CLI: failing collector → refresh exit 1, overlay untouched"
  else
    bad "catalog CLI: failing-collector refresh wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
  fi
else
  skip "catalog CLI checks" "no Go toolchain / fixture binary"
fi
rm -rf "$CAT6"

echo "== skills catalog engine (LOCA-149) =="
# LOCA-149 (story LOCA-148, docs/PLAN-skills-catalog.md §2–3.1): the catalog
# engine the whole skills/workflows feature sits on — md format (optional
# frontmatter + plain-text body), user-catalog-first / shipped-seed-second
# lookup, extends chains with cycle detection, ordered skill attachment,
# Compose() and Validate(). The engine is pure (no tmux, no network) and
# lives in go/cmd/agenty/catalog_skills.go; the CLI (`agenty skills` /
# `agenty workflows`) lands in LOCA-153, so until then the suite pins the
# engine by running its named unit tests through the suite-shared GOCACHE.
# Red until the engine lands (TDD): with no engine the named tests do not
# exist — and "no tests to run" must NOT count as green, so the check
# requires a PASS line for every pinned test name. Not behind the
# watcher-suite skip flag (same convention as the LOCA-40 go-test section):
# one package, -run-filtered, warm GOCACHE — fast on the commit path.
# LOCA-166 (O1 of story LOCA-164) added TestSkillsCatalogToolsMetadata: the
# `tools:` frontmatter — parse, Validate() and compose-time validation
# against the effective categories + adapters ids, catalog ids refused.
# LOCA-167 (O2 of story LOCA-164) added TestSkillsCatalogStrictPointers:
# strict tool pointer injection — the pinned pointer shape, cross-entry
# dedupe, the placeholder-aware skip, the required-category warning path,
# and the section walker's labelled mirror (join invariant).
# LOCA-168 (O3 of story LOCA-164) added TestSkillsCatalogDeclaredTools:
# the engine's declared-tool-set face for spawn alignment (walk order,
# declaring entry, dedupe, the Compose error family) — the merge side is
# pinned in the "spawn MCP allowlist merge" section below.
if [[ -z "$SMOKE_GO" ]]; then
  skip "skills catalog engine" "no Go toolchain reachable"
else
  SKG_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSkillsCatalog' -count=1 -v ) >"$SKG_LOG" 2>&1; then
    skg_rc=0
  else
    skg_rc=1
  fi
  skg_fail=0
  if (( skg_rc != 0 )); then
    bad "skills catalog engine: go test failed — $(tail -5 "$SKG_LOG" | tr '\n' ';')"
    skg_fail=1
  fi
  for skg_tn in TestSkillsCatalogParseFrontmatter \
                TestSkillsCatalogComposeOrder \
                TestSkillsCatalogSkillInheritance \
                TestSkillsCatalogExtendsCycle \
                TestSkillsCatalogMissingReference \
                TestSkillsCatalogUserOverrideSeed \
                TestSkillsCatalogDeterminism \
                TestSkillsCatalogValidate \
                TestSkillsCatalogEnvDirs \
                TestSkillsCatalogToolsMetadata \
                TestSkillsCatalogStrictPointers \
                TestSkillsCatalogDeclaredTools; do
    if grep -q -- "--- PASS: $skg_tn" "$SKG_LOG"; then
      ok "skills catalog engine: $skg_tn"
    else
      bad "skills catalog engine: $skg_tn missing or not passing (red until the engine lands)"
      skg_fail=1
    fi
  done
  rm -f "$SKG_LOG"
  (( skg_fail == 0 )) && ok "skills catalog engine contract pinned (LOCA-149)"
fi

echo "== skills catalog seeds (LOCA-150/157) =="
# LOCA-150 (story LOCA-148, docs/PLAN-skills-catalog.md §3.2): the shipped
# seeds — templates/workflows/{single,worker,worker-resume,maintenance}.md
# and templates/skills/*.md — split the monolithic worker prompts into the
# catalog. LOCA-157 re-pinned the core contract (acceptance criterion 1)
# onto the RICH production lineage: Compose("worker") == the content of
# templates/prompt-pull.md and Compose("worker-resume") == the content of
# templates/prompt-continue.md, byte for byte — the files sessions received
# before LOCA-152. (LOCA-158 stopped seeding them to ~/.config/agenty/; the
# files stay in the repo as the frozen lineage anchors the contract pins.) (LOCA-150/156 had cut the seeds from the CONDENSED builtin
# fallbacks instead, so the compose path silently downgraded production
# spawns; the builtins stay the degraded last resort, not the oracle.) The
# worker workflows carry the session-intent paragraph as their base body and
# attach the category skills in template order; the spans partition each
# template losslessly, pinned by the Go tests. Pinned through the
# suite-shared GOCACHE like the engine section above; "no tests to run"
# must not count as green, so every test name needs a PASS line. Not behind
# the watcher-suite skip flag (one package, -run-filtered — fast on the
# commit path).
if [[ -z "$SMOKE_GO" ]]; then
  skip "skills catalog seeds" "no Go toolchain reachable"
else
  SCS_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSkillsSeeds' -count=1 -v ) >"$SCS_LOG" 2>&1; then
    scs_rc=0
  else
    scs_rc=1
  fi
  scs_fail=0
  if (( scs_rc != 0 )); then
    bad "skills catalog seeds: go test failed — $(tail -5 "$SCS_LOG" | tr '\n' ';')"
    scs_fail=1
  fi
  for scs_tn in TestSkillsSeedsByteIdentity \
                TestSkillsSeedsSingleEmpty \
                TestSkillsSeedsValidate \
                TestSkillsSeedsPartitionTemplates \
                TestSkillsSeedsWorkerAttachesSkills \
                TestSkillsSeedsAgentyMcpAwareness \
                TestSkillsSeedsQualityBaseline \
                TestSkillsSeedsWorkerTypeLinks \
                TestSkillsSeedsWorkerTypesShippedSet; do
    if grep -q -- "--- PASS: $scs_tn" "$SCS_LOG"; then
      ok "skills catalog seeds: $scs_tn"
    else
      bad "skills catalog seeds: $scs_tn missing or not passing (red until the seeds land)"
      scs_fail=1
    fi
  done
  rm -f "$SCS_LOG"
  (( scs_fail == 0 )) && ok "skills catalog seeds byte-identity + attachment contract pinned (LOCA-150/156/157)"
fi

echo "== skills catalog watcher integration (LOCA-152) =="
# LOCA-152 (story LOCA-148, docs/PLAN-skills-catalog.md §3.4): the spawn
# machinery points at the catalog — the rotation watcher composes the
# `worker` / `worker-resume` workflows at spawn (and the panel's steering
# reuses the same resolution), the composed text lands in the prompt file
# the spawn path already consumes, and the fallback chain is explicit:
# compose → builtin, one warning line to watch.log on fallback, an empty
# prompt never sent (LOCA-158: the legacy prompt-file hop is retired — the
# builtin is the only fallback). Custom watchers resolve
# PROMPT=workflow:<name> alongside PROMPT=<path>. The bash oracle is NOT
# touched, and the parity harnesses stay green because they never deploy the
# catalog — the Go runs there have no catalog directory reachable (test
# binary in a temp sandbox), so they go straight to the builtin prompt
# SILENT and their byte-compared watch.logs cannot drift. On a real machine the
# composed bytes equal the rich production templates (the legacy prompt
# files' content, LOCA-157), so the spawn is byte-faithful to what it sent
# before the catalog existed. Pinned
# through the suite-shared GOCACHE like the engine/seeds sections; "no
# tests to run" must not count as green. Not behind the watcher-suite skip
# flag (one package, -run-filtered — fast on the commit path). Red until
# the integration lands (TDD).
if [[ -z "$SMOKE_GO" ]]; then
  skip "skills catalog watcher integration" "no Go toolchain reachable"
else
  SCW_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestCatalogPrompt|TestCWWorkflowPrompt' -count=1 -v ) >"$SCW_LOG" 2>&1; then
    scw_rc=0
  else
    scw_rc=1
  fi
  scw_fail=0
  if (( scw_rc != 0 )); then
    bad "skills catalog watcher integration: go test failed — $(tail -5 "$SCW_LOG" | tr '\n' ';')"
    scw_fail=1
  fi
  for scw_tn in TestCatalogPromptComposeHit \
                TestCatalogPromptComposeErrorFallback \
                TestCatalogPromptEmptyComposeFallback \
                TestCatalogPromptNoCatalogSilent \
                TestCatalogPromptWorkerLookupFallback \
                TestCatalogPromptNeverEmpty \
                TestCWWorkflowPromptValidate \
                TestCWWorkflowPromptBytes; do
    if grep -q -- "--- PASS: $scw_tn" "$SCW_LOG"; then
      ok "skills catalog watcher integration: $scw_tn"
    else
      bad "skills catalog watcher integration: $scw_tn missing or not passing (red until the integration lands)"
      scw_fail=1
    fi
  done
  rm -f "$SCW_LOG"
  (( scw_fail == 0 )) && ok "skills catalog watcher integration pinned (LOCA-152)"
fi

echo "== worker-type registry (LOCA-214, LOCA-216) =="
# LOCA-214 (O1 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
# the worker-type registry — the catalog's third family. A worker type is a
# named kind of worker session declaring linked catalog workflows keyed by
# spawn mode (pull / resume / default); the rotation watcher resolves its
# spawn prompt through the registry instead of the retired
# workflowPromptPull/workflowPromptResume constants. Pinned here: the strict
# file format (an unknown key or mode, a duplicate mode, a `default` mixed
# with keyed modes or an empty binding is a parse error — a silently dropped
# key would rebind a spawn unnoticed), the catalog's lookup precedent (user
# override by identity, shipped seeds second, a miss naming where it looked),
# the resolution faces (exact mode wins, `default` answers any mode,
# Workflows returns the declaration-order deduped union) and the validate
# contract (a linked workflow that does not exist is a problem naming the
# offending file). LOCA-216 (O3) adds the terminal face — `agenty workers
# list|show` — pinned by TestWorkerTypesCLIList/CLIShow: the listing is
# complete and deterministic, the source badge makes a user entry visible,
# and a broken link is reported, never papered over. Behavior preservation rides the seeds section
# (TestSkillsSeedsWorkerTypeLinks + the byte-identity contract) and the two
# parity harnesses. Not behind the watcher-suite skip flag (one package,
# -run-filtered — fast on the commit path).
if [[ -z "$SMOKE_GO" ]]; then
  skip "worker-type registry" "no Go toolchain reachable"
else
  SWR_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestWorkerTypes' -count=1 -v ) >"$SWR_LOG" 2>&1; then
    swr_rc=0
  else
    swr_rc=1
  fi
  swr_fail=0
  if (( swr_rc != 0 )); then
    bad "worker-type registry: go test failed — $(tail -5 "$SWR_LOG" | tr '\n' ';')"
    swr_fail=1
  fi
  for swr_tn in TestWorkerTypesParse \
                TestWorkerTypesLookup \
                TestWorkerTypesResolution \
                TestWorkerTypesValidate \
                TestWorkerTypesEnvDirs \
                TestWorkerTypesCLIList \
                TestWorkerTypesCLIShow; do
    if grep -q -- "--- PASS: $swr_tn" "$SWR_LOG"; then
      ok "worker-type registry: $swr_tn"
    else
      bad "worker-type registry: $swr_tn missing or not passing (red until the registry lands)"
      swr_fail=1
    fi
  done
  rm -f "$SWR_LOG"
  (( swr_fail == 0 )) && ok "worker-type registry pinned (LOCA-214, LOCA-216)"
fi

echo "== skills catalog CLI (LOCA-153) =="
# LOCA-153 (story LOCA-148, docs/PLAN-skills-catalog.md §3.5): the terminal
# face of the catalog — `agenty workflows list|show|compose|new|delete|attach
# |detach` and `agenty skills list|show|new|delete|validate`, the Go-only
# subcommand precedent (the bash oracle and the parity harnesses never invoke
# them; design reference: doop canvas MgQy45lKWS frame "49 · Skills catalog —
# CLI"). Two halves, both hermetic:
#   A) the named Go tests (skills_cli_test.go) through the suite-shared
#      GOCACHE — the CLI cores (list rendering, compose, the copy-on-write
#      attach/detach with the seed byte-identity pin, new/delete with a stub
#      editor, validate) run against throwaway catalogs in t.TempDir();
#      "no tests to run" must not count as green, so every test name needs
#      a PASS line.
#   B) the real binary end to end: a COPY of the tools-section fixture
#      binary under its own sandbox dir (so the exe-relative seed lookup
#      resolves to fixtures this section owns and no other section's runs
#      can see a catalog directory appear), env -i with the user catalog
#      dirs overridden — usage text, the list table, compose, the attach
#      overlay with the seed pinned byte-identical by hash, the unknown-name
#      config error and validate's missing-reference/cycle report.
# Not behind the watcher-suite skip flag (same convention as the engine/
# seeds/agents sections — one package, -run-filtered, warm GOCACHE: fast on
# the commit path). Red until the CLI lands (TDD).
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "skills catalog CLI" "no Go toolchain reachable"
else
  SCL_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSkillsCli' -count=1 -v ) >"$SCL_LOG" 2>&1; then
    scl_rc=0
  else
    scl_rc=1
  fi
  scl_fail=0
  if (( scl_rc != 0 )); then
    bad "skills catalog CLI: go test failed — $(tail -5 "$SCL_LOG" | tr '\n' ';')"
    scl_fail=1
  fi
  for scl_tn in TestSkillsCliUsage \
                TestSkillsCliListRenders \
                TestSkillsCliShowCompose \
                TestSkillsCliAttachOverlaySeedUntouched \
                TestSkillsCliDetach \
                TestSkillsCliNewDelete \
                TestSkillsCliValidateText \
                TestSkillsCliShowToolsLine; do
    if grep -q -- "--- PASS: $scl_tn" "$SCL_LOG"; then
      ok "skills catalog CLI: $scl_tn"
    else
      bad "skills catalog CLI: $scl_tn missing or not passing (red until the CLI lands)"
      scl_fail=1
    fi
  done
  rm -f "$SCL_LOG"

  # B) end-to-end against a copy of the fixture binary in its own sandbox
  # dir: <exe>/../share/agenty resolves to the seeds laid down here.
  CATCLI_HOME="$TMPHOME5/cat-cli"
  CATSEEDS="$CATCLI_HOME/share/agenty"
  CATUSERW="$CATCLI_HOME/user/workflows"
  CATUSERS="$CATCLI_HOME/user/skills"
  mkdir -p "$CATCLI_HOME/bin" "$CATSEEDS/workflows" "$CATSEEDS/skills" \
           "$CATUSERW" "$CATUSERS"
  cp "$TOOLS_BIN" "$CATCLI_HOME/bin/agenty"
  printf -- '---\nname: worker\ndescription: Task-rotation worker\nskills:\n  - board-workflow\n  - git-flow\n---\n\nWORKER BASE BODY\n' \
    > "$CATSEEDS/workflows/worker.md"
  printf -- '---\nname: single\ndescription: Interactive single session\n---\n' \
    > "$CATSEEDS/workflows/single.md"
  printf -- '---\nname: board-workflow\ndescription: Board rules\n---\n\nBOARD RULES\n' \
    > "$CATSEEDS/skills/board-workflow.md"
  printf -- '---\nname: git-flow\ndescription: Git rules\n---\n\nGIT RULES\n' \
    > "$CATSEEDS/skills/git-flow.md"
  printf -- '---\nname: release-notes\ndescription: Release notes rules\n---\n\nRELEASE RULES\n' \
    > "$CATSEEDS/skills/release-notes.md"
  # A user workflow extending the shipped one — inherits its skill list.
  printf -- '---\nname: review-session\nextends: worker\ndescription: Review session\n---\n\nREVIEW BASE BODY\n' \
    > "$CATUSERW/review-session.md"
  # Stub tmux (the agents-section pattern): has-session says "not alive",
  # everything else succeeds — so the pre-implementation (red) fall-through
  # into wrapperMain can never start a real tmux server in this sandbox.
  printf '#!/bin/sh\ncase "$1" in has-session) exit 1;; *) exit 0;; esac\n' > "$CATCLI_HOME/bin/tmux"
  chmod +x "$CATCLI_HOME/bin/tmux"
  # ccrun: the CLI under env -i — the user catalog dirs are the section's
  # own; stub tmux + MCP off + an unreachable URL keep the fall-through
  # (into wrapperMain) inert in the red state, same as the agents section.
  ccrun() { env -i HOME="$CATCLI_HOME" PATH="$CATCLI_HOME/bin:/usr/bin:/bin" \
               AGENTY_WORKFLOWS_DIR="$CATUSERW" AGENTY_SKILLS_DIR="$CATUSERS" \
               AGENTY_MCP=off AGENTY_VLLM_URL="http://127.0.0.1:1" \
               "$CATCLI_HOME/bin/agenty" "$@" 2>&1; }

  # 1) usage: both families list their verbs and point at the sibling.
  out="$(ccrun workflows)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"<list|show|compose|new|delete|attach|detach|export|import>"* \
                        && "$out" == *"agenty skills"* ]]; then
    ok "skills catalog CLI: workflows usage lists every verb + the sibling"
  else
    bad "skills catalog CLI: workflows usage — got rc=$rc: $(printf '%s' "$out" | head -3 | tr '\n' ';')"
  fi
  out="$(ccrun skills)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"<list|show|new|delete|validate|export|import>"* \
                        && "$out" == *"agenty workflows"* ]]; then
    ok "skills catalog CLI: skills usage lists every verb + the sibling"
  else
    bad "skills catalog CLI: skills usage — got rc=$rc: $(printf '%s' "$out" | head -3 | tr '\n' ';')"
  fi
  out="$(ccrun workflows frobnicate)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"usage:"* ]]; then
    ok "skills catalog CLI: an unknown verb is a usage error"
  else
    bad "skills catalog CLI: unknown verb — got rc=$rc: $(printf '%s' "$out" | head -2 | tr '\n' ';')"
  fi

  # 2) list: shipped and user rows, the extends chain and the skill counts.
  out="$(ccrun workflows list)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"worker"* && "$out" == *"shipped"* \
                        && "$out" == *"review-session"* && "$out" == *"user"* \
                        && "$out" == *"single"* ]] \
     && printf '%s' "$out" | grep -q "review-session.*user.*worker" \
     && printf '%s' "$out" | grep -q "^worker .*shipped.* 2 " \
     && printf '%s' "$out" | grep -q "^single .*shipped.* 0 "; then
    ok "skills catalog CLI: workflows list shows source, extends chain and counts"
  else
    bad "skills catalog CLI: workflows list — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  out="$(ccrun skills list)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"board-workflow"* && "$out" == *"release-notes"* \
                        && "$out" == *"shipped"* ]]; then
    ok "skills catalog CLI: skills list shows the shipped catalog"
  else
    bad "skills catalog CLI: skills list — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 3) compose: the resolved prompt + the char count.
  out="$(ccrun workflows compose worker)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"WORKER BASE BODY"* && "$out" == *"BOARD RULES"* \
                        && "$out" == *"GIT RULES"* && "$out" == *"chars"* ]]; then
    ok "skills catalog CLI: compose prints the resolved prompt + char count"
  else
    bad "skills catalog CLI: compose — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 4) an unknown name is a config error naming the file (the lookup paths).
  out="$(ccrun workflows show nope)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"not found"* && "$out" == *"nope.md"* ]]; then
    ok "skills catalog CLI: an unknown name errors naming the looked-in files"
  else
    bad "skills catalog CLI: unknown name — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 5) attach on a SHIPPED workflow: the user overlay appears, the seed stays
  #    byte-identical (hashed before and after), the report says so.
  seed_before="$(sha256sum "$CATSEEDS/workflows/worker.md" | cut -d' ' -f1)"
  out="$(ccrun workflows attach worker release-notes)"; rc=$?
  seed_after="$(sha256sum "$CATSEEDS/workflows/worker.md" | cut -d' ' -f1)"
  if (( rc == 0 )) && [[ "$out" == *"user overlay"* && "$out" == *"shipped seed untouched"* ]] \
     && [[ -f "$CATUSERW/worker.md" ]] && [[ "$seed_before" == "$seed_after" ]] \
     && grep -q "release-notes" "$CATUSERW/worker.md" \
     && grep -q "board-workflow" "$CATUSERW/worker.md"; then
    ok "skills catalog CLI: attach creates the overlay, seed byte-identical"
  else
    bad "skills catalog CLI: attach — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  # attach an unknown skill: a config error naming it, nothing written.
  out="$(ccrun workflows attach worker ghost-skill)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"not found"* ]]; then
    ok "skills catalog CLI: attach refuses an unknown skill"
  else
    bad "skills catalog CLI: attach unknown skill — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  # 6) validate: missing references and cycles, each naming the offending
  #    file; a clean catalog is an ok line with exit 0.
  printf -- '---\nname: wf-miss\nextends: ghost\n---\n\nBROKEN\n' > "$CATUSERW/wf-miss.md"
  printf -- '---\nname: loop-a\nextends: loop-b\n---\n\nA\n' > "$CATUSERS/loop-a.md"
  printf -- '---\nname: loop-b\nextends: loop-a\n---\n\nB\n' > "$CATUSERS/loop-b.md"
  out="$(ccrun skills validate)"; rc=$?
  if (( rc == 1 )) && [[ "$out" == *"wf-miss.md"* && "$out" == *"not found"* \
                        && "$out" == *"loop-a.md"* && "$out" == *"cycle"* ]]; then
    ok "skills catalog CLI: validate reports missing refs + cycles, naming files"
  else
    bad "skills catalog CLI: validate broken — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi
  rm -f "$CATUSERW/wf-miss.md" "$CATUSERS/loop-a.md" "$CATUSERS/loop-b.md"
  out="$(ccrun skills validate)"; rc=$?
  if (( rc == 0 )) && [[ "$out" == *"ok"* ]]; then
    ok "skills catalog CLI: validate is ok on a clean catalog"
  else
    bad "skills catalog CLI: validate clean — got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
  fi

  (( scl_fail == 0 )) && ok "skills catalog CLI pinned (LOCA-153)"
fi

echo "== context digest (LOCA-190) =="
# LOCA-190 (docs/PLAN-context-aware-scans.md §4): the framework keeps a
# per-project context digest — the bounded board+git history summary worker
# sessions read before adopting, so they neither repeat done work nor repeat
# past mistakes. Three faces are pinned here:
#   1) the CLI (`agenty context <dir>` over a throwaway git repo): --path,
#      the default print, --quiet, --force and the flag-refusal exit codes,
#      all under a throwaway HOME (the digest lands in that HOME's state
#      dir — never the live one); the board degrades to its "no board
#      mapping" note there, which is itself the hermeticity proof.
#   2) the delivery: the project-context skill is attached to BOTH worker
#      workflows, the skill seed exists, and both frozen anchors
#      (prompt-pull.md / prompt-continue.md) carry the mirrored paragraph —
#      the byte-identity compose==anchor contract is pinned by the seeds
#      section's Go tests; the attachment list by TestSkillsSeeds*.
#   3) the config face: the WATCH_CONTEXT keys are documented in
#      templates/watch.conf.example and the MAINT_CONTEXT keys in the
#      maintenance conf template.
# The builder's semantics (sections, ordering, comment window, 8 KB cap,
# TTL, kill switch) are the package's own unit tests, run here through the
# suite-shared GOCACHE like the engine/seeds sections; "no tests to run"
# must not count as green, so every test name needs a PASS line. Not behind
# the watcher-suite skip flag (one package, -run-filtered — fast on the
# commit path). Red until the digest lands (TDD).
if [[ -z "$SMOKE_GO" ]]; then
  skip "context digest" "no Go toolchain reachable"
else
  ctxd_fail=0
  ctxd_log="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -count=1 -v \
           -run 'TestContext|TestFlattenBlockNote|TestCapContextDigest|TestBuildContextDigest|TestRefreshContextDigest' ) >"$ctxd_log" 2>&1; then
    ctxd_rc=0
  else
    ctxd_rc=1
  fi
  if (( ctxd_rc != 0 )); then
    bad "context digest: go test failed — $(tail -5 "$ctxd_log" | tr '\n' ';')"
    ctxd_fail=1
  fi
  for ctxd_tn in TestContextSlug TestContextPath TestContextStale \
                 TestFlattenBlockNote TestCapContextDigest \
                 TestBuildContextDigestFull TestBuildContextDigestCommentTruncation \
                 TestBuildContextDigestBootstrap TestBuildContextDigestDegraded \
                 TestRefreshContextDigest; do
    if grep -q -- "--- PASS: $ctxd_tn" "$ctxd_log"; then
      ok "context digest: $ctxd_tn"
    else
      bad "context digest: $ctxd_tn missing or not passing (red until the digest lands)"
      ctxd_fail=1
    fi
  done
  rm -f "$ctxd_log"

  # -- 1) the CLI face, over a throwaway git repo and a throwaway HOME ------
  smoke_sandbox ctxd_home; smoke_sandbox ctxd_repo; smoke_sandbox ctxd_binhome
  ctxd_bin="$ctxd_binhome/agenty"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" build -o "$ctxd_bin" ./cmd/agenty ) >"$ctxd_binhome/build.log" 2>&1; then
    git_fx -C "$ctxd_repo" init -q -b main
    printf '9.9.9\n' > "$ctxd_repo/VERSION"
    printf 'seed\n' > "$ctxd_repo/README.md"
    git_fx -C "$ctxd_repo" add -A
    git_fx -C "$ctxd_repo" -c user.email=s@t -c user.name=s \
      commit -qm "chore: digest smoke fixture" >/dev/null 2>&1
    ctxd_slug="$(sed 's|[/.]|-|g' <<<"$ctxd_repo")"
    ctxd_path="$ctxd_home/.local/state/agenty/context/$ctxd_slug.md"
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo" --path)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == "$ctxd_path" ]] && [[ -f "$ctxd_path" ]]; then
      ok "context digest CLI: --path prints and builds the digest at the slug path"
    else
      bad "context digest CLI: --path broken — rc=$rc out='$out' file=$([[ -f "$ctxd_path" ]] && echo yes || echo no)"
      ctxd_fail=1
    fi
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo")"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"# Project context"* ]] \
       && [[ "$out" == *"version: 9.9.9"* ]] \
       && [[ "$out" == *"chore: digest smoke fixture"* ]] \
       && [[ "$out" == *"no board mapping"* ]]; then
      ok "context digest CLI: the default print carries header, git half and the degraded board note"
    else
      bad "context digest CLI: default print broken — rc=$rc: $(printf '%s' "$out" | head -3 | tr '\n' ';')"
      ctxd_fail=1
    fi
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo" --quiet)"; rc=$?
    if (( rc == 0 )) && [[ -z "$out" ]]; then
      ok "context digest CLI: --quiet prints nothing"
    else
      bad "context digest CLI: --quiet printed: '$out'"
      ctxd_fail=1
    fi
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo" --force)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"# Project context"* ]]; then
      ok "context digest CLI: --force rebuilds and prints"
    else
      bad "context digest CLI: --force broken — rc=$rc"
      ctxd_fail=1
    fi
    HOME="$ctxd_home" "$ctxd_bin" context --bogus >/dev/null 2>&1; rc=$?
    if (( rc == 2 )); then
      ok "context digest CLI: an unknown flag refuses with exit 2"
    else
      bad "context digest CLI: unknown flag exit=$rc, want 2"
      ctxd_fail=1
    fi
    # LOCA-279: the bootstrap-state line — a fixture state file in the
    # throwaway HOME's bootstrap dir (the location `agenty bootstrap scan`
    # writes) renders the digest's Bootstrap section: stack, verdict, open
    # gaps. Removing it again must remove the section — the digest never
    # grows one out of thin air (the builder's own unit test pins both
    # directions plus the corrupt-JSON degrade).
    bs_dir="$ctxd_home/.local/state/agenty/bootstrap"
    mkdir -p "$bs_dir"
    printf '{"project":"%s","stack":"shell","verdict":"gaps","gaps":[{"prereq":"gate","label":"Gate command wired","status":"absent","evidence":"no test or smoke script found"}],"filed_tasks":[],"analyzed_at":"2027-01-01T05:00:12Z"}' \
      "$ctxd_repo" > "$bs_dir/$ctxd_slug.json"
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo" --force)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"## Bootstrap"* ]] \
       && [[ "$out" == *"stack: shell — verdict: gaps"* ]] \
       && [[ "$out" == *"gate (absent)"* ]]; then
      ok "context digest CLI: the bootstrap state file renders the Bootstrap section"
    else
      bad "context digest CLI: bootstrap line broken — rc=$rc: $(printf '%s' "$out" | grep -A1 '## Bootstrap' | tr '\n' ';')"
      ctxd_fail=1
    fi
    rm -rf "$bs_dir"
    out="$(HOME="$ctxd_home" "$ctxd_bin" context "$ctxd_repo" --force)"; rc=$?
    if (( rc == 0 )) && [[ "$out" != *"## Bootstrap"* ]]; then
      ok "context digest CLI: no bootstrap state file → no Bootstrap section"
    else
      bad "context digest CLI: Bootstrap section leaked without a state file"
      ctxd_fail=1
    fi
  else
    bad "context digest CLI: binary build failed — $(tail -3 "$ctxd_binhome/build.log" | tr '\n' ';')"
    ctxd_fail=1
  fi
  rm -rf "$ctxd_home" "$ctxd_repo" "$ctxd_binhome"

  # -- 2) the delivery: skill attached to both workflows, anchors mirrored --
  if [[ ! -f "$ROOT/templates/skills/project-context.md" ]]; then
    bad "context digest delivery: templates/skills/project-context.md missing"
    ctxd_fail=1
  elif ! grep -q '^name: project-context' "$ROOT/templates/skills/project-context.md"; then
    bad "context digest delivery: the skill seed's frontmatter name is not project-context"
    ctxd_fail=1
  else
    ok "context digest delivery: the project-context skill seed exists"
  fi
  for ctxd_wf in worker worker-resume; do
    if grep -q '^- project-context$' "$ROOT/templates/workflows/$ctxd_wf.md"; then
      ok "context digest delivery: $ctxd_wf attaches project-context"
    else
      bad "context digest delivery: $ctxd_wf does not attach project-context"
      ctxd_fail=1
    fi
  done
  for ctxd_anchor in prompt-pull prompt-continue; do
    if grep -q 'PROJECT CONTEXT — the framework keeps a per-project' "$ROOT/templates/$ctxd_anchor.md"; then
      ok "context digest delivery: the $ctxd_anchor anchor carries the mirrored paragraph"
    else
      bad "context digest delivery: $ctxd_anchor anchor lacks the mirrored paragraph"
      ctxd_fail=1
    fi
  done

  # -- 3) the config face ----------------------------------------------------
  if grep -qE '(^|[[:space:]]|#)WATCH_CONTEXT([[:space:]]*=[[:space:]]*|$)' "$ROOT/templates/watch.conf.example" \
     && grep -q 'WATCH_CONTEXT_TTL_MINUTES' "$ROOT/templates/watch.conf.example"; then
    ok "context digest config: watch.conf.example documents both WATCH_CONTEXT keys"
  else
    bad "context digest config: watch.conf.example lacks the WATCH_CONTEXT keys"
    ctxd_fail=1
  fi
  if grep -q 'MAINT_CONTEXT' "$ROOT/watchers/maintenance/maintenance.conf"; then
    ok "context digest config: maintenance.conf documents the MAINT_CONTEXT keys"
  else
    bad "context digest config: maintenance.conf lacks the MAINT_CONTEXT keys"
    ctxd_fail=1
  fi

  (( ctxd_fail == 0 )) && ok "context digest pinned end to end (LOCA-190)"
fi

echo "== bootstrap analysis (LOCA-277) =="
# LOCA-277 (O1 of story LOCA-273, docs/PLAN-bootstrap-autosetup.md §4.1): the
# bootstrap analysis core — `agenty bootstrap <dir>` detects a project's stack
# from its manifests (gradle / npm / go / pip / shell / unknown, with a fixed
# precedence), runs the stack's baseline prerequisite checklist, and answers
# each prerequisite present / absent / present-but-not-enforced, with an honest
# verdict (baseline-met / gaps / gate-less / unknown). Pinned here: the stack
# detection and its precedence, the per-stack gap sets, the gate-less honest
# verdict for the linux-phone shape (a profile that invents a gate the project
# cannot run is worse than an honest verdict — §2.1), the shellcheck probe that
# refuses to count `# shellcheck disable=` comments or prose as a setup, the
# present-but-not-enforced vs absent distinction (filed tasks must be able to
# say "wire it into the gate" vs "install it"), the idempotent state file, the
# CLI report + --json face, and the six baseline profiles (templates/
# baselines/<stack>.md — the policy text LOCA-278's filing reads, deployed
# beside the adapters). Not behind the watcher-suite skip flag (one package,
# -run-filtered — fast on the commit path). Red until the analysis lands.
if [[ -z "$SMOKE_GO" ]]; then
  skip "bootstrap analysis" "no Go toolchain reachable"
else
  bs_fail=0
  bs_log="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestBootstrap' -count=1 -v ) >"$bs_log" 2>&1; then
    bs_rc=0
  else
    bs_rc=1
  fi
  if (( bs_rc != 0 )); then
    bad "bootstrap analysis: go test failed — $(tail -5 "$bs_log" | tr '\n' ';')"
    bs_fail=1
  fi
  # LOCA-278 adds the scan pass, its filing and the status faces to the same
  # -run 'TestBootstrap' filter — their names join the pinned list below.
  for bs_tn in TestBootstrapDetectStack \
                TestBootstrapDetectStackPrecedence \
                TestBootstrapAnalyzeGradle \
                TestBootstrapAnalyzeNpm \
                TestBootstrapAnalyzeGo \
                TestBootstrapAnalyzePip \
                TestBootstrapAnalyzeShellGateLess \
                TestBootstrapShellcheckHonesty \
                TestBootstrapAnalyzeUnknown \
                TestBootstrapGradleCompleteBaselineMet \
                TestBootstrapNotEnforcedVsAbsent \
                TestBootstrapStateIdempotent \
                TestBootstrapCLIReport \
                TestBootstrapResolveDir \
                TestBootstrapScanConfDefaults \
                TestBootstrapScanConfParse \
                TestBootstrapFileGapsCreatesSprintWhenMissing \
                TestBootstrapFileGapsDependencyOrder \
                TestBootstrapFileGapsDedupeOpenTask \
                TestBootstrapFileGapsReFilesAfterClose \
                TestBootstrapFileGapsLegacySprintAlias \
                TestBootstrapFileGapsBoardReadFailureDegrades \
                TestBootstrapFileGapsCarriesPolicyAndEvidence \
                TestBootstrapScanPassFilesAndRecordsState \
                TestBootstrapScanPassSkipsFreshProject \
                TestBootstrapScanPassReanalyzesStaleProject \
                TestBootstrapScanPassDegradesPerProject \
                TestBootstrapScanPassUnmappedProjectIsSkipped \
                TestBootstrapStatusRowsFromState \
                TestBootstrapStatusRender \
                TestBootstrapStatusRenderEmpty \
                TestBootstrapTryPassLock \
                TestBootstrapScanTimerWiring \
                TestBootstrapDescTextShapes \
                TestBootstrapDescBlocksSkipsEmptyLines \
                TestBootstrapProfileSection \
                TestBootstrapScanCLI \
                TestBootstrapHelpMentionsNewFaces; do
    if grep -q -- "--- PASS: $bs_tn" "$bs_log"; then
      ok "bootstrap analysis: $bs_tn"
    else
      bad "bootstrap analysis: $bs_tn missing or not passing (red until the analysis lands)"
      bs_fail=1
    fi
  done
  rm -f "$bs_log"
  # The baseline profiles exist and carry the per-stack policy text — the
  # filing pass (LOCA-278) reads them, so a missing profile is a defect.
  for bs_pf in gradle npm go pip shell unknown; do
    if [[ -s "$ROOT/templates/baselines/$bs_pf.md" ]]; then
      ok "bootstrap analysis: baseline profile $bs_pf.md present"
    else
      bad "bootstrap analysis: templates/baselines/$bs_pf.md missing or empty"
      bs_fail=1
    fi
  done
  (( bs_fail == 0 )) && ok "bootstrap analysis pinned end to end (LOCA-277)"
fi

echo "== spawn MCP allowlist merge (LOCA-168) =="
# LOCA-168 (O3 of story LOCA-164, docs/PLAN-skills-tools-alignment.md §3.3):
# spawn alignment — the declared servers merge into the effective MCP config
# BEFORE the lean write, so the derived lean config carries the servers the
# rotation workflows declare but the allowlist lacks (definitions copied from
# the agent's MCP-server registration file); a declared server registered
# nowhere warns exactly once and the spawn proceeds; `agenty tools check`
# annotates each resolved tool with the declaring entries. Pinned here on
# fixture configs only (throwaway HOME, fixture allowlist, fixture catalog):
# the merge / warning / lean paths, the no-adds lean write's byte identity
# (the parity harnesses' frozen path), the top-level (no mcpServers wrapper)
# target selection, the silent-legacy skip with no catalog deployed, and the
# tools-check annotation data. Plus the oracle-side invariant: the
# alignment is Go-only (the LOCA-152 precedent) — the bash oracle files carry
# no merge code. Red until the merge lands (TDD). Same gate block as the
# engine section — one package, -run-filtered, warm GOCACHE: fast on the
# commit path.
if [[ -z "$SMOKE_GO" ]]; then
  skip "spawn MCP allowlist merge" "no Go toolchain reachable"
else
  SCM_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSpawnMcpMerge|TestToolsCheckDeclared' -count=1 -v ) >"$SCM_LOG" 2>&1; then
    scm_rc=0
  else
    scm_rc=1
  fi
  scm_fail=0
  if (( scm_rc != 0 )); then
    bad "spawn MCP allowlist merge: go test failed — $(tail -5 "$SCM_LOG" | tr '\n' ';')"
    scm_fail=1
  fi
  for scm_tn in TestSpawnMcpMergeCarriesDeclaredServers \
                TestSpawnMcpMergeWarnsAbsentServer \
                TestSpawnMcpMergeSkippedWithoutCatalog \
                TestSpawnMcpMergeNoDeclarations \
                TestSpawnMcpMergeLeanByteIdentity \
                TestSpawnMcpMergeTopLevelServers \
                TestToolsCheckDeclaredAnnotations; do
    if grep -q -- "--- PASS: $scm_tn" "$SCM_LOG"; then
      ok "spawn MCP allowlist merge: $scm_tn"
    else
      bad "spawn MCP allowlist merge: $scm_tn missing or not passing (red until the merge lands)"
      scm_fail=1
    fi
  done
  rm -f "$SCM_LOG"
  # The oracle-side invariant: the bash oracle is the parity harness's frozen
  # reference, not the product — alignment code must not leak into it.
  if grep -q "mergeDeclaredServers\|DeclaredTools\|declared tool server" \
       bin/agenty watchers/task-rotation/watch.sh; then
    bad "spawn MCP allowlist merge: alignment code leaked into the bash oracle"
    scm_fail=1
  fi
  (( scm_fail == 0 )) && ok "spawn MCP allowlist merge pinned (LOCA-168)"
fi

echo "== MCP health pass (LOCA-257) =="
# LOCA-257: a declared MCP server that cannot start fails silently today —
# the session loses its tools and the only trace is a connection note no user
# ever sees (the real example: the unlimited_svg entry pointing at a gone
# server path since 2026-12-13). The spawn-time health pass checks every
# server the effective MCP config declares — stdio: command exists + a bounded
# initialize handshake; http: the endpoint answers — flags each failure to the
# user (server, reason, where to fix it) on the start surface and in the
# audit findings store (area mcp), and reports the registrations
# --strict-mcp-config hides from the session. NOTIFY, NEVER FAIL: no check
# aborts the spawn. Pinned here on fixture configs and fixture servers only
# (throwaway HOME, throwaway scripts, 127.0.0.1 endpoints — no network, no
# live daemon): the missing-command and failed-handshake detections, the
# unreachable- and answering-endpoint cases, the malformed entry, the hidden
# registration scan across the three scopes, the store's one-open-finding
# dedupe, the --status carrier and the start-surface banner. Plus the
# oracle-side invariant (the LOCA-168 precedent): the health pass is Go-only —
# the bash oracle files carry no health code. Red until the pass lands (TDD).
# Same gate block as the LOCA-168 section — one package, -run-filtered, warm
# GOCACHE: fast on the commit path.
if [[ -z "$SMOKE_GO" ]]; then
  skip "MCP health pass" "no Go toolchain reachable"
else
  MCPH_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestMcpHealth' -count=1 -v ) >"$MCPH_LOG" 2>&1; then
    mcp_h_go_rc=0
  else
    mcp_h_go_rc=1
  fi
  mcp_h_fail=0
  if (( mcp_h_go_rc != 0 )); then
    bad "MCP health pass: go test failed — $(tail -5 "$MCPH_LOG" | tr '\n' ';')"
    mcp_h_fail=1
  fi
  for mcp_h_tn in TestMcpHealthStdioMissingCommand \
                   TestMcpHealthStdioHandshake \
                   TestMcpHealthHTTP \
                   TestMcpHealthMalformedEntry \
                   TestMcpHealthHiddenRegistrations \
                   TestMcpHealthFindingStore \
                   TestMcpHealthStatusLine \
                   TestMcpHealthBannerText \
                   TestMcpHealthKnobs; do
    if grep -q -- "--- PASS: $mcp_h_tn" "$MCPH_LOG"; then
      ok "MCP health pass: $mcp_h_tn"
    else
      bad "MCP health pass: $mcp_h_tn missing or not passing (red until the pass lands)"
      mcp_h_fail=1
    fi
  done
  rm -f "$MCPH_LOG"
  # The oracle-side invariant: the health pass is Go-only (the LOCA-168
  # precedent) — its code must not leak into the bash oracle.
  if grep -q "mcpHealth\|MCP health\|initialize handshake" \
       bin/agenty watchers/task-rotation/watch.sh; then
    bad "MCP health pass: health code leaked into the bash oracle"
    mcp_h_fail=1
  fi
  (( mcp_h_fail == 0 )) && ok "MCP health pass pinned (LOCA-257)"
fi

echo "== agenty MCP server core (LOCA-191) =="
# LOCA-191 (O1 of story LOCA-189, docs/PLAN-mcp-server.md §2/§4): the
# protocol foundation of the agenty MCP server — `agenty mcp` serves
# line-delimited JSON-RPC 2.0 on stdio (initialize with version negotiation,
# notifications/initialized, tools/list, tools/call, ping), stdlib only.
# The error contract is pinned in both shapes: a malformed request gets a
# spec-shaped JSON-RPC error; a failing or unknown tool gets a successful
# response carrying isError: true — never a protocol error, never a stack
# trace. Pinned against a synthetic IN-PROCESS client (throwaway registries,
# no daemon, no network) plus a CLI-level run of the built binary: --help
# renders its own usage, an unknown flag dies non-zero, and a real handshake
# completes over a pipe (the notification gains no response). The
# dependency-free invariant rides the same check: go.mod carries no require
# block, and the test run below is GOPROXY=off — a new module dependency
# would fail the build here. Not behind the watcher-suite skip flag (same
# convention as the skills-catalog go-test sections): one package,
# -run-filtered, warm GOCACHE — fast on the commit path. Red until the core
# lands (TDD): with no mcp_server.go the named tests do not exist.
#
# LOCA-192 grew the surface onto the same machinery: the six
# observability/catalog-read tools (mcp_tools_obs.go) are pinned by the
# TestMCPTool* names below and by the handshake's tools/list check — the
# served registry is no longer empty, and the pin list grows with each
# story outcome that lands a tool.
#
# LOCA-193 grew it again: the seven flow-authoring tools
# (mcp_tools_flows.go — flows_list/show/save/delete/compile/export and
# workflows_new) join the pin list and the handshake's served-tools
# check; the authoring round trip (save → show → compile → land) is pinned
# by TestMCPToolFlowAuthoringRoundTrip over hermetic fixtures.
if [[ -z "$SMOKE_GO" ]]; then
  skip "agenty MCP server core" "no Go toolchain reachable"
else
  MCP191_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestMCP' -count=1 -v ) >"$MCP191_LOG" 2>&1; then
    mcp191_go_rc=0
  else
    mcp191_go_rc=1
  fi
  mcp191_fail=0
  if (( mcp191_go_rc != 0 )); then
    bad "agenty MCP server core: go test failed — $(tail -5 "$MCP191_LOG" | tr '\n' ';')"
    mcp191_fail=1
  fi
  for mcp191_tn in TestMCPServerInitializeHandshake \
                   TestMCPServerProtocolVersionNegotiation \
                   TestMCPServerUnknownTool \
                   TestMCPServerToolHandlerError \
                   TestMCPServerToolPanicRecovered \
                   TestMCPServerMalformedRequests \
                   TestMCPServerToolsCallInvalidParams \
                   TestMCPServerEmptyRegistryListsEmpty \
                   TestMCPRegistryContract \
                   TestMCPToolStatusActive \
                   TestMCPToolStatusPaused \
                   TestMCPToolStatusDaemonRunning \
                   TestMCPToolStatusUnusableStateDir \
                   TestMCPToolSkillsListOrigins \
                   TestMCPToolSkillsShow \
                   TestMCPToolWorkflowsList \
                   TestMCPToolWorkflowsShow \
                   TestMCPToolWorkflowsCompose \
                   TestMCPToolFlowsList \
                   TestMCPToolFlowsShow \
                   TestMCPToolFlowsSave \
                   TestMCPToolFlowsSaveInvalid \
                   TestMCPToolFlowsDelete \
                   TestMCPToolFlowsCompile \
                   TestMCPToolFlowsExport \
                   TestMCPToolWorkflowsNew \
                   TestMCPToolFlowAuthoringRoundTrip \
                   TestMCPToolRegistrySurface; do
    if grep -q -- "--- PASS: $mcp191_tn" "$MCP191_LOG"; then
      ok "agenty MCP server core: $mcp191_tn"
    else
      bad "agenty MCP server core: $mcp191_tn missing or not passing (red until the core lands)"
      mcp191_fail=1
    fi
  done
  rm -f "$MCP191_LOG"
  # The dependency-free invariant: go.mod stays module+go directives only.
  if grep -q '^require' "$ROOT/go/go.mod"; then
    bad "agenty MCP server core: go.mod gained a require block (stdlib-only rule)"
    mcp191_fail=1
  fi
  # CLI level against the built binary: its own help, the unknown-flag
  # refusal, and a real handshake over a pipe (parity world: env -i,
  # throwaway HOME, no real config).
  smoke_sandbox MCP191_SB
  if ! ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
           "$SMOKE_GO" build -o "$MCP191_SB/agenty" ./cmd/agenty ) >"$MCP191_SB/build.log" 2>&1; then
    bad "agenty MCP server core: go build failed — $(sed -n '1,5p' "$MCP191_SB/build.log" | tr '\n' ';')"
    mcp191_fail=1
  else
    if "$MCP191_SB/agenty" mcp --help >"$MCP191_SB/help.log" 2>&1 && grep -qF "usage: agenty mcp" "$MCP191_SB/help.log"; then
      ok "agenty MCP server core: --help renders its own usage"
    else
      bad "agenty MCP server core: --help missing its own usage"
      mcp191_fail=1
    fi
    if "$MCP191_SB/agenty" mcp --bogus >"$MCP191_SB/bogus.log" 2>&1; then
      bad "agenty MCP server core: unknown flag exited 0"
      mcp191_fail=1
    elif ! grep -qF "unknown option" "$MCP191_SB/bogus.log"; then
      bad "agenty MCP server core: unknown flag gave no readable refusal"
      mcp191_fail=1
    else
      ok "agenty MCP server core: unknown flag refused readably"
    fi
    printf '%s\n' \
      '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}' \
      '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
      '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
      '{"jsonrpc":"2.0","id":3,"method":"ping"}' \
      | env -i HOME="$MCP191_SB/home" PATH="/usr/bin:/bin" "$MCP191_SB/agenty" mcp \
        >"$MCP191_SB/handshake.log" 2>&1
    mcp191_hs_rc=$?
    if (( mcp191_hs_rc != 0 )); then
      bad "agenty MCP server core: handshake exited $mcp191_hs_rc"
      mcp191_fail=1
    else
      # The served registry is no longer empty (LOCA-192) and no longer
      # read-only (LOCA-193): the handshake's tools/list must carry all
      # thirteen v1 tools — the six observability/catalog reads plus the
      # seven flow-authoring tools — each with an input schema.
      mcp191_lines="$(grep -c . "$MCP191_SB/handshake.log")"
      mcp191_missing=""
      for mcp191_t in agenty_status skills_list skills_show \
                     workflows_list workflows_show workflows_compose \
                     flows_list flows_show flows_save flows_delete \
                     flows_compile flows_export workflows_new; do
        grep -qF "\"name\":\"$mcp191_t\"" "$MCP191_SB/handshake.log" \
          || mcp191_missing="$mcp191_missing $mcp191_t"
      done
      if (( mcp191_lines != 3 )) \
         || ! grep -qF '"protocolVersion":"2025-06-18"' "$MCP191_SB/handshake.log" \
         || ! grep -qF '"name":"agenty"' "$MCP191_SB/handshake.log" \
         || ! grep -qF '"inputSchema"' "$MCP191_SB/handshake.log" \
         || [[ -n "$mcp191_missing" ]] \
         || ! grep -q '"id":3' "$MCP191_SB/handshake.log"; then
        bad "agenty MCP server core: handshake incomplete — $mcp191_lines responses (want 3: the notification gains none); missing tools:$mcp191_missing"
        mcp191_fail=1
      else
        ok "agenty MCP server core: handshake over a pipe — initialize, tools/list (all thirteen v1 tools with input schemas), ping; notification unanswered"
      fi
    fi
  fi
  (( mcp191_fail == 0 )) && ok "agenty MCP server core pinned (LOCA-191)"
fi

echo "== agenty MCP integration (LOCA-194, extended by LOCA-255) =="
# LOCA-194 (outcome 4 of story LOCA-189, docs/PLAN-mcp-server.md §4/§5):
# the two registration paths that make `agenty mcp` real for its audiences.
# LOCA-255 extends the injection half: the mandatory core set — agenty
# (framework-owned definition, injected), websearch (LOCA-256: framework-
# owned, injected while its deployed SearXNG script resolves), paca and doop
# (operator-owned, guaranteed by the never-drop carry-over) — rides the
# spawn-time lean merge
# for EVERY agenty-managed session, interactive and watcher-spawned alike
# (LC_WORKER no longer gates); AGENTY_MCP=off stays the kill switch for all
# injection; the entry rides the LOCA-168 merge's write path and never
# overwrites an operator-registered entry; a lean rewrite never drops a core
# entry the previous lean held (carry-over), and a lean lacking the
# framework-owned entry forces a refresh (the parity harness's D20 sentinel
# carries agenty for that reason — same fixture-carries-agenty discipline as
# the source configs). The gate pins the gate matrix, the pinned set, the
# entry shape, the lean-write ride-along, the no-overwrite rule,
# coexistence with the declared merge, the never-drop carry-over, the
# freshness trigger, and the parity-safety pin (source already carries the
# core entry → the merged write stays byte-identical to writeLeanMCP — the
# byte-diff harness's fixtures carry agenty, so the frozen oracle path
# cannot drift).
# Operator face: `agenty mcp --print-config` prints a ready-to-paste
# registration snippet for the resolved agent — claude-code's three forms
# (the claude mcp add line, the project .mcp.json, the user-config
# mcpServers entry at the adapter's DECLARED registration file) and
# opencode's config file — and any other agent degrades with a readable note
# that still carries the agent-agnostic command+args facts. Fixture configs
# only, hermetic by construction — throwaway HOME, no daemon, no network.
# Same convention as the MCP core section: not behind the watcher-suite skip
# flag — one package, -run-filtered, warm GOCACHE, fast on the commit path.
# Red until the integration lands (TDD): the named tests do not exist
# without it.
if [[ -z "$SMOKE_GO" ]]; then
  skip "agenty MCP integration" "no Go toolchain reachable"
else
  MIC194_LOG="$(mktemp)"
  mic194_fail=0
  if ! ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
           "$SMOKE_GO" test ./cmd/agenty/ -run 'TestMcpCore|TestSpawnMcpCore|TestLeanRewrite|TestMcpRegistrationSnippet|TestMcpPrintConfig|TestMcpUsageMentions|TestMcpMainPrintConfig' -count=1 -v ) >"$MIC194_LOG" 2>&1; then
    bad "agenty MCP integration: go test failed — $(tail -5 "$MIC194_LOG" | tr '\n' ';')"
    mic194_fail=1
  fi
  for mic194_tn in TestMcpCoreInjectGate \
                   TestMcpCoreSetPinned \
                   TestMcpCoreServerAddsShape \
                   TestMcpCoreLeanMissing \
                   TestMcpCoreWebsearchJoinsSet \
                   TestMcpCoreWebsearchGatedOnScript \
                   TestSpawnMcpCoreInjectRidesLeanWrite \
                   TestSpawnMcpCoreInjectNeverOverwrites \
                   TestSpawnMcpCoreInjectWithDeclaredAdds \
                   TestSpawnMcpCoreParityByteIdentity \
                   TestLeanRewriteNeverDropsCore \
                   TestLeanRewriteCarriesWebsearchOnlyWhenAvailable \
                   TestLeanRewriteSourceWinsOverStaleLean \
                   TestLeanRewriteNeverDropIsCoreOnly \
                   TestLeanRewriteUnparseableOldLean \
                   TestMcpRegistrationSnippetClaudeCode \
                   TestMcpRegistrationSnippetOpenCode \
                   TestMcpRegistrationSnippetDegradesReadably \
                   TestMcpPrintConfigUsesResolvedAgent \
                   TestMcpUsageMentionsPrintConfig \
                   TestMcpMainPrintConfigDispatch; do
    if grep -q -- "--- PASS: $mic194_tn" "$MIC194_LOG"; then
      ok "agenty MCP integration: $mic194_tn"
    else
      bad "agenty MCP integration: $mic194_tn missing or not passing (red until the integration lands)"
      mic194_fail=1
    fi
  done
  rm -f "$MIC194_LOG"
  (( mic194_fail == 0 )) && ok "agenty MCP integration pinned (LOCA-194, LOCA-255)"
fi

echo "== websearch server degradation (LOCA-256) =="
# The SearXNG-backed websearch server ships with the framework
# (mcp-servers/searxng/server.py, seeded by install.sh). Hermetic degradation
# pin: with the backend unreachable (127.0.0.1:1 — connection refused
# instantly, no network), both tools return a readable error NAMING the
# backend/target — isError, never a spawn failure (the session continues) —
# and tools/list still carries websearch + fetch_url. SKIPs cleanly without
# python3 or jq (the suite's convention). Red until the script lands (TDD).
if ! command -v python3 >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1; then
  skip "websearch server degradation" "python3/jq not reachable"
elif [[ ! -f "$ROOT/mcp-servers/searxng/server.py" ]]; then
  bad "websearch server degradation: mcp-servers/searxng/server.py missing — the server does not ship with the framework"
else
  ws_out="$(printf '%s\n' \
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}' \
    '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
    '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"websearch","arguments":{"query":"x"}}}' \
    '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fetch_url","arguments":{"url":"http://127.0.0.1:1/x"}}}' \
    | SEARXNG_URL="http://127.0.0.1:1" timeout 20 python3 "$ROOT/mcp-servers/searxng/server.py" 2>/dev/null)"
  ws_tools="$(printf '%s\n' "$ws_out" | jq -r 'select(.id==2) | .result.tools[].name' 2>/dev/null | paste -sd, -)"
  if [[ "$ws_tools" == "websearch,fetch_url" ]]; then
    ok "websearch server: tools/list carries websearch + fetch_url"
  else
    bad "websearch server: tools/list missing websearch/fetch_url (got: ${ws_tools:-none})"
  fi
  if printf '%s\n' "$ws_out" | grep -q 'SearXNG backend unreachable'; then
    ok "websearch server: unreachable backend → readable error naming SearXNG (isError, session continues)"
  else
    bad "websearch server: unreachable backend did not return a readable SearXNG-naming error"
  fi
  if printf '%s\n' "$ws_out" | grep -q 'cannot fetch http://127.0.0.1:1/x'; then
    ok "websearch server: unreachable fetch → readable error naming the target"
  else
    bad "websearch server: unreachable fetch did not name the target"
  fi
fi

echo "== agenty MCP docs drift (LOCA-195) =="
# LOCA-195 (outcome 5 of story LOCA-189, docs/PLAN-mcp-server.md §6.5):
# docs/MCP-SERVER.md is the user guide every --print-config snippet and the
# usage text point at — and the framework's rule (docs describe the running
# system) makes a missing guide a defect. This section is the anti-rot
# guard: it runs the built binary's handshake (tools/list — the same pipe
# run as the core section), extracts every served tool name and its
# inputSchema property keys, and compares BOTH directions against the
# table between the mcp-tool-table sentinels in the doc: a served tool
# with no doc row fails; a doc row for an unserved tool fails; a row that
# omits a property the tool takes fails. A tool cannot be added, renamed
# or re-argumented without the guide moving in the same commit.
# Hermetic: throwaway HOME, no daemon, no network, no live config. Same
# convention as the MCP core/integration sections — not behind the
# watcher-suite skip flag (warm GOCACHE, one build, fast on the commit
# path). Red until the doc lands (TDD): a missing
# docs/MCP-SERVER.md fails the sentinel check first.
if [[ -z "$SMOKE_GO" ]]; then
  skip "agenty MCP docs drift" "no Go toolchain reachable"
else
  smoke_sandbox MCP195_SB
  mkdir -p "$MCP195_SB/home"
  mcp195_fail=0
  if ! ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
           "$SMOKE_GO" build -o "$MCP195_SB/agenty" ./cmd/agenty ) >"$MCP195_SB/build.log" 2>&1; then
    bad "agenty MCP docs drift: go build failed — $(sed -n '1,5p' "$MCP195_SB/build.log" | tr '\n' ';')"
    mcp195_fail=1
  else
    printf '%s\n' \
      '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}' \
      '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
      '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
      | env -i HOME="$MCP195_SB/home" PATH="/usr/bin:/bin" "$MCP195_SB/agenty" mcp \
        >"$MCP195_SB/tools.log" 2>&1
    # The served surface as data: tool name + its inputSchema property keys
    # (sorted, comma-joined; empty for the argument-less tools).
    mcp195_reg="$(jq -r 'select(.id == 2) | .result.tools[]? | "\(.name)\t\((.inputSchema.properties // {}) | keys | join(","))"' "$MCP195_SB/tools.log" 2>/dev/null || true)"
    if [[ -z "$mcp195_reg" ]]; then
      bad "agenty MCP docs drift: tools/list carried no tools — $(tail -2 "$MCP195_SB/tools.log" | tr '\n' ';')"
      mcp195_fail=1
    fi
    # The doc's table: the section between the sentinels.
    mcp195_doc="$ROOT/docs/MCP-SERVER.md"
    mcp195_section=""
    if [[ ! -f "$mcp195_doc" ]]; then
      bad "agenty MCP docs drift: docs/MCP-SERVER.md is missing — every --print-config snippet and the usage text point at it"
      mcp195_fail=1
    else
      mcp195_section="$(awk '/<!-- mcp-tool-table:start -->/{f=1;next} /<!-- mcp-tool-table:end -->/{f=0} f' "$mcp195_doc")"
      if [[ -z "$mcp195_section" ]]; then
        bad "agenty MCP docs drift: docs/MCP-SERVER.md has no tool table between its mcp-tool-table sentinels"
        mcp195_fail=1
      fi
    fi
    if (( mcp195_fail == 0 )); then
      # Direction 1 — every served tool is documented with its real input
      # schema: a row per tool, every inputSchema property backticked on
      # that row.
      while IFS=$'\t' read -r mcp195_name mcp195_props; do
        [[ -z "$mcp195_name" ]] && continue
        mcp195_row="$(printf '%s\n' "$mcp195_section" | grep -F '| `'"$mcp195_name"'` |' | head -1)"
        if [[ -z "$mcp195_row" ]]; then
          bad "agenty MCP docs drift: the server serves '$mcp195_name' but docs/MCP-SERVER.md's table has no row for it"
          mcp195_fail=1
          continue
        fi
        if [[ -n "$mcp195_props" ]]; then
          IFS=',' read -ra mcp195_plist <<< "$mcp195_props"
          for mcp195_p in "${mcp195_plist[@]}"; do
            if ! printf '%s' "$mcp195_row" | grep -qF '`'"$mcp195_p"'`'; then
              bad "agenty MCP docs drift: '$mcp195_name' takes '$mcp195_p' but its table row does not document it"
              mcp195_fail=1
            fi
          done
        fi
      done <<< "$mcp195_reg"
      # Direction 2 — every documented tool is served (a rename or removal
      # without a doc update is drift too).
      mcp195_docnames="$(printf '%s\n' "$mcp195_section" | awk -F'|' '/^[[:space:]]*\| `/{n=$2; gsub(/[ `]/,"",n); if (n != "") print n}')"
      while IFS= read -r mcp195_dn; do
        [[ -z "$mcp195_dn" ]] && continue
        if ! printf '%s\n' "$mcp195_reg" | cut -f1 | grep -qxF "$mcp195_dn"; then
          bad "agenty MCP docs drift: docs/MCP-SERVER.md documents '$mcp195_dn' but the server does not serve it (renamed or removed without a doc update?)"
          mcp195_fail=1
        fi
      done <<< "$mcp195_docnames"
    fi
  fi
  (( mcp195_fail == 0 )) && ok "agenty MCP docs drift pinned (LOCA-195)"
fi

echo "== watcher daemon lock keep-alive (LOCA-192) =="
# The flock guarding "another watcher is already running" must stay held for
# the daemon's whole life. Go's os.File finalizer closes the descriptor when
# the object becomes unreachable, and the acquisition local goes dead right
# after the flock — measured live (2026-12-21, LOCA-192): the fd existed at
# startup, was gone within 12 seconds, daemon still running — the guard had
# been silently inert since the Go port. The keep-alive field
# (watcher.lockFH, parked by lockWatcherDaemon) holds the descriptor for the
# daemon's lifetime; the hermetic test replays the acquisition, forces the
# collection cycle and pins the lock still held. Same convention as the MCP
# section: not behind the watcher-suite skip flag — one test, warm GOCACHE,
# fast on the commit path. Red until the fix lands (TDD): without the
# helper and the field the named test does not compile.
if [[ -z "$SMOKE_GO" ]]; then
  skip "watcher daemon lock keep-alive" "no Go toolchain reachable"
else
  DLK_LOG="$(mktemp)"
  dlk192_fail=0
  if ! ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
           "$SMOKE_GO" test ./cmd/agenty/ -run 'TestDaemonLock' -count=1 -v ) >"$DLK_LOG" 2>&1; then
    bad "watcher daemon lock keep-alive: go test failed — $(tail -5 "$DLK_LOG" | tr '\n' ';')"
    dlk192_fail=1
  fi
  if grep -q -- "--- PASS: TestDaemonLockSurvivesGC" "$DLK_LOG"; then
    ok "watcher daemon lock keep-alive: TestDaemonLockSurvivesGC"
  else
    bad "watcher daemon lock keep-alive: TestDaemonLockSurvivesGC missing or not passing"
    dlk192_fail=1
  fi
  rm -f "$DLK_LOG"
  (( dlk192_fail == 0 )) && ok "watcher daemon lock keep-alive pinned (LOCA-192)"
fi

echo "== setup wizard engine (LOCA-49) =="
# LOCA-49: the `agenty setup` wizard core — step engine, resumable state
# (~/.local/state/agenty/setup.json), flock guard, non-TTY never-prompts
# contract, --status, and live-validation refusals (PLAN-config-wizard §3–4).
# Go-only subcommand (the LOCA-30 `panel` precedent: the bash oracle gains
# nothing, the parity harnesses never invoke it). Every check runs the
# fixture binary under env -i against a LOCAL stub vLLM + paca server —
# never the network, never the live config, never the real HOME.
if [[ -z "${SMOKE_GO:-}" || "${TOOLS_BUILT:-0}" != "1" ]]; then
  skip "setup wizard engine" "no Go toolchain / fixture binary"
elif ! command -v python3 >/dev/null 2>&1; then
  skip "setup wizard engine" "no python3 for the stub server"
else
  smoke_sandbox WIZ6
  # LOCA-69: the wizard's agent step needs ONE available agent to pin — a
  # stub `claude` on the sandbox PATH makes the shipped claude-code adapter
  # available (availability is a PATH fact, the stub never runs). The
  # refusal check (w14) runs WITHOUT this dir on PATH, so nothing is
  # available there.
  mkdir -p "$WIZ6/bin"
  printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "claude-stub 0.0.0"; fi\nexit 0\n' > "$WIZ6/bin/claude"
  chmod +x "$WIZ6/bin/claude"
  # Stub serving BOTH backends the wizard validates against:
  #   GET /v1/models        → the vLLM envelope (two models; b has the
  #                           larger max_model_len, so it is the default pick)
  #   GET /api/v1/projects  → the paca envelope; 401 unless the key is the
  #                           fixture key (the rejected-key scenario needs a
  #                           server-side refusal, not a timeout)
  cat > "$WIZ6/stub_server.py" <<'PY'
import http.server, json, sys, urllib.parse
PORTFILE = sys.argv[1]
FIXTURE_KEY = "smoke-fixture-key"
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def _raw(self, code, body):
        b = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)
    def do_GET(self):
        u = urllib.parse.urlparse(self.path)
        if u.path == "/v1/models":
            self._raw(200, json.dumps({"data": [
                {"id": "fixture-model-a", "max_model_len": 100000},
                {"id": "fixture-model-b", "max_model_len": 200000}]}))
            return
        if u.path == "/api/v1/projects":
            if self.headers.get("X-API-Key") != FIXTURE_KEY:
                self._raw(401, json.dumps({"success": False, "error": "unauthorized"}))
                return
            self._raw(200, json.dumps({"success": True, "data": {"items": [
                {"id": "pid-one", "name": "fixture one"},
                {"id": "pid-two", "name": "fixture two"}]}}))
            return
        self._raw(404, "{}")
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
open(PORTFILE, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PY
  rm -f "$WIZ6/port"
  python3 "$WIZ6/stub_server.py" "$WIZ6/port" >"$WIZ6/stub.log" 2>&1 &
  WIZ6_SRV=$!
  for _ in $(seq 1 50); do [[ -s "$WIZ6/port" ]] && break; sleep 0.1; done
  WIZ6_PORT="$(cat "$WIZ6/port" 2>/dev/null || true)"
  if [[ -z "$WIZ6_PORT" ]]; then
    bad "setup wizard: stub server did not start ($(head -c 200 "$WIZ6/stub.log" 2>/dev/null))"
  else
    # wrun: env -i sandbox run of `agenty setup` (WIZ_ENV carries per-check
    # env pairs, e.g. the stub AGENTY_VLLM_URL). env -i also means stdin is
    # NOT a TTY — the never-prompts contract is what makes these runs safe.
    WIZ_ENV=()
    wrun() {
      local h="$1"; shift
      # LOCA-69: the agent step reads the SHIPPED tree (AGENTY_AGENTS_DIR) and
      # finds its one available agent through $WIZ6/bin on PATH.
      env -i HOME="$h" PATH="$WIZ6/bin:/usr/bin:/bin" AGENTY_AGENTS_DIR="$ROOT/agents" \
        ${WIZ_ENV[@]+"${WIZ_ENV[@]}"} "$TOOLS_BIN" setup "$@" 2>&1
    }
    # wiz_seed_mcp HOME KEY API_URL — a realistic mcp-keep.json (paca + the
    # other servers the wizard must preserve), mode 600 like the panel writes.
    wiz_seed_mcp() {
      mkdir -p "$1/.config/agenty"
      printf '{"mcpServers":{"playwright":{"command":"playwright-mcp"},"paca":{"command":"paca","args":[],"env":{"PACA_API_KEY":"%s","PACA_API_URL":"%s","PACA_AGENT_ID":"smoke-agent"}},"doop":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"<REPLACE_ME:DOOP_TOKEN>"}}}}\n' "$2" "$3" \
        > "$1/.config/agenty/mcp-keep.json"
      chmod 600 "$1/.config/agenty/mcp-keep.json"
    }
    STUB_URL="http://127.0.0.1:$WIZ6_PORT"

    # w1 — --status on a fresh HOME: the 8-step scaffold (LOCA-69 inserted
    # the agent step), read-only contract.
    H="$WIZ6/h1"; mkdir -p "$H"
    out="$(wrun "$H" --status)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"wizard state"* && "$out" == *"state: none yet"* \
                          && "$out" == *"1. welcome"* && "$out" == *"2. engine"* \
                          && "$out" == *"3. agent"* && "$out" == *"4. board"* \
                          && "$out" == *"5. design"* && "$out" == *"6. watcher"* \
                          && "$out" == *"7. panel"* && "$out" == *"8. finish"* ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: --status fresh HOME — 8-step scaffold listed, nothing written"
    else
      bad "setup: fresh --status wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w2 — the non-TTY guard: bare `agenty setup` (and --reconfigure) under
    # env -i never prompts — it prints the remaining steps and exits 0,
    # writing no state at all.
    H="$WIZ6/h2"; mkdir -p "$H"
    out="$(wrun "$H")"; rc=$?
    out2="$(wrun "$H" --reconfigure)"; rc2=$?
    if (( rc == 0 && rc2 == 0 )) \
       && [[ "$out" == *"non-interactive start"* && "$out" == *"--yes"* \
             && "$out" == *"welcome"* && "$out" == *"finish"* ]] \
       && [[ "$out2" == *"non-interactive start"* ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: non-TTY start never prompts — plan printed, exit 0, no state"
    else
      bad "setup: non-TTY guard wrong (rc=$rc/$rc2): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w3 — an unknown --step is a usage error even non-interactively.
    H="$WIZ6/h3"; mkdir -p "$H"
    out="$(wrun "$H" --step nope)"; rc=$?
    if (( rc == 1 )) && [[ "$out" == *"unknown step 'nope'"* ]]; then
      ok "setup: --step nope — usage error, exit 1"
    else
      bad "setup: --step nope — expected exit 1 + named error, got rc=$rc: $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w4 — refusal: unreachable engine URL, unattended mode. Nothing is
    # written: no state file, no config touched (sentinel watch.conf proves it).
    H="$WIZ6/h4"; mkdir -p "$H/.config/agenty"
    printf 'sentinel\n' > "$H/.config/agenty/watch.conf"
    WIZ_ENV=(AGENTY_VLLM_URL="http://127.0.0.1:9")
    out="$(wrun "$H" --step engine --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 1 )) && [[ "$out" == *"engine step refused"* && "$out" == *"unreachable"* && "$out" == *"nothing written"* ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]] \
       && [[ ! -e "$H/.config/agenty/mcp-keep.json" ]] \
       && [[ "$(cat "$H/.config/agenty/watch.conf")" == "sentinel" ]]; then
      ok "setup: unreachable engine (--yes) — refused before anything was written"
    else
      bad "setup: engine refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w5 — refusal: the board REJECTS the key (stub answers 401). The seeded
    # mcp-keep.json must survive byte-for-byte and no state may appear.
    H="$WIZ6/h5"; mkdir -p "$H"
    wiz_seed_mcp "$H" "smoke-wrong-key" "$STUB_URL"
    cp "$H/.config/agenty/mcp-keep.json" "$H/mcp.before"
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --step board --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 1 )) && [[ "$out" == *"board step refused"* && "$out" == *"rejected"* ]] \
       && cmp -s "$H/mcp.before" "$H/.config/agenty/mcp-keep.json" \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: board key rejected (401) — refused, mcp-keep.json untouched"
    else
      bad "setup: board rejection wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w5b — refusal: no usable key at all (the <REPLACE_ME> placeholder is
    # "unset", exactly as the framework treats it everywhere else).
    H="$WIZ6/h5b"; mkdir -p "$H/.config/agenty"
    printf '{"mcpServers":{"paca":{"command":"paca","args":[],"env":{"PACA_API_KEY":"<REPLACE_ME:PACA_API_KEY>","PACA_API_URL":"http://127.0.0.1:9"}}}}\n' \
      > "$H/.config/agenty/mcp-keep.json"
    chmod 600 "$H/.config/agenty/mcp-keep.json"
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --step board --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 1 )) && [[ "$out" == *"board step refused"* && "$out" == *"PACA_API_KEY"* ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: placeholder key counts as unset — board refused, nothing written"
    else
      bad "setup: placeholder-key refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w6 — the happy path, unattended: stub engine + stub board + fixture
    # key + the claude stub → every step recorded; the agent step pins
    # claude-code (the first available catalog row) and seeds agents.json;
    # the default model is the served one with the larger max_model_len;
    # mcp-keep.json is a no-op write (the seeded values already validate —
    # idempotence contract).
    H="$WIZ6/h6"; mkdir -p "$H"
    wiz_seed_mcp "$H" "smoke-fixture-key" "$STUB_URL"
    cp "$H/.config/agenty/mcp-keep.json" "$H/mcp.before"
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 0 )) && [[ "$out" == *"wizard run complete"* && "$out" == *"Setup summary"* \
                          && "$out" == *"Agent OK: claude-code"* ]] \
       && jq -e --arg url "$STUB_URL" \
            '.steps.welcome.status == "done"
         and .steps.engine.status == "done"
         and .steps.engine.answers.url == $url
         and .steps.engine.answers.model == "fixture-model-b"
         and .steps.agent.status == "done"
         and .steps.agent.answers.agent == "claude-code"
         and .steps.board.status == "done"
         and .steps.board.answers.api_url == $url
         and .steps.board.answers.agent_id == "smoke-agent"
         and .steps.design.status == "skipped"
         and .steps.watcher.status == "done"
         and .steps.panel.status == "done"
         and .steps.finish.status == "done"' \
            "$H/.local/state/agenty/setup.json" >/dev/null 2>&1 \
       && jq -e '.selected == "claude-code"
         and (.candidates | length == 3)
         and (."$schema-note" | contains("selected pins"))' \
            "$H/.config/agenty/agents.json" >/dev/null 2>&1 \
       && cmp -s "$H/mcp.before" "$H/.config/agenty/mcp-keep.json"; then
      ok "setup: unattended happy path — all 8 steps recorded (design skipped: placeholder token), agent pinned, config untouched"
    else
      bad "setup: happy path wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w7 — state round-trip + resume: --status reads the recorded state
    # back (values as defaults), and a second unattended run resumes
    # idempotently — done steps stay done, exit 0.
    H="$WIZ6/h6"
    out="$(wrun "$H" --status)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"2. engine"*"done"* || "$out" == *"done"* ]] \
       && [[ "$out" == *"fixture-model-b"* && "$out" == *"$STUB_URL"* ]]; then
      ok "setup: --status round-trips the recorded state (model + url shown)"
    else
      bad "setup: --status round-trip wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 0 )) && [[ "$out" == *"wizard run complete"* ]]; then
      ok "setup: second unattended run resumes idempotently (exit 0)"
    else
      bad "setup: resume run wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w8 — the lock: a concurrent run is refused while another holds
    # setup.lock (flock — the watcher's daemon-lock pattern).
    H="$WIZ6/h8"; mkdir -p "$H/.local/state/agenty"
    python3 -c '
import fcntl, sys, time
f = open(sys.argv[1], "w")
fcntl.flock(f, fcntl.LOCK_EX)
time.sleep(6)
' "$H/.local/state/agenty/setup.lock" &
    WIZ6_LOCK=$!
    sleep 0.5
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --yes)"; rc=$?
    WIZ_ENV=()
    wait "$WIZ6_LOCK" 2>/dev/null || true
    if (( rc == 1 )) && [[ "$out" == *"holds the lock"* ]]; then
      ok "setup: concurrent run refused while setup.lock is held"
    else
      bad "setup: lock refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w9 — LOCA-51: --gui on a headless machine prints the plan's fallback
    # ("no display — continuing in the terminal") and the terminal run
    # continues — never an error, never a dead end. wrun runs under env -i,
    # so this check is the headless path by construction on any host.
    H="$WIZ6/h9"; mkdir -p "$H"
    wiz_seed_mcp "$H" "smoke-fixture-key" "$STUB_URL"
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --gui --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 0 )) && [[ "$out" == *"no display — continuing in the terminal"* && "$out" == *"wizard run complete"* ]]; then
      ok "setup: --gui falls back to the terminal run with a note (exit 0)"
    else
      bad "setup: --gui fallback wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w10 — LOCA-50: an invalid watcher knob in watch.conf is refused with
    # the panel's OWN validation message, before anything is written (the
    # wizard reuses the panel's knob validation — one catalog, one message).
    H="$WIZ6/h10"; mkdir -p "$H/.config/agenty"
    printf 'WATCH_POLL=abc\nWATCH_SCAN_DIRS="$HOME/work"\n' > "$H/.config/agenty/watch.conf"
    cp "$H/.config/agenty/watch.conf" "$H/watch.before"
    out="$(wrun "$H" --step watcher --yes)"; rc=$?
    if (( rc == 1 )) && [[ "$out" == *"watcher step refused"* && "$out" == *"WATCH_POLL: wants an integer"* && "$out" == *"nothing written"* ]] \
       && cmp -s "$H/watch.before" "$H/.config/agenty/watch.conf" \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: invalid watcher knob — refused with the panel's message, watch.conf untouched"
    else
      bad "setup: knob-refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w11 — LOCA-50: the finish summary lists applied vs skipped steps and
    # the first command to run (health checks report; they never fail the run).
    H="$WIZ6/h11"; mkdir -p "$H"
    wiz_seed_mcp "$H" "smoke-fixture-key" "$STUB_URL"
    WIZ_ENV=(AGENTY_VLLM_URL="$STUB_URL")
    out="$(wrun "$H" --yes)"; rc=$?
    WIZ_ENV=()
    if (( rc == 0 )) && [[ "$out" == *"Setup summary"* && "$out" == *"5. design"*"skipped"* \
                          && "$out" == *"Run first:"* && "$out" == *"watch --status"* ]] \
       && jq -e '.steps.finish.status == "done"' "$H/.local/state/agenty/setup.json" >/dev/null 2>&1; then
      ok "setup: finish summary — applied vs skipped steps + first command"
    else
      bad "setup: finish summary wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w12 — LOCA-50 reconfigure framing: a recorded answer is the default even
    # when the environment disagrees (the current value wins on re-run), and
    # any step is reachable by --step jump (watcher included — it was scaffold
    # before this task).
    H="$WIZ6/h6"
    WIZ_ENV=(AGENTY_VLLM_URL="http://127.0.0.1:9")
    out="$(wrun "$H" --reconfigure --step engine --yes)"; rc=$?
    out2="$(wrun "$H" --reconfigure --step watcher --yes)"; rc2=$?
    WIZ_ENV=()
    if (( rc == 0 && rc2 == 0 )) && [[ "$out" == *"Engine OK: $STUB_URL"* && "$out2" == *"watcher"* ]]; then
      ok "setup: --reconfigure — recorded value beats a dead env URL; any step jumps"
    else
      bad "setup: reconfigure defaults wrong (rc=$rc/$rc2): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w13 — LOCA-69: the agent step alone, unattended: the first available
    # catalog row is pinned and agents.json is SEEDED (the wizard is the one
    # surface allowed to create it — candidates = the whole catalog).
    H="$WIZ6/h13"; mkdir -p "$H"
    out="$(wrun "$H" --step agent --yes)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"Agent OK: claude-code"* && "$out" == *"pinned into"* ]] \
       && jq -e '.selected == "claude-code"
         and (.candidates == ["claude-code", "opencode", "pi"])
         and (."$schema-note" | contains("selected pins"))' \
            "$H/.config/agenty/agents.json" >/dev/null 2>&1 \
       && jq -e '.steps.agent.status == "done" and .steps.agent.answers.agent == "claude-code"' \
            "$H/.local/state/agenty/setup.json" >/dev/null 2>&1; then
      ok "setup: agent step (--yes) — claude-code pinned, agents.json seeded from the catalog"
    else
      bad "setup: agent step wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w14 — LOCA-69: nothing available (no stub dir on PATH) — the step
    # refuses and NOTHING is written: no state file, no agents.json.
    H="$WIZ6/h14"; mkdir -p "$H"
    out="$(env -i HOME="$H" PATH=/usr/bin:/bin AGENTY_AGENTS_DIR="$ROOT/agents" \
            "$TOOLS_BIN" setup --step agent --yes 2>&1)"; rc=$?
    if (( rc == 1 )) && [[ "$out" == *"agent step refused"* && "$out" == *"no agent is available"* \
                          && "$out" == *"nothing written"* ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]] \
       && [[ ! -e "$H/.config/agenty/agents.json" ]]; then
      ok "setup: agent step with nothing available — refused, nothing written"
    else
      bad "setup: agent refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # ------------------------------------- LOCA-76: engine step, endpoint-aware
    # The step stops asking for a bare URL and becomes the registry's face
    # (doop frames 20–21): catalog with live reachability, pick or add, pinned
    # through the one write path (endpointsPinSelection). AGENTY_VLLM_URL is
    # UNSET in every check below — the override world keeps its legacy
    # contract (w4/w6/w7/w12 pin it); these checks are the registry world.
    # seed_wiz_ep HOME SELECTED — a registry with two reachable rows (same stub
    # engine on two ids) and one anthropic row (unprobed — dial-only, never
    # faked). The e2 refusal check does NOT use this seed: it needs a registry
    # where nothing is reachable (the resolver only falls through to a
    # candidate when one IS reachable), so it seeds an all-dead file inline.
    seed_wiz_ep() {
      mkdir -p "$1/.config/agenty"
      printf '{\n  "$schema-note": "selected pins the endpoint; candidates = priority order; first reachable wins",\n  "candidates": ["stub-vllm", "mirror-gw", "anthropic-x", "dead-gw"],\n  "selected": "%s",\n  "endpoints": {\n    "stub-vllm": {"name": "Local vLLM", "flavor": "vllm", "base_url": "%s", "api_key_env": "", "model": ""},\n    "mirror-gw": {"name": "Mirror gateway", "flavor": "openai", "base_url": "%s", "api_key_env": "", "model": ""},\n    "anthropic-x": {"name": "Anthropic API", "flavor": "anthropic", "base_url": "https://api.anthropic.com", "api_key_env": "", "model": ""},\n    "dead-gw": {"name": "Dead gateway", "flavor": "openai", "base_url": "http://127.0.0.1:9", "api_key_env": "", "model": ""}\n  }\n}\n' "$2" "$STUB_URL" "$STUB_URL" \
        > "$1/.config/agenty/endpoints.json"
    }
    # wpty HOME INPUT ARGS... — the interactive face under a PTY, fed INPUT's
    # lines (the non-TTY guard is what makes wrun safe; the pty is what makes
    # an interactive run possible). Output comes back on stdout.
    wpty() {
      local h="$1" input="$2"; shift 2
      printf '%s' "$input" | env -i HOME="$h" PATH="$WIZ6/bin:/usr/bin:/bin" \
        AGENTY_AGENTS_DIR="$ROOT/agents" "${WIZ_ENV[@]+"${WIZ_ENV[@]}"}" \
        python3 -c '
import os, pty, select, signal, sys, time
inp = sys.stdin.buffer.read()
pid, fd = pty.fork()
if pid == 0:
    os.execve(sys.argv[1], sys.argv[1:], os.environ)
time.sleep(0.4)
os.write(fd, inp)
out = b""
# hard cap (LOCA-76 red run): a wizard that keeps re-prompting — the legacy
# engine step did exactly that on unexpected input — must never hang the
# suite; the deadline SIGKILLs the child and the check fails on its own.
deadline = time.time() + 25
while True:
    if time.time() > deadline:
        try:
            os.kill(pid, signal.SIGKILL)
        except OSError:
            pass
        break
    r, _, _ = select.select([fd], [], [], 0.5)
    if not r:
        continue
    try:
        chunk = os.read(fd, 4096)
    except OSError:
        break
    if not chunk:
        break
    out += chunk
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(out)
try:
    code = os.waitstatus_to_exitcode(status)
except AttributeError:
    code = os.WEXITSTATUS(status)
sys.exit(code)
' "$TOOLS_BIN" setup "$@" 2>&1
    }

    # e1 — --yes over a seeded registry: the selection is re-confirmed through
    # the pin path and recorded as endpoint=<id>; nothing else in the file moves.
    H="$WIZ6/h15"; mkdir -p "$H"
    seed_wiz_ep "$H" "stub-vllm"
    cp "$H/.config/agenty/endpoints.json" "$H/ep.before"
    out="$(wrun "$H" --step engine --yes)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"Endpoint OK: stub-vllm"* && "$out" == *"pinned into"* ]] \
       && jq -e '.selected == "stub-vllm" and (.candidates | length == 4)' \
            "$H/.config/agenty/endpoints.json" >/dev/null 2>&1 \
       && jq -e '.steps.engine.status == "done" and .steps.engine.answers.endpoint == "stub-vllm"' \
            "$H/.local/state/agenty/setup.json" >/dev/null 2>&1; then
      ok "setup: engine step (--yes, registry) — selection pinned, recorded as endpoint id"
    else
      bad "setup: engine --yes (registry) wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # e2 — refusal: NOTHING is reachable (every candidate dead), so the
    # resolver refuses instead of falling through. Nothing is written — not
    # even the pin (the file stays byte-identical) and no state appears.
    H="$WIZ6/h16"; mkdir -p "$H/.config/agenty"
    printf '{\n  "$schema-note": "selected pins the endpoint; candidates = priority order; first reachable wins",\n  "candidates": ["dead-gw", "dead-gw2"],\n  "selected": "dead-gw",\n  "endpoints": {\n    "dead-gw": {"name": "Dead gateway", "flavor": "openai", "base_url": "http://127.0.0.1:9", "api_key_env": "", "model": ""},\n    "dead-gw2": {"name": "Dead mirror", "flavor": "vllm", "base_url": "http://127.0.0.1:9", "api_key_env": "", "model": ""}\n  }\n}\n' \
        > "$H/.config/agenty/endpoints.json"
    cp "$H/.config/agenty/endpoints.json" "$H/ep.before"
    out="$(wrun "$H" --step engine --yes)"; rc=$?
    if (( rc == 1 )) && [[ "$out" == *"engine step refused"* && "$out" == *"unreachable"* && "$out" == *"nothing written"* ]] \
       && cmp -s "$H/ep.before" "$H/.config/agenty/endpoints.json" \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: engine step with nothing reachable — refused, registry untouched"
    else
      bad "setup: engine refusal (registry) wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # e3 — refusal on a machine with no registry: the message names the path
    # (the installer seeds it), and the file is never silently created.
    H="$WIZ6/h17"; mkdir -p "$H"
    out="$(wrun "$H" --step engine --yes)"; rc=$?
    if (( rc == 1 )) && [[ "$out" == *"engine step refused"* && "$out" == *"no endpoints.json"* && "$out" == *"nothing written"* ]] \
       && [[ ! -e "$H/.config/agenty/endpoints.json" ]] \
       && [[ ! -e "$H/.local/state/agenty/setup.json" ]]; then
      ok "setup: engine step with no registry — refused naming the path, nothing created"
    else
      bad "setup: engine no-registry refusal wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # e4 — interactive pick over a PTY: the instance-source choice answers
    # first (LOCA-110: 1 = the configured endpoint), then the second catalog
    # row is chosen and pinned (the pin path validates usability before it
    # writes).
    H="$WIZ6/h18"; mkdir -p "$H"
    seed_wiz_ep "$H" "stub-vllm"
    out="$(wpty "$H" '1
2
' --step engine)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"Endpoint OK: mirror-gw"* ]] \
       && jq -e '.selected == "mirror-gw"' "$H/.config/agenty/endpoints.json" >/dev/null 2>&1 \
       && jq -e '.steps.engine.status == "done" and .steps.engine.answers.endpoint == "mirror-gw" and .steps.engine.answers.instance == "endpoint"' \
            "$H/.local/state/agenty/setup.json" >/dev/null 2>&1; then
      ok "setup: engine step (interactive) — catalog pick pinned through the pin path"
    else
      bad "setup: engine interactive pick wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # e5 — interactive add over a PTY: a new endpoint is validated live, merged
    # into the registry (appended to candidates) AND pinned — the wizard's job
    # is to leave the system configured, so the add selects what it added.
    H="$WIZ6/h19"; mkdir -p "$H"
    seed_wiz_ep "$H" "stub-vllm"
    out="$(wpty "$H" "1
a
wiz-new

vllm
$STUB_URL


" --step engine)"; rc=$?
    if (( rc == 0 )) && [[ "$out" == *"Endpoint OK: wiz-new"* ]] \
       && jq -e '.selected == "wiz-new"
         and (.endpoints["wiz-new"].base_url == "'"$STUB_URL"'")
         and (.candidates | index("wiz-new") != null)
         and (.candidates | length == 5)' \
            "$H/.config/agenty/endpoints.json" >/dev/null 2>&1 \
       && jq -e '.steps.engine.answers.endpoint == "wiz-new" and .steps.engine.answers.instance == "endpoint"' \
            "$H/.local/state/agenty/setup.json" >/dev/null 2>&1; then
      ok "setup: engine step (interactive add) — new endpoint validated, merged and pinned"
    else
      bad "setup: engine interactive add wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi

    # w8 — LOCA-101: a TERMINAL wizard run opens with the framework's banner
    # (R3, once per run) and asks the guided-setup question under the
    # guidance arrow, with the terminal copy coloured. One pty run pins all
    # of it; every piped check above (w1–w7) keeps today's bytes — same
    # banner code, the colour gate closed. q at the welcome exits 0.
    H="$WIZ6/h20"; mkdir -p "$H"
    WIZ_ENV=(TERM=xterm-256color)
    out="$(wpty "$H" 'q
')"; rc=$?
    WIZ_ENV=()
    wiz_plain="$(printf '%s' "$out" | sed -r 's/\x1b\[[0-9;]*[A-Za-z]//g')"
    if (( rc == 0 )) && [[ "$wiz_plain" == *"local agent framework"* \
                          && "$wiz_plain" == *"Step 1 of 8"* \
                          && "$wiz_plain" == *"Run the guided setup?"* ]] \
       && [[ "$(grep -c 'local agent framework' <<<"$wiz_plain")" == 1 ]] \
       && [[ "$out" == *$'\033'* ]]; then
      ok "setup: terminal run — banner once, arrowed question, coloured copy"
    else
      bad "setup: terminal-run voice wrong (rc=$rc): $(printf '%s' "$out" | tr '\n' ';')"
    fi
  fi
  kill "$WIZ6_SRV" 2>/dev/null || true
  rm -rf "$WIZ6"
fi

echo "== install-time wizard hook (LOCA-52) =="
# LOCA-52: the installer's Done step hints the setup wizard on an interactive
# TTY only, and --wizard launches it right after the deploy. The installer's
# non-interactive contract (CI, scripted installs) stays untouched: no hint,
# and a non-TTY --wizard rides the wizard's own guard (plan printed, exit 0,
# no state written) instead of prompting.
# LOCA-170: reassignment is safe — the registry still holds the first
# TMPHOME6 sandbox, so the EXIT trap removes both directories.
smoke_sandbox TMPHOME6
sandbox6() {
  ( export HOME="$TMPHOME6" XDG_RUNTIME_DIR="$TMPHOME6/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12 (incident 2026-12-07): same DBUS scrub as sandbox() — without
    # it a sandboxed install could drive the real systemd user manager.
    unset DBUS_SESSION_BUS_ADDRESS
    unset AGENTY_CONFIG_HOME
    export AGENTY_VLLM_URL="http://127.0.0.1:9"
    # LOCA-24: same toolchain override + shared build cache as sandbox().
    if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
    export GOCACHE="$SMOKE_GOCACHE"
    "$@" )
}
HINT6='guided setup wizard'
# 1 — non-TTY install: deploy exits 0 and the hint never appears (the CI
# contract — the pre-commit hook and every scripted install read this path).
out6="$(sandbox6 "$ROOT/install.sh" --no-enable 2>&1)"; rc6=$?
if (( rc6 == 0 )) && [[ "$out6" != *"$HINT6"* ]]; then
  ok "install: non-TTY — deploy exits 0, no wizard hint (CI contract)"
else
  bad "install: non-TTY run wrong (rc=$rc6) — hint leaked or deploy failed"
fi
# 2 — interactive TTY install: the hint appears. The PTY comes from python3's
# pty module (the same dependency the wizard engine section above already
# uses); without python3 the check skips — the suite stays runnable.
if command -v python3 >/dev/null 2>&1; then
  out6="$(sandbox6 python3 -c 'import pty,sys; sys.exit(pty.spawn(sys.argv[1:]))' \
            "$ROOT/install.sh" --no-enable 2>&1)"; rc6=$?
  if (( rc6 == 0 )) && [[ "$out6" == *"$HINT6"* && "$out6" == *"agenty setup"* ]]; then
    ok "install: TTY — Done step hints the setup wizard"
  else
    bad "install: TTY run missed the wizard hint (rc=$rc6)"
  fi
else
  skip "install: TTY wizard hint" "no python3 for the PTY"
fi
# 3 — --wizard under --dry-run: the plan says what would run; nothing launches
# (dry-run changes nothing — an interactive wizard on a TTY would violate it).
out6="$(sandbox6 "$ROOT/install.sh" --dry-run --wizard --no-enable 2>&1)"; rc6=$?
if (( rc6 == 0 )) && [[ "$out6" == *"--wizard does not launch under --dry-run"* \
   && "$out6" != *"non-interactive start"* ]]; then
  ok "install: --dry-run --wizard — plan only, wizard not launched"
else
  bad "install: --dry-run --wizard wrong (rc=$rc6): $(printf '%s' "$out6" | tail -5 | tr '\n' ';')"
fi
# 4 — --wizard non-TTY (Go mode only: the bash fallback has no setup
# subcommand): the wizard's own non-TTY guard prints the remaining steps and
# exits 0 — a scripted `install.sh --wizard` in CI stays green, no state.
if [[ -n "$SMOKE_GO" ]]; then
  out6="$(sandbox6 "$ROOT/install.sh" --wizard --no-enable 2>&1)"; rc6=$?
  if (( rc6 == 0 )) && [[ "$out6" == *"non-interactive start"* ]] \
     && [[ ! -e "$TMPHOME6/.local/state/agenty/setup.json" ]]; then
    ok "install: --wizard non-TTY — guard plan printed, exit 0, no state"
  else
    bad "install: --wizard non-TTY wrong (rc=$rc6): $(printf '%s' "$out6" | tail -5 | tr '\n' ';')"
  fi
else
  skip "install: --wizard non-TTY" "no Go toolchain — bash fallback has no setup subcommand"
fi

echo "== install-time NVD key prompt (LOCA-259) =="
# LOCA-259 (operator revision): the installer optionally ASKS for the NVD API
# key on an interactive TTY — skippable (Enter), input hidden (read -s), and
# the read is time-bounded so an unattended terminal skips instead of hanging
# the install. The answer is seeded once into $CONF_DIR/nvd.env (mode 600);
# an existing file is never touched. Non-interactive installs (CI, scripts,
# the pre-commit hook) skip the step SILENTLY — the durable remediation
# surface is the `agenty audit` misconfiguration finding instead (the Go
# side, pinned by TestAuditNVDKeyCheck*). Every "key" below is a fake test
# string; a real key never rides this suite.
smoke_sandbox NVD7HOME
NVD7_PROMPT='NVD API key (optional'
NVD7_STORED='NVD API key stored'
NVD7_SKIPNOTE='no API key — request one'
NVD7_WOULD='would ask for the NVD API key'
# The sandboxed env for one install run: a fresh HOME per scenario (the key
# state must not leak between them), the same scrub as every other
# installer sandbox (LOCA-12's DBUS rule included).
nvd7_env() { export HOME="$NVD7HOME/$1" XDG_RUNTIME_DIR="$NVD7HOME/$1/xdg"
  mkdir -p "$XDG_RUNTIME_DIR"
  unset DBUS_SESSION_BUS_ADDRESS AGENTY_CONFIG_HOME
  export AGENTY_VLLM_URL="http://127.0.0.1:9"
  if [[ -n "$SMOKE_GO" ]]; then export AGENTY_GO="$SMOKE_GO"; fi
  export GOCACHE="$SMOKE_GOCACHE"; }
# 1 — non-TTY: the silent-skip contract. The deploy exits 0, seeds no key
# file, and the output carries nothing about the NVD key at all.
out7="$( nvd7_env nontty; "$ROOT/install.sh" --no-enable 2>&1 )"; rc7=$?
if (( rc7 == 0 )) && [[ ! -e "$NVD7HOME/nontty/.config/agenty/nvd.env" ]] \
   && [[ "$out7" != *"$NVD7_PROMPT"* && "$out7" != *"$NVD7_SKIPNOTE"* ]]; then
  ok "install: non-TTY — NVD key step skipped silently, no key file (CI contract)"
else
  bad "install: non-TTY NVD step wrong (rc=$rc7) — prompt/note leaked or a key file appeared"
fi
# 2–5 — the TTY paths, driven through an expect-style pty helper: it waits
# for the prompt text BEFORE sending the answer, so the line discipline's
# echo is already off (read -s) when the answer lands — feeding early would
# echo the fake key into the captured output (a harness artifact the
# never-printed assertion must not trip on). Without python3 these skip —
# the suite stays runnable, like every other PTY check.
if command -v python3 >/dev/null 2>&1; then
  nvd7_pty() { # $1=scenario tag (HOME subdir), $2=answer sent at the prompt, rest=install.sh args
    ( nvd7_env "$1"
      python3 -c '
import os, pty, select, sys, time
answer = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])
out = b""
sent = False
deadline = time.time() + 300
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 1)
    if not r:
        continue
    try:
        chunk = os.read(fd, 4096)
    except OSError:
        break
    if not chunk:
        break
    out += chunk
    sys.stdout.buffer.write(chunk)
    if not sent and b"NVD API key (optional" in out:
        time.sleep(0.5)
        os.write(fd, answer.encode() + b"\n")
        sent = True
_, status = os.waitpid(pid, 0)
sys.exit(status >> 8)
' "$2" "$ROOT/install.sh" "${@:3}" )
  }
  # 2 — a key is pasted: stored once, mode 600, exact content, the stored
  #    note printed — and the key itself NEVER appears in the output.
  out7="$(nvd7_pty key 'smoke-nvd-key-7f3a' --no-enable 2>&1)"; rc7=$?
  if (( rc7 == 0 )) \
     && [[ "$(cat "$NVD7HOME/key/.config/agenty/nvd.env" 2>/dev/null)" == "NVD_API_KEY=smoke-nvd-key-7f3a" ]] \
     && [[ "$(stat -c '%a' "$NVD7HOME/key/.config/agenty/nvd.env" 2>/dev/null)" == "600" ]] \
     && [[ "$out7" == *"$NVD7_STORED"* && "$out7" != *"smoke-nvd-key-7f3a"* ]]; then
    ok "install: TTY — pasted key stored once (mode 600), never echoed"
  else
    bad "install: TTY key storage wrong (rc=$rc7): $(printf '%s' "$out7" | tail -3 | tr '\n' ';')"
  fi
  # 3 — Enter only (the skip path): the prompt appeared, the remediation
  #    note follows, and nothing is stored.
  out7="$(nvd7_pty skip '' --no-enable 2>&1)"; rc7=$?
  if (( rc7 == 0 )) && [[ ! -e "$NVD7HOME/skip/.config/agenty/nvd.env" ]] \
     && [[ "$out7" == *"$NVD7_PROMPT"* && "$out7" == *"$NVD7_SKIPNOTE"* ]]; then
    ok "install: TTY — Enter skips, remediation note printed, nothing stored"
  else
    bad "install: TTY skip path wrong (rc=$rc7): $(printf '%s' "$out7" | tail -3 | tr '\n' ';')"
  fi
  # 4 — seeded once, never overwritten: with a key file already in place
  #    the install neither asks nor touches it (a different answer must not
  #    replace the stored key).
  mkdir -p "$NVD7HOME/seeded/.config/agenty"
  printf 'NVD_API_KEY=first-key\n' > "$NVD7HOME/seeded/.config/agenty/nvd.env"
  chmod 600 "$NVD7HOME/seeded/.config/agenty/nvd.env"
  out7="$(nvd7_pty seeded 'second-key' --no-enable 2>&1)"; rc7=$?
  if (( rc7 == 0 )) && [[ "$(cat "$NVD7HOME/seeded/.config/agenty/nvd.env")" == "NVD_API_KEY=first-key" ]] \
     && [[ "$out7" != *"$NVD7_PROMPT"* ]]; then
    ok "install: TTY with a key already stored — no prompt, the file is untouched"
  else
    bad "install: seeded-once contract wrong (rc=$rc7) — the stored key was re-asked or replaced"
  fi
  # 5 — --dry-run on a TTY: the plan says what would happen; nothing is
  #    stored (dry-run changes nothing — an answered prompt would violate it).
  out7="$(nvd7_pty dry 'smoke-nvd-key-7f3a' --dry-run --no-enable 2>&1)"; rc7=$?
  if (( rc7 == 0 )) && [[ ! -e "$NVD7HOME/dry/.config/agenty/nvd.env" ]] \
     && [[ "$out7" == *"$NVD7_WOULD"* ]]; then
    ok "install: --dry-run TTY — plan note printed, no key stored"
  else
    bad "install: --dry-run NVD step wrong (rc=$rc7): $(printf '%s' "$out7" | tail -3 | tr '\n' ';')"
  fi
else
  skip "install: TTY NVD key prompt" "no python3 for the PTY"
fi

echo "== message drain re-delivery rules (LOCA-135) =="
# The 2026-12-18 live flood: the ready footer is persistent chrome (claude
# shows it mid-turn too), so the drain's mid-turn gate could not tell "idle
# boundary" from "a turn is running" — it re-injected every pass and even
# stamped a false "the REPL is idle" audit line. The fix pins as pure unit
# rules (TestMsgDrain135*): the TRUE busy signal from the pane
# (busy-pattern or idle-markers), a per-message redelivery backoff recorded
# ON the message file (WATCH_MSG_REDELIVER_MIN), and the bounded verify
# read. The end-to-end behavior rides in tests/watcher.sh scenarios S49/S50
# (the watcher suite below); this section is the gate's fast unit side.
# SKIPs cleanly with no toolchain reachable, like the cliui section above.
# Red before the fix (TDD, written before it): the file check catches the
# pins never landing — a missing test file would otherwise read as green.
if [[ ! -f go/cmd/agenty/messages_test.go ]]; then
  bad "go/cmd/agenty/messages_test.go missing — LOCA-135's drain rules have no unit pins"
elif [[ -z "$SMOKE_GO" ]]; then
  skip "message drain rules" "no Go toolchain reachable"
else
  msgdrain_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestMsgDrain135' -count=1) >"$msgdrain_log" 2>&1; then
    ok "drain gates on the true busy signal, backs off honestly, verifies with a bounded read"
  else
    bad "message drain rules failed:"
    sed -n '1,12p' "$msgdrain_log" | sed 's/^/  | /'
  fi
  rm -f "$msgdrain_log"
fi

echo "== submission verify poll rule (LOCA-221) =="
# The 2026-12-22 double delivery: a capability-less adapter (no conv-log-dir)
# has no conversation evidence, its verify window always ran out, and the
# post-window guard then judged a turn that had already FINISHED as "Enter
# lost" — the retry re-typed the prompt into a session that already had it
# (opencode received every task prompt twice; two identical user messages
# 30 s apart in opencode.db). The fix pins as a pure unit rule
# (TestSubmission221*): the per-poll decision (subPoll — the busy signal
# counts as submission evidence ONLY when there is no conv channel) and the
# shipped opencode adapter's busy channel (the recorded mid-work pane reads
# BUSY). The behavioral gate is tests/watcher.sh S60 (single delivery on a
# fast turn) + S35 (never-busy → the honest failure line); this section is
# the gate's fast unit side. SKIPs cleanly with no toolchain reachable, like
# the message-drain section above. Red before the fix (TDD, written before
# it): the file check catches the pins never landing.
if [[ ! -f go/cmd/agenty/actions_test.go ]]; then
  bad "go/cmd/agenty/actions_test.go missing — LOCA-221's poll rule has no unit pins"
elif [[ -z "$SMOKE_GO" ]]; then
  skip "submission verify poll rule" "no Go toolchain reachable"
else
  subpoll_log="$(mktemp)"
  if (cd go && "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSubmission221' -count=1) >"$subpoll_log" 2>&1; then
    ok "verify window counts busy as submission evidence only without a conv channel"
  else
    bad "submission verify poll rule failed:"
    sed -n '1,12p' "$subpoll_log" | sed 's/^/  | /'
  fi
  rm -f "$subpoll_log"
fi

echo "== watcher behavior suite (tests/watcher.sh) =="
# LOCA-10: hermetic behavioral suite for the task-rotation watcher (its own
# sandboxes, stub board/metrics server, private tmux server — never the live
# install). It runs here so the task-end GATE — this whole file, once, clean —
# covers watcher behavior with a single command. The pre-commit hook sets
# AGENTY_SKIP_WATCHER_SUITE=1: commits keep the fast suite only (LOCA-10
# task description); the authoritative gate run still exercises everything.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "watcher behavior suite" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/watcher.sh; then
    ok "watcher behavior suite green"
  else
    bad "watcher behavior suite failed (its output is above)"
  fi
fi

echo "== go watcher parity (tests/go-status-parity.sh) =="
# LOCA-24: the Go port of the rotation watcher must behave like the bash
# oracle on identical fixtures — byte-identical after timestamp
# normalization: the read-only `--status` decision table (fixtures A/B), the
# DRY `--once` write paths (C) and the LIVE autopark churn guard (D — board
# PATCH/POST recorded by the stub server, state files and watch.log compared
# too). Same gate block as the watcher suite (a behavior check with a
# toolchain build step — the pre-commit hook keeps the fast suite only); the
# check SKIPs cleanly on hosts without the Go toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "go watcher parity" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/go-status-parity.sh; then
    ok "go watcher parity green"
  else
    bad "go watcher parity failed (its output is above)"
  fi
fi

echo "== go wrapper parity (tests/go-wrapper-parity.sh) =="
# LOCA-24: the Go port of the `agenty` wrapper CLI must behave like the bash
# oracle bin/agenty on identical fixtures — byte-identical stdout/stderr/rc
# plus artifact snapshots (session marker, claude argv recording, lean MCP
# rewrite): env/arg surface (D), --list rendering (L), spawn paths (S) and
# reattach paths (R), under env -i sandboxes with a stub vLLM HTTP server, a
# stub claude and a private tmux server. The two shell quirks LOCA-24 mirrored
# (the jq -e last-output model check, bash's identity ~ substitution in --list)
# were FIXED on both sides per the operator decision of 2026-12-09 (LOCA-29);
# the harness pins the fixed behavior (whole-list validation, ~/… paths, the
# interactive model picker). Same gate block as the watcher parity — a behavior
# check with a toolchain build step, so the pre-commit hook keeps the fast
# suite only; the check SKIPs cleanly without the toolchain or tmux.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "go wrapper parity" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/go-wrapper-parity.sh; then
    ok "go wrapper parity green"
  else
    bad "go wrapper parity failed (its output is above)"
  fi
fi

echo "== notify event stream (tests/notify.sh) =="
# LOCA-124: the event stream's hermetic proof (docs/PLAN-notifications.md
# §2.1) — one JSON line per notable event with all eight fields, rotation
# caps the file, the config-file gate controls automatic emission, engine
# transitions emit on flips only, a failing emitter never fails the
# surrounding decision path, the CLI refuses bad input, and the panel/API
# faces refuse unauthenticated callers. Same gate block as the parity
# harnesses — a behavior check with a toolchain build step, so the
# pre-commit hook keeps the fast suite only; SKIPs cleanly without a
# toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "notify event stream" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/notify.sh; then
    ok "notify event stream green"
  else
    bad "notify event stream failed (its output is above)"
  fi
fi

echo "== self-audit findings + CLI (tests/audit.sh) =="
# LOCA-248: the self-monitoring foundation's hermetic proof (docs/
# PLAN-self-monitoring.md §2.2) — the findings store (JSONL log with its
# patch dir and scan records, malformed lines rejected at ingest with a
# logged reason), the `agenty audit` CLI (list grouped by severity and
# marking seen, apply with git apply --check first, dismiss, --json), and
# the dim hint line under other status-rendering commands. Same gate block
# as the notify suite — a behavior check with a toolchain build step, so
# the pre-commit hook keeps the fast suite only; SKIPs cleanly without a
# toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "self-audit findings + CLI" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/audit.sh; then
    ok "self-audit findings + CLI green"
  else
    bad "self-audit findings + CLI failed (its output is above)"
  fi
fi

echo "== go agent defaults (tests/go-agent-defaults.sh) =="
# LOCA-65: the claude-code extraction's own proof, beyond the parity
# harnesses — (1) default identity + drift guard: the same --in-session run
# with no agents.json (compiled-in shipped defaults) and with the shipped
# agents tree selected must record a byte-identical claude invocation and
# identical stdout/stderr (resolution adds no output), spot-pinned to today's
# launch contract; (2) consumption: a fixture adapter with a foreign binary
# and STUB_* env roles, selected through agents.json on a PATH with no
# claude at all, must be exec'd with adapter-declared argv/env only. Same
# gate block as the parity suites; SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "go agent defaults" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/go-agent-defaults.sh; then
    ok "go agent defaults green"
  else
    bad "go agent defaults failed (its output is above)"
  fi
fi

echo "== go endpoint env mapping (tests/go-endpoint-env.sh) =="
# LOCA-73: the resolved endpoint must drive the launch env, and nothing else
# may. A stub registry endpoint (key from a named env var, pinned model)
# must reach the agent through the adapter's env-roles with the stub's URL,
# key value and pin — never the localhost:8000 default, never the placeholder
# key; a refusing registry dies naming every candidate; a key-less endpoint is
# refused by name; and the AGENTY_VLLM_URL escape hatch still wins before any
# file is read (the parity contract). Same gate block as the parity suites;
# SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "go endpoint env mapping" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/go-endpoint-env.sh; then
    ok "go endpoint env mapping green"
  else
    bad "go endpoint env mapping failed (its output is above)"
  fi
fi

echo "== endpoints e2e journey (tests/go-endpoints-e2e.sh) =="
# LOCA-78: the configurable-endpoint story's end-to-end verification. ONE stub
# openai-compatible endpoint, added and selected through the CLI in a throwaway
# sandbox, then every surface proves it resolves and uses THAT registry — the
# spawn env through the agent adapter, the watcher probe with its honest
# degradation for a flavor without metrics, the wizard engine step, the panel
# Endpoints screen, and `endpoints current` / `check`. Then the negative
# control: stub DOWN, every surface refuses naming every candidate and why,
# and the anthropic row still reads *unprobed*. Same gate block as the parity
# suites; SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "endpoints e2e journey" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/go-endpoints-e2e.sh; then
    ok "endpoints e2e journey green"
  else
    bad "endpoints e2e journey failed (its output is above)"
  fi
fi

echo "== skills catalog web UI (LOCA-154) =="
# LOCA-154 (story LOCA-148, docs/PLAN-skills-catalog.md §3.6): the browser
# faces of the catalog — the Workflows and Skills screens' API
# (GET/PUT/DELETE /api/workflows[/{name}], the same for /api/skills, the
# compose preview and attach/detach), pinned here at the Go level against
# throwaway catalogs: the routes authenticate (401 unauthenticated) and
# JSON-guard (415), a PUT on a shipped name writes the user overlay with the
# seed byte-identical, the compose preview's sections join to exactly the
# engine's Compose() bytes, and the write side refuses what the CLI refuses
# (bad names, unknown references, extends cycles) without writing anything.
# The ui-mux mount and the live-binary end-to-end (overlay hash, compose
# byte-compare against `agenty workflows compose`) ride tests/panel.sh, the
# suite below. LOCA-167 (O2 of story LOCA-164) added
# TestSkillsWebComposePointerSection: the compose preview labels the strict
# pointer block as its own section over the engine's bytes. Same gate block
# as the engine/CLI sections — one package, -run-filtered, warm GOCACHE: fast
# on the commit path. Red until the web UI lands (TDD).
if [[ -z "$SMOKE_GO" || "${TOOLS_BUILT:-0}" != 1 ]]; then
  skip "skills catalog web UI" "no Go toolchain reachable"
else
  SWU_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestSkillsWeb' -count=1 -v ) >"$SWU_LOG" 2>&1; then
    swu_rc=0
  else
    swu_rc=1
  fi
  if (( swu_rc != 0 )); then
    bad "skills catalog web UI: go test failed — $(tail -5 "$SWU_LOG" | tr '\n' ';')"
  fi
  for swu_tn in TestSkillsWebPutOverlaySeedUntouched \
                TestSkillsWebPutCreateUser \
                TestSkillsWebPutRefusals \
                TestSkillsWebComposeSectionsByteIdentity \
                TestSkillsWebUsedBy \
                TestSkillsWebRoutes401 \
                TestSkillsWebJsonGuard \
                TestSkillsWebUiMount \
                TestSkillsWebHandlerShapes \
                TestSkillsWebOverlayNote \
                TestSkillsWebEntryTools \
                TestSkillsWebComposePointerSection; do
    if grep -q -- "--- PASS: $swu_tn" "$SWU_LOG"; then
      ok "skills catalog web UI: $swu_tn"
    else
      bad "skills catalog web UI: $swu_tn missing or not passing (red until the web UI lands)"
    fi
  done
  rm -f "$SWU_LOG"
fi

echo "== panel behavior suite (tests/panel.sh) =="
# LOCA-30: hermetic behavior suite for the `agenty panel` settings-panel
# backend (sandboxed HOME, fake sudo on PATH, throwaway port — never the live
# install). Same gate block as the parity suites: a behavior check with a
# toolchain build step, so the pre-commit hook keeps the fast suite only;
# the check SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "panel behavior suite" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/panel.sh; then
    ok "panel behavior suite green"
  else
    bad "panel behavior suite failed (its output is above)"
  fi
fi

echo "== web UI server suite (tests/ui.sh) =="
# LOCA-87: hermetic behavior suite for the `agenty ui` web-UI server (bind
# guard, TLS posture, PAM login, health — sandboxed HOME, fake sudo on PATH,
# throwaway ports, never the live install). Same gate block as the panel
# suite: a behavior check with a toolchain build step, so the pre-commit hook
# keeps the fast suite only; the check SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "web UI server suite" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/ui.sh; then
    ok "web UI server suite green"
  else
    bad "web UI server suite failed (its output is above)"
  fi
fi

echo "== builder face suite (tests/builder.sh) =="
# LOCA-180: hermetic behavior suite for `agenty builder` (the standalone
# builder face: screen, API round-trip against the builder core, clean SIGTERM/
# SIGINT stops, the background session — sandboxed HOME, throwaway ports,
# never the live install). Same gate block as the panel and ui suites: a
# behavior check with a toolchain build step, so the pre-commit hook keeps the
# fast suite only; the check SKIPs cleanly without the toolchain.
if [[ "${AGENTY_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "builder face suite" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/builder.sh; then
    ok "builder face suite green"
  else
    bad "builder face suite failed (its output is above)"
  fi
fi

echo "== web UI voice (LOCA-102) =="
# LOCA-102 (story LOCA-97 outcome 5, PLAN-cli-ux-guidance §3.6, doop frame
# 32): the web face speaks the framework's voice in its own medium — the
# sign-in card states what the product does before the password is typed,
# the screens carry no internal register (LOCA story references, mechanism
# names), and the brand mark is the CLI banner's amber wordmark identity so
# the two faces read as one product. The shell's copy lives in the repo, so
# these static checks guard it without serving anything.
UIWEB=go/cmd/agenty/webui
# The sign-in card gains the one-line product statement (frame 32's wording)
# and it, with the bind/transport line, sits before the password field —
# guidance arrives before the secret, not after.
if grep -q "Monitor and steer your local agent sessions from anywhere." "$UIWEB/index.html"; then
  ok "sign-in card states what the product does (frame 32)"
else
  bad "sign-in card lacks the one-line product statement"
fi
guide_ln=$(grep -n "Monitor and steer" "$UIWEB/index.html" | head -1 | cut -d: -f1)
bind_ln=$(grep -n 'class="login-bind"' "$UIWEB/index.html" | head -1 | cut -d: -f1)
pass_ln=$(grep -n 'id="login-pass"' "$UIWEB/index.html" | head -1 | cut -d: -f1)
if [[ -n $guide_ln && -n $bind_ln && -n $pass_ln && $guide_ln -lt $pass_ln && $bind_ln -lt $pass_ln ]]; then
  ok "product statement and bind/transport line precede the password field"
else
  bad "the guidance (statement or bind line) does not precede the password field"
fi
# The wording audit: no internal register in the visible copy. The machine
# account is named in plain words (frame 32's note); PAM is the mechanism
# underneath and stays in the code, out of the screen. The daemon screen's
# `LOCA-<number>` queue prefix is a board-data identifier (the
# operator-pinned board identity, not prose), so the audit pins prose
# references — not that rendered number.
if grep -q "via PAM\|system PAM stack\|PAM · OS credentials" "$UIWEB/index.html" "$UIWEB/app.js"; then
  bad "a screen still names the PAM mechanism (LOCA-102 wording audit)"
else
  ok "no mechanism name in the screen copy (wording audit)"
fi
# Code comments may cite LOCA references (the repo's convention for why a
# line exists); the audit targets screen copy, so both faces are stripped
# of their comment syntax before the grep: app.js loses its full-line `//`
# comments, index.html loses its <!-- ... --> spans. The HTML strip is
# stateful (multi-line AND inline comments) — a one-line sed range would
# eat real copy that shares a line with a comment (line 208's <main> does).
# LOCA-158 hit the asymmetry: the Configure nav's HTML comment cites
# "(LOCA-91: ...)" as prose inside a comment, which is convention, not copy.
idx_copy="$(awk '
  BEGIN { in_c = 0 }
  {
    s = $0; out = ""
    if (in_c) {
      if ((j = index(s, "-->")) > 0) { s = substr(s, j + 3); in_c = 0 } else next
    }
    while ((i = index(s, "<!--")) > 0) {
      out = out substr(s, 1, i - 1)
      s = substr(s, i + 4)
      if ((j = index(s, "-->")) > 0) { s = substr(s, j + 3) }
      else { in_c = 1; s = ""; break }
    }
    print out s
  }' "$UIWEB/index.html")"
if printf '%s\n' "$idx_copy" | grep -q "(LOCA-" \
   || grep -vE '^[[:space:]]*//' "$UIWEB/app.js" | grep -q "(LOCA-"; then
  bad "a screen copy still carries a LOCA story reference (LOCA-102 wording audit)"
else
  ok "no LOCA story reference in the screen copy (wording audit)"
fi
if grep -q "fail closed\|fail-closed\|warn-and-allow" "$UIWEB/index.html" "$UIWEB/app.js" "$UIWEB/app.css"; then
  bad "a web surface still carries mechanism history in its copy (LOCA-102)"
else
  ok "no mechanism history in the web copy"
fi
# The brand mark is the Facet tile (LOCA-200, doop frame 54): the amber diamond
# with the terminal caret knocked out, on the near-black ground — the same mark
# the README logo, the favicon and the repo icon carry. The shell's brand rows
# load it from /ui/brand.svg; the amber wordmark identity (R3) stays beside it,
# so both faces still read as one product.
if awk '/^\.brand-mark \{/,/\}/' "$UIWEB/app.css" | grep -q "/ui/brand.svg"; then
  ok "brand mark is the Facet tile served from /ui/brand.svg"
else
  bad "brand mark deviates from the Facet tile (LOCA-200)"
fi
if awk '/^\.login-brand \{/,/\}/' "$UIWEB/app.css" | grep -q "var(--color-accent)" \
   && awk '/^\.sb-logo \{/,/\}/' "$UIWEB/app.css" | grep -q "var(--color-accent)"; then
  ok "both brand rows carry the amber wordmark (one product with the CLI)"
else
  bad "a brand row is not the CLI banner's amber wordmark"
fi

echo "== web UI username privacy (LOCA-137) =="
# The shell document is served to unauthenticated visitors (the login card
# is always part of it), so the machine account name must never appear in
# it: no value prefill on the login form, and no server-rendered username
# in the hidden app scaffold either. The signed-in sidebar takes the name
# from the /api/session probe (app.js); the hostname stays — it is not a
# credential and the login card names the machine by it. The render-level
# proof lives in TestLoginNoUsernamePrefill (ui_test.go); these static pins
# guard the template source in the fast suite.
if grep -A1 'id="login-user"' "$UIWEB/index.html" | grep -q 'value='; then
  bad "the login username input still carries a value prefill (LOCA-137)"
else
  ok "the login username input carries no prefill (LOCA-137)"
fi
if grep -q '{{\.User}}\|{{\.UserInit}}' "$UIWEB/index.html"; then
  bad "the shell still server-renders the machine username (LOCA-137)"
else
  ok "the shell never server-renders the username (LOCA-137)"
fi
# LOCA-45's `<user> @ <host>` sidebar shape is kept client-side (LOCA-137
# moved it out of the served document): pin that app.js fills the footer
# and keeps the separator, so the shape cannot be dropped silently.
if grep -q "sb-uname" "$UIWEB/app.js" && grep -q "' @ '" "$UIWEB/app.js"; then
  ok "the sidebar user @ host line is assembled client-side (LOCA-45 shape kept)"
else
  bad "the client-side sidebar fill lost the user @ host shape (LOCA-45/137)"
fi

echo "== web UI mobile layout (LOCA-122) =="
# The phone screenshot that opened LOCA-122 showed the fixed 240px sidebar
# eating a phone viewport and clipping the screen content beside it. The
# shell answers with a drawer: below 900px the sidebar leaves the flow and
# a topbar menu button slides it in over a scrim (doop frames 38/39); the
# stat grid drops to one column below 640px so long notes keep a single
# reading lane. The shell and its stylesheet live in the repo, so these
# static checks guard the behavior without serving anything — the pattern
# the LOCA-102 voice checks above set.
if grep -q 'id="nav-toggle"' "$UIWEB/index.html" \
   && grep -q 'id="nav-backdrop"' "$UIWEB/index.html" \
   && grep -q 'class="app-body"' "$UIWEB/index.html"; then
  ok "phone shell carries the topbar menu button, the scrim and the drawer wrapper"
else
  bad "phone shell lacks its topbar menu button / scrim / drawer wrapper"
fi
if grep -q "^\.topbar { display: none; }" "$UIWEB/app.css"; then
  ok "topbar is desktop-hidden — the sidebar owns the shell above 900px"
else
  bad "topbar is not desktop-hidden (the drawer shell leaks onto desktop)"
fi
if grep -q "\.sidebar { position: fixed;" "$UIWEB/app.css" \
   && grep -q "translateX(-105%)" "$UIWEB/app.css" \
   && grep -q "body.nav-open .sidebar { transform: translateX(0);" "$UIWEB/app.css"; then
  ok "sidebar becomes an off-canvas drawer behind body.nav-open"
else
  bad "sidebar does not become an off-canvas drawer (LOCA-122)"
fi
if grep -q "nav-open" "$UIWEB/app.js" \
   && grep -q "'#nav-backdrop'" "$UIWEB/app.js"; then
  ok "the menu button and the scrim are wired to open and close the drawer"
else
  bad "drawer is not wired (menu button / scrim dead)"
fi
if grep -A 6 "@media (max-width: 640px)" "$UIWEB/app.css" \
   | grep -q "\.stat-grid { grid-template-columns: 1fr; }"; then
  ok "stat grid drops to one column on a phone (single reading lane)"
else
  bad "stat grid does not drop to one column on a phone"
fi

echo "== sessions screen phone overflow (LOCA-136) =="
# LOCA-134's live phone verification found the Sessions screen panning
# sideways at 390px: the 1100px query collapses .sess-layout to a bare 1fr,
# and a 1fr track's automatic minimum is min-content — the detail column's
# widest unbreakable token (tmux tail lines, marker paths, tool-chip
# summaries) set the column width, and nothing inside clipped or scrolled.
# The fix has three parts, and the static greps below pin each one: the
# collapse uses a track that may shrink (minmax(0, 1fr)), the track children
# carry min-width: 0, and the long-line containers handle their own wide
# content — the terminal tail scrolls (overflow-x), trace rows and marker
# values wrap (overflow-wrap: anywhere), tool chips shrink into their
# ellipsis (min-width: 0). Same static pattern as the LOCA-122 checks: the
# stylesheet lives in the repo, so these guard the mechanism without
# serving anything; the phone-width behaviour itself was verified live
# (document.scrollWidth === innerWidth at 360/390/412px) for the task.
if grep -q "@media (max-width: 1100px) { .sess-layout { grid-template-columns: minmax(0, 1fr); } }" "$UIWEB/app.css"; then
  ok "sessions layout collapses to a track that may shrink below its content"
else
  bad "sessions layout still collapses to a bare 1fr — the min-content blowout is back (LOCA-136)"
fi
if grep -q "^\.sess-list, \.sess-detail { min-width: 0; }" "$UIWEB/app.css"; then
  ok "sessions grid children may shrink below min-content (min-width: 0)"
else
  bad "sessions grid children lack min-width: 0 — the detail column still sets the track"
fi
if awk '/^\.logtail \{/,/\}/' "$UIWEB/app.css" | grep -q "overflow-x: auto"; then
  ok "the terminal tail scrolls inside its own box instead of widening the grid"
else
  bad "logtail has no overflow-x — long terminal lines still stretch the page"
fi
if grep "^\.tr-msg {" "$UIWEB/app.css" | grep -q "min-width: 0; overflow-wrap: anywhere"; then
  ok "decision-trace messages wrap inside their row"
else
  bad "a long trace message can still widen the detail column"
fi
if awk '/^\.mb-value \{/,/\}/' "$UIWEB/app.css" | grep -q "overflow-wrap: anywhere"; then
  ok "marker values (paths, hashes) wrap instead of forcing the marker grid wide"
else
  bad "marker values lack overflow-wrap: anywhere — long paths widen the grid"
fi
if awk '/^\.tx-chip \{/,/\}/' "$UIWEB/app.css" | grep -q "min-width: 0" \
   && awk '/^\.tx-chip-sum \{/,/\}/' "$UIWEB/app.css" | grep -q "min-width: 0"; then
  ok "tool chips shrink into their ellipsis instead of sizing the transcript column"
else
  bad "tool chips cannot shrink — a nowrap summary still forces the track wide"
fi

echo "== workflow builder schema (LOCA-178) =="
# LOCA-178 (story LOCA-177, docs/PLAN-workflow-builder.md §3.1): the flow
# graph schema every builder face validates against — the versioned JSON
# document (agenty.flow/v1), the tolerant load/save pair and the validator's
# six violation classes. The Go tests below pin the contract with real
# fixtures: one fully valid flow (zero findings), one fixture per violation
# class (orphan, unknown branch label — on a condition and on a node that
# declares no branches — unreachable end, missing start, cycle through a
# non-loop block, duplicate id), a loop-only cycle that must stay silent
# (the loop's repetition mechanism), the plan's JSON example round-tripping
# byte-stably, unknown fields at document/node/branch/edge level surviving
# the load → save round-trip, the parse-error family (invalid JSON, missing
# or wrong schema version) and the file load/save pair. Not behind the
# watcher-suite skip flag (one package, -run-filtered — fast on the commit
# path); "no tests to run" must not count as green, so every test name gets
# a PASS line.
if [[ -z "$SMOKE_GO" ]]; then
  skip "workflow builder schema" "no Go toolchain reachable"
else
  BSC_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestBuilderSchema' -count=1 -v ) >"$BSC_LOG" 2>&1; then
    bsc_rc=0
  else
    bsc_rc=1
  fi
  bsc_fail=0
  if (( bsc_rc != 0 )); then
    bad "workflow builder schema: go test failed — $(tail -5 "$BSC_LOG" | tr '\n' ';')"
    bsc_fail=1
  fi
  for bsc_tn in TestBuilderSchemaValidFixture \
                TestBuilderSchemaValidateClean \
                TestBuilderSchemaViolationOrphan \
                TestBuilderSchemaViolationUnknownBranch \
                TestBuilderSchemaViolationUnknownBranchOnNonCondition \
                TestBuilderSchemaViolationUnreachableEnd \
                TestBuilderSchemaViolationMissingStart \
                TestBuilderSchemaViolationCycle \
                TestBuilderSchemaLoopCycleAllowed \
                TestBuilderSchemaViolationDuplicateId \
                TestBuilderSchemaRoundTripByteStable \
                TestBuilderSchemaRoundTripUnknownFields \
                TestBuilderSchemaParseErrors \
                TestBuilderSchemaLoadSaveFile; do
    if grep -q -- "--- PASS: $bsc_tn" "$BSC_LOG"; then
      ok "workflow builder schema: $bsc_tn"
    else
      bad "workflow builder schema: $bsc_tn missing or not passing (red until the schema lands)"
      bsc_fail=1
    fi
  done
  rm -f "$BSC_LOG"
  (( bsc_fail == 0 )) && ok "workflow builder schema contract pinned (LOCA-178)"
fi

echo "== workflow builder core (LOCA-179) =="
# LOCA-179 (story LOCA-177, docs/PLAN-workflow-builder.md §3.2–§3.3): the
# builder core every face shares — the two storage scopes (project
# <confDir>/projects/<key>/flows — LOCA-185 moved it out of the checkout so
# creating a flow never dirties a repo — and global ~/.config/agenty/flows,
# env overrides) with their origin markers, list/show/new/delete under the
# seed-never-edited rule,
# the verdict-line parser (strict JSON, exactly one line — happy path,
# unparseable, off-label), the compiler pinned byte-for-byte by a golden file
# AND proven to compose through the catalog engine unchanged (the compiled
# file is a normal workflow), the compile refusal on an invalid graph, and the
# reference walker's loop cap (the cap ends the loop even when the verdict
# never flips). Not behind the watcher-suite skip flag (one package,
# -run-filtered — fast on the commit path); "no tests to run" must not count
# as green, so every test name gets a PASS line.
if [[ -z "$SMOKE_GO" ]]; then
  skip "workflow builder core" "no Go toolchain reachable"
else
  BCC_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestBuilderCore' -count=1 -v ) >"$BCC_LOG" 2>&1; then
    bcc_rc=0
  else
    bcc_rc=1
  fi
  bcc_fail=0
  if (( bcc_rc != 0 )); then
    bad "workflow builder core: go test failed — $(tail -5 "$BCC_LOG" | tr '\n' ';')"
    bcc_fail=1
  fi
  for bcc_tn in TestBuilderCoreScopes \
                TestBuilderCoreProjectScopeLocation \
                TestBuilderCoreProjectScopeUnconfigured \
                TestBuilderCoreCRUD \
                TestBuilderCoreSeedNeverEdited \
                TestBuilderCoreVerdictParse \
                TestBuilderCoreCompileGolden \
                TestBuilderCoreCompileRefusesInvalid \
                TestBuilderCoreComposeRoundTrip \
                TestBuilderCoreLoopCap \
                TestBuilderCoreSimulateCondition; do
    if grep -q -- "--- PASS: $bcc_tn" "$BCC_LOG"; then
      ok "workflow builder core: $bcc_tn"
    else
      bad "workflow builder core: $bcc_tn missing or not passing (red until the core lands)"
      bcc_fail=1
    fi
  done
  rm -f "$BCC_LOG"
  (( bcc_fail == 0 )) && ok "workflow builder core contract pinned (LOCA-179)"
fi

echo "== export & share (LOCA-183) =="
# LOCA-183 (story LOCA-177, docs/PLAN-workflow-builder.md §3.8): the portable
# bundle face every catalog shares — one agenty.export/v1 file per exported
# item with the whole content inline, export read-only on seeds too, import
# that validates and copy-writes with the "<name> (imported)" collision rule
# and never overwrites. The Go tests below pin the contract with real
# fixtures: a flow round-trips graph-for-graph, a workflow and a skill
# round-trip byte-for-byte, a shipped seed exports as itself and stays
# untouched, the collision chain runs imported → imported 2 → …, and every
# broken bundle shape (not JSON, wrong marker, wrong kind, nameless, path
# separator, foreign schema, markdown-less or unparseable item) is refused —
# a refused import leaves nothing behind. LOCA-186 extends the face to the
# web UI's two export buttons: the list row's download (GET ?bundle=1) and
# the editor's (POST /export) both answer the same bundle, the pin checks
# the envelope AND that `agenty flows import` takes the payload back. Not
# behind the watcher-suite skip flag (one package, -run-filtered — fast on
# the commit path); "no tests to run" must not count as green, so every test
# name gets a PASS line.
if [[ -z "$SMOKE_GO" ]]; then
  skip "export & share" "no Go toolchain reachable"
else
  ESC_LOG="$(mktemp)"
  if ( cd "$ROOT/go" && GOCACHE="$SMOKE_GOCACHE" GOPROXY=off CGO_ENABLED=0 \
         "$SMOKE_GO" test ./cmd/agenty/ -run 'TestExportShare' -count=1 -v ) >"$ESC_LOG" 2>&1; then
    esc_rc=0
  else
    esc_rc=1
  fi
  esc_fail=0
  if (( esc_rc != 0 )); then
    bad "export & share: go test failed — $(tail -5 "$ESC_LOG" | tr '\n' ';')"
    esc_fail=1
  fi
  for esc_tn in TestExportShareFlowRoundTrip \
                TestExportShareWorkflowRoundTrip \
                TestExportShareSkillRoundTrip \
                TestExportShareSeedExportUntouched \
                TestExportShareCollision \
                TestExportShareValidation \
                TestExportShareWebUIBundleDownload \
                TestExportShareWebUIBundleExport; do
    if grep -q -- "--- PASS: $esc_tn" "$ESC_LOG"; then
      ok "export & share: $esc_tn"
    else
      bad "export & share: $esc_tn missing or not passing (red until the bundle face lands)"
      esc_fail=1
    fi
  done
  rm -f "$ESC_LOG"
  (( esc_fail == 0 )) && ok "export & share contract pinned (LOCA-183)"
fi

echo "== host repo untouched (LOCA-226) =="
# The snapshot taken near the top: the suite is hermetic, so the host repo's
# config and HEAD must be exactly what they were at suite start. A diff here
# means a fixture (or anything else) wrote into the host repo during the run —
# the LOCA-226 pollution shape, caught at the gate instead of after the fact.
hcfg226_name2="$(git config --local user.name 2>/dev/null || true)"
hcfg226_email2="$(git config --local user.email 2>/dev/null || true)"
hcfg226_bare2="$(git config --local core.bare 2>/dev/null || true)"
hcfg226_head2="$(git rev-parse HEAD 2>/dev/null || true)"
if [[ "$hcfg226_name2" == "$hcfg226_name" && "$hcfg226_email2" == "$hcfg226_email" \
      && "$hcfg226_bare2" == "$hcfg226_bare" && "$hcfg226_head2" == "$hcfg226_head" ]]; then
  ok "host repo config/HEAD untouched by the suite run (LOCA-226)"
else
  bad "host repo state changed during the run (LOCA-226): user.name '$hcfg226_name'→'$hcfg226_name2', email '$hcfg226_email'→'$hcfg226_email2', core.bare '$hcfg226_bare'→'$hcfg226_bare2', HEAD '$hcfg226_head'→'$hcfg226_head2'"
fi

echo
printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"
[[ $FAIL -eq 0 ]] || exit 1
exit 0