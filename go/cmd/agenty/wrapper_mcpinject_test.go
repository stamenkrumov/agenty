package main

// LOCA-255 — the mandatory MCP core set: the framework's own server
// (agenty), the board (paca) and the design tool (doop) must be present in
// every agenty-managed session's effective config regardless of launch kind,
// and the lean rewrite must never drop them.
//
// Mechanism (LOCA-194 worker injection, extended):
//   - the framework-owned entries (today: agenty) ride the spawn-time lean
//     merge for EVERY launch with the MCP gate open — interactive and
//     watcher-spawned alike; LC_WORKER no longer gates. AGENTY_MCP=off
//     stays the kill switch for all injection.
//   - the pinned set and the framework-owned definitions live in
//     mcp_core.go — ONE place; later servers (websearch, LOCA-256) join by
//     adding a member.
//   - the lean writer never drops a core entry: a rewrite carries over any
//     core name the previous lean file holds and the new document would
//     lose, so a source-config edit newer than the lean file cannot silently
//     strip the framework's own tools (or the board/design entries) from the
//     shared lean file. Operator-registered entries always win — both the
//     injection adds and the carry-over skip names the new document already
//     carries.
//
// Parity safety (the byte-diff harness): the harness fixtures carry an
// `agenty` entry in their source configs, so the Go-side injection is a
// no-overwrite no-op there and the frozen oracle path stays byte-identical —
// TestSpawnMcpCoreParityByteIdentity pins that reality on the write side.
//
// Fixture configs only, hermetic by construction — the same style as
// wrapper_mcpmerge_test.go.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMcpCoreInjectGate pins the injection gate (LOCA-255): the core set
// rides every launch with the MCP gate open — LC_WORKER no longer gates it
// (an interactive session is covered now, the acceptance criterion), and
// AGENTY_MCP=off kills injection for every launch kind.
func TestMcpCoreInjectGate(t *testing.T) {
	cases := []struct {
		worker, mcp string // LC_WORKER (irrelevant since LOCA-255), AGENTY_MCP ("" = unset)
		want        bool
	}{
		{"", "", true},      // interactive / parity-harness world — covered now
		{"1", "", true},     // watcher spawn (the LOCA-194 world — unchanged)
		{"0", "", true},     // explicitly not watcher-spawned — still covered
		{"", "on", true},    // explicit on
		{"1", "off", false}, // the kill switch — no injection, ever
		{"", "off", false},  // the kill switch beats the launch kind
	}
	for _, c := range cases {
		t.Run(c.worker+"/"+c.mcp, func(t *testing.T) {
			// "" reads as unset for both knobs (os.Getenv / wEnvStrC) and
			// t.Setenv restores the outer env — no leak between tests.
			t.Setenv("LC_WORKER", c.worker)
			t.Setenv("AGENTY_MCP", c.mcp)
			if got := mcpCoreInjectOn(); got != c.want {
				t.Fatalf("mcpCoreInjectOn() = %v, want %v", got, c.want)
			}
		})
	}
}

// TestMcpCoreSetPinned pins the "one place" contract: the mandatory set is
// exactly {agenty, websearch, paca, doop} in one ordered list — framework-
// owned members first (agenty, websearch), then operator-owned (paca, doop) —
// and every framework-owned definition belongs to the set. websearch joined
// through LOCA-256 (the SearXNG-backed research server); this test is the
// tripwire for the pin.
func TestMcpCoreSetPinned(t *testing.T) {
	want := []string{"agenty", "websearch", "paca", "doop"}
	if len(mcpCoreServerNames) != len(want) {
		t.Fatalf("core set must be exactly %v, got %v", want, mcpCoreServerNames)
	}
	for i, n := range want {
		if mcpCoreServerNames[i] != n {
			t.Fatalf("core set must be %v in order, got %v", want, mcpCoreServerNames)
		}
	}
	for name := range mcpCoreServerDefs {
		found := false
		for _, n := range mcpCoreServerNames {
			if n == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("a framework-owned definition (%q) outside the pinned core set — the set is the pin", name)
		}
	}
}

