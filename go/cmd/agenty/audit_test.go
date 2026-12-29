package main

// Unit tests for the audit findings store (LOCA-248, docs/
// PLAN-self-monitoring.md §2.2). The TestAudit* prefix is the suite
// convention (tests/audit.sh runs `go test -run Audit`, like notify.sh's
// -run Notify).
//
// Every test is hermetic: throwaway dirs via t.TempDir(), the rotation cap
// through AGENTY_AUDIT_MAX_BYTES — nothing here touches the live install,
// the running watcher or real config.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// auditCfg builds a cfg whose state dir is a throwaway.
func auditCfg(t *testing.T) cfg {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	stateDir := filepath.Join(home, ".local", "state", "agenty")
	return cfg{
		LCState:       stateDir,
		WatchStateDir: filepath.Join(stateDir, "watch"),
		VLLMURL:       "http://127.0.0.1:9",
	}
}

// auditFixture is one valid finding the tests build on.
func auditFixture(id string) auditFinding {
	return auditFinding{
		ID:       id,
		ScanID:   "scan-20261229",
		TS:       "2026-12-29T08:00:00Z",
		Area:     "config",
		Severity: "warning",
		Title:    "notify.conf lost its recipients",
		Detail:   "NOTIFY_SMTP_TO is empty",
		Action:   auditAction{Text: "restore the recipient list"},
		Status:   "new",
	}
}

func TestAuditValidateFindingAcceptsValid(t *testing.T) {
	f := auditFixture("f-1")
	if err := auditValidateFinding(f); err != nil {
		t.Fatalf("valid finding rejected: %v", err)
	}
	// every area and severity of the v1 vocabulary validates
	for _, area := range []string{"prompts", "watchers", "flows", "endpoints", "config", "engine", "repo"} {
		f.Area = area
		if err := auditValidateFinding(f); err != nil {
			t.Errorf("area %q rejected: %v", area, err)
		}
	}
	for _, sev := range []string{"info", "warning", "error"} {
		f.Severity = sev
		if err := auditValidateFinding(f); err != nil {
			t.Errorf("severity %q rejected: %v", sev, err)
		}
	}
	for _, st := range []string{"new", "seen", "applied", "dismissed"} {
		f.Status = st
		if err := auditValidateFinding(f); err != nil {
			t.Errorf("status %q rejected: %v", st, err)
		}
	}
}

func TestAuditValidateFindingRejectsMalformed(t *testing.T) {
	cases := []struct {
		name string
		mut  func(f *auditFinding)
	}{
		{"missing id", func(f *auditFinding) { f.ID = "" }},
		{"id with traversal", func(f *auditFinding) { f.ID = "../escape" }},
		{"id with slash", func(f *auditFinding) { f.ID = "a/b" }},
		{"id leading dot", func(f *auditFinding) { f.ID = ".hidden" }},
		{"missing scan_id", func(f *auditFinding) { f.ScanID = "" }},
		{"scan_id unsafe", func(f *auditFinding) { f.ScanID = "x/y" }},
		{"missing ts", func(f *auditFinding) { f.TS = "" }},
		{"bad ts", func(f *auditFinding) { f.TS = "yesterday" }},
		{"missing area", func(f *auditFinding) { f.Area = "" }},
		{"bad area", func(f *auditFinding) { f.Area = "kitchen" }},
		{"bad severity", func(f *auditFinding) { f.Severity = "fatal" }},
		{"bad status", func(f *auditFinding) { f.Status = "pending" }},
		{"missing title", func(f *auditFinding) { f.Title = "   " }},
		{"patch escaping patches dir", func(f *auditFinding) { f.Action.Patch = "patches/../x.patch" }},
		{"patch outside patches dir", func(f *auditFinding) { f.Action.Patch = "other/x.patch" }},
		{"patch absolute", func(f *auditFinding) { f.Action.Patch = "/etc/passwd" }},
	}
	for _, tc := range cases {
		f := auditFixture("f-1")
		tc.mut(&f)
		if err := auditValidateFinding(f); err == nil {
			t.Errorf("%s: accepted, want rejection", tc.name)
		}
	}
}

