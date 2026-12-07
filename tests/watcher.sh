#!/usr/bin/env bash
#
# tests/watcher.sh — hermetic BEHAVIOR suite for the task-rotation watcher.
#
# Why this exists (LOCA-10): the watcher decides when to spawn, rotate,
# reclaim and skip worker sessions around real Paca boards. Testing it must
# never touch the real machine's install, tmux sessions, project repos or
# boards. Everything the watcher talks to is stubbed:
#
#   - $HOME is a throwaway sandbox per scenario (state, logs, config),
#   - tmux runs against a private server (TMUX_TMPDIR inside the sandbox,
#     with $TMUX unset so the inherited pane pointer cannot override it),
#   - the wrapper (AGENTY_BIN) is a stub that only records invocations,
#   - the Paca board REST API and vLLM /metrics are served by a local stub
#     server on 127.0.0.1 (ephemeral port) with per-scenario fixtures,
#   - WATCH_SCAN_DIRS points at fake project dirs the suite creates.
#
# The watcher runs in --once mode (single deterministic pass, no flock, no
# daemon) with all cooldowns at 0 and WATCH_NEW_SESSION_MODE=-p (headless
# spawn path: no REPL typing, no MCP settle wait), so each pass is fast.
# S18/S19 override WATCH_NEW_SESSION_MODE back to EMPTY and swap the stub
# wrapper for one that really creates a session (fresh marker + tmux pane
# running a fake REPL), so do_spawn's interactive typed-prompt path —
# repl_ready gate, chunked send, Enter, the session-scoped conv_prompt_fresh
# verify and its retry loop — runs end to end. That path needs a real pane,
# so those scenarios are the slower ones (~10–70 s each).
#
# Coverage: discovery + decision table, PULL spawn on a board with work,
# board-empty skip + recheck backoff, Blocked-lane exclusion, Epic-only lane
# exclusion, no-active-sprint, fail-open "unknown" spawn when the board API
# is down or the project is unmapped, busy-engine gate (no free slot),
# external-session exemption, handoff rotation (C-c → kill → CONTINUE),
# done-marker rotation (board with work AND board empty), zombie (EXITED)
# reclaim, stuck-session reclaim, stall reclaim, pause file, --status
# read-only rendering, the LOCA-14 legacy-marker fallback (S20: a
# pre-rename done marker is honoured and consumed from its actual path),
# and the interactive typed-prompt verification
# (S18: a <pasted_content>-wrapped submission — the claude 2.1.337 shape —
# verifies on attempt 1; S19: an inconclusive verify with a BUSY REPL must
# not re-type a duplicate prompt — both LOCA-11 guards).
#
# Exit: 0 = no failures, 1 = at least one FAIL. The sandbox dir is kept for
# debugging when the suite fails (or always with LC_WATCHER_KEEP=1).

set -u

# INCIDENT 2026-12-07 (LOCA-10 overnight): tmux isolation here relies on
# TMUX_TMPDIR, but $TMUX — inherited by every process inside a tmux pane —
# takes precedence over it: with $TMUX set, ANY tmux command from this suite
# (tmux_iso kill-server in new_sandbox/cleanup) connects to the REAL server
# and kills it, along with every session on it — including the very worker
# session running the suite. That killed 16+ watcher-spawned worker sessions
# between 00:15 and 10:32 on 2026-12-07 (each ~2 min after spawn, each
# leaving an abandoned /tmp/lc-watcher-tests.* sandbox; the runner's Bash
# tool died with exit 137 and the suite child with SIGTERM "Terminated").
# Worker sessions always run inside a tmux pane, so this suite MUST scrub
# $TMUX before any tmux call. run_watch/run_status already scrub the whole
# environment via `env -i`; this covers the suite's own tmux usage.
unset TMUX

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
WATCH_SH="$ROOT/watchers/task-rotation/watch.sh"
BASH_RUN="$(command -v bash)"

PASS=0; FAIL=0
ok()  { PASS=$((PASS+1)); printf 'PASS  %s\n' "$*"; }
bad() { FAIL=$((FAIL+1)); printf 'FAIL  %s\n' "$*"; }

# ------------------------------------------------------------- preflight
for t in tmux jq python3 pstree curl find sha256sum md5sum date stat sed awk; do
  command -v "$t" >/dev/null 2>&1 || bad "required tool missing: $t"
done
if (( FAIL > 0 )); then
  printf 'RESULT: 0 passed, %d failed — preflight failed, suite cannot run\n' "$FAIL"
  exit 1
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/lc-watcher-tests.XXXXXX")"
mkdir -p "$SUITE/live" "$SUITE/tmux"
KEEP_LOG="$SUITE/stub-spawn.log"; : > "$KEEP_LOG"

cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  TMUX_TMPDIR="$SUITE/tmux" tmux kill-server 2>/dev/null || true
  if (( FAIL > 0 )) || [[ "${LC_WATCHER_KEEP:-0}" == "1" ]]; then
    printf 'sandbox kept for debugging: %s\n' "$SUITE"
  else
    rm -rf "$SUITE"
  fi
}
trap cleanup EXIT

# ------------------------------------------------------- stub HTTP server
# Serves, from control files under $SUITE/live that the harness rewrites per
# scenario: vLLM /metrics, and the Paca REST shapes board_work/needs_penpot
# consume (sprints, task-statuses, task-types, tasks with server-side
# sprint_id/status_id filtering). Anything else → 404 (curl -f fails → the
# watcher's "unknown" fail-open path).
cat > "$SUITE/stub_server.py" <<'PY'
import http.server, json, os, sys, urllib.parse

LIVE = os.path.abspath(sys.argv[1])
PORTFILE = sys.argv[2]

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _raw(self, code, body, ctype="application/json"):
        b = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def _ctl(self, name):
        p = os.path.join(LIVE, name)
        return open(p).read() if os.path.exists(p) else None

    def do_GET(self):
        u = urllib.parse.urlparse(self.path)
        q = urllib.parse.parse_qs(u.query)
        if u.path == "/metrics":
            t = self._ctl("metrics.txt")
            if t is None:
                self._raw(500, "{}")
            else:
                self._raw(200, t, "text/plain")
            return
        parts = [p for p in u.path.split("/") if p]
        # /api/v1/projects/<pid>/{sprints,task-statuses,task-types,tasks}
        if len(parts) >= 5 and parts[0] == "api" and parts[1] == "v1" and parts[2] == "projects":
            rest = "/".join(parts[4:])
            if rest == "tasks":
                tasks = json.loads(self._ctl("board-tasks.json") or "[]")
                sp = (q.get("sprint_id") or [None])[0]
                st = (q.get("status_id") or [None])[0]
                out = [t for t in tasks
                       if (sp is None or t.get("sprint_id") == sp)
                       and (st is None or t.get("status_id") == st)]
                self._raw(200, json.dumps({"success": True, "data": {"items": out}}))
                return
            if rest in ("sprints", "task-statuses", "task-types"):
                t = self._ctl("board-" + rest + ".json")
                if t is None:
                    self._raw(404, "{}")
                else:
                    self._raw(200, t)
                return
        self._raw(404, "{}")

srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(PORTFILE, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$SUITE/stub_server.py" "$SUITE/live" "$SUITE/port" </dev/null >/dev/null 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do [[ -s "$SUITE/port" ]] && break; sleep 0.1; done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub HTTP server did not start"
  printf 'RESULT: 0 passed, %d failed\n' "$FAIL"
  exit 1
fi
PORT="$(cat "$SUITE/port")"
BASE_URL="http://127.0.0.1:$PORT"

# --------------------------------------------------------- fake `claude`
# session_state detects RUNNING via `pstree -p <pane_pid>` matching a process
# named exactly `claude` (DESIGN.md: the real claude is a native binary whose
# comm is `claude`). A copy of /bin/sleep named `claude` reproduces that
# exactly; `sleep 600` keeps it alive for the scenario.
cp /bin/sleep "$SUITE/bin-claude"
FAKE_CLAUDE="$SUITE/bin-claude"

# Stub wrapper: records every invocation (cwd + args) instead of starting a
# session. The watcher calls it as:  agenty-stub [-p <prompt>]
cat > "$SUITE/bin-agenty-stub" <<EOF
#!/usr/bin/env bash
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
exit 0
EOF
chmod +x "$SUITE/bin-agenty-stub"

# ------------------------------------------------------------ fixtures
tmux_iso() { TMUX_TMPDIR="$SUITE/tmux" tmux "$@"; }

write_metrics() { # $1=running $2=waiting
  cat > "$SUITE/live/metrics.txt" <<EOF
# HELP stub metrics for the watcher behavior suite
vllm:num_requests_running{model_name="stub"} $1
vllm:num_requests_waiting{model_name="stub"} $2
vllm:cache_config_info{kv_cache_max_concurrency="4.0",model_name="stub"} 1
EOF
}

# Board fixtures. Lanes: Todo (category todo), In Progress (inprogress),
# Blocked (inprogress, name contains "blocked" → NOT workable), Done,
# Backlog (category backlog → never pulled). Epics are task-type filtered.
board_fixtures() { # $1=mode: work|empty|blocked|epic|nosprint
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
  case "$1" in
    nosprint)
      cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-done","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
      ;;
    *)
      cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"},
 {"id":"sp-new","status":"active","created_at":"2026-12-05T00:00:00Z"},
 {"id":"sp-done","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
      ;;
  esac
  case "$1" in
    work)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t1","name":"Real work item","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo","description":"neutral description"},
 {"id":"t2","name":"In flight item","task_type_id":"ty-story","sprint_id":"sp-new","status_id":"st-ip","description":"neutral"}]
