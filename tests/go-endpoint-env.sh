#!/usr/bin/env bash
# tests/go-endpoint-env.sh — LOCA-73: the resolved endpoint must drive the
# launch env, and nothing else may.
#
# Behavioral proof of the endpoint → agent env mapping (docs/PLAN-llm-api.md
# §3 wrapper row and §6 parity; the LOCA-73 acceptance criteria), hermetic
# like the parity harnesses (throwaway HOME, env -i sandboxes, a stub engine
# server and a stub claude recorder — never the live install):
#
#   1 — THE MAPPING FOLLOWS THE RESOLVED ENDPOINT. A registry with one
#       selected "openai"-flavor stub gateway (key named by an env var,
#       pinned model) and NO AGENTY_VLLM_URL / AGENTY_MODEL: the wrapper
#       must export the stub's URL, the key VALUE read from the named env
#       var (never the "vllm" placeholder) and the PINNED model into every
#       model-var — and the localhost:8000 default must not leak in. The
#       served list deliberately makes auto-detection pick a DIFFERENT
#       model than the pin, so the record proves the pin drove the choice.
#   2 — A REFUSAL NAMES EVERY CANDIDATE. A seeded registry whose only
#       endpoint is unreachable: the launch surface dies non-zero naming
#       the candidate and why — never silence, never a guess (PLAN §2).
#   3 — THE OVERRIDE WINS BEFORE ANY FILE IS READ (the parity contract).
#       The same dead registry + AGENTY_VLLM_URL (AGENTY_MODEL riding
#       along): the escape hatch short-circuits; the env block follows the
#       override URL with the placeholder key — byte-identical to today.
#   4 — A KEY-LESS ENDPOINT IS UNUSABLE BY NAME. api_key_env names a
#       variable that is not set: the refusal names the variable — the
#       endpoint is never probed and never guessed.
#
# Scenarios 1/2/4 are RED before LOCA-73's implementation by construction
# (the wrapper ignores the registry and keeps today's env-knob behavior);
# scenario 3 is the parity guard and must be green before AND after.
#
# SKIPs cleanly (exit 0) when the Go toolchain or the preflight tools are
# missing — the gate stays green on hosts without them. Wired into
# tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE, like the parity harnesses.
set -u

# The tmux trap (tests/watcher.sh lines 55–67, INCIDENT 2026-12-08): $TMUX
# outranks TMUX_TMPDIR. Nothing here spawns tmux (--in-session direct exec
# only), but the scrub keeps the suite's convention if a case ever does.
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
for t in timeout diff grep sed tr cut mktemp python3; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — endpoint env check not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — endpoint env check not run"
  result; exit 0
fi
BASH_BIN="$(command -v bash)"

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-go-endpoint-env.XXXXXX")"
cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- stub engine server
# Same shape as the parity harness's stub: serves $SUITE/www per request
# (the served-model list lives at www/v1/models), ephemeral port in $port.
mkdir -p "$SUITE/www/v1"
cat > "$SUITE/vllm-stub.py" <<'PYEOF'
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
# small-model, so scenario 1's recorded pin proves the ENDPOINT'S PIN drove
# the choice and not auto-detection.
cat > "$SUITE/www/v1/models" <<'EOF'
{"data":[{"id":"small-model","max_model_len":131072},{"id":"qwen-stub-7b","max_model_len":32768}]}
EOF
python3 "$SUITE/vllm-stub.py" "$SUITE/www" "$SUITE/port" &
SERVER_PID=$!
i=0
while (( i < 50 )) && [[ ! -s "$SUITE/port" ]]; do sleep 0.1; i=$((i+1)); done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub engine server did not start"
  result; exit 1
fi
STUB_URL="http://127.0.0.1:$(cat "$SUITE/port")"
DEAD_URL="http://127.0.0.1:1"   # instantly refused — deterministic

