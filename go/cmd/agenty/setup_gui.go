package main

// LOCA-51: the GUI face of the setup wizard (docs/PLAN-config-wizard.md §5–6).
//
// The seam, in one paragraph: the CLI's step runners are the INTERACTIVE
// input face — they ask, re-ask and print; this file is the PROGRAMMATIC
// input face — the browser submits an answer object once and the same
// validators and appliers decide. Both faces compose the same primitives (the
// engine probe, parseModels/modelsServed, boardFetch/boardApplyMCP,
// doopApplyMCP, validateKnobValue/setConfValueTag, the atomic tagged writes)
// and write the same state file under the same lock, so neither face owns
// config logic and neither can drift from the other: the HTTP layer
// (panel_setup.go) stays thin by construction — it decodes JSON, calls
// setupApplyAnswers and serializes state, nothing else.
//
// Secrets keep the CLI contract here too: the state file never carries a
// credential (pinned by the LOCA-49 unit test), the board key and doop token
// go only to mcp-keep.json at mode 600 with a .bak-pre-wizard-* backup, and
// the API never renders a stored secret back — a secret field comes down with
// an empty value and a "currently set" hint instead.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// the field schema the browser screen renders from
// ---------------------------------------------------------------------------

// setupField is one input of a step, as the wizard screen renders it. Type
// drives the control: text | password | select | knobs | mapping | agents. A
// secret field never carries its value — Value stays empty and Hint says
// whether a credential is already set (the CLI's masked-entry contract, in
// GUI form).
type setupField struct {
	Key          string         `json:"key"`
	Label        string         `json:"label"`
	Type         string         `json:"type"`
	Hint         string         `json:"hint,omitempty"`
	Value        string         `json:"value,omitempty"`
	Options      []string       `json:"options,omitempty"`
	Secret       bool           `json:"secret,omitempty"`
	Choices      []agentRow     `json:"choices,omitempty"`       // "agents" type (LOCA-69)
	EndpointRows []endpointRow  `json:"endpoint_rows,omitempty"` // "endpoints" type (LOCA-76)
	Cards        []instanceCard `json:"cards,omitempty"`         // "instance" type (LOCA-111)
}

// instanceCard is one option of the wizard's two-card choice (LOCA-111,
// design frame 33): the value written, the card's title and its one-paragraph
// meaning, and the tag the terminal wizard marks it with ("default" /
// "opt-in"). The wording is single-sourced from the terminal wizard's
// constants (setup_endpoints.go), so the browser face and the terminal face
// can never show different words for the same choice.
type instanceCard struct {
	Value   string `json:"value"`
	Title   string `json:"title"`
	Meaning string `json:"meaning"`
	Tag     string `json:"tag,omitempty"`
}

// setHint is the "already set, blank keeps it" voice of a secret field.
func setHint(set bool, keep, ask string) string {
	if set {
		return keep
	}
	return ask
}

// firstAnswer is the GUI's slice of the CLI default chain: recorded answer,
// then the live config value, then the given fallback. A submitted answer
// always wins over all three (the caller applies that last).
func firstAnswer(recorded map[string]string, key, live, fallback string) string {
	if v := recorded[key]; v != "" {
		return v
	}
	if live != "" {
		return live
	}
	return fallback
}

