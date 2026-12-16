package main

// LOCA-72 — endpoint registry unit tests (docs/PLAN-llm-api.md §2).
//
// Every test is named TestAgentsEndpoints* so the gate's -run 'TestAgents'
// filter picks them up (and the endpoints block of tests/smoke.sh runs them
// explicitly under -run 'TestAgentsEndpoints'). The resolver's two seams —
// getenv and probe — are stubbed throughout, so no test touches the network
// (the only exception is defaultEndpointProbe's own tests, which use a local
// httptest server and a guaranteed-closed port on 127.0.0.1).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// endpointsFixtureEnv is the getenv stub: a map, empty = nothing set.
func endpointsFixtureEnv(pairs map[string]string) func(string) string {
	return func(k string) string { return pairs[k] }
}

// endpointsProbeOnly marks reachable exactly the ids in the set; everything
// else is refused with a fixed, recognizable reason (hermetic — no sockets).
func endpointsProbeOnly(ok map[string]bool) endpointProbe {
	return func(ep endpointEntry) (bool, string) {
		if ok[ep.ID] {
			return true, ""
		}
		return false, "connection refused (stub)"
	}
}

// endpointsProbeRecorder records WHICH endpoints were probed (and how many
// times), so tests can prove the override short-circuits before the registry
// (and its probe) is ever consulted, and that a key-less endpoint is never
// probed at all.
type endpointsProbeRecorder struct {
	calls  int
	probed []string
	ok     map[string]bool
}

func (r *endpointsProbeRecorder) probe(ep endpointEntry) (bool, string) {
	r.calls++
	r.probed = append(r.probed, ep.ID)
	if r.ok[ep.ID] {
		return true, ""
	}
	return false, "connection refused (stub)"
}

const endpointsValidConfig = `{
  "$schema-note": "test fixture",
  "candidates": ["local-vllm", "backup-openai"],
  "selected": "local-vllm",
  "endpoints": {
    "local-vllm": {
      "name": "Local vLLM",
      "flavor": "vllm",
      "base_url": "http://localhost:8000",
      "api_key_env": "",
      "model": ""
    },
    "backup-openai": {
      "name": "Backup gateway",
      "flavor": "openai",
      "base_url": "https://gw.example/v1",
      "api_key_env": "GW_KEY",
      "model": "pinned-model"
    }
  }
}`

// endpointsWriteFixture drops a config file into a throwaway confDir and
// returns the dir + the path the errors must name.
func endpointsWriteFixture(t *testing.T, content string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "endpoints.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	return dir, path
}

// ---- schema validation: every error names the offending file ----

func TestAgentsEndpointsParseConfigValid(t *testing.T) {
	_, path := endpointsWriteFixture(t, endpointsValidConfig)
	cfg, err := endpointsParseConfig([]byte(endpointsValidConfig), path)
	if err != nil {
		t.Fatalf("valid config must parse: %v", err)
	}
	if cfg.Selected != "local-vllm" || len(cfg.Candidates) != 2 {
		t.Errorf("selection: got selected=%q candidates=%v", cfg.Selected, cfg.Candidates)
	}
	ep, ok := cfg.Endpoints["backup-openai"]
	if !ok {
		t.Fatalf("backup-openai missing")
	}
	// The key travels as an env var NAME and the model pin survives — the
	// file never carries a key value (PLAN §2).
	if ep.APIKeyEnv != "GW_KEY" || ep.Model != "pinned-model" {
		t.Errorf("key-env/model: got %q / %q", ep.APIKeyEnv, ep.Model)
	}
	if ep.Flavor != "openai" || ep.BaseURL != "https://gw.example/v1" || ep.Name != "Backup gateway" {
		t.Errorf("entry fields: got %+v", ep)
	}
}

