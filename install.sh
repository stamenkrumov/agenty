#!/usr/bin/env bash
#
# install.sh — deploy the agenty framework into the XDG layout.
#
# The repo is the source of truth; this script puts the runnable pieces where
# the live system expects them:
#
#   go/ (Go build; bin/agenty bash script only as the no-toolchain fallback)
#                                 -> ~/.local/bin/agenty
#                                   (LOCA-24: the single Go binary carries the
#                                   wrapper CLI AND the watcher — `agenty watch`)
#   bin/mcp-doctor                -> ~/.local/bin/mcp-doctor
#   watchers/task-rotation/watch.sh      -> retired in Go mode (LOCA-24): a
#                                   pre-cutover deployed copy is backed up and
#                                   removed; the bash fallback still deploys it
#   watchers/maintenance/maintenance.sh  -> ~/.local/share/agenty/maintenance.sh
#   docs/DESIGN.md                       -> ~/.local/share/agenty/DESIGN.md
#   adapters/                           -> ~/.local/share/agenty/adapters
#                                   (LOCA-41: the tool registry — ids + the
#                                   prompt-rendered tool prose; refreshed on
#                                   every deploy, replaced trees backed up)
#   agents/                             -> ~/.local/share/agenty/agents
#                                   (LOCA-64: the agent adapter registry —
#                                   same tree refresh as adapters/)
#   templates/workflows/                -> ~/.local/share/agenty/workflows
#                                   (LOCA-151: the shipped workflow catalog
#                                   seeds — same tree refresh as adapters/;
#                                   the share tree is never hand-edited)
#   templates/skills/                   -> ~/.local/share/agenty/skills
#                                   (LOCA-151: the shipped skill catalog
#                                   seeds — same tree refresh)
#   templates/workers/                  -> ~/.local/share/agenty/workers
#                                   (LOCA-214: the shipped worker-type seeds —
#                                   same tree refresh)
#   ~/.config/agenty/{workflows,skills,workers}/ -> created EMPTY (LOCA-151:
#                                   the user catalog — entries are never
#                                   overwritten by an install)
#   config/tool-catalog.json            -> ~/.local/share/agenty/tool-catalog.json
#                                   (LOCA-42: curated BROWSING catalog — never
#                                   fed to resolution)
#   bin/collect-tool-catalog             -> ~/.local/bin/collect-tool-catalog
#                                   (LOCA-42: catalog collector, run by
#                                   `agenty tools refresh`)
#   ~/.config/agenty/prompt-*.md          -> RETIRED (LOCA-158: the catalog is
#                                   the prompt face; a leftover legacy prompt
#                                   file is backed up as *.bak-pre-retire-<ts>.<pid>
#                                   and removed — a genuine customization is
#                                   migrated into the user workflow catalog
#                                   first; the templates/ originals stay in
#                                   the repo as frozen lineage anchors)
#   templates/watch.conf.example           -> ~/.config/agenty/watch.conf (seed)
#   watchers/maintenance/maintenance.conf -> ~/.config/agenty/maintenance.conf (seed)
#   config/audit.template.conf            -> ~/.config/agenty/audit.conf (seed;
#                                   LOCA-250: the audit scheduler's knobs —
#                                   AUDIT_ON_CALENDAR in the live file is
#                                   rendered into agenty-audit.timer here)
#   config/bootstrap.template.conf        -> ~/.config/agenty/bootstrap.conf (seed;
#                                   LOCA-278: the bootstrap scan's knobs —
#                                   BOOTSTRAP_ON_CALENDAR in the live file is
#                                   rendered into agenty-bootstrap.timer here)
#   ~/.config/agenty/watchers.d/           -> created EMPTY (LOCA-57: custom
#                                   watcher definitions are always user-created;
#                                   the framework ships none)
#   config/paca-projects.json              -> ~/.config/agenty/ (seed if missing)
#   config/tools.json                      -> ~/.config/agenty/ (seed if missing; LOCA-40)
#   config/agents.json                      -> ~/.config/agenty/ (seed if missing; LOCA-64)
#   config/endpoints.json                   -> ~/.config/agenty/ (seed if missing; LOCA-72)
#   config/notify.template.conf             -> ~/.config/agenty/ (seed if missing;
#                                   LOCA-124: at mode 0600 — the live file
#                                   carries the SMTP password once filled in)
#   (config/MUTATION-SUSPENDED.md is NOT seeded: the mutation-suspension
#                                   policy is operator-private machine state —
#                                   it lives only in ~/.config/agenty/, never
#                                   in the repo; LOCA-245)
#   .githooks/pre-commit                 -> repo-local core.hooksPath (test gate per commit)
#   systemd/agenty-watch.service   -> ~/.config/systemd/user/ + daemon-reload + enable
#                                           (skipped gracefully when no user bus)
#   systemd/agenty-maintenance.{service,timer}
#                            -> ~/.config/systemd/user/ + daemon-reload; only the
#                                           TIMER is enabled (HOURLY by default;
#                                           MAINT_ON_CALENDAR in the live
#                                           maintenance.conf overrides the
#                                           cadence — LOCA-81, hourly since
#                                           LOCA-119)
#   systemd/agenty-audit.{service,timer}
#                            -> ~/.config/systemd/user/ + daemon-reload; only
#                                           the TIMER is enabled (DAILY 04:00
#                                           by default; AUDIT_ON_CALENDAR in
#                                           the live audit.conf overrides the
#                                           cadence). Installed ONLY in Go
#                                           mode — a bash-fallback deploy has
#                                           no audit engine (LOCA-250)
#   systemd/agenty-bootstrap.{service,timer}
#                            -> ~/.config/systemd/user/ + daemon-reload; only
#                                           the TIMER is enabled (DAILY 05:00
#                                           by default; BOOTSTRAP_ON_CALENDAR
#                                           in the live bootstrap.conf
#                                           overrides the cadence). Installed
#                                           ONLY in Go mode — the scan lives
#                                           in the binary (LOCA-278)
#   systemd/agenty-custom.{service,timer}
#                            -> ~/.config/systemd/user/ + daemon-reload; only the
#                                           TIMER is enabled (every minute →
#                                           `agenty watchers check-due`)
#   systemd/agenty-panel.service
#                            -> ~/.config/systemd/user/ ONLY with the
#                                           AGENTY_ENABLE_PANEL=1 opt-in
#                                           (default OFF — the panel serves a
#                                           config-write API on localhost; an
#                                           existing unit is never overwritten)
#   systemd/agenty-ui.service
#                            -> ~/.config/systemd/user/ ONLY with the
#                                           AGENTY_ENABLE_UI=1 opt-in
#                                           (default OFF — the web UI serves a
#                                           PAM login and the operational API
#                                           on a network bind; an existing unit
#                                           is never overwritten)
#
# Modes:
#   ./install.sh             copy (default; anything replaced is backed up)
#   ./install.sh --link       symlink live paths at this repo (development
#                             mode: edits here take effect immediately)
#   ./install.sh --dry-run   print the plan, change nothing
#   ./install.sh --no-enable  skip `systemctl --user enable`
#   ./install.sh --wizard     run the setup wizard right after the deploy
#                             (the wizard's own guards keep CI safe: a
#                             non-TTY start prints the plan and exits 0)
#
# Safety:
#   * Live config under ~/.config/agenty is NEVER overwritten — files are
#     seeded only when missing.
#   * Secret files (mcp-keep*.json with API keys) are never installed from the
#     repo; on a fresh box, fill in config/mcp-keep.template.json by hand.
#   * The NVD API key (LOCA-259) is the operator's personal credential: an
#     interactive install may OFFER to store it (~/.config/agenty/nvd.env,
#     mode 600, seeded once, never overwritten; Enter skips, non-interactive
#     installs skip silently). A stored key is never printed or logged.
#   * Replaced files are backed up next to themselves as *.bak-pre-repo-<ts>.<pid>
#     (<ts> is second-precision; the <pid> suffix keeps two installs run in
#     the same second from colliding on one backup name — LOCA-164).

# LOCA-124: -E (errtrace) so the ERR trap below fires for failures INSIDE the
# deploy functions too — without it the trap only covers top-level commands
# (verified: a failing function body exits the shell without firing the trap).
set -Eeuo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="$HOME/.local/bin"
SHARE_DIR="$HOME/.local/share/agenty"
CONF_DIR="${AGENTY_CONFIG_HOME:-$HOME/.config/agenty}"
SYSTEMD_DIR="$HOME/.config/systemd/user"
SERVICE="agenty-watch.service"
PANEL_SERVICE="agenty-panel.service"
UI_SERVICE="agenty-ui.service"
# LOCA-164 (2026-12-19): TS carries the PID suffix. Root cause: two install
# runs within the SAME second produced identical backup names, and the
# retirement/backup `mv`/`cp` silently overwrote the earlier backup — actual
# data loss. Reproduced deterministically with a frozen-clock `date` shim
# (tests/smoke.sh scenario E). A per-process suffix makes every run's
# backups uniquely named regardless of clock granularity.
TS="$(date +%Y%m%d-%H%M%S).$$"
VLLM_URL="${AGENTY_VLLM_URL:-http://localhost:8000}"