// setupStepFields is the input schema of one step: recorded answers win (the
// reconfigure default chain the CLI runners use), then the live config files,
// then the catalog defaults.
func setupStepFields(c *setupRun, s setupStep) []setupField {
	recorded := c.state.Steps[s.Name].Answers
	switch s.Name {
	case "engine":
		// LOCA-76: endpoint-aware — the AGENTY_VLLM_URL override keeps the
		// legacy URL+model fields; without it the step is the catalog's face
		// (doop frame 21): the pick from the registered endpoints plus the add
		// form, both rendered from the step's own view so the screen and the
		// CLI runner can never show different reach states.
		if os.Getenv("AGENTY_VLLM_URL") != "" {
			return []setupField{
				{Key: "url", Label: "vLLM URL", Type: "text",
					Value: engineDefaultURL(recorded, os.Getenv),
					Hint:  "probed live — the wizard refuses an unreachable URL"},
				{Key: "model", Label: "Model", Type: "select",
					Value: recorded["model"],
					Hint:  "the model the wrapper exports as AGENTY_MODEL — probe the URL for the served list"},
			}
		}
		view, err := endpointStepLoadView(agentsConfDir(), recorded)
		if err != nil {
			return []setupField{{Key: "endpoint", Label: "Endpoint", Type: "text",
				Hint: "the endpoint registry could not be loaded: " + err.Error()}}
		}
		return []setupField{
			// LOCA-110: the instance-source choice is the step's first question
			// on this face too; LOCA-111 gives it the browser face's own
			// rendering — the two option cards of frame 33, wording and tags
			// carried from the terminal wizard's constants.
			{Key: "instance", Label: "Instance source", Type: "instance",
				Value: firstAnswer(recorded, "instance", view.Instance, instanceEndpoint),
				Cards: []instanceCard{
					{Value: instanceEndpoint, Title: instanceCardEndpointTitle,
						Meaning: instanceCardEndpointMeaning, Tag: "default"},
					{Value: instanceHarness, Title: instanceCardHarnessTitle,
						Meaning: instanceCardHarnessMeaning, Tag: "opt-in"},
				}},
			{Key: "endpoint", Label: "Endpoint", Type: "endpoints",
				Value:        view.DefaultID,
				EndpointRows: view.Rows,
				Hint:         "the pick is pinned into endpoints.json — reachability is checked live; the first reachable candidate wins at resolve"},
			{Key: "add_id", Label: "Add — id", Type: "text",
				Hint: "add a new endpoint instead — id and base URL are required; validated live before it saves"},
			{Key: "add_name", Label: "Add — display name", Type: "text",
				Hint: "blank = the id"},
			{Key: "add_flavor", Label: "Add — flavor", Type: "select",
				Options: strings.Split(endpointFlavorNames(), ", "),
				Value:   "vllm"},
			{Key: "add_url", Label: "Add — base URL", Type: "text",
				Hint: "absolute http(s) URL"},
			{Key: "add_key_env", Label: "Add — key env var", Type: "text",
				Hint: "the env var holding the key — blank = none; never a credential value"},
			{Key: "add_model", Label: "Add — model pin", Type: "text",
				Hint: "blank = the engine default"},
		}
	case "agent":
		// LOCA-69: the catalog with live availability (doop frame 17). A
		// registry that will not load degrades to a hint carrying the error —
		// the step still renders, the pick simply cannot be made yet.
		view, err := agentStepLoadView(agentsConfDir(), recorded)
		if err != nil {
			return []setupField{{Key: "agent", Label: "Agent", Type: "agents",
				Hint: "the agent registry could not be loaded: " + err.Error()}}
		}
		return []setupField{{Key: "agent", Label: "Agent", Type: "agents",
			Value:   view.DefaultID,
			Choices: view.Rows,
			Hint:    "the pick is pinned into agents.json — availability is checked live; the first available candidate wins at resolve"}}
	case "board":
		key, agent, apiURL := mcpPacaValues(c.mcpPath)
		return []setupField{
			{Key: "api_url", Label: "Paca API URL", Type: "text",
				Value: firstAnswer(recorded, "api_url", apiURL, "http://127.0.0.1:8002")},
			{Key: "key", Label: "Paca API key", Type: "password", Secret: true,
				Hint: setHint(usableSecret(key),
					"currently set — leave blank to keep",
					"needed to read and update the board")},
			{Key: "agent", Label: "Paca agent id", Type: "text",
				Value: firstAnswer(recorded, "agent", agent, ""),
				Hint:  "the agent name the board sees"},
			{Key: "mapping", Label: "Project mapping", Type: "mapping",
				Hint: "JSON {repo dir: paca project} — leave blank to keep the current mapping"},
		}
	case "design":
		url, token := mcpDoopValues(c.mcpPath)
		return []setupField{
			{Key: "url", Label: "doop URL", Type: "text",
				Value: firstAnswer(recorded, "url", url, "")},
			{Key: "token", Label: "doop token", Type: "password", Secret: true,
				Hint: setHint(usableSecret(token),
					"currently set — leave blank to keep",
					"optional — blank skips the step")},
		}
	case "watcher":
		keys, _, err := confKeys(c.watchConf, watchKnobs)
		names := make([]string, 0, len(watchKnobs))
		for k := range watchKnobs {
			names = append(names, k)
		}
		sort.Strings(names)
		fields := make([]setupField, 0, len(names))
		for _, k := range names {
			spec := watchKnobs[k]
			val := spec.def
			if err == nil {
				if v, ok := keys[k]; ok && v.Value != "" {
					val = v.Value
				}
			}
			if a := recorded[k]; a != "" {
				val = a
			}
			fields = append(fields, setupField{Key: k, Label: k, Type: "knobs",
				Value: val, Hint: spec.doc})
		}
		return fields
	case "panel":
		keys, _, err := confKeys(c.panelConf, panelKnobs)
		port := panelKnobs["PANEL_PORT"].def
		bind := panelKnobs["PANEL_BIND"].def
		if err == nil {
			if v, ok := keys["PANEL_PORT"]; ok && v.Value != "" {
				port = v.Value
			}
			if v, ok := keys["PANEL_BIND"]; ok && v.Value != "" {
				bind = v.Value
			}
		}
		port = firstAnswer(recorded, "port", port, "")
		bind = firstAnswer(recorded, "bind", bind, "")
		return []setupField{
			{Key: "enable", Label: "Enable the panel service", Type: "select",
				Value: recorded["enable"], Options: []string{"no", "yes"},
				Hint: "agenty-panel.service — the wizard offers, systemctl decides"},
			{Key: "port", Label: "PANEL_PORT", Type: "text", Value: port,
				Hint: panelKnobs["PANEL_PORT"].doc},
			{Key: "bind", Label: "PANEL_BIND", Type: "text", Value: bind,
				Hint: panelKnobs["PANEL_BIND"].doc},
		}
	}
	return nil // welcome and finish carry no inputs
}

