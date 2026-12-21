package main

// LOCA-153 unit tests for the skills catalog CLI (docs/PLAN-skills-catalog.md
// §3.5, story LOCA-148). The CLI cores are pure — every test builds
// throwaway catalogs in t.TempDir() and pins the rendering and the write
// semantics: the list table (source badge, extends chain, effective skill
// counts), show/compose, the copy-on-write attach/detach with the shipped
// seed held byte-identical, new/delete through a stubbed editor, and the
// validate report. The suite-level contract is pinned by the "skills catalog
// CLI" section of tests/smoke.sh, which requires these named tests to pass.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// skillsCliPlain forces the colour gate off for the duration of a test:
// the assertions are on plain bytes, and the gate is a package var only
// tests assign (cliui.go's documented contract).
func skillsCliPlain(t *testing.T) {
	t.Helper()
	old := cliuiStdoutTTY
	cliuiStdoutTTY = func() bool { return false }
	t.Cleanup(func() { cliuiStdoutTTY = old })
}

// skillsCliFixture lays down the standard fixture catalog:
//   - shipped workflow "worker" with skills [board-workflow, git-flow]
//   - shipped workflow "single" (frontmatter only — the empty-compose shape)
//   - shipped skills board-workflow, git-flow, release-notes
//   - user workflow "review-session" extending worker, inheriting its list
//
// and returns the catalog plus the four dirs.
func skillsCliFixture(t *testing.T) (*skillCatalog, string, string, string, string) {
	t.Helper()
	uw, us, wf, sk := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	skillsWrite(t, wf, "worker", "---\nname: worker\ndescription: Task rotation\nskills:\n  - board-workflow\n  - git-flow\n---\n\nWORKER BODY\n")
	skillsWrite(t, wf, "single", "---\nname: single\ndescription: One session\n---\n")
	skillsWrite(t, uw, "review-session", "---\nname: review-session\nextends: worker\ndescription: Review session\n---\n\nREVIEW BODY\n")
	skillsWrite(t, sk, "board-workflow", "BOARD\n")
	skillsWrite(t, sk, "git-flow", "GIT\n")
	skillsWrite(t, sk, "release-notes", "REL\n")
	return newSkillCatalog(uw, us, wf, sk), uw, us, wf, sk
}

func TestSkillsCliUsage(t *testing.T) {
	wf := skillsUsageText("workflows")
	for _, want := range []string{
		"<list|show|compose|new|delete|attach|detach|export|import>",
		"agenty skills",
		"compose <name>",
		"attach <workflow> <skill>",
		"detach <workflow> <skill>",
		"export <name>",
		"import FILE",
	} {
		if !strings.Contains(wf, want) {
			t.Fatalf("workflows usage missing %q:\n%s", want, wf)
		}
	}
	sk := skillsUsageText("skills")
	for _, want := range []string{
		"<list|show|new|delete|validate|export|import>",
		"agenty workflows",
		"validate",
		"new <name>",
		"export <name>",
		"import FILE",
	} {
		if !strings.Contains(sk, want) {
			t.Fatalf("skills usage missing %q:\n%s", want, sk)
		}
	}
}

func TestSkillsCliListRenders(t *testing.T) {
	skillsCliPlain(t)
	cat, _, _, _, _ := skillsCliFixture(t)

	out := skillsListText(cat, skillKindWorkflow)
	for _, want := range []string{"worker", "shipped", "review-session", "user", "single", "Task rotation", "Review session"} {
		if !strings.Contains(out, want) {
			t.Fatalf("workflows list missing %q:\n%s", want, out)
		}
	}
	// The user row carries the extends chain and the INHERITED effective
	// count; the shipped rows carry their declared (2) and empty (0) counts.
	rows := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		for _, name := range []string{"worker", "single", "review-session"} {
			if strings.HasPrefix(line, name) {
				rows[name] = line
			}
		}
	}
	if r := rows["review-session"]; !strings.Contains(r, "user") || !strings.Contains(r, "worker") || !strings.Contains(r, " 2 ") {
		t.Fatalf("review-session row wrong (user source, worker chain, inherited count 2): %q", r)
	}
	if r := rows["worker"]; !strings.Contains(r, "shipped") || !strings.Contains(r, " 2 ") {
		t.Fatalf("worker row wrong: %q", r)
	}
	if r := rows["single"]; !strings.Contains(r, "shipped") || !strings.Contains(r, " 0 ") {
		t.Fatalf("single row wrong: %q", r)
	}

	// The skills list renders the same way, kind-scoped.
	out2 := skillsListText(cat, skillKindSkill)
	for _, want := range []string{"board-workflow", "release-notes", "shipped"} {
		if !strings.Contains(out2, want) {
			t.Fatalf("skills list missing %q:\n%s", want, out2)
		}
	}

	// An empty user catalog gets the guidance note.
	empty := newSkillCatalog(t.TempDir(), t.TempDir(), "", "")
	out3 := skillsListText(empty, skillKindWorkflow)
	if !strings.Contains(out3, "no user entries yet") {
		t.Fatalf("empty catalog must guide to `new`:\n%s", out3)
	}
}

