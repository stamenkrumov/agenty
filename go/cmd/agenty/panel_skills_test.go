package main

// LOCA-154 — unit tests for the catalog panel faces (docs/PLAN-skills-catalog.md
// §3.6, story LOCA-148; design reference: doop canvas MgQy45lKWS frames
// 47/48). The Workflows and Skills screens are faces over the LOCA-149
// engine — the same lookup, the same Compose() bytes, the same copy-on-write
// rule the CLI's attach/detach use (LOCA-153) — so the pins here are the
// acceptance criteria of the task:
//
//  1. every route authenticates (401 unauthenticated) and JSON-guards (415);
//  2. a PUT targeting a shipped name writes the USER overlay and leaves the
//     seed byte-identical;
//  3. the compose preview is byte-identical to `agenty workflows compose` —
//     the section walker joins to exactly the engine's Compose() string;
//  4. the write side refuses what the CLI refuses (bad names, unknown
//     references, extends cycles) without writing anything.
//
// Hermetic: throwaway catalogs in t.TempDir(), the catalog seam swapped for
// the fixture, no daemon, no live config, no network. The panel's catalog
// seam (skillsCatalogPanel, panel_catalog.go) is the one test hook — the
// engine itself is the frozen LOCA-149 code and is never modified here.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// skillsWebFixture builds a throwaway catalog pair (seeds + empty user dirs)
// covering the shape the screens and the compose preview must render:
//
//   - worker: a shipped workflow with a declared skill list (git-flow)
//   - single: a shipped workflow with neither skills nor extends
//   - review: a shipped workflow extending worker — inherits its list (rule 2)
//   - git-flow / release: plain shipped skills
//   - board: a shipped skill extending git-flow (a skill chain)
//   - nested: a shipped skill attaching release (a skill→skill attachment)
//
// The user dirs start empty; tests that need user files write them directly
// (the walker tests) or through skillsPutCore (the write tests).
func skillsWebFixture(t *testing.T) *skillCatalog {
	t.Helper()
	root := t.TempDir()
	userW := filepath.Join(root, "user", "workflows")
	userS := filepath.Join(root, "user", "skills")
	seedW := filepath.Join(root, "seed", "workflows")
	seedS := filepath.Join(root, "seed", "skills")
	for _, d := range []string{userW, userS, seedW, seedS} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(seedW, "worker", "---\nname: worker\ndescription: general worker\nskills:\n  - git-flow\n---\n\nBase body of the worker workflow.\n")
	write(seedW, "single", "---\nname: single\ndescription: interactive single\n---\n\nSingle-session body.\n")
	write(seedW, "review", "---\nname: review\nextends: worker\ndescription: review pass\n---\n\nReview base body.\n")
	write(seedS, "git-flow", "---\nname: git-flow\ndescription: git rules\n---\n\nFollow the git flow branching model.\n")
	write(seedS, "release", "---\nname: release\ndescription: release rules\n---\n\nCut releases from main only.\n")
	write(seedS, "board", "---\nname: board\nextends: git-flow\ndescription: board rules\n---\n\nBoard workflow rules.\n")
	write(seedS, "nested", "---\nname: nested\ndescription: nested\nskills:\n  - release\n---\n\nNested skill body.\n")
	return newSkillCatalog(userW, userS, seedW, seedS)
}

// withSkillsCatalog swaps the panel's catalog seam for the test's catalog and
// restores it after the test — the tests are sequential (no t.Parallel), so
// the swap is race-free by construction.
func withSkillsCatalog(t *testing.T, cat *skillCatalog) {
	t.Helper()
	old := skillsCatalogPanel
	skillsCatalogPanel = func() *skillCatalog { return cat }
	t.Cleanup(func() { skillsCatalogPanel = old })
}

// skillsWebReq builds a request the way the mux would hand one over: the
// path value set the way ServeMux sets it, the JSON content type set when
// there is a body (the jsonGuard tests clear it deliberately).
func skillsWebReq(t *testing.T, method, path, name string, body any) *http.Request {
	t.Helper()
	var rdr *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = strings.NewReader(string(raw))
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if name != "" {
		req.SetPathValue("name", name)
	}
	return req
}

func skillsWebDoc(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("the answer is not JSON: %v — %s", err, rec.Body.String())
	}
	return doc
}

