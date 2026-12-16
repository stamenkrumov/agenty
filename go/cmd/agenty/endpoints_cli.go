package main

// LOCA-75 — the endpoints CLI + the startup endpoint banner
// (docs/PLAN-llm-api.md §3–§4; design: doop canvas "agenty — settings
// panel", frame "22 · Endpoints — CLI").
//
// `agenty endpoints list|add|select|current|check|instance [--probe]` is the
// operator's everyday path for the endpoint registry: see the catalog, add
// and validate a new endpoint live, pin the selection, see what a spawn would
// resolve to and why, and read or switch the instance source (LOCA-109,
// PLAN-cloud-llm-toggle §4 — the show/set semantics the wizard and the panel
// mirror). The rule the whole file obeys (the LOCA-68 agents CLI precedent):
// ONE resolve call — `current` asks endpointsResolve exactly like the wrapper
// and the watcher do, so the CLI can never disagree with them; list and check
// read the same registry the resolver loads (endpoints.go), so the catalog
// they show is the catalog resolution walks. Go-only subcommand (the LOCA-30
// panel / LOCA-40 tools / LOCA-68 agents precedent — the bash oracle and the
// parity harnesses never invoke it).
//
// Honesty rules inherited from the registry and the agents CLI: `add`
// validates the shape BEFORE anything is written, then probes the endpoint
// LIVE (the flavor profile's own probe path — never faked) and reports the
// served model count; the key is stored as the env var NAME only (the file
// never carries a value — the mcp-keep precedent). `select` validates the
// id AND its usability (the key gate, then the probe — endpointsUsable's
// order) before it writes, and a missing file is a refusal naming the path,
// never a silent create. A reachability the flavor cannot answer with HTTP
// is reported "unprobed" (the anthropic row: dial-only flavor — nothing is
// faked). The startup banner names the resolved endpoint ONLY when the
// seeded registry drove the resolution (the LOCA-68 config-driven rule):
// the override and unseeded worlds keep byte-identical output.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// endpointsDie is the CLI's error exit: the message on stderr, exit 1. (A
// resolution REFUSAL is not an error exit — it is a report: `current` prints
// the resolver's reason and exits 1 itself, the agents `current` precedent.)
func endpointsDie(err error) {
	fmt.Fprintf(os.Stderr, "agenty endpoints: error: %v\n", err)
	os.Exit(1)
}

func endpointsUsage() {
	fmt.Fprintln(os.Stderr, `usage: agenty endpoints <list|add|select|current|check|instance> [--probe]

  list                the catalog: id, name, flavor, base URL, reachability,
                      the selected mark and the model pin
  add <id> --url <URL> --flavor <f> [--name N] [--key-env VAR] [--model ID]
                      validates the shape, probes the endpoint live (reporting
                      the served model count), then adds it — the key is stored
                      as the env var NAME only, never its value
  select <id>         pin the selection — validates the id and its usability,
                      writes endpoints.json, refuses unknown and unreachable ids
  current             the resolved endpoint, the instance source, the
                      resolution reason, the key source and the model pin
  check [--probe]     reachability per endpoint; --probe adds the served model
                      count and the metrics fact per flavor
  instance            the instance source: show prints the mode, its meaning
                      and the registry's idle state; instance endpoint|harness
                      switches through the shared write path — an unknown value
                      refuses, naming the accepted ones`)
	os.Exit(1)
}

func endpointsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	// The registry lives in the framework config dir (endpoints.json beside
	// agents.json — the installer seeds both from config/).
	confDir := agentsConfDir()
	if len(args) == 0 {
		endpointsUsage()
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			endpointsUsage()
		}
		endpointsCmdList(confDir)
	case "add":
		endpointsCmdAdd(confDir, args[1:])
	case "select":
		if len(args) != 2 {
			endpointsUsage()
		}
		endpointsCmdSelect(confDir, args[1])
	case "current":
		if len(args) != 1 {
			endpointsUsage()
		}
		endpointsCmdCurrent(confDir)
	case "check":
		probe := false
		for _, a := range args[1:] {
			if a == "--probe" {
				probe = true
			} else {
				endpointsUsage()
			}
		}
		endpointsCmdCheck(confDir, probe)
	case "instance":
		endpointsCmdInstance(confDir, args[1:])
	default:
		endpointsUsage()
	}
}

