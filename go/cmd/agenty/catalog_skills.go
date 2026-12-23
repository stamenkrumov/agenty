package main

// LOCA-149 — the skills & workflows catalog engine
// (docs/PLAN-skills-catalog.md §2–3.1, story LOCA-148).
//
// Two catalogs of markdown files — the portable unit of the framework's
// behavior:
//
//   - Workflows: a session kind. A plain-text prompt base body plus a named
//     list of attached skills; a workflow may `extends:` another workflow,
//     inheriting its base and attachment list.
//   - Skills: a reusable behavior unit — one self-contained rule set per
//     file (e.g. "board workflow", "git flow"). Skills attach to workflows;
//     a skill may `extends:` another skill.
//
// Composition is plain text: Compose(workflow) resolves to one string — the
// base chain (outermost ancestor first) followed by each attached skill's
// resolved body, in attachment order, joined with a blank line — and that
// string is what the agent receives. Nothing is hardcoded into the spawn
// machinery: the watcher integration that writes the composed text to the
// prompt file is LOCA-152, the CLI (`agenty skills` / `agenty workflows`)
// is LOCA-153.
//
// Lookup follows the catalog.go / adapters.go precedent — user catalog first,
// shipped seeds second (override by identity):
//
//  1. $AGENTY_WORKFLOWS_DIR / $AGENTY_SKILLS_DIR   explicit user-dir
//     overrides (tests, dev layouts — mirrors $AGENTY_TOOL_CATALOG)
//  2. $AGENTY_CONFIG_DIR (or ~/.config/agenty)/{workflows,skills}
//     the user catalog
//  3. <exe>/../share/agenty/{workflows,skills}      shipped seeds
//     (deployed tree, copy mode)
//  4. <exe>/../templates/{workflows,skills}         shipped seeds
//     (repo dev layout: go/agenty → repo/templates)
//
// A same-named user entry overrides the shipped one; `extends:` lets a user
// entry build on the shipped one instead of replacing it. User files are
// never overwritten by an upgrade (the install side is LOCA-151).
//
// Engine contract (PLAN §2 "Resolution rules"):
//
//  1. extends: chains resolve parent-first; a cycle is an error.
//  2. An entry without skills: inherits the parent's attachment list; a
//     declared list replaces it (documented, deliberate — simplest semantics).
//  3. A missing extends/skill reference — or an unknown `tools:` declaration
//     (LOCA-166: every declared reference must be a known category or
//     adapter tool id; catalog ids are refused, the browse-only contract) —
//     is an error at compose time.
//  4. Composition joins resolved bodies with a blank line, in order: base
//     chain (outermost ancestor first) → attached skills in order. Empty
//     sections contribute nothing (a `single` workflow with no body and no
//     skills composes to the empty string).
//  5. Fail-safe (watcher side, LOCA-152): a compose error never spawns an
//     empty prompt — the caller falls back to the legacy prompt file /
//     builtin and logs a warning.
//
// The engine is pure: no tmux, no network, no process state — it reads only
// the catalog directories, so it is unit-testable in isolation
// (catalog_skills_test.go) and pinned by the "skills catalog engine" section
// of tests/smoke.sh. Composition is deterministic: every list is ordered, no
// map iteration feeds the output, so the same catalog always composes the
// same bytes.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The two catalog kinds. References are kind-scoped: a workflow extends
// workflows and attaches skills; a skill extends skills and may attach
// further skills (the format is uniform, so the engine treats both kinds
// the same way).
const (
	skillKindWorkflow = "workflow"
	skillKindSkill    = "skill"
)

// Which catalog supplied an entry — the CLI list / web UI source badge.
const (
	skillSourceUser    = "user"
	skillSourceShipped = "shipped"
)

// skillDoc is one parsed catalog entry (workflows/ and skills/ share the
// file format).
type skillDoc struct {
	Name        string   // entry name = filename stem; frontmatter `name:` is descriptive
	Extends     string   // optional parent (same catalog); "" = none
	Description string   // one-line summary for list views
	Skills      []string // attachment order = render order
	Tools       []string // declared tool categories / adapter ids (LOCA-166)
	Body        string   // plain-text prompt body (frontmatter stripped, edges trimmed)
	Path        string   // the file the entry was loaded from
	Source      string   // skillSourceUser or skillSourceShipped
}

