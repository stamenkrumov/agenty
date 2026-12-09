#!/usr/bin/env bash
# tests/go-status-parity.sh — LOCA-24 Phase 0 differential parity check.
#
# The Go port of the rotation watcher (go/, module `agenty`) must render
# `--status` to the bash oracle (watchers/task-rotation/watch.sh --status) on
# identical fixtures — byte-identical after timestamp normalization, compared
# as a sorted row set because bash renders table rows in associative-array
# hash order (an artifact no reimplementation can reproduce; the Go port
# prints deterministic scan order) — and reproduce its side effects exactly:
# ensure_state creates the per-project state file in the same format, nothing
# else is written, nothing spawns.
#
# Two fixtures:
#   A — plain project dir + session marker, no tmux session (STATE=NONE):
#       discovery, board REST pre-check, the DRY PULL decision, status table,
#       ensure_state CREATION (the state file is removed before each run so
#       each runner's file is observed and byte-compared).
#   B — git project + RUNNING tmux session + fresh HANDOFF.md + seeded state
#       (prev_handoff_hash, spawned_marker_started, a parked autopark task):
#       session detection, handoff trigger, the DRY C-c decision, the
#       `parked=<task>(next=N)` status suffix. The oracle runs first, then a
#       sandbox snapshot proves the Go run changed nothing.
#   C — plain project + marker, run with `--once` under WATCH_DRY_RUN=1
#       (SIM_STATE=1): the WRITE paths. Spawn-state tail, gentle_at mirror,
#       watch.log lines and post-pass print_status are compared against the
#       oracle after epoch/timestamp normalization; both runs start from the
#       same restored baseline sandbox.
#
# Hermetic: throwaway HOME, private tmux server, stub board+metrics HTTP
# server, stub agenty wrapper (records spawns). SKIPs cleanly (exit 0) when
# the Go toolchain, tmux or git is missing — the gate stays green on hosts
# without them.
#
# Wired into tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE (the same flag
# the pre-commit hook uses) — it is a behavior check, not a fast syntax check.
set -u

# INCIDENT 2026-12-08 (LOCA-24, first run of this suite): the tmux trap from
# tests/watcher.sh (its lines 55–67) applies here too — $TMUX, inherited by
# every process inside a tmux pane, takes precedence over TMUX_TMPDIR, so
# tmux_iso (and the cleanup trap's kill-server) connects to the REAL server:
# fixture sessions leak onto it, the `env -i` runners see the empty private
# socket instead, and cleanup can kill the very worker session running the
# suite. Worker sessions always run inside a tmux pane — scrub $TMUX before
# any tmux call.
unset TMUX

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WATCH_SH="$ROOT/watchers/task-rotation/watch.sh"
GO_MOD="$ROOT/go"

