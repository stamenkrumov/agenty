#!/usr/bin/env bash
# tests/go-endpoints-e2e.sh — LOCA-78: the configurable-LLM-endpoint story's
# end-to-end verification (docs/PLAN-llm-api.md §7, outcome 7 of 7).
#
# ONE stub second endpoint, added and selected through the CLI in a throwaway
# sandbox, then every surface proves it resolves and uses THAT registry —
# one file, one resolver (the LOCA-72 contract), so no surface can disagree
# with another:
#
#   E1  the CLI journey: `endpoints add` validates live against the stub and
#       writes the key as an env NAME only (an add never selects), `select`
#       pins; the file carries every field the guide documents.
#   E2  `endpoints current` / `check --probe` report the resolved endpoint and
#       per-flavor honest facts — the anthropic candidate is *unprobed*,
#       never a faked probe; the openai candidate names its missing metrics.
#   E3  the wrapper spawn env through the agent adapter: the recorded env
#       block is the stub's URL, the key VALUE from the named env var and the
#       pin — the localhost:8000 default and the placeholder key never leak.
#   E4  the watcher probe: the resolved id is named, a flavor without metrics
#       degrades with a logged skip + the configured cap — never a fake busy.
#   E5  the wizard engine step: `setup --yes` pins the resolver's answer and
#       records the step done with it — the wizard uses the CLI-written file.
#   E6  the panel Endpoints screen: GET /api/endpoints over the same file
#       carries the catalog, the reach states and the resolved id; the API is
#       auth-gated like the rest of the panel.
#   E7  the refusal phase — the fixture's own negative control: with the stub
#       DOWN, `current` and the launch surface die naming EVERY candidate and
#       why, the watcher warns and falls back instead of dying, and the
#       anthropic row still reads *unprobed* (never an invented probe result).
#
# The per-surface families (LOCA-73 env mapping, LOCA-74 watcher probe
# S36–S38, LOCA-75 CLI, LOCA-76 wizard/panel) were each red-first before
# their implementation; this fixture ties them into one journey and proves
# E7-style honesty on the same resolver the journey used. Both parity
# harnesses stay UNMODIFIED — the default machine is proven unchanged by
# tests/go-wrapper-parity.sh and tests/go-status-parity.sh in the gate.
#
# SKIPs cleanly (exit 0) when the Go toolchain or preflight tools are missing
# — the gate stays green on hosts without them. Wired into tests/smoke.sh
# behind AGENTY_SKIP_WATCHER_SUITE, like the parity harnesses.
set -u

# The tmux trap (tests/watcher.sh lines 55–67, INCIDENT 2026-12-08): $TMUX
# outranks TMUX_TMPDIR. Nothing here spawns tmux, but the scrub keeps the
# suites' convention if a case ever does.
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
for t in timeout diff grep sed tr cut mktemp python3 curl jq; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — endpoints e2e check not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — endpoints e2e check not run"
  result; exit 0
fi
BASH_BIN="$(command -v bash)"

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-go-endpoints-e2e.XXXXXX")"
SERVER_PID=""; PANEL_PID=""
cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  [[ -n "${PANEL_PID:-}" ]] && kill "$PANEL_PID" 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- stub engine server
# A fake OpenAI-compatible gateway: serves $SUITE/www per request (the served
# model list lives at www/v1/models), ephemeral port in $port, NO /metrics —
# the openai flavor's honest shape. Same recipe as tests/go-endpoint-env.sh.
mkdir -p "$SUITE/www/v1"
cat > "$SUITE/engine-stub.py" <<'PYEOF'
import http.server, socketserver, os, sys
root, portfile = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        p = os.path.normpath(os.path.join(root, self.path.lstrip("/")))
        if not p.startswith(root) or not os.path.isfile(p):
            self.send_error(404); return
        body = open(p, "rb").read()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
