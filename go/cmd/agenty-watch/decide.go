package main

// The decision machine: one_pass → discovery → pre-scan → pass_project per
// project (descending priority, tie → name asc) → print_status. This mirrors
// watch.sh's --status path function for function; the DRY branches are the
// only ones Phase 0 can reach (--status forces DRY=1, SIM_STATE=0), so the
// binary decides exactly what the oracle would decide and writes nothing.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type projPrio struct {
	prio string
	proj string
}

type watcher struct {
	cfg cfg

	// per-run runtime state (one_pass scope)
	vllmUp   int
	vllmBusy int
	idleRun  int

	vllmMaxConc string
	vllmMaxSeqs string
	sessCap     int
	freeSlot    int

	globalSpawned int

	scanState    map[string]string
	scanSess     map[string]string
	scanPrio     map[string]string
	scanExt      map[string]string
	scanAttached map[string]string

	dState   map[string]string
	dSess    map[string]string
	dHandoff map[string]string
	dNext    map[string]string

	ordered []projPrio

	dry          int // 1 = simulate decisions, act on nothing
	simState     int // 1 = state writes allowed; --status forces 0
	dryEffective int // the CONFIGURED dry-run flag (the header's live= field)

	lastSessCap string
	pacaKey     string
	pacaAgent   string
}

func newWatcher(c cfg) *watcher {
	return &watcher{
		cfg:          c,
		scanState:    map[string]string{},
		scanSess:     map[string]string{},
		scanPrio:     map[string]string{},
		scanExt:      map[string]string{},
		scanAttached: map[string]string{},
		dState:       map[string]string{},
		dSess:        map[string]string{},
		dHandoff:     map[string]string{},
		dNext:        map[string]string{},
	}
}

func (w *watcher) warnf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "agenty watch: "+format+"\n", a...)
}

func (w *watcher) log(projBase, msg string) {
	// QUIET=1 in the --status view and no TTY → the oracle's log() is silent;
	// Phase 0 keeps it silent (the decision table is the output).
	_ = projBase
	_ = msg
}

func nowEpoch() int64 { return time.Now().Unix() }

// ---------------------------------------------------------------------------
// engine load / concurrency ceiling (watch.sh 390–410, 758–815)
// ---------------------------------------------------------------------------

func (w *watcher) updateIdleRun() {
	g := filepath.Join(w.cfg.WatchStateDir, "global.json")
	cur := w.stGet(g, "idle_run", "0")
	curN, err := strconv.Atoi(cur)
	if err != nil {
		curN = 0
	}
	w.vllmUp = 0
	w.vllmBusy = 0
	if m, err := w.httpGet(w.cfg.VLLMURL+"/metrics", 5*time.Second); err == nil {
		running := metricSum("num_requests_running", m)
		waiting := metricSum("num_requests_waiting", m)
		w.vllmBusy = running + waiting
		w.vllmUp = 1
		if running == 0 && waiting == 0 {
			curN++
		} else {
			curN = 0
		}
	} else {
		curN = 0
	}
	w.idleRun = curN
	if w.simState == 1 {
		// jq -n --argjson v "$cur" '{idle_run: $v}' → number, jq format.
		body := "{\n  \"idle_run\": " + strconv.Itoa(curN) + "\n}\n"
		tmp := g + ".tmp"
		if err := os.WriteFile(tmp, []byte(body), 0o644); err == nil {
			os.Rename(tmp, g)
		}
	}
}

func isNonNegInt(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isFloat(s string) bool {
	// ^[0-9]+(\.[0-9]+)?$
	dot := strings.IndexByte(s, '.')
	if dot < 0 {
		return isNonNegInt(s)
	}
	return isNonNegInt(s[:dot]) && isNonNegInt(s[dot+1:])
}

func (w *watcher) computeSessCap() {
	conc := w.vllmKVCacheMaxConcurrency()
	seq := w.vllmMaxNumSeqs()
	w.vllmMaxConc = conc
	w.vllmMaxSeqs = seq

	raw := seq
	if isFloat(conc) {
		raw = conc
		if i := strings.IndexByte(raw, '.'); i >= 0 {
			raw = raw[:i]
		}
		if raw == "" {
			raw = "0"
		}
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		v = 0
	}
	// never exceed the engine's hard cap
	if isNonNegInt(seq) {
		if n, _ := strconv.Atoi(seq); n > 0 && n < v {
			v = n
		}
	}
	// operator hard ceiling (can only lower)
	if isNonNegInt(w.cfg.MaxSessions) {
		if n, _ := strconv.Atoi(w.cfg.MaxSessions); n > 0 && n < v {
			v = n
		}
	}
	if v < 1 {
		v = 1
	}
	w.sessCap = v

	w.freeSlot = 0
	if w.vllmUp == 1 && isNonNegInt(strconv.Itoa(w.vllmBusy)) && w.vllmBusy < w.sessCap {
		w.freeSlot = 1
	}

	if w.lastSessCap != strconv.Itoa(w.sessCap) {
		w.log("*", fmt.Sprintf("concurrency cap -> %d session(s)", w.sessCap))
		w.lastSessCap = strconv.Itoa(w.sessCap)
	}
}

// ---------------------------------------------------------------------------
// priority + pre-scan (watch.sh 817–915)
// ---------------------------------------------------------------------------

func (w *watcher) projectPriority(proj string) string {
	name := filepath.Base(proj)
	var b strings.Builder
	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	name = b.String()
	if name == "" {
		name = "root"
	}
	for _, kv := range strings.Fields(w.cfg.Priority) {
		key, score := kv, kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key, score = kv[:i], kv[i+1:]
		}
		if key == name && isNonNegInt(score) {
			return score
		}
	}
	return w.cfg.PriorityDefault
}

