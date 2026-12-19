package main

// LOCA-152 — watcher integration: the catalog-backed prompt resolution
// (docs/PLAN-skills-catalog.md §3.4, story LOCA-148).
//
// Two faces are pinned here:
//
//   - resolveCatalogPromptFile — the rotation watcher's chain
//     compose → legacy prompt file → builtin: a compose hit lands the
//     composed text (byte-identical to the rich production templates via the
//     LOCA-157 contract — pinned in catalog_seeds_test.go; this test pins
//     the mechanism, not the content) in the prompt file the spawn path
//     already consumes; a corrupted/missing/empty compose warns and falls
//     back; a machine without any catalog directory stays in silent legacy
//     mode (the parity harnesses' sandbox shape — no warning may leak into a
//     byte-compared watch.log).
//   - cwPromptBytes + the validator's PROMPT=workflow:<name> preservation
//     — custom watchers compose at spawn; a failed or empty compose is an
//     error, so the spawn is refused (logged, retried) and an empty prompt
//     never reaches a session.
//
// Hermetic: every case runs in a t.TempDir() sandbox (or the repo's own
// templates/ seeds, read-only) — no live catalog, no tmux, no network.
// Pinned by the "skills catalog watcher integration (LOCA-152)" section of
// tests/smoke.sh; red until the integration lands (TDD).

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// catalogPromptSeedsCatalog builds the catalog over the repo's shipped seed
// directories, resolved from this test file's own location (same trick as
// skillsSeedsCatalog in catalog_seeds_test.go — working-directory
// independent). No user dirs: the seeds compose exactly as shipped.
func catalogPromptSeedsCatalog(t *testing.T) *skillCatalog {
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

// catalogPromptUserCatalog builds a user-only catalog over two temp dirs.
func catalogPromptUserCatalog(t *testing.T) (string, string) {
	t.Helper()
	wf := filepath.Join(t.TempDir(), "workflows")
	sk := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sk, 0o755); err != nil {
		t.Fatal(err)
	}
	return wf, sk
}

