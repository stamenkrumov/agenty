#!/usr/bin/env bash
# tests/builder.sh — LOCA-180 hermetic behavior suite for `agenty builder`
# (the standalone builder face: HTTP server over the builder core, the
# builder-only screen, the JSON API, the background session).
#
# Hermetic by construction, the panel suite's pattern: a throwaway HOME with
# sandboxed flow scopes and workflows target (AGENTY_FLOWS_DIR /
# AGENTY_FLOWS_GLOBAL_DIR / AGENTY_WORKFLOWS_DIR), throwaway loopback ports,
# and env -i for every launch — nothing here touches the live install, the
# running watcher, real config or the real flow catalog. The binary is
# byte-identical between test and production (only the environment differs).
#
# Pins the task's acceptance criteria end to end:
#   1. the builder-only screen is served (and carries no framework nav)
#   2. the API round-trip save → load → compile lands real files
#   3. SIGTERM and SIGINT stop the server cleanly (the panel's stop_case
#      precedent: exit 0, one stop line, nothing after it)
#   4. the background session (-d / stop) and the bind refusals behave
#   5. (LOCA-181) the editor screen's structure, the no-external-dependency
#      rule and the skills catalog route the step inspector reads
#
# SKIPs cleanly (exit 0) when the Go toolchain or the required tools are
# missing. Wired into tests/smoke.sh behind AGENTY_SKIP_WATCHER_SUITE — the
# same flag the pre-commit hook uses.
set -u

# Same tmux-scrub incident note as tests/watcher.sh / tests/panel.sh:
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
for t in curl python3 sed awk grep date find stat bash id seq ls mktemp hostname; do
  command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
done
if [[ -n "$missing" ]]; then
  skip "missing tools:$missing — builder suite not run"
  result; exit 0
fi

GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
elif [[ -x "$HOME/.local/go/bin/go" ]]; then
  GO="$HOME/.local/go/bin/go"
fi
if [[ -z "$GO" ]]; then
  skip "no Go toolchain (PATH or ~/.local/go) — builder suite not run"
  result; exit 0
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/agenty-builder.XXXXXX")"
BUILDER_PID=""
HOME_DIR="$SUITE/home"
BG_PID_FILE="$HOME_DIR/.local/state/agenty/builder/builder.pid"
cleanup() {
  if [[ -n "$BUILDER_PID" ]]; then
    kill "$BUILDER_PID" 2>/dev/null
    wait "$BUILDER_PID" 2>/dev/null
  fi
  # a background session left over from a failed check never outlives the suite
  local bgpid
  bgpid="$(cat "$BG_PID_FILE" 2>/dev/null)" || true
  if [[ -n "$bgpid" ]]; then kill "$bgpid" 2>/dev/null; fi
  rm -rf "$SUITE"
}
trap cleanup EXIT

# ------------------------------------------------------- sandboxed layout
FLOWS_PROJ="$SUITE/flows-proj"
FLOWS_GLOBAL="$SUITE/flows-global"
WORKFLOWS="$SUITE/workflows"
SKILLS="$SUITE/skills"
mkdir -p "$SUITE/bin" "$HOME_DIR/.config/agenty" "$FLOWS_PROJ" "$FLOWS_GLOBAL" "$WORKFLOWS" "$SKILLS"
# One catalog skill for the step inspector's attachment list (LOCA-181):
# the same frontmatter shape the panel suite's fixtures use.
cat > "$SKILLS/suite-skill.md" <<'MD'
---
name: suite-skill
description: builder suite skill
---

Do the suite thing with the skill attached.
MD

# The hermetic environment every launch carries: the builder's two flow
# scopes, the compiled-workflow target and the skills catalog, all inside
# the throwaway tree.
BUILDER_ENV=(
  "HOME=$HOME_DIR"
  "PATH=$SUITE/bin:/usr/bin:/bin"
  "AGENTY_FLOWS_DIR=$FLOWS_PROJ"
  "AGENTY_FLOWS_GLOBAL_DIR=$FLOWS_GLOBAL"
  "AGENTY_WORKFLOWS_DIR=$WORKFLOWS"
  "AGENTY_SKILLS_DIR=$SKILLS"
)

free_port() {
  python3 -c 'import socket
s=socket.socket()
s.bind(("127.0.0.1",0))
print(s.getsockname()[1])
s.close()'
}

