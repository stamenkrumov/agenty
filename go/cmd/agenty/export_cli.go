package main

// LOCA-183 — the export & share face (docs/PLAN-workflow-builder.md §3.8,
// story LOCA-177; visual reference: doop canvas "Workflow Builder (LOCA-177)"
// frame "Export & share dialog", EOYuy87KJH). One bundle format carries every
// catalog entry between machines:
//
//	{"bundle": "agenty.export/v1", "kind": "flow|workflow|skill",
//	 "name": …, "exported": …, "framework": …, "item": {…content inline…}}
//
// A flow's item is its whole graph; a workflow's or a skill's is its whole
// markdown file — the file is the item, so a round-trip is byte-exact and an
// import can never lose a line of the source. Export is read-only and works
// on shipped seeds too (a seed exports as itself); import validates the
// bundle and copy-writes into the USER catalog — the same copy-on-write rule
// the catalogs live by, so an upgrade's refreshed seeds can never eat an
// imported item. A name collision never overwrites: the bundle imports as
// "<name> (imported)" (and "(imported 2)", "(imported 3)"… on further
// collisions) instead.
//
// The verbs ride the three existing faces — `agenty flows export/import`,
// `agenty workflows export/import`, `agenty skills export/import` — and share
// this one writer/reader, so the bundle shape has a single definition.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The bundle format marker and the three kinds it carries.
const (
	exportBundleFormat = "agenty.export/v1"
	exportKindFlow     = "flow"
)