func (w *watcher) preScanProject(proj string) {
	st, sess := w.sessionState(proj)
	w.scanState[proj] = st
	w.scanSess[proj] = sess
	w.scanPrio[proj] = w.projectPriority(proj)
	w.scanExt[proj] = "0"
	w.scanAttached[proj] = "0"
	if st == "RUNNING" {
		n := w.tmuxDisplay(sess, "#{session_attached}")
		if n == "1" {
			w.scanAttached[proj] = "1"
		}
		marker := w.markerForProject(proj)
		started := "0"
		if marker != "" {
			started = markerStartedEpoch(marker)
		}
		sf := w.stateFileFor(proj)
		rec := w.stGet(sf, "spawned_marker_started", "")
		// external ⇔ the watcher did not spawn THIS session (marker start
		// differs from the spawn record, or there is no record).
		if !(rec != "" && rec == started) {
			w.scanExt[proj] = "1"
		}
	}
}

func (w *watcher) preemptCheck(top string) {
	now := nowEpoch()
	// possibly a manual/attached session computing — wait, don't kill
	for q := range w.scanState {
		if q == top {
			continue
		}
		if w.scanState[q] == "RUNNING" && (w.scanExt[q] == "1" || w.scanAttached[q] == "1") {
			return
		}
	}
	for _, q := range w.preemptOrder() {
		if q == top {
			continue
		}
		if w.scanState[q] != "RUNNING" {
			continue
		}
		if w.scanExt[q] == "1" {
			continue
		}
		// never preempt a session that is NOT computing
		if w.paneIdle(w.scanSess[q]) && w.convQuiet(strings.ReplaceAll(q, "/", "-"), 5) {
			continue
		}
		qp, _ := strconv.Atoi(w.scanPrio[q])
		tp, _ := strconv.Atoi(w.scanPrio[top])
		if qp >= tp {
			continue
		}
		sf2 := w.stateFileFor(q)
		g := w.stGet(sf2, "gentle_at", "0")
		if g != "0" {
			return // its own rotation is already in flight
		}
		pg := w.stGet(sf2, "preempt_gentle_at", "0")
		if pg == "0" {
			w.log(filepath.Base(q), fmt.Sprintf("preempt (for %s, prio %s<%s): would C-c %s",
				filepath.Base(top), w.scanPrio[q], w.scanPrio[top], w.scanSess[q]))
			w.stSet(sf2, "preempt_gentle_at", strconv.FormatInt(now, 10))
			return
		}
		pgn, _ := strconv.Atoi(pg)
		if now-int64(pgn) >= int64(w.cfg.RotateGrace) {
			w.log(filepath.Base(q), fmt.Sprintf("preempt (for %s): would kill %s",
				filepath.Base(top), w.scanSess[q]))
			w.stSet(sf2, "preempt_gentle_at", "0")
			return
		}
		return
	}
}

// preemptOrder is a deterministic iteration order for the SCAN maps (the
// oracle iterates bash associative arrays — hash order, unreachable from any
// reimplementation; the fixture never reaches preempt with >1 candidate).
func (w *watcher) preemptOrder() []string {
	out := make([]string, 0, len(w.scanState))
	for q := range w.scanState {
		out = append(out, q)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// discovery (watch.sh 917–982)
// ---------------------------------------------------------------------------

func (w *watcher) discoverMarkers() []string {
	var out []string
	for _, d := range strings.Fields(w.cfg.ScanDirs) {
		args := []string{d, "-maxdepth", "3", "(", "-name", ".agenty-session", "-o", "-name", legacyMarkerPrefix + "session", ")"}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		res, err := exec.CommandContext(ctx, "find", args...).Output()
		cancel()
		if err != nil && len(res) == 0 {
			continue
		}
		for _, line := range strings.Split(string(res), "\n") {
			if line != "" {
				out = append(out, line)
			}
		}
	}
	// live tmux sessions named lc-* whose project marker resolves
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	sessOut, err := exec.CommandContext(ctx, "tmux", "list-sessions", "-F", "#{session_name}\t#{session_path}").Output()
	cancel()
	if err == nil {
		for _, line := range strings.Split(string(sessOut), "\n") {
			if line == "" {
				continue
			}
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) != 2 {
				continue
			}
			name, p := parts[0], parts[1]
			if !strings.HasPrefix(name, "lc-") || p == "" {
				continue
			}
			if mp := w.markerPath(p, "session"); mp != "" {
				out = append(out, mp)
			}
		}
	}
	return out
}

// adoptOrphanSessions mirrors adopt_orphan_sessions(): restores a LOST
// .agenty-session for a live framework session (repo dir deleted/recreated).
// Runs in every pass INCLUDING --status (a sitting session must be visible in
// the decision table); idempotent — existing markers are never touched.
func (w *watcher) adoptOrphanSessions() {
	seenp := map[string]bool{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	sessOut, err := exec.CommandContext(ctx, "tmux", "list-sessions", "-F", "#{session_name}").Output()
	cancel()
	if err != nil {
		return
	}
	for _, sess := range strings.Split(string(sessOut), "\n") {
		if sess == "" || !strings.HasPrefix(sess, "lc-") {
			continue
		}
		pid := w.tmuxListPanesFirst(sess)
		if pid == "" {
			continue
		}
		cwd, err := os.Readlink("/proc/" + pid + "/cwd")
		if err != nil || cwd == "" {
			continue
		}
		p := strings.TrimSuffix(cwd, " (deleted)")
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			continue
		}
		if seenp[p] {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, ".agenty-session")); err == nil {
			continue
		}
		if sessionName(p) != sess {
			continue // not a framework session for this path
		}
		created := w.tmuxDisplay(sess, "#{session_created}")
		if !isNonNegInt(created) {
			continue
		}
		cn, _ := strconv.ParseInt(created, 10, 64)
		nowStr := time.Now().Format("2006-01-02 15:04:05")
		startedStr := time.Unix(cn, 0).Format("2006-01-02 15:04:05")
		body := fmt.Sprintf("session=%s\nproject=%s\nstarted=%s\nrestored=%s\n", sess, p, startedStr, nowStr)
		if err := os.WriteFile(filepath.Join(p, ".agenty-session"), []byte(body), 0o644); err != nil {
			continue
		}
		seenp[p] = true
		w.log("*", "restored lost session marker for "+p)
	}
}

