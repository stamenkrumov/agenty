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
# Fixtures:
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
#   D — git project + RUNNING session + seeded no-progress state, run with
#       `--once` LIVE (no WATCH_DRY_RUN): the autopark churn guard reaches
#       the kill stage and PARKS the board's single In Progress task. The
#       stub server records every PATCH/POST verbatim; both runners must
#       produce the same request log (block UUIDs normalized), state files,
#       watch.log and stdout. The spawn gate is closed (busy=1 >= cap=1) so
#       nothing spawns and the prompt-typing path stays out of the fixture.
#   E — plain project + RUNNING session + a conversation baseline, `--once`
#       LIVE with the spawn gate closed: the stuck guard (E1) and the stall
#       backstop (E2, WATCH_STUCK_MIN raised so it does not outrank the
#       stall) reclaim a session that never logged conversation work —
#       kill + rotated_at + PULL-pending, no board writes on either path.
#   F0 — the same interrupted-session shape as F but with the REPL display
#       anchored at the pane TOP (bottom-16 capture window all blank): the
#       oracle's pane_idle takes its window from the RAW capture and lets
#       $(...) strip the newlines → c="" → NOT idle. Neither runner may
#       recover this session. Pins the raw-window semantics the Go port got
#       wrong on 2026-12-09 (it stripped before windowing, called the pane
#       idle and recovered — see the paneIdle incident comment).
#   F — git project + idle fake-REPL session (died-mid-turn shape), `--once`
#       LIVE with WATCH_INTERRUPT_MIN=30 and the spawn gate closed: Monitor C
#       auto-recovers the interrupted session — recovery HANDOFF.md written
#       (conversation tail + pane task list + git state), INTERRUPTED log
#       line, kill, RECOVERING + "CONTINUE spawn pending (free KV slot /
#       one-per-pass)". The recovery HANDOFF content itself is compared
#       byte-for-byte (its wall-clock reconstruction timestamp normalized).
#   G — plain project, no session, `--once` LIVE with the spawn gate OPEN
#       (busy 0 < cap 1) and INTERACTIVE spawn mode (WATCH_NEW_SESSION_MODE
#       empty): the real spawn path end to end — AGENTY_BIN is a wrapper stub
#       that really creates a tmux session running a fake REPL, so do_spawn
#       runs its interactive tail for the first time in this suite: conv
#       baseline, MCP-settle wait, REPL-ready gate, chunked prompt send,
#       Enter, the session-scoped conv_prompt_fresh verify (wrap mode — the
#       claude 2.1.337 <pasted_content> shape, attempt-1 success) and the
#       spawn state tail. Both runners must produce the same KEEP_LOG spawn
#       line, watch.log, state files, stdout, and the SAME typed bytes in the
#       REPL's received-prompt record.
#   H — LOCA-25 session-name migration: two markerless live sessions — one
#       named by the NEW ag- derivation, one still carrying the pre-rename
#       lc- name — must be recognised identically: orphan recovery restores
#       both markers (byte-identical after normalizing the wall-clock
#       restored= line), with matching state files, watch.log lines and
#       --status output, and neither session is killed or double-spawned.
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

# LOCA-226: never inherit a git redirection — under the pre-commit hook (a
# worktree checkout) git exports GIT_DIR pointing at the worktree's gitdir
# inside the HOST repo; the fixture repos below (plain `git -C`, covered by
# this scrub and by tests/smoke.sh's entry scrub when run as its child) would
# then resolve against the host: fixture init/config/commit wrote into it
# (core.bare=true, identity t@e, orphan commits on the branch — the
# 2026-12-22 incident). tests/smoke.sh's worktree regression scenario pins
# the mechanism.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
      GIT_PREFIX GIT_CONFIG_PARAMETERS \
      GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE \
      GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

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
# LOCA-172: fixture runs get TMPDIR inside the suite — the watcher's prompt
# temp files (Go os.CreateTemp / oracle mktemp) and any fixture mktemp then
# land here and die with the SUITE cleanup trap, never in the real /tmp.
mkdir -p "$SUITE/tmp"
KEEP_LOG="$SUITE/keep.log"
REQ_LOG="$SUITE/req.log"   # board write log (PATCH/POST) — fixture D's parity target
cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  TMUX_TMPDIR="$SUITE/tmux" tmux kill-server 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- fake board+metrics
# Minimal stand-in for the paca REST API + vLLM /metrics: serves the fixture
# JSON under $SUITE/live, filters tasks by sprint_id/status_id query params.
# GETs are fixture-driven; PATCH/POST (the autopark write paths) are recorded
# verbatim into $SUITE/req.log and answered 200 so the runners proceed — a
# write during the read-only fixtures A–C is itself a failure (checked:
# req.log stays empty until fixture D truncates it for its live run).
mkdir -p "$SUITE/live" "$SUITE/tmux"
: > "$KEEP_LOG"
: > "$REQ_LOG"
cat > "$SUITE/stub_server.py" <<'PY'
import json, os, sys, urllib.parse, http.server, socketserver
LIVE = sys.argv[1]
PORTFILE = sys.argv[2]
REQLOG = sys.argv[3] if len(sys.argv) > 3 else None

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

    def _record(self, method):
        # LOCA-24 Phase 1 step 3: the autopark write paths (PATCH a task to
        # the Blocked lane, POST the audit comment) must be OBSERVED, not
        # refused — record every write verbatim (method, path, body) into the
        # request log for the differential comparison and answer 200 so the
        # runners proceed. The response body ends with a newline on purpose:
        # both runners leak it to stdout (curl / Go both inherit stdout — the
        # oracle's paca_api_m does not redirect), and a clean line keeps the
        # leaked bytes separate from the print_status header that follows.
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n).decode() if n > 0 else ""
        if REQLOG:
            with open(REQLOG, "a") as f:
                f.write("%s %s %s\n" % (method, self.path, body))
        self._raw(200, '{"success":true}\n')

    def do_PATCH(self):
        self._record("PATCH")

    def do_POST(self):
        self._record("POST")

class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

srv = S(("127.0.0.1", 0), H)
with open(PORTFILE, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$SUITE/stub_server.py" "$SUITE/live" "$SUITE/port" "$REQ_LOG" </dev/null >/dev/null 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do [[ -s "$SUITE/port" ]] && break; sleep 0.1; done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub HTTP server did not start"
  result; exit 1
fi
BASE_URL="http://127.0.0.1:$(cat "$SUITE/port")"

# fake `claude`: a renamed copy of python3 (session_state detects RUNNING via
# pstree matching a process named `claude`) — the same fixture as
# tests/watcher.sh. It used to be a copy of /bin/sleep, but GitHub's
# ubuntu-latest image ships /bin/sleep as a MULTI-CALL coreutils binary that
# dispatches on the invoked program name, so the renamed copy died at once on
# the runner host (LOCA-205, 2026-12-22 — full note in tests/watcher.sh).
# python3 is single-purpose (rename-safe on every host) and a preflight hard
# dependency of this suite; fake-sleep.py ignores SIGINT itself (the pane's
# `trap '' INT` covers the interpreter startup window; an ignored disposition
# survives exec(2)) and sleeps the scenario lifetime, replacing `sleep 600`.
cp "$(command -v python3)" "$SUITE/bin-claude"
cat > "$SUITE/fake-sleep.py" <<'EOF'
import signal, time
signal.signal(signal.SIGINT, signal.SIG_IGN)
time.sleep(600)
EOF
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
  sess="ag-${base}-${h}"   # LOCA-25: post-rename derivation (transitional lc-: fixture H)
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
write_marker "$projA" $((now - 600)) >/dev/null   # the echoed session name is unused here (no session); keep it off the suite's stdout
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
tmux_iso new-session -d -s "$sessB" -c "$projB" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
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
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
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
go_status()     { run_status "$GO_BIN" watch --status; }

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
    -e 's/[0-9]+s left/NS left/g' \
    -e 's|idle_run=[0-9]+/[0-9]+|idle_run=IR|g'   # LOCA-40 fixture J: the quiet-sample counter ticks once per --once run, so sequential oracle/go runs differ by however many passes ran between them (same clock-derived category as age/grace)
}

# ---------------------------------------------------------- build the Go port
if [[ ! -d "$GO_MOD" ]]; then
  bad "go/ module missing — the Go port is not written yet (TDD red)"
  result; exit 1
fi
GO_BIN="$SUITE/agenty-watch-go"
build_log="$SUITE/go-build.log"
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -o "$GO_BIN" ./cmd/agenty) > "$build_log" 2>&1; then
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
write_marker "$projC" $((nowC - 600)) >/dev/null   # echoed session name unused (no session); keep it off the suite's stdout
write_metrics 0 0

STATE_DIR="$SB/home/.local/state/agenty/watch"
# watch.log sits BESIDE the state dir (watch.sh 77: LOG_FILE=$LC_STATE/watch.log),
# not inside it — the DRY spawn lines land here.
LOG_PATH="$SB/home/.local/state/agenty/watch.log"
oracle_once() { run_status WATCH_DRY_RUN=1 WATCH_MAX_SESSIONS=4 bash "$WATCH_SH" --once; }
go_once()     { run_status WATCH_DRY_RUN=1 WATCH_MAX_SESSIONS=4 "$GO_BIN" watch --once; }

# Baseline = whatever the fixture A/B sections left behind (alpha's bare
# ensure_state file, beta's seeded state). reset_c restores exactly that.
cp -a "$STATE_DIR" "$SUITE/c-base"
reset_c() {
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/c-base/." "$STATE_DIR/"
}

# Log normalization: timestamps, and the prompt-file token in the spawn lines.
# LOCA-158 changed what each runner resolves, so the two log shapes must
# collapse to ONE token: the oracle still reads the seeded legacy file
# (frozen reference — `prompt=prompt-pull.md`, and the flattened line names
# its full path), while the Go port composes the catalog into a per-run
# `tmp.XXXXXXXX` file (same bytes, different name). Everything else must be
# byte-identical.
norm_log() {
  sed -E \
    -e 's/^\[[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\]/[TS]/' \
    -e 's#prompt=[^ ]*prompt-(pull|continue)\.md#prompt=TMP#g' \
    -e 's/prompt=tmp\.[A-Za-z0-9]+/prompt=TMP/g' \
    -e 's|flattened to ([0-9]+) chars from [^ ]+|flattened to \1 chars from TMP|g' \
    -e 's/life=[0-9]+s/life=LS/g'   # LOCA-40 fixture J: the no-op detector's life counter is wall-clock jitter between sequential runs
}
norm_state() { sed -E -e 's/"[0-9]{10}"/"TS"/g' -e 's/"idle_run": [0-9]+/"idle_run": IR/g'; }   # epoch-string values → TS; idle_run ticks per --once run (fixture J)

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

# The read-only fixtures must never have written to the board: --status and
# the DRY --once only GET (the autopark valve never armed — beta's retry
# deadline is still in the future). Fixture D truncates req.log below.
if [[ -s "$REQ_LOG" ]]; then
  bad "board writes during fixtures A–C: $(head -c 200 "$REQ_LOG" | tr '\n' ';')"
else
  ok "no board PATCH/POST during fixtures A–C (read-only contract holds)"
fi

# ------------------------------------- fixture D: autopark churn guard, LIVE
# The write half of the watcher, exercised for real: `--once` WITHOUT
# WATCH_DRY_RUN (DRY=0, SIM_STATE=1) against a seeded state that reaches the
# KILL stage of the handoff rotation — a RUNNING delta session (detached,
# watcher-owned), a fresh/stable/unconsumed HANDOFF.md, no repo progress
# (git_base == current fingerprint) and autopark_streak one short of the
# guard. The pass kills the session, bumps the streak to WATCH_AUTOPARK_STREAK
# and PARKS the board's single In Progress task: PATCH status → Blocked +
# BlockNote audit comment + the seven autopark_* state writes. Oracle and Go
# must produce the same request log (block UUIDs normalized — they come from
# the kernel's /proc/sys/kernel/random/uuid), state files, watch.log and
# stdout.
#
# Isolation: delta gets its OWN scan dir and board map (the alpha/beta/gamma
# fixtures must not leak into this pass — beta's seeded handoff would fire a
# live C-c), and the spawn gate is CLOSED (metrics busy=1 >= cap=1) so the
# kill lands on "rotated (killed) — CONTINUE pending (no free slot …)" and
# the prompt-typing spawn path stays out of the fixture.
projD="$SB/projects-d/delta"
mkdir -p "$SB/projects-d" "$projD"
git -C "$projD" init -q 2>/dev/null || git -C "$projD" init 2>/dev/null
printf 'seed\n' > "$projD/README.md"
git -C "$projD" add README.md 2>/dev/null
git -C "$projD" -c user.email=stub@test -c user.name=stub commit -qm seed >/dev/null 2>&1
nowD=$(date +%s)
startedD=$((nowD - 600))
sessD=$(write_marker "$projD" "$startedD")
# HANDOFF.md written AFTER the marker → fresh (H_MTIME > started); its hash
# is seeded as prev_handoff_hash (stable), consumed_hash is absent.
printf '# HANDOFF — delta\n\nAutopark churn-guard fixture.\n' > "$projD/HANDOFF.md"
tmux_iso new-session -d -s "$sessD" -c "$projD" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
for _ in $(seq 1 30); do
  tmux_iso list-panes -t "$sessD" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
  sleep 0.2
done
write_metrics 1 0   # gate closed: busy 1 >= cap 1 → no live spawn
jq -n --arg d "$projD" '{($d):"pid-test"}' > "$SB/boardmap-d.json"

# Seed inputs computed with the oracle's own pipelines: the handoff hash, and
# the git fingerprint (watch.sh 461–470: HEAD[:12] + sha256(porcelain minus
# HANDOFF.md/.agenty-*/.mcp)[:16] — HANDOFF.md and the marker are filtered,
# so the digest is over the empty string; computed, not assumed).
H_HASH_D=$(sha256sum "$projD/HANDOFF.md" | cut -d' ' -f1)
fp_pat='(^|/)HANDOFF\.md$|\.(agenty|local-claude)-|(^|/)\.mcp/'   # LOCA-14 transitional read-filter (mirrors watch.sh git_fingerprint)
GIT_FP_D="$(git -C "$projD" rev-parse HEAD | cut -c1-12)|$(git -C "$projD" status --porcelain | grep -vE "$fp_pat" | sha256sum | cut -c1-16)"

