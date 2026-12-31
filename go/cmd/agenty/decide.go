package main

// The decision machine: one_pass → discovery → pre-scan → pass_project per
// project (descending priority, tie → name asc) → print_status. This mirrors
// watch.sh's --status path function for function; the DRY branches are the
// only ones Phase 0 can reach (--status forces DRY=1, SIM_STATE=0), so the
// binary decides exactly what the oracle would decide and writes nothing.

import (
	"fmt"
	"os"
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

	// lockFH keeps the daemon's lock-file descriptor alive for the daemon's
	// whole life (LOCA-192). Go's os.File finalizer closes the descriptor
	// when the object becomes unreachable, and runDaemon's acquisition local
	// has no use after the flock — without this stored reference the GC
	// closed the fd seconds after every start and silently released the
	// "another watcher is already running" guard (measured live 2026-12-21:
	// fd present at t=0, gone by t=12s, daemon still running).
	lockFH *os.File

	// per-run runtime state (one_pass scope)
	vllmUp   int
	vllmBusy int
	idleRun  int

	vllmMaxConc string
	vllmMaxSeqs string
	sessCap     int
	freeSlot    int

	// LOCA-74: the engine probe contract — derived ONCE per watcher run from
	// the registry's ONE resolve call (resolveEngine; the watcher consumes
	// resolution, never recomputes it — the LOCA-72 contract). Every consumer
	// branches on its FIELDS (metrics / probe / dialHost / listsModels), never
	// on a flavor-name string (the LOCA-67 capability rule).
	engine engineProbe
	// metricsSkipLogged: the configured-cap fallback for a flavor without
	// metrics is logged once per run, never on every pass (the cap-change
	// log's precedent).
	metricsSkipLogged bool
	// harnessGateLogged: under instance: harness the engine-reachability
	// spawn gate does not apply (LOCA-108) — the non-application is logged
	// once per run on the same precedent, never on every pass.
	harnessGateLogged bool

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

	// LOCA-40: the pluggable-tools resolver verdict for this pass (refusal
	// for the spawn gate; tools.go). Zero value = INACTIVE (no tools.json) —
	// the pre-LOCA-40 behavior, which is the backward-compat guarantee.
	tools toolsScanResult
	// toolsMemo caches the per-project gate scans within one pass (LOCA-224):
	// keyed by the resolved agent id for a pinned project, so a pass that
	// gates several projects under the same pin resolves the registration
	// source once. onePass resets it together with the w.tools recompute —
	// one pass, one verdict per agent, no mid-gate drift.
	toolsMemo map[string]toolsScanResult

	// output routing (watch.sh 246–254): QUIET gates the log-file append
	// (--status), TTY_OUT gates the stdout echo of every log line.
	quiet  int
	ttyOut int
	// sendChunks is the chunk count of the last send_text_chunked() — the
	// oracle's SEND_CHUNKS global, read by nothing but kept for fidelity.
	sendChunks int
}

