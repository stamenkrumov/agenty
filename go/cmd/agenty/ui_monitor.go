package main

// LOCA-88 — the monitoring API: the read-only routes the operational screens
// render from (docs/PLAN-web-ui.md §4; doop frames 24/25/26 on canvas
// MgQy45lKWS).
//
// Five routes, every one auth'd through the ui's requireAuth:
//
//	GET /api/ui/sessions        — the decision table's full per-project
//	                               picture (markers, counters, engine,
//	                               watcher, adapter) the Sessions screen and
//	                               the Dashboard render from
//	GET /api/ui/trace/<project> — the project's decision history from
//	                               watch.log, newest first
//	GET /api/ui/queue           — the read-only board view: the newest
//	                               sprint with work, its workable lanes and
//	                               their non-Epic tasks (boardWork's walk);
//	                               a board outage DEGRADES the card (200 +
//	                               reason), never the screen
//	GET /api/ui/log?lines=N     — the watch.log tail; follow=1 is echoed so
//	                               the screen can poll it
//	GET /api/ui/pane/<project>  — the session's pane tail via capture-pane;
//	                               READ-ONLY by contract: it never sends
//	                               keystrokes, attached or not
//
// The probe-carrying routes (sessions, queue, pane) run the watcher's own
// discovery and probes, so they serialize under the panel's status mutex
// exactly like /api/status does (LOCA-31's discipline: a refresh storm must
// not fan out parallel probe bursts). The pure file reads (trace, log) take
// no lock — there is nothing to serialize.
//
// <project> in a path is the project's BASE name, not its full path: a full
// path in a path segment would need %2F encoding that browsers and proxies
// mangle, and the base is what the decision table, watch.log and the screens
// all key on. The handler resolves base → registered project through the
// watcher's own discovery, so an unregistered base is a clean 404.
//
// LOCA-131 adds the session chat routes (transcript GET, message GET/POST)
// in the sibling ui_message.go — same mux, same auth, same base-name rule.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// GET /api/ui/sessions
// ---------------------------------------------------------------------------

