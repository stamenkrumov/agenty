package main

// LOCA-154 — the panel faces of the skills & workflows catalog
// (docs/PLAN-skills-catalog.md §3.6, story LOCA-148; design reference: doop
// canvas MgQy45lKWS frames 47/48). The Workflows and Skills screens are
// faces over the LOCA-149 engine — the same lookup, the same Compose() bytes,
// the same copy-on-write rule the CLI's attach/detach use (LOCA-153) — so
// this file adds NO new catalog semantics: it exposes the engine's facts as
// JSON and routes the write side through the cores the CLI already pins.
//
// The routes (both muxes — the panel face and the ui face's Configure group):
//
//	GET    /api/workflows            the list (source, extends chain, effective skills)
//	GET    /api/workflows/{name}     one entry with its body
//	PUT    /api/workflows/{name}     edit — a shipped name writes the USER overlay
//	DELETE /api/workflows/{name}     remove a user entry (seeds are never deleted)
//	GET    /api/workflows/{name}/compose   the preview: joined text + labelled sections
//	POST   /api/workflows/{name}/attach    {"skill": "..."} — copy-on-write
//	POST   /api/workflows/{name}/detach    {"skill": "..."} — copy-on-write
//	GET    /api/skills[/{name}]       the catalog list / one entry (+ used_by, overlay note)
//	PUT    /api/skills/{name}         edit — same overlay rule
//	DELETE /api/skills/{name}         same rule
//
// Every route is requireAuth'd and every write jsonGuard'd (the panel's
// standing rule). Writes land in the USER catalog only: a PUT to a shipped
// name merges the edit over the seed and writes the user overlay — the seed
// file is never opened for writing, the same byte-identity the CLI's attach
// pins with a hash. The compose preview's section walker mirrors the
// engine's skillsAppend order exactly and is pinned byte-for-byte against
// Compose() in panel_skills_test.go — the preview may LABEL the sections,
// it may never re-order or re-join them.

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// skillsCatalogPanel resolves the catalog for the panel faces. It is a var —
// the one test seam in this file — so the unit tests can pin the handlers
// against a throwaway catalog (newSkillCatalog with explicit dirs); the
// engine itself is the frozen LOCA-149 code and stays untouched. Production
// always resolves from the environment, exactly like the CLI.
var skillsCatalogPanel = skillsCatalogFromEnv

// ---------------------------------------------------------------------------
// the write core — one path for both kinds, the CLI's refusal rules included
// ---------------------------------------------------------------------------

// skillsPutFields is the PUT payload: every field is a pointer, so "absent"
// (or JSON null) means KEEP the current value and an explicit value means
// SET it — an empty string clears description/extends/body, an empty list
// clears the declared skills (rule 2: an absent list means inherit).
type skillsPutFields struct {
	Description *string
	Extends     *string
	Skills      *[]string
	Body        *string
}

