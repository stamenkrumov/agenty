package main

// LOCA-193 unit tests — the flow-authoring MCP tools (story LOCA-189,
// docs/PLAN-mcp-server.md §3.2). The TestMCPTool prefix joins the TestMCP
// suite convention (tests/smoke.sh runs `go test -run TestMCP` and pins
// these names in the "agenty MCP server core" section).
//
// Hermetic by construction, on the same recipe as the LOCA-192 tests: the
// flow scopes are pointed at throwaway dirs through the builder core's own
// env knobs (AGENTY_FLOWS_DIR / AGENTY_FLOWS_GLOBAL_DIR — resolved at call
// time, so t.Setenv's cleanup restores the machine layout), and the catalog
// tests build the engine over t.TempDir() fixtures with newSkillCatalog.
// Red until the tools land (TDD): the named tests do not exist yet.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpFlowsFixture points both flow scopes at throwaway dirs and returns
// them (project first).
func mcpFlowsFixture(t *testing.T) (projDir, globalDir string) {
	t.Helper()
	sb := t.TempDir()
	projDir = filepath.Join(sb, "proj", "flows")
	globalDir = filepath.Join(sb, "global", "flows")
	t.Setenv("AGENTY_FLOWS_DIR", projDir)
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", globalDir)
	return projDir, globalDir
}

// mcpSimpleGraph is a minimal VALID flow: start → step → end, zero
// findings — the save/show/delete/export round trip's payload.
func mcpSimpleGraph(name string) map[string]any {
	return map[string]any{
		"schema": FlowSchemaV1,
		"name":   name,
		"nodes": []any{
			map[string]any{"id": "n1", "type": FlowNodeStart},
			map[string]any{"id": "n2", "type": FlowNodeStep, "title": "Do the thing", "body": "Do it carefully."},
			map[string]any{"id": "n3", "type": FlowNodeEnd},
		},
		"edges": []any{
			map[string]any{"from": "n1", "to": "n2"},
			map[string]any{"from": "n2", "to": "n3"},
		},
	}
}

// mcpRichGraph exercises every block kind the compiler renders: a step with
// an attached skill, a condition with two declared branches, a capped loop.
// The edges form a DAG — the loop repeats by verdict, not by a back edge (a
// back edge through a non-loop block would be a cycle finding).
func mcpRichGraph(name string) map[string]any {
	return map[string]any{
		"schema":      FlowSchemaV1,
		"name":        name,
		"description": "Triage a maintenance finding",
		"nodes": []any{
			map[string]any{"id": "s", "type": FlowNodeStart},
			map[string]any{"id": "chk", "type": FlowNodeStep, "title": "Check", "body": "Run the checks.", "skills": []any{"verify"}},
			map[string]any{"id": "cond", "type": FlowNodeCondition, "criteria": "All green?", "branches": []any{
				map[string]any{"label": "pass"},
				map[string]any{"label": "fail"},
			}},
			map[string]any{"id": "fix", "type": FlowNodeLoop, "title": "Fix", "body": "Repair the failure.", "maxIterations": 3, "criteria": "Fixed?"},
			map[string]any{"id": "done", "type": FlowNodeEnd},
		},
		"edges": []any{
			map[string]any{"from": "s", "to": "chk"},
			map[string]any{"from": "chk", "to": "cond"},
			map[string]any{"from": "cond", "to": "done", "branch": "pass"},
			map[string]any{"from": "cond", "to": "fix", "branch": "fail"},
			map[string]any{"from": "fix", "to": "done"},
		},
	}
}

// mcpCatalogFixture builds a workflows catalog with one shipped seed, for
// the workflows_new landing tests.
func mcpWfCatalogFixture(t *testing.T) *skillCatalog {
	t.Helper()
	sb := t.TempDir()
	userW := filepath.Join(sb, "user", "workflows")
	seedW := filepath.Join(sb, "seed", "workflows")
	skillsWrite(t, seedW, "seeded", "---\ndescription: A shipped seed workflow\n---\nSeeded body.\n")
	return newSkillCatalog(userW, filepath.Join(sb, "user", "skills"), seedW, filepath.Join(sb, "seed", "skills"))
}

