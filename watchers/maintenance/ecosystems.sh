#!/usr/bin/env bash
#
# ecosystems.sh — the context-aware maintainer's ecosystem library (LOCA-260).
#
# Purpose: the detection, toolchain-resolution, Go-proxy and static-analysis
# primitives the maintenance watcher (maintenance.sh) sources beside itself.
# This is a LIBRARY — it is never executed directly; every entry point is a
# function the caller guards with `command -v` (the missing-library shape the
# NVD layer established in LOCA-259: a pass stays green, the gap is logged).
#
# What lives here:
#   * eco_detect          — detect a project's ecosystems from its CONTENTS
#                           (Go modules, Gradle, npm, pip, Rust), one
#                           "eco|subdir" line per marker found; pure file
#                           reads, no tool is invoked.
#   * tool_resolve        — resolve a scan tool DYNAMICALLY: the project's
#                           declared version first (.nvmrc / engines.node
#                           against the nvm tree), then the service PATH,
#                           then the highest nvm-installed copy, then the
#                           well-known install locations. A tool that does
#                           not resolve is the caller's toolgap finding —
#                           "present but unscannable" is a misconfiguration,
#                           never a silent zero.
#   * fetch_versions_go   — the module-proxy version list for a Go module
#                           (the same override-for-mirrors/tests discipline as
#                           MAINT_MAVEN_BASE / MAINT_PYPI_BASE).
#   * go_mod_requires     — the DIRECT requires of a go.mod (indirect
#                           requires are transitive noise: govulncheck covers
#                           their vulnerabilities; they file no currency).
#   * sast_scan          — the code-level security analysis: committed
#                           secrets, injection-prone patterns, insecure
#                           config. It emits "rule|severity|file:line" hits
#                           and NEVER the matched content — the value is
#                           redacted by construction, so no secret can leak
#                           through a task description or the report. The
#                           report-and-schedule hard limit applies in full:
#                           this scanner reads project code, never writes it.
#
# Sourced AFTER the conf block in maintenance.sh, so the live conf's
# MAINT_GO_PROXY_BASE / MAINT_SAST win over the defaults (the conf is seeded
# once and never overwritten; the built-ins must stay sensible on their own).

# Double-sourcing guard (the watcher sources this once per pass; a second
# source would re-run the rule table for nothing).
[[ -n "${_AGENTY_ECOSYSTEMS_SOURCED:-}" ]] && return 0
_AGENTY_ECOSYSTEMS_SOURCED=1

# ---------------------------------------------------------------- detection
# The marker map — one find pass, one case per filename. Subdir depth is
# capped (monorepos keep their stacks two levels down: frontend/<app>), and
# the pruned dirs are exactly the ones that hold generated or vendored
# copies of the same markers (a vendored go.mod is a DEPENDENCY's module, not
# a second ecosystem of the project).
eco_detect() { # $1=root → one "eco|subdir" line per marker, sorted+deduped
  local root="$1" f rel eco
  [[ -d "$root" ]] || return 0
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    case "${f##*/}" in
      go.mod|go.work)                                                    eco=go ;;
      build.gradle|build.gradle.kts|settings.gradle|settings.gradle.kts) eco=gradle ;;
      package.json)                                                      eco=npm ;;
      pyproject.toml|setup.py|setup.cfg|Pipfile|requirements.txt)        eco=pip ;;
      requirements*.txt)                                                  eco=pip ;;
      Cargo.toml)                                                        eco=rust ;;
      *) continue ;;
    esac
    rel="${f#"$root"/}"     # root-level marker → bare filename; subdir → "sub/file"
    rel="${rel%/*}"          # subdir → its directory; root-level → still the filename
    [[ "$rel" == "${f##*/}" ]] && rel="."
    printf '%s|%s\n' "$eco" "$rel"
  done < <(find "$root" -maxdepth 4 \
      \( -name .git -o -name node_modules -o -name build -o -name dist \
         -o -name target -o -name vendor -o -name .gradle -o -name .mcp \
         -o -name __pycache__ -o -name .venv -o -name venv -o -name .idea \
         -o -name .next \) -prune -o \
      -type f \( -name go.mod -o -name go.work -o -name build.gradle \
           -o -name build.gradle.kts -o -name settings.gradle \
           -o -name settings.gradle.kts -o -name package.json \
           -o -name pyproject.toml -o -name setup.py -o -name setup.cfg \
           -o -name Pipfile -o -name 'requirements*.txt' -o -name Cargo.toml \) \
      -print 2>/dev/null) | sort -u
}

