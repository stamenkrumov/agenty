#!/usr/bin/env bash
#
# maintenance.sh — the dependency-maintenance watcher (LOCA-4).
#
# Purpose (design: watchers/maintenance/README.md, operator redirect 2026-12-07,
# sprint/lane directive 2026-12-10 = LOCA-37): keep the DEVELOPED projects'
# technology stacks current — gradle / npm / pip dependency currency, tech-stack
# LTS currency + vulnerability patches — without ever competing with product
# work. It scans only while the box is idle (the rotation watcher's sustained-
# idle signal + a live engine probe + no QUEUED-spawn backoff — LOCA-116: the
# waiting cooldowns no longer read as busy), reports every
# finding as ONE Paca task inside the board's dedicated maintenance sprint
# ("Maintanance" — the LOCA-37 canonical name; boards created under the LOCA-4
# "Maintenance" name keep it), dedupes by fingerprint (repeat finding =
# comment on the open task), flags semver-major jumps as BREAKING (elevated
# importance + a mandatory planning step), mails only critical security
# findings, and mirrors a human-readable report at
# $AGENTY_MAINT_STATE/last-report.md. Currency targets resolve to the
# highest STABLE version within the current major line (LOCA-145 — the
# operator's compatible-stack rule); a coordinate whose newer stables are all
# cross-major files no per-coordinate task but is held as a stack signal.
# LOCA-146 (stack-migration choreography) groups the signals into stack
# FAMILIES (Spring Boot, Hibernate, Jackson, angular, …; conf-overridable via
# MAINT_STACKS) and files ONE migration main task per family — breaking
# importance, Todo lane, planning-step + approval-gate + plan-document lines —
# with the per-coordinate upgrades as LINKED dependents (parent_task_id, a
# WAITING-ON gate line). The family fingerprint lives on the main only: a
# re-scan with the main open comments on it; once it is Done, the family
# re-files fresh. A coordinate matching no rule names its own family — a
# stack migration is never silently dropped.
#
# The NVD vulnerability layer (LOCA-259, 2026-12-30): gradle coordinates are
# also matched against a locally refreshed NVD corpus (watchers/maintenance/
# nvd.sh — keyed, incremental from a watermark, fail-closed). CVE findings
# ride the same add_finding security path as the npm audit findings (Todo
# lane, fingerprint dedupe). No key, no refresh or a failed refresh leaves
# the layer INERT for the pass — never invented coverage — and the report and
# --status name the layer's state either way.
#
# The context-aware maintainer (LOCA-260, 2026-12-30): this watcher is an
# AI-powered maintainer that runs regularly — every pass reads each target's
# CONTENTS to detect its ecosystems (Go modules, Gradle, npm, pip; Rust is
# detected and named as a coverage gap until a scanner is wired), resolves
# scan toolchains dynamically (nvm-installed versions, project-declared
# .nvmrc / engines.node, the service PATH, the well-known install locations),
# and runs a code-level security analysis (SAST — committed secrets,
# injection-prone patterns, insecure config) over EVERY target, redacted by
# construction and report-and-schedule only (the hard limit below applies in
# full: values never leave the file, project code is never edited). A tool
# that cannot resolve is itself a finding (kind "toolgap"): an ecosystem that
# is present but unscannable is a misconfiguration, never a silent "0
# findings". Targets declared "none" (alias "auto") run the same detection —
# a target is inert ONLY when detection verifies it holds no ecosystem
# markers. The detection / resolution / SAST primitives live in the sourced
# library watchers/maintenance/ecosystems.sh (LOCA-259's library pattern).
#
# Lane routing (LOCA-37, operator directive 2026-12-10): CRITICAL maintenance —
# security vulnerability fixes, dependency updates, tech-stack LTS upgrades —
# is created directly in the maintenance sprint's Todo lane; nice-to-haves are
# prepared in Backlog and activated only in an idle window (the gate below).
# Critical tasks carry the production-flow guidance (full local verification
# first, then merge to the production branch — DigitalOcean App Platform
# projects deploy automatically on merge to master); regular tasks carry the
# integration-branch flow (the operator triggers the deploy manually).
#
# HARD LIMITS (the design's cardinal rules — do not relax):
#   * report-and-schedule ONLY: never edits code or build files, never commits,
#     never runs an upgrade, never restarts a service, never spawns or kills
#     sessions, never touches tasks or statuses outside its own maintenance
#     sprint, and never changes the status of a task it did not create
#     (activation targets only fingerprint-marked tasks in the sprint).
#   * the Gradle scan injects the versions-plugin through a WATCHER-OWNED
#     init script (--init-script); no project build file is ever touched.
#   * unknown is never treated as empty: a failed board read skips the
#     corresponding writes (fail-safe) — including the dedupe set, so a
#     failed existing-read skips creation rather than filing duplicates
#     (LOCA-141) — a failed engine probe reads as busy.
#   * one pass at a time: a flock on $AGENTY_MAINT_STATE/.pass.lock
#     serializes the timer pass and any manual run, so two passes can never
#     dedupe against the same stale set and duplicate (LOCA-141).
#
# Modes:  --once (the timer/CI pass) | --dry-run (scan + report, zero board
#         writes, no mail) | --status (read-only rendering) | --project DIR
#         (restrict --once/--dry-run to one target dir).
#
# Config: ~/.config/agenty/maintenance.conf (seeded by install.sh; NEVER
# overwritten). Env overrides follow the same precedence as watch.conf:
# built-in defaults < environment < config file.
#
# State:  ~/.local/state/agenty/maintenance/{maintenance.log,last-report.md,
#         state.json,gradle-init.gradle}. The idle gate reads the ROTATION
#         watcher's state (~/.local/state/agenty/watch/global.json +
#         per-project backoff) — read-only, never written from here.

set -euo pipefail

# ------------------------------------------------------------- defaults
CONF="${AGENTY_MAINT_CONF:-$HOME/.config/agenty/maintenance.conf}"
STATE="${AGENTY_MAINT_STATE:-$HOME/.local/state/agenty/maintenance}"
WATCH_STATE="${AGENTY_WATCH_STATE:-$HOME/.local/state/agenty/watch}"
BOARD_API="${MAINT_BOARD_API:-http://127.0.0.1:8002}"
BOARD_MCP_CFG="${MAINT_BOARD_MCP_CFG:-$HOME/.config/agenty/mcp-keep.json}"
BOARD_MAP="${MAINT_BOARD_MAP:-$HOME/.config/agenty/paca-projects.json}"
VLLM_URL="${AGENTY_VLLM_URL:-http://localhost:8000}"
# LOCA-85: the endpoint registry — the same catalog the Go watcher resolves at
# start (go/cmd/agenty/endpoints.go). The maintenance watcher mirrors that
# resolution in bash (engine_resolve below): env override > registry > the
# built-in default.
ENDPOINTS_CONF="${AGENTY_ENDPOINTS_CONF:-$HOME/.config/agenty/endpoints.json}"
NOTIFY_BIN="${MAINT_NOTIFY_BIN:-$HOME/.config/spark-mail/notify.sh}"
MAINT_IDLE_SAMPLES="${MAINT_IDLE_SAMPLES:-10}"
MAINT_RETRY_MIN="${MAINT_RETRY_MIN:-30}"
MAINT_RETRY_WINDOW_MIN="${MAINT_RETRY_WINDOW_MIN:-480}"
MAINT_SCAN_BUDGET_MIN="${MAINT_SCAN_BUDGET_MIN:-15}"
MAINT_IMPORTANCE="${MAINT_IMPORTANCE:-40}"
MAINT_BREAKING_IMPORTANCE="${MAINT_BREAKING_IMPORTANCE:-70}"
# LOCA-190: context-aware maintenance — (a) refresh each project's context
# digest through the `agenty context` CLI before its scan (TTL-gated,
# failure never fatal), and (b) cross-check currency findings against git: a
# coordinate a recent commit already bumped in the ecosystem's manifests is
# dropped with a logged reason (the LOCA-143 discipline — unknown never
# drops; LTS/security findings never pass through the cross-check).
# MAINT_CONTEXT=off disables both; the window is MAINT_CONTEXT_WINDOW_DAYS
# days. The binary override exists for the tests (the harness points it at a
# stub; a sandboxed HOME has no binary and the refresh skips silently).
MAINT_CONTEXT="${MAINT_CONTEXT:-on}"
MAINT_CONTEXT_WINDOW_DAYS="${MAINT_CONTEXT_WINDOW_DAYS:-14}"
MAINT_AGENTY_BIN="${MAINT_AGENTY_BIN:-$HOME/.local/bin/agenty}"
# LOCA-37 (operator directive 2026-12-10): the board's dedicated maintenance
# sprint is named "Maintanance". A board that already carries the LOCA-4-era
# "Maintenance" sprint KEEPS it (legacy alias — no duplicate sprints, no
# orphaned tasks); "Maintanance" is created only when neither name is
# present. Lookup is a case-insensitive exact-name match.
SPRINT_NAME="Maintanance"
SPRINT_NAME_LEGACY="Maintenance"
# LTS floors for the tech-stack currency check (LOCA-37): a declared runtime
# below the floor files a critical "lts" finding. Conservative defaults —
# only clearly-EOL runtimes are flagged; bump them in maintenance.conf when
# the floor moves (the live conf is seeded once and never overwritten, so
# these built-ins must stay sensible on their own).
MAINT_NODE_LTS_MAJOR="${MAINT_NODE_LTS_MAJOR:-22}"
MAINT_JAVA_LTS_MAJOR="${MAINT_JAVA_LTS_MAJOR:-21}"
# LOCA-145: the registries the compatible-line resolution reads full version
# lists from — Maven Central's maven-metadata.xml per coordinate and the PyPI
# JSON API. Overridable for mirrors/tests (a file:// base with fixture trees
# is how tests/watcher.sh stubs them hermetically); the fetch failure of
# either is the conservative fallback, never a pass failure.
MAINT_MAVEN_BASE="${MAINT_MAVEN_BASE:-https://repo1.maven.org/maven2}"
MAINT_PYPI_BASE="${MAINT_PYPI_BASE:-https://pypi.org/pypi}"
# LOCA-260: the module proxy the Go currency check reads version lists from
# (same override-for-mirrors/tests discipline as the two bases above: a
# file:// base with fixture trees is how tests/watcher.sh stubs it
# hermetically). A fetch failure is the conservative fallback, never a pass
# failure.
MAINT_GO_PROXY_BASE="${MAINT_GO_PROXY_BASE:-https://proxy.golang.org}"
# LOCA-260: the code-level security analysis (SAST) over every target —
# committed secrets, injection-prone patterns, insecure config. Report-and-
# schedule ONLY (the hard limit applies in full: matched values are redacted
# from every output, project code is never edited). MAINT_SAST=off disables
# the analysis; the report still names the ecosystem scans that ran.
MAINT_SAST="${MAINT_SAST:-on}"
# LOCA-146: stack family rules — "prefix|Family Name" entries that group the
# cross-major stack signals into stack families (one migration main per
# family). They are checked FIRST and override the built-in rules (Spring
# Boot / Hibernate / Jackson for gradle, @angular for npm); the same Family
# Name MERGES several groups into one family. Optional — the built-ins work
# without this key (the live conf is seeded once and never overwritten), and
# a coordinate matching no rule names its own family (a stack migration is
# never silently dropped). Names must not contain "|" (the record separator).
MAINT_STACKS=()
MAINT_TARGETS=()

# Config file sourced LAST — it wins over env and built-ins, the same rule
# watch.conf uses (watchers/task-rotation/watch.sh). The live copy is never
# overwritten by install.sh; edit it in place.
if [[ -f "$CONF" ]]; then
  # shellcheck disable=SC1090
  source "$CONF"
fi

# LOCA-259: the NVD vulnerability library — SOURCED, never executed, beside
# this script (install.sh deploys both; a missing library leaves the layer
# inert, every entry point guarded with `command -v`). Sourced AFTER the conf
# block so the live conf's MAINT_NVD_* values win over the library's defaults.
NVD_LIB="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/nvd.sh"
if [[ -f "$NVD_LIB" ]]; then
  # shellcheck disable=SC1090
  source "$NVD_LIB"
fi
# Layer state initialized EVEN when the library is absent — the report and
# --status sections must render, not fail (set -u).
NVD_ACTIVE="${NVD_ACTIVE:-0}"
NVD_SKIP_NOTE="${NVD_SKIP_NOTE:-}"
NVD_CORPUS_CVES="${NVD_CORPUS_CVES:-0}"
NVD_WATERMARK="${NVD_WATERMARK:-}"
NVD_SEEDING="${NVD_SEEDING:-0}"
NVD_SEED_DONE="${NVD_SEED_DONE:-0}"

# LOCA-260: the ecosystems library — SOURCED, never executed, beside this
# script (install.sh deploys both; a missing library leaves detection,
# dynamic toolchain resolution and the SAST analysis inert, every entry point
# guarded with `command -v` — the LOCA-259 library pattern). Sourced AFTER
# the conf block so the live conf's MAINT_GO_PROXY_BASE / MAINT_SAST win
# over the defaults above.
ECO_LIB="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ecosystems.sh"
if [[ -f "$ECO_LIB" ]]; then
  # shellcheck disable=SC1090
  source "$ECO_LIB"
fi

# ------------------------------------------------------------------ modes
MODE="once"
PROJECT_FILTER=""
usage() {
  cat <<'EOF'
maintenance.sh — the agenty dependency-maintenance watcher (LOCA-4).

Modes:
  --once            one scan+schedule pass (what the timer runs)
  --dry-run         scan + report only: ZERO board writes, no mail
  --status           read-only rendering of the plan + idle signal
  --project DIR     restrict the pass to one target dir (repeatable)
  -h, --help         this text

Config: ~/.config/agenty/maintenance.conf (seeded, never overwritten).
Design + hard limits: watchers/maintenance/README.md.
EOF
}
while [[ $# -gt 0 ]]; do
  case "$1" in
    --once)    MODE="once" ;;
    --dry-run) MODE="dry-run" ;;
    --status)  MODE="status" ;;
    --project) PROJECT_FILTER="${2:-}"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "maintenance.sh: unknown option '$1' (see --help)" >&2; exit 2 ;;
  esac
  shift
done

LOGF="$STATE/maintenance.log"
REPORT="$STATE/last-report.md"
INIT="$STATE/gradle-init.gradle"
# LOCA-141: the pass lock — one file serializes every scanning pass (timer
# --once, manual --once/--dry-run) so two passes can never run beside each
# other and dedupe against the same stale existing set.
LOCK="$STATE/.pass.lock"
TODAY="$(date '+%F')"

log() { # stdout always; file only in scanning modes (--status stays read-only)
  printf 'maintenance: %s\n' "$*"
  if [[ "$MODE" != "status" ]]; then
    printf '%s %s\n' "$(date '+%F %T')" "$*" >> "$LOGF" 2>/dev/null || true
  fi
}

# ------------------------------------------------------- paca REST helpers
# Same auth as the rotation watcher's paca_api() (X-API-Key + optional
# X-Agent-ID from mcp-keep.json), extended with POST/PATCH for the bounded
# maintenance-sprint writes the design allows. Verified against the live
# paca stack (LOCA-4 spike): task description/content are BlockNote documents
# — JSON arrays of blocks, never bare strings.
_PACA_KEY=""
_PACA_AGENT=""
board_api() { # $1=method $2=path [$3=json-body] → body on 2xx, rc≠0 otherwise
  local m="$1" p="$2" b="${3:-}"
  if [[ -z "$_PACA_KEY" ]]; then
    _PACA_KEY=$(jq -r '.mcpServers.paca.env.PACA_API_KEY // empty' "$BOARD_MCP_CFG" 2>/dev/null || true)
    _PACA_AGENT=$(jq -r '.mcpServers.paca.env.PACA_AGENT_ID // empty' "$BOARD_MCP_CFG" 2>/dev/null || true)
  fi
  [[ -n "$_PACA_KEY" ]] || return 1
  local args=(-fsS --max-time 15 -X "$m" -H "X-API-Key: $_PACA_KEY")
  [[ -n "$_PACA_AGENT" ]] && args+=(-H "X-Agent-ID: $_PACA_AGENT")
  if [[ -n "$b" ]]; then
    args+=(-H "Content-Type: application/json" --data-binary "$b")
  fi
  curl "${args[@]}" "${BOARD_API}${p}" 2>/dev/null || return 1
}
board_get() { board_api GET "$1"; }

# ------------------------------------------------------------- idle gate
# The operator's "no other product work" condition, CHECKED at run time:
#   1. the rotation watcher's sustained-idle signal (global.json idle_run =
#      K consecutive zero-load engine samples) reached the threshold — but
#      ONLY when the selected engine has a metrics surface at all: a flavor
#      whose profile declares none (openai, anthropic) can never accumulate
#      idle_run (the Go watcher keeps it at 0 — LOCA-74: "never an idle_run
#      claim we cannot evidence"), so demanding the threshold there would
#      kill maintenance permanently on such machines. There the honest skip
#      (rc 3, logged once per run in main) stands in for the engine evidence
#      and the gate rests on condition 2.
#   2. no project state shows a future backoff_until that is NOT a tagged
#      waiting state (LOCA-116, operator decision 2026-12-16): the rotation
#      watcher tags every backoff it writes — "noop" (no-op retry) and
#      "board-empty" (recheck cooldown) are WAITING states, idle not product
#      work, and never close the gate; only a genuinely queued spawn may.
#      An untagged (legacy-shape) or unknown-kind future backoff still
#      closes it, fail-safe — unknown ≠ idle, the gate's cardinal rule;
#   3. a LIVE engine probe shows zero running + waiting requests (guards a
#      stale idle_run: the rotation daemon may be down while the box is busy).
# An UNREACHABLE engine reads as BUSY (fail-safe): the gate exists to protect
# product work, and "unknown" must never mean "idle". A flavor that DECLARES
# no metrics surface is different — the absence is structural, not an outage —
# so it is an honest skip, never a fail-safe BUSY (LOCA-85, the bash side of
# LOCA-83's defect class). Under "instance": "harness" there is NO engine at
# all — the agent's own subscription serves the sessions — so the engine
# evidence abstains the same honest way and the gate rests on condition 2
# (LOCA-115, the bash mirror of the LOCA-108 Go contract; a dead catalog
# endpoint must never fail-safe this gate into permanent starvation).
#
# WHICH engine is probed comes from the registry, not a hardcoded vLLM read:
# engine_resolve mirrors the Go resolver's precedence (resolveEngineProbe) —
# the AGENTY_VLLM_URL env override wins before the registry is even read
# (vLLM-shaped, no id — the parity harnesses' anchor), then the registry's
# instance key (harness short-circuits to "no engine", LOCA-106/LOCA-115),
# then the registry's selected endpoint, then the built-in default. ONE resolve
# per run (the LOCA-83 precedent: a registry edit is picked up at restart,
# never mid-pass).
ENGINE_ID=""; ENGINE_FLAVOR=""; ENGINE_URL=""; ENGINE_METRICS=""
ENGINE_DESC=""; ENGINE_NOTE=""; ENGINE_HARNESS=0