// TestMcpCoreServerAddsShape pins what injection adds: exactly the
// framework-owned members whose definition resolves (agenty today — minimal,
// command + args; the v1 tool list rides the server, not the config entry).
// The operator-owned members (paca, doop — credentials the framework cannot
// fabricate) are NOT injected; they are guaranteed by the never-drop
// carry-over and the shared resolution, not by a definition the framework
// would have to invent. websearch (LOCA-256) is framework-owned but resolves
// dynamically: with no deployed script it stays out of the adds (a missing
// script must never produce a broken entry).
func TestMcpCoreServerAddsShape(t *testing.T) {
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	t.Setenv("AGENTY_SEARXNG_MCP", "") // no override — the script must not resolve in the test env
	adds := mcpCoreServerAdds()
	if len(adds) != 1 || adds[0].name != "agenty" {
		t.Fatalf("gate open must add exactly the framework-owned 'agenty' entry: %+v", adds)
	}
	got := serializePythonJSON(adds[0].val)
	// The serializer pretty-prints (python json.dump fidelity) — pin the
	// content, not the whitespace: command agenty, args the one-element list.
	if !strings.Contains(got, `"command": "agenty"`) || !strings.Contains(got, `"args"`) || !strings.Contains(got, `"mcp"`) {
		t.Fatalf("the core entry must be command=agenty args=[mcp]: %s", got)
	}
	t.Setenv("AGENTY_MCP", "off")
	if adds := mcpCoreServerAdds(); len(adds) != 0 {
		t.Fatalf("gate off must add nothing: %+v", adds)
	}
}

// TestMcpCoreWebsearchJoinsSet is LOCA-256's registration criterion: when the
// SearXNG server script resolves (here through the explicit override — the
// deployed-path resolution is pinned separately), the websearch entry rides
// the SAME injection as agenty, appended after it, with the server's real
// command (python3) and the resolved script path as its only argument.
func TestMcpCoreWebsearchJoinsSet(t *testing.T) {
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	home := t.TempDir()
	script := filepath.Join(home, "server.py")
	os.WriteFile(script, []byte("# stand-in\n"), 0o644)
	t.Setenv("AGENTY_SEARXNG_MCP", script)
	adds := mcpCoreServerAdds()
	if len(adds) != 2 || adds[0].name != "agenty" || adds[1].name != "websearch" {
		t.Fatalf("a resolvable script must add agenty + websearch in order: %+v", adds)
	}
	got := serializePythonJSON(adds[1].val)
	if !strings.Contains(got, `"command": "python3"`) || !strings.Contains(got, `"args"`) || !strings.Contains(got, script) {
		t.Fatalf("the websearch entry must be command=python3 args=[<script>]: %s", got)
	}
}

// TestMcpCoreWebsearchGatedOnScript is the degradation half of the same
// criterion: with the script absent (no override, no deployed copy — the
// test-binary env), websearch contributes NOTHING — no broken entry, and the
// freshness flag never forces a rewrite for it (a missing script must not
// turn into a rewrite-on-every-spawn loop).
func TestMcpCoreWebsearchGatedOnScript(t *testing.T) {
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	t.Setenv("AGENTY_SEARXNG_MCP", "")
	if def := mcpCoreServerDef("websearch"); def != nil {
		t.Fatalf("a missing script must resolve no websearch definition: %+v", def)
	}
	// A lean that carries agenty but not websearch must NOT force a rewrite
	// while the script is missing (websearch is not owned → never checked).
	home := t.TempDir()
	lean := filepath.Join(home, "mcp-keep.lean.json")
	os.WriteFile(lean, []byte(`{"mcpServers": {"agenty": {"command": "agenty", "args": ["mcp"]}}}`), 0o644)
	if mcpCoreLeanMissing(lean) {
		t.Fatal("a missing websearch script must not force a lean rewrite")
	}
	// ...but once the script resolves, the same lean (lacking websearch) DOES
	// force — the derived file must carry the framework's server.
	script := filepath.Join(home, "server.py")
	os.WriteFile(script, []byte("# stand-in\n"), 0o644)
	t.Setenv("AGENTY_SEARXNG_MCP", script)
	if !mcpCoreLeanMissing(lean) {
		t.Fatal("a resolvable websearch script must force a refresh when the lean lacks the entry")
	}
}

// TestSpawnMcpCoreInjectRidesLeanWrite is the acceptance criterion's first
// half, end to end: an INTERACTIVE launch (no LC_WORKER) gets the framework's
// entry in the lean config the merge write produces — alongside the source's
// own servers, penpot still popped, the core entry appended after them.
func TestSpawnMcpCoreInjectRidesLeanWrite(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "penpot": {"command": "penpot-mcp"}}, "top": null}`), 0o644)
	t.Setenv("LC_WORKER", "") // interactive — the LOCA-255 extension
	t.Setenv("AGENTY_MCP", "")
	t.Setenv("AGENTY_SEARXNG_MCP", "") // websearch stays out (no script) — pin the env
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, mcpCoreServerAdds()); err != nil {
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
		t.Fatalf("the core entry appends after the source's servers:\n%s", s)
	}
}

// The core entry never overwrites: an operator-registered "agenty" entry in
// the source config wins — the merge's no-overwrite semantics ride along
// (the acceptance criterion "an operator-registered entry of the same name
// always wins" applied to the entry).
func TestSpawnMcpCoreInjectNeverOverwrites(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"agenty": {"command": "custom-cmd"}}}`), 0o644)
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	if err := writeLeanMCPMerged(srcPath, lean, mcpCoreServerAdds()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	if !strings.Contains(s, "custom-cmd") {
		t.Fatalf("the source's own agenty entry must survive:\n%s", s)
	}
	if strings.Contains(s, `"mcp"`) {
		t.Fatalf("the core entry must not clobber the operator's entry:\n%s", s)
	}
}

