package main

// LOCA-110: unit tests for the engine step's instance-source choice — the
// config-stage question the story asks for (docs/PLAN-cloud-llm-toggle.md §4
// wizard paragraph; design frame 33 on the doop canvas). Everything runs
// against a throwaway HOME with stubbed probes: no live daemon, no real
// config, no network (the hermetic rule). The checks pin the acceptance
// criteria: the choice is the step's FIRST question on both faces; picking
// subscription writes instance: harness through the shared writer (the
// wizard seeds endpoints.json when missing — the one surface allowed to
// create it); picking endpoint runs today's catalog flow; a resumed wizard
// re-asks nothing already answered; --yes never writes a guess.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdout runs fn with os.Stdout redirected and returns what printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	rp, wp, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wp
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(rp)
		done <- string(b)
	}()
	fn()
	wp.Close()
	os.Stdout = old
	return <-done
}

// wizEngineRun drives the terminal engine step over a PTY-free stdin.
func wizEngineRun(t *testing.T, c *setupRun, input string) (string, error) {
	t.Helper()
	c.in = bufio.NewReader(strings.NewReader(input))
	var err error
	out := captureStdout(t, func() { err = stepEngineEndpointRun(c, wizStep(t, "engine")) })
	return out, err
}

// TestWizardInstanceChoiceSubscription pins the subscription face: both
// option cards render with their plain-language meanings as the step's first
// question; picking it explains the consequences, writes instance: harness
// through the shared writer (seeding the file — the wizard's create right),
// records the step, and leaves the catalog waiting dimmed beneath.
func TestWizardInstanceChoiceSubscription(t *testing.T) {
	c, conf := wizRun(t)
	out, err := wizEngineRun(t, c, "2\n")
	if err != nil {
		t.Fatalf("subscription pick must finish the step, got: %v", err)
	}
	for _, want := range []string{
		instanceCardEndpointTitle, instanceCardHarnessTitle,
		instanceCardEndpointMeaning, instanceCardHarnessMeaning,
		"(default)", "(opt-in)", instanceHarnessConsequences,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output must carry %q, got:\n%s", want, out)
		}
	}
	data, rerr := os.ReadFile(filepath.Join(conf, "endpoints.json"))
	if rerr != nil {
		t.Fatalf("the wizard seeds the file it writes: %v", rerr)
	}
	if !strings.Contains(string(data), `"instance": "harness"`) {
		t.Fatalf("subscription must write instance: harness, got: %s", data)
	}
	if strings.Contains(string(data), `"selected"`) {
		t.Fatalf("the switch never writes a pin: %s", data)
	}
	if !strings.Contains(out, "switch back") {
		t.Fatalf("the idle catalog carries the resume note, got:\n%s", out)
	}
	e := c.state.Steps["engine"]
	if e.Status != "done" || e.Answers["instance"] != instanceHarness {
		t.Fatalf("the step records the choice, got %+v", e)
	}
}