# Baseline = the post-C state (alpha/beta/gamma files, global.json); reset_d
# restores exactly that, re-seeds delta's state and recreates its tmux session
# (the previous run's kill stage destroyed it).
cp -a "$STATE_DIR" "$SUITE/d-base"
seed_d_state() {
  jq -n --arg p "$projD" --arg h "$H_HASH_D" --argjson st "$startedD" \
        --arg gb "$GIT_FP_D" --argjson g "$(( $(date +%s) - 200 ))" \
    '{project:$p, prev_handoff_hash:$h, spawned_marker_started:$st, git_base:$gb,
      gentle_at:$g, autopark_streak:2}' > "$(state_file "$projD")"
}
reset_d() {
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/d-base/." "$STATE_DIR/"
  seed_d_state
  : > "$REQ_LOG"
  tmux_iso kill-session -t "$sessD" 2>/dev/null || true
  tmux_iso new-session -d -s "$sessD" -c "$projD" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
  for _ in $(seq 1 30); do
    tmux_iso list-panes -t "$sessD" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
}
run_d() { # $1=command... — fixture D env: own scan dir + board map, LIVE (no WATCH_DRY_RUN)
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap-d.json" \
    WATCH_SCAN_DIRS="$SB/projects-d" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@"
}
# Request-log normalization: every audit-comment block carries a fresh kernel
# UUID; method, path and body bytes must otherwise be identical.
norm_req() { sed -E 's/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/UUID/g'; }

keep_before_d="$(wc -c < "$KEEP_LOG")"

reset_d
rc=0; run_d bash "$WATCH_SH" --once > "$SUITE/out-d-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture D: oracle --once exited 0" || bad "fixture D: oracle exited $rc"
[[ -f "$REQ_LOG" ]] && norm_req < "$REQ_LOG" > "$SUITE/req-d-oracle.txt" || : > "$SUITE/req-d-oracle.txt"
snapshot_state "$SUITE/state-d-oracle.txt"
dump_log "$SUITE/log-d-oracle.txt"
# Non-vacuity — before reset_d wipes the evidence: the park must have reached
# the board, the session must be dead and the state must say so.
if grep -qF 'PATCH /api/v1/projects/pid-test/tasks/t2 {"status_id":"st-blocked"}' "$SUITE/req-d-oracle.txt" \
   && grep -qF 'POST /api/v1/projects/pid-test/tasks/t2/activities/comments ' "$SUITE/req-d-oracle.txt"; then
  ok "fixture D: oracle parked t2 live (PATCH status + POST audit comment recorded)"
else
  bad "fixture D: no park on the board after oracle --once (scenario vacuous): $(head -c 300 "$SUITE/req-d-oracle.txt" | tr '\n' ';')"
fi
if grep -qF 'parked after 3 consecutive deferral rotations' "$SUITE/req-d-oracle.txt" \
   && grep -qF 'after 7200s when the retry window elapses' "$SUITE/req-d-oracle.txt"; then
  ok "fixture D: audit comment carries the streak + retry math"
else
  bad "fixture D: audit comment text missing/wrong (streak or retry note)"
fi
tmux_iso has-session -t "$sessD" 2>/dev/null \
  && bad "fixture D: oracle left the session alive (kill stage not reached)" \
  || ok "fixture D: oracle killed the session (kill stage live)"
v="$(state_get "$projD" autopark_task)"
[[ "$v" == "t2" ]] && ok "fixture D: oracle recorded the park in state" \
  || bad "fixture D: autopark_task='$v' after oracle run (expected t2)"
if grep -qF "killed $sessD (handoff left: ${H_HASH_D:0:8})" "$SUITE/log-d-oracle.txt" \
   && grep -qF "autopark: parked task t2 ('In flight item') to the Blocked lane after 3 no-progress rotations (count=1, auto-retry in 7200s)" "$SUITE/log-d-oracle.txt"; then
  ok "fixture D: oracle log carries the kill + autopark lines"
else
  bad "fixture D: oracle log missing kill/autopark lines: $(sed -n '1,8p' "$SUITE/log-d-oracle.txt" | tr '\n' ';')"
fi

reset_d
rc=0; run_d "$GO_BIN" watch --once > "$SUITE/out-d-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture D: go --once exited 0" || bad "fixture D: go exited $rc"
[[ -f "$REQ_LOG" ]] && norm_req < "$REQ_LOG" > "$SUITE/req-d-go.txt" || : > "$SUITE/req-d-go.txt"
snapshot_state "$SUITE/state-d-go.txt"
dump_log "$SUITE/log-d-go.txt"
# Go-side non-vacuity: the go run must have parked too (the diffs below prove
# its writes are the SAME writes).
if grep -qF 'PATCH /api/v1/projects/pid-test/tasks/t2 {"status_id":"st-blocked"}' "$SUITE/req-d-go.txt"; then
  ok "fixture D: go parked t2 live (PATCH recorded)"
else
  bad "fixture D: go wrote no park: $(head -c 300 "$SUITE/req-d-go.txt" | tr '\n' ';')"
fi
tmux_iso has-session -t "$sessD" 2>/dev/null \
  && bad "fixture D: go left the session alive" \
  || ok "fixture D: go killed the session"
v="$(state_get "$projD" autopark_task)"
[[ "$v" == "t2" ]] && ok "fixture D: go recorded the park in state" \
  || bad "fixture D: autopark_task='$v' after go run (expected t2)"
# The parity itself — request log (the writes), state files, watch.log, stdout.
if diff -u "$SUITE/req-d-oracle.txt" "$SUITE/req-d-go.txt" > "$SUITE/diff-d-req.txt"; then
  ok "fixture D: go's board writes match the oracle byte-for-byte (UUIDs normalized)"