// ---------------------------------------------------------------------------
// autopark (watch.sh 620–731) — the churn guard's read-side decisions
// ---------------------------------------------------------------------------

// autoparkTryPark mirrors the DRY branch of autopark_try_park(): record what
// WOULD be parked. The real PATCH + audit comment is Phase 1 (board writes);
// --status never reaches it (DRY=1).
func (w *watcher) autoparkTryPark(proj, sf string, streak int) {
	line, ok := w.autoparkTarget(proj)
	if !ok {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark: streak=%d reached WATCH_AUTOPARK_STREAK=%d but the board could not identify exactly one In Progress task — NOT parking (guard retries next rotation)",
			streak, w.cfg.AutoparkStreak))
		return
	}
	parts := strings.Split(line, "\t")
	if len(parts) != 4 {
		return
	}
	tid, title := parts[1], parts[2]
	now := nowEpoch()
	count := 1
	if n, err := strconv.Atoi(w.stGet(sf, "autopark_count", "0")); err == nil {
		count = n + 1
	}
	if w.stGet(sf, "autopark_last_task", "") != tid {
		count = 1
	}
	secs := w.cfg.AutoparkRetry
	next := int64(0)
	if secs > 0 {
		s := int64(secs)
		for i := 1; i < count && s < int64(w.cfg.AutoparkRetryMax); i++ {
			s *= 2
			if s > int64(w.cfg.AutoparkRetryMax) {
				s = int64(w.cfg.AutoparkRetryMax)
			}
		}
		next = now + s
	}
	w.log(filepath.Base(proj), fmt.Sprintf("autopark: would park task %s ('%s') to the Blocked lane after %d no-progress rotations (count=%d, auto-retry after %ds) — dry run, no board writes",
		tid, title, streak, count, secs))
	// st_set calls are gated by SIM_STATE (--status: no-ops), exactly as in
	// the oracle's DRY branch.
	w.stSet(sf, "autopark_task", tid)
	w.stSet(sf, "autopark_title", title)
	w.stSet(sf, "autopark_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "autopark_count", strconv.Itoa(count))
	w.stSet(sf, "autopark_last_task", tid)
	w.stSet(sf, "autopark_next", strconv.FormatInt(next, 10))
	w.stSet(sf, "autopark_streak", "0")
}

// autoparkValve mirrors autopark_valve(): when a parked task's retry window
// elapsed, it would return it to Todo (DRY logs; the PATCH is Phase 1).
func (w *watcher) autoparkValve(proj, sf string, now int64) {
	apTask := w.stGet(sf, "autopark_task", "")
	apNext := w.stGet(sf, "autopark_next", "0")
	if !isNonNegInt(apNext) {
		apNext = "0"
	}
	if w.cfg.AutoparkRetry <= 0 {
		return // valve disabled by the operator
	}
	nextN, _ := strconv.ParseInt(apNext, 10, 64)
	if apTask == "" || nextN <= 0 || nextN > now {
		return
	}
	apPID := w.boardMapPID(proj)
	if apPID == "" {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: project unmapped — cannot return parked task %s (will retry)", apTask))
		return
	}
	body, err := w.pacaAPI("/api/v1/projects/" + apPID + "/task-statuses")
	if err != nil {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: task-statuses unreadable — keeping task %s parked (will retry)", apTask))
		return
	}
	tr, ok := decodeBoard(body)
	if !ok {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: task-statuses unreadable — keeping task %s parked (will retry)", apTask))
		return
	}
	apLane := ""
	for _, it := range tr.Data.Items {
		if it.Category == "todo" {
			apLane = it.ID
			break
		}
	}
	if apLane == "" {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: no Todo lane found — keeping parked task %s parked (will retry)", apTask))
		return
	}
	w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: would return parked task %s to Todo (retry window elapsed)", apTask))
	// DRY: state clears are gated by SIM_STATE, as in the oracle.
	w.stSet(sf, "autopark_task", "")
	w.stSet(sf, "autopark_next", "0")
	w.stSet(sf, "autopark_title", "")
}

// ---------------------------------------------------------------------------
// spawn (watch.sh 1507–1560) — Phase 0 reaches only the DRY branch
// ---------------------------------------------------------------------------

func (w *watcher) doSpawn(proj, label, sf string) {
	now := nowEpoch()
	// (a) RAM guard — runs BEFORE the DRY check, as in the oracle.
	if avail, ok := memAvailableKB(); ok && avail < w.cfg.MinFreeMemKB {
		w.stSet(sf, "last_spawn_at", strconv.FormatInt(now, 10))
		w.globalSpawned = 1
		return
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] (dry) — not started", label))
		return
	}
	// Phase 1+: the real spawn through $AGENTY_BIN (tmux + wrapper).
	w.phase0("do_spawn " + label)
}