# ------------------------------------------------------- toolchain resolution
# The declared node version of a project: .nvmrc first, then package.json's
# engines.node (the two declaration faces a JS/TS project actually carries).
declared_node_version() { # $1=root → the raw declaration; empty = undeclared
  local root="$1" d=""
  if [[ -f "$root/.nvmrc" ]]; then
    d=$(head -1 "$root/.nvmrc" 2>/dev/null | tr -d ' \t\r\n')
  elif [[ -f "$root/package.json" ]] && jq -e . >/dev/null 2>&1 <"$root/package.json"; then
    d=$(jq -r '.engines.node // empty' "$root/package.json" 2>/dev/null | head -1 | tr -d ' \t\r\n')
  fi
  # A range or a "node"/"v"-prefixed pin ("^22.0.0", "v22", "node 22") all
  # reduce to the same thing for resolution: the declaration text. The MAJOR
  # is extracted by the caller (grep -oE '[0-9]+'), exactly as the LTS floor
  # check does — one parsing discipline, two consumers.
  printf '%s' "$d"
}

# nvm_resolve — the nvm-installed copy matching the project's DECLARED major.
# Only node-family tools (npm/node/npx) have a project declaration face; for
# any other tool this returns rc 1 immediately and tool_resolve falls to PATH.
nvm_resolve() { # $1=tool $2=root(optional) → binary path; rc 1 = no match
  local tool="$1" root="${2:-}" decl maj v base
  case "$tool" in npm|node|npx|corepack) ;; *) return 1 ;; esac
  [[ -n "${NVM_DIR:-}" ]] || NVM_DIR="${HOME}/.nvm"
  base="$NVM_DIR/versions/node"
  [[ -d "$base" ]] || return 1
  [[ -n "$root" && -d "$root" ]] || return 1
  decl=$(declared_node_version "$root") || decl=""
  [[ -n "$decl" ]] || return 1
  # || true: a digit-free declaration ("lts/*") exits grep 1 — under
  # pipefail+set -e that would kill the pass; the rc-1 return below is the
  # honest outcome (no major declared → nothing to resolve).
  maj=$(grep -oE '[0-9]+' <<<"$decl" | head -1) || true
  [[ -n "$maj" ]] || return 1
  # The highest installed patch of the declared major (sort -V: v22.5.0 < v22.9.1).
  v=$(find "$base" -maxdepth 1 -type d -name "v${maj}.*" 2>/dev/null | sed 's#.*/##' | sort -V | tail -1) || true
  [[ -n "$v" && -x "$base/$v/bin/$tool" ]] || return 1
  printf '%s' "$base/$v/bin/$tool"
}

# nvm_resolve_highest — the highest nvm-installed copy of a tool, when the
# project declares nothing and the PATH holds none (the resolution's third
# step: better a real toolchain than a toolgap finding).
nvm_resolve_highest() { # $1=tool → binary path; rc 1 = none installed
  local tool="$1" v base
  case "$tool" in npm|node|npx|corepack) ;; *) return 1 ;; esac
  [[ -n "${NVM_DIR:-}" ]] || NVM_DIR="${HOME}/.nvm"
  base="$NVM_DIR/versions/node"
  [[ -d "$base" ]] || return 1
  v=$(find "$base" -maxdepth 1 -type d -name 'v*' 2>/dev/null | sed 's#.*/##' | sort -V | tail -1) || true
  [[ -n "$v" && -x "$base/$v/bin/$tool" ]] || return 1
  printf '%s' "$base/$v/bin/$tool"
}

