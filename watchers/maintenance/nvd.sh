#!/usr/bin/env bash
#
# nvd.sh — the NVD vulnerability library of the agenty maintenance watcher
# (LOCA-259, 2026-12-30). SOURCED, never executed: maintenance.sh sources it
# by its own directory right after the conf block; the deployed copy sits
# beside the deployed watcher (install.sh deploys both, 644 — sourced code,
# not an entry point). A missing library degrades the layer to INERT (the
# watcher guards every entry point with `command -v`), never fails a pass.
#
# What it owns (design record: watchers/maintenance/README.md §LOCA-259):
#
#   * the machine-level KEY — env NVD_API_KEY wins, else a KEY=VALUE file
#     (MAINT_NVD_KEY_FILE, default ~/.config/agenty/nvd.env, mode 600). The
#     key is the operator's credential: read at call time, never written,
#     never logged, never mailed, never echoed.
#
#   * the CORPUS — an incremental refresh of the NVD REST API 2.0 into
#     $MAINT_NVD_STATE (default ~/.local/state/agenty/nvd): corpus.ndjson
#     (one trimmed CVE per line — id, published, lastMod, severity, score,
#     summary, sourceIdentifier and the CPE match records with their
#     version-range constraints), watermark (the lastModStartDate the next
#     refresh continues from), status.json (refresh stats + last error — the
#     `agenty mcp` nvd_corpus_status tool reads the SAME file). The watermark
#     advances ONLY on a successful, uncapped refresh (fail-closed: a failed
#     or capped refresh retries the same window next pass — unknown never
#     means "no CVEs").
#
#   * the MATCH CORE — nvd_match_coordinate: pure, offline, no findings and
#     no board; it answers "which CVEs cover this artifact at this version"
#     (exact + product-family matching, CPE version ranges judged with the
#     watcher's own ver_ge — sourced beside it). The filing shape (the
#     add_finding security path) lives in maintenance.sh (nvd_check_coord).
#
# Rate limits (NVD API 2.0): 50 requests / 30 s WITH a key, 5 / 30 s without.
# The layer NEVER refreshes without a key (the skip is logged, the pass stays
# green); refreshes pace at MAINT_NVD_PACE_MS (700 ms with a key) and back off
# on 429/503 (MAINT_NVD_RETRIES × MAINT_NVD_RETRY_WAIT_S).
#
# The corpus line format is the contract BOTH consumers read (this library
# and the Go MCP tools in go/cmd/agenty/mcp_tools_nvd.go) — a change here is
# a change there; the fixtures in tests/watcher.sh (M34–M37) and the Go test
# file pin it.

# --- log fallback (standalone sourcing only) --------------------------------
# maintenance.sh defines log() AFTER this library is sourced (the library sits
# at the conf block; log lands further down) — the fallback below is
# superseded by the real one at that point. The test harness sources this
# library WITHOUT maintenance.sh (M37): the fallback keeps it self-contained.
# It writes to stderr so a sourced library never pollutes a caller's stdout.
if ! command -v log >/dev/null 2>&1; then
  log() { printf 'nvd: %s\n' "$*" >&2; }
fi

