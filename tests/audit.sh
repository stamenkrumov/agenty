#!/usr/bin/env bash
# tests/audit.sh — LOCA-248 hermetic behavior suite for the self-audit
# findings store and its CLI (docs/PLAN-self-monitoring.md §2.2, §3):
# `agenty audit` (list grouped by severity, marks seen), `apply <id>`
# (git apply --check first, then apply, record applied), `dismiss <id>`,
# `--json` on any of them, the dim hint line under other status-rendering
# commands, and the store's own guarantees — malformed lines rejected at
# ingest with a logged reason, a failed --check recording nothing, the
# patch file left in place after a successful apply, unseen findings
# driving the hint.
#
# LOCA-249 adds the scan engine's face of the same store: `agenty audit
# scan` against a stub agent (a stub "engine" answers the vllm probe, a stub
# agent binary records what the wrapper launched it with) — findings +
# patches + one scan record into a throwaway HOME, a patch that fails
# git apply --check dropped at ingest with the reason logged, a broken
# collector visible in the record without aborting the pass, and the
# resolved endpoint/model proven to reach the agent (nothing hardcoded).
#
# LOCA-250 adds the scheduler's face of the same store: `agenty audit scan
# --timer` behind the busy-deferral idle gate (the Go mirror of
# maintenance.sh's box_idle), the bounded retry window (defer → flip the
# stub's engine load → ran), the pass lock (a manual scan REFUSES while a
# pass holds it; a timer pass folds the contention into its retry window),
# the scheduler state (scheduler.json: ran / deferred / skipped, never a
# scan record for a skipped cycle) and `agenty audit --status` (cadence,
# timer state, drift, last pass — the read-only face, fresh-HOME and
# post-run).
#
# LOCA-254 adds the healthy-box face: the first production scan's five
# findings were the collectors' own false alarms, so a fixture of a healthy
# box must come back as a clean bill from every collector — and two negative
# controls (a malformed audit.conf, a truncated prompt with body content)
# prove the fixes did not blunt the checks.
#
# Hermetic by construction: throwaway HOMEs, env -i for every run, fixture
# findings written straight into the store, a throwaway git repo with a real
# patch for the apply paths. Nothing here touches the live install, the
# running watcher, real config or real credentials.
#
# SKIPs cleanly (exit 0) when the Go toolchain or required tools are
# missing. Wired into tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE.
set -u

# Same tmux-scrub incident note as tests/watcher.sh / panel.sh: $TMUX
# inherited from a worker pane would point tmux at the REAL server.
unset TMUX

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GO_MOD="$ROOT/go"

PASS=0; FAIL=0; SKIP=0
ok()   { PASS=$((PASS+1)); printf 'ok   — %s\n' "$1"; }
bad()  { FAIL=$((FAIL+1)); printf 'FAIL — %s\n' "$1"; }
skip() { SKIP=$((SKIP+1)); printf 'SKIP — %s\n' "$1"; }
result() { printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"; }

# ------------------------------------------------------------- preflight
missing=""
for t in git python3 sed awk grep date find stat bash id seq ls mktemp; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — audit suite not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — audit suite not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-audit.XXXXXX")"
cleanup() { rm -rf "$SUITE"; }
trap cleanup EXIT

# --------------------------------------------- build the binary
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$SUITE/build.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (audit suite binary)"

# Go unit tests for the store internals (validation, ingest rejection,
# rotation, malformed-line reporting, rewrite preservation, unseen count,
# hint line, patch resolution, scan-record cap, apply-root discovery)
if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" test -count=1 -run 'Audit' ./cmd/agenty/) > "$SUITE/gotest.log" 2>&1; then
  ok "go test -run Audit green (store unit tests)"
else
  bad "go test -run Audit failed:$(sed -n '1,8p' "$SUITE/gotest.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

AG="$SUITE/agenty"

# The hermeticity guard: every CLI run carries AGENTY_AUDIT_REPO pointing at
# a path that DOES NOT exist, so a stray apply can never reach the real
# repository even if a fixture forgot to set one — env -i wipes the ambient
# value, and cwd discovery (the suite runs from the repo tree) must not
# become the apply target by accident.
# LOCA-259: every mechanics run carries an NVD API key — the deterministic
# keyless-machine check (auditNVDKeyCheck, wired into the list command)
# stays silent on a configured machine, and the keyless face is pinned by
# its own section below ("NVD key misconfiguration check") and by the Go
# unit tests (TestAuditNVDKeyCheck*). The key is a fake test string; a
# real key never rides this suite.
run_cli() { # $1=HOME — runs the CLI under env -i with a throwaway HOME
  local h="$1"; shift
  env -i HOME="$h" PATH=/usr/bin:/bin NVD_API_KEY=smoke-audit-key \
    AGENTY_AUDIT_REPO="$SUITE/no-such-repo" "$AG" "$@"
}

run_cli_repo() { # $1=HOME $2=repo root — the apply paths run against THIS tree
  local h="$1" r="$2"; shift 2
  env -i HOME="$h" PATH=/usr/bin:/bin NVD_API_KEY=smoke-audit-key \
    AGENTY_AUDIT_REPO="$r" "$AG" "$@"
}

mkfinding() { # $1=id $2=area $3=severity $4=title $5=status [$6=ts] [$7=patchfile]
  python3 - "$@" <<'PY'
import json, sys
i, area, sev, title, status = sys.argv[1:6]
ts = sys.argv[6] if len(sys.argv) > 6 else "2026-12-29T08:00:00Z"
patch = sys.argv[7] if len(sys.argv) > 7 else ""
print(json.dumps({
    "id": i, "scan_id": "scan-fixture", "ts": ts, "area": area,
    "severity": sev, "title": title, "detail": "fixture detail for " + i,
    "action": {"text": "fixture action for " + i, "patch": patch},
    "status": status,
}))
PY
}

seed_store() { # $1=HOME — writes the fixture findings.jsonl (3 valid + 1 malformed)
  local h="$1" dir
  dir="$h/.local/state/agenty/audit"
  mkdir -p "$dir"
  {
    mkfinding f-err1   config  error   "endpoint default model is gone"   new "2026-12-29T09:00:00Z"
    mkfinding f-warn1  prompts warning "prompt surface past advised length" new "2026-12-29T07:00:00Z"
    mkfinding f-info1  repo    info    "working tree carries edits"        new "2026-12-29T08:30:00Z"
    mkfinding f-err2   config  error   "newest error"                       new "2026-12-29T10:00:00Z"
    printf '{"id":"f-bad","scan_id":"scan-fixture","ts":"2026-12-29T08:00:00Z","area":"kitchen","severity":"warning","title":"bad area","detail":"","action":{"text":"","patch":""},"status":"new"}\n'
  } > "$dir/findings.jsonl"
}

# =========================================================================
echo "== list: empty store =="
# =========================================================================
H_EMPTY="$SUITE/h-empty"; mkdir -p "$H_EMPTY"
out="$(run_cli "$H_EMPTY" audit 2>&1)"; rc=$?
if [[ $rc -eq 0 ]] && grep -qi "no audit findings" <<<"$out"; then
  ok "agenty audit on an empty store exits 0 and says so"
else
  bad "empty-store list (rc=$rc): $out"
fi
if [[ ! -e "$H_EMPTY/.local/state/agenty/audit" ]]; then
  ok "listing an empty store creates nothing"
else
  bad "listing an empty store created the audit dir"
fi

# =========================================================================
echo "== list: NVD key misconfiguration check (LOCA-259) =="
# =========================================================================
# The operator revision's core requirement, pinned at the CLI face: a
# machine with NO NVD API key (env wiped by env -i, no key file in the
# throwaway HOME) carries a standing misconfiguration finding — `agenty
# audit` files it on the very run that first sees the gap, and the finding
# carries the remediation (request URL + storage location). The helpers
# above run WITH a key — the configured-key negative case (no finding, no
# store: the empty-store section pins exactly that). These are the only
# keyless runs in the suite; the unit face is pinned by TestAuditNVDKeyCheck*
# in the Go package.
run_cli_nokey() { # $1=HOME — env -i with NO NVD key source at all
  local h="$1"; shift
  env -i HOME="$h" PATH=/usr/bin:/bin AGENTY_AUDIT_REPO="$SUITE/no-such-repo" "$AG" "$@"
}
H_NVD="$SUITE/h-nvd"; mkdir -p "$H_NVD"
NVD_STORE="$H_NVD/.local/state/agenty/audit/findings.jsonl"
out="$(run_cli_nokey "$H_NVD" audit 2>&1)"; rc=$?
if [[ $rc -eq 0 ]] && grep -qi "nvd" <<<"$out" \
   && grep -q '"id":"nvd-key-missing"' "$NVD_STORE" 2>/dev/null; then
  ok "keyless machine: audit files the nvd-key-missing finding"
else
  bad "keyless audit (rc=$rc): $(printf '%s' "$out" | tail -3 | tr '\n' ';')"
fi
# Standing — the second run must not double-file the same id.
run_cli_nokey "$H_NVD" audit >/dev/null 2>&1
n="$(grep -c '"id":"nvd-key-missing"' "$NVD_STORE" 2>/dev/null || true)"
if [[ "$n" == "1" ]]; then
  ok "the standing finding does not re-file on the next run"
else
  bad "second keyless run left $n records of nvd-key-missing (want 1)"
fi
# The operator's dismissal stands — choosing to run without the layer is
# respected (no re-file while the record is dismissed).
run_cli_nokey "$H_NVD" audit dismiss nvd-key-missing >/dev/null 2>&1
run_cli_nokey "$H_NVD" audit >/dev/null 2>&1
n_dis="$(grep -c '"id":"nvd-key-missing".*"status":"dismissed"' "$NVD_STORE" 2>/dev/null || true)"
n_new="$(grep -c '"id":"nvd-key-missing".*"status":"new"' "$NVD_STORE" 2>/dev/null || true)"
if [[ "$n_dis" == "1" && "$n_new" == "0" ]]; then
  ok "a dismissal is respected (no re-file)"
else
  bad "dismissal did not stand: dismissed=$n_dis new=$n_new"
fi

# =========================================================================
echo "== list: grouping, seen marking, malformed reporting =="
# =========================================================================
H_LIST="$SUITE/h-list"; mkdir -p "$H_LIST"
seed_store "$H_LIST"
out="$(run_cli "$H_LIST" audit 2>&1)"; rc=$?
if [[ $rc -eq 0 ]]; then
  ok "agenty audit lists the fixture findings (rc=0)"
else
  bad "agenty audit failed (rc=$rc): $out"
fi
for t in "endpoint default model is gone" "prompt surface past advised length" "working tree carries edits" "newest error"; do
  grep -qF "$t" <<<"$out" || bad "listing missing finding: $t"
done
ok "all four fixture findings render"
# grouped by severity: error before warning before info; newest first within
# a group — check the ORDER of the two error findings and the group headers
err_line=$(grep -n "newest error" <<<"$out" | head -1 | cut -d: -f1)
old_line=$(grep -n "endpoint default model is gone" <<<"$out" | head -1 | cut -d: -f1)
warn_line=$(grep -n "prompt surface past advised length" <<<"$out" | head -1 | cut -d: -f1)
info_line=$(grep -n "working tree carries edits" <<<"$out" | head -1 | cut -d: -f1)
if [[ -n "$err_line" && -n "$old_line" && -n "$warn_line" && -n "$info_line" ]] \
   && (( err_line < old_line )) && (( old_line < warn_line )) && (( warn_line < info_line )); then
  ok "grouped by severity (error → warning → info), newest first within a group"
else
  bad "severity grouping / ordering wrong (lines: $err_line/$old_line/$warn_line/$info_line)"
fi
# the malformed line is reported, never silently dropped
if grep -qi "malformed" <<<"$out"; then
  ok "the malformed line is reported (never silent)"
else
  bad "malformed line not reported: $out"
fi
# all valid findings are now seen; the malformed raw line survives. The
# malformed fixture line IS valid JSON (a bad area, not a bad parse), so the
# check applies the schema the same way the store does.
if ! v="$(python3 - "$H_LIST/.local/state/agenty/audit/findings.jsonl" <<'PY' 2>&1
import json, sys
AREAS = {"prompts", "watchers", "flows", "endpoints", "config", "engine", "repo"}
seen = bad = 0
for ln in open(sys.argv[1]):
    ln = ln.strip()
    if not ln:
        continue
    try:
        f = json.loads(ln)
    except Exception:
        bad += 1
        continue
    if f.get("area") not in AREAS:
        bad += 1  # schema-malformed: not a finding
        continue
    if f.get("status") != "seen":
        sys.exit("finding %s status = %r, want seen" % (f.get("id"), f.get("status")))
    seen += 1
if seen != 4:
    sys.exit("valid findings = %d, want 4" % seen)
if bad != 1:
    sys.exit("malformed lines = %d, want 1 preserved" % bad)
PY
)"; then
  bad "seen marking / malformed preservation wrong: $v"
