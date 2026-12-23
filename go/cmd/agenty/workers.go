package main

// LOCA-214 (O1 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
// the worker-type registry — the catalog's third family.
//
// A **worker type** is a named kind of worker session. It declares one or
// more linked catalog workflows that fully define its behavior — keyed by
// spawn mode where the worker has more than one (pull vs. resume), a
// single `default` otherwise. The spawn machinery resolves a worker's
// workflow through this registry instead of a hardcoded constant: the
// rotation watcher asks the registry *for a `task-rotation` pull spawn,
// which workflow?* → `worker` — the answer the retired
// workflowPromptPull/workflowPromptResume constants used to pin in code.
//
// The registry follows the catalog's lookup precedent exactly (PLAN §Concept
// "Catalog-shaped lookup"): shipped seeds under templates/workers/ (deployed
// to the share tree), a user entry overriding by identity in
// ~/.config/agenty/workers/ (or $AGENTY_WORKERS_DIR), deterministic
// resolution, and the validate contract — every linked workflow must exist,
// a missing reference is a problem naming the offending file.
//
// Agent-orthogonal by construction (PLAN §Design decisions #1): a worker
// type defines WHAT behavior a session follows, never WHICH CLI runs it —
// the agent adapter (agents/<id>/meta.json) stays the separate "how to run"
// layer, and no workflow is bound to an agent.
//
// Spawn-surface scope (LOCA-215, O2 decisions, PLAN §O2 decisions): the
// registry governs the framework's OWN spawn kinds — those whose "which
// workflow" used to be a Go constant. Operator-defined custom watchers are
// NOT registered here: their conf carries the workflow reference directly
// (PROMPT=workflow:<name>), and routing it through the registry would change
// observable behavior — the decision and rationale live at cwPromptBytes in
// watchers.go. Likewise `maintenance` / `single` stay catalog-only extension
// points: a worker type ships WITH its spawn surface (pinned by
// TestSkillsSeedsWorkerTypesShippedSet), never ahead of one.
//
// File format — markdown, frontmatter ONLY (a worker type composes nothing;
// a body is an error, not inert text):
//
//	---
//	display-name: Task-rotation worker
//	workflows:
//	  - pull: worker
//	  - resume: worker-resume
//	---
//
// The entry name is the filename stem (the worker type id), like every
// catalog kind; `name:` is descriptive-only. The format is strict like the
// catalog's: an unknown key, an unknown spawn mode, a duplicate mode, a
// `default` mixed with keyed modes or an empty binding is a parse error —
// a silently dropped key would rebind a spawn without anyone noticing.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The shipped worker types and the spawn-mode vocabulary. `task-rotation`
// is the only worker type a spawn path composes today; its seed links
// pull → worker and resume → worker-resume — exactly the two workflows the
// retired constants named, so the composed bytes are unchanged (the story's
// behavior-preservation invariant).
const (
	workerTypeTaskRotation = "task-rotation"

	workerModePull    = "pull"    // a fresh session (HANDOFF.md absent)
	workerModeResume  = "resume"  // a resumed session (HANDOFF.md present)
	workerModeDefault = "default" // a single-workflow type's answer to any mode
)

// workerBinding is one `workflows:` entry — a spawn mode keyed to the
// workflow that defines the session's behavior for it.
type workerBinding struct {
	Mode     string // pull | resume | default
	Workflow string // catalog workflow name
}

// workerDoc is one parsed worker-type entry (templates/workers/ and the
// user catalog share the file format).
type workerDoc struct {
	Name        string          // entry name = filename stem (the worker type id)
	DisplayName string          // frontmatter `display-name:` — the human-facing label
	Workflows   []workerBinding // declaration order = the binding order
	Path        string          // the file the entry was loaded from
	Source      string          // skillSourceUser or skillSourceShipped
}

// workerCatalog is the worker-type lookup engine: shipped seeds, a user
// entry overriding by identity, deterministic resolution (PLAN §Concept).
// Build it with newWorkerCatalog (explicit dirs — tests) or
// workerCatalogFromEnv (the deployed layout — watcher, CLI).
type workerCatalog struct {
	userDir string // "" = no user workers dir configured
	seedDir string // "" = no shipped worker seeds at these paths
}

func newWorkerCatalog(userDir, seedDir string) *workerCatalog {
	return &workerCatalog{userDir: userDir, seedDir: seedDir}
}

// workerCatalogFromEnv resolves the worker-type dirs per the catalog's
// lookup order: $AGENTY_WORKERS_DIR (or confDir/workers) for the user
// catalog, the deployed share tree then the repo dev layout for the seeds.
// confDir is the effective config dir the caller already resolved (HOME-
// based or $AGENTY_CONFIG_DIR) — the same value skillsCatalogFromEnv feeds
// the workflow/skill user dirs.
func workerCatalogFromEnv(confDir string) *workerCatalog {
	return newWorkerCatalog(workerUserDir(confDir), workerSeedDir())
}

