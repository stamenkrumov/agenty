package main

// LOCA-69 — the wizard's Agent step (docs/PLAN-plugin-agents.md §7, step 3
// of 8; design: doop canvas "agenty — settings panel", frame 17).
//
// The step asks ONE question — which agent CLI the framework drives — and
// answers it through the registry's own rules: the catalog comes from
// agentsLoadRegistry (the same tree `agenty agents list` reads), every row
// carries its live availability, and the pick is pinned by
// agentsPinSelection — the ONE write path the CLI's `select` and the panel's
// Agents screen also use, so no surface can write an agents.json another
// surface would disagree with.
//
// Honesty rules inherited: --yes validates and refuses rather than writes a
// guess (nothing written on refusal); an unavailable id is never silently
// ignored; a skip writes nothing ("skipped — nothing written for it" is the
// catalog's voice). The wizard is the ONE surface allowed to CREATE
// agents.json (allowCreate=true — writing the file IS this step's job); the
// CLI and the panel keep LOCA-68's refusal-naming-the-path rule.

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// agentRow is one catalog line: a registry agent with its live availability
// and the current pin. The wizard's prompt, the GUI field and the panel's
// screen all render from these rows.
type agentRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Binary    string `json:"binary"`
	Source    string `json:"source"`
	Available bool   `json:"available"`
	Why       string `json:"why,omitempty"`
	Selected  bool   `json:"selected"`
}