// Injection rides WITH the declared-server merge: both land, declared first
// (the LOCA-168 adds), the core entry appended after — one write, one file.
func TestSpawnMcpCoreInjectWithDeclaredAdds(t *testing.T) {
	srcPath, regFile, home := mcpMergeSandbox(t,
		`{"mcpServers": {"doop": {"command": "doop-mcp"}}}`,
		`{"mcpServers": {"playwright": {"command": "pw"}}}`,
		"  - design\n")
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	t.Setenv("AGENTY_SEARXNG_MCP", "") // websearch stays out (no script) — pin the env
	adds := mergeDeclaredServersForSpawn(srcPath, regFile, func(string) {})
	adds = append(adds, mcpCoreServerAdds()...)
	if len(adds) != 2 || adds[0].name != "doop" || adds[1].name != "agenty" {
		t.Fatalf("declared adds must carry the core entry last: %+v", adds)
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

// ---------------------------------------------------------------------------
// Never-drop (LOCA-255): the lean rewrite carries the core set over from the
// previous lean file — the shared lean state must never lose a mandatory
// entry because a source-config edit newer than the lean file triggered a
// rewrite from a source that lacks it.
// ---------------------------------------------------------------------------

// The acceptance criterion's second half: a source config newer than the
// lean file, lacking the core entries, still rewrites WITHOUT dropping them —
// the carry-over restores what the previous lean held (definitions intact).
func TestLeanRewriteNeverDropsCore(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "paca": {"command": "paca", "env": {"PACA_API_KEY": "k"}}, "agenty": {"command": "agenty", "args": ["mcp"]}}}`), 0o644)
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	for _, want := range []string{`"agenty"`, `"paca"`, `"playwright"`, `"PACA_API_KEY"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("a rewrite must never drop a core entry (%s):\n%s", want, s)
		}
	}
}

// LOCA-256: the never-drop carry covers websearch exactly while its script
// resolves — a previous lean that held it is carried over when the new
// document would lose it; once the script is gone the entry is no longer
// mandatory and the carry lets it drop (a dead entry is not a capability).
func TestLeanRewriteCarriesWebsearchOnlyWhenAvailable(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	script := filepath.Join(home, "server.py")
	os.WriteFile(script, []byte("# stand-in\n"), 0o644)
	t.Setenv("AGENTY_SEARXNG_MCP", script)
	// Source lacks websearch; the previous lean held it → the rewrite carries it.
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "websearch": {"command": "python3", "args": ["`+script+`"]}}}`), 0o644)
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	if !strings.Contains(string(got), "websearch") {
		t.Fatalf("a resolvable websearch script must carry the entry over:\n%s", got)
	}
	// Now the script is gone: the same rewrite drops it (not mandatory anymore).
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "websearch": {"command": "python3", "args": ["`+script+`"]}}}`), 0o644)
	t.Setenv("AGENTY_SEARXNG_MCP", "")
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(lean)
	if strings.Contains(string(got), "websearch") {
		t.Fatalf("a gone websearch script must let the entry drop:\n%s", got)
	}
}

// The carry-over only FILLS missing names: when the new document already
// carries a core entry, the new value wins — a stale lean definition never
// overrides the source (the source is authoritative for everything it has).
func TestLeanRewriteSourceWinsOverStaleLean(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"paca": {"command": "paca-new"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{"mcpServers": {"paca": {"command": "paca-old"}}}`), 0o644)
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	if !strings.Contains(s, "paca-new") || strings.Contains(s, "paca-old") {
		t.Fatalf("the source's own entry must win over a stale lean one:\n%s", s)
	}
}

// Never-drop is core-ONLY: an entry outside the core set that the new
// document lacks IS dropped — the source stays authoritative for everything
// outside the mandatory set (a rewrite reflects the operator's edit).
func TestLeanRewriteNeverDropIsCoreOnly(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "oldtool": {"command": "x"}}}`), 0o644)
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(lean)
	s := string(got)
	if strings.Contains(s, "oldtool") {
		t.Fatalf("a non-core entry absent from the new document must be dropped:\n%s", s)
	}
}