// workerUserDir is the worker-type user dir: $AGENTY_WORKERS_DIR wins,
// else confDir/workers ("" when no config dir is reachable).
func workerUserDir(confDir string) string {
	if v := os.Getenv("AGENTY_WORKERS_DIR"); v != "" {
		return v
	}
	if confDir != "" {
		return filepath.Join(confDir, "workers")
	}
	return ""
}

// workerSeedDir resolves the shipped worker-type seed directory — the same
// exe-relative two-step shape as skillsSeedDirs (deployed share tree first,
// repo dev layout second: go/agenty → repo/templates).
func workerSeedDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	return skillsFirstExistingDir(
		filepath.Join(base, "..", "share", "agenty", "workers"),
		filepath.Join(base, "..", "templates", "workers"),
	)
}

// ---------------------------------------------------------------------------
// File format — markdown with a REQUIRED frontmatter block, body forbidden
// ---------------------------------------------------------------------------

// workerParseDoc parses one worker-type file. The frontmatter is required
// (a worker type without bindings is not a type), the body must be empty
// (the frontmatter fully defines the type — inert text here would be a
// silently dropped prompt), and at least one binding is required.
func workerParseDoc(path, source string) (*workerDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		return nil, fmt.Errorf("%s: worker type entries require a frontmatter block (opening '---')", path)
	}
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
	doc := &workerDoc{
		Name:   strings.TrimSuffix(filepath.Base(path), ".md"),
		Path:   path,
		Source: source,
	}
	if err := workerParseFrontmatter(path, lines[1:end], doc); err != nil {
		return nil, err
	}
	if body := strings.TrimSpace(strings.Join(lines[end+1:], "\n")); body != "" {
		return nil, fmt.Errorf("%s: worker type entries carry no body — the frontmatter fully defines the type", path)
	}
	if len(doc.Workflows) == 0 {
		return nil, fmt.Errorf("%s: worker type declares no workflows (at least one '- mode: workflow' binding required)", path)
	}
	return doc, nil
}

// workerParseFrontmatter fills doc from the lines between the delimiters:
// `key: value` pairs (an inline comment is stripped, like the catalog's)
// and `workflows:` as a block list of `- mode: workflow` items.
func workerParseFrontmatter(path string, lines []string, doc *workerDoc) error {
	inWorkflows := false // the key a "- item" line accumulates into
	seenMode := map[string]bool{}
	for _, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue // blank lines inside frontmatter are ignored
		}
		if strings.HasPrefix(trimmed, "-") {
			if !inWorkflows {
				return fmt.Errorf("%s: list item '%s' outside any list key (only 'workflows:' takes a list)", path, trimmed)
			}
			item := strings.TrimSpace(skillsStripComment(strings.TrimSpace(trimmed[1:])))
			idx := strings.Index(item, ":")
			if idx < 0 {
				return fmt.Errorf("%s: 'workflows:' item is not '- mode: workflow': %q", path, item)
			}
			mode := strings.TrimSpace(item[:idx])
			wf := strings.TrimSpace(skillsStripComment(item[idx+1:]))
			if !workerModeKnown(mode) {
				return fmt.Errorf("%s: unknown spawn mode '%s' (known: pull, resume, default)", path, mode)
			}
			if wf == "" {
				return fmt.Errorf("%s: empty workflow for mode '%s'", path, mode)
			}
			if seenMode[mode] {
				return fmt.Errorf("%s: duplicate spawn mode '%s'", path, mode)
			}
			seenMode[mode] = true
			doc.Workflows = append(doc.Workflows, workerBinding{Mode: mode, Workflow: wf})
			continue
		}
		inWorkflows = false
		idx := strings.Index(trimmed, ":")
		if idx < 0 {
			return fmt.Errorf("%s: frontmatter line is not 'key: value': %q", path, trimmed)
		}
		key := strings.TrimSpace(trimmed[:idx])
		value := strings.TrimSpace(skillsStripComment(strings.TrimSpace(trimmed[idx+1:])))
		switch key {
		case "name":
			// Descriptive only — the entry name is the filename stem (the
			// worker type id; lookups and bindings use it).
		case "display-name":
			doc.DisplayName = value
		case "workflows":
			if value != "" {
				return fmt.Errorf("%s: 'workflows:' takes a block list ('- mode: workflow' lines), not an inline value", path)
			}
			inWorkflows = true
		default:
			return fmt.Errorf("%s: unknown frontmatter key '%s' (known: name, display-name, workflows)", path, key)
		}
	}
	// `default` answers any mode, so it never mixes with keyed modes — a
	// single-workflow type declares default alone (PLAN §Shape).
	if seenMode[workerModeDefault] && len(doc.Workflows) > 1 {
		return fmt.Errorf("%s: 'default' cannot mix with keyed modes (pull/resume) — a single-workflow type declares 'default' alone", path)
	}
	return nil
}

