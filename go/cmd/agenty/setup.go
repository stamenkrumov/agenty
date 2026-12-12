package main

// LOCA-49: the setup wizard — step engine + CLI (docs/PLAN-config-wizard.md
// §3–4). A Go-only subcommand, like panel and tools: the wizard drives the
// panel's config helpers (atomic writes, backups, mode-600 credential file,
// secret masking) and the bash oracle gains nothing.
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

// setupStep is one row of the wizard. Steps 1–3 are implemented here;
// 4–7 are scaffold — known, listed, refused politely as "lands in LOCA-50" —
// so the engine, --status and --step all speak about the full 7-step plan
// while only the implemented steps run.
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
		{2, "engine", "vLLM endpoint + model",
			"every session talks to this endpoint; the wrapper reads AGENTY_VLLM_URL / AGENTY_MODEL at start",
			true, stepEngineRun},
		{3, "board", "Paca credentials + project mapping",
			"the watcher reads board credentials from mcp-keep.json and maps repo dirs to projects in paca-projects.json",
			true, stepBoardRun},
		{4, "design", "doop token (optional)",
			"the design tool of the framework — optional, skippable",
			false, nil},
		{5, "watcher", "watcher knobs",
			"scan dirs and cooldowns — the panel's knob catalog is the single source",
			false, nil},
		{6, "panel", "settings panel",
			"enable the service or not; port/bind (localhost-first guard untouched)",
			false, nil},
		{7, "finish", "health checks + summary",
			"the framework's own health checks and a plain-language summary",
			false, nil},
	}
}

// resolveSetupStep maps "1"…"7" or a step name (case-insensitive, trimmed) to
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
	yes       bool   // unattended face: live validation, refusal on failure
	single    bool   // invoked via --step: re-validate even a done step
	in        *bufio.Reader
	state     *setupState

	// injectable probes — the CLI runs the real ones; tests never drive the
	// runners (they unit-test boardFetch/boardApplyMCP directly), but the
	// seam keeps the runners honest about what they depend on.
	fetchModels func(url string) string
	boardGet    func(apiURL, key, agent string) (int, []boardItem, error)
}

func (c *setupRun) header(s setupStep) {
	fmt.Printf("\nStep %d of %d — %s · %s\n", s.Num, len(setupStepCatalog()), s.Name, s.Title)
	fmt.Printf("  why: %s\n", s.Why)
}

// readLine reads one prompt answer. EOF behaves as quit: a half-typed run
// exits 0 with everything recorded so far preserved.
func (c *setupRun) readLine() string {
	line, err := c.in.ReadString('\n')
	if err != nil && line == "" {
		return "q"
	}
	return strings.TrimRight(line, "\r\n")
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
		fmt.Print("\nRun the guided setup? [Enter = yes, r = redo this step, q = quit, g = GUI handoff (lands in LOCA-51)]: ")
		switch strings.ToLower(strings.TrimSpace(c.readLine())) {
		case "":
			return c.recordStep(s, "done", map[string]string{"mode": "guided"})
		case "r":
			continue // re-ask — a wizard never traps the user in a decision
		case "g":
			fmt.Println("GUI mode lands in LOCA-51 — continuing in the terminal.")
			return c.recordStep(s, "done", map[string]string{"mode": "guided"})
		case "q", "quit":
			return errSetupQuit
		}
	}
}

// ---------------------------------------------------------------------------
// step 2 — engine (vLLM endpoint + model)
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
	fmt.Printf("Recorded. To make the engine stick for every shell, add to ~/.bashrc:\n")
	fmt.Printf("  export AGENTY_VLLM_URL=%s\n  export AGENTY_MODEL=%s\n", url, model)
}

func stepEngineRun(c *setupRun, s setupStep) error {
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
		fmt.Printf("Engine OK: %s · model %s\n", defaultURL, model)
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
			fmt.Printf("vLLM at %s is unreachable — re-enter a URL, 's' skips this step, 'q' quits.\n", url)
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
		fmt.Printf("Engine OK: %s · model %s\n", url, model)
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

// usablePacaKey reports whether a value can actually authenticate: the
// template's <REPLACE_ME:…> placeholders and blanks count as unset (the
// install seeds placeholders, and a seeded file must never validate).
func usablePacaKey(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "<REPLACE_ME") {
		return false
	}
	return true
}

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
		fmt.Printf("Board OK: %s · %d projects visible · agent %s\n", defaultURL, len(items), agentOrNone(defaultAgent))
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
			fmt.Printf("The board at %s is unreachable — re-enter the URL, 's' skips this step, 'q' quits.\n", url)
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
			fmt.Printf("The board rejected the key (HTTP %d) — re-enter, 's' skips this step, 'q' quits.\n", code)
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
			fmt.Printf("Board credentials written to %s (mode 600, backup kept).\n", c.mcpPath)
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
		fmt.Printf("  project map updated in %s (backup kept).\n", c.mapPath)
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