# tool_resolve — the dynamic resolution order (LOCA-260): a scan runs with
# the toolchain the PROJECT declares when there is one, otherwise with the
# best real toolchain this machine has. TOOL_RESOLVE_NOTE names the winning
# step for the log (the resolution is always auditable: "npm resolved →
# <path> (nvm, project-declared version)"). rc 1 = unresolvable — the caller
# files the toolgap finding; nothing here invents a binary.
TOOL_RESOLVE_NOTE=""
tool_resolve() { # $1=tool $2=root(optional, project dir for declarations)
  local tool="$1" root="${2:-}" p="" d
  # 1. the project's declared version, when nvm has it installed
  if p=$(nvm_resolve "$tool" "$root") && [[ -n "$p" ]]; then
    TOOL_RESOLVE_NOTE="nvm, project-declared version"
    printf '%s' "$p"; return 0
  fi
  # 2. whatever is on the service's PATH
  if p=$(command -v "$tool" 2>/dev/null) && [[ -n "$p" ]]; then
    TOOL_RESOLVE_NOTE="on PATH"
    printf '%s' "$p"; return 0
  fi
  # 3. the highest nvm-installed copy (nothing declared to honor)
  if p=$(nvm_resolve_highest "$tool") && [[ -n "$p" ]]; then
    TOOL_RESOLVE_NOTE="nvm (highest installed)"
    printf '%s' "$p"; return 0
  fi
  # 4. the well-known install locations (the ones this framework's own docs
  #    name: the Go toolchain, Homebrew on macOS, user-local bins)
  for d in "$HOME/.local/bin" /usr/local/bin /opt/homebrew/bin \
           /usr/local/go/bin "$HOME/go/bin" "$HOME/.local/go/bin"; do
    if [[ -x "$d/$tool" ]]; then
      TOOL_RESOLVE_NOTE="found in $d"
      printf '%s' "$d/$tool"; return 0
    fi
  done
  # 5. sdkman-style SDK dirs
  for d in "$HOME"/sdk/*/bin; do
    [[ -x "$d/$tool" ]] || continue
    TOOL_RESOLVE_NOTE="found in $d"
    printf '%s' "$d/$tool"; return 0
  done
  TOOL_RESOLVE_NOTE=""
  return 1
}

# ------------------------------------------------------------- Go ecosystem
# fetch_versions_go — the module proxy's version list for one module. The
# module-proxy protocol escapes an uppercase letter as "!lowercase"; the
# path guard is the same discipline fetch_versions_pypi/maven use (a
# coordinate is never pasted into a URL unchecked). rc≠0 = unavailable —
# the caller's conservative fallback, never a pass failure.
fetch_versions_go() { # $1=module path → newline-separated versions
  local mod="$1" esc="" c i base
  [[ "$mod" =~ ^[A-Za-z0-9._/-]+$ && "$mod" != *..* ]] || return 1
  base="${MAINT_GO_PROXY_BASE:-https://proxy.golang.org}"
  for ((i=0; i<${#mod}; i++)); do
    c="${mod:i:1}"
    if [[ "$c" == [A-Z] ]]; then esc+="!${c,}"; else esc+="$c"; fi
  done
  curl -fsS --max-time 10 "$base/$esc/@v/list" 2>/dev/null
}

# go_mod_requires — the DIRECT requires of a go.mod, one "module version"
# line per require. Both shapes are parsed (the single-line `require X v1`
# and the block `require ( ... )`); a `// indirect` marker skips the require
# — indirect requires are transitive noise (govulncheck covers their
# vulnerabilities; filing currency for every transitive dep would drown the
# board in noise the operator cannot act on).
go_mod_requires() { # $1=go.mod path
  awk '
    /^require[ \t]*\($/ { inblock=1; next }
    inblock && /^[ \t]*\)/ { inblock=0; next }
    inblock {
      line=$0
      if (line ~ /\/\/.*indirect/) next
      gsub(/\/\/.*$/, "", line)
      gsub(/^[ \t]+|[ \t]+$/, "", line)
      n=split(line, a, /[ \t]+/)
      if (n>=2 && a[2] ~ /^v[0-9]/) print a[1], a[2]
      next
    }
    /^require[ \t]+[^ \t(]/ {
      line=$0
      sub(/^require[ \t]+/, "", line)
      if (line ~ /\/\/.*indirect/) next
      gsub(/\/\/.*$/, "", line)
      n=split(line, a, /[ \t]+/)
      if (n>=2 && a[2] ~ /^v[0-9]/) print a[1], a[2]
    }
  ' "$1"
}

# ------------------------------------------------------ static security (SAST)
# The rule table — five INDEX-ALIGNED arrays, one per attribute. (A single
# pipe-delimited table was the first shape and it is wrong by construction:
# an ERE pattern legitimately contains "|" (alternation), which splits the
# record mid-pattern. Index alignment has no delimiter to collide with.)
#   scope narrows a rule to a file family (all | sh | py) — an eval rule has
#   no business firing on a .py file.
#   desc is the remediation line that travels with the filed task
#   (report-and-schedule: the task IS the fix path; the watcher never
#   touches the code).
SAST_IDS=(
  sast-aws-key
  sast-private-key
  sast-gh-token
  sast-slack-token
  sast-shell-injection
  sast-eval-injection
  sast-chmod-777
  sast-debug-flag
)
SAST_SEVS=(
  critical
  critical
  high
  high
  high
  high
  medium
  medium
)
SAST_PATS=(
  'AKIA[0-9A-Z]{16}'
  '-----BEGIN [A-Z ]*PRIVATE KEY-----'
  '(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36}'
  'xox[baprs]-[0-9A-Za-z-]{10,}'
  'os\.system\(|[[:space:]]shell[[:space:]]*=[[:space:]]*True'
  "eval[[:space:]]+[\"'\$]"
  'chmod[[:space:]]+(-R[[:space:]]+)?(0?777|a\+rwx)\b'
  '^[[:space:]]*DEBUG[[:space:]]*=[[:space:]]*True'
)
SAST_SCOPES=(all all all all all sh all py)
SAST_DESCS=(
  'Committed AWS access key id — rotate the key in the IAM console, then remove it from the file'
  'Private key material committed — rotate it, move it to a secret store, and purge it from the file'
  'GitHub token committed — revoke it in the GitHub settings and issue a replacement'
  'Slack token committed — revoke it in the Slack app settings and issue a replacement'
  'Shell execution built from interpolated input — pass argument lists / use parameterized APIs instead'
  'eval on an expansion — replace it with a direct invocation or a quoted, validated value'
  'World-writable permission — tighten to the minimum the project actually needs'
  'Debug mode enabled — it must be off outside development'
)

sast_rule_index() { # $1=rule-id → its index in the tables; rc 1 = unknown
  local want="$1" i
  for ((i=0; i<${#SAST_IDS[@]}; i++)); do
    if [[ "${SAST_IDS[i]}" == "$want" ]]; then printf '%s' "$i"; return 0; fi
  done
  return 1
}

sast_rule_desc() { # $1=rule-id → the rule's remediation line; rc 1 = unknown
  local i; i=$(sast_rule_index "$1") || return 1
  printf '%s' "${SAST_DESCS[i]}"
}

sast_rule_sev() { # $1=rule-id → the rule's severity; rc 1 = unknown
  local i; i=$(sast_rule_index "$1") || return 1
  printf '%s' "${SAST_SEVS[i]}"
}

# sast_in_scope — rc 0 when the file belongs to the rule's scope family.
sast_in_scope() { # $1=file $2=scope (all|sh|py)
  case "$2" in
    all) return 0 ;;
    sh)  case "$1" in *.sh|*.bash|*.zsh|*.ksh) return 0 ;; *) return 1 ;; esac ;;
    py)  case "$1" in *.py) return 0 ;; *) return 1 ;; esac ;;
    *)   return 1 ;;
  esac
}

# sast_scan — one hit line per match: "rule-id|severity|file:line". The
# matched CONTENT is never emitted (the redaction is structural: the caller
# has no secret to leak). In a git repo the scan is `git grep` over the
# TRACKED files — the committed-secrets threat model, one invocation per
# rule; outside a repo it is a pruned find + per-file grep (size-capped at
# 512 KB). Hits are capped per rule (12) — the report lists the first few
# and counts the rest; a repo dripping secrets gets one task per rule, not
# one per occurrence.
sast_scan() { # $1=root → hit lines on stdout; rc 0 always (an empty result
  #            is the honest "nothing matched", never an error)
  local root="$1" i id sev pat scope f ln n raw top=""
  local -a files=() gspec=(.)
  if top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null) && [[ -n "$top" ]]; then
    : # git branch below
  else
    top=""
    while IFS= read -r f; do
      [[ -n "$f" ]] || continue
      files+=("$f")
    done < <(find "$root" -maxdepth 6 \
        \( -name .git -o -name node_modules -o -name build -o -name dist \
           -o -name target -o -name vendor -o -name .gradle -o -name .mcp \
           -o -name __pycache__ -o -name .venv -o -name venv \) -prune -o \
        -type f -size -512k -print 2>/dev/null)
  fi
  [[ -n "$top" || ${#files[@]} -gt 0 ]] || return 0
  for ((i=0; i<${#SAST_IDS[@]}; i++)); do
    id="${SAST_IDS[i]}"; sev="${SAST_SEVS[i]}"; pat="${SAST_PATS[i]}"; scope="${SAST_SCOPES[i]}"
    n=0
    if [[ -n "$top" ]]; then
      # One git grep per rule over the tracked files; the scope family is a
      # pathspec (the same narrowing the find branch does by extension).
      gspec=(.)
      case "$scope" in
        sh) gspec=('*.sh' '*.bash' '*.zsh' '*.ksh') ;;
        py) gspec=('*.py') ;;
      esac
      while IFS= read -r raw; do
        [[ -n "$raw" ]] || continue
        # git grep answers "path:line:content" — keep path + LINE NUMBER;
        # the content never leaves this function (redaction by construction).
        f="${raw%%:*}"; ln="${raw#*:}"; ln="${ln%%:*}"
        printf '%s|%s|%s:%s\n' "$id" "$sev" "$top/$f" "$ln"
        n=$((n+1))
        # if-form, never `(( … )) && break`: under set -e the AND-list's
        # failing left side is exempt, but the loop's own exit status would
        # carry it out — a killed scan subshell reads as zero findings, the
        # exact silent-zero this task exists to prevent.
        if (( n >= 12 )); then break; fi
      done < <(cd "$top" && git grep -nIE -e "$pat" -- "${gspec[@]}" 2>/dev/null)
    else
      for f in "${files[@]}"; do
        sast_in_scope "$f" "$scope" || continue
        while IFS= read -r raw; do
          [[ -n "$raw" ]] || continue
          # Single-file grep answers "line:content" (no filename) — keep the
          # LINE NUMBER only; the content never leaves this function.
          ln="${raw%%:*}"
          printf '%s|%s|%s:%s\n' "$id" "$sev" "$f" "$ln"
          n=$((n+1))
          if (( n >= 12 )); then break; fi
        done < <(grep -nIE -e "$pat" "$f" 2>/dev/null)
      done
    fi
  done
  return 0
}

return 0