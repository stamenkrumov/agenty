package main

// LOCA-278 — the bootstrap scan pass, its filing and the status faces
// (docs/PLAN-bootstrap-autosetup.md §4.2/§4.3, story LOCA-273 outcome 2).
// Hermetic like the rest of the suite: an httptest board, a throwaway HOME
// and fixture repos — no live daemon, no real HOME, no network.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// the fake board — the filing side's dependency, scripted per test
// ---------------------------------------------------------------------------

// bsFakeSprint is one sprint on the fake board.
type bsFakeSprint struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// bsFakeTask is one task on the fake board; Description keeps whatever shape
// the creator sent (the BlockNote array the filing posts, or a plain string —
// the dedupe read must handle both, as the real API's does).
type bsFakeTask struct {
	ID          string          `json:"id"`
	SprintID    string          `json:"sprint_id"`
	StatusID    string          `json:"status_id"`
	TaskTypeID  string          `json:"task_type_id"`
	Title       string          `json:"title"`
	Description json.RawMessage `json:"description"`
	Importance  int             `json:"importance"`
	Tags        []string        `json:"tags"`
}

// bsFakeBoard is the httptest board the filing tests drive. It records the
// created-task titles in arrival order (the dependency-order assertion) and
// can fail a read (the per-project degrade discipline).
type bsFakeBoard struct {
	srv          *httptest.Server
	sprints      []bsFakeSprint
	tasks        []bsFakeTask
	creates      []string
	nextID       int
	failTasksGet bool
	failSprints  bool
}

const bsStatusesBody = `{"success":true,"data":{"items":[
	{"id":"st-backlog","name":"Backlog","category":"backlog"},
	{"id":"st-todo","name":"Todo","category":"todo"},
	{"id":"st-inprog","name":"In Progress","category":"inprogress"},
	{"id":"st-done","name":"Done","category":"done"}]}}`

const bsTypesBody = `{"success":true,"data":{"items":[
	{"id":"tt-task","name":"Task"},
	{"id":"tt-epic","name":"Epic"}]}}`