// TestWizardInstanceChoiceResume pins the resume contract: a recorded
// choice is never re-asked, on either face of the world.
func TestWizardInstanceChoiceResume(t *testing.T) {
	// --- recorded harness: no question, the mode stands
	c, conf := wizRun(t)
	c.state.Steps["engine"] = setupStepState{Status: "done",
		Answers: map[string]string{"instance": instanceHarness}}
	out, err := wizEngineRun(t, c, "q\n")
	if errors.Is(err, errSetupQuit) {
		t.Fatal("a recorded choice must not be re-asked (the run quit on the prompt)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Instance source [") {
		t.Fatalf("the recorded choice must not be re-asked, got:\n%s", out)
	}
	data, _ := os.ReadFile(filepath.Join(conf, "endpoints.json"))
	if !strings.Contains(string(data), `"instance": "harness"`) {
		t.Fatalf("the recorded mode stands in the file, got: %s", data)
	}

	// --- recorded endpoint pick: no question, today's pin path re-validates
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-served"}]}`))
	}))
	defer srv.Close()
	c2, conf2 := wizRun(t)
	fixture := fmt.Sprintf(`{
  "candidates": ["fixture-a"],
  "selected": "",
  "endpoints": {
    "fixture-a": {"name": "Fixture A", "flavor": "vllm", "base_url": %q, "api_key_env": "", "model": ""}
  }
}`, srv.URL)
	if err := os.WriteFile(filepath.Join(conf2, "endpoints.json"), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	c2.state.Steps["engine"] = setupStepState{Status: "done",
		Answers: map[string]string{"instance": instanceEndpoint, "endpoint": "fixture-a"}}
	// The recorded pick is the catalog's DEFAULT (today's contract) — the
	// pick loop still asks, Enter takes it; a re-asked choice would consume
	// this line and quit on EOF instead, which the check below catches.
	out2, err := wizEngineRun(t, c2, "\n")
	if errors.Is(err, errSetupQuit) {
		t.Fatal("a recorded pick must not be re-asked (the run quit on the prompt)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "Instance source [") {
		t.Fatalf("the recorded pick must not be re-asked, got:\n%s", out2)
	}
	if !strings.Contains(out2, "Endpoint OK: fixture-a") {
		t.Fatalf("the recorded pick re-pins through the pin path, got:\n%s", out2)
	}
}

// TestWizardInstanceChoiceYes pins the unattended face: it never writes a
// guess — a recorded garbage answer is a live refusal naming the accepted
// ones, and the endpoint default is the documented parity default, never a
// fabricated subscription.
func TestWizardInstanceChoiceYes(t *testing.T) {
	// --- recorded garbage: refusal, nothing written, nothing recorded
	c, conf := wizRun(t)
	c.yes = true
	c.state.Steps["engine"] = setupStepState{Answers: map[string]string{"instance": "cloud"}}
	out, err := wizEngineRun(t, c, "")
	if err == nil || !strings.Contains(err.Error(), "accepted: endpoint, harness") {
		t.Fatalf("an invalid recorded answer must refuse naming the accepted ones, got: %v", err)
	}
	if c.state.Steps["engine"].Status != "" {
		t.Fatalf("a refusal records nothing, got %+v", c.state.Steps["engine"])
	}
	if _, serr := os.Stat(filepath.Join(conf, "endpoints.json")); serr == nil {
		t.Fatal("a refusal writes nothing — not even the file")
	}
	_ = out

	// --- recorded harness, no file yet: the wizard's create right applies
	// under --yes too (the shared writer's missing-file refusal belongs to
	// the CLI and the panel).
	c2, conf2 := wizRun(t)
	c2.yes = true
	c2.state.Steps["engine"] = setupStepState{Answers: map[string]string{"instance": instanceHarness}}
	if _, err := wizEngineRun(t, c2, ""); err != nil {
		t.Fatal(err)
	}
	data, rerr := os.ReadFile(filepath.Join(conf2, "endpoints.json"))
	if rerr != nil || !strings.Contains(string(data), `"instance": "harness"`) {
		t.Fatalf("--yes honors a recorded subscription through the wizard's create right: %v / %s", rerr, data)
	}

	// --- nothing recorded, live catalog: today's --yes endpoint flow, the
	// parity default recorded with it (never a fabricated subscription).
	c3, conf3 := wizRun(t)
	c3.yes = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-served"}]}`))
	}))
	defer srv.Close()
	fixture := fmt.Sprintf(`{
  "candidates": ["fixture-a"],
  "selected": "",
  "endpoints": {
    "fixture-a": {"name": "Fixture A", "flavor": "vllm", "base_url": %q, "api_key_env": "", "model": ""}
  }
}`, srv.URL)
	if err := os.WriteFile(filepath.Join(conf3, "endpoints.json"), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	out3, err := wizEngineRun(t, c3, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out3, instanceCardEndpointTitle) {
		t.Fatalf("--yes asks nothing, got:\n%s", out3)
	}
	e3 := c3.state.Steps["engine"]
	if e3.Status != "done" || e3.Answers["endpoint"] != "fixture-a" || e3.Answers["instance"] != instanceEndpoint {
		t.Fatalf("--yes endpoint flow records the pick and the parity default, got %+v", e3)
	}
}

