package main

// LOCA-277 (outcome 1 of story LOCA-273, docs/PLAN-bootstrap-autosetup.md
// §4.1): the bootstrap ANALYSIS CORE — the deterministic half of the project
// bootstrap capability. For one project it detects the stack from the
// project's own manifests, runs that stack's baseline prerequisite checklist,
// and answers per prerequisite: present / absent / present-but-not-enforced
// (a jest config with no coverage floor is NOT the same as no coverage
// tooling — the filed setup task must be able to say "wire it into the gate"
// rather than "install it"). A project that cannot state a gate — the
// linux-phone hardware-in-the-loop shape — gets the honest gate-less verdict;
// a profile that invents a gate the project cannot run is worse than an
// honest verdict.
//
// Detection is a small declarative table per stack in Go (the plan's
// "detection is a small declarative table per profile in Go"); the policy
// text that travels with filed tasks lives in the markdown baseline profiles
// (templates/baselines/<stack>.md, deployed beside the adapters) so the
// wording is editable without a rebuild — the adapters pattern. This file
// resolves the profile for the detected stack and records it in the state;
// it does not parse the profile (the filing side, LOCA-278, reads it).
//
// State: ~/.local/state/agenty/bootstrap/<slug>.json — last analysis,
// detected stack, gaps, filed task ids, baseline-met verdict. Idempotent:
// re-running refreshes the one file, never duplicates (the slug keys it;
// the task-filing dedupe covers the board side, LOCA-278).
//
// Hermetic by construction: every check reads only the analyzed project's
// tree (a bounded walk — generated and dependency trees are skipped) and
// writes only the state file under $HOME. No daemon, no board, no network.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The three answers a prerequisite can give. Only the non-present ones are
// gaps (the report lists what is missing or unenforced, never the satisfied
// prerequisites — the verdict carries the rest).
const (
	bsPresent     = "present"
	bsAbsent      = "absent"
	bsNotEnforced = "not-enforced"
)

// The verdicts. "gate-less" is the honest verdict for a project that cannot
// state a repo-wide gate (the shell/linux-phone shape); "unknown" is the
// honest verdict for a project whose stack the analysis cannot detect.
const (
	bsVerdictBaselineMet = "baseline-met"
	bsVerdictGaps        = "gaps"
	bsVerdictGateLess    = "gate-less"
	bsVerdictUnknown     = "unknown"
)

// bootstrapGap — one missing or unenforced prerequisite, with the detection
// evidence that makes the filed task actionable (LOCA-278 reads it).
type bootstrapGap struct {
	Prereq   string `json:"prereq"`
	Label    string `json:"label"`
	Status   string `json:"status"` // absent | not-enforced
	Evidence string `json:"evidence"`
}

// bootstrapState — the per-project state file's shape (§4.1). filed_tasks is
// empty until LOCA-278 files the setup tasks; the field exists now so the
// shape is stable across the outcome tasks.
type bootstrapState struct {
	Project    string         `json:"project"`
	Stack      string         `json:"stack"`
	Verdict    string         `json:"verdict"`
	Gaps       []bootstrapGap `json:"gaps"`
	Profile    string         `json:"profile,omitempty"`
	FiledTasks []string       `json:"filed_tasks"`
	AnalyzedAt string         `json:"analyzed_at"`
}

// bootstrapReport — the analysis result before the state shape (profile and
// timestamp are added by the CLI layer).
type bootstrapReport struct {
	Stack   string
	Verdict string
	Gaps    []bootstrapGap
}

// ---------------------------------------------------------------------------
// the project tree — one bounded walk per analysis
// ---------------------------------------------------------------------------

const (
	bsWalkCap    = 5000  // files walked; beyond this the analysis stops (bounded)
	bsContentCap = 65536 // bytes read per file for a content probe
)

// bsSkipDirs — generated and dependency trees: never source, always huge.
// (.git is skipped for the file list but read directly by the hook probes.)
var bsSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "build": true, "dist": true,
	"target": true, ".gradle": true, "__pycache__": true,
	".venv": true, "venv": true, "vendor": true,
}

// bsTree — the analyzed project's file list (relative, slash-separated) plus
// a per-file content cache so a probe never reads the same file twice.
type bsTree struct {
	root  string
	files []string
	set   map[string]bool
	cache map[string]string
}