func scaffoldSuffix(impl bool) string {
	if impl {
		return ""
	}
	return "   (not implemented — LOCA-50)"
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
		line += scaffoldSuffix(s.Implemented)
		b.WriteString(line + "\n")
	}
	if next == "" {
		b.WriteString("next: none — every step is done or skipped\n")
	} else {
		b.WriteString("next: " + next + scaffoldSuffix(stepImplemented(steps, next)) + "\n")
	}
	return b.String()
}

func stepImplemented(steps []setupStep, name string) bool {
	for _, s := range steps {
		if s.Name == name {
			return s.Implemented
		}
	}
	return false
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
		fmt.Fprintf(&b, "  %d. %s — %s%s\n", s.Num, s.Name, s.Title, scaffoldSuffix(s.Implemented))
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
  --gui             hand the wizard to the browser (lands in LOCA-51); until
                    then a note and the terminal run continue — never an error
  --step <n|name>   run exactly one step (1-7, or welcome|engine|board|design|
                    watcher|panel|finish)
  --status          print the wizard state, change nothing (read-only)
  --yes             unattended defaults: every step validates live, and a step
                    that cannot validate refuses the run (exit 1, nothing written)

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
	lockPath := filepath.Join(filepath.Dir(statePath), "setup.lock")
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
		fmt.Printf("setup refused: %s (%s).\n", err, lockPath)
		os.Exit(1)
	}
	defer lock.Close()

	st, _, err := setupStateLoad(statePath)
	if err != nil {
		fmt.Printf("setup refused: %s — fix or remove it, then re-run.\n", err)
		os.Exit(1)
	}

	c := &setupRun{
		home:        home,
		statePath:   statePath,
		mcpPath:     filepath.Join(confDir, "mcp-keep.json"),
		mapPath:     filepath.Join(confDir, "paca-projects.json"),
		watchConf:   filepath.Join(confDir, "watch.conf"),
		yes:         yes,
		single:      single != nil,
		in:          bufio.NewReader(os.Stdin),
		state:       st,
		fetchModels: fetchModelsJSON,
		boardGet:    boardFetch,
	}

	if gui {
		fmt.Println("GUI mode lands in LOCA-51 — continuing in the terminal.")
	}
	if reconf {
		fmt.Println("Reconfigure mode — every step shows the current value; Enter keeps it.")
	}

	targets := steps
	if single != nil {
		targets = []setupStep{*single}
	}
	for _, s := range targets {
		if !s.Implemented {
			if single != nil {
				fmt.Printf("step '%s' is not implemented in this version (lands in LOCA-50).\n", s.Name)
				os.Exit(1)
			}
			// Full run: the scaffold stop. Steps 1–3 recorded; 4–7 land in
			// LOCA-50 (plan §9). The run is complete for THIS version.
			fmt.Println()
			fmt.Println("wizard run complete — steps 1–3 recorded (done or skipped as chosen).")
			fmt.Println("Steps 4–7 (design, watcher, panel, finish) are not implemented in this")
			fmt.Println("version — they land with LOCA-50. Re-run `agenty setup` after that")
			fmt.Println("upgrade, or `agenty setup --status` any time.")
			return
		}
		prevStatus := st.Steps[s.Name].Status
		if (prevStatus == "done" || prevStatus == "skipped") && !(yes && c.single) {
			// Resume: current values as defaults. Done/skipped steps are the
			// user's earlier decision — an unattended run adopts them as-is;
			// an interactive run asks keep/redo/quit. Only an explicit --step
			// re-runs a recorded step (that is the whole point of --step).
			fmt.Printf("\nStep %d of %d — %s · %s\n", s.Num, len(steps), s.Name, s.Title)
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
				fmt.Printf("%s step refused: %s — nothing written.\n", s.Name, ref.msg)
				fmt.Println("Fix the input, or re-run interactively to retry, skip or quit.")
				os.Exit(1)
			}
			fmt.Printf("wizard error: %v\n", err)
			os.Exit(1)
		}
	}
}
