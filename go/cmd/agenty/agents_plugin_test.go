package main

// LOCA-70 — unit tests for the PLUGIN contract surface (docs/PLAN-plugin-agents.md
// §5): the user-plugin tree's merge semantics, the shipped worked example
// (agents/_template/), and the documentation's field-for-field accuracy.
//
// Three pins, one per acceptance criterion:
//
//  1. AC1's mechanism half — a `_`-prefixed directory is a template/scratch
//     entry and is NEVER loaded (both trees): the shipped agents/_template/
//     example stays inert on every machine, and a half-filled template in a
//     user's plugin tree can never break registry loading. The plugin tree
//     itself (add + override, plugin wins) is pinned by
//     TestAgentsLoadRegistryMerge; the fixture-plugin end-to-end run is
//     tests/smoke.sh's LOCA-68 section.
//  2. The shipped template's meta.json must PARSE under the same schema the
//     loader enforces — the example doubles as the validation fixture, so it
//     can never rot into an invalid shape unnoticed.
//  3. AC3 — docs/AGENT-PLUGINS.md must mention every accepted contract key
//     (meta.json keys, launch-flag roles, env-roles keys, caps keys, the two
//     path placeholders): a key added to the loader without a docs entry
//     turns this test red, so docs and code cannot drift.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAgentsLoadRegistrySkipsUnderscoreDirs pins the `_`-prefix rule: a
// directory whose name starts with "_" is skipped before its meta.json is
// even read — so a valid template never loads, and an INVALID half-filled
// template never errors.
func TestAgentsLoadRegistrySkipsUnderscoreDirs(t *testing.T) {
	shipped := t.TempDir()
	writeAdapters(t, shipped, "claude-code")
	// the shipped worked example: VALID meta under a `_` name — must not load
	writeMetaJSON(t, filepath.Join(shipped, "_template"), baseAgentMeta("my-agent"))
	plugin := t.TempDir()
	writeAdapters(t, plugin, "myagent")
	// a half-filled template in the plugin tree: MALFORMED meta under a `_`
	// name — skipping happens before reading, so loading must stay clean
	if err := os.MkdirAll(filepath.Join(plugin, "_draft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "_draft", "meta.json"), []byte(`{"id":`), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := agentsLoadRegistry(shipped, plugin)
	if err != nil {
		t.Fatalf("a `_`-prefixed template must never break loading: %v", err)
	}
	if _, ok := reg.byID["my-agent"]; ok {
		t.Errorf("the shipped _template must not load as an adapter: %+v", reg.byID["my-agent"])
	}
	if a := reg.byID["myagent"]; a.Source != "plugin" {
		t.Errorf("real plugin ids still load (plugin wins the id): %+v", reg.byID)
	}
	if got := strings.Join(reg.ids, ","); got != "claude-code,myagent" {
		t.Errorf("ids: got %q, want the two real adapters only", got)
	}
}

// TestAgentsTemplateMetaValid pins the shipped example to the schema: the
// template is the fixture the plugin smoke checks load into a test HOME, so
// its meta.json must be schema-valid as shipped (fill-in values included).
func TestAgentsTemplateMetaValid(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "agents", "_template", "meta.json"))
	if err != nil {
		t.Fatalf("reading agents/_template/meta.json: %v", err)
	}
	a, err := agentsParseMeta(raw, "agents/_template/meta.json")
	if err != nil {
		t.Fatalf("the shipped template's meta.json must parse: %v", err)
	}
	if a.ID == "" || a.DisplayName == "" || a.Binary == "" {
		t.Errorf("the template must carry the required keys non-empty: %+v", a)
	}
}

// TestAgentsPluginDocFields is AC3's drift guard: the plugin doc must carry
// every accepted contract key, so a loader change without a docs change (or
// vice versa) fails here instead of surprising an operator.
func TestAgentsPluginDocFields(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "AGENT-PLUGINS.md"))
	if err != nil {
		t.Fatalf("reading docs/AGENT-PLUGINS.md: %v", err)
	}
	doc := string(raw)

	var missing []string
	add := func(what, s string) {
		if !strings.Contains(doc, s) {
			missing = append(missing, what+" "+s)
		}
	}
	for _, k := range agentMetaKeyList() {
		add("meta key", k)
	}
	for _, role := range agentLaunchFlagKeys {
		add("launch-flag role", role)
	}
	for _, k := range agentEnvRoleKeys {
		add("env-roles key", k)
	}
	for _, k := range agentCapKeys {
		add("caps key", k)
	}
	for _, ph := range []string{"{{HOME}}", "{{PROJECT_ESC}}"} {
		add("placeholder", ph)
	}
	add("plugin path", ".config/agenty/agents")
	if len(missing) > 0 {
		t.Errorf("docs/AGENT-PLUGINS.md must match the shipped contract field for field — missing: %s",
			strings.Join(missing, "; "))
	}
}
