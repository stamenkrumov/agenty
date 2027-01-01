package main

// LOCA-278 — the bootstrap SCAN pass: every mapped project analyzed on a
// cadence, its gaps filed as maintenance-sprint setup tasks (docs/
// PLAN-bootstrap-autosetup.md §4.2/§4.3, story LOCA-273 outcome 2), plus the
// `--status` decision-table face. The one-shot `agenty bootstrap <dir>` face
// (LOCA-277) is untouched; this file adds the scheduled, board-facing half.
//
// The filing mirrors the maintenance watcher's board_phase (bash oracle):
// the maintenance sprint is ensured if missing (LOCA-37 canonical spelling,
// legacy alias kept), each prerequisite becomes ONE task in the Todo lane
// carrying policy text + detection evidence + a verification command, and a
// fingerprint line in the description (BOOT-FP: <slug>:<prereq>) dedupes
// against open tasks — re-filing only after a prerequisite's task is closed.
// Unlike the maintenance watcher, a dedupe hit is silently suppressed (no
// board comment): the scan runs daily and would spam the thread otherwise.
//
// Per-project degrade is the pass's discipline: one project's board failure
// (or missing directory) is recorded in its outcome and never aborts the
// rest — the same fail-closed "unknown ≠ empty" rule as the oracle: a failed
// existing-task read files NOTHING for that project.
//
// The findings store (findings.jsonl / scheduler.json) is deliberately NOT
// written here: LOCA-280 owns the `bootstrap` area enum of the audit store,
// and ingesting an area the store does not know yet would be rejected. The
// per-project state file's AnalyzedAt is the "last pass" record until then.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// the scan conf — BOOTSTRAP_* knobs, the audit.conf shape exactly
// ---------------------------------------------------------------------------

// bootstrapScanConf is the scan pass's operator-tunable knobs. The shape
// mirrors auditSchedulerConf (the conf is parsed the same way, and install.sh
// renders BOOTSTRAP_ON_CALENDAR into the timer unit the same way).
type bootstrapScanConf struct {
	Path           string
	OnCalendar     string
	IdleSamples    int
	RetryMin       int
	RetryWindowMin int
	// StaleDays is how old a project's state file may get before the pass
	// re-analyzes it; <= 0 disables the freshness skip (analyze every pass).
	StaleDays int
	Seeded    bool // the live file exists — a missing conf is the --status note
}

const (
	// bootstrapDefaultOnCalendar is the shipped cadence: daily at 05:00 —
	// after the audit's 04:00, so the two scheduled passes never collide on
	// the box's idle samples.
	bootstrapDefaultOnCalendar     = "*-*-* 05:00:00"
	bootstrapDefaultIdleSamples    = 10
	bootstrapDefaultRetryMin       = 30
	bootstrapDefaultRetryWindowMin = 480
	bootstrapDefaultStaleDays      = 30
)

// bootstrapScanConfPath resolves the live conf: the AGENTY_BOOTSTRAP_CONF
// override first (tests, dev layouts), then the config dir.
func bootstrapScanConfPath() string {
	if p := os.Getenv("AGENTY_BOOTSTRAP_CONF"); p != "" {
		return p
	}
	return filepath.Join(agentsConfDir(), "bootstrap.conf")
}

// bootstrapLoadScanConf parses the live conf: `KEY=value` / `KEY="value"`
// lines, comments and blanks ignored, unknown keys ignored. A non-numeric or
// negative value reads as "key absent" and keeps the default — the same
// parser contract as auditLoadSchedulerConf, down to the inline-comment
// rule (a quoted value keeps its #, an unquoted one loses everything after
// " #").
func bootstrapLoadScanConf() bootstrapScanConf {
	sc := bootstrapScanConf{
		Path:           bootstrapScanConfPath(),
		OnCalendar:     bootstrapDefaultOnCalendar,
		IdleSamples:    bootstrapDefaultIdleSamples,
		RetryMin:       bootstrapDefaultRetryMin,
		RetryWindowMin: bootstrapDefaultRetryWindowMin,
		StaleDays:      bootstrapDefaultStaleDays,
	}
	raw, err := os.ReadFile(sc.Path)
	if err != nil {
		return sc // missing or unreadable — the shipped defaults stand
	}
	sc.Seeded = true
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if q := v; strings.HasPrefix(q, `"`) || strings.HasPrefix(q, `'`) {
			if end := strings.IndexByte(q[1:], q[0]); end >= 0 {
				v = q[1 : 1+end]
			} else {
				v = strings.Trim(q, `"'`)
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		switch k {
		case "BOOTSTRAP_ON_CALENDAR":
			if v != "" {
				sc.OnCalendar = v
			}
		case "BOOTSTRAP_IDLE_SAMPLES":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.IdleSamples = n
			}
		case "BOOTSTRAP_RETRY_MIN":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.RetryMin = n
			}
		case "BOOTSTRAP_RETRY_WINDOW_MIN":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.RetryWindowMin = n
			}
		case "BOOTSTRAP_STALE_DAYS":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.StaleDays = n
			}
		}
	}
	return sc
}

