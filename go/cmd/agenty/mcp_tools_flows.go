package main

// LOCA-193 — the flow-authoring MCP tools (story LOCA-189,
// docs/PLAN-mcp-server.md §3.2): flows_list, flows_show, flows_save,
// flows_delete, flows_compile, flows_export, workflows_new.
//
// The authoring half of the v1 tool surface — the worker's face of the
// story: a session that hits a task needing a specific repeatable sub-flow
// can create it (project scope), compile it and land it as a catalog
// workflow, so the next spawn composes it like any other entry. Every tool
// rides a core that already exists (plan §2): the builder core (scopes,
// CRUD, compiler, validator), the export bundles (LOCA-183) and the catalog
// engine (the user workflows dir). No new behaviour is invented here.
//
// The compile/land split is deliberate: the CLI's single `flows compile`
// verb renders AND writes, while the MCP face separates the two steps —
// flows_compile renders the markdown (writes nothing), workflows_new lands
// it — because the worker's throw-away loop wants to see the compiled
// prompt before it becomes a catalog entry. Same core functions behind both
// doors (flowsCompileText for the render, the catalog write for the land).
//
// Results are structured JSON; failures come back through the registry's
// error contract (mcp_server.go): the validator's findings ride in the
// tool error as code+path+reason lines, never a panic, never a stack trace.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// registerFlowAuthoringTools adds the LOCA-193 tools to a registry. The
// entries are static (unique names, handlers and schemas present), so a
// fault here is a startup bug — the registry surfaces it as an error, and
// the CLI dies readably on one (mcp_cli.go).
func registerFlowAuthoringTools(r *mcpToolRegistry) error {
	tools := []mcpTool{
		{
			Name:        "flows_list",
			Description: "Every flow in both scopes (project and global), each with its name, origin marker (scope), block count, description and path — or its parse error. Also names the two scope directories. Takes no arguments.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: mcpFlowsList(),
		},
		{
			Name:        "flows_show",
			Description: "One flow by name: its scope, path, block and edge counts, the full graph JSON and the schema validator's findings (an empty list when the graph is valid).",
			InputSchema: mcpNameArgSchema("the flow's name (the filename stem, without the .json suffix)"),
			Handler:     mcpFlowsShow(),
		},
		{
			Name:        "flows_save",
			Description: "Create or update a flow graph in one scope (upsert by name; the default scope is project). The graph is the agenty.flow/v1 document (schema, nodes, edges). An invalid graph comes back as a tool error carrying the validator's path+reason findings and nothing is written. The graph's own name field is set to the save name — the filename stem is the flow's identity.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":  map[string]any{"type": "string", "description": "the flow's name (the filename stem, without the .json suffix)"},
					"scope": map[string]any{"type": "string", "enum": []string{FlowScopeProject, FlowScopeGlobal}, "description": "where the flow lives (default project)"},
					"graph": map[string]any{"type": "object", "description": "the flow graph document: schema \"agenty.flow/v1\", nodes and edges"},
				},
				"required": []any{"name", "graph"},
			},
			Handler: mcpFlowsSave(),
		},
		{
			Name:        "flows_delete",
			Description: "Delete one flow. Without a scope the project scope is searched first (the same resolution show uses); with a scope the flow must be there. Flows are user territory — there are no shipped flow seeds.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":  map[string]any{"type": "string", "description": "the flow's name (the filename stem, without the .json suffix)"},
					"scope": map[string]any{"type": "string", "enum": []string{FlowScopeProject, FlowScopeGlobal}, "description": "delete from this scope (default: project first, then global)"},
				},
				"required": []any{"name"},
			},
			Handler: mcpFlowsDelete(),
		},
		{
			Name:        "flows_compile",
			Description: "Compile one saved flow to workflow markdown — frontmatter, the blocks in walk order with their bodies, and the verdict-protocol section for every condition and loop. Writes nothing (workflows_new is the landing step). A flow with validator findings comes back as a tool error carrying them; a clean compile carries valid=true.",
			InputSchema: mcpNameArgSchema("the flow's name (the filename stem, without the .json suffix)"),
			Handler:     mcpFlowsCompile(),
		},
		{
			Name:        "flows_export",
			Description: "One flow as the portable agenty.export/v1 bundle JSON (the graph inline) — the same bundle `agenty flows export` writes. Takes the flow's name.",
			InputSchema: mcpNameArgSchema("the flow's name (the filename stem, without the .json suffix)"),
			Handler:     mcpFlowsExport(),
		},
		{
			Name:        "workflows_new",
			Description: "Land compiled (or hand-written) workflow markdown in the user catalog — the last step of the throw-away flow loop. A user entry of the same name is never overwritten (the error says delete first or choose another name); a same-named shipped seed is shadowed by identity, the seed itself stays read-only. The write is undone if the markdown does not parse as a catalog entry.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":     map[string]any{"type": "string", "description": "the workflow's name (the catalog filename stem, without the .md suffix)"},
					"markdown": map[string]any{"type": "string", "description": "the workflow's markdown — compiled (flows_compile) or hand-written"},
				},
				"required": []any{"name", "markdown"},
			},
			Handler: mcpWorkflowsNew(skillsCatalogFromEnv()),
		},
	}
	for _, t := range tools {
		if err := r.register(t); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// flows_list / flows_show — the read side
// ---------------------------------------------------------------------------

// mcpFlowsList returns the flows_list handler: every flow of both scopes
// with its origin marker, or its parse error — the list states what it
// could not read instead of hiding it (the catalog list's rule).
func mcpFlowsList() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		flows := make([]map[string]any, 0)
		for _, e := range flowsList() {
			row := map[string]any{
				"name":  e.Name,
				"scope": e.Scope,
				"path":  e.Path,
			}
			if e.Err != "" {
				row["parse_error"] = e.Err
			} else {
				byType := map[string]int{}
				for _, nd := range e.Flow.Nodes {
					byType[nd.Type]++
				}
				row["blocks"] = len(e.Flow.Nodes)
				row["by_type"] = byType
				row["description"] = e.Flow.Description
			}
			flows = append(flows, row)
		}
		// The scope dirs ride along: an empty list then reads as "no
		// flows", with the dirs it also reads as "where I looked".
		dirs := map[string]any{}
		for _, sc := range flowsScopes() {
			dirs[sc.Scope] = sc.Dir
		}
		return map[string]any{"flows": flows, "dirs": dirs}, nil
	}
}