// TestAgentsEndpointsShippedTemplateValid pins the shipped template against
// its own validator — the template can never drift into a shape the loader
// refuses (PLAN §2/§6: exactly one local-vllm seed).
func TestAgentsEndpointsShippedTemplateValid(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "endpoints.json"))
	if err != nil {
		t.Fatalf("reading the shipped endpoints.json: %v", err)
	}
	cfg, err := endpointsParseConfig(raw, "config/endpoints.json")
	if err != nil {
		t.Fatalf("shipped endpoints.json must parse: %v", err)
	}
	if len(cfg.Endpoints) != 1 {
		t.Fatalf("shipped seed must be exactly one endpoint: got %v", cfg.Endpoints)
	}
	ep := cfg.Endpoints["local-vllm"]
	if ep.Flavor != "vllm" || ep.BaseURL != "http://localhost:8000" {
		t.Errorf("seed identity: got %+v", ep)
	}
	if ep.APIKeyEnv != "" || ep.Model != "" {
		t.Errorf("seed must carry no key env and no model pin: got %+v", ep)
	}
	if cfg.Selected != "local-vllm" || len(cfg.Candidates) != 1 || cfg.Candidates[0] != "local-vllm" {
		t.Errorf("seed selection: got selected=%q candidates=%v", cfg.Selected, cfg.Candidates)
	}
	// LOCA-106: the template states its default instance source explicitly —
	// a fresh install says "endpoint" instead of implying it (PLAN §3/§6).
	if cfg.Instance != "endpoint" {
		t.Errorf("shipped template must state its instance source: got %q", cfg.Instance)
	}
}

func TestAgentsEndpointsParseConfigUnknownTopKey(t *testing.T) {
	_, path := endpointsWriteFixture(t, `{"endpoints":{},"bogus":1}`)
	_, err := endpointsParseConfig([]byte(`{"endpoints":{},"bogus":1}`), path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("unknown top key must be an error naming file+key: %v", err)
	}
}

func TestAgentsEndpointsParseConfigMissingFields(t *testing.T) {
	cases := []struct{ name, json string }{
		{"entry missing flavor", `{"endpoints":{"a":{"name":"A","base_url":"http://h:1","api_key_env":"","model":""}}}`},
		{"entry missing base_url", `{"endpoints":{"a":{"name":"A","flavor":"vllm","api_key_env":"","model":""}}}`},
		{"entry missing api_key_env", `{"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","model":""}}}`},
		{"top missing endpoints", `{"candidates":[],"selected":""}`},
	}
	for _, tc := range cases {
		_, path := endpointsWriteFixture(t, tc.json)
		_, err := endpointsParseConfig([]byte(tc.json), path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "missing") {
			t.Errorf("%s: must be an error naming the file and the missing field: %v", tc.name, err)
		}
	}
}

func TestAgentsEndpointsParseConfigUnknownFlavor(t *testing.T) {
	_, path := endpointsWriteFixture(t, `{"endpoints":{"a":{"name":"A","flavor":"grok","base_url":"http://h:1","api_key_env":"","model":""}}}`)
	_, err := endpointsParseConfig([]byte(`{"endpoints":{"a":{"name":"A","flavor":"grok","base_url":"http://h:1","api_key_env":"","model":""}}}`), path)
	if err == nil || !strings.Contains(err.Error(), "unknown flavor") || !strings.Contains(err.Error(), "vllm") {
		t.Errorf("unknown flavor must error and list the known ones: %v", err)
	}
}

func TestAgentsEndpointsParseConfigUnknownEntryKey(t *testing.T) {
	raw := `{"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":"","junk":true}}}`
	_, path := endpointsWriteFixture(t, raw)
	_, err := endpointsParseConfig([]byte(raw), path)
	if err == nil || !strings.Contains(err.Error(), "unknown key") || !strings.Contains(err.Error(), "junk") {
		t.Errorf("unknown entry key must error naming file+key: %v", err)
	}
}