# The flavor→capability table is a BASH MIRROR of go/cmd/agenty/endpoints.go's
# endpointFlavorProfiles (the Go table is the single source of truth; bash
# cannot call the Go resolver, so this watcher keeps its own copy — when a
# flavor is added or a profile field moves THERE, this mirror moves with it).
# Call sites branch on the mirror's FIELDS (the metrics path), never on
# flavor-name strings (the LOCA-67 capability rule).
engine_metrics_path() { # $1=flavor → the profile's metrics path; rc 1 = unknown flavor
  case "$1" in
    vllm) printf '/metrics' ;;
    openai|anthropic) printf '' ;;   # no metrics surface — honest skip (LOCA-74)
    *) return 1 ;;
  esac
}

engine_resolve() {
  local sel entry base flavor name mp inst
  ENGINE_ID=""; ENGINE_FLAVOR=""; ENGINE_URL=""; ENGINE_METRICS=""
  ENGINE_DESC=""; ENGINE_NOTE=""; ENGINE_HARNESS=0
  if [[ -n "${AGENTY_VLLM_URL:-}" ]]; then
    # LOCA-72 precedence: the env override wins before the registry is even
    # read — vLLM-shaped at the override URL, no id.
    ENGINE_URL="${VLLM_URL%/}"
    ENGINE_METRICS="/metrics"
    ENGINE_DESC="env override (AGENTY_VLLM_URL) — $ENGINE_URL"
    return 0
  fi
  if [[ -f "$ENDPOINTS_CONF" ]]; then
    # LOCA-115: the instance key (LOCA-106) sits between the escape hatch and
    # the catalog, exactly as in the Go resolver — under "harness" the agent's
    # own subscription serves the sessions, so there is NO engine to resolve:
    # the catalog is not consulted for engine evidence, no probe runs, and no
    # refusal path applies (the Go outcome carries Instance=harness and never
    # an endpoint). The empty metrics path sends engine_idle down its honest
    # skip (rc 3) instead of probing a catalog endpoint a subscription machine
    # may legitimately leave dead — a fail-safe BUSY there starves maintenance
    # forever (LOCA-108's contract, mirrored). Only the exact string
    # short-circuits; anything else (missing key, "endpoint", garbage) falls
    # through to the resolution below, unchanged — the strict parse lives in
    # the Go resolver, which owns the file's validity.
    inst=$(jq -r '.instance // empty' "$ENDPOINTS_CONF" 2>/dev/null || true)
    if [[ "$inst" == "harness" ]]; then
      ENGINE_HARNESS=1
      ENGINE_DESC="instance harness — the agent's own subscription serves the sessions (no engine, no probe)"
      return 0
    fi
    if ! sel=$(jq -r '.selected // empty' "$ENDPOINTS_CONF" 2>/dev/null); then
      sel=""
      ENGINE_NOTE="endpoint registry unreadable ($ENDPOINTS_CONF) — falling back to $VLLM_URL"
    elif [[ -z "$sel" ]]; then
      ENGINE_NOTE="endpoint resolution refused (no selected endpoint in $ENDPOINTS_CONF) — falling back to $VLLM_URL"
    else
      entry=$(jq -c --arg s "$sel" '.endpoints[$s] // empty' "$ENDPOINTS_CONF" 2>/dev/null || true)
      if [[ -z "$entry" ]]; then
        ENGINE_NOTE="endpoint resolution refused (selected '$sel' is not in the registry's endpoints map) — falling back to $VLLM_URL"
      else
        base=$(jq -r '.base_url // empty' <<<"$entry" 2>/dev/null || true)
        flavor=$(jq -r '.flavor // empty' <<<"$entry" 2>/dev/null || true)
        name=$(jq -r '.name // empty' <<<"$entry" 2>/dev/null || true)
        if [[ -z "$base" || -z "$flavor" ]]; then
          ENGINE_NOTE="endpoint resolution refused (selected '$sel' lacks base_url/flavor) — falling back to $VLLM_URL"
        elif mp=$(engine_metrics_path "$flavor"); then
          ENGINE_ID="$sel"; ENGINE_FLAVOR="$flavor"
          ENGINE_URL="${base%/}"; ENGINE_METRICS="$mp"
          ENGINE_DESC="$sel (${flavor}${name:+ — $name}) — $ENGINE_URL (registry)"
          return 0
        else
          ENGINE_NOTE="endpoint registry error: unknown flavor '$flavor' for endpoint '$sel' — falling back to $VLLM_URL"
        fi
      fi
    fi
  fi
  # Unseeded machine (no registry file — silent, today's world) or a refused
  # registry (warned via ENGINE_NOTE): the built-in default, vLLM-shaped.
  # Absence-vs-refusal is a file check, never a string match (LOCA-73).
  ENGINE_URL="${VLLM_URL%/}"
  ENGINE_METRICS="/metrics"
  ENGINE_DESC="default — $ENGINE_URL (no registry)"
  return 0
}

engine_idle() { # rc 0 = zero load, 1 = busy, 2 = probe failed, 3 = no metrics surface (honest skip)
  local m r w
  if [[ -z "$ENGINE_METRICS" ]]; then return 3; fi
  m=$(curl -fsS --max-time 5 "$ENGINE_URL$ENGINE_METRICS" 2>/dev/null) || return 2
  r=$(grep -E '^vllm:num_requests_running' <<<"$m" | awk '{s+=$NF} END{print s+0}')
  w=$(grep -E '^vllm:num_requests_waiting' <<<"$m" | awk '{s+=$NF} END{print s+0}')
  [[ -z "$r" ]] && r=0; [[ -z "$w" ]] && w=0
  if (( r + w == 0 )); then return 0; else return 1; fi
}

box_idle() { # rc 0 = idle; else rc 1 with a reason on stdout
  local idle_run f bo now rc2
  now=$(date +%s)
  # Condition 1 only when the engine HAS a metrics surface (gate header):
  # idle_run can never accumulate for a metrics-less flavor — the vacuous
  # signal must not close the gate (LOCA-85).
  if [[ -n "$ENGINE_METRICS" ]]; then
    idle_run=$(jq -r '.idle_run // 0' "$WATCH_STATE/global.json" 2>/dev/null || echo 0)
    [[ "$idle_run" =~ ^[0-9]+$ ]] || idle_run=0
    if (( idle_run < MAINT_IDLE_SAMPLES )); then
      echo "idle_run=$idle_run below the $MAINT_IDLE_SAMPLES-sample threshold"
      return 1
    fi
  fi
  for f in "$WATCH_STATE"/*.json; do
    [[ -e "$f" ]] || continue
    [[ "$(basename "$f")" == "global.json" ]] && continue
    bo=$(jq -r '.backoff_until // 0' "$f" 2>/dev/null || echo 0)
    [[ "$bo" =~ ^[0-9]+$ ]] || bo=0
    if (( bo > now )); then
      # LOCA-116 (operator decision 2026-12-16): backoff_until carries WAITING
      # states — the empty-board recheck cooldown and the no-op retry backoff —
      # which are idle, not product work; only a genuinely queued spawn may
      # close the gate. The rotation watcher tags every write with backoff_kind;
      # the waiting kinds pass. An untagged (legacy) or unknown-kind future
      # backoff still closes it, fail-safe — unknown ≠ idle.
      bk=$(jq -r '.backoff_kind // ""' "$f" 2>/dev/null || echo "")
      case "$bk" in
        noop|board-empty) continue ;;
      esac
      if [[ -z "$bk" ]]; then
        echo "project state $(basename "$f") has an untagged future backoff_until (legacy state — origin unknown; fail-safe: treated as spawn pending)"
      else
        echo "project state $(basename "$f") has a future backoff_until of unknown kind '$bk' (origin unknown; fail-safe: treated as spawn pending)"
      fi
      return 1
    fi
  done
  rc2=0; engine_idle || rc2=$?
  case $rc2 in
    0) return 0 ;;
    3) return 0 ;;   # honest skip: no metrics surface — logged once per run in main
    1) echo "live engine probe shows running/waiting requests"; return 1 ;;
    *) echo "engine probe unreachable (fail-safe: treated as busy)"; return 1 ;;
  esac
}

# ------------------------------------------------------------- findings
# One finding = one line, pipe-separated (no field may contain a pipe):
#   base|eco|component|current|target|kind|severity|fixinfo|url|fp|breaking
FINDINGS=()
declare -A SEEN_FP=()
declare -A BASE_DIR=()
# LOCA-145: stack signals — coordinates whose newer stables are ALL
# cross-major. They file no per-coordinate task; each is one internal entry
# (base|eco|coord|cur|latest-stable) that LOCA-146's stack choreography
# groups into stack families.
STACK_SIGNALS=()
declare -A SIGNAL_SEEN=()
# LOCA-146: stack families — one entry per family grouped from the signals:
#   base|eco|name|A|B|coords
# where A = the lowest current major in the family, B = the highest latest
# major (B > A always: a signal's latest is cross-major above its own cur),
# and coords = "coord,cur,latest;;coord,cur,latest;;…" (the per-coordinate
# linked dependents). Family identity is the NAME — the same name merges
# (a MAINT_STACKS entry can fold several group-ids into one family).
FAM_RECORDS=()
# LOCA-190: context-aware scans. CTX_GIT_ROOT = the repo of the target being
# scanned (the git-bump cross-check); GIT_BUMP_SHA = the commit of the last
# drop; CTX_DIGESTS / CTX_DROPS feed the report (base|digest-path|build-time
# and base|eco|coord|sha).
CTX_GIT_ROOT=""
GIT_BUMP_SHA=""
CTX_DIGESTS=()
CTX_DROPS=()
# LOCA-260: report sections — "base|eco" entries pushed DURING the scan in
# scan order. A detected ecosystem (or the SAST pass) may not match any
# declared target line, so the report renders from what was ACTUALLY scanned,
# not from the conf. SEEN_SECTION dedupes; RUST_GAPS names the
# detected-but-uncovered ecosystems for the report's coverage-gaps section.
SECTIONS=()
declare -A SEEN_SECTION=()
RUST_GAPS=()
declare -A SEEN_RUST=()
# LOCA-260: the npm binary the scan actually uses — tool_resolve may pick an
# nvm-installed copy over the PATH one; empty = unresolved (the toolgap path).
NPM_BIN=""

major_of() { # leading integer of a version ("3.0-rc5" → 3, "v1.2.3" → 1; garbage → 0)
  # LOCA-260: the optional "v" prefix — Go module versions are v-prefixed
  # ("v1.2.3"). A v-blind major_of read every Go major as 0, so the LOCA-145
  # same-line gate let a cross-major version through as "the same line".
  if [[ "$1" =~ ^v?([0-9]+) ]]; then printf '%s' "${BASH_REMATCH[1]}"; else printf '0'; fi
}

# LOCA-121 (operator ruling on vodoravno VODO-584, 2026-12-17): STABLE-ONLY
# upgrade targets. Pre-release detection covers the shapes the scanned
# registries actually publish:
#   * hyphen-suffixed forms (Maven/semver/npm): X.Y.Z-rc5, -beta.2, -alpha1,
#     -M1, -SNAPSHOT, -dev, -development, -preview, -canary.1, -next,
#     -nightly, -ea+5, -cr1, -milestone1 ...
#   * PEP 440 glued forms (pip): 1.0rc1, 2.0b2, 1.0a3, 1.0dev12, 2.0alpha1 —
#     a known marker glued straight onto digits.
#   * dot-separated marker segments: 1.0.rc2, 2024.1.dev1, 8.0.0.CR3 — Maven's
#     CR channel was the LOCA-140 miss (2026-12-18): the marker lists lacked
#     "cr", so the vodoravno hibernate-jcache target 8.0.0.CR3 passed as
#     stable and reached worker sessions hourly.
# Stable platform/classifier suffixes never match and pass through: -jre,
# -android, -redhat-1, .Final, .post1 (a post-release is a stable release).
is_prerelease() { # $1=version; rc 0 when it is a pre-release, 1 when stable
  local v="${1,,}" suf
  # PEP 440 glued marker: a digit, a known marker word, digits, end of string
  # (1.0rc1, 2.0b2, 1.0dev12, 2.0alpha1; LOCA-140 adds cr for 8.0.0cr3).
  if [[ "$v" =~ [0-9](rc|cr|alpha|beta|dev|preview|pre|a|b|c)[0-9]*$ ]]; then
    return 0
  fi
  # PEP 440 dot-separated marker: 2024.1.dev1, 1.0.rc2, 1.0.beta1, 8.0.0.CR3
  # (LOCA-140) — and marker segments between dots (1.0.preview.1); no stable
  # version carries these words as segments.
  if [[ "$v" =~ \.(rc|cr|alpha|beta|dev|preview|pre|canary|next|nightly|milestone|snapshot)([0-9]*(\.[0-9]+)*)?$ ]]; then
    return 0
  fi
  # No hyphen → no suffix form that could mark a pre-release.
  suf="${v#*-}"
  [[ "$suf" != "$v" ]] || return 1
  # Hyphen-suffixed form: the text from the FIRST '-' on must start with a
  # known pre-release marker (optionally followed by digits and a ._-+ tail).
  # The first hyphen, not the last: "1.0.0-rc-1" carries its marker before any
  # internal dash. Stable platform/classifier chains never match ("-redhat-1",
  # "-linux-x86_64", "-jre").
  if [[ "$suf" =~ ^(rc|cr|alpha|beta|development|milestone|snapshot|dev|preview|pre|canary|next|nightly|ea|eap|m|a|b|c)[0-9]*([._+-].*)?$ ]]; then
    return 0
  fi
  # Bare numeric suffix (1.2.3-0, 1.0.0-20240101): semver treats everything
  # after the '-' as pre-release. Classifier chains keep their letters
  # ("-redhat-1" → suffix "redhat-1"), so this never hits a stable build.
  if [[ "$suf" =~ ^[0-9]+([._-][0-9]+)*$ ]]; then
    return 0
  fi
  return 1
}

# LOCA-143 (2026-12-18): numeric version comparison for the phantom-finding
# cross-check. Dot-separated leading-integer segments — "1.10.0" beats
# "1.9.0", which a string compare gets wrong. Non-numeric segments read as 0
# ("6.6.0.Final" → 6.6.0.0); a pre-release suffix never reads a version BELOW
# its own core ("1.19.0-rc1" >= "1.18.1" — a resolution already past the
# latest stable, even on an rc channel, has nothing to update to). Leading
# zeros are decimalised before the arithmetic (bash would read "08" as an
# invalid octal literal).
ver_ge() { # $1 >= $2 ? rc 0 when true (equal cores count as "meets")
  local IFS='.'
  local -a ra rb
  read -ra ra <<<"$1"
  read -ra rb <<<"$2"
  local i na nb n=${#ra[@]}
  (( ${#rb[@]} > n )) && n=${#rb[@]}
  for ((i = 0; i < n; i++)); do
    na="${ra[i]:-0}"; nb="${rb[i]:-0}"
    # LOCA-260: strip Go's "v" prefix first — segment 0 of "v2.0.0" would
    # otherwise strip to 0 and a v2.0.0 would compare older than a v1.9.0.
    na="${na#v}"; nb="${nb#v}"
    na="${na%%[!0-9]*}"; nb="${nb%%[!0-9]*}"
    na=$((10#${na:-0})); nb=$((10#${nb:-0}))
    (( na > nb )) && return 0
    (( na < nb )) && return 1
  done
  return 0
}

# ------------------------------------------------- compatible-line resolution
# LOCA-145 (LOCA-138 story, component 3; operator rule: "automatically
# upgrade … which can be verified" up to "the last stable version compatible
# with the current main stack", plan docs/PLAN-maint-autonomy-boundary.md):
# a currency finding's target is the HIGHEST STABLE VERSION WITHIN THE
# CURRENT MAJOR LINE — not the registry's newest stable. The full version
# list comes from the ecosystem's own registry surface: Maven Central's
# maven-metadata.xml per coordinate, `npm view <pkg> versions --json`, the
# PyPI JSON API. A coordinate whose newer stables are ALL cross-major files
# no per-coordinate task — it becomes a STACK_SIGNAL (LOCA-146 groups those
# into one stack-migration main task with linked dependents).
#
# CONSERVATIVE FALLBACK (rule 5, read with the acceptance criteria that keep
# M04/M19 green): when the version list is unavailable (fetch failure, no
# usable versions) or the current version is unusable (no derivable major
# line), the coordinate keeps the registry target exactly as reported — the
# pre-LOCA-145 shape. "Unknown never drops" is the established discipline
# (LOCA-143's phantom cross-check falls back the same way); a transient
# registry outage must not silently empty an hour's findings. What the
# fallback path NEVER does: emit a stack signal (the list said nothing).

fetch_versions_npm() { # $1=package → newline-separated versions; rc≠0 = unavailable
  local out
  # LOCA-260: the resolved npm binary (tool_resolve may have picked an
  # nvm-installed copy over the PATH one); the fallback keeps the old shape
  # when the library is absent.
  out=$("${NPM_BIN:-npm}" view "$1" versions --json 2>/dev/null) || return 1
  [[ -n "$out" ]] || return 1
  # A single-version package can answer a bare string, not an array — jq's
  # ?-suppressed iteration then yields nothing and the caller falls back.
  jq -r '.[]?' <<<"$out" 2>/dev/null || return 1
}

fetch_versions_maven() { # $1=group:name → newline-separated versions; rc≠0 = unavailable
  local coord="$1" g n body
  [[ "$coord" == *:* ]] || return 1
  g="${coord%%:*}"; n="${coord#*:}"
  # A usable coordinate: non-empty group, single artifact name, no path tricks.
  [[ -n "$g" && -n "$n" && "$n" != *:* && "$g" != */* && "$g" != *..* ]] || return 1
  body=$(curl -fsS --max-time 10 "$MAINT_MAVEN_BASE/${g//./\/}/$n/maven-metadata.xml" 2>/dev/null) || return 1
  # <version> tags only — <versioning>/<latest> never match the literal tag.
  grep -oE '<version>[^<]+' <<<"$body" | sed 's#^<version>##'
}

