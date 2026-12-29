package main

// The audit face of the settings panel (LOCA-251, docs/PLAN-self-monitoring.md
// §2.3, §3): the browser half of the findings store the CLI already owns.
//
//	GET  /api/audit/findings   the store — every finding newest-first grouped
//	                           by severity, the unseen count the sidebar badge
//	                           reads, and the malformed lines reported. With
//	                           ?mark=seen it moves everything new to seen and
//	                           reports how many — exactly what `agenty audit`
//	                           does when it lists (the badge then clears).
//	POST /api/audit/scan       start one pass now: the SAME path the timer
//	                           takes (`agenty audit scan` in this binary),
//	                           behind the pass lock, in the background — a
//	                           pass is agent-heavy and minutes long, and the
//	                           server's write timeout is not.
//	GET  /api/audit/scan       the in-process pass state the screen polls,
//	                           plus the scheduler's last pass from the store.
//	POST /api/audit/apply      the deterministic apply, verbatim the CLI's:
//	                           git apply --check first (a failure changes
//	                           nothing and reports the stale state), then the
//	                           apply, then the record. No model at click time.
//	POST /api/audit/dismiss    record a finding dismissed.
//	GET/PUT /api/config/audit the schedule knobs through the panel's
//	                           line-preserving conf writer.
//
// Everything reads and writes the SAME store the CLI writes — findings.jsonl,
// patches/, scans/ — so a screen action and a terminal command are the same
// operation seen from two faces. The scan is the one exception in shape: it
// runs as a subprocess of this binary rather than in the request, because a
// pass outlives any HTTP response the server would send.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// auditKnobs is the catalog the schedule card's writer works from — the four
// AUDIT_* keys audit_sched.go reads. A key in the file but not here is still
// readable and editable (type "raw"); a key here missing from the file is
// appended on the first changed save. The writer refuses nothing else: an
// unknown key is the operator's, and the file is seeded once and never
// overwritten (install.sh owns the seed).
var auditKnobs = map[string]knobSpec{
	"AUDIT_ON_CALENDAR":      {"str", "the timer cadence — a systemd OnCalendar expression", "*-*-* 04:00:00"},
	"AUDIT_IDLE_SAMPLES":     {"int", "sustained-idle samples before a busy-box pass scans", "10"},
	"AUDIT_RETRY_MIN":        {"int", "minutes between retries while the box is busy", "30"},
	"AUDIT_RETRY_WINDOW_MIN": {"int", "the bounded retry window (0 = skip immediately)", "480"},
}

// auditConfPath is the live conf the schedule card reads and writes — the
// same resolution the scheduler itself uses (audit_sched.go): the
// AGENTY_AUDIT_CONF override first, then the config dir.
func (p *panel) auditConfPath() string { return auditSchedulerConfPath() }

// auditSeed writes the shipped template when the conf is missing — never
// overwrites an existing file (the operator's edits, however they got there,
// are the file of record). Seeding here keeps the face self-sufficient on a
// machine install.sh has not run yet, and it is what makes the first PUT
// line-preserving: the template's comments are already in the file, so the
// writer edits lines instead of inventing a bare one.
func (p *panel) auditSeed() error {
	path := p.auditConfPath()
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	_, err := writeAtomicMode(path, auditTemplate, 0o644)
	return err
}

// ---------------------------------------------------------------------------
// findings
// ---------------------------------------------------------------------------

// auditOrder sorts findings the way the CLI renders them: severity groups
// worst-first (auditSeverityOrder), newest first inside a group, the id as
// the tie-break so the order is stable across reads.
func auditOrder(findings []auditFinding) {
	rank := map[string]int{}
	for i, sev := range auditSeverityOrder {
		rank[sev] = i
	}
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		ra, rb := rank[a.Severity], rank[b.Severity]
		if ra != rb {
			return ra < rb
		}
		if a.TS != b.TS {
			return a.TS > b.TS
		}
		return a.ID < b.ID
	})
}