LINK=0; DRY=0; ENABLE=1; WIZARD=0
# LOCA-33: the settings-panel unit is opt-in — default OFF. The panel serves
# a PAM login and a config-write API on localhost, so seeding and enabling
# its unit at every install would be a surprising attack-surface change;
# AGENTY_ENABLE_PANEL=1 is the operator's explicit ask (docs/DESIGN.md §16).
PANEL_OPTIN=0
[[ "${AGENTY_ENABLE_PANEL:-0}" == "1" ]] && PANEL_OPTIN=1

# LOCA-87: the web-UI unit is opt-in too — default OFF, and for a stronger
# reason than the panel's: `agenty ui` serves a PAM login and the
# operational API on a NETWORK bind (default 0.0.0.0), so seeding and
# enabling it at every install would be a surprising attack-surface change.
# AGENTY_ENABLE_UI=1 is the operator's explicit ask (docs/PLAN-web-ui.md §3).
UI_OPTIN=0
[[ "${AGENTY_ENABLE_UI:-0}" == "1" ]] && UI_OPTIN=1

usage() {
  cat <<'EOF'
install.sh — deploy the agenty framework (see the header comment for the
full file mapping).

Options:
  (default)     copy files into the live locations, backing up anything replaced
  --link        symlink the live code paths at this repo (development mode)
  --dry-run,-n  print what would happen, change nothing
  --no-enable   skip `systemctl --user enable agenty-watch` (and the
                maintenance + custom watcher timers)
  --wizard      run the setup wizard right after the deploy (LOCA-52).
                Safety rides the wizard's own guards: under --dry-run only
                the plan is printed; a non-TTY start (CI, scripts) prints
                the remaining steps and exits 0 without prompting.
  -h, --help    this text

Environment:
  AGENTY_ENABLE_PANEL=1
                install + enable the agenty-panel settings service. Default
                OFF: the panel serves a config-write API on localhost, so
                nothing panel-related is seeded or enabled without this
                opt-in (LOCA-33). An existing panel unit is never
                overwritten — a differing file is left in place.
  AGENTY_ENABLE_UI=1
                install + enable the agenty-ui web-UI service. Default
                OFF: the web UI serves a PAM login and the operational API
                on a network bind (default 0.0.0.0 — it starts with a loud
                warning, LOCA-96 bind policy), so nothing ui-related is
                seeded or enabled without this opt-in (LOCA-87). An existing
                ui unit is never overwritten — a differing file is left in
                place.

Config under ~/.config/agenty is seeded only when missing and never
overwritten. Secret-bearing MCP files are never installed from the repo.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --link)      LINK=1 ;;
    --dry-run|-n) DRY=1 ;;
    --no-enable) ENABLE=0 ;;
    --wizard)    WIZARD=1 ;;
    -h|--help)  usage; exit 0 ;;
    *) echo "install.sh: unknown option '$1' (see --help)" >&2; exit 2 ;;
  esac
  shift
done

step() { printf '\n== %s\n' "$*"; }
note() { printf '   %s\n' "$*"; }
rel()  { printf '%s' "${1#"$REPO"/}"; }

# LOCA-124: deploy.failed — the event stream's last emission point. Under
# `set -Eeuo pipefail` any failed command below traps here; the hook appends
# ONE deploy.failed line through the just-deployed binary, and only when two
# things hold: the binary is new enough to know `notify` (NOTIFY_BIN_OK — a
# pre-LOCA-124 binary must NOT be invoked with an unknown subcommand, because
# the wrapper forwards unknown args to claude and would spawn a session), and
# this is not a dry run (DRY writes nothing). The emit itself is silent and
# best-effort, and the original exit code always wins.
NOTIFY_BIN_OK=0
notify_deploy_failed() {
  local rc="$1" cmd="$2"
  trap - ERR
  if (( NOTIFY_BIN_OK == 1 && DRY == 0 )); then
    "$BIN_DIR/agenty" notify emit --kind deploy.failed --source cli \
      --title "install/deploy step failed" \
      --detail "install.sh failed (rc=$rc): $cmd" \
      >/dev/null 2>&1 || true
  fi
  exit "$rc"
}
trap 'notify_deploy_failed "$?" "$BASH_COMMAND"' ERR

# deploy_code SRC DST [MODE] — runnable code: copy (default) or --link.
# Idempotent: the current state that MATCHES the requested mode is left alone;
# a mismatch is replaced (with backup) — a correct symlink counts as deployed
# only in link mode, so a copy-mode run replaces it with a real file (the
# machine default: repo = source only, live system = deployed copies).
deploy_code() {
  local src="$1" dst="$2" mode="${3:-755}"
  if [[ $LINK -eq 1 ]]; then
    if [[ -L "$dst" ]] && [[ "$(readlink -f "$dst")" == "$(readlink -f "$src")" ]]; then
      note "ok (already linked): $dst"
      return 0
    fi
  else
    if [[ -f "$dst" && ! -L "$dst" ]] && cmp -s "$src" "$dst"; then
      note "ok (identical): $dst"
      return 0
    fi
  fi
  if [[ $DRY -eq 1 ]]; then
    if [[ $LINK -eq 1 ]]; then note "would link $(rel "$src") -> $dst"
    else note "would install $(rel "$src") -> $dst"; fi
    return 0
  fi
  mkdir -p "$(dirname "$dst")"
  if [[ -e "$dst" || -L "$dst" ]]; then
    cp -a "$dst" "$dst.bak-pre-repo-$TS"
    note "backed up old file as $(basename "$dst").bak-pre-repo-$TS"
    rm -rf "$dst"
  fi
  if [[ $LINK -eq 1 ]]; then
    ln -s "$src" "$dst"
    note "linked -> $(rel "$src")"
  else
    install -m "$mode" "$src" "$dst"
    note "installed $(rel "$src")"
  fi
}

# deploy_adapters SRC DST — the adapters registry TREE (LOCA-41). Link mode:
# symlink at the repo tree. Copy mode: refresh ONLY when the content differs —
# `diff -r` identical leaves the live tree untouched, so repeated deploys are
# no-ops (no new backups); anything else is backed up (`*.bak-pre-repo-$TS`)
# and replaced wholesale.
deploy_adapters() {
  local src="$1" dst="$2"
  if [[ $LINK -eq 1 ]]; then
    if [[ -L "$dst" ]] && [[ "$(readlink -f "$dst")" == "$(readlink -f "$src")" ]]; then
      note "ok (already linked): $dst"
      return 0
    fi
  else
    if [[ -d "$dst" && ! -L "$dst" ]] && diff -rq "$src" "$dst" >/dev/null 2>&1; then
      note "ok (identical): $dst"
      return 0
    fi
  fi
  if [[ $DRY -eq 1 ]]; then
    if [[ $LINK -eq 1 ]]; then note "would link $(rel "$src") -> $dst"
    else note "would install $(rel "$src") -> $dst"; fi
    return 0
  fi
  mkdir -p "$(dirname "$dst")"
  if [[ -e "$dst" || -L "$dst" ]]; then
    cp -a "$dst" "$dst.bak-pre-repo-$TS"
    note "backed up old tree as $(basename "$dst").bak-pre-repo-$TS"
    rm -rf "$dst"
  fi
  if [[ $LINK -eq 1 ]]; then
    ln -s "$src" "$dst"
    note "linked -> $(rel "$src")"
  else
    cp -a "$src" "$dst"
    note "installed $(rel "$src")"
  fi
}

# seed_config SRC DST [MODE] — machine config: copied only when missing, never
# overwritten. MODE (default 644) is the mode of the SEEDED file; notify.conf
# (LOCA-124) seeds at 600 because the live file carries the SMTP password once
# the operator fills it in.
seed_config() {
  local src="$1" dst="$2" mode="${3:-644}"
  if [[ -e "$dst" ]]; then
    note "kept existing: $dst"
    return 0
  fi
  if [[ $DRY -eq 1 ]]; then
    note "would seed $(rel "$src") -> $dst"
    return 0
  fi
  mkdir -p "$(dirname "$dst")"
  install -m "$mode" "$src" "$dst"
  note "seeded $dst"
}

# ------------------------------------------------------------------ preflight
step "Preflight: dependencies"
missing=0
for c in bash jq tmux flock git curl timeout; do
  if command -v "$c" >/dev/null 2>&1; then note "ok: $c"; else note "MISSING (required): $c"; missing=1; fi
done
for c in claude node python3; do
  if command -v "$c" >/dev/null 2>&1; then note "ok: $c"
  else note "warning: '$c' not on PATH (needed at runtime; install it separately)"; fi
done
if [[ $missing -ne 0 ]]; then
  echo "install.sh: missing required tools — aborting." >&2
  exit 1
fi
if curl -fsS --max-time 3 "$VLLM_URL/v1/models" >/dev/null 2>&1; then
  note "ok: model engine reachable at $VLLM_URL"
else
  note "warning: no model engine at $VLLM_URL — the wrapper needs it at runtime"
fi

