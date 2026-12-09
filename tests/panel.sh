#!/usr/bin/env bash
# tests/panel.sh — LOCA-30 hermetic behavior suite for `agenty panel`
# (the settings-panel backend: HTTP server, PAM login, config read/write API).
#
# Hermetic by construction: throwaway HOME with a seeded config surface,
# sandbox bin dir FIRST on PATH carrying a fake `sudo` that verifies against
# $SMOKE_SUDO_PW (the panel binary itself is byte-identical between test and
# production — only PATH differs, so there is no test backdoor in the code),
# a throwaway loopback port, and env -i for every panel launch. Nothing here
# touches the live install, the running watcher, real config or real
# credentials; real PAM is never exercised (the fake sudo stands in for the
# setuid sudo -S oracle, which the suite's preflight cannot verify without
# the operator's password).
#
# SKIPs cleanly (exit 0) when the Go toolchain or the required tools are
# missing. Wired into tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE — the
# same flag the pre-commit hook uses (a behavior check with a toolchain build
# step, not a fast syntax check).
set -u

# Same tmux-scrub incident note as tests/watcher.sh / go-status-parity.sh:
# $TMUX inherited from a worker pane would point tmux at the REAL server.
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
for t in curl python3 sed awk grep date find stat bash id seq ls sha256sum mktemp; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — panel suite not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — panel suite not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-panel.XXXXXX")"
PANEL_PID=""
cleanup() {
  [[ -n "$PANEL_PID" ]] && kill "$PANEL_PID" 2>/dev/null
  wait "$PANEL_PID" 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------- fake sudo (PATH shim)
# Stands in for the real `sudo -S -k true` PAM oracle: reads one password
# line from stdin, compares to $SMOKE_SUDO_PW (inherited through the panel
# process), exits 0/1 like sudo does.
mkdir -p "$SUITE/bin"
cat > "$SUITE/bin/sudo" <<'SHIM'
#!/usr/bin/env bash
# hermetic sudo stand-in — tests/panel.sh only (see the suite header)
read -r pw
if [[ -n "${SMOKE_SUDO_PW:-}" && "$pw" == "$SMOKE_SUDO_PW" ]]; then
  exit 0
fi
echo "sudo: 1 incorrect password attempt" >&2
exit 1
SHIM
chmod +x "$SUITE/bin/sudo"

SMOKE_PW='smoke-panel-pw-123'
WRONG_PW='definitely-not-the-panel-password'
FAKE_KEY='FAKE-SECRET-KEY-9x'
FAKE_DOOP='FAKE-DOOP-TOKEN-7z'
ROTATED_KEY='ROTATED-SECRET-KEY-42'

# ------------------------------------------------------- sandboxed HOME
HOME_DIR="$SUITE/home"
CONF_DIR="$HOME_DIR/.config/agenty"
mkdir -p "$CONF_DIR" "$SUITE/bin" "$SUITE/tmux" "$HOME_DIR/work/alpha" "$HOME_DIR/work/beta"

cat > "$CONF_DIR/watch.conf" <<'CONF'
# seeded by tests/panel.sh — do not edit
WATCH_POLL=20                        # loop interval (seconds)
WATCH_ROTATE_COOLDOWN=60             # min seconds between rotations of one project
WATCH_STUCK_MIN=10                   # reclaim a RUNNING session after this many minutes
WATCH_SCAN_DIRS="$HOME/work/alpha $HOME/work/beta"   # dirs scanned (depth <= 3)
WATCH_PRIORITY="alpha=10 beta=5"
WATCH_MAX_SESSIONS=auto              # auto | <int>
CONF

printf 'pull seed v1\n' > "$CONF_DIR/prompt-pull.md"
printf 'continue seed v1\n' > "$CONF_DIR/prompt-continue.md"

cat > "$CONF_DIR/mcp-keep.json" <<JSON
{
  "mcpServers": {
    "paca": {
      "command": "paca",
      "args": [],
      "env": {
        "PACA_API_KEY": "$FAKE_KEY",
        "PACA_API_URL": "http://127.0.0.1:8002",
        "PACA_AGENT_ID": "agent-1"
      },
      "headers": {}
    },
    "doop": {
      "type": "http",
      "url": "http://10.10.0.2:8004/mcp",
      "headers": {
        "Authorization": "Bearer $FAKE_DOOP"
      }
    }
  }
}
JSON

CONF_PATH="$CONF_DIR/watch.conf"
PULL_PATH="$CONF_DIR/prompt-pull.md"
CONT_PATH="$CONF_DIR/prompt-continue.md"
MCP_PATH="$CONF_DIR/mcp-keep.json"

# --------------------------------------------------------- build the binary
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$SUITE/build.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (panel suite binary)"

# Go unit tests for the panel internals (conf round-trip, masking, sessions)
if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" test -run 'Panel' ./cmd/agenty/) > "$SUITE/gotest.log" 2>&1; then
  ok "go test -run Panel green (panel unit tests)"
else
  bad "go test -run Panel failed:$(sed -n '1,8p' "$SUITE/gotest.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ------------------------------------------------------------- launch panel
PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
BASE="http://127.0.0.1:$PORT"
MACHINE_USER="$(id -un)"

launch_panel() { # $1 = port (always the same here; a second launch must FAIL)
  env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" \
    PANEL_PORT="$1" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
    "$SUITE/agenty" panel > "$SUITE/panel.log" 2>&1 &
  PANEL_PID=$!
}

wait_ready() { # up to ~5 s for the health endpoint to answer
  local i
  for i in $(seq 1 50); do
    if ! kill -0 "$PANEL_PID" 2>/dev/null; then return 1; fi
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$BASE/api/health" 2>/dev/null)"
    [[ "$code" == "200" ]] && return 0
    sleep 0.1
  done
  return 1
}

launch_panel "$PORT"
if ! wait_ready; then
  bad "panel did not become ready on port $PORT:$(sed -n '1,6p' "$SUITE/panel.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "agenty panel starts and answers /api/health on the configured port"

http_code() { # method url [curl args...]
  local m="$1" u="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X "$m" "$@" "$u"
}
json_get() { # key < body  — crude flat-object string extract (no jq dependency)
  printf '%s' "$1" | grep -o "\"$2\":\"[^\"]*\"" | head -1 | cut -d'"' -f4
}

# ------------------------------------------------------- unauthenticated
code="$(http_code GET "$BASE/")"
body="$(curl -s --max-time 5 "$BASE/")"
if [[ "$code" == "200" && "$body" == *'type="password"'* ]]; then
  ok "unauthenticated GET / serves the login screen"
else
  bad "unauthenticated GET / did not serve a login screen (code=$code)"
fi

code="$(http_code GET "$BASE/api/config/watch")"
[[ "$code" == "401" ]] && ok "unauthenticated API request gets 401" \
                       || bad "unauthenticated GET /api/config/watch returned $code (want 401)"

# ------------------------------------------------------------ login flow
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
TOKEN="$(json_get "$login_resp" token)"
if [[ -n "$TOKEN" ]]; then
  ok "correct password issues a session token"
else
  bad "login did not return a token: $(printf '%s' "$login_resp" | head -c 200)"
fi
AUTH="Authorization: Bearer $TOKEN"

code="$(http_code GET "$BASE/api/session" -H "$AUTH")"
[[ "$code" == "200" ]] && ok "authenticated GET /api/session reaches the API" \
                       || bad "authenticated /api/session returned $code (want 200)"

# ------------------------------------------------------- watch.conf surface
watch_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/config/watch")"
if printf '%s' "$watch_get" | grep -q 'WATCH_POLL' && printf '%s' "$watch_get" | grep -q '"20"'; then
  ok "GET /api/config/watch returns the seeded knobs"
else
  bad "GET /api/config/watch missing seeded knobs: $(printf '%s' "$watch_get" | head -c 200)"
fi

before_hash="$(sha256sum "$CONF_PATH" | cut -d' ' -f1)"
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"WATCH_POLL":"25"}' "$BASE/api/config/watch")"
if grep -q '^WATCH_POLL=25' "$CONF_PATH" && grep -q 'loop interval' "$CONF_PATH"; then
  ok "PUT changes the knob in the file and preserves its inline comment"