// endpointsCLIConfig loads endpoints.json for the catalog views (list/check)
// and the add command. The bool reports the file's presence: absent is a
// NOTE the command prints (the installer seeds it — config/endpoints.json),
// while a present-but-unparseable file is a hard error (a broken config is
// never silently ignored — the registry's rule).
func endpointsCLIConfig(confDir string) (endpointsConfig, bool, error) {
	confPath := filepath.Join(confDir, "endpoints.json")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return endpointsConfig{}, false, nil
		}
		return endpointsConfig{}, false, fmt.Errorf("%s: unreadable: %w", confPath, err)
	}
	cfg, err := endpointsParseConfig(raw, confPath)
	if err != nil {
		return endpointsConfig{}, false, err
	}
	return cfg, true, nil
}

// endpointsReachState is the catalog's one-word reachability answer for an
// endpoint, in endpointsUsable's order: the key gate first (a named env var
// that is not set makes the endpoint missing — never probed), then the
// flavor profile's probe (a dial-only flavor is unprobed — never faked).
func endpointsReachState(ep endpointEntry) string {
	if ep.APIKeyEnv != "" && os.Getenv(ep.APIKeyEnv) == "" {
		return "missing"
	}
	prof, _ := endpointProfileFor(ep.Flavor)
	if prof.ProbePath == "" {
		return "unprobed"
	}
	if ok, _ := defaultEndpointProbe(ep); ok {
		return "ok"
	}
	return "unreachable"
}

// endpointsCmdList renders the catalog, one row per registry id (sorted):
// the id, name, flavor, base URL, reachability, the selected mark and the
// model pin. The selected mark means "pinned" — it shows even when the pin
// is unusable; `current` tells the whole story.
func endpointsCmdList(confDir string) {
	cfg, hasCfg, err := endpointsCLIConfig(confDir)
	if err != nil {
		endpointsDie(err)
	}
	ids := make([]string, 0, len(cfg.Endpoints))
	for id := range cfg.Endpoints {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type row struct{ id, name, flavor, base, state, model string }
	rows := make([]row, 0, len(ids))
	for _, id := range ids {
		ep := cfg.Endpoints[id]
		state := endpointsReachState(ep)
		if hasCfg && cfg.Selected == id {
			state += " · selected"
		}
		model := ep.Model
		if model == "" {
			model = "default"
		}
		rows = append(rows, row{id, ep.Name, ep.Flavor, ep.BaseURL, state, model})
	}
	cols := []string{"ID", "NAME", "FLAVOR", "BASE URL", "STATE", "MODEL"}
	w := make([]int, len(cols))
	for i, c := range cols {
		w[i] = utf8.RuneCountInString(c)
	}
	for _, r := range rows {
		vals := []string{r.id, r.name, r.flavor, r.base, r.state, r.model}
		for i, v := range vals {
			if l := utf8.RuneCountInString(v); l > w[i] {
				w[i] = l
			}
		}
	}
	pad := func(s string, n int) string {
		return s + strings.Repeat(" ", n-utf8.RuneCountInString(s))
	}
	line := func(vals ...string) string {
		var b strings.Builder
		for i, v := range vals {
			if i > 0 {
				b.WriteString("  ")
			}
			b.WriteString(pad(v, w[i]))
		}
		return strings.TrimRight(b.String(), " ")
	}
	fmt.Println(line(cols...))
	for _, r := range rows {
		fmt.Println(line(r.id, r.name, r.flavor, r.base, r.state, r.model))
	}
	// LOCA-101: the note lines are meta — faint on a terminal, plain in a
	// pipe (the bytes never change).
	if !hasCfg {
		fmt.Printf("\n%s\n", dim(fmt.Sprintf("note: no endpoints.json at %s — the installer seeds it (config/endpoints.json); nothing resolves from the registry until then",
			filepath.Join(confDir, "endpoints.json"))))
	} else if cfg.Selected != "" {
		if _, ok := cfg.Endpoints[cfg.Selected]; !ok {
			fmt.Printf("\n%s\n", dim(fmt.Sprintf("note: selected endpoint %q is not in the registry (known ids: %s)",
				cfg.Selected, endpointsKnownIDs(cfg.Endpoints))))
		}
	}
}

// endpointsAddShapeValidate is the add command's shape gate, run BEFORE
// anything is probed or written: the id, the URL, the flavor and the key-env
// are validated with the registry parser's OWN patterns (one rule, one
// wording — a second copy of a rule is a review failure).
func endpointsAddShapeValidate(id, baseURL, flavor, keyEnv string) error {
	if id == "" {
		return fmt.Errorf("add: id must not be empty")
	}
	if strings.HasPrefix(id, "-") || strings.ContainsAny(id, " \t\n") {
		return fmt.Errorf("add: id %q must not start with a dash or contain whitespace", id)
	}
	if u, perr := url.Parse(baseURL); perr != nil || u.Scheme == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("add: --url must be an absolute http(s) URL (got %q)", baseURL)
	}
	if _, known := endpointProfileFor(flavor); !known {
		return fmt.Errorf("add: unknown flavor %q (known flavors: %s)", flavor, endpointFlavorNames())
	}
	if keyEnv != "" && (!endpointEnvNameRe.MatchString(keyEnv) || endpointCredentialRe.MatchString(keyEnv)) {
		return fmt.Errorf("add: --key-env %q is not a valid env var name (e.g. MY_API_KEY) and must never be a credential value", keyEnv)
	}
	return nil
}