// TestAgentsEndpointsParseConfigCredentialShapedKeyEnv pins the key contract:
// api_key_env takes the NAME of an env var or nothing — a credential-shaped
// value (the hygiene check's patterns) is refused by name, never stored.
func TestAgentsEndpointsParseConfigCredentialShapedKeyEnv(t *testing.T) {
	// The paca-shaped token is assembled at runtime so the source carries no
	// contiguous credential-shaped literal: the secrets-hygiene check guards
	// tracked files against COMMITTED credentials, and this fake must not
	// look like one. (The sk- shape below does not match the hygiene grep —
	// its hyphens break the {20,} run — but the loader refuses it anyway.)
	pacaShaped := "paca_" + strings.Repeat("0123456789abcdef", 2)
	for _, bad := range []string{"sk-ant-api03-abcdefghij", pacaShaped, "MY-KEY", "my key", "1KEY"} {
		raw := `{"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":` + sprintfJSON(bad) + `,"model":""}}}`
		_, path := endpointsWriteFixture(t, raw)
		_, err := endpointsParseConfig([]byte(raw), path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "NAME of an environment variable") {
			t.Errorf("api_key_env %q: must be refused naming the file: %v", bad, err)
		}
	}
	// A shell-style NAME is legal (empty is legal too — pinned above).
	raw := `{"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"MY_KEY","model":""}}}`
	_, path := endpointsWriteFixture(t, raw)
	if _, err := endpointsParseConfig([]byte(raw), path); err != nil {
		t.Errorf("valid env name must parse: %v", err)
	}
}

// sprintfJSON quotes a Go string as a JSON string literal (test helper).
func sprintfJSON(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestAgentsEndpointsParseConfigBadBaseURL(t *testing.T) {
	for _, bad := range []string{"localhost:8000", "ftp://h:1", "http://", ""} {
		raw := `{"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":` + sprintfJSON(bad) + `,"api_key_env":"","model":""}}}`
		_, path := endpointsWriteFixture(t, raw)
		_, err := endpointsParseConfig([]byte(raw), path)
		if err == nil || !strings.Contains(err.Error(), "absolute http(s) URL") {
			t.Errorf("base_url %q: must be refused: %v", bad, err)
		}
	}
}

func TestAgentsEndpointsParseConfigRejectsEmptyIDAndName(t *testing.T) {
	raw := `{"endpoints":{"":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":""}}}`
	_, path := endpointsWriteFixture(t, raw)
	if _, err := endpointsParseConfig([]byte(raw), path); err == nil || !strings.Contains(err.Error(), "empty id") {
		t.Errorf("empty endpoint id must be refused: %v", err)
	}
	raw = `{"endpoints":{"a":{"name":"","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":""}}}`
	_, path = endpointsWriteFixture(t, raw)
	if _, err := endpointsParseConfig([]byte(raw), path); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Errorf("empty name must be refused: %v", err)
	}
}

// ---- resolution order (PLAN §2): override → selected → first reachable → refusal ----

func TestAgentsEndpointsResolveOverrideWins(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	rec := &endpointsProbeRecorder{ok: map[string]bool{"local-vllm": true}}
	out, err := endpointsResolve(dir, endpointsFixtureEnv(map[string]string{
		"AGENTY_VLLM_URL": "http://override:9000",
		"AGENTY_MODEL":    "m-1",
	}), rec.probe)
	if err != nil {
		t.Fatalf("override resolve: %v", err)
	}
	if out.Endpoint != nil || out.Override == nil {
		t.Fatalf("override must win: got %+v", out)
	}
	if out.Override.BaseURL != "http://override:9000" || out.Override.Model != "m-1" {
		t.Errorf("override fields: got %+v", out.Override)
	}
	if rec.calls != 0 {
		t.Errorf("override must short-circuit before the probe: %d calls", rec.calls)
	}
	if !strings.Contains(out.Reason, "http://override:9000") {
		t.Errorf("reason must name the override URL: %q", out.Reason)
	}
}

