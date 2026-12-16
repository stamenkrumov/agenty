package main

// LOCA-75 — endpoints CLI unit tests (docs/PLAN-llm-api.md §4).
//
// Every test is named TestAgentsEndpointsCli* so the gate's -run 'TestAgents'
// filter (and the endpoints block's -run 'TestAgentsEndpoints') picks them up.
// The seams are stubbed throughout — getenv is a map, the probe never opens a
// socket — so the whole file is hermetic (the live-probe behaviour of `add`
// and `check` is proven in tests/smoke.sh's endpoints CLI section against a
// stub engine server).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cliFixtureRegistry writes a valid two-endpoint registry (a selected, b a
// candidate) and returns the config dir. Both flavors are probe-path flavors;
// liveness is decided by the caller's stub probe, never by this file.
func cliFixtureRegistry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := `{
  "$schema-note": "fixture — LOCA-75 CLI unit test",
  "candidates": ["a", "b"],
  "selected": "a",
  "endpoints": {
    "a": {
      "name": "Alpha",
      "flavor": "openai",
      "base_url": "http://127.0.0.1:1",
      "api_key_env": "",
      "model": ""
    },
    "b": {
      "name": "Beta",
      "flavor": "vllm",
      "base_url": "http://127.0.0.1:2",
      "api_key_env": "CLI_FIXTURE_KEY",
      "model": "pin-me"
    }
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, "endpoints.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func cliReadRegistry(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("written registry is not valid JSON: %v", err)
	}
	return top
}

// TestAgentsEndpointsCliPinSelectionWrites — the pin-write path swaps ONLY
// "selected": candidates keep their order, the schema note and every other
// key survive (the agentsPinSelection contract, copied). The pin validates
// the id's FULL usability — the key gate and the probe, endpointsUsable's
// order — so the fixture's key env is set here (b names CLI_FIXTURE_KEY);
// the refusals test covers the key-less case.
func TestAgentsEndpointsCliPinSelectionWrites(t *testing.T) {
	dir := cliFixtureRegistry(t)
	path, err := endpointsPinSelection(dir, "b", false,
		endpointsFixtureEnv(map[string]string{"CLI_FIXTURE_KEY": "stub"}),
		endpointsProbeOnly(map[string]bool{"b": true}))
	if err != nil {
		t.Fatalf("pin of a reachable known id must succeed: %v", err)
	}
	if path != filepath.Join(dir, "endpoints.json") {
		t.Errorf("pin returned %q, want %q", path, filepath.Join(dir, "endpoints.json"))
	}
	top := cliReadRegistry(t, dir)
	var sel string
	if err := json.Unmarshal(top["selected"], &sel); err != nil || sel != "b" {
		t.Errorf("selected = %q (%v), want \"b\"", sel, err)
	}
	var cands []string
	if err := json.Unmarshal(top["candidates"], &cands); err != nil ||
		len(cands) != 2 || cands[0] != "a" || cands[1] != "b" {
		t.Errorf("candidates = %v (%v), want [a b] — order preserved", cands, err)
	}
	if _, ok := top["$schema-note"]; !ok {
		t.Error("$schema-note was dropped by the pin write")
	}
	if _, ok := top["endpoints"]; !ok {
		t.Error("endpoints map was dropped by the pin write")
	}
}

// TestAgentsEndpointsCliPinSelectionRefusals — unknown id, unreachable id,
// key-less id and a missing file are all refusals naming the reason; the
// file is never touched by a refusal. allowCreate=true (the wizard's shape,
// LOCA-76) seeds a fresh file instead of refusing.
func TestAgentsEndpointsCliPinSelectionRefusals(t *testing.T) {
	dir := cliFixtureRegistry(t)
	before, _ := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	noKey := endpointsFixtureEnv(nil)
	dead := endpointsProbeOnly(map[string]bool{})

	if _, err := endpointsPinSelection(dir, "zzz", false, noKey, dead); err == nil ||
		!strings.Contains(err.Error(), "unknown endpoint id") {
		t.Errorf("unknown id: got %v, want an \"unknown endpoint id\" error", err)
	}
	if _, err := endpointsPinSelection(dir, "a", false, noKey, dead); err == nil ||
		!strings.Contains(err.Error(), "a") {
		t.Errorf("unreachable id: got %v, want an error naming the id", err)
	}
	// b is reachable but names a key env var that is not set: the key gate
	// answers before any probe (endpointsUsable's order).
	if _, err := endpointsPinSelection(dir, "b", false, noKey, endpointsProbeOnly(map[string]bool{"b": true})); err == nil ||
		!strings.Contains(err.Error(), "CLI_FIXTURE_KEY") {
		t.Errorf("key-less id: got %v, want an error naming the key env var", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if string(before) != string(after) {
		t.Error("a refusal must leave endpoints.json untouched")
	}

	// A missing registry is a refusal naming the path (allowCreate=false —
	// the CLI's rule), and a seed instead (allowCreate=true — the wizard's).
	empty := t.TempDir()
	if _, err := endpointsPinSelection(empty, "a", false, noKey, dead); err == nil ||
		!strings.Contains(err.Error(), "endpoints.json") {
		t.Errorf("missing file (no create): got %v, want an error naming the path", err)
	}
	path, err := endpointsPinSelection(empty, "a", true, noKey, endpointsProbeOnly(map[string]bool{"a": true}))
	if err != nil {
		t.Fatalf("allowCreate seed must succeed: %v", err)
	}
	top := cliReadRegistry(t, path[:len(path)-len("endpoints.json")])
	var sel, note string
	if err := json.Unmarshal(top["selected"], &sel); err != nil || sel != "a" {
		t.Errorf("seeded selected = %q, want \"a\"", sel)
	}
	if err := json.Unmarshal(top["$schema-note"], &note); err != nil || note == "" {
		t.Errorf("seeded $schema-note = %q (%v), want a note", note, err)
	}
	var cands []string
	if err := json.Unmarshal(top["candidates"], &cands); err != nil || len(cands) != 1 || cands[0] != "a" {
		t.Errorf("seeded candidates = %v, want [a]", cands)
	}
}

// TestAgentsEndpointsCliAddShape — the shape gate runs BEFORE anything is
// probed or written: id, URL, flavor and key-env are validated the same way
// the registry parser validates them (one rule, one wording).
func TestAgentsEndpointsCliAddShape(t *testing.T) {
	if err := endpointsAddShapeValidate("ok-id", "http://127.0.0.1:1", "openai", ""); err != nil {
		t.Errorf("a valid shape was refused: %v", err)
	}
	if err := endpointsAddShapeValidate("ok-id", "http://127.0.0.1:1", "gemini", ""); err == nil ||
		!strings.Contains(err.Error(), "unknown flavor") {
		t.Errorf("unknown flavor: got %v", err)
	}
	if err := endpointsAddShapeValidate("ok-id", "localhost:8000", "openai", ""); err == nil ||
		!strings.Contains(err.Error(), "absolute http(s)") {
		t.Errorf("non-absolute URL: got %v", err)
	}
	if err := endpointsAddShapeValidate("ok-id", "http://127.0.0.1:1", "openai", "1BAD"); err == nil ||
		!strings.Contains(err.Error(), "env var") {
		t.Errorf("bad env name: got %v", err)
	}
	// A credential-shaped value is a valid-looking env NAME character-wise —
	// the pattern mirror must refuse it (the parser's second check).
	cred := "sk-" + strings.Repeat("x", 24)
	if err := endpointsAddShapeValidate("ok-id", "http://127.0.0.1:1", "openai", cred); err == nil ||
		!strings.Contains(err.Error(), "env var") {
		t.Errorf("credential-shaped key-env: got %v", err)
	}
	for _, id := range []string{"", "-flag", "with space"} {
		if err := endpointsAddShapeValidate(id, "http://127.0.0.1:1", "openai", ""); err == nil {
			t.Errorf("id %q must be refused", id)
		}
	}
}

// TestAgentsEndpointsCliAddWrite — the write path merges into the existing
// registry (entry + candidates append, selection and every other key kept) or
// seeds a fresh one when none exists. A duplicate id is refused; the key is
// stored as the env var NAME only — the file never carries a value.
func TestAgentsEndpointsCliAddWrite(t *testing.T) {
	dir := cliFixtureRegistry(t)
	ep := endpointEntry{
		ID: "c", Name: "Gamma", Flavor: "openai",
		BaseURL: "http://127.0.0.1:3", APIKeyEnv: "CLI_ADD_KEY", Model: "",
	}
	if err := endpointsAddWrite(dir, ep); err != nil {
		t.Fatalf("write into an existing registry failed: %v", err)
	}
	top := cliReadRegistry(t, dir)
	var cands []string
	if err := json.Unmarshal(top["candidates"], &cands); err != nil ||
		len(cands) != 3 || cands[2] != "c" {
		t.Errorf("candidates = %v, want [a b c] — appended, order kept", cands)
	}
	var sel string
	if err := json.Unmarshal(top["selected"], &sel); err != nil || sel != "a" {
		t.Errorf("selected = %q, want \"a\" — add never selects", sel)
	}
	// The registry's keys are lowercase (the file's schema), so the entries
	// are read as raw string maps — endpointEntry's Go field names do not
	// map onto them.
	var eps map[string]map[string]string
	if err := json.Unmarshal(top["endpoints"], &eps); err != nil || len(eps) != 3 {
		t.Errorf("endpoints = %v (%v), want 3 entries", eps, err)
	}
	if eps["c"]["api_key_env"] != "CLI_ADD_KEY" {
		t.Errorf("api_key_env = %q, want the NAME", eps["c"]["api_key_env"])
	}
	// A duplicate id is refused and the file is untouched.
	before, _ := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if err := endpointsAddWrite(dir, ep); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate id: got %v, want an \"already exists\" error", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if string(before) != string(after) {
		t.Error("a refused add must leave endpoints.json untouched")
	}

	// A missing registry seeds: schema note + the one endpoint as the only
	// candidate, nothing selected (add never selects).
	fresh := t.TempDir()
	if err := endpointsAddWrite(fresh, endpointEntry{
		ID: "solo", Name: "Solo", Flavor: "vllm",
		BaseURL: "http://127.0.0.1:4", APIKeyEnv: "", Model: "m",
	}); err != nil {
		t.Fatalf("fresh write failed: %v", err)
	}
	top = cliReadRegistry(t, fresh)
	var note string
	if err := json.Unmarshal(top["$schema-note"], &note); err != nil || note == "" {
		t.Errorf("fresh file $schema-note = %q (%v), want a note", note, err)
	}
	if err := json.Unmarshal(top["candidates"], &cands); err != nil || len(cands) != 1 || cands[0] != "solo" {
		t.Errorf("fresh candidates = %v, want [solo]", cands)
	}
	if err := json.Unmarshal(top["selected"], &sel); err != nil || sel != "" {
		t.Errorf("fresh selected = %q, want empty — add never selects", sel)
	}
}

// TestAgentsEndpointsCliInstanceShow — the show rendering (LOCA-109,
// PLAN-cloud-llm-toggle §4 CLI): the mode, its plain-language meaning and
// the registry's state, from the registry FILE alone (show never probes —
// probe facts belong to `check`). Under harness the idle state names which
// endpoints are pinned and kept waiting untouched; the probe line is the
// honest "none". Under endpoint the registry line carries the selection and
// the candidate order as the file holds them.
func TestAgentsEndpointsCliInstanceShow(t *testing.T) {
	eps := map[string]endpointEntry{"idle-gw": {ID: "idle-gw"}, "idle-gw2": {ID: "idle-gw2"}}
	// harness with a pin: the idle state names the pin as kept waiting.
	lines := endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceHarness, Candidates: []string{"idle-gw", "idle-gw2"},
		Selected: "idle-gw", Endpoints: eps,
	})
	if len(lines) != 3 {
		t.Fatalf("harness show: got %d lines, want 3: %v", len(lines), lines)
	}
	if lines[0] != "instance: harness — the agent's own subscription serves the sessions" {
		t.Errorf("harness show line 1 = %q", lines[0])
	}
	if lines[1] != `registry: 2 endpoints idle — pinned endpoint "idle-gw" kept waiting untouched · pin and candidate order survive the switch` {
		t.Errorf("harness show line 2 = %q", lines[1])
	}
	if lines[2] != "probe: none — no local engine, nothing faked" {
		t.Errorf("harness show line 3 = %q", lines[2])
	}
	// harness without a pin: nothing is named as waiting.
	lines = endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceHarness, Candidates: []string{"idle-gw", "idle-gw2"},
		Selected: "", Endpoints: eps,
	})
	if lines[1] != "registry: 2 endpoints idle — nothing pinned · pin and candidate order survive the switch" {
		t.Errorf("harness no-pin show line 2 = %q", lines[1])
	}
	// endpoint with a pin: the selection and the candidate order, file order.
	lines = endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceEndpoint, Candidates: []string{"a", "b"},
		Selected: "a", Endpoints: map[string]endpointEntry{"a": {ID: "a"}, "b": {ID: "b"}},
	})
	if len(lines) != 2 {
		t.Fatalf("endpoint show: got %d lines, want 2: %v", len(lines), lines)
	}
	if lines[0] != "instance: endpoint — a configured endpoint serves the sessions" {
		t.Errorf("endpoint show line 1 = %q", lines[0])
	}
	if lines[1] != `registry: 2 endpoints — selected "a" · candidates: a, b` {
		t.Errorf("endpoint show line 2 = %q", lines[1])
	}
	// endpoint without a pin, and the singular grammar for one endpoint.
	lines = endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceEndpoint, Candidates: []string{"a", "b"},
		Selected: "", Endpoints: map[string]endpointEntry{"a": {ID: "a"}, "b": {ID: "b"}},
	})
	if lines[1] != `registry: 2 endpoints — nothing selected · candidates: a, b` {
		t.Errorf("endpoint no-pin show line 2 = %q", lines[1])
	}
	lines = endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceHarness, Candidates: []string{"a"},
		Selected: "", Endpoints: map[string]endpointEntry{"a": {ID: "a"}},
	})
	if lines[1] != "registry: 1 endpoint idle — nothing pinned · pin and candidate order survive the switch" {
		t.Errorf("singular show line 2 = %q", lines[1])
	}
	lines = endpointsInstanceShowLines(endpointsConfig{
		Instance: instanceEndpoint, Candidates: nil,
		Selected: "a", Endpoints: map[string]endpointEntry{"a": {ID: "a"}},
	})
	if lines[1] != `registry: 1 endpoint — selected "a" · no candidates` {
		t.Errorf("no-candidates show line 2 = %q", lines[1])
	}
}

// TestAgentsEndpointsCliBannerLine — the startup banner line renders ONLY
// when the seeded registry drove the resolution: an override or an unseeded
// machine keeps today's byte-identical output (the LOCA-68 config-driven
// rule, applied to endpoints).
func TestAgentsEndpointsCliBannerLine(t *testing.T) {
	ep := endpointEntry{ID: "gw", Name: "Gateway", Flavor: "openai"}
	line := endpointBannerLine(endpointResolveOutcome{Endpoint: &ep})
	if line != "endpoint: gw (Gateway, openai)" {
		t.Errorf("banner line = %q", line)
	}
	if line := endpointBannerLine(endpointResolveOutcome{
		Override: &endpointOverride{BaseURL: "http://127.0.0.1:1"},
	}); line != "" {
		t.Errorf("override must render no banner line, got %q", line)
	}
	if line := endpointBannerLine(endpointResolveOutcome{}); line != "" {
		t.Errorf("empty outcome must render no banner line, got %q", line)
	}
}
