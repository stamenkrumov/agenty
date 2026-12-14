#!/usr/bin/env bash
# tests/go-agent-defaults.sh — LOCA-65: claude-code adapter extraction check,
# extended by LOCA-66 (the shipped opencode/pi adapters).
#
# Behavioral proofs for the agent-adapter extraction (docs/PLAN-plugin-agents.md
# §3, §9 LOCA-65/66 rows), hermetic like the parity harnesses (throwaway HOME,
# stub agent binaries on PATH, `env -i` sandboxes — never the live install):
#
#   1 — DEFAULT IDENTITY + DRIFT GUARD. The same `--in-session` run twice:
#       (A) with NO agents.json anywhere (the unseeded machine = today's
#           world: the compiled-in shipped defaults must drive the launch),
#           and (B) with the shipped agents tree selected (AGENTY_AGENTS_DIR=
#           $ROOT/agents + agents.json pinning claude-code). stdout/stderr/rc
#           must be identical — resolution must add no output — and the
#           recorded claude invocation must be byte-identical, which is what
#           makes this the drift guard for agents/claude-code/meta.json: any
#           fact that lives in the compiled defaults but not in the meta (or
#           vice versa) shows up as a record difference here. The record is
#           also spot-pinned to today's contract (the lean argv layout, the
#           ANTHROPIC_* exports, the 230000 caps, the MCP timeouts).
#   2 — CONSUMPTION (no claude-shaped code left in the launch path). A fixture
#       adapter (id stub-agent, binary stubclaude, STUB_* env roles, its own
#       static argv) selected through agents.json — with NO `claude` on the
#       fixture PATH at all. The wrapper must exec stubclaude with the
#       adapter-declared argv/env and never export an ANTHROPIC_* or
#       CLAUDE_CODE_* name: an agent id the code has never heard of is driven
#       purely by data (PLAN §2's rule — capabilities, never ids). Before
#       LOCA-65 this case is red by construction: the launch path hardcoded
#       LookPath("claude") and the claude env names.
#   3 — SHIPPED ADAPTERS (LOCA-66). The repo's own agents tree (claude-code
#       plus the newly shipped opencode and pi) selected one id at a time
#       through agents.json: a stub binary of that name on the fixture PATH
#       must be exec'd with exactly the adapter-declared argv/env. Neither
#       adapter declares launch args, flag roles or an env contract, so the
#       record must hold zero argv entries and only the wrapper's own
#       unconditional exports — and never an ANTHROPIC_*/CLAUDE_* name.
#       Before LOCA-66 this case is red by construction: opencode/pi are
#       unknown candidate ids and the launch surface dies naming them.
#
# SKIPs cleanly (exit 0) when the Go toolchain or the preflight tools are
# missing — the gate stays green on hosts without them. Wired into
# tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE, like the parity harnesses.
set -u

# The tmux trap (tests/watcher.sh lines 55–67, INCIDENT 2026-12-08): $TMUX
# outranks TMUX_TMPDIR. Nothing here spawns tmux, but the scrub keeps the
# suite's convention if a future case ever does.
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
for t in timeout diff grep sed tr cut mktemp; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — agent defaults check not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — agent defaults check not run"
  result; exit 0
fi
BASH_BIN="$(command -v bash)"

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-go-agent-defs.XXXXXX")"
cleanup() { rm -rf "$SUITE"; }
trap cleanup EXIT

# ------------------------------------------------------- stub agent recorder
# Records argv (indexed — args may contain spaces) and a fixed env list
# (non-empty only, sorted — the parity harness's convention) to
# $HOME/agent-rec.txt. The fixed list covers BOTH the claude names (case 1)
# and the stub names (case 2), so one recorder serves both cases and an
# absent variable is visible in the record. AGENTY_AGENTS_DIR / AGENTY_CONFIG_*
# are deliberately NOT in the list: the two case-1 runs differ in exactly
# that knob, and the record must not see it.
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
SB1="$SUITE/sb1"; SB2="$SUITE/sb2"
PROJ1="$SB1/proj"; PROJ2="$SB2/proj"     # plain dirs — no git repo needed
CFG1="$SB1/home/.config/agenty"; CFG2="$SB2/home/.config/agenty"
mkdir -p "$PROJ1" "$PROJ2" "$CFG1" "$CFG2" "$SUITE/bin1" "$SUITE/bin2" "$SUITE/tree2/stub-agent"
write_recorder "$SUITE/bin1/claude"
write_recorder "$SUITE/bin2/stubclaude"