func skillsWebStr(s string) *string { return &s }

// ---------------------------------------------------------------------------
// the write core — copy-on-write overlays, creation, refusals
// ---------------------------------------------------------------------------

// TestSkillsWebPutOverlaySeedUntouched pins acceptance criterion 2 at the
// unit level: a PUT to a shipped name writes the user overlay (the seed's
// fields merged with the edit) and the seed file stays byte-identical. The
// merge keeps what the edit did not touch — the body and the declared skill
// list survive a description-only edit — because the overlay extends the
// seed instead of replacing it blindly.
func TestSkillsWebPutOverlaySeedUntouched(t *testing.T) {
	cat := skillsWebFixture(t)
	seedPath := filepath.Join(cat.seedWorkflows, "worker.md")
	before, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}

	// A description-only edit on the shipped name: the overlay appears, the
	// seed's body and skill list carry over.
	where, path, doc, err := skillsPutCore(cat, skillKindWorkflow, "worker",
		skillsPutFields{Description: skillsWebStr("changed")})
	if err != nil {
		t.Fatalf("PUT on a shipped name: %v", err)
	}
	if where != "user overlay" {
		t.Fatalf("a PUT on a shipped name must land in the user overlay, got %q", where)
	}
	if path != filepath.Join(cat.userWorkflows, "worker.md") {
		t.Fatalf("the overlay must be written to the user catalog, got %s", path)
	}
	if doc.Source != skillSourceUser || doc.Description != "changed" {
		t.Fatalf("the overlay carries the edit, got source=%q description=%q", doc.Source, doc.Description)
	}
	if doc.Body != "Base body of the worker workflow." {
		t.Fatalf("an untouched body must carry over from the seed, got %q", doc.Body)
	}
	if len(doc.Skills) != 1 || doc.Skills[0] != "git-flow" {
		t.Fatalf("an untouched skill list must carry over from the seed, got %v", doc.Skills)
	}
	after, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("the shipped seed must stay byte-identical through an overlay write")
	}

	// A body edit on the same name keeps the earlier description edit — the
	// overlay is edited in place from here on (the user file now wins).
	_, _, doc2, err := skillsPutCore(cat, skillKindWorkflow, "worker",
		skillsPutFields{Body: skillsWebStr("New body.")})
	if err != nil {
		t.Fatalf("second PUT: %v", err)
	}
	if doc2.Body != "New body." || doc2.Description != "changed" {
		t.Fatalf("the overlay edits accumulate, got body=%q description=%q", doc2.Body, doc2.Description)
	}
	after2, _ := os.ReadFile(seedPath)
	if string(before) != string(after2) {
		t.Fatal("the shipped seed must stay byte-identical through both writes")
	}

	// The written file parses back to the same entry on its own.
	reparsed, err := skillsParseDoc(path, skillSourceUser)
	if err != nil {
		t.Fatal(err)
	}
	if reparsed.Body != "New body." || reparsed.Description != "changed" || len(reparsed.Skills) != 1 {
		t.Fatalf("the overlay file must re-parse to the written entry, got %+v", reparsed)
	}
}

// TestSkillsWebPutCreateUser pins the create side: a PUT to a name that
// exists in neither catalog writes a new USER entry ("user catalog"), and a
// later PUT edits that entry in place — the same file, never a seed.
func TestSkillsWebPutCreateUser(t *testing.T) {
	cat := skillsWebFixture(t)
	where, path, doc, err := skillsPutCore(cat, skillKindWorkflow, "brand-new",
		skillsPutFields{Description: skillsWebStr("d"), Body: skillsWebStr("b")})
	if err != nil {
		t.Fatalf("PUT create: %v", err)
	}
	if where != "user catalog" {
		t.Fatalf("a PUT to an unknown name must land in the user catalog, got %q", where)
	}
	if path != filepath.Join(cat.userWorkflows, "brand-new.md") || !isRegularFile(path) {
		t.Fatalf("the user entry must exist at %s", path)
	}
	if doc.Description != "d" || doc.Body != "b" {
		t.Fatalf("the created entry carries the PUT fields, got %+v", doc)
	}
	_, _, doc2, err := skillsPutCore(cat, skillKindWorkflow, "brand-new",
		skillsPutFields{Body: skillsWebStr("b2")})
	if err != nil {
		t.Fatalf("PUT edit of a user entry: %v", err)
	}
	if doc2.Body != "b2" || doc2.Description != "d" {
		t.Fatalf("the user entry edits in place, got body=%q description=%q", doc2.Body, doc2.Description)
	}
}