// mcpFlowsShow returns the flows_show handler: one flow's identity, the
// full graph JSON and the validator's findings — an empty list (never
// null) on a valid graph.
func mcpFlowsShow() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		e, err := flowsResolve(name)
		if err != nil {
			return nil, err // "flow '<name>' not found (looked in: …)" — readable
		}
		if e.Err != "" {
			return nil, fmt.Errorf("%s does not parse: %s", e.Path, e.Err)
		}
		findings := e.Flow.Validate()
		if findings == nil {
			findings = []FlowFinding{}
		}
		return map[string]any{
			"name":        e.Name,
			"scope":       e.Scope,
			"path":        e.Path,
			"description": e.Flow.Description,
			"blocks":      len(e.Flow.Nodes),
			"edges":       len(e.Flow.Edges),
			"graph":       e.Flow,
			"findings":    findings,
		}, nil
	}
}

// ---------------------------------------------------------------------------
// flows_save — create or update; findings block the write
// ---------------------------------------------------------------------------

// mcpFlowsSave returns the flows_save handler: validate first, write
// second — an invalid graph comes back as a tool error carrying the
// validator's findings and NOTHING is written (the acceptance criterion).
// The write is the builder core's own (the tolerant, byte-stable Save),
// and the graph's name field follows the save name: the file stem is the
// flow's identity, exactly as an import sets it.
func mcpFlowsSave() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		if err := flowsCheckName(name); err != nil {
			return nil, err
		}
		scope, _ := args["scope"].(string)
		if scope == "" {
			scope = FlowScopeProject
		}
		if scope != FlowScopeProject && scope != FlowScopeGlobal {
			return nil, fmt.Errorf("unknown scope %q (want %q or %q)", scope, FlowScopeProject, FlowScopeGlobal)
		}
		f, err := mcpParseGraphArg(args["graph"])
		if err != nil {
			return nil, err
		}
		if findings := f.Validate(); len(findings) > 0 {
			return nil, mcpFindingsError(name, findings)
		}
		f.Name = name // the file stem is the identity (the import rule)
		dir, err := flowsScopeDir(scope)
		if err != nil {
			return nil, err
		}
		if dir == "" {
			return nil, fmt.Errorf("no %s flows directory configured — nothing to write to", scope)
		}
		path := filepath.Join(dir, name+".json")
		created := !isRegularFile(path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := f.Save(path); err != nil {
			return nil, err
		}
		return map[string]any{"saved": true, "name": name, "scope": scope, "path": path, "created": created}, nil
	}
}

// mcpParseGraphArg decodes the graph argument — a JSON object (the natural
// MCP shape) or its JSON text — into a parsed flow. Anything else, or a
// document that is not a v1 flow, is a tool error naming what was expected
// (ParseFlow's own message carries the schema expectation).
func mcpParseGraphArg(v any) (*Flow, error) {
	var raw []byte
	switch g := v.(type) {
	case map[string]any:
		b, err := json.Marshal(g)
		if err != nil {
			return nil, fmt.Errorf("graph argument: %v", err)
		}
		raw = b
	case string:
		raw = []byte(g)
	default:
		return nil, fmt.Errorf(`arguments require a "graph" — the flow document as an object (schema %q, nodes, edges)`, FlowSchemaV1)
	}
	return ParseFlow(raw)
}