// skillsPutCore writes one catalog entry: the user file when one exists (or
// is being created), the USER overlay when the name resolves to a shipped
// seed — the seed's fields merged with the edit, the seed file itself never
// written. The written file is the canonical frontmatter shape (name,
// extends, description, skills block, body); the CLI's attach/detach keep
// their surgical byte-preservation because they edit ONE key of a file the
// user owns, a whole-entry PUT re-renders the entry the panel owns.
//
// Refusals happen before anything is written: the name must survive
// skillsCheckName (the CLI's rule), every referenced skill must exist in the
// skills catalog, the extends target must exist and the merged chain must
// not cycle back to the entry being written. Returns (where, path, entry,
// error) — where is "user catalog" or "user overlay".
func skillsPutCore(cat *skillCatalog, kind, name string, put skillsPutFields) (string, string, *skillDoc, error) {
	if err := skillsCheckName(name); err != nil {
		return "", "", nil, err
	}
	userDir, seedDir := cat.skillsDirs(kind)
	if userDir == "" {
		return "", "", nil, fmt.Errorf("no user %ss directory configured — nothing to write to", kind)
	}
	userPath := filepath.Join(userDir, name+".md")
	seedPath := ""
	if seedDir != "" {
		seedPath = filepath.Join(seedDir, name+".md")
	}
	userExists := isRegularFile(userPath)
	seedExists := seedPath != "" && isRegularFile(seedPath)

	// The base the edit merges over: the user file when one exists, the seed
	// when the name is shipped-only (the overlay case), nothing when the name
	// is new (a create).
	var base *skillDoc
	where := "user catalog"
	switch {
	case userExists:
		doc, err := skillsParseDoc(userPath, skillSourceUser)
		if err != nil {
			return "", "", nil, err
		}
		base = doc
	case seedExists:
		doc, err := skillsParseDoc(seedPath, skillSourceShipped)
		if err != nil {
			return "", "", nil, err
		}
		base = doc
		where = "user overlay"
	default:
		base = &skillDoc{Name: name}
	}

	description, extends, body := base.Description, base.Extends, base.Body
	skills := base.Skills
	if put.Description != nil {
		description = *put.Description
	}
	if put.Extends != nil {
		extends = *put.Extends
	}
	if put.Skills != nil {
		skills = *put.Skills
	}
	if put.Body != nil {
		body = *put.Body
	}

	// Refuse before writing: an unknown extends reference, an extends cycle
	// through the entry being written, an unknown skill attachment.
	if extends != "" {
		if _, err := cat.skillsResolve(kind, extends); err != nil {
			return "", "", nil, fmt.Errorf("%s '%s': extends '%s': %w", kind, name, extends, err)
		}
		seen := map[string]bool{name: true}
		cur := extends
		for cur != "" {
			if seen[cur] {
				return "", "", nil, fmt.Errorf("%s '%s': extends cycle: %s -> %s", kind, name, name, cur)
			}
			seen[cur] = true
			pdoc, err := cat.skillsResolve(kind, cur)
			if err != nil {
				return "", "", nil, fmt.Errorf("%s '%s': extends '%s': %w", kind, name, cur, err)
			}
			cur = pdoc.Extends
		}
	}
	for _, s := range skills {
		if _, err := cat.skillsResolve(skillKindSkill, s); err != nil {
			return "", "", nil, fmt.Errorf("%s '%s': skill '%s': %w", kind, name, s, err)
		}
	}

	content := renderCatalogFile(name, extends, description, skills, body)
	backup, err := writeAtomic(userPath, content)
	if err != nil {
		return "", "", nil, err
	}
	if backup != "" {
		logf("catalog write %s %s backup=%s", userPath, where, backup)
	} else {
		logf("catalog write %s %s", userPath, where)
	}
	doc, err := skillsParseDoc(userPath, skillSourceUser)
	if err != nil {
		return "", "", nil, fmt.Errorf("the written file does not parse — fix %s: %w", userPath, err)
	}
	return where, userPath, doc, nil
}

