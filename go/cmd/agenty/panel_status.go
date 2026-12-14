package main

// LOCA-31 — the read-only status surface and the watcher registry ops.
//
// The Overview and Watcher screens need more than the config API exposes:
// live per-project state, engine probes, the pause valve. Everything here
// reuses machinery the watcher itself already proves read-only:
//
//   - GET /api/status runs the exact `agenty watch --status` sequence
//     (loadCfg → newWatcher → QUIET/DRY/SIM_STATE=0 → onePass) in-process
//     and serializes the resulting scan/decision maps as JSON. The
//     go-status-parity harness pins that sequence as non-writing; the
//     panel additionally skips the CLI's state-dir mkdir and prompt temp
//     files, so a status fetch leaves no artifact on disk at all.
//   - pause / resume touch and remove the same .agenty-watch-pause marker
//     `agenty watch --pause/--resume` touches (markerPath keeps the
//     legacy-name fallback for resume), and register appends to
//     WATCH_SCAN_DIRS with setConfValue's line-preserving semantics —
//     the same writer the config API uses, so backups and quoting match.
//
// Security: every mutation is auth + JSON-guarded like the rest of the
// panel, and pause/resume refuse folders that are not registered for
// watching — the marker must never be written to an arbitrary path an
// operator (or a stale form) pasted into the box.

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// GET /api/status
// ---------------------------------------------------------------------------

func (p *panel) handleStatus(w http.ResponseWriter, r *http.Request) {
	// One pass at a time: a refresh storm must not fan out parallel probe
	// bursts (tmux ls, engine /metrics, per-project git log).
	p.statusMu.Lock()
	defer p.statusMu.Unlock()
	// A panicking probe must not take the server down (net/http would
	// recover the connection, but the operator sees a dropped socket).
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("status pass failed: %v", rec))
		}
	}()
	jsonOut(w, http.StatusOK, buildStatusDoc(p))
}