// handleAuditFindingsGet is the screen's and the badge's read. Read-only by
// default; ?mark=seen is the CLI's list behaviour (mark everything new as
// seen) and the badge clears on the next read after it.
func (p *panel) handleAuditFindingsGet(w http.ResponseWriter, r *http.Request) {
	c := loadCfg()
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("reading the findings store: %v", err))
		return
	}
	moved := 0
	if r.URL.Query().Get("mark") == "seen" {
		moved, err = auditMarkSeen(c, findings, bad)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("marking findings seen: %v", err))
			return
		}
		// re-read so the answer reports what the store now says, not what it
		// said before the rewrite.
		findings, bad, err = auditLoadFindings(c)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("reading the findings store: %v", err))
			return
		}
	}
	auditOrder(findings)
	counts := map[string]int{"new": 0, "error": 0, "warning": 0, "info": 0}
	unseen := 0
	for _, f := range findings {
		if f.Status == "new" {
			unseen++
			counts["new"]++
		}
		if _, ok := counts[f.Severity]; ok {
			counts[f.Severity]++
		}
	}
	// ?full=1 inlines each stored patch's text — the detail view shows the
	// diff, the list never needs it. The reference stays the ref: the text is
	// read from the file at answer time, so a patch that moved or vanished
	// reads as empty rather than as a stale copy.
	var views any = findings
	if r.URL.Query().Get("full") == "1" {
		fv := make([]auditFindingView, 0, len(findings))
		for _, f := range findings {
			vw := auditFindingView{auditFinding: f}
			if f.Action.Patch != "" {
				if path, err := auditPatchPath(c, f); err == nil {
					if raw, err := os.ReadFile(path); err == nil {
						vw.PatchText = string(raw)
					}
				}
			}
			fv = append(fv, vw)
		}
		views = fv
	}
	cad := auditSchedStatusCollect(c)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":        true,
		"unseen":    unseen,
		"moved":     moved,
		"counts":    counts,
		"findings":  views,
		"malformed": bad,
		"store":     auditDir(c),
		"path":      auditFindingsPath(c),
		"last_scan": auditLastScanSummary(c),
		"cadence":   cad.Cadence,
	})
}

// auditFindingView is one finding as the screen renders it: the stored fields
// plus the patch's text when the caller asked for the full shape.
type auditFindingView struct {
	auditFinding
	PatchText string `json:"patch_text,omitempty"`
}

