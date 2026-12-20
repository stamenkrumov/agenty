package main

// Unit tests for the workflow builder's flow graph schema (LOCA-178,
// docs/PLAN-workflow-builder.md §3.1, story LOCA-177): the versioned JSON
// document, the tolerant load/save pair and the validator that reports every
// problem with a node/edge path and a reason.
//
// The fixtures are the contract: one fully valid flow (the validator's
// happy path), one fixture per violation class (orphan, unknown branch
// label, unreachable end, missing start, cycle through a non-loop block,
// duplicate id), the plan's own JSON example for the byte-stable
// round-trip, and a document carrying unknown fields at every level to pin
// the tolerant reader. Every test name here is pinned in tests/smoke.sh.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// validFlow is a fully connected, cycle-free flow with one reachable end:
// start → step → condition, the "met" branch shipping to end, the "not met"
// branch looping (capped) to end as well. The validator must report ZERO
// findings on it.
const validFlow = `{
  "schema": "agenty.flow/v1",
  "name": "review-then-fix",
  "description": "Inspect, judge, ship or fix until green.",
  "nodes": [
    {"id": "n1", "type": "start"},
    {"id": "n2", "type": "step", "title": "Inspect", "body": "Read the diff and run the tests.", "skills": ["test-quality"], "x": 120, "y": 40},
    {"id": "n3", "type": "condition", "title": "Tests green?", "criteria": "The test suite exits 0.", "branches": [{"label": "met"}, {"label": "not met"}], "x": 320, "y": 40},
    {"id": "n4", "type": "step", "title": "Ship", "body": "Commit and push.", "x": 520, "y": 0},
    {"id": "n5", "type": "end", "x": 720, "y": 40},
    {"id": "n6", "type": "loop", "title": "Fix until green", "criteria": "Repair the failing tests.", "maxIterations": 5, "x": 520, "y": 120}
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

// planExample mirrors the JSON example of plan §3.1 (the "…" placeholders
// filled with plausible text). It is deliberately NOT a fully valid flow
// (the example omits the n2→n3 edge and an end node) — the round-trip pins
// serialization, not validity.
const planExample = `{
  "schema": "agenty.flow/v1",
  "name": "review-then-fix",
  "description": "Review the change, then fix it if the tests disagree.",
  "nodes": [
    {"id": "n1", "type": "start"},
    {"id": "n2", "type": "step", "title": "Inspect", "body": "Read the code and the failing tests.", "skills": ["test-quality"], "x": 120, "y": 40},
    {"id": "n3", "type": "condition", "title": "Tests green?", "criteria": "All tests pass.", "branches": [{"label": "met"}, {"label": "not met"}], "x": 320, "y": 40},
    {"id": "n4", "type": "loop", "title": "Fix until green", "criteria": "Repair whatever fails.", "maxIterations": 5, "x": 520, "y": 40}
  ],
  "edges": [{"from": "n1", "to": "n2"}, {"from": "n3", "to": "n4", "branch": "met"}]
}`

// unknownFieldsFlow carries an unknown field at every level — document,
// node, branch and edge — for the tolerant-reader round-trip test.
const unknownFieldsFlow = `{
  "schema": "agenty.flow/v1",
  "name": "rt",
  "description": "Round trip.",
  "editor": {"zoom": 1.5, "note": "canvas state"},
  "nodes": [
    {"id": "n1", "type": "start", "color": "green"},
    {"id": "n2", "type": "step", "title": "S", "body": "B", "skills": ["a"], "x": 10, "y": 20, "weight": 3, "note": "keep me"},
    {"id": "n3", "type": "condition", "title": "C", "criteria": "k", "branches": [{"label": "yes", "hint": "happy"}, {"label": "no"}], "x": 30, "y": 20},
    {"id": "n4", "type": "end", "x": 50, "y": 20}
  ],
  "edges": [
    {"from": "n1", "to": "n2"},
    {"from": "n2", "to": "n3"},
    {"from": "n3", "to": "n4", "branch": "yes", "weight": 2}
  ]
}`

// mustParseFlow parses a fixture or fails the test — every test below
// starts from a document the schema accepts.
func mustParseFlow(t *testing.T, doc string) *Flow {
	t.Helper()
	f, err := ParseFlow([]byte(doc))
	if err != nil {
		t.Fatalf("ParseFlow: %v", err)
	}
	return f
}

// findingCodes returns the codes of a findings slice in order.
func findingCodes(fs []FlowFinding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Code
	}
	return out
}

func TestBuilderSchemaValidFixture(t *testing.T) {
	f := mustParseFlow(t, validFlow)
	if f.Schema != FlowSchemaV1 {
		t.Errorf("schema = %q, want %q", f.Schema, FlowSchemaV1)
	}
	if f.Name != "review-then-fix" {
		t.Errorf("name = %q", f.Name)
	}
	if len(f.Nodes) != 6 || len(f.Edges) != 6 {
		t.Fatalf("nodes/edges = %d/%d, want 6/6", len(f.Nodes), len(f.Edges))
	}
	// Step node: title, body and skill attachments survive the parse.
	step := f.Nodes[1]
	if step.Type != FlowNodeStep || step.Title != "Inspect" ||
		step.Body != "Read the diff and run the tests." ||
		!reflect.DeepEqual(step.Skills, []string{"test-quality"}) {
		t.Errorf("step node = %+v", step)
	}
	if step.X != 120 || step.Y != 40 {
		t.Errorf("step layout = (%v,%v), want (120,40)", step.X, step.Y)
	}
	// Condition node: free-text criteria plus the declared branch label set.
	cond := f.Nodes[2]
	if cond.Type != FlowNodeCondition || cond.Criteria != "The test suite exits 0." {
		t.Errorf("condition node = %+v", cond)
	}
	if len(cond.Branches) != 2 || cond.Branches[0].Label != "met" || cond.Branches[1].Label != "not met" {
		t.Errorf("branches = %+v", cond.Branches)
	}
	// Loop node: criteria plus the max-iteration cap.
	loop := f.Nodes[5]
	if loop.Type != FlowNodeLoop || loop.MaxIterations != 5 ||
		loop.Criteria != "Repair the failing tests." {
		t.Errorf("loop node = %+v", loop)
	}
	// The labelled edge carries its branch.
	if f.Edges[2].Branch != "met" || f.Edges[3].Branch != "not met" {
		t.Errorf("edge branches = %q / %q", f.Edges[2].Branch, f.Edges[3].Branch)
	}
	// The plain edge carries no branch.
	if f.Edges[0].Branch != "" {
		t.Errorf("plain edge branch = %q, want empty", f.Edges[0].Branch)
	}
}

func TestBuilderSchemaValidateClean(t *testing.T) {
	f := mustParseFlow(t, validFlow)
	if fs := f.Validate(); len(fs) != 0 {
		t.Errorf("valid flow reported %d findings: %+v", len(fs), fs)
	}
}

// TestBuilderSchemaViolationOrphan — a node with no edges at all.
func TestBuilderSchemaViolationOrphan(t *testing.T) {
	doc := strings.Replace(validFlow,
		`"x": 520, "y": 120}`,
		`"x": 520, "y": 120},
    {"id": "n9", "type": "step", "title": "Stray", "x": 40, "y": 200}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingOrphan {
		t.Fatalf("findings = %+v, want exactly one orphan", fs)
	}
	if fs[0].Path != "nodes[6]" {
		t.Errorf("path = %q, want nodes[6]", fs[0].Path)
	}
	if !strings.Contains(fs[0].Reason, "n9") {
		t.Errorf("reason = %q, want it to name the node", fs[0].Reason)
	}
}