// skillCatalog is the catalog lookup engine (workflows + skills, plus the
// worker-type registry — LOCA-214). Build it with newSkillCatalog (explicit
// dirs — tests) or skillsCatalogFromEnv (the deployed layout — CLI, watcher).
type skillCatalog struct {
	userWorkflows string // "" = no user workflows dir configured
	userSkills    string // "" = no user skills dir configured
	seedWorkflows string // "" = no shipped workflow seeds at these paths
	seedSkills    string // "" = no shipped skill seeds at these paths
	// workers is the worker-type registry (LOCA-214, workers.go): nil when
	// the catalog was built without worker dirs (the pre-214 test shape) —
	// the registry queries then error, never default silently.
	workers *workerCatalog
	// Injection seams (LOCA-167, O2 of story LOCA-164): toolResolver
	// resolves a declared tool category to (tool, mcp-server, ok) for the
	// strict pointer injection; warn carries the warning channel. Both nil
	// = production behaviour — a lazy resolver built from the effective
	// config (tools.json / adapters tree / the agent's registration file)
	// and warnings on stderr. Tests set both explicitly to stay hermetic.
	toolResolver func(category string) (tool, server string, ok bool)
	warn         func(message string)
}

func newSkillCatalog(userWorkflows, userSkills, seedWorkflows, seedSkills string) *skillCatalog {
	return &skillCatalog{
		userWorkflows: userWorkflows,
		userSkills:    userSkills,
		seedWorkflows: seedWorkflows,
		seedSkills:    seedSkills,
	}
}

// newSkillCatalogWithWorkers builds the catalog WITH the worker-type registry
// (LOCA-214): the worker dirs feed workerCatalog, resolved per the same
// lookup precedent (user first, shipped seeds second). The 4-arg
// newSkillCatalog stays the no-registry shape (workers nil).
func newSkillCatalogWithWorkers(userWorkflows, userSkills, seedWorkflows, seedSkills, userWorkers, seedWorkers string) *skillCatalog {
	c := newSkillCatalog(userWorkflows, userSkills, seedWorkflows, seedSkills)
	c.workers = newWorkerCatalog(userWorkers, seedWorkers)
	return c
}

// ---------------------------------------------------------------------------
// File format — markdown with an optional YAML-ish frontmatter block
// ---------------------------------------------------------------------------

// skillsParseDoc parses one catalog file. The format is markdown with an
// optional frontmatter block delimited by lines that are exactly "---":
// `key: value` pairs (an inline comment — "#" at the start of the value or
// preceded by whitespace — is stripped), `skills:` and `tools:` (LOCA-166)
// as block lists ("- item" lines), and the plain-text body after the
// closing delimiter (the whole file when there is no frontmatter). Unknown
// frontmatter keys are an error: the format is framework-owned, and a
// silently dropped key (e.g. "skill:" for "skills:") would compose the wrong
// prompt without anyone noticing.
func skillsParseDoc(path, source string) (*skillDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	doc := &skillDoc{
		Name:   strings.TrimSuffix(filepath.Base(path), ".md"),
		Path:   path,
		Source: source,
	}
	rest := lines
	if len(lines) > 0 && strings.TrimRight(lines[0], "\r") == "---" {
		end := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimRight(lines[i], "\r") == "---" {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, fmt.Errorf("%s: unterminated frontmatter (opening '---' with no closing one)", path)
		}
		if err := skillsParseFrontmatter(path, lines[1:end], doc); err != nil {
			return nil, err
		}
		rest = lines[end+1:]
	}
	doc.Body = strings.TrimSpace(strings.Join(rest, "\n"))
	return doc, nil
}

// skillsParseFrontmatter fills doc from the lines between the delimiters.
func skillsParseFrontmatter(path string, lines []string, doc *skillDoc) error {
	listKey := "" // the key a "- item" line accumulates into ("" = none open)
	for _, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue // blank lines inside frontmatter are ignored
		}
		if strings.HasPrefix(trimmed, "-") {
			if listKey == "" {
				return fmt.Errorf("%s: list item '%s' outside any list key (only 'skills:' or 'tools:' takes a list)", path, trimmed)
			}
			item := strings.TrimSpace(skillsStripComment(strings.TrimSpace(trimmed[1:])))
			if item == "" {
				return fmt.Errorf("%s: empty list item under '%s:'", path, listKey)
			}
			switch listKey {
			case "skills":
				doc.Skills = append(doc.Skills, item)
			case "tools":
				doc.Tools = append(doc.Tools, item)
			}
			continue
		}
		idx := strings.Index(trimmed, ":")
		if idx < 0 {
			return fmt.Errorf("%s: frontmatter line is not 'key: value': %q", path, trimmed)
		}
		key := strings.TrimSpace(trimmed[:idx])
		value := strings.TrimSpace(skillsStripComment(strings.TrimSpace(trimmed[idx+1:])))
		listKey = ""
		switch key {
		case "name":
			// Descriptive only — the entry name is the filename stem (lookup
			// and `extends:`/`skills:` references use it).
		case "extends":
			doc.Extends = value
		case "description":
			doc.Description = value
		case "skills":
			if value != "" {
				return fmt.Errorf("%s: 'skills:' takes a block list ('- item' lines), not an inline value", path)
			}
			listKey = "skills"
		case "tools":
			if value != "" {
				return fmt.Errorf("%s: 'tools:' takes a block list ('- item' lines), not an inline value", path)
			}
			listKey = "tools"
		default:
			return fmt.Errorf("%s: unknown frontmatter key '%s' (known: name, extends, description, skills, tools)", path, key)
		}
	}
	return nil
}

