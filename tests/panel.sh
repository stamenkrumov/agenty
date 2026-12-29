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
for t in curl python3 sed awk grep date find stat bash id seq ls sha256sum mktemp hostname; do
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
MCP_PATH="$CONF_DIR/mcp-keep.json"

# ---------------------------------------------- LOCA-43: tools surface seed
# The tools screen resolves against the SAME artifacts the CLI uses: the
# adapters tree (known ids + the required flag), ~/.claude.json
# (availability) and tools.json (the ordered lists). Seed all of them
# hermetically:
#   - adapters: paca (required) + doop + playwright, each with a rules.md
#   - .claude.json registers paca + doop → playwright resolves "missing"
#   - a fixture catalog (AGENTY_TOOL_CATALOG) with one entry the adapters
#     know (playwright) and two they do not (chrome-devtools-mcp,
#     figma-context-mcp) — the Add-gating contract needs both kinds
#   - a fake collector (AGENTY_COLLECT_TOOL_CATALOG) that writes a fixture
#     overlay; a marker file next to it fails it on demand, so the suite
#     can pin the refresh-failure path (error body, overlay untouched)
# tools.json itself is deliberately ABSENT: the first PUT proves the
# seed-from-defaults path, the inactive GET proves the other.
mkdir -p "$SUITE/adapters/paca" "$SUITE/adapters/doop" "$SUITE/adapters/playwright"
cat > "$SUITE/adapters/paca/meta.json" <<'JSON'
{"id": "paca", "category": "project-management", "mcp-server": "paca", "required": true}
JSON
printf 'Use the paca MCP tools for board work.\n' > "$SUITE/adapters/paca/rules.md"
cat > "$SUITE/adapters/doop/meta.json" <<'JSON'
{"id": "doop", "category": "design", "mcp-server": "doop", "required": false}
JSON
printf 'Use doop for design work.\n' > "$SUITE/adapters/doop/rules.md"
cat > "$SUITE/adapters/playwright/meta.json" <<'JSON'
{"id": "playwright", "category": "browser", "mcp-server": "playwright", "required": false}
JSON
printf 'Use playwright for browser checks.\n' > "$SUITE/adapters/playwright/rules.md"

# LOCA-69: the agent registry fixture — three adapters, one of them
# deliberately UNAVAILABLE (stub-missing-agent is never on PATH), so the
# suite can pin availability refusals. The two available binaries are stubs
# in $SUITE/bin (already on the panel's PATH); availability is a PATH fact,
# the stubs never need to do anything but exist.
mkdir -p "$SUITE/agents/claude-code" "$SUITE/agents/stub-alt" "$SUITE/agents/stub-missing"
cat > "$SUITE/agents/claude-code/meta.json" <<'JSON'
{"id": "claude-code", "display-name": "Claude Code", "binary": "claude"}
JSON
cat > "$SUITE/agents/stub-alt/meta.json" <<'JSON'
{"id": "stub-alt", "display-name": "Stub Alt", "binary": "stub-alt"}
JSON
cat > "$SUITE/agents/stub-missing/meta.json" <<'JSON'
{"id": "stub-missing", "display-name": "Stub Missing", "binary": "stub-missing-agent"}
JSON
for stub in claude stub-alt; do
  printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "%s-stub 0.0.0"; fi\nexit 0\n' "$stub" > "$SUITE/bin/$stub"
  chmod +x "$SUITE/bin/$stub"
done

cat > "$HOME_DIR/.claude.json" <<'JSON'
{
  "mcpServers": {
    "paca": { "command": "paca", "args": [] },
    "doop": { "type": "http", "url": "http://127.0.0.1:9/mcp" }
  }
}
JSON

cat > "$SUITE/tool-catalog.json" <<'JSON'
{
  "generated": "2026-12-01",
  "categories": {
    "browser": [
      { "id": "playwright", "repo": "microsoft/playwright-mcp", "stars": 8100, "mcp-server": "playwright", "summary": "Browser automation for agents", "license": "Apache-2.0", "verified": "2026-12-05" },
      { "id": "chrome-devtools-mcp", "repo": "ChromeDevTools/chrome-devtools-mcp", "stars": 11200, "mcp-server": "chrome-devtools", "summary": "DevTools protocol bridge", "license": "Apache-2.0", "verified": "2026-12-05" }
    ],
    "design": [
      { "id": "figma-context-mcp", "repo": "GLips/Figma-Context-MCP", "stars": 6400, "mcp-server": "figma", "summary": "Figma file context", "license": null, "verified": "" }
    ]
  }
}
JSON

cat > "$SUITE/bin/collect-tool-catalog" <<'SH'
#!/usr/bin/env bash
# hermetic collector stand-in — tests/panel.sh only. Writes a fixture
# overlay; a marker file next to the script fails it on demand so the suite
# can pin the refresh-failure path (error body, overlay untouched).
out=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
[[ -n "$out" ]] || { echo "collector: --out is required" >&2; exit 2; }
if [[ -e "$(dirname "$0")/fail-refresh" ]]; then
  echo "collector: simulated GitHub search failure" >&2
  exit 1
fi
printf '{"generated":"2026-12-11","categories":{"browser":[{"id":"playwright","repo":"microsoft/playwright-mcp","stars":8200,"mcp-server":"playwright","summary":"Browser automation for agents (refreshed)","license":"Apache-2.0","verified":"2026-12-10"}]}}\n' > "$out"
echo "collected browser (1 entry) into $out"
SH
chmod +x "$SUITE/bin/collect-tool-catalog"

# --------------------------------------- LOCA-154: catalog seed fixtures
# The suite binary is built INTO $SUITE/bin (below), so the engine's
# exe-relative seed resolution (<exe>/../share/agenty) lands here — the same
# layout the installed binary has under ~/.local/{bin,share}. These are the
# read-only shipped seeds the catalog screens and the API resolve against;
# the user catalog is $CONF_DIR/{workflows,skills} (HOME is the sandbox).
mkdir -p "$SUITE/share/agenty/workflows" "$SUITE/share/agenty/skills"
cat > "$SUITE/share/agenty/workflows/worker.md" <<'MD'
---
name: worker
description: general worker
skills:
  - git-flow
---

Base body of the worker workflow.
MD
cat > "$SUITE/share/agenty/workflows/review.md" <<'MD'
---
name: review
extends: worker
description: review pass
---

Review base body.
MD
cat > "$SUITE/share/agenty/skills/git-flow.md" <<'MD'
---
name: git-flow
description: git rules
---

Follow the git flow branching model.
MD
cat > "$SUITE/share/agenty/skills/release.md" <<'MD'
---
name: release
description: release rules
---

Cut releases from main only.
MD
cat > "$SUITE/share/agenty/workflows/worker-resume.md" <<'MD'
---
name: worker-resume
description: Task-rotation worker, resume spawn
---

Resume spawn base body.
MD
# LOCA-217: the worker-type seed the registry resolves — the shipped
# task-rotation type linking pull→worker and resume→worker-resume (the
# real tree ships exactly this shape; the fixture mirrors it).
mkdir -p "$SUITE/share/agenty/workers"
cat > "$SUITE/share/agenty/workers/task-rotation.md" <<'MD'
---
display-name: Task-rotation worker
workflows:
  - pull: worker
  - resume: worker-resume
---
MD

# --------------------------------------------------------- build the binary
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/bin/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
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
    AGENTY_ADAPTERS_DIR="$SUITE/adapters" \
    AGENTY_AGENTS_DIR="$SUITE/agents" \
    AGENTY_TOOL_CATALOG="$SUITE/tool-catalog.json" \
    AGENTY_COLLECT_TOOL_CATALOG="$SUITE/bin/collect-tool-catalog" \
    "$SUITE/bin/agenty" panel > "$SUITE/panel.log" 2>&1 &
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

# ------------------------------------------------- retired prompt surface
# LOCA-158: the legacy prompt routes are gone — the catalog is the prompt
# face. The retired routes must 404 (not silently serve), and the /ui/prompts
# screen must be out of the allowlist.
for spec in "GET /api/config/prompts" "PUT /api/config/prompts" "POST /api/prompts/restore"; do
  set -- $spec
  code="$(http_code "$1" "$BASE$2" -H "$AUTH" -H 'Content-Type: application/json' --data '{}')"
  [[ "$code" == "404" ]] && ok "$1 $2 is 404 (retired with LOCA-158)" \
                         || bad "$1 $2 returned $code (want 404)"
done
code="$(http_code GET "$BASE/ui/prompts" -H "$AUTH")"
[[ "$code" == "404" ]] && ok "GET /ui/prompts is 404 (screen retired)" \
                      || bad "GET /ui/prompts returned $code (want 404)"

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

# ---------------------------------------------------- LOCA-43: tools surface
# The sixth screen's API: resolved categories (adapters tree + ~/.claude.json
# availability), one ordered-list write per category through the panel's
# backup/idempotence contract, the browsing catalog with its known_ids
# gating, and the refresh that re-collects the local overlay. The catalog
# contract is pinned here too: catalog entries the adapters registry does not
# know stay browsing data (the API lists them; the UI gates their Add
# buttons on known_ids), and a refresh failure is an error body — never a
# half-written overlay.

# every tools endpoint is behind the session
for ep in tools tools/catalog; do
  code="$(http_code GET "$BASE/api/$ep")"
  [[ "$code" == "401" ]] && ok "unauthenticated GET /api/$ep gets 401" \
                         || bad "unauthenticated GET /api/$ep returned $code (want 401)"
done

# inactive state: no tools.json yet → the feature is off and the categories
# are empty, but the adapters' known ids are always reported (the UI gates
# every Add control on them)
tools_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools")"
if printf '%s' "$tools_get" | grep -q '"active":false' \
   && printf '%s' "$tools_get" | grep -q '"categories":\[\]' \
   && printf '%s' "$tools_get" | grep -q '"known_ids":\["doop","paca","playwright"\]'; then
  ok "GET /api/tools reports the inactive state with the adapters' known ids"
else
  bad "GET /api/tools inactive state wrong: $(printf '%s' "$tools_get" | head -c 300)"
fi

# first save: tools.json does not exist → the write seeds the shipped
# defaults and applies the ordered list; all three categories appear
TOOLS_PATH="$CONF_DIR/tools.json"
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"design","tools":["doop","playwright"]}' "$BASE/api/tools")"
if printf '%s' "$put_resp" | grep -q '"ok":true' && printf '%s' "$put_resp" | grep -q '"changed":true' \
   && [[ -f "$TOOLS_PATH" ]] && grep -q '"playwright"' "$TOOLS_PATH" \
   && grep -q '"project-management"' "$TOOLS_PATH" && grep -q '"browser"' "$TOOLS_PATH"; then
  ok "first PUT seeds the shipped defaults and writes the ordered list"
else
  bad "first PUT did not seed tools.json: $(printf '%s' "$put_resp" | head -c 300)"
fi

# resolution: doop is registered in ~/.claude.json → ok; playwright is not →
# missing; the first ok tool is the resolved one
tools_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools")"
if printf '%s' "$tools_get" | grep -q '"active":true' \
   && printf '%s' "$tools_get" | grep -q '"resolved":"doop"' \
   && printf '%s' "$tools_get" | grep -q '"statuses":\["ok","missing"\]'; then
  ok "GET /api/tools resolves availability against the registered MCP servers"
else
  bad "resolution wrong: $(printf '%s' "$tools_get" | head -c 400)"
fi

# idempotence: the same save again → changed:false, same bytes, no backup
hash_1="$(sha256sum "$TOOLS_PATH" | cut -d' ' -f1)"
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"design","tools":["doop","playwright"]}' "$BASE/api/tools")"
hash_2="$(sha256sum "$TOOLS_PATH" | cut -d' ' -f1)"
if printf '%s' "$put_resp" | grep -q '"changed":false' && [[ "$hash_1" == "$hash_2" ]] \
   && ! ls "$CONF_DIR"/tools.json.bak-pre-panel-* >/dev/null 2>&1; then
  ok "re-saving an identical tools list is a no-op (idempotent, no backup)"
else
  bad "idempotent tools re-save changed state (changed flag, hash or backups)"
fi

# a REAL change leaves a *.bak-pre-panel-* backup beside tools.json
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"browser","tools":["playwright"]}' "$BASE/api/tools" > /dev/null
if ls "$CONF_DIR"/tools.json.bak-pre-panel-* >/dev/null 2>&1; then
  ok "a changed tools save leaves a *.bak-pre-panel-* backup"
else
  bad "no backup after a real tools.json change"
fi

# validation verdicts ride through the API VERDICT-FOR-VERDICT with the CLI:
# unknown id, and emptying the required category (without force)
code="$(http_code PUT "$BASE/api/tools" -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"design","tools":["not-a-tool"]}')"
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"design","tools":["not-a-tool"]}' "$BASE/api/tools")"
if [[ "$code" == "400" ]] && printf '%s' "$put_resp" | grep -q "unknown tool id 'not-a-tool'"; then
  ok "an unknown tool id is rejected with the CLI's pinned message"
else
  bad "unknown id PUT returned $code / $(printf '%s' "$put_resp" | head -c 200)"
fi

code="$(http_code PUT "$BASE/api/tools" -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"project-management","tools":[]}')"
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"project-management","tools":[]}' "$BASE/api/tools")"
if [[ "$code" == "400" ]] && printf '%s' "$put_resp" | grep -q "refusing to empty required category"; then
  ok "emptying the required category without force is refused"
else
  bad "required-empty PUT returned $code / $(printf '%s' "$put_resp" | head -c 200)"
fi

# force empties it — the API says the watcher would now refuse sessions,
# and GET /api/tools reports the refusal until a tool is configured again
put_resp="$(curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"project-management","tools":[],"force":true}' "$BASE/api/tools")"
tools_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools")"
if printf '%s' "$put_resp" | grep -q '"changed":true' && printf '%s' "$put_resp" | grep -q 'warning' \
   && printf '%s' "$tools_get" | grep -q "required category 'project-management' unresolved (empty list)"; then
  ok "force-emptying the required category warns and the scan reports the refusal"
else
  bad "force path wrong: $(printf '%s' "$put_resp" | head -c 200) / $(printf '%s' "$tools_get" | head -c 300)"
fi
# restore — the suite leaves tools.json in a workable state
curl -s --max-time 5 -X PUT -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{"category":"project-management","tools":["paca"]}' "$BASE/api/tools" > /dev/null
tools_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools")"
printf '%s' "$tools_get" | grep -q '"refusal":""' \
  && ok "configuring a resolvable required tool clears the refusal" \
  || bad "refusal not cleared: $(printf '%s' "$tools_get" | head -c 300)"

# the mutating endpoint keeps the CSRF guard
code="$(http_code PUT "$BASE/api/tools" -H "$AUTH" -H 'Content-Type: text/plain' \
  --data '{"category":"design","tools":[]}')"
[[ "$code" == "415" || "$code" == "400" ]] \
  && ok "non-JSON tools PUT is refused (CSRF guard)" \
  || bad "non-JSON tools PUT returned $code (want 415/400)"