// renderCatalogFile renders the canonical file shape the parser owns: the
// frontmatter block (name always; extends/description/skills when set) and
// the body after it. A description or body carrying a " #" sequence would
// read as a comment to the parser — the format's own rule, not a new one.
func renderCatalogFile(name, extends, description string, skills []string, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + name + "\n")
	if extends != "" {
		b.WriteString("extends: " + extends + "\n")
	}
	if description != "" {
		b.WriteString("description: " + description + "\n")
	}
	if len(skills) > 0 {
		b.WriteString("skills:\n")
		for _, s := range skills {
			b.WriteString("  - " + s + "\n")
		}
	}
	b.WriteString("---\n")
	if body != "" {
		b.WriteString("\n" + body + "\n")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// the compose preview — the engine's order, with labels
// ---------------------------------------------------------------------------

// catalogSection is one labelled piece of a composed prompt: the preview
// shows the sections the way the frame reads them ("BASE — WORKER.MD", then
// each attached skill), while the JOIN of the bodies stays the engine's
// Compose() string byte for byte (pinned in panel_skills_test.go).
type catalogSection struct {
	Label string `json:"label"`
	Kind  string `json:"kind"` // "base" (workflow chain), "skill", or "pointers" (LOCA-167)
	Name  string `json:"name"` // the entry the body came from
	Body  string `json:"body"`
}

// skillsComposeSections walks a workflow's resolution the same way the
// engine's Compose does — chain parent-first (outermost body first), then
// each effective attachment resolved in order, empty bodies contributing
// nothing — and records each body with its label instead of joining them.
// Any error the engine would return (missing reference, cycle, parse) is
// returned here too: the preview never shows a half-resolved prompt. The
// strict pointer injection (LOCA-167) runs over the same context the engine
// builds, so the pointer blocks land as labelled sections in the same
// positions Compose puts them.
func skillsComposeSections(cat *skillCatalog, name string) ([]catalogSection, error) {
	vocab := skillsLoadToolVocab()
	ptrs := cat.skillsPointers(vocab)
	var secs []catalogSection
	if err := cat.skillsAppendSections(skillKindWorkflow, name, &secs, nil, vocab, ptrs); err != nil {
		return nil, err
	}
	return secs, nil
}

// skillsAppendSections mirrors skillsAppend (catalog_skills.go) line for
// line — same chain walk, same cycle rule, same effective-attachment rule
// (the first DECLARED list walking child → parent), same tool-reference
// check (LOCA-166), same pointer injection (LOCA-167), same recursion —
// with one addition: each piece is recorded as a catalogSection. A
// workflow-kind body labels "BASE — <NAME>.MD"; a skill-kind body
// (including the chain ancestors of an attached skill) labels "SKILL —
// <NAME>"; a pointer block labels "TOOL POINTERS — <NAME>".
func (c *skillCatalog) skillsAppendSections(kind, name string, secs *[]catalogSection, stack []string, vocab skillsToolVocab, ptrs *skillsPointers) error {
	key := kind + "/" + name
	for _, s := range stack {
		if s == key {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, stack...), key), " -> "))
		}
	}
	doc, err := c.skillsResolve(kind, name)
	if err != nil {
		return err
	}
	// Tool references (LOCA-166): the engine's check, mirrored — the
	// preview never shows a half-resolved prompt.
	if bad := skillsCheckToolRefs(vocab, doc); bad != "" {
		return fmt.Errorf("%s: unknown tool reference '%s' (not a known category or tool id)", key, bad)
	}
	stack = append(append([]string{}, stack...), key)

	// 1) the extends chain, resolved parent-first — the engine's own walk.
	chain := []*skillDoc{doc}
	chainKeys := []string{key}
	cur := doc
	for cur.Extends != "" {
		pk := kind + "/" + cur.Extends
		onChain := false
		for _, ck := range chainKeys {
			if ck == pk {
				onChain = true
				break
			}
		}
		if onChain {
			return fmt.Errorf("%s cycle detected: %s", kind,
				strings.Join(append(append([]string{}, chainKeys...), pk), " -> "))
		}
		parent, err := c.skillsResolve(kind, cur.Extends)
		if err != nil {
			return fmt.Errorf("%s: extends '%s': %w", key, cur.Extends, err)
		}
		// The parent's body composes into this entry, so its declarations
		// are checked too (LOCA-166, mirrored from the engine).
		if bad := skillsCheckToolRefs(vocab, parent); bad != "" {
			return fmt.Errorf("%s: extends '%s': unknown tool reference '%s' (not a known category or tool id)",
				key, cur.Extends, bad)
		}
		chain = append(chain, parent)
		chainKeys = append(chainKeys, pk)
		cur = parent
	}

	// 2) base bodies: outermost ancestor first, empty bodies skipped — with
	//    each entry's declared tool categories anchored at the end of its
	//    own section (LOCA-167), mirroring skillsAppend line for line.
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].Body != "" {
			kindName := "skill"
			label := "SKILL — " + strings.ToUpper(chain[i].Name)
			if kind == skillKindWorkflow {
				kindName = "base"
				label = "BASE — " + strings.ToUpper(chain[i].Name) + ".MD"
			}
			*secs = append(*secs, catalogSection{
				Label: label,
				Kind:  kindName,
				Name:  chain[i].Name,
				Body:  chain[i].Body,
			})
		}
		if block := ptrs.anchor(chain[i], kind, chain[i].Name); block != "" {
			*secs = append(*secs, catalogSection{
				Label: "TOOL POINTERS — " + strings.ToUpper(chain[i].Name),
				Kind:  "pointers",
				Name:  chain[i].Name,
				Body:  block,
			})
		}
	}

	// 3) effective attachments: the first declared list walking child →
	//    parent (rule 2), resolved in order.
	var attachments []string
	for _, d := range chain {
		if len(d.Skills) > 0 {
			attachments = d.Skills
			break
		}
	}
	for _, sk := range attachments {
		if err := c.skillsAppendSections(skillKindSkill, sk, secs, stack, vocab, ptrs); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// the views — what the screens render from
// ---------------------------------------------------------------------------

// skillsUsedBy maps every skill to the workflows that compose with it —
// walking each workflow's EFFECTIVE attachment list (rule 2: an inheriting
// workflow counts its parent's list), so "used by" answers the operator's
// actual question: what breaks if I edit this skill.
func skillsUsedBy(cat *skillCatalog) map[string][]string {
	out := map[string][]string{}
	problems := []string{}
	wfs := cat.skillsListEntries(skillKindWorkflow, &problems)
	for _, name := range skillsSortedNames(wfs) {
		eff, _ := skillsEffectiveAttachments(cat, skillKindWorkflow, wfs[name])
		for _, sk := range eff {
			out[sk] = append(out[sk], name)
		}
	}
	return out
}

// skillsOverlayNote is the Skills detail's honest line about the entry's
// place between the catalogs: a shipped entry says editing copies it into
// the user catalog as an overlay; an entry that overrides a seed says so
// and names the seed; a user-only entry has nothing to say.
func skillsOverlayNote(cat *skillCatalog, kind string, doc *skillDoc) string {
	userDir, seedDir := cat.skillsDirs(kind)
	if doc.Source == skillSourceShipped {
		if userDir == "" {
			return ""
		}
		return fmt.Sprintf("Editing this %s copies it into %s as your overlay — the seed stays untouched, and your copy can extend it instead of replacing it.", kind, userDir)
	}
	if doc.Source == skillSourceUser && seedDir != "" && isRegularFile(filepath.Join(seedDir, doc.Name+".md")) {
		return fmt.Sprintf("Your entry overrides the shipped seed at %s — deleting your file reveals the seed again.", filepath.Join(seedDir, doc.Name+".md"))
	}
	return ""
}

// skillsEntryView is one entry as the screens read it: the identity fields,
// the effective skill list (what composes) next to the declared one (what
// the file says), the overlay flag, and — with withBody — the body.
func skillsEntryView(cat *skillCatalog, kind string, doc *skillDoc, withBody bool) map[string]any {
	eff, _ := skillsEffectiveAttachments(cat, kind, doc)
	if eff == nil {
		eff = []string{}
	}
	declared := doc.Skills
	if declared == nil {
		declared = []string{}
	}
	// LOCA-166: the declared tools ride along in the entry JSON
	// (forward-compatible — the screens do not render it yet, plan §6).
	tools := doc.Tools
	if tools == nil {
		tools = []string{}
	}
	_, seedDir := cat.skillsDirs(kind)
	overlay := doc.Source == skillSourceUser && seedDir != "" &&
		isRegularFile(filepath.Join(seedDir, doc.Name+".md"))
	v := map[string]any{
		"name":            doc.Name,
		"source":          doc.Source,
		"extends":         doc.Extends,
		"extends_chain":   skillsExtendsChain(cat, kind, doc),
		"description":     doc.Description,
		"skills":          eff,
		"declared_skills": declared,
		"tools":           tools,
		"inherits":        len(doc.Skills) == 0 && doc.Extends != "",
		"overlay":         overlay,
		"path":            doc.Path,
	}
	if withBody {
		v["body"] = doc.Body
	}
	return v
}

// ---------------------------------------------------------------------------
// the handlers
// ---------------------------------------------------------------------------

// skillsListOut answers GET /api/workflows and GET /api/skills with the
// whole catalog of one kind: every entry in name order, the engine's own
// problems (parse errors, missing references, cycles) alongside, and — for
// the skills kind — each entry's used_by list.
func (p *panel) skillsListOut(w http.ResponseWriter, kind string) {
	cat := skillsCatalogPanel()
	problems := cat.Validate()
	scan := []string{}
	entries := cat.skillsListEntries(kind, &scan)
	var usedBy map[string][]string
	if kind == skillKindSkill {
		usedBy = skillsUsedBy(cat)
	}
	list := []map[string]any{}
	for _, name := range skillsSortedNames(entries) {
		v := skillsEntryView(cat, kind, entries[name], false)
		if kind == skillKindSkill {
			ub := usedBy[name]
			if ub == nil {
				ub = []string{}
			}
			v["used_by"] = ub
		}
		list = append(list, v)
	}
	key := "workflows"
	if kind == skillKindSkill {
		key = "skills"
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"kind":     kind,
		key:        list,
		"problems": problems,
	})
}