// ---------------------------------------------------------------------------
// the board client — pacaAPI's semantics as a standalone, POST-capable pair
// ---------------------------------------------------------------------------

// bootstrapBoard is the scan pass's board client: the same auth and
// semantics as the watcher's pacaAPI (X-API-Key + optional X-Agent-ID from
// mcp-keep.json, 8s timeout, body on 2xx), plus the POST half the watcher
// never needed. It is standalone (not a watcher method) because the scan runs
// from the CLI, not inside the daemon.
type bootstrapBoard struct {
	api   string
	key   string
	agent string
}

// bootstrapBoardAPI resolves the gateway: the cfg's BoardAPI (WATCH_BOARD_API
// or the daemon's resolved URL) first, then the MCP config's PACA_API_URL —
// the same two-step the watcher's boardAPIURL does.
func bootstrapBoardAPI(c cfg) string {
	if c.BoardAPI != "" {
		return c.BoardAPI
	}
	b, err := os.ReadFile(c.BoardMCPCfg)
	if err != nil {
		return ""
	}
	var v struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	return v.MCPServers["paca"].Env["PACA_API_URL"]
}

// bootstrapBoardFor builds the client or fails honestly: no key, no URL.
func bootstrapBoardFor(c cfg) (*bootstrapBoard, error) {
	key, agent := pacaCreds(c.BoardMCPCfg)
	if key == "" {
		return nil, fmt.Errorf("no PACA_API_KEY in %s", c.BoardMCPCfg)
	}
	api := bootstrapBoardAPI(c)
	if api == "" {
		return nil, fmt.Errorf("no board API URL (WATCH_BOARD_API / PACA_API_URL)")
	}
	return &bootstrapBoard{api: strings.TrimRight(api, "/"), key: key, agent: agent}, nil
}

func (b *bootstrapBoard) do(method, path string, body []byte) (string, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, b.api+path, rdr)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-API-Key", b.key)
	if b.agent != "" {
		req.Header.Set("X-Agent-ID", b.agent)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	buf, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("http %d", resp.StatusCode)
	}
	return string(buf), nil
}

func (b *bootstrapBoard) get(path string) (string, error) { return b.do("GET", path, nil) }

func (b *bootstrapBoard) post(path string, body any) (string, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	return b.do("POST", path, payload)
}

// bsBoardTask is the task shape the filing reads and writes. boardItem
// carries no description or status_id, and the dedupe needs both.
type bsBoardTask struct {
	ID          string          `json:"id"`
	SprintID    string          `json:"sprint_id"`
	StatusID    string          `json:"status_id"`
	TaskTypeID  string          `json:"task_type_id"`
	Title       string          `json:"title"`
	Description json.RawMessage `json:"description"`
	Importance  int             `json:"importance"`
	Tags        []string        `json:"tags"`
}