else
  ok "list marks findings seen and preserves the malformed line"
fi
# a second run has nothing new to mark
out2="$(run_cli "$H_LIST" audit 2>&1)"
if grep -qi "marked seen" <<<"$out2"; then
  bad "second list still reports seen-marking"
else
  ok "second list marks nothing new"
fi

# =========================================================================
echo "== list: styled static face (LOCA-258) =="
# =========================================================================
# The piped face: every finding (pending AND history) grouped worst-first,
# resolved ones badged, long text wrapped — and never the interactive
# footer, because a pipe has no keys to press.
H_STYLE="$SUITE/h-style"; mkdir -p "$H_STYLE"
ST_DIR="$H_STYLE/.local/state/agenty/audit"
mkdir -p "$ST_DIR/patches"
python3 - > "$ST_DIR/findings.jsonl" <<'PY'
import json
rows = [
    ("f-style-pending", "error",   "Endpoint default model is gone", "new",     "evidence " * 40),
    ("f-style-applied", "warning", "A resolved finding",            "applied", "short detail"),
]
for i, (fid, sev, title, status, detail) in enumerate(rows):
    print(json.dumps({"id": fid, "scan_id": "scan-fixture",
                      "ts": "2026-12-30T0%d:00:00Z" % (9 - i),
                      "area": "config", "severity": sev, "title": title,
                      "detail": detail,
                      "action": {"text": "fix the thing", "patch": ""},
                      "status": status}))
PY
out="$(run_cli "$H_STYLE" audit 2>&1)"; rc=$?
if [[ $rc -eq 0 ]]; then
  ok "styled static face runs (rc=0)"
else
  bad "styled static face (rc=$rc): $out"
fi
if grep -q "status: applied" <<<"$out"; then
  ok "history is badged in the piped face"
else
  bad "applied finding not badged: $out"
fi
if grep -q "f-style-pending" <<<"$out" && grep -q "f-style-applied" <<<"$out"; then
  ok "the piped face keeps pending AND history (a pipe has no keys)"
else
  bad "piped face lost a finding: $out"
fi
if grep -q "\[f\] fix" <<<"$out"; then
  bad "interactive footer leaked into piped output"
else
  ok "no interactive keys in piped output"
fi
# nothing overflows the wrap width (100 columns — COLUMNS is wiped by env -i)
overflow="$(awk 'length > 100' <<<"$out" | head -3)"
if [[ -z "$overflow" ]]; then
  ok "every line wraps within 100 columns"
else
  bad "lines overflow the wrap width: $overflow"
fi

# =========================================================================
echo "== list --json =="
# =========================================================================
out="$(run_cli "$H_LIST" audit --json 2>/dev/null)"
if python3 - <<PY
import json, sys
data = json.loads('''$out''')
assert isinstance(data, list) and len(data) == 4, "shape: %r" % (data,)
WANT = {"id","scan_id","ts","area","severity","title","detail","action","status"}
for f in data:
    assert set(f) == WANT, "keys %r" % (set(f) ^ WANT)
    assert set(f["action"]) == {"text","patch"}
    assert f["status"] == "seen"
PY
then
  ok "--json lists every finding with the full schema"
else
  bad "--json list shape wrong: $out"
fi
# the hint never rides --json output (stdout stays pure JSON)
if grep -q "new audit finding" <<<"$out"; then
  bad "--json output carries the hint line"
else
  ok "--json output carries no hint line"
fi

# =========================================================================
echo "== apply: success, failed check, no patch, unknown id =="
# =========================================================================
H_APPLY="$SUITE/h-apply"; REPO="$SUITE/repo"
mkdir -p "$H_APPLY" "$REPO"
git_fx() { local -a _e=(env); local _v
  for _v in GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
           GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
           GIT_PREFIX GIT_CONFIG_PARAMETERS; do _e+=(-u "$_v"); done
  "${_e[@]}" git "$@"; }
git_fx -C "$REPO" init -q 2>/dev/null || git_fx -C "$REPO" init
git_fx -C "$REPO" config user.email audit@test
git_fx -C "$REPO" config user.name audit
printf 'default=model-old\n' > "$REPO/app.conf"
git_fx -C "$REPO" add app.conf
git_fx -C "$REPO" commit -qm seed
# a real patch: model-old -> model-new, generated by git itself
sed -i 's/model-old/model-new/' "$REPO/app.conf"
git_fx -C "$REPO" diff > "$SUITE/apply.patch"
git_fx -C "$REPO" checkout -- app.conf
# a patch that can never apply: context that is not in the file
printf -- '--- a/app.conf\n+++ b/app.conf\n@@ -1 +1 @@\n-this line is not in the file\n+replacement\n' > "$SUITE/bad.patch"