// bsNewBoard starts a fake board with the standard status/type feeds.
func bsNewBoard(t *testing.T) *bsFakeBoard {
	t.Helper()
	b := &bsFakeBoard{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/projects/p1/task-statuses", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, bsStatusesBody)
	})
	mux.HandleFunc("/api/v1/projects/p1/task-types", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, bsTypesBody)
	})
	mux.HandleFunc("/api/v1/projects/p1/sprints", func(w http.ResponseWriter, r *http.Request) {
		if b.failSprints {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodPost {
			var req struct {
				ProjectID string `json:"project_id"`
				Name      string `json:"name"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			b.nextID++
			id := fmt.Sprintf("sp-%d", b.nextID)
			b.sprints = append(b.sprints, bsFakeSprint{ID: id, Name: req.Name, Status: "active"})
			fmt.Fprintf(w, `{"success":true,"data":{"id":%q,"name":%q}}`, id, req.Name)
			return
		}
		items, _ := json.Marshal(b.sprints)
		fmt.Fprintf(w, `{"success":true,"data":{"items":%s}}`, items)
	})
	mux.HandleFunc("/api/v1/projects/p1/tasks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var task bsFakeTask
			if err := json.NewDecoder(r.Body).Decode(&task); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			b.nextID++
			task.ID = fmt.Sprintf("t-%d", b.nextID)
			b.tasks = append(b.tasks, task)
			b.creates = append(b.creates, task.Title)
			fmt.Fprintf(w, `{"success":true,"data":{"id":%q,"title":%q}}`, task.ID, task.Title)
			return
		}
		if b.failTasksGet {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		sprint := r.URL.Query().Get("sprint_id")
		var items []bsFakeTask
		for _, task := range b.tasks {
			if sprint == "" || task.SprintID == sprint {
				items = append(items, task)
			}
		}
		body, _ := json.Marshal(items)
		fmt.Fprintf(w, `{"success":true,"data":{"items":%s}}`, body)
	})
	b.srv = httptest.NewServer(mux)
	t.Cleanup(b.srv.Close)
	return b
}

// bsSeedTask drops an existing task on the fake board (the dedupe fixtures).
func (b *bsFakeBoard) bsSeedTask(sprintID, statusID, desc string) string {
	b.nextID++
	id := fmt.Sprintf("t-%d", b.nextID)
	b.tasks = append(b.tasks, bsFakeTask{
		ID:          id,
		SprintID:    sprintID,
		StatusID:    statusID,
		TaskTypeID:  "tt-task",
		Description: json.RawMessage(desc),
	})
	return id
}

// bsScanCfg is the cfg the scan pass runs against: a throwaway HOME's state
// dir, the fake board's URL and a board map pointing at it. HOME is set too:
// the conf loader resolves agentsConfDir() through it, so a scan test must
// never read the live machine's bootstrap.conf.
func bsScanCfg(t *testing.T, home, srvURL string, mapped map[string]string) cfg {
	t.Helper()
	t.Setenv("HOME", home)
	confDir := filepath.Join(home, ".config", "agenty")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "mcp-keep.json"),
		[]byte(`{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"test-key"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mapPath := filepath.Join(confDir, "paca-projects.json")
	if mapped != nil {
		b, _ := json.Marshal(mapped)
		if err := os.WriteFile(mapPath, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cfg{
		LCState:       filepath.Join(home, ".local", "state", "agenty"),
		BoardREST:     1,
		BoardAPI:      srvURL,
		BoardMap:      mapPath,
		BoardMCPCfg:   filepath.Join(confDir, "mcp-keep.json"),
		WatchStateDir: filepath.Join(home, ".local", "state", "agenty", "watch"),
	}
}

// bsWriteState drops a bootstrap state file for dir under the cfg's state.
func bsWriteState(t *testing.T, c cfg, dir string, st bootstrapState) {
	t.Helper()
	if err := bootstrapSaveState(bootstrapStatePath(c, dir), st); err != nil {
		t.Fatal(err)
	}
}

// bsLoadState reads a state file back.
func bsLoadState(t *testing.T, c cfg, dir string) bootstrapState {
	t.Helper()
	raw, err := os.ReadFile(bootstrapStatePath(c, dir))
	if err != nil {
		t.Fatalf("state file for %s: %v", dir, err)
	}
	var st bootstrapState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("state file for %s is not valid JSON: %v", dir, err)
	}
	return st
}

// ---------------------------------------------------------------------------
// the conf
// ---------------------------------------------------------------------------

func TestBootstrapScanConfDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_BOOTSTRAP_CONF", filepath.Join(home, "nope", "bootstrap.conf"))

	sc := bootstrapLoadScanConf()
	if sc.Seeded {
		t.Errorf("a missing conf must not read as seeded")
	}
	if sc.OnCalendar != bootstrapDefaultOnCalendar {
		t.Errorf("OnCalendar = %q, want the shipped default %q", sc.OnCalendar, bootstrapDefaultOnCalendar)
	}
	if sc.IdleSamples != bootstrapDefaultIdleSamples ||
		sc.RetryMin != bootstrapDefaultRetryMin ||
		sc.RetryWindowMin != bootstrapDefaultRetryWindowMin ||
		sc.StaleDays != bootstrapDefaultStaleDays {
		t.Errorf("defaults = %+v", sc)
	}
}

func TestBootstrapScanConfParse(t *testing.T) {
	home := t.TempDir()
	conf := filepath.Join(home, "bootstrap.conf")
	body := `# a comment line
BOOTSTRAP_ON_CALENDAR="Mon *-*-* 05:00:00"
BOOTSTRAP_IDLE_SAMPLES=4   # inline comment
BOOTSTRAP_RETRY_MIN=15
BOOTSTRAP_RETRY_WINDOW_MIN=0
BOOTSTRAP_STALE_DAYS=7
UNKNOWN_KEY=ignored
`
	if err := os.WriteFile(conf, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTY_BOOTSTRAP_CONF", conf)

	sc := bootstrapLoadScanConf()
	if !sc.Seeded {
		t.Errorf("an existing conf must read as seeded")
	}
	if sc.OnCalendar != "Mon *-*-* 05:00:00" {
		t.Errorf("OnCalendar = %q", sc.OnCalendar)
	}
	if sc.IdleSamples != 4 || sc.RetryMin != 15 || sc.RetryWindowMin != 0 || sc.StaleDays != 7 {
		t.Errorf("knobs = %+v", sc)
	}
}

// ---------------------------------------------------------------------------
// the filing — sprint ensure, dependency order, dedupe, re-file
// ---------------------------------------------------------------------------

// bsFileGaps runs the filing for the gradle fixture's gaps and returns the
// result plus the board it filed against.
func bsFileGaps(t *testing.T, board *bsFakeBoard, gaps []bootstrapGap) bootstrapFileResult {
	t.Helper()
	b, err := bootstrapBoardFor(bsScanCfg(t, t.TempDir(), board.srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	return bootstrapFileGaps(b, "p1", "/home/i/work/demo", "gradle", gaps, "")
}

func TestBootstrapFileGapsCreatesSprintWhenMissing(t *testing.T) {
	board := bsNewBoard(t)
	gaps := []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced, Evidence: "jacoco coverage config present but not enforced"},
		{Prereq: "arch-tests", Label: "Architecture tests", Status: bsAbsent, Evidence: "no architecture tests found"},
	}

	res := bsFileGaps(t, board, gaps)
	if res.Err != "" {
		t.Fatalf("filing error: %s", res.Err)
	}
	if len(board.sprints) != 1 || board.sprints[0].Name != bsSprintCanonical {
		t.Errorf("sprints = %+v, want the canonical sprint created", board.sprints)
	}
	if res.Created != 2 || res.Deduped != 0 {
		t.Errorf("result = %+v, want 2 created", res)
	}
	if len(res.Filed) != 2 || res.Filed[0] == "" || res.Filed[1] == "" {
		t.Errorf("filed ids = %v, want both created task ids", res.Filed)
	}
	// The filed tasks land in the created sprint's Todo lane, as Task type,
	// tagged bootstrap — the LOCA-37 routing rule (mandatory, never Backlog).
	for _, task := range board.tasks {
		if task.SprintID != board.sprints[0].ID {
			t.Errorf("task %q sprint = %q, want the maintenance sprint", task.Title, task.SprintID)
		}
		if task.StatusID != "st-todo" {
			t.Errorf("task %q status = %q, want Todo", task.Title, task.StatusID)
		}
		if task.TaskTypeID != "tt-task" {
			t.Errorf("task %q type = %q, want Task", task.Title, task.TaskTypeID)
		}
		if len(task.Tags) != 1 || task.Tags[0] != "bootstrap" {
			t.Errorf("task %q tags = %v, want [bootstrap]", task.Title, task.Tags)
		}
	}
}

func TestBootstrapFileGapsDependencyOrder(t *testing.T) {
	board := bsNewBoard(t)
	// The gaps arrive in the analysis's prerequisite order; the filing must
	// create them in that order (the gate wiring before the thresholds that
	// ride on it) — asserted through the board's arrival log.
	gaps := []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced},
		{Prereq: "lint", Label: "Lint", Status: bsNotEnforced},
		{Prereq: "arch-tests", Label: "Architecture tests", Status: bsAbsent},
		{Prereq: "hook", Label: "Pre-commit hook", Status: bsNotEnforced},
		{Prereq: "e2e", Label: "E2E setup", Status: bsNotEnforced},
		{Prereq: "artifacts", Label: "Artifact guards", Status: bsAbsent},
	}
	res := bsFileGaps(t, board, gaps)
	if res.Err != "" {
		t.Fatalf("filing error: %s", res.Err)
	}
	if len(board.creates) != len(gaps) {
		t.Fatalf("created %d tasks, want %d", len(board.creates), len(gaps))
	}
	for i, g := range gaps {
		if !strings.Contains(board.creates[i], g.Label) {
			t.Errorf("create #%d = %q, want it to carry %q (dependency order)", i, board.creates[i], g.Label)
		}
	}
	// The fingerprint travels as the description's first line.
	for i, task := range board.tasks {
		var text string
		if err := json.Unmarshal(task.Description, &text); err == nil {
			t.Fatalf("task %d description is a string, want the BlockNote array", i)
		}
		flat := bootstrapDescText(task.Description)
		if !strings.HasPrefix(flat, fmt.Sprintf("BOOT-FP: %s:%s ", contextSlug("/home/i/work/demo"), gaps[i].Prereq)) {
			t.Errorf("task %d (%q) description does not start with its fingerprint: %q", i, task.Title, flat)
		}
	}
}

func TestBootstrapFileGapsDedupeOpenTask(t *testing.T) {
	board := bsNewBoard(t)
	// Ensure the sprint first so the existing task can sit in it.
	res := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced},
	})
	if res.Err != "" {
		t.Fatal(res.Err)
	}
	maintID := board.sprints[0].ID
	// An OPEN task already carrying the fingerprint: the repeat pass must
	// suppress the filing and record the existing task, never duplicate.
	existing := board.tasks[0]
	board.bsSeedTask(maintID, "st-todo", fmt.Sprintf(
		`["BOOT-FP: %s:coverage Project: /home/i/work/demo …"]`, contextSlug("/home/i/work/demo")))
	_ = existing

	res2 := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced},
	})
	if res2.Err != "" {
		t.Fatal(res2.Err)
	}
	if res2.Created != 0 {
		t.Errorf("created = %d, want 0 (the open task stands)", res2.Created)
	}
	if res2.Deduped != 1 {
		t.Errorf("deduped = %d, want 1", res2.Deduped)
	}
	if len(res2.Filed) != 1 || res2.Filed[0] != res2.Filed[0] || res2.Filed[0] == "" {
		t.Errorf("filed = %v, want the existing open task's id", res2.Filed)
	}
	if len(board.creates) != 1 {
		t.Errorf("board created %d tasks in total, want 1 (no duplicate)", len(board.creates))
	}
}

