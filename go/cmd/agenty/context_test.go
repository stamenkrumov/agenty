package main

// LOCA-190 — context-aware watcher scans: the digest builder's contract.
// Hermetic like the rest of the suite: an httptest board, a throwaway git
// repo and a sandboxed LCState — no live daemon, no real HOME, no network.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- fixtures -------------------------------------------------------------

func ctxStatusesBody() string {
	return `{"success":true,"data":{"items":[
	 {"id":"st-backlog","name":"Backlog","category":"backlog"},
	 {"id":"st-todo","name":"Todo","category":"todo"},
	 {"id":"st-inprog","name":"In Progress","category":"inprogress"},
	 {"id":"st-blocked","name":"Blocked","category":"inprogress"},
	 {"id":"st-done","name":"Done","category":"done"}]}}`
}

// ctxBoard is the fixture board: a status feed, the three task lanes and the
// activity/attachment feeds of the top tasks. The lanes dispatch on the
// status_id query parameter (one route, as the real API has).
func ctxBoard(t *testing.T, doneBody, inprogBody, blockedBody string, acts, atts map[string]string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/projects/p1/task-statuses", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, ctxStatusesBody())
	})
	lanes := map[string]string{"st-done": doneBody, "st-inprog": inprogBody, "st-blocked": blockedBody}
	mux.HandleFunc("/api/v1/projects/p1/tasks", func(w http.ResponseWriter, r *http.Request) {
		body, ok := lanes[r.URL.Query().Get("status_id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	})
	for tid, body := range acts {
		body := body
		mux.HandleFunc("/api/v1/projects/p1/tasks/"+tid+"/activities", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		})
	}
	for tid, body := range atts {
		body := body
		mux.HandleFunc("/api/v1/projects/p1/tasks/"+tid+"/attachments", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func ctxWatcher(t *testing.T, srvURL, boardMap string) *watcher {
	t.Helper()
	home := t.TempDir()
	c := cfg{
		LCState:   filepath.Join(home, ".local", "state", "agenty"),
		BoardREST: 1,
		BoardAPI:  srvURL,
		BoardMap:  boardMap,
	}
	w := &watcher{cfg: c}
	w.pacaKey = "test-key"
	return w
}

func ctxMap(t *testing.T, proj, pid string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "paca-projects.json")
	body := "{}"
	if pid != "" {
		body = `{"` + proj + `":"` + pid + `"}`
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// ctxGitRepo makes a throwaway git repo with two commits and a VERSION file.
func ctxGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		// LOCA-226: never inherit a git redirection or identity from the
		// caller — under the pre-commit hook (a worktree checkout) the
		// environment carries GIT_DIR pointing at the HOST repo's gitdir,
		// and every -C'd git command would then resolve against the host:
		// this fixture's init/config/commit wrote into it (core.bare=true,
		// identity t@e, orphan commits on the checked-out branch — the
		// 2026-12-22 incident). Strip every GIT_* the environment carries,
		// then set the fixture identity explicitly.
		env := make([]string, 0, len(os.Environ())+4)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "GIT_") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = append(env,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.name", "t")
	run("config", "user.email", "t@e")
	if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte("9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-qm", "feat: first commit")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-qm", "fix: second commit")
	return dir
}

const (
	ctxDoneJSON = `{"success":true,"data":{"items":[
	  {"id":"t-180","number":180,"title":"older done task","name":"older done task"},
	  {"id":"t-186","number":186,"title":"web UI flow export bundle","name":"web UI flow export bundle"},
	  {"id":"t-182","number":182,"title":"middle done task","name":"middle done task"}]}}`
	ctxInprogJSON = `{"success":true,"data":{"items":[
	  {"id":"t-190","number":190,"title":"context aware scans","name":"context aware scans"}]}}`
	ctxBlockedJSON = `{"success":true,"data":{"items":[
	  {"id":"t-177","number":177,"title":"parked task","name":"parked task"}]}}`
)

// ---- slug + path ----------------------------------------------------------

func TestContextSlug(t *testing.T) {
	if got := contextSlug("/home/i/work/agenty"); got != "-home-i-work-agenty" {
		t.Fatalf("slug = %q, want -home-i-work-agenty", got)
	}
	if got := contextSlug("/home/i/work/dot.repo"); got != "-home-i-work-dot-repo" {
		t.Fatalf("dot slug = %q", got)
	}
}

func TestContextPath(t *testing.T) {
	c := cfg{LCState: "/state"}
	got := contextPath(c, "/home/i/work/agenty")
	want := filepath.Join("/state", "context", "-home-i-work-agenty.md")
	if got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
}

// ---- staleness --------------------------------------------------------------

func TestContextStale(t *testing.T) {
	dir := t.TempDir()
	c := cfg{LCState: dir, ContextTTLMin: 15}
	p := filepath.Join(dir, "x.md")

	if !contextStale(c, p, time.Now()) {
		t.Fatal("missing file must be stale")
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if contextStale(c, p, time.Now()) {
		t.Fatal("fresh file must not be stale")
	}
	old := time.Now().Add(-20 * time.Minute)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if !contextStale(c, p, time.Now()) {
		t.Fatal("20m-old file with 15m TTL must be stale")
	}
	// ttl<=0 falls back to the default, never reads as "never stale": a fresh
	// file with TTL 0 is fresh, an old one is stale.
	c2 := cfg{LCState: dir, ContextTTLMin: 0}
	p2 := filepath.Join(dir, "y.md")
	if err := os.WriteFile(p2, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if contextStale(c2, p2, time.Now()) {
		t.Fatal("fresh file with ttl<=0 (default fallback) must not be stale")
	}
	if err := os.Chtimes(p2, old, old); err != nil {
		t.Fatal(err)
	}
	if !contextStale(c2, p2, time.Now()) {
		t.Fatal("ttl<=0 must fall back to the default TTL (20m > 15m)")
	}
}

// ---- flatten ----------------------------------------------------------------

func TestFlattenBlockNote(t *testing.T) {
	body := `[{"type":"paragraph","content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}],"children":[]},{"type":"heading","content":[{"type":"text","text":"second"}]}]`
	got := flattenBlockNote([]byte(body))
	if !strings.Contains(got, "hello world") || !strings.Contains(got, "second") {
		t.Fatalf("flatten = %q", got)
	}
	if got := flattenBlockNote([]byte("not json")); got != "" {
		t.Fatalf("non-json flatten = %q, want empty", got)
	}
}

// ---- the cap ------------------------------------------------------------------

func TestCapContextDigest(t *testing.T) {
	big := strings.Repeat("x", 3000)
	sections := []string{
		"## Recently completed\n" + big,
		"## In flight & blocked\n" + big,
		"## Decisions & notes\n" + big,
		"## Attachments\n" + big,
		"## Git history\n" + big,
	}
	got := capContextDigest("# Project context — p\n", sections)
	if len(got) > contextHardCapBytes {
		t.Fatalf("capped digest %d bytes exceeds the %d cap", len(got), contextHardCapBytes)
	}
	if !strings.HasPrefix(got, "# Project context — p\n") {
		t.Fatalf("capped digest lost its header:\n%s", got)
	}
	if !strings.Contains(got, "## Recently completed") {
		t.Fatal("capped digest dropped the first section")
	}
	if !strings.Contains(got, "truncated") {
		t.Fatalf("capped digest must carry the truncation marker:\n%s", got)
	}
	// small input passes through untouched (minus the join rules)
	small := capContextDigest("# h\n", []string{"## A\none", "## B\ntwo"})
	if !strings.Contains(small, "## A") || !strings.Contains(small, "## B") || strings.Contains(small, "truncated") {
		t.Fatalf("small digest altered:\n%s", small)
	}
}

// ---- the full digest ----------------------------------------------------------

func TestBuildContextDigestFull(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-24 * time.Hour).Format(time.RFC3339)
	stale := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	acts := map[string]string{
		"t-190": `{"success":true,"data":{"items":[
		  {"id":"a1","activity_type":"comment","actor_name":"Admin","created_at":"` + stale + `",
		   "content":[{"type":"paragraph","content":[{"type":"text","text":"old ruling"}]}]},
		  {"id":"a2","activity_type":"comment","actor_name":"Admin","created_at":"` + recent + `",
		   "content":[{"type":"paragraph","content":[{"type":"text","text":"decision: keep the digest bounded"}]}]},
		  {"id":"a3","activity_type":"task.updated","created_at":"` + recent + `",
		   "content":{"changes":[{"field":"description"}]}}]}}`,
	}
	atts := map[string]string{
		"t-186": `{"success":true,"data":{"items":[{"id":"at1","file_name":"export.png","file_size":12288}]}}`,
	}
	proj := ctxGitRepo(t)
	srv := ctxBoard(t, ctxDoneJSON, ctxInprogJSON, ctxBlockedJSON, acts, atts)
	w := ctxWatcher(t, srv.URL, ctxMap(t, proj, "p1"))

	got, err := buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, want := range []string{
		"# Project context — " + proj,
		"## Recently completed",
		"#186 — web UI flow export bundle (Done)",
		"#182 — middle done task (Done)",
		"#180 — older done task (Done)",
		"## In flight & blocked",
		"#190 — context aware scans (In Progress)",
		"#177 — parked task (Blocked)",
		"## Decisions & notes",
		"decision: keep the digest bounded",
		"## Attachments",
		"export.png",
		"## Git history",
		"branch: main",
		"version: 9.9.9",
		"fix: second commit",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("digest missing %q\n---\n%s", want, got)
		}
	}
	// number-desc ordering inside Recently completed
	i186 := strings.Index(got, "#186 —")
	i182 := strings.Index(got, "#182 —")
	i180 := strings.Index(got, "#180 —")
	if !(i186 < i182 && i182 < i180) {
		t.Fatalf("recently-completed not number-desc: %d %d %d", i186, i182, i180)
	}
	// the 30-day-old comment is outside the window; task.updated is not a comment
	if strings.Contains(got, "old ruling") {
		t.Fatalf("stale comment leaked into decisions:\n%s", got)
	}
	if strings.Contains(got, "task.updated") {
		t.Fatalf("non-comment activity leaked:\n%s", got)
	}
}

func TestBuildContextDigestCommentTruncation(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-1 * time.Hour).Format(time.RFC3339)
	long := strings.Repeat("word ", 200) // way past the 240-rune cut
	acts := map[string]string{
		"t-190": `{"success":true,"data":{"items":[
		  {"id":"a1","activity_type":"comment","actor_name":"Admin","created_at":"` + recent + `",
		   "content":[{"type":"paragraph","content":[{"type":"text","text":"` + long + `"}]}]}]}}`,
	}
	proj := ctxGitRepo(t)
	srv := ctxBoard(t, ctxDoneJSON, ctxInprogJSON, ctxBlockedJSON, acts, nil)
	w := ctxWatcher(t, srv.URL, ctxMap(t, proj, "p1"))
	got, err := buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	found := false
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "- #190 (comment") {
			found = true
			if len(line) > 400 {
				t.Fatalf("comment line not truncated (%d bytes):\n%s", len(line), line)
			}
			if !strings.Contains(line, "…") {
				t.Fatalf("truncated comment must carry the ellipsis marker:\n%s", line)
			}
		}
	}
	if !found {
		t.Fatalf("no decision line for #190:\n%s", got)
	}
}

func TestBuildContextDigestDegraded(t *testing.T) {
	now := time.Now().UTC()
	proj := ctxGitRepo(t)

	// unmapped project: the board section says so, git is still present
	w := ctxWatcher(t, "http://127.0.0.1:1", ctxMap(t, proj, ""))
	got, err := buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("unmapped build: %v", err)
	}
	if !strings.Contains(got, "no board mapping") || !strings.Contains(got, "fix: second commit") {
		t.Fatalf("unmapped digest wrong:\n%s", got)
	}

	// board REST disabled
	w2 := ctxWatcher(t, "http://127.0.0.1:1", ctxMap(t, proj, "p1"))
	w2.cfg.BoardREST = 0
	got2, err := buildContextDigest(w2, proj, now)
	if err != nil {
		t.Fatalf("disabled build: %v", err)
	}
	if !strings.Contains(got2, "board reads disabled") {
		t.Fatalf("disabled digest wrong:\n%s", got2)
	}

	// board endpoint failure: the section degrades, the digest still builds
	boom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", 500)
	}))
	defer boom.Close()
	w3 := ctxWatcher(t, boom.URL, ctxMap(t, proj, "p1"))
	got3, err := buildContextDigest(w3, proj, now)
	if err != nil {
		t.Fatalf("failing build: %v", err)
	}
	if !strings.Contains(got3, "board read failed") || !strings.Contains(got3, "## Git history") {
		t.Fatalf("failure digest wrong:\n%s", got3)
	}

	// non-git dir: the git section degrades, the board is still there
	ng := t.TempDir()
	srv := ctxBoard(t, ctxDoneJSON, ctxInprogJSON, ctxBlockedJSON, nil, nil)
	w4 := ctxWatcher(t, srv.URL, ctxMap(t, ng, "p1"))
	got4, err := buildContextDigest(w4, ng, now)
	if err != nil {
		t.Fatalf("nongit build: %v", err)
	}
	if !strings.Contains(got4, "no git history") || !strings.Contains(got4, "#190") {
		t.Fatalf("non-git digest wrong:\n%s", got4)
	}
}