# ------------------------------------------------------- stub agent recorder
# Records argv (indexed) and a fixed env list (non-empty only, sorted) to
# $HOME/agent-rec.txt — the parity harness's convention. The fixed list
# covers the claude-code adapter's ANTHROPIC_* names (the compiled-in
# default adapter drives every scenario: no agents.json is seeded).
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
           ANTHROPIC_MODEL API_TIMEOUT_MS CLAUDE_CODE_AUTO_COMPACT_WINDOW \
           CLAUDE_CODE_CHILD_SESSION CLAUDE_CODE_ENTRYPOINT \
           CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS CLAUDE_CODE_MAX_CONTEXT_TOKENS \
           CLAUDE_CODE_SIMPLE CLAUDECODE LC_WORKER MCP_TIMEOUT \
           STUB_API_KEY STUB_BASE_URL STUB_MODEL; do
    v="${!k}"
    [[ -n "$v" ]] && printf 'ENV %s=%s\n' "$k" "$v"
  done | sort
} >> "$rec"
exit 0
EOF
  chmod +x "$1"
}

# ------------------------------------------------------------- sandbox
SB="$SUITE/sb"
PROJ="$SB/proj"                    # plain dir — no git repo needed
CFG="$SB/home/.config/agenty"
REC="$SB/home/agent-rec.txt"
mkdir -p "$PROJ" "$CFG" "$SUITE/bin"
write_recorder "$SUITE/bin/claude"

# write_registry <id> <base_url> <api_key_env> <model pin>
write_registry() {
  cat > "$CFG/endpoints.json" <<EOF
{
  "\$schema-note": "fixture — LOCA-73 endpoint env mapping check",
  "candidates": ["$1"],
  "selected": "$1",
  "endpoints": {
    "$1": {
      "name": "Stub Gateway",
      "flavor": "openai",
      "base_url": "$2",
      "api_key_env": "$3",
      "model": "$4"
    }
  }
}
EOF
}

