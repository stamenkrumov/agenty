package main

// LOCA-216 (O3 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
// the worker-type CLI face — `agenty workers`. The registry (LOCA-214) made
// the worker-type relation real inside the spawn machinery, but a relation
// the terminal cannot show is a relation no operator can audit. These pin
// the two read-only verbs the way the catalog CLI's list/show are pinned:
// the listing is complete and deterministic (a new worker type shows up,
// rows sorted by id), the source badge makes a user entry visible, and a
// broken link — a binding whose workflow is not in the workflow union — is
// reported, never papered over (the same honesty rule validateWorkerRefs
// enforces, surfaced where the operator can see it). Hermetic: every case
// runs in a t.TempDir() sandbox with a hand-built workflow union, no daemon
// and no live catalog.

import (
	"strings"
	"testing"
)

// TestWorkerTypesCLIList — the listing face. A seed type, a user type (its
// source visible), a broken link (marked inline + collected as a problem)
// and an unparseable entry (collected, never rendered as a row) all render
// as promised; the row order is the sorted id order, and the same catalog
// renders identically twice.
func TestWorkerTypesCLIList(t *testing.T) {
	seedDir := t.TempDir()
	userDir := t.TempDir()
	skillsWrite(t, seedDir, "task-rotation", `---
display-name: Task-rotation worker
workflows:
  - pull: worker
  - resume: worker-resume
---
`)
	skillsWrite(t, seedDir, "broken", "not frontmatter\n")
	skillsWrite(t, userDir, "nightly", `---
display-name: Nightly audit
workflows:
  - default: worker-resume
---
`)
	skillsWrite(t, userDir, "ghost", `---
display-name: Ghost shift
workflows:
  - default: nope
---
`)
	c := newWorkerCatalog(userDir, seedDir)
	union := map[string]*skillDoc{"worker": {}, "worker-resume": {}}

	out := workersListText(c, union)

	// Every resolvable type appears as a row.
	for _, id := range []string{"ghost", "nightly", "task-rotation"} {
		if !strings.Contains(out, id) {
			t.Errorf("listing must contain worker type %q, got:\n%s", id, out)
		}
	}
	// The unparseable entry surfaces as a problem naming the file — it has
	// no row (listEntries collects parse failures, never renders them).
	if !strings.Contains(out, "broken.md") {
		t.Errorf("the parse failure must be collected naming the file, got:\n%s", out)
	}
	// Deterministic order: rows sorted by id (ghost < nightly < task-rotation).
	ig, in, it := strings.Index(out, "ghost"), strings.Index(out, "nightly"), strings.Index(out, "task-rotation")
	if !(ig < in && in < it) {
		t.Errorf("rows must be sorted by id, got offsets ghost=%d nightly=%d task-rotation=%d", ig, in, it)
	}
	// The spawn mode each link serves is visible.
	if !strings.Contains(out, "pull→worker") || !strings.Contains(out, "resume→worker-resume") {
		t.Errorf("task-rotation must list pull→worker and resume→worker-resume, got:\n%s", out)
	}
	// A user entry's source is visible (the override badge).
	var nightlyLine string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "nightly") {
			nightlyLine = line
			break
		}
	}
	if nightlyLine == "" || !strings.Contains(nightlyLine, "user") {
		t.Errorf("a user worker type must show its source as user, got %q", nightlyLine)
	}
	// The broken link is reported, never papered over: inline mark + problem line.
	if !strings.Contains(out, "(missing)") {
		t.Errorf("a broken link must be marked missing in the listing, got:\n%s", out)
	}
	if !strings.Contains(out, "workflow 'nope' not found") {
		t.Errorf("the broken ref must be collected as a problem naming the workflow, got:\n%s", out)
	}
	// Deterministic: the same catalog renders identically.
	if out2 := workersListText(c, union); out != out2 {
		t.Errorf("output must be deterministic, got two different renderings")
	}
}

// TestWorkerTypesCLIShow — the inspect face. A shipped type renders in full
// (id, display name, source, path, bindings keyed by spawn mode); a broken
// link is marked per binding; an unknown name errors with the lookup's hint
// (the files it looked in).
func TestWorkerTypesCLIShow(t *testing.T) {
	seedDir := t.TempDir()
	skillsWrite(t, seedDir, "task-rotation", `---
display-name: Task-rotation worker
workflows:
  - pull: worker
  - resume: worker-resume
---
`)
	skillsWrite(t, seedDir, "ghost", `---
workflows:
  - default: nope
---
`)
	c := newWorkerCatalog("", seedDir)
	union := map[string]*skillDoc{"worker": {}, "worker-resume": {}}

	out, err := workersShowText(c, union, "task-rotation")
	if err != nil {
		t.Fatalf("show must resolve a shipped type: %v", err)
	}
	for _, want := range []string{"task-rotation", "Task-rotation worker", "pull", "worker", "resume", "worker-resume", "shipped", seedDir} {
		if !strings.Contains(out, want) {
			t.Errorf("show must contain %q, got:\n%s", want, out)
		}
	}
	// A broken link is marked per binding in show too.
	ghost, err := workersShowText(c, union, "ghost")
	if err != nil {
		t.Fatalf("show must render a type with a broken link: %v", err)
	}
	if !strings.Contains(ghost, "missing — not in the workflow catalog") || !strings.Contains(ghost, "nope") {
		t.Errorf("show must mark the broken link missing, got:\n%s", ghost)
	}
	// An unknown type errors with the lookup's hint.
	if _, err := workersShowText(c, union, "nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("show of an unknown type must error with the lookup hint, got %v", err)
	}
}