// TestSkillsWebPutRefusals pins the refusal side: the names the CLI refuses
// are refused here too, an unknown skill or extends reference refuses by
// name, an extends cycle refuses — and NOTHING is written on a refusal (the
// user catalog stays empty; a refused write must not leave a half-entry).
func TestSkillsWebPutRefusals(t *testing.T) {
	cat := skillsWebFixture(t)
	for _, name := range []string{"", ".", "..", "a/b", `-flag`, "x.md"} {
		if _, _, _, err := skillsPutCore(cat, skillKindWorkflow, name, skillsPutFields{}); err == nil {
			t.Fatalf("name %q must be refused", name)
		}
	}
	if _, _, _, err := skillsPutCore(cat, skillKindWorkflow, "worker",
		skillsPutFields{Skills: &[]string{"nope"}}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("an unknown skill must refuse by name, got %v", err)
	}
	if _, _, _, err := skillsPutCore(cat, skillKindWorkflow, "worker",
		skillsPutFields{Extends: skillsWebStr("nope")}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("an unknown extends must refuse by name, got %v", err)
	}
	if _, _, _, err := skillsPutCore(cat, skillKindWorkflow, "loop",
		skillsPutFields{Extends: skillsWebStr("loop")}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("a self-extends on an absent name must refuse as an unknown extends, got %v", err)
	}

	// Every refusal above wrote nothing: the user dirs are still empty.
	for _, dir := range []string{cat.userWorkflows, cat.userSkills} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			t.Fatalf("a refused write left %s behind", filepath.Join(dir, e.Name()))
		}
	}

	// A self-extends once the entry EXISTS: the walk reaches the entry being
	// written, so the refusal is the cycle (not the unknown reference).
	if err := os.WriteFile(filepath.Join(cat.userWorkflows, "loop.md"),
		[]byte("---\nname: loop\n---\n\nL.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := skillsPutCore(cat, skillKindWorkflow, "loop",
		skillsPutFields{Extends: skillsWebStr("loop")}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a self-extends on an existing entry must refuse as a cycle, got %v", err)
	}

	// A mutual cycle between two seeds: editing either side to point into the
	// cycle refuses (the walk reaches the entry being written).
	root := t.TempDir()
	uw := filepath.Join(root, "user")
	sw := filepath.Join(root, "seed")
	for _, d := range []string{uw, sw} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(sw, "c1.md"), []byte("---\nname: c1\nextends: c2\n---\n\nC1.\n"), 0o644)
	os.WriteFile(filepath.Join(sw, "c2.md"), []byte("---\nname: c2\nextends: c1\n---\n\nC2.\n"), 0o644)
	cycCat := newSkillCatalog(uw, "", sw, "")
	if _, _, _, err := skillsPutCore(cycCat, skillKindWorkflow, "c1",
		skillsPutFields{Extends: skillsWebStr("c2")}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a mutual extends cycle must refuse, got %v", err)
	}

	// The mutual-cycle refusal wrote nothing either: its user dir is empty.
	ents, err := os.ReadDir(uw)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		t.Fatalf("a refused write left %s behind", filepath.Join(uw, e.Name()))
	}
}

// ---------------------------------------------------------------------------
// the compose preview — section walker byte-identity with the engine
// ---------------------------------------------------------------------------

