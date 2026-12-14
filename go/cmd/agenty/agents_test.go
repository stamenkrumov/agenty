package main

// LOCA-64 — unit tests for the agent adapter registry (agents.go).
//
// Coverage follows the task's acceptance criteria: meta.json schema
// validation, the shipped+plugin merge (plugin ids override shipped ones),
// and the resolution algorithm — selected-if-available, first-available
// fallback, refusal naming every candidate with its reason, unknown ids and
// malformed config as clear errors (never silence). Everything is hermetic:
// fixture trees and stub binaries live in t.TempDir(), PATH is scoped per
// test, and no agent is ever launched (availability is a PATH check).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// baseAgentMeta is a minimal VALID meta.json: the three required keys.
func baseAgentMeta(id string) map[string]any {
	return map[string]any{
		"id":           id,
		"display-name": id + " (display)",
		"binary":       id,
	}
}

func writeMetaJSON(t *testing.T, dir string, meta map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeAdapters writes one adapter directory per id into root, each with the
// minimal valid meta (binary = id).
func writeAdapters(t *testing.T, root string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		writeMetaJSON(t, filepath.Join(root, id), baseAgentMeta(id))
	}
}

// stubPath scopes PATH to a throwaway directory holding executable stubs for
// the given names — the only "agents" that exist for availability checks.
func stubPath(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

func writeAgentsConf(t *testing.T, confDir, content string) {
	t.Helper()
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "agents.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// resolveFixture lays out a shipped tree, the plugin tree (inside confDir,
// where the registry looks for it) and an agents.json; points
// AGENTY_AGENTS_DIR at the shipped tree and returns the confDir. A
// confContent of "" leaves agents.json absent entirely.
func resolveFixture(t *testing.T, shippedIDs, pluginIDs []string, confContent string) string {
	t.Helper()
	shipped := t.TempDir()
	writeAdapters(t, shipped, shippedIDs...)
	conf := t.TempDir()
	writeAdapters(t, filepath.Join(conf, "agents"), pluginIDs...)
	if confContent != "" {
		writeAgentsConf(t, conf, confContent)
	}
	t.Setenv("AGENTY_AGENTS_DIR", shipped)
	return conf
}

// ---------------------------------------------------------------------------
// meta.json schema (PLAN §5: load-time validation, errors name the file)
// ---------------------------------------------------------------------------

func TestAgentsParseMetaSchema(t *testing.T) {
	const path = "/fixtures/agents/claude-code/meta.json"

	// minimal valid
	a, err := agentsParseMeta([]byte(`{"id":"claude-code","display-name":"Claude Code","binary":"claude"}`), path)
	if err != nil || a.ID != "claude-code" || a.DisplayName != "Claude Code" || a.Binary != "claude" {
		t.Fatalf("minimal valid meta: got (%+v, %v)", a, err)
	}

	// full valid — every optional key parses into its field
	full := `{"id":"x","display-name":"X","binary":"xb","launch-args":["--bare"],` +
		`"launch-env":{"FOO":"bar"},"ready-pattern":"re>","proc-pattern":"proc",` +
		`"idle-markers":["mark1","mark2"],"conv-log-dir":"~/.x/logs",` +
		`"prompt-mode":"file","strip-pasted":true}`
	a, err = agentsParseMeta([]byte(full), path)
	if err != nil {
		t.Fatalf("full valid meta: %v", err)
	}
	if len(a.LaunchArgs) != 1 || a.LaunchArgs[0] != "--bare" {
		t.Errorf("launch-args: got %v", a.LaunchArgs)
	}
	if a.LaunchEnv["FOO"] != "bar" {
		t.Errorf("launch-env: got %v", a.LaunchEnv)
	}
	if a.ReadyPattern != "re>" || a.ProcPattern != "proc" {
		t.Errorf("ready/proc patterns: got %+v", a)
	}
	if len(a.IdleMarkers) != 2 || a.IdleMarkers[0] != "mark1" {
		t.Errorf("idle-markers: got %v", a.IdleMarkers)
	}
	if a.ConvLogDir != "~/.x/logs" || a.PromptMode != "file" || !a.StripPasted {
		t.Errorf("optional string/bool fields: got %+v", a)
	}

	for _, tc := range []struct{ name, raw, want string }{
		{"unknown key", `{"id":"x","display-name":"X","binary":"b","colour":"red"}`, "unknown key"},
		{"missing id", `{"display-name":"X","binary":"b"}`, `"id"`},
		{"missing display-name", `{"id":"x","binary":"b"}`, "display-name"},
		{"missing binary", `{"id":"x","display-name":"X"}`, "binary"},
		{"empty binary", `{"id":"x","display-name":"X","binary":""}`, "binary"},
		{"launch-args type", `{"id":"x","display-name":"X","binary":"b","launch-args":"--bare"}`, "launch-args"},
		{"launch-env type", `{"id":"x","display-name":"X","binary":"b","launch-env":[]}`, "launch-env"},
		{"strip-pasted type", `{"id":"x","display-name":"X","binary":"b","strip-pasted":"yes"}`, "strip-pasted"},
		{"malformed json", `{"id":`, "malformed"},
	} {
		_, err := agentsParseMeta([]byte(tc.raw), path)
		if err == nil {
			t.Errorf("%s: expected an error", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not mention %q", tc.name, err, tc.want)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: error %q does not name the offending file %s", tc.name, err, path)
		}
	}
}

// ---------------------------------------------------------------------------
// registry loading — shipped tree + plugin tree, plugin wins the id (PLAN §5)
// ---------------------------------------------------------------------------

func TestAgentsLoadRegistryMerge(t *testing.T) {
	shipped := t.TempDir()
	plugin := t.TempDir()
	writeAdapters(t, shipped, "claude-code", "opencode")
	// a plugin that overrides a shipped id and adds a new one
	plugMeta := baseAgentMeta("claude-code")
	plugMeta["display-name"] = "Claude Code (plugin override)"
	writeMetaJSON(t, filepath.Join(plugin, "claude-code"), plugMeta)
	writeMetaJSON(t, filepath.Join(plugin, "myagent"), baseAgentMeta("myagent"))
	// a tree-level file is not an adapter
	if err := os.WriteFile(filepath.Join(shipped, "README.md"), []byte("# tree\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := agentsLoadRegistry(shipped, plugin)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reg.found {
		t.Fatal("registry not found")
	}
	a := reg.byID["claude-code"]
	if a.Source != "plugin" || a.DisplayName != "Claude Code (plugin override)" {
		t.Errorf("plugin must override the shipped id: got %+v", a)
	}
	if reg.byID["opencode"].Source != "shipped" {
		t.Errorf("shipped id without a plugin: got %+v", reg.byID["opencode"])
	}
	if reg.byID["myagent"].Source != "plugin" {
		t.Errorf("plugin-only id: got %+v", reg.byID["myagent"])
	}
	if got := strings.Join(reg.ids, ","); got != "claude-code,myagent,opencode" {
		t.Errorf("ids: got %q", got)
	}
}

func TestAgentsLoadRegistryErrors(t *testing.T) {
	// a meta that fails validation → error naming the offending file
	bad := t.TempDir()
	badMeta := filepath.Join(bad, "broken", "meta.json")
	writeMetaJSON(t, filepath.Join(bad, "broken"), map[string]any{"id": "broken"}) // missing display-name + binary
	if _, err := agentsLoadRegistry("", bad); err == nil || !strings.Contains(err.Error(), badMeta) {
		t.Fatalf("invalid meta must error naming the file: %v", err)
	}

	// a subdirectory without meta.json → error naming the path
	empty := t.TempDir()
	if err := os.MkdirAll(filepath.Join(empty, "nometa"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := agentsLoadRegistry("", empty); err == nil || !strings.Contains(err.Error(), filepath.Join(empty, "nometa")) {
		t.Fatalf("missing meta.json must error: %v", err)
	}

	// missing trees → empty registry, no error
	reg, err := agentsLoadRegistry("", "")
	if err != nil || reg.found || len(reg.byID) != 0 {
		t.Fatalf("missing trees: got (%+v, %v)", reg, err)
	}
	// trees that exist but hold no adapters → same
	reg, err = agentsLoadRegistry(t.TempDir(), t.TempDir())
	if err != nil || reg.found {
		t.Fatalf("empty trees: got (%+v, %v)", reg, err)
	}
}

// ---------------------------------------------------------------------------
// availability — a no-launch PATH check (PLAN §2)
// ---------------------------------------------------------------------------

func TestAgentsAvailable(t *testing.T) {
	stubPath(t, "claude")
	if ok, why := agentsAvailable(&agentAdapter{ID: "claude-code", Binary: "claude"}); !ok || why != "" {
		t.Errorf("stubbed binary must be available: (%v, %q)", ok, why)
	}
	if ok, why := agentsAvailable(&agentAdapter{ID: "x", Binary: "no-such-binary"}); ok || !strings.Contains(why, "no-such-binary") {
		t.Errorf("absent binary must report why: (%v, %q)", ok, why)
	}
}

// ---------------------------------------------------------------------------
// resolution algorithm (PLAN §4) — the one place every surface asks "which agent?"
// ---------------------------------------------------------------------------

func TestAgentsResolveAlgorithm(t *testing.T) {
	const cfgBoth = `{"$schema-note":"x","candidates":["claude-code","opencode"],"selected":"claude-code"}`

	t.Run("selected wins when available", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code", "opencode"}, nil, cfgBoth)
		stubPath(t, "claude-code")
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter == nil || out.Adapter.ID != "claude-code" {
			t.Fatalf("got (%+v, %v)", out, err)
		}
		if !strings.Contains(out.Reason, "selected") {
			t.Errorf("reason must name the rule that fired: %q", out.Reason)
		}
	})

	t.Run("fallback to first available candidate", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code", "opencode"}, nil, cfgBoth)
		stubPath(t, "opencode") // the selected agent's binary is absent
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter == nil || out.Adapter.ID != "opencode" {
			t.Fatalf("got (%+v, %v)", out, err)
		}
		if !strings.Contains(out.Reason, "unavailable") || !strings.Contains(out.Reason, "first available candidate") {
			t.Errorf("reason must state the fallback: %q", out.Reason)
		}
	})

	t.Run("refusal names every candidate with its reason", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code", "opencode"}, nil, cfgBoth)
		stubPath(t) // nothing on PATH
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter != nil {
			t.Fatalf("expected a refusal, got (%+v, %v)", out, err)
		}
		for _, want := range []string{"no agent available", "claude-code", "opencode", "not found on PATH"} {
			if !strings.Contains(out.Reason, want) {
				t.Errorf("refusal %q must mention %q", out.Reason, want)
			}
		}
	})

	t.Run("unknown selected id is a config error", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil,
			`{"candidates":["claude-code"],"selected":"ghost"}`)
		stubPath(t, "claude-code")
		_, err := agentsResolveAgent(conf)
		if err == nil || !strings.Contains(err.Error(), "ghost") {
			t.Fatalf("unknown selected id must error: %v", err)
		}
	})

	t.Run("unknown candidate id is reported, not silently skipped", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil,
			`{"candidates":["claude-code","ghost"],"selected":""}`)
		stubPath(t, "claude-code")
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter == nil || out.Adapter.ID != "claude-code" {
			t.Fatalf("got (%+v, %v)", out, err)
		}
		if len(out.Skipped) != 1 || out.Skipped[0] != "ghost" {
			t.Errorf("unknown candidate must be reported in the outcome: %v", out.Skipped)
		}
	})

	t.Run("unknown candidate in a refusal is named", func(t *testing.T) {
		conf := resolveFixture(t, nil, nil,
			`{"candidates":["ghost"],"selected":""}`)
		stubPath(t)
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter != nil {
			t.Fatalf("expected a refusal, got (%+v, %v)", out, err)
		}
		if !strings.Contains(out.Reason, "ghost") || !strings.Contains(out.Reason, "unknown id") {
			t.Errorf("refusal must name the unknown candidate: %q", out.Reason)
		}
	})

	t.Run("missing agents.json is a refusal naming the path", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil, "")
		stubPath(t, "claude-code")
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter != nil {
			t.Fatalf("got (%+v, %v)", out, err)
		}
		if !strings.Contains(out.Reason, "agents.json") || !strings.Contains(out.Reason, conf) {
			t.Errorf("refusal must name the missing file: %q", out.Reason)
		}
	})

	t.Run("malformed agents.json is an error naming the file", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil, `{"candidates": [`)
		stubPath(t)
		_, err := agentsResolveAgent(conf)
		if err == nil || !strings.Contains(err.Error(), conf) {
			t.Fatalf("malformed config must error naming the file: %v", err)
		}
	})

	t.Run("unknown top-level key is an error", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil,
			`{"candidates":[],"selected":"","colour":"red"}`)
		stubPath(t)
		_, err := agentsResolveAgent(conf)
		if err == nil || !strings.Contains(err.Error(), "colour") {
			t.Fatalf("unknown key must error: %v", err)
		}
	})

	t.Run("empty selection and candidates refuse", func(t *testing.T) {
		conf := resolveFixture(t, []string{"claude-code"}, nil, `{"candidates":[]}`)
		stubPath(t, "claude-code")
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter != nil {
			t.Fatalf("got (%+v, %v)", out, err)
		}
		if !strings.Contains(out.Reason, "no candidates") {
			t.Errorf("reason: %q", out.Reason)
		}
	})

	t.Run("plugin override changes what resolves", func(t *testing.T) {
		// The shipped claude-code's binary is absent; a plugin holding the
		// same id declares a stubbed binary → the plugin's adapter wins the
		// id and resolves.
		conf := resolveFixture(t, []string{"claude-code"}, nil, cfgBoth)
		plugMeta := baseAgentMeta("claude-code")
		plugMeta["binary"] = "plugin-claude"
		writeMetaJSON(t, filepath.Join(conf, "agents", "claude-code"), plugMeta)
		stubPath(t, "plugin-claude")
		out, err := agentsResolveAgent(conf)
		if err != nil || out.Adapter == nil || out.Adapter.Source != "plugin" {
			t.Fatalf("got (%+v, %v)", out, err)
		}
	})
}