// exportBundle is the whole file: the format marker, the kind, the item's
// name, when and by which framework version it was exported, and the item
// itself (the flow graph, or {"markdown": …} for the two markdown catalogs).
// Field order is the bundle's face — the design dialog previews it in this
// order.
type exportBundle struct {
	Bundle    string          `json:"bundle"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Exported  string          `json:"exported"`
	Framework string          `json:"framework"`
	Item      json.RawMessage `json:"item"`
}

// exportItemMarkdown is the markdown catalogs' item shape.
type exportItemMarkdown struct {
	Markdown string `json:"markdown"`
}

// exportBundleJSON stamps and renders one bundle. The exported timestamp is
// UTC RFC3339 and the framework version the binary was stamped with
// (frameworkVersion — "dev" for an unstamped build), so a bundle always says
// where it came from.
func exportBundleJSON(kind, name string, item json.RawMessage) ([]byte, error) {
	b := exportBundle{
		Bundle:    exportBundleFormat,
		Kind:      kind,
		Name:      name,
		Exported:  time.Now().UTC().Format(time.RFC3339),
		Framework: frameworkVersion,
		Item:      item,
	}
	return json.MarshalIndent(b, "", "  ")
}

// exportSplitOut splits the "<name> [--out FILE]" shape (both "--out FILE"
// and "--out=FILE"). ok=false means the shape is wrong and the caller shows
// its usage — the same discipline as the other verbs' arg checks.
func exportSplitOut(args []string) (name, out string, ok bool) {
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--out":
			if i+1 >= len(args) {
				return "", "", false
			}
			out = args[i+1]
			i++
		case strings.HasPrefix(a, "--out="):
			out = strings.TrimPrefix(a, "--out=")
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 1 {
		return "", "", false
	}
	return rest[0], out, true
}

// ---------------------------------------------------------------------------
// Export — read-only, seeds included
// ---------------------------------------------------------------------------

// flowsExportBundle renders one flow as a bundle: the graph inline, exactly
// as it loads (the tolerant reader keeps unknown fields, and the marshal
// round-trips them). A flow that does not parse is an error naming the path —
// exporting a broken file would ship the break.
func flowsExportBundle(name string) ([]byte, error) {
	e, err := flowsResolve(name)
	if err != nil {
		return nil, err
	}
	if e.Err != "" {
		return nil, fmt.Errorf("%s does not parse: %s", e.Path, e.Err)
	}
	return flowsBundleForEntry(e)
}

// flowsBundleForEntry stamps an already-resolved flow entry as a bundle —
// the API faces' share of flowsExportBundle (LOCA-186): the scope was
// resolved by the caller, the graph marshals exactly as it loads, and the
// envelope stays the one definition every face and verb shares.
func flowsBundleForEntry(e *FlowEntry) ([]byte, error) {
	item, err := json.Marshal(e.Flow)
	if err != nil {
		return nil, err
	}
	return exportBundleJSON(exportKindFlow, e.Name, item)
}

// skillsExportBundle renders one workflow or skill as a bundle: the item is
// the file's whole text, read from the path the catalog resolved (user copy
// or shipped seed alike — a seed exports as itself).
func skillsExportBundle(cat *skillCatalog, kind, name string) ([]byte, error) {
	doc, err := cat.skillsResolve(kind, name)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(doc.Path)
	if err != nil {
		return nil, err
	}
	item, err := json.Marshal(exportItemMarkdown{Markdown: string(raw)})
	if err != nil {
		return nil, err
	}
	return exportBundleJSON(kind, doc.Name, item)
}

// ---------------------------------------------------------------------------
// Import — validate, then copy-write with the collision rule
// ---------------------------------------------------------------------------

// exportParseBundle reads a bundle file and checks the two things every kind
// shares: the format marker and the kind the verb imports. The name and the
// item are the caller's check — each kind validates its own.
func exportParseBundle(raw []byte, wantKind string) (*exportBundle, error) {
	var b exportBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("not a JSON bundle: %v", err)
	}
	if b.Bundle != exportBundleFormat {
		return nil, fmt.Errorf("unknown bundle format %q (want %q)", b.Bundle, exportBundleFormat)
	}
	if b.Kind != wantKind {
		return nil, fmt.Errorf("bundle carries a %q, this verb imports %q", b.Kind, wantKind)
	}
	if b.Name == "" {
		return nil, fmt.Errorf("bundle carries no name")
	}
	return &b, nil
}

// exportFreeName walks the collision chain — <name>, "<name> (imported)",
// "<name> (imported 2)"… — and returns the first stem with no file in dir.
// The second result says the name was renamed (the report says so). An
// overwrite is never an option: the imported item lands beside whatever the
// machine already had under that name.
func exportFreeName(dir, name, ext string) (string, bool) {
	for i := 0; ; i++ {
		cand := name
		switch i {
		case 1:
			cand = name + " (imported)"
		default:
			if i > 1 {
				cand = fmt.Sprintf("%s (imported %d)", name, i)
			}
		}
		if !isRegularFile(filepath.Join(dir, cand+ext)) {
			return cand, i > 0
		}
	}
}

// flowsImportCore validates a flow bundle and copy-writes it into the target
// scope's directory. scope "" means the global catalog — an imported flow is
// machine-local by default; --scope project puts it in the repo's own flow
// directory. The graph's internal name follows the final file stem, so
// list / show / compile all agree on what was imported.
func flowsImportCore(raw []byte, scope string) (string, error) {
	b, err := exportParseBundle(raw, exportKindFlow)
	if err != nil {
		return "", err
	}
	if err := flowsCheckName(b.Name); err != nil {
		return "", fmt.Errorf("bundle name: %v", err)
	}
	f, err := ParseFlow(b.Item)
	if err != nil {
		return "", fmt.Errorf("bundle item: %v", err)
	}
	if scope == "" {
		scope = FlowScopeGlobal
	}
	dir, err := flowsScopeDir(scope)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", fmt.Errorf("no %s flows directory configured — nothing to write to", scope)
	}
	final, renamed := exportFreeName(dir, b.Name, ".json")
	path := filepath.Join(dir, final+".json")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f.Name = final
	if err := f.Save(path); err != nil {
		return "", err
	}
	return exportReport(exportKindFlow, final, path, renamed, b.Name), nil
}

// skillsImportCore validates a markdown bundle and copy-writes it into the
// user catalog. The markdown is parsed back after the write and the write is
// undone if it does not parse — an import never leaves a broken catalog
// entry behind.
func skillsImportCore(cat *skillCatalog, kind string, raw []byte) (string, error) {
	b, err := exportParseBundle(raw, kind)
	if err != nil {
		return "", err
	}
	if err := skillsCheckName(b.Name); err != nil {
		return "", fmt.Errorf("bundle name: %v", err)
	}
	// A pointer, not a plain string: a missing "markdown" key must be
	// refused, while an empty body (a legal catalog entry) stays importable.
	var item struct {
		Markdown *string `json:"markdown"`
	}
	if err := json.Unmarshal(b.Item, &item); err != nil || item.Markdown == nil {
		return "", fmt.Errorf("bundle item: want an object with a \"markdown\" string")
	}
	userDir, _ := cat.skillsDirs(kind)
	if userDir == "" {
		return "", fmt.Errorf("no user %ss directory configured — nothing to write to", kind)
	}
	final, renamed := exportFreeName(userDir, b.Name, ".md")
	path := filepath.Join(userDir, final+".md")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(*item.Markdown), 0o644); err != nil {
		return "", err
	}
	if _, perr := skillsParseDoc(path, skillSourceUser); perr != nil {
		os.Remove(path)
		return "", fmt.Errorf("the bundle's markdown does not parse as a catalog entry: %v", perr)
	}
	return exportReport(kind, final, path, renamed, b.Name), nil
}

// exportReport is the one line import prints: where the item landed, and —
// when the name was taken — that the machine's copy was never touched.
func exportReport(kind, final, path string, renamed bool, wanted string) string {
	msg := fmt.Sprintf("imported %s %q → %s", kind, final, path)
	if renamed {
		msg = fmt.Sprintf("imported %s %q → %s (an entry named %q already existed — never overwrote it)", kind, final, path, wanted)
	}
	return msg
}
