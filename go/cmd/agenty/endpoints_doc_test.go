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
	if len(missing) > 0 {
		t.Errorf("docs/LLM-ENDPOINTS.md must match the shipped schema field for field — missing: %s",
			strings.Join(missing, "; "))
	}
}
