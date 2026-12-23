package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// LOCA-168 (O3 of story LOCA-164, docs/PLAN-skills-tools-alignment.md §3.3):
// spawn alignment — the declared-server merge. The wrapper's MCP-config step
// (selection → merge → lean) copies each declared tool's missing MCP-server
// definition from the agent's registration file into the document the lean
// write consumes, so the derived lean config carries the servers; a declared
// server registered nowhere warns once and the spawn proceeds.
//
// Fixture configs only, hermetic by construction: a throwaway HOME carries
// the agent's registration file, AGENTY_CONFIG_DIR the catalog
// (workflows/ + skills/) and the effective category config, the allowlist is
// a fixture source file — never the live config, never the network. The
// silent-legacy path (no catalog deployed) and the byte-identity of the
// no-adds lean write are pinned here too: they are what keeps the parity
// harnesses green.

// mcpMergeSandbox builds the fixture world: HOME with the agent's MCP-server
// registration file (regJSON), AGENTY_CONFIG_DIR with the catalog — a
// "worker" workflow attaching skill "ws", "ws" declaring the given block-list
// tools (skillTools, "" for no declaration), the task-rotation worker type
// linking pull → worker + resume → worker-resume (LOCA-214: the merge walks
// the registry's union, declaration order) — and the fixture allowlist
// source file (srcJSON). Returns the source path, the registration file path
// and the sandbox home.
func mcpMergeSandbox(t *testing.T, regJSON, srcJSON, skillTools string) (srcPath, regFile, home string) {
	t.Helper()
	home = t.TempDir()
	conf := filepath.Join(home, ".config", "agenty")
	wfDir := filepath.Join(conf, "workflows")
	skDir := filepath.Join(conf, "skills")
	skillsWrite(t, wfDir, "worker", "---\nskills:\n- ws\n---\nW-BODY\n")
	wsBody := "---\n---\nS-BODY\n"
	if skillTools != "" {
		wsBody = "---\ntools:\n" + skillTools + "\n---\nS-BODY\n"
	}
	skillsWrite(t, skDir, "ws", wsBody)
	skillsWrite(t, filepath.Join(conf, "workers"), "task-rotation",
		"---\ndisplay-name: Rotation\nworkflows:\n  - pull: worker\n  - resume: worker-resume\n---\n")
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	srcPath = filepath.Join(home, "mcp-src.json")
	if err := os.WriteFile(srcPath, []byte(srcJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	regFile = filepath.Join(home, ".claude.json")
	if err := os.WriteFile(regFile, []byte(regJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return srcPath, regFile, home
}

// A declared tool's server absent from the allowlist but present in the
// agent's registration file appears in the merge — and in the derived lean
// config the lean write produces from it (the acceptance criterion, in both
// halves: the merge carries it, the lean file carries it, penpot stays
// popped, the source's own servers and key order survive).
func TestSpawnMcpMergeCarriesDeclaredServers(t *testing.T) {
	srcPath, regFile, home := mcpMergeSandbox(t,
		`{"mcpServers": {"playwright": {"command": "pw"}, "doop": {"command": "doop-mcp", "env": {"TOKEN": "secret"}}}}`,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		"  - design\n")
	var warns []string
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(m string) { warns = append(warns, m) })
	if len(warns) != 0 {
		t.Fatalf("a registered server must not warn: %v", warns)
	}
	if len(adds) != 1 || adds[0].name != "doop" {
		t.Fatalf("merge must add exactly the declared server 'doop': %+v", adds)
	}
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, adds); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(lean)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{`"doop"`, `"doop-mcp"`, `"TOKEN"`, `"playwright"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("lean config must carry %s:\n%s", want, got)
		}
	}
	// The merged server lands after the source's own (append order), the
	// source's key order survives, and penpot stays popped.
	if strings.Index(got, "playwright") > strings.Index(got, "doop") {
		t.Fatalf("source key order must survive:\n%s", got)
	}
	if strings.Contains(got, "penpot") {
		t.Fatalf("penpot must stay popped:\n%s", got)
	}
}

// A declared server registered nowhere produces exactly one warning line and
// the spawn proceeds — the merge simply carries nothing (the fail-safe
// invariant is untouched; the tool is unavailable, exactly the
// optional-category semantics the resolver already has).
func TestSpawnMcpMergeWarnsAbsentServer(t *testing.T) {
	srcPath, regFile, home := mcpMergeSandbox(t,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		"  - design\n")
	var warns []string
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(m string) { warns = append(warns, m) })
	if len(adds) != 0 {
		t.Fatalf("nothing to merge when the server is registered nowhere: %+v", adds)
	}
	if len(warns) != 1 {
		t.Fatalf("exactly one warning line, got %d: %v", len(warns), warns)
	}
	if !strings.Contains(warns[0], "doop") {
		t.Fatalf("the warning must name the server 'doop': %q", warns[0])
	}
	// The spawn proceeds: with nothing to merge the lean write is today's
	// byte path — no failure, no new location.
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, adds); err != nil {
		t.Fatal(err)
	}
}

// The silent-legacy path: no catalog deployed (the parity harnesses' sandbox
// HOME) — no merge, no warning, nothing read. This is what keeps the parity
// harnesses' byte-compared output from drifting.
func TestSpawnMcpMergeSkippedWithoutCatalog(t *testing.T) {
	home := t.TempDir()
	conf := t.TempDir() // no workflows/ or skills/ inside — the catalog is absent
	srcPath := filepath.Join(home, "mcp-src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	var warns []string
	adds := mergeDeclaredServersForSpawn(srcPath, filepath.Join(home, ".claude.json"),
		func(m string) { warns = append(warns, m) })
	if len(adds) != 0 || len(warns) != 0 {
		t.Fatalf("no catalog → silent legacy: adds=%+v warns=%v", adds, warns)
	}
}

// A deployed catalog whose workflows declare nothing — the shipped seeds
// today (their declarations carry placeholders and resolve through the
// default categories) — merges nothing and warns nothing.
func TestSpawnMcpMergeNoDeclarations(t *testing.T) {
	srcPath, regFile, _ := mcpMergeSandbox(t,
		`{"mcpServers": {"doop": {"command": "doop-mcp"}}}`,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		"") // ws declares nothing
	var warns []string
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(m string) { warns = append(warns, m) })
	if len(adds) != 0 || len(warns) != 0 {
		t.Fatalf("no declarations → no merge: adds=%+v warns=%v", adds, warns)
	}
}

// Byte-identity guard: with no adds the merged write is exactly today's
// writeLeanMCP — the parity harnesses' frozen bytes.
func TestSpawnMcpMergeLeanByteIdentity(t *testing.T) {
	src := `{
  "mcpServers": {
    "playwright": {"command": "pw", "args": ["--headless"]},
    "penpot": {"command": "penpot-mcp"},
    "paca": {"command": "paca", "env": {"PACA_API_KEY": "k"}, "on": true, "n": 3}
  },
  "top": null
}`
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.json")
	os.WriteFile(srcPath, []byte(src), 0o644)
	plain := filepath.Join(dir, "plain.json")
	merged := filepath.Join(dir, "merged.json")
	if err := writeLeanMCP(srcPath, plain); err != nil {
		t.Fatal(err)
	}
	if err := writeLeanMCPMerged(srcPath, merged, nil); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(plain)
	b, _ := os.ReadFile(merged)
	if string(a) != string(b) {
		t.Fatalf("no adds must be byte-identical to writeLeanMCP:\n%s\n---\n%s", a, b)
	}
}

// The merge honours the same server-target selection the lean write pops
// from: a config with the servers at the top level (no "mcpServers" wrapper)
// gains the declared server at the top level — and gains no wrapper key.
func TestSpawnMcpMergeTopLevelServers(t *testing.T) {
	srcPath, regFile, home := mcpMergeSandbox(t,
		`{"mcpServers": {"doop": {"command": "doop-mcp"}}}`,
		`{"playwright": {"command": "pw"}}`,
		"  - design\n")
	var warns []string
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(m string) { warns = append(warns, m) })
	if len(adds) != 1 || adds[0].name != "doop" {
		t.Fatalf("top-level config must gain 'doop': %+v (warns %v)", adds, warns)
	}
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, adds); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(lean)
	got := string(out)
	if strings.Contains(got, "mcpServers") {
		t.Fatalf("a top-level config must not gain an mcpServers wrapper:\n%s", got)
	}
	if !strings.Contains(got, `"doop"`) || !strings.Contains(got, `"playwright"`) {
		t.Fatalf("both servers must sit at the top level:\n%s", got)
	}
}

// `agenty tools check`'s annotation data: the declaring entries per declared
// reference (skillsDeclaredBy), and the per-resolved-tool fragment union
// (direct tool-id declarations first, then the category's own, deduped).
func TestToolsCheckDeclaredAnnotations(t *testing.T) {
	home := t.TempDir()
	conf := filepath.Join(home, ".config", "agenty")
	wfDir := filepath.Join(conf, "workflows")
	skDir := filepath.Join(conf, "skills")
	skillsWrite(t, wfDir, "worker", "---\nskills:\n- ws\n- wp\n---\nW\n")
	skillsWrite(t, wfDir, "direct", "---\ntools:\n- browser\n---\nD\n")
	skillsWrite(t, skDir, "ws", "---\ntools:\n- design\n---\nS\n")
	skillsWrite(t, skDir, "wp", "---\ntools:\n- project-management\n---\nS\n")
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", conf)

	by := skillsDeclaredBy()
	if got := by["design"]; len(got) != 1 || got[0] != `skill "ws"` {
		t.Fatalf(`design must be declared by skill "ws": %v`, got)
	}
	if got := by["project-management"]; len(got) != 1 || got[0] != `skill "wp"` {
		t.Fatalf(`project-management must be declared by skill "wp": %v`, got)
	}
	if got := by["browser"]; len(got) != 1 || got[0] != `workflow "direct"` {
		t.Fatalf(`browser must be declared by workflow "direct": %v`, got)
	}
	if got := by["paca"]; len(got) != 0 {
		t.Fatalf("nothing declares paca directly: %v", got)
	}

	// The resolved-tool annotation: category declarations plus direct id
	// declarations, deduped — the fragment list `tools check` appends.
	frags := toolsDeclaredFragments(by, categoryResolution{Name: "design", Tools: []string{"doop"}, Resolved: "doop"})
	if len(frags) != 1 || frags[0] != `skill "ws"` {
		t.Fatalf("design resolves to doop, declared by skill ws: %v", frags)
	}
	frags = toolsDeclaredFragments(by, categoryResolution{Name: "browser", Tools: []string{"playwright"}, Resolved: "playwright"})
	if len(frags) != 1 || frags[0] != `workflow "direct"` {
		t.Fatalf("direct-id declaration must annotate the resolved tool: %v", frags)
	}
	if frags := toolsDeclaredFragments(by, categoryResolution{Name: "paca", Tools: []string{"paca"}, Resolved: "paca"}); len(frags) != 0 {
		t.Fatalf("an undeclared resolved tool carries no annotation: %v", frags)
	}

	// The rendered line: the annotation rides the SAME line as the verdict
	// (the first cut split it onto its own line — the live check caught it).
	line := toolsCheckResolvedLine(categoryResolution{Name: "design", Tools: []string{"doop"}, Resolved: "doop"},
		[]string{`skill "ws"`})
	if line != `design: resolved doop — declared by skill "ws"` {
		t.Fatalf("resolved line with annotation: %q", line)
	}
	line = toolsCheckResolvedLine(categoryResolution{Name: "project-management", Required: true, Tools: []string{"paca"}, Resolved: "paca"}, nil)
	if line != `project-management (required): resolved paca` {
		t.Fatalf("resolved line without annotation: %q", line)
	}
}
