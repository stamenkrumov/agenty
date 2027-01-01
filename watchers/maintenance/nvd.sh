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
#     version-range constraints), the seed state (seed.json — the resumable
#     first-run seeding), the watermark (the lastModStartDate the next
#     incremental refresh continues from), status.json (refresh stats + last
#     error — the `agenty mcp` nvd_corpus_status tool reads the SAME file).
#     EVERY lastMod window is ≤ MAINT_NVD_CHUNK_DAYS wide: the live API 2.0
#     answers a window over 120 days with a bare HTTP 404 (measured
#     2026-12-30 against the real API, LOCA-262). The first run seeds the
#     full history (MAINT_NVD_SEED_DAYS) in NEWEST-first chunks — the recent
#     windows are the huge ones (the API's bulk re-analysis stamps recent
#     lastMods across the corpus), so the corpus turns useful for modern
#     dependencies immediately; a page-budget-capped pass persists the
#     in-progress window's page index and RESUMES there next pass (a
#     completed slice is never re-fetched). Later passes refresh
#     [watermark, now] in ascending chunks, the watermark advancing per
#     completed window. State advances ONLY on a successful, merged window
#     (fail-closed: a failed window retries next pass — unknown never means
#     "no CVEs").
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
# Per-pass page budget, spent across ALL chunks of the pass — a capped pass
# persists its in-progress window's index and resumes there (LOCA-262: the
# old per-window cap pinned the corpus to the oldest ~20k CVEs forever).
MAINT_NVD_MAX_PAGES="${MAINT_NVD_MAX_PAGES:-150}"
# Max lastMod window width. The API 2.0 rejects a window over 120 days with
# a bare 404 (empty body — measured 2026-12-30, LOCA-262); 110 keeps margin.
MAINT_NVD_CHUNK_DAYS="${MAINT_NVD_CHUNK_DAYS:-110}"
# First-run seed span — ~30 years covers all of NVD. The seed iterates in
# chunks newest-first and is resumable across passes (seed.json), so the span
# costs passes, not one long stall.
MAINT_NVD_SEED_DAYS="${MAINT_NVD_SEED_DAYS:-10950}"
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
NVD_SEEDING=0        # 1 while the first-run full-history seed is incomplete
NVD_SEED_DONE=0      # chunks (windows) completed of the seed so far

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
# Window arithmetic. EVERY chunk boundary goes through EPOCH seconds, never
# a relative-string re-parse: GNU date reads the leading "+N" of
# `date -d "$ts +110 days"` as a timezone offset and the boundary lands
# silently wrong (caught writing the M46 fixture, LOCA-262).
nvd_epoch() { date -u -d "$1" +%s 2>/dev/null; }
nvd_iso()   { date -u -d "@$1" '+%Y-%m-%dT%H:%M:%S' 2>/dev/null; }
# A state-file timestamp that is not a well-formed ISO instant counts as
# absent — the state drops and the mode restarts cleanly (the corpus is a
# cache; the API is the source).
nvd_ts_ok() { [[ "$1" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}$ ]]; }

# status.json — the refresh's observability face (the MCP nvd_corpus_status
# tool reads the same file; its reader is a lenient JSON unmarshal, so the
# seeding/seed_done fields below are additive by contract). Best-effort by
# contract: a status write that fails never fails the refresh.
nvd_status_write() { # wm pages fetched total capped last_error [seeding seed_done]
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
    --argjson seeding "${7:-0}" --argjson seed_done "${8:-0}" \
    --argjson cves "$cves" --argjson bytes "$bytes" \
    '{last_refresh: $lr, watermark: $wm, key_configured: ($ke == 1),
      pages: $pages, fetched: $fetched, total_results: $total,
      capped: ($capped == 1), last_error: $err,
      seeding: ($seeding == 1), seed_done: $seed_done,
      corpus_cves: $cves, corpus_bytes: $bytes}' \
    > "$NVD_STATE_DIR/status.json" 2>/dev/null || true
  return 0
}