PASS=0; FAIL=0; SKIP=0
ok()   { PASS=$((PASS+1)); printf 'ok   — %s\n' "$1"; }
bad()  { FAIL=$((FAIL+1)); printf 'FAIL — %s\n' "$1"; }
skip() { SKIP=$((SKIP+1)); printf 'SKIP — %s\n' "$1"; }
result() { printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"; }

# ------------------------------------------------------------- preflight
missing=""
for t in tmux python3 git jq pstree sha256sum md5sum date find stat sed awk curl bash diff; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — parity check not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — parity check not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-go-parity.XXXXXX")"
KEEP_LOG="$SUITE/keep.log"
cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  TMUX_TMPDIR="$SUITE/tmux" tmux kill-server 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- fake board+metrics
# Minimal stand-in for the paca REST API + vLLM /metrics: serves the fixture
# JSON under $SUITE/live, filters tasks by sprint_id/status_id query params.
# Read-only by design — the Phase 0 Go port never writes to the board, and a
# write attempt during --status parity would itself be a failure (405).
mkdir -p "$SUITE/live" "$SUITE/tmux"
: > "$KEEP_LOG"
cat > "$SUITE/stub_server.py" <<'PY'
import json, os, sys, urllib.parse, http.server, socketserver
LIVE = sys.argv[1]
PORTFILE = sys.argv[2]

def serve_file(name):
    try:
        with open(os.path.join(LIVE, name)) as f:
            return f.read()
    except OSError:
        return None

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _raw(self, code, body):
        b = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def _raw_json_file(self, name):
        body = serve_file(name)
        self._raw(200 if body is not None else 500, body or "{}")

    def do_GET(self):
        u = urllib.parse.urlparse(self.path)
        parts = [p for p in u.path.split("/") if p]
        if u.path == "/metrics":
            body = serve_file("metrics.txt")
            if body is None:
                self._raw(500, "{}")
                return
            b = body.encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(b)))
            self.end_headers()
            self.wfile.write(b)
            return
        if len(parts) >= 5 and parts[:3] == ["api", "v1", "projects"]:
            rest = parts[4:]
            if rest == ["sprints"]:
                self._raw_json_file("board-sprints.json"); return
            if rest == ["task-statuses"]:
                self._raw_json_file("board-task-statuses.json"); return
            if rest == ["task-types"]:
                self._raw_json_file("board-task-types.json"); return
            if rest == ["tasks"]:
                q = urllib.parse.parse_qs(u.query)
                try:
                    with open(os.path.join(LIVE, "board-tasks.json")) as f:
                        items = json.load(f)
                except (OSError, ValueError):
                    items = []
                sp = (q.get("sprint_id") or [None])[0]
                st = (q.get("status_id") or [None])[0]
                if sp is not None:
                    items = [t for t in items if t.get("sprint_id") == sp]
                if st is not None:
                    items = [t for t in items if t.get("status_id") == st]
                self._raw(200, json.dumps({"success": True, "data": {"items": items}}))
                return
        self._raw(404, "{}")

    def do_PATCH(self):
        self._raw(405, "{}")

    def do_POST(self):
        self._raw(405, "{}")

class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

srv = S(("127.0.0.1", 0), H)
with open(PORTFILE, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$SUITE/stub_server.py" "$SUITE/live" "$SUITE/port" </dev/null >/dev/null 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do [[ -s "$SUITE/port" ]] && break; sleep 0.1; done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub HTTP server did not start"
  result; exit 1
fi
BASE_URL="http://127.0.0.1:$(cat "$SUITE/port")"

# fake `claude`: a copy of /bin/sleep under that exact name (session_state
# detects RUNNING via pstree matching a process named `claude`) — same trick
# as tests/watcher.sh.
cp /bin/sleep "$SUITE/bin-claude"
cat > "$SUITE/bin-agenty-stub" <<EOF
#!/usr/bin/env bash
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
exit 0
EOF
chmod +x "$SUITE/bin-agenty-stub"

tmux_iso() { TMUX_TMPDIR="$SUITE/tmux" tmux "$@"; }

# --------------------------------------------------------------- fixtures
SB="$SUITE/sb"
mkdir -p "$SB/home/.config/agenty" "$SB/projects" "$SB/home/.local/state/agenty/watch"
# fake MCP config: paca_api needs a key to even try; fixture value, not a secret
printf '{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"stub-key-for-tests"}}}}\n' \
  > "$SB/home/.config/agenty/mcp-keep.json"

write_metrics() { # $1=running $2=waiting
  cat > "$SUITE/live/metrics.txt" <<EOF
# HELP stub metrics for the go parity check
vllm:num_requests_running{model_name="stub"} $1
vllm:num_requests_waiting{model_name="stub"} $2
vllm:cache_config_info{kv_cache_max_concurrency="4.0",model_name="stub"} 1
EOF
}

# Board fixtures — identical ids/lanes/tasks to tests/watcher.sh's
# `board_fixtures work` (sp-new is the newest active sprint; t2 is its single
# In Progress item → board_work answers "work:sprint=sp-new lane=st-ip n=1").
cat > "$SUITE/live/board-task-statuses.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"st-todo","name":"Todo","category":"todo"},
 {"id":"st-ip","name":"In Progress","category":"inprogress"},
 {"id":"st-blocked","name":"Blocked","category":"inprogress"},
 {"id":"st-done","name":"Done","category":"done"},
 {"id":"st-backlog","name":"Backlog","category":"backlog"}]}}