# catalog browse: committed entries with their merged fields, and the
# known_ids gating data (playwright is a registered adapter id;
# chrome-devtools-mcp / figma-context-mcp are browsing-only)
cat_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools/catalog")"
if printf '%s' "$cat_get" | grep -q '"committed_generated":"2026-12-01"' \
   && printf '%s' "$cat_get" | grep -q '"stars":8100' \
   && printf '%s' "$cat_get" | grep -q '"license":"unknown"' \
   && printf '%s' "$cat_get" | grep -q '"verified":"2026-12-05"' \
   && printf '%s' "$cat_get" | grep -q '"overlay_present":false'; then
  ok "GET /api/tools/catalog serves the committed catalog with merged fields"
else
  bad "catalog GET wrong: $(printf '%s' "$cat_get" | head -c 400)"
fi

# refresh: the fake collector writes the local overlay; the merged browse
# view replaces the committed playwright entry in place (8100 → 8200)
refresh_resp="$(curl -s --max-time 30 -X POST -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{}' "$BASE/api/tools/refresh")"
OVERLAY_PATH="$CONF_DIR/tool-catalog.local.json"
if printf '%s' "$refresh_resp" | grep -q '"ok":true' && [[ -f "$OVERLAY_PATH" ]]; then
  ok "POST /api/tools/refresh collects the local overlay"
else
  bad "refresh failed: $(printf '%s' "$refresh_resp" | head -c 300)"
fi
cat_get="$(curl -s --max-time 5 -H "$AUTH" "$BASE/api/tools/catalog")"
if printf '%s' "$cat_get" | grep -q '"overlay_present":true' \
   && printf '%s' "$cat_get" | grep -q '"stars":8200' \
   && ! printf '%s' "$cat_get" | grep -q '"stars":8100'; then
  ok "the overlay replaces the committed entry in place (browsing merge)"
else
  bad "overlay merge wrong: $(printf '%s' "$cat_get" | head -c 400)"
fi

# refresh failure: a failing collector is an error body — and the overlay on
# disk is untouched (the handler never writes it; the collector does)
overlay_hash="$(sha256sum "$OVERLAY_PATH" | cut -d' ' -f1)"
touch "$SUITE/bin/fail-refresh"
refresh_resp="$(curl -s --max-time 30 -X POST -H "$AUTH" -H 'Content-Type: application/json' \
  --data '{}' "$BASE/api/tools/refresh")"
overlay_hash_2="$(sha256sum "$OVERLAY_PATH" 2>/dev/null | cut -d' ' -f1)"
rm -f "$SUITE/bin/fail-refresh"
if printf '%s' "$refresh_resp" | grep -q '"ok":false' \
   && printf '%s' "$refresh_resp" | grep -q 'refresh failed' \
   && [[ "$overlay_hash" == "$overlay_hash_2" ]]; then
  ok "a failing collector is an error body and never touches the overlay"
else
  bad "refresh failure path wrong: $(printf '%s' "$refresh_resp" | head -c 300)"
fi

# the refresh endpoint keeps the CSRF guard too
code="$(http_code POST "$BASE/api/tools/refresh" -H "$AUTH" -H 'Content-Type: text/plain' --data '{}')"
[[ "$code" == "415" || "$code" == "400" ]] \
  && ok "non-JSON refresh POST is refused (CSRF guard)" \
  || bad "non-JSON refresh returned $code (want 415/400)"

# the embedded app logic actually calls the tools endpoints
if curl -s --max-time 5 "$BASE/ui/app.js" | grep -q "'/api/tools'"; then
  ok "the embedded app logic knows the tools endpoints"
else
  bad "app.js has no tools API calls"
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

# ------------------------------------------------- LOCA-31: UI surface
# The designed UI ships embedded in the binary: the shell, the css and the
# js are all served by the process itself — no network fetch beyond them.
ctype="$(curl -s -o /dev/null -w '%{content_type}' --max-time 5 "$BASE/ui/app.css")"
body="$(curl -s --max-time 5 "$BASE/ui/app.css")"
if [[ "$(http_code GET "$BASE/ui/app.css")" == "200" && "$ctype" == text/css* && "$body" == *"--color-accent"* ]]; then
  ok "embedded /ui/app.css is served with the design tokens"
else
  bad "/ui/app.css not served (code/type/body wrong: $ctype)"
fi
body="$(curl -s --max-time 5 "$BASE/ui/app.js")"
if [[ "$(http_code GET "$BASE/ui/app.js")" == "200" && "$body" == *"/api/session"* ]]; then
  ok "embedded /ui/app.js is served"
else
  bad "/ui/app.js not served"
fi
body="$(curl -s --max-time 5 "$BASE/")"
if [[ "$body" == *'type="password"'* && "$body" == *"MCP Servers"* \
   && "$body" == *'data-nav="tools"'* && "$body" == *"machine account"* ]]; then
  ok "the shell serves the designed login form and the six-screen nav"
else
  bad "shell incomplete (login form, nav or machine-account footnote missing)"
fi
# The nav highlight is CSS keyed on body[data-screen], so every screen needs
# its selector row there — a screen that is added to the nav but not listed
# still renders, yet its nav item never highlights (LOCA-43 oversight: the
# tools nav entry shipped without its row, caught in the visual check).
css="$(curl -s --max-time 5 "$BASE/ui/app.css")"
navpat='body\[data-screen="tools"\][[:space:]]+\.nav-item\[data-nav="tools"\]'
if [[ "$css" =~ $navpat ]]; then
  ok "the nav active-state CSS highlights the tools screen"
else
  bad "the nav active-state CSS misses the tools screen (its nav item never highlights)"
fi

# login → GET each screen → 200 (acceptance criterion); the shell marks the
# requested screen on <body data-screen="…"> so each route is distinguishable.
for screen in overview general watcher mcp tools; do
  body="$(curl -s --max-time 5 -H "$AUTH" "$BASE/ui/$screen")"
  if [[ "$(http_code GET "$BASE/ui/$screen" -H "$AUTH")" == "200" && "$body" == *"data-screen=\"$screen\""* ]]; then
    ok "GET /ui/$screen → 200 with the $screen screen marked"
  else
    bad "GET /ui/$screen did not serve the $screen shell"
  fi
  # LOCA-45: the sidebar footer matches the design frames on EVERY screen —
  # username line `<user> @ <host>` and the role line (the doop Sidebar
  # component's slot content). LOCA-102: the role line names the machine
  # account in plain words — no mechanism names on the screen — so the pin
  # is the rendered role line (a comment may echo old phrases, so the pin
  # is on the rendered line, not the string). LOCA-137: the username is no
  # longer server-rendered — the served document carries the EMPTY fill
  # targets and app.js builds the `<user> @ <host>` line from the
  # /api/session probe, so the pin is the exact empty footer structure +
  # the role line; the rendered absence of the machine account name is
  # pinned by TestLoginNoUsernamePrefill (ui_test.go, distinctive name).
  if [[ "$body" == *"<div class=\"sb-uname\" id=\"sb-uname\"></div>"* \
        && "$body" == *"<div class=\"sb-ava\" id=\"sb-ava\"></div>"* \
        && "$body" == *"<div class=\"sb-urole\">signed in with your machine account</div>"* \
        && "$body" != *"<div class=\"sb-urole\">machine user</div>"* ]]; then
    ok "GET /ui/$screen serves the design-footer sidebar (client-filled user @ host · machine account)"
  else
    bad "GET /ui/$screen sidebar footer deviates from the design frames (LOCA-45/137)"
  fi
done
code="$(http_code GET "$BASE/ui/nope" -H "$AUTH")"
[[ "$code" == "404" ]] && ok "unknown /ui screen is 404" || bad "unknown /ui screen returned $code (want 404)"

# ------------------------------------------------- LOCA-31: read-only status
code="$(http_code GET "$BASE/api/status")"
[[ "$code" == "401" ]] && ok "GET /api/status unauthenticated gets 401" \
                       || bad "unauthenticated /api/status returned $code (want 401)"
status_resp="$(curl -s --max-time 25 -H "$AUTH" "$BASE/api/status")"
if printf '%s' "$status_resp" | grep -q '"ok":true' \
   && printf '%s' "$status_resp" | grep -q '"projects"' \
   && printf '%s' "$status_resp" | grep -q '"engine"' \
   && printf '%s' "$status_resp" | grep -q '"watcher"'; then
  ok "GET /api/status returns the read-only status document"
else
  bad "GET /api/status incomplete: $(printf '%s' "$status_resp" | head -c 200)"
fi

# --------------------------------------------- LOCA-31: watcher registry ops
# register/pause/resume act on the SAME artifacts the CLI touches: the
# WATCH_SCAN_DIRS conf line and the .agenty-watch-pause marker.
mkdir -p "$HOME_DIR/work/gamma" "$HOME_DIR/work/unreg"
reg_resp="$(curl -s --max-time 5 -X POST -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/gamma\"}" "$BASE/api/watcher/register")"
if printf '%s' "$reg_resp" | grep -q '"ok":true' && grep -q "$HOME_DIR/work/gamma" "$CONF_PATH"; then
  ok "watcher register appends the folder to WATCH_SCAN_DIRS"
else
  bad "register did not round-trip: $(printf '%s' "$reg_resp" | head -c 200)"
fi
reg_hash_1="$(sha256sum "$CONF_PATH" | cut -d' ' -f1)"
reg_resp="$(curl -s --max-time 5 -X POST -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/gamma\"}" "$BASE/api/watcher/register")"
reg_hash_2="$(sha256sum "$CONF_PATH" | cut -d' ' -f1)"
if [[ "$reg_hash_1" == "$reg_hash_2" ]] && printf '%s' "$reg_resp" | grep -q '"already":true'; then
  ok "re-registering a watched folder is a no-op (already:true)"
else
  bad "duplicate register changed the conf or missed the already flag"
fi
code="$(http_code POST "$BASE/api/watcher/register" -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/missing-dir\"}")"
[[ "$code" == "400" ]] && ok "registering a missing folder is 400" \
                       || bad "registering a missing folder returned $code (want 400)"
code="$(http_code POST "$BASE/api/watcher/register" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/gamma\"}")"
[[ "$code" == "401" ]] && ok "watcher register unauthenticated gets 401" \
                       || bad "unauthenticated register returned $code (want 401)"

code="$(http_code POST "$BASE/api/watcher/pause" -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/alpha\"}")"
if [[ "$code" == "200" && -e "$HOME_DIR/work/alpha/.agenty-watch-pause" ]]; then
  ok "pause touches the .agenty-watch-pause marker"
else
  bad "pause did not create the marker (code=$code)"
fi
code="$(http_code POST "$BASE/api/watcher/resume" -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/alpha\"}")"
if [[ "$code" == "200" && ! -e "$HOME_DIR/work/alpha/.agenty-watch-pause" ]]; then
  ok "resume removes the pause marker"
else
  bad "resume did not remove the marker (code=$code)"
fi
code="$(http_code POST "$BASE/api/watcher/pause" -H "$AUTH" -H 'Content-Type: application/json' \
  --data "{\"folder\":\"$HOME_DIR/work/unreg\"}")"
[[ "$code" == "400" ]] && ok "pausing an unregistered folder is refused (400)" \
                       || bad "unregistered pause returned $code (want 400)"

# ------------------------------------------------------- logout + session
code="$(http_code POST "$BASE/api/logout" -H "$AUTH")"
[[ "$code" == "200" ]] && ok "logout succeeds" || bad "logout returned $code"
code="$(http_code GET "$BASE/api/session" -H "$AUTH")"
[[ "$code" == "401" ]] && ok "the token is dead after logout" \
                       || bad "token still works after logout ($code)"

# ------------------------------------------------------ port-bind conflict
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$PORT" \
  PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/bin/agenty" panel > "$SUITE/panel2.log" 2>&1 &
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

# ------------------------------------------------ LOCA-32: bind-address guard
# The panel is localhost-first: a non-loopback bind exposes the PAM login and
# the whole config API to the network, so it must be REFUSED without the
# PANEL_ALLOW_NON_LOOPBACK opt-in (loud refusal naming the opt-in), and must
# proceed — behind a loud warning — only when the opt-in is set.
GUARD_PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$GUARD_PORT" \
  PANEL_BIND=0.0.0.0 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/bin/agenty" panel > "$SUITE/panel3.log" 2>&1 &
GUARD_PID=$!
guard_exited=0
for i in $(seq 1 30); do
  if ! kill -0 "$GUARD_PID" 2>/dev/null; then guard_exited=1; break; fi
  sleep 0.1
done
# kill-if-alive so the suite can never hang on wait (a pre-guard binary keeps
# listening on 0.0.0.0 — the red state — until it is killed here).
kill "$GUARD_PID" 2>/dev/null
wait "$GUARD_PID" 2>/dev/null
if [[ "$guard_exited" == "1" ]] && grep -q 'PANEL_ALLOW_NON_LOOPBACK' "$SUITE/panel3.log"; then
  ok "a non-loopback bind is refused without the env opt-in (names PANEL_ALLOW_NON_LOOPBACK)"
else
  bad "non-loopback bind without opt-in: refused=$guard_exited log:$(sed -n '1,4p' "$SUITE/panel3.log" | tr '\n' ';')"
fi

# LOCA-36: a panel fatal speaks in the PANEL's voice, not the watcher's.
# die() in main.go hardcodes "agenty watch: error:" and panelMain routed its
# fatals through it, so every panel refusal read `agenty watch: error: agenty
# panel: refusing to bind ...` — a panel failure misattributed as a watcher
# failure in the logs. Pin the prefix on the LOCA-32 bind-guard refusal:
# `agenty panel: error: refusing to bind ...`, and never the watcher's prefix
# on a panel fatal.
if grep -q '^agenty panel: error: refusing to bind ' "$SUITE/panel3.log" \
   && ! grep -q 'agenty watch:' "$SUITE/panel3.log"; then
  ok "the bind-guard refusal carries the panel's own prefix (agenty panel: error:)"
else
  bad "bind-guard refusal prefix: $(grep -m1 'refusing to bind' "$SUITE/panel3.log" || echo '<no refusal line>')"
fi

# The same helper serves every panel fatal — an unknown option refuses the
# same way (no server needed, so this is a cheap second pin of the voice).
opt_err="$(env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" \
  "$SUITE/bin/agenty" panel --bogus 2>&1)"
if [[ "$opt_err" == 'agenty panel: error: unknown option'* ]]; then
  ok "an unknown panel option dies with the panel prefix"
else
  bad "unknown-option fatal: $opt_err"
fi

env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$GUARD_PORT" \
  PANEL_BIND=0.0.0.0 PANEL_ALLOW_NON_LOOPBACK=1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/bin/agenty" panel > "$SUITE/panel4.log" 2>&1 &
OPTIN_PID=$!
optin_ready=0
for i in $(seq 1 50); do
  if ! kill -0 "$OPTIN_PID" 2>/dev/null; then break; fi
  ocode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$GUARD_PORT/api/health" 2>/dev/null)"
  [[ "$ocode" == "200" ]] && { optin_ready=1; break; }
  sleep 0.1