// endpointsServedModelCount is the deep fact behind `add` and `check
// --probe`: GET the flavor's probe path and count the response's OWN data
// array. The bool reports a readable list — an unreadable body is reported
// as such, never guessed as zero.
func endpointsServedModelCount(ep endpointEntry) (int, bool) {
	prof, _ := endpointProfileFor(ep.Flavor)
	if prof.ProbePath == "" {
		return 0, false
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(strings.TrimRight(ep.BaseURL, "/") + prof.ProbePath)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, false
	}
	var doc struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return 0, false
	}
	return len(doc.Data), true
}

// endpointsMetricsOK is the `check --probe` metrics fact: GET the flavor's
// metrics path; 2xx = ok. A flavor declaring no metrics path never reaches
// here — the caller branches on the profile's field (the LOCA-74 capacity
// gate's wording covers the rest).
func endpointsMetricsOK(ep endpointEntry, prof endpointFlavorProfile) bool {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(strings.TrimRight(ep.BaseURL, "/") + prof.MetricsPath)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode <= 299
}

// endpointsCmdAdd parses `add <id> --url U --flavor F [--name N] [--key-env
// VAR] [--model M]`, validates the shape, refuses a duplicate id, probes the
// endpoint LIVE (the flavor profile's own probe — the served model count
// when the flavor lists models), then merges the entry in. The key is stored
// as the env var NAME only: the file never carries a value, and the command
// never accepts one.
func endpointsCmdAdd(confDir string, args []string) {
	if len(args) == 0 {
		endpointsUsage()
	}
	id := args[0]
	var baseURL, flavor, name, keyEnv, model string
	for i := 1; i < len(args); {
		a := args[i]
		if i+1 >= len(args) || !strings.HasPrefix(a, "--") {
			endpointsUsage()
		}
		v := args[i+1]
		i += 2
		switch a {
		case "--url":
			baseURL = v
		case "--flavor":
			flavor = v
		case "--name":
			name = v
		case "--key-env":
			keyEnv = v
		case "--model":
			model = v
		default:
			endpointsUsage()
		}
	}
	if baseURL == "" || flavor == "" {
		endpointsUsage()
	}
	if name == "" {
		name = id
	}
	if err := endpointsAddShapeValidate(id, baseURL, flavor, keyEnv); err != nil {
		endpointsDie(err)
	}
	cfg, hasCfg, err := endpointsCLIConfig(confDir)
	if err != nil {
		endpointsDie(err)
	}
	if hasCfg {
		if _, ok := cfg.Endpoints[id]; ok {
			// Refused BEFORE the probe: a duplicate is a config fact, not a
			// reachability question (and the file is never touched).
			endpointsDie(fmt.Errorf("endpoint %q already exists (known ids: %s)", id, endpointsKnownIDs(cfg.Endpoints)))
		}
	}
	ep := endpointEntry{ID: id, Name: name, Flavor: flavor, BaseURL: baseURL, APIKeyEnv: keyEnv, Model: model}
	prof, _ := endpointProfileFor(flavor)
	if reachable, why := defaultEndpointProbe(ep); !reachable {
		endpointsDie(fmt.Errorf("endpoint %q is unreachable — %s", id, why))
	}
	// LOCA-101: the validation confirmation is healthy (sage); the next
	// command is the action (amber). Piped runs keep today's bytes.
	if prof.ListsModels {
		if n, ok := endpointsServedModelCount(ep); ok {
			fmt.Printf("%s %s validated against %s (%d models served)\n", sage("ok:"), id, prof.ProbePath, n)
		} else {
			fmt.Printf("%s %s validated against %s (model list unreadable)\n", sage("ok:"), id, prof.ProbePath)
		}
	} else {
		fmt.Printf("%s %s validated by dial (%s)\n", sage("ok:"), id, ep.BaseURL)
	}
	if err := endpointsAddWrite(confDir, ep); err != nil {
		endpointsDie(err)
	}
	fmt.Printf("added to %s · select it with %s\n",
		filepath.Join(confDir, "endpoints.json"), amber("'agenty endpoints select "+id+"'"))
}