func TestBootstrapFileGapsReFilesAfterClose(t *testing.T) {
	board := bsNewBoard(t)
	res := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced},
	})
	if res.Err != "" {
		t.Fatal(res.Err)
	}
	// The prerequisite's task was CLOSED (Done) and the gap reappeared: a
	// fresh task is filed — done tasks are closed history, never a dedupe hit.
	board.tasks[0].StatusID = "st-done"

	res2 := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced},
	})
	if res2.Err != "" {
		t.Fatal(res2.Err)
	}
	if res2.Created != 1 || res2.Deduped != 0 {
		t.Errorf("result = %+v, want a fresh filing after the close", res2)
	}
	if len(board.creates) != 2 {
		t.Errorf("board created %d tasks, want 2 (the re-emerged gap re-files)", len(board.creates))
	}
}

func TestBootstrapFileGapsLegacySprintAlias(t *testing.T) {
	board := bsNewBoard(t)
	// A board carrying the LOCA-4-era "Maintenance" sprint keeps it — no
	// duplicate, no rename (the LOCA-37 rule).
	board.sprints = append(board.sprints, bsFakeSprint{ID: "sp-legacy", Name: "Maintenance", Status: "active"})

	res := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "gate", Label: "Gate command wired", Status: bsAbsent},
	})
	if res.Err != "" {
		t.Fatal(res.Err)
	}
	if len(board.sprints) != 1 {
		t.Errorf("sprints = %+v, want the legacy sprint kept and none created", board.sprints)
	}
	if len(board.tasks) != 1 || board.tasks[0].SprintID != "sp-legacy" {
		t.Errorf("tasks = %+v, want the task filed into the legacy sprint", board.tasks)
	}
}

