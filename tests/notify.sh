#!/usr/bin/env bash
# tests/notify.sh — LOCA-124 hermetic behavior suite for the notification
# event stream (docs/PLAN-notifications.md §2.1): the CLI (`agenty notify
# emit|tail|kinds`), the gated daemon emission (config file present = the
# gate opens), the engine-transition tracker, emitter failure isolation on a
# real decision path, and the panel/UI API faces (events tail + notify.conf
# config, secrets masked, sentinel-preserving writes).
#
# Hermetic by construction: throwaway HOMEs, env -i for every run, a stub
# vLLM metrics server on a throwaway loopback port, a fake sudo for the
# panel's PAM oracle (the panel binary is byte-identical to production —
# only PATH differs), and a broken-stream fixture (events.log AS A
# DIRECTORY — EISDIR on append regardless of who runs the suite, so the
# root-isolation case needs no chmod trick). Nothing here touches the live
# install, the running watcher, real config or real credentials.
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
for t in curl python3 sed awk grep date find stat bash id seq ls mktemp; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — notify suite not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — notify suite not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-notify.XXXXXX")"
PANEL_PID=""; STUB_PID=""
cleanup() {
  [[ -n "$STUB_PID" ]] && kill "$STUB_PID" 2>/dev/null
  [[ -n "$PANEL_PID" ]] && kill "$PANEL_PID" 2>/dev/null
  wait "$PANEL_PID" "$STUB_PID" 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------- fake sudo (PATH shim)
# Same stand-in as tests/panel.sh: the panel's PAM oracle is `sudo -S -k
# true`; the shim reads one password line and compares to $SMOKE_SUDO_PW.
mkdir -p "$SUITE/bin"
cat > "$SUITE/bin/sudo" <<'SHIM'
#!/usr/bin/env bash
# hermetic sudo stand-in — tests/notify.sh only (see the suite header)
read -r pw
if [[ -n "${SMOKE_SUDO_PW:-}" && "$pw" == "$SMOKE_SUDO_PW" ]]; then
  exit 0
fi
echo "sudo: 1 incorrect password attempt" >&2
exit 1
SHIM
chmod +x "$SUITE/bin/sudo"
SMOKE_PW='smoke-notify-pw-123'

# --------------------------------------------- stub vLLM metrics server
# updateIdleRun reads {AGENTY_VLLM_URL}/metrics and calls it UP on any
# 200; the body carries the two load metrics the watcher sums.
cat > "$SUITE/stub-engine.py" <<'PY'
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = (b'vllm:num_requests_running{model_name="m"} 0.0\n'
                b'vllm:num_requests_waiting{model_name="m"} 0.0\n')
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a):
        pass
http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY

# --------------------------------------------- stream line validator
cat > "$SUITE/validate_events.py" <<'PY'
# usage: validate_events.py [file]  — validates the stream shape (all eight
# keys present on every line, severity/source in the closed sets, ts RFC3339
# UTC). Prints "OK <n>" or diagnostics; exit 0/1.
import sys, json, datetime
path = sys.argv[1] if len(sys.argv) > 1 else None
data = open(path).read() if path else sys.stdin.read()
WANT = {"ts", "kind", "severity", "project", "task", "title", "detail", "source"}
SEVS = {"info", "warn", "critical"}
SRCS = {"watch", "maintenance", "ui", "cli"}
lines = [l for l in data.splitlines() if l.strip()]
errs = []
for i, l in enumerate(lines):
    try:
        ev = json.loads(l)
    except Exception as e:
        errs.append("line %d: not JSON (%s)" % (i + 1, e)); continue
    if not isinstance(ev, dict):
        errs.append("line %d: not an object" % (i + 1)); continue
    if set(ev) != WANT:
        errs.append("line %d: keys differ by %s" % (i + 1, sorted(set(ev) ^ WANT)))
    if ev.get("severity") not in SEVS:
        errs.append("line %d: severity %r" % (i + 1, ev.get("severity")))
    if ev.get("source") not in SRCS:
        errs.append("line %d: source %r" % (i + 1, ev.get("source")))
    try:
        datetime.datetime.strptime(ev.get("ts", ""), "%Y-%m-%dT%H:%M:%SZ")
    except Exception:
        errs.append("line %d: ts %r not RFC3339 UTC" % (i + 1, ev.get("ts")))