# ------------------------------------------------- rename migration (LOCA-14)
# The framework was renamed local-claude -> agenty on 2026-12-07 (LOCA-14,
# operator directive: not tied to Claude, pluggable agents later). A machine
# still carrying the old layout is migrated here, once: the old watcher
# service is stopped and retired, the config/state/share dirs move to the
# agenty names, protocol markers (old-name prefix -> .agenty-*) are renamed
# in the state dir and in every scanned project, and the old wrapper command
# is retired. The template-derived config files still carry the old name, so
# they are backed up and removed here — the Config step below re-seeds them
# from the renamed templates. Secrets (mcp-keep*.json) are never touched.
# Idempotent: the layout migration is a silent no-op once the old artifacts
# are gone; the marker rename (rename_stray_markers) re-runs on every
# install, so a straggler pre-rename marker heals on the next deploy.
# OLD_NAME is the ONLY literal pre-rename string in this script; everything
# derives from it.
OLD_NAME="local-claude"   # LOCA-14: the framework's name before the 2026-12-07 rename
OLD_CONF="$HOME/.config/$OLD_NAME"
OLD_STATE="$HOME/.local/state/$OLD_NAME"
OLD_SHARE="$HOME/.local/share/$OLD_NAME"
OLD_BIN="$BIN_DIR/$OLD_NAME"
OLD_UNIT="$SYSTEMD_DIR/$OLD_NAME-watch.service"
NEW_STATE="$HOME/.local/state/agenty"

# rename_stray_markers — rename any pre-rename protocol markers still lying
# around: in the state dir and in every scanned project (WATCH_SCAN_DIRS from
# the current watch.conf). Runs on EVERY install, idempotent and quiet when
# there is nothing to do — a straggler marker (a half-migrated machine, or a
# marker a pre-rename session still writes after the cut-over) heals on the
# next deploy instead of needing manual surgery. watch.sh's transitional
# fallback also reads old-name markers, so this is the cleanup path, not the
# only safety net.
# INCIDENT 2026-12-07 (LOCA-14 cut-over): the first migration run parsed
# WATCH_SCAN_DIRS verbatim and matched literal "$HOME/work/..." paths against
# the filesystem — no directory matched, no project marker was renamed.
# watch.conf stores the dirs UNEXPANDED (the watcher expands them when it
# sources the file), so the migration must expand $HOME too.
rename_stray_markers() {
  local d m o f scan conf p
  for d in "$NEW_STATE"; do
    [[ -d "$d" ]] || continue
    for m in session done mcp-stale watch-pause; do
      o="$d/.$OLD_NAME-$m"; f="$d/.agenty-$m"
      [[ -f "$o" ]] || continue
      [[ -e "$f" ]] && continue
      if [[ $DRY -eq 1 ]]; then note "would rename state marker .$OLD_NAME-$m -> .agenty-$m"
      else mv "$o" "$f"; note "renamed state marker .$OLD_NAME-$m -> .agenty-$m"; fi
    done
  done
  conf="$CONF_DIR/watch.conf"; scan=""
  [[ -f "$conf" ]] && scan=$(sed -nE 's/^[[:space:]]*WATCH_SCAN_DIRS=[[:space:]]*"([^"]*)".*/\1/p' "$conf" | head -n1)
  scan="${scan//\$HOME/$HOME}"; scan="${scan//\$\{HOME\}/$HOME}"
  for p in $scan; do
    [[ -d "$p" ]] || continue
    for m in session done mcp-stale watch-pause; do
      o="$p/.$OLD_NAME-$m"; f="$p/.agenty-$m"
      [[ -e "$f" ]] && continue
      [[ -f "$o" ]] || continue
      if [[ $DRY -eq 1 ]]; then note "would rename $(basename "$p")/.$OLD_NAME-$m -> .agenty-$m"
      else mv "$o" "$f"; note "renamed $(basename "$p")/.$OLD_NAME-$m -> .agenty-$m"; fi
    done
  done
}

migrate_old_layout() {
  # Part A — the one-shot layout migration, guarded: with no old artifacts
  # left this is a silent no-op (idempotence).
  if [[ -e "$OLD_CONF" || -e "$OLD_STATE" || -e "$OLD_SHARE" || -e "$OLD_BIN" || -e "$OLD_UNIT" ]]; then
    step "Migration: $OLD_NAME -> agenty (LOCA-14 rename)"
    local from to f

    # 1. Retire the old watcher FIRST — it must not write state while we move it.
    if [[ -e "$OLD_UNIT" ]]; then
      if [[ $DRY -eq 1 ]]; then
        note "would stop+disable $OLD_NAME-watch.service and retire its unit (backup kept)"
      else
        if systemctl --user show-environment >/dev/null 2>&1; then
          systemctl --user stop "$OLD_NAME-watch.service" 2>/dev/null || true
          systemctl --user disable "$OLD_NAME-watch.service" >/dev/null 2>&1 || true
          note "stopped + disabled $OLD_NAME-watch.service"
        else
          note "no user bus — could not stop $OLD_NAME-watch.service (retire it manually if it is running)"
        fi
        cp -a "$OLD_UNIT" "$OLD_UNIT.bak-pre-rename-$TS"
        rm -f "$OLD_UNIT"
        note "retired $OLD_UNIT (backup: $(basename "$OLD_UNIT").bak-pre-rename-$TS)"
      fi
    fi

    # 2. Move config / state / share dirs to the agenty names. If the new name
    #    already exists (a half-finished migration), the old dir is backed aside
    #    and the new one wins.
    for from in "$OLD_CONF" "$OLD_STATE" "$OLD_SHARE"; do
      [[ -e "$from" ]] || continue
      if   [[ "$from" == "$OLD_CONF"  ]]; then to="$CONF_DIR"
      elif [[ "$from" == "$OLD_STATE" ]]; then to="$NEW_STATE"
      else to="$SHARE_DIR"; fi
      if [[ $DRY -eq 1 ]]; then note "would move $from -> $to"; continue; fi
      if [[ -e "$to" ]]; then
        cp -a "$from" "$from.bak-pre-rename-$TS"; rm -rf "$from"
        note "backed aside $from (new $to already existed)"
      else
        mkdir -p "$(dirname "$to")"; mv "$from" "$to"
        note "moved $from -> $to"
      fi
    done

    # 3. Rename protocol markers — BEFORE the config refresh below moves
    #    watch.conf away (the scan dirs come from it). rename_stray_markers
    #    is quiet when there is nothing to rename.
    rename_stray_markers

    # 4. Refresh the template-derived config files (they still carry the old
    #    name): back them up and remove them so the Config step re-seeds them
    #    from the renamed templates. The operator's previous copies survive as
    #    *.bak-pre-rename-<ts>.<pid> next to them.
    if [[ $DRY -eq 1 ]]; then
      note "would refresh template-derived config files from the renamed templates"
    else
      for f in watch.conf paca-projects.json; do
        [[ -e "$CONF_DIR/$f" ]] || continue
        mv "$CONF_DIR/$f" "$CONF_DIR/$f.bak-pre-rename-$TS"
        note "will re-seed $f (previous copy backed up as $f.bak-pre-rename-$TS)"
      done
    fi

    # 5. Retire the old wrapper command (the Code step below installs agenty).
    if [[ -e "$OLD_BIN" || -L "$OLD_BIN" ]]; then
      if [[ $DRY -eq 1 ]]; then note "would retire $OLD_BIN (backup kept)"
      else
        mv "$OLD_BIN" "$OLD_BIN.bak-pre-rename-$TS"
        note "retired $OLD_BIN (backup: $(basename "$OLD_BIN").bak-pre-rename-$TS)"
      fi
    fi
  else
    # No old layout on this machine (already migrated, or never present):
    # still heal straggler markers — the marker pass runs on every install
    # and is a silent no-op when there is nothing to rename.
    rename_stray_markers
  fi
}
migrate_old_layout

# ----------------------------------------------------------------------- code
step "Code"

# LOCA-24 (cutover 2026-12-09): the framework's runtime is a single Go binary
# — `agenty` dispatches a leading watch/--watch to the watcher daemon and
# everything else to the wrapper CLI, so ~/.local/bin/agenty replaces BOTH
# the bash wrapper and the deployed watch.sh (the binary carries the
# watcher). Toolchain detection order: $AGENTY_GO (override/test hook),
# `go` on PATH, ~/.local/go/bin/go, /usr/local/go/bin/go. Without a
# toolchain the installer falls back to the pre-Go deployment (bash wrapper
# + watch.sh) with a warning — install.sh stays re-runnable on any host.
GO_BIN=""
if [[ -n "${AGENTY_GO:-}" ]]; then
  if [[ -x "$AGENTY_GO" ]]; then GO_BIN="$AGENTY_GO"
  else note "warning: AGENTY_GO='$AGENTY_GO' is not executable — ignoring it"
  fi
fi
if [[ -z "$GO_BIN" ]] && command -v go >/dev/null 2>&1; then
  GO_BIN="$(command -v go)"
elif [[ -z "$GO_BIN" && -x "$HOME/.local/go/bin/go" ]]; then
  GO_BIN="$HOME/.local/go/bin/go"
elif [[ -z "$GO_BIN" && -x /usr/local/go/bin/go ]]; then
  GO_BIN="/usr/local/go/bin/go"
fi
GO_MODE=0
if [[ -n "$GO_BIN" ]]; then
  GO_MODE=1
  note "Go toolchain: $GO_BIN — deploying the single binary (wrapper + watcher)"
else
  note "warning: no Go toolchain found (tried AGENTY_GO, PATH, ~/.local/go/bin/go, /usr/local/go/bin/go)"
  note "         falling back to the BASH deployment: wrapper script + watch.sh."
  note "         Set AGENTY_GO=/path/to/go or install Go, then re-run for the single binary."
fi