EOF
cat > "$SUITE/live/board-task-types.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"ty-epic","name":"Epic","color":"#000"},
 {"id":"ty-task","name":"Task","color":"#111"},
 {"id":"ty-story","name":"Story","color":"#222"}]}}
EOF
cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"},
 {"id":"sp-new","status":"active","created_at":"2026-12-05T00:00:00Z"},
 {"id":"sp-done","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t1","name":"Real work item","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo","description":"neutral description"},
 {"id":"t2","name":"In flight item","task_type_id":"ty-story","sprint_id":"sp-new","status_id":"st-ip","description":"neutral"}]
EOF

write_marker() { # $1=proj $2=started_epoch → echoes session name
  local proj="$1" started="$2" base h sess
  base=$(basename "$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base=root
  h=$(printf '%s' "$proj" | md5sum | cut -c1-8)
  sess="lc-${base}-${h}"
  {
    printf 'session=%s\n' "$sess"
    printf 'project=%s\n' "$proj"
    printf 'started=%s\n' "$(date -d "@$started" '+%F %T')"
  } > "$proj/.agenty-session"
  printf '%s' "$sess"
}

state_file() { # proj → state file path (sha256(proj)[0:8].json)
  printf '%s/%s.json' "$SB/home/.local/state/agenty/watch" \
    "$(printf '%s' "$1" | sha256sum | cut -c1-8)"
}
state_get() { # proj field
  local f; f=$(state_file "$1")
  [[ -f "$f" ]] && jq -r --arg f "$2" '.[$f] // empty' "$f" 2>/dev/null
  return 0
}

# ---- fixture A: plain project, marker only (STATE=NONE, no state file yet)
projA="$SB/projects/alpha"
mkdir -p "$projA"
now=$(date +%s)
write_marker "$projA" $((now - 600))
write_metrics 0 0

# ---- fixture B: git project, RUNNING session, fresh HANDOFF, seeded state
projB="$SB/projects/beta"
mkdir -p "$projB"
git -C "$projB" init -q 2>/dev/null || git -C "$projB" init 2>/dev/null
printf 'seed\n' > "$projB/README.md"
git -C "$projB" add README.md 2>/dev/null
git -C "$projB" -c user.email=stub@test -c user.name=stub commit -qm seed >/dev/null 2>&1
startedB=$((now - 1200))
sessB=$(write_marker "$projB" "$startedB")
printf '# HANDOFF — beta\n\nPhase 0 parity fixture.\n' > "$projB/HANDOFF.md"
tmux_iso new-session -d -s "$sessB" -c "$projB" "trap '' INT; exec $SUITE/bin-claude 600"
for _ in $(seq 1 30); do
  tmux_iso list-panes -t "$sessB" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
  sleep 0.2
done
# Seeded state: the watcher owns this session (marker start == spawn record),
# the handoff hash is already known (stable), and a task is parked by the
# autopark valve's pending record (status-suffix coverage).
jq -n --arg p "$projB" --arg h "$(sha256sum "$projB/HANDOFF.md" | cut -d' ' -f1)" \
      --argjson st "$startedB" --argjson nxt "$((now + 3600))" \
  '{project:$p, prev_handoff_hash:$h, spawned_marker_started:$st,
    autopark_task:"t2", autopark_next:$nxt}' > "$(state_file "$projB")"

# Both projects map to the test board project id.
jq -n --arg a "$projA" --arg b "$projB" '{($a):"pid-test", ($b):"pid-test"}' \
  > "$SB/boardmap.json"

# --------------------------------------------------------------- runners
# Identical isolated env for oracle and Go binary (the run_status contract of
# tests/watcher.sh): throwaway HOME, stub wrapper, stub endpoints, headless
# spawn mode, zeroed interrupt detection.
run_status() { # $1=command... — runs under env -i with the watcher's env
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@"
}
oracle_status() { run_status bash "$WATCH_SH" --status; }
go_status()     { run_status "$GO_BIN" --status; }