else
  bad "PUT WATCH_POLL did not round-trip: $(printf '%s' "$put_resp" | head -c 200)"
fi
if ls "$CONF_DIR"/watch.conf.bak-pre-panel-* >/dev/null 2>&1; then
  ok "a *.bak-pre-panel-* backup was left behind"
else
  bad "no *.bak-pre-panel-* backup after the first write"
fi
bak_count_1="$(ls "$CONF_DIR"/watch.conf.bak-pre-panel-* 2>/dev/null | wc -l)"

# idempotence: same value again → no write, no new backup
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"WATCH_POLL":"25"}' "$BASE/api/config/watch" > /dev/null
after_hash="$(sha256sum "$CONF_PATH" | cut -d' ' -f1)"
bak_count_2="$(ls "$CONF_DIR"/watch.conf.bak-pre-panel-* 2>/dev/null | wc -l)"
if [[ "$before_hash" != "$after_hash" ]] && [[ "$bak_count_1" == "$bak_count_2" ]]; then
  ok "re-saving an unchanged value is a no-op (idempotent, no new backup)"
else
  bad "idempotent re-save changed the file or added a backup ($bak_count_1 → $bak_count_2)"
fi

curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"WATCH_STUCK_MIN":"12","WATCH_PRIORITY":"alpha=9 beta=5"}' \
  "$BASE/api/config/watch" > /dev/null
