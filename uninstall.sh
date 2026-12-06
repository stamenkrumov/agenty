#!/usr/bin/env bash
#
# uninstall.sh — remove what install.sh deployed from THIS repo.
#
# Conservative by design:
#   * Removes only symlinks that point into this repo (link mode), or asks
#     before touching plain-file copies.
#   * Disables the systemd user service (and stops it unless --keep-running).
#   * NEVER touches ~/.config/local-claude (machine config) or
#     ~/.local/state/local-claude (watcher state, logs, locks).
#
# Options:
#   --dry-run,-n   print what would happen, change nothing
#   --keep-running  disable the service but do not stop a running watcher

set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="$HOME/.local/bin/local-claude"
SHARE="$HOME/.local/share/local-claude"
SYSTEMD_DIR="$HOME/.config/systemd/user"
SERVICE="local-claude-watch.service"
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

step "systemd user service"
if systemctl --user list-unit-files "$SERVICE" >/dev/null 2>&1; then
  if [[ $DRY -eq 1 ]]; then
    note "would disable $SERVICE$([[ $KEEP_RUNNING -eq 0 ]] && echo ' and stop it')"
  else
    systemctl --user disable "$SERVICE" >/dev/null 2>&1 || true
    [[ $KEEP_RUNNING -eq 0 ]] && systemctl --user stop "$SERVICE" 2>/dev/null || true
    local_unit="$SYSTEMD_DIR/$SERVICE"
    [[ -e "$local_unit" ]] && { cp -a "$local_unit" "$local_unit.bak-uninstall-$TS"; rm -f "$local_unit"; }
    systemctl --user daemon-reload
    note "disabled (unit backed up as $(basename "$SERVICE").bak-uninstall-$TS)"
  fi
else
  note "service not installed"
fi

step "Code paths"
remove_if_repo_link "$BIN"
remove_if_repo_link "$SHARE/watch.sh"
remove_if_repo_link "$SHARE/DESIGN.md"

step "Kept"
cat <<'EOF'
   ~/.config/local-claude/   (machine config — prompts, watch.conf, MCP allowlist)
   ~/.local/state/local-claude/  (watcher state, logs, locks)
Remove those by hand if you really want a full purge.
EOF