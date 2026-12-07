#!/usr/bin/env bash
#
# tests/smoke.sh — the verification gate for the local-claude framework.
#
# This suite IS the pipeline: it is what the pre-commit hook runs on every
# commit (minus the watcher behavior suite — the hook sets
# LOCAL_CLAUDE_SKIP_WATCHER_SUITE=1 so commits stay on the fast checks), and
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

PASS=0; FAIL=0; SKIP=0
ok()   { PASS=$((PASS+1)); printf 'PASS  %s\n' "$*"; }
bad()  { FAIL=$((FAIL+1)); printf 'FAIL  %s\n' "$*"; }
skip() { SKIP=$((SKIP+1)); printf 'SKIP  %s — %s\n' "$1" "$2"; }

SCRIPTS=(bin/local-claude watchers/task-rotation/watch.sh install.sh uninstall.sh
         tests/smoke.sh tests/watcher.sh .githooks/pre-commit)

echo "== syntax =="
for f in "${SCRIPTS[@]}"; do
  if [[ ! -f "$f" ]]; then bad "missing script: $f"; continue; fi
  if bash -n "$f" 2>/dev/null; then ok "bash -n $f"; else bad "bash -n $f"; fi
done

echo "== executable bits =="
for f in bin/local-claude watchers/task-rotation/watch.sh install.sh uninstall.sh .githooks/pre-commit; do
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

echo "== engineering-ruleset skeleton (LOCA-7) =="
# templates/CLAUDE.skeleton.md is the shared engineering ruleset every
# watcher-managed project is built from (LOCA-7; docs/ROADMAP.md §2). This
# check guards that it exists and still carries the universal sections and
# placeholders a project application needs — a skeleton missing any of them
# silently under-specifies every project derived from it. Red until the
# skeleton lands (TDD, written before templates/CLAUDE.skeleton.md).
skel="templates/CLAUDE.skeleton.md"
if [[ ! -f "$skel" ]]; then
  bad "skeleton template missing: $skel"
else
  for marker in '<PROJECT>' '{{BOARD_WORKFLOW}}' '## Workflow' \
                '## Paca Board Workflow' '## Code Review' '## MCP Artifacts' \
                '## Context Window Monitoring' '### Session handoff protocol' \
                '## Commands' '## Code Conventions' '## Verification pipeline & Test Quality' \
                '## Git Flow' '## Deploy' '## Ground rules & safety' \
                'list_task_statuses' 'HANDOFF.md'; do
    if grep -qF -- "$marker" "$skel"; then
      ok "skeleton carries: $marker"
    else
      bad "skeleton missing required marker: $marker"
    fi
  done
fi

echo "== installer & uninstaller (sandboxed HOME) =="
TMPHOME="$(mktemp -d)"
trap 'rm -rf "$TMPHOME"' EXIT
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
    # gate's daemon-reload at 11:54:46 and "Stopping local-claude-watch" at
    # 11:54:47, one second after the commit landed.
    unset DBUS_SESSION_BUS_ADDRESS
    unset LOCAL_CLAUDE_CONFIG_HOME
    # connection-refused instantly: keeps the preflight probe hermetic+fast
    export LOCAL_CLAUDE_VLLM_URL="http://127.0.0.1:9"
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

sandbox "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "copy-mode install exits 0" || bad "copy-mode install exited non-zero"
[[ -x "$TMPHOME/.local/bin/local-claude" ]] \
  && ok "copy mode: wrapper installed"   || bad "copy mode: wrapper missing/not executable"
[[ -x "$TMPHOME/.local/share/local-claude/watch.sh" ]] \
  && ok "copy mode: watcher installed"   || bad "copy mode: watcher missing/not executable"
[[ -f "$TMPHOME/.config/local-claude/watch.conf" ]] \
  && ok "copy mode: watch.conf seeded"  || bad "copy mode: watch.conf not seeded"
[[ -f "$TMPHOME/.config/local-claude/prompt-pull.md" ]] \
  && ok "copy mode: prompts seeded"      || bad "copy mode: prompts not seeded"
[[ ! -e "$TMPHOME/.config/local-claude/mcp-keep.json" ]] \
  && ok "copy mode: secret file NOT seeded" || bad "copy mode: installer seeded mcp-keep.json"

sandbox "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "second install exits 0" || bad "second install exited non-zero"
if find "$TMPHOME" -name '*.bak-pre-repo-*' 2>/dev/null | grep -q .; then
  bad "second run created backups — install is not idempotent"
else
  ok "second run idempotent (no backups created)"
fi

sandbox "$ROOT/install.sh" --link --no-enable >/dev/null 2>&1 \
  && ok "link-mode install exits 0" || bad "link-mode install exited non-zero"
