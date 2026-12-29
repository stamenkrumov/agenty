package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The audit face's unit tests (LOCA-251): the template mirror's byte-pin and
// the schedule card's writer contract — what the panel writes is what the
// scheduler reads, comments and all.

func TestAuditTemplateMatchesTrackedFile(t *testing.T) {
	// The Go const mirrors the tracked template byte-for-byte (go:embed
	// cannot cross the go/ module boundary, so a test pins the mirror):
	// drift here would seed a different file than install.sh documents.
	b, err := os.ReadFile("../../../config/audit.template.conf")
	if err != nil {
		t.Fatalf("reading the tracked template: %v", err)
	}
	if string(b) != auditTemplate {
		t.Errorf("auditTemplate drifted from config/audit.template.conf:\n want %q\n got  %q",
			string(b), auditTemplate)
	}
}

// TestPanelAuditConfRoundTrip is the schedule card's contract: the writer
// edits lines in place, so the template's comments and an unknown key the
// operator put in the file survive a save, and what comes back parses
// through the scheduler's OWN reader (auditLoadSchedulerConf) — the panel
// and the timer must agree on the same file.
func TestPanelAuditConfRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.conf")
	seed := strings.Join([]string{
		"# audit.conf — self-monitoring scheduler configuration (LOCA-250).",
		"#",
		"# A comment the operator kept from the template.",
		"AUDIT_ON_CALENDAR=\"*-*-* 04:00:00\"",
		"AUDIT_IDLE_SAMPLES=10",
		"AUDIT_RETRY_MIN=30",
		"AUDIT_RETRY_WINDOW_MIN=480",
		"# an unknown key is the operator's — the writer must carry it",
		"AUDIT_SOMETHING_ELSE=keep-me",
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	keys, lines, err := confKeys(path, auditKnobs)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["AUDIT_ON_CALENDAR"]; !ok {
		t.Fatalf("confKeys did not report the cadence knob: %v", keys)
	}
	lines, changed, err := setConfValue(lines, "AUDIT_ON_CALENDAR", "Mon *-*-* 04:00:00")
	if err != nil || !changed {
		t.Fatalf("setConfValue cadence: changed=%v err=%v", changed, err)
	}
	lines, changed, err = setConfValue(lines, "AUDIT_RETRY_WINDOW_MIN", "240")
	if err != nil || !changed {
		t.Fatalf("setConfValue retry window: changed=%v err=%v", changed, err)
	}
	rendered := renderConfLines(lines)

	for _, want := range []string{
		"# A comment the operator kept from the template.",
		"AUDIT_SOMETHING_ELSE=keep-me",
		"AUDIT_ON_CALENDAR=\"Mon *-*-* 04:00:00\"",
		"AUDIT_RETRY_WINDOW_MIN=240",
		"AUDIT_IDLE_SAMPLES=10",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered conf lost %q:\n%s", want, rendered)
		}
	}
	// an untouched key must not gain a backup-worthy rewrite
	if _, changed, err := setConfValue(lines, "AUDIT_IDLE_SAMPLES", "10"); err != nil || changed {
		t.Errorf("re-saving an unchanged value reported changed=%v err=%v", changed, err)
	}

	// The writer's product is what lands on disk — the panel writes the
	// rendered lines atomically — so the round trip below has to read the file
	// back from where a save would have put it, not from the in-memory lines.
	if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
		t.Fatal(err)
	}

	// the scheduler's own reader must see exactly what the writer produced
	t.Setenv("AGENTY_AUDIT_CONF", path)
	sc := auditLoadSchedulerConf()
	if sc.OnCalendar != "Mon *-*-* 04:00:00" || sc.RetryWindowMin != 240 || sc.RetryMin != 30 {
		t.Errorf("scheduler read the saved conf wrong: %+v", sc)
	}
	if sc.IdleSamples != 10 {
		t.Errorf("idle samples drifted: %d", sc.IdleSamples)
	}
}

// TestAuditOrderIsSeverityThenNewest pins the list's render order: groups
// worst-first (error, warning, info), newest first inside a group, id as the
// tie-break — the same order the CLI renders and frame 57 shows.
func TestAuditOrderIsSeverityThenNewest(t *testing.T) {
	findings := []auditFinding{
		{ID: "b", Severity: "info", TS: "2026-12-29T04:00:00Z"},
		{ID: "a", Severity: "error", TS: "2026-12-28T04:00:00Z"},
		{ID: "c", Severity: "warning", TS: "2026-12-29T05:00:00Z"},
		{ID: "d", Severity: "warning", TS: "2026-12-29T06:00:00Z"},
		{ID: "e", Severity: "error", TS: "2026-12-29T04:00:00Z"},
	}
	auditOrder(findings)
	got := []string{}
	for _, f := range findings {
		got = append(got, f.ID)
	}
	want := []string{"e", "a", "d", "c", "b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("auditOrder got %v want %v", got, want)
	}
}