// auditLastScanSummary is the headline the screen's meta line reads: when the
// last pass ran, how long it took and on which model. The scheduler's last
// pass names the scan it ran; when it does not (a manual pass that died
// before recording), the newest record in the dir stands in.
func auditLastScanSummary(c cfg) map[string]any {
	id := auditLoadSchedState(c).Last.ScanID
	if id == "" {
		id = auditNewestScanID(c)
	}
	if id == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(auditScansDir(c), id+".json"))
	if err != nil {
		return nil
	}
	var rec struct {
		ScanID     string `json:"scan_id"`
		StartedAt  string `json:"started_at"`
		DurationMS int64  `json:"duration_ms"`
		Model      string `json:"model"`
		Endpoint   string `json:"endpoint"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil
	}
	return map[string]any{
		"scan_id":     rec.ScanID,
		"started_at":  rec.StartedAt,
		"duration_ms": rec.DurationMS,
		"model":       rec.Model,
		"endpoint":    rec.Endpoint,
	}
}

// auditNewestScanID is the newest record's id by mtime — the fallback when
// the scheduler's last pass does not name one.
func auditNewestScanID(c cfg) string {
	ents, err := os.ReadDir(auditScansDir(c))
	if err != nil {
		return ""
	}
	var best string
	var bestMT time.Time
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if st, err := e.Info(); err == nil && st.ModTime().After(bestMT) {
			bestMT = st.ModTime()
			best = strings.TrimSuffix(e.Name(), ".json")
		}
	}
	return best
}

// handleAuditApply is the CLI's apply verbatim, as JSON: the check gate first
// (a patch that no longer applies changes nothing and says why — the screen's
// stale end state), then the apply, then the record. The patch file is kept
// either way; the finding keeps its id.
func (p *panel) handleAuditApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, http.StatusBadRequest, "id is required")
		return
	}
	c := loadCfg()
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("reading the findings store: %v", err))
		return
	}
	var f auditFinding
	found := false
	for _, cand := range findings {
		if cand.ID == id {
			f = cand
			found = true
			break
		}
	}
	if !found {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("no finding with id %q", id))
		return
	}
	if f.Action.Patch == "" {
		jsonError(w, http.StatusConflict, fmt.Sprintf("finding %q carries no patch — nothing to apply", id))
		return
	}
	patchFile, err := auditPatchPath(c, f)
	if err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	if _, err := os.Stat(patchFile); err != nil {
		jsonError(w, http.StatusConflict, fmt.Sprintf("stored patch file is missing: %s", f.Action.Patch))
		return
	}
	root, err := auditApplyRoot()
	if err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	// 1. the check — the same deterministic gate the apply runs
	if out, err := auditGitApply(root, patchFile, true); err != nil {
		jsonOut(w, http.StatusConflict, map[string]any{
			"ok": false, "id": id, "state": "stale",
			"error": fmt.Sprintf("patch does not apply cleanly (git apply --check): %s", out),
		})
		return
	}
	// 2. the apply — only once the check passed
	if out, err := auditGitApply(root, patchFile, false); err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("git apply failed: %s", out))
		return
	}
	// 3. the record — and only now
	if _, err := auditSetStatus(c, id, "applied"); err != nil {
		jsonError(w, http.StatusInternalServerError,
			fmt.Sprintf("the patch applied but the store could not record it: %v", err))
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "id": id, "state": "applied", "status": "applied",
		"patch": f.Action.Patch, "title": f.Title,
	})
}

// handleAuditDismiss records a finding dismissed — the operator saying "seen,
// not doing". No patch needed.
func (p *panel) handleAuditDismiss(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, http.StatusBadRequest, "id is required")
		return
	}
	c := loadCfg()
	ok, err := auditSetStatus(c, id, "dismissed")
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("recording the dismissal: %v", err))
		return
	}
	if !ok {
		jsonError(w, http.StatusNotFound, fmt.Sprintf("no finding with id %q", id))
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "id": id, "status": "dismissed"})
}

// ---------------------------------------------------------------------------
// the scan — a background pass, polled
// ---------------------------------------------------------------------------

// auditScanJob is the in-process state of a pass THIS panel process started.
// It is deliberately not the store: the store keeps the scan record and the
// scheduler's last pass (written by the subprocess exactly as the CLI writes
// them); this only answers "is one running right now, and what did it say".
// A panel restart loses it — the honest answer then is "not running", and the
// store still holds what landed.
type auditScanJob struct {
	mu       sync.Mutex
	running  bool
	start    time.Time
	finished time.Time
	code     int
	reason   string
	scanID   string
	tail     string
}

var auditScanRunning auditScanJob

// auditTailBuf is a bounded ring of a subprocess's output — the last few KB,
// enough for the screen's "what it said" line without keeping a pass's whole
// transcript in memory.
type auditTailBuf struct {
	mu sync.Mutex
	b  []byte
}

func (t *auditTailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 8192 {
		t.b = t.b[len(t.b)-8192:]
	}
	return len(p), nil
}

func (t *auditTailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

// handleAuditScanPost starts one pass now. The pass is this binary's own
// `audit scan` — the same code path the timer takes (collectors, brief,
// one-shot agent run, ingest with patch re-verification) — so a click here
// and a click on the systemd timer do the same thing. It runs in the
// background because a pass is agent-heavy and minutes long; the screen
// polls GET /api/audit/scan until it finishes.
func (p *panel) handleAuditScanPost(w http.ResponseWriter, r *http.Request) {
	j := &auditScanRunning
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		jsonError(w, http.StatusConflict, "a scan pass is already running — wait for it to finish")
		return
	}
	j.running = true
	j.start = time.Now().UTC()
	j.finished = time.Time{}
	j.code = 0
	j.reason = ""
	j.scanID = ""
	j.tail = ""
	j.mu.Unlock()

	bin, err := os.Executable()
	if err != nil {
		j.mu.Lock()
		j.running = false
		j.finished = time.Now().UTC()
		j.reason = "cannot resolve this binary: " + err.Error()
		j.mu.Unlock()
		jsonError(w, http.StatusInternalServerError, j.reason)
		return
	}
	tail := &auditTailBuf{}
	cmd := exec.Command(bin, "audit", "scan")
	cmd.Stdout = tail
	cmd.Stderr = tail
	// The subprocess inherits this process's environment, which is the same
	// environment the CLI resolves against — the store, the conf dir and the
	// agent selection all come from there, unchanged.
	if err := cmd.Start(); err != nil {
		j.mu.Lock()
		j.running = false
		j.finished = time.Now().UTC()
		j.reason = "cannot start the pass: " + err.Error()
		j.mu.Unlock()
		jsonError(w, http.StatusInternalServerError, j.reason)
		return
	}
	go func() {
		runErr := cmd.Wait()
		code := 0
		if runErr != nil {
			var ee *exec.ExitError
			if errors.As(runErr, &ee) {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
		// The store is the source of truth for what the pass concluded: the
		// subprocess wrote scheduler.json and scans/<id>.json the same way the
		// CLI does, so read them back rather than parsing our own tail.
		c := loadCfg()
		last := auditLoadSchedState(c).Last
		j.mu.Lock()
		j.running = false
		j.finished = time.Now().UTC()
		j.code = code
		j.scanID = last.ScanID
		j.reason = last.Reason
		j.tail = tail.String()
		j.mu.Unlock()
		logf("audit scan pass finished code=%d scan=%s reason=%s", code, orNone(last.ScanID), orNone(last.Reason))
	}()
	jsonOut(w, http.StatusAccepted, map[string]any{
		"ok": true, "started": true, "running": true,
		"started_at": j.start.Format(time.RFC3339),
	})
}

// handleAuditScanGet reports the pass state the screen polls, plus the
// scheduler's last pass from the store (what a pass concluded, however it
// was started).
func (p *panel) handleAuditScanGet(w http.ResponseWriter, r *http.Request) {
	c := loadCfg()
	st := auditLoadSchedState(c)
	j := &auditScanRunning
	j.mu.Lock()
	resp := map[string]any{
		"ok":      true,
		"running": j.running,
		"last":    st.Last,
	}
	if !j.start.IsZero() {
		resp["started_at"] = j.start.Format(time.RFC3339)
		resp["scan_id"] = j.scanID
		resp["exit_code"] = j.code
		resp["reason"] = j.reason
		if !j.finished.IsZero() {
			resp["finished_at"] = j.finished.Format(time.RFC3339)
		}
		if j.running {
			resp["tail"] = "" // mid-pass: the tail is not settled yet
		} else {
			resp["tail"] = j.tail
		}
	}
	j.mu.Unlock()
	jsonOut(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// the schedule card's conf face
// ---------------------------------------------------------------------------

func (p *panel) handleAuditConfigGet(w http.ResponseWriter, r *http.Request) {
	c := loadCfg()
	keys, _, err := confKeys(p.auditConfPath(), auditKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   p.auditConfPath(),
		"keys":   keys,
		"status": auditSchedStatusCollect(c),
	})
}

func (p *panel) handleAuditConfigPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	// seed first: editing an absent file would write only the submitted keys
	// and lose the template's shape and comments.
	if err := p.auditSeed(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	path := p.auditConfPath()
	keys, lines, err := confKeys(path, auditKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	changed := []string{}
	for _, key := range sortedKeys(body) {
		val := body[key]
		spec, known := auditKnobs[key]
		inFile := false
		for _, raw := range lines {
			if confLineKey(raw) == key {
				inFile = true
				break
			}
		}
		if !known && !inFile {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s: not a known audit.conf knob", key))
			return
		}
		typ := "raw"
		if known {
			typ = spec.typ
		} else if v, ok := keys[key]; ok {
			typ = v.Type
		}
		if err := validateKnobValue(key, typ, val); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		next, ch, err := setConfValue(lines, key, val)
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		lines = next
		if ch {
			changed = append(changed, key)
		}
	}
	backup := ""
	if len(changed) > 0 {
		backup, err = writeAtomicMode(path, renderConfLines(lines), 0o644)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=%v backup=%s", path, strings.Join(changed, ","), orNone(backup))
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":      true,
		"changed": changed,
		"keys":    confKeysFromLines(lines, auditKnobs),
		"backup":  nilOrString(backup),
	})
}

func nilOrString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// auditTemplate is the byte-identical mirror of the tracked
// config/audit.template.conf — the seed the schedule card writes when the
// live conf is missing, so a first save on an unseeded machine still lands
// the shipped comments and shape (the same arrangement the notify face
// makes; TestAuditTemplateMatchesTrackedFile in panel_audit_test.go pins the
// mirror byte-for-byte). The template's backticks are spliced in as
// concatenations — a raw string cannot hold them.
const auditTemplate = `# audit.conf — self-monitoring scheduler configuration (LOCA-250).
#
# install.sh seeds this template to ~/.config/agenty/audit.conf and NEVER
# overwrites the live copy afterwards — edit the live file in place.
# Design: docs/PLAN-self-monitoring.md §2.4; the watcher it configures is the
# ` + "`" + `agenty audit scan --timer` + "`" + ` pass behind agenty-audit.service/.timer.
#
# AUDIT_ON_CALENDAR: the timer cadence — a systemd OnCalendar expression
# rendered into agenty-audit.timer by install.sh. The shipped default is
# DAILY at 04:00: an audit pass is a long, agent-heavy run, so it belongs
# overnight; the idle gate at run time is what actually decides whether the
# pass scans, the clock only picks the attempt. To change the period, edit
# the LIVE conf (seeded once, never overwritten) and re-run ./install.sh.
# Remove the key or leave it empty to fall back to the shipped default.
# Examples: "*-*-* 04:00:00" (daily 04:00), "Mon *-*-* 04:00:00" (weekly).
AUDIT_ON_CALENDAR="*-*-* 04:00:00"

# Tunables for the idle gate and its bounded retry window — the same knobs
# the dependency-maintenance watcher carries (watchers/maintenance/README.md),
# mirrored here because the audit pass is agent-heavy and must never compete
# with product work for the box.
#
# AUDIT_IDLE_SAMPLES: the sustained-idle threshold the pass checks the
# rotation watcher's idle_run signal against (watch/global.json) before it
# scans — the engine must have reported zero load for at least this many
# samples. A flavor without a metrics surface skips this condition honestly
# (the box is not judged on a signal it does not expose).
AUDIT_IDLE_SAMPLES=10
# AUDIT_RETRY_MIN: minutes between retries while the box is busy.
AUDIT_RETRY_MIN=30
# AUDIT_RETRY_WINDOW_MIN: the bounded retry window (8h); 0 = skip immediately
# (no retry — the cycle is abandoned at the first busy read). A pass that
# exhausts the window skips the cycle honestly (exit 0, reason recorded in
# ~/.local/state/agenty/audit/scheduler.json); the next fire retries.
AUDIT_RETRY_WINDOW_MIN=480`