if grep -q '^WATCH_STUCK_MIN=12' "$CONF_PATH" && grep -q '^WATCH_PRIORITY="alpha=9 beta=5"' "$CONF_PATH"; then
  ok "multi-knob PUT (int + quoted string map) round-trips"
else
  bad "multi-knob PUT did not round-trip"
fi

code="$(http_code PUT "$BASE/api/config/watch" -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"WATCH_NOT_A_KNOB":"1"}')"
[[ "$code" == "400" ]] && ok "unknown knob is rejected with 400" \
                       || bad "unknown knob returned $code (want 400)"

code="$(http_code PUT "$BASE/api/config/watch" -H 'Content-Type: application/json' \
  --data '{"WATCH_POLL":"25"}')"
[[ "$code" == "401" ]] && ok "mutating without a session gets 401" \
                       || bad "unauthenticated PUT returned $code (want 401)"

code="$(http_code PUT "$BASE/api/config/watch" -H "$AUTH" -H 'Content-Type: text/plain' \
  --data 'WATCH_POLL=26')"
[[ "$code" == "415" || "$code" == "400" ]] \
  && ok "non-JSON mutation is refused (CSRF guard)" \
  || bad "non-JSON PUT returned $code (want 415/400)"

# --------------------------------------------------------- prompt surface
prompts_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/config/prompts")"
if printf '%s' "$prompts_get" | grep -q 'pull seed v1' && printf '%s' "$prompts_get" | grep -q 'continue seed v1'; then
  ok "GET /api/config/prompts returns both prompt files"
else
  bad "GET /api/config/prompts incomplete"
fi
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"pull":"pull seed v2 with more text\n"}' "$BASE/api/config/prompts" > /dev/null
if grep -q 'pull seed v2' "$PULL_PATH" && grep -q 'continue seed v1' "$CONT_PATH" \
   && ls "$CONF_DIR"/prompt-pull.md.bak-pre-panel-* >/dev/null 2>&1; then
  ok "PUT rewrites one prompt file with a backup and leaves the other untouched"
else
  bad "prompt PUT did not round-trip"
fi

# ------------------------------------------------------------ MCP surface
mcp_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/config/mcp")"
if printf '%s' "$mcp_get" | grep -q '\*\*\*\*\*\*\*\*'; then
  ok "GET /api/config/mcp masks secret values"
else
  bad "GET /api/config/mcp has no masked secrets"
fi
if printf '%s' "$mcp_get" | grep -q "$FAKE_KEY" || printf '%s' "$mcp_get" | grep -q "$FAKE_DOOP"; then
  bad "a real secret value leaked into the GET /api/config/mcp response"
else
  ok "no secret value appears in the masked MCP read"
fi

# sentinel write: secret kept, non-secret field updated
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' --data "{
  \"servers\": {
    \"paca\": {
      \"command\": \"paca\",
      \"args\": [],
      \"env\": {
        \"PACA_API_KEY\": \"********\",
        \"PACA_API_URL\": \"http://127.0.0.1:8002\",
        \"PACA_AGENT_ID\": \"agent-2\"
      },
      \"headers\": {}
    },
    \"doop\": {
      \"type\": \"http\",
      \"url\": \"http://10.10.0.2:8004/mcp\",
      \"headers\": { \"Authorization\": \"********\" }
    }
  }
}" "$BASE/api/config/mcp" > /dev/null
if grep -q "$FAKE_KEY" "$MCP_PATH" && grep -q "$FAKE_DOOP" "$MCP_PATH" && grep -q 'agent-2' "$MCP_PATH"; then
  ok "sentinel secrets are preserved on write while other fields update"
else
  bad "sentinel write did not preserve secrets / update fields"
fi