// TestAgentsEndpointsResolveOverrideWithoutFile: the escape hatch works on a
// machine with no endpoints.json at all — backward compatibility, the parity
// harnesses' contract (PLAN §6).
func TestAgentsEndpointsResolveOverrideWithoutFile(t *testing.T) {
	out, err := endpointsResolve(t.TempDir(), endpointsFixtureEnv(map[string]string{
		"AGENTY_VLLM_URL": "http://localhost:8000",
	}), nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Override == nil || out.Override.BaseURL != "http://localhost:8000" {
		t.Fatalf("override without a file: got %+v", out)
	}
}

func TestAgentsEndpointsResolveSelected(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"local-vllm": true}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Endpoint == nil || out.Endpoint.ID != "local-vllm" {
		t.Fatalf("selected must win when reachable: got %+v", out)
	}
	if !strings.Contains(out.Reason, "selected endpoint") {
		t.Errorf("reason must name the selected pin: %q", out.Reason)
	}
}

func TestAgentsEndpointsResolveFallbackFirstReachable(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	// selected unreachable; first candidate (the key-set one) reachable.
	out, err := endpointsResolve(dir, endpointsFixtureEnv(map[string]string{"GW_KEY": "x"}),
		endpointsProbeOnly(map[string]bool{"backup-openai": true}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Endpoint == nil || out.Endpoint.ID != "backup-openai" {
		t.Fatalf("first reachable candidate must win: got %+v", out)
	}
	if !strings.Contains(out.Reason, "unusable") || !strings.Contains(out.Reason, "first reachable candidate") {
		t.Errorf("reason must carry the fall-through story: %q", out.Reason)
	}
}

func TestAgentsEndpointsResolveRefusalNamesEveryCandidate(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(map[string]string{"GW_KEY": "x"}),
		endpointsProbeOnly(map[string]bool{}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Endpoint != nil || out.Override != nil {
		t.Fatalf("nothing reachable must be a refusal: got %+v", out)
	}
	for _, want := range []string{"no endpoint reachable", "local-vllm (connection refused", "backup-openai (connection refused"} {
		if !strings.Contains(out.Reason, want) {
			t.Errorf("refusal must name %q: %q", want, out.Reason)
		}
	}
}

func TestAgentsEndpointsResolveMissingKeyEnv(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	// GW_KEY named in the file but NOT set: the endpoint is unusable and the
	// refusal says so by name — never a guess, and the probe is never reached.
	rec := &endpointsProbeRecorder{ok: map[string]bool{"backup-openai": true}}
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), rec.probe)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Endpoint != nil {
		t.Fatalf("missing key env must refuse: got %+v", out)
	}
	if !strings.Contains(out.Reason, "key env var GW_KEY is not set") {
		t.Errorf("refusal must name the missing key env: %q", out.Reason)
	}
	// The endpoint whose key env is missing must never reach the probe; the
	// keyless selected one legitimately does (the fallback path re-probes).
	for _, id := range rec.probed {
		if id == "backup-openai" {
			t.Errorf("a key-less endpoint must not be probed: probed %v", rec.probed)
		}
	}
	// With the key set, the same registry resolves (probe stub decides).
	out, err = endpointsResolve(dir, endpointsFixtureEnv(map[string]string{"GW_KEY": "x"}),
		endpointsProbeOnly(map[string]bool{"backup-openai": true}))
	if err != nil || out.Endpoint == nil || out.Endpoint.ID != "backup-openai" {
		t.Fatalf("key-set must restore usability: out=%+v err=%v", out, err)
	}
}

func TestAgentsEndpointsResolveUnknownSelectedIsError(t *testing.T) {
	raw := `{"candidates":["local-vllm"],"selected":"ghost","endpoints":{"local-vllm":{"name":"L","flavor":"vllm","base_url":"http://localhost:8000","api_key_env":"","model":""}}}`
	dir, path := endpointsWriteFixture(t, raw)
	_, err := endpointsResolve(dir, endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{}))
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "ghost") || !strings.Contains(err.Error(), "local-vllm") {
		t.Errorf("unknown selected id must be a hard error naming file+id+known ids: %v", err)
	}
}

