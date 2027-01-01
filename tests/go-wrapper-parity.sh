#!/usr/bin/env bash
# tests/go-wrapper-parity.sh — LOCA-24 Phase 2 differential parity check.
#
# The Go single-binary wrapper path (go/cmd/agenty, dispatched by main() for
# any argv that is not `watch`/`--watch`) must behave like the bash oracle
# (bin/agenty) on identical fixtures — byte-identical stdout/stderr/exit
# codes and byte-identical side effects: the claude invocation (argv + the
# exported environment, recorded by a stub `claude` on PATH), the generated
# mcp-keep.lean.json (python json.dump fidelity: key order, ensure_ascii
# escapes, scalars), the tmux session (name, marker content, pane command)
# and the reattach/die paths.
#
# Fixtures (all run through `env -i` sandboxes with a throwaway HOME, a
# private tmux server and a stub vLLM HTTP server):
#   D — direct `--in-session` runs (no tmux): the whole claude-argv
#       construction matrix (lean default / BARE / NORMAL / explicit-empty
#       AGENTY_TOOLS / NO_SKILLS / SKIP_PERMISSIONS / EXCLUDE_DYNAMIC /
#       MCP=off / NO_TRIM), MCP config resolution order (explicit > project >
#       global, unreadable-die, nothing-found-die with the empty-path quirk),
#       model selection (valid non-default, invalid warn+die, unreachable
#       vLLM warn+proceed, empty model list die), the context-window clamps
#       (authoritative against max_model_len: clamp+warn, respect, MML=0
#       edge), the CLAUDE_CODE_SIMPLE scrub, pre-exported ANTHROPIC_*
#       respect, AGENTY_MAX_SUBAGENTS, --list-models (incl. the index-0
#       "(default)" quirk pin), the lean-freshness skip (-nt semantics), the
#       LOCA-29 model fixes — whole-list validation of AGENTY_MODEL (D11a, the
#       old jq -e last-output quirk retired) and the interactive model picker
#       (D25: pane-pty fixtures — pick by number, Enter→default, invalid
#       re-ask, LC_WORKER=1 never prompts, explicit AGENTY_MODEL no prompt).
#   L — `--list` rendering against a shared private tmux server: session
#       lines ([this project] mark, %2d numbering, epoch→date, $HOME→~ path
#       substitution), marker-model display with the (default) tag only when
#       the marker belongs to the session, claude-args warn, empty server.
#       (Interactive selection needs a TTY on both ends — out of scope, the
#       non-TTY early return is what the gate exercises.)
#   S — LIVE spawns against the private tmux server, each side's server
#       restarted under that runner's env (the fixture-G lesson: a pane
#       inherits the SERVER's environment): derived session name from the
#       stripped basename + md5 of the project root, marker content, the
#       pane's claude argv recorded through the real pane chain (quoting
#       round-trip: space / dquote / dollar / star args), BARE mode marker,
#       read-only project root → state-dir marker fallback, stale marker →
#       fresh spawn, --session override naming.
#   R — reattach paths against a live session: "already running" report
#       (model + (default) tag, started), claude-args-ignored warn,
#       --new collision die.
#
# Hermetic: throwaway HOME, private tmux server, stub vLLM + stub claude.
# SKIPs cleanly (exit 0) when the Go toolchain, tmux or git is missing —
# the gate stays green on hosts without them. Wired into tests/smoke.sh
# behind AGENTY_SKIP_WATCHER_SUITE, like tests/go-status-parity.sh.
set -u

# The tmux trap (tests/watcher.sh lines 55–67, INCIDENT 2026-12-08): $TMUX
# outranks TMUX_TMPDIR, so every tmux call — including the cleanup trap's
# kill-server — would hit the REAL server from inside a worker pane. Scrub.
unset TMUX

# LOCA-226: never inherit a git redirection — under the pre-commit hook (a
# worktree checkout) git exports GIT_DIR pointing at the worktree's gitdir
# inside the HOST repo; the fixture repos below (plain `git -C`, covered by
# this scrub and by tests/smoke.sh's entry scrub when run as its child) would
# then resolve against the host: fixture init/config/commit wrote into it
# (core.bare=true, identity t@e, orphan commits on the branch — the
# 2026-12-22 incident). tests/smoke.sh's worktree regression scenario pins
# the mechanism.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
      GIT_PREFIX GIT_CONFIG_PARAMETERS \
      GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE \
      GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GO_MOD="$ROOT/go"