else
  bad "fixture D: board writes differ: $(sed -n '1,20p' "$SUITE/diff-d-req.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-d-oracle.txt" "$SUITE/state-d-go.txt" > "$SUITE/diff-d-state.txt"; then
  ok "fixture D: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture D state drift: $(sed -n '1,20p' "$SUITE/diff-d-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-d-oracle.txt" "$SUITE/log-d-go.txt" > "$SUITE/diff-d-log.txt"; then
  ok "fixture D: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture D watch.log differs: $(sed -n '1,20p' "$SUITE/diff-d-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u <(norm < "$SUITE/out-d-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-d-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-d-out.txt"; then
  ok "fixture D: go --once output matches the oracle (row set)"
else
  bad "fixture D stdout differs: $(sed -n '1,20p' "$SUITE/diff-d-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -qF 'rotated (killed) — CONTINUE pending (no free slot (busy 1/1))' "$SUITE/out-d-go.txt" \
  && ok "fixture D: gate-closed NEXT_ACTION rendered" || bad "fixture D: gate-closed NEXT_ACTION missing"
keep_after_d="$(wc -c < "$KEEP_LOG")"
[[ "$keep_before_d" == "$keep_after_d" ]] \
  && ok "fixture D: closed spawn gate held (nothing spawned)" \
  || bad "fixture D: something spawned despite the closed gate (KEEP_LOG grew)"

# --------------------------------- fixture E: stuck + stall reclaim, LIVE
# The two last-resort kill paths, both gate-closed like fixture D (the
# metrics are still busy=1): a RUNNING session whose conversation dir never
# changed since the seeded spawn baseline. E1 (stuck): older than
# WATCH_STUCK_MIN (10 m), no markers — the prompt was never submitted;
# reclaim = kill + rotated_at + PULL-pending. E2 (stall): same shape, older
# still (150 m > WATCH_STALL_MIN 120 m) but run with WATCH_STUCK_MIN=200 so
# the stuck guard does not outrank the stall backstop. Neither path writes
# to the board (the gate closes before any spawn; the autopark streak block
# lives only in the handoff branch).
#
# The conversation baseline is what makes the guards fire: conv_dir_fresh
# compares `find … -printf '%s %f\n' | sort` against the seeded baseline and
# fails OPEN on an empty baseline, so the fixture creates one .jsonl and
# seeds its exact fingerprint — equal ⇒ "not fresh" ⇒ reclaim.
projE="$SB/projects-e/epsilon"
mkdir -p "$SB/projects-e" "$projE"
escE="${projE//\//-}"
mkdir -p "$SB/home/.claude/projects/$escE"
printf '{"type":"user","message":{"role":"user"}}\n' > "$SB/home/.claude/projects/$escE/conv1.jsonl"
CONV_FP_E=$(find "$SB/home/.claude/projects/$escE" -maxdepth 1 -name '*.jsonl' -printf '%s %f\n' | sort)
jq -n --arg e "$projE" '{($e):"pid-test"}' > "$SB/boardmap-e.json"   # unused by these paths; kept for env completeness
nowE=$(date +%s)
sessE=$(write_marker "$projE" $((nowE - 900)))
write_metrics 1 0   # gate closed (as fixture D left it; restated for self-documentation)

run_e() { # $1=command... — fixture E env: own scan dir; leading args can override knobs (WATCH_STUCK_MIN)
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap-e.json" \
    WATCH_SCAN_DIRS="$SB/projects-e" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@"
}
seed_e_state() { # $1=started_epoch
  jq -n --arg p "$projE" --argjson st "$1" --arg cb "$CONV_FP_E" \
    '{project:$p, spawned_marker_started:$st, conv_baseline:$cb}' > "$(state_file "$projE")"
}
reset_e() { # $1=started_epoch — restore the shared baseline, re-marker/re-seed epsilon, recreate its session
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/d-base/." "$STATE_DIR/"
  write_marker "$projE" "$1" >/dev/null
  seed_e_state "$1"
  : > "$REQ_LOG"
  tmux_iso kill-session -t "$sessE" 2>/dev/null || true
  tmux_iso new-session -d -s "$sessE" -c "$projE" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
  for _ in $(seq 1 30); do
    tmux_iso list-panes -t "$sessE" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
}
keep_before_e="$(wc -c < "$KEEP_LOG")"

# ---- E1: stuck reclaim (age > WATCH_STUCK_MIN, conversation never fresh)
startedE1=$(( $(date +%s) - 900 ))
reset_e "$startedE1"
rc=0; run_e bash "$WATCH_SH" --once > "$SUITE/out-e1-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture E1: oracle --once exited 0" || bad "fixture E1: oracle exited $rc"
snapshot_state "$SUITE/state-e1-oracle.txt"
dump_log "$SUITE/log-e1-oracle.txt"
tmux_iso has-session -t "$sessE" 2>/dev/null \
  && bad "fixture E1: oracle left the session alive (stuck guard not reached)" \
  || ok "fixture E1: oracle killed the stuck session"
grep -qF "reclaimed stuck session $sessE (RUNNING but no prompt submitted for >10m)" "$SUITE/log-e1-oracle.txt" \
  && ok "fixture E1: oracle log carries the stuck reclaim line" \
  || bad "fixture E1: stuck reclaim log line missing: $(sed -n '1,8p' "$SUITE/log-e1-oracle.txt" | tr '\n' ';')"
v="$(state_get "$projE" rotated_at)"
[[ -n "$v" ]] && ok "fixture E1: oracle wrote rotated_at" || bad "fixture E1: rotated_at missing after oracle run"

reset_e "$startedE1"
rc=0; run_e "$GO_BIN" watch --once > "$SUITE/out-e1-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture E1: go --once exited 0" || bad "fixture E1: go exited $rc"
snapshot_state "$SUITE/state-e1-go.txt"
dump_log "$SUITE/log-e1-go.txt"
tmux_iso has-session -t "$sessE" 2>/dev/null \
  && bad "fixture E1: go left the session alive" || ok "fixture E1: go killed the stuck session"
v="$(state_get "$projE" rotated_at)"
[[ -n "$v" ]] && ok "fixture E1: go wrote rotated_at" || bad "fixture E1: rotated_at missing after go run"
if diff -u <(norm < "$SUITE/out-e1-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-e1-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-e1-out.txt"; then
  ok "fixture E1: go --once output matches the oracle (row set)"
else
  bad "fixture E1 stdout differs: $(sed -n '1,20p' "$SUITE/diff-e1-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-e1-oracle.txt" "$SUITE/state-e1-go.txt" > "$SUITE/diff-e1-state.txt"; then
  ok "fixture E1: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture E1 state drift: $(sed -n '1,20p' "$SUITE/diff-e1-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-e1-oracle.txt" "$SUITE/log-e1-go.txt" > "$SUITE/diff-e1-log.txt"; then
  ok "fixture E1: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture E1 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-e1-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -qF 'reclaimed stuck session — PULL pending (no free slot (busy 1/1))' "$SUITE/out-e1-go.txt" \
  && ok "fixture E1: gate-closed NEXT_ACTION rendered" || bad "fixture E1: gate-closed NEXT_ACTION missing"

# ---- E2: stall backstop (age > WATCH_STALL_MIN, stuck guard disarmed by
#      WATCH_STUCK_MIN=200 so the stall branch is the one that fires)
startedE2=$(( $(date +%s) - 9000 ))
reset_e "$startedE2"
rc=0; run_e WATCH_STUCK_MIN=200 bash "$WATCH_SH" --once > "$SUITE/out-e2-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture E2: oracle --once exited 0" || bad "fixture E2: oracle exited $rc"
snapshot_state "$SUITE/state-e2-oracle.txt"
dump_log "$SUITE/log-e2-oracle.txt"
tmux_iso has-session -t "$sessE" 2>/dev/null \
  && bad "fixture E2: oracle left the session alive (stall guard not reached)" \
  || ok "fixture E2: oracle killed the stalled session"
grep -qF "reclaimed stalled session $sessE (RUNNING, no markers, no conversation activity for >120m)" "$SUITE/log-e2-oracle.txt" \
  && ok "fixture E2: oracle log carries the stall reclaim line" \
  || bad "fixture E2: stall reclaim log line missing: $(sed -n '1,8p' "$SUITE/log-e2-oracle.txt" | tr '\n' ';')"
v="$(state_get "$projE" rotated_at)"
[[ -n "$v" ]] && ok "fixture E2: oracle wrote rotated_at" || bad "fixture E2: rotated_at missing after oracle run"

reset_e "$startedE2"
rc=0; run_e WATCH_STUCK_MIN=200 "$GO_BIN" watch --once > "$SUITE/out-e2-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture E2: go --once exited 0" || bad "fixture E2: go exited $rc"
snapshot_state "$SUITE/state-e2-go.txt"
dump_log "$SUITE/log-e2-go.txt"
tmux_iso has-session -t "$sessE" 2>/dev/null \
  && bad "fixture E2: go left the session alive" || ok "fixture E2: go killed the stalled session"
v="$(state_get "$projE" rotated_at)"
[[ -n "$v" ]] && ok "fixture E2: go wrote rotated_at" || bad "fixture E2: rotated_at missing after go run"
if diff -u <(norm < "$SUITE/out-e2-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-e2-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-e2-out.txt"; then
  ok "fixture E2: go --once output matches the oracle (row set)"
else
  bad "fixture E2 stdout differs: $(sed -n '1,20p' "$SUITE/diff-e2-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-e2-oracle.txt" "$SUITE/state-e2-go.txt" > "$SUITE/diff-e2-state.txt"; then
  ok "fixture E2: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture E2 state drift: $(sed -n '1,20p' "$SUITE/diff-e2-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-e2-oracle.txt" "$SUITE/log-e2-go.txt" > "$SUITE/diff-e2-log.txt"; then
  ok "fixture E2: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture E2 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-e2-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -qF 'reclaimed stalled session — PULL pending (no free slot (busy 1/1))' "$SUITE/out-e2-go.txt" \
  && ok "fixture E2: gate-closed NEXT_ACTION rendered" || bad "fixture E2: gate-closed NEXT_ACTION missing"
keep_after_e="$(wc -c < "$KEEP_LOG")"
[[ "$keep_before_e" == "$keep_after_e" ]] \
  && ok "fixture E: closed spawn gate held (nothing spawned)" \
  || bad "fixture E: something spawned despite the closed gate (KEEP_LOG grew)"

# ------------------------ fixture F: Monitor C recovery, LIVE (interrupted)
# A watcher-owned session that died mid-turn and sits back at an EMPTY input
# box: pane_idle (static fake-REPL display, BOTTOM-anchored so the bottom-16
# capture window carries content — empty ❯ line 3 rows from the bottom, task
# glyphs, no busy markers; a TOP-anchored display would leave the window all
# blank and read as NOT idle — that contract is fixture F0 above), conv_quiet
# (the only .jsonl was touched an hour ago, older
# than WATCH_INTERRUPT_MIN=30), no R/D descendants of the pane, did_work
# (seeded conv_baseline is a ghost — the conversation dir DID change since
# spawn, so the stuck guard's territory is ruled out) and zero marker
# triggers (no HANDOFF/.agenty-done/.agenty-mcp-stale). The pass must write a
# recovery HANDOFF.md (conversation tail via the jq mirror, pane task list,
# git branch/status/log5), log the INTERRUPTED line, kill the session, and
# render RECOVERING + "CONTINUE spawn pending (free KV slot / one-per-pass)"
# — with the spawn gate still closed (busy 1/1) nothing spawns, and the board
# stays untouched (recovery is a local-only path).
#
# The pane runs fake-repl-f.sh: it prints a static idle display, then execs
# the bin-claude fixture (a renamed python3 copy) so session_state's pstree
# grep sees RUNNING
# (a bare python/bash pane would read as EXITED — zombie reclaim, not Monitor
# C; the same bin-claude trick fixtures B/D/E use). Nothing is ever typed
# into this pane (the gate is closed), so no input loop is needed — unlike
# tests/watcher.sh's fake-repl.py, which exists for the typed-prompt path.
#
# The git repo is created ONCE and never re-inited between runs: the recovery
# HANDOFF embeds `git log --oneline` (commit hashes) — re-initing would change
# them between the two runs and break byte parity. reset_f must delete the
# previous run's recovery HANDOFF.md: a leftover would flip H_PRESENT and the
# hash inputs of the next run (a fresh unconsumed handoff is Monitor A's
# trigger, not Monitor C's).
projF="$SB/projects-f/zeta"
mkdir -p "$SB/projects-f" "$projF"
git -C "$projF" init -q 2>/dev/null || git -C "$projF" init 2>/dev/null
printf 'seed\n' > "$projF/README.md"
printf 'stray\n' > "$projF/stray.txt"   # untracked → the HANDOFF git-status block is non-empty
git -C "$projF" add README.md 2>/dev/null
git -C "$projF" -c user.email=stub@test -c user.name=stub commit -qm seed >/dev/null 2>&1
nowF=$(date +%s)
startedF=$((nowF - 300))   # recent: the stuck/stall guards stay quiet regardless of conv state
sessF=$(write_marker "$projF" "$startedF")
# Conversation log — deterministic content (one user message >10 chars, two
# assistant text blocks >20 chars → the 2-block join and the tail cuts are
# both exercised), mtime pinned an hour back: conv_quiet (>= 30 min) and the
# act_ts stamped into the HANDOFF are deterministic across the two runs.
escF="${projF//\//-}"
mkdir -p "$SB/home/.claude/projects/$escF"
cat > "$SB/home/.claude/projects/$escF/conv-f.jsonl" <<'EOF'
{"type":"user","message":{"role":"user","content":"fixture F: please continue the parity work"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"First assistant block — over twenty characters, so the recovery handoff captures it verbatim."}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Second assistant block — the two-block join and the 2500-byte tail cut are both covered here."}]}}
EOF
touch -d "@$((nowF - 3600))" "$SB/home/.claude/projects/$escF/conv-f.jsonl"
write_metrics 1 0   # gate closed: busy 1 >= cap 1 → recovery never spawns in-pass
jq -n --arg z "$projF" '{($z):"pid-test"}' > "$SB/boardmap-f.json"

# The pane display comes in four shapes (fixtures F0, F, F1/F3, F2):
#   top    — display at the pane TOP: the bottom-16 capture window is all
#            blank lines. The oracle windowizes the RAW capture and lets
#            $(...) strip the window's newlines → c="" → NOT idle, even
#            though the pane's top carries content. Neither runner may
#            recover this session (F0 — pins the raw-window semantics).
#   bottom — display bottom-anchored like the real REPL: title + task glyphs
#            inside the window, ❯ exactly 3 lines from the bottom, footer
#            last, no busy markers → pane_idle passes and the pane task
#            capture (grep 'tasks? done|✔|⏳|✳|◼|◻') picks up the glyph lines.
#   done   (LOCA-263, F1/F3) — the bottom shape WITH the persistent
#            turn-completion summary real Claude Code leaves in history
#            above the idle input box ("✻ Cooked for 1m 31s · done
#            12:11 AM", row 20 — inside the window). The 2026-12-30
#            incident shape: the whole-window ✻ marker scan read it as
#            live activity and Monitor C skipped the idle session for
#            2h23m without logging a word. pane_idle must filter the
#            adapter's idle-done-line ("· done ") out of the marker scan.
#   live   (LOCA-263, F2) — the bottom shape with a LIVE turn line
#            ("✻ Baking for 5m 12s", NO "· done " token): a genuinely
#            working session that must never read as idle — the filter
#            must not drop it.
# All layouts are exactly 24 lines with NO trailing newline — the cursor
# must never move past the last line, or tmux scrolls the pane and shifts
# the layout by one. bin-claude (the python3 copy) keeps session_state's
# pstree grep on RUNNING in every mode.
cat > "$SUITE/fake-repl-f.sh" <<EOF
#!/usr/bin/env bash
mode="\${1:-bottom}"
trap '' INT
if [[ "\$mode" == top ]]; then
  printf 'fake claude (test REPL — fixture F)\n\n✔ seed commit\n⏳ fixture F in flight\n\n❯ \n⏵⏵ bypass permissions on · shift+tab to cycle'
elif [[ "\$mode" == done || "\$mode" == live ]]; then
  # 8 blank (1-8), title (9), blank (10), ✔ (11), ⏳ (12), 7 blank (13-19),
  # turn line (20), blank (21), ❯ (22 = window line 14, 3 rows from the
  # bottom), blank (23), footer (24).
  row20='✻ Cooked for 1m 31s · done 12:11 AM'
  [[ "\$mode" == live ]] && row20='✻ Baking for 5m 12s'
  printf '\n%.0s' {1..8}
  printf 'fake claude (test REPL — fixture F)\n\n✔ seed commit\n⏳ fixture F in flight\n'
  printf '\n%.0s' {1..7}
  printf '%s\n\n❯ \n\n⏵⏵ bypass permissions on · shift+tab to cycle' "\$row20"
else
  # 8 blank (1-8), title (9), blank (10), ✔ (11), ⏳ (12), 9 blank (13-21),
  # ❯ (22), blank (23), footer (24).
  printf '\n%.0s' {1..8}
  printf 'fake claude (test REPL — fixture F)\n\n✔ seed commit\n⏳ fixture F in flight\n'
  printf '\n%.0s' {1..9}
  printf '❯ \n\n⏵⏵ bypass permissions on · shift+tab to cycle'
fi
exec "$SUITE/bin-claude" "$SUITE/fake-sleep.py"
EOF
chmod +x "$SUITE/fake-repl-f.sh"

run_f() { # $1=command... — fixture F env: own scan dir + board map, LIVE, interrupt detection ON (30 min)
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap-f.json" \
    WATCH_SCAN_DIRS="$SB/projects-f" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=30 WATCH_NEW_SESSION_MODE=-p \
    "$@"
}
seed_f_state() {
  jq -n --arg p "$projF" --argjson st "$startedF" \
    '{project:$p, spawned_marker_started:$st, conv_baseline:"999 ghost.jsonl"}' \
    > "$(state_file "$projF")"
}
reset_f() { # $1 = pane display mode: top|bottom|done|live (see fake-repl-f.sh)
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/d-base/." "$STATE_DIR/"
  rm -f "$projF/HANDOFF.md"
  write_marker "$projF" "$startedF" >/dev/null
  seed_f_state
  : > "$REQ_LOG"
  tmux_iso kill-session -t "$sessF" 2>/dev/null || true
  tmux_iso new-session -d -s "$sessF" -c "$projF" "$SUITE/fake-repl-f.sh" "${1:-bottom}"
  for _ in $(seq 1 30); do
    tmux_iso list-panes -t "$sessF" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  # pane_pid exists before the pane's script has printed — let the display
  # land so both runners capture the same bytes (the Go binary starts fast).
  sleep 1
}
# The recovery HANDOFF embeds the wall-clock reconstruction timestamp — the
# ONLY run-varying byte in it (act_ts comes from the pinned jsonl mtime);
# normalize that one line, compare everything else byte-for-byte.
norm_recovery() {
  sed -E 's/^> [0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} from the conversation log/> TS from the conversation log/'
}

# ----------------- fixture F0: pane_idle's empty-window contract (top anchor)
# Same interrupted-session shape as fixture F, but the REPL display is
# anchored at the pane TOP: the bottom-16 capture window is all blank lines.
# The oracle's pane_idle takes its window from the RAW capture and lets
# $(...) strip the window's newlines → c="" → NOT idle (an empty capture,
# not "idle with content"). Neither runner may touch this session: no
# HANDOFF.md, no kill, the no-trigger NEXT_ACTION stands. This fixture went
# in RED on 2026-12-09: the Go port stripped trailing newlines from the
# whole capture BEFORE windowing, read the top content as an idle window
# and recovered a session the oracle leaves alone — see the paneIdle
# incident comment in go/cmd/agenty/probe.go.
reset_f top
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f0-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F0: oracle --once exited 0" || bad "fixture F0: oracle exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F0: oracle left the session alone (empty window ≠ idle)" \
  || bad "fixture F0: oracle reclaimed the session despite the empty window"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F0: oracle wrote a recovery HANDOFF.md (window contract broken)" \
  || ok "fixture F0: no recovery HANDOFF.md (oracle)"
snapshot_state "$SUITE/state-f0-oracle.txt"
dump_log "$SUITE/log-f0-oracle.txt"
# LOCA-263 AC2: the skip is no longer silent — the reason lands in watch.log.
grep -qF "INTERRUPTED-check skip $sessF: pane-not-idle" "$SUITE/log-f0-oracle.txt" \
  && ok "fixture F0: oracle logged the Monitor C skip reason (pane-not-idle)" \
  || bad "fixture F0: oracle skipped recovery with NO logged reason (LOCA-263 AC2)"

reset_f top
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f0-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F0: go --once exited 0" || bad "fixture F0: go exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F0: go left the session alone (empty window ≠ idle)" \
  || bad "fixture F0: go reclaimed the session despite the empty window"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F0: go wrote a recovery HANDOFF.md (raw-window strip diverged)" \
  || ok "fixture F0: no recovery HANDOFF.md (go)"
snapshot_state "$SUITE/state-f0-go.txt"
dump_log "$SUITE/log-f0-go.txt"
grep -qF "INTERRUPTED-check skip $sessF: pane-not-idle" "$SUITE/log-f0-go.txt" \
  && ok "fixture F0: go logged the Monitor C skip reason (pane-not-idle)" \
  || bad "fixture F0: go skipped recovery with NO logged reason (LOCA-263 AC2)"
if diff -u <(norm < "$SUITE/out-f0-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-f0-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-f0-out.txt"; then
  ok "fixture F0: go --once output matches the oracle (row set)"
else
  bad "fixture F0 stdout differs: $(sed -n '1,20p' "$SUITE/diff-f0-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-f0-oracle.txt" "$SUITE/state-f0-go.txt" > "$SUITE/diff-f0-state.txt"; then
  ok "fixture F0: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture F0 state drift: $(sed -n '1,20p' "$SUITE/diff-f0-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-f0-oracle.txt" "$SUITE/log-f0-go.txt" > "$SUITE/diff-f0-log.txt"; then
  ok "fixture F0: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture F0 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-f0-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

keep_before_f="$(wc -c < "$KEEP_LOG")"

reset_f bottom
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F: oracle --once exited 0" || bad "fixture F: oracle exited $rc"
if [[ -f "$projF/HANDOFF.md" ]] && grep -qF '# HANDOFF — recovery after interrupted session' "$projF/HANDOFF.md"; then
  ok "fixture F: oracle wrote the recovery HANDOFF.md (recovery branch reached)"
else
  bad "fixture F: no recovery HANDOFF.md after oracle run (scenario vacuous)"
fi
if grep -qF 'First assistant block' "$projF/HANDOFF.md" && grep -qxF -- '---' "$projF/HANDOFF.md" \
   && grep -qF 'Second assistant block' "$projF/HANDOFF.md" \
   && grep -qF 'fixture F: please continue the parity work' "$projF/HANDOFF.md"; then
  ok "fixture F: oracle HANDOFF carries the conversation tail (2-block join + last user message)"
else
  bad "fixture F: conversation tail missing/wrong in oracle HANDOFF.md"
fi
if grep -qF '## Task list at interruption (pane capture)' "$projF/HANDOFF.md" \
   && grep -qF '✔ seed commit' "$projF/HANDOFF.md" && grep -qF '⏳ fixture F in flight' "$projF/HANDOFF.md"; then
  ok "fixture F: oracle HANDOFF carries the pane task list"
else
  bad "fixture F: pane task-list section missing in oracle HANDOFF.md"
fi
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F: oracle left the session alive (recovery kill not reached)" \
  || ok "fixture F: oracle killed the interrupted session"
snapshot_state "$SUITE/state-f-oracle.txt"
dump_log "$SUITE/log-f-oracle.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f-oracle.md" 2>/dev/null
if grep -qF "INTERRUPTED session detected + auto-recovered: $sessF idle at REPL, no work for >30m, no marker" "$SUITE/log-f-oracle.txt" \
   && grep -qF 'recovery HANDOFF.md written' "$SUITE/log-f-oracle.txt"; then
  ok "fixture F: oracle log carries the INTERRUPTED + recovery lines"
else
  bad "fixture F: oracle log missing recovery lines: $(sed -n '1,8p' "$SUITE/log-f-oracle.txt" | tr '\n' ';')"
fi
v="$(state_get "$projF" prev_handoff_hash)"
[[ -z "$v" ]] && ok "fixture F: prev_handoff_hash rewritten empty (recovery HANDOFF not hashed)" \
  || bad "fixture F: prev_handoff_hash='$v' after oracle run (expected empty)"
if [[ -s "$REQ_LOG" ]]; then
  bad "fixture F: oracle wrote to the board during recovery: $(head -c 200 "$REQ_LOG" | tr '\n' ';')"
else
  ok "fixture F: no board writes during recovery (local-only path)"
fi

reset_f bottom
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F: go --once exited 0" || bad "fixture F: go exited $rc"
if [[ -f "$projF/HANDOFF.md" ]] && grep -qF '# HANDOFF — recovery after interrupted session' "$projF/HANDOFF.md"; then
  ok "fixture F: go wrote the recovery HANDOFF.md"
else
  bad "fixture F: no recovery HANDOFF.md after go run"
fi
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F: go left the session alive" \
  || ok "fixture F: go killed the interrupted session"
snapshot_state "$SUITE/state-f-go.txt"
dump_log "$SUITE/log-f-go.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f-go.md" 2>/dev/null
if [[ -s "$REQ_LOG" ]]; then
  bad "fixture F: go wrote to the board during recovery"
else
  ok "fixture F: go made no board writes"
fi
if diff -u <(norm < "$SUITE/out-f-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-f-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-f-out.txt"; then
  ok "fixture F: go --once output matches the oracle (row set)"
else
  bad "fixture F stdout differs: $(sed -n '1,20p' "$SUITE/diff-f-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-f-oracle.txt" "$SUITE/state-f-go.txt" > "$SUITE/diff-f-state.txt"; then
  ok "fixture F: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture F state drift: $(sed -n '1,20p' "$SUITE/diff-f-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-f-oracle.txt" "$SUITE/log-f-go.txt" > "$SUITE/diff-f-log.txt"; then
  ok "fixture F: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture F watch.log differs: $(sed -n '1,20p' "$SUITE/diff-f-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/handoff-f-oracle.md" "$SUITE/handoff-f-go.md" > "$SUITE/diff-f-handoff.txt"; then
  ok "fixture F: recovery HANDOFF.md content matches the oracle byte-for-byte (timestamp normalized)"
else
  bad "fixture F recovery HANDOFF differs: $(sed -n '1,20p' "$SUITE/diff-f-handoff.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -qF 'interrupted session killed — recovery handoff written; CONTINUE spawn pending (free KV slot / one-per-pass)' "$SUITE/out-f-go.txt" \
  && ok "fixture F: RECOVERING NEXT_ACTION rendered" || bad "fixture F: recovery NEXT_ACTION missing"
keep_after_f="$(wc -c < "$KEEP_LOG")"
[[ "$keep_before_f" == "$keep_after_f" ]] \
  && ok "fixture F: closed spawn gate held (nothing spawned)" \
  || bad "fixture F: something spawned despite the closed gate (KEEP_LOG grew)"

# ---------------- fixture F1: LOCA-263 — the persistent completion line
# (the 2026-12-30 incident shape). The pane carries the "✻ … · done …"
# turn-completion summary that real Claude Code leaves PERSISTING in history
# above the idle input box — inside the bottom-16 window. Both runners'
# pane_idle grepped the WHOLE window for the ✻ marker, so the session read
# as never-idle and Monitor C silently skipped it for 2h23m (value-screener,
# 2026-12-30 — the incident this fixture pins). The completion line is a
# FINISHED-turn summary: pane_idle must drop the lines carrying the
# adapter's idle-done-line ("· done ") from the marker scan — and recover
# the session exactly like fixture F.
reset_f done
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f1-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F1: oracle --once exited 0" || bad "fixture F1: oracle exited $rc"
if [[ -f "$projF/HANDOFF.md" ]] && grep -qF '# HANDOFF — recovery after interrupted session' "$projF/HANDOFF.md"; then
  ok "fixture F1: oracle recovered the completion-line session (recovery branch reached)"
else
  bad "fixture F1: oracle left the incident session unrecovered (the persistent ✻ line read as live activity)"
fi
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F1: oracle left the session alive" \
  || ok "fixture F1: oracle killed the interrupted session"
snapshot_state "$SUITE/state-f1-oracle.txt"
dump_log "$SUITE/log-f1-oracle.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f1-oracle.md" 2>/dev/null
grep -qF "INTERRUPTED session detected + auto-recovered: $sessF idle at REPL, no work for >30m, no marker" "$SUITE/log-f1-oracle.txt" \
  && ok "fixture F1: oracle log carries the INTERRUPTED line" \
  || bad "fixture F1: oracle log missing the INTERRUPTED line"

reset_f done
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f1-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F1: go --once exited 0" || bad "fixture F1: go exited $rc"
[[ -f "$projF/HANDOFF.md" ]] \
  && ok "fixture F1: go wrote the recovery HANDOFF.md" \
  || bad "fixture F1: no recovery HANDOFF.md after go run"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F1: go left the session alive" \
  || ok "fixture F1: go killed the interrupted session"
snapshot_state "$SUITE/state-f1-go.txt"
dump_log "$SUITE/log-f1-go.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f1-go.md" 2>/dev/null
if diff -u <(norm < "$SUITE/out-f1-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-f1-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-f1-out.txt"; then
  ok "fixture F1: go --once output matches the oracle (row set)"
else
  bad "fixture F1 stdout differs: $(sed -n '1,20p' "$SUITE/diff-f1-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-f1-oracle.txt" "$SUITE/state-f1-go.txt" > "$SUITE/diff-f1-state.txt"; then
  ok "fixture F1: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture F1 state drift: $(sed -n '1,20p' "$SUITE/diff-f1-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-f1-oracle.txt" "$SUITE/log-f1-go.txt" > "$SUITE/diff-f1-log.txt"; then
  ok "fixture F1: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture F1 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-f1-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/handoff-f1-oracle.md" "$SUITE/handoff-f1-go.md" > "$SUITE/diff-f1-handoff.txt"; then
  ok "fixture F1: recovery HANDOFF.md content matches the oracle byte-for-byte (timestamp normalized)"
else
  bad "fixture F1 recovery HANDOFF differs: $(sed -n '1,20p' "$SUITE/diff-f1-handoff.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ------------- fixture F2: LOCA-263 — a LIVE turn line is never an idle
# session (the no-false-positive side of the fix). The window carries
# "✻ Baking for 5m 12s" — a mid-turn spinner line with NO "· done " token:
# the completion-line filter must NOT drop it, both runners keep judging the
# session not-idle, and — the LOCA-263 AC2 half — the skip is LOGGED with
# its reason (pane-not-idle) instead of passing silently.
reset_f live
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f2-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F2: oracle --once exited 0" || bad "fixture F2: oracle exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F2: oracle left the live session alone" \
  || bad "fixture F2: oracle reclaimed a session with a live ✻ turn line (false positive)"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F2: oracle wrote a recovery HANDOFF.md for a working session" \
  || ok "fixture F2: no recovery HANDOFF.md (oracle)"
snapshot_state "$SUITE/state-f2-oracle.txt"
dump_log "$SUITE/log-f2-oracle.txt"
grep -qF "INTERRUPTED-check skip $sessF: pane-not-idle" "$SUITE/log-f2-oracle.txt" \
  && ok "fixture F2: oracle logged the skip reason (pane-not-idle)" \
  || bad "fixture F2: oracle skipped recovery with NO logged reason (LOCA-263 AC2)"

reset_f live
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f2-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F2: go --once exited 0" || bad "fixture F2: go exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F2: go left the live session alone" \
  || bad "fixture F2: go reclaimed a session with a live ✻ turn line (false positive)"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F2: go wrote a recovery HANDOFF.md for a working session" \
  || ok "fixture F2: no recovery HANDOFF.md (go)"
snapshot_state "$SUITE/state-f2-go.txt"
dump_log "$SUITE/log-f2-go.txt"
grep -qF "INTERRUPTED-check skip $sessF: pane-not-idle" "$SUITE/log-f2-go.txt" \
  && ok "fixture F2: go logged the skip reason (pane-not-idle)" \
  || bad "fixture F2: go skipped recovery with NO logged reason (LOCA-263 AC2)"
if diff -u <(norm < "$SUITE/out-f2-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-f2-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-f2-out.txt"; then
  ok "fixture F2: go --once output matches the oracle (row set)"
else
  bad "fixture F2 stdout differs: $(sed -n '1,20p' "$SUITE/diff-f2-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-f2-oracle.txt" "$SUITE/state-f2-go.txt" > "$SUITE/diff-f2-state.txt"; then
  ok "fixture F2: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture F2 state drift: $(sed -n '1,20p' "$SUITE/diff-f2-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-f2-oracle.txt" "$SUITE/log-f2-go.txt" > "$SUITE/diff-f2-log.txt"; then
  ok "fixture F2: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture F2 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-f2-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ---------- fixture F3: LOCA-263 AC2+AC4 — the skip reason is logged once
# per change, and a RESTARTED watcher still recovers the session. Pass 1
# runs while the conversation is HOT (jsonl mtime = now): the pane is idle
# (done mode) but conv_quiet fails → skip reason "conversation-active",
# logged once, session untouched, no board writes. Then the jsonl is aged
# past WATCH_INTERRUPT_MIN (fixed epoch — the recovery HANDOFF's act_ts
# stays byte-comparable across the two runners) and pass 2 runs as a FRESH
# process — the restart: the state survives (int_skip carries over, so the
# reason is not re-logged), every gate passes, and the session is recovered.
# This is the 2026-12-30 shape's other half: the incident's watcher restart
# changed nothing because the pane never read as idle; with the pane fixed,
# a restart lands the recovery on its first pass.
nowF3=$(date +%s)
reset_f done
touch "$SB/home/.claude/projects/$escF/conv-f.jsonl"   # HOT: pass 1 must skip on conv_quiet
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f3-oracle-p1.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F3: oracle pass 1 exited 0" || bad "fixture F3: oracle pass 1 exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F3: oracle pass 1 left the hot session alone" \
  || bad "fixture F3: oracle pass 1 recovered a session whose conversation was still active (false positive)"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F3: oracle pass 1 wrote a recovery HANDOFF.md for an active conversation" \
  || ok "fixture F3: no recovery HANDOFF.md (oracle pass 1)"
[[ -s "$REQ_LOG" ]] \
  && bad "fixture F3: oracle pass 1 wrote to the board during a skip: $(head -c 200 "$REQ_LOG" | tr '\n' ';')" \
  || ok "fixture F3: skip made no board writes (oracle pass 1)"
dump_log "$SUITE/log-f3-oracle-p1.txt"
grep -qF "INTERRUPTED-check skip $sessF: conversation-active" "$SUITE/log-f3-oracle-p1.txt" \
  && ok "fixture F3: oracle pass 1 logged the skip reason (conversation-active)" \
  || bad "fixture F3: oracle pass 1 skipped with NO logged reason (LOCA-263 AC2)"
# age the conversation past WATCH_INTERRUPT_MIN=30, then RESTART (pass 2 =
# a fresh watcher process over the same state dir).
touch -d "@$((nowF3 - 2400))" "$SB/home/.claude/projects/$escF/conv-f.jsonl"
rc=0; run_f bash "$WATCH_SH" --once > "$SUITE/out-f3-oracle-p2.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F3: oracle pass 2 (restart) exited 0" || bad "fixture F3: oracle pass 2 exited $rc"
[[ -f "$projF/HANDOFF.md" ]] \
  && ok "fixture F3: oracle pass 2 recovered across the restart" \
  || bad "fixture F3: oracle pass 2 did NOT recover the aged session (the restart lost the recovery)"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F3: oracle pass 2 left the session alive" \
  || ok "fixture F3: oracle pass 2 killed the interrupted session"
snapshot_state "$SUITE/state-f3-oracle.txt"
dump_log "$SUITE/log-f3-oracle-p2.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f3-oracle.md" 2>/dev/null
n3=$(grep -cF "INTERRUPTED-check skip $sessF: conversation-active" "$SUITE/log-f3-oracle-p2.txt")
[[ "$n3" == 1 ]] \
  && ok "fixture F3: the skip reason was logged exactly once across the restart (edge-triggered)" \
  || bad "fixture F3: skip reason logged ${n3}x across two passes (not edge-triggered)"

reset_f done
touch "$SB/home/.claude/projects/$escF/conv-f.jsonl"
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f3-go-p1.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F3: go pass 1 exited 0" || bad "fixture F3: go pass 1 exited $rc"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && ok "fixture F3: go pass 1 left the hot session alone" \
  || bad "fixture F3: go pass 1 recovered a session whose conversation was still active (false positive)"
[[ -e "$projF/HANDOFF.md" ]] \
  && bad "fixture F3: go pass 1 wrote a recovery HANDOFF.md for an active conversation" \
  || ok "fixture F3: no recovery HANDOFF.md (go pass 1)"
dump_log "$SUITE/log-f3-go-p1.txt"
grep -qF "INTERRUPTED-check skip $sessF: conversation-active" "$SUITE/log-f3-go-p1.txt" \
  && ok "fixture F3: go pass 1 logged the skip reason (conversation-active)" \
  || bad "fixture F3: go pass 1 skipped with NO logged reason (LOCA-263 AC2)"
touch -d "@$((nowF3 - 2400))" "$SB/home/.claude/projects/$escF/conv-f.jsonl"
rc=0; run_f "$GO_BIN" watch --once > "$SUITE/out-f3-go-p2.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture F3: go pass 2 (restart) exited 0" || bad "fixture F3: go pass 2 exited $rc"
[[ -f "$projF/HANDOFF.md" ]] \
  && ok "fixture F3: go pass 2 recovered across the restart" \
  || bad "fixture F3: go pass 2 did NOT recover the aged session (the restart lost the recovery)"
tmux_iso has-session -t "$sessF" 2>/dev/null \
  && bad "fixture F3: go pass 2 left the session alive" \
  || ok "fixture F3: go pass 2 killed the interrupted session"
snapshot_state "$SUITE/state-f3-go.txt"
dump_log "$SUITE/log-f3-go-p2.txt"
norm_recovery < "$projF/HANDOFF.md" > "$SUITE/handoff-f3-go.md" 2>/dev/null
n3=$(grep -cF "INTERRUPTED-check skip $sessF: conversation-active" "$SUITE/log-f3-go-p2.txt")
[[ "$n3" == 1 ]] \
  && ok "fixture F3: go skip reason logged exactly once across the restart (edge-triggered)" \
  || bad "fixture F3: go skip reason logged ${n3}x across two passes (not edge-triggered)"
if diff -u <(norm < "$SUITE/out-f3-oracle-p2.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-f3-go-p2.txt"      | LC_ALL=C sort) > "$SUITE/diff-f3-out.txt"; then
  ok "fixture F3: go pass-2 output matches the oracle (row set)"
else
  bad "fixture F3 stdout differs: $(sed -n '1,20p' "$SUITE/diff-f3-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-f3-oracle.txt" "$SUITE/state-f3-go.txt" > "$SUITE/diff-f3-state.txt"; then
  ok "fixture F3: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture F3 state drift: $(sed -n '1,20p' "$SUITE/diff-f3-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-f3-oracle-p2.txt" "$SUITE/log-f3-go-p2.txt" > "$SUITE/diff-f3-log.txt"; then
  ok "fixture F3: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture F3 watch.log differs: $(sed -n '1,20p' "$SUITE/diff-f3-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/handoff-f3-oracle.md" "$SUITE/handoff-f3-go.md" > "$SUITE/diff-f3-handoff.txt"; then
  ok "fixture F3: recovery HANDOFF.md content matches the oracle byte-for-byte (timestamp normalized)"
else
  bad "fixture F3 recovery HANDOFF differs: $(sed -n '1,20p' "$SUITE/diff-f3-handoff.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ------------------------- fixture G: LIVE interactive spawn, gate OPEN
# The spawn path for real, first time in this suite: a STATE=NONE project on
# a board with work, the spawn gate OPEN (metrics busy 0 < cap 1) and
# INTERACTIVE spawn mode (WATCH_NEW_SESSION_MODE empty — the production
# default; every other fixture runs headless -p). AGENTY_BIN is swapped for a
# wrapper stub that does what the real agenty wrapper does — records the
# invocation, writes a fresh session marker, creates the tmux session — but
# the pane runs a fake REPL instead of claude. do_spawn's interactive tail
# then runs end to end against it: the conv-dir baseline, the MCP-settle wait
# (no paca log dir in the sandbox → the deterministic TIMEOUT line, ~0 s, on
# BOTH runners), the REPL-ready footer gate, the word-aligned chunked send of
# the flattened prompt, Enter, and the session-scoped conv_prompt_fresh
# verify — the fake records the typed line and appends it to the conversation
# wrapped in <pasted_content> tags (the claude 2.1.337 shape), so a correct
# verify succeeds on attempt 1 (the LOCA-11 regression shape stays covered:
# "attempt 2/3" and "not confirmed submitted" must NOT appear).
#
# The oracle's prompt file is SEEDED here (the pre-LOCA-158 production shape —
# install.sh used to seed ~/.config/agenty/prompt-pull.md): the oracle's file
# hop is the parity harness's frozen reference and still reads it, so the log
# lines carry a deterministic path, and the prompt is short and pure ASCII for
# its first 60 bytes (the verify prefix slice ${prompt:0:60} must never land
# mid-multibyte-character) with em-dash/arrow/ellipsis later on (the C-locale
# runners count BYTES in ${#var} and the chunk window — the multibyte tail
# keeps that semantic honest). The total stays far under both the pty
# canonical line limit (~4 KiB — the fake reads via input(), unlike the real
# raw-mode REPL) and the 6000 B chunk window (one chunk).
#
# LOCA-158: the Go port no longer reads that file — its chain is
# compose → builtin, so reset_g ALSO seeds a user workflow overlay whose
# composed body is byte-identical to the seeded file (Compose returns the
# body with edges trimmed; the spawn path appends the one newline back), and
# both runners type the same bytes from different sources. The port eagerly
# resolves BOTH worker prompts at startup, so reset_g seeds a second overlay
# for the continue side (a body never typed here) to keep startup clean.
# The log token for the prompt file is normalized to one shape (norm_log).
#
# reset_g restores the post-C state baseline, re-seeds the original marker
# (the wrapper overwrote it with the spawn's fresh one), seeds the overlay,
# deletes the previous run's conversation dir (its baseline fingerprint must
# be empty both times) and kills the spawned session. The rec file (every
# line the REPL received) is compared BYTE-FOR-BYTE between the runs: the
# prompt the Go port types must be the prompt the oracle types.
projG="$SB/projects-g/epsilon"
mkdir -p "$SB/projects-g" "$projG"
nowG=$(date +%s)
startedG=$((nowG - 300))
sessG=$(write_marker "$projG" "$startedG")
write_metrics 0 0   # gate OPEN: busy 0 < cap 1 → the pull spawn is allowed
jq -n --arg e "$projG" '{($e):"pid-test"}' > "$SB/boardmap-g.json"

# The seeded prompt file (see the section comment for the constraints).
PROMPT_G="$SB/home/.config/agenty/prompt-pull.md"
printf 'fixture G parity pull prompt, pure ASCII prefix for the first sixty bytes — then an em-dash, an arrow → and an ellipsis … follow.\n' > "$PROMPT_G"
printf 'this second line folds its newline to a space here and keeps the total far under the 6000-byte chunk window.\n' >> "$PROMPT_G"
PG_FLAT="$(tr '\n\r\t' '   ' < "$PROMPT_G")"   # what the watcher types (one line)
PG_SIZE="$(wc -c < "$PROMPT_G")"

# The fake REPL (wrap mode): idle footer → input() → record the line →
# append the wrapped conversation entry → busy line (NO footer) → sleep →
# loop. Adapted from tests/watcher.sh's fake-repl.py (S18/S19); busy=3 s is
# long enough that a wrong re-type would still land in the busy window, short
# enough to keep the suite fast — the verify succeeds on attempt 1 anyway.
cat > "$SUITE/fake-repl-g.py" <<'PYEOF'
#!/usr/bin/env python3
# Fake claude REPL for parity fixture G. Echo is OFF (the wrapper sets it),
# so the watcher's send-keys text + Enter arrive as ONE line through the pane
# pty while the footer stays on screen.
import datetime, json, os, sys, time

busy = float(sys.argv[1])   # seconds the fake turn stays busy
rec = sys.argv[2]           # every received line is appended here

proj = os.getcwd()          # the pane runs in the project dir, like claude
convdir = os.path.expanduser("~/.claude/projects/" + proj.replace("/", "-"))
os.makedirs(convdir, exist_ok=True)
conv = os.path.join(convdir, "fakesess.jsonl")

def show(text):
    sys.stdout.write("\033[2J\033[H" + text)
    sys.stdout.flush()

while True:
    show("fake claude (test REPL)\n\n❯ \n⏵⏵ bypass permissions on · shift+tab to cycle\n")
    try:
        line = input()
    except EOFError:
        break
    with open(rec, "a") as f:
        f.write(line + "\n")
    if line.strip():
        ts = datetime.datetime.now(datetime.timezone.utc).isoformat()
        content = '\n\n<pasted_content id="f001">\n' + line + '\n</pasted_content id="f001">\n'
        with open(conv, "a") as f:
            f.write(json.dumps({"type": "user",
                                "message": {"content": content},
                                "timestamp": ts}) + "\n")
    show("✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n")
    time.sleep(busy)
PYEOF

# The interactive wrapper stub: records the invocation like the headless
# stub, then does what the real wrapper does — fresh marker + tmux session —
# with the pane running the fake REPL. Same session-name formula as
# write_marker (ag-<base>-<md5(proj)[0:8]>, LOCA-25), so the harness knows
# the name.
cat > "$SUITE/bin-claude-repl" <<EOF
#!/usr/bin/env bash
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
proj="\$PWD"
base=\$(basename "\$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "\$base" ]] || base=root
h=\$(printf '%s' "\$proj" | md5sum | cut -c1-8)
sess="ag-\${base}-\${h}"
{
  printf 'session=%s\n' "\$sess"
  printf 'project=%s\n' "\$proj"
  printf 'started=%s\n' "\$(date '+%F %T')"
} > "\$proj/.agenty-session"
tmux new-session -d -s "\$sess" -c "\$proj" "trap '' INT; stty -echo 2>/dev/null; exec python3 $SUITE/fake-repl-g.py 3 $SUITE/rec-g.txt"
exit 0
EOF
chmod +x "$SUITE/bin-claude-repl"

run_g() { # $1=command... — fixture G env: own scan dir + board map, LIVE, INTERACTIVE mode, gate OPEN
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-claude-repl" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap-g.json" \
    WATCH_SCAN_DIRS="$SB/projects-g" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=30 WATCH_NEW_SESSION_MODE= \
    "$@"
}
escG="${projG//\//-}"
CONV_G="$SB/home/.claude/projects/$escG"
reset_g() {
  rm -f "$STATE_DIR"/*.json "$STATE_DIR"/.tmp.* "$LOG_PATH"
  cp -a "$SUITE/d-base/." "$STATE_DIR/"
  rm -rf "$CONV_G"
  : > "$SUITE/rec-g.txt"
  : > "$REQ_LOG"
  # LOCA-158: the Go run composes this overlay — its body is the seeded
  # prompt file's content minus the trailing newline (the parser trims the
  # body's edges), so compose + the spawn path's newline == the file bytes
  # the oracle reads. Re-seeded on every reset: each run starts catalog-clean.
  mkdir -p "$SB/home/.config/agenty/workflows"
  printf -- '---\nname: worker\ndescription: fixture G parity overlay\n---\n\n%s\n' \
    "$(cat "$PROMPT_G")" > "$SB/home/.config/agenty/workflows/worker.md"
  # LOCA-158: the Go port eagerly resolves BOTH worker prompts at startup
  # (the compose → builtin chain), so the continue side needs a workflow too
  # — a distinct body, never typed here (this fixture spawns pull), keeps
  # startup warning-free exactly as a deployed catalog would be.
  printf -- '---\nname: worker-resume\ndescription: fixture G parity continue overlay\n---\n\nfixture G continue overlay — never typed in this fixture (the spawn is pull).\n' \
    > "$SB/home/.config/agenty/workflows/worker-resume.md"
  # LOCA-214: the Go port resolves the spawn prompt through the worker-type
  # registry FIRST (worker type → workflow → compose). The suite binary is
  # built into $SUITE, so the exe-relative seed lookup finds nothing — the
  # shipped worker-type seeds seed into the sandbox user catalog like the
  # workflow/skill seeds do (task-rotation links pull → worker / resume →
  # worker-resume; the overlay above overrides the workflow by identity).
  # Without it the lookup faults, warns into watch.log and drifts the log.
  cp -r "$ROOT/templates/workers" "$SB/home/.config/agenty/workers"
  write_marker "$projG" "$startedG" >/dev/null
  tmux_iso kill-session -t "$sessG" 2>/dev/null || true
}

# INCIDENT 2026-12-09 (LOCA-24, fixture G first run): tmux panes inherit the
# SERVER's environment — HOME is not in update-environment — and this suite's
# server was started long ago by the suite shell (the REAL home), so the fake
# REPL's expanduser("~/.claude/projects/...") wrote its conversation entry
# outside the sandbox and the session-scoped verify could never confirm it
# (3 attempts, "not confirmed submitted"). tests/watcher.sh avoids exactly
# this by killing the server per scenario (new_sandbox), so the env -i
# runner respawns it under $SB/home. Do the same here: the first runner's
# tmux call restarts the private server carrying HOME="$SB/home", so the
# pane's ~ is the sandbox home — the same shape as production, where the
# watcher and the REPL share one real HOME.
tmux_iso kill-server 2>/dev/null || true

keep_before_g="$(wc -l < "$KEEP_LOG")"

reset_g
rc=0; run_g bash "$WATCH_SH" --once > "$SUITE/out-g-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture G: oracle --once exited 0" || bad "fixture G: oracle exited $rc"
# Non-vacuity — the spawn must have REALLY happened: one wrapper invocation
# with no args (interactive), a live session, the interactive tail's state
# fields and the typed prompt in the REPL's record.
kn="$(wc -l < "$KEEP_LOG")"
(( kn == keep_before_g + 1 )) \
  && ok "fixture G: oracle spawned exactly once (KEEP_LOG grew by 1)" \
  || bad "fixture G: KEEP_LOG grew by $((kn - keep_before_g)) (expected 1)"
[[ "$(tail -n 1 "$KEEP_LOG")" == "$(printf 'cwd=%s\targs=' "$projG")" ]] \
  && ok "fixture G: wrapper invoked with no args (interactive mode)" \
  || bad "fixture G: wrapper call line differs: $(tail -n 1 "$KEEP_LOG")"
tmux_iso has-session -t "$sessG" 2>/dev/null \
  && ok "fixture G: oracle's spawn created the session" \
  || bad "fixture G: no session after the oracle run (spawn path vacuous)"
if jq -e 'has("conv_baseline")' "$(state_file "$projG")" >/dev/null 2>&1; then
  ok "fixture G: conv_baseline recorded (interactive tail ran)"
else
  bad "fixture G: conv_baseline missing — spawnInteractive never ran"
fi
if [[ "$(cat "$SUITE/rec-g.txt" 2>/dev/null)" == "$PG_FLAT" ]]; then
  ok "fixture G: the flattened prompt reached the REPL verbatim (attempt-1 verify)"
else
  bad "fixture G: typed prompt differs: $(head -c 120 "$SUITE/rec-g.txt" 2>/dev/null | tr '\n' ';')"
fi
[[ -f "$CONV_G/fakesess.jsonl" ]] \
  && ok "fixture G: the wrapped conversation entry was written" \
  || bad "fixture G: no conversation entry (verify had nothing to confirm)"
if grep -qF "spawn[pull] via $SUITE/bin-claude-repl interactive prompt=prompt-pull.md" "$LOG_PATH" \
   && grep -qF "spawn[pull] MCP settle TIMEOUT" "$LOG_PATH" \
   && grep -qF "spawn[pull] REPL ready (idle input footer present)" "$LOG_PATH" \
   && grep -qF "prompt flattened to" "$LOG_PATH" \
   && grep -qF "typed + VERIFIED ${PG_SIZE}B prompt into $sessG (submitted, session-scoped check)" "$LOG_PATH"; then
  ok "fixture G: oracle log carries the full interactive spawn chain"
else
  bad "fixture G: oracle log missing spawn-chain lines: $(sed -n '1,10p' "$LOG_PATH" | tr '\n' ';')"
fi
if grep -qF 'attempt 2/3' "$LOG_PATH" || grep -qF 'not confirmed submitted' "$LOG_PATH"; then
  bad "fixture G: verify needed retries (attempt 1 should succeed in wrap mode)"
else
  ok "fixture G: no retry attempts (attempt-1 verify)"
fi
if [[ -s "$REQ_LOG" ]]; then
  bad "fixture G: oracle wrote to the board during the pull spawn: $(head -c 200 "$REQ_LOG" | tr '\n' ';')"
else
  ok "fixture G: no board writes during the pull spawn (GET-only path)"
fi
grep -qF 'spawned PULL (REST work:sprint=sp-new lane=st-ip n=1, busy 0/1)' "$SUITE/out-g-oracle.txt" \
  && ok "fixture G: spawned-PULL NEXT_ACTION rendered (gate open)" \
  || bad "fixture G: spawned-PULL NEXT_ACTION missing"
cp "$SUITE/rec-g.txt" "$SUITE/rec-g-oracle.txt"
snapshot_state "$SUITE/state-g-oracle.txt"
dump_log "$SUITE/log-g-oracle.txt"

reset_g
rc=0; run_g "$GO_BIN" watch --once > "$SUITE/out-g-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture G: go --once exited 0" || bad "fixture G: go exited $rc"
kn="$(wc -l < "$KEEP_LOG")"
(( kn == keep_before_g + 2 )) \
  && ok "fixture G: go spawned exactly once (KEEP_LOG grew by 1 more)" \
  || bad "fixture G: KEEP_LOG grew by $((kn - keep_before_g - 1)) on the go run (expected 1)"
[[ "$(tail -n 1 "$KEEP_LOG")" == "$(printf 'cwd=%s\targs=' "$projG")" ]] \
  && ok "fixture G: go's wrapper call line identical" \
  || bad "fixture G: go wrapper call line differs: $(tail -n 1 "$KEEP_LOG")"
tmux_iso has-session -t "$sessG" 2>/dev/null \
  && ok "fixture G: go's spawn created the session" \
  || bad "fixture G: no session after the go run"
if jq -e 'has("conv_baseline")' "$(state_file "$projG")" >/dev/null 2>&1; then
  ok "fixture G: go recorded conv_baseline (interactive tail ran)"
else
  bad "fixture G: go conv_baseline missing — spawnInteractive never ran"
fi
if [[ "$(cat "$SUITE/rec-g.txt" 2>/dev/null)" == "$PG_FLAT" ]]; then
  ok "fixture G: go's typed prompt reached the REPL verbatim"
else
  bad "fixture G: go typed prompt differs: $(head -c 120 "$SUITE/rec-g.txt" 2>/dev/null | tr '\n' ';')"
fi
if grep -qF 'attempt 2/3' "$LOG_PATH" || grep -qF 'not confirmed submitted' "$LOG_PATH"; then
  bad "fixture G: go's verify needed retries"
else
  ok "fixture G: go verify succeeded on attempt 1"
fi
if [[ -s "$REQ_LOG" ]]; then
  bad "fixture G: go wrote to the board during the pull spawn"
else
  ok "fixture G: go made no board writes"
fi
# The parity itself — the typed bytes, then the four artifact comparisons.
if diff -u "$SUITE/rec-g-oracle.txt" "$SUITE/rec-g.txt" > "$SUITE/diff-g-rec.txt"; then
  ok "fixture G: the prompt the go port types is byte-identical to the oracle's"
else
  bad "fixture G: typed bytes differ: $(sed -n '1,10p' "$SUITE/diff-g-rec.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u <(norm < "$SUITE/out-g-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-g-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-g-out.txt"; then
  ok "fixture G: go --once output matches the oracle (row set)"
else
  bad "fixture G stdout differs: $(sed -n '1,20p' "$SUITE/diff-g-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
snapshot_state "$SUITE/state-g-go.txt"
dump_log "$SUITE/log-g-go.txt"
if diff -u "$SUITE/state-g-oracle.txt" "$SUITE/state-g-go.txt" > "$SUITE/diff-g-state.txt"; then
  ok "fixture G: state writes match the oracle byte-for-byte (epochs normalized)"
else
  bad "fixture G state drift: $(sed -n '1,20p' "$SUITE/diff-g-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-g-oracle.txt" "$SUITE/log-g-go.txt" > "$SUITE/diff-g-log.txt"; then
  ok "fixture G: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture G watch.log differs: $(sed -n '1,20p' "$SUITE/diff-g-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
keep_after_g="$(wc -l < "$KEEP_LOG")"
(( keep_after_g == keep_before_g + 2 )) \
  && ok "fixture G: exactly two spawns total (one per runner)" \
  || bad "fixture G: spawn count drift (KEEP_LOG lines: $keep_after_g, baseline $keep_before_g)"
# LOCA-158: leave the sandbox as G found it — the fixture overlay must not
# leak into later fixtures' Go runs (their prompt resolution has to stay in
# the pre-catalog shape, silent builtin fallback included). LOCA-214: the
# worker-type seeds ride along and are cleaned the same way.
rm -rf "$SB/home/.config/agenty/workflows" "$SB/home/.config/agenty/workers"

# ----------------- fixture H: LOCA-25 session-name migration (orphan-recovery parity)
# Two markerless live sessions: one named by the NEW ag-<base>-<hash>
# derivation, one still carrying the pre-rename lc- name. Orphan recovery
# identifies a framework session by matching the name it derives from the
# pane's live cwd against the session name — both forms must be recognised,
# and both runners must restore byte-identical markers (the wall-clock
# restored= line normalized), state files, log lines and --status output.
projH1="$SB/projects/gamma"; mkdir -p "$projH1"
projH2="$SB/projects/delta"; mkdir -p "$projH2"
hb1=$(basename "$projH1" | tr -cd 'A-Za-z0-9_-'); h1=$(printf '%s' "$projH1" | md5sum | cut -c1-8)
sessH1="ag-${hb1}-${h1}"    # the new derivation
hb2=$(basename "$projH2" | tr -cd 'A-Za-z0-9_-'); h2=$(printf '%s' "$projH2" | md5sum | cut -c1-8)
sessH2="lc-${hb2}-${h2}"    # the pre-rename form (transitional)
tmux_iso new-session -d -s "$sessH1" -c "$projH1" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
tmux_iso new-session -d -s "$sessH2" -c "$projH2" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
for _ in $(seq 1 30); do
  tmux_iso list-panes -t "$sessH1" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' \
    && tmux_iso list-panes -t "$sessH2" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
  sleep 0.2
done
jq -c --arg a "$projH1" --arg b "$projH2" \
  '. + {($a):"pid-test", ($b):"pid-test"}' "$SB/boardmap.json" > "$SUITE/boardmap-h.tmp" \
  && mv "$SUITE/boardmap-h.tmp" "$SB/boardmap.json"

reset_h() {
  rm -f "$projH1/.agenty-session" "$projH2/.agenty-session" "$LOG_PATH"
  rm -f "$(state_file "$projH1")" "$(state_file "$projH2")"
}
norm_marker() { sed -E 's/^restored=.*/restored=TS/' "$1" 2>/dev/null; }

reset_h
rc=0; oracle_status > "$SUITE/out-h-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture H: oracle --status exited 0" || bad "fixture H: oracle exited $rc"
[[ "$(sed -n 's/^session=//p' "$projH1/.agenty-session" 2>/dev/null)" == "$sessH1" ]] \
  && ok "fixture H: oracle restored the ag- marker (new derivation recognised)" \
  || bad "fixture H: oracle did not restore the ag- marker"
[[ "$(sed -n 's/^session=//p' "$projH2/.agenty-session" 2>/dev/null)" == "$sessH2" ]] \
  && ok "fixture H: oracle restored the legacy lc- marker (transitional recognised)" \
  || bad "fixture H: oracle did not restore the legacy lc- marker"
norm_marker "$projH1/.agenty-session" > "$SUITE/marker-h1-oracle.txt"
norm_marker "$projH2/.agenty-session" > "$SUITE/marker-h2-oracle.txt"
snapshot_state "$SUITE/state-h-oracle.txt"
dump_log "$SUITE/log-h-oracle.txt"

reset_h
rc=0; go_status > "$SUITE/out-h-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture H: go --status exited 0" || bad "fixture H: go exited $rc"
[[ "$(sed -n 's/^session=//p' "$projH1/.agenty-session" 2>/dev/null)" == "$sessH1" ]] \
  && ok "fixture H: go restored the ag- marker (Go derivation matches)" \
  || bad "fixture H: go did not restore the ag- marker — Go derivation/match diverged"
[[ "$(sed -n 's/^session=//p' "$projH2/.agenty-session" 2>/dev/null)" == "$sessH2" ]] \
  && ok "fixture H: go restored the legacy lc- marker (Go transitional match)" \
  || bad "fixture H: go did not restore the legacy lc- marker"
norm_marker "$projH1/.agenty-session" > "$SUITE/marker-h1-go.txt"
norm_marker "$projH2/.agenty-session" > "$SUITE/marker-h2-go.txt"
snapshot_state "$SUITE/state-h-go.txt"
dump_log "$SUITE/log-h-go.txt"
# Neither session may be killed or duplicated by a read-only pass.
tmux_iso has-session -t "$sessH1" 2>/dev/null \
  && ok "fixture H: the ag- session survived (not orphaned, not killed)" \
  || bad "fixture H: the ag- session is gone"
tmux_iso has-session -t "$sessH2" 2>/dev/null \
  && ok "fixture H: the legacy lc- session survived (not orphaned, not killed)" \
  || bad "fixture H: the legacy lc- session is gone"
# The parity itself: markers, state, log, then the status rows.
if diff -u "$SUITE/marker-h1-oracle.txt" "$SUITE/marker-h1-go.txt" > "$SUITE/diff-h1.txt"; then
  ok "fixture H: restored ag- marker matches the oracle byte-for-byte"
else
  bad "fixture H: ag- marker differs: $(sed -n '1,8p' "$SUITE/diff-h1.txt" | tr '\n' ';')"
fi
if diff -u "$SUITE/marker-h2-oracle.txt" "$SUITE/marker-h2-go.txt" > "$SUITE/diff-h2.txt"; then
  ok "fixture H: restored legacy lc- marker matches the oracle byte-for-byte"
else
  bad "fixture H: lc- marker differs: $(sed -n '1,8p' "$SUITE/diff-h2.txt" | tr '\n' ';')"
fi
if diff -u "$SUITE/state-h-oracle.txt" "$SUITE/state-h-go.txt" > "$SUITE/diff-h-state.txt"; then
  ok "fixture H: state writes match the oracle (epochs normalized)"
else
  bad "fixture H state drift: $(sed -n '1,10p' "$SUITE/diff-h-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-h-oracle.txt" "$SUITE/log-h-go.txt" > "$SUITE/diff-h-log.txt"; then
  ok "fixture H: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture H watch.log differs: $(sed -n '1,10p' "$SUITE/diff-h-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u <(norm < "$SUITE/out-h-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-h-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-h-out.txt"; then
  ok "fixture H: go --status output matches the oracle (row set)"
else
  bad "fixture H stdout differs: $(sed -n '1,10p' "$SUITE/diff-h-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ----------------- fixture I: LOCA-27 opt-in gating (unregistered ignored)
# A project OUTSIDE WATCH_SCAN_DIRS with a live, correctly-named session and
# NO marker (the doop shape, at its worst): both runners must ignore it on
# every discovery path — no adoption, no orphan-marker restoration, no state,
# no decision row. Pointing WATCH_SCAN_DIRS at the folder instead makes it
# fully managed: the opt-in gate, compared on both sides.
projI="$SB/outside/epsilon"
mkdir -p "$projI"
sessI="ag-$(basename "$projI" | tr -cd 'A-Za-z0-9_-')-$(printf '%s' "$projI" | md5sum | cut -c1-8)"
tmux_iso new-session -d -s "$sessI" -c "$projI" "trap '' INT; exec $SUITE/bin-claude $SUITE/fake-sleep.py"
for _ in $(seq 1 30); do
  tmux_iso list-panes -t "$sessI" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
  sleep 0.2
done
jq -c --arg a "$projI" '. + {($a):"pid-test"}' "$SB/boardmap.json" > "$SUITE/boardmap-i.tmp" \
  && mv "$SUITE/boardmap-i.tmp" "$SB/boardmap.json"
# --once under DRY: the write paths run (ensure_state, spawn-state tail) but
# no session is acted on — so the state-file assertion is meaningful.
run_status WATCH_DRY_RUN=1 bash "$WATCH_SH" --once > "$SUITE/out-i-oracle.txt" 2>&1
grep -q "epsilon" "$SUITE/out-i-oracle.txt" \
  && bad "fixture I: oracle adopted the unregistered session" \
  || ok "fixture I: oracle ignores the unregistered session"
[[ ! -f "$(state_file "$projI")" ]] \
  && ok "fixture I: oracle created no state for the unregistered project" \
  || bad "fixture I: oracle created a state file for an unregistered project"
run_status WATCH_DRY_RUN=1 "$GO_BIN" watch --once > "$SUITE/out-i-go.txt" 2>&1
grep -q "epsilon" "$SUITE/out-i-go.txt" \
  && bad "fixture I: Go adopted the unregistered session" \
  || ok "fixture I: Go ignores the unregistered session"
[[ ! -f "$(state_file "$projI")" ]] \
  && ok "fixture I: Go created no state for the unregistered project" \
  || bad "fixture I: Go created a state file for an unregistered project"
# Orphan-recovery gate: the markerless session must NOT get a restored marker.
[[ ! -f "$projI/.agenty-session" ]] \
  && ok "fixture I: no orphan marker restored for the unregistered project (both runners)" \
  || bad "fixture I: orphan marker restored for an unregistered project"
# Registered (env override) → managed on both sides.
run_status WATCH_SCAN_DIRS="$SB/projects $SB/outside" bash "$WATCH_SH" --status > "$SUITE/out-i2-oracle.txt" 2>&1
grep -q "epsilon" "$SUITE/out-i2-oracle.txt" \
  && ok "fixture I: oracle manages the registered project" \
  || bad "fixture I: oracle missed the registered project"
run_status WATCH_SCAN_DIRS="$SB/projects $SB/outside" "$GO_BIN" watch --status > "$SUITE/out-i2-go.txt" 2>&1
grep -q "epsilon" "$SUITE/out-i2-go.txt" \
  && ok "fixture I: Go manages the registered project" \
  || bad "fixture I: Go missed the registered project"
tmux_iso kill-session -t "$sessI" 2>/dev/null || true
rm -rf "$SB/outside"

# ----------------- CLI parity: `agenty watch <folder>` registration (LOCA-27)
# Both binaries must register identically: same exit codes, same stdout, same
# conf bytes (append + comment preservation), same die message. The conf goes
# to a scratch AGENTY_CONFIG file so the sandbox fixtures stay untouched.
regdir="$SUITE/regcli"; mkdir -p "$regdir/alpha" "$regdir/beta"
rm -f "$SUITE/rc-conf" "$SUITE/rc-conf2" "$SUITE/rc-conf3"
run_status AGENTY_CONFIG="$SUITE/rc-conf" bash "$WATCH_SH" watch "$regdir/alpha" "$regdir/beta/" \
  > "$SUITE/rc-oracle.txt" 2>&1
rc_oracle=$?
cp "$SUITE/rc-conf" "$SUITE/rc-conf-oracle" 2>/dev/null
rm -f "$SUITE/rc-conf"
run_status AGENTY_CONFIG="$SUITE/rc-conf" "$GO_BIN" watch "$regdir/alpha" "$regdir/beta/" \
  > "$SUITE/rc-go.txt" 2>&1
rc_go=$?
if (( rc_oracle == 0 && rc_go == 0 )); then
  ok "CLI registration: both runners exit 0"
else
  bad "CLI registration: exit codes differ (oracle=$rc_oracle go=$rc_go)"
fi
if cmp -s "$SUITE/rc-conf-oracle" "$SUITE/rc-conf" 2>/dev/null; then
  ok "CLI registration: conf byte-identical (oracle vs Go)"
else
  bad "CLI registration: conf differs — oracle: $(cat "$SUITE/rc-conf-oracle" 2>/dev/null | tr '\n' ';') go: $(cat "$SUITE/rc-conf" 2>/dev/null | tr '\n' ';')"
fi
if diff -u "$SUITE/rc-oracle.txt" "$SUITE/rc-go.txt" > "$SUITE/diff-rc-out.txt"; then
  ok "CLI registration: stdout matches the oracle"
else
  bad "CLI registration stdout differs: $(sed -n '1,6p' "$SUITE/diff-rc-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
grep -q "alpha" "$SUITE/rc-conf" 2>/dev/null && grep -q "beta" "$SUITE/rc-conf" 2>/dev/null \
  && ok "CLI registration: both folders + trailing-slash normalization recorded" \
  || bad "CLI registration: folders missing from conf"
# Die parity: a missing folder fails identically on both sides.
run_status AGENTY_CONFIG="$SUITE/rc-conf2" bash "$WATCH_SH" watch /nonexistent-xyz \
  > "$SUITE/rc-die-o.txt" 2>&1; rc_do=$?
run_status AGENTY_CONFIG="$SUITE/rc-conf2" "$GO_BIN" watch /nonexistent-xyz \
  > "$SUITE/rc-die-g.txt" 2>&1; rc_dg=$?
if (( rc_do != 0 && rc_do == rc_dg )) && diff -u "$SUITE/rc-die-o.txt" "$SUITE/rc-die-g.txt" > /dev/null; then
  ok "CLI registration: die message + exit code match the oracle"
else
  bad "CLI registration die path differs (oracle=$rc_do go=$rc_dg): $(cat "$SUITE/rc-die-o.txt" 2>/dev/null | tr '\n' ';') vs $(cat "$SUITE/rc-die-g.txt" 2>/dev/null | tr '\n' ';')"
fi
# Relative-path parity: resolved against the cwd, identically on both sides.
( cd "$regdir" && run_status AGENTY_CONFIG="$SUITE/rc-conf3" bash "$WATCH_SH" watch alpha ) \
  > "$SUITE/rc-rel-o.txt" 2>&1
cp "$SUITE/rc-conf3" "$SUITE/rc-conf3-oracle" 2>/dev/null; rm -f "$SUITE/rc-conf3"
( cd "$regdir" && run_status AGENTY_CONFIG="$SUITE/rc-conf3" "$GO_BIN" watch alpha ) \
  > "$SUITE/rc-rel-g.txt" 2>&1
if cmp -s "$SUITE/rc-conf3-oracle" "$SUITE/rc-conf3" 2>/dev/null \
   && grep -qF "$regdir/alpha" "$SUITE/rc-conf3" 2>/dev/null; then
  ok "CLI registration: relative path resolves identically (stored absolute)"
else
  bad "CLI registration: relative-path conf differs — oracle: $(cat "$SUITE/rc-conf3-oracle" 2>/dev/null | tr '\n' ';') go: $(cat "$SUITE/rc-conf3" 2>/dev/null | tr '\n' ';')"
fi

# ----------------- fixture J: LOCA-40 tools-config refusal parity
# The resolver lives in BOTH runners with byte-identical refusal strings,
# state field and log lines. tools.json is seeded LAST — with the config
# missing the feature is INACTIVE and every earlier fixture behaved exactly
# as it does without LOCA-40 (that is the backward-compat guarantee).
# Act 1 — required category unresolved (no ~/.claude.json at all): both
#         runners refuse the spawn; decision table, state and log compared.
# Act 2 — paca+doop registered: the refusal clears on both sides (log line +
#         state "0") and the DRY pass proceeds to the spawn decision.
projJ="$SB/projects/zeta"; mkdir -p "$projJ"
nowJ=$(date +%s)
write_marker "$projJ" $((nowJ - 600)) >/dev/null
jq -c --arg a "$projJ" '. + {($a):"pid-test"}' "$SB/boardmap.json" > "$SUITE/boardmap-j.tmp" \
  && mv "$SUITE/boardmap-j.tmp" "$SB/boardmap.json"
tools_conf_j="$SB/home/.config/agenty/tools.json"
claude_j="$SB/home/.claude.json"
reset_j() {
  # Wipe the ENTIRE throwaway watcher state, not just zeta's: the refusal
  # transition writes tools_refused into EVERY project's state file, so a
  # stale "1" left by the previous side's run would silently suppress the
  # next side's SPAWN REFUSED log line (and desync the appended logs).
  # Fixture J runs last — after every A–I assertion — so nothing needs the
  # earlier state; ensure_state recreates what a run touches.
  rm -f "$claude_j" "$tools_conf_j" "$LOG_PATH"
  rm -f "$STATE_DIR"/*.json
}
seed_j() {
  printf '{"$schema-note":"order = priority; first available tool wins","categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}\n' \
    > "$tools_conf_j"
}
seed_j_claude() { printf '{"mcpServers":{"paca":{},"doop":{}}}\n' > "$claude_j"; }

# ---- act 1: refusal (oracle first, then the Go port from the same start)
reset_j; seed_j
rc=0; run_status WATCH_DRY_RUN=1 bash "$WATCH_SH" --once > "$SUITE/out-j1-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture J1: oracle --once exited 0" || bad "fixture J1: oracle exited $rc"
snapshot_state "$SUITE/state-j1-oracle.txt"
dump_log "$SUITE/log-j1-oracle.txt"
reset_j; seed_j
rc=0; run_status WATCH_DRY_RUN=1 "$GO_BIN" watch --once > "$SUITE/out-j1-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture J1: go --once exited 0" || bad "fixture J1: go exited $rc"
snapshot_state "$SUITE/state-j1-go.txt"
dump_log "$SUITE/log-j1-go.txt"
for side in oracle go; do
  grep -qF "required category 'project-management' unresolved (paca: missing)" "$SUITE/out-j1-$side.txt" \
    && ok "fixture J1 ($side): the decision table carries the refusal reason" \
    || bad "fixture J1 ($side): refusal reason missing from the output"
  grep -qF "new sessions refused" "$SUITE/out-j1-$side.txt" \
    && ok "fixture J1 ($side): the reason names the consequence" \
    || bad "fixture J1 ($side): consequence missing from the output"
  grep -qF "SPAWN REFUSED" "$SUITE/log-j1-$side.txt" \
    && ok "fixture J1 ($side): the refusal is logged" \
    || bad "fixture J1 ($side): SPAWN REFUSED missing from the log"
  grep -Eq '"tools_refused": ?"1"' "$SUITE/state-j1-$side.txt" \
    && ok "fixture J1 ($side): state records the active refusal" \
    || bad "fixture J1 ($side): tools_refused=1 missing from the state"
done
if diff -u "$SUITE/log-j1-oracle.txt" "$SUITE/log-j1-go.txt" > "$SUITE/diff-j1-log.txt"; then
  ok "fixture J1: watch.log matches the oracle byte-for-byte (timestamps normalized)"
else
  bad "fixture J1 watch.log differs: $(sed -n '1,8p' "$SUITE/diff-j1-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-j1-oracle.txt" "$SUITE/state-j1-go.txt" > "$SUITE/diff-j1-state.txt"; then
  ok "fixture J1: state writes match the oracle (epochs normalized)"
else
  bad "fixture J1 state drift: $(sed -n '1,10p' "$SUITE/diff-j1-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u <(norm < "$SUITE/out-j1-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-j1-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-j1-out.txt"; then
  ok "fixture J1: go output matches the oracle (row set)"
else
  bad "fixture J1 stdout differs: $(sed -n '1,10p' "$SUITE/diff-j1-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ---- act 2: the refusal clears (no reset — the act-1 state carries over)
seed_j_claude
rc=0; run_status WATCH_DRY_RUN=1 bash "$WATCH_SH" --once > "$SUITE/out-j2-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture J2: oracle --once exited 0" || bad "fixture J2: oracle exited $rc"
snapshot_state "$SUITE/state-j2-oracle.txt"
dump_log "$SUITE/log-j2-oracle.txt"
reset_j; seed_j; run_status WATCH_DRY_RUN=1 "$GO_BIN" watch --once > /dev/null 2>&1 || true
seed_j_claude
rc=0; run_status WATCH_DRY_RUN=1 "$GO_BIN" watch --once > "$SUITE/out-j2-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture J2: go --once exited 0" || bad "fixture J2: go exited $rc"
snapshot_state "$SUITE/state-j2-go.txt"
dump_log "$SUITE/log-j2-go.txt"
for side in oracle go; do
  grep -qF "spawn refusal cleared" "$SUITE/log-j2-$side.txt" \
    && ok "fixture J2 ($side): the cleared refusal is logged" \
    || bad "fixture J2 ($side): clear line missing from the log"
  grep -Eq '"tools_refused": ?"0"' "$SUITE/state-j2-$side.txt" \
    && ok "fixture J2 ($side): state records the cleared refusal" \
    || bad "fixture J2 ($side): tools_refused=0 missing from the state"
  if grep -qF "SPAWN REFUSED" "$SUITE/out-j2-$side.txt" || grep -qF "unresolved (paca" "$SUITE/out-j2-$side.txt"; then
    bad "fixture J2 ($side): the refusal still shows after paca registered"
  else
    ok "fixture J2 ($side): no refusal in the output once the category resolves"
  fi
  grep -qF "spawned PULL" "$SUITE/out-j2-$side.txt" \
    && ok "fixture J2 ($side): the DRY pass proceeds to the spawn decision" \
    || bad "fixture J2 ($side): expected the spawn decision, got: $(grep -c . "$SUITE/out-j2-$side.txt") lines"
done
if diff -u <(norm < "$SUITE/out-j2-oracle.txt" | LC_ALL=C sort) \
           <(norm < "$SUITE/out-j2-go.txt"      | LC_ALL=C sort) > "$SUITE/diff-j2-out.txt"; then
  ok "fixture J2: go output matches the oracle (row set)"
else
  bad "fixture J2 stdout differs: $(sed -n '1,10p' "$SUITE/diff-j2-out.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/log-j2-oracle.txt" "$SUITE/log-j2-go.txt" > "$SUITE/diff-j2-log.txt"; then
  ok "fixture J2: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture J2 watch.log differs: $(sed -n '1,10p' "$SUITE/diff-j2-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-j2-oracle.txt" "$SUITE/state-j2-go.txt" > "$SUITE/diff-j2-state.txt"; then
  ok "fixture J2: state writes match the oracle (epochs normalized)"
else
  bad "fixture J2 state drift: $(sed -n '1,10p' "$SUITE/diff-j2-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
# leave the sandbox as J found it: no tools config, no claude stub
rm -f "$claude_j" "$tools_conf_j" "$(state_file "$projJ")" "$LOG_PATH" "$projJ/.agenty-session"

# ----------------- fixture K: LOCA-41 prompt-rendering parity
# The prompt templates carry {{TOOLS.<category>}} placeholders and BOTH
# runners render them at spawn from the adapters registry
# (adapters/<tool-id>/rules.md) — byte-identically. The rendered prompt is
# OBSERVED through the recording AGENTY_BIN stub (KEEP_LOG records the
# spawned prompt argument verbatim, newlines and all).
# Act 1 — resolved config + the real adapters tree: the spawned prompt must
#        carry both adapters' prose, keep no placeholder, and match between
#        the runners byte-for-byte (log + state as usual).
# Act 2 — the adapters tree unreachable (empty dir via AGENTY_ADAPTERS_DIR):
#        both sides omit the placeholder blocks, log the SAME render warning
#        and still spawn — the refusal is config-driven, never adapters-
#        driven. The spawn decision itself is fixture-J territory; K pins
#        the rendering.
projK="$SB/projects-k/zeta-k"   # INSIDE the fixture-K scan dir (WATCH_SCAN_DIRS)
claude_k="$SB/home/.claude.json"
tools_conf_k="$SB/home/.config/agenty/tools.json"
run_k() { # $1=command... — fixture K env: own scan dir + board map, LIVE headless spawn
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SUITE/boardmap-k.json" \
    WATCH_SCAN_DIRS="$SB/projects-k" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@"
}
reset_k() {
  rm -rf "$SB/projects-k"
  rm -f "$claude_k" "$tools_conf_k" "$LOG_PATH" "$SUITE/boardmap-k.json" \
        "$SB/home/.config/agenty/prompt-pull.md" "$SB/home/.config/agenty/prompt-continue.md"
  rm -rf "$SB/home/.config/agenty/workflows" "$SB/home/.config/agenty/skills" "$SB/home/.config/agenty/workers"
  rm -f "$STATE_DIR"/*.json
  mkdir -p "$SB/projects-k"
  : > "$KEEP_LOG"
}
seed_k() {
  # The oracle's frozen reference: the seeded legacy prompt files (the
  # pre-LOCA-158 production shape).
  cp "$ROOT/templates/prompt-pull.md" "$SB/home/.config/agenty/prompt-pull.md"
  cp "$ROOT/templates/prompt-continue.md" "$SB/home/.config/agenty/prompt-continue.md"
  # LOCA-158: the Go port composes instead of reading those files — seed the
  # repo's shipped catalog seeds as the user catalog. By the LOCA-157
  # byte-identity contract Compose("worker") is the template's content
  # modulo the trailing newline the spawn path appends back, so both runners
  # render the same bytes (placeholders included).
  cp -r "$ROOT/templates/workflows" "$SB/home/.config/agenty/workflows"
  cp -r "$ROOT/templates/skills"    "$SB/home/.config/agenty/skills"
  # LOCA-214: the worker-type registry seeds ride along — the Go port
  # resolves the spawn prompt through task-rotation (pull → worker /
  # resume → worker-resume) before composing. The suite binary lives in
  # $SUITE, so the exe-relative seed lookup finds nothing; without this the
  # lookup faults, warns into watch.log and drifts the byte comparison.
  cp -r "$ROOT/templates/workers"   "$SB/home/.config/agenty/workers"
  printf '{"$schema-note":"order = priority; first available tool wins","categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}\n' \
    > "$tools_conf_k"
  printf '{"mcpServers":{"paca":{},"doop":{}}}\n' > "$claude_k"
  local nowK; nowK=$(date +%s)
  mkdir -p "$projK"   # the project dir itself — write_marker lands inside it
  write_marker "$projK" $((nowK - 600)) >/dev/null
  jq -c --arg a "$projK" '. + {($a):"pid-test"}' "$SB/boardmap.json" > "$SUITE/boardmap-k.json"
  write_metrics 0 0
}
mkdir -p "$SUITE/empty-adapters"

# ---- act 1: the real registry — both sides render, bytes must agree
reset_k; seed_k
rc=0; run_k AGENTY_ADAPTERS_DIR="$ROOT/adapters" bash "$WATCH_SH" --once > "$SUITE/out-k1-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture K1: oracle --once exited 0" || bad "fixture K1: oracle exited $rc"
cp "$KEEP_LOG" "$SUITE/keep-k1-oracle.txt"
snapshot_state "$SUITE/state-k1-oracle.txt"
dump_log "$SUITE/log-k1-oracle.txt"
reset_k; seed_k
rc=0; run_k AGENTY_ADAPTERS_DIR="$ROOT/adapters" "$GO_BIN" watch --once > "$SUITE/out-k1-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture K1: go --once exited 0" || bad "fixture K1: go exited $rc"
cp "$KEEP_LOG" "$SUITE/keep-k1-go.txt"
snapshot_state "$SUITE/state-k1-go.txt"
dump_log "$SUITE/log-k1-go.txt"
for side in oracle go; do
  kf="$SUITE/keep-k1-$side.txt"
  if grep -qF "## Design Tool — doop" "$kf" && grep -qF "BOARD ACCESS: use the paca MCP tools" "$kf"; then
    ok "fixture K1 ($side): the spawned prompt carries both adapters' prose"
  else
    bad "fixture K1 ($side): rendered prompt missing adapter prose ($(wc -c < "$kf") bytes recorded)"
  fi
  if grep -qF "{{TOOLS." "$kf"; then
    bad "fixture K1 ($side): a placeholder survived into the spawned prompt"
  else
    ok "fixture K1 ($side): no placeholder survived"
  fi
done
if cmp -s "$SUITE/keep-k1-oracle.txt" "$SUITE/keep-k1-go.txt"; then
  ok "fixture K1: the rendered prompt matches the oracle byte-for-byte"
else
  bad "fixture K1: rendered prompt drift — oracle md5 $(md5sum < "$SUITE/keep-k1-oracle.txt" | cut -d' ' -f1), go md5 $(md5sum < "$SUITE/keep-k1-go.txt" | cut -d' ' -f1)"
fi
if diff -u "$SUITE/log-k1-oracle.txt" "$SUITE/log-k1-go.txt" > "$SUITE/diff-k1-log.txt"; then
  ok "fixture K1: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture K1 watch.log differs: $(sed -n '1,8p' "$SUITE/diff-k1-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi
if diff -u "$SUITE/state-k1-oracle.txt" "$SUITE/state-k1-go.txt" > "$SUITE/diff-k1-state.txt"; then
  ok "fixture K1: state writes match the oracle (epochs normalized)"
else
  bad "fixture K1 state drift: $(sed -n '1,10p' "$SUITE/diff-k1-state.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ---- act 2: the registry unreachable — same omission, same warning, still spawning
reset_k; seed_k
rc=0; run_k AGENTY_ADAPTERS_DIR="$SUITE/empty-adapters" bash "$WATCH_SH" --once > "$SUITE/out-k2-oracle.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture K2: oracle --once exited 0" || bad "fixture K2: oracle exited $rc"
cp "$KEEP_LOG" "$SUITE/keep-k2-oracle.txt"
snapshot_state "$SUITE/state-k2-oracle.txt"
dump_log "$SUITE/log-k2-oracle.txt"
reset_k; seed_k
rc=0; run_k AGENTY_ADAPTERS_DIR="$SUITE/empty-adapters" "$GO_BIN" watch --once > "$SUITE/out-k2-go.txt" 2>&1 || rc=$?
(( rc == 0 )) && ok "fixture K2: go --once exited 0" || bad "fixture K2: go exited $rc"
cp "$KEEP_LOG" "$SUITE/keep-k2-go.txt"
snapshot_state "$SUITE/state-k2-go.txt"
dump_log "$SUITE/log-k2-go.txt"
for side in oracle go; do
  kf="$SUITE/keep-k2-$side.txt"
  if [[ ! -s "$kf" ]]; then
    bad "fixture K2 ($side): no spawn — omission must not block the spawn"
    continue
  fi
  ok "fixture K2 ($side): the spawn proceeded without the registry"
  if grep -qF "BOARD ACCESS: use the paca MCP tools" "$kf" || grep -qF "## Design Tool — doop" "$kf"; then
    bad "fixture K2 ($side): placeholder blocks rendered although the registry is missing"
  else
    ok "fixture K2 ($side): the placeholder blocks were omitted"
  fi
  if grep -qF "{{TOOLS." "$kf"; then
    bad "fixture K2 ($side): a literal placeholder leaked into the prompt"
  else
    ok "fixture K2 ($side): no literal placeholder leaked"
  fi
  if grep -qF "prompt render: tools adapters not found — prompt placeholders omitted" "$SUITE/log-k2-$side.txt"; then
    ok "fixture K2 ($side): the missing-registry warning is logged"
  else
    bad "fixture K2 ($side): the render warning is missing from watch.log"
  fi
done
if cmp -s "$SUITE/keep-k2-oracle.txt" "$SUITE/keep-k2-go.txt"; then
  ok "fixture K2: the omitted-render prompt matches the oracle byte-for-byte"
else
  bad "fixture K2: rendered prompt drift — oracle md5 $(md5sum < "$SUITE/keep-k2-oracle.txt" | cut -d' ' -f1), go md5 $(md5sum < "$SUITE/keep-k2-go.txt" | cut -d' ' -f1)"
fi
if diff -u "$SUITE/log-k2-oracle.txt" "$SUITE/log-k2-go.txt" > "$SUITE/diff-k2-log.txt"; then
  ok "fixture K2: watch.log matches the oracle (timestamps normalized)"
else
  bad "fixture K2 watch.log differs: $(sed -n '1,8p' "$SUITE/diff-k2-log.txt" | sed 's/^/ | /' | tr '\n' ';')"
fi

# leave the sandbox as K found it
rm -rf "$SB/projects-k" "$SUITE/empty-adapters"
rm -f "$claude_k" "$tools_conf_k" "$(state_file "$projK")" "$LOG_PATH" \
      "$SB/home/.config/agenty/prompt-pull.md" "$SB/home/.config/agenty/prompt-continue.md"
rm -rf "$SB/home/.config/agenty/workflows" "$SB/home/.config/agenty/skills" "$SB/home/.config/agenty/workers"

# ------------------------------------------- prompt temp-file leak hygiene (LOCA-172)
# `--status` is a READ-ONLY view: it must leave no prompt temp files behind.
# Before LOCA-172 every watch invocation resolved the spawn prompt into temp
# files that were never removed (Go: os.CreateTemp("tmp.") — catalog_prompt.go,
# resolved in watchMain before the one-shot branches; oracle: mktemp fallback —
# watch.sh main()). The harnesses' env -i runs carry no TMPDIR, so those files
# landed in the REAL /tmp: ~24k orphans accumulated on the host in days. Each
# side runs one --status with TMPDIR redirected into the suite and must leave
# zero tmp.* files behind.
leak_check() { # $1=label, $2=leak dir, $3...=command
  local label="$1" leakdir="$2"; shift 2
  mkdir -p "$leakdir"
  timeout 60 env -i PATH="$PATH" HOME="$SB/home" TMPDIR="$leakdir" \
    WATCH_BOARD_API="$BASE_URL" WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" >"$SUITE/$label-status.out" 2>&1
  local rc=$?
  local n; n=$(find "$leakdir" -maxdepth 1 -name 'tmp.*' | wc -l)
  if [[ $rc -ne 0 ]]; then
    bad "LOCA-172 ($label): the --status run failed (rc=$rc) — $(tail -2 "$SUITE/$label-status.out" | tr '\n' ';')"
  elif [[ "$n" == 0 ]]; then
    ok "LOCA-172 ($label): --status left no prompt temp files behind"
  else
    bad "LOCA-172 ($label): --status leaked $n prompt temp file(s): $(find "$leakdir" -maxdepth 1 -name 'tmp.*' -printf '%f ' | head -4)"
  fi
}
leak_check "go" "$SUITE/leak-go" "$GO_BIN" watch --status
leak_check "oracle" "$SUITE/leak-oracle" bash "$WATCH_SH" --status

result
(( FAIL == 0 )) || exit 1
exit 0