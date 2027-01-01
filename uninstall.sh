#!/usr/bin/env bash
#
# uninstall.sh — remove what install.sh deployed from THIS repo.
#
# Conservative by design:
#   * Removes only symlinks that point into this repo (link mode), or asks
#     before touching plain-file copies.
#   * Disables the systemd user services (rotation watcher, settings panel,
#     maintenance timer + service, custom-watcher timer + service, audit
#     timer + service, bootstrap timer + service) and stops them unless
#     --keep-running.
#   * NEVER touches ~/.config/agenty (machine config) or
#     ~/.local/state/agenty (watcher state, logs, locks).
#
# Options:
#   --dry-run,-n   print what would happen, change nothing
#   --keep-running  disable the service but do not stop a running watcher

set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$HOME/.local/bin/agenty"
SHARE="$HOME/.local/share/agenty"
SYSTEMD_DIR="$HOME/.config/systemd/user"
SERVICE="agenty-watch.service"
PANEL_SERVICE="agenty-panel.service"
UI_SERVICE="agenty-ui.service"
MAINT_SERVICE="agenty-maintenance.service"
MAINT_TIMER="agenty-maintenance.timer"
CUSTOM_SERVICE="agenty-custom.service"
CUSTOM_TIMER="agenty-custom.timer"
# LOCA-250: the audit scheduler units join the loop (installed by Go-mode
# installs only; the "service not installed" note covers the rest).
AUDIT_SERVICE="agenty-audit.service"
AUDIT_TIMER="agenty-audit.timer"
# LOCA-278: the bootstrap scan units join the same loop (Go-mode installs
# only, same note covers the rest).
BOOTSTRAP_SERVICE="agenty-bootstrap.service"
BOOTSTRAP_TIMER="agenty-bootstrap.timer"
TS="$(date +%Y%m%d-%H%M%S)"

DRY=0; KEEP_RUNNING=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run|-n) DRY=1 ;;
    --keep-running) KEEP_RUNNING=1 ;;
    -h|--help) sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "uninstall.sh: unknown option '$1'" >&2; exit 2 ;;
  esac
  shift
done

note() { printf '   %s\n' "$*"; }

# remove_if_repo_link PATH — remove only when it is a symlink into this repo.
remove_if_repo_link() {
  local p="$1"
  if [[ -L "$p" ]]; then
    local tgt; tgt="$(readlink -f "$p")"
    if [[ "$tgt" == "$REPO"/* ]]; then
      if [[ $DRY -eq 1 ]]; then note "would remove link $p -> ${tgt#"$REPO"/}"
      else rm -f "$p"; note "removed link $p"; fi
      return 0
    fi
  fi
  if [[ -e "$p" ]]; then
    note "left in place (not a link into this repo): $p — remove manually if wanted"
  fi
}

step() { printf '\n== %s\n' "$*"; }

step "systemd user services"
# LOCA-33: the panel unit joins the loop — it is usually NOT installed
# (default OFF, opt-in via AGENTY_ENABLE_PANEL=1); the list-unit-files gate
# below reports "service not installed" and skips it, exactly like the
# other units. When installed, it is disabled, stopped, backed up and
# removed like the rest. LOCA-87: the web-UI unit (opt-in via
# AGENTY_ENABLE_UI=1) joins the same loop.
for unit in "$SERVICE" "$PANEL_SERVICE" "$UI_SERVICE" "$MAINT_TIMER" "$MAINT_SERVICE" "$CUSTOM_TIMER" "$CUSTOM_SERVICE" "$AUDIT_TIMER" "$AUDIT_SERVICE" "$BOOTSTRAP_TIMER" "$BOOTSTRAP_SERVICE"; do
  if systemctl --user list-unit-files "$unit" >/dev/null 2>&1; then
    if [[ $DRY -eq 1 ]]; then
      note "would disable $unit$([[ $KEEP_RUNNING -eq 0 ]] && echo ' and stop it')"
    else
      systemctl --user disable "$unit" >/dev/null 2>&1 || true
      [[ $KEEP_RUNNING -eq 0 ]] && systemctl --user stop "$unit" 2>/dev/null || true
      local_unit="$SYSTEMD_DIR/$unit"
      [[ -e "$local_unit" ]] && { cp -a "$local_unit" "$local_unit.bak-uninstall-$TS"; rm -f "$local_unit"; }
      systemctl --user daemon-reload
      note "disabled $unit (backed up as $(basename "$unit").bak-uninstall-$TS)"
    fi
  else
    note "service not installed: $unit"
  fi
done

step "Code paths"
remove_if_repo_link "$BIN"
# LOCA-16: mcp-doctor is deployed from the repo like the other entry points,
# so uninstall handles it the same conservative way.
remove_if_repo_link "$HOME/.local/bin/mcp-doctor"
remove_if_repo_link "$SHARE/watch.sh"
remove_if_repo_link "$SHARE/maintenance.sh"
remove_if_repo_link "$SHARE/DESIGN.md"
# LOCA-41: the adapters tree deploys as a directory (copy mode) or a symlink
# (link mode); the conservative rule stays — a link into this repo is removed,
# a deployed copy is left in place with a note.
remove_if_repo_link "$SHARE/adapters"
# LOCA-151: the catalog seed trees deploy to the share tree like the adapters
# tree — same conservative rule: a link into this repo is removed (link mode);
# a deployed copy is framework data and stays, with a note. The USER catalog
# (~/.config/agenty/{workflows,skills,workers}/) is machine config and is
# never touched here — it may hold the one-shot migration's copies of
# customized legacy prompts (install.sh, LOCA-151).
remove_if_repo_link "$SHARE/workflows"
remove_if_repo_link "$SHARE/skills"
remove_if_repo_link "$SHARE/workers"
# LOCA-277: the bootstrap baseline profiles deploy like the catalog seeds —
# same conservative rule (a link into this repo is removed; a copy stays).
remove_if_repo_link "$SHARE/baselines"
# LOCA-42: the tool catalog (browsing data) and its collector deploy from the
# repo like the rest — same conservative rule.
remove_if_repo_link "$SHARE/tool-catalog.json"
remove_if_repo_link "$HOME/.local/bin/collect-tool-catalog"
# LOCA-249: the audit scan brief deploys from the repo like the rest — same
# conservative rule (a link into this repo is removed; a copy stays).
remove_if_repo_link "$SHARE/audit/scan-prompt.md"

step "Kept"
cat <<'EOF'
   ~/.config/agenty/   (machine config — prompts, watch.conf, MCP allowlist)
   ~/.local/state/agenty/  (watcher state, logs, locks)
Remove those by hand if you really want a full purge.
EOF