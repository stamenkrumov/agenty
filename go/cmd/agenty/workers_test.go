package main

// LOCA-214 (O1 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
// the worker-type registry — the catalog's third family. A worker type is a
// named kind of worker session declaring linked catalog workflows keyed by
// spawn mode; the rotation spawn resolves its workflow through the registry
// instead of the retired workflowPromptPull/workflowPromptResume constants.
//
// Four faces are pinned here (plus the env-dir resolution):
//
//   - parsing (TestWorkerTypesParse): frontmatter required, body forbidden,
//     at least one binding — and the format is STRICT (an unknown key, an
//     unknown mode, a duplicate mode, a default mixed with keyed modes or an
//     empty binding is a parse error, never a silently dropped binding).
//   - lookup (TestWorkerTypesLookup): the catalog's precedent — shipped
//     seeds, a user entry overriding by identity, a miss naming where it
//     looked.
//   - resolution (TestWorkerTypesResolution): exact mode wins, a `default`
//     answers any mode, a miss is an error listing the bindings — never a
//     guessed workflow. Workflows returns the declaration-order, deduped
//     union the declared-server merge walks.
//   - validation (TestWorkerTypesValidate): a linked workflow that does not
//     exist is a validate problem naming the offending file; parse failures
//     are collected, not fatal; a nil registry is a no-op.
//
// Hermetic: every case runs in a t.TempDir() sandbox. The shipped seed's
// binding is pinned separately by TestSkillsSeedsWorkerTypeLinks
// (catalog_seeds_test.go).

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkerTypesParse — the file format. A valid document parses to its
// filename stem (the worker type id), its display-name and its bindings in
// declaration order; every broken shape below is a parse error, because a
// silently dropped key would rebind a spawn without anyone noticing.
func TestWorkerTypesParse(t *testing.T) {
	dir := t.TempDir()

	valid := skillsWrite(t, dir, "task-rotation", `---
name: Task rotation worker (descriptive — the id is the filename)
display-name: Task-rotation worker
workflows:
  - pull: worker
  - resume: worker-resume
---
`)
	doc, err := workerParseDoc(valid, skillSourceShipped)
	if err != nil {
		t.Fatalf("valid document must parse: %v", err)
	}
	if doc.Name != "task-rotation" {
		t.Errorf("Name = %q, want the filename stem %q", doc.Name, "task-rotation")
	}
	if doc.DisplayName != "Task-rotation worker" {
		t.Errorf("DisplayName = %q", doc.DisplayName)
	}
	if doc.Source != skillSourceShipped || doc.Path != valid {
		t.Errorf("source/path = %q/%q", doc.Source, doc.Path)
	}
	want := []workerBinding{{"pull", "worker"}, {"resume", "worker-resume"}}
	if len(doc.Workflows) != 2 || doc.Workflows[0] != want[0] || doc.Workflows[1] != want[1] {
		t.Fatalf("Workflows = %+v, want %+v (declaration order)", doc.Workflows, want)
	}

	// A single-workflow type: `default` alone, the answer to any mode.
	solo := skillsWrite(t, dir, "solo", "---\ndisplay-name: Solo\nworkflows:\n  - default: one\n---\n")
	sdoc, err := workerParseDoc(solo, skillSourceUser)
	if err != nil || len(sdoc.Workflows) != 1 || sdoc.Workflows[0] != (workerBinding{"default", "one"}) {
		t.Fatalf("default-alone document must parse: %+v (err %v)", sdoc, err)
	}

	cases := []struct{ name, content, wantErr string }{
		{"no frontmatter", "just text\n", "require a frontmatter block"},
		{"unterminated frontmatter", "---\ndisplay-name: x\n", "unterminated frontmatter"},
		{"unknown frontmatter key", "---\nskills:\n- ws\n---\n", "unknown frontmatter key 'skills'"},
		{"inline workflows value", "---\nworkflows: worker\n---\n", "not an inline value"},
		{"list item outside a list key", "---\n- pull: worker\n---\n", "outside any list key"},
		{"item without a colon", "---\nworkflows:\n  - worker\n---\n", "is not '- mode: workflow'"},
		{"unknown spawn mode", "---\nworkflows:\n  - push: worker\n---\n", "unknown spawn mode 'push'"},
		{"empty workflow", "---\nworkflows:\n  - pull:\n---\n", "empty workflow for mode 'pull'"},
		{"duplicate mode", "---\nworkflows:\n  - pull: a\n  - pull: b\n---\n", "duplicate spawn mode 'pull'"},
		{"default mixed with keyed modes", "---\nworkflows:\n  - default: a\n  - pull: b\n---\n", "'default' cannot mix with keyed modes"},
		{"non-empty body", "---\nworkflows:\n  - default: a\n---\n\nBODY\n", "carry no body"},
		{"no workflows key", "---\ndisplay-name: empty\n---\n", "declares no workflows"},
	}
	for _, tc := range cases {
		p := skillsWrite(t, dir, "bad-"+strings.ReplaceAll(tc.name, " ", "-"), tc.content)
		if _, err := workerParseDoc(p, skillSourceUser); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: expected a parse error containing %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}

// TestWorkerTypesLookup — the catalog's lookup precedent: user catalog
// first, shipped seeds second (override by identity); a miss names where it
// looked, and an unconfigured registry says so.
func TestWorkerTypesLookup(t *testing.T) {
	seedDir := t.TempDir()
	skillsWrite(t, seedDir, "task-rotation", "---\ndisplay-name: Shipped\nworkflows:\n  - default: w\n---\n")

	// Seed-only: the entry resolves as shipped, from the seed path.
	seedOnly := newWorkerCatalog("", seedDir)
	doc, err := seedOnly.Resolve("task-rotation")
	if err != nil {
		t.Fatalf("seed resolve: %v", err)
	}
	if doc.Source != skillSourceShipped || doc.Path != filepath.Join(seedDir, "task-rotation.md") {
		t.Fatalf("source/path = %q/%q", doc.Source, doc.Path)
	}

	// User override by identity: same id in the user dir wins, and the
	// document carries the user file's shape.
	userDir := t.TempDir()
	skillsWrite(t, userDir, "task-rotation", "---\ndisplay-name: Mine\nworkflows:\n  - default: mine\n---\n")
	both := newWorkerCatalog(userDir, seedDir)
	doc, err = both.Resolve("task-rotation")
	if err != nil || doc.Source != skillSourceUser || doc.DisplayName != "Mine" {
		t.Fatalf("user entry must override by identity: %+v (err %v)", doc, err)
	}

	// A miss lists where it looked.
	if _, err := both.Resolve("ghost"); err == nil || !strings.Contains(err.Error(), "looked in") {
		t.Fatalf("miss must name the looked-in paths, got %v", err)
	}
	// An unconfigured registry says so instead.
	if _, err := newWorkerCatalog("", "").Resolve("ghost"); err == nil ||
		!strings.Contains(err.Error(), "no worker-type directories configured") {
		t.Fatalf("unconfigured registry must say so, got %v", err)
	}
}

// TestWorkerTypesResolution — the registry query the spawn machinery makes,
// and its two faces: WorkflowFor (mode → workflow) and Workflows (the
// declaration-order, deduped union).
func TestWorkerTypesResolution(t *testing.T) {
	dir := t.TempDir()
	skillsWrite(t, dir, "task-rotation", "---\nworkflows:\n  - pull: zeta\n  - resume: alpha\n---\n")
	skillsWrite(t, dir, "solo", "---\nworkflows:\n  - default: one\n---\n")
	skillsWrite(t, dir, "dup", "---\nworkflows:\n  - pull: same\n  - resume: same\n---\n")
	c := newWorkerCatalog(dir, "")

	// Exact mode wins.
	for _, tc := range []struct{ name, mode, want string }{
		{"task-rotation", "pull", "zeta"},
		{"task-rotation", "resume", "alpha"},
		{"solo", "pull", "one"}, // default answers any mode
		{"solo", "resume", "one"},
	} {
		got, err := c.WorkflowFor(tc.name, tc.mode)
		if err != nil || got != tc.want {
			t.Fatalf("WorkflowFor(%s, %s) = %q (err %v), want %q", tc.name, tc.mode, got, err, tc.want)
		}
	}

	// A miss is an error listing the bindings — never a guessed workflow.
	if _, err := c.WorkflowFor("task-rotation", "default"); err == nil ||
		!strings.Contains(err.Error(), "no workflow for mode 'default'") ||
		!strings.Contains(err.Error(), "pull->zeta, resume->alpha") {
		t.Fatalf("mode miss must error with the binding list, got %v", err)
	}

	// Workflows: declaration order, first occurrence wins (deduped).
	got, err := c.Workflows("task-rotation")
	if err != nil || strings.Join(got, ",") != "zeta,alpha" {
		t.Fatalf("Workflows(task-rotation) = %v (err %v), want [zeta alpha]", got, err)
	}
	got, err = c.Workflows("dup")
	if err != nil || strings.Join(got, ",") != "same" {
		t.Fatalf("Workflows(dup) = %v (err %v), want [same] (deduped)", got, err)
	}
}

// TestWorkerTypesValidate — the missing-reference rule (compose rule 3)
// applied to worker types: a linked workflow that does not exist is a
// validate problem naming the offending file; parse failures are collected
// into problems instead of aborting the scan; a nil registry is a no-op.
func TestWorkerTypesValidate(t *testing.T) {
	seedDir := t.TempDir()
	skillsWrite(t, seedDir, "ok", "---\nworkflows:\n  - default: worker\n---\n")
	skillsWrite(t, seedDir, "ghost", "---\nworkflows:\n  - default: nope\n---\n")
	skillsWrite(t, seedDir, "broken", "not frontmatter\n")
	c := newWorkerCatalog("", seedDir)

	union := map[string]*skillDoc{"worker": {}}

	var problems []string
	c.validateWorkerRefs(&problems, union)
	if len(problems) != 2 {
		t.Fatalf("expected exactly 2 problems (the ghost ref + the parse failure), got %v", problems)
	}
	var ghost, parse string
	for _, p := range problems {
		if strings.Contains(p, "workflow 'nope' not found") {
			ghost = p
		}
		if strings.Contains(p, "frontmatter") {
			parse = p
		}
	}
	if ghost == "" || !strings.Contains(ghost, filepath.Join(seedDir, "ghost.md")) {
		t.Fatalf("the missing ref must be a problem naming the offending file, got %q", ghost)
	}
	if parse == "" || !strings.Contains(parse, filepath.Join(seedDir, "broken.md")) {
		t.Fatalf("the parse failure must be collected naming the file, got %q", parse)
	}

	// Every ref present → no problems.
	union["nope"] = &skillDoc{}
	problems = nil
	c.validateWorkerRefs(&problems, union)
	if len(problems) != 1 { // still the parse failure
		t.Fatalf("all refs present: only the parse failure may remain, got %v", problems)
	}

	// A nil registry is a no-op (registries are optional — the pre-214 test
	// shape and the legacy no-catalog path build catalogs without one).
	var nilCat *workerCatalog
	problems = nil
	nilCat.validateWorkerRefs(&problems, nil)
	if len(problems) != 0 {
		t.Fatalf("nil registry must be a no-op, got %v", problems)
	}
}

// TestWorkerTypesEnvDirs — the user-dir resolution: $AGENTY_WORKERS_DIR
// wins, else <confDir>/workers, else nothing.
func TestWorkerTypesEnvDirs(t *testing.T) {
	confDir := filepath.Join(t.TempDir(), "conf")

	t.Setenv("AGENTY_WORKERS_DIR", "")
	if got := workerUserDir(confDir); got != filepath.Join(confDir, "workers") {
		t.Fatalf("workerUserDir = %q, want %q", got, filepath.Join(confDir, "workers"))
	}
	custom := filepath.Join(t.TempDir(), "custom")
	t.Setenv("AGENTY_WORKERS_DIR", custom)
	if got := workerUserDir(confDir); got != custom {
		t.Fatalf("AGENTY_WORKERS_DIR must win: %q, want %q", got, custom)
	}
	t.Setenv("AGENTY_WORKERS_DIR", "")
	if got := workerUserDir(""); got != "" {
		t.Fatalf("no config dir and no env → no user dir, got %q", got)
	}
}
