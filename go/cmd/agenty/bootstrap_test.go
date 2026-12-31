package main

// LOCA-277 (outcome 1 of story LOCA-273, docs/PLAN-bootstrap-autosetup.md
// §4.1): the bootstrap ANALYSIS CORE — deterministic stack detection from a
// project's manifests, the per-stack baseline prerequisite checklist, and the
// per-prerequisite answer (present / absent / present-but-not-enforced) that
// tells a filed setup task whether to say "wire it into the gate" or "install
// it". The analysis is hermetic by construction: every case runs against a
// fixture repo in a t.TempDir(), no daemon, no board, no live state.
//
// Pinned here, per the task's acceptance criteria:
//  1. one fixture repo per stack (gradle+jvm, npm, go, pip, shell, unknown)
//     yields its expected gap list;
//  2. present-but-not-enforced is distinguished from absent (a jest config
//     with no coverage floor ≠ no coverage tooling);
//  3. a gate-less project (the linux-phone shape) gets the honest verdict —
//     never an invented gate;
//  4. the state file is idempotent across re-runs (one file per project,
//     refreshed, never duplicated);
//  5. the CLI face (`agenty bootstrap <dir>`) reports the gaps, the verdict
//     and the resolved profile, and writes the state under $HOME.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// fixture helpers — write a file (creating parents) inside a fixture repo
// ---------------------------------------------------------------------------

func bsWrite(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func bsExec(t *testing.T, root, rel string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.Chmod(full, 0o755); err != nil {
		t.Fatal(err)
	}
}

// fixtureGradle — a partially configured jvm/gradle project. Exercises every
// prerequisite state of the gradle profile at once: gate + unit tests +
// deps + version present; coverage (jacoco, no floor), lint (checkstyle
// config, build does not wire it), hook (file, not executable) and e2e
// (playwright config, no smoke lane) present-but-not-enforced; arch tests and
// artifact guards absent.
func fixtureGradle(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "gradlew", "#!/bin/sh\nexec gradle \"$@\"\n")
	bsWrite(t, root, "settings.gradle", "rootProject.name = 'demo'\n")
	bsWrite(t, root, "build.gradle", `
plugins { id 'java'; id 'jacoco' }
dependencies { implementation 'org.owasp:dependency-check-gradle:1.0' }
`)
	bsWrite(t, root, "src/test/java/ExampleTest.java", "class ExampleTest {}\n")
	bsWrite(t, root, "config/checkstyle/checkstyle.xml", "<checkstyle/>\n")
	bsWrite(t, root, ".githooks/pre-commit", "#!/bin/sh\necho hook\n")
	bsWrite(t, root, "playwright.config.js", "module.exports = { projects: [] };\n")
	bsWrite(t, root, "VERSION", "1.0.0\n")
	return root
}

// fixtureGradleComplete — the same stack fully wired: every prerequisite
// present and enforced. The baseline-met verdict must be reachable.
func fixtureGradleComplete(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "gradlew", "#!/bin/sh\nexec gradle \"$@\"\n")
	bsWrite(t, root, "settings.gradle", "rootProject.name = 'demo'\n")
	bsWrite(t, root, "build.gradle", `
plugins { id 'java'; id 'jacoco'; id 'checkstyle'; id 'org.owasp.dependency-check' }
version = '1.0.0'
jacoco { verification { violations { floor = 90 } } }
`)
	bsWrite(t, root, "src/test/java/ExampleTest.java", "class ExampleTest {}\n")
	bsWrite(t, root, "src/test/java/ArchTest.java",
		"import com.tngtech.archunit.core.domain.JavaClasses;\nclass ArchTest {}\n")
	bsWrite(t, root, "src/test/java/ArtifactGuardTest.java",
		"class ArtifactGuardTest { void manifest() { /* asserts the Start-Class manifest */ } }\n")
	bsWrite(t, root, "config/checkstyle/checkstyle.xml", "<checkstyle/>\n")
	bsWrite(t, root, ".githooks/pre-commit", "#!/bin/sh\necho hook\n")
	bsExec(t, root, ".githooks/pre-commit")
	bsWrite(t, root, "playwright.config.js",
		"module.exports = { projects: [{ grep: /smoke/ }] };\n")
	bsWrite(t, root, "package.json", "{\"scripts\":{\"test:e2e:smoke\":\"playwright test --grep smoke\"}}\n")
	bsWrite(t, root, "VERSION", "1.0.0\n")
	return root
}