EOF
      ;;
    blocked)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t3","name":"Parked question","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-blocked","description":"waiting on operator"}]
EOF
      ;;
    epic)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t4","name":"Container item","task_type_id":"ty-epic","sprint_id":"sp-old","status_id":"st-todo","description":"an epic never renders as work"}]
EOF
      ;;
    nosprint)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t5","name":"Old sprint item","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo","description":"sprint completed away"}]
EOF
      ;;
    empty)
      printf '[]\n' > "$SUITE/live/board-tasks.json"
      ;;
  esac
}

write_boardmap() { # proj... → boardmap.json mapping each to a test project id
  local q='{}' p
  for p in "$@"; do q=$(jq -c --arg p "$p" '.[$p]="pid-test"' <<<"$q"); done
  printf '%s\n' "$q" > "$SB/boardmap.json"
}

# ------------------------------------------------------------- sandbox
SB=""
new_sandbox() { # $1=scenario name
  tmux_iso kill-server 2>/dev/null || true
  SB="$SUITE/scen-$1"
  rm -rf "$SB"
  mkdir -p "$SB/home/.config/agenty" "$SB/projects"
  rm -f "$SUITE"/live/* 2>/dev/null || true
  : > "$KEEP_LOG"
  # Fake MCP config: paca_api needs an API key to even try; this one is a
  # fixture value, never a real credential.
  printf '{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"stub-key-for-tests"}}}}\n' \
    > "$SB/home/.config/agenty/mcp-keep.json"
  printf '{}\n' > "$SB/boardmap.json"
}

new_project() { # $1=name → echoes the project dir
  local d="$SB/projects/$1"
  mkdir -p "$d"
  printf '%s' "$d"
}

# Marker file (.agenty-session) — discovery + session identity.
# started= is the session start epoch as "YYYY-MM-DD HH:MM:SS" (the format
# marker_started_epoch parses back with date -d).
write_marker() { # $1=proj $2=started_epoch → echoes the session name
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

# A RUNNING session: tmux session with the derived framework name whose pane
# runs the fake `claude` (sleep copy). Waits for the pane pid to exist.
# The pane shell traps and IGNORES SIGINT before exec'ing the fake claude:
# the real claude survives the watcher's gentle-stop C-c (it interrupts the
# turn, the process lives on), and the C-c → grace → kill rotation machine
# only advances while the session is still RUNNING — a pane process that dies
# on C-c makes the tmux session vanish a pass early, so the handoff/done
# scenarios never reach their kill stage (S10/S11/S12 failures, 2026-12-07).
# An ignored disposition survives exec(2), so the pane process stays named
# `claude` for session_state's pstree detection.
make_running_session() { # $1=proj $2=started_epoch → echoes session name
  local proj="$1" started="$2" sess i
  sess=$(write_marker "$proj" "$started")
  tmux_iso new-session -d -s "$sess" -c "$proj" "trap '' INT; exec $FAKE_CLAUDE 600"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# A ZOMBIE (EXITED) session: right name, but no process named `claude` in the
# pane tree (plain sleep) — session_state reports EXITED.
make_zombie_session() { # $1=proj $2=started_epoch → echoes session name
  local proj="$1" started="$2" sess i
  sess=$(write_marker "$proj" "$started")
  tmux_iso new-session -d -s "$sess" -c "$proj" /bin/sleep 600
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# Conversation dir with one .jsonl (claude logs live under $HOME/.claude/
# projects/<proj-with-slashes-as-dashes>/). Echoes the fingerprint the watcher
# computes (conv_dir_fingerprint: "<size> <name>" lines, sorted).
make_conv_dir() { # $1=proj → echoes fingerprint
  local proj="$1" esc d
  esc="${proj//\//-}"
  d="$SB/home/.claude/projects/$esc"
  mkdir -p "$d"
  printf '{"type":"user","message":{"content":"seed entry"}}\n' > "$d/sess1.jsonl"
  find "$d" -maxdepth 1 -name '*.jsonl' -printf '%s %f\n' | sort
}

# Interactive-spawn fixtures (LOCA-11): a wrapper stub that really creates a
# session — fresh marker + tmux pane running a FAKE REPL — so do_spawn's
# typed-prompt verify path (repl_ready gate, chunked send, Enter, the
# session-scoped conv_prompt_fresh check and its retry loop) runs end to end,
# hermetically. The fake REPL shows the idle footer repl_ready() greps for,
# reads the typed line from the pane, then plays a busy turn — optionally
# recording the prompt as a conversation entry wrapped in <pasted_content>
# tags exactly like claude 2.1.337 records pasted input (the LOCA-11
# regression shape). mode=wrap records the wrapped entry; mode=silent keeps
# the conversation quiet (the verify can then never succeed — that is the
# busy-REPL no-retype guard's input). Every received line is appended to
# $3, so a scenario can count how many times the watcher typed.
make_repl_stub() { # $1=mode(wrap|silent) $2=busy-seconds $3=record-file
  local mode="$1" busy="$2" rec="$3"
  cat > "$SUITE/fake-repl.py" <<'PYEOF'
#!/usr/bin/env python3
# Fake claude REPL for tests/watcher.sh S18/S19 (LOCA-11). Phases:
#
#   idle — clears the screen, prints the footer repl_ready() greps for, then
#          blocks on input(): the watcher's tmux send-keys text + Enter
#          arrive as one line through the pane pty (echo is off, set by the
#          wrapper, so the footer stays on screen while text accumulates).
#   turn — appends the received line to the record file, optionally writes
#          the conversation entry WRAPPED in <pasted_content> tags (claude
#          2.1.337 shape), shows a busy line with NO footer and sleeps.
#
# Loops until the suite's tmux kill-server ends it.
import datetime, json, os, sys, time

mode = sys.argv[1]          # wrap = record a wrapped conversation entry
busy = float(sys.argv[2])  # seconds the fake turn stays busy
rec = sys.argv[3]          # every received line is appended here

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
    if mode == "wrap" and line.strip():
        ts = datetime.datetime.now(datetime.timezone.utc).isoformat()
        content = '\n\n<pasted_content id="f001">\n' + line + '\n</pasted_content id="f001">\n'
        with open(conv, "a") as f:
            f.write(json.dumps({"type": "user",
                                "message": {"content": content},
                                "timestamp": ts}) + "\n")
    show("✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n")
    time.sleep(busy)
PYEOF
  cat > "$SUITE/bin-claude-repl" <<EOF
#!/usr/bin/env bash
# Test wrapper for the INTERACTIVE spawn path (tests/watcher.sh S18/S19,
# LOCA-11): records the invocation like the headless stub, then does what
# the real wrapper does — writes a fresh session marker and creates the
# tmux session — but the pane runs the fake REPL instead of claude.
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
proj="\$PWD"
base=\$(basename "\$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "\$base" ]] || base=root
h=\$(printf '%s' "\$proj" | md5sum | cut -c1-8)
sess="lc-\${base}-\${h}"
{
  printf 'session=%s\n' "\$sess"
  printf 'project=%s\n' "\$proj"
  printf 'started=%s\n' "\$(date '+%F %T')"
} > "\$proj/.agenty-session"
tmux new-session -d -s "\$sess" -c "\$proj" "trap '' INT; stty -echo 2>/dev/null; exec python3 $SUITE/fake-repl.py $mode $busy $rec"
exit 0
EOF
  chmod +x "$SUITE/bin-claude-repl"
}

# ---------------------------------------------------------- state helpers
state_file() {
  printf '%s/%s.json' "$SB/home/.local/state/agenty/watch" \
    "$(printf '%s' "$1" | sha256sum | cut -c1-8)"
}
state_init() {
  local f; f=$(state_file "$1")
  mkdir -p "$(dirname "$f")"
  jq -n --arg p "$1" '{project:$p}' > "$f"
}
state_set() { # proj field value
  local f; f=$(state_file "$1"); local tmp; tmp=$(mktemp)
  if jq --arg f "$2" --arg v "$3" '.[$f]=$v' "$f" > "$tmp" 2>/dev/null; then
    mv -f "$tmp" "$f"
  else
    rm -f "$tmp"
  fi
}
state_get() { # proj field
  local f; f=$(state_file "$1")
  [[ -f "$f" ]] && jq -r --arg f "$2" '.[$f] // empty' "$f" 2>/dev/null
  return 0
}

# ------------------------------------------------------------ the runner
# Every watcher invocation gets a fully isolated environment: throwaway HOME
# (state/log/config), private tmux server, stub wrapper, stub board + metrics
# endpoints, fake scan dirs, zeroed cooldowns, headless spawn mode. Extra
# key=value arguments override the base env (env applies them last-wins).
run_watch() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$BASH_RUN" "$WATCH_SH" --once > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "watcher --once exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

run_status() { # $1=out-file — same env, --status (read-only) mode
  local out="$1" rc=0
  shift
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$BASH_RUN" "$WATCH_SH" --status > "$out" 2>&1 || rc=$?
  (( rc != 0 )) && bad "watcher --status exited $rc (output: $out)"
  return 0
}

# ------------------------------------------------------------ assertions
assert_out() { # out-file fixed-string label
  if grep -qF "$2" "$1"; then ok "$3"; else
    bad "$3 — output missing: '$2'"
    tail -n 8 "$1" | sed 's/^/    | /'
  fi
}
assert_no_out() { # out-file fixed-string label
  if grep -qF "$2" "$1"; then bad "$3 — output unexpectedly contains: '$2'"; else ok "$3"; fi
}
assert_log() { # fixed-string label  (watcher's own log file)
  local lf="$SB/home/.local/state/agenty/watch.log"
  if grep -qF "$1" "$lf" 2>/dev/null; then ok "$2"; else bad "$2 — watcher log missing: '$1'"; fi
}
assert_spawn_count() { # n label
  local n; n=$(grep -c . "$KEEP_LOG" 2>/dev/null || true); n=${n:-0}
  if [[ "$n" == "$1" ]]; then ok "$2 (spawn calls: $n)"; else
    bad "$2 — expected $1 spawn call(s), got $n"; sed 's/^/    | /' "$KEEP_LOG" | head -n 4
  fi
}
assert_spawn_prompt() { # pull|continue label
  local pat
  case "$1" in
    pull) pat="Check this project" ;;
    continue) pat="previous session left HANDOFF" ;;
  esac
  if grep -qF "$pat" "$KEEP_LOG" 2>/dev/null; then ok "$2"; else bad "$2 — no $1 prompt reached the stub wrapper"; fi
}
assert_state_num_gt() { # proj field threshold label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" =~ ^[0-9]+$ ]] && (( v > $3 )); then ok "$4"; else bad "$4 — $2='$v' is not a number > $3"; fi
}
assert_state_num_ge() { # proj field threshold label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" =~ ^[0-9]+$ ]] && (( v >= $3 )); then ok "$4"; else bad "$4 — $2='$v' is not a number >= $3"; fi
}
assert_state_eq() { # proj field value label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" == "$3" ]]; then ok "$4"; else bad "$4 — $2='$v', expected '$3'"; fi
}
assert_state_empty() { # proj field label
  local v; v=$(state_get "$1" "$2")
  if [[ -z "$v" ]]; then ok "$3"; else bad "$3 — $2='$v', expected empty"; fi
}
assert_sess_alive() { # sess label
  if tmux_iso has-session -t "$1" 2>/dev/null; then ok "$2"; else bad "$2 — session $1 is gone"; fi
}
assert_sess_gone() { # sess label
  if tmux_iso has-session -t "$1" 2>/dev/null; then bad "$2 — session $1 still alive"; else ok "$2"; fi
}
assert_nolog() { # fixed-string label  (watcher's own log file)
  local lf="$SB/home/.local/state/agenty/watch.log"
  if grep -qF "$1" "$lf" 2>/dev/null; then
    bad "$2 — watcher log unexpectedly contains: '$1'"
  else ok "$2"; fi
}

# ============================================================ scenarios

s01_spawn_pull_on_work() {
  echo "== S01 discovery + PULL spawn when the board has work =="
  new_sandbox s01
  local proj now t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn on a board with work"
  assert_out "$SB/out.txt" "cap=1" "engine cap parsed from stub metrics (WATCH_MAX_SESSIONS=1)"
  assert_out "$SB/out.txt" "kv_cache_max_concurrency=4.0" "kv concurrency label read from stub /metrics"
  assert_spawn_count 1 "wrapper invoked exactly once"
  assert_spawn_prompt pull "spawn carried the PULL prompt"
  grep -qF "cwd=$proj" "$KEEP_LOG" && ok "wrapper ran in the project dir" \
    || bad "wrapper did not run in the project dir"
  # >= not >: the watcher stamps these with its own pass clock, which lands
  # in the SAME second as the scenario's t0 whenever the pass is fast —
  # strict > made S01 flaky at the second boundary (2026-12-07 run 6).
  assert_state_num_ge "$proj" spawned_at "$t0" "state records the spawn"
  assert_state_num_ge "$proj" last_spawn_at "$t0" "state records last_spawn_at"
}

s02_board_empty_skips() {
  echo "== S02 empty board → no spawn + recheck backoff =="
  new_sandbox s02
  local proj now t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  # The watcher renders the REST verdict with the "empty:" prefix stripped
  # (watch.sh: "board empty (REST ${bv#empty:})") — pin that exact shape.
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "decision: board empty, PULL skipped"
  assert_spawn_count 0 "no session spawned for an empty board"
  assert_state_num_gt "$proj" backoff_until "$((t0 + 800))" "recheck backoff armed (~900 s)"
}

s03_blocked_lane_not_pulled() {
  echo "== S03 a Blocked-lane-only board is NOT workable =="
  new_sandbox s03
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures blocked
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "Blocked lane excluded from workable lanes"
  assert_spawn_count 0 "no spawn while the only task sits in Blocked"
}

s04_epic_only_lane_is_empty() {
  echo "== S04 an Epic-only lane counts as empty =="
  new_sandbox s04
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures epic
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "Epic-only lane does not count as work"
  assert_spawn_count 0 "no spawn for an Epic-only board"
}

s05_no_active_sprint() {
  echo "== S05 no active sprint → queue exhausted =="
  new_sandbox s05
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures nosprint
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST no-active-sprint)" "no active sprint reads as empty"
  assert_spawn_count 0 "no spawn without an active sprint"
}

s06_api_down_fail_open() {
  echo "== S06 board API unreachable → spawn unverified (fail open) =="
  new_sandbox s06
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty   # would read "empty" IF the API were reachable
  write_boardmap "$proj"
  # Board API on a dead port; the vLLM metrics stub stays up (the two are
  # separate knobs — WATCH_BOARD_API vs AGENTY_VLLM_URL).
  run_watch "$SB/out.txt" WATCH_BOARD_API="http://127.0.0.1:9"
  assert_out "$SB/out.txt" "spawned PULL unverified" "API failure never reads as an empty board"
  assert_spawn_count 1 "fail-open spawn happened"
  assert_spawn_prompt pull "fail-open spawn carried the PULL prompt"
}

s07_unmapped_project_fail_open() {
  echo "== S07 project not in the board map → spawn unverified =="
  new_sandbox s07
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty
  # boardmap stays {} — the project is unmapped.
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "spawned PULL unverified" "unmapped project spawns unverified, not skipped"
  assert_spawn_count 1 "unmapped spawn happened"
}

s08_busy_engine_no_slot() {
  echo "== S08 engine busy → no free slot → no spawn =="
  new_sandbox s08
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 5 0    # 5 full-context requests ≥ SESS_CAP 1 → box full
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "no free slot" "busy engine blocks the spawn gate"
  assert_spawn_count 0 "no spawn while the engine is over its concurrency cap"
}

s09_external_session_never_rotated() {
  echo "== S09 external (human-started) session is never rotated =="
  new_sandbox s09
  local proj now sess hsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  # No state seeding: spawned_marker_started absent → the running session is
  # classified EXTERNAL (a human started it).
  printf '# HANDOFF — alpha\n\nQueue: none. Written by the human mid-flow.\n' > "$proj/HANDOFF.md"
  hsha=$(sha256sum "$proj/HANDOFF.md" | cut -d' ' -f1)
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "external/manual session" "pass 1: external session left alone"
  # Pass 2 with prev_handoff_hash now set (stable+fresh) — the external
  # exemption must still hold: no C-c, no kill.
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "external/manual session" "pass 2: still untouched despite a stable fresh handoff"
  assert_sess_alive "$sess" "external session still alive after two passes"
  assert_state_empty "$proj" gentle_at "no gentle-stop staged for an external session"
  assert_spawn_count 0 "no spawn triggered by an external session's handoff"
  assert_state_eq "$proj" prev_handoff_hash "$hsha" "handoff hash bookkeeping still runs"
}

s10_handoff_rotation() {
  echo "== S10 handoff rotation: C-c → kill → CONTINUE spawn =="
  new_sandbox s10
  local proj now sess hsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf '# HANDOFF — alpha\n\nCurrent task: nothing in flight.\n' > "$proj/HANDOFF.md"
  hsha=$(sha256sum "$proj/HANDOFF.md" | cut -d' ' -f1)
  # Watcher-owned: spawned_marker_started == the marker's start epoch; the
  # handoff is already "stable" (prev hash seeded) so pass 1 triggers.
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_handoff_hash "$hsha"
  # The kill-stage CONTINUE spawn is gated on a free KV slot, and the gate
  # needs the engine reachable (FREE_SLOT requires VLLM_UP=1) — without this
  # the pass-2 rotation kills but never spawns ("no free slot").
  write_metrics 0 0
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent" "pass 1: gentle stop staged (C-c)"
  assert_sess_alive "$sess" "session survives the gentle stage"
  assert_spawn_count 0 "nothing spawned before the kill stage"
  assert_state_num_gt "$proj" gentle_at "$((now - 10))" "gentle_at recorded"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "rotated → CONTINUE" "pass 2: killed + CONTINUE spawn"
  assert_sess_gone "$sess" "session killed at the grace stage"
  assert_state_eq "$proj" consumed_hash "$hsha" "handoff hash marked consumed"
  assert_spawn_count 1 "exactly one spawn (the CONTINUE replacement)"
  assert_spawn_prompt continue "replacement carried the CONTINUE prompt"
}

s11_done_marker_with_work() {
  echo "== S11 done-marker rotation, board has work → PULL =="
  new_sandbox s11
  local proj now sess dsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf 'done=%s\nlast_task=LOCA-X\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  dsha=$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$dsha"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged for the done marker"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed → PULL" "pass 2: killed + PULL spawn (board has work)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.agenty-done" ]] && ok "consumed done-marker deleted" \
    || bad "consumed done-marker still present"
  assert_state_eq "$proj" consumed_done_hash "$dsha" "done hash marked consumed"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "replacement carried the PULL prompt"
}

s12_done_marker_with_empty_board() {
  echo "== S12 done-marker rotation, board empty → backoff, no spawn =="
  new_sandbox s12
  local proj now sess t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf 'done=%s\nlast_task=none\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)"
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed — board empty" "pass 2: killed, PULL deferred (REST confirmed empty)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.agenty-done" ]] && ok "consumed done-marker deleted" \
    || bad "consumed done-marker still present"
  assert_spawn_count 0 "no PULL spawn while the board is confirmed empty"
  assert_state_num_gt "$proj" backoff_until "$((t0 + 800))" "recheck backoff armed"
}

s13_zombie_reclaim() {
  echo "== S13 zombie (EXITED) session reclaimed =="
  new_sandbox s13
  local proj now sess
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_zombie_session "$proj" $((now - 7200)))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_log "reclaimed zombie session" "zombie session reclaimed (watcher log)"
  assert_sess_gone "$sess" "zombie session killed"
  assert_out "$SB/out.txt" "spawned PULL" "replacement PULL spawned for the board's work"
  assert_spawn_count 1 "exactly one spawn"
}

s14_stuck_reclaim() {
  echo "== S14 stuck session (prompt never submitted) reclaimed =="
  new_sandbox s14
  local proj now sess fp
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  fp=$(make_conv_dir "$proj")
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" conv_baseline "$fp"   # conversation unchanged since spawn
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt" WATCH_STUCK_MIN=0
  assert_out "$SB/out.txt" "reclaimed stuck session" "stuck session reclaimed → PULL respawn"
  assert_sess_gone "$sess" "stuck session killed"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "respawn carried the PULL prompt"
  assert_state_num_gt "$proj" rotated_at 0 "rotated_at recorded"
}

s15_stall_reclaim() {
  echo "== S15 stalled session (no markers, no activity) reclaimed =="
  new_sandbox s15
  local proj now sess fp
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  fp=$(make_conv_dir "$proj")
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" conv_baseline "$fp"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # Stuck guard far in the future, stall guard armed at 0 → the stall branch.
  run_watch "$SB/out.txt" WATCH_STUCK_MIN=100000 WATCH_STALL_MIN=0
  assert_out "$SB/out.txt" "reclaimed stalled session" "stalled session reclaimed → PULL respawn"
  assert_sess_gone "$sess" "stalled session killed"
  assert_spawn_count 1 "exactly one spawn"
}

s16_pause_file() {
  echo "== S16 pause file → project skipped entirely =="
  new_sandbox s16
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  touch "$proj/.agenty-watch-pause"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "paused (pause file present)" "paused project reported as paused"
  assert_out "$SB/out.txt" "PAUSED" "state column shows PAUSED"
  assert_spawn_count 0 "no spawn for a paused project even with board work"
}

s17_status_readonly() {
  echo "== S17 --status renders the table and never spawns or writes state =="
  new_sandbox s17
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_status "$SB/out.txt"
  assert_out "$SB/out.txt" "agenty watch —" "decision table rendered"
  assert_out "$SB/out.txt" "alpha" "project visible in the table"
  assert_spawn_count 0 "--status never spawns"
  assert_state_empty "$proj" last_spawn_at "--status never writes spawn state"
}

# S18/S19 — the interactive typed-prompt path (LOCA-11). Both override the
# headless default (WATCH_NEW_SESSION_MODE=) and use the REPL stub wrapper,
# so do_spawn runs its real type → Enter → session-scoped verify loop
# against the fake REPL. The prompt it types is the built-in PULL prompt
# ("Check this project's Paca board …"), flattened to one line.

s18_typed_prompt_wrap_verifies() {
  echo "== S18 interactive spawn: <pasted_content>-wrapped submission verifies (LOCA-11) =="
  new_sandbox s18
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # wrap + a short busy phase: the fake records the wrapped entry the moment
  # Enter lands, so a correct verify succeeds on attempt 1 within ~1 s.
  make_repl_stub wrap 3 "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-repl"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn (interactive path)"
  assert_log "typed + VERIFIED" "wrapped paste (claude 2.1.337 shape) confirmed submitted"
  assert_nolog "not confirmed submitted" "no false submission failure"
  assert_nolog "attempt 2/3" "no retry attempts after a successful verify"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "the PULL prompt reached the REPL exactly once"
  else
    bad "expected the prompt once, got $n received line(s) in $rec"
  fi
}

s19_busy_repl_no_retype() {
  echo "== S19 busy REPL + inconclusive verify → no duplicate re-type (LOCA-11 guard) =="
  new_sandbox s19
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # silent: the fake never writes a conversation entry, so the verify can
  # never succeed; busy=25 s outlasts the 15 s verify window, so when the
  # guard checks, the REPL is mid-turn (no idle footer on screen) — the
  # state that means "Enter was received, the turn is running".
  make_repl_stub silent 25 "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-repl"
  assert_log "REPL is BUSY" "busy-REPL guard fired on an inconclusive verify"
  assert_nolog "attempt 2/3" "no re-type into a busy REPL"
  assert_nolog "not confirmed submitted" "no false failure ERROR while the turn runs"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "prompt reached the REPL exactly once" \
    || bad "prompt reached the REPL $n times — expected exactly 1"
}

s20_legacy_done_marker() {
  echo "== S20 legacy (pre-rename) done marker honoured — LOCA-14 fallback =="
  new_sandbox s20
  local proj now sess
  local OLDDONE="local-claude"   # LOCA-14: pre-rename marker prefix (stages the legacy marker)
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  # A session spawned BEFORE the cut-over wrote the old-name marker. The
  # migration renames every marker that existed at cut-over, so any old-name
  # marker seen afterwards is fresh and must be honoured exactly like the
  # new-name one — and consumption must delete the ACTUAL (old-name) path,
  # not a hard-coded new-name guess (watch.sh marker_path / DONE_PATH).
  printf 'done=%s\nlast_task=LOCA-X\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.$OLDDONE-done"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$(sha256sum "$proj/.$OLDDONE-done" | cut -d' ' -f1)"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged for the OLD-name done marker"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed → PULL" "pass 2: killed + PULL spawn (board has work)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.$OLDDONE-done" ]] && ok "consumed OLD-name done-marker deleted (actual path)" \
    || bad "consumed OLD-name done-marker still present"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "replacement carried the PULL prompt"
}

ALL_SCENARIOS=(s01_spawn_pull_on_work
  s02_board_empty_skips
  s03_blocked_lane_not_pulled
  s04_epic_only_lane_is_empty
  s05_no_active_sprint
  s06_api_down_fail_open
  s07_unmapped_project_fail_open
  s08_busy_engine_no_slot
  s09_external_session_never_rotated
  s10_handoff_rotation
  s11_done_marker_with_work
  s12_done_marker_with_empty_board
  s13_zombie_reclaim
  s14_stuck_reclaim
  s15_stall_reclaim
  s16_pause_file
  s17_status_readonly
  s18_typed_prompt_wrap_verifies
  s19_busy_repl_no_retype
  s20_legacy_done_marker)

# LC_WATCHER_ONLY="s18_typed_prompt_wrap_verifies,…" runs a subset — a
# development aid for targeted iteration; the gate (tests/smoke.sh) and the
# pre-commit hook never set it, so they always run the full suite.
ONLY="${LC_WATCHER_ONLY:-}"
for s in "${ALL_SCENARIOS[@]}"; do
  if [[ -z "$ONLY" || ",$ONLY," == *",$s,"* ]]; then "$s"; fi
done

echo
printf 'RESULT: %d passed, %d failed\n' "$PASS" "$FAIL"
[[ $FAIL -eq 0 ]] || exit 1
exit 0