// agentStepView is the step's whole view of the agent world: the catalog
// rows, the config's shape, the resolution's answer (or its refusal reason)
// and the default pick every face starts from.
type agentStepView struct {
	Rows       []agentRow `json:"rows"`
	Configured bool       `json:"configured"`
	Selected   string     `json:"selected,omitempty"`
	Candidates []string   `json:"candidates,omitempty"`
	DefaultID  string     `json:"default,omitempty"`
	ResolvedID string     `json:"resolved,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Skipped    []string   `json:"skipped,omitempty"`
}

func (v agentStepView) rowByID(id string) *agentRow {
	for i := range v.Rows {
		if v.Rows[i].ID == id {
			return &v.Rows[i]
		}
	}
	return nil
}

// agentStepLoadView loads the registry, the config and the resolution into one
// view. The default pick chain (the --yes face and the interactive prompt both
// start from it): the recorded answer when it is still in the registry AND
// available → the resolver's outcome → the first available registry row → ""
// when nothing is available (the runner refuses then, it never guesses).
func agentStepLoadView(confDir string, recorded map[string]string) (agentStepView, error) {
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(confDir, "agents"))
	if err != nil {
		return agentStepView{}, err
	}
	cfg, hasCfg, err := agentsCLIConfig(confDir)
	if err != nil {
		return agentStepView{}, err
	}
	v := agentStepView{Configured: hasCfg}
	if hasCfg {
		v.Selected = cfg.Selected
		v.Candidates = cfg.Candidates
	}
	for _, id := range reg.ids {
		a := reg.byID[id]
		row := agentRow{ID: id, Name: a.DisplayName, Binary: a.Binary, Source: a.Source,
			Selected: hasCfg && cfg.Selected == id}
		if ok, why := agentsAvailable(&a); ok {
			row.Available = true
		} else {
			row.Why = why
		}
		v.Rows = append(v.Rows, row)
	}
	if outcome, oerr := agentsResolveAgent(confDir); oerr != nil {
		v.Reason = oerr.Error()
	} else {
		v.Reason = outcome.Reason
		v.Skipped = outcome.Skipped
		if outcome.Adapter != nil {
			v.ResolvedID = outcome.Adapter.ID
		}
	}
	if row := v.rowByID(recorded["agent"]); row != nil && row.Available {
		v.DefaultID = row.ID
	} else if v.ResolvedID != "" {
		v.DefaultID = v.ResolvedID
	}
	if v.DefaultID == "" {
		for _, row := range v.Rows {
			if row.Available {
				v.DefaultID = row.ID
				break
			}
		}
	}
	return v, nil
}

// agentRefusal is the step's refusal voice when no agent is available at all.
func (v agentStepView) agentRefusal() string {
	if len(v.Rows) == 0 {
		return "the agent registry is empty — no agents/<id>/meta.json in the shipped tree or the plugin dir; nothing to pin"
	}
	ids := make([]string, 0, len(v.Rows))
	for _, row := range v.Rows {
		ids = append(ids, row.ID)
	}
	return fmt.Sprintf("no agent is available — none of the catalog's agents (%s) has its binary on PATH; install one, or skip the step and pick later",
		strings.Join(ids, ", "))
}

// stepAgentRun is the Agent step: catalog first, then the pick. Mirrors the
// engine step's contract — --yes validates live and refuses rather than
// writes a guess; interactive re-asks on a bad pick and never advances on one.
func stepAgentRun(c *setupRun, s setupStep) error {
	recorded := c.state.Steps[s.Name].Answers
	c.header(s)
	confDir := agentsConfDir()
	view, err := agentStepLoadView(confDir, recorded)
	if err != nil {
		return err // a broken registry is a hard stop, not a skip
	}
	if view.DefaultID == "" {
		return &setupRefusal{view.agentRefusal()}
	}
	if c.yes {
		// --yes: the default pick, re-validated by the write path itself
		// (agentsPinSelection checks registry membership AND availability).
		if err := c.agentPin(confDir, s, view.DefaultID); err != nil {
			return &setupRefusal{err.Error()}
		}
		return nil
	}

	// interactive — show the catalog, then loop the pick.
	fmt.Printf("Agents the registry knows (availability checked live):\n")
	for i, row := range view.Rows {
		state := "ok"
		if !row.Available {
			state = "MISSING — " + row.Why
		}
		tag := ""
		if row.Selected {
			tag += "   (selected)"
		}
		if row.ID == view.DefaultID {
			tag += "   (default)"
		}
		fmt.Printf("  [%d]  %-12s %-14s %s%s\n", i+1, row.ID, row.Name, state, tag)
	}
	if !view.Configured {
		fmt.Printf("\nNo agents.json yet at %s — the pick seeds it (candidates = the whole catalog).\n",
			filepath.Join(confDir, "agents.json"))
	}
	for {
		fmt.Printf("Pick agent [Enter = %s, a number or id picks, s = skip, q = quit]: ", view.DefaultID)
		in := strings.TrimSpace(c.readLine())
		switch strings.ToLower(in) {
		case "q", "quit":
			return errSetupQuit
		case "s", "skip":
			if err := c.recordStep(s, "skipped", nil); err != nil {
				return err
			}
			fmt.Println("Agent step skipped — nothing written for it.")
			return nil
		case "r":
			continue
		case "":
			in = view.DefaultID
		}
		if n, perr := strconv.Atoi(in); perr == nil && n >= 1 && n <= len(view.Rows) {
			in = view.Rows[n-1].ID
		}
		row := view.rowByID(in)
		if row == nil {
			fmt.Printf("unknown agent '%s' — re-enter a number or id, 's' skips, 'q' quits.\n", in)
			continue
		}
		if !row.Available {
			fmt.Printf("agent '%s' is not available (%s) — pick another.\n", row.ID, row.Why)
			continue
		}
		if err := c.agentPin(confDir, s, row.ID); err != nil {
			fmt.Printf("cannot pin '%s' (%v) — re-enter, 's' skips, 'q' quits.\n", row.ID, err)
			continue
		}
		return nil
	}
}

// agentPin is the step's write: pin the pick through the shared write path
// (the wizard seeds agents.json when missing — allowCreate), record the step
// done with the answer, and print the outcome. Every error is a refusal the
// caller reports — nothing is recorded on a failed write.
func (c *setupRun) agentPin(confDir string, s setupStep, id string) error {
	confPath, err := agentsPinSelection(confDir, id, true)
	if err != nil {
		return err
	}
	if err := c.recordStep(s, "done", map[string]string{"agent": id}); err != nil {
		return err
	}
	fmt.Printf("Agent OK: %s — pinned into %s · effective at next spawn\n", id, confPath)
	return nil
}