done
if [[ "$optin_ready" == "1" ]] && grep -qi 'WARNING' "$SUITE/panel4.log" \
   && grep -qi '0\.0\.0\.0\|non-loopback' "$SUITE/panel4.log"; then
  ok "a non-loopback bind proceeds WITH the opt-in and logs a loud warning"
else
  bad "opt-in non-loopback bind: ready=$optin_ready log:$(sed -n '1,4p' "$SUITE/panel4.log" | tr '\n' ';')"
fi
kill "$OPTIN_PID" 2>/dev/null; wait "$OPTIN_PID" 2>/dev/null

# A loopback bind must NOT need the opt-in — the guard is for non-loopback
# only (the main panel above already runs on 127.0.0.1 without it; this pins
# that a second loopback launch is refused for PORT reasons, not the guard).
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$GUARD_PORT" \
  PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  "$SUITE/bin/agenty" panel > "$SUITE/panel5.log" 2>&1 &
LOOP_PID=$!
loop_ready=0
for i in $(seq 1 50); do
  if ! kill -0 "$LOOP_PID" 2>/dev/null; then break; fi
  lcode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$GUARD_PORT/api/health" 2>/dev/null)"
  [[ "$lcode" == "200" ]] && { loop_ready=1; break; }
  sleep 0.1
done
if [[ "$loop_ready" == "1" ]] && ! grep -qi 'non-loopback\|refusing' "$SUITE/panel5.log"; then
  ok "a loopback bind needs no opt-in (guard never fires on 127.0.0.1)"
else
  bad "loopback bind on $GUARD_PORT: ready=$loop_ready log:$(sed -n '1,4p' "$SUITE/panel5.log" | tr '\n' ';')"
fi
kill "$LOOP_PID" 2>/dev/null; wait "$LOOP_PID" 2>/dev/null

# ------------------------------------------------- watcher round-trip proof
# The panel edited watch.conf in place; a FRESH watcher process must still
# parse it and render --status (the acceptance criterion "agenty watch
# --status observes the change on its next pass" — --status re-reads the
# file on every run, so a clean exit 0 on the panel-edited conf IS the
# observation; value-level parse equality is pinned by the go test above).
mkdir -p "$SUITE/tmux"
if env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" TMUX_TMPDIR="$SUITE/tmux" \
     "$SUITE/bin/agenty" watch --status > "$SUITE/status.log" 2>&1; then
  ok "agenty watch --status parses the panel-edited watch.conf (exit 0)"
else
  bad "agenty watch --status failed on the panel-edited conf: $(sed -n '1,4p' "$SUITE/status.log" | tr '\n' ';')"
fi

# ------------------------------------------------- LOCA-34: framework version stamp
# install.sh stamps the framework version (the VERSION file — the single source
# of truth) into the binary at build time via `-ldflags -X main.frameworkVersion`;
# the panel's shell reports it on <body data-fwversion> and the About card renders
# it beside the build revision. A build made outside that path keeps the "dev"
# fallback. The suite's main binary is built WITHOUT ldflags, so it must report
# "dev"; a second binary built WITH the stamp must report the stamped value.
# (No login happens against the stamped panel, so it needs no SMOKE_SUDO_PW —
# its log stays free of secret material without touching the hygiene list below.)
main_shell="$(curl -s --max-time 5 "$BASE/")"
if [[ "$main_shell" == *'data-fwversion="dev"'* ]]; then
  ok "default build (no ldflags) reports the dev framework version"
else
  bad "default build shell lacks data-fwversion=\"dev\" (LOCA-34 stamp/fallback)"
fi

STAMP_VER="9.9.9-smoke"
if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -ldflags "-X main.frameworkVersion=$STAMP_VER" \
        -o "$SUITE/agenty-stamped" ./cmd/agenty) > "$SUITE/build-stamp.log" 2>&1; then
  ok "stamped binary builds (-ldflags -X main.frameworkVersion=$STAMP_VER)"
else
  bad "stamped binary build failed:$(sed -n '1,5p' "$SUITE/build-stamp.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

STAMP_PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" PANEL_PORT="$STAMP_PORT" \
  PANEL_BIND=127.0.0.1 \
  "$SUITE/agenty-stamped" panel > "$SUITE/stamp.log" 2>&1 &
STAMP_PID=$!
stamp_ready=0
for i in $(seq 1 50); do
  if ! kill -0 "$STAMP_PID" 2>/dev/null; then break; fi
  scode="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$STAMP_PORT/api/health" 2>/dev/null)"
  [[ "$scode" == "200" ]] && { stamp_ready=1; break; }
  sleep 0.1
done
stamp_shell="$(curl -s --max-time 5 "http://127.0.0.1:$STAMP_PORT/" 2>/dev/null)"
kill "$STAMP_PID" 2>/dev/null; wait "$STAMP_PID" 2>/dev/null
if [[ "$stamp_ready" == "1" && "$stamp_shell" == *"data-fwversion=\"$STAMP_VER\""* ]]; then
  ok "stamped binary reports the injected framework version in its shell"
else
  bad "stamped binary shell lacks data-fwversion=\"$STAMP_VER\" (ready=$stamp_ready)"
fi

# the About card must actually render it: app.js reads the framework version
# off the shell's dataset (the server-side attribute is pinned above).
if curl -s --max-time 5 "$BASE/ui/app.js" | grep -q 'dataset\.fwversion'; then
  ok "the About card reads the framework version from the shell dataset"
else
  bad "app.js has no framework-version row (dataset.fwversion absent)"
fi

# ------------------------------------------------- LOCA-35: a clean stop ends the process
# `agenty panel` used to fall through to wrapperMain after panelMain returned,
# so a stopped panel logged its stop line and then ran the wrapper path on the
# leftover argv: on this hermetic PATH (no `claude`) that is
# `agenty: error: claude not found in PATH` and a non-zero exit — which the
# LOCA-33 unit's Restart=on-failure turns into a restart loop, and on a host
# WITH claude it would spawn a session after the panel had already stopped.
# Pin both halves for each signal: exit code 0, and nothing in the log after
# the panel's own stop line.
stop_case() { # $1 = signal name (TERM|INT), $2 = log file name
  local sig="$1" log="$SUITE/$2" pid rc exited=0 i code port
  port="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
  env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" \
    PANEL_PORT="$port" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
    "$SUITE/bin/agenty" panel > "$log" 2>&1 &
  pid=$!
  for i in $(seq 1 50); do
    kill -0 "$pid" 2>/dev/null || break
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$port/api/health" 2>/dev/null)"
    [[ "$code" == "200" ]] && break
    sleep 0.1
  done
  if [[ "$code" != "200" ]]; then
    bad "SIG$sig case: panel never became ready on port $port:$(sed -n '1,4p' "$log" | sed 's/^/ | /' | tr '\n' ';')"
    kill -9 "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
    return
  fi
  kill "-$sig" "$pid" 2>/dev/null
  for i in $(seq 1 60); do
    kill -0 "$pid" 2>/dev/null || { exited=1; break; }
    sleep 0.1
  done
  [[ "$exited" == "1" ]] || kill -9 "$pid" 2>/dev/null
  wait "$pid" 2>/dev/null; rc=$?
  [[ "$exited" == "1" ]] || rc=124 # still alive after the grace period: report the hang
  # 1. the stop line is there, exactly once
  local stops
  stops="$(grep -c 'agenty panel stopped' "$log" 2>/dev/null)"
  # 2. nothing at all follows it (the fall-through's wrapper output lands here)
  local after
  after="$(awk '/agenty panel stopped/{found=1; next} found && NF' "$log" 2>/dev/null | head -3 | tr '\n' ';')"
  if [[ "$rc" == "0" && "$stops" == "1" && -z "$after" ]]; then
    ok "SIG$sig stop: panel exits 0 with nothing logged after its stop line"
  else
    bad "SIG$sig stop: rc=$rc stop-lines=$stops output-after-stop='$after' (LOCA-35 fall-through)"
  fi
}

stop_case TERM stop-term.log
stop_case INT  stop-int.log

# ------------------------------------------- LOCA-51: setup wizard GUI face
# The wizard's browser face (/ui/setup + /api/setup/*) rides the panel's
# security unchanged: the screen is in the route allowlist, the API is behind
# the same PAM session, and the wizard's own lock file is what refuses a GUI
# write while a terminal run is driving. State is shared one way only — the
# state file — so a CLI run and the browser see the same progress (PLAN §5).
SETUP_STATE="$HOME_DIR/.local/state/agenty/setup.json"
SETUP_LOCK="$HOME_DIR/.local/state/agenty/setup.lock"

# The suite's original session was logged out in the logout test above —
# that is the test's whole point. The wizard's face rides the same PAM
# login, so issue a fresh session here exactly as the login flow does.
wiz_login="$(curl -s --max-time 5 -X POST "$BASE/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
WIZ_TOKEN="$(json_get "$wiz_login" token)"
AUTH_WIZ="Authorization: Bearer $WIZ_TOKEN"
if [[ -z "$WIZ_TOKEN" ]]; then
  bad "could not re-login for the wizard face: $(printf '%s' "$wiz_login" | head -c 200)"
fi

# the screen is a real route: the served shell marks it, unauthenticated
# (the login card is always in the document — the deep-link contract).
setup_shell="$(curl -s --max-time 5 "$BASE/ui/setup")"
if [[ "$setup_shell" == *'data-screen="setup"'* ]]; then
  ok "GET /ui/setup serves the shell marked data-screen=setup"
else
  bad "GET /ui/setup did not serve the wizard screen (LOCA-51 route missing?)"
fi

# the wizard API is auth-gated exactly like the config API
code="$(http_code GET "$BASE/api/setup")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/setup gets 401" \
                      || bad "unauthenticated /api/setup returned $code (want 401)"
code="$(http_code POST "$BASE/api/setup/answer" -H 'Content-Type: application/json' --data '{"step":"engine","answers":{}}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/setup/answer gets 401" \
                       || bad "unauthenticated /api/setup/answer returned $code (want 401)"

# a mutating call must carry JSON (the same cross-site guard as the rest —
# authenticated, like the suite's other 415 checks: auth runs first)
code="$(http_code POST "$BASE/api/setup/skip" -H "$AUTH_WIZ" -H 'Content-Type: text/plain' --data 'step=engine')"
[[ "$code" == "415" ]] && ok "wizard mutation without a JSON body gets 415" \
                       || bad "wizard mutation without JSON returned $code (want 415)"

# fresh state: the engine reports the whole catalog and starts at step 1
setup_get="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/setup")"
if [[ "$setup_get" == *'"ok":true'* && "$setup_get" == *'"total":8'* \
   && "$setup_get" == *'"current":"welcome"'* ]]; then
  ok "authenticated GET /api/setup reports the 8-step catalog at step 1"
else
  bad "GET /api/setup wrong on fresh state: $(printf '%s' "$setup_get" | head -c 200)"
fi

# the same doc feeds the entry card on the General screen (doop frame 12):
# four status rows, the unset count and the resume pointer — the card's only
# source, so a doc that drops them breaks the card silently.
if [[ "$setup_get" == *'"rows"'* && "$setup_get" == *'"badge":"missing"'* \
   && "$setup_get" == *'"badge":"defaults"'* && "$setup_get" == *'"unset":3'* \
   && "$setup_get" == *'"resume":"Resume — step 1 of 8"'* ]]; then
  ok "the setup doc carries the entry card's rows, unset count and resume pointer"
else
  bad "the setup doc lacks the entry card data: $(printf '%s' "$setup_get" | head -c 200)"
fi

# CLI -> GUI: an unattended terminal run records welcome, and the browser face
# sees exactly that (one state file, no parallel status source).
# AGENTY_VLLM_URL points at a dead port on purpose: the suite is hermetic and
# the host really does run an engine — the step must refuse against a dead URL.
WIZ_CLI_ENV=(env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" AGENTY_VLLM_URL="http://127.0.0.1:1" AGENTY_AGENTS_DIR="$SUITE/agents")
cli_out="$("${WIZ_CLI_ENV[@]}" "$SUITE/bin/agenty" setup --yes 2>&1)"; cli_rc=$?
setup_get="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/setup")"
if (( cli_rc == 1 )) && [[ "$cli_out" == *"refused"* || "$cli_out" == *"unreachable"* ]]; then
  ok "terminal run refuses at the unreachable engine (state keeps welcome done)"
else
  bad "terminal --yes run behaved unexpectedly (rc=$cli_rc): $(printf '%s' "$cli_out" | head -c 200)"
fi
if [[ "$setup_get" == *'"name":"welcome"'*'"status":"done"'* \
   && "$setup_get" == *'"current":"engine"'* ]]; then
  ok "the browser face sees the terminal run's progress (CLI->GUI handoff)"
else
  bad "GUI did not see the CLI run's state: $(printf '%s' "$setup_get" | head -c 200)"
fi

# GUI -> CLI: a skip recorded in the browser shows up in the terminal's
# read-only status render.
skip_resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"engine"}' "$BASE/api/setup/skip")"
setup_status="$("${WIZ_CLI_ENV[@]}" "$SUITE/bin/agenty" setup --status 2>&1)"
if [[ "$skip_resp" == *'"ok":true'* && "$setup_status" == *"skipped"* ]]; then
  ok "a browser skip is visible in the terminal status (GUI->CLI handoff)"
else
  bad "GUI skip not visible to the CLI: $(printf '%s' "$setup_status" | head -c 200)"
fi

# validation over the API: the engine step answers in its endpoint shape
# (LOCA-76 — the step is the registry's face, not a bare URL). Two refusals,
# both writing nothing and moving no cursor: an id the registry does not know,
# and an add whose URL is dead (the live probe refuses before any write).
# (Engine is already skipped above, so the cursor sits at the AGENT step —
# LOCA-69 put it between engine and board.)
ans_resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"engine","answers":{"endpoint":"no-such-ep"}}' "$BASE/api/setup/answer")"
ans_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" \
  -H 'Content-Type: application/json' \
  --data '{"step":"engine","answers":{"endpoint":"no-such-ep"}}' "$BASE/api/setup/answer")"
add_resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"engine","answers":{"add_id":"x","add_flavor":"vllm","add_url":"http://127.0.0.1:1"}}' "$BASE/api/setup/answer")"
add_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" \
  -H 'Content-Type: application/json' \
  --data '{"step":"engine","answers":{"add_id":"x","add_flavor":"vllm","add_url":"http://127.0.0.1:1"}}' "$BASE/api/setup/answer")"
setup_get="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/setup")"
if [[ "$ans_code" == "400" && "$ans_resp" == *"endpoints.json"* \
   && "$add_code" == "400" && "$add_resp" == *"unreachable"* \
   && "$setup_get" == *'"current":"agent"'* ]]; then
  ok "wizard answer over the API validates live and refuses without writing"