// TestBuilderSchemaViolationUnknownBranch — an edge whose branch label is
// not declared on its (condition) source node.
func TestBuilderSchemaViolationUnknownBranch(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"from": "n3", "to": "n4", "branch": "met"}`,
		`{"from": "n3", "to": "n4", "branch": "maybe"}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingUnknownBranch {
		t.Fatalf("findings = %+v, want exactly one unknown-branch", fs)
	}
	if fs[0].Path != "edges[2].branch" {
		t.Errorf("path = %q, want edges[2].branch", fs[0].Path)
	}
	if !strings.Contains(fs[0].Reason, "maybe") {
		t.Errorf("reason = %q, want it to name the unknown label", fs[0].Reason)
	}
}

// TestBuilderSchemaViolationUnknownBranchOnNonCondition — a branch label on
// an edge out of a node that declares no branches at all (a step).
func TestBuilderSchemaViolationUnknownBranchOnNonCondition(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"from": "n6", "to": "n5"}`,
		`{"from": "n6", "to": "n5"},
    {"from": "n2", "to": "n5", "branch": "whatever"}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingUnknownBranch {
		t.Fatalf("findings = %+v, want exactly one unknown-branch", fs)
	}
	if !strings.Contains(fs[0].Reason, "whatever") {
		t.Errorf("reason = %q, want it to name the label", fs[0].Reason)
	}
}