# The global keep-file (same shape the parity harness seeds): penpot is the
# lean pop's target, so the lean argv path differs from the global one.
cat > "$CFG1/mcp-keep.json" <<'EOF'
{
  "mcpServers": {
    "playwright": {"command": "npx", "args": ["@playwright/mcp@latest"]},
    "penpot": {"command": "penpot-mcp", "disabled": false},
    "paca": {"command": "paca", "env": {"PACA_API_URL": "http://127.0.0.1:8002"}, "on": true, "n": 3},
    "doop": {"command": "doop", "url": "http://127.0.0.1:8004/mcp"}
  }
}
EOF
cp "$CFG1/mcp-keep.json" "$CFG2/mcp-keep.json"

# The engine fixture: an instantly-refused URL + an explicit AGENTY_MODEL
# take the deterministic warn-and-continue path (no vLLM stub server needed;
# max_model_len stays unknown, so the caps land on their defaults).
VLLM_URL="http://127.0.0.1:1"
MODEL="small/131k"

# ------------------------------------------------------------- build once
GO_BIN="$SUITE/agenty-go"
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -o "$GO_BIN" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "Go build failed: $(tail -n 5 "$SUITE/build.log" | tr '\n' '|')"
  result; exit 1
fi

# ================================================================= 1 — default identity
REC1="$SB1/home/agent-rec.txt"

# Run A: NO agents.json — the compiled-in defaults must drive the launch.
rm -f "$REC1"
( cd "$PROJ1" && env -i PATH="$SUITE/bin1:$PATH" HOME="$SB1/home" SHELL="$BASH_BIN" \
    LANG=C.UTF-8 AGENTY_VLLM_URL="$VLLM_URL" AGENTY_MODEL="$MODEL" \
    timeout 60 "$GO_BIN" --in-session -p hello ) > "$SUITE/a.out" 2> "$SUITE/a.err"
rcA=$?
[[ -s "$REC1" ]] && cp "$REC1" "$SUITE/recA"

# Run B: the shipped tree selected through agents.json.
printf '{"candidates":["claude-code"],"selected":"claude-code"}\n' > "$CFG1/agents.json"
rm -f "$REC1"
( cd "$PROJ1" && env -i PATH="$SUITE/bin1:$PATH" HOME="$SB1/home" SHELL="$BASH_BIN" \
    LANG=C.UTF-8 AGENTY_VLLM_URL="$VLLM_URL" AGENTY_MODEL="$MODEL" \
    AGENTY_AGENTS_DIR="$ROOT/agents" \
    timeout 60 "$GO_BIN" --in-session -p hello ) > "$SUITE/b.out" 2> "$SUITE/b.err"
rcB=$?
[[ -s "$REC1" ]] && cp "$REC1" "$SUITE/recB"

if [[ "$rcA" == "0" && "$rcB" == "0" ]]; then
  ok "case 1: both runs exit 0"
else
  bad "case 1: runs exited rc=$rcA/$rcB (expected 0) — a.err: $(head -c 200 "$SUITE/a.err" | tr '\n' '|') — b.err: $(head -c 200 "$SUITE/b.err" | tr '\n' '|')"
fi
if diff -q "$SUITE/a.out" "$SUITE/b.out" >/dev/null 2>&1 \
   && diff -q "$SUITE/a.err" "$SUITE/b.err" >/dev/null 2>&1; then
  ok "case 1: stdout/stderr identical (resolution adds no output)"
else
  bad "case 1: stdout/stderr differ between the default run and the tree run"
fi
if [[ -s "$SUITE/recA" && -s "$SUITE/recB" ]] \
   && diff -q "$SUITE/recA" "$SUITE/recB" >/dev/null 2>&1; then
  ok "case 1: recorded claude invocation byte-identical (defaults == agents/claude-code/meta.json)"
else
  bad "case 1: records differ or are missing — meta.json drifted from the compiled defaults, or a run failed to record"
fi
if grep -q "unreachable" "$SUITE/a.err" 2>/dev/null; then
  ok "case 1: unreachable-vLLM warn path taken (deterministic caps)"
else
  bad "case 1: expected the unreachable-vLLM warning in stderr"
fi