PASS=0; FAIL=0; SKIP=0
ok()   { PASS=$((PASS+1)); printf 'ok   — %s\n' "$1"; }
bad()  { FAIL=$((FAIL+1)); printf 'FAIL — %s\n' "$1"; }
skip() { SKIP=$((SKIP+1)); printf 'SKIP — %s\n' "$1"; }
result() { printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"; }

# ------------------------------------------------------------- preflight
missing=""
for t in tmux python3 git jq md5sum date sed awk curl bash diff cut tr timeout; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — wrapper parity check not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — wrapper parity check not run"
  result; exit 0
fi
BASH_BIN="$(command -v bash)"

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-go-wrap-parity.XXXXXX")"
# LOCA-172: fixture runs get TMPDIR inside the suite — any temp file a run
# makes (mktemp, Go os.CreateTemp) lands here and dies with the cleanup
# trap, never in the real /tmp.
mkdir -p "$SUITE/tmp"
cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  TMUX_TMPDIR="$SUITE/tmux" timeout 10 tmux kill-server 2>/dev/null
  chmod -R u+w "$SUITE/sb" 2>/dev/null
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- stub vLLM server
# Serves $SUITE/www (the fixture JSON lives at www/v1/models; rewrite it
# between cases — the server reads the file per request, no restart).
mkdir -p "$SUITE/www/v1" "$SUITE/tmux" "$SUITE/bin"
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
: > "$SUITE/www/v1/models"
python3 "$SUITE/vllm-stub.py" "$SUITE/www" "$SUITE/port" &
SERVER_PID=$!
i=0
while (( i < 50 )) && [[ ! -s "$SUITE/port" ]]; do sleep 0.1; i=$((i+1)); done
[[ -s "$SUITE/port" ]] || { echo "FATAL: vLLM stub did not start" >&2; exit 1; }
BASE_URL="http://127.0.0.1:$(cat "$SUITE/port")"

MODELS_TWO='{"data":[{"id":"small/131k","max_model_len":131072},{"id":"big/262k","max_model_len":262144}]}'
MODELS_EMPTY='{"data":[]}'
models() { printf '%s' "$1" > "$SUITE/www/v1/models"; }
models "$MODELS_TWO"
MODEL_DEF="big/262k"   # max max_model_len — what both runners select by default

# ------------------------------------------------------------- stub claude
# Records argv (indexed — args may contain spaces), cwd and the exported
# environment subset; appends to $HOME/claude-rec.txt (the same path for
# direct runs and pane runs: both see HOME=$SB/home).
cat > "$SUITE/bin/claude" <<'EOF'
#!/usr/bin/env bash
rec="${CLAUDE_REC:-$HOME/claude-rec.txt}"
{
  printf '== invocation ==\n'
  printf 'CWD=%s\n' "$PWD"
  i=0
  while (( i < $# )); do
    i=$((i+1))
    printf 'ARG%d=%s\n' "$i" "${!i}"
  done
  printf 'ENV\n'
  for k in AGENTY_SESSION ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_DEFAULT_HAIKU_MODEL \
           ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL \
           ANTHROPIC_MODEL API_TIMEOUT_MS CLAUDE_CODE_AUTO_COMPACT_WINDOW \
           CLAUDE_CODE_CHILD_SESSION CLAUDE_CODE_ENTRYPOINT \
           CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS CLAUDE_CODE_MAX_CONTEXT_TOKENS \
           CLAUDE_CODE_SIMPLE CLAUDECODE LC_WORKER MCP_TIMEOUT; do
    v="${!k}"
    [[ -n "$v" ]] && printf 'ENV %s=%s\n' "$k" "$v"
  done | sort
} >> "$rec"
exit 0
EOF
chmod +x "$SUITE/bin/claude"

# LOCA-282: tmux shim for the gate scenario (H2). The real tmux path is
# captured HERE — before $SUITE/shim is ever put on a PATH — and the shim
# logs every tmux invocation it forwards, so the attach gate's decisions
# (name backstop vs switch-client) are observable from outside the pane.
REAL_TMUX="$(command -v tmux)"
mkdir -p "$SUITE/shim"
cat > "$SUITE/shim/tmux" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "\${TMUX_SHIM_LOG:-/dev/null}"
exec '$REAL_TMUX' "\$@"
EOF
chmod +x "$SUITE/shim/tmux"

# --------------------------------------------------------------- sandbox
SB="$SUITE/sb"
PROJ="$SB/proj/my-proj.v2"        # git project; basename exercises the strip
PROJ_PLAIN="$SB/proj-plain"       # NOT a git repo → PWD fallback
PROJ_CFG="$SB/proj-cfg"            # git project with its own .agenty-mcp.json
PROJ_RO="$SB/proj-ro"             # git project, chmod 555 (read-only root)
CFGDIR="$SB/home/.config/agenty"
STATEDIR="$SB/home/.local/state/agenty"
mkdir -p "$PROJ" "$PROJ_PLAIN" "$PROJ_CFG" "$PROJ_RO" \
         "$SB/home/.local/bin" "$SB/home/work" "$SB/proj2" "$SB/proj3" \
         "$CFGDIR" "$STATEDIR" "$SB/emptycfg"
git -C "$PROJ" init -q 2>/dev/null
git -C "$PROJ_CFG" init -q 2>/dev/null
git -C "$PROJ_RO" init -q 2>/dev/null

# The global keep-file: penpot present (the lean pop must remove it), a
# non-ASCII note (ensure_ascii fidelity), scalars and nesting (json.dump
# indent=2 fidelity). Seeded once; D9 points AGENTY_CONFIG_HOME elsewhere.
# LOCA-255: the `agenty` entry is deliberate — the Go wrapper injects the
# mandatory core set for EVERY launch with the MCP gate open (no longer
# worker-only), and a source that already carries the entry makes that
# injection a no-overwrite no-op, so the frozen oracle path stays
# byte-identical on both runners (the write-side pin is
# TestSpawnMcpCoreParityByteIdentity in the Go suite).
cat > "$CFGDIR/mcp-keep.json" <<'EOF'
{
  "mcpServers": {
    "playwright": {"command": "npx", "args": ["@playwright/mcp@latest"]},
    "penpot": {"command": "penpot-mcp", "disabled": false},
    "paca": {"command": "paca", "env": {"PACA_API_URL": "http://127.0.0.1:8002"}, "on": true, "n": 3},
    "doop": {"command": "doop", "url": "http://127.0.0.1:8004/mcp"},
    "agenty": {"command": "agenty", "args": ["mcp"]}
  },
  "top": null,
  "note": "café — ünïcödé"
}
EOF

# Project names the harness itself computes (same formulas as the oracle):
PROJ_ROOT_REAL="$(cd "$PROJ" && pwd -P)"
DERIVED="ag-my-projv2-$(printf '%s' "$PROJ_ROOT_REAL" | md5sum | cut -c1-8)"
# LOCA-25: the pre-rename lc- form — recognised during the transition, never spawned.
LEGACY_DERIVED="lc-my-projv2-$(printf '%s' "$PROJ_ROOT_REAL" | md5sum | cut -c1-8)"
RO_HASH="$(printf '%s' "$(cd "$PROJ_RO" && pwd -P)" | md5sum | cut -c1-8)"

REC="$SB/home/claude-rec.txt"
LEAN="$CFGDIR/mcp-keep.lean.json"
MARK="$PROJ/.agenty-session"

# timeout caps every tmux client: a client that races a dying server's
# teardown can block on a socket unlinked underneath it (INCIDENT
# 2026-12-09: R-phase setup lost its fixture session to "server exited
# unexpectedly"). Bounded failures beat infinite hangs.
tmux_iso() { TMUX_TMPDIR="$SUITE/tmux" timeout 15 tmux "$@"; }

# kill-server is ASYNCHRONOUS, and its transient server tears the socket
# down before the process is gone: waiting only for the socket leaves a
# window where the next new-session races the dying server's final rmdir.
# Wait for FULL teardown — socket AND the tmux-<uid> directory — then clear
# anything stale.
kill_iso() {
  tmux_iso kill-server 2>/dev/null || true
  local i=0
  while (( i < 100 )) && { ls "$SUITE"/tmux/tmux-*/default >/dev/null 2>&1 \
    || ls -d "$SUITE"/tmux/tmux-* >/dev/null 2>&1; }; do
    sleep 0.05; i=$((i+1))
  done
  rm -f "$SUITE"/tmux/tmux-*/default 2>/dev/null || true
  rmdir "$SUITE"/tmux/tmux-* 2>/dev/null || true
  return 0
}

# Setup creates go through here: one retry rides out a teardown race the
# bounded timeout reports as a failure instead of losing the fixture.
new_iso() {
  local i=0 out=""
  while (( i < 3 )); do
    if out="$(tmux_iso "$@" 2>&1)"; then return 0; fi
    sleep 0.3; i=$((i+1))
  done
  bad "tmux failed after 3 attempts: $* — $out"
  return 1
}

# ---------------------------------------------------------- runner + diff
# CWD_DIR / ENV_EXTRA are set per case by the caller.
CWD_DIR="$PROJ"
ENV_EXTRA=()

run_side() {  # $1=oracle|go; rest=wrapper args
  local side="$1"; shift
  local -a cmd
  # timeout caps the runner: the oracle/Go make unbounded tmux calls inside,
  # and a hung runner must fail its case, not the whole suite.
  if [[ "$side" == oracle ]]; then cmd=(timeout 90 bash "$ROOT/bin/agenty"); else cmd=(timeout 90 "$GO_BIN"); fi
  local rc=0
  # LANG: a locale-less tmux CLIENT makes tmux 3.4 rewrite TAB as "_" in
  # -F format output (INCIDENT 2026-12-09: `--list` in the env -i sandbox
  # rendered every session line as one bogus name field). Real shells carry
  # LANG from the login environment; the sandbox must match or the fixture
  # tests tmux behaviour production never sees.
  ( cd "$CWD_DIR" && env -i PATH="$SUITE/bin:$PATH" HOME="$SB/home" SHELL="$BASH_BIN" \
      LANG=C.UTF-8 TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" AGENTY_VLLM_URL="$BASE_URL" \
      "${ENV_EXTRA[@]}" "${cmd[@]}" "$@" ) \
      >"$SUITE/$side.out" 2>"$SUITE/$side.err" || rc=$?
  printf '%s\n' "$rc" >"$SUITE/$side.rc"
}

# Snapshot the shared artifacts a run may have written (recording, lean file,
# project marker, state-dir markers), normalizing the wall-clock started=.
snap() {
  mkdir -p "$1"; rm -f "$1"/*
  [[ -s "$REC" ]] && cp "$REC" "$1/rec"
  [[ -s "$LEAN" ]] && cp "$LEAN" "$1/lean"
  [[ -f "$MARK" ]] && sed 's/^started=.*/started=TS/' "$MARK" >"$1/marker"
  local m
  for m in "$STATEDIR"/*.marker; do
    [[ -e "$m" ]] || continue
    sed 's/^started=.*/started=TS/' "$m" >"$1/st-$(basename "$m")"
  done
  return 0
}

reset_art()  { rm -f "$REC" "$LEAN" "$MARK"; rm -f "$STATEDIR"/*.marker 2>/dev/null; return 0; }
reset_keep() { rm -f "$REC" "$LEAN"; rm -f "$STATEDIR"/*.marker 2>/dev/null; return 0; }

diff_all() {  # $1=name; compares stdout/stderr/rc + artifact snapshots
  local name="$1" d=0
  : >"$SUITE/d.txt"
  diff -u "$SUITE/oracle.out" "$SUITE/go.out" >>"$SUITE/d.txt" 2>&1 || d=1
  diff -u "$SUITE/oracle.err" "$SUITE/go.err" >>"$SUITE/d.txt" 2>&1 || d=1
  diff -u "$SUITE/oracle.rc" "$SUITE/go.rc" >>"$SUITE/d.txt" 2>&1 || d=1
  diff -ru "$SUITE/oart" "$SUITE/gart" >>"$SUITE/d.txt" 2>&1 || d=1
  if (( d == 0 )); then ok "$name"; else
    bad "$name — $(sed -n '1,16p' "$SUITE/d.txt" | tr '\n' '|')"
  fi
}

both_sides() {  # $1=reset fn (reset_art|reset_keep); $2=name; rest=wrapper args
  local rf="$1" name="$2"; shift 2
  "$rf"
  run_side oracle "$@"
  snap "$SUITE/oart"
  "$rf"
  run_side go "$@"
  snap "$SUITE/gart"
  diff_all "$name"
}

# ------------------------------------------------------------- build once
GO_BIN="$SUITE/agenty-go"
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -o "$GO_BIN" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "Go build failed: $(tail -n 5 "$SUITE/build.log" | tr '\n' '|')"
  result; exit 1
fi
ok "Go binary builds from go/cmd/agenty (single binary)"

# ================================================================= D — direct --in-session
# The claude-argv matrix: every case runs `--in-session` so the runner execs
# the stub claude directly and the record is the full contract.

ENV_EXTRA=()
both_sides reset_art "D1: lean default — claude argv, exports, lean file" --in-session -p hello
# Fixture-meaning pins on the oracle side (the byte-diff proves oracle==go).
# Lean argv layout: 1 --strict-mcp-config, 2 --mcp-config, 3 <lean path>,
# 4 --tools, 5 <trimmed list>, 6 --disallowedTools, 7 <csv>,
# 8 --exclude-dynamic…, 9 --dangerously-skip-permissions, 10 -p, 11 hello.
if grep -q '^ARG1=--strict-mcp-config$' "$SUITE/oart/rec" \
   && grep -q '^ARG6=--disallowedTools$' "$SUITE/oart/rec" \
   && grep -q '^ARG11=hello$' "$SUITE/oart/rec" \
   && ! grep -q 'NotebookEdit' "$SUITE/oart/rec"; then
  ok "D1: lean argv shape (--strict-mcp-config, --mcp-config, --tools, --disallowedTools, …; NotebookEdit trimmed)"
else
  bad "D1: lean argv shape pins failed"
fi
if [[ -f "$SUITE/oart/lean" ]] \
   && ! grep -q 'penpot' "$SUITE/oart/lean" \
   && grep -q '"playwright"' "$SUITE/oart/lean" \
   && grep -q '\\u00e9' "$SUITE/oart/lean" \
   && grep -q '"top": null' "$SUITE/oart/lean"; then
  ok "D1: lean file — penpot popped, order + ensure_ascii (\\u00e9) + null preserved"
else
  bad "D1: lean file pins failed"
fi
if grep -q "^ENV ANTHROPIC_MODEL=$MODEL_DEF$" "$SUITE/oart/rec" \
   && grep -q '^ENV CLAUDE_CODE_AUTO_COMPACT_WINDOW=230000$' "$SUITE/oart/rec" \
   && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=229376$' "$SUITE/oart/rec" \
   && grep -q '^ENV MCP_TIMEOUT=120000$' "$SUITE/oart/rec" \
   && grep -q '^ENV API_TIMEOUT_MS=1200000$' "$SUITE/oart/rec" \
   && grep -q '^ENV ANTHROPIC_API_KEY=vllm$' "$SUITE/oart/rec" \
   && grep -q "^ENV ANTHROPIC_BASE_URL=$BASE_URL$" "$SUITE/oart/rec"; then
  ok "D1: exports — model=max(max_model_len), clamps 230000/229376, timeouts, vllm key"
else
  bad "D1: export pins failed"
fi

ENV_EXTRA=(AGENTY_BARE=1)
both_sides reset_art "D2: AGENTY_BARE=1 — --bare only, no MCP/trim" --in-session -p hi
grep -q '^ARG1=--bare$' "$SUITE/oart/rec" \
  && ! grep -q -- '--tools\|--strict-mcp-config\|--disallowedTools' "$SUITE/oart/rec" \
  && ok "D2: bare argv — --bare first, no tools/mcp flags" \
  || bad "D2: bare argv pins failed"

ENV_EXTRA=(AGENTY_NORMAL=1)
both_sides reset_art "D3: AGENTY_NORMAL=1 — plain flags, no MCP gate, no trim" --in-session
grep -q '^ARG1=--exclude-dynamic-system-prompt-sections$' "$SUITE/oart/rec" \
  && ! grep -q -- '--tools\|--strict-mcp-config\|--disallowedTools' "$SUITE/oart/rec" \
  && ok "D3: normal argv — no --tools/--strict-mcp-config/--disallowedTools" \
  || bad "D3: normal argv pins failed"

ENV_EXTRA=(AGENTY_TOOLS=)
both_sides reset_art "D4: AGENTY_TOOLS=\"\" — explicit empty omits --tools (no colon-default)" --in-session
grep -q -- '--disallowedTools' "$SUITE/oart/rec" \
  && ! grep -q -- '^ARG.*--tools$' "$SUITE/oart/rec" \
  && [[ -f "$SUITE/oart/lean" ]] \
  && ok "D4: empty TOOLS — no --tools, disallowed still applied, lean still written" \
  || bad "D4: empty-TOOLS pins failed"

ENV_EXTRA=(AGENTY_NO_SKILLS=1)
both_sides reset_art "D5: AGENTY_NO_SKILLS=1 — --disable-slash-commands ordered before --exclude-dynamic" --in-session
if grep -q '^ARG[0-9]*=--disable-slash-commands$' "$SUITE/oart/rec" \
   && [[ "$(grep -n '^ARG[0-9]*=--disable-slash-commands$' "$SUITE/oart/rec" | cut -d: -f1)" -lt \
          "$(grep -n '^ARG[0-9]*=--exclude-dynamic-system-prompt-sections$' "$SUITE/oart/rec" | cut -d: -f1)" ]]; then
  ok "D5: --disable-slash-commands precedes --exclude-dynamic"
else
  bad "D5: argv-order pin failed"
fi

ENV_EXTRA=(AGENTY_SKIP_PERMISSIONS=0 AGENTY_EXCLUDE_DYNAMIC_PROMPT=0)
both_sides reset_art "D6: SKIP_PERMISSIONS=0 + EXCLUDE_DYNAMIC_PROMPT=0 — both flags gone" --in-session
grep -q -- '--dangerously-skip-permissions\|--exclude-dynamic' "$SUITE/oart/rec" \
  && bad "D6: escape flags still present" \
  || ok "D6: SKIP_PERMISSIONS/EXCLUDE_DYNAMIC escapes honored"

# D7: project config beats the global one; the lean file still lands in the
# CONFIG HOME (the oracle's quirk: _wc is always $AGENTY_CONFIG_HOME/…).
# LOCA-255: `agenty` rides the project config too — same reason as the global
# fixture above (the core-set injection is a no-overwrite no-op, parity frozen).
cat > "$PROJ_CFG/.agenty-mcp.json" <<'EOF'
{"mcpServers": {"projonly": {"command": "x"}, "penpot": {"command": "p"}, "agenty": {"command": "agenty", "args": ["mcp"]}}}
EOF
CWD_DIR="$PROJ_CFG"
ENV_EXTRA=()
both_sides reset_art "D7: project .agenty-mcp.json wins; lean lands in config home" --in-session
CWD_DIR="$PROJ"
if grep -q 'projonly' "$SUITE/oart/lean" && ! grep -q 'playwright' "$SUITE/oart/lean"; then
  ok "D7: lean built from the PROJECT config (projonly), not the global one"
else
  bad "D7: project-config precedence pin failed"
fi

ENV_EXTRA=(AGENTY_MCP_CONFIG=/nonexistent/x.json)
both_sides reset_art "D8: AGENTY_MCP_CONFIG unreadable → die" --in-session
[[ "$(cat "$SUITE/oracle.rc")" == 1 && "$(cat "$SUITE/go.rc")" == 1 ]] \
  && grep -q "MCP config '/nonexistent/x.json' is not readable" "$SUITE/oracle.err" \
  && ok "D8: unreadable explicit MCP config dies on both runners" \
  || bad "D8: unreadable-config die path differs"

# D9: nothing found anywhere → the oracle's empty-path die quirk. Also covers
# the git-less PWD fallback (PROJ_PLAIN is not a repo).
CWD_DIR="$PROJ_PLAIN"
ENV_EXTRA=(AGENTY_CONFIG_HOME="$SB/emptycfg")
both_sides reset_art "D9: no MCP config anywhere → die on the empty path (git-less PWD root)" --in-session
CWD_DIR="$PROJ"
grep -q "MCP config '' is not readable" "$SUITE/oracle.err" \
  && grep -q "MCP config '' is not readable" "$SUITE/go.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 && "$(cat "$SUITE/go.rc")" == 1 ]] \
  && ok "D9: empty-path die quirk mirrored (MCP config '' is not readable)" \
  || bad "D9: empty-path die pin failed"

ENV_EXTRA=(AGENTY_MCP=off)
both_sides reset_art "D10: AGENTY_MCP=off — MCP gate closed, no lean write" --in-session
grep -q -- '--strict-mcp-config' "$SUITE/oart/rec" \
  && bad "D10: MCP=off still passed --strict-mcp-config" \
  || ok "D10: MCP=off closes the gate (no --strict-mcp-config, no lean file)"
[[ -e "$LEAN" ]] && bad "D10: MCP=off wrote a lean file" || true

# D11a — LOCA-29 (operator decision 2026-12-09, quirk 1): FIXED. The old oracle
# validated with `jq -e '.data[].id == $m'`, whose exit status follows its LAST
# output line — only the last served model ever validated. Both sides now check
# the WHOLE served list, so with the order [small, big] AGENTY_MODEL=small/131k
# (valid, NOT last) is accepted and its own max_model_len drives the caps. This
# case fails if either side still mirrors the quirk.
ENV_EXTRA=(AGENTY_MODEL=small/131k)
both_sides reset_art "D11a: AGENTY_MODEL=<valid, not last> → accepted — whole-list validation (LOCA-29 fix)" --in-session
grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$SUITE/oart/rec" \
  && grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$SUITE/gart/rec" \
  && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=114688$' "$SUITE/oart/rec" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 0 && "$(cat "$SUITE/go.rc")" == 0 ]] \
  && ! grep -qs "is not served" "$SUITE/oracle.err" "$SUITE/go.err" \
  && ok "D11a: valid non-last model accepted on BOTH sides (quirk fixed, LOCA-29)" \
  || bad "D11a: whole-list validation pins failed"

# D11b — the same model validates when it IS last: reverse the served order
# so small/131k is the final .data[] element.
ENV_EXTRA=(AGENTY_MODEL=small/131k)
models '{"data":[{"id":"big/262k","max_model_len":262144},{"id":"small/131k","max_model_len":131072}]}'
both_sides reset_art "D11b: served order reversed — small/131k validates, MML=131072 → MAX_CONTEXT=114688" --in-session
models "$MODELS_TWO"
grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$SUITE/oart/rec" \
  && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=114688$' "$SUITE/oart/rec" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 0 && "$(cat "$SUITE/go.rc")" == 0 ]] \
  && ok "D11b: last-position model selected + its own MML drives the cap" \
  || bad "D11b: model/MML pins failed"

ENV_EXTRA=(AGENTY_MODEL=bogus/model)
both_sides reset_art "D12: AGENTY_MODEL not served → warn + list + die" --in-session
grep -q "'bogus/model' is not served by vLLM" "$SUITE/oracle.err" \
  && grep -q '  - small/131k' "$SUITE/oracle.err" \
  && grep -q 'set AGENTY_MODEL to one of the above' "$SUITE/oracle.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 ]] \
  && ok "D12: invalid model — warn, available list, die" \
  || bad "D12: invalid-model pins failed"

ENV_EXTRA=(AGENTY_VLLM_URL=http://127.0.0.1:1 AGENTY_MODEL=foo)
both_sides reset_art "D13: vLLM unreachable + AGENTY_MODEL set → warn, proceed, MML=0 defaults" --in-session
grep -q "vLLM at http://127.0.0.1:1 unreachable - using AGENTY_MODEL='foo' without validation" "$SUITE/oracle.err" \
  && grep -q '^ENV ANTHROPIC_MODEL=foo$' "$SUITE/oart/rec" \
  && grep -q '^ENV CLAUDE_CODE_AUTO_COMPACT_WINDOW=230000$' "$SUITE/oart/rec" \
  && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=230000$' "$SUITE/oart/rec" \
  && ok "D13: unreachable vLLM — warn + unvalidated model + MML=0 fallbacks (230000/230000)" \
  || bad "D13: unreachable-vLLM pins failed"

ENV_EXTRA=(CLAUDE_CODE_AUTO_COMPACT_WINDOW=999999999 CLAUDE_CODE_MAX_CONTEXT_TOKENS=999999999)
both_sides reset_art "D14: pre-set caps above max_model_len → clamp + warn (authoritative)" --in-session
grep -q 'CLAUDE_CODE_AUTO_COMPACT_WINDOW=999999999 exceeds max_model_len=262144 for big/262k; clamping to 230000' "$SUITE/oracle.err" \
  && grep -q 'CLAUDE_CODE_MAX_CONTEXT_TOKENS=999999999 exceeds max_model_len=262144 for big/262k; clamping to 229376' "$SUITE/oracle.err" \
  && grep -q '^ENV CLAUDE_CODE_AUTO_COMPACT_WINDOW=230000$' "$SUITE/oart/rec" \
  && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=229376$' "$SUITE/oart/rec" \
  && ok "D14: stale caps clamped to the model with both warnings" \
  || bad "D14: clamp pins failed"

ENV_EXTRA=(CLAUDE_CODE_AUTO_COMPACT_WINDOW=150000 CLAUDE_CODE_MAX_CONTEXT_TOKENS=100000)
both_sides reset_art "D15: pre-set caps within the model → respected, no warning" --in-session
grep -q '^ENV CLAUDE_CODE_AUTO_COMPACT_WINDOW=150000$' "$SUITE/oart/rec" \
  && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=100000$' "$SUITE/oart/rec" \
  && [[ ! -s "$SUITE/oracle.err" ]] \
  && ok "D15: deliberate lowerings respected silently" \
  || bad "D15: respect pins failed"

ENV_EXTRA=(CLAUDE_CODE_SIMPLE=1)
both_sides reset_art "D16: inherited CLAUDE_CODE_SIMPLE scrubbed before exec" --in-session
grep -q 'CLAUDE_CODE_SIMPLE' "$SUITE/oart/rec" \
  && bad "D16: CLAUDE_CODE_SIMPLE survived into the claude env" \
  || ok "D16: CLAUDE_CODE_SIMPLE scrubbed (VODO-99 class)"

ENV_EXTRA=(ANTHROPIC_BASE_URL=http://example.invalid ANTHROPIC_API_KEY=xyz123)
both_sides reset_art "D17: pre-exported ANTHROPIC_BASE_URL/API_KEY respected (:- semantics)" --in-session
grep -q '^ENV ANTHROPIC_BASE_URL=http://example.invalid$' "$SUITE/oart/rec" \
  && grep -q '^ENV ANTHROPIC_API_KEY=xyz123$' "$SUITE/oart/rec" \
  && ok "D17: exported wins for ANTHROPIC_BASE_URL/API_KEY" \
  || bad "D17: pre-export pins failed"

ENV_EXTRA=(AGENTY_MAX_SUBAGENTS=5)
both_sides reset_art "D18a: AGENTY_MAX_SUBAGENTS=5 flows into the export" --in-session
grep -q '^ENV CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS=5$' "$SUITE/oart/rec" \
  && ok "D18a: subagent bound overridable" \
  || bad "D18a: max-subagents pin failed"

ENV_EXTRA=(AGENTY_NO_TRIM=1)
both_sides reset_art "D19: AGENTY_NO_TRIM=1 — full tool surface, global config, no lean" --in-session
if grep -q 'NotebookEdit' "$SUITE/oart/rec" \
   && ! grep -q -- '--disallowedTools' "$SUITE/oart/rec"; then
  ok "D19: NO_TRIM keeps NotebookEdit and skips the deny list"
else
  bad "D19: NO_TRIM tool pins failed"
fi
if ! grep -q "mcp-keep.lean.json" "$SUITE/oart/rec" && [[ ! -e "$LEAN" ]]; then
  ok "D19: NO_TRIM passes the GLOBAL config path (no lean indirection, no lean file)"
else
  bad "D19: NO_TRIM lean pins failed"
fi

# D20: lean freshness — a lean file NEWER than the source is not rewritten
# (the oracle's `-nt` skip). Custom block: reset_keep keeps the sentinel.
# LOCA-255: the sentinel carries the framework-owned core entry (`agenty`) —
# the Go side forces a rewrite only when the lean lacks one (mcpCoreLeanMissing),
# so a sentinel without it would break this pin from the Go side while the
# frozen oracle skips. Same fixture-carries-agenty discipline as the source
# configs above: go-only behavior stays inert on the frozen path.
printf '{"sentinel": true, "agenty": {"command": "agenty", "args": ["mcp"]}}' > "$LEAN"
touch -d '2030-01-01 00:00:00' "$LEAN"
ENV_EXTRA=()
rm -f "$REC"
run_side oracle --in-session -p hi
cp "$LEAN" "$SUITE/lean-sentinel-oracle"
rm -f "$REC"
run_side go --in-session -p hi
cp "$LEAN" "$SUITE/lean-sentinel-go"
diff -u "$SUITE/oracle.out" "$SUITE/go.out" >"$SUITE/d.txt" 2>&1 \
  && diff -u "$SUITE/oracle.err" "$SUITE/go.err" >>"$SUITE/d.txt" 2>&1 \
  && diff -u "$SUITE/lean-sentinel-oracle" "$SUITE/lean-sentinel-go" >>"$SUITE/d.txt" 2>&1 \
  && grep -q sentinel "$SUITE/lean-sentinel-oracle" \
  && ok "D20: lean newer than source → skip rewrite (sentinel survives both runners)" \
  || bad "D20: lean-freshness skip differs: $(sed -n '1,12p' "$SUITE/d.txt" | tr '\n' '|')"

ENV_EXTRA=()
models "$MODELS_TWO"
both_sides reset_art "D21: --list-models — index-0 (default) quirk pinned" --list-models
if grep -q "^  \[0\]  small/131k   (default)$" "$SUITE/oracle.out" \
   && grep -q '^  \[1\]  big/262k$' "$SUITE/oracle.out" \
   && grep -q '^Pick one:  AGENTY_MODEL=<id> agenty     (or:  agenty --model <id>)$' "$SUITE/oracle.out"; then
  ok "D21: --list-models renders — (default) tags INDEX 0 (quirk) even though big/262k is the real default"
else
  bad "D21: --list-models output pins failed"
fi

ENV_EXTRA=(AGENTY_VLLM_URL=http://127.0.0.1:1)
both_sides reset_art "D22: --list-models with vLLM down → die" --list-models
grep -q "cannot reach vLLM at http://127.0.0.1:1" "$SUITE/oracle.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 ]] \
  && ok "D22: --list-models unreachable die mirrored" \
  || bad "D22: unreachable --list-models differs"

models "$MODELS_EMPTY"
ENV_EXTRA=()
both_sides reset_art "D23a: empty model list, default selection → die 'reports no models'" --in-session
grep -q "reports no models" "$SUITE/oracle.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 ]] \
  && ok "D23a: empty model list dies on the selection path" \
  || bad "D23a: empty-list die pin failed"
both_sides reset_art "D23b: empty model list, --list-models → header + pick hint, rc 0" --list-models
grep -q '^Models served by vLLM at' "$SUITE/oracle.out" \
  && grep -q '^Pick one:' "$SUITE/oracle.out" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 0 ]] \
  && ok "D23b: --list-models on an empty list renders header + hint" \
  || bad "D23b: empty-list --list-models differs"
models "$MODELS_TWO"

ENV_EXTRA=()
both_sides reset_art "D24: --session without a value → die" --session
grep -q -- '--session requires a value' "$SUITE/oracle.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 ]] \
  && ok "D24: --session value-missing die mirrored" \
  || bad "D24: --session die differs"

# ================================================================= D25 — interactive model picker (LOCA-29)
# Operator decision 2026-12-09 (quirk 1): an INTERACTIVE start — a real TTY on
# stdin AND stdout, not watcher-automated (LC_WORKER!=1) — with more than one
# served model lets the USER pick; everything else (watcher spawns, non-TTY
# runs, an explicit AGENTY_MODEL) stays deterministic. The tmux pane gives the
# runner a pty on both ends; send-keys answers the prompt; the captured pane
# text is compared byte-for-byte between the two runners, and the stub claude's
# recorded env pins the model the interaction produced.
models "$MODELS_TWO"   # [small/131k, big/262k]; default = big/262k (max max_model_len)

pane_pick() {  # $1=oracle|go; $2=pane name; $3=extra env assignment (may be empty); $4=keys ("|"-separated, ENTER = bare Enter)
  local side="$1" name="$2" extra="$3" keys="$4"
  local runner cap i k
  if [[ "$side" == oracle ]]; then runner="bash $ROOT/bin/agenty"; else runner="$GO_BIN"; fi
  reset_art
  kill_iso
  # timeout --foreground: a plain `timeout` setpgid's the command out of the
  # pane shell's (tty-foreground) process group, and a background-pgrp reader
  # on the controlling terminal is stopped with SIGTTIN — the picker's `read`
  # then never returns (verified 2026-12-09: plain timeout stalls D25a/b/c at
  # `read -r sel`, --foreground passes through). Production paths are
  # unaffected: an interactive shell runs the wrapper in its own foreground
  # pgrp, and watcher starts never prompt (LC_WORKER=1).
  new_iso new-session -d -s "$name" \
    "cd '$CWD_DIR' && env -i PATH='$SUITE/bin:$PATH' HOME='$SB/home' SHELL='$BASH_BIN' LANG=C.UTF-8 TMUX_TMPDIR='$SUITE/tmux' TMPDIR='$SUITE/tmp' AGENTY_VLLM_URL='$BASE_URL' $extra timeout --foreground 60 $runner --in-session; printf 'RC=%s\n' \$?; sleep 300"
  # phase 1: the prompt appears (or RC — the no-prompt cases skip straight there)
  i=0 cap=""
  while (( i < 150 )); do
    cap="$(tmux_iso capture-pane -p -t "$name" 2>/dev/null || true)"
    [[ "$cap" == *"Pick a model"* || "$cap" == *"RC="* ]] && break
    sleep 0.1; i=$((i+1))
  done
  # phase 2: answer, if a prompt is showing
  if [[ "$cap" == *"Pick a model"* ]]; then
    local -a keyseq=()
    IFS='|' read -r -a keyseq <<< "$keys"
    for k in "${keyseq[@]}"; do
      if [[ "$k" == ENTER ]]; then
        tmux_iso send-keys -t "$name" Enter
      else
        tmux_iso send-keys -t "$name" "$k" Enter
      fi
      sleep 0.3
    done
  fi
  # phase 3: the run finishes; capture the final screen
  i=0
  while (( i < 150 )); do
    cap="$(tmux_iso capture-pane -p -t "$name" 2>/dev/null || true)"
    [[ "$cap" == *"RC="* ]] && break
    sleep 0.1; i=$((i+1))
  done
  printf '%s\n' "$cap" > "$SUITE/pane.$side"
  kill_iso
}

pane_diff_clean() {  # 0 when both runners rendered the same pane text
  diff -q "$SUITE/pane.oracle" "$SUITE/pane.go" >/dev/null 2>&1
}

ENV_EXTRA=()
# D25a — pick by number: "1" selects the FIRST served model, and the caps
# follow the picked model's own max_model_len (131072 → 114688).
pane_pick oracle picka-o "" "1"
pane_pick go     picka-g "" "1"
if pane_diff_clean \
   && grep -qF 'Pick a model [1-2]' "$SUITE/pane.oracle" \
   && grep -qF '[2]  big/262k   (default)' "$SUITE/pane.oracle" \
   && grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$REC" \
   && grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=114688$' "$REC"; then
  ok "D25a: interactive pick '1' → first served model, caps follow it, pane text identical"
else
  bad "D25a: picker pins failed — pane: $(tr '\n' '|' < "$SUITE/pane.oracle" | head -c 200)"
fi

# D25b — bare Enter takes the default (big/262k, the largest max_model_len).
pane_pick oracle pickb-o "" "ENTER"
pane_pick go     pickb-g "" "ENTER"
if pane_diff_clean \
   && grep -qF 'Pick a model [1-2]' "$SUITE/pane.oracle" \
   && grep -q '^ENV ANTHROPIC_MODEL=big/262k$' "$REC"; then
  ok "D25b: interactive Enter → default model (big/262k), pane text identical"
else
  bad "D25b: Enter-default pins failed — pane: $(tr '\n' '|' < "$SUITE/pane.oracle" | head -c 200)"
fi

# D25c — invalid input warns and re-asks; the next valid pick wins.
pane_pick oracle pickc-o "" "9|1"
pane_pick go     pickc-g "" "9|1"
if pane_diff_clean \
   && grep -qF "invalid selection '9'" "$SUITE/pane.oracle" \
   && grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$REC"; then
  ok "D25c: invalid selection warns + re-asks, then picks '1', pane text identical"
else
  bad "D25c: invalid-retry pins failed — pane: $(tr '\n' '|' < "$SUITE/pane.oracle" | head -c 200)"
fi

# D25d — watcher-automated start (LC_WORKER=1) NEVER prompts, even on a TTY:
# straight to the deterministic default. This is the unattended-spawn guarantee.
pane_pick oracle pickd-o "LC_WORKER=1" ""
pane_pick go     pickd-g "LC_WORKER=1" ""
if pane_diff_clean \
   && ! grep -qF 'Pick a model' "$SUITE/pane.oracle" \
   && ! grep -qF 'Pick a model' "$SUITE/pane.go" \
   && grep -q '^ENV ANTHROPIC_MODEL=big/262k$' "$REC"; then
  ok "D25d: LC_WORKER=1 on a TTY → no prompt, default model, pane text identical"
else
  bad "D25d: watcher-guarantee pins failed — pane: $(tr '\n' '|' < "$SUITE/pane.oracle" | head -c 200)"
fi

# D25e — an explicit AGENTY_MODEL is already the user's decision: no prompt,
# and the whole-list validation accepts the non-last model on a TTY too.
pane_pick oracle picke-o "AGENTY_MODEL=small/131k" ""
pane_pick go     picke-g "AGENTY_MODEL=small/131k" ""
if pane_diff_clean \
   && ! grep -qF 'Pick a model' "$SUITE/pane.oracle" \
   && ! grep -qF 'Pick a model' "$SUITE/pane.go" \
   && grep -q '^ENV ANTHROPIC_MODEL=small/131k$' "$REC"; then
  ok "D25e: explicit AGENTY_MODEL → no prompt, whole-list validation, pane text identical"
else
  bad "D25e: explicit-model pins failed — pane: $(tr '\n' '|' < "$SUITE/pane.oracle" | head -c 200)"
fi

# ================================================================= L — --list rendering
kill_iso
new_iso new-session -d -s "$DERIVED"    -c "$PROJ"         "sleep 600"
new_iso new-session -d -s other-session -c "$SB/home/work" "sleep 600"
new_iso new-session -d -s nomark       -c "$SB/proj3"     "sleep 600"
# The runners connect to this same socket (TMUX_TMPDIR); assert the server
# lists what the harness just created before the visibility-sensitive cases.
tmux_iso has-session -t "$DERIVED" 2>/dev/null || bad "L setup: server does not list $DERIVED right after creation"
{
  printf 'session=%s\nproject=%s\nmodel=%s\nmode=lean\nmcp=allowlist(mcp-keep.lean.json)\nstarted=2026-01-01 00:00:00\n' \
    "$DERIVED" "$PROJ_ROOT_REAL" "$MODEL_DEF"
} > "$MARK"
{
  printf 'session=other-session\nproject=%s\nmodel=small/131k\nmode=lean\nmcp=off\nstarted=2026-01-01 00:00:00\n' \
    "$SB/home/work"
} > "$SB/home/work/.agenty-session"

ENV_EXTRA=()
both_sides reset_keep "L1: --list renders the shared server (marks, numbering, ~/… paths under HOME, model tags)" --list
if grep -q '\[this project\]' "$SUITE/oracle.out" \
  && grep -q 'model: big/262k (default)' "$SUITE/oracle.out" \
  && grep -q '~/work | model: small/131k$' "$SUITE/oracle.out" \
  && grep -qE "\| $SB/proj/my-proj\.v2 \| model: big/262k \(default\)" "$SUITE/oracle.out"
then
  # LOCA-29 quirk-2 FIX (operator decision 2026-12-09: "fix this"): the old
  # oracle's "${path/#$HOME/~}" was an identity — bash tilde-expands the
  # REPLACEMENT of a parameter expansion, so ~ became $HOME and --list always
  # printed the raw absolute path. The fix escapes the tilde
  # ("${path/#$HOME/\~}"): paths under $HOME now render ~/… (the
  # other-session line pinned above), paths outside it stay raw (the
  # [this project] line — $PROJ sits beside $HOME, not inside it). The
  # byte-diff above proves the Go runner renders identical text.
  ok "L1: ~/… shortening under HOME, raw outside it, (default) tag intact (quirk fixed, LOCA-29)"
else
  bad "L1: list content pins failed — oracle.out: $(head -c 300 "$SUITE/oracle.out" | tr '\n' '|')"
fi

both_sides reset_keep "L2: --list with claude args → warn ignored" --list -p hi
grep -q 'claude args are ignored with --list: -p hi' "$SUITE/oracle.err" \
  && ok "L2: --list args warn mirrored" \
  || bad "L2: --list args warn differs"

kill_iso
both_sides reset_keep "L3: --list with no server → 'No active tmux sessions.'" --list
grep -q '^No active tmux sessions\.$' "$SUITE/oracle.out" \
  && ok "L3: empty-server list mirrored" \
  || bad "L3: empty-server list differs"

# ================================================================= S — LIVE spawns
# Each side gets a fresh private tmux server started under ITS env -i (a pane
# inherits the SERVER's environment — the fixture-G lesson), and the pane's
# `agenty` resolves through a shim in $HOME/.local/bin that re-enters the
# runner under test with --in-session.
write_shim() {
  mkdir -p "$SB/home/.local/bin"
  if [[ "$1" == oracle ]]; then
    printf '#!/usr/bin/env bash\nexec bash %s "$@"\n' "$ROOT/bin/agenty" > "$SB/home/.local/bin/agenty"
  else
    printf '#!/usr/bin/env bash\nexec %s "$@"\n' "$GO_BIN" > "$SB/home/.local/bin/agenty"
  fi
  chmod +x "$SB/home/.local/bin/agenty"
}

wait_rec() {
  local i=0
  while (( i < 100 )) && [[ ! -s "$REC" ]]; do sleep 0.1; i=$((i+1)); done
}

spawn_pair() {  # $1=name; rest=wrapper args (ENV_EXTRA/CWD_DIR per caller)
  local name="$1"; shift
  kill_iso
  reset_art
  write_shim oracle
  run_side oracle "$@"
  wait_rec
  snap "$SUITE/oart"
  kill_iso
  reset_art
  write_shim go
  run_side go "$@"
  wait_rec
  snap "$SUITE/gart"
  diff_all "$name"
}

ENV_EXTRA=()
spawn_pair "S1: bare spawn — derived session name, marker, pane chain, exports"
if tmux_iso has-session -t "$DERIVED" 2>/dev/null; then
  ok "S1: session alive after spawn (pane holding at the read prompt)"
else
  bad "S1: derived session not alive after spawn"
fi
grep -q "^session=$DERIVED$" "$SUITE/gart/marker" 2>/dev/null \
  && grep -q '^mode=lean$' "$SUITE/gart/marker" \
  && grep -q '^mcp=allowlist(mcp-keep.lean.json)$' "$SUITE/gart/marker" \
  && grep -q "^project=$PROJ_ROOT_REAL$" "$SUITE/gart/marker" \
  && ok "S1: marker — session/mode/mcp/project fields (started normalized)" \
  || bad "S1: marker pins failed"
grep -q '^ENV CLAUDE_CODE_MAX_CONTEXT_TOKENS=229376$' "$SUITE/gart/rec" \
  && grep -q '^ENV LC_WORKER=0$' "$SUITE/gart/rec" \
  && grep -q '^ENV AGENTY_SESSION=1$' "$SUITE/gart/rec" \
  && ok "S1: pane env — -e flags (clamped caps, LC_WORKER=0, AGENTY_SESSION=1 stamp) reach the pane through the server" \
  || bad "S1: pane env pins failed"
grep -q "Started tmux session '$DERIVED' in $PROJ_ROOT_REAL (model: $MODEL_DEF, mode: lean, mcp: allowlist(mcp-keep.lean.json), subagents<=2)." "$SUITE/go.out" \
  && grep -q 'No TTY to attach to' "$SUITE/go.out" \
  && ok "S1: spawner stdout — Started report (plain, non-TTY) + attach hint" \
  || bad "S1: spawner stdout pins failed"

ENV_EXTRA=()
spawn_pair "S2: spawn with tricky args — printf %q round-trip through the pane shell" \
  -p 'hello world' 'a"b' '$x' '*'
# Lean argv layout (see D1): flags occupy ARG1–9, then the user args.
grep -q '^ARG10=-p$' "$SUITE/gart/rec" \
  && grep -q '^ARG11=hello world$' "$SUITE/gart/rec" \
  && grep -q '^ARG12=a"b$' "$SUITE/gart/rec" \
  && grep -q '^ARG13=\$x$' "$SUITE/gart/rec" \
  && grep -q '^ARG14=\*$' "$SUITE/gart/rec" \
  && ok "S2: pane re-parsed the quoted args byte-for-byte (-p + 4 tricky args)" \
  || bad "S2: quoting round-trip pins failed"

ENV_EXTRA=(AGENTY_BARE=1)
spawn_pair "S3: BARE spawn — marker mode=bare, pane runs --bare"
grep -q '^mode=bare$' "$SUITE/gart/marker" \
  && grep -q '^ARG1=--bare$' "$SUITE/gart/rec" \
  && ok "S3: bare mode marker + pane argv" \
  || bad "S3: bare spawn pins failed"

# S4: read-only project root → the marker falls back to the state dir.
if [[ "$(id -u)" == 0 ]]; then
  skip "S4: read-only-root marker fallback (running as root — -w always true)"
else
  chmod 555 "$PROJ_RO"
  CWD_DIR="$PROJ_RO"
  ENV_EXTRA=()
  spawn_pair "S4: read-only project root → state-dir marker fallback"
  CWD_DIR="$PROJ"
  chmod 755 "$PROJ_RO"
  if [[ -f "$SUITE/gart/st-$RO_HASH.marker" ]] \
     && grep -q "^session=ag-proj-ro-$RO_HASH\$" "$SUITE/gart/st-$RO_HASH.marker" \
     && grep -q "^model=$MODEL_DEF\$" "$SUITE/gart/st-$RO_HASH.marker" \
     && grep -q "^project=.*proj-ro\$" "$SUITE/gart/st-$RO_HASH.marker"; then
    ok "S4: marker landed in ~/.local/state/agenty/$RO_HASH.marker (read-only root, derived name ag-proj-ro-…)"
  else
    bad "S4: state-dir marker pins failed"
  fi
fi

# S5: stale marker (dead session) → the liveness loop skips it, fresh spawn.
# spawn_pair's reset_art would wipe the seeded marker, so the sides are driven
# manually here: seed → run → snapshot → kill → re-seed → run → compare.
seed_ghost() {
  printf 'session=ghost-session\nproject=%s\nmodel=small/131k\nmode=lean\nmcp=off\nstarted=2020-01-01 00:00:00\n' \
    "$PROJ_ROOT_REAL" > "$MARK"
}
kill_iso
seed_ghost
rm -f "$REC" "$LEAN"
write_shim oracle
ENV_EXTRA=()
run_side oracle
wait_rec; snap "$SUITE/oart"
kill_iso
seed_ghost
rm -f "$REC"
write_shim go
run_side go
wait_rec; snap "$SUITE/gart"
diff_all "S5: stale marker (dead session) → skipped, fresh spawn rewrites the marker"
grep -q "^session=$DERIVED$" "$SUITE/gart/marker" \
  && ok "S5: marker rewritten to the fresh derived session" \
  || bad "S5: stale-marker rewrite pin failed"

ENV_EXTRA=()
spawn_pair "S6: --session override names the spawned session" --session custom-name
grep -q '^session=custom-name$' "$SUITE/gart/marker" \
  && grep -q "Started tmux session 'custom-name'" "$SUITE/go.out" \
  && ok "S6: --session override honored (name + stdout)" \
  || bad "S6: --session override pins failed"

# ================================================================= R — reattach paths
kill_iso
new_iso new-session -d -s "$DERIVED" -c "$PROJ" "sleep 600"
tmux_iso has-session -t "$DERIVED" 2>/dev/null || bad "R setup: server does not list $DERIVED right after creation"
seed_reattach() {
  {
    printf 'session=%s\nproject=%s\nmodel=%s\nmode=lean\nmcp=allowlist(mcp-keep.lean.json)\nstarted=2026-01-01 00:00:00\n' \
      "$DERIVED" "$PROJ_ROOT_REAL" "$1"
  } > "$MARK"
}
seed_reattach "$MODEL_DEF"
ENV_EXTRA=()
both_sides reset_keep "R1: live session + marker → already-running report + no-TTY hint"
if grep -q "tmux session '$DERIVED' for $PROJ_ROOT_REAL is already running (model: $MODEL_DEF (default), started: 2026-01-01 00:00:00)." "$SUITE/oracle.out" \
  && grep -q "No TTY to attach to (or no tmux client to switch). Attach later with:  tmux attach -t $DERIVED" "$SUITE/oracle.out" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 0 ]]
then
  ok "R1: reattach report — model with (default) tag, started, attach hint, rc 0"
else
  bad "R1: reattach report pins failed — oracle.out: $(head -c 300 "$SUITE/oracle.out" | tr '\n' '|')"
fi

seed_reattach "$MODEL_DEF"
both_sides reset_keep "R2: reattach with claude args → ignored warn" -p hi
grep -q 'reloading the live session - these claude args are ignored: -p hi' "$SUITE/oracle.err" \
  && ok "R2: args-ignored warn mirrored" \
  || bad "R2: args-ignored warn differs"

seed_reattach "small/131k"
both_sides reset_keep "R3: marker model != default → no (default) tag"
grep -q "model: small/131k," "$SUITE/oracle.out" \
  && ! grep -q '(default)' "$SUITE/oracle.out" \
  && ok "R3: non-default marker model rendered without the tag" \
  || bad "R3: non-default marker pins failed"

seed_reattach "$MODEL_DEF"
both_sides reset_keep "R4: --new against a live session → die" --new
grep -q "session '$DERIVED' already exists (drop --new, or pass --session <other>)" "$SUITE/oracle.err" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 1 ]] \
  && ok "R4: --new collision die mirrored" \
  || bad "R4: --new collision differs"

# R5: LOCA-25 transitional — a live PRE-RENAME lc- session with no marker must
# be attached to (legacy derived-name candidate), never double-spawned beside.
kill_iso
new_iso new-session -d -s "$LEGACY_DERIVED" -c "$PROJ" "sleep 600"
tmux_iso has-session -t "$LEGACY_DERIVED" 2>/dev/null \
  || bad "R5 setup: server does not list $LEGACY_DERIVED right after creation"
ENV_EXTRA=()
both_sides reset_art "R5: live legacy lc- session, no marker → already-running report on the OLD name"
if grep -q "tmux session '$LEGACY_DERIVED' for $PROJ_ROOT_REAL is already running" "$SUITE/oracle.out" \
  && grep -q "tmux attach -t $LEGACY_DERIVED" "$SUITE/oracle.out" \
  && [[ "$(cat "$SUITE/oracle.rc")" == 0 ]]
then
  ok "R5: legacy lc- session reattached by derived-name fallback (no double spawn)"
else
  bad "R5: legacy reattach pins failed — oracle.out: $(head -c 300 "$SUITE/oracle.out" | tr '\n' '|')"
fi

# ================================================== H — LOCA-282 focus-steal gate
# H1 — --help is a first-class flag: usage text, rc 0, byte-identical on both
# runners (diff_all), and — the incident's trigger — it must NEVER fall
# through to the session-resolution/attach path.
both_sides reset_keep "H1: --help prints usage, rc 0, no attach side effects" --help
if [[ "$(cat "$SUITE/oracle.rc")" == 0 ]] \
  && grep -qF 'usage: agenty' "$SUITE/oracle.out" \
  && grep -qF 'show this help' "$SUITE/go.out" \
  && ! grep -q "already running" "$SUITE/oracle.out"; then
  ok "H1: --help usage on both sides, rc 0, never attaches"
else
  bad "H1: --help pins failed — out: $(head -c 200 "$SUITE/oracle.out" | tr '\n' '|')"
fi

# H2 — the attach gate end to end through REAL panes. The incident mechanism:
# an agent pane invoked agenty; the attach path ran switch-client; tmux 3.4
# falls back to the server's CURRENT client when the calling pane has no
# client of its own, dragging the human's client out of the session they were
# typing in. The shim logs every tmux call the wrapper makes, so the gate's
# decision is observable from outside. LC_WORKER/AGENTY_SESSION are cleared
# (env -i) so the session-NAME backstop does the work — the shape every
# pre-stamp legacy session has. Zero clients on the private server makes the
# fall-through deterministic: switch-client fails ("no current client"), the
# runner ends on the no-TTY line, and the pins read the shim log.
gate_pane() {  # $1=side (oracle|go), $2=pane session name, $3=shim log path
  local side="$1" pname="$2" logf="$3" runner
  if [[ "$side" == oracle ]]; then runner="bash $ROOT/bin/agenty"; else runner="$GO_BIN"; fi
  kill_iso
  rm -f "$logf"
  new_iso new-session -d -s "$DERIVED" -c "$PROJ" "sleep 600"
  seed_reattach "$MODEL_DEF"
  new_iso new-session -d -s "$pname" \
    "cd '$PROJ' && env -i PATH='$SUITE/shim:$SUITE/bin:$PATH' HOME='$SB/home' SHELL='$BASH_BIN' LANG=C.UTF-8 TMUX_TMPDIR='$SUITE/tmux' TMPDIR='$SUITE/tmp' AGENTY_VLLM_URL='$BASE_URL' TMUX_SHIM_LOG='$logf' TMUX=\"\$(printenv TMUX)\" timeout --foreground 60 $runner > '$SUITE/h2.$side.$pname.out' 2>&1; sleep 300"
}
wait_gate_done() {  # $1=runner output file — the wrapper's no-TTY line lands there when it ends
  local i=0
  while (( i < 200 )); do
    grep -qF "No TTY to attach to" "$1" 2>/dev/null && return 0
    sleep 0.1
    i=$((i+1))
  done
  return 1
}
for side in oracle go; do
  gate_pane "$side" "ag-gatepane-$side" "$SUITE/h2.$side.ag.log"
  wait_gate_done "$SUITE/h2.$side.ag-gatepane-$side.out" || true
  if grep -q "display-message" "$SUITE/h2.$side.ag.log" 2>/dev/null \
    && ! grep -q "switch-client" "$SUITE/h2.$side.ag.log" 2>/dev/null; then
    ok "H2-$side: agent pane (ag- session name, no stamps) — gate blocks switch-client"
  else
    bad "H2-$side: gate-block pin failed — log: $(tr '\n' '|' < "$SUITE/h2.$side.ag.log" 2>/dev/null | head -c 300)"
  fi
  gate_pane "$side" "work-gatepane-$side" "$SUITE/h2.$side.work.log"
  wait_gate_done "$SUITE/h2.$side.work-gatepane-$side.out" || true
  if grep -q "switch-client" "$SUITE/h2.$side.work.log" 2>/dev/null; then
    ok "H2-$side: human pane (non-agenty session name) — switch-client still attempted"
  else
    bad "H2-$side: human-path pin failed — log: $(tr '\n' '|' < "$SUITE/h2.$side.work.log" 2>/dev/null | head -c 300)"
  fi
done
kill_iso

result
(( FAIL == 0 )) || exit 1
exit 0