snapshot() { # $1=out-file — content hash of every sandbox state/marker file
  find "$SB/home/.local/state" "$SB/projects" -type f 2>/dev/null | sort \
    | while IFS= read -r f; do sha256sum "$f"; done > "$1"
}

# Normalization: the header timestamp and any clock-derived ages/grace
# counters may straddle a second/minute between the two sequential runs;
# everything else must be byte-identical.
norm() {
  sed -E \
    -e 's/^agenty watch — [0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}/agenty watch — TS/' \
    -e 's/age=[0-9]+m/age=NM/g' \
    -e 's/grace [0-9]+s/grace NS/g' \
    -e 's/[0-9]+s left/NS left/g'
}

# ---------------------------------------------------------- build the Go port
if [[ ! -d "$GO_MOD" ]]; then
  bad "go/ module missing — the Go port is not written yet (TDD red)"
  result; exit 1
fi
GO_BIN="$SUITE/agenty-watch-go"
build_log="$SUITE/go-build.log"
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -o "$GO_BIN" ./cmd/agenty-watch) > "$build_log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$build_log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (go/ module compiles)"

# ---------------------------------------------------------- fixture A parity
# Oracle first (creates the state file via ensure_state), snapshot it, then
# reset the state file and run the Go binary: its ensure_state must recreate
# the file byte-identically, and the sandbox snapshot must otherwise match.
stateA="$(state_file "$projA")"
rm -f "$stateA"
rc=0; oracle_status > "$SUITE/out-a-bash.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture A: oracle --status exited 0" || bad "fixture A: oracle exited $rc"
[[ -f "$stateA" ]] && ok "fixture A: oracle ensure_state created the state file" \
  || bad "fixture A: oracle did not create the state file"
cp "$stateA" "$SUITE/state-a-oracle.json" 2>/dev/null
snapshot "$SUITE/snap-a-oracle.txt"

rm -f "$stateA"
rc=0; go_status > "$SUITE/out-a-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture A: go --status exited 0" || bad "fixture A: go exited $rc"
[[ -f "$stateA" ]] && ok "fixture A: go ensure_state created the state file" \
  || bad "fixture A: go did not create the state file"
if [[ -f "$SUITE/state-a-oracle.json" && -f "$stateA" ]] \
   && cmp -s "$SUITE/state-a-oracle.json" "$stateA"; then
  ok "fixture A: go ensure_state matches the oracle byte-for-byte"
else
  bad "fixture A: go state file differs from the oracle's:$(diff -u "$SUITE/state-a-oracle.json" "$stateA" 2>/dev/null | head -8 | sed 's/^/ | /' | tr '\n' ';')"
fi
snapshot "$SUITE/snap-a-go.txt"
if diff -u "$SUITE/snap-a-oracle.txt" "$SUITE/snap-a-go.txt" > "$SUITE/diff-a-snap.txt"; then
  ok "fixture A: go run left the sandbox otherwise identical"
else
  bad "fixture A: sandbox drift after the go run:$(sed -n '1,10p' "$SUITE/diff-a-snap.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
rc=0; go_status > "$SUITE/out-a-go2.txt" 2>&1 || rc=$?   # repeat: idempotence
# Row-order note: the oracle renders table rows in bash associative-array hash
# order — an artifact of the path strings, unstable and unreachable from any
# reimplementation (verified 2026-12-08 on this fixture). The Go port prints
# deterministic scan order (priority desc, name asc). Parity therefore
# compares normalized output as a SET of lines (sorted); row CONTENT must
# still be byte-identical.
if diff -u <(norm < "$SUITE/out-a-bash.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-a-go2.txt"   | LC_ALL=C sort) > "$SUITE/diff-a.txt"; then
  ok "fixture A (NONE state): go --status output matches the bash oracle (row set)"
else
  bad "fixture A output differs from the oracle:$(sed -n '1,20p' "$SUITE/diff-a.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -q "agenty watch —" "$SUITE/out-a-go2.txt" \
  && ok "fixture A: decision-table header rendered" || bad "fixture A: header missing"
grep -q "alpha" "$SUITE/out-a-go2.txt" \
  && ok "fixture A: project visible in the table" || bad "fixture A: project missing"