func TestSkillsCliShowCompose(t *testing.T) {
	skillsCliPlain(t)
	cat, uw, _, _, _ := skillsCliFixture(t)

	show, err := skillsShowText(cat, skillKindWorkflow, "worker")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	for _, want := range []string{"worker", "shipped", "board-workflow, git-flow", "WORKER BODY", "Task rotation"} {
		if !strings.Contains(show, want) {
			t.Fatalf("show missing %q:\n%s", want, show)
		}
	}
	// The inheriting entry shows its effective list as inherited.
	showRS, err := skillsShowText(cat, skillKindWorkflow, "review-session")
	if err != nil || !strings.Contains(showRS, "(inherited)") || !strings.Contains(showRS, "board-workflow") {
		t.Fatalf("show review-session must mark the inherited list: %q, err %v", showRS, err)
	}
	if _, err := skillsShowText(cat, skillKindWorkflow, "nope"); err == nil ||
		!strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "nope.md") {
		t.Fatalf("unknown show must fail naming the looked-in file, got %v", err)
	}

	compose, err := workflowsComposeText(cat, "worker", false)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	for _, want := range []string{"WORKER BODY", "BOARD", "GIT", "chars", "workflow worker (shipped)"} {
		if !strings.Contains(compose, want) {
			t.Fatalf("compose missing %q:\n%s", want, compose)
		}
	}
	if _, err := workflowsComposeText(cat, "nope", false); err == nil {
		t.Fatal("compose of an unknown workflow must fail")
	}

	// LOCA-158: --sections cuts the SAME text into labelled pieces — the
	// base rule, each skill's rule, and a count line naming the sections; the
	// bodies are the compose bodies (the pin lives in panel_skills_test.go).
	composeSec, err := workflowsComposeText(cat, "worker", true)
	if err != nil {
		t.Fatalf("compose --sections: %v", err)
	}
	for _, want := range []string{"BASE — ", "SKILL — ", "WORKER BODY", "BOARD", "GIT", "sections", "workflow worker (shipped)"} {
		if !strings.Contains(composeSec, want) {
			t.Fatalf("compose --sections missing %q:\n%s", want, composeSec)
		}
	}

	// The empty-compose shape (frontmatter only — the `single` seed shape).
	skillsWrite(t, uw, "bare", "---\nname: bare\n---\n")
	emptyOut, err := workflowsComposeText(cat, "bare", false)
	if err != nil || !strings.Contains(emptyOut, "empty text") || !strings.Contains(emptyOut, "0 chars") {
		t.Fatalf("empty compose must note it and count zero: %q, err %v", emptyOut, err)
	}
	emptySec, err := workflowsComposeText(cat, "bare", true)
	if err != nil || !strings.Contains(emptySec, "empty text") || !strings.Contains(emptySec, "0 sections") {
		t.Fatalf("empty --sections must note it and count zero: %q, err %v", emptySec, err)
	}
}