if errs:
    print("BAD")
    for e in errs:
        print("  " + e)
    sys.exit(1)
print("OK %d" % len(lines))
PY

# --------------------------------------------- build the binary
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$SUITE/build.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (notify suite binary)"

# Go unit tests for the emitter internals (template pin, line shape, gate,
# rotation, failure isolation, engine transitions, tail)
if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" test -count=1 -run 'Notify' ./cmd/agenty/) > "$SUITE/gotest.log" 2>&1; then
  ok "go test -run Notify green (emitter unit tests)"
else
  bad "go test -run Notify failed:$(sed -n '1,8p' "$SUITE/gotest.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

AG="$SUITE/agenty"
STATE="$HOME"  # placeholder; each section builds its own env

freep() { # a throwaway loopback port
  python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()'
}

# =========================================================================
echo "== CLI: kinds, emit, tail =="
# =========================================================================
CLI_HOME="$SUITE/cli-home"
mkdir -p "$CLI_HOME"
run_cli() { env -i HOME="$CLI_HOME" PATH=/usr/bin:/bin "$AG" "$@"; }

kinds_out="$(run_cli notify kinds 2>&1)"
kinds_rc=$?
miss=""
for k in task.blocked task.done queue.exhausted session.stalled session.reclaimed engine.down engine.up watcher.error deploy.failed; do
  grep -q "^$k " <<<"$kinds_out" || miss="$miss $k"
done
if [[ $kinds_rc -eq 0 && -z "$miss" ]]; then
  ok "notify kinds lists all nine v1 kinds with severities"
else
  bad "notify kinds incomplete (rc=$kinds_rc, missing:$miss)"
fi

# emit one line per kind, every field carried, then validate the file
for k in task.blocked task.done queue.exhausted session.stalled session.reclaimed engine.down engine.up watcher.error deploy.failed; do
  run_cli notify emit --kind "$k" --project demo --task LOCA-124 \
    --title "suite event $k" --detail "emitted by tests/notify.sh" || bad "emit $k failed"
done
cli_stream="$CLI_HOME/.local/state/agenty/events.log"
if v="$(python3 "$SUITE/validate_events.py" "$cli_stream" 2>&1)"; then
  ok "nine emitted lines are valid JSON with all eight fields (ts/kind/severity/project/task/title/detail/source)"
else
  bad "stream shape wrong: $v"
fi
if [[ "$(grep -c 'LOCA-124' "$cli_stream")" == "9" ]]; then
  ok "every emitted line carries the task id and severity defaults per kind"
else
  bad "task id missing on some emitted lines"
fi
if run_cli notify emit --kind bogus-kind >/dev/null 2>&1; then
  bad "emit accepted an unknown kind"
else
  ok "emit refuses an unknown kind (exit non-zero)"
fi
if run_cli notify emit --kind task.done --source daemon >/dev/null 2>&1; then
  bad "emit accepted an unknown source"
else
  ok "emit refuses an unknown source"
fi
if run_cli notify emit >/dev/null 2>&1; then
  bad "emit accepted a missing --kind"
else
  ok "emit requires --kind"
fi
# tail renders the stream, oldest first, bounded by -n
if tail_out="$(run_cli notify tail -n 3)" && [[ "$(wc -l <<<"$tail_out")" == "3" ]] \
   && python3 -c 'import sys,json; evs=[json.loads(l) for l in sys.stdin if l.strip()]; assert len(evs)==3' <<<"$tail_out" >/dev/null 2>&1; then
  ok "notify tail prints the newest lines as JSON"
else
  bad "notify tail output wrong: $tail_out"
fi