else
  bad "wizard answer refusal wrong (codes=$ans_code/$add_code): $(printf '%s' "$ans_resp|$add_resp" | head -c 240)"
fi

# concurrency: while a terminal run holds setup.lock, a GUI write is refused —
# the lock file is the one guard both faces share (PLAN §10).
python3 -c '
import fcntl, sys, time
f = open(sys.argv[1], "w")
fcntl.flock(f, fcntl.LOCK_EX)
time.sleep(4)
' "$SETUP_LOCK" &
WIZ_LOCK_PID=$!
sleep 0.5
code="$(http_code POST "$BASE/api/setup/answer" -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"watcher","answers":{"WATCH_POLL":"30"}}')"
wait "$WIZ_LOCK_PID" 2>/dev/null || true
[[ "$code" == "409" ]] && ok "wizard write refused (409) while a terminal run holds the lock" \
                      || bad "wizard write under lock returned $code (want 409)"

# ------------------------------------- LOCA-69: agents panel face
# The browser face of the pluggable-agents story (doop frame 16): the catalog
# with live availability, the pin through the CLI's own write path
# (agentsPinSelection — pin-only), and the wizard's agent step over the API.
# Auth + JSON guards carry over unchanged; the fixture tree carries one
# deliberately unavailable adapter so the availability refusal is provable.
ag_shell="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/ui/agents")"
if [[ "$(http_code GET "$BASE/ui/agents" -H "$AUTH_WIZ")" == "200" \
      && "$ag_shell" == *'data-screen="agents"'* \
      && "$ag_shell" == *'data-nav="agents"'* ]]; then
  ok "GET /ui/agents serves the shell with the Agents nav entry"
else
  bad "GET /ui/agents did not serve the agents screen (LOCA-69 route missing?)"
fi
ag_css="$(curl -s --max-time 5 "$BASE/ui/app.css")"
ag_navpat='body\[data-screen="agents"\][[:space:]]+\.nav-item\[data-nav="agents"\]'
if [[ "$ag_css" =~ $ag_navpat ]]; then
  ok "the nav active-state CSS highlights the agents screen"
else
  bad "the nav active-state CSS misses the agents screen (its nav item never highlights)"
fi

# auth gate + cross-site guard on both endpoints (auth runs first, as always)
code="$(http_code GET "$BASE/api/agents")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/agents gets 401" \
                      || bad "unauthenticated /api/agents returned $code (want 401)"
code="$(http_code POST "$BASE/api/agents/select" -H 'Content-Type: application/json' --data '{"id":"claude-code"}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/agents/select gets 401" \
                       || bad "unauthenticated /api/agents/select returned $code (want 401)"
code="$(http_code POST "$BASE/api/agents/select" -H "$AUTH_WIZ" -H 'Content-Type: text/plain' --data 'id=claude-code')"
[[ "$code" == "415" ]] && ok "agents select without a JSON body gets 415" \
                       || bad "agents select without JSON returned $code (want 415)"

# the catalog on a fresh host: the three fixture adapters, availability live
# (stub-missing's binary is never on PATH), no pin yet
ag_get="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/agents")"
if [[ "$ag_get" == *'"ok":true'* && "$ag_get" == *'"configured":false'* \
      && "$ag_get" == *'"id":"claude-code","name":"Claude Code"'* \
      && "$ag_get" == *'"id":"stub-alt"'* && "$ag_get" == *'"id":"stub-missing"'* \
      && "$ag_get" == *'"available":false'* && "$ag_get" == *'stub-missing-agent'* ]]; then
  ok "GET /api/agents reports the fixture catalog with live availability"
else
  bad "fresh GET /api/agents wrong: $(printf '%s' "$ag_get" | head -c 240)"
fi

# the wizard's agent step over the API: the pick seeds agents.json (the
# wizard is the one surface allowed to create it) and records the step done
ag_ans="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"agent","answers":{"agent":"stub-alt"}}' "$BASE/api/setup/answer")"
ag_state="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/setup")"
if [[ "$ag_ans" == *'"ok":true'* \
      && "$ag_state" == *'"name":"agent"'*'"status":"done"'* ]] \
   && grep -q '"selected": "stub-alt"' "$CONF_DIR/agents.json" \
   && grep -q '"claude-code",' "$CONF_DIR/agents.json" \
   && grep -q '"\$schema-note"' "$CONF_DIR/agents.json"; then
  ok "wizard agent step over the API seeds agents.json and records done"
else
  bad "wizard agent answer wrong: $(printf '%s' "$ag_ans" | head -c 240)"
fi

# refusals land with the validator's own wording — the same refusals
# `agenty agents select` prints; nothing is written on either
ag_refuse() { # $1 = label, $2 = id, $3 = expected error fragment
  local label="$1" id="$2" frag="$3" resp code
  resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
    --data "{\"id\":\"$id\"}" "$BASE/api/agents/select")"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" \
    -H 'Content-Type: application/json' --data "{\"id\":\"$id\"}" "$BASE/api/agents/select")"
  if [[ "$code" == "400" && "$resp" == *"$frag"* ]]; then
    ok "refusal: agents select $label — 400 with a clear error"
  else
    bad "refusal agents select $label wrong (code=$code): $(printf '%s' "$resp" | head -c 160)"
  fi
}
ag_refuse "unknown id" "nope" "unknown agent id"
ag_refuse "unavailable id" "stub-missing" "not available"

# the happy pin: only "selected" changes — the candidates order and the note
# survive (the pin-only contract, LOCA-68, through the panel's face)
ag_sel="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"id":"claude-code"}' "$BASE/api/agents/select")"
ag_get2="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/agents")"
if [[ "$ag_sel" == *'"ok":true'* && "$ag_sel" == *'"id":"claude-code"'* \
      && "$ag_get2" == *'"selected":"claude-code"'* && "$ag_get2" == *'"resolved":"claude-code"'* ]] \
   && grep -q '"selected": "claude-code"' "$CONF_DIR/agents.json" \
   && grep -q '"stub-alt",' "$CONF_DIR/agents.json" \
   && grep -q '"stub-missing"' "$CONF_DIR/agents.json" \
   && grep -q '"\$schema-note"' "$CONF_DIR/agents.json"; then
  ok "POST /api/agents/select pins — only selected changes, candidates preserved"
else
  bad "agents select pin wrong: $(printf '%s' "$ag_sel" | head -c 240)"
fi

# ------------------------------------- LOCA-70: plugin fixture on the panel face
# The panel's catalog is the SAME registry the CLI reads (agentStepLoadView):
# a plugin dropped into the config dir shows with source "plugin" (AC1), and
# the shipped worked example stays inert even when present in the tree (the
# `_` rule — skipped before its meta.json is read). The fixture meta IS the
# shipped agents/_template/meta.json, filled in — the example doubles as the
# validation fixture (the CLI face of the same flow: tests/smoke.sh LOCA-68).
cp -r "$ROOT/agents/_template" "$SUITE/agents/_template"
ag_tpl="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/agents")"
if [[ "$ag_tpl" == *'"ok":true'* ]] && ! grep -q 'my-agent\|_template' <<<"$ag_tpl"; then
  ok "GET /api/agents: the inert _template example never enters the catalog (LOCA-70)"
else
  bad "GET /api/agents leaked the _template example: $(printf '%s' "$ag_tpl" | head -c 240)"
fi
mkdir -p "$CONF_DIR/agents/template-fixture"
printf '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "tplagent 0.0.0"; fi\nexit 0\n' > "$SUITE/bin/tplagent"
chmod +x "$SUITE/bin/tplagent"
python3 - "$ROOT/agents/_template/meta.json" "$CONF_DIR/agents/template-fixture/meta.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
m["id"] = "template-fixture"
m["binary"] = "tplagent"
m["display-name"] = "Template Fixture"
json.dump(m, open(sys.argv[2], "w"), indent=2)
PY
ag_plug="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/agents")"
if [[ "$ag_plug" == *'"id":"template-fixture"'* && "$ag_plug" == *'"source":"plugin"'* \
      && "$ag_plug" == *'"available":true'* ]]; then
  ok "GET /api/agents reports the filled-in template as a plugin row (LOCA-70)"
else
  bad "GET /api/agents plugin row wrong: $(printf '%s' "$ag_plug" | head -c 240)"
fi

# ------------------------------------- LOCA-56: custom watchers panel face
# The UI-config face of the custom-watchers story (PLAN-custom-watchers §6):
# /api/watchers* rides the panel's session + JSON guard unchanged, every
# write goes through the CLI's one validator before anything lands, backups
# carry the panel's tag, and the screen is a real route with the design's
# nav entry (doop frame 13). The run checks below are engine-neutral: with
# no engine reachable the decision is a skip, with one it is a spawn — both
# record the attempt, and the dry run records nothing either way.
CW_CONF="$CONF_DIR/watchers.d/nightly-digest.conf"
CW_PROMPT="$CONF_DIR/watchers.d/nightly-digest.prompt.md"
CW_STATE="$HOME_DIR/.local/state/agenty/watchers/nightly-digest.json"

# the screen is a real route, and the shell carries the nav entry (the
# clock glyph between Watcher and MCP Servers, as designed)
cw_shell="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/ui/custom-watchers")"
if [[ "$(http_code GET "$BASE/ui/custom-watchers" -H "$AUTH_WIZ")" == "200" \
      && "$cw_shell" == *'data-screen="custom-watchers"'* \
      && "$cw_shell" == *'data-nav="custom-watchers"'* ]]; then
  ok "GET /ui/custom-watchers serves the shell with the Custom watchers nav entry"
else
  bad "GET /ui/custom-watchers did not serve the custom-watchers screen (LOCA-56 route missing?)"
fi
cw_css="$(curl -s --max-time 5 "$BASE/ui/app.css")"
cw_navpat='body\[data-screen="custom-watchers"\][[:space:]]+\.nav-item\[data-nav="custom-watchers"\]'
if [[ "$cw_css" =~ $cw_navpat ]]; then
  ok "the nav active-state CSS highlights the custom-watchers screen"
else
  bad "the nav active-state CSS misses the custom-watchers screen (its nav item never highlights)"
fi

# auth gate: every watchers endpoint, unauthenticated (the session guard
# carries over untouched — LOCA-30/31)
code="$(http_code GET "$BASE/api/watchers")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/watchers gets 401" \
                       || bad "unauthenticated /api/watchers returned $code (want 401)"
code="$(http_code POST "$BASE/api/watchers" -H 'Content-Type: application/json' --data '{}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/watchers gets 401" \
                       || bad "unauthenticated POST /api/watchers returned $code (want 401)"
code="$(http_code DELETE "$BASE/api/watchers/nightly-digest")"
[[ "$code" == "401" ]] && ok "unauthenticated DELETE /api/watchers/<name> gets 401" \
                       || bad "unauthenticated DELETE /api/watchers/<name> returned $code (want 401)"

# the cross-site guard covers the new mutations too (auth runs first)
code="$(http_code POST "$BASE/api/watchers" -H "$AUTH_WIZ" -H 'Content-Type: text/plain' --data 'name=x')"
[[ "$code" == "415" ]] && ok "watchers create without a JSON body gets 415" \
                       || bad "watchers create without JSON returned $code (want 415)"

# fresh host: no definitions, the list is an empty document with zero stats
cw_list="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/watchers")"
if [[ "$cw_list" == *'"ok":true'* && "$cw_list" == *'"watchers":[]'* \
      && "$cw_list" == *'"defined":0'* ]]; then
  ok "GET /api/watchers on a fresh host reports an empty list and zero stats"
else
  bad "fresh GET /api/watchers wrong: $(printf '%s' "$cw_list" | head -c 200)"
fi

# refusals land BEFORE anything is written, with the CLI's own reasons:
# reserved name, invalid schedule, missing DIR, nonexistent DIR, empty prompt
cw_refuse() { # $1 = label, $2 = json body, $3 = expected error fragment
  local label="$1" body="$2" frag="$3" resp code
  resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' --data "$body" "$BASE/api/watchers")"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' --data "$body" "$BASE/api/watchers")"
  if [[ "$code" == "400" && "$resp" == *"$frag"* && ! -e "$CW_CONF" ]]; then
    ok "refusal: $label — 400 with a clear error, nothing written"
  else
    bad "refusal $label wrong (code=$code): $(printf '%s' "$resp" | head -c 160)"
  fi
}
cw_refuse "reserved name" \
  '{"name":"task-rotation","schedule":"6h","dir":"'"$HOME_DIR"'/work/alpha","prompt":"x"}' 'reserved'
cw_refuse "invalid schedule" \
  '{"name":"nightly-digest","schedule":"every tuesday","dir":"'"$HOME_DIR"'/work/alpha","prompt":"x"}' 'SCHEDULE'
cw_refuse "missing DIR" \
  '{"name":"nightly-digest","schedule":"6h","prompt":"x"}' 'DIR'
cw_refuse "nonexistent DIR" \
  '{"name":"nightly-digest","schedule":"6h","dir":"'"$HOME_DIR"'/work/nowhere","prompt":"x"}' 'does not exist'
cw_refuse "empty prompt" \
  '{"name":"nightly-digest","schedule":"6h","dir":"'"$HOME_DIR"'/work/alpha","prompt":"   "}' 'prompt'

# create → list → read → run (dry) → run → edit → delete: the round trip
cw_create="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data "{\"name\":\"nightly-digest\",\"schedule\":\"daily 04:00\",\"dir\":\"$HOME_DIR/work/alpha\",\"prompt\":\"Summarize overnight changes.\n\"}" \
  "$BASE/api/watchers")"
if [[ "$cw_create" == *'"ok":true'* && -e "$CW_CONF" && -e "$CW_PROMPT" ]] \
   && grep -q '^SCHEDULE="daily 04:00"' "$CW_CONF" && grep -q "^DIR=$HOME_DIR/work/alpha" "$CW_CONF"; then
  ok "POST /api/watchers creates the conf + prompt, validated before writing"
else
  bad "create did not round-trip: $(printf '%s' "$cw_create" | head -c 200)"
fi

cw_list="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/watchers")"
if [[ "$cw_list" == *'"name":"nightly-digest"'* && "$cw_list" == *'"defined":1'* \
      && "$cw_list" == *'"enabled":1'* && "$cw_list" == *'"next":'* ]]; then
  ok "GET /api/watchers lists the definition with schedule, next-due and stats"
else
  bad "list after create wrong: $(printf '%s' "$cw_list" | head -c 200)"
fi

cw_one="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/watchers/nightly-digest")"
if [[ "$cw_one" == *'"ok":true'* && "$cw_one" == *'Summarize overnight changes.'* ]]; then
  ok "GET /api/watchers/<name> returns the definition with its prompt"
else
  bad "GET one did not return the prompt: $(printf '%s' "$cw_one" | head -c 200)"
fi

cw_dry="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"dry_run":true}' "$BASE/api/watchers/nightly-digest/run")"
if [[ "$cw_dry" == *'"ok":true'* && ! -e "$CW_STATE" ]] \
   && { [[ "$cw_dry" == *'"action":"skip"'* ]] || [[ "$cw_dry" == *'"action":"would-spawn"'* ]]; }; then
  ok "run (dry) decides and writes nothing — the state file stays absent"