// endpointsAddWrite merges a new endpoint into the registry: the entry joins
// "endpoints", its id appends to "candidates", and EVERYTHING else survives —
// the selection, the schema note, the candidate order (an add never selects;
// pinning is `select`'s job through endpointsPinSelection). A missing
// registry seeds a fresh one (schema note + the one endpoint as the only
// candidate, nothing selected). A duplicate id is refused and the file is
// never touched by a refusal.
func endpointsAddWrite(confDir string, ep endpointEntry) error {
	confPath := filepath.Join(confDir, "endpoints.json")
	top := map[string]json.RawMessage{}
	eps := map[string]json.RawMessage{}
	cands := []string{}
	raw, rerr := os.ReadFile(confPath)
	switch {
	case rerr == nil:
		if err := json.Unmarshal(raw, &top); err != nil || top == nil {
			return fmt.Errorf("%s: malformed endpoints.json — fix or remove it first", confPath)
		}
		if v, ok := top["endpoints"]; ok {
			if err := json.Unmarshal(v, &eps); err != nil {
				return fmt.Errorf("%s: \"endpoints\" must be an object of endpoint definitions", confPath)
			}
		}
		if v, ok := top["candidates"]; ok {
			if err := json.Unmarshal(v, &cands); err != nil {
				return fmt.Errorf("%s: \"candidates\" must be an array of strings", confPath)
			}
		}
		if _, dup := eps[ep.ID]; dup {
			return fmt.Errorf("endpoint %q already exists", ep.ID)
		}
		inCands := false
		for _, c := range cands {
			if c == ep.ID {
				inCands = true
				break
			}
		}
		if !inCands {
			cands = append(cands, ep.ID)
		}
	case os.IsNotExist(rerr):
		note, _ := json.Marshal("selected pins the endpoint; candidates = priority order; first reachable wins")
		top["$schema-note"] = note
		// An add never selects: the seeded file pins nothing.
		top["selected"], _ = json.Marshal("")
		cands = []string{ep.ID}
	default:
		return fmt.Errorf("%s: unreadable: %w", confPath, rerr)
	}
	// The entry itself, in the registry's lowercase schema — the file never
	// carries a key VALUE, only the env var NAME.
	fj, err := json.Marshal(map[string]string{
		"name":        ep.Name,
		"flavor":      ep.Flavor,
		"base_url":    ep.BaseURL,
		"api_key_env": ep.APIKeyEnv,
		"model":       ep.Model,
	})
	if err != nil {
		return err
	}
	eps[ep.ID] = fj
	ej, err := json.Marshal(eps)
	if err != nil {
		return err
	}
	top["endpoints"] = ej
	cj, err := json.Marshal(cands)
	if err != nil {
		return err
	}
	top["candidates"] = cj
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(confPath, out, 0o644); err != nil {
		return err
	}
	return nil
}

// endpointsCmdSelect pins the selection through the shared write path
// (endpointsPinSelection): the CLI keeps the agents CLI's LOCA-68 rule — a
// missing endpoints.json is a refusal naming the path, never a silent
// create.
func endpointsCmdSelect(confDir string, id string) {
	confPath, err := endpointsPinSelection(confDir, id, false, os.Getenv, defaultEndpointProbe)
	if err != nil {
		endpointsDie(err)
	}
	fmt.Printf("%s selected = %s — written to %s · effective at next spawn\n", sage("ok:"), id, confPath)
}

