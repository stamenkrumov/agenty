package main

// voice103_test.go — LOCA-103 (final verification, docs/PLAN-cli-ux-guidance.md
// §2/§5): the audit found R1's "no internal identifiers in the default surface"
// leaking into three places the per-surface renderer pins did not cover — the
// setup wizard's own copy, the tools usage text and the knob documents (the
// wizard echoes them at the prompt and the browser setup screen shows them as
// field hints). This guard makes the rule a property of the whole package
// again: every non-test source file is scanned for LOCA- references in
// string literals, and only the machine-facing worlds the plan exempts stay
// allowed:
//
//   - code comments (R1's stated home for internal identifiers),
//   - the journal calls — logf / cwLog / the watcher writer's log (the plan's
//     split: the terminal is for the person, the journal is for the machine),
//   - uiBindWarning — the technical bind warning whose copy LOCA-99 pinned
//     byte-identical as JOURNAL-only (the person's card is uiBindWarningCard),
//   - the machine-facing markers: the board-comment audit trail ("Audit
//     trail") and the config-file headers ("written by …" — a file on disk,
//     not a terminal surface or a help text),
//   - the config-seed mirrors — notify.go's notifyTemplate and
//     panel_audit.go's auditTemplate, the byte-identical copies of the
//     tracked config/*.template.conf files (pinned by
//     TestAuditTemplateMatchesTrackedFile). The text inside them is a file
//     on disk — the same world as the "written by" headers above — not
//     copy this package renders,
//   - prompts.go — the agent-facing session prompts, not a human surface.
//
// Anything else fails: a new internal reference in terminal or screen copy is
// red before it ships, the same contract TestUiVoice / TestPanelVoice /
// TestTerminalVoice hold for the renderers they pin.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mirrorBacktick is the raw-string delimiter, spelled as a hex escape so this
// test's own source carries no literal backtick inside a string literal.
const mirrorBacktick = "\x60"

func TestVoiceAuditNoInternalRefs(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	scanned := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "prompts.go" {
			continue
		}
		data, rerr := os.ReadFile(name)
		if rerr != nil {
			t.Fatalf("%s: %v", name, rerr)
		}
		scanned++
		lines := strings.Split(string(data), "\n")
		curFunc := ""
		inMirror := false
		for i, raw := range lines {
			trimmed := strings.TrimSpace(raw)
			// 6. A config-seed mirror — checked first because it is a REGION,
			//    not a line. The text between a mirror's declaration and its
			//    closing backtick is the tracked template's own bytes: a file
			//    on disk (exemption 4's world), not copy this package renders.
			//    The region is tracked on every line, not only the flagged ones,
			//    so a reference deeper inside a mirror is still covered; a
			//    mirror that closes early only makes this guard stricter.
			if inMirror {
				if strings.HasSuffix(trimmed, mirrorBacktick) {
					inMirror = false
				}
				continue
			}
			if strings.Contains(trimmed, "Template = "+mirrorBacktick) {
				if !strings.HasSuffix(trimmed, mirrorBacktick) {
					inMirror = true
				}
				// The declaration line's own tail is template content too.
				continue
			}
			if !strings.Contains(raw, "LOCA-") {
				// Still track the enclosing function for the exemption below.
				if strings.HasPrefix(raw, "func ") {
					curFunc = funcNameOf(raw)
				}
				continue
			}
			if strings.HasPrefix(raw, "func ") {
				curFunc = funcNameOf(raw)
			}
			// 1. A full-line comment — the intended home (R1).
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			// 2. A trailing comment: the reference sits after the // marker.
			if idx := strings.Index(raw, "LOCA-"); idx > 0 && strings.Contains(raw[:idx], "//") {
				continue
			}
			// 3. A journal call — machine-facing by the plan's split.
			if strings.Contains(raw, "logf(") || strings.Contains(raw, "cwLog(") || strings.Contains(raw, ".log(") {
				continue
			}
			// 4. The machine-facing markers: the board-comment audit trail and
			//    the config-file headers (a file on disk, not a surface).
			if strings.Contains(raw, "Audit trail") || strings.Contains(raw, "written by") {
				continue
			}
			// 5. The pinned technical bind warning — journal-only by LOCA-99.
			if curFunc == "uiBindWarning" {
				continue
			}
			t.Errorf("%s:%d — internal task reference in user-facing copy: %s", name, i+1, trimmed)
		}
	}
	if scanned == 0 {
		t.Fatal("no source files scanned — the guard would pass vacuously")
	}
}

// funcNameOf extracts the declared name from a `func …` line: a bare function
// ("func foo(") or a method ("func (s *T) foo("). gofmt keeps declarations at
// column 0, so a line scan is enough for the exemption bookkeeping.
func funcNameOf(line string) string {
	rest := strings.TrimPrefix(line, "func ")
	if strings.HasPrefix(rest, "(") {
		if end := strings.Index(rest, ")"); end >= 0 {
			rest = rest[end+1:]
		}
	}
	if p := strings.IndexAny(rest, "( \t"); p >= 0 {
		rest = rest[:p]
	}
	return rest
}