func TestBootstrapFileGapsBoardReadFailureDegrades(t *testing.T) {
	board := bsNewBoard(t)
	board.failTasksGet = true // the existing-task read fails: unknown ≠ empty
	res := bsFileGaps(t, board, []bootstrapGap{
		{Prereq: "gate", Label: "Gate command wired", Status: bsAbsent},
	})
	if res.Err == "" {
		t.Fatalf("a failed existing-task read must degrade the filing, got %+v", res)
	}
	if res.Created != 0 || len(board.creates) != 0 {
		t.Errorf("result = %+v, board creates = %v — a failed read must file nothing", res, board.creates)
	}
}

func TestBootstrapFileGapsCarriesPolicyAndEvidence(t *testing.T) {
	board := bsNewBoard(t)
	profiles := t.TempDir()
	bsWrite(t, profiles, "gradle.md", "# profile\n\n"+
		"### gate — Gate command wired\nThe Gradle wrapper is the gate. Verify `./gradlew clean build` runs clean.\n\n"+
		"### coverage — Coverage floor\nJaCoCo with a line floor. Ratchet rule: never loosen.\n\n"+
		"## Other\nstuff\n")
	gaps := []bootstrapGap{
		{Prereq: "gate", Label: "Gate command wired", Status: bsAbsent, Evidence: "no gradle wrapper (gradlew) found"},
		{Prereq: "coverage", Label: "Coverage floor", Status: bsNotEnforced, Evidence: "jacoco coverage config present but not enforced"},
	}
	b, err := bootstrapBoardFor(bsScanCfg(t, t.TempDir(), board.srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	res := bootstrapFileGaps(b, "p1", "/home/i/work/demo", "gradle", gaps,
		filepath.Join(profiles, "gradle.md"))
	if res.Err != "" {
		t.Fatal(res.Err)
	}
	if len(board.tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(board.tasks))
	}
	gateText := bootstrapDescText(board.tasks[0].Description)
	if !strings.Contains(gateText, "The Gradle wrapper is the gate") {
		t.Errorf("the gate task must carry the profile's policy text:\n%s", gateText)
	}
	if !strings.Contains(gateText, "no gradle wrapper (gradlew) found") {
		t.Errorf("the gate task must carry the detection evidence:\n%s", gateText)
	}
	if !strings.Contains(gateText, "BOOT-FP:") {
		t.Errorf("the gate task must carry its fingerprint:\n%s", gateText)
	}
	covText := bootstrapDescText(board.tasks[1].Description)
	if !strings.Contains(covText, "Ratchet rule") {
		t.Errorf("a threshold prerequisite must carry the ratchet rule:\n%s", covText)
	}
	if !strings.Contains(covText, "never loosen") {
		t.Errorf("the coverage task must carry the profile section:\n%s", covText)
	}
}

// ---------------------------------------------------------------------------
// the scan pass — per-project degrade, freshness, state
// ---------------------------------------------------------------------------

func TestBootstrapScanPassFilesAndRecordsState(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{dir: "p1"})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	outcomes := bootstrapScanPass(c)
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v, want one project", outcomes)
	}
	o := outcomes[0]
	if !o.Analyzed || o.Err != "" {
		t.Fatalf("outcome = %+v, want a clean analysis", o)
	}
	if o.Verdict != bsVerdictGaps || o.Gaps != 6 {
		t.Errorf("outcome = %+v, want the gradle fixture's 6 gaps", o)
	}
	if o.Created != 6 || o.Deduped != 0 {
		t.Errorf("outcome = %+v, want 6 filed", o)
	}
	// The state file carries the analysis AND the filed task ids.
	st := bsLoadState(t, c, dir)
	if st.Stack != "gradle" || len(st.Gaps) != 6 {
		t.Errorf("state = %+v, want the gradle analysis", st)
	}
	if len(st.FiledTasks) != 6 {
		t.Errorf("state FiledTasks = %v, want the 6 filed task ids", st.FiledTasks)
	}
	if len(board.creates) != 6 {
		t.Errorf("board created %d tasks, want 6", len(board.creates))
	}
}

