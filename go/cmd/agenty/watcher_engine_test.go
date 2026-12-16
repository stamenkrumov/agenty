package main

// LOCA-74 — the watcher's engine-probe contract tests.
//
// The watcher derives its engine-probe contract from the registry's ONE
// resolve call (resolveEngineProbe — no surface recomputes resolution, the
// LOCA-72 contract) and branches on the flavor profile's FIELDS, never on a
// flavor-name string (the LOCA-67 capability rule). These tests inject the
// resolver's two seams (getenv, probe), so no test touches the network — the
// engineReachable tests use a local httptest server and a guaranteed-closed
// port on 127.0.0.1, the same hermetic shapes endpoints_test.go uses.
//
// Every test is named TestAgentsWatcherEngine* so the gate's -run 'TestAgents'
// filter picks them up.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const watcherEngineOpenaiConfig = `{
  "candidates": ["gw"],
  "selected": "gw",
  "endpoints": {
    "gw": {
      "name": "Remote gateway",
      "flavor": "openai",
      "base_url": "https://gw.example/v1",
      "api_key_env": "",
      "model": ""
    }
  }
}`

const watcherEngineAnthropicConfig = `{
  "candidates": ["ant"],
  "selected": "ant",
  "endpoints": {
    "ant": {
      "name": "Anthropic API",
      "flavor": "anthropic",
      "base_url": "https://api.anthropic.com",
      "api_key_env": "",
      "model": ""
    }
  }
}`

// The override short-circuits the registry before the file is even read (the
// parity contract): the probe stays vLLM-shaped at the override URL and no id
// exists — the escape hatch must work on a machine with no endpoints.json.
func TestAgentsWatcherEngineOverrideIsVllmShaped(t *testing.T) {
	dir := t.TempDir() // deliberately NO endpoints.json
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(map[string]string{
			"AGENTY_VLLM_URL": "https://gw.example/v1",
			"AGENTY_MODEL":    "m1",
		}),
		endpointsProbeOnly(map[string]bool{}))
	if ep.url != "https://gw.example/v1" {
		t.Errorf("url = %q, want the override URL", ep.url)
	}
	if ep.metrics != "/metrics" || ep.probe != "/v1/models" || ep.dialHost || !ep.listsModels {
		t.Errorf("override probe shape = %+v, want the vLLM-shaped default", ep)
	}
	if ep.id != "" || ep.flavor != "" {
		t.Errorf("override carries no id/flavor, got %+v", ep)
	}
	if note != "" {
		t.Errorf("override is not a degradation, note = %q", note)
	}
}

// The vllm flavor keeps today's contract: metrics at the profile's path, the
// models probe for reachability, and the registry id/naming for the status.
func TestAgentsWatcherEngineVllmFlavor(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"local-vllm": true}))
	if note != "" {
		t.Fatalf("resolved endpoint is not a degradation, note = %q", note)
	}
	if ep.id != "local-vllm" || ep.flavor != "vllm" || ep.name != "Local vLLM" {
		t.Errorf("naming = %+v, want the resolved registry endpoint", ep)
	}
	if ep.url != "http://localhost:8000" {
		t.Errorf("url = %q", ep.url)
	}
	if ep.metrics != "/metrics" || ep.probe != "/v1/models" || !ep.listsModels {
		t.Errorf("vllm profile = %+v", ep)
	}
	if ep.probeLabel() != "metrics" {
		t.Errorf("probeLabel = %q, want metrics", ep.probeLabel())
	}
}

// The openai flavor: reachable through /v1/models, but NO metrics — the
// contract that drives the logged skip and the configured-cap fallback.
func TestAgentsWatcherEngineOpenaiFlavor(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, watcherEngineOpenaiConfig)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"gw": true}))
	if note != "" {
		t.Fatalf("resolved endpoint is not a degradation, note = %q", note)
	}
	if ep.id != "gw" || ep.flavor != "openai" {
		t.Errorf("naming = %+v", ep)
	}
	if ep.metrics != "" {
		t.Errorf("openai declares no metrics, got %q", ep.metrics)
	}
	if ep.probe != "/v1/models" || !ep.listsModels {
		t.Errorf("openai profile = %+v", ep)
	}
	if ep.probeLabel() != "models" {
		t.Errorf("probeLabel = %q, want models", ep.probeLabel())
	}
}

// The anthropic flavor: a connect check only — no HTTP probe, no metrics, no
// model list. The status shows *unprobed*; nothing may be invented.
func TestAgentsWatcherEngineAnthropicFlavor(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, watcherEngineAnthropicConfig)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"ant": true}))
	if note != "" {
		t.Fatalf("resolved endpoint is not a degradation, note = %q", note)
	}
	if ep.id != "ant" || ep.flavor != "anthropic" {
		t.Errorf("naming = %+v", ep)
	}
	if ep.metrics != "" || ep.probe != "" || ep.listsModels {
		t.Errorf("anthropic profile = %+v", ep)
	}
	if !ep.dialHost {
		t.Errorf("anthropic reachability must be a TCP dial, got %+v", ep)
	}
	if ep.probeLabel() != "unprobed" {
		t.Errorf("probeLabel = %q, want unprobed", ep.probeLabel())
	}
}

// An UNSEEDED machine (no endpoints.json) is today's world: the compiled-in
// default, vLLM-shaped, and SILENT — no warning on a machine that never
// touched the feature.
func TestAgentsWatcherEngineUnseededIsSilent(t *testing.T) {
	dir := t.TempDir()
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{}))
	if ep.url != "http://localhost:8000" || ep.metrics != "/metrics" || ep.id != "" {
		t.Errorf("unseeded fallback = %+v, want today's world", ep)
	}
	if note != "" {
		t.Errorf("an unseeded machine must not warn, note = %q", note)
	}
}

// A SEEDED registry that resolves to nothing is a refusal: the watcher is an
// OBSERVATION surface — it warns (naming the candidate and why) and falls
// back; it never dies the way a launch surface would.
func TestAgentsWatcherEngineRefusalWarns(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, watcherEngineOpenaiConfig)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{}))
	if ep.url != "http://localhost:8000" || ep.metrics != "/metrics" || ep.id != "" {
		t.Errorf("refusal fallback = %+v, want the compiled-in default", ep)
	}
	if !strings.Contains(note, "endpoint resolution refused") || !strings.Contains(note, "gw") {
		t.Errorf("the warning must name the refusal and the candidate, got %q", note)
	}
}

// A malformed registry is a config error, reported by name — and the watcher
// still falls back instead of dying.
func TestAgentsWatcherEngineConfigErrorWarns(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, `{malformed`)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{}))
	if ep.url != "http://localhost:8000" || ep.id != "" {
		t.Errorf("config-error fallback = %+v, want the compiled-in default", ep)
	}
	if !strings.Contains(note, "endpoint registry error") {
		t.Errorf("the warning must report the config error, got %q", note)
	}
}

// engineReachable re-probes per the profile's fields: the probe path when it
// has one (2xx = reachable), else a TCP dial. Branches on fields, never on a
// flavor-name string.
func TestAgentsWatcherEngineReachableHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	w := &watcher{engine: engineProbe{url: srv.URL, probe: "/v1/models"}}
	if !w.engineReachable() {
		t.Error("2xx from the probe path must read reachable")
	}
	w.engine.probe = "/nope"
	if w.engineReachable() {
		t.Error("404 from the probe path must read unreachable")
	}
}

func TestAgentsWatcherEngineReachableDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	w := &watcher{engine: engineProbe{url: srv.URL, dialHost: true}}
	if !w.engineReachable() {
		t.Error("an open host must read reachable on the dial path")
	}
	// Port 1 on loopback is guaranteed-closed: the dial must fail fast.
	w.engine.url = "http://127.0.0.1:1"
	if w.engineReachable() {
		t.Error("a closed port must read unreachable on the dial path")
	}
}

// ---------------------------------------------------------------------------
// instance source: harness (LOCA-108, docs/PLAN-cloud-llm-toggle.md §4)
// ---------------------------------------------------------------------------

// Under instance: harness the agent's own subscription serves the sessions.
// The watcher's contract becomes the subscription world: no URL, no probe, no
// metrics, no endpoint identity — every consumer degrades honestly (the
// capacity gate's logged skip, the spawn gate's bypass) and nothing is
// invented. Harness is a CHOSEN state, not a degradation, so no note rides
// with it (the note channel is for registry errors and refusals).
const watcherEngineHarnessConfig = `{
  "instance": "harness",
  "candidates": ["gw"],
  "selected": "gw",
  "endpoints": {
    "gw": {
      "name": "Remote gateway",
      "flavor": "openai",
      "base_url": "https://gw.example/v1",
      "api_key_env": "",
      "model": ""
    }
  }
}`

func TestAgentsWatcherEngineHarnessContract(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, watcherEngineHarnessConfig)
	// The catalog's endpoint is reachable — and still never consulted: the
	// harness short-circuit sits between the escape hatch and the catalog, so
	// the recorder would catch any consultation.
	rec := &endpointsProbeRecorder{ok: map[string]bool{"gw": true}}
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(nil), rec.probe)
	if note != "" {
		t.Errorf("harness is a chosen state, not a degradation — note = %q", note)
	}
	if ep.instance != instanceHarness {
		t.Errorf("instance = %q, want harness", ep.instance)
	}
	if ep.url != "" || ep.metrics != "" || ep.probe != "" || ep.dialHost || ep.listsModels {
		t.Errorf("harness contract = %+v, want no URL/probe/metrics — nothing to measure", ep)
	}
	if ep.id != "" || ep.name != "" || ep.flavor != "" {
		t.Errorf("harness carries no endpoint identity, got %+v", ep)
	}
	if ep.probeLabel() != "" {
		t.Errorf("probeLabel = %q, want empty — no probe exists", ep.probeLabel())
	}
	if rec.calls != 0 {
		t.Errorf("the catalog must not be probed under harness, probe calls = %d", rec.calls)
	}
}

// The escape hatch stays above the mode (PLAN §5): with AGENTY_VLLM_URL set,
// the harness config never decides — the override's vLLM-shaped contract wins
// and the subscription outcome never appears.
func TestAgentsWatcherEngineOverrideBeatsHarness(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, watcherEngineHarnessConfig)
	ep, note := resolveEngineProbe("http://localhost:8000", dir,
		endpointsFixtureEnv(map[string]string{
			"AGENTY_VLLM_URL": "https://gw.example/v1",
			"AGENTY_MODEL":    "m1",
		}),
		endpointsProbeOnly(map[string]bool{}))
	if ep.instance == instanceHarness {
		t.Errorf("override must win over the mode, got harness contract %+v", ep)
	}
	if ep.url != "https://gw.example/v1" || ep.metrics != "/metrics" {
		t.Errorf("override probe shape = %+v, want the vLLM-shaped default", ep)
	}
	if note != "" {
		t.Errorf("override is not a degradation, note = %q", note)
	}
}

// Under the harness contract, reachability is an honest "no engine" — and
// critically it never touches the network: no probe path, no dial host.
func TestAgentsWatcherEngineHarnessReachableIsHonest(t *testing.T) {
	w := &watcher{engine: engineProbe{instance: instanceHarness}}
	if w.engineReachable() {
		t.Error("harness has no engine to reach — engineReachable must be false")
	}
}