# The refresh — ONE chunked pass, both modes:
#
#   * SEED (no watermark file yet): the full history (MAINT_NVD_SEED_DAYS,
#     default ~30 years ≈ all of NVD) in ≤MAINT_NVD_CHUNK_DAYS-wide windows,
#     NEWEST FIRST — the API's bulk re-analysis stamps recent lastMods across
#     the whole corpus, so the recent windows are the huge ones (measured
#     2026-12-30: ~122k results per 110 days, 323k across a year) and the
#     old windows answer in one (often empty) page each; newest-first makes
#     the corpus useful for modern dependencies immediately instead of
#     pinning it to an ancient slice forever (LOCA-262). Progress persists
#     in seed.json (the seed's fixed endpoints + the in-progress window's
#     end, page index and completed-chunk count), so a budget-capped pass
#     RESUMES the parked window at its index — a completed slice is never
#     re-fetched. The watermark appears only when the oldest window
#     completes, and it names the instant the seed began.
#
#   * INCREMENTAL (watermark exists): [watermark, now] in ASCENDING chunks —
#     a window over the chunk width (a long pass gap, a backlog of unscanned
#     days) can never be sent as one request. The watermark advances PER
#     COMPLETED CHUNK (fail-closed: unknown never means "no CVEs"), and a
#     window parked mid-chunk by the page budget persists its resume point
#     in cursor.json.
#
# The per-pass page budget (MAINT_NVD_MAX_PAGES, spent across ALL chunks of
# the pass) makes both modes progress toward full coverage across passes.
# Chunk completion is the PAGE-INDEX rule (idx × PAGE_SIZE ≥ totalResults) —
# resume-safe: a chunk straddling passes completes on its own index, never
# on a per-pass fetched counter that a resume restarts from zero.
#
# rc 0 on success (corpus merged, state persisted, status written) — a
# budget-capped pass is progress, not failure. Non-zero fail-closed (status
# carries the error; NO state advances — the failed window retries next
# pass). The merge dedupes by CVE id keeping the LAST occurrence — a
# re-published CVE refreshes in place.
nvd_refresh() { # $1=api key
  local key="$1"
  local now wm mode seed_end seed_start chunk_s chunk_e idx sd_done pages fetched
  local total_sum rc attempt plen ptotal url tmp merged corpus cap wm_final
  local seedf="$NVD_STATE_DIR/seed.json" curf="$NVD_STATE_DIR/cursor.json"
  local C=$(( MAINT_NVD_CHUNK_DAYS * 86400 )) PS="$MAINT_NVD_PAGE_SIZE"
  local seed_complete=0 seed_mode=0 chunk_done=0 cur_totaled=0 seed_out=0
  local nx ssx nox cs_s cs_e cs_i seed_valid=0 cur_valid=0 cap_note=""

  mkdir -p "$NVD_STATE_DIR" 2>/dev/null || {
    nvd_status_write "" 0 0 0 0 0 0 0 "state dir not writable: $NVD_STATE_DIR"
    return 1
  }
  now=$(date -u '+%Y-%m-%dT%H:%M:%S')
  wm=$(cat "$NVD_STATE_DIR/watermark" 2>/dev/null) || wm=""
  if [[ -n "$wm" ]] && ! nvd_ts_ok "$wm"; then
    log "  NVD: unreadable watermark — treating it as absent (the corpus re-seeds; it is a cache)"
    wm=""
  fi
  pages=0; fetched=0; total_sum=0; cap=0; sd_done=0; idx=0; wm_final=""
  NVD_SEEDING=0; NVD_SEED_DONE=0

  if [[ -n "$wm" ]]; then
    # ---------------------------------------------------- incremental mode
    mode="incr"
    if [[ -f "$seedf" ]]; then
      # A seed state beside a watermark is stale bookkeeping (a crash between
      # the watermark write and the seed-state delete): the watermark is
      # authoritative — the corpus already holds the seeded records.
      log "  NVD: stale seed state beside a watermark — dropping it"
      rm -f "$seedf"
    fi
    if [[ -f "$curf" ]]; then
      cs_s=$(jq -r '.start // empty' "$curf" 2>/dev/null) || cs_s=""
      cs_e=$(jq -r '.end // empty' "$curf" 2>/dev/null) || cs_e=""
      cs_i=$(jq -r '.idx // 0' "$curf" 2>/dev/null) || cs_i=0
      if nvd_ts_ok "$cs_s" && nvd_ts_ok "$cs_e" && [[ "$cs_i" =~ ^[0-9]+$ ]]; then
        chunk_s="$cs_s"; chunk_e="$cs_e"; idx="$cs_i"; cur_valid=1
      else
        log "  NVD: unreadable cursor state — dropping it (the window restarts from the watermark)"
        rm -f "$curf"
      fi
    fi
    if (( cur_valid == 0 )); then
      chunk_s="$wm"
      nx=$(( $(nvd_epoch "$wm") + C ))
      nox=$(nvd_epoch "$now")
      (( nx > nox )) && nx=$nox
      chunk_e=$(nvd_iso "$nx")
      idx=0
    fi
    wm_final="$wm"   # advances per completed chunk; persisted after the merge
  else
    # ---------------------------------------------------------- seed mode
    mode="seed"
    seed_mode=1
    if [[ -f "$curf" ]]; then
      # A cursor beside no watermark is stale bookkeeping — drop it.
      log "  NVD: stale cursor without a watermark — dropping it"
      rm -f "$curf"
    fi
    if [[ -f "$seedf" ]]; then
      seed_end=$(jq -r '.end // empty' "$seedf" 2>/dev/null) || seed_end=""
      seed_start=$(jq -r '.start // empty' "$seedf" 2>/dev/null) || seed_start=""
      chunk_e=$(jq -r '.chunk_end // empty' "$seedf" 2>/dev/null) || chunk_e=""
      idx=$(jq -r '.idx // 0' "$seedf" 2>/dev/null) || idx=0
      sd_done=$(jq -r '.done // 0' "$seedf" 2>/dev/null) || sd_done=0
      if nvd_ts_ok "$seed_end" && nvd_ts_ok "$seed_start" && nvd_ts_ok "$chunk_e" \
         && [[ "$idx" =~ ^[0-9]+$ && "$sd_done" =~ ^[0-9]+$ ]]; then
        # The seed's knobs are FROZEN for the seed's duration (its endpoints
        # persist) — a config change mid-seed never reshapes the running one.
        nx=$(( $(nvd_epoch "$chunk_e") - C ))
        ssx=$(nvd_epoch "$seed_start")
        (( ssx > nx )) && nx=$ssx
        chunk_s=$(nvd_iso "$nx")
        seed_valid=1
      else
        log "  NVD: unreadable seed state — dropping it (the seed restarts)"
        rm -f "$seedf"
      fi
    fi
    if (( seed_valid == 0 )); then
      seed_end="$now"
      seed_start=$(nvd_iso $(( $(nvd_epoch "$now") - MAINT_NVD_SEED_DAYS * 86400 )))
      chunk_e="$seed_end"
      nx=$(( $(nvd_epoch "$seed_end") - C ))
      ssx=$(nvd_epoch "$seed_start")
      (( ssx > nx )) && nx=$ssx
      chunk_s=$(nvd_iso "$nx")
      idx=0; sd_done=0
    fi
    wm_final=""   # the watermark appears only when the seed completes
  fi

  tmp=$(mktemp "$NVD_STATE_DIR/.corpus-page.XXXXXX") || {
    nvd_status_write "$wm" 0 0 0 0 0 "$seed_mode" "$sd_done" "temp file failed under $NVD_STATE_DIR"
    return 1
  }

  # ------------------------------------------------------------ the chunk loop
  while :; do
    chunk_done=0
    cur_totaled=0
    while :; do
      # Pacing: 50 req/30 s with a key — 700 ms between pages keeps a
      # budget-capped pass (150 pages) far inside the limit. Zero under the
      # test harness.
      if (( pages > 0 && MAINT_NVD_PACE_MS > 0 )); then
        sleep "$(awk -v m="$MAINT_NVD_PACE_MS" 'BEGIN{printf "%.3f", m/1000}')"
      fi
      url="${MAINT_NVD_BASE}?lastModStartDate=${chunk_s}&lastModEndDate=${chunk_e}&resultsPerPage=${PS}&startIndex=$(( idx * PS ))"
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
        nvd_status_write "$wm" "$pages" "$fetched" "$total_sum" "$cap" \
          "NVD API HTTP $rc after $(( attempt + 1 )) attempt(s)" "$seed_mode" "$sd_done"
        return 1
      fi
      if ! jq -e '.vulnerabilities' "$NVD_FETCH_BODY" >/dev/null 2>&1; then
        rm -f "$tmp" "$NVD_FETCH_BODY"
        nvd_status_write "$wm" "$pages" "$fetched" "$total_sum" "$cap" "malformed NVD response page" "$seed_mode" "$sd_done"
        return 1
      fi
      jq -c "$NVD_TRIM_JQ" "$NVD_FETCH_BODY" >> "$tmp" 2>/dev/null || true
      plen=$(jq -r '.vulnerabilities | length' "$NVD_FETCH_BODY" 2>/dev/null) || plen=0
      ptotal=$(jq -r '.totalResults // 0' "$NVD_FETCH_BODY" 2>/dev/null) || ptotal=0
      fetched=$(( fetched + plen ))
      pages=$(( pages + 1 ))
      idx=$(( idx + 1 ))
      # Each chunk's totalResults counts once toward the pass's observed total.
      if (( cur_totaled == 0 )); then total_sum=$(( total_sum + ptotal )); cur_totaled=1; fi
      rm -f "$NVD_FETCH_BODY"
      # The resume-safe completion rule (see the function comment).
      if (( idx * PS >= ptotal )); then chunk_done=1; break; fi
      if (( pages >= MAINT_NVD_MAX_PAGES )); then cap=1; chunk_done=2; break; fi
    done
    if (( chunk_done == 2 )); then
      break   # the budget parked the CURRENT window — it persists below
    fi
    # ---- the window [chunk_s, chunk_e] is complete ----
    if (( seed_mode )); then
      sd_done=$(( sd_done + 1 ))
      if [[ "$chunk_s" == "$seed_start" ]]; then
        # The oldest window is done — the seed is complete; the watermark
        # appears at the instant the seed began.
        wm_final="$seed_end"
        seed_complete=1
        break
      fi
      # Next (older) chunk: the completed window's start is its end.
      chunk_e="$chunk_s"
      nx=$(( $(nvd_epoch "$chunk_e") - C ))
      ssx=$(nvd_epoch "$seed_start")
      (( ssx > nx )) && nx=$ssx
      chunk_s=$(nvd_iso "$nx")
      idx=0
    else
      wm_final="$chunk_e"
      nx=$(( $(nvd_epoch "$chunk_e") + C ))
      nox=$(nvd_epoch "$now")
      if (( nx >= nox )); then
        # The window ran to "now" — the incremental refresh is complete.
        wm_final="$now"
        break
      fi
      chunk_s="$chunk_e"
      chunk_e=$(nvd_iso "$nx")
      idx=0
    fi
    if (( pages >= MAINT_NVD_MAX_PAGES )); then
      cap=1
      break   # the budget was spent AT a window boundary — nothing parked
    fi
  done

  # ---------------------------------------------------------------- the merge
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

  # ------------------------------------------------------- state persistence
  # State advances ONLY after the merge — a crash mid-pass re-fetches the
  # pass's pages (wasteful, never wrong: the same contract the single-window
  # refresh always had).
  NVD_SEED_DONE="$sd_done"
  if (( seed_mode )); then
    if (( seed_complete )); then
      # Crash-safe ordering: the watermark lands BEFORE the seed state goes —
      # a crash in between leaves both present, and the next pass resolves
      # it (watermark wins, the stale seed state drops with a note).
      printf '%s' "$wm_final" > "$NVD_STATE_DIR/watermark"
      rm -f "$seedf"
      log "  NVD seed complete — the full history is seeded; the watermark is set"
    else
      jq -n --arg end "$seed_end" --arg start "$seed_start" \
            --arg ce "$chunk_e" --argjson ix "$idx" --argjson dn "$sd_done" \
        '{end: $end, start: $start, chunk_end: $ce, idx: $ix, done: $dn}' \
        > "$seedf" 2>/dev/null || true
      NVD_SEEDING=1
    fi
  else
    printf '%s' "$wm_final" > "$NVD_STATE_DIR/watermark"
    if (( chunk_done == 2 )); then
      # The budget parked this window mid-chunk — persist its resume point.
      jq -n --arg s "$chunk_s" --arg e "$chunk_e" --argjson ix "$idx" \
        '{start: $s, end: $e, idx: $ix}' > "$curf" 2>/dev/null || true
    else
      rm -f "$curf"
    fi
  fi
  NVD_CORPUS_CVES=$(grep -c . "$corpus" 2>/dev/null || true); NVD_CORPUS_CVES=${NVD_CORPUS_CVES:-0}
  NVD_WATERMARK="$wm_final"
  # NOT ${cap:+...} — "0" is non-null and would read as capped.
  (( cap )) && cap_note=" (capped)"
  if (( NVD_SEEDING )); then
    log "  NVD seeding — $sd_done window(s) done, $pages page(s) this pass$cap_note; the watermark appears when the seed completes"
  else
    log "  NVD refresh — watermark $wm_final, $pages page(s), $fetched record(s)$cap_note"
  fi
  if (( seed_mode )) && (( ! seed_complete )); then seed_out=1; fi
  nvd_status_write "$wm_final" "$pages" "$fetched" "$total_sum" "$cap" "" "$seed_out" "$sd_done"
  return 0
}