srv = S(("127.0.0.1", 0), H)
open(portfile, "w").write(str(srv.server_address[1]))
srv.serve_forever()
PYEOF
# TWO served models on purpose: auto-detection (largest max_model_len) picks
# small-model, so the recorded pin proves the ENDPOINT'S PIN drove the choice.
cat > "$SUITE/www/v1/models" <<'EOF'
{"data":[{"id":"small-model","max_model_len":131072},{"id":"qwen-stub-7b","max_model_len":32768}]}
EOF
python3 "$SUITE/engine-stub.py" "$SUITE/www" "$SUITE/port" &
SERVER_PID=$!
i=0
while (( i < 50 )) && [[ ! -s "$SUITE/port" ]]; do sleep 0.1; i=$((i+1)); done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub engine server did not start"
  result; exit 1
fi
STUB_URL="http://127.0.0.1:$(cat "$SUITE/port")"

# ------------------------------------------------------- stub agent recorder
# Records argv (indexed) and a fixed env list (non-empty only, sorted) to
# $HOME/agent-rec.txt — the parity harness's convention.
write_recorder() { # $1 = destination path
  cat > "$1" <<'EOF'
#!/usr/bin/env bash
rec="${AGENT_REC:-$HOME/agent-rec.txt}"
{
  printf '== invocation ==\n'
  i=0
  while (( i < $# )); do
    i=$((i+1))
    printf 'ARG%d=%s\n' "$i" "${!i}"
  done
  printf 'ENV\n'
  for k in ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_DEFAULT_HAIKU_MODEL \
           ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL \
           ANTHROPIC_MODEL CLAUDE_CODE_MAX_CONTEXT_TOKENS; do
    v="${!k}"
    [[ -n "$v" ]] && printf 'ENV %s=%s\n' "$k" "$v"
  done | sort
} >> "$rec"
exit 0
EOF
  chmod +x "$1"
}

# ------------------------------------------------- fake sudo (PATH shim)
# Stands in for the real `sudo -S -k true` PAM oracle the panel login calls
# (tests/panel.sh lines 64–79): reads one password line from stdin, compares
# to $SMOKE_SUDO_PW inherited through the panel process.
mkdir -p "$SUITE/bin"
cat > "$SUITE/bin/sudo" <<'SHIM'
#!/usr/bin/env bash
read -r pw
if [[ -n "${SMOKE_SUDO_PW:-}" && "$pw" == "$SMOKE_SUDO_PW" ]]; then
  exit 0
fi
echo "sudo: 1 incorrect password attempt" >&2
exit 1
SHIM
chmod +x "$SUITE/bin/sudo"
SMOKE_PW='smoke-endpoints-e2e-pw'

# The watcher's spawn target: never reached (empty scan dir), but the env
# demands a value — a stub that records nothing.
cat > "$SUITE/bin/agenty-stub" <<'SH'
#!/bin/sh
exit 0
SH
chmod +x "$SUITE/bin/agenty-stub"

# ------------------------------------------------------------- sandbox
SB="$SUITE/sb"
PROJ="$SB/proj"
CFG="$SB/home/.config/agenty"
EPF="$CFG/endpoints.json"
REC="$SB/home/agent-rec.txt"
mkdir -p "$PROJ" "$CFG" "$SB/empty-scan" "$SB/home/.local/state/agenty"
write_recorder "$SUITE/bin/claude"

# run_cli <args...> — the endpoints CLI under the sandbox HOME, clean env.
run_cli() { # $1 = out-file; rest = CLI args; env via EP_EXTRA_* not needed
  local out="$1"; shift
  ( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 AGENTY_MCP=off "$KEY_ENV=$KEY_VALUE" \
      timeout 60 "$GO_BIN" "$@" ) > "$out" 2>&1
  echo $? > "$out.rc"
}

# run_case <tag> — one wrapper --in-session run under a clean env -i sandbox.
run_case() { # $1 = tag
  local tag="$1"
  rm -f "$REC"
  ( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 AGENTY_MCP=off "$KEY_ENV=$KEY_VALUE" \
      timeout 60 "$GO_BIN" --in-session ) \
      > "$SUITE/$tag.out" 2> "$SUITE/$tag.err" < /dev/null
  echo $? > "$SUITE/$tag.rc"
  [[ -s "$REC" ]] && cp "$REC" "$SUITE/$tag.rec"
}

# run_watch <tag> — the watcher's registry runner (LOCA-74's recipe): NO
# AGENTY_VLLM_URL pin, so the sandbox HOME's endpoints.json decides the
# engine; stub board on the engine stub (board paths 404 = empty board),
# empty scan dir, configured cap visible in the output.
run_watch() { # $1 = tag
  local tag="$1"
  ( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" \
      AGENTY_BIN="$SUITE/bin/agenty-stub" "$KEY_ENV=$KEY_VALUE" \
      WATCH_BOARD_API="$STUB_URL" \
      WATCH_BOARD_MAP="$SB/boardmap.json" \
      WATCH_SCAN_DIRS="$SB/empty-scan" \
      WATCH_PRIORITY_DEFAULT=5 WATCH_MIN_FREE_MEM_KB=0 \
      WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
      WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
      WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
      WATCH_MAX_SESSIONS_FALLBACK=5 \
      timeout 60 "$GO_BIN" watch --once ) > "$SUITE/$tag.out" 2>&1
  echo $? > "$SUITE/$tag.rc"
}

# ------------------------------------------------------------- build once
GO_BIN="$SUITE/agenty-go"
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -o "$GO_BIN" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "Go build failed: $(tail -n 5 "$SUITE/build.log" | tr '\n' '|')"
  result; exit 1
fi

PIN_MODEL="qwen-stub-7b"
KEY_ENV="AGENTY_STUB_KEY"
KEY_VALUE="stub-key-42"   # deliberately NOT credential-shaped (hygiene rule)

# ============ E1 — the CLI journey writes the registry
out="$SUITE/e1-add.out"
run_cli "$out" endpoints add stub-gw --url "$STUB_URL" --flavor openai \
        --name "Stub Gateway" --key-env "$KEY_ENV" --model "$PIN_MODEL"
rc="$(cat "$out.rc")"
if [[ "$rc" == "0" && -f "$EPF" ]] \
   && jq -e '.endpoints["stub-gw"] | .name == "Stub Gateway" and .flavor == "openai"
             and .base_url == "'"$STUB_URL"'" and .api_key_env == "'"$KEY_ENV"'"
             and .model == "'"$PIN_MODEL"'"' "$EPF" >/dev/null 2>&1; then
  ok "E1: add validated live and wrote every field (key as an env name only)"
else
  bad "E1: add — rc=$rc, file: $(head -c 300 "$EPF" 2>/dev/null | tr '\n' '|'), out: $(head -c 200 "$out" | tr '\n' '|')"
fi
if jq -e '.selected == "" or .selected == null' "$EPF" >/dev/null 2>&1; then
  ok "E1: an add never selects"
else
  bad "E1: the add selected something: $(jq -r '.selected' "$EPF" 2>/dev/null)"
fi
if ! grep -q "$KEY_VALUE" "$EPF"; then
  ok "E1: the key VALUE never enters the file"
else
  bad "E1: the key VALUE leaked into endpoints.json"
fi

run_cli "$SUITE/e1-add2.out" endpoints add ant --url "$STUB_URL" --flavor anthropic \
        --name "Anthropic API"
rc="$(cat "$SUITE/e1-add2.out.rc")"
if [[ "$rc" == "0" ]] && jq -e '.endpoints["ant"].flavor == "anthropic"' "$EPF" >/dev/null 2>&1; then
  ok "E1: the anthropic candidate joined the catalog (dial-validated)"
else
  bad "E1: anthropic add — rc=$rc, out: $(head -c 200 "$SUITE/e1-add2.out" | tr '\n' '|')"
fi

run_cli "$SUITE/e1-sel.out" endpoints select stub-gw
rc="$(cat "$SUITE/e1-sel.out.rc")"
if [[ "$rc" == "0" ]] && jq -e '.selected == "stub-gw"' "$EPF" >/dev/null 2>&1; then
  ok "E1: select pinned stub-gw through the one write path"
else
  bad "E1: select — rc=$rc, selected: $(jq -r '.selected' "$EPF" 2>/dev/null), out: $(head -c 200 "$SUITE/e1-sel.out" | tr '\n' '|')"
fi

# ============ E2 — current + check report honestly, per flavor
run_cli "$SUITE/e2-cur.out" endpoints current
rc="$(cat "$SUITE/e2-cur.out.rc")"
if [[ "$rc" == "0" ]] && grep -qF 'stub-gw (Stub Gateway)' "$SUITE/e2-cur.out" \
   && grep -qF 'selected endpoint "stub-gw" is reachable' "$SUITE/e2-cur.out"; then
  ok "E2: current resolves the pinned endpoint and says why"
else
  bad "E2: current — rc=$rc, out: $(head -c 300 "$SUITE/e2-cur.out" | tr '\n' '|')"
fi
run_cli "$SUITE/e2-chk.out" endpoints check --probe
rc="$(cat "$SUITE/e2-chk.out.rc")"
if [[ "$rc" == "0" ]] && grep -qF 'stub-gw · ok · /v1/models answers (2 models)' "$SUITE/e2-chk.out" \
   && grep -qF 'no metrics for flavor openai (capacity gate falls back — logged)' "$SUITE/e2-chk.out" \
   && grep -qF 'ant · unprobed · flavor declares no models endpoint' "$SUITE/e2-chk.out"; then
  ok "E2: check --probe reports the model count, the missing metrics and *unprobed* for anthropic"
else
  bad "E2: check --probe — rc=$rc, out: $(head -c 400 "$SUITE/e2-chk.out" | tr '\n' '|')"
fi

# ============ E3 — the spawn env through the agent adapter
run_case e3
rc="$(cat "$SUITE/e3.rc")"
if [[ "$rc" == "0" && -s "$SUITE/e3.rec" ]]; then
  e3_fail=0
  for line in \
      "ENV ANTHROPIC_BASE_URL=$STUB_URL" \
      "ENV ANTHROPIC_API_KEY=$KEY_VALUE" \
      "ENV ANTHROPIC_MODEL=$PIN_MODEL" \
      "ENV ANTHROPIC_DEFAULT_SONNET_MODEL=$PIN_MODEL" \
      "ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=28672"; do
    if ! grep -qxF "$line" "$SUITE/e3.rec"; then
      bad "E3: missing pin: $line"
      e3_fail=1
    fi
  done
  if grep -q "ENV ANTHROPIC_BASE_URL=http://localhost:8000" "$SUITE/e3.rec"; then
    bad "E3: the localhost:8000 default leaked into the env block"
    e3_fail=1
  fi
  if grep -qxF "ENV ANTHROPIC_API_KEY=vllm" "$SUITE/e3.rec"; then
    bad "E3: the placeholder key leaked in instead of the endpoint's key env"
    e3_fail=1
  fi
  if [[ "$e3_fail" == "0" ]]; then
    ok "E3: spawn env = the CLI-written endpoint (URL, key from the named env var, pin + caps)"
  fi
else
  bad "E3: spawn — rc=$rc, record present: $([[ -s "$SUITE/e3.rec" ]] && echo yes || echo no), err: $(head -c 200 "$SUITE/e3.err" | tr '\n' '|')"
fi

# ============ E4 — the watcher probe degrades honestly for this endpoint
run_watch e4
rc="$(cat "$SUITE/e4.rc")"
WLOG="$SB/home/.local/state/agenty/watch.log"
if [[ "$rc" == "0" ]] && grep -qF 'endpoint=stub-gw' "$SUITE/e4.out" \
   && grep -qF 'metrics unavailable — using configured cap' "$SUITE/e4.out" \
   && grep -qF 'cap=5' "$SUITE/e4.out"; then
  ok "E4: the watcher names the resolved endpoint and shows the honest cap fallback"
else
  bad "E4: watcher — rc=$rc, out: $(head -c 400 "$SUITE/e4.out" | tr '\n' '|')"
fi
if grep -qF 'endpoint stub-gw (openai): metrics unavailable — capacity gate falls back to the configured cap' "$WLOG"; then
  ok "E4: the skipped metrics read is logged once"
else
  bad "E4: the metrics skip is missing from the watcher log"
fi
if grep -qF 'busy 0/' "$SUITE/e4.out" || grep -qF 'kv_cache' "$SUITE/e4.out"; then
  bad "E4: a vLLM-shaped fact was claimed for a flavor without metrics"
else
  ok "E4: no fabricated metric anywhere in the watcher output"
fi

# ============ E5 — the wizard engine step uses the same file
( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
    LANG=C.UTF-8 AGENTY_MCP=off "$KEY_ENV=$KEY_VALUE" timeout 60 "$GO_BIN" setup --yes ) \
    > "$SUITE/e5.out" 2>&1 < /dev/null
SETUP_JSON="$SB/home/.local/state/agenty/setup.json"
if jq -e '.steps.engine.status == "done" and .steps.engine.answers.endpoint == "stub-gw"' \
     "$SETUP_JSON" >/dev/null 2>&1; then
  ok "E5: the wizard's engine step pinned the resolver's answer and recorded it"
else
  bad "E5: wizard — engine record: $(jq -c '.steps.engine' "$SETUP_JSON" 2>/dev/null | head -c 300), out: $(head -c 300 "$SUITE/e5.out" | tr '\n' '|')"
fi
if jq -e '.selected == "stub-gw"' "$EPF" >/dev/null 2>&1; then
  ok "E5: the wizard's pin left the selection untouched"
else
  bad "E5: the selection moved under the wizard: $(jq -r '.selected' "$EPF" 2>/dev/null)"
fi

# ============ E6 — the panel Endpoints screen over the same file
PP="$(python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()')"
PBASE="http://127.0.0.1:$PP"
( cd "$PROJ" && env -i HOME="$SB/home" PATH="$SUITE/bin:/usr/bin:/bin" \
    PANEL_PORT="$PP" PANEL_BIND=127.0.0.1 SMOKE_SUDO_PW="$SMOKE_PW" \
    "$KEY_ENV=$KEY_VALUE" timeout 120 "$GO_BIN" panel ) > "$SUITE/e6-panel.log" 2>&1 &
PANEL_PID=$!
i=0
while (( i < 50 )); do
  kill -0 "$PANEL_PID" 2>/dev/null || break
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$PBASE/api/health" 2>/dev/null)"
  [[ "$code" == "200" ]] && break
  sleep 0.1; i=$((i+1))
done
if [[ "$code" == "200" ]]; then
  ok "E6: the panel starts against the sandbox HOME"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$PBASE/api/endpoints")"
  if [[ "$code" == "401" ]]; then
    ok "E6: GET /api/endpoints is auth-gated (401 unauthenticated)"
  else
    bad "E6: unauthenticated /api/endpoints returned $code (want 401)"
  fi
  login="$(curl -s --max-time 5 -X POST "$PBASE/api/login" -H 'Content-Type: application/json' \
    --data "{\"username\":\"$(id -un)\",\"password\":\"$SMOKE_PW\"}")"
  TOKEN="$(printf '%s' "$login" | jq -r '.token // empty')"
  if [[ -z "$TOKEN" ]]; then
    bad "E6: panel login failed: $(printf '%s' "$login" | head -c 200)"
  else
    doc="$(curl -s --max-time 5 -H "Authorization: Bearer $TOKEN" "$PBASE/api/endpoints")"
    if printf '%s' "$doc" | jq -e '.resolved == "stub-gw" and .selected == "stub-gw"
          and (.endpoints[] | select(.id == "stub-gw") | .selected == true and .reach == "ok")
          and (.endpoints[] | select(.id == "ant") | .reach == "unprobed")' >/dev/null 2>&1; then
      ok "E6: the screen's document carries the CLI-written catalog, reach states and resolved id"
    else
      bad "E6: /api/endpoints doc: $(printf '%s' "$doc" | head -c 400 | tr '\n' '|')"
    fi
  fi
else
  bad "E6: panel did not become ready on port $PP: $(sed -n '1,6p' "$SUITE/e6-panel.log" | tr '\n' '|')"
fi
if [[ -n "$PANEL_PID" ]]; then kill "$PANEL_PID" 2>/dev/null; fi
PANEL_PID=""

# ============ E7 — the negative control: the stub DOWN, every surface honest
kill "$SERVER_PID" 2>/dev/null
SERVER_PID=""
i=0
while (( i < 50 )) && curl -s -o /dev/null --max-time 1 "$STUB_URL/v1/models"; do sleep 0.1; i=$((i+1)); done

run_cli "$SUITE/e7-cur.out" endpoints current
rc="$(cat "$SUITE/e7-cur.out.rc")"
if [[ "$rc" == "1" ]] && grep -qF 'no endpoint reachable' "$SUITE/e7-cur.out" \
   && grep -qF 'stub-gw (unreachable' "$SUITE/e7-cur.out" \
   && grep -qF 'ant (' "$SUITE/e7-cur.out"; then
  ok "E7: current refuses, naming every candidate and why"
else
  bad "E7: current — rc=$rc, out: $(head -c 400 "$SUITE/e7-cur.out" | tr '\n' '|')"
fi
run_cli "$SUITE/e7-chk.out" endpoints check --probe
rc="$(cat "$SUITE/e7-chk.out.rc")"
if [[ "$rc" == "0" ]] && grep -qF 'stub-gw · unreachable' "$SUITE/e7-chk.out" \
   && grep -qF 'ant · unprobed' "$SUITE/e7-chk.out"; then
  ok "E7: check names the unreachable candidate and still reports anthropic *unprobed*"
else
  bad "E7: check — rc=$rc, out: $(head -c 400 "$SUITE/e7-chk.out" | tr '\n' '|')"
fi
run_case e7-spawn
rc="$(cat "$SUITE/e7-spawn.rc")"
if [[ "$rc" == "1" ]] && grep -qF 'no endpoint reachable' "$SUITE/e7-spawn.err" \
   && grep -qF 'stub-gw' "$SUITE/e7-spawn.err" && grep -qF 'ant' "$SUITE/e7-spawn.err"; then
  ok "E7: the launch surface dies naming every candidate — nothing is exec'd"
else
  bad "E7: spawn — rc=$rc, err: $(head -c 300 "$SUITE/e7-spawn.err" | tr '\n' '|')"
fi
if [[ ! -s "$SUITE/e7-spawn.rec" ]]; then
  ok "E7: no agent was exec'd on a refusal"
else
  bad "E7: the wrapper exec'd the agent despite the refusal"
fi
run_watch e7-watch
if grep -qF 'endpoint resolution refused' "$SUITE/e7-watch.out" \
   && grep -qF 'stub-gw (unreachable' "$SUITE/e7-watch.out" \
   && grep -qF 'ant (' "$SUITE/e7-watch.out" \
   && grep -qF 'falling back to http://localhost:8000' "$SUITE/e7-watch.out" \
   && grep -qF 'agenty watch —' "$SUITE/e7-watch.out" \
   && ! grep -qF 'endpoint=' "$SUITE/e7-watch.out"; then
  ok "E7: the watcher warns, names the candidates and falls back — never dies, never invents an id"
else
  bad "E7: watcher — out: $(head -c 400 "$SUITE/e7-watch.out" | tr '\n' '|')"
fi

result
[[ "$FAIL" == "0" ]]