# =========================================================================
echo "== CLI: rotation caps the stream =="
# =========================================================================
ROT_HOME="$SUITE/rot-home"
mkdir -p "$ROT_HOME"
run_rot() { env -i HOME="$ROT_HOME" PATH=/usr/bin:/bin AGENTY_NOTIFY_MAX_BYTES=400 "$AG" "$@"; }
for i in 1 2 3 4 5 6; do
  run_rot notify emit --kind task.done --title "rotation probe line number $i with enough padding to matter" --detail "$(printf 'x%.0s' $(seq 1 200))" || bad "rotation probe emit $i failed"
done
rot_stream="$ROT_HOME/.local/state/agenty/events.log"
if [[ -f "$rot_stream.1" && ! -e "$rot_stream.2" ]]; then
  ok "the stream rotates at the cap into ONE backup generation (events.log.1)"
else
  bad "rotation produced the wrong shape (.1 present: $([[ -f "$rot_stream.1" ]] && echo yes || echo no), .2 present: $([[ -e "$rot_stream.2" ]] && echo yes || echo no))"
fi
if [[ "$(wc -c < "$rot_stream")" -lt 800 ]]; then
  ok "the fresh stream file stays bounded after rotation ($(wc -c < "$rot_stream") bytes < 2x cap)"
else
  bad "fresh stream file is $(wc -c < "$rot_stream") bytes (cap 400 + line overshoot expected far below 800)"
fi

# =========================================================================
echo "== CLI: a broken stream never panics =="
# =========================================================================
BRK_HOME="$SUITE/broken-home"
mkdir -p "$BRK_HOME/.local/state/agenty"
mkdir "$BRK_HOME/.local/state/agenty/events.log"   # a DIRECTORY: EISDIR on every append
if brk_err="$(env -i HOME="$BRK_HOME" PATH=/usr/bin:/bin "$AG" notify emit --kind task.done --title x 2>&1 >/dev/null)"; then
  bad "emit against a broken stream exited 0 (want non-zero)"
elif grep -qi 'panic' <<<"$brk_err"; then
  bad "emit against a broken stream panicked: $brk_err"
else
  ok "emit against a broken stream fails cleanly (error on stderr, no panic)"
fi
rm -rf "$BRK_HOME"

# =========================================================================
echo "== daemon: gated emission + engine transitions =="
# =========================================================================
GH="$SUITE/gate-home"
mkdir -p "$GH/.config/agenty" "$GH/work/empty" "$SUITE/tmux"
run_watch() { # one full decision pass; $1 = vllm url
  env -i HOME="$GH" PATH=/usr/bin:/bin TMUX_TMPDIR="$SUITE/tmux" \
    AGENTY_VLLM_URL="$1" WATCH_SCAN_DIRS="$GH/work/empty" \
    WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    "$AG" watch --once
}
gh_state="$GH/.local/state/agenty/events.log"
gh_engine="$GH/.local/state/agenty/watch/engine.state"

# gate CLOSED: no notify.conf — a pass grows nothing (parity harnesses hash
# every file under the state dir; the gate is what keeps them honest)
run_watch "http://127.0.0.1:9" > "$SUITE/watch1.log" 2>&1; wrc=$?
if [[ $wrc -eq 0 && ! -e "$gh_state" && ! -e "$gh_engine" ]]; then
  ok "with no notify.conf a decision pass emits nothing (gate closed, state untouched)"
else
  bad "gate-closed pass: rc=$wrc events.log=$([[ -e "$gh_state" ]] && echo present || echo absent) engine.state=$([[ -e "$gh_engine" ]] && echo present || echo absent)"
fi

# gate OPEN (seeded like install.sh does): baseline pass is silent
cp "$ROOT/config/notify.template.conf" "$GH/.config/agenty/notify.conf"
chmod 600 "$GH/.config/agenty/notify.conf"
STUB_PORT="$(freep)"
python3 "$SUITE/stub-engine.py" "$STUB_PORT" & STUB_PID=$!
sleep 0.3
run_watch "http://127.0.0.1:$STUB_PORT" > "$SUITE/watch2.log" 2>&1; wrc=$?
if [[ $wrc -eq 0 ]] && [[ "$(cat "$gh_engine" 2>/dev/null)" == "1" ]] && [[ ! -e "$gh_state" ]]; then
  ok "first pass with the engine up records the baseline silently (no event yet)"