// TestWizardInstanceChoiceEndpointFlow pins that picking endpoint is today's
// catalog flow: the same catalog banner, the same pick prompt, the same
// pin outcome — with the choice recorded alongside the pick.
func TestWizardInstanceChoiceEndpointFlow(t *testing.T) {
	c, conf := wizRun(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-served"}]}`))
	}))
	defer srv.Close()
	fixture := fmt.Sprintf(`{
  "candidates": ["fixture-a"],
  "selected": "",
  "endpoints": {
    "fixture-a": {"name": "Fixture A", "flavor": "vllm", "base_url": %q, "api_key_env": "", "model": ""}
  }
}`, srv.URL)
	if err := os.WriteFile(filepath.Join(conf, "endpoints.json"), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := wizEngineRun(t, c, "1\n1\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Registered endpoints (reachability checked live):",
		"Pick endpoint [Enter = ",
		"Endpoint OK: fixture-a",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("today's catalog flow must run unchanged, want %q, got:\n%s", want, out)
		}
	}
	e := c.state.Steps["engine"]
	if e.Status != "done" || e.Answers["endpoint"] != "fixture-a" || e.Answers["instance"] != instanceEndpoint {
		t.Fatalf("the endpoint path records the pick and the choice, got %+v", e)
	}
}

// TestWizardInstanceChoiceGUI pins the GUI twin: the field family leads with
// the two-option choice, and the apply path writes through the shared writer
// with the same refusals as the CLI's.
func TestWizardInstanceChoiceGUI(t *testing.T) {
	c, conf := wizRun(t)
	s := wizStep(t, "engine")

	fields := setupStepFields(c, s)
	if len(fields) == 0 || fields[0].Key != "instance" {
		t.Fatalf("the choice is the step's first field, got %+v", fields)
	}
	f := fields[0]
	// LOCA-111: the browser face gives the choice its cards (frame 33) — the
	// field family carries the two option cards instead of a bare select.
	if f.Type != "instance" || len(f.Cards) != 2 {
		t.Fatalf("the field carries the two-card choice, got %+v", f)
	}
	if f.Cards[0].Value != instanceEndpoint || f.Cards[1].Value != instanceHarness {
		t.Fatalf("the cards carry the two equivalent answers, got %+v", f.Cards)
	}
	if f.Cards[0].Title != instanceCardEndpointTitle || f.Cards[1].Title != instanceCardHarnessTitle {
		t.Fatalf("the cards carry frame 33's wording, got %+v", f.Cards)
	}
	if f.Cards[0].Tag != "default" || f.Cards[1].Tag != "opt-in" {
		t.Fatalf("the cards mark default and opt-in, got %+v", f.Cards)
	}
	if f.Value != instanceEndpoint {
		t.Fatalf("the field starts at the parity default, got %q", f.Value)
	}

	// --- subscription: writes through the shared writer, seeds when missing
	if err := setupApplyAnswers(c, s, map[string]string{"instance": instanceHarness}); err != nil {
		t.Fatal(err)
	}
	data, rerr := os.ReadFile(filepath.Join(conf, "endpoints.json"))
	if rerr != nil || !strings.Contains(string(data), `"instance": "harness"`) {
		t.Fatalf("the GUI twin writes instance: harness, %v / %s", rerr, data)
	}
	if c.state.Steps["engine"].Answers["instance"] != instanceHarness {
		t.Fatalf("the step records the choice, got %+v", c.state.Steps["engine"])
	}

	// --- unknown value: refusal naming the accepted ones
	c2, _ := wizRun(t)
	err := setupApplyAnswers(c2, s, map[string]string{"instance": "cloud"})
	if err == nil || !strings.Contains(err.Error(), "accepted: endpoint, harness") {
		t.Fatalf("an unknown instance must refuse naming the accepted ones, got: %v", err)
	}

	// --- endpoint pick: today's pin path, the choice recorded with it
	c3, conf3 := wizRun(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture-served"}]}`))
	}))
	defer srv.Close()
	fixture, _ := json.Marshal(map[string]any{
		"candidates": []string{"fixture-a"},
		"endpoints": map[string]any{
			"fixture-a": map[string]any{"name": "Fixture A", "flavor": "vllm",
				"base_url": srv.URL, "api_key_env": "", "model": ""},
		},
	})
	if err := os.WriteFile(filepath.Join(conf3, "endpoints.json"), fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setupApplyAnswers(c3, s, map[string]string{
		"instance": instanceEndpoint, "endpoint": "fixture-a"}); err != nil {
		t.Fatal(err)
	}
	e3 := c3.state.Steps["engine"]
	if e3.Answers["endpoint"] != "fixture-a" || e3.Answers["instance"] != instanceEndpoint {
		t.Fatalf("the endpoint path records pick + choice, got %+v", e3)
	}
}