# build_agenty OUT — build the single binary from the repo's go/ tree.
#   GOPROXY=off   the module is stdlib-only; the build must never touch the
#                 network (a build that needs one is a bug, not a flake)
#   CGO_ENABLED=0 static binary (operator sign-off, LOCA-24 §7)
#   -trimpath     byte-deterministic output across checkouts and cache
#                 states — determinism is what makes the cmp-based
#                 idempotence in deploy_agenty_copy exact.
build_agenty() {
  # LOCA-34: stamp the framework version (VERSION — the single source of truth)
  # into the binary so the panel's About card shows which framework version is
  # actually running. A missing/empty VERSION falls back to "dev" (the Go
  # variable's own default) rather than stamping nothing. The value is stable
  # per checkout, so the cmp-based idempotence in deploy_agenty_copy stays
  # exact — a VERSION bump changes the binary and triggers a reinstall, as it
  # should.
  local ver="dev"
  if [[ -f "$REPO/VERSION" ]]; then
    ver="$(tr -d '[:space:]' < "$REPO/VERSION")"
  fi
  [[ -n "$ver" ]] || ver="dev"
  ( cd "$REPO/go" && GOPROXY=off CGO_ENABLED=0 "$GO_BIN" build -trimpath \
      -ldflags "-X main.frameworkVersion=$ver" -o "$1" ./cmd/agenty )
}

# deploy_agenty_copy DST — copy mode: build to a temp file and install only
# when it differs from what is deployed (make-like). A matching binary is
# left alone with NO backup; a differing one is backed up first.
deploy_agenty_copy() {
  local dst="$1" tmp
  if [[ $DRY -eq 1 ]]; then
    if [[ -e "$dst" || -L "$dst" ]]; then note "would rebuild and replace $dst (backup kept)"
    else note "would build and install $dst"; fi
    return 0
  fi
  tmp="$(mktemp "${TMPDIR:-/tmp}/agenty-build.XXXXXX")"
  if ! build_agenty "$tmp"; then
    rm -f "$tmp"
    echo "install.sh: go build failed — aborting (nothing deployed). Fix the build, or remove the toolchain to install the bash fallback." >&2
    exit 1
  fi
  mkdir -p "$(dirname "$dst")"
  if [[ -f "$dst" && ! -L "$dst" ]] && cmp -s "$tmp" "$dst"; then
    rm -f "$tmp"
    note "ok (identical): $dst"
    return 0
  fi
  if [[ -e "$dst" || -L "$dst" ]]; then
    cp -a "$dst" "$dst.bak-pre-repo-$TS"
    note "backed up old file as $(basename "$dst").bak-pre-repo-$TS"
    rm -rf "$dst"
  fi
  install -m 755 "$tmp" "$dst"
  rm -f "$tmp"
  note "built and installed $dst"
}

# deploy_agenty_link DST — link mode: a compiled binary cannot be symlinked
# to source, so the artifact is built into the repo tree (go/agenty —
# git-ignored) and the live path links at it; uninstall's "remove repo
# links" rule keeps working. Go-source edits go live on the NEXT
# ./install.sh --link (a rebuild), not on save: compiled code cannot be
# live-edited like bash.
deploy_agenty_link() {
  local dst="$1" built="$REPO/go/agenty" stale=1
  if [[ $DRY -eq 1 ]]; then
    note "would build $(rel "$built") (when stale) and link $dst at it"
    return 0
  fi
  if [[ -f "$built" ]] \
     && [[ -z "$(find "$REPO/go" \( -name '*.go' -o -name 'go.mod' -o -name 'go.sum' \) -newer "$built" -print -quit 2>/dev/null)" ]]; then
    stale=0
  fi
  if (( stale )); then
    if ! build_agenty "$built"; then
      echo "install.sh: go build failed — aborting (nothing deployed)" >&2
      exit 1
    fi
    note "built $(rel "$built") from go/ (artifact missing or sources newer)"
  else
    note "ok (up to date): $(rel "$built")"
  fi
  if [[ -L "$dst" ]] && [[ "$(readlink -f "$dst")" == "$built" ]]; then
    note "ok (already linked): $dst -> go/agenty"
    return 0
  fi
  if [[ -e "$dst" || -L "$dst" ]]; then
    cp -a "$dst" "$dst.bak-pre-repo-$TS"
    note "backed up old file as $(basename "$dst").bak-pre-repo-$TS"
    rm -rf "$dst"
  fi
  mkdir -p "$(dirname "$dst")"
  ln -s "$built" "$dst"
  note "linked $dst -> go/agenty (re-run ./install.sh --link after Go edits)"
}

# retire_watch_sh — Go mode replaces the deployed rotation watcher with the
# binary: back the pre-cutover copy up and remove it so the live system has
# exactly one watcher implementation. Idempotent: nothing to do once gone.
retire_watch_sh() {
  local d="$SHARE_DIR/watch.sh"
  [[ -e "$d" || -L "$d" ]] || return 0
  if [[ $DRY -eq 1 ]]; then note "would retire $d (backup kept)"; return 0; fi
  cp -a "$d" "$d.bak-pre-repo-$TS"
  rm -rf "$d"
  note "retired the pre-cutover watch.sh (backup: $(basename "$d").bak-pre-repo-$TS)"
}

if (( GO_MODE )); then
  if [[ $LINK -eq 1 ]]; then
    deploy_agenty_link "$BIN_DIR/agenty"
  else
    deploy_agenty_copy "$BIN_DIR/agenty"
  fi
  # LOCA-124: from here on the deployed binary knows `agenty notify` — the
  # ERR trap's deploy.failed hook may call it (see notify_deploy_failed above).
  NOTIFY_BIN_OK=1
  retire_watch_sh
else
  deploy_code "$REPO/bin/agenty"                 "$BIN_DIR/agenty"
  deploy_code "$REPO/watchers/task-rotation/watch.sh"  "$SHARE_DIR/watch.sh"
fi
# LOCA-16: mcp-doctor joins the deployed entry points — it used to be a
# hand-maintained live file the rename had to edit by hand (LOCA-14).
deploy_code "$REPO/bin/mcp-doctor"              "$BIN_DIR/mcp-doctor"
deploy_code "$REPO/watchers/maintenance/maintenance.sh" "$SHARE_DIR/maintenance.sh"
# LOCA-259: the NVD vulnerability library rides beside the watcher — it is
# SOURCED (644, not an entry point: no executable bit); maintenance.sh looks
# for it in its own directory, and a missing library leaves the layer inert
# (every entry point guarded) rather than failing a pass.
deploy_code "$REPO/watchers/maintenance/nvd.sh"       "$SHARE_DIR/nvd.sh" 644
# LOCA-260: the ecosystems library (detection, dynamic toolchain resolution,
# Go proxy fetch, SAST rules) rides beside the watcher — same sourced-644
# shape as nvd.sh; a missing library leaves the LOCA-260 faces inert (every
# entry point guarded) rather than failing a pass.
deploy_code "$REPO/watchers/maintenance/ecosystems.sh" "$SHARE_DIR/ecosystems.sh" 644
deploy_code "$REPO/docs/DESIGN.md"                   "$SHARE_DIR/DESIGN.md" 644
# LOCA-41: the adapters registry tree — the runners resolve it exe-relative
# (Go) / script-relative (bash fallback), so it must sit at the deployed share
# path for a healthy system to render prompts. Templates themselves are seeded
# VERBATIM (placeholders included): rendering happens per spawn at the two
# prompt-production points, never at seed time.
deploy_adapters "$REPO/adapters" "$SHARE_DIR/adapters"
# LOCA-64: the agent adapter tree — the resolver (agents.go) locates it
# exe-relative exactly like the adapters tree (share dir in copy mode, repo
# tree in dev), so it deploys through the same generic tree refresher:
# identical content is a no-op, a differing tree is backed up and replaced.
deploy_adapters "$REPO/agents" "$SHARE_DIR/agents"
# LOCA-151: the shipped catalog seeds (workflow + skill md files,
# docs/PLAN-skills-catalog.md §3.2) deploy through the same generic tree
# refresher — identical content is a no-op, a differing tree is backed up
# and replaced wholesale. The share tree is refreshed, never hand-edited;
# user entries live in the config dir (Config step below) and are never
# touched here.
deploy_adapters "$REPO/templates/workflows" "$SHARE_DIR/workflows"
deploy_adapters "$REPO/templates/skills"    "$SHARE_DIR/skills"
# LOCA-214: the worker-type registry seeds (templates/workers/, the third
# catalog family) ride the same generic tree refresher.
deploy_adapters "$REPO/templates/workers"   "$SHARE_DIR/workers"
# LOCA-277: the bootstrap baseline profiles (templates/baselines/<stack>.md,
# docs/PLAN-bootstrap-autosetup.md §4.1) deploy beside the adapters through the
# same generic tree refresher — `agenty bootstrap` resolves them exe-relative
# (share tree first, then the repo tree in dev layouts), and LOCA-278's filing
# reads them, so the policy text stays editable without a rebuild.
deploy_adapters "$REPO/templates/baselines" "$SHARE_DIR/baselines"
# LOCA-249: the audit scan brief — `agenty audit scan` resolves it exe-relative
# (share tree first, then the repo tree in dev layouts). Plain code deploy:
# idempotent, backed up when it differs, dry-run aware.
deploy_code "$REPO/templates/audit/scan-prompt.md" "$SHARE_DIR/audit/scan-prompt.md" 644
# LOCA-256: the SearXNG-backed websearch MCP server ships with the framework.
# Seed-only-when-missing (the config-seeding rule the task names): the deployed
# copy is the framework's, but an operator who customized it keeps their copy —
# re-running install.sh never overwrites it (to take a repo update, remove the
# deployed file and re-run). The wrapper's core set resolves it exe-relative
# (go/cmd/agenty/mcp_core.go: websearchServerScript) and injects the `websearch`
# entry into every session's effective config when it resolves; a missing
# script simply leaves the member out (never a broken entry).
seed_config "$REPO/mcp-servers/searxng/server.py" "$SHARE_DIR/mcp/searxng/server.py" 644
# LOCA-42: the tool catalog deploys with the code — curated BROWSING data
# (`agenty tools catalog` reads it exe-relative; `agenty tools refresh` writes
# a local overlay that never affects resolution) plus the collector it runs,
# beside the binary in copy mode.
deploy_code "$REPO/config/tool-catalog.json"      "$SHARE_DIR/tool-catalog.json" 644
deploy_code "$REPO/bin/collect-tool-catalog"      "$BIN_DIR/collect-tool-catalog"

