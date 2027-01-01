package main

// LOCA-280 (story LOCA-273 outcome 4, docs/PLAN-bootstrap-autosetup.md
// §4.4) — unit tests for the bootstrap area of the audit findings store and
// its faces:
//
//  1. the ingest enum takes "bootstrap" and refuses anything else (old
//     findings stay valid — the vocabulary only grows);
//  2. the finding id is a deterministic safe name per project per prereq;
//  3. the writer's lifecycle: one finding per open gap, the detail carries
//     the evidence and the filed task once filed, a re-sync updates in place
//     (never duplicates), a dismissal is recorded and never argued with, a
//     closed gap resolves its finding as applied and a reopened gap brings
//     it back as new;
//  4. the scan pass records the findings with the filed task ids;
//  5. the panel's bootstrap status endpoint feeds the dashboard's baseline
//     card (doop frame 64): rows + summary from the state store.
//
// Hermetic like the rest of the suite: throwaway HOMEs and state dirs, the
// fake board's httptest server, fixture projects in t.TempDir(). Nothing
// here touches the live install, the running watcher or real credentials.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 1. the enum
// ---------------------------------------------------------------------------

func TestBootstrapAuditAreaIngest(t *testing.T) {
	if !inList(auditAreas, "bootstrap") {
		t.Fatalf("auditAreas must carry bootstrap, got %v", auditAreas)
	}
	// The old vocabulary stays valid — a growing enum must not retire a
	// dialect the store already holds.
	for _, a := range []string{"prompts", "watchers", "flows", "endpoints", "config", "engine", "repo", "mcp"} {
		if !inList(auditAreas, a) {
			t.Errorf("area %q must stay valid, got %v", a, auditAreas)
		}
	}
	// Ingest is still strict: an unknown area is refused with a reason.
	base := auditFinding{
		ID: "x1", ScanID: "s1",
		TS:       time.Now().UTC().Format(time.RFC3339),
		Severity: "warning", Title: "t", Status: "new",
	}
	base.Area = "bootstrap"
	if err := auditValidateFinding(base); err != nil {
		t.Errorf("a bootstrap finding must ingest: %v", err)
	}
	base.Area = "bogus"
	if err := auditValidateFinding(base); err == nil {
		t.Errorf("an unknown area must still be refused")
	}
}

// ---------------------------------------------------------------------------
// 2. the id
// ---------------------------------------------------------------------------

func TestBootstrapAuditFindingID(t *testing.T) {
	id := bootstrapFindingID("/home/i/work/ais server", "coverage")
	if !auditSafeName(id) {
		t.Errorf("id %q is not a safe name (letters, digits . _ -, first char alphanumeric)", id)
	}
	if strings.Contains(id, "/") {
		t.Errorf("id %q must carry no separators", id)
	}
	if bootstrapFindingID("/home/i/work/ais server", "coverage") != id {
		t.Errorf("the id must be deterministic per dir+prereq")
	}
	if bootstrapFindingID("/home/i/work/ais server", "lint") == id {
		t.Errorf("different prereqs must get different ids")
	}
	if bootstrapFindingID("/home/i/work/other", "coverage") == id {
		t.Errorf("different dirs must get different ids")
	}
	// A path-shaped dir must not smuggle separators or traversal into an id
	// that doubles as a store key, and the id stays within the 128-byte cap.
	long := "/" + strings.Repeat("deep/", 60)
	if got := bootstrapFindingID(long, "coverage"); len(got) > 128 || !auditSafeName(got) {
		t.Errorf("id %q (len %d) must stay safe and within 128 bytes", got, len(got))
	}
}

// ---------------------------------------------------------------------------
// 3. the writer's lifecycle
// ---------------------------------------------------------------------------

// bsAuditCfg is a cfg whose whole state dir is a throwaway — the writer's
// only dependency is the audit store under it.
func bsAuditCfg(t *testing.T) cfg {
	t.Helper()
	return cfg{LCState: t.TempDir()}
}