fetch_versions_pypi() { # $1=package → newline-separated versions; rc≠0 = unavailable
  local name="$1" body
  # PyPI project names are alphanumeric + . _ - — anything else is not a
  # coordinate this scanner should ever paste into a URL.
  [[ "$name" =~ ^[A-Za-z0-9._-]+$ ]] || return 1
  body=$(curl -fsS --max-time 10 "$MAINT_PYPI_BASE/$name/json" 2>/dev/null) || return 1
  jq -r '.releases | keys[]' <<<"$body" 2>/dev/null || return 1
}

# pick_line_target — the decision core, pure: $1=current version, stdin = one
# published version per line. Echoes exactly one verdict:
#   "file <v>"     a stable newer than cur exists within cur's major line;
#                  <v> is the HIGHEST such stable (pre-releases never win —
#                  LOCA-121's stable-only rule applies to the selection too)
#   "signal <v>"   nothing newer within the line; <v> is the highest stable
#                  observed overall (cross-major) — a stack signal
#   "uptodate"     nothing newer than cur anywhere — the coordinate is current
#   "fallback"     no stable version in the list — nothing to decide with
pick_line_target() {
  local cur="$1" v cmaj best="" bestx=""
  local -a stable=()
  cmaj=$(major_of "$cur")
  while IFS= read -r v; do
    v="${v//[$' \t\r']/}"
    [[ -n "$v" ]] || continue
    is_prerelease "$v" && continue          # stable-only selection (LOCA-121)
    stable+=("$v")
  done
  (( ${#stable[@]} > 0 )) || { printf 'fallback\n'; return 0; }
  for v in "${stable[@]}"; do
    # Strictly newer than cur, segment-wise (ver_ge is ">="; equal cores are
    # not updates — "1.1.0" vs "1.1" are the same version numerically).
    ver_ge "$v" "$cur" || continue
    ver_ge "$cur" "$v" && continue
    if (( $(major_of "$v") == cmaj )); then
      if [[ -z "$best" ]] || ver_ge "$v" "$best"; then best="$v"; fi
    else
      # A stable strictly newer than cur with a different major can only be
      # ABOVE it (segment 0 is the major) — that is the cross-major case.
      if [[ -z "$bestx" ]] || ver_ge "$v" "$bestx"; then bestx="$v"; fi
    fi
  done
  if [[ -n "$best" ]]; then printf 'file %s\n' "$best"
  elif [[ -n "$bestx" ]]; then printf 'signal %s\n' "$bestx"
  else printf 'uptodate\n'; fi
}

resolve_currency_target() { # $1=eco $2=coord $3=cur $4=reg_tgt → verdict on stdout
  local eco="$1" comp="$2" cur="$3" vers=""
  # No usable current → no derivable major line → the registry target stands.
  # The optional "v" prefix is Go's version shape (LOCA-260).
  [[ "$cur" =~ ^v?[0-9] ]] || { printf 'fallback:cur-unparseable\n'; return 0; }
  case "$eco" in
    npm)     vers=$(fetch_versions_npm "$comp" 2>/dev/null) || vers="" ;;
    gradle)  vers=$(fetch_versions_maven "$comp" 2>/dev/null) || vers="" ;;
    pip)     vers=$(fetch_versions_pypi "$comp" 2>/dev/null) || vers="" ;;
    # LOCA-260: the Go module proxy — guarded like the NVD layer (a missing
    # library leaves the resolution inert; the conservative fallback stands).
    go)      if command -v fetch_versions_go >/dev/null 2>&1; then
               vers=$(fetch_versions_go "$comp" 2>/dev/null) || vers=""
             fi ;;
    *)       printf 'fallback:unknown-eco\n'; return 0 ;;
  esac
  # Whitespace-only output (empty list, junk) counts as unavailable.
  [[ -n "${vers//[$' \t\n']/}" ]] || { printf 'fallback:list-unavailable\n'; return 0; }
  pick_line_target "$cur" <<<"$vers"
}

# ------------------------------------------------- git-bump cross-check (LOCA-190)
# manifest_match $1=eco $2=path → rc 0 when the path is a manifest of that
# ecosystem. Case patterns: a leading `*/` segment matches at any depth
# (bash case `*` crosses slashes), the bare form matches the repo root.
manifest_match() {
  case "$2" in
    */build.gradle|build.gradle|*/build.gradle.kts|build.gradle.kts|*/settings.gradle|settings.gradle|*/settings.gradle.kts|settings.gradle.kts)
      [[ "$1" == "gradle" ]] && return 0 ;;
    */package.json|package.json|*/package-lock.json|package-lock.json|*/npm-shrinkwrap.json|npm-shrinkwrap.json|*/yarn.lock|yarn.lock|*/pnpm-lock.yaml|pnpm-lock.yaml)
      [[ "$1" == "npm" ]] && return 0 ;;
    */requirements*.txt|requirements*.txt|*/pyproject.toml|pyproject.toml|*/setup.py|setup.py|*/setup.cfg|setup.cfg)
      [[ "$1" == "pip" ]] && return 0 ;;
    # LOCA-260: the Go module manifests — the git-bump cross-check reads them
    # like every other ecosystem's (a recent commit that bumped a require is
    # positive evidence; unknown never drops).
    */go.mod|go.mod|*/go.work|go.work)
      [[ "$1" == "go" ]] && return 0 ;;
  esac
  return 1
}

# git_bumped_recently $1=eco $2=coord → rc 0 ONLY on positive evidence: a
# commit inside the window changed the coordinate in that ecosystem's
# manifests (the coordinate appears in a changed hunk of the manifest file —
# not merely "the commit mentioned it somewhere"). GIT_BUMP_SHA receives the
# sha. rc 1 = no evidence or unknown (no repo, empty window, git failure,
# coordinate absent) — the LOCA-143 "unknown never drops" discipline: the
# caller keeps the finding on anything but a positive hit.
git_bumped_recently() {
  local eco="$1" comp="$2" re sha file shas=""
  [[ "$MAINT_CONTEXT" != "off" ]] || return 1
  # a zero (or non-numeric) window disables the cross-check: git would
  # resolve "0 days ago" to the current instant and still match commits
  # from the current second — degenerate config must never drop (LOCA-143).
  [[ "$MAINT_CONTEXT_WINDOW_DAYS" =~ ^[1-9][0-9]*$ ]] || return 1
  [[ -n "$CTX_GIT_ROOT" ]] || return 1
  git -C "$CTX_GIT_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1 || return 1
  # the coordinate as a literal regex, escaped in pure bash char by char:
  # maven "group:artifact", npm "@scope/name", pip names with dots — every
  # metacharacter must match itself. (GNU sed's bracket-expression parser
  # reads `[.` inside a bracket as a collating symbol, so `[][.*…]` never
  # closes — POSIX bracket semantics are not worth fighting for a fixed
  # character set. Backslash-escaping is identical in BRE and ERE for
  # everything that occurs in real coordinates — the dot is the only one —
  # so the dialect `git log -G` picks cannot change the match; and a broken
  # regex would fail the grep and KEEP, the safe direction anyway.)
  local ch rest="$comp"
  while [[ -n "$rest" ]]; do
    ch="${rest:0:1}"; rest="${rest:1}"
    case "$ch" in
      '['|']'|'.'|'*'|'+'|'?'|'^'|'$'|'('|')'|'{'|'}'|'|'|'\') re+="\\$ch" ;;
      *) re+="$ch" ;;
    esac
  done
  [[ -n "$re" ]] || return 1
  # candidate commits: the window's commits whose diff mentions the coord,
  # newest first, capped (a pass never grinds through the whole history).
  shas=$(git -C "$CTX_GIT_ROOT" log --since="$MAINT_CONTEXT_WINDOW_DAYS days ago" \
            --format=%H -G"$re" 2>/dev/null | head -5) || shas=""
  [[ -n "$shas" ]] || return 1
  while read -r sha; do
    [[ -n "$sha" ]] || continue
    while read -r file; do
      [[ -n "$file" ]] || continue
      manifest_match "$eco" "$file" || continue
      if git -C "$CTX_GIT_ROOT" show --format= --unified=0 "$sha" -- "$file" 2>/dev/null \
           | grep -qE "$re"; then
        GIT_BUMP_SHA="$sha"
        return 0
      fi
    done < <(git -C "$CTX_GIT_ROOT" show --format= --name-only "$sha" 2>/dev/null)
  done <<<"$shas"
  return 1
}

add_finding() { # base eco component current target kind severity fixinfo url
  local base="$1" eco="$2" comp="$3" cur="$4" tgt="$5" kind="$6" sev="$7" fix="$8" url="$9"
  local fp breaking verdict skey latest
  # LOCA-145: compatible-line target resolution — currency findings only
  # (LTS/security targets are not registry versions and stay untouched).
  if [[ "$kind" == "currency" ]]; then
    verdict=$(resolve_currency_target "$eco" "$comp" "$cur" "$tgt") || verdict="fallback"
    case "$verdict" in
      file\ *)
        # The highest stable within the line replaces the registry's newest
        # stable; the stable-only filter below still runs over the result
        # (belt and braces — the selection never yields a pre-release).
        tgt="${verdict#file }"
        log "  compatible-line target: $eco/$comp $cur → $tgt (within-line highest stable, LOCA-145)"
        ;;
      signal\ *)
        latest="${verdict#signal }"
        skey="$base|$eco|$comp"
        if [[ -z "${SIGNAL_SEEN[$skey]:-}" ]]; then
          SIGNAL_SEEN[$skey]=1
          STACK_SIGNALS+=("$base|$eco|$comp|$cur|$latest")
          log "  stack signal: $eco/$comp $cur — newer stables all cross-major (latest $latest); no per-coordinate task (LOCA-145; LOCA-146 groups these into stack families)"
        fi
        return 0
        ;;
      uptodate)
        log "  up to date: $eco/$comp $cur — no newer stable anywhere (LOCA-145)"
        return 0
        ;;
      *)
        # Fallback (list unavailable / cur unusable / unknown eco): the
        # registry target stands exactly as reported — the LOCA-143
        # "unknown never drops" discipline. Logged for the audit trail.
        log "  version list unavailable for $eco/$comp — keeping registry target $tgt as reported (conservative fallback, LOCA-145)"
        ;;
    esac
  fi
  # LOCA-121 (operator ruling on VODO-584, 2026-12-17): STABLE-ONLY targets.
  # A currency finding whose target is a pre-release (rc/beta/alpha/M/
  # SNAPSHOT/dev/…) is NEVER filed — Maven Central reports jackson-annotations
  # 3.0-rc5 as both <latest> and <release>, so a raw "latest" check proposed
  # an rc as the upgrade target. If no stable version newer than the installed
  # one exists, the honest result is NO finding (the MAINT-FP dedupe handles
  # repeats when a stable later appears). LTS/security findings are untouched
  # (their targets are not registry versions). The drop is logged so an
  # operator can see why a coordinate produced nothing.
  if [[ "$kind" == "currency" ]] && is_prerelease "$tgt"; then
    log "  dropped pre-release target: $eco/$comp $cur → $tgt (stable-only, LOCA-121)"
    return 0
  fi
  # LOCA-190: git-bump cross-check — currency findings ONLY (LTS/security
  # skip it, the LOCA-143/145 scope rule). When a commit inside the window
  # already bumped this coordinate in the ecosystem's manifests, the finding
  # is dropped with a logged reason: the evidence of the bump lives in git,
  # not in any board field the watcher reads — the LOCA-143 phantom-churn
  # lesson (six filings on one coordinate in 48h, each closed as "already
  # satisfied", zero real work). Unknown never drops: no git repo, no commits
  # in the window, no manifest match — the finding is kept exactly as
  # reported. The dedupe semantics stay untouched (LOCA-146's re-files-
  # fresh-on-Done ruling is not overridden — a drop never reaches the
  # fingerprint, so a later pass re-evaluates from scratch).
  if [[ "$kind" == "currency" ]] && git_bumped_recently "$eco" "$comp"; then
    log "  context drop: $eco/$comp — bumped in ${GIT_BUMP_SHA:0:8}, ${MAINT_CONTEXT_WINDOW_DAYS}d window (LOCA-190)"
    CTX_DROPS+=("$base|$eco|$comp|${GIT_BUMP_SHA:0:8}")
    return 0
  fi
  # semver-major jump (target's leading integer above current's) = breaking.
  # Unparseable versions never flag breaking (conservative: a missed flag is
  # caught by review; a false flag burdens every minor bump with planning).
  breaking=0
  if (( $(major_of "$tgt") > $(major_of "$cur") )); then breaking=1; fi
  # Fingerprint = project + ecosystem + component (+ severity for security
  # findings): the dedupe key the design mandates. Embedded in the task
  # description as "MAINT-FP: <fp>" — the marker future passes match on.
  if [[ "$kind" == "security" ]]; then fp="maint:$base:$eco:$comp:$sev"; else fp="maint:$base:$eco:$comp"; fi
  [[ -n "${SEEN_FP[$fp]:-}" ]] && return 0   # same finding twice in one pass
  SEEN_FP[$fp]=1
  FINDINGS+=("$base|$eco|$comp|$cur|$tgt|$kind|$sev|$fix|$url|$fp|$breaking")
}

# ------------------------------------------------------- stack families
# LOCA-146 (LOCA-138 story, component 4 — the plan is
# docs/PLAN-maint-autonomy-boundary.md): the choreography of the LOCA-145
# stack signals. EVERY signal joins a stack family — the framework/stack the
# coordinate belongs to — and each family files ONE migration main task with
# the per-coordinate upgrades as linked dependents (board_phase). Family
# identity is the NAME: the same name merges (so a MAINT_STACKS entry can
# fold several group-ids into one family, and two ecosystems' rules can never
# collide — the record key carries the ecosystem).

stack_rules() { # $1=eco → "prefix|Family Name" lines; conf entries FIRST
  # Precedence: MAINT_STACKS (the operator's live conf) is checked before the
  # built-ins, so a conf entry overrides a built-in family for its prefix —
  # the same "conf wins" rule every other key follows.
  printf '%s\n' ${MAINT_STACKS[@]+"${MAINT_STACKS[@]}"}
  case "$1" in
    # The plan's component table names the framework-level stack: "Spring
    # Boot, the Gradle plugin, Hibernate ORM, the JDK/Node LTS line". The
    # Gradle plugin's coordinates carry the org.springframework.boot group,
    # so one prefix covers both.
    gradle) printf '%s\n' \
      "org.springframework.boot|Spring Boot" \
      "org.hibernate.orm|Hibernate" \
      "com.fasterxml.jackson|Jackson" ;;
    npm)    printf '%s\n' "@angular|angular" ;;
    # pip: no built-in rules — conf entries only (package names vary too much
    # to guess a family from).
  esac
}

stack_family_name() { # $1=eco $2=coord → the family name on stdout
  # Matching per ecosystem: gradle rules match the coordinate's GROUP at dot
  # boundaries ("org.springframework.boot" covers the group but never
  # "org.springframework.foosball"); npm rules match the SCOPE of a scoped
  # coord ("@angular" matches "@angular/core"); pip rules prefix-match the
  # package name. A coord matching no rule names its own family — the
  # never-dropped rule (a stack migration is never silently dropped).
  local eco="$1" comp="$2" pfx hit key
  case "$eco" in
    gradle) key="${comp%%:*}" ;;                          # group-id
    npm)    key="$comp"
            [[ "$key" == */* ]] && key="${comp%%/*}" ;;   # the scope of a scoped coord
    *)      key="$comp" ;;
  esac
  while IFS='|' read -r pfx hit; do
    [[ -n "$pfx" && -n "$hit" ]] || continue
    case "$eco" in
      gradle) [[ "$key" == "$pfx" || "$key" == "$pfx".* ]] && { printf '%s' "$hit"; return 0; } ;;
      npm)    [[ "$key" == "$pfx" ]] && { printf '%s' "$hit"; return 0; } ;;
      pip)    [[ "$comp" == "$pfx"* ]] && { printf '%s' "$hit"; return 0; } ;;
      *) : ;;
    esac
  done < <(stack_rules "$eco")
  # Fallback — the coordinate (or its scope, "@" stripped) names itself.
  case "$eco" in
    gradle) printf '%s' "$key" ;;
    npm)    if [[ "$comp" == */* ]]; then printf '%s' "${key#@}"; else printf '%s' "$comp"; fi ;;
    *)      printf '%s' "$comp" ;;
  esac
}