// ---------------------------------------------------------------------------
// the apply layer — validate, then write, through the CLI's own primitives
// ---------------------------------------------------------------------------

// setupApplyAnswers validates and applies one step's submitted answers and
// records the outcome. Every error it returns is a refusal: nothing was
// written (the step stays current, the files stay as they were).
func setupApplyAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	switch s.Name {
	case "welcome":
		return c.recordStep(s, "done", map[string]string{"mode": "guided"})
	case "engine":
		return applyEngineAnswers(c, s, answers)
	case "agent":
		return applyAgentAnswers(c, s, answers)
	case "board":
		return applyBoardAnswers(c, s, answers)
	case "design":
		return applyDesignAnswers(c, s, answers)
	case "watcher":
		return applyWatcherAnswers(c, s, answers)
	case "panel":
		return applyPanelAnswers(c, s, answers)
	case "finish":
		return applyFinishAnswers(c, s, answers)
	}
	return fmt.Errorf("unknown step '%s'", s.Name)
}

// setupSkipStep records a step skipped — the GUI's Skip button, the CLI's 's'.
func setupSkipStep(c *setupRun, s setupStep) error {
	return c.recordStep(s, "skipped", nil)
}

// applyEngineAnswers is the GUI's slice of the engine step — the same two
// worlds as the CLI runner (stepEngineRun): the override keeps the legacy
// URL+model contract, the registry world picks or adds through the shared
// write path (endpointsPinSelection — the one pin write).
func applyEngineAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	if os.Getenv("AGENTY_VLLM_URL") != "" {
		return applyEngineOverrideAnswers(c, s, answers)
	}
	confDir := agentsConfDir()
	recorded := c.state.Steps[s.Name].Answers
	view, err := endpointStepLoadView(confDir, recorded)
	if err != nil {
		return err // a broken registry is a refusal, not a guess
	}
	// LOCA-110: the instance-source choice is the step's first question here
	// too — the submitted answer wins, then the recorded one, then the live
	// config's value (a missing key reads endpoint, the parity contract). An
	// unknown answer refuses naming the accepted ones, the CLI's refusal.
	inst := strings.TrimSpace(answers["instance"])
	if inst == "" {
		inst = strings.TrimSpace(recorded["instance"])
	}
	if inst == "" {
		inst = view.Instance
	}
	if !endpointInstanceKnown(inst) {
		return fmt.Errorf("unknown instance %q (accepted: %s)", inst, endpointInstanceList())
	}
	if inst == instanceHarness {
		if _, werr := endpointInstanceWrite(confDir, c, s, inst); werr != nil {
			return werr
		}
		return nil
	}
	// The add form: an id or a base URL submitted turns the form in — the
	// flavor select always carries a default, so it can never trigger the
	// flow alone.
	addID := strings.TrimSpace(answers["add_id"])
	addURL := strings.TrimSpace(answers["add_url"])
	if addID != "" || addURL != "" {
		return applyEngineAdd(c, s, confDir, answers, addID, addURL, inst)
	}
	id := strings.TrimSpace(answers["endpoint"])
	if id == "" {
		id = recorded["endpoint"]
	}
	if !view.Configured {
		// the picker's own refusal voice — a missing endpoints.json is named,
		// never silently seeded by a pick.
		return fmt.Errorf("%s", view.refusal())
	}
	if id == "" {
		id = view.DefaultID
	}
	if id == "" {
		return fmt.Errorf("%s", view.refusal())
	}
	if view.rowByID(id) == nil {
		return fmt.Errorf("unknown endpoint id %q (known ids: %s)", id, view.knownIDs())
	}
	if _, err := endpointsPinSelection(confDir, id, true, os.Getenv, defaultEndpointProbe); err != nil {
		return err
	}
	return c.recordStep(s, "done", map[string]string{"endpoint": id, "instance": inst})
}

