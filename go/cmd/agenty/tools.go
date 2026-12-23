package main

// LOCA-40: categorized pluggable tools (docs/PLAN-pluggable-tools.md).
//
// A category is a capability slot the framework needs filled; each holds an
// ORDERED list of tool ids — order is priority, the first AVAILABLE tool
// wins, so a multi-tool list is a fallback chain. `project-management` is the
// one required category (PLAN §3): unresolved → the watcher refuses new
// sessions (the board is unreachable without it).
//
// Availability = the tool's MCP server is registered in the agent's
// MCP-registration file — the resolved adapter's "mcp-servers-file" fact
// (LOCA-80; for the shipped claude-code adapter that is ~/.claude.json →
// mcpServers, as before). That is a file check — fast, no server launch, no
// side effects (PLAN §5). `agenty tools check --probe` is the optional
// deeper look (command on PATH / url present — still never a launch).
//
// THE RESOLVER LANDS TWICE: this file serves the watcher (refusal) and the
// `agenty tools` CLI; the bash oracle (watch.sh tools_scan) serves the
// watcher half only — the CLI is Go-only per the LOCA-30 `panel` precedent
// (the wrapper parity harness never invokes it). The refusal and log strings
// below are the PARITY CONTRACT, byte-identical on both sides: pinned by
// tests/watcher.sh s27–s29, tests/go-status-parity.sh fixture J and
// tests/smoke.sh. Change them there too.
//
// Backward compatibility: tools.json MISSING → the feature is INACTIVE — no
// refusal, no state writes, and the watcher behaves exactly as before
// LOCA-40 (that is what keeps parity fixtures A–D and I green untouched).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// toolsRequiredCategory is the core category the framework cannot run without
// (PLAN §3). LOCA-41's adapters/<id>/meta.json carries a per-tool
// "required" flag, but v1 keeps the required CATEGORY a constant (the flag is
// informational; smoke drift-checks exactly one adapter carries it, under
// project-management).
const toolsRequiredCategory = "project-management"

// toolsRegistry is the SHIPPED FALLBACK tool id → MCP server name (as
// registered in the agent's MCP-registration file) — since LOCA-41 the
// SOURCE OF TRUTH is the
// adapters tree (adapters/<id>/meta.json, loaded by toolsServerRegistry in
// adapters.go); this constant only answers when the tree is unreachable
// (broken deploy). tests/smoke.sh drift-checks it against the tree. v1 ships
// the tools the framework itself depends on plus the browser slot the
// lean-mode MCP defaults already carry (config/mcp-keep.template.json).
// taiga/unlimited_svg are deliberately NOT adapters: their server entries
// carry machine-specific absolute paths, so "available" would be luck rather
// than configuration.
var toolsRegistry = map[string]string{
	"doop":       "doop",
	"paca":       "paca",
	"playwright": "playwright",
}

// toolsDefaultCategories mirrors config/tools.json (the install.sh seed
// template) — `agenty tools set` seeds exactly this when no config exists
// yet. Keep the two in sync.
func toolsDefaultCategories() map[string][]string {
	return map[string][]string{
		"project-management": {"paca"},
		"design":             {"doop"},
		"browser":            {},
	}
}

