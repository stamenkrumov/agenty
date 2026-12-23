package main

// LOCA-217 (O4 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
// the worker-type face of the settings panel — GET /api/workers, the
// registry's JSON document behind the Workflows screen's Worker types card
// (doop canvas MgQy45lKWS, frame 56). The registry (LOCA-214) and the CLI
// face (LOCA-216) made the worker-type relation auditable on disk and in the
// terminal; this is the panel's face over the same lookup, and it carries
// the same honesty rule: a binding whose workflow is not in the workflow
// union is reported — marked per link AND collected as a problem line
// naming the offending file — never papered over.
//
// Read-only by the same reasoning as the CLI face: worker types ship with
// their spawn surface, so there is nothing to curate from the panel — no
// write routes, no attach/detach twin. The card says so where the operator
// reads it.

import (
	"fmt"
	"net/http"
	"sort"
)

// handleWorkersGet answers GET /api/workers with the whole registry: every
// worker type in id order (deterministic — never map-iteration order), each
// with its display name, source badge value, the file it was loaded from and
// its links keyed by the spawn mode each serves; the engine's own problem
// lines (parse failures, and the missing-workflow report) ride alongside,
// the same channel the catalog screens use for their validate report.
func (p *panel) handleWorkersGet(w http.ResponseWriter, r *http.Request) {
	cat := skillsCatalogPanel()
	var wfIgnored []string
	wfUnion := cat.skillsListEntries(skillKindWorkflow, &wfIgnored)

	var problems []string
	entries := map[string]*workerDoc{}
	if cat.workers != nil {
		entries = cat.workers.listEntries(&problems)
	} else {
		// the pre-214 catalog shape (built without worker dirs): the
		// registry's own rule — an error, never a silent default.
		problems = append(problems, "worker-type registry not configured (catalog built without worker dirs)")
	}

	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)

	list := []map[string]any{}
	for _, name := range names {
		doc := entries[name]
		links := []map[string]any{}
		for _, b := range doc.Workflows {
			_, ok := wfUnion[b.Workflow]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: workflow '%s' not found", doc.Path, b.Workflow))
			}
			links = append(links, map[string]any{
				"mode":     b.Mode,
				"workflow": b.Workflow,
				"missing":  !ok,
			})
		}
		list = append(list, map[string]any{
			"name":         doc.Name,
			"display_name": doc.DisplayName,
			"source":       doc.Source,
			"path":         doc.Path,
			"links":        links,
		})
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"workers":  list,
		"problems": problems,
	})
}
