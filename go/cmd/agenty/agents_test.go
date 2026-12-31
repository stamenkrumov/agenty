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
	"reflect"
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

// ---------------------------------------------------------------------------
// LOCA-65 keys — launch-flags, env-roles/caps, unset-env, idle-prompt,
// idle-blank-rests, mcp-cache-dir, mcp-settle-marker, trust-prompt, and the
// parse-time rules they carry (known role/key sets, non-empty members,
// placeholder validation, regex compilation). LOCA-80 adds mcp-servers-file
// to the same optional-string + path-placeholder family.
// ---------------------------------------------------------------------------

func TestAgentsParseMetaLOCA65Keys(t *testing.T) {
	const path = "/fixtures/agents/x/meta.json"

	// Full valid — every new key parses into its field.
	full := `{"id":"x","display-name":"X","binary":"xb",` +
		`"launch-flags":{"bare":"--bare","mcp-strict":"--strict-mcp-config","mcp-config":"--mcp-config",` +
		`"tools":"--tools","disallowed-tools":"--disallowedTools","no-skills":"--no-skill",` +
		`"exclude-dynamic":"--exclude-dynamic","skip-permissions":"--skip-perms"},` +
		`"env-roles":{"base-url-var":"BASE_URL_VAR","api-key-var":"API_KEY_VAR","api-key-default":"vllm",` +
		`"model-vars":["M1","M2"],` +
		`"caps":[{"var":"C1","default":"10","clamp":true},` +
		`{"var":"C2","default":"20","clamp":true,"model-derived":true},` +
		`{"var":"C3","env-from":"FRAME_KNOB","default":"2"}]},` +
		`"unset-env":["U1","U2"],` +
		`"idle-prompt":"PROMPT_GLYPH",` +
		`"idle-blank-rests":[""," "," "],` +
		`"mcp-cache-dir":"{{HOME}}/.cache/x/{{PROJECT_ESC}}",` +
		`"mcp-servers-file":"{{HOME}}/.reg.json",` +
		`"mcp-settle-marker":"connected ok",` +
		`"trust-prompt":"trust this folder"}`
	a, err := agentsParseMeta([]byte(full), path)
	if err != nil {
		t.Fatalf("full valid meta: %v", err)
	}
	lf := a.LaunchFlags
	if lf.Bare != "--bare" || lf.MCPStrict != "--strict-mcp-config" || lf.MCPConfig != "--mcp-config" ||
		lf.Tools != "--tools" || lf.DisallowedTools != "--disallowedTools" || lf.NoSkills != "--no-skill" ||
		lf.ExcludeDynamic != "--exclude-dynamic" || lf.SkipPermissions != "--skip-perms" {
		t.Errorf("launch-flags: got %+v", lf)
	}
	er := a.EnvRoles
	if er.BaseURLVar != "BASE_URL_VAR" || er.APIKeyVar != "API_KEY_VAR" || er.APIKeyDefault != "vllm" {
		t.Errorf("env-roles strings: got %+v", er)
	}
	if len(er.ModelVars) != 2 || er.ModelVars[0] != "M1" || er.ModelVars[1] != "M2" {
		t.Errorf("model-vars: got %v", er.ModelVars)
	}
	if len(er.Caps) != 3 {
		t.Fatalf("caps: got %v", er.Caps)
	}
	if er.Caps[0].Var != "C1" || er.Caps[0].Default != "10" || !er.Caps[0].Clamp || er.Caps[0].ModelDerived {
		t.Errorf("caps[0]: got %+v", er.Caps[0])
	}
	if !er.Caps[1].Clamp || !er.Caps[1].ModelDerived {
		t.Errorf("caps[1]: got %+v", er.Caps[1])
	}
	if er.Caps[2].EnvFrom != "FRAME_KNOB" || er.Caps[2].Default != "2" || er.Caps[2].Clamp {
		t.Errorf("caps[2]: got %+v", er.Caps[2])
	}
	if len(a.UnsetEnv) != 2 || a.UnsetEnv[0] != "U1" || a.UnsetEnv[1] != "U2" {
		t.Errorf("unset-env: got %v", a.UnsetEnv)
	}
	if a.IdlePrompt != "PROMPT_GLYPH" {
		t.Errorf("idle-prompt: got %q", a.IdlePrompt)
	}
	// The one list where an EMPTY member is legal — "" is the blank box.
	if len(a.IdleBlankRests) != 3 || a.IdleBlankRests[0] != "" || a.IdleBlankRests[1] != " " || a.IdleBlankRests[2] != " " {
		t.Errorf("idle-blank-rests: got %q", a.IdleBlankRests)
	}
	if a.McpCacheDir != "{{HOME}}/.cache/x/{{PROJECT_ESC}}" || a.McpServersFile != "{{HOME}}/.reg.json" ||
		a.McpSettleMarker != "connected ok" || a.TrustPrompt != "trust this folder" {
		t.Errorf("mcp/trust fields: got %+v", a)
	}

	for _, tc := range []struct{ name, raw, want string }{
		{"unknown launch-flag role", `{"id":"x","display-name":"X","binary":"b","launch-flags":{"colour":"red"}}`, "unknown launch-flag role"},
		{"launch-flags not an object", `{"id":"x","display-name":"X","binary":"b","launch-flags":[]}`, "must be an object"},
		{"launch-flag role not a string", `{"id":"x","display-name":"X","binary":"b","launch-flags":{"tools":5}}`, "must be a string"},
		{"unknown env-roles key", `{"id":"x","display-name":"X","binary":"b","env-roles":{"extra":"x"}}`, "unknown key"},
		{"caps not an array", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":{}}}`, "must be an array"},
		{"caps missing var", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":[{"default":"1"}]}}`, `missing required key "var"`},
		{"caps missing default", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":[{"var":"C"}]}}`, `missing required key "default"`},
		{"caps empty var", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":[{"var":"","default":"1"}]}}`, "non-empty string"},
		{"caps unknown key", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":[{"var":"C","default":"1","colour":"red"}]}}`, "unknown key"},
		{"caps clamp not bool", `{"id":"x","display-name":"X","binary":"b","env-roles":{"caps":[{"var":"C","default":"1","clamp":"yes"}]}}`, "must be a boolean"},
		{"model-vars empty member", `{"id":"x","display-name":"X","binary":"b","env-roles":{"model-vars":["M",""]}}`, "must not contain an empty string"},
		{"unset-env empty member", `{"id":"x","display-name":"X","binary":"b","unset-env":["U",""]}`, "must not contain an empty string"},
		{"unknown placeholder", `{"id":"x","display-name":"X","binary":"b","conv-log-dir":"{{HOME}}/{{USER}}"}`, "unknown placeholder"},
		{"unterminated placeholder", `{"id":"x","display-name":"X","binary":"b","conv-log-dir":"{{HOME"}`, "unterminated"},
		{"mcp-cache-dir unknown placeholder", `{"id":"x","display-name":"X","binary":"b","mcp-cache-dir":"{{WHAT}}"}`, "unknown placeholder"},
		{"mcp-servers-file unknown placeholder", `{"id":"x","display-name":"X","binary":"b","mcp-servers-file":"{{WHAT}}"}`, "unknown placeholder"},
		{"mcp-servers-file unterminated placeholder", `{"id":"x","display-name":"X","binary":"b","mcp-servers-file":"{{HOME"}`, "unterminated"},
		{"mcp-servers-file not a string", `{"id":"x","display-name":"X","binary":"b","mcp-servers-file":5}`, "must be a string"},
		{"bad ready regex", `{"id":"x","display-name":"X","binary":"b","ready-pattern":"(["}`, "not a valid regular expression"},
		{"bad proc regex", `{"id":"x","display-name":"X","binary":"b","proc-pattern":"*bad"}`, "not a valid regular expression"},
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

	// The accepted-role list is named in the error — a typo'd role tells the
	// author what IS accepted.
	_, err = agentsParseMeta([]byte(`{"id":"x","display-name":"X","binary":"b","launch-flags":{"colour":"red"}}`), path)
	if err == nil || !strings.Contains(err.Error(), "skip-permissions") {
		t.Errorf("launch-flag error must list the accepted roles: %v", err)
	}
}

// TestAgentsParseMetaIdleDoneLine pins LOCA-263's idle-done-line key: the
// optional substring identifying a FINISHED-turn summary line (claude-code:
// "· done ", as in the persistent "✻ Cooked for 1m 31s · done 12:11 AM"
// history line). pane_idle filters lines carrying it out of the live-marker
// scan — without the key, the 2026-12-30 incident's session read as
// never-idle for 2h23m. Optional string; absent → "" (no filtering, the
// pre-LOCA-263 behavior).
func TestAgentsParseMetaIdleDoneLine(t *testing.T) {
	const path = "/fixtures/agents/x/meta.json"
	a, err := agentsParseMeta([]byte(`{"id":"x","display-name":"X","binary":"xb","idle-done-line":"· done "}`), path)
	if err != nil {
		t.Fatalf("full valid meta: %v", err)
	}
	if a.IdleDoneLine != "· done " {
		t.Errorf("idle-done-line: got %q", a.IdleDoneLine)
	}
	b, err := agentsParseMeta([]byte(`{"id":"x","display-name":"X","binary":"xb"}`), path)
	if err != nil {
		t.Fatalf("absent-key meta: %v", err)
	}
	if b.IdleDoneLine != "" {
		t.Errorf("absent idle-done-line must default to empty (no filtering), got %q", b.IdleDoneLine)
	}
}

// TestAgentsParseEnvRolesConfigContent — LOCA-235 (operator decision on the
// LOCA-227 thread, option A): the config-content pair delivers an agent's
// model through its config document when no env var can carry it. The pair
// is ONE mechanism: declaring half of it is a config error, never a silent
// skip (the honesty rule).
func TestAgentsParseEnvRolesConfigContent(t *testing.T) {
	const path = "/fixtures/agents/x/meta.json"

	full := `{"id":"x","display-name":"X","binary":"xb",` +
		`"env-roles":{"config-content-var":"CFG_VAR",` +
		`"config-content-template":"{\"model\":\"openai/{{MODEL}}\"}"}}`
	a, err := agentsParseMeta([]byte(full), path)
	if err != nil {
		t.Fatalf("full pair: %v", err)
	}
	er := a.EnvRoles
	if er.ConfigContentVar != "CFG_VAR" {
		t.Errorf("config-content-var: got %q", er.ConfigContentVar)
	}
	if er.ConfigContentTemplate != `{"model":"openai/{{MODEL}}"}` {
		t.Errorf("config-content-template: got %q", er.ConfigContentTemplate)
	}

	halves := []string{
		`{"id":"x","display-name":"X","binary":"xb","env-roles":{"config-content-var":"CFG_VAR"}}`,
		`{"id":"x","display-name":"X","binary":"xb","env-roles":{"config-content-template":"{}"}}`,
	}
	for i, h := range halves {
		if _, err := agentsParseMeta([]byte(h), path); err == nil {
			t.Errorf("half pair %d: must be an error, got nil", i)
		} else if !strings.Contains(err.Error(), "config-content") {
			t.Errorf("half pair %d: error must name config-content: %v", i, err)
		}
	}
}

// TestAgentConfigContentRendering — the renderer is pure string substitution
// over the template the adapter declares: the framework substitutes its three
// runtime facts and never interprets the document's format. A placeholder the
// framework does not own rides through untouched.
func TestAgentConfigContentRendering(t *testing.T) {
	const tmpl = `{"model":"openai/{{MODEL}}","options":{"baseURL":"{{BASE_URL}}/v1","apiKey":"{{API_KEY}}"}}`
	got := agentConfigContent(tmpl, "eng/model-x", "http://localhost:8000", "vllm")
	want := `{"model":"openai/eng/model-x","options":{"baseURL":"http://localhost:8000/v1","apiKey":"vllm"}}`
	if got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
	got2 := agentConfigContent(`{"a":"{{OTHER}}","b":"{{MODEL}}"}`, "m", "u", "k")
	if want2 := `{"a":"{{OTHER}}","b":"m"}`; got2 != want2 {
		t.Errorf("unknown placeholder must ride through: got %q want %q", got2, want2)
	}
	if got3 := agentConfigContent("", "m", "u", "k"); got3 != "" {
		t.Errorf("empty template: got %q", got3)
	}
}

// TestAgentsParseConfigFiles — LOCA-236 (operator decision on the
// LOCA-227 thread, option A — the file variant): an agent whose config can
// only arrive as FILES under a config dir (pi: the models.json provider
// entry plus the settings.json defaults — measured 2026-12-23: no base-URL
// or model env var exists, no inline-config env) declares config-files:
// the dir var the framework exports, the framework-owned dir, and the file
// templates. The three keys are declared together — half a block is a
// validation error, exactly like the config-content pair (LOCA-235's
// discipline).
func TestAgentsParseConfigFiles(t *testing.T) {
	const path = "/fixtures/agents/x/meta.json"

	full := `{"id":"x","display-name":"X","binary":"xb",` +
		`"config-files":{"dir-var":"AGENT_DIR_VAR","dir":"{{HOME}}/.local/state/agenty/agents/x",` +
		`"files":{"models.json":"{\"model\":\"openai/{{MODEL}}\"}"}}}`
	a, err := agentsParseMeta([]byte(full), path)
	if err != nil {
		t.Fatalf("full block: %v", err)
	}
	cf := a.ConfigFiles
	if cf.DirVar != "AGENT_DIR_VAR" {
		t.Errorf("dir-var: got %q", cf.DirVar)
	}
	if cf.Dir != "{{HOME}}/.local/state/agenty/agents/x" {
		t.Errorf("dir: got %q", cf.Dir)
	}
	if len(cf.Files) != 1 || cf.Files["models.json"] != `{"model":"openai/{{MODEL}}"}` {
		t.Errorf("files: got %v", cf.Files)
	}

	incomplete := []string{
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","dir":"{{HOME}}/d"}}`,
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","files":{"f.json":"{}"}}}`,
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir":"{{HOME}}/d","files":{"f.json":"{}"}}}`,
	}
	for i, h := range incomplete {
		if _, err := agentsParseMeta([]byte(h), path); err == nil {
			t.Errorf("incomplete block %d: must be an error, got nil", i)
		} else if !strings.Contains(err.Error(), "config-files") {
			t.Errorf("incomplete block %d: error must name config-files: %v", i, err)
		}
	}

	bads := []string{
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","dir":"{{HOME}}/d","files":{"f.json":"{}"},"extra":1}}`,
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","dir":"{{BOGUS}}/d","files":{"f.json":"{}"}}}`,
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","dir":"{{HOME}}/d","files":{}}}`,
		`{"id":"x","display-name":"X","binary":"xb","config-files":{"dir-var":"V","dir":"{{HOME}}/d","files":{"f.json":42}}}`,
	}
	for i, b := range bads {
		if _, err := agentsParseMeta([]byte(b), path); err == nil {
			t.Errorf("bad block %d: must be an error, got nil", i)
		}
	}
}

// TestAgentWriteConfigFiles — the writer renders each template with the
// framework's three facts (the same substitution as the config-content
// pair) and writes under the dir, creating it when missing; the same
// rendering on every spawn makes the writes idempotent. A dir path that
// cannot be created is an error — the caller warns and skips the export,
// never handing the session a half-written config dir.
func TestAgentWriteConfigFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := agentTemplateExpand("{{HOME}}/.local/state/agenty/agents/x", "")
	files := map[string]string{
		"models.json":   `{"providers":{"vllm":{"baseUrl":"{{BASE_URL}}/v1","apiKey":"{{API_KEY}}","models":[{"id":"{{MODEL}}"}]}}}`,
		"settings.json": `{"defaultProvider":"vllm","defaultModel":"{{MODEL}}"}`,
	}
	if err := agentWriteConfigFiles(dir, files, "eng/model-x", "http://localhost:8000", "k"); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "models.json"))
	if err != nil {
		t.Fatalf("read models.json: %v", err)
	}
	if want := `{"providers":{"vllm":{"baseUrl":"http://localhost:8000/v1","apiKey":"k","models":[{"id":"eng/model-x"}]}}}`; string(got) != want {
		t.Errorf("models.json = %q, want %q", got, want)
	}
	got2, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if want := `{"defaultProvider":"vllm","defaultModel":"eng/model-x"}`; string(got2) != want {
		t.Errorf("settings.json = %q, want %q", got2, want)
	}
	// Idempotent: the second run rewrites the same bytes without error.
	if err := agentWriteConfigFiles(dir, files, "eng/model-x", "http://localhost:8000", "k"); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got3, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	if string(got3) != string(got) {
		t.Errorf("second write changed the bytes: %q", got3)
	}
	// A dir path that is a regular file cannot be created — an error, never
	// a silent half-write the session would inherit.
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	if err := agentWriteConfigFiles(blocker, files, "m", "u", "k"); err == nil {
		t.Errorf("write into a regular-file path: must be an error, got nil")
	}
}

// TestShippedClaudeMetaMatchesDefault pins the drift guard at unit level:
// the shipped agents/claude-code/meta.json (the repo tree, read relative to
// the package dir) must parse into EXACTLY the compiled-in defaults in
// agentfacts.go. tests/go-agent-defaults.sh case 1 proves the same identity
// behaviourally (byte-identical recorded invocations); this pins every fact
// field, including the ones no launch fixture exercises (settle marker,
// trust prompt, idle rests).
func TestShippedClaudeMetaMatchesDefault(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "agents", "claude-code", "meta.json"))
	if err != nil {
		t.Fatalf("reading the shipped meta.json: %v", err)
	}
	got, err := agentsParseMeta(raw, "agents/claude-code/meta.json")
	if err != nil {
		t.Fatalf("shipped meta.json must parse: %v", err)
	}
	want := defaultAgentAdapter()
	// Source/Dir are loader-set metadata, not agent facts — the compiled-in
	// default labels itself; the parsed shipped tree would carry its own.
	got.Source, got.Dir = want.Source, want.Dir
	// The compiled regexps are compared via their pattern strings (below);
	// two separately compiled regexps are not DeepEqual-comparable.
	got.ReadyRe, got.ProcRe, got.BusyRe = nil, nil, nil
	want.ReadyRe, want.ProcRe, want.BusyRe = nil, nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("shipped meta.json diverges from the compiled-in default:\n got %+v\nwant %+v", got, want)
	}
	if got.ReadyPattern != want.ReadyPattern || got.ProcPattern != want.ProcPattern {
		t.Errorf("pattern strings diverge:\n got %q / %q\nwant %q / %q", got.ReadyPattern, got.ProcPattern, want.ReadyPattern, want.ProcPattern)
	}
}

