package main

// LOCA-111: unit tests for the instance-source faces (docs/PLAN-cloud-llm-
// toggle.md §4 panel/Web UI paragraph; doop canvas frames 34/35). The
// Endpoints API is the one read/write face both browser screens use:
// GET /api/endpoints exposes the mode, POST /api/endpoints/instance switches
// through the SAME shared writer the CLI uses (endpointsSetInstance,
// LOCA-106) with the CLI's refusals (LOCA-109) — an unknown value refuses
// naming the accepted ones, a missing registry refuses by name — and the
// answer the screens re-render from is the server's own reloaded document,
// never a client guess. Hermetic: throwaway config dirs, no probes, no
// daemon, no live config.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeInstanceFixture seeds a registry the way the shipped template does:
// two endpoints, a candidate order and a pin — the shape a mode switch must
// leave untouched (PLAN §5: the switch never rewrites the catalog).
func writeInstanceFixture(t *testing.T, dir, instance string) {
	t.Helper()
	fixture := map[string]any{
		"$schema-note": "fixture — LOCA-111 instance source faces",
		"candidates":   []string{"local-vllm", "spark-gateway"},
		"selected":     "local-vllm",
		"endpoints": map[string]any{
			"local-vllm": map[string]any{
				"name": "Local vLLM", "flavor": "vllm",
				"base_url": "http://127.0.0.1:9", "api_key_env": "", "model": "",
			},
			"spark-gateway": map[string]any{
				"name": "Spark gateway", "flavor": "openai",
				"base_url": "https://gw.internal.example/v1", "api_key_env": "AGENTY_LLM_API_KEY", "model": "",
			},
		},
	}
	if instance != "" {
		fixture["instance"] = instance
	}
	raw, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "endpoints.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// postInstance drives POST /api/endpoints/instance through the handler.
func postInstance(t *testing.T, p *panel, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/endpoints/instance", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.handleEndpointsInstance(rec, req)
	return rec
}

func instanceDoc(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("the answer is not JSON: %v — %s", err, rec.Body.String())
	}
	return doc
}

// TestPanelInstanceSourceAPISwitch pins the switch face: the POST writes
// through the shared writer and answers with the reloaded document, so both
// screens re-render from the server's answer; the catalog, its pin and the
// candidate order survive the switch untouched and switching back is
// lossless (PLAN §5).
func TestPanelInstanceSourceAPISwitch(t *testing.T) {
	dir := t.TempDir()
	writeInstanceFixture(t, dir, instanceEndpoint)
	p := &panel{confDir: dir}

	// GET exposes the mode on the document the screens already read.
	rec := httptest.NewRecorder()
	p.handleEndpointsGet(rec, httptest.NewRequest(http.MethodGet, "/api/endpoints", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/endpoints: %d", rec.Code)
	}
	if doc := instanceDoc(t, rec); doc["instance"] != instanceEndpoint {
		t.Fatalf("GET must expose the mode, got %v", doc["instance"])
	}

	// --- switch to harness: the shared writer + the re-rendered document.
	rec = postInstance(t, p, map[string]any{"instance": instanceHarness})
	if rec.Code != http.StatusOK {
		t.Fatalf("switch to harness: %d — %s", rec.Code, rec.Body.String())
	}
	if doc := instanceDoc(t, rec); doc["instance"] != instanceHarness {
		t.Fatalf("the answer re-renders from the new mode, got %v", doc["instance"])
	}
	raw, err := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if top["instance"] != instanceHarness {
		t.Fatalf("the file carries the new mode, got %v", top["instance"])
	}
	if top["selected"] != "local-vllm" {
		t.Fatalf("the pin survives the switch, got %v", top["selected"])
	}
	cands, _ := top["candidates"].([]any)
	if len(cands) != 2 || cands[0] != "local-vllm" || cands[1] != "spark-gateway" {
		t.Fatalf("the candidate order survives the switch, got %v", top["candidates"])
	}
	if eps, _ := top["endpoints"].(map[string]any); len(eps) != 2 {
		t.Fatalf("the catalog survives the switch, got %v", top["endpoints"])
	}

	// --- switching back is lossless.
	rec = postInstance(t, p, map[string]any{"instance": instanceEndpoint})
	if rec.Code != http.StatusOK {
		t.Fatalf("switch back: %d — %s", rec.Code, rec.Body.String())
	}
	if doc := instanceDoc(t, rec); doc["instance"] != instanceEndpoint {
		t.Fatalf("switching back re-renders endpoint mode, got %v", doc["instance"])
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if !strings.Contains(string(raw), `"selected": "local-vllm"`) {
		t.Fatalf("switching back must be lossless: %s", raw)
	}
}

// TestPanelInstanceSourceRoute pins that the switch is WIRED and guarded:
// the route exists on the served mux behind the same auth guard as its
// siblings — an unauthenticated POST is a 401, never a 404 (an unwired route
// would be a missing face; an unguarded one a hole).
func TestPanelInstanceSourceRoute(t *testing.T) {
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	srv := httptest.NewServer(p.routes())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/endpoints/instance",
		"application/json", strings.NewReader(`{"instance":"harness"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the switch route must sit behind the auth guard, got %d", resp.StatusCode)
	}
}

// TestPanelInstanceSourceAPIRefusals pins the refusal parity with the CLI
// (LOCA-109): an unknown value refuses naming the accepted ones and writes
// nothing; a missing registry refuses by name — the wizard stays the one
// surface allowed to create endpoints.json.
func TestPanelInstanceSourceAPIRefusals(t *testing.T) {
	dir := t.TempDir()
	writeInstanceFixture(t, dir, "")
	p := &panel{confDir: dir}

	rec := postInstance(t, p, map[string]any{"instance": "cloud"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown value must refuse, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "accepted: endpoint, harness") {
		t.Fatalf("the refusal must name the accepted ones, got %s", rec.Body.String())
	}
	raw, rerr := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	var top map[string]any
	_ = json.Unmarshal(raw, &top)
	if top["instance"] != nil {
		t.Fatalf("a refusal writes nothing, got %v", top["instance"])
	}

	// --- missing registry: the refusal names the path.
	empty := t.TempDir()
	p2 := &panel{confDir: empty}
	rec = postInstance(t, p2, map[string]any{"instance": instanceHarness})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing registry must refuse, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), filepath.Join(empty, "endpoints.json")) {
		t.Fatalf("the refusal must name the path, got %s", rec.Body.String())
	}
}