// ---------------------------------------------------------------------------
// per-project pass (watch.sh 1696–2277)
// ---------------------------------------------------------------------------

func (w *watcher) passProject(proj string) {
	base := filepath.Base(proj)

	// pause marker → PAUSED row, no decisions
	if pauseF := w.markerPath(proj, "watch-pause"); pauseF != "" {
		next := "paused (pause file present)"
		w.dState[proj] = "PAUSED"
		st, sess := w.sessionState(proj)
		_ = st
		w.dSess[proj] = sess
		w.dHandoff[proj] = "-"
		w.dNext[proj] = next
		return
	}

	st, sess := w.sessionState(proj)
	hPresent, hHash, hMtime, _ := w.handoffInfo(proj)
	donePresent, doneHash, doneMtime, donePath := w.doneInfo(proj)
	mcpPresent, mcpHash, mcpMtime, mcpPath := w.mcpStaleInfo(proj)
	sf := w.stateFileFor(proj)
	w.ensureState(sf, proj)

	marker := w.markerForProject(proj)
	started := "0"
	if marker != "" {
		started = markerStartedEpoch(marker)
	}
	startedN, _ := strconv.ParseInt(started, 10, 64)

	// slot-aware spawn gate: is_top + a FREE KV slot
	isTop := 0
	if len(w.scanPrio) > 0 {
		maxp := 0
		for _, q := range w.scanPrio {
			if n, err := strconv.Atoi(q); err == nil && n > maxp {
				maxp = n
			}
		}
		if p, _ := strconv.Atoi(w.projectPriority(proj)); p == maxp {
			isTop = 1
		}
	}
	gateOK := 1
	gateWhy := ""
	if w.freeSlot == 0 {
		gateOK = 0
		gateWhy = fmt.Sprintf("no free slot (busy %d/%d)", w.vllmBusy, w.sessCap)
	}
	external := w.scanExt[proj]
	if external == "" {
		external = "0"
	}

	now := nowEpoch()
	prevHash := w.stGet(sf, "prev_handoff_hash", "")
	consumed := w.stGet(sf, "consumed_hash", "")
	hashAtSpawn := w.stGet(sf, "hash_at_spawn", "")
	noopStreak := w.stGet(sf, "noop_streak", "0")
	backoffUntil := w.stGet(sf, "backoff_until", "0")
	lastSpawnAt := w.stGet(sf, "last_spawn_at", "0")
	rotatedAt := w.stGet(sf, "rotated_at", "0")
	gentleAt := w.stGet(sf, "gentle_at", "0")
	prevDoneHash := w.stGet(sf, "prev_done_hash", "")
	consumedDone := w.stGet(sf, "consumed_done_hash", "")
	doneRotatedAt := w.stGet(sf, "done_rotated_at", "0")
	doneGentleAt := w.stGet(sf, "done_gentle_at", "0")
	prevMcpHash := w.stGet(sf, "prev_mcp_hash", "")
	consumedMcp := w.stGet(sf, "consumed_mcp_hash", "")
	mcpRotatedAt := w.stGet(sf, "mcp_rotated_at", "0")
	mcpGentleAt := w.stGet(sf, "mcp_gentle_at", "0")

	stable := 0
	if hHash != "" && hHash == prevHash {
		stable = 1
	}
	fresh := 0
	if hPresent == 1 && startedN > 0 && hMtime > startedN {
		fresh = 1
	}
	doneStable := 0
	if doneHash != "" && doneHash == prevDoneHash {
		doneStable = 1
	}
	doneFresh := 0
	if donePresent == 1 && startedN > 0 && doneMtime > startedN {
		doneFresh = 1
	}
	mcpStable := 0
	if mcpHash != "" && mcpHash == prevMcpHash {
		mcpStable = 1
	}
	mcpFresh := 0
	if mcpPresent == 1 && startedN > 0 && mcpMtime > startedN {
		mcpFresh = 1
	}
	attached := 0
	if sess != "" && w.tmuxHasSession(sess) {
		if w.tmuxDisplay(sess, "#{session_attached}") == "1" {
			attached = 1
		}
	}

	w.dState[proj] = st
	w.dSess[proj] = orDash(sess)
	if hPresent == 1 {
		age := (now - hMtime) / 60
		w.dHandoff[proj] = fmt.Sprintf("%s age=%dm stable=%d fresh=%d", hHash[:8], age, stable, fresh)
	} else {
		w.dHandoff[proj] = "-"
	}
	if donePresent == 1 {
		w.dHandoff[proj] += fmt.Sprintf(" done=%s dstable=%d dfresh=%d", doneHash[:8], doneStable, doneFresh)
	}
	if mcpPresent == 1 {
		w.dHandoff[proj] += fmt.Sprintf(" mcp=%s mstable=%d mfresh=%d", mcpHash[:8], mcpStable, mcpFresh)
	}
	// the autopark valve's pending task, so --status shows a guard-parked board
	if apParked := w.stGet(sf, "autopark_task", ""); apParked != "" {
		w.dHandoff[proj] += fmt.Sprintf(" parked=%s(next=%s)", apParked, w.stGet(sf, "autopark_next", "0"))
	}

	nextAction := ""
	fdNote := ""
	projEsc := strings.ReplaceAll(proj, "/", "-")

	if st == "RUNNING" {
		handoffTrigger, doneTrigger, mcpTrigger := 0, 0, 0
		if external == "0" && hPresent == 1 && fresh == 1 && stable == 1 && hHash != consumed {
			handoffTrigger = 1
		}
		if external == "0" && donePresent == 1 && doneFresh == 1 && doneStable == 1 && doneHash != consumedDone {
			doneTrigger = 1
		}
		if external == "0" && mcpPresent == 1 && mcpFresh == 1 && mcpStable == 1 && mcpHash != "" && mcpHash != consumedMcp {
			mcpTrigger = 1
		}

		// --- Monitor C — interrupted-session auto-recovery -----------------
		recoveredNow := 0
		if w.cfg.InterruptMin > 0 && attached == 0 && external == "0" {
			if w.paneIdle(sess) && w.convQuiet(projEsc, w.cfg.InterruptMin) && !w.paneWorkInFlight(sess) {
				// did-work: the conversation dir changed since THIS session's
				// spawn baseline
				convBase := w.stGet(sf, "conv_baseline", "")
				if convBase != "" && w.convDirFresh(projEsc, convBase) {
					if handoffTrigger == 0 && doneTrigger == 0 && mcpTrigger == 0 {
						if w.dry == 1 {
							w.dState[proj] = "RECOVERING"
							nextAction = fmt.Sprintf("would RECOVER interrupted session %s: write recovery HANDOFF.md + kill + respawn CONTINUE when a slot is free (idle at REPL, no work >%dm, no marker)", sess, w.cfg.InterruptMin)
						} else {
							w.phase0("write_recovery_handoff")
						}
					}
				}
			}
		}

		// stuck guard: RUNNING but no conversation activity since the spawn
		// baseline for > WATCH_STUCK_MIN → the prompt was never submitted.
		stuckTrigger := 0
		if attached == 0 && external == "0" && startedN > 0 && now-startedN > int64(w.cfg.StuckMin)*60 {
			convBase := w.stGet(sf, "conv_baseline", "")
			if !w.convDirFresh(projEsc, convBase) {
				stuckTrigger = 1
			}
		}

		switch {
		case recoveredNow == 1:
			// Monitor C acted this pass (Phase 1); nothing else to decide.
		case stuckTrigger == 1:
			if w.dry == 1 {
				nextAction = fmt.Sprintf("stuck (prompt never submitted >%dm) — would reclaim %s + respawn PULL", w.cfg.StuckMin, sess)
			} else {
				w.phase0("stuck reclaim")
			}
		case handoffTrigger == 1:
			nextAction = w.handoffRotation(proj, sf, sess, hHash, attached, rotatedAt, gentleAt, now, gateOK, gateWhy, external)
		case doneTrigger == 1 && gentleAt == "0":
			nextAction, fdNote = w.doneRotation(proj, sf, sess, doneHash, doneMtime, attached, doneRotatedAt, doneGentleAt, donePath, now, gateOK, gateWhy)
		case mcpTrigger == 1 && gentleAt == "0":
			nextAction = w.mcpRotation(proj, sf, sess, mcpHash, attached, mcpRotatedAt, mcpGentleAt, mcpPath, now, gateOK, gateWhy)
		default:
			nextAction = w.noTriggerBranch(proj, sf, sess, external, attached, startedN, gentleAt, doneGentleAt, mcpGentleAt, now, gateOK, gateWhy)
		}
	} else {
		// ------------------------------------------- Monitor B — EXITED / NONE
		if gentleAt != "0" {
			w.stSet(sf, "gentle_at", "0")
		}
		if doneGentleAt != "0" {
			w.stSet(sf, "done_gentle_at", "0")
		}
		if pg := w.stGet(sf, "preempt_gentle_at", "0"); pg != "0" {
			w.stSet(sf, "preempt_gentle_at", "0")
		}
		w.autoparkValve(proj, sf, now)
		if st == "EXITED" {
			if w.dry == 1 {
				nextAction = "would reclaim zombie " + sess
			} else {
				w.phase0("zombie reclaim")
			}
		}

		// no-op bookkeeping: a previously spawned session that has now died
		spawnedAt := w.stGet(sf, "spawned_at", "0")
		if sa, err := strconv.ParseInt(spawnedAt, 10, 64); err == nil && sa > 0 {
			life := now - sa
			noChange := 1
			if hashAtSpawn != "" && hashAtSpawn != hHash {
				noChange = 0
			}
			commits := w.gitLogSince(proj, sa)
			if commits == "" && noChange == 1 {
				ns, _ := strconv.Atoi(noopStreak)
				ns++
				backoff := w.cfg.SpawnCooldown * (1 << uint(ns-1))
				if backoff > w.cfg.SpawnBackoffMax {
					backoff = w.cfg.SpawnBackoffMax
				}
				w.stSet(sf, "noop_streak", strconv.Itoa(ns))
				w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(backoff), 10))
				w.log(base, fmt.Sprintf("spawned session was a no-op (life=%ds) — backoff %ds (streak=%d)", life, backoff, ns))
			} else {
				w.stSet(sf, "noop_streak", "0")
				w.stSet(sf, "backoff_until", "0")
				w.stSet(sf, "fast_done_streak", "0")
				w.stSet(sf, "done_suspect_hash", "")
			}
			w.stSet(sf, "spawned_at", "0")
		}

		spawnOK := 1
		if la, err := strconv.ParseInt(lastSpawnAt, 10, 64); err == nil && now-la < int64(w.cfg.SpawnCooldown) {
			spawnOK = 0
		}
		if bu, err := strconv.ParseInt(backoffUntil, 10, 64); err == nil && now < bu {
			spawnOK = 0
		}
		if w.globalSpawned == 1 {
			spawnOK = 0
		}

		if hPresent == 1 {
			if spawnOK == 1 && gateOK == 1 {
				w.doSpawn(proj, "continue", sf)
				nextAction = fmt.Sprintf("spawned CONTINUE (handoff=%s)", hHash[:8])
			} else {
				why := ""
				if spawnOK == 0 {
					why = "cooldown/backoff/one-per-pass"
				}
				if gateOK == 0 {
					if why != "" {
						why += "/"
					}
					why += gateWhy
				}
				if why == "" {
					why = "cooldown/backoff/one-per-pass"
				}
				nextAction = "handoff left — spawn pending (" + why + ")"
				if w.cfg.Preempt == 1 && isTop == 1 && w.freeSlot == 0 {
					w.preemptCheck(proj)
				}
			}
		} else if gateOK == 1 && spawnOK == 1 {
			// REST board pre-check: no LLM session unless the API says the
			// active sprint has work.
			bv, brc := w.boardWork(proj)
			if brc == 1 {
				w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(w.cfg.BoardEmptyCooldown), 10))
				nextAction = fmt.Sprintf("board empty (REST %s) — PULL skipped, recheck %ds",
					strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown)
				w.log(base, "PULL SKIPPED (REST board check) — no session spawned")
			} else if brc == 2 {
				w.doSpawn(proj, "pull", sf)
				nextAction = fmt.Sprintf("spawned PULL unverified (busy %d/%d)", w.vllmBusy, w.sessCap)
			} else {
				w.doSpawn(proj, "pull", sf)
				nextAction = fmt.Sprintf("spawned PULL (REST %s, busy %d/%d)", bv, w.vllmBusy, w.sessCap)
			}
		} else {
			why := ""
			join := func(s string) string {
				if why == "" {
					return s
				}
				return why + ", " + s
			}
			if gateOK == 0 {
				why = fmt.Sprintf("no free slot (busy %d/%d)", w.vllmBusy, w.sessCap)
			}
			if la, err := strconv.ParseInt(lastSpawnAt, 10, 64); err == nil && now-la < int64(w.cfg.SpawnCooldown) {
				why = join("spawn cooldown")
			}
			if bu, err := strconv.ParseInt(backoffUntil, 10, 64); err == nil && now < bu {
				why = join("backoff")
			}
			if w.globalSpawned == 1 {
				why = join("spawn this pass")
			}
			nextAction = "no session — " + why + ", waiting"
		}
	}

	w.stSet(sf, "prev_handoff_hash", hHash)
	w.stSet(sf, "prev_done_hash", doneHash)
	w.stSet(sf, "prev_mcp_hash", mcpHash)
	if fdNote != "" {
		nextAction = fdNote + " — " + nextAction
	}
	w.dNext[proj] = nextAction
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// handoffRotation mirrors the handoff-trigger branch (watch.sh 1929–1989).
func (w *watcher) handoffRotation(proj, sf, sess, hHash string, attached int, rotatedAt, gentleAt string, now int64, gateOK int, gateWhy, external string) string {
	if attached == 1 && w.cfg.AllowAttached == 0 {
		return "handoff ready but session attached — skipped (human at the wheel)"
	}
	ra, _ := strconv.ParseInt(rotatedAt, 10, 64)
	if now-ra < int64(w.cfg.RotateCooldown) {
		return fmt.Sprintf("rotate pending (cooldown %ds)", w.cfg.RotateCooldown)
	}
	if gentleAt == "0" {
		if w.dry == 1 {
			w.log(filepath.Base(proj), fmt.Sprintf("gentle stop: C-c would be sent to %s", sess))
		}
		w.stSet(sf, "gentle_at", strconv.FormatInt(now, 10))
		return fmt.Sprintf("would C-c %s (hard kill after %ds grace)", sess, w.cfg.RotateGrace)
	}
	ga, _ := strconv.ParseInt(gentleAt, 10, 64)
	if now-ga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit (grace %ds)", int64(w.cfg.RotateGrace)-(now-ga))
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), "would kill "+sess+" + spawn CONTINUE")
	} else {
		w.phase0("handoff kill")
	}
	w.stSet(sf, "consumed_hash", hHash)
	w.stSet(sf, "rotated_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "gentle_at", "0")
	// --- autopark churn guard: count this deferral rotation -----------------
	apFp := w.gitFingerprint(proj)
	apBase := w.stGet(sf, "git_base", "")
	apStreak := w.stGet(sf, "autopark_streak", "0")
	if !isNonNegInt(apStreak) {
		apStreak = "0"
	}
	streakN, _ := strconv.Atoi(apStreak)
	if apBase != "" && apFp == apBase {
		streakN++
		w.stSet(sf, "autopark_streak", strconv.Itoa(streakN))
		if w.cfg.AutoparkStreak > 0 && streakN >= w.cfg.AutoparkStreak && attached == 0 && external == "0" {
			w.autoparkTryPark(proj, sf, streakN)
		}
	} else {
		if streakN > 0 {
			w.log(filepath.Base(proj), fmt.Sprintf("repo progress since the last spawn — autopark streak cleared (was %d)", streakN))
		}
		w.stSet(sf, "autopark_streak", "0")
	}
	if gateOK == 1 {
		w.doSpawn(proj, "rotate", sf)
		return "rotated → CONTINUE"
	}
	return "rotated (killed) — CONTINUE pending (" + gateWhy + ")"
}