// endpointsPinSelection is the ONE pin-write path — CLI `select`, the
// wizard's endpoint step (LOCA-76) and the panel's Endpoints screen all pin
// through it, so no surface can write an endpoints.json another surface would
// disagree with (the agentsPinSelection contract, copied). It validates the
// id against the registry AND its usability — the key gate, then the flavor
// profile's probe (endpointsUsable's order) — then swaps only "selected",
// preserving every other key ($schema-note, the candidates order — the
// fallback chain keeps its documented meaning, PLAN §2).
//
// allowCreate seeds a fresh file carrying the pin when none exists: the CLI
// and the panel pass false (a missing file is a refusal naming the path —
// LOCA-68's design decision); the wizard passes true because writing
// endpoints.json IS its step's job.
func endpointsPinSelection(confDir, id string, allowCreate bool, getenv func(string) string, probe endpointProbe) (string, error) {
	confPath := filepath.Join(confDir, "endpoints.json")
	raw, rerr := os.ReadFile(confPath)
	top := map[string]json.RawMessage{}
	var cfg endpointsConfig
	switch {
	case rerr == nil:
		if err := json.Unmarshal(raw, &top); err != nil || top == nil {
			return "", fmt.Errorf("%s: malformed endpoints.json — fix or remove it first", confPath)
		}
		var perr error
		cfg, perr = endpointsParseConfig(raw, confPath)
		if perr != nil {
			return "", perr
		}
	case os.IsNotExist(rerr):
		if !allowCreate {
			return "", fmt.Errorf("no endpoints.json at %s — the installer seeds it from the repo template (config/endpoints.json); nothing can resolve until then", confPath)
		}
		note, _ := json.Marshal("selected pins the endpoint; candidates = priority order; first reachable wins")
		top["$schema-note"] = note
		cj, _ := json.Marshal([]string{id})
		top["candidates"] = cj
	default:
		return "", fmt.Errorf("%s: unreadable: %w", confPath, rerr)
	}
	if rerr == nil {
		// The seed path has no registry to validate against (the caller — the
		// wizard — has just created and live-validated the endpoint); an
		// existing file is validated in full before anything is written.
		ep, ok := cfg.Endpoints[id]
		if !ok {
			return "", fmt.Errorf("unknown endpoint id %q (known ids: %s)", id, endpointsKnownIDs(cfg.Endpoints))
		}
		if ok2, why := endpointsUsable(ep, getenv, probe); !ok2 {
			return "", fmt.Errorf("endpoint %q is not usable — %s", id, why)
		}
	}
	sel, err := json.Marshal(id)
	if err != nil {
		return "", err
	}
	top["selected"] = sel
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(confPath, out, 0o644); err != nil {
		return "", err
	}
	return confPath, nil
}

// endpointsCmdCurrent reports the resolved endpoint and the resolver's OWN
// reason — the CLI shares the wrapper's and the watcher's resolve call
// (endpointsResolve) and can never disagree with them. A refusal is a report,
// not a crash: the reason (every candidate named with its why) goes to
// stdout, exit 1. The override is reported as the override it is. Unknown
// candidate ids the registry does not know are surfaced as a note — never
// silently dropped. Since LOCA-109 the instance source rides along: the
// resolved path names the instance beside the endpoint it answered, and
// under harness the subscription state is reported as what it is — a healthy
// answer naming the absence (the resolver's own reason, exit 0), never the
// refusal branch, and the waiting catalog is never probed.
func endpointsCmdCurrent(confDir string) {
	out, err := endpointsResolve(confDir, os.Getenv, defaultEndpointProbe)
	if err != nil {
		endpointsDie(err)
	}
	switch {
	case out.Instance == instanceHarness:
		fmt.Printf("instance: %s\n", instanceHarness)
		fmt.Println(out.Reason)
	case out.Endpoint != nil:
		ep := out.Endpoint
		fmt.Printf("instance: %s\n", out.Instance)
		fmt.Printf("%s (%s) — %s\n", ep.ID, ep.Name, out.Reason)
		fmt.Printf("url: %s\n", ep.BaseURL)
		if ep.APIKeyEnv != "" {
			fmt.Printf("key from %s\n", ep.APIKeyEnv)
		}
		if ep.Model != "" {
			fmt.Printf("model: %s\n", ep.Model)
		} else {
			fmt.Printf("model: engine default\n")
		}
	case out.Override != nil:
		fmt.Println(out.Reason)
		fmt.Printf("url: %s\n", out.Override.BaseURL)
		if out.Override.Model != "" {
			fmt.Printf("model: %s\n", out.Override.Model)
		} else {
			fmt.Printf("model: engine default\n")
		}
	default:
		fmt.Println(out.Reason)
		os.Exit(1)
	}
	if len(out.Skipped) > 0 {
		fmt.Printf("%s\n", dim(fmt.Sprintf("note: unknown candidate id(s): %s (not in the registry — resolution skipped them)",
			strings.Join(out.Skipped, ", "))))
	}
}