AP_DIR="$H_APPLY/.local/state/agenty/audit"
mkdir -p "$AP_DIR/patches"
cp "$SUITE/apply.patch" "$AP_DIR/patches/f-apply-1.patch"
cp "$SUITE/bad.patch"   "$AP_DIR/patches/f-apply-2.patch"
{
  mkfinding f-apply-1 config error "app.conf keeps a dead default" new "2026-12-29T09:00:00Z" "patches/f-apply-1.patch"
  mkfinding f-apply-2 config error "patch that cannot apply"       new "2026-12-29T09:10:00Z" "patches/f-apply-2.patch"
  mkfinding f-nopatch config warning "informational only"          new "2026-12-29T09:20:00Z" ""
} > "$AP_DIR/findings.jsonl"

# success: --check passes, the patch applies, the finding records applied,
# the patch file is LEFT IN PLACE
out="$(run_cli_repo "$H_APPLY" "$REPO" audit apply f-apply-1 2>&1)"; rc=$?
if [[ $rc -eq 0 ]] && grep -q "model-new" "$REPO/app.conf"; then
  ok "apply runs git apply --check then applies the patch"
else
  bad "apply success path (rc=$rc): $out"
fi
st="$(python3 -c 'import json,sys
for ln in open(sys.argv[1]):
    f=json.loads(ln)
    if f["id"]=="f-apply-1": print(f["status"])' "$AP_DIR/findings.jsonl")"
if [[ "$st" == "applied" ]]; then
  ok "a successful apply records the finding applied"
else
  bad "finding status after apply = $st, want applied"
fi
if [[ -f "$AP_DIR/patches/f-apply-1.patch" ]]; then
  ok "the patch file is left in place after a successful apply"
else
  bad "the patch file vanished after apply"
fi

# failed check: nothing changes, nothing is recorded, the reason is said
before="$(cat "$REPO/app.conf")"
out="$(run_cli_repo "$H_APPLY" "$REPO" audit apply f-apply-2 2>&1)"; rc=$?
if [[ $rc -ne 0 ]]; then
  ok "apply refuses when git apply --check fails (rc=$rc)"
else
  bad "apply accepted a patch that fails --check"
fi
if [[ "$(cat "$REPO/app.conf")" == "$before" ]]; then
  ok "a failed check changes nothing"
else
  bad "a failed check touched the target file"
fi
st="$(python3 -c 'import json,sys
for ln in open(sys.argv[1]):
    f=json.loads(ln)
    if f["id"]=="f-apply-2": print(f["status"])' "$AP_DIR/findings.jsonl")"
if [[ "$st" == "new" ]]; then
  ok "a failed check records nothing (status stays new)"
else
  bad "status after failed check = $st, want new"
fi
if grep -qiE "does not apply|patch failed|--check" <<<"$out"; then
  ok "the failed check says why"
else
  bad "failed check gave no reason: $out"
fi

# no patch: refused, status untouched
out="$(run_cli "$H_APPLY" audit apply f-nopatch 2>&1)"; rc=$?
if [[ $rc -ne 0 ]] && grep -qi "no patch" <<<"$out"; then
  ok "apply refuses a finding that carries no patch"
else
  bad "apply on a patchless finding (rc=$rc): $out"
fi
# unknown id
out="$(run_cli "$H_APPLY" audit apply f-nope 2>&1)"; rc=$?
if [[ $rc -ne 0 ]]; then
  ok "apply on an unknown id exits non-zero"
else
  bad "apply accepted an unknown id"
fi
# --json on apply (success shape, after resetting the repo so --check passes)
git_fx -C "$REPO" checkout -- app.conf
out="$(run_cli_repo "$H_APPLY" "$REPO" audit apply f-apply-1 --json 2>/dev/null)"; rc=$?
if [[ $rc -eq 0 ]] && python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d["ok"] is True and d["id"]=="f-apply-1" and d["status"]=="applied"' "$out" 2>/dev/null; then
  ok "apply --json reports the applied result"
else
  bad "apply --json shape wrong (rc=$rc): $out"
fi

# =========================================================================
echo "== dismiss =="
# =========================================================================
H_DIS="$SUITE/h-dis"; mkdir -p "$H_DIS"
seed_store "$H_DIS"
out="$(run_cli "$H_DIS" audit dismiss f-warn1 2>&1)"; rc=$?
st="$(python3 -c 'import json,sys
for ln in open(sys.argv[1]):
    f=json.loads(ln)
    if f["id"]=="f-warn1": print(f["status"])' "$H_DIS/.local/state/agenty/audit/findings.jsonl")"
if [[ $rc -eq 0 && "$st" == "dismissed" ]]; then
  ok "dismiss records the finding dismissed"
else
  bad "dismiss (rc=$rc, status=$st): $out"
fi
out="$(run_cli "$H_DIS" audit dismiss f-nope --json 2>/dev/null)"; rc=$?
if [[ $rc -ne 0 ]]; then
  ok "dismiss on an unknown id exits non-zero"
else
  bad "dismiss accepted an unknown id"
fi

# =========================================================================
echo "== the hint line =="
# =========================================================================
H_HINT="$SUITE/h-hint"; mkdir -p "$H_HINT" "$SUITE/empty-scan" "$SUITE/tmux" "$SUITE/tmp"
# exactly two unseen findings — the hint's count is pinned
mkdir -p "$H_HINT/.local/state/agenty/audit"
{
  mkfinding h-1 config error "first unseen finding" new "2026-12-29T09:00:00Z"
  mkfinding h-2 config error "second unseen finding" new "2026-12-29T09:10:00Z"
} > "$H_HINT/.local/state/agenty/audit/findings.jsonl"
run_watch_status() { # $1=HOME
  env -i HOME="$1" PATH=/usr/bin:/bin TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    WATCH_SCAN_DIRS="$SUITE/empty-scan" AGENTY_VLLM_URL="http://127.0.0.1:9" \
    "$AG" watch --status
}
out="$(run_watch_status "$H_HINT" 2>&1)"
if tail -n 3 <<<"$out" | grep -q "2 new audit findings — agenty audit"; then
  ok "watch --status ends with the dim hint while findings are unseen"
else
  bad "hint line missing/wrong under watch --status: $(tail -n 2 <<<"$out")"
fi
# the hint never rides `agenty audit` itself
out="$(run_cli "$H_HINT" audit 2>&1)"
if grep -q "new audit findings —" <<<"$out"; then
  bad "agenty audit itself carries the hint line"
else
  ok "agenty audit itself never carries the hint"
fi
# listing marks seen — the hint is gone afterwards
run_cli "$H_HINT" audit >/dev/null 2>&1
out="$(run_watch_status "$H_HINT" 2>&1)"
if grep -q "new audit findings" <<<"$out"; then
  bad "hint still rides watch --status after the findings were seen"
else
  ok "the hint disappears once findings are seen"
fi
# no store at all: no hint, no crash. The grep pins the hint's exact shape —
# the suite's own temp paths contain the word "audit", so a bare grep would
# false-positive on them.
H_NOSTORE="$SUITE/h-nostore"; mkdir -p "$H_NOSTORE"
out="$(run_watch_status "$H_NOSTORE" 2>&1)"
if ! grep -q "new audit findings" <<<"$out"; then
  ok "watch --status without an audit store carries no hint"
else
  bad "hint appeared without an audit store"
fi

# =========================================================================
echo "== usage =="
# =========================================================================
out="$(run_cli "$H_EMPTY" audit --help 2>&1)"; rc=$?
if [[ $rc -eq 0 ]] && grep -q "apply" <<<"$out" && grep -q "dismiss" <<<"$out"; then
  ok "agenty audit --help documents the subcommands"
else
  bad "audit help (rc=$rc): $out"
fi
out="$(run_cli "$H_EMPTY" audit bogus-sub 2>&1)"; rc=$?
if [[ $rc -ne 0 ]]; then
  ok "an unknown subcommand exits non-zero"
else
  bad "unknown subcommand accepted"
fi
if grep -q "audit scan" <<<"$(run_cli "$H_EMPTY" audit --help 2>&1)"; then
  ok "agenty audit --help documents the scan subcommand"
else
  bad "audit help does not document scan"
fi

# =========================================================================
echo "== scan: stub-agent one-shot pass (LOCA-249 acceptance a–d) =="
# =========================================================================
# The scan's shape is pinned here end to end, hermetically: a throwaway HOME,
# a throwaway git repository as the apply target (with a DELIBERATELY BROKEN
# script so the scripts-syntax collector fails visibly without aborting the
# pass), a stub "engine" answering the vllm probe, and a stub agent binary
# recording what the framework's wrapper actually launched it with. The stub
# agent returns two fixture findings — one with a patch that applies, one with
# a patch that cannot — so the ingest's re-verification is exercised in the
# same run. Nothing here touches the live install, the running watcher, real
# config or real credentials.
H_SCAN="$SUITE/h-scan"; REPO_SCAN="$SUITE/repo-scan"
mkdir -p "$H_SCAN" "$REPO_SCAN/bin"
git_fx -C "$REPO_SCAN" init -q 2>/dev/null || git_fx -C "$REPO_SCAN" init
git_fx -C "$REPO_SCAN" config user.email audit@test
git_fx -C "$REPO_SCAN" config user.name audit
printf 'line-one\nline-two\n' > "$REPO_SCAN/README.md"
# the deliberately broken script — a genuinely unparsable file (an unterminated
# quote), so bash -n must fail on it. (`if [ ; then` would PARSE — `[` is just a
# command name at parse time; that is not a syntax error.)
printf '#!/usr/bin/env bash\necho "never closed\n' > "$REPO_SCAN/bin/agenty"
chmod +x "$REPO_SCAN/bin/agenty"
git_fx -C "$REPO_SCAN" add -A
git_fx -C "$REPO_SCAN" commit -qm seed