// TestBuilderSchemaViolationUnreachableEnd — an end node that no path from
// the start reaches (the rest of the graph stays clean so the finding is
// isolated).
func TestBuilderSchemaViolationUnreachableEnd(t *testing.T) {
	doc := strings.Replace(validFlow,
		`"x": 520, "y": 120}`,
		`"x": 520, "y": 120},
    {"id": "n7", "type": "step", "title": "Detached", "x": 900, "y": 300},
    {"id": "n8", "type": "end", "x": 1100, "y": 300}`, 1)
	doc = strings.Replace(doc,
		`{"from": "n6", "to": "n5"}`,
		`{"from": "n6", "to": "n5"},
    {"from": "n7", "to": "n8"}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingUnreachableEnd {
		t.Fatalf("findings = %+v, want exactly one unreachable-end", fs)
	}
	if fs[0].Path != "nodes[7]" {
		t.Errorf("path = %q, want nodes[7]", fs[0].Path)
	}
}

// TestBuilderSchemaViolationMissingStart — the flow has no start node.
func TestBuilderSchemaViolationMissingStart(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"id": "n1", "type": "start"},
    `, "", 1)
	doc = strings.Replace(doc,
		`{"from": "n1", "to": "n2"},
    `, "", 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingMissingStart {
		t.Fatalf("findings = %+v, want exactly one missing-start", fs)
	}
	if fs[0].Path != "graph" {
		t.Errorf("path = %q, want graph", fs[0].Path)
	}
}

// TestBuilderSchemaViolationCycle — a cycle that runs through non-loop
// blocks (step → condition → step → back to the step).
func TestBuilderSchemaViolationCycle(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"from": "n6", "to": "n5"}`,
		`{"from": "n6", "to": "n5"},
    {"from": "n4", "to": "n2"}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingCycle {
		t.Fatalf("findings = %+v, want exactly one cycle", fs)
	}
	if fs[0].Path != "nodes[1]" {
		t.Errorf("path = %q, want nodes[1] (the first non-loop block of the cycle)", fs[0].Path)
	}
	if !strings.Contains(fs[0].Reason, "n2") || !strings.Contains(fs[0].Reason, "n4") {
		t.Errorf("reason = %q, want it to spell the cycle out", fs[0].Reason)
	}
}