// A corrupt previous lean never fails the rewrite: the carry-over is
// failure-isolated (the spawn proceeds — the fail-safe invariant).
func TestLeanRewriteUnparseableOldLean(t *testing.T) {
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	lean := filepath.Join(home, "mcp-keep.lean.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"playwright": {"command": "pw"}}}`), 0o644)
	os.WriteFile(lean, []byte(`{not json at all`), 0o644)
	if err := writeLeanMCPMerged(srcPath, lean, nil); err != nil {
		t.Fatalf("a corrupt previous lean must not fail the rewrite: %v", err)
	}
	got, _ := os.ReadFile(lean)
	if !strings.Contains(string(got), "playwright") {
		t.Fatalf("the rewrite must still carry the source:\n%s", got)
	}
}

// The freshness trigger (LOCA-255): the spawn's force condition counts
// mcpCoreLeanMissing — a lean that lacks a framework-owned entry (missing
// file, corrupt file, or a pre-LOCA-255 artifact without `agenty`) forces a
// refresh; a lean that carries one keeps the frozen -nt skip semantics (the
// D20 parity pin). Operator-owned members never force — only the
// framework-owned defs do.
func TestMcpCoreLeanMissing(t *testing.T) {
	home := t.TempDir()
	lean := filepath.Join(home, "mcp-keep.lean.json")
	// No file → missing (a rewrite is needed anyway).
	if !mcpCoreLeanMissing(lean) {
		t.Fatal("a missing lean must read as missing")
	}
	// Unparseable → missing (self-healing refresh).
	os.WriteFile(lean, []byte(`{not json`), 0o644)
	if !mcpCoreLeanMissing(lean) {
		t.Fatal("an unparseable lean must read as missing")
	}
	// Carries the framework-owned entry → not missing (the skip case).
	os.WriteFile(lean, []byte(`{"mcpServers": {"agenty": {"command": "agenty", "args": ["mcp"]}, "playwright": {"command": "pw"}}}`), 0o644)
	if mcpCoreLeanMissing(lean) {
		t.Fatal("a lean carrying the core entry must not force a rewrite")
	}
	// Top-level server map (no mcpServers wrapper) carrying it → not missing.
	os.WriteFile(lean, []byte(`{"agenty": {"command": "agenty"}}`), 0o644)
	if mcpCoreLeanMissing(lean) {
		t.Fatal("a top-level core entry must count as carried")
	}
	// Pre-LOCA-255 artifact — lean without the framework entry → missing.
	os.WriteFile(lean, []byte(`{"mcpServers": {"playwright": {"command": "pw"}, "paca": {"command": "paca"}}}`), 0o644)
	if !mcpCoreLeanMissing(lean) {
		t.Fatal("a lean lacking the framework-owned entry must force a refresh")
	}
	// Operator-owned members alone never force: a lean with paca+doop but no
	// agenty is missing (agenty is framework-owned), but the check is driven
	// by the defs map — pin that a lean WITHOUT any core name at all is still
	// missing, and that paca/doop presence alone does not flip it back.
	os.WriteFile(lean, []byte(`{"mcpServers": {"paca": {"command": "p"}, "doop": {"command": "d"}}}`), 0o644)
	if !mcpCoreLeanMissing(lean) {
		t.Fatal("operator-owned members alone must not count as carried")
	}
}

// The parity-safety pin (LOCA-255 shape): when the source config already
// carries the core entry — the byte-diff harness fixtures' reality — the
// injection is a no-overwrite no-op and the merged write stays byte-identical
// to the plain write, so the frozen oracle path stays frozen.
func TestSpawnMcpCoreParityByteIdentity(t *testing.T) {
	t.Setenv("LC_WORKER", "")
	t.Setenv("AGENTY_MCP", "")
	t.Setenv("AGENTY_SEARXNG_MCP", "") // websearch stays out (no script) — parity frozen
	home := t.TempDir()
	srcPath := filepath.Join(home, "src.json")
	os.WriteFile(srcPath, []byte(`{"mcpServers": {"agenty": {"command": "agenty", "args": ["mcp"]}, "playwright": {"command": "pw"}}, "top": null}`), 0o644)
	plain := filepath.Join(home, "plain.json")
	merged := filepath.Join(home, "merged.json")
	if err := writeLeanMCP(srcPath, plain); err != nil {
		t.Fatal(err)
	}
	if err := writeLeanMCPMerged(srcPath, merged, mcpCoreServerAdds()); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(plain)
	b, _ := os.ReadFile(merged)
	if string(a) != string(b) {
		t.Fatalf("a source that already carries the core entry must merge to byte-identical output:\n%s\n---\n%s", a, b)
	}
}