group_stack_families() { # STACK_SIGNALS → FAM_RECORDS, deterministic order
  # One record per family key (base|eco|name), sorted by the key; within a
  # family the A/B majors are the min-current / max-latest across its
  # coordinates (B > A always: a signal's latest is cross-major above its
  # own cur, and every cur is at or above its family's lowest).
  local s sb seco scomp scur slatest fam key a b k
  declare -A famA=() famB=() famCoords=()
  for s in ${STACK_SIGNALS[@]+"${STACK_SIGNALS[@]}"}; do
    IFS='|' read -r sb seco scomp scur slatest <<<"$s"
    fam=$(stack_family_name "$seco" "$scomp")
    key="$sb|$seco|$fam"
    a=$(major_of "$scur"); b=$(major_of "$slatest")
    if [[ -z "${famA[$key]:-}" ]]; then
      famA[$key]=$a; famB[$key]=$b; famCoords[$key]="$scomp,$scur,$slatest"
    else
      (( a < famA[$key] )) && famA[$key]=$a
      (( b > famB[$key] )) && famB[$key]=$b
      famCoords[$key]+=";;$scomp,$scur,$slatest"
    fi
  done
  FAM_RECORDS=()
  while IFS= read -r k; do
    [[ -n "$k" ]] || continue
    FAM_RECORDS+=("$k|${famA[$k]}|${famB[$k]}|${famCoords[$k]}")
  done < <(printf '%s\n' "${!famA[@]}" | sort)
}

# format_family_coords — the family's coords field ("coord,cur,latest;;…") as
# a display list "coord cur → latest; coord cur → latest". Echoes on stdout.
format_family_coords() {
  local raw="$1" part cc ccu ccl out=""
  while IFS= read -r part; do
    [[ -n "$part" ]] || continue
    IFS=',' read -r cc ccu ccl <<<"$part"
    out+="${out:+; }$cc $ccu → $ccl"
  done <<<"${raw//;;/$'\n'}"
  printf '%s' "$out"
}

# ---------------------------------------------------------- ecosystem scans
# Every scanner is read-only: it runs the ecosystem's OWN reporting command
# (npm outdated/audit, gradlew dependencyUpdates via an injected init script,
# pip list --outdated) and parses the output. A missing tool or an unreadable
# report is logged and skipped — it never aborts the pass, and a failed
# vulnerability check never masks the currency findings (partial results are
# always reported, per the design).

# ------------------------------------------------- tech-stack LTS currency
# LOCA-37 (operator directive 2026-12-10): a declared runtime below the LTS
# floor is a critical maintenance finding (kind "lts" → Todo lane). Pure file
# reads — no toolchain needed, so the check runs even when npm/gradlew are
# unavailable. Conservative on garbage (unparseable → no finding; a missed
# flag is caught at review, a false one burdens a worker): .nvmrc wins over
# package.json engines; "lts/<name>" aliases file nothing; only the ROOT
# build.gradle(.kts) is read (per-module declarations are the project's
# business, not the watcher's).

scan_node_lts() { # $1=scan-root $2=base
  local root="$1" base="$2" decl="" v
  if [[ -f "$root/.nvmrc" ]]; then
    decl=$(head -1 "$root/.nvmrc" | tr -d ' \t\r\n')
  elif [[ -f "$root/package.json" ]] && jq -e . >/dev/null 2>&1 <"$root/package.json"; then
    decl=$(jq -r '.engines.node // empty' "$root/package.json" 2>/dev/null | head -1 | tr -d ' \t\r\n')
  fi
  [[ -n "$decl" ]] || return 0
  # || true: a digit-free declaration ("lts/*") exits grep 1 — under
  # pipefail+set -e that would exit the whole pass; the rc-0 return below is
  # the honest outcome ("no major declared → no floor check").
  v=$(grep -oE '[0-9]+' <<<"$decl" | head -1) || true
  [[ -n "$v" ]] || return 0
  if (( $(major_of "$v") < MAINT_NODE_LTS_MAJOR )); then
    add_finding "$base" npm node "$v" "$MAINT_NODE_LTS_MAJOR" lts "" \
      "declared node $decl is below the LTS floor" ""
  fi
}

scan_java_lts() { # $1=scan-root $2=base
  local root="$1" base="$2" f line ver
  for f in "$root/build.gradle" "$root/build.gradle.kts"; do
    [[ -f "$f" ]] || continue
    # || true: a build.gradle with no toolchain keyword (or one whose match
    # carries no digit) exits grep 1 — under pipefail+set -e that exited the
    # whole pass (2026-12-30, LOCA-260 m39: a keyword-free fixture killed the
    # scan between "scanning gradproj" and the toolgap filing).
    line=$(grep -hE "sourceCompatibility|targetCompatibility|JavaVersion\.VERSION_|languageVersion" "$f" 2>/dev/null | head -1) || true
    [[ -n "$line" ]] || continue
    ver=$(grep -oE '[0-9]+(\.[0-9]+)?' <<<"$line" | head -1) || true
    [[ -n "$ver" ]] || continue
    if (( $(major_of "$ver") < MAINT_JAVA_LTS_MAJOR )); then
      add_finding "$base" gradle java "$ver" "$MAINT_JAVA_LTS_MAJOR" lts "" \
        "declared toolchain ($ver) is below the LTS floor" ""
    fi
    return 0
  done
  return 0
}

scan_npm() { # $1=scan-root $2=base
  local root="$1" base="$2" out name cur tgt sev rng fix npmcmd note=""
  # The LTS floor check is pure file reads — it runs even when npm is off
  # PATH (only the currency/audit checks below need the tool).
  scan_node_lts "$root" "$base"
  # LOCA-260: dynamic toolchain resolution — the project's declared version
  # (.nvmrc / engines.node) against the nvm tree wins, then PATH, then the
  # highest nvm-installed copy, then the well-known locations.
  npmcmd=""
  if command -v tool_resolve >/dev/null 2>&1; then
    npmcmd=$(tool_resolve npm "$root") || npmcmd=""
    note="$TOOL_RESOLVE_NOTE"
  elif command -v npm >/dev/null 2>&1; then
    npmcmd=$(command -v npm)
  fi
  if [[ -z "$npmcmd" ]]; then
    # LOCA-260: present-but-unscannable is a MISCONFIGURATION, never a silent
    # "0 findings" — the gap itself is the finding (Todo lane, re-filed until
    # it resolves; the LOCA-145 "scan unavailable" log never stays a log).
    log "  $base (npm): npm not resolvable — toolgap finding filed (scan unavailable is never clean)"
    add_finding "$base" npm npm "" "" toolgap "" \
      "npm not resolvable at pass time — the JS/TS ecosystem is present (package.json) but unscannable. Remediation: install Node (nvm install <the declared version>) or put npm on the service PATH; the watcher resolves nvm-installed and project-declared (.nvmrc / engines.node) versions dynamically (LOCA-260). Until it resolves, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    return 0
  fi
  NPM_BIN="$npmcmd"
  log "  $base: npm resolved → $npmcmd${note:+ ($note)}"
  out=$(cd "$root" && "$NPM_BIN" outdated --json 2>/dev/null || true)
  if [[ -n "$out" ]] && jq -e . >/dev/null 2>&1 <<<"$out"; then
    while IFS=$'\t' read -r name cur tgt; do
      [[ -n "$name" ]] && add_finding "$base" npm "$name" "$cur" "$tgt" currency "" "" ""
    done < <(jq -r 'to_entries[]? | [.key, (.value.current // "?"), (.value.latest // .value.wanted // "?")] | @tsv' <<<"$out" 2>/dev/null || true)
  else
    log "  $base (npm): outdated report unreadable — currency check skipped"
  fi
  out=$(cd "$root" && "$NPM_BIN" audit --json 2>/dev/null || true)
  if [[ -n "$out" ]] && jq -e . >/dev/null 2>&1 <<<"$out"; then
    while IFS=$'\t' read -r name sev rng fix; do
      [[ -n "$name" ]] && add_finding "$base" npm "$name" "" "" security "$sev" "range $rng; fix: $fix" ""
    done < <(jq -r '.vulnerabilities // {} | to_entries[]? | [.key, (.value.severity // "unknown"), (.value.range // "?"), (.value.fixAvailable | if type == "object" then (.version // "automated") elif . == true then "automated" else "none" end)] | @tsv' <<<"$out" 2>/dev/null || true)
  else
    log "  $base (npm): audit returned no data — vulnerability check skipped"
  fi
}