func TestAgentsEndpointsResolveUnknownCandidateSkipped(t *testing.T) {
	raw := `{"candidates":["ghost","local-vllm"],"selected":"","endpoints":{"local-vllm":{"name":"L","flavor":"vllm","base_url":"http://localhost:8000","api_key_env":"","model":""}}}`
	dir, _ := endpointsWriteFixture(t, raw)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"local-vllm": true}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(out.Skipped) != 1 || out.Skipped[0] != "ghost" {
		t.Errorf("unknown candidate must be reported in Skipped, never fatal: %+v", out)
	}
	if out.Endpoint == nil || out.Endpoint.ID != "local-vllm" {
		t.Errorf("known candidate must still win: %+v", out)
	}
}

func TestAgentsEndpointsResolveMissingFile(t *testing.T) {
	out, err := endpointsResolve(t.TempDir(), endpointsFixtureEnv(nil), nil)
	if err != nil {
		t.Fatalf("a missing file is a refusal outcome, not an error: %v", err)
	}
	if out.Endpoint != nil || out.Override != nil {
		t.Fatalf("got %+v", out)
	}
	if !strings.Contains(out.Reason, "no endpoints.json at") || !strings.Contains(out.Reason, "config/endpoints.json") {
		t.Errorf("refusal must name the path and the seed source: %q", out.Reason)
	}
}

func TestAgentsEndpointsResolveNoSelectionNoCandidates(t *testing.T) {
	raw := `{"candidates":[],"selected":"","endpoints":{}}`
	dir, _ := endpointsWriteFixture(t, raw)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Endpoint != nil || !strings.Contains(out.Reason, "nothing resolves") {
		t.Errorf("empty pin+list must refuse by name: %+v", out)
	}
}

// ---- flavor profiles: one place, branch on the profile (PLAN §2 table) ----

func TestAgentsEndpointsFlavorProfiles(t *testing.T) {
	vllm, ok := endpointProfileFor("vllm")
	if !ok || vllm.ProbePath != "/v1/models" || vllm.MetricsPath != "/metrics" || !vllm.ListsModels {
		t.Errorf("vllm profile: got %+v ok=%v", vllm, ok)
	}
	oai, ok := endpointProfileFor("openai")
	if !ok || oai.ProbePath != "/v1/models" || oai.MetricsPath != "" || !oai.ListsModels {
		t.Errorf("openai profile: got %+v ok=%v", oai, ok)
	}
	ant, ok := endpointProfileFor("anthropic")
	if !ok || ant.ProbePath != "" || !ant.DialHost || ant.MetricsPath != "" || ant.ListsModels {
		t.Errorf("anthropic profile (TCP dial only, no metrics — honest skip): got %+v ok=%v", ant, ok)
	}
	if _, ok := endpointProfileFor("bogus"); ok {
		t.Errorf("unknown flavor must not resolve a profile")
	}
}

// ---- default probe: hermetic — local httptest + a guaranteed-closed port ----

func TestAgentsEndpointsDefaultProbeHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	ep := endpointEntry{ID: "t", Flavor: "openai", BaseURL: srv.URL}
	if ok, why := defaultEndpointProbe(ep); !ok {
		t.Errorf("200 on the probe path must be reachable: %q", why)
	}
	ep.BaseURL = srv.URL + "/"
	if ok, _ := defaultEndpointProbe(ep); !ok {
		t.Errorf("a trailing slash must not break the probe")
	}
	// 404 on the probe path = not reachable, named by status.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer bad.Close()
	ep2 := endpointEntry{ID: "t2", Flavor: "vllm", BaseURL: bad.URL}
	ok, why := defaultEndpointProbe(ep2)
	if ok || !strings.Contains(why, "HTTP 404") {
		t.Errorf("404 must refuse and name the status: ok=%v why=%q", ok, why)
	}
}