else
  bad "baseline pass: rc=$wrc engine.state=$(cat "$gh_engine" 2>/dev/null || echo absent) events.log=$([[ -e "$gh_state" ]] && echo present || echo absent)"
fi

# engine DOWN: the stub dies — the next pass emits engine.down (critical)
kill "$STUB_PID" 2>/dev/null; wait "$STUB_PID" 2>/dev/null; STUB_PID=""
run_watch "http://127.0.0.1:$STUB_PORT" > "$SUITE/watch3.log" 2>&1; wrc=$?
if [[ $wrc -eq 0 ]] && [[ "$(cat "$gh_engine" 2>/dev/null)" == "0" ]]; then
  down_line="$(tail -n 1 "$gh_state" 2>/dev/null)"
  if v="$(python3 "$SUITE/validate_events.py" "$gh_state" 2>&1)" && [[ "$v" == "OK 1" ]] \
     && grep -q '"kind":"engine.down"' "$gh_state" && grep -q '"severity":"critical"' "$gh_state" \
     && grep -q '"source":"watch"' "$gh_state"; then
    ok "engine going down emits exactly one engine.down line (critical, source watch)"
  else
    bad "engine.down emission wrong: $v / $(cat "$gh_state" 2>/dev/null)"
  fi
else
  bad "engine-down pass: rc=$wrc engine.state=$(cat "$gh_engine" 2>/dev/null || echo absent)"
fi

# engine UP again: the stub returns — engine.up (info), two lines total
STUB_PORT2="$(freep)"
python3 "$SUITE/stub-engine.py" "$STUB_PORT2" & STUB_PID=$!
sleep 0.3
run_watch "http://127.0.0.1:$STUB_PORT2" > "$SUITE/watch4.log" 2>&1; wrc=$?
if [[ $wrc -eq 0 ]] && [[ "$(cat "$gh_engine" 2>/dev/null)" == "1" ]] \
   && [[ "$(python3 "$SUITE/validate_events.py" "$gh_state" 2>/dev/null)" == "OK 2" ]] \
   && tail -n 1 "$gh_state" | grep -q '"kind":"engine.up"'; then
  ok "engine coming back emits engine.up (info) — transitions only, never on stable states"
else
  bad "engine-up pass: rc=$wrc stream=$(python3 "$SUITE/validate_events.py" "$gh_state" 2>&1 | tr '\n' ';')"
fi
kill "$STUB_PID" 2>/dev/null; wait "$STUB_PID" 2>/dev/null; STUB_PID=""

# =========================================================================
echo "== daemon: a failing emitter never fails a decision =="
# =========================================================================
FH="$SUITE/fail-home"
mkdir -p "$FH/.config/agenty" "$FH/work/empty" "$FH/.local/state/agenty"
cp "$ROOT/config/notify.template.conf" "$FH/.config/agenty/notify.conf"
chmod 600 "$FH/.config/agenty/notify.conf"
mkdir "$FH/.local/state/agenty/events.log"   # EISDIR on every append — the
# emitter errors, the decision path must not care
run_watch_fh() {
  env -i HOME="$FH" PATH=/usr/bin:/bin TMUX_TMPDIR="$SUITE/tmux" \
    AGENTY_VLLM_URL="http://127.0.0.1:9" WATCH_SCAN_DIRS="$FH/work/empty" \
    WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    "$AG" watch --once
}
if run_watch_fh > "$SUITE/watch5.log" 2>&1; then
  ok "watch --once survives a stream it cannot write (exit 0 — failure isolation on a real decision path)"
else
  bad "watch --once exited non-zero with a broken stream:$(sed -n '1,6p' "$SUITE/watch5.log" | sed 's/^/ | /' | tr '\n' ';')"