# ---------------------------------------------------------------------- config
step "Config (seeded only when missing — live config is never overwritten)"
# LOCA-158: prompt-continue.md / prompt-pull.md are NOT seeded anymore — the
# catalog is the prompt face (compose → builtin), and the retirement step
# after the migration below backs up and removes any leftover seeded copies.
seed_config "$REPO/templates/watch.conf.example"  "$CONF_DIR/watch.conf"
seed_config "$REPO/watchers/maintenance/maintenance.conf" "$CONF_DIR/maintenance.conf"
seed_config "$REPO/config/paca-projects.json"     "$CONF_DIR/paca-projects.json"
# LOCA-40: the categorized pluggable-tools config (PLAN-pluggable-tools §3).
# Seeded only when missing like every other machine config — an install that
# never opts in can delete the file and the resolver goes INACTIVE (no
# refusal, no state writes), which is the backward-compat guarantee.
seed_config "$REPO/config/tools.json"             "$CONF_DIR/tools.json"
# LOCA-64: the pluggable-agents config (PLAN-plugin-agents §4). Seeded only
# when missing like every other machine config; the resolver reads it at
# every resolve point, and an agent it does not know is a reported error —
# never silence.
seed_config "$REPO/config/agents.json"            "$CONF_DIR/agents.json"
# LOCA-72: the LLM endpoint registry (docs/PLAN-llm-api.md §2). Seeded only
# when missing like every other machine config; the shipped seed is exactly
# one endpoint (local-vllm), so a machine that never touches the feature
# behaves byte-identically to today (§6). The file names NO credential —
# api_key_env holds the NAME of the env var that carries the key.
seed_config "$REPO/config/endpoints.json"         "$CONF_DIR/endpoints.json"
# LOCA-124: the notification config (docs/PLAN-notifications.md §2.1/§3).
# Seeded only when missing like every other machine config, at mode 0600: the
# live file carries the SMTP password once filled in. The template itself names
# NO credential — <REPLACE_ME:…> placeholders only (secrets hygiene, LOCA-30).
seed_config "$REPO/config/notify.template.conf"  "$CONF_DIR/notify.conf" 600
# LOCA-250: the audit scheduler config (docs/PLAN-self-monitoring.md §2.4).
# Seeded only when missing like every other machine config. AUDIT_ON_CALENDAR
# in the live file is rendered into agenty-audit.timer by install.sh (the
# maintenance timer's LOCA-81 pattern); the binary reads the same file at
# every scheduled pass — a removed or empty key falls back to the shipped
# default in both faces.
seed_config "$REPO/config/audit.template.conf"  "$CONF_DIR/audit.conf"
# LOCA-278: the bootstrap scan's conf — seeded only when missing, exactly
# like the audit conf above. BOOTSTRAP_ON_CALENDAR in the live file is
# rendered into agenty-bootstrap.timer by install.sh.
seed_config "$REPO/config/bootstrap.template.conf"  "$CONF_DIR/bootstrap.conf"
# LOCA-245: the mutation-suspension policy is operator-private machine state —
# the repo ships no seed for it and install.sh never touches ~/.config/agenty/
# MUTATION-SUSPENDED.md; the shipped prompts only CONSULT that path (the
# discipline binds when the file exists, and is inert when it does not).
# LOCA-57: the custom-watchers definition dir is created EMPTY — the framework
# ships no definitions (task-rotation and maintenance stay code, not data);
# users add their own through `agenty watchers add` or the panel. mkdir -p is
# idempotent (a no-op once it exists) and never seeds or overwrites a file, so
# a re-install cannot clobber a user's definitions.
if [[ $DRY -eq 1 ]]; then
  note "would create $CONF_DIR/watchers.d/ (empty)"
else
  mkdir -p "$CONF_DIR/watchers.d"
  note "ready $CONF_DIR/watchers.d/ (empty — custom watchers are user-created)"
fi
if [[ ! -e "$CONF_DIR/mcp-keep.json" ]]; then
  note "mcp-keep.json NOT seeded (it holds API keys and is never committed)."
  note "On a fresh box, create it from config/mcp-keep.template.json by hand."
fi
# LOCA-151: the user catalog dirs are created EMPTY — the shipped seeds
# deploy to the share tree (Code step above); user entries live here and
# override the shipped ones by identity (PLAN-skills-catalog.md §2). mkdir
# -p is idempotent and never seeds or overwrites a file, so a re-install
# cannot clobber a user's entries (the framework's hard idempotence rule).
if [[ $DRY -eq 1 ]]; then
  note "would create $CONF_DIR/workflows/ + $CONF_DIR/skills/ + $CONF_DIR/workers/ (empty user catalog)"
else
  mkdir -p "$CONF_DIR/workflows" "$CONF_DIR/skills" "$CONF_DIR/workers"
  note "ready $CONF_DIR/workflows/ + $CONF_DIR/skills/ + $CONF_DIR/workers/ (user catalog — never overwritten)"
fi
# legacy_matches_seed_history LEGACY GITPATH — true when the legacy file's
# content equals ANY version of GITPATH in this repo's git history. The repo
# install.sh runs from is the seeds' source of truth, so "matches a historical
# seed version" is exactly "an unedited file that simply lags the seed"
# (seed_config seeds the legacy file once and never refreshes it). Without a
# git checkout the answer is false — the pre-LOCA-160 behavior.
legacy_matches_seed_history() {
  local legacy="$1" gitpath="$2" sha
  command -v git >/dev/null 2>&1 || return 1
  git -C "$REPO" rev-parse --git-dir >/dev/null 2>&1 || return 1
  while IFS= read -r sha; do
    [[ -n "$sha" ]] || continue
    if git -C "$REPO" show "$sha:$gitpath" 2>/dev/null | cmp -s - "$legacy"; then
      return 0
    fi
  done < <(git -C "$REPO" log --format=%H -- "$gitpath")
  return 1
}
# LOCA-151: one-shot legacy migration (PLAN-skills-catalog.md §3.3). A
# legacy prompt-{pull,continue}.md that DIFFERS from the shipped seed AND
# matches no version of it in git history is a user customization (LOCA-160
# added the history test: "differs from the seed" alone is not a
# customization signal — a stale-but-unedited legacy file differs from the
# seed too once the template evolves, and this machine's 2026-12-19 deploy
# proved it: LOCA-160's template growth fired the false positive, and the
# stale overlay it created then shadowed the new seeds by identity); its
# content is copied into the user workflow catalog as that workflow's base
# body (the user entry then overrides the shipped seed by identity), so
# existing customizations keep working through the new mechanism. The copy
# happens exactly once — it is gated on "the legacy file differs from the
# seed, matches no seed version, AND no user workflow entry exists yet": a
# pristine legacy file (identical to the seed — the common case) is left
# alone, a stale seed is left alone (the share tree carries the current
# seeds), and a later user edit of the migrated entry (or a user entry
# created by hand) is never copied over. Runs BEFORE the LOCA-158
# retirement below, so a genuine customization is safe in the user catalog
# before its legacy file is backed up and removed; on a fresh machine
# (LOCA-158 seeds no legacy prompt file) the loop is a no-op.
migrate_legacy_prompts() {
  local pair legacy seed wf target
  for pair in "prompt-pull.md:worker" "prompt-continue.md:worker-resume"; do
    legacy="$CONF_DIR/${pair%%:*}"
    seed="$REPO/templates/${pair%%:*}"
    wf="${pair##*:}"
    target="$CONF_DIR/workflows/$wf.md"
    [[ -f "$legacy" ]] || continue
    [[ -f "$seed" ]] || continue
    # pristine (identical to the shipped seed): nothing to migrate
    if cmp -s "$legacy" "$seed"; then continue; fi
    # a user workflow entry already exists: never repeat the copy over a
    # later user edit (the entry belongs to the user now)
    if [[ -e "$target" ]]; then continue; fi
    # stale seed, not a customization: the file matches an older version of
    # the shipped seed — leave it alone (LOCA-160)
    if legacy_matches_seed_history "$legacy" "templates/${pair%%:*}"; then
      note "legacy $(basename "$legacy") matches an older seed version — stale seed, not a customization (not migrated)"
      continue
    fi
    if [[ $DRY -eq 1 ]]; then
      note "would migrate customized $(basename "$legacy") -> user workflow '$wf'"
      continue
    fi
    install -m 644 "$legacy" "$target"
    note "migrated customized $(basename "$legacy") -> user workflow '$wf' (one-shot)"
  done
}
migrate_legacy_prompts