else
  bad "dry run wrong (state written or no decision): $(printf '%s' "$cw_dry" | head -c 200)"
fi

cw_run="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"dry_run":false}' "$BASE/api/watchers/nightly-digest/run")"
if [[ "$cw_run" == *'"ok":true'* && -e "$CW_STATE" ]]; then
  ok "run records the attempt in the watcher's state file"
else
  bad "run left no state: $(printf '%s' "$cw_run" | head -c 200)"
fi

cw_put="$(curl -s --max-time 5 -X PUT -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"schedule":"daily 05:30"}' "$BASE/api/watchers/nightly-digest")"
if [[ "$cw_put" == *'"ok":true'* && "$cw_put" == *'"changed":["SCHEDULE"]'* ]] \
   && grep -q 'daily 05:30' "$CW_CONF" \
   && ls "$CONF_DIR/watchers.d/"nightly-digest.conf.bak-pre-panel-* >/dev/null 2>&1; then
  ok "PUT edits in place, revalidates and leaves a .bak-pre-panel-* backup"
else
  bad "PUT edit wrong: $(printf '%s' "$cw_put" | head -c 200)"
fi

# the untouched-conf baseline is taken AFTER the valid edit above — the
# check is "the invalid PUT changes nothing", so the reference has to be
# the file as the valid edit left it
cw_hash="$(sha256sum "$CW_CONF" | cut -d' ' -f1)"
cw_bad="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X PUT -H "$AUTH_WIZ" \
  -H 'Content-Type: application/json' --data '{"schedule":"every tuesday"}' \
  "$BASE/api/watchers/nightly-digest")"
cw_hash2="$(sha256sum "$CW_CONF" | cut -d' ' -f1)"
if [[ "$cw_bad" == "400" && "$cw_hash" == "$cw_hash2" ]]; then
  ok "PUT with an invalid schedule is 400 and the conf is untouched"
else
  bad "invalid PUT returned $cw_bad (want 400) or changed the conf"
fi
code="$(http_code PUT "$BASE/api/watchers/nightly-digest" -H "$AUTH_WIZ" \
  -H 'Content-Type: application/json' --data '{"bogus":1}')"
[[ "$code" == "400" ]] && ok "PUT with an unknown key is 400" \
                       || bad "unknown-key PUT returned $code (want 400)"

cw_del="$(curl -s --max-time 5 -X DELETE -H "$AUTH_WIZ" "$BASE/api/watchers/nightly-digest")"
if [[ "$cw_del" == *'"ok":true'* && ! -e "$CW_CONF" && ! -e "$CW_PROMPT" && -e "$CW_STATE" ]]; then
  ok "DELETE removes conf + prompt and keeps the state file for audit"
else
  bad "delete wrong: $(printf '%s' "$cw_del" | head -c 200)"
fi
code="$(http_code GET "$BASE/api/watchers/nightly-digest" -H "$AUTH_WIZ")"
[[ "$code" == "404" ]] && ok "GET of a removed watcher is 404" \
                       || bad "GET removed watcher returned $code (want 404)"

# ------------------------------------- LOCA-76: endpoints panel face
# The browser face of the endpoint registry (doop frame 20): the catalog with
# live reachability (the anthropic row is "unprobed" — a dial-only flavor is
# never faked), the pin through the CLI's own write path
# (endpointsPinSelection, allowCreate=false), the add through the CLI's add
# write (endpointsAddWrite — add never selects), and the wizard's engine step
# over the API in its endpoint shape. The registry is seeded HERE — after
# every earlier check — so nothing before this section sees a registry it did
# not ask for. A stub engine gives two rows an honest "ok" reach state (the
# suite is hermetic: no network, no live engine).
EP_PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
python3 -c '
import http.server, json, sys
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass
    def do_GET(self):
        b = json.dumps({"data": [{"id": "fixture-model-a"}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)
srv = http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H)
srv.serve_forever()
' "$EP_PORT" > "$SUITE/ep-stub.log" 2>&1 &
EP_STUB_PID=$!
for _ in $(seq 1 50); do
  [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$EP_PORT/v1/models")" == "200" ]] && break
  sleep 0.1
done
EP_URL="http://127.0.0.1:$EP_PORT"

printf '{\n  "$schema-note": "selected pins the endpoint; candidates = priority order; first reachable wins",\n  "candidates": ["stub-vllm", "mirror-gw", "keyed-gw", "dead-gw", "anthropic-x"],\n  "selected": "stub-vllm",\n  "endpoints": {\n    "stub-vllm": {"name": "Local vLLM", "flavor": "vllm", "base_url": "%s", "api_key_env": "", "model": ""},\n    "mirror-gw": {"name": "Mirror gateway", "flavor": "openai", "base_url": "%s", "api_key_env": "", "model": ""},\n    "keyed-gw": {"name": "Keyed gateway", "flavor": "openai", "base_url": "%s", "api_key_env": "SMOKE_EP_KEY", "model": ""},\n    "dead-gw": {"name": "Dead gateway", "flavor": "openai", "base_url": "http://127.0.0.1:9", "api_key_env": "", "model": ""},\n    "anthropic-x": {"name": "Anthropic API", "flavor": "anthropic", "base_url": "https://api.anthropic.com", "api_key_env": "", "model": ""}\n  }\n}\n' "$EP_URL" "$EP_URL" "$EP_URL" \
  > "$CONF_DIR/endpoints.json"

# the screen is a real route with its nav entry and active-state CSS
ep_shell="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/ui/endpoints")"
if [[ "$(http_code GET "$BASE/ui/endpoints" -H "$AUTH_WIZ")" == "200" \
      && "$ep_shell" == *'data-screen="endpoints"'* \
      && "$ep_shell" == *'data-nav="endpoints"'* ]]; then
  ok "GET /ui/endpoints serves the shell with the Endpoints nav entry"
else
  bad "GET /ui/endpoints did not serve the endpoints screen (LOCA-76 route missing?)"
fi
ep_css="$(curl -s --max-time 5 "$BASE/ui/app.css")"
ep_navpat='body\[data-screen="endpoints"\][[:space:]]+\.nav-item\[data-nav="endpoints"\]'
if [[ "$ep_css" =~ $ep_navpat ]]; then
  ok "the nav active-state CSS highlights the endpoints screen"
else
  bad "the nav active-state CSS misses the endpoints screen (its nav item never highlights)"
fi

# auth gate + cross-site guard on all three endpoints (auth runs first)
code="$(http_code GET "$BASE/api/endpoints")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/endpoints gets 401" \
                      || bad "unauthenticated /api/endpoints returned $code (want 401)"
code="$(http_code POST "$BASE/api/endpoints/select" -H 'Content-Type: application/json' --data '{"id":"mirror-gw"}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/endpoints/select gets 401" \
                      || bad "unauthenticated /api/endpoints/select returned $code (want 401)"
code="$(http_code POST "$BASE/api/endpoints/add" -H 'Content-Type: application/json' --data '{}')"
[[ "$code" == "401" ]] && ok "unauthenticated POST /api/endpoints/add gets 401" \
                      || bad "unauthenticated /api/endpoints/add returned $code (want 401)"
code="$(http_code POST "$BASE/api/endpoints/select" -H "$AUTH_WIZ" -H 'Content-Type: text/plain' --data 'id=mirror-gw')"
[[ "$code" == "415" ]] && ok "endpoints select without a JSON body gets 415" \
                      || bad "endpoints select without JSON returned $code (want 415)"

# the catalog document: every reach state the registry can hold, the selected
# mark and the candidate order — the screen renders from this doc alone
ep_get="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/endpoints")"
if [[ "$ep_get" == *'"ok":true'* && "$ep_get" == *'"selected":"stub-vllm"'* \
      && "$ep_get" == *'"reach":"ok"'* && "$ep_get" == *'"reach":"missing"'* \
      && "$ep_get" == *'"reach":"unreachable"'* && "$ep_get" == *'"reach":"unprobed"'* \
      && "$ep_get" == *'"id":"anthropic-x"'* \
      && "$ep_get" == *'"candidates":["stub-vllm","mirror-gw","keyed-gw","dead-gw","anthropic-x"]'* ]]; then
  ok "GET /api/endpoints reports the catalog with honest reach states"
else
  bad "fresh GET /api/endpoints wrong: $(printf '%s' "$ep_get" | head -c 300)"
fi

# refusals land with the pin path's own wording — the same refusals
# `agenty endpoints select` prints; nothing is written on any of them
ep_select_refuse() { # $1 = label, $2 = id, $3 = expected fragment
  local label="$1" id="$2" frag="$3" resp code
  resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
    --data "{\"id\":\"$id\"}" "$BASE/api/endpoints/select")"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" \
    -H 'Content-Type: application/json' --data "{\"id\":\"$id\"}" "$BASE/api/endpoints/select")"
  [[ "$code" == "400" && "$resp" == *"$frag"* ]] \
    && ok "$label" \
    || bad "$label wrong (code=$code): $(printf '%s' "$resp" | head -c 200)"
}
EP_BEFORE="$SUITE/ep.before"
cp "$CONF_DIR/endpoints.json" "$EP_BEFORE"
ep_select_refuse "endpoints select with an unknown id is refused" "no-such-ep" "unknown endpoint id"
ep_select_refuse "endpoints select with an unreachable id is refused" "dead-gw" "not usable"
ep_select_refuse "endpoints select with a missing key env is refused" "keyed-gw" "key env var"
if cmp -s "$EP_BEFORE" "$CONF_DIR/endpoints.json"; then
  ok "endpoints select refusals leave the registry byte-identical"
else
  bad "a refused select still touched endpoints.json"
fi

# the pin: mirror-gw (reachable, key-free) becomes the selection — the file
# and the re-rendered doc agree
ep_sel="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"id":"mirror-gw"}' "$BASE/api/endpoints/select")"
ep_sel_file_ok=1
grep -q '"selected": "mirror-gw"' "$CONF_DIR/endpoints.json" || ep_sel_file_ok=0
grep -q '"stub-vllm",' "$CONF_DIR/endpoints.json" || ep_sel_file_ok=0
grep -q '"\$schema-note"' "$CONF_DIR/endpoints.json" || ep_sel_file_ok=0
if [[ "$ep_sel" == *'"ok":true'* && "$ep_sel" == *'"selected":"mirror-gw"'* \
      && "$ep_sel_file_ok" == "1" ]]; then
  ok "endpoints select pins through the CLI write path (pin-only, file agrees)"
else
  bad "endpoints select wrong: $(printf '%s' "$ep_sel" | head -c 240)"
fi

# the add: shape refusals first (the registry parser's own patterns), then a
# duplicate, then a live add — merged into the registry, NOT selected
ep_add_refuse() { # $1 = label, $2 = body, $3 = expected fragment
  local label="$1" body="$2" frag="$3" resp code
  resp="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
    --data "$body" "$BASE/api/endpoints/add")"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X POST -H "$AUTH_WIZ" \
    -H 'Content-Type: application/json' --data "$body" "$BASE/api/endpoints/add")"
  [[ "$code" == "400" && "$resp" == *"$frag"* ]] \
    && ok "$label" \
    || bad "$label wrong (code=$code): $(printf '%s' "$resp" | head -c 200)"
}
ep_add_refuse "endpoints add with an unknown flavor is refused" \
  '{"id":"x","flavor":"gemini","base_url":"http://127.0.0.1:1"}' "unknown flavor"
# The key-env value must be invalid as an env var name WITHOUT being
# credential-shaped: the secrets-hygiene check scans tracked files for
# sk-… literals, so a realistic fake would fail that gate itself (2026-12-14,
# LOCA-76 red run). A space makes it plainly not-an-env-var.
ep_add_refuse "endpoints add with an invalid key env name is refused" \
  '{"id":"x","flavor":"vllm","base_url":"http://127.0.0.1:1","key_env":"MY KEY"}' "env var name"
ep_add_refuse "endpoints add with a dead URL is refused (live probe)" \
  '{"id":"x","flavor":"vllm","base_url":"http://127.0.0.1:1"}' "unreachable"
ep_add_refuse "endpoints add with a duplicate id is refused" \
  '{"id":"stub-vllm","flavor":"vllm","base_url":"'"$EP_URL"'"}' "already exists"

ep_added="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"id":"panel-added","flavor":"openai","base_url":"'"$EP_URL"'"}' "$BASE/api/endpoints/add")"
ep_cand_ok=1
python3 - "$CONF_DIR/endpoints.json" <<'PY' || ep_cand_ok=0
import json, sys
cfg = json.load(open(sys.argv[1]))
c = cfg["candidates"]
sys.exit(0 if (c[-1] == "panel-added" and len(c) == 6 and cfg["selected"] == "mirror-gw") else 1)
PY
ep_added_file_ok=1
grep -q '"panel-added"' "$CONF_DIR/endpoints.json" || ep_added_file_ok=0
grep -q '"selected": "mirror-gw"' "$CONF_DIR/endpoints.json" || ep_added_file_ok=0
if [[ "$ep_added" == *'"ok":true'* \
      && "$ep_added_file_ok" == "1" && "$ep_cand_ok" == "1" ]]; then
  ok "endpoints add merges the entry (appended to candidates) and never selects"
else
  bad "endpoints add wrong: $(printf '%s' "$ep_added" | head -c 240)"
fi

# the wizard's engine step over the API in its endpoint shape: the pick pins
# and records the step done (the wizard is the one surface allowed to create
# the file — here it already exists, so this is the pin path proper)
ep_wiz="$(curl -s --max-time 5 -X POST -H "$AUTH_WIZ" -H 'Content-Type: application/json' \
  --data '{"step":"engine","answers":{"endpoint":"stub-vllm"}}' "$BASE/api/setup/answer")"
ep_wiz_state="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/setup")"
ep_wiz_file_ok=1
grep -q '"selected": "stub-vllm"' "$CONF_DIR/endpoints.json" || ep_wiz_file_ok=0
if [[ "$ep_wiz" == *'"ok":true'* \
      && "$ep_wiz_file_ok" == "1" \
      && "$ep_wiz_state" == *'"name":"engine"'*'"status":"done"'* \
      && "$ep_wiz_state" == *'"endpoint":"stub-vllm"'* ]]; then
  ok "wizard engine step over the API pins the endpoint and records done"
else
  bad "wizard engine answer wrong: $(printf '%s' "$ep_wiz" | head -c 240)"
fi

# one file, one resolver: the status screen's engine block names the same
# endpoint the panel just pinned (the doc has carried endpoint_id since LOCA-74)
ep_status="$(curl -s --max-time 5 -H "$AUTH_WIZ" "$BASE/api/status")"
if [[ "$ep_status" == *'"endpoint_id":"stub-vllm"'* && "$ep_status" == *'"flavor":"vllm"'* ]]; then
  ok "the status screen names the resolved endpoint the panel pinned (one resolver)"