# --- the stub engine: the vllm flavor probes GET /v1/models; 200 = reachable
STUB_PORT="$(python3 -c 'import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()')"
python3 - "$STUB_PORT" "$SUITE/stub-load.txt" > "$SUITE/stub-server.log" 2>&1 <<'PY' &
import http.server, json, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/v1/models":
            body = json.dumps({"object": "list",
                               "data": [{"id": "stub-model-1", "object": "model"}]}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        elif self.path == "/metrics":
            # LOCA-250: the scheduler's idle gate reads engine load from
            # here. The load file is read per request — the scenarios flip
            # it live; missing or unreadable reads as idle ("0 0"), the stub
            # never invents load. The LOCA-249 passes never request it.
            try:
                with open(sys.argv[2]) as f:
                    parts = f.read().split()
            except OSError:
                parts = []
            r = parts[0] if len(parts) > 0 else "0"
            w = parts[1] if len(parts) > 1 else "0"
            body = ("# HELP vllm:num_requests_running gauge\n"
                    "# TYPE vllm:num_requests_running gauge\n"
                    "vllm:num_requests_running %s\n"
                    "# HELP vllm:num_requests_waiting gauge\n"
                    "# TYPE vllm:num_requests_waiting gauge\n"
                    "vllm:num_requests_waiting %s\n" % (r, w)).encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; version=0.0.4")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        else:
            self.send_response(404)
            self.send_header("Content-Length", "0")
            self.end_headers()
    def log_message(self, *a):
        pass
http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
STUB_SRV=$!
# wait for the listener without sleeping on an unguarded tool
if ! python3 - "$STUB_PORT" <<'PY'
import socket, sys, time
port = int(sys.argv[1])
deadline = time.time() + 10
while time.time() < deadline:
    try:
        s = socket.create_connection(("127.0.0.1", port), timeout=0.5)
        s.close()
        sys.exit(0)
    except OSError:
        time.sleep(0.2)
sys.exit(1)
PY
then
  bad "stub engine did not come up: $(cat "$SUITE/stub-server.log" 2>/dev/null)"
fi

# the seeded registry — the scan (and the wrapper it spawns) must resolve
# THIS endpoint and THIS model pin; a hardcoded model or URL fails below.
# Every scan HOME gets its own seed (env -i wipes everything between runs).
seed_scan_home() { # $1=HOME
  mkdir -p "$1/.config/agenty"
  printf '{"instance":"endpoint","candidates":["stub"],"selected":"stub","endpoints":{"stub":{"name":"stub engine","flavor":"vllm","base_url":"http://127.0.0.1:%s","api_key_env":"","model":"stub-model-1"}}}' \
    "$STUB_PORT" > "$1/.config/agenty/endpoints.json"
}
seed_scan_home "$H_SCAN"

# --- the stub agent: records argv + exported env + cwd, prints the fixture
mkdir -p "$SUITE/stubbin"
cat > "$SUITE/stubbin/claude" <<EOF
#!/usr/bin/env bash
# The stub agent (LOCA-249). The paths below are absolute, baked at creation —
# the run itself is env -i hermetic, so nothing else can reach it.
{
  printf 'ARGV:'; printf ' %q' "\$@"; printf '\n'
  env | sort
  printf 'CWD:%s\n' "\$(pwd)"
} > "$SUITE/stub-agent-record.txt"
exec cat "$SUITE/stub-agent-output.json"
EOF
chmod +x "$SUITE/stubbin/claude"

# the fixture findings: a good patch (real context, applies) and a bad one
# (context that is not in the file — git apply --check must fail on it)
cat > "$SUITE/stub-agent-output.json" <<'EOF'
[
  {"id":"stub-good","area":"repo","severity":"info",
   "title":"README carries a draft line","detail":"line-two is a draft placeholder",
   "action":{"text":"replace the draft line",
             "patch":"--- a/README.md\n+++ b/README.md\n@@ -1,2 +1,2 @@\n line-one\n-line-two\n+line-two-final\n"}},
  {"id":"stub-bad","area":"repo","severity":"warning",
   "title":"a patch that cannot apply","detail":"the context is wrong on purpose",
   "action":{"text":"this patch must be dropped at ingest",
             "patch":"--- a/README.md\n+++ b/README.md\n@@ -1,2 +1,2 @@\n not-in-the-file\n-line-two\n+line-two-final\n"}}
]
EOF

run_scan() { # $1=HOME [$2=repo root — defaults to the LOCA-249 scan fixture repo]
  local h="$1" r="${2:-$REPO_SCAN}"
  env -i HOME="$h" PATH="$SUITE/stubbin:/usr/bin:/bin" \
    AGENTY_AUDIT_REPO="$r" AGENTY_BIN="$AG" \
    AGENTY_AUDIT_SCAN_PROMPT="$ROOT/templates/audit/scan-prompt.md" \
    AGENTY_AUDIT_SCAN_TIMEOUT=60 \
    "$AG" audit scan 2>&1
}

out="$(run_scan "$H_SCAN")"; rc=$?
SCAN_DIR="$H_SCAN/.local/state/agenty/audit"
if [[ $rc -eq 0 ]]; then
  ok "scan exits 0 when the agent half ran and its output parsed"
else
  bad "stub scan (rc=$rc): $(tail -c 400 <<<"$out")"
fi

# --- acceptance b: the bad patch is dropped, the finding kept without the
# patch, the reason logged — and the dropped patch file is gone (no orphan)
if ! v="$(python3 - "$SCAN_DIR" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
lines = [ln for ln in open(os.path.join(store, "findings.jsonl")).read().splitlines() if ln.strip()]
fs = [json.loads(ln) for ln in lines]
byid = {f["id"]: f for f in fs}
assert len(fs) == 2, "findings = %d, want 2 (one good patch, one bad)" % len(fs)
g, b = byid["stub-good"], byid["stub-bad"]
assert g["action"]["patch"] == "patches/stub-good.patch", "good patch ref wrong: %r" % g["action"]
assert g["status"] == "new" and g["scan_id"].startswith("scan-"), "good finding fields wrong"
assert b["action"]["patch"] == "", "bad patch kept: %r" % b["action"]
assert "dropped" in b["action"]["text"].lower(), "drop reason missing from the finding: %r" % b["action"]["text"]
files = sorted(os.listdir(os.path.join(store, "patches")))
assert files == ["stub-good.patch"], "patches dir = %r — the dropped patch must leave no orphan" % files
PY
)"; then
  bad "ingest verification wrong: $v"
else
  ok "the good patch is stored and referenced; the bad one is dropped with no orphan file"
  ok "the dropped finding is kept WITHOUT its patch action and says why"
fi

# --- the scan record: counts, resolved endpoint/model, collector failure
# visible (acceptance c), the drop logged with its reason (acceptance b)
REC="$(ls "$SCAN_DIR/scans/" 2>/dev/null | head -1)"
if [[ -n "$REC" ]] && ! v="$(python3 - "$SCAN_DIR/scans/$REC" "$STUB_PORT" <<'PY' 2>&1
import json, sys
r = json.load(open(sys.argv[1]))
port = sys.argv[2]
ar = r["agent_run"]
assert ar["ran"] is True and ar["ok"] is True, "agent run record wrong: %r" % ar
c = r["counts"]
assert (c["findings_returned"], c["findings_stored"], c["patches_kept"],
        c["patches_dropped"], c["findings_rejected"]) == (2, 2, 1, 1, 0), "counts wrong: %r" % c
assert r["model"] == "stub-model-1", "model wrong (hardcoded?): %r" % r["model"]
assert r["endpoint_id"] == "stub" and r["endpoint_source"] == "registry", "endpoint identity wrong: %r" % (r["endpoint_id"], r["endpoint_source"])
assert r["endpoint"] == "http://127.0.0.1:%s" % port, "endpoint URL wrong: %r" % r["endpoint"]
assert r["agent"] == "claude-code" and r["agent_binary"] == "claude", "agent identity wrong: %r" % (r["agent"], r["agent_binary"])
assert len(r["dropped"]) == 1 and r["dropped"][0]["id"] == "stub-bad" and r["dropped"][0]["reason"], "drop not logged: %r" % r["dropped"]
syn = [blk for blk in r["collectors"] if blk["name"] == "scripts-syntax"]
assert syn and syn[0]["ok"] is False, "the broken collector is not visible in the record: %r" % (syn,)
assert any("FAIL bash -n bin/agenty" in i for i in syn[0].get("items", [])), "broken script not named: %r" % syn[0]
assert "scratch" in r.get("scratch", ""), "scratch not recorded: %r" % r.get("scratch")
PY
)"; then
  bad "scan record wrong: $v"
