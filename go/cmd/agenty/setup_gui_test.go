package main

// LOCA-51: unit tests for the wizard's GUI face. Everything here runs
// against a throwaway HOME with stubbed probes — the same hermetic rule as
// the rest of the suite (DESIGN.md): no live daemon, no real config, no
// network. The point of these checks is the seam's contract: the browser
// face validates through the CLI's own primitives, refuses with the
// engine's message, writes nothing on refusal, and never renders a secret.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wizRun is a setupRun over a throwaway HOME, with stubbed probes: the real
// fetchModels/boardFetch would reach the network, and the suite must not.
func wizRun(t *testing.T) (*setupRun, string) {
	t.Helper()
	home := t.TempDir()
	// LOCA-76: align the environment with the throwaway HOME. The endpoint
	// registry (agentsConfDir) resolves through the env — without this a
	// unit test would read and pin the REAL ~/.config/agenty (the leak this
	// fix exists for: a pre-LOCA-76 run re-marshalled the live registry).
	t.Setenv("HOME", home)
	conf := filepath.Join(home, ".config", "agenty")
	state := filepath.Join(home, ".local", "state", "agenty")
	for _, d := range []string{conf, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := &setupRun{
		home:        home,
		statePath:   setupStatePath(home),
		mcpPath:     filepath.Join(conf, "mcp-keep.json"),
		mapPath:     filepath.Join(conf, "paca-projects.json"),
		watchConf:   filepath.Join(conf, "watch.conf"),
		panelConf:   filepath.Join(conf, "panel.conf"),
		state:       newSetupState(),
		fetchModels: func(url string) string { return "" },
		boardGet:    func(apiURL, key, agent string) (int, []boardItem, error) { return 200, nil, nil },
	}
	return c, conf
}

func wizStep(t *testing.T, name string) setupStep {
	t.Helper()
	for _, s := range setupStepCatalog() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("catalog has no step %q", name)
	return setupStep{}
}

// TestSetupApplyEngineRefusal pins the refusal contract in both worlds: the
// override world refuses an unreachable URL with the engine's own message;
// the registry world refuses a pick against a missing endpoints.json —
// naming the path, never silently seeding it (LOCA-76).
func TestSetupApplyEngineRefusal(t *testing.T) {
	c, _ := wizRun(t)
	s := wizStep(t, "engine")

	// --- override world: AGENTY_VLLM_URL set, the registry is never read
	t.Setenv("AGENTY_VLLM_URL", "http://127.0.0.1:9")
	err := setupApplyAnswers(c, s, map[string]string{"url": "http://127.0.0.1:1"})
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("unreachable engine must refuse with 'unreachable', got: %v", err)
	}
	if c.state.Steps["engine"].Status != "" {
		t.Fatalf("a refused step must record nothing, got %q", c.state.Steps["engine"].Status)
	}
	if _, err := os.Stat(c.statePath); err == nil {
		t.Fatal("a refused step must not write the state file")
	}

	// --- registry world, missing file: the refusal names the path
	t.Setenv("AGENTY_VLLM_URL", "")
	err = setupApplyAnswers(c, s, map[string]string{"endpoint": "whatever"})
	if err == nil || !strings.Contains(err.Error(), "endpoints.json") {
		t.Fatalf("a missing registry must refuse naming endpoints.json, got: %v", err)
	}
	if c.state.Steps["engine"].Status != "" {
		t.Fatalf("a refused pick must record nothing, got %q", c.state.Steps["engine"].Status)
	}
}

// TestSetupApplyEngineRecords pins the success path in both worlds: the
// override world probes and records url+model (the LOCA-51 contract); the
// registry world pins the picked endpoint through the shared write path —
// the pin swaps only "selected" in endpoints.json (LOCA-76).
func TestSetupApplyEngineRecords(t *testing.T) {
	s := wizStep(t, "engine")

	// --- override world: the stubbed probe decides, the model is recorded
	c, _ := wizRun(t)
	t.Setenv("AGENTY_VLLM_URL", "http://127.0.0.1:9")
	c.fetchModels = func(url string) string {
		return `{"data":[{"id":"fixture-a","max_model_len":8192},{"id":"fixture-b"}]}`
	}
	if err := setupApplyAnswers(c, s, map[string]string{
		"url": "http://127.0.0.1:9", "model": "fixture-b"}); err != nil {
		t.Fatal(err)
	}
	e := c.state.Steps["engine"]
	if e.Status != "done" || e.Answers["url"] != "http://127.0.0.1:9" || e.Answers["model"] != "fixture-b" {
		t.Fatalf("engine step recorded wrong: %+v", e)
	}
	// an unserved model refuses even when the engine answers.
	c2, _ := wizRun(t)
	t.Setenv("AGENTY_VLLM_URL", "http://127.0.0.1:9")
	c2.fetchModels = c.fetchModels
	if err := setupApplyAnswers(c2, s, map[string]string{
		"url": "http://127.0.0.1:9", "model": "nope"}); err == nil ||
		!strings.Contains(err.Error(), "not served") {
		t.Fatalf("unserved model must refuse, got: %v", err)
	}

	// --- registry world: a live stub endpoint, picked through the pin
	t.Setenv("AGENTY_VLLM_URL", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-served"}]}`))
	}))
	defer srv.Close()
	c3, conf := wizRun(t)
	fixture := fmt.Sprintf(`{
  "$schema-note": "test fixture",
  "candidates": ["fixture-a"],
  "selected": "",
  "endpoints": {
    "fixture-a": {"name": "Fixture A", "flavor": "vllm", "base_url": %q, "api_key_env": "", "model": ""}
  }
}`, srv.URL)
	if err := os.WriteFile(filepath.Join(conf, "endpoints.json"), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setupApplyAnswers(c3, s, map[string]string{"endpoint": "fixture-a"}); err != nil {
		t.Fatal(err)
	}
	e3 := c3.state.Steps["engine"]
	if e3.Status != "done" || e3.Answers["endpoint"] != "fixture-a" {
		t.Fatalf("the registry world must record the pinned endpoint, got %+v", e3)
	}
	data, _ := os.ReadFile(filepath.Join(conf, "endpoints.json"))
	if !strings.Contains(string(data), `"selected": "fixture-a"`) {
		t.Fatalf("the pin must swap selected in endpoints.json, got: %s", data)
	}
}