# LOCA-259: NVD corpus check for ONE gradle coordinate. The matching is pure
# and offline (nvd.sh's nvd_match_coordinate — exact + vendor-gated family
# product match, CPE version ranges judged with ver_ge); the FILING lives
# here: hits are grouped by severity and ride the existing add_finding
# security path (the maint:$base:$eco:$comp:$sev fingerprint — dedupe,
# comment-on-open-task and Todo-lane routing are the security findings'
# established behavior). The fixinfo names every covering CVE with its score
# and summary; the url points at the first one's NVD page. SCRE-888: the
# matcher's `~`-diagnostic lines (family collisions suppressed by the vendor
# gate — e.g. Fedora/Drupal Commons vs Apache Commons) are logged for manual
# judgement, never filed.
nvd_check_coord() { # $1=base $2=eco $3=coordinate $4=version
  local base="$1" eco="$2" comp="$3" version="$4"
  local product="${comp##*:}" group="${comp%%:*}" hits sev id nsev=0
  local -A SEVFIX=() SEVCUR=()
  local -a SUPP=()
  # No artifact part (or an empty coordinate) → nothing to match.
  [[ "$product" == "$comp" || -z "$product" ]] && return 0
  # SCRE-888: the group rides along as the family rule's vendor hint.
  hits=$(nvd_match_coordinate "$product" "$version" "$group") || return 0
  [[ -n "$hits" ]] || return 0
  while IFS='|' read -r id sev score hits_summary; do
    [[ -n "$id" ]] || continue
    # Suppressed family collision — a manual-judgement log line, never a hit.
    if [[ "$id" == "~"* ]]; then SUPP+=("$id"); continue; fi
    sev="${sev:-unknown}"
    SEVFIX[$sev]+="${SEVFIX[$sev]:+; }$id (${score:-?}): $hits_summary"
    # The worst score per severity rides the finding's display.
    if [[ -n "$score" ]]; then
      if [[ -z "${SEVCUR[$sev]:-}" ]] || ver_ge "$score" "${SEVCUR[$sev]}"; then
        SEVCUR[$sev]="$score"
      fi
    fi
    nsev=$((nsev + 1))
  done <<<"$hits"
  if (( ${#SUPP[@]} )); then
    log "  NVD: $comp — family collision(s) suppressed (vendor mismatch, manual judgement): ${SUPP[*]}"
  fi
  (( nsev == 0 )) && return 0
  for sev in "${!SEVFIX[@]}"; do
    id=$(printf '%s' "${SEVFIX[$sev]}" | grep -oE 'CVE-[0-9]{4}-[0-9]+' | head -1 || true)
    [[ -n "$id" ]] || id="?"
    add_finding "$base" "$eco" "$comp" "$version" "" security "$sev" \
      "${SEVFIX[$sev]}" "$NVD_WEB_BASE/$id"
  done
  return 0
}

scan_gradle() { # $1=scan-root $2=base
  local root="$1" base="$2" rep comp cur tgt url rc3=0 resrep coord vs v maxv nres=0
  local -A RESOLVED
  # LOCA-259: coordinates to run against the NVD corpus once the scan pass is
  # done — "coordinate|version" records. Dump-covered coordinates are queued
  # at their TRUE resolution (the resolved-version dump loop below); the
  # report loop adds the report-only set (coordinates the dump does not
  # cover, at their reported current — unknown never drops).
  local -a NVDCANDS=()
  # The toolchain LTS check is pure file reads — it runs even when gradlew is
  # absent (only the dependencyUpdates check below needs the wrapper).
  scan_java_lts "$root" "$base"
  if [[ ! -x "$root/gradlew" ]]; then
    # LOCA-260: present-but-unscannable → toolgap, never a silent zero.
    log "  $base (gradle): no executable gradlew in $root — toolgap finding filed"
    add_finding "$base" gradle gradlew "" "" toolgap "" \
      "no executable gradlew in $root — the JVM/Gradle ecosystem is present but the dependency scan cannot run. Remediation: add a Gradle wrapper to the project (gradle wrapper) or point the MAINT_TARGETS line at the directory that carries one; the toolchain LTS check still ran. Until it resolves, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    return 0
  fi
  # The versions-plugin is injected through a WATCHER-OWNED init script — the
  # pattern LOCA-4 verified against Gradle 9.1 (spike, 2026-12-07). No
  # project build file is touched, ever. (Pattern A — buildscript{} in
  # allprojects{} — fails on "Plugin with id ... not found"; the initscript{}
  # classpath + apply-by-class route is the verified one.)
  mkdir -p "$STATE"
  cat > "$INIT" <<'GROOVY'
// Generated by the agenty maintenance watcher (LOCA-4) — do not edit.
initscript {
    repositories { gradlePluginPortal() }
    dependencies { classpath 'com.github.ben-manes:gradle-versions-plugin:0.54.0' }
}
import com.github.benmanes.gradle.versions.VersionsPlugin
gradle.beforeProject { p -> p.plugins.apply(VersionsPlugin) }
gradle.afterProject { p ->
    def t = p.tasks.findByName('dependencyUpdates')
    if (t != null) {
        t.outputFormatter = 'json'
        t.revision = 'release'
        t.reportfileName = 'maint-updates'
        // LOCA-143 (2026-12-18): the plugin's own resolution does NOT apply a
        // platform BOM's constraints, so a versionless dependency managed by
        // e.g. Spring Boot's dependency-management plugin reports a STALE
        // "current" (value-screener's micrometer-observation: 1.18.0 reported
        // while the real resolution had been 1.18.1 since SCRE-639) and every
        // pass re-files the same phantom "update available" finding. This
        // doLast dumps the ACTUAL resolved versions (BOM constraints applied)
        // per coordinate to build/maint-resolved.json; the watcher drops a
        // currency finding whose real resolution already meets the target.
        //
        // Gradle 9 compatibility (LOCA-143 follow-up, same day): the first
        // version of this dump read `d.module.version` and walked only
        // compileClasspath/runtimeClasspath — both wrong on Gradle 9 (all
        // live targets run 9.x), verified against value-screener/9.1.0:
        // (1) ResolvedDependency.module is an internal type whose .group/
        //     .name/.version are NOT Groovy-accessible (MissingPropertyException
        //     per dependency) — the per-config catch swallowed it and wrote an
        //     EMPTY {} dump, which the watcher read as "nothing to cross-check";
        // (2) the phantom coordinate was a testImplementation dependency, so a
        //     main-configurations dump could never see it even if (1) were fixed.
        //     This version walks EVERY resolvable configuration and the FULL
        //     dependency graph (children, depth-capped), and extracts each
        //     coordinate through a fallback chain proven on Gradle 8 and 9:
        //     module.group/.name/.version (<=8), then module.id's own accessors
        //     (9: DefaultModuleVersionIdentifier), then module.id.toString()
        //     split on ':' (9's last resort — the object has no String methods).
        // Best-effort by contract: any failure here only means the watcher's
        // cross-check is skipped (findings kept as reported) — it must never
        // fail the build or the report.
        t.doLast {
            try {
                def out = new File(p.layout.buildDirectory.get().asFile, 'maint-resolved.json')
                def versions = [:]
                def walk
                walk = { deps, depth ->
                    deps.each { d ->
                        try {
                            def g = null; def n = null; def v = null
                            try { g = d.module.group; n = d.module.name; v = d.module.version } catch (Throwable ig) { }
                            if (v == null) {
                                try {
                                    def id = d.module.id
                                    if (id != null) {
                                        try { g = id.group; n = id.name; v = id.version } catch (Throwable ig2) { }
                                        if (v == null) {
                                            def parts = id.toString().split(':')
                                            if (parts.length == 3) { g = parts[0]; n = parts[1]; v = parts[2] }
                                        }
                                    }
                                } catch (Throwable ig2) { }
                            }
                            if (g && n && v) {
                                def key = g + ':' + n
                                def lst = versions[key]
                                if (lst == null) { lst = []; versions[key] = lst }
                                if (!lst.contains(v)) lst << v
                            }
                        } catch (Throwable ignored) { }
                        try { if (depth < 40) walk(d.children, depth + 1) } catch (Throwable ig) { }
                    }
                }
                p.configurations.findAll { it.canBeResolved }.each { c ->
                    try { walk(c.resolvedConfiguration.firstLevelModuleDependencies, 0) } catch (Throwable ignored) { }
                }
                out.parentFile.mkdirs()
                out.text = groovy.json.JsonOutput.toJson(versions)
            } catch (Throwable ignored) {
                p.logger.warn("agenty maintenance: resolved-version dump failed — phantom cross-check will be skipped")
            }
        }
    }
}
GROOVY
  if ! (cd "$root" && timeout $(( MAINT_SCAN_BUDGET_MIN * 60 )) ./gradlew --no-daemon --init-script "$INIT" dependencyUpdates >/dev/null 2>&1); then
    rc3=$?
    log "  $base (gradle): dependencyUpdates failed (rc $rc3) — reported as unavailable"
    return 0
  fi
  # reportfileName='maint-updates' (the plugin appends the extension itself —
  # naming it with .json produced maint-updates.json.json in the spike).
  rep=$(find "$root" -path '*/build/dependencyUpdates/maint-updates.json' -print -quit 2>/dev/null || true)
  if [[ -z "$rep" ]]; then
    # LOCA-260: the scan ran but produced nothing — the ecosystem is present
    # and still unscannable, so the gap is the finding (the build itself
    # failing is the usual cause: wrapper, plugin resolution, toolchain).
    log "  $base (gradle): no report produced — toolgap finding filed"
    add_finding "$base" gradle gradle "" "" toolgap "" \
      "the Gradle dependencyUpdates scan ran but produced no report — the JVM/Gradle ecosystem is present but unscannable this pass. Remediation: check that the Gradle build runs standalone (./gradlew dependencyUpdates) and that the versions plugin resolves; a wrapper or toolchain problem is the usual cause. Until it produces a report, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    return 0
  fi
  # LOCA-143: the actual resolved versions (the init script's doLast dump) let
  # every currency finding be cross-checked against reality. A versionless
  # dependency managed by a platform BOM resolves to the BOM's version, which
  # the plugin's own resolution never sees — its stale "current" made every
  # pass re-file the same phantom finding (the value-screener
  # micrometer-observation churn loop). The dump is read best-effort: missing
  # or unreadable → the cross-check has nothing to say and the findings are
  # kept exactly as reported (the pre-LOCA-143 behavior is the conservative
  # fallback — unknown never drops).
  resrep=$(find "$root" -path '*/build/maint-resolved.json' -print -quit 2>/dev/null || true)
  if [[ -n "$resrep" ]] && jq -e . "$resrep" >/dev/null 2>&1; then
    while IFS=$'\t' read -r coord vs; do
      [[ -n "$coord" && -n "$vs" ]] || continue
      # Highest resolved version across the dumped configurations (compile /
      # runtime classpaths resolve independently; the max is what the build
      # actually consumes at least everywhere it matters).
      maxv=""
      for v in ${vs//,/ }; do
        if [[ -z "$maxv" ]] || ver_ge "$v" "$maxv"; then maxv="$v"; fi
      done
      [[ -n "$maxv" ]] && { RESOLVED["$coord"]="$maxv"; nres=$((nres+1)); NVDCANDS+=("$coord|$maxv"); }
    done < <(jq -r 'to_entries[]? | [.key, ((.value | if type == "array" then join(",") else tostring end))] | @tsv' "$resrep" 2>/dev/null || true)
    # An empty-but-valid dump means the walk found no coordinates (Gradle API
    # drift, exotic project shape) — the cross-check silently has nothing to
    # say. Log it: LOCA-143's first fix shipped exactly this silent-empty state
    # and the phantom survived to production before the dry-run caught it.
    # Counted by the nres scalar, not ${#RESOLVED[@]}: a declared-but-empty
    # associative array trips "unbound variable" under set -u when no entry was
    # ever stored (the no-dump path — gate M06/M11, caught 2026-12-18).
    if (( nres == 0 )); then
      log "  $base (gradle): resolved-version dump EMPTY — phantom cross-check has nothing to compare (findings kept as reported)"
    fi
  else
    log "  $base (gradle): no resolved-version dump — phantom cross-check skipped (findings kept as reported)"
  fi
  while IFS=$'\t' read -r comp cur tgt url; do
    [[ -n "$comp" ]] || continue
    # Drop ONLY on positive evidence: a coordinate present in the dump whose
    # real resolution already meets the target (a parseable version target —
    # "?" means the plugin had no release channel, nothing to compare against).
    if [[ -n "${RESOLVED[$comp]:-}" && "$tgt" =~ ^[0-9] ]] && ver_ge "${RESOLVED[$comp]}" "$tgt"; then
      log "  dropped phantom finding: $comp — actual resolution ${RESOLVED[$comp]} already meets target $tgt (BOM-managed version; LOCA-143)"
      continue
    fi
    # LOCA-187 (SCRE-689 + the vodoravno junit churn of 2026-12-21): premise
    # repair. The plugin's "current" for a BOM-managed coordinate is NOT what
    # the build consumes (its own resolution does not apply the platform BOM's
    # constraint; the resolved dump holds the truth). The LOCA-143 cross-check
    # above only drops a finding whose resolution MEETS the raw report target,
    # and LOCA-145 then re-anchors the target within the REPORTED current's
    # major line — for junit-platform-launcher that was the legacy 1.x line
    # (1.14.4 → 1.14.5) while the project actually ran 6.1.3: a false-premise
    # filing no worker could act on without breaking the BOM-managed engine,
    # parked Blocked per protocol — a dead-end task (the operator's LOCA-187
    # report: the task creator must verify doability before filing). When the
    # dump holds the coordinate, the true resolution IS the finding's current:
    # repair it before target resolution, so a currency task is only ever
    # filed against a premise the build lives by — or drops as up-to-date.
    # A coordinate absent from the dump keeps the reported current (unknown
    # never drops — the LOCA-143/145 conservative fallback is preserved).
    if [[ -n "${RESOLVED[$comp]:-}" && "${RESOLVED[$comp]}" =~ ^[0-9] && "$cur" != "${RESOLVED[$comp]}" ]]; then
      log "  premise repair: $comp — plugin reported '$cur', actual resolution ${RESOLVED[$comp]} (BOM-managed); filing against the true current (LOCA-187)"
      cur="${RESOLVED[$comp]}"
    fi
    # LOCA-259: the report-only NVD candidate set — a coordinate the dump does
    # NOT cover keeps its reported current (unknown never drops). Dump-covered
    # coordinates were queued at their true resolution in the dump loop above.
    if [[ -z "${RESOLVED[$comp]:-}" ]]; then
      NVDCANDS+=("$comp|$cur")
    fi
    add_finding "$base" gradle "$comp" "$cur" "$tgt" currency "" "" "$url"
  done < <(jq -r '.outdated.dependencies[]? | [((.group // "") + ":" + (.name // "?")), (.version // "?"), (.available.release // .available.milestone // .available.integration // "?"), (.projectUrl // "")] | @tsv' "$rep" 2>/dev/null || true)
  # LOCA-259: the NVD corpus pass — every candidate coordinate matched against
  # the corpus refreshed at the start of this pass. Inert when the layer is
  # off (no key / failed refresh / disabled): candidates simply go unchecked —
  # fail-closed, the pass stays green.
  if (( NVD_ACTIVE )); then
    local nc ncoord nver
    for nc in ${NVDCANDS[@]+"${NVDCANDS[@]}"}; do
      IFS='|' read -r ncoord nver <<<"$nc"
      [[ -n "$ncoord" && "$nver" =~ ^[0-9] ]] || continue
      nvd_check_coord "$base" gradle "$ncoord" "$nver"
    done
  fi
}

scan_pip() { # $1=scan-root $2=base
  local root="$1" base="$2" bin out name cur tgt
  bin=""; command -v pip >/dev/null 2>&1 && bin=pip
  [[ -z "$bin" ]] && command -v pip3 >/dev/null 2>&1 && bin=pip3
  if [[ -z "$bin" ]]; then
    # LOCA-260: present-but-unscannable → toolgap, never a silent zero.
    log "  $base (pip): no pip resolvable — toolgap finding filed"
    add_finding "$base" pip pip "" "" toolgap "" \
      "no pip/pip3 resolvable — the Python ecosystem is present but unscannable. Remediation: install pip, or run the scan from a virtualenv with pip on PATH. Until it resolves, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    return 0
  fi
  out=$(cd "$root" && "$bin" list --outdated --format=json 2>/dev/null || true)
  if [[ -n "$out" ]] && jq -e . >/dev/null 2>&1 <<<"$out"; then
    while IFS=$'\t' read -r name cur tgt; do
      [[ -n "$name" ]] && add_finding "$base" pip "$name" "$cur" "$tgt" currency "" "" ""
    done < <(jq -r '.[]? | [(.name // .package // "?"), (.version // "?"), (.latest_version // .latest // "?")] | @tsv' <<<"$out" 2>/dev/null || true)
  else
    log "  $base (pip): outdated report unreadable — scan unavailable"
  fi
}

# LOCA-260: the Go ecosystem scan. Two independent halves:
#   * CURRENCY — the module proxy's version list against the go.mod's DIRECT
#     requires (indirect requires are transitive noise: govulncheck covers
#     their vulnerabilities, and filing currency for every transitive dep
#     would drown the board). Pure file + proxy reads — it runs even when
#     the go toolchain is absent (the toolgap finding below says so).
#   * VULNERABILITIES — govulncheck over the module's packages, filed through
#     the same add_finding security path as the npm audit findings (the
#     maint:$base:go:$id:$sev fingerprint — dedupe, comment-on-open and the
#     Todo lane are the security findings' established behavior).
# Toolchain resolution is dynamic (LOCA-260): Go has no project declaration
# face, so the order is PATH → the well-known install locations
# (/usr/local/go/bin, ~/go/bin, ~/.local/go/bin — tool_resolve step 4).
scan_go() { # $1=scan-root $2=base
  local root="$1" base="$2" mod ver vers verdict gobin gvbin out id line rows nrec fixed pkgs
  local -a requires=()
  gobin=""; if command -v tool_resolve >/dev/null 2>&1; then
    gobin=$(tool_resolve go "$root") || gobin=""
  elif command -v go >/dev/null 2>&1; then
    gobin=$(command -v go)
  fi
  if [[ -z "$gobin" ]]; then
    # LOCA-260: present-but-unscannable → toolgap. The currency half still
    # runs below (it needs no toolchain) — the gap names what IS missing.
    log "  $base (go): Go toolchain not resolvable — toolgap finding filed (currency still runs)"
    add_finding "$base" go go "" "" toolgap "" \
      "Go toolchain not resolvable at pass time — the Go ecosystem is present (go.mod) but govulncheck cannot run. Remediation: install Go, or put it on the service PATH (/usr/local/go/bin, ~/go/bin, ~/.local/go/bin are resolved automatically); the module-proxy currency check still ran. Until it resolves, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
  fi
  # Currency: the direct requires against the module proxy.
  if [[ -f "$root/go.mod" ]] && command -v go_mod_requires >/dev/null 2>&1; then
    while IFS= read -r line; do
      [[ -n "$line" ]] && requires+=("$line")
    done < <(go_mod_requires "$root/go.mod")
    if (( ${#requires[@]} > 0 )); then
      for line in "${requires[@]}"; do
        IFS=' ' read -r mod ver <<<"$line"
        [[ -n "$mod" && -n "$ver" ]] || continue
        vers=""
        if command -v fetch_versions_go >/dev/null 2>&1; then
          vers=$(fetch_versions_go "$mod" 2>/dev/null) || vers=""
        fi
        if [[ -z "${vers//[$' \t\n']/}" ]]; then
          log "  $base (go): version list unavailable for $mod — currency skipped (conservative: unknown never files)"
          continue
        fi
        verdict=$(pick_line_target "$ver" <<<"$vers")
        case "$verdict" in
          file\ *|signal\ *)
            log "  compatible-line resolution: go/$mod $ver → ${verdict#* } (${verdict%% *})"
            add_finding "$base" go "$mod" "$ver" "${verdict#* }" currency "" "" ""
            ;;
          uptodate)
            log "  $base (go): $mod $ver — up to date (no newer stable anywhere)"
            ;;
          *)
            log "  $base (go): $mod $ver — no decidable stable target (conservative skip)"
            ;;
        esac
      done
    fi
  fi
  # Vulnerabilities: govulncheck (needs the toolchain above).
  gvbin=""; if command -v tool_resolve >/dev/null 2>&1; then
    gvbin=$(tool_resolve govulncheck "$root") || gvbin=""
  elif command -v govulncheck >/dev/null 2>&1; then
    gvbin=$(command -v govulncheck)
  fi
  if [[ -z "$gvbin" ]]; then
    if [[ -n "$gobin" ]]; then
      log "  $base (go): govulncheck not resolvable — toolgap finding filed"
      add_finding "$base" go govulncheck "" "" toolgap "" \
        "govulncheck not resolvable — Go vulnerability checks unavailable. Remediation: go install golang.org/x/vuln/cmd/govulncheck@latest (or place the binary on PATH / in ~/go/bin); the currency check still ran. Until it resolves, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    else
      # The toolchain gap is already filed above — ONE noise finding, not two.
      log "  $base (go): vulnerability scan skipped — the Go toolchain is missing (toolgap filed above)"
    fi
    return 0
  fi
  log "  $base: govulncheck resolved → $gvbin"
  # LOCA-269: govulncheck v1.11.0 (JSON protocol v1.0.0) emits a STREAM of
  # top-level objects — config, SBOM, progress, osv (DB records) and one
  # `finding` event per vulnerability hit:
  #   {"finding":{"osv":"GO-2026-7052","fixed_version":"v1.27.5",
  #    "trace":[{"module":"stdlib","package":"net/http","version":"v1.27.4"}]}}
  # The pre-LOCA-269 parser read .vulnerabilities[]/.findings[] — keys the
  # stream no longer carries — so every pass reported a silent zero (the
  # 2026-12-31 measurement: 87 finding events in, 0 rows out, nothing logged;
  # the output is valid JSON, so the old "no readable data" branch never fired
  # either). Parse the stream instead: dedupe finding events by osv, aggregate
  # each event's trace packages into ONE finding per vulnerability; a stream
  # with no recognized protocol events (or none at all) is a gap — 'scan
  # unavailable' is never 'clean'.
  out=$(cd "$root" && "$gvbin" -json ./... 2>/dev/null || true)
  rows=$(jq -sr '
      def pkglabel:
        (.module // "") as $m | (.package // "") as $p |
        if ($p | length) > 0 and ($m | length) > 0 then
          if $m == $p or ($p | startswith($m + "/")) then $p
          else "\($m) \($p)" end
        elif ($p | length) > 0 then $p
        else (if ($m | length) > 0 then $m else "?" end) end;
      [ .[] | select(type == "object") | select(has("finding")) | .finding ]
      | group_by(.osv // "?")
      | map({
          id: (.[0].osv // "?"),
          fixed: ([ .[] | .fixed_version // "" ] | map(select(. != "")) | first // ""),
          pkgs: ([ .[] | .trace[]? | pkglabel ] | unique | join(", "))
        })
      | .[] | "\(.id)\u001f\(.fixed)\u001f\(.pkgs)"' <<<"$out" 2>/dev/null || true)
  if [[ -n "${rows//[$' \t\n']/}" ]]; then
    # Unit separator (0x1f), NOT tab: tab is IFS whitespace, so an empty
    # field between two tabs collapses and shifts the columns (the
    # empty-fixed_version case). 0x1f is not whitespace — empty fields
    # survive the split.
    while IFS=$'\x1f' read -r id fixed pkgs; do
      [[ -n "$id" ]] || continue
      add_finding "$base" go "$id" "" "" security "high" \
        "govulncheck: package(s) ${pkgs:-?}${fixed:+ — fixed in $fixed}" \
        "https://vuln.go.dev/ID/$id.html"
    done <<<"$rows"
  else
    # No findings extracted: either the stream is honestly clean (recognizable
    # protocol events, zero finding events) or it is unreadable (no output, or
    # nothing recognizable in it — an unknown or truncated format). Only the
    # second is a gap; the first is a real "0 vulnerabilities".
    nrec=$(jq -s '[ .[] | select(type == "object") | select(has("config") or has("SBOM") or has("progress") or has("osv") or has("finding")) ] | length' <<<"$out" 2>/dev/null || echo 0)
    if (( nrec == 0 )); then
      log "  $base (go): govulncheck stream unreadable (no output / no recognized events) — toolgap finding filed"
      add_finding "$base" go govulncheck "" "" toolgap "" \
        "govulncheck ran but produced no readable vulnerability stream (no output, or no recognized protocol events: config/SBOM/progress/osv/finding) — the Go vulnerability scan is unavailable this pass. Remediation: check the govulncheck version and that the scan completes (golang.org/x/vuln, JSON protocol v1.0.0); a stream this shape means the output format changed or the run was truncated. Until it produces a readable stream, every pass re-files this gap — 'scan unavailable' is never 'clean'." ""
    else
      log "  $base (go): govulncheck stream parsed — no vulnerabilities (honestly clean)"
    fi
  fi
}

# LOCA-260: the code-level security analysis (SAST) — runs for EVERY target
# dir, ecosystem or not (a bash-only project is exactly the case the old
# watcher reported as "nothing to check"). Report-and-schedule ONLY, in full:
# the scanner reads project code and never writes it; the matched VALUES are
# redacted by construction (sast_scan emits rule|severity|file:line and
# nothing else), so no secret can ride a task description or the report.
# ONE task per RULE (not per occurrence): the fingerprint is
# maint:$base:code:$rule:$sev — a repo dripping secrets gets one task per
# rule, naming the first hits and counting the rest.
scan_sast() { # $1=scan-root $2=base
  local root="$1" base="$2" hits id sev n files first rest fixinfo
  local -a order=()
  declare -A SEVBY=() COUNT=() FILELIST=()
  if [[ "${MAINT_SAST:-on}" != "on" ]]; then
    log "  $base: SAST disabled (MAINT_SAST=off) — code analysis skipped"
    return 0
  fi
  if ! command -v sast_scan >/dev/null 2>&1; then
    log "  $base: ecosystems library absent — code analysis skipped (the gap is logged, never invented coverage)"
    return 0
  fi
  hits=$(sast_scan "$root" 2>/dev/null) || hits=""
  if [[ -z "${hits//[$' \t\n']/}" ]]; then
    log "  $base (code): no SAST hits — clean"
    return 0
  fi
  while IFS='|' read -r id sev files; do
    [[ -n "$id" ]] || continue
    if [[ -z "${COUNT[$id]:-}" ]]; then order+=("$id"); fi
    SEVBY[$id]="$sev"
    COUNT[$id]=$(( ${COUNT[$id]:-0} + 1 ))
    if [[ -z "${FILELIST[$id]:-}" ]]; then
      FILELIST[$id]="$files"
    else
      FILELIST[$id]+=$'\n'"$files"
    fi
  done <<<"$hits"
  for id in "${order[@]}"; do
    n="${COUNT[$id]}"; sev="${SEVBY[$id]}"; files="${FILELIST[$id]}"
    # The first 8 hits are named; the rest are counted — a cap on the report,
    # not on the finding (the task covers the rule, every hit).
    first=$(head -8 <<<"$files" | paste -sd, - | sed 's/,/, /g')
    rest=$(( n > 8 ? n - 8 : 0 ))
    fixinfo="$n hit(s): $first"
    if (( rest > 0 )); then fixinfo+=" (+$rest more)"; fi
    fixinfo+=" — matched values redacted. Rule: $(sast_rule_desc "$id")"
    log "  $base (code): $id — $n hit(s) ($sev)"
    add_finding "$base" code "$id" "" "" security "$sev" "$fixinfo" ""
  done
}

# ------------------------------------------------------- report + state
write_report() { # $1=body-file (the composed report); mirrors + logs
  local body="$1"
  mkdir -p "$STATE"
  cp -f "$body" "$REPORT"
  log "report mirrored to $REPORT"
}

write_state() { # $1=created $2=commented $3=activated $4=result
  mkdir -p "$STATE"
  jq -n --arg t "$(date -Iseconds)" --arg m "$MODE" --argjson c "$1" --argjson cm "$2" \
       --argjson a "$3" --arg r "$4" \
    '{last_run:$t, mode:$m, created:$c, commented:$cm, activated:$a, result:$r}' \
    > "$STATE/state.json.tmp" 2>/dev/null && mv -f "$STATE/state.json.tmp" "$STATE/state.json" || true
}

# ---------------------------------------------------------- coverage guard
# LOCA-47 (2026-12-12): the watcher secures a project only when it appears in
# BOTH config files — the board map (paca-projects.json: repo → Paca board)
# and MAINT_TARGETS (maintenance.conf: repo → ecosystem). A project present
# in one but missing from the other is silently unsecured: mapped-but-untracked
# never scans, tracked-but-unmapped scans but its findings can never be filed.
# Both directions are reported on every pass and in --status, so drift is
# never silent — the fix is the one-line edit the warning names. Inert (none)
# targets are exempt from the board-map direction: they check nothing and need
# no board.
coverage_report() {
  local t dir eco sub base
  if [[ ! -f "$BOARD_MAP" ]] || ! jq -e . "$BOARD_MAP" >/dev/null 2>&1; then
    log "coverage: board map $BOARD_MAP missing or unreadable — findings cannot be filed"
    return 0
  fi
  local -A covered=()
  for t in ${MAINT_TARGETS[@]+"${MAINT_TARGETS[@]}"}; do
    IFS='|' read -r dir eco sub <<<"$t"
    covered["${dir%/}"]=1
  done
  while IFS= read -r base; do
    [[ -n "$base" ]] || continue
    [[ -n "${covered[${base%/}]:-}" ]] && continue
    log "coverage: board-map project '$base' has no MAINT_TARGETS entry — it will never be scanned (add one line to $CONF)"
  done < <(jq -r 'keys[]' "$BOARD_MAP" 2>/dev/null)
  for t in ${MAINT_TARGETS[@]+"${MAINT_TARGETS[@]}"}; do
    IFS='|' read -r dir eco sub <<<"$t"
    [[ "$eco" == "none" ]] && continue
    jq -e --arg d "${dir%/}" 'has($d)' "$BOARD_MAP" >/dev/null 2>&1 && continue
    log "coverage: target '$dir' has no board-map entry — its findings cannot be filed (map $dir in $BOARD_MAP)"
  done
  return 0
}

# --------------------------------------------------------------- status
status_mode() {
  local t dir eco sub base idle_run probe rc4 detected
  printf 'maintenance status — read-only view (%s)\n' "$(date '+%F %T')"
  printf 'conf: %s%s\n' "$CONF" "$([[ -f "$CONF" ]] || echo '  (MISSING)')"
  printf 'state: %s\n' "$STATE"
  printf 'maintenance sprint: %s (legacy alias: %s; created when missing)\n' "$SPRINT_NAME" "$SPRINT_NAME_LEGACY"
  printf 'targets:\n'
  if (( ${#MAINT_TARGETS[@]} == 0 )); then
    printf '  (none configured)\n'
  fi
  for t in ${MAINT_TARGETS[@]+"${MAINT_TARGETS[@]}"}; do
    IFS='|' read -r dir eco sub <<<"$t"
    base=$(basename "${dir:-?}")
    if [[ ! -d "$dir" ]]; then
      printf '  %s (%s) — target dir missing (skipped in scans)\n' "$base" "${eco:-?}"
    elif [[ "$eco" == "none" || "$eco" == "auto" || -z "$eco" ]]; then
      # LOCA-260: "none" (alias "auto") is the DETECT face — status renders
      # what detection finds, so the operator sees the ecosystems a pass
      # would scan before the pass runs.
      if command -v eco_detect >/dev/null 2>&1 && [[ -d "$dir" ]]; then
        detected=$(eco_detect "$dir" 2>/dev/null | cut -d'|' -f1 | sort -u | paste -sd, - | sed 's/,/, /g') || detected=""
        if [[ -n "$detected" ]]; then
          printf '  %s (auto) — detected from contents: %s\n' "$base" "$detected"
        else
          printf '  %s (auto) — inert ecosystem: verified, no ecosystem markers\n' "$base"
        fi
      else
        printf '  %s (%s) — inert ecosystem: nothing to check\n' "$base" "$eco"
      fi
    else
      printf '  %s (%s, %s) — ok\n' "$base" "$eco" "${sub:-.}"
    fi
  done
  coverage_report   # LOCA-47: drift between the two config files, read-only
  idle_run=$(jq -r '.idle_run // 0' "$WATCH_STATE/global.json" 2>/dev/null || echo "?")
  printf 'idle signal: idle_run=%s (threshold %s) from %s/global.json\n' "$idle_run" "$MAINT_IDLE_SAMPLES" "$WATCH_STATE"
  # LOCA-85: name the engine the gate actually judges, and when its flavor
  # declares no metrics surface say so honestly instead of failing safe.
  [[ -n "$ENGINE_NOTE" ]] && printf 'engine: %s\n' "$ENGINE_NOTE"
  printf 'engine endpoint: %s\n' "$ENGINE_DESC"
  rc4=0; engine_idle || rc4=$?
  case $rc4 in
    0) probe="idle (zero running/waiting)" ;;
    1) probe="busy (requests in flight)" ;;
    3)
      # LOCA-115: under harness the abstention names the instance, never a
      # fabricated endpoint verdict (honest skips, never invented facts).
      if (( ENGINE_HARNESS )); then
        probe="honest skip — instance harness: no engine to probe (the agent's own subscription serves the sessions); load unmeasured, the gate rests on the backoff state"
      else
        probe="honest skip — endpoint ${ENGINE_ID:-?} (${ENGINE_FLAVOR:-?}) declares no metrics surface; load unmeasured, the gate rests on the backoff state"
      fi ;;
    *) probe="unreachable (fail-safe: busy)" ;;
  esac
  printf 'engine probe: %s\n' "$probe"
  if [[ -f "$STATE/state.json" ]]; then
    printf 'last pass: %s\n' "$(jq -r '"\(.last_run) [\(.mode)] \(.result)"' "$STATE/state.json" 2>/dev/null || echo 'unreadable')"
  else
    printf 'last pass: none yet\n'
  fi
  # LOCA-259: the NVD layer's state, read-only (never refreshes here — the
  # corpus and its status file are rendered exactly as they are).
  if command -v nvd_status_line >/dev/null 2>&1; then
    nvd_status_line
  fi
}

# ---------------------------------------------------------- board writes
# BlockNote documents: description/comment content are JSON ARRAYS of blocks
# (verified against the live paca stack, LOCA-4 spike — a bare string is
# rejected). One paragraph per line of input.
blocks_from_lines() {
  jq -R -s 'split("\n") | map(select(length>0)) | map({type:"paragraph",content:[{type:"text",text:.}],children:[]})'
}

desc_text() { # $1=description JSON (BlockNote array or plain string) → flat text
  jq -r 'if type=="array" then ([.[]? | (.content[]?.text // empty)] | join(" "))
         elif type=="string" then . else "" end' <<<"$1" 2>/dev/null || printf ''
}

# LOCA-144 (LOCA-138 story, operator-approved boundary, plan
# docs/PLAN-maint-autonomy-boundary.md): the autonomy boundary travels with
# EVERY filed task, so the worker classifies from the task text alone (the
# policy-travels-with-the-task pattern of LOCA-119/121). ONE source for all
# three filing paths — the per-coordinate findings, the LOCA-146 stack-family
# mains and their linked dependents — so the wording can never drift between
# them.
boundary_block() {
  printf 'Autonomy boundary (LOCA-144): this change is AUTO class — implement, verify, merge and report asynchronously (task comment + spark-mail) — only when ALL of these hold: (1) fully exercised by the project%s gate suite; (2) verified locally before the production merge; (3) revertible with git alone — no production-state surgery; (4) no license change. Otherwise ASK AND BLOCK (park in Blocked with a specific question): a framework-level major — framework-level means the application framework and build stack (Spring Boot, the Gradle plugin, Hibernate ORM, the JDK/Node LTS line); majors of ordinary libraries are NOT framework-level — framework-level decisions concentrate into one stack-migration plan per stack and await the operator%s approval of that plan (one approval per migration); production-incompatibility risk (data/schema impact, license change, irreversible production state); pre-release-only targets; anything needing credentials or external input.\n' "'" "'"
}

mail_critical() { # base comp fp — spark-mail for critical security ONLY
  local base="$1" comp="$2" fp="$3"
  if [[ -f "$NOTIFY_BIN" || -x "$NOTIFY_BIN" ]]; then
    # || true: mail failure must never kill the pass (global spark-mail rule).
    "$NOTIFY_BIN" "[agenty maintenance] critical security finding: $comp in $base" \
      "fingerprint $fp — see the task in the maintenance sprint for the fix path." || true
  else
    log "  notifier $NOTIFY_BIN not present — critical finding not mailed (task only)"
  fi
}

# LOCA-37 lane routing (operator directive 2026-12-10): the critical
# maintenance categories — security vulnerability fixes, dependency updates,
# tech-stack LTS upgrades — are created directly in the maintenance sprint's
# Todo lane; everything else (nice-to-have) is prepared in Backlog and
# activated only in an idle window (the activation gate). An UNKNOWN kind
# routes to Backlog — conservative: never pre-empt product work with a
# finding the routing rules do not classify.
# LOCA-260: "toolgap" joins the Todo-lane kinds — an ecosystem that is
# present but unscannable is a misconfiguration of the MACHINE (a missing
# toolchain), not a nice-to-have: it must not wait for an idle window, and
# the remediation is tooling work on the watcher's host, not project code.
is_critical_kind() {
  case "$1" in
    security|currency|lts|toolgap) return 0 ;;
    *) return 1 ;;
  esac
}

board_phase() { # processes every finding; updates CREATED/COMMENTED/ACTIVATED
  local created=0 commented=0 activated=0
  local base dir pid statuses task_type epic_ids sprints_json maint_id existing resp
  local fp comp cur tgt kind sev fixinfo url breaking fp_line matched tid dtext lane_status lane_note
  local imp title desc_json
  # LOCA-146: stack-family filing — one main per family + linked dependents.
  local fbases fb seco fname fa fbB coords_raw coordlist part cc ccu ccl
  local ffp ftitle mainid ltitle ldesc_json sorted_coords

  # LOCA-146: the loop covers the UNION of finding bases and stack-family
  # bases — a project whose only output is a stack signal (no per-coordinate
  # finding at all) must still reach the board.
  fbases=$( { printf '%s\n' "${FINDINGS[@]+"${FINDINGS[@]}"}" | cut -d'|' -f1
              printf '%s\n' "${FAM_RECORDS[@]+"${FAM_RECORDS[@]}"}" | cut -d'|' -f1; } | sort -u )
  for base in $fbases; do
    dir="${BASE_DIR[$base]}"
    pid=$(jq -r --arg d "$dir" '.[$d] // empty' "$BOARD_MAP" 2>/dev/null || true)
    if [[ -z "$pid" ]]; then
      log "  $base: not in paca-projects.json — board writes skipped (unmapped)"
      continue
    fi
    statuses=$(board_get "/api/v1/projects/$pid/task-statuses") || statuses=""
    sprints_json=$(board_get "/api/v1/projects/$pid/sprints") || sprints_json=""
    if [[ -z "$statuses" || -z "$sprints_json" ]]; then
      log "  $base: board read failed — writes skipped (unknown ≠ empty)"
      continue
    fi
    local st_backlog st_todo st_done
    st_backlog=$(jq -r '.data.items[]? | select(.category=="backlog") | .id' <<<"$statuses" | head -1)
    st_todo=$(jq -r '.data.items[]? | select(.category=="todo") | .id' <<<"$statuses" | head -1)
    st_done=$(jq -r '.data.items[]? | select(.category=="done") | .id' <<<"$statuses" | head -1)
    # INCIDENT 2026-12-07 (LOCA-4 first suite run): jq was handed the types
    # JSON as a POSITIONAL argument — jq reads those as FILENAMES, died with
    # rc 2, and pipefail+set -e killed the whole pass. Feed JSON via
    # here-strings only; never as a jq argument.
    types_json=$(board_get "/api/v1/projects/$pid/task-types") || types_json=""
    task_type=""; epic_ids=""
    if [[ -n "$types_json" ]]; then
      task_type=$(jq -r '.data.items[]? | select(.name=="Task") | .id' <<<"$types_json" 2>/dev/null | head -1 || true)
      epic_ids=$(jq -r '.data.items[]? | select(.name=="Epic") | .id' <<<"$types_json" 2>/dev/null || true)
    fi
    if [[ -z "$st_backlog" || -z "$st_todo" || -z "$task_type" ]]; then
      log "  $base: statuses/task types unreadable — writes skipped (unknown ≠ empty)"
      continue
    fi

    # Ensure the dedicated maintenance sprint (never mixed with product
    # sprints). LOCA-37: canonical name "Maintanance"; a board that already
    # carries the LOCA-4-era "Maintenance" sprint keeps it (renaming or
    # duplicating would orphan its tasks). Case-insensitive exact-name match,
    # canonical first, then legacy; create the canonical name only when
    # neither is present.
    maint_id=$(jq -r --arg n "$SPRINT_NAME" \
      '.data.items[]? | select(($n | ascii_downcase) == ((.name // "") | ascii_downcase)) | .id' \
      <<<"$sprints_json" | head -1)
    if [[ -n "$maint_id" ]]; then
      log "  maintenance sprint '$SPRINT_NAME' found ($maint_id)"
    else
      maint_id=$(jq -r --arg n "$SPRINT_NAME_LEGACY" \
        '.data.items[]? | select(($n | ascii_downcase) == ((.name // "") | ascii_downcase)) | .id' \
        <<<"$sprints_json" | head -1)
      if [[ -n "$maint_id" ]]; then
        log "  maintenance sprint found under the legacy name '$SPRINT_NAME_LEGACY' ($maint_id) — kept"
      else
        resp=$(board_api POST "/api/v1/projects/$pid/sprints" \
          "$(jq -n --arg p "$pid" --arg n "$SPRINT_NAME" '{project_id:$p, name:$n}')") || resp=""
        maint_id=$(jq -r '.data.id // empty' <<<"$resp" 2>/dev/null || true)
        [[ -n "$maint_id" ]] && log "  maintenance sprint '$SPRINT_NAME' created ($maint_id)"
      fi
    fi
    if [[ -z "$maint_id" ]]; then
      log "  $base: Maintenance sprint unavailable — board writes skipped"
      continue
    fi

    # Existing tasks in the sprint (dedupe set): fingerprint-marked + open.
    # LOCA-141: FAIL CLOSED. A failed (or empty) existing-read must never be
    # treated as an empty set — that files duplicates, the exact failure the
    # activation gate already refuses ("unknown ≠ empty"). Skip creation for
    # this project this pass and log it; the next pass re-reads.
    existing=$(board_get "/api/v1/projects/$pid/tasks?page_size=200&sprint_id=$maint_id") || existing=""
    if [[ -z "$existing" ]]; then
      log "  $base: existing-task read failed — creation skipped this pass (unknown ≠ empty)"
      continue
    fi

    while IFS='|' read -r b eco comp cur tgt kind sev fixinfo url fp breaking; do
      [[ "$b" == "$base" ]] || continue
      # Dedupe: an OPEN task already carrying this fingerprint → comment, never
      # a duplicate (design: "a repeat finding comments on the existing open
      # task"). Done tasks are closed history — a re-emerged finding gets a
      # fresh task.
      matched=""
      while read -r tid tstatus tdesc; do
        [[ "$tstatus" == "$st_done" ]] && continue
        dtext=$(desc_text "$tdesc")
        if [[ "$dtext" == *"MAINT-FP: $fp"* ]]; then matched="$tid"; break; fi
      done < <(jq -r '.data.items[]? | [.id, (.status_id // ""), (.description | tojson)] | @tsv' <<<"$existing" 2>/dev/null || true)
      if [[ -n "$matched" ]]; then
        # LOCA-141: log the matched id the moment the dedupe decides, so the
        # audit trail records the match independent of the comment outcome.
        log "  dedupe hit — existing open task $matched still carries [$fp]; commenting, no duplicate"
        resp=$(board_api POST "/api/v1/projects/$pid/tasks/$matched/activities/comments" \
          "$(printf 'MAINT-FP re-scan %s: finding still open (%s). Component state unchanged since the last scan; the existing task stands — no duplicate created. (agenty maintenance watcher)' "$TODAY" "$fp" | blocks_from_lines \
             | jq -c --arg tid "$matched" '{content: .}')") || resp=""
        if [[ -n "$resp" ]]; then
          commented=$((commented+1))
          log "  repeat finding — commented on task $matched [$fp]"
        else
          log "  comment failed for task $matched [$fp]"
        fi
        continue
      fi
      # New finding → one task (design: one finding = one task).
      fp_line="MAINT-FP: $fp"
      imp="$MAINT_IMPORTANCE"
      title=""
      desc_json=""
      case "$kind" in
        security) title="sec($eco): $comp — $sev vulnerability" ;;
        lts)      title="lts($eco): $comp $cur → $tgt" ;;
        # LOCA-260: a tool-gap task names the gap on its face — the title
        # IS the misconfiguration ("present but unscannable"), so the board
        # reads the blind spot without opening the task.
        toolgap)  title="toolgap($eco): $comp — ecosystem present but unscannable" ;;
        *)        title="deps($eco): $comp $cur → $tgt" ;;
      esac
      if (( breaking == 1 )); then imp="$MAINT_BREAKING_IMPORTANCE"; fi
      # LOCA-37 lane routing: critical categories are created straight in
      # Todo; nice-to-haves are prepared in Backlog (the activation gate
      # below moves them when the product lanes are empty).
      if is_critical_kind "$kind"; then
        lane_status="$st_todo"; lane_note="Todo (critical)"
      else
        lane_status="$st_backlog"; lane_note="Backlog (nice-to-have)"
      fi
      {
        printf '%s\n' "$fp_line"
        printf 'Project: %s · ecosystem: %s · detected: %s by the agenty maintenance watcher.\n' "$base" "$eco" "$TODAY"
        if [[ "$kind" == "security" ]]; then
          printf '%s: %s severity vulnerability. %s\n' "$comp" "$sev" "$fixinfo"
        elif [[ "$kind" == "lts" ]]; then
          printf '%s: %s (tech-stack LTS currency, LOCA-37).\n' "$comp" "$fixinfo"
        elif [[ "$kind" == "toolgap" ]]; then
          # LOCA-260: the fixinfo CARRIES the remediation (the fixinfo is
          # the scanner's own text — install / PATH / nvm guidance, and the
          # "never a silent zero" discipline stated on the task itself).
          printf '%s: %s\n' "$comp" "$fixinfo"
        else
          printf '%s: %s → %s (outdated release).' "$comp" "$cur" "$tgt"
          [[ -n "$url" ]] && printf ' Upstream: %s' "$url"
          printf '\n'
          # LOCA-121 (operator ruling on VODO-584, 2026-12-17): the policy
          # travels with every filed currency task, so the worker never has to
          # infer it (same pattern as the LOCA-119 self-containment rule).
          printf 'Stable-only policy (LOCA-121): the watcher files STABLE upgrade targets only — never rc/beta/alpha/SNAPSHOT. If this update appears to need a pre-release, do not act on it: park the task in Blocked and ask the operator.\n'
        fi
        # LOCA-144: the autonomy boundary travels with EVERY filed task (the
        # policy-travels-with-the-task pattern of LOCA-119/121) — one source,
        # boundary_block, shared with the LOCA-146 family mains + linked set.
        boundary_block
        if (( breaking == 1 )); then
          printf 'BREAKING CHANGE: major version jump (%s → %s). Planning step required BEFORE implementation: record impact analysis + migration plan in this task before touching code. The autonomy boundary above applies in full: framework-level majors — the application framework and build stack (Spring Boot, the Gradle plugin, Hibernate ORM, the JDK/Node LTS line) — await operator approval of the stack-migration plan (one stack-migration plan per stack, one approval per migration); majors of ordinary libraries are NOT framework-level and follow the auto class when the four criteria hold.\n' "$cur" "$tgt"
        fi
        if [[ "$kind" == "toolgap" ]]; then
          # LOCA-260: a tool-gap task is machine tooling work, NOT a project
          # change — the generic per-task lines (a full gate suite, a merge
          # to the production branch) would misdescribe it; the gap-specific
          # lines below do. The self-containment rule + the bug-coverage
          # line below still travel with it (they apply to every task).
          printf 'Acceptance (tool gap): the scan tool resolves at pass time (PATH, nvm, or a documented location) and the next pass scans the ecosystem — the report no longer names the gap.\n'
          printf 'Workflow (tooling fix): this is a tooling/coverage fix on the machine that runs the watcher — resolve the tool (install it / put it on PATH / nvm install the declared version); no project code or build file changes, no project merge implied. The watcher itself never installs anything (report-and-schedule only).\n'
        else
          printf 'Acceptance: the project%s full gate suite green (see its CLAUDE.md), landed through its normal per-task flow (branch → implement → gate → merge → deploy). Minor/patch updates need no planning step; the rule above applies to majors only.\n' "'"
          # LOCA-37 git-flow guidance (operator directive 2026-12-10) — the
          # deploy topology is project context, so it travels with the task.
          if is_critical_kind "$kind"; then
            printf 'Workflow (critical maintenance): run the FULL git flow with FULL local verification FIRST — the project%s gate suite green AND the service verified fully working and compatible (a build that only compiles is not verified). Then merge to the project%s production branch: on DigitalOcean App Platform projects (vodoravno, letterplop today; screeto and future projects the same) a merge to master deploys the new version automatically, so an unverified change must never reach production.\n' "'" "'"
          else
            printf 'Workflow (regular maintenance): full verification, then merge to the project%s integration branch (develop where the project has one); the operator triggers the deploy manually via a Paca task afterwards.\n' "'"
          fi
        fi
        # LOCA-119 (operator task, 2026-12-17): the self-containment rule
        # travels with EVERY filed task, so the worker never has to infer it.
        printf 'Self-contained rule (LOCA-119): this task must leave the project deployable to production at any time — never stop mid-change with the project broken. Product work always takes priority over maintenance work.\n'
        printf 'Maintenance work also covers finding and fixing bugs that do not change the project in product perspective — fix what you meet, or file it as a task in the %s sprint.\n' "$SPRINT_NAME"
      } > "$STATE/.desc-lines.$$"
      desc_json=$(blocks_from_lines < "$STATE/.desc-lines.$$")
      rm -f "$STATE/.desc-lines.$$"
      resp=$(board_api POST "/api/v1/projects/$pid/tasks" \
        "$(jq -n --arg p "$pid" --arg t "$title" --argjson d "$desc_json" --arg s "$lane_status" \
                --arg ty "$task_type" --arg sp "$maint_id" --argjson imp "$imp" \
           '{project_id:$p, title:$t, description:$d, status_id:$s, task_type_id:$ty,
             sprint_id:$sp, importance:$imp, tags:["maintenance"]}')" ) || resp=""
      new_tid=$(jq -r '.data.id // empty' <<<"$resp" 2>/dev/null || true)
      if [[ -n "$new_tid" ]]; then
        created=$((created+1))
        log "  created task '$title' [fp $fp] → $lane_note"
        # Critical security patches → spark-mail (design: criticals only).
        # Dry-run never mails (guarded by the caller).
        if [[ "$kind" == "security" && "$sev" == "critical" && "${MAINT_MAIL:-1}" == "1" ]]; then
          mail_critical "$base" "$comp" "$fp"
        fi
      else
        log "  task creation failed for '$title' [$fp]"
      fi
    done < <(printf '%s\n' "${FINDINGS[@]+"${FINDINGS[@]}"}")

    # LOCA-146: stack families — the choreography of the LOCA-145 signals.
    # ONE main per family (breaking importance, Todo lane; the fingerprint is
    # the FAMILY NAME) + the per-coordinate upgrades as LINKED dependents
    # (parent_task_id set, the WAITING-ON gate line first). Dedupe rides the
    # main only: a re-scan with the main open comments on it (naming the
    # current coordinates); a Done main is closed history — the family re-files
    # fresh and the old linked set stays behind ("closes with it").
    # Partial-failure edge (the main filed, a linked POST failed): the next
    # pass sees the open main and comments — the gap stays visible there and
    # the family is never silently dropped; when the main is later re-fileed
    # (Done), the full linked set is filed again.
    while IFS='|' read -r fb seco fname fa fbB coords_raw; do
      [[ "$fb" == "$base" ]] || continue
      ffp="maint:$base:stack:$seco:$fname"
      ftitle="stack($seco): $fname $fa → $fbB migration"
      coordlist=$(format_family_coords "$coords_raw")
      matched=""
      while read -r tid tstatus tdesc; do
        [[ "$tstatus" == "$st_done" ]] && continue
        dtext=$(desc_text "$tdesc")
        if [[ "$dtext" == *"MAINT-FP: $ffp"* ]]; then matched="$tid"; break; fi
      done < <(jq -r '.data.items[]? | [.id, (.status_id // ""), (.description | tojson)] | @tsv' <<<"$existing" 2>/dev/null || true)
      if [[ -n "$matched" ]]; then
        log "  MAINT-FP re-scan — stack family [$ffp] still open (task $matched); commenting, no duplicate"
        resp=$(board_api POST "/api/v1/projects/$pid/tasks/$matched/activities/comments" \
          "$(printf 'MAINT-FP re-scan %s: stack family [%s] still open (%s). Current coordinates: %s. The existing migration task stands — no duplicate created; its linked dependents follow the lifecycle of the main and are never re-filed on their own. (agenty maintenance watcher)' "$TODAY" "$ffp" "$ftitle" "$coordlist" | blocks_from_lines \
             | jq -c --arg tid "$matched" '{content: .}')") || resp=""
        if [[ -n "$resp" ]]; then
          commented=$((commented+1))
          log "  repeat stack family — commented on task $matched [$ffp]"
        else
          log "  comment failed for stack main $matched [$ffp]"
        fi
        continue
      fi
      # File the family main — a stack migration is critical maintenance
      # (is_critical_kind's routing): breaking importance, straight to Todo.
      title="$ftitle"
      imp="$MAINT_BREAKING_IMPORTANCE"
      lane_status="$st_todo"; lane_note="Todo (breaking — stack family)"
      {
        printf '%s\n' "MAINT-FP: $ffp"
        printf 'Project: %s · ecosystem: %s · detected: %s by the agenty maintenance watcher (LOCA-146 stack choreography).\n' "$base" "$seco" "$TODAY"
        printf 'Stack family: %s — migration %s → %s. Coordinates currently held back as cross-major stack signals (LOCA-145): %s.\n' "$fname" "$fa" "$fbB" "$coordlist"
        printf 'This is ONE migration, not N independent upgrades: the per-coordinate upgrades are filed as LINKED tasks under this main (parent task). They WAIT on this task — do not start any of them until the migration plan is approved and merged; they close with this main.\n'
        printf 'Planning step required BEFORE any implementation: record the impact analysis + the migration plan + the rollback path in this task before touching code.\n'
        printf 'Approval gate: framework-level majors await operator approval of the stack-migration plan — one approval per migration. A stack family IS the framework-level class (the application framework and build stack), so this migration awaits an operator decision; majors of ordinary libraries are NOT framework-level (see the autonomy boundary below).\n'
        printf 'Plan reference: docs/PLAN-maint-autonomy-boundary.md (the LOCA-138 story plan — the autonomy boundary and this stack-choreography component).\n'
        boundary_block
        printf 'Self-contained rule (LOCA-119): this task must leave the project deployable to production at any time — never stop mid-change with the project broken. Product work always takes priority over maintenance work.\n'
        printf 'Maintenance work also covers finding and fixing bugs that do not change the project in product perspective — fix what you meet, or file it as a task in the %s sprint.\n' "$SPRINT_NAME"
      } > "$STATE/.desc-lines.$$"
      desc_json=$(blocks_from_lines < "$STATE/.desc-lines.$$")
      rm -f "$STATE/.desc-lines.$$"
      resp=$(board_api POST "/api/v1/projects/$pid/tasks" \
        "$(jq -n --arg p "$pid" --arg t "$title" --argjson d "$desc_json" --arg s "$lane_status" \
                --arg ty "$task_type" --arg sp "$maint_id" --argjson imp "$imp" \
           '{project_id:$p, title:$t, description:$d, status_id:$s, task_type_id:$ty,
             sprint_id:$sp, importance:$imp, tags:["maintenance"]}')" ) || resp=""
      mainid=$(jq -r '.data.id // empty' <<<"$resp" 2>/dev/null || true)
      if [[ -z "$mainid" ]]; then
        log "  stack main creation failed for '$ftitle' [$ffp] — linked dependents NOT filed; the family re-files next pass"
        continue
      fi
      created=$((created+1))
      log "  created stack main '$ftitle' [$ffp] → $lane_note"
      # The linked dependents — one per coordinate, sorted by coordinate for a
      # deterministic file order.
      sorted_coords=$(printf '%s' "$coords_raw" | tr ';' '\n' | sed '/^$/d' | sort)
      while IFS= read -r part; do
        [[ -n "$part" ]] || continue
        IFS=',' read -r cc ccu ccl <<<"$part"
        ltitle="deps($seco): $cc $ccu → $ccl"
        {
          printf 'WAITING ON the main task — do not start until the migration plan is approved and merged; closes with it.\n'
          printf 'Parent: %s (%s) — the family main carries the fingerprint, the migration plan and the approval gate; this dependent closes with it.\n' "$mainid" "$ftitle"
          printf 'Coordinate: %s %s → %s (newer stables are all cross-major — held as a stack signal by LOCA-145, choreographed by LOCA-146).\n' "$cc" "$ccu" "$ccl"
          boundary_block
          printf 'Self-contained rule (LOCA-119): this task must leave the project deployable to production at any time — never stop mid-change with the project broken. Product work always takes priority over maintenance work.\n'
        } > "$STATE/.desc-lines.$$"
        ldesc_json=$(blocks_from_lines < "$STATE/.desc-lines.$$")
        rm -f "$STATE/.desc-lines.$$"
        resp=$(board_api POST "/api/v1/projects/$pid/tasks" \
          "$(jq -n --arg p "$pid" --arg t "$ltitle" --argjson d "$ldesc_json" --arg s "$st_todo" \
                  --arg ty "$task_type" --arg sp "$maint_id" --argjson imp "$MAINT_BREAKING_IMPORTANCE" \
                  --arg parent "$mainid" \
           '{project_id:$p, title:$t, description:$d, status_id:$s, task_type_id:$ty,
             sprint_id:$sp, importance:$imp, parent_task_id:$parent, tags:["maintenance"]}')" ) || resp=""
        new_tid=$(jq -r '.data.id // empty' <<<"$resp" 2>/dev/null || true)
        if [[ -n "$new_tid" ]]; then
          created=$((created+1))
          log "  created linked dependent '$ltitle' under $mainid"
        else
          log "  linked dependent creation failed for '$ltitle' under $mainid — the re-scan comments on the open main (the gap stays visible there)"
        fi
      done <<<"$sorted_coords"
    done < <(printf '%s\n' "${FAM_RECORDS[@]+"${FAM_RECORDS[@]}"}")

    # Activation gate: BACKLOG (nice-to-have) tasks stay in the sprint's
    # Backlog until the product lanes are empty (no workable non-Epic task in
    # any non-completed sprint outside the maintenance sprint) — then
    # watcher-created backlog tasks move to Todo. LOCA-37: critical findings
    # are created in Todo directly and never pass through this gate; the gate
    # still only touches fingerprint-marked tasks this watcher created.
    # Unknown ≠ empty: a failed read means NO activation.
    local all_tasks product_work=0 stcat stname sprint_state ttype is_epic refreshed
    # Re-read the sprint: tasks created in THIS pass are in it now, and they
    # are exactly the ones activation may move to Todo.
    if refreshed=$(board_get "/api/v1/projects/$pid/tasks?page_size=200&sprint_id=$maint_id"); then
      existing="$refreshed"
    fi
    all_tasks=$(board_get "/api/v1/projects/$pid/tasks?page_size=200") || all_tasks=""
    if [[ -z "$all_tasks" ]]; then
      log "  $base: product-lane check failed — activation skipped (unknown ≠ empty)"
      continue
    fi
    while IFS=$'\t' read -r tid tsprint ttype tstid; do
      [[ -n "$tid" ]] || continue
      [[ "$tsprint" == "$maint_id" ]] && continue
      sprint_state=$(jq -r --arg s "$tsprint" '.data.items[]? | select(.id==$s) | .status' <<<"$sprints_json" 2>/dev/null | head -1)
      if [[ -z "$sprint_state" ]]; then product_work=1; break; fi   # unknown sprint → conservative
      [[ "$sprint_state" == "completed" ]] && continue
      is_epic=0
      # Unknown task type → conservative: count it as product work (never
      # activate into a lane we cannot classify).
      if [[ -z "$ttype" ]]; then product_work=1; break; fi
      if [[ -n "$epic_ids" ]] && grep -qx -- "$ttype" <<<"$epic_ids"; then is_epic=1; fi
      (( is_epic == 1 )) && continue
      stcat=$(jq -r --arg s "$tstid" '.data.items[]? | select(.id==$s) | .category' <<<"$statuses" 2>/dev/null | head -1)
      stname=$(jq -r --arg s "$tstid" '.data.items[]? | select(.id==$s) | .name' <<<"$statuses" 2>/dev/null | head -1)
      if [[ "$stcat" == "todo" ]]; then product_work=1; break; fi
      if [[ "$stcat" == "inprogress" ]] && ! grep -qi blocked <<<"$stname"; then product_work=1; break; fi
    done < <(jq -r '.data.items[]? | [.id, (.sprint_id // ""), (.task_type_id // ""), (.status_id // "")] | @tsv' <<<"$all_tasks" 2>/dev/null || true)

    if (( product_work == 1 )); then
      log "  $base: product lanes hold work — nice-to-have tasks stay in Backlog"
    else
      while IFS=$'\t' read -r tid tstatus tdesc; do
        [[ "$tstatus" == "$st_backlog" ]] || continue
        dtext=$(desc_text "$tdesc")
        [[ "$dtext" == *"MAINT-FP:"* ]] || continue   # ONLY watcher-created tasks
        resp=$(board_api PATCH "/api/v1/projects/$pid/tasks/$tid" \
          "$(jq -n --arg s "$st_todo" '{status_id:$s}')") || resp=""
        if [[ -n "$resp" ]]; then
          activated=$((activated+1))
          log "  activated $tid → Todo (product lanes empty)"
        else
          log "  activation PATCH failed for $tid"
        fi
      done < <(jq -r '.data.items[]? | [.id, (.status_id // ""), (.description | tojson)] | @tsv' <<<"$existing" 2>/dev/null || true)
    fi
  done
  CREATED=$created; COMMENTED=$commented; ACTIVATED=$activated
}

# --------------------------------------------------------------- scanning
# LOCA-260: add_section — record "base|eco" ONCE, in scan order. The report
# renders from the sections ACTUALLY scanned: a detected ecosystem (or the
# SAST pass) may not match any declared target line, and the old per-target
# loop would have rendered neither.
add_section() { # $1="base|eco"
  local key="$1"
  if [[ -n "${SEEN_SECTION[$key]:-}" ]]; then return 0; fi
  SEEN_SECTION[$key]=1
  SECTIONS+=("$key")
}

# LOCA-260: scan_one — one ecosystem's scan for one target, with the section
# record and the LOCA-190 context-digest refresh (moved verbatim from the
# old per-target loop; the digest is keyed by the repo top when the scan dir
# sits in one, matching the rotation watcher's project-root key).
scan_one() { # $1=dir $2=eco $3=sub $4=base
  local dir="$1" eco="$2" sub="${3:-.}" base="$4" root before after n ctx_root ctx_path top
  BASE_DIR["$base"]="$dir"
  log "  scanning $base ($eco, $sub)"
  before=${#FINDINGS[@]}
  # Normalize: a "." subdir IS the repo root (keeping "$dir/." would make
  # the scan's cwd report as "<dir>/." to anything that records it).
  if [[ -z "$sub" || "$sub" == "." ]]; then root="$dir"; else root="$dir/$sub"; fi
  CTX_GIT_ROOT="$root"
  # LOCA-190: refresh the project's context digest BEFORE the scan — the
  # CLI is TTL-gated (a fresh digest is a no-op) and its failure is never
  # fatal: the scan proceeds on whatever the digest says, and the workers
  # of filed tasks read the same file. An absent binary skips silently (no
  # digest face on this machine — no hourly noise; the harness sandboxes
  # carry none).
  if [[ "$MAINT_CONTEXT" != "off" && -x "$MAINT_AGENTY_BIN" ]]; then
    ctx_root="$root"
    if top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null) && [[ -n "$top" ]]; then
      ctx_root="$top"
    fi
    if ctx_path=$("$MAINT_AGENTY_BIN" context "$ctx_root" --path 2>/dev/null) &&
       [[ -n "$ctx_path" && -f "$ctx_path" ]]; then
      CTX_DIGESTS+=("$base|$ctx_path|$(date -r "$ctx_path" '+%F %T' 2>/dev/null || echo '?')")
    else
      log "  context digest refresh failed for $base (non-fatal)"
    fi
  fi
  case "$eco" in
    npm)    scan_npm "$root" "$base" ;;
    gradle) scan_gradle "$root" "$base" ;;
    pip)    scan_pip "$root" "$base" ;;
    go)     scan_go "$root" "$base" ;;
    rust)   # LOCA-260: detected, not covered — an honest gap in the report,
            # never a board task for a framework capability gap.
            if [[ -z "${SEEN_RUST[$base]:-}" ]]; then
              SEEN_RUST[$base]=1
              RUST_GAPS+=("$base")
            fi
            log "  $base (rust): Cargo.toml detected — no Rust scanner wired yet; coverage gap recorded in the report"
            ;;
    *)      log "  $base: unknown ecosystem '$eco' — skipped" ;;
  esac
  after=${#FINDINGS[@]}
  n=$(( after - before ))
  log "  $base ($eco): $n finding(s)"
  add_section "$base|$eco"
}

