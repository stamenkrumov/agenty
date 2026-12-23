package main

// LOCA-216 (O3 of story LOCA-208, docs/PLAN-worker-workflow-relation.md):
// the worker-type CLI face — `agenty workers`. The registry (LOCA-214) made
// the worker-type relation real inside the spawn machinery, but a relation
// the terminal cannot show is a relation no operator can audit: this is that
// terminal face, mirroring the catalog CLI's read-only pair. `list` renders
// the whole registry (sorted by id, deterministic — never map-iteration
// order): each worker type's display name, the workflows it links keyed by
// the spawn mode each link serves (pull→worker, resume→worker-resume), and
// the source badge, so a user entry overriding a shipped seed by identity
// is visible, never silent. `show <name>` renders one type in full.
//
// The honesty rule is the registry's own: a binding whose workflow is not in
// the workflow union is reported — marked (missing) inline AND collected as
// a problem line naming the offending file, the same shape
// validateWorkerRefs uses — never papered over; an unparseable entry is
// collected, never rendered as a row; an unknown name in `show` dies with
// the lookup's hint (the files it looked in).
//
// Read-only by design: worker types ship with their spawn surface (the O2
// decision), so there is nothing to curate from here — no new/delete/attach
// twin of the workflows CLI. Reference integrity is `agenty skills
// validate`'s contract (it walks the registry via validateWorkerRefs); this
// face shows the relation, validate checks it.
//
// Go-only subcommand — the same precedent and the same dispatch rules as
// workflows_cli.go / agents_cli.go (the file header there carries the full
// note); the bash oracle and the parity harnesses keep ignoring
// `agenty workers`, and the top-level usage text stays oracle-verbatim.

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode/utf8"
)

func workersUsage() {
	fmt.Fprintln(os.Stderr, `usage: agenty workers <list|show>

  list           the registry: worker type id, display name, the workflows
                 it links keyed by the spawn mode each serves (e.g.
                 pull→worker, resume→worker-resume), and the source
                 (shipped|user — a user entry overriding a seed is visible)
  show <name>    one worker type in full: its bindings, source and path;
                 a linked workflow that does not exist is reported missing

The registry is read-only from here — worker types ship with their spawn
surface. User entries live in ~/.config/agenty/workers/ (or
$AGENTY_WORKERS_DIR) and override shipped seeds by identity; the share tree
is refreshed by install.sh. Reference integrity is checked by
'agenty skills validate'.
See also: agenty workflows <list|show|compose>, agenty skills <list|validate>`)
	os.Exit(1)
}

// workersMain dispatches `agenty workers`. The verb set is the registry's
// read-only pair; every verb's arg count is checked against the usage line.
// The workflow union the honesty checks name against is built the same way
// the validate path builds it (skillsListEntries over the workflow kind).
func workersMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	if len(args) == 0 {
		workersUsage()
	}
	cat := skillsCatalogFromEnv()
	wc := cat.workers
	var ignored []string
	wfUnion := cat.skillsListEntries(skillKindWorkflow, &ignored)
	switch args[0] {
	case "list":
		if len(args) != 1 {
			workersUsage()
		}
		fmt.Println(workersListText(wc, wfUnion))
	case "show":
		if len(args) != 2 {
			workersUsage()
		}
		out, err := workersShowText(wc, wfUnion, args[1])
		if err != nil {
			skillsCliDie("workers", err)
		}
		fmt.Println(out)
	default:
		workersUsage()
	}
}