else
  ok "the scan record carries counts, the resolved endpoint/model and the drop reason"
  ok "the broken collector's failure is visible in the record — the pass completed anyway (acceptance c)"
fi

# --- acceptance d: what the stub agent actually received — the resolved
# endpoint and model pin through the adapter's env roles, the brief rendered
# (placeholders substituted, evidence included), and it ran in the scratch
if ! v="$(python3 - "$SUITE/stub-agent-record.txt" "$STUB_PORT" "$H_SCAN" <<'PY' 2>&1
import re, sys
rec_path, port, home = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(rec_path).read().splitlines()
env = {}
for ln in lines:
    m = re.match(r"^([A-Za-z_][A-Za-z0-9_]*)=(.*)$", ln)
    if m:
        env[m.group(1)] = m.group(2)
argv = lines[0]
assert env.get("ANTHROPIC_BASE_URL") == "http://127.0.0.1:%s" % port, \
    "base URL wrong (hardcoded?): %r" % env.get("ANTHROPIC_BASE_URL")
assert env.get("ANTHROPIC_MODEL") == "stub-model-1", \
    "model wrong (hardcoded?): %r" % env.get("ANTHROPIC_MODEL")
assert env.get("LC_WORKER") == "1", "the run is not marked automated: %r" % env.get("LC_WORKER")
assert env.get("AGENTY_MCP") == "off", "MCP gate not skipped: %r" % env.get("AGENTY_MCP")
assert " -p " in argv or argv.endswith(" -p"), "headless -p mode missing from argv"
assert "agenty self-audit" in argv, "the brief did not reach the agent"
for ph in ("{{EVIDENCE}}", "{{SCAN_ID}}", "{{SCRATCH}}"):
    assert ph not in argv, "placeholder %s was not substituted" % ph
assert "scripts-syntax" in argv, "the evidence never reached the brief"
cwd = next(l for l in lines if l.startswith("CWD:"))[4:]
assert cwd.startswith(home + "/.local/state/agenty/audit/scratch/"), "the agent did not run in the scratch copy: %r" % cwd
PY
)"; then
  bad "the launched agent saw the wrong world: $v"
else
  ok "the agent was launched with the resolved endpoint, the model pin and the rendered brief (acceptance d)"
  ok "the agent ran inside the scratch copy"
fi

# --- acceptance a: the scratch copy is gone, the apply target untouched, and
# the throwaway HOME holds nothing but the scan's own store
if find "$H_SCAN/.local/state/agenty/scratch" -mindepth 1 -type d 2>/dev/null | grep -q .; then
  bad "the scratch copy survived the pass"
else
  ok "the scratch copy is removed when the pass ends"
fi
if [[ "$(cat "$REPO_SCAN/README.md")" == "line-one
line-two" ]]; then
  ok "the scan never modified the apply target — ingest only verifies (git apply --check)"
else
  bad "the scan modified the repository"
fi
# LOCA-250: the manual pass is a scheduled pass now — it takes the pass lock
# and records the outcome in scheduler.json, so both are expected store
# residents (the allowlist predates the scheduler).
unexpected="$(cd "$H_SCAN" && find . -type f | sed 's|^\./||' \
  | grep -vE '^\.config/agenty/endpoints\.json$|^\.local/state/agenty/audit/(findings\.jsonl|scheduler\.json|\.pass\.lock|patches/[^/]+\.patch|scans/[^/]+\.json)$' || true)"
if [[ -z "$unexpected" ]]; then
  ok "the pass touched nothing outside its own store (acceptance a)"
else
  bad "the scan touched unexpected files: $unexpected"
fi

# --- zero findings is a clean bill, not a failure
H_SCAN2="$SUITE/h-scan-empty"; mkdir -p "$H_SCAN2"
seed_scan_home "$H_SCAN2"
printf '[]\n' > "$SUITE/stub-agent-output.json"
out2="$(run_scan "$H_SCAN2")"; rc2=$?
REC2="$(ls "$H_SCAN2/.local/state/agenty/audit/scans/" 2>/dev/null | head -1)"
if [[ $rc2 -ne 0 || -z "$REC2" ]]; then
  bad "empty-array scan (rc=$rc2, rec=$REC2): $(tail -c 300 <<<"$out2")"
elif ! v="$(python3 - "$H_SCAN2/.local/state/agenty/audit" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
r = json.load(open(os.path.join(store, "scans", sorted(os.listdir(os.path.join(store, "scans")))[-1])))
c = r["counts"]
assert c["findings_returned"] == 0 and c["findings_stored"] == 0 and c["patches_kept"] == 0, c
assert r["agent_run"]["ok"] is True, "the empty array must still be a completed run"
p = os.path.join(store, "findings.jsonl")
if os.path.exists(p):
    assert not [ln for ln in open(p).read().splitlines() if ln.strip()], "an empty array wrote findings"
PY
)"; then
  bad "empty-array record wrong: $v"
else
  ok "an empty findings array is a clean bill: exit 0, record written, no findings"
fi

# --- unparseable agent output: the pass fails honestly and the record says why
H_SCAN3="$SUITE/h-scan-unparsed"; mkdir -p "$H_SCAN3"
seed_scan_home "$H_SCAN3"
printf 'Sorry, I cannot produce findings right now.\n' > "$SUITE/stub-agent-output.json"
out3="$(run_scan "$H_SCAN3")"; rc3=$?
REC3="$(ls "$H_SCAN3/.local/state/agenty/audit/scans/" 2>/dev/null | head -1)"
if [[ $rc3 -ne 1 || -z "$REC3" ]]; then
  bad "unparsed-output scan (rc=$rc3, rec=$REC3): $(tail -c 300 <<<"$out3")"
elif ! v="$(python3 - "$H_SCAN3/.local/state/agenty/audit" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
r = json.load(open(os.path.join(store, "scans", sorted(os.listdir(os.path.join(store, "scans")))[-1])))
ar = r["agent_run"]
assert ar["ran"] is True and ar["ok"] is False, "the failed parse must be recorded: %r" % ar
assert "json array" in ar.get("reason", "").lower(), "the reason must name the problem: %r" % ar.get("reason")
assert r["counts"]["findings_stored"] == 0, r["counts"]
p = os.path.join(store, "findings.jsonl")
if os.path.exists(p):
    assert not [ln for ln in open(p).read().splitlines() if ln.strip()], "unparsed output wrote findings"
PY
)"; then
  bad "unparsed-output record wrong: $v"
else
  ok "unparseable agent output exits 1 and the record says why"
fi

# =========================================================================
echo "== healthy box: the five collectors produce zero false findings (LOCA-254) =="
# =========================================================================
# The first production scan (LOCA-252 verification) stored five findings that
# were ALL the collectors' own false alarms on a healthy machine. This section
# pins the fix hermetically: a fixture of a healthy box — a clean git repo with
# VERSION == CHANGELOG, the watcher lock at the state root (where main.go's
# LockFile and watch.sh's LOCK_FILE actually write it), the five conf files
# including maintenance.conf's documented multi-line MAINT_TARGETS array, and
# the two intentionally minimal frontmatter-only catalog templates — must come
# back as a clean bill from every collector. Two negative controls prove the
# fixes did not blunt the checks: a malformed audit.conf is still caught (it
# joined the checked list with LOCA-250), and a truncated prompt WITH body
# content is still SUSPECT (the size floor keeps its truncation-catching power).
H_HEALTHY="$SUITE/h-healthy"; REPO_HEALTHY="$SUITE/repo-healthy"
mkdir -p "$REPO_HEALTHY" \
         "$H_HEALTHY/.config/agenty" "$H_HEALTHY/.local/state/agenty/audit" \
         "$H_HEALTHY/.local/share/agenty/workflows" "$H_HEALTHY/.local/share/agenty/skills"
git_fx -C "$REPO_HEALTHY" init -q 2>/dev/null || git_fx -C "$REPO_HEALTHY" init
git_fx -C "$REPO_HEALTHY" config user.email audit@test
git_fx -C "$REPO_HEALTHY" config user.name audit
# the repo's script inventory — valid bash, so scripts-syntax passes
for s in bin/agenty bin/mcp-doctor bin/collect-tool-catalog \
         watchers/task-rotation/watch.sh watchers/maintenance/maintenance.sh \
         install.sh uninstall.sh; do
  mkdir -p "$REPO_HEALTHY/$(dirname "$s")"
  printf '#!/usr/bin/env bash\n# fixture: %s\ntrue\n' "$s" > "$REPO_HEALTHY/$s"
  chmod +x "$REPO_HEALTHY/$s"