scan_all_targets() {
  local t dir eco sub base detected deco dsub key eco_list
  local -A SCANNED=() SAST_DONE=()
  for t in ${MAINT_TARGETS[@]+"${MAINT_TARGETS[@]}"}; do
    IFS='|' read -r dir eco sub <<<"$t"
    [[ -n "${dir:-}" && -n "${eco:-}" ]] || { log "malformed target entry: '$t' — skipped"; continue; }
    [[ -n "$PROJECT_FILTER" && "$dir" != "$PROJECT_FILTER" ]] && continue
    base=$(basename "$dir")
    sub="${sub:-.}"
    if [[ ! -d "$dir" ]]; then
      log "  $dir — target dir missing (skipped)"
      add_section "$base|${eco:-none}"
      continue
    fi
    # LOCA-260: board_phase resolves a finding's base back to its dir — every
    # present target declares it up front, including verified-inert dirs whose
    # SAST findings never pass through scan_one's BASE_DIR write (an unset key
    # under set -u aborts the board phase with zero tasks filed).
    BASE_DIR["$base"]="$dir"
    if [[ "$eco" == "none" || "$eco" == "auto" || -z "$eco" ]]; then
      # LOCA-260: "none" (alias "auto") is the DETECT face — the pass reads
      # the dir's CONTENTS and scans what it finds. A target is inert ONLY
      # when detection verifies it holds no ecosystem markers; the old
      # "none = never scanned" shape is gone (the agenty Go module itself
      # stopped being inert the moment Go joined the scanner).
      if ! command -v eco_detect >/dev/null 2>&1; then
        log "  $base: ecosystems library absent — detection unavailable; the target is treated as unscanned (install gap, logged — never invented coverage)"
        add_section "$base|none"
      else
        detected=$(eco_detect "$dir" 2>/dev/null) || detected=""
        if [[ -z "${detected//[$' \t\n']/}" ]]; then
          log "  $base: inert ecosystem — verified: no ecosystem markers in $dir"
          add_section "$base|none"
        else
          eco_list=$(cut -d'|' -f1 <<<"$detected" | sort -u | paste -sd, - | sed 's/,/, /g')
          log "  $base: detected ecosystems from contents: $eco_list — scanning"
          while IFS='|' read -r deco dsub; do
            [[ -n "$deco" ]] || continue
            key="$dir|$deco|${dsub:-.}"
            if [[ -n "${SCANNED[$key]:-}" ]]; then
              log "  $deco (${dsub:-.}) already scanned this pass — skipped"
              continue
            fi
            SCANNED[$key]=1
            scan_one "$dir" "$deco" "${dsub:-.}" "$base"
          done <<<"$detected"
        fi
      fi
    else
      key="$dir|$eco|$sub"
      if [[ -n "${SCANNED[$key]:-}" ]]; then
        log "  $eco (${sub}) already scanned this pass — skipped"
      else
        SCANNED[$key]=1
        scan_one "$dir" "$eco" "$sub" "$base"
      fi
    fi
    # LOCA-260: the code-level analysis runs for EVERY target dir, ecosystem
    # or not — once per dir (two target lines in one repo share the pass).
    if [[ -z "${SAST_DONE[$dir]:-}" ]]; then
      SAST_DONE[$dir]=1
      scan_sast "$dir" "$base"
      add_section "$base|code"
    fi
  done
}

