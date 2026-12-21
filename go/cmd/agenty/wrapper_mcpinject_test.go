package main

// LOCA-194 (outcome 4 of story LOCA-189, docs/PLAN-mcp-server.md §4/§5):
// worker injection — the built-in `agenty` MCP server entry
// (`command: agenty`, `args: ["mcp"]`) that rides the spawn-time lean
// merge, so every watcher-spawned worker session (LC_WORKER=1) gets the
// status/authoring tools with zero operator setup. AGENTY_MCP=off is the
// kill switch; the existing declared-server merge is untouched.
//
// Fixture configs only, hermetic by construction — the same style as
// wrapper_mcpmerge_test.go. The parity-safety pin lives here too: with the
// gate off (the byte-diff harness scrubs LC_WORKER) the helper adds nothing
// and the merged write stays on today's frozen bytes.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMcpBuiltinInjectGate pins the injection gate: watcher-spawned (LC_WORKER=1)
// with the MCP gate open is on; an interactive or harness run (LC_WORKER unset/0)
// is off; AGENTY_MCP=off kills it even for a watcher spawn.
func TestMcpBuiltinInjectGate(t *testing.T) {
	cases := []struct {
		worker, mcp string // LC_WORKER, AGENTY_MCP ("" = unset)
		want        bool
	}{
		{"1", "", true},     // watcher spawn, MCP gate open (the default world)
		{"1", "on", true},   // explicit on
		{"", "", false},     // interactive / parity-harness world
		{"0", "", false},    // explicitly not watcher-spawned
		{"1", "off", false}, // the kill switch — no injection, ever
	}
	for _, c := range cases {
		t.Run(c.worker+"/"+c.mcp, func(t *testing.T) {
			// "" reads as unset for both knobs (os.Getenv / wEnvStrC) and
			// t.Setenv restores the outer env — no leak between tests.
			t.Setenv("LC_WORKER", c.worker)
			t.Setenv("AGENTY_MCP", c.mcp)
			if got := mcpBuiltinInjectOn(); got != c.want {
				t.Fatalf("mcpBuiltinInjectOn() = %v, want %v", got, c.want)
			}
		})
	}
}

// TestMcpBuiltinServerAddsShape pins the entry itself: exactly one server,
// minimal (command + args — the v1 tool list rides the server, not the
// config entry), serialized the same way the lean write serializes it.
func TestMcpBuiltinServerAddsShape(t *testing.T) {
	t.Setenv("LC_WORKER", "1")
	t.Setenv("AGENTY_MCP", "")
	adds := mcpBuiltinServerAdds()
	if len(adds) != 1 || adds[0].name != "agenty" {
		t.Fatalf("gate on must add exactly the 'agenty' server: %+v", adds)
	}
	got := serializePythonJSON(adds[0].val)
	// The serializer pretty-prints (python json.dump fidelity) — pin the
	// content, not the whitespace: command agenty, args the one-element list.
	if !strings.Contains(got, `"command": "agenty"`) || !strings.Contains(got, `"args"`) || !strings.Contains(got, `"mcp"`) {
		t.Fatalf("the built-in entry must be command=agenty args=[mcp]: %s", got)
	}
	t.Setenv("LC_WORKER", "")
	if adds := mcpBuiltinServerAdds(); len(adds) != 0 {
		t.Fatalf("gate off must add nothing: %+v", adds)
	}
}

// TestSpawnMcpInjectRidesLeanWrite is the acceptance criterion's first half,
// end to end: with injection on, the entry lands in the lean config the merge
// write produces — alongside the source's own servers, penpot still popped,
// the built-in appended after them.
func TestSpawnMcpInjectRidesLeanWrite(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "penpot": {"command": "penpot-mcp"}}, "top": null}`), 0o644)
	t.Setenv("LC_WORKER", "1")
	t.Setenv("AGENTY_MCP", "")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, mcpBuiltinServerAdds()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	for _, want := range []string{`"agenty"`, `"command": "agenty"`, `"args"`, `"mcp"`, `"playwright"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("lean config must carry %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "penpot") {
		t.Fatalf("penpot must stay popped:\n%s", s)
	}
	if strings.Index(s, "playwright") > strings.Index(s, `"agenty"`) {
		t.Fatalf("the built-in entry appends after the source's servers:\n%s", s)
	}
}

// The built-in never overwrites: an operator-registered "agenty" entry in the
// source config wins — the merge's no-overwrite semantics ride along (the
// acceptance criterion "the merge never overwrites" applied to the entry).
func TestSpawnMcpInjectNeverOverwrites(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"agenty": {"command": "custom-cmd"}}}`), 0o644)
	t.Setenv("LC_WORKER", "1")
	t.Setenv("AGENTY_MCP", "")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, mcpBuiltinServerAdds()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	if !strings.Contains(s, "custom-cmd") {
		t.Fatalf("the source's own agenty entry must survive:\n%s", s)
	}
	if strings.Contains(s, `"mcp"`) {
		t.Fatalf("the built-in must not clobber the operator's entry:\n%s", s)
	}
}

// Injection rides WITH the declared-server merge: both land, declared first
// (the LOCA-168 adds), the built-in appended after — one write, one file.
func TestSpawnMcpInjectWithDeclaredAdds(t *testing.T) {
	srcPath, regFile, home := mcpMergeSandbox(t,
		`{"mcpServers": {"doop": {"command": "doop-mcp"}}}`,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		"  - design\n")
	t.Setenv("LC_WORKER", "1")
	t.Setenv("AGENTY_MCP", "")
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(string) {})
	adds = append(adds, mcpBuiltinServerAdds()...)
	if len(adds) != 2 || adds[0].name != "doop" || adds[1].name != "agenty" {
		t.Fatalf("declared adds must carry the built-in last: %+v", adds)
	}
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, adds); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	if !strings.Contains(s, "doop") || !strings.Contains(s, `"command": "agenty"`) {
		t.Fatalf("the lean file must carry both servers:\n%s", s)
	}
}

// The parity-safety pin: with the gate off (the byte-diff harness scrubs
// LC_WORKER from every compared scenario) the helper adds nothing — the
// merged write stays on today's frozen bytes (TestSpawnMcpMergeLeanByteIdentity
// pins the write side; this pins the helper side).
func TestSpawnMcpInjectParitySilence(t *testing.T) {
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	if adds := mcpBuiltinServerAdds(); len(adds) != 0 {
		t.Fatalf("gate off must add nothing (parity frozen path): %+v", adds)
	}
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	plain := filepath.Join(home, "plain.json")
	merged := filepath.Join(home, "merged.json")
	if err := writeLeanMCP(srcPath, plain); err != nil {
		t.Fatal(err)
	}
	if err := writeLeanMCPMerged(srcPath, merged, mcpBuiltinServerAdds()); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(plain)
	b, _ := os.ReadFile(merged)
	if string(a) != string(b) {
		t.Fatalf("gate-off merge write must be byte-identical to writeLeanMCP:\n%s\n---\n%s", a, b)
	}
}