func newWatcher(c cfg) *watcher {
	return &watcher{
		cfg: c,
		// LOCA-74: the engine contract STARTS at today's shape (the configured
		// URL, vLLM-shaped) — resolveEngine() replaces it at every real entry
		// point; a watcher built without one behaves exactly like pre-LOCA-74
		// instead of probing an empty URL.
		engine:       engineProbeDefault(c.VLLMURL),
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

// log mirrors the oracle's log() (watch.sh 248–254) byte for byte:
// "[<date +time>] [<proj|*>] <msg>", appended to $LOG_FILE unless QUIET
// (append failures are tolerated — `|| true`), echoed to stdout when
// TTY_OUT. --status runs QUIET=1 with no TTY in the parity harness, so the
// decision table stays the only output there.
func (w *watcher) log(projBase, msg string) {
	line := fmt.Sprintf("[%s] [%s] %s", time.Now().Format("2006-01-02 15:04:05"), projBase, msg)
	if w.quiet == 0 {
		if f, err := os.OpenFile(w.cfg.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString(line + "\n")
			f.Close()
		}
	}
	if w.ttyOut == 1 {
		// LOCA-101: only the ECHO carries colour — the journal write above
		// stays byte-identical for every reader (the parity harnesses pin
		// watch.log), and a piped run (ttyOut=0) never reaches here at all.
		fmt.Println(noticeEcho(line))
	}
}

// noticeEcho colours the terminal echo of a watch.log notice by what the
// line means (docs/PLAN-cli-ux-guidance.md §2 R4): a spawn or a recovery is
// healthy (sage), an exposure or a failure is red, and the neutral majority —
// the routine "nothing to do" lines — stays plain. Classification is keyword
// order, deliberately: neutral beats everything (an informational skip is
// never dressed up), then a positive recovery wins over the fear words that
// often accompany it ("INTERRUPTED ... auto-recovered" reads as recovered),
// then the red list, then the healthy verbs, else plain.
func noticeEcho(line string) string {
	l := strings.ToLower(line)
	any := func(words ...string) bool {
		for _, wd := range words {
			if strings.Contains(l, wd) {
				return true
			}
		}
		return false
	}
	switch {
	case any("skipped", "no session", "waiting", "left alone"):
		return line
	case any("auto-recovered", "recovered", "reclaimed", "cleared"):
		return sage(line)
	case any("no-op", "backoff", "parked", "autopark", "unavailable", "refused",
		"failed", "error", "stuck", "stalled", "zombie", "interrupted"):
		return red(line)
	case any("spawned", "resumed", "rotated", "written"):
		return sage(line)
	}
	return line
}

// hash8 is bash's ${s:0:8} — at most 8 bytes, no panic on short values.
func hash8(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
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
	if w.engine.metrics != "" {
		if m, err := w.httpGet(w.engine.url+w.engine.metrics, 5*time.Second); err == nil {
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
			// LOCA-116 (option 3, operator decision 2026-12-16): a FAILED
			// sample is evidence of nothing — curN stays as it is: it neither
			// increments nor resets (Dec 13: a degraded metrics surface held
			// idle_run at 0 for a whole quiet Sunday). Only a confirmed busy
			// sample resets; only a confirmed zero-load sample ticks. The
			// maintenance gate's own probe at scan time keeps its fail-safe-
			// busy behavior — this is the rotation watcher's counter only.
		}
	} else {
		// LOCA-74: a flavor whose profile declares NO metrics path (openai,
		// anthropic) — the only honest read is reachability (the profile's
		// probe path, else a TCP dial), and the load stays UNMEASURED: never
		// a fabricated busy count, never an idle_run claim we cannot evidence.
		if w.engineReachable() {
			w.vllmUp = 1
		}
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
	// LOCA-74: a flavor without a metrics path gets NO vLLM-shaped facts — no
	// kv number, no pgrep read of `vllm serve`. The capacity gate falls back
	// to the CONFIGURED cap (logged once, naming the endpoint and why) and the
	// free slot is reachability alone — load unmeasured, never a fake busy 0.
	if w.engine.metrics == "" {
		// LOCA-108: under harness there is no engine to measure AT ALL — the
		// skip log names the instance instead of an endpoint ("no engine to
		// probe", never "metrics unavailable": there is nothing whose metrics
		// could be unavailable). The rest of the branch is the same honest
		// degradation the metrics-less flavors already take.
		harness := w.engine.instance == instanceHarness
		name := w.endpointName()
		w.vllmMaxConc = ""
		w.vllmMaxSeqs = ""
		if !w.metricsSkipLogged {
			w.metricsSkipLogged = true
			if harness {
				w.log("*", "instance harness: no engine to probe — capacity gate falls back to the configured cap")
			} else {
				w.log("*", fmt.Sprintf("endpoint %s (%s): metrics unavailable — capacity gate falls back to the configured cap", name, w.engine.flavor))
			}
		}
		v, err := strconv.Atoi(w.cfg.MaxSessionsFallback)
		if err != nil {
			v = 0
		}
		if v < 1 {
			v = 1
		}
		// the operator ceiling can only lower — same rule as the metrics path
		if isNonNegInt(w.cfg.MaxSessions) {
			if n, _ := strconv.Atoi(w.cfg.MaxSessions); n > 0 && n < v {
				v = n
			}
		}
		w.sessCap = v
		w.freeSlot = 0
		if w.vllmUp == 1 {
			w.freeSlot = 1
		}
		if w.lastSessCap != strconv.Itoa(w.sessCap) {
			if harness {
				w.log("*", fmt.Sprintf("concurrency cap -> %d session(s) (instance harness: no engine to probe, using configured cap)", w.sessCap))
			} else {
				w.log("*", fmt.Sprintf("concurrency cap -> %d session(s) (endpoint %s: no metrics (flavor %s), using configured cap)", w.sessCap, name, w.engine.flavor))
			}
			w.lastSessCap = strconv.Itoa(w.sessCap)
		}
		return
	}
	conc := w.vllmKVCacheMaxConcurrency()
	seq := w.vllmMaxNumSeqs()
	w.vllmMaxConc = conc
	w.vllmMaxSeqs = seq

	// base/ceil_note reproduce the oracle's log annotation (watch.sh 775–791):
	// which metric drove the cap, plus the operator ceiling when it lowered.
	base := fmt.Sprintf("vllm max_num_seqs=%s (kv concurrency unreadable, using fallback)", seq)
	raw := seq
	if isFloat(conc) {
		raw = conc
		if i := strings.IndexByte(raw, '.'); i >= 0 {
			raw = raw[:i]
		}
		if raw == "" {
			raw = "0"
		}
		base = fmt.Sprintf("vllm kv_cache_max_concurrency=%s, max_num_seqs=%s", conc, seq)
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
	ceilNote := ""
	if isNonNegInt(w.cfg.MaxSessions) {
		if n, _ := strconv.Atoi(w.cfg.MaxSessions); n > 0 && n < v {
			v = n
			ceilNote = ", ceiling=" + w.cfg.MaxSessions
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

	// Log only when the effective cap changes (not every pass) — watch.sh 810.
	if w.lastSessCap != strconv.Itoa(w.sessCap) {
		w.log("*", fmt.Sprintf("concurrency cap -> %d session(s) (%s%s)", w.sessCap, base, ceilNote))
		w.lastSessCap = strconv.Itoa(w.sessCap)
	}
}

// ---------------------------------------------------------------------------
// endpoint naming + honest load notes (LOCA-74)
// ---------------------------------------------------------------------------

// endpointName names the resolved endpoint in output: the registry id when
// one resolved, else the URL (the override/default carry no id).
func (w *watcher) endpointName() string {
	if w.engine.id != "" {
		return w.engine.id
	}
	return w.engine.url
}

// loadNote is the load annotation on decision lines: today's busy count when
// the engine exposes metrics, an honest "load unmeasured" note for a flavor
// that declares none (LOCA-74 — never a fabricated busy count), and under
// harness the instance named with what there is nothing to measure (LOCA-108).
func (w *watcher) loadNote() string {
	if w.engine.instance == instanceHarness {
		return "instance harness, no engine to measure"
	}
	if w.engine.metrics == "" {
		return fmt.Sprintf("endpoint %s, load unmeasured", w.endpointName())
	}
	return fmt.Sprintf("busy %d/%d", w.vllmBusy, w.sessCap)
}

// statusEngineParts renders the header's engine tail, shared by the status
// table and the daemon's startup line: the endpoint field (" endpoint=<id>",
// present ONLY when a registry endpoint resolved — the override and the
// unseeded default keep today's byte-identical header, the parity contract)
// and the bracket (today's kv annotation for a metrics-shaped engine; an
// honest degradation note for a flavor without metrics — the wording follows
// the profile's FIELDS, never a flavor-name string).
func (w *watcher) statusEngineParts() (epField, bracket string) {
	if w.engine.instance == instanceHarness {
		// LOCA-108: the subscription world — the instance is named in place
		// of an endpoint id, and the bracket says plainly what there is
		// nothing to measure (never "metrics unavailable": there is no engine
		// at all, and never a vllm kv claim).
		return " instance=harness", " [no engine to probe — using configured cap]"
	}
	if w.engine.id != "" {
		epField = " endpoint=" + w.engine.id
	}
	if w.engine.metrics != "" {
		kv := w.vllmMaxConc
		if kv == "" {
			kv = "?"
		}
		return epField, fmt.Sprintf(" [vllm kv_cache_max_concurrency=%s]", kv)
	}
	if w.engine.probeLabel() == "unprobed" {
		return epField, " [unprobed — using configured cap]"
	}
	return epField, " [metrics unavailable — using configured cap]"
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
		// LOCA-224: both probes judge under the candidate's OWN agent.
		if w.paneIdle(q, w.scanSess[q]) && w.convQuiet(q, 5) {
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
			continue // its own rotation is already in flight — try the next candidate
		}
		pg := w.stGet(sf2, "preempt_gentle_at", "0")
		if pg == "0" {
			if w.dry == 1 {
				w.log(filepath.Base(q), fmt.Sprintf("preempt (for %s, prio %s<%s): would C-c %s",
					filepath.Base(top), w.scanPrio[q], w.scanPrio[top], w.scanSess[q]))
			} else {
				w.tmuxSendC_c(w.scanSess[q])
				w.log(filepath.Base(top), fmt.Sprintf("preempt: C-c sent to %s (%s, prio %s<%s) to free the slot",
					w.scanSess[q], filepath.Base(q), w.scanPrio[q], w.scanPrio[top]))
			}
			w.stSet(sf2, "preempt_gentle_at", strconv.FormatInt(now, 10))
			return
		}
		pgn, _ := strconv.Atoi(pg)
		if now-int64(pgn) >= int64(w.cfg.RotateGrace) {
			if w.dry == 1 {
				w.log(filepath.Base(q), fmt.Sprintf("preempt (for %s): would kill %s",
					filepath.Base(top), w.scanSess[q]))
			} else {
				w.tmuxKillSession(w.scanSess[q])
				// The oracle's log line carries a stray third closing paren
				// ("(%s))") — preserved byte-for-byte on purpose.
				w.log(filepath.Base(top), fmt.Sprintf("preempt: killed %s (%s)) — slot freed for %s",
					w.scanSess[q], filepath.Base(q), filepath.Base(top)))
			}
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

// isRegistered mirrors the oracle's is_registered() (LOCA-27): a project is
// watcher-managed only when it sits under a registered scan dir
// (WATCH_SCAN_DIRS — the list `agenty watch <folder>` writes). Applied at
// BOTH discovery choke points — the marker loop in onePass (covers the find
// sweep AND the tmux adoption path) and adoptOrphanSessions (a lost marker is
// never restored for an unregistered folder). Registered folders keep the
// full management, orphan recovery included.
func (w *watcher) isRegistered(proj string) bool {
	p := strings.TrimSuffix(proj, "/")
	if p == "" {
		p = "/"
	}
	for _, d := range strings.Fields(w.cfg.ScanDirs) {
		d = strings.TrimSuffix(d, "/")
		if d == "" {
			d = "/"
		}
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

func (w *watcher) discoverMarkers() []string {
	var out []string
	for _, d := range strings.Fields(w.cfg.ScanDirs) {
		args := []string{d, "-maxdepth", "3", "(", "-name", ".agenty-session", "-o", "-name", legacyMarkerPrefix + "session", ")"}
		res, ok := boundedOutput(probeExecTimeout, "find", args...)
		// LOCA-220 contract kept: find's PARTIAL output on a non-zero exit
		// is still used — only a wall/timeout with nothing captured skips
		// the directory.
		if !ok && len(res) == 0 {
			continue
		}
		for _, line := range strings.Split(res, "\n") {
			if line != "" {
				out = append(out, line)
			}
		}
	}
	// live tmux sessions named ag-* (or the pre-rename lc-* during the
	// LOCA-25 transition) whose project marker resolves
	sessOut, ok := boundedOutput(probeExecTimeout, "tmux", "list-sessions", "-F", "#{session_name}\t#{session_path}")
	if ok {
		for _, line := range strings.Split(string(sessOut), "\n") {
			if line == "" {
				continue
			}
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) != 2 {
				continue
			}
			name, p := parts[0], parts[1]
			// LOCA-25 transitional: both the new ag- and the pre-rename lc- prefix.
			if p == "" || (!strings.HasPrefix(name, "ag-") && !strings.HasPrefix(name, "lc-")) {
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
	sessOut, ok := boundedOutput(probeExecTimeout, "tmux", "list-sessions", "-F", "#{session_name}")
	if !ok {
		return
	}
	for _, sess := range strings.Split(sessOut, "\n") {
		// LOCA-25 transitional: both the new ag- and the pre-rename lc- prefix.
		if sess == "" || (!strings.HasPrefix(sess, "ag-") && !strings.HasPrefix(sess, "lc-")) {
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
		// LOCA-27 opt-in gate: never restore a marker for an unregistered
		// folder (the doop-incident path — recovery must not pull in folders
		// nobody opted in). Registered folders keep the full recovery.
		if !w.isRegistered(p) {
			continue
		}
		if seenp[p] {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, ".agenty-session")); err == nil {
			continue
		}
		// The name must match a derivation of this path — new ag- form or the
		// pre-rename lc- form (LOCA-25 transitional), or it is not a framework
		// session for this path.
		if sess != sessionName(p) && sess != legacySessionName(p) {
			continue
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
	pid, tid, title, blocked := parts[0], parts[1], parts[2], parts[3]
	now := nowEpoch()
	// Retry interval: WATCH_AUTOPARK_RETRY doubling per park OF THE SAME TASK
	// (autopark_last_task), capped at WATCH_AUTOPARK_RETRY_MAX. The oracle's
	// DRY log prints the DOUBLED secs, not the configured base.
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
		for i := 1; i < count && secs < w.cfg.AutoparkRetryMax; i++ {
			secs *= 2
			if secs > w.cfg.AutoparkRetryMax {
				secs = w.cfg.AutoparkRetryMax
			}
		}
		next = now + int64(secs)
	} else {
		next = 0 // valve disabled: parked stays parked until a human acts
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark: would park task %s ('%s') to the Blocked lane after %d no-progress rotations (count=%d, auto-retry after %ds) — dry run, no board writes",
			tid, title, streak, count, secs))
		// The st_set group runs in BOTH branches; the stSet calls are gated by
		// SIM_STATE (--status: no-ops), exactly as in the oracle.
		w.stSet(sf, "autopark_task", tid)
		w.stSet(sf, "autopark_title", title)
		w.stSet(sf, "autopark_at", strconv.FormatInt(now, 10))
		w.stSet(sf, "autopark_count", strconv.Itoa(count))
		w.stSet(sf, "autopark_last_task", tid)
		w.stSet(sf, "autopark_next", strconv.FormatInt(next, 10))
		w.stSet(sf, "autopark_streak", "0")
		return
	}
	// Live: PATCH the task into the Blocked lane first. A failed PATCH means no
	// park at all — state untouched, guard retries next rotation.
	if !w.pacaAPIM("PATCH", "/api/v1/projects/"+pid+"/tasks/"+tid, `{"status_id":`+jqStr(blocked)+`}`) {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark: PATCH failed parking task %s — NOT recording the park (guard retries next rotation)", tid))
		return
	}
	retryNote := ""
	if next > 0 {
		retryNote = fmt.Sprintf("It returns to Todo automatically after %ds when the retry window elapses (the interval doubles per park of the same task, capped at %ds) unless a worker completes it first.",
			next-now, w.cfg.AutoparkRetryMax)
	} else {
		retryNote = "Auto-retry is DISABLED (WATCH_AUTOPARK_RETRY=0): it stays parked until a human returns it to a workable lane."
	}
	// The audit comment is best-effort: a failed POST still leaves the task
	// parked — the log line is the fallback record.
	cbody := autoparkCommentBody(
		fmt.Sprintf("Watcher autopark (churn guard): parked after %d consecutive deferral rotations with no repo progress (git fingerprint unchanged since the last spawn).", streak),
		fmt.Sprintf("The task leaves the In Progress lane, so the rotation loop ends and the rest of the board becomes adoptable again. %s Knobs: WATCH_AUTOPARK_STREAK / WATCH_AUTOPARK_RETRY / WATCH_AUTOPARK_RETRY_MAX in watch.conf.", retryNote),
		"Audit trail: this comment is the record of the automatic park. Incident pattern: agenty 2026-12-08 (LOCA-17 — 35 deferral rotations, zero progress).")
	if cbody != "" && !w.pacaAPIM("POST", "/api/v1/projects/"+pid+"/tasks/"+tid+"/activities/comments", `{"content":`+cbody+`}`) {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark: parked task %s but the audit comment failed to post (non-fatal)", tid))
	}
	w.stSet(sf, "autopark_task", tid)
	w.stSet(sf, "autopark_title", title)
	w.stSet(sf, "autopark_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "autopark_count", strconv.Itoa(count))
	w.stSet(sf, "autopark_last_task", tid)
	w.stSet(sf, "autopark_next", strconv.FormatInt(next, 10))
	w.stSet(sf, "autopark_streak", "0")
	// The oracle's ${next:+, auto-retry in …} tests for NON-EMPTY (not >0), so
	// the clause is ALWAYS included — with the valve disabled (next=0) it
	// prints a negative "auto-retry in". Kept byte-faithful on purpose.
	w.log(filepath.Base(proj), fmt.Sprintf("autopark: parked task %s ('%s') to the Blocked lane after %d no-progress rotations (count=%d, auto-retry in %ds)",
		tid, title, streak, count, next-now))
	// LOCA-124: task.blocked — the stream's loudest kind (a task waits for a
	// human); emitted right where the park is recorded, errors dropped.
	w.notifyEv("task.blocked", filepath.Base(proj), tid, "task parked in Blocked (autopark)",
		fmt.Sprintf("%d consecutive no-progress rotations (park #%d); auto-retry in %ds — task: '%s'", streak, count, next-now, title))
}

// autoparkValve mirrors autopark_valve(): when a parked task's retry window
// elapsed, it would return it to Todo (DRY logs; the PATCH is Phase 1).
// LOCA-237: before the un-park PATCH it reads the task's current status and
// un-parks ONLY a task that is still in the Blocked lane — a task that moved
// on while parked (completed, re-adopted) is left alone, never resurrected.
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
	// decodeBoardItems (NOT decodeBoard): the oracle's lane lookup is a bare jq
	// with 2>/dev/null and NO .success check — items decode whenever the JSON
	// parses; a broken body yields no lane ("no Todo lane found"), never an
	// "unreadable" log.
	items, _ := decodeBoardItems(body)
	apLane := ""
	for _, it := range items {
		if it.Category == "todo" {
			apLane = it.ID
			break
		}
	}
	if apLane == "" {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: no Todo lane found — keeping parked task %s parked (will retry)", apTask))
		return
	}
	// LOCA-237: the resurrection guard. The Blocked-lane derivation matches
	// autoparkTarget (first lane whose name contains "blocked"); the status
	// walk reuses boardWork's proven read shape (sprint_id + status_id +
	// page_size) over the non-completed sprints, newest first. Any read
	// failure keeps the park and retries next pass — the valve never guesses
	// a status.
	apBlocked := ""
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Name), "blocked") {
			apBlocked = it.ID
			break
		}
	}
	if apBlocked == "" {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: no Blocked lane found — keeping parked task %s parked (will retry)", apTask))
		return
	}
	checkFail := fmt.Sprintf("autopark valve: Blocked-lane check failed for parked task %s — keeping it parked (will retry)", apTask)
	sBody, serr := w.pacaAPI("/api/v1/projects/" + apPID + "/sprints")
	if serr != nil {
		w.log(filepath.Base(proj), checkFail)
		return
	}
	sr, sok := decodeBoard(sBody)
	if !sok {
		w.log(filepath.Base(proj), checkFail)
		return
	}
	sps := make([]boardItem, 0, len(sr.Data.Items))
	for _, it := range sr.Data.Items {
		if it.Status != "completed" {
			sps = append(sps, it)
		}
	}
	sort.SliceStable(sps, func(i, j int) bool { return sps[i].CreatedAt < sps[j].CreatedAt })
	for i, j := 0, len(sps)-1; i < j; i, j = i+1, j-1 {
		sps[i], sps[j] = sps[j], sps[i]
	}
	found := false
	for _, sp := range sps {
		tBody, terr := w.pacaAPI("/api/v1/projects/" + apPID + "/tasks?sprint_id=" + sp.ID +
			"&status_id=" + apBlocked + "&page_size=100")
		if terr != nil {
			w.log(filepath.Base(proj), checkFail)
			return
		}
		tr, tok := decodeBoard(tBody)
		if !tok || tr.Data.Items == nil {
			w.log(filepath.Base(proj), checkFail)
			return
		}
		for _, it := range tr.Data.Items {
			if it.ID == apTask {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	rc := 0
	if !found {
		// The task moved on while parked — leave it alone, and the rc==0 block
		// below clears the park record (the retry is moot).
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: parked task %s was not found in the Blocked lane — leaving it alone (no un-park)", apTask))
	} else if w.dry == 1 {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: would return parked task %s to Todo (retry window elapsed)", apTask))
	} else if w.pacaAPIM("PATCH", "/api/v1/projects/"+apPID+"/tasks/"+apTask, `{"status_id":`+jqStr(apLane)+`}`) {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: returned parked task %s to Todo — retry window elapsed (interval doubles per park, capped at %ds)",
			apTask, w.cfg.AutoparkRetryMax))
	} else {
		w.log(filepath.Base(proj), fmt.Sprintf("autopark valve: PATCH failed returning %s to Todo — keeping the park (will retry next pass)", apTask))
		rc = 1
	}
	// rc==0 covers DRY and a live PATCH success; on a failed live PATCH the
	// park state stays and the valve retries next pass. The stSet calls are
	// gated by SIM_STATE, as in the oracle.
	if rc == 0 {
		w.stSet(sf, "autopark_task", "")
		w.stSet(sf, "autopark_next", "0")
		w.stSet(sf, "autopark_title", "")
	}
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
		if w.engine.instance == instanceHarness {
			// LOCA-108: the engine-reachability spawn gate does NOT apply
			// under harness — there is no engine to reach, and blocking
			// spawns on a probe that can never succeed would be a fake gate.
			// freeSlot stays the honest 0 (never a fabricated free slot);
			// the gate simply does not close, and the non-application is
			// logged once per run (the metricsSkipLogged precedent).
			if !w.harnessGateLogged {
				w.harnessGateLogged = true
				w.log("*", "instance harness: engine-reachability spawn gate does not apply — no engine to reach (the agent's own subscription serves the sessions)")
			}
		} else {
			gateOK = 0
			if w.engine.metrics == "" {
				// LOCA-74: no metrics — the slot gate is reachability alone; the
				// reason names the endpoint, never a fabricated busy count.
				gateWhy = fmt.Sprintf("no free slot (endpoint %s unreachable)", w.endpointName())
			} else {
				gateWhy = fmt.Sprintf("no free slot (busy %d/%d)", w.vllmBusy, w.sessCap)
			}
		}
	}
	// LOCA-40: the tools-config gate (PLAN-pluggable-tools §3/§5). An
	// unresolved required category behaves exactly like a full box — kills
	// and rotations still run, only NEW spawns are refused. Computed AFTER
	// the slot gate so the refusal is the reason shown whenever it fires.
	// INACTIVE (no tools.json) never overrides — backward compatibility.
	//
	// LOCA-224: the gate resolves PER PROJECT — the agent the project's
	// session actually runs under (its marker's pin) gates its spawns; an
	// unpinned project keeps the selection's scan byte-for-byte. The
	// 2026-12-22 incident: the selection moved to an adapter declaring no
	// MCP registration file, and the required-category check against nothing
	// refused EVERY new spawn fleet-wide. That shape now scans UNVERIFIABLE
	// (tools.go fail-open) and the gate skips the check — logged and
	// recorded, never refused.
	gateTools := w.toolsScanFor(proj)
	if gateTools.Active && gateTools.Refusal != "" {
		gateOK = 0
		gateWhy = gateTools.Refusal
	}
	// Refusal transition bookkeeping: log + state write happen ONLY on a
	// 0→1 / 1→0 edge and ONLY while the config is active, so a resolved
	// install never sees a tools_refused field at all (assert_state_empty
	// semantics) and a stable refusal never spams the log. Mirrored
	// byte-for-byte in watch.sh (parity contract).
	if gateTools.Active {
		prevRefused := w.stGet(sf, "tools_refused", "")
		if gateTools.Refusal != "" {
			if prevRefused != "1" {
				w.log(base, fmt.Sprintf("SPAWN REFUSED: %s — see: agenty tools check", gateTools.Refusal))
				w.stSet(sf, "tools_refused", "1")
			}
		} else if prevRefused == "1" {
			w.log(base, "spawn refusal cleared — required tool category resolves again (agenty tools list)")
			w.stSet(sf, "tools_refused", "0")
		}
		// LOCA-224 unverifiable transition bookkeeping — the same edge
		// discipline as the refusal (log + state on 0→1 / 1→0 only), so a
		// stable unverifiable gate never spams the log and a machine whose
		// agent declares a registration file never sees the field at all.
		prevUnv := w.stGet(sf, "tools_unverifiable", "")
		if gateTools.Unverifiable {
			if prevUnv != "1" {
				w.log(base, "tools check unverifiable — agent declares no MCP registration file; required-category gate skipped (agenty tools list)")
				w.stSet(sf, "tools_unverifiable", "1")
			}
		} else if prevUnv == "1" {
			w.log(base, "tools unverifiability cleared — agent's MCP registration file resolves again (agenty tools list)")
			w.stSet(sf, "tools_unverifiable", "0")
		}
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
		// LOCA-263 (2026-12-30 incident): every in-scope skip now records
		// its reason — state key int_skip, logged to watch.log only when
		// the reason CHANGES (the 20 s poll must not flood, and the state
		// file survives restarts, so a restarted watcher does not re-log
		// the same skip). The incident's session was skipped for 2h23m
		// with no trace at all. Out of scope, never logged: the monitor
		// disarmed (WATCH_INTERRUPT_MIN=0 — deliberate config) and external
		// sessions (not the watcher's to recover).
		recoveredNow := 0
		if w.cfg.InterruptMin > 0 && external == "0" {
			reason := ""
			switch {
			case attached == 1:
				reason = "attached"
			case !w.paneIdle(proj, sess):
				reason = "pane-not-idle"
			case !w.convQuiet(proj, w.cfg.InterruptMin):
				reason = "conversation-active"
			case w.paneWorkInFlight(sess):
				reason = "work-in-flight"
			default:
				// did-work: the conversation dir changed since THIS session's
				// spawn baseline
				convBase := w.stGet(sf, "conv_baseline", "")
				switch {
				case convBase == "":
					reason = "no-baseline"
				case !w.convDirFresh(proj, convBase):
					reason = "no-work-since-baseline"
				case handoffTrigger != 0 || doneTrigger != 0 || mcpTrigger != 0:
					reason = "rotation-pending"
				}
			}
			if reason != "" {
				if prev := w.stGet(sf, "int_skip", ""); prev != reason {
					w.log(base, fmt.Sprintf("INTERRUPTED-check skip %s: %s", sess, reason))
				}
				w.stSet(sf, "int_skip", reason)
			} else {
				// All gates passed — the skip reason is stale; clear it
				// (only when set — a clean run never creates the key).
				if w.stGet(sf, "int_skip", "") != "" {
					w.stSet(sf, "int_skip", "")
				}
				if handoffTrigger == 0 && doneTrigger == 0 && mcpTrigger == 0 {
					if w.dry == 1 {
						w.dState[proj] = "RECOVERING"
						nextAction = fmt.Sprintf("would RECOVER interrupted session %s: write recovery HANDOFF.md + kill + respawn CONTINUE when a slot is free (idle at REPL, no work >%dm, no marker)", sess, w.cfg.InterruptMin)
					} else {
						// The marker is written BEFORE the kill on purpose: if
						// the kill fails, the next pass sees a RUNNING session
						// with a fresh unconsumed handoff and Monitor A
						// completes the recovery.
						w.writeRecoveryHandoff(proj, sess, w.convNewestEpoch(proj))
						recoveredNow = 1
						w.log(base, fmt.Sprintf("INTERRUPTED session detected + auto-recovered: %s idle at REPL, no work for >%dm, no marker — recovery HANDOFF.md written, killing the dead session; the next pass spawns CONTINUE when a free slot exists", sess, w.cfg.InterruptMin))
						w.tmuxKillSession(sess)
						w.dState[proj] = "RECOVERING"
						nextAction = "interrupted session killed — recovery handoff written; CONTINUE spawn pending (free KV slot / one-per-pass)"
					}
				}
			}
		}

		// stuck guard: RUNNING but no conversation activity since the spawn
		// baseline for > WATCH_STUCK_MIN → the prompt was never submitted.
		stuckTrigger := 0
		if attached == 0 && external == "0" && startedN > 0 && now-startedN > int64(w.cfg.StuckMin)*60 {
			convBase := w.stGet(sf, "conv_baseline", "")
			if !w.convDirFresh(proj, convBase) {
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
				w.tmuxKillSession(sess)
				w.log(base, fmt.Sprintf("reclaimed stuck session %s (RUNNING but no prompt submitted for >%dm)", sess, w.cfg.StuckMin))
				// LOCA-124: session.reclaimed — the stuck guard's kill is the
				// stream's news (the stuck detail says why).
				w.notifyEv("session.reclaimed", base, "", "stuck session reclaimed",
					fmt.Sprintf("%s: RUNNING but no prompt submitted for >%dm — killed; PULL respawn follows the gate", sess, w.cfg.StuckMin))
				w.stSet(sf, "rotated_at", strconv.FormatInt(now, 10))
				if gateOK == 1 {
					// LOCA-176: the reclaim (kill) still happens — the stuck
					// session is dead weight either way — but an unmapped dir
					// must not get a PULL respawn: it could never do board work,
					// and the reclaim→respawn→stuck loop is the waste itself.
					if w.unmappedSkip(proj) {
						w.log(base, "PULL respawn SKIPPED (no board mapping) — session reclaimed, nothing to respawn into")
						nextAction = "reclaimed stuck session — PULL skipped (no board mapping)"
					} else {
						w.doSpawn(proj, "stuck-reclaim", sf, w.cfg.PromptPullFile, hHash, true)
						nextAction = "reclaimed stuck session → respawn PULL"
					}
				} else {
					nextAction = fmt.Sprintf("reclaimed stuck session — PULL pending (%s)", gateWhy)
				}
			}
		case handoffTrigger == 1:
			nextAction = w.handoffRotation(proj, sf, sess, hHash, attached, rotatedAt, gentleAt, now, gateOK, gateWhy, external)
		case doneTrigger == 1 && gentleAt == "0":
			nextAction, fdNote = w.doneRotation(proj, sf, sess, doneHash, doneMtime, attached, doneRotatedAt, doneGentleAt, donePath, now, gateOK, gateWhy, hHash)
		case mcpTrigger == 1 && gentleAt == "0":
			nextAction = w.mcpRotation(proj, sf, sess, mcpHash, attached, mcpRotatedAt, mcpGentleAt, mcpPath, now, gateOK, gateWhy, hHash)
		default:
			// LOCA-133: the operator-message drain — nothing else acts on
			// this pass, so the project's oldest queued message is
			// delivered at the idle boundary (injected, verified, stamped).
			// Mid-turn it stays queued and the drain is silent; the table
			// keeps the plain RUNNING note. The drain runs BEFORE
			// noTriggerBranch on purpose: a verified injection makes the
			// conv dir fresh, which is exactly what defuses the stall
			// trigger — injecting into a stalled session wakes it, and a
			// failed verify lets the stall reclaim proceed honestly.
			// A rotation-in-flight session (a gentle stage armed) is
			// excluded: it is about to die, and a stamped delivery nobody
			// reads is worse than the next session's prompt backstop.
			drainNote := ""
			if gentleAt == "0" && doneGentleAt == "0" && mcpGentleAt == "0" {
				drainNote = w.drainMessages(proj, sess, external, attached)
			}
			nt := w.noTriggerBranch(proj, sf, sess, external, attached, startedN, gentleAt, doneGentleAt, mcpGentleAt, now, gateOK, gateWhy, hHash)
			if drainNote != "" {
				nextAction = drainNote
			} else {
				nextAction = nt
			}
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
			// LOCA-82: "cannot judge" is not "EXITED". An adapter that
			// declares no proc-pattern gives the process tree nothing to
			// match — session_state's EXITED here is absence of evidence,
			// not evidence of death (the pane may hold a live REPL, possibly
			// mid-turn). Zombie reclaim must not fire on that alone: skip it
			// with one honest log line (the LOCA-67 degradation pattern),
			// noted once per session episode so a fast poll does not spam
			// watch.log; the note clears when the session is truly gone
			// (NONE — tmux has-session is direct evidence).
			// LOCA-222: the adapter judged is the SESSION's own — the marker
			// pin when one exists, else the global selection (today's
			// behavior). A selection switch must not flip a live session's
			// judgment: the 2026-12-22 incident reclaimed three healthy
			// sessions minutes after `agenty agents select` moved the
			// selection away from the agent they were spawned under.
			if a := w.sessionAgent(proj); a.ProcRe == nil {
				if w.stGet(sf, "zombie_skip_noted", "0") != "1" {
					if w.dry == 1 {
						nextAction = "zombie reclaim skipped — no proc-pattern, liveness cannot be judged"
					} else {
						w.log(base, fmt.Sprintf("zombie reclaim skipped for %s — agent %q declares no proc-pattern; liveness cannot be judged, leaving the session alone", sess, a.Binary))
						w.stSet(sf, "zombie_skip_noted", "1")
					}
				}
			} else if w.dry == 1 {
				nextAction = "would reclaim zombie " + sess
			} else if w.paneAgentProcAlive(sess, a) {
				// LOCA-223 (2026-12-22): the EXITED verdict rides on probes
				// that can fail transiently — a pstree timeout/error, a tmux
				// hiccup — while the agent is alive. The reclaim's kill is
				// destructive and irreversible: one misfired pass killed three
				// live claude sessions (vodorarno/linux-phone/agenty) at
				// 19:11:34-37, taking a worker's in-flight runner pipeline with
				// it (exit 137). The kill now requires independent confirmation
				// — a direct /proc scan of the pane's tree for the adapter's
				// proc-pattern, no external command, nothing to misfire. s13
				// stays green: its zombie pane runs `sleep 600`, which the
				// pattern never matches, so the kill proceeds.
				w.log(base, fmt.Sprintf("zombie reclaim skipped for %s — agent process alive in the pane tree; the EXITED verdict was a liveness-probe misfire, session left alone (LOCA-223)", sess))
			} else {
				w.tmuxKillSession(sess)
				w.log(base, "reclaimed zombie session "+sess)
			}
		} else {
			// NONE — the session is truly gone: clear the episode notes so the
			// next session of this project logs its own skip lines (LOCA-82's
			// reclaim note, LOCA-84's replacement-spawn note).
			if w.stGet(sf, "zombie_skip_noted", "0") == "1" {
				w.stSet(sf, "zombie_skip_noted", "0")
			}
			if w.stGet(sf, "spawn_skip_noted", "0") == "1" {
				w.stSet(sf, "spawn_skip_noted", "0")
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
				// LOCA-118 (2026-12-17): bound the exponential BEFORE it
				// overflows. The 64-bit product wrapped negative past ~streak
				// 56 and the >max clamp cannot catch a negative, so
				// backoff_until landed in the PAST and the no-op protection
				// disabled itself exactly when it mattered most (zasmeni
				// carried noop_streak=61; the 2026-10-28 pass logged
				// "backoff -5764607523034234880s"). Bound the doublings at
				// SpawnBackoffMax — above that point the clamp makes every
				// further streak equivalent anyway. Mirror:
				// watchers/task-rotation/watch.sh (same loop, same values, so
				// the parity harnesses stay byte-for-byte).
				backoff := w.cfg.SpawnCooldown
				bexp := ns - 1
				// The 62 cap only ever binds for the degenerate cooldown<=0
				// shapes (where the doubling bound never triggers); for any
				// real cooldown the loop stops after at most
				// log2(max/cooldown)+1 doublings.
				if bexp > 62 {
					bexp = 62
				}
				for bexp > 0 && backoff <= w.cfg.SpawnBackoffMax/2 {
					backoff *= 2
					bexp--
				}
				if bexp > 0 {
					backoff = w.cfg.SpawnBackoffMax
				}
				if backoff > w.cfg.SpawnBackoffMax {
					backoff = w.cfg.SpawnBackoffMax
				}
				w.stSet(sf, "noop_streak", strconv.Itoa(ns))
				w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(backoff), 10))
				// LOCA-116 (option 1, operator decision 2026-12-16): tag every
				// backoff flavor. The maintenance gate's condition 2 closes
				// ONLY on a backoff that is NOT a tagged waiting state —
				// "noop" and "board-empty" are waits (idle, not product
				// work); an untagged or unknown kind fails safe busy there.
				// Mirror: watchers/maintenance/maintenance.sh box_idle().
				w.stSet(sf, "backoff_kind", "noop")
				// The SUSPECT note rides the no-op line: a fast done-marker
				// streak means the last "queue exhausted" verdict was probably
				// a mis-read board, not a genuinely empty one.
				suspectNote := ""
				fdsRaw := w.stGet(sf, "fast_done_streak", "0")
				if isNonNegInt(fdsRaw) {
					if fdsNow, err := strconv.Atoi(fdsRaw); err == nil && fdsNow > 0 {
						suspectNote = fmt.Sprintf(" — last verdict was a SUSPECT fast done-marker (fast_done_streak=%d): suspect a mis-read board, not an empty queue", fdsNow)
					}
				}
				w.log(base, fmt.Sprintf("spawned session was a no-op (life=%ds) — backoff %ds (streak=%d)%s", life, backoff, ns, suspectNote))
			} else {
				if ns0, err := strconv.Atoi(noopStreak); err == nil && ns0 > 0 {
					w.log(base, "progress detected — backoff cleared")
				}
				w.stSet(sf, "noop_streak", "0")
				w.stSet(sf, "backoff_until", "0")
				w.stSet(sf, "backoff_kind", "") // LOCA-116: the tag dies with the backoff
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

		// LOCA-84 (2026-12-15): the spawn-side sibling of LOCA-82's "cannot
		// judge is not EXITED" (see the reclaim skip above). The same
		// absence-of-evidence EXITED must not read as "no live session" here
		// either. What a replacement spawn (CONTINUE/PULL) actually yields
		// against a session that IS alive: the wrapper's live-session
		// pre-check (tmux has-session — direct evidence, adapter-independent)
		// attaches and reports, exiting 0 — so doSpawn records a FALSE spawn
		// success every cooldown period (spawned_at/last_spawn_at + a "spawn
		// rc=0" log line), and in interactive mode types the prompt into the
		// live pane. Cannot judge → skip the replacement with one honest log
		// line (the LOCA-67/LOCA-82 degradation pattern), noted once per
		// session episode so a fast poll does not spam watch.log. NONE (tmux
		// has-session: direct evidence of death) still spawns. The trade is
		// honest and operator-visible: a genuinely dead but lingering
		// session under a degraded adapter has no automatic recovery — the
		// log line says why, and the operator kills it.
		// LOCA-222: the judgment is the SESSION's agent (the marker pin when
		// one exists, else the global selection — today's behavior), so a
		// selection switch cannot make a live session look unjudgeable.
		judged := w.sessionAgent(proj)
		if st == "EXITED" && judged.ProcRe == nil {
			if w.dry != 1 && w.stGet(sf, "spawn_skip_noted", "0") != "1" {
				w.log(base, fmt.Sprintf("replacement spawn skipped for %s — agent %q declares no proc-pattern; liveness cannot be judged, leaving the session alone", sess, judged.Binary))
				w.stSet(sf, "spawn_skip_noted", "1")
			}
			nextAction = "replacement spawn skipped — no proc-pattern, liveness cannot be judged"
		} else if hPresent == 1 {
			if spawnOK == 1 && gateOK == 1 {
				w.doSpawn(proj, "continue", sf, w.cfg.PromptContinueFile, hHash, true)
				nextAction = fmt.Sprintf("spawned CONTINUE (handoff=%s)", hash8(hHash))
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
				// LOCA-108: preempt frees an ENGINE slot — under harness there
				// is no engine slot to free (the gate never closes on it); a
				// pending spawn here is cooldown/backoff, not a full box.
				if w.cfg.Preempt == 1 && isTop == 1 && w.freeSlot == 0 && w.engine.instance != instanceHarness {
					w.preemptCheck(proj)
				}
			}
		} else if gateOK == 1 && spawnOK == 1 {
			// LOCA-176 (2026-12-20): a scanned dir with NO board mapping can
			// never do board-driven work — a spawned worker would have no
			// board to adopt from (the pmaports 47-spawns-in-24h waste LOCA-174
			// surfaced). Skip with one honest log line, noted once per mapping
			// episode (the LOCA-84 pattern) so a fast poll does not spam
			// watch.log. Fail-open stays for the other unknowns (unmappedSkip).
			if w.unmappedSkip(proj) {
				if w.dry != 1 && w.stGet(sf, "unmapped_skip_noted", "0") != "1" {
					w.log(base, fmt.Sprintf("PULL SKIPPED (no board mapping) — %s is not in WATCH_BOARD_MAP; no session spawned", proj))
					w.stSet(sf, "unmapped_skip_noted", "1")
				}
				nextAction = "no board mapping — PULL skipped (add to WATCH_BOARD_MAP to enable)"
			} else {
				if w.stGet(sf, "unmapped_skip_noted", "0") == "1" {
					w.stSet(sf, "unmapped_skip_noted", "0") // the mapping appeared — the episode is over
				}
				// REST board pre-check: no LLM session unless the API says the
				// active sprint has work.
				bv, brc := w.boardWork(proj)
				if brc == 1 {
					w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(w.cfg.BoardEmptyCooldown), 10))
					w.stSet(sf, "backoff_kind", "board-empty") // LOCA-116: a recheck wait, not a queued spawn
					nextAction = fmt.Sprintf("board empty (REST %s) — PULL skipped, recheck %ds",
						strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown)
					w.log(base, fmt.Sprintf("PULL SKIPPED (REST board check: %s) — no session spawned", strings.TrimPrefix(bv, "empty:")))
					// LOCA-124: queue.exhausted — nothing workable to pull.
					w.notifyEv("queue.exhausted", base, "", "board empty — nothing to pull",
						fmt.Sprintf("REST board check: %s — no workable task in the active sprints; recheck in %ds", strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown))
				} else if brc == 2 {
					w.log(base, fmt.Sprintf("PULL: REST board check unavailable (%s) — spawning unverified", strings.TrimPrefix(bv, "unknown:")))
					w.doSpawn(proj, "pull", sf, w.cfg.PromptPullFile, hHash, false)
					nextAction = fmt.Sprintf("spawned PULL unverified (%s)", w.loadNote())
				} else {
					w.doSpawn(proj, "pull", sf, w.cfg.PromptPullFile, hHash, false)
					nextAction = fmt.Sprintf("spawned PULL (REST %s, %s)", bv, w.loadNote())
				}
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
				// gateWhy carries the ACTUAL gate cause — a slot reason
				// (byte-identical to the old hardcoded string) or, since
				// LOCA-40, the tools-config refusal.
				why = gateWhy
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
		// Dry runs mirror the state so stages advance (the oracle sets
		// gentle_at in BOTH branches); only the live branch touches tmux and
		// logs — the oracle's DRY branch has no log call.
		if w.dry != 1 {
			w.tmuxSendC_c(sess)
			w.log(filepath.Base(proj), fmt.Sprintf("gentle stop: C-c sent to %s (handoff=%s)", sess, hash8(hHash)))
		}
		w.stSet(sf, "gentle_at", strconv.FormatInt(now, 10))
		if w.dry == 1 {
			return fmt.Sprintf("would C-c %s (hard kill after %ds grace)", sess, w.cfg.RotateGrace)
		}
		return "C-c sent — waiting for exit"
	}
	ga, _ := strconv.ParseInt(gentleAt, 10, 64)
	if now-ga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit (grace %ds)", int64(w.cfg.RotateGrace)-(now-ga))
	}
	// The oracle's DRY branch assigns NEXT_ACTION="would kill …" here, but the
	// gate_ok block below always overwrites it — a dead assignment, not ported.
	if w.dry != 1 {
		w.tmuxKillSession(sess)
		w.log(filepath.Base(proj), fmt.Sprintf("killed %s (handoff left: %s)", sess, hash8(hHash)))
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
		w.doSpawn(proj, "rotate", sf, w.cfg.PromptContinueFile, hHash, true)
		return "rotated → CONTINUE"
	}
	return "rotated (killed) — CONTINUE pending (" + gateWhy + ")"
}

// doneRotation mirrors the done-trigger branch incl. the fast-done guard
// (watch.sh 1990–2082). Returns (nextAction, fdNote).
func (w *watcher) doneRotation(proj, sf, sess, doneHash string, doneMtime int64, attached int, doneRotatedAt, doneGentleAt, donePath string, now int64, gateOK int, gateWhy, hHash string) (string, string) {
	base := filepath.Base(proj)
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
		// As in the handoff rotation: state mirrors in both modes, tmux and
		// logs only in the live branch.
		if w.dry != 1 {
			w.tmuxSendC_c(sess)
			w.log(base, fmt.Sprintf("gentle stop: C-c sent to %s (done marker=%s)", sess, hash8(doneHash)))
		}
		w.stSet(sf, "done_gentle_at", strconv.FormatInt(now, 10))
		if w.dry == 1 {
			return fmt.Sprintf("would C-c %s (hard kill after %ds grace) [done]", sess, w.cfg.RotateGrace), fdNote
		}
		return "C-c sent [done] — waiting for exit", fdNote
	}
	dga, _ := strconv.ParseInt(doneGentleAt, 10, 64)
	if now-dga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit [done] (grace %ds)", int64(w.cfg.RotateGrace)-(now-dga)), fdNote
	}
	if w.dry != 1 {
		w.tmuxKillSession(sess)
		w.log(base, fmt.Sprintf("killed %s (done marker: %s)", sess, hash8(doneHash)))
	}
	w.stSet(sf, "consumed_done_hash", doneHash)
	w.stSet(sf, "done_rotated_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "done_gentle_at", "0")
	// a done marker means a task COMPLETED — the next task starts clean.
	w.stSet(sf, "autopark_streak", "0")
	// LOCA-124: task.done — the marker names the task that finished. Read
	// BEFORE the sim-state removal below so the marker is intact in both
	// modes; notifyEv drops dry/quiet runs on its own.
	mTask, mReason := notifyMarkerFields(donePath)
	doneDetail := fmt.Sprintf("done marker %s consumed — session rotated for the next pull", hash8(doneHash))
	if mReason != "" {
		doneDetail += " (marker reason: " + mReason + ")"
	}
	w.notifyEv("task.done", base, mTask, "task completed", doneDetail)
	if w.simState == 1 && donePath != "" {
		os.Remove(donePath)
	}
	if gateOK == 1 {
		// LOCA-176: the marker is consumed and the session rotated either way
		// (that part is the session lifecycle) — only the follow-up PULL is
		// skipped for an unmapped dir: a respawn there could never do board
		// work (the pmaports waste). One honest line; this path fires once per
		// done marker, so no episode note is needed.
		if w.unmappedSkip(proj) {
			w.log(base, "done marker consumed; PULL SKIPPED (no board mapping) — no session spawned")
			return "done marker consumed — PULL skipped (no board mapping)", fdNote
		}
		bv, brc := w.boardWork(proj)
		if brc == 1 {
			w.stSet(sf, "backoff_until", strconv.FormatInt(now+int64(w.cfg.BoardEmptyCooldown), 10))
			w.stSet(sf, "backoff_kind", "board-empty") // LOCA-116: a recheck wait, not a queued spawn
			w.log(base, fmt.Sprintf("done marker consumed; PULL deferred (REST board check: %s)", strings.TrimPrefix(bv, "empty:")))
			// LOCA-124: queue.exhausted — the board has nothing next for this
			// project (the completed task's mTask rides along as the task field).
			w.notifyEv("queue.exhausted", base, mTask, "board empty after task completion",
				fmt.Sprintf("REST board check: %s — no workable task to pull; PULL deferred %ds", strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown))
			return fmt.Sprintf("done marker consumed — board empty (REST %s), PULL deferred %ds",
				strings.TrimPrefix(bv, "empty:"), w.cfg.BoardEmptyCooldown), fdNote
		}
		if brc == 2 {
			w.log(base, fmt.Sprintf("done-pull: REST board check unavailable (%s) — spawning unverified", strings.TrimPrefix(bv, "unknown:")))
		}
		w.doSpawn(proj, "done-pull", sf, w.cfg.PromptPullFile, hHash, true)
		return "done marker consumed → PULL (" + bv + ")", fdNote
	}
	return "done marker consumed — PULL pending (" + gateWhy + ")", fdNote
}

// mcpRotation mirrors the mcp-stale rotation branch (watch.sh 2083–2119).
func (w *watcher) mcpRotation(proj, sf, sess, mcpHash string, attached int, mcpRotatedAt, mcpGentleAt, mcpPath string, now int64, gateOK int, gateWhy, hHash string) string {
	base := filepath.Base(proj)
	if attached == 1 && w.cfg.AllowAttached == 0 {
		return "mcp-stale but session attached — skipped (human at the wheel)"
	}
	mra, _ := strconv.ParseInt(mcpRotatedAt, 10, 64)
	if now-mra < int64(w.cfg.RotateCooldown) {
		return fmt.Sprintf("mcp rotate pending (cooldown %ds)", w.cfg.RotateCooldown)
	}
	if mcpGentleAt == "0" {
		if w.dry != 1 {
			w.tmuxSendC_c(sess)
			w.log(base, fmt.Sprintf("gentle stop: C-c sent to %s (mcp stale)", sess))
		}
		w.stSet(sf, "mcp_gentle_at", strconv.FormatInt(now, 10))
		if w.dry == 1 {
			return fmt.Sprintf("would C-c %s (hard kill after %ds grace) [mcp]", sess, w.cfg.RotateGrace)
		}
		return "C-c sent [mcp] — waiting for exit"
	}
	mga, _ := strconv.ParseInt(mcpGentleAt, 10, 64)
	if now-mga < int64(w.cfg.RotateGrace) {
		return fmt.Sprintf("waiting for exit [mcp] (grace %ds)", int64(w.cfg.RotateGrace)-(now-mga))
	}
	if w.dry != 1 {
		w.tmuxKillSession(sess)
		w.log(base, fmt.Sprintf("killed %s (mcp stale: %s)", sess, hash8(mcpHash)))
	}
	w.stSet(sf, "consumed_mcp_hash", mcpHash)
	w.stSet(sf, "mcp_rotated_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "mcp_gentle_at", "0")
	if w.simState == 1 && mcpPath != "" {
		os.Remove(mcpPath)
	}
	if gateOK == 1 {
		w.doSpawn(proj, "mcp-reconnect", sf, w.cfg.PromptContinueFile, hHash, true)
		return "mcp marker consumed → CONTINUE (reconnect)"
	}
	return "mcp marker consumed — CONTINUE pending (" + gateWhy + ")"
}

// noTriggerBranch mirrors the stall backstop + "running" fallback
// (watch.sh 2120–2165).
func (w *watcher) noTriggerBranch(proj, sf, sess, external string, attached int, startedN int64, gentleAt, doneGentleAt, mcpGentleAt string, now int64, gateOK int, gateWhy, hHash string) string {
	stallTrigger := 0
	if attached == 0 && external == "0" && startedN > 0 && now-startedN > int64(w.cfg.StallMin)*60 &&
		gentleAt == "0" && doneGentleAt == "0" && mcpGentleAt == "0" {
		convBase := w.stGet(sf, "conv_baseline", "")
		if !w.convDirFresh(proj, convBase) {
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
		w.tmuxKillSession(sess)
		w.log(filepath.Base(proj), fmt.Sprintf("reclaimed stalled session %s (RUNNING, no markers, no conversation activity for >%dm)", sess, w.cfg.StallMin))
		// LOCA-124: the detection (session.stalled, warn) and the action
		// (session.reclaimed, info) are the stream's two facts about one kill.
		w.notifyEv("session.stalled", filepath.Base(proj), "", "stalled session detected",
			fmt.Sprintf("%s: no markers, no conversation activity for >%dm", sess, w.cfg.StallMin))
		w.notifyEv("session.reclaimed", filepath.Base(proj), "", "stalled session reclaimed",
			fmt.Sprintf("%s: killed after >%dm of inactivity; PULL respawn follows the gate", sess, w.cfg.StallMin))
		w.stSet(sf, "rotated_at", strconv.FormatInt(now, 10))
		if gateOK == 1 {
			// LOCA-176: as in the stuck guard — the reclaim stands, but an
			// unmapped dir gets no PULL respawn (it could never do board work;
			// reclaim→respawn→stall is the waste loop itself).
			if w.unmappedSkip(proj) {
				w.log(filepath.Base(proj), "PULL respawn SKIPPED (no board mapping) — session reclaimed, nothing to respawn into")
				return "reclaimed stalled session — PULL skipped (no board mapping)"
			}
			w.doSpawn(proj, "stall-reclaim", sf, w.cfg.PromptPullFile, hHash, true)
			return "reclaimed stalled session → respawn PULL"
		}
		return fmt.Sprintf("reclaimed stalled session — PULL pending (%s)", gateWhy)
	}
	if external == "1" {
		return "running (external/manual session) — watcher never rotates it; waits for it to finish"
	}
	return "running — no fresh/unconsumed handoff/done/mcp marker"
}

// gitLogSince mirrors `git -C "$proj" log --since="@EPOCH" --oneline | head -n1`.
func (w *watcher) gitLogSince(proj string, since int64) string {
	out, ok := boundedOutput(probeExecTimeout, "git", "-C", proj, "log", "--since=@"+strconv.FormatInt(since, 10), "--oneline")
	if !ok {
		return ""
	}
	s := strings.TrimSpace(out)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// ---------------------------------------------------------------------------
// one_pass + print_status (watch.sh 2279–2335)
// ---------------------------------------------------------------------------

func (w *watcher) onePass() {
	// LOCA-65: re-resolve the agent adapter at the top of every pass, so an
	// agents.json or agents-tree change lands without a restart. Observation
	// side: a broken config or a refusal warns once on stderr and falls back
	// to the compiled-in claude-code defaults — the watcher keeps observing,
	// it never dies. (The custom-watcher engine — cwCheckDue/cwRun — is a
	// short-lived process per timer tick, so its lazy currentAgent() resolve
	// is always fresh; no refresh needed there.)
	refreshAgent()
	w.updateIdleRun()
	// LOCA-124: the engine-health transition tracker — engine.down/up fire
	// only on flips between known states (a first pass records the baseline
	// silently). Guarded like every other emission: quiet (--status) and dry
	// passes touch no stream file, and the emitter drops its own errors.
	if w.quiet == 0 && w.dry != 1 {
		notifyEngine(w.cfg, w.vllmUp == 1)
	}
	w.computeSessCap()
	// LOCA-40: resolve the categorized tools config once per pass — the
	// refusal (if any) gates every NEW spawn below. A missing tools.json
	// reads as inactive and changes nothing (backward compatibility).
	// LOCA-224: the per-project memo dies with the pass — every path
	// re-resolves, so a selection switch mid-rotation can never gate a
	// later project under a stale verdict.
	w.tools = toolsScan(agentMcpServersFile(currentAgent()), w.cfg.PromptDir)
	w.toolsMemo = nil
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
		// LOCA-27 opt-in gate: only registered folders are managed — a marker
		// (or a tmux-adopted session) for an unregistered project is invisible.
		if !w.isRegistered(proj) {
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
	// LOCA-190: context-aware scans — keep every watched project's context
	// digest fresh BEFORE the decision pass, so a worker spawned by this
	// pass finds a current digest at startup (docs/
	// PLAN-context-aware-scans.md §3.3). TTL-gated inside
	// refreshContextDigest, silent and best-effort by contract: no watch.log
	// lines, no failure propagation. Gated like every other state-writing
	// action — quiet (--status) and dry passes write nothing.
	if w.quiet == 0 && w.dry != 1 {
		for _, line := range w.ordered {
			w.refreshContextDigest(line.proj, time.Now())
		}
	}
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
	// LOCA-74: the engine tail (endpoint field + bracket) is rendered by
	// statusEngineParts — shared with the daemon's startup line; the
	// override/default paths stay byte-identical to the pre-LOCA-74 header.
	// LOCA-108: under harness there is no engine URL to name — the vllm=
	// field drops out and epField carries "instance=harness" instead; the
	// endpoint-mode bytes stay untouched (the parity contract).
	epField, bracket := w.statusEngineParts()
	engineField := fmt.Sprintf("vllm=%s ", w.engine.url)
	if w.engine.instance == instanceHarness {
		engineField = ""
	}
	fmt.Printf("agenty watch — %s (live=%d idle_run=%d/%d top_idle=%d %smode=%s cap=%d%s%s)\n",
		time.Now().Format("2006-01-02 15:04:05"), live, w.idleRun, w.cfg.IdleSamples,
		w.cfg.TopIdleSamples, engineField, mode, w.sessCap, epField, bracket)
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
		sessField := w.dSess[p]
		// LOCA-222: a config-driven spawn pins its agent in the marker; show
		// the recorded identity so "under which agent is this session judged"
		// is auditable from the table itself. Legacy/unpinned rows render
		// exactly as before (the parity fixtures' shape).
		if sessField != "" && sessField != "-" {
			if m := w.markerForProject(p); m != "" {
				if id := markerField(m, "agent"); id != "" {
					sessField += " [agent=" + id + "]"
				}
			}
		}
		fmt.Printf("%-14s %-5s %-9s %-24s %-36s %s\n",
			filepath.Base(p), pr, w.dState[p], sessField, w.dHandoff[p], w.dNext[p])
	}
	if len(w.dState) == 0 {
		fmt.Printf("(no projects discovered — scanning: %s)\n", w.cfg.ScanDirs)
	}
	// LOCA-248: the discreet nudge — one dim line under the status table
	// when the self-audit store holds unseen findings. Read-only by
	// construction: an absent store (every parity fixture's) renders
	// nothing, so the byte-parity contract with the oracle holds.
	if hint := auditHintLine(w.cfg); hint != "" {
		fmt.Println(hint)
	}
	// LOCA-257: the unhealthy-MCP-server carrier — one dim line under the
	// table when the audit store holds open (new/seen) mcp-area findings,
	// the servers named. Same read-only, absent-store-renders-nothing
	// discipline as the nudge above, so the parity contract holds.
	if line := mcpHealthStatusLine(w.cfg); line != "" {
		fmt.Println(line)
	}
}