# ------------------------------------------------------------------- main
# ONE resolve per run, before any engine read (status renders it too).
engine_resolve
case "$MODE" in
  status) status_mode; exit 0 ;;
esac
mkdir -p "$STATE"
if [[ -n "$ENGINE_NOTE" ]]; then log "$ENGINE_NOTE"; fi
if (( ENGINE_HARNESS )); then
  # LOCA-115 (LOCA-108's contract mirrored): under instance harness there is
  # no engine to probe — the engine-reachability evidence abstains honestly,
  # never fail-safes BUSY over a catalog endpoint the subscription machine
  # left dead. ONE line per run, naming the decision (LOCA-74/LOCA-85
  # precedent); the gate then rests on the backoff state (condition 2),
  # like a metrics-less flavor (LOCA-85).
  log "instance harness: no engine to probe — the engine-reachability gate does not apply (the agent's own subscription serves the sessions); idle gate rests on the backoff state (honest skip)"
elif [[ -z "$ENGINE_METRICS" ]]; then
  # LOCA-85: the honest skip replaces the fail-safe BUSY — ONE line per run,
  # naming the selected endpoint and why the engine evidence abstains. The
  # gate then rests on the backoff state (condition 2).
  log "endpoint $ENGINE_ID ($ENGINE_FLAVOR): no metrics surface — engine load unmeasured; idle gate rests on the backoff state (honest skip)"