func TestAgentsEndpointsDefaultProbeRefused(t *testing.T) {
	// Port 1 on loopback is never listening here — connection refused, no
	// external network touched.
	httpEP := endpointEntry{ID: "h", Flavor: "openai", BaseURL: "http://127.0.0.1:1"}
	if ok, why := defaultEndpointProbe(httpEP); ok || !strings.Contains(why, "unreachable") {
		t.Errorf("refused HTTP probe: ok=%v why=%q", ok, why)
	}
	tcpEP := endpointEntry{ID: "a", Flavor: "anthropic", BaseURL: "https://127.0.0.1:1"}
	if ok, why := defaultEndpointProbe(tcpEP); ok || !strings.Contains(why, "unreachable") {
		t.Errorf("refused TCP dial (anthropic): ok=%v why=%q", ok, why)
	}
}

// ---- instance source (LOCA-106, docs/PLAN-cloud-llm-toggle.md §3) ----
//
// One new top-level key — "instance": "endpoint" (the default; today's
// behavior byte for byte) or "harness" (the agent CLI's own subscription
// serves the sessions). The strict-parser rules carry over (an unknown value
// or a non-string is a config error naming the file), the resolve step sits
// between the escape hatch and the catalog, and the shared writer mirrors
// endpointsPinSelection's contract: validate, read-modify-write preserving
// every other key, refuse a missing file by name.

func TestAgentsEndpointsParseConfigInstance(t *testing.T) {
	// A missing key means endpoint — the parity contract (PLAN §6).
	cfg, err := endpointsParseConfig([]byte(endpointsValidConfig), "fixture")
	if err != nil {
		t.Fatalf("key-less config must parse: %v", err)
	}
	if cfg.Instance != "endpoint" {
		t.Errorf("missing instance key must mean endpoint: got %q", cfg.Instance)
	}
	// Both accepted values parse.
	for _, want := range []string{"endpoint", "harness"} {
		raw := `{"instance":` + sprintfJSON(want) + `,"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":""}}}`
		_, path := endpointsWriteFixture(t, raw)
		cfg, err := endpointsParseConfig([]byte(raw), path)
		if err != nil || cfg.Instance != want {
			t.Errorf("instance %q: got %q, err=%v", want, cfg.Instance, err)
		}
	}
	// An unknown value is a config error naming the file, the value and the
	// accepted ones — and so is the empty string (a string, but not one the
	// registry knows).
	for _, bad := range []string{"cloud", ""} {
		raw := `{"instance":` + sprintfJSON(bad) + `,"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":""}}}`
		_, path := endpointsWriteFixture(t, raw)
		_, err := endpointsParseConfig([]byte(raw), path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "instance") ||
			!strings.Contains(err.Error(), "endpoint") || !strings.Contains(err.Error(), "harness") {
			t.Errorf("instance %q: must error naming file+accepted values: %v", bad, err)
		}
	}
	// A non-string is the same class of error; null gets its own message (the
	// endpointsRequiredString precedent).
	for _, bad := range []string{"5", "true", "null", "{}", "[]"} {
		raw := `{"instance":` + bad + `,"endpoints":{"a":{"name":"A","flavor":"vllm","base_url":"http://h:1","api_key_env":"","model":""}}}`
		_, path := endpointsWriteFixture(t, raw)
		_, err := endpointsParseConfig([]byte(raw), path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "string") {
			t.Errorf("instance %s: must be a config error naming the file: %v", bad, err)
		}
	}
}

func TestAgentsEndpointsResolveHarnessShortCircuits(t *testing.T) {
	// A seeded harness config: the catalog is full and reachable, and still
	// nothing of it is consulted — no probe, no endpoint, no refusal.
	raw := `{"instance":"harness","candidates":["local-vllm"],"selected":"local-vllm","endpoints":{"local-vllm":{"name":"L","flavor":"vllm","base_url":"http://localhost:8000","api_key_env":"","model":""}}}`
	dir, _ := endpointsWriteFixture(t, raw)
	rec := &endpointsProbeRecorder{ok: map[string]bool{"local-vllm": true}}
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), rec.probe)
	if err != nil {
		t.Fatalf("harness resolve: %v", err)
	}
	if out.Instance != "harness" {
		t.Errorf("outcome must carry the instance: got %q", out.Instance)
	}
	if out.Endpoint != nil || out.Override != nil {
		t.Fatalf("harness outcome carries no endpoint and no override: %+v", out)
	}
	if rec.calls != 0 {
		t.Errorf("harness must not probe the catalog: %d calls %v", rec.calls, rec.probed)
	}
	if !strings.Contains(out.Reason, "subscription") {
		t.Errorf("reason must say the agent's own subscription serves the sessions: %q", out.Reason)
	}
}

