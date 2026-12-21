package main

// LOCA-179 — the workflow builder's core library (docs/PLAN-workflow-builder.md
// §3.2–§3.3, story LOCA-177). Every face shares this: the `agenty flows` CLI
// (flows_cli.go), the `agenty builder` server (LOCA-180) and the web UI's
// Builder section (LOCA-182) all sit on the functions below — one source of
// truth for the two storage scopes, the CRUD cores and the compiler.
//
// The compile step is the bridge that keeps the framework's running machinery
// untouched: a flow graph compiles to a NORMAL catalog workflow (frontmatter
// + ordered step bodies + the condition/loop protocol section), so
// `agenty workflows compose` and the watcher's spawn path consume it without
// knowing a graph ever existed. The compiled file lands in the USER workflows
// catalog — a same-named shipped seed is shadowed by identity, never edited
// (the catalog's own copy-on-write rule, workflows_cli.go's lede).
//
// The verdict protocol (§3.3) is what makes free text drive the flow
// deterministically: the compiled prompt instructs the session to emit
// exactly one line per evaluation — {"verdict":"<label>","reason":"<sentence>"}
// — <label> from the block's declared set; an unparseable or off-label verdict
// follows the declared failure target (a condition's first branch, a loop's
// fixed "stop"). The protocol is prompt-level (no code executes it), but the
// format is pinned here with parser tests and given a reference walker
// (SimulateFlow) so the semantics a later harness parses from a transcript are
// the semantics tested today.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ---------------------------------------------------------------------------
// Scopes — where flows live
// ---------------------------------------------------------------------------

// The two flow scopes (plan §3.2). Project scope is the repo's own flows;
// global scope is the machine-wide catalog. Both are user territory — the
// shipped-seed rule applies at compile time (the compiled workflow lands in
// the user workflows catalog, seeds are never touched).
const (
	FlowScopeProject = "project"
	FlowScopeGlobal  = "global"
)

// flowScope is one storage location of the flow catalog.
type flowScope struct {
	Scope string
	Dir   string // "" = not configured (no HOME, or an empty override)
}

// agentyConfDir resolves the config dir: AGENTY_CONFIG_DIR when set, else
// ~/.config/agenty. "" when neither is available (no HOME) — every caller
// treats that as "scope unconfigured", the catalog's own rule.
func agentyConfDir() string {
	if confDir := os.Getenv("AGENTY_CONFIG_DIR"); confDir != "" {
		return confDir
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".config", "agenty")
	}
	return ""
}

// flowsProjectKey derives the project-scope key for one absolute project
// path: a readable basename prefix plus the first 8 hex chars of the path's
// sha256 — the same truncation the watcher state files use (state.go), so
// two checkouts that share a basename still get distinct directories. The
// basename is lowercased and every non-[a-z0-9] rune becomes a single '-'
// (runs collapsed, edges trimmed); it is capped at 40 chars because the hash
// suffix — not the prefix — is what makes the key unique.
func flowsProjectKey(absPath string) string {
	base := filepath.Base(absPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "root"
	}
	var b strings.Builder
	lastDash := true // starts "trimmed" so leading separators are dropped
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	key := strings.TrimRight(b.String(), "-")
	if key == "" {
		key = "root"
	}
	if len(key) > 40 {
		key = key[:40]
	}
	sum := sha256.Sum256([]byte(absPath))
	return key + "-" + hex.EncodeToString(sum[:])[:8]
}