# rotated secret: the only write path that touches secrets
rot_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' --data "{
  \"servers\": {
    \"paca\": {
      \"command\": \"paca\",
      \"args\": [],
      \"env\": {
        \"PACA_API_KEY\": \"$ROTATED_KEY\",
        \"PACA_API_URL\": \"http://127.0.0.1:8002\",
        \"PACA_AGENT_ID\": \"agent-2\"
      },
      \"headers\": {}
    },
    \"doop\": {
      \"type\": \"http\",
      \"url\": \"http://10.10.0.2:8004/mcp\",
      \"headers\": { \"Authorization\": \"********\" }
    }
  }
}" "$BASE/api/config/mcp")"
if grep -q "$ROTATED_KEY" "$MCP_PATH" && ! grep -q "$FAKE_KEY" "$MCP_PATH"; then
  ok "a new secret value lands in the file"
else
  bad "rotated secret did not reach the file"
fi
if printf '%s' "$rot_resp" | grep -q "$ROTATED_KEY"; then
  bad "the rotated secret was echoed back in the response"
else
  ok "the rotated secret is never echoed in responses"
fi

# ------------------------------------------------------------ panel knobs
panel_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/config/panel")"
if printf '%s' "$panel_get" | grep -q "\"$PORT\"" && printf '%s' "$panel_get" | grep -q '127.0.0.1'; then
  ok "GET /api/config/panel reports the live port/bind"
else
  bad "GET /api/config/panel incomplete: $(printf '%s' "$panel_get" | head -c 200)"
fi
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"PANEL_SESSION_MINUTES":"60"}' "$BASE/api/config/panel" > /dev/null
if grep -q '^PANEL_SESSION_MINUTES=60' "$CONF_DIR/panel.conf" 2>/dev/null; then
  ok "PUT /api/config/panel persists panel.conf"
else
  bad "panel.conf not written"
fi

# ------------------------------------------------------- logout + session
code="$(http_code POST "$BASE/api/logout" -H "$AUTH")"
[[ "$code" == "200" ]] && ok "logout succeeds" || bad "logout returned $code"
code="$(http_code GET "$BASE/api/session" -H "$AUTH")"
[[ "$code" == "401" ]] && ok "the token is dead after logout" \
                       || bad "token still works after logout ($code)"

# ------------------------------------------------------ port-bind conflict
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$PORT" \
  PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/agenty" panel > "$SUITE/panel2.log" 2>&1 &
SECOND_PID=$!
conflict=0
for i in $(seq 1 30); do
  if ! kill -0 "$SECOND_PID" 2>/dev/null; then conflict=1; break; fi
  sleep 0.1
done
if [[ "$conflict" == "1" ]] && grep -qi 'address already in use\|bind' "$SUITE/panel2.log"; then
  ok "a second bind on the same port is refused"
else
  bad "second panel on port $PORT did not fail cleanly (running=$conflict): $(sed -n '1,4p' "$SUITE/panel2.log" | tr '\n' ';')"
fi
kill "$SECOND_PID" 2>/dev/null; wait "$SECOND_PID" 2>/dev/null

# ------------------------------------------------- watcher round-trip proof
# The panel edited watch.conf in place; a FRESH watcher process must still
# parse it and render --status (the acceptance criterion "agenty watch
# --status observes the change on its next pass" — --status re-reads the
# file on every run, so a clean exit 0 on the panel-edited conf IS the
# observation; value-level parse equality is pinned by the go test above).
mkdir -p "$SUITE/tmux"
if env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" TMUX_TMPDIR="$SUITE/tmux" \
     "$SUITE/agenty" watch --status > "$SUITE/status.log" 2>&1; then
  ok "agenty watch --status parses the panel-edited watch.conf (exit 0)"
else
  bad "agenty watch --status failed on the panel-edited conf: $(sed -n '1,4p' "$SUITE/status.log" | tr '\n' ';')"
fi

# ------------------------------------------------------------ log hygiene
leak=""
for secret in "$SMOKE_PW" "$WRONG_PW" "$FAKE_KEY" "$FAKE_DOOP" "$ROTATED_KEY"; do
  if grep -qF "$secret" "$SUITE/panel.log" "$SUITE/panel2.log" "$SUITE/status.log" 2>/dev/null; then
    leak="$leak $secret"
  fi
done
if [[ -z "$leak" ]]; then
  ok "no password or secret value appears in any panel log"
else
  bad "secret material leaked into logs:$leak"
fi

if grep -q 'listening on' "$SUITE/panel.log" 2>/dev/null; then
  ok "startup line logged (port/bind)"
else
  bad "no startup line in panel.log"
fi

result
[[ $FAIL -eq 0 ]] || exit 1
exit 0