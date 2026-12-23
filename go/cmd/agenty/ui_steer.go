package main

// LOCA-89: the steering API — the write face of the web UI, and the first
// place the UI changes the machine it watches. Two routes hang on the
// monitoring mux (ui.go): POST /api/ui/steer/<project> for the per-project
// actions (pause, resume, rotate, stop, spawn) and POST /api/ui/daemon for
// the daemon's own controls (pass, restart).
//
// The design decision this file implements (docs/PLAN-web-ui.md §9): rotate
// and stop run the DAEMON'S grace chain synchronously in the handler — C-c,
// the configured grace window, then the chain's own hard kill — serialized
// under one mutex so two operators cannot interleave chains. Never a bare
// `tmux kill-session` from an HTTP handler, never an async queue: the
// handler answers what the machine actually did, and a crash mid-chain
// leaves the audit line behind (the audit is written BEFORE the action).
//
// Spawn runs the daemon's guard chain — free KV slot, spawn cooldown,
// backoff, memory guard — and refuses with the daemon's OWN wording when a
// gate closes (409), so an operator sees exactly what the decision table
// would have said. Every action is audit-logged to watch.log with the
// acting user; the watcher built per request runs with simState=1, the
// daemon's own value, so state writes and logs land exactly as the daemon
// would have made them.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// uiSteerActionOK is the steer route's action whitelist. Strict: the
// handler trims the request value before calling this, so whitespace and
// case variants never reach a valid verdict.
func uiSteerActionOK(a string) bool {
	switch a {
	case "pause", "resume", "rotate", "stop", "spawn":
		return true
	}
	return false
}

// uiDaemonActionOK is the daemon route's whitelist. A steer action is never
// a daemon action (and vice versa) — the two routes keep separate vocabularies
// so a copy-paste between them is refused, not guessed.
func uiDaemonActionOK(a string) bool {
	switch a {
	case "pass", "restart":
		return true
	}
	return false
}

// uiWatcher builds the per-request watcher the handlers act through: the
// same cfg the daemon loads (watch.conf re-read per request), the engine
// resolved once per watcher (the daemon's entry-point contract), and live
// state writes on (simState=1 — the daemon's own value; the monitoring
// routes keep the read-only 0). The prompt files resolve ONCE per process
// (sync.Once): PromptDir is environment-stable, and a per-request resolve
// would leak a builtin-prompt temp file on every call.
func (s *uiServer) uiWatcher() *watcher {
	cfg := loadCfg()
	s.promptOnce.Do(func() {
		// LOCA-152: the same catalog-first resolution the daemon runs at
		// startup (catalog_prompt.go, PLAN-skills-catalog §3.4) — a steer
		// spawn sends exactly the prompt a daemon spawn would. LOCA-158
		// retired the legacy prompt-file hop (compose → builtin). Fallback
		// warnings are buffered here and logged once, by the first request
		// that triggers the resolve (the daemon logs its at startup).
		cat := skillsCatalogFromEnv()
		// LOCA-214: the same worker-type registry resolution the daemon runs
		// (task-rotation: pull → worker, resume → worker-resume).
		s.promptContinue = resolveCatalogPromptFile(cat, workerTypeTaskRotation, workerModeResume, builtinContinuePrompt, func(m string) { s.promptWarn = append(s.promptWarn, m) })
		s.promptPull = resolveCatalogPromptFile(cat, workerTypeTaskRotation, workerModePull, builtinPullPrompt, func(m string) { s.promptWarn = append(s.promptWarn, m) })
	})
	cfg.PromptContinueFile = s.promptContinue
	cfg.PromptPullFile = s.promptPull
	w := newWatcher(cfg)
	w.resolveEngine()
	w.simState = 1
	// The warnings land exactly once — on the first request (the Once's
	// fill happens under it, and every caller holds steerMu, so the
	// read-and-clear below is serialized against the fill).
	if len(s.promptWarn) > 0 {
		for _, m := range s.promptWarn {
			w.log("*", m)
		}
		s.promptWarn = nil
	}
	return w
}

