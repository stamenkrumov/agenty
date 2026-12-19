package main

// LOCA-56 — the panel's face over the custom-watchers engine
// (PLAN-custom-watchers §6). Thin on purpose: the HTTP layer holds no
// config-writing logic. Every endpoint resolves the engine's own paths
// (loadCfg — the same resolution the CLI runs), validates through the ONE
// validator both faces share (cwValidateVals), and writes through the
// panel's atomic + backup helpers under the panel's tag, so a definition
// created in the browser is byte-for-byte the file the CLI and the engine
// read. Refusals happen before anything is written: an invalid name,
// schedule, DIR or knob never reaches a write.
//
// Surface (all JSON, all behind requireAuth; mutations also behind
// jsonGuard — the session and localhost-first guards carry over untouched):
//
//	GET    /api/watchers              every definition with its state + stats
//	POST   /api/watchers              create {name, schedule, dir, prompt, …}
//	GET    /api/watchers/<name>       one definition + its prompt text
//	PUT    /api/watchers/<name>       edit keys in place (revalidated)
//	DELETE /api/watchers/<name>       remove conf + prompt, keep state (audit)
//	POST   /api/watchers/<name>/run   run now; {dry_run} decides only

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// cwPanelFace is the author tag stamped on conf keys the panel rewrites or
// appends, so an operator can tell at a glance which face wrote what (the
// CLI's is "agenty cli", the wizard's "agenty wizard").
const cwPanelFace = "agenty panel"

// cwCfg is the engine's config as the panel sees it — loadCfg(), the CLI's
// own resolution, so watchers.d and the state dir can never diverge between
// the two faces.
func (p *panel) cwCfg() cfg { return loadCfg() }

// cwPostKeys / cwPutKeys are the body allowlists: a key outside them is
// refused, never silently dropped — the same rule the CLI's --set applies.
var cwPostKeys = map[string]bool{
	"name": true, "schedule": true, "dir": true, "prompt": true, "model": true,
	"enabled": true, "timeout_min": true, "max_live": true, "retry_min": true,
}

var cwPutKeys = map[string]bool{
	"schedule": true, "dir": true, "model": true, "prompt": true,
	"enabled": true, "timeout_min": true, "max_live": true, "retry_min": true,
}

// cwBody decodes a capped JSON body once into raw messages and refuses
// fields outside the endpoint's allowlist. It has answered already when it
// reports false.
func cwBody(w http.ResponseWriter, r *http.Request, allowed map[string]bool) (map[string]json.RawMessage, bool) {
	var raw map[string]json.RawMessage
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed or oversized JSON body")
		return nil, false
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	for k := range raw {
		if !allowed[k] {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s: not a field of this endpoint", k))
			return nil, false
		}
	}
	return raw, true
}

func cwStr(raw map[string]json.RawMessage, key string) (string, bool) {
	v, ok := raw[key]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", false
	}
	return s, true
}

