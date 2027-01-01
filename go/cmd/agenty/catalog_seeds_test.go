package main

// LOCA-157 re-pins the shipped catalog seeds' byte-identity contract
// (docs/PLAN-skills-catalog.md §3.2, story LOCA-148; reconciliation task
// LOCA-157): the seeds split the RICH production prompt lineage —
// templates/prompt-pull.md and templates/prompt-continue.md, the text
// sessions received before LOCA-152 (LOCA-158 keeps them in the repo as
// frozen lineage anchors; install.sh no longer seeds their copies into
// ~/.config/agenty/) — into templates/workflows/ + templates/skills/.
// The core contract is byte-identity against the template files (the
// untouched oracle):
//
//	Compose("worker")         == templates/prompt-pull.md
//	Compose("worker-resume")  == templates/prompt-continue.md
//
// (modulo the single trailing newline the spawn path appends). The
// condensed builtin fallbacks (prompts.go / watch.sh) stay what they were —
// LOCA-158: the degraded tail of the compose → builtin chain — but they are
// no longer the seeds' oracle: LOCA-150/156 cut the seeds from the builtins, so
// LOCA-152's compose path silently swapped production spawns from the rich
// ~17 KB lineage to the condensed ~7 KB builtins. LOCA-157 reconciles.
//
// The workflow base body carries the session-intent paragraph; the attached
// skills carry the remaining sections in template order. The numbered-rules
// block (steps 1–7 + BLOCKED + PATHS) stays whole per variant — the engine
// joins parts with a blank line and the block has no internal blank lines to
// split on, so splitting it would change the bytes (PLAN §3.2: byte-identity
// first, DRY second): work-process-pull and work-process-resume are
// near-duplicates by design. TestSkillsSeedsPartitionTemplates pins the
// extraction losslessly; the attachment list itself is pinned by
// TestSkillsSeedsWorkerAttachesSkills. The suite-level contract is pinned by
// the "skills catalog seeds" section of tests/smoke.sh, which requires these
// named tests to pass.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// skillsSeedsCatalog builds the catalog over the repo's shipped seed
// directories, resolved from this test file's own location (go/cmd/agenty →
// ../../../templates) so the test is independent of the working directory.
// No user dirs: the seeds compose exactly as shipped.
func skillsSeedsCatalog(t *testing.T) *skillCatalog {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	// go/cmd/agenty → repo root is three levels up.
	templates := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "templates")
	// LOCA-214: the worker-type seeds ride along (templates/workers/).
	return newSkillCatalogWithWorkers("", "",
		filepath.Join(templates, "workflows"),
		filepath.Join(templates, "skills"),
		"",
		filepath.Join(templates, "workers"))
}

// skillsSeedsTemplate reads one rich template file — the LOCA-157 oracle —
// and returns its content without the single trailing newline the file ends
// with: Compose never emits a trailing newline, and the spawn path appends
// one when it writes the prompt file.
func skillsSeedsTemplate(t *testing.T, name string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile),
		"..", "..", "..", "templates", name))
	if err != nil {
		t.Fatalf("read template %s: %v", name, err)
	}
	return strings.TrimRight(string(b), "\n")
}

// skillsFirstDiff reports the first byte where got and want diverge (with
// context), or the length difference when the prefixes agree — so a
// byte-identity failure is debuggable without dumping 17 KB of prompt.
func skillsFirstDiff(got, want string) string {
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			lo := max(0, i-20)
			hi := min(i+20, len(got))
			hiw := min(i+20, len(want))
			return fmt.Sprintf("first difference at byte %d: got %q, want %q",
				i, got[lo:hi], want[lo:hiw])
		}
	}
	if len(got) != len(want) {
		return fmt.Sprintf("prefixes equal; lengths %d vs %d", len(got), len(want))
	}
	return "identical"
}