// TestSkillsWebComposeSectionsByteIdentity pins acceptance criterion 4: the
// preview's section bodies, joined with a blank line, ARE the engine's
// Compose() string — for a plain workflow, an extending one (rule 2's
// inherited list), a skill chain (a skill extending a skill), a skill
// attaching another skill, and the error cases (missing reference, cycle).
// The preview may label the sections; it may never re-order or re-join them.
func TestSkillsWebComposeSectionsByteIdentity(t *testing.T) {
	cat := skillsWebFixture(t)
	// User files written directly — these tests pin the walker, not the write
	// path (skillsPutCore is pinned above).
	os.WriteFile(filepath.Join(cat.userWorkflows, "attached.md"),
		[]byte("---\nname: attached\nskills:\n  - board\n---\n\nA.\n"), 0o644)
	os.WriteFile(filepath.Join(cat.userWorkflows, "nest.md"),
		[]byte("---\nname: nest\nskills:\n  - nested\n---\n\nN.\n"), 0o644)
	os.WriteFile(filepath.Join(cat.userWorkflows, "broken.md"),
		[]byte("---\nname: broken\nskills:\n  - nope\n---\n\nB.\n"), 0o644)
	os.WriteFile(filepath.Join(cat.userWorkflows, "cyc.md"),
		[]byte("---\nname: cyc\nextends: cyc\n---\n\nC.\n"), 0o644)

	joined := func(secs []catalogSection) string {
		bodies := make([]string, 0, len(secs))
		for _, s := range secs {
			bodies = append(bodies, s.Body)
		}
		return strings.Join(bodies, "\n\n")
	}
	for _, name := range []string{"worker", "single", "review", "attached", "nest"} {
		secs, err := skillsComposeSections(cat, name)
		if err != nil {
			t.Fatalf("compose sections %s: %v", name, err)
		}
		text, cerr := cat.Compose(name)
		if cerr != nil {
			t.Fatalf("Compose %s: %v", name, cerr)
		}
		if joined(secs) != text {
			t.Fatalf("the preview sections must join to exactly Compose(%q):\nsections: %q\ncompose:  %q", name, joined(secs), text)
		}
	}

	// The labels: base sections are the workflow chain (outermost first),
	// skill sections the attachments — the frame's "BASE — WORKER.MD" /
	// "SKILL — GIT-FLOW" reading order.
	secs, _ := skillsComposeSections(cat, "worker")
	if len(secs) != 2 || secs[0].Label != "BASE — WORKER.MD" || secs[0].Kind != "base" ||
		secs[1].Label != "SKILL — GIT-FLOW" || secs[1].Kind != "skill" {
		t.Fatalf("worker's sections must read BASE then SKILL, got %+v", secs)
	}
	secs, _ = skillsComposeSections(cat, "review")
	// review extends worker: the chain is worker's body then review's own,
	// then the inherited git-flow.
	if len(secs) != 3 || secs[0].Name != "worker" || secs[1].Name != "review" || secs[2].Name != "git-flow" {
		t.Fatalf("review's sections must be the chain outermost-first then the inherited skill, got %+v", secs)
	}
	secs, _ = skillsComposeSections(cat, "attached")
	// board extends git-flow: the skill's own chain renders git-flow first.
	if len(secs) != 3 || secs[1].Name != "git-flow" || secs[2].Name != "board" {
		t.Fatalf("a skill chain must render its ancestors first, got %+v", secs)
	}
	secs, _ = skillsComposeSections(cat, "nest")
	if len(secs) != 3 || secs[1].Name != "nested" || secs[2].Name != "release" {
		t.Fatalf("a skill's attachment must render after it, got %+v", secs)
	}

	// Error parity: the broken reference and the cycle refuse in BOTH the
	// engine and the walker — the preview never shows a half-resolved prompt.
	if _, err := cat.Compose("broken"); err == nil {
		t.Fatal("a missing skill reference must error in Compose")
	}
	if _, err := skillsComposeSections(cat, "broken"); err == nil {
		t.Fatal("a missing skill reference must error in the walker")
	}
	if _, err := cat.Compose("cyc"); err == nil {
		t.Fatal("an extends cycle must error in Compose")
	}
	if _, err := skillsComposeSections(cat, "cyc"); err == nil {
		t.Fatal("an extends cycle must error in the walker")
	}
}

// TestSkillsWebUsedBy pins the Skills screen's "used by" line: the map walks
// every workflow's EFFECTIVE attachment list (rule 2 — an inheriting workflow
// counts its parent's list), so a skill used by an inheriting workflow shows
// both.
func TestSkillsWebUsedBy(t *testing.T) {
	cat := skillsWebFixture(t)
	ub := skillsUsedBy(cat)
	has := func(skill, wf string) bool {
		for _, n := range ub[skill] {
			if n == wf {
				return true
			}
		}
		return false
	}
	if !has("git-flow", "worker") || !has("git-flow", "review") {
		t.Fatalf("git-flow must show worker and the inheriting review, got %v", ub["git-flow"])
	}
	if len(ub["release"]) != 0 {
		t.Fatalf("nothing attaches release — it must show no workflows, got %v", ub["release"])
	}
}

