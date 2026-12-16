package main

// LOCA-77 — the doc-matches-code drift guard for docs/LLM-ENDPOINTS.md
// (the LOCA-70 rule, TestAgentsPluginDocFields' precedent): the user-facing
// guide must carry every shipped schema key, every shipped flavor and the
// escape-hatch variables, so a schema change without a docs change (or vice
// versa) fails here instead of surprising an operator. The key lists come
// from the parser's own single-sourced vars (endpointTopKeys /
// endpointEntryKeys), not from a copy in this file.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentsEndpointsDocFields(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "LLM-ENDPOINTS.md"))
	if err != nil {
		t.Fatalf("reading docs/LLM-ENDPOINTS.md: %v", err)
	}
	doc := string(raw)

	var missing []string
	add := func(what, s string) {
		if !strings.Contains(doc, s) {
			missing = append(missing, what+" "+s)
		}
	}
	for _, k := range endpointEntryKeys {
		add("entry key", k)
	}
	for _, k := range endpointTopKeys {
		add("top-level key", k)
	}
	for f := range endpointFlavorProfiles {
		add("flavor", f)
	}
	// The escape hatch and the operator-facing surface the guide documents:
	// the override variables, the registry's home, and the CLI verbs.
	for _, s := range []string{
		"AGENTY_VLLM_URL", "AGENTY_MODEL",
		".config/agenty/endpoints.json",
		"endpoints list", "endpoints add", "endpoints select",
		"endpoints current", "endpoints check",
	} {
		add("operator token", s)
	}
	// LOCA-112 — the instance source rides the same guard: the mode's CLI
	// verb (the guide's verb block must document it), both accepted values
	// single-sourced from the parser's constants, the section the guide must
	// carry, and the honesty anchors PLAN-cloud-llm-toggle §5 names —
	// nothing stored or copied, no faked facts, the catalog never rewritten
	// by a switch, the override above the mode. A guide that drops any of
	// them fails here instead of surprising an operator.
	for _, s := range []string{
		"endpoints instance",
		"## Instance source",
		"Nothing of the subscription is stored or copied",
		"No faked facts",
		"never rewrites the catalog",
		"The override stays above everything",
	} {
		add("instance token", s)
	}
	add("instance value", instanceEndpoint)
	add("instance value", instanceHarness)
	if len(missing) > 0 {
		t.Errorf("docs/LLM-ENDPOINTS.md must match the shipped schema field for field — missing: %s",
			strings.Join(missing, "; "))
	}
}
