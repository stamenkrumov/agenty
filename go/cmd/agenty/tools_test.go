package main

// LOCA-40 unit tests for the pluggable-tools resolver. The resolver lands
// twice (this file's Go implementation + the bash oracle in watch.sh) and the
// refusal strings below are the parity contract: tests/go-status-parity.sh
// fixture J and tests/watcher.sh s27–s29 pin the same strings end-to-end,
// tests/smoke.sh pins the CLI surface. If you change a string here, change
// it there too — the harnesses fail loudly otherwise.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// toolsTestHome → a throwaway HOME with ~/.config/agenty created.
func toolsTestHome(t *testing.T) (home, confDir string) {
	t.Helper()
	home = t.TempDir()
	confDir = filepath.Join(home, ".config", "agenty")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return home, confDir
}

func toolsWriteConf(t *testing.T, confDir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(confDir, "tools.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// toolsRegPath is the fixture's MCP-registration file path — the
// claude-code default location. LOCA-80 moved the tools scan/probe/render
// from a hardcoded claude.json to the resolved adapter's declared file, so
// the fixtures now pass the path explicitly.
func toolsRegPath(home string) string { return filepath.Join(home, ".claude.json") }

func toolsWriteClaude(t *testing.T, home, body string) {
	t.Helper()
	if err := os.WriteFile(toolsRegPath(home), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestToolsScanInactive(t *testing.T) {
	home, confDir := toolsTestHome(t)
	// No tools.json at all → the feature is INACTIVE: no refusal, no
	// categories. This is the backward-compat guarantee — every install
	// that never opted in behaves exactly as before LOCA-40.
	res := toolsScan(toolsRegPath(home), confDir)
	if res.Active {
		t.Fatal("missing tools.json must read as inactive")
	}
	if res.Refusal != "" {
		t.Fatalf("inactive must not refuse, got %q", res.Refusal)
	}
	if len(res.Categories) != 0 {
		t.Fatalf("inactive must carry no categories, got %d", len(res.Categories))
	}
}

func TestToolsScanRefusalMissingServer(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir,
		`{"categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}`)
	// No ~/.claude.json at all → nothing is available.
	res := toolsScan(toolsRegPath(home), confDir)
	if !res.Active {
		t.Fatal("present tools.json must read as active")
	}
	want := "required category 'project-management' unresolved (paca: missing) — new sessions refused"
	if res.Refusal != want {
		t.Fatalf("refusal mismatch:\n got %q\nwant %q", res.Refusal, want)
	}
	var pm *categoryResolution
	for i := range res.Categories {
		if res.Categories[i].Name == "project-management" {
			pm = &res.Categories[i]
		}
	}
	if pm == nil {
		t.Fatal("project-management missing from the resolution list")
	}
	if !pm.Required {
		t.Fatal("project-management must carry the required mark")
	}
	if pm.Resolved != "" {
		t.Fatalf("unresolved category must resolve to nothing, got %q", pm.Resolved)
	}
	if !reflect.DeepEqual(pm.Statuses, []string{"missing"}) {
		t.Fatalf("statuses = %v, want [missing]", pm.Statuses)
	}
}

func TestToolsScanResolved(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir,
		`{"categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}`)
	toolsWriteClaude(t, home, `{"mcpServers":{"paca":{},"doop":{}}}`)
	res := toolsScan(toolsRegPath(home), confDir)
	if res.Refusal != "" {
		t.Fatalf("resolved config must not refuse, got %q", res.Refusal)
	}
	got := map[string]string{}
	for _, c := range res.Categories {
		got[c.Name] = c.Resolved
	}
	if got["project-management"] != "paca" || got["design"] != "doop" || got["browser"] != "" {
		t.Fatalf("resolutions = %v", got)
	}
	// Sorted by name — the CLI renders in this order.
	names := []string{}
	for _, c := range res.Categories {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"browser", "design", "project-management"}) {
		t.Fatalf("category order = %v, want alphabetical", names)
	}
}

func TestToolsScanFallback(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir,
		`{"categories":{"project-management":["paca"],"design":["doop","playwright"]}}`)
	// doop NOT registered, playwright is → the fallback chain picks playwright.
	toolsWriteClaude(t, home, `{"mcpServers":{"paca":{},"playwright":{}}}`)
	res := toolsScan(toolsRegPath(home), confDir)
	if res.Refusal != "" {
		t.Fatalf("fallback must resolve the required category, got refusal %q", res.Refusal)
	}
	for _, c := range res.Categories {
		if c.Name == "design" {
			if c.Resolved != "playwright" {
				t.Fatalf("design resolved %q, want playwright", c.Resolved)
			}
			if !reflect.DeepEqual(c.Statuses, []string{"missing", "ok"}) {
				t.Fatalf("design statuses = %v, want [missing ok]", c.Statuses)
			}
			return
		}
	}
	t.Fatal("design category missing")
}