# ---------------------------------------------- build the binary + go tests
if ! (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" build -trimpath -o "$SUITE/bin/agenty" ./cmd/agenty) > "$SUITE/build.log" 2>&1; then
  bad "go build failed:$(sed -n '1,5p' "$SUITE/build.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "go build succeeds (builder suite binary)"

if (cd "$GO_MOD" && PATH="$(dirname "$GO"):$PATH" GOPROXY=off CGO_ENABLED=0 \
      "$GO" test -run 'Builder' ./cmd/agenty/) > "$SUITE/gotest.log" 2>&1; then
  ok "go test -run Builder green (builder CLI unit tests)"
else
  bad "go test -run Builder failed:$(sed -n '1,8p' "$SUITE/gotest.log" | sed 's/^/ | /' | tr '\n' ';')"
fi

# ------------------------------------------------------------ help surface
# The help is the first thing a person reads: the port, the flags and the
# localhost-first note all live there.
if env -i "$SUITE/bin/agenty" builder --help > "$SUITE/help.log" 2>&1; then
  if grep -q '8422' "$SUITE/help.log" && grep -q -- '--no-browser' "$SUITE/help.log"; then
    ok "builder --help documents the port, the flags and the browser switch"
  else
    bad "builder --help is missing the port or the flags"
  fi
else
  bad "builder --help exited non-zero"
fi
if env -i "$SUITE/bin/agenty" builder --bogus > "$SUITE/bogus.log" 2>&1; then
  bad "an unknown flag was accepted (want a refusal)"
else
  grep -q 'unknown option' "$SUITE/bogus.log" \
    && ok "an unknown flag is refused with the builder's own wording" \
    || bad "unknown-flag refusal says something else: $(head -c 160 "$SUITE/bogus.log" | tr '\n' ';')"
fi

# ------------------------------------------------------- launch the server
PORT="$(free_port)"
BASE="http://127.0.0.1:$PORT"

env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder --no-browser --port "$PORT" \
  > "$SUITE/builder.log" 2>&1 &
BUILDER_PID=$!

wait_ready() { # up to ~5 s for the health endpoint to answer
  local i code
  for i in $(seq 1 50); do
    if ! kill -0 "$BUILDER_PID" 2>/dev/null; then return 1; fi
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "$BASE/api/health" 2>/dev/null)"
    [[ "$code" == "200" ]] && return 0
    sleep 0.1
  done
  return 1
}

if ! wait_ready; then
  bad "builder did not become ready on port $PORT:$(sed -n '1,6p' "$SUITE/builder.log" | sed 's/^/ | /' | tr '\n' ';')"
  result; exit 1
fi
ok "agenty builder starts and answers /api/health on the configured port"

http_code() { # method url [curl args...]
  local m="$1" u="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' --max-time 5 -X "$m" "$@" "$u"
}

# ------------------------------------------------------- the screen (AC 1)
code="$(http_code GET "$BASE/")"
body="$(curl -s --max-time 5 "$BASE/")"
if [[ "$code" == "200" && "$body" == *'agenty builder'* && "$body" == *'/builder/app.css'* && "$body" == *'Compile'* ]]; then
  ok "GET / serves the builder-only screen"
else
  bad "GET / did not serve the builder screen (code=$code)"
fi
if [[ "$body" != *'data-screen='* && "$body" != *'/ui/app.js'* ]]; then
  ok "the builder screen carries no framework navigation"
else
  bad "the builder screen carries panel/ui shell markers (it must be builder-only)"
fi

ctype="$(curl -s -o /dev/null -w '%{content_type}' --max-time 5 "$BASE/builder/app.css")"
[[ "$ctype" == text/css* ]] && ok "the stylesheet is served as text/css" \
                            || bad "app.css content-type = '$ctype' (want text/css)"
ctype="$(curl -s -o /dev/null -w '%{content_type}' --max-time 5 "$BASE/builder/app.js")"
[[ "$ctype" == *javascript* ]] && ok "the script is served as javascript" \
                               || bad "app.js content-type = '$ctype' (want javascript)"
# The screen's own client must carry the mutation discipline: the compile
# route is json-guarded, so a fetch without the JSON content type gets a 415
# and the Compile button would look broken. (The curl checks below set the
# header by hand and would not catch this — the source pin does, the same
# shape as the panel suite's app.js dataset grep.)
if curl -s --max-time 5 "$BASE/builder/app.js" \
     | grep -qF 'headers: { "Content-Type": "application/json" }'; then
  ok "the screen's compile call carries the JSON content type"