func buildStatusDoc(p *panel) map[string]any {
	cfg := loadCfg()
	w := newWatcher(cfg)
	// The --status sequence, verbatim (main.go): read-only, no state writes.
	w.quiet = 1
	w.dry = 1
	w.simState = 0
	// LOCA-74: the engine contract from the registry's ONE resolve call, as
	// the CLI does — the panel never recomputes resolution. A refusal warns on
	// stderr (quiet only gates the log FILE, not stderr) and falls back.
	w.resolveEngine()
	w.onePass()

	projects := []map[string]any{}
	for _, line := range w.ordered {
		proj := line.proj
		if _, ok := w.dState[proj]; !ok {
			continue // discovered but not decided — the table skips it too
		}
		pj := map[string]any{
			"project":  proj,
			"base":     filepath.Base(proj),
			"prio":     orUnknown(w.scanPrio[proj]),
			"state":    w.dState[proj],
			"session":  w.dSess[proj],
			"handoff":  w.dHandoff[proj],
			"next":     w.dNext[proj],
			"attached": w.scanAttached[proj] == "1",
			"external": w.scanExt[proj] == "1",
			"paused":   false,
		}
		if marker := w.markerPath(proj, "watch-pause"); marker != "" {
			pj["paused"] = true
			if st, err := os.Stat(marker); err == nil {
				pj["paused_since"] = st.ModTime().UTC().Format(time.RFC3339)
			}
		}
		projects = append(projects, pj)
	}

	// Engine: best-effort served-model lookup — never fatal, the probes in
	// the pass already answered up/busy; this only adds the model name.
	// LOCA-74: only a flavor whose profile lists models is asked — a
	// connect-only endpoint has no served list to look up (never invented).
	model := ""
	if w.engine.listsModels {
		if models, err := parseModels(fetchModelsJSON(w.engine.url)); err == nil {
			model = defaultModelID(models)
		}
	}

	// busy is an int only when the engine exposes metrics; JSON null when the
	// resolved flavor declares none — the panel never shows a fabricated zero
	// (LOCA-74's honesty rule, same as the decision lines).
	var busy any
	if w.engine.metrics != "" {
		busy = w.vllmBusy
	}

	host, _ := os.Hostname()
	memKB, memOK := memAvailableKB()
	var mem any
	if memOK {
		mem = memKB
	}
	doc := map[string]any{
		"ok":       true,
		"projects": projects,
		"engine": map[string]any{
			"url":     w.engine.url,
			"up":      w.vllmUp == 1,
			"busy":    busy,
			"model":   model,
			"kv_max":  w.vllmMaxConc,
			"kv_seqs": w.vllmMaxSeqs,
			"cap":     w.sessCap,
			// LOCA-74: the engine block names the resolved endpoint — id,
			// flavor and probe label ("" / "" / "" for the override and the
			// unseeded default: today's world, nothing invented).
			"endpoint_id": w.engine.id,
			"flavor":      w.engine.flavor,
			"probe":       w.engine.probeLabel(),
			"free_slot":   w.freeSlot,
		},
		"watcher": map[string]any{
			// live = what the CONFIGURED daemon does (WATCH_DRY_RUN), not
			// this read-only pass — same value the CLI header's live= shows.
			"live":            cfg.DryRun != 1,
			"mode":            orDefault(cfg.NewSessionMode, "interactive"),
			"poll":            cfg.Poll,
			"rotate_cooldown": cfg.RotateCooldown,
			"spawn_cooldown":  cfg.SpawnCooldown,
			"stuck_min":       cfg.StuckMin,
			"stall_min":       cfg.StallMin,
			"preempt":         cfg.Preempt,
			"allow_attached":  cfg.AllowAttached,
			"max_sessions":    cfg.MaxSessions,
			"scan_dirs":       strings.Fields(cfg.ScanDirs),
			"idle_run":        w.idleRun,
		},
		"machine": map[string]any{
			"hostname":         host,
			"mem_available_kb": mem,
			"uptime_s":         procUptimeSeconds(),
		},
		"panel": map[string]any{
			"user":                p.user,
			"listen":              net.JoinHostPort(p.bind, strconv.Itoa(p.port)),
			"conf_dir":            p.confDir,
			"session_ttl_minutes": int(p.ttl.Minutes()),
			"started_at":          p.started.UTC().Format(time.RFC3339),
			"uptime_s":            int64(time.Since(p.started).Seconds()),
		},
		"last_log": tailLines(cfg.LogFile, 8),
	}
	return doc
}

func orDefault(s, dflt string) string {
	if s == "" {
		return dflt
	}
	return s
}

// tailLines returns the last n non-empty lines of a log file ("", when the
// file is missing — the Overview renders an empty-state card instead).
func tailLines(path string, n int) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return []string{}
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// procUptimeSeconds reads /proc/uptime (Linux-only; this framework is
// Linux-first — 0 on anything else, and the UI renders "?" for it).
func procUptimeSeconds() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	secs, err := strconv.ParseInt(strings.SplitN(f[0], ".", 2)[0], 10, 64)
	if err != nil {
		return 0
	}
	return secs
}

// ---------------------------------------------------------------------------
// watcher registry ops — pause / resume / register
// ---------------------------------------------------------------------------

// watcherFolderFromBody decodes the shared {folder} body, cleans it and
// requires an existing directory. Returns false after answering.
func (p *panel) watcherFolderFromBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Folder string `json:"folder"`
	}
	if !decodeJSON(w, r, &body) {
		return "", false
	}
	folder := strings.TrimSpace(body.Folder)
	if folder == "" {
		jsonError(w, http.StatusBadRequest, "folder is required")
		return "", false
	}
	folder = filepath.Clean(folder)
	st, err := os.Stat(folder)
	if err != nil || !st.IsDir() {
		jsonError(w, http.StatusBadRequest, "not a directory: "+folder)
		return "", false
	}
	return folder, true
}

// registeredInConf reports whether the folder is in the CURRENT WATCH_SCAN_DIRS
// (loadCfg re-reads watch.conf, so a just-registered folder counts immediately).
// The check reuses the watcher's own isRegistered semantics — prefix matching
// included — so the panel never manages a folder the daemon would ignore.
func registeredInConf(folder string) bool {
	w := newWatcher(loadCfg())
	return w.isRegistered(folder)
}