# run_case <tag> — one --in-session run under a clean env -i sandbox.
# stdin from /dev/null: an interactive harness run must never trip the
# model picker (wTTY) or block on a prompt.
run_case() { # $1 = tag; remaining args = extra env assignments (K=V)
  local tag="$1"; shift
  rm -f "$REC"
  ( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 AGENTY_MCP=off "$@" \
      timeout 60 "$GO_BIN" --in-session ) \
      > "$SUITE/$tag.out" 2> "$SUITE/$tag.err" < /dev/null
  echo $? > "$SUITE/$tag.rc"
  [[ -s "$REC" ]] && cp "$REC" "$SUITE/$tag.rec"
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

# ============ 1 — the mapping follows the resolved endpoint
write_registry "stub-gw" "$STUB_URL" "$KEY_ENV" "$PIN_MODEL"
run_case c1 "$KEY_ENV=$KEY_VALUE"
rc1="$(cat "$SUITE/c1.rc")"
if [[ "$rc1" == "0" && -s "$SUITE/c1.rec" ]]; then
  ok "case 1: run exits 0 and records the invocation"
else
  bad "case 1: rc=$rc1, record present: $([[ -s "$SUITE/c1.rec" ]] && echo yes || echo no) — err: $(head -c 200 "$SUITE/c1.err" | tr '\n' '|')"
fi
if [[ -s "$SUITE/c1.rec" ]]; then
  c1_fail=0
  for line in \
      "ENV ANTHROPIC_BASE_URL=$STUB_URL" \
      "ENV ANTHROPIC_API_KEY=$KEY_VALUE" \
      "ENV ANTHROPIC_MODEL=$PIN_MODEL" \
      "ENV ANTHROPIC_DEFAULT_SONNET_MODEL=$PIN_MODEL" \
      "ENV ANTHROPIC_DEFAULT_OPUS_MODEL=$PIN_MODEL" \
      "ENV ANTHROPIC_DEFAULT_HAIKU_MODEL=$PIN_MODEL" \
      "ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=28672"; do
    if ! grep -qxF "$line" "$SUITE/c1.rec"; then
      bad "case 1: missing pin: $line"
      c1_fail=1
    fi
  done
  # The negatives ARE the acceptance criterion: the URL default and the
  # placeholder key must not leak in, and auto-detection's choice (the
  # larger-context small-model) must not win over the pin. The caps pin
  # (28672 = 32768 - 32768/8) proves the PINNED model's max_model_len drove
  # the context caps, end to end.
  if grep -q "ENV ANTHROPIC_BASE_URL=http://localhost:8000" "$SUITE/c1.rec"; then
    bad "case 1: the localhost:8000 default leaked into the env block"
    c1_fail=1
  fi
  if grep -qxF "ENV ANTHROPIC_API_KEY=vllm" "$SUITE/c1.rec"; then
    bad "case 1: the placeholder key leaked in instead of the endpoint's key env"
    c1_fail=1
  fi
  if grep -qxF "ENV ANTHROPIC_MODEL=small-model" "$SUITE/c1.rec"; then
    bad "case 1: auto-detection beat the endpoint's model pin"
    c1_fail=1
  fi
  if [[ "$c1_fail" == "0" ]]; then
    ok "case 1: env block = resolved endpoint (URL, key from the named env var, pin into every model-var + caps)"
  fi
fi

# ============ 2 — a refusal names every candidate
write_registry "stub-dead" "$DEAD_URL" "" ""
run_case c2
rc2="$(cat "$SUITE/c2.rc")"
if [[ "$rc2" == "1" ]] && grep -q "no endpoint reachable" "$SUITE/c2.err" \
   && grep -q "stub-dead" "$SUITE/c2.err" && grep -q "unreachable" "$SUITE/c2.err"; then
  ok "case 2: refusal dies (rc=1) naming the candidate and why"
else
  bad "case 2: rc=$rc2, stderr: $(head -c 300 "$SUITE/c2.err" | tr '\n' '|')"
fi
if [[ ! -s "$SUITE/c2.rec" ]]; then
  ok "case 2: nothing was exec'd on a refusal"
else
  bad "case 2: the wrapper exec'd the agent despite the refusal"
fi

# ============ 3 — the override wins before any file is read (parity guard)
write_registry "stub-dead" "$DEAD_URL" "" ""
run_case c3 "AGENTY_VLLM_URL=$STUB_URL" "AGENTY_MODEL=$PIN_MODEL"
rc3="$(cat "$SUITE/c3.rc")"
if [[ "$rc3" == "0" && -s "$SUITE/c3.rec" ]]; then
  ok "case 3: override short-circuits the dead registry (rc=0, recorded)"
else
  bad "case 3: rc=$rc3 — err: $(head -c 200 "$SUITE/c3.err" | tr '\n' '|')"
fi
if [[ -s "$SUITE/c3.rec" ]]; then
  c3_fail=0
  for line in \
      "ENV ANTHROPIC_BASE_URL=$STUB_URL" \
      "ENV ANTHROPIC_API_KEY=vllm" \
      "ENV ANTHROPIC_MODEL=$PIN_MODEL"; do
    if ! grep -qxF "$line" "$SUITE/c3.rec"; then
      bad "case 3: missing pin: $line"
      c3_fail=1
    fi
  done
  if [[ "$c3_fail" == "0" ]]; then
    ok "case 3: env block = override URL + placeholder key + AGENTY_MODEL (today's behavior preserved)"
  fi
fi

# ============ 4 — a key-less endpoint is unusable by name
write_registry "stub-keyless" "$DEAD_URL" "$KEY_ENV" ""
rm -f "$REC"
( cd "$PROJ" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
    LANG=C.UTF-8 AGENTY_MCP=off \
    timeout 60 "$GO_BIN" --in-session ) \
    > "$SUITE/c4.out" 2> "$SUITE/c4.err" < /dev/null
echo $? > "$SUITE/c4.rc"
rc4="$(cat "$SUITE/c4.rc")"
if [[ "$rc4" == "1" ]] && grep -q "key env var $KEY_ENV is not set" "$SUITE/c4.err" \
   && grep -q "stub-keyless" "$SUITE/c4.err"; then
  ok "case 4: the key env NAME is refused by name (endpoint never probed, never guessed)"
else
  bad "case 4: rc=$rc4, stderr: $(head -c 300 "$SUITE/c4.err" | tr '\n' '|')"
fi

result
[[ "$FAIL" == "0" ]]