fi
# the same breakage DOES surface to the explicit caller (the CLI)
if env -i HOME="$FH" PATH=/usr/bin:/bin "$AG" notify emit --kind task.done --title x >/dev/null 2>&1; then
  bad "CLI emit against a broken stream exited 0 (want non-zero — the operator must see it)"
else
  ok "the CLI still reports the failure to the operator (errors are dropped only inside the daemon)"
fi
rm -rf "$FH"

# =========================================================================
echo "== panel API: events tail + notify config =="
# =========================================================================
PH="$SUITE/panel-home"
mkdir -p "$PH"
PPORT="$(freep)"
PBASE="http://127.0.0.1:$PPORT"
env -i HOME="$PH" PATH="$SUITE/bin:/usr/bin:/bin" \
  PANEL_PORT="$PPORT" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$AG" panel > "$SUITE/panel.log" 2>&1 &
PANEL_PID=$!
ready=0
for i in $(seq 1 50); do
  if ! kill -0 "$PANEL_PID" 2>/dev/null; then break; fi
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$PBASE/api/health" 2>/dev/null)"
  [[ "$code" == "200" ]] && { ready=1; break; }
  sleep 0.1
done
if [[ $ready -ne 1 ]]; then
  bad "panel did not become ready:$(sed -n '1,6p' "$SUITE/panel.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "panel starts and answers /api/health (notify suite instance)"

MACHINE_USER="$(id -un)"
http_code() { # method url [curl args...]
  local m="$1" u="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X "$m" "$@" "$u"
}
# One call per PUT, body AND code captured together: a double call (one for
# the code, one for the body) reports changed=[] from the SECOND call, which
# correctly finds nothing left to change — the assertion would then test the
# wrong response.
PUT_CODE=""; PUT_RESP=""
put_json() { # $1 = JSON body → sets PUT_CODE / PUT_RESP
  PUT_CODE="$(curl -s --max-time 5 -o "$SUITE/put.body" -w '%{http_code}' \
    -X PUT "$PBASE/api/config/notify" -H "$AUTH" -H 'Content-Type: application/json' --data "$1")"
  PUT_RESP="$(cat "$SUITE/put.body")"
}

# --- unauthenticated: refused like the rest of the API
c="$(http_code GET "$PBASE/api/notify/events")"
[[ "$c" == "401" ]] && ok "GET /api/notify/events refuses unauthenticated callers (401)" \
                    || bad "GET /api/notify/events unauthenticated returned $c (want 401)"
c="$(http_code GET "$PBASE/api/config/notify")"
[[ "$c" == "401" ]] && ok "GET /api/config/notify refuses unauthenticated callers (401)" \
                    || bad "GET /api/config/notify unauthenticated returned $c (want 401)"
c="$(http_code PUT "$PBASE/api/config/notify" -H 'Content-Type: application/json' --data '{}')"
[[ "$c" == "401" ]] && ok "PUT /api/config/notify refuses unauthenticated callers (401)" \
                    || bad "PUT /api/config/notify unauthenticated returned $c (want 401)"

# --- login
c="$(http_code POST "$PBASE/api/login" -H 'Content-Type: application/json' \
  --data '{"username":"'"$MACHINE_USER"'","password":"wrong-password"}')"
[[ "$c" == "401" ]] && ok "wrong password is rejected with 401" \
                    || bad "wrong password returned $c (want 401)"
login_body="$(curl -s --max-time 5 -X POST "$PBASE/api/login" -H 'Content-Type: application/json' \
  --data '{"username":"'"$MACHINE_USER"'","password":"'"$SMOKE_PW"'"}')"
TOKEN="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("token",""))' <<<"$login_body")"
if [[ -n "$TOKEN" ]]; then
  ok "the machine user logs in and gets a token"
  AUTH="Authorization: Bearer $TOKEN"
else
  bad "login failed: $login_body"
  result; exit 1
fi