// bsAuditGaps is the two-gap fixture state the lifecycle drives.
func bsAuditGaps() []bootstrapGap {
	return []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsAbsent, Evidence: "no jacoco coverage config"},
		{Prereq: "lint", Label: "Lint", Status: bsNotEnforced, Evidence: "no checkstyle/pmd/spotbugs wiring"},
	}
}

func bsLoadBootstrapFindings(t *testing.T, c cfg) []auditFinding {
	t.Helper()
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		t.Fatalf("loading the store: %v", err)
	}
	var out []auditFinding
	for _, f := range findings {
		if f.Area == "bootstrap" {
			out = append(out, f)
		}
	}
	return out
}

func bsFindBootstrap(t *testing.T, c cfg, id string) auditFinding {
	t.Helper()
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		t.Fatalf("loading the store: %v", err)
	}
	for _, f := range findings {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no finding with id %q in the store", id)
	return auditFinding{}
}

func TestBootstrapAuditSyncLifecycle(t *testing.T) {
	c := bsAuditCfg(t)
	dir := "/home/i/work/aiserver"
	gaps := bsAuditGaps()
	st := bootstrapState{Project: dir, Stack: "gradle", Verdict: bsVerdictGaps, Gaps: gaps}
	idCoverage := bootstrapFindingID(dir, "coverage")
	idLint := bootstrapFindingID(dir, "lint")

	// (a) the first sync records one finding per open gap: new, warning,
	// the detail carries the evidence AND the filed task.
	res, err := bootstrapSyncFindings(c, dir, st, []string{"t-1", "t-2"})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if res.Created != 2 || res.Updated != 0 || res.Closed != 0 {
		t.Fatalf("first sync = %+v, want 2 created", res)
	}
	fc := bsFindBootstrap(t, c, idCoverage)
	if fc.Severity != "warning" || fc.Status != "new" || fc.ScanID != "bootstrap" {
		t.Errorf("coverage finding = %+v, want warning/new/bootstrap", fc)
	}
	if fc.Task != "t-1" {
		t.Errorf("coverage finding task = %q, want t-1", fc.Task)
	}
	if !strings.Contains(fc.Detail, "no jacoco coverage config") || !strings.Contains(fc.Detail, "t-1") {
		t.Errorf("coverage detail = %q, want evidence + filed task", fc.Detail)
	}
	if !strings.Contains(fc.Title, "Coverage floor") || !strings.Contains(fc.Title, "aiserver") {
		t.Errorf("coverage title = %q, want the prereq label + the project", fc.Title)
	}

	// (b) a re-sync with the same content changes nothing — one finding per
	// project per open gap, never a duplicate; a seen finding stays seen.
	if _, err := auditSetStatus(c, idCoverage, "seen"); err != nil {
		t.Fatal(err)
	}
	res, err = bootstrapSyncFindings(c, dir, st, []string{"t-1", "t-2"})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Closed != 0 {
		t.Errorf("identical re-sync = %+v, want no changes", res)
	}
	if got := len(bsLoadBootstrapFindings(t, c)); got != 2 {
		t.Errorf("store holds %d bootstrap findings after a re-sync, want 2", got)
	}
	if fc := bsFindBootstrap(t, c, idCoverage); fc.Status != "seen" {
		t.Errorf("a seen finding must stay seen across a re-sync, got %q", fc.Status)
	}

	// (c) a dismissal is recorded, not argued with: the finding keeps its
	// status and its content across a re-sync that still sees the gap.
	if _, err := auditSetStatus(c, idLint, "dismissed"); err != nil {
		t.Fatal(err)
	}
	detailBefore := bsFindBootstrap(t, c, idLint).Detail
	res, err = bootstrapSyncFindings(c, dir, st, []string{"t-1", "t-2"})
	if err != nil {
		t.Fatalf("third sync: %v", err)
	}
	fl := bsFindBootstrap(t, c, idLint)
	if fl.Status != "dismissed" || fl.Detail != detailBefore {
		t.Errorf("a dismissed finding must be left alone, got %+v", fl)
	}
	if res.Updated != 0 {
		t.Errorf("re-sync updated %d findings, want 0 (the dismissal is final)", res.Updated)
	}

	// (d) a gap that closed resolves its finding as applied; the dismissed
	// one stays dismissed; the still-open one keeps its status.
	stOpen := bootstrapState{Project: dir, Stack: "gradle", Verdict: bsVerdictGaps, Gaps: gaps[:1]}
	res, err = bootstrapSyncFindings(c, dir, stOpen, []string{"t-1"})
	if err != nil {
		t.Fatalf("gap-closed sync: %v", err)
	}
	if res.Closed != 1 {
		t.Errorf("gap-closed sync = %+v, want 1 closed", res)
	}
	if got := bsFindBootstrap(t, c, idLint); got.Status != "dismissed" {
		t.Errorf("the dismissed finding must stay dismissed, got %q", got.Status)
	}
	if got := bsFindBootstrap(t, c, idCoverage); got.Status != "seen" {
		t.Errorf("the still-open finding must stay seen, got %q", got.Status)
	}

	// (e) a gap that re-emerges after its task closed comes back as new —
	// the regression is fresh information (the board re-files the same way).
	stBoth := bootstrapState{Project: dir, Stack: "gradle", Verdict: bsVerdictGaps, Gaps: gaps}
	if _, err := bootstrapSyncFindings(c, dir, stBoth, []string{"t-1", "t-2"}); err != nil {
		t.Fatal(err)
	}
	if got := bsFindBootstrap(t, c, idLint); got.Status != "new" {
		t.Errorf("a reopened gap must bring its finding back as new, got %q", got.Status)
	}

	// (f) an id another area already holds must not be overwritten or
	// duplicated — the store stays parseable and the gap simply goes without
	// a finding this round.
	c2 := bsAuditCfg(t)
	clashID := bootstrapFindingID(dir, "coverage")
	clash := auditFinding{
		ID: clashID, ScanID: "scan-fixture", TS: "2026-12-29T08:00:00Z",
		Area: "config", Severity: "info", Title: "a config finding",
		Detail: "d", Action: auditAction{Text: "a"}, Status: "new",
	}
	if err := auditAppendFinding(c2, clash); err != nil {
		t.Fatal(err)
	}
	res, err = bootstrapSyncFindings(c2, dir, st, []string{"t-1", "t-2"})
	if err != nil {
		t.Fatalf("clash sync: %v", err)
	}
	if res.Created != 1 {
		t.Errorf("clash sync = %+v, want only the lint finding created", res)
	}
	all, _, err := auditLoadFindings(c2)
	if err != nil {
		t.Fatalf("store unreadable after a clash: %v", err)
	}
	n := 0
	for _, f := range all {
		if f.ID == clashID {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the clashing id appears %d times, want exactly 1 (the config finding)", n)
	}
}

func TestBootstrapAuditSyncSeverityAndGateLess(t *testing.T) {
	c := bsAuditCfg(t)
	dir := "/home/i/work/linux-phone"
	gaps := bsAuditGaps()
	st := bootstrapState{Project: dir, Stack: "shell", Verdict: bsVerdictGateLess, Gaps: gaps}
	if _, err := bootstrapSyncFindings(c, dir, st, []string{"t-1", "t-2"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		bootstrapFindingID(dir, "coverage"),
		bootstrapFindingID(dir, "lint"),
	} {
		if got := bsFindBootstrap(t, c, id); got.Severity != "error" {
			t.Errorf("a gate-less project's finding %s = %q, want error", id, got.Severity)
		}
	}
}

// ---------------------------------------------------------------------------
// 4. the scan pass records the findings
// ---------------------------------------------------------------------------

func TestBootstrapAuditScanIntegration(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{dir: "p1"})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	// The scan runs once, through its report face: the outcomes come back for
	// assertion and the report is captured for its findings mention.
	rp, wp, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = wp
	outcomes := runBootstrapScan(c, false)
	wp.Close()
	os.Stdout = old
	out, err := io.ReadAll(rp)
	rp.Close()
	if err != nil {
		t.Fatal(err)
	}

	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v, want one project", outcomes)
	}
	o := outcomes[0]
	if o.Err != "" || o.Gaps != 6 || o.Created != 6 {
		t.Fatalf("outcome = %+v, want a clean 6-gap analysis", o)
	}
	if o.FindingsRecorded != 6 {
		t.Errorf("outcome = %+v, want 6 findings recorded", o)
	}
	if !strings.Contains(string(out), "finding") {
		t.Errorf("scan report must mention the recorded findings:\n%s", string(out))
	}

	st := bsLoadState(t, c, dir)
	findings := bsLoadBootstrapFindings(t, c)
	if len(findings) != 6 {
		t.Fatalf("store holds %d bootstrap findings, want 6", len(findings))
	}
	// Every finding carries its filed task and detection evidence.
	byTask := map[string]bool{}
	for _, f := range findings {
		if f.Task == "" {
			t.Errorf("finding %q carries no filed task", f.ID)
		}
		byTask[f.Task] = true
		if f.Detail == "" || f.Severity != "warning" {
			t.Errorf("finding %q = %+v, want a detail + warning severity", f.ID, f)
		}
	}
	for _, tid := range st.FiledTasks {
		if !byTask[tid] {
			t.Errorf("filed task %s has no finding", tid)
		}
	}
}