// doneRotation mirrors the done-trigger branch incl. the fast-done guard
// (watch.sh 1990–2082). Returns (nextAction, fdNote).
func (w *watcher) doneRotation(proj, sf, sess, doneHash string, doneMtime int64, attached int, doneRotatedAt, doneGentleAt, donePath string, now int64, gateOK int, gateWhy string) (string, string) {
	fdNote := ""
	// fast-done guard: a .agenty-done sooner than WATCH_FAST_DONE_MIN after
	// the spawn is almost never a genuine verdict — logged and counted,
	// deliberately never used to change rotation or throttling.
	fdSpawned := w.stGet(sf, "spawned_at", "0")
	if !isNonNegInt(fdSpawned) {
		fdSpawned = "0"
	}
	fds, _ := strconv.ParseInt(fdSpawned, 10, 64)
	if fds > 0 && doneMtime > 0 {
		fdAge := doneMtime - fds
		fdThr := int64(w.cfg.FastDoneMin) * 60
		if fdAge >= 0 && fdAge < fdThr {
			if w.stGet(sf, "done_suspect_hash", "") != doneHash {
				sus, _ := strconv.Atoi(w.stGet(sf, "fast_done_streak", "0"))
				sus++
				w.stSet(sf, "done_suspect_hash", doneHash)
				w.stSet(sf, "fast_done_streak", strconv.Itoa(sus))
				if sus >= 3 {
					w.log(filepath.Base(proj), "SUSPECT done-marker x3+: REPEAT PATTERN — the board is probably being MIS-READ")
				} else {
					w.log(filepath.Base(proj), "SUSPECT done-marker: declared too fast for a real board read")
				}
			}
			fdNote = fmt.Sprintf("SUSPECT fast done-marker %ds", fdAge)
		} else if fdAge >= fdThr && w.stGet(sf, "done_suspect_hash", "") != doneHash {
			w.stSet(sf, "fast_done_streak", "0")
			w.stSet(sf, "done_suspect_hash", doneHash)
		}
	}
	if attached == 1 && w.cfg.AllowAttached == 0 {
		return "done marker ready but session attached — skipped (human at the wheel)", fdNote
	}
	dra, _ := strconv.ParseInt(doneRotatedAt, 10, 64)
	if now-dra < int64(w.cfg.DoneCooldown) {
		return fmt.Sprintf("done rotate pending (cooldown %ds, %ds left)", w.cfg.DoneCooldown, int64(w.cfg.DoneCooldown)-(now-dra)), fdNote
	}
	if doneGentleAt == "0" {
		if w.dry == 1 {
			w.log(filepath.Base(proj), "gentle stop: C-c would be sent to "+sess+" [done]")
		}
		w.stSet(sf, "done_gentle_at", strconv.FormatInt(now, 10))
		return fmt.Sprintf("would C-c %s (hard kill after %ds grace) [done]", sess, w.cfg.RotateGrace), fdNote
	}
	dga, _ := strconv.ParseInt(doneGentleAt, 10, 64)
	if now-dga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit [done] (grace %ds)", int64(w.cfg.RotateGrace)-(now-dga)), fdNote
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), fmt.Sprintf("would kill %s + spawn PULL (done marker=%s)", sess, doneHash[:8]))
	} else {
		w.phase0("done kill")
	}
	w.stSet(sf, "consumed_done_hash", doneHash)
	w.stSet(sf, "done_rotated_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "done_gentle_at", "0")
	// a done marker means a task COMPLETED — the next task starts clean.
	w.stSet(sf, "autopark_streak", "0")
	if w.simState == 1 && donePath != "" {
		os.Remove(donePath)
	}
	if gateOK == 1 {
		bv, brc := w.boardWork(proj)
		if brc == 1 {
			w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(w.cfg.BoardEmptyCooldown), 10))
			return fmt.Sprintf("done marker consumed — board empty (REST %s), PULL deferred %ds",
				strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown), fdNote
		}
		w.doSpawn(proj, "done-pull", sf)
		return "done marker consumed → PULL (" + bv + ")", fdNote
	}
	return "done marker consumed — PULL pending (" + gateWhy + ")", fdNote
}

