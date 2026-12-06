#!/usr/bin/env bash
#
# install.sh — deploy the local-claude framework into the XDG layout.
#
# The repo is the source of truth; this script puts the runnable pieces where
# the live system expects them:
#
#   bin/local-claude                     -> ~/.local/bin/local-claude
#   watchers/task-rotation/watch.sh      -> ~/.local/share/local-claude/watch.sh
#   docs/DESIGN.md                       -> ~/.local/share/local-claude/DESIGN.md
#   templates/prompt-continue.md          -> ~/.config/local-claude/ (seed if missing)
#   templates/prompt-pull.md              -> ~/.config/local-claude/ (seed if missing)
#   templates/watch.conf.example           -> ~/.config/local-claude/watch.conf (seed)
#   config/paca-projects.json              -> ~/.config/local-claude/ (seed if missing)
#   config/MUTATION-SUSPENDED.md           -> ~/.config/local-claude/ (seed if missing)
#   .githooks/pre-commit                 -> repo-local core.hooksPath (test gate per commit)
#   systemd/local-claude-watch.service   -> ~/.config/systemd/user/ + daemon-reload + enable
#                                           (skipped gracefully when no user bus)
#
# Modes:
#   ./install.sh             copy (default; anything replaced is backed up)
#   ./install.sh --link       symlink live paths at this repo (development
#                             mode: edits here take effect immediately)
#   ./install.sh --dry-run   print the plan, change nothing
#   ./install.sh --no-enable  skip `systemctl --user enable`
#
# Safety:
#   * Live config under ~/.config/local-claude is NEVER overwritten — files are
#     seeded only when missing.
#   * Secret files (mcp-keep*.json with API keys) are never installed from the
#     repo; on a fresh box, fill in config/mcp-keep.template.json by hand.
#   * Replaced files are backed up next to themselves as *.bak-pre-repo-<ts>.

set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="$HOME/.local/bin"
SHARE_DIR="$HOME/.local/share/local-claude"
CONF_DIR="${LOCAL_CLAUDE_CONFIG_HOME:-$HOME/.config/local-claude}"
SYSTEMD_DIR="$HOME/.config/systemd/user"
SERVICE="local-claude-watch.service"
TS="$(date +%Y%m%d-%H%M%S)"
VLLM_URL="${LOCAL_CLAUDE_VLLM_URL:-http://localhost:8000}"

LINK=0; DRY=0; ENABLE=1

usage() {
  cat <<'EOF'
install.sh — deploy the local-claude framework (see the header comment for the
full file mapping).

Options:
  (default)     copy files into the live locations, backing up anything replaced
  --link        symlink the live code paths at this repo (development mode)
  --dry-run,-n  print what would happen, change nothing
  --no-enable   skip `systemctl --user enable local-claude-watch`
  -h, --help    this text

Config under ~/.config/local-claude is seeded only when missing and never
overwritten. Secret-bearing MCP files are never installed from the repo.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --link)      LINK=1 ;;
    --dry-run|-n) DRY=1 ;;
    --no-enable) ENABLE=0 ;;
    -h|--help)  usage; exit 0 ;;
    *) echo "install.sh: unknown option '$1' (see --help)" >&2; exit 2 ;;
  esac
  shift
done

step() { printf '\n== %s\n' "$*"; }
note() { printf '   %s\n' "$*"; }
rel()  { printf '%s' "${1#"$REPO"/}"; }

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

# seed_config SRC DST — machine config: copied only when missing, never overwritten.
seed_config() {
  local src="$1" dst="$2"
  if [[ -e "$dst" ]]; then
    note "kept existing: $dst"
    return 0
  fi
  if [[ $DRY -eq 1 ]]; then
    note "would seed $(rel "$src") -> $dst"
    return 0
  fi
  mkdir -p "$(dirname "$dst")"
  install -m 644 "$src" "$dst"
  note "seeded $dst"
}

# ------------------------------------------------------------------ preflight
step "Preflight: dependencies"
missing=0
for c in bash jq tmux flock git curl; do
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

# ----------------------------------------------------------------------- code
step "Code"
deploy_code "$REPO/bin/local-claude"                 "$BIN_DIR/local-claude"
deploy_code "$REPO/watchers/task-rotation/watch.sh"  "$SHARE_DIR/watch.sh"
deploy_code "$REPO/docs/DESIGN.md"                   "$SHARE_DIR/DESIGN.md" 644

# ---------------------------------------------------------------------- config
step "Config (seeded only when missing — live config is never overwritten)"
seed_config "$REPO/templates/prompt-continue.md"  "$CONF_DIR/prompt-continue.md"
seed_config "$REPO/templates/prompt-pull.md"      "$CONF_DIR/prompt-pull.md"
seed_config "$REPO/templates/watch.conf.example"  "$CONF_DIR/watch.conf"
seed_config "$REPO/config/paca-projects.json"     "$CONF_DIR/paca-projects.json"
seed_config "$REPO/config/MUTATION-SUSPENDED.md"  "$CONF_DIR/MUTATION-SUSPENDED.md"
if [[ ! -e "$CONF_DIR/mcp-keep.json" ]]; then
  note "mcp-keep.json NOT seeded (it holds API keys and is never committed)."
  note "On a fresh box, create it from config/mcp-keep.template.json by hand."
fi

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

# ---------------------------------------------------------------------- summary
step "Done"
version_note=""
if [[ -f "$REPO/VERSION" ]]; then
  version_note="framework version: $(cat "$REPO/VERSION")"
fi
if [[ $LINK -eq 1 ]]; then
  mode_note="link mode — repo edits go live immediately; verify with 'local-claude watch --status' after changes"
else
  mode_note="copy mode — re-run ./install.sh after editing the repo"
fi
[[ -n "$version_note" ]] && note "$version_note"
cat <<EOF
Deployed from $REPO ($mode_note).

Next steps:
  * start the watcher:   systemctl --user start $SERVICE
  * inspect its state:   local-claude watch --status
  * use the wrapper:     cd <project> && local-claude
  * list sessions:        local-claude --list
EOF