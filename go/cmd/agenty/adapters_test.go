package main

// LOCA-41 unit tests for the adapters registry and the prompt renderer.
// The BASH ORACLE parity (byte-identical render + warning strings) is pinned
// by fixture K of tests/go-status-parity.sh; these tests pin the Go side's
// contract: resolution verdicts, the two placeholder forms, the warning
// strings, the fast path and the shipped-data drift checks.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// repoRoot locates the repository root from this file's position
// (<root>/go/cmd/agenty/adapters_test.go).
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Join(filepath.Dir(thisFile), "..", "..", "..")
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// shippedAdapters points the loader at the repository's adapters tree.
func shippedAdapters(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "adapters")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("shipped adapters tree missing: %v", err)
	}
	t.Setenv("AGENTY_ADAPTERS_DIR", dir)
	return dir
}

// fixtureRegFile writes an MCP-registration file (the claude-code default
// location — LOCA-80 moved the tools paths from a hardcoded claude.json to
// the resolved adapter's file) registering the given MCP servers, and
// returns its path — what the scan/render/probe now take.
func fixtureRegFile(t *testing.T, servers ...string) string {
	t.Helper()
	home := t.TempDir()
	doc := `{"mcpServers":{`
	for i, s := range servers {
		if i > 0 {
			doc += ","
		}
		doc += `"` + s + `":{}`
	}
	doc += "}}"
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// fixtureConf writes a tools.json with the given categories JSON.
func fixtureConf(t *testing.T, categories string) string {
	t.Helper()
	conf := t.TempDir()
	raw := `{"categories":` + categories + `}`
	if err := os.WriteFile(filepath.Join(conf, "tools.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return conf
}

// rulesText returns the shipped adapter's rules the way the loader stores
// them (trailing newlines trimmed).
func rulesText(t *testing.T, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "adapters", id, "rules.md"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(b), "\n")
}

// The registry drift checks: the shipped constant fallback and the adapters
// tree must agree, and the seed categories must match the shipped defaults.

func TestServerRegistryMatchesAdapters(t *testing.T) {
	shippedAdapters(t)
	got := toolsServerRegistry()
	want := map[string]string{"doop": "doop", "paca": "paca", "playwright": "playwright"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registry = %v, want %v", got, want)
	}
	ids := toolsKnownIDs()
	if !reflect.DeepEqual(ids, []string{"doop", "paca", "playwright"}) {
		t.Fatalf("known ids = %v", ids)
	}
}

func TestDefaultCategoriesMatchSeed(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "config", "tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Categories map[string][]string `json:"categories"`
	}
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(top.Categories, toolsDefaultCategories()) {
		t.Fatalf("seed categories %v != shipped defaults %v", top.Categories, toolsDefaultCategories())
	}
}

// Fast path: text without a placeholder is returned byte-identically, with
// the trailing-newline state preserved exactly.

func TestRenderFastPathIdentity(t *testing.T) {
	shippedAdapters(t)
	for _, in := range []string{"", "\n", "abc", "abc\n", "abc\n\n", "abc\n \n", "no {{TOOLSS. here"} {
		got, warn := toolsRenderPrompt(in, fixtureRegFile(t), fixtureConf(t, `{"design":["doop"]}`))
		if got != in || warn != "" {
			t.Fatalf("fast path %q → %q (warn %q)", in, got, warn)
		}
	}
}

// Block form: resolved → whole line replaced by rules.md; whitespace around
// the placeholder is irrelevant.

func TestRenderBlockResolved(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t, "doop")
	conf := fixtureConf(t, `{"design":["doop"]}`)
	in := "A\n  {{TOOLS.design}}\t\nB\n"
	got, warn := toolsRenderPrompt(in, reg, conf)
	want := "A\n" + rulesText(t, "doop") + "\nB\n"
	if got != want {
		t.Fatalf("block render mismatch:\ngot  %q\nwant %q", got, want)
	}
	if warn != "" {
		t.Fatalf("unexpected warning %q", warn)
	}
}

// Block form: unresolved OPTIONAL category → line omitted, silent.

func TestRenderBlockOmittedSilent(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t) // no servers registered
	conf := fixtureConf(t, `{"design":["doop"]}`)
	got, warn := toolsRenderPrompt("A\n{{TOOLS.design}}\nB\n", reg, conf)
	if got != "A\nB\n" {
		t.Fatalf("got %q, want %q", got, "A\nB\n")
	}
	if warn != "" {
		t.Fatalf("optional omission must be silent, got %q", warn)
	}
}

