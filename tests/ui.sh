#!/usr/bin/env bash
# tests/ui.sh — LOCA-87 hermetic behavior suite for `agenty ui`
# (the web-UI server: bind guard, TLS posture, PAM login, health).
#
# Hermetic by construction: throwaway HOME, a fake `sudo` first on PATH that
# verifies against $SMOKE_SUDO_PW (the binary is byte-identical between test
# and production — only PATH differs, so there is no test backdoor), env -i
# for every launch, throwaway ports, and a self-signed certificate generated
# inside the sandbox for the TLS cases. Nothing here touches the live
# install, the running watcher, real config or real credentials; real PAM is
# never exercised (the fake sudo stands in for the setuid sudo -S oracle).
#
# SKIPs cleanly (exit 0) when the Go toolchain or the required tools are
# missing. Wired into tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE — the
# same flag the pre-commit hook uses (a behavior check with a toolchain build
# step, not a fast syntax check).
set -u

# Same tmux-scrub incident note as tests/panel.sh: $TMUX inherited from a
# worker pane would point tmux at the REAL server.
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
for t in curl python3 sed awk grep date find stat bash id seq ls sha256sum mktemp hostname openssl timeout; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — ui suite not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — ui suite not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-ui.XXXXXX")"
UI_PIDS=()
cleanup() {
  local pid
  for pid in "${UI_PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null
  done
  for pid in "${UI_PIDS[@]:-}"; do
    wait "$pid" 2>/dev/null
  done
  # LOCA-139: a background session left running by a failed run dies here
  # too — the record's pid is killed only when the file is ours (the suite's
  # own sandbox HOME), so no orphan server outlives the suite.
  if [[ -n "${BG_IN:-}" && -f "$BG_IN/ui.pid" ]]; then
    kill "$(cat "$BG_IN/ui.pid" 2>/dev/null)" 2>/dev/null
  fi
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------- fake sudo (PATH shim)
# Stands in for the real `sudo -S -k true` PAM oracle: reads one password
# line from stdin, compares to $SMOKE_SUDO_PW (inherited through the server
# process), exits 0/1 like sudo does.
mkdir -p "$SUITE/bin"
cat > "$SUITE/bin/sudo" <<'SHIM'
#!/usr/bin/env bash
# hermetic sudo stand-in — tests/ui.sh only (see the suite header)
read -r pw
if [[ -n "${SMOKE_SUDO_PW:-}" && "$pw" == "$SMOKE_SUDO_PW" ]]; then
  exit 0
fi
echo "sudo: 1 incorrect password attempt" >&2
exit 1
SHIM
chmod +x "$SUITE/bin/sudo"

SMOKE_PW='smoke-ui-pw-123'
WRONG_PW='definitely-not-the-ui-password'

# ------------------------------------------------------- sandboxed HOME
HOME_DIR="$SUITE/home"
CONF_DIR="$HOME_DIR/.config/agenty"
mkdir -p "$CONF_DIR" "$SUITE/certs"

# self-signed cert for the TLS cases (sandbox-only; curl -k trusts nothing)
if ! openssl req -x509 -newkey rsa:2048 \
     -keyout "$SUITE/certs/key.pem" -out "$SUITE/certs/cert.pem" \
     -days 1 -nodes -subj "/CN=agenty-ui-test" \
     -addext "subjectAltName=IP:127.0.0.1" >/dev/null 2>&1; then
  bad "openssl could not generate the test certificate"
  result; exit 1
fi

# --------------------------------------------------------- build the binary
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$SUITE/build.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (ui suite binary)"

# Go unit tests for the ui internals (settings precedence, TLS pair, guard)
if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" test -run 'Ui' ./cmd/agenty/) > "$SUITE/gotest.log" 2>&1; then
  ok "go test -run Ui green (ui unit tests)"
else
  bad "go test -run Ui failed:$(sed -n '1,8p' "$SUITE/gotest.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ------------------------------------------------------------- helpers
free_port() {
  python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()'
}

MACHINE_USER="$(id -un)"

launch_ui() { # $1 = log file; then KEY=VALUE env pairs for the launch
  local logf="$1"; shift
  env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" "$@" \
    "$SUITE/agenty" ui > "$logf" 2>&1 &
  UI_PIDS+=($!)
}

last_pid() { printf '%s' "${UI_PIDS[$((${#UI_PIDS[@]}-1))]}"; }

wait_ready() { # $1 = pid, $2 = base url, rest = extra curl args
  local pid="$1" base="$2"; shift 2
  local i code
  for i in $(seq 1 50); do
    if ! kill -0 "$pid" 2>/dev/null; then return 1; fi
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$@" "$base/api/health" 2>/dev/null)"
    [[ "$code" == "200" ]] && return 0
    sleep 0.1
  done
  return 1
}

http_code() { # method url [curl args...]
  local m="$1" u="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X "$m" "$@" "$u"
}

# ------------------------------------------------------------ --help text
help_out="$("$SUITE/agenty" ui --help 2>&1)"
help_rc=$?
# LOCA-99 (frame 31): the help leads with what the command does and how to
# open it, then the flags, then the knobs. The legacy UI_ALLOW_INSECURE knob
# is no longer advertised (the design's knob table drops it; the knob itself
# still parses — pinned below). The banner marks the help as the framework's.
if [[ $help_rc -eq 0 ]] \
   && grep -q "UI_BIND" <<<"$help_out" && grep -q "UI_PORT" <<<"$help_out" \
   && grep -q "UI_SESSION_MINUTES" <<<"$help_out" \
   && grep -q "UI_TLS_CERT" <<<"$help_out" && grep -q "UI_TLS_KEY" <<<"$help_out" \
   && grep -q "0.0.0.0" <<<"$help_out" && grep -q "8421" <<<"$help_out" \
   && grep -q -e "--local" <<<"$help_out" && grep -q -e "--network" <<<"$help_out" \
   && grep -q "http://localhost:8421" <<<"$help_out" \
   && grep -q "local agent framework" <<<"$help_out"; then
  ok "agenty ui --help leads with the URL and documents the knobs and flags"
else
  bad "agenty ui --help does not document every knob and flag (rc=$help_rc)"
fi
# LOCA-99 (R1): the help a person reads first carries no internal register.
if grep -q "LOCA" <<<"$help_out"; then
  bad "agenty ui --help carries a LOCA reference"
else
  ok "agenty ui --help is free of LOCA references"
fi

err_out="$("$SUITE/agenty" ui --bogus 2>&1)"
err_rc=$?
if [[ $err_rc -ne 0 && "$err_out" == *"agenty ui"* ]]; then
  ok "unknown option refused by the ui subcommand (no wrapper fall-through)"
else
  bad "unknown option not refused cleanly (rc=$err_rc): $(head -c 160 <<<"$err_out")"
fi

# ------------------------------------- bind policy: warn and allow (LOCA-96)
# The default bind is 0.0.0.0 — non-loopback. The old fail-closed refusal
# (LOCA-87) is gone by operator ask: the server must START on the default and
# log the loud warning — exposure, the cleartext case, and the ways to narrow
# the scope. Before LOCA-96 the same launch refused with rc=1.
GPORT="$(free_port)"
glog="$SUITE/guard-default.log"
launch_ui "$glog" UI_BIND=0.0.0.0 UI_PORT="$GPORT"
gpid="$(last_pid)"
if wait_ready "$gpid" "http://127.0.0.1:$GPORT"; then
  ok "default 0.0.0.0 bind starts (warn and allow — no refusal)"
else
  bad "default-bind launch did not start: $(sed -n '1,4p' "$glog" | tr '\n' ';')"
fi
# The warning names the CONFIGURED bind, the cleartext case (no TLS pair) and
# the scope-narrowing flags; the startup line reports the actual listener
# address, which on a dual-stack kernel is [::] for a 0.0.0.0 ask (Go's
# net.Listen maps the IPv4 wildcard onto the IPv6 any-address — IPv4 clients
# still connect, which the health probe above proves).
if grep -q "WARNING: binding 0.0.0.0" "$glog" && grep -q "CLEARTXT" "$glog" \
   && grep -q -e "--local" "$glog" && grep -q "firewall" "$glog" \
   && grep -q ":$GPORT" "$glog"; then
  ok "non-loopback start warns loudly: exposure, cleartext, scope flags"
else
  bad "no loud warning in default-bind log: $(sed -n '1,4p' "$glog" | tr '\n' ';')"
fi

# TLS pair named but a file is missing → refuse, naming the path (fail closed
# even on a loopback bind: the operator asked for TLS, so a broken pair is a
# refusal, not a silent downgrade to cleartext).
TLOG="$SUITE/guard-tls-broken.log"
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_BIND=127.0.0.1 UI_PORT="$(free_port)" \
  UI_TLS_CERT="$SUITE/certs/no-such-cert.pem" UI_TLS_KEY="$SUITE/certs/key.pem" \
  "$SUITE/agenty" ui > "$TLOG" 2>&1
trc=$?
if [[ $trc -eq 1 ]] && grep -q "no-such-cert.pem" "$TLOG"; then
  ok "a TLS pair with a missing file refuses, naming the path"
else
  bad "missing TLS file not refused cleanly (rc=$trc): $(sed -n '1,3p' "$TLOG" | tr '\n' ';')"
fi

# Only one of the two TLS knobs set → refuse, naming the missing knob.
TLOG2="$SUITE/guard-tls-half.log"
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_BIND=127.0.0.1 UI_PORT="$(free_port)" \
  UI_TLS_CERT="$SUITE/certs/cert.pem" \
  "$SUITE/agenty" ui > "$TLOG2" 2>&1
trc2=$?
if [[ $trc2 -eq 1 ]] && grep -q "UI_TLS_KEY" "$TLOG2"; then
  ok "a half-configured TLS pair refuses, naming the missing knob"
else
  bad "half-configured TLS pair not refused cleanly (rc=$trc2): $(sed -n '1,3p' "$TLOG2" | tr '\n' ';')"
fi

# --------------------------------------- bind-scope flags (LOCA-96): --local
# The flag overrides a non-loopback UI_BIND for this run (the CLI is the most
# explicit input — it beats ui.conf and the environment): the server listens
# on loopback only and logs NO network warning.
F1PORT="$(free_port)"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_PORT="$F1PORT" UI_BIND=0.0.0.0 \
  "$SUITE/agenty" ui --local > "$SUITE/flag-local.log" 2>&1 &
f1pid="$!"; UI_PIDS+=("$f1pid")
if wait_ready "$f1pid" "http://127.0.0.1:$F1PORT"; then
  ok "--local overrides UI_BIND=0.0.0.0 and listens on loopback"
else
  bad "--local launch did not become ready: $(sed -n '1,4p' "$SUITE/flag-local.log" | tr '\n' ';')"
fi
if grep -q "listening on 127.0.0.1:$F1PORT" "$SUITE/flag-local.log" \
   && ! grep -q "WARNING: binding" "$SUITE/flag-local.log"; then
  ok "--local logs the loopback listen address and no network warning"
else
  bad "--local startup line or warning wrong: $(sed -n '1,4p' "$SUITE/flag-local.log" | tr '\n' ';')"
fi

# -------------------------------------- bind-scope flags (LOCA-96): --network
# --network <addr> binds the given address for this run, beating the default
# too (no UI_BIND anywhere in this launch).
F2PORT="$(free_port)"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_PORT="$F2PORT" \
  "$SUITE/agenty" ui --network 127.0.0.1 > "$SUITE/flag-network.log" 2>&1 &
f2pid="$!"; UI_PIDS+=("$f2pid")
if wait_ready "$f2pid" "http://127.0.0.1:$F2PORT" \
   && grep -q "listening on 127.0.0.1:$F2PORT" "$SUITE/flag-network.log"; then
  ok "--network <addr> binds that address (beats the 0.0.0.0 default)"
else
  bad "--network launch failed: $(sed -n '1,4p' "$SUITE/flag-network.log" | tr '\n' ';')"
fi

# The flags' error paths refuse cleanly, naming the flag: no address, a
# non-address, and the two flags together (mutually exclusive).
flog="$SUITE/flag-err.log"
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/agenty" ui --network > "$flog" 2>&1
frc=$?
if [[ $frc -ne 0 ]] && grep -q -e "--network" "$flog"; then
  ok "--network without an address refuses, naming the flag"
else
  bad "--network without an address not refused cleanly (rc=$frc): $(sed -n '1,2p' "$flog" | tr '\n' ';')"
fi
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/agenty" ui --network not-an-ip > "$flog" 2>&1
frc=$?
if [[ $frc -ne 0 ]] && grep -q -e "--network" "$flog"; then
  ok "--network with a non-address refuses, naming the flag"
else
  bad "--network with a non-address not refused cleanly (rc=$frc): $(sed -n '1,2p' "$flog" | tr '\n' ';')"
fi
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/agenty" ui --local --network 127.0.0.1 > "$flog" 2>&1
frc=$?
if [[ $frc -ne 0 ]] && grep -q -e "--local" "$flog"; then
  ok "--local and --network together refuse (mutually exclusive)"
else
  bad "conflicting flags not refused cleanly (rc=$frc): $(sed -n '1,2p' "$flog" | tr '\n' ';')"
fi

# The legacy opt-in knob still parses and changes nothing: a non-loopback
# bind with UI_ALLOW_INSECURE=1 in the environment starts with the warning
# like any other (existing configs and environments keep working).
LOPORT="$(free_port)"
launch_ui "$SUITE/legacy.log" UI_BIND=0.0.0.0 UI_PORT="$LOPORT" UI_ALLOW_INSECURE=1
lupid="$(last_pid)"
if wait_ready "$lupid" "http://127.0.0.1:$LOPORT"; then
  ok "the legacy UI_ALLOW_INSECURE=1 still parses (existing configs keep working)"
else
  bad "legacy opt-in launch failed: $(sed -n '1,4p' "$SUITE/legacy.log" | tr '\n' ';')"
fi

# --------------------------------------------- TLS pair serves HTTPS
TPORT="$(free_port)"
launch_ui "$SUITE/tls.log" UI_BIND=127.0.0.1 UI_PORT="$TPORT" \
  UI_TLS_CERT="$SUITE/certs/cert.pem" UI_TLS_KEY="$SUITE/certs/key.pem"
tpid="$(last_pid)"
if wait_ready "$tpid" "https://127.0.0.1:$TPORT" -k; then
  ok "a configured TLS pair serves HTTPS (health answers over TLS)"
else
  bad "TLS launch did not become ready over HTTPS: $(sed -n '1,4p' "$SUITE/tls.log" | tr '\n' ';')"
fi
hcode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$TPORT/api/health" 2>/dev/null)"
if [[ "$hcode" != "200" ]]; then
  ok "the TLS port does not answer plain HTTP"
else
  bad "the TLS port answered plain HTTP (code=$hcode)"
fi

# ---------------------------------------------------- login flow (loopback)
LPORT="$(free_port)"
launch_ui "$SUITE/loop.log" UI_BIND=127.0.0.1 UI_PORT="$LPORT"
lpid="$(last_pid)"
if ! wait_ready "$lpid" "http://127.0.0.1:$LPORT"; then
  bad "loopback launch did not become ready: $(sed -n '1,4p' "$SUITE/loop.log" | tr '\n' ';')"
fi
BASE="http://127.0.0.1:$LPORT"

code="$(http_code GET "$BASE/api/health")"
body="$(curl -s --max-time 5 "$BASE/api/health")"
if [[ "$code" == "200" && "$body" == *'"ok":true'* ]]; then
  ok "GET /api/health answers 200 unauthenticated"
else
  bad "health check failed (code=$code body=$body)"
fi

code="$(http_code GET "$BASE/")"
body="$(curl -s --max-time 5 "$BASE/")"
if [[ "$code" == "200" && "$body" == *'type="password"'* ]]; then
  ok "unauthenticated GET / serves the login screen"
else
  bad "unauthenticated GET / did not serve a login screen (code=$code)"
fi

code="$(http_code GET "$BASE/api/session")"
[[ "$code" == "401" ]] && ok "unauthenticated API request gets 401" \
                      || bad "unauthenticated GET /api/session returned $code (want 401)"

code="$(http_code POST "$BASE/api/login" -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$WRONG_PW\"}")"
[[ "$code" == "401" ]] && ok "wrong password is rejected with 401" \
                      || bad "wrong password returned $code (want 401)"

code="$(http_code POST "$BASE/api/login" -H 'Content-Type: application/json' \
  --data '{"username":"somebody-else","password":"'"$SMOKE_PW"'"}')"
[[ "$code" == "401" ]] && ok "username that is not the machine user is rejected" \
                      || bad "foreign username returned $code (want 401)"