else
  bad "app.js compile fetch lacks the Content-Type header (the screen would get 415)"
fi
code="$(http_code GET "$BASE/nope")"
[[ "$code" == "404" ]] && ok "an unknown route is a 404" || bad "GET /nope = $code (want 404)"

# ------------------------------------- the editor screen (LOCA-181, AC 1/2)
# The editor lives on the same three assets the standalone face serves, so
# the web UI section (LOCA-182) mounts the identical files. The checks pin
# the editor's structure the way the panel suite pins its app.js: the screen
# carries the toolbar, the inspector, the zoom readout and the a11y status
# line; the script carries the drag, the keyboard loop, the zoom wrapper and
# the per-branch condition handles; the save goes out as a guarded PUT.
for want in 'id="toolbar"' 'id="inspector"' 'id="zoomPct"' 'aria-live' 'id="boardInner"'; do
  if [[ "$body" == *"$want"* ]]; then
    ok "the screen carries the editor marker $want"
  else
    bad "the screen is missing the editor marker $want"
  fi
done
js="$(curl -s --max-time 5 "$BASE/builder/app.js")"
css="$(curl -s --max-time 5 "$BASE/builder/app.css")"
for want in 'pointerdown' 'keydown' 'boardInner' 'data-branch' 'method: "PUT"' 'snap'; do
  if [[ "$js" == *"$want"* ]]; then
    ok "app.js carries the editor marker $want"
  else
    bad "app.js is missing the editor marker $want"
  fi
done
[[ "$css" == *'.fb.sel'* && "$css" == *'.handle'* ]] \
  && ok "app.css carries the selected-block ring and the connect handles" \
  || bad "app.css is missing the editor's selection/handle styles"
# AC 4 — no external JS/CSS dependencies are fetched at runtime: not one
# served byte of the three assets may carry a remote URL (fonts fall back to
# system faces; the builder must render with no internet at all).
ext=0
for src in "$body" "$js" "$css"; do
  # the SVG namespace URI is an identifier, never a fetch — strip it, then
  # any remaining remote URL is an external dependency.
  if printf '%s' "$src" | sed 's|http://www.w3.org/2000/svg||g' | grep -q 'https\?://'; then ext=1; fi
done
[[ "$ext" == "0" ]] && ok "the three assets carry no external URLs (no runtime fetches)" \
                    || bad "an asset carries a remote URL (external dependency?)"

# ------------------------------------------------- the API round-trip (AC 4)
cat > "$SUITE/flow-suite.json" <<'JSON'
{"schema":"agenty.flow/v1","name":"suite","description":"suite round trip",
 "nodes":[{"id":"n1","type":"start","x":0,"y":0},
          {"id":"n3","type":"step","title":"Do the suite thing","body":"Do the suite thing carefully","x":200,"y":0},
          {"id":"n2","type":"end","x":400,"y":0}],
 "edges":[{"from":"n1","to":"n3"},{"from":"n3","to":"n2"}]}
JSON

code="$(http_code POST "$BASE/api/flows" -H 'Content-Type: application/json' --data '{"name":"suite"}')"
[[ "$code" == "201" ]] && ok "POST /api/flows creates the starter skeleton (201)" \
                       || bad "POST /api/flows = $code (want 201)"
[[ -f "$FLOWS_PROJ/suite.json" ]] && ok "the starter is written into the project scope" \
                                  || bad "no starter file at $FLOWS_PROJ/suite.json"
code="$(http_code POST "$BASE/api/flows" -H 'Content-Type: application/json' --data '{"name":"suite"}')"
[[ "$code" == "409" ]] && ok "a second new on the same name is a 409 conflict" \
                       || bad "second POST /api/flows = $code (want 409)"

code="$(http_code PUT "$BASE/api/flows/suite" -H 'Content-Type: application/json' --data @"$SUITE/flow-suite.json")"
[[ "$code" == "200" ]] && ok "PUT /api/flows/<name> saves the graph (200)" \
                       || bad "PUT /api/flows/suite = $code (want 200)"

body="$(curl -s --max-time 5 "$BASE/api/flows/suite")"
if [[ "$body" == *'"n3"'* && "$body" == *'"scope":"project"'* && "$body" == *'Do the suite thing carefully'* ]]; then
  ok "GET loads the saved graph back (the save landed on disk)"
else
  bad "GET /api/flows/suite missing the saved graph: $(printf '%s' "$body" | head -c 200)"
fi