// endpointsCmdCheck reports reachability per registry id (sorted) — the
// flavor profile's own honest facts: a probe-path flavor gets the live
// probe's answer, a dial-only flavor is "unprobed" (no models endpoint to
// read — nothing is faked), and the key gate answers by name before any
// probe. --probe adds the served model count (the probe response's own list)
// and the metrics fact: "<path> ok" when the flavor declares a metrics path
// and it answers, the honest "no metrics for flavor X (capacity gate falls
// back — logged)" when it declares none (the LOCA-74 watcher's wording).
func endpointsCmdCheck(confDir string, probe bool) {
	cfg, hasCfg, err := endpointsCLIConfig(confDir)
	if err != nil {
		endpointsDie(err)
	}
	if !hasCfg {
		fmt.Printf("%s\n", dim(fmt.Sprintf("note: no endpoints.json at %s — the installer seeds it (config/endpoints.json); nothing to check until then",
			filepath.Join(confDir, "endpoints.json"))))
		return
	}
	ids := make([]string, 0, len(cfg.Endpoints))
	for id := range cfg.Endpoints {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ep := cfg.Endpoints[id]
		// LOCA-101: the status tokens carry the colour — exposure red, meta
		// faint, healthy sage; the id column stays plain.
		if ep.APIKeyEnv != "" && os.Getenv(ep.APIKeyEnv) == "" {
			fmt.Printf("%s · %s · key env var %s is not set\n", id, red("missing"), ep.APIKeyEnv)
			continue
		}
		prof, _ := endpointProfileFor(ep.Flavor)
		if prof.ProbePath == "" {
			fmt.Printf("%s · %s · flavor declares no models endpoint — connect check only\n", id, dim("unprobed"))
			continue
		}
		if ok, why := defaultEndpointProbe(ep); !ok {
			fmt.Printf("%s · %s · %s\n", id, red("unreachable"), why)
			continue
		}
		facts := prof.ProbePath + " answers"
		if probe {
			if prof.ListsModels {
				if n, ok := endpointsServedModelCount(ep); ok {
					facts += fmt.Sprintf(" (%d models)", n)
				} else {
					facts += " (model list unreadable)"
				}
			}
			if prof.MetricsPath != "" {
				if endpointsMetricsOK(ep, prof) {
					facts += " · " + prof.MetricsPath + " ok"
				} else {
					facts += " · " + prof.MetricsPath + " unreadable"
				}
			} else {
				facts += " · no metrics for flavor " + ep.Flavor + " (capacity gate falls back — logged)"
			}
		}
		fmt.Printf("%s · %s · %s\n", id, sage("ok"), facts)
	}
}

