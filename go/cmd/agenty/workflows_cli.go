package main

// LOCA-153 — the workflows face of the catalog CLI (docs/PLAN-skills-catalog.md
// §3.5, story LOCA-148). `agenty workflows` is the compose-and-curate face:
// compose prints what a spawn would actually send (the same Compose() call
// the watcher makes — LOCA-152); LOCA-158 added `compose <name> --sections`,
// the same text cut into its labelled pieces (base chain, then each attached
// skill) — the CLI face of the web UI's compose preview, so both show the
// separation between the workflow base and every skill part of the final
// prompt. attach/detach curate a workflow's skill list copy-on-write, and
// list/show/new/delete share the cores in skills_cli.go.
//
// The copy-on-write rule is the file's reason to exist: a shipped workflow
// is NEVER edited in place — attach/detach first copy the seed into the user
// catalog (~/.config/agenty/workflows/) and edit the copy, so an upgrade's
// refreshed seed can never eat a user's change, and the seed stays
// byte-identical (the smoke suite pins that with a hash). The one trap the
// format holds is rule 2 — an entry with no skills: list INHERITS its
// parent's — so attaching to an inheriting workflow materializes the full
// effective list (inherited + new) rather than a one-item list that would
// silently drop the inherited skills, and detaching the last inherited skill
// is refused with an explanation (the format has no empty list: removing the
// declaration would re-inherit the parent's full list).
//
// Go-only subcommand — the same precedent and the same dispatch rules as
// skills_cli.go (the file header there carries the full note).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func workflowsUsage() { skillsUsage("workflows") }

// workflowsMain dispatches `agenty workflows`. The verb set is PLAN §3.5's;
// every verb's arg count is checked against the usage line.
func workflowsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	if len(args) == 0 {
		workflowsUsage()
	}
	cat := skillsCatalogFromEnv()
	switch args[0] {
	case "list":
		if len(args) != 1 {
			workflowsUsage()
		}
		fmt.Println(skillsListText(cat, skillKindWorkflow))
	case "show":
		if len(args) != 2 {
			workflowsUsage()
		}
		out, err := skillsShowText(cat, skillKindWorkflow, args[1])
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(out)
	case "compose":
		// LOCA-158: `compose <name>` prints the exact spawn bytes;
		// `compose <name> --sections` prints the same text cut into its
		// labelled pieces (the CLI face of the web UI's compose preview).
		sections := false
		switch {
		case len(args) == 2:
		case len(args) == 3 && args[2] == "--sections":
			sections = true
		default:
			workflowsUsage()
		}
		out, err := workflowsComposeText(cat, args[1], sections)
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(out)
	case "new":
		if len(args) != 2 {
			workflowsUsage()
		}
		skillsCmdNew(cat, "workflows", skillKindWorkflow, args[1])
	case "delete":
		if len(args) != 2 {
			workflowsUsage()
		}
		out, err := skillsDeleteCore(cat, skillKindWorkflow, args[1])
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(out)
	case "attach":
		if len(args) != 3 {
			workflowsUsage()
		}
		out, err := workflowsAttachCore(cat, args[1], args[2])
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(out)
	case "detach":
		if len(args) != 3 {
			workflowsUsage()
		}
		out, err := workflowsDetachCore(cat, args[1], args[2])
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(out)
	case "export":
		// LOCA-183: the bundle face — stdout by default (pipeable), --out
		// writes the file and reports where it landed.
		name, out, ok := exportSplitOut(args[1:])
		if !ok {
			workflowsUsage()
		}
		bundle, err := skillsExportBundle(cat, skillKindWorkflow, name)
		if err != nil {
			skillsCliDie("workflows", err)
		}
		if out == "" {
			fmt.Println(string(bundle))
			return
		}
		if err := os.WriteFile(out, append(bundle, '\n'), 0o644); err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Printf("exported workflow %q → %s\n", name, out)
	case "import":
		if len(args) != 2 {
			workflowsUsage()
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			skillsCliDie("workflows", err)
		}
		msg, err := skillsImportCore(cat, skillKindWorkflow, raw)
		if err != nil {
			skillsCliDie("workflows", err)
		}
		fmt.Println(msg)
	default:
		workflowsUsage()
	}
}

// workflowsComposeText renders the resolved prompt plus the character count —
// the honest "what would a spawn send" view: the engine's own Compose() bytes,
// then "<N> chars · workflow <name> (<source>)". A workflow that composes to
// empty text (the `single` shape: no body, no attachments) gets a dim note
// instead of a mystery — the count line still prints, so the output shape is
// one.
//
// sections=true (LOCA-158, `--sections`) prints the SAME text cut into its
// labelled pieces instead — each section under a "── LABEL ───…" rule, in the
// engine's own order (base chain parent-first, then the attachments), with the
// count line naming the section count. It is a reading aid, never a second
// source of truth: the default path stays the exact spawn bytes, and the
// sections walk is pinned to compose byte-for-byte in panel_skills_test.go.
func workflowsComposeText(cat *skillCatalog, name string, sections bool) (string, error) {
	text, err := cat.Compose(name)
	if err != nil {
		return "", err
	}
	source := ""
	if doc, derr := cat.skillsResolve(skillKindWorkflow, name); derr == nil {
		source = doc.Source
	}
	var b strings.Builder
	if sections {
		secs, serr := skillsComposeSections(cat, name)
		if serr != nil {
			return "", serr
		}
		if len(secs) == 0 {
			b.WriteString(dim(fmt.Sprintf("note: workflow %q composes to empty text — no body, no attachments", name)))
		}
		for i, s := range secs {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%s %s\n\n", s.Label, dim(strings.Repeat("─", 30)))
			b.WriteString(s.Body + "\n")
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "%d chars · %d sections · workflow %s (%s)",
			utf8.RuneCountInString(text), len(secs), name, source)
		return b.String(), nil
	}
	if strings.TrimSpace(text) == "" {
		b.WriteString(dim(fmt.Sprintf("note: workflow %q composes to empty text — no body, no attachments", name)))
	} else {
		b.WriteString(text)
	}
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "%d chars · workflow %s (%s)", utf8.RuneCountInString(text), name, source)
	return b.String(), nil
}

