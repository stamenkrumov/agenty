package main

// LOCA-153 — the skills & workflows catalog CLI (docs/PLAN-skills-catalog.md
// §3.5, story LOCA-148; design reference: doop canvas "agenty — settings
// panel", frame "49 · Skills catalog — CLI").
//
// Two Go-only subcommands share one engine (LOCA-149) and one set of cores:
//
//	agenty workflows list|show|compose|new|delete|attach|detach
//	agenty skills    list|show|new|delete|validate
//
// The rule the whole file obeys: the CLI never parses the format itself and
// never writes a prompt — every read goes through the engine (skillsResolve /
// Compose / Validate — the same calls the watcher makes, LOCA-152), and every
// write is copy-on-write into the USER catalog only: a shipped seed is never
// modified in place, it is copied into ~/.config/agenty/{workflows,skills}/
// and the copy is edited (attach/detach), or a skeleton is written and opened
// in $EDITOR (new). The share tree is refreshed by install.sh; editing it in
// place is how an upgrade eats a user's change, so the CLI refuses to.
//
// Error discipline follows the registry CLIs (agents.go / endpoints.go): one
// die shape ("agenty <family>: error: ..." on stderr, exit 1), an unknown
// name is a config error naming the looked-in files (the engine's own
// wording), and validate is a report — one line per problem, exit 1 — never
// a crash.
//
// Go-only subcommand (the LOCA-30 panel / LOCA-40 tools / LOCA-68 agents
// precedent — the bash oracle and the parity harnesses never invoke it);
// the wrapper's usageText stays oracle-verbatim, each family has its own
// help.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// skillsCliDie is the CLI's error exit: the message on stderr, exit 1. The
// family names the subcommand ("workflows" / "skills"), never the kind.
func skillsCliDie(family string, err error) {
	fmt.Fprintf(os.Stderr, "agenty %s: error: %v\n", family, err)
	os.Exit(1)
}

// skillsUsageText renders one family's help. The usage line lists the
// family's verbs; the tail carries the design's lede (writes land in the
// user catalog, the share tree is refreshed by install.sh) and a "See
// also:" line naming the SIBLING family with its verbs — the two families
// are one feature with two faces, and the help says so.
func skillsUsageText(family string) string {
	if family == "workflows" {
		return `usage: agenty workflows <list|show|compose|new|delete|attach|detach|export|import>

  list                      the catalog: name, source (shipped|user), the
                            extends chain, the attachment count, description
  show <name>               the parsed entry: frontmatter and body
  compose <name>           the resolved prompt — base chain plus attached
                            skills — with its character count
  compose <name> --sections  the same prompt cut into its labelled pieces
                            (base chain, then each skill) — a reading aid;
                            the plain form is the exact spawn bytes
  new <name>                opens $EDITOR with a skeleton and saves it to
                            the user catalog
  delete <name>             removes a user entry (shipped seeds are never
                            deleted — a user file of the same name overrides)
  attach <workflow> <skill>  attaches a skill, copy-on-write: a shipped
                            workflow is copied into the user overlay first,
                            the seed is never modified
  detach <workflow> <skill>  reverses attach (same copy-on-write rule)
  export <name>        the entry as a portable bundle (agenty.export/v1, the
                       markdown inline); --out FILE writes it, stdout by default
  import FILE          validates a bundle and copy-writes it into the user
                       catalog; an existing name imports as "<name> (imported)",
                       never overwriting

Writes always land in ~/.config/agenty/{workflows,skills}/ — the share tree
is refreshed by install.sh and never edited in place.
See also: agenty skills <list|show|new|delete|validate>`
	}
	return `usage: agenty skills <list|show|new|delete|validate|export|import>

  list             the catalog: name, source (shipped|user), the extends
                   chain, description
  show <name>      the parsed entry: frontmatter and body
  new <name>       opens $EDITOR with a skeleton and saves it to the user
                   catalog
  delete <name>   removes a user entry (shipped seeds are never deleted)
  validate         consistency check — parse errors, missing extends/skill
                   references, unknown tool references, cycles; one line per
                   problem, exit 1
  export <name>    the entry as a portable bundle (agenty.export/v1, the
                   markdown inline); --out FILE writes it, stdout by default
  import FILE      validates a bundle and copy-writes it into the user
                   catalog; an existing name imports as "<name> (imported)",
                   never overwriting

Writes always land in ~/.config/agenty/{workflows,skills}/ — the share tree
is refreshed by install.sh and never edited in place.
See also: agenty workflows <list|show|compose|new|delete|attach|detach>`
}