else
  bad "status engine block does not name the pinned endpoint: $(printf '%s' "$ep_status" | head -c 200)"
fi
kill "$EP_STUB_PID" 2>/dev/null || true

# -------------------------------------- LOCA-154: catalog screens e2e
# The screens drive the panel API the way the CLI does; these checks pin the
# HTTP face end to end: the screen routes + nav entries, the auth gate and
# the JSON guard on the new routes, the copy-on-write overlay (seed byte-
# identical), the compose preview's byte-for-byte agreement with
# `agenty workflows compose`, attach/detach, delete-reveals-seed and the
# shipped-only refusal. The user catalog is $CONF_DIR/{workflows,skills};
# the seeds are the fixtures under $SUITE/share/agenty (exe-relative — the
# installed layout). A fresh sign-in drives the section: the wizard section
# above re-ran setup, and a token issued now is the honest one to use.
cat_login="$(curl -s --max-time 5 -X POST "$BASE/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
CAT_AUTH="Authorization: Bearer $(json_get "$cat_login" token)"
if [[ -z "$CAT_AUTH" ]]; then
  bad "catalog e2e could not sign in: $(printf '%s' "$cat_login" | head -c 160)"
fi

# the two screens: route 200 + marked shell + nav entry, and the active-state
# CSS row the LOCA-43 lesson demands (a nav item without its row never
# highlights)
cat_css="$(curl -s --max-time 5 "$BASE/ui/app.css")"
for cs in workflows skills; do
  cs_shell="$(curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/ui/$cs")"
  if [[ "$(http_code GET "$BASE/ui/$cs" -H "$CAT_AUTH")" == "200" \
        && "$cs_shell" == *"data-screen=\"$cs\""* \
        && "$cs_shell" == *"data-nav=\"$cs\""* ]]; then
    ok "GET /ui/$cs serves the shell with the $cs nav entry"
  else
    bad "GET /ui/$cs did not serve the $cs screen (LOCA-154 route missing?)"
  fi
  # the pattern lives in a variable: an inline =~ pattern would have its
  # quotes stripped by bash (the same trap the tools check at the top notes)
  cat_navpat="body\\[data-screen=\"$cs\"\\][[:space:]]+\\.nav-item\\[data-nav=\"$cs\"\\]"
  if [[ "$cat_css" =~ $cat_navpat ]]; then
    ok "the nav active-state CSS highlights the $cs screen"
  else
    bad "the nav active-state CSS misses the $cs screen (its nav item never highlights)"
  fi
done

# auth gate on representative faces of every route group (the Go suite pins
# all eleven; the e2e pins the gate through the real mux) + the JSON guard
code="$(http_code GET "$BASE/api/workflows")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/workflows gets 401" \
                      || bad "unauthenticated GET /api/workflows returned $code (want 401)"
code="$(http_code PUT "$BASE/api/workflows/worker" -H 'Content-Type: application/json' --data '{"description":"x"}')"
[[ "$code" == "401" ]] && ok "unauthenticated PUT /api/workflows gets 401" \
                      || bad "unauthenticated PUT /api/workflows returned $code (want 401)"
code="$(http_code DELETE "$BASE/api/skills/git-flow")"
[[ "$code" == "401" ]] && ok "unauthenticated DELETE /api/skills gets 401" \
                      || bad "unauthenticated DELETE /api/skills returned $code (want 401)"
code="$(http_code POST "$BASE/api/workflows/worker/attach" -H 'Content-Type: application/json' --data '{"skill":"release"}')"
[[ "$code" == "401" ]] && ok "unauthenticated attach gets 401" \
                      || bad "unauthenticated attach returned $code (want 401)"
code="$(http_code PUT "$BASE/api/workflows/worker" -H "$CAT_AUTH" -H 'Content-Type: text/plain' --data 'name: worker')"
[[ "$code" == "415" ]] && ok "PUT /api/workflows without a JSON body gets 415" \
                      || bad "non-JSON catalog PUT returned $code (want 415)"
code="$(http_code POST "$BASE/api/workflows/worker/attach" -H "$CAT_AUTH" -H 'Content-Type: text/plain' --data 'skill=release')"
[[ "$code" == "415" ]] && ok "attach without a JSON body gets 415" \
                      || bad "non-JSON attach returned $code (want 415)"

# the lists: shipped seeds with their extends chains, and the skills'
# used-by chains (review inherits git-flow through worker)
wf_list="$(curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workflows")"
if [[ "$wf_list" == *'"ok":true'* && "$wf_list" == *'"name":"worker"'* \
      && "$wf_list" == *'"source":"shipped"'* && "$wf_list" == *'"extends_chain":"worker"'* \
      && "$wf_list" == *'"name":"review"'* ]]; then
  ok "GET /api/workflows lists the shipped seeds with extends chains"
else
  bad "GET /api/workflows wrong: $(printf '%s' "$wf_list" | head -c 240)"
fi
sk_list="$(curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/skills")"
if [[ "$sk_list" == *'"ok":true'* && "$sk_list" == *'"name":"git-flow"'* \
      && "$sk_list" == *'"used_by":["review","worker"]'* ]]; then
  ok "GET /api/skills lists the seeds with the inheriting used-by chain"
else
  bad "GET /api/skills wrong: $(printf '%s' "$sk_list" | head -c 240)"
fi
sk_one="$(curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/skills/git-flow")"
[[ "$sk_one" == *'copies it into'* ]] \
  && ok "GET /api/skills/git-flow carries the shipped-seed overlay note" \
  || bad "shipped skill detail lacks the overlay note: $(printf '%s' "$sk_one" | head -c 200)"

# --------------------------------------- LOCA-217: worker-type face e2e
# GET /api/workers — the registry's panel face behind the Workflows
# screen's Worker types card (doop frame 56): the shipped task-rotation
# type with both links resolved, and a user entry whose resume link names
# a workflow the catalog does not carry — reflected as a per-link missing
# mark AND a problem line naming the file (the CLI's honesty rule on this
# face). The user entry is written after the panel launched: the catalog
# resolves per request, so it lands without a restart.
code="$(http_code GET "$BASE/api/workers")"
[[ "$code" == "401" ]] && ok "unauthenticated GET /api/workers gets 401" \
                      || bad "unauthenticated GET /api/workers returned $code (want 401)"
mkdir -p "$CONF_DIR/workers"
cat > "$CONF_DIR/workers/night-review.md" <<'MD'
---
display-name: Night review
workflows:
  - pull: worker
  - resume: review-night
---
MD
wk_file="$SUITE/cat-workers.json"
curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workers" > "$wk_file"
if python3 - "$wk_file" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
w = doc.get("workers") or []
by = {x["name"]: x for x in w}
tr = by.get("task-rotation")
nr = by.get("night-review")
good = doc.get("ok") is True and len(w) == 2
good = good and tr is not None and tr["source"] == "shipped"
good = good and [(l["mode"], l["workflow"], l["missing"]) for l in (tr or {}).get("links", [])] \
    == [("pull", "worker", False), ("resume", "worker-resume", False)]
good = good and nr is not None and nr["source"] == "user"
good = good and [l["missing"] for l in (nr or {}).get("links", [])] == [False, True]
good = good and any("review-night" in p and "night-review.md" in p for p in doc.get("problems") or [])
sys.exit(0 if good else 1)
PY
then
  ok "GET /api/workers reflects the shipped type, the user entry and the broken link"
else
  bad "GET /api/workers wrong: $(head -c 240 "$wk_file")"
fi

# the copy-on-write overlay (acceptance criterion 3, end to end): a PUT on a
# shipped name writes the user catalog with the seed's fields merged in, and
# the seed file stays byte-identical
seed_w="$SUITE/share/agenty/workflows/worker.md"
seed_hash_before="$(sha256sum "$seed_w" | cut -d' ' -f1)"
ov_resp="$(curl -s --max-time 5 -X PUT -H "$CAT_AUTH" -H 'Content-Type: application/json' \
  --data '{"description":"changed worker"}' -w '\n%{http_code}' "$BASE/api/workflows/worker")"
ov_code="${ov_resp##*$'\n'}"
ov_body="${ov_resp%$'\n'*}"
if [[ "$ov_code" == "200" && "$ov_body" == *'"ok":true'* && "$ov_body" == *'"where":"user overlay"'* ]] \
   && grep -q 'description: changed worker' "$CONF_DIR/workflows/worker.md" \
   && grep -q 'Base body of the worker workflow.' "$CONF_DIR/workflows/worker.md" \
   && grep -q -- '- git-flow' "$CONF_DIR/workflows/worker.md"; then
  ok "PUT on a shipped name writes the user overlay, the seed's fields merged in"
else
  bad "overlay PUT wrong (code=$ov_code): $(printf '%s' "$ov_body" | head -c 240)"
fi
seed_hash_after="$(sha256sum "$seed_w" | cut -d' ' -f1)"
[[ "$seed_hash_before" == "$seed_hash_after" ]] \
  && ok "the shipped seed stays byte-identical through the overlay write" \
  || bad "the overlay write touched the seed file"

# the compose preview IS the CLI's compose, byte for byte (acceptance
# criterion 4): the API's text + the CLI's count/source footer agree, and
# the sections carry the engine's own labels
comp_file="$SUITE/cat-compose.json"
cli_file="$SUITE/cat-compose.cli"
curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workflows/worker/compose" > "$comp_file"
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" \
  "$SUITE/bin/agenty" workflows compose worker > "$cli_file" 2>&1
if python3 - "$comp_file" "$cli_file" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
text = doc["text"]
footer = f"{len(text)} chars · workflow worker ({doc['source']})"
expected = text + "\n\n" + footer + "\n"
actual = open(sys.argv[2], encoding="utf-8").read()
sys.exit(0 if actual == expected else 1)
PY
then
  ok "GET /api/workflows/worker/compose matches 'agenty workflows compose worker' byte for byte"
else
  bad "compose preview diverges from the CLI output: $(printf '%s' "$cli_file" | head -c 200)"
fi
if grep -q 'BASE — WORKER.MD' "$comp_file" && grep -q 'SKILL — GIT-FLOW' "$comp_file"; then
  ok "the compose sections carry the engine's own labels"
else
  bad "compose sections lack the labelled walk: $(printf '%s' "$comp_file" | head -c 200)"
fi

# attach through the API grows the compose; detach reverses it exactly
att_resp="$(curl -s --max-time 5 -X POST -H "$CAT_AUTH" -H 'Content-Type: application/json' \
  --data '{"skill":"release"}' -w '\n%{http_code}' "$BASE/api/workflows/worker/attach")"
att_code="${att_resp##*$'\n'}"
att_body="${att_resp%$'\n'*}"
curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workflows/worker/compose" > "$SUITE/cat-compose2.json"
if [[ "$att_code" == "200" && "$att_body" == *"attached 'release' to 'worker'"* ]] \
   && grep -q 'Cut releases from main only.' "$SUITE/cat-compose2.json"; then
  ok "attach writes the overlay and the compose grows by the skill"
else
  bad "attach wrong (code=$att_code): $(printf '%s' "$att_body" | head -c 240)"
fi
det_resp="$(curl -s --max-time 5 -X POST -H "$CAT_AUTH" -H 'Content-Type: application/json' \
  --data '{"skill":"release"}' -w '\n%{http_code}' "$BASE/api/workflows/worker/detach")"
det_code="${det_resp##*$'\n'}"
det_body="${det_resp%$'\n'*}"
curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workflows/worker/compose" > "$SUITE/cat-compose3.json"
if [[ "$det_code" == "200" && "$det_body" == *"detached 'release' from 'worker'"* ]] \
   && cmp -s "$comp_file" "$SUITE/cat-compose3.json"; then
  ok "detach reverses the attach exactly (the compose returns to its bytes)"
else
  bad "detach wrong (code=$det_code): $(printf '%s' "$det_body" | head -c 240)"
fi

# delete through the API removes the overlay and reveals the untouched seed;
# a shipped-only entry is never deleted (the CLI's own wording)
del_resp="$(curl -s --max-time 5 -X DELETE -H "$CAT_AUTH" -w '\n%{http_code}' "$BASE/api/workflows/worker")"
del_code="${del_resp##*$'\n'}"
del_body="${del_resp%$'\n'*}"
wf_after="$(curl -s --max-time 5 -H "$CAT_AUTH" "$BASE/api/workflows/worker")"
seed_hash_final="$(sha256sum "$seed_w" | cut -d' ' -f1)"
if [[ "$del_code" == "200" && "$del_body" == *'"ok":true'* ]] \
   && [[ ! -e "$CONF_DIR/workflows/worker.md" ]] \
   && [[ "$wf_after" == *'"source":"shipped"'* ]] \
   && [[ "$seed_hash_final" == "$seed_hash_before" ]]; then
  ok "delete removes the overlay and reveals the untouched seed"
else
  bad "delete wrong (code=$del_code): $(printf '%s' "$del_body" | head -c 240)"
fi
ref_resp="$(curl -s --max-time 5 -X DELETE -H "$CAT_AUTH" -w '\n%{http_code}' "$BASE/api/workflows/review")"
ref_code="${ref_resp##*$'\n'}"
ref_body="${ref_resp%$'\n'*}"
[[ "$ref_code" == "400" && "$ref_body" == *'shipped seeds are never deleted'* ]] \
  && ok "deleting a shipped-only workflow is refused with the CLI's wording" \
  || bad "shipped-only delete returned $ref_code: $(printf '%s' "$ref_body" | head -c 200)"

# create through the API: an unknown name PUT lands in the user catalog;
# an unknown name on a read face is the engine's own 404
new_resp="$(curl -s --max-time 5 -X PUT -H "$CAT_AUTH" -H 'Content-Type: application/json' \
  --data '{"description":"my own","body":"My body."}' -w '\n%{http_code}' "$BASE/api/workflows/mine")"
new_code="${new_resp##*$'\n'}"
new_body="${new_resp%$'\n'*}"
if [[ "$new_code" == "200" && "$new_body" == *'"ok":true'* && "$new_body" == *'"where":"user catalog"'* ]] \
   && grep -q 'My body.' "$CONF_DIR/workflows/mine.md"; then
  ok "PUT on a new name creates the user entry"
else
  bad "create wrong (code=$new_code): $(printf '%s' "$new_body" | head -c 240)"
fi
code="$(http_code GET "$BASE/api/workflows/nope" -H "$CAT_AUTH")"
[[ "$code" == "404" ]] && ok "an unknown workflow name is 404" \
                      || bad "unknown workflow name returned $code (want 404)"