// ---------------------------------------------------------------------------
// 5. the panel endpoint behind the dashboard's baseline card
// ---------------------------------------------------------------------------

func TestBootstrapAuditStatusEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := cfg{LCState: filepath.Join(home, ".local", "state", "agenty")}
	now := time.Now().UTC().Format(time.RFC3339)

	// Three recorded projects: met, gaps, gate-less — the summary counts
	// each verdict once (frame 64's stat cards).
	verdicts := map[string]string{
		"/home/i/work/alpha":       bsVerdictBaselineMet,
		"/home/i/work/beta":        bsVerdictGaps,
		"/home/i/work/linux-phone": bsVerdictGateLess,
	}
	for dir, verdict := range verdicts {
		st := bootstrapState{
			Project: dir, Stack: "gradle", Verdict: verdict,
			AnalyzedAt: now,
		}
		if verdict != bsVerdictBaselineMet {
			st.Gaps = []bootstrapGap{{Prereq: "coverage"}}
			st.FiledTasks = []string{"t-1"}
		}
		if err := bootstrapSaveState(bootstrapStatePath(c, dir), st); err != nil {
			t.Fatal(err)
		}
	}

	p := &panel{}
	rec := httptest.NewRecorder()
	p.handleBootstrapStatusGet(rec, httptest.NewRequest(http.MethodGet, "/api/bootstrap/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var doc struct {
		OK      bool                 `json:"ok"`
		Rows    []bootstrapStatusRow `json:"rows"`
		Summary map[string]int       `json:"summary"`
		State   string               `json:"state_dir"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("bad body: %v (%s)", err, rec.Body.String())
	}
	if !doc.OK || len(doc.Rows) != 3 {
		t.Fatalf("doc = %+v, want ok + 3 rows", doc)
	}
	if doc.Summary["projects"] != 3 || doc.Summary["baseline_met"] != 1 ||
		doc.Summary["setup_open"] != 1 || doc.Summary["needs_decision"] != 1 {
		t.Errorf("summary = %v, want 3/1/1/1", doc.Summary)
	}
	if doc.State != filepath.Join(c.LCState, "bootstrap") {
		t.Errorf("state_dir = %q", doc.State)
	}
	// Rows carry what the card renders per project.
	for _, row := range doc.Rows {
		if row.Dir == "" || row.Verdict == "" || row.AnalyzedAt == "" {
			t.Errorf("row = %+v, want project + verdict + analyzed_at", row)
		}
	}

	// An empty store answers with an empty table — never an error, never a
	// fabricated row.
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	rec2 := httptest.NewRecorder()
	p.handleBootstrapStatusGet(rec2, httptest.NewRequest(http.MethodGet, "/api/bootstrap/status", nil))
	var doc2 struct {
		OK   bool                 `json:"ok"`
		Rows []bootstrapStatusRow `json:"rows"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &doc2); err != nil {
		t.Fatalf("empty-store body: %v", err)
	}
	if !doc2.OK || len(doc2.Rows) != 0 {
		t.Errorf("empty store = %+v, want ok + 0 rows", doc2)
	}
}