// TestSkillsSeedsByteIdentity — the story's core contract (LOCA-150
// acceptance criterion 1, re-pinned by LOCA-157): the composed worker
// workflows are byte-identical to the rich production prompt templates — the
// lineage sessions actually receive through the legacy prompt files, the
// untouched oracle.
func TestSkillsSeedsByteIdentity(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for wf, tmpl := range skillsSeedTemplates {
		want := skillsSeedsTemplate(t, tmpl)
		got, err := c.Compose(wf)
		if err != nil {
			t.Fatalf("Compose(%q): %v", wf, err)
		}
		if got != want {
			t.Fatalf("Compose(%q) not byte-identical to templates/%s — %s",
				wf, tmpl, skillsFirstDiff(got, want))
		}
	}
}

// TestSkillsSeedsSingleEmpty — acceptance criterion 2: `single` composes to
// the empty string (opt-in injection: nothing is sent until the user
// attaches skills). LOCA-279 re-cuts the maintenance half: `maintenance`
// was the same empty shape (named extension point, no attachments yet —
// PLAN-skills-catalog.md §2) until the quality-baseline contract attached
// to it; it now composes to exactly that one skill's body, and `single`
// keeps the empty shape (still no attachments — opt-in by design).
func TestSkillsSeedsSingleEmpty(t *testing.T) {
	c := skillsSeedsCatalog(t)
	got, err := c.Compose("single")
	if err != nil {
		t.Fatalf("Compose(%q): %v", "single", err)
	}
	if got != "" {
		t.Fatalf("Compose(%q) = %q, want the empty string", "single", got)
	}
	sdoc, err := c.skillsResolve(skillKindSkill, "quality-baseline")
	if err != nil {
		t.Fatalf("resolve skill quality-baseline: %v", err)
	}
	got, err = c.Compose("maintenance")
	if err != nil {
		t.Fatalf("Compose(%q): %v", "maintenance", err)
	}
	if got != sdoc.Body {
		t.Fatalf("Compose(%q) does not compose to exactly the quality-baseline "+
			"body — %s", "maintenance", skillsFirstDiff(got, sdoc.Body))
	}
}

// TestSkillsSeedsValidate — acceptance criterion 2: every seed file passes
// Validate() (no parse errors, no missing extends/skill references, no
// cycles). The seed set is self-contained by design (PLAN §3.2: no extends
// among the shipped seeds).
func TestSkillsSeedsValidate(t *testing.T) {
	c := skillsSeedsCatalog(t)
	if problems := c.Validate(); len(problems) > 0 {
		t.Fatalf("seeds do not validate: %s", strings.Join(problems, "; "))
	}
}

// skillsSeedOrders maps each worker workflow to its ordered attached skills —
// the LOCA-157 extraction map: the workflow's base body is the template's
// session-intent paragraph, and these skills carry the remaining sections in
// template order. The thirteen sections shared by both templates are one
// skill each; the numbered-rules block differs between pull and resume
// (steps 1, 2 and 6) and stays a separate, whole skill per variant —
// byte-identity first, DRY second.
//
// LOCA-160 extends the shared span set with the five process areas the
// LOCA-159 skeleton re-cut left without a skill home — context-window
// monitoring, test quality, the story procedure, the code-review workflow
// and dependency hygiene — so a re-aligned project's session receives them
// from the catalog instead of its project instruction file. They join the attachment list
// between mutation-suspension and the work-process skill (the numbered
// rules stay last); context-window sits with the other context discipline
// (context-economy). LOCA-190 inserts project-context into that same
// context-discipline cluster (after context-window): the per-project
// context digest the watcher builds, mirrored paragraph-for-paragraph into
// both frozen anchors in the same commit.
//
// LOCA-207 inserts agenty-mcp into the tool/capability cluster (after
// design-tool): the awareness note that the built-in agenty MCP server is
// registered for the session and its authoring tools can create custom and
// single-use workflows for complex tasks — mirrored paragraph-for-paragraph
// into both frozen anchors in the same commit (the LOCA-190 pattern).
//
// LOCA-239 (O1 of story LOCA-233, docs/PLAN-secure-dangerous-ops.md §2–§3)
// inserts safe-operations — the framework safety layer (boundary model,
// destructive catalog, ask-first / notify-after, autonomy preservation) —
// right before the work-process skill (the numbered rules stay last),
// mirrored paragraph-for-paragraph into both frozen anchors in the same
// commit.
//
// LOCA-279 (O3 of story LOCA-273, docs/PLAN-bootstrap-autosetup.md §4.5)
// inserts quality-baseline — the baseline contract every session is held to
// (pinned gate command, what the gate covers, the ratchet rule, the
// incident-derived guard-test pattern, no duplicated bootstrap tasks) —
// right after test-quality (the quality cluster), mirrored paragraph-for-
// paragraph into both frozen anchors in the same commit; the maintenance
// workflow attaches it too (the first attachment to that extension point).
var skillsSeedOrders = map[string][]string{
	"worker": {"communication-style", "context-economy", "context-window",
		"project-context", "docs-state", "operator-messages", "design-tool",
		"agenty-mcp", "mutation-suspension", "test-quality", "quality-baseline",
		"story-procedure", "code-review-workflow", "dependency-hygiene",
		"safe-operations", "work-process-pull"},
	"worker-resume": {"communication-style", "context-economy", "context-window",
		"project-context", "docs-state", "operator-messages", "design-tool",
		"agenty-mcp", "mutation-suspension", "test-quality", "quality-baseline",
		"story-procedure", "code-review-workflow", "dependency-hygiene",
		"safe-operations", "work-process-resume"},
}