# -------------------------------------------------------------- match core
# Which CVEs cover this artifact at this version — "id|sev|score|summary"
# lines (plus `~CVE-id vendor:product` suppression diagnostics), deduped by
# id. Pure: no findings, no board, no network. The product match is exact
# after -/_ normalization (case-insensitive — NVD's CPE dictionary writes
# commons_text, Maven writes commons-text) or the FAMILY rule — the
# normalized artifact starts with the normalized product followed by "_"
# (log4j-core matches product "log4j"). The FAMILY rule is VENDOR-GATED
# (SCRE-888, 2027-01-01): when the caller passes a Maven group, its second
# segment suggests the vendor (org.apache.commons → apache); a family hit
# whose record vendor disagrees is suppressed — emitted as a `~` diagnostic
# line for manual judgement, never filed — while an exact match always
# files. Without a group the family rule fires ungated, as before. Version
# ranges are judged with the watcher's own ver_ge (the same comparator the
# currency cross-checks use); an entry with no range stated matches only its
# exact CPE version (a wildcard or empty version never matches —
# conservative: the core reports only what it can prove). A malformed corpus
# line is skipped, never fatal.
nvd_match_coordinate() { # $1=artifact(product) $2=version [$3=Maven group — vendor hint for the family rule]
  local product_l version corpus id sev score summary cv sinc sexc enc eexc group="${3:-}"
  product_l="${1,,}"
  version="$2"
  corpus="${NVD_STATE_DIR}/corpus.ndjson"
  [[ -s "$corpus" ]] || return 0
  # Vendor gate (SCRE-888): a Maven group's second segment is its organization
  # — the vendor signal (org.apache.commons → apache, nl.martijndwars →
  # martijndwars; SCRE-793's web-push collision rides a non-enumerated TLD, so
  # ANY dotted group qualifies). No group, or one without a second segment →
  # empty hint = no gate (family fires as before); the jq projection compares
  # the hint against each record's vendor and a mismatch suppresses.
  local vh=""
  if [[ "$group" == *.* ]]; then
    vh="${group#*.}"; vh="${vh%%.*}"; vh="${vh,,}"
  fi
  local -A seen=() seen_supp=()
  # The fields ride the UNIT SEPARATOR (\x1f), never a tab: tab is IFS
  # WHITESPACE, so `IFS=$'\t' read` collapses consecutive tabs — an empty
  # range field would shift every later field (caught in M37, 2026-12-30).
  # \x1f is not whitespace: no collapsing, and NVD text never carries it.
  while IFS=$'\x1f' read -r id sev score summary cv sinc sexc enc eexc; do
    [[ -n "$id" ]] || continue
    if [[ "$id" == "~"* ]]; then
      # A suppressed family collision — the id column is the "~" marker, the
      # CVE id rides in $sev and the "vendor:product" family in $score. Same
      # range checks as a hit, then a diagnostic line for the caller to log;
      # it never rides the hit path (deduped per CVE here).
      [[ -n "${seen_supp[$sev]:-}" ]] && continue
      if [[ -n "$sinc" ]] && ! ver_ge "$version" "$sinc"; then continue; fi
      if [[ -n "$sexc" ]] && ver_ge "$sexc" "$version"; then continue; fi
      if [[ -n "$enc" ]] && ! ver_ge "$enc" "$version"; then continue; fi
      if [[ -n "$eexc" ]] && ver_ge "$version" "$eexc"; then continue; fi
      if [[ -z "$sinc$sexc$enc$eexc" ]]; then
        [[ -n "$cv" && "$cv" != "*" && "$cv" == "$version" ]] || continue
      fi
      seen_supp[$sev]=1
      printf '~%s %s\n' "$sev" "$score"
      continue
    fi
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
  done < <(jq -R -r --arg p "${product_l//-/_}" --arg vh "$vh" '
    fromjson? // empty
    | . as $cve
    | (.matches // [])[]
    | select(.vuln == true)
    | . as $m
    | (((.product // "") | ascii_downcase) | gsub("-"; "_")) as $cp
    | ((.vendor // "") | ascii_downcase) as $cv
    | select(($cp == $p) or ((($cp | length) > 0) and (($p | startswith($cp + "_")))))
    | (if ($cp == $p) or ($vh == "") or ($cv == $vh) then 0 else 1 end) as $sup
    | [ (if $sup == 1 then "~" else ($cve.id // "?") end),
        (if $sup == 1 then ($cve.id // "?") else ($cve.severity // "unknown") end),
        (if $sup == 1 then ($cv + ":" + $cp) else ($cve.score // "") end),
        (if $sup == 1 then "" else ($cve.summary // "") end),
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
    if (( NVD_SEEDING )); then
      log "NVD corpus refreshed — $NVD_CORPUS_CVES CVE(s) in corpus, seeding ($NVD_SEED_DONE window(s) done, newest-first full history)"
    else
      log "NVD corpus refreshed — $NVD_CORPUS_CVES CVE(s) in corpus, watermark $NVD_WATERMARK"
    fi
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
      (if .seeding == true
        then "corpus \(.corpus_cves // 0) CVE(s), seeding (\(.seed_done // 0) window(s) done, newest-first full history) — the watermark appears when the seed completes"
        else "corpus \(.corpus_cves // 0) CVE(s), watermark \(.watermark // "none")"
        end)
      + ", last refresh \(.last_refresh // "never")"
      + (if (.last_error // "") != "" then " — LAST ERROR: \(.last_error)" else "" end)' \
      "$NVD_STATE_DIR/status.json" 2>/dev/null || echo 'status.json unreadable')"
  else
    printf 'nvd layer: key configured — corpus never refreshed yet\n'
  fi
}