// skillsStripComment removes a YAML-ish inline comment: a "#" at the start
// of the value or preceded by whitespace starts a comment to end of line.
func skillsStripComment(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return s
}

// ---------------------------------------------------------------------------
// Tool-reference vocabulary — the `tools:` declarations (LOCA-166)
// ---------------------------------------------------------------------------

// skillsEffectiveCategories returns the category → ordered-ids map the tool
// system resolves against: tools.json's `categories` when the file is
// present and valid, else the shipped defaults (the same fallback
// toolsRenderPrompt uses — a missing file is the feature-inactive state, a
// malformed one falls back to the defaults).
func skillsEffectiveCategories(confDir string) map[string][]string {
	cats := toolsDefaultCategories()
	raw, err := os.ReadFile(filepath.Join(confDir, "tools.json"))
	if err != nil {
		return cats
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil {
		return cats
	}
	catsRaw, has := top["categories"]
	if !has {
		return cats
	}
	if parsed, ok := toolsParseCategories(catsRaw); ok {
		cats = parsed
	}
	return cats
}

// skillsToolVocab is the reference vocabulary for `tools:` declarations:
// the known category names and the known adapter tool ids. Catalog ids are
// deliberately NOT part of it — the browsing catalog never feeds resolution
// (docs/TOOL-CATALOG.md's one contract), so a catalog-only id is an unknown
// reference.
type skillsToolVocab struct {
	cats map[string]bool
	ids  map[string]bool
}

// skillsLoadToolVocab builds the vocabulary from the effective configuration:
// categories via skillsEffectiveCategories (tools.json, else the shipped
// defaults), ids via the adapters registry (toolsServerRegistry — the adapters
// tree, else the shipped fallback when the tree is unreachable).
func skillsLoadToolVocab() skillsToolVocab {
	v := skillsToolVocab{cats: map[string]bool{}, ids: map[string]bool{}}
	for name := range skillsEffectiveCategories(toolsConfDir()) {
		v.cats[name] = true
	}
	for id := range toolsServerRegistry() {
		v.ids[id] = true
	}
	return v
}

// known reports whether ref is a usable `tools:` reference.
func (v skillsToolVocab) known(ref string) bool {
	return v.cats[ref] || v.ids[ref]
}

// skillsCheckToolRefs returns the first unknown `tools:` reference of doc,
// or "" when every declaration resolves — the missing-reference rule
// (compose rule 3) extended to tool references.
func skillsCheckToolRefs(vocab skillsToolVocab, doc *skillDoc) string {
	for _, tool := range doc.Tools {
		if !vocab.known(tool) {
			return tool
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Strict tool pointer injection (LOCA-167, O2 of story LOCA-164,
// docs/PLAN-skills-tools-alignment.md §3.2)
// ---------------------------------------------------------------------------

// skillsPointers is the per-compose injection context, threaded through the
// section walk (skillsAppend and the panel's mirror share one instance per
// walk): resolve decides availability, seen dedupes categories across the
// WHOLE composed text (first declaration wins), warn carries the warning
// channel.
type skillsPointers struct {
	resolve func(category string) (tool, server string, ok bool)
	cats    map[string]bool // known categories — a direct tool-id declaration injects nothing
	seen    map[string]bool
	warn    func(message string)
}

// skillsPointerLine renders one resolved pointer line — the exact text shape
// pinned by TestSkillsCatalogStrictPointers (deterministic: the declaration
// order feeds it, never a map iteration).
func skillsPointerLine(category, tool, server, kind, name string) string {
	return fmt.Sprintf("- category %q -> tool %q -> MCP server %q (declared by %s %q)",
		category, tool, server, kind, name)
}

// anchor returns the pointer block for one entry's declarations: the lines
// for the categories this entry FIRST declared that resolve to an available
// tool, or "" when nothing anchors. Placement (plan §3.2): the caller
// appends the block at the end of the entry's own section, so a workflow's
// own declarations land after the base body, before the first skill section.
//
// A category the entry's section text already carries as a
// {{TOOLS.<category>}} placeholder (block or inline) is marked handled and
// skipped — no double pointer; this is what lets the shipped seeds adopt the
// metadata at zero byte cost. An unresolved OPTIONAL category is omitted
// silently (mirrors the render contract); a known-but-unavailable REQUIRED
// category warns once — never an error, the spawn refusal gate owns that
// failure and the fail-safe chain stays intact.
func (p *skillsPointers) anchor(doc *skillDoc, kind, name string) string {
	var lines []string
	for _, ref := range doc.Tools {
		if !p.cats[ref] {
			continue // a direct tool-id declaration injects nothing — §3.2 covers categories; ids stay validation-only (O1)
		}
		if p.seen[ref] {
			continue // cross-entry dedupe: the first declaration anchors the only pointer
		}
		p.seen[ref] = true
		if strings.Contains(doc.Body, "{{TOOLS."+ref+"}}") {
			continue // the section already carries the placeholder — no double pointer
		}
		tool, server, ok := p.resolve(ref)
		if !ok {
			if ref == toolsRequiredCategory {
				p.warn(fmt.Sprintf("%s %q declares tool category %q but no tool is available — pointer omitted; the spawn refusal gate owns the failure",
					kind, name, ref))
			}
			continue // optional → silent; required → warned, never an error
		}
		lines = append(lines, skillsPointerLine(ref, tool, server, kind, name))
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

// skillsDefaultWarn is the production warning channel: one line on stderr
// (the watcher's stderr rides watch.log, the CLI shows it in the terminal,
// the panel's rides the server log). The composed bytes never carry it —
// what is reviewed is what is received.
func skillsDefaultWarn(message string) {
	fmt.Fprintf(os.Stderr, "agenty: warning: %s\n", message)
}

// skillsEnvToolResolver builds the production category resolver LAZILY: the
// effective categories (tools.json, else the shipped defaults — the same
// fallback toolsRenderPrompt uses), the adapters registry and the MCP
// servers registered in the agent's registration file are read on the FIRST
// category declaration, so a compose without declarations never touches the
// agent's file (the seed tests and the silent legacy mode stay untouched).
// The resolution verdict mirrors toolsScan's: the first tool whose server
// is registered wins; availability is the file check, never a launch.
func skillsEnvToolResolver() func(string) (string, string, bool) {
	var (
		cats    map[string][]string
		reg     map[string]string
		servers map[string]bool
		loaded  bool
	)
	return func(category string) (string, string, bool) {
		if !loaded {
			cats = skillsEffectiveCategories(toolsConfDir())
			reg = toolsServerRegistry()
			servers = toolsServers(agentMcpServersFile(currentAgent()))
			loaded = true
		}
		ids, ok := cats[category]
		if !ok {
			return "", "", false
		}
		for _, id := range ids {
			if server, known := reg[id]; known && servers[server] {
				return id, server, true
			}
		}
		return "", "", false
	}
}

// skillsPointers builds the per-compose injection context: the resolver
// from the catalog's seam or the lazy production one, the known categories
// from the vocabulary, the warning channel from the catalog's seam or
// stderr.
func (c *skillCatalog) skillsPointers(vocab skillsToolVocab) *skillsPointers {
	resolve := c.toolResolver
	if resolve == nil {
		resolve = skillsEnvToolResolver()
	}
	warn := c.warn
	if warn == nil {
		warn = skillsDefaultWarn
	}
	return &skillsPointers{resolve: resolve, cats: vocab.cats, seen: map[string]bool{}, warn: warn}
}

// ---------------------------------------------------------------------------
// Lookup — user catalog first, shipped seeds second
// ---------------------------------------------------------------------------

// skillsDirs returns the (user, shipped) directories of one catalog kind.
func (c *skillCatalog) skillsDirs(kind string) (string, string) {
	switch kind {
	case skillKindWorkflow:
		return c.userWorkflows, c.seedWorkflows
	case skillKindSkill:
		return c.userSkills, c.seedSkills
	}
	return "", ""
}

// skillsResolve loads one entry by name — user catalog first, shipped seeds
// second (override by identity). The name is the filename stem: <dir>/<name>.md.
func (c *skillCatalog) skillsResolve(kind, name string) (*skillDoc, error) {
	userDir, seedDir := c.skillsDirs(kind)
	for _, cand := range []struct {
		dir    string
		source string
	}{{userDir, skillSourceUser}, {seedDir, skillSourceShipped}} {
		if cand.dir == "" {
			continue
		}
		path := filepath.Join(cand.dir, name+".md")
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			return skillsParseDoc(path, cand.source)
		}
	}
	userDir, seedDir = c.skillsDirs(kind)
	var looked []string
	for _, dir := range []string{userDir, seedDir} {
		if dir != "" {
			looked = append(looked, filepath.Join(dir, name+".md"))
		}
	}
	hint := "no catalog directories configured"
	if len(looked) > 0 {
		hint = "looked in: " + strings.Join(looked, ", ")
	}
	return nil, fmt.Errorf("%s '%s' not found (%s)", kind, name, hint)
}

// ---------------------------------------------------------------------------
// Composition
// ---------------------------------------------------------------------------

// Compose resolves a workflow to the single plain-text prompt the agent
// receives: base chain bodies (outermost ancestor first) followed by each
// attached skill's resolved body, in attachment order, joined with a blank
// line. Empty sections contribute nothing, so a workflow with no body and no
// attachments composes to the empty string. Any unresolved reference, cycle
// or parse error is returned as an error — the caller (watcher, LOCA-152)
// must fall back to the legacy prompt, never spawn with an empty prompt.
func (c *skillCatalog) Compose(name string) (string, error) {
	vocab := skillsLoadToolVocab()
	ptrs := c.skillsPointers(vocab)
	var sections []string
	if err := c.skillsAppend(skillKindWorkflow, name, &sections, nil, vocab, ptrs); err != nil {
		return "", err
	}
	return strings.Join(sections, "\n\n"), nil
}

// skillsAppend appends the resolved text of one entry to sections: its
// extends chain (ancestor bodies first), then its effective attached
// skills' resolved text in order. stack is the resolution path (kind/name
// pairs) for cycle detection; it is copied per level, so sibling attachments
// never see each other — only true cycles on one path do. ptrs is the
// per-compose pointer-injection context (LOCA-167) — one instance shared by
// the whole walk, so the cross-entry category dedupe spans every section.
func (c *skillCatalog) skillsAppend(kind, name string, sections *[]string, stack []string, vocab skillsToolVocab, ptrs *skillsPointers) error {
	key := kind + "/" + name
	for _, s := range stack {
		if s == key {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, stack...), key), " -> "))
		}
	}
	doc, err := c.skillsResolve(kind, name)
	if err != nil {
		return err
	}
	// Tool references (LOCA-166): every declaration must resolve — an
	// unknown reference is a compose error, exactly like a missing
	// extends/skill reference (rule 3, extended).
	if bad := skillsCheckToolRefs(vocab, doc); bad != "" {
		return fmt.Errorf("%s: unknown tool reference '%s' (not a known category or tool id)", key, bad)
	}
	stack = append(append([]string{}, stack...), key)

	// 1) the extends chain, resolved parent-first (rule 1: parent-first;
	//    a cycle is an error).
	chain := []*skillDoc{doc}
	chainKeys := []string{key}
	cur := doc
	for cur.Extends != "" {
		pk := kind + "/" + cur.Extends
		onChain := false
		for _, ck := range chainKeys {
			if ck == pk {
				onChain = true
				break
			}
		}
		if onChain {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, chainKeys...), pk), " -> "))
		}
		parent, err := c.skillsResolve(kind, cur.Extends)
		if err != nil {
			return fmt.Errorf("%s: extends '%s': %w", key, cur.Extends, err)
		}
		// The parent's body composes into this entry, so its declarations
		// are checked too (LOCA-166).
		if bad := skillsCheckToolRefs(vocab, parent); bad != "" {
			return fmt.Errorf("%s: extends '%s': unknown tool reference '%s' (not a known category or tool id)",
				key, cur.Extends, bad)
		}
		chain = append(chain, parent)
		chainKeys = append(chainKeys, pk)
		cur = parent
	}

	// 2) base bodies: outermost ancestor first (rule 4). Empty bodies are
	//    skipped — a section with nothing to say contributes nothing. Each
	//    entry's declared tool categories anchor at the end of its own
	//    section (LOCA-167): the workflow leaf's declarations land after
	//    the whole base body, before the first skill section (plan §3.2).
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Body != "" {
			*sections = append(*sections, chain[i].Body)
		}
		if block := ptrs.anchor(chain[i], kind, chain[i].Name); block != "" {
			*sections = append(*sections, block)
		}
	}

	// 3) effective attachments: the first declared list walking child →
	//    parent (rule 2: no skills: inherits the parent's list; a declared
	//    list replaces it).
	var attachments []string
	for _, d := range chain {
		if len(d.Skills) > 0 {
			attachments = d.Skills
			break
		}
	}
	for _, sk := range attachments {
		if err := c.skillsAppend(skillKindSkill, sk, sections, stack, vocab, ptrs); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Declared tool sets — the engine face for spawn alignment (LOCA-168,
// docs/PLAN-skills-tools-alignment.md §3.3)
// ---------------------------------------------------------------------------

// declaredToolRef is one `tools:` declaration found in a workflow's
// resolution tree: the declared reference (a category name or an adapter
// tool id) and the entry that declared it.
type declaredToolRef struct {
	Ref  string
	Kind string // skillKindWorkflow / skillKindSkill
	Name string
}

// DeclaredTools returns the workflow's declared tool set — every `tools:`
// reference of the workflow, its extends ancestors and each attached skill's
// tree (LOCA-168, plan §3.3: the engine exposes the workflow's declared tool
// set next to Compose; Compose itself keeps its contract). The walk mirrors
// skillsAppend's resolution order — the extends chain outermost-ancestor
// first, then the effective attachments in order, each attached skill's own
// tree parent-first — so the result is deterministic. Declarations are
// deduped per (ref, kind, name): a skill reached through two paths, or an
// entry declaring the same reference twice, contributes once. Cycles and
// missing references are errors exactly like Compose's — the spawn merge
// degrades on them (silent skip; the compose side owns the fault reporting),
// never fails.
func (c *skillCatalog) DeclaredTools(name string) ([]declaredToolRef, error) {
	var out []declaredToolRef
	seen := map[string]bool{}
	if err := c.skillsDeclaredWalk(skillKindWorkflow, name, nil, &out, seen); err != nil {
		return nil, err
	}
	return out, nil
}

// skillsDeclaredWalk is the declaration-collecting mirror of skillsAppend:
// same resolution order, same cycle detection, no body/section work.
func (c *skillCatalog) skillsDeclaredWalk(kind, name string, stack []string, out *[]declaredToolRef, seen map[string]bool) error {
	key := kind + "/" + name
	for _, s := range stack {
		if s == key {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, stack...), key), " -> "))
		}
	}
	doc, err := c.skillsResolve(kind, name)
	if err != nil {
		return err
	}
	stack = append(append([]string{}, stack...), key)

	// 1) the extends chain, resolved parent-first (rule 1) — declarations in
	//    composition order: outermost ancestor first (mirrors skillsAppend
	//    step 2's reversed chain walk).
	chain := []*skillDoc{doc}
	chainKeys := []string{key}
	cur := doc
	for cur.Extends != "" {
		pk := kind + "/" + cur.Extends
		onChain := false
		for _, ck := range chainKeys {
			if ck == pk {
				onChain = true
				break
			}
		}
		if onChain {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, chainKeys...), pk), " -> "))
		}
		parent, err := c.skillsResolve(kind, cur.Extends)
		if err != nil {
			return fmt.Errorf("%s: extends '%s': %w", key, cur.Extends, err)
		}
		chain = append(chain, parent)
		chainKeys = append(chainKeys, pk)
		cur = parent
	}
	add := func(d *skillDoc) {
		for _, ref := range d.Tools {
			dedupe := ref + "\x00" + kind + "\x00" + d.Name
			if seen[dedupe] {
				continue
			}
			seen[dedupe] = true
			*out = append(*out, declaredToolRef{Ref: ref, Kind: kind, Name: d.Name})
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		add(chain[i])
	}

	// 2) effective attachments (rule 2: the first declared list walking
	//    child → parent) — each skill's own tree, in order.
	var attachments []string
	for _, d := range chain {
		if len(d.Skills) > 0 {
			attachments = d.Skills
			break
		}
	}
	for _, sk := range attachments {
		if err := c.skillsDeclaredWalk(skillKindSkill, sk, stack, out, seen); err != nil {
			return err
		}
	}
	return nil
}