login_resp="$(curl -s --max-time 5 -X POST "$BASE/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
TOKEN="$(printf '%s' "$login_resp" | grep -o '"token":"[^"]*"' | head -1 | cut -d'"' -f4)"
if [[ -n "$TOKEN" ]]; then
  ok "correct password issues a session token"
else
  bad "login did not return a token: $(printf '%s' "$login_resp" | head -c 200)"
fi
AUTH="Authorization: Bearer $TOKEN"

code="$(http_code GET "$BASE/api/session" -H "$AUTH")"
[[ "$code" == "200" ]] && ok "authenticated GET /api/session reaches the API" \
                      || bad "authenticated /api/session returned $code (want 200)"

code="$(http_code POST "$BASE/api/logout" -H "$AUTH")"
[[ "$code" == "200" ]] || bad "logout returned $code (want 200)"
code="$(http_code GET "$BASE/api/session" -H "$AUTH")"
[[ "$code" == "401" ]] && ok "logout kills the session token" \
                      || bad "session still valid after logout (code=$code)"

# ============================ LOCA-88 monitoring API ============================
# The read routes the operational screens render from (docs/PLAN-web-ui.md
# §4): sessions, decision trace, board queue, log tail, pane tail. Every
# route is auth'd; the probe-carrying ones serialize under the status mutex
# like /api/status. Hermetic: a fake tmux (read-only commands answered from
# control files, EVERY invocation logged, write commands refused AND marked)
# stands in for the real server, a python stub serves the board REST shapes,
# and the watcher config is a sandbox watch.conf under the throwaway HOME.

# ---------------------------------------------------------- fake tmux shim
# Placed in $SUITE/bin — every launched server carries that dir on its PATH,
# so the monitoring server (launched below) picks the shim up per-exec.
mkdir -p "$SUITE/fake-tmux" "$SUITE/proj" "$SUITE/live"
cat > "$SUITE/bin/tmux" <<'SHIM'
#!/usr/bin/env bash
# fake tmux — tests/ui.sh only. Logs every invocation to calls.log; a
# write-shaped command is refused AND marked WRITE-ATTEMPT, which gives the
# pane route's "never writes to tmux" acceptance a hard assertion. The
# steering section (LOCA-89) creates $FAKE/allow-writes to let the grace
# chain's own writes through, with death simulation: kill-session removes
# the session's .alive file, and send-keys C-c removes it too when the
# session carries a .die-on-cc marker (the agent exited on the interrupt).
FAKE="$(cd "$(dirname "$0")/.." && pwd)/fake-tmux"
printf '%s\n' "$*" >> "$FAKE/calls.log"
cmd="${1:-}"
case "$cmd" in
  send-keys|kill-session|kill-server|rename-session|new-session|set-option|\
attach-session|respawn-pane|delete-session|switch-client|pipe-pane|save-buffer)
    if [[ ! -f "$FAKE/allow-writes" ]]; then
      printf 'WRITE-ATTEMPT %s\n' "$*" >> "$FAKE/calls.log"
      exit 1
    fi
    wargs=("$@")
    wsess=""
    for ((i = 1; i < ${#wargs[@]}; i++)); do
      if [[ "${wargs[$i]}" == "-t" ]]; then wsess="${wargs[$((i + 1))]:-}"; fi
    done
    case "$cmd" in
      kill-session)
        [[ -n "$wsess" ]] && rm -f "$FAKE/$wsess.alive" ;;
      send-keys)
        if [[ "${wargs[-1]:-}" == "C-c" && -n "$wsess" && -f "$FAKE/$wsess.die-on-cc" ]]; then
          rm -f "$FAKE/$wsess.alive"
        fi ;;
    esac
    exit 0 ;;
esac
args=("$@")
sess=""
for ((i = 1; i < ${#args[@]}; i++)); do
  if [[ "${args[$i]}" == "-t" ]]; then sess="${args[$((i + 1))]:-}"; fi
done
case "$cmd" in
  has-session)
    [[ -n "$sess" && -f "$FAKE/$sess.alive" ]] && exit 0
    exit 1 ;;
  list-sessions)
    [[ -f "$FAKE/sessions.tsv" ]] && cat "$FAKE/sessions.tsv"
    exit 0 ;;
  capture-pane)
    [[ -n "$sess" && -f "$FAKE/$sess.capture" ]] && { cat "$FAKE/$sess.capture"; exit 0; }
    exit 1 ;;
  *)
    exit 1 ;;
esac
SHIM
chmod +x "$SUITE/bin/tmux"

# ------------------------------------------------- sandbox watcher fixtures
# One registered project with a session marker, a HANDOFF.md and a state
# file carrying the counters; a watch.log with known tagged decision lines.
PROJ="$SUITE/proj/testproj"
mkdir -p "$PROJ" "$HOME_DIR/.local/state/agenty/watch"
cat > "$PROJ/.agenty-session" <<EOF
session=ag-testproj-dead0000
project=$PROJ
started=2020-01-01 00:00:00
EOF
printf '# HANDOFF — monitoring test\nline two\n' > "$PROJ/HANDOFF.md"
H_FULL="$(sha256sum "$PROJ/HANDOFF.md" | cut -d' ' -f1)"
H8="${H_FULL:0:8}"
SF="$HOME_DIR/.local/state/agenty/watch/$(printf '%s' "$PROJ" | sha256sum | cut -d' ' -f1 | cut -c1-8).json"
cat > "$SF" <<EOF
{
  "project": "$PROJ",
  "noop_streak": "7",
  "backoff_until": "1234567890",
  "last_spawn_at": "1111111111",
  "rotated_at": "2222222222",
  "prev_handoff_hash": "$H_FULL"
}
EOF
LOGF="$HOME_DIR/.local/state/agenty/watch.log"
cat > "$LOGF" <<EOF
[2026-12-15 11:39:00] [*] watcher started (poll=20s dry=0 mode=interactive concurrency cap=8)
[2026-12-15 11:40:00] [testproj] hold — no markers, engine busy 5/8
[2026-12-15 11:41:00] [testproj] spawned CONTINUE (handoff=$H8)
[2026-12-15 11:42:00] [otherproj] a line for another project
[2026-12-15 11:43:00] [testproj] gentle stop: C-c sent to ag-testproj-dead0000 (handoff=$H8)
EOF

# The board reader resolves its API key from mcp-keep.json — the sandbox HOME
# has none, and pacaAPI would then fail before the request ever goes out (the
# queue happy path would degrade for the wrong reason). Seed a placeholder:
# the stub ignores headers, and the value is not a secret (throwaway HOME).
mkdir -p "$HOME_DIR/.config/agenty"
cat > "$HOME_DIR/.config/agenty/mcp-keep.json" <<'EOF'
{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"smoke-placeholder"}}}}
EOF

# A DEDICATED server for the monitoring section, and the engine probe stays
# hermetic (the panel suite's precedent — AGENTY_VLLM_URL at a dead port):
# this machine may really have something listening on :8000, and the sessions
# payload asserts engine up=false. The fake tmux shim above is already on this
# server's PATH (launch_ui puts $SUITE/bin first), picked up per-exec.
MPORT="$(free_port)"
launch_ui "$SUITE/monitor.log" UI_BIND=127.0.0.1 UI_PORT="$MPORT" AGENTY_VLLM_URL="http://127.0.0.1:9"
mpid="$(last_pid)"
if ! wait_ready "$mpid" "http://127.0.0.1:$MPORT"; then
  bad "monitoring server did not become ready: $(sed -n '1,4p' "$SUITE/monitor.log" | tr '\n' ';')"
fi
MBASE="http://127.0.0.1:$MPORT"

# A fresh token for the monitoring calls (the login section logged its own out).
login2_resp="$(curl -s --max-time 5 -X POST "$MBASE/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
TOKEN2="$(printf '%s' "$login2_resp" | grep -o '"token":"[^"]*"' | head -1 | cut -d'"' -f4)"
AUTH2="Authorization: Bearer $TOKEN2"
if [[ -z "$TOKEN2" ]]; then
  bad "monitoring section could not log in: $(printf '%s' "$login2_resp" | head -c 160)"
fi

# (1) every route answers 401 unauthenticated (acceptance 1)
cat > "$CONF_DIR/watch.conf" <<EOF
# seeded by tests/ui.sh — do not edit
WATCH_SCAN_DIRS=$SUITE/proj
WATCH_HANDOFF_NAME=HANDOFF.md
WATCH_IDLE_SAMPLES=3
WATCH_BOARD_REST=0
EOF
unauth_fail=""
for u in "/api/ui/sessions" "/api/ui/trace/testproj" "/api/ui/queue" "/api/ui/log?lines=3" "/api/ui/pane/testproj" "/api/ui/transcript/testproj" "/api/ui/message/testproj"; do
  c="$(http_code GET "$MBASE$u")"
  [[ "$c" == "401" ]] || unauth_fail="$unauth_fail $u=$c"
done
if [[ -z "$unauth_fail" ]]; then
  ok "every monitoring route answers 401 unauthenticated"
else
  bad "unauthenticated monitoring route not 401:$unauth_fail"
fi
# LOCA-131: the message POST is a write route — it answers 401 like the
# steering POSTs do (auth sits outside the JSON guard).
c="$(http_code POST "$MBASE/api/ui/message/testproj")"
[[ "$c" == "401" ]] && ok "the message POST route answers 401 unauthenticated" \
                    || bad "unauthenticated message POST returned $c (want 401)"

# (2) the sessions payload carries every field the Sessions screen shows
# (acceptance 2): state, session name, handoff hash/age/stable/fresh, done
# and pause markers, state-file counters, attached/external flags, engine
# idle samples — plus the decision-table fields the Dashboard renders.
sess_body="$(curl -s --max-time 30 "$MBASE/api/ui/sessions" -H "$AUTH2")"
if printf '%s' "$sess_body" | H8="$H8" python3 -c '
import json, os, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
ps = [x for x in d.get("projects", []) if x.get("base") == "testproj"]
assert len(ps) == 1, ps
x = ps[0]
assert x.get("state") == "NONE", x.get("state")
assert x.get("session") == "ag-testproj-dead0000", x.get("session")
assert x.get("attached") is False and x.get("external") is False, x
assert x.get("paused") is False, x
h = x.get("handoff", {})
assert h.get("present") is True and h.get("hash") == os.environ["H8"], h
assert h.get("stable") is True and h.get("fresh") is True, h
assert h.get("age_min", -1) >= 0, h
assert x.get("done", {}).get("present") is False, x.get("done")
c = x.get("counters", {})
assert c.get("noop_streak") == 7, c
assert c.get("backoff_until") == 1234567890, c
assert c.get("last_spawn_at") == 1111111111, c
assert c.get("rotated_at") == 2222222222, c
assert x.get("started", {}).get("epoch", 0) > 0, x.get("started")
assert x.get("next"), "decision-table next action missing"
e = d.get("engine", {})
assert e.get("idle_samples") == 3, e
assert e.get("idle_run") == 0, e
assert e.get("up") is False, e
wt = d.get("watcher", {})
assert wt.get("mode") == "interactive", wt
# LOCA-94: the daemon facts the Watcher & daemon screen renders — live vs
# dry-run, the lock file the daemon holds, and the start of the current
# generation (the last "watcher started" line seeded in the fixture above).
assert wt.get("live") is True, wt
assert wt.get("lock") == "watch.lock.gen2", wt
assert str(wt.get("daemon_started_at", "")).startswith("2026-12-15T11:39"), wt
' 2>"$SUITE/sess-check.log"; then
  ok "GET /api/ui/sessions carries the Sessions-screen payload (markers, counters, engine idle)"
else
  bad "sessions payload wrong:$(sed -n '1,6p' "$SUITE/sess-check.log" | tr '\n' ';') body:$(printf '%s' "$sess_body" | head -c 200)"
fi

# (3) the trace returns newest-first decisions WITH their reasons (3)
trace_body="$(curl -s --max-time 10 "$MBASE/api/ui/trace/testproj" -H "$AUTH2")"
if printf '%s' "$trace_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
e = d.get("entries", [])
assert len(e) == 3, e
times = [x["time"] for x in e]
assert times == sorted(times, reverse=True), times
assert "gentle stop" in e[0]["msg"], e[0]
assert "handoff=" in e[1]["msg"], e[1]
' 2>"$SUITE/trace-check.log"; then
  ok "GET /api/ui/trace/<project> returns newest-first decisions with reasons"
else
  bad "trace wrong:$(sed -n '1,6p' "$SUITE/trace-check.log" | tr '\n' ';')"
fi

# (4) the queue route through the board reader — an unreachable board
# DEGRADES (200 + reason), never a 500 (acceptance 4).
cat > "$SUITE/boardmap.json" <<EOF
{"$PROJ": "pid-test"}
EOF
cat > "$CONF_DIR/watch.conf" <<EOF
WATCH_SCAN_DIRS=$SUITE/proj
WATCH_BOARD_REST=1
WATCH_BOARD_MAP=$SUITE/boardmap.json
WATCH_BOARD_API=http://127.0.0.1:9
EOF
q_code="$(http_code GET "$MBASE/api/ui/queue" -H "$AUTH2")"
q_body="$(curl -s --max-time 10 "$MBASE/api/ui/queue" -H "$AUTH2")"
if [[ "$q_code" == "200" ]] && printf '%s' "$q_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
assert d.get("degraded") is True, d
assert "sprints" in d.get("reason", ""), d
' 2>/dev/null; then
  ok "GET /api/ui/queue degrades (200 + reason) when the board is unreachable"
else
  bad "queue degradation wrong (code=$q_code):$(printf '%s' "$q_body" | head -c 200)"
fi

# (4b) and the happy path: the newest sprint with work, its workable lanes
# and its non-Epic tasks — the Blocked lane and Epics never render.
cat > "$SUITE/board_stub.py" <<'PY'
# Board REST stub for tests/ui.sh — serves the fixture shapes boardWork
# consumes from $LIVE, with server-side sprint_id/status_id filtering like
# the real API. Anything else → 404.
import http.server, json, os, sys, urllib.parse

LIVE = os.path.abspath(sys.argv[1])
PORTFILE = sys.argv[2]
FIXTURE = {"sprints": "sprints.json", "task-statuses": "statuses.json",
           "task-types": "types.json", "tasks": "tasks.json"}

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        u = urllib.parse.urlparse(self.path)
        q = urllib.parse.parse_qs(u.query)
        parts = [p for p in u.path.split("/") if p]
        if len(parts) >= 5 and parts[:3] == ["api", "v1", "projects"] \
                and parts[4] in FIXTURE:
            p = os.path.join(LIVE, FIXTURE[parts[4]])
            if os.path.exists(p):
                body = open(p).read()
                if parts[4] == "tasks":
                    items = json.loads(body)["data"]["items"]
                    sid = (q.get("sprint_id") or [None])[0]
                    stid = (q.get("status_id") or [None])[0]
                    items = [t for t in items
                             if (sid is None or t.get("sprint_id") == sid)
                             and (stid is None or t.get("status_id") == stid)]
                    body = json.dumps({"success": True, "data": {"items": items}})
                b = body.encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                self.wfile.write(b)
                return
        self.send_response(404)
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"{}")

http.server.HTTPServer(("127.0.0.1", int(open(PORTFILE).read().strip())), H).serve_forever()
PY
SPORT="$(free_port)"
printf '%s' "$SPORT" > "$SUITE/stub.port"
python3 "$SUITE/board_stub.py" "$SUITE/live" "$SUITE/stub.port" > "$SUITE/board-stub.log" 2>&1 &
UI_PIDS+=($!)
for i in $(seq 1 30); do
  curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$SPORT/api/v1/projects/x/sprints" && break
  sleep 0.1
done
cat > "$SUITE/live/sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-old","name":"Old sprint","status":"active","created_at":"2026-12-01T00:00:00Z"},
 {"id":"sp-new","name":"Web UI sprint","status":"active","created_at":"2026-12-05T00:00:00Z"},
 {"id":"sp-done","name":"Done sprint","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
cat > "$SUITE/live/statuses.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"st-todo","name":"Todo","category":"todo"},
 {"id":"st-ip","name":"In Progress","category":"inprogress"},
 {"id":"st-blocked","name":"Blocked","category":"inprogress"},
 {"id":"st-done","name":"Done","category":"done"}]}}
EOF
cat > "$SUITE/live/types.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"ty-epic","name":"Epic"},{"id":"ty-task","name":"Task"},{"id":"ty-story","name":"Story"}]}}
EOF
cat > "$SUITE/live/tasks.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"t1","name":"Old work item","title":"Old work item","number":61,"task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo"},
 {"id":"t2","name":"In flight item","title":"In flight item","number":62,"task_type_id":"ty-story","sprint_id":"sp-new","status_id":"st-ip"},
 {"id":"t3","name":"Epic container","title":"Epic container","number":63,"task_type_id":"ty-epic","sprint_id":"sp-new","status_id":"st-todo"},
 {"id":"t4","name":"Blocked item","title":"Blocked item","number":64,"task_type_id":"ty-task","sprint_id":"sp-new","status_id":"st-blocked"}]}}