# ---------------------------------------------------------- fixture B parity
# Seeded state must survive untouched: oracle first, snapshot, then the Go
# run; outputs must match and the snapshot must not move.
snapshot "$SUITE/snap-b-oracle-pre.txt"
rc=0; oracle_status > "$SUITE/out-b-bash.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture B: oracle --status exited 0" || bad "fixture B: oracle exited $rc"
snapshot "$SUITE/snap-b-oracle.txt"
rc=0; go_status > "$SUITE/out-b-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture B: go --status exited 0" || bad "fixture B: go exited $rc"
# Sorted-row comparison — same row-order rationale as fixture A above.
if diff -u <(norm < "$SUITE/out-b-bash.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-b-go.txt"   | LC_ALL=C sort) > "$SUITE/diff-b.txt"; then
  ok "fixture B (RUNNING + handoff + parked): go --status output matches the bash oracle (row set)"
else
  bad "fixture B output differs from the oracle:$(sed -n '1,20p' "$SUITE/diff-b.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
snapshot "$SUITE/snap-b-go.txt"
if diff -u "$SUITE/snap-b-oracle.txt" "$SUITE/snap-b-go.txt" > "$SUITE/diff-b-snap.txt"; then
  ok "fixture B: go run changed no sandbox files"
else
  bad "fixture B: sandbox drift after the go run:$(sed -n '1,10p' "$SUITE/diff-b-snap.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
v="$(state_get "$projB" autopark_task)"
[[ "$v" == "t2" ]] && ok "fixture B: seeded autopark_task survived both runs" \
  || bad "fixture B: autopark_task is now '$v' (expected t2)"
grep -q "parked=t2" "$SUITE/out-b-go.txt" \
  && ok "fixture B: parked-task suffix rendered (autopark state visible)" \
  || bad "fixture B: parked= suffix missing"
tmux_iso has-session -t "$sessB" 2>/dev/null \
  && ok "fixture B: the running session survived (no live action in --status)" \
  || bad "fixture B: the fixture session is gone"

# ------------------------------------------------------- golden contracts
if [[ -s "$KEEP_LOG" ]]; then
  bad "--status spawned something: $(head -c 200 "$KEEP_LOG")"
else
  ok "--status never spawns (both fixtures)"
fi
v="$(state_get "$projA" last_spawn_at)"
[[ -z "$v" ]] && ok "--status never writes spawn state (fixture A)" \
  || bad "--status wrote last_spawn_at='$v' (fixture A)"
v="$(state_get "$projB" last_spawn_at)"
[[ -z "$v" ]] && ok "--status never writes spawn state (fixture B)" \
  || bad "--status wrote last_spawn_at='$v' (fixture B)"

# ------------------------------------------- fixture C: --once DRY write paths
# `--once` runs a full pass with the CONFIGURED dry flag and SIM_STATE=1 —
# unlike --status (SIM_STATE=0), the write paths are live against the state:
# the DRY PULL decision lands do_spawn's state tail (last_spawn_at/spawned_at/
# hash_at_spawn/git_base), beta's rotation gentle stage mirrors gentle_at,
# print_status renders after the pass, and watch.log takes any log lines.
# The oracle runs first from a restored baseline sandbox, then the Go binary
# from the SAME baseline; stdout (normalized sorted rows), every state file
# (10-digit epoch values normalized) and watch.log must all match. The cap is
# raised for this scenario only (WATCH_MAX_SESSIONS=4) so the pull gate is
# open and the spawn-state tail is actually exercised.
projC="$SB/projects/gamma"
mkdir -p "$projC"
nowC=$(date +%s)
write_marker "$projC" $((nowC - 600))
write_metrics 0 0

STATE_DIR="$SB/home/.local/state/agenty/watch"
# watch.log sits BESIDE the state dir (watch.sh 77: LOG_FILE=$LC_STATE/watch.log),
# not inside it — the DRY spawn lines land here.
LOG_PATH="$SB/home/.local/state/agenty/watch.log"
oracle_once() { run_status WATCH_DRY_RUN=1 WATCH_MAX_SESSIONS=4 bash "$WATCH_SH" --once; }
go_once()     { run_status WATCH_DRY_RUN=1 WATCH_MAX_SESSIONS=4 "$GO_BIN" --once; }