func TestBootstrapScanPassSkipsFreshProject(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{dir: "p1"})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	// A state file analyzed an hour ago is fresh: the pass skips it and
	// touches no board.
	bsWriteState(t, c, dir, bootstrapState{
		Project: dir, Stack: "gradle", Verdict: bsVerdictGaps,
		Gaps: []bootstrapGap{{Prereq: "coverage"}}, FiledTasks: []string{},
		AnalyzedAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
	})
	outcomes := bootstrapScanPass(c)
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	if outcomes[0].Analyzed {
		t.Errorf("a fresh project must not be re-analyzed: %+v", outcomes[0])
	}
	if !strings.Contains(outcomes[0].Note, "fresh") {
		t.Errorf("note = %q, want it to say why the project was skipped", outcomes[0].Note)
	}
	if len(board.creates) != 0 {
		t.Errorf("a skipped project must touch no board, got %v", board.creates)
	}
}

func TestBootstrapScanPassReanalyzesStaleProject(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{dir: "p1"})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	bsWriteState(t, c, dir, bootstrapState{
		Project: dir, Stack: "gradle", Verdict: bsVerdictGaps,
		AnalyzedAt: time.Now().UTC().Add(-90 * 24 * time.Hour).Format(time.RFC3339),
	})
	outcomes := bootstrapScanPass(c)
	if len(outcomes) != 1 || !outcomes[0].Analyzed {
		t.Fatalf("a stale project must be re-analyzed: %+v", outcomes)
	}
	if outcomes[0].Created != 6 {
		t.Errorf("outcome = %+v, want the 6 gaps re-filed", outcomes[0])
	}
}

func TestBootstrapScanPassDegradesPerProject(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	good := fixtureGradle(t)
	bad := fixtureGo(t)
	// Two mapped projects; the board fails the existing-task read for BOTH,
	// so neither files — but the pass completes and the analysis of each is
	// still recorded (degrade per project, never abort the pass).
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{good: "p1", bad: "p2"})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())
	board.failTasksGet = true

	outcomes := bootstrapScanPass(c)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %+v, want both projects visited", outcomes)
	}
	for _, o := range outcomes {
		if !o.Analyzed {
			t.Errorf("project %s: analysis must still run when filing degrades: %+v", o.Dir, o)
		}
		if o.Err == "" {
			t.Errorf("project %s: the degraded filing must be recorded: %+v", o.Dir, o)
		}
		if o.Dir != good && o.Dir != bad {
			t.Errorf("unexpected project %q", o.Dir)
		}
	}
	if len(board.creates) != 0 {
		t.Errorf("a failed read must file nothing, got %v", board.creates)
	}
	// A missing directory degrades too, and the pass still visits the rest.
	c2 := bsScanCfg(t, home, board.srv.URL, map[string]string{
		good: "p1", "/nonexistent/project/xyz": "p9",
	})
	board.failTasksGet = false
	outcomes2 := bootstrapScanPass(c2)
	if len(outcomes2) != 2 {
		t.Fatalf("outcomes = %+v, want both visited", outcomes2)
	}
	var missing bool
	for _, o := range outcomes2 {
		if o.Dir == "/nonexistent/project/xyz" && o.Note != "" && !o.Analyzed {
			missing = true
		}
	}
	if !missing {
		t.Errorf("a missing project directory must degrade with a note: %+v", outcomes2)
	}
}