// endpointsInstanceShowLines renders `endpoints instance` (show) — the mode,
// its plain-language meaning and the registry's state, from the registry FILE
// alone: show never probes (probe facts belong to `check` — never faked, and
// a show that dialed the waiting catalog would answer slowly or wrong).
// Under harness the idle state names which endpoints are pinned and kept
// waiting untouched — the catalog waits, and the switch never rewrites it
// (PLAN-cloud-llm-toggle §5).
func endpointsInstanceShowLines(cfg endpointsConfig) []string {
	n := len(cfg.Endpoints)
	noun := "endpoints"
	if n == 1 {
		noun = "endpoint"
	}
	switch cfg.Instance {
	case instanceHarness:
		idle := "nothing pinned"
		if cfg.Selected != "" {
			idle = fmt.Sprintf("pinned endpoint %q kept waiting untouched", cfg.Selected)
		}
		return []string{
			"instance: harness — the agent's own subscription serves the sessions",
			fmt.Sprintf("registry: %d %s idle — %s · pin and candidate order survive the switch", n, noun, idle),
			"probe: none — no local engine, nothing faked",
		}
	default: // endpoint (the default — a missing key means it)
		state := "nothing selected"
		if cfg.Selected != "" {
			state = fmt.Sprintf("selected %q", cfg.Selected)
		}
		cands := "no candidates"
		if len(cfg.Candidates) > 0 {
			cands = "candidates: " + strings.Join(cfg.Candidates, ", ")
		}
		return []string{
			"instance: endpoint — a configured endpoint serves the sessions",
			fmt.Sprintf("registry: %d %s — %s · %s", n, noun, state, cands),
		}
	}
}

// endpointsCmdInstance is the instance-source verb (LOCA-109, PLAN §4 CLI
// paragraph): SHOW (no argument) prints the mode, its plain-language meaning
// and the registry's idle state from the registry file; SET (`instance
// endpoint|harness`) switches through the ONE shared writer
// (endpointsSetInstance, LOCA-106 — the wizard and the panel write through
// the same path, so no surface can write a mode another would disagree with).
// An unknown value is a refusal naming the accepted ones; a missing
// endpoints.json refuses by name on both paths — the wizard stays the one
// surface allowed to create it. The catalog verbs never change: under either
// instance they work as today (selecting under harness pins for its turn).
func endpointsCmdInstance(confDir string, args []string) {
	if len(args) > 0 {
		if len(args) != 1 {
			endpointsUsage()
		}
		confPath, err := endpointsSetInstance(confDir, args[0])
		if err != nil {
			endpointsDie(err)
		}
		fmt.Printf("%s instance %s — pinned into %s · effective at next spawn\n",
			sage("ok:"), args[0], confPath)
		return
	}
	cfg, hasCfg, err := endpointsCLIConfig(confDir)
	if err != nil {
		endpointsDie(err)
	}
	if !hasCfg {
		endpointsDie(fmt.Errorf("no endpoints.json at %s — the installer seeds it from the repo template (config/endpoints.json); the instance mode lives in that file, so nothing can be shown until then",
			filepath.Join(confDir, "endpoints.json")))
	}
	for _, l := range endpointsInstanceShowLines(cfg) {
		fmt.Println(l)
	}
	// The override stays above the mode (PLAN §5): when AGENTY_VLLM_URL is
	// set the escape hatch — not the file's mode — drives the spawn, and show
	// says so. The note is meta: dim on a terminal, plain in a pipe (the
	// LOCA-101 rule — the bytes never change).
	if os.Getenv("AGENTY_VLLM_URL") != "" {
		fmt.Printf("\n%s\n", dim("note: AGENTY_VLLM_URL is set — the env override wins over the mode (the escape hatch stays above everything)"))
	}
}

// endpointBannerLine is the startup banner's endpoint line: the resolved
// endpoint's id, name and flavor — and ONLY then. An override or an unseeded
// machine renders nothing (the LOCA-68 config-driven rule: the banner names
// what the seeded config drove, and never invents a line for a world where
// the registry did not answer).
func endpointBannerLine(out endpointResolveOutcome) string {
	if out.Endpoint == nil {
		return ""
	}
	ep := out.Endpoint
	return fmt.Sprintf("endpoint: %s (%s, %s)", ep.ID, ep.Name, ep.Flavor)
}

// instanceBannerLine is the startup banner's instance-source line (LOCA-107,
// PLAN-cloud-llm-toggle §4): the harness mode named in one line — and ONLY
// then. Under endpoint the endpoint line already names the resolved
// endpoint (today's bytes, unchanged); an override or an unseeded machine
// never consulted the registry, so the mode was not asked and nothing
// renders (the LOCA-68 config-driven rule, applied to the instance source).
func instanceBannerLine(out endpointResolveOutcome) string {
	if out.Instance != instanceHarness {
		return ""
	}
	return "instance: cloud instance — the agent's own subscription"
}