func workerModeKnown(mode string) bool {
	switch mode {
	case workerModePull, workerModeResume, workerModeDefault:
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Lookup + resolution — the catalog's precedent, third family
// ---------------------------------------------------------------------------

// Resolve loads one worker type by id — user catalog first, shipped seeds
// second (override by identity), the same lookup shape as skillsResolve.
// The id is the filename stem: <dir>/<id>.md.
func (w *workerCatalog) Resolve(name string) (*workerDoc, error) {
	for _, cand := range []struct {
		dir    string
		source string
	}{{w.userDir, skillSourceUser}, {w.seedDir, skillSourceShipped}} {
		if cand.dir == "" {
			continue
		}
		path := filepath.Join(cand.dir, name+".md")
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			return workerParseDoc(path, cand.source)
		}
	}
	var looked []string
	for _, dir := range []string{w.userDir, w.seedDir} {
		if dir != "" {
			looked = append(looked, filepath.Join(dir, name+".md"))
		}
	}
	hint := "no worker-type directories configured"
	if len(looked) > 0 {
		hint = "looked in: " + strings.Join(looked, ", ")
	}
	return nil, fmt.Errorf("worker type '%s' not found (%s)", name, hint)
}

// WorkflowFor answers the registry query the spawn machinery makes: for a
// worker type and a spawn mode, which workflow defines the session? An
// exact-mode binding wins; a `default` binding answers any mode (the
// single-workflow shape). No match is an error — the caller falls back to
// the builtin with a warning, never to a guessed workflow.
func (w *workerCatalog) WorkflowFor(name, mode string) (string, error) {
	doc, err := w.Resolve(name)
	if err != nil {
		return "", err
	}
	for _, b := range doc.Workflows {
		if b.Mode == mode {
			return b.Workflow, nil
		}
	}
	for _, b := range doc.Workflows {
		if b.Mode == workerModeDefault {
			return b.Workflow, nil
		}
	}
	var pairs []string
	for _, b := range doc.Workflows {
		pairs = append(pairs, b.Mode+"->"+b.Workflow)
	}
	return "", fmt.Errorf("worker type '%s' has no workflow for mode '%s' (bindings: %s)", name, mode, strings.Join(pairs, ", "))
}

// Workflows returns the worker type's linked workflows in declaration
// order (deduped, first occurrence wins) — the union face the declared-
// server merge walks (wrapper.go, mergeDeclaredServersForSpawn).
func (w *workerCatalog) Workflows(name string) ([]string, error) {
	doc, err := w.Resolve(name)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, b := range doc.Workflows {
		if !seen[b.Workflow] {
			seen[b.Workflow] = true
			out = append(out, b.Workflow)
		}
	}
	return out, nil
}

// listEntries returns the parsed worker types keyed by id — user entries
// overriding shipped ones (override by identity). Parse failures are
// collected into problems instead of aborting the whole scan — the Validate
// contract's shape (skillsListEntries' twin).
func (w *workerCatalog) listEntries(problems *[]string) map[string]*workerDoc {
	out := map[string]*workerDoc{}
	// shipped first, user overrides (later writes win)
	for _, cand := range []struct {
		dir    string
		source string
	}{{w.seedDir, skillSourceShipped}, {w.userDir, skillSourceUser}} {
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
			doc, err := workerParseDoc(path, cand.source)
			if err != nil {
				*problems = append(*problems, err.Error())
				continue
			}
			out[doc.Name] = doc
		}
	}
	return out
}

// validateWorkerRefs checks every binding's workflow against the workflow
// union — the missing-reference rule (compose rule 3) applied to worker
// types: a linked workflow that does not exist is a validate problem naming
// the offending file. A nil catalog is a no-op (registries are optional).
func (w *workerCatalog) validateWorkerRefs(problems *[]string, wfUnion map[string]*skillDoc) {
	if w == nil {
		return
	}
	entries := w.listEntries(problems)
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		doc := entries[name]
		for _, b := range doc.Workflows {
			if _, ok := wfUnion[b.Workflow]; !ok {
				*problems = append(*problems, fmt.Sprintf("%s: workflow '%s' not found", doc.Path, b.Workflow))
			}
		}
	}
}