# ------------------------------------------------------------------ defaults
# Read at source time — maintenance.sh sources this AFTER the conf block, so
# the live conf's MAINT_NVD_* values win over these built-ins (the same
# precedence every other key follows: built-ins < environment < conf).
NVD_STATE_DIR="${MAINT_NVD_STATE:-$HOME/.local/state/agenty/nvd}"
NVD_WEB_BASE="${MAINT_NVD_WEB_BASE:-https://nvd.nist.gov/vuln/detail}"
MAINT_NVD_BASE="${MAINT_NVD_BASE:-https://services.nvd.nist.gov/rest/json/cves/2.0}"
MAINT_NVD_KEY_FILE="${MAINT_NVD_KEY_FILE:-$HOME/.config/agenty/nvd.env}"
MAINT_NVD_PAGE_SIZE="${MAINT_NVD_PAGE_SIZE:-2000}"     # the API's per-page max
MAINT_NVD_MAX_PAGES="${MAINT_NVD_MAX_PAGES:-10}"       # capped-refresh ceiling
MAINT_NVD_SEED_DAYS="${MAINT_NVD_SEED_DAYS:-365}"      # first-run window
MAINT_NVD_RETRIES="${MAINT_NVD_RETRIES:-2}"            # 429/503 backoff count
MAINT_NVD_RETRY_WAIT_S="${MAINT_NVD_RETRY_WAIT_S:-30}" # 429/503 backoff wait
MAINT_NVD_PACE_MS="${MAINT_NVD_PACE_MS:-700}"          # between-page pacing

# The layer's state for the pass — maintenance.sh initializes these too (a
# missing library must still leave them defined); the library assigns them on
# a successful refresh.
NVD_ACTIVE=0
NVD_SKIP_NOTE=""
NVD_CORPUS_CVES=0
NVD_WATERMARK=""