func (s *uiServer) handleUiSessions(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	// A panicking probe must not take the server down (the panel's precedent).
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("sessions pass failed: %v", rec))
		}
	}()
	cfg := loadCfg()
	wt := newWatcher(cfg)
	// The --status sequence, verbatim (buildStatusDoc): read-only, no
	// spawning; the same pass the decision table and watch.log come from.
	wt.quiet = 1
	wt.dry = 1
	wt.simState = 0
	wt.resolveEngine()
	wt.onePass()

	now := nowEpoch()
	startedBlock := func(marker string) map[string]any {
		e, _ := strconv.ParseInt(markerStartedEpoch(marker), 10, 64)
		if e <= 0 {
			return map[string]any{"epoch": 0}
		}
		return map[string]any{"epoch": e, "at": time.Unix(e, 0).Format(time.RFC3339)}
	}
	markerBlock := func(present int, hash string, mtime int64, stable, fresh int) map[string]any {
		m := map[string]any{
			"present": present == 1,
			"stable":  stable == 1,
			"fresh":   fresh == 1,
		}
		if present == 1 {
			m["hash"] = hash8(hash)
			m["age_min"] = (now - mtime) / 60
		}
		return m
	}
	// stable = the marker's hash equals the pass's remembered one; fresh =
	// written AFTER the session started (a handoff written this session, not
	// a leftover from the last one).
	same := func(hash, prev string) int {
		if hash != "" && hash == prev {
			return 1
		}
		return 0
	}
	isFresh := func(present int, mtime, startedN int64) int {
		if present == 1 && startedN > 0 && mtime > startedN {
			return 1
		}
		return 0
	}

	projects := []map[string]any{}
	for _, line := range wt.ordered {
		proj := line.proj
		if _, ok := wt.dState[proj]; !ok {
			continue // discovered but not decided — the table skips it too
		}
		sf := wt.stateFileFor(proj)
		_, sfErr := os.Stat(sf)
		marker := wt.markerForProject(proj)
		startedN, _ := strconv.ParseInt(markerStartedEpoch(marker), 10, 64)

		hPresent, hHash, hMtime, hPath := wt.handoffInfo(proj)
		dPresent, dHash, dMtime, dPath := wt.doneInfo(proj)
		mPresent, mHash, mMtime, mPath := wt.mcpStaleInfo(proj)

		pj := map[string]any{
			"project":   proj,
			"base":      filepath.Base(proj),
			"prio":      orUnknown(wt.scanPrio[proj]),
			"state":     wt.dState[proj],
			"session":   wt.dSess[proj],
			"attached":  wt.scanAttached[proj] == "1",
			"external":  wt.scanExt[proj] == "1",
			"paused":    false,
			"started":   startedBlock(marker),
			"handoff":   markerBlock(hPresent, hHash, hMtime, same(hHash, wt.stGet(sf, "prev_handoff_hash", "")), isFresh(hPresent, hMtime, startedN)),
			"done":      markerBlock(dPresent, dHash, dMtime, same(dHash, wt.stGet(sf, "prev_done_hash", "")), isFresh(dPresent, dMtime, startedN)),
			"mcp_stale": markerBlock(mPresent, mHash, mMtime, same(mHash, wt.stGet(sf, "prev_mcp_hash", "")), isFresh(mPresent, mMtime, startedN)),
			"counters": map[string]any{
				"noop_streak":   uiInt(wt.stGet(sf, "noop_streak", "0")),
				"backoff_until": uiInt(wt.stGet(sf, "backoff_until", "0")),
				"last_spawn_at": uiInt(wt.stGet(sf, "last_spawn_at", "0")),
				"spawned_at":    uiInt(wt.stGet(sf, "spawned_at", "0")),
				"rotated_at":    uiInt(wt.stGet(sf, "rotated_at", "0")),
				"gentle_at":     uiInt(wt.stGet(sf, "gentle_at", "0")),
			},
			"state_file": map[string]any{"path": sf, "exists": sfErr == nil},
			"next":       wt.dNext[proj],
		}
		if hPresent == 1 && hPath != "" {
			pj["handoff"].(map[string]any)["file"] = hPath
		}
		if dPresent == 1 && dPath != "" {
			pj["done"].(map[string]any)["file"] = dPath
		}
		if mPresent == 1 && mPath != "" {
			pj["mcp_stale"].(map[string]any)["file"] = mPath
		}
		if pm := wt.markerPath(proj, "watch-pause"); pm != "" {
			pj["paused"] = true
			if st, err := os.Stat(pm); err == nil {
				pj["paused_since"] = st.ModTime().Format(time.RFC3339)
			}
		}
		projects = append(projects, pj)
	}

	// Engine: the pass's own probe answers, as the status header shows them.
	// busy stays null when the engine has no metrics to read — an honest
	// unknown, never an invented 0.
	var busy any
	if wt.engine.metrics != "" {
		busy = wt.vllmBusy
	}
	engine := map[string]any{
		"url":              wt.engine.url,
		"up":               wt.vllmUp == 1,
		"busy":             busy,
		"kv_max":           wt.vllmMaxConc,
		"kv_seqs":          wt.vllmMaxSeqs,
		"cap":              wt.sessCap,
		"free_slot":        wt.freeSlot,
		"idle_run":         wt.idleRun,
		"idle_samples":     cfg.IdleSamples,
		"top_idle_samples": cfg.TopIdleSamples,
		"endpoint_id":      wt.engine.id,
		"endpoint":         wt.engine.name,
		"flavor":           wt.engine.flavor,
		"probe":            wt.engine.probe,
	}

	// The adapter the sessions spawn under (the watcher's own resolution).
	adapter := map[string]any{}
	if a := currentAgent(); a != nil {
		adapter = map[string]any{"id": a.ID, "display_name": a.DisplayName, "binary": a.Binary}
	}

	scanDirs := strings.Fields(cfg.ScanDirs)
	if scanDirs == nil {
		scanDirs = []string{}
	}
	// LOCA-94: live, lock and daemon_started_at are the Watcher & daemon
	// screen's daemon facts — a config read and a log read, no new probe on
	// this route (the pass's own answers above stay the only probe cost).
	watcher := map[string]any{
		"mode":              orDefault(cfg.NewSessionMode, "interactive"),
		"poll":              cfg.Poll,
		"rotate_cooldown":   cfg.RotateCooldown,
		"spawn_cooldown":    cfg.SpawnCooldown,
		"stuck_min":         cfg.StuckMin,
		"stall_min":         cfg.StallMin,
		"scan_dirs":         scanDirs,
		"live":              cfg.DryRun != 1,
		"lock":              filepath.Base(cfg.LockFile),
		"daemon_started_at": uiDaemonStartedAt(cfg.LogFile),
	}

	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"projects": projects,
		"engine":   engine,
		"watcher":  watcher,
		"adapter":  adapter,
	})
}