// Inline form: "5. {{TOOLS.project-management}}" keeps its numbering.

func TestRenderInlineForm(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t, "paca")
	conf := fixtureConf(t, `{"project-management":["paca"]}`)
	got, warn := toolsRenderPrompt("5. {{TOOLS.project-management}} tail\n", reg, conf)
	want := "5. " + rulesText(t, "paca") + " tail\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if warn != "" {
		t.Fatalf("unexpected warning %q", warn)
	}
}

// Inline form: unresolved category removes just the substring.

func TestRenderInlineUnresolved(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t)
	conf := fixtureConf(t, `{"project-management":["paca"]}`)
	got, warn := toolsRenderPrompt("5. {{TOOLS.project-management}} tail\n", reg, conf)
	if got != "5.  tail\n" {
		t.Fatalf("got %q, want %q", got, "5.  tail\n")
	}
	// Required category unresolved → the W3 warning (parity string).
	if warn != toolsWarnRequired("project-management") {
		t.Fatalf("warn = %q, want %q", warn, toolsWarnRequired("project-management"))
	}
}

// Missing adapters tree → every block omitted with the W1 warning, inline
// substrings removed, each warning logged once.

func TestRenderNoAdaptersWarns(t *testing.T) {
	t.Setenv("AGENTY_ADAPTERS_DIR", filepath.Join(t.TempDir(), "does-not-exist"))
	reg := fixtureRegFile(t, "doop", "paca")
	conf := fixtureConf(t, `{"design":["doop"],"project-management":["paca"]}`)
	got, warn := toolsRenderPrompt("A\n{{TOOLS.design}}\n5. {{TOOLS.project-management}} tail\n", reg, conf)
	if got != "A\n5.  tail\n" {
		t.Fatalf("got %q", got)
	}
	if warn != toolsWarnNoAdapters {
		t.Fatalf("warn = %q, want %q", warn, toolsWarnNoAdapters)
	}
}

// Malformed tools.json → shipped defaults + the W4 warning (defensive path;
// the refusal gate wins first at spawn time).

func TestRenderMalformedConfigWarns(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t, "doop")
	conf := t.TempDir()
	if err := os.WriteFile(filepath.Join(conf, "tools.json"), []byte(`{"categories": "nope"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, warn := toolsRenderPrompt("A\n{{TOOLS.design}}\n", reg, conf)
	// Defaults carry design:[doop] and doop is registered → the block renders.
	if got != "A\n"+rulesText(t, "doop")+"\n" {
		t.Fatalf("got %q", got)
	}
	if warn != toolsWarnMalformed {
		t.Fatalf("warn = %q, want %q", warn, toolsWarnMalformed)
	}
}

// Resolved tool without rules.md → block omitted + the W2 warning naming the id.

func TestRenderNoRulesWarns(t *testing.T) {
	ad := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ad, "doop"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"id":"doop","category":"design","mcp-server":"doop","required":false}`
	if err := os.WriteFile(filepath.Join(ad, "doop", "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTY_ADAPTERS_DIR", ad)
	reg := fixtureRegFile(t, "doop")
	conf := fixtureConf(t, `{"design":["doop"]}`)
	got, warn := toolsRenderPrompt("A\n{{TOOLS.design}}\nB\n", reg, conf)
	if got != "A\nB\n" {
		t.Fatalf("got %q", got)
	}
	if warn != toolsWarnNoRules("doop") {
		t.Fatalf("warn = %q, want %q", warn, toolsWarnNoRules("doop"))
	}
}

// Malformed placeholder occurrences stay literal (invalid category chars,
// missing closing braces, empty category).

func TestRenderMalformedPlaceholdersLiteral(t *testing.T) {
	shippedAdapters(t)
	reg := fixtureRegFile(t, "doop")
	conf := fixtureConf(t, `{"design":["doop"]}`)
	in := "{{TOOLS.FOO}}|{{TOOLS.design|{{TOOLS.}}|x {{TOOLS.design}}\n"
	got, warn := toolsRenderPrompt(in, reg, conf)
	want := "{{TOOLS.FOO}}|{{TOOLS.design|{{TOOLS.}}|x " + rulesText(t, "doop") + "\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if warn != "" {
		t.Fatalf("unexpected warning %q", warn)
	}
}