// skillsDeclaredBy maps each declared reference to the catalog entries that
// declare it — one fragment per entry (`skill "name"` / `workflow "name"`) in
// deterministic order (workflows first, then skills; names sorted). This is
// the alignment contract made visible from the tools side (plan §3.3:
// `agenty tools check` annotates each resolved tool with the workflows /
// skills that declare it). Direct declarations only — a workflow that
// attaches a declaring skill does not itself declare. A machine with no
// catalog deployed gets the empty map: today's bytes exactly (the parity
// harnesses' silent-legacy invariant).
func skillsDeclaredBy() map[string][]string {
	out := map[string][]string{}
	cat := skillsCatalogFromEnv()
	if !catalogDeployed(cat) {
		return out
	}
	for _, kind := range []string{skillKindWorkflow, skillKindSkill} {
		var problems []string
		entries := cat.skillsListEntries(kind, &problems)
		for _, name := range skillsSortedNames(entries) {
			frag := kind + " \"" + name + "\""
			for _, ref := range entries[name].Tools {
				out[ref] = append(out[ref], frag)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Validate — the CLI / web UI consistency check (LOCA-153/154 consume this)
// ---------------------------------------------------------------------------

// Validate scans every entry in both catalogs and returns human-readable
// problems; an empty slice means the catalogs are consistent. It reports
// parse errors, missing extends/skill references, unknown `tools:`
// references (LOCA-166) and extends cycles, each naming the offending file. Attachment cycles (skill A attaches B, B
// attaches A) are reported too — Compose() catches them at resolve time, but
// a validate run should surface them before a spawn does. Problems are
// sorted by text so the output is deterministic.
func (c *skillCatalog) Validate() []string {
	var problems []string
	wfs := c.skillsListEntries(skillKindWorkflow, &problems)
	sks := c.skillsListEntries(skillKindSkill, &problems)
	vocab := skillsLoadToolVocab()

	for _, kind := range []string{skillKindWorkflow, skillKindSkill} {
		union := sks
		if kind == skillKindWorkflow {
			union = wfs
		}
		for _, name := range skillsSortedNames(union) {
			doc := union[name]
			// extends reference + chain cycle
			if doc.Extends != "" {
				if _, ok := union[doc.Extends]; !ok {
					problems = append(problems, fmt.Sprintf("%s: %s '%s' not found", doc.Path, kind, doc.Extends))
					continue
				}
				seen := map[string]bool{}
				cur := doc
				for cur != nil {
					if seen[cur.Name] {
						problems = append(problems, fmt.Sprintf("%s: %s extends cycle involving '%s'", doc.Path, kind, cur.Name))
						break
					}
					seen[cur.Name] = true
					if cur.Extends == "" {
						cur = nil
						break
					}
					cur = union[cur.Extends]
				}
			}
			// skill attachments resolve in the skills catalog (both kinds may
			// attach skills — the format is uniform)
			for _, sk := range doc.Skills {
				if _, ok := sks[sk]; !ok {
					problems = append(problems, fmt.Sprintf("%s: skill '%s' not found", doc.Path, sk))
				}
			}
			// tool references (LOCA-166): every declared reference must be a
			// known category or adapter tool id — a catalog id is refused
			// (the browse-only contract), anything else is unknown.
			for _, tool := range doc.Tools {
				if !vocab.known(tool) {
					problems = append(problems, fmt.Sprintf("%s: unknown tool reference '%s' (not a known category or tool id)", doc.Path, tool))
				}
			}
		}
	}

	// Worker types (LOCA-214): every binding's workflow must exist in the
	// workflow union — the missing-reference rule applied to the third
	// family (a nil registry is a no-op: the pre-214 catalog shape).
	c.workers.validateWorkerRefs(&problems, wfs)

	// Attachment cycles: DFS over the skills→skills graph (a workflow can
	// never be attached, so cycles live entirely inside the skills catalog).
	state := map[string]int{} // 0 white (unvisited), 1 gray (on path), 2 black (done)
	var dfs func(name string, path []string)
	dfs = func(name string, path []string) {
		state[name] = 1
		doc := sks[name]
		for _, sk := range doc.Skills {
			if _, ok := sks[sk]; !ok {
				continue // missing reference already reported above
			}
			switch state[sk] {
			case 1:
				problems = append(problems, fmt.Sprintf("%s: skill attachment cycle: %s", doc.Path,
					strings.Join(append(append([]string{}, path...), name, sk), " -> ")))
			case 0:
				dfs(sk, append(append([]string{}, path...), name))
			}
		}
		state[name] = 2
	}
	for _, name := range skillsSortedNames(sks) {
		if state[name] == 0 {
			dfs(name, nil)
		}
	}

	sort.Strings(problems)
	return problems
}

// ---------------------------------------------------------------------------
// Worker-type queries — the registry face for the spawn machinery (LOCA-214)
// ---------------------------------------------------------------------------

// WorkerWorkflow answers the registry query the spawn machinery makes: for
// a worker type and a spawn mode, which workflow defines the session? An
// absent registry (a catalog built without worker dirs) is an ERROR, never a
// silent default — the caller (resolveCatalogPromptFile) warns and falls
// back to the builtin, so a half-deployed catalog is a visible fault.
func (c *skillCatalog) WorkerWorkflow(workerType, mode string) (string, error) {
	if c.workers == nil {
		return "", fmt.Errorf("worker-type registry not configured (catalog built without worker dirs)")
	}
	return c.workers.WorkflowFor(workerType, mode)
}

// WorkerWorkflows returns the worker type's linked workflows in declaration
// order (deduped) — the union face the declared-server merge walks
// (mergeDeclaredServersForSpawn, wrapper.go).
func (c *skillCatalog) WorkerWorkflows(workerType string) ([]string, error) {
	if c.workers == nil {
		return nil, fmt.Errorf("worker-type registry not configured (catalog built without worker dirs)")
	}
	return c.workers.Workflows(workerType)
}

// skillsListEntries returns the parsed entries of one catalog kind keyed by
// name, user entries overriding shipped ones (override by identity). Parse
// failures are collected into problems (naming the file) instead of aborting
// the whole scan — validate reports everything wrong in one pass.
func (c *skillCatalog) skillsListEntries(kind string, problems *[]string) map[string]*skillDoc {
	userDir, seedDir := c.skillsDirs(kind)
	out := map[string]*skillDoc{}
	// shipped first, user overrides (later writes win)
	for _, cand := range []struct {
		dir    string
		source string
	}{{seedDir, skillSourceShipped}, {userDir, skillSourceUser}} {
		if cand.dir == "" {
			continue
		}
		ents, err := os.ReadDir(cand.dir)
		if err != nil {
			continue // missing/unreadable dir = empty catalog (legitimate state)
		}
		for _, ent := range ents {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			path := filepath.Join(cand.dir, ent.Name())
			doc, err := skillsParseDoc(path, cand.source)
			if err != nil {
				*problems = append(*problems, err.Error())
				continue
			}
			out[doc.Name] = doc
		}
	}
	return out
}

func skillsSortedNames(m map[string]*skillDoc) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ---------------------------------------------------------------------------
// Environment resolution — the deployed layout (CLI, watcher)
// ---------------------------------------------------------------------------

// skillsCatalogFromEnv resolves the four catalog directories per the file
// header's lookup order. Missing directories are legitimate (an install that
// hasn't seeded them yet) — the engine treats them as empty.
func skillsCatalogFromEnv() *skillCatalog {
	confDir := os.Getenv("HOME")
	if confDir != "" {
		confDir = filepath.Join(confDir, ".config", "agenty")
	}
	if v := os.Getenv("AGENTY_CONFIG_DIR"); v != "" {
		confDir = v
	}
	userW, userS := "", ""
	if v := os.Getenv("AGENTY_WORKFLOWS_DIR"); v != "" {
		userW = v
	} else if confDir != "" {
		userW = filepath.Join(confDir, "workflows")
	}
	if v := os.Getenv("AGENTY_SKILLS_DIR"); v != "" {
		userS = v
	} else if confDir != "" {
		userS = filepath.Join(confDir, "skills")
	}
	seedW, seedS := skillsSeedDirs()
	// LOCA-214: the worker-type registry rides the same env resolution —
	// $AGENTY_WORKERS_DIR (or confDir/workers) for the user catalog, the
	// share tree then the repo dev layout for the seeds (workerUserDir /
	// workerSeedDir in workers.go).
	return newSkillCatalogWithWorkers(userW, userS, seedW, seedS,
		workerUserDir(confDir), workerSeedDir())
}

// skillsSeedDirs resolves the shipped seed directories: the deployed share
// tree first (copy mode), the repo dev layout second (go/agenty →
// repo/templates — the same two-step shape as toolsAdaptersDir).
func skillsSeedDirs() (string, string) {
	exe, err := os.Executable()
	if err != nil {
		return "", ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	return skillsFirstExistingDir(
			filepath.Join(base, "..", "share", "agenty", "workflows"),
			filepath.Join(base, "..", "templates", "workflows"),
		), skillsFirstExistingDir(
			filepath.Join(base, "..", "share", "agenty", "skills"),
			filepath.Join(base, "..", "templates", "skills"),
		)
}

func skillsFirstExistingDir(cands ...string) string {
	for _, cand := range cands {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
	}
	return ""
}
