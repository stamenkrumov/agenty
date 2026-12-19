package main

// LOCA-149 unit tests for the skills & workflows catalog engine
// (docs/PLAN-skills-catalog.md §2–3.1). The engine is pure — these tests
// build throwaway catalogs in t.TempDir() and pin the file format, the
// user-overrides-shipped lookup, the extends/skill composition order, the
// error contract (cycles, missing references) and determinism. The
// suite-level contract is pinned by the "skills catalog engine" section of
// tests/smoke.sh, which requires these named tests to pass.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// skillsWrite lays down one catalog file and returns its path.
func skillsWrite(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSkillsCatalogParseFrontmatter(t *testing.T) {
	dir := t.TempDir()
	full := skillsWrite(t, dir, "worker", `---
name: worker
extends: single            # inline comment must be stripped
description: Worker session
skills:
  - board-workflow
  - git-flow   # also strippable
---

Base prompt body — plain text for the agent.
`)
	doc, err := skillsParseDoc(full, skillSourceUser)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if doc.Name != "worker" || doc.Source != skillSourceUser {
		t.Fatalf("name/source: %q/%q", doc.Name, doc.Source)
	}
	if doc.Extends != "single" {
		t.Fatalf("extends must strip the inline comment, got %q", doc.Extends)
	}
	if doc.Description != "Worker session" {
		t.Fatalf("description: %q", doc.Description)
	}
	if strings.Join(doc.Skills, ",") != "board-workflow,git-flow" {
		t.Fatalf("skills list: %v", doc.Skills)
	}
	if doc.Body != "Base prompt body — plain text for the agent." {
		t.Fatalf("body: %q", doc.Body)
	}

	// No frontmatter → the whole file is the body; name = filename stem.
	plain := skillsWrite(t, dir, "plain", "Just a body, no frontmatter.\n")
	doc2, err := skillsParseDoc(plain, skillSourceShipped)
	if err != nil {
		t.Fatalf("parse plain: %v", err)
	}
	if doc2.Name != "plain" || doc2.Body != "Just a body, no frontmatter." ||
		doc2.Extends != "" || len(doc2.Skills) != 0 {
		t.Fatalf("plain doc: %+v", doc2)
	}

	// Unterminated frontmatter → error.
	bad := skillsWrite(t, dir, "bad", "---\nname: x\nno closing delimiter\n")
	if _, err := skillsParseDoc(bad, skillSourceUser); err == nil {
		t.Fatal("unterminated frontmatter must fail")
	}

	// Unknown frontmatter key → error naming the key (a silently dropped
	// key would compose the wrong prompt).
	unknown := skillsWrite(t, dir, "unknown", "---\nname: x\nskillz: a\n---\nbody\n")
	_, err = skillsParseDoc(unknown, skillSourceUser)
	if err == nil || !strings.Contains(err.Error(), "skillz") {
		t.Fatalf("unknown key must fail naming it, got %v", err)
	}

	// Inline value on the list key → error (block list only).
	inl := skillsWrite(t, dir, "inline", "---\nskills: [a, b]\n---\nbody\n")
	if _, err := skillsParseDoc(inl, skillSourceUser); err == nil {
		t.Fatal("inline skills value must fail")
	}

	// Frontmatter only → empty body (the `single` seed shape).
	empty := skillsWrite(t, dir, "empty", "---\nname: empty\n---\n")
	doc3, err := skillsParseDoc(empty, skillSourceUser)
	if err != nil || doc3.Body != "" {
		t.Fatalf("frontmatter-only doc: %+v, err %v", doc3, err)
	}
}

func TestSkillsCatalogComposeOrder(t *testing.T) {
	wf := t.TempDir()
	sk := t.TempDir()
	skillsWrite(t, sk, "s1", "SKILL-ONE\n")
	skillsWrite(t, sk, "s2", "SKILL-TWO\n")
	skillsWrite(t, wf, "g", "G-BODY\n")
	skillsWrite(t, wf, "p", "---\nextends: g\n---\nP-BODY\n")
	skillsWrite(t, wf, "w", "---\nextends: p\nskills:\n  - s1\n  - s2\n---\nW-BODY\n")
	c := newSkillCatalog("", "", wf, sk)

	got, err := c.Compose("w")
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	want := "G-BODY\n\nP-BODY\n\nW-BODY\n\nSKILL-ONE\n\nSKILL-TWO"
	if got != want {
		t.Fatalf("compose order:\n got %q\nwant %q", got, want)
	}

	// Empty sections contribute nothing: a body-less workflow with skills
	// composes to the skills alone.
	skillsWrite(t, wf, "nosk", "---\nskills:\n  - s1\n---\n")
	got, err = c.Compose("nosk")
	if err != nil || got != "SKILL-ONE" {
		t.Fatalf("body-less workflow: got %q err %v", got, err)
	}

	// `single` shape: no body, no attachments → the empty string, no error.
	skillsWrite(t, wf, "single", "---\nname: single\n---\n")
	got, err = c.Compose("single")
	if err != nil || got != "" {
		t.Fatalf("single must compose to empty: got %q err %v", got, err)
	}
}

func TestSkillsCatalogSkillInheritance(t *testing.T) {
	wf := t.TempDir()
	sk := t.TempDir()
	skillsWrite(t, sk, "s1", "SKILL-ONE\n")
	skillsWrite(t, sk, "s2", "SKILL-TWO\n")
	skillsWrite(t, sk, "sb", "SKILL-BASE\n")
	skillsWrite(t, sk, "sa", "---\nextends: sb\n---\nSKILL-ADVANCED\n")
	skillsWrite(t, wf, "p", "---\nskills:\n  - s1\n  - s2\n---\nP-BODY\n")
	skillsWrite(t, wf, "child", "---\nextends: p\n---\nC-BODY\n")
	skillsWrite(t, wf, "repl", "---\nextends: p\nskills:\n  - s2\n---\nR-BODY\n")
	skillsWrite(t, wf, "useskill", "---\nskills:\n  - sa\n---\nUSER-BODY\n")
	c := newSkillCatalog("", "", wf, sk)

	// Rule 2: no skills: → inherits the parent's attachment list.
	got, err := c.Compose("child")
	if err != nil {
		t.Fatalf("compose child: %v", err)
	}
	want := "P-BODY\n\nC-BODY\n\nSKILL-ONE\n\nSKILL-TWO"
	if got != want {
		t.Fatalf("inherited list:\n got %q\nwant %q", got, want)
	}

	// A declared list REPLACES the parent's.
	got, err = c.Compose("repl")
	if err != nil {
		t.Fatalf("compose repl: %v", err)
	}
	want = "P-BODY\n\nR-BODY\n\nSKILL-TWO"
	if got != want {
		t.Fatalf("replaced list:\n got %q\nwant %q", got, want)
	}

	// Skills extend skills: the skill's own chain composes (ancestor first).
	got, err = c.Compose("useskill")
	if err != nil {
		t.Fatalf("compose useskill: %v", err)
	}
	want = "USER-BODY\n\nSKILL-BASE\n\nSKILL-ADVANCED"
	if got != want {
		t.Fatalf("skill chain:\n got %q\nwant %q", got, want)
	}
}

func TestSkillsCatalogExtendsCycle(t *testing.T) {
	wf := t.TempDir()
	sk := t.TempDir()
	skillsWrite(t, wf, "a", "---\nextends: b\n---\nA\n")
	skillsWrite(t, wf, "b", "---\nextends: a\n---\nB\n")
	skillsWrite(t, wf, "self", "---\nextends: self\n---\nS\n")
	skillsWrite(t, wf, "attach", "---\nskills:\n  - sA\n---\nATT\n")
	skillsWrite(t, sk, "sA", "---\nskills:\n  - sB\n---\nSA\n")
	skillsWrite(t, sk, "sB", "---\nskills:\n  - sA\n---\nSB\n")
	c := newSkillCatalog("", "", wf, sk)

	for _, name := range []string{"a", "self"} {
		_, err := c.Compose(name)
		if err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Fatalf("extends cycle %q: got %v", name, err)
		}
	}
	_, err := c.Compose("attach")
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("attachment cycle: got %v", err)
	}
}

