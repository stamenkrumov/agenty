package main

// LOCA-76 — the wizard's Engine step, endpoint-aware (docs/PLAN-llm-api.md
// §3/§5; design: doop canvas "agenty — settings panel", frames 20–21).
//
// The step stops asking for a bare URL and becomes the registry's face: the
// catalog comes from endpoints.json, every row carries its live reach state,
// and the pick is pinned by endpointsPinSelection — the ONE write path the
// CLI's `endpoints select` and the panel's Endpoints screen also use, so no
// surface can write an endpoints.json another surface would disagree with.
//
// The escape hatch world stays intact: with AGENTY_VLLM_URL set the resolver
// never reads the registry, and the step keeps its legacy URL+model contract
// (stepEngineOverrideRun in setup.go — the w4/w6/w7/w12 smoke checks and
// both parity harnesses pin it). This file is the registry world only.
//
// Honesty rules inherited: --yes validates live and refuses rather than
// writes a guess (a refusal writes nothing — not even the pin); an anthropic
// row is "unprobed" and never faked (endpointsReachState's order: the key
// gate, then the profile's own probe fact); the wizard is the ONE surface
// allowed to CREATE endpoints.json (allowCreate=true — writing the file IS
// this step's job, and its add flow seeds it); the CLI and the panel keep
// the refusal-naming-the-path rule.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// endpointRow is one catalog line: a registry endpoint with its live reach
// state and the current pin. The wizard's prompt, the GUI field and the
// panel's Endpoints screen all render from these rows (agentRow's shape,
// for the endpoint world).
type endpointRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Flavor    string `json:"flavor"`
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	Model     string `json:"model,omitempty"`
	Reach     string `json:"reach"` // ok | unreachable | missing | unprobed
	Selected  bool   `json:"selected"`
	Note      string `json:"note"` // the row's meta line: flavor · base · key · model
}