# ----------------------------------------------------------------------- key
# The machine-level key on stdout ("" when none). Env wins over the file; the
# file is a plain KEY=VALUE list (comments and blank lines ignored, the LAST
# assignment wins, surrounding quotes stripped, CRLF tolerated). The key never
# leaves this function except as the value the caller needs — it is never
# logged, echoed or written anywhere by this library.
nvd_key() {
  local k="${NVD_API_KEY:-}" line val
  if [[ -z "$k" && -f "${MAINT_NVD_KEY_FILE:-}" ]]; then
    while IFS= read -r line || [[ -n "$line" ]]; do
      line="${line%%$'\r'*}"
      [[ "$line" =~ ^[[:space:]]*NVD_API_KEY[[:space:]]*= ]] || continue
      val="${line#*=}"
      val="${val#"${val%%[![:space:]]*}"}"   # ltrim
      val="${val%"${val##*[![:space:]]}"}"   # rtrim
      val="${val#\'}"; val="${val%\'}"       # surrounding single quotes
      val="${val#\"}"; val="${val%\"}"       # surrounding double quotes
      k="$val"
    done < "$MAINT_NVD_KEY_FILE"
  fi
  printf '%s' "$k"
}

# --------------------------------------------------------------------- fetch
# One API call. The body lands in a temp file ($NVD_FETCH_BODY — the caller
# removes it); $NVD_FETCH_RC carries the HTTP code ("000" = transport
# failure). The key rides the apiKey HEADER only — never a URL parameter (a
# URL lands in every log that sees the request line).
NVD_FETCH_RC=0
NVD_FETCH_BODY=""
nvd_fetch() { # $1=key $2=url
  local key="$1" url="$2" code tmp
  tmp=$(mktemp) || { NVD_FETCH_RC="000"; NVD_FETCH_BODY=""; return 1; }
  if [[ -n "$key" ]]; then
    code=$(curl -sS -m 30 -o "$tmp" -w '%{http_code}' -H "apiKey: $key" "$url" 2>/dev/null) || code=""
  else
    code=$(curl -sS -m 30 -o "$tmp" -w '%{http_code}' "$url" 2>/dev/null) || code=""
  fi
  if [[ ! "$code" =~ ^[0-9]{3}$ ]]; then code="000"; fi
  NVD_FETCH_RC="$code"
  NVD_FETCH_BODY="$tmp"
  [[ "$code" == "200" ]]
}

# ---------------------------------------------------------------- the trim
# One NVD 2.0 response page → one NDJSON line per CVE, trimmed to the corpus
# format. Severity reads the first available metric (CVSS v3.1 → v3.0 → v2 —
# the v2 shape carries baseSeverity at the metric level, not inside cvssData);
# the score is stringified as-is (jq numbers normalize 10.0 → 10). The summary
# is pipe/newline-free (the finding format is pipe-delimited) and capped. The
# CPE match records carry vendor/product/version plus the four range bounds;
# both CPE formats are parsed (2.3 `cpe:2.3:part:vendor:product:version` and
# 2.2 `cpe:/vendor:product:version`); wildcards and empties never match.
NVD_TRIM_JQ='
.vulnerabilities[]?.cve
| {
    id: (.id // "?"),
    published: (.published // ""),
    lastMod: (.lastModified // ""),
    severity: ((.metrics.cvssMetricV31[0].cvssData.baseSeverity
              // .metrics.cvssMetricV30[0].cvssData.baseSeverity
              // .metrics.cvssMetricV2[0].baseSeverity
              // "unknown") | ascii_downcase),
    score: ((.metrics.cvssMetricV31[0].cvssData.baseScore
          // .metrics.cvssMetricV30[0].cvssData.baseScore
          // .metrics.cvssMetricV2[0].cvssData.baseScore)
          | (if . == null then "" else (tostring | sub("\\.0+$"; "")) end)),
    summary: ((((.descriptions // [])[] | select(.lang == "en") | .value)
            // ((.descriptions // [])[0].value // ""))
            | gsub("[|]"; "/") | gsub("[\n\r\t]"; " ") | .[0:300]),
    sourceIdentifier: (.sourceIdentifier // ""),
    matches: [ (.configurations // [])[]? | .nodes[]? | .cpeMatch[]?
             | select(.vulnerable == true)
             | . as $m
             | ((.criteria // "") | split(":")) as $c
             | ( if (($c[0] // "") == "cpe") and (($c[1] // "") | startswith("2."))
                   then {vendor: ($c[3] // ""), product: ($c[4] // ""), cpeVersion: ($c[5] // "")}
                 elif (($c[0] // "") == "cpe") and (($c[1] // "") | startswith("/"))
                   then {vendor: ($c[2] // ""), product: ($c[3] // ""), cpeVersion: ($c[4] // "")}
                 else empty end)
             + { startInc: ($m.versionStartIncluding // ""),
                 startExc: ($m.versionStartExcluding // ""),
                 endInc:  ($m.versionEndIncluding // ""),
                 endExc:  ($m.versionEndExcluding // ""),
                 vuln: true }
             | select(.product != "" and .product != "*") ]
  }
'

# ------------------------------------------------------------------ refresh
# status.json — the refresh's observability face (the MCP nvd_corpus_status
# tool reads the same file). Best-effort by contract: a status write that
# fails never fails the refresh.
nvd_status_write() { # wm pages fetched total capped last_error
  local corpus="$NVD_STATE_DIR/corpus.ndjson" cves=0 bytes=0 ke=0
  if [[ -f "$corpus" ]]; then
    cves=$(grep -c . "$corpus" 2>/dev/null || true); cves=${cves:-0}
    bytes=$(wc -c < "$corpus" 2>/dev/null || true); bytes=${bytes:-0}
  fi
  if [[ -n "$(nvd_key)" ]]; then ke=1; fi
  mkdir -p "$NVD_STATE_DIR" 2>/dev/null || true
  jq -n \
    --arg lr "$(date -u '+%Y-%m-%dT%H:%M:%S')" \
    --arg wm "${1:-}" \
    --argjson ke "$ke" \
    --argjson pages "${2:-0}" --argjson fetched "${3:-0}" \
    --argjson total "${4:-0}" --argjson capped "${5:-0}" \
    --arg err "${6:-}" \
    --argjson cves "$cves" --argjson bytes "$bytes" \
    '{last_refresh: $lr, watermark: $wm, key_configured: ($ke == 1),
      pages: $pages, fetched: $fetched, total_results: $total,
      capped: ($capped == 1), last_error: $err,
      corpus_cves: $cves, corpus_bytes: $bytes}' \
    > "$NVD_STATE_DIR/status.json" 2>/dev/null || true
  return 0
}

# The incremental refresh: watermark → now, pages of MAINT_NVD_PAGE_SIZE,
# capped at MAINT_NVD_MAX_PAGES. rc 0 on success (corpus merged, watermark
# advanced when uncapped, status written); non-zero fail-closed (status
# carries the error, watermark untouched). The merge dedupes by CVE id
# keeping the LAST occurrence — a re-published CVE refreshes in place.
nvd_refresh() { # $1=api key
  local key="$1"
  local wm end tmp pages fetched total capped rc attempt url corpus merged wm_new plen
  mkdir -p "$NVD_STATE_DIR" 2>/dev/null || {
    nvd_status_write "" 0 0 0 0 0 "state dir not writable: $NVD_STATE_DIR"
    return 1
  }
  end=$(date -u '+%Y-%m-%dT%H:%M:%S')
  wm=$(cat "$NVD_STATE_DIR/watermark" 2>/dev/null) || wm=""
  if [[ -z "$wm" ]]; then
    # First run: seed the window (a year of last-modified CVEs is a sane
    # starting corpus; MAINT_NVD_SEED_DAYS narrows or widens it).
    wm=$(date -u -d "-${MAINT_NVD_SEED_DAYS} days" '+%Y-%m-%dT%H:%M:%S' 2>/dev/null) || wm="$end"
  fi
  tmp=$(mktemp "$NVD_STATE_DIR/.corpus-page.XXXXXX") || {
    nvd_status_write "$wm" 0 0 0 0 0 "temp file failed under $NVD_STATE_DIR"
    return 1
  }
  pages=0; fetched=0; total=0; capped=0
  while :; do
    # Pacing: 50 req/30 s with a key — 700 ms between pages keeps a capped
    # refresh (10 pages) inside one window. Zero under the test harness.
    if (( pages > 0 && MAINT_NVD_PACE_MS > 0 )); then
      sleep "$(awk -v m="$MAINT_NVD_PACE_MS" 'BEGIN{printf "%.3f", m/1000}')"
    fi
    url="${MAINT_NVD_BASE}?lastModStartDate=${wm}&lastModEndDate=${end}&resultsPerPage=${MAINT_NVD_PAGE_SIZE}&startIndex=$(( pages * MAINT_NVD_PAGE_SIZE ))"
    attempt=0
    while :; do
      nvd_fetch "$key" "$url"
      rc=$NVD_FETCH_RC
      if (( rc == 200 )); then break; fi
      # 429/503 are the rate-limit shapes: back off and retry (bounded).
      # Everything else (404, 500, transport) fails closed at once.
      if (( (rc == 429 || rc == 503) && attempt < MAINT_NVD_RETRIES )); then
        attempt=$(( attempt + 1 ))
        if (( MAINT_NVD_RETRY_WAIT_S > 0 )); then sleep "$MAINT_NVD_RETRY_WAIT_S"; fi
        continue
      fi
      break
    done
    if (( rc != 200 )); then
      rm -f "$tmp" "$NVD_FETCH_BODY"
      nvd_status_write "$wm" "$pages" "$fetched" "$total" "$capped" \
        "NVD API HTTP $rc after $(( attempt + 1 )) attempt(s)"
      return 1
    fi
    if ! jq -e '.vulnerabilities' "$NVD_FETCH_BODY" >/dev/null 2>&1; then
      rm -f "$tmp" "$NVD_FETCH_BODY"
      nvd_status_write "$wm" "$pages" "$fetched" "$total" "$capped" "malformed NVD response page"
      return 1
    fi
    jq -c "$NVD_TRIM_JQ" "$NVD_FETCH_BODY" >> "$tmp" 2>/dev/null || true
    total=$(jq -r '.totalResults // 0' "$NVD_FETCH_BODY" 2>/dev/null) || total=0
    plen=$(jq -r '.vulnerabilities | length' "$NVD_FETCH_BODY" 2>/dev/null) || plen=0
    fetched=$(( fetched + plen ))
    pages=$(( pages + 1 ))
    rm -f "$NVD_FETCH_BODY"
    if (( fetched >= total )); then break; fi
    if (( pages >= MAINT_NVD_MAX_PAGES )); then capped=1; break; fi
  done
  corpus="$NVD_STATE_DIR/corpus.ndjson"
  merged=$(mktemp "$NVD_STATE_DIR/.corpus-merge.XXXXXX") || merged="$tmp.merged"
  if [[ -s "$corpus" ]]; then
    # -c IS the format: the corpus is NDJSON (one compact object per line —
    # every reader splits lines). Pretty-printed output would shatter each
    # CVE across lines and blind the line-based readers (caught in M35).
    if cat "$corpus" "$tmp" | jq -c -s 'map(select(type == "object" and ((.id // null) != null))) | group_by(.id) | map(last) | .[]' > "$merged" 2>/dev/null; then
      mv "$merged" "$corpus"
    else
      # The existing corpus is unreadable — the fresh page wins (honest
      # recovery: the corpus is a cache, the API is the source).
      mv "$tmp" "$corpus"
    fi
  else
    mv "$tmp" "$corpus"
  fi
  rm -f "$tmp" "$merged"
  if (( capped == 0 )); then
    wm_new="$end"
    printf '%s' "$wm_new" > "$NVD_STATE_DIR/watermark"
  else
    wm_new="$wm"
    log "  NVD refresh CAPPED at $MAINT_NVD_MAX_PAGES pages — watermark NOT advanced (the next refresh retries the same window; raise MAINT_NVD_MAX_PAGES or narrow MAINT_NVD_SEED_DAYS)"
  fi
  NVD_CORPUS_CVES=$(grep -c . "$corpus" 2>/dev/null || true); NVD_CORPUS_CVES=${NVD_CORPUS_CVES:-0}
  NVD_WATERMARK="$wm_new"
  nvd_status_write "$wm_new" "$pages" "$fetched" "$total" "$capped" ""
  return 0
}

# -------------------------------------------------------------- match core
# Which CVEs cover this artifact at this version — "id|sev|score|summary"
# lines, deduped by id. Pure: no findings, no board, no network. The product
# match is exact (case-insensitive) or the FAMILY rule — the artifact starts
# with the product followed by "-" (the NVD CPE dictionary names families:
# log4j-core matches product "log4j"). Version ranges are judged with the
# watcher's own ver_ge (the same comparator the currency cross-checks use);
# an entry with no range stated matches only its exact CPE version (a
# wildcard or empty version never matches — conservative: the core reports
# only what it can prove). A malformed corpus line is skipped, never fatal.
nvd_match_coordinate() { # $1=artifact(product) $2=version
  local product_l version corpus id sev score summary cv sinc sexc enc eexc
  product_l="${1,,}"
  version="$2"
  corpus="${NVD_STATE_DIR}/corpus.ndjson"
  [[ -s "$corpus" ]] || return 0
  local -A seen=()
  # The fields ride the UNIT SEPARATOR (\x1f), never a tab: tab is IFS
  # WHITESPACE, so `IFS=$'\t' read` collapses consecutive tabs — an empty
  # range field would shift every later field (caught in M37, 2026-12-30).
  # \x1f is not whitespace: no collapsing, and NVD text never carries it.
  while IFS=$'\x1f' read -r id sev score summary cv sinc sexc enc eexc; do
    [[ -n "$id" ]] || continue
    [[ -n "${seen[$id]:-}" ]] && continue
    # Range constraints: a version inside every stated bound is covered;
    # any bound it fails drops the match.
    if [[ -n "$sinc" ]] && ! ver_ge "$version" "$sinc"; then continue; fi
    if [[ -n "$sexc" ]] && ver_ge "$sexc" "$version"; then continue; fi
    if [[ -n "$enc" ]] && ! ver_ge "$enc" "$version"; then continue; fi
    if [[ -n "$eexc" ]] && ver_ge "$version" "$eexc"; then continue; fi
    # No range stated → the CPE's exact version carries the match.
    if [[ -z "$sinc$sexc$enc$eexc" ]]; then
      [[ -n "$cv" && "$cv" != "*" && "$cv" == "$version" ]] || continue
    fi
    seen[$id]=1
    printf '%s|%s|%s|%s\n' "$id" "$sev" "$score" "$summary"
  done < <(jq -R -r --arg p "$product_l" '
    fromjson? // empty
    | . as $cve
    | (.matches // [])[]
    | select(.vuln == true)
    | . as $m
    | ((.product // "") | ascii_downcase) as $cp
    | select(($cp == $p) or ((($cp | length) > 0) and ($p | startswith($cp + "-"))))
    | [($cve.id // "?"), ($cve.severity // "unknown"), ($cve.score // ""), ($cve.summary // ""),
       ($m.cpeVersion // ""), ($m.startInc // ""), ($m.startExc // ""),
       ($m.endInc // ""), ($m.endExc // "")]
    | join("")
  ' "$corpus" 2>/dev/null)
  return 0
}

# ------------------------------------------------------- the pass's entry
# Decides the layer's state for THIS pass (maintenance.sh calls it after the
# pass lock, before the scans): key present + refresh succeeded → NVD_ACTIVE=1
# (the gradle pass matches against the corpus); otherwise one logged skip line
# and an inert pass — the fail-closed contract (a failed refresh never files
# CVE findings: unknown ≠ empty).
nvd_layer_prepare() {
  NVD_ACTIVE=0
  NVD_SKIP_NOTE=""
  if [[ "${MAINT_NVD_ENABLED:-on}" != "on" ]]; then
    NVD_SKIP_NOTE="disabled (MAINT_NVD_ENABLED=off)"
    log "NVD layer skipped — $NVD_SKIP_NOTE"
    return 0
  fi
  local key; key=$(nvd_key)
  if [[ -z "$key" ]]; then
    NVD_SKIP_NOTE="no API key — create ~/.config/agenty/nvd.env (NVD_API_KEY=<key>, mode 600) or export NVD_API_KEY"
    log "NVD layer skipped — $NVD_SKIP_NOTE"
    return 0
  fi
  if nvd_refresh "$key"; then
    NVD_ACTIVE=1
    log "NVD corpus refreshed — $NVD_CORPUS_CVES CVE(s) in corpus, watermark $NVD_WATERMARK"
  else
    NVD_SKIP_NOTE="refresh failed (fail-closed — no CVE findings this pass; see $NVD_STATE_DIR/status.json)"
    log "NVD layer skipped — $NVD_SKIP_NOTE"
  fi
  return 0
}

# The --status face: read-only (NEVER refreshes here — the corpus and its
# status file are rendered exactly as they are).
nvd_status_line() {
  local key; key=$(nvd_key)
  if [[ -z "$key" ]]; then
    printf 'nvd layer: enabled but NO KEY — create ~/.config/agenty/nvd.env (NVD_API_KEY=<key>, mode 600) or export NVD_API_KEY\n'
    return 0
  fi
  if [[ -f "$NVD_STATE_DIR/status.json" ]]; then
    printf 'nvd layer: %s\n' "$(jq -r '
      "corpus \(.corpus_cves // 0) CVE(s), watermark \(.watermark // "none"), last refresh \(.last_refresh // "never")"
      + (if (.last_error // "") != "" then " — LAST ERROR: \(.last_error)" else "" end)' \
      "$NVD_STATE_DIR/status.json" 2>/dev/null || echo 'status.json unreadable')"
  else
    printf 'nvd layer: key configured — corpus never refreshed yet\n'
  fi
}