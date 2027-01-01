#!/usr/bin/env bash
#
# tests/watcher.sh — hermetic BEHAVIOR suite for the task-rotation watcher.
#
# Why this exists (LOCA-10): the watcher decides when to spawn, rotate,
# reclaim and skip worker sessions around real Paca boards. Testing it must
# never touch the real machine's install, tmux sessions, project repos or
# boards. Everything the watcher talks to is stubbed:
#
#   - $HOME is a throwaway sandbox per scenario (state, logs, config),
#   - tmux runs against a private server (TMUX_TMPDIR inside the sandbox,
#     with $TMUX unset so the inherited pane pointer cannot override it),
#   - the wrapper (AGENTY_BIN) is a stub that only records invocations,
#   - the Paca board REST API and vLLM /metrics are served by a local stub
#     server on 127.0.0.1 (ephemeral port) with per-scenario fixtures,
#   - WATCH_SCAN_DIRS points at fake project dirs the suite creates.
#
# The watcher runs in --once mode (single deterministic pass, no flock, no
# daemon) with all cooldowns at 0 and WATCH_NEW_SESSION_MODE=-p (headless
# spawn path: no REPL typing, no MCP settle wait), so each pass is fast.
# S18/S19 override WATCH_NEW_SESSION_MODE back to EMPTY and swap the stub
# wrapper for one that really creates a session (fresh marker + tmux pane
# running a fake REPL), so do_spawn's interactive typed-prompt path —
# repl_ready gate, chunked send, Enter, the session-scoped conv_prompt_fresh
# verify and its retry loop — runs end to end. That path needs a real pane,
# so those scenarios are the slower ones (~10–70 s each).
#
# Coverage: discovery + decision table, PULL spawn on a board with work,
# board-empty skip + recheck backoff, Blocked-lane exclusion, Epic-only lane
# exclusion, no-active-sprint, fail-open "unknown" spawn when the board API
# is down (an unmapped project instead SKIPS the spawn — LOCA-176),
# busy-engine gate (no free slot),
# external-session exemption, handoff rotation (C-c → kill → CONTINUE),
# done-marker rotation (board with work AND board empty), zombie (EXITED)
# reclaim, stuck-session reclaim, stall reclaim, pause file, --status
# read-only rendering, the LOCA-14 legacy-marker fallback (S20: a
# pre-rename done marker is honoured and consumed from its actual path),
# the LOCA-25 session-name migration (S23: ag- derivation + transitional
# lc- recognition),
# and the interactive typed-prompt verification
# (S18: a <pasted_content>-wrapped submission — the claude 2.1.337 shape —
# verifies on attempt 1; S19: an inconclusive verify with a BUSY REPL must
# not re-type a duplicate prompt — both LOCA-11 guards), the autopark churn
# guard (S21: consecutive no-progress deferral rotations park the In Progress
# task to Blocked + audit comment; S22: the retry valve returns a parked task
# to Todo after the window, and WATCH_AUTOPARK_RETRY=0 disables the valve),
# and the LOCA-4 dependency-maintenance watcher gets the M family (M01–M08,
# see the scenario
# block): idle gate, one task per finding in the Maintenance sprint, dedupe
# comments, breaking-change flagging, the activation gate, gradle report
# parsing, and the --dry-run / --status read-only modes.
#
# Exit: 0 = no failures, 1 = at least one FAIL. The sandbox dir is kept for
# debugging when the suite fails (or always with LC_WATCHER_KEEP=1).

set -u

# INCIDENT 2026-12-07 (LOCA-10 overnight): tmux isolation here relies on
# TMUX_TMPDIR, but $TMUX — inherited by every process inside a tmux pane —
# takes precedence over it: with $TMUX set, ANY tmux command from this suite
# (tmux_iso kill-server in new_sandbox/cleanup) connects to the REAL server
# and kills it, along with every session on it — including the very worker
# session running the suite. That killed 16+ watcher-spawned worker sessions
# between 00:15 and 10:32 on 2026-12-07 (each ~2 min after spawn, each
# leaving an abandoned /tmp/lc-watcher-tests.* sandbox; the runner's Bash
# tool died with exit 137 and the suite child with SIGTERM "Terminated").
# Worker sessions always run inside a tmux pane, so this suite MUST scrub
# $TMUX before any tmux call. run_watch/run_status already scrub the whole
# environment via `env -i`; this covers the suite's own tmux usage.
unset TMUX

# LOCA-226: never inherit a git redirection or identity. Under the pre-commit
# hook (a worktree checkout) git exports GIT_DIR pointing at the worktree's
# gitdir inside the host repo — every fixture git command would then resolve
# against the HOST repo regardless of -C (fixture init re-initializes it,
# config writes the fixture identity into it, commits land on its branch —
# the 2026-12-22 incident). The fixture calls go through git_fx below, which
# strips the redirection per invocation; this covers what the suite inherits.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE \
      GIT_PREFIX GIT_CONFIG_PARAMETERS \
      GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE \
      GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
WATCH_SH="$ROOT/watchers/task-rotation/watch.sh"
MAINT_SH="$ROOT/watchers/maintenance/maintenance.sh"
BASH_RUN="$(command -v bash)"

PASS=0; FAIL=0; SKIP=0
ok()  { PASS=$((PASS+1)); printf 'PASS  %s\n' "$*"; }
bad() { FAIL=$((FAIL+1)); printf 'FAIL  %s\n' "$*"; }
# LOCA-67: S33–S35 drive the Go binary and SKIP cleanly when no toolchain is
# reachable — the suite stays green on hosts without Go, like the parity
# harnesses (their SKIPs are counted here too, so the RESULT line stays honest).
skipnote() { SKIP=$((SKIP+1)); printf 'SKIP  %s — %s\n' "$1" "$2"; }

# LOCA-226: fixture git runner — strips the git REDIRECTION variables per
# invocation so a fixture repo stays inside its sandbox even when the
# environment is polluted (tests/smoke.sh's worktree regression scenario
# re-exports the hook shape on purpose). Identity variables are NOT stripped
# here — m31_seed_repo pins commit dates with GIT_AUTHOR_DATE/GIT_COMMITTER_DATE
# deliberately; the entry-level unset above covers the inherited ones.
GIT_SANIT_VARS=(GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
                GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE
                GIT_PREFIX GIT_CONFIG_PARAMETERS)
git_fx() {
  local -a _e=(env); local _v
  for _v in "${GIT_SANIT_VARS[@]}"; do _e+=(-u "$_v"); done
  "${_e[@]}" git "$@"
}

# ------------------------------------------------------------- preflight
for t in tmux jq python3 pstree curl find sha256sum md5sum date stat sed awk git; do
  command -v "$t" >/dev/null 2>&1 || bad "required tool missing: $t"
done
if (( FAIL > 0 )); then
  printf 'RESULT: 0 passed, %d failed — preflight failed, suite cannot run\n' "$FAIL"
  exit 1
fi

SUITE="$(mktemp -d "${TMPDIR:-/tmp}/lc-watcher-tests.XXXXXX")"
# LOCA-172: TMPDIR is redirected into the suite for every fixture run — the
# watcher's prompt temp files (Go os.CreateTemp / oracle mktemp) and any
# fixture mktemp then land here and die with the SUITE cleanup trap instead
# of accumulating in the real /tmp.
mkdir -p "$SUITE/live" "$SUITE/tmux" "$SUITE/tmp"
KEEP_LOG="$SUITE/stub-spawn.log"; : > "$KEEP_LOG"
# The stub adapter's binary for S33–S35 (LOCA-67): the registry's availability
# check (agentsAvailable) is a PATH lookup and nothing else — the binary itself
# is never executed (the spawn runs the REPL wrapper stub; the pane runs the
# fake python REPL). Without it on PATH the registry refuses the candidate and
# the watcher would silently fall back to the compiled-in claude-code defaults.
mkdir -p "$SUITE/stubbin"
printf '#!/bin/sh\nexit 0\n' > "$SUITE/stubbin/stub-agent"
chmod +x "$SUITE/stubbin/stub-agent"

cleanup() {
  [[ -n "${SERVER_PID:-}" ]] && kill "$SERVER_PID" 2>/dev/null
  TMUX_TMPDIR="$SUITE/tmux" tmux kill-server 2>/dev/null || true
  if (( FAIL > 0 )) || [[ "${LC_WATCHER_KEEP:-0}" == "1" ]]; then
    printf 'sandbox kept for debugging: %s\n' "$SUITE"
  else
    rm -rf "$SUITE"
  fi
}
trap cleanup EXIT

# ------------------------------------------------------- stub HTTP server
# Serves, from control files under $SUITE/live that the harness rewrites per
# scenario: vLLM /metrics, and the Paca REST shapes board_work consumes
# (sprints, task-statuses, task-types, tasks with server-side
# sprint_id/status_id filtering). Anything else → 404 (curl -f fails → the
# watcher's "unknown" fail-open path).
#
# LOCA-4 extends the stub with the write endpoints the maintenance watcher
# uses (verified against the live paca stack v0.15.0): POST tasks / sprints /
# task comments and PATCH tasks. Every write is appended as one JSON line to a
# recording file under $SUITE/live (cleared per scenario by new_sandbox), and
# is ALSO reflected into the board fixtures — created tasks and PATCHed
# statuses show up in later GETs exactly like the real API would.
cat > "$SUITE/stub_server.py" <<'PY'
import http.server, json, os, sys, urllib.parse

LIVE = os.path.abspath(sys.argv[1])
PORTFILE = sys.argv[2]

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _raw(self, code, body, ctype="application/json"):
        b = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def _ctl(self, name):
        p = os.path.join(LIVE, name)
        return open(p).read() if os.path.exists(p) else None

    def do_GET(self):
        u = urllib.parse.urlparse(self.path)
        q = urllib.parse.parse_qs(u.query)
        # LOCA-83: record every GET path. The registry scenarios assert WHICH
        # path an engine check probed — when the stub serves the answer, the
        # request log is the only observation of the probe itself.
        with open(os.path.join(LIVE, "requests.log"), "a") as f:
            f.write(u.path + "\n")
        if u.path == "/metrics":
            t = self._ctl("metrics.txt")
            if t is None:
                self._raw(500, "{}")
            else:
                self._raw(200, t, "text/plain")
            return
        if u.path == "/v1/models":
            # LOCA-74: the registry's reachability probe for the OpenAI-
            # compatible flavors. Served from a per-scenario control file;
            # ABSENT (the default for every pre-LOCA-74 scenario) → 404,
            # exactly the unknown-path answer the stub always gave.
            t = self._ctl("models.txt")
            if t is None:
                self._raw(404, "{}")
            else:
                self._raw(200, t)
            return
        # LOCA-259: the NVD REST fixture — the maintenance watcher's CVE
        # layer. Served from a per-scenario control file; a `fail-nvd`
        # control makes the read FAIL (500) so the fail-closed refresh path
        # is exercised (curl -f turns the 500 into rc≠0, exactly a real
        # API failure). The apiKey header's PRESENCE (never its value) is
        # recorded per call so scenarios can pin that the key travels with
        # the request and that a key-less machine never sends one.
        if u.path.startswith("/nvd/"):
            with open(os.path.join(LIVE, "nvd-auth.log"), "a") as f:
                f.write(("key" if self.headers.get("apiKey") else "nokey") + "\n")
            # LOCA-262: record every NVD request's lastMod window + paging.
            # The scenarios pin the chunking contract with this log: the live
            # API 2.0 answers a window over 120 days with a bare 404, so no
            # request may ever carry a wider one — and a budget-capped pass
            # must resume at the persisted page index instead of repeating a
            # completed slice. nvd-auth.log keeps its exact shape (the M34–M36
            # greps pin "key" as a whole line), hence the separate file.
            with open(os.path.join(LIVE, "nvd-requests.log"), "a") as f:
                f.write("start=%s end=%s idx=%s per=%s\n" % (
                    (q.get("lastModStartDate") or [""])[0],
                    (q.get("lastModEndDate") or [""])[0],
                    (q.get("startIndex") or [""])[0],
                    (q.get("resultsPerPage") or [""])[0]))
            if self._ctl("fail-nvd") is not None:
                self._raw(500, "{}")
                return
            t = self._ctl("nvd-cves.json")
            if t is None:
                self._raw(404, "{}")
            else:
                self._raw(200, t)
            return
        parts = [p for p in u.path.split("/") if p]
        # /api/v1/projects/<pid>/{sprints,task-statuses,task-types,tasks}
        if len(parts) >= 5 and parts[0] == "api" and parts[1] == "v1" and parts[2] == "projects":
            rest = "/".join(parts[4:])
            if rest == "tasks":
                # LOCA-141: a per-scenario control file makes the tasks read
                # FAIL (500) so the maintenance watcher's dedupe/activation
                # "unknown ≠ empty" paths can be exercised — curl -f turns the
                # 500 into a non-zero rc, exactly a real board-read failure.
                if self._ctl("fail-tasks") is not None:
                    self._raw(500, "{}")
                    return
                tasks = json.loads(self._ctl("board-tasks.json") or "[]")
                sp = (q.get("sprint_id") or [None])[0]
                st = (q.get("status_id") or [None])[0]
                out = [t for t in tasks
                       if (sp is None or t.get("sprint_id") == sp)
                       and (st is None or t.get("status_id") == st)]
                self._raw(200, json.dumps({"success": True, "data": {"items": out}}))
                return
            # LOCA-190: the digest's per-task feeds — comment activities and
            # attachment metadata. Served from per-scenario control files
            # (board-activities-<tid>.json / board-attachments-<tid>.json);
            # ABSENT → an empty envelope, exactly a task with no thread.
            if rest.startswith("tasks/") and len(rest.split("/")) == 3:
                _, tid, sub = rest.split("/")
                if sub in ("activities", "attachments"):
                    t = self._ctl("board-%s-%s.json" % (sub, tid))
                    if t is None:
                        t = json.dumps({"success": True, "data": {"items": []}})
                    self._raw(200, t)
                    return
            if rest in ("sprints", "task-statuses", "task-types"):
                t = self._ctl("board-" + rest + ".json")
                if t is None:
                    self._raw(404, "{}")
                else:
                    self._raw(200, t)
                return
        self._raw(404, "{}")

    # -- write endpoints (maintenance watcher, LOCA-4) --------------------
    def _record(self, name, obj):
        with open(os.path.join(LIVE, name), "a") as f:
            f.write(json.dumps(obj) + "\n")

    def _board_tasks(self):
        p = os.path.join(LIVE, "board-tasks.json")
        try:
            return json.loads(open(p).read())
        except Exception:
            return []

    def _save_board_tasks(self, tasks):
        with open(os.path.join(LIVE, "board-tasks.json"), "w") as f:
            f.write(json.dumps(tasks))

    def _body(self):
        n = int(self.headers.get("Content-Length") or 0)
        try:
            b = json.loads(self.rfile.read(n) or b"{}")
            return b if isinstance(b, dict) else {}
        except Exception:
            return {}

    def do_POST(self):
        body = self._body()
        parts = [p for p in urllib.parse.urlparse(self.path).path.split("/") if p]
        if len(parts) >= 5 and parts[:3] == ["api", "v1", "projects"]:
            pid, rest = parts[3], parts[4:]
            if rest == ["tasks"]:
                tasks = self._board_tasks()
                tid = "srv-t%d" % (len(tasks) + 1)
                self._record("created-tasks.jsonl",
                             dict(body, project_id=pid, id=tid))
                tasks.append({"id": tid, "name": body.get("title", ""),
                              "task_type_id": body.get("task_type_id"),
                              "sprint_id": body.get("sprint_id"),
                              "status_id": body.get("status_id"),
                              "importance": body.get("importance"),
                              "description": body.get("description"),
                              # LOCA-146: the stack choreography files linked
                              # dependents with parent_task_id — the fixture
                              # carries it like the real API does, so a re-scan
                              # scenario reads the same shape production does.
                              "parent_task_id": body.get("parent_task_id")})
                self._save_board_tasks(tasks)
                self._raw(200, json.dumps({"success": True, "data": {"id": tid}}))
                return
            if rest == ["sprints"]:
                p = os.path.join(LIVE, "board-sprints.json")
                try:
                    sp = json.loads(open(p).read())
                except Exception:
                    sp = {"success": True, "data": {"items": []}}
                items = sp.setdefault("data", {}).setdefault("items", [])
                name = body.get("name", "Maintenance")
                if not any(s.get("name") == name for s in items):
                    items.append({"id": "sp-maint", "name": name,
                                  "status": "planned",
                                  "created_at": "2026-12-07T00:00:00Z"})
                with open(p, "w") as f:
                    f.write(json.dumps(sp))
                self._record("created-sprints.jsonl", dict(body, project_id=pid))
                self._raw(200, json.dumps({"success": True, "data": {
                    "id": "sp-maint", "name": name, "status": "planned"}}))
                return
            if (len(rest) == 4 and rest[0] == "tasks" and rest[2:] == ["activities", "comments"]):
                self._record("created-comments.jsonl", {"task_id": rest[1], "body": body})
                self._raw(200, json.dumps({"success": True, "data": {"id": "srv-c1"}}))
                return
        self._raw(404, "{}")

    def do_PATCH(self):
        body = self._body()
        parts = [p for p in urllib.parse.urlparse(self.path).path.split("/") if p]
        if len(parts) == 6 and parts[:3] == ["api", "v1", "projects"] and parts[4] == "tasks":
            tid = parts[5]
            self._record("patched.jsonl", {"task_id": tid, "body": body})
            tasks = self._board_tasks()
            for t in tasks:
                if t.get("id") == tid:
                    t.update(body)
            self._save_board_tasks(tasks)
            self._raw(200, json.dumps({"success": True, "data": {"id": tid}}))
            return
        self._raw(404, "{}")

srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(PORTFILE, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$SUITE/stub_server.py" "$SUITE/live" "$SUITE/port" </dev/null >/dev/null 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do [[ -s "$SUITE/port" ]] && break; sleep 0.1; done
if [[ ! -s "$SUITE/port" ]]; then
  bad "stub HTTP server did not start"
  printf 'RESULT: 0 passed, %d failed\n' "$FAIL"
  exit 1
fi
PORT="$(cat "$SUITE/port")"
BASE_URL="http://127.0.0.1:$PORT"

# --------------------------------------------------------- fake `claude`
# session_state detects RUNNING via `pstree -p <pane_pid>` matching a process
# named exactly `claude` (DESIGN.md: the real claude is a native binary whose
# comm is `claude`). The fixture must be a REAL binary whose comm ends in
# `claude`, must ignore SIGINT (the gentle-stop stage) and must live for the
# scenario.
#
# It used to be a copy of /bin/sleep renamed `bin-claude` — fine wherever
# sleep is the real single-purpose coreutils binary. GitHub's ubuntu-latest
# image ships /bin/sleep as an ~11.8 MB MULTI-CALL coreutils binary that
# dispatches on the invoked program name: the renamed copy exited at once
# with "coreutils: unknown program 'bin-claude'", killing every fixture pane
# within ~0.5s — the watcher saw STATE=NONE and all session scenarios failed
# on the runner host while the same suite stayed green in containers where
# /bin/sleep is the real binary (LOCA-205, 2026-12-22, CI runs
# 50919203885..51018796119; fix form verified on the runner via diagnostic
# run 51047595232, on a throwaway branch deleted after the fix landed).
# python3 is single-purpose (rename-safe on every host), already a hard suite
# dependency (preflight), and the copy keeps comm `bin-claude` for the pstree
# detection. fake-sleep.py ignores SIGINT itself (the pane's `trap '' INT`
# covers the interpreter startup window; an ignored disposition survives
# exec(2)) and sleeps the scenario lifetime, replacing `sleep 600`.
cp "$(command -v python3)" "$SUITE/bin-claude"
FAKE_CLAUDE="$SUITE/bin-claude"
cat > "$SUITE/fake-sleep.py" <<'EOF'
import signal, time
signal.signal(signal.SIGINT, signal.SIG_IGN)
time.sleep(600)
EOF

# Stub wrapper: records every invocation (cwd + args) instead of starting a
# session. The watcher calls it as:  agenty-stub [-p <prompt>]
cat > "$SUITE/bin-agenty-stub" <<EOF
#!/usr/bin/env bash
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
exit 0
EOF
chmod +x "$SUITE/bin-agenty-stub"

# Stub `npm` (LOCA-4): serves the maintenance watcher's two npm reads from
# per-scenario fixtures under $SUITE/live and records every call. The real
# npm is shadowed by putting $SUITE/stubbin FIRST on the runner's PATH.
mkdir -p "$SUITE/stubbin"
cat > "$SUITE/stubbin/npm" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  outdated)
    printf 'outdated\n' >> "$SUITE/live/npm-calls.log"
    [[ -f "$SUITE/live/npm-outdated.json" ]] && cat "$SUITE/live/npm-outdated.json"
    exit 0 ;;
  audit)
    printf 'audit\n' >> "$SUITE/live/npm-calls.log"
    [[ -f "$SUITE/live/npm-audit.json" ]] && cat "$SUITE/live/npm-audit.json"
    exit 0 ;;
  view)
    # LOCA-145: \`npm view <pkg> versions --json\` — the full published version
    # list, served from the per-scenario fixture (an object: pkg → array).
    # No fixture or no entry for the package → EMPTY output, exactly the
    # fetch failure the watcher's conservative fallback handles.
    printf 'view %s\n' "\$*" >> "$SUITE/live/npm-calls.log"
    if [[ -f "$SUITE/live/npm-versions.json" ]]; then
      # The real npm answers a compact JSON ARRAY (the watcher parses it as
      # JSON); a package missing from the fixture answers NOTHING — the
      # fetch-failure shape the conservative fallback handles.
      jq -c --arg p "\${2:-}" '.[\$p] // empty' "$SUITE/live/npm-versions.json" 2>/dev/null || true
    fi
    exit 0 ;;
esac
exit 0
EOF
chmod +x "$SUITE/stubbin/npm"

# Stub spark-mail notifier: records subject/body instead of sending mail.
cat > "$SUITE/bin-notify-stub" <<EOF
#!/usr/bin/env bash
printf 'notify\t%s\t%s\n' "\$1" "\$2" >> "$SUITE/live/notify.log"
exit 0
EOF
chmod +x "$SUITE/bin-notify-stub"

# ------------------------------------------------------------ fixtures
tmux_iso() { TMUX_TMPDIR="$SUITE/tmux" tmux "$@"; }

write_metrics() { # $1=running $2=waiting
  cat > "$SUITE/live/metrics.txt" <<EOF
# HELP stub metrics for the watcher behavior suite
vllm:num_requests_running{model_name="stub"} $1
vllm:num_requests_waiting{model_name="stub"} $2
vllm:cache_config_info{kv_cache_max_concurrency="4.0",model_name="stub"} 1
EOF
}

# The /v1/models answer for the registry's reachability probe (LOCA-74).
# A valid served-model envelope; the probe itself only needs a 2xx, but the
# panel's model lookup parses the body, so keep it honest.
write_models() { # $1=model id (default stub-model)
  cat > "$SUITE/live/models.txt" <<EOF
{"object":"list","data":[{"id":"${1:-stub-model}","object":"model"}]}
EOF
}

# Board fixtures. Lanes: Todo (category todo), In Progress (inprogress),
# Blocked (inprogress, name contains "blocked" → NOT workable), Done,
# Backlog (category backlog → never pulled). Epics are task-type filtered.
board_fixtures() { # $1=mode: work|empty|blocked|epic|nosprint
  cat > "$SUITE/live/board-task-statuses.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"st-todo","name":"Todo","category":"todo"},
 {"id":"st-ip","name":"In Progress","category":"inprogress"},
 {"id":"st-blocked","name":"Blocked","category":"inprogress"},
 {"id":"st-done","name":"Done","category":"done"},
 {"id":"st-backlog","name":"Backlog","category":"backlog"}]}}
EOF
  cat > "$SUITE/live/board-task-types.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"ty-epic","name":"Epic","color":"#000"},
 {"id":"ty-task","name":"Task","color":"#111"},
 {"id":"ty-story","name":"Story","color":"#222"}]}}
EOF
  case "$1" in
    nosprint)
      cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-done","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
      ;;
    *)
      cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"},
 {"id":"sp-new","status":"active","created_at":"2026-12-05T00:00:00Z"},
 {"id":"sp-done","status":"completed","created_at":"2026-12-06T00:00:00Z"}]}}
EOF
      ;;
  esac
  case "$1" in
    work)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t1","name":"Real work item","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo","description":"neutral description"},
 {"id":"t2","name":"In flight item","task_type_id":"ty-story","sprint_id":"sp-new","status_id":"st-ip","description":"neutral"}]
EOF
      ;;
    blocked)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t3","name":"Parked question","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-blocked","description":"waiting on operator"}]
EOF
      ;;
    epic)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t4","name":"Container item","task_type_id":"ty-epic","sprint_id":"sp-old","status_id":"st-todo","description":"an epic never renders as work"}]
EOF
      ;;
    nosprint)
      cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t5","name":"Old sprint item","task_type_id":"ty-task","sprint_id":"sp-old","status_id":"st-todo","description":"sprint completed away"}]
EOF
      ;;
    empty)
      printf '[]\n' > "$SUITE/live/board-tasks.json"
      ;;
  esac
}

write_boardmap() { # proj... → boardmap.json mapping each to a test project id
  local q='{}' p
  for p in "$@"; do q=$(jq -c --arg p "$p" '.[$p]="pid-test"' <<<"$q"); done
  printf '%s\n' "$q" > "$SB/boardmap.json"
}

# --------------------------------------------- maintenance fixtures (LOCA-4)
# The maintenance watcher's config: targets + zeroed tunables so a pass never
# sleeps (retry window 0 = skip immediately when the idle gate is closed).
write_maint_conf() { # $@ = target specs "dir|ecosystem|subdir"
  local conf="$SB/home/.config/agenty/maintenance.conf" t
  mkdir -p "$(dirname "$conf")"
  {
    echo 'MAINT_TARGETS=('
    for t in "$@"; do printf '  "%s"\n' "$t"; done
    echo ')'
    echo 'MAINT_IDLE_SAMPLES=2'
    echo 'MAINT_RETRY_MIN=1'
    echo 'MAINT_RETRY_WINDOW_MIN=0'
    echo 'MAINT_SCAN_BUDGET_MIN=1'
    echo 'MAINT_IMPORTANCE=40'
    echo 'MAINT_BREAKING_IMPORTANCE=70'
    # LOCA-145 hermeticity: EVERY sandboxed pass reads the version-list bases
    # from fixture trees under $SUITE/live — absent unless the scenario wrote
    # one, so curl answers rc≠0 and the watcher's conservative fallback keeps
    # the registry target as reported (the pre-LOCA-145 shape). The shipped
    # defaults (live registries) must NEVER be what a sandbox reads: leaking
    # M19's jackson-annotations fixture to real Maven Central refined the rc
    # target against live data and broke the stable-only check (2026-12-18
    # gate failure). Scenarios needing real lists write fixtures into these
    # same trees (write_maven_meta / write_pypi_releases).
    echo "MAINT_MAVEN_BASE=\"file://$SUITE/live/maven\""
    echo "MAINT_PYPI_BASE=\"file://$SUITE/live/pypi\""
    # LOCA-259 hermeticity: EVERY sandboxed pass points the NVD layer at the
    # stub server's fixture endpoint (control files nvd-cves.json / fail-nvd
    # under $SUITE/live — absent unless the scenario wrote one) with the state
    # and key file inside the sandbox HOME. Pacing and retry waits go to zero:
    # a hermetic pass must never sleep on rate-limit etiquette.
    echo "MAINT_NVD_BASE=\"$BASE_URL/nvd/cves\""
    echo "MAINT_NVD_STATE=\"$SB/home/.local/state/agenty/nvd\""
    echo "MAINT_NVD_KEY_FILE=\"$SB/home/.config/agenty/nvd.env\""
    echo "MAINT_NVD_PACE_MS=0"
    echo "MAINT_NVD_RETRY_WAIT_S=0"
    # LOCA-262: a generous page budget by default — the M35 seed (≈100 chunks
    # of one page each against the fixture) must complete in ONE pass no matter
    # what the library default is. The chunking scenarios (M44–M46) sed this
    # line down to a small budget to force the capped/resume path.
    echo "MAINT_NVD_MAX_PAGES=1000"
    # LOCA-260 hermeticity: EVERY sandboxed pass points the Go module proxy at
    # a fixture tree under $SUITE/live (absent unless the scenario wrote one —
    # write_goproxy_list), so a fetch fails rc≠0 and the Go currency scan
    # conservatively skips the module. Same pattern as the maven/pypi bases.
    echo "MAINT_GO_PROXY_BASE=\"file://$SUITE/live/goproxy\""
  } > "$conf"
}

# LOCA-260: a Go module-proxy @v/list fixture — the version list the currency
# scan reads for one module (github.com/example/dep → goproxy/github.com/
# example/dep/@v/list). One version per line, exactly the proxy wire format.
write_goproxy_list() { # $1=module $2..=versions
  local mod="$1"; shift
  mkdir -p "$SUITE/live/goproxy/$mod/@v"
  printf '%s\n' "$@" > "$SUITE/live/goproxy/$mod/@v/list"
}

# LOCA-259: the machine-level NVD key — the operator's credential file, the
# exact shape install/README document (mode 600, NVD_API_KEY=<key>). A stub
# value, never a real credential.
write_nvd_key() {
  mkdir -p "$SB/home/.config/agenty"
  printf 'NVD_API_KEY=stub-nvd-key\n' > "$SB/home/.config/agenty/nvd.env"
  chmod 600 "$SB/home/.config/agenty/nvd.env"
}

# LOCA-259: the NVD 2.0 response fixture the stub serves — two CVEs: a
# version-RANGE one (log4j 2.0–2.14.1, CVSS 3.1 CRITICAL) and an exact-
# version one (dblp 1.0, CVSS v2 HIGH — the v2 metric shape the trim must
# read too).
write_nvd_cves() {
  printf '%s\n' '{"resultsPerPage":2000,"startIndex":0,"totalResults":2,"vulnerabilities":[
    {"cve":{"id":"CVE-2021-44228","published":"2021-12-10T10:15:00.000","lastModified":"2023-11-09T03:15:00.000","sourceIdentifier":"security@apache.org",
      "metrics":{"cvssMetricV31":[{"cvssData":{"version":"3.1","baseScore":10.0,"baseSeverity":"CRITICAL"},"source":"nvd@nist.gov","type":"Primary"}]},
      "descriptions":[{"lang":"en","value":"The Apache Log4j2 JNDI features do not properly control configuration and usage, leading to remote code execution when attacker-controlled data is logged."}],
      "configurations":[{"nodes":[{"operator":"OR","cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:a:apache:log4j:*:*:*:*:*:*:*:*:*","versionStartIncluding":"2.0","versionEndIncluding":"2.14.1"}]}]}]}},
    {"cve":{"id":"CVE-2022-23305","published":"2022-01-01T00:00:00.000","lastModified":"2022-01-05T00:00:00.000","sourceIdentifier":"security@apache.org",
      "metrics":{"cvssMetricV2":[{"cvssData":{"version":"2.0","baseScore":9.8},"baseSeverity":"HIGH","source":"nvd@nist.gov","type":"Primary"}]},
      "descriptions":[{"lang":"en","value":"JDBCLoader in SQL JDBC DBLP allows SQL Injection."}],
      "configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:a:apache:dblp:1.0:*:*:*:*:*:*:*:*"}]}]}]}}]}' \
    > "$SUITE/live/nvd-cves.json"
}

# LOCA-262: the multi-page NVD fixture — the SAME two records but
# totalResults=2500. A chunk then spans two pages under the page-index
# completion rule (idx 1 → 2000 < 2500 → a second page → idx 2 → 4000 ≥ 2500
# → complete), which is what lets M45/M46 park a chunk mid-window at the page
# budget and pin the resume. (The stub serves the fixture for any startIndex,
# so the second page repeats the records — the corpus dedupe absorbs that,
# exactly like a re-published CVE refreshes in place.)
write_nvd_cves_multi() {
  write_nvd_cves
  sed -i 's/"totalResults":2,/"totalResults":2500,/' "$SUITE/live/nvd-cves.json"
}

# The rotation watcher's box-wide idle signal (~/.local/state/agenty/watch/
# global.json): idle_run = consecutive zero-load engine samples. The gate
# reads this plus a live /metrics probe and per-project backoff state.
write_global_idle() { # $1=idle_run count
  mkdir -p "$SB/home/.local/state/agenty/watch"
  jq -n --argjson v "$1" '{idle_run: $v}' \
    > "$SB/home/.local/state/agenty/watch/global.json"
}

# A per-project rotation-watcher state file (LOCA-116): the shape the
# maintenance gate's condition 2 reads. $3 empty = an untagged (legacy-shape)
# backoff — no backoff_kind field at all, exactly what the watcher wrote
# before LOCA-116 tagged every backoff flavor.
write_project_backoff() { # $1=filename $2=until-epoch $3=backoff-kind ("" = untagged)
  mkdir -p "$SB/home/.local/state/agenty/watch"
  local f="$SB/home/.local/state/agenty/watch/$1" kind="${3:-}"
  if [[ -n "$kind" ]]; then
    jq -n --argjson t "$2" --arg k "$kind" \
      '{backoff_until: $t, backoff_kind: $k, noop_streak: 0}' > "$f"
  else
    jq -n --argjson t "$2" '{backoff_until: $t, noop_streak: 0}' > "$f"
  fi
}

# npm read fixtures for the stub npm (empty string = no fixture → stub prints
# nothing; the watcher must treat that as "no findings", not as a crash).
write_maint_npm() { # $1=outdated-json $2=audit-json
  [[ -n "$1" ]] && printf '%s\n' "$1" > "$SUITE/live/npm-outdated.json"
  [[ -n "$2" ]] && printf '%s\n' "$2" > "$SUITE/live/npm-audit.json"
  return 0
}

# Gradle fixture: a stub gradlew in the project dir (records the call) plus
# the versions-plugin report the real run would have produced, at the exact
# path the watcher reads (verified shape, LOCA-4 spike against Gradle 9.1).
# The optional $3 is the LOCA-143 resolved-version dump the init script's
# doLast writes next to the build dir (build/maint-resolved.json); omitted =
# the pre-LOCA-143 shape (no dump → the cross-check has nothing to say).
write_maint_gradle() { # $1=proj-dir $2=report-json [$3=resolved-json]
  mkdir -p "$1/build/dependencyUpdates"
  printf '%s\n' "$2" > "$1/build/dependencyUpdates/maint-updates.json"
  if [[ -n "${3:-}" ]]; then
    mkdir -p "$1/build"
    printf '%s\n' "$3" > "$1/build/maint-resolved.json"
  fi
  cat > "$1/gradlew" <<EOF
#!/usr/bin/env bash
printf 'gradlew cwd=%s args=%s\n' "\$PWD" "\$*" >> "$SUITE/live/gradle-calls.log"
exit 0
EOF
  chmod +x "$1/gradlew"
}

# LOCA-145 fixtures: full version lists for compatible-line target resolution.
# The registry bases (MAINT_MAVEN_BASE / MAINT_PYPI_BASE) are seeded hermetically
# by write_maint_conf for EVERY scenario — file:// URLs under $SUITE/live that
# curl answers rc≠0 for (rc 37) unless the scenario wrote a fixture into them,
# which is exactly a fetch failure. A scenario that writes no fixture = every
# fetch fails = the watcher's conservative fallback files the registry target as
# reported (the pre-LOCA-145 shape) — so the fixture helpers can never surprise
# an older scenario.

write_maint_npm_versions() { # $1=json object {pkg: [versions]} ("" = no fixture)
  [[ -n "${1:-}" ]] && printf '%s\n' "$1" > "$SUITE/live/npm-versions.json"
  return 0
}

write_maven_meta() { # $1=group:name $2..=versions → maven-metadata.xml fixture
  local coord="$1" gp an
  shift
  gp="${coord%%:*}"; an="${coord#*:}"
  mkdir -p "$SUITE/live/maven/${gp//./\/}/$an"
  {
    echo '<?xml version="1.0" encoding="UTF-8"?>'
    echo '<metadata>'
    echo "  <groupId>$gp</groupId>"
    echo "  <artifactId>$an</artifactId>"
    echo '  <versioning>'
    local v
    for v in "$@"; do echo "    <version>$v</version>"; done
    echo '  </versioning>'
    echo '</metadata>'
  } > "$SUITE/live/maven/${gp//./\/}/$an/maven-metadata.xml"
}

write_pypi_releases() { # $1=pkg $2..=versions → PyPI JSON API fixture
  local pkg="$1" keys
  shift
  mkdir -p "$SUITE/live/pypi/$pkg"
  keys=$(printf '%s\n' "$@" | jq -R . | jq -s 'reduce .[] as $v ({}; .[$v] = [])')
  jq -n --argjson r "$keys" '{releases: $r}' > "$SUITE/live/pypi/$pkg/json"
}

# ------------------------------------------------------------- sandbox
SB=""
new_sandbox() { # $1=scenario name
  tmux_iso kill-server 2>/dev/null || true
  SB="$SUITE/scen-$1"
  rm -rf "$SB"
  mkdir -p "$SB/home/.config/agenty" "$SB/projects"
  # rm -rf, not -f: the LOCA-145 fixture trees (live/maven, live/pypi) are
  # directories, and -f silently leaves them behind — a previous scenario's
  # metadata would then answer a later scenario's fetch, breaking the premise
  # M26 relies on ("fixture dirs absent → every fetch fails").
  rm -rf "$SUITE"/live/* 2>/dev/null || true
  : > "$KEEP_LOG"
  # Fake MCP config: paca_api needs an API key to even try; this one is a
  # fixture value, never a real credential.
  printf '{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"stub-key-for-tests"}}}}\n' \
    > "$SB/home/.config/agenty/mcp-keep.json"
  printf '{}\n' > "$SB/boardmap.json"
}

new_project() { # $1=name → echoes the project dir
  local d="$SB/projects/$1"
  mkdir -p "$d"
  printf '%s' "$d"
}

# A project dir that IS a git repo with one seed commit — the autopark churn
# guard's progress signal (git HEAD + working-tree fingerprint) needs a HEAD.
new_git_project() { # $1=name → echoes the project dir
  local d; d=$(new_project "$1")
  git_fx -C "$d" init -q 2>/dev/null || git_fx -C "$d" init 2>/dev/null
  printf 'seed\n' > "$d/README.md"
  git_fx -C "$d" add README.md 2>/dev/null
  git_fx -C "$d" -c user.email=stub@test -c user.name=stub commit -qm seed >/dev/null 2>&1
  printf '%s' "$d"
}

# Marker file (.agenty-session) — discovery + session identity.
# started= is the session start epoch as "YYYY-MM-DD HH:MM:SS" (the format
# marker_started_epoch parses back with date -d).
write_marker() { # $1=proj $2=started_epoch → echoes the session name
  local proj="$1" started="$2" base h sess
  base=$(basename "$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base=root
  h=$(printf '%s' "$proj" | md5sum | cut -c1-8)
  sess="ag-${base}-${h}"   # LOCA-25: post-rename derivation (transitional lc- recognition: S23)
  {
    printf 'session=%s\n' "$sess"
    printf 'project=%s\n' "$proj"
    printf 'started=%s\n' "$(date -d "@$started" '+%F %T')"
  } > "$proj/.agenty-session"
  printf '%s' "$sess"
}

# A RUNNING session: tmux session with the derived framework name whose pane
# runs the fake `claude` (python3 copy). Waits for the pane pid to exist.
# The pane shell traps and IGNORES SIGINT before exec'ing the fake claude:
# the real claude survives the watcher's gentle-stop C-c (it interrupts the
# turn, the process lives on), and the C-c → grace → kill rotation machine
# only advances while the session is still RUNNING — a pane process that dies
# on C-c makes the tmux session vanish a pass early, so the handoff/done
# scenarios never reach their kill stage (S10/S11/S12 failures, 2026-12-07).
# An ignored disposition survives exec(2), so the pane process stays named
# `claude` for session_state's pstree detection.
make_running_session() { # $1=proj $2=started_epoch → echoes session name
  local proj="$1" started="$2" sess i
  sess=$(write_marker "$proj" "$started")
  tmux_iso new-session -d -s "$sess" -c "$proj" "trap '' INT; exec $FAKE_CLAUDE $SUITE/fake-sleep.py"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# A ZOMBIE (EXITED) session: right name, but no process named `claude` in the
# pane tree (plain sleep) — session_state reports EXITED.
make_zombie_session() { # $1=proj $2=started_epoch → echoes session name
  local proj="$1" started="$2" sess i
  sess=$(write_marker "$proj" "$started")
  tmux_iso new-session -d -s "$sess" -c "$proj" /bin/sleep 600
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# A RUNNING session whose pane runs PLAIN python3 (fake-sleep.py) — the
# process a stub adapter's proc-pattern matches. The marker is the bare
# three-field form: these are the LEGACY sessions the agent-pin fallback
# (LOCA-222) judges under the global selection.
make_python_session() { # $1=proj $2=started_epoch → echoes the session name
  local proj="$1" started="$2" sess i
  sess=$(write_marker "$proj" "$started")
  tmux_iso new-session -d -s "$sess" -c "$proj" "trap '' INT; exec python3 $SUITE/fake-sleep.py"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# Conversation dir with one .jsonl (claude logs live under $HOME/.claude/
# projects/<proj-with-slashes-as-dashes>/). Echoes the fingerprint the watcher
# computes (conv_dir_fingerprint: "<size> <name>" lines, sorted).
make_conv_dir() { # $1=proj → echoes fingerprint
  local proj="$1" esc d
  esc="${proj//\//-}"
  d="$SB/home/.claude/projects/$esc"
  mkdir -p "$d"
  printf '{"type":"user","message":{"content":"seed entry"}}\n' > "$d/sess1.jsonl"
  find "$d" -maxdepth 1 -name '*.jsonl' -printf '%s %f\n' | sort
}

# Interactive-spawn fixtures (LOCA-11): a wrapper stub that really creates a
# session — fresh marker + tmux pane running a FAKE REPL — so do_spawn's
# typed-prompt verify path (repl_ready gate, chunked send, Enter, the
# session-scoped conv_prompt_fresh check and its retry loop) runs end to end,
# hermetically. The fake REPL shows the idle footer repl_ready() greps for,
# reads the typed line from the pane, then plays a busy turn — optionally
# recording the prompt as a conversation entry wrapped in <pasted_content>
# tags exactly like claude 2.1.337 records pasted input (the LOCA-11
# regression shape). mode=wrap records the wrapped entry; mode=silent keeps
# the conversation quiet (the verify can then never succeed — that is the
# busy-REPL no-retype guard's input). Every received line is appended to
# $3, so a scenario can count how many times the watcher typed.
make_repl_stub() { # $1=mode(wrap|silent|midturn) $2=busy-seconds $3=record-file
  local mode="$1" busy="$2" rec="$3"
  cat > "$SUITE/fake-repl.py" <<'PYEOF'
#!/usr/bin/env python3
# Fake claude REPL for tests/watcher.sh S18/S19 (LOCA-11). Phases:
#
#   idle — clears the screen, prints the footer repl_ready() greps for, then
#          blocks on input(): the watcher's tmux send-keys text + Enter
#          arrive as one line through the pane pty (echo is off, set by the
#          wrapper, so the footer stays on screen while text accumulates).
#   turn — appends the received line to the record file, optionally writes
#          the conversation entry WRAPPED in <pasted_content> tags (claude
#          2.1.337 shape), shows a busy line with NO footer and sleeps.
#          mode=midturn adds the LOCA-135 shape: the busy screen ALSO carries
#          the always-on ready footer — the real claude pane shows its
#          footer at ALL times, mid-turn included, so replReady() cannot
#          see mid-turn; this mode is the honest fixture for that blind spot.
#
# Loops until the suite's tmux kill-server ends it.
import datetime, json, os, sys, time

mode = sys.argv[1]          # wrap = record a wrapped conversation entry;
                            # midturn = like silent, but the busy screen ALSO
                            # carries the always-on ready footer (the real
                            # claude mid-turn shape — LOCA-135's fixture)
busy = float(sys.argv[2])  # seconds the fake turn stays busy
rec = sys.argv[3]          # every received line is appended here

proj = os.getcwd()          # the pane runs in the project dir, like claude
convdir = os.path.expanduser("~/.claude/projects/" + proj.replace("/", "-"))
os.makedirs(convdir, exist_ok=True)
conv = os.path.join(convdir, "fakesess.jsonl")

def show(text):
    sys.stdout.write("\033[2J\033[H" + text)
    sys.stdout.flush()

while True:
    show("fake claude (test REPL)\n\n❯ \n⏵⏵ bypass permissions on · shift+tab to cycle\n")
    try:
        line = input()
    except EOFError:
        break
    with open(rec, "a") as f:
        f.write(line + "\n")
    if mode == "wrap" and line.strip():
        ts = datetime.datetime.now(datetime.timezone.utc).isoformat()
        content = '\n\n<pasted_content id="f001">\n' + line + '\n</pasted_content id="f001">\n'
        with open(conv, "a") as f:
            f.write(json.dumps({"type": "user",
                                "message": {"content": content},
                                "timestamp": ts}) + "\n")
    if mode == "midturn":
        # LOCA-135: busy content NEXT TO the always-on footer — the live
        # mid-turn shape (the footer is persistent chrome, not an idle gate).
        show("✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n⏵⏵ bypass permissions on · shift+tab to cycle\n")
    else:
        show("✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n")
    time.sleep(busy)
PYEOF
  cat > "$SUITE/bin-claude-repl" <<EOF
#!/usr/bin/env bash
# Test wrapper for the INTERACTIVE spawn path (tests/watcher.sh S18/S19,
# LOCA-11): records the invocation like the headless stub, then does what
# the real wrapper does — writes a fresh session marker and creates the
# tmux session — but the pane runs the fake REPL instead of claude.
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
proj="\$PWD"
base=\$(basename "\$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "\$base" ]] || base=root
h=\$(printf '%s' "\$proj" | md5sum | cut -c1-8)
sess="ag-\${base}-\${h}"
{
  printf 'session=%s\n' "\$sess"
  printf 'project=%s\n' "\$proj"
  printf 'started=%s\n' "\$(date '+%F %T')"
} > "\$proj/.agenty-session"
tmux new-session -d -s "\$sess" -c "\$proj" "trap '' INT; stty -echo 2>/dev/null; exec python3 $SUITE/fake-repl.py $mode $busy $rec"
exit 0
EOF
  chmod +x "$SUITE/bin-claude-repl"
}

# Trust-menu + agent-gone fixtures (LOCA-174): like make_repl_stub's wrapper,
# but the pane runs fake-trust.py instead of the plain fake REPL, so a
# scenario can drive the two startup shapes the pmaports no-op storm exposed
# (2026-12-19..20, live watch.log): claude 2.1.337 opens an UNTRUSTED folder
# with its trust menu highlighting "No, exit" (a bare Enter selects it and
# the agent dies before the REPL exists), and — when the agent is already
# gone — the wrapper parks the pane at "[agenty] … exited with code N" + a
# close-read prompt instead of the session vanishing. Like make_repl_stub,
# this relies on the caller's $proj being set (the stub bakes it into the
# session-name derivation) and is created inside the scenario, one project
# per sandbox.
make_trust_stub() { # $1=mode(wrap|dead) $2=record-file  (uses caller's $proj)
  local mode="$1" rec="$2"
  cat > "$SUITE/fake-trust.py" <<'PYEOF'
#!/usr/bin/env python3
# Fake claude with a folder-trust menu, for tests/watcher.sh S51/S52
# (LOCA-174). Two modes:
#
#   wrap — opens on claude 2.1.337's folder-trust menu. Its default
#          highlight is "No, exit" (the first option), so a bare Enter
#          selects it and the agent dies before the REPL, MCP, or
#          conversation log exist — the pmaports no-op storm's root cause.
#          The fake mirrors that shape: an empty first line (bare Enter)
#          runs the exit simulation below; a NON-empty first line (the
#          Down arrow's escape bytes moved the selection to "Yes, I trust
#          this folder") records the decision bytes and confirms trust,
#          then behaves as fake-repl.py's wrap mode — footer, record,
#          wrapped conversation entry, short busy turn.
#   dead — no menu: the agent is already gone when the spawn starts. The
#          pane shows the wrapper's exit marker + close-read prompt and
#          blocks (the real dead pane's shape: the wrapper parks it at a
#          read prompt; the session does not vanish on its own).
#
# The exit simulation is the real wrapper's shape (wrapper.go's inner
# command): "[agenty] claude exited with code 1" + "[agenty] press Enter
# to close the pane..." then a blocking read. A non-empty line satisfies
# the read and the pane closes (session ends); nothing else exits — the
# watcher's own exit detection must kill the pane.
import datetime, json, os, sys, time

mode = sys.argv[1]          # wrap = trust menu first; dead = already gone
rec = sys.argv[2]          # every received line is appended here

proj = os.getcwd()          # the pane runs in the project dir, like claude
convdir = os.path.expanduser("~/.claude/projects/" + proj.replace("/", "-"))
os.makedirs(convdir, exist_ok=True)
conv = os.path.join(convdir, "fakesess.jsonl")

def show(text):
    sys.stdout.write("\033[2J\033[H" + text)
    sys.stdout.flush()

def exit_sim():
    # The wrapper's exit marker + close-read prompt, then block: the pane
    # stays ALIVE exactly like the real one until something closes it.
    show("[agenty] claude exited with code 1\n\n[agenty] press Enter to close the pane...")
    try:
        line = input()
    except EOFError:
        while True:
            time.sleep(60)
    if line.strip():
        sys.exit(0)   # the read prompt was satisfied — pane closes
    while True:
        time.sleep(60)

if mode == "dead":
    exit_sim()
    sys.exit(0)

show(" Do you trust the files in this folder?\n"
     " Take a moment to review what's in this folder first.\n"
     " Claude Code'll be able to read, edit, and execute files here.\n"
     "\n"
     " ❯ No, exit\n"
     "   Yes, I trust this folder\n"
     "\n"
     " Enter to confirm · Esc to cancel\n")
try:
    line = input()
except EOFError:
    exit_sim()
    sys.exit(0)
if not line.strip():
    # Bare Enter on the default highlight: "No, exit" — LOCA-174's failure
    # shape (the pre-fix watcher's move).
    exit_sim()
    sys.exit(0)
# Non-empty line: the Down arrow's escape bytes moved the selection; the
# Enter that followed confirmed "Yes, I trust this folder". Record the
# decision bytes (so the scenario can prove navigation happened) and fall
# through to the normal wrap-mode REPL.
with open(rec, "a") as f:
    f.write("trust:" + repr(line) + "\n")

while True:
    show("fake claude (test REPL)\n\n❯ \n⏵⏵ bypass permissions on · shift+tab to cycle\n")
    try:
        line = input()
    except EOFError:
        break
    with open(rec, "a") as f:
        f.write(line + "\n")
    if line.strip():
        ts = datetime.datetime.now(datetime.timezone.utc).isoformat()
        content = '\n\n<pasted_content id="f001">\n' + line + '\n</pasted_content id="f001">\n'
        with open(conv, "a") as f:
            f.write(json.dumps({"type": "user",
                                "message": {"content": content},
                                "timestamp": ts}) + "\n")
    show("✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n")
    time.sleep(3)
PYEOF
  cat > "$SUITE/bin-claude-trust" <<EOF
#!/usr/bin/env bash
# Test wrapper for the TRUST-MENU spawn path (tests/watcher.sh S51/S52,
# LOCA-174): like bin-claude-repl, but the pane runs fake-trust.py (the
# folder-trust menu / agent-gone shapes) instead of the plain fake REPL.
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
proj="\$PWD"
base=\$(basename "\$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "\$base" ]] || base=root
h=\$(printf '%s' "$proj" | md5sum | cut -c1-8)
sess="ag-\${base}-\${h}"
{
  printf 'session=%s\n' "\$sess"
  printf 'project=%s\n' "\$proj"
  printf 'started=%s\n' "\$(date '+%F %T')"
} > "\$proj/.agenty-session"
tmux new-session -d -s "\$sess" -c "\$proj" "trap '' INT; stty -echo 2>/dev/null; exec python3 $SUITE/fake-trust.py $mode $rec"
exit 0
EOF
  chmod +x "$SUITE/bin-claude-trust"
}

# ------------------------------------------------ drain fixtures (LOCA-133)
# A RUNNING session that also sits at the REPL's idle footer — the shape the
# operator-message drain needs, which neither existing fixture gives alone:
# make_running_session's pane (a sleep named claude) has no footer for
# repl_ready() to grep, and make_repl_stub's wrapper creates its own session
# through the spawn path. Here the pane keeps a `claude`-named process in its
# tree (session_state's pstree detection → RUNNING) while fake-repl.py runs
# in the pane itself: the idle footer is on screen, injected text is
# recorded, and (mode=wrap) the conversation entry the verify checks for
# appears. make_repl_stub writes fake-repl.py (and a wrapper this fixture
# never uses — no spawn happens here).
make_drain_session() { # $1=proj $2=started_epoch $3=mode(wrap|silent|midturn) $4=busy $5=rec → echoes session name
  local proj="$1" started="$2" mode="$3" busy="$4" rec="$5" sess i
  make_repl_stub "$mode" "$busy" "$rec"
  : > "$rec"   # the fake appends; the file exists even when nothing is injected
  sess=$(write_marker "$proj" "$started")
  # The pane gets the SANDBOX HOME explicitly: this fixture runs in the test
  # script's environment, so the tmux server it starts would otherwise carry
  # the real HOME into the pane — and fake-repl.py's conv entries (the
  # verify's evidence) would land under the REAL ~/.claude/projects instead
  # of the sandbox's (the hermeticity leak this line prevents; found the
  # hard way, 2026-12-18). S18/S19 never hit it: their session is created
  # by the wrapper INSIDE the env -i watcher.
  tmux_iso new-session -d -s "$sess" -c "$proj" \
    "trap '' INT; stty -echo 2>/dev/null; $FAKE_CLAUDE $SUITE/fake-sleep.py & exec env HOME=\"$SB/home\" python3 $SUITE/fake-repl.py $mode $busy $rec"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sess" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  # Wait for the idle footer: the drain gates on repl_ready, so a scenario
  # that races the pane's first paint would test the gate's absence.
  for i in $(seq 1 30); do
    tmux_iso capture-pane -p -t "$sess" 2>/dev/null | grep -q "bypass permissions on" && break
    sleep 0.2
  done
  printf '%s' "$sess"
}

# One queued operator message in the project's inbox — the LOCA-131 layout
# the drain and the routes share (ui_message.go): $LCState/messages/
# <escaped project path>/<epoch>-<hex>.json, state=queued. The epoch is the
# queue-order prefix; the hex suffix is fixed so the scenario can name the
# file it asserts. Echoes the message id.
seed_message() { # $1=proj $2=text [$3=epoch] → echoes id
  local proj="$1" text="$2" epoch="${3:-$(date +%s)}"
  local esc="${proj//\//-}" dir id
  dir="$SB/home/.local/state/agenty/messages/$esc"
  mkdir -p "$dir"
  id="$(printf '%010d' "$epoch")-feed01"
  printf '{"state":"queued","created":"%s","text":"%s"}\n' \
    "$(date -d "@$epoch" '+%FT%TZ')" "$text" > "$dir/$id.json"
  printf '%s' "$id"
}

# ------------------------------------------------ stub-adapter fixtures
# S33–S35 (LOCA-67): the watcher driven by a NON-claude agent adapter — a
# plugin-tree-only registry whose stub agent declares its own ready/proc/idle/
# conv facts. These mirror make_repl_stub's shape but feed the GO runner
# (run_watch_go): the bash oracle has no agent-adapter support at all (it only
# knows tool adapters), so a stub adapter can only reach the Go binary.

# The stub adapter's registry: agents.json pins stub-agent as the selection
# AND the only candidate; the plugin tree is the only source of its meta
# (run_watch_go points AGENTY_AGENTS_DIR at an EMPTY directory so the shipped
# claude-code/opencode/pi tree cannot leak into the scenario). Variants — each
# pins one honesty rule from LOCA-65/66/67:
#   full      every observation capability declared (the s33 end-to-end shape)
#   degraded  the three required keys only — never ready, never RUNNING, no
#             verify evidence: every operation must degrade, never fake
#   readyonly ready/proc/idle declared but NO conv-log-dir — the verify has no
#             evidence; the spawn must SAY so (the AC#3 skip log), never fail
#             silently and never promise a guard that cannot see the adapter
make_stub_registry() { # $1=variant(full|degraded|readyonly)
  local v="$1" dir="$SB/home/.config/agenty/agents/stub-agent"
  mkdir -p "$SB/home/.agents-shipped" "$dir"
  printf '{"candidates":["stub-agent"],"selected":"stub-agent"}\n' \
    > "$SB/home/.config/agenty/agents.json"
  case "$v" in
    full)
      cat > "$dir/meta.json" <<'EOF'
{
  "id": "stub-agent",
  "display-name": "Stub Agent",
  "binary": "stub-agent",
  "ready-pattern": "stub REPL ready",
  "proc-pattern": "(?m)(^|[^A-Za-z0-9_])python3\\(",
  "idle-markers": ["stub-working"],
  "idle-prompt": "λ",
  "idle-blank-rests": ["", " ", "\u00a0"],
  "conv-log-dir": "{{HOME}}/.stub-agent/sessions/{{PROJECT_ESC}}",
  "prompt-mode": "file",
  "strip-pasted": false
}
EOF
      ;;
    readyonly)
      cat > "$dir/meta.json" <<'EOF'
{
  "id": "stub-agent",
  "display-name": "Stub Agent",
  "binary": "stub-agent",
  "ready-pattern": "stub REPL ready",
  "proc-pattern": "(?m)(^|[^A-Za-z0-9_])python3\\(",
  "idle-markers": ["stub-working"],
  "idle-prompt": "λ",
  "idle-blank-rests": ["", " ", "\u00a0"],
  "prompt-mode": "file",
  "strip-pasted": false
}
EOF
      ;;
    degraded)
      printf '{"id": "stub-agent", "display-name": "Stub Agent", "binary": "stub-agent"}\n' \
        > "$dir/meta.json"
      ;;
    *) bad "make_stub_registry: unknown variant '$v'"; return 1 ;;
  esac
}

# Two stub adapters for the LOCA-222 scenarios: stub-alpha's proc-pattern
# matches a python3 pane (the stub REPL's process); stub-beta declares a
# pattern NOTHING in any sandbox ever matches. Both binaries are the suite's
# stub-agent (PATH-resolvable — availability is a LookPath check). $1 is the
# SELECTED id, so a scenario spawns under one and switches to the other.
make_two_agent_registry() { # $1=selected-id
  local sel="$1" base="$SB/home/.config/agenty/agents"
  mkdir -p "$SB/home/.agents-shipped" "$base/stub-alpha" "$base/stub-beta"
  printf '{"candidates":["stub-alpha","stub-beta"],"selected":"%s"}\n' "$sel" \
    > "$SB/home/.config/agenty/agents.json"
  cat > "$base/stub-alpha/meta.json" <<'EOF'
{
  "id": "stub-alpha",
  "display-name": "Stub Alpha",
  "binary": "stub-agent",
  "proc-pattern": "(?m)(^|[^A-Za-z0-9_])python3\\("
}
EOF
  cat > "$base/stub-beta/meta.json" <<'EOF'
{
  "id": "stub-beta",
  "display-name": "Stub Beta",
  "binary": "stub-agent",
  "proc-pattern": "(?m)(^|[^A-Za-z0-9_])stub-beta-proc\\("
}
EOF
}

# The stub adapter's conversation dir with one seeded .jsonl — the baseline
# fingerprint Monitor C's did-work check compares against. Echoes the
# fingerprint exactly like make_conv_dir does for claude.
make_stub_conv_dir() { # $1=proj → echoes the seeded fingerprint
  local proj="$1" esc d
  esc="${proj//\//-}"
  d="$SB/home/.stub-agent/sessions/$esc"
  mkdir -p "$d"
  printf '{"type":"user","message":{"content":"seed entry"},"timestamp":"2026-12-14T00:00:00+00:00"}\n' \
    > "$d/sess0.jsonl"
  find "$d" -maxdepth 1 -name '*.jsonl' -printf '%s %f\n' | sort
}

# The fake non-claude REPL + its wrapper stub (S33–S35). Same phase shape as
# make_repl_stub (idle → input → record → busy → idle), with three differences
# that matter: the conversation entry is a PLAIN user message (the stub
# adapter declares strip-pasted false), the conv file path comes from argv (""
# = the adapter declares no conv-log-dir → nothing is written), and the screens
# are built for the GO probe's window geometry — see fake-stub-repl.py's header.
make_stub_repl() { # $1=mode(record|silent) $2=busy-seconds $3=record-file $4=conv-file(""=none)
  local mode="$1" busy="$2" rec="$3" conv="$4"
  cat > "$SUITE/fake-stub-repl.py" <<'PYEOF'
#!/usr/bin/env python3
# Fake non-claude REPL for tests/watcher.sh S33–S35 (LOCA-67): the pane
# process behind the stub agent adapter. Phases mirror fake-repl.py (idle →
# input → record → busy → idle), with three differences that matter:
#
#   1. The conversation entry is a PLAIN user message — the stub adapter
#      declares strip-pasted false, and the verify compares the prompt prefix
#      against the recorded line as-is.
#   2. The conv file path is argv[4] ("" = the adapter declares no
#      conv-log-dir; nothing is written and the verify has no evidence).
#   3. The screens are built for the idle probe's window geometry: the probe
#      windows the LAST 16 lines of the 24-row capture and reads line 14 of
#      that window (pane line 22, the 3rd from the bottom) as the input box.
#      Both screens therefore carry 22 lines with the λ input prompt on line
#      22; lines 23–24 stay blank (the cursor rests on line 23). The idle
#      screen's input trims to a declared blank rest with NO marker anywhere
#      in the window → idle. The busy screen puts the adapter's idle marker
#      "stub-working" on line 10 (inside the window) and drops the ready
#      text → never idle (marker in the window) and never "ready" (repl_ready
#      greps the whole capture for the ready pattern).
#
# Loops until the suite's tmux kill-server ends it.
import datetime, json, os, sys, time

mode = sys.argv[1]          # record = write a conversation entry
busy = float(sys.argv[2])   # seconds the fake turn stays busy
rec = sys.argv[3]           # every received line is appended here
conv = sys.argv[4]          # conversation .jsonl path ("" = no conv capability)

IDLE = "stub REPL (test)\nstub REPL ready\n" + "\n" * 19 + "λ \n"
BUSY = "stub REPL (test)\n" + "\n" * 8 + "stub-working … (turn running)\n" + "\n" * 11 + "λ \n"

def show(text):
    sys.stdout.write("\033[2J\033[H" + text)
    sys.stdout.flush()

if conv:
    os.makedirs(os.path.dirname(conv), exist_ok=True)

while True:
    show(IDLE)
    try:
        line = input()
    except EOFError:
        break
    with open(rec, "a") as f:
        f.write(line + "\n")
    if mode == "record" and conv and line.strip():
        ts = datetime.datetime.now(datetime.timezone.utc).isoformat()
        with open(conv, "a") as f:
            f.write(json.dumps({"type": "user",
                                "message": {"content": line},
                                "timestamp": ts}) + "\n")
    # LOCA-221: busy=0 means "the turn completes instantly" — flashing the BUSY
    # screen and returning to IDLE at once would give the submission window's
    # in-window busy poll a microsecond race (a capture landing inside the
    # flash reads busy falsely and breaks the S35 never-busy pin). With
    # busy=0 the BUSY screen is never shown: "no turn evidence" stays
    # deterministic for the scenarios that pin it (S33/S34/S35).
    if busy > 0:
        show(BUSY)
        time.sleep(busy)
PYEOF
  cat > "$SUITE/bin-stub-repl" <<EOF
#!/usr/bin/env bash
# Test wrapper for the stub-adapter spawn path (S33–S35, LOCA-67): records
# the invocation like the headless stub, writes the fresh session marker and
# creates the tmux session — the pane runs fake-stub-repl.py. -x 80 -y 24 pins
# the pane geometry the idle probe's window math assumes.
printf 'cwd=%s\targs=%s\n' "\$PWD" "\$*" >> "$KEEP_LOG"
# LOCA-224: the lineage contract — when the watcher hands a respawn an
# inherited agent pin (AGENTY_AGENT), record it additively so S64 can assert
# the respawn ran under the pin instead of the selection. Empty → no line,
# so every pre-224 fixture keeps its exact byte shape (assert_spawn_count
# greps '^cwd=' only).
[[ -n "\${AGENTY_AGENT:-}" ]] && printf 'agent=%s\n' "\$AGENTY_AGENT" >> "$KEEP_LOG"
proj="\$PWD"
base=\$(basename "\$proj" | tr -cd 'A-Za-z0-9_-'); [[ -n "\$base" ]] || base=root
h=\$(printf '%s' "\$proj" | md5sum | cut -c1-8)
sess="ag-\${base}-\${h}"
{
  printf 'session=%s\n' "\$sess"
  printf 'project=%s\n' "\$proj"
  printf 'started=%s\n' "\$(date '+%F %T')"
} > "\$proj/.agenty-session"
tmux new-session -d -s "\$sess" -c "\$proj" -x 80 -y 24 "trap '' INT; stty -echo 2>/dev/null; exec python3 $SUITE/fake-stub-repl.py $mode $busy $rec '$conv'"
exit 0
EOF
  chmod +x "$SUITE/bin-stub-repl"
}

# ---------------------------------------------------------- state helpers
state_file() {
  printf '%s/%s.json' "$SB/home/.local/state/agenty/watch" \
    "$(printf '%s' "$1" | sha256sum | cut -c1-8)"
}
state_init() {
  local f; f=$(state_file "$1")
  mkdir -p "$(dirname "$f")"
  jq -n --arg p "$1" '{project:$p}' > "$f"
}
state_set() { # proj field value
  local f; f=$(state_file "$1"); local tmp; tmp=$(mktemp)
  if jq --arg f "$2" --arg v "$3" '.[$f]=$v' "$f" > "$tmp" 2>/dev/null; then
    mv -f "$tmp" "$f"
  else
    rm -f "$tmp"
  fi
}
state_get() { # proj field
  local f; f=$(state_file "$1")
  [[ -f "$f" ]] && jq -r --arg f "$2" '.[$f] // empty' "$f" 2>/dev/null
  return 0
}

# ------------------------------------------------------------ the runner
# Every watcher invocation gets a fully isolated environment: throwaway HOME
# (state/log/config), private tmux server, stub wrapper, stub board + metrics
# endpoints, fake scan dirs, zeroed cooldowns, headless spawn mode. Extra
# key=value arguments override the base env (env applies them last-wins).
run_watch() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$BASH_RUN" "$WATCH_SH" --once > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "watcher --once exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

run_status() { # $1=out-file — same env, --status (read-only) mode
  local out="$1" rc=0
  shift
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$BASH_RUN" "$WATCH_SH" --status > "$out" 2>&1 || rc=$?
  (( rc != 0 )) && bad "watcher --status exited $rc (output: $out)"
  return 0
}

# Arbitrary watcher CLI args (no --once/--status injected) under the same
# isolated env as run_watch — LOCA-27's `agenty watch <folder>` registration
# path needs the real argument list. Echoes the exit code on stdout.
run_watch_args() { # $1=out-file, rest = watcher args
  local out="$1" rc=0
  shift
  env -i PATH="$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    "$BASH_RUN" "$WATCH_SH" "$@" > "$out" 2>&1 || rc=$?
  printf '%s' "$rc"
}

# ------------------------------------------------------------ the GO runner
# S33–S35 (LOCA-67) drive the GO binary, not the bash oracle: the oracle has
# no agent-adapter support at all (it only knows tool adapters), so a non-
# claude stub adapter can only reach the Go watcher. Same isolation as
# run_watch (env -i, sandbox HOME, private tmux server, stub board), plus the
# two knobs the stub-adapter registry needs: AGENTY_AGENTS_DIR pointed at an
# EMPTY directory (the shipped claude-code/opencode/pi tree must not leak into
# the scenario — the plugin tree is the only registry source) and the suite's
# stubbin FIRST on PATH (agentsAvailable() is a PATH lookup; the binary itself
# is never executed — the spawn runs the REPL wrapper stub).
GO_BIN=""
GO_BUILD_NOTE=""
ensure_go_bin() {
  [[ -n "$GO_BIN" ]] && return 0
  local go=""
  if command -v go >/dev/null 2>&1; then
    go="$(command -v go)"
  elif [[ -x "$HOME/.local/go/bin/go" ]]; then
    go="$HOME/.local/go/bin/go"
  fi
  if [[ -z "$go" ]]; then
    GO_BUILD_NOTE="no Go toolchain (PATH or ~/.local/go)"
    return 1
  fi
  if ! (cd "$ROOT/go" && PATH="$(dirname "$go"):$PATH" GOPROXY=off CGO_ENABLED=0 \
        "$go" build -o "$SUITE/agenty-watch-go" ./cmd/agenty) > "$SUITE/go-build.log" 2>&1; then
    GO_BUILD_NOTE="go build failed: $(sed -n '1,3p' "$SUITE/go-build.log" | tr '\n' ';')"
    return 1
  fi
  GO_BIN="$SUITE/agenty-watch-go"
  return 0
}

run_watch_go() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-stub-repl" \
    AGENTY_AGENTS_DIR="$SB/home/.agents-shipped" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$GO_BIN" watch --once > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "go watcher --once exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# The GO --status runner (LOCA-222): the read-only status scan under the same
# isolation as run_watch_go — S61 asserts the decision table shows a session's
# pinned agent identity, which only the Go binary can render (the bash oracle
# has no agent-adapter support at all).
run_status_go() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-stub-repl" \
    AGENTY_AGENTS_DIR="$SB/home/.agents-shipped" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$GO_BIN" watch --status > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "go watcher --status exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# The REGISTRY runner (LOCA-74): same isolation as run_watch_go WITHOUT the
# AGENTY_VLLM_URL pin — the env override short-circuits the registry before
# the file is even read, so the S36–S38 scenarios omit it and let the sandbox
# HOME's endpoints.json decide the engine (the resolve path). AGENTY_BIN is
# the recording wrapper stub: these scenarios assert the probe/decision
# surface, not a REPL spawn, so no fake REPL fixture is needed.
run_watch_registry() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$GO_BIN" watch --once > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "go watcher --once (registry) exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# The CUSTOM-WATCHERS runner (LOCA-83): the custom-watchers engine's timer
# entry (check-due) under the same isolation as run_watch_registry — no
# AGENTY_VLLM_URL pin (the sandbox HOME's endpoints.json decides the engine,
# the resolve path), the recording stub wrapper as AGENTY_BIN. check-due needs
# no board fixtures: its guard chain is engine probe → memory guard →
# live-session cap, and the spawn goes through the stub (headless).
run_cw_check_due() { # $1=out-file, rest = env overrides
  local out="$1" rc=0
  shift
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-agenty-stub" \
    WATCH_MIN_FREE_MEM_KB=0 WATCH_NEW_SESSION_MODE=-p \
    "$@" "$GO_BIN" watchers check-due > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "go watchers check-due exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# The maintenance watcher runner (LOCA-4): same isolation style — throwaway
# HOME, stub board + metrics endpoints, stub npm/notify on PATH, per-scenario
# config via AGENTY_MAINT_CONF. $2 picks the mode flag (--once | --dry-run |
# --status); extra key=value arguments override the base env.
run_maint() { # $1=out-file $2=mode-flag, rest = env overrides
  local out="$1" flag="$2" rc=0
  shift 2
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMPDIR="$SUITE/tmp" \
    AGENTY_MAINT_CONF="$SB/home/.config/agenty/maintenance.conf" \
    AGENTY_MAINT_STATE="$SB/home/.local/state/agenty/maintenance" \
    AGENTY_WATCH_STATE="$SB/home/.local/state/agenty/watch" \
    MAINT_BOARD_API="$BASE_URL" \
    MAINT_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    MAINT_BOARD_MAP="$SB/boardmap.json" \
    AGENTY_VLLM_URL="$BASE_URL" \
    MAINT_NOTIFY_BIN="$SUITE/bin-notify-stub" \
    "$@" "$BASH_RUN" "$MAINT_SH" "$flag" > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "maintenance watcher $flag exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# The REGISTRY maintenance runner (LOCA-85): same isolation as run_maint
# WITHOUT the AGENTY_VLLM_URL pin — the env override short-circuits the
# registry before the file is even read (the LOCA-72 precedence the Go
# resolver applies), so the M13 scenario omits it and lets the sandbox HOME's
# endpoints.json decide the engine (the resolve path).
run_maint_registry() { # $1=out-file $2=mode-flag, rest = env overrides
  local out="$1" flag="$2" rc=0
  shift 2
  env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMPDIR="$SUITE/tmp" \
    AGENTY_MAINT_CONF="$SB/home/.config/agenty/maintenance.conf" \
    AGENTY_MAINT_STATE="$SB/home/.local/state/agenty/maintenance" \
    AGENTY_WATCH_STATE="$SB/home/.local/state/agenty/watch" \
    MAINT_BOARD_API="$BASE_URL" \
    MAINT_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    MAINT_BOARD_MAP="$SB/boardmap.json" \
    MAINT_NOTIFY_BIN="$SUITE/bin-notify-stub" \
    "$@" "$BASH_RUN" "$MAINT_SH" "$flag" > "$out" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "maintenance watcher $flag (registry) exited $rc (output: $out)"
    tail -n 5 "$out" | sed 's/^/    | /'
  fi
  return 0
}

# ------------------------------------------------------------ assertions
assert_out() { # out-file fixed-string label
  if grep -qF "$2" "$1"; then ok "$3"; else
    bad "$3 — output missing: '$2'"
    tail -n 8 "$1" | sed 's/^/    | /'
  fi
}
assert_no_out() { # out-file fixed-string label
  if grep -qF "$2" "$1"; then bad "$3 — output unexpectedly contains: '$2'"; else ok "$3"; fi
}
assert_log() { # fixed-string label  (watcher's own log file)
  local lf="$SB/home/.local/state/agenty/watch.log"
  if grep -qF "$1" "$lf" 2>/dev/null; then ok "$2"; else bad "$2 — watcher log missing: '$1'"; fi
}
assert_spawn_count() { # n label
  # Count STUB RECORDS, not lines: every record starts with "cwd=" on its own
  # physical line, but a multi-line prompt (LOCA-41 seeds the real templates —
  # the stub echoes the whole prompt argument) spans many lines. For the
  # single-line builtin prompts every earlier scenario saw, both counts agree.
  local n; n=$(grep -c '^cwd=' "$KEEP_LOG" 2>/dev/null || true); n=${n:-0}
  if [[ "$n" == "$1" ]]; then ok "$2 (spawn calls: $n)"; else
    bad "$2 — expected $1 spawn call(s), got $n"; sed 's/^/    | /' "$KEEP_LOG" | head -n 4
  fi
}
assert_spawn_prompt() { # pull|continue label
  local pat
  case "$1" in
    pull) pat="Check this project" ;;
    continue) pat="previous session left HANDOFF" ;;
  esac
  if grep -qF "$pat" "$KEEP_LOG" 2>/dev/null; then ok "$2"; else bad "$2 — no $1 prompt reached the stub wrapper"; fi
}
assert_state_num_gt() { # proj field threshold label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" =~ ^[0-9]+$ ]] && (( v > $3 )); then ok "$4"; else bad "$4 — $2='$v' is not a number > $3"; fi
}
assert_state_num_ge() { # proj field threshold label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" =~ ^[0-9]+$ ]] && (( v >= $3 )); then ok "$4"; else bad "$4 — $2='$v' is not a number >= $3"; fi
}
assert_state_eq() { # proj field value label
  local v; v=$(state_get "$1" "$2")
  if [[ "$v" == "$3" ]]; then ok "$4"; else bad "$4 — $2='$v', expected '$3'"; fi
}
assert_state_empty() { # proj field label
  local v; v=$(state_get "$1" "$2")
  if [[ -z "$v" ]]; then ok "$3"; else bad "$3 — $2='$v', expected empty"; fi
}
assert_sess_alive() { # sess label
  if tmux_iso has-session -t "$1" 2>/dev/null; then ok "$2"; else bad "$2 — session $1 is gone"; fi
}
assert_sess_gone() { # sess label
  if tmux_iso has-session -t "$1" 2>/dev/null; then bad "$2 — session $1 still alive"; else ok "$2"; fi
}
assert_nolog() { # fixed-string label  (watcher's own log file)
  local lf="$SB/home/.local/state/agenty/watch.log"
  if grep -qF "$1" "$lf" 2>/dev/null; then
    bad "$2 — watcher log unexpectedly contains: '$1'"
  else ok "$2"; fi
}

# ============================================================ scenarios

s01_spawn_pull_on_work() {
  echo "== S01 discovery + PULL spawn when the board has work =="
  new_sandbox s01
  local proj now t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn on a board with work"
  assert_out "$SB/out.txt" "cap=1" "engine cap parsed from stub metrics (WATCH_MAX_SESSIONS=1)"
  assert_out "$SB/out.txt" "kv_cache_max_concurrency=4.0" "kv concurrency label read from stub /metrics"
  assert_spawn_count 1 "wrapper invoked exactly once"
  assert_spawn_prompt pull "spawn carried the PULL prompt"
  grep -qF "cwd=$proj" "$KEEP_LOG" && ok "wrapper ran in the project dir" \
    || bad "wrapper did not run in the project dir"
  # >= not >: the watcher stamps these with its own pass clock, which lands
  # in the SAME second as the scenario's t0 whenever the pass is fast —
  # strict > made S01 flaky at the second boundary (2026-12-07 run 6).
  assert_state_num_ge "$proj" spawned_at "$t0" "state records the spawn"
  assert_state_num_ge "$proj" last_spawn_at "$t0" "state records last_spawn_at"
}

s02_board_empty_skips() {
  echo "== S02 empty board → no spawn + recheck backoff =="
  new_sandbox s02
  local proj now t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  # The watcher renders the REST verdict with the "empty:" prefix stripped
  # (watch.sh: "board empty (REST ${bv#empty:})") — pin that exact shape.
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "decision: board empty, PULL skipped"
  assert_spawn_count 0 "no session spawned for an empty board"
  assert_state_num_gt "$proj" backoff_until "$((t0 + 800))" "recheck backoff armed (~900 s)"
}

s03_blocked_lane_not_pulled() {
  echo "== S03 a Blocked-lane-only board is NOT workable =="
  new_sandbox s03
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures blocked
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "Blocked lane excluded from workable lanes"
  assert_spawn_count 0 "no spawn while the only task sits in Blocked"
}

s04_epic_only_lane_is_empty() {
  echo "== S04 an Epic-only lane counts as empty =="
  new_sandbox s04
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures epic
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST sprints=sp-new,sp-old)" "Epic-only lane does not count as work"
  assert_spawn_count 0 "no spawn for an Epic-only board"
}

s05_no_active_sprint() {
  echo "== S05 no active sprint → queue exhausted =="
  new_sandbox s05
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures nosprint
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "board empty (REST no-active-sprint)" "no active sprint reads as empty"
  assert_spawn_count 0 "no spawn without an active sprint"
}

s06_api_down_fail_open() {
  echo "== S06 board API unreachable → spawn unverified (fail open) =="
  new_sandbox s06
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty   # would read "empty" IF the API were reachable
  write_boardmap "$proj"
  # Board API on a dead port; the vLLM metrics stub stays up (the two are
  # separate knobs — WATCH_BOARD_API vs AGENTY_VLLM_URL).
  run_watch "$SB/out.txt" WATCH_BOARD_API="http://127.0.0.1:9"
  assert_out "$SB/out.txt" "spawned PULL unverified" "API failure never reads as an empty board"
  assert_spawn_count 1 "fail-open spawn happened"
  assert_spawn_prompt pull "fail-open spawn carried the PULL prompt"
}

s07_unmapped_project_skipped() {
  echo "== S07 project not in the board map → PULL skipped (LOCA-176) =="
  new_sandbox s07
  local proj now lf n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty
  # boardmap stays {} — the project is unmapped (new_sandbox seeds it).
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "no board mapping — PULL skipped" "the status table says why"
  assert_log "PULL SKIPPED (no board mapping)" "the honest skip line is logged to watch.log"
  assert_spawn_count 0 "an unmapped project never spawns — no board to adopt from (LOCA-176)"
  # Pass 2: a fast re-poll — the skip stays logged exactly once.
  run_watch "$SB/out2.txt"
  assert_spawn_count 0 "pass 2 spawns nothing either"
  lf="$SB/home/.local/state/agenty/watch.log"
  n=$(grep -cF "PULL SKIPPED (no board mapping)" "$lf" 2>/dev/null || true); n=${n:-0}
  if [[ "$n" == "1" ]]; then
    ok "the skip is logged exactly once per mapping episode (no watch.log spam)"
  else
    bad "the skip was logged $n times — expected 1 (once per episode)"
  fi
}

s08_busy_engine_no_slot() {
  echo "== S08 engine busy → no free slot → no spawn =="
  new_sandbox s08
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 5 0    # 5 full-context requests ≥ SESS_CAP 1 → box full
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "no free slot" "busy engine blocks the spawn gate"
  assert_spawn_count 0 "no spawn while the engine is over its concurrency cap"
}

s09_external_session_never_rotated() {
  echo "== S09 external (human-started) session is never rotated =="
  new_sandbox s09
  local proj now sess hsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  # No state seeding: spawned_marker_started absent → the running session is
  # classified EXTERNAL (a human started it).
  printf '# HANDOFF — alpha\n\nQueue: none. Written by the human mid-flow.\n' > "$proj/HANDOFF.md"
  hsha=$(sha256sum "$proj/HANDOFF.md" | cut -d' ' -f1)
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "external/manual session" "pass 1: external session left alone"
  # Pass 2 with prev_handoff_hash now set (stable+fresh) — the external
  # exemption must still hold: no C-c, no kill.
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "external/manual session" "pass 2: still untouched despite a stable fresh handoff"
  assert_sess_alive "$sess" "external session still alive after two passes"
  assert_state_empty "$proj" gentle_at "no gentle-stop staged for an external session"
  assert_spawn_count 0 "no spawn triggered by an external session's handoff"
  assert_state_eq "$proj" prev_handoff_hash "$hsha" "handoff hash bookkeeping still runs"
}

s10_handoff_rotation() {
  echo "== S10 handoff rotation: C-c → kill → CONTINUE spawn =="
  new_sandbox s10
  local proj now sess hsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf '# HANDOFF — alpha\n\nCurrent task: nothing in flight.\n' > "$proj/HANDOFF.md"
  hsha=$(sha256sum "$proj/HANDOFF.md" | cut -d' ' -f1)
  # Watcher-owned: spawned_marker_started == the marker's start epoch; the
  # handoff is already "stable" (prev hash seeded) so pass 1 triggers.
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_handoff_hash "$hsha"
  # The kill-stage CONTINUE spawn is gated on a free KV slot, and the gate
  # needs the engine reachable (FREE_SLOT requires VLLM_UP=1) — without this
  # the pass-2 rotation kills but never spawns ("no free slot").
  write_metrics 0 0
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent" "pass 1: gentle stop staged (C-c)"
  assert_sess_alive "$sess" "session survives the gentle stage"
  assert_spawn_count 0 "nothing spawned before the kill stage"
  assert_state_num_gt "$proj" gentle_at "$((now - 10))" "gentle_at recorded"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "rotated → CONTINUE" "pass 2: killed + CONTINUE spawn"
  assert_sess_gone "$sess" "session killed at the grace stage"
  assert_state_eq "$proj" consumed_hash "$hsha" "handoff hash marked consumed"
  assert_spawn_count 1 "exactly one spawn (the CONTINUE replacement)"
  assert_spawn_prompt continue "replacement carried the CONTINUE prompt"
}

s11_done_marker_with_work() {
  echo "== S11 done-marker rotation, board has work → PULL =="
  new_sandbox s11
  local proj now sess dsha
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf 'done=%s\nlast_task=LOCA-X\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  dsha=$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$dsha"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged for the done marker"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed → PULL" "pass 2: killed + PULL spawn (board has work)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.agenty-done" ]] && ok "consumed done-marker deleted" \
    || bad "consumed done-marker still present"
  assert_state_eq "$proj" consumed_done_hash "$dsha" "done hash marked consumed"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "replacement carried the PULL prompt"
}

s12_done_marker_with_empty_board() {
  echo "== S12 done-marker rotation, board empty → backoff, no spawn =="
  new_sandbox s12
  local proj now sess t0
  proj=$(new_project alpha); now=$(date +%s); t0=$now
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf 'done=%s\nlast_task=none\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)"
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed — board empty" "pass 2: killed, PULL deferred (REST confirmed empty)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.agenty-done" ]] && ok "consumed done-marker deleted" \
    || bad "consumed done-marker still present"
  assert_spawn_count 0 "no PULL spawn while the board is confirmed empty"
  assert_state_num_gt "$proj" backoff_until "$((t0 + 800))" "recheck backoff armed"
}

s13_zombie_reclaim() {
  echo "== S13 zombie (EXITED) session reclaimed =="
  new_sandbox s13
  local proj now sess
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_zombie_session "$proj" $((now - 7200)))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_log "reclaimed zombie session" "zombie session reclaimed (watcher log)"
  assert_sess_gone "$sess" "zombie session killed"
  assert_out "$SB/out.txt" "spawned PULL" "replacement PULL spawned for the board's work"
  assert_spawn_count 1 "exactly one spawn"
}

s14_stuck_reclaim() {
  echo "== S14 stuck session (prompt never submitted) reclaimed =="
  new_sandbox s14
  local proj now sess fp
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  fp=$(make_conv_dir "$proj")
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" conv_baseline "$fp"   # conversation unchanged since spawn
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt" WATCH_STUCK_MIN=0
  assert_out "$SB/out.txt" "reclaimed stuck session" "stuck session reclaimed → PULL respawn"
  assert_sess_gone "$sess" "stuck session killed"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "respawn carried the PULL prompt"
  assert_state_num_gt "$proj" rotated_at 0 "rotated_at recorded"
}

s15_stall_reclaim() {
  echo "== S15 stalled session (no markers, no activity) reclaimed =="
  new_sandbox s15
  local proj now sess fp
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  fp=$(make_conv_dir "$proj")
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" conv_baseline "$fp"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # Stuck guard far in the future, stall guard armed at 0 → the stall branch.
  run_watch "$SB/out.txt" WATCH_STUCK_MIN=100000 WATCH_STALL_MIN=0
  assert_out "$SB/out.txt" "reclaimed stalled session" "stalled session reclaimed → PULL respawn"
  assert_sess_gone "$sess" "stalled session killed"
  assert_spawn_count 1 "exactly one spawn"
}

s16_pause_file() {
  echo "== S16 pause file → project skipped entirely =="
  new_sandbox s16
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  touch "$proj/.agenty-watch-pause"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out.txt"
  assert_out "$SB/out.txt" "paused (pause file present)" "paused project reported as paused"
  assert_out "$SB/out.txt" "PAUSED" "state column shows PAUSED"
  assert_spawn_count 0 "no spawn for a paused project even with board work"
}

s17_status_readonly() {
  echo "== S17 --status renders the table and never spawns or writes state =="
  new_sandbox s17
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_status "$SB/out.txt"
  assert_out "$SB/out.txt" "agenty watch —" "decision table rendered"
  assert_out "$SB/out.txt" "alpha" "project visible in the table"
  assert_spawn_count 0 "--status never spawns"
  assert_state_empty "$proj" last_spawn_at "--status never writes spawn state"
}

# S18/S19 — the interactive typed-prompt path (LOCA-11). Both override the
# headless default (WATCH_NEW_SESSION_MODE=) and use the REPL stub wrapper,
# so do_spawn runs its real type → Enter → session-scoped verify loop
# against the fake REPL. The prompt it types is the built-in PULL prompt
# ("Check this project's Paca board …"), flattened to one line.

s18_typed_prompt_wrap_verifies() {
  echo "== S18 interactive spawn: <pasted_content>-wrapped submission verifies (LOCA-11) =="
  new_sandbox s18
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # wrap + a short busy phase: the fake records the wrapped entry the moment
  # Enter lands, so a correct verify succeeds on attempt 1 within ~1 s.
  make_repl_stub wrap 3 "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-repl"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn (interactive path)"
  assert_log "typed + VERIFIED" "wrapped paste (claude 2.1.337 shape) confirmed submitted"
  assert_nolog "not confirmed submitted" "no false submission failure"
  assert_nolog "attempt 2/3" "no retry attempts after a successful verify"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "the PULL prompt reached the REPL exactly once"
  else
    bad "expected the prompt once, got $n received line(s) in $rec"
  fi
}

s19_busy_repl_no_retype() {
  echo "== S19 busy REPL + inconclusive verify → no duplicate re-type (LOCA-11 guard) =="
  new_sandbox s19
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # silent: the fake never writes a conversation entry, so the verify can
  # never succeed; busy=25 s outlasts the 15 s verify window, so when the
  # guard checks, the REPL is mid-turn (no idle footer on screen) — the
  # state that means "Enter was received, the turn is running".
  make_repl_stub silent 25 "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-repl"
  assert_log "REPL is BUSY" "busy-REPL guard fired on an inconclusive verify"
  assert_nolog "attempt 2/3" "no re-type into a busy REPL"
  assert_nolog "not confirmed submitted" "no false failure ERROR while the turn runs"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "prompt reached the REPL exactly once" \
    || bad "prompt reached the REPL $n times — expected exactly 1"
}

s20_legacy_done_marker() {
  echo "== S20 legacy (pre-rename) done marker honoured — LOCA-14 fallback =="
  new_sandbox s20
  local proj now sess
  local OLDDONE="local-claude"   # LOCA-14: pre-rename marker prefix (stages the legacy marker)
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  # A session spawned BEFORE the cut-over wrote the old-name marker. The
  # migration renames every marker that existed at cut-over, so any old-name
  # marker seen afterwards is fresh and must be honoured exactly like the
  # new-name one — and consumption must delete the ACTUAL (old-name) path,
  # not a hard-coded new-name guess (watch.sh marker_path / DONE_PATH).
  printf 'done=%s\nlast_task=LOCA-X\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.$OLDDONE-done"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$(sha256sum "$proj/.$OLDDONE-done" | cut -d' ' -f1)"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged for the OLD-name done marker"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed → PULL" "pass 2: killed + PULL spawn (board has work)"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.$OLDDONE-done" ]] && ok "consumed OLD-name done-marker deleted (actual path)" \
    || bad "consumed OLD-name done-marker still present"
  assert_spawn_count 1 "exactly one spawn"
  assert_spawn_prompt pull "replacement carried the PULL prompt"
}

# ------------------------------------------------- autopark churn guard (S21/S22)
# The deferral-churn incident (agenty LOCA-17, 2026-12-08): a worker gated on
# an external condition rewrote HANDOFF.md every deferral, the watcher read each
# rewrite as a fresh handoff and rotated every ~6 min — 35 sessions, zero
# progress, the In Progress lane frozen. The churn guard counts consecutive
# handoff rotations that produced NO repo progress (git HEAD + working-tree
# fingerprint, session files filtered out) and, at WATCH_AUTOPARK_STREAK, parks
# the project's single In Progress task to the Blocked lane with an audit
# comment; the retry valve returns it to Todo after WATCH_AUTOPARK_RETRY so a
# false positive self-heals. Both scenarios below are red until the guard
# exists (TDD, written before it).

s21_autopark_churn_guard() {
  echo "== S21 autopark: N consecutive no-progress deferral rotations park the In Progress task =="
  new_sandbox s21
  local proj now sess
  proj=$(new_git_project alpha); now=$(date +%s)
  write_metrics 0 0
  board_fixtures work   # t2 = In Progress lane (sp-new); t1 = Todo (sp-old)
  write_boardmap "$proj"
  state_init "$proj"

  # One deferral cycle: a fresh RUNNING session + a rewritten HANDOFF.md (new
  # hash → handoff trigger) + seeded marker-start/prev-hash so the watcher
  # owns it; then the two passes of the rotation machine (C-c stage, kill
  # stage). The kill stage re-baselines the git fingerprint (do_spawn's
  # snapshot) — and the rewritten HANDOFF.md must NOT count as progress
  # (session-file filter): if it did, the no-progress streak would never
  # accumulate and the guard would never fire.
  rot_cycle() { # $1=version $2=started-seconds-ago
    local st=$(( now - $2 ))
    printf '# HANDOFF — alpha\n\nDeferral %s: gate still closed, re-check next rotation.\n' "$1" > "$proj/HANDOFF.md"
    sess=$(make_running_session "$proj" "$st")
    state_set "$proj" spawned_marker_started "$st"
    state_set "$proj" prev_handoff_hash "$(sha256sum "$proj/HANDOFF.md" | cut -d' ' -f1)"
    run_watch "$SB/out-c$1a.txt"
    assert_out "$SB/out-c$1a.txt" "C-c sent" "cycle $1: gentle stop staged"
    run_watch "$SB/out-c$1b.txt"
    assert_out "$SB/out-c$1b.txt" "rotated → CONTINUE" "cycle $1: killed + CONTINUE spawn"
  }

  # Cycle 0 seeds git_base (its streak stays 0 — no baseline before it).
  # Cycles 1..3 add one no-progress rotation each: streak 1, 2, 3 — and at
  # WATCH_AUTOPARK_STREAK (default 3) the guard must park the board's single
  # In Progress task (t2) to Blocked and post the audit comment.
  rot_cycle 0 3600
  rot_cycle 1 3500
  rot_cycle 2 3400
  rot_cycle 3 3300

  assert_spawn_count 4 "one CONTINUE spawn per rotation cycle"
  jq -s '[.[] | select(.task_id=="t2" and .body.status_id=="st-blocked")] | length > 0' \
    "$SUITE/live/patched.jsonl" >/dev/null 2>&1 \
    && ok "S21: the In Progress task was PATCHed to the Blocked lane" \
    || bad "S21: no Blocked PATCH recorded for the In Progress task (guard did not fire)"
  jq -s '[.[] | select(.task_id=="t2")] | length > 0' \
    "$SUITE/live/created-comments.jsonl" >/dev/null 2>&1 \
    && ok "S21: audit comment posted on the parked task" \
    || bad "S21: no audit comment recorded for the parked task"
  assert_state_eq "$proj" autopark_task "t2" "state records the parked task"
  assert_state_eq "$proj" autopark_streak "0" "no-progress streak resets after the park"
  assert_state_num_gt "$proj" autopark_count "0" "park count recorded"
  assert_log "autopark" "S21: the park is logged to watch.log"
  # The stub reflects the PATCH into its fixtures, exactly like the real API.
  jq -e '[.[] | select(.id=="t2")] | .[0].status_id=="st-blocked"' \
    "$SUITE/live/board-tasks.json" >/dev/null 2>&1 \
    && ok "S21: board fixture shows the task in the Blocked lane" \
    || bad "S21: board fixture not updated by the PATCH"
  # The rotation itself still completes: every replacement carried CONTINUE.
  assert_spawn_prompt continue "replacement sessions carried the CONTINUE prompt"
}

s22_autopark_retry_valve() {
  echo "== S22 autopark valve: a parked task returns to Todo after the retry window =="
  new_sandbox s22
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_metrics 0 0
  board_fixtures work
  # LOCA-237: the simulated past already parked t2, so the board must show it
  # in the Blocked lane — that is the status the valve's check looks for
  # before it un-parks (a task that moved on is left alone; see S22b).
  jq 'map(if .id == "t2" then .status_id = "st-blocked" else . end)' \
    "$SUITE/live/board-tasks.json" > "$SUITE/live/bt.tmp" \
    && mv "$SUITE/live/bt.tmp" "$SUITE/live/board-tasks.json"
  write_boardmap "$proj"
  state_init "$proj"
  # Simulate the post-park state: the guard parked t2 ~1 h ago and the retry
  # window (default 7200 s) elapsed 10 s ago. The marker exists but no tmux
  # session → Monitor B (idle spawner) runs — that is where the valve lives.
  write_marker "$proj" $(( now - 60 ))
  state_set "$proj" autopark_task "t2"
  state_set "$proj" autopark_at "$(( now - 3700 ))"
  state_set "$proj" autopark_next "$(( now - 10 ))"
  run_watch "$SB/out.txt"
  jq -s '[.[] | select(.task_id=="t2" and .body.status_id=="st-todo")] | length > 0' \
    "$SUITE/live/patched.jsonl" >/dev/null 2>&1 \
    && ok "S22: the parked task was PATCHed back to the Todo lane" \
    || bad "S22: no Todo PATCH recorded (valve did not fire)"
  [[ -z "$(state_get "$proj" autopark_task)" ]] \
    && ok "S22: park state cleared after the valve" \
    || bad "S22: autopark_task still set after the valve"
  assert_log "autopark valve" "S22: the valve return is logged"
  # The returned task makes the board workable again → the PULL spawn proceeds
  # in the same pass (no orphaned task, no dead project).
  assert_out "$SB/out.txt" "spawned PULL" "S22: PULL spawn proceeds after the valve"
  # WATCH_AUTOPARK_RETRY=0 disables the valve entirely (operator opt-out: a
  # parked task stays parked until a human acts).
  state_set "$proj" autopark_task "t2"
  state_set "$proj" autopark_next "$(( now - 10 ))"
  run_watch "$SB/out2.txt" WATCH_AUTOPARK_RETRY=0
  jq -s '[.[] | select(.task_id=="t2" and .body.status_id=="st-todo")] | length' \
    "$SUITE/live/patched.jsonl" 2>/dev/null | grep -qx 1 \
    && ok "S22: WATCH_AUTOPARK_RETRY=0 leaves the task parked (still exactly one Todo PATCH)" \
    || bad "S22: valve fired despite WATCH_AUTOPARK_RETRY=0"
}

# LOCA-237: the retry valve's status check — the resurrection guard. The churn
# guard parks a task; while it sits parked a worker may COMPLETE it (or a
# human move it anywhere). The valve must not resurrect it: before the un-park
# PATCH it reads the task's current status and un-parks ONLY a task that is
# still in the Blocked lane. S22b pins that rule on BOTH implementations (the
# oracle pass, then the Go binary in the same sandbox); S22 keeps the
# "still Blocked → returned to Todo" half pinned.
s22b_autopark_valve_completed_while_parked() {
  echo "== S22b autopark valve: a task completed while parked is NOT resurrected — LOCA-237 =="
  new_sandbox s22b
  local proj now n22b
  proj=$(new_project alpha); now=$(date +%s)
  write_metrics 0 0
  board_fixtures work
  # The simulated past: the guard parked t2 and, while it sat parked, a worker
  # completed it — the board now shows t2 in the Done lane.
  jq 'map(if .id == "t2" then .status_id = "st-done" else . end)' \
    "$SUITE/live/board-tasks.json" > "$SUITE/live/bt.tmp" \
    && mv "$SUITE/live/bt.tmp" "$SUITE/live/board-tasks.json"
  write_boardmap "$proj"
  state_init "$proj"
  write_marker "$proj" $(( now - 60 ))
  state_set "$proj" autopark_task "t2"
  state_set "$proj" autopark_at "$(( now - 3700 ))"
  state_set "$proj" autopark_next "$(( now - 10 ))"
  # --- oracle pass ---
  run_watch "$SB/out.txt"
  # No `|| echo 0` fallback: jq -s on an ABSENT file still prints 0 but exits
  # non-zero, so the fallback would double the output and break the compare —
  # the existence check is the suite's "no writes" convention.
  n22b=0
  [[ -e "$SUITE/live/patched.jsonl" ]] \
    && n22b=$(jq -s '[.[] | select(.task_id=="t2")] | length' "$SUITE/live/patched.jsonl" 2>/dev/null)
  [[ "$n22b" == 0 ]] \
    && ok "S22b(oracle): the completed task drew no PATCH (not resurrected)" \
    || bad "S22b(oracle): the valve PATCHed the completed task t2 (resurrection!)"
  [[ -z "$(state_get "$proj" autopark_task)" ]] \
    && ok "S22b(oracle): park state cleared after the leave-alone decision" \
    || bad "S22b(oracle): autopark_task still set after the valve"
  assert_log "autopark valve: parked task t2 was not found in the Blocked lane — leaving it alone" \
    "S22b(oracle): the leave-alone decision is logged"
  # --- Go pass: same sandbox, state re-seeded — the Go valve must decide
  # identically (the parity contract covers the valve too). ---
  if ! ensure_go_bin; then skipnote "s22b_autopark_valve_completed_while_parked" "$GO_BUILD_NOTE"; return 0; fi
  state_set "$proj" autopark_task "t2"
  state_set "$proj" autopark_at "$(( now - 3700 ))"
  state_set "$proj" autopark_next "$(( now - 10 ))"
  run_watch_go "$SB/out2.txt"
  n22b=0
  [[ -e "$SUITE/live/patched.jsonl" ]] \
    && n22b=$(jq -s '[.[] | select(.task_id=="t2")] | length' "$SUITE/live/patched.jsonl" 2>/dev/null)
  [[ "$n22b" == 0 ]] \
    && ok "S22b(Go): the completed task drew no PATCH (not resurrected)" \
    || bad "S22b(Go): the Go valve PATCHed the completed task t2 (resurrection!)"
  [[ -z "$(state_get "$proj" autopark_task)" ]] \
    && ok "S22b(Go): park state cleared after the leave-alone decision" \
    || bad "S22b(Go): autopark_task still set after the valve"
}

# ------------------------------------------------- session-name migration (S23)
# LOCA-25: the framework was renamed local-claude → agenty (LOCA-14) but the
# tmux session names kept the old lc- prefix. The rename moves new sessions to
# ag-<base>-<md5(proj)[0:8]> while the watcher keeps RECOGNISING live lc-
# sessions during the transition (the same pattern LOCA-14 used for markers) —
# a running old-name session must never be orphaned or double-spawned. These
# scenarios are red until both halves exist: the ag- derivation (S23a — the
# watcher ignores a markerless session whose name it does not derive) and the
# transitional lc- match (S23b — a guard against dropping the old prefix in
# one place but not the other).

s23_session_prefix_migration() {
  echo "== S23 session-name migration: ag- derivation + lc- transitional recognition — LOCA-25 =="
  new_sandbox s23
  local projA projB sessA sessB base h i
  # (a) NEW derivation: a session named ag-<base>-<md5(proj)[0:8]> with NO
  # marker must be recognised — orphan recovery derives the name from the
  # pane's live cwd and restores the marker under it.
  projA=$(new_project alpha)
  base=$(basename "$projA" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base=root
  h=$(printf '%s' "$projA" | md5sum | cut -c1-8)
  sessA="ag-${base}-${h}"
  tmux_iso new-session -d -s "$sessA" -c "$projA" "trap '' INT; exec $FAKE_CLAUDE $SUITE/fake-sleep.py"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sessA" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  # (b) TRANSITIONAL: a session still carrying the pre-rename lc- name must be
  # recognised exactly like the new one while it lives.
  projB=$(new_project beta)
  base=$(basename "$projB" | tr -cd 'A-Za-z0-9_-'); [[ -n "$base" ]] || base=root
  h=$(printf '%s' "$projB" | md5sum | cut -c1-8)
  sessB="lc-${base}-${h}"
  tmux_iso new-session -d -s "$sessB" -c "$projB" "trap '' INT; exec $FAKE_CLAUDE $SUITE/fake-sleep.py"
  for i in $(seq 1 30); do
    tmux_iso list-panes -t "$sessB" -F '#{pane_pid}' 2>/dev/null | grep -qE '^[0-9]+$' && break
    sleep 0.2
  done
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$projA" "$projB"
  run_watch "$SB/out1.txt"
  [[ "$(sed -n 's/^session=//p' "$projA/.agenty-session" 2>/dev/null | head -n1)" == "$sessA" ]] \
    && ok "S23a: ag-<base>-<hash> session recognised — marker restored under the derived name" \
    || bad "S23a: marker not restored for the ag- session (new derivation not recognised)"
  [[ "$(sed -n 's/^session=//p' "$projB/.agenty-session" 2>/dev/null | head -n1)" == "$sessB" ]] \
    && ok "S23b: legacy lc- session recognised during transition — marker restored, pane not orphaned" \
    || bad "S23b: legacy lc- session orphaned — marker not restored"
  assert_log "restored lost session marker for $projA" "S23: restoration logged for the ag- session"
  assert_log "restored lost session marker for $projB" "S23: restoration logged for the legacy lc- session"
  # No duplicate spawn: both projects have a live session → the spawn gate stays shut.
  assert_spawn_count 0 "S23: no spawn for projects with a live session"
  assert_sess_alive "$sessA" "S23: the ag- session survived the pass"
  assert_sess_alive "$sessB" "S23: the legacy lc- session survived the pass"
  # The decision table shows the legacy session under its ACTUAL (old) name.
  run_status "$SB/out2.txt"
  assert_out "$SB/out2.txt" "$sessB" "S23c: --status shows the legacy session by its real name"
}

# ------------------------------------------------- opt-in watching (LOCA-27)
# The watcher manages ONLY opted-in folders: WATCH_SCAN_DIRS (watch.conf) is
# the registration. A folder enters the watched set only via
# `agenty watch <folder>`; a live session for an unregistered folder must be
# ignored by EVERY discovery path (tmux adoption, orphan-marker recovery,
# sweep, spawn, rotation). Registered folders keep the full management.
# These scenarios were red until the opt-in gate existed (LOCA-27): before
# it, ANY live ag-*/lc-* session was adopted by its project path — the
# 2026-12-08 doop incident (a folder nobody registered got spawned with the
# PULL prompt). S24 pins the ignore path, S25 the registered-is-managed
# path (a guard against the gate over-blocking), S26 the CLI registration
# itself (append, idempotence, comment preservation, conf-wins-over-env).

s24_unregistered_ignored() {
  echo "== S24 unregistered sessions ignored — LOCA-27 opt-in =="
  new_sandbox s24
  local proj sess
  # A project OUTSIDE WATCH_SCAN_DIRS ($SB/projects) with a live, correctly
  # named session and a marker — the doop shape.
  mkdir -p "$SB/outside"
  proj="$SB/outside/unregproj"
  mkdir -p "$proj"
  sess=$(make_running_session "$proj" "$(date +%s)")
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # (a) Adoption gate: a live session + marker for an unregistered project
  #     must NOT appear in the decision table.
  run_status "$SB/out1.txt"
  assert_no_out "$SB/out1.txt" "unregproj" "S24a: unregistered session not adopted into the decision table"
  # (b) Orphan-recovery gate: with the marker lost, the watcher must NOT
  #     restore it, must not create state, and must not spawn.
  rm -f "$proj/.agenty-session"
  run_watch "$SB/out2.txt"
  [[ ! -f "$proj/.agenty-session" ]] \
    && ok "S24b: marker for the unregistered project was not restored" \
    || bad "S24b: watcher recovered an orphan marker for an unregistered project"
  [[ ! -f "$(state_file "$proj")" ]] \
    && ok "S24b: no state file created for the unregistered project" \
    || bad "S24b: state file created for an unregistered project"
  if grep -qF "restored lost session marker for $proj" "$SB/home/.local/state/agenty/watch.log" 2>/dev/null; then
    bad "S24b: restoration logged for an unregistered project"
  else
    ok "S24b: no restoration logged for the unregistered project"
  fi
  assert_spawn_count 0 "S24: no spawn for the unregistered project"
  tmux_iso kill-session -t "$sess" 2>/dev/null || true
}

s25_registered_managed() {
  echo "== S25 registered folders stay fully managed — LOCA-27 guard =="
  new_sandbox s25
  local proj sess
  proj=$(new_project registproj)   # inside $SB/projects = WATCH_SCAN_DIRS
  sess=$(make_running_session "$proj" "$(date +%s)")
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_status "$SB/out1.txt"
  assert_out "$SB/out1.txt" "registproj" "S25a: registered project appears in the decision table"
  # Orphan recovery must STILL work for registered folders (the gate must
  # not over-block): marker lost + session alive → restored, as before.
  rm -f "$proj/.agenty-session"
  run_watch "$SB/out2.txt"
  [[ "$(sed -n 's/^session=//p' "$proj/.agenty-session" 2>/dev/null | head -n1)" == "$sess" ]] \
    && ok "S25b: orphan marker restored for the registered project" \
    || bad "S25b: orphan marker NOT restored for the registered project (gate over-blocks recovery)"
  assert_log "restored lost session marker for $proj" "S25: restoration logged for the registered project"
  tmux_iso kill-session -t "$sess" 2>/dev/null || true
}

s26_registration_cli() {
  echo "== S26 'agenty watch <folder>' opt-in registration — LOCA-27 =="
  new_sandbox s26
  local conf="$SB/home/.config/agenty/watch.conf" proj rc
  # A pre-existing conf with a WATCH_SCAN_DIRS line + trailing comment that
  # the registration must preserve (append, never clobber).
  printf 'WATCH_SCAN_DIRS="%s"   # operator comment — must survive\n' "$SB/projects" > "$conf"
  proj="$SB/outside/newreg"
  mkdir -p "$proj"
  # (a) Register: appended to the conf, comment + existing entries kept,
  #     confirmation printed, exit 0.
  rc=$(run_watch_args "$SB/out1.txt" watch "$proj")
  (( rc == 0 )) && ok "S26a: registration exits 0" \
    || bad "S26a: registration exited $rc ($(tail -n2 "$SB/out1.txt" | tr '\n' ';'))"
  assert_out "$SB/out1.txt" "watching $proj" "S26a: confirmation printed"
  grep -qF "$proj" "$conf" && ok "S26a: folder recorded in WATCH_SCAN_DIRS" || bad "S26a: conf not updated"
  grep -qF "# operator comment" "$conf" && ok "S26a: trailing comment preserved" || bad "S26a: comment clobbered"
  grep -qF "$SB/projects" "$conf" && ok "S26a: existing entries kept" || bad "S26a: existing entries lost"
  # (b) Idempotence: a second registration is a no-op (hard repo requirement).
  cp "$conf" "$SB/conf.before"
  rc=$(run_watch_args "$SB/out2.txt" watch "$proj")
  assert_out "$SB/out2.txt" "already watched" "S26b: second registration reports already-watched"
  cmp -s "$conf" "$SB/conf.before" && ok "S26b: conf byte-identical (idempotent)" || bad "S26b: conf changed on re-run"
  # (c) Relative paths resolve against the cwd (same rule in both impls).
  mkdir -p "$SB/outside/relreg"
  rc=$( cd "$SB" && run_watch_args "$SB/out3.txt" watch outside/relreg )
  (( rc == 0 )) && ok "S26c: relative registration exits 0" || bad "S26c: relative registration exited $rc"
  grep -qF "$SB/outside/relreg" "$conf" && ok "S26c: relative path stored absolute" || bad "S26c: relative path not resolved"
  # (d) A missing folder dies cleanly.
  rc=$(run_watch_args "$SB/out4.txt" watch /nonexistent-path-xyz)
  if (( rc != 0 )) && grep -qF "not a directory" "$SB/out4.txt"; then
    ok "S26d: missing folder dies with 'not a directory'"
  else
    bad "S26d: missing folder did not die cleanly (rc=$rc, out: $(tail -n1 "$SB/out4.txt"))"
  fi
  # (e) The conf registration takes effect: the registered folder is
  #     discovered through the conf even though the env scan dir does not
  #     list it (conf > env precedence — the daemon's own rule).
  write_marker "$proj" "$(date +%s)" >/dev/null
  run_status "$SB/out5.txt"
  assert_out "$SB/out5.txt" "newreg" "S26e: registered folder discovered via the conf"
}

# ------------------------------------------------- pluggable tools (LOCA-40)
# Tool categories + the required-category spawn refusal. Each scenario seeds
# ~/.config/agenty/tools.json (category → ordered tool-id list, order =
# priority) plus a fake ~/.claude.json mcpServers set (the availability
# signal — a file check, never a server launch). Without a tools.json the
# feature is inactive and every other scenario proves the legacy behaviour.
# The refusal strings are byte-parity targets: tests/go-status-parity.sh
# fixture J pins them across the oracle and the Go port.

s27_tools_refusal() {
  echo "== S27 required-category refusal — LOCA-40 =="
  new_sandbox s27
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # The config names paca as the board tool, but the machine's Claude
  # instance has no paca MCP server → project-management is unresolved.
  jq -n '{categories:{"project-management":["paca"],"design":["doop"],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"doop":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out.txt"
  assert_spawn_count 0 "S27: no session spawned while the required category is unresolved"
  assert_out "$SB/out.txt" "required category 'project-management' unresolved (paca: missing)" \
    "S27: the decision table carries the refusal reason"
  assert_out "$SB/out.txt" "new sessions refused" "S27: the reason names the consequence"
  assert_log "SPAWN REFUSED" "S27: the refusal is logged to watch.log"
  assert_state_eq "$proj" tools_refused 1 "S27: state records the active refusal"
}

s28_tools_resolved_and_fallback() {
  echo "== S28 resolved config + fallback chain — LOCA-40 =="
  new_sandbox s28
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # (a) The required category resolves (paca registered) → the spawn path is
  #     untouched: this is the regression guard against an over-eager refusal.
  jq -n '{categories:{"project-management":["paca"],"design":["doop"],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"paca":{},"doop":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out1.txt"
  assert_spawn_count 1 "S28a: a resolved required category does not block the PULL"
  assert_out "$SB/out1.txt" "spawned PULL" "S28a: the spawn proceeds"
  assert_state_empty "$proj" tools_refused "S28a: no refusal recorded in the state"
  assert_nolog "SPAWN REFUSED" "S28a: nothing refusal-ish logged"
  # (b) Fallback chain: the first tool is missing, the second registered →
  #     resolution walks the list and the required category still resolves.
  jq -n '{categories:{"project-management":["paca","playwright"],"design":["doop"],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"playwright":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "spawned PULL" \
    "S28b: the fallback tool resolves the required category (priority order walked)"
  assert_spawn_count 2 "S28b: both passes spawned exactly once each"
  assert_state_empty "$proj" tools_refused "S28b: the fallback resolves — no refusal state"
}

s29_tools_config_unreadable() {
  echo "== S29 malformed / absent categories → fail-closed refusal — LOCA-40 =="
  new_sandbox s29
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  printf '{"mcpServers":{"paca":{}}}\n' > "$SB/home/.claude.json"
  # (a) Unparseable JSON → a config error is reported, never silently ignored.
  printf '{"categories": {' > "$SB/home/.config/agenty/tools.json"
  run_watch "$SB/out1.txt"
  assert_spawn_count 0 "S29a: an unreadable config refuses spawns (fail-closed)"
  assert_out "$SB/out1.txt" "tools config unreadable" "S29a: the reason names the config error"
  assert_state_eq "$proj" tools_refused 1 "S29a: the refusal is recorded"
  # (b) Valid JSON, no categories key → the required category reads as
  #     not configured: still a refusal, with its own distinct reason.
  printf '{}' > "$SB/home/.config/agenty/tools.json"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "required category 'project-management' not configured" \
    "S29b: a missing categories block refuses with the not-configured reason"
  # (c) Wrong shape (a string where the tool list belongs) → unreadable.
  printf '{"categories":{"project-management":"paca"}}' > "$SB/home/.config/agenty/tools.json"
  run_watch "$SB/out3.txt"
  assert_out "$SB/out3.txt" "tools config unreadable" \
    "S29c: a malformed category shape refuses as unreadable"
  assert_spawn_count 0 "S29: no spawn in any of the three refusal passes"
}

# ------------------------------------- adapters registry & prompt rendering (LOCA-41)
# The prompt templates carry {{TOOLS.<category>}} placeholders; the watcher
# renders them AT SPAWN from adapters/<tool-id>/rules.md (the registry that
# replaced the hardcoded prose) against tools.json + the machine's MCP
# servers. Go-port parity for the rendered bytes: tests/go-status-parity.sh
# fixture K. The scenario stub records the spawned prompt argument verbatim
# (multi-line prompts land in KEEP_LOG as multiple physical lines — grep -F
# fragments are the assertion form).

seed_prompt_templates() { # the repo templates → the sandbox config dir (verbatim, placeholders intact)
  cp "$ROOT/templates/prompt-pull.md" "$SB/home/.config/agenty/prompt-pull.md"
  cp "$ROOT/templates/prompt-continue.md" "$SB/home/.config/agenty/prompt-continue.md"
}

s30_tools_prompt_rendered() {
  echo "== S30 rendered prompt carries the adapters prose — LOCA-41 =="
  new_sandbox s30
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  seed_prompt_templates
  jq -n '{categories:{"project-management":["paca"],"design":["doop"],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"paca":{},"doop":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out.txt"
  assert_spawn_count 1 "S30: the spawn proceeds with a resolved config"
  if grep -qF "## Design Tool — doop" "$KEEP_LOG" 2>/dev/null; then
    ok "S30: the design block rendered from adapters/doop/rules.md"
  else
    bad "S30: the spawned prompt is missing the doop adapter prose"
  fi
  if grep -qF "BOARD ACCESS: use the paca MCP tools" "$KEEP_LOG" 2>/dev/null; then
    ok "S30: the board block rendered from adapters/paca/rules.md"
  else
    bad "S30: the spawned prompt is missing the paca adapter prose"
  fi
  if grep -qF "{{TOOLS." "$KEEP_LOG" 2>/dev/null; then
    bad "S30: a {{TOOLS.*}} placeholder survived into the spawned prompt"
  else
    ok "S30: no placeholder left unrendered"
  fi
}

s31_tools_empty_optional_omits() {
  echo "== S31 empty optional category omits its block — LOCA-41 =="
  new_sandbox s31
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  seed_prompt_templates
  jq -n '{categories:{"project-management":["paca"],"design":[],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"paca":{},"doop":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out.txt"
  assert_spawn_count 1 "S31: the spawn proceeds (design is optional)"
  if grep -qF "## Design Tool — doop" "$KEEP_LOG" 2>/dev/null; then
    bad "S31: the empty optional category still rendered a block"
  else
    ok "S31: the empty optional category omits its block"
  fi
  if grep -qF "BOARD ACCESS: use the paca MCP tools" "$KEEP_LOG" 2>/dev/null; then
    ok "S31: the resolved category still renders"
  else
    bad "S31: the resolved project-management block went missing too"
  fi
  if grep -qF "{{TOOLS." "$KEEP_LOG" 2>/dev/null; then
    bad "S31: a {{TOOLS.*}} placeholder survived into the spawned prompt"
  else
    ok "S31: no placeholder left unrendered"
  fi
}

s32_tools_refusal_beats_render() {
  echo "== S32 required refusal with placeholder prompts — LOCA-41 =="
  new_sandbox s32
  local proj now
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  seed_prompt_templates
  # paca named as the board tool but NOT registered → the required category
  # is unresolved. The refusal gate must still win: no spawn, no rendering.
  jq -n '{categories:{"project-management":["paca"],"design":["doop"],"browser":[]}}' \
    > "$SB/home/.config/agenty/tools.json"
  printf '{"mcpServers":{"doop":{}}}\n' > "$SB/home/.claude.json"
  run_watch "$SB/out.txt"
  assert_spawn_count 0 "S32: the required-category refusal still blocks the spawn"
  assert_log "SPAWN REFUSED" "S32: the refusal is logged"
  if [[ -s "$KEEP_LOG" ]]; then
    bad "S32: a prompt reached the stub although the spawn was refused"
  else
    ok "S32: nothing was rendered or delivered on a refused spawn"
  fi
}

# S33–S35 — the non-claude stub adapter end to end (LOCA-67). These drive the
# GO binary (run_watch_go) against the plugin-only stub registry: the bash
# oracle has no agent-adapter support, so a foreign adapter can only reach the
# Go watcher. What the family proves — the watcher's operations are
# capability-driven, never claude-shaped:
#   S33  spawn → ready → idle-reclaim (Monitor C) → CONTINUE rotate on a
#        foreign REPL, with the stub's OWN ready/proc/idle/conv facts and its
#        own conversation-log layout (no claude directory anywhere)
#   S34  the degraded adapter (required keys only): never fakes ready, never
#        claims verify, the skipped verify is LOGGED, the busy-REPL guard is
#        the safety net — every missing capability degrades honestly
#   S35  ready declared but NO conv-log-dir: the verify skip is logged once
#        (AC#3) and the failure ERROR names the missing capability instead of
#        promising a stuck-guard reclaim that cannot see this adapter
# All three SKIP cleanly with no Go toolchain (the gate stays green on hosts
# without one — same semantics as the parity harnesses).

s33_nonclaude_stub_e2e() {
  echo "== S33 non-claude stub adapter: spawn → ready → idle reclaim → CONTINUE rotate (LOCA-67) =="
  if ! ensure_go_bin; then skipnote "s33_nonclaude_stub_e2e" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s33
  local proj now sess rec conv esc n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  esc="${proj//\//-}"
  conv="$SB/home/.stub-agent/sessions/$esc/fakesess.jsonl"
  make_stub_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry full
  rec="$SB/prompts-received.log"
  # busy=0: the fake turns its turn over instantly, so the REPL sits at its
  # idle screen (λ on pane line 22 — the 3rd-from-bottom geometry the idle
  # probe windows) by the time the next pass looks at it.
  make_stub_repl record 0 "$rec" "$conv"
  # ---- pass 1: PULL spawn, interactive, verified through the STUB's conv log
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn on the stub adapter"
  sess=$(sed -n 's/^session=//p' "$proj/.agenty-session")
  assert_sess_alive "$sess" "the stub REPL session is alive"
  assert_log "REPL ready" "the stub's ready-pattern confirmed the REPL"
  assert_log "MCP settle skipped" "no MCP cache declared → one honest skip line"
  assert_log "typed + VERIFIED" "submission verified through the stub's conv-log-dir"
  assert_nolog "submission verify skipped" "conv-log-dir IS declared → the verify runs, never skipped"
  assert_no_out "$SB/out.txt" "observing with the compiled-in claude-code defaults" "the registry resolved — no fallback to claude defaults"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "the PULL prompt reached the stub REPL exactly once"
  else
    bad "expected the prompt once, got $n received line(s) in $rec"
  fi
  assert_spawn_count 1 "pass 1 spawned exactly once"
  # ---- pass 2: idle at the REPL + conversation quiet → Monitor C recovery.
  # Age the conversation files past the 1-minute quiet window (the fingerprint
  # is size+name only — touch leaves it intact, so the did-work check still
  # sees the post-spawn change).
  find "$SB/home/.stub-agent/sessions" -name '*.jsonl' -exec touch -d '2 minutes ago' {} +
  run_watch_go "$SB/out2.txt" WATCH_NEW_SESSION_MODE= WATCH_INTERRUPT_MIN=1
  assert_log "INTERRUPTED session detected" "Monitor C fired on the foreign REPL (proc-pattern matched python3)"
  assert_sess_gone "$sess" "the idle stub session was killed"
  if [[ -f "$proj/HANDOFF.md" ]]; then ok "recovery HANDOFF.md written"; else bad "no recovery HANDOFF.md at $proj/HANDOFF.md"; fi
  assert_spawn_count 1 "pass 2 recovered without spawning"
  # ---- pass 3: the recovery handoff rotates the next session in as CONTINUE
  run_watch_go "$SB/out3.txt" WATCH_NEW_SESSION_MODE= WATCH_INTERRUPT_MIN=1
  assert_out "$SB/out3.txt" "spawned CONTINUE" "decision: CONTINUE spawn from the recovery handoff"
  assert_spawn_count 2 "pass 3 spawned exactly once more"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 2 ]] && sed -n '2p' "$rec" | grep -qF "previous session left HANDOFF"; then
    ok "the CONTINUE prompt was typed into the stub REPL"
  else
    bad "expected the CONTINUE prompt as received line 2, got $n line(s) in $rec"
  fi
  assert_sess_alive "$sess" "the CONTINUE session is alive (same derived name)"
}

s34_degraded_stub_never_fakes() {
  echo "== S34 degraded stub adapter (required keys only) — every operation degrades honestly (LOCA-67) =="
  if ! ensure_go_bin; then skipnote "s34_degraded_stub_never_fakes" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s34
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry degraded
  rec="$SB/prompts-received.log"
  make_stub_repl record 0 "$rec" ""
  # One pass, ~65 s: the 5 s baseline, the full 30 s ready loop (no
  # ready-pattern → never "ready"), attempt 1's 10 s pre-Enter wait + 15 s
  # verify window, then the busy-REPL guard (replReady never true → the
  # session reads as mid-turn, so the prompt is treated as submitted).
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  assert_log "REPL not confirmed ready" "no ready-pattern → never fakes ready"
  assert_log "MCP settle skipped" "no MCP cache declared → one honest skip line"
  assert_log "submission verify skipped" "no conv-log-dir → the skipped verify is LOGGED, not silent (AC#3)"
  assert_log "REPL is BUSY" "the busy-REPL guard stays the safety net"
  assert_nolog "typed + VERIFIED" "a degraded adapter never claims verification"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "the prompt reached the stub REPL exactly once" \
    || bad "prompt reached the REPL $n times — expected exactly 1"
}

s35_verify_skip_logged() {
  echo "== S35 stub adapter declares ready but no conv-log-dir → the verify skip is logged, the failure is honest (LOCA-67) =="
  if ! ensure_go_bin; then skipnote "s35_verify_skip_logged" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s35
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry readyonly
  rec="$SB/prompts-received.log"
  make_stub_repl record 0 "$rec" ""
  # One pass, ~55 s: the ready pattern confirms instantly, but with no
  # conv-log-dir the verify has no evidence and the busy guard can never fire
  # (the REPL sits at its idle screen) → all 3 attempts run out (attempt 2
  # re-Enters the empty box — the recorded empty line pins that) and the
  # ERROR must name the missing capability, not promise a stuck-guard
  # reclaim that cannot see this adapter.
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  assert_log "REPL ready" "ready-pattern confirmed the REPL"
  assert_log "submission verify skipped" "the skipped verify is LOGGED, not silent (AC#3)"
  assert_log "prompt not confirmed submitted after 3 attempts" "the failure is reported"
  assert_nolog "stuck-session guard (Monitor A) will reclaim" "no false claim about a guard that cannot see this adapter"
  assert_nolog "typed + VERIFIED" "nothing claims verification"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 3 ]] && sed -n '1p;3p' "$rec" | grep -qF "Check this project"; then
    ok "the prompt was typed once per attempt (3 attempts, attempt 2 a bare re-Enter)"
  else
    bad "expected 3 typed lines (1 and 3 carrying the prompt), got $n in $rec"
  fi
}

# S36–S38 — the watcher probes the RESOLVED endpoint (LOCA-74). The registry
# (endpoints.json in the sandbox HOME) decides the engine; run_watch_registry
# omits the AGENTY_VLLM_URL pin so the resolve path runs (the override would
# short-circuit it before the file is read). What the family proves — the
# honesty rule from LOCA-67, applied to the engine:
#   S36  an openai-flavor endpoint (reachable via /v1/models, NO /metrics):
#        the capacity gate falls back to the CONFIGURED cap with a LOGGED
#        skip, the header and the decision line name the endpoint id, and no
#        vLLM-shaped fact is ever claimed for it (never a fake busy=0)
#   S37  an anthropic-flavor endpoint: reachability is a connect check only —
#        the status shows *unprobed*, never an invented probe result
#   S38  a seeded registry whose only candidate is unreachable: the watcher is
#        an OBSERVATION surface — it warns (naming the candidate and why),
#        falls back to the compiled-in default and never dies
# All three SKIP cleanly with no Go toolchain (same semantics as S33–S35).

s36_endpoint_no_metrics_logged_skip() {
  echo "== S36 endpoint without /metrics → logged skip + configured cap (LOCA-74) =="
  if ! ensure_go_bin; then skipnote "s36_endpoint_no_metrics_logged_skip" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s36
  local proj now
  proj=$(new_project alpha)
  now=$(date +%s)
  write_marker "$proj" $((now - 600)) >/dev/null   # stale session marker:
                                        # discovery + PULL decision (S01's shape)
  write_metrics 0 0   # present but UNREAD: the openai profile declares no
                      # metrics path — if the watcher reads it anyway, the
                      # assertions below catch the fabricated facts.
  write_models
  board_fixtures work
  write_boardmap "$proj"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Remote gateway","flavor":"openai","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_watch_registry "$SB/out.txt" WATCH_MAX_SESSIONS_FALLBACK=5
  # the status header names the resolved endpoint and degrades honestly
  assert_out "$SB/out.txt" "endpoint=gw" "the status header names the resolved endpoint id"
  assert_out "$SB/out.txt" "metrics unavailable — using configured cap" "the header shows metrics unavailable, never a fabricated metric"
  assert_out "$SB/out.txt" "cap=5" "the capacity gate falls back to the configured cap"
  # the skipped read is LOGGED (once per run) and the cap line says why
  assert_log "endpoint gw (openai): metrics unavailable — capacity gate falls back to the configured cap" "the skipped metrics read is logged"
  assert_log "concurrency cap -> 5 session(s) (endpoint gw: no metrics (flavor openai), using configured cap)" "the cap line names the fallback source"
  # the decision line names the endpoint instead of a fabricated busy count
  assert_out "$SB/out.txt" "spawned PULL" "the PULL decision still renders"
  assert_out "$SB/out.txt" "endpoint gw, load unmeasured" "the decision line names the endpoint, load unmeasured"
  assert_no_out "$SB/out.txt" "busy 0/" "never a fake busy=0 anywhere in the output"
  assert_no_out "$SB/out.txt" "kv_cache_max_concurrency" "no vLLM-shaped metric is claimed for a flavor without metrics"
  assert_spawn_count 1 "the spawn ran through the stub wrapper once"
}

s37_anthropic_unprobed() {
  echo "== S37 anthropic endpoint → *unprobed*, never an invented probe result (LOCA-74) =="
  if ! ensure_go_bin; then skipnote "s37_anthropic_unprobed" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s37
  local proj now
  proj=$(new_project alpha)
  now=$(date +%s)
  write_marker "$proj" $((now - 600)) >/dev/null   # stale session marker:
                                        # discovery + PULL decision (S01's shape)
  write_metrics 0 0   # present but UNREAD: the anthropic profile declares no
                      # metrics path and no HTTP probe at all.
  board_fixtures work
  write_boardmap "$proj"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"candidates":["ant"],"selected":"ant","endpoints":{"ant":{"name":"Anthropic API","flavor":"anthropic","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_watch_registry "$SB/out.txt" WATCH_MAX_SESSIONS_FALLBACK=4
  assert_out "$SB/out.txt" "endpoint=ant" "the status header names the resolved endpoint id"
  assert_out "$SB/out.txt" "unprobed — using configured cap" "the header shows *unprobed* for a connect-only flavor"
  assert_out "$SB/out.txt" "cap=4" "the capacity gate falls back to the configured cap"
  assert_log "endpoint ant (anthropic): metrics unavailable — capacity gate falls back to the configured cap" "the skipped probe is logged"
  assert_out "$SB/out.txt" "spawned PULL" "the PULL decision still renders"
  assert_out "$SB/out.txt" "endpoint ant, load unmeasured" "the decision line names the endpoint, load unmeasured"
  assert_no_out "$SB/out.txt" "busy 0/" "never an invented busy count"
  assert_no_out "$SB/out.txt" "kv_cache_max_concurrency" "no vLLM-shaped metric is claimed"
  assert_spawn_count 1 "the spawn ran through the stub wrapper once"
}

s38_endpoint_refusal_falls_back() {
  echo "== S38 seeded registry, nothing reachable → warn + fall back, never die (LOCA-74) =="
  if ! ensure_go_bin; then skipnote "s38_endpoint_refusal_falls_back" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s38
  # NO project on purpose: the assertions are about the engine surface only.
  # An empty scan dir keeps every decision out of the picture, so the fallback
  # probe (the compiled-in default's /metrics — outcome not asserted) cannot
  # move a single check. Port 1 is guaranteed-closed: the candidate probe is
  # a fast, hermetic connection refusal.
  cat > "$SB/home/.config/agenty/endpoints.json" <<'EOF'
{"candidates":["dead"],"selected":"dead","endpoints":{"dead":{"name":"Dead gateway","flavor":"openai","base_url":"http://127.0.0.1:1","api_key_env":"","model":""}}}
EOF
  run_watch_registry "$SB/out.txt"
  assert_out "$SB/out.txt" "endpoint resolution refused" "the refusal is announced (observation surface: warn, never die)"
  assert_out "$SB/out.txt" "dead (unreachable" "the refusal names every candidate and why"
  assert_out "$SB/out.txt" "falling back to http://localhost:8000" "the fallback is the compiled-in default"
  assert_out "$SB/out.txt" "agenty watch —" "the status table still renders"
  assert_no_out "$SB/out.txt" "endpoint=" "no endpoint id is invented when nothing resolved"
  assert_no_out "$SB/out.txt" "spawned" "an empty scan dir decides nothing"
}

# S39 — the degraded adapter's LIVE session is never reclaimed as a zombie
# (LOCA-82). "Cannot judge" is not "EXITED": an adapter that declares no
# proc-pattern gives the process tree nothing to match, so session_state's
# "no matching process" is absence of evidence, not evidence of death — and
# Monitor B must not fire the reclaim on it (it would destroy a REPL that is
# alive, possibly mid-turn). Two passes on the S34 stub: spawn, then the SAME
# live session is looked at again — the spawn cooldown is pinned so pass 2
# cannot spawn a replacement and the only decision under test is the reclaim.
# The session must survive and the skipped reclaim must be LOGGED (the
# LOCA-67 honest-degradation pattern), never "reclaimed zombie session".
s39_degraded_no_zombie_reclaim() {
  echo "== S39 degraded stub adapter — a live session survives two passes, never reclaimed as a zombie (LOCA-82) =="
  if ! ensure_go_bin; then skipnote "s39_degraded_no_zombie_reclaim" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s39
  local proj now rec sess
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry degraded
  rec="$SB/prompts-received.log"
  make_stub_repl record 0 "$rec" ""
  # ---- pass 1: the PULL spawn (the degraded adapter's spawn path, as S34)
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  sess=$(sed -n 's/^session=//p' "$proj/.agenty-session")
  assert_sess_alive "$sess" "the stub REPL session is alive after the spawn"
  # ---- pass 2: the SAME live session, looked at again. The spawn cooldown is
  # pinned high so pass 2 cannot spawn a replacement and the only decision
  # under test is Monitor B's reclaim: with no proc-pattern the process tree
  # has nothing to match, so the session must SURVIVE and the skip must be
  # logged — a proc-pattern'd adapter (S33's stub) still reclaims honestly.
  run_watch_go "$SB/out2.txt" WATCH_NEW_SESSION_MODE= WATCH_SPAWN_COOLDOWN=3600
  assert_sess_alive "$sess" "the live session survives the second pass (no proc-pattern → cannot judge → no reclaim)"
  assert_nolog "reclaimed zombie session" "the live session was not logged as a reclaimed zombie"
  assert_log "zombie reclaim skipped" "the skipped reclaim is LOGGED, not silent (LOCA-67 pattern)"
}

# S40 — the custom-watchers engine gate consumes the endpoint registry
# (LOCA-83). cwEngineReachable used to GET {configured-URL}/metrics — a
# vLLM-shaped read that ignores the registry entirely: with the registry
# pointing at an openai endpoint (no /metrics at all) the gate judged the
# machine by a URL the registry never named. The fix reuses LOCA-74's engine
# contract (resolveEngineProbe — ONE resolve call per run) and judges
# reachability by the profile's FIELDS: the probe path when there is one,
# else a TCP dial.
#
# The discriminator is the stub's REQUEST LOG — the only observation of which
# path the gate probed. Part 1's openai endpoint serves /v1/models (200) and
# NO /metrics (the control file is absent → 500), so the ONLY way a due
# watcher spawns is a probe of the registry's endpoint at /v1/models: a
# hardcoded /metrics read can never succeed against it, and the pre-fix code
# never even reaches the stub (it reads the configured default URL — on a box
# with a live engine there that wrongly reads "up", which is exactly the
# silent misjudgment this scenario pins). Part 2 pins the other field branch:
# the anthropic profile declares no HTTP probe, so reachability is a TCP dial
# of the endpoint's host (its spawn assertion goes red when the dial branch
# breaks, or on a box with no engine at the registry's URL).
s40_cw_engine_consumes_registry() {
  echo "== S40 custom-watchers engine gate consumes the endpoint registry (LOCA-83) =="
  if ! ensure_go_bin; then skipnote "s40_cw_engine_consumes_registry" "$GO_BUILD_NOTE"; return 0; fi
  local now wdir sdir proj
  # ---- part 1: the openai endpoint — reachability via the profile's probe path
  new_sandbox s40
  write_models                 # /v1/models → 200; NO metrics.txt → /metrics → 500
  wdir="$SB/home/.config/agenty/watchers.d"
  sdir="$SB/home/.local/state/agenty/watchers"
  mkdir -p "$wdir" "$sdir"
  proj=$(new_project alpha)
  now=$(date +%s)
  cat > "$wdir/nightly.conf" <<EOF
ENABLED=1
SCHEDULE=1m
DIR=$proj
EOF
  printf 'do the nightly digest\n' > "$wdir/nightly.prompt.md"
  # due without waiting: the anchor (created) is 10 minutes old, SCHEDULE=1m
  printf '{"created": %d}\n' "$((now - 600))" > "$sdir/nightly.json"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Remote gateway","flavor":"openai","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_cw_check_due "$SB/out.txt"
  # the gate probed the REGISTRY's endpoint — at the profile's probe path,
  # never at a hardcoded /metrics (the request log is the only witness)
  if grep -qxF '/v1/models' "$SUITE/live/requests.log" 2>/dev/null; then
    ok "the engine check probed the registry's endpoint at /v1/models"
  else
    bad "the engine check never probed the registry endpoint's /v1/models (live dir: $(ls "$SUITE/live" 2>/dev/null | tr '\n' ' '))"
  fi
  if grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "the engine check read a hardcoded /metrics — the vLLM-shaped assumption is back"
  else
    ok "no hardcoded /metrics read anywhere in the run"
  fi
  assert_spawn_count 1 "the due watcher spawned through the stub wrapper"
  if grep -qF '"session":"agcw-nightly-' "$sdir/nightly.json" 2>/dev/null; then
    ok "the state records the custom-watcher spawn"
  else
    bad "the state does not record the spawn: $(cat "$sdir/nightly.json" 2>/dev/null)"
  fi
  if grep -qF "spawn rc=0" "$sdir/nightly.log" 2>/dev/null; then
    ok "the spawn is logged in the watcher's log"
  else
    bad "the watcher log missing 'spawn rc=0': $(cat "$sdir/nightly.log" 2>/dev/null)"
  fi
  if grep -qF "engine unreachable" "$sdir/nightly.log" 2>/dev/null; then
    bad "the gate logged 'engine unreachable' for a reachable registry endpoint"
  else
    ok "no bogus 'engine unreachable' skip"
  fi
  # ---- part 2: the anthropic endpoint — reachability is a TCP dial (no HTTP)
  new_sandbox s40b
  wdir="$SB/home/.config/agenty/watchers.d"
  sdir="$SB/home/.local/state/agenty/watchers"
  mkdir -p "$wdir" "$sdir"
  proj=$(new_project alpha)
  cat > "$wdir/digger.conf" <<EOF
ENABLED=1
SCHEDULE=1m
DIR=$proj
EOF
  printf 'do the digging\n' > "$wdir/digger.prompt.md"
  printf '{"created": %d}\n' "$((now - 600))" > "$sdir/digger.json"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"candidates":["ant"],"selected":"ant","endpoints":{"ant":{"name":"Anthropic API","flavor":"anthropic","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_cw_check_due "$SB/out2.txt"
  assert_spawn_count 1 "the anthropic endpoint's dial reads reachable — the due watcher spawns"
  if grep -qF '"session":"agcw-digger-' "$sdir/digger.json" 2>/dev/null; then
    ok "the dial-path spawn is recorded in the state"
  else
    bad "the state does not record the dial-path spawn: $(cat "$sdir/digger.json" 2>/dev/null)"
  fi
}

# S41 — a degraded adapter's replacement spawn must not treat "cannot judge"
# as "no live session" (LOCA-84; the spawn-side sibling of S39/LOCA-82).
# Pass 1 spawns the live session (NONE — tmux has-session is direct evidence,
# so even a degraded adapter spawns). Pass 2 looks at the SAME live session
# again: the degraded adapter (no proc-pattern) reports EXITED — absence of
# evidence, not evidence of death — and the spawn cooldown is long past (base
# WATCH_SPAWN_COOLDOWN=0). The replacement spawn (PULL here) must be SKIPPED
# with one honest log line and the stub wrapper must NOT be invoked a second
# time: in production the wrapper's live-session pre-check attaches and
# reports with rc=0, so a replacement attempt records a FALSE spawn success
# every cooldown period and, in interactive mode, types the prompt into the
# live pane. Pass 3 (a fast re-poll) pins the once-per-episode logging — a
# skipped spawn is noted once, never spammed into watch.log.
s41_degraded_no_replacement_spawn() {
  echo "== S41 degraded stub adapter — a live session is never replacement-spawned across the cooldown (LOCA-84) =="
  if ! ensure_go_bin; then skipnote "s41_degraded_no_replacement_spawn" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s41
  local proj now sess rec lf n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry degraded
  rec="$SB/prompts-received.log"
  make_stub_repl record 0 "$rec" ""
  # ---- pass 1: the PULL spawn creates the live session (NONE — direct
  # evidence, so the spawn proceeds even under a degraded adapter).
  run_watch_go "$SB/out.txt"
  sess=$(sed -n 's/^session=//p' "$proj/.agenty-session")
  assert_sess_alive "$sess" "the stub REPL session is alive after the spawn"
  # ---- pass 2: the SAME live session, EXITED under the degraded adapter,
  # cooldown elapsed → the replacement spawn is skipped, never attempted.
  run_watch_go "$SB/out2.txt"
  assert_sess_alive "$sess" "the live session survives the second pass (no proc-pattern → cannot judge → no replacement)"
  assert_log "replacement spawn skipped" "the skipped replacement spawn is LOGGED, not silent (LOCA-84, LOCA-67 pattern)"
  assert_spawn_count 1 "the replacement spawn was never attempted (stub invoked once across passes 1–2)"
  # ---- pass 3: a fast re-poll — the skip stays logged exactly once.
  run_watch_go "$SB/out3.txt"
  assert_spawn_count 1 "pass 3 spawns nothing either (stub still invoked exactly once)"
  lf="$SB/home/.local/state/agenty/watch.log"
  n=$(grep -cF "replacement spawn skipped" "$lf" 2>/dev/null || true); n=${n:-0}
  if [[ "$n" == "1" ]]; then
    ok "the skip is logged exactly once per session episode (no watch.log spam)"
  else
    bad "the skip was logged $n times — expected 1 (once per episode)"
  fi
}

# S42–S43 — the watcher under instance: harness (LOCA-108, the cloud-LLM
# toggle's observation half). Under harness the agent's own subscription serves
# the sessions: there is NO engine to probe, so the watcher must neither block
# spawns on a probe that can never succeed (a fake gate) nor invent engine
# facts (the LOCA-74 honesty rule). What the family proves:
#   S42  a seeded harness config (catalog present, waiting untouched) spawns
#        and observes with ZERO engine probes, no spawn blocking, the skips
#        LOGGED, and the status header / decision line naming the instance —
#        never an endpoint id, never a busy count, never a kv metric
#   S43  the custom-watchers engine gate does not apply under harness: a due
#        watcher spawns, the non-application is journaled, no bogus "engine
#        unreachable" skip, and again zero engine probes
# Both SKIP cleanly with no Go toolchain (same semantics as S36–S38).

s42_harness_honest_observation() {
  echo "== S42 harness instance → zero engine probes, no spawn blocking, logged skips (LOCA-108) =="
  if ! ensure_go_bin; then skipnote "s42_harness_honest_observation" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s42
  local proj now
  proj=$(new_project alpha)
  now=$(date +%s)
  write_marker "$proj" $((now - 600)) >/dev/null   # stale session marker:
                                        # discovery + PULL decision (S01's shape)
  write_metrics 0 0   # present but UNREAD under harness: if the watcher
                      # probes the engine anyway, the request log catches it
  write_models         # arms the /v1/models trap for the waiting catalog
  board_fixtures work
  write_boardmap "$proj"
  # The catalog waits untouched under harness (the switch never rewrites it):
  # a valid, REACHABLE candidate — if the watcher resolved or probed it, the
  # request log and the endpoint assertions below both go red.
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"instance":"harness","candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Remote gateway","flavor":"openai","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_watch_registry "$SB/out.txt" WATCH_MAX_SESSIONS_FALLBACK=5
  # the spawn is NOT blocked on an engine that will never be probed
  assert_spawn_count 1 "the session spawned under harness — no fake gate"
  # the skips are LOGGED, never invented zeros (LOCA-74 honesty rule)
  assert_log "instance harness: no engine to probe — capacity gate falls back to the configured cap" "the capacity-gate skip is logged"
  assert_log "concurrency cap -> 5 session(s) (instance harness: no engine to probe, using configured cap)" "the cap line names the fallback"
  assert_log "engine-reachability spawn gate does not apply" "the spawn-gate bypass is logged"
  # the status header and the decision line name the instance, no probe facts
  assert_out "$SB/out.txt" "instance=harness" "the status header names the instance"
  assert_out "$SB/out.txt" "no engine to probe — using configured cap" "the header's bracket is honest"
  assert_out "$SB/out.txt" "spawned PULL" "the PULL decision still renders"
  assert_out "$SB/out.txt" "instance harness, no engine to measure" "the decision line names the instance"
  assert_no_out "$SB/out.txt" "endpoint=" "no endpoint id is named under harness"
  assert_no_out "$SB/out.txt" "vllm=" "no engine URL is named under harness"
  assert_no_out "$SB/out.txt" "busy 0/" "never a fake busy count"
  assert_no_out "$SB/out.txt" "kv_cache_max_concurrency" "no vLLM-shaped metric is claimed"
  assert_no_out "$SB/out.txt" "metrics unavailable" "harness does not pretend metrics are merely unavailable"
  # zero engine probes: the request log is the only witness (board calls ride
  # the same stub under /api/... — engine paths are /metrics and /v1/models)
  if grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "S42: the watcher read /metrics under harness — a probe that must not happen"
  else
    ok "S42: no /metrics read anywhere under harness"
  fi
  if grep -qxF '/v1/models' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "S42: the watcher probed /v1/models under harness — a probe that must not happen"
  else
    ok "S42: no /v1/models probe anywhere under harness"
  fi
}

s43_harness_cw_gate_bypass() {
  echo "== S43 harness instance → the custom-watchers engine gate does not apply (LOCA-108) =="
  if ! ensure_go_bin; then skipnote "s43_harness_cw_gate_bypass" "$GO_BUILD_NOTE"; return 0; fi
  local now wdir sdir proj
  new_sandbox s43
  write_models   # arms the /v1/models trap for the waiting catalog
  wdir="$SB/home/.config/agenty/watchers.d"
  sdir="$SB/home/.local/state/agenty/watchers"
  mkdir -p "$wdir" "$sdir"
  proj=$(new_project alpha)
  now=$(date +%s)
  cat > "$wdir/nightly.conf" <<EOF
ENABLED=1
SCHEDULE=1m
DIR=$proj
EOF
  printf 'do the nightly digest\n' > "$wdir/nightly.prompt.md"
  # due without waiting: the anchor (created) is 10 minutes old, SCHEDULE=1m
  printf '{"created": %d}\n' "$((now - 600))" > "$sdir/nightly.json"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"instance":"harness","candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Remote gateway","flavor":"openai","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_cw_check_due "$SB/out.txt"
  # the due watcher SPAWNED — the engine gate did not block on an engine that
  # will never be probed (the fake gate would have skipped here)
  assert_spawn_count 1 "the due custom watcher spawned under harness"
  # the non-application is JOURNALED (the engine-note channel), never silent
  assert_out "$SB/out.txt" "engine-reachability gate does not apply" "the gate's non-application is journaled"
  if grep -qF "engine unreachable" "$sdir/nightly.log" 2>/dev/null; then
    bad "the gate logged 'engine unreachable' under harness — a fake gate is back"
  else
    ok "no bogus 'engine unreachable' skip"
  fi
  # state records the spawn
  if grep -qF '"session":"agcw-nightly-' "$sdir/nightly.json" 2>/dev/null; then
    ok "the state records the custom-watcher spawn"
  else
    bad "the state does not record the spawn: $(cat "$sdir/nightly.json" 2>/dev/null)"
  fi
  # zero engine probes — the request log is the only witness
  if grep -qxF '/v1/models' "$SUITE/live/requests.log" 2>/dev/null ||
     grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "S43: an engine probe happened under harness"
  else
    ok "S43: no engine probe anywhere under harness"
  fi
}

s44_noop_backoff_capped() {
  echo "== S44 high no-op streak → backoff capped at SpawnBackoffMax on BOTH engines (LOCA-118) =="
  # zasmeni evidence: noop_streak=61 live since Oct 28, and the Oct-28 pass
  # logged "backoff -5764607523034234880s" — the 64-bit product wrapped
  # negative, the >max clamp missed the negative, and backoff_until landed
  # in the PAST, so the no-op protection silently disabled itself exactly
  # when it was needed most. The check seeds streak 60 (→ 61 on this pass)
  # with cooldown 300 / max 1800 and requires the oracle AND the Go daemon
  # to log exactly 1800s into the FUTURE — never negative, never wrapped.
  # Low streaks stay untouched: the parity harnesses keep proving byte-for-
  # byte identity there.
  local eng out proj now
  for eng in bash go; do
    new_sandbox "s44-$eng"
    proj=$(new_project alpha); now=$(date +%s)
    # A dead session (marker present, no tmux session → Monitor B) with a
    # previously-spawned state: no commits, no handoff change → the no-op
    # record path fires.
    write_marker "$proj" $((now - 3600))
    write_metrics 0 0
    board_fixtures work
    write_boardmap "$proj"
    state_init "$proj"
    state_set "$proj" spawned_at "$((now - 3600))"
    state_set "$proj" noop_streak 60
    out="$SB/out-$eng.txt"
    if [[ "$eng" == "go" ]]; then
      if ! ensure_go_bin; then skipnote "s44_go" "$GO_BUILD_NOTE"; continue; fi
      run_watch_go "$out" WATCH_SPAWN_COOLDOWN=300
    else
      run_watch "$out" WATCH_SPAWN_COOLDOWN=300
    fi
    assert_log "backoff 1800s (streak=61)" "$eng: the no-op line logs the CAPPED backoff, not a wrapped value"
    assert_nolog "backoff -" "$eng: no negative backoff anywhere in the log"
    assert_state_num_gt "$proj" backoff_until "$now" "$eng: backoff_until lands in the FUTURE"
    assert_state_eq "$proj" noop_streak "61" "$eng: streak incremented 60 → 61"
    assert_state_eq "$proj" backoff_kind "noop" "$eng: the backoff carries the noop kind tag"
  done
}

# ------------------------------------------------- inbox drain (S45–S50)
# The watcher-tick drain of the operator-message inbox (LOCA-133, plan
# docs/PLAN-session-chat-ui.md §2.4): when the project's session sits at its
# idle footer (repl_ready), the drain injects the OLDEST queued message
# through send_text_chunked wrapped in the marker protocol
# `[operator message — read and keep in mind] … [/operator message]`,
# verifies it with conv_prompt_fresh (the spawn verify's machinery, with the
# LOCA-11 busy-REPL guard), and stamps the message delivered. Mid-turn the
# message simply stays queued until the next idle boundary. Go-only feature
# (the bash oracle gets no drain — the parity harnesses stay green because
# their fixtures hold no inbox), so every scenario here runs via
# run_watch_go. These are red until the drain exists (TDD, written first).

s45_drain_idle_delivery() {
  echo "== S45 drain: idle REPL gets the queued message — injected, verified, stamped (LOCA-133) =="
  if ! ensure_go_bin; then skipnote "s45_drain_idle_delivery" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s45
  local proj now sess rec mid esc n
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  # wrap + busy=3: the fake writes the wrapped conv entry the moment Enter
  # lands, so the verify succeeds on the first poll.
  sess=$(make_drain_session "$proj" $((now - 60)) wrap 3 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  # Watcher-owned (external=0): the spawn record matches the marker start —
  # the drain acts on the watcher's own sessions only.
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  mid=$(seed_message "$proj" "keep the tests green")
  esc="${proj//\//-}"
  run_watch_go "$SB/out.txt"
  # The message reached the REPL exactly once, marker-wrapped, one line.
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 1 ]] && grep -qF "[operator message — read and keep in mind] keep the tests green [/operator message]" "$rec"; then
    ok "the queued message was injected once, marker-wrapped, at the idle boundary"
  else
    bad "expected the marker-wrapped message exactly once in $rec (got $n line(s))"
    sed 's/^/    | /' "$rec" 2>/dev/null | head -n 4
  fi
  # The stamp transition: queued → delivered + an RFC3339 stamp.
  if grep -q '"state":"delivered"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" \
     && grep -qE '"delivered":"[0-9]{4}-' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message stamped delivered with an RFC3339 stamp"
  else
    bad "message not stamped delivered:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
  # Audit trail: the delivery is logged BEFORE the send and again on success
  # (the ui_steer audit-before-action discipline, drain side).
  assert_log "message: delivering $mid" "delivery audit line precedes the injection"
  assert_log "conv-log freshness confirmed" "delivery success audit line"
  assert_nolog "not confirmed" "no false unconfirmed line after a verified delivery"
  # The decision table carries the delivery.
  assert_out "$SB/out.txt" "delivered operator message" "decision table reports the delivery"
}

s46_drain_busy_queues() {
  echo "== S46 drain: mid-turn message stays queued — nothing injected, no stamp (LOCA-133) =="
  if ! ensure_go_bin; then skipnote "s46_drain_busy_queues" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s46
  local proj now sess rec mid esc
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  # silent + busy=30: once a line lands the fake shows the BUSY screen (no
  # idle footer) for 30 s — the mid-turn shape the drain must wait out.
  sess=$(make_drain_session "$proj" $((now - 60)) silent 30 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  # Start a turn by hand — the operator's own keystroke; the watcher must
  # not inject into a running turn.
  tmux_iso send-keys -t "$sess" "operator probe" Enter
  sleep 1
  mid=$(seed_message "$proj" "queue me for the boundary")
  esc="${proj//\//-}"
  run_watch_go "$SB/out1.txt"
  run_watch_go "$SB/out2.txt"
  if grep -qF "queue me for the boundary" "$rec" 2>/dev/null; then
    bad "the drain injected into a BUSY REPL — the message must wait for the idle boundary"
  else
    ok "busy REPL: no injection across two passes"
  fi
  if grep -q '"state":"queued"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message still queued (no false delivered stamp)"
  else
    bad "message was changed while the REPL was busy:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
  assert_nolog "message: delivering" "no delivery audit while the turn runs"
  assert_nolog "stamped delivered" "no stamp while the turn runs"
  # The decision table keeps its honest RUNNING note — the drain is silent.
  assert_out "$SB/out1.txt" "running — no fresh/unconsumed handoff/done/mcp marker" "pass 1: plain RUNNING note"
  assert_out "$SB/out2.txt" "running — no fresh/unconsumed handoff/done/mcp marker" "pass 2: still the plain RUNNING note"
}

s47_drain_verify_busy_guard() {
  echo "== S47 drain: inconclusive verify + busy REPL → treated as received, stamped (LOCA-133) =="
  if ! ensure_go_bin; then skipnote "s47_drain_verify_busy_guard" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s47
  local proj now sess rec mid esc n
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  # silent + busy=25: no conv entry is EVER written (the verify can never
  # succeed) and the busy phase outlasts the 15 s verify window — when the
  # guard checks, the REPL is mid-turn: Enter was received (LOCA-11's shape,
  # now on the drain side).
  sess=$(make_drain_session "$proj" $((now - 60)) silent 25 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  mid=$(seed_message "$proj" "mid-turn guidance")
  esc="${proj//\//-}"
  run_watch_go "$SB/out.txt"
  if grep -qF "[operator message — read and keep in mind] mid-turn guidance [/operator message]" "$rec" 2>/dev/null; then
    ok "the message reached the busy REPL"
  else
    bad "nothing reached the REPL: $rec"
  fi
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "injected exactly once (no duplicate re-type)" \
    || bad "injected $n times — expected exactly 1"
  assert_log "REPL is BUSY" "busy-REPL guard fired on the inconclusive verify"
  assert_log "stamped delivered" "the guard stamps delivered (received, not lost)"
  if grep -q '"state":"delivered"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message file stamped delivered"
  else
    bad "message not stamped after the busy-guard verdict:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
}

s48_drain_unconfirmed_stays_queued() {
  echo "== S48 drain: no evidence + idle REPL → NOT confirmed, message stays queued (LOCA-133) =="
  if ! ensure_go_bin; then skipnote "s48_drain_unconfirmed_stays_queued" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s48
  local proj now sess rec mid esc n
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  # silent + busy=0: the fake never writes a conv entry AND returns to its
  # idle footer right after the turn — when the 15 s verify window expires
  # the REPL is IDLE, so the busy guard cannot fire: the honest verdict is
  # "not confirmed" and the message stays queued for the next pass.
  sess=$(make_drain_session "$proj" $((now - 60)) silent 0 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  mid=$(seed_message "$proj" "verify me honestly")
  esc="${proj//\//-}"
  run_watch_go "$SB/out.txt"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "the message was attempted exactly once" \
    || bad "the message reached the REPL $n times — expected exactly 1"
  assert_log "not confirmed received" "the honest unconfirmed verdict"
  assert_nolog "stamped delivered" "no false stamp without evidence"
  assert_nolog "REPL is BUSY" "the busy guard did NOT fire on an idle REPL"
  if grep -q '"state":"queued"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message still queued for the next pass"
  else
    bad "message was stamped without evidence:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
}

# LOCA-135 — the live failure the drain must never repeat. The real claude
# pane carries the READY FOOTER at ALL times (persistent chrome), so
# replReady() cannot see mid-turn: the old drain injected into a running
# turn, found no conv-log evidence (a mid-turn injection is never flushed
# as a user line during the turn), never fired its busy guard (the footer
# matched anyway), claimed "the REPL is idle" in the audit — and re-injected
# on EVERY watcher pass for the whole turn. The midturn fixture mode
# reproduces that exact shape: busy content next to the same footer, conv
# log silent. Red until the drain gates on a TRUE busy signal (TDD).
s49_drain_midturn_no_reflood() {
  echo "== S49 drain: mid-turn with an always-on footer — one injection at the boundary, busy-path stamp, no reflood (LOCA-135) =="
  if ! ensure_go_bin; then skipnote "s49_drain_midturn_no_reflood" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s49
  local proj now sess rec mid esc i n
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  # midturn + busy=20: the operator's probe turn AND the drain's own injected
  # turn both outlast the 15 s verify window, and the conv log stays silent —
  # the busy-path stamp is the only honest verdict at the boundary.
  sess=$(make_drain_session "$proj" $((now - 60)) midturn 20 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  # The operator starts a turn by hand — the pane now shows busy content
  # next to the always-on footer: the exact live mid-turn shape.
  tmux_iso send-keys -t "$sess" "operator probe" Enter
  sleep 1
  mid=$(seed_message "$proj" "wait for the boundary")
  esc="${proj//\//-}"
  # Pass 1 (mid-turn): the drain must WAIT — no injection, no delivery
  # audit, and never the false "the REPL is idle" claim (the footer was on
  # screen, but a turn was running).
  run_watch_go "$SB/out1.txt"
  if grep -qF "wait for the boundary" "$rec" 2>/dev/null; then
    bad "the drain injected into a BUSY REPL whose footer lied (replReady cannot see mid-turn)"
  else
    ok "mid-turn (footer + busy markers): no injection while the turn runs"
  fi
  assert_nolog "message: delivering" "pass 1: no delivery audit while the turn runs"
  assert_nolog "the REPL is idle" "pass 1: no false idle claim in the audit"
  assert_nolog "not confirmed" "pass 1: no unconfirmed verdict for a message never sent"
  if grep -q '"state":"queued"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message still queued (no false delivered stamp)"
  else
    bad "message state changed while the REPL was busy:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
  assert_out "$SB/out1.txt" "running — no fresh/unconsumed handoff/done/mcp marker" "pass 1: plain RUNNING note (drain silent)"
  # Wait the turn out: the fake returns to its footer-only idle screen.
  for i in $(seq 1 40); do
    tmux_iso capture-pane -p -t "$sess" 2>/dev/null | grep -q "esc to interrupt" || break
    sleep 1
  done
  # Pass 2 (idle boundary): inject exactly once; the conv log stays silent
  # and the injected turn (20 s) outlasts the 15 s verify window, so the
  # honest verdict is the BUSY-path stamp on the TRUE busy signal.
  run_watch_go "$SB/out2.txt"
  if grep -qF "[operator message — read and keep in mind] wait for the boundary [/operator message]" "$rec" 2>/dev/null; then
    ok "the message was injected at the idle boundary"
  else
    bad "nothing was injected at the boundary: $rec"
  fi
  n=$(grep -cF "wait for the boundary" "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "injected exactly once" || bad "injected $n times — expected exactly 1"
  assert_log "REPL is BUSY" "the busy-path stamp fired on the true busy signal"
  assert_log "stamped delivered" "busy-path stamp written"
  if grep -q '"state":"delivered"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "message stamped delivered via the busy path"
  else
    bad "message not stamped after the boundary injection:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
  assert_out "$SB/out2.txt" "delivered operator message" "decision table reports the boundary delivery"
  # Pass 3 (the injected turn still runs): the message is stamped — the
  # drain must never touch it again, busy or not.
  run_watch_go "$SB/out3.txt"
  n=$(grep -cF "wait for the boundary" "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "no re-injection while the session stays busy" \
    || bad "re-injected: $n lines now — expected 1"
}

# LOCA-135 rate limit: an unconfirmable message must never flood — at most
# ONE injection attempt per WATCH_MSG_REDELIVER_MIN seconds per message, and
# the backoff expires HONESTLY (the retry lands; never a spin, never a false
# stamp). The S48 shape (idle REPL, silent conv log, fake back at its footer
# right after the turn) makes every delivery unconfirmable — only the
# backoff keeps it from re-typing every pass. Red until the drain carries
# the attempt record + backoff (TDD).
s50_drain_redelivery_backoff() {
  echo "== S50 drain: an unconfirmable message is rate-limited — the backoff expires honestly (LOCA-135) =="
  if ! ensure_go_bin; then skipnote "s50_drain_redelivery_backoff" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s50
  local proj now sess rec mid esc n d u
  proj=$(new_project alpha); now=$(date +%s)
  rec="$SB/received.log"
  sess=$(make_drain_session "$proj" $((now - 60)) silent 0 "$rec")
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 60))" +%s)"
  mid=$(seed_message "$proj" "retry me slowly")
  esc="${proj//\//-}"
  local logf="$SB/home/.local/state/agenty/watch.log"
  local msgf="$SB/home/.local/state/agenty/messages/$esc/$mid.json"
  # LOCA-246: the scenario's window is 120 s, not 30. Pass 1 stamps
  # last_attempt BEFORE its ~15 s verify window, so the old 30 s margin only
  # covered pass 1's tail + pass 2's start — on the loaded 2026-12-24 gate
  # run pass 1 ran past 30 s total, pass 2 legitimately fell outside the
  # window and five honest assertions went red. 120 s keeps pass 2 inside
  # the window even when pass 1 lasts 60+ s; the assertions stay strict —
  # any re-injection inside the window is a real regression (LOCA-135).
  # The production floor is WATCH_MSG_REDELIVER_MIN, default 300 s.
  local backoff=120
  # Pass 1: the one allowed attempt.
  run_watch_go "$SB/out1.txt" WATCH_MSG_REDELIVER_MIN=$backoff
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "attempt 1 reached the REPL" || bad "attempt 1: expected 1 line in $rec, got $n"
  assert_log "not confirmed received" "the honest unconfirmed verdict"
  if grep -q '"attempts":1' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" \
     && grep -q '"last_attempt":"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "the attempt is recorded on the message (attempts + last_attempt)"
  else
    bad "no attempt record on the message:"
    sed 's/^/    | /' "$SB/home/.local/state/agenty/messages/$esc/$mid.json" 2>/dev/null
  fi
  # Pass 2 (immediately after): inside the backoff — NO re-injection, no
  # second delivery audit (the flood the live watch.log showed).
  run_watch_go "$SB/out2.txt" WATCH_MSG_REDELIVER_MIN=$backoff
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 1 ]] && ok "pass 2 inside the backoff: no re-injection" \
    || bad "re-injected inside the backoff: $n lines — expected 1"
  d=$(grep -cF "message: delivering" "$logf" 2>/dev/null || echo 0)
  [[ "$d" == 1 ]] && ok "pass 2: no second delivery audit" || bad "delivery audit lines: $d — expected 1"
  # Wait the backoff out — it expires honestly: one more attempt, not a spin.
  # LOCA-246: elapsed-aware — the wait is computed from the RECORDED
  # last_attempt, so pass 3 fires just after expiry however long passes 1-2
  # took on a loaded box (a fixed sleep could fire before expiry — turning
  # the retry assertion red — or burn the scenario's time for nothing).
  local la la_epoch wait_s
  la=$(sed -n 's/.*"last_attempt":"\([^"]*\)".*/\1/p' "$msgf" 2>/dev/null | head -n1)
  la_epoch=$(date -d "$la" +%s 2>/dev/null || echo 0)
  if (( la_epoch > 0 )); then
    wait_s=$(( la_epoch + backoff + 2 - $(date +%s) ))
    (( wait_s > 0 )) && sleep "$wait_s"
  else
    # No stamp to measure from (the attempt-record assertion above already
    # went red): wait the full window from now so pass 3 stays meaningful.
    sleep $(( backoff + 2 ))
  fi
  run_watch_go "$SB/out3.txt" WATCH_MSG_REDELIVER_MIN=$backoff
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  [[ "$n" == 2 ]] && ok "after the backoff the retry lands — exactly 2 attempts" \
    || bad "attempts after backoff: $n — expected 2"
  d=$(grep -cF "message: delivering" "$logf" 2>/dev/null || echo 0)
  [[ "$d" == 2 ]] && ok "the retry audits exactly once more" || bad "delivery audit lines: $d — expected 2"
  u=$(grep -cF "not confirmed received" "$logf" 2>/dev/null || echo 0)
  [[ "$u" == 2 ]] && ok "both attempts end in the honest unconfirmed verdict" \
    || bad "unconfirmed lines: $u — expected 2"
  if grep -q '"state":"queued"' "$SB/home/.local/state/agenty/messages/$esc/$mid.json"; then
    ok "still queued (an unconfirmable message is never falsely stamped)"
  else
    bad "message was stamped without evidence"
  fi
}

# S51/S52 — the folder-trust menu and the agent-gone diagnosis (LOCA-174,
# the pmaports streak=45 no-op storm of 2026-12-19..20). claude 2.1.337
# opens an untrusted folder with its trust menu highlighting "No, exit";
# the watcher's trust handling pressed a bare Enter, which SELECTS "No,
# exit" — the agent died before the REPL/MCP/conv-log existed, the watcher
# then typed the prompt into the wrapper's close-read pane (its Enter
# closing the pane) and every spawn ended as the misleading "idling at the
# input box" ERROR, on a 1800 s backoff, forever. S51 is the fixed shape
# (Down moves the selection, Enter confirms trust, the prompt verifies);
# S52 is the self-diagnosis for an agent already gone at spawn: a distinct
# exit-code log line, NOTHING typed, and the dead pane killed (a live pane
# with the derived name would make the next spawn ATTACH to it — wrapper
# attach-if-alive). S51/S52 drive the ORACLE runner (like S18/S19); S53/S54
# drive the GO binary — the one the machine actually runs — through the same
# two fixtures (spawnInteractive carries the same behavior; S33–S35 are the
# Go-runner precedent, skipping cleanly with no toolchain).

s51_trust_menu_selects_trust() {
  echo "== S51 folder-trust menu: Down+Enter accepts trust, prompt verifies (LOCA-174) =="
  new_sandbox s51
  local proj now sess rec n trust
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(write_marker "$proj" $((now - 600)))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # wrap: the pane opens on the trust menu with "No, exit" highlighted.
  # A bare Enter (the pre-fix move) selects it and the agent dies — the
  # "typed + VERIFIED" assertion below is what makes this scenario red on
  # the unfixed watcher. With the fix, the Down arrow's escape bytes move
  # the selection and the prompt types, submits and verifies on attempt 1.
  make_trust_stub wrap "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-trust"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn (interactive path)"
  assert_log "folder-trust menu" "the menu was handled with the LOCA-174 wording"
  assert_log "typed + VERIFIED" "the prompt was submitted after trust acceptance"
  assert_nolog "prompt not confirmed submitted" "no false submission failure"
  assert_nolog "idling at the input box" "no misleading dead-pane wording"
  n=$(wc -l "$rec" 2>/dev/null | awk '{print $1}'); n=${n:-0}
  trust=$(grep -c '^trust:' "$rec" 2>/dev/null || true); trust=${trust:-0}
  if [[ "$n" == 2 && "$trust" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "menu answered with a navigation key + the PULL prompt reached the REPL once"
  else
    bad "expected a trust-decision line + the prompt once, got $n line(s): $(tr '\n' '|' < "$rec" 2>/dev/null | head -c 160)"
  fi
  assert_sess_alive "$sess" "the session survived trust acceptance (agent at the REPL)"
  # (rec may not exist on a red run — the argument form of wc keeps that
  #  failure noise-free, unlike the `wc -l <` redirect.)
}

s52_agent_exit_self_diagnosis() {
  echo "== S52 agent gone before submission: distinct diagnosis, nothing typed, pane killed (LOCA-174) =="
  new_sandbox s52
  local proj now sess rec n
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(write_marker "$proj" $((now - 600)))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # dead: the agent is already gone when the spawn starts — the pane shows
  # the wrapper's "[agenty] claude exited with code 1" marker and parks at
  # the close-read prompt. The pre-fix watcher typed the prompt into that
  # read prompt (its Enter closing the pane), retried against the dead
  # session, then logged the misleading "idling at the input box" ERROR.
  # The fixed watcher detects the marker before typing anything: a distinct
  # diagnosis line carrying the code, no submission attempts, and the dead
  # pane killed so the next spawn does not ATTACH to it.
  make_trust_stub dead "$rec"
  run_watch "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-trust"
  assert_log "agent process exited (code 1)" "the distinct LOCA-174 diagnosis carries the exit code"
  assert_nolog "idling at the input box" "the misleading dead-pane wording is gone"
  assert_nolog "prompt not confirmed submitted" "no submission-failure ERROR for a dead agent"
  assert_nolog "prompt not yet submitted" "no retry spam against a dead session"
  n=$(wc -l "$rec" 2>/dev/null | awk '{print $1}'); n=${n:-0}
  [[ "$n" == 0 ]] && ok "nothing typed into the dead pane" \
    || bad "typed into a dead session: $n line(s) in $rec"
  assert_sess_gone "$sess" "the dead pane was killed (it would block the next spawn)"
}

s53_go_trust_menu_selects_trust() {
  echo "== S53 GO runner: trust menu Down+Enter accepts trust, prompt verifies (LOCA-174) =="
  if ! ensure_go_bin; then skipnote "s53_go_trust_menu_selects_trust" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s53
  local proj now sess rec n trust
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(write_marker "$proj" $((now - 600)))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # S51's fixture against the GO binary: run_watch_go points AGENTY_AGENTS_DIR
  # at an EMPTY directory, so the compiled-in claude-code defaults (trust
  # prompt, ready pattern, conv-log dir) are what spawnInteractive reads —
  # the shipped shape, not a stub adapter's.
  make_trust_stub wrap "$rec"
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-trust"
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn (interactive path)"
  assert_log "folder-trust menu" "the menu was handled with the LOCA-174 wording"
  assert_log "typed + VERIFIED" "the prompt was submitted after trust acceptance"
  assert_nolog "prompt not confirmed submitted" "no false submission failure"
  assert_nolog "idling at the input box" "no misleading dead-pane wording"
  n=$(wc -l "$rec" 2>/dev/null | awk '{print $1}'); n=${n:-0}
  trust=$(grep -c '^trust:' "$rec" 2>/dev/null || true); trust=${trust:-0}
  if [[ "$n" == 2 && "$trust" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "menu answered with a navigation key + the PULL prompt reached the REPL once"
  else
    bad "expected a trust-decision line + the prompt once, got $n line(s)"
  fi
  assert_sess_alive "$sess" "the session survived trust acceptance (agent at the REPL)"
}

s54_go_agent_exit_self_diagnosis() {
  echo "== S54 GO runner: agent gone before submission — diagnosis, nothing typed, pane killed (LOCA-174) =="
  if ! ensure_go_bin; then skipnote "s54_go_agent_exit_self_diagnosis" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s54
  local proj now sess rec n
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(write_marker "$proj" $((now - 600)))
  make_conv_dir "$proj" > /dev/null
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  rec="$SB/prompts-received.log"
  # S52's fixture against the GO binary — cwInteractive is NOT this path (the
  # custom-engine registry is S40's); this pins spawnInteractive's diagnosis:
  # the marker is caught before any typing, the dead pane is killed, and the
  # misleading "idling at the input box" ERROR never appears.
  make_trust_stub dead "$rec"
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE= \
    AGENTY_BIN="$SUITE/bin-claude-trust"
  assert_log "agent process exited (code 1)" "the distinct LOCA-174 diagnosis carries the exit code"
  assert_nolog "idling at the input box" "the misleading dead-pane wording is gone"
  assert_nolog "prompt not confirmed submitted" "no submission-failure ERROR for a dead agent"
  assert_nolog "prompt not yet submitted" "no retry spam against a dead session"
  n=$(wc -l "$rec" 2>/dev/null | awk '{print $1}'); n=${n:-0}
  [[ "$n" == 0 ]] && ok "nothing typed into the dead pane" \
    || bad "typed into a dead session: $n line(s) in $rec"
  assert_sess_gone "$sess" "the dead pane was killed (it would block the next spawn)"
}

# S55 (LOCA-175): the per-restart prompt-file residue heals itself. The
# daemon records its two prompt temp files in the state dir at startup; the
# NEXT startup sweeps the recorded files (flock proves the previous run is
# gone). Driven as real daemon-mode processes: run #1 starts, records, is
# TERMed (its files must SURVIVE the shutdown — the sweep is a startup
# event); run #2 starts and must leave run #1's files gone and record its
# own two fresh ones. Hermetic: a dedicated TMPDIR inside the suite, empty
# board (no spawn), WATCH_POLL=3600 (the first pass only, then sleep).
s55_prompt_file_sweep_on_restart() {
  echo "== S55 GO runner: a restart sweeps the previous run's prompt temp files (LOCA-175) =="
  if ! ensure_go_bin; then skipnote "s55_prompt_file_sweep_on_restart" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s55
  local proj tmpdir rec lf pid i n f1 f2 g1 g2
  proj=$(new_project alpha)
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  tmpdir="$SUITE/tmp/s55"; mkdir -p "$tmpdir"
  rec="$SB/home/.local/state/agenty/watch/prompt-files.txt"
  lf="$SB/home/.local/state/agenty/watch.log"

  start_daemon() { # $1=outfile → echoes the pid; same env shape as run_watch_go
    env -i PATH="$SUITE/stubbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$tmpdir" \
      AGENTY_BIN="$SUITE/bin-stub-repl" \
      AGENTY_AGENTS_DIR="$SB/home/.agents-shipped" \
      AGENTY_VLLM_URL="$BASE_URL" \
      WATCH_BOARD_API="$BASE_URL" \
      WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
      WATCH_BOARD_MAP="$SB/boardmap.json" \
      WATCH_SCAN_DIRS="$SB/projects" \
      WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
      WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
      WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
      WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE=-p \
      WATCH_POLL=3600 \
      "$GO_BIN" watch > "$1" 2>&1 &
    printf '%s' "$!"
  }
  wait_started() { # $1=required count of "watcher started" lines, $2=outfile
    i=0
    while (( i < 50 )); do
      n=$(grep -cF "watcher started" "$lf" 2>/dev/null || true); n=${n:-0}
      (( n >= $1 )) && return 0
      sleep 0.2; i=$((i+1))
    done
    bad "S55: daemon never logged its startup line ($2: $(tail -2 "$2" 2>/dev/null | tr '\n' ';'))"
    return 1
  }
  stop_daemon() { # $1=pid → TERM, bounded wait, kill -9 backstop, reap
    kill -TERM "$1" 2>/dev/null
    i=0
    while (( i < 50 )) && kill -0 "$1" 2>/dev/null; do sleep 0.2; i=$((i+1)); done
    if kill -0 "$1" 2>/dev/null; then
      bad "S55: the daemon ignored TERM"
      kill -9 "$1" 2>/dev/null
    fi
    wait "$1" 2>/dev/null
  }

  # --- run #1: starts, records its two prompt files, stopped with TERM.
  pid=$(start_daemon "$SB/daemon1.out")
  wait_started 1 "$SB/daemon1.out" || { kill -9 "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; return 0; }
  n=$(wc -l "$rec" 2>/dev/null | awk '{print $1}'); n=${n:-0}
  f1=$(sed -n 1p "$rec" 2>/dev/null); f2=$(sed -n 2p "$rec" 2>/dev/null)
  if [[ "$n" != 2 ]]; then
    bad "S55: run #1 left $n record line(s) in $rec — expected exactly 2 prompt paths"
  elif [[ -z "$f1" || "$f1" == "$f2" ]]; then
    bad "S55: run #1's record is malformed: '$f1' / '$f2'"
  elif [[ ! -e "$f1" || ! -e "$f2" ]]; then
    bad "S55: run #1's recorded prompt files do not exist: $f1 $f2"
  else
    ok "run #1 recorded its two prompt files and both exist"
  fi
  stop_daemon "$pid"
  if [[ -e "$f1" && -e "$f2" ]]; then
    ok "run #1's prompt files survived the shutdown — the sweep is a startup event"
  else
    bad "S55: run #1's prompt files vanished at shutdown — the sweep must happen at the next startup"
  fi

  # --- run #2: the startup sweep must remove run #1's files and record
  # its own two fresh ones.
  pid=$(start_daemon "$SB/daemon2.out")
  wait_started 2 "$SB/daemon2.out" || { kill -9 "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; return 0; }
  g1=$(sed -n 1p "$rec" 2>/dev/null); g2=$(sed -n 2p "$rec" 2>/dev/null)
  if [[ -e "$f1" || -e "$f2" ]]; then
    bad "S55: run #1's prompt files survived the restart — no sweep happened ($f1 $f2)"
  else
    ok "the restart swept run #1's two prompt files"
  fi
  if [[ -n "$g1" && -n "$g2" && "$g1" != "$g2" && "$g1" != "$f1" && "$g1" != "$f2" && -e "$g1" && -e "$g2" ]]; then
    ok "run #2 recorded its own two fresh prompt files"
  else
    bad "S55: run #2's record is wrong: '$g1' / '$g2' (run #1 had '$f1' / '$f2')"
  fi
  stop_daemon "$pid"
}

# S56 (LOCA-176): the GO runner — the production binary — closes the pmaports
# waste: a scanned dir with no board mapping never PULL-spawns, and the skip
# says so once (the bash-side twin is S07).
s56_unmapped_project_skipped_go() {
  echo "== S56 GO runner: an unmapped project never PULL-spawns (LOCA-176) =="
  if ! ensure_go_bin; then skipnote "s56_unmapped_project_skipped_go" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s56
  local proj now lf n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures empty
  # boardmap stays {} — the project is unmapped (new_sandbox seeds it).
  # AGENTY_BIN → the headless recording stub: a spawn WOULD record (the count
  # assertions below are then meaningful, not vacuous).
  run_watch_go "$SB/out.txt" AGENTY_BIN="$SUITE/bin-agenty-stub"
  assert_out "$SB/out.txt" "no board mapping — PULL skipped" "the status table says why"
  assert_log "PULL SKIPPED (no board mapping)" "the honest skip line is logged to watch.log"
  assert_spawn_count 0 "an unmapped project never spawns — no board to adopt from"
  run_watch_go "$SB/out2.txt" AGENTY_BIN="$SUITE/bin-agenty-stub"
  assert_spawn_count 0 "pass 2 spawns nothing either"
  lf="$SB/home/.local/state/agenty/watch.log"
  n=$(grep -cF "PULL SKIPPED (no board mapping)" "$lf" 2>/dev/null || true); n=${n:-0}
  if [[ "$n" == "1" ]]; then
    ok "the skip is logged exactly once per mapping episode (no watch.log spam)"
  else
    bad "the skip was logged $n times — expected 1 (once per episode)"
  fi
}

# S57 (LOCA-176): the done-pull twin of S07 — a leftover unmapped session
# that declares done is still rotated (the marker is consumed, the session
# killed), but the follow-up PULL is skipped: a respawn there could never do
# board work. The mapped twin is S12.
s57_done_pull_skipped_when_unmapped() {
  echo "== S57 done-marker rotation, project unmapped → rotate, PULL skipped (LOCA-176) =="
  new_sandbox s57
  local proj now sess
  proj=$(new_project alpha); now=$(date +%s)
  sess=$(make_running_session "$proj" $((now - 3600)))
  printf 'done=%s\nlast_task=none\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)"
  write_metrics 0 0
  board_fixtures empty
  # boardmap stays {} — the project is unmapped (new_sandbox seeds it).
  run_watch "$SB/out1.txt"
  assert_out "$SB/out1.txt" "C-c sent [done]" "pass 1: gentle stop staged"
  run_watch "$SB/out2.txt"
  assert_out "$SB/out2.txt" "done marker consumed — PULL skipped (no board mapping)" "pass 2: rotated, PULL skipped"
  assert_log "done marker consumed; PULL SKIPPED (no board mapping)" "the honest skip line is logged to watch.log"
  assert_sess_gone "$sess" "session killed"
  [[ ! -e "$proj/.agenty-done" ]] && ok "consumed done-marker deleted" \
    || bad "consumed done-marker still present"
  assert_spawn_count 0 "no PULL respawn for an unmapped project"
}

# =================================================== maintenance watcher (LOCA-4)
# The dependency-maintenance watcher (watchers/maintenance/maintenance.sh) gets
# its own scenario family. Same hermetic style as S1–S20: stub board + metrics,
# stub npm (PATH-shadowed), stub gradlew per project, stub notifier, per-
# scenario config via AGENTY_MAINT_CONF, zeroed tunables (retry window 0 = the
# busy path never sleeps). What the M family proves:
#   M01 idle gate closed → cycle skipped, nothing scanned, nothing written
#   M02 npm findings → one task per finding in the ensured Maintanance sprint,
#       CRITICAL findings (currency + security) created directly in Todo,
#       fingerprint marker embedded, critical security finding → spark-mail,
#       inert (bash-only) target logged, product work present → no activation
#   M03 dedupe → repeat finding comments on the existing open task instead of
#       creating a duplicate; a legacy-named "Maintenance" sprint (LOCA-4 era)
#       is found and kept — never re-created, never duplicated
#   M04 semver-major jump → breaking flag: importance 70 + planning-step rule
#   M05 activation gate → product lanes empty: a Backlog (nice-to-have) task
#       carrying a MAINT-FP marker is PATCHed to Todo; a human task in Backlog
#       is NEVER touched (critical tasks now land in Todo at creation, so the
#       gate's subject is a pre-seeded backlog task — the contract is the gate)
#   M06 gradle → versions-plugin report parsed per coordinate, major jump
#       breaking, scan runs via the project's own gradlew (cwd = project)
#   M07 --dry-run → scans still run and are counted, ZERO board writes, no
#       mail, report mirror marked DRY RUN
#   M08 --status → read-only rendering: no scans, no writes, no report touch
#   M09 sprint naming (LOCA-37) → an existing "maintanance" sprint is matched
#       case-insensitively and used as-is; nothing re-created
#   M10 node LTS (LOCA-37) → .nvmrc below the LTS floor files one critical
#       (Todo) lts finding, breaking-flagged; a current .nvmrc files nothing
#   M11 java LTS (LOCA-37) → build.gradle sourceCompatibility below the LTS
#       floor files one critical lts finding; a current toolchain files none
#   M12 coverage guard (LOCA-47) → a board-map project with no MAINT_TARGETS
#       entry and a target with no board-map entry are both flagged in --status
#       and in a real pass; an inert (none) target is exempt; the covered
#       project's finding is still filed
#   M13 registry engine gate (LOCA-85) → a selected endpoint whose flavor
#       declares no metrics surface logs ONE honest skip and the cycle runs;
#       the vacuous idle_run signal never closes the gate and no hardcoded
#       /metrics read ever reaches the stub
#   M14–M17 idle-gate semantics on a USED box (LOCA-116, operator decision
#       2026-12-16 — option 1 + option 3, option 2 rejected):
#       M14 an armed empty-board cooldown is a WAITING state — the gate opens
#       M15 an armed no-op retry backoff is a WAITING state — the gate opens
#       M16 an untagged (legacy-shape) future backoff still closes the gate,
#           fail-safe, with a skip reason that names the unknown origin
#       M17 a FAILED engine probe neither increments nor resets idle_run
#           (oracle + Go); confirmed-busy still resets, confirmed-idle ticks
#   M18 harness instance (LOCA-115 — LOCA-108's contract mirrored into the
#       bash resolver) → a seeded "instance": "harness" registry resolves NO
#       engine: the catalog is never probed, the gate never fail-safes BUSY
#       over it, the honest skip is logged and the cycle runs; an explicit
#       "instance": "endpoint" registry keeps today's probe/fail-safe shape
#   M19 stable-only targets (LOCA-121 — operator ruling on VODO-584) → an rc/
#       beta/SNAPSHOT upgrade target is never filed in ANY ecosystem (npm
#       latest, the gradle versions-plugin release channel — the jackson-
#       annotations 3.0-rc5 case — and pip's PEP 440 glued form); a stable
#       newer version still files, and a pre-release CURRENT still files its
#       stable target (the filter is on the target only). LOCA-140 extends it
#       with the Maven dot-separated CR form (8.0.0.CR3 — the vodoravno
#       hibernate-jcache case), checked both on the function and end to end.
#   M38–M43 the context-aware maintainer (LOCA-260): ecosystem detection from
#       contents (Go included), Go currency via the module proxy + govulncheck,
#       toolgap misconfiguration findings (present-but-unscannable is a
#       finding, never a silent zero), SAST code analysis (redacted values,
#       report-and-schedule hard limit checksummed), dynamic nvm toolchain
#       resolution, and the honest rust coverage gap.

m01_idle_gate_skip() {
  echo "== M01 busy box → the cycle is skipped, nothing is scanned or written =="
  new_sandbox m01
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 0
  write_metrics 5 0
  board_fixtures work
  write_boardmap "$proj"
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "box NOT idle" "M01: closed idle gate reported"
  assert_out "$SB/out1.txt" "cycle skipped" "M01: skip logged"
  [[ ! -e "$SUITE/live/created-tasks.jsonl" ]] \
    && ok "M01: no task created on a busy box" \
    || bad "M01: unexpected task creation while the box is busy"
  [[ ! -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M01: no scan ran while the gate was closed" \
    || bad "M01: ecosystem scan ran despite the closed idle gate"
  grep -qi 'skipped' "$SB/home/.local/state/agenty/maintenance/last-report.md" 2>/dev/null \
    && ok "M01: report mirror records the skipped cycle" \
    || bad "M01: report mirror missing the skip"
}

m02_npm_findings_create_tasks() {
  echo "== M02 npm findings → tasks in the Maintenance sprint + critical mail =="
  new_sandbox m02
  local proj inert; proj=$(new_project proj1); inert=$(new_project agentyrepo)
  write_maint_conf "$proj|npm|." "$inert|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj" "$inert"
  # left-pad at a MINOR bump (a major jump would be a breaking finding → 70,
  # which is M04's job); lodash critical → security finding, still 40.
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{"lodash":{"severity":"critical","range":"<4.17.21","fixAvailable":{"name":"lodash","version":"4.17.21"}}},"metadata":{"vulnerabilities":{"critical":1}}}'
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "box idle" "M02: idle box scans"
  assert_out "$SB/out1.txt" "inert ecosystem" "M02: bash-only target logged inert"
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] && ok "M02: two tasks created (currency + security)" \
    || bad "M02: expected 2 created tasks, got $n"
  [[ "$(jq -rs 'map(.importance)|unique|join(",")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 40 ]] \
    && ok "M02: importance 40 on non-breaking findings" \
    || bad "M02: importance not 40 on non-breaking findings"
  [[ "$(jq -rs 'map(.sprint_id)|unique|join(",")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == sp-maint ]] \
    && ok "M02: every task lands in the Maintenance sprint" \
    || bad "M02: task(s) outside the Maintenance sprint"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'MAINT-FP' \
    && ok "M02: fingerprint marker embedded for dedupe" \
    || bad "M02: no MAINT-FP marker in the created descriptions"
  grep -q 'Maintanance' "$SUITE/live/created-sprints.jsonl" 2>/dev/null \
    && ok "M02: Maintanance sprint ensured via the API" \
    || bad "M02: Maintanance sprint not created"
  # LOCA-37: critical findings (currency + security are both critical kinds)
  # land in the sprint's Todo lane at creation — never prepared in Backlog.
  [[ "$(jq -rs 'map(.status_id)|unique|join(",")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == st-todo ]] \
    && ok "M02: critical findings created directly in Todo" \
    || bad "M02: critical findings not created in Todo"
  grep -qi 'critical' "$SUITE/live/notify.log" 2>/dev/null \
    && ok "M02: critical security finding → spark-mail" \
    || bad "M02: no spark-mail for the critical finding"
  [[ ! -e "$SUITE/live/patched.jsonl" ]] \
    && ok "M02: product work present → nothing activated" \
    || bad "M02: activated while product lanes still hold work"
  [[ -s "$SB/home/.local/state/agenty/maintenance/last-report.md" ]] \
    && ok "M02: report mirror written" \
    || bad "M02: report mirror missing"
}

m03_dedupe_comments_existing() {
  echo "== M03 repeat finding → comment on the open task, never a duplicate =="
  new_sandbox m03
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  # A legacy-named "Maintenance" sprint (the LOCA-4-era name) already exists:
  # LOCA-37 keeps it as the board's maintenance sprint (canonical name
  # "Maintanance" only applies when NEITHER name is present) — found, never
  # re-created, never duplicated. An OPEN backlog task already carries the
  # left-pad fingerprint; one product-sprint task keeps the product lanes
  # non-empty (so activation stays out of this scenario).
  # NOTE: board-tasks.json is a PLAIN ARRAY (the shape board_fixtures writes;
  # the stub wraps it into the API response on GET) — an API-shaped file
  # crashes the stub's POST handler.
  cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-maint","name":"Maintenance","status":"planned","created_at":"2026-12-07T00:00:00Z"},
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"}]}}
EOF
  jq -n '[
    {id:"t-existing",name:"deps(npm): left-pad 1.0.0 → 1.1.0",task_type_id:"ty-task",
     sprint_id:"sp-maint",status_id:"st-backlog",importance:40,
     description:[{type:"paragraph",content:[{type:"text",text:"MAINT-FP: maint:proj1:npm:left-pad"}],children:[]}]},
    {id:"t1",name:"Real work item",task_type_id:"ty-task",
     sprint_id:"sp-old",status_id:"st-todo",description:"neutral"}]' \
    > "$SUITE/live/board-tasks.json"
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{"lodash":{"severity":"critical","range":"<4.17.21","fixAvailable":{"name":"lodash","version":"4.17.21"}}},"metadata":{"vulnerabilities":{"critical":1}}}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M03: only the NEW finding (lodash) became a task" \
    || bad "M03: expected 1 created task, got $n"
  jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'lodash' \
    && ok "M03: the created task is lodash" || bad "M03: created task is not lodash"
  jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'left-pad' \
    && bad "M03: duplicate left-pad task created" \
    || ok "M03: no duplicate left-pad task"
  jq -r '.task_id' "$SUITE/live/created-comments.jsonl" 2>/dev/null | grep -q '^t-existing$' \
    && ok "M03: repeat finding commented on the existing open task" \
    || bad "M03: no comment on the existing task"
  jq -r '.body|tostring' "$SUITE/live/created-comments.jsonl" 2>/dev/null | grep -q 're-scan' \
    && ok "M03: the comment marks the re-scan" || bad "M03: comment lacks the re-scan note"
  [[ ! -e "$SUITE/live/created-sprints.jsonl" ]] \
    && ok "M03: legacy Maintenance sprint found, not re-created" \
    || bad "M03: sprint re-created despite existing"
  [[ "$(jq -r '.sprint_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == sp-maint ]] \
    && ok "M03: the new finding lands in the legacy-named sprint" \
    || bad "M03: finding not placed in the legacy sprint"
}

m04_breaking_major_jump() {
  echo "== M04 semver-major jump → breaking flag, importance 70, planning rule =="
  new_sandbox m04
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm '{"express":{"current":"4.18.2","latest":"5.1.0"}}' ''
  run_maint "$SB/out1.txt" --once
  [[ "$(jq -r '.importance' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 70 ]] \
    && ok "M04: breaking finding gets importance 70" \
    || bad "M04: breaking finding not elevated to importance 70"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'BREAKING' \
    && ok "M04: BREAKING flag in the task body" || bad "M04: no BREAKING flag"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -qi 'migration plan' \
    && ok "M04: planning-step rule embedded in the task" \
    || bad "M04: planning-step rule missing"
  # The missing audit fixture must NOT mask the currency finding.
  [[ -s "$SUITE/live/created-tasks.jsonl" ]] \
    && ok "M04: currency finding survived the unavailable audit" \
    || bad "M04: currency finding lost"
}

m05_activation_gate() {
  echo "== M05 product lanes empty → backlog task activated, human task untouched =="
  new_sandbox m05
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures empty
  # LOCA-37: critical findings are created straight in Todo, so the
  # activation gate's subject is a nice-to-have (Backlog) task that carries a
  # MAINT-FP marker — pre-seeded here (the gate's contract is what matters:
  # fingerprint-marked backlog tasks activate when product lanes are empty;
  # human tasks are NEVER touched). The maint sprint fixture uses the new
  # canonical name; the human backlog item keeps the product lanes count as
  # empty (Backlog is not a workable lane). Plain-array shape (M03 note).
  cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-maint","name":"Maintanance","status":"planned","created_at":"2026-12-10T00:00:00Z"},
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"}]}}
EOF
  jq -n '[
    {id:"t-pre",name:"Old nice-to-have maint item",task_type_id:"ty-task",
     sprint_id:"sp-maint",status_id:"st-backlog",importance:40,
     description:[{type:"paragraph",content:[{type:"text",text:"MAINT-FP: maint:proj1:npm:old-thing"}],children:[]}]},
    {id:"t-human",name:"Human backlog item",task_type_id:"ty-task",
     sprint_id:"sp-old",status_id:"st-backlog",importance:5,
     description:[{type:"paragraph",content:[{type:"text",text:"neutral"}],children:[]}]}]' \
    > "$SUITE/live/board-tasks.json"
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  run_maint "$SB/out1.txt" --once
  # The exact activation line — NOT the bare word "activated", which the
  # "pass complete" counter line also contains ("activated: 0").
  assert_out "$SB/out1.txt" "Todo (product lanes empty)" "M05: activation logged when product lanes are empty"
  [[ "$(grep -c . "$SUITE/live/patched.jsonl" 2>/dev/null || true)" == 1 ]] \
    && ok "M05: exactly one PATCH issued" \
    || bad "M05: expected 1 PATCH, got $(grep -c . "$SUITE/live/patched.jsonl" 2>/dev/null || echo 0)"
  [[ "$(jq -r '.task_id' "$SUITE/live/patched.jsonl" 2>/dev/null | head -1)" == t-pre ]] \
    && ok "M05: the PATCH targets the fingerprint-marked backlog task" \
    || bad "M05: PATCH did not target the pre-seeded backlog task"
  jq -r '.body.status_id' "$SUITE/live/patched.jsonl" 2>/dev/null | grep -q 'st-todo' \
    && ok "M05: activated to Todo" || bad "M05: PATCH did not set Todo"
  grep -q 't-human' "$SUITE/live/patched.jsonl" 2>/dev/null \
    && bad "M05: HUMAN task was patched — watcher touched a task it did not create" \
    || ok "M05: human task untouched"
  # LOCA-37: the NEW critical finding bypasses the gate — created in Todo.
  [[ "$(jq -r '.status_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == st-todo ]] \
    && ok "M05: critical finding created in Todo (gate not needed)" \
    || bad "M05: critical finding not created in Todo"
  [[ "$(jq -r '.sprint_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == sp-maint ]] \
    && ok "M05: critical finding in the Maintanance sprint" \
    || bad "M05: critical finding outside the Maintanance sprint"
}

m06_gradle_parse_and_breaking() {
  echo "== M06 gradle report parsed per coordinate; major jump breaking =="
  new_sandbox m06
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_gradle "$proj" '{"outdated":{"count":2,"dependencies":[
    {"group":"org.example","name":"minor-lib","version":"1.0.0","available":{"release":"1.1.0"}},
    {"group":"org.example","name":"major-lib","version":"2.0.0","available":{"release":"3.0.0"}}]}}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] && ok "M06: both gradle coordinates reported" \
    || bad "M06: expected 2 gradle tasks, got $n"
  [[ "$(jq -r 'select(.title|test("major-lib"))|.importance' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 70 ]] \
    && ok "M06: major jump → importance 70" || bad "M06: major jump not flagged breaking"
  [[ "$(jq -r 'select(.title|test("minor-lib"))|.importance' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 40 ]] \
    && ok "M06: minor bump → importance 40" || bad "M06: minor bump mis-flagged"
  jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'org.example:major-lib' \
    && ok "M06: coordinate (group:name) in the title" || bad "M06: coordinate missing"
  grep -q "cwd=$proj" "$SUITE/live/gradle-calls.log" 2>/dev/null \
    && ok "M06: scan ran in the project directory" || bad "M06: gradlew not run in the project dir"
  grep -q -- '--init-script' "$SUITE/live/gradle-calls.log" 2>/dev/null \
    && ok "M06: versions plugin injected via --init-script (build files untouched)" \
    || bad "M06: init-script injection missing"
  [[ ! -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M06: npm not touched for a gradle target" || bad "M06: npm ran for a gradle target"
}

m07_dry_run_no_writes() {
  echo "== M07 --dry-run → scans run and are counted, zero board writes =="
  new_sandbox m07
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"2.0.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{"lodash":{"severity":"critical","range":"<4.17.21","fixAvailable":{"name":"lodash","version":"4.17.21"}}},"metadata":{"vulnerabilities":{"critical":1}}}'
  run_maint "$SB/out1.txt" --dry-run
  assert_out "$SB/out1.txt" "DRY RUN" "M07: dry-run banner in the output"
  assert_out "$SB/out1.txt" "2 finding(s)" "M07: findings still counted in dry-run"
  grep -q 'outdated' "$SUITE/live/npm-calls.log" 2>/dev/null \
    && grep -q 'audit' "$SUITE/live/npm-calls.log" 2>/dev/null \
    && ok "M07: both npm reads ran in dry-run" || bad "M07: scan did not run in dry-run"
  [[ ! -e "$SUITE/live/created-tasks.jsonl" && ! -e "$SUITE/live/created-sprints.jsonl" \
     && ! -e "$SUITE/live/created-comments.jsonl" && ! -e "$SUITE/live/patched.jsonl" ]] \
    && ok "M07: zero board writes in dry-run" || bad "M07: dry-run wrote to the board"
  [[ ! -e "$SUITE/live/notify.log" ]] \
    && ok "M07: no mail in dry-run" || bad "M07: dry-run sent mail"
  grep -qi 'DRY RUN' "$SB/home/.local/state/agenty/maintenance/last-report.md" 2>/dev/null \
    && ok "M07: report mirror marked DRY RUN" || bad "M07: report mirror not marked DRY RUN"
}

m08_status_readonly() {
  echo "== M08 --status renders the plan, never scans or writes =="
  new_sandbox m08
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|." "$SB/projects/gone|npm|."
  write_global_idle 3
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  run_maint "$SB/out1.txt" --status
  assert_out "$SB/out1.txt" "maintenance status" "M08: status rendered"
  assert_out "$SB/out1.txt" "proj1" "M08: configured target listed"
  assert_out "$SB/out1.txt" "idle" "M08: idle signal shown"
  assert_out "$SB/out1.txt" "missing" "M08: missing target dir reported"
  [[ ! -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M08: no scan ran under --status" || bad "M08: scan ran under --status"
  [[ ! -e "$SUITE/live/created-tasks.jsonl" && ! -e "$SUITE/live/patched.jsonl" ]] \
    && ok "M08: no board writes under --status" || bad "M08: board writes under --status"
  [[ ! -e "$SB/home/.local/state/agenty/maintenance/last-report.md" ]] \
    && ok "M08: report mirror untouched under --status" \
    || bad "M08: --status wrote the report mirror"
}

m09_sprint_name_case_insensitive() {
  echo "== M09 existing 'maintanance' sprint matched case-insensitively, used as-is =="
  new_sandbox m09
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  # A lowercase canonical-name sprint: LOCA-37 matches names case-insensitively
  # and uses the existing sprint — never creates a second one.
  cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-lc","name":"maintanance","status":"planned","created_at":"2026-12-10T00:00:00Z"},
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"}]}}
EOF
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "found" "M09: existing sprint logged as found"
  [[ ! -e "$SUITE/live/created-sprints.jsonl" ]] \
    && ok "M09: no sprint re-created" || bad "M09: sprint created despite existing"
  [[ "$(jq -r '.sprint_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == sp-lc ]] \
    && ok "M09: the finding lands in the existing lowercase-named sprint" \
    || bad "M09: finding not placed in the existing sprint"
}

m10_node_lts() {
  echo "== M10 .nvmrc below the LTS floor → critical lts task; current → none =="
  new_sandbox m10
  local old new; old=$(new_project oldnode); new=$(new_project newnode)
  printf '18\n' > "$old/.nvmrc"
  printf '22\n' > "$new/.nvmrc"
  write_maint_conf "$old|npm|." "$new|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$old" "$new"
  # No npm fixtures: the stub npm prints nothing → no currency/security
  # findings, so any created task can only be the LTS one.
  write_maint_npm '' ''
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M10: exactly one LTS task (the old .nvmrc)" \
    || bad "M10: expected 1 task, got $n (a current .nvmrc must file nothing)"
  jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'node 18 → 22' \
    && ok "M10: title carries node 18 → 22" || bad "M10: title wrong: $(jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)"
  [[ "$(jq -r '.status_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == st-todo ]] \
    && ok "M10: LTS finding is critical → created in Todo" \
    || bad "M10: LTS finding not created in Todo"
  [[ "$(jq -r '.importance' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == 70 ]] \
    && ok "M10: 18 → 22 is a major jump → breaking importance 70" \
    || bad "M10: LTS major jump not breaking-flagged"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -qi 'LTS' \
    && ok "M10: description explains the LTS floor" || bad "M10: description lacks LTS context"
}

m11_java_lts() {
  echo "== M11 gradle toolchain below the LTS floor → critical lts task; current → none =="
  new_sandbox m11
  local old new; old=$(new_project oldjava); new=$(new_project newjava)
  printf "plugins { id 'java' }\nsourceCompatibility = '17'\n" > "$old/build.gradle"
  printf "plugins { id 'java' }\nsourceCompatibility = JavaVersion.VERSION_21\n" > "$new/build.gradle"
  write_maint_conf "$old|gradle|." "$new|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$old" "$new"
  # Empty versions report: no currency findings — only the LTS check matters.
  write_maint_gradle "$old" '{"outdated":{"count":0,"dependencies":[]}}'
  write_maint_gradle "$new" '{"outdated":{"count":0,"dependencies":[]}}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M11: exactly one LTS task (the old toolchain)" \
    || bad "M11: expected 1 task, got $n (a current toolchain must file nothing)"
  jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'java 17 → 21' \
    && ok "M11: title carries java 17 → 21" || bad "M11: title wrong: $(jq -r '.title' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)"
  [[ "$(jq -r '.status_id' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | head -1)" == st-todo ]] \
    && ok "M11: LTS finding is critical → created in Todo" \
    || bad "M11: LTS finding not created in Todo"
}

m12_coverage_guard() {
  echo "== M12 board-map/target drift → coverage warnings in --status and in a pass =="
  new_sandbox m12
  local proj; proj=$(new_project proj1)
  local orphan; orphan=$(new_project orphan)   # in the board map, no target → never scanned
  local extra; extra=$(new_project extra)      # a target, no board map → can never file
  local inert; inert=$(new_project inertrepo)   # inert target, no board map → exempt
  write_maint_conf "$proj|npm|." "$extra|npm|." "$inert|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj" "$orphan"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  run_maint "$SB/out-status.txt" --status
  assert_out "$SB/out-status.txt" "coverage:" "M12: status renders the coverage lines"
  assert_out "$SB/out-status.txt" "orphan" "M12: status flags the board-map project with no target"
  assert_out "$SB/out-status.txt" "no MAINT_TARGETS entry" "M12: status names the missing side"
  assert_out "$SB/out-status.txt" "extra" "M12: status flags the target with no board-map entry"
  assert_out "$SB/out-status.txt" "cannot be filed" "M12: status explains the consequence"
  if grep -F 'coverage:' "$SB/out-status.txt" | grep -qF 'inertrepo'; then
    bad "M12: inert target wrongly flagged (nothing to check, no board needed)"
  else
    ok "M12: inert target exempt from the board-map warning"
  fi
  # A real pass reports the same drift and still files the covered project.
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "coverage:" "M12: the pass logs the coverage drift too"
  assert_out "$SB/out1.txt" "orphan" "M12: the pass flags the untracked board-map project"
  [[ "$(jq -rs 'length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 1 ]] \
    && ok "M12: the covered project's finding is still filed" \
    || bad "M12: the coverage guard disturbed the pass (expected 1 created task)"
}

# M13 — the maintenance watcher's engine gate consumes the endpoint registry
# (LOCA-85). engine_idle() used to curl a hardcoded $VLLM_URL/metrics — a
# vLLM-shaped read that ignores the registry: when the registry selects a
# flavor whose profile declares NO metrics surface (openai, anthropic) the
# read can never succeed, the gate fails safe to BUSY forever, and the cycle
# is silently skipped on such machines with no honest line saying the selected
# endpoint simply has no metrics. LOCA-83 closed this defect class on the Go
# side (the engine contract); M13 pins the bash side.
#
# Discriminators: the stub's REQUEST LOG — the only witness of what the gate
# probed — and the gate's own verdict. The openai endpoint serves /v1/models
# but NOT /metrics (no control file → 500), and idle_run is seeded at 0: the
# value the rotation watcher keeps forever for a metrics-less flavor (LOCA-74:
# "never an idle_run claim we cannot evidence"), so the vacuous idle_run
# signal must NOT close the gate. The cycle must run with ONE honest skip
# logged. Pre-fix this goes red twice over: the gate closes on the idle_run
# threshold (no honest skip line, no scan) and the hardcoded /metrics read
# never even reaches the stub.
m13_registry_no_metrics_honest_skip() {
  echo "== M13 registry endpoint without /metrics → honest skip, cycle runs (LOCA-85) =="
  new_sandbox m13
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 0
  write_models               # /v1/models → 200; NO metrics.txt → /metrics → 500
  board_fixtures work
  write_boardmap "$proj"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Remote gateway","flavor":"openai","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_maint_registry "$SB/out1.txt" --once
  # one honest skip, naming the selected endpoint and its flavor
  assert_out "$SB/out1.txt" "endpoint gw (openai): no metrics surface" \
    "M13: the honest skip is logged, naming endpoint + flavor"
  # the gate did NOT fail-safe BUSY: the cycle ran (M01's skip shape is the
  # silent-forever defect this scenario exists to kill)
  assert_out "$SB/out1.txt" "box idle — scanning" "M13: the gate opened and the scan ran"
  assert_no_out "$SB/out1.txt" "box NOT idle" "M13: the cycle was not skipped"
  assert_no_out "$SB/out1.txt" "fail-safe" "M13: no fail-safe BUSY wording anywhere"
  # the vLLM-shaped read never happened: the request log is the only witness
  if grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "M13: the gate read a hardcoded /metrics — the vLLM-shaped assumption is back"
  else
    ok "M13: no hardcoded /metrics read anywhere in the run"
  fi
}

# M14–M17 — the idle gate on a used box (LOCA-116). The Dec 13/16 evidence:
# every maintenance pass since enablement skipped, for two independent
# reasons — the gate read the rotation watcher's WAITING states (empty-board
# cooldown, no-op retry backoff) as "spawn pending → box busy", and a single
# failed engine probe zeroed the 10-sample idle counter. The operator's
# decision (task comment, 2026-12-16): option 1 (tag the backoff flavors;
# condition 2 counts only genuinely queued spawns) + option 3 (a failed
# probe neither increments nor resets the counter); option 2 rejected.
#
# Discriminators: M14/M15 seed a state file carrying the watcher's post-fix
# shape (backoff_until + backoff_kind) — pre-fix the gate closes on ANY
# future backoff_until, so "box idle — scanning" is red before / green
# after. M16 seeds the LEGACY shape (backoff_until, no kind) — the gate must
# still close (fail-safe: unknown ≠ idle) but the skip reason must name the
# untagged origin, never the old bare "spawn pending". M17 drives both
# watcher engines with a dead metrics endpoint (no fixture → stub 500).

m14_board_empty_cooldown_opens_gate() {
  echo "== M14 armed empty-board cooldown → the gate opens (waiting, not product work) =="
  new_sandbox m14
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  write_boardmap "$proj"
  # The rotation watcher's shape after LOCA-116: a recheck cooldown armed.
  write_project_backoff deadbeef.json "$(( $(date +%s) + 600 ))" board-empty
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "box idle — scanning" \
    "M14: an armed empty-board cooldown does not close the gate"
  assert_no_out "$SB/out1.txt" "box NOT idle" "M14: the cycle was not skipped"
  [[ -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M14: the scan ran on an idle box with a cooldown armed" \
    || bad "M14: the gate closed despite the waiting-kind cooldown"
}

m15_noop_backoff_opens_gate() {
  echo "== M15 armed no-op retry backoff → the gate opens (waiting, not product work) =="
  new_sandbox m15
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  write_boardmap "$proj"
  # The other waiting flavor (the Dec 15 runs were blocked by these too):
  # the exponential no-op retry backoff, kind-tagged like every other wait.
  write_project_backoff deadbeef.json "$(( $(date +%s) + 600 ))" noop
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "box idle — scanning" \
    "M15: an armed no-op retry backoff does not close the gate"
  assert_no_out "$SB/out1.txt" "box NOT idle" "M15: the cycle was not skipped"
  [[ -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M15: the scan ran on an idle box with a backoff armed" \
    || bad "M15: the gate closed despite the waiting-kind backoff"
}

m16_untagged_backoff_fails_safe() {
  echo "== M16 untagged (legacy) backoff → fail-safe BUSY, reason names the origin =="
  new_sandbox m16
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  write_boardmap "$proj"
  # The pre-LOCA-116 shape: a future backoff_until with NO kind tag. The
  # gate's cardinal rule (unknown ≠ idle) still applies — it closes, but
  # the skip must say WHY (legacy/unknown origin), never a bare "spawn
  # pending" that mislabels a wait as product work.
  write_project_backoff deadbeef.json "$(( $(date +%s) + 600 ))"
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "box NOT idle" "M16: the cycle is skipped (fail-safe)"
  assert_out "$SB/out1.txt" "untagged future backoff_until" \
    "M16: the skip reason names the unknown origin"
  assert_out "$SB/out1.txt" "origin unknown" \
    "M16: the skip says WHY it fails safe (not a bare spawn-pending label)"
  [[ ! -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M16: nothing scanned while the gate is closed" \
    || bad "M16: a scan ran despite the closed gate"
}

m17_probe_failure_keeps_idle_counter() {
  echo "== M17 a failed engine probe neither increments nor resets idle_run (LOCA-116 option 3) =="
  new_sandbox m17
  local g="$SB/home/.local/state/agenty/watch/global.json" v
  # No metrics.txt fixture at all → the stub answers 500 → the probe fails.
  write_global_idle 5
  run_watch "$SB/out1.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 5 ]] \
    && ok "M17: oracle — a failed probe left idle_run=5 (neither ticked nor zeroed)" \
    || bad "M17: oracle — idle_run=$v after a failed probe (want 5)"
  # Control 1: a CONFIRMED busy sample still resets the counter.
  write_metrics 3 0
  run_watch "$SB/out2.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 0 ]] \
    && ok "M17: oracle — a confirmed busy sample resets" \
    || bad "M17: oracle — idle_run=$v after a busy sample (want 0)"
  # Control 2: a CONFIRMED zero-load sample still ticks.
  write_global_idle 5
  write_metrics 0 0
  run_watch "$SB/out3.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 6 ]] \
    && ok "M17: oracle — a confirmed idle sample ticks" \
    || bad "M17: oracle — idle_run=$v after an idle sample (want 6)"
  # The Go watcher (the deployed engine): same three behaviors.
  if ! ensure_go_bin; then skipnote "m17_probe_failure_keeps_idle_counter" "$GO_BUILD_NOTE"; return 0; fi
  rm -f "$SUITE/live/metrics.txt"
  write_global_idle 5
  run_watch_go "$SB/out4.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 5 ]] \
    && ok "M17: go — a failed probe left idle_run=5" \
    || bad "M17: go — idle_run=$v after a failed probe (want 5)"
  write_metrics 3 0
  run_watch_go "$SB/out5.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 0 ]] \
    && ok "M17: go — a confirmed busy sample resets" \
    || bad "M17: go — idle_run=$v after a busy sample (want 0)"
  write_global_idle 5
  write_metrics 0 0
  run_watch_go "$SB/out6.txt"
  v=$(jq -r '.idle_run // "missing"' "$g")
  [[ "$v" == 6 ]] \
    && ok "M17: go — a confirmed idle sample ticks" \
    || bad "M17: go — idle_run=$v after an idle sample (want 6)"
}

# M18 — the maintenance resolver under instance: harness (LOCA-115, mirrors
# LOCA-108's Go contract into the bash mirror). engine_resolve predated the
# "instance" key (LOCA-106): under "instance": "harness" it resolved the
# selected catalog endpoint anyway. On a subscription machine that endpoint
# is plausibly dead (the operator switched away from it), the gate probed it,
# the unreachable probe read as fail-safe BUSY, and maintenance starved
# forever — or a live-but-unrelated engine's load gated the subscription's
# sessions. Under harness there is NO engine to resolve: no probe, no
# fail-safe, one logged honest decision (LOCA-74/LOCA-85 precedent).
#
# Discriminators: Part A seeds a harness registry pointing at a vllm-flavored
# catalog endpoint whose /metrics is DEAD (no control file → stub 500) with
# idle_run AT the threshold — pre-fix, condition 1 passes, the probe fires and
# the gate closes on "engine probe unreachable (fail-safe: treated as busy)":
# red on every witness (no honest-skip line, "box NOT idle", /metrics in the
# request log, --status rendering a fabricated probe verdict). Part B pins the
# flip side: an explicit "instance": "endpoint" registry keeps that exact
# behavior, byte for byte — the fix must not over-reach into endpoint mode.
m18_harness_no_engine_honest_skip() {
  echo "== M18 harness instance → no engine resolved, catalog never probed, honest skip (LOCA-115) =="
  # -- Part A: the seeded harness config --
  new_sandbox m18
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 2                 # AT the threshold: condition 1 passes pre-fix
  board_fixtures work
  write_boardmap "$proj"
  # NO metrics.txt → the stub 500s /metrics: a dead catalog endpoint, exactly
  # the subscription machine's world (the operator left the local engine behind).
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"instance":"harness","candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Local vLLM","flavor":"vllm","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_maint_registry "$SB/out1.txt" --once
  # The honest decision is logged once — the gate abstains, never fail-safes
  assert_out "$SB/out1.txt" "instance harness: no engine to probe" \
    "M18: the harness honest skip is logged"
  # The gate opened on its honest path: the cycle ran (M01's skip shape is the
  # starvation defect this scenario exists to kill)
  assert_out "$SB/out1.txt" "box idle — scanning" "M18: the gate opened and the scan ran"
  assert_no_out "$SB/out1.txt" "box NOT idle" "M18: the cycle was not skipped"
  assert_no_out "$SB/out1.txt" "fail-safe" "M18: no fail-safe BUSY wording anywhere"
  # --status renders the same honest verdict, never a fabricated probe result
  run_maint_registry "$SB/out-status.txt" --status
  assert_out "$SB/out-status.txt" "engine probe: honest skip — instance harness" \
    "M18: --status names the harness skip honestly"
  # The catalog endpoint was never probed: the request log is the only witness
  if grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    bad "M18: the gate read /metrics under harness — the catalog was probed"
  else
    ok "M18: no /metrics read anywhere under harness"
  fi
  # -- Part B: explicit instance "endpoint" keeps today's behavior byte-for-byte
  new_sandbox m18b
  local proj2; proj2=$(new_project proj2)
  write_maint_conf "$proj2|npm|."
  write_global_idle 2
  board_fixtures work
  write_boardmap "$proj2"
  cat > "$SB/home/.config/agenty/endpoints.json" <<EOF
{"instance":"endpoint","candidates":["gw"],"selected":"gw","endpoints":{"gw":{"name":"Local vLLM","flavor":"vllm","base_url":"$BASE_URL","api_key_env":"","model":""}}}
EOF
  run_maint_registry "$SB/out2.txt" --once
  assert_out "$SB/out2.txt" "engine probe unreachable (fail-safe: treated as busy)" \
    "M18: endpoint mode still fail-safes on an unreachable probe (unchanged)"
  assert_out "$SB/out2.txt" "box NOT idle" "M18: endpoint mode still gates on the probe (unchanged)"
  if grep -qxF '/metrics' "$SUITE/live/requests.log" 2>/dev/null; then
    ok "M18: endpoint mode still probes the catalog (unchanged)"
  else
    bad "M18: endpoint mode stopped probing the catalog — the fix over-reached"
  fi
}

# M19 — stable-only upgrade targets (LOCA-121, operator ruling on vodoravno
# VODO-584, 2026-12-17): the watcher must NEVER file a currency finding whose
# target is a pre-release. The real case: Maven Central reports
# jackson-annotations 3.0-rc5 as both <latest> and <release> (the 3.0 line was
# never finalized), so a raw "latest" check proposed an rc as the upgrade
# target for a security-critical coordinate. One scenario, three ecosystems —
# each with an rc fixture (must file NOTHING) and a stable control (must still
# file): npm "latest" carrying -rc1, the gradle versions-plugin report with
# jackson-annotations 2.22 → 3.0-rc5, and pip latest_version in PEP 440 glued
# form (2.0.0rc1). Plus one guard the other direction: a package whose CURRENT
# version is a pre-release still files its STABLE target (the filter is on the
# target only — upgrading off a pre-release is legitimate).
# LOCA-140 (2026-12-18): the filter's dot-separated marker list lacked "cr",
# so Maven-style CR targets (8.0.0.CR3 — the vodoravno hibernate-jcache
# coordinate, re-commented hourly) passed as stable. The CR form joins the
# gradle fixtures and the function itself is checked directly.
m19_prerelease_targets_never_filed() {
  echo "== M19 stable-only targets → rc/alpha/SNAPSHOT never filed; stable controls still filed (LOCA-121) =="
  new_sandbox m19
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|." "$proj|gradle|." "$proj|pip|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # Stub pip (the suite stubs npm globally; pip is scenario-local — m19 is the
  # last M scenario, so the stub can never leak into an earlier pass).
  cat > "$SUITE/stubbin/pip" <<EOF
#!/usr/bin/env bash
[[ "\${1:-}" == "list" ]] || exit 0
printf 'pip list\\n' >> "$SUITE/live/pip-calls.log"
[[ -f "$SUITE/live/pip-outdated.json" ]] && cat "$SUITE/live/pip-outdated.json"
exit 0
EOF
  chmod +x "$SUITE/stubbin/pip"
  # npm: rc-pkg's latest is an rc (drop); ok-pkg stable (file); primed-pkg's
  # CURRENT is a beta but its latest is stable (file — target-only filter).
  write_maint_npm \
    '{"rc-pkg":{"current":"1.0.0","latest":"2.0.0-rc1"},"ok-pkg":{"current":"1.0.0","latest":"1.1.0"},"primed-pkg":{"current":"1.0.0-beta1","latest":"1.1.0"}}' \
    ''
  # gradle: the exact VODO-584 coordinate — 3.0-rc5 is the plugin's release
  # candidate channel output — the LOCA-140 Maven dot-separated CR form
  # (8.0.0.CR3, the vodoravno hibernate-jcache coordinate) and a stable
  # control.
  write_maint_gradle "$proj" '{"outdated":{"count":3,"dependencies":[
    {"group":"com.fasterxml.jackson.core","name":"jackson-annotations","version":"2.22","available":{"release":"3.0-rc5"}},
    {"group":"org.hibernate.jcache","name":"hibernate-jcache","version":"6.6.0.Final","available":{"release":"8.0.0.CR3"}},
    {"group":"org.example","name":"stable-lib","version":"1.0.0","available":{"release":"1.1.0"}}]}}'
  # pip: PEP 440 glued pre-release (2.0.0rc1) + stable control.
  printf '%s\n' '[{"name":"rc-py-pkg","version":"1.0.0","latest_version":"2.0.0rc1"},
                   {"name":"ok-py-pkg","version":"1.0.0","latest_version":"1.1.0"}]' \
    > "$SUITE/live/pip-outdated.json"
  # LOCA-140: the acceptance form, checked directly on the filter — a
  # Maven-style dot-separated CR marker must read as pre-release. The
  # function lowercases its input, so CR and cr shapes share one code path.
  sed -n '/^is_prerelease()/,/^}/p' "$MAINT_SH" > "$SUITE/live/is_prerelease.sh"
  local pr_check
  pr_check=$("$BASH_RUN" -c '
    source "$1"
    for v in 8.0.0.CR3 8.0.0.cr3; do
      if is_prerelease "$v"; then printf "%s=pre " "$v"; else printf "%s=stable " "$v"; fi
    done' _ "$SUITE/live/is_prerelease.sh")
  [[ "$pr_check" == *"8.0.0.CR3=pre"* && "$pr_check" == *"8.0.0.cr3=pre"* ]] \
    && ok "M19: is_prerelease() reads 8.0.0.CR3 / 8.0.0.cr3 as pre-release (LOCA-140)" \
    || bad "M19: is_prerelease() misreads the Maven CR form — got: $pr_check"
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 4 ]] && ok "M19: exactly the 4 stable-target findings filed" \
    || bad "M19: expected 4 created tasks (ok-pkg, stable-lib, ok-py-pkg, primed-pkg), got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  local descs;  descs=$(jq -rs 'map(.description|tostring)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  for t in ok-pkg stable-lib ok-py-pkg primed-pkg; do
    [[ "$titles" == *"$t"* ]] && ok "M19: stable control '$t' filed" \
      || bad "M19: stable control '$t' missing from the created tasks"
  done
  for bad_t in rc-pkg jackson-annotations hibernate-jcache rc-py-pkg; do
    if [[ "$titles$descs" == *"$bad_t"* ]]; then
      bad "M19: pre-release target '$bad_t' was filed — stable-only rule violated"
    else
      ok "M19: pre-release target '$bad_t' never filed"
    fi
  done
  for bad_v in '2.0.0-rc1' '3.0-rc5' '8.0.0.CR3' '2.0.0rc1'; do
    if [[ "$titles$descs" == *"$bad_v"* ]]; then
      bad "M19: pre-release version '$bad_v' appears in a filed task"
    else
      ok "M19: pre-release version '$bad_v' absent from every filed task"
    fi
  done
  # The report mirror is built from the same findings — it must not leak them
  # either (a human reading last-report.md sees only stable targets).
  local rep="$SB/home/.local/state/agenty/maintenance/last-report.md"
  if grep -qE 'rc-pkg|jackson-annotations|hibernate-jcache|rc-py-pkg|3\.0-rc5|8\.0\.0\.CR3|2\.0\.0rc1' "$rep" 2>/dev/null; then
    bad "M19: report mirror leaks a pre-release finding"
  else
    ok "M19: report mirror carries only stable findings"
  fi
}

# LOCA-141: the dedupe set is read from the board; when that read FAILS the
# script must fail CLOSED — skip creation for the project this pass and log it,
# never substitute an empty set (which files duplicates). Mirrors the
# activation gate's existing "unknown ≠ empty" rule.
m20_dedupe_read_failure_fails_closed() {
  echo "== M20 existing-read failure → creation skipped for the project, logged (LOCA-141) =="
  new_sandbox m20
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  # The legacy-named sprint already exists, so the pass reaches the dedupe read
  # without creating a sprint; board-tasks.json is irrelevant (the read fails).
  cat > "$SUITE/live/board-sprints.json" <<'EOF'
{"success":true,"data":{"items":[
 {"id":"sp-maint","name":"Maintenance","status":"planned","created_at":"2026-12-07T00:00:00Z"},
 {"id":"sp-old","status":"active","created_at":"2026-12-01T00:00:00Z"}]}}
EOF
  # Simulate the board-read failure the dedupe set depends on (GET …/tasks → 500
  # via the stub's fail-tasks control; curl -f turns it into a non-zero rc).
  printf 'fail\n' > "$SUITE/live/fail-tasks"
  run_maint "$SB/out1.txt" --once
  [[ ! -e "$SUITE/live/created-tasks.jsonl" ]] \
    && ok "M20: no task created when the existing-read fails (fail closed)" \
    || bad "M20: a task was created despite the failed existing-read (fail open — duplicates)"
  assert_out "$SB/out1.txt" "creation skipped" "M20: the skip is logged for auditability"
  # The pass still completes (report mirrored) — it skipped the project, it did
  # not die on the read failure.
  [[ -s "$SB/home/.local/state/agenty/maintenance/last-report.md" ]] \
    && ok "M20: pass completed (report mirrored) despite the read failure" \
    || bad "M20: report mirror missing — the pass died on the read failure"
}

# LOCA-141: no pass lock existed, so the hourly timer pass and a manual --once
# run could overlap and both dedupe against the same (stale) existing set — the
# 2026-12-18 10:00 duplicate pile-up. A flock on $STATE/.pass.lock serializes
# them: a concurrent pass WAITS for the holder, it never runs beside it.
m21_pass_lock_serializes() {
  echo "== M21 pass lock → a concurrent pass waits; timer + manual runs cannot overlap (LOCA-141) =="
  new_sandbox m21
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  local state="$SB/home/.local/state/agenty/maintenance"
  local lock="$state/.pass.lock"
  mkdir -p "$state"
  # Phase 1 — a pass holds the lock; the watcher pass must BLOCK (produce no
  # board writes inside the grace window) instead of running beside it.
  ( flock 9; sleep 6 ) 9>"$lock" &
  local holder=$!
  sleep 1
  run_maint "$SB/out1.txt" --once &
  local passpid=$!
  sleep 2.5
  [[ ! -e "$SUITE/live/created-tasks.jsonl" ]] \
    && ok "M21: concurrent pass blocked while the lock is held — no writes" \
    || bad "M21: a concurrent pass wrote while the lock was held (no serialization)"
  # Phase 2 — release the holder; the waiting pass acquires the lock and runs to
  # completion (it serialized, it was not dropped).
  wait "$holder" 2>/dev/null || true
  wait "$passpid" 2>/dev/null || true
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M21: the waiting pass completed once the lock released" \
    || bad "M21: expected 1 created task after release, got $n"
}

# LOCA-144 (LOCA-138 story): the operator-approved autonomy boundary travels
# with EVERY filed task (the policy-travels-with-the-task pattern of
# LOCA-119/121), so a worker classifies from the task text alone: the four
# AUTO criteria (gate suite, locally verified before the production merge,
# revertible with git alone, no license change) and the four ASK-AND-BLOCK
# classes (framework-level majors — defined as the application framework and
# build stack, their decisions concentrated into one stack-migration plan per
# stack — production-incompatibility risk, pre-release-only targets,
# credentials/external input). The BREAKING line carries the DEFINED boundary
# instead of the old undefined "additionally await operator review" wording.
# Red until the boundary lands (TDD, written first).
m22_boundary_travels_with_filed_tasks() {
  echo "== M22 filed task descriptions carry the autonomy boundary; BREAKING line carries the defined boundary (LOCA-144) =="
  new_sandbox m22
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # One breaking (express 4→5) and one non-breaking (left-pad 1.0.0→1.1.0):
  # the boundary line must ride BOTH; the defined framework-level wording
  # rides the breaking one.
  write_maint_npm '{"express":{"current":"4.18.2","latest":"5.1.0"},"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] && ok "M22: both findings filed" \
    || bad "M22: expected 2 created tasks (express, left-pad), got $n"
  local all; all=$(jq -rs 'map(.description|tostring)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  # The boundary line rides every filed task — markers checked per task, not
  # just once across the join.
  local nb; nb=$(jq -rs '[.[]|select((.description|tostring)|contains("Autonomy boundary (LOCA-144)"))]|length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$nb" == 2 ]] && ok "M22: both filed tasks carry the boundary line" \
    || bad "M22: only $nb of 2 filed tasks carry the boundary line"
  for marker in 'revertible with git alone' 'no license change' \
                'one stack-migration plan per stack' 'pre-release-only' \
                'credentials or external input' 'Spring Boot'; do
    [[ "$all" == *"$marker"* ]] \
      && ok "M22: filed descriptions carry: $marker" \
      || bad "M22: filed descriptions missing boundary marker: $marker"
  done
  # The BREAKING task carries the DEFINED framework-level boundary.
  local brk; brk=$(jq -rs '[.[]|select(.title|contains("express"))][0].description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$brk" == *"BREAKING CHANGE"* ]] \
    && ok "M22: breaking task carries the BREAKING flag" \
    || bad "M22: breaking task missing the BREAKING flag"
  [[ "$brk" == *"application framework and build stack"* ]] \
    && ok "M22: BREAKING line carries the framework-level definition" \
    || bad "M22: BREAKING line missing the framework-level definition"
  [[ "$brk" == *"one stack-migration plan per stack"* ]] \
    && ok "M22: BREAKING line carries the concentrated plan approval" \
    || bad "M22: BREAKING line missing the concentrated plan approval"
  # The old undefined wording is replaced everywhere it was filed.
  if [[ "$all" == *"additionally await operator review"* ]]; then
    bad "M22: undefined 'additionally await operator review' wording still filed"
  else
    ok "M22: undefined 'additionally await operator review' wording replaced"
  fi
  # The stable-only and self-containment lines stay unchanged (LOCA-121/119).
  [[ "$all" == *"Stable-only policy (LOCA-121)"* ]] \
    && ok "M22: stable-only line unchanged" || bad "M22: stable-only line missing"
  [[ "$all" == *"Self-contained rule (LOCA-119)"* ]] \
    && ok "M22: self-containment line unchanged" || bad "M22: self-containment line missing"
}

# M23 — the BOM-managed phantom "current" (LOCA-143): the versions-plugin's
# own resolution does not apply a platform BOM's constraints, so a versionless
# dependency managed by e.g. Spring Boot's dependency-management plugin reports
# a STALE "current" (value-screener's io.micrometer:micrometer-observation at
# 1.18.0 while the real resolution had been 1.18.1 since SCRE-639) and every
# pass re-files the same phantom finding — a churn loop (6 filings on
# value-screener in under 48h, each closed "stale finding — already satisfied").
# The fix: the injected init script dumps the ACTUAL resolved versions (BOM
# constraints applied) to build/maint-resolved.json, and scan_gradle drops a
# currency finding whose real resolution already meets the target. The test is
# one sandbox with four coordinates — the phantom (dropped), a real update
# (filed), a resolution below the target (filed — proves the check compares
# against the TARGET, not "resolution != reported current") and a coordinate
# absent from the dump (filed — unknown never drops; the pre-LOCA-143 shape is
# the conservative fallback) — plus a direct check of ver_ge()'s numeric
# semantics ("1.10.0" beats "1.9.0", the comparator the drop decision rests
# on). Dedupe / fail-closed behavior (LOCA-141) is untouched and stays
# covered by M03/M20.
m23_bom_phantom_cross_check() {
  echo "== M23 BOM-managed versionless dep resolved at/above target → NO finding; real findings still filed (LOCA-143) =="
  new_sandbox m23
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # The plugin report: micrometer's phantom (stale current 1.18.0, the exact
  # value-screener coordinate), plus three controls. The dump: micrometer
  # resolved 1.18.1 (BOM constraint applied — max of the dumped list), the
  # real update resolved 1.0.0 (below its target), partial-lib resolved 1.2.0
  # (above its reported current, still below its target).
  write_maint_gradle "$proj" '{"outdated":{"count":4,"dependencies":[
    {"group":"io.micrometer","name":"micrometer-observation","version":"1.18.0","available":{"release":"1.18.1"}},
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}},
    {"group":"org.example","name":"partial-lib","version":"1.0.0","available":{"release":"1.3.0"}},
    {"group":"org.example","name":"absent-lib","version":"1.0.0","available":{"release":"2.0.0"}}]}}' \
    '{"io.micrometer:micrometer-observation":["1.17.0","1.18.1"],
      "org.example:real-update":["1.0.0"],
      "org.example:partial-lib":["0.9.0","1.2.0"]}'
  # ver_ge() directly: dot-separated numeric segments, leading zeros safe
  # (bash arithmetic would read "08" as invalid octal), missing segments read 0.
  sed -n '/^ver_ge()/,/^}/p' "$MAINT_SH" > "$SUITE/live/ver_ge.sh"
  local vg_check
  vg_check=$("$BASH_RUN" -c '
    source "$1"
    ver_ge "1.18.1" "1.18.1" && printf "eq " || printf "eq!= "
    ver_ge "1.10.0" "1.9.0" && printf "110gt19 " || printf "110lt19!= "
    ver_ge "1.9.0" "1.10.0" && printf "19gt110!= " || printf "19lt110 "
    ver_ge "1.08" "1.9" && printf "zeros!= " || printf "zeros "
    ver_ge "2.0" "1.9.9" && printf "shortgt " || printf "shortlt!= "
    ver_ge "1.19.0-rc1" "1.18.1" && printf "pre-suffix " || printf "pre-suffix!= "
  ' _ "$SUITE/live/ver_ge.sh")
  [[ "$vg_check" == "eq 110gt19 19lt110 zeros shortgt pre-suffix " ]] \
    && ok "M23: ver_ge() numeric semantics (segments, leading zeros, suffixes)" \
    || bad "M23: ver_ge() misbehaves — got: $vg_check"
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 3 ]] \
    && ok "M23: the 3 non-phantom findings filed" \
    || bad "M23: expected 3 created tasks (real-update, partial-lib, absent-lib), got $n"
  local titles descs
  titles=$(jq -rs 'map(.title)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  descs=$(jq -rs 'map(.description|tostring)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  if [[ "$titles$descs" == *micrometer* ]]; then
    bad "M23: the phantom micrometer-observation finding was filed — cross-check missing"
  else
    ok "M23: phantom micrometer-observation dropped (resolution 1.18.1 meets target)"
  fi
  for t in real-update partial-lib absent-lib; do
    [[ "$titles" == *"$t"* ]] && ok "M23: control '$t' still filed" \
      || bad "M23: control '$t' missing — the cross-check over-drops"
  done
  # The drop is logged (audit trail — the same discipline as LOCA-121's
  # "dropped pre-release target" line): an operator can see WHY the coordinate
  # produced nothing.
  grep -q "phantom" "$SB/out1.txt" 2>/dev/null \
    && grep -q "micrometer-observation" "$SB/out1.txt" 2>/dev/null \
    && ok "M23: the phantom drop is logged with the coordinate" \
    || bad "M23: phantom drop not logged"
  # No dump at all → the pre-LOCA-143 shape: nothing dropped (unknown never
  # drops). The same board file accumulates both passes (3 from the first run
  # + 1 from the dump-less second), so the discriminator is the micrometer
  # count: exactly ONE — the dump-less pass's filing. M06/M19 already run
  # dump-less end to end; this pins it for the phantom coordinate specifically.
  local proj2; proj2=$(new_project proj2)
  write_maint_conf "$proj2|gradle|."
  write_boardmap "$proj" "$proj2"
  write_maint_gradle "$proj2" '{"outdated":{"count":1,"dependencies":[
    {"group":"io.micrometer","name":"micrometer-observation","version":"1.18.0","available":{"release":"1.18.1"}}]}}'
  run_maint "$SB/out2.txt" --once
  local n2 mic; n2=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n2=${n2:-0}
  mic=$(jq -rs '[.[]|select((.title|tostring)|contains("micrometer"))]|length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null); mic=${mic:-0}
  [[ "$n2" == 4 && "$mic" == 1 ]] \
    && ok "M23: dump-less pass files the phantom (unknown never drops — pre-LOCA-143 shape kept)" \
    || bad "M23: dump-less pass expected 4 findings incl. exactly 1 micrometer, got $n2 / $mic"
}

# LOCA-145 (LOCA-138 story, component 3 — the operator's "last stable version
# compatible with the current main stack" rule): every currency finding's
# target resolves to the HIGHEST STABLE VERSION WITHIN THE CURRENT MAJOR LINE
# instead of the registry's newest stable. Three ecosystems, one rule:
# gradle → Maven Central maven-metadata.xml per coordinate; npm → npm view
# <pkg> versions --json; pip → the PyPI JSON API. A coordinate whose newer
# stables are ALL cross-major files no per-coordinate task — it emits a stack
# signal (M25) for LOCA-146's choreography. Red until the resolution lands
# (TDD, written first); write_maint_conf seeds the registry bases at fixture
# trees for every scenario, so every list is stubbed — no live network
# (criterion d).
m24_compatible_line_targets() {
  echo "== M24 compatible-line targets: highest stable within the current major line; pre-releases never selected (LOCA-145) =="
  new_sandbox m24
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|." "$proj|gradle|." "$proj|pip|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # Scenario-local pip stub (same pattern as M19).
  cat > "$SUITE/stubbin/pip" <<EOF
#!/usr/bin/env bash
[[ "\${1:-}" == "list" ]] || exit 0
printf 'pip list\n' >> "$SUITE/live/pip-calls.log"
[[ -f "$SUITE/live/pip-outdated.json" ]] && cat "$SUITE/live/pip-outdated.json"
exit 0
EOF
  chmod +x "$SUITE/stubbin/pip"
  # npm: inl-pkg's registry latest is cross-major (2.0.0) but a higher STABLE
  # 1.x exists (1.2.0), and 1.5.0-rc1 sits above it in the list — the resolver
  # must pick 1.2.0 (highest STABLE in line), never the rc. lat-pkg: the
  # registry latest IS the in-line highest (the control — unchanged filing).
  write_maint_npm \
    '{"inl-pkg":{"current":"1.0.0","latest":"2.0.0"},"lat-pkg":{"current":"1.0.0","latest":"1.1.0"}}' \
    ''
  write_maint_npm_versions '{"inl-pkg":["1.0.0","1.2.0","1.5.0-rc1","2.0.0"],"lat-pkg":["1.0.0","1.1.0"]}'
  # gradle: the same shape through Maven Central metadata fixtures.
  write_maint_gradle "$proj" '{"outdated":{"count":2,"dependencies":[
    {"group":"org.example","name":"inl-lib","version":"1.0.0","available":{"release":"3.0.0"}},
    {"group":"org.example","name":"lat-lib","version":"1.0.0","available":{"release":"1.1.0"}}]}}'
  write_maven_meta org.example:inl-lib 1.0.0 1.4.2 2.0.0 3.0.0
  write_maven_meta org.example:lat-lib 1.0.0 1.1.0
  # pip: PyPI JSON API releases fixture.
  printf '%s\n' '[{"name":"inl-py","version":"1.0.0","latest_version":"2.0.0"},
                   {"name":"lat-py","version":"1.0.0","latest_version":"1.1.0"}]' \
    > "$SUITE/live/pip-outdated.json"
  write_pypi_releases inl-py 1.0.0 1.3.0 2.0.0
  write_pypi_releases lat-py 1.0.0 1.1.0
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 6 ]] && ok "M24: all 6 coordinates filed (3 ecosystems × refined target + control)" \
    || bad "M24: expected 6 created tasks, got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  # The refined target: the highest STABLE version within the current major
  # line — not the registry newest, not the in-line pre-release.
  for want in 'inl-pkg 1.0.0 → 1.2.0' 'org.example:inl-lib 1.0.0 → 1.4.2' 'inl-py 1.0.0 → 1.3.0'; do
    [[ "$titles" == *"$want"* ]] && ok "M24: within-line selection: $want" \
      || bad "M24: within-line selection failed — expected '$want' in: $titles"
  done
  for lat in 'lat-pkg 1.0.0 → 1.1.0' 'org.example:lat-lib 1.0.0 → 1.1.0' 'lat-py 1.0.0 → 1.1.0'; do
    [[ "$titles" == *"$lat"* ]] && ok "M24: in-line-latest control filed: $lat" \
      || bad "M24: control missing: $lat"
  done
  # The registry's cross-major newest and the in-line pre-release are never a
  # filed target (criterion a: pre-release targets still dropped).
  for badv in '→ 2.0.0' '→ 3.0.0' '1.5.0-rc1'; do
    if [[ "$titles" == *"$badv"* ]]; then
      bad "M24: a filed target carries '$badv' — compatible-line rule violated"
    else
      ok "M24: no filed target carries '$badv'"
    fi
  done
  # Refined within-line targets are routine: nothing is flagged breaking.
  [[ "$(jq -rs 'map(.importance)|unique|join(",")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)" == 40 ]] \
    && ok "M24: refined within-line targets stay routine (importance 40, no breaking)" \
    || bad "M24: a refined target was flagged breaking or mis-importanced"
}

# M25 — the cross-major half of the rule (criterion a, second clause): a
# coordinate whose newer stables are ALL cross-major files NO STANDALONE
# per-coordinate currency task. LOCA-146 evolution (2026-12-18): the signal
# is no longer dead weight — it is grouped into its stack family and filed as
# ONE migration main with the coordinate as a LINKED dependent
# (parent_task_id set), so this scenario asserts that shape instead of "zero
# tasks". Both families here are single-coordinate self-named ones (npm
# unscoped "cross-pkg", gradle group "org.example") — the never-dropped rule
# files the main regardless of family size. A coordinate that is current (cur
# IS the newest stable anywhere) still produces nothing at all — no task, no
# signal. And the whole shape must survive --dry-run with ZERO board writes
# (criterion c).
m25_cross_major_signals() {
  echo "== M25 cross-major-only → no standalone task; family main + linked dependent; dry-run write-free (LOCA-145/146) =="
  new_sandbox m25
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|." "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # cross-pkg / cross-lib: the only newer stable is cross-major → signal.
  # upt-pkg: cur IS the newest stable anywhere → nothing at all (the fixture
  # lists it as outdated only to exercise the resolver's up-to-date branch).
  write_maint_npm '{"cross-pkg":{"current":"1.0.0","latest":"2.0.0"},"upt-pkg":{"current":"2.0.1","latest":"2.0.1"}}' ''
  write_maint_npm_versions '{"cross-pkg":["1.0.0","2.0.0"],"upt-pkg":["1.0.0","2.0.0","2.0.1"]}'
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"cross-lib","version":"1.0.0","available":{"release":"2.0.0"}}]}}'
  write_maven_meta org.example:cross-lib 1.0.0 2.0.0
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 4 ]] && ok "M25: 2 family mains + 2 linked dependents filed (no standalone currency task)" \
    || bad "M25: expected 4 created tasks (2 mains + 2 linked), got $n"
  # The choreography's shape: one stack(...) main per family, and EVERY
  # deps-shaped task is a linked dependent (parent set) — a cross-major
  # coordinate never becomes a standalone currency task again.
  local mains orphan
  mains=$(jq -rs 'map(select(.title|startswith("stack(")))|length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$mains" == 2 ]] && ok "M25: 2 stack-family mains filed (one per family)" \
    || bad "M25: expected 2 stack mains, got $mains"
  orphan=$(jq -rs '[.[] | select((.title|startswith("deps(")) and ((.parent_task_id // "") == ""))]|length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$orphan" == 0 ]] && ok "M25: no standalone per-coordinate task — every deps task is linked" \
    || bad "M25: $orphan standalone currency task(s) filed for a cross-major coordinate"
  # The coordinate is LOGGED as a stack signal, with the ecosystem and the
  # observed cross-major latest — stdout AND the report mirror.
  local rep="$SB/home/.local/state/agenty/maintenance/last-report.md"
  for coord in cross-pkg cross-lib; do
    if grep -q "stack signal.*$coord" "$SB/out1.txt" 2>/dev/null; then
      ok "M25: stack signal logged for $coord"
    else
      bad "M25: no stack signal logged for $coord"
    fi
    grep -q "$coord" "$rep" 2>/dev/null \
      && ok "M25: report mirror carries the signal for $coord" \
      || bad "M25: report mirror missing the signal for $coord"
  done
  # upt-pkg produced NOTHING — not a task (asserted above) and not a signal.
  if grep -q "stack signal.*upt-pkg" "$SB/out1.txt" 2>/dev/null; then
    bad "M25: an up-to-date coordinate emitted a stack signal"
  else
    ok "M25: the up-to-date coordinate emitted no signal"
  fi
  # Dry-run in the SAME sandbox: zero NEW board writes (the recording files
  # already hold the real pass's writes — the assertion is that the dry-run
  # adds nothing), and the report mirror (rewritten by the dry-run pass)
  # carries the signals too.
  local wf=0 df=0 f
  for f in created-tasks.jsonl created-comments.jsonl created-sprints.jsonl patched.jsonl; do
    [[ -e "$SUITE/live/$f" ]] && wf=$((wf + $(wc -l < "$SUITE/live/$f")))
  done
  run_maint "$SB/out2.txt" --dry-run
  for f in created-tasks.jsonl created-comments.jsonl created-sprints.jsonl patched.jsonl; do
    [[ -e "$SUITE/live/$f" ]] && df=$((df + $(wc -l < "$SUITE/live/$f")))
  done
  [[ "$wf" == "$df" ]] && ok "M25: dry-run added ZERO board writes" \
    || bad "M25: dry-run wrote to the board ($wf → $df recorded writes)"
  grep -q "DRY RUN" "$SB/out2.txt" 2>/dev/null \
    && grep -q "cross-pkg" "$rep" 2>/dev/null \
    && ok "M25: dry-run report carries the DRY RUN banner and the signals" \
    || bad "M25: dry-run report lost the banner or the signals"
}

# M26 — the conservative fallback (rule 5 of the task, read with the
# acceptance criteria): when the version list is UNAVAILABLE (fetch failure,
# unusable current version), the coordinate keeps the registry target exactly
# as reported — the pre-LOCA-145 shape. Rationale: a transient registry
# outage must not silently drop the hour's findings ("unknown never drops",
# the LOCA-143 precedent), and M04/M19 (criterion b: existing checks stay
# green) file registry targets in fixture-less scenarios — the strict
# "skip the coordinate" reading would break both. What must NEVER happen on
# the fallback path: a stack signal (the list said nothing) and a lost pass.
m26_version_fetch_failure_falls_back() {
  echo "== M26 version list unavailable → registry target kept as reported; no signals, pass survives (LOCA-145) =="
  new_sandbox m26
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|npm|." "$proj|gradle|." "$proj|pip|."
  # No maven/pypi fixtures written → the seeded bases point at absent trees,
  # so every fetch fails (curl rc 37) — the fallback path under test.
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  cat > "$SUITE/stubbin/pip" <<EOF
#!/usr/bin/env bash
[[ "\${1:-}" == "list" ]] || exit 0
printf 'pip list\n' >> "$SUITE/live/pip-calls.log"
[[ -f "$SUITE/live/pip-outdated.json" ]] && cat "$SUITE/live/pip-outdated.json"
exit 0
EOF
  chmod +x "$SUITE/stubbin/pip"
  # npm: no npm-versions.json fixture → the stub's view answers empty.
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  # gradle: no maven fixtures → every metadata fetch fails. unknown-cur: the
  # plugin reported no current version ("?") — the resolver cannot derive a
  # major line, so the finding keeps the old shape.
  write_maint_gradle "$proj" '{"outdated":{"count":2,"dependencies":[
    {"group":"org.example","name":"fb-lib","version":"1.0.0","available":{"release":"2.0.0"}},
    {"group":"org.example","name":"unknown-cur","version":"?","available":{"release":"1.1.0"}}]}}'
  printf '%s\n' '[{"name":"fb-py","version":"1.0.0","latest_version":"1.1.0"}]' \
    > "$SUITE/live/pip-outdated.json"
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 4 ]] && ok "M26: all 4 coordinates still filed on the fallback (npm, 2 gradle, pip)" \
    || bad "M26: expected 4 created tasks on the fallback path, got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  for want in 'left-pad 1.0.0 → 1.1.0' 'org.example:fb-lib 1.0.0 → 2.0.0' \
              'org.example:unknown-cur ? → 1.1.0' 'fb-py 1.0.0 → 1.1.0'; do
    [[ "$titles" == *"$want"* ]] && ok "M26: fallback keeps the registry target: $want" \
      || bad "M26: fallback filing missing for '$want' — got: $titles"
  done
  # The fallback is LOGGED (audit trail) and produces NO stack signal — the
  # version list said nothing, so the coordinate is not a stack decision.
  grep -q "registry target" "$SB/out1.txt" 2>/dev/null \
    && ok "M26: the fallback is logged" || bad "M26: fallback not logged"
  if grep -q "stack signal" "$SB/out1.txt" 2>/dev/null; then
    bad "M26: the fallback path emitted a stack signal (the list said nothing)"
  else
    ok "M26: no stack signal on the fallback path"
  fi
  # The pass completed and mirrored its report (it never aborted on the
  # fetch failures — rule 5: never abort the scan).
  [[ -s "$SB/home/.local/state/agenty/maintenance/last-report.md" ]] \
    && ok "M26: the pass completed despite every fetch failing" \
    || bad "M26: report mirror missing — the pass died on the fetch failures"
}

# M27 — the stack-migration choreography core (LOCA-146, component 4 of the
# LOCA-138 plan): cross-major coordinates in ONE stack family file ONE main
# task (breaking importance, Todo lane, planning-step + approval-gate +
# plan-document lines) with the per-coordinate upgrades as LINKED dependents
# (parent_task_id set, WAITING-ON line). Two families here — gradle Spring
# Boot (2 coords) and npm @angular (2 coords) — each a named built-in family.
m27_stack_families() {
  echo "== M27 stack families → one main + N linked dependents with parentTaskId (LOCA-146) =="
  new_sandbox m27
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|." "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # Spring Boot family: both coords' newer stables are cross-major (4.x vs
  # the 3.5.6 line) → signals; the family files ONE main "Spring Boot 3 → 4".
  write_maint_gradle "$proj" '{"outdated":{"count":2,"dependencies":[
    {"group":"org.springframework.boot","name":"spring-boot-starter-web","version":"3.5.6","available":{"release":"4.2.0"}},
    {"group":"org.springframework.boot","name":"spring-boot-starter-data-jpa","version":"3.5.6","available":{"release":"4.2.0"}}]}}'
  write_maven_meta org.springframework.boot:spring-boot-starter-web 3.5.6 4.0.0 4.2.0
  write_maven_meta org.springframework.boot:spring-boot-starter-data-jpa 3.5.6 4.1.0 4.2.0
  # angular family: scoped npm coords, group by scope (built-in @angular).
  write_maint_npm \
    '{"@angular/core":{"current":"17.0.0","latest":"19.0.0"},"@angular/common":{"current":"17.0.0","latest":"19.0.0"}}' ''
  write_maint_npm_versions \
    '{"@angular/core":["17.0.0","18.0.0","19.0.0"],"@angular/common":["17.0.0","18.0.0","19.0.0"]}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 6 ]] && ok "M27: 2 mains + 4 linked dependents filed" \
    || bad "M27: expected 6 created tasks (2 mains + 4 linked), got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  # The mains carry the family, the ecosystem and the two migration lines.
  for want in 'stack(gradle): Spring Boot 3 → 4 migration' \
              'stack(npm): angular 17 → 19 migration'; do
    [[ "$titles" == *"$want"* ]] && ok "M27: family main filed: $want" \
      || bad "M27: missing main '$want' — got: $titles"
  done
  # The Spring Boot main: breaking importance, Todo lane, and the planning /
  # approval / plan-document lines the choreography mandates.
  local m1 m1id
  # -s (slurp): the recording file is JSONL — without it jq parses each line
  # separately and `.[]` walks the task's FIELD VALUES (strings), which dies
  # with "cannot index string with title".
  m1=$(jq -sc '[.[]|select(.title=="stack(gradle): Spring Boot 3 → 4 migration")][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  m1id=$(jq -r '.id // empty' <<<"$m1")
  [[ "$(jq -r '.importance // empty' <<<"$m1")" == 70 ]] \
    && ok "M27: the family main is at breaking importance" \
    || bad "M27: family main not at breaking importance"
  [[ "$(jq -r '.status_id // empty' <<<"$m1")" == "st-todo" ]] \
    && ok "M27: the family main lands in Todo (critical)" \
    || bad "M27: family main not in Todo"
  for marker in 'MAINT-FP: maint:proj1:stack:gradle:Spring Boot' \
                'impact analysis' 'migration plan' 'rollback path' \
                'one approval per migration' \
                'docs/PLAN-maint-autonomy-boundary.md' \
                'Autonomy boundary (LOCA-144)'; do
    [[ "$m1" == *"$marker"* ]] \
      && ok "M27: main description carries: $marker" \
      || bad "M27: main description missing: $marker"
  done
  # Both Spring Boot coords are linked UNDER that main (parent_task_id),
  # each carrying the WAITING-ON gate line and its cur → latest upgrade.
  local web par
  web=$(jq -sc '[.[]|select(.title|contains("spring-boot-starter-web"))][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  par=$(jq -r '.parent_task_id // empty' <<<"$web")
  [[ -n "$par" && "$par" == "$m1id" ]] \
    && ok "M27: starter-web is a linked dependent of the Spring Boot main" \
    || bad "M27: starter-web parent '$par' ≠ main '$m1id'"
  [[ "$web" == *"WAITING ON the main task"* ]] \
    && ok "M27: linked task carries the WAITING-ON gate line" \
    || bad "M27: linked task missing the WAITING-ON line"
  [[ "$web" == *"org.springframework.boot:spring-boot-starter-web 3.5.6 → 4.2.0"* ]] \
    && ok "M27: linked title carries the coordinate and its cross-major upgrade" \
    || bad "M27: linked title wrong: $(jq -r '.title // empty' <<<"$web")"
  local jpa; jpa=$(jq -sc '[.[]|select(.title|contains("spring-boot-starter-data-jpa"))][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ -n "$m1id" && "$(jq -r '.parent_task_id // empty' <<<"$jpa")" == "$m1id" ]] \
    && ok "M27: starter-data-jpa is linked under the same main" \
    || bad "M27: starter-data-jpa not linked under the Spring Boot main"
  # The angular family files its own main + 2 linked (scope grouping).
  local m2 m2id ac
  m2=$(jq -sc '[.[]|select(.title=="stack(npm): angular 17 → 19 migration")][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  m2id=$(jq -r '.id // empty' <<<"$m2")
  ac=$(jq -sc '[.[]|select(.title|contains("@angular/core"))][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ -n "$m2id" && "$(jq -r '.parent_task_id // empty' <<<"$ac")" == "$m2id" ]] \
    && ok "M27: @angular/core is linked under the angular main" \
    || bad "M27: @angular/core not linked under the angular main"
  # (the web/jpa/angular parent assertions above guard -n: an empty id must
  # never pass as "" == "" — a vacuous green is a check bug)
  # No standalone currency task: every deps-shaped record is linked.
  local orphan; orphan=$(jq -rs '[.[] | select((.title|startswith("deps(")) and ((.parent_task_id // "") == ""))]|length' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$orphan" == 0 ]] && ok "M27: no standalone currency task for a cross-major coordinate" \
    || bad "M27: $orphan standalone currency task(s) filed"
}

# M28 — the family dedupe + lifecycle (LOCA-146, criterion a last clause):
# a re-scan with the main OPEN comments on it instead of filing a duplicate
# (the fingerprint lives on the main; linked tasks follow its lifecycle and
# are never re-filed on their own); once the main is DONE it is closed
# history — the finding re-emerges as a fresh main + fresh linked set.
m28_stack_dedupe_lifecycle() {
  echo "== M28 stack re-scan → comment on the open main; Done main → fresh re-file (LOCA-146) =="
  new_sandbox m28
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_gradle "$proj" '{"outdated":{"count":2,"dependencies":[
    {"group":"org.springframework.boot","name":"spring-boot-starter-web","version":"3.5.6","available":{"release":"4.2.0"}},
    {"group":"org.springframework.boot","name":"spring-boot-starter-data-jpa","version":"3.5.6","available":{"release":"4.2.0"}}]}}'
  write_maven_meta org.springframework.boot:spring-boot-starter-web 3.5.6 4.0.0 4.2.0
  write_maven_meta org.springframework.boot:spring-boot-starter-data-jpa 3.5.6 4.1.0 4.2.0
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 3 ]] && ok "M28: first pass filed 1 main + 2 linked" \
    || bad "M28: expected 3 created tasks, got $n"
  # `// empty` not just for form: a missing main makes jq print the literal
  # "null", which would sail through a plain -n guard and match a "null"
  # ctid — the vacuous-green trap this guard exists to close.
  local m1id; m1id=$(jq -rs '[.[]|select(.title|startswith("stack("))][0].id // empty' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  # Re-scan with the main open: comment on the main, ZERO new tasks.
  run_maint "$SB/out2.txt" --once
  local n2 c1
  n2=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n2=${n2:-0}
  c1=$(grep -c . "$SUITE/live/created-comments.jsonl" 2>/dev/null || true); c1=${c1:-0}
  [[ "$n2" == 3 ]] && ok "M28: the re-scan filed NO duplicate (3 tasks still)" \
    || bad "M28: re-scan duplicated the family ($n2 tasks now)"
  [[ "$c1" == 1 ]] && ok "M28: the re-scan commented once" \
    || bad "M28: expected 1 comment, got $c1"
  local ctid; ctid=$(jq -rs '[.[].task_id][-1]' "$SUITE/live/created-comments.jsonl" 2>/dev/null)
  [[ -n "$m1id" && "$ctid" == "$m1id" ]] && ok "M28: the comment landed on the family main" \
    || bad "M28: comment target '$ctid' ≠ main '$m1id'"
  grep -q "MAINT-FP re-scan" "$SB/out2.txt" 2>/dev/null \
    && ok "M28: the re-scan is logged (audit trail)" || bad "M28: re-scan not logged"
  # The main goes Done (closed history): the next pass re-files the family
  # fresh — a new main + a new linked set; the old linked tasks stay as the
  # operator closes them with the main (the WAITING-ON line says "closes
  # with it"). The stub's reflected fixtures carry the title as "name" (the
  # recording file carries it as "title" — both mirror the real API's shapes).
  jq 'map(if ((.name // .title // "")|startswith("stack(")) then .status_id = "st-done" else . end)' \
    "$SUITE/live/board-tasks.json" > "$SUITE/live/board-tasks.json.tmp" \
    && mv "$SUITE/live/board-tasks.json.tmp" "$SUITE/live/board-tasks.json"
  run_maint "$SB/out3.txt" --once
  local n3 c2
  n3=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n3=${n3:-0}
  c2=$(grep -c . "$SUITE/live/created-comments.jsonl" 2>/dev/null || true); c2=${c2:-0}
  [[ "$n3" == 6 ]] && ok "M28: Done main → the family re-files (1 new main + 2 linked)" \
    || bad "M28: expected 6 tasks after the Done re-file, got $n3"
  [[ "$c2" == 1 ]] && ok "M28: the re-file pass added no comment (main was Done)" \
    || bad "M28: expected still 1 comment, got $c2"
}

# M29 — the conf override + the never-dropped edges (LOCA-146, criterion b):
# MAINT_STACKS entries override the built-ins and MERGE groups into one named
# family (same name = same family); a family with a SINGLE cross-major
# coordinate still files its main; a coordinate matching NO rule is its own
# family (the group-id names it) — a stack migration is never silently
# dropped.
m29_stack_conf_override() {
  echo "== M29 MAINT_STACKS override merges families; single-coord family files; unmatched self-names (LOCA-146) =="
  new_sandbox m29
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  # The live conf is seeded once and never overwritten — the scenario appends
  # the override exactly like an operator would edit the live file.
  cat >> "$SB/home/.config/agenty/maintenance.conf" <<'EOF'
MAINT_STACKS=(
  "org.example.platform|Platform"
  "org.example.tools|Platform"
)
EOF
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # platform:core + tools:cli — two groups the override MERGES into "Platform";
  # hibernate-core — a built-in family with a SINGLE coordinate (never dropped);
  # solo — no rule matches: its group-id "org.example" names its own family.
  write_maint_gradle "$proj" '{"outdated":{"count":4,"dependencies":[
    {"group":"org.example.platform","name":"core","version":"1.0.0","available":{"release":"2.0.0"}},
    {"group":"org.example.tools","name":"cli","version":"1.0.0","available":{"release":"2.0.0"}},
    {"group":"org.hibernate.orm","name":"hibernate-core","version":"6.0.0","available":{"release":"8.0.0"}},
    {"group":"org.example","name":"solo","version":"1.0.0","available":{"release":"2.0.0"}}]}}'
  write_maven_meta org.example.platform:core 1.0.0 2.0.0
  write_maven_meta org.example.tools:cli 1.0.0 2.0.0
  write_maven_meta org.hibernate.orm:hibernate-core 6.0.0 7.0.0 8.0.0
  write_maven_meta org.example:solo 1.0.0 2.0.0
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 7 ]] && ok "M29: 3 family mains + 4 linked dependents filed" \
    || bad "M29: expected 7 created tasks (3 mains + 4 linked), got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  for want in 'stack(gradle): Platform 1 → 2 migration' \
              'stack(gradle): Hibernate 6 → 8 migration' \
              'stack(gradle): org.example 1 → 2 migration'; do
    [[ "$titles" == *"$want"* ]] && ok "M29: family main filed: $want" \
      || bad "M29: missing main '$want' — got: $titles"
  done
  # The override MERGED two groups into one family: the Platform main carries
  # BOTH coordinates and one fp (the name is the family identity).
  local plat
  plat=$(jq -sc '[.[]|select(.title=="stack(gradle): Platform 1 → 2 migration")][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$plat" == *"org.example.platform:core"* && "$plat" == *"org.example.tools:cli"* ]] \
    && ok "M29: the override merged both groups into the Platform main" \
    || bad "M29: Platform main missing a merged coordinate: $(jq -r '.title // empty' <<<"$plat")"
  [[ "$plat" == *"MAINT-FP: maint:proj1:stack:gradle:Platform"* ]] \
    && ok "M29: the family fingerprint is the NAME (merge identity)" \
    || bad "M29: Platform fp wrong"
  # The Platform family's linked set has BOTH coords under the one main.
  # (The -n guard on mid: an empty id must never match as "" == "" — a vacuous
  # green is a check bug; same discipline as M27/M28.)
  local linked mid
  mid=$(jq -r '.id // empty' <<<"$plat")
  linked=$(jq -rs --arg mid "$mid" \
    '[.[]|select((.parent_task_id // "") == $mid and (.title|startswith("deps(")))]|length' \
    "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ -n "$mid" && "$linked" == 2 ]] && ok "M29: both merged coords are linked under the Platform main" \
    || bad "M29: expected 2 linked under Platform, got $linked (main id '$mid')"
  # Single-coordinate built-in family: the Hibernate main still files (its
  # lone linked under it).
  local hib hlinked himd
  hib=$(jq -sc '[.[]|select(.title=="stack(gradle): Hibernate 6 → 8 migration")][0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  himd=$(jq -r '.id // empty' <<<"$hib")
  hlinked=$(jq -rs --arg mid "$himd" \
    '[.[]|select((.parent_task_id // "") == $mid)]|length' \
    "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ -n "$himd" && "$hlinked" == 1 ]] && ok "M29: a single-coordinate family still files its main + linked" \
    || bad "M29: Hibernate family expected 1 linked, got $hlinked (main id '$himd')"
}

# M30 — the BOM phantom PREMISE repair (LOCA-187, SCRE-689 + the vodoravno
# junit churn of the same day): the versions-plugin reports a bogus "current"
# for a BOM-managed versionless dependency (its own resolution does not apply
# the platform BOM's constraint). The LOCA-143 cross-check only drops a finding
# whose actual resolution MEETS the raw report target — and LOCA-145 then
# re-anchors the target within the REPORTED current's major line. SCRE-689 is
# exactly that failure: junit-platform-launcher reported at 1.14.4 (a version
# value-screener never used; the real junit-bom 6.1.3 resolution is 6.1.3),
# raw target the milestone 6.2.0-M1 (6.1.3 < 6.2.0-M1, so the cross-check
# keeps the finding), line resolution files "1.14.4 → 1.14.5" — a false
# premise on the legacy JUnit 5 line no worker could act on without breaking
# the BOM-managed junit-platform-engine. The worker verified, found the premise
# false and parked it Blocked per protocol: a dead-end task (the operator's
# LOCA-187 report). The fix — the task creator verifies doability before
# filing: when the resolution dump holds the coordinate, the TRUE resolution
# is the finding's current; repair it before target resolution, so a currency
# task is only ever filed against a premise the build lives by (or drops as
# up-to-date). Unknown never drops: a coordinate absent from the dump keeps
# the reported current (the LOCA-143/145 conservative fallback).
m30_bom_premise_repair() {
  echo "== M30 BOM phantom premise repair: file against the TRUE resolution; false-premise findings never reach the board (LOCA-187) =="
  new_sandbox m30
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # The exact SCRE-689 shape (junit-platform-launcher: plugin current 1.14.4,
  # milestone target 6.2.0-M1, real resolution 6.1.3) plus two controls: a
  # coordinate whose reported current is stale but which IS genuinely behind
  # (the repair changes the filed premise — still filed), and a coordinate
  # absent from the dump (filed exactly as reported — unknown never drops).
  write_maint_gradle "$proj" '{"outdated":{"count":3,"dependencies":[
    {"group":"org.junit.platform","name":"junit-platform-launcher","version":"1.14.4","available":{"release":"6.2.0-M1"}},
    {"group":"org.example","name":"repair-lib","version":"1.0.0","available":{"release":"1.6.0"}},
    {"group":"org.example","name":"absent-lib","version":"1.0.0","available":{"release":"1.1.0"}}]}}' \
    '{"org.junit.platform:junit-platform-launcher":["6.1.3"],
      "org.example:repair-lib":["1.5.0"]}'
  write_maven_meta org.junit.platform:junit-platform-launcher 1.13.0 1.14.4 1.14.5 6.1.3 6.2.0-M1
  write_maven_meta org.example:repair-lib 1.0.0 1.5.0 1.6.0 2.0.0
  write_maven_meta org.example:absent-lib 1.0.0 1.1.0
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] \
    && ok "M30: only the 2 real findings filed — the false-premise launcher finding never reached the board" \
    || bad "M30: expected 2 created tasks (repair-lib, absent-lib), got $n"
  local titles descs
  titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  descs=$(jq -rs 'map(.description|tostring)|join(" ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  if [[ "$titles$descs" == *junit-platform-launcher* || "$titles$descs" == *1.14.4* || "$titles$descs" == *1.14.5* ]]; then
    bad "M30: the false-premise launcher finding was filed (SCRE-689 shape) — premise repair missing: $titles"
  else
    ok "M30: the false-premise launcher finding was not filed (premise repaired to the true resolution 6.1.3 → up to date)"
  fi
  # The repair is logged (audit trail — the operator can see why a filed
  # premise differs from the plugin's report, and why a coordinate vanished).
  grep -q "premise repair" "$SB/out1.txt" 2>/dev/null \
    && grep -q "junit-platform-launcher" "$SB/out1.txt" 2>/dev/null \
    && ok "M30: the premise repair is logged with the coordinate" \
    || bad "M30: premise repair not logged"
  # The repaired finding carries the TRUE premise: repair-lib is filed against
  # the actual resolution (1.5.0 → 1.6.0), never the plugin's stale 1.0.0.
  [[ "$titles" == *"org.example:repair-lib 1.5.0 → 1.6.0"* ]] \
    && ok "M30: the repaired finding files against the true premise (1.5.0 → 1.6.0)" \
    || bad "M30: repaired finding not filed against the true premise — got: $titles"
  # Unknown never drops: the dump-less coordinate is filed exactly as reported
  # (the pre-LOCA-187 conservative fallback is preserved).
  [[ "$titles" == *"org.example:absent-lib 1.0.0 → 1.1.0"* ]] \
    && ok "M30: the dump-less control filed as reported (unknown never drops)" \
    || bad "M30: the dump-less control missing or mis-filed — got: $titles"
}

# ------------------------------------------------- context digest (LOCA-190)
# The rotation watcher's Go face keeps a per-project context digest fresh on
# every non-quiet, non-dry tick: $HOME/.local/state/agenty/context/<slug>.md,
# the slug being the project path with / and . turned into -. The scenarios
# below drive the real binary (run_watch_go) over a stub board + a throwaway
# git repo and assert the digest's face: sections, ordering, the bounded
# comment window, the TTL gate, the WATCH_CONTEXT=off kill switch.

digest_path() { # $1=proj → echoes the digest file the watcher writes
  printf '%s' "$SB/home/.local/state/agenty/context/$(sed 's|[/.]|-|g' <<<"$1").md"
}

# The shared fixture: a RUNNING session (no reclaim/respawn interference —
# the assertions are about the digest, not the decision pass), a git repo on
# main with a VERSION and one commit, and a board whose lanes carry numbered
# tasks — #190 in flight, #186/#180 done, #177 blocked — plus a comment
# activity inside the decision window on #190 (an outside-the-window comment
# and a non-comment activity ride along; the digest must exclude both) and
# two attachment metadata entries on #186.
digest_seed_fixtures() { # $1=proj
  local proj="$1" now recent old
  now=$(date +%s)
  make_running_session "$proj" "$now" >/dev/null
  git_fx -C "$proj" init -q -b main
  printf '9.9.9\n' > "$proj/VERSION"
  printf 'seed\n' > "$proj/README.md"
  git_fx -C "$proj" add -A
  git_fx -C "$proj" -c user.email=s@t -c user.name=s commit -qm "feat: digest fixture commit" >/dev/null
  board_fixtures work
  cat > "$SUITE/live/board-tasks.json" <<'EOF'
[{"id":"t190","name":"context aware scans","title":"context aware scans","number":190,"status_id":"st-ip","sprint_id":"sp-new","task_type_id":"ty-task"},
 {"id":"t186","name":"web UI flow export bundle","title":"web UI flow export bundle","number":186,"status_id":"st-done","sprint_id":"sp-new","task_type_id":"ty-task"},
 {"id":"t180","name":"older done task","title":"older done task","number":180,"status_id":"st-done","sprint_id":"sp-old","task_type_id":"ty-task"},
 {"id":"t177","name":"parked task","title":"parked task","number":177,"status_id":"st-blocked","sprint_id":"sp-old","task_type_id":"ty-task"}]
EOF
  recent=$(date -u -d '1 day ago' +%FT%TZ)
  old=$(date -u -d '60 days ago' +%FT%TZ)
  cat > "$SUITE/live/board-activities-t190.json" <<EOF
{"success":true,"data":{"items":[
 {"activity_type":"comment","created_at":"$recent","content":[{"type":"paragraph","content":[{"text":"operator ruling: keep the digest bounded","type":"text"}]}]},
 {"activity_type":"comment","created_at":"$old","content":[{"type":"paragraph","content":[{"text":"old ruling outside the window","type":"text"}]}]},
 {"activity_type":"status_change","created_at":"$recent","content":[]}]}}
EOF
  cat > "$SUITE/live/board-attachments-t186.json" <<'EOF'
{"success":true,"data":{"items":[
 {"file_name":"screenshot.png","file_size":20480},
 {"file_name":"notes.md"}]}}
EOF
}

s58_digest_built_from_board_and_git() {
  echo "== S58 GO runner: the tick builds the context digest from board + git (LOCA-190) =="
  if ! ensure_go_bin; then skipnote "s58_digest_built_from_board_and_git" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s58
  local proj dpath
  proj=$(new_project alpha)
  write_metrics 0 0
  digest_seed_fixtures "$proj"
  write_boardmap "$proj"
  run_watch_go "$SB/out.txt"
  dpath=$(digest_path "$proj")
  [[ -f "$dpath" ]] && ok "S58: the digest file exists at the slug path" \
    || { bad "S58: digest file missing at $dpath"; return 0; }
  assert_out "$dpath" "# Project context" "S58: the digest carries its header"
  assert_out "$dpath" "## Recently completed" "S58: the done lane renders as a section"
  assert_out "$dpath" "#186 — web UI flow export bundle" "S58: done tasks carry their board number"
  assert_out "$dpath" "#180 — older done task" "S58: the second done task renders"
  assert_out "$dpath" "## In flight & blocked" "S58: the open lanes render as a section"
  assert_out "$dpath" "#190 — context aware scans" "S58: the in-flight task renders"
  assert_out "$dpath" "#177 — parked task" "S58: the blocked task renders"
  assert_out "$dpath" "## Decisions & notes" "S58: the comment feed renders as a section"
  assert_out "$dpath" "operator ruling: keep the digest bounded" "S58: the in-window comment carries its text"
  assert_no_out "$dpath" "old ruling outside the window" "S58: the outside-the-window comment is excluded"
  assert_out "$dpath" "## Attachments" "S58: the attachment feed renders as a section"
  assert_out "$dpath" "screenshot.png" "S58: attachment metadata pointers render"
  assert_out "$dpath" "## Git history" "S58: the git half renders as a section"
  assert_out "$dpath" "branch: main" "S58: the branch is recorded"
  assert_out "$dpath" "version: 9.9.9" "S58: the VERSION file is recorded"
  assert_out "$dpath" "feat: digest fixture commit" "S58: the commit oneline is recorded"
  local n; n=$(wc -c <"$dpath")
  (( n <= 8192 )) && ok "S58: the digest stays inside the 8192-byte cap ($n B)" \
    || bad "S58: the digest exceeded the cap — $n B"
  # the digest is silent by contract: no watch.log lines about it
  local lf="$SB/home/.local/state/agenty/watch.log"
  if grep -qi "digest" "$lf" 2>/dev/null; then
    bad "S58: the digest refresh logged to watch.log (silent by contract)"
  else
    ok "S58: the digest refresh logs nothing to watch.log"
  fi
}

s59_digest_ttl_and_kill_switch() {
  echo "== S59 GO runner: the digest TTL gate and the WATCH_CONTEXT=off kill switch (LOCA-190) =="
  if ! ensure_go_bin; then skipnote "s59_digest_ttl_and_kill_switch" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s59
  local proj dpath
  proj=$(new_project alpha)
  write_metrics 0 0
  digest_seed_fixtures "$proj"
  write_boardmap "$proj"
  run_watch_go "$SB/out1.txt"
  dpath=$(digest_path "$proj")
  [[ -f "$dpath" ]] && ok "S59: pass 1 built the digest" \
    || { bad "S59: pass 1 left no digest at $dpath"; return 0; }
  # a new Done task lands on the board — inside the TTL the digest must NOT
  # rebuild (the tick would otherwise re-read the board on every pass).
  jq '. + [{"id":"t191","name":"later task","title":"later task","number":191,"status_id":"st-done","sprint_id":"sp-new","task_type_id":"ty-task"}]' \
    "$SUITE/live/board-tasks.json" > "$SUITE/live/board-tasks.json.tmp" \
    && mv "$SUITE/live/board-tasks.json.tmp" "$SUITE/live/board-tasks.json"
  run_watch_go "$SB/out2.txt"
  assert_no_out "$dpath" "#191 — later task" "S59: a fresh digest is not rebuilt inside the TTL"
  # age the file past the default 15-minute TTL → the next tick rebuilds it.
  touch -d '2 hours ago' "$dpath"
  run_watch_go "$SB/out3.txt"
  assert_out "$dpath" "#191 — later task" "S59: a stale digest rebuilds with the new board state"
  # the kill switch: WATCH_CONTEXT=off → the tick writes nothing at all.
  rm -f "$dpath"
  run_watch_go "$SB/out4.txt" WATCH_CONTEXT=off
  [[ ! -e "$dpath" ]] && ok "S59: WATCH_CONTEXT=off writes no digest" \
    || bad "S59: WATCH_CONTEXT=off still wrote $dpath"
}

# S60 — LOCA-221: the fast-turn double delivery on a capability-less adapter.
# The readyonly stub (ready/proc/idle declared, NO conv-log-dir — opencode's
# shape) gets a fake turn that finishes INSIDE the 15 s verify window
# (busy=3). Old code: no pane signal was polled during the window, so by the
# post-window guard the REPL was back at its idle footer, the guard read
# "Enter lost", and attempt 3 re-typed the prompt into a session that already
# had it — opencode received every task prompt twice (2026-12-22: two
# identical user messages 30 s apart in opencode.db). The fix polls the busy
# signal IN the window (subPoll's rule: busy is submission evidence only
# without a conv channel); the running turn proves the Enter landed and the
# prompt is delivered exactly once. Companion to S35 (never-busy → the
# honest failure line), same fixture family.
s60_fast_turn_single_delivery() {
  echo "== S60 capability-less adapter + fast turn → busy-during-window, prompt delivered ONCE (LOCA-221) =="
  if ! ensure_go_bin; then skipnote "s60_fast_turn_single_delivery" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s60
  local proj now rec n
  proj=$(new_project alpha); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_stub_registry readyonly
  rec="$SB/prompts-received.log"
  # busy=3: the fake turn runs 3 s — well inside the 15 s verify window — so
  # the in-window busy poll sees "stub-working" and the loop stops at attempt 1.
  make_stub_repl record 3 "$rec" ""
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  assert_out "$SB/out.txt" "spawned PULL" "decision: PULL spawn on the readyonly stub"
  assert_log "submission verify skipped" "no conv-log-dir → the once-per-spawn skip line still fires (LOCA-67)"
  assert_log "during the verify window" "the busy-during-window verdict is logged"
  assert_log "LOCA-11/221" "the verdict names both guards (LOCA-11 + the LOCA-221 fix)"
  assert_log "treating the prompt as submitted" "LOCA-11 wording on the new channel"
  assert_nolog "attempt 2/3" "no retry after a busy-during-window verdict"
  assert_nolog "prompt not confirmed submitted" "no false failure — the prompt WAS delivered"
  assert_nolog "typed + VERIFIED" "nothing claims conv verification for a capability-less adapter"
  n=$(wc -l < "$rec" 2>/dev/null || echo 0)
  if [[ "$n" == 1 ]] && grep -qF "Check this project" "$rec"; then
    ok "the PULL prompt reached the stub REPL exactly once"
  else
    bad "expected the prompt once, got $n received line(s) in $rec"
  fi
}

# --------------------------------------------- git-bump cross-check (LOCA-190)
# The maintenance watcher's currency findings gain a git cross-check: a
# coordinate a commit inside the window already bumped in the ecosystem's
# manifests is dropped with a logged reason (the LOCA-143 discipline —
# unknown never drops, LTS/security never pass through the cross-check).

# The shared repo fixture for the bump scenarios: package.json pinned 30 days
# ago (outside the 14-day window), then lodash bumped today (inside it).
m31_seed_repo() { # $1=proj
  local proj="$1" old
  # GIT_*_DATE takes @epoch, not approxidate strings ("30 days ago" is a
  # fatal: invalid date format — the pin commit would silently vanish and
  # the bump commit would carry BOTH coordinates into the window).
  old=$(date -d '30 days ago' +%s)
  mkdir -p "$proj"
  git_fx -C "$proj" init -q -b main
  # MULTI-LINE, like every real manifest: a one-line package.json would put
  # axios on the SAME changed line as the lodash bump, and the hunk check
  # (correctly) reads that as evidence for axios too.
  printf '{\n  "dependencies": {\n    "lodash": "4.17.20",\n    "axios": "1.6.0"\n  }\n}\n' > "$proj/package.json"
  git_fx -C "$proj" add -A
  GIT_AUTHOR_DATE="@$old" GIT_COMMITTER_DATE="@$old" \
    git_fx -C "$proj" -c user.email=s@t -c user.name=s commit -qm "chore: pin deps" >/dev/null
  printf '{\n  "dependencies": {\n    "lodash": "4.17.21",\n    "axios": "1.6.0"\n  }\n}\n' > "$proj/package.json"
  git_fx -C "$proj" add -A
  git_fx -C "$proj" -c user.email=s@t -c user.name=s commit -qm "chore: bump lodash" >/dev/null
}

m31_git_bump_drop_and_digest_refresh() {
  echo "== M31 git-bump cross-check: a bumped coordinate drops, the control files, the digest refreshes (LOCA-190) =="
  new_sandbox m31
  local proj report dfile
  proj=$(new_project mrepo)
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # lodash: current 4.17.21 → latest 4.18.0 (currency); axios: 1.6.0 → 1.7.0.
  # No npm-versions fixture → the compatible-line list is unavailable → the
  # registry target stands (the conservative fallback). Empty audit → no
  # security findings, so the only findings are the two currency ones.
  write_maint_npm \
    '{"lodash":{"current":"4.17.21","latest":"4.18.0"},"axios":{"current":"1.6.0","latest":"1.7.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{},"metadata":{"vulnerabilities":{}}}'
  m31_seed_repo "$proj"
  # the digest-refresh face: a stub `agenty context <dir> --path` answering
  # with a fixture digest the scenario pre-creates (the Go builder itself is
  # covered by the unit tests and the smoke section — this asserts the
  # watcher's wiring: the call, the -x gate, the report line).
  dfile="$SB/home/.local/state/agenty/context/digest.md"
  mkdir -p "$(dirname "$dfile")"
  printf 'SENTINEL digest for M31\n' > "$dfile"
  local dbin="$SUITE/live/bin-context-stub"
  cat > "$dbin" <<EOF
#!/usr/bin/env bash
[[ "\${1:-}" == "context" && "\${3:-}" == "--path" ]] || exit 1
printf '%s\n' "$dfile"
EOF
  chmod +x "$dbin"
  echo "MAINT_AGENTY_BIN=\"$dbin\"" >> "$SB/home/.config/agenty/maintenance.conf"
  run_maint "$SB/out1.txt" --once
  report="$SB/home/.local/state/agenty/maintenance/last-report.md"
  assert_out "$SB/out1.txt" "box idle" "M31: idle box scans"
  assert_out "$SB/out1.txt" "context drop: npm/lodash" "M31: the bumped coordinate drops with a logged reason"
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M31: exactly one task created (the unbumped control)" \
    || bad "M31: expected 1 created task, got $n"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'axios' \
    && ok "M31: the unbumped control (axios) still files" \
    || bad "M31: the unbumped control did not file"
  grep -q 'lodash' "$SUITE/live/created-tasks.jsonl" 2>/dev/null \
    && bad "M31: the bumped lodash leaked into a created task" \
    || ok "M31: no task for the bumped coordinate"
  [[ -s "$report" ]] && ok "M31: report mirror written" \
    || bad "M31: report mirror missing"
  assert_out "$report" "digests refreshed: 1" "M31: the report counts the refreshed digest"
  assert_out "$report" "$dfile" "M31: the report lists the digest path"
  assert_out "$report" "npm/lodash — bumped in" "M31: the report lists the git-bump drop"
}

m32_context_kill_switch() {
  echo "== M32 MAINT_CONTEXT=off restores the old behavior (LOCA-190) =="
  new_sandbox m32
  local proj report
  proj=$(new_project mrepo)
  write_maint_conf "$proj|npm|."
  echo 'MAINT_CONTEXT="off"' >> "$SB/home/.config/agenty/maintenance.conf"
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm \
    '{"lodash":{"current":"4.17.21","latest":"4.18.0"},"axios":{"current":"1.6.0","latest":"1.7.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{},"metadata":{"vulnerabilities":{}}}'
  m31_seed_repo "$proj"
  run_maint "$SB/out1.txt" --once
  report="$SB/home/.local/state/agenty/maintenance/last-report.md"
  assert_no_out "$SB/out1.txt" "context drop" "M32: the kill switch drops nothing"
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] && ok "M32: both currency findings file (old behavior)" \
    || bad "M32: expected 2 created tasks, got $n"
  assert_no_out "$report" "## Context" "M32: the report carries no context section"
}

m33_no_git_repo_keeps_finding() {
  echo "== M33 unknown never drops: a non-git target files exactly as reported (LOCA-190) =="
  new_sandbox m33
  local proj report
  proj=$(new_project nogitrepo)   # a plain directory — no .git anywhere near
  write_maint_conf "$proj|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_maint_npm \
    '{"express":{"current":"4.18.0","latest":"4.19.0"}}' \
    '{"auditReportVersion":2,"vulnerabilities":{},"metadata":{"vulnerabilities":{}}}'
  printf '{"dependencies":{"express":"4.18.0"}}\n' > "$proj/package.json"
  run_maint "$SB/out1.txt" --once
  report="$SB/home/.local/state/agenty/maintenance/last-report.md"
  assert_out "$SB/out1.txt" "box idle" "M33: idle box scans"
  assert_no_out "$SB/out1.txt" "context drop" "M33: no drop without git evidence"
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M33: the non-git control files exactly as reported" \
    || bad "M33: expected 1 created task, got $n"
  jq -r '.description|tostring' "$SUITE/live/created-tasks.jsonl" 2>/dev/null | grep -q 'express' \
    && ok "M33: the finding names the coordinate" \
    || bad "M33: the created task does not name express"
  assert_out "$report" "digests refreshed: 0" "M33: the absent digest binary skips silently (0 refreshed)"
  assert_out "$report" "git-bump drops: none this pass" "M33: no drops this pass"
}

# M34 — LOCA-259: no key → the NVD layer skips gracefully. The key is the
# operator's credential (machine-level, ~/.config/agenty/nvd.env); without it
# the layer is inert — ONE log line, the pass stays green, no CVE findings are
# filed even when the corpus fixture would have matched, the API is never
# called, and --status says why. The AC's "degrades gracefully without a key"
# clause, end to end.
m34_nvd_no_key_skips_gracefully() {
  echo "== M34 NVD layer without a key — one-line skip, pass stays green (LOCA-259) =="
  new_sandbox m34
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_cves   # the fixture WOULD answer — but there is no key, so it is never fetched
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M34: the currency finding still files (pass stays green)" \
    || bad "M34: expected 1 created task (currency only), got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$titles" != *"sec(gradle)"* ]] && ok "M34: no security finding without a key" \
    || bad "M34: a security finding was filed without a key: $titles"
  assert_out "$SB/out1.txt" "NVD layer skipped" "M34: the skip is logged"
  assert_no_out "$SB/out1.txt" "NVD corpus refreshed" "M34: no refresh happened"
  [[ ! -e "$SB/home/.local/state/agenty/nvd/watermark" ]] \
    && ok "M34: no watermark written (the layer never ran)" \
    || bad "M34: watermark exists without a key"
  [[ ! -e "$SUITE/live/nvd-auth.log" ]] \
    && ok "M34: the API was never called" \
    || bad "M34: an NVD call was made without a key"
  # --status renders the layer's state, read-only.
  run_maint "$SB/out2.txt" --status
  assert_out "$SB/out2.txt" "nvd layer" "M34: --status names the NVD layer"
  assert_out "$SB/out2.txt" "NO KEY" "M34: --status says the key is missing"
}

# M35 — LOCA-259: the full layer with a key — the incremental refresh writes
# corpus + watermark + status, the gradle scan matches resolved coordinates
# against it (version-RANGE and exact-version CVEs, the product family rule),
# the finding files through the EXISTING security path (fingerprint with
# severity, Todo lane, CVE id in the description), and a re-scan comments on
# both open tasks instead of duplicating (the LOCA-141 dedupe untouched).
m35_nvd_refresh_match_and_dedupe() {
  echo "== M35 NVD layer with a key — refresh, corpus match, security finding, dedupe (LOCA-259) =="
  new_sandbox m35
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_key
  write_nvd_cves
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  run_maint "$SB/out1.txt" --once
  assert_out "$SB/out1.txt" "NVD corpus refreshed" "M35: the refresh runs with a key"
  # The corpus: trimmed NDJSON — the range CVE (CVSS v3.1) and the exact CVE
  # (CVSS v2 — the older metric shape the trim must read too).
  local corpus="$SB/home/.local/state/agenty/nvd/corpus.ndjson" c44 c23
  [[ -s "$corpus" ]] && ok "M35: corpus written" || bad "M35: corpus missing"
  c44=$(jq -c 'select(.id=="CVE-2021-44228")' "$corpus" 2>/dev/null | head -1)
  c23=$(jq -c 'select(.id=="CVE-2022-23305")' "$corpus" 2>/dev/null | head -1)
  [[ "$(jq -r '.severity' <<<"$c44")" == "critical" && "$(jq -r '.score' <<<"$c44")" == "10" ]] \
    && ok "M35: CVSS v3.1 metric trimmed (critical, score 10)" \
    || bad "M35: 44228 trim wrong: $c44"
  [[ "$(jq -r '.severity' <<<"$c23")" == "high" && "$(jq -r '.score' <<<"$c23")" == "9.8" ]] \
    && ok "M35: CVSS v2 metric read too (high, 9.8)" \
    || bad "M35: 23305 trim wrong: $c23"
  [[ "$(jq -r '.matches[0].startInc' <<<"$c44")" == "2.0" && "$(jq -r '.matches[0].endInc' <<<"$c44")" == "2.14.1" ]] \
    && ok "M35: the CPE version range parsed into the match record" \
    || bad "M35: 44228 match record wrong: $c44"
  [[ "$(jq -r '.matches[0].cpeVersion' <<<"$c23")" == "1.0" ]] \
    && ok "M35: the exact-version CPE parsed too" \
    || bad "M35: 23305 cpeVersion wrong: $c23"
  [[ -s "$SB/home/.local/state/agenty/nvd/watermark" ]] \
    && ok "M35: watermark written" || bad "M35: watermark missing"
  grep -qx "key" "$SUITE/live/nvd-auth.log" 2>/dev/null \
    && ok "M35: the apiKey header traveled with the request" \
    || bad "M35: apiKey header not seen"
  # The findings: currency + ONE security task; the security title follows the
  # existing format, the fingerprint carries the severity, the description
  # carries the CVE id, and the lane is Todo (security is a critical kind).
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] && ok "M35: currency + security findings filed" \
    || bad "M35: expected 2 created tasks, got $n"
  local sec stid
  sec=$(jq -rs 'map(select((.title|tostring)|startswith("sec(gradle)")))|.[0]' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$(jq -r '.title' <<<"$sec")" == "sec(gradle): org.apache.logging.log4j:log4j-core — critical vulnerability" ]] \
    && ok "M35: the security title follows the existing format" \
    || bad "M35: security title wrong: $(jq -r '.title' <<<"$sec")"
  jq -r '.description|tostring' <<<"$sec" | grep -q "CVE-2021-44228" \
    && ok "M35: the description carries the CVE id" \
    || bad "M35: CVE id missing from the description"
  jq -r '.description|tostring' <<<"$sec" | grep -q "MAINT-FP: maint:proj1:gradle:org.apache.logging.log4j:log4j-core:critical" \
    && ok "M35: the fingerprint carries the severity (the existing security rule)" \
    || bad "M35: fingerprint wrong"
  stid=$(jq -r '.status_id' <<<"$sec")
  [[ "$stid" == "$(jq -r '.data.items[]? | select(.category=="todo") | .id' "$SUITE/live/board-task-statuses.json" | head -1)" ]] \
    && ok "M35: security findings route to the Todo lane (critical kind)" \
    || bad "M35: security finding not in the Todo lane"
  # Re-scan: dedupe comments on BOTH open tasks, nothing new created.
  run_maint "$SB/out2.txt" --once
  local n2 c2; n2=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n2=${n2:-0}
  c2=$(grep -c . "$SUITE/live/created-comments.jsonl" 2>/dev/null || true); c2=${c2:-0}
  [[ "$n2" == 2 && "$c2" == 2 ]] \
    && ok "M35: the re-scan comments on both open tasks (no duplicates)" \
    || bad "M35: re-scan expected 2 created / 2 commented, got $n2 / $c2"
}

# M36 — LOCA-259: fail-closed. The refresh fails (the stub answers 500): the
# NVD layer is SKIPPED for the pass (a failed refresh never files CVE
# findings — unknown ≠ empty), the pass stays green, the currency findings
# still file, the watermark stays untouched, and status.json records the
# error (what the MCP corpus-status tool surfaces).
m36_nvd_refresh_failure_fails_closed() {
  echo "== M36 NVD refresh failure — layer skipped, pass green (LOCA-259) =="
  new_sandbox m36
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_key
  write_nvd_cves
  touch "$SUITE/live/fail-nvd"
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  run_maint "$SB/out1.txt" --once
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 1 ]] && ok "M36: the pass stayed green — currency filed, no CVE findings" \
    || bad "M36: expected 1 created task, got $n"
  local titles; titles=$(jq -rs 'map(.title)|join(" | ")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null)
  [[ "$titles" != *"sec(gradle)"* ]] && ok "M36: a failed refresh never files CVE findings" \
    || bad "M36: a security finding was filed on a failed refresh"
  assert_out "$SB/out1.txt" "NVD layer skipped" "M36: the fail-closed skip is logged"
  [[ ! -e "$SB/home/.local/state/agenty/nvd/watermark" ]] \
    && ok "M36: the watermark is untouched (the next refresh retries from it)" \
    || bad "M36: watermark written on a failed refresh"
  local err; err=$(jq -r '.last_error // empty' "$SB/home/.local/state/agenty/nvd/status.json" 2>/dev/null)
  [[ -n "$err" ]] && ok "M36: status.json records the error" \
    || bad "M36: status.json has no last_error"
  grep -qx "key" "$SUITE/live/nvd-auth.log" 2>/dev/null \
    && ok "M36: the attempt carried the key (the failure is the API's, not a missing key)" \
    || bad "M36: no keyed call was made"
}

# M37 — LOCA-259: the match core directly — version-RANGE semantics (the
# corpus's CPE match constraints judged with ver_ge, the watcher's own
# comparator), the product family rule (log4j-core ↔ NVD product "log4j"),
# case-insensitivity, exact-version CVEs, and a malformed corpus line that
# never breaks the match. No HTTP, no board: the layer's decision core, pure.
m37_nvd_match_core() {
  echo "== M37 NVD match core — ranges, family rule, case, exact version (LOCA-259) =="
  new_sandbox m37
  local nvmdir="$SB/home/.local/state/agenty/nvd" nvdsh
  nvdsh="$(dirname "$MAINT_SH")/nvd.sh"
  mkdir -p "$nvmdir"
  sed -n '/^ver_ge()/,/^}/p' "$MAINT_SH" > "$SUITE/live/ver_ge_nvd.sh"
  {
    printf '%s\n' '{"id":"CVE-GARBAGE"'   # a malformed line — skipped, never fatal
    printf '%s\n' '{"id":"CVE-2021-44228","severity":"critical","score":"10.0","summary":"Log4Shell","matches":[{"vendor":"apache","product":"log4j","cpeVersion":"*","startInc":"2.0","startExc":"","endInc":"2.14.1","endExc":"","vuln":true}]}'
    printf '%s\n' '{"id":"CVE-2022-23305","severity":"high","score":"9.8","summary":"DBLP SQLi","matches":[{"vendor":"apache","product":"dblp","cpeVersion":"1.0","startInc":"","startExc":"","endInc":"","endExc":"","vuln":true}]}'
  } > "$nvmdir/corpus.ndjson"
  local res
  res=$("$BASH_RUN" -c '
    source "$1"                 # ver_ge — the comparator the ranges rest on
    MAINT_NVD_STATE="$2"
    source "$3"                 # nvd.sh — brings its own log fallback
    printf "r1=%s\n" "$(nvd_match_coordinate log4j 2.14.1 | head -1 | cut -d"|" -f1)"
    printf "r2=%s\n" "$(nvd_match_coordinate log4j 2.15.0 | head -1 | cut -d"|" -f1)"
    printf "r3=%s\n" "$(nvd_match_coordinate log4j-core 2.14.1 | head -1 | cut -d"|" -f1)"
    printf "r4=%s\n" "$(nvd_match_coordinate LOG4J 2.14.1 | head -1 | cut -d"|" -f1)"
    printf "r5=%s\n" "$(nvd_match_coordinate dblp 1.0 | head -1 | cut -d"|" -f1)"
    printf "r6=%s\n" "$(nvd_match_coordinate dblp 1.1 | head -1 | cut -d"|" -f1)"
    printf "r7=%s\n" "$(nvd_match_coordinate unknown-product 2.14.1 | head -1 | cut -d"|" -f1)"
    printf "r8=%s\n" "$(nvd_match_coordinate log4jx 2.14.1 | head -1 | cut -d"|" -f1)"
  ' _ "$SUITE/live/ver_ge_nvd.sh" "$nvmdir" "$nvdsh")
  [[ "$res" == *$'\n r1=CVE-2021-44228'* || "$res" == *"r1=CVE-2021-44228"* ]] \
    && ok "M37: range match (2.14.1 inside 2.0–2.14.1)" \
    || bad "M37: range match failed — got: $res"
  for pair in 'r2=' 'r6=' 'r7=' 'r8='; do
    grep -qx "$pair" <<<"$res" || bad "M37: $pair should be empty (out of range / no match) — got: $res"
  done
  [[ "$res" == *"r3=CVE-2021-44228"* && "$res" == *"r4=CVE-2021-44228"* ]] \
    && ok "M37: the family rule (log4j-core ↔ log4j) and case-insensitivity match" \
    || bad "M37: family/case match failed — got: $res"
  [[ "$res" == *"r5=CVE-2022-23305"* ]] \
    && ok "M37: the exact-version CVE matches its version only" \
    || bad "M37: exact-version match failed — got: $res"
}

# SCRE-888 — vendor-gated NVD matching. The watcher's family rule matched an
# artifact's name FRAGMENT against NVD's product families, so
# org.apache.commons:commons-text cited the CVEs of Fedora Commons / Drupal
# Commons (product "commons") — the SCRE-784/785 false-positive class. M48
# proves the gate: a family whose vendor disagrees with the coordinate's is
# suppressed and surfaced for manual judgement, while genuine matches still
# file — exact after -/_ normalization (Text4Shell class) and family with
# vendor agreement (Log4Shell class). The vendor hint is the group's SECOND
# SEGMENT of any dotted group (SCRE-793: nl.martijndwars → martijndwars),
# so non-enumerated TLDs gate too.
m48_nvd_vendor_gated_matching() {
  echo "== M48 NVD vendor-gated matching — family collisions suppressed (SCRE-888) =="
  new_sandbox m48
  local nvmdir="$SB/home/.local/state/agenty/nvd" nvdsh
  nvdsh="$(dirname "$MAINT_SH")/nvd.sh"
  mkdir -p "$nvmdir"
  sed -n '/^ver_ge()/,/^}/p' "$MAINT_SH" > "$SUITE/live/ver_ge_nvd.sh"
  {
    # The collision family — NVD's product "commons" belongs to Fedora Commons
    # and to Acquia's Drupal Commons module, never to Apache Commons artifacts.
    printf '%s\n' '{"id":"CVE-FP-FEDORA","severity":"high","score":"7.5","summary":"Fedora Commons","matches":[{"vendor":"fedoraproject","product":"commons","cpeVersion":"","startInc":"1.0","startExc":"","endInc":"9.9","endExc":"","vuln":true}]}'
    printf '%s\n' '{"id":"CVE-FP-ACQUIA","severity":"medium","score":"5.0","summary":"Acquia Commons","matches":[{"vendor":"acquia","product":"commons","cpeVersion":"","startInc":"1.0","startExc":"","endInc":"9.9","endExc":"","vuln":true}]}'
    # The web-push collision (SCRE-793) — product "web" is Engeman Web, and the
    # coordinate's group carries a non-enumerated TLD: the second segment gates.
    printf '%s\n' '{"id":"CVE-FP-ENGEMAN","severity":"high","score":"7.3","summary":"Engeman Web password recovery","matches":[{"vendor":"engeman","product":"web","cpeVersion":"","startInc":"1.0","startExc":"","endInc":"12.0.0.2","endExc":"","vuln":true}]}'
    # The genuine records: an exact match after -/_ normalization, a family
    # match with vendor agreement, and a hyphenated NVD product.
    printf '%s\n' '{"id":"CVE-TP-EXACT","severity":"critical","score":"9.8","summary":"Commons Text interpolation","matches":[{"vendor":"apache","product":"commons_text","cpeVersion":"","startInc":"1.5","startExc":"","endInc":"1.11","endExc":"","vuln":true}]}'
    printf '%s\n' '{"id":"CVE-TP-FAMILY","severity":"critical","score":"10.0","summary":"Log4Shell","matches":[{"vendor":"apache","product":"log4j","cpeVersion":"","startInc":"2.0","startExc":"","endInc":"2.14.1","endExc":"","vuln":true}]}'
    printf '%s\n' '{"id":"CVE-TP-HYPHEN","severity":"high","score":"7.0","summary":"Commons HttpClient","matches":[{"vendor":"apache","product":"commons-httpclient","cpeVersion":"","startInc":"3.0","startExc":"","endInc":"4.0","endExc":"","vuln":true}]}'
  } > "$nvmdir/corpus.ndjson"
  local res
  res=$("$BASH_RUN" -c '
    source "$1"
    MAINT_NVD_STATE="$2"
    source "$3"
    # The collision coordinate, with its real Maven group (vendor hint: apache).
    o1=$(nvd_match_coordinate commons-text 1.10.0 org.apache.commons)
    printf "r1_hits=%s\n" "$(grep -v "^~" <<<"$o1" | cut -d"|" -f1 | sort | paste -sd" " -)"
    printf "r1_supp=%s\n" "$(grep "^~" <<<"$o1" | sort | paste -sd" " -)"
    # The web-push coordinate — a non-enumerated-TLD group still gates.
    o2=$(nvd_match_coordinate web-push 5.1.2 nl.martijndwars)
    printf "r6_hits=%s\n" "$(grep -v "^~" <<<"$o2" | cut -d"|" -f1 | paste -sd" " -)"
    printf "r6_supp=%s\n" "$(grep "^~" <<<"$o2" | paste -sd" " -)"
    # A genuine family match with vendor agreement still files.
    printf "r3=%s\n" "$(nvd_match_coordinate log4j-core 2.14.1 org.apache.logging.log4j | grep -c CVE-TP-FAMILY)"
    # Backward compat: without a group the family rule fires ungated (M37 shape).
    printf "r4=%s\n" "$(nvd_match_coordinate log4j-core 2.14.1 | grep -c CVE-TP-FAMILY)"
    # A hyphenated NVD product matches its hyphenated artifact (normalization).
    printf "r5=%s\n" "$(nvd_match_coordinate commons-httpclient 3.1 org.apache.httpcomponents | grep -c CVE-TP-HYPHEN)"
  ' _ "$SUITE/live/ver_ge_nvd.sh" "$nvmdir" "$nvdsh")
  local v
  v=$(grep "^r1_hits=" <<<"$res" | cut -d= -f2-)
  # The regression guard (AC3): if the matcher ever falls back to name-fragment
  # matching, the FP CVEs reappear in r1_hits and this equality fails.
  [[ "$v" == "CVE-TP-EXACT" ]] \
    && ok "M48: the collision family is suppressed; the genuine match files" \
    || bad "M48: family collision leaked into hits (or the genuine match was lost) — r1_hits: $v"
  v=$(grep "^r1_supp=" <<<"$res" | cut -d= -f2-)
  [[ "$v" == *"~CVE-FP-FEDORA fedoraproject:commons"* && "$v" == *"~CVE-FP-ACQUIA acquia:commons"* ]] \
    && ok "M48: the suppressed collisions surface for manual judgement" \
    || bad "M48: suppression lines missing — r1_supp: $v"
  v=$(grep "^r6_hits=" <<<"$res" | cut -d= -f2-)
  [[ -z "$v" ]] \
    && ok "M48: the web-push collision files nothing (AC1)" \
    || bad "M48: the web-push collision leaked a hit — r6_hits: $v"
  v=$(grep "^r6_supp=" <<<"$res" | cut -d= -f2-)
  [[ "$v" == *"~CVE-FP-ENGEMAN engeman:web"* ]] \
    && ok "M48: a non-enumerated-TLD group gates too (SCRE-793 class)" \
    || bad "M48: nl.* group not gated — r6_supp: $v"
  [[ "$res" == *"r3=1"* && "$res" == *"r4=1"* && "$res" == *"r5=1"* ]] \
    && ok "M48: genuine matches survive — family+vendor, no-group compat, hyphen normalization" \
    || bad "M48: a genuine match was lost — got: $res"
}

# LOCA-260 — the context-aware maintainer. M38–M43 prove the six acceptance
# criteria hermetically (no live network, no real tooling):
#   M38 Go ecosystem — detection from go.mod contents, currency via the module
#       proxy fixture (compatible-line resolution rides the shared path),
#       govulncheck vulns filed through the security lane; indirect requires
#       never file currency (transitive noise)
#   M39 present-but-unscannable → toolgap MISCONFIGURATION findings with
#       remediation guidance — "scan unavailable" never reads as a silent
#       zero; the proxy-based Go currency still files with the toolchain
#       absent (it needs no toolchain). The expected toolgap set is COMPUTED
#       by the watcher's own resolver under the scenario environment (LOCA-
#       271: the old "npm is off PATH" assumption failed CI-only on runners
#       that ship npm), and both branches — tool unresolvable vs. resolvable
#       — run on every machine via a planted-npm sandbox.
#   M40 SAST — committed-secret / injection / insecure-config rules fire, the
#       secret VALUE is redacted from the task text, a critical SAST finding
#       mails, and the pass provably never edits project code (the
#       report-and-schedule hard limit, checksummed before/after)
#   M41 dynamic toolchain resolution — the .nvmrc-declared nvm node wins over
#       the PATH npm; a project without a declaration falls back to PATH
#   M42 rust detected — scanner not wired: an honest coverage gap in the log
#       and the report, never a board task for a framework capability gap
#   M43 auto detection — go + npm + pip all detected from contents in one
#       project, each scanned, each rendered as its own report section

m38_go_detection_currency_vulns() {
  echo "== M38 Go ecosystem — detection, proxy currency, govulncheck (LOCA-260) =="
  new_sandbox m38
  local proj; proj=$(new_project proj1)
  # An AUTO (legacy "none") target: the ecosystem is detected from contents.
  write_maint_conf "$proj|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # The project's real stack: a Go module with one direct + one indirect require.
  cat > "$proj/go.mod" <<'EOF'
module example.com/proj1

go 1.24

require (
	github.com/example/dep v1.0.0
	github.com/example/indirect v0.5.0 // indirect
)
EOF
  # Proxy fixture: a newer stable within the line + a cross-major one — the
  # compatible-line rule must file v1.2.0 and signal nothing here.
  write_goproxy_list github.com/example/dep v1.0.0 v1.2.0 v2.0.0
  # Scenario-local go + govulncheck stubs FIRST on PATH (the sandbox HOME has
  # no toolchain; the stubs make the pass deterministic on any machine).
  mkdir -p "$SUITE/scen-m38-bin"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$SUITE/scen-m38-bin/go"
  cat > "$SUITE/scen-m38-bin/govulncheck" <<EOF
#!/usr/bin/env bash
printf 'govulncheck cwd=%s args=%s\n' "\$PWD" "\$*" >> "$SUITE/live/govuln-calls.log"
cat "$SUITE/live/govuln-report.json"
EOF
  chmod +x "$SUITE/scen-m38-bin/go" "$SUITE/scen-m38-bin/govulncheck"
  # LOCA-269: the fixture is a govulncheck v1.11.0 STREAM (JSON protocol
  # v1.0.0) — config/SBOM/progress/osv events plus three `finding` events:
  # two for GO-2023-1571 (dedupe by osv + package aggregation across the
  # trace) and one for GO-2024-9999 with an EMPTY fixed_version (no fix may
  # be claimed). The pre-LOCA-269 fixture used the removed
  # .vulnerabilities[]/.findings[] shape — which is exactly why the suite
  # never caught the silent-zero parser defect against the real tool.
  cat > "$SUITE/live/govuln-report.json" <<'EOF'
{"config":{"protocol_version":"v1.0.0","scanner_name":"govulncheck","scanner_version":"v1.11.0","db":"https://vuln.go.dev","db_last_modified":"2026-12-16T21:59:06Z","scan_level":"symbol","scan_mode":"source"}}
{"SBOM":{"go_version":"go1.24.0","modules":[{"path":"example.com/proj1","version":""}],"roots":["example.com/proj1"]}}
{"progress":{"message":"Fetching vulnerabilities from the database..."}}
{"progress":{"message":"Checking the code against the vulnerabilities..."}}
{"osv":{"schema_version":"1.6.3","id":"GO-2023-1571","modified":"2023-06-01T00:00:00Z","published":"2023-01-01T00:00:00Z","aliases":[],"summary":"test vuln in dep","details":"d","affected":[],"references":[],"database_specific":{}}}
{"osv":{"schema_version":"1.6.3","id":"GO-2024-9999","modified":"2024-01-01T00:00:00Z","published":"2024-01-01T00:00:00Z","aliases":[],"summary":"stdlib vuln","details":"d","affected":[],"references":[],"database_specific":{}}}
{"finding":{"osv":"GO-2023-1571","fixed_version":"v1.2.3","trace":[{"module":"github.com/example/dep","version":"v1.0.0","package":"github.com/example/dep","function":"Do","position":{"filename":"dep.go","offset":100,"line":10,"column":5}}]}}
{"finding":{"osv":"GO-2023-1571","fixed_version":"v1.2.3","trace":[{"module":"github.com/example/dep","version":"v1.0.0","package":"github.com/example/dep/sub","function":"Get"}]}}
{"finding":{"osv":"GO-2024-9999","fixed_version":"","trace":[{"module":"stdlib","version":"go1.24.0","package":"net/http"}]}}
EOF
  run_maint "$SB/out1.txt" --once PATH="$SUITE/scen-m38-bin:$SUITE/stubbin:$PATH"
  assert_out "$SB/out1.txt" "detected ecosystems" "M38: detection from contents is logged"
  assert_out "$SB/out1.txt" "go" "M38: the go ecosystem was detected from go.mod"
  local titles desc nsec d9999
  titles=$(jq -rs 'map(.title)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  desc=$(jq -rs 'map(.description|tostring)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  [[ "$titles" == *"deps(go): github.com/example/dep v1.0.0 → v1.2.0"* ]] \
    && ok "M38: currency filed at the within-line stable target" \
    || bad "M38: go currency finding missing/wrong — titles: $titles"
  # LOCA-269: the v1.11.0 stream's findings are filed — ONE task per unique
  # osv (the two GO-2023-1571 events dedupe), packages aggregated across the
  # trace, the link built from the osv id.
  nsec=$(printf '%s\n' "$titles" | grep -c '^sec(go):' || true); nsec=${nsec:-0}
  [[ "$nsec" == 2 ]] \
    && ok "M38: the stream filed exactly 2 security findings (dedupe by osv)" \
    || bad "M38: expected 2 sec(go) findings, got $nsec — titles: $titles"
  [[ "$titles" == *"sec(go): GO-2023-1571"* && "$titles" == *"sec(go): GO-2024-9999"* ]] \
    && ok "M38: both osv ids filed through the security lane" \
    || bad "M38: govulncheck findings missing — titles: $titles"
  [[ "$desc" == *"github.com/example/dep, github.com/example/dep/sub"* && "$desc" == *"fixed in v1.2.3"* ]] \
    && ok "M38: packages aggregated across trace events + fixed version carried" \
    || bad "M38: package aggregation / fixed version wrong — desc: $desc"
  # GO-2024-9999 carries an empty fixed_version — its own description must
  # name the stdlib hit and claim NO fix.
  d9999=$(jq -rs 'map(select(.title|contains("GO-2024-9999"))) | map(.description|tostring) | join("")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  [[ "$d9999" == *"stdlib net/http"* && "$d9999" != *"fixed in"* ]] \
    && ok "M38: stdlib hit named; empty fixed_version claims no fix" \
    || bad "M38: GO-2024-9999 description wrong — $d9999"
  [[ "$titles" != *"indirect"* ]] \
    && ok "M38: the indirect require filed no currency task (transitive noise)" \
    || bad "M38: an indirect require filed a task"
  [[ "$titles" != *"toolgap"* ]] \
    && ok "M38: no toolgap with the toolchain present" \
    || bad "M38: unexpected toolgap finding"
  grep -q "cwd=$proj" "$SUITE/live/govuln-calls.log" 2>/dev/null \
    && ok "M38: govulncheck ran in the project root" \
    || bad "M38: govulncheck call not recorded"
}

m39_toolgap_misconfiguration_findings() {
  echo "== M39 present-but-unscannable → toolgap findings, never a silent zero (LOCA-260, LOCA-271) =="
  # LOCA-271: this scenario used to assume that PATH=/usr/bin:/bin excludes
  # npm — false on GitHub's ubuntu runners (npm is installed there), so the
  # npm toolgap never filed and the check failed CI-only while passing on
  # machines without a system npm. The expectation is no longer a host guess:
  # it is COMPUTED by the watcher's OWN resolver (tool_resolve, probed under
  # the exact scenario environment), and the function runs TWO branches —
  # the natural machine, and a sandbox with a planted npm (a stub in
  # $HOME/.local/bin, tool_resolve step 4) — so BOTH behavioral branches
  # (unresolvable → toolgap filed; resolvable → scan runs, NO toolgap) are
  # exercised on every machine, CI included.
  m39_branch m39a no
  m39_branch m39b yes
}

m39_branch() { # $1=sandbox tag  $2=plant-npm (yes|no)
  local tag="$1" plant="${2:-no}"
  new_sandbox "$tag"
  local jsproj goproj gradproj
  jsproj=$(new_project jsproj); goproj=$(new_project goproj); gradproj=$(new_project gradproj)
  write_maint_conf "$jsproj|npm|." "$goproj|none|." "$gradproj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$jsproj" "$goproj" "$gradproj"
  printf '{"name":"jsproj","version":"1.0.0"}\n' > "$jsproj/package.json"
  cat > "$goproj/go.mod" <<'EOF'
module example.com/goproj

go 1.24

require github.com/example/dep v1.0.0
EOF
  write_goproxy_list github.com/example/dep v1.0.0 v1.2.0
  printf 'plugins {\n  id "java"\n}\n' > "$gradproj/build.gradle"
  if [[ "$plant" == yes ]]; then
    # The runner-equivalent condition, deterministic on any host: a resolvable
    # npm in the sandbox HOME's well-known location (tool_resolve step 4).
    mkdir -p "$SB/home/.local/bin"
    cat > "$SB/home/.local/bin/npm" <<'EOF'
#!/usr/bin/env bash
# Stub npm (LOCA-271): valid empty answers — the scan runs, finds nothing.
case "${1:-}" in
  outdated) printf '{}\n' ;;
  audit)    printf '{"vulnerabilities":{}}\n' ;;
esac
exit 0
EOF
    chmod +x "$SB/home/.local/bin/npm"
  fi
  # PATH WITHOUT the suite stubbin: the pass sees only the base system
  # (/usr/bin:/bin) plus the sandbox HOME. What resolves on it is the
  # machine's own doing — which is exactly why the expectation is probed
  # below, never assumed (the LOCA-271 CI-only failure).
  run_maint "$SB/out1.txt" --once PATH="/usr/bin:/bin"
  local eco_lib; eco_lib="$(dirname "$MAINT_SH")/ecosystems.sh"
  [[ -f "$eco_lib" ]] || { bad "M39($tag): ecosystems library missing — cannot probe resolution"; return 1; }
  # The watcher's OWN resolver, under the exact scenario environment:
  # yes = the pass resolves this tool (no toolgap), no = a toolgap is filed.
  m39_resolves() { # $1=tool
    env -i PATH="/usr/bin:/bin" HOME="$SB/home" "$BASH_RUN" -c \
      "source '$eco_lib'; tool_resolve '$1' >/dev/null 2>&1" && echo yes || echo no
  }
  local npm_ok go_ok gvc_ok titles n
  npm_ok=$(m39_resolves npm)
  go_ok=$(m39_resolves go)
  gvc_ok=$(m39_resolves govulncheck)
  titles=$(jq -rs 'map(.title)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  # gradlew is project-local (the scenario has build.gradle but no wrapper) —
  # its toolgap files on EVERY host: the deterministic core of the check.
  [[ "$titles" == *"toolgap(gradle)"* ]] \
    && ok "M39($tag): gradlew toolgap filed — the gap IS the finding" \
    || bad "M39($tag): gradlew toolgap missing — titles: $titles"
  # go family: EXACTLY ONE toolgap (go, or govulncheck when go resolves) when
  # either is unresolvable. When BOTH resolve the real govulncheck runs against
  # the fixture module — its outcome is tool-dependent, so the count is not
  # asserted there (currency + remediation still bind below).
  if [[ "$go_ok" == no || "$gvc_ok" == no ]]; then
    n=$(printf '%s\n' "$titles" | grep -c '^toolgap(go)' || true); n=${n:-0}
    [[ "$n" == 1 ]] \
      && ok "M39($tag): one go-family toolgap (go=$go_ok govulncheck=$gvc_ok)" \
      || bad "M39($tag): expected 1 go-family toolgap (go=$go_ok govulncheck=$gvc_ok), got $n — titles: $titles"
  else
    ok "M39($tag): go+govulncheck both resolve here — real-scan outcome tool-dependent, count not asserted"
  fi
  # npm: filed iff unresolvable; NEVER when it resolves (the scan runs
  # instead — on the planted branch the stub answers valid-empty, so nothing
  # extra files; on a runner the real npm answers empty for a dep-less project).
  n=$(printf '%s\n' "$titles" | grep -c '^toolgap(npm)' || true); n=${n:-0}
  if [[ "$npm_ok" == no ]]; then
    [[ "$n" == 1 ]] \
      && ok "M39($tag): npm unresolvable → its toolgap filed" \
      || bad "M39($tag): expected the npm toolgap (npm unresolved), got $n — titles: $titles"
  else
    [[ "$n" == 0 ]] \
      && ok "M39($tag): npm resolves → no npm toolgap (the scan ran)" \
      || bad "M39($tag): npm resolved but a toolgap filed anyway — titles: $titles"
  fi
  # The proxy-based currency half files regardless of any toolchain.
  [[ "$titles" == *"deps(go): github.com/example/dep v1.0.0 → v1.2.0"* ]] \
    && ok "M39($tag): the proxy-based Go currency still files with the toolchain absent" \
    || bad "M39($tag): go currency finding missing — titles: $titles"
  # Remediation guidance travels with the toolgap task(s).
  jq -rs 'map(.description|tostring)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null \
    | grep -q 'Remediation' \
    && ok "M39($tag): remediation guidance travels with the task" \
    || bad "M39($tag): no remediation guidance in the filed descriptions"
}

m40_sast_static_security_analysis() {
  echo "== M40 SAST — secrets/injection/insecure-config, redacted, report-only (LOCA-260) =="
  new_sandbox m40
  local proj; proj=$(new_project proj1)
  # An inert-by-contents target (no manifests) — code-level analysis still
  # runs: SAST is ecosystem-independent (the bash-only project is exactly the
  # case the old watcher reported as "nothing to check").
  write_maint_conf "$proj|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  mkdir -p "$proj/src" "$proj/scripts"
  # Planted findings: the AWS docs' EXAMPLE key (published, never a real
  # credential), injection-shaped Python, a world-writable chmod; plus a
  # clean file proving the scanner is selective.
  #
  # The example key is ASSEMBLED from two quoted pieces on purpose
  # (LOCA-265, 2026-12-31): written as one literal, the fixture line itself
  # matched the scanner's AKIA pattern, so the maintenance watcher flagged
  # this very file on every pass — a self-referential false positive, and
  # Done tasks are closed history to the dedupe, so closing the filed task
  # could not stop the re-filing. The assembled value is byte-identical in
  # the sandbox project, so every M40 assertion below still tests the real
  # behavior (the scanner fires on it, and the value is redacted from the
  # filed task text).
  local aws_example_key="AKIA""IOSFODNN7EXAMPLE"
  printf 'package main\n\nconst awsKey = "%s"\n' "$aws_example_key" > "$proj/src/config.go"
  # The injection-shaped Python is ASSEMBLED from quoted fragments on
  # purpose too (LOCA-266, 2026-12-31): written as one literal, the fixture
  # line itself matched the scanner's injection patterns — the os-dot-system
  # call and the shell-equals-True keyword — so the maintenance watcher
  # flagged this very file on every pass: the same self-referential false
  # positive LOCA-265 fixed for the AWS key. The assembled value is
  # byte-identical in the sandbox project, so every M40 assertion below
  # still tests the real behavior (the scanner fires on the planted file).
  local py_shell_a="os"".system(cmd)"
  local py_shell_b="subprocess.run(cmd,"" shell""=True)"
  printf 'import os, subprocess\n\n%s\n%s\n' "$py_shell_a" "$py_shell_b" > "$proj/src/run.py"
  # The world-writable chmod is ASSEMBLED from quoted fragments on purpose
  # too (LOCA-268, 2026-12-31): written as one literal, the fixture line
  # itself matched the scanner's chmod-777 pattern, so the maintenance
  # watcher flagged this very file on every pass — the same self-referential
  # false positive LOCA-265/266 fixed for the AWS key and the shell
  # injection. The assembled value is byte-identical in the sandbox project,
  # so every M40 assertion below still tests the real behavior (the scanner
  # fires on the planted file).
  local sh_chmod_a="chmod"" 777"
  printf '#!/usr/bin/env bash\n%s "$DIR"\necho ok\n' "$sh_chmod_a" > "$proj/scripts/setup.sh"
  printf 'package main\n\nfunc main() {}\n' > "$proj/src/clean.go"
  local before after
  before=$(cat "$proj"/src/* "$proj"/scripts/* | sha256sum)
  run_maint "$SB/out1.txt" --once
  local titles; titles=$(jq -rs 'map(.title)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 3 && "$titles" == *"sast-aws-key"* && "$titles" == *"sast-shell-injection"* && "$titles" == *"sast-chmod-777"* ]] \
    && ok "M40: three SAST rules fire (aws-key, shell-injection, chmod-777); the clean file files nothing" \
    || bad "M40: SAST findings wrong — n=$n titles: $titles"
  jq -rs 'map(.description|tostring)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null \
    | grep -q "$aws_example_key" \
    && bad "M40: the secret VALUE leaked into the task description — it must be redacted" \
    || ok "M40: the secret value is redacted from the task text"
  grep -qi 'critical' "$SUITE/live/notify.log" 2>/dev/null \
    && ok "M40: the critical SAST finding mails (critical-security rule)" \
    || bad "M40: no spark-mail for the critical SAST finding"
  after=$(cat "$proj"/src/* "$proj"/scripts/* | sha256sum)
  [[ "$before" == "$after" ]] \
    && ok "M40: the pass never edited project code (report-and-schedule hard limit)" \
    || bad "M40: project code changed during the pass — the hard limit regressed"
  assert_out "$SB/home/.local/state/agenty/maintenance/last-report.md" "## proj1 (code)" \
    "M40: the report renders the code-analysis section"
}

m41_dynamic_toolchain_resolution() {
  echo "== M41 dynamic toolchain resolution — .nvmrc-declared nvm node wins (LOCA-260) =="
  new_sandbox m41
  local proj fallback; proj=$(new_project proj1); fallback=$(new_project proj2)
  write_maint_conf "$proj|npm|." "$fallback|npm|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj" "$fallback"
  printf '{"name":"proj1","version":"1.0.0"}\n' > "$proj/package.json"
  printf '22\n' > "$proj/.nvmrc"
  printf '{"name":"proj2","version":"1.0.0"}\n' > "$fallback/package.json"
  # A fake nvm tree in the SANDBOX HOME (the live machine's nvm is invisible):
  # the declared major 22 is installed; the stub records every call.
  mkdir -p "$SB/home/.nvm/versions/node/v22.5.0/bin"
  cat > "$SB/home/.nvm/versions/node/v22.5.0/bin/npm" <<EOF
#!/usr/bin/env bash
printf 'nvm-npm %s\n' "\$*" >> "$SUITE/live/nvm-npm-calls.log"
case "\${1:-}" in
  outdated) [[ -f "$SUITE/live/npm-outdated.json" ]] && cat "$SUITE/live/npm-outdated.json" ;;
  audit) [[ -f "$SUITE/live/npm-audit.json" ]] && cat "$SUITE/live/npm-audit.json" ;;
esac
exit 0
EOF
  chmod +x "$SB/home/.nvm/versions/node/v22.5.0/bin/npm"
  write_maint_npm '{"left-pad":{"current":"1.0.0","latest":"1.1.0"}}' ''
  run_maint "$SB/out1.txt" --once
  [[ -e "$SUITE/live/nvm-npm-calls.log" ]] \
    && ok "M41: the .nvmrc-declared nvm npm was used for proj1 (declared version wins over PATH)" \
    || bad "M41: nvm npm not used — resolution fell through to PATH"
  [[ -e "$SUITE/live/npm-calls.log" ]] \
    && ok "M41: the undeclared project fell back to the PATH npm" \
    || bad "M41: no PATH npm call recorded for proj2"
  assert_out "$SB/out1.txt" "v22.5.0" "M41: the resolution log names the resolved toolchain"
  local n; n=$(grep -c . "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true); n=${n:-0}
  [[ "$n" == 2 ]] \
    && ok "M41: both projects' currency findings filed (2 tasks)" \
    || bad "M41: expected 2 created tasks, got $n"
}

m42_rust_detection_coverage_gap() {
  echo "== M42 rust detected — honest coverage gap, no task for a framework gap (LOCA-260) =="
  new_sandbox m42
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  printf '[package]\nname = "proj1"\nversion = "0.1.0"\n' > "$proj/Cargo.toml"
  run_maint "$SB/out1.txt" --once
  local report="$SB/home/.local/state/agenty/maintenance/last-report.md"
  assert_out "$SB/out1.txt" "rust" "M42: the rust detection is logged"
  assert_out "$report" "Coverage gaps" "M42: the report carries the coverage-gap section"
  assert_out "$report" "rust" "M42: the gap names rust"
  [[ ! -e "$SUITE/live/created-tasks.jsonl" ]] \
    && ok "M42: the gap is report-only — no board task for a framework capability gap" \
    || bad "M42: unexpected task creation for the rust gap"
}

m43_detects_all_ecosystems_from_contents() {
  echo "== M43 auto detection — go + npm + pip from contents, each scanned (LOCA-260) =="
  new_sandbox m43
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  printf 'module example.com/proj1\n\ngo 1.24\n' > "$proj/go.mod"
  printf '{"name":"proj1","version":"1.0.0"}\n' > "$proj/package.json"
  printf '[project]\nname = "proj1"\n' > "$proj/pyproject.toml"
  # Scenario-local tool stubs: go + govulncheck present (no toolgap noise),
  # pip present (m19 pattern), npm via the suite stub — every detected
  # ecosystem's scan RUNS; with no fixtures the honest result is zero findings.
  mkdir -p "$SUITE/scen-m43-bin"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$SUITE/scen-m43-bin/go"
  printf '#!/usr/bin/env bash\nprintf %s\n' '{"vulnerabilities":[],"findings":[]}' > "$SUITE/scen-m43-bin/govulncheck"
  chmod +x "$SUITE/scen-m43-bin/go" "$SUITE/scen-m43-bin/govulncheck"
  cat > "$SUITE/stubbin/pip" <<EOF
#!/usr/bin/env bash
[[ "\${1:-}" == "list" ]] || exit 0
printf 'pip list\n' >> "$SUITE/live/pip-calls.log"
[[ -f "$SUITE/live/pip-outdated.json" ]] && cat "$SUITE/live/pip-outdated.json"
exit 0
EOF
  chmod +x "$SUITE/stubbin/pip"
  run_maint "$SB/out1.txt" --once PATH="$SUITE/scen-m43-bin:$SUITE/stubbin:$PATH"
  assert_out "$SB/out1.txt" "detected ecosystems from contents: go, npm, pip" \
    "M43: all three ecosystems detected and named in one line"
  local report="$SB/home/.local/state/agenty/maintenance/last-report.md"
  assert_out "$report" "## proj1 (go)" "M43: the go section rendered"
  assert_out "$report" "## proj1 (npm)" "M43: the npm section rendered"
  assert_out "$report" "## proj1 (pip)" "M43: the pip section rendered"
  assert_out "$report" "## proj1 (code)" "M43: the code-analysis section rendered"
}

# LOCA-262 — the seed/refresh chunking contract, measured against the live
# API's real limits (2026-12-30, LOCA-261): a lastMod window over 120 days is
# answered with a bare HTTP 404, and a per-window page cap pinned the corpus
# to the oldest ~20k CVEs forever. M44–M46 pin the fix hermetically via the
# stub's per-request log (nvd-requests.log: start/end/idx/per per call):
#   M44 no lastMod window over 120 days is ever constructed (the seed
#       tiles in <=CHUNK_DAYS chunks; a budget-capped pass is ACTIVE progress,
#       never a fail-closed skip, and carries no last_error)
#   M45 the seed RESUMES across passes: the in-progress chunk's page index
#       persists, the next pass continues at it (startIndex=1, not 0), and a
#       COMPLETED chunk's window is never requested again; a generous budget
#       then finishes the seed (watermark appears, seed state clears)
#   M46 the incremental refresh chunks too, and the watermark advances PER
#       SUCCESSFUL CHUNK (the task's words): a 300-day-old watermark seeds
#       chunk 1, parks chunk 2 at idx=1 with a cursor, and the next pass
#       resumes it instead of repeating
# The multi-page fixture (totalResults=2500, 3 records) makes every chunk
# span two pages under the page-index completion rule (idx*PAGE_SIZE >=
# total), which is what parks a chunk mid-window at a small budget.

m44_nvd_no_window_over_120_days() {
  echo "== M44 NVD chunking — no lastMod window over 120 days, ever (LOCA-262) =="
  new_sandbox m44
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_key
  write_nvd_cves
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  local conf="$SB/home/.config/agenty/maintenance.conf"
  sed -i 's/^MAINT_NVD_MAX_PAGES=.*/MAINT_NVD_MAX_PAGES=3/' "$conf"
  printf 'MAINT_NVD_CHUNK_DAYS=110\n' >> "$conf"
  run_maint "$SB/out1.txt" --once
  # A budget-capped seed pass is progress, not failure: the layer stays
  # ACTIVE (findings may file) and status.json carries no error.
  assert_out "$SB/out1.txt" "NVD corpus refreshed" "M44: the capped seed pass stays active"
  assert_no_out "$SB/out1.txt" "NVD layer skipped" "M44: a capped pass is not a fail-closed skip"
  local sd="$SB/home/.local/state/agenty/nvd"
  local err; err=$(jq -r '.last_error // empty' "$sd/status.json" 2>/dev/null)
  [[ -z "$err" ]] && ok "M44: no last_error (budget exhaustion is progress, not failure)" \
    || bad "M44: last_error recorded on a capped pass: $err"
  [[ "$(jq -r '.capped' "$sd/status.json" 2>/dev/null)" == "true" ]] \
    && ok "M44: status.json flags the page-budget cap" \
    || bad "M44: status.json capped not set on a budget-capped pass"
  [[ "$(jq -r '.seeding' "$sd/status.json" 2>/dev/null)" == "true" ]] \
    && ok "M44: status.json reports the layer seeding" \
    || bad "M44: status.json seeding not set during seeding"
  assert_out "$SB/home/.local/state/agenty/maintenance/last-report.md" "seeding in progress" \
    "M44: the report names the seeding state"
  # EVERY requested window is <= 120 days wide (the live API's hard limit).
  local line s e ss es badwin="" wide=""
  while IFS= read -r line; do
    s="${line#*start=}"; s="${s%% *}"
    e="${line#*end=}"; e="${e%% *}"
    [[ -n "$s" && -n "$e" ]] || continue
    ss=$(date -u -d "$s" +%s 2>/dev/null) || { wide="$wide(unparsable: $line)"; continue; }
    es=$(date -u -d "$e" +%s 2>/dev/null) || { wide="$wide(unparsable: $line)"; continue; }
    if (( es - ss > 120 * 86400 )); then wide="$wide [$s .. $e]"; fi
  done < "$SUITE/live/nvd-requests.log"
  [[ -z "$wide" ]] && ok "M44: every requested lastMod window is <= 120 days" \
    || bad "M44: a window over 120 days was requested:$wide"
  # The 3-page budget seeded exactly 3 chunks — three DISTINCT windows
  # (the seed tiles forward; it never repeats one wide window).
  local nreq ndist
  nreq=$(grep -c . "$SUITE/live/nvd-requests.log" 2>/dev/null || true); nreq=${nreq:-0}
  [[ "$nreq" == 3 ]] && ok "M44: the 3-page budget seeded 3 chunks (3 requests)" \
    || bad "M44: expected 3 requests, got $nreq"
  ndist=$(sed 's/ idx=[0-9]*//; s/ per=[0-9]*//' "$SUITE/live/nvd-requests.log" | sort -u | grep -c . || true)
  [[ "$ndist" == 3 ]] && ok "M44: the three chunk windows are distinct" \
    || bad "M44: the chunk windows are not distinct ($ndist unique)"
  # The seed is INCOMPLETE: the resume point lives in the seed state, and
  # the watermark (the incremental contract) stays unwritten until the seed
  # completes.
  [[ -e "$sd/seed.json" ]] && ok "M44: the seed state carries the resume point" \
    || bad "M44: no seed state after a budget-capped seed pass"
  [[ ! -e "$sd/watermark" ]] && ok "M44: no watermark while the seed is incomplete" \
    || bad "M44: watermark written during seeding"
}

m45_nvd_seed_resumes_across_passes() {
  echo "== M45 NVD seed resumes across passes — no repeated slice (LOCA-262) =="
  new_sandbox m45
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_key
  write_nvd_cves_multi
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  local conf="$SB/home/.config/agenty/maintenance.conf"
  sed -i 's/^MAINT_NVD_MAX_PAGES=.*/MAINT_NVD_MAX_PAGES=3/' "$conf"
  printf 'MAINT_NVD_CHUNK_DAYS=110\n' >> "$conf"
  local sd="$SB/home/.local/state/agenty/nvd"
  run_maint "$SB/out1.txt" --once
  # Pass 1 (budget 3, two-page chunks): chunk 1 completes, chunk 2 parks at
  # page index 1 — the persisted resume point.
  [[ "$(jq -r '.idx' "$sd/seed.json" 2>/dev/null)" == 1 ]] \
    && ok "M45: pass 1 persisted the in-progress chunk's page index (idx=1)" \
    || bad "M45: seed.json idx wrong: $(cat "$sd/seed.json" 2>/dev/null)"
  [[ "$(jq -r '.done' "$sd/seed.json" 2>/dev/null)" == 1 ]] \
    && ok "M45: pass 1 recorded 1 completed chunk" \
    || bad "M45: seed.json done wrong: $(jq -r '.done' "$sd/seed.json" 2>/dev/null)"
  [[ ! -e "$sd/watermark" ]] \
    && ok "M45: pass 1 wrote no watermark (the seed is incomplete)" \
    || bad "M45: watermark written during seeding"
  local w1 n1
  w1=$(sed -n '1p' "$SUITE/live/nvd-requests.log" | sed 's/ idx=[0-9]*//; s/ per=[0-9]*//')
  n1=$(grep -c . "$SUITE/live/nvd-requests.log" 2>/dev/null || true); n1=${n1:-0}
  # Pass 2: RESUME — the first request continues at the persisted page index
  # (the stub logs the wire startIndex: 2000 = page index 1 × 2000/page, NOT
  # 0), and the COMPLETED chunk 1 window is never asked for again. The pass
  # stays active (a capped pass is progress).
  run_maint "$SB/out2.txt" --once
  local firstidx
  firstidx=$(sed -n "$((n1 + 1))p" "$SUITE/live/nvd-requests.log" | sed 's/.*idx=\([0-9]*\).*/\1/')
  [[ "$firstidx" == 2000 ]] && ok "M45: pass 2 resumed at the persisted page index (startIndex=2000, not a restart)" \
    || bad "M45: pass 2 restarted at startIndex=$firstidx (expected 2000 = page index 1 × 2000)"
  tail -n +"$((n1 + 1))" "$SUITE/live/nvd-requests.log" \
    | sed 's/ idx=[0-9]*//; s/ per=[0-9]*//' | grep -qF "$w1" \
    && bad "M45: pass 2 re-fetched a COMPLETED chunk's window" \
    || ok "M45: pass 2 never re-fetched a completed slice"
  assert_out "$SB/out2.txt" "NVD corpus refreshed" "M45: pass 2 stayed active"
  assert_no_out "$SB/out2.txt" "NVD layer skipped" "M45: pass 2 was not skipped"
  # A generous budget finishes the seed: the watermark appears (the
  # incremental contract) and the seed state clears.
  sed -i 's/^MAINT_NVD_MAX_PAGES=.*/MAINT_NVD_MAX_PAGES=1000/' "$conf"
  run_maint "$SB/out3.txt" --once
  [[ -s "$sd/watermark" ]] && ok "M45: the completed seed writes the watermark" \
    || bad "M45: no watermark after the seed completed"
  [[ ! -e "$sd/seed.json" ]] && ok "M45: the seed state clears on completion" \
    || bad "M45: seed.json survived seed completion"
  assert_out "$SB/home/.local/state/agenty/maintenance/last-report.md" "watermark" \
    "M45: the completed report names the watermark"
}

m46_nvd_incremental_chunks_and_per_chunk_watermark() {
  echo "== M46 NVD incremental refresh — chunks, per-chunk watermark, cursor (LOCA-262) =="
  new_sandbox m46
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|gradle|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  write_nvd_key
  write_nvd_cves_multi
  write_maint_gradle "$proj" '{"outdated":{"count":1,"dependencies":[
    {"group":"org.example","name":"real-update","version":"1.0.0","available":{"release":"1.2.0"}}]}}' \
    '{"org.apache.logging.log4j:log4j-core":["2.14.1"],
      "org.example:real-update":["1.0.0"]}'
  local conf="$SB/home/.config/agenty/maintenance.conf"
  sed -i 's/^MAINT_NVD_MAX_PAGES=.*/MAINT_NVD_MAX_PAGES=3/' "$conf"
  printf 'MAINT_NVD_CHUNK_DAYS=110\n' >> "$conf"
  local sd="$SB/home/.local/state/agenty/nvd"
  mkdir -p "$sd"
  # A 300-day-old watermark: the incremental window spans three 110-day
  # chunks — too wide for one request, so the refresh must chunk it.
  # (Epoch arithmetic, never `date -d "$wm0 +110 days"`: GNU date reads the
  # leading "+110" as a timezone offset and the result is silently wrong.)
  local wm0 wm1
  wm0=$(date -u -d '300 days ago' '+%Y-%m-%dT%H:%M:%S')
  wm1=$(date -u -d "@$(( $(date -u -d "$wm0" +%s) + 110 * 86400 ))" '+%Y-%m-%dT%H:%M:%S')
  printf '%s' "$wm0" > "$sd/watermark"
  run_maint "$SB/out1.txt" --once
  # Pass 1 (budget 3): chunk 1 completes — the watermark ADVANCES per
  # successful chunk (wm0 + 110d, exactly); chunk 2 parks at page index 1
  # with a cursor. No window over 120 days, no skip, no error.
  [[ "$(cat "$sd/watermark" 2>/dev/null)" == "$wm1" ]] \
    && ok "M46: the watermark advanced per completed chunk (wm0 + 110d)" \
    || bad "M46: watermark wrong: got '$(cat "$sd/watermark" 2>/dev/null)' want '$wm1'"
  [[ "$(jq -r '.idx' "$sd/cursor.json" 2>/dev/null)" == 1 ]] \
    && ok "M46: the parked chunk carries a cursor at idx=1" \
    || bad "M46: cursor.json wrong: $(cat "$sd/cursor.json" 2>/dev/null)"
  assert_out "$SB/out1.txt" "NVD corpus refreshed" "M46: pass 1 stayed active"
  assert_no_out "$SB/out1.txt" "NVD layer skipped" "M46: pass 1 was not skipped"
  # Pass 2: resume the parked chunk at page index 1 (the wire startIndex is
  # 2000 = 1 × 2000/page, not 0), finish it, and finish the window — the
  # cursor clears and the watermark lands at the window end.
  local n1; n1=$(grep -c . "$SUITE/live/nvd-requests.log" 2>/dev/null || true); n1=${n1:-0}
  run_maint "$SB/out2.txt" --once
  local firstidx
  firstidx=$(sed -n "$((n1 + 1))p" "$SUITE/live/nvd-requests.log" | sed 's/.*idx=\([0-9]*\).*/\1/')
  [[ "$firstidx" == 2000 ]] && ok "M46: pass 2 resumed the parked chunk at page index 1 (startIndex=2000)" \
    || bad "M46: pass 2 restarted at startIndex=$firstidx (expected 2000 = page index 1 × 2000)"
  [[ ! -e "$sd/cursor.json" ]] && ok "M46: the cursor clears when the window completes" \
    || bad "M46: cursor.json survived window completion"
  local wm2; wm2=$(cat "$sd/watermark" 2>/dev/null)
  local wm220; wm220=$(date -u -d "@$(( $(date -u -d "$wm0" +%s) + 220 * 86400 ))" '+%Y-%m-%dT%H:%M:%S')
  [[ "$wm2" > "$wm220" ]] && ok "M46: the finished window left the watermark at its end" \
    || bad "M46: watermark after completion wrong: '$wm2' (want > '$wm220')"
  # And the whole run never asked for a window over 120 days.
  local line s e ss es wide=""
  while IFS= read -r line; do
    s="${line#*start=}"; s="${s%% *}"
    e="${line#*end=}"; e="${e%% *}"
    [[ -n "$s" && -n "$e" ]] || continue
    ss=$(date -u -d "$s" +%s 2>/dev/null) || continue
    es=$(date -u -d "$e" +%s 2>/dev/null) || continue
    (( es - ss > 120 * 86400 )) && wide="$wide [$s .. $e]"
  done < "$SUITE/live/nvd-requests.log"
  [[ -z "$wide" ]] && ok "M46: no window over 120 days in either pass" \
    || bad "M46: a window over 120 days was requested:$wide"
}

m47_govulncheck_unreadable_stream_gap() {
  echo "== M47 govulncheck stream with no recognized events → toolgap, never a silent zero (LOCA-269) =="
  new_sandbox m47
  local proj; proj=$(new_project proj1)
  write_maint_conf "$proj|none|."
  write_global_idle 5
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # A module with no requires — the currency half stays quiet; this scenario
  # is entirely about the vulnerability half.
  cat > "$proj/go.mod" <<'EOF'
module example.com/proj1

go 1.24
EOF
  # go stub (the toolchain resolves) + a govulncheck stub emitting the
  # PRE-v1.11.0 .vulnerabilities[]/.findings[] shape — a stream the parser
  # does not recognize. The LOCA-269 discipline: an unreadable stream is a
  # GAP (a filed toolgap task), never a silent zero and never an invented
  # "clean".
  mkdir -p "$SUITE/scen-m47-bin"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$SUITE/scen-m47-bin/go"
  cat > "$SUITE/scen-m47-bin/govulncheck" <<'EOF'
#!/usr/bin/env bash
printf '{"vulnerabilities":[{"id":"GO-2023-1571","link":"https://vuln.go.dev/ID/GO-2023-1571.html","fixed":"v1.2.3"}],"findings":[{"vulnerability_id":"GO-2023-1571","package_name":"github.com/example/dep"}]}\n'
EOF
  chmod +x "$SUITE/scen-m47-bin/go" "$SUITE/scen-m47-bin/govulncheck"
  run_maint "$SB/out1.txt" --once PATH="$SUITE/scen-m47-bin:$SUITE/stubbin:$PATH"
  local titles; titles=$(jq -rs 'map(.title)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null || true)
  [[ "$titles" == *"toolgap(go): govulncheck"* ]] \
    && ok "M47: the unreadable stream filed a toolgap — the gap IS the finding" \
    || bad "M47: no toolgap for the unreadable stream — titles: $titles"
  [[ "$titles" != *"sec(go):"* ]] \
    && ok "M47: no security finding was invented from an unreadable stream" \
    || bad "M47: a security finding appeared from an unreadable stream — titles: $titles"
  assert_out "$SB/out1.txt" "no recognized events" "M47: the gap is logged with its cause"
  # The remediation discipline travels with the task (the LOCA-260 pattern).
  jq -rs 'map(.description|tostring)|join("\n")' "$SUITE/live/created-tasks.jsonl" 2>/dev/null \
    | grep -q 'Remediation' \
    && ok "M47: remediation guidance travels with the gap task" \
    || bad "M47: no remediation guidance in the filed description"
}

# S61 — LOCA-222: a session's liveness is judged under the agent IT was
# spawned with, not under whoever the selection points at today. The incident
# (2026-12-22 19:11): `agenty agents select opencode` — a sanctioned op —
# made every live claude-code session match the NEW agent's proc-pattern;
# all judged EXITED, and Monitor B's zombie reclaim mass-killed them (the
# verification session among them). The spawn marker now pins the agent
# (agent=<id>, written on config-driven spawns); this scenario spawns under
# stub-alpha, switches the selection to stub-beta — whose proc-pattern
# nothing in any sandbox matches — and pins that the session SURVIVES, is
# never reclaimed, and shows its identity in --status. The spawn cooldown is
# pinned on pass 2 so a same-name replacement cannot mask the reclaim (the
# derived session name is deterministic per project — a replacement would
# recreate the very name the asserts watch).
s61_agent_pin_survives_selection_switch() {
  echo "== S61 agent pin — a live session survives a selection switch (LOCA-222) =="
  if ! ensure_go_bin; then skipnote "s61_agent_pin_survives_selection_switch" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s61
  local proj now rec sess
  proj=$(new_project alpha); now=$(date +%s)
  # Discovery is a marker sweep (find -name .agenty-session): a bare project
  # dir is invisible — the s39 shape writes the marker so pass 1 can see the
  # project and spawn into it (the stub REPL wrapper rewrites it on spawn).
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_two_agent_registry stub-alpha
  rec="$SB/prompts-received.log"
  make_stub_repl record 0 "$rec" ""
  # ---- pass 1: the spawn under stub-alpha (selection = alpha)
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  sess=$(sed -n 's/^session=//p' "$proj/.agenty-session")
  assert_sess_alive "$sess" "the stub REPL session is alive after the spawn"
  # The REAL wrapper writes agent=<id> into the marker on config-driven
  # spawns (sessionMarkerBody); the stub wrapper writes the bare marker, so
  # the scenario pins it here — the mechanism under test is the watcher-side
  # pin resolution, not who wrote the line.
  printf 'agent=stub-alpha\n' >> "$proj/.agenty-session"
  # ---- the sanctioned switch: selection moves to stub-beta
  printf '{"candidates":["stub-alpha","stub-beta"],"selected":"stub-beta"}\n' \
    > "$SB/home/.config/agenty/agents.json"
  # ---- pass 2: the SAME live session under the new selection. Pre-fix the
  # pin does not exist: beta's pattern matches nothing → EXITED → reclaim.
  # Post-fix the pin judges the session under alpha's pattern → RUNNING.
  run_watch_go "$SB/out2.txt" WATCH_NEW_SESSION_MODE= WATCH_SPAWN_COOLDOWN=3600
  assert_sess_alive "$sess" "the session survives the selection switch (judged under its own agent's pattern)"
  assert_nolog "reclaimed zombie session" "no zombie reclaim fired against the pinned session"
  # ---- the decision table shows the session's agent identity (criterion 3)
  run_status_go "$SB/status.txt"
  assert_out "$SB/status.txt" "[agent=stub-alpha]" "--status shows the session's recorded agent identity"
}

# S62 — LOCA-222's legacy-marker rule: a marker WITHOUT an agent pin keeps
# today's behavior exactly — judged under the globally selected agent, never
# crashing, never mis-judging. Part A: bare marker + a selection whose
# pattern the pane MATCHES → RUNNING → survives (a legacy session of the
# selected agent is never mis-judged; the status row stays suffix-free, so
# the parity fixtures' output shape is untouched). Part B: bare marker + a
# selection whose pattern the pane does NOT match → EXITED → reclaimed as
# today — the residual risk the pin exists to remove for future spawns, and
# the documented fallback, not a regression.
s62_legacy_marker_falls_back_to_selection() {
  echo "== S62 legacy markers — no pin falls back to the global selection (LOCA-222) =="
  if ! ensure_go_bin; then skipnote "s62_legacy_marker_falls_back_to_selection" "$GO_BUILD_NOTE"; return 0; fi
  # ---- part A: the legacy session's agent IS the selected one → survives
  new_sandbox s62a
  local proj sess now
  proj=$(new_project legacy); now=$(date +%s)
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_two_agent_registry stub-alpha
  sess=$(make_python_session "$proj" $((now - 600)))
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE= WATCH_SPAWN_COOLDOWN=3600
  assert_sess_alive "$sess" "a legacy marker judged under a MATCHING selection survives"
  assert_nolog "reclaimed zombie session" "no reclaim fired against the matching legacy session"
  run_status_go "$SB/status.txt"
  assert_no_out "$SB/status.txt" "[agent=" "the legacy row renders without an identity suffix (parity-safe)"
  # ---- part B: the legacy session's agent is NOT the selected one → the
  # fallback judges it EXITED and reclaims, exactly as today. The board is
  # EMPTY so the reclaim stays the only decision: with work on the board the
  # same pass would follow the reclaim with a replacement PULL spawn, and
  # the stub wrapper recreates the VERY derived name the assert watches —
  # masking the reclaim (the spawn-cooldown pin cannot block it here: a
  # fresh sandbox has no prior spawn record for the cooldown to key on).
  new_sandbox s62b
  proj=$(new_project legacy)
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  make_two_agent_registry stub-beta
  sess=$(make_python_session "$proj" $((now - 600)))
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE= WATCH_SPAWN_COOLDOWN=3600
  assert_sess_gone "$sess" "a legacy marker judged under a MISMATCHED selection is reclaimed as today"
  assert_log "reclaimed zombie session" "the fallback reclaim is logged"
}

# S63 — LOCA-220: a hung probe child must not stall the poll loop. The
# incident (2026-12-22 18:23–18:54, twice): the daemon's single-threaded
# poll loop blocked 10–20 min inside pstreeHasAgentProc — the pstree child
# wedged in the kernel (unkillable: D-state under memory pressure) and
# os/exec's Wait waited on it forever. The 10s context timeout DID fire
# SIGKILL, but an unreleasable child ignores SIGKILL and Wait blocks on the
# reap. The same failure class reproduces hermetically: a descendant that
# inherits the probe's stdout pipe keeps Cmd.Output() blocked forever even
# after the direct child is killed (verified on go1.27 — the wall deadline
# is the guarantee the context kill cannot give). This scenario pins it: a
# hung fake pstree must not keep the pass from completing.
s63_hung_probe_does_not_stall_loop() {
  echo "== S63 hung probe child — the poll loop keeps going (LOCA-220) =="
  if ! ensure_go_bin; then skipnote "s63_hung_probe_does_not_stall_loop" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s63
  local proj now sess rc=0
  proj=$(new_project hung); now=$(date +%s)
  # A live zombie-shaped session so the probe path actually reaches pstree:
  # sessionState → tmuxHasSession ✓ → tmuxListPanesFirst ✓ →
  # pstreeHasAgentProc ← hangs here. The pane runs sleep 600, so once the
  # probe is abandoned the verdict is EXITED → zombie reclaim (s13's shape) —
  # the reclaim's log line proves the pass ran to completion, not just that
  # the process stayed alive. The board is EMPTY so the reclaim stays the
  # only decision (the s62b reason: no replacement spawn to muddy the log).
  sess=$(make_zombie_session "$proj" $((now - 7200)))
  write_metrics 0 0
  board_fixtures empty
  write_boardmap "$proj"
  # The hung fake pstree: the direct child sleeps (the watcher's 10s context
  # timeout SIGKILLs it — killable), but the background holder inherits
  # stdout — the probe's output pipe — so os/exec's copy goroutine never sees
  # EOF and Wait blocks (verified on go1.27: Cmd.Output() does not return).
  # The holder MUST outlive the 90s run bound below — that is the point: a
  # genuinely wedged child does not self-release inside the bound (a 30s
  # holder accidentally did, which is exactly the incident's unbounded-wait
  # class). The wall deadline must abandon the child and move on.
  mkdir -p "$SB/hangbin"
  printf '#!/bin/sh\nsleep 120 &\nexec sleep 120\n' > "$SB/hangbin/pstree"
  chmod +x "$SB/hangbin/pstree"
  # The same isolation as run_watch_go, plus two scenario-local twists:
  # hangbin FIRST on PATH (the fake pstree shadows the real one for the
  # daemon's children only — the suite's own tmux/pstree usage is unaffected)
  # and a hard 90s bound on the run: pre-fix the daemon blocks ~120s on the
  # wedged child and `timeout` reports 124; post-fix the pass completes in
  # ~15s (one 12s wall deadline for the hung probe, the rest is fast).
  timeout 90 env -i PATH="$SUITE/stubbin:$SB/hangbin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-stub-repl" \
    AGENTY_AGENTS_DIR="$SB/home/.agents-shipped" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=0 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE= \
    "$GO_BIN" watch --once > "$SB/out.txt" 2>&1 || rc=$?
  if (( rc == 124 )); then
    bad "the watcher --once STALLED on the hung probe child (killed by the 90s bound) — pre-LOCA-220 behavior"
  elif (( rc != 0 )); then
    bad "watcher --once exited $rc (output: $SB/out.txt)"
    tail -n 5 "$SB/out.txt" | sed 's/^/    | /'
  else
    ok "the pass completed within the bound despite the hung probe child"
  fi
  assert_log "reclaimed zombie session" "the pass reached its verdict and action despite the hung probe (EXITED → reclaim)"
  assert_sess_gone "$sess" "the zombie session was reclaimed — the pass acted, not merely survived"
}

# S64 — LOCA-224 lineage inheritance: a RESPAWN of a pinned session must
# inherit that pin, not re-resolve the agent against the selection. The
# operator's requirement: a session keeps running with the agent it was
# started with, even if the selection changed mid-run. The done-marker
# rotation below is one of the six respawn sites; the pin travels to the
# wrapper as AGENTY_AGENT and the stub records it (the wrapper-side honoring
# of the override is unit-pinned in TestResolveAgentOverride).
s64_respawn_inherits_agent_pin() {
  echo "== S64 respawn inherits the session's agent pin (LOCA-224) =="
  if ! ensure_go_bin; then skipnote "s64_respawn_inherits_agent_pin" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s64
  local proj now sess dsha
  proj=$(new_project lineage); now=$(date +%s)
  # A RUNNING session judged under the stub registry: the pane's comm is
  # python3 — exactly what stub-alpha's proc-pattern matches (the s62 shape).
  sess=$(make_python_session "$proj" $((now - 3600)))
  # The REAL wrapper writes agent=<id> on config-driven spawns (LOCA-222);
  # the stub writes the bare marker, so the scenario pins it here — the same
  # move s61 makes. Without the pin this scenario would be a plain legacy
  # rotation (s62's shape), not a lineage test.
  printf 'agent=stub-alpha\n' >> "$proj/.agenty-session"
  # The done-marker rotation shape (s11): pass 1 stages the gentle stop,
  # pass 2 kills + respawns — the respawn is the spawn under observation.
  printf 'done=%s\nlast_task=LOCA-X\nreason=queue exhausted\n' "$(date '+%F %T')" > "$proj/.agenty-done"
  dsha=$(sha256sum "$proj/.agenty-done" | cut -d' ' -f1)
  state_init "$proj"
  state_set "$proj" spawned_marker_started "$(date -d "@$((now - 3600))" +%s)"
  state_set "$proj" prev_done_hash "$dsha"
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  make_two_agent_registry stub-alpha
  make_stub_repl record 0 "$SB/prompts-received.log" ""
  # ---- pass 1: gentle stop staged (the selection is still stub-alpha)
  run_watch_go "$SB/out1.txt" WATCH_NEW_SESSION_MODE=
  assert_log "gentle stop: C-c sent" "pass 1: gentle stop staged for the done marker"
  # ---- the sanctioned switch: the selection moves to stub-beta
  printf '{"candidates":["stub-alpha","stub-beta"],"selected":"stub-beta"}\n' \
    > "$SB/home/.config/agenty/agents.json"
  # ---- pass 2: done consumed → kill + PULL respawn. Pre-fix the respawn
  # re-resolves the agent against the selection (stub-beta) — the session's
  # agent changes mid-run, exactly what the operator ruled out. Post-fix the
  # marker's pin travels: the wrapper receives AGENTY_AGENT=stub-alpha.
  run_watch_go "$SB/out2.txt" WATCH_NEW_SESSION_MODE=
  assert_spawn_count 1 "the done rotation respawned exactly once"
  # Interactive mode types the prompt into the REPL (it is NOT a wrapper
  # argument), so the prompt lands in the fake REPL's record file — the
  # s18/s40 assertion shape, not assert_spawn_prompt's KEEP_LOG grep.
  if grep -qF "Check this project" "$SB/prompts-received.log" 2>/dev/null; then
    ok "the respawn carried the PULL prompt"
  else
    bad "the PULL prompt never reached the respawned REPL"
    sed 's/^/    | /' "$SB/prompts-received.log" 2>/dev/null | head -n 4
  fi
  assert_log "(done marker:" "pass 2: the session was killed under its done marker"
  if grep -q '^agent=stub-alpha$' "$KEEP_LOG" 2>/dev/null; then
    ok "the respawn inherited the pin (AGENTY_AGENT=stub-alpha reached the wrapper)"
  else
    bad "the respawn did NOT inherit the pin — no 'agent=stub-alpha' record in $KEEP_LOG"
    sed 's/^/    | /' "$KEEP_LOG" 2>/dev/null | head -n 4
  fi
  if grep -q '^agent=stub-beta$' "$KEEP_LOG" 2>/dev/null; then
    bad "the respawn re-resolved against the new selection (stub-beta) — the pin did not travel"
  else
    ok "no stub-beta record — the selection switch never reached the respawn"
  fi
  assert_log "respawn inherits pinned agent stub-alpha" "the inheritance is logged"
}

# S65 — LOCA-224 fail-open: an adapter that declares NO MCP registration file
# must not turn the required-category gate into a fleet-wide refusal. The
# incident (2026-12-22, twice): the selection moved to an adapter (the
# opencode/pi shape) that declares no registration file; the gate resolved
# "paca: missing" against nothing and refused EVERY new spawn until a human
# moved the selection back. With no registration file there is nothing to
# check against — the honest verdict is UNVERIFIABLE: spawns proceed, the
# skipped check is logged and recorded in the state. The config's own shape
# verdicts (unreadable / not configured / empty required list) still refuse —
# those are config errors, not registration verdicts (S29 pins them; the
# unit tests pin the split).
s65_tools_gate_fails_open_without_registration() {
  echo "== S65 tools gate fails open — no registration file, no refusal (LOCA-224) =="
  if ! ensure_go_bin; then skipnote "s65_tools_gate_fails_open_without_registration" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s65
  local proj now
  proj=$(new_project failopen); now=$(date +%s)
  write_marker "$proj" $((now - 600))
  write_metrics 0 0
  board_fixtures work
  write_boardmap "$proj"
  # The selection declares no mcp-servers-file (the incident's adapter
  # shape): the required category cannot be resolved against anything.
  make_two_agent_registry stub-beta
  jq -n '{categories:{"project-management":["paca"],"design":["doop"]}}' \
    > "$SB/home/.config/agenty/tools.json"
  make_stub_repl record 0 "$SB/prompts-received.log" ""
  run_watch_go "$SB/out.txt" WATCH_NEW_SESSION_MODE=
  assert_spawn_count 1 "the PULL proceeds — a missing registration file is not a refusal"
  assert_out "$SB/out.txt" "spawned PULL" "the decision table carries the spawn"
  assert_nolog "SPAWN REFUSED" "nothing refusal-ish logged"
  assert_state_empty "$proj" tools_refused "no refusal recorded in the state"
  assert_state_eq "$proj" tools_unverifiable 1 "the state records the unverifiable gate"
  assert_log "tools check unverifiable" "the skipped check is logged"
}

# S66 — LOCA-229: the zombie reclaim's /proc confirmation scan must judge
# under the session's PIN when the primary liveness probe misfires. S61 pins
# the pin at the first question — sessionState resolves the pin, so a
# selection switch alone never even reaches EXITED. This scenario pins the
# second question, the destructive path: with the probe misfiring (a fake
# pstree that fails fast — the error/timeout shape of the 2026-12-22
# incident), the verdict is EXITED even though the pinned agent is plainly
# alive in the pane, and the reclaim's independent confirmation
# (paneAgentProcAlive, LOCA-223) must scan under the PIN's proc-pattern
# (stub-alpha matches python3), not the selection's (stub-beta matches
# nothing in any sandbox). Pre-LOCA-224 the scan ran under the selection:
# the confirmation found nothing in a living pane and the kill proceeded —
# the misfire-kill class LOCA-223's second signature exists to prevent.
# The fix resolves the scan's agent exactly the way the liveness verdict
# does (the marker's pin, the selection as fallback — S62 pins the
# fallback); this scenario is its teeth: a broken wiring kills the session
# and the asserts go red.
s66_pin_scan_withholds_kill_on_probe_misfire() {
  echo "== S66 reclaim /proc scan judges under the pin when the probe misfires (LOCA-229) =="
  if ! ensure_go_bin; then skipnote "s66_pin_scan_withholds_kill_on_probe_misfire" "$GO_BUILD_NOTE"; return 0; fi
  new_sandbox s66
  local proj now sess rc=0
  proj=$(new_project pinmisfire); now=$(date +%s)
  # A zombie-shaped session (old start, s13's shape) whose pane runs PLAIN
  # python3 — the process stub-alpha's pattern matches and stub-beta's never
  # does (the s62 fixture pair). The pin goes on the marker exactly like
  # s61/s64: the mechanism under test is the watcher-side resolution, not
  # who wrote the line.
  sess=$(make_python_session "$proj" $((now - 7200)))
  printf 'agent=stub-alpha\n' >> "$proj/.agenty-session"
  write_metrics 0 0
  # EMPTY board: the reclaim stays the only decision (the s62b/s63 reason —
  # a replacement spawn would recreate the derived name the asserts watch).
  board_fixtures empty
  write_boardmap "$proj"
  # The selection is stub-beta — DIFFERENT from the pin. A scan under the
  # selection finds nothing in the pane and licenses the kill.
  make_two_agent_registry stub-beta
  # The misfire: a pstree that fails fast (exit 1 — the error shape of the
  # incident's timeout/error verdicts). sessionState's probe cannot confirm
  # the agent → EXITED, exactly as a hung or erroring pstree does in the
  # wild; the scan itself needs no tmux shadowing — it walks /proc directly
  # (LOCA-223) and sees the REAL pane through the suite's TMUX_TMPDIR.
  mkdir -p "$SB/misfirebin"
  printf '#!/bin/sh\nexit 1\n' > "$SB/misfirebin/pstree"
  chmod +x "$SB/misfirebin/pstree"
  # The same isolation as S63's run, minus the hang: misfirebin FIRST on
  # PATH (the fake pstree shadows the real one for the daemon's children
  # only — the suite's own pstree usage is unaffected), and a 60s bound the
  # fast-failing probe never comes close to.
  timeout 60 env -i PATH="$SUITE/stubbin:$SB/misfirebin:$PATH" HOME="$SB/home" TMUX_TMPDIR="$SUITE/tmux" TMPDIR="$SUITE/tmp" \
    AGENTY_BIN="$SUITE/bin-stub-repl" \
    AGENTY_AGENTS_DIR="$SB/home/.agents-shipped" \
    AGENTY_VLLM_URL="$BASE_URL" \
    WATCH_BOARD_API="$BASE_URL" \
    WATCH_BOARD_MCP_CFG="$SB/home/.config/agenty/mcp-keep.json" \
    WATCH_BOARD_MAP="$SB/boardmap.json" \
    WATCH_SCAN_DIRS="$SB/projects" \
    WATCH_PRIORITY_DEFAULT=5 WATCH_MAX_SESSIONS=1 WATCH_MIN_FREE_MEM_KB=0 \
    WATCH_ROTATE_COOLDOWN=0 WATCH_ROTATE_GRACE=0 WATCH_SPAWN_COOLDOWN=3600 \
    WATCH_DONE_COOLDOWN=0 WATCH_BOARD_EMPTY_COOLDOWN=900 \
    WATCH_INTERRUPT_MIN=0 WATCH_NEW_SESSION_MODE= \
    "$GO_BIN" watch --once > "$SB/out.txt" 2>&1 || rc=$?
  if (( rc != 0 )); then
    bad "watcher --once exited $rc (output: $SB/out.txt)"
    tail -n 5 "$SB/out.txt" | sed 's/^/    | /'
  fi
  # THE pin: the session SURVIVES — the scan under the pin confirmed the
  # live python3 in the pane tree and withheld the kill. Pre-fix (the scan
  # under the selection) this assert goes red: the kill proceeds.
  assert_sess_alive "$sess" "the pinned session survived the misfire reclaim (the scan judged under the pin)"
  # The withhold is LOGGED, not silent (the LOCA-67 honest pattern): the line
  # names the misfire verdict and the living agent process.
  assert_log "agent process alive in the pane tree" "the withheld kill is logged with the misfire verdict"
  assert_nolog "reclaimed zombie session" "no reclaim fired against the pinned session"
}

ALL_SCENARIOS=(s01_spawn_pull_on_work
  s02_board_empty_skips
  s03_blocked_lane_not_pulled
  s04_epic_only_lane_is_empty
  s05_no_active_sprint
  s06_api_down_fail_open
  s07_unmapped_project_skipped
  s08_busy_engine_no_slot
  s09_external_session_never_rotated
  s10_handoff_rotation
  s11_done_marker_with_work
  s12_done_marker_with_empty_board
  s13_zombie_reclaim
  s14_stuck_reclaim
  s15_stall_reclaim
  s16_pause_file
  s17_status_readonly
  s18_typed_prompt_wrap_verifies
  s19_busy_repl_no_retype
  s20_legacy_done_marker
  s21_autopark_churn_guard
  s22_autopark_retry_valve
  s22b_autopark_valve_completed_while_parked
  s23_session_prefix_migration
  s24_unregistered_ignored
  s25_registered_managed
  s26_registration_cli
  s27_tools_refusal
  s28_tools_resolved_and_fallback
  s29_tools_config_unreadable
  s30_tools_prompt_rendered
  s31_tools_empty_optional_omits
  s32_tools_refusal_beats_render
  s33_nonclaude_stub_e2e
  s34_degraded_stub_never_fakes
  s35_verify_skip_logged
  s36_endpoint_no_metrics_logged_skip
  s37_anthropic_unprobed
  s38_endpoint_refusal_falls_back
  s39_degraded_no_zombie_reclaim
  s40_cw_engine_consumes_registry
  s41_degraded_no_replacement_spawn
  s42_harness_honest_observation
  s43_harness_cw_gate_bypass
  s44_noop_backoff_capped
  s45_drain_idle_delivery
  s46_drain_busy_queues
  s47_drain_verify_busy_guard
  s48_drain_unconfirmed_stays_queued
  s49_drain_midturn_no_reflood
  s50_drain_redelivery_backoff
  s51_trust_menu_selects_trust
  s52_agent_exit_self_diagnosis
  s53_go_trust_menu_selects_trust
  s54_go_agent_exit_self_diagnosis
  s55_prompt_file_sweep_on_restart
  s56_unmapped_project_skipped_go
  s57_done_pull_skipped_when_unmapped
  s58_digest_built_from_board_and_git
  s59_digest_ttl_and_kill_switch
  s60_fast_turn_single_delivery
  s61_agent_pin_survives_selection_switch
  s62_legacy_marker_falls_back_to_selection
  s63_hung_probe_does_not_stall_loop
  s64_respawn_inherits_agent_pin
  s65_tools_gate_fails_open_without_registration
  s66_pin_scan_withholds_kill_on_probe_misfire
  m01_idle_gate_skip
  m02_npm_findings_create_tasks
  m03_dedupe_comments_existing
  m04_breaking_major_jump
  m05_activation_gate
  m06_gradle_parse_and_breaking
  m07_dry_run_no_writes
  m08_status_readonly
  m09_sprint_name_case_insensitive
  m10_node_lts
  m11_java_lts
  m12_coverage_guard
  m13_registry_no_metrics_honest_skip
  m14_board_empty_cooldown_opens_gate
  m15_noop_backoff_opens_gate
  m16_untagged_backoff_fails_safe
  m17_probe_failure_keeps_idle_counter
  m18_harness_no_engine_honest_skip
  m19_prerelease_targets_never_filed
  m20_dedupe_read_failure_fails_closed
  m21_pass_lock_serializes
  m22_boundary_travels_with_filed_tasks
  m23_bom_phantom_cross_check
  m24_compatible_line_targets
  m25_cross_major_signals
  m26_version_fetch_failure_falls_back
  m27_stack_families
  m28_stack_dedupe_lifecycle
  m29_stack_conf_override
  m30_bom_premise_repair
  m31_git_bump_drop_and_digest_refresh
  m32_context_kill_switch
  m33_no_git_repo_keeps_finding
  m34_nvd_no_key_skips_gracefully
  m35_nvd_refresh_match_and_dedupe
  m36_nvd_refresh_failure_fails_closed
  m37_nvd_match_core
  m38_go_detection_currency_vulns
  m39_toolgap_misconfiguration_findings
  m40_sast_static_security_analysis
  m41_dynamic_toolchain_resolution
  m42_rust_detection_coverage_gap
  m43_detects_all_ecosystems_from_contents
  m44_nvd_no_window_over_120_days
  m45_nvd_seed_resumes_across_passes
  m46_nvd_incremental_chunks_and_per_chunk_watermark
  m47_govulncheck_unreadable_stream_gap
  m48_nvd_vendor_gated_matching)

# LC_WATCHER_ONLY="s18_typed_prompt_wrap_verifies,…" runs a subset — a
# development aid for targeted iteration; the gate (tests/smoke.sh) and the
# pre-commit hook never set it, so they always run the full suite.
ONLY="${LC_WATCHER_ONLY:-}"
for s in "${ALL_SCENARIOS[@]}"; do
  if [[ -z "$ONLY" || ",$ONLY," == *",$s,"* ]]; then "$s"; fi
done

echo
printf 'RESULT: %d passed, %d failed, %d skipped\n' "$PASS" "$FAIL" "$SKIP"
[[ $FAIL -eq 0 ]] || exit 1
exit 0