EOF
cat > "$CONF_DIR/watch.conf" <<EOF
WATCH_SCAN_DIRS=$SUITE/proj
WATCH_BOARD_REST=1
WATCH_BOARD_MAP=$SUITE/boardmap.json
WATCH_BOARD_API=http://127.0.0.1:$SPORT
EOF
q2_body="$(curl -s --max-time 15 "$MBASE/api/ui/queue" -H "$AUTH2")"
if printf '%s' "$q2_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and not d.get("degraded"), d
sp = d.get("sprint", {})
assert sp.get("id") == "sp-new", sp
lanes = {l["id"]: l for l in d.get("lanes", [])}
assert set(lanes) == {"st-todo", "st-ip"}, sorted(lanes)
assert lanes["st-todo"].get("tasks") == [], lanes["st-todo"]
t = lanes["st-ip"].get("tasks", [])
assert len(t) == 1 and t[0].get("id") == "t2" and t[0].get("number") == 62, t
' 2>"$SUITE/queue-check.log"; then
  ok "GET /api/ui/queue returns the newest sprint with work — lanes, tasks, Epics and Blocked excluded"
else
  bad "queue happy path wrong:$(sed -n '1,6p' "$SUITE/queue-check.log" | tr '\n' ';') body:$(printf '%s' "$q2_body" | head -c 200)"
fi

# (6) the log route: tail of watch.log, polled-follow echo
log_body="$(curl -s --max-time 10 "$MBASE/api/ui/log?lines=2&follow=1" -H "$AUTH2")"
if printf '%s' "$log_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
assert d.get("count") == 2, d
assert d.get("follow") is True, d
assert "11:43" in d["lines"][-1], d["lines"]
' 2>"$SUITE/log-check.log"; then
  ok "GET /api/ui/log?lines=N tails watch.log and echoes follow"
else
  bad "log route wrong:$(sed -n '1,6p' "$SUITE/log-check.log" | tr '\n' ';')"
fi

# (5) the pane route: capture-pane tail, and NEVER a write to tmux
# (acceptance 5) — the fake tmux logs every call and marks write attempts.
printf 'ag-testproj-dead0000\t%s\n' "$PROJ" > "$SUITE/fake-tmux/sessions.tsv"
touch "$SUITE/fake-tmux/ag-testproj-dead0000.alive"
printf '❯ check the board\n● adopted LOCA-88\nPANE-MARKER-9f3\n' > "$SUITE/fake-tmux/ag-testproj-dead0000.capture"
: > "$SUITE/fake-tmux/calls.log"
pane_body="$(curl -s --max-time 10 "$MBASE/api/ui/pane/testproj" -H "$AUTH2")"
if printf '%s' "$pane_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
assert d.get("exists") is True, d
assert d.get("session") == "ag-testproj-dead0000", d
assert any("PANE-MARKER-9f3" in l for l in d.get("lines", [])), d
' 2>"$SUITE/pane-check.log"; then
  ok "GET /api/ui/pane/<project> tails the session pane"
else
  bad "pane route wrong:$(sed -n '1,6p' "$SUITE/pane-check.log" | tr '\n' ';')"
fi
if ! grep -q 'WRITE-ATTEMPT\|send-keys\|kill-session' "$SUITE/fake-tmux/calls.log" 2>/dev/null; then
  ok "the pane route never writes to tmux (every logged call is read-only)"
else
  bad "pane route touched tmux writes:$(grep -m3 'WRITE-ATTEMPT\|send-keys\|kill-session' "$SUITE/fake-tmux/calls.log")"
fi
c="$(http_code GET "$MBASE/api/ui/pane/nosuchproj" -H "$AUTH2")"
[[ "$c" == "404" ]] && ok "pane of an unregistered project answers 404" \
                    || bad "unknown-project pane returned $c (want 404)"

# ====================== LOCA-131 session chat API ===========================
# The three routes of docs/PLAN-session-chat-ui.md §2.2 on the monitoring
# mux: the transcript poll (the LOCA-130 reader's incremental batch plus the
# cursor to echo back), and the operator-message inbox — GET lists it, POST
# enqueues one message and audits it to watch.log BEFORE the inbox file
# exists (the steer precedent). Hermetic: the fixture conversation log is
# written into the sandbox HOME's shipped Claude template dir, and every
# assertion runs over real HTTP against the monitoring server above.

# (1) transcript: the cursor round-trip — first poll, one new event only,
#     then a quiet poll; the session marker's name rides along.
CONVDIR="$HOME_DIR/.claude/projects/$(printf '%s' "$PROJ" | tr '/' '-')"
mkdir -p "$CONVDIR"
CONVF="$CONVDIR/conv-smoke.jsonl"
python3 - "$CONVF" <<'PY'
import json, sys
rows = [
    {"type": "user", "uuid": "s-u1", "timestamp": "2026-12-18T10:00:00Z",
     "isSidechain": False, "message": {"role": "user", "content": "hello from the smoke suite"}},
    {"type": "assistant", "uuid": "s-a1", "timestamp": "2026-12-18T10:00:01Z",
     "isSidechain": False, "message": {"role": "assistant", "content": "hi there"}},
]
with open(sys.argv[1], "w") as f:
    for row in rows:
        f.write(json.dumps(row) + "\n")
PY
t_body="$(curl -s --max-time 10 "$MBASE/api/ui/transcript/testproj" -H "$AUTH2")"
if printf '%s' "$t_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
assert d.get("base") == "testproj", d
assert d.get("session") == "ag-testproj-dead0000", d
assert d.get("count") == 2, d
assert [e["id"] for e in d["events"]] == ["s-u1", "s-a1"], d
assert isinstance(d.get("cursor"), (int, float)) and d["cursor"] > 0, d
assert d.get("file", "").endswith(".jsonl"), d
assert "gap" not in d, d
' 2>"$SUITE/chat-check.log"; then
  ok "GET /api/ui/transcript/<project> returns the reader's batch with a cursor"
else
  bad "transcript first poll wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi
CURSOR1="$(printf '%s' "$t_body" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("cursor", 0))')"

# One line lands between polls: the next poll carries ONLY the new event —
# no duplicates, no gaps — and the cursor advances.
printf '{"type":"assistant","uuid":"s-a2","timestamp":"2026-12-18T10:00:02Z","isSidechain":false,"message":{"role":"assistant","content":"and back"}}\n' >> "$CONVF"
t_body="$(curl -s --max-time 10 "$MBASE/api/ui/transcript/testproj?since=$CURSOR1" -H "$AUTH2")"
if printf '%s' "$t_body" | CURSOR1="$CURSOR1" python3 -c '
import json, os, sys
d = json.load(sys.stdin)
assert d.get("count") == 1, d
assert [e["id"] for e in d["events"]] == ["s-a2"], d
assert d["cursor"] > float(os.environ["CURSOR1"]), d
' 2>"$SUITE/chat-check.log"; then
  ok "the transcript poll is incremental — a second poll carries only what is new"
else
  bad "transcript second poll wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi

# Nothing new: an empty batch (never null), the cursor held.
t_body="$(curl -s --max-time 10 "$MBASE/api/ui/transcript/testproj" -H "$AUTH2")"
if printf '%s' "$t_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("count") == 0, d
assert d.get("events") == [], d
' 2>"$SUITE/chat-check.log"; then
  ok "a quiet transcript poll is an empty batch"
else
  bad "transcript quiet poll wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi

# An unregistered base is a clean 404, like every other project route.
c="$(http_code GET "$MBASE/api/ui/transcript/nosuchproj" -H "$AUTH2")"
[[ "$c" == "404" ]] && ok "transcript of an unregistered project answers 404" \
                    || bad "unknown-project transcript returned $c (want 404)"

# The capability gap: with the conversation dir gone, every poll reports
# no-conv-files — and watch.log carries the announcement ONCE.
gap_before="$(grep -c 'transcript: gap=no-conv-files' "$LOGF" 2>/dev/null || true)"
mv "$CONVDIR" "$CONVDIR.off"
t_body="$(curl -s --max-time 10 "$MBASE/api/ui/transcript/testproj" -H "$AUTH2")"
if printf '%s' "$t_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("gap") == "no-conv-files", d
assert d.get("count") == 0, d
assert "cursor" not in d, d
' 2>"$SUITE/chat-check.log"; then
  ok "a missing conversation dir surfaces as the no-conv-files gap"
else
  bad "transcript gap wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi
curl -s --max-time 10 "$MBASE/api/ui/transcript/testproj" -H "$AUTH2" > /dev/null
gap_after="$(grep -c 'transcript: gap=no-conv-files' "$LOGF" 2>/dev/null || true)"
if [[ "$gap_before" == "0" && "$gap_after" == "1" ]]; then
  ok "the capability gap is audited to watch.log exactly once per session"
else
  bad "gap audit count wrong: before=$gap_before after=$gap_after (want 0 then 1)"
fi
mv "$CONVDIR.off" "$CONVDIR"

# (2) the message POST: a real message enqueues, answers with its stamps,
#     and the audit line is in watch.log BEFORE the inbox file exists.
chat_msg_post() { # path body [content-type] — POSTs, saves the body, prints the code
  local p="$1" b="$2" ct="${3:-application/json}"
  curl -s --max-time 10 -o "$SUITE/chat-body.json" -w '%{http_code}' \
    -X POST "$MBASE$p" -H "$AUTH2" -H "Content-Type: $ct" --data "$b"
}
msg_code="$(chat_msg_post /api/ui/message/testproj '{"text":"look at LOCA-131 (ui.sh)\nsecond line"}')"
msg_body="$(cat "$SUITE/chat-body.json")"
if printf '%s' "$msg_body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True, d
assert d.get("state") == "queued", d
assert d.get("id"), d
assert d.get("created"), d
assert d.get("base") == "testproj", d
' 2>"$SUITE/chat-check.log"; then
  ok "POST /api/ui/message/<project> enqueues a message and answers with its stamps"
else
  bad "message post wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi
MSG_ID="$(printf '%s' "$msg_body" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("id",""))')"
INBOX="$HOME_DIR/.local/state/agenty/messages/$(printf '%s' "$PROJ" | tr '/' '-')"
if grep -q 'message: queued by' "$LOGF" \
   && grep 'message: queued by' "$LOGF" | grep -q 'look at LOCA-131 (ui.sh)' \
   && ! grep 'message: queued by' "$LOGF" | grep -q 'second line'; then
  ok "the message POST audits to watch.log — who, first line, never the full text"
else
  bad "message audit line wrong:$(grep 'message: queued by' "$LOGF" | head -2)"
fi
if [[ -f "$INBOX/$MSG_ID.json" ]] \
   && [[ "$(ls "$INBOX" | grep -c '\.json$')" == "1" ]]; then
  ok "the enqueued message is one JSON file in the project's inbox, named by its id"
else
  bad "inbox layout wrong: $(ls -A "$INBOX" 2>&1) (want exactly $MSG_ID.json)"
fi

# (3) the message GET: the queue shows the message with its full text.
m_body="$(curl -s --max-time 10 "$MBASE/api/ui/message/testproj" -H "$AUTH2")"
if printf '%s' "$m_body" | MSG_ID="$MSG_ID" python3 -c '
import json, os, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("count") == 1, d
row = d["messages"][0]
assert row["id"] == os.environ["MSG_ID"], d
assert row["state"] == "queued", d
assert row["text"] == "look at LOCA-131 (ui.sh)\nsecond line", d
assert row.get("created"), d
' 2>"$SUITE/chat-check.log"; then
  ok "GET /api/ui/message/<project> lists the inbox in queue order"
else
  bad "message list wrong:$(sed -n '1,6p' "$SUITE/chat-check.log" | tr '\n' ';')"
fi

# The refusals: empty text, oversized text, malformed JSON and a non-JSON
# content type are all refused — and none of them queues anything or audits.
big="$(printf 'x%.0s' {1..9000})"
ref_fail=""
for probe in '{"text":"   "}|application/json|400' '{"text":"PLACEHOLDER"}|application/json|400' 'not json|application/json|400' '{"text":"x"}|text/plain|415'; do
  b="${probe%%|*}"; b="${b/PLACEHOLDER/$big}"; ct="${probe#*|}"; ct="${ct%|*}"; want="${probe##*|}"
  c="$(chat_msg_post /api/ui/message/testproj "$b" "$ct")"
  [[ "$c" == "$want" ]] || ref_fail="$ref_fail [$c!=$want]"
done
c="$(chat_msg_post /api/ui/message/nosuchproj '{"text":"x"}')"
[[ "$c" == "404" ]] || ref_fail="$ref_fail [nosuchproj=$c]"
if [[ -z "$ref_fail" ]] \
   && [[ "$(ls "$INBOX" | grep -c '\.json$')" == "1" ]] \
   && [[ "$(grep -c 'message: queued by' "$LOGF")" == "1" ]]; then
  ok "message refusals: empty/oversized/malformed 400, non-JSON 415, unknown project 404 — nothing queued, nothing audited"
else
  bad "message refusals wrong:$ref_fail; inbox=$(ls -A "$INBOX" 2>&1); audits=$(grep -c 'message: queued by' "$LOGF")"
fi

# ============================ LOCA-89 steering API ============================
# The write routes (docs/PLAN-web-ui.md §4): pause/resume touch the same
# .agenty-watch-pause marker the CLI touches; rotate and stop run the daemon's
# grace chain (C-c, grace window, hard kill — never a bare kill-session), and
# rotate then spawns on the continue prompt; spawn runs the daemon's guard
# chain (free KV slot, memory guard, cooldowns) and refuses with the daemon's
# own wording when gated; daemon pass runs one pass now and restart is the
# sanctioned `systemctl --user restart agenty-watch`. Every action is
# audit-logged to watch.log with the acting user.
# Hermetic: the fake tmux shim's allow-writes mode (created here — the pane
# section's never-writes assertion already ran), an engine stub serving the
# vLLM probe/metrics shapes from control files, a fake agenty wrapper that
# records spawns, and a fake systemctl that records restarts.

# ------------------------------------------------- engine stub (vLLM shape)
mkdir -p "$SUITE/engine"
printf '# control file — no metric lines reads as an idle engine (busy 0)\n' \
  > "$SUITE/engine/metrics.txt"
EPORT="$(free_port)"
cat > "$SUITE/engine_stub.py" <<'PY'
# Engine stub for tests/ui.sh — /v1/models answers 200 (the probe path of the
# vLLM-shaped AGENTY_VLLM_URL override), /metrics serves the control file so
# each scenario picks its own busy count. Anything else 404s.
import http.server, sys

PORT = int(sys.argv[1])
METRICS = sys.argv[2]

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        if self.path == "/v1/models":
            body = b'{"object":"list","data":[]}'
        elif self.path == "/metrics":
            try:
                body = open(METRICS, "rb").read()
            except OSError:
                body = b""
        else:
            self.send_response(404)
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"{}")
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

http.server.HTTPServer(("127.0.0.1", PORT), H).serve_forever()
PY
python3 "$SUITE/engine_stub.py" "$EPORT" "$SUITE/engine/metrics.txt" > "$SUITE/engine-stub.log" 2>&1 &
UI_PIDS+=($!)
for i in $(seq 1 30); do
  curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$EPORT/v1/models" && break
  sleep 0.1
done

# ------------------------------------------------- fake agenty wrapper (spawn target)
# The spawn path execs $HOME/.local/bin/agenty (the AGENTY_BIN default under
# the sandbox HOME): it records cwd + args — prompt included, headless mode
# passes the prompt as an argument — and exits 0 like a successful launch.
mkdir -p "$HOME_DIR/.local/bin"
cat > "$HOME_DIR/.local/bin/agenty" <<'SHIM'
#!/usr/bin/env bash
# fake agenty wrapper — tests/ui.sh steering section: records every spawn
# call and exits 0. SMOKE_SPAWN_LOG rides in the server's environment.
printf 'cwd=%s args=%s\n' "$PWD" "$*" >> "${SMOKE_SPAWN_LOG:-/dev/null}"
exit 0
SHIM
chmod +x "$HOME_DIR/.local/bin/agenty"

# ------------------------------------------------- fake systemctl (restart target)
cat > "$SUITE/bin/systemctl" <<'SHIM'
#!/usr/bin/env bash
# fake systemctl — tests/ui.sh steering section: logs every invocation;
# exits 1 (with a systemd-shaped stderr line) while $FAKE/fail-restart exists.
FAKE="$(cd "$(dirname "$0")/.." && pwd)"
printf '%s\n' "$*" >> "$FAKE/systemctl.log"
if [[ -f "$FAKE/fail-restart" ]]; then
  echo "Job for agenty-watch.service failed because the control process exited with error code." >&2
  exit 1