// ---------------------------------------------------------------------------
// GET /api/ui/trace/<project>
// ---------------------------------------------------------------------------

func (s *uiServer) handleUiTrace(w http.ResponseWriter, r *http.Request) {
	base := r.PathValue("project")
	cfg := loadCfg()
	n := uiClampInt(r, "lines", 50, 1, 500)
	entries := uiTraceEntries(cfg.LogFile, base, n)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":      true,
		"project": base,
		"path":    cfg.LogFile,
		"entries": entries,
		"count":   len(entries),
	})
}

// uiTraceEntries reads the watcher log's decision lines for ONE project —
// the "[time] [base] msg" shape log() writes — newest first, capped at n.
// A pure file read: no watcher, no lock, no probes. The tag match is
// bracket-closed, so a base that prefixes another base cannot leak lines.
func uiTraceEntries(logPath, base string, n int) []map[string]any {
	out := []map[string]any{}
	b := uiReadTail(logPath, 256*1024)
	if b == "" {
		return out
	}
	tag := "[" + base + "]"
	for _, line := range strings.Split(b, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 2 || line[0] != '[' {
			continue
		}
		rest := line[1:]
		tb := strings.Index(rest, "]")
		if tb < 0 {
			continue
		}
		tstamp := rest[:tb]
		rest = strings.TrimPrefix(rest[tb+1:], " ")
		if !strings.HasPrefix(rest, tag) {
			continue
		}
		msg := strings.TrimPrefix(rest[len(tag):], " ")
		out = append(out, map[string]any{"time": tstamp, "msg": msg})
	}
	// The log is chronological; the screen shows newest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// uiReadTail reads at most maxBytes from the END of a file — watch.log grows
// without bound and the trace only ever needs its recent tail. A first,
// possibly-partial line is dropped so no half line is ever parsed.
func uiReadTail(path string, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	start := int64(0)
	if st.Size() > maxBytes {
		start = st.Size() - maxBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	if start > 0 {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	return string(b)
}

// uiDaemonStartedAt returns the start of the CURRENT daemon generation: the
// timestamp of the last "watcher started" line in watch.log — the line
// runDaemon writes at startup — rendered RFC3339, or "" when the tail holds
// none. The Watcher & daemon screen's uptime is the daemon's own answer,
// never an invented clock; a generation whose start has rotated out of the
// tail simply shows "—".
func uiDaemonStartedAt(logPath string) string {
	b := uiReadTail(logPath, 1024*1024)
	last := ""
	for _, line := range strings.Split(b, "\n") {
		if !strings.Contains(line, "watcher started") {
			continue
		}
		// The log stamp leads every line: "[YYYY-MM-DD HH:MM:SS] [tag] msg".
		if len(line) > 1 && line[0] == '[' {
			if i := strings.Index(line[1:], "]"); i > 0 {
				last = line[1 : 1+i]
			}
		}
	}
	if last == "" {
		return ""
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", last, time.Local); err == nil {
		return t.Format(time.RFC3339)
	}
	return ""
}

// ---------------------------------------------------------------------------
// GET /api/ui/queue
// ---------------------------------------------------------------------------

func (s *uiServer) handleUiQueue(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("queue build failed: %v", rec))
		}
	}()
	cfg := loadCfg()
	wt := newWatcher(cfg)
	doc := map[string]any{"ok": true}
	// Every refusal degrades the card (200 + reason), never the screen —
	// the acceptance rule for a board outage (plan §4, §9).
	degrade := func(reason string) {
		doc["degraded"] = true
		doc["reason"] = reason
		jsonOut(w, http.StatusOK, doc)
	}

	// boardWork's guard chain, verbatim (board.go): the same reasons, in
	// the same order, so the card says what the daemon's own pull would say.
	if cfg.BoardREST != 1 {
		degrade("board-rest-disabled")
		return
	}
	if _, err := os.Stat(cfg.BoardMap); err != nil {
		degrade("no-map-file")
		return
	}
	proj := ""
	pid := ""
	for _, p := range uiDiscoverProjects(wt) {
		if id := wt.boardMapPID(p); id != "" {
			proj, pid = p, id
			break
		}
	}
	if proj == "" {
		degrade("unmapped")
		return
	}
	doc["project"] = proj
	doc["board_project"] = pid
	if _, ok := wt.boardAPIURL(); !ok {
		degrade("no-api-url")
		return
	}

	body, err := wt.pacaAPI("/api/v1/projects/" + pid + "/sprints")
	if err != nil {
		degrade("sprints-http")
		return
	}
	sr, ok := decodeBoard(body)
	if !ok {
		degrade("sprints-shape")
		return
	}
	// boardWork's walk: non-completed sprints, newest created_at first.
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
	if len(sps) == 0 {
		doc["empty"] = true
		doc["reason"] = "no-active-sprint"
		jsonOut(w, http.StatusOK, doc)
		return
	}

	body, err = wt.pacaAPI("/api/v1/projects/" + pid + "/task-statuses")
	if err != nil {
		degrade("statuses-http")
		return
	}
	tr, ok := decodeBoard(body)
	if !ok {
		degrade("statuses-shape")
		return
	}
	// boardWork's workable lanes: todo, plus inprogress that is not Blocked.
	var laneIDs []string
	laneNames := map[string]string{}
	for _, it := range tr.Data.Items {
		if it.Category == "todo" ||
			(it.Category == "inprogress" && !strings.Contains(strings.ToLower(it.Name), "blocked")) {
			laneIDs = append(laneIDs, it.ID)
			laneNames[it.ID] = it.Name
		}
	}
	if len(laneIDs) == 0 {
		degrade("no-workable-lanes")
		return
	}
	// The Epic filter, best-effort like boardWork: an unreadable types file
	// means "no Epic filter", never a failed queue.
	epic := ""
	if body, err = wt.pacaAPI("/api/v1/projects/" + pid + "/task-types"); err == nil {
		if tyr, ok := decodeBoard(body); ok {
			for _, it := range tyr.Data.Items {
				if strings.ToLower(it.Name) == "epic" {
					epic = it.ID
					break
				}
			}
		}
	}

	// The queue the daemon pulls from: the FIRST sprint (newest first) with
	// work in a workable lane — boardWork's walk. The winning sprint renders
	// WHOLE (the screen shows the sprint, not just the winning lane), then
	// the walk stops. No sprint with work anywhere: the newest sprint renders
	// with empty lanes and empty=true — the queue IS exhausted, and the card
	// still shows what the sprint looked like.
	type lane struct {
		id, name string
		tasks    []map[string]any
	}
	selected := -1
	bySprint := map[int][]lane{}
	for si, sp := range sps {
		ls := []lane{}
		work := 0
		for _, st := range laneIDs {
			items, why := uiQueueLane(wt, pid, sp.ID, st, epic)
			if why != "" {
				degrade(why)
				return
			}
			ls = append(ls, lane{id: st, name: laneNames[st], tasks: items})
			work += len(items)
		}
		bySprint[si] = ls
		if work > 0 {
			selected = si
			break
		}
	}
	si := selected
	empty := false
	if si < 0 {
		si = 0
		empty = true
	}
	sp := sps[si]
	lanesOut := []map[string]any{}
	total := 0
	for _, l := range bySprint[si] {
		total += len(l.tasks)
		lanesOut = append(lanesOut, map[string]any{"id": l.id, "name": l.name, "tasks": l.tasks})
	}
	doc["sprint"] = map[string]any{"id": sp.ID, "name": sp.Name, "created_at": sp.CreatedAt}
	doc["lanes"] = lanesOut
	doc["total"] = total
	if empty {
		doc["empty"] = true
		doc["reason"] = "queue-exhausted"
	}
	jsonOut(w, http.StatusOK, doc)
}