// TestCatalogPromptComposeHit — acceptance criterion 1: the spawn sends the
// composed prompt. Whatever the seeds compose (byte-identity with the rich
// production templates is pinned in catalog_seeds_test.go) is what lands in
// the prompt file the spawn path consumes, and a successful compose never
// warns.
func TestCatalogPromptComposeHit(t *testing.T) {
	c := catalogPromptSeedsCatalog(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "prompt-pull.md")
	var warns []string
	got := resolveCatalogPromptFile(c, workflowPromptPull, missing, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	t.Cleanup(func() { os.Remove(got) })
	if len(warns) != 0 {
		t.Fatalf("compose hit must not warn, got %v", warns)
	}
	want, err := c.Compose(workflowPromptPull)
	if err != nil {
		t.Fatalf("Compose(%q): %v", workflowPromptPull, err)
	}
	b, err := os.ReadFile(got)
	if err != nil {
		t.Fatalf("resolved prompt file unreadable: %v", err)
	}
	if string(b) != want+"\n" {
		t.Fatalf("resolved prompt is not the composed worker prompt + newline (%s)",
			skillsFirstDiff(string(b), want+"\n"))
	}
	// The resume workflow resolves through the same chain the same way.
	got2 := resolveCatalogPromptFile(c, workflowPromptResume, missing, builtinContinuePrompt, func(string) {})
	t.Cleanup(func() { os.Remove(got2) })
	want2, err := c.Compose(workflowPromptResume)
	if err != nil {
		t.Fatalf("Compose(%q): %v", workflowPromptResume, err)
	}
	b2, _ := os.ReadFile(got2)
	if string(b2) != want2+"\n" {
		t.Fatalf("worker-resume did not compose to its composed prompt (%s)",
			skillsFirstDiff(string(b2), want2+"\n"))
	}
}

// TestCatalogPromptComposeErrorFallback — acceptance criterion 2: a
// corrupted workflow file triggers the fallback path with a warning. The
// legacy prompt file wins the fallback when it exists; without it the
// builtin temp file does (resolvePromptFile's mktemp mirror).
func TestCatalogPromptComposeErrorFallback(t *testing.T) {
	tmp := t.TempDir()
	userW, _ := catalogPromptUserCatalog(t)
	// Corrupted: an unknown frontmatter key is a parse error at compose time.
	if err := os.WriteFile(filepath.Join(userW, "worker.md"),
		[]byte("---\nname: worker\nskillz: nope\n---\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newSkillCatalog(userW, filepath.Join(tmp, "skills"), "", "")

	// (a) the legacy file exists → its path is the fallback, one warning
	// naming the workflow.
	legacy := filepath.Join(tmp, "prompt-pull.md")
	if err := os.WriteFile(legacy, []byte("legacy pull prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var warns []string
	got := resolveCatalogPromptFile(c, workflowPromptPull, legacy, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	if got != legacy {
		t.Fatalf("compose error must fall back to the legacy file, got %q", got)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], workflowPromptPull) {
		t.Fatalf("expected one warning naming the workflow, got %v", warns)
	}

	// (b) no legacy file → the builtin temp file, still warned.
	warns = nil
	missing := filepath.Join(tmp, "no-such-prompt.md")
	got2 := resolveCatalogPromptFile(c, workflowPromptPull, missing, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	t.Cleanup(func() { os.Remove(got2) })
	if len(warns) != 1 {
		t.Fatalf("expected one warning, got %v", warns)
	}
	b2, err := os.ReadFile(got2)
	if err != nil {
		t.Fatalf("builtin fallback file unreadable: %v", err)
	}
	if string(b2) != builtinPullPrompt+"\n" {
		t.Fatal("builtin fallback is not the builtin prompt + newline")
	}
}

// TestCatalogPromptEmptyComposeFallback — the fail-safe invariant's other
// face: a workflow that composes to the empty string (bodyless, no skills —
// the `single` shape) is a compose FAILURE for the spawn chain: warn, fall
// back, never hand the spawn path an empty prompt.
func TestCatalogPromptEmptyComposeFallback(t *testing.T) {
	userW, _ := catalogPromptUserCatalog(t)
	if err := os.WriteFile(filepath.Join(userW, "worker.md"),
		[]byte("---\nname: worker\ndescription: empty body\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newSkillCatalog(userW, "", "", "")
	tmp := t.TempDir()
	legacy := filepath.Join(tmp, "prompt-pull.md")
	if err := os.WriteFile(legacy, []byte("legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var warns []string
	got := resolveCatalogPromptFile(c, workflowPromptPull, legacy, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	if got != legacy {
		t.Fatalf("empty compose must fall back to the legacy file, got %q", got)
	}
	if len(warns) != 1 {
		t.Fatalf("empty compose must warn, got %v", warns)
	}
}

// TestCatalogPromptLegacyMode — a machine with NO catalog directory at all
// (a pre-LOCA-151 install, or a parity harness's sandbox HOME) is legacy
// mode: the resolver is silent (nothing is misconfigured) and behaves
// exactly like resolvePromptFile did — the legacy file when present, the
// builtin temp file when not. This is what keeps both parity harnesses
// byte-green: their Go runs never warn into a compared watch.log.
func TestCatalogPromptLegacyMode(t *testing.T) {
	c := newSkillCatalog("", "", "", "")
	tmp := t.TempDir()
	legacy := filepath.Join(tmp, "prompt-pull.md")
	if err := os.WriteFile(legacy, []byte("legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var warns []string
	got := resolveCatalogPromptFile(c, workflowPromptPull, legacy, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	if got != legacy {
		t.Fatalf("legacy mode must use the legacy file, got %q", got)
	}
	missing := filepath.Join(tmp, "no-such-prompt.md")
	got2 := resolveCatalogPromptFile(c, workflowPromptPull, missing, builtinPullPrompt, func(m string) { warns = append(warns, m) })
	t.Cleanup(func() { os.Remove(got2) })
	if len(warns) != 0 {
		t.Fatalf("legacy mode must never warn, got %v", warns)
	}
	b, _ := os.ReadFile(got2)
	if string(b) != builtinPullPrompt+"\n" {
		t.Fatal("legacy mode without a legacy file must fall back to the builtin temp file")
	}
}

// TestCatalogPromptNeverEmpty — acceptance criterion 4: no empty prompt is
// ever written or sent. Across every branch of the chain (compose hit,
// compose error, empty compose, legacy mode, legacy present, legacy missing,
// legacy present but EMPTY), the file the spawn path reads is never empty.
func TestCatalogPromptNeverEmpty(t *testing.T) {
	tmp := t.TempDir()
	_, userS := catalogPromptUserCatalog(t)
	corruptW, _ := catalogPromptUserCatalog(t)
	if err := os.WriteFile(filepath.Join(corruptW, "worker.md"),
		[]byte("---\nname: worker\nbogus: 1\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyW, _ := catalogPromptUserCatalog(t)
	if err := os.WriteFile(filepath.Join(emptyW, "worker.md"),
		[]byte("---\nname: worker\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyOK := filepath.Join(tmp, "legacy-ok.md")
	if err := os.WriteFile(legacyOK, []byte("legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyEmpty := filepath.Join(tmp, "legacy-empty.md")
	if err := os.WriteFile(legacyEmpty, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(tmp, "missing.md")

	cases := []struct {
		name     string
		cat      *skillCatalog
		legacy   string
		wantWarn bool
	}{
		{"compose hit", catalogPromptSeedsCatalog(t), missing, false},
		{"compose error, legacy present", newSkillCatalog(corruptW, userS, "", ""), legacyOK, true},
		{"compose error, legacy missing", newSkillCatalog(corruptW, userS, "", ""), missing, true},
		{"empty compose, legacy present", newSkillCatalog(emptyW, userS, "", ""), legacyOK, true},
		{"empty compose, legacy missing", newSkillCatalog(emptyW, userS, "", ""), missing, true},
		{"legacy mode, legacy present", newSkillCatalog("", "", "", ""), legacyOK, false},
		{"legacy mode, legacy missing", newSkillCatalog("", "", "", ""), missing, false},
		{"deployed catalog, empty legacy file", newSkillCatalog(corruptW, userS, "", ""), legacyEmpty, true},
		{"legacy mode, empty legacy file", newSkillCatalog("", "", "", ""), legacyEmpty, true},
	}
	for _, tc := range cases {
		var warns []string
		got := resolveCatalogPromptFile(tc.cat, workflowPromptPull, tc.legacy, builtinPullPrompt, func(m string) { warns = append(warns, m) })
		b, err := os.ReadFile(got)
		if err != nil {
			t.Fatalf("%s: resolved file unreadable: %v", tc.name, err)
		}
		if strings.TrimSpace(string(b)) == "" {
			t.Fatalf("%s: an empty prompt reached the spawn path (%q)", tc.name, got)
		}
		if tc.wantWarn && len(warns) == 0 {
			t.Fatalf("%s: expected a warning, got none", tc.name)
		}
		if !tc.wantWarn && len(warns) != 0 {
			t.Fatalf("%s: unexpected warnings %v", tc.name, warns)
		}
		if strings.HasPrefix(got, tmp) || strings.Contains(got, "legacy-") {
			// a temp file we created must not shadow the legacy fixtures
			os.Remove(got)
		}
	}
}

// TestCWWorkflowPromptValidate — acceptance criterion 3: the one validator
// preserves PROMPT=workflow:<name> verbatim (it is a catalog reference, not
// a path — the defDir-relative conversion must not touch it), while
// PROMPT=<path> keeps resolving exactly as before.
func TestCWWorkflowPromptValidate(t *testing.T) {
	dir := "/defs"
	d, reason := cwValidateVals("wx", map[string]string{
		"SCHEDULE": "6h", "DIR": "/tmp", "PROMPT": "workflow:worker",
	}, dir)
	if reason != "" {
		t.Fatalf("workflow reference must validate: %s", reason)
	}
	if d.Prompt != "workflow:worker" {
		t.Fatalf("PROMPT=workflow:worker must survive validation untouched, got %q", d.Prompt)
	}
	// the existing shapes are unchanged
	cases := []struct {
		prompt string // raw PROMPT value ("": omitted)
		want   string
	}{
		{"custom.txt", filepath.Join(dir, "custom.txt")},
		{"/abs/p.md", "/abs/p.md"},
		{"", filepath.Join(dir, "wx.prompt.md")},
	}
	for _, tc := range cases {
		vals := map[string]string{"SCHEDULE": "6h", "DIR": "/tmp"}
		if tc.prompt != "" {
			vals["PROMPT"] = tc.prompt
		}
		d, reason := cwValidateVals("wx", vals, dir)
		if reason != "" {
			t.Fatalf("PROMPT=%q: %s", tc.prompt, reason)
		}
		if d.Prompt != tc.want {
			t.Fatalf("PROMPT=%q → %q, want %q", tc.prompt, d.Prompt, tc.want)
		}
	}
}

// TestCWWorkflowPromptBytes — custom watchers resolve PROMPT=workflow:<name>
// through the catalog at spawn time: the composed bytes are what the spawn
// sends; a corrupted workflow, an empty compose or a missing prompt file are
// errors (the caller refuses the spawn — an empty prompt never reaches a
// session). PROMPT=<path> keeps reading the file, byte for byte.
func TestCWWorkflowPromptBytes(t *testing.T) {
	wfDir, skDir := catalogPromptUserCatalog(t)
	if err := os.WriteFile(filepath.Join(skDir, "rule.md"), []byte("RULE BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "worker.md"),
		[]byte("---\nname: worker\nskills:\n  - rule\n---\n\nBASE BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTY_WORKFLOWS_DIR", wfDir)
	t.Setenv("AGENTY_SKILLS_DIR", skDir)

	b, err := cwPromptBytes(cwDef{Prompt: "workflow:worker"})
	if err != nil {
		t.Fatalf("workflow reference: %v", err)
	}
	if string(b) != "BASE BODY\n\nRULE BODY" {
		t.Fatalf("composed bytes = %q, want the base body then the attached skill", b)
	}

	// corrupted workflow → error naming it
	if err := os.WriteFile(filepath.Join(wfDir, "worker.md"),
		[]byte("---\nname: worker\nbogus: 1\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cwPromptBytes(cwDef{Prompt: "workflow:worker"}); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Fatalf("corrupt workflow must error naming it, got %v", err)
	}

	// empty compose → error (never an empty prompt)
	if err := os.WriteFile(filepath.Join(wfDir, "worker.md"),
		[]byte("---\nname: worker\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cwPromptBytes(cwDef{Prompt: "workflow:worker"}); err == nil {
		t.Fatal("empty compose must be an error — an empty prompt never reaches a session")
	}

	// a path prompt reads the file, exactly as before
	pf := filepath.Join(t.TempDir(), "p.md")
	if err := os.WriteFile(pf, []byte("FILE BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	b2, err := cwPromptBytes(cwDef{Prompt: pf})
	if err != nil || string(b2) != "FILE BODY" {
		t.Fatalf("path prompt: bytes=%q err=%v", b2, err)
	}
	if _, err := cwPromptBytes(cwDef{Prompt: filepath.Join(t.TempDir(), "nope.md")}); err == nil {
		t.Fatal("missing prompt file must error")
	}
}