func TestSkillsCliAttachOverlaySeedUntouched(t *testing.T) {
	skillsCliPlain(t)
	cat, uw, _, wf, sk := skillsCliFixture(t)
	seedPath := filepath.Join(wf, "worker.md")
	before, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}

	out, err := workflowsAttachCore(cat, "worker", "release-notes")
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if !strings.Contains(out, "user overlay") || !strings.Contains(out, "shipped seed untouched") {
		t.Fatalf("attach report must name the overlay and the untouched seed: %q", out)
	}
	after, err := os.ReadFile(seedPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the shipped seed must stay byte-identical (got %q, err %v)", after, err)
	}
	overlay := filepath.Join(uw, "worker.md")
	raw, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatalf("overlay not written: %v", err)
	}
	if !strings.Contains(string(raw), "board-workflow") || !strings.Contains(string(raw), "release-notes") {
		t.Fatalf("overlay must carry the full effective list: %q", raw)
	}
	text, err := cat.Compose("worker")
	if err != nil || !strings.Contains(text, "BOARD") || !strings.Contains(text, "REL") {
		t.Fatalf("compose after attach must include the new skill: %q, err %v", text, err)
	}

	// Attaching an already-attached skill changes nothing.
	out2, err := workflowsAttachCore(cat, "worker", "release-notes")
	if err != nil || !strings.Contains(out2, "already attached") {
		t.Fatalf("re-attach must report no change: %q, err %v", out2, err)
	}
	// An unknown skill is a config error naming it; nothing is written.
	if _, err := workflowsAttachCore(cat, "worker", "ghost-skill"); err == nil ||
		!strings.Contains(err.Error(), "not found") {
		t.Fatalf("attach of an unknown skill must fail, got %v", err)
	}
	// A user workflow attaches in place — "user catalog", not overlay.
	skillsWrite(t, uw, "mine", "---\nname: mine\n---\nMINE\n")
	out3, err := workflowsAttachCore(cat, "mine", "git-flow")
	if err != nil || !strings.Contains(out3, "user catalog") {
		t.Fatalf("attach to a user entry must report the user catalog: %q, err %v", out3, err)
	}
	// Attaching to an INHERITING workflow materializes the effective list —
	// the silent-loss trap (rule 2) must not eat the inherited skills.
	skillsWrite(t, sk, "extra", "EXTRA\n")
	skillsWrite(t, uw, "child", "---\nname: child\nextends: worker\n---\n\nCHILD\n")
	out4, err := workflowsAttachCore(cat, "child", "extra")
	if err != nil || !strings.Contains(out4, "inherited") {
		t.Fatalf("materializing an inherited list must be reported: %q, err %v", out4, err)
	}
	childRaw, err := os.ReadFile(filepath.Join(uw, "child.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"board-workflow", "git-flow", "release-notes", "extra"} {
		if !strings.Contains(string(childRaw), want) {
			t.Fatalf("materialized child list must carry %q: %q", want, childRaw)
		}
	}
}

func TestSkillsCliDetach(t *testing.T) {
	skillsCliPlain(t)
	cat, uw, _, wf, _ := skillsCliFixture(t)
	seedPath := filepath.Join(wf, "worker.md")
	before, _ := os.ReadFile(seedPath)

	// An INHERITING workflow materializes the effective list minus the
	// detached skill (never silently re-inherits the full parent list).
	skillsWrite(t, uw, "child", "---\nname: child\nextends: worker\n---\n\nCHILD\n")
	out3, err := workflowsDetachCore(cat, "child", "board-workflow")
	if err != nil {
		t.Fatalf("detach from an inheriting workflow: %v", err)
	}
	if !strings.Contains(out3, "inherited") {
		t.Fatalf("materializing an inherited list must be reported: %q", out3)
	}
	childRaw, _ := os.ReadFile(filepath.Join(uw, "child.md"))
	if strings.Contains(string(childRaw), "board-workflow") || !strings.Contains(string(childRaw), "git-flow") {
		t.Fatalf("child list must be the effective one minus the detached skill: %q", childRaw)
	}

	// Detaching the last INHERITED skill cannot stick — the format has no
	// empty list (rule 2) — so it is a refusal naming the parent.
	skillsWrite(t, wf, "parent1", "---\nname: parent1\nskills:\n  - git-flow\n---\n\nP1\n")
	skillsWrite(t, uw, "child2", "---\nname: child2\nextends: parent1\n---\n\nC2\n")
	if _, err := workflowsDetachCore(cat, "child2", "git-flow"); err == nil ||
		!strings.Contains(err.Error(), "parent1") {
		t.Fatalf("detach of the last inherited skill must refuse naming the parent, got %v", err)
	}

	// Detach straight from a shipped seed (no overlay yet): the report names
	// the overlay and the untouched seed, and detaching the seed's only skill
	// to empty removes the skills: key from the copy.
	skillsWrite(t, wf, "det", "---\nname: det\nskills:\n  - git-flow\n---\n\nDET\n")
	outDet, err := workflowsDetachCore(cat, "det", "git-flow")
	if err != nil {
		t.Fatalf("detach from a seed: %v", err)
	}
	if !strings.Contains(outDet, "user overlay") || !strings.Contains(outDet, "shipped seed untouched") {
		t.Fatalf("fresh-seed detach must name the overlay and the untouched seed: %q", outDet)
	}
	detRaw, _ := os.ReadFile(filepath.Join(uw, "det.md"))
	if strings.Contains(string(detRaw), "skills:") {
		t.Fatalf("detach-to-empty on a fresh seed must remove the skills: key: %q", detRaw)
	}

	// Declared list on a shipped workflow: attach creates the overlay (the
	// seed stays byte-identical), then detach edits the overlay — which now
	// resolves as a USER entry, so the report says "user catalog".
	outA, err := workflowsAttachCore(cat, "worker", "release-notes")
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if !strings.Contains(outA, "user overlay") || !strings.Contains(outA, "shipped seed untouched") {
		t.Fatalf("attach report must name the overlay and the untouched seed: %q", outA)
	}
	after, _ := os.ReadFile(seedPath)
	if string(after) != string(before) {
		t.Fatal("the shipped seed must stay byte-identical through attach/detach")
	}
	out, err := workflowsDetachCore(cat, "worker", "board-workflow")
	if err != nil {
		t.Fatalf("detach: %v", err)
	}
	if !strings.Contains(out, "user catalog") {
		t.Fatalf("detach on an existing overlay must report the user catalog: %q", out)
	}
	raw, _ := os.ReadFile(filepath.Join(uw, "worker.md"))
	if strings.Contains(string(raw), "board-workflow") || !strings.Contains(string(raw), "git-flow") || !strings.Contains(string(raw), "release-notes") {
		t.Fatalf("overlay list must be the effective one minus the detached skill: %q", raw)
	}

	// Detaching the LAST declared skill removes the skills: key entirely.
	if _, err := workflowsDetachCore(cat, "worker", "git-flow"); err != nil {
		t.Fatalf("detach git-flow: %v", err)
	}
	out2, err := workflowsDetachCore(cat, "worker", "release-notes")
	if err != nil {
		t.Fatalf("detach release-notes: %v", err)
	}
	if !strings.Contains(out2, "no attached skills") {
		t.Fatalf("detach-to-empty must report the empty state: %q", out2)
	}
	raw2, _ := os.ReadFile(filepath.Join(uw, "worker.md"))
	if strings.Contains(string(raw2), "skills:") {
		t.Fatalf("detach-to-empty must remove the skills: key: %q", raw2)
	}

	// Detaching a skill that is not attached is a refusal.
	if _, err := workflowsDetachCore(cat, "worker", "git-flow"); err == nil ||
		!strings.Contains(err.Error(), "not attached") {
		t.Fatalf("detach of an unattached skill must refuse, got %v", err)
	}
}