// fixtureNpm — a partially configured npm project: gate, unit tests, lint
// (wired), arch tests, hook, deps and version present; coverage (jest, no
// threshold) and e2e (playwright config, no smoke lane) not enforced.
func fixtureNpm(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "package.json", `{
  "name": "demo",
  "version": "1.0.0",
  "scripts": {
    "test": "jest",
    "build": "tsc",
    "lint": "eslint .",
    "audit": "npm audit --audit-level=high"
  },
  "devDependencies": { "jest": "^29.0.0" }
}`)
	bsWrite(t, root, "src/foo.test.ts", "test('x', () => {});\n")
	bsWrite(t, root, ".eslintrc.json", "{}\n")
	bsWrite(t, root, "jest.architecture.config.js", "module.exports = {};\n")
	bsWrite(t, root, ".githooks/pre-commit", "#!/bin/sh\necho hook\n")
	bsExec(t, root, ".githooks/pre-commit")
	bsWrite(t, root, "playwright.config.ts", "export default {};\n")
	return root
}

// fixtureGo — a partially configured Go project: gate, unit tests, deps and
// version present; coverage (Makefile cover wiring, no floor) and lint
// (.golangci.yml, nothing references it) not enforced; arch tests and e2e
// absent.
func fixtureGo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "go.mod", "module example.com/demo\n\ngo 1.24\n")
	bsWrite(t, root, "main_test.go", "package main\n\nfunc TestX(t *testing.T) {}\n")
	bsWrite(t, root, "Makefile", "test:\n\tgo test -coverprofile=coverage.out ./...\n\ndeps:\n\tgovulncheck ./...\n")
	bsWrite(t, root, ".golangci.yml", "run:\n  timeout: 2m\n")
	bsWrite(t, root, ".githooks/pre-commit", "#!/bin/sh\necho hook\n")
	bsExec(t, root, ".githooks/pre-commit")
	bsWrite(t, root, "VERSION", "1.0.0\n")
	return root
}

// fixturePip — a partially configured pip project: gate (pytest config),
// unit tests and version present; coverage (coverage config, no fail_under),
// lint (.flake8, nothing references it) and hook (not executable) not
// enforced; e2e and deps absent.
func fixturePip(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "pyproject.toml", `
[project]
name = "demo"
version = "1.0.0"

[tool.pytest.ini_options]
testpaths = ["tests"]

[tool.coverage.report]
precision = 2
`)
	bsWrite(t, root, "tests/test_example.py", "def test_x(): pass\n")
	bsWrite(t, root, ".flake8", "[flake8]\nmax-line-length = 100\n")
	bsWrite(t, root, ".githooks/pre-commit", "#!/bin/sh\necho hook\n")
	bsWrite(t, root, "VERSION", "1.0.0\n")
	return root
}

// fixtureShell — the linux-phone shape: shell scripts and nothing else. No
// gate harness, no static checks, no tests, no VCS at the root, no evidence
// discipline pinned in instructions. The honest verdict here is gate-less.
func fixtureShell(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "build.sh", "#!/bin/sh\necho build\n")
	bsWrite(t, root, "run.sh", "#!/bin/sh\necho run\n")
	return root
}

// fixtureUnknown — a directory with no manifest and no scripts: the analysis
// cannot state a baseline, and says so.
func fixtureUnknown(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bsWrite(t, root, "README.md", "# demo\n")
	return root
}