func TestAuditAppendRoundTrip(t *testing.T) {
	c := auditCfg(t)
	f := auditFixture("f-roundtrip")
	f.Status = "" // append defaults it to "new"
	f.TS = ""     // append defaults it to now
	if err := auditAppendFinding(c, f); err != nil {
		t.Fatalf("append: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(c.LCState, "audit", "findings.jsonl"))
	if err != nil {
		t.Fatalf("reading findings.jsonl: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("line is not one JSON object: %v", err)
	}
	// the shape is stable for consumers: every key always present
	want := map[string]bool{"id": true, "scan_id": true, "ts": true, "area": true,
		"severity": true, "title": true, "detail": true, "action": true, "status": true}
	for k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing from the stored line", k)
		}
	}
	act, ok := m["action"].(map[string]any)
	if !ok {
		t.Fatalf("action is not an object: %T", m["action"])
	}
	if _, ok := act["text"]; !ok {
		t.Error("action.text missing")
	}
	if _, ok := act["patch"]; !ok {
		t.Error("action.patch missing (empty string when there is no patch)")
	}
	if m["status"] != "new" {
		t.Errorf("status = %v, want the new default", m["status"])
	}
	if s, _ := m["ts"].(string); s == "" {
		t.Error("ts not defaulted")
	}
}

func TestAuditAppendRejectsMalformed(t *testing.T) {
	c := auditCfg(t)
	// the reason names the field — "logged reason", never a bare refusal
	f := auditFixture("f-bad")
	f.Severity = "fatal"
	err := auditAppendFinding(c, f)
	if err == nil {
		t.Fatal("malformed finding accepted")
	}
	if !strings.Contains(err.Error(), "severity") {
		t.Errorf("error does not name the bad field: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.LCState, "audit", "findings.jsonl")); err == nil {
		t.Error("a rejected append still wrote findings.jsonl")
	}
}

func TestAuditAppendPatchIntegrity(t *testing.T) {
	c := auditCfg(t)
	// a finding referencing a patch file that was never stored is refused
	f := auditFixture("f-patch")
	f.Action.Patch = "patches/f-patch.patch"
	if err := auditAppendFinding(c, f); err == nil {
		t.Fatal("finding with a missing patch file accepted")
	} else if !strings.Contains(err.Error(), "patch") {
		t.Errorf("error does not mention the patch: %v", err)
	}
	// once the patch is stored, the same finding appends
	if err := auditSavePatch(c, "f-patch", []byte("diff --git a/x b/x\n")); err != nil {
		t.Fatalf("save patch: %v", err)
	}
	if err := auditAppendFinding(c, f); err != nil {
		t.Fatalf("append with stored patch: %v", err)
	}
}

func TestAuditAppendRotation(t *testing.T) {
	// the log is capped and rotated like the event stream beside it: one
	// backup generation, a fresh file after the cap (notify.go's shape).
	t.Setenv("AGENTY_AUDIT_MAX_BYTES", "300")
	c := auditCfg(t)
	// seven appends with a ~258-byte line and a 300-byte cap: the file
	// grows 258 → 516, rotates, grows again — the LAST append is the one
	// that rotates, so the fresh file provably restarted (one line, smaller
	// than the backup generation it replaced).
	for i := 0; i < 7; i++ {
		f := auditFixture("f-rot-" + string(rune('a'+i)))
		if err := auditAppendFinding(c, f); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	dir := filepath.Join(c.LCState, "audit")
	if _, err := os.Stat(filepath.Join(dir, "findings.jsonl.1")); err != nil {
		t.Fatalf("findings.jsonl.1 missing after exceeding the cap: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "findings.jsonl.2")); err == nil {
		t.Error("findings.jsonl.2 exists — more than one backup generation")
	}
	st, err := os.Stat(filepath.Join(dir, "findings.jsonl"))
	if err != nil {
		t.Fatalf("fresh findings.jsonl missing: %v", err)
	}
	// rotation restarted the file: the fresh one is smaller than the backup
	// generation it replaced (a line can straddle the cap, exactly like the
	// event stream's own test pins).
	bk, err := os.Stat(filepath.Join(dir, "findings.jsonl.1"))
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if st.Size() >= bk.Size() {
		t.Errorf("fresh findings.jsonl is %d bytes, backup %d — rotation did not restart the file", st.Size(), bk.Size())
	}
}

func TestAuditLoadReportsMalformed(t *testing.T) {
	c := auditCfg(t)
	dir := filepath.Join(c.LCState, "audit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	good, _ := json.Marshal(auditFixture("f-good"))
	raw := string(good) + "\n" + "{not json\n" + strings.Replace(string(good), `"severity":"warning"`, `"severity":"fatal"`, 1) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "findings.jsonl"), []byte(raw), 0o644); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	ok, bad, err := auditLoadFindings(c)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(ok) != 1 || ok[0].ID != "f-good" {
		t.Errorf("valid findings = %v, want just f-good", ok)
	}
	if len(bad) != 2 {
		t.Fatalf("malformed = %d, want 2", len(bad))
	}
	// each carries a line number, a reason and the raw text — never silent
	for _, b := range bad {
		if b.Line < 1 || b.Raw == "" || b.Reason == "" {
			t.Errorf("malformed entry incomplete: %+v", b)
		}
	}
	if bad[0].Line != 2 {
		t.Errorf("first malformed line = %d, want 2", bad[0].Line)
	}
}

func TestAuditLoadAbsentStore(t *testing.T) {
	c := auditCfg(t)
	ok, bad, err := auditLoadFindings(c)
	if err != nil || len(ok) != 0 || len(bad) != 0 {
		t.Fatalf("absent store: ok=%v bad=%v err=%v", ok, bad, err)
	}
	if _, err := os.Stat(filepath.Join(c.LCState, "audit")); err == nil {
		t.Error("a read created the audit dir")
	}
}

func TestAuditSetStatusRewriteKeepsMalformed(t *testing.T) {
	c := auditCfg(t)
	dir := filepath.Join(c.LCState, "audit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	good, _ := json.Marshal(auditFixture("f-keep"))
	raw := string(good) + "\n{broken\n"
	if err := os.WriteFile(filepath.Join(dir, "findings.jsonl"), []byte(raw), 0o644); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	found, err := auditSetStatus(c, "f-keep", "seen")
	if err != nil || !found {
		t.Fatalf("set status: found=%v err=%v", found, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "findings.jsonl"))
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	if !strings.Contains(string(b), `"status":"seen"`) && !strings.Contains(string(b), `"status": "seen"`) {
		t.Errorf("status not updated: %s", b)
	}
	// the malformed line survives the rewrite and is still reported on the
	// next read — it is never silently dropped
	if !strings.Contains(string(b), "{broken") {
		t.Error("the malformed line was dropped by the rewrite")
	}
	_, bad, err := auditLoadFindings(c)
	if err != nil || len(bad) != 1 {
		t.Fatalf("malformed after rewrite = %d (err %v), want 1", len(bad), err)
	}
	// unknown id: not found, file untouched
	found, err = auditSetStatus(c, "f-nope", "dismissed")
	if err != nil || found {
		t.Fatalf("unknown id: found=%v err=%v", found, err)
	}
}

func TestAuditUnseenCount(t *testing.T) {
	c := auditCfg(t)
	for _, id := range []string{"u1", "u2", "u3"} {
		if err := auditAppendFinding(c, auditFixture(id)); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	n, err := auditUnseenCount(c)
	if err != nil || n != 3 {
		t.Fatalf("unseen = %d (err %v), want 3", n, err)
	}
	if _, err := auditSetStatus(c, "u1", "seen"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if _, err := auditSetStatus(c, "u2", "dismissed"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if n, _ := auditUnseenCount(c); n != 1 {
		t.Errorf("unseen after transitions = %d, want 1", n)
	}
}

func TestAuditHintLine(t *testing.T) {
	c := auditCfg(t)
	if h := auditHintLine(c); h != "" {
		t.Errorf("empty store hint = %q, want empty", h)
	}
	for _, id := range []string{"h1", "h2"} {
		if err := auditAppendFinding(c, auditFixture(id)); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	h := auditHintLine(c)
	if !strings.Contains(h, "2 new audit findings — agenty audit") {
		t.Errorf("hint = %q, want the plural nudge", h)
	}
	// singular shape
	c2 := auditCfg(t)
	if err := auditAppendFinding(c2, auditFixture("one")); err != nil {
		t.Fatalf("append: %v", err)
	}
	if h := auditHintLine(c2); !strings.Contains(h, "1 new audit finding — agenty audit") {
		t.Errorf("hint = %q, want the singular nudge", h)
	}
}

func TestAuditSavePatchAndResolve(t *testing.T) {
	c := auditCfg(t)
	if err := auditSavePatch(c, "f-save", []byte("diff --git a/x b/x\n")); err != nil {
		t.Fatalf("save: %v", err)
	}
	fSave := auditFixture("f-save")
	fSave.Action.Patch = "patches/f-save.patch"
	p, err := auditPatchPath(c, fSave)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if filepath.Base(p) != "f-save.patch" || filepath.Dir(p) != filepath.Join(c.LCState, "audit", "patches") {
		t.Errorf("patch path = %q, want it inside the patches dir", p)
	}
	// a finding whose patch field tries to escape is refused at resolve too
	f := auditFixture("f-esc")
	f.Action.Patch = "patches/../evil"
	if _, err := auditPatchPath(c, f); err == nil {
		t.Error("escaping patch path resolved")
	}
	// no patch at all: empty path, no error
	if p, err := auditPatchPath(c, auditFixture("none")); err != nil || p != "" {
		t.Errorf("empty patch: p=%q err=%v", p, err)
	}
}

func TestAuditScanRecordCap(t *testing.T) {
	c := auditCfg(t)
	dir := filepath.Join(c.LCState, "audit", "scans")
	// base sits in the PAST: every record's explicit mtime is older than
	// the wall clock, so the cap (which runs inside every write) can only
	// ever trim the intentionally-oldest fixtures, never the record being
	// written.
	base := time.Now().Add(-time.Duration(auditMaxScans+5) * time.Minute)
	for i := 0; i < auditMaxScans+2; i++ {
		id := "scan-" + itoa(i)
		if err := auditWriteScanRecord(c, id, map[string]any{"n": i}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		// distinct mtimes so the cap trims deterministically (oldest first)
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(filepath.Join(dir, id+".json"), mt, mt); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading scans dir: %v", err)
	}
	if len(ents) != auditMaxScans {
		t.Errorf("scan records = %d, want the cap %d", len(ents), auditMaxScans)
	}
	// the oldest two are the ones gone
	for _, gone := range []string{"scan-0.json", "scan-1.json"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s survived the cap", gone)
		}
	}
}

func TestAuditApplyRoot(t *testing.T) {
	t.Setenv("AGENTY_AUDIT_REPO", "/tmp/some-repo")
	if root, err := auditApplyRoot(); err != nil || root != "/tmp/some-repo" {
		t.Errorf("env override: root=%q err=%v", root, err)
	}
	t.Setenv("AGENTY_AUDIT_REPO", "")
	// the tests run inside the framework repo — discovery finds its toplevel
	if root, err := auditApplyRoot(); err != nil || root == "" {
		t.Errorf("discovery from the repo cwd: root=%q err=%v", root, err)
	}
}

// itoa is a tiny local helper (no strconv import churn for one call site).
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [8]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