// applyEngineAdd is the GUI's add flow: shape gate with the registry parser's
// own patterns, duplicate check, live probe, then the add write and the pin —
// the wizard leaves the system configured, so the add selects what it added
// (the CLI's add-not-select contract belongs to `agenty endpoints add` alone).
func applyEngineAdd(c *setupRun, s setupStep, confDir string, answers map[string]string, addID, addURL, inst string) error {
	addName := strings.TrimSpace(answers["add_name"])
	addFlavor := strings.TrimSpace(answers["add_flavor"])
	if addFlavor == "" {
		addFlavor = "vllm"
	}
	addKeyEnv := strings.TrimSpace(answers["add_key_env"])
	addModel := strings.TrimSpace(answers["add_model"])
	if addName == "" {
		addName = addID // the CLI's contract: a name is optional, the id stands in
	}
	if err := endpointsAddShapeValidate(addID, addURL, addFlavor, addKeyEnv); err != nil {
		return err
	}
	view, err := endpointStepLoadView(confDir, c.state.Steps[s.Name].Answers)
	if err != nil {
		return err
	}
	if view.rowByID(addID) != nil {
		return fmt.Errorf("endpoint %q already exists (known ids: %s)", addID, view.knownIDs())
	}
	ep := endpointEntry{ID: addID, Name: addName, Flavor: addFlavor, BaseURL: addURL, APIKeyEnv: addKeyEnv, Model: addModel}
	if ok, why := endpointsUsable(ep, os.Getenv, defaultEndpointProbe); !ok {
		return fmt.Errorf("endpoint %q is not usable — %s", addID, why)
	}
	if err := endpointsAddWrite(confDir, ep); err != nil {
		return err
	}
	if _, err := endpointsPinSelection(confDir, addID, true, os.Getenv, defaultEndpointProbe); err != nil {
		return err
	}
	return c.recordStep(s, "done", map[string]string{"endpoint": addID, "instance": inst})
}

// applyEngineOverrideAnswers is the legacy URL+model contract — the
// escape-hatch world where AGENTY_VLLM_URL is set.
func applyEngineOverrideAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	recorded := c.state.Steps[s.Name].Answers
	url := strings.TrimSpace(answers["url"])
	if url == "" {
		url = engineDefaultURL(recorded, os.Getenv)
	}
	body := c.fetchModels(url)
	if body == "" {
		return fmt.Errorf("vLLM at %s is unreachable — start it or fix the URL", url)
	}
	models, err := parseModels(body)
	if err != nil {
		return fmt.Errorf("vLLM at %s answered an unreadable model list: %w", url, err)
	}
	if len(models) == 0 {
		return fmt.Errorf("vLLM at %s reports no models", url)
	}
	model := strings.TrimSpace(answers["model"])
	if model == "" {
		model = recorded["model"]
	}
	if model == "" {
		model = os.Getenv("AGENTY_MODEL")
	}
	if model == "" {
		model = defaultModelID(models)
	}
	if !modelsServed(models, model) {
		return fmt.Errorf("model '%s' is not served by the engine at %s", model, url)
	}
	return c.recordStep(s, "done", map[string]string{"url": url, "model": model})
}

// applyAgentAnswers is the GUI's slice of the agent step: the submitted pick
// wins, then the recorded answer, then the default chain (the same view the
// field rendered from). Every error is a refusal — agentsPinSelection has
// already validated registry membership and availability before anything is
// written, and the step records only on a successful pin.
func applyAgentAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	recorded := c.state.Steps[s.Name].Answers
	id := strings.TrimSpace(answers["agent"])
	if id == "" {
		id = recorded["agent"]
	}
	confDir := agentsConfDir()
	if id == "" {
		view, err := agentStepLoadView(confDir, recorded)
		if err != nil {
			return err
		}
		id = view.DefaultID
	}
	if id == "" {
		return fmt.Errorf("no agent is available to pin — install one of the catalog's agents, or skip the step")
	}
	if _, err := agentsPinSelection(confDir, id, true); err != nil {
		return err
	}
	return c.recordStep(s, "done", map[string]string{"agent": id})
}

func applyBoardAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	recorded := c.state.Steps[s.Name].Answers
	exKey, exAgent, exURL := mcpPacaValues(c.mcpPath)
	apiURL := firstAnswer(recorded, "api_url", exURL, "")
	if v := strings.TrimSpace(answers["api_url"]); v != "" {
		apiURL = v
	}
	key := strings.TrimSpace(answers["key"])
	if key == "" {
		key = exKey
	}
	agent := firstAnswer(recorded, "agent", exAgent, "")
	if v := strings.TrimSpace(answers["agent"]); v != "" {
		agent = v
	}
	if apiURL == "" {
		return fmt.Errorf("Paca API URL required — enter the board endpoint")
	}
	if !usableSecret(key) {
		return fmt.Errorf("Paca API key required — enter one (the template placeholder does not count)")
	}
	if agent == "" {
		return fmt.Errorf("Paca agent id required — enter the agent name the board sees")
	}
	status, items, err := c.boardGet(apiURL, key, agent)
	if err != nil {
		return fmt.Errorf("board call to %s failed: %w", apiURL, err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("board call to %s refused (%d) — check the key and the agent id", apiURL, status)
	}
	if _, err := boardApplyMCP(c.mcpPath, key, agent, apiURL); err != nil {
		return err
	}
	projects := len(items)
	if mapping := strings.TrimSpace(answers["mapping"]); mapping != "" {
		var m map[string]string
		if err := json.Unmarshal([]byte(mapping), &m); err != nil {
			return fmt.Errorf("project mapping is not a JSON object {dir: project}: %v", err)
		}
		if len(m) == 0 {
			return fmt.Errorf("project mapping is empty — leave it blank to keep the current one")
		}
		if _, err := projectMapMerge(c.mapPath, m); err != nil {
			return err
		}
		projects = len(m)
	}
	return c.recordStep(s, "done", map[string]string{
		"api_url": apiURL, "agent": agent, "projects": strconv.Itoa(projects)})
}

func applyDesignAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	recorded := c.state.Steps[s.Name].Answers
	exURL, exToken := mcpDoopValues(c.mcpPath)
	token := strings.TrimSpace(answers["token"])
	url := firstAnswer(recorded, "url", exURL, "")
	if v := strings.TrimSpace(answers["url"]); v != "" {
		url = v
	}
	if token == "" {
		// blank keeps a usable existing token (the GUI's masked-entry
		// contract); with nothing to keep, the step is skipped and no file
		// is touched — the CLI's 's', in GUI form.
		if usableSecret(exToken) {
			out := map[string]string{}
			if url != "" {
				out["url"] = url
			}
			return c.recordStep(s, "done", out)
		}
		return c.recordStep(s, "skipped", nil)
	}
	if !usableSecret(token) {
		return fmt.Errorf("the doop token placeholder does not count — enter the real token or skip the step")
	}
	if url == "" {
		return fmt.Errorf("doop URL required when a token is given")
	}
	if _, err := doopApplyMCP(c.mcpPath, url, token); err != nil {
		return err
	}
	return c.recordStep(s, "done", map[string]string{"url": url})
}

func applyWatcherAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	keys, lines, err := confKeys(c.watchConf, watchKnobs)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", c.watchConf, err)
	}
	changed := []string{}
	for _, k := range sortedKeys(answers) {
		val := strings.TrimSpace(answers[k])
		spec, known := watchKnobs[k]
		inFile := false
		for _, raw := range lines {
			if confLineKey(raw) == k {
				inFile = true
				break
			}
		}
		if !known && !inFile {
			return fmt.Errorf("%s is not a known watch.conf knob — the catalog is the single source", k)
		}
		typ := "raw"
		if known {
			typ = spec.typ
		} else if v, ok := keys[k]; ok {
			typ = v.Type
		}
		if err := validateKnobValue(k, typ, val); err != nil {
			return err
		}
		next, ch, err := setConfValueTag(lines, k, val, "agenty setup")
		if err != nil {
			return err
		}
		lines = next
		if ch && !containsString(changed, k) {
			changed = append(changed, k)
		}
	}
	// the same finish rule as the CLI runner: a file that still holds an
	// invalid value refuses the step and writes nothing (smoke w10).
	if err := confKnobIssueLines(lines, watchKnobs); err != nil {
		return err
	}
	knobsAnswer := "kept"
	if len(changed) > 0 {
		knobsAnswer = strings.Join(changed, ",")
		if _, werr := writeAtomicModeTag(c.watchConf, renderConfLines(lines), 0o644, wizardBackupTag); werr != nil {
			return fmt.Errorf("cannot write %s: %w", c.watchConf, werr)
		}
	}
	return c.recordStep(s, "done", map[string]string{"knobs": knobsAnswer})
}

func applyPanelAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	recorded := c.state.Steps[s.Name].Answers
	keys, lines, err := confKeys(c.panelConf, panelKnobs)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", c.panelConf, err)
	}
	port := firstAnswer(recorded, "port", keys["PANEL_PORT"].Value, panelKnobs["PANEL_PORT"].def)
	if v := strings.TrimSpace(answers["port"]); v != "" {
		port = v
	}
	bind := firstAnswer(recorded, "bind", keys["PANEL_BIND"].Value, panelKnobs["PANEL_BIND"].def)
	if v := strings.TrimSpace(answers["bind"]); v != "" {
		bind = v
	}
	if err := panelPortIssue(port); err != nil {
		return err
	}
	if err := validateKnobValue("PANEL_BIND", "str", bind); err != nil {
		return err
	}
	enable := firstAnswer(recorded, "enable", "", "no")
	if v := strings.TrimSpace(answers["enable"]); v != "" {
		enable = v
	}
	if enable == "yes" {
		// the enable logic install.sh already uses — the wizard offers,
		// systemctl decides, and a missing unit is a note, not an error.
		unit := filepath.Join(c.home, ".config", "systemd", "user", "agenty-panel.service")
		if _, serr := os.Stat(unit); serr != nil {
			enable = "unit-missing"
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, eerr := exec.CommandContext(ctx, "systemctl", "--user", "enable", "agenty-panel.service").CombinedOutput()
			cancel()
			if eerr == nil {
				enable = "yes"
			} else {
				enable = "failed"
			}
		}
	}
	wrote := false
	if port != keys["PANEL_PORT"].Value {
		next, ch, err := setConfValueTag(lines, "PANEL_PORT", port, "agenty setup")
		if err != nil {
			return err
		}
		lines, wrote = next, wrote || ch
	}
	if bind != keys["PANEL_BIND"].Value {
		next, ch, err := setConfValueTag(lines, "PANEL_BIND", bind, "agenty setup")
		if err != nil {
			return err
		}
		lines, wrote = next, wrote || ch
	}
	if wrote {
		if _, werr := writeAtomicModeTag(c.panelConf, renderConfLines(lines), 0o644, wizardBackupTag); werr != nil {
			return fmt.Errorf("cannot write %s: %w", c.panelConf, werr)
		}
	}
	return c.recordStep(s, "done", map[string]string{"port": port, "bind": bind, "enable": enable})
}

func applyFinishAnswers(c *setupRun, s setupStep, answers map[string]string) error {
	ck := runFinishChecks(c.home)
	c.finishOut = &ck
	return c.recordStep(s, "done", map[string]string{"checks": "reported"})
}

// ---------------------------------------------------------------------------
// the state document the screen renders from
// ---------------------------------------------------------------------------

// setupRailLabels are the rail's short names (doop frames 10/12) — the
// catalog's titles are the card's prose; the rail needs the design's words.
var setupRailLabels = map[string]string{
	"welcome": "Welcome",
	"engine":  "Engine",
	"agent":   "Agent",
	"board":   "Board — paca",
	"design":  "Design — doop",
	"watcher": "Watcher",
	"panel":   "Panel",
	"finish":  "Finish",
}

func setupRailLabel(name string) string {
	if l, ok := setupRailLabels[name]; ok {
		return l
	}
	return name
}

// setupCurrentStep is the first step with no outcome yet — the wizard's
// cursor, the same one `--status` and the resume loop speak.
func setupCurrentStep(steps []setupStep, st *setupState) *setupStep {
	for i := range steps {
		status := st.Steps[steps[i].Name].Status
		if status != "done" && status != "skipped" {
			return &steps[i]
		}
	}
	return nil
}