// workflowsAttachCore attaches a skill to a workflow, copy-on-write: the
// workflow resolves to the user catalog (edit in place) or to a shipped seed
// (copy first, edit the copy — the seed stays byte-identical). The written
// list is the EFFECTIVE one plus the new skill, so attaching to an inheriting
// workflow never silently drops the inherited skills (rule 2); the report
// says which catalog the change landed in and whether a seed was copied.
func workflowsAttachCore(cat *skillCatalog, workflow, skill string) (string, error) {
	if _, err := cat.skillsResolve(skillKindSkill, skill); err != nil {
		return "", err // the engine's error already names the skill and the files
	}
	wf, err := cat.skillsResolve(skillKindWorkflow, workflow)
	if err != nil {
		return "", err
	}
	userDir, _ := cat.skillsDirs(skillKindWorkflow)
	if userDir == "" {
		return "", fmt.Errorf("no user workflows directory configured — attach needs one to write the overlay to")
	}
	effective, declBy := skillsEffectiveAttachments(cat, skillKindWorkflow, wf)
	for _, s := range effective {
		if s == skill {
			return fmt.Sprintf("'%s' is already attached to '%s' — no change", skill, workflow), nil
		}
	}
	newList := append(append([]string{}, effective...), skill)
	overlay := wf.Path
	wasSeed := wf.Source == skillSourceShipped
	if wasSeed {
		overlay = filepath.Join(userDir, workflow+".md")
		if isRegularFile(overlay) {
			return "", fmt.Errorf("user overlay %s exists but resolve returned the seed — the catalogs are inconsistent; fix %s first", overlay, wf.Path)
		}
	}
	raw, err := os.ReadFile(wf.Path)
	if err != nil {
		return "", err
	}
	out, err := skillsSetSkillsList(raw, workflow, newList)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(overlay, out, 0o644); err != nil {
		return "", err
	}
	where, suffix := "user catalog", ""
	if wasSeed {
		where, suffix = "user overlay", " — shipped seed untouched"
	}
	report := fmt.Sprintf("attached '%s' to '%s' in the %s %s%s", skill, workflow, where, overlay, suffix)
	if declBy != "" && declBy != wf.Name {
		report += "\n" + dim(fmt.Sprintf("note: '%s' inherited its skill list from '%s' — the %s now carries the full effective list (inherited + '%s')", workflow, declBy, where, skill))
	}
	return report, nil
}

// workflowsDetachCore reverses attach, same copy-on-write rule and same
// effective-list semantics. Two honest refusals: a skill that is not attached
// (nothing to remove), and the LAST skill an inheriting workflow got from its
// parent — the format has no empty list (rule 2: no skills: means inherit), so
// removing the declaration would put the parent's full list back; materialize
// a declared list first (any attach does), then detach.
func workflowsDetachCore(cat *skillCatalog, workflow, skill string) (string, error) {
	wf, err := cat.skillsResolve(skillKindWorkflow, workflow)
	if err != nil {
		return "", err
	}
	if _, err := cat.skillsResolve(skillKindSkill, skill); err != nil {
		return "", err // the engine's error already names the skill and the files
	}
	userDir, _ := cat.skillsDirs(skillKindWorkflow)
	if userDir == "" {
		return "", fmt.Errorf("no user workflows directory configured — detach needs one to write the overlay to")
	}
	effective, declBy := skillsEffectiveAttachments(cat, skillKindWorkflow, wf)
	found := false
	for _, s := range effective {
		if s == skill {
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("skill '%s' is not attached to '%s'", skill, workflow)
	}
	var newList []string
	for _, s := range effective {
		if s != skill {
			newList = append(newList, s)
		}
	}
	if len(newList) == 0 && declBy != "" && declBy != wf.Name {
		return "", fmt.Errorf("'%s' is the last skill '%s' inherits from '%s' — the format has no empty list (rule 2: no skills: means inherit), so detaching it would leave the full inherited list in place; materialize a declared list first (any attach does), then detach", skill, workflow, declBy)
	}
	overlay := wf.Path
	wasSeed := wf.Source == skillSourceShipped
	if wasSeed {
		overlay = filepath.Join(userDir, workflow+".md")
	}
	raw, err := os.ReadFile(wf.Path)
	if err != nil {
		return "", err
	}
	out, err := skillsSetSkillsList(raw, workflow, newList)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(overlay, out, 0o644); err != nil {
		return "", err
	}
	where, suffix := "user catalog", ""
	if wasSeed {
		where, suffix = "user overlay", " — shipped seed untouched"
	}
	report := fmt.Sprintf("detached '%s' from '%s' in the %s %s%s", skill, workflow, where, overlay, suffix)
	switch {
	case len(newList) == 0 && declBy == wf.Name && wf.Extends != "":
		report += "\n" + dim(fmt.Sprintf("note: '%s' now has no declared skills — with none declared it inherits '%s' again (rule 2)", workflow, wf.Extends))
	case len(newList) == 0:
		report += "\n" + dim(fmt.Sprintf("note: '%s' now has no attached skills", workflow))
	case declBy != "" && declBy != wf.Name:
		report += "\n" + dim(fmt.Sprintf("note: '%s' inherited its skill list from '%s' — the file now carries the effective list minus '%s'", workflow, declBy, skill))
	}
	return report, nil
}
