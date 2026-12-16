package main

// LOCA-68 — the agents CLI (docs/PLAN-plugin-agents.md §7, §9; design: doop
// canvas "agenty — settings panel", frame "18 · Agents — CLI").
//
// `agenty agents list|select|current|check [--probe]` is the operator's
// everyday path: swap agents from the terminal and see what is running and
// why, without opening a screen. The rule the whole file obeys: ONE resolve
// call — `current` asks agentsResolveAgent exactly like the watcher and the
// panel do, so the CLI can never disagree with them; list and check read the
// same registry the resolver loads (agents.go), so the catalog they show is
// the catalog resolution walks. Go-only subcommand (the LOCA-30 panel /
// LOCA-40 tools precedent — the bash oracle and the parity harnesses never
// invoke it).
//
// Honesty rules inherited from the registry: a refusal names every candidate
// with its reason; an unknown id is never silently ignored; a missing
// agents.json is a refusal naming the path (the installer seeds it —
// config/agents.json), never a silent default. `select` validates the id
// against the registry AND its availability before it writes anything.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// agentsDie is the CLI's error exit: the message on stderr, exit 1. (A
// resolution REFUSAL is not an error exit — it is a report: `current` prints
// the reason and exits 1 itself, the tools `check` precedent.)
func agentsDie(err error) {
	fmt.Fprintf(os.Stderr, "agenty agents: error: %v\n", err)
	os.Exit(1)
}

func agentsUsage() {
	fmt.Fprintln(os.Stderr, `usage: agenty agents <list|select|current|check> [--probe]

  list             the catalog: id, display name, binary, availability,
                   the selected mark and the source (shipped|plugin)
  select <id>      pin the selection — validates the id and its
                   availability, writes agents.json, refuses both unknown
                   and unavailable ids
  current          the resolved agent and the resolution reason
  check [--probe]  availability report per agent; --probe adds a version
                   probe (the agent's binary --version) for each found one`)
	os.Exit(1)
}

func agentsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	confDir := agentsConfDir()
	if len(args) == 0 {
		agentsUsage()
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			agentsUsage()
		}
		agentsCmdList(confDir)
	case "select":
		if len(args) != 2 {
			agentsUsage()
		}
		agentsCmdSelect(confDir, args[1])
	case "current":
		if len(args) != 1 {
			agentsUsage()
		}
		agentsCmdCurrent(confDir)
	case "check":
		probe := false
		for _, a := range args[1:] {
			if a == "--probe" {
				probe = true
			} else {
				agentsUsage()
			}
		}
		agentsCmdCheck(confDir, probe)
	default:
		agentsUsage()
	}
}

// agentsCLIConfig loads agents.json for the catalog views (list/check). The
// bool reports the file's presence: absent is a NOTE the command prints (the
// installer seeds it — availability itself is config-independent), while a
// present-but-unparseable file is a hard error (a broken config is never
// silently ignored — the registry's rule).
func agentsCLIConfig(confDir string) (agentsConfig, bool, error) {
	confPath := filepath.Join(confDir, "agents.json")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return agentsConfig{}, false, nil
		}
		return agentsConfig{}, false, fmt.Errorf("%s: unreadable: %w", confPath, err)
	}
	cfg, err := agentsParseConfig(raw, confPath)
	if err != nil {
		return agentsConfig{}, false, err
	}
	return cfg, true, nil
}

// agentsCmdList renders the catalog, one row per registry id (sorted): the
// id, display name, binary, availability, the selected mark and the source.
// The selected mark means "pinned" — it shows even when the pin is
// unavailable; `current` tells the whole story.
func agentsCmdList(confDir string) {
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(confDir, "agents"))
	if err != nil {
		agentsDie(err)
	}
	cfg, hasCfg, err := agentsCLIConfig(confDir)
	if err != nil {
		agentsDie(err)
	}
	type row struct{ id, name, binary, state, source string }
	rows := make([]row, 0, len(reg.ids))
	for _, id := range reg.ids {
		a := reg.byID[id]
		state := "ok"
		if ok, _ := agentsAvailable(&a); !ok {
			state = "missing"
		}
		if hasCfg && cfg.Selected == id {
			state += " · selected"
		}
		rows = append(rows, row{id, a.DisplayName, a.Binary, state, a.Source})
	}
	cols := []string{"ID", "AGENT", "BINARY", "STATE", "SOURCE"}
	w := make([]int, len(cols))
	for i, c := range cols {
		w[i] = utf8.RuneCountInString(c)
	}
	for _, r := range rows {
		vals := []string{r.id, r.name, r.binary, r.state, r.source}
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
		fmt.Println(line(r.id, r.name, r.binary, r.state, r.source))
	}
	// LOCA-101: the note lines are meta — faint on a terminal, plain in a
	// pipe (the bytes never change).
	if !hasCfg {
		fmt.Printf("\n%s\n", dim(fmt.Sprintf("note: no agents.json at %s — the installer seeds it (config/agents.json); no selection can resolve until then",
			filepath.Join(confDir, "agents.json"))))
	} else if cfg.Selected != "" {
		if _, ok := reg.byID[cfg.Selected]; !ok {
			fmt.Printf("\n%s\n", dim(fmt.Sprintf("note: selected agent %q is not in the registry (known ids: %s)",
				cfg.Selected, agentsKnownIDs(reg.ids))))
		}
	}
}

// agentsCmdSelect pins the selection through the shared write path
// (agentsPinSelection): the CLI keeps LOCA-68's rule — a missing agents.json
// is a refusal naming the path, never a silent create.
func agentsCmdSelect(confDir string, id string) {
	confPath, err := agentsPinSelection(confDir, id, false)
	if err != nil {
		agentsDie(err)
	}
	fmt.Printf("%s selected = %s — written to %s · effective at next spawn\n", sage("ok:"), id, confPath)
}