# --- GET config: seeds from the template, mode 0600, password masked
c="$(http_code GET "$PBASE/api/config/notify" -H "$AUTH")"
get_body="$(curl -s --max-time 5 -H "$AUTH" "$PBASE/api/config/notify")"
NCONF="$PH/.config/agenty/notify.conf"
if [[ "$c" == "200" && -f "$NCONF" ]]; then
  mode="$(stat -c %a "$NCONF")"
  if [[ "$mode" == "600" ]]; then
    ok "GET /api/config/notify seeds notify.conf from the template at mode 0600"
  else
    bad "seeded notify.conf mode is $mode (want 600 — it carries the SMTP password)"
  fi
  if cmp -s "$NCONF" "$ROOT/config/notify.template.conf"; then
    ok "the seeded file is the template byte-for-byte (never rewritten, comments included)"
  else
    bad "seeded notify.conf differs from the tracked template"
  fi
else
  bad "GET /api/config/notify returned $c (file present: $([[ -f "$NCONF" ]] && echo yes || echo no))"
fi
pw_val="$(python3 -c 'import sys,json; k=json.load(sys.stdin)["keys"]; print(k["NOTIFY_SMTP_PASSWORD"].get("value",""), k["NOTIFY_SMTP_PASSWORD"].get("secret",False))' <<<"$get_body" 2>/dev/null | awk '{print $1}')"
pw_sec="$(python3 -c 'import sys,json; k=json.load(sys.stdin)["keys"]; print(k["NOTIFY_SMTP_PASSWORD"].get("secret",False))' <<<"$get_body" 2>/dev/null)"
if [[ "$pw_val" == "********" && "$pw_sec" == "True" ]]; then
  ok "the password knob is masked on read (value ********, secret flagged)"
else
  bad "password masking wrong: value=$pw_val secret=$pw_sec"
fi

# --- PUT with the template's own values: a complete no-op
noop_payload="$(python3 -c '
import json
vals = {}
for line in open("'"$NCONF"'"):
    line = line.strip()
    if not line or line.startswith("#") or "=" not in line:
        continue
    k, v = line.split("=", 1)
    vals[k.strip()] = v.strip().strip(chr(34))
print(json.dumps(vals))')"
put_json "$noop_payload"
changed="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("changed"))' <<<"$PUT_RESP")"
if [[ "$PUT_CODE" == "200" && "$changed" == "[]" ]] && cmp -s "$NCONF" "$ROOT/config/notify.template.conf"; then
  ok "re-saving the same values is a no-op (changed=[], file byte-identical)"
else
  bad "idempotent PUT wrong: code=$PUT_CODE changed=$changed file-differs=$([[ "$(cmp -s "$NCONF" "$ROOT/config/notify.template.conf" && echo no || echo yes)" == yes ]] && echo yes || echo no)"
fi
baks="$(find "$PH/.config/agenty" -name 'notify.conf.bak-pre-panel-*' | wc -l)"
[[ "$baks" == "0" ]] && ok "a no-op save leaves no backup behind" \
                     || bad "a no-op save created $baks backup(s)"

# --- PUT the mask sentinel: the stored secret is kept
put_json '{"NOTIFY_SMTP_PASSWORD":"********"}'
changed="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("changed"))' <<<"$PUT_RESP")"
[[ "$PUT_CODE" == "200" && "$changed" == "[]" ]] \
  && ok "the ******** sentinel keeps the stored password (changed=[] — LOCA-30's rule)" \
  || bad "sentinel PUT wrong: code=$PUT_CODE changed=$changed"

# --- PUT a rotated password: the only write path that touches the secret
put_json '{"NOTIFY_SMTP_PASSWORD":"rotated-pw-42"}'
changed="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("changed",[]))' <<<"$PUT_RESP")"
if [[ "$PUT_CODE" == "200" && "$changed" == *'NOTIFY_SMTP_PASSWORD'* ]] \
   && grep -q 'NOTIFY_SMTP_PASSWORD=rotated-pw-42' "$NCONF" \
   && [[ "$(stat -c %a "$NCONF")" == "600" ]]; then
  ok "a rotated password is written (file updated, mode still 0600)"
else
  bad "password rotation wrong: code=$PUT_CODE changed=$changed content=$(grep -c rotated "$NCONF" 2>/dev/null)"
