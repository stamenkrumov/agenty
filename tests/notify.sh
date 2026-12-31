#!/usr/bin/env bash
# tests/notify.sh — LOCA-124 hermetic behavior suite for the notification
# event stream (docs/PLAN-notifications.md §2.1) and the LOCA-127 email
# channel (§2.2): the CLI (`agenty notify emit|tail|kinds`), the gated
# daemon emission (config file present = the gate opens), the engine-
# transition tracker, emitter failure isolation on a real decision path,
# the panel/UI API faces (events tail + notify.conf config, secrets masked,
# sentinel-preserving writes), and the email channel end to end — the
# /api/notify/test endpoint and the automatic delivery path against three
# localhost SMTP sinks (plaintext, STARTTLS, implicit TLS) plus a dead port
# for the refused-connection case.
#
# Hermetic by construction: throwaway HOMEs, env -i for every run, a stub
# vLLM metrics server on a throwaway loopback port, a fake sudo for the
# panel's PAM oracle (the panel binary is byte-identical to production —
# only PATH differs), a sandbox-generated certificate the Go client trusts
# via SSL_CERT_FILE (the sinks), and a broken-stream fixture (events.log
# AS A DIRECTORY — EISDIR on append regardless of who runs the suite, so
# the root-isolation case needs no chmod trick). Nothing here touches the
# live install, the running watcher, real config or real credentials.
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
# openssl joins the list with LOCA-127: the email cases need a sandbox
# certificate for the STARTTLS / implicit-TLS sinks (tests/ui.sh's recipe).
for t in curl python3 sed awk grep date find stat bash id seq ls mktemp openssl; do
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
PANEL_PID=""; STUB_PID=""; SINK_PIDS=()
cleanup() {
  local sp
  for sp in "${SINK_PIDS[@]:-}"; do kill "$sp" 2>/dev/null; done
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
echo "== email channel (LOCA-127): SMTP sender, test endpoint, audit =="
# =========================================================================
# Three localhost sinks (plaintext / STARTTLS / implicit TLS) and one dead
# port, a throwaway HOME whose notify.conf is configured through the config
# API itself (the writer under test), and the panel running with the
# sandbox certificate on SSL_CERT_FILE — the Go client verifies the sinks
# through the system roots, exactly like production would.
EH="$SUITE/email-home"
mkdir -p "$EH/.config/agenty" "$EH/.local/state/agenty" "$SUITE/ecerts"
ECONF="$EH/.config/agenty/notify.conf"
ELOG="$EH/.local/state/agenty/watch.log"
EPORT="$(freep)"; EBASE="http://127.0.0.1:$EPORT"
PP="$(freep)"; PS="$(freep)"; PT="$(freep)"; PD="$(freep)"

if ! openssl req -x509 -newkey rsa:2048 \
     -keyout "$SUITE/ecerts/key.pem" -out "$SUITE/ecerts/cert.pem" \
     -days 1 -nodes -subj "/CN=agenty-smtp-test" \
     -addext "subjectAltName=IP:127.0.0.1" >/dev/null 2>&1; then
  bad "openssl could not generate the SMTP test certificate"
  result; exit 1
fi

# --------------------------------------------- the SMTP sink (python)
# Records protocol events to <record> and DATA bodies to <record>.data.
# AUTH is logged by MECHANISM NAME ONLY — a sink that echoed credentials
# would leak them into the very files the hygiene checks scan.
cat > "$SUITE/smtp-sink.py" <<'PY'
# usage: smtp-sink.py <port> <mode: plain|starttls|tls> <record> <ready> [cert key]
import base64, socket, ssl, sys, threading

port = int(sys.argv[1])
mode = sys.argv[2]
rec = sys.argv[3]
ready = sys.argv[4]
certfile = sys.argv[5] if len(sys.argv) > 5 else None
keyfile = sys.argv[6] if len(sys.argv) > 6 else None
datafile = rec + ".data"

def log(line):
    with open(rec, "a") as fh:
        fh.write(line + "\n")

def serve(conn, tls0):
    is_tls = tls0
    try:
        rf = conn.makefile("rb")
        def rd():
            # None on true EOF — an EMPTY LINE is a line (the blank line
            # between headers and body is one, and breaking on it killed
            # every DATA phase: readline() cannot tell the two apart).
            raw = rf.readline()
            if raw == b"":
                return None
            return raw.decode("utf-8", "replace").strip()
        def wr(s):
            conn.sendall((s + "\r\n").encode())
        log("CONN tls=%d" % (1 if is_tls else 0))
        # The greeting is spoken in every mode — including implicit TLS,
        # where the handshake already completed on accept.
        wr("220 agenty-test-sink ESMTP")
        ehlo = False
        rcpts = 0
        in_data = False
        buf = []
        while True:
            line = rd()
            if line is None:
                break
            up = line.upper()
            # The DATA content is read verbatim until the terminator line —
            # checked BEFORE the command keywords, or a body line that
            # happens to start with MAIL/RCPT/AUTH would be misread.
            if in_data:
                if line == ".":
                    in_data = False
                    with open(datafile, "a") as fh:
                        fh.write("\n".join(buf) + "\n--8<--\n")
                    log("DATA-END rcpts=%d" % rcpts)
                    wr("250 OK queued")
                else:
                    buf.append(line)
            elif up.startswith(("EHLO", "HELO")):
                dom = line.split(" ", 1)[1] if " " in line else ""
                log("EHLO %s tls=%d" % (dom, 1 if is_tls else 0))
                wr("250-agenty-test-sink")
                if mode == "starttls" and not is_tls and not ehlo:
                    wr("250-STARTTLS")
                wr("250-AUTH PLAIN LOGIN")
                wr("250 HELP")
                ehlo = True
            elif up.startswith("STARTTLS"):
                log("STARTTLS")
                wr("220 Ready to start TLS")
                ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                ctx.load_cert_chain(certfile, keyfile)
                conn = ctx.wrap_socket(conn, server_side=True)
                rf = conn.makefile("rb")
                is_tls = True
                ehlo = False
            elif up.startswith("AUTH"):
                parts = line.split()
                mech = parts[1].upper() if len(parts) > 1 else "?"
                log("AUTH %s" % mech)
                if len(parts) >= 3 and mech == "PLAIN":
                    wr("235 Authentication successful")
                else:
                    wr("334 " + base64.b64encode(b"Username:").decode())
                    rd()
                    wr("334 " + base64.b64encode(b"Password:").decode())
                    rd()
                    wr("235 Authentication successful")
            elif up.startswith("MAIL"):
                log("MAIL %s" % line)
                wr("250 OK")
            elif up.startswith("RCPT"):
                rcpts += 1
                log("RCPT %s" % line)
                wr("250 OK")
            elif up == "DATA":
                log("DATA")
                wr("354 End data with <CR><LF>.<CR><LF>")
                in_data = True
                buf = []
            elif up.startswith("QUIT"):
                log("QUIT")
                wr("221 Bye")
                break
            else:
                wr("250 OK")
    except Exception:
        pass
    finally:
        try:
            conn.close()
        except Exception:
            pass

srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.bind(("127.0.0.1", port))
srv.listen(8)
with open(ready, "w") as fh:
    fh.write("ready\n")
while True:
    try:
        conn, _ = srv.accept()
    except Exception:
        break
    tls0 = (mode == "tls")
    if tls0:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(certfile, keyfile)
        try:
            conn = ctx.wrap_socket(conn, server_side=True)
        except Exception:
            conn.close()
            continue
    threading.Thread(target=serve, args=(conn, tls0), daemon=True).start()
PY

# --------------------------------------------- the mail shape check (python)
# Proves ONE DATA record of a sink is the stylized multipart/alternative mail
# (LOCA-274 template; LOCA-275's sink-level assertion): the header block's
# Content-Type, both parts in order (text/plain before text/html) riding the
# ONE fixed boundary, the closing boundary, and every expectation the caller
# passes — plain:<regex> against the text/plain part, html:<substring> against
# the text/html part. The subject matches as a PREFIX: the record's lines are
# the sink's per-line-stripped copies of the wire bytes, and the mail's em
# dash stays out of the match. Exits 0 with "OK" when everything holds, 1
# with "FAIL <reason>" otherwise — so the bash checks below can tell "the
# mail is stylized" from "the checker would have passed anything".
cat > "$SUITE/mailshape.py" <<'PY'
import re, sys

datafile, subj = sys.argv[1], sys.argv[2]
# The boundary VALUE — the wire's delimiter lines are "--"+B (parts) and
# "--"+B+"--" (close), while the header quotes B bare.
B = "agenty-email-alternative"
try:
    text = open(datafile, encoding="utf-8", errors="replace").read()
except OSError as exc:
    print("FAIL cannot read %s: %s" % (datafile, exc))
    sys.exit(1)


def fail(msg):
    print("FAIL " + msg)
    sys.exit(1)


rec = next((r for r in text.split("\n--8<--\n") if ("Subject: " + subj) in r), None)
if rec is None:
    fail("no DATA record carries subject [%s]" % subj)
if ('Content-Type: multipart/alternative; boundary="%s"' % B) not in rec:
    fail("the record's Content-Type is not multipart/alternative with the fixed boundary")
if ("--" + B + "--") not in rec:
    fail("the record carries no closing boundary")
segs = rec.split("--" + B)
if len(segs) < 3:
    fail("the record holds fewer than two parts")
if "Content-Type: text/plain; charset=UTF-8" not in segs[1]:
    fail("the first part is not text/plain; charset=UTF-8")
if "Content-Type: text/html; charset=UTF-8" not in segs[2]:
    fail("the second part is not text/html; charset=UTF-8")
for exp in sys.argv[3:]:
    kind, _, val = exp.partition(":")
    if kind == "plain":
        if not re.search(val, segs[1]):
            fail("the text/plain part does not carry /%s/" % val)
    elif kind == "html":
        if val not in segs[2]:
            fail("the text/html part does not carry [%s]" % val)
    else:
        fail("unknown expectation [%s] (want plain:<regex> or html:<substring>)" % exp)
print("OK")
PY

# --- (control) the shape check is not vacuous: a pre-stylization
#     single-part record FAILS it, naming the missing multipart header.
cat > "$SUITE/fixture-plain.data" <<'FX'
From: agenty@test.local
Subject: [agenty] fixture — pre-stylization
Content-Type: text/plain; charset=UTF-8

just prose, no multipart
--8<--
FX
if out="$(python3 "$SUITE/mailshape.py" "$SUITE/fixture-plain.data" "[agenty] fixture" "html:width" 2>&1)"; then
  bad "the shape check passed a pre-stylization single-part record — it proves nothing"
else
  ok "(control) the shape check refuses a single-part record (not vacuous): $out"
fi

SINK_REC=""; SINK_OUT=""
start_sink() { # $1=port $2=mode → sets SINK_REC/SINK_OUT, waits for readiness
  SINK_REC="$SUITE/sink-$1-$2.log"; SINK_OUT="$SUITE/sink-$1-$2.out"
  local ready="$SUITE/sink-$1-$2.ready" i
  python3 "$SUITE/smtp-sink.py" "$1" "$2" "$SINK_REC" "$ready" \
    "$SUITE/ecerts/cert.pem" "$SUITE/ecerts/key.pem" >"$SINK_OUT" 2>&1 &
  SINK_PIDS+=($!)
  for i in $(seq 1 50); do [[ -f "$ready" ]] && break; sleep 0.1; done
  if [[ ! -f "$ready" ]]; then
    bad "smtp sink ($2) on port $1 never became ready: $(head -c 200 "$SINK_OUT" 2>/dev/null)"
  fi
}
start_sink "$PP" plain;   REC_PLAIN="$SINK_REC"
start_sink "$PS" starttls; REC_START="$SINK_REC"
start_sink "$PT" tls;      REC_TLS="$SINK_REC"

ecount() { # $1=literal substring, $2=file → count (0 when the file is absent)
  local n=0
  [[ -f "$2" ]] && n="$(grep -cF "$1" "$2" 2>/dev/null || true)"
  echo "${n:-0}"
}

# --- the panel face for this section
env -i HOME="$EH" PATH="$SUITE/bin:/usr/bin:/bin" \
  SSL_CERT_FILE="$SUITE/ecerts/cert.pem" \
  PANEL_PORT="$EPORT" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$AG" panel > "$SUITE/panel-email.log" 2>&1 &
PANEL_PID=$!
eready=0
for i in $(seq 1 50); do
  if ! kill -0 "$PANEL_PID" 2>/dev/null; then break; fi
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$EBASE/api/health" 2>/dev/null)"
  [[ "$code" == "200" ]] && { eready=1; break; }
  sleep 0.1
done
if [[ $eready -ne 1 ]]; then
  bad "email-section panel did not become ready:$(sed -n '1,6p' "$SUITE/panel-email.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi

ELOGIN="$(curl -s --max-time 5 -X POST "$EBASE/api/login" -H 'Content-Type: application/json' \
  --data '{"username":"'"$MACHINE_USER"'","password":"'"$SMOKE_PW"'"}')"
ETOKEN="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("token",""))' <<<"$ELOGIN")"
if [[ -n "$ETOKEN" ]]; then
  ok "the email section's panel starts and the machine user logs in"
  EAUTH="Authorization: Bearer $ETOKEN"
else
  bad "email-section login failed: $ELOGIN"
  result; exit 1
fi

EPUT_CODE=""; EPUT_RESP=""; ETEST_CODE=""; ETEST_RESP=""
ep_put() { # $1=JSON → EPUT_CODE/EPUT_RESP (PUT /api/config/notify)
  EPUT_CODE="$(curl -s --max-time 5 -o "$SUITE/eput.body" -w '%{http_code}' \
    -X PUT "$EBASE/api/config/notify" -H "$EAUTH" -H 'Content-Type: application/json' --data "$1")"
  EPUT_RESP="$(cat "$SUITE/eput.body")"
}
etest() { # POST /api/notify/test (empty JSON body — the endpoint reads config)
  ETEST_CODE="$(curl -s --max-time 10 -o "$SUITE/etest.body" -w '%{http_code}' \
    -X POST "$EBASE/api/notify/test" -H "$EAUTH" -H 'Content-Type: application/json' --data '{}')"
  ETEST_RESP="$(cat "$SUITE/etest.body")"
}

# --- the shape of the endpoint: auth first, then the CSRF guard
c="$(http_code POST "$EBASE/api/notify/test")"
[[ "$c" == "401" ]] && ok "POST /api/notify/test refuses unauthenticated callers (401)" \
                    || bad "POST /api/notify/test unauthenticated returned $c (want 401)"
c="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST "$EBASE/api/notify/test" \
  -H "$EAUTH" --data '{}')"
[[ "$c" == "415" ]] && ok "POST /api/notify/test without application/json is refused (415 — the CSRF guard)" \
                    || bad "non-JSON POST returned $c (want 415)"

# --- configure the channel through the config API itself
ep_put '{"NOTIFY_EMAIL_ENABLED":"1","NOTIFY_SMTP_HOST":"127.0.0.1","NOTIFY_SMTP_PORT":"'"$PP"'","NOTIFY_SMTP_SECURITY":"none","NOTIFY_SMTP_FROM":"agenty@test.local","NOTIFY_SMTP_TO":"a@test.local,b@test.local","NOTIFY_SMTP_PASSWORD":"sink-secret-pw-123","NOTIFY_FILTER_KINDS":"task.blocked"}'
if [[ "$EPUT_CODE" == "200" && "$(stat -c %a "$ECONF" 2>/dev/null)" == "600" ]]; then
  ok "the email knobs save through the config API (notify.conf stays mode 0600)"
else
  bad "email knobs PUT: code=$EPUT_CODE mode=$(stat -c %a "$ECONF" 2>/dev/null)"
fi
if grep -q 'sink-secret-pw-123' <<<"$EPUT_RESP"; then
  bad "the save response echoed the password"
else
  ok "the save response never echoes the password"
fi
# (control: the hygiene scans below are not vacuous — the password really is stored)
if grep -q 'NOTIFY_SMTP_PASSWORD=sink-secret-pw-123' "$ECONF"; then
  ok "(control) the sink's password is stored in notify.conf for the hygiene scans to catch"
else
  bad "control failed: the password never landed in notify.conf — the hygiene checks would prove nothing"
fi

# --- incomplete config: the placeholder is not an address (400, names the knob)
ep_put '{"NOTIFY_SMTP_HOST":"<REPLACE_ME:smtp host, e.g. smtp.example.com>"}'
etest
if [[ "$ETEST_CODE" == "400" ]] && grep -q 'NOTIFY_SMTP_HOST' <<<"$ETEST_RESP"; then
  ok "an unconfigured host is refused with 400 naming the knob (never a send attempt)"
else
  bad "placeholder-host test: code=$ETEST_CODE body=${ETEST_RESP:0:160}"
fi

# --- TLS required unless explicitly allowed: STARTTLS config vs a
#     plaintext-only sink → visible failure, and NO cleartext delivery.
ep_put '{"NOTIFY_SMTP_HOST":"127.0.0.1","NOTIFY_SMTP_PORT":"'"$PP"'","NOTIFY_SMTP_SECURITY":"starttls"}'
etest
if [[ "$ETEST_CODE" != "200" ]] && grep -qi 'starttls' <<<"$ETEST_RESP"; then
  ok "STARTTLS is required: a server that does not offer it fails the send (no silent downgrade)"
else
  bad "downgrade case: code=$ETEST_CODE body=${ETEST_RESP:0:160}"
fi
if [[ "$(ecount 'MAIL FROM:' "$REC_PLAIN")" == "0" ]]; then
  ok "nothing reached the plaintext sink in the cleartext"
else
  bad "the plaintext sink received mail despite STARTTLS being required"
fi

# --- explicit cleartext allowance (security=none): the send works, the
#     recipient list is honoured, and the audit line lands in watch.log.
ep_put '{"NOTIFY_SMTP_SECURITY":"none"}'
etest
sent="$(python3 -c 'import sys,json; print(json.load(sys.stdin).get("sent"))' <<<"$ETEST_RESP" 2>/dev/null)"
if [[ "$ETEST_CODE" == "200" && "$sent" == "2" ]]; then
  ok "explicit security=none delivers the test mail to both recipients (200, sent=2)"
else
  bad "plaintext-allowed test: code=$ETEST_CODE sent=$sent body=${ETEST_RESP:0:160}"
fi
if [[ "$(ecount 'MAIL FROM:<agenty@test.local>' "$REC_PLAIN")" == "1" ]] \
   && [[ "$(ecount 'RCPT TO:<a@test.local>' "$REC_PLAIN")" == "1" ]] \
   && [[ "$(ecount 'RCPT TO:<b@test.local>' "$REC_PLAIN")" == "1" ]]; then
  ok "the recipient list is honoured (MAIL FROM + one RCPT per named address)"
else
  bad "recipient handling: $(cat "$REC_PLAIN" 2>/dev/null | tr '\n' ';')"
fi
if grep -q 'Subject: \[agenty\] test mail' "$REC_PLAIN.data" 2>/dev/null; then
  ok "the test mail carries its subject (the DATA body reached the sink)"
else
  bad "test mail body missing from the sink record"
fi
# --- the stylized shape of the test mail (LOCA-275): both MIME parts on the
#     fixed boundary. The plain part carries the pre-stylization test body's
#     content (the sink strips each line, so the content is asserted here —
#     byte identity with notifyEmailTestBody is pinned by the Go unit tests);
#     the HTML part is the template render with the info severity colour —
#     the button exists to verify exactly this path.
if out="$(python3 "$SUITE/mailshape.py" "$REC_PLAIN.data" "[agenty] test mail" \
    "plain:This is a test mail from the agenty email notification channel." \
    'plain:host:\s+127\.0\.0\.1:\d+ \(none\)' \
    'plain:to:\s+a@test\.local, b@test\.local' \
    "html:background:#a09a8b" "html:>INFO<" "html:>test<" 2>&1)"; then
  ok "the test mail is the stylized multipart/alternative — plain fallback + info-coloured HTML"
else
  bad "test mail shape: $out"
fi
if grep -q 'notify: email test → 2 recipients' "$ELOG" 2>/dev/null; then
  ok "every send appends the audit line to watch.log (the steering convention)"
else
  bad "no audit line in watch.log: $(tail -n 3 "$ELOG" 2>/dev/null | tr '\n' ';')"
fi

# --- STARTTLS success (the sandbox cert is trusted via SSL_CERT_FILE)
ep_put '{"NOTIFY_SMTP_PORT":"'"$PS"'","NOTIFY_SMTP_SECURITY":"starttls"}'
etest
[[ "$ETEST_CODE" == "200" ]] && ok "STARTTLS delivery works (certificate verified through the system roots)" \
                              || bad "starttls test: code=$ETEST_CODE body=${ETEST_RESP:0:160}"
if grep -q '^STARTTLS' "$REC_START" 2>/dev/null && grep -q '^EHLO .* tls=1' "$REC_START" 2>/dev/null \
   && grep -q 'MAIL FROM:<agenty@test.local>' "$REC_START" 2>/dev/null; then
  ok "the starttls sink saw the upgrade, the re-EHLO and then the mail"
else
  bad "starttls sink record wrong: $(cat "$REC_START" 2>/dev/null | tr '\n' ';')"
fi

# --- implicit TLS (port-465 style)
ep_put '{"NOTIFY_SMTP_PORT":"'"$PT"'","NOTIFY_SMTP_SECURITY":"tls"}'
etest
[[ "$ETEST_CODE" == "200" ]] && ok "implicit TLS delivery works" \
                              || bad "implicit-tls test: code=$ETEST_CODE body=${ETEST_RESP:0:160}"
if grep -q '^CONN tls=1' "$REC_TLS" 2>/dev/null && grep -q 'MAIL FROM:<agenty@test.local>' "$REC_TLS" 2>/dev/null; then
  ok "the tls sink saw a TLS connection from the first byte"
else
  bad "tls sink record wrong: $(cat "$REC_TLS" 2>/dev/null | tr '\n' ';')"
fi

# --- refused connection: a visible failure, never a silent drop
ep_put '{"NOTIFY_SMTP_PORT":"'"$PD"'","NOTIFY_SMTP_SECURITY":"none"}'
etest
if [[ "$ETEST_CODE" == "502" ]] && grep -qi 'connect' <<<"$ETEST_RESP"; then
  ok "a refused connection surfaces as a visible failure (502 + reason) — never a silent drop"
else
  bad "refused-connection case: code=$ETEST_CODE body=${ETEST_RESP:0:200}"
fi
if grep -q 'notify: email test FAILED' "$ELOG" 2>/dev/null; then
  ok "the failed send is audited too (watch.log shows the failure)"
else
  bad "no FAILED audit line for the refused connection"
fi

# --- automatic delivery: the emit path feeds the channel, the filter
#     governs it, and the enabled knob gates it (the test endpoint does not).
ep_put '{"NOTIFY_SMTP_HOST":"127.0.0.1","NOTIFY_SMTP_PORT":"'"$PP"'","NOTIFY_SMTP_SECURITY":"none","NOTIFY_EMAIL_ENABLED":"1"}'
m0="$(ecount 'MAIL FROM:' "$REC_PLAIN")"
a0="$(ecount 'notify: email' "$ELOG")"
env -i HOME="$EH" PATH=/usr/bin:/bin "$AG" notify emit \
  --kind task.blocked --project demo --task LOCA-127 \
  --title "suite probe" --detail "emitted by tests/notify.sh" >/dev/null
m1="$(ecount 'MAIL FROM:' "$REC_PLAIN")"
if [[ "$m1" == "$((m0 + 1))" ]] && grep -q '\[demo\] notify: email task.blocked → 2 recipients' "$ELOG" 2>/dev/null; then
  ok "a filtered event auto-delivers by mail and audits with the event's project"
else
  bad "auto-delivery: m0=$m0 m1=$m1 log=$(grep 'notify: email' "$ELOG" 2>/dev/null | tail -n 1)"
fi
if grep -Eq '^\[[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\] \[demo\] notify: email task\.blocked → 2 recipients$' "$ELOG" 2>/dev/null; then
  ok "the audit line follows the watch.log convention ([ts] [proj] msg)"
else
  bad "audit line shape wrong: $(grep 'task.blocked' "$ELOG" 2>/dev/null | tail -n 1)"
fi
# --- the stylized shape of the EVENT mail (LOCA-275): the auto-delivered
#     event rides the same multipart/alternative — the plain part carries the
#     event body's content (the fallback old clients get), the HTML part the
#     template render with the kind's fixed severity colour (task.blocked is
#     critical → the oxide-red pill and rule).
if out="$(python3 "$SUITE/mailshape.py" "$REC_PLAIN.data" "[agenty] task.blocked" \
    "plain:suite probe" \
    "plain:emitted by tests/notify.sh" \
    'plain:kind:\s+task\.blocked' \
    'plain:severity:\s+critical' \
    'plain:project:\s+demo' \
    'plain:task:\s+LOCA-127' \
    'plain:source:\s+cli' \
    'html:width="600"' \
    "html:background:#e0705f" \
    "html:>CRITICAL<" \
    "html:task.blocked" \
    "html:suite probe" 2>&1)"; then
  ok "the event mail is the stylized multipart/alternative — plain body content intact + critical-coloured HTML"