func skillsUsage(family string) {
	fmt.Fprintln(os.Stderr, skillsUsageText(family))
	os.Exit(1)
}

// skillsMain dispatches `agenty skills`. Go-only subcommand — see the file
// header; the `return` in main.go's dispatch rides the LOCA-35 lesson.
func skillsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	if len(args) == 0 {
		skillsUsage("skills")
	}
	cat := skillsCatalogFromEnv()
	switch args[0] {
	case "list":
		if len(args) != 1 {
			skillsUsage("skills")
		}
		fmt.Println(skillsListText(cat, skillKindSkill))
	case "show":
		if len(args) != 2 {
			skillsUsage("skills")
		}
		out, err := skillsShowText(cat, skillKindSkill, args[1])
		if err != nil {
			skillsCliDie("skills", err)
		}
		fmt.Println(out)
	case "new":
		if len(args) != 2 {
			skillsUsage("skills")
		}
		skillsCmdNew(cat, "skills", skillKindSkill, args[1])
	case "delete":
		if len(args) != 2 {
			skillsUsage("skills")
		}
		out, err := skillsDeleteCore(cat, skillKindSkill, args[1])
		if err != nil {
			skillsCliDie("skills", err)
		}
		fmt.Println(out)
	case "validate":
		if len(args) != 1 {
			skillsUsage("skills")
		}
		out, ok := skillsValidateText(cat)
		fmt.Println(out)
		if !ok {
			os.Exit(1)
		}
	case "export":
		// LOCA-183: the bundle face — stdout by default (pipeable), --out
		// writes the file and reports where it landed.
		name, out, ok := exportSplitOut(args[1:])
		if !ok {
			skillsUsage("skills")
		}
		bundle, err := skillsExportBundle(cat, skillKindSkill, name)
		if err != nil {
			skillsCliDie("skills", err)
		}
		if out == "" {
			fmt.Println(string(bundle))
			return
		}
		if err := os.WriteFile(out, append(bundle, '\n'), 0o644); err != nil {
			skillsCliDie("skills", err)
		}
		fmt.Printf("exported skill %q → %s\n", name, out)
	case "import":
		if len(args) != 2 {
			skillsUsage("skills")
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			skillsCliDie("skills", err)
		}
		msg, err := skillsImportCore(cat, skillKindSkill, raw)
		if err != nil {
			skillsCliDie("skills", err)
		}
		fmt.Println(msg)
	default:
		skillsUsage("skills")
	}
}

// skillsCmdNew is the `new` verb's terminal wrapper: the editor branch needs
// a terminal (the cwPromptText precedent — a scripted `new` cannot interact
// with $EDITOR), and the editor itself is cwRunEditor's ($EDITOR → $VISUAL →
// vi, stdio inherited).
func skillsCmdNew(cat *skillCatalog, family, kind, name string) {
	if !cliuiStdoutTTY() {
		skillsCliDie(family, fmt.Errorf("new needs a terminal — $EDITOR cannot run from a pipe; run it interactively"))
	}
	out, err := skillsNewCore(cat, kind, name, cwRunEditor)
	if err != nil {
		skillsCliDie(family, err)
	}
	fmt.Println(out)
}

// ---------------------------------------------------------------------------
// list — the catalog table
// ---------------------------------------------------------------------------