// skillsSeedTemplates maps each worker workflow to its oracle template file
// — the rich production lineage the seeds must reproduce byte-for-byte.
var skillsSeedTemplates = map[string]string{
	"worker":        "prompt-pull.md",
	"worker-resume": "prompt-continue.md",
}

// TestSkillsSeedsPartitionTemplates — the extraction is lossless: the
// workflow's base body (the session-intent paragraph) followed by the
// ordered skill bodies, joined with the blank line that separates the
// template's sections, reproduce the template exactly. This pins every seed
// file against the oracle — a dropped or mistyped sentence fails here even
// though Validate() stays green.
func TestSkillsSeedsPartitionTemplates(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for wf, skills := range skillsSeedOrders {
		doc, err := c.skillsResolve(skillKindWorkflow, wf)
		if err != nil {
			t.Fatalf("%s: workflow: %v", wf, err)
		}
		parts := []string{doc.Body}
		for _, sk := range skills {
			sdoc, err := c.skillsResolve(skillKindSkill, sk)
			if err != nil {
				t.Fatalf("%s: skill %q: %v", wf, sk, err)
			}
			parts = append(parts, sdoc.Body)
		}
		got := strings.Join(parts, "\n\n")
		want := skillsSeedsTemplate(t, skillsSeedTemplates[wf])
		if got != want {
			t.Fatalf("%s: base body + skill spans do not partition templates/%s — %s",
				wf, skillsSeedTemplates[wf], skillsFirstDiff(got, want))
		}
	}
}

// TestSkillsSeedsWorkerAttachesSkills — LOCA-157: the worker workflows carry
// the session-intent paragraph as their base body and attach the category
// skills in template order. (Before LOCA-157 the seeds were cut from the
// condensed builtins with an empty base body; the rich lineage's session
// intent — the paragraph that tells the session what kind of run this is —
// is the workflow's own body again.)
func TestSkillsSeedsWorkerAttachesSkills(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for wf, skills := range skillsSeedOrders {
		doc, err := c.skillsResolve(skillKindWorkflow, wf)
		if err != nil {
			t.Fatalf("resolve workflow %q: %v", wf, err)
		}
		wantBody := strings.SplitN(skillsSeedsTemplate(t, skillsSeedTemplates[wf]),
			"\n\n", 2)[0]
		if doc.Body != wantBody {
			t.Fatalf("%s: the base body must be the template's session-intent "+
				"paragraph — %s", wf, skillsFirstDiff(doc.Body, wantBody))
		}
		if strings.Join(doc.Skills, ",") != strings.Join(skills, ",") {
			t.Fatalf("%s: attached skills = %v, want %v", wf, doc.Skills, skills)
		}
	}
}