// TestAgentMcpServersFileExpansion pins LOCA-80's expansion helper: the
// compiled-in default expands to today's ~/.claude.json (the parity
// guarantee — every surface that read the literal now reads this), a
// plugin-declared template expands under the same HOME, and an adapter
// declaring NOTHING stays empty (callers degrade honestly, never guess).
func TestAgentMcpServersFileExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	d := defaultAgentAdapter()
	if got := agentMcpServersFile(&d); got != filepath.Join(home, ".claude.json") {
		t.Errorf("default expansion: got %q, want %q", got, filepath.Join(home, ".claude.json"))
	}

	custom := d
	custom.McpServersFile = "{{HOME}}/.config/stub/servers.json"
	if got := agentMcpServersFile(&custom); got != filepath.Join(home, ".config", "stub", "servers.json") {
		t.Errorf("custom expansion: got %q", got)
	}

	none := d
	none.McpServersFile = ""
	if got := agentMcpServersFile(&none); got != "" {
		t.Errorf("undeclared must stay empty, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// the pin write path (LOCA-68/69): CLI `select`, the wizard's agent step and
// the panel's Agents screen all pin through agentsPinSelection — one
// function, one set of refusals, one seed shape.
// ---------------------------------------------------------------------------

func TestAgentsPinSelection(t *testing.T) {
	stubPath(t, "alpha", "beta") // gamma stays unavailable — availability is a PATH fact
	conf := resolveFixture(t, []string{"alpha", "beta", "gamma"}, nil, "")

	// unknown id: refused with the known-ids list, nothing written
	if _, err := agentsPinSelection(conf, "nope", false); err == nil ||
		!strings.Contains(err.Error(), "unknown agent id") {
		t.Fatalf("unknown id must refuse, got %v", err)
	}
	// unavailable id: refused with the availability reason
	if _, err := agentsPinSelection(conf, "gamma", false); err == nil ||
		!strings.Contains(err.Error(), "not available") {
		t.Fatalf("unavailable id must refuse, got %v", err)
	}
	// missing file, allowCreate=false: the LOCA-68 refusal, naming the path
	if _, err := agentsPinSelection(conf, "alpha", false); err == nil ||
		!strings.Contains(err.Error(), "no agents.json at") {
		t.Fatalf("missing file must refuse when create is not allowed, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(conf, "agents.json")); !os.IsNotExist(err) {
		t.Fatalf("refusals must not create the file: %v", err)
	}

	// allowCreate=true (the wizard): seeds the installer template's note,
	// the whole catalog as candidates and the pick — mode 0644.
	confPath, err := agentsPinSelection(conf, "beta", true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if top["$schema-note"] != "selected pins an agent; candidates = priority order; first available wins" {
		t.Fatalf("seed note wrong: %v", top["$schema-note"])
	}
	if top["selected"] != "beta" {
		t.Fatalf("seed selected wrong: %v", top["selected"])
	}
	cands, _ := json.Marshal(top["candidates"])
	if string(cands) != `["alpha","beta","gamma"]` {
		t.Fatalf("seed candidates wrong: %s", cands)
	}
	if fi, err := os.Stat(confPath); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("agents.json must be mode 0644, got %v %v", fi, err)
	}

	// pin-only swap on the seeded file: selected changes, every other key
	// (the note, the candidates ORDER) survives — the fallback chain keeps
	// its documented meaning (PLAN §4).
	if _, err := agentsPinSelection(conf, "alpha", false); err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	var top2 map[string]any
	if err := json.Unmarshal(raw2, &top2); err != nil {
		t.Fatal(err)
	}
	if top2["selected"] != "alpha" {
		t.Fatalf("pin must swap selected, got %v", top2["selected"])
	}
	cands2, _ := json.Marshal(top2["candidates"])
	if string(cands2) != `["alpha","beta","gamma"]` {
		t.Fatalf("pin must preserve the candidates order, got %s", cands2)
	}
	if top2["$schema-note"] != top["$schema-note"] {
		t.Fatalf("pin must preserve $schema-note")
	}
}