func cwInt(raw map[string]json.RawMessage, key string) (int, bool) {
	v, ok := raw[key]
	if !ok {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(v, &n); err != nil {
		return 0, false
	}
	return n, true
}

func cwBool(raw map[string]json.RawMessage, key string) (bool, bool) {
	v, ok := raw[key]
	if !ok {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return false, false
	}
	return b, true
}

// cwFind locates one definition by name.
func cwFind(defs []cwDef, name string) (cwDef, bool) {
	for _, d := range defs {
		if d.Name == name {
			return d, true
		}
	}
	return cwDef{}, false
}

// cwEntry is one definition as the API renders it: the definition fields,
// its state file's stamps and the human-readable ago/next strings the list
// and the screen show.
func cwEntry(c cfg, d cwDef, st cwState, live int, now int64) map[string]any {
	e := map[string]any{
		"name":         d.Name,
		"schedule":     d.Schedule,
		"dir":          d.Dir,
		"prompt":       d.Prompt,
		"model":        d.Model,
		"enabled":      boolToInt(d.Enabled),
		"invalid":      d.Invalid,
		"timeout_min":  d.TimeoutMin,
		"max_live":     d.MaxLive,
		"retry_min":    d.RetryMin,
		"created":      st.Created,
		"last_run":     st.LastRun,
		"last_attempt": st.LastAttempt,
		"session":      st.Session,
		"error":        st.Error,
		"live":         live,
		"last_run_ago": cwFmtAgo(st.LastRun, now),
		"next":         "",
	}
	if d.Invalid == "" && d.Enabled {
		sched, _ := cwParseSchedule(d.Schedule)
		e["next"] = cwFmtUntil(cwNextAfter(sched, cwAnchor(d, st)), now)
	}
	return e
}

// ---------------------------------------------------------------------------
// GET /api/watchers — the list + the screen's stat row in one document
// ---------------------------------------------------------------------------

func (p *panel) handleCwList(w http.ResponseWriter, r *http.Request) {
	c := p.cwCfg()
	now := nowEpoch()
	defs := cwLoadDefs(cwWatchersDir(c))
	entries := []map[string]any{}
	enabled, liveTotal := 0, 0
	lastErr := map[string]any{"name": "", "error": "", "ago": ""}
	lastErrAt := int64(-1)
	for _, d := range defs {
		st := cwReadState(cwStatePath(c, d.Name))
		live := len(cwLiveSessions(c, d.Name))
		liveTotal += live
		if d.Invalid == "" && d.Enabled {
			enabled++
		}
		if st.Error != "" && st.LastAttempt > lastErrAt {
			lastErrAt = st.LastAttempt
			lastErr = map[string]any{
				"name":  d.Name,
				"error": st.Error,
				"ago":   cwFmtAgo(st.LastAttempt, now),
			}
		}
		entries = append(entries, cwEntry(c, d, st, live, now))
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":        true,
		"dir":       cwWatchersDir(c),
		"state_dir": cwStateDir(c),
		"watchers":  entries,
		"stats": map[string]any{
			"defined":    len(defs),
			"enabled":    enabled,
			"live":       liveTotal,
			"last_error": lastErr,
		},
	})
}

// ---------------------------------------------------------------------------
// GET /api/watchers/<name> — one definition + its prompt text (the Edit form)
// ---------------------------------------------------------------------------

func (p *panel) handleCwGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if reason := cwValidateName(name); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	c := p.cwCfg()
	d, ok := cwFind(cwLoadDefs(cwWatchersDir(c)), name)
	if !ok {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("unknown watcher %q", name))
		return
	}
	st := cwReadState(cwStatePath(c, d.Name))
	prompt := map[string]any{"path": d.Prompt, "exists": false, "content": ""}
	if b, err := os.ReadFile(d.Prompt); err == nil {
		prompt = map[string]any{"path": d.Prompt, "exists": true, "content": string(b)}
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":      true,
		"watcher": cwEntry(c, d, st, len(cwLiveSessions(c, d.Name)), nowEpoch()),
		"prompt":  prompt,
	})
}

// ---------------------------------------------------------------------------
// POST /api/watchers — create; every check runs before the first write
// ---------------------------------------------------------------------------

// cwRenderPanelConf renders a definition in the conf's canonical key order:
// the two required keys first, then whichever optional knobs were sent.
func cwRenderPanelConf(name string, vals map[string]string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — custom watcher (agenty panel, %s)\n", name,
		time.Now().UTC().Format("2006-01-02"))
	for _, key := range []string{"SCHEDULE", "DIR", "MODEL", "ENABLED", "TIMEOUT_MIN", "MAX_LIVE", "RETRY_MIN"} {
		v, ok := vals[key]
		if !ok {
			continue
		}
		tok, err := renderConfValue(v)
		if err != nil {
			return "", fmt.Errorf("%s: %w", key, err)
		}
		fmt.Fprintf(&b, "%s=%s\n", key, tok)
	}
	return b.String(), nil
}