// TestSetupApplyWatcherKnobs pins the knob path: the panel's own catalog and
// validation decide, a write leaves a tagged backup, and an invalid value
// writes nothing (smoke w10's rule, over the API).
func TestSetupApplyWatcherKnobs(t *testing.T) {
	c, conf := wizRun(t)
	seed := "WATCH_POLL=20\nWATCH_SCAN_DIRS=\"$HOME/work\"\n"
	if err := os.WriteFile(c.watchConf, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	s := wizStep(t, "watcher")
	if err := setupApplyAnswers(c, s, map[string]string{"WATCH_POLL": "abc"}); err == nil ||
		!strings.Contains(err.Error(), "wants an integer") {
		t.Fatalf("invalid knob must refuse with the panel's message, got: %v", err)
	}
	if b, _ := os.ReadFile(c.watchConf); string(b) != seed {
		t.Fatal("a refused knob write must leave the file byte-identical")
	}
	if err := setupApplyAnswers(c, s, map[string]string{"BOGUS_KNOB": "1"}); err == nil ||
		!strings.Contains(err.Error(), "not a known") {
		t.Fatalf("unknown knob must refuse, got: %v", err)
	}
	if err := setupApplyAnswers(c, s, map[string]string{"WATCH_POLL": "30"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(c.watchConf)
	if !strings.Contains(string(b), "WATCH_POLL=30") {
		t.Fatalf("valid knob must land in the file: %s", b)
	}
	entries, _ := os.ReadDir(conf)
	found := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "watch.conf.bak-pre-wizard-") {
			found = true
		}
	}
	if !found {
		t.Fatal("a wizard write must leave a .bak-pre-wizard-* backup")
	}
}

// TestSetupApplyDesignBlank pins the masked-entry contract: a blank token
// keeps an existing usable one (step done, no file touched) and skips when
// there is nothing to keep — a placeholder is not a credential.
func TestSetupApplyDesignBlank(t *testing.T) {
	c, _ := wizRun(t)
	s := wizStep(t, "design")
	if err := setupApplyAnswers(c, s, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if c.state.Steps["design"].Status != "skipped" {
		t.Fatalf("blank token with nothing to keep must skip, got %q", c.state.Steps["design"].Status)
	}
	// a placeholder token in the file is not usable — still skips.
	ph := `{"mcpServers":{"doop":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"<REPLACE_ME:DOOP_TOKEN>"}}}}`
	if err := os.WriteFile(c.mcpPath, []byte(ph), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setupApplyAnswers(c, s, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if c.state.Steps["design"].Status != "skipped" {
		t.Fatalf("a placeholder token must not count as kept, got %q", c.state.Steps["design"].Status)
	}
	// a real token keeps: done, and the file is untouched by a blank answer.
	real := `{"mcpServers":{"doop":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"doop-real-token"}}}}`
	before, _ := os.ReadFile(c.mcpPath)
	if err := os.WriteFile(c.mcpPath, []byte(real), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ = os.ReadFile(c.mcpPath)
	if err := setupApplyAnswers(c, s, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if c.state.Steps["design"].Status != "done" {
		t.Fatalf("blank token with a usable one must keep, got %q", c.state.Steps["design"].Status)
	}
	if after, _ := os.ReadFile(c.mcpPath); string(after) != string(before) {
		t.Fatal("a keeping answer must not rewrite mcp-keep.json")
	}
}

// TestSetupWizardDocNoSecrets pins the API's secret contract: the doc's
// board fields come down secret-free (empty value, "currently set" hint),
// and the serialized doc never carries the stored key.
func TestSetupWizardDocNoSecrets(t *testing.T) {
	c, _ := wizRun(t)
	mcp := `{"mcpServers":{"paca":{"command":"paca","args":[],"env":{"PACA_API_KEY":"paca-secret-key-123","PACA_API_URL":"http://127.0.0.1:8002","PACA_AGENT_ID":"agent-x"}}}}`
	if err := os.WriteFile(c.mcpPath, []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
	steps := setupStepCatalog()
	doc := setupWizardDoc(c, steps, "board")
	fields, _ := doc["fields"].([]setupField)
	for _, f := range fields {
		if f.Secret && f.Value != "" {
			t.Fatalf("secret field %q must not carry a value", f.Key)
		}
	}
	blob, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "paca-secret-key-123") {
		t.Fatal("the wizard doc must never carry a stored secret")
	}
}

// TestSetupWizardDocFresh pins the fresh-state document: the whole catalog,
// the cursor at step 1, and no fields for the input-less welcome step.
func TestSetupWizardDocFresh(t *testing.T) {
	c, _ := wizRun(t)
	steps := setupStepCatalog()
	doc := setupWizardDoc(c, steps, "")
	if doc["total"] != 8 || doc["current"] != "welcome" || doc["view"] != "welcome" {
		t.Fatalf("fresh doc wrong: %+v", doc)
	}
	if f, ok := doc["fields"].([]setupField); ok && len(f) != 0 {
		t.Fatalf("welcome carries no fields, got %d", len(f))
	}
	// after a skip the cursor moves on.
	if err := setupSkipStep(c, wizStep(t, "welcome")); err != nil {
		t.Fatal(err)
	}
	doc = setupWizardDoc(c, steps, "")
	if doc["current"] != "engine" {
		t.Fatalf("cursor must move past a skipped step, got %v", doc["current"])
	}
}

// TestSetupWizardDocEntry pins the settings-menu entry card's data (doop
// frame 12): four status rows read from the state file alone — the same file
// the engine writes, no second status source. A fresh install counts engine,
// board and design as unset (the watcher's defaults are a valid state, not a
// gap); configuring the engine drops it out of the count; the resume
// pointer names the step the run stopped at.
func TestSetupWizardDocEntry(t *testing.T) {
	c, _ := wizRun(t)
	steps := setupStepCatalog()
	entry := setupWizardDoc(c, steps, "")["entry"].(setupEntry)
	if len(entry.Rows) != 4 {
		t.Fatalf("entry card carries four rows, got %d", len(entry.Rows))
	}
	byKey := map[string]setupEntryRow{}
	for _, r := range entry.Rows {
		byKey[r.Key] = r
	}
	if byKey["board"].Badge != "missing" || byKey["board"].Tone != "danger" {
		t.Fatalf("a fresh install must show the board key as missing/danger: %+v", byKey["board"])
	}
	if byKey["design"].Badge != "not set" || byKey["watcher"].Badge != "defaults" {
		t.Fatalf("design and watcher rows wrong on a fresh install: %+v %+v", byKey["design"], byKey["watcher"])
	}
	if entry.Unset != 3 {
		t.Fatalf("fresh install: engine+board+design unset, got %d", entry.Unset)
	}
	if entry.Resume == "" || !strings.Contains(entry.Resume, "step 1 of 8") {
		t.Fatalf("resume pointer must name the first step, got %q", entry.Resume)
	}
	// configure the engine: the row goes ok with its values and the count drops.
	c.state.Steps["engine"] = setupStepState{Status: "done", Answers: map[string]string{
		"url": "http://localhost:8000", "model": "qwen4-35b-a3b-nvfp4"}}
	entry = setupWizardDoc(c, steps, "")["entry"].(setupEntry)
	byKey = map[string]setupEntryRow{}
	for _, r := range entry.Rows {
		byKey[r.Key] = r
	}
	if byKey["engine"].Badge != "ok" || !strings.Contains(byKey["engine"].Value, "localhost:8000") {
		t.Fatalf("a configured engine row must read ok with its values: %+v", byKey["engine"])
	}
	if entry.Unset != 2 {
		t.Fatalf("configuring the engine must drop the unset count to 2, got %d", entry.Unset)
	}
	// the resume pointer follows the cursor: welcome and engine done puts it
	// at the agent step (LOCA-69 — 3 of 8).
	c.state.Steps["welcome"] = setupStepState{Status: "done"}
	if e := setupWizardDoc(c, steps, "")["entry"].(setupEntry); !strings.Contains(e.Resume, "step 3 of 8") {
		t.Fatalf("resume pointer must follow the cursor, got %q", e.Resume)
	}
}

// TestGuiDisplayPresent pins the headless test --gui and [g] both gate on.
func TestGuiDisplayPresent(t *testing.T) {
	os.Unsetenv("DISPLAY")
	os.Unsetenv("WAYLAND_DISPLAY")
	if guiDisplayPresent() {
		t.Fatal("no display env must read as headless")
	}
	t.Setenv("DISPLAY", ":0")
	if !guiDisplayPresent() {
		t.Fatal("DISPLAY set must read as headful")
	}
}