if [[ -L "$TMPHOME/.local/bin/local-claude" ]] \
   && [[ "$(readlink -f "$TMPHOME/.local/bin/local-claude")" == "$ROOT/bin/local-claude" ]]; then
  ok "link mode: wrapper symlinked at the repo"
else
  bad "link mode: wrapper not symlinked at the repo"
fi
if [[ -L "$TMPHOME/.local/share/local-claude/watch.sh" ]] \
   && [[ "$(readlink -f "$TMPHOME/.local/share/local-claude/watch.sh")" == "$ROOT/watchers/task-rotation/watch.sh" ]]; then
  ok "link mode: watcher symlinked at the repo"
else
  bad "link mode: watcher not symlinked at the repo"
fi

sandbox "$ROOT/uninstall.sh" >/dev/null 2>&1 \
  && ok "uninstall exits 0" || bad "uninstall exited non-zero"
[[ ! -e "$TMPHOME/.local/bin/local-claude" ]] \
  && ok "uninstall: repo link removed"  || bad "uninstall: wrapper still present"
[[ -f "$TMPHOME/.config/local-claude/watch.conf" ]] \
  && ok "uninstall: config kept"         || bad "uninstall: config was removed"

echo "== link→copy transition (sandboxed HOME #2) =="
# The machine's default mode is copy (repo = source only). A copy-mode run
# must REPLACE a correct symlink with a real deployed copy — the old
# "already in place" check accepted the symlink and silently kept the repo
# tree live. Second sandbox so the uninstall semantics above stay intact.
TMPHOME2="$(mktemp -d)"
trap 'rm -rf "$TMPHOME" "$TMPHOME2"' EXIT
sandbox2() {
  ( export HOME="$TMPHOME2" XDG_RUNTIME_DIR="$TMPHOME2/xdg"
    mkdir -p "$XDG_RUNTIME_DIR"
    # LOCA-12 (incident 2026-12-07): same DBUS leak vector as sandbox().
    unset DBUS_SESSION_BUS_ADDRESS
    unset LOCAL_CLAUDE_CONFIG_HOME
    export LOCAL_CLAUDE_VLLM_URL="http://127.0.0.1:9"
    "$@" )
}
sandbox2 "$ROOT/install.sh" --link --no-enable >/dev/null 2>&1 \
  && ok "transition setup: link install exits 0" || bad "transition setup: link install exited non-zero"
sandbox2 "$ROOT/install.sh" --no-enable >/dev/null 2>&1 \
  && ok "copy-mode re-install over link exits 0" || bad "copy-mode re-install over link exited non-zero"
link_left=0
for f in ".local/bin/local-claude" ".local/share/local-claude/watch.sh"; do
  [[ -L "$TMPHOME2/$f" ]] && { bad "copy-mode run left a symlink: $f"; link_left=1; }
done
if (( link_left == 0 )) \
   && cmp -s "$ROOT/bin/local-claude" "$TMPHOME2/.local/bin/local-claude" \
   && cmp -s "$ROOT/watchers/task-rotation/watch.sh" "$TMPHOME2/.local/share/local-claude/watch.sh"; then
  ok "link→copy transition deployed identical real files (no symlinks)"
else
  bad "link→copy transition: deployed files missing or differ from the repo"
fi

echo "== live probes (optional) =="
if curl -fsS --max-time 3 "${LOCAL_CLAUDE_VLLM_URL:-http://localhost:8000}/v1/models" >/dev/null 2>&1; then
  if bash bin/local-claude --list-models >/dev/null 2>&1; then
    ok "wrapper lists models from the live engine"
  else
    bad "wrapper --list-models failed against the live engine"
  fi
else
  skip "wrapper live probe" "no model engine reachable"
fi

echo "== watcher behavior suite (tests/watcher.sh) =="
# LOCA-10: hermetic behavioral suite for the task-rotation watcher (its own
# sandboxes, stub board/metrics server, private tmux server — never the live
# install). It runs here so the task-end GATE — this whole file, once, clean —
# covers watcher behavior with a single command. The pre-commit hook sets
# LOCAL_CLAUDE_SKIP_WATCHER_SUITE=1: commits keep the fast suite only (LOCA-10
# task description); the authoritative gate run still exercises everything.
if [[ "${LOCAL_CLAUDE_SKIP_WATCHER_SUITE:-0}" == "1" ]]; then
  skip "watcher behavior suite" "caller keeps the fast suite only (pre-commit)"
else
  if bash tests/watcher.sh; then
    ok "watcher behavior suite green"
  else
    bad "watcher behavior suite failed (its output is above)"
  fi
fi

echo
printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"
[[ $FAIL -eq 0 ]] || exit 1
exit 0