func bsWalk(root string) *bsTree {
	t := &bsTree{root: root, set: map[string]bool{}, cache: map[string]string{}}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable entry is skipped, never fatal
		}
		if d.IsDir() {
			if bsSkipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if len(t.files) >= bsWalkCap {
			return fs.SkipAll
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		t.files = append(t.files, rel)
		t.set[rel] = true
		return nil
	})
	return t
}

// has — a file or directory at the relative path (direct stat, so skipped
// trees like .git are still reachable).
func (t *bsTree) has(rel string) bool {
	_, err := os.Stat(filepath.Join(t.root, filepath.FromSlash(rel)))
	return err == nil
}

// under — any file beneath the directory prefix.
func (t *bsTree) under(prefix string) bool {
	for _, f := range t.files {
		if strings.HasPrefix(f, prefix) {
			return true
		}
	}
	return false
}

// anySuffix — any file whose path ends with the suffix.
func (t *bsTree) anySuffix(sfx string) bool {
	for _, f := range t.files {
		if strings.HasSuffix(f, sfx) {
			return true
		}
	}
	return false
}

// anyBasePrefix — any file whose base name starts with the prefix.
func (t *bsTree) anyBasePrefix(prefix string) bool {
	for _, f := range t.files {
		if strings.HasPrefix(filepath.Base(f), prefix) {
			return true
		}
	}
	return false
}

// anyPathContains — any file whose path contains the substring (e.g. a
// *.test.* / *.spec.* test file, wherever it sits).
func (t *bsTree) anyPathContains(sub string) bool {
	for _, f := range t.files {
		if strings.Contains(f, sub) {
			return true
		}
	}
	return false
}

// anyName — any file whose base name contains the substring (case-insensitive).
func (t *bsTree) anyName(substr string) bool {
	sub := strings.ToLower(substr)
	for _, f := range t.files {
		if strings.Contains(strings.ToLower(filepath.Base(f)), sub) {
			return true
		}
	}
	return false
}

// readLower — the file's content, lowercased and capped, cached per path.
func (t *bsTree) readLower(rel string) (string, bool) {
	if c, ok := t.cache[rel]; ok {
		return c, true
	}
	b, err := os.ReadFile(filepath.Join(t.root, filepath.FromSlash(rel)))
	if err != nil {
		return "", false
	}
	if len(b) > bsContentCap {
		b = b[:bsContentCap]
	}
	s := strings.ToLower(string(b))
	t.cache[rel] = s
	return s, true
}

// content — the file at rel contains the substring (case-insensitive).
func (t *bsTree) content(rel, sub string) bool {
	s, ok := t.readLower(rel)
	return ok && strings.Contains(s, strings.ToLower(sub))
}

// anyContentUnder — any file beneath the prefix contains the substring.
func (t *bsTree) anyContentUnder(prefix, sub string) bool {
	low := strings.ToLower(sub)
	for _, f := range t.files {
		if !strings.HasPrefix(f, prefix) {
			continue
		}
		if s, ok := t.readLower(f); ok && strings.Contains(s, low) {
			return true
		}
	}
	return false
}

// anyContentSuffix — any file whose path ends with the suffix contains the
// substring (e.g. any *_test.go containing "architecture").
func (t *bsTree) anyContentSuffix(sfx, sub string) bool {
	low := strings.ToLower(sub)
	for _, f := range t.files {
		if !strings.HasSuffix(f, sfx) {
			continue
		}
		if s, ok := t.readLower(f); ok && strings.Contains(s, low) {
			return true
		}
	}
	return false
}

// exec — the file exists and carries an executable bit.
func (t *bsTree) exec(rel string) bool {
	st, err := os.Stat(filepath.Join(t.root, filepath.FromSlash(rel)))
	return err == nil && st.Mode().Perm()&0111 != 0
}

// gitConfigHas — the local git config contains the substring (the
// core.hooksPath wiring check).
func (t *bsTree) gitConfigHas(sub string) bool {
	return t.content(".git/config", sub)
}

