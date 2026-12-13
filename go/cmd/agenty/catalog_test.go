package main

// LOCA-42 unit tests for the tool catalog (browsing data — committed file +
// local overlay). The catalog NEVER feeds resolution: these tests pin the
// merge rule (overlay replaces same-id entries in place, overlay-only entries
// append, categories union sorted) and the render surface. The CLI behavior
// is pinned by tests/smoke.sh ("tool catalog" section).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func catalogEntryFor(id string, stars int) catalogEntry {
	lic := "MIT"
	return catalogEntry{ID: id, Repo: "https://github.com/x/" + id, Stars: stars,
		MCPServer: id, Summary: "s for " + id, License: &lic, Verified: "2026-12-11"}
}

func TestToolsLoadCatalogDropsIncompleteEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tool-catalog.json")
	body := `{"generated":"2026-12-11","categories":{"design":[
	  {"id":"keep","repo":"https://github.com/a/keep","stars":3,"mcp-server":"keep","summary":"","license":null,"verified":"2026-12-11"},
	  {"id":"","repo":"https://github.com/a/noid","stars":1},
	  {"repo":"https://github.com/a/norepo","stars":2}
	]}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := toolsLoadCatalog(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := doc.Categories["design"]
	if len(got) != 1 || got[0].ID != "keep" {
		t.Fatalf("expected only 'keep' to survive, got %+v", got)
	}
	if got[0].License != nil {
		t.Fatalf("license null must stay nil, got %v", *got[0].License)
	}
}

func TestToolsLoadCatalogMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(path, []byte(`{"categories": `), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := toolsLoadCatalog(path); err == nil {
		t.Fatal("malformed catalog must fail to load")
	}
}

func TestToolsCatalogPathEnvOverride(t *testing.T) {
	t.Setenv("AGENTY_TOOL_CATALOG", "/tmp/whatever/tool-catalog.json")
	if got := toolsCatalogPath(); got != "/tmp/whatever/tool-catalog.json" {
		t.Fatalf("env override must win, got %q", got)
	}
}

func TestToolsCatalogMerge(t *testing.T) {
	committed := &catalogDoc{Generated: "2026-12-01", Categories: map[string][]catalogEntry{
		"design":  {catalogEntryFor("a", 100), catalogEntryFor("b", 50)},
		"browser": {catalogEntryFor("c", 900)},
	}}
	overlay := &catalogDoc{Generated: "2026-12-11", Categories: map[string][]catalogEntry{
		"design": {catalogEntryFor("b", 77), catalogEntryFor("d", 5)}, // b replaced, d appended
	}}
	v := toolsCatalogBuild("/c.json", "/o.json", committed, overlay)

	// Categories: union, sorted.
	if strings.Join(v.Categories, ",") != "browser,design" {
		t.Fatalf("category order: %v", v.Categories)
	}
	// design: committed order first, same-id replaced in place, overlay-only appended.
	got := make([]string, 0)
	for _, e := range v.ByCat["design"] {
		got = append(got, e.ID)
	}
	if strings.Join(got, ",") != "a,b,d" {
		t.Fatalf("merge order: %v", got)
	}
	if v.ByCat["design"][1].Stars != 77 {
		t.Fatalf("overlay entry must replace the committed one, stars=%d", v.ByCat["design"][1].Stars)
	}
	// browser untouched, not marked overlay.
	if len(v.ByCat["browser"]) != 1 || v.ByCat["browser"][0].ID != "c" {
		t.Fatalf("committed-only category changed: %+v", v.ByCat["browser"])
	}
	if v.OverlayCats["browser"] || !v.OverlayCats["design"] {
		t.Fatalf("overlay marks wrong: %v", v.OverlayCats)
	}
}

func TestToolsCatalogMergeOverlayOnly(t *testing.T) {
	overlay := &catalogDoc{Generated: "2026-12-11", Categories: map[string][]catalogEntry{
		"design": {catalogEntryFor("z", 1)},
	}}
	v := toolsCatalogBuild("", "/o.json", nil, overlay)
	if strings.Join(v.Categories, ",") != "design" || len(v.ByCat["design"]) != 1 {
		t.Fatalf("overlay-only view wrong: %+v", v)
	}
}

func TestToolsCatalogLines(t *testing.T) {
	lic := "MIT"
	committed := &catalogDoc{Generated: "2026-12-01", Categories: map[string][]catalogEntry{
		"design": {{ID: "a", Repo: "https://github.com/x/a", Stars: 100, MCPServer: "a",
			Summary: "sum", License: &lic, Verified: "2026-12-01"}},
	}}
	v := toolsCatalogBuild("/c.json", "/o.json", committed, nil)
	lines := strings.Join(toolsCatalogLines(v, ""), "\n")
	for _, want := range []string{
		"tool catalog: /c.json (generated 2026-12-01)",
		"categories: design",
		"design (1 entries):",
		"  a  stars=100  license=MIT  verified=2026-12-01  mcp-server=a",
		"    https://github.com/x/a — sum",
	} {
		if !strings.Contains(lines, want) {
			t.Fatalf("render missing %q:\n%s", want, lines)
		}
	}
	// An empty license string renders as "unknown" (null → no license detected).
	empty := ""
	v2 := toolsCatalogBuild("/c.json", "", &catalogDoc{Categories: map[string][]catalogEntry{
		"design": {{ID: "b", Repo: "r", License: &empty, Verified: "2026-12-11"}},
	}}, nil)
	if line := strings.Join(toolsCatalogLines(v2, ""), "\n"); !strings.Contains(line, "license=unknown") {
		t.Fatalf("empty license must render unknown:\n%s", line)
	}
	// Category filter narrows the blocks.
	v3 := toolsCatalogBuild("/c.json", "/o.json", &catalogDoc{Categories: map[string][]catalogEntry{
		"design":  {catalogEntryFor("a", 1)},
		"browser": {catalogEntryFor("c", 2)},
	}}, nil)
	filtered := strings.Join(toolsCatalogLines(v3, "browser"), "\n")
	if strings.Contains(filtered, "design") || !strings.Contains(filtered, "  c  stars=2") {
		t.Fatalf("category filter wrong:\n%s", filtered)
	}
}
