package main

// LOCA-49: the setup wizard — step engine + CLI (docs/PLAN-config-wizard.md
// §3–4). A Go-only subcommand, like panel and tools: the wizard drives the
// panel's config helpers (atomic writes, backups, mode-600 credential file,
// secret masking) and the bash oracle gains nothing.
//
// LOCA-50 completed the catalog: steps 4–7 now run — the doop token
// (optional, masked), the watcher knobs off the panel's OWN catalog (one
// list, one validation, no drift), the panel step (enable offer, port/bind,
// the localhost-first guard untouched) and the health-check finish summary —
// and the scaffold stop is gone.
//
// Design rules that shaped this file:
//
//   - Validation before advance: every step validates its own answer against
//     the live backend (engine probe, board API call) before ANYTHING is
//     written. A refused run leaves no setup.json and no config change —
//     pinned by the smoke section "== setup wizard engine (LOCA-49) ==".
//   - Secrets: the state file never carries board credentials (unit-pinned:
//     the raw JSON must not contain "PACA_API_KEY"/"api_key"); the key goes
//     only to mcp-keep.json at mode 600 with a .bak-pre-wizard-* backup, and
//     is never echoed — entry is masked via stty, status renders show only
//     non-secret answers.
//   - Resume: each recorded step saves immediately, so an interrupted run
//     resumes with current values as defaults. A second concurrent run is
//     refused by a flock on setup.lock (the watcher daemon's precedent).
//   - Non-TTY safety: like the wrapper, a non-interactive start never
//     prompts — it prints the remaining steps and exits 0, so CI and scripted
//     installs stay green; --yes is the unattended face (live validation,
//     refusal on anything that cannot validate).
//   - Engine persistence: the plan allows a "shell profile hint" (§7) and
//     forbids a new config format — the wizard records url/model in its own
//     state file and prints the export lines for ~/.bashrc; inventing an
//     env file nothing would source is scope creep.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// wizardBackupTag marks backups the wizard writes, so an operator can tell at
// a glance which face replaced a config file.
const wizardBackupTag = ".bak-pre-wizard-"

// errSetupQuit is the user's quit at any prompt: exit 0, state preserved —
// a resumed run picks up where they stopped.
var errSetupQuit = errors.New("quit")

// setupRefusal is a validation refusal (the --yes face): the step did not
// validate, so setupMain prints "<name> step refused: … — nothing written"
// and exits 1. Interactive runners never return this — they loop with
// retry/skip/quit instead.
type setupRefusal struct{ msg string }

func (e *setupRefusal) Error() string { return e.msg }

// ---------------------------------------------------------------------------
// step catalog + resolution
// ---------------------------------------------------------------------------

// setupStep is one row of the wizard. LOCA-49 landed steps 1–3; LOCA-50
// completed the catalog — all seven steps run, and the scaffold stop is
// gone (the engine, --status and --step always spoke about the full plan).
// LOCA-69 inserted the agent step after engine (PLAN-plugin-agents §7):
// eight steps run now.
type setupStep struct {
	Num         int
	Name        string
	Title       string
	Why         string
	Implemented bool
	Run         func(c *setupRun, s setupStep) error
}

func setupStepCatalog() []setupStep {
	return []setupStep{
		{1, "welcome", "Run the guided setup",
			"the overview, the resume/lock rules and the mode choice",
			true, stepWelcomeRun},
		{2, "engine", "LLM endpoint + model",
			"where the sessions' model comes from — the instance source first (registered endpoint or the agent's subscription), then the pick; AGENTY_VLLM_URL still overrides everything",
			true, stepEngineRun},
		{3, "agent", "Agent — which CLI the framework drives",
			"the pick is pinned into agents.json; the registry decides availability, resolution walks the candidates",
			true, stepAgentRun},
		{4, "board", "Paca credentials + project mapping",
			"the watcher reads board credentials from mcp-keep.json and maps repo dirs to projects in paca-projects.json",
			true, stepBoardRun},
		{5, "design", "doop token (optional)",
			"the design tool of the framework — optional, skippable",
			true, stepDesignRun},
		{6, "watcher", "watcher knobs",
			"scan dirs and cooldowns — the panel's knob catalog is the single source",
			true, stepWatcherRun},
		{7, "panel", "settings panel",
			"enable the service or not; port/bind (localhost-first guard untouched)",
			true, stepPanelRun},
		{8, "finish", "health checks + summary",
			"the framework's own health checks and a plain-language summary",
			true, stepFinishRun},
	}
}

// resolveSetupStep maps "1"…"8" or a step name (case-insensitive, trimmed) to
// its catalog row. Unknown specs name the valid range — `--step nope` is a
// usage error BEFORE any state is touched (pinned by smoke w3).
func resolveSetupStep(spec string) (*setupStep, error) {
	steps := setupStepCatalog()
	spec = strings.TrimSpace(spec)
	if n, err := strconv.Atoi(spec); err == nil && n >= 1 && n <= len(steps) {
		return &steps[n-1], nil
	}
	for i := range steps {
		if strings.EqualFold(steps[i].Name, strings.ToLower(spec)) {
			return &steps[i], nil
		}
	}
	names := make([]string, 0, len(steps))
	for _, s := range steps {
		names = append(names, fmt.Sprintf("%d %s", s.Num, s.Name))
	}
	return nil, fmt.Errorf("unknown step '%s' — steps: %s", spec, strings.Join(names, ", "))
}

// ---------------------------------------------------------------------------
// state file
// ---------------------------------------------------------------------------

type setupStepState struct {
	Status  string            `json:"status"` // done | skipped | pending (pending is absent)
	Answers map[string]string `json:"answers,omitempty"`
	At      string            `json:"at,omitempty"`
}

// setupState is the resumable progress. Answers carry ONLY non-secret values
// (url, model, agent id, mode) — the board key never lands here (unit-pinned).
type setupState struct {
	Version   int                       `json:"version"`
	StartedAt string                    `json:"started_at,omitempty"`
	UpdatedAt string                    `json:"updated_at,omitempty"`
	Steps     map[string]setupStepState `json:"steps"`
}

// setupStatePath mirrors the fixed state dir convention (cfg.LCState): no env
// override — the watcher's state and the wizard's must never diverge.
func setupStatePath(home string) string {
	return filepath.Join(home, ".local", "state", "agenty", "setup.json")
}

func newSetupState() *setupState {
	return &setupState{Version: 1, Steps: map[string]setupStepState{}}
}

// setupStateLoad reads the state file. A missing file is NOT an error — it
// is the fresh state (existed=false). Corrupt JSON is an error: the wizard
// refuses rather than silently discarding progress.
func setupStateLoad(path string) (*setupState, bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return newSetupState(), false, nil
		}
		return nil, false, err
	}
	var st setupState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, true, fmt.Errorf("corrupt wizard state file: %w", err)
	}
	if st.Steps == nil {
		st.Steps = map[string]setupStepState{}
	}
	return &st, true, nil
}