// TestBuilderSchemaLoopCycleAllowed — a cycle made only of loop blocks is
// the loop's own repetition mechanism, not a violation: the validator
// reports nothing on it.
func TestBuilderSchemaLoopCycleAllowed(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"from": "n6", "to": "n5"}`,
		`{"from": "n6", "to": "n5"},
    {"from": "n6", "to": "n6"}`, 1)
	f := mustParseFlow(t, doc)
	if fs := f.Validate(); len(fs) != 0 {
		t.Errorf("loop-only cycle reported findings: %+v", fs)
	}
}

// TestBuilderSchemaViolationDuplicateId — two nodes sharing an id. The
// duplicate is reported at the copy's index. (The copy is NOT also an
// orphan: edges resolve by id, and the copy shares the original's id —
// connectivity cannot distinguish two nodes that wear one name.)
func TestBuilderSchemaViolationDuplicateId(t *testing.T) {
	doc := strings.Replace(validFlow,
		`{"id": "n2", "type": "step", "title": "Inspect", "body": "Read the diff and run the tests.", "skills": ["test-quality"], "x": 120, "y": 40}`,
		`{"id": "n2", "type": "step", "title": "Inspect", "body": "Read the diff and run the tests.", "skills": ["test-quality"], "x": 120, "y": 40},
    {"id": "n2", "type": "step", "title": "Copy", "x": 200, "y": 200}`, 1)
	f := mustParseFlow(t, doc)
	fs := f.Validate()
	if len(fs) != 1 || fs[0].Code != FlowFindingDuplicateId {
		t.Fatalf("findings = %+v, want exactly one duplicate-id", fs)
	}
	if fs[0].Path != "nodes[2]" {
		t.Errorf("path = %q, want nodes[2]", fs[0].Path)
	}
	if !strings.Contains(fs[0].Reason, "n2") || !strings.Contains(fs[0].Reason, "nodes[1]") {
		t.Errorf("reason = %q, want it to name the id and the first occurrence", fs[0].Reason)
	}
	for _, fnd := range fs {
		if fnd.Path == "" || fnd.Reason == "" {
			t.Errorf("finding %+v has an empty path or reason", fnd)
		}
	}
}

// TestBuilderSchemaRoundTripByteStable — the plan's JSON example loads and
// saves byte-identically: the encoder's key order is fixed, so the same
// flow always saves to the same bytes (load → save → load → save agrees).
func TestBuilderSchemaRoundTripByteStable(t *testing.T) {
	f1 := mustParseFlow(t, planExample)
	b1, err := json.MarshalIndent(f1, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	b1 = append(b1, '\n')
	f2, err := ParseFlow(b1)
	if err != nil {
		t.Fatalf("re-parse of saved bytes: %v", err)
	}
	b2, err := json.MarshalIndent(f2, "", "  ")
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	b2 = append(b2, '\n')
	if !bytes.Equal(b1, b2) {
		t.Errorf("round-trip is not byte-stable:\nfirst:  %q\nsecond: %q", b1, b2)
	}
	for _, want := range []string{`"schema": "agenty.flow/v1"`, `"name": "review-then-fix"`, `"n3"`, `"maxIterations": 5`} {
		if !strings.Contains(string(b1), want) {
			t.Errorf("saved bytes lack %s", want)
		}
	}
	// The reloaded flow is structurally the first one.
	if !reflect.DeepEqual(f1, f2) {
		t.Errorf("reloaded flow differs from the original")
	}
}

// TestBuilderSchemaRoundTripUnknownFields — unknown fields at document,
// node, branch and edge level all survive a load → save round-trip.
func TestBuilderSchemaRoundTripUnknownFields(t *testing.T) {
	f := mustParseFlow(t, unknownFieldsFlow)
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	doc := string(b)
	for _, want := range []string{
		`"editor"`, `"zoom": 1.5`, `"note": "canvas state"`,
		`"color": "green"`, `"weight": 3`, `"note": "keep me"`,
		`"hint": "happy"`, `"weight": 2`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("saved document lacks unknown-field fragment %s:\n%s", want, doc)
		}
	}
	// And the unknown fields do not disturb the known ones.
	f2 := mustParseFlow(t, doc)
	if len(f2.Nodes) != 4 || f2.Nodes[1].Title != "S" || f2.Nodes[2].Branches[0].Label != "yes" {
		t.Errorf("known fields corrupted by round-trip: %+v", f2.Nodes)
	}
}

// TestBuilderSchemaParseErrors — documents that are not a v1 flow are load
// errors, not findings: invalid JSON, missing schema, wrong schema version.
func TestBuilderSchemaParseErrors(t *testing.T) {
	cases := []struct {
		name string
		doc  string
	}{
		{"invalid json", `{"schema": "agenty.flow/v1",`},
		{"missing schema", `{"name": "x", "nodes": [], "edges": []}`},
		{"wrong schema version", `{"schema": "agenty.flow/v2", "name": "x"}`},
		{"not an object", `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFlow([]byte(tc.doc)); err == nil {
				t.Errorf("ParseFlow accepted %s", tc.name)
			}
		})
	}
}

// TestBuilderSchemaLoadSaveFile — the load/save pair works through files:
// Save writes indented JSON with a trailing newline, LoadFlow reads it back.
func TestBuilderSchemaLoadSaveFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "flow.json")
	f := mustParseFlow(t, validFlow)
	if err := f.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if raw[len(raw)-1] != '\n' {
		t.Errorf("saved file lacks trailing newline")
	}
	got, err := LoadFlow(path)
	if err != nil {
		t.Fatalf("LoadFlow: %v", err)
	}
	if !reflect.DeepEqual(f, got) {
		t.Errorf("LoadFlow(path) differs from the saved flow")
	}
	// A missing file is an error, not a panic.
	if _, err := LoadFlow(filepath.Join(dir, "nope.json")); err == nil {
		t.Errorf("LoadFlow accepted a missing file")
	}
}