// skillsSingleOut answers GET /api/workflows/{name} and GET /api/skills/{name}
// with one entry and its body (plus the skills kind's used_by and the
// overlay note). An unknown name is a 404 naming the looked-in files — the
// engine's own error.
func (p *panel) skillsSingleOut(w http.ResponseWriter, r *http.Request, kind string) {
	cat := skillsCatalogPanel()
	name := r.PathValue("name")
	doc, err := cat.skillsResolve(kind, name)
	if err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return
	}
	v := skillsEntryView(cat, kind, doc, true)
	if kind == skillKindSkill {
		ub := skillsUsedBy(cat)[doc.Name]
		if ub == nil {
			ub = []string{}
		}
		v["used_by"] = ub
	}
	v["overlay_note"] = skillsOverlayNote(cat, kind, doc)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "entry": v})
}

func (p *panel) handleWorkflowsGet(w http.ResponseWriter, r *http.Request) {
	p.skillsListOut(w, skillKindWorkflow)
}

func (p *panel) handleSkillsGet(w http.ResponseWriter, r *http.Request) {
	p.skillsListOut(w, skillKindSkill)
}

func (p *panel) handleWorkflowGet(w http.ResponseWriter, r *http.Request) {
	p.skillsSingleOut(w, r, skillKindWorkflow)
}