func (s *setupState) save(path string) error {
	if s.Version == 0 {
		s.Version = 1
	}
	if s.Steps == nil {
		s.Steps = map[string]setupStepState{}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if s.StartedAt == "" {
		s.StartedAt = now
	}
	s.UpdatedAt = now
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	_, err = writeAtomicModeTag(path, string(b)+"\n", 0o600, wizardBackupTag)
	return err
}

// record sets one step's outcome. Callers save immediately after — an
// interrupted run resumes with everything recorded so far.
func (s *setupState) record(name, status string, answers map[string]string) {
	if s.Steps == nil {
		s.Steps = map[string]setupStepState{}
	}
	e := setupStepState{Status: status, At: time.Now().UTC().Format(time.RFC3339)}
	if answers != nil {
		e.Answers = answers
	}
	s.Steps[name] = e
}

// ---------------------------------------------------------------------------
// the run context shared by every step runner
// ---------------------------------------------------------------------------

type setupRun struct {
	home      string
	statePath string
	mcpPath   string // <config>/mcp-keep.json — the credential file, mode 600
	mapPath   string // <config>/paca-projects.json
	watchConf string // <config>/watch.conf — scan dirs source
	panelConf string // <config>/panel.conf — the panel step's knobs
	yes       bool   // unattended face: live validation, refusal on failure
	single    bool   // invoked via --step: re-validate even a done step
	in        *bufio.Reader
	state     *setupState
	lock      *os.File      // LOCA-51: this run's flock — released on a [g] handoff so the browser can drive
	finishOut *finishChecks // LOCA-51: the GUI finish step's checks, for the response summary

	// injectable probes — the CLI runs the real ones; tests never drive the
	// runners (they unit-test boardFetch/boardApplyMCP directly), but the
	// seam keeps the runners honest about what they depend on.
	fetchModels func(url string) string
	boardGet    func(apiURL, key, agent string) (int, []boardItem, error)
}

// setupStepTitle / setupStepHeader render the step voice (LOCA-101,
// docs/PLAN-cli-ux-guidance.md §2). The BYTES are today's in every world —
// colour rides cliui's one gate, so a piped or unattended run reads exactly
// the text the smoke suite pins — but a terminal run leads the eye: the step
// number in the brand amber, the step name bold, the why-line faint.
func setupStepTitle(s setupStep, total int) string {
	return amber(fmt.Sprintf("Step %d of %d", s.Num, total)) + " — " + bold(s.Name) + " · " + s.Title
}

func setupStepHeader(s setupStep) string {
	return setupStepTitle(s, len(setupStepCatalog())) + "\n  why: " + dim(s.Why)
}

func (c *setupRun) header(s setupStep) {
	fmt.Printf("\n%s\n", setupStepHeader(s))
}

// readLine reads one prompt answer. EOF behaves as quit: a half-typed run
// exits 0 with everything recorded so far preserved.
//
// LOCA-51: "g" at ANY prompt is the GUI handoff — the wizard moves to the
// browser and this run ends cleanly (the state file is shared, so either
// face resumes where the other stopped). A failed handoff (headless machine,
// no panel) keeps the run in the terminal: the returned "g" falls through
// every caller's default, which re-asks.
func (c *setupRun) readLine() string {
	line, err := c.in.ReadString('\n')
	if err != nil && line == "" {
		return "q"
	}
	v := strings.TrimRight(line, "\r\n")
	if strings.EqualFold(strings.TrimSpace(v), "g") {
		return c.handoffOrSelf()
	}
	return v
}

// handoffOrSelf performs the [g] handoff: bring the panel up, open the
// browser, release the run lock (the browser face drives now) and end this
// run with everything recorded so far preserved.
func (c *setupRun) handoffOrSelf() string {
	url, herr := setupWizardHandoff()
	if herr != nil {
		// LOCA-101: a failed handoff is a degraded path — red, with the
		// terminal fallback it falls back to.
		fmt.Printf("%s\n", red(fmt.Sprintf("GUI handoff failed (%v) — continuing in the terminal.", herr)))
		return "g"
	}
	fmt.Printf("Handed to the browser: %s\n", amber(url))
	fmt.Println("The wizard continues there — this run ends; re-run `agenty setup` to come back to the terminal.")
	if c.lock != nil {
		_ = c.lock.Close() // the browser face drives the wizard now
		c.lock = nil
	}
	os.Exit(0)
	return "q" // unreachable — the clean exit above is the handoff
}

// recordStep records one step's outcome and saves the state immediately.
func (c *setupRun) recordStep(s setupStep, status string, answers map[string]string) error {
	c.state.record(s.Name, status, answers)
	if err := c.state.save(c.statePath); err != nil {
		return fmt.Errorf("cannot save wizard state (%s): %w", c.statePath, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// step 1 — welcome
// ---------------------------------------------------------------------------

func stepWelcomeRun(c *setupRun, s setupStep) error {
	c.header(s)
	fmt.Println()
	fmt.Println("This wizard takes a fresh install to a running system: engine endpoint,")
	fmt.Println("board credentials, project mapping, then (as they land) the design tool,")
	fmt.Println("watcher knobs, the settings panel and a final health-check summary.")
	fmt.Println()
	fmt.Println("Progress is resumable — state lives in ~/.local/state/agenty/setup.json,")
	fmt.Println("a concurrent run is refused by a lock file, and nothing is written until")
	fmt.Println("a step validates.")
	if c.yes {
		return c.recordStep(s, "done", map[string]string{"mode": "guided"})
	}
	for {
		// LOCA-101: on a terminal run the guidance arrow leads the question;
		// a piped run keeps today's bytes exactly (the smoke suite pins them).
		prompt := "Run the guided setup? [Enter = yes, r = redo this step, q = quit, g = hand to the browser]: "
		if colourOn() {
			prompt = amber("›") + " " + prompt
		}
		fmt.Print("\n" + prompt)
		switch strings.ToLower(strings.TrimSpace(c.readLine())) {
		case "":
			return c.recordStep(s, "done", map[string]string{"mode": "guided"})
		case "r":
			continue // re-ask — a wizard never traps the user in a decision
		case "q", "quit":
			return errSetupQuit
		}
	}
}

// ---------------------------------------------------------------------------
// step 2 — engine (LLM endpoint + model)
//
// LOCA-76: the step is endpoint-aware. With AGENTY_VLLM_URL set the resolver
// never reads the registry, so the step keeps the legacy URL+model contract
// below (stepEngineOverrideRun); without the override it is the registry's
// face — catalog, pick or add (setup_endpoints.go).
// ---------------------------------------------------------------------------

// engineDefaultURL is the resume chain: a recorded answer (an earlier wizard
// run) wins, then AGENTY_VLLM_URL, then the built-in default. Unit-pinned.
func engineDefaultURL(recorded map[string]string, envGet func(string) string) string {
	if recorded != nil {
		if u := recorded["url"]; u != "" {
			return u
		}
	}
	if u := envGet("AGENTY_VLLM_URL"); u != "" {
		return u
	}
	return "http://localhost:8000"
}

// engineHint prints the shell-profile persistence lines — the state file is
// the wizard's own memory; the shell's environment is what every OTHER
// process (wrapper, watcher spawns) reads.
func engineHint(url, model string) {
	// LOCA-101: the confirmation is healthy (sage); the lines to paste are
	// the action (amber). Piped runs keep today's bytes.
	fmt.Printf("%s To make the engine stick for every shell, add to ~/.bashrc:\n", sage("Recorded."))
	fmt.Printf("  %s\n  %s\n", amber("export AGENTY_VLLM_URL="+url), amber("export AGENTY_MODEL="+model))
}

// stepEngineRun picks the world the step lives in: the escape hatch
// (AGENTY_VLLM_URL set) keeps the legacy contract, everything else is the
// endpoint registry.
func stepEngineRun(c *setupRun, s setupStep) error {
	if os.Getenv("AGENTY_VLLM_URL") != "" {
		return stepEngineOverrideRun(c, s)
	}
	return stepEngineEndpointRun(c, s)
}

// stepEngineOverrideRun is the legacy URL+model contract — the escape-hatch
// world where AGENTY_VLLM_URL is set and the registry is never consulted.
func stepEngineOverrideRun(c *setupRun, s setupStep) error {
	prev := c.state.Steps[s.Name]
	recorded := prev.Answers
	c.header(s)

	defaultURL := engineDefaultURL(recorded, os.Getenv)
	defaultModel := recorded["model"]

	if c.yes {
		// --yes: validate live with the defaults, refuse rather than write a
		// guess. (The resume loop only reaches a done/skipped step here when
		// the run was an explicit --step, which re-validates by design.)
		body := c.fetchModels(defaultURL)
		if body == "" {
			return &setupRefusal{fmt.Sprintf("vLLM at %s unreachable — start it or fix AGENTY_VLLM_URL", defaultURL)}
		}
		models, err := parseModels(body)
		if err != nil {
			return &setupRefusal{fmt.Sprintf("vLLM at %s answered an unreadable model list: %v", defaultURL, err)}
		}
		model := defaultModel
		if model == "" {
			model = os.Getenv("AGENTY_MODEL")
		}
		if model != "" && !modelsServed(models, model) {
			return &setupRefusal{fmt.Sprintf("model '%s' is not served by the engine at %s", model, defaultURL)}
		}
		if model == "" {
			model = defaultModelID(models)
			if model == "" {
				return &setupRefusal{fmt.Sprintf("vLLM at %s reports no models", defaultURL)}
			}
		}
		if err := c.recordStep(s, "done", map[string]string{"url": defaultURL, "model": model}); err != nil {
			return err
		}
		fmt.Printf("%s %s · model %s\n", sage("Engine OK:"), defaultURL, model)
		engineHint(defaultURL, model)
		return nil
	}

	// interactive — URL loop: a bad URL re-asks, never advances on a guess.
	for {
		url := defaultURL
		fmt.Printf("vLLM URL [%s]: ", url)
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
		case "":
		default:
			url = in
		}
		body := c.fetchModels(url)
		if body == "" {
			fmt.Printf("%s\n", red(fmt.Sprintf("vLLM at %s is unreachable — re-enter a URL, 's' skips this step, 'q' quits.", url)))
			continue
		}
		models, err := parseModels(body)
		if err != nil {
			fmt.Printf("vLLM at %s answered an unreadable model list (%v) — retry, 's' skips, 'q' quits.\n", url, err)
			continue
		}
		if len(models) == 0 {
			fmt.Printf("vLLM at %s reports no models — retry, 's' skips, 'q' quits.\n", url)
			continue
		}
		// default pick: the recorded model if still served, else the wrapper's
		// own default (largest max_model_len).
		def := recorded["model"]
		if def == "" || !modelsServed(models, def) {
			def = os.Getenv("AGENTY_MODEL")
		}
		if def == "" || !modelsServed(models, def) {
			def = defaultModelID(models)
		}
		if len(models) >= 2 {
			fmt.Printf("Models served by vLLM at %s:\n", url)
			for i, m := range models {
				tag := ""
				if m.ID == def {
					tag = "   (default)"
				}
				fmt.Printf("  [%d]  %s%s\n", i+1, wBold(m.ID), tag)
			}
		}
		model := def
		for {
			fmt.Printf("Model [Enter for default (%s)]: ", def)
			sel := strings.TrimSpace(c.readLine())
			switch strings.ToLower(sel) {
			case "q", "quit":
				return errSetupQuit
			case "s", "skip":
				if err := c.recordStep(s, "skipped", nil); err != nil {
					return err
				}
				fmt.Println("Engine step skipped — nothing written for it.")
				return nil
			case "":
				model = def
			default:
				if n, perr := strconv.Atoi(sel); perr == nil && n >= 1 && n <= len(models) {
					model = models[n-1].ID
				} else {
					fmt.Printf("invalid selection '%s' — re-enter.\n", sel)
					continue
				}
			}
			break
		}
		if err := c.recordStep(s, "done", map[string]string{"url": url, "model": model}); err != nil {
			return err
		}
		fmt.Printf("%s %s · model %s\n", sage("Engine OK:"), url, model)
		engineHint(url, model)
		return nil
	}
}

func modelsServed(models []vllmModel, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// step 3 — board (Paca credentials + project mapping)
// ---------------------------------------------------------------------------

// usableSecret reports whether a credential-shaped value is actually set:
// blanks and the template's <REPLACE_ME:…> placeholders count as unset (the
// install seeds placeholders, and a seeded file must never validate). LOCA-50
// generalises the rule the board step started with — the doop token rides
// the same contract.
func usableSecret(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.HasPrefix(v, "<REPLACE_ME")
}

// usablePacaKey reports whether a Paca API key can actually authenticate:
// the same rule as usableSecret, kept named for the board step's docs.
func usablePacaKey(v string) bool { return usableSecret(v) }

// boardFetch validates credentials against the live board: GET /api/v1/projects
// (the same route the watcher's reads ride on). Returns (statusCode, items,
// error): a server-side refusal is (4xx, nil, nil); an unreachable board or an
// unreadable answer is (code, nil, err) — distinct cases the runner reports
// differently. Unit-pinned.
func boardFetch(apiURL, key, agent string) (int, []boardItem, error) {
	apiURL = strings.TrimRight(apiURL, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL+"/api/v1/projects", nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-API-Key", key)
	if agent != "" {
		req.Header.Set("X-Agent-ID", agent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, nil, nil
	}
	r, ok := decodeBoard(string(body))
	if !ok || !r.Success {
		return resp.StatusCode, nil, fmt.Errorf("board answer is not the paca envelope")
	}
	return resp.StatusCode, r.Data.Items, nil
}

// boardApplyMCP writes the paca entry into mcp-keep.json — ONE entry merged
// into the existing document (mergeMCP's full-document semantics belong to
// the panel and would delete other servers), mode 600, wizard-tagged backup,
// complete no-op when nothing changes. Returns whether a write happened.
func boardApplyMCP(path, key, agentID, apiURL string) (bool, error) {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return false, fmt.Errorf("%s is not valid JSON — fix it first: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	paca, _ := servers["paca"].(map[string]any)
	if paca == nil {
		paca = map[string]any{}
	}
	env, _ := paca["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	if key != "" {
		env["PACA_API_KEY"] = key
	}
	env["PACA_API_URL"] = apiURL
	if agentID != "" {
		env["PACA_AGENT_ID"] = agentID
	} else {
		delete(env, "PACA_AGENT_ID")
	}
	paca["env"] = env
	servers["paca"] = paca
	doc["mcpServers"] = servers

	content, err := marshalMCP(doc)
	if err != nil {
		return false, err
	}
	// Idempotence BEFORE the write: identical content is a complete no-op —
	// no write, no backup (the contract install.sh and the panel hold).
	if cur, err := os.ReadFile(path); err == nil && string(cur) == content {
		return false, nil
	}
	if _, err := writeAtomicModeTag(path, content, 0o600, wizardBackupTag); err != nil {
		return false, err
	}
	return true, nil
}

// mcpPacaValues reads the current paca credentials + URL from mcp-keep.json —
// all "" when absent or unreadable (the wizard treats unreadable as unset;
// the write path is the one that refuses a corrupt file).
func mcpPacaValues(path string) (key, agent, apiURL string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", ""
	}
	var doc struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return "", "", ""
	}
	e := doc.MCPServers["paca"].Env
	return e["PACA_API_KEY"], e["PACA_AGENT_ID"], e["PACA_API_URL"]
}

// readSecretLine reads one masked line from the controlling terminal (stty
// -echo dance — no x/term in a stdlib-only binary). Without a tty it falls
// back to a plain line read; interactive-only path.
func readSecretLine(prompt string, in *bufio.Reader) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		fmt.Print(prompt)
		line, rerr := in.ReadString('\n')
		return strings.TrimRight(line, "\r\n"), rerr
	}
	defer tty.Close()
	off := exec.Command("stty", "-echo")
	off.Stdin = tty
	_ = off.Run()
	defer func() {
		on := exec.Command("stty", "echo")
		on.Stdin = tty
		_ = on.Run()
	}()
	fmt.Print(prompt)
	line, rerr := bufio.NewReader(tty).ReadString('\n')
	fmt.Println()
	return strings.TrimRight(line, "\r\n"), rerr
}

func stepBoardRun(c *setupRun, s setupStep) error {
	prev := c.state.Steps[s.Name]
	recorded := prev.Answers
	c.header(s)

	existingKey, existingAgent, existingURL := mcpPacaValues(c.mcpPath)
	defaultURL := recorded["api_url"]
	if defaultURL == "" {
		defaultURL = existingURL
	}
	if defaultURL == "" {
		defaultURL = "http://127.0.0.1:8002"
	}
	defaultAgent := recorded["agent_id"]
	if defaultAgent == "" {
		defaultAgent = existingAgent
	}

	if c.yes {
		// --yes cannot ask for a key: it validates the SEEDED credentials
		// live. No usable key, a refused key or an unreachable board is a
		// refusal — the run stops with nothing written (pinned by smoke w5/w5b).
		if !usablePacaKey(existingKey) {
			return &setupRefusal{"no usable PACA_API_KEY — seed ~/.config/agenty/mcp-keep.json or run the wizard interactively"}
		}
		code, items, err := c.boardGet(defaultURL, existingKey, defaultAgent)
		if err != nil && code == 0 {
			return &setupRefusal{fmt.Sprintf("the board at %s is unreachable — start it or fix the URL, then re-run", defaultURL)}
		}
		if err != nil {
			return &setupRefusal{fmt.Sprintf("the board at %s answered an unreadable response: %v", defaultURL, err)}
		}
		if code == 401 || code == 403 {
			return &setupRefusal{fmt.Sprintf("the board rejected the key (HTTP %d)", code)}
		}
		if code >= 400 {
			return &setupRefusal{fmt.Sprintf("the board answered HTTP %d", code)}
		}
		if err := c.recordStep(s, "done", map[string]string{"api_url": defaultURL, "agent_id": defaultAgent}); err != nil {
			return err
		}
		fmt.Printf("%s %s · %d projects visible · agent %s\n", sage("Board OK:"), defaultURL, len(items), agentOrNone(defaultAgent))
		fmt.Println("Project mapping is skipped in unattended runs — paca-projects.json untouched;")
		fmt.Println("re-run `agenty setup --step board` interactively to map the repo dirs.")
		return nil
	}

	// interactive — URL + agent prompts, then masked key entry, then ONE
	// live validation loop (a refused key re-asks; the board is never
	// written to before it accepts).
	url := defaultURL
	fmt.Printf("Paca API URL [%s]: ", url)
	if in := strings.TrimSpace(c.readLine()); in != "" {
		if strings.ToLower(in) == "q" {
			return errSetupQuit
		}
		url = in
	}
	fmt.Printf("Paca agent id [%s]: ", agentOrNone(defaultAgent))
	agent := defaultAgent
	if in := strings.TrimSpace(c.readLine()); in != "" {
		if strings.ToLower(in) == "q" {
			return errSetupQuit
		}
		agent = in
	}
	key := existingKey
	if usablePacaKey(existingKey) {
		fmt.Println("A PACA_API_KEY is already set — Enter keeps it (never echoed), type to replace.")
		typed, rerr := readSecretLine("Paca API key (masked): ", c.in)
		if rerr != nil && strings.TrimSpace(typed) == "" {
			return errSetupQuit
		}
		if strings.TrimSpace(typed) != "" {
			key = strings.TrimSpace(typed)
		}
	} else {
		fmt.Println("No usable PACA_API_KEY yet — enter it (masked, never echoed).")
		typed, rerr := readSecretLine("Paca API key (masked): ", c.in)
		if rerr != nil && strings.TrimSpace(typed) == "" {
			return errSetupQuit
		}
		key = strings.TrimSpace(typed)
	}
	if !usablePacaKey(key) {
		if err := c.recordStep(s, "skipped", nil); err != nil {
			return err
		}
		fmt.Println("Board step skipped — mcp-keep.json untouched.")
		return nil
	}
	for {
		code, items, err := c.boardGet(url, key, agent)
		if err != nil && code == 0 {
			fmt.Printf("%s\n", red(fmt.Sprintf("The board at %s is unreachable — re-enter the URL, 's' skips this step, 'q' quits.", url)))
			in := strings.TrimSpace(c.readLine())
			if strings.ToLower(in) == "q" {
				return errSetupQuit
			}
			if strings.ToLower(in) == "s" {
				if rerr := c.recordStep(s, "skipped", nil); rerr != nil {
					return rerr
				}
				return nil
			}
			if in != "" {
				url = in
			}
			continue
		}
		if err != nil {
			fmt.Printf("The board at %s answered an unreadable response (%v) — retry, 's' skips, 'q' quits.\n", url, err)
			in := strings.TrimSpace(c.readLine())
			if strings.ToLower(in) == "q" {
				return errSetupQuit
			}
			if strings.ToLower(in) == "s" {
				if rerr := c.recordStep(s, "skipped", nil); rerr != nil {
					return rerr
				}
				return nil
			}
			continue
		}
		if code == 401 || code == 403 {
			fmt.Printf("%s\n", red(fmt.Sprintf("The board rejected the key (HTTP %d) — re-enter, 's' skips this step, 'q' quits.", code)))
			in := strings.TrimSpace(c.readLine())
			if strings.ToLower(in) == "q" {
				return errSetupQuit
			}
			if strings.ToLower(in) == "s" {
				if rerr := c.recordStep(s, "skipped", nil); rerr != nil {
					return rerr
				}
				return nil
			}
			typed, rerr := readSecretLine("Paca API key (masked): ", c.in)
			if rerr != nil && strings.TrimSpace(typed) == "" {
				return errSetupQuit
			}
			if strings.TrimSpace(typed) != "" {
				key = strings.TrimSpace(typed)
			}
			continue
		}
		if code >= 400 {
			fmt.Printf("The board answered HTTP %d — retry, 's' skips this step, 'q' quits.\n", code)
			in := strings.TrimSpace(c.readLine())
			if strings.ToLower(in) == "q" {
				return errSetupQuit
			}
			if strings.ToLower(in) == "s" {
				if rerr := c.recordStep(s, "skipped", nil); rerr != nil {
					return rerr
				}
				return nil
			}
			continue
		}

		// validated — write the credential entry (single-entry merge, mode 600)
		changed, err := boardApplyMCP(c.mcpPath, key, agent, url)
		if err != nil {
			return fmt.Errorf("cannot write %s: %w", c.mcpPath, err)
		}
		if changed {
			fmt.Println(sage(fmt.Sprintf("Board credentials written to %s (mode 600, backup kept).", c.mcpPath)))
		} else {
			fmt.Println("Board credentials already recorded — mcp-keep.json unchanged.")
		}
		if err := c.recordStep(s, "done", map[string]string{"api_url": url, "agent_id": agent}); err != nil {
			return err
		}

		// project mapping: the scan dirs are the repo roots to map; already-
		// mapped ones are shown, unmapped ones offered the live pick-list.
		c.mapProjects(items)
		return nil
	}
}

func agentOrNone(agent string) string {
	if agent == "" {
		return "(none)"
	}
	return agent
}

// mapProjects offers the fetched project pick-list for every unmapped scan
// dir. An interactive-only face: under --yes the step records and leaves
// paca-projects.json untouched.
func (c *setupRun) mapProjects(items []boardItem) {
	dirs := scanDirsFromConf(c.watchConf, c.home)
	existing := readStringMap(c.mapPath)
	var pending []string
	for _, d := range dirs {
		if _, ok := existing[d]; ok {
			fmt.Printf("  mapped: %s → %s\n", d, existing[d])
			continue
		}
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue // a scan dir that does not exist yet has nothing to map
		}
		pending = append(pending, d)
	}
	if len(pending) == 0 {
		fmt.Println("  every scan dir is already mapped (or none exists) — paca-projects.json untouched.")
		return
	}
	if len(items) == 0 {
		fmt.Println("  the board answered no projects — mapping skipped (re-run --step board when boards exist).")
		return
	}
	fmt.Println("Map this machine's repo dirs to Paca projects (picked from the live list — never typed):")
	for i, it := range items {
		fmt.Printf("  [%d]  %s  (%s)\n", i+1, it.Name, it.ID)
	}
	mapping := map[string]string{}
	for _, d := range pending {
		fmt.Printf("  %s → which project? [1-%d, Enter skips]: ", d, len(items))
		in := strings.TrimSpace(c.readLine())
		if n, err := strconv.Atoi(in); err == nil && n >= 1 && n <= len(items) {
			mapping[d] = items[n-1].ID
		}
	}
	if len(mapping) == 0 {
		fmt.Println("  nothing mapped — paca-projects.json untouched.")
		return
	}
	changed, err := projectMapMerge(c.mapPath, mapping)
	if err != nil {
		fmt.Printf("  cannot write %s: %v\n", c.mapPath, err)
		return
	}
	if changed {
		fmt.Printf("  %s\n", sage(fmt.Sprintf("project map updated in %s (backup kept).", c.mapPath)))
	}
}

// projectMapMerge merges dir→project-id mappings into the map file,
// preserving every existing entry; identical merges are a complete no-op.
// Unit-pinned.
func projectMapMerge(path string, mappings map[string]string) (bool, error) {
	doc := map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return false, fmt.Errorf("%s is not valid JSON — fix it first: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	for d, pid := range mappings {
		doc[d] = pid
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	content := string(b) + "\n"
	if cur, err := os.ReadFile(path); err == nil && string(cur) == content {
		return false, nil // idempotent no-op — the contract install.sh holds
	}
	if _, err := writeAtomicModeTag(path, content, 0o644, wizardBackupTag); err != nil {
		return false, err
	}
	return true, nil
}

// readStringMap reads a flat string→string JSON map ("" when absent).
func readStringMap(path string) map[string]string {
	m := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	json.Unmarshal(b, &m)
	return m
}

// scanDirsFromConf reads WATCH_SCAN_DIRS the way the watcher does — quoted
// value, comment tail stripped — and falls back to the knob catalog's default
// ($HOME/work). Expansion uses the PASSED home, not os.Getenv: confValue
// expands from the process env, which would leak the wizard's own HOME into
// a sandboxed run's dirs. Unit-pinned.
func scanDirsFromConf(confPath, home string) []string {
	val := ""
	if lines, err := readConfLines(confPath); err == nil {
		for _, raw := range lines {
			if confLineKey(raw) != "WATCH_SCAN_DIRS" {
				continue
			}
			eq := strings.Index(raw, "=")
			tok, _ := splitConfValue(strings.TrimLeft(raw[eq+1:], " \t"))
			// unquote the literal token (splitConfValue keeps the quotes)
			if len(tok) >= 2 && (tok[0] == '"' || tok[0] == '\'') && tok[len(tok)-1] == tok[0] {
				tok = tok[1 : len(tok)-1]
			}
			val = tok
			break
		}
	}
	if strings.TrimSpace(val) == "" {
		val = "$HOME/work"
	}
	var out []string
	for _, d := range strings.Fields(val) {
		d = strings.ReplaceAll(d, "$HOME", home)
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// step 4 — design (doop token + URL, optional)
// ---------------------------------------------------------------------------

// validHTTPURL reports whether u is an absolute http(s) URL with a host —
// the shape a doop MCP client needs. The schema check every step owes the
// plan: validate the answer before anything is written.
func validHTTPURL(u string) bool {
	parsed, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	return parsed.Host != ""
}

// mcpDoopValues reads the current doop URL + token from mcp-keep.json —
// all "" when absent or unreadable (unset; the read path never refuses, the
// write path is the one that does — the board step's rule).
func mcpDoopValues(path string) (url, token string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	var doc struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return "", ""
	}
	d := doc.MCPServers["doop"]
	return d.URL, d.Headers["Authorization"]
}

// doopApplyMCP writes the doop entry into mcp-keep.json — ONE entry merged
// into the existing document (the board step's single-entry-merge rule:
// every other server survives untouched), mode 600, wizard-tagged backup,
// complete no-op when nothing changes. Returns whether a write happened.
// The token lands ONLY here — never in the state file, never in a log.
func doopApplyMCP(path, url, token string) (bool, error) {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return false, fmt.Errorf("%s is not valid JSON — fix it first: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	doop, _ := servers["doop"].(map[string]any)
	if doop == nil {
		doop = map[string]any{}
	}
	doop["type"] = "http"
	if url != "" {
		doop["url"] = url
	}
	headers, _ := doop["headers"].(map[string]any)
	if headers == nil {
		headers = map[string]any{}
	}
	if token != "" {
		headers["Authorization"] = token
	}
	doop["headers"] = headers
	servers["doop"] = doop
	doc["mcpServers"] = servers

	content, err := marshalMCP(doc)
	if err != nil {
		return false, err
	}
	// idempotence BEFORE the write: identical content is a complete no-op
	if cur, err := os.ReadFile(path); err == nil && string(cur) == content {
		return false, nil
	}
	if _, err := writeAtomicModeTag(path, content, 0o600, wizardBackupTag); err != nil {
		return false, err
	}
	return true, nil
}

func stepDesignRun(c *setupRun, s setupStep) error {
	prev := c.state.Steps[s.Name]
	recorded := prev.Answers
	c.header(s)

	existingURL, existingToken := mcpDoopValues(c.mcpPath)
	defaultURL := recorded["url"]
	if defaultURL == "" {
		defaultURL = existingURL
	}

	if c.yes {
		// --yes: the step is OPTIONAL — a machine without doop must never be
		// refused for it (the catalog says "optional, skippable"). A usable
		// existing token records done; anything else records skipped and
		// writes nothing.
		if usableSecret(existingToken) {
			var answers map[string]string
			if defaultURL != "" {
				answers = map[string]string{"url": defaultURL}
			}
			if err := c.recordStep(s, "done", answers); err != nil {
				return err
			}
			fmt.Println("Doop: a token is already set — design step recorded (token never echoed).")
			return nil
		}
		if err := c.recordStep(s, "skipped", nil); err != nil {
			return err
		}
		fmt.Println("Design step skipped — no usable doop token (optional; mcp-keep.json untouched).")
		return nil
	}

	// interactive — URL prompt, then masked token entry; a run with nothing
	// to write records skipped and touches no file.
	for {
		url := defaultURL
		fmt.Printf("Doop URL [%s]: ", agentOrNone(url))
		in := strings.TrimSpace(c.readLine())
		switch strings.ToLower(in) {
		case "q", "quit":
			return errSetupQuit
		case "s", "skip":
			if err := c.recordStep(s, "skipped", nil); err != nil {
				return err
			}
			fmt.Println("Design step skipped — mcp-keep.json untouched.")
			return nil
		case "":
			// keep the default (may be empty — the checks below decide)
		case "r":
			continue
		default:
			url = in
		}
		if url == "" {
			if !usableSecret(existingToken) {
				// nothing anywhere: an optional step with no input is skipped
				if err := c.recordStep(s, "skipped", nil); err != nil {
					return err
				}
				fmt.Println("Design step skipped — no doop URL or token given; mcp-keep.json untouched.")
				return nil
			}
			fmt.Println("The doop entry needs a URL — re-enter one, 's' skips, 'q' quits.")
			continue
		}
		if !validHTTPURL(url) {
			fmt.Printf("'%s' is not an http(s) URL — re-enter, 's' skips, 'q' quits.\n", url)
			continue
		}
		token := existingToken
		if usableSecret(existingToken) {
			fmt.Println("A doop token is already set — Enter keeps it (never echoed), type to replace.")
		} else {
			fmt.Println("Enter the doop token (masked, never echoed).")
		}
		typed, rerr := readSecretLine("Doop token (masked): ", c.in)
		if rerr != nil && strings.TrimSpace(typed) == "" {
			return errSetupQuit
		}
		if strings.TrimSpace(typed) != "" {
			token = strings.TrimSpace(typed)
		}
		if !usableSecret(token) {
			if err := c.recordStep(s, "skipped", nil); err != nil {
				return err
			}
			fmt.Println("Design step skipped — no usable token; mcp-keep.json untouched.")
			return nil
		}
		changed, err := doopApplyMCP(c.mcpPath, url, token)
		if err != nil {
			return fmt.Errorf("cannot write %s: %w", c.mcpPath, err)
		}
		if changed {
			fmt.Println(sage(fmt.Sprintf("Doop entry written to %s (mode 600, backup kept) — the token is never echoed or logged.", c.mcpPath)))
		} else {
			fmt.Println("Doop entry already recorded — mcp-keep.json unchanged.")
		}
		if err := c.recordStep(s, "done", map[string]string{"url": url}); err != nil {
			return err
		}
		return nil
	}
}

// ---------------------------------------------------------------------------
// step 5 — watcher knobs (the panel's catalog is the single source)
// ---------------------------------------------------------------------------

// confKnobIssueLines returns the first invalid value among parsed conf
// lines, with the panel's own validation message (validateKnobValue — one
// catalog, one message, so the wizard can never drift from the panel). An
// unlisted key is "raw" and passes; an empty line set is a clean no-op.
func confKnobIssueLines(lines []string, catalog map[string]knobSpec) error {
	for _, raw := range lines {
		key := confLineKey(raw)
		if key == "" {
			continue
		}
		eq := strings.Index(raw, "=")
		rest := strings.TrimLeft(raw[eq+1:], " \t")
		tok, _ := splitConfValue(rest)
		typ := "raw"
		if spec, known := catalog[key]; known {
			typ = spec.typ
		}
		if err := validateKnobValue(key, typ, confValue(tok)); err != nil {
			return err
		}
	}
	return nil
}

// confKnobIssue is confKnobIssueLines over a file: a missing conf is a
// clean no-op (the catalog defaults stand until something is written).
func confKnobIssue(path string, catalog map[string]knobSpec) error {
	lines, err := readConfLines(path)
	if err != nil {
		return err
	}
	return confKnobIssueLines(lines, catalog)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func stepWatcherRun(c *setupRun, s setupStep) error {
	c.header(s)

	issue := confKnobIssue(c.watchConf, watchKnobs)
	if c.yes {
		// --yes validates and adopts — it never rewrites: the catalog
		// defaults stand, an absent or valid watch.conf is left byte-for-byte
		// alone, and an invalid value refuses the run with the panel's own
		// message (pinned by smoke w10).
		if issue != nil {
			return &setupRefusal{issue.Error()}
		}
		if err := c.recordStep(s, "done", map[string]string{"knobs": "validated"}); err != nil {
			return err
		}
		if _, serr := os.Stat(c.watchConf); serr != nil {
			fmt.Println("Watcher knobs: no watch.conf yet — the catalog defaults stand; nothing written.")
		} else {
			fmt.Println("Watcher knobs: every value in watch.conf validates (the panel's own checks). Nothing written.")
		}
		return nil
	}

	if issue != nil {
		fmt.Printf("watch.conf holds an invalid value — %s\n", issue)
		fmt.Println("Fix it below (KEY=VALUE), or 's' skips this step.")
	}
	keys, lines, err := confKeys(c.watchConf, watchKnobs)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", c.watchConf, err)
	}
	changed := []string{}
	// the wizard's headline knob: scan dirs — step 3's project mapping reads
	// them, and the catalog's doc line says what they are.
	scanSpec := watchKnobs["WATCH_SCAN_DIRS"]
	for {
		fmt.Printf("WATCH_SCAN_DIRS — %s [Enter keeps, current: %s]: ", scanSpec.doc, keys["WATCH_SCAN_DIRS"].Value)
		in := strings.TrimSpace(c.readLine())
		switch strings.ToLower(in) {
		case "q", "quit":
			return errSetupQuit
		case "s", "skip":
			if err := c.recordStep(s, "skipped", nil); err != nil {
				return err
			}
			fmt.Println("Watcher step skipped — nothing written.")
			return nil
		case "r":
			continue
		case "":
			// keep — fall through to the generic loop
		default:
			if err := validateKnobValue("WATCH_SCAN_DIRS", scanSpec.typ, in); err != nil {
				fmt.Printf("  %s — re-enter.\n", err)
				continue
			}
			next, ch, err := setConfValueTag(lines, "WATCH_SCAN_DIRS", in, "agenty setup")
			if err != nil {
				fmt.Printf("  %s — re-enter.\n", err)
				continue
			}
			lines = next
			if ch {
				changed = append(changed, "WATCH_SCAN_DIRS")
			}
		}
		break
	}
	// generic: any other knob by name — the catalog (or the file) decides
	// what is known, and validateKnobValue is the panel's own check.
	for {
		fmt.Print("Change another knob (KEY=VALUE — Enter = finish, q = quit): ")
		in := strings.TrimSpace(c.readLine())
		if in == "" || strings.ToLower(in) == "s" {
			break // finish
		}
		if strings.ToLower(in) == "q" {
			return errSetupQuit
		}
		key, val, ok := strings.Cut(in, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !ok || key == "" || !isIdent(key) {
			fmt.Printf("  '%s' is not KEY=VALUE — retry, or Enter to finish.\n", in)
			continue
		}
		spec, known := watchKnobs[key]
		inFile := false
		for _, raw := range lines {
			if confLineKey(raw) == key {
				inFile = true
				break
			}
		}
		if !known && !inFile {
			fmt.Printf("  %s is not a known watch.conf knob — the catalog is the single source; the panel's Watchers screen lists them all.\n", key)
			continue
		}
		typ := "raw"
		if known {
			typ = spec.typ
		} else if v, ok2 := keys[key]; ok2 {
			typ = v.Type
		}
		// a quoted value is parsed the way the file's own parser reads it
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') {
			val = confValue(val)
		}
		if err := validateKnobValue(key, typ, val); err != nil {
			fmt.Printf("  %s — re-enter, or Enter to finish.\n", err)
			continue
		}
		next, ch, err := setConfValueTag(lines, key, val, "agenty setup")
		if err != nil {
			fmt.Printf("  %s — re-enter, or Enter to finish.\n", err)
			continue
		}
		lines = next
		if ch && !containsString(changed, key) {
			changed = append(changed, key)
		}
		fmt.Printf("  %s set.\n", key)
	}
	// finish: re-validate the in-memory lines — a file that still holds an
	// invalid value records skipped and writes nothing (a skipped step never
	// half-applies); a clean edit set is written atomically, wizard-tagged.
	if err := confKnobIssueLines(lines, watchKnobs); err != nil {
		fmt.Printf("watch.conf still holds an invalid value — %s\n", err)
		fmt.Println("The step is recorded skipped and nothing is written; fix it via the panel or re-run.")
		if rerr := c.recordStep(s, "skipped", nil); rerr != nil {
			return rerr
		}
		return nil
	}
	knobsAnswer := "kept"
	if len(changed) > 0 {
		knobsAnswer = strings.Join(changed, ",")
	}
	if err := c.recordStep(s, "done", map[string]string{"knobs": knobsAnswer}); err != nil {
		return err
	}
	if len(changed) == 0 {
		fmt.Println("Watcher knobs kept — watch.conf untouched.")
		return nil
	}
	if _, werr := writeAtomicModeTag(c.watchConf, renderConfLines(lines), 0o644, wizardBackupTag); werr != nil {
		return fmt.Errorf("cannot write %s: %w", c.watchConf, werr)
	}
	fmt.Printf("%s: %s\n", sage(fmt.Sprintf("Watcher knobs written to %s (backup kept)", c.watchConf)), knobsAnswer)
	return nil
}

// ---------------------------------------------------------------------------
// step 6 — settings panel (enable offer, port/bind, PAM reminder)
// ---------------------------------------------------------------------------

// panelPortIssue is the panel's own int check plus the port range — the
// wizard refuses a port the panel could not listen on, in the panel's voice.
func panelPortIssue(val string) error {
	if err := validateKnobValue("PANEL_PORT", "int", val); err != nil {
		return err
	}
	n, _ := atoiSafe(val)
	if n < 1 || n > 65535 {
		return fmt.Errorf("PANEL_PORT: wants a port number (1-65535)")
	}
	return nil
}

func stepPanelRun(c *setupRun, s setupStep) error {
	prev := c.state.Steps[s.Name]
	recorded := prev.Answers
	c.header(s)

	keys, lines, err := confKeys(c.panelConf, panelKnobs)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", c.panelConf, err)
	}
	port := keys["PANEL_PORT"].Value
	bind := keys["PANEL_BIND"].Value
	if p := recorded["port"]; p != "" {
		port = p // a recorded answer wins — the reconfigure default chain
	}
	if b := recorded["bind"]; b != "" {
		bind = b
	}

	if c.yes {
		// --yes validates and adopts — it never rewrites and never enables a
		// service: enabling stays the installer's / the user's decision.
		if err := panelPortIssue(port); err != nil {
			return &setupRefusal{err.Error()}
		}
		if err := validateKnobValue("PANEL_BIND", "str", bind); err != nil {
			return &setupRefusal{err.Error()}
		}
		if err := c.recordStep(s, "done", map[string]string{"port": port, "bind": bind, "enable": "deferred"}); err != nil {
			return err
		}
		fmt.Printf("Panel: port %s / bind %s validate — nothing written; unattended runs never enable services.\n", port, bind)
		fmt.Println("Enable it interactively, or with: AGENTY_ENABLE_PANEL=1 ./install.sh")
		return nil
	}

	fmt.Println("The settings panel serves the framework's config screens in a browser")
	fmt.Println("(sign in with your machine account — the panel stays on this machine by default).")
	enable := "no"
	fmt.Print("Enable the panel service (agenty-panel.service)? [Enter = yes, n = no]: ")
	in := strings.ToLower(strings.TrimSpace(c.readLine()))
	switch in {
	case "q", "quit":
		return errSetupQuit
	case "n", "no":
		fmt.Println("Panel service left off — enable it any time by re-running this step,")
		fmt.Println("or with: AGENTY_ENABLE_PANEL=1 ./install.sh")
	default:
		unit := filepath.Join(c.home, ".config", "systemd", "user", "agenty-panel.service")
		if _, serr := os.Stat(unit); serr != nil {
			enable = "unit-missing"
			fmt.Printf("The panel unit is not installed (%s) — the wizard never installs units;\n", unit)
			fmt.Println("run: AGENTY_ENABLE_PANEL=1 ./install.sh   (then this step can enable it)")
		} else {
			// the enable logic install.sh already uses — the wizard offers,
			// systemctl decides, and a missing user manager is a note, not an
			// error (the installer's graceful-skip pattern).
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			out, eerr := exec.CommandContext(ctx, "systemctl", "--user", "enable", "agenty-panel.service").CombinedOutput()
			cancel()
			if eerr == nil {
				enable = "yes"
				fmt.Println("Enabled — start it with: systemctl --user start agenty-panel.service")
			} else {
				enable = "failed"
				fmt.Printf("enable failed (%s) — no user manager? run by hand:\n", strings.TrimSpace(string(out)))
				fmt.Println("  systemctl --user enable --now agenty-panel.service")
			}
		}
	}

	// port + bind — the panel reads panel.conf > environment > defaults; the
	// wizard writes the file through the same knob helpers the panel uses.
	for {
		fmt.Printf("PANEL_PORT — %s [%s]: ", panelKnobs["PANEL_PORT"].doc, port)
		in := strings.TrimSpace(c.readLine())
		if strings.ToLower(in) == "q" {
			return errSetupQuit
		}
		if in == "" {
			break
		}
		if err := panelPortIssue(in); err != nil {
			fmt.Printf("  %s — re-enter.\n", err)
			continue
		}
		port = in
		break
	}
	for {
		fmt.Printf("PANEL_BIND — %s [%s]: ", panelKnobs["PANEL_BIND"].doc, bind)
		in := strings.TrimSpace(c.readLine())
		if strings.ToLower(in) == "q" {
			return errSetupQuit
		}
		if in == "" {
			break
		}
		if !isLoopbackBind(in) {
			fmt.Println("  note: a non-loopback bind is REFUSED at panel startup unless")
			fmt.Println("  PANEL_ALLOW_NON_LOOPBACK=1 — the panel stays on this machine by default.")
		}
		bind = in
		break
	}
	edits := [][2]string{}
	if port != keys["PANEL_PORT"].Value {
		edits = append(edits, [2]string{"PANEL_PORT", port})
	}
	if bind != keys["PANEL_BIND"].Value {
		edits = append(edits, [2]string{"PANEL_BIND", bind})
	}
	wrote := false
	for _, e := range edits {
		next, ch, err := setConfValueTag(lines, e[0], e[1], "agenty setup")
		if err != nil {
			return fmt.Errorf("%s: %w", e[0], err)
		}
		lines = next
		wrote = wrote || ch
	}
	if wrote {
		if _, werr := writeAtomicModeTag(c.panelConf, renderConfLines(lines), 0o644, wizardBackupTag); werr != nil {
			return fmt.Errorf("cannot write %s: %w", c.panelConf, werr)
		}
		fmt.Println(sage(fmt.Sprintf("Panel settings written to %s (backup kept).", c.panelConf)))
	} else {
		fmt.Println("Panel settings kept — panel.conf untouched.")
	}
	fmt.Println("Panel sign-in uses your machine account — the same login as this machine.")
	if err := c.recordStep(s, "done", map[string]string{"port": port, "bind": bind, "enable": enable}); err != nil {
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// step 7 — finish (health checks + plain-language summary)
// ---------------------------------------------------------------------------

// finishChecks is the outcome of the framework's own health checks (the
// deploy section's three: the service, the decision table, the log tail).
// Every check REPORTS; none fails the wizard — the run is over, and the
// checks tell the user what to do next.
type finishChecks struct {
	WatcherService string
	WatchStatus    string
	WatchLog       string
}

func runFinishChecks(home string) finishChecks {
	var ck finishChecks
	// 1. the watcher service (systemctl --user is-active)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "is-active", "agenty-watch").CombinedOutput()
	cancel()
	switch {
	case err == nil && strings.TrimSpace(string(out)) == "active":
		ck.WatcherService = "active"
	case err == nil:
		ck.WatcherService = "inactive (systemctl says: " + setupTruncate(strings.TrimSpace(string(out)), 60) + ")"
	default:
		ck.WatcherService = "cannot check (no systemd user session reachable)"
	}
	// 2. the decision table — this very binary, read-only
	if exe, eerr := os.Executable(); eerr != nil {
		ck.WatchStatus = "cannot run (no executable path)"
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, err := exec.CommandContext(ctx, exe, "watch", "--status").CombinedOutput()
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		switch {
		case timedOut:
			ck.WatchStatus = "timed out (30s)"
		case err == nil:
			ck.WatchStatus = "ok — the decision table renders (exit 0)"
		default:
			ck.WatchStatus = "exit " + setupExitCode(err) + " — " + setupTruncate(setupFirstLine(string(out)), 80)
		}
	}
	// 3. the log tail — read only the last 8 KiB (the log grows for weeks)
	logPath := filepath.Join(home, ".local", "state", "agenty", "watch.log")
	if f, oerr := os.Open(logPath); oerr != nil {
		ck.WatchLog = "none yet (the watcher has not logged)"
	} else {
		if st, serr := f.Stat(); serr == nil && st.Size() > 8192 {
			_, _ = f.Seek(st.Size()-8192, io.SeekStart)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		if last := setupLastLine(string(b)); last != "" {
			ck.WatchLog = "last line: " + setupTruncate(last, 100)
		} else {
			ck.WatchLog = "exists but empty"
		}
	}
	return ck
}

func setupExitCode(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strconv.Itoa(ee.ExitCode())
	}
	return "?"
}

func setupFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func setupLastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}

func setupTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// setupFinishText renders the finish summary: every step's outcome (applied
// vs skipped vs pending), the health checks, and the first command to run —
// the plain-language close the plan asks of step 7.
func setupFinishText(steps []setupStep, st *setupState, ck finishChecks) string {
	var b strings.Builder
	b.WriteString("\nSetup summary — what is set:\n")
	for _, s := range steps {
		status := "pending"
		answers := ""
		if st != nil {
			if e := st.Steps[s.Name]; e.Status != "" {
				status = e.Status
			}
			answers = renderSetupAnswers(st.Steps[s.Name].Answers)
		}
		line := fmt.Sprintf("  %d. %-9s %-8s", s.Num, s.Name, status)
		if answers != "" {
			line += "   " + answers
		}
		switch status {
		case "skipped":
			line += "   (skipped — nothing written for it)"
		case "pending":
			line += "   (pending — re-run `agenty setup` to finish)"
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\nHealth checks:\n")
	fmt.Fprintf(&b, "  %-22s %s\n", "watcher service:", ck.WatcherService)
	fmt.Fprintf(&b, "  %-22s %s\n", "agenty watch --status:", ck.WatchStatus)
	fmt.Fprintf(&b, "  %-22s %s\n", "watch.log:", ck.WatchLog)
	b.WriteString("\n")
	if strings.HasPrefix(ck.WatcherService, "active") {
		b.WriteString("Run first: agenty watch --status — the decision table shows what happens next.\n")
	} else {
		b.WriteString("Run first: systemctl --user enable --now agenty-watch\n")
	}
	b.WriteString("Change anything later: agenty setup --step <n|name>, or the settings panel.\n")
	return b.String()
}

func stepFinishRun(c *setupRun, s setupStep) error {
	c.header(s)
	ck := runFinishChecks(c.home)
	answers := map[string]string{
		"watcher_service": ck.WatcherService,
		"watch_status":    ck.WatchStatus,
		"watch_log":       ck.WatchLog,
	}
	if err := c.recordStep(s, "done", answers); err != nil {
		return err
	}
	fmt.Print(setupFinishText(setupStepCatalog(), c.state, ck))
	return nil
}

// ---------------------------------------------------------------------------
// renderers — the strings smoke.sh and the unit tests pin
// ---------------------------------------------------------------------------

func renderSetupAnswers(a map[string]string) string {
	if len(a) == 0 {
		return ""
	}
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+a[k])
	}
	return strings.Join(parts, " ")
}

// setupStatusText renders `--status`: read-only, never creates anything,
// names the next unfinished step. Secrets never appear — answers are the
// non-secret values the steps record.
func setupStatusText(steps []setupStep, st *setupState, statePath string, existed bool) string {
	var b strings.Builder
	b.WriteString("agenty setup — configuration wizard state\n")
	if !existed || st == nil {
		fmt.Fprintf(&b, "state: none yet (%s)\n", statePath)
	} else {
		fmt.Fprintf(&b, "state: %s (updated %s)\n", statePath, st.UpdatedAt)
	}
	b.WriteString("steps:\n")
	next := ""
	for _, s := range steps {
		status := "pending"
		answers := ""
		if st != nil {
			if e := st.Steps[s.Name]; e.Status != "" {
				status = e.Status
			}
			answers = renderSetupAnswers(st.Steps[s.Name].Answers)
		}
		if status != "done" && status != "skipped" && next == "" {
			next = s.Name
		}
		line := fmt.Sprintf("  %d. %-9s %-8s", s.Num, s.Name, status)
		if answers != "" {
			line += "   " + answers
		}
		b.WriteString(line + "\n")
	}
	if next == "" {
		b.WriteString("next: none — every step is done or skipped\n")
	} else {
		b.WriteString("next: " + next + "\n")
	}
	return b.String()
}

// setupGuardText renders the non-TTY guard: the plan (remaining steps only),
// the unattended face, no prompts, no writes.
func setupGuardText(steps []setupStep, st *setupState) string {
	var b strings.Builder
	b.WriteString("agenty setup — non-interactive start: the wizard never prompts from a script.\n")
	b.WriteString("Remaining steps:\n")
	for _, s := range steps {
		status := "pending"
		if st != nil {
			if e := st.Steps[s.Name]; e.Status != "" {
				status = e.Status
			}
		}
		if status == "done" || status == "skipped" {
			continue
		}
		fmt.Fprintf(&b, "  %d. %s — %s\n", s.Num, s.Name, s.Title)
	}
	b.WriteString("\nRun `agenty setup` on a terminal for the guided run, or `agenty setup --yes`")
	b.WriteString(" for unattended defaults (every step validates live; a step that cannot")
	b.WriteString(" validate refuses the run with nothing written).\n")
	return b.String()
}

// ---------------------------------------------------------------------------
// lock
// ---------------------------------------------------------------------------

// acquireSetupLock takes the exclusive, non-blocking flock on setup.lock —
// a second concurrent run (CLI or GUI, LOCA-51) is refused, the watcher
// daemon's precedent. The caller holds it for the run's lifetime.
func acquireSetupLock(lockPath string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another agenty setup run holds the lock")
	}
	return f, nil
}

// ---------------------------------------------------------------------------
// CLI entry
// ---------------------------------------------------------------------------

func setupUsage() {
	fmt.Print(`agenty setup — guided configuration wizard (installed → running).

Usage: agenty setup [flags]

  (default)         guided run — resumes where a previous run stopped
  --reconfigure     same, framed as changing one thing later
  --gui             hand the wizard to the browser: boots or attaches the panel
                    and opens /ui/setup; the terminal follows the progress. A
                    headless machine prints the fallback and runs in the CLI.
  --step <n|name>   run exactly one step (1-8, or welcome|engine|agent|board|
                    design|watcher|panel|finish)
  --status          print the wizard state, change nothing (read-only)
  --yes             unattended defaults: every step validates live, and a step
                    that cannot validate refuses the run (exit 1, nothing written)

At any prompt, g hands the wizard to the browser — the state file is shared,
so either face resumes where the other stopped.

A non-TTY start never prompts: it prints the remaining steps and exits 0.
State: ~/.local/state/agenty/setup.json · lock: setup.lock (flock).
Credentials go to ~/.config/agenty/mcp-keep.json (mode 600) — never to the
state file, never to logs.
`)
}

func setupMain(args []string) {
	steps := setupStepCatalog()
	yes, gui, statusOnly, reconf := false, false, false, false
	stepSpec := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--status":
			statusOnly = true
		case "--yes":
			yes = true
		case "--gui":
			gui = true
		case "--reconfigure":
			reconf = true
		case "--step":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--step needs a value")
				setupUsage()
				os.Exit(1)
			}
			i++
			stepSpec = args[i]
		case "-h", "--help":
			setupUsage()
			return
		default:
			if strings.HasPrefix(a, "--") {
				fmt.Fprintf(os.Stderr, "unknown flag '%s'\n", a)
			} else {
				fmt.Fprintf(os.Stderr, "unexpected argument '%s'\n", a)
			}
			setupUsage()
			os.Exit(1)
		}
	}

	home := os.Getenv("HOME")
	statePath := setupStatePath(home)
	lockPath := setupLockPath()
	confDir := panelConfigDir()

	// --status: strictly read-only — no state file, no lock, no dirs created
	// (pinned by smoke w1).
	if statusOnly {
		st, existed, err := setupStateLoad(statePath)
		if err != nil {
			fmt.Printf("agenty setup — configuration wizard state\n")
			fmt.Printf("state: unreadable (%s): %v\n", statePath, err)
			os.Exit(1)
		}
		fmt.Print(setupStatusText(steps, st, statePath, existed))
		return
	}

	// step resolution is a usage error — BEFORE the guard, so a typo names
	// the valid range even from a script (pinned by smoke w3).
	var single *setupStep
	if stepSpec != "" {
		s, err := resolveSetupStep(stepSpec)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		single = s
	}

	// Non-TTY guard (plan §3): never prompt from a script — print the
	// remaining steps and exit 0, so CI and scripted installs stay green.
	// Reaching setupMain at all means the dispatch claimed `setup`, so the
	// wrapper's fall-through is not a risk here (main.go routes it).
	if !yes && !(wTTY(os.Stdin) && wTTY(os.Stdout)) {
		st, _, err := setupStateLoad(statePath)
		if err != nil {
			st = nil // a corrupt state must not break the guard's read-only report
		}
		fmt.Print(setupGuardText(steps, st))
		return
	}

	lock, err := acquireSetupLock(lockPath)
	if err != nil {
		fmt.Printf("%s\n", red(fmt.Sprintf("setup refused: %s (%s).", err, lockPath)))
		os.Exit(1)
	}
	defer lock.Close()

	st, _, err := setupStateLoad(statePath)
	if err != nil {
		fmt.Printf("%s\n", red(fmt.Sprintf("setup refused: %s — fix or remove it, then re-run.", err)))
		os.Exit(1)
	}

	c := &setupRun{
		home:        home,
		statePath:   statePath,
		mcpPath:     filepath.Join(confDir, "mcp-keep.json"),
		mapPath:     filepath.Join(confDir, "paca-projects.json"),
		watchConf:   filepath.Join(confDir, "watch.conf"),
		panelConf:   filepath.Join(confDir, "panel.conf"),
		yes:         yes,
		single:      single != nil,
		in:          bufio.NewReader(os.Stdin),
		state:       st,
		lock:        lock,
		fetchModels: fetchModelsJSON,
		boardGet:    boardFetch,
	}

	if gui {
		// LOCA-51: --gui hands the wizard to the browser (PLAN §5). The
		// headless rule is the plan's own: a plain fallback note, never an
		// error — the terminal run continues exactly as before. An unattended
		// run stays in the terminal too: --yes means no one is watching the
		// browser, so there is nothing to hand over.
		if !guiDisplayPresent() {
			fmt.Println("no display — continuing in the terminal.")
		} else if yes {
			fmt.Println("an unattended run stays in the terminal — the panel still serves the wizard at /ui/setup.")
		} else {
			url, herr := setupWizardHandoff()
			if herr != nil {
				fmt.Printf("%s\n", red(fmt.Sprintf("GUI handoff failed (%v) — continuing in the terminal.", herr)))
			} else {
				fmt.Printf("Wizard open in the browser: %s\n", amber(url))
				_ = lock.Close() // the browser face drives the wizard now
				wizardFollow(statePath)
				return
			}
		}
	}
	if reconf {
		fmt.Println("Reconfigure mode — every step shows the current value as its default; Enter keeps it.")
		fmt.Println("Jump straight to any step: " + amber("agenty setup --step <n|name>") + "  (welcome|engine|agent|board|design|watcher|panel|finish).")
	}

	// LOCA-101: the run's brand mark (R3) opens a TERMINAL, interactive run
	// of the wizard — an unattended (--yes) run has no one to brand for, and
	// a piped run keeps today's bytes exactly (every smoke pin reads them).
	if cliuiStdoutTTY() && !yes {
		fmt.Println(Banner(""))
		fmt.Println()
	}

	targets := steps
	if single != nil {
		targets = []setupStep{*single}
	}
	for _, s := range targets {
		prevStatus := st.Steps[s.Name].Status
		if (prevStatus == "done" || prevStatus == "skipped") && !(yes && c.single) {
			// Resume: current values as defaults. Done/skipped steps are the
			// user's earlier decision — an unattended run adopts them as-is;
			// an interactive run asks keep/redo/quit. Only an explicit --step
			// re-runs a recorded step (that is the whole point of --step).
			fmt.Printf("\n%s\n", setupStepTitle(s, len(steps)))
			if prevStatus == "skipped" {
				fmt.Println("  skipped earlier — nothing recorded for it.")
			} else {
				fmt.Printf("  already set: %s\n", renderSetupAnswers(st.Steps[s.Name].Answers))
			}
			if yes {
				continue
			}
			fmt.Print("  [Enter = keep, r = change it, q = quit]: ")
			switch strings.ToLower(strings.TrimSpace(c.readLine())) {
			case "q", "quit":
				return // exit 0 — everything recorded so far is preserved
			case "r":
				// fall through to the runner — it shows the recorded values
				// as defaults again
			default:
				continue
			}
		}
		if err := s.Run(c, s); err != nil {
			if errors.Is(err, errSetupQuit) {
				return // exit 0 — resumable state preserved
			}
			var ref *setupRefusal
			if errors.As(err, &ref) {
				// LOCA-101: a refusal is the exposure colour — what went wrong
				// and what nothing was written; the remedy line below it stays
				// plain (it is the next action, in the operator's words).
				fmt.Printf("%s\n", red(fmt.Sprintf("%s step refused: %s — nothing written.", s.Name, ref.msg)))
				fmt.Println("Fix the input, or re-run interactively to retry, skip or quit.")
				os.Exit(1)
			}
			fmt.Printf("%s\n", red(fmt.Sprintf("wizard error: %v", err)))
			os.Exit(1)
		}
	}
	if single == nil {
		// The completion line belongs to the FULL run, not to the finish
		// step: a resumed run whose steps are all recorded still reports
		// completion (pinned by smoke w7's second unattended run).
		fmt.Printf("\n%s\n", sage("wizard run complete — every step recorded (done or skipped as chosen)."))
	}
}