// workersListText renders the registry listing — one row per resolvable
// worker type, sorted by id (deterministic): id, display name, the links
// (mode→workflow in declaration order) and the source badge (shipped = the
// read-only seed, user = the editable override). A binding whose workflow is
// missing from the union is marked (missing) inline AND collected as a
// problem line naming the offending file; parse failures ride the same
// problem channel (listEntries' contract). The footer names where the
// registry lives and that the seeds are refreshed by install.sh.
func workersListText(wc *workerCatalog, wfUnion map[string]*skillDoc) string {
	var problems []string
	entries := wc.listEntries(&problems)
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)

	type row struct{ name, display, links, source string }
	rows := make([]row, 0, len(entries))
	for _, name := range names {
		doc := entries[name]
		var links []string
		for _, b := range doc.Workflows {
			mark := ""
			if _, ok := wfUnion[b.Workflow]; !ok {
				mark = " (missing)"
				problems = append(problems, fmt.Sprintf("%s: workflow '%s' not found", doc.Path, b.Workflow))
			}
			links = append(links, b.Mode+"→"+b.Workflow+mark)
		}
		display := doc.DisplayName
		if display == "" {
			display = "—"
		}
		rows = append(rows, row{name: doc.Name, display: display, links: strings.Join(links, ", "), source: doc.Source})
	}

	cols := []string{"WORKER", "NAME", "LINKS", "SOURCE"}
	w := make([]int, len(cols))
	for i, c := range cols {
		w[i] = utf8.RuneCountInString(c)
	}
	for _, r := range rows {
		for i, v := range []string{r.name, r.display, r.links, r.source} {
			if l := utf8.RuneCountInString(v); l > w[i] {
				w[i] = l
			}
		}
	}
	pad := func(s string, n int) string {
		return s + strings.Repeat(" ", n-utf8.RuneCountInString(s))
	}
	// The source badge carries the colour (shipped = meta, user = the
	// editable one); padding is computed on the PLAIN value first, so the
	// table alignment is never at the mercy of an escape sequence.
	sourceCell := func(v string) string {
		cell := pad(v, w[3])
		switch v {
		case skillSourceShipped:
			return dim(cell)
		case skillSourceUser:
			return sage(cell)
		}
		return cell
	}
	line := func(r row) string {
		var b strings.Builder
		b.WriteString(pad(r.name, w[0]))
		b.WriteString("  ")
		b.WriteString(pad(r.display, w[1]))
		b.WriteString("  ")
		b.WriteString(pad(r.links, w[2]))
		b.WriteString("  ")
		b.WriteString(sourceCell(r.source))
		return strings.TrimRight(b.String(), " ")
	}
	var b strings.Builder
	// The header is padded to the column widths so every label sits over
	// its column; it stays plain (no source-badge colour on a header).
	hdr := pad(cols[0], w[0]) + "  " + pad(cols[1], w[1]) + "  " + pad(cols[2], w[2]) + "  " + pad(cols[3], w[3])
	b.WriteString(strings.TrimRight(hdr, " "))
	b.WriteString("\n")
	for _, r := range rows {
		b.WriteString(line(r))
		b.WriteString("\n")
	}
	for _, p := range problems {
		b.WriteString("\n" + red(p))
	}
	var note string
	if wc.userDir == "" {
		note = "note: no user worker-type directory configured — the installer seeds ~/.config/agenty/workers/, or set $AGENTY_WORKERS_DIR"
	} else {
		note = fmt.Sprintf("note: user worker-type catalog: %s (overrides shipped seeds by identity)", wc.userDir)
		if wc.seedDir != "" {
			note += fmt.Sprintf(" · shipped seeds: %s (read-only, refreshed by install.sh)", wc.seedDir)
		}
	}
	b.WriteString("\n" + dim(note))
	return strings.TrimRight(b.String(), "\n")
}

// workersShowText renders one worker type in full: its id and display name,
// the source and the file it was loaded from, and its bindings keyed by
// spawn mode. A binding whose workflow is missing from the union is marked
// (missing — not in the workflow catalog) per binding; the honesty rule,
// per line. An unresolvable name returns the lookup's error (naming the
// files it looked in), which the CLI exits on.
func workersShowText(wc *workerCatalog, wfUnion map[string]*skillDoc, name string) (string, error) {
	doc, err := wc.Resolve(name)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	title := doc.Name
	if doc.DisplayName != "" {
		title += " — " + doc.DisplayName
	}
	b.WriteString(title)
	b.WriteString("\n")
	fmt.Fprintf(&b, "  source: %s (%s)\n", doc.Source, doc.Path)
	b.WriteString("  workflows:\n")
	for _, w := range doc.Workflows {
		mark := ""
		if _, ok := wfUnion[w.Workflow]; !ok {
			mark = "  (missing — not in the workflow catalog)"
		}
		fmt.Fprintf(&b, "    %-8s→ %s%s\n", w.Mode, w.Workflow, mark)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