// agentsPinSelection is the ONE pin-write path — CLI `select`, the wizard's
// agent step and the panel's Agents screen all pin through it (LOCA-68/69),
// so no surface can write an agents.json another surface would disagree with.
// It validates the id against the registry AND its availability, then swaps
// only "selected", preserving every other key ($schema-note, the candidates
// order — the fallback chain keeps its documented meaning, PLAN §4).
//
// allowCreate seeds a fresh file from the registry when none exists: the CLI
// and the panel pass false (a missing file is a refusal naming the path —
// LOCA-68's design decision); the wizard passes true because writing
// agents.json IS its step's job. The seed carries the installer template's
// $schema-note and the whole catalog as candidates, so a seeded machine and
// a wizard-seeded one read identically.
func agentsPinSelection(confDir, id string, allowCreate bool) (string, error) {
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(confDir, "agents"))
	if err != nil {
		return "", err
	}
	a, ok := reg.byID[id]
	if !ok {
		return "", fmt.Errorf("unknown agent id %q (known ids: %s)", id, agentsKnownIDs(reg.ids))
	}
	if ok, why := agentsAvailable(&a); !ok {
		return "", fmt.Errorf("agent %q is not available — %s", id, why)
	}
	confPath := filepath.Join(confDir, "agents.json")
	top := map[string]json.RawMessage{}
	raw, rerr := os.ReadFile(confPath)
	switch {
	case rerr == nil:
		if err := json.Unmarshal(raw, &top); err != nil || top == nil {
			return "", fmt.Errorf("%s: malformed agents.json — fix or remove it first", confPath)
		}
	case os.IsNotExist(rerr):
		if !allowCreate {
			return "", fmt.Errorf("no agents.json at %s — the installer seeds it from the repo template (config/agents.json); nothing can resolve until then", confPath)
		}
		note, _ := json.Marshal("selected pins an agent; candidates = priority order; first available wins")
		cands, _ := json.Marshal(reg.ids)
		top["$schema-note"] = note
		top["candidates"] = cands
	default:
		return "", fmt.Errorf("%s: unreadable: %w", confPath, rerr)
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

// agentsCmdCurrent reports the resolved agent and the resolution reason —
// the resolver's OWN wording, because the CLI shares the watcher's and the
// panel's resolve call (agentsResolveAgent) and can never disagree with
// them. A refusal is a report, not a crash: the reason (every candidate
// named with its why) goes to stdout, exit 1. Unknown candidate ids the
// registry does not know are surfaced as a note — never silently dropped.
func agentsCmdCurrent(confDir string) {
	out, err := agentsResolveAgent(confDir)
	if err != nil {
		agentsDie(err)
	}
	if out.Adapter == nil {
		fmt.Println(out.Reason)
		os.Exit(1)
	}
	a := out.Adapter
	fmt.Printf("%s (%s) — %s\n", a.ID, a.DisplayName, out.Reason)
	if len(out.Skipped) > 0 {
		fmt.Printf("note: unknown candidate id(s) in agents.json: %s (not in the registry — resolution skipped them)\n",
			strings.Join(out.Skipped, ", "))
	}
}

// agentsCmdCheck reports availability per agent — one line per registry id
// (sorted): ok with the PATH fact, or missing with the why. A missing
// CANDIDATE carries the fallback-chain note (it will not win at resolve);
// a missing non-candidate does not (it never was in the chain). With --probe
// each found binary gets a version probe; a binary that is on PATH but never
// answers, or answers without output, is reported as a failure — the probe
// never fakes a version.
func agentsCmdCheck(confDir string, probe bool) {
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(confDir, "agents"))
	if err != nil {
		agentsDie(err)
	}
	cfg, hasCfg, err := agentsCLIConfig(confDir)
	if err != nil {
		agentsDie(err)
	}
	inCandidates := map[string]bool{}
	if hasCfg {
		for _, id := range cfg.Candidates {
			inCandidates[id] = true
		}
	}
	for _, id := range reg.ids {
		a := reg.byID[id]
		ok, why := agentsAvailable(&a)
		note := ""
		if !ok && inCandidates[id] {
			note = " (skipped in the fallback chain)"
		}
		// LOCA-101: the status tokens carry the colour (exposure red, healthy
		// sage); the id column stays plain, so the table alignment is never
		// at the mercy of an escape sequence.
		switch {
		case !ok && probe:
			fmt.Printf("%s · %s — %s%s\n", id, red("not probed"), red("missing"), note)
		case !ok:
			fmt.Printf("%s · %s · %s%s\n", id, red("missing"), why, note)
		case probe:
			v, perr := agentsProbeVersion(&a)
			if perr != nil {
				fmt.Printf("%s · %s — %v\n", id, red("probe failed"), perr)
			} else {
				fmt.Printf("%s · %s · %s\n", id, sage("ok"), v)
			}
		default:
			fmt.Printf("%s · %s · binary on PATH\n", id, sage("ok"))
		}
	}
	if !hasCfg {
		fmt.Printf("\n%s\n", dim(fmt.Sprintf("note: no agents.json at %s — nothing can resolve until the installer seeds it",
			filepath.Join(confDir, "agents.json"))))
	}
}

// agentsProbeVersion is the --probe deep check (PLAN §2: "a version probe is
// the optional deeper check behind --probe"): run the agent's binary with
// --version and report its first output line. A timeout or a non-zero exit
// is a reported failure, never a guessed version.
func agentsProbeVersion(a *agentAdapter) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, a.Binary, "--version").Output()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s, nil
		}
	}
	return "", fmt.Errorf("%s --version printed no output", a.Binary)
}