// anyFileContains — any walked file contains the substring (case-insensitive);
// used for the shell profile's shellcheck check, where the reference can live
// in any script or config.
func (t *bsTree) anyFileContains(sub string) bool {
	low := strings.ToLower(sub)
	for _, f := range t.files {
		if s, ok := t.readLower(f); ok && strings.Contains(s, low) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// the prerequisite table — one declarative entry per checklist item
// ---------------------------------------------------------------------------

// bootstrapPrereq — one checklist item of a stack's baseline profile.
// present answers "is the tooling/vehicle there"; enforced (nil = binary,
// present ⇒ enforced) answers "is it wired into the gate". evidence is the
// noun phrase the gap renders: absent → "no <evidence> found", not-enforced
// → "<evidence> present but not enforced".
type bootstrapPrereq struct {
	id       string
	label    string
	evidence string
	present  func(*bsTree) bool
	enforced func(*bsTree) bool
}

// Shared probes across stacks.

func bsHookPresent(t *bsTree) bool {
	return t.has(".githooks/pre-commit") || t.has(".husky/pre-commit") || t.has(".git/hooks/pre-commit")
}

// bsHookEnforced — the hook is executable, or core.hooksPath points at it.
// A hook file that exists but is not executable/wired is present-but-not-
// enforced: git will not run it.
func bsHookEnforced(t *bsTree) bool {
	return t.exec(".githooks/pre-commit") || t.exec(".husky/pre-commit") ||
		t.exec(".git/hooks/pre-commit") || t.gitConfigHas("hooksPath")
}

func bsE2EPresent(t *bsTree) bool {
	return t.has("playwright.config.js") || t.has("playwright.config.ts") ||
		t.has("playwright.config.mjs") || t.anyName("cypress.config") || t.under("e2e/")
}

// bsE2EEnforced — a smoke lane exists (the plan's "a Playwright config
// exists but no smoke lane" is the not-enforced case).
func bsE2EEnforced(t *bsTree) bool {
	if t.content("package.json", "smoke") {
		return true
	}
	for _, c := range []string{"playwright.config.js", "playwright.config.ts", "playwright.config.mjs"} {
		if t.has(c) && t.content(c, "smoke") {
			return true
		}
	}
	return false
}

// bsArtifactsPresent — a guard that asserts the build artifact: a test under
// src/test/ or a *guard* script carrying a jvm artifact marker (Start-Class
// manifest, drift-guard, bootJar, single-jar).
func bsArtifactsPresent(t *bsTree) bool {
	markers := []string{"start-class", "drift-guard", "bootjar", "single-jar"}
	for _, m := range markers {
		if t.anyContentUnder("src/test/", m) {
			return true
		}
	}
	for _, f := range t.files {
		if !strings.Contains(strings.ToLower(filepath.Base(f)), "guard") {
			continue
		}
		s, ok := t.readLower(f)
		if !ok {
			continue
		}
		for _, m := range markers {
			if strings.Contains(s, m) {
				return true
			}
		}
	}
	return false
}

// bsShellGatePresent — the linux-phone shape's honest gate question: is
// there a test or smoke harness at all?
func bsShellGatePresent(t *bsTree) bool {
	for _, f := range t.files {
		if !strings.HasSuffix(f, ".sh") {
			continue
		}
		base := strings.ToLower(filepath.Base(f))
		if strings.Contains(base, "test") || strings.Contains(base, "smoke") || strings.HasPrefix(f, "tests/") {
			return true
		}
	}
	return false
}

func bsShellTestsPresent(t *bsTree) bool {
	for _, f := range t.files {
		if !strings.HasSuffix(f, ".sh") {
			continue
		}
		base := filepath.Base(f)
		if strings.HasSuffix(base, "_test.sh") || strings.HasPrefix(base, "test_") || strings.HasPrefix(f, "tests/") {
			return true
		}
	}
	return false
}

// bsShellEvidencePresent — the evidence discipline pinned in the project's
// own instructions (the honest substitute for a machine gate).
func bsShellEvidencePresent(t *bsTree) bool {
	for _, rel := range []string{"AGENTS.md", "CLAUDE.md", "README.md"} {
		if t.content(rel, "evidence") || t.content(rel, "gate") {
			return true
		}
	}
	return false
}

// bsRunnableFile — the files a linter would actually be invoked from: shell
// scripts, makefiles, CI/hook configs. Docs (.md) and other prose never run
// a command, so a mention there is not a setup.
func bsRunnableFile(rel string) bool {
	base := filepath.Base(rel)
	if base == "Makefile" || strings.HasSuffix(base, ".mk") {
		return true
	}
	switch filepath.Ext(base) {
	case ".sh", ".yml", ".yaml":
		return true
	}
	return false
}

// bsShellcheckPresent — shellcheck is actually set up: a .shellcheckrc
// config, or shellcheck invoked from a runnable file. A bare `# shellcheck
// disable=` directive comment or a prose mention (a plan document, a README)
// is NOT a setup — counting it would call a project that never runs
// shellcheck "baseline-met", the one dishonesty this analysis must not carry.
func bsShellcheckPresent(t *bsTree) bool {
	if t.has(".shellcheckrc") {
		return true
	}
	for _, f := range t.files {
		if !bsRunnableFile(f) {
			continue
		}
		s, ok := t.readLower(f)
		if !ok {
			continue
		}
		for _, line := range strings.Split(s, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue // a directive comment, not an invocation
			}
			if strings.Contains(trimmed, "shellcheck") {
				return true
			}
		}
	}
	return false
}

// bsGradlePrereqs — the jvm/gradle profile (the fleet's gate of record:
// ./gradlew clean build; plan §2.1 items 1–11).
func bsGradlePrereqs() []bootstrapPrereq {
	build := func(t *bsTree, sub string) bool {
		return t.content("build.gradle", sub) || t.content("build.gradle.kts", sub)
	}
	return []bootstrapPrereq{
		{id: "gate", label: "Gate command wired", evidence: "gradle wrapper (gradlew)",
			present: func(t *bsTree) bool { return t.has("gradlew") }},
		{id: "unit-tests", label: "Unit tests", evidence: "unit test sources",
			present: func(t *bsTree) bool {
				return t.under("src/test/") || t.anySuffix("Test.java") || t.anySuffix("Test.kt")
			}},
		{id: "coverage", label: "Coverage floor", evidence: "jacoco coverage config",
			present: func(t *bsTree) bool { return build(t, "jacoco") },
			enforced: func(t *bsTree) bool {
				return build(t, "verification") || build(t, "violations") || build(t, "coveredPercentage")
			}},
		{id: "lint", label: "Lint", evidence: "lint tooling",
			present: func(t *bsTree) bool {
				return t.has("config/checkstyle/checkstyle.xml") || t.under("config/pmd/") ||
					t.under("config/spotbugs/") || build(t, "checkstyle") || build(t, "spotbugs") || build(t, "pmd")
			},
			enforced: func(t *bsTree) bool {
				return build(t, "checkstyle") || build(t, "spotbugs") || build(t, "pmd")
			}},
		{id: "arch-tests", label: "Architecture tests", evidence: "architecture tests",
			present: func(t *bsTree) bool {
				return t.anyName("ArchitectureTest") || t.anyContentUnder("src/test/", "archunit")
			}},
		{id: "hook", label: "Pre-commit hook", evidence: "pre-commit hook",
			present: bsHookPresent, enforced: bsHookEnforced},
		{id: "e2e", label: "E2E setup", evidence: "e2e setup",
			present: bsE2EPresent, enforced: bsE2EEnforced},
		{id: "deps", label: "Dependency scanning", evidence: "dependency scanning",
			present: func(t *bsTree) bool {
				return build(t, "owasp") || build(t, "dependency-check") || build(t, "retirejs") || t.has(".snyk")
			}},
		{id: "artifacts", label: "Artifact guards", evidence: "artifact guards",
			present: bsArtifactsPresent},
		{id: "version", label: "Version single-sourcing", evidence: "single-sourced version",
			present: func(t *bsTree) bool {
				return t.has("VERSION") || build(t, "version =") || build(t, "version=") || build(t, "version \"")
			}},
	}
}

// bsNpmPrereqs — the npm/Angular profile.
func bsNpmPrereqs() []bootstrapPrereq {
	pkg := func(t *bsTree, sub string) bool { return t.content("package.json", sub) }
	threshold := func(t *bsTree) bool {
		if pkg(t, "coverageThreshold") || pkg(t, "thresholds") {
			return true
		}
		for _, f := range t.files {
			base := strings.ToLower(filepath.Base(f))
			if !strings.Contains(base, "jest.config") && !strings.Contains(base, "vitest.config") {
				continue
			}
			if s, ok := t.readLower(f); ok &&
				(strings.Contains(s, "coverageThreshold") || strings.Contains(s, "thresholds")) {
				return true
			}
		}
		return false
	}
	return []bootstrapPrereq{
		{id: "gate", label: "Gate command wired", evidence: "npm gate script (test/build)",
			present: func(t *bsTree) bool {
				return t.has("package.json") && (pkg(t, "\"test\":") || pkg(t, "\"build\":"))
			}},
		{id: "unit-tests", label: "Unit tests", evidence: "unit test files",
			present: func(t *bsTree) bool {
				return t.anyPathContains(".test.") || t.anyPathContains(".spec.") ||
					t.under("__tests__/") || t.under("test/")
			}},
		{id: "coverage", label: "Coverage floor", evidence: "coverage tooling with a floor",
			present: func(t *bsTree) bool {
				return t.anyName("jest.config") || t.anyName("vitest.config") || pkg(t, "jest") || pkg(t, "vitest")
			},
			enforced: threshold},
		{id: "lint", label: "Lint", evidence: "eslint tooling",
			present: func(t *bsTree) bool {
				return t.anyName(".eslintrc") || t.anyName("eslint.config") || t.anyName(".stylelintrc") || pkg(t, "eslint")
			},
			enforced: func(t *bsTree) bool { return pkg(t, "\"lint\":") }},
		{id: "arch-tests", label: "Architecture tests", evidence: "architecture config",
			present: func(t *bsTree) bool { return t.anyName("architecture") }},
		{id: "hook", label: "Pre-commit hook", evidence: "pre-commit hook",
			present: bsHookPresent, enforced: bsHookEnforced},
		{id: "e2e", label: "E2E setup", evidence: "e2e setup",
			present: bsE2EPresent, enforced: bsE2EEnforced},
		{id: "deps", label: "Dependency scanning", evidence: "dependency audit",
			present: func(t *bsTree) bool {
				return pkg(t, "\"audit\":") || t.has(".snyk") || t.anyName("retire")
			}},
		{id: "version", label: "Version single-sourcing", evidence: "single-sourced version",
			present: func(t *bsTree) bool {
				return t.has("VERSION") || pkg(t, "\"version\":")
			}},
	}
}

// bsGoPrereqs — the Go profile.
func bsGoPrereqs() []bootstrapPrereq {
	mk := func(t *bsTree, sub string) bool { return t.content("Makefile", sub) }
	return []bootstrapPrereq{
		{id: "gate", label: "Gate command wired", evidence: "go module",
			present: func(t *bsTree) bool { return t.has("go.mod") }},
		{id: "unit-tests", label: "Unit tests", evidence: "go test files",
			present: func(t *bsTree) bool { return t.anySuffix("_test.go") }},
		{id: "coverage", label: "Coverage floor", evidence: "coverage wiring with a floor",
			present:  func(t *bsTree) bool { return mk(t, "cover") },
			enforced: func(t *bsTree) bool { return mk(t, "threshold") || mk(t, "fail_under") || mk(t, "fail") }},
		{id: "lint", label: "Lint", evidence: "golangci/vet wiring",
			present: func(t *bsTree) bool {
				return t.has(".golangci.yml") || t.has(".golangci.yaml") || mk(t, "golangci") || mk(t, "vet")
			},
			enforced: func(t *bsTree) bool { return mk(t, "golangci") || mk(t, "vet") }},
		{id: "arch-tests", label: "Architecture tests", evidence: "architecture tests",
			present: func(t *bsTree) bool { return t.anyContentSuffix("_test.go", "architecture") }},
		{id: "hook", label: "Pre-commit hook", evidence: "pre-commit hook",
			present: bsHookPresent, enforced: bsHookEnforced},
		{id: "e2e", label: "E2E setup", evidence: "e2e setup",
			present:  func(t *bsTree) bool { return t.under("e2e/") || t.anySuffix("_e2e_test.go") },
			enforced: func(t *bsTree) bool { return mk(t, "smoke") || t.content("package.json", "smoke") }},
		{id: "deps", label: "Dependency scanning", evidence: "dependency scanning",
			present: func(t *bsTree) bool {
				return mk(t, "govulncheck") || mk(t, "nancy") || mk(t, "dep-check")
			}},
		{id: "version", label: "Version single-sourcing", evidence: "single-sourced version",
			present: func(t *bsTree) bool { return t.has("VERSION") }},
	}
}

// bsPipPrereqs — the pip profile.
func bsPipPrereqs() []bootstrapPrereq {
	pp := func(t *bsTree, sub string) bool { return t.content("pyproject.toml", sub) }
	mk := func(t *bsTree, sub string) bool { return t.content("Makefile", sub) }
	return []bootstrapPrereq{
		{id: "gate", label: "Gate command wired", evidence: "pytest gate config",
			present: func(t *bsTree) bool {
				return t.has("pytest.ini") || t.has("tox.ini") || pp(t, "pytest") ||
					mk(t, "pytest") || t.content("setup.cfg", "pytest")
			}},
		{id: "unit-tests", label: "Unit tests", evidence: "test files",
			present: func(t *bsTree) bool {
				return t.under("tests/") || t.anySuffix("_test.py") || t.anyBasePrefix("test_")
			}},
		{id: "coverage", label: "Coverage floor", evidence: "coverage config with a floor",
			present: func(t *bsTree) bool {
				return pp(t, "[tool.coverage") || t.has(".coveragerc") || mk(t, "coverage")
			},
			enforced: func(t *bsTree) bool {
				return pp(t, "fail_under") || pp(t, "fail-under") || mk(t, "fail_under")
			}},
		{id: "lint", label: "Lint", evidence: "lint tooling",
			present: func(t *bsTree) bool {
				return t.has(".flake8") || t.anyName("ruff.toml") || pp(t, "[tool.ruff") || pp(t, "[tool.flake8")
			},
			enforced: func(t *bsTree) bool { return mk(t, "ruff") || mk(t, "flake8") }},
		{id: "hook", label: "Pre-commit hook", evidence: "pre-commit hook",
			present: bsHookPresent, enforced: bsHookEnforced},
		{id: "e2e", label: "E2E setup", evidence: "e2e setup",
			present:  func(t *bsTree) bool { return t.under("tests/e2e/") || t.under("e2e/") },
			enforced: func(t *bsTree) bool { return mk(t, "smoke") || pp(t, "smoke") }},
		{id: "deps", label: "Dependency scanning", evidence: "dependency scanning",
			present: func(t *bsTree) bool {
				return pp(t, "pip-audit") || mk(t, "pip-audit") || pp(t, "safety") ||
					mk(t, "safety") || pp(t, "bandit") || mk(t, "bandit")
			}},
		{id: "version", label: "Version single-sourcing", evidence: "single-sourced version",
			present: func(t *bsTree) bool {
				return t.has("VERSION") || pp(t, "version =") || pp(t, "version=")
			}},
	}
}

// bsShellPrereqs — the shell-script profile (the linux-phone shape, plan
// §2.1's outlier): the honest equivalent of the gate, not an invented one.
// Every item here is binary — the profile's job is the honest verdict, not
// the tri-state (which the manifest stacks carry).
func bsShellPrereqs() []bootstrapPrereq {
	return []bootstrapPrereq{
		{id: "gate", label: "Gate command wired", evidence: "test or smoke script",
			present: bsShellGatePresent},
		{id: "static-checks", label: "Static checks (shellcheck)", evidence: "shellcheck static checks",
			present: bsShellcheckPresent},
		{id: "unit-tests", label: "Unit tests", evidence: "test scripts",
			present: bsShellTestsPresent},
		{id: "vcs", label: "Version control at the root", evidence: "version control at the root",
			present: func(t *bsTree) bool { return t.has(".git") }},
		{id: "evidence", label: "Evidence discipline pinned", evidence: "evidence discipline in instructions",
			present: bsShellEvidencePresent},
	}
}

// ---------------------------------------------------------------------------
// stack detection — the documented precedence
// ---------------------------------------------------------------------------

// bsDetect maps the tree to a stack. The order is deterministic and
// documented: go.mod is the most specific manifest (a Go project with
// frontend tooling is still Go); a jvm project pairing gradle with an npm
// frontend resolves to gradle (the gate of record); pip loses to both; a
// manifest-less project with shell scripts is the shell shape; anything
// else is unknown.
func bsDetect(t *bsTree) string {
	switch {
	case t.has("go.mod"):
		return "go"
	case t.has("build.gradle") || t.has("build.gradle.kts") ||
		t.has("settings.gradle") || t.has("settings.gradle.kts"):
		return "gradle"
	case t.has("package.json"):
		return "npm"
	case t.has("pyproject.toml") || t.anyBasePrefix("requirements"):
		return "pip"
	case t.anySuffix(".sh"):
		return "shell"
	default:
		return "unknown"
	}
}

func bootstrapDetectStack(root string) string {
	return bsDetect(bsWalk(root))
}

// ---------------------------------------------------------------------------
// the analysis
// ---------------------------------------------------------------------------

// bootstrapAnalyze runs the whole deterministic pass for one project: detect
// the stack, run its prerequisite checklist, collect the gaps, and render the
// honest verdict.
func bootstrapAnalyze(root string) bootstrapReport {
	t := bsWalk(root)
	stack := bsDetect(t)
	rep := bootstrapReport{Stack: stack, Gaps: []bootstrapGap{}}
	if stack == "unknown" {
		// The analysis cannot state a baseline for an undetectable stack —
		// it says so, and reports no gaps (there is no checklist to fail).
		rep.Verdict = bsVerdictUnknown
		return rep
	}

	var prereqs []bootstrapPrereq
	switch stack {
	case "gradle":
		prereqs = bsGradlePrereqs()
	case "npm":
		prereqs = bsNpmPrereqs()
	case "go":
		prereqs = bsGoPrereqs()
	case "pip":
		prereqs = bsPipPrereqs()
	case "shell":
		prereqs = bsShellPrereqs()
	}

	gateAbsent := false
	for _, p := range prereqs {
		if !p.present(t) {
			rep.Gaps = append(rep.Gaps, bootstrapGap{
				Prereq: p.id, Label: p.label, Status: bsAbsent,
				Evidence: "no " + p.evidence + " found",
			})
			if p.id == "gate" {
				gateAbsent = true
			}
			continue
		}
		if p.enforced != nil && !p.enforced(t) {
			rep.Gaps = append(rep.Gaps, bootstrapGap{
				Prereq: p.id, Label: p.label, Status: bsNotEnforced,
				Evidence: p.evidence + " present but not enforced",
			})
		}
	}

	switch {
	case stack == "shell" && gateAbsent:
		// The honest verdict for a project that cannot state a gate: say so,
		// never invent one (plan §2.1, the linux-phone paragraph).
		rep.Verdict = bsVerdictGateLess
	case len(rep.Gaps) == 0:
		rep.Verdict = bsVerdictBaselineMet
	default:
		rep.Verdict = bsVerdictGaps
	}
	return rep
}

// ---------------------------------------------------------------------------
// state — the per-project file, idempotent across re-runs
// ---------------------------------------------------------------------------

func bootstrapStateFor(root string, rep bootstrapReport) bootstrapState {
	gaps := rep.Gaps
	if gaps == nil {
		gaps = []bootstrapGap{}
	}
	return bootstrapState{
		Project:    root,
		Stack:      rep.Stack,
		Verdict:    rep.Verdict,
		Gaps:       gaps,
		FiledTasks: []string{},
		AnalyzedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// bootstrapSaveState writes the state file (one per project, keyed by the
// slug) — a clean overwrite, never an append: re-running refreshes.
func bootstrapSaveState(path string, st bootstrapState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

// ---------------------------------------------------------------------------
// the baseline profiles — markdown policy text, deployed beside the adapters
// ---------------------------------------------------------------------------

// bootstrapProfileDir resolves the baseline profile tree: an explicit
// override first (tests, dev layouts), then the deployed share tree, then
// the repo dev layout — the same exe-relative two-step shape as the workers
// and skills seeds.
func bootstrapProfileDir() string {
	if d := os.Getenv("AGENTY_BASELINES_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	return skillsFirstExistingDir(
		filepath.Join(base, "..", "share", "agenty", "baselines"),
		filepath.Join(base, "..", "templates", "baselines"),
	)
}

// bootstrapProfileFor returns the profile markdown for the detected stack,
// or "" when the tree or the file is not there (the analysis still runs —
// the Go table carries the detection; the profile is the filing-side policy).
func bootstrapProfileFor(stack string) string {
	dir := bootstrapProfileDir()
	if dir == "" {
		return ""
	}
	p := filepath.Join(dir, stack+".md")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// ---------------------------------------------------------------------------
// the CLI — `agenty bootstrap <dir>`
// ---------------------------------------------------------------------------

const bootstrapUsage = `agenty bootstrap — analyze a project's quality baseline

Usage: agenty bootstrap [--json] <dir>
       agenty bootstrap scan [--timer] [--json]
       agenty bootstrap --status [--json]

Runs the deterministic analysis for one project: detects its stack from its
manifests, checks the stack's baseline prerequisite checklist, and reports
the gaps and the honest verdict — including the gate-less verdict for a
project that cannot state a gate (never an invented one). Writes the state
to ~/.local/state/agenty/bootstrap/<slug>.json; re-running refreshes it,
never duplicates.

Faces:
  scan          analyze every project in the board map, file the gaps as
                maintenance-sprint setup tasks (BOOT-FP dedupe, re-file
                after close), and record the outcomes; --timer is the
                idle-gated unit entry (agenty-bootstrap.timer)
  --status      render the decision table from the recorded state

Flags:
  --json       emit the output as JSON
  -h, --help   show this help`

// bootstrapResolveDir resolves the target directory: the argument, or the
// cwd when none is given. A missing directory is an error, never a silent
// "unknown" analysis of nothing.
func bootstrapResolveDir(dirs []string) (string, error) {
	dir := ""
	if len(dirs) > 0 {
		dir = dirs[0]
	}
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = cwd
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	return abs, nil
}

func bootstrapMain(args []string) {
	var jsonOut, scan, status, scanTimer bool
	var dirs []string
	for _, a := range args {
		switch a {
		case "--json":
			jsonOut = true
		case "--timer":
			scanTimer = true
		case "scan":
			scan = true
		case "--status", "status":
			status = true
		case "-h", "--help":
			fmt.Println(bootstrapUsage)
			return
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintln(os.Stderr, "agenty bootstrap: unknown flag "+a+"\n"+bootstrapUsage)
				os.Exit(2)
			}
			dirs = append(dirs, a)
		}
	}
	if scanTimer && !scan {
		fmt.Fprintln(os.Stderr, "agenty bootstrap: --timer belongs to `scan`\n"+bootstrapUsage)
		os.Exit(2)
	}
	c := loadCfg()
	if status {
		bootstrapStatus(c, jsonOut)
		return
	}
	if scan {
		if scanTimer {
			bootstrapScanScheduled(c, jsonOut)
		} else {
			runBootstrapScan(c, jsonOut)
		}
		return
	}
	if len(dirs) > 1 {
		fmt.Fprintln(os.Stderr, "agenty bootstrap: one directory at a time\n"+bootstrapUsage)
		os.Exit(2)
	}
	abs, err := bootstrapResolveDir(dirs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agenty bootstrap: "+err.Error())
		os.Exit(1)
	}

	rep := bootstrapAnalyze(abs)
	st := bootstrapStateFor(abs, rep)
	st.Profile = bootstrapProfileFor(rep.Stack)

	statePath := bootstrapStatePath(c, abs)
	if err := bootstrapSaveState(statePath, st); err != nil {
		fmt.Fprintln(os.Stderr, "agenty bootstrap: "+err.Error())
		os.Exit(1)
	}

	// The audit store carries the gaps (LOCA-280, plan §4.4): one finding per
	// open gap, in the area the audit faces already render. The one-shot
	// files nothing, so the findings carry no task yet — the scan pass files
	// the setup tasks and links them on the next sync. A sync failure is a
	// warning, never a failed run: the analysis and the state write are the
	// result the operator asked for.
	recorded := 0
	if res, err := bootstrapSyncFindings(c, abs, st, nil); err != nil {
		fmt.Fprintln(os.Stderr, "agenty bootstrap: findings sync failed: "+err.Error())
	} else {
		recorded = res.Created + res.Updated + res.Closed
	}

	if jsonOut {
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Println(string(b))
		return
	}

	fmt.Printf("agenty bootstrap — %s\n", abs)
	fmt.Printf("stack:     %s\n", rep.Stack)
	fmt.Printf("verdict:   %s", rep.Verdict)
	if len(rep.Gaps) > 0 {
		fmt.Printf(" — %d prerequisite(s) missing", len(rep.Gaps))
	}
	fmt.Println()
	if len(rep.Gaps) > 0 {
		fmt.Println("gaps:")
		for _, g := range rep.Gaps {
			fmt.Printf("  - %s: %s — %s\n", g.Prereq, g.Status, g.Evidence)
		}
	}
	if st.Profile != "" {
		fmt.Printf("profile: %s\n", st.Profile)
	}
	fmt.Printf("state:   %s\n", statePath)
	if recorded > 0 {
		word := "findings"
		if recorded == 1 {
			word = "finding"
		}
		fmt.Printf("recorded: %d %s in the audit store (area: bootstrap)\n", recorded, word)
	}
}