func (p *panel) handleWatcherPause(w http.ResponseWriter, r *http.Request) {
	folder, ok := p.watcherFolderFromBody(w, r)
	if !ok {
		return
	}
	if !registeredInConf(folder) {
		jsonError(w, http.StatusBadRequest, "folder is not registered for watching — register it first")
		return
	}
	// touch — always the new-name marker, same as `agenty watch --pause`.
	f, err := os.OpenFile(filepath.Join(folder, ".agenty-watch-pause"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "cannot write the pause marker: "+err.Error())
		return
	}
	f.Close()
	logf("watcher pause %s (panel)", folder)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "folder": folder, "paused": true})
}

func (p *panel) handleWatcherResume(w http.ResponseWriter, r *http.Request) {
	folder, ok := p.watcherFolderFromBody(w, r)
	if !ok {
		return
	}
	if !registeredInConf(folder) {
		jsonError(w, http.StatusBadRequest, "folder is not registered for watching — register it first")
		return
	}
	// markerPath keeps the legacy .local-claude- fallback (LOCA-14): a
	// pre-rename pause marker must be clearable from the panel too.
	if pf := newWatcher(loadCfg()).markerPath(folder, "watch-pause"); pf != "" {
		if err := os.Remove(pf); err != nil {
			jsonError(w, http.StatusInternalServerError, "cannot remove the pause marker: "+err.Error())
			return
		}
	}
	logf("watcher resume %s (panel)", folder)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "folder": folder, "paused": false})
}

func (p *panel) handleWatcherRegister(w http.ResponseWriter, r *http.Request) {
	folder, ok := p.watcherFolderFromBody(w, r)
	if !ok {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	lines, err := readConfLines(p.watchPath())
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The current value, parsed with the watcher's own tokenizer — a
	// `$HOME/work` literal stays literal (bash expands it at read time),
	// exactly like registerFolders keeps it.
	cur := ""
	for _, raw := range lines {
		if confLineKey(raw) != "WATCH_SCAN_DIRS" {
			continue
		}
		eq := strings.Index(raw, "=")
		tok, _ := splitConfValue(strings.TrimLeft(raw[eq+1:], " \t"))
		cur = confValue(tok)
		break
	}
	for _, d := range strings.Fields(cur) {
		if filepath.Clean(d) == folder {
			// dedup like registerFolders — the conf must not churn
			jsonOut(w, http.StatusOK, map[string]any{"ok": true, "folder": folder, "already": true})
			return
		}
	}
	newVal := strings.TrimSpace(cur + " " + folder)
	newLines, changed, err := setConfValue(lines, "WATCH_SCAN_DIRS", newVal)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !changed {
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "folder": folder, "already": true})
		return
	}
	backup, err := writeAtomic(p.watchPath(), renderConfLines(newLines))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	logf("watcher register %s (panel) backup=%s", folder, orNone(backup))
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "folder": folder, "already": false, "backup": backup})
}

// ---------------------------------------------------------------------------
// stock prompt restore
// ---------------------------------------------------------------------------

func (p *panel) handlePromptsRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		File string `json:"file"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	var name, path, builtin string
	switch strings.TrimSpace(body.File) {
	case "pull":
		name, path, builtin = "pull", p.pullPath(), builtinPullPrompt
	case "continue":
		name, path, builtin = "continue", p.continuePath(), builtinContinuePrompt
	default:
		jsonError(w, http.StatusBadRequest, "file must be \"pull\" or \"continue\"")
		return
	}
	cur, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err == nil && string(cur) == builtin {
		jsonOut(w, http.StatusOK, map[string]any{"ok": true, "file": name, "changed": false})
		return
	}
	backup, err := writeAtomic(path, builtin)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	logf("prompts restore %s (panel) backup=%s", name, orNone(backup))
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "file": name, "changed": true, "backup": backup})
}
