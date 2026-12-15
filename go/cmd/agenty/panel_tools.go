package main

// LOCA-43 — the panel's Tools surface (docs/PLAN-pluggable-tools.md §8).
//
// The sixth screen: tool categories (ordered chips, availability, the required
// mark) and the browsing catalog, served as JSON so every control on the
// screen round-trips through the server and the screen re-renders from the
// server's answer — the existing panel contract, unchanged.
//
//	wrap: GET  /api/tools          the resolved categories + known ids
//	PUT  /api/tools          {category, tools[], force?} — one ordered list
//	GET  /api/tools/catalog  the committed catalog + local overlay (browse)
//	POST /api/tools/refresh  {category?} — re-collect into the overlay
//
// THE CATALOG CONTRACT (LOCA-42, pinned by smoke): the catalog and its local
// overlay feed BROWSING ONLY — never resolution. Resolution stays
// tools.json → adapters tree → MCP-server registration in the agent's
// MCP-registration file (LOCA-80), and `set` validates ids against the
// adapters registry alone. The panel honors
// that on the wire too: the catalog read carries the adapters' known ids so
// the UI can gate its "Add" controls — a catalog entry with no adapters/<id>
// directory is shown as browsing data, never as something the config can
// hold. A refresh failure is an error body, never a half-written overlay.
//
// Writes go through writeAtomic (panel_config.go): every panel save leaves a
// *.bak-pre-panel-* backup beside tools.json and an unchanged save is a
// complete no-op — the same contract the other config surfaces hold.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// toolsRefreshTimeout bounds a catalog refresh: the collector talks to the
// GitHub search API, and a hung query must not pin the request past the
// server's write timeout.
const toolsRefreshTimeout = 90 * time.Second

// toolsMaxErrOutput caps how much of a failed collector's output rides back
// in an error body — enough to diagnose, never a log dump.
const toolsMaxErrOutput = 2000

// categoryView is one resolved category as the API renders it.
type categoryView struct {
	Name     string   `json:"name"`
	Required bool     `json:"required"`
	Tools    []string `json:"tools"`
	Statuses []string `json:"statuses"`
	Resolved string   `json:"resolved"`
}

func (p *panel) handleToolsGet(w http.ResponseWriter, r *http.Request) {
	res := toolsScan(agentMcpServersFile(currentAgent()), p.confDir)
	cats := make([]categoryView, 0, len(res.Categories))
	for _, c := range res.Categories {
		tools := c.Tools
		if tools == nil {
			tools = []string{}
		}
		statuses := c.Statuses
		if statuses == nil {
			statuses = []string{}
		}
		cats = append(cats, categoryView{
			Name:     c.Name,
			Required: c.Required,
			Tools:    tools,
			Statuses: statuses,
			Resolved: c.Resolved,
		})
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":             true,
		"path":           filepath.Join(p.confDir, "tools.json"),
		"active":         res.Active,
		"unreadable":     res.Unreadable,
		"not_configured": res.NotConfigured,
		"refusal":        res.Refusal,
		"categories":     cats,
		// the adapters registry — the ONLY ids the config may hold; the UI
		// gates every catalog "Add" on membership (catalog = browsing only).
		"known_ids": toolsKnownIDs(),
	})
}