// TestSkillsSeedsAgentyMcpAwareness — LOCA-207: every worker session
// receives the agenty-MCP awareness note — the built-in server is
// registered for the session (LOCA-194 injection), and its authoring tools
// can create custom and single-use workflows for complex tasks. The
// byte-identity pins would stay green if the note were dropped from the
// skill AND both frozen anchors in the same commit, so the behavior itself
// is pinned here: the composed worker and worker-resume prompts each carry
// the note exactly once, and the note names the authoring chain
// (flows_compile → workflows_new) and the guide a session needs to act on
// it.
func TestSkillsSeedsAgentyMcpAwareness(t *testing.T) {
	c := skillsSeedsCatalog(t)
	sdoc, err := c.skillsResolve(skillKindSkill, "agenty-mcp")
	if err != nil {
		t.Fatalf("resolve skill agenty-mcp: %v", err)
	}
	if !strings.Contains(sdoc.Body, "AGENTY MCP") {
		t.Error("agenty-mcp skill body lacks the awareness anchor 'AGENTY MCP'")
	}
	for wf := range skillsSeedTemplates {
		got, err := c.Compose(wf)
		if err != nil {
			t.Fatalf("Compose(%q): %v", wf, err)
		}
		if n := strings.Count(got, "AGENTY MCP —"); n != 1 {
			t.Errorf("Compose(%q) carries the agenty-mcp note %d times, want exactly 1", wf, n)
		}
		for _, anchor := range []string{"flows_compile", "workflows_new", "docs/MCP-SERVER.md"} {
			if !strings.Contains(got, anchor) {
				t.Errorf("Compose(%q) lacks the authoring anchor %q — the note must tell the session what it can do with the server", wf, anchor)
			}
		}
	}
}

// TestSkillsSeedsQualityBaseline — LOCA-279 (O3 of story LOCA-273,
// docs/PLAN-bootstrap-autosetup.md §4.5): the quality-baseline contract is
// attached to every worker workflow AND the maintenance workflow, and each
// composed prompt carries it exactly once. The byte-identity pins would
// stay green if the note were dropped from the skill AND both frozen
// anchors in the same commit, so the attachment and the contract's
// substance are pinned here: the body names the pinned gate command, the
// ratchet rule and the no-duplicated-bootstrap-tasks rule.
func TestSkillsSeedsQualityBaseline(t *testing.T) {
	c := skillsSeedsCatalog(t)
	sdoc, err := c.skillsResolve(skillKindSkill, "quality-baseline")
	if err != nil {
		t.Fatalf("resolve skill quality-baseline: %v", err)
	}
	if !strings.Contains(sdoc.Body, "QUALITY BASELINE") {
		t.Error("quality-baseline skill body lacks the anchor 'QUALITY BASELINE'")
	}
	for _, want := range []string{"pinned gate command", "ratchet rule",
		"never loosen a threshold", "incident-derived guard-test",
		"do not duplicate a filed bootstrap task"} {
		if !strings.Contains(sdoc.Body, want) {
			t.Errorf("quality-baseline body lacks the contract term %q — "+
				"the skill states the baseline contract, these are its parts", want)
		}
	}
	for wf := range skillsSeedTemplates {
		got, err := c.Compose(wf)
		if err != nil {
			t.Fatalf("Compose(%q): %v", wf, err)
		}
		if n := strings.Count(got, "QUALITY BASELINE —"); n != 1 {
			t.Errorf("Compose(%q) carries the quality-baseline note %d times, want exactly 1", wf, n)
		}
	}
	mgot, err := c.Compose("maintenance")
	if err != nil {
		t.Fatalf("Compose(%q): %v", "maintenance", err)
	}
	if !strings.Contains(mgot, "QUALITY BASELINE —") {
		t.Error("Compose(\"maintenance\") lacks the quality-baseline note — the maintenance workflow must attach it (LOCA-279)")
	}
}

