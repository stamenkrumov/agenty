package main

// Hermetic coverage for the LOCA-259 operator revision's audit side: the
// missing-NVD-key misconfiguration finding. Every test runs in a sandboxed
// HOME with both key sources cleared — the env-wins contract must not leak
// between tests (the same discipline as the MCP NVD key-resolution tests) —
// and the findings store lives under the sandbox, never the live machine.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nvdAuditSandbox is the check's hermetic world: an empty HOME (so nvdKey()'s
// file lookup misses), NVD_API_KEY and AGENTY_NVD_KEY_FILE cleared, and a
// fresh state dir for the store.
func nvdAuditSandbox(t *testing.T) cfg {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NVD_API_KEY", "")
	t.Setenv("AGENTY_NVD_KEY_FILE", "")
	return cfg{LCState: filepath.Join(home, ".local", "state", "agenty")}
}

// nvdFindingsOrDie loads the store, failing the test on a read error or a
// malformed line (the check writes through the strict ingest — a malformed
// line here is a bug, not a scenario).
func nvdFindingsOrDie(t *testing.T, c cfg) []auditFinding {
	t.Helper()
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		t.Fatalf("loading the findings store: %v", err)
	}
	if len(bad) > 0 {
		t.Fatalf("the store holds %d malformed line(s): %v", len(bad), bad[0].Reason)
	}
	return findings
}

func TestAuditNVDKeyCheckFilesMissing(t *testing.T) {
	c := nvdAuditSandbox(t)
	auditNVDKeyCheck(c)
	findings := nvdFindingsOrDie(t, c)
	if len(findings) != 1 {
		t.Fatalf("want exactly 1 finding for a keyless machine, got %d", len(findings))
	}
	f := findings[0]
	if f.ID != auditNVDKeyFindingID {
		t.Errorf("id = %q, want %q", f.ID, auditNVDKeyFindingID)
	}
	if f.ScanID != "audit" {
		t.Errorf("scan_id = %q, want the audit surface's own stamp", f.ScanID)
	}
	if f.Area != "config" {
		t.Errorf("area = %q, want config (a misconfiguration finding)", f.Area)
	}
	if f.Severity != "warning" {
		t.Errorf("severity = %q, want warning (the layer degrades; nothing breaks)", f.Severity)
	}
	if f.Status != "new" {
		t.Errorf("status = %q, want new", f.Status)
	}
	if !strings.Contains(f.Title, "NVD API key") {
		t.Errorf("title %q must name the missing key", f.Title)
	}
	// The remediation carries both halves the operator revision names: where
	// to request the key and where to store it machine-wide.
	for _, want := range []string{
		"https://nvd.nist.gov/developers/request-an-api-key",
		"~/.config/agenty/nvd.env",
		"chmod 600",
	} {
		if !strings.Contains(f.Action.Text, want) {
			t.Errorf("action text missing %q — got: %s", want, f.Action.Text)
		}
	}
	if !strings.Contains(f.Detail, "nvd.env") {
		t.Errorf("detail must say where the key was looked for, got: %s", f.Detail)
	}
}

func TestAuditNVDKeyCheckIdempotent(t *testing.T) {
	c := nvdAuditSandbox(t)
	auditNVDKeyCheck(c)
	auditNVDKeyCheck(c) // the second `agenty audit` must not double-file
	findings := nvdFindingsOrDie(t, c)
	if len(findings) != 1 {
		t.Fatalf("a standing finding must not re-file, got %d", len(findings))
	}
}

func TestAuditNVDKeyCheckDismissedStands(t *testing.T) {
	c := nvdAuditSandbox(t)
	auditNVDKeyCheck(c)
	if _, err := auditSetStatus(c, auditNVDKeyFindingID, "dismissed"); err != nil {
		t.Fatalf("recording the dismissal: %v", err)
	}
	auditNVDKeyCheck(c) // the operator chose to run without the layer — respected
	findings := nvdFindingsOrDie(t, c)
	if len(findings) != 1 {
		t.Fatalf("a dismissal must stand (no re-file), got %d findings", len(findings))
	}
	if findings[0].Status != "dismissed" {
		t.Errorf("status = %q, want dismissed", findings[0].Status)
	}
}

func TestAuditNVDKeyCheckAppliedRefiles(t *testing.T) {
	c := nvdAuditSandbox(t)
	auditNVDKeyCheck(c)
	if _, err := auditSetStatus(c, auditNVDKeyFindingID, "applied"); err != nil {
		t.Fatalf("recording applied: %v", err)
	}
	auditNVDKeyCheck(c) // an "applied" record that is still broken re-files
	findings := nvdFindingsOrDie(t, c)
	if len(findings) != 2 {
		t.Fatalf("an applied-but-still-missing key must re-file, got %d findings", len(findings))
	}
	last := findings[len(findings)-1]
	if last.Status != "new" || last.ID != auditNVDKeyFindingID {
		t.Errorf("the re-filed finding must be new with the stable id, got %q/%q", last.ID, last.Status)
	}
}

func TestAuditNVDKeyCheckNoFindingWithEnvKey(t *testing.T) {
	c := nvdAuditSandbox(t)
	t.Setenv("NVD_API_KEY", "smoke-env-key")
	auditNVDKeyCheck(c)
	if findings := nvdFindingsOrDie(t, c); len(findings) != 0 {
		t.Fatalf("a configured key must produce no finding, got %d", len(findings))
	}
	// and the check must not CREATE the store when there is nothing to file
	if _, err := os.Stat(auditFindingsPath(c)); !os.IsNotExist(err) {
		t.Errorf("the keyless-store contract broke: %v", err)
	}
}

func TestAuditNVDKeyCheckNoFindingWithFileKey(t *testing.T) {
	c := nvdAuditSandbox(t)
	dir := filepath.Join(os.Getenv("HOME"), ".config", "agenty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("seeding the config dir: %v", err)
	}
	keyFile := filepath.Join(dir, "nvd.env")
	if err := os.WriteFile(keyFile, []byte("NVD_API_KEY=smoke-file-key\n"), 0o600); err != nil {
		t.Fatalf("seeding the key file: %v", err)
	}
	auditNVDKeyCheck(c)
	if findings := nvdFindingsOrDie(t, c); len(findings) != 0 {
		t.Fatalf("a stored key must produce no finding, got %d", len(findings))
	}
}

func TestAuditNVDKeyCheckSwallowsStoreFailure(t *testing.T) {
	c := nvdAuditSandbox(t)
	// A state path that cannot be a directory (a regular file in its place):
	// the append fails — and the check must swallow it, never panic, never
	// break the listing that calls it (the MCP-health failure-isolation rule).
	home := os.Getenv("HOME")
	blocker := filepath.Join(home, "state-blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("planting the blocker: %v", err)
	}
	c.LCState = blocker
	auditNVDKeyCheck(c) // must simply return — a panic fails the test here
}
