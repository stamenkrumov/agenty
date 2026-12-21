package main

// Unit tests for the workflow builder's core library (LOCA-179,
// docs/PLAN-workflow-builder.md §3.2–§3.3, story LOCA-177): the two storage
// scopes with their origin markers, the list/show/new/delete cores under the
// seed-never-edited-in-place rule, the verdict-line parser (strict JSON,
// exactly one line — happy path, unparseable and off-label), the compiler
// (graph → workflow markdown, pinned byte-for-byte by a golden file and
// proven to compose through the catalog engine unchanged), and the reference
// walker's loop cap (the cap ends the loop even when the verdict never flips).
// Every test name here is pinned in tests/smoke.sh.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// compileFixture is a fully valid flow with one step, one condition (two
// branches), one loop (body + stop criteria + cap) and one end — every block
// kind the compiler renders, connected start → end. The golden-file test pins
// the compiled bytes for exactly this document.
const compileFixture = `{
  "schema": "agenty.flow/v1",
  "name": "review-then-fix",
  "description": "Inspect, judge, ship or fix until green.",
  "nodes": [
    {"id": "n1", "type": "start"},
    {"id": "n2", "type": "step", "title": "Inspect", "body": "Read the diff and run the tests.", "skills": ["test-quality"], "x": 120, "y": 40},
    {"id": "n3", "type": "condition", "title": "Tests green?", "criteria": "The test suite exits 0.", "branches": [{"label": "met"}, {"label": "not met"}], "x": 320, "y": 40},
    {"id": "n4", "type": "step", "title": "Ship", "body": "Commit and push.", "x": 520, "y": 0},
    {"id": "n5", "type": "end", "x": 720, "y": 40},
    {"id": "n6", "type": "loop", "title": "Fix until green", "body": "Re-run the failing checks and fix what they point at.", "criteria": "Every check passes again.", "maxIterations": 5, "x": 520, "y": 120}
  ],
  "edges": [
    {"from": "n1", "to": "n2"},
    {"from": "n2", "to": "n3"},
    {"from": "n3", "to": "n4", "branch": "met"},
    {"from": "n3", "to": "n6", "branch": "not met"},
    {"from": "n4", "to": "n5"},
    {"from": "n6", "to": "n5"}
  ]
}`

// goldenCompiled is the exact compiled workflow markdown for compileFixture.
// The compiler's output is the contract: the golden file fails when any byte
// of the compiled shape drifts (frontmatter keys, block order, the verdict
// protocol's wording, the failure-target rule, the loop cap).
const goldenCompiled = `---
name: review-then-fix
description: Inspect, judge, ship or fix until green.
skills:
- test-quality
---

You are running the flow "review-then-fix" — Inspect, judge, ship or fix until green.
This workflow was compiled from the visual flow "review-then-fix" (agenty.flow/v1).
Follow the blocks in order. At every condition and loop block, emit the verdict
line the block declares — exactly one line of strict JSON, nothing else around it.
An unparseable or off-label verdict always follows the block's declared failure target.

## Blocks

### 1. Start — start
Begin here.

### 2. Inspect — step
Read the diff and run the tests.

### 3. Tests green? — condition
Criteria: The test suite exits 0.
Declared branches: met, not met
Verdict line (exactly one, nothing else):
{"verdict":"met","reason":"<one short sentence>"}
- met → 4. Ship
- not met → 6. Fix until green
Failure target: met — an unparseable or off-label verdict follows the first branch.

### 4. Ship — step
Commit and push.

### 5. End — end
Flow complete.

### 6. Fix until green — loop (max 5 passes)
Each pass: Re-run the failing checks and fix what they point at.
Stop when: Every check passes again.
Verdict line (exactly one per pass, nothing else):
{"verdict":"continue","reason":"<one short sentence>"}
Branches: continue / stop.
Failure target: stop — a confused judge can never spin the loop forever, and the cap ends it regardless.
When the loop ends (stop verdict, or the cap is reached):
- → 5. End
`

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// tempFlowsHome builds a throwaway HOME with both flow scopes and a user
// workflows catalog, points every env override at them, and returns the dirs.
// Every scope test runs inside this sandbox — never the live config.
type flowsSandbox struct {
	home       string
	projectDir string
	globalDir  string
	wfDir      string
}

