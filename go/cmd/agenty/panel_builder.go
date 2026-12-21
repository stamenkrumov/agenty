package main

// LOCA-182 — the web UI's Builder section (docs/PLAN-workflow-builder.md
// §3.7, story LOCA-177; doop canvas ZAHruZdqj0 frame drLBP4nMzr).
//
// The Builder section brings the builder into the operational UI operators
// already sign into: a flows list screen (All / Project / Global filter,
// rows with the block summary, the origin chip and open / export / delete),
// a "New flow" action, and the editor embedded as a screen from the SAME
// assets `agenty builder` serves — webui/builder/ is embedded wholesale, so
// this face mounts the editor document at /builder/, its two assets at the
// paths the document itself references, and the flows API at the routes the
// editor's JS calls unchanged.
//
// The API is the standalone face's contract verbatim (builder_cli.go) —
// same routes, same bodies, same status mapping — behind THIS face's
// sign-in: every route rides requireAuth, the mutations the panel's
// jsonGuard (Content-Type: application/json). PAM sign-in and the session
// model are untouched; the section is additive like every previous web UI
// face. The editor runs in an iframe on the same origin, so its fetches
// carry the session cookie and both faces render the same editor.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// handleBuilderEditor serves the editor document at /builder/ — the raw
// standalone screen, not the framework shell: it is what the section's
// iframe loads, and what makes the same document work on both faces.
func (p *panel) handleBuilderEditor(w http.ResponseWriter, r *http.Request) {
	p.serveAsset(w, "webui/builder/index.html", "text/html; charset=utf-8")
}

// handleBuilderAsset serves one of the editor's two assets. The document
// references them by absolute path (/builder/app.css, /builder/app.js) so
// the same embedded document loads unchanged under either face.
func (p *panel) handleBuilderAsset(fsPath string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctype := "application/javascript; charset=utf-8"
		if strings.HasSuffix(fsPath, ".css") {
			ctype = "text/css; charset=utf-8"
		}
		p.serveAsset(w, fsPath, ctype)
	}
}

// ---------------------------------------------------------------------------
// the flows API — the standalone face's routes over the builder core, behind
// the panel's sign-in. The handler bodies mirror builder_cli.go's; the
// difference is the voice (jsonOut/jsonError) and the auth wrapper.
// ---------------------------------------------------------------------------

// handleBuilderFlowsList answers GET /api/flows: every flow in both scopes,
// project first, with the list summary the section renders (name, origin,
// block counts, description — or the parse error; a broken entry is listed,
// not hidden).
func (p *panel) handleBuilderFlowsList(w http.ResponseWriter, r *http.Request) {
	entries := flowsList()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := map[string]any{"name": e.Name, "scope": e.Scope}
		if e.Err != "" {
			row["error"] = e.Err
			out = append(out, row)
			continue
		}
		counts := map[string]int{}
		for _, nd := range e.Flow.Nodes {
			counts[nd.Type]++
		}
		row["blocks"] = len(e.Flow.Nodes)
		row["kinds"] = counts
		row["description"] = e.Flow.Description
		out = append(out, row)
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "flows": out})
}

// handleBuilderFlowsNew answers POST /api/flows {name, scope?}: the starter
// skeleton (start → end, zero findings) via flowsNew. An existing file in
// the target scope is a 409 (delete first — the core's rule).
func (p *panel) handleBuilderFlowsNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	scope := body.Scope
	if scope == "" {
		scope = FlowScopeProject
	}
	if scope != FlowScopeProject && scope != FlowScopeGlobal {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("invalid scope %q (want %q or %q)", scope, FlowScopeProject, FlowScopeGlobal))
		return
	}
	path, err := flowsNew(body.Name, scope)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			jsonError(w, http.StatusConflict, err.Error())
			return
		}
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonOut(w, http.StatusCreated, map[string]any{
		"ok": true, "name": body.Name, "scope": scope, "path": path,
	})
}

// handleBuilderFlowGet answers GET /api/flows/<name>: one flow in full (the
// graph as the schema marshals it). A file that does not parse is a 400
// naming the path; a missing flow is a 404.
func (p *panel) handleBuilderFlowGet(w http.ResponseWriter, r *http.Request) {
	e, code, _ := p.builderPanelResolve(w, r)
	if code != 0 {
		return
	}
	// LOCA-186: ?bundle=1 answers with the agenty.export/v1 bundle — the
	// file the section's export button downloads and `agenty flows import`
	// accepts. Without the flag the response is the raw document, unchanged
	// (the embedded editor's load path).
	if r.URL.Query().Get("bundle") == "1" {
		bundle, err := flowsBundleForEntry(e)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeFlowBundle(w, bundle)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "name": e.Name, "scope": e.Scope, "path": e.Path, "flow": e.Flow,
	})
}

