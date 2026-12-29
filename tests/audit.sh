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
python3 - "$STUB_PORT" > "$SUITE/stub-server.log" 2>&1 <<'PY' &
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

run_scan() { # $1=HOME — one `agenty audit scan` under env -i
  local h="$1"; shift
  env -i HOME="$h" PATH="$SUITE/stubbin:/usr/bin:/bin" \
    AGENTY_AUDIT_REPO="$REPO_SCAN" AGENTY_BIN="$AG" \
    AGENTY_AUDIT_SCAN_PROMPT="$ROOT/templates/audit/scan-prompt.md" \
    AGENTY_AUDIT_SCAN_TIMEOUT=60 \
    "$AG" audit scan "$@" 2>&1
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
unexpected="$(cd "$H_SCAN" && find . -type f | sed 's|^\./||' \
  | grep -vE '^\.config/agenty/endpoints\.json$|^\.local/state/agenty/audit/(findings\.jsonl|patches/[^/]+\.patch|scans/[^/]+\.json)$' || true)"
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

kill "$STUB_SRV" 2>/dev/null || true

result
[[ $FAIL -eq 0 ]]