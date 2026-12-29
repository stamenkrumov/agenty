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
run_cli() { # $1=HOME — runs the CLI under env -i with a throwaway HOME
  local h="$1"; shift
  env -i HOME="$h" PATH=/usr/bin:/bin AGENTY_AUDIT_REPO="$SUITE/no-such-repo" "$AG" "$@"
}

run_cli_repo() { # $1=HOME $2=repo root — the apply paths run against THIS tree
  local h="$1" r="$2"; shift 2
  env -i HOME="$h" PATH=/usr/bin:/bin AGENTY_AUDIT_REPO="$r" "$AG" "$@"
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

result
[[ $FAIL -eq 0 ]]