// skillsListText renders one catalog kind as a table (NAME SOURCE EXTENDS
// SKILLS DESCRIPTION, utf8-aware padding like the agents CLI): the source
// badge (shipped|user), the extends chain (parent-first, "—" for none), the
// EFFECTIVE attachment count (an inheriting entry shows what it actually
// gets, rule 2) and the description truncated to one line. Parse problems
// are reported as red lines — a broken entry is visible, never silently
// dropped — and the note lines carry the design's lede: where writes land,
// what the share tree is.
func skillsListText(cat *skillCatalog, kind string) string {
	var problems []string
	entries := cat.skillsListEntries(kind, &problems)
	type row struct{ name, source, extends, skills, desc string }
	rows := make([]row, 0, len(entries))
	userCount := 0
	for _, name := range skillsSortedNames(entries) {
		doc := entries[name]
		eff, _ := skillsEffectiveAttachments(cat, kind, doc)
		if doc.Source == skillSourceUser {
			userCount++
		}
		rows = append(rows, row{
			name:    doc.Name,
			source:  doc.Source,
			extends: skillsExtendsChain(cat, kind, doc),
			skills:  fmt.Sprintf("%d", len(eff)),
			desc:    skillsTruncate(doc.Description, 60),
		})
	}
	cols := []string{"NAME", "SOURCE", "EXTENDS", "SKILLS", "DESCRIPTION"}
	w := make([]int, len(cols))
	for i, c := range cols {
		w[i] = utf8.RuneCountInString(c)
	}
	for _, r := range rows {
		for i, v := range []string{r.name, r.source, r.extends, r.skills, r.desc} {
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
	// table alignment is never at the mercy of an escape sequence (the
	// agents-CLI rule). The last column stays plain, so the line's
	// right-edge trim never eats a reset code.
	sourceCell := func(v string) string {
		cell := pad(v, w[1])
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
		b.WriteString(sourceCell(r.source))
		b.WriteString("  ")
		b.WriteString(pad(r.extends, w[2]))
		b.WriteString("  ")
		b.WriteString(pad(r.skills, w[3]))
		b.WriteString("  ")
		b.WriteString(r.desc)
		return strings.TrimRight(b.String(), " ")
	}
	var b strings.Builder
	// The header is padded to the column widths so every label sits over
	// its column; it stays plain (no source-badge colour on a header).
	hdr := pad(cols[0], w[0]) + "  " + pad(cols[1], w[1]) + "  " + pad(cols[2], w[2]) + "  " + pad(cols[3], w[3]) + "  " + pad(cols[4], w[4])
	b.WriteString(strings.TrimRight(hdr, " "))
	b.WriteString("\n")
	for _, r := range rows {
		b.WriteString(line(r))
		b.WriteString("\n")
	}
	for _, p := range problems {
		b.WriteString("\n" + red(p))
	}
	plural := kind + "s"
	userDir, seedDir := cat.skillsDirs(kind)
	var note string
	if userDir == "" {
		envVar := "AGENTY_WORKFLOWS_DIR"
		if kind == skillKindSkill {
			envVar = "AGENTY_SKILLS_DIR"
		}
		note = fmt.Sprintf("note: no user %s directory configured — the installer seeds ~/.config/agenty/%s/, or set $%s", plural, plural, envVar)
	} else {
		note = fmt.Sprintf("note: user %s catalog: %s — writes land here", plural, userDir)
		if seedDir != "" {
			note += fmt.Sprintf(" · shipped seeds: %s (read-only, refreshed by install.sh)", seedDir)
		}
		if userCount == 0 {
			note += fmt.Sprintf(" — no user entries yet; `agenty %s new <name>` creates one", plural)
		}
	}
	b.WriteString("\n" + dim(note))
	return strings.TrimRight(b.String(), "\n")
}

// skillsTruncate shortens s to max runes with an ellipsis — the description
// column is one line, never a paragraph.
func skillsTruncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

// skillsEffectiveAttachments walks the extends chain (child → parent) and
// returns the attachment list the entry actually composes with (rule 2: the
// first DECLARED list wins; no declaration anywhere = none) plus the name of
// the entry that declared it ("" when none did). A cycle or a broken
// reference yields no list — the CLI must not hang on a catalog validate
// would flag.
func skillsEffectiveAttachments(cat *skillCatalog, kind string, doc *skillDoc) ([]string, string) {
	seen := map[string]bool{}
	cur := doc
	for cur != nil {
		if len(cur.Skills) > 0 {
			return cur.Skills, cur.Name
		}
		if cur.Extends == "" || seen[cur.Name] {
			return nil, ""
		}
		seen[cur.Name] = true
		parent, err := cat.skillsResolve(kind, cur.Extends)
		if err != nil {
			return nil, ""
		}
		cur = parent
	}
	return nil, ""
}

// skillsExtendsChain renders the parent chain for the list's EXTENDS
// column: parent-first ("worker → single"), "—" for no parent.
func skillsExtendsChain(cat *skillCatalog, kind string, doc *skillDoc) string {
	if doc.Extends == "" {
		return "—"
	}
	var parts []string
	seen := map[string]bool{doc.Name: true}
	cur := doc
	for cur.Extends != "" {
		parts = append(parts, cur.Extends)
		seen[cur.Extends] = true
		parent, err := cat.skillsResolve(kind, cur.Extends)
		if err != nil || seen[parent.Name] {
			break
		}
		cur = parent
	}
	return strings.Join(parts, " → ")
}

// ---------------------------------------------------------------------------
// show — one parsed entry
// ---------------------------------------------------------------------------

// skillsShowText renders one entry the way the engine sees it: the
// frontmatter fields, the file it came from, and the body. An inheriting
// entry's skills line is marked "(inherited)" with the effective list —
// what the entry declares and what it composes with are different facts,
// and show states both.
func skillsShowText(cat *skillCatalog, kind, name string) (string, error) {
	doc, err := cat.skillsResolve(kind, name)
	if err != nil {
		return "", err
	}
	skl := "—"
	switch {
	case len(doc.Skills) > 0:
		skl = strings.Join(doc.Skills, ", ")
	case doc.Extends != "":
		eff, _ := skillsEffectiveAttachments(cat, kind, doc)
		if len(eff) > 0 {
			skl = "(inherited) " + strings.Join(eff, ", ")
		} else {
			skl = "(inherited) —"
		}
	}
	ext := doc.Extends
	if ext == "" {
		ext = "—"
	}
	desc := doc.Description
	if desc == "" {
		desc = "—"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "name:        %s\n", doc.Name)
	fmt.Fprintf(&b, "source:      %s\n", doc.Source)
	fmt.Fprintf(&b, "extends:     %s\n", ext)
	fmt.Fprintf(&b, "skills:      %s\n", skl)
	fmt.Fprintf(&b, "tools:       %s\n", skillsShowToolsText(doc))
	fmt.Fprintf(&b, "description: %s\n", desc)
	fmt.Fprintf(&b, "path:        %s\n", doc.Path)
	if doc.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", doc.Body)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// skillsShowToolsText renders the entry's declared tools (LOCA-166) with
// their resolution status — "—" when nothing is declared. Categories resolve
// through the effective category list (tools.json, else the shipped
// defaults); tool ids carry their registry status; anything else is reported
// as an unknown reference — show states the entry's tool requirements
// honestly, before validate runs.
func skillsShowToolsText(doc *skillDoc) string {
	if len(doc.Tools) == 0 {
		return "—"
	}
	cats := skillsEffectiveCategories(toolsConfDir())
	reg := toolsServerRegistry()
	servers := toolsServers(agentMcpServersFile(currentAgent()))
	parts := make([]string, 0, len(doc.Tools))
	for _, ref := range doc.Tools {
		parts = append(parts, skillsToolDeclText(ref, cats, reg, servers))
	}
	return strings.Join(parts, ", ")
}

// skillsToolDeclText is the pure renderer behind skillsShowToolsText: one
// declared reference → one "ref → status" fragment. A category resolves
// through its ordered list (the first tool whose MCP server is registered
// wins); a tool id reports its server's availability; anything else is
// unknown (what Validate() then refuses).
func skillsToolDeclText(ref string, cats map[string][]string, reg map[string]string, servers map[string]bool) string {
	if tools, ok := cats[ref]; ok {
		if len(tools) == 0 {
			return ref + " → unresolved (empty list)"
		}
		parts := make([]string, 0, len(tools))
		resolved := ""
		for _, id := range tools {
			server, known := reg[id]
			status := "unknown id"
			switch {
			case !known:
			case servers[server]:
				status = "ok"
			default:
				status = "missing"
			}
			parts = append(parts, id+": "+status)
			if status == "ok" && resolved == "" {
				resolved = id
			}
		}
		if resolved != "" {
			return ref + " → " + resolved + " (ok)"
		}
		return ref + " → unresolved (" + strings.Join(parts, ", ") + ")"
	}
	if server, known := reg[ref]; known {
		if servers[server] {
			return ref + " → ok"
		}
		return ref + " → server missing"
	}
	return ref + " → unknown"
}

// ---------------------------------------------------------------------------
// new / delete — the user catalog's write side
// ---------------------------------------------------------------------------

// skillsCheckName refuses the names that cannot name a catalog file: empty,
// path separators, leading "-" (a flag), the dot entries, and the ".md"
// suffix (the name is the file STEM — the engine appends ".md").
func skillsCheckName(name string) error {
	if name == "" {
		return fmt.Errorf("empty name")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("invalid name %q", name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("name %q must not contain path separators", name)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("name %q must not start with '-'", name)
	}
	if strings.HasSuffix(name, ".md") {
		return fmt.Errorf("name %q must not carry the .md suffix — the name is the file stem", name)
	}
	return nil
}

// skillsNewCore writes the skeleton for a new user entry, runs the editor
// on it, and re-parses what comes back. runEditor is a parameter (not a
// call to cwRunEditor) so the tests can stub it; the CLI passes the real
// one. An editor failure keeps the skeleton on disk and says where — the
// user's work in progress is never discarded by a failed editor.
func skillsNewCore(cat *skillCatalog, kind, name string, runEditor func(string) error) (string, error) {
	if err := skillsCheckName(name); err != nil {
		return "", err
	}
	userDir, seedDir := cat.skillsDirs(kind)
	if userDir == "" {
		return "", fmt.Errorf("no user %ss directory configured — nothing to write to", kind)
	}
	path := filepath.Join(userDir, name+".md")
	if isRegularFile(path) {
		return "", fmt.Errorf("a user entry already exists at %s — delete it first (agenty %ss delete %s) or choose another name", path, kind, name)
	}
	if seedDir != "" && isRegularFile(filepath.Join(seedDir, name+".md")) {
		return "", fmt.Errorf("name %q is taken by the shipped seed (%s/%s.md) — shipped seeds are read-only; choose another name", name, seedDir, name)
	}
	// The skeleton is minimal on purpose: the frontmatter parser rejects
	// unknown keys and full-line comments, so nothing but the two keys a
	// new entry is expected to fill in may appear here.
	skeleton := fmt.Sprintf("---\nname: %s\ndescription: TODO — one-line summary (shown by list and show)\n---\n\nWrite the %s body here — plain text; this is what the agent receives.\n", name, kind)
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(skeleton), 0o644); err != nil {
		return "", err
	}
	if runEditor != nil {
		if err := runEditor(path); err != nil {
			return "", fmt.Errorf("editor: %w — the skeleton is kept at %s", err, path)
		}
	}
	if _, err := skillsParseDoc(path, skillSourceUser); err != nil {
		return "", fmt.Errorf("the edited file does not parse — fix %s: %w", path, err)
	}
	return fmt.Sprintf("saved to %s", path), nil
}

// skillsDeleteCore removes a USER entry — shipped seeds are never deleted
// (the share tree belongs to install.sh); when the deleted entry was
// overriding a seed, the report says the seed is visible again.
func skillsDeleteCore(cat *skillCatalog, kind, name string) (string, error) {
	if err := skillsCheckName(name); err != nil {
		return "", err
	}
	userDir, seedDir := cat.skillsDirs(kind)
	if userDir == "" {
		return "", fmt.Errorf("no user %ss directory configured — nothing to delete from", kind)
	}
	path := filepath.Join(userDir, name+".md")
	if !isRegularFile(path) {
		if seedDir != "" && isRegularFile(filepath.Join(seedDir, name+".md")) {
			return "", fmt.Errorf("%q is a shipped seed (%s/%s.md) — shipped seeds are never deleted; a user file of the same name overrides it", name, seedDir, name)
		}
		return "", fmt.Errorf("no user entry %q at %s", name, path)
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	report := fmt.Sprintf("deleted %s", path)
	if seedDir != "" && isRegularFile(filepath.Join(seedDir, name+".md")) {
		report += " — the shipped seed is visible again"
	}
	return report, nil
}

// ---------------------------------------------------------------------------
// validate — the consistency report
// ---------------------------------------------------------------------------

// skillsValidateText renders the engine's Validate(): one line per problem
// (exit 1 downstream) or the ok line with the catalog's size (exit 0).
// The bool is the exit-code signal — the core never exits, the caller does.
func skillsValidateText(cat *skillCatalog) (string, bool) {
	problems := cat.Validate()
	if len(problems) == 0 {
		var dp []string
		wfs := cat.skillsListEntries(skillKindWorkflow, &dp)
		dps := cat.skillsListEntries(skillKindSkill, &dp)
		return fmt.Sprintf("%s: %d workflows, %d skills — no problems found", sage("ok"), len(wfs), len(dps)), true
	}
	var b strings.Builder
	for _, p := range problems {
		b.WriteString(red("problem: ") + p + "\n")
	}
	return strings.TrimRight(b.String(), "\n"), false
}

// ---------------------------------------------------------------------------
// frontmatter surgery — the one write path attach/detach share
// ---------------------------------------------------------------------------

// skillsSetSkillsList rewrites the `skills:` block of one catalog file's
// frontmatter and returns the new bytes — every byte OUTSIDE the block is
// preserved verbatim (the file's own formatting, comments and body are the
// user's). A file without frontmatter gets a minimal synthesized block; a
// file with an empty list loses the `skills:` key entirely (rule 2: an
// absent or empty list means inherit — keeping an empty block would say the
// same thing with more syntax, and an empty INLINE value would not parse).
func skillsSetSkillsList(raw []byte, name string, skills []string) ([]byte, error) {
	text := string(raw)
	lines := strings.Split(text, "\n")
	block := make([]string, 0, len(skills)+1)
	if len(skills) > 0 {
		block = append(block, "skills:")
		for _, s := range skills {
			block = append(block, "  - "+s)
		}
	}
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		// No frontmatter — synthesize a minimal block ahead of the body.
		// An empty list has nothing to record; the file stays as it is.
		if len(skills) == 0 {
			return raw, nil
		}
		var b strings.Builder
		b.WriteString("---\nname: " + name + "\n")
		b.WriteString(strings.Join(block, "\n"))
		b.WriteString("\n---\n\n" + text)
		return []byte(b.String()), nil
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r") == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, fmt.Errorf("%s: unterminated frontmatter — fix the file before editing it", name)
	}
	// Locate the skills: key line and its item block within the
	// frontmatter (the parser's own shape: the key, then "- item" lines,
	// blanks tolerated inside).
	keyIdx, lastIdx := -1, -1
	for i := 1; i < end; i++ {
		t := strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
		if keyIdx < 0 {
			if t == "skills:" || strings.HasPrefix(t, "skills:") {
				keyIdx = i
			}
			continue
		}
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "-") {
			lastIdx = i
			continue
		}
		break
	}
	var out []string
	if keyIdx >= 0 {
		hi := keyIdx
		if lastIdx > keyIdx {
			hi = lastIdx
		}
		out = make([]string, 0, len(lines)-hi+keyIdx+len(block))
		out = append(out, lines[:keyIdx]...)
		out = append(out, block...)
		out = append(out, lines[hi+1:]...)
		return []byte(strings.Join(out, "\n")), nil
	}
	// No skills: key — insert the block after the last frontmatter content
	// line (key order does not matter to the parser).
	ins := 1
	for i := end - 1; i >= 1; i-- {
		if strings.TrimSpace(strings.TrimRight(lines[i], "\r")) != "" {
			ins = i + 1
			break
		}
	}
	out = make([]string, 0, len(lines)+len(block))
	out = append(out, lines[:ins]...)
	out = append(out, block...)
	out = append(out, lines[ins:]...)
	return []byte(strings.Join(out, "\n")), nil
}