done
# version agreement — the repo-git collector's own comparison
printf '1.2.3\n' > "$REPO_HEALTHY/VERSION"
printf '# Changelog\n\n## 1.2.3 — fixture release\n\n- a healthy box\n' > "$REPO_HEALTHY/CHANGELOG.md"
# the prompt surfaces: the two frozen anchors carry real prose; the two catalog
# templates are the shipped minimal shape — frontmatter only, under the floor
mkdir -p "$REPO_HEALTHY/templates/workflows" "$REPO_HEALTHY/templates/skills" \
         "$REPO_HEALTHY/templates/workers" "$REPO_HEALTHY/templates/audit"
{ for i in 1 2 3 4 5 6 7 8 9 10; do
    echo "anchor line $i — the prompt carries real prose above the size floor"
  done; } > "$REPO_HEALTHY/templates/prompt-continue.md"
cp "$REPO_HEALTHY/templates/prompt-continue.md" "$REPO_HEALTHY/templates/prompt-pull.md"
cat > "$REPO_HEALTHY/templates/workflows/single.md" <<'EOF'
---
name: single
description: Interactive single session — opt-in injection, empty base body on purpose
---
EOF
cat > "$REPO_HEALTHY/templates/workers/task-rotation.md" <<'EOF'
---
display-name: Task-rotation worker
workflows:
  - pull: worker
  - resume: worker-resume
---
EOF
git_fx -C "$REPO_HEALTHY" add -A
git_fx -C "$REPO_HEALTHY" commit -qm healthy-fixture
# the watcher's log and lock AT THE STATE ROOT — the false alarm checked
# watch/watch.lock.gen2, a path nothing writes (LOCA-254 finding 2)
: > "$H_HEALTHY/.local/state/agenty/watch.log"
: > "$H_HEALTHY/.local/state/agenty/watch.lock.gen2"
# the five conf files, healthy: KEY=VALUE plus maintenance.conf's documented
# multi-line bash array (finding 3) and audit.conf (finding 4)
seed_scan_home "$H_HEALTHY"
printf 'WATCH_INTERVAL_SEC=30\n' > "$H_HEALTHY/.config/agenty/watch.conf"
cat > "$H_HEALTHY/.config/agenty/maintenance.conf" <<'EOF'
# maintenance.conf — one line per (repo, ecosystem): "<dir>|<ecosystem>|<subdir>"
MAINT_TARGETS=(
  "$HOME/work/alpha|gradle|."
  "$HOME/work/alpha|npm|frontend/alpha"
  "$HOME/work/beta|none|."
  # a comment inside the array — bash ignores it, the parser must too
  "$HOME/work/gamma|pip|."
)
MAINT_DRY_RUN=false
EOF
printf 'NOTIFY_ENABLED=true\n' > "$H_HEALTHY/.config/agenty/notify.conf"
printf 'PANEL_PORT=8421\n' > "$H_HEALTHY/.config/agenty/panel.conf"
printf 'AUDIT_ON_CALENDAR=true\nAUDIT_IDLE_GATE_MIN=10\n' > "$H_HEALTHY/.config/agenty/audit.conf"
printf '{}\n' > "$H_HEALTHY/.config/agenty/mcp-keep.json"

# --- the healthy run: a clean bill from every collector
printf '[]\n' > "$SUITE/stub-agent-output.json"
out="$(run_scan "$H_HEALTHY" "$REPO_HEALTHY")"; rc=$?
if [[ $rc -ne 0 || -z "$(ls "$H_HEALTHY/.local/state/agenty/audit/scans/" 2>/dev/null | head -1)" ]]; then
  bad "healthy-box scan (rc=$rc): $(tail -c 300 <<<"$out")"
elif ! v="$(python3 - "$H_HEALTHY/.local/state/agenty/audit" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
r = json.load(open(os.path.join(store, "scans", sorted(os.listdir(os.path.join(store, "scans")))[-1])))
blocks = {b["name"]: b for b in r["collectors"]}
for name, b in blocks.items():
    assert b["ok"] is True, "block %s is not ok on a healthy box: %r" % (name, b)
g = blocks["repo-git"]
assert any("working tree clean" in i for i in g.get("items", [])), "the clean tree is not reported: %r" % g
assert any("version agreement" in i and "1.2.3" in i for i in g.get("items", [])), "version agreement missing: %r" % g
s = blocks["state-dir"]
assert not any("MISSING" in i and "watch.lock.gen2" in i for i in s.get("items", [])), "the root-level lock reads as missing: %r" % s
c = blocks["config-parses"]
assert not any(i.startswith("FAIL") for i in c.get("items", [])), "the healthy confs (incl. the bash array) were flagged: %r" % c
p = blocks["prompt-surfaces"]
assert not any("SUSPECT" in i for i in p.get("items", [])), "the frontmatter-only templates were flagged: %r" % p
PY
)"; then
  bad "healthy-box evidence wrong: $v"
else
  ok "a healthy box is a clean bill: every collector ok (repo-git verdict, root-level lock, bash array, minimal templates)"
fi

# --- negative control A: audit.conf IS checked — a malformed line is caught
# (before LOCA-254 the collector never looked at audit.conf at all)
printf 'AUDIT_ON_CALENDAR=true\nthis line is not an assignment\n' > "$H_HEALTHY/.config/agenty/audit.conf"
out="$(run_scan "$H_HEALTHY" "$REPO_HEALTHY")"
if ! v="$(python3 - "$H_HEALTHY/.local/state/agenty/audit" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
r = json.load(open(os.path.join(store, "scans", sorted(os.listdir(os.path.join(store, "scans")))[-1])))
c = [b for b in r["collectors"] if b["name"] == "config-parses"][0]
assert c["ok"] is False, "a malformed audit.conf did not fail the config block: %r" % c
assert any("audit.conf" in i and i.startswith("FAIL") for i in c.get("items", [])), "the failure does not name audit.conf: %r" % c
PY
)"; then
  bad "audit.conf coverage control wrong: $v"
else
  ok "audit.conf is checked: a malformed line fails the config block naming the file (LOCA-254 finding 4)"
fi
printf 'AUDIT_ON_CALENDAR=true\nAUDIT_IDLE_GATE_MIN=10\n' > "$H_HEALTHY/.config/agenty/audit.conf"

# --- negative control B: the size floor keeps its power — a surface WITH body
# content under the floor is still SUSPECT (the exemption is frontmatter-only
# catalog data, not chopped prose)
cat > "$REPO_HEALTHY/templates/workflows/truncated.md" <<'EOF'
---
name: truncated
description: a chopped surface — the floor must still catch it
---
body that got cut off mid-sentence
EOF
out="$(run_scan "$H_HEALTHY" "$REPO_HEALTHY")"
if ! v="$(python3 - "$H_HEALTHY/.local/state/agenty/audit" <<'PY' 2>&1
import json, os, sys
store = sys.argv[1]
r = json.load(open(os.path.join(store, "scans", sorted(os.listdir(os.path.join(store, "scans")))[-1])))
p = [b for b in r["collectors"] if b["name"] == "prompt-surfaces"][0]
assert p["ok"] is False, "the truncated surface passed the floor: %r" % p
assert any("SUSPECT" in i and "truncated.md" in i for i in p.get("items", [])), "the truncated surface is not named: %r" % p
PY
)"; then
  bad "prompt-floor control wrong: $v"
else
  ok "the floor still catches truncation: a sub-floor surface WITH body content is SUSPECT (LOCA-254 finding 5)"
fi
rm "$REPO_HEALTHY/templates/workflows/truncated.md"

# =========================================================================
echo "== scheduler: timer pass, idle gate, retry window, lock, status (LOCA-250) =="
# =========================================================================
# The scheduled face of the same engine (docs/PLAN-self-monitoring.md §2.4).
# Each scenario gets a throwaway HOME seeded with the stub endpoint, a
# sustained-idle watch state and its own audit.conf; the stub engine above
# answers /metrics from $SUITE/stub-load.txt, which the scenarios flip live.
printf '0 0' > "$SUITE/stub-load.txt"
# the fixtures the two scenarios above overwrote — a clean bill is enough
# for the scheduler (a pass that ran is the assertion, not its findings)
printf '[]\n' > "$SUITE/stub-agent-output.json"