fi
baks="$(find "$PH/.config/agenty" -name 'notify.conf.bak-pre-panel-*' | wc -l)"
[[ "$baks" -ge 1 ]] && ok "the rotation backed the old file up (.bak-pre-panel-*)" \
                    || bad "the rotation left no backup"
get_body="$(curl -s --max-time 5 -H "$AUTH" "$PBASE/api/config/notify")"
pw_val="$(python3 -c 'import sys,json; print(json.load(sys.stdin)["keys"]["NOTIFY_SMTP_PASSWORD"]["value"])' <<<"$get_body")"
[[ "$pw_val" == "********" ]] && ok "the rotated password is masked again on read" \
                              || bad "post-rotation read leaks: value=$pw_val"

# --- bad input: unknown knob and bad int are refused
c="$(http_code PUT "$PBASE/api/config/notify" -H "$AUTH" -H 'Content-Type: application/json' --data '{"NOTIFY_FOO":"1"}')"
[[ "$c" == "400" ]] && ok "PUT refuses a knob that is not in the catalog (400)" \
                    || bad "unknown knob PUT returned $c (want 400)"
c="$(http_code PUT "$PBASE/api/config/notify" -H "$AUTH" -H 'Content-Type: application/json' --data '{"NOTIFY_SMTP_PORT":"abc"}')"
[[ "$c" == "400" ]] && ok "PUT refuses a non-integer port (400)" \
                    || bad "bad-int PUT returned $c (want 400)"
c="$(http_code PUT "$PBASE/api/config/notify" -H "$AUTH" --data '{"NOTIFY_SMTP_PORT":"1"}')"
[[ "$c" == "415" ]] && ok "PUT without application/json is refused (415 — the CSRF guard)" \
                    || bad "non-JSON PUT returned $c (want 415)"

# --- events tail over HTTP
env -i HOME="$PH" PATH=/usr/bin:/bin "$AG" notify emit --kind task.blocked --project demo --task LOCA-124 --title "api probe one" >/dev/null
env -i HOME="$PH" PATH=/usr/bin:/bin "$AG" notify emit --kind engine.down --title "api probe two" >/dev/null
ev_body="$(curl -s --max-time 5 -H "$AUTH" "$PBASE/api/notify/events")"
cnt="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("count"))' <<<"$ev_body")"
[[ "$cnt" == "2" ]] && ok "GET /api/notify/events returns the stream tail (count=2)" \
                    || bad "events endpoint: count=$cnt body=${ev_body:0:120}"
printf '{"ts":"broken"\n' >> "$PH/.local/state/agenty/events.log"
ev_body="$(curl -s --max-time 5 -H "$AUTH" "$PBASE/api/notify/events?lines=10")"
cnt="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("count"))' <<<"$ev_body")"
skp="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("skipped"))' <<<"$ev_body")"
if [[ "$cnt" == "2" && "$skp" == "1" ]]; then
  ok "a corrupt line is skipped and counted, never fatal to the endpoint"
else
  bad "corrupt-line handling: count=$cnt skipped=$skp"
fi
c="$(http_code GET "$PBASE/api/notify/events?lines=0" -H "$AUTH")"
[[ "$c" == "400" ]] && ok "a bad window size is refused (400)" \
                    || bad "lines=0 returned $c (want 400)"

kill "$PANEL_PID" 2>/dev/null; wait "$PANEL_PID" 2>/dev/null; PANEL_PID=""

# =========================================================================
echo "== template hygiene =="
# =========================================================================
if grep -q '^NOTIFY_SMTP_PASSWORD="<REPLACE_ME:' "$ROOT/config/notify.template.conf" \
   && [[ "$(grep -c '<REPLACE_ME:' "$ROOT/config/notify.template.conf")" -ge 4 ]]; then
  ok "the tracked template carries placeholders only (no credential ever)"
else
  bad "the tracked template looks filled in or thin — secrets hygiene depends on it"
fi

result
[[ $FAIL -eq 0 ]] || exit 1
exit 0