// ---- refresh ------------------------------------------------------------------

func TestRefreshContextDigest(t *testing.T) {
	now := time.Now().UTC()
	proj := ctxGitRepo(t)
	srv := ctxBoard(t, ctxDoneJSON, ctxInprogJSON, ctxBlockedJSON, nil, nil)
	w := ctxWatcher(t, srv.URL, ctxMap(t, proj, "p1"))

	path := contextPath(w.cfg, proj)
	w.refreshContextDigest(proj, now)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("digest not written: %v", err)
	}
	if !strings.Contains(string(b), "# Project context") {
		t.Fatalf("written digest wrong:\n%s", string(b))
	}

	// TTL gate: a fresh file is not rebuilt — plant a sentinel and prove the
	// refresh within the TTL leaves it alone.
	if err := os.WriteFile(path, []byte("FRESH-SENTINEL"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.refreshContextDigest(proj, now.Add(1*time.Minute))
	b, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "FRESH-SENTINEL" {
		t.Fatal("refresh rebuilt within the TTL — the gate does not hold")
	}

	// stale: the rebuild happens
	old := now.Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	w.refreshContextDigest(proj, now.Add(2*time.Minute))
	b, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "# Project context") {
		t.Fatalf("stale refresh did not rebuild: %v\n%s", err, string(b))
	}

	// kill switch: off → nothing is ever written
	w.cfg.ContextMode = "off"
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	w.refreshContextDigest(proj, now.Add(3*time.Minute))
	if _, err := os.Stat(path); err == nil {
		t.Fatal("WATCH_CONTEXT=off still wrote a digest")
	}
}