fi
exit 0
SHIM
chmod +x "$SUITE/bin/systemctl"

# ------------------------------------------------- steering fixtures + server
write_steer_conf() { # $1 = optional extra knob line (appended)
  cat > "$CONF_DIR/watch.conf" <<EOF
WATCH_SCAN_DIRS=$SUITE/proj
WATCH_HANDOFF_NAME=HANDOFF.md
WATCH_BOARD_REST=0
WATCH_NEW_SESSION_MODE=-p
WATCH_ROTATE_GRACE=2
WATCH_SPAWN_COOLDOWN=300
WATCH_MIN_FREE_MEM_KB=1024
# The engine's hard cap comes from the RUNNING vllm serve's --max-num-seqs
# (pgrep — this suite's host may really run one), so the ceiling pins the cap
# deterministically at 1: busy 1 refuses at the slot gate, busy 0 leaves a
# free slot. Same operator-ceiling rule the daemon applies, no host facts.
WATCH_MAX_SESSIONS=1
${1:-}
EOF
}
write_steer_conf

SPORT="$(free_port)"
launch_ui "$SUITE/steer.log" UI_BIND=127.0.0.1 UI_PORT="$SPORT" \
  AGENTY_VLLM_URL="http://127.0.0.1:$EPORT" SMOKE_SPAWN_LOG="$SUITE/spawn-calls.log"
spid="$(last_pid)"
if ! wait_ready "$spid" "http://127.0.0.1:$SPORT"; then
  bad "steering server did not become ready: $(sed -n '1,4p' "$SUITE/steer.log" | tr '\n' ';')"
fi
SBASE="http://127.0.0.1:$SPORT"
login3_resp="$(curl -s --max-time 5 -X POST "$SBASE/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
TOKEN3="$(printf '%s' "$login3_resp" | grep -o '"token":"[^"]*"' | head -1 | cut -d'"' -f4)"
AUTH3="Authorization: Bearer $TOKEN3"
if [[ -z "$TOKEN3" ]]; then
  bad "steering section could not log in: $(printf '%s' "$login3_resp" | head -c 160)"
fi

steer_post() { # $1 = path, $2 = JSON body → "code<TAB>body" on stdout
  local out
  out="$(curl -s --max-time 60 -X POST "$SBASE$1" -H "$AUTH3" \
    -H 'Content-Type: application/json' --data "$2" -w $'\n%{http_code}' 2>/dev/null)"
  printf '%s\t%s' "${out##*$'\n'}" "${out%$'\n'*}"
}

# (1) the write routes' front door (acceptance 1): 401 unauthenticated, 415 on
# a non-JSON body (jsonGuard), 404 on an unregistered project, 400 on an
# unknown action.
c="$(http_code POST "$SBASE/api/ui/steer/testproj")"
[[ "$c" == "401" ]] && ok "steer route answers 401 unauthenticated" \
                    || bad "unauthenticated steer returned $c (want 401)"
c="$(http_code POST "$SBASE/api/ui/daemon")"
[[ "$c" == "401" ]] && ok "daemon route answers 401 unauthenticated" \
                    || bad "unauthenticated daemon call returned $c (want 401)"
c="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST "$SBASE/api/ui/steer/testproj" \
  -H "$AUTH3" -H 'Content-Type: text/plain' --data 'action=pause')"
[[ "$c" == "415" ]] && ok "a non-JSON steer body is refused (jsonGuard, 415)" \
                     || bad "non-JSON steer body returned $c (want 415)"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/nosuchproj '{"action":"pause"}')"
[[ "$code" == "404" ]] && ok "steer of an unregistered project answers 404" \
                       || bad "unregistered steer returned $code (want 404): $body"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"bogus"}')"
[[ "$code" == "400" ]] && ok "an unknown steer action answers 400" \
                        || bad "bogus steer action returned $code (want 400): $body"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/daemon '{"action":"pause"}')"
[[ "$code" == "400" ]] && ok "a steer action on the daemon route answers 400" \
                       || bad "daemon route accepted a steer action ($code): $body"

# (2) pause → the same .agenty-watch-pause marker the CLI touches + audit
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"pause"}')"
if [[ "$code" == "200" ]] && [[ -f "$PROJ/.agenty-watch-pause" ]] \
   && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("action") == "pause", d
assert d.get("paused") is True, d
assert d.get("base") == "testproj", d
' 2>/dev/null \
   && grep -qF "steer: pause by $MACHINE_USER (ui)" "$LOGF"; then
  ok "steer pause writes the CLI's pause marker and audit-logs the user"
else
  bad "pause steer wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi

# (3) resume → the marker is gone (markerPath keeps the legacy fallback)
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"resume"}')"
if [[ "$code" == "200" ]] && [[ ! -e "$PROJ/.agenty-watch-pause" ]] \
   && grep -qF "steer: resume by $MACHINE_USER (ui)" "$LOGF"; then
  ok "steer resume removes the pause marker and audit-logs"
else
  bad "resume steer wrong (code=$code marker=$( [[ -e "$PROJ/.agenty-watch-pause" ]] && echo present || echo gone))"
fi

# (4) rotate — the graceful path: the session exits on C-c, the chain never
# hard-kills, the continue-prompt spawn runs and the state updates
# (acceptance 2).
touch "$SUITE/fake-tmux/allow-writes" "$SUITE/fake-tmux/ag-testproj-dead0000.die-on-cc"
touch "$SUITE/fake-tmux/ag-testproj-dead0000.alive"
: > "$SUITE/fake-tmux/calls.log"
: > "$SUITE/spawn-calls.log"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"rotate"}')"
if [[ "$code" == "200" ]] \
   && printf '%s' "$body" | H_FULL="$H_FULL" python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("action") == "rotate", d
assert d.get("session") == "ag-testproj-dead0000", d
assert d.get("existed") is True and d.get("graceful") is True, d
assert d.get("spawned") is True, d
' 2>"$SUITE/rot1-check.log" \
   && grep -q "send-keys -t ag-testproj-dead0000 C-c" "$SUITE/fake-tmux/calls.log" \
   && ! grep -q "kill-session" "$SUITE/fake-tmux/calls.log" \
   && [[ ! -e "$SUITE/fake-tmux/ag-testproj-dead0000.alive" ]] \
   && grep -q "^cwd=$PROJ args=-p" "$SUITE/spawn-calls.log" \
   && grep -qF "steer: rotate by $MACHINE_USER (ui)" "$LOGF" \
   && grep -q "spawn\[rotate\] via" "$LOGF" \
   && SF="$SF" H_FULL="$H_FULL" python3 -c '
import json, os, sys
d = json.load(open(os.environ["SF"]))
assert d["rotated_at"] != "2222222222", d
assert d.get("spawned_at", "0") not in ("", "0"), d
assert d.get("consumed_hash") == os.environ["H_FULL"], d
' 2>>"$SUITE/rot1-check.log"; then
  ok "steer rotate: C-c → graceful exit → continue spawn → state updated"
else
  bad "graceful rotate wrong (code=$code):$(sed -n '1,4p' "$SUITE/rot1-check.log" | tr '\n' ';')$(printf '%s' "$body" | head -c 160)"
fi

# (5) rotate — the hard-kill path: a session that survives the grace window
# is killed by the chain's own kill (never a bare kill-session from nowhere —
# the chain's logged C-c precedes it).
rm -f "$SUITE/fake-tmux/ag-testproj-dead0000.die-on-cc"
touch "$SUITE/fake-tmux/ag-testproj-dead0000.alive"
: > "$SUITE/fake-tmux/calls.log"
: > "$SUITE/spawn-calls.log"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"rotate"}')"
if [[ "$code" == "200" ]] \
   && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("graceful") is False, d
assert d.get("spawned") is True, d
' 2>/dev/null \
   && grep -q "send-keys -t ag-testproj-dead0000 C-c" "$SUITE/fake-tmux/calls.log" \
   && grep -q "kill-session -t ag-testproj-dead0000" "$SUITE/fake-tmux/calls.log" \
   && [[ ! -e "$SUITE/fake-tmux/ag-testproj-dead0000.alive" ]] \
   && grep -q "steer: killed ag-testproj-dead0000 after 2s grace" "$LOGF"; then
  ok "steer rotate: a session that survives the grace window is hard-killed"
else
  bad "hard-kill rotate wrong (code=$code):$(printf '%s' "$body" | head -c 200) calls:$(grep -c . "$SUITE/fake-tmux/calls.log")"
fi

# (6) stop — kills WITHOUT restarting (acceptance 3): the grace chain runs,
# the kill lands, and no spawn follows.
touch "$SUITE/fake-tmux/ag-testproj-dead0000.alive"
: > "$SUITE/fake-tmux/calls.log"
# The rendered prompt rides as an argument, so the log's LINES outnumber the
# spawn calls — count the calls by their leading "cwd=" marker instead.
SPAWN_BEFORE="$(grep -c '^cwd=' "$SUITE/spawn-calls.log" 2>/dev/null || true)"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"stop"}')"
if [[ "$code" == "200" ]] \
   && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("action") == "stop", d
assert d.get("existed") is True and d.get("graceful") is False, d
assert "spawned" not in d, d
' 2>/dev/null \
   && grep -q "kill-session -t ag-testproj-dead0000" "$SUITE/fake-tmux/calls.log" \
   && [[ ! -e "$SUITE/fake-tmux/ag-testproj-dead0000.alive" ]] \
   && [[ "$(grep -c '^cwd=' "$SUITE/spawn-calls.log" 2>/dev/null || true)" == "$SPAWN_BEFORE" ]] \
   && grep -qF "steer: stop by $MACHINE_USER (ui)" "$LOGF"; then
  ok "steer stop: grace chain kills the session, nothing spawns"
else
  bad "stop steer wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi

# (7) spawn refusals (acceptance 4): the cooldown from the rotate spawn's
# state paces the retry; a busy engine refuses at the slot gate; the mem
# guard refuses on an impossible threshold — each in the daemon's wording.
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"spawn"}')"
if [[ "$code" == "409" ]] && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is False, d
assert "spawn cooldown" in d.get("error", ""), d
' 2>/dev/null \
   && grep -qF "steer: spawn by $MACHINE_USER (ui)" "$LOGF"; then
  ok "spawn refuses inside the cooldown window (409, daemon wording)"
else
  bad "cooldown refusal wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi
printf 'vllm:num_requests_running{model="m"} 1\nvllm:num_requests_waiting{model="m"} 0\n' \
  > "$SUITE/engine/metrics.txt"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"spawn"}')"
[[ "$code" == "409" && "$body" == *"no free slot (busy 1/1)"* ]] \
  && ok "spawn refuses at the live cap — engine busy at the ceiling (409)" \
  || bad "cap refusal wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
printf '# control file — no metric lines reads as an idle engine (busy 0)\n' \
  > "$SUITE/engine/metrics.txt"
# Clear the cooldown the rotate spawns left, so the mem guard — not the
# cooldown — is the gate this refusal tests.
python3 - "$SF" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["last_spawn_at"] = "1"
d["backoff_until"] = "0"
open(p, "w").write(json.dumps(d, indent=2) + "\n")
PY
write_steer_conf "WATCH_MIN_FREE_MEM_KB=99999999999999"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"spawn"}')"
[[ "$code" == "409" && "$body" == *"mem guard"* ]] \
  && ok "spawn refuses under the memory guard (409)" \
  || bad "mem-guard refusal wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
write_steer_conf

# (8) spawn happy path: guards open → one spawn now through the chain, the
# wrapper records it, the state tail updates, the audit line names the user.
python3 - "$SF" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["last_spawn_at"] = "1"
d["backoff_until"] = "0"
open(p, "w").write(json.dumps(d, indent=2) + "\n")
PY
SPAWN_BEFORE="$(grep -c '^cwd=' "$SUITE/spawn-calls.log" 2>/dev/null || true)"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/steer/testproj '{"action":"spawn"}')"
if [[ "$code" == "200" ]] \
   && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("action") == "spawn", d
assert d.get("spawned") is True, d
' 2>/dev/null \
   && [[ "$(grep -c '^cwd=' "$SUITE/spawn-calls.log" 2>/dev/null || true)" == "$((SPAWN_BEFORE + 1))" ]] \
   && grep -q "^cwd=$PROJ args=-p" "$SUITE/spawn-calls.log" \
   && grep -q "spawn\[ui\] via" "$LOGF"; then
  ok "steer spawn: guards open → one spawn now, wrapper called, state updated"
else
  bad "happy spawn wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi

# (9) daemon pass — one pass now, in the daemon's own shape (live state, the
# watcher's log), audited; the server survives it.
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/daemon '{"action":"pass"}')"
if [[ "$code" == "200" ]] \
   && printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
assert d.get("ok") is True and d.get("action") == "pass", d
' 2>/dev/null \
   && grep -qF "daemon: pass by $MACHINE_USER (ui)" "$LOGF" \
   && [[ "$(http_code GET "$SBASE/api/health")" == "200" ]]; then
  ok "daemon pass runs one pass now and audit-logs the user"
else
  bad "daemon pass wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi

# (10) daemon restart — the sanctioned systemctl restart, audited; a failing
# systemctl answers 500 naming the failure, never a false success.
: > "$SUITE/systemctl.log"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/daemon '{"action":"restart"}')"
if [[ "$code" == "200" ]] \
   && grep -q -- "--user restart agenty-watch" "$SUITE/systemctl.log" \
   && grep -qF "daemon: restart by $MACHINE_USER (ui)" "$LOGF"; then
  ok "daemon restart runs systemctl --user restart agenty-watch, audited"
else
  bad "daemon restart wrong (code=$code):$(printf '%s' "$body" | head -c 200)"
fi
touch "$SUITE/fail-restart"
IFS=$'\t' read -r code body <<<"$(steer_post /api/ui/daemon '{"action":"restart"}')"
[[ "$code" == "500" && "$body" == *"systemctl"* ]] \
  && ok "a failing systemctl answers 500 naming the failure" \
  || bad "failing restart returned $code (want 500):$(printf '%s' "$body" | head -c 160)"
rm -f "$SUITE/fail-restart"

rm -f "$CONF_DIR/watch.conf"

# ------------------------------------- web-UI shell + screens (LOCA-90)
# The operational screens ride the SAME embedded shell as the settings
# screens: the routes serve the shell document marked data-screen=<screen>
# (a route is auditable from the served HTML alone), the ui face's nav is
# grouped Monitor / Operate / Configure, and nothing in the served document
# or the assets reaches the network — the panel's offline rule stays (three
# embedded assets, no fetches beyond this origin).
shell_fail=""
for s in dashboard sessions activity daemon; do
  body_s="$(curl -s --max-time 5 "$MBASE/ui/$s")"
  code_s="$(http_code GET "$MBASE/ui/$s")"
  if [[ "$code_s" != "200" || "$body_s" != *"data-screen=\"$s\""* ]]; then
    shell_fail="$shell_fail $s=$code_s"
  fi
done
if [[ -z "$shell_fail" ]]; then
  ok "GET /ui/dashboard, /ui/sessions, /ui/activity, /ui/daemon serve the shell marked data-screen"
else
  bad "operational screens not the marked shell:$shell_fail"
fi

# the route allowlist: anything else under /ui/ is a 404, the two assets serve
c="$(http_code GET "$MBASE/ui/nosuchscreen")"
[[ "$c" == "404" ]] && ok "an unknown /ui/ screen answers 404 (allowlist)" \
                    || bad "unknown screen returned $c (want 404)"
c="$(http_code GET "$MBASE/ui/app.css")"
[[ "$c" == "200" ]] && ok "GET /ui/app.css serves" || bad "app.css returned $c"
c="$(http_code GET "$MBASE/ui/app.js")"
[[ "$c" == "200" ]] && ok "GET /ui/app.js serves" || bad "app.js returned $c"

# the ui face is marked and its nav grouped (the panel face keeps its flat
# nav — panel.sh pins that; here only the ui face is checked)
dash_body="$(curl -s --max-time 5 "$MBASE/ui/dashboard")"
nav_fail=""
[[ "$dash_body" == *'data-face="ui"'* ]] || nav_fail="$nav_fail face"
for g in Monitor Operate Configure; do
  [[ "$dash_body" == *">$g"* || "$dash_body" == *" $g"* ]] || nav_fail="$nav_fail group:$g"
done
for n in dashboard sessions activity daemon; do
  [[ "$dash_body" == *"data-nav=\"$n\""* ]] || nav_fail="$nav_fail nav:$n"
done
if [[ -z "$nav_fail" ]]; then
  ok "ui-face shell is marked data-face=ui with the grouped nav"