func TestSkillsCliNewDelete(t *testing.T) {
	skillsCliPlain(t)
	cat, _, us, _, sk := skillsCliFixture(t)

	// A stub editor that "edits" the skeleton's description.
	stub := func(path string) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out := strings.Replace(string(raw), "TODO — one-line summary (shown by list and show)", "Pinned skill", 1)
		return os.WriteFile(path, []byte(out), 0o644)
	}
	out, err := skillsNewCore(cat, skillKindSkill, "my-skill", stub)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if !strings.Contains(out, "saved to") || !strings.Contains(out, filepath.Join(us, "my-skill.md")) {
		t.Fatalf("new must report the saved path: %q", out)
	}
	doc, err := skillsParseDoc(filepath.Join(us, "my-skill.md"), skillSourceUser)
	if err != nil || doc.Description != "Pinned skill" {
		t.Fatalf("the edited file must parse with the stub's description: %+v, err %v", doc, err)
	}

	// An existing user entry, a shipped-seed name and malformed names refuse.
	if _, err := skillsNewCore(cat, skillKindSkill, "my-skill", stub); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("new over an existing entry must refuse, got %v", err)
	}
	skillsWrite(t, sk, "taken", "TAKEN\n")
	if _, err := skillsNewCore(cat, skillKindSkill, "taken", stub); err == nil ||
		!strings.Contains(err.Error(), "shipped seed") {
		t.Fatalf("new on a shipped name must refuse, got %v", err)
	}
	for _, bad := range []string{"", "a/b", "-x", "x.md", ".."} {
		if _, err := skillsNewCore(cat, skillKindSkill, bad, stub); err == nil {
			t.Fatalf("name %q must be refused", bad)
		}
	}

	// An editor failure keeps the skeleton on disk and says so.
	failEditor := func(path string) error { return fmt.Errorf("vi: not found") }
	if _, err := skillsNewCore(cat, skillKindSkill, "broken-edit", failEditor); err == nil ||
		!strings.Contains(err.Error(), "skeleton is kept") {
		t.Fatalf("editor failure must keep the skeleton and say so, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(us, "broken-edit.md")); err != nil {
		t.Fatalf("the skeleton must survive an editor failure: %v", err)
	}

	// Delete: a user entry goes; a shipped-only name refuses; an unknown
	// name refuses; a user entry overriding a seed restores the seed's view.
	out2, err := skillsDeleteCore(cat, skillKindSkill, "my-skill")
	if err != nil || !strings.Contains(out2, "deleted") {
		t.Fatalf("delete must report the removal: %q, err %v", out2, err)
	}
	if _, err := os.Stat(filepath.Join(us, "my-skill.md")); !os.IsNotExist(err) {
		t.Fatalf("the deleted file must be gone: %v", err)
	}
	if _, err := skillsDeleteCore(cat, skillKindSkill, "taken"); err == nil ||
		!strings.Contains(err.Error(), "shipped seed") {
		t.Fatalf("delete of a shipped-only name must refuse, got %v", err)
	}
	if _, err := skillsDeleteCore(cat, skillKindSkill, "ghost"); err == nil ||
		!strings.Contains(err.Error(), "no user entry") {
		t.Fatalf("delete of an unknown name must refuse, got %v", err)
	}
	skillsWrite(t, us, "taken", "---\nname: taken\n---\nU\n")
	out3, err := skillsDeleteCore(cat, skillKindSkill, "taken")
	if err != nil || !strings.Contains(out3, "visible again") {
		t.Fatalf("deleting an override must mention the seed returning: %q, err %v", out3, err)
	}
}