// ---------------------------------------------------------------------------
// (1) stack detection — one fixture per stack, plus the documented precedence
// ---------------------------------------------------------------------------

func TestBootstrapDetectStack(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		want string
	}{
		{"gradle+jvm", fixtureGradle(t), "gradle"},
		{"npm", fixtureNpm(t), "npm"},
		{"go", fixtureGo(t), "go"},
		{"pip", fixturePip(t), "pip"},
		{"shell", fixtureShell(t), "shell"},
		{"unknown", fixtureUnknown(t), "unknown"},
	}
	for _, c := range cases {
		if got := bootstrapDetectStack(c.dir); got != c.want {
			t.Errorf("%s: stack = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestBootstrapDetectStackPrecedence — the detection order is deterministic
// and documented: go.mod is the most specific manifest (a Go project with
// frontend tooling is still Go); a jvm project pairing gradle with an npm
// frontend resolves to gradle (the gate of record); pip loses to both.
func TestBootstrapDetectStackPrecedence(t *testing.T) {
	goAndNpm := t.TempDir()
	bsWrite(t, goAndNpm, "go.mod", "module x\n")
	bsWrite(t, goAndNpm, "package.json", "{}\n")
	if got := bootstrapDetectStack(goAndNpm); got != "go" {
		t.Errorf("go.mod + package.json: stack = %q, want go", got)
	}

	gradleAndNpm := t.TempDir()
	bsWrite(t, gradleAndNpm, "build.gradle", "plugins {}\n")
	bsWrite(t, gradleAndNpm, "package.json", "{}\n")
	if got := bootstrapDetectStack(gradleAndNpm); got != "gradle" {
		t.Errorf("build.gradle + package.json: stack = %q, want gradle", got)
	}

	pipAndNpm := t.TempDir()
	bsWrite(t, pipAndNpm, "pyproject.toml", "[project]\nname = \"x\"\n")
	bsWrite(t, pipAndNpm, "package.json", "{}\n")
	if got := bootstrapDetectStack(pipAndNpm); got != "npm" {
		t.Errorf("pyproject.toml + package.json: stack = %q, want npm", got)
	}
}

// ---------------------------------------------------------------------------
// (1) gap lists — the expected gaps per stack fixture
// ---------------------------------------------------------------------------

// gapMap renders a gap list as prereq → status for compact comparison.
func gapMap(gaps []bootstrapGap) map[string]string {
	m := map[string]string{}
	for _, g := range gaps {
		m[g.Prereq] = g.Status
	}
	return m
}

func TestBootstrapAnalyzeGradle(t *testing.T) {
	rep := bootstrapAnalyze(fixtureGradle(t))
	if rep.Stack != "gradle" {
		t.Fatalf("stack = %q, want gradle", rep.Stack)
	}
	want := map[string]string{
		"coverage":   "not-enforced", // jacoco configured, no verification floor
		"lint":       "not-enforced", // checkstyle config exists, build does not wire it
		"hook":       "not-enforced", // hook file exists, not executable, no hooksPath
		"e2e":        "not-enforced", // playwright config exists, no smoke lane
		"arch-tests": "absent",
		"artifacts":  "absent",
		"deps":       "present", // owasp dependency-check in the build
		"gate":       "present",
		"unit-tests": "present",
		"version":    "present",
	}
	if got := gapMap(rep.Gaps); len(got) != 6 {
		// only the missing/not-enforced prereqs are reported as gaps
		t.Errorf("gap list = %v, want the 6 non-present prereqs", got)
	}
	for prereq, status := range want {
		if status == "present" {
			continue // present prereqs are not gaps
		}
		if got := gapMap(rep.Gaps)[prereq]; got != status {
			t.Errorf("prereq %q: status = %q, want %q (gaps: %v)", prereq, got, status, rep.Gaps)
		}
	}
	if rep.Verdict != "gaps" {
		t.Errorf("verdict = %q, want gaps", rep.Verdict)
	}
}

func TestBootstrapAnalyzeNpm(t *testing.T) {
	rep := bootstrapAnalyze(fixtureNpm(t))
	if rep.Stack != "npm" {
		t.Fatalf("stack = %q, want npm", rep.Stack)
	}
	got := gapMap(rep.Gaps)
	if len(got) != 2 || got["coverage"] != "not-enforced" || got["e2e"] != "not-enforced" {
		t.Errorf("npm gaps = %v, want coverage(not-enforced) + e2e(not-enforced)", rep.Gaps)
	}
	if rep.Verdict != "gaps" {
		t.Errorf("verdict = %q, want gaps", rep.Verdict)
	}
}

func TestBootstrapAnalyzeGo(t *testing.T) {
	rep := bootstrapAnalyze(fixtureGo(t))
	if rep.Stack != "go" {
		t.Fatalf("stack = %q, want go", rep.Stack)
	}
	got := gapMap(rep.Gaps)
	want := map[string]string{
		"coverage":   "not-enforced", // Makefile cover wiring, no floor
		"lint":       "not-enforced", // .golangci.yml exists, nothing references it
		"arch-tests": "absent",
		"e2e":        "absent",
	}
	if len(got) != len(want) {
		t.Errorf("go gaps = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("prereq %q: status = %q, want %q", k, got[k], v)
		}
	}
	if rep.Verdict != "gaps" {
		t.Errorf("verdict = %q, want gaps", rep.Verdict)
	}
}

func TestBootstrapAnalyzePip(t *testing.T) {
	rep := bootstrapAnalyze(fixturePip(t))
	if rep.Stack != "pip" {
		t.Fatalf("stack = %q, want pip", rep.Stack)
	}
	got := gapMap(rep.Gaps)
	want := map[string]string{
		"coverage": "not-enforced", // coverage config, no fail_under
		"lint":     "not-enforced", // .flake8 exists, nothing references it
		"hook":     "not-enforced", // hook file, not executable
		"e2e":      "absent",
		"deps":     "absent",
	}
	if len(got) != len(want) {
		t.Errorf("pip gaps = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("prereq %q: status = %q, want %q", k, got[k], v)
		}
	}
	if rep.Verdict != "gaps" {
		t.Errorf("verdict = %q, want gaps", rep.Verdict)
	}
}

// ---------------------------------------------------------------------------
// (3) the gate-less honest verdict — the linux-phone shape
// ---------------------------------------------------------------------------

func TestBootstrapAnalyzeShellGateLess(t *testing.T) {
	rep := bootstrapAnalyze(fixtureShell(t))
	if rep.Stack != "shell" {
		t.Fatalf("stack = %q, want shell", rep.Stack)
	}
	if rep.Verdict != "gate-less" {
		t.Errorf("verdict = %q, want gate-less (a project that cannot state a gate must say so, never invent one)", rep.Verdict)
	}
	got := gapMap(rep.Gaps)
	for _, prereq := range []string{"gate", "static-checks", "unit-tests", "vcs", "evidence"} {
		if got[prereq] != "absent" {
			t.Errorf("shell prereq %q: status = %q, want absent (gaps: %v)", prereq, got[prereq], rep.Gaps)
		}
	}
	// The honest verdict carries no invented gate: the gate gap's evidence
	// says no harness was found, and the report states no gate command.
	for _, g := range rep.Gaps {
		if g.Prereq == "gate" && !strings.Contains(g.Evidence, "no ") {
			t.Errorf("gate gap evidence must state the absence honestly, got %q", g.Evidence)
		}
	}
}

// TestBootstrapShellcheckHonesty — a `# shellcheck disable=` directive
// comment or a prose mention is not a setup: only a .shellcheckrc config or
// an actual invocation from a runnable file (script, makefile, CI config)
// counts. Pinned after the first live run of this analysis misreported a
// repo carrying only shellcheck disable comments as having static checks
// (LOCA-277) — the verdict must not be carried by comments.
func TestBootstrapShellcheckHonesty(t *testing.T) {
	commentsOnly := t.TempDir()
	bsWrite(t, commentsOnly, "build.sh",
		"#!/bin/sh\n# shellcheck disable=SC1090\nsource lib.sh\necho build\n")
	bsWrite(t, commentsOnly, "README.md", "We do not run shellcheck here.\n")
	if got := gapMap(bootstrapAnalyze(commentsOnly).Gaps)["static-checks"]; got != "absent" {
		t.Errorf("disable-comment-only repo: static-checks = %q, want absent (a comment is not a setup)", got)
	}

	invoked := t.TempDir()
	bsWrite(t, invoked, "build.sh", "#!/bin/sh\nshellcheck *.sh\necho build\n")
	if _, ok := gapMap(bootstrapAnalyze(invoked).Gaps)["static-checks"]; ok {
		t.Errorf("a runnable invocation of shellcheck must count as present")
	}

	configured := t.TempDir()
	bsWrite(t, configured, "build.sh", "#!/bin/sh\necho build\n")
	bsWrite(t, configured, ".shellcheckrc", "disable=SC1090\n")
	if _, ok := gapMap(bootstrapAnalyze(configured).Gaps)["static-checks"]; ok {
		t.Errorf("a .shellcheckrc config must count as present")
	}
}

func TestBootstrapAnalyzeUnknown(t *testing.T) {
	rep := bootstrapAnalyze(fixtureUnknown(t))
	if rep.Stack != "unknown" {
		t.Fatalf("stack = %q, want unknown", rep.Stack)
	}
	if rep.Verdict != "unknown" {
		t.Errorf("verdict = %q, want unknown", rep.Verdict)
	}
	if len(rep.Gaps) != 0 {
		t.Errorf("unknown stack must report no gaps (the analysis cannot state a baseline), got %v", rep.Gaps)
	}
}

func TestBootstrapGradleCompleteBaselineMet(t *testing.T) {
	rep := bootstrapAnalyze(fixtureGradleComplete(t))
	if rep.Stack != "gradle" {
		t.Fatalf("stack = %q, want gradle", rep.Stack)
	}
	if len(rep.Gaps) != 0 {
		t.Errorf("fully wired gradle project must be baseline-met, gaps: %v", rep.Gaps)
	}
	if rep.Verdict != "baseline-met" {
		t.Errorf("verdict = %q, want baseline-met", rep.Verdict)
	}
}

// ---------------------------------------------------------------------------
// (2) present-but-not-enforced is distinguished from absent
// ---------------------------------------------------------------------------

func TestBootstrapNotEnforcedVsAbsent(t *testing.T) {
	// Same stack (npm), two coverage states: a jest project with no
	// coverage floor is present-but-not-enforced; a project with no coverage
	// tooling at all is absent. The filed task must be able to tell the two
	// apart ("wire the floor into the gate" vs "install coverage tooling").
	withConfig := t.TempDir()
	bsWrite(t, withConfig, "package.json",
		"{\"scripts\":{\"test\":\"jest --coverage\"},\"devDependencies\":{\"jest\":\"^29\"}}")
	bsWrite(t, withConfig, "src/x.test.ts", "test('x',()=>{})\n")

	withoutConfig := t.TempDir()
	bsWrite(t, withoutConfig, "package.json",
		"{\"scripts\":{\"test\":\"node --test\"}}")
	bsWrite(t, withoutConfig, "src/x.test.ts", "test('x',()=>{})\n")

	a := gapMap(bootstrapAnalyze(withConfig).Gaps)["coverage"]
	b := gapMap(bootstrapAnalyze(withoutConfig).Gaps)["coverage"]
	if a != "not-enforced" {
		t.Errorf("jest without a floor: coverage = %q, want not-enforced", a)
	}
	if b != "absent" {
		t.Errorf("no coverage tooling: coverage = %q, want absent", b)
	}
}

// ---------------------------------------------------------------------------
// (4) the state file is idempotent across re-runs
// ---------------------------------------------------------------------------

func TestBootstrapStateIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bootstrap", "-fixture.json")
	rep := bootstrapAnalyze(fixtureGradle(t))

	st1 := bootstrapStateFor("/fixture", rep)
	if err := bootstrapSaveState(path, st1); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Re-run: refresh, never duplicate — same path, same shape, one object.
	st2 := bootstrapStateFor("/fixture", rep)
	if err := bootstrapSaveState(path, st2); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	ents, _ := os.ReadDir(filepath.Join(dir, "bootstrap"))
	if len(ents) != 1 {
		t.Errorf("state dir holds %d files, want exactly 1 (re-runs refresh, never duplicate)", len(ents))
	}
	if len(first) != len(second) {
		t.Errorf("state file size changed across re-runs (%d → %d) — refresh must be a clean overwrite", len(first), len(second))
	}
	var parsed bootstrapState
	if err := json.Unmarshal(second, &parsed); err != nil {
		t.Fatalf("state file is not valid JSON: %v", err)
	}
	if parsed.Stack != "gradle" || parsed.Verdict != "gaps" || len(parsed.Gaps) != len(st1.Gaps) {
		t.Errorf("re-run state = %+v, want the same analysis as the first run", parsed)
	}
	if parsed.FiledTasks == nil {
		t.Errorf("filed_tasks must serialize as [] (not null) so LOCA-278 can append to it")
	}
}

// ---------------------------------------------------------------------------
// (5) the CLI face
// ---------------------------------------------------------------------------

func TestBootstrapCLIReport(t *testing.T) {
	home := t.TempDir()
	profiles := t.TempDir()
	bsWrite(t, profiles, "gradle.md", "# gradle baseline\n")
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_BASELINES_DIR", profiles)

	dir := fixtureGradle(t)
	out := captureStdout(t, func() { bootstrapMain([]string{dir}) })

	for _, want := range []string{
		"stack:", "gradle",
		"verdict:", "gaps",
		"coverage", "not-enforced",
		"profile:", "gradle.md",
		"state:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("CLI report must mention %q, got:\n%s", want, out)
		}
	}

	// The state file lands under the throwaway HOME, keyed by the project slug.
	statePath := filepath.Join(home, ".local", "state", "agenty", "bootstrap",
		contextSlug(dir)+".json")
	if _, err := os.Stat(statePath); err != nil {
		t.Errorf("state file not written at %s: %v", statePath, err)
	}

	// --json emits the machine-readable state.
	jsonOut := captureStdout(t, func() { bootstrapMain([]string{"--json", dir}) })
	var st bootstrapState
	if err := json.Unmarshal([]byte(jsonOut), &st); err != nil {
		t.Fatalf("--json output is not valid JSON: %v\n%s", err, jsonOut)
	}
	if st.Stack != "gradle" || st.Verdict != "gaps" || len(st.Gaps) == 0 {
		t.Errorf("--json state = %+v, want the gradle analysis", st)
	}
}

// TestBootstrapResolveDir — the dir resolution behind the CLI: a missing
// directory is an error (never a silent "unknown" analysis of nothing), an
// existing directory resolves to its absolute path.
func TestBootstrapResolveDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if _, err := bootstrapResolveDir([]string{"/nonexistent/dir/xyz"}); err == nil {
		t.Errorf("a missing directory must be an error, not a silent unknown")
	}
	dir := t.TempDir()
	got, err := bootstrapResolveDir([]string{dir})
	if err != nil {
		t.Fatalf("existing dir: %v", err)
	}
	if got != dir {
		t.Errorf("resolved dir = %q, want %q", got, dir)
	}
}