// toolsKnownIDs lists the known tool ids, sorted — derived from the adapters
// tree when reachable, else the shipped fallback registry (LOCA-41).
func toolsKnownIDs() []string {
	reg := toolsServerRegistry()
	ids := make([]string, 0, len(reg))
	for id := range reg {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// categoryResolution is one configured category after resolution.
type categoryResolution struct {
	Name     string
	Required bool
	Tools    []string
	// Statuses is parallel to Tools: "ok" | "missing" | "unknown id".
	Statuses []string
	Resolved string // first "ok" tool; "" when none is available
}

// toolsScanResult is the whole-config scan: what the watcher needs (Active /
// Refusal) and what the CLI renders (Categories).
type toolsScanResult struct {
	Active        bool // tools.json exists — the feature is on
	Unreadable    bool
	NotConfigured bool                 // config exists but carries no categories / no required key
	Categories    []categoryResolution // sorted by name
	Refusal       string               // "" when nothing is refused
	// Unverifiable — LOCA-224: the agent declares NO MCP registration file,
	// so the required-category check has nothing to resolve against. The
	// verdict is honest neither way: NOT a refusal (an adapter declaring no
	// file could otherwise never spawn at all — the 2026-12-22 fleet-wide
	// stall), and not a pass either (availability is unknown). The spawn
	// gate fails open on it and the CLI says so; the config's own shape
	// verdicts (unreadable / not configured / empty required list) stand
	// regardless of the registration source.
	Unverifiable bool
}

// toolsServers reads the MCP server NAMES registered in the agent's
// MCP-registration file (regFile — the resolved adapter's "mcp-servers-file",
// LOCA-80; an empty path = the adapter declares none). A missing or broken
// file yields the empty set — availability degrades to "missing", never a
// hard error (the tools.json scan owns refusal).
func toolsServers(regFile string) map[string]bool {
	servers := map[string]bool{}
	raw, err := os.ReadFile(regFile)
	if err != nil {
		return servers
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return servers
	}
	for name := range doc.MCPServers {
		servers[name] = true
	}
	return servers
}

const toolsUnreadableRefusal = "tools config unreadable — new sessions refused"

func toolsNotConfiguredRefusal() string {
	return fmt.Sprintf("required category '%s' not configured — new sessions refused", toolsRequiredCategory)
}

// toolsScan resolves ~/.config/agenty/tools.json (confDir/tools.json) against
// the MCP servers registered in the agent's MCP-registration file (regFile —
// the resolved adapter's "mcp-servers-file", LOCA-80). Shape validation
// mirrors the bash oracle's jq program verdict for verdict (watch.sh
// tools_scan):
//
//	missing file            → inactive (backward compatibility)
//	top level not an object  → unreadable
//	"categories" absent     → not configured
//	categories not an object
//	  (incl. explicit null)  → unreadable
//	any value not an array
//	any element not a string → unreadable
//	required key absent     → not configured
//	required key []        → unresolved (empty list)
//	otherwise               → resolve, refuse when nothing is available
func toolsScan(regFile, confDir string) toolsScanResult {
	res := toolsScanResult{}
	confPath := filepath.Join(confDir, "tools.json")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		return res // INACTIVE
	}
	res.Active = true

	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		// A top-level `null` unmarshals cleanly into a nil map — rejected
		// here exactly like the oracle's jq `type != "object"` check.
		res.Unreadable = true
		res.Refusal = toolsUnreadableRefusal
		return res
	}
	catsRaw, hasCats := top["categories"]
	if !hasCats {
		res.NotConfigured = true
		res.Refusal = toolsNotConfiguredRefusal()
		return res
	}
	cats, ok := toolsParseCategories(catsRaw)
	if !ok {
		res.Unreadable = true
		res.Refusal = toolsUnreadableRefusal
		return res
	}

	servers := toolsServers(regFile)
	reg := toolsServerRegistry() // LOCA-41: adapters-derived, shipped fallback
	names := make([]string, 0, len(cats))
	for name := range cats {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tools := cats[name]
		cr := categoryResolution{
			Name:     name,
			Required: name == toolsRequiredCategory,
			Tools:    tools,
			Statuses: make([]string, len(tools)),
		}
		for i, id := range tools {
			server, known := reg[id]
			switch {
			case !known:
				cr.Statuses[i] = "unknown id"
			case servers[server]:
				cr.Statuses[i] = "ok"
			default:
				cr.Statuses[i] = "missing"
			}
			if cr.Statuses[i] == "ok" && cr.Resolved == "" {
				cr.Resolved = id
			}
		}
		res.Categories = append(res.Categories, cr)
	}

	// The required-category rule (PLAN §3/§5): unresolved → refusal.
	var pm *categoryResolution
	for i := range res.Categories {
		if res.Categories[i].Name == toolsRequiredCategory {
			pm = &res.Categories[i]
		}
	}
	if pm == nil {
		res.NotConfigured = true
		res.Refusal = toolsNotConfiguredRefusal()
		return res
	}
	switch {
	case len(pm.Tools) == 0:
		// An empty required list is a CONFIG error, not a registration
		// verdict — it refuses with or without a registration file (LOCA-224
		// fail-open is scoped to "declares no file", never to "resolves
		// nothing").
		res.Refusal = fmt.Sprintf("required category '%s' unresolved (empty list) — new sessions refused", toolsRequiredCategory)
	case pm.Resolved == "":
		if regFile == "" {
			// LOCA-224 fail-open: the agent declares NO MCP registration
			// file, so nothing can resolve — refusing here would mean the
			// adapter could never spawn at all. The 2026-12-22 incident:
			// opencode/pi declare no file, the gate read "paca: missing"
			// against nothing, and every new spawn fleet-wide was refused
			// until a human moved the selection back. The honest verdict is
			// UNVERIFIABLE: the spawn gate skips the check (logged), the CLI
			// says so — a missing registration file is an absence of
			// evidence, not evidence of absence.
			res.Unverifiable = true
		} else {
			res.Refusal = fmt.Sprintf("required category '%s' unresolved (%s) — new sessions refused",
				toolsRequiredCategory, toolsPairList(*pm))
		}
	}
	return res
}