body="$(curl -s --max-time 5 -X POST -H 'Content-Type: application/json' "$BASE/api/flows/suite/validate")"
[[ "$body" == *'"clean":true'* ]] && ok "validate reports the saved graph clean" \
                                 || bad "validate says not clean: $(printf '%s' "$body" | head -c 200)"

body="$(curl -s --max-time 5 -X POST -H 'Content-Type: application/json' "$BASE/api/flows/suite/compile")"
if [[ "$body" == *'suite.md'* && -f "$WORKFLOWS/suite.md" ]] \
   && grep -q 'Do the suite thing carefully' "$WORKFLOWS/suite.md"; then
  ok "compile writes the real compiled workflow into the catalog dir"
else
  bad "compile did not land $WORKFLOWS/suite.md: $(printf '%s' "$body" | head -c 200)"
fi

body="$(curl -s --max-time 5 "$BASE/api/flows")"
if [[ "$body" == *'"name":"suite"'* && "$body" == *'"blocks":3'* && "$body" == *'"scope":"project"'* ]]; then
  ok "the list shows the flow with its block count"
else
  bad "list missing the flow summary: $(printf '%s' "$body" | head -c 200)"
fi

# ------------------------------- the skills catalog (LOCA-181, inspector)
# The step inspector's skill attachments come from the catalog over a
# read-only route on this face — the same engine lookup the panel uses.
body="$(curl -s --max-time 5 "$BASE/api/skills")"
if [[ "$body" == *'"name":"suite-skill"'* && "$body" == *'builder suite skill'* ]]; then
  ok "GET /api/skills lists the sandbox catalog for the inspector"
else
  bad "GET /api/skills missing the sandbox skill: $(printf '%s' "$body" | head -c 200)"
fi

# ------------------------------------------------------- the refusals
code="$(http_code PUT "$BASE/api/flows/suite" -H 'Content-Type: text/plain' --data 'not json')"
[[ "$code" == "415" ]] && ok "a mutation without the JSON content type is a 415" \
                      || bad "PUT without content type = $code (want 415)"
code="$(http_code PUT "$BASE/api/flows/suite" -H 'Content-Type: application/json' --data '{"schema":')"
[[ "$code" == "400" ]] && ok "a truncated flow document is a 400" \
                       || bad "PUT truncated JSON = $code (want 400)"
code="$(http_code GET "$BASE/api/flows/nope")"
[[ "$code" == "404" ]] && ok "an unknown flow is a 404" || bad "GET unknown flow = $code (want 404)"
code="$(http_code GET "$BASE/api/flows/x.json")"
[[ "$code" == "400" ]] && ok "a name the core refuses is a 400, never a silent miss" \
                      || bad "GET x.json = $code (want 400)"

code="$(http_code DELETE "$BASE/api/flows/suite")"
[[ "$code" == "200" ]] && ok "DELETE removes the flow (200)" || bad "DELETE = $code (want 200)"
[[ ! -f "$FLOWS_PROJ/suite.json" ]] && ok "the flow file is gone after the delete" \
                                    || bad "the flow file survived the delete"
code="$(http_code GET "$BASE/api/flows/suite")"
[[ "$code" == "404" ]] && ok "the deleted flow is a 404" || bad "GET after delete = $code (want 404)"
[[ -f "$WORKFLOWS/suite.md" ]] && ok "the delete leaves the compiled workflow alone (a catalog file)" \
                               || bad "the compiled workflow vanished with the flow"

# ------------------------------------------------------ port-bind conflict
env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder --no-browser --port "$PORT" \
  > "$SUITE/builder2.log" 2>&1 &
SECOND_PID=$!
conflict=0
for i in $(seq 1 30); do
  if ! kill -0 "$SECOND_PID" 2>/dev/null; then conflict=1; break; fi
  sleep 0.1
done
if [[ "$conflict" == "1" ]] && grep -qi 'address already in use\|bind' "$SUITE/builder2.log"; then
  ok "a second bind on the same port is refused cleanly"
else
  bad "second builder on port $PORT did not fail cleanly (running=$conflict): $(sed -n '1,4p' "$SUITE/builder2.log" | tr '\n' ';')"
fi
kill "$SECOND_PID" 2>/dev/null; wait "$SECOND_PID" 2>/dev/null