# Spot pins — today's launch contract (the parity harness pins it against the
# bash oracle; these pins keep THAT contract honest for the adapter path).
if [[ -s "$SUITE/recA" ]]; then
  pin_fail=0
  for line in \
      "ARG1=--strict-mcp-config" \
      "ARG2=--mcp-config" \
      "ARG4=--tools" \
      "ARG5=Bash,Edit,Read,Write,Glob,Grep,Task,TaskCreate,TaskUpdate,TaskList,WebFetch,LSP,Skill" \
      "ARG6=--disallowedTools" \
      "ARG8=--exclude-dynamic-system-prompt-sections" \
      "ARG9=--dangerously-skip-permissions" \
      "ARG10=-p" \
      "ARG11=hello" \
      "ENV ANTHROPIC_API_KEY=vllm" \
      "ENV ANTHROPIC_BASE_URL=$VLLM_URL" \
      "ENV ANTHROPIC_MODEL=$MODEL" \
      "ENV ANTHROPIC_DEFAULT_SONNET_MODEL=$MODEL" \
      "ENV ANTHROPIC_DEFAULT_OPUS_MODEL=$MODEL" \
      "ENV ANTHROPIC_DEFAULT_HAIKU_MODEL=$MODEL" \
      "ENV CLAUDE_CODE_AUTO_COMPACT_WINDOW=230000" \
      "ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=230000" \
      "ENV CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS=2" \
      "ENV MCP_TIMEOUT=120000" \
      "ENV API_TIMEOUT_MS=1200000"; do
    if ! grep -qxF "$line" "$SUITE/recA"; then
      bad "case 1: contract pin missing: $line"
      pin_fail=1
    fi
  done
  if [[ "$pin_fail" == "0" ]]; then
    ok "case 1: today's launch contract pinned (argv layout, exports, caps, timeouts)"
  fi
  if grep -qE '^ARG3=.*/mcp-keep\.lean\.json$' "$SUITE/recA"; then
    ok "case 1: lean MCP config path in argv"
  else
    bad "case 1: ARG3 is not the lean MCP config path"
  fi
  if [[ "$(grep -c '^ARG' "$SUITE/recA")" == "11" ]]; then
    ok "case 1: argv has exactly the 11 pinned entries"
  else
    bad "case 1: ARG count != 11 ($(grep -c '^ARG' "$SUITE/recA"))"
  fi
  if grep -qE '^ENV (CLAUDE_CODE_SIMPLE|CLAUDECODE)=' "$SUITE/recA"; then
    bad "case 1: CLAUDE_CODE_SIMPLE/CLAUDECODE exported to the agent"
  else
    ok "case 1: CLAUDE_CODE_SIMPLE/CLAUDECODE never exported"
  fi
fi

# ================================================================= 2 — consumption
# The fixture PATH carries NO claude: the only launchable agent is the fixture
# adapter's stubclaude. The host check keeps the fixture honest — if a system
# PATH dir ever gains a real claude, the case SKIPs instead of testing a lie.
host_claude=0
( PATH="$SUITE/bin2:/usr/bin:/bin"; command -v claude >/dev/null 2>&1 ) && host_claude=1
if [[ "$host_claude" == "1" ]]; then
  skip "case 2: host has claude on a system PATH dir — the no-claude fixture is not trustworthy here"