func TestAgentsEndpointsResolveHarnessRefusalUnreachable(t *testing.T) {
	// The refusal path is unreachable under harness: even an EMPTY catalog
	// (no pin, no candidates — today a "nothing resolves" refusal) resolves
	// to the subscription outcome. There is no catalog resolve to fail.
	raw := `{"instance":"harness","candidates":[],"selected":"","endpoints":{}}`
	dir, _ := endpointsWriteFixture(t, raw)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), nil) // nil probe — never called
	if err != nil {
		t.Fatalf("harness resolve: %v", err)
	}
	if out.Instance != "harness" || out.Endpoint != nil || !strings.Contains(out.Reason, "subscription") {
		t.Fatalf("empty catalog under harness must still be the subscription outcome: %+v", out)
	}
	// The catalog waits untouched: a stale pin under harness is not a hard
	// error — an idle catalog cannot block a subscription session, and the
	// hard error returns with the mode when it flips back (the switch never
	// rewrites the catalog, PLAN §5).
	raw = `{"instance":"harness","candidates":["ghost"],"selected":"ghost","endpoints":{}}`
	dir, _ = endpointsWriteFixture(t, raw)
	out, err = endpointsResolve(dir, endpointsFixtureEnv(nil), nil)
	if err != nil {
		t.Fatalf("stale pin under harness must not error: %v", err)
	}
	if out.Instance != "harness" || out.Endpoint != nil {
		t.Fatalf("stale pin under harness: got %+v", out)
	}
}

func TestAgentsEndpointsResolveInstanceEndpointUnchanged(t *testing.T) {
	// instance: endpoint — today's algorithm untouched: the selected pin
	// wins when reachable, the outcome carries the instance, and the reason
	// reads exactly as it does without the key (the parity contract).
	raw := `{"instance":"endpoint","candidates":["local-vllm"],"selected":"local-vllm","endpoints":{"local-vllm":{"name":"L","flavor":"vllm","base_url":"http://localhost:8000","api_key_env":"","model":""}}}`
	dir, _ := endpointsWriteFixture(t, raw)
	out, err := endpointsResolve(dir, endpointsFixtureEnv(nil), endpointsProbeOnly(map[string]bool{"local-vllm": true}))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Instance != "endpoint" || out.Endpoint == nil || out.Endpoint.ID != "local-vllm" {
		t.Fatalf("instance endpoint: got %+v", out)
	}
	if !strings.Contains(out.Reason, "selected endpoint") {
		t.Errorf("reason must read as today: %q", out.Reason)
	}
	// The key-less fixture resolves identically and now carries the default.
	dir2, _ := endpointsWriteFixture(t, endpointsValidConfig)
	out2, err := endpointsResolve(dir2, endpointsFixtureEnv(map[string]string{"GW_KEY": "x"}),
		endpointsProbeOnly(map[string]bool{"local-vllm": true}))
	if err != nil || out2.Instance != "endpoint" || out2.Endpoint == nil || out2.Endpoint.ID != "local-vllm" {
		t.Fatalf("key-less parity: %+v err=%v", out2, err)
	}
}

