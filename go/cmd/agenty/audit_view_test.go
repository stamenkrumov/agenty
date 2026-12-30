package main

// LOCA-258: the audit findings' terminal face — pending-only and stylized
// on a terminal (interactive: pick by number, f fix, h history, Enter/Esc
// navigation), the full plain list when piped. These tests pin the view
// layer's contract: what the pending view shows (and hides), the ordering,
// the wrapping, the history view, and the interactive loop driven through
// a scripted reader into a strings.Builder — no pty, no live install.

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stripANSI removes escape sequences so content assertions survive the
// colour gate (which is off under `go test` anyway — stdout is not a TTY —
// but the gate is a variable and a future runner could open one).
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// viewFixture is one valid finding for the view tests.
func viewFixture(id, sev, status, ts string) auditFinding {
	return auditFinding{
		ID:       id,
		ScanID:   "scan-test",
		TS:       ts,
		Area:     "config",
		Severity: sev,
		Title:    "title of " + id,
		Detail:   "detail of " + id,
		Action:   auditAction{Text: "fix for " + id},
		Status:   status,
	}
}

func TestAuditPendingFindingsFiltersAndOrders(t *testing.T) {
	all := []auditFinding{
		viewFixture("a-new-err", "error", "new", "2026-12-29T09:00:00Z"),
		viewFixture("b-seen-warn", "warning", "seen", "2026-12-29T08:00:00Z"),
		viewFixture("c-applied", "error", "applied", "2026-12-29T10:00:00Z"),
		viewFixture("d-dismissed", "info", "dismissed", "2026-12-29T11:00:00Z"),
		viewFixture("e-new-err-older", "error", "new", "2026-12-28T09:00:00Z"),
	}
	got := auditPendingFindings(all)
	// applied and dismissed are history, never pending
	ids := make([]string, len(got))
	for i, f := range got {
		ids[i] = f.ID
	}
	want := []string{"a-new-err", "e-new-err-older", "b-seen-warn"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("pending order = %v, want %v (worst severity first, newest first, history excluded)", ids, want)
	}
}

func TestAuditHistoryFindingsOrders(t *testing.T) {
	all := []auditFinding{
		viewFixture("h1", "error", "applied", "2026-12-29T09:00:00Z"),
		viewFixture("h2", "info", "dismissed", "2026-12-29T10:00:00Z"),
		viewFixture("p1", "warning", "new", "2026-12-29T11:00:00Z"),
	}
	got := auditHistoryFindings(all)
	if len(got) != 2 {
		t.Fatalf("history = %d findings, want 2", len(got))
	}
	if got[0].ID != "h2" || got[1].ID != "h1" {
		t.Fatalf("history order = %s,%s — want newest first regardless of severity", got[0].ID, got[1].ID)
	}
}

func TestAuditRenderPendingNumbersAcrossGroups(t *testing.T) {
	pending := []auditFinding{
		viewFixture("err1", "error", "new", "2026-12-29T09:00:00Z"),
		viewFixture("err2", "error", "seen", "2026-12-29T08:00:00Z"),
		viewFixture("warn1", "warning", "new", "2026-12-29T07:00:00Z"),
		viewFixture("info1", "info", "new", "2026-12-29T06:00:00Z"),
	}
	out := stripANSI(auditRenderPending(pending, 100))
	for _, want := range []string{"1.", "2.", "3.", "4."} {
		if !strings.Contains(out, want) {
			t.Errorf("pending render missing number %s:\n%s", want, out)
		}
	}
	// numbers follow the display order: error findings first
	err1 := strings.Index(out, "err1")
	err2 := strings.Index(out, "err2")
	warn1 := strings.Index(out, "warn1")
	info1 := strings.Index(out, "info1")
	if !(err1 < err2 && err2 < warn1 && warn1 < info1) {
		t.Errorf("display order wrong (err1=%d err2=%d warn1=%d info1=%d):\n%s", err1, err2, warn1, info1, out)
	}
	// group headers carry counts
	for _, want := range []string{"ERROR (2)", "WARNING (1)", "INFO (1)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing group header %q:\n%s", want, out)
		}
	}
}

func TestAuditRenderPendingHidesHistory(t *testing.T) {
	pending := []auditFinding{viewFixture("only-pending", "error", "new", "2026-12-29T09:00:00Z")}
	out := stripANSI(auditRenderPending(pending, 100))
	if strings.Contains(out, "applied") || strings.Contains(out, "dismissed") {
		t.Errorf("pending render leaked history status:\n%s", out)
	}
}