# --------------------------------- LOCA-180 AC 3: a clean stop for each signal
# The panel's stop_case, verbatim in shape: exit code 0, the stop line
# exactly once, and nothing at all after it — the LOCA-35 fall-through
# (wrapper output after the stop line) pinned out for the builder too.
stop_case() { # $1 = signal name (TERM|INT), $2 = log file name
  local sig="$1" log="$SUITE/$2" pid rc exited=0 i code port
  port="$(free_port)"
  env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder --no-browser --port "$port" \
    > "$log" 2>&1 &
  pid=$!
  for i in $(seq 1 50); do
    kill -0 "$pid" 2>/dev/null || break
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$port/api/health" 2>/dev/null)"
    [[ "$code" == "200" ]] && break
    sleep 0.1
  done
  if [[ "$code" != "200" ]]; then
    bad "SIG$sig case: builder never became ready on port $port:$(sed -n '1,4p' "$log" | sed 's/^/ | /' | tr '\n' ';')"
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
  local stops
  stops="$(grep -c 'agenty builder stopped' "$log" 2>/dev/null)"
  local after
  after="$(awk '/agenty builder stopped/{found=1; next} found && NF' "$log" 2>/dev/null | head -3 | tr '\n' ';')"
  if [[ "$rc" == "0" && "$stops" == "1" && -z "$after" ]]; then
    ok "SIG$sig stop: builder exits 0 with nothing logged after its stop line"
  else
    bad "SIG$sig stop: rc=$rc stop-lines=$stops output-after-stop='$after' (LOCA-35 fall-through?)"
  fi
}

stop_case TERM stop-term.log
stop_case INT  stop-int.log

# ------------------------------------------- the background session (-d/stop)
BGPORT="$(free_port)"
if env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder -d --no-browser --port "$BGPORT" \
     > "$SUITE/bg-launch.log" 2>&1 && grep -q 'started in background' "$SUITE/bg-launch.log"; then
  ok "builder -d spawns the background session and confirms"
else
  bad "builder -d did not confirm a background session: $(sed -n '1,4p' "$SUITE/bg-launch.log" | tr '\n' ';')"
fi
code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$BGPORT/api/health" 2>/dev/null)"
[[ "$code" == "200" ]] && ok "the background session answers health on its port" \
                       || bad "background session not reachable (code=$code)"
[[ -s "$BG_PID_FILE" ]] && ok "the session wrote its pid record" \
                        || bad "no pid record at $BG_PID_FILE"
grep -q 'listening on' "$HOME_DIR/.local/state/agenty/builder/builder.log" 2>/dev/null \
  && ok "the session's own log carries the start line" \
  || bad "builder.log has no listening line"

if env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder -d --no-browser --port "$BGPORT" \
     > "$SUITE/bg-second.log" 2>&1 && grep -q 'already running' "$SUITE/bg-second.log"; then
  ok "a second -d is a no-op that points at the running session"
else
  bad "second -d did not confirm the running session: $(sed -n '1,4p' "$SUITE/bg-second.log" | tr '\n' ';')"
fi

if env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder stop > "$SUITE/bg-stop.log" 2>&1 \
     && grep -q 'stopped the background session' "$SUITE/bg-stop.log"; then
  ok "builder stop signals the session and confirms"
else
  bad "builder stop did not confirm: $(sed -n '1,4p' "$SUITE/bg-stop.log" | tr '\n' ';')"
fi
code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$BGPORT/api/health" 2>/dev/null)"
[[ "$code" != "200" ]] && ok "the port is free after the stop" || bad "port $BGPORT still answers after stop ($code)"
[[ ! -s "$BG_PID_FILE" ]] && ok "the pid record is gone after the stop" \
                          || bad "pid record survived the stop"
grep -q 'agenty builder stopped' "$HOME_DIR/.local/state/agenty/builder/builder.log" 2>/dev/null \
  && ok "the session's own log carries its stop line" \
  || bad "builder.log has no stop line after the stop"

if env -i "${BUILDER_ENV[@]}" "$SUITE/bin/agenty" builder stop > "$SUITE/bg-stop2.log" 2>&1 \
     && grep -q 'no running session' "$SUITE/bg-stop2.log"; then
  ok "stop with no session says so (and stays a no-op)"
else
  bad "stop with no session: $(sed -n '1,4p' "$SUITE/bg-stop2.log" | tr '\n' ';')"
fi

# ------------------------------------------------------------ log hygiene
if grep -q 'listening on' "$SUITE/builder.log" 2>/dev/null; then
  ok "startup line logged (port/bind)"
else
  bad "no startup line in builder.log"
fi

result
[[ $FAIL -eq 0 ]] || exit 1
exit 0