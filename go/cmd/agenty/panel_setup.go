package main

// LOCA-51: the wizard's HTTP face (docs/PLAN-config-wizard.md §5–6). Thin by
// construction: decode JSON, call the engine seam (setup_gui.go), serialize
// state — no config-writing logic lives here. The wizard's own lock file is
// what refuses a write while a terminal run is driving (409), and every
// refusal is a 400 carrying the engine's own message — the same validators
// the CLI runners use, so the two faces can never disagree.

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// wizardRun builds the engine seam for the browser face: the same setupRun
// the CLI uses, with the real probes (a browser answer is a user's answer).
// The state file is re-read per request — the browser and any terminal run
// share it, and the browser must see what the terminal wrote.
func (p *panel) wizardRun() (*setupRun, error) {
	home := os.Getenv("HOME")
	st, _, err := setupStateLoad(setupStatePath(home))
	if err != nil {
		return nil, err
	}
	return &setupRun{
		home:        home,
		statePath:   setupStatePath(home),
		mcpPath:     filepath.Join(p.confDir, "mcp-keep.json"),
		mapPath:     filepath.Join(p.confDir, "paca-projects.json"),
		watchConf:   filepath.Join(p.confDir, "watch.conf"),
		panelConf:   filepath.Join(p.confDir, "panel.conf"),
		state:       st,
		fetchModels: fetchModelsJSON,
		boardGet:    boardFetch,
	}, nil
}

// handleSetupGet serializes the wizard state for the screen: the whole
// catalog with outcomes (the rail), the cursor, and the input schema of the
// step being viewed. ?step=<n|name> views any step (the rail lets the screen
// jump); blank views the current one. Read-only — no state file, no lock.
func (p *panel) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	c, err := p.wizardRun()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, setupWizardDoc(c, setupStepCatalog(), r.URL.Query().Get("step")))
}

type setupAnswerReq struct {
	Step    string            `json:"step"`
	Answers map[string]string `json:"answers"`
}

// handleSetupAnswer applies one step's submitted answers through the engine
// seam. A refusal (unreachable engine, invalid knob, bad board call) is a 400
// with the engine's message and nothing written; a run holding the lock is a
// 409 — one face at a time.
func (p *panel) handleSetupAnswer(w http.ResponseWriter, r *http.Request) {
	var req setupAnswerReq
	if !decodeJSON(w, r, &req) {
		return
	}
	step, err := resolveSetupStep(req.Step)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	lock, err := acquireSetupLock(setupLockPath())
	if err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	defer lock.Close()
	c, err := p.wizardRun()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := setupApplyAnswers(c, *step, req.Answers); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc := setupWizardDoc(c, setupStepCatalog(), "")
	if step.Name == "finish" && c.finishOut != nil {
		doc["summary"] = setupFinishText(setupStepCatalog(), c.state, *c.finishOut)
	}
	jsonOut(w, http.StatusOK, doc)
}

// handleSetupSkip records a step skipped — the screen's Skip button, the
// CLI's 's'. Same lock and refusal rules as an answer.
func (p *panel) handleSetupSkip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Step string `json:"step"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	step, err := resolveSetupStep(req.Step)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	lock, err := acquireSetupLock(setupLockPath())
	if err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	defer lock.Close()
	c, err := p.wizardRun()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := setupSkipStep(c, *step); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, setupWizardDoc(c, setupStepCatalog(), ""))
}

// handleSetupProbe is the engine step's live check — read-only, no lock: the
// screen probes the URL for the served model list before the answer goes
// in. Unreachable is an ok:false body (the screen renders the badge), not a
// refusal — probing is asking, not writing.
func (p *panel) handleSetupProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	url := strings.TrimSpace(req.URL)
	if url == "" {
		url = engineDefaultURL(nil, os.Getenv)
	}
	start := time.Now()
	body := fetchModelsJSON(url)
	if body == "" {
		jsonOut(w, http.StatusOK, map[string]any{
			"ok": false, "url": url,
			"error": fmt.Sprintf("no model list from %s — is the engine up?", url),
		})
		return
	}
	models, err := parseModels(body)
	if err != nil {
		jsonOut(w, http.StatusOK, map[string]any{
			"ok": false, "url": url, "error": err.Error(),
		})
		return
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok": true, "url": url, "models": ids, "count": len(ids),
		"ms": time.Since(start).Milliseconds(),
	})
}