// uiSpawnGuard is the daemon's spawn gate, pre-checked for an explicit
// operator spawn in the daemon's OWN order and wording: the slot gate
// first (passProject computes gateOK before anything spawns), then the
// cooldown and the backoff window, then the memory guard doSpawn would run
// at spawn time. Empty string = every gate open. The caller refreshes the
// watcher's live fields (updateIdleRun + computeSessCap) before calling —
// the guard reads them, it never recomputes them.
func uiSpawnGuard(w *watcher, sf string) string {
	// LOCA-108: under harness the slot gate does not apply — there is no
	// engine to reach and no slot to be full (the same rule as passProject's
	// gate; refusing an explicit spawn here would be a fake gate).
	if w.freeSlot == 0 && w.engine.instance != instanceHarness {
		if w.engine.metrics == "" {
			// LOCA-74 wording, byte-identical to passProject's gate: no
			// metrics means reachability alone — name the endpoint, never a
			// fabricated busy count.
			return fmt.Sprintf("no free slot (endpoint %s unreachable)", w.endpointName())
		}
		return fmt.Sprintf("no free slot (busy %d/%d)", w.vllmBusy, w.sessCap)
	}
	now := nowEpoch()
	if la, err := strconv.ParseInt(w.stGet(sf, "last_spawn_at", "0"), 10, 64); err == nil && now-la < int64(w.cfg.SpawnCooldown) {
		return fmt.Sprintf("spawn cooldown — last spawn %ds ago (window %ds)", now-la, w.cfg.SpawnCooldown)
	}
	if bu, err := strconv.ParseInt(w.stGet(sf, "backoff_until", "0"), 10, 64); err == nil && now < bu {
		return fmt.Sprintf("backoff until %d — no-op streak; wait it out or clear backoff_until in the project state", bu)
	}
	// The memory guard, as doSpawn runs it: unreadable MemAvailable never
	// fabricates a refusal (the oracle's `avail, ok` shape).
	if avail, ok := memAvailableKB(); ok && avail < w.cfg.MinFreeMemKB {
		return fmt.Sprintf("mem guard: MemAvailable %dKB < %dKB", avail, w.cfg.MinFreeMemKB)
	}
	return ""
}

// uiRefreshGates brings one watcher's live gate fields up to date the way
// onePass does before any decision: the engine metrics read, then the cap
// and the free slot derived from it.
func uiRefreshGates(w *watcher) {
	w.updateIdleRun()
	w.computeSessCap()
}