else
  bad "event mail shape: $out"
fi
# a filtered-out kind: no mail, no audit line
a1="$(ecount 'notify: email' "$ELOG")"
env -i HOME="$EH" PATH=/usr/bin:/bin "$AG" notify emit \
  --kind task.done --project demo --title "filtered out" >/dev/null
m2="$(ecount 'MAIL FROM:' "$REC_PLAIN")"
a2="$(ecount 'notify: email' "$ELOG")"
if [[ "$m2" == "$m1" && "$a2" == "$a1" ]]; then
  ok "a filtered-out kind produces no mail and no audit line"
else
  bad "filter leak: m1=$m1 m2=$m2 a1=$a1 a2=$a2"
fi
# the enabled knob gates the automatic path — but not the test endpoint
ep_put '{"NOTIFY_EMAIL_ENABLED":"0"}'
env -i HOME="$EH" PATH=/usr/bin:/bin "$AG" notify emit \
  --kind task.blocked --project demo --title "channel off" >/dev/null
m3="$(ecount 'MAIL FROM:' "$REC_PLAIN")"
if [[ "$m3" == "$m2" ]]; then
  ok "the enabled knob gates automatic delivery (off → no mail)"
else
  bad "channel-off emit still mailed: m2=$m2 m3=$m3"
fi
etest
[[ "$ETEST_CODE" == "200" ]] && ok "the test endpoint is not gated by the enabled knob (verify before switching on)" \
                              || bad "gated test endpoint: code=$ETEST_CODE body=${ETEST_RESP:0:160}"
ep_put '{"NOTIFY_EMAIL_ENABLED":"1"}'

# --- credential hygiene: the password never leaves notify.conf — not in an
#     API response, not in a sink record, not in watch.log, not in a panel log.
leak_scan="$SUITE/etest.body $SUITE/eput.body $SUITE/panel-email.log $ELOG \
$REC_PLAIN $REC_START $REC_TLS $REC_PLAIN.data $REC_START.data $REC_TLS.data \
$SUITE/sink-$PP-plain.out $SUITE/sink-$PS-starttls.out $SUITE/sink-$PT-tls.out"
if grep -q 'sink-secret-pw-123' $leak_scan 2>/dev/null; then
  bad "the SMTP password leaked outside notify.conf: $(grep -l 'sink-secret-pw-123' $leak_scan 2>/dev/null | tr '\n' ' ')"
else
  ok "the password never leaves notify.conf (API bodies, sink records, watch.log, panel logs)"
fi

kill "$PANEL_PID" 2>/dev/null; wait "$PANEL_PID" 2>/dev/null; PANEL_PID=""
for sp in "${SINK_PIDS[@]:-}"; do kill "$sp" 2>/dev/null; done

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