# ------------------------------------- LOCA-251: the audit face e2e
# The browser half of the findings store the CLI owns (doop frames 57-59):
# the seven routes behind the same auth and JSON guard as every other panel
# route, the findings list in the CLI's own order with the unseen count the
# sidebar badge reads, the apply flow's end states (applied, stale, no patch,
# unknown id), the dismiss, and the schedule card's round trip through the
# line-preserving writer — comments, untouched keys and an operator's own
# unknown key included, agreeing with the scheduler's own reader.
#
# The pass itself is NOT run here: `agenty audit scan` needs an engine and an
# agent (audit.sh owns that fixture), so this section pins the scan route's
# own contract — the gate, the JSON guard and the polled state's shape — and
# leaves the pass to the CLI suites.
#
# Hermeticity: a second panel instance on its own port, launched with
# AGENTY_AUDIT_REPO pointing at a throwaway git repo built here, so an apply
# can never reach the real tree even though the suite runs inside it. The two
# git-dependent checks skip when git is not on PATH; the rest still run.
AU251PORT="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
AU251="http://127.0.0.1:$AU251PORT"
AU251_STORE="$HOME_DIR/.local/state/agenty/audit"
AU251_CONF="$CONF_DIR/audit.conf"
REPO251="$SUITE/repo251"
mkdir -p "$AU251_STORE/patches"

# the throwaway apply target: one committed file, a real patch (git's own
# diff) and one whose context is not in the file
HAVE_GIT251=1
command -v git >/dev/null 2>&1 || HAVE_GIT251=0
if [[ "$HAVE_GIT251" == "1" ]]; then
  mkdir -p "$REPO251"
  git_fx() { local -a _e=(env); local _v
    for _v in GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
             GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
             GIT_PREFIX GIT_CONFIG_PARAMETERS; do _e+=(-u "$_v"); done
    "${_e[@]}" git "$@"; }
  git_fx -C "$REPO251" init -q 2>/dev/null || git_fx -C "$REPO251" init
  git_fx -C "$REPO251" config user.email audit@test
  git_fx -C "$REPO251" config user.name audit
  printf 'default=model-old\n' > "$REPO251/app.conf"
  git_fx -C "$REPO251" add app.conf
  git_fx -C "$REPO251" commit -qm seed
  sed -i 's/model-old/model-new/' "$REPO251/app.conf"
  git_fx -C "$REPO251" diff > "$SUITE/apply251.patch"
  git_fx -C "$REPO251" checkout -- app.conf
  printf -- '--- a/app.conf\n+++ b/app.conf\n@@ -1 +1 @@\n-this line is not in the file\n+replacement\n' > "$SUITE/stale251.patch"
  cp "$SUITE/apply251.patch"  "$AU251_STORE/patches/f-ap.patch"
  cp "$SUITE/stale251.patch"  "$AU251_STORE/patches/f-st.patch"
fi

# the store fixture: findings spread over the three severities and nine
# timestamps so the order is unambiguous, two of them carrying patches, one
# with none, one already dismissed, plus a malformed line
au_mkfinding() { # id area severity title status ts [patch]
  python3 - "$@" <<'PY'
import json, sys
i, area, sev, title, status, ts = sys.argv[1:7]
patch = sys.argv[7] if len(sys.argv) > 7 else ""
print(json.dumps({
    "id": i, "scan_id": "scan-panel251", "ts": ts, "area": area,
    "severity": sev, "title": title, "detail": "panel fixture for " + i,
    "action": {"text": "panel fixture action for " + i, "patch": patch},
    "status": status,
}))
PY
}
au_status() { # id — the finding's stored status
  python3 - "$AU251_STORE/findings.jsonl" "$1" <<'PY'
import json, sys
for ln in open(sys.argv[1]):
    ln = ln.strip()
    if not ln:
        continue
    try:
        f = json.loads(ln)
    except ValueError:
        continue
    if f.get("id") == sys.argv[2]:
        print(f.get("status", ""))
        break
PY
}
{
  au_mkfinding f-e2 config  error   "endpoint default model is gone" new      "2026-12-29T10:00:00Z"
  au_mkfinding f-e1 config  error   "watcher cadence past advice"    new      "2026-12-29T09:00:00Z"
  au_mkfinding f-w2 prompts warning "prompt surface past length"     new      "2026-12-29T09:20:00Z"
  au_mkfinding f-w1 prompts warning "doc drift in the guide"         new      "2026-12-29T07:00:00Z"
  au_mkfinding f-i1 repo    info    "working tree carries edits"     new      "2026-12-29T08:30:00Z"
  au_mkfinding f-ap config  error   "app.conf keeps a dead default"   new     "2026-12-29T08:00:00Z" "patches/f-ap.patch"
  au_mkfinding f-st config  error   "patch that cannot apply"          new     "2026-12-29T07:30:00Z" "patches/f-st.patch"
  au_mkfinding f-np config  warning "informational only"              new      "2026-12-29T06:00:00Z"
  au_mkfinding f-dm config  info    "already dismissed"             dismissed "2026-12-29T05:00:00Z"
  printf '{"id":"f-bad","scan_id":"scan-panel251","ts":"2026-12-29T08:00:00Z","area":"kitchen","severity":"warning","title":"bad area","detail":"","action":{"text":"","patch":""},"status":"new"}\n'
} > "$AU251_STORE/findings.jsonl"

# the schedule conf fixture: the template's shape, one comment the operator
# kept and one key that is not ours — the writer must carry all of it
cat > "$AU251_CONF" <<'CONF'
# audit.conf — self-monitoring scheduler configuration (LOCA-250).
#
# A comment the operator kept from the template.
AUDIT_ON_CALENDAR="*-*-* 04:00:00"
AUDIT_IDLE_SAMPLES=10
AUDIT_RETRY_MIN=30
AUDIT_RETRY_WINDOW_MIN=480
# an unknown key is the operator's — the writer must carry it
AUDIT_SOMETHING_ELSE=keep-me
CONF

# the second instance: its own port, its own apply target
env -i HOME="$HOME_DIR" PATH="$SUITE/bin:/usr/bin:/bin" \
  PANEL_PORT="$AU251PORT" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
  AGENTY_AUDIT_REPO="$REPO251" \
  "$SUITE/bin/agenty" panel > "$SUITE/panel6.log" 2>&1 &
AU251_PID=$!
au251_ready=0
for i in $(seq 1 50); do
  if ! kill -0 "$AU251_PID" 2>/dev/null; then break; fi
  if [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$AU251/api/health" 2>/dev/null)" == "200" ]]; then
    au251_ready=1; break
  fi
  sleep 0.1
done
if [[ "$au251_ready" != "1" ]]; then
  bad "LOCA-251 audit panel did not become ready:$(sed -n '1,6p' "$SUITE/panel6.log" | sed 's/^/ | /' | tr '\n' ';')"
fi
au251_login="$(curl -s --max-time 5 -X POST "$AU251/api/login" \
  -H 'Content-Type: application/json' \
  --data "{\"username\":\"$MACHINE_USER\",\"password\":\"$SMOKE_PW\"}")"
AU251_AUTH="Authorization: Bearer $(json_get "$au251_login" token)"
if [[ -z "$AU251_AUTH" ]]; then
  bad "LOCA-251 could not sign in: $(printf '%s' "$au251_login" | head -c 160)"
fi

# (1) the gate: every audit route refuses an unauthenticated caller — and an
#     unauthenticated POST /api/audit/scan must not spawn a pass either
au_gate_fail=""
while read -r m p; do
  [[ -z "$m" ]] && continue
  [[ "$(http_code "$m" "$AU251$p")" == "401" ]] || au_gate_fail="$au_gate_fail $m$p"
done <<'ROUTES'
GET /api/audit/findings
POST /api/audit/scan
GET /api/audit/scan
POST /api/audit/apply
POST /api/audit/dismiss
GET /api/config/audit
PUT /api/config/audit
ROUTES
if [[ -z "$au_gate_fail" ]]; then
  ok "all seven audit routes refuse an unauthenticated caller (401)"
else
  bad "audit routes answered without a session:$au_gate_fail"
fi

# (2) the JSON guard on the write routes — a non-JSON body never reaches the
#     handler (and never starts a pass)
for gp in "POST /api/audit/apply" "POST /api/audit/scan" "PUT /api/config/audit"; do
  gpm="${gp%% *}"; gpp="${gp##* }"
  code="$(http_code "$gpm" "$AU251$gpp" -H "$AU251_AUTH" -H 'Content-Type: text/plain' --data 'x=1')"
  [[ "$code" == "415" ]] && ok "$gpm $gpp without a JSON body gets 415" \
                         || bad "$gpm $gpp without a JSON body returned $code (want 415)"
done

# (3) the list: the CLI's order (severity groups worst-first, newest inside a
#     group), the counts the stat cards read, the unseen count the badge
#     reads, and the malformed line reported instead of swallowed
au_list="$(curl -s --max-time 5 -H "$AU251_AUTH" "$AU251/api/audit/findings")"
au_list_err="$(printf '%s' "$au_list" | python3 -c '
import sys, json
d = json.load(sys.stdin)
ids = [f["id"] for f in d["findings"]]
want = ["f-e2","f-e1","f-ap","f-st","f-w2","f-w1","f-np","f-i1","f-dm"]
assert d["ok"] is True, d
assert ids == want, "order %s != %s" % (ids, want)
assert d["unseen"] == 8, "unseen %s" % d["unseen"]
c = d["counts"]
assert (c["error"], c["warning"], c["info"], c["new"]) == (4, 3, 2, 8), c
assert len(d["malformed"]) == 1, d["malformed"]
assert "f-bad" in d["malformed"][0].get("Raw", ""), d["malformed"]
assert d["last_scan"] is None, d["last_scan"]
' 2>&1)"
if [[ -z "$au_list_err" ]]; then
  ok "GET /api/audit/findings: severity order, counts, unseen and the malformed line"
else
  bad "findings list wrong: $au_list_err | $(printf '%s' "$au_list" | head -c 200)"
fi

# (4) ?full=1 inlines the stored patch's text — the detail view's diff — and
#     only for the findings that carry one
au_full="$(curl -s --max-time 5 -H "$AU251_AUTH" "$AU251/api/audit/findings?full=1")"
au_full_err="$(printf '%s' "$au_full" | python3 -c '
import sys, json
d = json.load(sys.stdin)
text = {f["id"]: f.get("patch_text", "") for f in d["findings"] if f.get("action", {}).get("patch")}
assert "model-new" in text.get("f-ap", ""), sorted(text)
assert "not in the file" in text.get("f-st", ""), sorted(text)
assert all("patch_text" not in f for f in d["findings"] if not f.get("action", {}).get("patch"))
' 2>&1)"
if [[ -z "$au_full_err" ]]; then
  ok "?full=1 inlines the patch text for the findings that carry one"
else
  bad "full findings wrong: $au_full_err | $(printf '%s' "$au_full" | head -c 200)"
fi

# (5) the apply flow's refusals first — both answer before any git call
code="$(http_code POST "$AU251/api/audit/apply" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{"id":"f-nope"}')"
[[ "$code" == "404" ]] && ok "an unknown finding id is 404" \
                       || bad "unknown finding id returned $code (want 404)"
code="$(http_code POST "$AU251/api/audit/apply" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{"id":"f-np"}')"
[[ "$code" == "409" ]] && ok "a finding with no patch is refused (409)" \
                       || bad "no-patch apply returned $code (want 409)"
code="$(http_code POST "$AU251/api/audit/apply" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{}')"
[[ "$code" == "400" ]] && ok "an apply without an id is 400" \
                       || bad "id-less apply returned $code (want 400)"

if [[ "$HAVE_GIT251" == "1" ]]; then
  # the success path: the check gate, then the apply, then the record — and
  # the patch file is LEFT IN PLACE (the CLI's own guarantee)
  au_ap="$(curl -s --max-time 30 -X POST "$AU251/api/audit/apply" -H "$AU251_AUTH" \
    -H 'Content-Type: application/json' --data '{"id":"f-ap"}')"
  au_ap_err="$(printf '%s' "$au_ap" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
assert d["state"] == "applied", d
assert d["id"] == "f-ap", d
' 2>&1)"
  if [[ -z "$au_ap_err" ]] && grep -q 'model-new' "$REPO251/app.conf"; then
    ok "POST /api/audit/apply runs git apply --check then applies the patch"
  else
    bad "apply success path: $au_ap_err file=[$(cat "$REPO251/app.conf" 2>/dev/null)]"
  fi
  [[ "$(au_status f-ap)" == "applied" ]] \
    && ok "a successful apply records the finding applied" \
    || bad "finding status after apply = $(au_status f-ap), want applied"
  [[ -f "$AU251_STORE/patches/f-ap.patch" ]] \
    && ok "the patch file is left in place after a successful apply" \
    || bad "the patch file vanished after apply"

  # the stale end state: a patch that no longer applies changes nothing and
  # says so (frame 58's stale row) — 409 with state "stale", never a 500
  au_before251="$(cat "$REPO251/app.conf")"
  au_stale="$(curl -s --max-time 30 -X POST "$AU251/api/audit/apply" -H "$AU251_AUTH" \
    -H 'Content-Type: application/json' --data '{"id":"f-st"}' -w '\n%{http_code}')"
  au_stale_code="${au_stale##*$'\n'}"
  au_stale_body="${au_stale%$'\n'*}"
  if [[ "$au_stale_code" == "409" ]] && grep -q '"state":"stale"' <<<"$au_stale_body" \
     && [[ "$(cat "$REPO251/app.conf")" == "$au_before251" ]]; then
    ok "a patch that fails git apply --check is refused as stale and changes nothing"
  else
    bad "stale apply: code=$au_stale_code body=$(printf '%s' "$au_stale_body" | head -c 200)"
  fi
  [[ "$(au_status f-st)" == "new" ]] \
    && ok "a failed check records nothing (the finding stays new)" \
    || bad "finding status after a failed check = $(au_status f-st), want new"
else
  skip "the git apply e2e (applied + stale)" "no git on PATH"
fi

# (6) the dismiss records "seen, not doing"
au_dm="$(curl -s --max-time 5 -X POST "$AU251/api/audit/dismiss" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{"id":"f-i1"}')"
au_dm_err="$(printf '%s' "$au_dm" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True and d["status"] == "dismissed", d
' 2>&1)"
if [[ -z "$au_dm_err" ]] && [[ "$(au_status f-i1)" == "dismissed" ]]; then
  ok "POST /api/audit/dismiss records the finding dismissed"
else
  bad "dismiss wrong: $au_dm_err status=$(au_status f-i1)"
fi

# (7) ?mark=seen is the CLI's list behaviour: everything new moves to seen
#     (the badge clears) and the answer says how many moved
au_seen="$(curl -s --max-time 5 -H "$AU251_AUTH" "$AU251/api/audit/findings?mark=seen")"
au_seen_err="$(printf '%s' "$au_seen" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["moved"] >= 1, d["moved"]
assert d["unseen"] == 0, d["unseen"]
' 2>&1)"
if [[ -z "$au_seen_err" ]]; then
  ok "?mark=seen moves everything new and clears the unseen count"
else
  bad "mark=seen wrong: $au_seen_err | $(printf '%s' "$au_seen" | head -c 200)"
fi

# (8) the scan route's own contract: the polled state is honest when no pass
#     has run (the pass itself is audit.sh's — see the section header)
au_scan="$(curl -s --max-time 5 -H "$AU251_AUTH" "$AU251/api/audit/scan")"
au_scan_err="$(printf '%s' "$au_scan" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
assert d["running"] is False, d
assert "last" in d, d
' 2>&1)"
if [[ -z "$au_scan_err" ]]; then
  ok "GET /api/audit/scan reports the polled state honestly (no pass running)"
