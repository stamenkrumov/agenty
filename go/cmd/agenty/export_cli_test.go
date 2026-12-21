package main

// LOCA-183 unit tests for the export & share face (docs/PLAN-workflow-builder.md
// §3.8, story LOCA-177). The bundle contract is pinned per kind with real
// fixtures: a flow round-trips graph-for-graph, a workflow and a skill
// round-trip byte-for-byte, a shipped seed exports as itself and stays
// untouched, a name collision imports as "<name> (imported)" without ever
// overwriting, and every broken bundle shape is refused with the bundle's own
// vocabulary (format marker, kind, name, item). The suite-level contract is
// pinned by the "export & share" section of tests/smoke.sh, which requires
// these named tests to pass.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// exportFlowFixture is one valid flow in the project scope: start → step →
// end, the shape compile accepts and the validator is silent on.
func exportFlowFixture(t *testing.T, dir, name string) *Flow {
	t.Helper()
	f := &Flow{
		Schema:      FlowSchemaV1,
		Name:        name,
		Description: "Review the diff, then fix what it flags",
		Nodes: []FlowNode{
			{ID: "n1", Type: FlowNodeStart},
			{ID: "n2", Type: FlowNodeStep, Title: "Review", Body: "Read the diff and list the findings."},
			{ID: "n3", Type: FlowNodeEnd},
		},
		Edges: []FlowEdge{{From: "n1", To: "n2"}, {From: "n2", To: "n3"}},
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.Save(filepath.Join(dir, name+".json")); err != nil {
		t.Fatal(err)
	}
	return f
}

// exportEnvPoints the flow scopes at throwaway dirs (the env overrides the
// builder core reads).
func exportEnv(t *testing.T) (proj, glob string) {
	t.Helper()
	proj, glob = t.TempDir(), t.TempDir()
	t.Setenv("AGENTY_FLOWS_DIR", proj)
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", glob)
	return proj, glob
}

func TestExportShareFlowRoundTrip(t *testing.T) {
	proj, glob := exportEnv(t)
	exportFlowFixture(t, proj, "review-then-fix")
	// Both sides of the comparison go through the parser, so the empty
	// slices and maps of a parsed graph compare equal to the parsed
	// round-trip (an in-code Flow carries nils the parser never writes).
	orig, err := LoadFlow(filepath.Join(proj, "review-then-fix.json"))
	if err != nil {
		t.Fatal(err)
	}

	bundle, err := flowsExportBundle("review-then-fix")
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	// The bundle's face: format marker, kind, name, a UTC timestamp and the
	// framework version, with the whole graph inline under "item".
	var head map[string]json.RawMessage
	if err := json.Unmarshal(bundle, &head); err != nil {
		t.Fatalf("bundle is not JSON: %v", err)
	}
	for key, want := range map[string]string{
		"bundle":    exportBundleFormat,
		"kind":      exportKindFlow,
		"name":      "review-then-fix",
		"framework": frameworkVersion,
	} {
		var got string
		if err := json.Unmarshal(head[key], &got); err != nil || got != want {
			t.Fatalf("bundle %s = %q (raw %s), want %q", key, got, head[key], want)
		}
	}
	var exported string
	if err := json.Unmarshal(head["exported"], &exported); err != nil {
		t.Fatalf("exported is not a string: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, exported); err != nil {
		t.Fatalf("exported %q is not RFC3339: %v", exported, err)
	}
	var item Flow
	if err := json.Unmarshal(head["item"], &item); err != nil {
		t.Fatalf("item is not a flow: %v", err)
	}
	if item.Schema != FlowSchemaV1 || len(item.Nodes) != 3 || len(item.Edges) != 2 {
		t.Fatalf("item is not the whole graph: %+v", item)
	}

	// Import into the global catalog (the default): the graph comes back
	// equal, block for block.
	msg, err := flowsImportCore(bundle, "")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !strings.Contains(msg, glob) {
		t.Fatalf("import report does not name the target: %s", msg)
	}
	back, err := LoadFlow(filepath.Join(glob, "review-then-fix.json"))
	if err != nil {
		t.Fatalf("imported flow does not load: %v", err)
	}
	if !reflect.DeepEqual(back, orig) {
		t.Fatalf("round-trip changed the graph:\n%+v\n%+v", back, orig)
	}
}

func TestExportShareWorkflowRoundTrip(t *testing.T) {
	seedW, userW := t.TempDir(), t.TempDir()
	skillsWrite(t, seedW, "worker", "---\nname: worker\ndescription: Task rotation\nskills:\n  - board-workflow\n---\n\nWORKER BODY\n")
	cat := newSkillCatalog(userW, t.TempDir(), seedW, t.TempDir())

	bundle, err := skillsExportBundle(cat, skillKindWorkflow, "worker")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	var env exportBundle
	if err := json.Unmarshal(bundle, &env); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	var item exportItemMarkdown
	if err := json.Unmarshal(env.Item, &item); err != nil {
		t.Fatalf("bundle item: %v", err)
	}

	// A second machine: a fresh user catalog takes the bundle back byte-
	// for-byte — the markdown file is the item.
	fresh := newSkillCatalog(t.TempDir(), t.TempDir(), "", "")
	msg, err := skillsImportCore(fresh, skillKindWorkflow, bundle)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !strings.Contains(msg, "worker") {
		t.Fatalf("import report does not name the entry: %s", msg)
	}
	got, err := os.ReadFile(filepath.Join(fresh.userWorkflows, "worker.md"))
	if err != nil {
		t.Fatalf("imported workflow missing: %v", err)
	}
	if string(got) != item.Markdown {
		t.Fatalf("round-trip is not byte-exact:\n%s\nvs\n%s", got, item.Markdown)
	}
}

func TestExportShareSkillRoundTrip(t *testing.T) {
	seedS, userS := t.TempDir(), t.TempDir()
	seedText := "---\nname: git-flow\ndescription: Branch hygiene\n---\n\nGIT FLOW BODY\n"
	skillsWrite(t, seedS, "git-flow", seedText)
	cat := newSkillCatalog(t.TempDir(), userS, "", seedS)

	bundle, err := skillsExportBundle(cat, skillKindSkill, "git-flow")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	fresh := newSkillCatalog(t.TempDir(), t.TempDir(), "", "")
	if _, err := skillsImportCore(fresh, skillKindSkill, bundle); err != nil {
		t.Fatalf("import: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(fresh.userSkills, "git-flow.md"))
	if err != nil {
		t.Fatalf("imported skill missing: %v", err)
	}
	if string(got) != seedText {
		t.Fatalf("round-trip changed the skill:\n%s", got)
	}
}

func TestExportShareSeedExportUntouched(t *testing.T) {
	seedW, userW := t.TempDir(), t.TempDir()
	seedText := "---\nname: worker\ndescription: Task rotation\nskills:\n  - board-workflow\n---\n\nWORKER BODY\n"
	skillsWrite(t, seedW, "worker", seedText)
	cat := newSkillCatalog(userW, t.TempDir(), seedW, t.TempDir())

	before, err := os.ReadFile(filepath.Join(seedW, "worker.md"))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := skillsExportBundle(cat, skillKindWorkflow, "worker")
	if err != nil {
		t.Fatalf("export of a shipped seed: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(seedW, "worker.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("exporting a seed touched it:\n%s\nvs\n%s", before, after)
	}
	var env exportBundle
	if err := json.Unmarshal(bundle, &env); err != nil {
		t.Fatal(err)
	}
	var item exportItemMarkdown
	if err := json.Unmarshal(env.Item, &item); err != nil {
		t.Fatal(err)
	}
	if item.Markdown != seedText {
		t.Fatalf("a seed exports as itself, got:\n%s", item.Markdown)
	}
}

func TestExportShareCollision(t *testing.T) {
	proj, glob := exportEnv(t)
	exportFlowFixture(t, proj, "review-then-fix")

	bundle, err := flowsExportBundle("review-then-fix")
	if err != nil {
		t.Fatal(err)
	}
	// First import lands clean; the second takes the imported suffix; the
	// third keeps going — and the machine's original is never overwritten.
	first, err := flowsImportCore(bundle, FlowScopeGlobal)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(first, "(imported") {
		t.Fatalf("first import renamed itself: %s", first)
	}
	orig, err := os.ReadFile(filepath.Join(glob, "review-then-fix.json"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := flowsImportCore(bundle, FlowScopeGlobal)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second, "(imported)") {
		t.Fatalf("second import did not take the imported name: %s", second)
	}
	third, err := flowsImportCore(bundle, FlowScopeGlobal)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(third, "(imported 2)") {
		t.Fatalf("third import did not take the second imported name: %s", third)
	}
	after, err := os.ReadFile(filepath.Join(glob, "review-then-fix.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(orig) != string(after) {
		t.Fatalf("the collision overwrote the original")
	}
	// The imported file's own name follows its stem, so list/show/compile
	// agree on what landed.
	imported, err := LoadFlow(filepath.Join(glob, "review-then-fix (imported).json"))
	if err != nil {
		t.Fatal(err)
	}
	if imported.Name != "review-then-fix (imported)" {
		t.Fatalf("imported flow keeps the old name: %q", imported.Name)
	}
}

func TestExportShareValidation(t *testing.T) {
	proj, _ := exportEnv(t)
	exportFlowFixture(t, proj, "review-then-fix")
	bundle, err := flowsExportBundle("review-then-fix")
	if err != nil {
		t.Fatal(err)
	}

	for name, raw := range map[string][]byte{
		"not JSON":            []byte("hello"),
		"wrong marker":        []byte(`{"bundle":"agenty.export/v2","kind":"flow","name":"x","item":{}}`),
		"wrong kind":          bundle, // a flow bundle into the workflow face
		"nameless":            []byte(`{"bundle":"agenty.export/v1","kind":"flow","item":{}}`),
		"path-separator name": []byte(`{"bundle":"agenty.export/v1","kind":"flow","name":"a/b","item":{}}`),
	} {
		want := ""
		if name == "wrong kind" {
			want = "workflow"
		}
		_, err := exportParseBundle(raw, want)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}

	// A flow bundle whose item is not a flow document is refused too.
	broken := []byte(`{"bundle":"agenty.export/v1","kind":"flow","name":"x","item":{"schema":"agenty.flow/v2","name":"x","nodes":[],"edges":[]}}`)
	if _, err := flowsImportCore(broken, FlowScopeGlobal); err == nil {
		t.Fatal("flow bundle with a foreign schema was accepted")
	}

	// A markdown bundle without its markdown is refused, and one whose
	// markdown does not parse leaves nothing behind.
	userW := t.TempDir()
	cat := newSkillCatalog(userW, t.TempDir(), "", "")
	noMarkdown := []byte(`{"bundle":"agenty.export/v1","kind":"workflow","name":"x","item":{"body":"hi"}}`)
	if _, err := skillsImportCore(cat, skillKindWorkflow, noMarkdown); err == nil {
		t.Fatal("markdown bundle without markdown was accepted")
	}
	badFrontmatter := []byte(`{"bundle":"agenty.export/v1","kind":"workflow","name":"x","item":{"markdown":"---\nunknown-key: 1\n---\n\nbody\n"}}`)
	if _, err := skillsImportCore(cat, skillKindWorkflow, badFrontmatter); err == nil {
		t.Fatal("markdown that does not parse was accepted")
	}
	if entries, _ := os.ReadDir(userW); len(entries) != 0 {
		t.Fatalf("a refused import left files behind: %v", entries)
	}

	// The --out split: "<name>", "<name> --out F", "--out=F" split; anything
	// else is the usage signal.
	if n, o, ok := exportSplitOut([]string{"x", "--out", "f.json"}); !ok || n != "x" || o != "f.json" {
		t.Fatalf("exportSplitOut --out: %q %q %v", n, o, ok)
	}
	if n, o, ok := exportSplitOut([]string{"--out=f.json", "x"}); !ok || n != "x" || o != "f.json" {
		t.Fatalf("exportSplitOut --out=: %q %q %v", n, o, ok)
	}
	if _, _, ok := exportSplitOut([]string{"x", "y"}); ok {
		t.Fatal("exportSplitOut accepted two names")
	}
	if _, _, ok := exportSplitOut([]string{"x", "--out"}); ok {
		t.Fatal("exportSplitOut accepted a bare --out")
	}
}
