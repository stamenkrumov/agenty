package main

// LOCA-192 — the observability & catalog-read MCP tools (story LOCA-189,
// docs/PLAN-mcp-server.md §3.1): agenty_status, skills_list, skills_show,
// workflows_list, workflows_show, workflows_compose.
//
// Every tool rides a core that already exists — the CLI faces are thin
// doors into the same rooms (plan §2): agenty_status runs the watcher's
// read-only pass (the exact data sources of `agenty watch --status`: state
// files, session markers, pause markers, daemon liveness via the lock the
// daemon itself flocks), and the catalog tools call the engine functions
// the skills/workflows CLI faces call (skillsListEntries, skillsResolve,
// Compose). No new behaviour is invented here.
//
// Results are structured JSON (the server renders them as compact JSON text
// content — an agent consumes data, never formatted stdout). Failures come
// back through the registry's error contract (mcp_server.go): a readable
// tool-result error for unknown names and unusable state, never a protocol
// error, never a stack trace, never a crash.

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf8"
)

// registerObservabilityTools adds the LOCA-192 tools to a registry. The
// entries are static (unique names, handlers and schemas present), so a
// fault here is a startup bug — the registry surfaces it as an error, and
// the CLI dies readably on one (mcp_cli.go).
func registerObservabilityTools(r *mcpToolRegistry) error {
	tools := []mcpTool{
		{
			Name:        "agenty_status",
			Description: "Read-only snapshot of this machine: whether the watcher daemon is running, per-project sessions and last decisions, and the watcher state paths. Takes no arguments.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: mcpAgentyStatus(),
		},
		{
			Name:        "skills_list",
			Description: "Every skill in the catalog (shipped seeds and user skills), each with its name, origin and one-line description. Takes no arguments.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: mcpSkillsList(skillsCatalogFromEnv()),
		},
		{
			Name:        "skills_show",
			Description: "One skill by name: the parsed entry's fields (origin, extends, attached skills, declared tools, description, file path) and its full markdown body, as the catalog engine sees it.",
			InputSchema: mcpNameArgSchema("the skill's name (the catalog filename stem)"),
			Handler:     mcpSkillsShow(skillsCatalogFromEnv()),
		},
		{
			Name:        "workflows_list",
			Description: "Every workflow in the catalog (shipped seeds and user workflows), each with its name, origin, description and attached skills. Takes no arguments.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: mcpWorkflowsList(skillsCatalogFromEnv()),
		},
		{
			Name:        "workflows_show",
			Description: "One workflow by name: the parsed entry's fields (origin, extends, attached skills, declared tools, description, file path) and its full markdown body, as the catalog engine sees it.",
			InputSchema: mcpNameArgSchema("the workflow's name (the catalog filename stem)"),
			Handler:     mcpWorkflowsShow(skillsCatalogFromEnv()),
		},
		{
			Name:        "workflows_compose",
			Description: "The assembled prompt a spawn of the named workflow would receive — the catalog engine's compose output (base chain plus attached skills), exactly what the watcher's compose path produces.",
			InputSchema: mcpNameArgSchema("the workflow's name (the catalog filename stem)"),
			Handler:     mcpWorkflowsCompose(skillsCatalogFromEnv()),
		},
	}
	for _, t := range tools {
		if err := r.register(t); err != nil {
			return err
		}
	}
	return nil
}

// mcpNameArgSchema is the input schema of the name-taking tools.
func mcpNameArgSchema(desc string) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string", "description": desc},
		},
		"required": []any{"name"},
	}
}

// mcpArgName pulls the required "name" argument out of a decoded call; a
// missing or non-string name is a tool error (readable, never a protocol
// error).
func mcpArgName(args map[string]any) (string, error) {
	s, _ := args["name"].(string)
	if s == "" {
		return "", fmt.Errorf(`arguments require a non-empty "name" string`)
	}
	return s, nil
}

// ---------------------------------------------------------------------------
// agenty_status — the read-only watcher snapshot
// ---------------------------------------------------------------------------

// mcpAgentyStatus returns the agenty_status handler: the structured face of
// `agenty watch --status`. It runs the SAME read-only pass (onePass under
// the status branch's quiet/dry/simState config, after the same state-dir
// mkdir and engine resolution) and serializes what printStatus renders —
// the decision table's data, not its formatting. State is read from the
// watcher's files and the daemon's lock; nothing is shelled out to the
// daemon and nothing is written beyond what --status itself writes (the
// sanctioned ensureState create).
func mcpAgentyStatus() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		cfg := loadCfg()
		// watch.sh main() line 2339 parity: the state dir exists before the
		// pass (ensureState — the one sanctioned state write of the
		// read-only view — lives inside it).
		if err := os.MkdirAll(cfg.WatchStateDir, 0o755); err != nil {
			return nil, fmt.Errorf("cannot create watcher state dir %s: %w", cfg.WatchStateDir, err)
		}
		w := newWatcher(cfg)
		// The --status branch's config, verbatim (watchMain): quiet (no log
		// appends), dry (decisions computed, acted on nothing), simState 0
		// (no state writes beyond ensureState).
		w.quiet = 1
		w.dry = 1
		w.simState = 0
		w.resolveEngine()
		w.onePass()

		// The row shape mirrors printStatus's loop: the same projects, in
		// the same order, with the same per-project facts. The priority
		// stays the raw value (printStatus's top-priority "$" marker is
		// decoration for the terminal).
		projects := []map[string]any{}
		for _, line := range w.ordered {
			p := line.proj
			st, ok := w.dState[p]
			if !ok {
				continue
			}
			pr := w.scanPrio[p]
			if pr == "" {
				pr = "?"
			}
			projects = append(projects, map[string]any{
				"project":     p,
				"name":        filepath.Base(p),
				"priority":    pr,
				"state":       st,
				"paused":      st == "PAUSED",
				"session":     w.dSess[p],
				"handoff":     w.dHandoff[p],
				"next_action": w.dNext[p],
			})
		}
		mode := cfg.NewSessionMode
		if mode == "" {
			mode = "interactive"
		}
		return map[string]any{
			"generated_at": time.Now().Format(time.RFC3339),
			"daemon": map[string]any{
				"running":   mcpDaemonRunning(cfg.LockFile),
				"lock_file": cfg.LockFile,
			},
			"watcher": map[string]any{
				"dry_run":          cfg.DryRun,
				"state_dir":        cfg.WatchStateDir,
				"log_file":         cfg.LogFile,
				"scan_dirs":        cfg.ScanDirs,
				"board_map":        cfg.BoardMap,
				"engine_url":       w.engine.url,
				"session_cap":      w.sessCap,
				"new_session_mode": mode,
			},
			"projects": projects,
		}, nil
	}
}