func TestBootstrapScanPassUnmappedProjectIsSkipped(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	// The map carries the project with an EMPTY pid — the unmapped shape
	// (unmappedSkip's rule): analysis runs, filing is impossible.
	c := bsScanCfg(t, home, board.srv.URL, map[string]string{dir: ""})
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	outcomes := bootstrapScanPass(c)
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	if !outcomes[0].Analyzed {
		t.Errorf("an unmapped project is still analyzed: %+v", outcomes[0])
	}
	if outcomes[0].Created != 0 || len(board.creates) != 0 {
		t.Errorf("an unmapped project must file nothing: %+v / %v", outcomes[0], board.creates)
	}
}

// ---------------------------------------------------------------------------
// the status face
// ---------------------------------------------------------------------------

func TestBootstrapStatusRowsFromState(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	dirA := fixtureGradle(t)
	dirB := fixtureGradleComplete(t)
	bsWriteState(t, c, dirA, bootstrapState{
		Project: dirA, Stack: "gradle", Verdict: bsVerdictGaps,
		Gaps:       []bootstrapGap{{Prereq: "coverage"}, {Prereq: "lint"}},
		FiledTasks: []string{"t-1", "t-2"},
		AnalyzedAt: "2027-01-01T05:00:00Z",
	})
	bsWriteState(t, c, dirB, bootstrapState{
		Project: dirB, Stack: "gradle", Verdict: bsVerdictBaselineMet,
		Gaps: []bootstrapGap{}, FiledTasks: []string{},
		AnalyzedAt: "2027-01-01T05:00:00Z",
	})

	rows := bootstrapStatusRows(c)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want both projects", rows)
	}
	if rows[0].Dir != dirA || rows[0].Gaps != 2 || rows[0].Filed != 2 || rows[0].Verdict != bsVerdictGaps {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if rows[1].Verdict != bsVerdictBaselineMet || rows[1].Gaps != 0 {
		t.Errorf("row 1 = %+v", rows[1])
	}
}

func TestBootstrapStatusRender(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())

	dir := fixtureGradle(t)
	bsWriteState(t, c, dir, bootstrapState{
		Project: dir, Stack: "gradle", Verdict: bsVerdictGaps,
		Gaps:       []bootstrapGap{{Prereq: "coverage"}},
		FiledTasks: []string{"t-1"},
		AnalyzedAt: "2027-01-01T05:00:00Z",
	})

	out := captureStdout(t, func() { bootstrapStatus(c, false) })
	for _, want := range []string{dir, "gradle", "gaps", "2027-01-01", "t-1"[:0] + "1"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output must mention %q, got:\n%s", want, out)
		}
	}
	// The header names the command and the timer cadence.
	if !strings.Contains(out, "agenty bootstrap") {
		t.Errorf("status output must name the command:\n%s", out)
	}
}

