package main

// Unit tests for the custom-watchers CLI authoring face (LOCA-55,
// PLAN-custom-watchers §5): the one validator both faces share, the conf
// renderer, the --set applier and the prompt-source resolution (including
// the scripted-call refusal — the framework never prompts from a script).
// The end-to-end round trips are pinned hermetically in tests/smoke.sh
// (section "custom watchers CLI authoring (LOCA-55)").

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCWValidateValsReasons(t *testing.T) {
	dir := "/defs"
	cases := []struct {
		name string
		vals map[string]string
		want string // refusal reason ("" = valid)
	}{
		{"nightly", map[string]string{"SCHEDULE": "daily 04:00", "DIR": "/tmp"}, ""},
		{"task-rotation", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp"}, "reserved"},
		{"a", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp"}, "2-63"},
		{"wx", map[string]string{"SCHEDULE": "30x", "DIR": "/tmp"}, "unrecognised schedule"},
		{"wx", map[string]string{"DIR": "/tmp"}, "empty schedule"},
		{"wx", map[string]string{"SCHEDULE": "6h"}, "DIR is required"},
		{"wx", map[string]string{"SCHEDULE": "6h", "DIR": "rel/path"}, "absolute"},
		{"wx", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp", "ENABLED": "yes"}, "ENABLED must be 1 or 0"},
		{"wx", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp", "MAX_LIVE": "0"}, "MAX_LIVE must be an integer >= 1"},
		{"wx", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp", "TIMEOUT_MIN": "abc"}, "TIMEOUT_MIN must be an integer >= 0"},
	}
	for _, tc := range cases {
		_, reason := cwValidateVals(tc.name, tc.vals, dir)
		if tc.want == "" {
			if reason != "" {
				t.Errorf("%s: want valid, got %q", tc.name, reason)
			}
			continue
		}
		if !strings.Contains(reason, tc.want) {
			t.Errorf("%s: want reason containing %q, got %q", tc.name, tc.want, reason)
		}
	}
	// a valid definition carries the defaults and the resolved paths
	d, reason := cwValidateVals("nightly", map[string]string{
		"SCHEDULE": "6h", "DIR": "/tmp/work", "PROMPT": "custom.txt",
	}, dir)
	if reason != "" {
		t.Fatalf("valid def: %s", reason)
	}
	if !d.Enabled || d.RetryMin != 30 || d.MaxLive != 1 || d.TimeoutMin != 0 {
		t.Errorf("defaults: %+v", d)
	}
	if d.Path != filepath.Join(dir, "nightly.conf") {
		t.Errorf("Path = %q", d.Path)
	}
	if d.Prompt != filepath.Join(dir, "custom.txt") {
		t.Errorf("relative PROMPT must join defDir: %q", d.Prompt)
	}
	// no PROMPT key → the conventional <name>.prompt.md next to the conf
	d2, _ := cwValidateVals("nightly", map[string]string{"SCHEDULE": "6h", "DIR": "/tmp"}, dir)
	if want := filepath.Join(dir, "nightly.prompt.md"); d2.Prompt != want {
		t.Errorf("default PROMPT = %q, want %q", d2.Prompt, want)
	}
}

// TestCWValidateValsMatchesLoader pins the refactor: the load-time path and
// the authoring face run through the SAME validator, so a conf the loader
// marks invalid is refused by cwValidateVals with the identical reason — and
// a conf the loader accepts validates clean.
func TestCWValidateValsMatchesLoader(t *testing.T) {
	dir := t.TempDir()
	confs := []string{
		"ENABLED=1\nSCHEDULE=daily 04:00\nDIR=/tmp\n",
		"SCHEDULE=30x\nDIR=/tmp\n",
		"DIR=/tmp\n",
		"SCHEDULE=6h\nDIR=relative/path\n",
		"SCHEDULE=6h\n",
		"SCHEDULE=6h\nDIR=/tmp\nENABLED=yes\n",
		"SCHEDULE=6h\nDIR=/tmp\nMAX_LIVE=0\n",
		"SCHEDULE=6h\nDIR=/tmp\nRETRY_MIN=-1\n",
		"ENABLED=0\nSCHEDULE=weekly Mon 08:00\nDIR=/tmp\nMAX_LIVE=2\n",
	}
	for i, text := range confs {
		name := "def" + string(rune('0'+i))
		if err := os.WriteFile(filepath.Join(dir, name+".conf"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	defs := cwLoadDefs(dir)
	if len(defs) != len(confs) {
		t.Fatalf("loader returned %d defs, want %d", len(defs), len(confs))
	}
	for _, d := range defs {
		text, err := os.ReadFile(d.Path)
		if err != nil {
			t.Fatal(err)
		}
		_, reason := cwValidateVals(d.Name, cwParseConf(string(text)), dir)
		if reason != d.Invalid {
			t.Errorf("%s: loader says %q, validator says %q", d.Name, d.Invalid, reason)
		}
	}
}

func TestCWRenderAddConf(t *testing.T) {
	got, err := cwRenderAddConf("nightly", "daily 04:00", "/tmp/x y")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "# nightly — custom watcher (agenty watchers add, ") {
		t.Errorf("missing dated header: %q", got)
	}
	// the schedule holds a space → double-quoted; the DIR holds a space → quoted too
	if !strings.Contains(got, "\nSCHEDULE=\"daily 04:00\"\n") {
		t.Errorf("SCHEDULE not quoted as expected:\n%s", got)
	}
	if !strings.Contains(got, "\nDIR=\"/tmp/x y\"\n") {
		t.Errorf("DIR not quoted as expected:\n%s", got)
	}
	// round trip: what add writes, the parser reads back
	vals := cwParseConf(got)
	if vals["SCHEDULE"] != "daily 04:00" || vals["DIR"] != "/tmp/x y" {
		t.Errorf("round trip: %+v", vals)
	}
	// a plain DIR lands bare (the smoke check greps for the exact bare line)
	got2, _ := cwRenderAddConf("w", "6h", "/tmp/plain")
	if !strings.Contains(got2, "\nDIR=/tmp/plain\n") {
		t.Errorf("plain DIR should be bare:\n%s", got2)
	}
}

func TestCWApplySets(t *testing.T) {
	lines := []string{
		"# w — custom watcher (agenty watchers add, 2026-12-13)",
		`SCHEDULE="daily 04:00"`,
		"DIR=/tmp/w",
	}
	out, reason := cwApplySets(lines, []string{"SCHEDULE=6h", "MAX_LIVE=2"})
	if reason != "" {
		t.Fatal(reason)
	}
	text := renderConfLines(out)
	// existing key rewritten in place, new key appended with the author marker
	if !strings.Contains(text, "\nSCHEDULE=6h\n") {
		t.Errorf("SCHEDULE not rewritten bare:\n%s", text)
	}
	if !strings.Contains(text, "MAX_LIVE=2   # added by agenty cli ") {
		t.Errorf("MAX_LIVE not appended with marker:\n%s", text)
	}
	if !strings.Contains(text, "DIR=/tmp/w") {
		t.Errorf("untouched line lost:\n%s", text)
	}
	// unknown key refused — a typo must not create a dead knob
	if _, r := cwApplySets(lines, []string{"BOGUS=1"}); !strings.Contains(r, "unknown key") {
		t.Errorf("BOGUS: want unknown-key refusal, got %q", r)
	}
	// malformed set refused
	if _, r := cwApplySets(lines, []string{"NOEQ"}); !strings.Contains(r, "KEY=VALUE") {
		t.Errorf("NOEQ: want KEY=VALUE refusal, got %q", r)
	}
	// a set whose value cannot be represented in the conf is refused
	if _, r := cwApplySets(lines, []string{"PROMPT=both\"'quote"}); !strings.Contains(r, "PROMPT") {
		t.Errorf("unrepresentable value: want refusal naming PROMPT, got %q", r)
	}
}

func TestCWPromptText(t *testing.T) {
	// --prompt-file: the file's bytes, verbatim
	dir := t.TempDir()
	pf := filepath.Join(dir, "p.md")
	os.WriteFile(pf, []byte("from file\n"), 0o644)
	text, reason, usage := cwPromptText(pf, "", false)
	if text != "from file\n" || reason != "" || usage {
		t.Errorf("file source: %q %q %v", text, reason, usage)
	}
	// a missing file is refused, naming the flag
	if _, reason, _ := cwPromptText(filepath.Join(dir, "nope.md"), "", false); !strings.Contains(reason, "--prompt-file") {
		t.Errorf("missing file: want --prompt-file in reason, got %q", reason)
	}
	// an empty file is refused — an empty prompt never fires meaningfully
	empty := filepath.Join(dir, "empty.md")
	os.WriteFile(empty, []byte("  \n"), 0o644)
	if _, reason, _ := cwPromptText(empty, "", false); !strings.Contains(reason, "empty") {
		t.Errorf("empty file: want empty refusal, got %q", reason)
	}
	// both sources at once is refused
	if _, reason, _ := cwPromptText(pf, "-", true); !strings.Contains(reason, "choose one") {
		t.Errorf("both sources: want choose-one refusal, got %q", reason)
	}
	// --prompt takes only "-": a filename is refused, not read as a path
	if _, reason, _ := cwPromptText("", "somewhere.md", false); !strings.Contains(reason, "only -") {
		t.Errorf("--prompt foo: want only-dash refusal, got %q", reason)
	}
	// a scripted caller with no source is refused WITH the usage line —
	// the framework never prompts from a script (LOCA-50's guard)
	text, reason, usage = cwPromptText("", "", false)
	if text != "" || !strings.Contains(reason, "no prompt source") || !usage {
		t.Errorf("non-TTY no source: %q %q %v", text, reason, usage)
	}
	// $EDITOR on a terminal: the fake editor writes the prompt into the temp file
	editor := filepath.Join(dir, "ed.sh")
	os.WriteFile(editor, []byte("#!/bin/sh\nprintf 'editor prompt\\n' > \"$1\"\n"), 0o755)
	t.Setenv("EDITOR", editor)
	t.Setenv("VISUAL", "")
	text, reason, _ = cwPromptText("", "", true)
	if text != "editor prompt\n" || reason != "" {
		t.Errorf("editor source: %q %q", text, reason)
	}
	// an editor that saves nothing → empty-prompt refusal, nothing written
	noop := filepath.Join(dir, "noop.sh")
	os.WriteFile(noop, []byte("#!/bin/sh\ntrue\n"), 0o755)
	t.Setenv("EDITOR", noop)
	if _, reason, _ := cwPromptText("", "", true); !strings.Contains(reason, "empty") {
		t.Errorf("noop editor: want empty refusal, got %q", reason)
	}
	// a failing editor → refusal naming the editor, nothing written
	fail := filepath.Join(dir, "fail.sh")
	os.WriteFile(fail, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	t.Setenv("EDITOR", fail)
	if _, reason, _ := cwPromptText("", "", true); !strings.Contains(reason, "editor") || !strings.Contains(reason, "nothing written") {
		t.Errorf("failing editor: want editor+nothing-written refusal, got %q", reason)
	}
}

// TestCWParseArgs pins the flag walk both faces share: --flag value and
// --flag=value, --set collected only when allowed, positionals kept in
// order, the first unusable flag named in unknown.
func TestCWParseArgs(t *testing.T) {
	a := cwParseArgs([]string{"w", "--dir", "/tmp/x", "--schedule=6h", "--prompt", "-"}, false)
	if a.unknown != "" || len(a.pos) != 1 || a.pos[0] != "w" {
		t.Fatalf("positional walk: %+v", a)
	}
	if a.vals["--dir"] != "/tmp/x" || a.vals["--schedule"] != "6h" || a.vals["--prompt"] != "-" {
		t.Fatalf("value walk: %+v", a.vals)
	}
	if a := cwParseArgs([]string{"w", "--set", "SCHEDULE=6h"}, false); a.unknown == "" {
		t.Error("--set on a face that does not take it must land in unknown")
	}
	if a := cwParseArgs([]string{"w", "--set", "SCHEDULE=6h"}, true); a.unknown != "" || len(a.sets) != 1 {
		t.Errorf("--set on edit: %+v", a)
	}
	if a := cwParseArgs([]string{"w", "--bogus", "1"}, true); a.unknown == "" {
		t.Error("unknown flag must land in unknown")
	}
	if a := cwParseArgs([]string{"w", "--dir"}, true); a.unknown == "" {
		t.Error("value flag missing its value must land in unknown")
	}
}