// toolsScanFor resolves the spawn gate for ONE project (LOCA-224): the scan
// of the agent that project's session actually runs under — its marker's pin
// (LOCA-222) when one exists, else the machine selection's scan (`tools`,
// byte-for-byte). A dangling pin (the registry trees lost the adapter) falls
// back to the selection too, matching sessionAgentFor's observation fallback:
// a stale marker never crashes or mis-gates a pass. Results for the same agent
// are memoized for the pass (onePass resets the map with the w.tools
// recompute), so the gate never sees two verdicts for one agent in one pass.
func (w *watcher) toolsScanFor(proj string) toolsScanResult {
	if pin := w.markerPin(proj); pin != "" {
		if a, ok := agentByID(pin); ok {
			if r, hit := w.toolsMemo[pin]; hit {
				return r
			}
			r := toolsScan(agentMcpServersFile(a), w.cfg.PromptDir)
			if w.toolsMemo == nil {
				w.toolsMemo = map[string]toolsScanResult{}
			}
			w.toolsMemo[pin] = r
			return r
		}
	}
	return w.tools
}

// toolsParseCategories validates the "categories" value VERDICT-FOR-VERDICT
// with the oracle's jq program (watch.sh tools_scan): every value must be an
// array, every element must be a JSON string. The explicit checks matter
// because Go's decoder is laxer than jq in two spots: a null VALUE unmarshals
// into a nil slice without error, and a null ELEMENT unmarshals into "" —
// jq's `type != "array"` / `type != "string"` arms reject both.
func toolsParseCategories(raw json.RawMessage) (map[string][]string, bool) {
	var elts map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &elts); err != nil || elts == nil {
		return nil, false
	}
	cats := make(map[string][]string, len(elts))
	for name, list := range elts {
		if list == nil {
			return nil, false // explicit null category value
		}
		tools := make([]string, len(list))
		for i, e := range list {
			if string(e) == "null" {
				return nil, false // null element — jq rejects it, Go would read ""
			}
			var s string
			if json.Unmarshal(e, &s) != nil {
				return nil, false
			}
			tools[i] = s
		}
		cats[name] = tools
	}
	return cats, true
}

// toolsPairList renders "id: status" pairs — the form the refusal strings
// and `check`'s UNRESOLVED rows use ("paca: missing, playwright: unknown id").
func toolsPairList(cr categoryResolution) string {
	parts := make([]string, 0, len(cr.Tools))
	for i, id := range cr.Tools {
		parts = append(parts, fmt.Sprintf("%s: %s", id, cr.Statuses[i]))
	}
	return strings.Join(parts, ", ")
}

// toolsStatusList renders "id(status)" pairs — the form `list` uses.
func toolsStatusList(cr categoryResolution) string {
	parts := make([]string, 0, len(cr.Tools))
	for i, id := range cr.Tools {
		parts = append(parts, fmt.Sprintf("%s(%s)", id, cr.Statuses[i]))
	}
	return strings.Join(parts, ", ")
}