func TestSkillsCliValidateText(t *testing.T) {
	skillsCliPlain(t)
	cat, uw, us, _, _ := skillsCliFixture(t)

	text, ok := skillsValidateText(cat)
	if !ok || !strings.Contains(text, "ok") {
		t.Fatalf("a clean catalog must validate ok: %q, ok %v", text, ok)
	}

	// A missing extends reference and an extends cycle, each naming the file.
	skillsWrite(t, uw, "wf-miss", "---\nname: wf-miss\nextends: ghost\n---\n\nBROKEN\n")
	skillsWrite(t, us, "loop-a", "---\nname: loop-a\nextends: loop-b\n---\n\nA\n")
	skillsWrite(t, us, "loop-b", "---\nname: loop-b\nextends: loop-a\n---\n\nB\n")
	text2, ok2 := skillsValidateText(cat)
	if ok2 {
		t.Fatal("a broken catalog must not validate ok")
	}
	for _, want := range []string{"wf-miss.md", "not found", "loop-a.md", "cycle"} {
		if !strings.Contains(text2, want) {
			t.Fatalf("validate output missing %q:\n%s", want, text2)
		}
	}
}

// LOCA-166 (O1 of story LOCA-164): `show` carries the declared tools with
// their resolution status — "—" when nothing is declared, one rendered
// reference per declaration. Hermetic: a throwaway config dir (no tools.json
// → the shipped default categories); the wiring assertion is
// machine-independent (the fixture declares a category the defaults always
// carry), and the pure renderer pins every status shape exactly.
func TestSkillsCliShowToolsLine(t *testing.T) {
	skillsCliPlain(t)
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir())
	cat, uw, _, _, _ := skillsCliFixture(t)

	// No declarations → the line says so.
	show, err := skillsShowText(cat, skillKindWorkflow, "worker")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	toolsLine := ""
	for _, l := range strings.Split(show, "\n") {
		if strings.HasPrefix(l, "tools:") {
			toolsLine = strings.TrimSpace(strings.TrimPrefix(l, "tools:"))
		}
	}
	if toolsLine != "—" {
		t.Fatalf("an entry without declarations must show tools: —, got %q\n%s", toolsLine, show)
	}

	// A declared category renders as a resolved reference.
	skillsWrite(t, uw, "tk", "---\ntools:\n  - design\n---\nTK\n")
	show, err = skillsShowText(cat, skillKindWorkflow, "tk")
	if err != nil || !strings.Contains(show, "design →") {
		t.Fatalf("show must render the declared tool: %q err %v", show, err)
	}

	// The pure renderer pins the exact shapes (category / tool id / unknown).
	cats := skillsEffectiveCategories(t.TempDir())
	reg := map[string]string{"paca": "paca", "doop": "doop"}
	servers := map[string]bool{"doop": true}
	for ref, want := range map[string]string{
		"design":   "design → doop (ok)",
		"browser":  "browser → unresolved (empty list)",
		"paca":     "paca → server missing",
		"doop":     "doop → ok",
		"nonsense": "nonsense → unknown",
	} {
		if got := skillsToolDeclText(ref, cats, reg, servers); got != want {
			t.Fatalf("decl text %q: got %q want %q", ref, got, want)
		}
	}
	// A configured category with an unavailable tool reports the pair list.
	cats2 := map[string][]string{"design": {"doop"}}
	if got := skillsToolDeclText("design", cats2, reg, map[string]bool{}); got != "design → unresolved (doop: missing)" {
		t.Fatalf("unresolved category: got %q", got)
	}
}