else
  bad "ui-face shell nav wrong:$nav_fail"
fi

# acceptance 5: no network fetch beyond the embedded assets. The served shell
# links exactly the two assets; the shell, app.js and app.css carry no
# absolute URL at all (every fetch in app.js is a same-origin path).
link_list="$(grep -oE '<(link|script)[^>]*(href|src)="[^"]*"' <<<"$dash_body" \
  | grep -oE '(href|src)="[^"]*"' | sort -u | tr '\n' ' ')"
js_body="$(curl -s --max-time 5 "$MBASE/ui/app.js")"
css_body="$(curl -s --max-time 5 "$MBASE/ui/app.css")"
net_fail=""
if [[ "$link_list" == *"/ui/app.css"* && "$link_list" == *"/ui/app.js"* ]]; then
  :
else
  net_fail="$net_fail links:$link_list"
fi
for src in "$dash_body" "$js_body" "$css_body"; do
  grep -qE 'https?://' <<<"$src" && net_fail="$net_fail external-url"
done
if [[ -z "$net_fail" ]]; then
  ok "no network fetch beyond the embedded assets (shell + app.css + app.js)"
else
  bad "asset hygiene:$net_fail"
fi

# the renderer wires the operational screens to the monitoring, steering and
# daemon APIs
wire_fail=""
# LOCA-94: frame 27 (Watcher & daemon) is owned now — the daemon route
# (pass/restart) has its face, so /api/ui/daemon and renderDaemon join the
# wiring list LOCA-90 wrote with the exclusion comment.
for pat in '/api/ui/sessions' '/api/ui/trace/' '/api/ui/pane/' '/api/ui/queue' \
           '/api/ui/log' '/api/ui/steer/' '/api/ui/daemon'; do
  grep -qF -- "$pat" <<<"$js_body" || wire_fail="$wire_fail $pat"
done
for r in renderDashboard renderSessions renderActivity renderDaemon; do
  grep -qF -- "$r" <<<"$js_body" || wire_fail="$wire_fail $r"
done
if [[ -z "$wire_fail" ]]; then
  ok "app.js renders the screens from the monitoring + steering APIs"
else
  bad "renderer wiring missing:$wire_fail"
fi

# LOCA-253: the audit faces must not leave the shell's "loading…" placeholder
# up, and opening a finding must REPLACE the list, not stack under it. go()
# appends the placeholder; the three audit renderers only ever append to #view,
# so the renderAudit dispatch has to clear #view before handing off — the same
# way every other screen's renderer replaces the placeholder (renderSessions
# and friends do `v.innerHTML = ''` before appending). If the clear is gone,
# every audit face keeps showing "loading…" and the detail view stacks below
# the still-rendered list; this check fails. The placeholder premise is pinned
# too, so the check cannot go vacuous if go() ever stops inserting it.
if ! grep -qF '<div class="loading">loading…</div>' <<<"$js_body"; then
  bad "app.js no longer inserts the loading placeholder — the LOCA-253 check premise is gone"
else
  audit_fn="$(awk '/^async function renderAudit\(v\) \{$/,/^\}$/' <<<"$js_body")"
  if [[ -n "$audit_fn" && "$audit_fn" == *"v.innerHTML = ''"* ]]; then
    ok "the audit dispatch replaces the loading placeholder (LOCA-253)"
  else
    bad "renderAudit does not clear #view — the loading placeholder survives every audit face and the detail view stacks under the list (LOCA-253)"
  fi
fi

# -------------------------------------- ui.conf precedence + file opt-in
# The file wins over the environment (watch.conf's contract): env says
# UI_BIND=0.0.0.0 UI_PORT=$EPORT, the file says UI_BIND=127.0.0.1
# UI_PORT=$CPORT — the file's bind and port must both win, so the server
# listens on the file's port, loopback only.
CPORT="$(free_port)"
EPORT="$(free_port)"
cat > "$CONF_DIR/ui.conf" <<CONF
# seeded by tests/ui.sh — do not edit
UI_PORT=$CPORT
UI_BIND=127.0.0.1
UI_ALLOW_INSECURE=1
CONF
launch_ui "$SUITE/precd.log" UI_BIND=0.0.0.0 UI_PORT="$EPORT"
cpid="$(last_pid)"
if wait_ready "$cpid" "http://127.0.0.1:$CPORT"; then
  ok "ui.conf wins over the environment (file's port and bind)"
else
  bad "precedence launch failed: $(sed -n '1,4p' "$SUITE/precd.log" | tr '\n' ';')"
fi
ecode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$EPORT/api/health" 2>/dev/null)"
if [[ "$ecode" != "200" ]]; then
  ok "the environment's port is not listened on when the file overrides it"
else
  bad "the env port answered despite the file override (code=$ecode)"
fi
rm -f "$CONF_DIR/ui.conf"

# The legacy knob still parses from the file: a non-loopback bind with
# UI_ALLOW_INSECURE=1 in ui.conf starts with the warning like any other
# (LOCA-96 — the knob no longer gates anything; existing files just keep
# parsing).
FPORT="$(free_port)"
cat > "$CONF_DIR/ui.conf" <<CONF
UI_PORT=$FPORT
UI_ALLOW_INSECURE=1
CONF
launch_ui "$SUITE/fileoptin.log" UI_BIND=0.0.0.0
fpid="$(last_pid)"
if wait_ready "$fpid" "http://127.0.0.1:$FPORT"; then
  ok "legacy UI_ALLOW_INSECURE=1 in ui.conf still parses (starts as usual)"
else
  bad "legacy-knob launch failed: $(sed -n '1,4p' "$SUITE/fileoptin.log" | tr '\n' ';')"
fi
if grep -q "WARNING: binding 0.0.0.0" "$SUITE/fileoptin.log"; then
  ok "the legacy-knob start still logs the loud warning"
else
  bad "no warning logged for the legacy-knob start"
fi
rm -f "$CONF_DIR/ui.conf"

# ============================================================ LOCA-91
# Settings folded into the whole experience: the panel's ten screens ride
# the ui server under one sign-in (their APIs included), the access &
# security card round-trips ui.conf through the line-preserving writer and
# the bind guard reacts on the next start, and the two commands keep
# separate session spaces — a panel token must not authorize the UI and
# vice versa (docs/PLAN-web-ui.md §3, doop frame 28).

# --- the second command: a panel server on loopback for the cross checks
PPORT="$(free_port)"
launch_panel() { # $1 = log file; then KEY=VALUE env pairs for the launch
  local logf="$1"; shift
  env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" "$@" \
    "$SUITE/agenty" panel > "$logf" 2>&1 &
  UI_PIDS+=($!)
}
launch_panel "$SUITE/panel91.log" PANEL_BIND=127.0.0.1 PANEL_PORT="$PPORT"
p91pid="$(last_pid)"

# --- the ui server for this section (loopback + file opt-in, no ui.conf yet)
U91PORT="$(free_port)"
launch_ui "$SUITE/settings91.log" UI_BIND=127.0.0.1 UI_PORT="$U91PORT" UI_ALLOW_INSECURE=1
u91pid="$(last_pid)"
if ! wait_ready "$u91pid" "http://127.0.0.1:$U91PORT"; then
  bad "LOCA-91 ui launch did not become ready: $(sed -n '1,4p' "$SUITE/settings91.log" | tr '\n' ';')"
fi
if ! wait_ready "$p91pid" "http://127.0.0.1:$PPORT"; then
  bad "LOCA-91 panel launch did not become ready: $(sed -n '1,4p' "$SUITE/panel91.log" | tr '\n' ';')"
fi

# --- (1) every /ui/<screen> route works under BOTH commands
SCREENS91="dashboard sessions activity daemon overview general setup watcher \
custom-watchers mcp tools agents endpoints settings notifications audit"
s91_fail=""
for s in $SCREENS91; do
  for pair in "ui:$U91PORT" "panel:$PPORT"; do
    face="${pair%%:*}"; port="${pair##*:}"
    code="$(http_code GET "http://127.0.0.1:$port/ui/$s")"
    body="$(curl -s --max-time 5 "http://127.0.0.1:$port/ui/$s" 2>/dev/null)"
    if [[ "$code" != "200" || "$body" != *"data-screen=\"$s\""* ]]; then
      s91_fail="$s91_fail $face/$s($code)"
    fi
  done
done
if [[ -z "$s91_fail" ]]; then
  ok "every /ui/<screen> route serves its shell under both commands ($(wc -w <<<"$SCREENS91") screens x 2)"
else
  bad "screen routes missing or unmarked:$s91_fail"
fi

# --- the ui face groups its nav (Configure → Settings); the panel keeps its
#     flat settings nav, and the ui login card names the bind it serves.
u91_shell="$(curl -s --max-time 5 "http://127.0.0.1:$U91PORT/" 2>/dev/null)"
p91_shell="$(curl -s --max-time 5 "http://127.0.0.1:$PPORT/" 2>/dev/null)"
if grep -q 'nav-group' <<<"$u91_shell" && grep -q 'href="/ui/settings"' <<<"$u91_shell" \
   && grep -q 'data-nav="settings"' <<<"$u91_shell"; then
  ok "ui face nav: grouped nav with a Configure → Settings entry on /ui/settings"
else
  bad "ui face nav missing the Configure group or the /ui/settings entry"
fi
if ! grep -q 'nav-group' <<<"$p91_shell"; then
  ok "panel face keeps its flat settings nav (no groups)"
else
  bad "panel face grew grouped nav — it must stay unchanged"
fi
if grep -q "bound to 127.0.0.1:$U91PORT" <<<"$u91_shell"; then
  ok "ui login card names the bind and transport before sign-in"
else
  bad "ui login card does not name the bind it serves"
fi
if ! grep -q "bound to" <<<"$p91_shell"; then
  ok "panel login card unchanged (no bind line)"
else
  bad "panel login card grew a bind line"
fi

# --- sign in to both commands (fake sudo stands in for the PAM oracle)
login_tok() { # $1 = base url
  curl -s --max-time 5 -X POST "$1/api/login" -H 'Content-Type: application/json' \
    -d "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}" \
    | python3 -c 'import sys,json; d=json.load(sys.stdin); print(d.get("token",""))'
}
U91TOK="$(login_tok "http://127.0.0.1:$U91PORT")"
P91TOK="$(login_tok "http://127.0.0.1:$PPORT")"
if [[ -n "$U91TOK" && -n "$P91TOK" ]]; then
  ok "both commands issue a session token (fake PAM oracle)"
else
  bad "login failed on ui or panel — LOCA-91 checks cannot run"
fi