func TestAgentsEndpointsResolveOverrideWinsUnderHarness(t *testing.T) {
	// The override stays above the mode, harness included: AGENTY_VLLM_URL
	// wins before the registry is read, so the instance never comes into it.
	raw := `{"instance":"harness","candidates":[],"selected":"","endpoints":{}}`
	dir, _ := endpointsWriteFixture(t, raw)
	rec := &endpointsProbeRecorder{}
	out, err := endpointsResolve(dir, endpointsFixtureEnv(map[string]string{"AGENTY_VLLM_URL": "http://override:9000"}), rec.probe)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if out.Override == nil || out.Override.BaseURL != "http://override:9000" {
		t.Fatalf("override must win under harness: %+v", out)
	}
	if rec.calls != 0 {
		t.Errorf("override must short-circuit before the registry: %d calls", rec.calls)
	}
	// The mode was not consulted — the registry is not even read under the
	// override, so the outcome carries no instance.
	if out.Instance != "" {
		t.Errorf("override outcome must not claim an instance: %q", out.Instance)
	}
}

func TestAgentsEndpointsSetInstanceWrites(t *testing.T) {
	dir, _ := endpointsWriteFixture(t, endpointsValidConfig)
	path, err := endpointsSetInstance(dir, "harness")
	if err != nil {
		t.Fatalf("set instance: %v", err)
	}
	if path != filepath.Join(dir, "endpoints.json") {
		t.Errorf("writer must return the path it wrote: %q", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading written file: %v", err)
	}
	cfg, err := endpointsParseConfig(raw, path)
	if err != nil {
		t.Fatalf("written file must parse: %v", err)
	}
	if cfg.Instance != "harness" {
		t.Errorf("instance: got %q", cfg.Instance)
	}
	// Every other key survives the switch — note, pin, candidate order,
	// catalog (PLAN §5: the switch never rewrites the catalog).
	if cfg.Selected != "local-vllm" {
		t.Errorf("pin: got %q", cfg.Selected)
	}
	if len(cfg.Candidates) != 2 || cfg.Candidates[0] != "local-vllm" || cfg.Candidates[1] != "backup-openai" {
		t.Errorf("candidate order: got %v", cfg.Candidates)
	}
	if len(cfg.Endpoints) != 2 {
		t.Errorf("catalog: got %v", cfg.Endpoints)
	}
	if _, ok := cfg.Endpoints["backup-openai"]; !ok {
		t.Errorf("catalog entries must survive: %v", cfg.Endpoints)
	}
	if !strings.Contains(string(raw), "test fixture") {
		t.Errorf("the note must survive verbatim: %s", raw)
	}
	// Switching back is lossless.
	if _, err := endpointsSetInstance(dir, "endpoint"); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	raw, _ = os.ReadFile(path)
	cfg, err = endpointsParseConfig(raw, path)
	if err != nil || cfg.Instance != "endpoint" || cfg.Selected != "local-vllm" || len(cfg.Endpoints) != 2 {
		t.Fatalf("switch back: %+v err=%v", cfg, err)
	}
}

func TestAgentsEndpointsSetInstanceRefusals(t *testing.T) {
	// An unknown value refuses, naming the accepted ones — and the file is
	// untouched by the refusal.
	dir, path := endpointsWriteFixture(t, endpointsValidConfig)
	if _, err := endpointsSetInstance(dir, "cloud"); err == nil ||
		!strings.Contains(err.Error(), "cloud") || !strings.Contains(err.Error(), "endpoint") || !strings.Contains(err.Error(), "harness") {
		t.Errorf("unknown value must refuse naming the accepted ones: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "cloud") {
		t.Errorf("a refused write must not touch the file: %s", raw)
	}
	// A missing file refuses by name — the wizard stays the one surface
	// allowed to create it (the endpointsPinSelection rule, mirrored).
	empty := t.TempDir()
	if _, err := endpointsSetInstance(empty, "harness"); err == nil ||
		!strings.Contains(err.Error(), filepath.Join(empty, "endpoints.json")) {
		t.Errorf("missing file must refuse naming the path: %v", err)
	}
	// A malformed file is refused, never partially patched.
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "endpoints.json"), []byte(`{"instance":"harness","endpoints":{"a":{}}}`), 0o644); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if _, err := endpointsSetInstance(bad, "harness"); err == nil {
		t.Errorf("malformed file must be refused before any write")
	}
}