// uiGraceStop runs the daemon's grace chain SYNCHRONOUSLY (the kill half of
// handoffRotation): C-c to the session, poll for its exit for RotateGrace
// seconds, then the chain's own hard kill. It returns whether the session
// exited inside the grace window. The C-c is the graceful path's ONLY
// touch; the kill is the chain's last resort and is always logged.
func (w *watcher) uiGraceStop(base, sess string) bool {
	w.tmuxSendC_c(sess)
	w.log(base, fmt.Sprintf("steer: C-c sent to %s (grace %ds)", sess, w.cfg.RotateGrace))
	deadline := nowEpoch() + int64(w.cfg.RotateGrace)
	for {
		if !w.tmuxHasSession(sess) {
			w.log(base, fmt.Sprintf("steer: %s exited inside the grace window", sess))
			return true
		}
		if nowEpoch() >= deadline {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	w.tmuxKillSession(sess)
	w.log(base, fmt.Sprintf("steer: killed %s after %ds grace", sess, w.cfg.RotateGrace))
	return false
}

// uiFindProject resolves the URL's base name to a registered project
// directory — the pane handler's resolution (ui_monitor.go), so a steer
// route refuses exactly what a monitoring route 404s on: a folder that is
// not registered for watching is invisible here.
func uiFindProject(w *watcher, base string) string {
	for _, p := range uiDiscoverProjects(w) {
		if filepath.Base(p) == base {
			return p
		}
	}
	return ""
}

// uiSessionOf is the session-name precedence sessionState itself uses: the
// marker's session= field when the session wrote one, else the derived name.
func uiSessionOf(w *watcher, proj string) string {
	if marker := w.markerForProject(proj); marker != "" {
		if sess := markerField(marker, "session"); sess != "" {
			return sess
		}
	}
	return sessionName(proj)
}

// handleUiSteer — POST /api/ui/steer/<project> {"action": ...}. Serialized
// under the server's steer mutex: one grace chain, one spawn chain, one
// marker write at a time, per server process.
func (s *uiServer) handleUiSteer(w http.ResponseWriter, r *http.Request) {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("steer failed: %v", rec))
		}
	}()
	base := r.PathValue("project")
	var req struct {
		Action string `json:"action"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	action := strings.TrimSpace(req.Action)
	if !uiSteerActionOK(action) {
		jsonError(w, http.StatusBadRequest, "unknown steer action — expected pause, resume, rotate, stop or spawn")
		return
	}
	wt := s.uiWatcher()
	proj := uiFindProject(wt, base)
	if proj == "" {
		jsonError(w, http.StatusNotFound, "no registered project named "+base)
		return
	}
	sf := wt.stateFileFor(proj)
	// Audit FIRST (the PLAN-web-ui §9 lesson): the operator's trace lands
	// before the action runs, so a refusal AND a mid-chain crash both leave
	// the line that says who asked for what.
	wt.log(base, fmt.Sprintf("steer: %s by %s (ui)", action, s.user))

	switch action {
	case "pause":
		// The CLI's own marker (watch pause): touch <proj>/.agenty-watch-pause.
		// The daemon's pause check reads the same file, so a UI pause pauses
		// exactly what a CLI pause pauses.
		fh, err := os.OpenFile(filepath.Join(proj, ".agenty-watch-pause"), os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, "pause marker could not be created: "+err.Error())
			return
		}
		fh.Close()
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "pause", "base": base, "project": proj, "paused": true})

	case "resume":
		// The CLI's own removal — markerPath keeps the legacy-prefix
		// fallback, so a marker written by the old name resumes too.
		if m := wt.markerPath(proj, "watch-pause"); m != "" {
			if err := os.Remove(m); err != nil {
				jsonError(w, http.StatusInternalServerError, "pause marker could not be removed: "+err.Error())
				return
			}
		}
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "resume", "base": base, "project": proj, "paused": false})

	case "rotate":
		// The daemon's rotation, synchronously: the grace chain, then the
		// state tail handoffRotation writes (consumed_hash, rotated_at,
		// gentle_at reset), then the CONTINUE-prompt spawn. The chain's
		// kill (if the grace window is exceeded) is the daemon's own — never
		// a bare kill-session from here.
		sess := uiSessionOf(wt, proj)
		existed := wt.tmuxHasSession(sess)
		graceful := true
		if existed {
			graceful = wt.uiGraceStop(base, sess)
		}
		_, hHash, _, _ := wt.handoffInfo(proj)
		wt.stSet(sf, "consumed_hash", hHash)
		wt.stSet(sf, "rotated_at", strconv.FormatInt(nowEpoch(), 10))
		wt.stSet(sf, "gentle_at", "0")
		// doSpawn does not report; the state tail does — spawned_at moves
		// only on a successful launch (the FAILED path sets the cooldown,
		// never spawned_at), so a before/after read is the honest signal.
		prevSpawned := wt.stGet(sf, "spawned_at", "0")
		// LOCA-224: a UI rotate REPLACES the project's session — the respawn
		// inherits the lineage pin like every respawn site does.
		wt.doSpawn(proj, "rotate", sf, wt.cfg.PromptContinueFile, hHash, true)
		spawned := wt.stGet(sf, "spawned_at", "0") != prevSpawned
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "rotate", "base": base, "project": proj,
			"session": sess, "existed": existed, "graceful": graceful, "spawned": spawned})

	case "stop":
		// Kill WITHOUT restarting: the same grace chain, and nothing after
		// it — no spawn, no consumed_hash (the handoff is not consumed by a
		// stop), only the grace marker reset so a later rotation never
		// inherits a stale window.
		sess := uiSessionOf(wt, proj)
		existed := wt.tmuxHasSession(sess)
		graceful := true
		if existed {
			graceful = wt.uiGraceStop(base, sess)
		}
		wt.stSet(sf, "gentle_at", "0")
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "stop", "base": base, "project": proj,
			"session": sess, "existed": existed, "graceful": graceful})

	case "spawn":
		// The daemon's guard chain, pre-checked in the daemon's order — a
		// gated spawn refuses 409 with the decision table's own wording.
		// The prompt mirrors the daemon's choice: a handoff left on disk
		// continues it, otherwise a fresh PULL.
		uiRefreshGates(wt)
		if why := uiSpawnGuard(wt, sf); why != "" {
			jsonError(w, http.StatusConflict, why)
			return
		}
		hPresent, hHash, _, _ := wt.handoffInfo(proj)
		pf := wt.cfg.PromptPullFile
		if hPresent == 1 {
			pf = wt.cfg.PromptContinueFile
		}
		prevSpawned := wt.stGet(sf, "spawned_at", "0")
		// LOCA-224: the spawn mirrors the daemon's continue-vs-pull choice —
		// a handoff continuation is a lineage respawn (inherits the pin); a
		// fresh PULL never inherits (a dead session's stale pin must not
		// override the selection forever).
		wt.doSpawn(proj, "ui", sf, pf, hHash, hPresent == 1)
		spawned := wt.stGet(sf, "spawned_at", "0") != prevSpawned
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "spawn", "base": base, "project": proj, "spawned": spawned})
	}
}

// handleUiDaemon — POST /api/ui/daemon {"action": ...}: the daemon's own
// controls. "pass" runs ONE live pass now (the daemon's onePass, unmodified
// — every guard, every decision exactly as the scheduled pass would make
// them); "restart" is the sanctioned `systemctl --user restart agenty-watch`
// — the only restart the framework acknowledges, and a failing systemctl
// answers 500 naming the failure, never a false success.
func (s *uiServer) handleUiDaemon(w http.ResponseWriter, r *http.Request) {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("daemon action failed: %v", rec))
		}
	}()
	var req struct {
		Action string `json:"action"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	action := strings.TrimSpace(req.Action)
	if !uiDaemonActionOK(action) {
		jsonError(w, http.StatusBadRequest, "unknown daemon action — expected pass or restart")
		return
	}
	wt := s.uiWatcher()
	// Audit first, as on the steer route: the trace lands before the action.
	wt.log("*", fmt.Sprintf("daemon: %s by %s (ui)", action, s.user))
	switch action {
	case "pass":
		wt.onePass()
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "pass",
			"note": "one live pass ran — decisions and spawns are in watch.log, exactly as the scheduled pass would have made them"})
	case "restart":
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "systemctl", "--user", "restart", "agenty-watch").CombinedOutput()
		if err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("systemctl --user restart agenty-watch failed: %s",
				strings.TrimSpace(string(out))))
			return
		}
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "action": "restart"})
	}
}