// mcpRotation mirrors the mcp-stale rotation branch (watch.sh 2083–2119).
func (w *watcher) mcpRotation(proj, sf, sess, mcpHash string, attached int, mcpRotatedAt, mcpGentleAt, mcpPath string, now int64, gateOK int, gateWhy string) string {
	if attached == 1 && w.cfg.AllowAttached == 0 {
		return "mcp-stale but session attached — skipped (human at the wheel)"
	}
	mra, _ := strconv.ParseInt(mcpRotatedAt, 10, 64)
	if now-mra < int64(w.cfg.RotateCooldown) {
		return fmt.Sprintf("mcp rotate pending (cooldown %ds)", w.cfg.RotateCooldown)
	}
	if mcpGentleAt == "0" {
		if w.dry == 1 {
			w.log(filepath.Base(proj), "gentle stop: C-c would be sent to "+sess+" [mcp]")
		}
		w.stSet(sf, "mcp_gentle_at", strconv.FormatInt(now, 10))
		return fmt.Sprintf("would C-c %s (hard kill after %ds grace) [mcp]", sess, w.cfg.RotateGrace)
	}
	mga, _ := strconv.ParseInt(mcpGentleAt, 10, 64)
	if now-mga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit [mcp] (grace %ds)", int64(w.cfg.RotateGrace)-(now-mga))
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), "would kill "+sess+" + spawn CONTINUE [mcp reconnect]")
	} else {
		w.phase0("mcp kill")
	}
	w.stSet(sf, "consumed_mcp_hash", mcpHash)
	w.stSet(sf, "mcp_rotated_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "mcp_gentle_at", "0")
	if w.simState == 1 && mcpPath != "" {
		os.Remove(mcpPath)
	}
	if gateOK == 1 {
		w.doSpawn(proj, "mcp-reconnect", sf)
		return "mcp marker consumed → CONTINUE (reconnect)"
	}
	return "mcp marker consumed — CONTINUE pending (" + gateWhy + ")"
}