func (p *panel) handleCwCreate(w http.ResponseWriter, r *http.Request) {
	raw, ok := cwBody(w, r, cwPostKeys)
	if !ok {
		return
	}
	name, _ := cwStr(raw, "name")
	schedule, _ := cwStr(raw, "schedule")
	dirFlag, _ := cwStr(raw, "dir")
	prompt, _ := cwStr(raw, "prompt")

	// the CLI's checks, in the CLI's order — the panel must not be the loose
	// face (cwAdd's refusal chain, serialized)
	if reason := cwValidateName(name); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	schedule = strings.TrimSpace(schedule)
	dirFlag = strings.TrimSpace(dirFlag)
	if dirFlag == "" {
		jsonError(w, http.StatusBadRequest, "DIR is required — the absolute path of the session's workspace")
		return
	}
	if schedule == "" {
		jsonError(w, http.StatusBadRequest, "SCHEDULE is required (e.g. 6h, daily 04:00)")
		return
	}
	if _, reason := cwParseSchedule(schedule); reason != "" {
		jsonError(w, http.StatusBadRequest, "SCHEDULE: "+reason)
		return
	}
	dir := cwExpandHome(dirFlag)
	if !filepath.IsAbs(dir) {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("DIR must be an absolute path (got %s)", dir))
		return
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("DIR %s does not exist (or is not a directory)", dir))
		return
	}
	if strings.TrimSpace(prompt) == "" {
		jsonError(w, http.StatusBadRequest, "prompt is required — it is the watcher's session prompt")
		return
	}

	c := p.cwCfg()
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err == nil {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s already exists — edit it, or remove it first", confPath))
		return
	}

	vals := map[string]string{"SCHEDULE": schedule, "DIR": dir}
	if model, ok := cwStr(raw, "model"); ok && strings.TrimSpace(model) != "" {
		vals["MODEL"] = strings.TrimSpace(model)
	}
	if en, ok := cwBool(raw, "enabled"); ok {
		vals["ENABLED"] = strconv.Itoa(boolToInt(en))
	}
	for _, knob := range []struct {
		body string
		key  string
	}{
		{"timeout_min", "TIMEOUT_MIN"},
		{"max_live", "MAX_LIVE"},
		{"retry_min", "RETRY_MIN"},
	} {
		if n, ok := cwInt(raw, knob.body); ok {
			vals[knob.key] = strconv.Itoa(n)
		}
	}
	// the ONE validator, before anything is written
	if _, reason := cwValidateVals(name, vals, wdir); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	content, err := cwRenderPanelConf(name, vals)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	// defensive, like cwAdd: the rendered conf is re-validated through the
	// validator, so what lands is by construction what the engine loads
	if _, reason := cwValidateVals(name, cwParseConf(content), wdir); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}

	backup, err := writeAtomicModeTag(confPath, content, 0o644, backupTag)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("write %s: %s", confPath, err.Error()))
		return
	}
	promptPath := filepath.Join(wdir, name+".prompt.md")
	if _, err := writeAtomicModeTag(promptPath, prompt, 0o644, backupTag); err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("write %s: %s", promptPath, err.Error()))
		return
	}
	logf("config write %s created backup=%s", confPath, orNone(backup))
	sched, _ := cwParseSchedule(schedule)
	now := nowEpoch()
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":          true,
		"name":        name,
		"path":        confPath,
		"prompt_path": promptPath,
		"first_fire":  cwFmtUntil(cwNextAfter(sched, now), now),
		"backup":      backupOrNull(backup),
	})
}