func TestSkillsCatalogMissingReference(t *testing.T) {
	wf := t.TempDir()
	skillsWrite(t, wf, "noskill", "---\nskills:\n  - ghost\n---\nBODY\n")
	skillsWrite(t, wf, "noext", "---\nextends: ghost\n---\nBODY\n")
	c := newSkillCatalog("", "", wf, "")

	_, err := c.Compose("noskill")
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("missing skill ref must error naming it, got %v", err)
	}
	_, err = c.Compose("noext")
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("missing extends must error naming it, got %v", err)
	}
	_, err = c.Compose("nonexistent")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing workflow must error, got %v", err)
	}
}

func TestSkillsCatalogUserOverrideSeed(t *testing.T) {
	userWf := t.TempDir()
	userSk := t.TempDir()
	seedWf := t.TempDir()
	seedSk := t.TempDir()
	skillsWrite(t, seedSk, "s1", "SKILL-ONE\n")
	skillsWrite(t, seedWf, "worker", "---\nskills:\n  - s1\n---\nSEED-BODY\n")
	skillsWrite(t, seedWf, "base", "BASE-BODY\n")
	// Override by identity: the same-named user entry wins outright.
	skillsWrite(t, userWf, "worker", "OVERRIDE-BODY\n")
	// Compose by reference: a user entry extending a shipped workflow.
	skillsWrite(t, userWf, "review", "---\nextends: base\n---\nREVIEW-BODY\n")
	c := newSkillCatalog(userWf, userSk, seedWf, seedSk)

	got, err := c.Compose("worker")
	if err != nil || got != "OVERRIDE-BODY" {
		t.Fatalf("user entry must override the seed: got %q err %v", got, err)
	}
	got, err = c.Compose("review")
	if err != nil {
		t.Fatalf("compose review: %v", err)
	}
	// The extends reference resolves through the shipped workflow (the user
	// catalog has no "base"), so the seed body comes first.
	want := "BASE-BODY\n\nREVIEW-BODY"
	if got != want {
		t.Fatalf("extends-by-reference:\n got %q\nwant %q", got, want)
	}
	doc, err := c.skillsResolve(skillKindWorkflow, "worker")
	if err != nil || doc.Source != skillSourceUser {
		t.Fatalf("resolve must report the user source, got %+v err %v", doc, err)
	}
}