# LOCA-158: retire the legacy prompt files. The catalog is the prompt face
# (the Go chain is compose → builtin; the bash oracle keeps its file hop only
# as the parity harness's frozen reference), so nothing reads
# ~/.config/agenty/prompt-{pull,continue}.md anymore and a fresh install no
# longer seeds them. Any leftover is backed up next to itself as
# *.bak-pre-retire-<ts>.<pid> and removed — migrate_legacy_prompts ran first, so a
# genuine customization is already safe in the user workflow catalog. The
# repo's templates/prompt-*.md originals are untouched: frozen lineage
# anchors the seeds are pinned against (TestSkillsSeedsByteIdentity).
retire_legacy_prompts() {
  local f backup
  for f in prompt-pull.md prompt-continue.md; do
    [[ -f "$CONF_DIR/$f" ]] || continue
    backup="$CONF_DIR/$f.bak-pre-retire-$TS"
    if [[ $DRY -eq 1 ]]; then
      note "would retire $(basename "$f") (backup kept as $(basename "$backup"))"
      continue
    fi
    mv "$CONF_DIR/$f" "$backup"
    note "retired $f (backup: $(basename "$backup"))"
  done
}
retire_legacy_prompts

# ---------------------------------------------------------------- git hooks
step "Git hooks (repo-local)"
if git -C "$REPO" rev-parse --git-dir >/dev/null 2>&1 && [[ -d "$REPO/.githooks" ]]; then
  cur="$(git -C "$REPO" config core.hooksPath 2>/dev/null || true)"
  if [[ $DRY -eq 1 ]]; then
    note "would set core.hooksPath=.githooks in $REPO"
  elif [[ "$cur" == ".githooks" ]]; then
    note "ok: core.hooksPath already .githooks (pre-commit runs tests/smoke.sh)"
  else
    git -C "$REPO" config core.hooksPath .githooks
    note "core.hooksPath -> .githooks (commits now run the verification gate)"
  fi
else
  note "skipped (not a git checkout, or no .githooks directory)"
fi

# --------------------------------------------------------------------- systemd
# Everything above is plain file work and always runs; the systemd steps need a
# reachable user manager. When there is none (headless session, container, CI,
# sandboxed test runs), skip gracefully instead of aborting under set -e — the
# code/config deployment is still valid; re-run install.sh on a full session
# to install the unit.
step "systemd user service"
if systemctl --user show-environment >/dev/null 2>&1; then
  HAVE_BUS=1
else
  HAVE_BUS=0
fi
unit_dst="$SYSTEMD_DIR/$SERVICE"
if [[ $HAVE_BUS -eq 0 ]]; then
  note "warning: no systemd user manager on the session bus — unit NOT installed"
  note "         (code+config above deployed fine; re-run ./install.sh from a"
  note "          full user session to add the watcher service)"
elif [[ -e "$unit_dst" ]] && cmp -s "$REPO/systemd/$SERVICE" "$unit_dst"; then
  note "ok (identical): $unit_dst"
elif [[ $DRY -eq 1 ]]; then
  note "would install $SERVICE and daemon-reload"
else
  mkdir -p "$SYSTEMD_DIR"
  if [[ -e "$unit_dst" ]]; then
    cp -a "$unit_dst" "$unit_dst.bak-pre-repo-$TS"
    note "backed up old unit as $(basename "$unit_dst").bak-pre-repo-$TS"
  fi
  install -m 644 "$REPO/systemd/$SERVICE" "$unit_dst"
  systemctl --user daemon-reload
  note "installed $SERVICE and daemon-reloaded"
fi
if [[ $ENABLE -eq 1 && $HAVE_BUS -eq 1 ]]; then
  if [[ $DRY -eq 1 ]]; then
    note "would run: systemctl --user enable $SERVICE"
  elif systemctl --user enable "$SERVICE" >/dev/null 2>&1; then
    note "enabled $SERVICE"
  else
    note "warning: enable failed — start it manually: systemctl --user enable --now $SERVICE"
  fi
fi

# Settings-panel unit (LOCA-33): OFF unless the operator opts in with
# AGENTY_ENABLE_PANEL=1. Idempotence contract: an identical unit is a no-op,
# and a DIFFERING existing unit is never overwritten — the operator owns it
# (remove or update it by hand to adopt the repo template). uninstall.sh
# removes the unit with a backup, like the other units.
panel_unit_dst="$SYSTEMD_DIR/$PANEL_SERVICE"
if [[ $PANEL_OPTIN -eq 0 ]]; then
  if [[ -e "$panel_unit_dst" ]]; then
    note "panel service already present, opt-in not set — left in place: $panel_unit_dst"
  else
    note "panel service not installed (default OFF — opt in: AGENTY_ENABLE_PANEL=1 ./install.sh)"
  fi
elif [[ $HAVE_BUS -eq 0 ]]; then
  note "warning: AGENTY_ENABLE_PANEL=1 but no systemd user manager — $PANEL_SERVICE NOT installed"
elif [[ -e "$panel_unit_dst" ]] && cmp -s "$REPO/systemd/$PANEL_SERVICE" "$panel_unit_dst"; then
  note "ok (identical): $panel_unit_dst"
elif [[ -e "$panel_unit_dst" ]]; then
  note "left in place (differs from the repo template — never overwritten): $panel_unit_dst"
  note "         (remove or update it by hand to adopt the repo version)"
elif [[ $DRY -eq 1 ]]; then
  note "would install $PANEL_SERVICE and daemon-reload"
else
  mkdir -p "$SYSTEMD_DIR"
  install -m 644 "$REPO/systemd/$PANEL_SERVICE" "$panel_unit_dst"
  systemctl --user daemon-reload
  note "installed $PANEL_SERVICE and daemon-reloaded"
fi
if [[ $PANEL_OPTIN -eq 1 && $ENABLE -eq 1 && $HAVE_BUS -eq 1 ]]; then
  if [[ $DRY -eq 1 ]]; then
    note "would run: systemctl --user enable $PANEL_SERVICE"
  elif systemctl --user enable "$PANEL_SERVICE" >/dev/null 2>&1; then
    note "enabled $PANEL_SERVICE — start it with: systemctl --user start $PANEL_SERVICE"
  else
    note "warning: panel enable failed — run: systemctl --user enable --now $PANEL_SERVICE"
  fi
fi

# Web-UI unit (LOCA-87): OFF unless the operator opts in with
# AGENTY_ENABLE_UI=1 — the unit serves a PAM login and the operational API
# on a network bind, so this opt-in matters more than the panel's. Same
# idempotence contract as the panel unit: an identical unit is a no-op, and
# a DIFFERING existing unit is never overwritten — the operator owns it.
# uninstall.sh removes the unit with a backup, like the other units.
ui_unit_dst="$SYSTEMD_DIR/$UI_SERVICE"
if [[ $UI_OPTIN -eq 0 ]]; then
  if [[ -e "$ui_unit_dst" ]]; then
    note "ui service already present, opt-in not set — left in place: $ui_unit_dst"
  else
    note "ui service not installed (default OFF — opt in: AGENTY_ENABLE_UI=1 ./install.sh)"
  fi
elif [[ $HAVE_BUS -eq 0 ]]; then
  note "warning: AGENTY_ENABLE_UI=1 but no systemd user manager — $UI_SERVICE NOT installed"
elif [[ -e "$ui_unit_dst" ]] && cmp -s "$REPO/systemd/$UI_SERVICE" "$ui_unit_dst"; then
  note "ok (identical): $ui_unit_dst"
elif [[ -e "$ui_unit_dst" ]]; then
  note "left in place (differs from the repo template — never overwritten): $ui_unit_dst"
  note "         (remove or update it by hand to adopt the repo version)"
elif [[ $DRY -eq 1 ]]; then
  note "would install $UI_SERVICE and daemon-reload"
else
  mkdir -p "$SYSTEMD_DIR"
  install -m 644 "$REPO/systemd/$UI_SERVICE" "$ui_unit_dst"
  systemctl --user daemon-reload
  note "installed $UI_SERVICE and daemon-reloaded"
fi
if [[ $UI_OPTIN -eq 1 && $ENABLE -eq 1 && $HAVE_BUS -eq 1 ]]; then
  if [[ $DRY -eq 1 ]]; then
    note "would run: systemctl --user enable $UI_SERVICE"
  elif systemctl --user enable "$UI_SERVICE" >/dev/null 2>&1; then
    note "enabled $UI_SERVICE — start it with: systemctl --user start $UI_SERVICE"
    note "         (it starts on the default 0.0.0.0 bind with a loud warning — narrow the scope with 'agenty ui --local', '--network <addr>' or UI_BIND; a broken TLS pair still refuses — LOCA-96 bind policy)"
  else
    note "warning: ui enable failed — run: systemctl --user enable --now $UI_SERVICE"
  fi
fi
# LOCA-234: the deploy refreshes an installed+ACTIVE ui unit too — a unit
# left running on the replaced binary has the same stale-panel gap the
# detached session had (the panel serves the previous version's code and
# routes until the unit is restarted). Only an active unit is restarted;
# an installed-but-stopped unit stays stopped — deploying code never starts
# a service. Independent of the opt-in: the opt-in gates INSTALLING the
# unit, not refreshing a unit the operator already runs.
if [[ $HAVE_BUS -eq 1 && -e "$ui_unit_dst" ]]; then
  if [[ $DRY -eq 1 ]]; then
    note "would refresh $UI_SERVICE if it is running (systemctl --user restart)"
  elif systemctl --user is-active --quiet "$UI_SERVICE"; then
    if systemctl --user restart "$UI_SERVICE" >/dev/null 2>&1; then
      note "restarted $UI_SERVICE on the deployed binary"
    else
      note "warning: restart of $UI_SERVICE failed — run: systemctl --user restart $UI_SERVICE"
    fi
  else
    note "$UI_SERVICE installed but not running — left stopped"
  fi