func backupOrNull(b string) any {
	if b == "" {
		return nil
	}
	return b
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// PUT /api/watchers/<name> — edit keys in place, revalidate, then write
// ---------------------------------------------------------------------------

func (p *panel) handleCwPut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if reason := cwValidateName(name); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	c := p.cwCfg()
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err != nil {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("unknown watcher %q", name))
		return
	}
	raw, ok := cwBody(w, r, cwPutKeys)
	if !ok {
		return
	}
	lines, err := readConfLines(confPath)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("read %s: %s", confPath, err.Error()))
		return
	}

	type edit struct{ key, val string }
	var edits []edit
	add := func(bodyKey, confKey string, val string) {
		edits = append(edits, edit{confKey, val})
	}
	if s, ok := cwStr(raw, "schedule"); ok {
		add("schedule", "SCHEDULE", strings.TrimSpace(s))
	}
	if s, ok := cwStr(raw, "dir"); ok {
		add("dir", "DIR", strings.TrimSpace(s))
	}
	if s, ok := cwStr(raw, "model"); ok {
		add("model", "MODEL", strings.TrimSpace(s))
	}
	if en, ok := cwBool(raw, "enabled"); ok {
		add("enabled", "ENABLED", strconv.Itoa(boolToInt(en)))
	}
	for _, knob := range []struct{ body, conf string }{
		{"timeout_min", "TIMEOUT_MIN"},
		{"max_live", "MAX_LIVE"},
		{"retry_min", "RETRY_MIN"},
	} {
		if n, ok := cwInt(raw, knob.body); ok {
			add(knob.body, knob.conf, strconv.Itoa(n))
		}
	}

	newLines := lines
	changed := []string{}
	for _, e := range edits {
		next, ch, err := setConfValueTag(newLines, e.key, e.val, cwPanelFace)
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		newLines = next
		if ch {
			changed = append(changed, e.key)
		}
	}
	newText := renderConfLines(newLines)
	// the ONE validator runs on the final conf before anything is written
	vd, reason := cwValidateVals(name, cwParseConf(newText), wdir)
	if reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}

	backup := ""
	if len(changed) > 0 {
		backup, err = writeAtomicModeTag(confPath, newText, 0o644, backupTag)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("write %s: %s", confPath, err.Error()))
			return
		}
		logf("config write %s changed=%v backup=%s", confPath, strings.Join(changed, ","), orNone(backup))
	}

	promptUpdated := false
	if ps, ok := cwStr(raw, "prompt"); ok {
		if strings.TrimSpace(ps) == "" {
			jsonError(w, http.StatusBadRequest, "prompt is required — send text or omit the field")
			return
		}
		if !strings.HasPrefix(vd.Prompt, wdir+string(os.PathSeparator)) {
			jsonError(w, http.StatusBadRequest,
				fmt.Sprintf("PROMPT %s lives outside watchers.d — refusing to write it", vd.Prompt))
			return
		}
		if _, err := writeAtomicModeTag(vd.Prompt, ps, 0o644, backupTag); err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("write %s: %s", vd.Prompt, err.Error()))
			return
		}
		promptUpdated = true
	}

	st := cwReadState(cwStatePath(c, name))
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":             true,
		"changed":        changed,
		"backup":         backupOrNull(backup),
		"prompt_updated": promptUpdated,
		"watcher":        cwEntry(c, vd, st, len(cwLiveSessions(c, name)), nowEpoch()),
	})
}

// ---------------------------------------------------------------------------
// DELETE /api/watchers/<name> — conf + prompt gone, state kept for audit
// ---------------------------------------------------------------------------

func (p *panel) handleCwDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if reason := cwValidateName(name); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	c := p.cwCfg()
	wdir := cwWatchersDir(c)
	confPath := filepath.Join(wdir, name+".conf")
	if _, err := os.Stat(confPath); err != nil {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("unknown watcher %q", name))
		return
	}
	// resolve the prompt from the parsed conf BEFORE deleting anything, as
	// cwRemove does: a PROMPT= override may point outside watchers.d, and
	// that file is the operator's — left alone.
	promptPath := ""
	if b, err := os.ReadFile(confPath); err == nil {
		vals := cwParseConf(string(b))
		pr := strings.TrimSpace(vals["PROMPT"])
		if pr == "" {
			pr = name + ".prompt.md"
		} else if strings.HasPrefix(pr, cwWorkflowPromptPrefix) {
			pr = "" // a catalog reference (LOCA-152) — no prompt file to delete
		}
		if pr != "" && !filepath.IsAbs(pr) {
			pr = filepath.Join(wdir, pr)
		}
		promptPath = pr
	}
	if err := os.Remove(confPath); err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("remove %s: %s", confPath, err.Error()))
		return
	}
	deleted := []string{filepath.Base(confPath)}
	if promptPath != "" && strings.HasPrefix(promptPath, wdir+string(os.PathSeparator)) {
		// a missing prompt file is not an error — the conf is the definition
		if err := os.Remove(promptPath); err == nil {
			deleted = append(deleted, filepath.Base(promptPath))
		}
	}
	statePath := cwStatePath(c, name)
	stateKept := ""
	if _, err := os.Stat(statePath); err == nil {
		stateKept = statePath
	}
	logf("custom watcher %s removed — %s deleted; state kept at %s", name,
		strings.Join(deleted, " + "), orNone(statePath))
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":         true,
		"deleted":    deleted,
		"state_kept": backupOrNull(stateKept),
	})
}