func TestToolsScanUnreadable(t *testing.T) {
	cases := map[string]string{
		"broken json":       `{"categories": {`,
		"categories null":   `{"categories":null}`,
		"categories string": `{"categories":"paca"}`,
		"categories array":  `{"categories":["paca"]}`,
		"pm not array":      `{"categories":{"project-management":"paca"}}`,
		"pm non-string elt": `{"categories":{"project-management":[1]}}`,
		// null is where Go's decoder is laxer than jq (nil slice / "" without
		// error) — toolsParseCategories rejects both explicitly, verdict-for-
		// verdict with the oracle's jq type checks.
		"cat null value":  `{"categories":{"x":null,"project-management":["paca"]}}`,
		"pm null element": `{"categories":{"project-management":["paca",null]}}`,
		"top-level null":  `null`,
		"top-level array": `[1,2]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			home, confDir := toolsTestHome(t)
			toolsWriteConf(t, confDir, body)
			toolsWriteClaude(t, home, `{"mcpServers":{"paca":{}}}`)
			res := toolsScan(toolsRegPath(home), confDir)
			if !res.Active || !res.Unreadable {
				t.Fatalf("%s: expected active+unreadable, got %+v", name, res)
			}
			want := "tools config unreadable — new sessions refused"
			if res.Refusal != want {
				t.Fatalf("%s: refusal = %q, want %q", name, res.Refusal, want)
			}
		})
	}
}

func TestToolsScanNotConfigured(t *testing.T) {
	for _, body := range []string{`{}`, `{"categories":{}}`, `{"$schema-note":"x"}`} {
		home, confDir := toolsTestHome(t)
		toolsWriteConf(t, confDir, body)
		res := toolsScan(toolsRegPath(home), confDir)
		if !res.Active || !res.NotConfigured {
			t.Fatalf("%s: expected active+not-configured, got %+v", body, res)
		}
		want := "required category 'project-management' not configured — new sessions refused"
		if res.Refusal != want {
			t.Fatalf("%s: refusal = %q, want %q", body, res.Refusal, want)
		}
	}
}

func TestToolsScanEmptyRequiredList(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir, `{"categories":{"project-management":[],"design":["doop"]}}`)
	toolsWriteClaude(t, home, `{"mcpServers":{"doop":{}}}`)
	res := toolsScan(toolsRegPath(home), confDir)
	want := "required category 'project-management' unresolved (empty list) — new sessions refused"
	if res.Refusal != want {
		t.Fatalf("refusal = %q, want %q", res.Refusal, want)
	}
}

func TestToolsScanUnknownID(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir, `{"categories":{"project-management":["zzz"]}}`)
	res := toolsScan(toolsRegPath(home), confDir)
	want := "required category 'project-management' unresolved (zzz: unknown id) — new sessions refused"
	if res.Refusal != want {
		t.Fatalf("refusal = %q, want %q", res.Refusal, want)
	}
}

func TestToolsScanOptionalUnresolvedDoesNotRefuse(t *testing.T) {
	home, confDir := toolsTestHome(t)
	toolsWriteConf(t, confDir,
		`{"categories":{"project-management":["paca"],"design":["nope"]}}`)
	toolsWriteClaude(t, home, `{"mcpServers":{"paca":{}}}`)
	res := toolsScan(toolsRegPath(home), confDir)
	if res.Refusal != "" {
		t.Fatalf("an unresolved OPTIONAL category must not refuse, got %q", res.Refusal)
	}
	for _, c := range res.Categories {
		if c.Name == "design" && !reflect.DeepEqual(c.Statuses, []string{"unknown id"}) {
			t.Fatalf("design statuses = %v, want [unknown id]", c.Statuses)
		}
	}
}

func TestToolsServers(t *testing.T) {
	home := t.TempDir()
	// missing file → empty set (everything "missing")
	if got := toolsServers(toolsRegPath(home)); len(got) != 0 {
		t.Fatalf("missing registration file must give an empty server set, got %v", got)
	}
	p := toolsRegPath(home)
	os.WriteFile(p, []byte(`{"mcpServers":{"paca":{},"doop":{"url":"x"}}}`), 0o644)
	got := toolsServers(p)
	if !got["paca"] || !got["doop"] || got["playwright"] {
		t.Fatalf("server set = %v", got)
	}
	// broken file → empty set (never a hard error: availability degrades to missing)
	os.WriteFile(p, []byte(`{oops`), 0o644)
	if got := toolsServers(p); len(got) != 0 {
		t.Fatalf("broken registration file must give an empty server set, got %v", got)
	}
	// no mcpServers key → empty set
	os.WriteFile(p, []byte(`{"projects":{}}`), 0o644)
	if got := toolsServers(p); len(got) != 0 {
		t.Fatalf("registration file without mcpServers must give an empty server set, got %v", got)
	}
}

func TestToolsSetRejectsUnknownID(t *testing.T) {
	_, confDir := toolsTestHome(t)
	err := toolsSet(filepath.Join(confDir, "tools.json"), "design", []string{"zzz"}, false)
	if err == nil || !strings.Contains(err.Error(), "unknown tool id") {
		t.Fatalf("expected an unknown-id error, got %v", err)
	}
}

func TestToolsSetRefusesEmptyRequired(t *testing.T) {
	_, confDir := toolsTestHome(t)
	conf := filepath.Join(confDir, "tools.json")
	toolsWriteConf(t, confDir, `{"categories":{"project-management":["paca"]}}`)
	err := toolsSet(conf, "project-management", nil, false)
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected a --force refusal, got %v", err)
	}
	// --force goes through, with the category emptied.
	if err := toolsSet(conf, "project-management", nil, true); err != nil {
		t.Fatalf("--force set failed: %v", err)
	}
	var doc struct {
		Categories map[string][]string `json:"categories"`
	}
	raw, _ := os.ReadFile(conf)
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("written config is not valid JSON: %s", raw)
	}
	if len(doc.Categories["project-management"]) != 0 {
		t.Fatalf("project-management = %v, want []", doc.Categories["project-management"])
	}
}

func TestToolsSetPreservesTheRest(t *testing.T) {
	_, confDir := toolsTestHome(t)
	conf := filepath.Join(confDir, "tools.json")
	toolsWriteConf(t, confDir,
		`{"$schema-note":"order = priority; first available tool wins","categories":{"project-management":["paca"],"design":["doop"],"browser":[]}}`)
	if err := toolsSet(conf, "design", []string{"doop", "playwright"}, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(conf)
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("written config is not valid JSON: %s", raw)
	}
	if _, ok := doc["$schema-note"]; !ok {
		t.Fatal("set dropped the $schema-note")
	}
	var cats map[string][]string
	json.Unmarshal(doc["categories"], &cats)
	if !reflect.DeepEqual(cats["design"], []string{"doop", "playwright"}) {
		t.Fatalf("design = %v", cats["design"])
	}
	if !reflect.DeepEqual(cats["project-management"], []string{"paca"}) {
		t.Fatalf("project-management = %v, want the untouched [paca]", cats["project-management"])
	}
	if _, ok := cats["browser"]; !ok {
		t.Fatal("browser category dropped")
	}
}

func TestToolsSetSeedsWhenMissing(t *testing.T) {
	_, confDir := toolsTestHome(t)
	conf := filepath.Join(confDir, "tools.json")
	// No config yet → set seeds the shipped defaults, then applies the change.
	if err := toolsSet(conf, "design", []string{"playwright"}, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(conf)
	var cats map[string][]string
	var doc struct {
		Categories map[string][]string `json:"categories"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("not valid JSON: %s", raw)
	}
	cats = doc.Categories
	if !reflect.DeepEqual(cats["design"], []string{"playwright"}) {
		t.Fatalf("design = %v, want [playwright]", cats["design"])
	}
	if !reflect.DeepEqual(cats["project-management"], []string{"paca"}) {
		t.Fatalf("seeded project-management = %v, want [paca]", cats["project-management"])
	}
}