func (p *panel) handleSkillGet(w http.ResponseWriter, r *http.Request) {
	p.skillsSingleOut(w, r, skillKindSkill)
}

// handleWorkflowCompose answers GET /api/workflows/{name}/compose with what
// a spawn would actually send: the engine's own joined text, the char count,
// the source, and the same text cut into the labelled sections the preview
// renders. The join is the engine's — the sections are a reading aid over
// it, pinned byte-identical in panel_skills_test.go.
func (p *panel) handleWorkflowCompose(w http.ResponseWriter, r *http.Request) {
	cat := skillsCatalogPanel()
	name := r.PathValue("name")
	doc, err := cat.skillsResolve(skillKindWorkflow, name)
	if err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return
	}
	secs, err := skillsComposeSections(cat, name)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	bodies := make([]string, 0, len(secs))
	for _, s := range secs {
		bodies = append(bodies, s.Body)
	}
	text := strings.Join(bodies, "\n\n")
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"name":     name,
		"source":   doc.Source,
		"chars":    utf8.RuneCountInString(text),
		"text":     text,
		"sections": secs,
	})
}

// skillsPutOut answers PUT /api/workflows/{name} and PUT /api/skills/{name}:
// the merged entry re-read from disk (the answer is the server's own
// document, never a client guess), the catalog the write landed in, and the
// path. A shipped name writes the user overlay; the seed stays untouched.
func (p *panel) skillsPutOut(w http.ResponseWriter, r *http.Request, kind string) {
	var body struct {
		Description *string   `json:"description"`
		Extends     *string   `json:"extends"`
		Skills      *[]string `json:"skills"`
		Body        *string   `json:"body"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	cat := skillsCatalogPanel()
	name := r.PathValue("name")
	where, path, doc, err := skillsPutCore(cat, kind, name, skillsPutFields{
		Description: body.Description,
		Extends:     body.Extends,
		Skills:      body.Skills,
		Body:        body.Body,
	})
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":    true,
		"where": where,
		"path":  path,
		"entry": skillsEntryView(cat, kind, doc, true),
	})
}

func (p *panel) handleWorkflowPut(w http.ResponseWriter, r *http.Request) {
	p.skillsPutOut(w, r, skillKindWorkflow)
}

func (p *panel) handleSkillPut(w http.ResponseWriter, r *http.Request) {
	p.skillsPutOut(w, r, skillKindSkill)
}

// skillsDeleteOut answers DELETE /api/workflows/{name} and
// DELETE /api/skills/{name} through the CLI's own core: a user entry goes,
// a shipped-only name refuses with the CLI's wording (seeds are never
// deleted; the share tree belongs to install.sh).
func (p *panel) skillsDeleteOut(w http.ResponseWriter, r *http.Request, kind string) {
	cat := skillsCatalogPanel()
	name := r.PathValue("name")
	report, err := skillsDeleteCore(cat, kind, name)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	logf("catalog delete kind=%s name=%s report=%q", kind, name, report)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "report": report})
}

func (p *panel) handleWorkflowDelete(w http.ResponseWriter, r *http.Request) {
	p.skillsDeleteOut(w, r, skillKindWorkflow)
}

func (p *panel) handleSkillDelete(w http.ResponseWriter, r *http.Request) {
	p.skillsDeleteOut(w, r, skillKindSkill)
}

// skillsAttachOut answers POST /api/workflows/{name}/attach and
// /detach through the CLI's own cores (workflowsAttachCore /
// workflowsDetachCore) — the copy-on-write rule, the effective-list
// materialization and the refusals are the CLI's, pinned by LOCA-153; the
// panel adds only the HTTP face and an audit line. An unknown workflow is
// a 404 before the core runs; a core refusal is a 400 naming the reason.
func (p *panel) skillsAttachOut(w http.ResponseWriter, r *http.Request, detach bool) {
	var body struct {
		Skill string `json:"skill"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Skill == "" {
		jsonError(w, http.StatusBadRequest, "a skill name is required")
		return
	}
	cat := skillsCatalogPanel()
	name := r.PathValue("name")
	if _, err := cat.skillsResolve(skillKindWorkflow, name); err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return
	}
	var (
		report string
		err    error
	)
	if detach {
		report, err = workflowsDetachCore(cat, name, body.Skill)
	} else {
		report, err = workflowsAttachCore(cat, name, body.Skill)
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	verb := "attached"
	if detach {
		verb = "detached"
	}
	logf("catalog %s workflow=%s skill=%s", verb, name, body.Skill)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "report": report})
}

func (p *panel) handleWorkflowAttach(w http.ResponseWriter, r *http.Request) {
	p.skillsAttachOut(w, r, false)
}

func (p *panel) handleWorkflowDetach(w http.ResponseWriter, r *http.Request) {
	p.skillsAttachOut(w, r, true)
}