// flowsScopes resolves the scopes, project scope first (the nearer scope is
// the override, like user-vs-shipped in the catalogs). Env overrides:
// AGENTY_FLOWS_DIR (project) and AGENTY_FLOWS_GLOBAL_DIR (global); the
// defaults are <confDir>/projects/<key>/flows and <confDir>/flows, where
// confDir follows the catalog's own resolution (AGENTY_CONFIG_DIR, else
// ~/.config/agenty) and <key> is flowsProjectKey(cwd).
//
// LOCA-185: the project scope used to be <cwd>/.agenty/flows — inside the
// checkout, so every flow created in a worker-managed repo left an untracked
// .agenty/ behind. It now lives under the config dir, keyed by the project's
// absolute path: creating a flow never dirties a tree. With no config dir to
// key by (no HOME, no AGENTY_CONFIG_DIR) the project scope is unconfigured
// (""), the same shape the global scope uses — AGENTY_FLOWS_DIR remains the
// escape hatch.
func flowsScopes() []flowScope {
	proj := os.Getenv("AGENTY_FLOWS_DIR")
	if proj == "" {
		if cwd, err := os.Getwd(); err == nil {
			if confDir := agentyConfDir(); confDir != "" {
				proj = filepath.Join(confDir, "projects", flowsProjectKey(cwd), "flows")
			}
		}
	}
	glob := os.Getenv("AGENTY_FLOWS_GLOBAL_DIR")
	if glob == "" {
		if confDir := agentyConfDir(); confDir != "" {
			glob = filepath.Join(confDir, "flows")
		}
	}
	return []flowScope{{FlowScopeProject, proj}, {FlowScopeGlobal, glob}}
}

// flowsScopeDir resolves one scope's directory.
func flowsScopeDir(scope string) (string, error) {
	for _, sc := range flowsScopes() {
		if sc.Scope == scope {
			return sc.Dir, nil
		}
	}
	return "", fmt.Errorf("unknown scope %q (want %q or %q)", scope, FlowScopeProject, FlowScopeGlobal)
}

// ---------------------------------------------------------------------------
// Entries — list / show
// ---------------------------------------------------------------------------

// FlowEntry is one flow as list and show see it: the name (the file stem),
// the scope it was found in, its path, the parsed graph (nil when the file
// does not parse) and the parse error ("" when it parses).
type FlowEntry struct {
	Name  string
	Scope string
	Path  string
	Flow  *Flow
	Err   string
}

// flowsList walks both scopes and returns every flow, project scope first,
// names sorted inside each scope. A scope that does not exist yet is empty,
// not an error; a file that does not parse is listed with its error (the
// catalog lists broken entries too — hiding them would hide the problem).
func flowsList() []FlowEntry {
	var out []FlowEntry
	for _, sc := range flowsScopes() {
		if sc.Dir == "" {
			continue
		}
		des, err := os.ReadDir(sc.Dir)
		if err != nil {
			continue
		}
		for _, de := range des {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
				continue
			}
			e := FlowEntry{
				Name:  strings.TrimSuffix(de.Name(), ".json"),
				Scope: sc.Scope,
				Path:  filepath.Join(sc.Dir, de.Name()),
			}
			f, err := LoadFlow(e.Path)
			if err != nil {
				e.Err = err.Error()
			} else {
				e.Flow = f
			}
			out = append(out, e)
		}
	}
	// ReadDir yields names sorted and the scopes iterate project-first, so a
	// stable sort by name keeps the scope grouping intact.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// flowsResolve finds one flow by name — project scope first (the nearer scope
// overrides, the catalog's identity rule). The error is "not found"; a file
// that exists but does not parse comes back as an entry with Err set, so show
// can report the parse failure with the path.
func flowsResolve(name string) (*FlowEntry, error) {
	for _, sc := range flowsScopes() {
		if sc.Dir == "" {
			continue
		}
		path := filepath.Join(sc.Dir, name+".json")
		if !isRegularFile(path) {
			continue
		}
		e := &FlowEntry{Name: name, Scope: sc.Scope, Path: path}
		f, err := LoadFlow(path)
		if err != nil {
			e.Err = err.Error()
		} else {
			e.Flow = f
		}
		return e, nil
	}
	var looked []string
	for _, sc := range flowsScopes() {
		if sc.Dir != "" {
			looked = append(looked, filepath.Join(sc.Dir, name+".json"))
		}
	}
	hint := "no flow directories configured"
	if len(looked) > 0 {
		hint = "looked in: " + strings.Join(looked, ", ")
	}
	return nil, fmt.Errorf("flow '%s' not found (%s)", name, hint)
}

// ---------------------------------------------------------------------------
// new / delete — the user copies
// ---------------------------------------------------------------------------