fi
# LOCA-47: coverage drift is reported even when the cycle ends up skipped or
# the conf holds no targets — the warning must never be gated behind success.
coverage_report
if (( ${#MAINT_TARGETS[@]} == 0 )); then
  log "no targets configured in $CONF — nothing to do"
  exit 0
fi

# Idle gate: retry inside the bounded window, then SKIP the cycle (logged and
# mirrored — the next fire retries). Never scan while product work
# could be live.
gate_open=0
deadline=$(( $(date +%s) + MAINT_RETRY_WINDOW_MIN * 60 ))
reason=""
while :; do
  if reason=$(box_idle); then gate_open=1; break; fi
  now=$(date +%s)
  if (( MAINT_RETRY_WINDOW_MIN <= 0 || now >= deadline )); then
    log "box NOT idle — cycle skipped ($reason; retry window exhausted)"
    mkdir -p "$STATE"
    {
      printf '# agenty maintenance report — %s (%s mode)\n\n' "$(date '+%F %T')" "$MODE"
      printf 'cycle: SKIPPED — box not idle (%s)\n' "$reason"
      printf 'No scans ran and no board writes were made; the next scheduled fire retries.\n'
    } > "$REPORT"
    log "report mirrored to $REPORT"
    write_state 0 0 0 "skipped — box not idle"
    exit 0
  fi
  log "box busy ($reason) — retrying in ${MAINT_RETRY_MIN}m"
  sleep $(( MAINT_RETRY_MIN * 60 ))
done
log "box idle — scanning ${#MAINT_TARGETS[@]} target(s)"

# LOCA-141 pass lock: acquired AFTER the idle gate (the retry-window sleeps
# must never hold the lock) and held through scan + board writes to process
# exit. A second concurrent pass (hourly timer vs a manual run) BLOCKS here
# until the first finishes — it never runs beside it, so the two can no longer
# dedupe against the same stale existing set and file duplicates (the
# 2026-12-18 10:00 pile-up). fd 9 is unused everywhere else in this script.
exec 9>"$LOCK"
if ! flock -n 9; then
  log "another maintenance pass holds the lock — waiting for it to finish (serialization)"
  flock 9 || { log "could not acquire the pass lock $LOCK — exiting"; exit 1; }
fi

# LOCA-259: prepare the NVD layer for this pass — refresh the corpus from the
# watermark (keyed, paced, fail-closed). Guarded: a missing library leaves the
# layer inert and the pass green.
if command -v nvd_layer_prepare >/dev/null 2>&1; then
  nvd_layer_prepare
fi

scan_all_targets
# LOCA-146: group the stack signals into families BEFORE the report and the
# board phase — both mirror/file the families (a dry-run shows exactly the
# shape a real pass would schedule; board_phase needs FAM_RECORDS for its
# union base loop).
group_stack_families

CREATED=0; COMMENTED=0; ACTIVATED=0
report_body="$STATE/.report-body.$$"
{
  printf '# agenty maintenance report — %s (%s mode)\n\n' "$(date '+%F %T')" "$MODE"
  if [[ "$MODE" == "dry-run" ]]; then
    printf 'DRY RUN — no board writes, no mail. Findings below are what a real pass would schedule.\n\n'
  fi
  printf 'cycle: box idle, %d target(s) scanned\n\n' "${#MAINT_TARGETS[@]}"
} > "$report_body"
# LOCA-260: the report renders from the sections ACTUALLY scanned (SECTIONS,
# pushed during the scan in order) — a detected ecosystem or the SAST pass
# may not match any declared target line, and the old per-target loop would
# have rendered neither. An inert target still gets its section, with the
# verification on its face ("inert" is now a verified state, not an assumed
# one).
for s in ${SECTIONS[@]+"${SECTIONS[@]}"}; do
  IFS='|' read -r sbase seco <<<"$s"
  printf '## %s (%s)\n' "$sbase" "$seco" >> "$report_body"
  hits=$(printf '%s\n' "${FINDINGS[@]+"${FINDINGS[@]}"}" | awk -F'|' -v b="$sbase" -v e="$seco" '$1==b && $2==e' | wc -l)
  printf -- '- findings: %s\n' "$hits"
  if [[ "$seco" == "none" ]]; then
    printf -- '- inert: verified — detection ran, no ecosystem markers in this target (LOCA-260)\n'
  fi
  printf '%s\n' "${FINDINGS[@]+"${FINDINGS[@]}"}" | awk -F'|' -v b="$sbase" -v e="$seco" '$1==b && $2==e {printf "  - [%s] %s: %s → %s%s\n", $6, $3, $4, $5, ($7!="" ? " ("$7")" : "")}' >> "$report_body"
  printf '\n' >> "$report_body"
done >> "$report_body"

# LOCA-260: coverage gaps — ecosystems detected but not covered by a wired
# scanner. An honest gap in the report, never a board task (a framework
# capability gap is the framework's work, not the project's).
if (( ${#RUST_GAPS[@]} > 0 )); then
  printf '## Coverage gaps (LOCA-260)\n' >> "$report_body"
  for g in ${RUST_GAPS[@]+"${RUST_GAPS[@]}"}; do
    printf -- '- %s: rust detected (Cargo.toml) — no Rust scanner wired yet; the code-level analysis (SAST) still ran over the dir. Dependency currency / vulnerability scanning for Rust awaits a wired scanner.\n' "$g" >> "$report_body"
  done
  printf '\n' >> "$report_body"
fi

# LOCA-259: the NVD layer's state for this pass — the report never goes
# silent about it (active: corpus size + watermark, or the seeding progress
# while the first-run full-history seed runs; inactive: exactly why).
printf '## NVD vulnerability layer (LOCA-259)\n' >> "$report_body"
if (( NVD_ACTIVE )); then
  if (( NVD_SEEDING )); then
    printf -- '- corpus: %s CVE(s) — seeding in progress (%s window(s) done, newest-first full history); the watermark appears when the seed completes\n' \
      "$NVD_CORPUS_CVES" "$NVD_SEED_DONE" >> "$report_body"
  else
    printf -- '- corpus: %s CVE(s), watermark %s — refreshed this pass\n' \
      "$NVD_CORPUS_CVES" "$NVD_WATERMARK" >> "$report_body"
  fi
else
  printf -- '- inactive: %s\n' "${NVD_SKIP_NOTE:-the NVD library is absent or the layer was not prepared this pass}" >> "$report_body"
fi
printf '\n' >> "$report_body"

# LOCA-190: context lines — the digests refreshed this pass (path + build
# time), the git-bump window, and what the cross-check dropped. The operator
# can see why a coordinate produced nothing (the LOCA-121 logging discipline)
# and where each project's fresh context lives for the workers of filed tasks.
if [[ "$MAINT_CONTEXT" != "off" ]]; then
  printf '## Context (LOCA-190 — context-aware scans)\n' >> "$report_body"
  printf -- '- git-bump window: %sd; digests refreshed: %d\n' \
    "$MAINT_CONTEXT_WINDOW_DAYS" "${#CTX_DIGESTS[@]}" >> "$report_body"
  for d in ${CTX_DIGESTS[@]+"${CTX_DIGESTS[@]}"}; do
    IFS='|' read -r dbase dpath dmtime <<<"$d"
    printf -- '- %s: %s (built %s)\n' "$dbase" "$dpath" "$dmtime" >> "$report_body"
  done
  if (( ${#CTX_DROPS[@]} > 0 )); then
    printf -- '- git-bump drops:\n' >> "$report_body"
    for d in ${CTX_DROPS[@]+"${CTX_DROPS[@]}"}; do
      IFS='|' read -r dbase deco dcomp dsha <<<"$d"
      printf -- '  - %s %s/%s — bumped in %s\n' "$dbase" "$deco" "$dcomp" "$dsha" >> "$report_body"
    done
  else
    printf -- '- git-bump drops: none this pass\n' >> "$report_body"
  fi
  printf '\n' >> "$report_body"
fi

# LOCA-146: stack families — the choreography of the LOCA-145 cross-major
# signals, mirrored so the report never goes silent: every family the pass
# would schedule (one main + its linked coordinates) is named here, and a
# dry-run shows exactly that shape. (The LOCA-145 "## Stack signals" section
# is replaced: every signal now lives on inside a family.)
if (( ${#FAM_RECORDS[@]} > 0 )); then
  printf '## Stack families (LOCA-146 — cross-major coordinates choreographed)\n' >> "$report_body"
  # Top level (main flow) — no `local`; f and the read targets are assigned
  # by the loop itself before any use.
  for f in ${FAM_RECORDS[@]+"${FAM_RECORDS[@]}"}; do
    IFS='|' read -r fb seco fname fa fbB coords_raw <<<"$f"
    printf -- '- [%s] %s %s → %s migration — coordinates: %s\n' \
      "$seco" "$fname" "$fa" "$fbB" "$(format_family_coords "$coords_raw")" >> "$report_body"
  done
  printf '\n' >> "$report_body"
fi

if [[ "$MODE" == "dry-run" ]]; then
  MAINT_MAIL=0
  log "DRY RUN — no board writes"
  printf 'board: DRY RUN — %d finding(s) would be scheduled (sprint ensure + tasks + dedupe + activation skipped)\n\n' "${#FINDINGS[@]}" >> "$report_body"
else
  board_phase
  printf 'board: created %d, commented %d, activated %d\n' "$CREATED" "$COMMENTED" "$ACTIVATED" >> "$report_body"
fi

write_report "$report_body"
rm -f "$report_body"
write_state "$CREATED" "$COMMENTED" "$ACTIVATED" "pass complete"
log "pass complete — created: $CREATED, commented: $COMMENTED, activated: $ACTIVATED"