// setupEntryRow is one status row of the settings-menu entry card (doop
// frame 12): what the wizard considers still unset, read from the state file
// the engine writes and nothing else — no second status source to drift.
type setupEntryRow struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Value     string `json:"value"` // configured value when there is one
	Hint      string `json:"hint"`  // what the value is for, when unset
	Tone      string `json:"tone"`  // dot: ok | danger | neutral
	Badge     string `json:"badge"`
	BadgeTone string `json:"badgeTone"`
}

// setupEntry is the entry card whole: the four status rows, the unset count
// the header badge shows, and the resume pointer beside the run button.
type setupEntry struct {
	Rows   []setupEntryRow `json:"rows"`
	Unset  int             `json:"unset"`
	Resume string          `json:"resume"`
}

// setupEntryStatus derives the entry card from the wizard's state file. The
// watcher's defaults are a valid state, not a gap; a missing board key and an
// unset engine or doop token are the gaps the card exists to show.
func setupEntryStatus(c *setupRun, steps []setupStep) setupEntry {
	var e setupEntry
	gap := func(badge string) bool { return badge == "missing" || badge == "not set" }

	eng := c.state.Steps["engine"]
	if eng.Status == "done" {
		v := eng.Answers["endpoint"] // LOCA-76: registry world — the pinned id
		if v == "" {
			v = eng.Answers["url"] // the override world's legacy answer
			if m := eng.Answers["model"]; m != "" {
				if v != "" {
					v += " · "
				}
				v += m
			}
		}
		e.Rows = append(e.Rows, setupEntryRow{Key: "engine", Label: "Engine",
			Value: v, Tone: "ok", Badge: "ok", BadgeTone: "ok"})
	} else {
		e.Rows = append(e.Rows, setupEntryRow{Key: "engine", Label: "Engine",
			Hint: "the LLM endpoint the sessions talk to", Tone: "neutral",
			Badge: "not set", BadgeTone: "neutral"})
	}

	brd := c.state.Steps["board"]
	if brd.Status == "done" {
		v := brd.Answers["api_url"]
		if v == "" {
			v = "key set"
		}
		e.Rows = append(e.Rows, setupEntryRow{Key: "board", Label: "Paca API key",
			Value: v, Tone: "ok", Badge: "ok", BadgeTone: "ok"})
	} else {
		e.Rows = append(e.Rows, setupEntryRow{Key: "board", Label: "Paca API key",
			Hint: "needed to read and update the board", Tone: "danger",
			Badge: "missing", BadgeTone: "danger"})
	}

	dsg := c.state.Steps["design"]
	if dsg.Status == "done" {
		e.Rows = append(e.Rows, setupEntryRow{Key: "design", Label: "Doop token",
			Hint: "optional — design canvas access", Tone: "ok", Badge: "set", BadgeTone: "ok"})
	} else {
		e.Rows = append(e.Rows, setupEntryRow{Key: "design", Label: "Doop token",
			Hint: "optional — design canvas access", Tone: "neutral",
			Badge: "not set", BadgeTone: "neutral"})
	}

	wch := c.state.Steps["watcher"]
	if wch.Status == "done" {
		e.Rows = append(e.Rows, setupEntryRow{Key: "watcher", Label: "Watcher",
			Hint: "scan dirs · sprint policy — set by the wizard", Tone: "ok",
			Badge: "ok", BadgeTone: "ok"})
	} else {
		e.Rows = append(e.Rows, setupEntryRow{Key: "watcher", Label: "Watcher",
			Hint: "scan dirs · sprint policy — defaults", Tone: "neutral",
			Badge: "defaults", BadgeTone: "neutral"})
	}

	for _, r := range e.Rows {
		if gap(r.Badge) {
			e.Unset++
		}
	}

	if cur := setupCurrentStep(steps, c.state); cur == nil {
		e.Resume = fmt.Sprintf("all %d steps done — re-run any time", len(steps))
	} else {
		e.Resume = fmt.Sprintf("Resume — step %d of %d", cur.Num, len(steps))
	}
	return e
}

// setupLockPath is the wizard's run lock — one face at a time (PLAN §10).
func setupLockPath() string {
	return filepath.Join(filepath.Dir(setupStatePath(os.Getenv("HOME"))), "setup.lock")
}