func bsDecodeTasks(body string) ([]bsBoardTask, bool) {
	var r struct {
		Success bool `json:"success"`
		Data    struct {
			Items []bsBoardTask `json:"items"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(body), &r) != nil {
		return nil, false
	}
	return r.Data.Items, r.Success
}

// bsCreateTask is the POST body — the oracle's board_phase create shape
// (project_id, title, description, status_id, task_type_id, sprint_id,
// importance, tags).
type bsCreateTask struct {
	ProjectID   string          `json:"project_id"`
	Title       string          `json:"title"`
	Description json.RawMessage `json:"description"`
	StatusID    string          `json:"status_id"`
	TaskTypeID  string          `json:"task_type_id"`
	SprintID    string          `json:"sprint_id"`
	Importance  int             `json:"importance"`
	Tags        []string        `json:"tags"`
}

// bsIDResponse parses the create responses ({success, data:{id}}).
type bsIDResponse struct {
	Success bool `json:"success"`
	Data    struct {
		ID string `json:"id"`
	} `json:"data"`
}

// ---------------------------------------------------------------------------
// filing constants — the LOCA-37 sprint and the bootstrap routing rule
// ---------------------------------------------------------------------------

const (
	// bsSprintCanonical is the LOCA-37 spelling — the board's own typo is
	// the canonical name; the legacy "Maintenance" stays a live alias and is
	// never renamed or duplicated.
	bsSprintCanonical = "Maintanance"
	bsSprintLegacy    = "Maintenance"
	// bsFileImportance matches the maintenance watcher's critical lane
	// (MAINT_IMPORTANCE): a missing quality prerequisite is work, not trivia.
	bsFileImportance = 40
	// bsFileTag routes the task; the maintenance watcher's "maintenance" tag
	// is NOT reused — the activation gates key on their own markers.
	bsFileTag = "bootstrap"
	// bsFingerprintPrefix is the dedupe marker — the BOOT-FP twin of the
	// maintenance watcher's MAINT-FP. Only BOOT-FP-marked tasks are ever
	// touched by this pass, so a hand-filed task is never at risk.
	bsFingerprintPrefix = "BOOT-FP: "
)

// ---------------------------------------------------------------------------
// the description — the fingerprint line, the evidence, the policy
// ---------------------------------------------------------------------------

// bootstrapDescBlocks mirrors the oracle's blocks_from_lines: one paragraph
// block per non-empty line. The empty-line skip is load-bearing — an empty
// paragraph block is rejected by some board versions.
func bootstrapDescBlocks(lines ...string) string {
	type bsTextEl struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type bsBlock struct {
		Type     string     `json:"type"`
		Content  []bsTextEl `json:"content"`
		Children []any      `json:"children"`
	}
	blocks := make([]bsBlock, 0, len(lines))
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		blocks = append(blocks, bsBlock{
			Type:     "paragraph",
			Content:  []bsTextEl{{Type: "text", Text: ln}},
			Children: []any{},
		})
	}
	b, _ := json.Marshal(blocks)
	return string(b)
}

// bootstrapDescText flattens a task description back to text — the oracle's
// desc_text: a BlockNote array joins its paragraph texts, a plain string is
// as-is, anything else (null, a number) is empty. The dedupe read must
// handle whatever shape the API returns.
func bootstrapDescText(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	var blocks []struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		for _, c := range b.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}
	return strings.Join(parts, " ")
}

// bootstrapFingerprint is the dedupe marker for one prerequisite of one
// project: BOOT-FP: <slug>:<prereq>, the description's first line.
func bootstrapFingerprint(dir, prereq string) string {
	return bsFingerprintPrefix + contextSlug(dir) + ":" + prereq
}

// bootstrapVerifyFor is the per-prerequisite verification line — what the
// worker runs to prove the prerequisite is met. Deliberately small and
// honest: the gate of record when one exists, the concrete check when it does
// not (the gate-less profiles' discipline).
var bootstrapVerifyFor = map[string]string{
	"gate":          "run the project's gate command once, clean, end to end",
	"unit-tests":    "run the unit test suite; every test green",
	"coverage":      "run the gate; the coverage report shows the floor enforced in the build",
	"lint":          "run the gate; the linter runs inside it and passes",
	"arch-tests":    "run the architecture test suite; green",
	"hook":          "make a commit; the hook runs (no --no-verify anywhere)",
	"e2e":           "run the e2e smoke lane; green",
	"deps":          "run the dependency scan; no open finding at CVSS >= 7",
	"artifacts":     "build the artifacts; every guard check passes",
	"version":       "cat VERSION matches the top CHANGELOG entry",
	"static-checks": "run the static checker (shellcheck for shell trees) over the project; clean",
	"vcs":           "git log shows history at the project root",
	"evidence":      "the project's instructions pin the evidence discipline in writing",
}

// bootstrapTaskTitle names the task: bootstrap(<stack>): <Label> (<verb>) —
// the verb says what the work is: wiring an existing tool into the gate is
// not the same job as adding one that is absent.
func bootstrapTaskTitle(stack string, g bootstrapGap) string {
	verb := "add"
	if g.Status == bsNotEnforced {
		verb = "wire into the gate"
	}
	return fmt.Sprintf("bootstrap(%s): %s (%s)", stack, g.Label, verb)
}

// bootstrapProfileSection extracts one prerequisite's policy text from the
// stack's baseline profile — the `### <id> — <Label>` block up to the next
// heading. Empty when the profile or the section is missing: the task still
// carries the fingerprint, the evidence and the verification line; a missing
// profile never blocks a filing.
func bootstrapProfileSection(profilePath, prereq string) string {
	if profilePath == "" {
		return ""
	}
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		return ""
	}
	prefix := "### " + prereq + " "
	var out []string
	inside := false
	for _, ln := range strings.Split(string(raw), "\n") {
		// The target heading first — a "###" line IS a heading, so the
		// heading check must not swallow it.
		if !inside && strings.HasPrefix(ln, prefix) {
			inside = true
			continue
		}
		if strings.HasPrefix(ln, "##") {
			if inside {
				break // the next heading ends the section
			}
			continue // a heading above us — keep looking
		}
		if inside {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// bootstrapGapDescription is the filed task's description: the fingerprint
// first (the dedupe marker), then the project/stack/detection line, the gap
// with its evidence, the profile's policy text when there is one, the
// ratchet rule for the threshold prerequisites, the verification command and
// the self-contained note.
func bootstrapGapDescription(dir, stack string, g bootstrapGap, profilePath string) string {
	evidence := g.Evidence
	if evidence == "" {
		evidence = "no evidence line recorded"
	}
	lines := []string{
		bootstrapFingerprint(dir, g.Prereq),
		fmt.Sprintf("Project: %s — stack %s — detected by agenty bootstrap on %s",
			dir, stack, time.Now().UTC().Format("2006-01-02")),
		"Gap: " + g.Status + " — " + evidence,
	}
	if section := bootstrapProfileSection(profilePath, g.Prereq); section != "" {
		lines = append(lines, "Policy (from the "+stack+" baseline profile):")
		lines = append(lines, strings.Split(section, "\n")...)
	}
	if g.Prereq == "coverage" || g.Prereq == "lint" {
		lines = append(lines, "Ratchet rule: thresholds ratchet toward the target and are never loosened to make a red build green.")
	}
	verify, ok := bootstrapVerifyFor[g.Prereq]
	if !ok {
		verify = "the project's gate, once clean, at task end"
	}
	lines = append(lines, "Verify: "+verify)
	lines = append(lines, "This task is self-contained: work it through the normal loop (adopt, In Progress, TDD, gate, Done). If a board task for the same prerequisite already exists, comment on it instead of duplicating.")
	return bootstrapDescBlocks(lines...)
}

// ---------------------------------------------------------------------------
// the filing — sprint ensure, dependency-ordered creation, dedupe
// ---------------------------------------------------------------------------

// bootstrapEnsureSprint finds the maintenance sprint (canonical spelling
// first, the LOCA-4-era legacy alias second) or creates it — the LOCA-37
// ensure-if-missing rule, verbatim from the oracle.
func bootstrapEnsureSprint(b *bootstrapBoard, pid string) (string, error) {
	raw, err := b.get("/api/v1/projects/" + pid + "/sprints")
	if err != nil {
		return "", err
	}
	items, ok := decodeBoardItems(raw)
	if !ok {
		return "", fmt.Errorf("sprints: bad response body")
	}
	for _, it := range items {
		if it.Name == bsSprintCanonical {
			return it.ID, nil
		}
	}
	for _, it := range items {
		if it.Name == bsSprintLegacy {
			return it.ID, nil
		}
	}
	body := map[string]string{"project_id": pid, "name": bsSprintCanonical}
	raw2, err := b.post("/api/v1/projects/"+pid+"/sprints", body)
	if err != nil {
		return "", err
	}
	var r bsIDResponse
	if json.Unmarshal([]byte(raw2), &r) != nil || !r.Success || r.Data.ID == "" {
		return "", fmt.Errorf("sprint create: bad response body")
	}
	return r.Data.ID, nil
}

// bootstrapFileResult is one project's filing outcome. Err non-empty means
// the filing degraded (fail closed — nothing was filed, or only part of it);
// Created/Deduped/Filed then describe the work done before the degrade.
type bootstrapFileResult struct {
	Created int
	Deduped int
	Filed   []string
	Err     string
}

// bootstrapFileGaps files the analysis's gaps as maintenance-sprint tasks,
// in the analysis's prerequisite order (the gate wiring before the
// thresholds that ride on it). Every board read failure degrades the whole
// filing — unknown ≠ empty, the oracle's rule.
func bootstrapFileGaps(b *bootstrapBoard, pid, dir, stack string, gaps []bootstrapGap, profilePath string) bootstrapFileResult {
	res := bootstrapFileResult{Filed: []string{}}
	if pid == "" {
		res.Err = "project is not mapped to a board — analysis recorded, nothing filed"
		return res
	}
	if len(gaps) == 0 {
		return res // baseline met — nothing to file, and no board write needed
	}

	// The lanes and the type — both fail closed.
	raw, err := b.get("/api/v1/projects/" + pid + "/task-statuses")
	if err != nil {
		res.Err = "board read failed (task statuses): " + err.Error()
		return res
	}
	statuses, ok := decodeBoardItems(raw)
	if !ok {
		res.Err = "board read failed (task statuses: bad body)"
		return res
	}
	todoID, doneID := "", ""
	for _, s := range statuses {
		switch s.Category {
		case "todo":
			todoID = s.ID
		case "done":
			doneID = s.ID
		}
	}
	if todoID == "" {
		res.Err = "board has no Todo lane — nothing filed"
		return res
	}
	raw, err = b.get("/api/v1/projects/" + pid + "/task-types")
	if err != nil {
		res.Err = "board read failed (task types): " + err.Error()
		return res
	}
	types, ok := decodeBoardItems(raw)
	if !ok {
		res.Err = "board read failed (task types: bad body)"
		return res
	}
	taskTypeID := ""
	for _, t := range types {
		if t.Name == "Task" {
			taskTypeID = t.ID
		}
	}
	if taskTypeID == "" {
		res.Err = "board has no Task type — nothing filed"
		return res
	}

	// The sprint (ensure-if-missing), then the existing tasks — the read
	// that decides dedupe. A failure here files nothing: a blind create
	// would duplicate what a failed read could not see.
	sprintID, err := bootstrapEnsureSprint(b, pid)
	if err != nil {
		res.Err = "maintenance sprint: " + err.Error()
		return res
	}
	raw, err = b.get("/api/v1/projects/" + pid + "/tasks?sprint_id=" + sprintID + "&page_size=200")
	if err != nil {
		res.Err = "board read failed (existing tasks) — unknown is not empty, nothing filed"
		return res
	}
	tasks, ok := bsDecodeTasks(raw)
	if !ok {
		res.Err = "board read failed (existing tasks: bad body)"
		return res
	}
	// The open-task fingerprints, keyed "<slug>:<prereq>" (the marker
	// without its "BOOT-FP: " prefix). Done tasks are closed history: a
	// prerequisite whose task was closed and whose gap re-emerged re-files —
	// a fresh task, never a resurrection of the old one.
	openFP := map[string]string{}
	for _, t := range tasks {
		if doneID != "" && t.StatusID == doneID {
			continue
		}
		text := bootstrapDescText(t.Description)
		i := strings.Index(text, bsFingerprintPrefix)
		if i < 0 {
			continue
		}
		fp := text[i+len(bsFingerprintPrefix):]
		if j := strings.IndexAny(fp, " \t\n"); j >= 0 {
			fp = fp[:j]
		}
		if fp != "" {
			if _, dup := openFP[fp]; !dup {
				openFP[fp] = t.ID
			}
		}
	}

	for _, g := range gaps {
		key := contextSlug(dir) + ":" + g.Prereq
		if id, hit := openFP[key]; hit {
			// Suppress — no board comment: the scan runs daily and would
			// spam the thread. The open task IS the record.
			res.Deduped++
			res.Filed = append(res.Filed, id)
			continue
		}
		body := bsCreateTask{
			ProjectID:   pid,
			Title:       bootstrapTaskTitle(stack, g),
			Description: json.RawMessage(bootstrapGapDescription(dir, stack, g, profilePath)),
			StatusID:    todoID,
			TaskTypeID:  taskTypeID,
			SprintID:    sprintID,
			Importance:  bsFileImportance,
			Tags:        []string{bsFileTag},
		}
		raw, err := b.post("/api/v1/projects/"+pid+"/tasks", body)
		if err != nil {
			res.Err = "task create failed (" + g.Prereq + "): " + err.Error()
			return res
		}
		var r bsIDResponse
		if json.Unmarshal([]byte(raw), &r) != nil || !r.Success || r.Data.ID == "" {
			res.Err = "task create failed (" + g.Prereq + ": bad response body)"
			return res
		}
		res.Created++
		res.Filed = append(res.Filed, r.Data.ID)
	}
	return res
}

// ---------------------------------------------------------------------------
// the scan pass — every mapped project, per-project degrade
// ---------------------------------------------------------------------------

// bootstrapStatePath is the one-shot face's state file location, shared by
// both faces so the scan reads what the manual run wrote.
func bootstrapStatePath(c cfg, dir string) string {
	return filepath.Join(c.LCState, "bootstrap", contextSlug(dir)+".json")
}

// bootstrapOutcome is one project's line in the scan's report.
type bootstrapOutcome struct {
	Dir      string   `json:"project"`
	Stack    string   `json:"stack,omitempty"`
	Verdict  string   `json:"verdict,omitempty"`
	Analyzed bool     `json:"analyzed"`
	Gaps     int      `json:"gaps,omitempty"`
	Created  int      `json:"filed_created,omitempty"`
	Deduped  int      `json:"filed_deduped,omitempty"`
	Filed    []string `json:"filed_tasks,omitempty"`
	// FindingsRecorded counts the audit-store findings this pass wrote for
	// the project (created + updated + closed) — LOCA-280: the scan records
	// one finding per open gap beside the board tasks it files.
	FindingsRecorded int    `json:"findings_recorded,omitempty"`
	Err              string `json:"error,omitempty"`
	Note             string `json:"note,omitempty"`
}

// bootstrapScanPass walks every project in the board map, analyzes the ones
// that are due, files their gaps and records the outcome. The map is the
// project set (the operator-managed board map — WATCH_SCAN_DIRS is the
// watcher's, not this pass's). A missing or unparsable map yields no
// outcomes: the caller says so plainly.
func bootstrapScanPass(c cfg) []bootstrapOutcome {
	raw, err := os.ReadFile(c.BoardMap)
	if err != nil {
		return nil
	}
	var mapped map[string]string
	if json.Unmarshal(raw, &mapped) != nil {
		return nil
	}
	dirs := make([]string, 0, len(mapped))
	for d := range mapped {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs) // deterministic report order
	sc := bootstrapLoadScanConf()
	out := make([]bootstrapOutcome, 0, len(dirs))
	for _, dir := range dirs {
		out = append(out, bootstrapScanProject(c, sc, dir, mapped[dir]))
	}
	return out
}

// bootstrapSyncIntoOutcome syncs the project's audit findings (LOCA-280) and
// records the count on the outcome. A sync failure degrades into the outcome
// instead of aborting the pass — the scan's per-project degradation discipline
// covers the findings writer too. filedTasks is gap-aligned on the happy
// path; nil wherever no filing happened this pass (the finding then carries
// no task until a pass files one).
func bootstrapSyncIntoOutcome(c cfg, o *bootstrapOutcome, dir string, st bootstrapState, filedTasks []string) {
	res, err := bootstrapSyncFindings(c, dir, st, filedTasks)
	if err != nil {
		if o.Err == "" {
			o.Err = "findings sync failed: " + err.Error()
		} else {
			o.Note += "; findings sync failed: " + err.Error()
		}
		return
	}
	o.FindingsRecorded = res.Created + res.Updated + res.Closed
}

// bootstrapScanProject is one project's slice of the pass: freshness skip,
// analysis, state write, filing — each step degrading into the outcome
// instead of aborting the pass.
func bootstrapScanProject(c cfg, sc bootstrapScanConf, dir, pid string) bootstrapOutcome {
	o := bootstrapOutcome{Dir: dir}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		o.Note = "directory missing — skipped"
		return o
	}
	statePath := bootstrapStatePath(c, dir)

	// Freshness: a state file analyzed within the stale window skips the
	// project entirely — analysis AND filing. StaleDays <= 0 disables the
	// skip (analyze every pass); an unparsable timestamp re-analyzes.
	if sc.StaleDays > 0 {
		if raw, err := os.ReadFile(statePath); err == nil {
			var old bootstrapState
			if json.Unmarshal(raw, &old) == nil && old.AnalyzedAt != "" {
				if ts, err := time.Parse(time.RFC3339, old.AnalyzedAt); err == nil {
					age := time.Since(ts)
					if age < time.Duration(sc.StaleDays)*24*time.Hour {
						o.Note = fmt.Sprintf("fresh — analyzed %s (%.0fh ago), stale after %dd",
							old.AnalyzedAt, age.Hours(), sc.StaleDays)
						return o
					}
				}
			}
		}
	}

	rep := bootstrapAnalyze(dir)
	st := bootstrapStateFor(dir, rep)
	st.Profile = bootstrapProfileFor(rep.Stack)
	o.Stack, o.Verdict, o.Gaps = rep.Stack, rep.Verdict, len(rep.Gaps)
	if err := bootstrapSaveState(statePath, st); err != nil {
		o.Err = "state write failed: " + err.Error()
		return o
	}

	if pid == "" {
		// The unmapped shape (unmappedSkip's rule): the analysis is still
		// recorded — the operator can see the gap — but there is no board
		// to file against. The findings still record the gap (the audit
		// faces are the operator's view even without a board).
		o.Analyzed = true
		o.Note = "unmapped — analysis recorded, nothing filed"
		bootstrapSyncIntoOutcome(c, &o, dir, st, nil)
		return o
	}

	b, err := bootstrapBoardFor(c)
	if err != nil {
		o.Analyzed = true
		o.Err = "board unavailable — " + err.Error()
		bootstrapSyncIntoOutcome(c, &o, dir, st, nil)
		return o
	}
	res := bootstrapFileGaps(b, pid, dir, rep.Stack, rep.Gaps, st.Profile)
	o.Analyzed = true
	o.Created, o.Deduped, o.Filed = res.Created, res.Deduped, res.Filed
	if res.Err != "" {
		o.Err = res.Err
		// Partial filing cannot be gap-aligned — the findings record the
		// gaps without tasks this round; the next clean pass links them.
		bootstrapSyncIntoOutcome(c, &o, dir, st, nil)
		return o
	}
	st.FiledTasks = res.Filed
	if err := bootstrapSaveState(statePath, st); err != nil {
		o.Err = "state write failed: " + err.Error()
	}
	bootstrapSyncIntoOutcome(c, &o, dir, st, res.Filed)
	return o
}

// ---------------------------------------------------------------------------
// the timer wiring — the idle gate and the pass lock, the audit's shape
// ---------------------------------------------------------------------------

// bootstrapTryPassLock acquires the pass lock NON-BLOCKING in the bootstrap
// state dir — one file serialises every pass, and the kernel drops the lock
// if the process dies (the audit's discipline; its own lock file is the
// audit's, not this pass's).
func bootstrapTryPassLock(c cfg) (func(), error) {
	dir := filepath.Join(c.LCState, "bootstrap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("bootstrap: cannot create the state dir: %v", err)
	}
	lockPath := filepath.Join(dir, ".pass.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: cannot open the pass lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another bootstrap pass holds the pass lock (%s) — two passes never overlap; try again shortly", lockPath)
	}
	return func() { f.Close() }, nil
}

// bootstrapTimerCore is the timer's wait-for-idle seam: the audit's bounded
// retry window with the bootstrap conf's knobs, testable with injected
// deps. check returns the pass-lock hold with an empty reason when the box
// is ready; nil + a reason when it is not. onDefer, when non-nil, records
// each busy-box deferral (reason + the next retry time) — the journal line
// and state write the caller supplies, the audit scheduler's onDefer exactly,
// so a deferred pass is never silent (LOCA-283).
func bootstrapTimerCore(sc bootstrapScanConf, start time.Time,
	check func() (func(), string), sleep func(time.Duration), now func() time.Time,
	onDefer func(reason string, next time.Time)) (func(), string) {
	return auditWaitForIdle(auditWaitDeps{check: check, sleep: sleep, now: now, onDefer: onDefer},
		sc.RetryMin, sc.RetryWindowMin, start)
}

// bootstrapScanScheduled is the timer entry (`agenty bootstrap scan
// --timer`): wait for an idle box inside the bounded window, hold the pass
// lock for the whole pass, then run it. A skip is honest and says why — the
// next fire retries.
func bootstrapScanScheduled(c cfg, jsonOut bool) {
	sc := bootstrapLoadScanConf()
	got, reason := bootstrapTimerCore(sc, time.Now(),
		func() (func(), string) {
			idle, why := auditBoxIdle(c, auditSchedulerConf{IdleSamples: sc.IdleSamples})
			if !idle {
				return nil, why
			}
			hold, err := bootstrapTryPassLock(c)
			if err != nil {
				return nil, err.Error()
			}
			return hold, ""
		},
		time.Sleep, time.Now,
		// One record per deferral — the journal line and the state write,
		// the audit scheduler's onDefer exactly (LOCA-283). A busy box used
		// to defer in silence until the window expired, so a long-"activating"
		// bootstrap service left no evidence in journal or state files.
		func(reason string, next time.Time) {
			bootstrapSaveSchedState(c, bootstrapSchedPass{
				Kind: "timer", Outcome: "deferred",
				At:     time.Now().UTC().Format(time.RFC3339),
				Reason: reason,
			})
			fmt.Fprintf(os.Stderr, "agenty bootstrap scan --timer: box not ready (%s) — retrying at %s\n",
				reason, next.Format(time.RFC3339))
		})
	if got == nil {
		bootstrapSaveSchedState(c, bootstrapSchedPass{
			Kind: "timer", Outcome: "skipped",
			At:     time.Now().UTC().Format(time.RFC3339),
			Reason: reason + " — retry window exhausted",
		})
		fmt.Printf("agenty bootstrap scan --timer: skipped — %s\n", reason)
		return
	}
	defer got()
	runBootstrapScan(c, jsonOut)
}

// ---------------------------------------------------------------------------
// the scheduler state — bootstrap/scheduler.json (LOCA-283)
// ---------------------------------------------------------------------------

// bootstrapSchedPass is one recorded timer outcome: what ran (timer), how it
// ended (deferred|skipped), when, and why. The deferral HISTORY lives in the
// journal (one line per deferral); this file holds only the LAST pass — the
// audit scheduler's scheduler.json shape, mirrored here so an investigator
// (and `agenty bootstrap --status`) can see the last deferral or skip.
type bootstrapSchedPass struct {
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	At      string `json:"at"`
	Reason  string `json:"reason,omitempty"`
}

// bootstrapSchedState is the whole state file — the last pass is the record.
type bootstrapSchedState struct {
	UpdatedAt string             `json:"updated_at"`
	Last      bootstrapSchedPass `json:"last"`
}

// bootstrapSchedStatePath is the scheduler state file — beside the per-project
// state files, named so the status scan skips it (it is the timer's record,
// never a project row).
func bootstrapSchedStatePath(c cfg) string {
	return filepath.Join(c.LCState, "bootstrap", "scheduler.json")
}

// bootstrapLoadSchedState reads the state; a missing or corrupt file is "no
// pass recorded yet", never a death.
func bootstrapLoadSchedState(c cfg) bootstrapSchedState {
	raw, err := os.ReadFile(bootstrapSchedStatePath(c))
	if err != nil {
		return bootstrapSchedState{}
	}
	var s bootstrapSchedState
	if err := json.Unmarshal(raw, &s); err != nil {
		return bootstrapSchedState{}
	}
	return s
}

// bootstrapSaveSchedState writes the state atomically (tmp+rename — the
// audit's discipline): a defer loop recording every retry must never leave a
// half-written file for --status to read. A failed write never breaks the
// surrounding pass (the record's own hygiene rule).
func bootstrapSaveSchedState(c cfg, last bootstrapSchedPass) {
	s := bootstrapSchedState{UpdatedAt: time.Now().UTC().Format(time.RFC3339), Last: last}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Join(c.LCState, "bootstrap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	path := bootstrapSchedStatePath(c)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return
	}
	os.Rename(tmp, path)
}

// ---------------------------------------------------------------------------
// the faces — scan (manual + timer) and --status
// ---------------------------------------------------------------------------

// runBootstrapScan is the scan's report: one line per project, or the JSON
// outcomes with --json. It returns the outcomes so a caller (and the tests)
// can assert on the pass without re-running it.
func runBootstrapScan(c cfg, jsonOut bool) []bootstrapOutcome {
	outcomes := bootstrapScanPass(c)
	if jsonOut {
		b, _ := json.MarshalIndent(outcomes, "", "  ")
		fmt.Println(string(b))
		return outcomes
	}
	if len(outcomes) == 0 {
		fmt.Println("agenty bootstrap scan — no mapped projects (board map missing or empty)")
		return outcomes
	}
	fmt.Printf("agenty bootstrap scan — %d project(s)\n", len(outcomes))
	for _, o := range outcomes {
		line := "  " + o.Dir
		if o.Stack != "" {
			line += " — " + o.Stack
		}
		switch {
		case o.Err != "":
			line += " — ERROR: " + o.Err
		case !o.Analyzed:
			line += " — " + o.Note
		default:
			line += fmt.Sprintf(" — %s — %d gap(s) — %d filed, %d deduped",
				o.Verdict, o.Gaps, o.Created, o.Deduped)
		}
		if o.FindingsRecorded > 0 {
			// The audit store is the durable record beside the board tasks
			// (LOCA-280): say what the pass recorded there, too.
			line += fmt.Sprintf(" — %d finding(s) recorded", o.FindingsRecorded)
		}
		fmt.Println(line)
	}
	return outcomes
}

// bootstrapStatusRow is one project's row in the status table.
type bootstrapStatusRow struct {
	Dir        string `json:"project"`
	Stack      string `json:"stack"`
	Verdict    string `json:"verdict"`
	Gaps       int    `json:"gaps"`
	Filed      int    `json:"filed"`
	AnalyzedAt string `json:"analyzed_at"`
}

// bootstrapStatusRows reads every recorded state file — the table's source.
// A corrupt or unreadable file is skipped, never fatal: the table shows what
// is knowable.
func bootstrapStatusRows(c cfg) []bootstrapStatusRow {
	dir := filepath.Join(c.LCState, "bootstrap")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var rows []bootstrapStatusRow
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		// scheduler.json is the timer's own state record (LOCA-283), not a
		// project — the table shows projects, never the scheduler.
		if e.Name() == "scheduler.json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var st bootstrapState
		if json.Unmarshal(raw, &st) != nil {
			continue
		}
		d := st.Project
		if d == "" {
			d = strings.TrimSuffix(e.Name(), ".json")
		}
		rows = append(rows, bootstrapStatusRow{
			Dir: d, Stack: st.Stack, Verdict: st.Verdict,
			Gaps: len(st.Gaps), Filed: len(st.FiledTasks),
			AnalyzedAt: st.AnalyzedAt,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Dir < rows[j].Dir })
	return rows
}

// bootstrapStatus renders the decision table: every recorded project with
// its stack, verdict, gap and filed counts, and when it was last analyzed.
func bootstrapStatus(c cfg, jsonOut bool) {
	rows := bootstrapStatusRows(c)
	if jsonOut {
		b, _ := json.MarshalIndent(rows, "", "  ")
		fmt.Println(string(b))
		return
	}
	if len(rows) == 0 {
		fmt.Println("agenty bootstrap — no bootstrap state yet")
		fmt.Println("run `agenty bootstrap <dir>` for one project, or `agenty bootstrap scan` for every mapped project")
		return
	}
	fmt.Println("agenty bootstrap — status")
	fmt.Printf("%-44s %-8s %-13s %-5s %-5s %s\n", "project", "stack", "verdict", "gaps", "filed", "analyzed (UTC)")
	for _, r := range rows {
		fmt.Printf("%-44s %-8s %-13s %-5d %-5d %s\n",
			r.Dir, r.Stack, r.Verdict, r.Gaps, r.Filed, r.AnalyzedAt)
	}
}
