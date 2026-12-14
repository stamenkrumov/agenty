package main

// LOCA-69 — the panel's Agents screen (doop canvas "agenty — settings panel",
// frame 16; docs/PLAN-plugin-agents.md §9).
//
// The screen is the browser face over the SAME resolve + write path the CLI
// and the wizard use: GET /api/agents serializes the catalog view
// (agentStepLoadView — the wizard step's own view, so the screen and the
// wizard can never show different availability), and POST /api/agents/select
// pins through agentsPinSelection with allowCreate=false — LOCA-68's rule:
// a missing agents.json is a refusal naming the path, never a silent create.
// `agenty agents select <id>` does exactly the same; the screen's foot says
// so. The pin is pin-only: only "selected" changes, the candidates order
// keeps its documented meaning.

import (
	"net/http"
	"path/filepath"
	"strings"
)

// agentsDocShape is the one document both handlers answer with, so the
// screen re-renders from the server's answer without a second fetch shape to
// learn: the catalog rows, the config's shape, the resolution and its reason.
func (p *panel) agentsDoc() map[string]any {
	view, err := agentStepLoadView(p.confDir, nil)
	if err != nil {
		return nil // the caller answers the error
	}
	rows := view.Rows
	if rows == nil {
		rows = []agentRow{}
	}
	skipped := view.Skipped
	if skipped == nil {
		skipped = []string{}
	}
	return map[string]any{
		"ok":         true,
		"conf_path":  filepath.Join(p.confDir, "agents.json"),
		"agents":     rows,
		"configured": view.Configured,
		"selected":   view.Selected,
		"candidates": view.Candidates,
		"resolved":   view.ResolvedID,
		"reason":     view.Reason,
		"skipped":    skipped,
	}
}

func (p *panel) handleAgentsGet(w http.ResponseWriter, r *http.Request) {
	doc := p.agentsDoc()
	if doc == nil {
		// a registry that will not load is an environmental failure, not a
		// validation one — the screen shows the reason, never a fake catalog.
		_, err := agentStepLoadView(p.confDir, nil)
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, doc)
}

func (p *panel) handleAgentsSelect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, http.StatusBadRequest, "id is required")
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	confPath, err := agentsPinSelection(p.confDir, id, false)
	if err != nil {
		// the validator's own wording — unknown id, unavailable binary,
		// missing file: the same refusals `agenty agents select` prints.
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc := p.agentsDoc()
	if doc == nil {
		jsonError(w, http.StatusInternalServerError, "pinned, but the catalog could not be reloaded")
		return
	}
	doc["id"] = id
	doc["conf_path"] = confPath
	jsonOut(w, http.StatusOK, doc)
}