// ---------------------------------------------------------------------------
// flows_list / flows_show — the read side
// ---------------------------------------------------------------------------

func TestMCPToolFlowsList(t *testing.T) {
	projDir, globalDir := mcpFlowsFixture(t)
	save := mcpFlowsSave()
	if _, err := save(map[string]any{"name": "alpha", "graph": mcpSimpleGraph("alpha")}); err != nil {
		t.Fatalf("flows_save(alpha): %v", err)
	}
	if _, err := save(map[string]any{"name": "beta", "scope": FlowScopeGlobal, "graph": mcpSimpleGraph("beta")}); err != nil {
		t.Fatalf("flows_save(beta, global): %v", err)
	}
	// A broken file rides the list with its parse error — hiding it would
	// hide the problem (the catalog list's own rule).
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "broken.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("plant broken flow: %v", err)
	}

	out, err := mcpFlowsList()(nil)
	if err != nil {
		t.Fatalf("flows_list: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	flows, _ := m["flows"].([]any)
	if len(flows) != 3 {
		t.Fatalf("flows = %v, want 3 entries (alpha, beta, broken)", m["flows"])
	}
	// Sorted by name; the origin marker is the scope field.
	want := []struct{ name, scope string }{
		{"alpha", FlowScopeProject},
		{"beta", FlowScopeGlobal},
		{"broken", FlowScopeProject},
	}
	for i, w := range want {
		e, _ := flows[i].(map[string]any)
		if e == nil || e["name"] != w.name || e["scope"] != w.scope {
			t.Errorf("entry %d = %v, want %s/%s", i, flows[i], w.name, w.scope)
		}
	}
	// The parsed entries carry block counts and descriptions; the broken
	// one carries its parse error instead of counts.
	a, _ := flows[0].(map[string]any)
	if a["blocks"] != float64(3) {
		t.Errorf("alpha blocks = %v, want 3", a["blocks"])
	}
	if a["description"] != "" {
		t.Errorf("alpha description = %v, want empty (the simple graph declares none)", a["description"])
	}
	br, _ := flows[2].(map[string]any)
	if pe, _ := br["parse_error"].(string); pe == "" {
		t.Errorf("broken parse_error = %v, want the load error", br["parse_error"])
	}
	if _, has := br["blocks"]; has {
		t.Errorf("broken entry carries blocks = %v — a flow that does not parse has no counts", br["blocks"])
	}
	// The scope dirs ride along: an empty list reads as "no flows", with
	// the dirs it also reads as "where I looked".
	dirs, _ := m["dirs"].(map[string]any)
	if dirs == nil || dirs["project"] != projDir || dirs["global"] != globalDir {
		t.Errorf("dirs = %v, want the fixture's two scope dirs", m["dirs"])
	}
}

func TestMCPToolFlowsShow(t *testing.T) {
	projDir, _ := mcpFlowsFixture(t)
	if _, err := mcpFlowsSave()(map[string]any{"name": "alpha", "graph": mcpSimpleGraph("alpha")}); err != nil {
		t.Fatalf("flows_save(alpha): %v", err)
	}
	h := mcpFlowsShow()
	out, err := h(map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatalf("flows_show(alpha): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any) // the wire shape, as the server marshals it
	if m["name"] != "alpha" || m["scope"] != FlowScopeProject || m["path"] == "" {
		t.Errorf("show = %v, want the entry's identity fields", out)
	}
	if m["blocks"] != float64(3) || m["edges"] != float64(2) {
		t.Errorf("blocks/edges = %v/%v, want 3/2", m["blocks"], m["edges"])
	}
	// The graph rides as JSON; findings are an empty list (never null) on a
	// valid graph.
	g, _ := m["graph"].(map[string]any)
	if g == nil || g["schema"] != FlowSchemaV1 || g["name"] != "alpha" {
		t.Errorf("graph = %v, want the v1 document", m["graph"])
	}
	findings, ok := m["findings"].([]any)
	if !ok || len(findings) != 0 {
		t.Errorf("findings = %#v, want an empty list (valid graph)", m["findings"])
	}
	// Unknown names are tool errors with a readable message.
	if _, err := h(map[string]any{"name": "nope"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("flows_show(nope) err = %v, want a not-found tool error", err)
	}
	// A file that does not parse is an error naming the path.
	if err := os.WriteFile(filepath.Join(projDir, "bad.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatalf("plant: %v", err)
	}
	if _, err := h(map[string]any{"name": "bad"}); err == nil || !strings.Contains(err.Error(), "does not parse") {
		t.Errorf("flows_show(bad) err = %v, want a parse error", err)
	}
}

// ---------------------------------------------------------------------------
// flows_save — create or update, findings block the write
// ---------------------------------------------------------------------------

func TestMCPToolFlowsSave(t *testing.T) {
	projDir, globalDir := mcpFlowsFixture(t)
	h := mcpFlowsSave()
	out, err := h(map[string]any{"name": "alpha", "graph": mcpSimpleGraph("alpha")})
	if err != nil {
		t.Fatalf("flows_save(alpha): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["saved"] != true || m["created"] != true || m["scope"] != FlowScopeProject {
		t.Errorf("save result = %v, want saved/created/project", out)
	}
	path := filepath.Join(projDir, "alpha.json")
	if m["path"] != path {
		t.Errorf("path = %v, want %s", m["path"], path)
	}
	// The written file re-parses, and the graph's own name field follows
	// the save name — the file stem is the flow's identity (the import
	// rule), even when the passed graph carries a different one.
	g2 := mcpSimpleGraph("wrong-name")
	if _, err := h(map[string]any{"name": "beta", "scope": FlowScopeGlobal, "graph": g2}); err != nil {
		t.Fatalf("flows_save(beta, graph with foreign name): %v", err)
	}
	f, err := LoadFlow(filepath.Join(globalDir, "beta.json"))
	if err != nil {
		t.Fatalf("reload beta: %v", err)
	}
	if f.Name != "beta" {
		t.Errorf("graph name = %q, want the save name %q", f.Name, "beta")
	}
	// An update in the same scope overwrites (created=false) — upsert.
	out2, err := h(map[string]any{"name": "alpha", "graph": mcpRichGraph("alpha")})
	if err != nil {
		t.Fatalf("flows_save(alpha) update: %v", err)
	}
	m2 := mcpJSON(t, out2).(map[string]any)
	if m2["created"] != false {
		t.Errorf("update created = %v, want false", m2["created"])
	}
	f, err = LoadFlow(path)
	if err != nil {
		t.Fatalf("reload alpha: %v", err)
	}
	if len(f.Nodes) != 5 {
		t.Errorf("alpha now holds %d nodes, want the updated rich graph's 5", len(f.Nodes))
	}
	// The graph also accepts its JSON text (the same document, stringified).
	if _, err := h(map[string]any{"name": "gamma", "graph": `{"schema":"agenty.flow/v1","name":"gamma","nodes":[{"id":"n1","type":"start"},{"id":"n2","type":"end"}],"edges":[{"from":"n1","to":"n2"}]}`}); err != nil {
		t.Errorf("flows_save with a stringified graph: %v", err)
	}
	// Refusals: bad names, missing graph, unknown scope.
	for _, args := range []map[string]any{
		{"name": "bad/name", "graph": mcpSimpleGraph("x")},
		{"name": "alpha"},
		{"name": "alpha", "scope": "sideways", "graph": mcpSimpleGraph("x")},
	} {
		if _, err := h(args); err == nil {
			t.Errorf("flows_save(%v) accepted", args)
		}
	}
}

func TestMCPToolFlowsSaveInvalid(t *testing.T) {
	projDir, _ := mcpFlowsFixture(t)
	h := mcpFlowsSave()
	// A graph with an orphan node: the validator's finding comes back in
	// the tool error with its code, path and reason — and NOTHING is
	// written (the acceptance criterion).
	orphan := mcpSimpleGraph("orph")
	orphan["nodes"] = append(orphan["nodes"].([]any), map[string]any{"id": "ghost", "type": FlowNodeStep})
	_, err := h(map[string]any{"name": "orph", "graph": orphan})
	if err == nil {
		t.Fatal("flows_save accepted a graph with an orphan node")
	}
	if !strings.Contains(err.Error(), "orphan") || !strings.Contains(err.Error(), "nodes[3]") {
		t.Errorf("error = %q, want the validator's code and path", err.Error())
	}
	if _, err := os.Stat(filepath.Join(projDir, "orph.json")); err == nil {
		t.Error("an invalid graph was written — nothing may land on a finding")
	}
	// A document that is not a v1 flow is a parse error naming the schema.
	_, err = h(map[string]any{"name": "noschema", "graph": map[string]any{"nodes": []any{}}})
	if err == nil || !strings.Contains(err.Error(), FlowSchemaV1) {
		t.Errorf("schema-less graph err = %v, want the schema expectation", err)
	}
}

// ---------------------------------------------------------------------------
// flows_delete — user copies (flows have no seeds; every flow is a user copy)
// ---------------------------------------------------------------------------

func TestMCPToolFlowsDelete(t *testing.T) {
	projDir, globalDir := mcpFlowsFixture(t)
	save := mcpFlowsSave()
	if _, err := save(map[string]any{"name": "alpha", "graph": mcpSimpleGraph("alpha")}); err != nil {
		t.Fatalf("flows_save(alpha): %v", err)
	}
	if _, err := save(map[string]any{"name": "beta", "scope": FlowScopeGlobal, "graph": mcpSimpleGraph("beta")}); err != nil {
		t.Fatalf("flows_save(beta): %v", err)
	}
	h := mcpFlowsDelete()
	// An explicit scope deletes there and reports it.
	out, err := h(map[string]any{"name": "alpha", "scope": FlowScopeProject})
	if err != nil {
		t.Fatalf("flows_delete(alpha, project): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["deleted"] != true {
		t.Errorf("delete result = %v, want deleted", out)
	}
	if _, err := os.Stat(filepath.Join(projDir, "alpha.json")); err == nil {
		t.Error("alpha survived its delete")
	}
	// The empty scope resolves project-first: beta lives only in global,
	// so the default delete finds it there.
	if _, err := h(map[string]any{"name": "beta"}); err != nil {
		t.Fatalf("flows_delete(beta, default scope): %v", err)
	}
	if _, err := os.Stat(filepath.Join(globalDir, "beta.json")); err == nil {
		t.Error("beta survived its default-scope delete")
	}
	// Deleting twice is a readable error, never a panic.
	if _, err := h(map[string]any{"name": "alpha"}); err == nil || !strings.Contains(err.Error(), "no flow") {
		t.Errorf("double delete err = %v, want a not-found tool error", err)
	}
}

// ---------------------------------------------------------------------------
// flows_compile — graph → markdown, findings are the error
// ---------------------------------------------------------------------------

func TestMCPToolFlowsCompile(t *testing.T) {
	projDir, _ := mcpFlowsFixture(t)
	if _, err := mcpFlowsSave()(map[string]any{"name": "triage", "graph": mcpRichGraph("triage")}); err != nil {
		t.Fatalf("flows_save(triage): %v", err)
	}
	out, err := mcpFlowsCompile()(map[string]any{"name": "triage"})
	if err != nil {
		t.Fatalf("flows_compile(triage): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	md, _ := m["markdown"].(string)
	// The compiled shape: frontmatter (name, description, the attached
	// skills union), ordered step bodies, the verdict-protocol section.
	for _, want := range []string{
		"name: triage",
		"description: Triage a maintenance finding",
		"skills:\n- verify",
		"Run the checks.",
		`{"verdict":"pass","reason":"<one short sentence>"}`,
		`{"verdict":"continue","reason":"<one short sentence>"}`,
		"max 3 passes",
		"Failure target: stop",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("compiled markdown lacks %q:\n%s", want, md)
		}
	}
	if m["valid"] != true {
		t.Errorf("valid = %v, want true", m["valid"])
	}
	if n, _ := m["chars"].(float64); int(n) != len([]rune(md)) {
		t.Errorf("chars = %v, want %d", m["chars"], len([]rune(md)))
	}
	// A flow with findings never compiles: the findings ARE the error.
	// Planted as a raw file — flows_save would refuse it, which is exactly
	// the point: a broken file on disk (an editor's, an import's) still
	// reaches compile, and compile still refuses it readably.
	brokenRaw := `{"schema":"agenty.flow/v1","name":"broken","nodes":[` +
		`{"id":"n1","type":"start"},{"id":"n2","type":"step"},{"id":"n3","type":"end"},` +
		`{"id":"ghost","type":"step"}],` +
		`"edges":[{"from":"n1","to":"n2"},{"from":"n2","to":"n3"}]}`
	if err := os.WriteFile(filepath.Join(projDir, "broken.json"), []byte(brokenRaw), 0o644); err != nil {
		t.Fatalf("plant broken flow: %v", err)
	}
	_, err = mcpFlowsCompile()(map[string]any{"name": "broken"})
	if err == nil || !strings.Contains(err.Error(), "orphan") {
		t.Errorf("compile of a broken flow err = %v, want the findings", err)
	}
	// Unknown names are tool errors.
	if _, err := mcpFlowsCompile()(map[string]any{"name": "nope"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("flows_compile(nope) err = %v, want a not-found tool error", err)
	}
}

// ---------------------------------------------------------------------------
// flows_export — the portable bundle as the tool result
// ---------------------------------------------------------------------------

func TestMCPToolFlowsExport(t *testing.T) {
	mcpFlowsFixture(t)
	if _, err := mcpFlowsSave()(map[string]any{"name": "alpha", "graph": mcpSimpleGraph("alpha")}); err != nil {
		t.Fatalf("flows_save(alpha): %v", err)
	}
	out, err := mcpFlowsExport()(map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatalf("flows_export(alpha): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["bundle"] != exportBundleFormat {
		t.Errorf("bundle = %v, want %q", m["bundle"], exportBundleFormat)
	}
	if m["kind"] != exportKindFlow || m["name"] != "alpha" {
		t.Errorf("kind/name = %v/%v, want flow/alpha", m["kind"], m["name"])
	}
	item, _ := m["item"].(map[string]any)
	if item == nil || item["schema"] != FlowSchemaV1 {
		t.Errorf("item = %v, want the v1 graph inline", m["item"])
	}
	// Unknown names are tool errors; so is a flow that does not parse.
	if _, err := mcpFlowsExport()(map[string]any{"name": "nope"}); err == nil {
		t.Error("flows_export(nope) accepted")
	}
}

// ---------------------------------------------------------------------------
// workflows_new — landing in the user catalog
// ---------------------------------------------------------------------------

func TestMCPToolWorkflowsNew(t *testing.T) {
	cat := mcpWfCatalogFixture(t)
	h := mcpWorkflowsNew(cat)
	markdown := "---\nname: triage\ndescription: Triage a finding\n---\n\nYou are running the flow.\n"
	out, err := h(map[string]any{"name": "triage", "markdown": markdown})
	if err != nil {
		t.Fatalf("workflows_new(triage): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["name"] != "triage" || m["origin"] != skillSourceUser || m["path"] == "" {
		t.Errorf("result = %v, want the landed entry's identity", out)
	}
	raw, err := os.ReadFile(m["path"].(string))
	if err != nil || string(raw) != markdown {
		t.Errorf("landed file = %q (err %v), want the markdown verbatim", raw, err)
	}
	// The landed entry resolves through the engine like any user workflow.
	if _, err := cat.skillsResolve(skillKindWorkflow, "triage"); err != nil {
		t.Errorf("the landed workflow does not resolve: %v", err)
	}
	// A user entry of the same name is NEVER overwritten.
	if _, err := h(map[string]any{"name": "triage", "markdown": "---\nname: x\n---\nother\n"}); err == nil {
		t.Error("workflows_new overwrote an existing user entry")
	}
	if raw2, _ := os.ReadFile(m["path"].(string)); string(raw2) != markdown {
		t.Error("the refused landing still changed the file")
	}
	// A same-named shipped seed is shadowed by identity — the compile
	// path's rule; the seed itself stays byte-identical.
	seedPath := filepath.Join(cat.seedWorkflows, "seeded.md")
	seedBefore, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatalf("read seed: %v", err)
	}
	if _, err := h(map[string]any{"name": "seeded", "markdown": markdown}); err != nil {
		t.Fatalf("workflows_new over a seed name: %v", err)
	}
	seedAfter, _ := os.ReadFile(seedPath)
	if string(seedBefore) != string(seedAfter) {
		t.Error("the shipped seed changed — seeds are read-only")
	}
	// Markdown that does not parse is refused AND undone (the import
	// path's rule — never leave a broken catalog entry behind).
	brokenPath := filepath.Join(cat.userWorkflows, "broken.md")
	if _, err := h(map[string]any{"name": "broken", "markdown": "---\nname: broken"}); err == nil {
		t.Error("unparseable markdown accepted")
	}
	if _, err := os.Stat(brokenPath); err == nil {
		t.Error("the unparseable landing was left on disk")
	}
	// Empty markdown and bad names are tool errors.
	if _, err := h(map[string]any{"name": "x", "markdown": "   "}); err == nil {
		t.Error("empty markdown accepted")
	}
	if _, err := h(map[string]any{"name": "a/b", "markdown": markdown}); err == nil {
		t.Error("path-bearing name accepted")
	}
}

// ---------------------------------------------------------------------------
// the acceptance round trip: save → show → compile → land
// ---------------------------------------------------------------------------

func TestMCPToolFlowAuthoringRoundTrip(t *testing.T) {
	projDir, _ := mcpFlowsFixture(t)
	cat := mcpWfCatalogFixture(t)

	// 1. flows_save (valid graph, project scope).
	saved, err := mcpFlowsSave()(map[string]any{"name": "triage", "graph": mcpRichGraph("triage")})
	if err != nil {
		t.Fatalf("flows_save: %v", err)
	}
	s := mcpJSON(t, saved).(map[string]any)
	if s["created"] != true {
		t.Errorf("save created = %v, want true", s["created"])
	}
	if _, err := os.Stat(filepath.Join(projDir, "triage.json")); err != nil {
		t.Errorf("the saved flow is not on disk: %v", err)
	}

	// 2. flows_show (graph + no findings).
	showed, err := mcpFlowsShow()(map[string]any{"name": "triage"})
	if err != nil {
		t.Fatalf("flows_show: %v", err)
	}
	sh := mcpJSON(t, showed).(map[string]any)
	if findings, _ := sh["findings"].([]any); len(findings) != 0 {
		t.Errorf("findings = %v, want none on the valid graph", sh["findings"])
	}

	// 3. flows_compile (compiled markdown + the verdict-protocol section).
	compiled, err := mcpFlowsCompile()(map[string]any{"name": "triage"})
	if err != nil {
		t.Fatalf("flows_compile: %v", err)
	}
	md, _ := compiled.(map[string]any)["markdown"].(string)
	if !strings.Contains(md, `{"verdict":"pass"`) || !strings.Contains(md, `{"verdict":"continue"`) {
		t.Errorf("compiled markdown lacks the verdict-protocol section:\n%s", md)
	}

	// 4. workflows_new lands it in the user catalog — the loop's last
	// step; the next spawn composes it like any other entry.
	landed, err := mcpWorkflowsNew(cat)(map[string]any{"name": "triage", "markdown": md})
	if err != nil {
		t.Fatalf("workflows_new: %v", err)
	}
	path, _ := landed.(map[string]any)["path"].(string)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the workflow is not in the user catalog: %v", err)
	}
	// The rich graph attaches the "verify" skill — compose resolves
	// attachments like any catalog entry, so the fixture carries it.
	skillsWrite(t, cat.userSkills, "verify", "VERIFY BODY\n")
	prompt, err := cat.Compose("triage")
	if err != nil {
		t.Fatalf("compose of the landed workflow: %v", err)
	}
	if !strings.Contains(prompt, "Run the checks.") {
		t.Errorf("the composed prompt lacks the flow's step body:\n%s", prompt)
	}
}