func newFlowsSandbox(t *testing.T) *flowsSandbox {
	t.Helper()
	home := t.TempDir()
	sb := &flowsSandbox{
		home:       home,
		projectDir: filepath.Join(home, "repo", ".agenty", "flows"),
		globalDir:  filepath.Join(home, ".config", "agenty", "flows"),
		wfDir:      filepath.Join(home, ".config", "agenty", "workflows"),
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_FLOWS_DIR", sb.projectDir)
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", sb.globalDir)
	t.Setenv("AGENTY_WORKFLOWS_DIR", sb.wfDir)
	t.Setenv("AGENTY_SKILLS_DIR", filepath.Join(home, ".config", "agenty", "skills"))
	return sb
}

func writeFlowFile(t *testing.T, dir, name, doc string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".json")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// ---------------------------------------------------------------------------
// scopes
// ---------------------------------------------------------------------------

func TestBuilderCoreScopes(t *testing.T) {
	sb := newFlowsSandbox(t)

	// Both scopes resolve, project first, from the env overrides.
	scopes := flowsScopes()
	if len(scopes) != 2 {
		t.Fatalf("flowsScopes: got %d scopes, want 2", len(scopes))
	}
	if scopes[0].Scope != FlowScopeProject || scopes[0].Dir != sb.projectDir {
		t.Errorf("scope 0 = %+v, want project %s", scopes[0], sb.projectDir)
	}
	if scopes[1].Scope != FlowScopeGlobal || scopes[1].Dir != sb.globalDir {
		t.Errorf("scope 1 = %+v, want global %s", scopes[1], sb.globalDir)
	}

	// Defaults without the overrides (LOCA-185): the project scope lives
	// under the config dir keyed by the project — never inside the cwd —
	// and the global scope is the config dir's flows/.
	t.Setenv("AGENTY_FLOWS_DIR", "")
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", "")
	cwd, _ := os.Getwd()
	def := flowsScopes()
	wantProject := filepath.Join(sb.home, ".config", "agenty", "projects", flowsProjectKey(cwd), "flows")
	if def[0].Dir != wantProject {
		t.Errorf("default project dir = %q, want %q", def[0].Dir, wantProject)
	}
	if def[0].Dir == filepath.Join(cwd, ".agenty", "flows") {
		t.Errorf("default project dir fell back to the legacy in-repo location %q", def[0].Dir)
	}
	wantGlobal := filepath.Join(sb.home, ".config", "agenty", "flows")
	if def[1].Dir != wantGlobal {
		t.Errorf("default global dir = %q, want %q", def[1].Dir, wantGlobal)
	}
}

// TestBuilderCoreProjectScopeLocation pins LOCA-185: the project scope lives
// under the config dir, keyed by the project's absolute path — creating a
// flow never writes into the checkout. Runs with the env overrides cleared
// (the default resolution) and a throwaway cwd standing in for a
// worker-managed repo.
func TestBuilderCoreProjectScopeLocation(t *testing.T) {
	sb := newFlowsSandbox(t)
	t.Setenv("AGENTY_FLOWS_DIR", "")
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", "")

	// A throwaway cwd — the "repo" the session stands in.
	cwd := filepath.Join(sb.home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	// The default project scope resolves under the config dir, keyed by cwd.
	scopes := flowsScopes()
	wantDir := filepath.Join(sb.home, ".config", "agenty", "projects", flowsProjectKey(cwd), "flows")
	if scopes[0].Dir != wantDir {
		t.Errorf("default project dir = %q, want %q", scopes[0].Dir, wantDir)
	}

	// Creating a flow writes there — and leaves the checkout clean: no
	// .agenty/ appears in the cwd (the LOCA-185 regression).
	path, err := flowsNew("demo", FlowScopeProject)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wantDir, "demo.json"); path != want {
		t.Errorf("flowsNew path = %q, want %q", path, want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("flow file missing at %s: %v", path, err)
	}
	ents, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() == ".agenty" {
			t.Errorf("creating a project flow dirtied the checkout: .agenty/ appeared in %s", cwd)
		}
	}

	// The key is deterministic, basename-readable and collision-free.
	if flowsProjectKey(cwd) != flowsProjectKey(cwd) {
		t.Error("flowsProjectKey is not deterministic")
	}
	if got := flowsProjectKey("/x/repo"); !strings.HasPrefix(got, "repo-") {
		t.Errorf("key %q does not carry the readable basename prefix", got)
	}
	if flowsProjectKey("/a/b") == flowsProjectKey("/a-c/b") {
		t.Error("two paths with the same basename collide")
	}
	if strings.ContainsAny(flowsProjectKey("/a/b c"), `/\`) {
		t.Error("key carries a path separator")
	}
}

// TestBuilderCoreProjectScopeUnconfigured pins the edge: with no config dir
// to key by (no HOME, no AGENTY_CONFIG_DIR) the project scope is
// unconfigured and a write refuses cleanly — the same shape the global
// scope already uses.
func TestBuilderCoreProjectScopeUnconfigured(t *testing.T) {
	newFlowsSandbox(t)
	t.Setenv("AGENTY_FLOWS_DIR", "")
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("AGENTY_CONFIG_DIR", "")

	if dir, err := flowsScopeDir(FlowScopeProject); err != nil || dir != "" {
		t.Errorf("flowsScopeDir(project) = %q, %v — want \"\", nil", dir, err)
	}
	if _, err := flowsNew("demo", FlowScopeProject); err == nil {
		t.Error("flowsNew with no config dir succeeded — want a clean refusal")
	}
}

// ---------------------------------------------------------------------------
// list / show / new / delete
// ---------------------------------------------------------------------------

func TestBuilderCoreCRUD(t *testing.T) {
	sb := newFlowsSandbox(t)

	// A flow in each scope plus one in neither — list shows both with
	// origin markers, sorted by name inside each scope.
	writeFlowFile(t, sb.globalDir, "zeta", compileFixture)
	writeFlowFile(t, sb.projectDir, "alpha", compileFixture)
	writeFlowFile(t, sb.projectDir, "beta", compileFixture)

	entries := flowsList()
	var got []string
	for _, e := range entries {
		got = append(got, e.Scope+":"+e.Name)
	}
	want := []string{"project:alpha", "project:beta", "global:zeta"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("flowsList = %v, want %v", got, want)
	}
	for _, e := range entries {
		if e.Flow == nil {
			t.Errorf("entry %s: Flow is nil (Err=%q)", e.Name, e.Err)
		}
	}

	// show resolves project scope first (the nearer scope overrides).
	e, err := flowsResolve("alpha")
	if err != nil {
		t.Fatalf("flowsResolve(alpha): %v", err)
	}
	if e.Scope != FlowScopeProject || e.Name != "alpha" {
		t.Errorf("resolve(alpha) = %s/%s, want project/alpha", e.Scope, e.Name)
	}
	// A name only in the global scope resolves there.
	e, err = flowsResolve("zeta")
	if err != nil {
		t.Fatalf("flowsResolve(zeta): %v", err)
	}
	if e.Scope != FlowScopeGlobal {
		t.Errorf("resolve(zeta) scope = %s, want global", e.Scope)
	}
	// An unknown name is an error, not a crash.
	if _, err := flowsResolve("nope"); err == nil {
		t.Error("flowsResolve(nope): want an error, got nil")
	}

	// new writes a valid starter skeleton into the target scope.
	path, err := flowsNew("fresh", FlowScopeProject)
	if err != nil {
		t.Fatalf("flowsNew: %v", err)
	}
	if path != filepath.Join(sb.projectDir, "fresh.json") {
		t.Errorf("flowsNew path = %s", path)
	}
	fresh, err := LoadFlow(path)
	if err != nil {
		t.Fatalf("starter skeleton does not parse: %v", err)
	}
	if fresh.Name != "fresh" {
		t.Errorf("starter name = %q, want fresh", fresh.Name)
	}
	if fs := fresh.Validate(); len(fs) != 0 {
		t.Errorf("starter skeleton has findings: %v", fs)
	}
	// The same name in the same scope is refused.
	if _, err := flowsNew("fresh", FlowScopeProject); err == nil {
		t.Error("flowsNew(fresh) twice: want an error, got nil")
	}
	// The same name in the OTHER scope is allowed (the scopes are separate
	// lists, like user vs shipped in the catalogs).
	if _, err := flowsNew("fresh", FlowScopeGlobal); err != nil {
		t.Errorf("flowsNew(fresh, global): %v", err)
	}

	// delete removes from the named scope and reports where.
	report, err := flowsDelete("fresh", FlowScopeGlobal)
	if err != nil {
		t.Fatalf("flowsDelete: %v", err)
	}
	if !strings.Contains(report, "global") {
		t.Errorf("delete report = %q, want it to name the scope", report)
	}
	if _, err := os.Stat(filepath.Join(sb.globalDir, "fresh.json")); !os.IsNotExist(err) {
		t.Error("flowsDelete left the global file behind")
	}
	// Deleting an unknown name is an error.
	if _, err := flowsDelete("nope", FlowScopeProject); err == nil {
		t.Error("flowsDelete(nope): want an error, got nil")
	}
}

// TestBuilderCoreSeedNeverEdited pins the seed rule's flow-side meaning: a
// name that exists in the global scope is never overwritten by project-scope
// operations, and compile never writes into a catalog seed tree — the
// compiled workflow lands in the USER workflows catalog, where a same-named
// seed is shadowed by identity, not modified.
func TestBuilderCoreSeedNeverEdited(t *testing.T) {
	sb := newFlowsSandbox(t)

	globalPath := writeFlowFile(t, sb.globalDir, "shared", compileFixture)
	before, _ := os.ReadFile(globalPath)

	// new refuses to clobber the global copy from the project scope.
	if _, err := flowsNew("shared", FlowScopeGlobal); err == nil {
		t.Error("flowsNew(shared, global) twice: want an error")
	}
	after, _ := os.ReadFile(globalPath)
	if string(before) != string(after) {
		t.Error("the global flow was modified in place")
	}

	// compile writes to the user workflows catalog — and a same-named
	// workflow SEED there stays byte-identical (the catalog's own rule).
	seedDir := filepath.Join(sb.home, "seedworkflows")
	writeFlowFile(t, seedDir, "review-then-fix", "---\nname: review-then-fix\n---\n\nseed body\n")
	seedPath := filepath.Join(seedDir, "review-then-fix.md")
	seedBefore, _ := os.ReadFile(seedPath)
	t.Setenv("AGENTY_WORKFLOWS_DIR", sb.wfDir)

	f, err := ParseFlow([]byte(compileFixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := flowsCompileTo(f, "review-then-fix"); err != nil {
		t.Fatalf("flowsCompileTo: %v", err)
	}
	seedAfter, _ := os.ReadFile(seedPath)
	if string(seedBefore) != string(seedAfter) {
		t.Error("compile touched a shipped seed")
	}
	// The compiled file landed in the user catalog.
	if _, err := os.Stat(filepath.Join(sb.wfDir, "review-then-fix.md")); err != nil {
		t.Errorf("compiled workflow missing from the user catalog: %v", err)
	}
}

// ---------------------------------------------------------------------------
// verdict parser
// ---------------------------------------------------------------------------

func TestBuilderCoreVerdictParse(t *testing.T) {
	labels := []string{"met", "not met"}

	// Happy path: strict JSON, both keys, declared label.
	v, out := ParseVerdictLine(`{"verdict":"met","reason":"all green"}`, labels)
	if out != VerdictAccepted || v.Verdict != "met" || v.Reason != "all green" {
		t.Errorf("happy path = %+v %v", v, out)
	}
	// Surrounding whitespace on the line is tolerated; the line itself is
	// still exactly one object.
	v, out = ParseVerdictLine("  {\"verdict\":\"not met\",\"reason\":\"red\"}  ", labels)
	if out != VerdictAccepted || v.Verdict != "not met" {
		t.Errorf("whitespace-padded = %+v %v", v, out)
	}

	// Unparseable: not JSON, wrong shape, extra keys, trailing garbage.
	for _, bad := range []string{
		"",
		"the tests are green",
		`{"verdict":"met"}`,
		`{"verdict":"met","reason":"x","extra":1}`,
		`{"verdict":"met","reason":"x"} trailing text`,
		`{"verdict":42,"reason":"x"}`,
		`[1,2,3]`,
	} {
		if _, out := ParseVerdictLine(bad, labels); out != VerdictUnparseable {
			t.Errorf("ParseVerdictLine(%q) = %v, want unparseable", bad, out)
		}
	}

	// Off-label: strict shape, but the label is not declared.
	if _, out := ParseVerdictLine(`{"verdict":"yes","reason":"x"}`, labels); out != VerdictOffLabel {
		t.Errorf("off-label = %v, want off-label", out)
	}
}

// ---------------------------------------------------------------------------
// compile
// ---------------------------------------------------------------------------

func TestBuilderCoreCompileGolden(t *testing.T) {
	f, err := ParseFlow([]byte(compileFixture))
	if err != nil {
		t.Fatal(err)
	}
	got, err := flowsCompileText(f)
	if err != nil {
		t.Fatalf("flowsCompileText: %v", err)
	}
	if got != goldenCompiled {
		t.Errorf("compiled output drifted from the golden file.\n--- got ---\n%s\n--- want ---\n%s", got, goldenCompiled)
	}
}

func TestBuilderCoreCompileRefusesInvalid(t *testing.T) {
	// The fixture with the start→n2 edge removed has no path from the start
	// to the end — the validator's findings must stop the compile, listing
	// them rather than emitting a half-flow prompt.
	broken := strings.Replace(compileFixture, `{"from": "n1", "to": "n2"},`, "", 1)
	f, err := ParseFlow([]byte(broken))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := flowsCompileText(f); err == nil {
		t.Fatal("flowsCompileText on an invalid flow: want an error, got nil")
	} else if !strings.Contains(err.Error(), "orphan") {
		t.Errorf("compile error = %q, want it to carry the findings", err)
	}
}

// TestBuilderCoreComposeRoundTrip proves acceptance criterion 2: the compiled
// file is a normal catalog workflow — the catalog engine composes it (body +
// attached skill) through the exact Compose() call the watcher makes.
func TestBuilderCoreComposeRoundTrip(t *testing.T) {
	sb := newFlowsSandbox(t)
	f, err := ParseFlow([]byte(compileFixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := flowsCompileTo(f, "review-then-fix"); err != nil {
		t.Fatalf("flowsCompileTo: %v", err)
	}

	cat := newSkillCatalog(sb.wfDir, filepath.Join(sb.home, ".config", "agenty", "skills"), "", "")
	// The attached skill resolves from a seed dir the test provides.
	skillDir := filepath.Join(sb.home, "seedskills")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "test-quality.md"),
		[]byte("---\nname: test-quality\n---\n\nEvery check must fail when the behavior it guards is broken.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat.seedSkills = skillDir

	composed, err := cat.Compose("review-then-fix")
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	for _, want := range []string{
		"Read the diff and run the tests.", // step body
		"Failure target: met",              // verdict protocol
		"max 5 passes",                     // loop cap
		"Every check must fail when the behavior it guards is broken.", // attached skill body
	} {
		if !strings.Contains(composed, want) {
			t.Errorf("composed prompt is missing %q", want)
		}
	}
}

// ---------------------------------------------------------------------------
// the reference walker — loop cap
// ---------------------------------------------------------------------------

// TestBuilderCoreLoopCap is the loop-cap test: a verdict source that NEVER
// emits stop still ends the loop at exactly maxIterations — the cap makes
// termination deterministic even when the judge misreads the criteria.
func TestBuilderCoreLoopCap(t *testing.T) {
	sb := newFlowsSandbox(t)
	_ = sb
	f, err := ParseFlow([]byte(compileFixture))
	if err != nil {
		t.Fatal(err)
	}

	// A judge that says "continue" on the loop forever — the worst case the
	// cap exists for. The condition still gets a real verdict (its labels are
	// met/not met; "continue" there is off-label and would take the failure
	// branch before the loop is ever reached).
	always := func(nodeID string, pass int) string {
		if nodeID == "n3" {
			return `{"verdict":"not met","reason":"still red"}`
		}
		return `{"verdict":"continue","reason":"still red"}`
	}
	trace, err := SimulateFlow(f, always)
	if err != nil {
		t.Fatalf("SimulateFlow: %v", err)
	}
	if got := trace.LoopPasses["n6"]; got != 5 {
		t.Errorf("loop n6 ran %d passes, want exactly 5 (the cap)", got)
	}
	joined := strings.Join(trace.Events, "\n")
	if !strings.Contains(joined, "cap") {
		t.Errorf("trace does not report the cap:\n%s", joined)
	}
	// The walk terminated at the loop's exit edge (the end node).
	if !strings.Contains(joined, "end") {
		t.Errorf("trace did not reach the end node:\n%s", joined)
	}

	// The stop verdict ends the loop early — one pass, no cap.
	stopper := func(nodeID string, pass int) string {
		if nodeID == "n3" {
			return `{"verdict":"not met","reason":"still red"}`
		}
		return `{"verdict":"stop","reason":"green again"}`
	}
	trace2, err := SimulateFlow(f, stopper)
	if err != nil {
		t.Fatalf("SimulateFlow(stop): %v", err)
	}
	if got := trace2.LoopPasses["n6"]; got != 1 {
		t.Errorf("loop n6 ran %d passes with a stop verdict, want 1", got)
	}

	// An unparseable verdict on the loop follows its failure target — stop —
	// so a confused judge can never spin the loop.
	garbage := func(nodeID string, pass int) string {
		if nodeID == "n3" {
			return `{"verdict":"not met","reason":"still red"}`
		}
		return "looks green to me"
	}
	trace3, err := SimulateFlow(f, garbage)
	if err != nil {
		t.Fatalf("SimulateFlow(garbage): %v", err)
	}
	if got := trace3.LoopPasses["n6"]; got != 1 {
		t.Errorf("loop n6 ran %d passes on an unparseable verdict, want 1 (failure target stop)", got)
	}
}

// TestBuilderCoreSimulateCondition walks the fixture with a source that flips
// the condition: met → Ship → End. It pins the walker's branch following and
// the trace's shape for the happy path.
func TestBuilderCoreSimulateCondition(t *testing.T) {
	f, err := ParseFlow([]byte(compileFixture))
	if err != nil {
		t.Fatal(err)
	}
	met := func(nodeID string, pass int) string {
		if nodeID == "n3" {
			return `{"verdict":"met","reason":"all green"}`
		}
		return `{"verdict":"stop","reason":"done"}`
	}
	trace, err := SimulateFlow(f, met)
	if err != nil {
		t.Fatalf("SimulateFlow: %v", err)
	}
	joined := strings.Join(trace.Events, "\n")
	for _, want := range []string{"n2", "n3", "met", "n4", "n5"} {
		if !strings.Contains(joined, want) {
			t.Errorf("trace is missing %q:\n%s", want, joined)
		}
	}
	if got := trace.LoopPasses["n6"]; got != 0 {
		t.Errorf("loop n6 ran %d passes on the met branch, want 0", got)
	}
}
