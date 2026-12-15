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
if [[ $help_rc -eq 0 ]] \
   && grep -q "UI_BIND" <<<"$help_out" && grep -q "UI_PORT" <<<"$help_out" \
   && grep -q "UI_SESSION_MINUTES" <<<"$help_out" \
   && grep -q "UI_TLS_CERT" <<<"$help_out" && grep -q "UI_TLS_KEY" <<<"$help_out" \
   && grep -q "UI_ALLOW_INSECURE" <<<"$help_out" \
   && grep -q "0.0.0.0" <<<"$help_out" && grep -q "8421" <<<"$help_out"; then
  ok "agenty ui --help documents bind, port, TLS and the knobs"
else
  bad "agenty ui --help does not document every knob (rc=$help_rc)"
fi

err_out="$("$SUITE/agenty" ui --bogus 2>&1)"
err_rc=$?
if [[ $err_rc -ne 0 && "$err_out" == *"agenty ui"* ]]; then
  ok "unknown option refused by the ui subcommand (no wrapper fall-through)"
else
  bad "unknown option not refused cleanly (rc=$err_rc): $(head -c 160 <<<"$err_out")"
fi

# ------------------------------------------------------- bind guard (refuse)
# The default bind is 0.0.0.0 — non-loopback. Without a TLS pair or the
# opt-in the server must refuse BEFORE binding, exit 1, and name both escape
# knobs in the message (LOCA-87 acceptance: fail closed, LOCA-32 precedent).
GPORT="$(free_port)"
glog="$SUITE/guard-refuse.log"
timeout 10 env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" SMOKE_SUDO_PW="$SMOKE_PW" \
  UI_PORT="$GPORT" UI_BIND=0.0.0.0 \
  "$SUITE/agenty" ui > "$glog" 2>&1
grc=$?
if [[ $grc -eq 1 ]] && grep -q "UI_TLS_CERT" "$glog" && grep -q "UI_TLS_KEY" "$glog" \
   && grep -q "UI_ALLOW_INSECURE" "$glog"; then
  ok "non-loopback bind without TLS or the opt-in refuses, naming both knobs"
else
  bad "bind-guard refusal wrong (rc=$grc): $(sed -n '1,3p' "$glog" | tr '\n' ';')"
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

# ------------------------------------- bind guard: opt-in starts + warns
OPORT="$(free_port)"
launch_ui "$SUITE/optin.log" UI_BIND=0.0.0.0 UI_PORT="$OPORT" UI_ALLOW_INSECURE=1
opid="$(last_pid)"
if wait_ready "$opid" "http://127.0.0.1:$OPORT"; then
  ok "UI_ALLOW_INSECURE=1 starts a non-loopback bind"
else
  bad "opt-in launch did not become ready: $(sed -n '1,4p' "$SUITE/optin.log" | tr '\n' ';')"
fi
# The warning names the CONFIGURED bind; the startup line reports the actual
# listener address, which on a dual-stack kernel is [::] for a 0.0.0.0 ask
# (Go's net.Listen maps the IPv4 wildcard onto the IPv6 any-address — IPv4
# clients still connect, which the health probe above proves).
if grep -q "WARNING: binding 0.0.0.0" "$SUITE/optin.log" && grep -q ":$OPORT" "$SUITE/optin.log"; then
  ok "non-loopback start logs the loud warning and reports the listen address"
else
  bad "no loud warning / listen address in optin.log: $(sed -n '1,4p' "$SUITE/optin.log" | tr '\n' ';')"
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

# A file-only opt-in satisfies the guard for a non-loopback bind (the knob
# is a ui.conf knob, not just an environment variable).
FPORT="$(free_port)"
cat > "$CONF_DIR/ui.conf" <<CONF
UI_PORT=$FPORT
UI_ALLOW_INSECURE=1
CONF
launch_ui "$SUITE/fileoptin.log" UI_BIND=0.0.0.0
fpid="$(last_pid)"
if wait_ready "$fpid" "http://127.0.0.1:$FPORT"; then
  ok "UI_ALLOW_INSECURE=1 in ui.conf satisfies the bind guard"
else
  bad "file-based opt-in launch failed: $(sed -n '1,4p' "$SUITE/fileoptin.log" | tr '\n' ';')"
fi
if grep -q "WARNING" "$SUITE/fileoptin.log"; then
  ok "file-based opt-in still logs the loud warning"
else
  bad "no warning logged for the file-based opt-in start"
fi
rm -f "$CONF_DIR/ui.conf"

# ------------------------------------------------------------- hygiene
leak=""
for secret in "$SMOKE_PW" "$WRONG_PW"; do
  if grep -rqF "$secret" "$SUITE"/*.log 2>/dev/null; then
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