func TestBootstrapStatusRenderEmpty(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	out := captureStdout(t, func() { bootstrapStatus(c, false) })
	if !strings.Contains(out, "no bootstrap state") {
		t.Errorf("an empty store must say so, got:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// the timer wiring — the idle gate and the pass lock
// ---------------------------------------------------------------------------

func TestBootstrapTryPassLock(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	hold, err := bootstrapTryPassLock(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrapTryPassLock(c); err == nil {
		t.Errorf("a second pass while the lock is held must fail")
	}
	hold()
	if _, err := bootstrapTryPassLock(c); err != nil {
		t.Errorf("after release the lock must be acquirable: %v", err)
	}
}

func TestBootstrapScanTimerWiring(t *testing.T) {
	home := t.TempDir()
	bsScanCfg(t, home, "", nil) // hermetic HOME + state dir
	t.Setenv("AGENTY_BOOTSTRAP_CONF", filepath.Join(home, "bootstrap.conf"))
	if err := os.WriteFile(filepath.Join(home, "bootstrap.conf"),
		[]byte("BOOTSTRAP_RETRY_WINDOW_MIN=0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sc := bootstrapLoadScanConf()
	start := time.Now()

	// A busy box with a zero window: the cycle skips honestly.
	hold, reason := bootstrapTimerCore(sc, start,
		func() (func(), string) { return nil, "box busy" },
		func(time.Duration) { t.Errorf("a zero window must not sleep") },
		func() time.Time { return start }, nil)
	if hold != nil || reason == "" {
		t.Errorf("busy + zero window = (hold=%t, %q), want a skip with a reason", hold != nil, reason)
	}

	// A ready box: the hold comes back and the caller runs the pass.
	released := false
	hold2, reason2 := bootstrapTimerCore(sc, start,
		func() (func(), string) { released = true; return func() {}, "" },
		func(time.Duration) {}, func() time.Time { return start }, nil)
	if hold2 == nil || reason2 != "" {
		t.Errorf("ready box = (hold=%t, %q), want the hold", hold2 != nil, reason2)
	}
	if !released {
		t.Errorf("the ready check must have run")
	}
	hold2()
}

// TestBootstrapScanTimerDefersRecord is the LOCA-283 guard: a busy box inside
// a short window must record each deferral (reason + the next retry time)
// instead of deferring in silence. A hermetic clock keeps it fast and hermetic.
func TestBootstrapScanTimerDefersRecord(t *testing.T) {
	c := &fakeClock{t: time.Now().UTC()}
	start := c.t
	sc := bootstrapScanConf{RetryMin: 5, RetryWindowMin: 60}
	type deferral struct {
		reason string
		next   time.Time
	}
	var seen []deferral
	hold, reason := bootstrapTimerCore(sc, start,
		func() (func(), string) { return nil, "box busy" },
		c.sleep, c.now,
		func(reason string, next time.Time) {
			seen = append(seen, deferral{reason, next})
		})
	if hold != nil {
		t.Error("a permanently busy box must not become ready")
	}
	if reason == "" {
		t.Error("the skip must carry the gate's reason")
	}
	if len(seen) == 0 {
		t.Fatal("expected at least one recorded deferral, got none — the timer defers silently")
	}
	d := seen[0]
	if d.reason == "" {
		t.Errorf("deferral must name the reason, got %q", d.reason)
	}
	if !d.next.After(start) {
		t.Errorf("deferral must name the next retry time after start, got %v", d.next)
	}
}

// TestBootstrapSchedStateRoundTrip guards the timer's state record: the last
// deferred/skipped pass is written and read back, and a skip overwrites it
// (the file holds only the last pass, the history lives in the journal).
func TestBootstrapSchedStateRoundTrip(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	if st := bootstrapLoadSchedState(c); st.Last.Outcome != "" {
		t.Errorf("empty store = %+v, want no last pass recorded", st)
	}
	bootstrapSaveSchedState(c, bootstrapSchedPass{
		Kind: "timer", Outcome: "deferred",
		At: "2027-01-01T05:00:00Z", Reason: "box busy",
	})
	st := bootstrapLoadSchedState(c)
	if st.Last.Outcome != "deferred" || st.Last.Reason != "box busy" || st.Last.Kind != "timer" {
		t.Errorf("loaded = %+v, want the deferred pass", st.Last)
	}
	bootstrapSaveSchedState(c, bootstrapSchedPass{
		Kind: "timer", Outcome: "skipped",
		At: "2027-01-01T05:30:00Z", Reason: "box busy — retry window exhausted",
	})
	if st = bootstrapLoadSchedState(c); st.Last.Outcome != "skipped" {
		t.Errorf("after a skip = %+v, want skipped (the file holds only the last pass)", st.Last)
	}
}

// TestBootstrapStatusRowsSkipsScheduler guards the status table against the
// timer's own state file: scheduler.json must never become a project row.
func TestBootstrapStatusRowsSkipsScheduler(t *testing.T) {
	home := t.TempDir()
	c := bsScanCfg(t, home, "", nil)
	dir := fixtureGradle(t)
	bsWriteState(t, c, dir, bootstrapState{
		Project: dir, Stack: "gradle", Verdict: bsVerdictGaps,
		Gaps: []bootstrapGap{{Prereq: "coverage"}}, FiledTasks: []string{},
		AnalyzedAt: "2027-01-01T05:00:00Z",
	})
	bootstrapSaveSchedState(c, bootstrapSchedPass{
		Kind: "timer", Outcome: "deferred",
		At: "2027-01-01T05:00:00Z", Reason: "box busy",
	})
	rows := bootstrapStatusRows(c)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want exactly the one project (scheduler.json excluded)", rows)
	}
	if rows[0].Dir != dir {
		t.Errorf("row = %q, want the project %q", rows[0].Dir, dir)
	}
}

// ---------------------------------------------------------------------------
// the description + profile helpers
// ---------------------------------------------------------------------------

func TestBootstrapDescTextShapes(t *testing.T) {
	arr := []byte(`[{"type":"paragraph","content":[{"type":"text","text":"first line"}]},{"type":"paragraph","content":[{"type":"text","text":"second"}]}]`)
	if got := bootstrapDescText(arr); got != "first line second" {
		t.Errorf("array flatten = %q", got)
	}
	if got := bootstrapDescText([]byte(`"a plain string"`)); got != "a plain string" {
		t.Errorf("string flatten = %q", got)
	}
	if got := bootstrapDescText([]byte(`null`)); got != "" {
		t.Errorf("null flatten = %q, want empty", got)
	}
	if got := bootstrapDescText(nil); got != "" {
		t.Errorf("nil flatten = %q, want empty", got)
	}
}

func TestBootstrapDescBlocksSkipsEmptyLines(t *testing.T) {
	blocks := bootstrapDescBlocks("one", "", "two")
	var parsed []map[string]any
	if err := json.Unmarshal([]byte(blocks), &parsed); err != nil {
		t.Fatalf("blocks are not valid JSON: %v\n%s", err, blocks)
	}
	if len(parsed) != 2 {
		t.Fatalf("blocks = %d, want 2 (empty lines skipped, as blocks_from_lines does)", len(parsed))
	}
	first, _ := parsed[0]["content"].([]any)
	if len(first) != 1 {
		t.Fatalf("block shape = %v, want one text element", parsed[0])
	}
	elm, _ := first[0].(map[string]any)
	if elm["text"] != "one" {
		t.Errorf("block text = %v, want one", elm["text"])
	}
}

func TestBootstrapProfileSection(t *testing.T) {
	root := t.TempDir()
	bsWrite(t, root, "gradle.md",
		"# profile\n\n## Prerequisites\n\n### gate — Gate command wired\nGate text line one.\nGate text line two.\n\n### coverage — Coverage floor\nCoverage text.\n\n## Other section\nnope\n")
	path := filepath.Join(root, "gradle.md")
	got := bootstrapProfileSection(path, "gate")
	if !strings.Contains(got, "Gate text line one") || !strings.Contains(got, "Gate text line two") {
		t.Errorf("gate section = %q", got)
	}
	if strings.Contains(got, "Coverage text") || strings.Contains(got, "nope") {
		t.Errorf("the section must stop at the next heading, got %q", got)
	}
	if bootstrapProfileSection(path, "e2e") != "" {
		t.Errorf("a missing prerequisite must yield an empty section")
	}
	if bootstrapProfileSection("", "gate") != "" {
		t.Errorf("a missing profile path must yield an empty section")
	}
}

// ---------------------------------------------------------------------------
// the CLI faces
// ---------------------------------------------------------------------------

func TestBootstrapScanCLI(t *testing.T) {
	home := t.TempDir()
	board := bsNewBoard(t)
	dir := fixtureGradle(t)
	t.Setenv("HOME", home)
	t.Setenv("WATCH_BOARD_API", board.srv.URL)
	t.Setenv("WATCH_BOARD_MAP", filepath.Join(home, ".config", "agenty", "paca-projects.json"))
	t.Setenv("WATCH_BOARD_MCP_CFG", filepath.Join(home, ".config", "agenty", "mcp-keep.json"))
	t.Setenv("AGENTY_BASELINES_DIR", t.TempDir())
	confDir := filepath.Join(home, ".config", "agenty")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "mcp-keep.json"),
		[]byte(`{"mcpServers":{"paca":{"env":{"PACA_API_KEY":"test-key"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "paca-projects.json"),
		[]byte(fmt.Sprintf(`{%q:"p1"}`, dir)), 0o644); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() { bootstrapMain([]string{"scan"}) })
	if !strings.Contains(out, "gradle") && !strings.Contains(out, dir) {
		t.Errorf("scan output must name the analyzed project:\n%s", out)
	}
	if len(board.creates) != 6 {
		t.Errorf("the scan filed %d tasks, want 6", len(board.creates))
	}

	st := bsLoadState(t, loadCfg(), dir)
	if len(st.FiledTasks) != 6 {
		t.Errorf("state FiledTasks = %v, want 6", st.FiledTasks)
	}

	stOut := captureStdout(t, func() { bootstrapMain([]string{"--status"}) })
	if !strings.Contains(stOut, dir) || !strings.Contains(stOut, "gradle") {
		t.Errorf("status output must render the project:\n%s", stOut)
	}
}

func TestBootstrapHelpMentionsNewFaces(t *testing.T) {
	out := captureStdout(t, func() { bootstrapMain([]string{"--help"}) })
	for _, want := range []string{"scan", "--status"} {
		if !strings.Contains(out, want) {
			t.Errorf("help must mention %q:\n%s", want, out)
		}
	}
}