sched_home() { # $1=HOME [$2..=audit.conf lines] — a fresh scheduler HOME
  local h="$1"; shift
  seed_scan_home "$h"
  mkdir -p "$h/.local/state/agenty/watch" "$h/.local/state/agenty/audit"
  # idle_run 99 — the sustained-idle signal is above any threshold; the
  # scenarios below close the gate through the conditions they mean to test
  printf '{"idle_run":99}' > "$h/.local/state/agenty/watch/global.json"
  if [[ $# -gt 0 ]]; then printf '%s\n' "$@" > "$h/.config/agenty/audit.conf"; fi
}

run_timer() { # $1=HOME — one `agenty audit scan --timer` under env -i
  local h="$1"
  env -i HOME="$h" PATH="$SUITE/stubbin:/usr/bin:/bin" \
    AGENTY_AUDIT_REPO="$REPO_SCAN" AGENTY_BIN="$AG" \
    AGENTY_AUDIT_SCAN_PROMPT="$ROOT/templates/audit/scan-prompt.md" \
    AGENTY_AUDIT_SCAN_TIMEOUT=60 \
    "$AG" audit scan --timer 2>&1
}

sched_field() { # $1=HOME $2=field (kind|outcome|scan_id|reason) — one
  # recorded-pass field, or empty when no state file exists. A single field
  # per call on purpose: bash `read` with a tab IFS collapses the EMPTY
  # scan_id field of skipped/deferred passes and shifts the reason into it.
  python3 - "$1/.local/state/agenty/audit/scheduler.json" "$2" 2>/dev/null <<'PY'
import json, sys
try:
    l = json.load(open(sys.argv[1])).get("last", {})
except Exception:
    sys.exit(1)
print(l.get(sys.argv[2], ""))
PY
}

# --- S1: an idle box runs the timer pass — recorded, with a scan record
H_S1="$SUITE/h-sched-idle"
sched_home "$H_S1" 'AUDIT_RETRY_WINDOW_MIN=0'
out="$(run_timer "$H_S1")"; rc=$?
k1="$(sched_field "$H_S1" kind)"; o1="$(sched_field "$H_S1" outcome)"; id1="$(sched_field "$H_S1" scan_id)"
if [[ $rc -ne 0 ]]; then
  bad "timer pass on an idle box (rc=$rc): $(tail -c 300 <<<"$out")"
elif [[ "$k1" != timer || "$o1" != ran || -z "$id1" ]]; then
  bad "scheduler state after idle timer pass = '$k1/$o1/$id1', want timer/ran/<scan id>"
elif [[ -z "$(ls "$H_S1/.local/state/agenty/audit/scans/" 2>/dev/null | head -1)" ]]; then
  bad "idle timer pass left no scan record"
else
  ok "timer pass on an idle box: exit 0, state timer/ran, scan record written"
fi

# --- S2: a busy box with window 0 skips the cycle honestly — exit 0, no
# scan record (a deferral is scheduler state, not a run's record)
H_S2="$SUITE/h-sched-busy"
sched_home "$H_S2" 'AUDIT_RETRY_WINDOW_MIN=0'
printf '2 0' > "$SUITE/stub-load.txt"
out="$(run_timer "$H_S2")"; rc=$?
k2="$(sched_field "$H_S2" kind)"; o2="$(sched_field "$H_S2" outcome)"; r2="$(sched_field "$H_S2" reason)"
if [[ $rc -ne 0 ]]; then
  bad "busy timer pass exited $rc — a skipped cycle must exit 0 (the maintenance skip semantics)"
elif [[ "$k2" != timer || "$o2" != skipped ]]; then
  bad "scheduler state after busy timer pass = '$k2/$o2', want timer/skipped"
elif ! grep -q '2 running' <<<"$r2"; then
  bad "skip reason does not name the engine load: '$r2'"
elif [[ ! "$(ls "$H_S2/.local/state/agenty/audit/scans/" 2>/dev/null | head -1)" == "" ]]; then
  bad "a skipped cycle must leave NO scan record"
elif ! grep -q 'cycle skipped' <<<"$out"; then
  bad "skipped cycle did not say so on stdout: $(tail -c 300 <<<"$out")"
else
  ok "busy box + window 0: honest skip (exit 0), reason names the load, no scan record"
fi
printf '0 0' > "$SUITE/stub-load.txt"

# --- S3: the spawn-backoff condition — an untagged future backoff closes
# the gate (fail-safe), a tagged waiting state (noop) does not
H_S3="$SUITE/h-sched-backoff"
sched_home "$H_S3" 'AUDIT_RETRY_WINDOW_MIN=0'
future=$(( $(date +%s) + 3600 ))
printf '{"backoff_until": %d}\n' "$future" > "$H_S3/.local/state/agenty/watch/proj-aaa.json"
out="$(run_timer "$H_S3")"; rc=$?
o3="$(sched_field "$H_S3" outcome)"; r3="$(sched_field "$H_S3" reason)"
if [[ $rc -ne 0 || "$o3" != skipped || "$(grep -c untagged <<<"$r3")" -eq 0 ]]; then
  bad "untagged future backoff (rc=$rc, $o3): reason '$r3' — want a skipped pass naming it"
else
  ok "untagged future backoff_until closes the gate (fail-safe: spawn pending)"
fi
printf '{"backoff_until": %d, "backoff_kind": "noop"}\n' "$future" > "$H_S3/.local/state/agenty/watch/proj-aaa.json"
out="$(run_timer "$H_S3")"; rc=$?
o3b="$(sched_field "$H_S3" outcome)"
if [[ $rc -ne 0 || "$o3b" != ran ]]; then
  bad "noop-tagged backoff (rc=$rc, $o3b): a tagged WAITING state must not close the gate (LOCA-116)"
else
  ok "noop-tagged future backoff is a wait, not product work — the pass runs"
fi

# --- S4: the bounded retry window — busy defers, the flip within the window
# runs the pass (AUDIT_RETRY_MIN=0 rides the 100ms floor, no hot spin)
H_S4="$SUITE/h-sched-retry"
sched_home "$H_S4" 'AUDIT_RETRY_MIN=0' 'AUDIT_RETRY_WINDOW_MIN=2'
printf '2 0' > "$SUITE/stub-load.txt"
run_timer "$H_S4" > "$SUITE/sched-retry.out" 2>&1 &
RETRY_PID=$!
deferred=0
deadline=$(( $(date +%s) + 15 ))
while [[ $(date +%s) -lt $deadline ]]; do
  if grep -q '"outcome": "deferred"' "$H_S4/.local/state/agenty/audit/scheduler.json" 2>/dev/null; then
    deferred=1; break
  fi
  sleep 0.2
done
# the box goes idle mid-window — the next retry must run the pass
printf '0 0' > "$SUITE/stub-load.txt"
wait "$RETRY_PID"; rc=$?
o4="$(sched_field "$H_S4" outcome)"; id4="$(sched_field "$H_S4" scan_id)"
if [[ $deferred -ne 1 ]]; then
  bad "busy timer pass never recorded a deferral inside the window"
elif [[ $rc -ne 0 || "$o4" != ran || -z "$id4" ]]; then
  bad "defer-then-idle timer pass (rc=$rc, $o4): want ran with a scan id"
elif ! grep -q 'retrying at' "$SUITE/sched-retry.out"; then
  bad "deferral did not journal its retry time: $(tail -c 300 "$SUITE/sched-retry.out")"
else
  ok "busy → deferred (state + journal) → box idle → pass ran, inside the window"
fi
printf '0 0' > "$SUITE/stub-load.txt"

# --- S5: the pass lock — a manual scan REFUSES while a pass holds it (a
# terminal never hangs), a timer pass folds the contention into its window,
# and releasing the holder lets the next pass through
H_S5="$SUITE/h-sched-lock"
sched_home "$H_S5" 'AUDIT_RETRY_WINDOW_MIN=0'
LOCKFILE="$H_S5/.local/state/agenty/audit/.pass.lock"
MARKER="$SUITE/lock-held.marker"
rm -f "$MARKER"
python3 - "$LOCKFILE" "$MARKER" > "$SUITE/lock-holder.log" 2>&1 <<'PY' &
import fcntl, sys, time
path, marker = sys.argv[1], sys.argv[2]
open(path, "a").close()
f = open(path, "a+")
fcntl.flock(f, fcntl.LOCK_EX)
open(marker, "w").write("1")
time.sleep(60)
PY
LOCK_PID=$!
held=0
deadline=$(( $(date +%s) + 10 ))
while [[ $(date +%s) -lt $deadline ]]; do
  [[ -f "$MARKER" ]] && { held=1; break; }
  sleep 0.2
done
if [[ $held -ne 1 ]]; then
  bad "external lock holder never took the pass lock: $(cat "$SUITE/lock-holder.log" 2>/dev/null)"
else
  out_m="$(env -i HOME="$H_S5" PATH="$SUITE/stubbin:/usr/bin:/bin" \
    AGENTY_AUDIT_REPO="$REPO_SCAN" AGENTY_BIN="$AG" \
    AGENTY_AUDIT_SCAN_PROMPT="$ROOT/templates/audit/scan-prompt.md" \
    AGENTY_AUDIT_SCAN_TIMEOUT=60 "$AG" audit scan 2>&1)"; rc_m=$?
  if [[ $rc_m -ne 1 ]] || ! grep -q 'pass lock' <<<"$out_m"; then
    bad "manual scan under a held lock (rc=$rc_m): $(tail -c 300 <<<"$out_m") — want an honest refusal naming the lock"
  else
    ok "manual scan refuses while the pass lock is held (exit 1, names the lock)"
  fi
  out_t="$(run_timer "$H_S5")"; rc_t=$?
  o5="$(sched_field "$H_S5" outcome)"; r5="$(sched_field "$H_S5" reason)"
  if [[ $rc_t -ne 0 || "$o5" != skipped ]] || ! grep -q 'pass lock' <<<"$r5"; then
    bad "timer pass under a held lock (rc=$rc_t, $o5): want a skipped cycle naming the lock ($r5)"
  else
    kill "$LOCK_PID" 2>/dev/null || true; wait "$LOCK_PID" 2>/dev/null || true
    out_t2="$(run_timer "$H_S5")"; rc_t2=$?
    o5b="$(sched_field "$H_S5" outcome)"
    if [[ $rc_t2 -ne 0 || "$o5b" != ran ]]; then
      bad "timer pass after release (rc=$rc_t2, $o5b): a released lock must not wedge the store"
    else
      ok "held lock: timer folds it into a skip; release lets the next pass run"
    fi
  fi
fi
kill "$LOCK_PID" 2>/dev/null || true
wait "$LOCK_PID" 2>/dev/null || true

# --- S6: `agenty audit --status` — the read-only face, fresh HOME and
# post-run, plus the installed-timer cadence and its drift note
H_S6="$SUITE/h-sched-status"
mkdir -p "$H_S6"
out="$(run_cli "$H_S6" audit --status)"; rc=$?
if [[ $rc -ne 0 ]] || ! grep -q 'MISSING' <<<"$out" || ! grep -q 'shipped default' <<<"$out" \
   || ! grep -q 'not installed' <<<"$out" || ! grep -q 'none recorded' <<<"$out"; then
  bad "fresh-HOME status (rc=$rc): $(tail -c 400 <<<"$out")"
else
  ok "fresh HOME: --status says MISSING conf, shipped default cadence, no timer, no pass"
fi
jout="$(run_cli "$H_S6" audit --status --json)"
printf '%s' "$jout" > "$SUITE/status.json"
if ! v="$(python3 - "$SUITE/status.json" <<'PY' 2>&1
import json, sys
s = json.load(open(sys.argv[1]))
assert s["conf"]["seeded"] is False, s["conf"]
assert s["cadence"]["source"] == "shipped default", s["cadence"]
assert s["cadence"]["value"] == "*-*-* 04:00:00", s["cadence"]
assert s["timer"]["installed"] is False and s["last_pass"] is None, s
PY
)"; then
  bad "fresh-HOME status --json wrong: $v"
else
  ok "fresh HOME: --status --json carries the same facts"
fi
# post-run face on S1's HOME: the ran pass is the last pass, scan id and all
out="$(run_cli "$H_S1" audit --status)"
if [[ -n "$id1" ]] && ! grep -qF "$id1" <<<"$out"; then
  bad "post-run status lost the scan id: $(tail -c 400 <<<"$out")"
elif ! grep -q 'last pass: ran' <<<"$out"; then
  bad "post-run status does not render the ran pass: $(tail -c 400 <<<"$out")"
else
  ok "post-run: --status renders the last pass (kind, outcome, scan id)"
fi
# the installed-timer face: unit + wants symlink → cadence source and drift
H_S7="$SUITE/h-sched-drift"
sched_home "$H_S7"
mkdir -p "$H_S7/.config/systemd/user/timers.target.wants"
cp "$ROOT/systemd/agenty-audit.timer" "$H_S7/.config/systemd/user/agenty-audit.timer"
ln -sf "$H_S7/.config/systemd/user/agenty-audit.timer" \
       "$H_S7/.config/systemd/user/timers.target.wants/agenty-audit.timer"
printf 'AUDIT_ON_CALENDAR="*-*-* 04:00:00"\n' > "$H_S7/.config/agenty/audit.conf"
out="$(run_cli "$H_S7" audit --status)"
if ! grep -q 'installed timer' <<<"$out" || ! grep -q 'enabled' <<<"$out" || grep -q 'cadence drift' <<<"$out"; then
  bad "installed-timer status (matching conf): $(tail -c 400 <<<"$out")"
else
  ok "installed timer: cadence source is the unit, enabled via wants, no drift"
fi
printf 'AUDIT_ON_CALENDAR="*-*-* 06:00:00"\n' > "$H_S7/.config/agenty/audit.conf"
out="$(run_cli "$H_S7" audit --status)"
if ! grep -q 'cadence drift' <<<"$out" || ! grep -q 'install.sh' <<<"$out"; then
  bad "conf/unit disagreement did not render the drift note: $(tail -c 400 <<<"$out")"
else
  ok "conf edited without re-install: --status names the drift and the fix"
fi

echo "== bootstrap audit area (LOCA-280) =="
# The bootstrap autosetup (story LOCA-273, plan docs/PLAN-bootstrap-autosetup.md
# §4.4) writes one audit finding per project per OPEN gap. The one-shot
# `agenty bootstrap <dir>` records them (it files nothing, so the findings
# carry no task yet — the scan pass files and links); the audit faces carry
# them; a re-run never duplicates. The writer's lifecycle is pinned by the Go
# suite (TestBootstrapAudit*); this section pins the CLI faces end to end on a
# throwaway HOME and a minimal gradle fixture.
H_BS="$SUITE/h-boot-audit"
BS_PROJ="$SUITE/boot-proj"
mkdir -p "$H_BS" "$BS_PROJ/src/test/java"
printf 'rootProject.name = "demo"\n' > "$BS_PROJ/settings.gradle"
printf "plugins { id 'java' }\n" > "$BS_PROJ/build.gradle"
printf 'class ExampleTest {}\n' > "$BS_PROJ/src/test/java/ExampleTest.java"

out="$(run_cli "$H_BS" bootstrap "$BS_PROJ")"; rc=$?
if [[ $rc -ne 0 ]]; then
  bad "bootstrap one-shot failed (rc=$rc): $(tail -c 400 <<<"$out")"
elif ! grep -q 'recorded:' <<<"$out" || ! grep -q 'finding' <<<"$out"; then
  bad "bootstrap one-shot did not report the recorded findings: $(tail -c 400 <<<"$out")"
else
  ok "bootstrap one-shot: the run reports the findings it recorded in the audit store"
fi

# The faces carry them: --json is structured, the plain list shows the area.
printf '%s' "$(run_cli "$H_BS" audit --json)" > "$SUITE/boot.json"
if ! v="$(python3 - "$SUITE/boot.json" <<'PY' 2>&1
import json, sys
fs = json.load(open(sys.argv[1]))
bs = [f for f in fs if f["area"] == "bootstrap"]
assert bs, "no bootstrap findings in the store"
assert all(f["scan_id"] == "bootstrap" for f in bs), "scan_id wrong"
assert all(f["status"] == "seen" for f in bs), "the listing marks them seen, as `agenty audit` always does"
assert all(f["severity"] in ("warning", "error") for f in bs), "severity wrong"
assert all(f["detail"] for f in bs), "detail (evidence) missing"
assert all("task" not in f or f["task"] for f in bs), "task key absent or empty"
print(len(bs))
PY
)"; then
  bad "audit --json bootstrap findings wrong: $v"