else
  cat > "$SUITE/tree2/stub-agent/meta.json" <<'EOF'
{
  "id": "stub-agent",
  "display-name": "Stub Agent",
  "binary": "stubclaude",
  "launch-args": ["--stub-static"],
  "launch-env": {},
  "ready-pattern": "(?i)stub ready",
  "proc-pattern": "(?m)(^|[^A-Za-z0-9_])stubclaude\\(",
  "env-roles": {
    "base-url-var": "STUB_BASE_URL",
    "api-key-var": "STUB_API_KEY",
    "api-key-default": "stubkey",
    "model-vars": ["STUB_MODEL"]
  }
}
EOF
  printf '{"candidates":["stub-agent"],"selected":"stub-agent"}\n' > "$CFG2/agents.json"
  REC2="$SB2/home/agent-rec.txt"
  rm -f "$REC2"
  ( cd "$PROJ2" && env -i PATH="$SUITE/bin2:/usr/bin:/bin" HOME="$SB2/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 AGENTY_VLLM_URL="$VLLM_URL" AGENTY_MODEL="$MODEL" \
      AGENTY_AGENTS_DIR="$SUITE/tree2" \
      timeout 60 "$GO_BIN" --in-session -p hello ) > "$SUITE/c.out" 2> "$SUITE/c.err"
  rcC=$?
  if [[ "$rcC" == "0" && -s "$REC2" ]]; then
    ok "case 2: fixture adapter consumed — stubclaude exec'd (rc=0, invocation recorded)"
  else
    bad "case 2: fixture adapter NOT consumed (rc=$rcC; stderr: $(head -c 200 "$SUITE/c.err" | tr '\n' '|')) — the launch path still carries hardcoded claude knowledge"
  fi
  if [[ -s "$REC2" ]]; then
    pin_fail=0
    for line in \
        "ARG1=--stub-static" \
        "ARG2=-p" \
        "ARG3=hello" \
        "ENV STUB_API_KEY=stubkey" \
        "ENV STUB_BASE_URL=$VLLM_URL" \
        "ENV STUB_MODEL=$MODEL" \
        "ENV MCP_TIMEOUT=120000"; do
      if ! grep -qxF "$line" "$REC2"; then
        bad "case 2: expected record line missing: $line"
        pin_fail=1
      fi
    done
    if [[ "$(grep -c '^ARG' "$REC2")" == "3" ]]; then
      : # the adapter declares no flag roles — no framework flag may leak in
    else
      bad "case 2: ARG count != 3 ($(grep -c '^ARG' "$REC2")) — framework flags leaked into an adapter that declares none"
      pin_fail=1
    fi
    if grep -qE '^ENV (ANTHROPIC_|CLAUDE_CODE_|CLAUDECODE)' "$REC2"; then
      bad "case 2: claude-shaped env names exported for a foreign adapter"
      pin_fail=1
    fi
    if [[ "$pin_fail" == "0" ]]; then
      ok "case 2: adapter-declared argv/env only — no claude-shaped names leak"
    fi
  fi
fi

# ================================================================= 3 — shipped adapters (LOCA-66)
# The SHIPPED opencode/pi adapters drive the launch through the real
# registry: AGENTY_AGENTS_DIR points at the repo's agents tree, agents.json
# selects one id, and a stub binary of that name on the fixture PATH (the
# machine's real installs are unreachable under env -i) must be exec'd with
# exactly the adapter-declared argv/env.
SB3="$SUITE/sb3"; PROJ3="$SB3/proj"; CFG3="$SB3/home/.config/agenty"
mkdir -p "$PROJ3" "$CFG3" "$SUITE/bin3"
write_recorder "$SUITE/bin3/opencode"
write_recorder "$SUITE/bin3/pi"
cp "$CFG1/mcp-keep.json" "$CFG3/mcp-keep.json"
for aid in opencode pi; do
  printf '{"candidates":["%s"],"selected":"%s"}\n' "$aid" "$aid" > "$CFG3/agents.json"
  REC3="$SB3/home/agent-rec.txt"; rm -f "$REC3"
  ( cd "$PROJ3" && env -i PATH="$SUITE/bin3:/usr/bin:/bin" HOME="$SB3/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 AGENTY_VLLM_URL="$VLLM_URL" AGENTY_MODEL="$MODEL" \
      AGENTY_AGENTS_DIR="$ROOT/agents" \
      timeout 60 "$GO_BIN" --in-session ) > "$SUITE/d3-$aid.out" 2> "$SUITE/d3-$aid.err"
  rc3=$?
  if [[ "$rc3" == "0" && -s "$REC3" ]]; then
    ok "case 3: shipped $aid adapter consumed — stub exec'd (rc=0, invocation recorded)"
  else
    bad "case 3: shipped $aid adapter NOT consumed (rc=$rc3; stderr: $(head -c 200 "$SUITE/d3-$aid.err" | tr '\n' '|'))"
  fi
  if [[ -s "$REC3" ]]; then
    c3fail=0
    if [[ "$(grep -c '^ARG' "$REC3")" != "0" ]]; then
      bad "case 3: $aid — an adapter declaring no launch-args/flags still got argv: $(grep '^ARG' "$REC3" | tr '\n' '|')"
      c3fail=1
    fi
    if grep -qE '^ENV (ANTHROPIC_|CLAUDE_CODE_|CLAUDECODE)' "$REC3"; then
      bad "case 3: $aid — claude-shaped env names exported"
      c3fail=1
    fi
    for line in "ENV MCP_TIMEOUT=120000" "ENV API_TIMEOUT_MS=1200000"; do
      if ! grep -qxF "$line" "$REC3"; then
        bad "case 3: $aid — the wrapper's unconditional export is missing: $line"
        c3fail=1
      fi
    done
    if [[ "$c3fail" == "0" ]]; then
      ok "case 3: $aid — bare exec: no argv, no claude-shaped names, wrapper exports intact"
    fi
  fi
done

result
[[ "$FAIL" -eq 0 ]] || exit 1
exit 0