func TestSkillsCatalogDeterminism(t *testing.T) {
	wf := t.TempDir()
	sk := t.TempDir()
	skillsWrite(t, sk, "s1", "ONE\n")
	skillsWrite(t, sk, "s2", "TWO\n")
	skillsWrite(t, wf, "base", "BASE\n")
	skillsWrite(t, wf, "w", "---\nextends: base\nskills:\n  - s1\n  - s2\n---\nW\n")
	c1 := newSkillCatalog("", "", wf, sk)
	c2 := newSkillCatalog("", "", wf, sk)
	first, err := c1.Compose("w")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		again, err := c2.Compose("w")
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("composition is not deterministic:\n %q\n!=\n%q", again, first)
		}
	}
}

func TestSkillsCatalogValidate(t *testing.T) {
	userWf := t.TempDir()
	userSk := t.TempDir()
	seedWf := t.TempDir()
	seedSk := t.TempDir()
	skillsWrite(t, seedSk, "s1", "ONE\n")
	skillsWrite(t, seedWf, "ok", "---\nskills:\n  - s1\n---\nOK\n")
	// user workflows: valid, missing skill ref, missing extends, extends
	// cycle, unparseable file. user skills: an attachment cycle.
	skillsWrite(t, userWf, "good", "---\nskills:\n  - s1\n---\nGOOD\n")
	skillsWrite(t, userWf, "missingskill", "---\nskills:\n  - ghost\n---\nM\n")
	skillsWrite(t, userWf, "missingext", "---\nextends: ghost\n---\nM\n")
	skillsWrite(t, userWf, "cycA", "---\nextends: cycB\n---\nA\n")
	skillsWrite(t, userWf, "cycB", "---\nextends: cycA\n---\nB\n")
	skillsWrite(t, userWf, "broken", "---\nname: x\nskillz: a\n---\nB\n")
	skillsWrite(t, userSk, "attA", "---\nskills:\n  - attB\n---\nA\n")
	skillsWrite(t, userSk, "attB", "---\nskills:\n  - attA\n---\nB\n")
	c := newSkillCatalog(userWf, userSk, seedWf, seedSk)

	problems := c.Validate()
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		"missingskill.md: skill 'ghost' not found",
		"missingext.md: workflow 'ghost' not found",
		"cycA.md: workflow extends cycle",
		"attB.md: skill attachment cycle",
		"broken.md: unknown frontmatter key 'skillz'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("validate must report %q, got:\n%s", want, joined)
		}
	}
	// The valid entries produce no problems.
	if strings.Contains(joined, "good.md") || strings.Contains(joined, "ok.md") {
		t.Fatalf("valid entry must not be reported:\n%s", joined)
	}

	// A clean catalog validates with no problems.
	cleanWf := t.TempDir()
	cleanSk := t.TempDir()
	skillsWrite(t, cleanSk, "s1", "ONE\n")
	skillsWrite(t, cleanWf, "w", "---\nskills:\n  - s1\n---\nW\n")
	if problems := newSkillCatalog(cleanWf, cleanSk, "", "").Validate(); len(problems) != 0 {
		t.Fatalf("clean catalog must validate empty, got %v", problems)
	}
}