// ---------------------------------------------------------------------------
// POST /api/watchers/<name>/run — run now; dry_run decides and writes nothing
// ---------------------------------------------------------------------------

func (p *panel) handleCwRun(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if reason := cwValidateName(name); reason != "" {
		jsonError(w, http.StatusBadRequest, reason)
		return
	}
	c := p.cwCfg()
	d, ok := cwFind(cwLoadDefs(cwWatchersDir(c)), name)
	if !ok {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("unknown watcher %q", name))
		return
	}
	if d.Invalid != "" {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s refused — %s", name, d.Invalid))
		return
	}
	if !d.Enabled {
		jsonError(w, http.StatusConflict,
			fmt.Sprintf("%s is disabled (ENABLED=0) — enable it to run it", name))
		return
	}
	raw, ok := cwBody(w, r, map[string]bool{"dry_run": true})
	if !ok {
		return
	}
	dry, _ := cwBool(raw, "dry_run")

	now := nowEpoch()
	// LOCA-83: the engine contract resolves once per run-now request (the
	// LOCA-74 contract — no recomputed resolution); a refusal/misconfiguration
	// note lands on the panel's stderr journal via cwResolveEngine.
	action, reason := cwDecide(c, d, cwResolveEngine(c))
	if action == "skip" {
		msg := fmt.Sprintf("skip (%s) — retry in %dm", reason, d.RetryMin)
		if !dry {
			st := cwReadState(cwStatePath(c, name))
			st.LastAttempt = now
			if st.Created == 0 {
				st.Created = cwCreatedFallback(d, now)
			}
			st.Error = reason
			if err := cwWriteState(cwStatePath(c, name), st); err != nil {
				jsonError(w, http.StatusInternalServerError, err.Error())
				return
			}
			cwLog(c, name, msg, false)
		}
		jsonOut(w, http.StatusOK, map[string]any{
			"ok": true, "action": "skip", "reason": reason, "message": msg,
		})
		return
	}
	if dry {
		// the decision is the output: report what WOULD happen, spawn nothing,
		// write nothing (state, log, lock all untouched — cwRun's contract)
		jsonOut(w, http.StatusOK, map[string]any{
			"ok": true, "action": "would-spawn",
			"message": "would spawn (guards pass) — dry-run, not started",
		})
		return
	}
	sess, errMsg := cwSpawn(c, d, now)
	if errMsg != "" {
		// the CLI exits 1 here; the panel reports the outcome in the body —
		// the request itself succeeded and the attempt is on record (the
		// state carries the error, exactly as cwRun's does), so the screen
		// can show WHY the run did not happen instead of a bare 500.
		st := cwReadState(cwStatePath(c, name))
		st.LastAttempt = now
		if st.Created == 0 {
			st.Created = cwCreatedFallback(d, now)
		}
		st.Error = errMsg
		cwWriteState(cwStatePath(c, name), st)
		cwLog(c, name, fmt.Sprintf("spawn FAILED (%s) — retry in %dm", errMsg, d.RetryMin), false)
		jsonOut(w, http.StatusOK, map[string]any{
			"ok": true, "action": "spawn-failed", "error": errMsg,
			"message": fmt.Sprintf("spawn FAILED (%s) — retry in %dm", errMsg, d.RetryMin),
		})
		return
	}
	st := cwReadState(cwStatePath(c, name))
	st.LastRun = now
	st.Session = sess
	st.Error = ""
	if st.Created == 0 {
		st.Created = cwCreatedFallback(d, now)
	}
	if err := cwWriteState(cwStatePath(c, name), st); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cwLog(c, name, fmt.Sprintf("spawn rc=0 session=%s dir=%s prompt=%s",
		sess, d.Dir, filepath.Base(d.Prompt)), false)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "action": "spawn", "session": sess,
		"message": fmt.Sprintf("spawn rc=0 session=%s dir=%s", sess, d.Dir),
	})
}