// mcpDaemonRunning probes daemon liveness the way the daemon holds it:
// runDaemon flocks the lock file for its lifetime, so a non-blocking
// exclusive flock that FAILS means a daemon is alive; one that succeeds —
// or a lock file that does not exist — means nothing holds it. The probe
// never creates or truncates the file (os.OpenFile without O_CREATE on a
// missing path is the honest "no daemon has run here" read), and it holds
// no lock after returning.
func mcpDaemonRunning(lockPath string) bool {
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true // held — the daemon (or an orphaned holder) is alive
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// ---------------------------------------------------------------------------
// skills / workflows reads over the catalog engine
// ---------------------------------------------------------------------------

// The catalog handlers take the engine as a parameter — production wires
// skillsCatalogFromEnv() (the deployed layout, the same resolution the CLI
// faces use); the tests pass newSkillCatalog() over t.TempDir() fixtures,
// the engine's own test seam.

// mcpSkillsList returns the skills_list handler: every skill with name,
// origin (shipped seed vs user) and one-line description, sorted by name.
// Parse failures ride along as "problems" — the list states what it could
// not read instead of hiding it.
func mcpSkillsList(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		problems := []string{}
		entries := cat.skillsListEntries(skillKindSkill, &problems)
		names := skillsSortedNames(entries)
		skills := make([]map[string]any, 0, len(names))
		for _, n := range names {
			d := entries[n]
			skills = append(skills, map[string]any{
				"name":        d.Name,
				"origin":      d.Source,
				"description": d.Description,
			})
		}
		return map[string]any{"skills": skills, "problems": problems}, nil
	}
}

// mcpSkillsShow returns the skills_show handler: one skill's full parsed
// entry — the same facts the `agenty skills show` face renders, as data.
func mcpSkillsShow(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		doc, err := cat.skillsResolve(skillKindSkill, name)
		if err != nil {
			return nil, err // "skill '<name>' not found (looked in: …)" — readable
		}
		return mcpSkillDocView(doc), nil
	}
}

// mcpWorkflowsList returns the workflows_list handler: every workflow with
// name, origin, description and its attached skills, sorted by name.
func mcpWorkflowsList(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		problems := []string{}
		entries := cat.skillsListEntries(skillKindWorkflow, &problems)
		names := skillsSortedNames(entries)
		wfs := make([]map[string]any, 0, len(names))
		for _, n := range names {
			d := entries[n]
			wfs = append(wfs, map[string]any{
				"name":        d.Name,
				"origin":      d.Source,
				"description": d.Description,
				"skills":      mcpStringSlice(d.Skills),
			})
		}
		return map[string]any{"workflows": wfs, "problems": problems}, nil
	}
}

// mcpWorkflowsShow returns the workflows_show handler: one workflow's full
// parsed entry, as data.
func mcpWorkflowsShow(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		doc, err := cat.skillsResolve(skillKindWorkflow, name)
		if err != nil {
			return nil, err // "workflow '<name>' not found (looked in: …)" — readable
		}
		return mcpSkillDocView(doc), nil
	}
}

// mcpWorkflowsCompose returns the workflows_compose handler: the assembled
// prompt a spawn would get for a named workflow — cat.Compose's output, the
// exact bytes the watcher's compose path writes to the spawn's prompt file
// (catalog_prompt.go). An unknown workflow is a readable tool error.
func mcpWorkflowsCompose(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		text, err := cat.Compose(name)
		if err != nil {
			return nil, err
		}
		// The origin badge the CLI's compose face prints (workflows_cli.go):
		// resolve for the source only — Compose already resolved the entry.
		origin := ""
		if doc, derr := cat.skillsResolve(skillKindWorkflow, name); derr == nil {
			origin = doc.Source
		}
		return map[string]any{
			"workflow": name,
			"origin":   origin,
			"prompt":   text,
			"chars":    utf8.RuneCountInString(text),
		}, nil
	}
}

// mcpSkillDocView is the structured show shape both kinds share: the
// parsed entry's fields plus the full markdown body (the engine's view —
// frontmatter parsed into fields, body verbatim).
func mcpSkillDocView(doc *skillDoc) map[string]any {
	return map[string]any{
		"name":        doc.Name,
		"origin":      doc.Source,
		"extends":     doc.Extends,
		"skills":      mcpStringSlice(doc.Skills),
		"tools":       mcpStringSlice(doc.Tools),
		"description": doc.Description,
		"path":        doc.Path,
		"body":        doc.Body,
	}
}

// mcpStringSlice normalizes a nil list to an empty one — the JSON shape of
// an entry with nothing declared is [] rather than null (data consumers
// iterate without a null check).
func mcpStringSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