// handleBuilderFlowExport answers POST /api/flows/<name>/export: the body is
// the flow document — the embedded editor's in-memory state, unsaved edits
// included — and the response is the agenty.export/v1 bundle of that
// document (LOCA-186). The panel's mirror of builder_cli.go's handler: same
// contract, this face's voice.
func (p *panel) handleBuilderFlowExport(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := flowsCheckName(name); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := builderBody(r)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "cannot read the body: "+err.Error())
		return
	}
	f, err := ParseFlow(raw)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid flow document: "+err.Error())
		return
	}
	if f.Name != "" && f.Name != name {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("document name %q does not match the route's %q", f.Name, name))
		return
	}
	bundle, err := exportBundleJSON(exportKindFlow, name, json.RawMessage(raw))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeFlowBundle(w, bundle)
}

// handleBuilderFlowPut answers PUT /api/flows/<name> (?scope=): the body is
// the flow document; it is schema-parsed (ParseFlow), its name must match
// the route's, and it is written to the target scope. Mid-edit states save
// as given — the validator's findings surface through /validate and the
// compile refuses them (the editor's contract).
func (p *panel) handleBuilderFlowPut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if scope == "" {
		scope = FlowScopeProject // the editor's default scope (the CLI's)
	}
	raw, err := builderBody(r)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "cannot read the body: "+err.Error())
		return
	}
	f, err := ParseFlow(raw)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "invalid flow document: "+err.Error())
		return
	}
	if f.Name != "" && f.Name != name {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("document name %q does not match the route's %q", f.Name, name))
		return
	}
	if err := flowsCheckName(name); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir, err := flowsScopeDir(scope)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if dir == "" {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("no %s flows directory configured — nothing to write to", scope))
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f.Name = name
	path := filepath.Join(dir, name+".json")
	if err := f.Save(path); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "name": name, "scope": scope, "path": path, "saved": true,
	})
}

// handleBuilderFlowDelete answers DELETE /api/flows/<name> (?scope=): the
// core's delete — with a scope it must be there, without, project scope
// first.
func (p *panel) handleBuilderFlowDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := flowsCheckName(name); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := builderResolveScoped(name, scope); err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return
	}
	report, err := flowsDelete(name, scope)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "deleted": report})
}

// handleBuilderFlowValidate answers POST /api/flows/<name>/validate: the
// validator's findings — an empty list is clean.
func (p *panel) handleBuilderFlowValidate(w http.ResponseWriter, r *http.Request) {
	e, code, _ := p.builderPanelResolve(w, r)
	if code != 0 {
		return
	}
	findings := e.Flow.Validate()
	if findings == nil {
		findings = []FlowFinding{}
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "findings": findings, "clean": len(findings) == 0,
	})
}

// handleBuilderFlowCompile answers POST /api/flows/<name>/compile: validate
// the graph, write the compiled workflow to the USER workflows catalog and
// return its text and path. A graph with findings is a 400 (the compile's
// own refusal — the core never compiles an invalid graph).
func (p *panel) handleBuilderFlowCompile(w http.ResponseWriter, r *http.Request) {
	e, code, _ := p.builderPanelResolve(w, r)
	if code != 0 {
		return
	}
	text, path, err := flowsCompileTo(e.Flow, e.Name)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "name": e.Name, "text": text, "path": path,
	})
}

// builderPanelResolve is the shared resolve of the name-routed routes: the
// scope param, the name check, the resolve and the parse-error gate — the
// 404/400 mapping in one place (builder_cli.go's resolveForWrite, in the
// panel's voice). It answers the error itself and returns code 0 on success,
// so callers only branch on code.
func (p *panel) builderPanelResolve(w http.ResponseWriter, r *http.Request) (*FlowEntry, int, string) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return nil, http.StatusBadRequest, err.Error()
	}
	if err := flowsCheckName(name); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return nil, http.StatusBadRequest, err.Error()
	}
	e, err := builderResolveScoped(name, scope)
	if err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return nil, http.StatusNotFound, err.Error()
	}
	if e.Err != "" {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s does not parse: %s", e.Path, e.Err))
		return nil, http.StatusBadRequest, ""
	}
	return e, 0, ""
}