// mcpFindingsError renders the validator's findings as one readable tool
// error: every problem with its code, path and reason.
func mcpFindingsError(name string, findings []FlowFinding) error {
	parts := make([]string, 0, len(findings))
	for _, fs := range findings {
		parts = append(parts, fmt.Sprintf("[%s] %s: %s", fs.Code, fs.Path, fs.Reason))
	}
	return fmt.Errorf("flow %q has %d problem(s): %s", name, len(findings), strings.Join(parts, "; "))
}

// ---------------------------------------------------------------------------
// flows_delete — user copies (flows have no seeds)
// ---------------------------------------------------------------------------

// mcpFlowsDelete returns the flows_delete handler over the builder core's
// own delete: an explicit scope must hold the flow, "" resolves
// project-first. Flows live in user territory only — there is no shipped
// flow seed to protect (the seed rule bites at compile time, and the
// compile path never writes the seed tree).
func mcpFlowsDelete() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		scope, _ := args["scope"].(string)
		if scope != "" && scope != FlowScopeProject && scope != FlowScopeGlobal {
			return nil, fmt.Errorf("unknown scope %q (want %q or %q)", scope, FlowScopeProject, FlowScopeGlobal)
		}
		report, err := flowsDelete(name, scope)
		if err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "report": report}, nil
	}
}

// ---------------------------------------------------------------------------
// flows_compile — graph → markdown, findings are the error
// ---------------------------------------------------------------------------

// mcpFlowsCompile returns the flows_compile handler: resolve the saved
// flow and render it — the same compiler the CLI face runs (validation
// first: a flow with findings does not compile, the findings are the
// error). It writes NOTHING; workflows_new is the landing step, so the
// worker sees the compiled prompt before it becomes a catalog entry.
func mcpFlowsCompile() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		e, err := flowsResolve(name)
		if err != nil {
			return nil, err
		}
		if e.Err != "" {
			return nil, fmt.Errorf("%s does not parse: %s", e.Path, e.Err)
		}
		text, err := flowsCompileText(e.Flow)
		if err != nil {
			return nil, err // "flow %q has N problem(s): …" — findings are the error
		}
		return map[string]any{
			"name":     e.Name,
			"scope":    e.Scope,
			"path":     e.Path,
			"markdown": text,
			"chars":    utf8.RuneCountInString(text),
			"valid":    true, // a flow with findings never reaches here
		}, nil
	}
}

// ---------------------------------------------------------------------------
// flows_export — the portable bundle as the tool result
// ---------------------------------------------------------------------------

// mcpFlowsExport returns the flows_export handler: the agenty.export/v1
// bundle JSON as the result (the graph inline) — the exact bytes the CLI's
// export face prints, so a bundle copied out of a tool result imports
// unchanged. Returned as raw JSON: the bundle's field order is its face,
// and re-encoding through a map would sort it away.
func mcpFlowsExport() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		bundle, err := flowsExportBundle(name)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(bundle), nil
	}
}

// ---------------------------------------------------------------------------
// workflows_new — landing in the user catalog
// ---------------------------------------------------------------------------

// mcpWorkflowsNew returns the workflows_new handler over a catalog engine:
// land compiled (or hand-written) workflow markdown in the USER workflows
// catalog — the last step of the worker's throw-away loop. The collision
// rules ride the catalog's own: a user entry of the same name is NEVER
// overwritten (the error says delete first or choose another name — the
// new-verb's rule), while a same-named shipped seed is shadowed by
// identity, the compile path's rule (builder_core.go's lede) — the seed
// stays read-only. The write is undone if the markdown does not parse
// back as a catalog entry (the import path's rule — never leave a broken
// entry behind). The name is the file stem; the frontmatter's own name is
// descriptive (the engine's rule), so a hand-written mismatch cannot break
// resolution.
func mcpWorkflowsNew(cat *skillCatalog) func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		name, err := mcpArgName(args)
		if err != nil {
			return nil, err
		}
		if err := skillsCheckName(name); err != nil {
			return nil, err
		}
		markdown, _ := args["markdown"].(string)
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf(`arguments require a non-empty "markdown" string — the workflow's compiled or hand-written markdown`)
		}
		userDir, _ := cat.skillsDirs(skillKindWorkflow)
		if userDir == "" {
			return nil, fmt.Errorf("no user workflows directory configured — nothing to write to")
		}
		path := filepath.Join(userDir, name+".md")
		if isRegularFile(path) {
			return nil, fmt.Errorf("a user workflow already exists at %s — delete it first (agenty workflows delete %s) or choose another name", path, name)
		}
		if err := os.MkdirAll(userDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(markdown), 0o644); err != nil {
			return nil, fmt.Errorf("write workflow %s: %w", path, err)
		}
		if _, perr := skillsParseDoc(path, skillSourceUser); perr != nil {
			os.Remove(path) // the import path's undo rule — never leave a broken entry
			return nil, fmt.Errorf("the markdown does not parse as a catalog entry (the file was removed): %v", perr)
		}
		return map[string]any{"name": name, "origin": skillSourceUser, "path": path}, nil
	}
}
