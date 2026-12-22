package main

// LOCA-222 — the session's agent-identity pin, unit level.
//
// The incident (2026-12-22 19:11): `agenty agents select opencode` — a
// sanctioned op — made every live claude-code session match the NEW agent's
// proc-pattern; all judged EXITED, and the zombie reclaim mass-killed them.
// The fix pins the spawning agent in the session marker (agent=<id>) and
// judges liveness under THAT agent. These tests pin the three pieces:
//
//   - sessionMarkerBody: the marker wire format — the pin appears ONLY when
//     a config-driven spawn supplies it, so an unseeded machine (the parity
//     harnesses' world) keeps today's byte-identical six-field format.
//   - agentByID: the registry lookup for a pinned id — observation-side
//     facts (the proc-pattern), no selection, no availability check.
//   - sessionAgentFor: the pin resolution — a known pin wins over the global
//     selection; an unknown pin (the plugin tree lost the adapter) and a
//     marker without a pin fall back to the global selection, today's
//     behavior exactly. Observation degrades; it never dies on a stale
//     marker and never fakes an identity the registry cannot confirm.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionMarkerBodyPinOnlyWhenGiven(t *testing.T) {
	// The six fields every spawn has written since the rename, in order —
	// an empty agentID keeps the byte-identical format.
	plain := sessionMarkerBody("ag-x-1", "/proj", "model-x", "headless", "1", "")
	if !strings.HasPrefix(plain, "session=ag-x-1\nproject=/proj\nmodel=model-x\nmode=headless\nmcp=1\nstarted=") {
		t.Errorf("unpinned marker lost the six-field shape: %q", plain)
	}
	if strings.Contains(plain, "agent=") {
		t.Errorf("unpinned marker must not carry an agent line: %q", plain)
	}
	if !strings.HasSuffix(plain, "\n") {
		t.Errorf("marker must end with a newline: %q", plain)
	}

	// A config-driven spawn pins the agent between mcp= and started=.
	pinned := sessionMarkerBody("ag-x-1", "/proj", "model-x", "headless", "1", "opencode")
	if !strings.Contains(pinned, "mcp=1\nagent=opencode\nstarted=") {
		t.Errorf("the pin must sit between mcp and started: %q", pinned)
	}
}

func TestAgentByIDRegistryLookup(t *testing.T) {
	conf := t.TempDir()
	writeMetaJSON(t, filepath.Join(conf, "agents", "alpha"), map[string]any{
		"id":           "alpha",
		"display-name": "Alpha",
		"binary":       "alphab",
		"proc-pattern": "(?m)(^|[^A-Za-z0-9_])python3\\(",
	})
	writeMetaJSON(t, filepath.Join(conf, "agents", "beta"), baseAgentMeta("beta"))
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	t.Setenv("AGENTY_AGENTS_DIR", t.TempDir()) // shipped tree: empty
	t.Setenv("HOME", t.TempDir())

	a, ok := agentByID("alpha")
	if !ok || a == nil || a.ID != "alpha" {
		t.Fatalf("a known id must resolve from the registry: ok=%v a=%+v", ok, a)
	}
	if a.ProcRe == nil {
		t.Errorf("alpha's proc-pattern did not compile into ProcRe")
	}
	if _, ok := agentByID("beta"); !ok {
		t.Errorf("beta (minimal meta, no proc-pattern) must still resolve")
	}
	if _, ok := agentByID("nope"); ok {
		t.Errorf("an unknown id must not resolve")
	}
	if _, ok := agentByID(""); ok {
		t.Errorf("an empty id must not resolve")
	}
}

func TestSessionAgentForPinResolution(t *testing.T) {
	conf := t.TempDir()
	writeMetaJSON(t, filepath.Join(conf, "agents", "alpha"), map[string]any{
		"id":           "alpha",
		"display-name": "Alpha",
		"binary":       "alphab", // NOT on PATH — liveness is a pattern check, availability must not gate the pin
		"proc-pattern": "(?m)(^|[^A-Za-z0-9_])python3\\(",
	})
	t.Setenv("AGENTY_CONFIG_DIR", conf)
	t.Setenv("AGENTY_AGENTS_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	refreshAgent() // reset the process global to THIS fixture (no agents.json → defaults)

	dir := t.TempDir()
	writeMarkerFile := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// A KNOWN pin wins over the global selection — the whole point of LOCA-222.
	known := writeMarkerFile("known", "session=ag-x-1\nproject=/p\nagent=alpha\nstarted=2026-12-22 19:00:00\n")
	if got := sessionAgentFor(known); got == nil || got.ID != "alpha" {
		t.Errorf("a known pin must resolve to the pinned agent, got %+v", got)
	}
	// An UNKNOWN pin (the plugin tree lost the adapter) falls back silently
	// to the compiled-in defaults — the watcher never dies on a stale marker.
	stale := writeMarkerFile("stale", "session=ag-x-1\nagent=nope\nstarted=2026-12-22 19:00:00\n")
	if got := sessionAgentFor(stale); got == nil || got.ID != "claude-code" {
		t.Errorf("an unknown pin must fall back to the defaults, got %+v", got)
	}
	// No pin at all — today's behavior: the global selection (here: the
	// unseeded defaults).
	legacy := writeMarkerFile("legacy", "session=ag-x-1\nstarted=2026-12-22 19:00:00\n")
	if got := sessionAgentFor(legacy); got == nil || got.ID != "claude-code" {
		t.Errorf("a marker without a pin must fall back to the global selection, got %+v", got)
	}
	// The empty-marker path (no marker file at all) — the same fallback.
	if got := sessionAgentFor(""); got == nil || got.ID != "claude-code" {
		t.Errorf("no marker must fall back to the global selection, got %+v", got)
	}
}