else
  bad "scan state wrong: $au_scan_err | $(printf '%s' "$au_scan" | head -c 200)"
fi

# (9) the schedule card's conf face: the read reports the knobs and the
#     cadence the scheduler itself reads, the save is the line-preserving
#     writer, and what comes back parses through the scheduler's OWN reader
au_conf="$(curl -s --max-time 5 -H "$AU251_AUTH" "$AU251/api/config/audit")"
au_conf_err="$(printf '%s' "$au_conf" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
keys = d["keys"]
for k in ("AUDIT_ON_CALENDAR","AUDIT_IDLE_SAMPLES","AUDIT_RETRY_MIN","AUDIT_RETRY_WINDOW_MIN"):
    assert k in keys, "%s missing from the knob read: %s" % (k, sorted(keys))
st = d["status"]
assert st["cadence"]["value"] == "*-*-* 04:00:00", st["cadence"]
assert st["cadence"]["source"] == "audit.conf", st["cadence"]
assert st["conf"]["retry_window_min"] == 480, st["conf"]
assert st["timer"]["installed"] is False, st["timer"]
' 2>&1)"
if [[ -z "$au_conf_err" ]]; then
  ok "GET /api/config/audit reports the four knobs and the scheduler's cadence"
else
  bad "audit config GET wrong: $au_conf_err | $(printf '%s' "$au_conf" | head -c 200)"
fi

au_put="$(curl -s --max-time 5 -X PUT "$AU251/api/config/audit" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' \
  --data '{"AUDIT_ON_CALENDAR":"Mon *-*-* 04:00:00","AUDIT_RETRY_WINDOW_MIN":"240"}')"
au_put_err="$(printf '%s' "$au_put" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
assert sorted(d["changed"]) == ["AUDIT_ON_CALENDAR","AUDIT_RETRY_WINDOW_MIN"], d["changed"]
assert d["backup"], "a changed save must leave a backup"
' 2>&1)"
if [[ -z "$au_put_err" ]] \
   && grep -q '^# A comment the operator kept from the template\.$' "$AU251_CONF" \
   && grep -q '^AUDIT_SOMETHING_ELSE=keep-me$' "$AU251_CONF" \
   && grep -q '^AUDIT_ON_CALENDAR="Mon \*-\*-\* 04:00:00"$' "$AU251_CONF" \
   && grep -q '^AUDIT_RETRY_WINDOW_MIN=240$' "$AU251_CONF" \
   && grep -q '^AUDIT_RETRY_MIN=30$' "$AU251_CONF" \
   && grep -q '^AUDIT_IDLE_SAMPLES=10$' "$AU251_CONF"; then
  ok "PUT /api/config/audit saves the knobs and keeps comments and the operator's key"
else
  bad "audit.conf save wrong: $au_put_err file:$(tr '\n' ';' < "$AU251_CONF")"
fi

au_put2="$(curl -s --max-time 5 -X PUT "$AU251/api/config/audit" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' \
  --data '{"AUDIT_ON_CALENDAR":"Mon *-*-* 04:00:00","AUDIT_RETRY_WINDOW_MIN":"240"}')"
au_put2_err="$(printf '%s' "$au_put2" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
assert d["changed"] == [], d["changed"]
assert d["backup"] is None, d["backup"]
' 2>&1)"
if [[ -z "$au_put2_err" ]]; then
  ok "re-saving the same values changes nothing (no backup, no rewrite)"
else
  bad "a no-op re-save changed something: $au_put2_err"
fi

au_unk="$(curl -s --max-time 5 -X PUT "$AU251/api/config/audit" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{"AUDIT_NOT_A_KNOB":"1"}' -w '\n%{http_code}')"
au_unk_code="${au_unk##*$'\n'}"
au_unk_body="${au_unk%$'\n'*}"
if [[ "$au_unk_code" == "400" ]] && grep -q 'not a known audit.conf knob' <<<"$au_unk_body"; then
  ok "a key that is not an audit.conf knob is refused (400)"
else
  bad "unknown knob returned $au_unk_code: $(printf '%s' "$au_unk_body" | head -c 160)"
fi

# the two faces must agree on the same file: the scheduler's own reader, run
# as a command, sees exactly what the card wrote
au_cli="$(env -i HOME="$HOME_DIR" PATH=/usr/bin:/bin AGENTY_AUDIT_CONF="$AU251_CONF" \
  "$SUITE/bin/agenty" audit --status --json 2>&1)"
au_cli_err="$(printf '%s' "$au_cli" | python3 -c '
import sys, json
s = sys.stdin.read()
d = json.loads(s[s.index("{"):])
assert d["cadence"]["value"] == "Mon *-*-* 04:00:00", d["cadence"]
assert d["conf"]["retry_window_min"] == 240, d["conf"]
assert d["conf"]["retry_min"] == 30, d["conf"]
' 2>&1)"
if [[ -z "$au_cli_err" ]]; then
  ok "the scheduler's own reader agrees with what the card saved"
else
  bad "scheduler reader disagreed: $au_cli_err | $(printf '%s' "$au_cli" | head -c 200)"
fi

# the seed path: a machine install.sh has not run yet still gets the shipped
# template on its first save — never a bare file of the submitted keys
rm -f "$AU251_CONF"
au_seed="$(curl -s --max-time 5 -X PUT "$AU251/api/config/audit" -H "$AU251_AUTH" \
  -H 'Content-Type: application/json' --data '{"AUDIT_IDLE_SAMPLES":"7"}')"
au_seed_err="$(printf '%s' "$au_seed" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["ok"] is True, d
assert d["changed"] == ["AUDIT_IDLE_SAMPLES"], d["changed"]
' 2>&1)"
if [[ -z "$au_seed_err" && -f "$AU251_CONF" \
      && "$(stat -c '%a' "$AU251_CONF")" == "644" ]] \
   && grep -q 'install.sh seeds this template' "$AU251_CONF" \
   && grep -q '^AUDIT_IDLE_SAMPLES=7$' "$AU251_CONF"; then
  ok "a first save on an unseeded machine seeds the shipped template (mode 0644)"
else
  bad "seed path wrong: $au_seed_err mode=$(stat -c '%a' "$AU251_CONF" 2>/dev/null)"
fi

# (10) the screen: the route, the nav entry with its badge span, the
#      active-state CSS row (the LOCA-43 lesson) and the renderer in the
#      served app
au_shell="$(curl -s --max-time 5 "$AU251/ui/audit")"
if [[ "$(http_code GET "$AU251/ui/audit")" == "200" \
      && "$au_shell" == *'data-screen="audit"'* \
      && "$au_shell" == *'data-nav="audit"'* \
      && "$au_shell" == *'data-audit-badge'* ]]; then
  ok "GET /ui/audit serves the marked shell with the Audit nav entry and badge"
else
  bad "GET /ui/audit did not serve the audit screen (LOCA-251 route missing?)"
fi
au_css="$(curl -s --max-time 5 "$AU251/ui/app.css")"
au_navpat="body\\[data-screen=\"audit\"\\][[:space:]]+\\.nav-item\\[data-nav=\"audit\"\\]"
if [[ "$au_css" =~ $au_navpat ]]; then
  ok "the nav active-state CSS highlights the audit screen"
else
  bad "the nav active-state CSS misses the audit screen"
fi
au_js="$(curl -s --max-time 5 "$AU251/ui/app.js")"
if [[ "$au_js" == *"renderAudit"* && "$au_js" == *"auditBadge"* ]]; then
  ok "the served app carries the audit renderer and the badge fill"
else
  bad "served app.js missing the audit renderer or the badge fill"
fi

kill "$AU251_PID" 2>/dev/null
wait "$AU251_PID" 2>/dev/null

# ------------------------------------- start-up card on a terminal (LOCA-100)
# docs/PLAN-cli-ux-guidance.md §3.5 (frame 29's treatment on the panel's
# localhost face): on a TERMINAL the start is the brand banner + the guidance
# card — the openable URL with its port, the sign-in model, how to stop — and
# the internal start-up detail moves behind --verbose. Piped output (the
# journal, a log file, these very logs) keeps today's lines byte-for-byte:
# the same launch, the same journal text (pinned by the greps above).
# `script` gives each launch a pty so the terminal side actually renders;
# ANSI is stripped before matching, and colour reaching the pty is asserted
# as-is. Fresh HOME per launch group so no panel.conf from an earlier case
# leaks into the resolved settings.
if command -v script >/dev/null 2>&1 && command -v setsid >/dev/null 2>&1; then
  PTY_HOME="$SUITE/home-pty"
  mkdir -p "$PTY_HOME/.config/agenty"
  strip_ansi() { sed -r 's/\x1b\[[0-9;]*[A-Za-z]//g' "$1"; }

  launch_panel_pty() { # $1 = log; $2 = env assignments (may be empty); $3 = panel flags (may be empty)
    local plog="$1" penvs="$2" pflags="$3"
    # setsid makes `timeout` the new session leader so the whole launch
    # (script → sh → agenty) dies together on the group kill below; the
    # timeout is the backstop if a kill ever misses.
    setsid timeout 25 script -qec \
      "env -i HOME='$PTY_HOME' PATH='$SUITE/bin:/usr/bin:/bin' SMOKE_SUDO_PW='$SMOKE_PW' $penvs '$SUITE/bin/agenty' panel $pflags" \
      /dev/null >"$plog" 2>&1 &
    echo $!
  }
  kill_panel_pty() { kill -TERM -- "-$1" 2>/dev/null || true; }

  # The server can answer health before `script` has finished copying the
  # start-up card from the pty into the log (the two processes are async), so
  # grepping right after readiness can read a half-flushed — or empty — file.
  # Poll for the card's LAST line first (the LOCA-99 wait_card lesson); the
  # greps then always see the whole card.
  wait_card() { # $1 = log; $2 = marker of the card's last line
    local i
    for i in $(seq 1 50); do
      grep -qF "$2" "$1" 2>/dev/null && return 0
      sleep 0.1
    done
    return 1
  }
  wait_health() { # $1 = pid; $2 = port — up to ~10 s for /api/health
    local i code
    for i in $(seq 1 100); do
      kill -0 "$1" 2>/dev/null || return 1
      code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$2/api/health" 2>/dev/null)"
      [[ "$code" == "200" ]] && return 0
      sleep 0.1
    done
    return 1
  }
  free_port() {
    python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()'
  }

  # (a) the default localhost bind: the guidance card alone — banner, URL
  # with port, sign-in, stop, and the --verbose hint; no warning, no journal
  # lines, no policy names, and colour present (the gate's positive side).
  PPORTA="$(free_port)"
  logA="$SUITE/tty-localhost.log"
  pidA="$(launch_panel_pty "$logA" "PANEL_PORT=$PPORTA" "")"
  if wait_health "$pidA" "$PPORTA"; then
    wait_card "$logA" "run with --verbose"
    strip_ansi "$logA" > "$logA.clean"
    if grep -q "local agent framework" "$logA.clean" \
       && grep -q "agenty panel is up." "$logA.clean" \
       && grep -q "http://localhost:$PPORTA" "$logA.clean" \
       && grep -q "Sign in with your machine account" "$logA.clean" \
       && grep -q "Press Ctrl-C to stop." "$logA.clean" \
       && grep -q "run with --verbose" "$logA.clean" \
       && ! grep -q "reachable from other machines" "$logA.clean" \
       && ! grep -q "LOCA" "$logA.clean" \
       && ! grep -q "listening on" "$logA.clean" \
       && ! grep -q "WARNING: binding" "$logA.clean"; then
      ok "terminal start (localhost bind): banner, URL with port, sign-in, stop — no journal lines, no policy names"
    else
      bad "terminal start card wrong (localhost bind): $(sed -n '1,12p' "$logA.clean" | tr '\n' ';')"
    fi
    if grep -q "$(printf '\033')\[" "$logA"; then
      ok "terminal start carries colour on a pty"
    else
      bad "terminal start carried no colour on a pty"
    fi
  else
    bad "localhost-bind pty launch did not become ready: $(sed -n '1,6p' "$logA" | tr '\n' ';')"
  fi
  kill_panel_pty "$pidA"

  # (b) the deliberate network bind (PANEL_ALLOW_NON_LOOPBACK=1): the
  # exposure warning joins the card — what is exposed, in plain words, and
  # the config-level ways to narrow it, with no policy names and none of the
  # journal's mechanism wording.
  PPORTB="$(free_port)"
  logB="$SUITE/tty-exposed.log"
  pidB="$(launch_panel_pty "$logB" "PANEL_PORT=$PPORTB PANEL_BIND=0.0.0.0 PANEL_ALLOW_NON_LOOPBACK=1" "")"
  if wait_health "$pidB" "$PPORTB"; then
    wait_card "$logB" "run with --verbose"
    strip_ansi "$logB" > "$logB.clean"
    if grep -q "reachable from other machines" "$logB.clean" \
       && grep -q "port $PPORTB" "$logB.clean" \
       && grep -q "every network interface" "$logB.clean" \
       && grep -q "PANEL_BIND=127.0.0.1" "$logB.clean" \
       && grep -q "PANEL_ALLOW_NON_LOOPBACK" "$logB.clean" \
       && grep -q "http://localhost:$PPORTB" "$logB.clean" \
       && ! grep -q "LOCA" "$logB.clean" \
       && ! grep -q "WARNING: binding" "$logB.clean"; then
      ok "terminal start (exposed bind): warning in plain words with the config-level narrowing"
    else
      bad "terminal warning card wrong: $(sed -n '1,14p' "$logB.clean" | tr '\n' ';')"
    fi
  else
    bad "exposed-bind pty launch did not become ready: $(sed -n '1,6p' "$logB" | tr '\n' ';')"
  fi
  kill_panel_pty "$pidB"

  # (c) --verbose: the internal start-up detail surfaces on the terminal and
  # the hint gives way to the detail itself.
  PPORTC="$(free_port)"
  logC="$SUITE/tty-verbose.log"
  pidC="$(launch_panel_pty "$logC" "PANEL_PORT=$PPORTC" "--verbose")"
  if wait_health "$pidC" "$PPORTC"; then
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
  kill_panel_pty "$pidC"
else
  skip "terminal start-up card (pty)" "script/setsid not available"
fi

# ------------------------------------------------------------ log hygiene
leak=""
for secret in "$SMOKE_PW" "$WRONG_PW" "$FAKE_KEY" "$FAKE_DOOP" "$ROTATED_KEY"; do
  if grep -qF "$secret" "$SUITE/panel.log" "$SUITE/panel2.log" "$SUITE/panel3.log" "$SUITE/panel4.log" "$SUITE/panel5.log" "$SUITE/panel6.log" "$SUITE/status.log" "$SUITE/stop-term.log" "$SUITE/stop-int.log" 2>/dev/null; then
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