fi

# Dependency-maintenance (LOCA-4) and custom-watcher (LOCA-57) units. Same
# graceful-skip pattern as the rotation watcher above. Each SERVICE has no
# [Install] section on purpose — it is run by its TIMER or by hand, never at
# boot — so only the timers are enabled below.
#
# LOCA-81: the maintenance timer's cadence is an operator tunable. The live
# maintenance.conf (seeded once, never overwritten) may carry
# MAINT_ON_CALENDAR — a systemd OnCalendar expression; when it does, the
# installed timer's OnCalendar line is rendered from it. No key (or an empty
# value — a conf predating LOCA-81) keeps the repo template's shipped
# default: HOURLY, every hour at :00 (LOCA-119, 2026-12-17; LOCA-81 had
# shipped DAILY 04:00). The render replaces exactly that one line, so a
# conf-less machine gets the template byte-for-byte and re-runs stay
# idempotent (identical-content check below, no new backups).
maint_timer_src="$REPO/systemd/agenty-maintenance.timer"
maint_timer_tmp=""
maint_cadence=""
if [[ -f "$CONF_DIR/maintenance.conf" ]]; then
  # The conf is the operator's bash config — maintenance.sh sources it the
  # same way — so read the one key in a guarded subshell (source failures and
  # unset variables are absorbed; nothing else the conf does can leak out).
  maint_cadence="$(
    ( set +u
      # shellcheck disable=SC1090
      source "$CONF_DIR/maintenance.conf" >/dev/null 2>&1 || true
      printf '%s' "${MAINT_ON_CALENDAR:-}" )
  )"
fi
if [[ -n "$maint_cadence" ]]; then
  maint_timer_tmp="$(mktemp "${TMPDIR:-/tmp}/agenty-maint-timer.XXXXXX")"
  trap 'rm -f "$maint_timer_tmp"' EXIT
  sed "s|^OnCalendar=.*|OnCalendar=$maint_cadence|" \
    "$maint_timer_src" > "$maint_timer_tmp"
  maint_timer_src="$maint_timer_tmp"
  note "maintenance timer cadence: $maint_cadence (from maintenance.conf)"
fi
# LOCA-250: the audit timer's cadence — the same LOCA-81 pattern for the
# audit scheduler: AUDIT_ON_CALENDAR in the live audit.conf (seeded once,
# never overwritten) is a systemd OnCalendar expression rendered into
# agenty-audit.timer below. No key (or an empty value) keeps the shipped
# default on the template's line: DAILY 04:00. The render replaces exactly
# that one line, so re-runs stay idempotent (identical-content check below,
# no new backups).
audit_timer_src="$REPO/systemd/agenty-audit.timer"
audit_timer_tmp=""
audit_cadence=""
if [[ -f "$CONF_DIR/audit.conf" ]]; then
  audit_cadence="$(
    ( set +u
      # shellcheck disable=SC1090
      source "$CONF_DIR/audit.conf" >/dev/null 2>&1 || true
      printf '%s' "${AUDIT_ON_CALENDAR:-}" )
  )"
fi
if [[ -n "$audit_cadence" ]]; then
  audit_timer_tmp="$(mktemp "${TMPDIR:-/tmp}/agenty-audit-timer.XXXXXX")"
  trap 'rm -f "$maint_timer_tmp" "$audit_timer_tmp"' EXIT
  sed "s|^OnCalendar=.*|OnCalendar=$audit_cadence|" \
    "$audit_timer_src" > "$audit_timer_tmp"
  audit_timer_src="$audit_timer_tmp"
  note "audit timer cadence: $audit_cadence (from audit.conf)"
fi
# LOCA-278: the bootstrap timer's cadence — the same LOCA-81/LOCA-250 pattern:
# BOOTSTRAP_ON_CALENDAR in the live bootstrap.conf (seeded once, never
# overwritten) is a systemd OnCalendar expression rendered into
# agenty-bootstrap.timer below. No key (or an empty value) keeps the shipped
# default on the template's line: DAILY 05:00.
bootstrap_timer_src="$REPO/systemd/agenty-bootstrap.timer"
bootstrap_timer_tmp=""
bootstrap_cadence=""
if [[ -f "$CONF_DIR/bootstrap.conf" ]]; then
  bootstrap_cadence="$(
    ( set +u
      # shellcheck disable=SC1090
      source "$CONF_DIR/bootstrap.conf" >/dev/null 2>&1 || true
      printf '%s' "${BOOTSTRAP_ON_CALENDAR:-}" )
  )"
fi
if [[ -n "$bootstrap_cadence" ]]; then
  bootstrap_timer_tmp="$(mktemp "${TMPDIR:-/tmp}/agenty-bootstrap-timer.XXXXXX")"
  trap 'rm -f "$maint_timer_tmp" "$audit_timer_tmp" "$bootstrap_timer_tmp"' EXIT
  sed "s|^OnCalendar=.*|OnCalendar=$bootstrap_cadence|" \
    "$bootstrap_timer_src" > "$bootstrap_timer_tmp"
  bootstrap_timer_src="$bootstrap_timer_tmp"
  note "bootstrap timer cadence: $bootstrap_cadence (from bootstrap.conf)"
fi
for u in agenty-maintenance.service agenty-maintenance.timer \
         agenty-custom.service agenty-custom.timer \
         agenty-audit.service agenty-audit.timer \
         agenty-bootstrap.service agenty-bootstrap.timer; do
  unit_dst="$SYSTEMD_DIR/$u"
  unit_src="$REPO/systemd/$u"
  [[ "$u" == "agenty-maintenance.timer" ]] && unit_src="$maint_timer_src"
  [[ "$u" == "agenty-audit.timer" ]] && unit_src="$audit_timer_src"
  [[ "$u" == "agenty-bootstrap.timer" ]] && unit_src="$bootstrap_timer_src"
  # LOCA-250/LOCA-278: the audit and bootstrap units ship only with the Go
  # binary — a bash-fallback deploy has neither engine, and a timer firing
  # `agenty audit scan --timer` / `agenty bootstrap scan --timer` against the
  # wrapper would fail on every fire. The conf seeds above still run (harmless
  # data; the binary reads them when Go mode returns).
  if [[ ( "$u" == agenty-audit.* || "$u" == agenty-bootstrap.* ) && $GO_MODE -eq 0 ]]; then
    note "skipped $u — no Go toolchain (bash fallback has no audit/bootstrap engine)"
    continue
  fi
  if [[ $HAVE_BUS -eq 0 ]]; then
    note "warning: no user bus — $u NOT installed (code+config above are fine)"
  elif [[ -e "$unit_dst" ]] && cmp -s "$unit_src" "$unit_dst"; then
    note "ok (identical): $unit_dst"
  elif [[ $DRY -eq 1 ]]; then
    note "would install $u and daemon-reload"
  else
    mkdir -p "$SYSTEMD_DIR"
    if [[ -e "$unit_dst" ]]; then
      cp -a "$unit_dst" "$unit_dst.bak-pre-repo-$TS"
      note "backed up old $u as $(basename "$unit_dst").bak-pre-repo-$TS"
    fi
    install -m 644 "$unit_src" "$unit_dst"
    note "installed $u"
  fi
  # one daemon-reload after both units landed (loop tail below re-runs it once)
done
if [[ $HAVE_BUS -eq 1 && $DRY -eq 0 ]]; then
  systemctl --user daemon-reload
  note "daemon-reloaded"
fi
if [[ $ENABLE -eq 1 && $HAVE_BUS -eq 1 && $DRY -eq 0 ]]; then
  if systemctl --user enable agenty-maintenance.timer >/dev/null 2>&1; then
    if [[ -n "$maint_cadence" ]]; then
      note "enabled agenty-maintenance.timer — first pass: next fire at $maint_cadence (maintenance.conf)"
    else
      note "enabled agenty-maintenance.timer — first pass: next hourly fire"
    fi
  else
    note "warning: timer enable failed — run: systemctl --user enable agenty-maintenance.timer"
  fi
elif [[ $ENABLE -eq 1 && $DRY -eq 1 ]]; then
  note "would run: systemctl --user enable agenty-maintenance.timer"
fi
# LOCA-57: the custom-watchers timer — the same enable pattern as the
# maintenance timer (only the timer is enabled; the service has no [Install] and
# is started by the timer or by hand).
if [[ $ENABLE -eq 1 && $HAVE_BUS -eq 1 && $DRY -eq 0 ]]; then
  if systemctl --user enable agenty-custom.timer >/dev/null 2>&1; then
    note "enabled agenty-custom.timer — custom watchers fire every minute"
  else
    note "warning: timer enable failed — run: systemctl --user enable agenty-custom.timer"
  fi
elif [[ $ENABLE -eq 1 && $DRY -eq 1 ]]; then
  note "would run: systemctl --user enable agenty-custom.timer"