// setupWizardDoc serializes engine state for the API: the whole catalog with
// outcomes (the rail), the cursor, and the input schema of the step being
// viewed (view blank = the current step). Secrets never appear — the state
// file itself carries none.
func setupWizardDoc(c *setupRun, steps []setupStep, view string) map[string]any {
	views := make([]map[string]any, 0, len(steps))
	for _, s := range steps {
		e := c.state.Steps[s.Name]
		views = append(views, map[string]any{
			"num":     s.Num,
			"name":    s.Name,
			"rail":    setupRailLabel(s.Name),
			"title":   s.Title,
			"why":     s.Why,
			"status":  e.Status,
			"at":      e.At,
			"answers": e.Answers,
		})
	}
	doc := map[string]any{
		"ok":    true,
		"total": len(steps),
		"steps": views,
	}
	cur := setupCurrentStep(steps, c.state)
	if cur == nil {
		doc["current"] = ""
		doc["currentNum"] = 0
		doc["complete"] = true
	} else {
		doc["current"] = cur.Name
		doc["currentNum"] = cur.Num
	}
	doc["entry"] = setupEntryStatus(c, steps)
	target := cur
	if view != "" {
		if s, err := resolveSetupStep(view); err == nil {
			target = s
		}
	}
	if target != nil {
		doc["view"] = target.Name
		doc["fields"] = setupStepFields(c, *target)
	} else {
		doc["view"] = ""
		doc["fields"] = []setupField{}
	}
	return doc
}

// ---------------------------------------------------------------------------
// GUI mode: display detection, panel attach/spawn, browser handoff
// ---------------------------------------------------------------------------

// guiDisplayPresent is the headless test: a display server to open on, or the
// plan's plain fallback ("no display — continuing in the terminal", §5).
func guiDisplayPresent() bool {
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// setupWizardHandoff is the seam the [g] intercept and --gui call — a var so
// the unit tests can stand in for the panel spawn without booting one.
var setupWizardHandoff = wizardHandoff

// wizardHandoff brings the panel up (or attaches to one already running),
// opens the browser at the wizard screen, and answers with its URL. The
// caller owns releasing the run lock — whoever drives the wizard drives it
// exclusively (PLAN §10).
func wizardHandoff() (string, error) {
	url, err := ensureWizardPanel()
	if err != nil {
		return "", err
	}
	if berr := openBrowser(url); berr != nil {
		fmt.Printf("No browser opener (%v) — open it by hand: %s\n", berr, url)
	}
	return url, nil
}

// ensureWizardPanel attaches to a running panel or spawns one (detached, its
// output appended to a log in the state dir) and waits for it to answer. The
// bind guard and the PAM login ride the panel itself — the wizard adds no
// security surface of its own.
func ensureWizardPanel() (string, error) {
	sett, err := resolvePanelSettings(panelConfigDir())
	if err != nil {
		return "", err
	}
	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	if dialOK(addr) {
		return wizardPanelURL(sett), nil
	}
	logPath := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "panel-wizard.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		f.Close()
		return "", err
	}
	cmd := exec.Command(exe, "panel")
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		f.Close()
		return "", fmt.Errorf("cannot start the panel: %w", err)
	}
	_ = cmd.Process.Release() // detached: the wizard's terminal does not wait on it
	f.Close()
	for i := 0; i < 50; i++ {
		if dialOK(addr) {
			return wizardPanelURL(sett), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("the panel did not come up on %s", addr)
}

func wizardPanelURL(sett panelSettings) string {
	return "http://" + sett.bind + ":" + strconv.Itoa(sett.port) + "/ui/setup"
}

func dialOK(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func openBrowser(url string) error {
	xdg, err := exec.LookPath("xdg-open")
	if err != nil {
		return fmt.Errorf("no xdg-open in PATH")
	}
	return exec.Command(xdg, url).Start()
}

// wizardFollow is the terminal's half of GUI mode: poll the shared state file
// and report each step as the browser records it, until the run is complete
// or the process is interrupted. Both faces write one state file — that is
// the whole of the handoff (PLAN §5).
func wizardFollow(statePath string) {
	steps := setupStepCatalog()
	prev := map[string]string{}
	last := ""
	for {
		st, _, err := setupStateLoad(statePath)
		if err == nil {
			if st.UpdatedAt != last {
				last = st.UpdatedAt
				for _, s := range steps {
					status := st.Steps[s.Name].Status
					if prev[s.Name] != status && status != "" {
						fmt.Printf("  step %d of %d — %s: %s\n", s.Num, len(steps), s.Name, status)
					}
					prev[s.Name] = status
				}
			}
			if setupCurrentStep(steps, st) == nil {
				fmt.Println("\nwizard run complete — every step recorded (done or skipped as chosen).")
				return
			}
		}
		time.Sleep(2 * time.Second)
	}
}
