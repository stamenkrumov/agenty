package main

// LOCA-76 — the panel's Endpoints screen (doop canvas "agenty — settings
// panel", frame 20; docs/PLAN-llm-api.md §3/§5).
//
// The screen is the browser face over the SAME resolve + write path the CLI
// and the wizard use: GET /api/endpoints serializes the catalog view
// (endpointStepLoadView — the wizard step's own view, so the screen and the
// wizard can never show different reach states), POST /api/endpoints/select
// pins through endpointsPinSelection with allowCreate=false — LOCA-68's rule:
// a missing endpoints.json is a refusal naming the path, never a silent
// create. `agenty endpoints select <id>` does exactly the same; the screen's
// foot says so. The pin is pin-only: only "selected" changes, the candidates
// order keeps its documented meaning.
//
// POST /api/endpoints/add merges a new entry through endpointsAddWrite — the
// CLI's own add write (shape gate with the registry parser's patterns, a live
// probe before anything is written, an add never selects). The file never
// carries a key VALUE: the body names the env var that holds it.

import (
	"fmt"
	"net/http"
	"os"
	"strings"
)

// endpointsDocShape is the one document both handlers answer with, so the
// screen re-renders from the server's answer without a second fetch shape to
// learn: the catalog rows, the config's shape, the resolution and its reason.
func (p *panel) endpointsDoc() map[string]any {
	view, err := endpointStepLoadView(p.confDir, nil)
	if err != nil {
		return nil // the caller answers the error
	}
	rows := view.Rows
	if rows == nil {
		rows = []endpointRow{}
	}
	skipped := view.Skipped
	if skipped == nil {
		skipped = []string{}
	}
	return map[string]any{
		"ok":         true,
		"conf_path":  view.ConfPath,
		"endpoints":  rows,
		"configured": view.Configured,
		"selected":   view.Selected,
		"candidates": view.Candidates,
		"resolved":   view.ResolvedID,
		"reason":     view.Reason,
		"skipped":    skipped,
		// the instance source (LOCA-111, PLAN-cloud-llm-toggle §4): the mode
		// both browser faces switch over and re-render from — the same value
		// the CLI's `endpoints instance` show reads from this file.
		"instance": view.Instance,
		// the flavors the shipped profiles know — the add form's select
		// renders from the server, never from a hardcoded list.
		"flavors": strings.Split(endpointFlavorNames(), ", "),
	}
}

func (p *panel) handleEndpointsGet(w http.ResponseWriter, r *http.Request) {
	doc := p.endpointsDoc()
	if doc == nil {
		// a registry that will not load is an environmental failure, not a
		// validation one — the screen shows the reason, never a fake catalog.
		_, err := endpointStepLoadView(p.confDir, nil)
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, doc)
}

func (p *panel) handleEndpointsSelect(w http.ResponseWriter, r *http.Request) {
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
	confPath, err := endpointsPinSelection(p.confDir, id, false, os.Getenv, defaultEndpointProbe)
	if err != nil {
		// the validator's own wording — unknown id, unusable endpoint,
		// missing file: the same refusals `agenty endpoints select` prints.
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc := p.endpointsDoc()
	if doc == nil {
		jsonError(w, http.StatusInternalServerError, "pinned, but the catalog could not be reloaded")
		return
	}
	doc["id"] = id
	doc["conf_path"] = confPath
	jsonOut(w, http.StatusOK, doc)
}

// handleEndpointsInstance is the mode switch both browser faces use
// (LOCA-111, PLAN-cloud-llm-toggle §4 panel/Web UI paragraph): the body names
// the mode, the write goes through the ONE shared writer the CLI's
// `endpoints instance` uses (endpointsSetInstance, LOCA-106) — so the same
// refusals apply (an unknown value refuses naming the accepted ones, a
// missing endpoints.json refuses by name; the wizard stays the one surface
// allowed to create it) — and the answer is the reloaded document, so the
// screen re-renders from the server's answer, never from a client guess.
// The switch never rewrites the catalog: the writer's read-modify-write
// keeps every other key untouched (PLAN §5).
func (p *panel) handleEndpointsInstance(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Instance string `json:"instance"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	value := strings.TrimSpace(body.Instance)
	if value == "" {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("instance is required (accepted: %s)", endpointInstanceList()))
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	confPath, err := endpointsSetInstance(p.confDir, value)
	if err != nil {
		// the writer's own wording — unknown value, malformed or missing
		// registry: the same refusals `agenty endpoints instance` prints.
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc := p.endpointsDoc()
	if doc == nil {
		jsonError(w, http.StatusInternalServerError, "switched, but the catalog could not be reloaded")
		return
	}
	doc["conf_path"] = confPath
	jsonOut(w, http.StatusOK, doc)
}

func (p *panel) handleEndpointsAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Flavor  string `json:"flavor"`
		BaseURL string `json:"base_url"`
		KeyEnv  string `json:"key_env"`
		Model   string `json:"model"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	flavor := strings.TrimSpace(body.Flavor)
	baseURL := strings.TrimSpace(body.BaseURL)
	keyEnv := strings.TrimSpace(body.KeyEnv)
	name := strings.TrimSpace(body.Name)
	model := strings.TrimSpace(body.Model)
	if name == "" {
		name = id // the CLI's contract: --name is optional, the id stands in
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	// The shape gate runs FIRST, with the registry parser's own patterns —
	// a bad id, URL, flavor or key-env name is refused before any probe.
	if err := endpointsAddShapeValidate(id, baseURL, flavor, keyEnv); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	view, verr := endpointStepLoadView(p.confDir, nil)
	if verr != nil {
		jsonError(w, http.StatusInternalServerError, verr.Error())
		return
	}
	if view.rowByID(id) != nil {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("endpoint %q already exists (known ids: %s)", id, view.knownIDs()))
		return
	}
	ep := endpointEntry{ID: id, Name: name, Flavor: flavor, BaseURL: baseURL, APIKeyEnv: keyEnv, Model: model}
	// The live probe: an unreachable add is refused before anything is
	// written — the screen's foot says "validated live before it saves".
	if ok, why := endpointsUsable(ep, os.Getenv, defaultEndpointProbe); !ok {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("endpoint %q is not usable — %s", id, why))
		return
	}
	if err := endpointsAddWrite(p.confDir, ep); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	doc := p.endpointsDoc()
	if doc == nil {
		jsonError(w, http.StatusInternalServerError, "added, but the catalog could not be reloaded")
		return
	}
	doc["id"] = id
	jsonOut(w, http.StatusOK, doc)
}