// noTriggerBranch mirrors the stall backstop + "running" fallback
// (watch.sh 2120–2165).
func (w *watcher) noTriggerBranch(proj, sf, sess, external string, attached int, startedN int64, gentleAt, doneGentleAt, mcpGentleAt string, now int64, gateOK int, gateWhy string) string {
	projEsc := strings.ReplaceAll(proj, "/", "-")
	stallTrigger := 0
	if attached == 0 && external == "0" && startedN > 0 && now-startedN > int64(w.cfg.StallMin)*60 &&
		gentleAt == "0" && doneGentleAt == "0" && mcpGentleAt == "0" {
		convBase := w.stGet(sf, "conv_baseline", "")
		if !w.convDirFresh(projEsc, convBase) {
			stallTrigger = 1
		}
	}
	if gentleAt != "0" {
		w.stSet(sf, "gentle_at", "0")
	}
	if mcpGentleAt != "0" {
		w.stSet(sf, "mcp_gentle_at", "0")
	}
	if stallTrigger == 1 {
		if w.dry == 1 {
			return fmt.Sprintf("stalled (no markers, no conversation activity >%dm) — would reclaim %s + respawn PULL", w.cfg.StallMin, sess)
		}
		w.phase0("stall reclaim")
		return ""
	}
	if external == "1" {
		return "running (external/manual session) — watcher never rotates it; waits for it to finish"
	}
	return "running — no fresh/unconsumed handoff/done/mcp marker"
}