fi
# LOCA-250: the audit timer — the same enable pattern (only the timer is
# enabled; the service has no [Install] and is run by the timer or by hand).
# Go mode only, matching the unit-install guard above.
if [[ $ENABLE -eq 1 && $GO_MODE -eq 1 && $HAVE_BUS -eq 1 && $DRY -eq 0 ]]; then
  if systemctl --user enable agenty-audit.timer >/dev/null 2>&1; then
    if [[ -n "$audit_cadence" ]]; then
      note "enabled agenty-audit.timer — next audit pass: next fire at $audit_cadence (audit.conf)"
    else
      note "enabled agenty-audit.timer — next audit pass: next daily fire at 04:00"
    fi
  else
    note "warning: timer enable failed — run: systemctl --user enable agenty-audit.timer"
  fi
elif [[ $ENABLE -eq 1 && $GO_MODE -eq 1 && $DRY -eq 1 ]]; then
  note "would run: systemctl --user enable agenty-audit.timer"
fi
# LOCA-278: the bootstrap timer — the same enable pattern (only the timer is
# enabled; the service has no [Install] and is run by the timer or by hand).
# Go mode only, matching the unit-install guard above.
if [[ $ENABLE -eq 1 && $GO_MODE -eq 1 && $HAVE_BUS -eq 1 && $DRY -eq 0 ]]; then
  if systemctl --user enable agenty-bootstrap.timer >/dev/null 2>&1; then
    if [[ -n "$bootstrap_cadence" ]]; then
      note "enabled agenty-bootstrap.timer — next scan pass: next fire at $bootstrap_cadence (bootstrap.conf)"
    else
      note "enabled agenty-bootstrap.timer — next scan pass: next daily fire at 05:00"
    fi
  else
    note "warning: timer enable failed — run: systemctl --user enable agenty-bootstrap.timer"
  fi
elif [[ $ENABLE -eq 1 && $GO_MODE -eq 1 && $DRY -eq 1 ]]; then
  note "would run: systemctl --user enable agenty-bootstrap.timer"
fi

# --------------------------------------------- background ui refresh (LOCA-234)
# A detached `agenty ui -d` session holds the OLD binary's inode: after this
# script replaces ~/.local/bin/agenty the live panel keeps serving the
# previous version's code and routes until someone restarts the process by
# hand (LOCA-234 — observed live: /api/workers 404'd across three deploys).
# The deploy refreshes it here: a live session — pid record at
# $HOME/.local/state/agenty/ui/ui.pid plus the --__serve-bg cmdline marker,
# the same identity gate ui_bg.go applies, so a reused pid is never treated
# as a session — is stopped and relaunched detached on the just-deployed
# binary. No session, including a stale record, is a clean no-op: no error,
# no spawn, and this step never writes the state dir (the binary's own
# on-sight cleanup owns the record). The unit refresh above covers the
# opt-in systemd service; this covers the detached session.
UI_PID_FILE="$HOME/.local/state/agenty/ui/ui.pid"
UI_SERVE_BG_MARKER="--__serve-bg"

# ui_live_session_pid — echo the pid of a live background ui session, or
# nothing. Mirrors uiRunningSession: usable pid, signal-0 alive, and the
# background marker in the process's cmdline.
ui_live_session_pid() {
  local pid cl
  [[ -f "$UI_PID_FILE" ]] || return 1
  pid="$(cat "$UI_PID_FILE" 2>/dev/null || true)"
  # trim leading/trailing whitespace only — an internal newline is garbage,
  # exactly as strconv.Atoi's contract treats it
  pid="${pid#"${pid%%[![:space:]]*}"}"
  pid="${pid%"${pid##*[![:space:]]}"}"
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  cl="$(tr '\0' '\n' < "/proc/$pid/cmdline" 2>/dev/null || true)"
  [[ "$cl" == *"$UI_SERVE_BG_MARKER"* ]] || return 1
  printf '%s' "$pid"
}

step "Background ui refresh (LOCA-234)"
if pid="$(ui_live_session_pid)"; then
  if [[ $DRY -eq 1 ]]; then
    note "would stop the background ui session (pid $pid) and relaunch it on the deployed binary"
  elif (( GO_MODE )); then
    note "background ui session live (pid $pid) — stopping and relaunching on the deployed binary"
    "$BIN_DIR/agenty" ui stop || note "warning: ui stop failed — continuing"
    "$BIN_DIR/agenty" ui -d || note "warning: ui relaunch failed — start it manually: agenty ui -d"
  else
    note "warning: background ui session live (pid $pid) — a bash deployment cannot"
    note "         refresh it (the wrapper has no ui subcommand); by hand:"
    note "         agenty ui stop && agenty ui -d"
  fi
else
  note "no background ui session — nothing to refresh"
fi

# ---------------------------------------------------------------------- summary
step "Done"
version_note=""
if [[ -f "$REPO/VERSION" ]]; then
  version_note="framework version: $(cat "$REPO/VERSION")"
fi
if [[ $LINK -eq 1 ]]; then
  mode_note="link mode — repo edits go live immediately; verify with 'agenty watch --status' after changes"
  if (( GO_MODE )); then
    mode_note="$mode_note (EXCEPT Go sources: re-run ./install.sh --link to rebuild go/agenty)"
  fi
else
  mode_note="copy mode — re-run ./install.sh after editing the repo"
fi
[[ -n "$version_note" ]] && note "$version_note"
# LOCA-259 (operator revision): the NVD API key is the operator's personal
# credential and the vulnerability layer stays inert without it. On an
# interactive TTY the installer ASKS for it — optional (Enter skips), input
# hidden, and the read is time-bounded so an unattended terminal (or a pty
# whose peer never sends data) skips instead of hanging the install.
# Non-interactive installs (CI, scripts, the pre-commit hook) skip the step
# SILENTLY — the durable remediation surface is the `agenty audit`
# misconfiguration finding (area config, LOCA-259). A given key is seeded
# ONCE into $CONF_DIR/nvd.env (mode 600); an existing file is never touched,
# and the key is never printed or logged anywhere.
if [[ ! -f "$CONF_DIR/nvd.env" && -z "${NVD_API_KEY:-}" ]]; then
  if [[ $DRY -eq 1 ]]; then
    if [[ -t 0 && -t 1 ]]; then
      note "would ask for the NVD API key (optional) — --dry-run changes nothing"
    fi
  elif [[ -t 0 && -t 1 ]]; then
    printf 'NVD API key (optional — paste to store, Enter to skip; input hidden): '
    # -t 30 bounds the wait (a walked-away terminal skips, never hangs);
    # the || catches timeout, EOF and Ctrl-D alike — all take the skip path.
    IFS= read -rs -t 30 nvd_key_input || nvd_key_input=""
    if [[ -n "$nvd_key_input" ]]; then
      # umask 077 in the subshell: the file is born 600; the chmod is the
      # explicit guarantee (never a window where a key file is group-readable).
      if mkdir -p "$CONF_DIR" \
         && ( umask 077; printf 'NVD_API_KEY=%s\n' "$nvd_key_input" > "$CONF_DIR/nvd.env" ) \
         && chmod 600 "$CONF_DIR/nvd.env"; then
        note "NVD API key stored in $CONF_DIR/nvd.env (mode 600) — the vulnerability layer activates on its next maintenance pass."
      else
        note "warning: could not store the NVD API key in $CONF_DIR/nvd.env — the layer stays inert until the key is in place"
      fi
    else
      note "NVD vulnerability layer: no API key — request one (instant, free) at https://nvd.nist.gov/developers/request-an-api-key, then store it machine-wide: printf 'NVD_API_KEY=<key>\\n' > $CONF_DIR/nvd.env && chmod 600 $CONF_DIR/nvd.env"
    fi
  fi
fi
cat <<EOF
Deployed from $REPO ($mode_note).

Next steps:
  * start the watcher:   systemctl --user start $SERVICE
  * inspect its state:   agenty watch --status
  * use the wrapper:     cd <project> && agenty
  * list sessions:        agenty --list
  * maintenance status:  ~/.local/share/agenty/maintenance.sh --status
  * audit status:       agenty audit --status   (cadence, last pass, knobs)
  * custom watchers:    agenty watchers list   (defs: ~/.config/agenty/watchers.d/)
EOF

# ------------------------------------------------------------------ wizard hook
# LOCA-52: the setup-wizard hook. The hint prints on an interactive TTY only —
# CI and scripted installs never see it (the non-interactive contract, pinned
# by tests/smoke.sh "== install-time wizard hook (LOCA-52) ==").
if [[ -t 0 && -t 1 ]]; then
  note ""
  note "tip: run the guided setup wizard: agenty setup   (or re-run with --wizard)"
fi

# --wizard launches the wizard right after the deploy. Safety rides the
# wizard's own guards: a non-TTY start prints the remaining steps and exits 0
# (it never prompts from a script), and under --dry-run nothing launches —
# dry-run changes nothing, and an interactive wizard on a TTY would violate
# that. A missing binary (no toolchain, bash-fallback deploy) warns instead
# of failing the deploy — the timer-enable warning above is the precedent.
if [[ $WIZARD -eq 1 ]]; then
  if [[ $DRY -eq 1 ]]; then
    note "would run: $BIN_DIR/agenty setup  (--wizard does not launch under --dry-run)"
  elif [[ ! -x "$BIN_DIR/agenty" ]]; then
    note "warning: --wizard requested but no agenty binary deployed — run: agenty setup"
  else
    note "launching the setup wizard (--wizard)…"
    "$BIN_DIR/agenty" setup || note "warning: the wizard exited non-zero (the deploy itself succeeded)"
  fi
fi