// flowsCheckName validates a flow name — the same shape as the catalog's
// names, with the .json stem suffix instead of .md.
func flowsCheckName(name string) error {
	if name == "" {
		return fmt.Errorf("empty name")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("invalid name %q", name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("name %q must not contain path separators", name)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("name %q must not start with '-'", name)
	}
	if strings.HasSuffix(name, ".json") {
		return fmt.Errorf("name %q must not carry the .json suffix — the name is the file stem", name)
	}
	return nil
}

// starterFlow is the skeleton `new` writes: the minimal VALID flow — start
// connected to end, zero validator findings — so a fresh flow opens in the
// builder with nothing to fix before it can grow.
func starterFlow(name string) *Flow {
	return &Flow{
		Schema: FlowSchemaV1,
		Name:   name,
		Nodes: []FlowNode{
			{ID: "n1", Type: FlowNodeStart, X: 0, Y: 0},
			// 480, not the original 200: the editor's blocks are 210px wide
			// (webui's .fb), so a starter end at 200 overlapped the start
			// block and hid its edge underneath (found in LOCA-181
			// verification — the first thing New shows must read cleanly).
			{ID: "n2", Type: FlowNodeEnd, X: 480, Y: 0},
		},
		Edges: []FlowEdge{{From: "n1", To: "n2"}},
	}
}

// flowsNew writes the starter skeleton into the target scope and returns its
// path. An existing file in the SAME scope is refused (delete first); the
// other scope keeping the same name is fine — the scopes are separate lists,
// like user vs shipped in the catalogs.
func flowsNew(name, scope string) (string, error) {
	if err := flowsCheckName(name); err != nil {
		return "", err
	}
	if scope == "" {
		scope = FlowScopeProject
	}
	dir, err := flowsScopeDir(scope)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", fmt.Errorf("no %s flows directory configured — nothing to write to", scope)
	}
	path := filepath.Join(dir, name+".json")
	if isRegularFile(path) {
		return "", fmt.Errorf("a flow already exists at %s — delete it first (agenty flows delete %s) or choose another name", path, name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := starterFlow(name).Save(path); err != nil {
		return "", err
	}
	return path, nil
}

// flowsDelete removes a user flow. With an explicit scope it must be there;
// with "" it resolves project-scope-first and deletes the first copy it
// finds (the same resolution show uses). The report names the scope.
func flowsDelete(name, scope string) (string, error) {
	if err := flowsCheckName(name); err != nil {
		return "", err
	}
	if scope != "" {
		dir, err := flowsScopeDir(scope)
		if err != nil {
			return "", err
		}
		if dir == "" {
			return "", fmt.Errorf("no %s flows directory configured — nothing to delete from", scope)
		}
		path := filepath.Join(dir, name+".json")
		if !isRegularFile(path) {
			return "", fmt.Errorf("no %s flow %q at %s", scope, name, path)
		}
		if err := os.Remove(path); err != nil {
			return "", err
		}
		return fmt.Sprintf("deleted %s (%s scope)", path, scope), nil
	}
	for _, sc := range flowsScopes() {
		if sc.Dir == "" {
			continue
		}
		path := filepath.Join(sc.Dir, name+".json")
		if !isRegularFile(path) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return "", err
		}
		return fmt.Sprintf("deleted %s (%s scope)", path, sc.Scope), nil
	}
	return "", fmt.Errorf("no flow %q in either scope", name)
}

// ---------------------------------------------------------------------------
// Compile — graph → workflow markdown
// ---------------------------------------------------------------------------

// flowBlockTitle is a block's display name: its title, else the kind's
// default word for start/end, else the node id.
func flowBlockTitle(nd FlowNode) string {
	if nd.Title != "" {
		return nd.Title
	}
	switch nd.Type {
	case FlowNodeStart:
		return "Start"
	case FlowNodeEnd:
		return "End"
	}
	return nd.ID
}

// flowFailureLabel is the block's declared failure target (plan §3.3): a
// condition's first branch; a loop's fixed "stop" (the design's loop
// inspector — a confused judge can never spin the loop forever, and the cap
// ends it regardless).
func flowFailureLabel(nd FlowNode) string {
	if nd.Type == FlowNodeLoop {
		return "stop"
	}
	if len(nd.Branches) > 0 {
		return nd.Branches[0].Label
	}
	return ""
}

// flowsCompileText renders a flow as workflow markdown: frontmatter (name,
// description, the union of the blocks' attached skills), the execution
// lede, then the blocks in deterministic walk order — steps with their
// bodies, conditions with their verdict contract and branch targets, loops
// with the capped pass protocol. Validation comes FIRST: a flow with findings
// does not compile (the findings are the error).
func flowsCompileText(f *Flow) (string, error) {
	if findings := f.Validate(); len(findings) > 0 {
		parts := make([]string, 0, len(findings))
		for _, fs := range findings {
			parts = append(parts, fmt.Sprintf("[%s] %s: %s", fs.Code, fs.Path, fs.Reason))
		}
		return "", fmt.Errorf("flow %q has %d problem(s): %s", f.Name, len(findings), strings.Join(parts, "; "))
	}

	// Walk order: depth-first from the start, edges in declaration order;
	// blocks the walk cannot reach (the validator does not flag unreachable
	// non-end blocks) are appended in document order, so no block silently
	// disappears from the compiled prompt.
	order := make([]int, 0, len(f.Nodes))
	visited := make(map[int]bool, len(f.Nodes))
	byID := make(map[string]int, len(f.Nodes))
	for i, nd := range f.Nodes {
		if _, ok := byID[nd.ID]; !ok {
			byID[nd.ID] = i
		}
	}
	var walk func(idx int)
	walk = func(idx int) {
		if visited[idx] {
			return
		}
		visited[idx] = true
		order = append(order, idx)
		for _, e := range f.Edges {
			if e.From != f.Nodes[idx].ID {
				continue
			}
			if to, ok := byID[e.To]; ok {
				walk(to)
			}
		}
	}
	for i, nd := range f.Nodes {
		if nd.Type == FlowNodeStart {
			walk(i)
			break
		}
	}
	for i := range f.Nodes {
		if !visited[i] {
			order = append(order, i)
		}
	}
	number := make(map[int]int, len(order)) // node index → block number
	for pos, idx := range order {
		number[idx] = pos + 1
	}

	// The attached-skills union: every block's skills in walk order, deduped.
	var skills []string
	seenSkill := map[string]bool{}
	for _, idx := range order {
		for _, s := range f.Nodes[idx].Skills {
			if !seenSkill[s] {
				seenSkill[s] = true
				skills = append(skills, s)
			}
		}
	}

	target := func(idx int) string {
		return fmt.Sprintf("%d. %s", number[idx], flowBlockTitle(f.Nodes[idx]))
	}
	edgesFrom := func(id string) []FlowEdge {
		var out []FlowEdge
		for _, e := range f.Edges {
			if e.From == id {
				out = append(out, e)
			}
		}
		return out
	}

	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", f.Name)
	if f.Description != "" {
		fmt.Fprintf(&b, "description: %s\n", f.Description)
	}
	if len(skills) > 0 {
		b.WriteString("skills:\n")
		for _, s := range skills {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	b.WriteString("---\n\n")

	if f.Description != "" {
		desc := f.Description
		if !strings.HasSuffix(desc, ".") {
			desc += "."
		}
		fmt.Fprintf(&b, "You are running the flow %q — %s\n", f.Name, desc)
	} else {
		fmt.Fprintf(&b, "You are running the flow %q.\n", f.Name)
	}
	fmt.Fprintf(&b, "This workflow was compiled from the visual flow %q (%s).\n", f.Name, FlowSchemaV1)
	b.WriteString("Follow the blocks in order. At every condition and loop block, emit the verdict\n")
	b.WriteString("line the block declares — exactly one line of strict JSON, nothing else around it.\n")
	b.WriteString("An unparseable or off-label verdict always follows the block's declared failure target.\n")
	b.WriteString("\n## Blocks\n")

	for _, idx := range order {
		nd := f.Nodes[idx]
		heading := fmt.Sprintf("### %d. %s — %s", number[idx], flowBlockTitle(nd), nd.Type)
		if nd.Type == FlowNodeLoop {
			capNote := fmt.Sprintf("max %d passes", nd.MaxIterations)
			if nd.MaxIterations <= 0 {
				capNote = "no cap declared — add maxIterations"
			}
			heading = fmt.Sprintf("### %d. %s — loop (%s)", number[idx], flowBlockTitle(nd), capNote)
		}
		fmt.Fprintf(&b, "\n%s\n", heading)
		switch nd.Type {
		case FlowNodeStart:
			b.WriteString("Begin here.\n")
		case FlowNodeEnd:
			b.WriteString("Flow complete.\n")
		case FlowNodeStep:
			if nd.Body != "" {
				fmt.Fprintf(&b, "%s\n", nd.Body)
			}
		case FlowNodeCondition:
			if nd.Criteria != "" {
				fmt.Fprintf(&b, "Criteria: %s\n", nd.Criteria)
			}
			labels := make([]string, 0, len(nd.Branches))
			for _, br := range nd.Branches {
				labels = append(labels, br.Label)
			}
			fmt.Fprintf(&b, "Declared branches: %s\n", strings.Join(labels, ", "))
			fmt.Fprintf(&b, "Verdict line (exactly one, nothing else):\n")
			first := ""
			if len(labels) > 0 {
				first = labels[0]
			}
			fmt.Fprintf(&b, "{\"verdict\":%q,\"reason\":\"<one short sentence>\"}\n", first)
			for _, br := range nd.Branches {
				line := fmt.Sprintf("- %s → ", br.Label)
				found := false
				for _, e := range edgesFrom(nd.ID) {
					if e.Branch == br.Label {
						if to, ok := byID[e.To]; ok {
							line += target(to)
						} else {
							line += fmt.Sprintf("(unknown node %q)", e.To)
						}
						found = true
						break
					}
				}
				if !found {
					line += "(no target — the flow ends here)"
				}
				b.WriteString(line + "\n")
			}
			for _, e := range edgesFrom(nd.ID) {
				if e.Branch != "" {
					continue // rendered above, per branch
				}
				if to, ok := byID[e.To]; ok {
					fmt.Fprintf(&b, "- (no branch label) → %s\n", target(to))
				}
			}
			fmt.Fprintf(&b, "Failure target: %s — an unparseable or off-label verdict follows the first branch.\n", first)
		case FlowNodeLoop:
			if nd.Body != "" {
				fmt.Fprintf(&b, "Each pass: %s\n", nd.Body)
			}
			if nd.Criteria != "" {
				fmt.Fprintf(&b, "Stop when: %s\n", nd.Criteria)
			}
			b.WriteString("Verdict line (exactly one per pass, nothing else):\n")
			b.WriteString("{\"verdict\":\"continue\",\"reason\":\"<one short sentence>\"}\n")
			b.WriteString("Branches: continue / stop.\n")
			b.WriteString("Failure target: stop — a confused judge can never spin the loop forever, and the cap ends it regardless.\n")
			b.WriteString("When the loop ends (stop verdict, or the cap is reached):\n")
			for _, e := range edgesFrom(nd.ID) {
				if to, ok := byID[e.To]; ok {
					fmt.Fprintf(&b, "- → %s\n", target(to))
				} else {
					fmt.Fprintf(&b, "- → (unknown node %q)\n", e.To)
				}
			}
		}
	}
	return b.String(), nil
}

// flowsCompileTo compiles a flow and writes it to the USER workflows catalog
// (<name>.md), returning the compiled markdown and the path. The seed rule
// (workflows_cli.go's lede): the shipped tree is never written — a same-named
// seed is shadowed by identity in the user catalog, exactly like every other
// user entry.
func flowsCompileTo(f *Flow, name string) (string, string, error) {
	text, err := flowsCompileText(f)
	if err != nil {
		return "", "", err
	}
	dir := os.Getenv("AGENTY_WORKFLOWS_DIR")
	if dir == "" {
		confDir := os.Getenv("AGENTY_CONFIG_DIR")
		if confDir == "" {
			if home := os.Getenv("HOME"); home != "" {
				confDir = filepath.Join(home, ".config", "agenty")
			}
		}
		if confDir != "" {
			dir = filepath.Join(confDir, "workflows")
		}
	}
	if dir == "" {
		return "", "", fmt.Errorf("no user workflows directory configured — cannot write the compiled workflow")
	}
	path := filepath.Join(dir, name+".md")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return "", "", fmt.Errorf("write compiled workflow %s: %w", path, err)
	}
	return text, path, nil
}

// ---------------------------------------------------------------------------
// The verdict protocol — parser and reference walker
// ---------------------------------------------------------------------------

// FlowVerdict is one parsed verdict line.
type FlowVerdict struct {
	Verdict string
	Reason  string
}

// VerdictOutcome is how a verdict line resolves against a block's declared
// label set. The two failure modes share one consequence (the declared
// failure target) but stay distinct in the trace — a harness reading a
// transcript wants to know whether the judge went quiet or went off-book.
type VerdictOutcome int

const (
	VerdictAccepted    VerdictOutcome = iota // parsed, label declared
	VerdictUnparseable                       // not one strict JSON object with verdict+reason
	VerdictOffLabel                          // parsed, but the label is not declared
)

// loopVerdictLabels is the loop's fixed label set (the design's loop
// inspector: "Branches: continue / stop. The failure target is stop").
var loopVerdictLabels = []string{"continue", "stop"}

// ParseVerdictLine parses exactly one verdict line: strict JSON, an object
// with exactly the keys "verdict" and "reason", both strings, and nothing
// else around it (surrounding whitespace on the line is tolerated — a
// transcript line carries it; content after the object is not). The outcome
// separates accepted / unparseable / off-label; the caller decides what each
// means (a condition follows its first branch, a loop follows "stop").
func ParseVerdictLine(line string, labels []string) (FlowVerdict, VerdictOutcome) {
	trimmed := strings.TrimSpace(line)
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var m map[string]json.RawMessage
	if err := dec.Decode(&m); err != nil {
		return FlowVerdict{}, VerdictUnparseable
	}
	if len(m) != 2 {
		return FlowVerdict{}, VerdictUnparseable
	}
	rawV, okV := m["verdict"]
	rawR, okR := m["reason"]
	if !okV || !okR {
		return FlowVerdict{}, VerdictUnparseable
	}
	var v, r string
	if err := json.Unmarshal(rawV, &v); err != nil {
		return FlowVerdict{}, VerdictUnparseable
	}
	if err := json.Unmarshal(rawR, &r); err != nil {
		return FlowVerdict{}, VerdictUnparseable
	}
	// Nothing may follow the object on the line.
	if _, err := dec.Token(); err != io.EOF {
		return FlowVerdict{}, VerdictUnparseable
	}
	for _, l := range labels {
		if l == v {
			return FlowVerdict{Verdict: v, Reason: r}, VerdictAccepted
		}
	}
	return FlowVerdict{Verdict: v, Reason: r}, VerdictOffLabel
}

// FlowTrace is what the reference walker observed: the event lines in order
// and the passes each loop ran (by node id).
type FlowTrace struct {
	Events     []string
	LoopPasses map[string]int
}

// SimulateFlow walks a flow with an injected verdict source and returns the
// trace — the reference implementation of the verdict protocol (plan §3.3):
// what the compiled prompt instructs the session to do, done deterministically.
// verdict is asked for the raw verdict line at every condition evaluation
// (pass 0) and every loop pass (pass 1..cap). The walk enforces the loop cap,
// so termination is deterministic even when the source never emits a stop
// verdict; a condition whose chosen branch has no edge simply ends the flow
// there. Dangling edges and a missing start are errors — the walk refuses to
// guess. This is a test harness and a reference for later tooling; the
// running machinery never executes it (the protocol is prompt-level).
func SimulateFlow(f *Flow, verdict func(nodeID string, pass int) string) (*FlowTrace, error) {
	trace := &FlowTrace{LoopPasses: map[string]int{}}
	byID := make(map[string]int, len(f.Nodes))
	for i, nd := range f.Nodes {
		if _, ok := byID[nd.ID]; !ok {
			byID[nd.ID] = i
		}
	}
	startIdx := -1
	for i, nd := range f.Nodes {
		if nd.Type == FlowNodeStart {
			startIdx = i
			break
		}
	}
	if startIdx == -1 {
		return nil, fmt.Errorf("flow %q has no start node", f.Name)
	}

	const stepGuard = 10000
	steps := 0
	visited := map[int]bool{}

	edgesFrom := func(id string) []FlowEdge {
		var out []FlowEdge
		for _, e := range f.Edges {
			if e.From == id {
				out = append(out, e)
			}
		}
		return out
	}

	var visit func(idx int) error
	visit = func(idx int) error {
		steps++
		if steps > stepGuard {
			return fmt.Errorf("simulation exceeded %d steps — the flow is not deterministic; validate it first", stepGuard)
		}
		if visited[idx] {
			return nil
		}
		visited[idx] = true
		nd := f.Nodes[idx]
		switch nd.Type {
		case FlowNodeStart:
			trace.Events = append(trace.Events, fmt.Sprintf("start %s", nd.ID))
		case FlowNodeEnd:
			trace.Events = append(trace.Events, fmt.Sprintf("end %s", nd.ID))
		case FlowNodeStep:
			trace.Events = append(trace.Events, fmt.Sprintf("step %s: %s", nd.ID, flowBlockTitle(nd)))
		case FlowNodeCondition:
			line := verdict(nd.ID, 0)
			v, out := ParseVerdictLine(line, branchLabels(nd))
			label := flowFailureLabel(nd)
			switch out {
			case VerdictAccepted:
				label = v.Verdict
				trace.Events = append(trace.Events, fmt.Sprintf("condition %s: verdict %s — %s", nd.ID, label, v.Reason))
			case VerdictOffLabel:
				trace.Events = append(trace.Events, fmt.Sprintf("condition %s: off-label verdict %q → failure target %s", nd.ID, v.Verdict, label))
			default:
				trace.Events = append(trace.Events, fmt.Sprintf("condition %s: unparseable verdict → failure target %s", nd.ID, label))
			}
			targetIdx := -1
			for _, e := range edgesFrom(nd.ID) {
				if e.Branch == label {
					if to, ok := byID[e.To]; ok {
						targetIdx = to
					}
					break
				}
			}
			if targetIdx == -1 {
				trace.Events = append(trace.Events, fmt.Sprintf("condition %s: %s → (no target — the flow ends here)", nd.ID, label))
				return nil
			}
			trace.Events = append(trace.Events, fmt.Sprintf("condition %s: %s → %s", nd.ID, label, f.Nodes[targetIdx].ID))
			return visit(targetIdx)
		case FlowNodeLoop:
			cap := nd.MaxIterations
			if cap <= 0 {
				cap = 1
			}
			stopped := false
			for pass := 1; pass <= cap; pass++ {
				trace.LoopPasses[nd.ID]++
				line := verdict(nd.ID, pass)
				v, out := ParseVerdictLine(line, loopVerdictLabels)
				if out != VerdictAccepted {
					why := "unparseable verdict"
					if out == VerdictOffLabel {
						why = fmt.Sprintf("off-label verdict %q", v.Verdict)
					}
					trace.Events = append(trace.Events, fmt.Sprintf("loop %s: pass %d — %s → failure target stop", nd.ID, pass, why))
					stopped = true
					break
				}
				if v.Verdict == "stop" {
					trace.Events = append(trace.Events, fmt.Sprintf("loop %s: pass %d — stop (%s)", nd.ID, pass, v.Reason))
					stopped = true
					break
				}
				trace.Events = append(trace.Events, fmt.Sprintf("loop %s: pass %d — continue (%s)", nd.ID, pass, v.Reason))
			}
			if !stopped {
				trace.Events = append(trace.Events, fmt.Sprintf("loop %s: cap reached after %d passes", nd.ID, cap))
			}
			// The loop's outgoing edges are its exits.
			for _, e := range edgesFrom(nd.ID) {
				to, ok := byID[e.To]
				if !ok {
					return fmt.Errorf("edge from %q to unknown node %q", nd.ID, e.To)
				}
				if !visited[to] {
					if err := visit(to); err != nil {
						return err
					}
				}
			}
			return nil
		}
		// Steps and start follow their outgoing edges in declaration order.
		for _, e := range edgesFrom(nd.ID) {
			to, ok := byID[e.To]
			if !ok {
				return fmt.Errorf("edge from %q to unknown node %q", nd.ID, e.To)
			}
			if err := visit(to); err != nil {
				return err
			}
		}
		return nil
	}

	if err := visit(startIdx); err != nil {
		return nil, err
	}
	return trace, nil
}

// branchLabels collects a condition node's declared labels, in order.
func branchLabels(nd FlowNode) []string {
	labels := make([]string, 0, len(nd.Branches))
	for _, br := range nd.Branches {
		labels = append(labels, br.Label)
	}
	return labels
}