// TestSkillsSeedsWorkerTypeLinks — LOCA-214 (O1 of story LOCA-208,
// docs/PLAN-worker-workflow-relation.md, acceptance criterion 3): the shipped
// `task-rotation` worker type pins the rotation spawn's binding as DATA —
// pull → worker, resume → worker-resume. The binding cannot silently drift:
// a re-pointed, reordered or dropped link fails here, and the registry
// queries the spawn machinery makes (WorkflowFor / WorkerWorkflows) answer
// the same links. The compose side is unchanged by construction —
// TestSkillsSeedsByteIdentity still pins Compose("worker") /
// Compose("worker-resume") against the frozen templates.
func TestSkillsSeedsWorkerTypeLinks(t *testing.T) {
	c := skillsSeedsCatalog(t)
	doc, err := c.workers.Resolve(workerTypeTaskRotation)
	if err != nil {
		t.Fatalf("resolve worker type %q: %v", workerTypeTaskRotation, err)
	}
	if doc.Source != skillSourceShipped {
		t.Errorf("worker type source = %q, want shipped", doc.Source)
	}
	if doc.DisplayName != "Task-rotation worker" {
		t.Errorf("display-name = %q, want %q", doc.DisplayName, "Task-rotation worker")
	}
	want := []workerBinding{
		{Mode: "pull", Workflow: "worker"},
		{Mode: "resume", Workflow: "worker-resume"},
	}
	if len(doc.Workflows) != len(want) {
		t.Fatalf("bindings = %+v, want %+v (declaration order)", doc.Workflows, want)
	}
	for i := range want {
		if doc.Workflows[i] != want[i] {
			t.Fatalf("binding %d = %+v, want %+v (declaration order)", i, doc.Workflows[i], want[i])
		}
	}
	// The registry queries answer the links — exact mode, and the union in
	// declaration order (the face the declared-server merge walks).
	for _, tc := range []struct{ mode, wantWf string }{
		{workerModePull, "worker"},
		{workerModeResume, "worker-resume"},
	} {
		got, err := c.WorkerWorkflow(workerTypeTaskRotation, tc.mode)
		if err != nil || got != tc.wantWf {
			t.Fatalf("WorkerWorkflow(task-rotation, %s) = %q (err %v), want %q", tc.mode, got, err, tc.wantWf)
		}
	}
	wfs, err := c.WorkerWorkflows(workerTypeTaskRotation)
	if err != nil || strings.Join(wfs, ",") != "worker,worker-resume" {
		t.Fatalf("WorkerWorkflows(task-rotation) = %v (err %v), want [worker worker-resume]", wfs, err)
	}
}

// TestSkillsSeedsWorkerTypesShippedSet — LOCA-215 (O2 of story LOCA-208,
// docs/PLAN-worker-workflow-relation.md): the O2 decision pinned as data —
// the shipped worker-type registry contains exactly the types a spawn
// surface consumes (`task-rotation`), and `maintenance` / `single` stay
// catalog-only extension points: they ship as WORKFLOWS (their compose shape
// is pinned by TestSkillsSeedsSingleEmpty) but NOT as worker types.
// A worker type with no spawn surface is metadata nothing resolves — the
// CLI/panel would have to qualify it ("serves no spawn"), a concept the
// strict format lacks — so a type ships WITH its surface when one is wired
// (the model's extensibility path: new data, not Go edits). This test is the
// decision's guard: adding a maintenance/single worker-type seed without a
// spawn surface fails here, and so does dropping the task-rotation seed.
func TestSkillsSeedsWorkerTypesShippedSet(t *testing.T) {
	c := skillsSeedsCatalog(t)
	var problems []string
	entries := c.workers.listEntries(&problems)
	if len(problems) > 0 {
		t.Fatalf("shipped worker seeds do not parse: %s", strings.Join(problems, "; "))
	}
	if len(entries) != 1 {
		var names []string
		for n := range entries {
			names = append(names, n)
		}
		t.Fatalf("shipped worker types = %v, want exactly [%s] — the O2 decision ships no type without a spawn surface",
			names, workerTypeTaskRotation)
	}
	if _, ok := entries[workerTypeTaskRotation]; !ok {
		t.Fatalf("shipped worker types missing %q", workerTypeTaskRotation)
	}
	// The unwired workflows are workflows, NOT worker types — resolving
	// them as types must miss (their spawn surface does not exist).
	for _, name := range []string{"maintenance", "single"} {
		if _, err := c.workers.Resolve(name); err == nil {
			t.Fatalf("worker type %q resolves — the O2 decision (LOCA-215) keeps it a catalog-only extension point (a workflow, not a worker type)", name)
		}
	}
}