// uiQueueLane fetches one sprint×lane task list, Epic-filtered — the same
// query boardWork makes. The second return is the degrade reason, "" on
// success (the lane's tasks are never nil: an empty lane renders as []).
func uiQueueLane(w *watcher, pid, sprintID, statusID, epic string) ([]map[string]any, string) {
	body, err := w.pacaAPI("/api/v1/projects/" + pid + "/tasks?sprint_id=" + sprintID +
		"&status_id=" + statusID + "&page_size=100")
	if err != nil {
		return nil, "tasks-http"
	}
	tkr, ok := decodeBoard(body)
	if !ok || tkr.Data.Items == nil {
		return nil, "tasks-shape"
	}
	items := []map[string]any{}
	for _, it := range tkr.Data.Items {
		if epic != "" && it.TaskTypeID == epic {
			continue
		}
		items = append(items, uiBoardTask(it))
	}
	return items, ""
}

// uiBoardTask is the queue card's task row: the fields the screen renders
// (number when the board carries one, title when it differs from the name).
func uiBoardTask(it boardItem) map[string]any {
	t := map[string]any{"id": it.ID, "name": it.Name}
	if it.Title != "" {
		t["title"] = it.Title
	}
	if it.Number != nil {
		t["number"] = *it.Number
	}
	return t
}