// endpointStepView is the step's whole view of the registry world: the
// catalog rows, the config's shape, the resolver's answer (or its refusal
// reason) and the default pick every face starts from.
type endpointStepView struct {
	Rows       []endpointRow `json:"rows"`
	Configured bool          `json:"configured"`
	Selected   string        `json:"selected,omitempty"`
	Candidates []string      `json:"candidates,omitempty"`
	DefaultID  string        `json:"default,omitempty"`
	ResolvedID string        `json:"resolved,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Skipped    []string      `json:"skipped,omitempty"`
	ConfPath   string        `json:"conf_path"`
	Instance   string        `json:"instance"` // the config's instance source (LOCA-110); a missing key reads endpoint
}

func (v endpointStepView) rowByID(id string) *endpointRow {
	for i := range v.Rows {
		if v.Rows[i].ID == id {
			return &v.Rows[i]
		}
	}
	return nil
}

// knownIDs renders the catalog's ids for refusal messages (sorted — a stable
// list an operator can act on).
func (v endpointStepView) knownIDs() string {
	ids := make([]string, 0, len(v.Rows))
	for _, row := range v.Rows {
		ids = append(ids, row.ID)
	}
	if len(ids) == 0 {
		return "none — no endpoints defined"
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}

// endpointRowNote is the row's meta line: what the endpoint IS (flavor, base,
// key source, model pin). The reach state rides in its own badge — the note
// never repeats it.
func endpointRowNote(ep endpointEntry) string {
	note := fmt.Sprintf("%s · %s", ep.Flavor, ep.BaseURL)
	if ep.APIKeyEnv != "" {
		note += fmt.Sprintf(" · key from %s", ep.APIKeyEnv)
	} else {
		note += " · no key needed"
	}
	if ep.Model != "" {
		note += " · model " + ep.Model
	}
	return note
}

// endpointStepLoadView loads the registry and the resolver into one view.
// The default pick chain (the --yes face and the interactive prompt both
// start from it): the recorded answer when it is still a row → the resolver's
// outcome → the first reachable row → "" when nothing is pickable (the runner
// refuses then, it never guesses).
//
// A resolver ERROR is a config error (an unknown selected id, an unreadable
// file) and stops the step on it rather than guessing around it; a resolver
// REFUSAL is a Reason the faces render.
func endpointStepLoadView(confDir string, recorded map[string]string) (endpointStepView, error) {
	cfg, hasCfg, err := endpointsCLIConfig(confDir)
	if err != nil {
		return endpointStepView{}, err // a broken registry is a hard stop, not a skip
	}
	v := endpointStepView{Configured: hasCfg, ConfPath: filepath.Join(confDir, "endpoints.json"),
		Instance: instanceEndpoint}
	if hasCfg {
		v.Selected = cfg.Selected
		v.Candidates = cfg.Candidates
		if cfg.Instance != "" {
			v.Instance = cfg.Instance
		}
	}
	// Rows in candidate order first, then the remaining ids sorted — the
	// catalog reads like the fallback chain it is. An unknown candidate id is
	// a Skipped fact (the resolver reports it), never a row.
	seen := map[string]bool{}
	addRow := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ep, ok := cfg.Endpoints[id]
		if !ok {
			return
		}
		v.Rows = append(v.Rows, endpointRow{
			ID: id, Name: ep.Name, Flavor: ep.Flavor, BaseURL: ep.BaseURL,
			APIKeyEnv: ep.APIKeyEnv, Model: ep.Model,
			Reach:    endpointsReachState(ep),
			Selected: hasCfg && cfg.Selected == id,
			Note:     endpointRowNote(ep),
		})
	}
	for _, id := range cfg.Candidates {
		addRow(id)
	}
	rest := make([]string, 0, len(cfg.Endpoints))
	for id := range cfg.Endpoints {
		rest = append(rest, id)
	}
	sort.Strings(rest)
	for _, id := range rest {
		addRow(id)
	}
	outcome, rerr := endpointsResolve(confDir, os.Getenv, defaultEndpointProbe)
	if rerr != nil {
		return endpointStepView{}, rerr
	}
	v.Reason = outcome.Reason
	v.Skipped = outcome.Skipped
	if outcome.Endpoint != nil {
		v.ResolvedID = outcome.Endpoint.ID
	}
	if row := v.rowByID(recorded["endpoint"]); row != nil {
		v.DefaultID = row.ID
	} else if v.ResolvedID != "" {
		v.DefaultID = v.ResolvedID
	}
	if v.DefaultID == "" {
		// The resolver's fall-through already prefers reachable rows; this
		// is the last resort for a registry that parsed but resolved to
		// nothing pickable. Reach "ok" and usable are the same fact in the
		// same order (endpointsReachState mirrors endpointsUsable), so a
		// refused resolve leaves DefaultID empty — the runner refuses.
		for _, row := range v.Rows {
			if row.Reach == "ok" {
				v.DefaultID = row.ID
				break
			}
		}
	}
	return v, nil
}

// refusal is the step's refusal voice: the resolver's own reason (every
// candidate named with its why; a missing file names the path), or a shape
// of last resort when the registry parsed but lists nothing pickable.
func (v endpointStepView) refusal() string {
	if v.Reason != "" {
		return v.Reason
	}
	return "the registry lists no endpoints — add one (a), or with `agenty endpoints add`"
}

// ---------------------------------------------------------------------------
// LOCA-110 — the instance-source choice: the engine step's first question
// (docs/PLAN-cloud-llm-toggle.md §4 wizard paragraph; design frame 33).
//
// One question with two equivalent answers: the configured endpoint (local
// instance, the default) or the agent's own subscription (cloud instance,
// opt-in). The wording lives here once — the terminal cards render it, the
// GUI twin's field hint compresses it, and the subscription path's
// consequence line states what changes and what stays.
// ---------------------------------------------------------------------------

const (
	instanceCardEndpointTitle   = "Configured endpoint — local instance"
	instanceCardHarnessTitle    = "Agent subscription — cloud instance"
	instanceCardEndpointMeaning = "The sessions talk to an LLM API you registered: local vLLM, an OpenAI-compatible gateway, or an API behind a key. The framework injects the endpoint at spawn and probes it for engine health."
	instanceCardHarnessMeaning  = "The sessions use the agent CLI's own subscription: its own login, its own model, its own quota. The framework injects no endpoint and probes no engine — the subscription stays entirely the agent's."
	instanceHarnessConsequences = "Consequences: no endpoint injected, no engine probe — login and quota stay the agent's."
	instanceCatalogIdleLead     = "Registered endpoints — idle while the subscription instance is on:"
	instanceCatalogIdleNote     = "The registry stays exactly as you left it — the pin and the candidate order resume the moment you switch back."
)

// instanceSourceHint is the GUI twin's one-line compression of the two cards
// — the field hint the wizard screen renders today, until LOCA-111 gives the
// choice its cards in the browser face.
func instanceSourceHint() string {
	return "endpoint = local instance (default) — an LLM API you registered serves the sessions; " +
		"harness = cloud instance (opt-in) — the agent's own subscription serves them: no endpoint injected, no engine probe, login and quota stay the agent's"
}

// askInstanceSource is the choice's interactive face: the two option cards,
// then the pick. Enter takes the default (the configured endpoint); a number
// or a name picks; 'q' quits the run. A bad answer re-asks — the wizard never
// advances on a guess.
func (c *setupRun) askInstanceSource() (string, error) {
	fmt.Printf("Instance source — one question, two equivalent answers:\n")
	fmt.Printf("\n  [1]  %s  (default)\n       %s\n", instanceCardEndpointTitle, instanceCardEndpointMeaning)
	fmt.Printf("\n  [2]  %s  (opt-in)\n       %s\n", instanceCardHarnessTitle, instanceCardHarnessMeaning)
	for {
		fmt.Printf("Instance source [Enter = 1, a number or a name picks, q = quit]: ")
		in := strings.ToLower(strings.TrimSpace(c.readLine()))
		switch in {
		case "q", "quit":
			return "", errSetupQuit
		case "r":
			continue
		case "", "1", "endpoint", "local":
			return instanceEndpoint, nil
		case "2", "harness", "subscription", "cloud":
			return instanceHarness, nil
		}
		fmt.Printf("unknown instance source %q — re-enter 1, 2 or 'q' to quit.\n", in)
	}
}

// endpointWizardSeed creates endpoints.json when the wizard is the first
// surface to write it — the one surface allowed to create the file (PLAN §3;
// the shared writer keeps its refusal-naming-the-path rule for the CLI and
// the panel). The seed carries an empty catalog: the honest truth on a
// machine that chose its instance source before any endpoint existed. The
// shared writer then adds the instance key through its own read-modify-write,
// so the value always travels the one write path.
func endpointWizardSeed(confDir string) error {
	confPath := filepath.Join(confDir, "endpoints.json")
	if _, err := os.Stat(confPath); err == nil {
		return nil // the file exists — the writer owns it from here
	} else if !os.IsNotExist(err) {
		return err
	}
	note, _ := json.Marshal("selected pins the endpoint; candidates = priority order; first reachable wins")
	top := map[string]json.RawMessage{}
	top["$schema-note"] = note
	top["endpoints"] = json.RawMessage("{}")
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(confPath, out, 0o644)
}

// endpointInstanceWrite is the subscription path's write: seed the file when
// the wizard is its first surface, switch through the shared writer, record
// the step — and record NOTHING on a failed write. Returns the file path.
func endpointInstanceWrite(confDir string, c *setupRun, s setupStep, inst string) (string, error) {
	if err := endpointWizardSeed(confDir); err != nil {
		return "", err
	}
	confPath, err := endpointsSetInstance(confDir, inst)
	if err != nil {
		return "", err
	}
	if err := c.recordStep(s, "done", map[string]string{"instance": inst}); err != nil {
		return "", err
	}
	return confPath, nil
}

// stepEngineEndpointRun is the registry world's engine step. Since LOCA-110
// it opens with the instance-source choice — the story's config-stage
// question — and then lives in one of the two worlds the choice names:
// subscription writes the mode and finishes the step (the catalog waits
// dimmed beneath), endpoint is today's catalog flow, unchanged. Mirrors the
// agent step's contract: --yes validates live and refuses rather than writes
// a guess; interactive re-asks on a bad pick and never advances on one.
func stepEngineEndpointRun(c *setupRun, s setupStep) error {
	recorded := c.state.Steps[s.Name].Answers
	c.header(s)
	confDir := agentsConfDir()
	view, err := endpointStepLoadView(confDir, recorded)
	if err != nil {
		return err // a broken registry is a hard stop, not a skip
	}

	// The choice: recorded first (a resumed wizard re-asks nothing already
	// answered), else the live config's value — a missing key reads endpoint,
	// the parity contract — and the interactive face asks it.
	inst := strings.TrimSpace(recorded["instance"])
	if inst != "" && !endpointInstanceKnown(inst) {
		return &setupRefusal{fmt.Sprintf("unknown instance %q (accepted: %s)", inst, endpointInstanceList())}
	}
	if inst == "" {
		inst = view.Instance
		if !c.yes {
			picked, aerr := c.askInstanceSource()
			if aerr != nil {
				return aerr
			}
			inst = picked
		}
	}
	if inst == instanceHarness {
		if !c.yes {
			fmt.Printf("%s\n", instanceHarnessConsequences)
		}
		confPath, werr := endpointInstanceWrite(confDir, c, s, instanceHarness)
		if werr != nil {
			if c.yes {
				return &setupRefusal{werr.Error()}
			}
			return werr // a write failure is a hard stop, like a broken registry
		}
		fmt.Printf("%s %s — the agent's own subscription serves the sessions · written into %s · effective at next spawn\n",
			sage("Instance OK:"), inst, confPath)
		fmt.Printf("\n%s\n", dim(instanceCatalogIdleLead))
		if len(view.Rows) == 0 {
			fmt.Printf("%s\n", dim("  (no endpoints defined yet — the catalog waits empty until you switch back)"))
		} else {
			for i, row := range view.Rows {
				tag := ""
				if row.Selected {
					tag = "   (selected)"
				}
				fmt.Printf("%s\n", dim(fmt.Sprintf("  [%d]  %-12s %-18s %-9s %s%s",
					i+1, row.ID, row.Name, row.Flavor, row.Reach, tag)))
			}
		}
		fmt.Printf("%s\n", dim(instanceCatalogIdleNote))
		return nil
	}

	id := strings.TrimSpace(recorded["endpoint"])
	if id == "" {
		id = view.DefaultID
	}
	if c.yes {
		// --yes: the resolver's answer (or the recorded pick), re-validated
		// by the write path itself — a refusal writes nothing, not even the
		// pin (endpointsPinSelection validates before it swaps).
		if id == "" {
			return &setupRefusal{view.refusal()}
		}
		if view.rowByID(id) == nil {
			return &setupRefusal{fmt.Sprintf("unknown endpoint id %q (known ids: %s)", id, view.knownIDs())}
		}
		if err := c.endpointPin(confDir, s, id, inst); err != nil {
			return &setupRefusal{err.Error()}
		}
		return nil
	}

	// interactive — show the catalog, then loop the pick.
	fmt.Printf("Registered endpoints (reachability checked live):\n")
	for i, row := range view.Rows {
		tag := ""
		if row.Selected {
			tag += "   (selected)"
		}
		if row.ID == view.DefaultID {
			tag += "   (default)"
		}
		fmt.Printf("  [%d]  %-12s %-18s %-9s %s%s\n", i+1, row.ID, row.Name, row.Flavor, row.Reach, tag)
	}
	if !view.Configured {
		fmt.Printf("\nNo endpoints.json yet at %s — a pick or an add seeds it.\n", view.ConfPath)
	} else if view.ResolvedID == "" && view.Reason != "" {
		fmt.Printf("\n%s\n", view.Reason)
	}
	def := view.DefaultID
	if def == "" {
		def = "none — nothing is reachable yet"
	}
	for {
		fmt.Printf("Pick endpoint [Enter = %s, a number or id picks, a = add one, s = skip, q = quit]: ", def)
		in := strings.TrimSpace(c.readLine())
		switch strings.ToLower(in) {
		case "q", "quit":
			return errSetupQuit
		case "s", "skip":
			if err := c.recordStep(s, "skipped", nil); err != nil {
				return err
			}
			fmt.Println("Engine step skipped — nothing written for it.")
			return nil
		case "r":
			continue
		case "a", "add":
			if err := c.stepEndpointAdd(confDir, s, view, inst); err != nil {
				if errors.Is(err, errSetupQuit) {
					return err
				}
				fmt.Printf("%v — back to the pick.\n", err)
				continue
			}
			return nil
		case "":
			in = view.DefaultID
		}
		if in == "" {
			fmt.Printf("nothing is reachable to pick — add one (a), 's' skips, 'q' quits.\n")
			continue
		}
		if n, perr := strconv.Atoi(in); perr == nil && n >= 1 && n <= len(view.Rows) {
			in = view.Rows[n-1].ID
		}
		row := view.rowByID(in)
		if row == nil {
			fmt.Printf("unknown endpoint '%s' — re-enter a number or id, 'a' adds, 's' skips, 'q' quits.\n", in)
			continue
		}
		if err := c.endpointPin(confDir, s, row.ID, inst); err != nil {
			fmt.Printf("cannot pin '%s' (%v) — re-enter, 'a' adds, 's' skips, 'q' quits.\n", row.ID, err)
			continue
		}
		return nil
	}
}

// endpointPin is the step's write: pin the pick through the shared write path
// (the wizard seeds endpoints.json when missing — allowCreate), record the
// step done with the answer — the instance-source choice rides along (LOCA-
// 110: a resumed wizard re-asks nothing already answered) — and print the
// outcome. Every error is a refusal the caller reports — nothing is recorded
// on a failed write.
func (c *setupRun) endpointPin(confDir string, s setupStep, id, inst string) error {
	confPath, err := endpointsPinSelection(confDir, id, true, os.Getenv, defaultEndpointProbe)
	if err != nil {
		return err
	}
	if err := c.recordStep(s, "done", map[string]string{"endpoint": id, "instance": inst}); err != nil {
		return err
	}
	fmt.Printf("Endpoint OK: %s — pinned into %s · effective at next spawn\n", id, confPath)
	return nil
}

// stepEndpointAdd is the wizard's add flow: ask for the entry's shape,
// validate it with the registry parser's OWN patterns, probe it live (an
// unreachable add is refused before anything is written), merge it with
// endpointsAddWrite and pin it — the wizard's job is to leave the system
// configured, so the add selects what it added (the CLI's add-not-select
// contract belongs to `agenty endpoints add` alone).
func (c *setupRun) stepEndpointAdd(confDir string, s setupStep, view endpointStepView, inst string) error {
	ask := func(prompt, def string) (string, error) {
		if def != "" {
			fmt.Printf("  %s [%s]: ", prompt, def)
		} else {
			fmt.Printf("  %s: ", prompt)
		}
		in := strings.TrimSpace(c.readLine())
		switch strings.ToLower(in) {
		case "q", "quit":
			return "", errSetupQuit
		}
		if in == "" {
			return def, nil
		}
		return in, nil
	}
	fmt.Printf("Add an endpoint — validated live before it saves.\n")
	id, err := ask("id (lowercase, no spaces)", "")
	if err != nil {
		return err
	}
	name, err := ask("display name (blank = the id)", "")
	if err != nil {
		return err
	}
	flavor, err := ask("flavor (anthropic, openai, vllm)", "vllm")
	if err != nil {
		return err
	}
	baseURL, err := ask("base URL", "")
	if err != nil {
		return err
	}
	keyEnv, err := ask("key env var (blank = none)", "")
	if err != nil {
		return err
	}
	model, err := ask("model pin (blank = the engine default)", "")
	if err != nil {
		return err
	}
	if id == "" || baseURL == "" {
		return fmt.Errorf("add needs an id and a base URL")
	}
	if name == "" {
		name = id
	}
	if err := endpointsAddShapeValidate(id, baseURL, flavor, keyEnv); err != nil {
		return err
	}
	if view.rowByID(id) != nil {
		return fmt.Errorf("endpoint %q already exists (known ids: %s)", id, view.knownIDs())
	}
	ep := endpointEntry{ID: id, Name: name, Flavor: flavor, BaseURL: baseURL, APIKeyEnv: keyEnv, Model: model}
	if ok, why := endpointsUsable(ep, os.Getenv, defaultEndpointProbe); !ok {
		return fmt.Errorf("endpoint %q is not usable — %s", id, why)
	}
	if err := endpointsAddWrite(confDir, ep); err != nil {
		return err
	}
	if _, err := endpointsPinSelection(confDir, id, true, os.Getenv, defaultEndpointProbe); err != nil {
		return err
	}
	if err := c.recordStep(s, "done", map[string]string{"endpoint": id, "instance": inst}); err != nil {
		return err
	}
	fmt.Printf("Endpoint OK: %s — added and pinned into %s · effective at next spawn\n", id, view.ConfPath)
	return nil
}