# --- (3) sessions are per-command: a token minted by one command must not
#     authorize the other, by bearer token or by cookie.
if [[ "$(http_code GET "http://127.0.0.1:$U91PORT/api/session" \
          -H "Authorization: Bearer $P91TOK")" == "401" ]]; then
  ok "a panel token is refused by the ui (bearer)"
else
  bad "ui accepted a panel bearer token"
fi
if [[ "$(http_code GET "http://127.0.0.1:$PPORT/api/session" \
          -H "Authorization: Bearer $U91TOK")" == "401" ]]; then
  ok "a ui token is refused by the panel (bearer)"
else
  bad "panel accepted a ui bearer token"
fi
if [[ "$(http_code GET "http://127.0.0.1:$U91PORT/api/session" \
          -b "agenty_panel_session=$P91TOK")" == "401" ]]; then
  ok "the panel's cookie does not authorize the ui"
else
  bad "ui honored the panel's session cookie"
fi
if [[ "$(http_code GET "http://127.0.0.1:$PPORT/api/session" \
          -b "agenty_ui_session=$U91TOK")" == "401" ]]; then
  ok "the ui's cookie does not authorize the panel"
else
  bad "panel honored the ui's session cookie"
fi

# --- the settings screens' APIs ride the ui server under the ui sign-in
api91_fail=""
for route in /api/status /api/config/watch /api/config/panel \
             /api/config/mcp /api/tools /api/agents /api/endpoints /api/setup /api/watchers; do
  if [[ "$(http_code GET "http://127.0.0.1:$U91PORT$route" \
            -H "Authorization: Bearer $U91TOK")" != "200" ]]; then
    api91_fail="$api91_fail $route"
  fi
done
if [[ -z "$api91_fail" ]]; then
  ok "the panel's settings APIs answer on the ui server under the ui sign-in"
else
  bad "settings APIs missing on the ui server:$api91_fail"
fi
if [[ "$(http_code GET "http://127.0.0.1:$U91PORT/api/config/watch")" == "401" ]]; then
  ok "a settings API is auth'd on the ui server too"
else
  bad "ui settings API answered without a session"
fi

# --- LOCA-125 (doop frame 40): the notifications screen's config round-trips
#     through the ui server's copy of /api/config/notify in this throwaway
#     HOME — the seed at mode 0600, the line-preserving writer, a re-save that
#     changes nothing, the write-only password (masked on every read, never
#     echoed, never logged) and the ******** sentinel keeping a stored secret.
rm -f "$CONF_DIR/notify.conf"
NCONF="$CONF_DIR/notify.conf"
NB="http://127.0.0.1:$U91PORT"
AU="Authorization: Bearer $U91TOK"
gcode="$(http_code GET "$NB/api/config/notify" -H "$AU")"
gbody="$(curl -s --max-time 5 -H "$AU" "$NB/api/config/notify")"
if [[ "$gcode" == "200" && -f "$NCONF" ]]; then
  ok "GET /api/config/notify seeds notify.conf on first read"
else
  bad "notify config GET failed (code=$gcode file=$([[ -f "$NCONF" ]] && echo yes || echo no))"
fi
if [[ "$(stat -c '%a' "$NCONF" 2>/dev/null)" == "600" ]]; then
  ok "the seeded notify.conf is mode 0600"
else
  bad "notify.conf mode is $(stat -c '%a' "$NCONF" 2>/dev/null) (want 600)"
fi
if python3 -c 'import sys,json; d=json.load(sys.stdin); k=d["keys"]["NOTIFY_SMTP_PASSWORD"]; sys.exit(0 if k["value"]=="********" and k.get("secret") else 1)' <<<"$gbody"; then
  ok "the password is masked on every read"
else
  bad "GET /api/config/notify did not mask the password: $(head -c 160 <<<"$gbody")"
fi
if grep -q 'NOTIFY_SMTP_PASSWORD="<REPLACE_ME' "$NCONF"; then
  ok "the seed carries the template's placeholder password"
else
  bad "seeded notify.conf lost the template shape"
fi
nput='{"NOTIFY_SMTP_HOST":"smtp.smoke.lan","NOTIFY_SMTP_TO":"ops@smoke.lan","NOTIFY_FILTER_KINDS":"task.blocked,engine.down"}'
nresp="$(curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' -d "$nput")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and len(d.get("changed",[]))==3 else 1)' <<<"$nresp"; then
  ok "PUT /api/config/notify saves exactly the three knobs it was given"
else
  bad "notify config PUT did not round-trip: $(head -c 200 <<<"$nresp")"
fi
if grep -q "^# Browser channel" "$NCONF" && grep -q "^NOTIFY_SMTP_HOST=smtp.smoke.lan" "$NCONF" \
   && grep -q "^NOTIFY_SMTP_TO=ops@smoke.lan" "$NCONF" && grep -q "^NOTIFY_FILTER_KINDS=task.blocked,engine.down" "$NCONF"; then
  ok "the writer keeps comments and untouched keys (line-preserving)"
else
  bad "notify.conf lost comments or untouched keys after the save"
fi
nresp2="$(curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' -d "$nput")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and d.get("changed")==[] and d.get("backup") is None else 1)' <<<"$nresp2"; then
  ok "re-saving the same values changes nothing (no backup, no rewrite)"
else
  bad "a no-op re-save changed something: $(head -c 200 <<<"$nresp2")"
fi
curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' \
  -d '{"NOTIFY_SMTP_PASSWORD":"smoke-secret-pw"}' >/dev/null
if grep -q "^NOTIFY_SMTP_PASSWORD=smoke-secret-pw" "$NCONF"; then
  ok "a typed password is written to the config file"
else
  bad "a typed password did not land in notify.conf"
fi
curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' \
  -d '{"NOTIFY_SMTP_PASSWORD":"********"}' >/dev/null
if grep -q "^NOTIFY_SMTP_PASSWORD=smoke-secret-pw" "$NCONF"; then
  ok "the ******** sentinel keeps the stored password"
else
  bad "the mask sentinel overwrote the stored password"
fi
lastbody="$(curl -s --max-time 5 -H "$AU" "$NB/api/config/notify")"
if ! grep -q "smoke-secret-pw" <<<"$lastbody"; then
  ok "the password never comes back on a read"
else
  bad "a read echoed the stored password"
fi
if grep -q "smoke-secret-pw" "$SUITE/settings91.log"; then
  bad "the server log repeats the password"
else
  ok "the server log never repeats the password"
fi
# --- the screen itself ships in the served app, and the General screen's
#     read-only card is gone in its favour (frame 40 replaces it with a link).
appjs="$(curl -s --max-time 5 "$NB/ui/app.js")"
if grep -q "renderNotifications" <<<"$appjs" && ! grep -q "spark-mail notify.sh (TLS SMTP)" <<<"$appjs"; then
  ok "the served app carries the notifications renderer and no read-only card copy"
else
  bad "served app.js missing the notifications renderer or still carries the read-only card"
fi

# --- LOCA-126 (doop frames 41/42): the browser channel's server face. The
#     service worker ships at /sw.js (root scope — it must be able to show a
#     notification for every screen, / included) under both commands; the
#     permission face /api/notify/browser reports the origin truth (loopback
#     is a secure context, a cleartext LAN origin is not, and says why); and
#     the filter list it returns governs what the open tab delivers. The
#     client-side invariants are pinned on the served app.js: the worker is
#     registered, the permission ask exists exactly once (the opt-in press —
#     nothing on page load can ask), and the screen states the open-tab scope.
swcode="$(http_code GET "$NB/sw.js")"
swbody="$(curl -s --max-time 5 "$NB/sw.js")"
swct="$(curl -s -o /dev/null -w '%{content_type}' --max-time 5 "$NB/sw.js")"
if [[ "$swcode" == "200" && "$swbody" == *"showNotification"* && "$swbody" == *"notificationclick"* ]]; then
  ok "the service-worker asset is served at /sw.js (root scope)"
else
  bad "service worker not served at /sw.js (code=$swcode)"
fi
if [[ "$swct" == application/javascript* ]]; then
  ok "/sw.js is served as JavaScript"
else
  bad "/sw.js content type is '$swct' (want application/javascript)"
fi
pbody="$(curl -s --max-time 5 "http://127.0.0.1:$PPORT/sw.js")"
if [[ "$pbody" == *"showNotification"* && "$pbody" == *"notificationclick"* ]]; then
  ok "the panel face serves the same service worker"
else
  bad "panel face does not serve the service worker (body starts: $(head -c 60 <<<"$pbody"))"
fi
if [[ "$(http_code GET "$NB/api/notify/browser")" == "401" ]]; then
  ok "the browser permission face is auth'd like the other notify routes"
else
  bad "/api/notify/browser answered without a session"
fi
bbody="$(curl -s --max-time 5 -H "$AU" "$NB/api/notify/browser")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and d.get("supported") is True else 1)' <<<"$bbody"; then
  ok "loopback reports a secure context (the channel can work here)"
else
  bad "browser face on loopback: $(head -c 200 <<<"$bbody")"
fi
lbody="$(curl -s --max-time 5 -H "$AU" -H 'Host: agenty-lan.example' "$NB/api/notify/browser")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and d.get("supported") is False and "secure context" in d.get("reason","") else 1)' <<<"$lbody"; then
  ok "a cleartext origin reports unsupported with the reason (never a silent no-op)"
else
  bad "cleartext-origin browser face: $(head -c 200 <<<"$lbody")"
fi
curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' \
  -d '{"NOTIFY_FILTER_KINDS":"task.blocked,engine.down"}' >/dev/null
kbody="$(curl -s --max-time 5 -H "$AU" "$NB/api/notify/browser")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("kinds")==["task.blocked","engine.down"] else 1)' <<<"$kbody"; then
  ok "the filter list governs the browser channel's kinds"
else
  bad "browser kinds did not follow the filter: $(head -c 200 <<<"$kbody")"
fi
curl -s --max-time 5 -X PUT "$NB/api/config/notify" -H "$AU" -H 'Content-Type: application/json' \
  -d '{"NOTIFY_FILTER_KINDS":""}' >/dev/null
ebod="$(curl -s --max-time 5 -H "$AU" "$NB/api/notify/browser")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if sorted(d.get("kinds",[]))==sorted(["task.blocked","task.done","queue.exhausted","session.stalled","session.reclaimed","engine.down","engine.up","watcher.error","deploy.failed"]) else 1)' <<<"$ebod"; then
  ok "an empty filter delivers every kind (the knob's documented contract)"
else
  bad "empty filter did not widen to all nine kinds: $(head -c 200 <<<"$ebod")"
fi
appjs126="$(curl -s --max-time 5 "$NB/ui/app.js")"
if grep -q "serviceWorker.register" <<<"$appjs126" && [[ "$(grep -c "requestPermission" <<<"$appjs126")" == "1" ]]; then
  ok "the served app registers the worker and asks for permission exactly once (the press)"
else
  bad "app.js: worker registration missing, or the permission ask is not the single press (count=$(grep -c "requestPermission" <<<"$appjs126"))"
fi
if grep -q "notifyBrowserTick" <<<"$appjs126" && grep -q "agenty-notify" <<<"$appjs126" \
   && grep -q "Delivery needs an open tab" <<<"$appjs126"; then
  ok "app.js carries the in-tab delivery loop, the worker message channel and the open-tab scope note"
else
  bad "app.js missing the delivery loop, the worker channel or the open-tab note"
fi

# --- (2) the access & security card round-trips ui.conf, comments intact
U91CONF="$CONF_DIR/ui.conf"
SEEDPORT="$(free_port)"
cat > "$U91CONF" <<CONF
# operator comment — must survive the card's save
UI_PORT=$SEEDPORT
UI_BIND=127.0.0.1
CONF
acc_body='{"UI_SESSION_MINUTES":"240","UI_TLS_CERT":"'"$SUITE"'/certs/cert.pem","UI_TLS_KEY":"'"$SUITE"'/certs/key.pem"}'
acc_resp="$(curl -s --max-time 5 -X PUT "http://127.0.0.1:$U91PORT/api/ui/access" \
  -H "Authorization: Bearer $U91TOK" -H 'Content-Type: application/json' -d "$acc_body")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and d.get("restart_required") else 1)' <<<"$acc_resp"; then
  ok "PUT /api/ui/access saves and says the guard needs a restart"
else
  bad "access PUT did not round-trip: $(head -c 200 <<<"$acc_resp")"
fi
if grep -q "^# operator comment" "$U91CONF" && grep -q "^UI_PORT=$SEEDPORT" "$U91CONF" \
   && grep -q "^UI_SESSION_MINUTES=240" "$U91CONF" \
   && grep -q "^UI_TLS_CERT=" "$U91CONF" && grep -q "^UI_TLS_KEY=" "$U91CONF"; then
  ok "the card's save preserves comments and untouched keys (line-preserving writer)"
else
  bad "ui.conf lost its comments or untouched keys after the card's save"
fi
# idempotence: saving the same values again changes nothing
acc_resp2="$(curl -s --max-time 5 -X PUT "http://127.0.0.1:$U91PORT/api/ui/access" \
  -H "Authorization: Bearer $U91TOK" -H 'Content-Type: application/json' -d "$acc_body")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") and not d.get("changed") else 1)' <<<"$acc_resp2"; then
  ok "re-saving the same access values is a no-op (idempotent writer)"
else
  bad "access PUT churned the file on identical values"
fi
# GET reflects the file (file > env > defaults)
acc_get="$(curl -s --max-time 5 "http://127.0.0.1:$U91PORT/api/ui/access" \
  -H "Authorization: Bearer $U91TOK")"
if python3 -c 'import sys,json
d=json.load(sys.stdin)
r=d.get("resolved",{})
seed=sys.argv[1]
ok = (d.get("ok") and d.get("source")=="ui.conf"
      and r.get("UI_PORT")==seed and r.get("UI_SESSION_MINUTES")=="240"
      and (r.get("UI_TLS_CERT") or "").endswith("cert.pem"))
sys.exit(0 if ok else 1)' "$SEEDPORT" <<<"$acc_get"; then
  ok "GET /api/ui/access reports the resolved knobs (file wins)"
else
  bad "access GET does not reflect ui.conf: $(head -c 200 <<<"$acc_get")"
fi

# --- (2, cont.) the bind policy reacts on the NEXT START: the card writes
#     a non-loopback bind with no TLS pair → the next launch warns and
#     allows (LOCA-96: it starts + logs the loud warning; before LOCA-96 it
#     refused). Saving the legacy knob through the card is still accepted.
G91PORT="$(free_port)"
# every value a JSON string: the handler decodes the body into map[string]string
ref_body='{"UI_BIND":"0.0.0.0","UI_PORT":"'"$G91PORT"'","UI_TLS_CERT":"","UI_TLS_KEY":"","UI_ALLOW_INSECURE":""}'
curl -s --max-time 5 -X PUT "http://127.0.0.1:$U91PORT/api/ui/access" \
  -H "Authorization: Bearer $U91TOK" -H 'Content-Type: application/json' -d "$ref_body" >/dev/null
launch_ui "$SUITE/guard91.log"
g91pid="$(last_pid)"
if wait_ready "$g91pid" "http://127.0.0.1:$G91PORT" \
   && grep -q "WARNING: binding 0.0.0.0" "$SUITE/guard91.log"; then
  ok "a non-loopback bind saved by the card warns and allows on the next start (policy reacts)"
else
  bad "next start did not warn-and-allow the card-written non-loopback bind: $(sed -n '1,3p' "$SUITE/guard91.log" | tr '\n' ';')"
fi
ok_body='{"UI_ALLOW_INSECURE":"1"}'
ok_resp="$(curl -s --max-time 5 -X PUT "http://127.0.0.1:$U91PORT/api/ui/access" \
  -H "Authorization: Bearer $U91TOK" -H 'Content-Type: application/json' -d "$ok_body")"
if python3 -c 'import sys,json; d=json.load(sys.stdin); sys.exit(0 if d.get("ok") else 1)' <<<"$ok_resp"; then
  ok "saving the legacy UI_ALLOW_INSECURE knob through the card is still accepted"
else
  bad "legacy knob save through the card failed: $(head -c 200 <<<"$ok_resp")"
fi
rm -f "$U91CONF"

# --- signed-in sessions: the card's list names the live session
as_resp="$(curl -s --max-time 5 "http://127.0.0.1:$U91PORT/api/ui/auth-sessions" \
  -H "Authorization: Bearer $U91TOK")"
if python3 -c 'import sys,json
d=json.load(sys.stdin)
rows=d.get("sessions",[])
ok = (d.get("ok") and len(rows)>=1
      and any(r.get("this_session") for r in rows)
      and rows[0].get("user") and rows[0].get("issued_at") and rows[0].get("expires_at"))
sys.exit(0 if ok else 1)' <<<"$as_resp"; then
  ok "GET /api/ui/auth-sessions lists the live sessions and flags this one"
else
  bad "auth-sessions list missing or shape wrong: $(head -c 200 <<<"$as_resp")"
fi
if [[ "$(http_code GET "http://127.0.0.1:$U91PORT/api/ui/auth-sessions")" == "401" ]]; then
  ok "the sessions list is auth'd"
else
  bad "auth-sessions answered without a session"
fi

# ------------------------------------- start-up card on a terminal (LOCA-99)
# docs/PLAN-cli-ux-guidance.md §3.2–3.3 (frames 29–30): on a TERMINAL the
# start is the brand banner + the guidance card — the openable URL with its
# port, the sign-in model, how to stop — and the internal start-up detail
# moves behind --verbose. Piped output (the journal, a log file, these very
# logs) keeps today's lines byte-for-byte: the same launch, the same journal
# text (pinned by the greps above). `script` gives each launch a pty so the
# terminal side actually renders; ANSI is stripped before matching, and
# colour reaching the pty is asserted as-is. Fresh HOME per launch group so
# no ui.conf from an earlier case leaks into the resolved settings.
if command -v script >/dev/null 2>&1 && command -v setsid >/dev/null 2>&1; then
  PTY_HOME="$SUITE/home-pty"
  mkdir -p "$PTY_HOME/.config/agenty"
  strip_ansi() { sed -r 's/\x1b\[[0-9;]*[A-Za-z]//g' "$1"; }

  launch_ui_pty() { # $1 = log; $2 = env assignments (may be empty); $3 = ui flags (may be empty)
    local plog="$1" penvs="$2" pflags="$3"
    # setsid makes `timeout` the new session leader so the whole launch
    # (script → sh → agenty) dies together on the group kill below; the
    # timeout is the backstop if a kill ever misses.
    setsid timeout 25 script -qec \
      "env -i HOME='$PTY_HOME' PATH='$SUITE/bin:/usr/bin:/bin' SMOKE_SUDO_PW='$SMOKE_PW' $penvs '$SUITE/agenty' ui $pflags" \
      /dev/null >"$plog" 2>&1 &
    UI_PIDS+=($!)
    last_pid
  }
  kill_ui_pty() { kill -TERM -- "-$1" 2>/dev/null || true; }

  # The server can answer health before `script` has finished copying the
  # start-up card from the pty into the log (the two processes are async), so
  # grepping right after wait_ready can read a half-flushed — or empty — file.
  # Poll for the card's LAST line first; the greps then always see the whole
  # card. The marker is the last block the card prints (the --verbose hint, or
  # the detail itself under --verbose).
  wait_card() { # $1 = log; $2 = marker of the card's last line
    local i
    for i in $(seq 1 50); do
      grep -qF "$2" "$1" 2>/dev/null && return 0
      sleep 0.1
    done
    return 1
  }

  # (a) --local: the guidance card alone — banner, URL with port, sign-in,
  # stop, and the --verbose hint; no warning, no journal lines, no policy
  # names, and colour present (the gate's positive side).
  PORTA="$(free_port)"
  logA="$SUITE/tty-local.log"
  pidA="$(launch_ui_pty "$logA" "UI_PORT=$PORTA" "--local")"
  if wait_ready "$pidA" "http://127.0.0.1:$PORTA"; then
    wait_card "$logA" "run with --verbose"
    strip_ansi "$logA" > "$logA.clean"
    if grep -q "local agent framework" "$logA.clean" \
       && grep -q "agenty ui is up." "$logA.clean" \
       && grep -q "http://localhost:$PORTA" "$logA.clean" \
       && grep -q "Sign in with your machine account" "$logA.clean" \
       && grep -q "Press Ctrl-C to stop." "$logA.clean" \
       && grep -q "run with --verbose" "$logA.clean" \
       && ! grep -q "reachable from other machines" "$logA.clean" \
       && ! grep -q "LOCA" "$logA.clean" \
       && ! grep -q "listening on" "$logA.clean" \
       && ! grep -q "WARNING: binding" "$logA.clean"; then
      ok "terminal start (--local): banner, URL with port, sign-in, stop — no journal lines, no policy names"
    else
      bad "terminal start card wrong for --local: $(sed -n '1,12p' "$logA.clean" | tr '\n' ';')"
    fi
    if grep -q "$(printf '\033')\[" "$logA"; then
      ok "terminal start carries colour on a pty"
    else
      bad "terminal start carried no colour on a pty"
    fi
  else
    bad "--local pty launch did not become ready: $(sed -n '1,6p' "$logA" | tr '\n' ';')"
  fi
  kill_ui_pty "$pidA"

  # (b) the default network bind: the exposure warning joins the card — what
  # is exposed, whether it is encrypted, and the two commands that narrow it,
  # with no policy names and none of the journal's mechanism wording.
  PORTB="$(free_port)"
  logB="$SUITE/tty-network.log"
  pidB="$(launch_ui_pty "$logB" "UI_PORT=$PORTB" "")"
  if wait_ready "$pidB" "http://127.0.0.1:$PORTB"; then
    wait_card "$logB" "run with --verbose"
    strip_ansi "$logB" > "$logB.clean"
    if grep -q "reachable from other machines" "$logB.clean" \
       && grep -q "not encrypted" "$logB.clean" \
       && grep -q "port $PORTB" "$logB.clean" \
       && grep -q -e "--local" "$logB.clean" \
       && grep -q -e "--network" "$logB.clean" \
       && grep -q "http://localhost:$PORTB" "$logB.clean" \
       && ! grep -q "LOCA" "$logB.clean" \
       && ! grep -q "CLEARTXT" "$logB.clean" \
       && ! grep -q "WARNING: binding" "$logB.clean"; then
      ok "terminal start (network bind): exposure warning in plain words with the narrowing commands"
    else
      bad "terminal warning card wrong: $(sed -n '1,14p' "$logB.clean" | tr '\n' ';')"
    fi
  else
    bad "network-bind pty launch did not become ready: $(sed -n '1,6p' "$logB" | tr '\n' ';')"
  fi
  kill_ui_pty "$pidB"

  # (c) --verbose: the internal start-up detail surfaces on the terminal and
  # the hint gives way to the detail itself.
  PORTC="$(free_port)"
  logC="$SUITE/tty-verbose.log"
  pidC="$(launch_ui_pty "$logC" "UI_PORT=$PORTC" "--local --verbose")"
  if wait_ready "$pidC" "http://127.0.0.1:$PORTC"; then
    wait_card "$logC" "config dir"
    strip_ansi "$logC" > "$logC.clean"
    if grep -q "settings from" "$logC.clean" \
       && grep -q "session TTL" "$logC.clean" \
       && grep -q "config dir" "$logC.clean" \
       && ! grep -q "run with --verbose" "$logC.clean"; then
      ok "--verbose surfaces the start-up detail on the terminal (hint retires)"
    else
      bad "--verbose detail wrong: $(sed -n '1,14p' "$logC.clean" | tr '\n' ';')"
    fi
  else
    bad "--verbose pty launch did not become ready: $(sed -n '1,6p' "$logC" | tr '\n' ';')"
  fi
  kill_ui_pty "$pidC"
else
  skip "terminal start-up card (pty)" "script/setsid not available"
fi

# ================================================ LOCA-132 (doop frames 43-46)
# The Sessions screen's chat-style transcript UI: the stream renders the
# reader's event kinds (operator / assistant / tool_use / tool_result /
# system), polls the transcript route on the app's ~2 s rhythm with cursor
# echo and id dedup, yields auto-scroll the moment the operator scrolls up
# (jump-to-latest resumes following), keeps the raw pane tail one toggle
# away, and degrades honestly on a capability gap (frame 46: gap banner +
# pane tail, toggle unavailable). The composer posts to the message route
# (LOCA-131) and shows the inbox's queued/delivered stamps. These checks
# pin the wiring and the structure the screen ships with — the same
# grep-structure idiom LOCA-90's wiring check uses, on the repo files (the
# served assets are embedded copies of them).
TXJS="$ROOT/go/cmd/agenty/webui/app.js"
TXCSS="$ROOT/go/cmd/agenty/webui/app.css"
if ! [[ -f "$TXJS" && -f "$TXCSS" ]]; then
  bad "LOCA-132 webui files missing"
else
  # (1) the stream and the composer ride the two LOCA-131 routes on a fixed
  #     ~2 s tick — the plan's polling rhythm, not a one-shot render.
  if grep -qF '/api/ui/transcript/' "$TXJS" \
     && grep -qF '/api/ui/message/' "$TXJS" \
     && grep -qF 'TRANSCRIPT_POLL_MS' "$TXJS"; then
    ok "the transcript stream and composer poll the LOCA-131 routes on a fixed tick"
  else
    bad "transcript/message route wiring or the poll tick missing from app.js"
  fi

  # (2) every event kind of the reader's model renders in its own face:
  #     operator turns as accent cards, assistant text as the stream, tool
  #     uses as chips, tool results flip a chip, system notices as banners.
  tx_kinds_fail=""
  for k in operator assistant tool_use tool_result system; do
    grep -qF "ev.kind === '$k'" "$TXJS" || tx_kinds_fail="$tx_kinds_fail $k"
  done
  if [[ -z "$tx_kinds_fail" ]]; then
    ok "the stream renders every transcript event kind in its own face"
  else
    bad "transcript kind dispatch missing:$tx_kinds_fail"
  fi

  # (3) follow/auto-scroll yields on operator scroll-up and a
  #     jump-to-latest control resumes following (frame 43).
  if grep -qF 'txFollow' "$TXJS" && grep -qF 'tx-jump' "$TXJS" \
     && grep -qF 'scrollTop' "$TXJS"; then
    ok "auto-scroll yields on scroll-up and jump-to-latest resumes following"
  else
    bad "follow / scroll-yield / jump-to-latest wiring missing from app.js"
  fi

  # (4) live polling without duplicate events: a per-screen seen set keyed
  #     on the stable event id (a resync after a server restart re-serves
  #     the same ids — the set is what keeps them out of the stream).
  if grep -qF 'txSeen' "$TXJS" && grep -qF '.add(ev.id)' "$TXJS"; then
    ok "the stream dedupes events by stable id across polls"
  else
    bad "event dedup by id missing from app.js"
  fi

  # (5) the raw terminal stays one toggle away, and a capability gap is a
  #     first-class view (frame 46): banner + pane tail, toggle unavailable.
  #    and the raw view keeps its way back (a toggle that only exists in the
  #    hidden transcript card would trap the operator reading the tail).
  if grep -qF 'Raw terminal' "$TXJS" && grep -qF 'tx-raw' "$TXJS" \
     && grep -qF 'tx-raw-back' "$TXJS" \
     && grep -qF 'capability gap' "$TXJS" \
     && grep -qF 'no-conv-files' "$TXJS"; then
    ok "raw-terminal toggle, its way back and the gap fallback view ship"
  else
    bad "raw-terminal toggle, back toggle or gap fallback missing from app.js"
  fi

  # (6) the composer is live, not a dead box: it posts to the message
  #     route and shows the inbox's queued/delivered stamps (frame 44).
  if grep -qF 'tx-composer' "$TXJS" && grep -qF 'tx-send' "$TXJS" \
     && grep -qF 'tx-queue' "$TXJS"; then
    ok "the composer posts to the message route and shows inbox stamps"
  else
    bad "composer send/queue wiring missing from app.js"
  fi

  # (7) the stream's faces exist in the stylesheet, and the phone layout
  #     pins the composer at the viewport bottom (frame 45, LOCA-122 pattern).
  tx_css_fail=""
  for c in tx-stream tx-chip tx-banner tx-gap tx-composer; do
    grep -qF "$c" "$TXCSS" || tx_css_fail="$tx_css_fail $c"
  done
  if [[ -z "$tx_css_fail" ]] && grep -qF 'position: sticky' "$TXCSS"; then
    ok "the transcript faces are styled and the phone composer is pinned"
  else
    bad "transcript stylesheet missing:$tx_css_fail"
  fi

  # (8) a page reload must not blank the conversation: the reader's cursor is
  #     server-side state and `since` is advisory (LOCA-131), so a reloaded tab
  #     would otherwise watch an empty stream while the conversation lives on.
  #     The screen keeps its last-seen events in a per-tab session cache and
  #     replays them on first fill; the live poll only adds what is new.
  if grep -qF 'sessionStorage' "$TXJS" \
     && grep -qF 'txCacheSave' "$TXJS" \
     && grep -qF 'txCacheLoad' "$TXJS"; then
    ok "a page reload replays the cached transcript instead of blanking"
  else
    bad "reload replay (session cache) missing from app.js"
  fi
fi

# ===================== LOCA-139 background mode (-d / stop) =====================
# `agenty ui -d` starts the server as a detached child of the binary — the
# ssh-safe shape the task names: the session survives the terminal, leaves a
# pid record and a journal under ~/.local/state/agenty/ui/ (here: the sandbox
# HOME), and the launcher confirms only once the port really answers.
# Starting again while one runs is a NO-OP that confirms the running session;
# `agenty ui stop` stops it or reports that none is running — and only ever
# signals a process carrying the background marker, so a pid the kernel
# reused is never killed. The foreground path registers no record.

BG_IN="$HOME_DIR/.local/state/agenty/ui"
bg_ui() { # $1 = port, rest = ui args — sandbox env, UI_BIND loopback
  local port="$1"; shift
  env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
    UI_BIND=127.0.0.1 UI_PORT="$port" "$SUITE/agenty" ui "$@"
}
bg_health() { # $1 = port → the health code ("" / 000 when nothing answers)
  curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$1/api/health" 2>/dev/null
}

# A pid that is provably dead: above the kernel's pid_max (never assigned),
# re-checked through /proc so an exotic kernel still yields a dead candidate.
DEADPID=$(( $(cat /proc/sys/kernel/pid_max 2>/dev/null || echo 4194304) + 1000 ))
while [[ -d "/proc/$DEADPID" ]]; do DEADPID=$((DEADPID + 1)); done

# (1) -d starts the session in the background and confirms it: the pid
#     record carries the background marker, the port answers, and the
#     launcher's confirmation names the session and its log.
BGPORT="$(free_port)"
bg_out="$(bg_ui "$BGPORT" -d 2>&1)"; bg_rc=$?
bgpid=""; [[ -f "$BG_IN/ui.pid" ]] && bgpid="$(cat "$BG_IN/ui.pid")"
if [[ $bg_rc -eq 0 && -n "$bgpid" ]] \
   && kill -0 "$bgpid" 2>/dev/null \
   && tr '\0' ' ' < "/proc/$bgpid/cmdline" 2>/dev/null | grep -q -- "--__serve-bg" \
   && [[ "$(bg_health "$BGPORT")" == "200" ]] \
   && grep -q "started in background" <<<"$bg_out" \
   && grep -q "ui.log" <<<"$bg_out"; then
  ok "agenty ui -d starts a detached session — marked pid record, health answers, launcher confirms"
else
  bad "-d start wrong (rc=$bg_rc pid='$bgpid' out=$(head -c 200 <<<"$bg_out"))"
fi
if grep -q "listening on 127.0.0.1:$BGPORT" "$BG_IN/ui.log" 2>/dev/null; then
  ok "the background session journals its start-up to ui.log"
else
  bad "no start-up line in ui.log: $(sed -n '1,3p' "$BG_IN/ui.log" 2>/dev/null | tr '\n' ';')"
fi

# (2) starting again while one runs is the no-op: it confirms the running
#     session (same pid) and starts nothing.
bg_out2="$(bg_ui "$BGPORT" -d 2>&1)"; bg_rc2=$?
bgpid2="$(cat "$BG_IN/ui.pid" 2>/dev/null)"
if [[ $bg_rc2 -eq 0 ]] && grep -q "already running" <<<"$bg_out2" \
   && grep -q "localhost:$BGPORT" <<<"$bg_out2" \
   && grep -q "agenty ui stop" <<<"$bg_out2" \
   && [[ "$bgpid2" == "$bgpid" ]] \
   && [[ "$(bg_health "$BGPORT")" == "200" ]]; then
  ok "starting again while one runs is a no-op that confirms the running session"
else
  bad "second -d not a clean no-op (rc=$bg_rc2, pid $bgpid -> $bgpid2): $(head -c 200 <<<"$bg_out2")"
fi

# (3) stop: the session dies, the record goes, the port frees and the stop
#     is journaled.
bg_out3="$(bg_ui "$BGPORT" stop 2>&1)"; bg_rc3=$?
if [[ $bg_rc3 -eq 0 ]] && grep -q "stopped" <<<"$bg_out3" \
   && ! kill -0 "$bgpid" 2>/dev/null \
   && [[ ! -e "$BG_IN/ui.pid" ]] \
   && [[ "$(bg_health "$BGPORT")" != "200" ]] \
   && grep -q "agenty ui stopped" "$BG_IN/ui.log" 2>/dev/null; then
  ok "agenty ui stop stops the session — process gone, record gone, port free, stop journaled"
else
  bad "stop wrong (rc=$bg_rc3, pid alive=$(kill -0 "$bgpid" 2>/dev/null && echo yes || echo no)): $(head -c 200 <<<"$bg_out3")"
fi

# (4) stop with no session reports it cleanly (exit 0 — a report, not a failure).
bg_out4="$(bg_ui "$BGPORT" stop 2>&1)"; bg_rc4=$?
if [[ $bg_rc4 -eq 0 ]] && grep -q "no running session" <<<"$bg_out4"; then
  ok "stop with no session reports it cleanly"
else
  bad "stop with no session wrong (rc=$bg_rc4): $(head -c 160 <<<"$bg_out4")"
fi

# (5) a stale record (dead pid) never reads as a session — and is cleaned up.
echo "$DEADPID" > "$BG_IN/ui.pid"
bg_out5="$(bg_ui "$BGPORT" stop 2>&1)"; bg_rc5=$?
if [[ $bg_rc5 -eq 0 ]] && grep -q "no running session" <<<"$bg_out5" \
   && [[ ! -e "$BG_IN/ui.pid" ]]; then
  ok "a stale pid record never reads as a session and is cleaned up"
else
  bad "stale record handling wrong (rc=$bg_rc5, files: $(ls "$BG_IN" 2>/dev/null | tr '\n' ' ')): $(head -c 160 <<<"$bg_out5")"
fi

# (6) the identity gate: a LIVE pid that is not a ui session (here: a sleep
#     standing in for a kernel-reused pid) is never signalled — stop reports
#     no session and leaves the foreign process alone.
sleep 30 & foreignpid=$!
echo "$foreignpid" > "$BG_IN/ui.pid"
bg_out6="$(bg_ui "$BGPORT" stop 2>&1)"; bg_rc6=$?
if [[ $bg_rc6 -eq 0 ]] && grep -q "no running session" <<<"$bg_out6" \
   && kill -0 "$foreignpid" 2>/dev/null && [[ ! -e "$BG_IN/ui.pid" ]]; then
  ok "a reused pid is never signalled — stop reports no session and leaves the foreign process alive"
else
  bad "identity gate wrong (rc=$bg_rc6, foreign alive=$(kill -0 "$foreignpid" 2>/dev/null && echo yes || echo no))"
fi
kill "$foreignpid" 2>/dev/null; wait "$foreignpid" 2>/dev/null

# (7) -d over a stale record starts fresh — the record self-heals.
echo "$DEADPID" > "$BG_IN/ui.pid"
bg_out7="$(bg_ui "$BGPORT" -d 2>&1)"; bg_rc7=$?
bgpid7="$(cat "$BG_IN/ui.pid" 2>/dev/null)"
if [[ $bg_rc7 -eq 0 && -n "$bgpid7" && "$bgpid7" != "$DEADPID" ]] \
   && kill -0 "$bgpid7" 2>/dev/null && [[ "$(bg_health "$BGPORT")" == "200" ]]; then
  ok "-d starts fresh over a stale record (the record self-heals)"
else
  bad "-d over a stale record wrong (rc=$bg_rc7): $(head -c 160 <<<"$bg_out7")"
fi
bg_ui "$BGPORT" stop >/dev/null 2>&1

# (8) a port already held is refused up front, naming the port — never a
#     spawn that would die on the bind and never a false success.
HOLDPORT="$(free_port)"
python3 -c 'import socket,sys,time
s=socket.socket()
s.bind(("127.0.0.1",int(sys.argv[1])))
s.listen(1)
time.sleep(20)' "$HOLDPORT" &
holderpid=$!
sleep 0.3
bg_out8="$(bg_ui "$HOLDPORT" -d 2>&1)"; bg_rc8=$?
if [[ $bg_rc8 -ne 0 ]] && grep -q "already in use" <<<"$bg_out8" \
   && [[ ! -e "$BG_IN/ui.pid" ]]; then
  ok "a held port is refused up front, naming the port — nothing spawns"
else
  bad "held-port refusal wrong (rc=$bg_rc8): $(head -c 200 <<<"$bg_out8")"
fi
kill "$holderpid" 2>/dev/null; wait "$holderpid" 2>/dev/null

# (9) the foreground path registers no record — Ctrl-C stays its shape.
FGPORT="$(free_port)"
rm -f "$BG_IN/ui.pid"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_BIND=127.0.0.1 UI_PORT="$FGPORT" "$SUITE/agenty" ui > "$SUITE/fg139.log" 2>&1 &
fgpid=$!; UI_PIDS+=("$fgpid")
if wait_ready "$fgpid" "http://127.0.0.1:$FGPORT" && [[ ! -e "$BG_IN/ui.pid" ]]; then
  ok "a foreground run registers no background record"
else
  bad "foreground run left a record or failed to start: $(ls "$BG_IN" 2>/dev/null | tr '\n' ' ')"
fi

# (10) the terminal side: the confirmation is the start-up card in the
#      background's shape — banner, the running line with the pid, the URL,
#      the stop command and the log path. The launcher runs under a pty via
#      script; the child is detached from the pty's session and survives its
#      exit (the card's session is the one `stop` then finds).
if command -v script >/dev/null 2>&1 && command -v setsid >/dev/null 2>&1; then
  PORTD="$(free_port)"
  logD="$SUITE/bg-pty.log"
  setsid timeout 25 script -qec \
    "env -i HOME='$HOME_DIR' PATH='$SUITE/bin:/usr/bin:/bin' SMOKE_SUDO_PW='$SMOKE_PW' UI_BIND=127.0.0.1 UI_PORT=$PORTD '$SUITE/agenty' ui -d --local" \
    /dev/null >"$logD" 2>&1
  strip_ansi "$logD" > "$logD.clean"
  if grep -q "local agent framework" "$logD.clean" \
     && grep -q "running in the background (pid" "$logD.clean" \
     && grep -q "http://localhost:$PORTD" "$logD.clean" \
     && grep -q "Sign in with your machine account" "$logD.clean" \
     && grep -q "agenty ui stop" "$logD.clean" \
     && grep -q "ui.log" "$logD.clean" \
     && ! grep -q "LOCA" "$logD.clean"; then
    ok "terminal -d: the confirmation is the background start-up card (pid, url, stop, log)"
  else
    bad "terminal -d card wrong: $(sed -n '1,12p' "$logD.clean" | tr '\n' ';')"
  fi
  if bg_ui "$PORTD" stop >/dev/null 2>&1 && [[ ! -e "$BG_IN/ui.pid" ]]; then
    ok "the background session announced by the card stops cleanly"
  else
    bad "the pty-launched session did not stop"
  fi
else
  skip "script/setsid missing — background terminal-card checks not run"
fi

# ------------------------------------------------- LOCA-182: the Builder section
# The web UI's Builder section: the nav item, the /ui/builder route, the
# embedded editor document and its two assets, and the flows API the list
# and the editor ride — the same routes the standalone builder face serves,
# now behind this sign-in. The flow scopes and the compile target are
# sandboxed (builder.sh's pattern) so nothing here touches the real catalog.
B182PORT="$(free_port)"
FLOWS182_PROJ="$SUITE/flows-182-proj"
FLOWS182_GLOBAL="$SUITE/flows-182-global"
WF182="$SUITE/workflows-182"
mkdir -p "$FLOWS182_PROJ" "$FLOWS182_GLOBAL" "$WF182"
launch_ui "$SUITE/builder182.log" UI_BIND=127.0.0.1 UI_PORT="$B182PORT" UI_ALLOW_INSECURE=1 \
  AGENTY_FLOWS_DIR="$FLOWS182_PROJ" AGENTY_FLOWS_GLOBAL_DIR="$FLOWS182_GLOBAL" \
  AGENTY_WORKFLOWS_DIR="$WF182"
b182pid="$(last_pid)"
if ! wait_ready "$b182pid" "http://127.0.0.1:$B182PORT"; then
  bad "LOCA-182 ui launch did not become ready: $(sed -n '1,4p' "$SUITE/builder182.log" | tr '\n' ';')"
fi
B182="http://127.0.0.1:$B182PORT"

login182_resp="$(curl -s --max-time 5 -X POST "$B182/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
TOKEN182="$(printf '%s' "$login182_resp" | grep -o '"token":"[^"]*"' | head -1 | cut -d'"' -f4)"
AUTH182="Authorization: Bearer $TOKEN182"
if [[ -z "$TOKEN182" ]]; then
  bad "LOCA-182 section could not log in: $(printf '%s' "$login182_resp" | head -c 160)"
fi

# (1) the route and the nav item: /ui/builder serves the shell marked
#     data-screen="builder", and the served document carries the Builder nav
#     entry (the Configure group, next to Workflows/Skills).
code="$(http_code GET "$B182/ui/builder")"
body="$(curl -s --max-time 5 "$B182/ui/builder")"
# The visible label rides its own line under the glyph (the nav items' shape):
# pin it as the label line inside the builder entry, not as an inline string.
navlabel182="$(printf '%s' "$body" | grep -A2 'data-nav="builder"' \
  | grep -cE '^[[:space:]]*Builder[[:space:]]*$')"
if [[ "$code" == "200" && "$body" == *"data-screen=\"builder\""* \
   && "$body" == *'data-nav="builder"'* && "$navlabel182" -ge 1 ]]; then
  ok "GET /ui/builder serves the marked shell with the Builder nav item"
else
  bad "/ui/builder or its nav item missing (code=$code)"
fi

# The nav highlight is CSS keyed on body[data-screen] (the LOCA-43 lesson):
# a nav item without its highlight row never lights up.
css182="$(curl -s --max-time 5 "$B182/ui/app.css")"
if [[ "$css182" == *'body[data-screen="builder"] .nav-item[data-nav="builder"]'* ]]; then
  ok "the nav active-state CSS highlights the builder screen"
else
  bad "the nav active-state CSS misses the builder screen"
fi

# (2) the embedded editor: the document and its two assets serve from the
#     ui face at the paths the document itself references — the same embedded
#     assets the standalone face serves, unchanged.
body="$(curl -s --max-time 5 "$B182/builder/")"
if [[ "$(http_code GET "$B182/builder/")" == "200" && "$body" == *"data-editor=\"1\""* ]]; then
  ok "GET /builder/ serves the embedded editor document"
else
  bad "/builder/ did not serve the editor document"
fi
css182b="$(curl -s --max-time 5 "$B182/builder/app.css")"
js182="$(curl -s --max-time 5 "$B182/builder/app.js")"
if [[ "$(http_code GET "$B182/builder/app.css")" == "200" && -n "$css182b" \
   && "$(http_code GET "$B182/builder/app.js")" == "200" && "$js182" == *'/api/flows'* ]]; then
  ok "the editor's two assets serve from the ui face"
else
  bad "editor assets not served from the ui face"
fi

# (3) the flows API is behind the sign-in like every other panel route.
code="$(http_code GET "$B182/api/flows")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/flows gets 401" \
                       || bad "unauthenticated GET /api/flows returned $code (want 401)"
code="$(http_code POST "$B182/api/flows" -H 'Content-Type: application/json' \
  --data '{"name":"should-not-exist"}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/flows gets 401" \
                       || bad "unauthenticated POST /api/flows returned $code (want 401)"

# (4) the authenticated round trip: create → list → get → validate →
#     compile → delete, on sandboxed scopes.
code="$(http_code POST "$B182/api/flows" -H "$AUTH182" -H 'Content-Type: application/json' \
  --data '{"name":"smoke-flow","scope":"project"}')"
[[ "$code" == "201" ]] && ok "POST /api/flows creates the starter skeleton (201)" \
                       || bad "POST /api/flows returned $code (want 201)"
[[ -f "$FLOWS182_PROJ/smoke-flow.json" ]] \
  && ok "the new flow file landed in the project scope" \
  || bad "no smoke-flow.json in the project scope"

list182="$(curl -s --max-time 5 -H "$AUTH182" "$B182/api/flows")"
if printf '%s' "$list182" | grep -q '"name":"smoke-flow"' \
   && printf '%s' "$list182" | grep -q '"scope":"project"' \
   && printf '%s' "$list182" | grep -q '"blocks":2'; then
  ok "GET /api/flows lists the flow with its block summary"
else
  bad "list response incomplete: $(printf '%s' "$list182" | head -c 200)"
fi

get182="$(curl -s --max-time 5 -H "$AUTH182" "$B182/api/flows/smoke-flow")"
if printf '%s' "$get182" | grep -q '"flow"' && printf '%s' "$get182" | grep -q '"scope":"project"'; then
  ok "GET /api/flows/<name> returns the flow in full"
else
  bad "flow get response incomplete: $(printf '%s' "$get182" | head -c 200)"
fi

val182="$(curl -s --max-time 5 -X POST -H "$AUTH182" -H 'Content-Type: application/json' \
  --data '{}' "$B182/api/flows/smoke-flow/validate")"
if printf '%s' "$val182" | grep -q '"clean":true'; then
  ok "the starter skeleton validates clean"
else
  bad "validate response wrong: $(printf '%s' "$val182" | head -c 200)"
fi

comp182="$(curl -s --max-time 5 -X POST -H "$AUTH182" -H 'Content-Type: application/json' \
  --data '{}' "$B182/api/flows/smoke-flow/compile")"
comp_path="$(printf '%s' "$comp182" | grep -o '"path":"[^"]*"' | head -1 | cut -d'"' -f4)"
if printf '%s' "$comp182" | grep -q '"text"' && [[ -n "$comp_path" && -f "$comp_path" ]]; then
  ok "compile writes the workflow and returns its text and path"
else
  bad "compile response wrong: $(printf '%s' "$comp182" | head -c 200)"
fi

# PUT takes the flow DOCUMENT as the body — the file on disk is exactly that
# (flowsNew wrote it), so the save path round-trips through it.
doc_body="$(cat "$FLOWS182_PROJ/smoke-flow.json")"
code="$(http_code PUT "$B182/api/flows/smoke-flow?scope=project" -H "$AUTH182" \
  -H 'Content-Type: application/json' --data "$doc_body")"
[[ "$code" == "200" ]] && ok "PUT /api/flows/<name> saves the document" \
                       || bad "PUT /api/flows returned $code (want 200)"

code="$(http_code DELETE "$B182/api/flows/smoke-flow?scope=project" -H "$AUTH182")"
[[ "$code" == "200" ]] && ok "DELETE /api/flows/<name> removes the flow" \
                       || bad "DELETE /api/flows returned $code (want 200)"
[[ ! -f "$FLOWS182_PROJ/smoke-flow.json" ]] \
  && ok "the deleted flow's file is gone" \
  || bad "smoke-flow.json survived the delete"

# ------------------------------------------------- LOCA-251: the audit screen
# The ui face's half of the audit screen (doop frames 57-59): the Monitor
# group's entry between Watcher and Activity carrying the unseen-findings
# badge, the route behind this sign-in, and the audit API answering on the ui
# server the way every other panel route it carries does (LOCA-91). The store
# is a fixture in this throwaway HOME; AGENTY_AUDIT_REPO points at a path that
# does not exist, so nothing here can reach a real tree even by accident.
# The panel face's own round trips (apply, dismiss, the conf writer) are
# pinned in tests/panel.sh — this section pins the ui face's contract.
A251PORT="$(free_port)"
AU251_STORE="$HOME_DIR/.local/state/agenty/audit"
mkdir -p "$AU251_STORE"
printf '{"id":"ui-a1","scan_id":"scan-ui251","ts":"2026-12-29T09:00:00Z","area":"config","severity":"error","title":"endpoint default model is gone","detail":"fixture","action":{"text":"fixture","patch":""},"status":"new"}\n{"id":"ui-a2","scan_id":"scan-ui251","ts":"2026-12-29T08:00:00Z","area":"repo","severity":"info","title":"working tree carries edits","detail":"fixture","action":{"text":"fixture","patch":""},"status":"dismissed"}\n' \
  > "$AU251_STORE/findings.jsonl"
launch_ui "$SUITE/audit251.log" UI_BIND=127.0.0.1 UI_PORT="$A251PORT" UI_ALLOW_INSECURE=1 \
  AGENTY_AUDIT_REPO="$SUITE/no-such-repo-251"
a251pid="$(last_pid)"
if ! wait_ready "$a251pid" "http://127.0.0.1:$A251PORT"; then
  bad "LOCA-251 ui launch did not become ready: $(sed -n '1,4p' "$SUITE/audit251.log" | tr '\n' ';')"
fi
A251="http://127.0.0.1:$A251PORT"
a251_login="$(curl -s --max-time 5 -X POST "$A251/api/login" -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
A251_TOKEN="$(printf '%s' "$a251_login" | grep -o '"token":"[^"]*"' | head -1 | cut -d'"' -f4)"
A251_AUTH="Authorization: Bearer $A251_TOKEN"
if [[ -z "$A251_TOKEN" ]]; then
  bad "LOCA-251 section could not log in: $(printf '%s' "$a251_login" | head -c 160)"
fi

# (1) the nav entry: the Monitor group's Audit, between Watcher and Activity,
#     with the badge span — on BOTH faces (the shell carries two navs and the
#     face decides which one shows)
a251_shell="$(curl -s --max-time 5 "$A251/ui/audit")"
# The frame's sidebar is flat (Dashboard, Sessions, Watcher, Audit, Activity,
# Settings); the live ui nav groups it, and the Operate group holds Watcher
# (the daemon screen since LOCA-94) and Activity around the new entry.
a251_watch_line="$(grep -n 'data-nav="daemon"' <<<"$a251_shell" | head -1 | cut -d: -f1)"
a251_audit_line="$(grep -n 'data-nav="audit"' <<<"$a251_shell" | head -1 | cut -d: -f1)"
a251_act_line="$(grep -n 'data-nav="activity"' <<<"$a251_shell" | head -1 | cut -d: -f1)"
if [[ -n "$a251_watch_line" && -n "$a251_audit_line" && -n "$a251_act_line" \
      && "$a251_watch_line" -lt "$a251_audit_line" && "$a251_audit_line" -lt "$a251_act_line" ]]; then
  ok "the Audit nav entry sits between Watcher and Activity (frame 57's order)"
else
  bad "the Audit nav entry is missing or out of order (watcher=$a251_watch_line audit=$a251_audit_line activity=$a251_act_line)"
fi
# The shell is face-conditional ({{if eq .Face "ui"}}), so the document this
# server sends carries ONE nav — and its Audit entry carries the badge. The
# panel face's own copy is pinned in tests/panel.sh.
if grep -q 'data-nav="audit"' <<<"$a251_shell" \
   && grep -q 'data-audit-badge' <<<"$a251_shell"; then
  ok "the ui face's Audit entry carries the unseen-findings badge span"
else
  bad "the ui face's Audit entry or its badge span is missing"
fi
a251_css="$(curl -s --max-time 5 "$A251/ui/app.css")"
a251_navpat="body\\[data-screen=\"audit\"\\][[:space:]]+\\.nav-item\\[data-nav=\"audit\"\\]"
if [[ "$a251_css" =~ $a251_navpat ]]; then
  ok "the nav active-state CSS highlights the audit screen"
else
  bad "the nav active-state CSS misses the audit screen"
fi

# (2) the API rides the ui sign-in: refused without it, answering with it —
#     and the list carries the fixture store with the count the badge reads
a251_gate_fail=""
for route in /api/audit/findings /api/audit/scan /api/config/audit; do
  [[ "$(http_code GET "$A251$route")" == "401" ]] || a251_gate_fail="$a251_gate_fail $route"
done
if [[ -z "$a251_gate_fail" ]]; then
  ok "the audit API is auth'd on the ui server (401 without a session)"
else
  bad "audit API answered without a session:$a251_gate_fail"
fi
a251_list="$(curl -s --max-time 5 -H "$A251_AUTH" "$A251/api/audit/findings")"
a251_list_err="$(printf '%s' "$a251_list" | python3 -c '
import sys, json
d = json.load(sys.stdin)
ids = [f["id"] for f in d["findings"]]
assert d["ok"] is True, d
assert ids == ["ui-a1","ui-a2"], ids
assert d["unseen"] == 1, d["unseen"]
assert d["counts"]["error"] == 1 and d["counts"]["info"] == 1, d["counts"]
assert d["last_scan"] is None, d["last_scan"]
' 2>&1)"
if [[ -z "$a251_list_err" ]]; then
  ok "GET /api/audit/findings answers on the ui server with the fixture store"
else
  bad "ui findings list wrong: $a251_list_err | $(printf '%s' "$a251_list" | head -c 200)"
fi
a251_conf="$(curl -s --max-time 5 -H "$A251_AUTH" "$A251/api/config/audit")"
a251_conf_err="$(printf '%s' "$a251_conf" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
for k in ("AUDIT_ON_CALENDAR","AUDIT_IDLE_SAMPLES","AUDIT_RETRY_MIN","AUDIT_RETRY_WINDOW_MIN"):
    assert k in d["keys"], "%s missing: %s" % (k, sorted(d["keys"]))
assert d["status"]["cadence"]["value"] == "*-*-* 04:00:00", d["status"]["cadence"]
' 2>&1)"
if [[ -z "$a251_conf_err" ]]; then
  ok "GET /api/config/audit reports the four knobs and the cadence on an unseeded machine"
else
  bad "ui audit config wrong: $a251_conf_err | $(printf '%s' "$a251_conf" | head -c 200)"
fi

# (3) the screen ships in the served app: the renderer, the badge fill and
#     the detail/schedule views the frames design
a251_js="$(curl -s --max-time 5 "$A251/ui/app.js")"
if [[ "$a251_js" == *"renderAudit"* && "$a251_js" == *"auditBadge"* \
      && "$a251_js" == *"renderAuditSchedule"* && "$a251_js" == *"data-audit-badge"* ]]; then
  ok "the served app carries the audit renderer, the schedule view and the badge fill"
else
  bad "served app.js missing the audit renderer, schedule view or badge fill"
fi

# ------------------------------------------------------------- hygiene
leak=""
for secret in "$SMOKE_PW" "$WRONG_PW"; do
  if grep -rqF "$secret" "$SUITE"/*.log "$BG_IN/ui.log" 2>/dev/null; then
    leak="$leak $secret"
  fi
done
if [[ -z "$leak" ]]; then
  ok "no password value appears in any ui log"
else
  bad "secret material leaked into logs:$leak"
fi

if grep -q 'listening on' "$SUITE/loop.log" 2>/dev/null; then
  ok "startup line logged (port/bind)"
else
  bad "no startup line in loop.log"
fi

result
[[ $FAIL -eq 0 ]] || exit 1
exit 0