// TestBuildContextDigestBootstrap — LOCA-279 (O3 of story LOCA-273,
// docs/PLAN-bootstrap-autosetup.md §4.5): the digest carries the
// project's bootstrap state as an optional third section — stack, verdict
// and the open gaps — read from LOCA-277's per-project state file
// ($LCState/bootstrap/<slug>.json). The section is absent when there is no
// state to render (no file, corrupt JSON): the digest never fails on
// bootstrap state, the same degrade-never-abort discipline as the board
// half. The filed-task UUIDs stay OUT of the line by design (they are
// board internals; `agenty bootstrap --status` is the face that names
// them) — the line carries the COUNT.
func TestBuildContextDigestBootstrap(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	proj := ctxGitRepo(t)
	srv := ctxBoard(t, ctxDoneJSON, ctxInprogJSON, ctxBlockedJSON,
		map[string]string{}, map[string]string{})
	defer srv.Close()
	w := ctxWatcher(t, srv.URL, ctxMap(t, proj, "p1"))
	bsDir := filepath.Join(w.cfg.LCState, "bootstrap")
	bsPath := filepath.Join(bsDir, contextSlug(proj)+".json")
	writeBS := func(body string) {
		t.Helper()
		if err := os.MkdirAll(bsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bsPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1) no state file → no Bootstrap section, sources name only board+git
	got, err := buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if strings.Contains(got, "## Bootstrap") {
		t.Fatalf("digest grew a Bootstrap section without a state file:\n%s", got)
	}
	if !strings.Contains(got, "sources: Paca board, git") {
		t.Fatalf("header sources lack the board+git pair:\n%s", got)
	}

	// 2) fixture state file → the section renders from it
	writeBS(`{"project":"` + proj + `","stack":"shell","verdict":"gaps",
	  "gaps":[{"prereq":"gate","label":"Gate command wired","status":"absent","evidence":"no test or smoke script found"},
	          {"prereq":"e2e","label":"E2E setup","status":"not-enforced","evidence":"e2e setup present but not enforced"}],
	  "filed_tasks":["11111111-aaaa-4bbb-8ccc-000000000001","22222222-aaaa-4bbb-8ccc-000000000002"],
	  "analyzed_at":"2027-01-01T05:00:12Z"}`)
	got, err = buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, want := range []string{
		"## Bootstrap",
		"stack: shell — verdict: gaps",
		"2 open gaps: gate (absent), e2e (not-enforced)",
		"filed setup tasks: 2",
		"analyzed 2027-01-01T05:00:12Z",
		"sources: Paca board, git, bootstrap",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("digest missing %q\n---\n%s", want, got)
		}
	}
	// the filed UUIDs are board internals — they must not leak into the digest
	if strings.Contains(got, "11111111-aaaa") {
		t.Fatalf("filed-task UUID leaked into the digest:\n%s", got)
	}
	// the Bootstrap section sits with the state half — before Git history
	if i, j := strings.Index(got, "## Bootstrap"), strings.Index(got, "## Git history"); i > j {
		t.Fatalf("Bootstrap section is not before Git history:\n%s", got)
	}

	// 3) a clean baseline-met state renders the no-gaps line
	writeBS(`{"project":"` + proj + `","stack":"go","verdict":"baseline-met",
	  "gaps":[],"filed_tasks":[],"analyzed_at":"2027-01-01T05:00:12Z"}`)
	got, err = buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.Contains(got, "stack: go — verdict: baseline-met — no open gaps") {
		t.Fatalf("baseline-met state did not render the no-gaps line:\n%s", got)
	}

	// 4) corrupt JSON → degrades to NO section, never an error
	writeBS(`{not json at all`)
	got, err = buildContextDigest(w, proj, now)
	if err != nil {
		t.Fatalf("corrupt bootstrap state aborted the digest: %v", err)
	}
	if strings.Contains(got, "## Bootstrap") {
		t.Fatalf("corrupt bootstrap state still rendered a section:\n%s", got)
	}
}