// gitLogSince mirrors `git -C "$proj" log --since="@EPOCH" --oneline | head -n1`.
func (w *watcher) gitLogSince(proj string, since int64) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	out, err := exec.CommandContext(ctx, "git", "-C", proj, "log", "--since=@"+strconv.FormatInt(since, 10), "--oneline").Output()
	cancel()
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(out))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// ---------------------------------------------------------------------------
// one_pass + print_status (watch.sh 2279–2335)
// ---------------------------------------------------------------------------

func (w *watcher) onePass() {
	w.updateIdleRun()
	w.computeSessCap()
	w.dState = map[string]string{}
	w.dSess = map[string]string{}
	w.dHandoff = map[string]string{}
	w.dNext = map[string]string{}
	w.globalSpawned = 0

	// Recover lost markers BEFORE discovery, so an orphaned live session is
	// visible to this pass and to --status alike.
	w.adoptOrphanSessions()

	seen := map[string]bool{}
	for _, marker := range w.discoverMarkers() {
		if marker == "" {
			continue
		}
		if !isRegularFile(marker) {
			continue
		}
		proj := markerField(marker, "project")
		if proj == "" {
			proj = filepath.Dir(marker)
		}
		if st, err := os.Stat(proj); err != nil || !st.IsDir() {
			continue
		}
		if seen[proj] {
			continue
		}
		seen[proj] = true
		if w.cfg.ProjectFilter != "" && proj != w.cfg.ProjectFilter {
			continue
		}
		w.ordered = append(w.ordered, projPrio{w.projectPriority(proj), proj})
	}
	// Pre-scan every project (read-only) BEFORE any pass acts, so the
	// top-priority project's decision (preemption) can see the others.
	for _, line := range w.ordered {
		w.preScanProject(line.proj)
	}
	// Process in DESCENDING priority (tie → name asc, deterministic).
	sort.Slice(w.ordered, func(i, j int) bool {
		pi, _ := strconv.Atoi(w.ordered[i].prio)
		pj, _ := strconv.Atoi(w.ordered[j].prio)
		if pi != pj {
			return pi > pj
		}
		return w.ordered[i].proj < w.ordered[j].proj
	})
	for _, line := range w.ordered {
		w.passProject(line.proj)
	}
}

func (w *watcher) printStatus() {
	maxp := 0
	for _, q := range w.scanPrio {
		if n, err := strconv.Atoi(q); err == nil && n > maxp {
			maxp = n
		}
	}
	live := 1
	if w.dryEffective == 1 {
		live = 0
	}
	mode := w.cfg.NewSessionMode
	if mode == "" {
		mode = "interactive"
	}
	kv := w.vllmMaxConc
	if kv == "" {
		kv = "?"
	}
	fmt.Printf("agenty watch — %s (live=%d idle_run=%d/%d top_idle=%d vllm=%s mode=%s cap=%d [vllm kv_cache_max_concurrency=%s])\n",
		time.Now().Format("2006-01-02 15:04:05"), live, w.idleRun, w.cfg.IdleSamples,
		w.cfg.TopIdleSamples, w.cfg.VLLMURL, mode, w.sessCap, kv)
	fmt.Printf("%-14s %-5s %-9s %-24s %-36s %s\n", "PROJECT", "PRIO", "STATE", "SESSION", "HANDOFF", "NEXT ACTION")
	for _, line := range w.ordered {
		p := line.proj
		if _, ok := w.dState[p]; !ok {
			continue
		}
		pr := w.scanPrio[p]
		if pr == "" {
			pr = "?"
		}
		if pr == strconv.Itoa(maxp) {
			pr += "$"
		}
		fmt.Printf("%-14s %-5s %-9s %-24s %-36s %s\n",
			filepath.Base(p), pr, w.dState[p], w.dSess[p], w.dHandoff[p], w.dNext[p])
	}
	if len(w.dState) == 0 {
		fmt.Printf("(no projects discovered — scanning: %s)\n", w.cfg.ScanDirs)
	}
}
