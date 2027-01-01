package main

// The bootstrap face of the settings panel (LOCA-280, story LOCA-273 outcome
// 4, docs/PLAN-bootstrap-autosetup.md §4.4, doop frame 64): the dashboard's
// baseline card reads the bootstrap state store through this one endpoint.
//
//	GET /api/bootstrap/status   every recorded project — the same rows
//	                           `agenty bootstrap --status` renders — plus the
//	                           verdict summary the card's stat strip counts
//	                           and the state dir the card's meta line names.
//
// Read-only like the catalog reads: requireAuth alone, no mutation, no
// guard. The findings the bootstrap area carries ride the EXISTING audit
// endpoints (plan §4.4 — the existing faces carry bootstrap findings); this
// endpoint is the one new face's source, and an empty store answers with an
// empty table, never an error.

import (
	"net/http"
	"path/filepath"
)

func (p *panel) handleBootstrapStatusGet(w http.ResponseWriter, r *http.Request) {
	c := loadCfg()
	rows := bootstrapStatusRows(c)
	summary := map[string]int{
		"projects":       len(rows),
		"baseline_met":   0,
		"setup_open":     0,
		"needs_decision": 0,
	}
	for _, row := range rows {
		switch row.Verdict {
		case bsVerdictBaselineMet:
			summary["baseline_met"]++
		case bsVerdictGaps:
			summary["setup_open"]++
		case bsVerdictGateLess:
			summary["needs_decision"]++
		}
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":        true,
		"rows":      rows,
		"summary":   summary,
		"state_dir": filepath.Join(c.LCState, "bootstrap"),
	})
}