// ---------------------------------------------------------------------------
// GET /api/ui/log
// ---------------------------------------------------------------------------

func (s *uiServer) handleUiLog(w http.ResponseWriter, r *http.Request) {
	n := uiClampInt(r, "lines", 50, 1, 500)
	follow := r.URL.Query().Get("follow") == "1"
	cfg := loadCfg()
	// The same tail the status screen's log card shows: chronological, the
	// last n non-empty lines; the screen reverses for display.
	lines := tailLines(cfg.LogFile, n)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   cfg.LogFile,
		"lines":  lines,
		"count":  len(lines),
		"follow": follow,
	})
}

// ---------------------------------------------------------------------------
// GET /api/ui/pane/<project>
// ---------------------------------------------------------------------------

func (s *uiServer) handleUiPane(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("pane read failed: %v", rec))
		}
	}()
	base := r.PathValue("project")
	cfg := loadCfg()
	wt := newWatcher(cfg)
	proj := ""
	for _, p := range uiDiscoverProjects(wt) {
		if filepath.Base(p) == base {
			proj = p
			break
		}
	}
	if proj == "" {
		jsonError(w, http.StatusNotFound, "no registered project named "+base)
		return
	}
	// The session name: the marker's session= field when the session wrote
	// one, else the derived name — sessionState's own precedence.
	sess := ""
	if marker := wt.markerForProject(proj); marker != "" {
		sess = markerField(marker, "session")
	}
	if sess == "" {
		sess = sessionName(proj)
	}
	n := uiClampInt(r, "lines", 40, 1, 200)
	doc := map[string]any{"ok": true, "project": proj, "base": base, "session": sess}
	if !wt.tmuxHasSession(sess) {
		doc["exists"] = false
		doc["lines"] = []string{}
		jsonOut(w, http.StatusOK, doc)
		return
	}
	// READ-ONLY by contract (acceptance 5): capture-pane and nothing else —
	// never send-keys, never a session write, attached or not.
	out, ok := wt.tmux("capture-pane", "-p", "-t", sess)
	if !ok {
		doc["exists"] = false
		doc["lines"] = []string{}
		doc["error"] = "capture-pane failed"
		jsonOut(w, http.StatusOK, doc)
		return
	}
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		lines = append(lines, line)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if lines == nil {
		lines = []string{}
	}
	doc["exists"] = true
	doc["lines"] = lines
	jsonOut(w, http.StatusOK, doc)
}

// ---------------------------------------------------------------------------
// shared helpers
// ---------------------------------------------------------------------------

// uiDiscoverProjects is the watcher's project collection WITHOUT the pass:
// discoverMarkers → the marker's project= field (or its directory) →
// registered → deduped, in scan order (decide.go's onePass collection,
// mirrored). The queue and pane routes need the same project set the
// decision table sees, without the probe burst a full pass runs.
func uiDiscoverProjects(w *watcher) []string {
	var out []string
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
		out = append(out, proj)
	}
	return out
}

// uiInt parses a state-file numeric field; anything unparseable reads as 0
// (state values are operator-visible text, never trusted as numbers).
func uiInt(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// uiClampInt reads a query parameter as an int in [lo, hi], falling back to
// dflt on missing, empty or unparseable values.
func uiClampInt(r *http.Request, key string, dflt, lo, hi int) int {
	v := strings.TrimSpace(r.URL.Query().Get(key))
	if v == "" {
		return dflt
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return dflt
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}