// ---------------------------------------------------------------------------
// the routes — auth, jsonGuard, ui-mux wiring
// ---------------------------------------------------------------------------

// TestSkillsWebRoutes401 pins acceptance criterion 2 on the panel mux: every
// catalog route sits behind requireAuth — an unauthenticated request is a
// 401, never a 404 (an unwired route) and never the data.
func TestSkillsWebRoutes401(t *testing.T) {
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	srv := httptest.NewServer(p.routes())
	defer srv.Close()
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/workflows"},
		{http.MethodGet, "/api/workflows/worker"},
		{http.MethodPut, "/api/workflows/worker"},
		{http.MethodDelete, "/api/workflows/worker"},
		{http.MethodGet, "/api/workflows/worker/compose"},
		{http.MethodPost, "/api/workflows/worker/attach"},
		{http.MethodPost, "/api/workflows/worker/detach"},
		{http.MethodGet, "/api/skills"},
		{http.MethodGet, "/api/skills/git-flow"},
		{http.MethodPut, "/api/skills/git-flow"},
		{http.MethodDelete, "/api/skills/git-flow"},
		{http.MethodGet, "/api/workers"},
	}
	for _, rt := range routes {
		var req *http.Request
		var err error
		if rt.method == http.MethodPut || rt.method == http.MethodPost {
			req, err = http.NewRequest(rt.method, srv.URL+rt.path, strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
		} else {
			req, err = http.NewRequest(rt.method, srv.URL+rt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s must be 401 unauthenticated, got %d", rt.method, rt.path, resp.StatusCode)
		}
	}
}

// TestSkillsWebJsonGuard pins the write side's content-type guard: a PUT or
// POST without application/json is a 415 before any catalog file is touched
// (the guard wraps the handler exactly as the mux registers it).
func TestSkillsWebJsonGuard(t *testing.T) {
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	cat := skillsWebFixture(t)
	withSkillsCatalog(t, cat)
	req := httptest.NewRequest(http.MethodPut, "/api/workflows/worker", strings.NewReader(`{}`))
	req.SetPathValue("name", "worker")
	rec := httptest.NewRecorder()
	p.jsonGuard(p.handleWorkflowPut)(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("a PUT without a JSON content type must be 415, got %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(cat.userWorkflows, "worker.md")); err == nil {
		t.Fatal("a refused-by-guard PUT must write nothing")
	}
}

// TestSkillsWebUiMount pins that the same routes are WIRED on the ui mux —
// the ui face's Configure group is those screens' face under the UI's own
// sign-in (the verbatim-mount rule of LOCA-91), so an unauthenticated
// request there is a 401 too, never a 404.
func TestSkillsWebUiMount(t *testing.T) {
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	s := &uiServer{shell: p, store: newSessionStore()}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()
	for _, path := range []string{"/api/workflows", "/api/skills", "/api/workflows/worker", "/api/workers"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s on the ui mux must be 401 unauthenticated, got %d", path, resp.StatusCode)
		}
	}
}

// ---------------------------------------------------------------------------
// the handlers — answer shapes, compose preview, attach/detach, delete
// ---------------------------------------------------------------------------

// TestSkillsWebHandlerShapes pins what the screens render from: the list
// answers carry name/source/description/skills/extends per entry; the single
// GET adds the body; the compose preview carries the joined text, the char
// count and the labelled sections; the skills list carries used_by. Then the
// write faces through HTTP-shaped calls: attach creates the overlay (seed
// byte-identical), detach reverses it, delete removes the user entry and
// reveals the seed, a shipped-only delete refuses, unknown names are 404s.
func TestSkillsWebHandlerShapes(t *testing.T) {
	cat := skillsWebFixture(t)
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir()}
	seedPath := filepath.Join(cat.seedWorkflows, "worker.md")
	seedBefore, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}

	// --- the workflows list.
	rec := httptest.NewRecorder()
	p.handleWorkflowsGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows", "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workflows: %d — %s", rec.Code, rec.Body.String())
	}
	doc := skillsWebDoc(t, rec)
	wfs, _ := doc["workflows"].([]any)
	if len(wfs) != 3 {
		t.Fatalf("the list must carry worker, single and review, got %v", doc["workflows"])
	}
	var worker map[string]any
	for _, w := range wfs {
		m := w.(map[string]any)
		if m["name"] == "worker" {
			worker = m
		}
	}
	if worker == nil {
		t.Fatal("worker missing from the list")
	}
	if worker["source"] != skillSourceShipped || worker["description"] != "general worker" {
		t.Fatalf("the list entry must carry source + description, got %v", worker)
	}
	skl, _ := worker["skills"].([]any)
	if len(skl) != 1 || skl[0] != "git-flow" {
		t.Fatalf("the list entry must carry the effective skill list, got %v", worker["skills"])
	}
	if worker["overlay"] != false {
		t.Fatalf("a seed with no user file is not an overlay, got %v", worker["overlay"])
	}

	// --- the single GET adds the body.
	rec = httptest.NewRecorder()
	p.handleWorkflowGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/worker", "worker", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workflows/worker: %d", rec.Code)
	}
	entry := skillsWebDoc(t, rec)["entry"].(map[string]any)
	if entry["body"] != "Base body of the worker workflow." {
		t.Fatalf("the single GET must carry the body, got %v", entry["body"])
	}

	// --- the compose preview.
	rec = httptest.NewRecorder()
	p.handleWorkflowCompose(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/worker/compose", "worker", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workflows/worker/compose: %d — %s", rec.Code, rec.Body.String())
	}
	cdoc := skillsWebDoc(t, rec)
	want := "Base body of the worker workflow.\n\nFollow the git flow branching model."
	if cdoc["text"] != want {
		t.Fatalf("the preview text must be the engine's bytes, got %q", cdoc["text"])
	}
	if cdoc["chars"] != float64(utf8.RuneCountInString(want)) {
		t.Fatalf("the char count must match the text, got %v", cdoc["chars"])
	}
	if cdoc["source"] != skillSourceShipped {
		t.Fatalf("the preview must name the source, got %v", cdoc["source"])
	}
	secs, _ := cdoc["sections"].([]any)
	if len(secs) != 2 {
		t.Fatalf("the preview must carry the sections, got %v", cdoc["sections"])
	}
	s0 := secs[0].(map[string]any)
	if s0["label"] != "BASE — WORKER.MD" || s0["kind"] != "base" {
		t.Fatalf("the first section must be the base, got %v", s0)
	}

	// --- the skills list carries used_by.
	rec = httptest.NewRecorder()
	p.handleSkillsGet(rec, skillsWebReq(t, http.MethodGet, "/api/skills", "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skills: %d", rec.Code)
	}
	skillsDoc := skillsWebDoc(t, rec)
	sks, _ := skillsDoc["skills"].([]any)
	var gitFlow map[string]any
	for _, s := range sks {
		m := s.(map[string]any)
		if m["name"] == "git-flow" {
			gitFlow = m
		}
	}
	if gitFlow == nil {
		t.Fatal("git-flow missing from the skills list")
	}
	usedBy, _ := gitFlow["used_by"].([]any)
	if len(usedBy) != 2 {
		t.Fatalf("git-flow must show worker + review, got %v", gitFlow["used_by"])
	}

	// --- attach through the route: overlay appears, seed untouched, the
	// compose preview grows the new skill.
	rec = httptest.NewRecorder()
	p.handleWorkflowAttach(rec, skillsWebReq(t, http.MethodPost, "/api/workflows/worker/attach", "worker",
		map[string]any{"skill": "release"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("attach: %d — %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "release") {
		t.Fatalf("the attach report must name the skill, got %s", rec.Body.String())
	}
	seedAfter, _ := os.ReadFile(seedPath)
	if string(seedBefore) != string(seedAfter) {
		t.Fatal("attach through the API must leave the seed byte-identical")
	}
	if !isRegularFile(filepath.Join(cat.userWorkflows, "worker.md")) {
		t.Fatal("attach through the API must create the user overlay")
	}
	rec = httptest.NewRecorder()
	p.handleWorkflowCompose(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/worker/compose", "worker", nil))
	cdoc = skillsWebDoc(t, rec)
	if !strings.Contains(cdoc["text"].(string), "Cut releases from main only.") {
		t.Fatalf("the preview must carry the attached skill, got %q", cdoc["text"])
	}

	// --- detach reverses it.
	rec = httptest.NewRecorder()
	p.handleWorkflowDetach(rec, skillsWebReq(t, http.MethodPost, "/api/workflows/worker/detach", "worker",
		map[string]any{"skill": "release"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("detach: %d — %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	p.handleWorkflowCompose(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/worker/compose", "worker", nil))
	cdoc = skillsWebDoc(t, rec)
	if strings.Contains(cdoc["text"].(string), "Cut releases from main only.") {
		t.Fatalf("detach must remove the skill from the preview, got %q", cdoc["text"])
	}

	// --- delete: the overlay goes, the seed is visible again.
	rec = httptest.NewRecorder()
	p.handleWorkflowDelete(rec, skillsWebReq(t, http.MethodDelete, "/api/workflows/worker", "worker", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d — %s", rec.Code, rec.Body.String())
	}
	if isRegularFile(filepath.Join(cat.userWorkflows, "worker.md")) {
		t.Fatal("delete must remove the user overlay")
	}
	rec = httptest.NewRecorder()
	p.handleWorkflowGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/worker", "worker", nil))
	entry = skillsWebDoc(t, rec)["entry"].(map[string]any)
	if entry["source"] != skillSourceShipped {
		t.Fatalf("after the overlay is deleted the seed must resolve again, got %v", entry["source"])
	}

	// --- a shipped-only delete refuses with the CLI's wording.
	rec = httptest.NewRecorder()
	p.handleWorkflowDelete(rec, skillsWebReq(t, http.MethodDelete, "/api/workflows/single", "single", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a shipped-only delete must refuse with 400, got %d — %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "shipped seeds are never deleted") {
		t.Fatalf("the refusal must carry the CLI's wording, got %s", rec.Body.String())
	}

	// --- unknown names are 404s on the read faces.
	rec = httptest.NewRecorder()
	p.handleWorkflowGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/nope", "nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET of an unknown workflow must be 404, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.handleWorkflowCompose(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/nope/compose", "nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("compose of an unknown workflow must be 404, got %d", rec.Code)
	}
}

// TestSkillsWebOverlayNote pins the Skills detail's overlay note: a shipped
// entry says editing copies it into the user catalog; once a user overlay
// exists the note says the entry overrides the seed; a user-only entry has
// no note.
func TestSkillsWebOverlayNote(t *testing.T) {
	cat := skillsWebFixture(t)
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir()}

	rec := httptest.NewRecorder()
	p.handleSkillGet(rec, skillsWebReq(t, http.MethodGet, "/api/skills/git-flow", "git-flow", nil))
	doc := skillsWebDoc(t, rec)
	entry := doc["entry"].(map[string]any)
	note := entry["overlay_note"].(string)
	if !strings.Contains(note, "copies it into") || !strings.Contains(note, cat.userSkills) {
		t.Fatalf("a shipped entry's note must name the copy-on-write target, got %q", note)
	}

	if _, _, _, err := skillsPutCore(cat, skillKindSkill, "git-flow",
		skillsPutFields{Description: skillsWebStr("mine")}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p.handleSkillGet(rec, skillsWebReq(t, http.MethodGet, "/api/skills/git-flow", "git-flow", nil))
	doc = skillsWebDoc(t, rec)
	entry = doc["entry"].(map[string]any)
	note = entry["overlay_note"].(string)
	if !strings.Contains(note, "overrides the shipped seed") {
		t.Fatalf("an overlay's note must say it overrides the seed, got %q", note)
	}

	if _, _, _, err := skillsPutCore(cat, skillKindSkill, "mine-only",
		skillsPutFields{Body: skillsWebStr("b")}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p.handleSkillGet(rec, skillsWebReq(t, http.MethodGet, "/api/skills/mine-only", "mine-only", nil))
	doc = skillsWebDoc(t, rec)
	entry = doc["entry"].(map[string]any)
	if entry["overlay_note"] != "" {
		t.Fatalf("a user-only entry has no overlay note, got %q", entry["overlay_note"])
	}
}

// LOCA-166 (O1 of story LOCA-164, docs/PLAN-skills-tools-alignment.md §3.1):
// the entry JSON carries the declared tools — forward-compatible metadata
// (§6: the screens do not render it yet, the editor does not expose it).
func TestSkillsWebEntryTools(t *testing.T) {
	// Hermetic vocabulary for the list's problems scan (no tools.json → the
	// shipped default categories; "design" is one of them).
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir())
	cat := skillsWebFixture(t)
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir()}
	skillsWrite(t, cat.userWorkflows, "tk", "---\ntools:\n  - design\n---\nTK-BODY\n")

	rec := httptest.NewRecorder()
	p.handleWorkflowGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/tk", "tk", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workflows/tk: %d — %s", rec.Code, rec.Body.String())
	}
	entry := skillsWebDoc(t, rec)["entry"].(map[string]any)
	if tools, _ := entry["tools"].([]any); len(tools) != 1 || tools[0] != "design" {
		t.Fatalf("the entry JSON must carry the declared tools, got %v", entry["tools"])
	}

	// The list carries it too — and an entry without declarations carries an
	// EMPTY list, never null (the view's nil-slice rule).
	rec = httptest.NewRecorder()
	p.handleWorkflowsGet(rec, skillsWebReq(t, http.MethodGet, "/api/workflows", "", nil))
	doc := skillsWebDoc(t, rec)
	wfs, _ := doc["workflows"].([]any)
	var tk, worker map[string]any
	for _, w := range wfs {
		m := w.(map[string]any)
		switch m["name"] {
		case "tk":
			tk = m
		case "worker":
			worker = m
		}
	}
	if tk == nil || worker == nil {
		t.Fatalf("list must carry tk and worker, got %v", doc["workflows"])
	}
	if tt, _ := tk["tools"].([]any); len(tt) != 1 || tt[0] != "design" {
		t.Fatalf("the list entry must carry the declared tools, got %v", tk["tools"])
	}
	if wt, ok := worker["tools"].([]any); !ok || wt == nil || len(wt) != 0 {
		t.Fatalf("an entry without declarations carries an empty tools list, got %v", worker["tools"])
	}
}

// LOCA-167 (O2 of story LOCA-164, docs/PLAN-skills-tools-alignment.md §3.2):
// the panel compose preview labels the strict pointer block as its own
// section — the same labelled-sections machinery the skill sections use,
// over the engine's own bytes (the join invariant is pinned above; here the
// preview's JSON face carries the label, the kind and the pointer line).
func TestSkillsWebComposePointerSection(t *testing.T) {
	// Hermetic vocabulary for the declaration check (no tools.json → the
	// shipped default categories; "design" is one of them).
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir())
	cat := skillsWebFixture(t)
	skillsWrite(t, cat.userWorkflows, "pw", "---\ntools:\n  - design\n---\nPW\n")
	// The resolver seam: design resolves to doop on the doop server — the
	// test never touches the live tools.json or the agent's registration file.
	cat.toolResolver = func(category string) (string, string, bool) {
		if category == "design" {
			return "doop", "doop", true
		}
		return "", "", false
	}
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir()}

	rec := httptest.NewRecorder()
	p.handleWorkflowCompose(rec, skillsWebReq(t, http.MethodGet, "/api/workflows/pw/compose", "pw", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workflows/pw/compose: %d — %s", rec.Code, rec.Body.String())
	}
	doc := skillsWebDoc(t, rec)
	const pointerLine = "- category \"design\" -> tool \"doop\" -> MCP server \"doop\" (declared by workflow \"pw\")"
	if text, _ := doc["text"].(string); text != "PW\n\n"+pointerLine {
		t.Fatalf("the preview text must be the base body plus the pointer block, got %q", text)
	}
	secs, _ := doc["sections"].([]any)
	if len(secs) != 2 {
		t.Fatalf("the preview must carry two sections (base + pointers), got %v", doc["sections"])
	}
	sec0, _ := secs[0].(map[string]any)
	sec1, _ := secs[1].(map[string]any)
	if sec0["label"] != "BASE — PW.MD" || sec0["kind"] != "base" {
		t.Fatalf("the first section must stay the base body, got %v", sec0)
	}
	if sec1["label"] != "TOOL POINTERS — PW" || sec1["kind"] != "pointers" || sec1["name"] != "pw" ||
		sec1["body"] != pointerLine {
		t.Fatalf("the pointer block must be its own labelled section, got %v", sec1)
	}
}
