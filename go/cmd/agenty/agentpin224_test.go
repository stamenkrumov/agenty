package main

// LOCA-224 — the agent pin on the remaining decision surfaces, unit level.
//
// The incident (2026-12-22, twice): the selection moved to opencode/pi —
// adapters that declare NO MCP-server registration file — and the tools gate
// resolved the required category against that file, found "paca: missing"
// forever, and refused EVERY new spawn fleet-wide until a human flipped the
// selection back. And per the operator's requirement a running session keeps
// the agent it was started with: its respawns and its observation surfaces
// must not re-resolve against whatever the selection points at now.
//
// These tests pin:
//   - toolsScan's fail-open verdict: an adapter declaring no registration
//     file makes the required-category check UNVERIFIABLE — never a refusal
//     (a refusal would mean the adapter can never spawn at all); the config's
//     own shape verdicts (unreadable / not configured / empty required list)
//     stand regardless of the registration source.
//   - the declared-file path is untouched: a registration file that lacks
//     the required tool still refuses exactly as LOCA-40 defined (s27's
//     oracle-mirrored verdict).
//   - resolveAgentOverride: the AGENTY_AGENT lineage override the wrapper
//     honors on a respawn — a known id resolves, an unknown one reports the
//     reason (the caller dies naming it; the watcher only ever passes an id
//     it resolved itself).
//   - markerPin: the raw pin a project's marker carries ("" when absent or
//     unpinned) — the lineage-inheritance input.
//   - toolsScanFor: the per-project gate resolution — a project whose marker
//     pins a DIFFERENT adapter is gated against that adapter's registration
//     source, while an unpinned project keeps the selection's scan exactly.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeToolsConf seeds a tools.json with the required category present.
func writeToolsConf(t *testing.T, confDir string) {
	t.Helper()
	doc := map[string]any{
		"categories": map[string]any{
			toolsRequiredCategory: []string{"paca"},
			"design":              []string{"doop"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "tools.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestToolsScanNoRegistrationFileFailsOpen(t *testing.T) {
	// THE incident shape: opencode/pi declare no mcp-servers-file, so the
	// gate's registration source is "" — every tool reads missing, the
	// required category can never resolve, and pre-fix that refused every
	// spawn fleet-wide. Post-fix: unverifiable, never refused.
	conf := t.TempDir()
	writeToolsConf(t, conf)
	res := toolsScan("", conf)
	if !res.Active {
		t.Fatalf("an existing tools.json must stay active")
	}
	if res.Unverifiable != true {
		t.Errorf("no registration source must mark the scan unverifiable: %+v", res)
	}
	if res.Refusal != "" {
		t.Errorf("an adapter declaring no registration file must NOT be refused, got: %q", res.Refusal)
	}
	if res.Unreadable || res.NotConfigured {
		t.Errorf("the config's shape verdicts must stand clean here: %+v", res)
	}
}

func TestToolsScanDeclaredRegistrationFileUnchanged(t *testing.T) {
	// The regression guard: a DECLARED registration file that lacks the
	// required tool still refuses exactly as LOCA-40/s27 defined — fail-open
	// is scoped to "declares no file", never to "file lacks the tool".
	conf := t.TempDir()
	writeToolsConf(t, conf)
	reg := filepath.Join(t.TempDir(), "claude.json")
	if err := os.WriteFile(reg, []byte(`{"mcpServers":{"doop":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res := toolsScan(reg, conf)
	if res.Unverifiable {
		t.Errorf("a declared registration source is verifiable: %+v", res)
	}
	if res.Refusal == "" {
		t.Fatalf("a missing required tool in a declared file must still refuse: %+v", res)
	}
	// And the resolved case stays clean.
	reg2 := filepath.Join(t.TempDir(), "claude.json")
	if err := os.WriteFile(reg2, []byte(`{"mcpServers":{"paca":{},"doop":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := toolsScan(reg2, conf); res.Refusal != "" || res.Unverifiable {
		t.Errorf("a resolving registration must stay clean: %+v", res)
	}
}

func TestToolsScanShapeVerdictsStandWithoutRegistrationFile(t *testing.T) {
	// The config's own verdicts are agent-independent — fail-open must not
	// soften them: not-configured and an empty required list still refuse
	// (or flag) with no registration source.
	conf := t.TempDir()
	// categories absent → not configured (the required category cannot even
	// be located — a config error, not a registration verdict).
	if err := os.WriteFile(filepath.Join(conf, "tools.json"), []byte(`{"other":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := toolsScan("", conf); !res.NotConfigured || res.Refusal == "" {
		t.Errorf("categories absent must stay not-configured: %+v", res)
	}
	// required category present but EMPTY → refusal (the operator configured
	// nothing to resolve — agent-independent).
	conf2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(conf2, "tools.json"),
		[]byte(`{"categories":{"project-management":[],"design":["doop"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := toolsScan("", conf2); res.Refusal == "" || res.Unverifiable {
		t.Errorf("an empty required list must still refuse: %+v", res)
	}
}

func TestResolveAgentOverride(t *testing.T) {
	conf := t.TempDir()
	writeMetaJSON(t, filepath.Join(conf, "agents", "alpha"), map[string]any{
		"id":           "alpha",
		"display-name": "Alpha",
		"binary":       "alphab",
	})
	writeMetaJSON(t, filepath.Join(conf, "agents", "beta"), baseAgentMeta("beta"))
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	t.Setenv("AGENTY_AGENTS_DIR", t.TempDir()) // shipped tree: empty
	t.Setenv("HOME", t.TempDir())

	a, known, reason := resolveAgentOverride("alpha")
	if !known || a == nil || a.ID != "alpha" {
		t.Errorf("a known id must resolve: known=%v a=%+v", known, a)
	}
	if reason != "" {
		t.Errorf("a known id carries no reason: %q", reason)
	}
	a, known, reason = resolveAgentOverride("nope")
	if known || a != nil {
		t.Errorf("an unknown id must not resolve: known=%v a=%+v", known, a)
	}
	if reason == "" {
		t.Errorf("an unknown id must carry a reason naming it (the caller dies with it): %q", reason)
	}
}

func TestMarkerPinReadsAgentLine(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &watcher{}

	if got := w.markerPin(proj); got != "" {
		t.Errorf("a project without a marker must pin nothing: %q", got)
	}
	body := "session=ag-x-1\nproject=" + proj + "\nmodel=m\nmode=headless\nmcp=1\nagent=alpha\nstarted=2026-12-22 19:00:00\n"
	if err := os.WriteFile(filepath.Join(proj, ".agenty-session"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := w.markerPin(proj); got != "alpha" {
		t.Errorf("the marker's pin must read back verbatim: %q", got)
	}
	// A legacy marker (no pin) pins nothing — the lineage falls back to the
	// selection, today's behavior exactly.
	legacy := "session=ag-x-1\nproject=" + proj + "\nstarted=2026-12-22 19:00:00\n"
	if err := os.WriteFile(filepath.Join(proj, ".agenty-session"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := w.markerPin(proj); got != "" {
		t.Errorf("an unpinned marker must pin nothing: %q", got)
	}
}

func TestToolsScanForPerProjectGate(t *testing.T) {
	// The mixed shape: the SELECTION (alpha) declares a registration file
	// that lacks paca → the selection's scan refuses; a project whose marker
	// pins beta (no registration file) is unverifiable → fail-open. The gate
	// must resolve against the project's OWN agent, and an unpinned project
	// must keep the selection's scan byte-for-byte.
	home := t.TempDir()
	t.Setenv("HOME", home)
	conf := t.TempDir()
	writeToolsConf(t, conf)
	// alpha: declares a registration file WITHOUT paca → refusal.
	alphaReg := filepath.Join(home, ".alpha-mcp.json")
	if err := os.WriteFile(alphaReg, []byte(`{"mcpServers":{"doop":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeMetaJSON(t, filepath.Join(conf, "agents", "alpha"), map[string]any{
		"id":               "alpha",
		"display-name":     "Alpha",
		"binary":           "alphab",
		"mcp-servers-file": "{{HOME}}/.alpha-mcp.json",
		"proc-pattern":     "(?m)(^|[^A-Za-z0-9_])python3\\(",
	})
	// beta: declares NO registration file → unverifiable.
	writeMetaJSON(t, filepath.Join(conf, "agents", "beta"), baseAgentMeta("beta"))
	// The selection is alpha.
	agentsJSON := `{"candidates":["alpha","beta"],"selected":"alpha"}`
	if err := os.WriteFile(filepath.Join(conf, "agents.json"), []byte(agentsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	t.Setenv("AGENTY_AGENTS_DIR", t.TempDir())
	refreshAgent()

	w := &watcher{cfg: cfg{PromptDir: conf}}
	w.tools = toolsScan(agentMcpServersFile(currentAgent()), conf)
	if w.tools.Refusal == "" {
		t.Fatalf("the fixture must start refused (alpha's file lacks paca): %+v", w.tools)
	}

	// An unpinned project: the selection's scan, exactly.
	free := filepath.Join(t.TempDir(), "free")
	if err := os.MkdirAll(free, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := w.toolsScanFor(free); got.Refusal != w.tools.Refusal || got.Unverifiable {
		t.Errorf("an unpinned project must keep the selection's scan: %+v", got)
	}

	// A project pinned to beta: unverifiable → fail-open, NOT the refusal.
	pinned := filepath.Join(t.TempDir(), "pinned")
	if err := os.MkdirAll(pinned, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "session=ag-y-1\nproject=" + pinned + "\nagent=beta\nstarted=2026-12-22 19:00:00\n"
	if err := os.WriteFile(filepath.Join(pinned, ".agenty-session"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := w.toolsScanFor(pinned)
	if got.Unverifiable != true || got.Refusal != "" {
		t.Errorf("a project pinned to a no-registration adapter must fail open: %+v", got)
	}
	// The memo makes the second call consistent (same pass, same verdict).
	if got2 := w.toolsScanFor(pinned); got2.Unverifiable != true || got2.Refusal != "" {
		t.Errorf("the memoized scan must stay consistent: %+v", got2)
	}
	// And the selection's own scan is untouched by the memo.
	if w.tools.Refusal == "" {
		t.Errorf("the selection scan must stay refused: %+v", w.tools)
	}
}
