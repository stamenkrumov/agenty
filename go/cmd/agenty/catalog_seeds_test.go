package main

// LOCA-150 unit tests for the shipped catalog seeds
// (docs/PLAN-skills-catalog.md §3.2, story LOCA-148): the seeds split the
// two monolithic builtin prompts into templates/workflows/ +
// templates/skills/. The core contract is byte-identity —
// Compose("worker") == builtinPullPrompt and
// Compose("worker-resume") == builtinContinuePrompt, byte for byte. LOCA-156
// re-cut both oracle blobs into blank-line-separated paragraphs at the
// skill-span boundaries (watch.sh + prompts.go, re-extracted together), so
// the worker workflows attach the category skills — empty base body, the
// PLAN §3.2 intent — and the engine's blank-line join reproduces the
// builtins exactly. The category skills carry the mechanical extraction
// (7 spans shared byte-identically by both blobs, 4 spans that differ kept
// separate — byte-identity first, DRY second) and are pinned lossless by
// TestSkillsSeedsPartitionBuiltins; the attachment list itself is pinned
// by TestSkillsSeedsWorkerAttachesSkills. The suite-level contract is
// pinned by the "skills catalog seeds" section of tests/smoke.sh, which
// requires these named tests to pass.

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// skillsSeedsCatalog builds the catalog over the repo's shipped seed
// directories, resolved from this test file's own location (go/cmd/agenty →
// ../../../templates) so the test is independent of the working directory.
// No user dirs: the seeds compose exactly as shipped.
func skillsSeedsCatalog(t *testing.T) *skillCatalog {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	// go/cmd/agenty → repo root is three levels up.
	templates := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "templates")
	return newSkillCatalog("", "",
		filepath.Join(templates, "workflows"),
		filepath.Join(templates, "skills"))
}

// skillsFirstDiff reports the first byte where got and want diverge (with
// context), or the length difference when the prefixes agree — so a
// byte-identity failure is debuggable without dumping 7 KB of prompt.
func skillsFirstDiff(got, want string) string {
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			lo := max(0, i-20)
			hi := min(i+20, len(got))
			hiw := min(i+20, len(want))
			return fmt.Sprintf("first difference at byte %d: got %q, want %q",
				i, got[lo:hi], want[lo:hiw])
		}
	}
	if len(got) != len(want) {
		return fmt.Sprintf("prefixes equal; lengths %d vs %d", len(got), len(want))
	}
	return "identical"
}

// TestSkillsSeedsByteIdentity — the story's core contract (LOCA-150
// acceptance criterion 1): the composed worker workflows are byte-identical
// to the builtin prompts in prompts.go (the parity oracle, untouched).
func TestSkillsSeedsByteIdentity(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for _, tc := range []struct{ workflow, want string }{
		{"worker", builtinPullPrompt},
		{"worker-resume", builtinContinuePrompt},
	} {
		got, err := c.Compose(tc.workflow)
		if err != nil {
			t.Fatalf("Compose(%q): %v", tc.workflow, err)
		}
		if got != tc.want {
			t.Fatalf("Compose(%q) not byte-identical to the builtin — %s",
				tc.workflow, skillsFirstDiff(got, tc.want))
		}
	}
}

// TestSkillsSeedsSingleEmpty — acceptance criterion 2: `single` composes to
// the empty string (opt-in injection: nothing is sent until the user
// attaches skills); `maintenance` ships the same shape (named extension
// point, no attachments yet).
func TestSkillsSeedsSingleEmpty(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for _, name := range []string{"single", "maintenance"} {
		got, err := c.Compose(name)
		if err != nil {
			t.Fatalf("Compose(%q): %v", name, err)
		}
		if got != "" {
			t.Fatalf("Compose(%q) = %q, want the empty string", name, got)
		}
	}
}

// TestSkillsSeedsValidate — acceptance criterion 2: every seed file passes
// Validate() (no parse errors, no missing extends/skill references, no
// cycles). The seed set is self-contained by design (PLAN §3.2: no extends
// among the shipped seeds).
func TestSkillsSeedsValidate(t *testing.T) {
	c := skillsSeedsCatalog(t)
	if problems := c.Validate(); len(problems) > 0 {
		t.Fatalf("seeds do not validate: %s", strings.Join(problems, "; "))
	}
}

// skillsSeedOrders maps each worker workflow to the ordered skill spans
// that partition its builtin blob — the extraction map. The seven shared
// spans are byte-identical in both blobs (one skill each); the four spans
// that differ (the two adoption openings, the two session-end sections)
// are separate skills: byte-identity first, DRY second.
var skillsSeedOrders = map[string][]string{
	"worker": {"board-workflow", "git-flow", "mcp-hygiene", "design-tool",
		"docs-state", "operator-messages", "session-end-pull",
		"blocked-parking", "mutation-suspension"},
	"worker-resume": {"handoff", "git-flow", "mcp-hygiene", "design-tool",
		"docs-state", "operator-messages", "session-end-resume",
		"blocked-parking", "mutation-suspension"},
}

// TestSkillsSeedsPartitionBuiltins — the extraction is lossless: the
// ordered skill spans of each workflow, joined with the blank line that
// separates the re-cut oracle's paragraphs (LOCA-156; before the re-cut the
// spans were separated by a single space), reproduce the builtin exactly.
// This pins every seed skill file against the oracle — a dropped or
// mistyped sentence fails here even though Validate() stays green.
func TestSkillsSeedsPartitionBuiltins(t *testing.T) {
	c := skillsSeedsCatalog(t)
	want := map[string]string{
		"worker":        builtinPullPrompt,
		"worker-resume": builtinContinuePrompt,
	}
	for wf, skills := range skillsSeedOrders {
		var parts []string
		for _, sk := range skills {
			doc, err := c.skillsResolve(skillKindSkill, sk)
			if err != nil {
				t.Fatalf("%s: skill %q: %v", wf, sk, err)
			}
			parts = append(parts, doc.Body)
		}
		got := strings.Join(parts, "\n\n")
		if got != want[wf] {
			t.Fatalf("%s: skill spans do not partition the builtin — %s",
				wf, skillsFirstDiff(got, want[wf]))
		}
	}
}

// TestSkillsSeedsWorkerAttachesSkills — LOCA-156: the worker workflows
// attach their category skills, the PLAN §3.2 intent ("each section today =
// one skill ... attached to both workflows"). Before LOCA-156 the seeds
// shipped each blob as ONE section with no skills: the engine joins sections
// with a blank line and the oracle blobs contained no newlines, so attaching
// would have broken byte-identity — and the Workflows screen honestly read
// "no skills attached". The oracle re-cut (LOCA-156: the builtin blobs become
// blank-line-separated paragraphs at the span boundaries) makes the
// attachment possible: each worker workflow's base body is empty and the
// ordered skills carry the whole prompt, still byte-identical to the builtins.
func TestSkillsSeedsWorkerAttachesSkills(t *testing.T) {
	c := skillsSeedsCatalog(t)
	for _, wf := range []string{"worker", "worker-resume"} {
		want := skillsSeedOrders[wf]
		doc, err := c.skillsResolve(skillKindWorkflow, wf)
		if err != nil {
			t.Fatalf("resolve workflow %q: %v", wf, err)
		}
		if doc.Body != "" {
			t.Fatalf("%s: the base body must be empty — the attached skills "+
				"carry the whole prompt (byte-identity with the re-cut builtin)", wf)
		}
		if strings.Join(doc.Skills, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: attached skills = %v, want %v", wf, doc.Skills, want)
		}
	}
}