else
  ok "audit --json carries the bootstrap findings ($v recorded — area, scan_id, severity, evidence)"
fi

out="$(run_cli "$H_BS" audit)"
if ! grep -q 'bootstrap' <<<"$out"; then
  bad "audit list does not carry the bootstrap area: $(tail -c 300 <<<"$out")"
else
  ok "audit list: the bootstrap rows render with their area"
fi

# A re-run never duplicates: one finding per project per open gap, and the
# one-shot has nothing new to report.
n1="$(python3 - "$SUITE/boot.json" <<'PY'
import json, sys
print(len([f for f in json.load(open(sys.argv[1])) if f["area"] == "bootstrap"]))
PY
)"
out="$(run_cli "$H_BS" bootstrap "$BS_PROJ")"; rc=$?
printf '%s' "$(run_cli "$H_BS" audit --json)" > "$SUITE/boot2.json"
n2="$(python3 - "$SUITE/boot2.json" <<'PY'
import json, sys
print(len([f for f in json.load(open(sys.argv[1])) if f["area"] == "bootstrap"]))
PY
)"
if [[ $rc -ne 0 || "$n1" != "$n2" ]]; then
  bad "re-run duplicated or dropped findings ($n1 → $n2, rc=$rc)"
elif grep -q 'recorded:' <<<"$out"; then
  bad "unchanged re-run still reports recorded findings: $(tail -c 300 <<<"$out")"
else
  ok "re-run: one finding per project per open gap — no duplicates, nothing new to report"
fi

# The status table renders what the one-shot recorded.
out="$(run_cli "$H_BS" bootstrap --status)"
if ! grep -q "$(basename "$BS_PROJ")" <<<"$out" || ! grep -q 'gradle' <<<"$out" || ! grep -q 'gaps' <<<"$out"; then
  bad "bootstrap --status does not render the recorded project: $(tail -c 300 <<<"$out")"
else
  ok "bootstrap --status: the one-shot's project renders in the decision table"
fi

kill "$STUB_SRV" 2>/dev/null || true

result
[[ $FAIL -eq 0 ]]