# Baseline = whatever the fixture A/B sections left behind (alpha's bare
# ensure_state file, beta's seeded state). reset_c restores exactly that.
cp -a "$STATE_DIR" "$SUITE/c-base"
reset_c() {
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/c-base/." "$STATE_DIR/"
}

# Log normalization: timestamps, and the per-run mktemp prompt basename
# (do_spawn's DRY line logs `prompt=tmp.XXXXXXXXXX` — a fresh random name in
# every run). Everything else must be byte-identical.
norm_log() {
  sed -E \
    -e 's/^\[[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\]/[TS]/' \
    -e 's/prompt=tmp\.[A-Za-z0-9]+/prompt=TMP/g'
}
norm_state() { sed -E 's/"[0-9]{10}"/"TS"/g'; }   # epoch-string values → TS

snapshot_state() { # $1=out-file — every state file's name + normalized content
  : > "$1"
  local f
  for f in "$STATE_DIR"/*.json; do
    [[ -f "$f" ]] || continue
    printf '== %s\n' "$(basename "$f")" >> "$1"
    norm_state < "$f" >> "$1"
  done
}
dump_log() { # $1=out-file — normalized watch.log (empty when never written)
  : > "$1"
  [[ -f "$LOG_PATH" ]] && norm_log < "$LOG_PATH" >> "$1"
  return 0
}

keep_before="$(wc -c < "$KEEP_LOG")"

reset_c
rc=0; oracle_once > "$SUITE/out-c-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture C: oracle --once exited 0" || bad "fixture C: oracle exited $rc"
snapshot_state "$SUITE/state-c-oracle.txt"
dump_log "$SUITE/log-c-oracle.txt"
# Non-vacuity: the oracle's own run must have written spawn state (the write
# paths actually executed) — checked before reset_c wipes it.
v="$(state_get "$projA" last_spawn_at)"
[[ -n "$v" ]] && ok "fixture C: oracle --once wrote spawn state (write paths exercised)" \
  || bad "fixture C: no spawn state after oracle --once (scenario would be vacuous)"

reset_c
rc=0; go_once > "$SUITE/out-c-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture C: go --once exited 0" || bad "fixture C: go exited $rc"
snapshot_state "$SUITE/state-c-go.txt"
dump_log "$SUITE/log-c-go.txt"

# stdout — same normalized sorted-row comparison as fixtures A/B.
if diff -u <(norm < "$SUITE/out-c-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-c-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-c-out.txt"; then
  ok "fixture C: go --once output matches the oracle (row set)"
else
  bad "fixture C stdout differs:$(sed -n '1,20p' "$SUITE/diff-c-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
# State files — under SIM_STATE=1 the writes must be byte-identical after
# epoch normalization (do_spawn's DRY tail, idle counters, gentle_at mirror).
if diff -u "$SUITE/state-c-oracle.txt" "$SUITE/state-c-go.txt" > "$SUITE/diff-c-state.txt"; then
  ok "fixture C: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture C state drift:$(sed -n '1,20p' "$SUITE/diff-c-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
# Log lines — the DRY branches log exactly what the oracle logs (or nothing).
if diff -u "$SUITE/log-c-oracle.txt" "$SUITE/log-c-go.txt" > "$SUITE/diff-c-log.txt"; then
  ok "fixture C: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture C watch.log differs:$(sed -n '1,20p' "$SUITE/diff-c-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -q "agenty watch —" "$SUITE/out-c-go.txt" \
  && ok "fixture C: decision table rendered after --once" || bad "fixture C: header missing"
keep_after="$(wc -c < "$KEEP_LOG")"
[[ "$keep_before" == "$keep_after" ]] \
  && ok "fixture C: --once DRY spawned nothing" \
  || bad "fixture C: --once DRY spawned something (KEEP_LOG grew)"

result
(( FAIL == 0 )) || exit 1
exit 0