func TestAuditRenderStaticKeepsEverything(t *testing.T) {
	all := []auditFinding{
		viewFixture("s-pending", "error", "new", "2026-12-29T09:00:00Z"),
		viewFixture("s-applied", "warning", "applied", "2026-12-29T08:00:00Z"),
	}
	out := stripANSI(auditRenderStatic(all, 100))
	for _, want := range []string{"s-pending", "s-applied", "status: applied"} {
		if !strings.Contains(out, want) {
			t.Errorf("static render missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "status: new") {
		t.Errorf("static render should not badge pending findings:\n%s", out)
	}
}

func TestAuditRenderHistoryView(t *testing.T) {
	history := []auditFinding{
		viewFixture("hv-applied", "error", "applied", "2026-12-29T09:00:00Z"),
		viewFixture("hv-dismissed", "info", "dismissed", "2026-12-29T08:00:00Z"),
	}
	out := stripANSI(auditRenderHistoryView(history, 100))
	for _, want := range []string{"HISTORY", "hv-applied", "hv-dismissed", "applied", "dismissed"} {
		if !strings.Contains(out, want) {
			t.Errorf("history view missing %q:\n%s", want, out)
		}
	}
	// empty history says so
	empty := stripANSI(auditRenderHistoryView(nil, 100))
	if !strings.Contains(strings.ToLower(empty), "no history") {
		t.Errorf("empty history view:\n%s", empty)
	}
}

func TestAuditWrapText(t *testing.T) {
	long := strings.Repeat("word ", 40) // 200 chars
	lines := auditWrapText(strings.TrimSpace(long), 60, "    ")
	if len(lines) < 3 {
		t.Fatalf("wrap produced %d lines, want several:\n%v", len(lines), lines)
	}
	for _, ln := range lines {
		if len(ln) > 60 {
			t.Errorf("line exceeds width: %q", ln)
		}
		if !strings.HasPrefix(ln, "    ") {
			t.Errorf("line lost its indent: %q", ln)
		}
	}
	// a single word longer than the width is hard-split, never overflowed
	split := auditWrapText(strings.Repeat("x", 150), 60, "")
	for _, ln := range split {
		if len(ln) > 60 {
			t.Errorf("long word overflowed: %q", ln)
		}
	}
	if len(split) != 3 { // 150 / 60 → 3 lines
		t.Fatalf("hard split produced %d lines, want 3", len(split))
	}
}

func TestAuditShortTS(t *testing.T) {
	if got := auditShortTS("2026-12-30T02:19:41Z"); got != "2026-12-30 02:19" {
		t.Errorf("short ts = %q", got)
	}
	if got := auditShortTS("not-a-ts"); got != "not-a-ts" {
		t.Errorf("unparseable ts must ride through: %q", got)
	}
}

func TestAuditRenderPendingColors(t *testing.T) {
	pending := []auditFinding{viewFixture("c1", "error", "new", "2026-12-29T09:00:00Z")}
	saved := cliuiStdoutTTY
	defer func() { cliuiStdoutTTY = saved }()

	cliuiStdoutTTY = func() bool { return false }
	if strings.Contains(auditRenderPending(pending, 100), "\033[") {
		t.Error("plain gate open: ANSI codes in a non-terminal render")
	}
	cliuiStdoutTTY = func() bool { return true }
	os.Setenv("TERM", "xterm-256color")
	if !strings.Contains(auditRenderPending(pending, 100), "\033[") {
		t.Error("terminal gate closed: no ANSI codes on a terminal render")
	}
}

// --- the interactive loop -------------------------------------------------

// viewStore seeds a throwaway store: patch file + findings.jsonl.
func viewStore(t *testing.T, c cfg, findings ...auditFinding) {
	t.Helper()
	for _, f := range findings {
		if f.Action.Patch != "" {
			name := strings.TrimPrefix(f.Action.Patch, "patches/")
			if err := auditSavePatch(c, strings.TrimSuffix(name, ".patch"), []byte("stub")); err != nil {
				t.Fatalf("seeding patch: %v", err)
			}
		}
		if err := auditAppendFinding(c, f); err != nil {
			t.Fatalf("seeding finding %s: %v", f.ID, err)
		}
	}
}

func loadView(t *testing.T, c cfg) []auditFinding {
	t.Helper()
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		t.Fatalf("loading store: %v", err)
	}
	return findings
}

func viewStatus(t *testing.T, c cfg, id string) string {
	t.Helper()
	for _, f := range loadView(t, c) {
		if f.ID == id {
			return f.Status
		}
	}
	t.Fatalf("finding %s gone from the store", id)
	return ""
}

func TestAuditInteractiveSelectApply(t *testing.T) {
	c := auditCfg(t)
	repo := t.TempDir()
	// the audit.sh hermeticity trick in Go: STRIP every ambient GIT_* var
	// (an empty one is not the same as an absent one — git rejects it)
	gitEnv := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") {
			continue
		}
		gitEnv = append(gitEnv, kv)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "audit@test")
	run("config", "user.name", "audit")
	if err := os.WriteFile(filepath.Join(repo, "app.conf"), []byte("default=model-old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "app.conf")
	run("commit", "-qm", "seed")
	if err := os.WriteFile(filepath.Join(repo, "app.conf"), []byte("default=model-new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diffCmd := exec.Command("git", "-C", repo, "diff")
	diffCmd.Env = gitEnv
	diff, err := diffCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) == 0 {
		t.Fatal("git diff produced no patch")
	}
	run("checkout", "--", "app.conf")
	t.Setenv("AGENTY_AUDIT_REPO", repo)

	f := viewFixture("f-apply", "error", "new", "2026-12-29T09:00:00Z")
	f.Action.Patch = "patches/f-apply.patch"
	// the REAL diff — a stub patch would (correctly) fail git apply --check
	if err := auditSavePatch(c, "f-apply", diff); err != nil {
		t.Fatalf("seeding patch: %v", err)
	}
	if err := auditAppendFinding(c, f); err != nil {
		t.Fatalf("seeding finding: %v", err)
	}

	// scripted operator: pick issue 1, Enter confirms the apply, q quits
	in := bufio.NewReader(strings.NewReader("1\n\nq\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out)

	if got := viewStatus(t, c, "f-apply"); got != "applied" {
		t.Errorf("status after interactive apply = %q, want applied\noutput:\n%s", got, out.String())
	}
	body, _ := os.ReadFile(filepath.Join(repo, "app.conf"))
	if !strings.Contains(string(body), "model-new") {
		t.Errorf("patch not applied to the repo: %q", body)
	}
	if !strings.Contains(out.String(), "applied") {
		t.Errorf("output missing the applied result:\n%s", out.String())
	}
}

func TestAuditInteractiveDeclineLeavesStore(t *testing.T) {
	c := auditCfg(t)
	f := viewFixture("f-decline", "error", "new", "2026-12-29T09:00:00Z")
	viewStore(t, c, f)
	in := bufio.NewReader(strings.NewReader("1\nn\nq\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out)
	if got := viewStatus(t, c, "f-decline"); got != "seen" {
		t.Errorf("status after decline = %q, want seen (marked seen by the list, nothing applied)", got)
	}
}

func TestAuditInteractiveHistoryView(t *testing.T) {
	c := auditCfg(t)
	viewStore(t, c,
		viewFixture("h-done", "error", "applied", "2026-12-29T09:00:00Z"),
		viewFixture("h-open", "warning", "new", "2026-12-29T08:00:00Z"),
	)
	in := bufio.NewReader(strings.NewReader("h\nq\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out)
	text := stripANSI(out.String())
	if !strings.Contains(text, "HISTORY") {
		t.Errorf("h did not open the history view:\n%s", text)
	}
	if !strings.Contains(text, "h-done") {
		t.Errorf("history view missing the applied finding:\n%s", text)
	}
}

func TestAuditInteractivePatchlessFinding(t *testing.T) {
	c := auditCfg(t)
	viewStore(t, c, viewFixture("f-nopatch", "info", "new", "2026-12-29T09:00:00Z"))
	in := bufio.NewReader(strings.NewReader("1\nq\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out)
	text := stripANSI(out.String())
	if !strings.Contains(strings.ToLower(text), "no patch") {
		t.Errorf("patchless finding did not say so:\n%s", text)
	}
	if got := viewStatus(t, c, "f-nopatch"); got != "seen" {
		t.Errorf("status = %q, want seen (nothing recorded)", got)
	}
}

func TestAuditInteractiveUnknownKeyAndEOF(t *testing.T) {
	c := auditCfg(t)
	viewStore(t, c, viewFixture("f-u", "error", "new", "2026-12-29T09:00:00Z"))
	in := bufio.NewReader(strings.NewReader("zzz\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out) // EOF ends the loop
	text := stripANSI(out.String())
	if !strings.Contains(strings.ToLower(text), "key") {
		t.Errorf("unknown key drew no guidance:\n%s", text)
	}
	if !strings.Contains(text, "f-u") {
		t.Errorf("list lost its finding after an unknown key:\n%s", text)
	}
}

func TestAuditInteractiveEmptyPending(t *testing.T) {
	c := auditCfg(t)
	viewStore(t, c, viewFixture("f-gone", "error", "applied", "2026-12-29T09:00:00Z"))
	in := bufio.NewReader(strings.NewReader("h\nq\n"))
	var out strings.Builder
	auditInteractive(c, loadView(t, c), nil, in, &out)
	text := stripANSI(out.String())
	if !strings.Contains(strings.ToLower(text), "no pending") {
		t.Errorf("empty pending view:\n%s", text)
	}
	if !strings.Contains(text, "HISTORY") {
		t.Errorf("h from the empty pending view did not open history:\n%s", text)
	}
}
