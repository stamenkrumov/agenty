package main

// Unit tests for the audit scan engine (LOCA-249, docs/PLAN-self-monitoring.md
// §2.1). The TestAudit* prefix is the suite convention (tests/audit.sh runs
// `go test -run Audit`).
//
// Hermetic like the store's tests: throwaway dirs via t.TempDir(), env via
// t.Setenv, fake collectors injected through the runner's parameter seam —
// nothing here touches the live install, the running watcher or real config.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// the agent output parser
// ---------------------------------------------------------------------------

func TestAuditParseAgentFindings(t *testing.T) {
	one := `[{"id":"a","area":"config","severity":"info","title":"t","detail":"d","action":{"text":"","patch":""}}]`
	cases := []struct {
		name    string
		in      string
		wantN   int
		wantErr bool
	}{
		{"bare array", one, 1, false},
		{"empty array", `[]`, 0, false},
		{"json fence", "```json\n" + one + "\n```", 1, false},
		{"bare fence", "```\n" + one + "\n```", 1, false},
		{"prose around the array", "Here you go:\n" + one + "\nDone.", 1, false},
		{"two findings", `[{"id":"a"},{"id":"b"}]`, 2, false},
		{"no array", "sorry, I cannot help with that", 0, true},
		{"top level not an array", `{"id":"a"}`, 0, true},
		{"array that is not valid json", `[{"id": }]`, 0, true},
		{"empty output", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raws, err := auditParseAgentFindings(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %d elements", len(raws))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(raws) != tc.wantN {
				t.Fatalf("got %d elements, want %d", len(raws), tc.wantN)
			}
			for _, r := range raws {
				if !json.Valid(r) {
					t.Fatalf("element is not valid JSON: %s", r)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// identity helpers
// ---------------------------------------------------------------------------

func TestAuditUniqueID(t *testing.T) {
	used := map[string]bool{"taken": true}
	if got := auditUniqueID("fresh", "scan-x", 0, used); got != "fresh" {
		t.Errorf("safe free id changed: %q", got)
	}
	if got := auditUniqueID("taken", "scan-x", 0, used); got != "taken-2" {
		t.Errorf("collision not suffixed: %q", got)
	}
	if got := auditUniqueID("../../etc/passwd", "scan-x", 4, used); got != "scan-x-5" {
		t.Errorf("unsafe id not regenerated: %q", got)
	}
	if got := auditUniqueID("", "scan-x", 1, used); got != "scan-x-2" {
		t.Errorf("empty id not generated: %q", got)
	}
	// a generated id that itself collides keeps suffixing
	used["scan-x-2"] = true
	if got := auditUniqueID("", "scan-x", 1, used); got != "scan-x-3" {
		t.Errorf("generated collision not suffixed: %q", got)
	}
}

func TestAuditScanID(t *testing.T) {
	id := auditScanID(time.Date(2026, 12, 29, 8, 30, 0, 0, time.UTC))
	if !strings.HasPrefix(id, "scan-20261229T083000Z") {
		t.Errorf("scan id shape wrong: %q", id)
	}
	if !auditSafeName(id) {
		t.Errorf("scan id is not a safe name: %q", id)
	}
	// the id names the record file — it must be stable for the same instant
	if auditScanID(time.Date(2026, 12, 29, 8, 30, 0, 0, time.UTC)) != id {
		t.Error("scan id is not deterministic for the same instant")
	}
}

func TestAuditApplyReason(t *testing.T) {
	if got := auditApplyReason(""); got != "git apply --check failed" {
		t.Errorf("empty output fell back wrong: %q", got)
	}
	if got := auditApplyReason("error: patch failed: README.md:1\ncontext noise"); got != "error: patch failed: README.md:1" {
		t.Errorf("multi-line output not trimmed: %q", got)
	}
	if got := auditApplyReason("  spaced  "); got != "spaced" {
		t.Errorf("whitespace not trimmed: %q", got)
	}
}

func TestWithDropNote(t *testing.T) {
	if got := withDropNote("", "no apply target"); got != "no apply target" {
		t.Errorf("empty text: %q", got)
	}
	if got := withDropNote("bump the default", "patch dropped at ingest: boom"); got != "bump the default (patch dropped at ingest: boom)" {
		t.Errorf("drop note not appended: %q", got)
	}
}

func TestExitCodeForScan(t *testing.T) {
	if exitCodeForScan(&auditScanRecord{AgentRun: auditAgentRunRecord{Ran: true, OK: true}}) != 0 {
		t.Error("a completed run must exit 0 — zero findings is a clean bill")
	}
	if exitCodeForScan(&auditScanRecord{AgentRun: auditAgentRunRecord{Ran: true}}) != 1 {
		t.Error("a failed run must exit 1")
	}
	if exitCodeForScan(&auditScanRecord{}) != 1 {
		t.Error("a run that never happened must exit 1")
	}
}

// ---------------------------------------------------------------------------
// the timeout knob
// ---------------------------------------------------------------------------

func TestAuditScanTimeoutSeconds(t *testing.T) {
	t.Setenv("AGENTY_AUDIT_SCAN_TIMEOUT", "")
	if got := auditScanTimeoutSeconds(); got != auditScanDefaultTimeout {
		t.Errorf("default = %d, want %d", got, auditScanDefaultTimeout)
	}
	t.Setenv("AGENTY_AUDIT_SCAN_TIMEOUT", "42")
	if got := auditScanTimeoutSeconds(); got != 42 {
		t.Errorf("explicit timeout ignored: %d", got)
	}
	for _, bad := range []string{"abc", "0", "-5", "12x"} {
		t.Setenv("AGENTY_AUDIT_SCAN_TIMEOUT", bad)
		if got := auditScanTimeoutSeconds(); got != auditScanDefaultTimeout {
			t.Errorf("timeout %q fell back wrong: %d", bad, got)
		}
	}
}

// ---------------------------------------------------------------------------
// collector failure isolation (the unit face of acceptance criterion c)
// ---------------------------------------------------------------------------

func TestAuditRunCollectorsIsolation(t *testing.T) {
	ctx := &auditCollectCtx{}
	collectors := []auditCollector{
		{Name: "first", Fn: func(*auditCollectCtx) auditEvidenceBlock {
			return auditEvidenceBlock{Name: "first", OK: true}
		}},
		{Name: "broken", Fn: func(*auditCollectCtx) auditEvidenceBlock {
			return auditEvidenceBlock{Name: "broken", OK: false, Note: "two scripts fail", Items: []string{"FAIL bash -n x"}}
		}},
		{Name: "panics", Fn: func(*auditCollectCtx) auditEvidenceBlock {
			panic("boom")
		}},
		{Name: "after-panic", Fn: func(*auditCollectCtx) auditEvidenceBlock {
			return auditEvidenceBlock{Name: "after-panic", OK: true}
		}},
	}
	blocks := auditRunCollectors(collectors, ctx)
	if len(blocks) != 4 {
		t.Fatalf("got %d blocks, want 4 — one failure must never drop the pass", len(blocks))
	}
	if blocks[0].Name != "first" || !blocks[0].OK {
		t.Errorf("first block wrong: %+v", blocks[0])
	}
	if blocks[1].Name != "broken" || blocks[1].OK {
		t.Errorf("broken block wrong: %+v", blocks[1])
	}
	if blocks[2].Name != "panics" || blocks[2].OK || !strings.Contains(blocks[2].Note, "boom") {
		t.Errorf("panicked block wrong: %+v", blocks[2])
	}
	if blocks[3].Name != "after-panic" || !blocks[3].OK {
		t.Errorf("the pass must continue past a panic: %+v", blocks[3])
	}
}

// ---------------------------------------------------------------------------
// agent resolution for the record
// ---------------------------------------------------------------------------

func TestAuditResolveAgentForScanUnseeded(t *testing.T) {
	t.Setenv("AGENTY_AGENT", "")
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir()) // no agents.json — the default world
	a, reason := auditResolveAgentForScan()
	if reason != "" {
		t.Fatalf("unseeded machine must resolve the compiled-in default: %s", reason)
	}
	if a.ID != "claude-code" || a.Binary != "claude" {
		t.Errorf("default adapter wrong: %+v", a)
	}
}

func TestAuditResolveAgentForScanUnknownOverride(t *testing.T) {
	t.Setenv("AGENTY_AGENT", "no-such-agent")
	t.Setenv("AGENTY_CONFIG_DIR", t.TempDir())
	if _, reason := auditResolveAgentForScan(); reason == "" {
		t.Fatal("an unknown AGENTY_AGENT must be a named refusal, not a guess")
	}
}

// ---------------------------------------------------------------------------
// the brief template lookup
// ---------------------------------------------------------------------------

func TestAuditScanPromptPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "brief.md")
	os.WriteFile(p, []byte("# brief"), 0o644)
	t.Setenv("AGENTY_AUDIT_SCAN_PROMPT", p)
	if got := auditScanPromptPath(); got != p {
		t.Errorf("env override lost: %q", got)
	}
	// with no override the lookup is exe-relative: the test binary lives in a
	// throwaway build dir, so no candidate exists — "" is the honest answer.
	t.Setenv("AGENTY_AUDIT_SCAN_PROMPT", "")
	if got := auditScanPromptPath(); got != "" {
		t.Errorf("expected no candidate from a throwaway build dir, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// scratch hygiene
// ---------------------------------------------------------------------------

func TestAuditScratchCleanStale(t *testing.T) {
	c := auditCfg(t)
	parent := filepath.Join(auditDir(c), "scratch")
	stale := filepath.Join(parent, "scan-old")
	fresh := filepath.Join(parent, "scan-new")
	for _, d := range []string{stale, fresh} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(stale, "leftover"), []byte("x"), 0o644)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(stale, old, old)

	auditScratchCleanStale(c)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale scratch dir survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh scratch dir was removed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// the record shape — the fields the acceptance criteria read
// ---------------------------------------------------------------------------

func TestAuditScanRecordShape(t *testing.T) {
	rec := auditScanRecord{
		ScanID:      "scan-20261229T083000Z",
		Model:       "stub-model-1",
		Endpoint:    "http://127.0.0.1:1",
		EndpointID:  "stub",
		EndpointSrc: "registry",
		Agent:       "claude-code",
		Collectors:  []auditEvidenceBlock{{Name: "scripts-syntax", OK: false, Note: "1 of 1 script(s) fail bash -n"}},
		AgentRun:    auditAgentRunRecord{Ran: true, OK: true, ExitCode: 0},
		Counts:      auditScanCounts{FindingsStored: 2, PatchesKept: 1, PatchesDropped: 1},
		Dropped:     []auditDropReason{{ID: "b", Title: "bad patch", Reason: "error: patch failed"}},
		Notes:       []string{"a note"},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("record does not marshal: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("record does not round-trip: %v", err)
	}
	for _, key := range []string{"scan_id", "started_at", "model", "endpoint", "endpoint_id",
		"endpoint_source", "agent", "collectors", "agent_run", "counts", "dropped", "rejected", "notes"} {
		if _, ok := back[key]; !ok {
			t.Errorf("record is missing key %q", key)
		}
	}
	if c := back["counts"].(map[string]any); c["patches_kept"] != float64(1) || c["patches_dropped"] != float64(1) {
		t.Errorf("counts wrong: %v", c)
	}
}