func TestSkillsCatalogEnvDirs(t *testing.T) {
	t.Setenv("AGENTY_WORKFLOWS_DIR", "/tmp/fix/workflows")
	t.Setenv("AGENTY_SKILLS_DIR", "/tmp/fix/skills")
	c := skillsCatalogFromEnv()
	if c.userWorkflows != "/tmp/fix/workflows" || c.userSkills != "/tmp/fix/skills" {
		t.Fatalf("env overrides must win, got %q / %q", c.userWorkflows, c.userSkills)
	}

	t.Setenv("AGENTY_WORKFLOWS_DIR", "")
	t.Setenv("AGENTY_SKILLS_DIR", "")
	t.Setenv("AGENTY_CONFIG_DIR", "/tmp/fix/conf")
	c = skillsCatalogFromEnv()
	if c.userWorkflows != "/tmp/fix/conf/workflows" || c.userSkills != "/tmp/fix/conf/skills" {
		t.Fatalf("config-dir defaults, got %q / %q", c.userWorkflows, c.userSkills)
	}
}

// skillsCatalogOnlyID returns the first id of the COMMITTED tool catalog
// that the tool-reference vocabulary does not know — a catalog-only id, the
// browse-only contract's test subject (docs/TOOL-CATALOG.md: the catalog
// never feeds resolution). The catalog is located from this file's own path
// (the seeds tests' runtime.Caller precedent), so the test is
// working-directory independent.
func skillsCatalogOnlyID(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile),
		"..", "..", "..", "config", "tool-catalog.json"))
	if err != nil {
		t.Fatalf("read committed tool catalog: %v", err)
	}
	var doc struct {
		Categories map[string][]struct {
			ID string `json:"id"`
		} `json:"categories"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse committed tool catalog: %v", err)
	}
	vocab := skillsLoadToolVocab()
	cats := make([]string, 0, len(doc.Categories))
	for name := range doc.Categories {
		cats = append(cats, name)
	}
	sort.Strings(cats)
	for _, name := range cats {
		for _, e := range doc.Categories[name] {
			if e.ID != "" && !vocab.known(e.ID) {
				return e.ID
			}
		}
	}
	t.Fatal("the committed catalog carries no id outside the tool vocabulary — the test's premise broke")
	return ""
}

// LOCA-166 (O1 of story LOCA-164, docs/PLAN-skills-tools-alignment.md §3.1):
// the `tools:` frontmatter — declared tool categories / adapter ids, the
// vocabulary Validate() and compose-time validation check against. The
// vocabulary is hermetic: a throwaway config dir (no tools.json → the
// shipped default categories) and the test binary's unreachable adapters
// tree (→ the shipped fallback registry: doop, paca, playwright).
func TestSkillsCatalogToolsMetadata(t *testing.T) {
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir())

	wf := t.TempDir()
	sk := t.TempDir()
	skillsWrite(t, wf, "okwf", "---\ntools:\n  - design\n  - paca\n---\nW-BODY\n")
	skillsWrite(t, sk, "oksk", "---\ntools:\n  - project-management\n---\nS-BODY\n")
	skillsWrite(t, wf, "badcat", "---\ntools:\n  - bogus-category\n---\nB\n")
	skillsWrite(t, wf, "badid", "---\ntools:\n  - not-a-tool\n---\nB\n")
	catalogID := skillsCatalogOnlyID(t)
	skillsWrite(t, wf, "badcatalog", "---\ntools:\n  - "+catalogID+"\n---\nB\n")
	skillsWrite(t, wf, "inline", "---\ntools: design\n---\nB\n")
	skillsWrite(t, sk, "badtool", "---\ntools:\n  - not-a-tool\n---\nB\n")
	skillsWrite(t, wf, "attachbad", "---\nskills:\n  - badtool\n---\nA\n")
	c := newSkillCatalog("", "", wf, sk)

	// Parse: the block list lands on doc.Tools, both entry kinds.
	doc, err := c.skillsResolve(skillKindWorkflow, "okwf")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if strings.Join(doc.Tools, ",") != "design,paca" {
		t.Fatalf("tools list: %v", doc.Tools)
	}
	sdoc, err := c.skillsResolve(skillKindSkill, "oksk")
	if err != nil || strings.Join(sdoc.Tools, ",") != "project-management" {
		t.Fatalf("skill tools: %v err %v", sdoc, err)
	}
	// An inline value is the same error shape as skills:'s (block list only).
	if _, err := skillsParseDoc(filepath.Join(wf, "inline.md"), skillSourceUser); err == nil ||
		!strings.Contains(err.Error(), "'tools:'") {
		t.Fatalf("inline tools must fail like skills:, got %v", err)
	}

	// Validate: valid declarations clean; unknown category / unknown id /
	// catalog id each reported, naming the file.
	joined := strings.Join(c.Validate(), "\n")
	for _, want := range []string{
		"badcat.md: unknown tool reference 'bogus-category'",
		"badid.md: unknown tool reference 'not-a-tool'",
		"badcatalog.md: unknown tool reference '" + catalogID + "'",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("validate must report %q, got:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "okwf.md") || strings.Contains(joined, "oksk.md") {
		t.Fatalf("valid tool declarations must not be reported:\n%s", joined)
	}

	// Compose-time validation: an unknown reference fails compose naming the
	// entry — the workflow's own, or an attached skill's; a valid declaration
	// composes byte-exact (O1 injects nothing — pointer injection is O2).
	if _, err := c.Compose("badcat"); err == nil || !strings.Contains(err.Error(), "bogus-category") {
		t.Fatalf("compose must fail on the unknown category, got %v", err)
	}
	if _, err := c.Compose("badid"); err == nil || !strings.Contains(err.Error(), "not-a-tool") {
		t.Fatalf("compose must fail on the unknown id, got %v", err)
	}
	if _, err := c.Compose("badcatalog"); err == nil || !strings.Contains(err.Error(), catalogID) {
		t.Fatalf("compose must refuse the catalog id, got %v", err)
	}
	if _, err := c.Compose("attachbad"); err == nil || !strings.Contains(err.Error(), "not-a-tool") {
		t.Fatalf("compose must fail on an attached skill's unknown ref, got %v", err)
	}
	got, err := c.Compose("okwf")
	if err != nil || got != "W-BODY" {
		t.Fatalf("valid declaration must compose byte-exact: got %q err %v", got, err)
	}
}