// toolsSetContent validates one category's ordered list and returns the
// tools.json bytes it produces — the CLI and the panel share this builder so
// both validate VERDICT-FOR-VERDICT (unknown ids, the required-category
// refusal). The config is seeded from the shipped defaults when missing; an
// existing file's $schema-note and untouched categories ride along verbatim
// (sorted-key, 2-space JSON with a trailing newline — byte-stable across
// re-runs). Writing is the caller's job: the CLI writes directly
// (toolsSet), the panel goes through writeAtomic so every panel save leaves a
// *.bak-pre-panel-* backup and an unchanged save is a no-op (LOCA-43).
func toolsSetContent(confPath, category string, ids []string, force bool) ([]byte, error) {
	for _, id := range ids {
		if _, ok := toolsServerRegistry()[id]; !ok {
			return nil, fmt.Errorf("unknown tool id '%s' (known ids: %s)", id, strings.Join(toolsKnownIDs(), ", "))
		}
	}
	if category == toolsRequiredCategory && len(ids) == 0 && !force {
		return nil, fmt.Errorf("refusing to empty required category '%s' (new sessions would be refused) — pass --force to confirm", category)
	}
	if ids == nil {
		ids = []string{}
	}

	cats := toolsDefaultCategories()
	var schemaNote json.RawMessage
	if raw, err := os.ReadFile(confPath); err == nil {
		var top map[string]json.RawMessage
		if err := json.Unmarshal(raw, &top); err != nil || top == nil {
			return nil, fmt.Errorf("tools config unreadable — fix or remove it first (%s)", confPath)
		}
		schemaNote = top["$schema-note"]
		if catsRaw, ok := top["categories"]; ok {
			var existing map[string][]string
			if err := json.Unmarshal(catsRaw, &existing); err == nil && existing != nil {
				for name, tools := range existing {
					cats[name] = tools
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("tools config not readable: %v", err)
	}
	cats[category] = ids

	doc := struct {
		SchemaNote json.RawMessage     `json:"$schema-note,omitempty"`
		Categories map[string][]string `json:"categories"`
	}{SchemaNote: schemaNote, Categories: cats}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// toolsSet is the CLI write path: build, then write in place.
func toolsSet(confPath, category string, ids []string, force bool) error {
	out, err := toolsSetContent(confPath, category, ids, force)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(confPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(confPath, out, 0o644)
}

// ---------------------------------------------------------------------------
// CLI — `agenty tools list|set|check [--probe]` (Go-only, PLAN §7)
// ---------------------------------------------------------------------------

func toolsUsage() {
	fmt.Fprintln(os.Stderr, `usage: agenty tools <list|set|check|catalog|refresh> [--probe]
  list   categories, resolved tool and per-tool availability
  set    <category> <tool>[,<tool>…] — ordered list (first available tool wins);
         validates ids; --force may empty the required category
  check  availability report (exit 1 when the required category is unresolved
         or the config is unreadable); each resolved tool is annotated with
         the catalog entries that declare it; --probe adds per-server depth
         (never launches)
  catalog [category]   browse the committed tool catalog + local overlay
         (browsing data only — never affects tool resolution)
  refresh [--category <c>]  re-run the collector into the local overlay
         ~/.config/agenty/tool-catalog.local.json (browsing only)
known tool ids: `+strings.Join(toolsKnownIDs(), ", "))
	os.Exit(1)
}

// toolsConfDir mirrors loadCfg's PromptDir: AGENTY_CONFIG_DIR when set,
// ~/.config/agenty otherwise (panel_config.go's rule — the watcher reads the
// same tools.json through cfg.PromptDir).
func toolsConfDir() string {
	return envStr("AGENTY_CONFIG_DIR", filepath.Join(os.Getenv("HOME"), ".config", "agenty"))
}

func toolsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	confDir := toolsConfDir()
	if len(args) == 0 {
		toolsUsage()
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			toolsUsage()
		}
		toolsCmdList(confDir)
	case "check":
		probe := false
		for _, a := range args[1:] {
			if a == "--probe" {
				probe = true
			} else {
				toolsUsage()
			}
		}
		toolsCmdCheck(confDir, probe)
	case "set":
		toolsCmdSet(confDir, args[1:])
	case "catalog":
		if len(args) > 2 {
			toolsUsage()
		}
		onlyCat := ""
		if len(args) == 2 {
			onlyCat = args[1]
		}
		toolsCmdCatalog(confDir, onlyCat)
	case "refresh":
		toolsCmdRefresh(confDir, args[1:])
	default:
		toolsUsage()
	}
}

func toolsCmdList(confDir string) {
	res := toolsScan(agentMcpServersFile(currentAgent()), confDir) // LOCA-80: adapter-declared registration file
	confPath := filepath.Join(confDir, "tools.json")
	// LOCA-101: the inactive-resolver line is meta (an unseeded machine is
	// today's world, not a failure) — faint; an unreadable config is exposure
	// — red. Piped runs keep today's bytes exactly.
	if !res.Active {
		fmt.Printf("%s\n", dim(fmt.Sprintf("tools config: missing (%s) — resolver inactive", confPath)))
		fmt.Printf("known tool ids: %s\n", strings.Join(toolsKnownIDs(), ", "))
		return
	}
	fmt.Printf("tools config: %s\n", confPath)
	if res.Unreadable {
		fmt.Println(red("tools config unreadable"))
		fmt.Printf("known tool ids: %s\n", strings.Join(toolsKnownIDs(), ", "))
		return
	}
	for _, c := range res.Categories {
		mark := ""
		if c.Required {
			mark = " (required)"
		}
		switch {
		case len(c.Tools) == 0:
			fmt.Printf("%s%s: (empty)\n", c.Name, mark)
		case c.Resolved != "":
			fmt.Printf("%s%s: resolved %s — %s\n", c.Name, mark, c.Resolved, toolsStatusList(c))
		default:
			fmt.Printf("%s%s: none available — %s\n", c.Name, mark, toolsStatusList(c))
		}
	}
	if res.Unverifiable {
		// LOCA-224: the honest note — "none available" above reads as a
		// verdict about the machine, but with no registration file there is
		// nothing to check against at all.
		fmt.Printf("%s\n", dim("note: the agent declares no MCP registration file — availability unverifiable; the spawn gate skips the required-category check"))
	}
	if res.Refusal != "" {
		fmt.Printf("refused: %s\n", red(res.Refusal))
	}
}

func toolsCmdCheck(confDir string, probe bool) {
	// LOCA-80: the registration file comes from the resolved agent adapter
	// (observation resolve — a broken agents.json warns once and falls back
	// to the compiled-in claude-code defaults, which name today's file).
	regFile := agentMcpServersFile(currentAgent())
	res := toolsScan(regFile, confDir)
	confPath := filepath.Join(confDir, "tools.json")
	if !res.Active {
		// LOCA-101: inactive is meta (faint); the verdict carries the colour.
		fmt.Printf("%s\n", dim(fmt.Sprintf("tools config: missing (%s) — resolver inactive", confPath)))
		fmt.Println(sage("RESULT: ok"))
		return
	}
	if res.Unreadable {
		fmt.Printf("tools config: %s — %s\n", confPath, red("unreadable"))
		fmt.Println(red("RESULT: FAIL"))
		os.Exit(1)
	}
	// LOCA-168 (plan §3.3): the alignment contract, visible from the tools
	// side — each resolved tool is annotated with the catalog entries that
	// declare it. No catalog deployed → the empty map → today's bytes.
	declaredBy := skillsDeclaredBy()
	for _, c := range res.Categories {
		mark := ""
		if c.Required {
			mark = " (required)"
		}
		switch {
		case len(c.Tools) == 0:
			fmt.Printf("%s%s: (empty — optional)\n", c.Name, mark)
		case c.Resolved != "":
			fmt.Println(toolsCheckResolvedLine(c, toolsDeclaredFragments(declaredBy, c)))
		case res.Unverifiable && c.Required:
			// LOCA-224: with no registration file there is nothing to check
			// against — UNRESOLVED would read as a verdict about the machine,
			// so the required category renders the honest absence-of-evidence
			// verdict instead (and the run stays a pass: the gate fails open).
			fmt.Printf("%s%s: %s — the agent declares no MCP registration file\n", c.Name, mark, amber("UNVERIFIABLE"))
		default:
			fmt.Printf("%s%s: %s (%s)\n", c.Name, mark, red("UNRESOLVED"), toolsPairList(c))
		}
		if probe {
			for _, id := range c.Tools {
				fmt.Println(toolsProbeLine(regFile, id))
			}
		}
	}
	if res.Unverifiable {
		fmt.Println(dim("note: the spawn gate skips the required-category check for this agent (spawns are not refused)"))
	}
	if res.Refusal != "" {
		fmt.Println(res.Refusal)
		fmt.Println("RESULT: FAIL")
		os.Exit(1)
	}
	fmt.Println("RESULT: ok")
}

// toolsCheckResolvedLine renders one resolved category's `tools check` line:
// the verdict plus, when catalog entries declare it, the declaring entries
// on the SAME line (the live-machine check caught the first cut of the
// annotation splitting onto its own line — the renderer keeps the shape in
// one place so a test can pin it).
func toolsCheckResolvedLine(c categoryResolution, frags []string) string {
	mark := ""
	if c.Required {
		mark = " (required)"
	}
	line := fmt.Sprintf("%s%s: resolved %s", c.Name, mark, c.Resolved)
	if len(frags) > 0 {
		line += " — declared by " + strings.Join(frags, ", ")
	}
	return line
}

// toolsDeclaredFragments is the LOCA-168 annotation data for one resolved
// category: the entries declaring the resolved tool id directly, then the
// entries declaring the category itself — deduped, first wins. The fragment
// shape (`skill "name"` / `workflow "name"`) is skillsDeclaredBy's.
func toolsDeclaredFragments(declaredBy map[string][]string, c categoryResolution) []string {
	var out []string
	seen := map[string]bool{}
	for _, ref := range []string{c.Resolved, c.Name} {
		for _, frag := range declaredBy[ref] {
			if seen[frag] {
				continue
			}
			seen[frag] = true
			out = append(out, frag)
		}
	}
	return out
}

// toolsProbeLine is the --probe depth check: it inspects the server entry in
// the agent's MCP-registration file (regFile — the resolved adapter's
// "mcp-servers-file", LOCA-80; command on PATH / url present) and NEVER
// launches anything (PLAN §5 — the file-based signal stays the default
// availability rule; probe is advisory). An adapter declaring no registration
// file reports that gap instead of confirming or denying anything.
func toolsProbeLine(regFile, id string) string {
	server, known := toolsServerRegistry()[id]
	if !known {
		return fmt.Sprintf("probe: %s — unknown tool id (not probed)", id)
	}
	if regFile == "" {
		return fmt.Sprintf("probe: %s — agent declares no MCP-servers file, server '%s' not confirmed", id, server)
	}
	raw, err := os.ReadFile(regFile)
	if err != nil {
		return fmt.Sprintf("probe: %s — MCP-servers file unreadable, server '%s' not confirmed", id, server)
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return fmt.Sprintf("probe: %s — MCP-servers file unreadable, server '%s' not confirmed", id, server)
	}
	entryRaw, ok := doc.MCPServers[server]
	if !ok {
		return fmt.Sprintf("probe: %s — server '%s' not configured (missing)", id, server)
	}
	var entry map[string]json.RawMessage
	if json.Unmarshal(entryRaw, &entry) != nil {
		return fmt.Sprintf("probe: %s — server '%s' entry malformed", id, server)
	}
	var url string
	if json.Unmarshal(entry["url"], &url) == nil && url != "" {
		return fmt.Sprintf("probe: %s — url configured (%s)", id, url)
	}
	var cmd string
	if json.Unmarshal(entry["command"], &cmd) == nil && cmd != "" {
		if _, err := exec.LookPath(cmd); err == nil {
			return fmt.Sprintf("probe: %s — command '%s' on PATH", id, cmd)
		}
		return fmt.Sprintf("probe: %s — command '%s' not on PATH", id, cmd)
	}
	return fmt.Sprintf("probe: %s — server '%s' registered, no command/url (never launched)", id, server)
}

func toolsCmdSet(confDir string, args []string) {
	force := false
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--force" {
			force = true
		} else {
			rest = append(rest, a)
		}
	}
	if len(rest) != 2 {
		toolsUsage()
	}
	category, csv := rest[0], rest[1]
	ids := []string{}
	if strings.TrimSpace(csv) != "" {
		for _, p := range strings.Split(csv, ",") {
			if p = strings.TrimSpace(p); p != "" {
				ids = append(ids, p)
			}
		}
	}
	confPath := filepath.Join(confDir, "tools.json")
	if err := toolsSet(confPath, category, ids, force); err != nil {
		fmt.Fprintf(os.Stderr, "agenty tools: error: %v\n", err)
		os.Exit(1)
	}
	if force && len(ids) == 0 && category == toolsRequiredCategory {
		fmt.Printf("warning: '%s' is required — emptying it makes the watcher refuse new sessions\n", category)
	}
	if len(ids) == 0 {
		fmt.Printf("set %s = (empty)\n", category)
	} else {
		fmt.Printf("set %s = %s\n", category, strings.Join(ids, ","))
	}
}