func (p *panel) handleToolsPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Category string   `json:"category"`
		Tools    []string `json:"tools"`
		Force    bool     `json:"force"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Category) == "" {
		jsonError(w, http.StatusBadRequest, "category is required")
		return
	}
	tools := body.Tools
	if tools == nil {
		tools = []string{}
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	confPath := filepath.Join(p.confDir, "tools.json")
	out, err := toolsSetContent(confPath, body.Category, tools, body.Force)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	// writeAtomic returns "" both for an identical-content no-op and for a
	// first write that CREATES the file — stat first so "changed" means what
	// it says (the file's content changed, or it did not exist before).
	_, statErr := os.Stat(confPath)
	existed := statErr == nil
	backup, err := writeAtomic(confPath, string(out))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	changed := backup != "" || !existed
	if changed {
		logf("config write %s category=%s changed=%v backup=%s", confPath, body.Category, changed, orNone(backup))
	}
	resp := map[string]any{
		"ok":       true,
		"category": body.Category,
		"tools":    tools,
		"changed":  changed,
	}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	// The CLI's warning for emptying the required category, in API form.
	if body.Force && len(tools) == 0 && body.Category == toolsRequiredCategory {
		resp["warning"] = fmt.Sprintf("'%s' is required — emptying it makes the watcher refuse new sessions", body.Category)
	}
	jsonOut(w, http.StatusOK, resp)
}

func (p *panel) handleToolsCatalogGet(w http.ResponseWriter, r *http.Request) {
	committedPath := toolsCatalogPath()
	overlayPath := toolsCatalogOverlayPath(p.confDir)
	var committed *catalogDoc
	if committedPath != "" {
		doc, err := toolsLoadCatalog(committedPath)
		switch {
		case err == nil:
			committed = doc
		case os.IsNotExist(err):
			// No committed catalog is a legitimate state (an older framework
			// version); the overlay-only view or the refresh hint covers it.
		default:
			// An unreadable committed catalog is a deploy/repo problem — fail
			// loudly, exactly like `agenty tools catalog`.
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("tool catalog unreadable: %v", err))
			return
		}
	}
	var overlay *catalogDoc
	if st, err := os.Stat(overlayPath); err == nil && !st.IsDir() {
		if doc, err := toolsLoadCatalog(overlayPath); err == nil {
			overlay = doc
		}
		// An unreadable overlay degrades browsing, never resolution: ignored
		// here just like the CLI's warning path.
	}
	v := toolsCatalogBuild(committedPath, overlayPath, committed, overlay)
	cats := make([]map[string]any, 0, len(v.Categories))
	for _, name := range v.Categories {
		entries := make([]map[string]any, 0, len(v.ByCat[name]))
		for _, e := range v.ByCat[name] {
			entries = append(entries, map[string]any{
				"id":         e.ID,
				"repo":       e.Repo,
				"stars":      e.Stars,
				"mcp-server": e.MCPServer,
				"summary":    e.Summary,
				"license":    toolsCatalogLicense(e),
				"verified":   e.Verified,
			})
		}
		cats = append(cats, map[string]any{
			"name":    name,
			"overlay": v.OverlayCats[name],
			"entries": entries,
		})
	}
	generated := func(d *catalogDoc) string {
		if d == nil {
			return ""
		}
		return d.Generated
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"committed_path":      v.CommittedPath,
		"committed_generated": generated(committed),
		"overlay_path":        v.OverlayPath,
		"overlay_present":     v.Overlay != nil,
		"overlay_generated":   generated(overlay),
		"categories":          cats,
		"known_ids":           toolsKnownIDs(),
	})
}

func (p *panel) handleToolsRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Category string `json:"category"`
	}
	// A body is optional: the guard above already demanded JSON, and an empty
	// object is the whole-category refresh.
	if r.ContentLength > 0 {
		if !decodeJSON(w, r, &body) {
			return
		}
	}
	collector := toolsCollectorPath()
	if collector == "" {
		jsonError(w, http.StatusInternalServerError,
			"refresh needs 'collect-tool-catalog' (not found beside the binary, in the repo bin/ or on PATH; override with AGENTY_COLLECT_TOOL_CATALOG)")
		return
	}
	overlayPath := toolsCatalogOverlayPath(p.confDir)
	cmdArgs := []string{"--out", overlayPath}
	if body.Category != "" {
		cmdArgs = append(cmdArgs, "--category", body.Category)
	}
	ctx, cancel := context.WithTimeout(r.Context(), toolsRefreshTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, collector, cmdArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := string(out)
		if len(tail) > toolsMaxErrOutput {
			tail = tail[len(tail)-toolsMaxErrOutput:]
		}
		logf("tools refresh failed: %v", err)
		jsonError(w, http.StatusInternalServerError,
			fmt.Sprintf("refresh failed: %v — %s", err, strings.TrimSpace(tail)))
		return
	}
	logf("tools refresh ok: %s", overlayPath)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":   true,
		"path": overlayPath,
		"note": "browsing only — never affects resolution",
		"tail": string(out),
	})
}
