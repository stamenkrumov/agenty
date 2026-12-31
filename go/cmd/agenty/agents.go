package main

// LOCA-64 — the agent adapter registry (docs/PLAN-plugin-agents.md §2, §4, §5).
//
// This file is the seam where the framework's Claude-specific knowledge gets
// replaced by pluggable adapters. An *agent adapter* describes how to run
// and observe a coding-agent CLI — its binary, launch argv/env, ready/proc
// patterns, idle markers, the OPTIONAL conversation-log location, the
// prompt-injection mode and paste handling — as data in `meta.json`, and
// the registry loads those adapters from two trees:
//
//	shipped: the repo's agents/ tree (deployed to the XDG share dir),
//	         located exe-relative exactly like the tool adapters
//	         (adapters.go → toolsAdaptersDir):
//	           1. $AGENTY_AGENTS_DIR            explicit override (tests, dev)
//	           2. <exe>/../share/agenty/agents  deployed tree (copy mode)
//	           3. <exe>/../agents                repo dev layout
//	plugin:  <confDir>/agents/<id>/ — user adapters. The plugin tree is
//	         merged AFTER the shipped tree, so a plugin may add a new id or
//	         override a shipped one (PLAN §5).
//
// Resolution (PLAN §4) is ONE algorithm every surface asks through
// agentsResolveAgent — the spawn gate, the CLI, the wizard and the panel
// all get the same answer from the same code:
//
//	selected pinned and available     → it wins
//	else the first available candidate → it wins (the reason states the
//	                                      selection's fall-through)
//	else                              → refusal: every candidate named with
//	                                      its reason — never silence
//
// Honesty rules (PLAN §2/§5): an unknown id in the "selected" pin, a
// malformed agents.json or a meta.json that fails schema validation is a
// config ERROR reported at resolve time, naming the offending file or id —
// never silently ignored. An unknown CANDIDATE id does not abort resolution
// (the tools precedent: the resolver reports it and moves on) but is
// reported in the outcome's Skipped list and named in any refusal, so a
// typo can never pass unnoticed. A missing agents.json is a refusal naming
// the path — the installer seeds it — never a silent default.
//
// Availability is a no-launch PATH check (exec.LookPath); a version probe
// is the optional deeper check behind `--probe` (LOCA-68), never here.
//
// LOCA-65: the launch and observation paths now consume the registry —
// wrapper.go, probe.go, actions.go and watchers.go read every claude-shaped
// fact through the resolved adapter (agentfacts.go), never through inline
// literals. The parity harnesses passing UNMODIFIED is the proof that
// nothing changes for today's users: the shipped claude-code adapter and
// the compiled-in default (agentfacts.go → defaultAgentAdapter) carry the
// same facts, and tests/go-agent-defaults.sh pins their identity.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// agentLaunchFlags names the framework's launch-flag ROLES — which argv
// slot each agent's flag belongs in. An empty role means the agent has no
// such flag: the framework skips that feature for this agent instead of
// inventing an argument (capabilities, never ids — PLAN §2).
type agentLaunchFlags struct {
	Bare            string // "bare"            — --bare equivalent
	MCPStrict       string // "mcp-strict"     — strict-mode flag paired with mcp-config
	MCPConfig       string // "mcp-config"     — takes the config path as its value
	Tools           string // "tools"          — takes the tool list as its value
	DisallowedTools string // "disallowed-tools" — takes the denied list as its value
	NoSkills        string // "no-skills"      — slash-commands off
	ExcludeDynamic  string // "exclude-dynamic" — dynamic prompt sections off
	SkipPermissions string // "skip-permissions" — permission prompts off
}

// agentCap is one context-window cap: an exported env var, where its value
// comes from, and how a stale exported value is treated against the model's
// max_model_len.
type agentCap struct {
	Var          string // "var" — the exported name (required)
	EnvFrom      string // "env-from" — read ${ENV_FROM:-default} instead of the var itself
	Default      string // "default" (required) — the value when nothing is exported
	Clamp        bool   // "clamp" — an exported value ABOVE max_model_len is clamped to the default, with a warning
	ModelDerived bool   // "model-derived" — the default is max_model_len - max_model_len/8 when max_model_len is known
}

// agentEnvRoles maps the framework's runtime facts (engine URL, API key,
// resolved model, caps) onto the env NAMES this agent reads. Empty names
// mean the agent has no such knob: the framework skips that export.
type agentEnvRoles struct {
	BaseURLVar    string     // "base-url-var" — ${VAR:-engine URL}
	APIKeyVar     string     // "api-key-var"  — ${VAR:-api-key-default}
	APIKeyDefault string     // "api-key-default"
	ModelVars     []string   // "model-vars" — every name the resolved model is exported to
	Caps          []agentCap // "caps"
	// LOCA-235 (operator decision on the LOCA-227 thread, option A): the
	// config-content pair — for agents whose model can only arrive through
	// their config document (no env var exists), the rendered document rides
	// in an env var. The template is data in meta.json, so env construction
	// stays adapter-generic.
	ConfigContentVar      string // "config-content-var"      — the var the rendered document is exported under
	ConfigContentTemplate string // "config-content-template" — the document template ({{MODEL}}/{{BASE_URL}}/{{API_KEY}})
}

// agentConfigFiles — for agents whose config can only arrive as FILES under a
// config dir (pi: the models.json provider entry plus the settings.json
// defaults — measured 2026-12-23: no base-URL or model env var exists, and no
// inline-config env). The framework renders its three facts into the declared
// templates, writes them under a framework-owned dir and exports that dir
// under dir-var — zero hand config for a framework-spawned session, and the
// user's own config files are never touched.
type agentConfigFiles struct {
	DirVar string            // "dir-var" — the var the framework-owned dir is exported under
	Dir    string            // "dir" — the framework-owned config dir ({{HOME}}/{{PROJECT_ESC}} placeholders)
	Files  map[string]string // "files" — file name → template content ({{MODEL}}/{{BASE_URL}}/{{API_KEY}} placeholders)
}

// agentAdapter is one agents/<id> entry: exactly the capabilities the
// framework needs from a coding agent (the PLAN §2 seam table, extended by
// LOCA-65 with the launch/env/unset facts the extraction needed). The
// exported fields map to meta.json keys; ReadyRe/ProcRe are compiled at
// parse time; Source and Dir are load-time facts, not file fields.
type agentAdapter struct {
	ID              string            // meta "id"
	DisplayName     string            // meta "display-name"
	Binary          string            // meta "binary" — PATH-resolved, never launched for availability
	LaunchArgs      []string          // meta "launch-args" — static argv, right after the binary
	LaunchEnv       map[string]string // meta "launch-env" — static env, applied before the runtime exports (those win on conflict)
	LaunchFlags     agentLaunchFlags  // meta "launch-flags"
	EnvRoles        agentEnvRoles     // meta "env-roles"
	ConfigFiles     agentConfigFiles  // meta "config-files" — the file variant of engine wiring (LOCA-236); zero value = undeclared
	UnsetEnv        []string          // meta "unset-env" — scrubbed from the agent's env at exec AND in the pane's inner shell (one list, both places)
	ReadyPattern    string            // meta "ready-pattern"
	ProcPattern     string            // meta "proc-pattern"
	BusyPattern     string            // meta "busy-pattern" — the explicit mid-turn signal (LOCA-135)
	ReadyRe         *regexp.Regexp    // compiled from ReadyPattern (nil = no pattern declared)
	ProcRe          *regexp.Regexp    // compiled from ProcPattern
	BusyRe          *regexp.Regexp    // compiled from BusyPattern (nil = no pattern declared)
	IdleMarkers     []string          // meta "idle-markers"
	IdlePrompt      string            // meta "idle-prompt" — the REPL input glyph paneIdle strips
	IdleBlankRests  []string          // meta "idle-blank-rests" — post-glyph suffixes that mean an EMPTY input box
	IdleDoneLine    string            // meta "idle-done-line" — OPTIONAL substring marking FINISHED-turn summary lines (claude-code: "· done ") that PERSIST in pane history; paneIdle filters them out of the live-marker scan (LOCA-263). "" = no filtering.
	ConvLogDir      string            // meta "conv-log-dir" — OPTIONAL capability; "" = the agent has none (downstream ops skip honestly, never fake success). {{HOME}}/{{PROJECT_ESC}} placeholders
	McpCacheDir     string            // meta "mcp-cache-dir" — OPTIONAL MCP log cache root ({{HOME}}/{{PROJECT_ESC}}); "" = no MCP-settle gate
	McpServersFile  string            // meta "mcp-servers-file" — the agent's MCP-server registration file the tools resolver reads for availability (LOCA-80). {{HOME}}/{{PROJECT_ESC}} placeholders (the file is machine-wide — {{PROJECT_ESC}} expands to empty); "" = the agent declares none (every tool reads as missing, never guessed)
	McpSettleMarker string            // meta "mcp-settle-marker" — the log line that means "connected"
	TrustPrompt     string            // meta "trust-prompt" — the folder-trust pane text to accept; "" = no trust prompt
	PromptMode      string            // meta "prompt-mode"
	StripPasted     bool              // meta "strip-pasted"
	Source          string            // "shipped" | "plugin" (load-time)
	Dir             string            // the adapter's directory (load-time; for messages)
}

// agentMetaKeys is the complete accepted meta.json key set — an unknown key
// is a validation error (PLAN §5), never something to ignore.
var agentMetaKeys = map[string]bool{
	"id": true, "display-name": true, "binary": true,
	"launch-args": true, "launch-env": true,
	"launch-flags": true, "env-roles": true, "config-files": true, "unset-env": true,
	"ready-pattern": true, "proc-pattern": true, "busy-pattern": true,
	"idle-markers": true, "idle-prompt": true, "idle-blank-rests": true, "idle-done-line": true,
	"conv-log-dir":  true,
	"mcp-cache-dir": true, "mcp-servers-file": true, "mcp-settle-marker": true, "trust-prompt": true,
	"prompt-mode": true, "strip-pasted": true,
}

func agentMetaKeyList() []string {
	out := make([]string, 0, len(agentMetaKeys))
	for k := range agentMetaKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// agentsParseMeta validates one meta.json. Every error names the offending
// file (PLAN §5's honesty rule); required keys are id, display-name and
// binary (a non-empty string each — an unresolvable binary declaration is a
// load error, not something to paper over).
func agentsParseMeta(raw []byte, path string) (agentAdapter, error) {
	var a agentAdapter
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return a, fmt.Errorf("agents: %s: malformed meta.json: %w", path, err)
	}
	if top == nil {
		return a, fmt.Errorf("agents: %s: meta.json is not an object", path)
	}
	for k := range top {
		if !agentMetaKeys[k] {
			return a, fmt.Errorf("agents: %s: unknown key %q (accepted: %s)", path, k, strings.Join(agentMetaKeyList(), ", "))
		}
	}
	for _, req := range []struct {
		key string
		dst *string
	}{
		{"id", &a.ID},
		{"display-name", &a.DisplayName},
		{"binary", &a.Binary},
	} {
		v, ok := top[req.key]
		if !ok {
			return a, fmt.Errorf("agents: %s: missing required key %q", path, req.key)
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return a, fmt.Errorf("agents: %s: key %q must be a string", path, req.key)
		}
		if s == "" {
			return a, fmt.Errorf("agents: %s: key %q must not be empty", path, req.key)
		}
		*req.dst = s
	}
	for _, opt := range []struct {
		key string
		dst *string
	}{
		{"ready-pattern", &a.ReadyPattern},
		{"proc-pattern", &a.ProcPattern},
		{"busy-pattern", &a.BusyPattern},
		{"conv-log-dir", &a.ConvLogDir},
		{"prompt-mode", &a.PromptMode},
		{"idle-prompt", &a.IdlePrompt},
		{"idle-done-line", &a.IdleDoneLine},
		{"mcp-cache-dir", &a.McpCacheDir},
		{"mcp-servers-file", &a.McpServersFile},
		{"mcp-settle-marker", &a.McpSettleMarker},
		{"trust-prompt", &a.TrustPrompt},
	} {
		if v, ok := top[opt.key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return a, fmt.Errorf("agents: %s: key %q must be a string", path, opt.key)
			}
			*opt.dst = s
		}
	}
	if v, ok := top["launch-args"]; ok {
		args, err := agentsStringList(v, path, "launch-args")
		if err != nil {
			return a, err
		}
		a.LaunchArgs = args
	}
	if v, ok := top["idle-markers"]; ok {
		markers, err := agentsStringList(v, path, "idle-markers")
		if err != nil {
			return a, err
		}
		a.IdleMarkers = markers
	}
	// idle-blank-rests: unlike every other list key, EMPTY strings are legal
	// members — "" is the blank input box itself (the glyph alone on a line).
	if v, ok := top["idle-blank-rests"]; ok {
		rests, err := agentsStringList(v, path, "idle-blank-rests")
		if err != nil {
			return a, err
		}
		a.IdleBlankRests = rests
	}
	if v, ok := top["launch-env"]; ok {
		env := map[string]string{}
		if err := json.Unmarshal(v, &env); err != nil {
			return a, fmt.Errorf("agents: %s: key %q must be an object with string values", path, "launch-env")
		}
		a.LaunchEnv = env
	}
	if v, ok := top["launch-flags"]; ok {
		lf, err := agentsParseLaunchFlags(v, path)
		if err != nil {
			return a, err
		}
		a.LaunchFlags = lf
	}
	if v, ok := top["env-roles"]; ok {
		er, err := agentsParseEnvRoles(v, path)
		if err != nil {
			return a, err
		}
		a.EnvRoles = er
	}
	if v, ok := top["config-files"]; ok {
		cf, err := agentsParseConfigFiles(v, path)
		if err != nil {
			return a, err
		}
		a.ConfigFiles = cf
	}
	if v, ok := top["unset-env"]; ok {
		names, err := agentsNonEmptyStringList(v, path, "unset-env")
		if err != nil {
			return a, err
		}
		a.UnsetEnv = names
	}
	if v, ok := top["strip-pasted"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return a, fmt.Errorf("agents: %s: key %q must be a boolean", path, "strip-pasted")
		}
		a.StripPasted = b
	}
	// Path-bearing keys carry {{HOME}} / {{PROJECT_ESC}} placeholders (the
	// framework expands them at use time — agentfacts.go). An unknown or
	// unterminated placeholder is a validation error: a path template that
	// silently mis-expands would point the probes at the wrong directory.
	for _, pk := range []struct {
		key string
		dst *string
	}{
		{"conv-log-dir", &a.ConvLogDir},
		{"mcp-cache-dir", &a.McpCacheDir},
		{"mcp-servers-file", &a.McpServersFile},
	} {
		if err := agentsValidatePlaceholders(*pk.dst, path, pk.key); err != nil {
			return a, err
		}
	}
	// The two patterns compile at parse time — a bad regex is a load error
	// naming the file, never a nil dereference in a probe later.
	if a.ReadyPattern != "" {
		re, err := regexp.Compile(a.ReadyPattern)
		if err != nil {
			return a, fmt.Errorf("agents: %s: key %q is not a valid regular expression: %v", path, "ready-pattern", err)
		}
		a.ReadyRe = re
	}
	if a.ProcPattern != "" {
		re, err := regexp.Compile(a.ProcPattern)
		if err != nil {
			return a, fmt.Errorf("agents: %s: key %q is not a valid regular expression: %v", path, "proc-pattern", err)
		}
		a.ProcRe = re
	}
	// busy-pattern (LOCA-135): the explicit mid-turn signal — the ready
	// footer is persistent chrome (claude shows it mid-turn too), so the
	// drain's busy gate needs a pattern that is ABSENT at rest. Same compile
	// discipline: a bad regex is a load error naming the file.
	if a.BusyPattern != "" {
		re, err := regexp.Compile(a.BusyPattern)
		if err != nil {
			return a, fmt.Errorf("agents: %s: key %q is not a valid regular expression: %v", path, "busy-pattern", err)
		}
		a.BusyRe = re
	}
	return a, nil
}

// agentsNonEmptyStringList is agentsStringList plus the rule that no member
// is empty (env var names and flag roles never are).
func agentsNonEmptyStringList(raw json.RawMessage, path, key string) ([]string, error) {
	out, err := agentsStringList(raw, path, key)
	if err != nil {
		return nil, err
	}
	for _, s := range out {
		if s == "" {
			return nil, fmt.Errorf("agents: %s: key %q must not contain an empty string", path, key)
		}
	}
	return out, nil
}

// agentsValidatePlaceholders rejects any {{...}} placeholder outside the
// accepted family, and any unterminated one.
func agentsValidatePlaceholders(s, path, key string) error {
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			return nil
		}
		j := strings.Index(s[i+2:], "}}")
		if j < 0 {
			return fmt.Errorf("agents: %s: key %q: unterminated {{ placeholder in %q", path, key, s)
		}
		name := s[i+2 : i+2+j]
		if name != "HOME" && name != "PROJECT_ESC" {
			return fmt.Errorf("agents: %s: key %q: unknown placeholder {{%s}} (accepted: {{HOME}}, {{PROJECT_ESC}})", path, key, name)
		}
		s = s[i+2+j+2:]
	}
}

// agentLaunchFlagKeys is the accepted role set inside "launch-flags".
var agentLaunchFlagKeys = []string{
	"bare", "mcp-strict", "mcp-config", "tools",
	"disallowed-tools", "no-skills", "exclude-dynamic", "skip-permissions",
}

func agentsParseLaunchFlags(raw json.RawMessage, path string) (agentLaunchFlags, error) {
	var lf agentLaunchFlags
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return lf, fmt.Errorf("agents: %s: key %q must be an object with string values", path, "launch-flags")
	}
	known := map[string]bool{}
	for _, k := range agentLaunchFlagKeys {
		known[k] = true
	}
	for k := range top {
		if !known[k] {
			return lf, fmt.Errorf("agents: %s: key %q: unknown launch-flag role %q (accepted: %s)", path, "launch-flags", k, strings.Join(agentLaunchFlagKeys, ", "))
		}
	}
	get := func(role string) (string, error) {
		v, ok := top[role]
		if !ok {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("agents: %s: key %q: launch-flag role %q must be a string", path, "launch-flags", role)
		}
		return s, nil
	}
	var err error
	if lf.Bare, err = get("bare"); err != nil {
		return lf, err
	}
	if lf.MCPStrict, err = get("mcp-strict"); err != nil {
		return lf, err
	}
	if lf.MCPConfig, err = get("mcp-config"); err != nil {
		return lf, err
	}
	if lf.Tools, err = get("tools"); err != nil {
		return lf, err
	}
	if lf.DisallowedTools, err = get("disallowed-tools"); err != nil {
		return lf, err
	}
	if lf.NoSkills, err = get("no-skills"); err != nil {
		return lf, err
	}
	if lf.ExcludeDynamic, err = get("exclude-dynamic"); err != nil {
		return lf, err
	}
	if lf.SkipPermissions, err = get("skip-permissions"); err != nil {
		return lf, err
	}
	return lf, nil
}

// agentEnvRoleKeys is the accepted key set inside "env-roles".
var agentEnvRoleKeys = []string{
	"base-url-var", "api-key-var", "api-key-default", "model-vars", "caps",
	"config-content-var", "config-content-template",
}

func agentsParseEnvRoles(raw json.RawMessage, path string) (agentEnvRoles, error) {
	var er agentEnvRoles
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return er, fmt.Errorf("agents: %s: key %q must be an object", path, "env-roles")
	}
	known := map[string]bool{}
	for _, k := range agentEnvRoleKeys {
		known[k] = true
	}
	for k := range top {
		if !known[k] {
			return er, fmt.Errorf("agents: %s: key %q: unknown key %q (accepted: %s)", path, "env-roles", k, strings.Join(agentEnvRoleKeys, ", "))
		}
	}
	get := func(key string) (string, error) {
		v, ok := top[key]
		if !ok {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("agents: %s: key %q: %q must be a string", path, "env-roles", key)
		}
		return s, nil
	}
	var err error
	if er.BaseURLVar, err = get("base-url-var"); err != nil {
		return er, err
	}
	if er.APIKeyVar, err = get("api-key-var"); err != nil {
		return er, err
	}
	if er.APIKeyDefault, err = get("api-key-default"); err != nil {
		return er, err
	}
	if v, ok := top["model-vars"]; ok {
		mv, err := agentsNonEmptyStringList(v, path, "env-roles.model-vars")
		if err != nil {
			return er, err
		}
		er.ModelVars = mv
	}
	if er.ConfigContentVar, err = get("config-content-var"); err != nil {
		return er, err
	}
	if er.ConfigContentTemplate, err = get("config-content-template"); err != nil {
		return er, err
	}
	// The pair is one mechanism (LOCA-235): half a declaration would export
	// nothing to render into — a config error, never a silent skip.
	if (er.ConfigContentVar == "") != (er.ConfigContentTemplate == "") {
		return er, fmt.Errorf("agents: %s: key %q: config-content-var and config-content-template must be declared together", path, "env-roles")
	}
	if v, ok := top["caps"]; ok {
		caps, err := agentsParseCaps(v, path)
		if err != nil {
			return er, err
		}
		er.Caps = caps
	}
	return er, nil
}

// agentCapKeys is the accepted key set of one "caps" entry.
var agentCapKeys = []string{"var", "env-from", "default", "clamp", "model-derived"}

func agentsParseCaps(raw json.RawMessage, path string) ([]agentCap, error) {
	var arr []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, fmt.Errorf("agents: %s: key %q: \"caps\" must be an array of objects", path, "env-roles")
	}
	known := map[string]bool{}
	for _, k := range agentCapKeys {
		known[k] = true
	}
	out := make([]agentCap, 0, len(arr))
	for i, o := range arr {
		for k := range o {
			if !known[k] {
				return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: unknown key %q (accepted: %s)", path, "env-roles", i, k, strings.Join(agentCapKeys, ", "))
			}
		}
		var c agentCap
		v, ok := o["var"]
		if !ok {
			return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: missing required key \"var\"", path, "env-roles", i)
		}
		if err := json.Unmarshal(v, &c.Var); err != nil || c.Var == "" {
			return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: \"var\" must be a non-empty string", path, "env-roles", i)
		}
		v, ok = o["default"]
		if !ok {
			return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: missing required key \"default\"", path, "env-roles", i)
		}
		if err := json.Unmarshal(v, &c.Default); err != nil || c.Default == "" {
			return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: \"default\" must be a non-empty string", path, "env-roles", i)
		}
		if v, ok := o["env-from"]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: \"env-from\" must be a string", path, "env-roles", i)
			}
			c.EnvFrom = s
		}
		if v, ok := o["clamp"]; ok {
			var b bool
			if err := json.Unmarshal(v, &b); err != nil {
				return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: \"clamp\" must be a boolean", path, "env-roles", i)
			}
			c.Clamp = b
		}
		if v, ok := o["model-derived"]; ok {
			var b bool
			if err := json.Unmarshal(v, &b); err != nil {
				return nil, fmt.Errorf("agents: %s: key %q: caps[%d]: \"model-derived\" must be a boolean", path, "env-roles", i)
			}
			c.ModelDerived = b
		}
		out = append(out, c)
	}
	return out, nil
}

// agentConfigFileKeys is the accepted key set inside "config-files". The
// three keys are one mechanism (LOCA-236): half a block would export a dir
// that holds nothing, or write files nowhere to point at.
var agentConfigFileKeys = []string{"dir-var", "dir", "files"}

func agentsParseConfigFiles(raw json.RawMessage, path string) (agentConfigFiles, error) {
	var cf agentConfigFiles
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return cf, fmt.Errorf("agents: %s: key %q must be an object", path, "config-files")
	}
	known := map[string]bool{}
	for _, k := range agentConfigFileKeys {
		known[k] = true
	}
	for k := range top {
		if !known[k] {
			return cf, fmt.Errorf("agents: %s: key %q: unknown key %q (accepted: %s)", path, "config-files", k, strings.Join(agentConfigFileKeys, ", "))
		}
	}
	get := func(key string) (string, error) {
		v, ok := top[key]
		if !ok {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("agents: %s: key %q: %q must be a string", path, "config-files", key)
		}
		return s, nil
	}
	var err error
	if cf.DirVar, err = get("dir-var"); err != nil {
		return cf, err
	}
	if cf.Dir, err = get("dir"); err != nil {
		return cf, err
	}
	if v, ok := top["files"]; ok {
		if err := json.Unmarshal(v, &cf.Files); err != nil {
			return cf, fmt.Errorf("agents: %s: key %q: \"files\" must be an object of string values", path, "config-files")
		}
	}
	// The three keys declare together — exactly like the config-content pair
	// (LOCA-235's discipline): a block missing one declares nothing usable.
	if cf.DirVar == "" || cf.Dir == "" || len(cf.Files) == 0 {
		return cf, fmt.Errorf("agents: %s: key %q: dir-var, dir and files (at least one entry) must be declared together", path, "config-files")
	}
	// The dir is a path template — the same placeholder validation the
	// path-bearing keys get, at parse time.
	if err := agentsValidatePlaceholders(cf.Dir, path, "config-files.dir"); err != nil {
		return cf, err
	}
	return cf, nil
}

// agentConfigContent renders one adapter's config-content template (LOCA-235):
// the framework's three runtime facts — the resolved model, the engine URL and
// the API key — substituted into the {{MODEL}}/{{BASE_URL}}/{{API_KEY}}
// placeholders the template declares. Pure string substitution: the document's
// format is the adapter's business, and a placeholder the framework does not
// own rides through untouched.
func agentConfigContent(template, model, engineURL, apiKey string) string {
	out := template
	out = strings.ReplaceAll(out, "{{MODEL}}", model)
	out = strings.ReplaceAll(out, "{{BASE_URL}}", engineURL)
	out = strings.ReplaceAll(out, "{{API_KEY}}", apiKey)
	return out
}

// agentWriteConfigFiles renders each declared template with the framework's
// three runtime facts (the same substitution as the config-content pair) and
// writes the result under dir, creating it when missing. Every spawn rewrites
// the same bytes, so the dir is idempotent by construction — a stale file
// never survives a later spawn with different facts. A dir that cannot be
// created (or written) is an error: the caller warns and skips the dir-var
// export, so a session never inherits a config dir the framework failed to
// fully write.
func agentWriteConfigFiles(dir string, files map[string]string, model, engineURL, apiKey string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("config-files: create dir %s: %w", dir, err)
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		rendered := agentConfigContent(files[n], model, engineURL, apiKey)
		if err := os.WriteFile(filepath.Join(dir, n), []byte(rendered), 0o644); err != nil {
			return fmt.Errorf("config-files: write %s: %w", filepath.Join(dir, n), err)
		}
	}
	return nil
}

// agentsStringList decodes an optional array-of-strings key.
func agentsStringList(raw json.RawMessage, path, key string) ([]string, error) {
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("agents: %s: key %q must be an array of strings", path, key)
	}
	return out, nil
}

// agentRegistry is a loaded agents tree pair (shipped + plugin, plugin
// already merged over shipped by id).
type agentRegistry struct {
	found bool // at least one adapter loaded
	byID  map[string]agentAdapter
	ids   []string // sorted — for "known ids" messages
}

// agentsLoadRegistry loads both trees. Entry dirs are visited in filename
// order (os.ReadDir sorts — deterministic); a tree-level file (README.md)
// is not an adapter and is skipped, but a subdirectory WITHOUT a parseable
// meta.json is a hard error naming the file — the shipped contract is
// strict on both sides, so a typo'd plugin can never half-load. A missing
// tree is normal (no plugins installed yet) and yields no adapters.
//
// LOCA-70: a directory whose name starts with "_" is a template/scratch
// entry and is NEVER loaded — the skip happens BEFORE meta.json is read,
// so the shipped agents/_template/ example stays inert on every machine
// and a half-filled template in a user's plugin tree can never break
// registry loading (TestAgentsLoadRegistrySkipsUnderscoreDirs).
func agentsLoadRegistry(shippedDir, pluginDir string) (*agentRegistry, error) {
	reg := &agentRegistry{byID: map[string]agentAdapter{}}
	for _, src := range []struct {
		dir    string
		source string
	}{
		{shippedDir, "shipped"},
		{pluginDir, "plugin"}, // merged after shipped: a plugin may add or override ids
	} {
		if src.dir == "" {
			continue
		}
		ents, err := os.ReadDir(src.dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue // tree absent — nothing to load from it
			}
			return nil, fmt.Errorf("agents: cannot read %s: %w", src.dir, err)
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if strings.HasPrefix(e.Name(), "_") {
				continue // `_`-prefixed = template/scratch, never an adapter (LOCA-70)
			}
			metaPath := filepath.Join(src.dir, e.Name(), "meta.json")
			raw, err := os.ReadFile(metaPath)
			if err != nil {
				return nil, fmt.Errorf("agents: %s: meta.json unreadable: %w", metaPath, err)
			}
			a, err := agentsParseMeta(raw, metaPath)
			if err != nil {
				return nil, err
			}
			a.Source = src.source
			a.Dir = filepath.Join(src.dir, e.Name())
			reg.byID[a.ID] = a // a later tree replaces an earlier id: plugin wins
		}
	}
	reg.found = len(reg.byID) > 0
	for id := range reg.byID {
		reg.ids = append(reg.ids, id)
	}
	sort.Strings(reg.ids)
	return reg, nil
}

// agentsShippedDir resolves the shipped agents tree (lookup order mirrors
// toolsAdaptersDir — adapters.go).
func agentsShippedDir() string {
	if d := os.Getenv("AGENTY_AGENTS_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	for _, cand := range []string{
		filepath.Join(base, "..", "share", "agenty", "agents"),
		filepath.Join(base, "..", "agents"),
	} {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
	}
	return ""
}

// agentsConfDir mirrors toolsConfDir: AGENTY_CONFIG_DIR when set,
// ~/.config/agenty otherwise. The CLI, wizard and panel entry points (LOCA-68/69)
// resolve through here; agentsResolveAgent takes the dir explicitly so every
// caller — including the tests — controls what it reads.
func agentsConfDir() string {
	return envStr("AGENTY_CONFIG_DIR", filepath.Join(os.Getenv("HOME"), ".config", "agenty"))
}

// agentsAvailable is the no-launch availability check (PLAN §2): the binary
// must be resolvable on PATH. Returns the human-readable why when not.
func agentsAvailable(a *agentAdapter) (bool, string) {
	if _, err := exec.LookPath(a.Binary); err != nil {
		return false, fmt.Sprintf("binary %q not found on PATH", a.Binary)
	}
	return true, ""
}

// agentsResolveOutcome is one resolve call's answer: the adapter when one
// resolved, the plain-language reason either way (which rule fired, or why
// nothing is available — every candidate named with its reason), and the
// candidate ids the registry does not know (reported, never silently
// skipped — the tools precedent for unknown ids).
type agentsResolveOutcome struct {
	Adapter *agentAdapter // nil = refusal
	Reason  string
	Skipped []string
}

// agentsConfig is the parsed agents.json (PLAN §4).
type agentsConfig struct {
	Candidates []string
	Selected   string
}

// agentsParseConfig validates the shape: top-level object; the known keys
// ("$schema-note", "candidates", "selected") only; candidates an array of
// non-empty strings; selected a string. Id validation against the loaded
// registry happens in the caller — it needs the registry for that.
func agentsParseConfig(raw []byte, path string) (agentsConfig, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return agentsConfig{}, fmt.Errorf("agents: %s: malformed agents.json: %w", path, err)
	}
	if top == nil {
		return agentsConfig{}, fmt.Errorf("agents: %s: agents.json is not an object", path)
	}
	for k := range top {
		switch k {
		case "$schema-note", "candidates", "selected":
		default:
			return agentsConfig{}, fmt.Errorf("agents: %s: unknown key %q (accepted: \"$schema-note\", \"candidates\", \"selected\")", path, k)
		}
	}
	var cfg agentsConfig
	if v, ok := top["candidates"]; ok {
		if err := json.Unmarshal(v, &cfg.Candidates); err != nil {
			return agentsConfig{}, fmt.Errorf("agents: %s: \"candidates\" must be an array of strings", path)
		}
		for _, id := range cfg.Candidates {
			if id == "" {
				return agentsConfig{}, fmt.Errorf("agents: %s: \"candidates\" must not contain an empty id", path)
			}
		}
	}
	if v, ok := top["selected"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return agentsConfig{}, fmt.Errorf("agents: %s: \"selected\" must be a string", path)
		}
		cfg.Selected = s
	}
	return cfg, nil
}

func agentsKnownIDs(ids []string) string {
	if len(ids) == 0 {
		return "none — no agent adapters loaded"
	}
	return strings.Join(ids, ", ")
}

// agentsResolveAgent is THE resolution algorithm (PLAN §4) — the single
// place CLI, panel, wizard and watcher ask "which agent?". See the file
// header for the algorithm and the honesty rules; the refusals name every
// candidate with its reason and are never silent.
func agentsResolveAgent(confDir string) (agentsResolveOutcome, error) {
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(confDir, "agents"))
	if err != nil {
		return agentsResolveOutcome{}, err
	}
	confPath := filepath.Join(confDir, "agents.json")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return agentsResolveOutcome{Reason: fmt.Sprintf("no agents.json at %s — the installer seeds it from the repo template (config/agents.json); nothing can resolve until then", confPath)}, nil
		}
		return agentsResolveOutcome{}, fmt.Errorf("agents: %s: unreadable: %w", confPath, err)
	}
	cfg, err := agentsParseConfig(raw, confPath)
	if err != nil {
		return agentsResolveOutcome{}, err
	}
	// An unknown SELECTED id is a config error (the pin names nothing the
	// registry knows); an unknown candidate id is reported and skipped.
	if cfg.Selected != "" {
		if _, ok := reg.byID[cfg.Selected]; !ok {
			return agentsResolveOutcome{}, fmt.Errorf("agents: %s: unknown agent id %q in \"selected\" (known ids: %s)", confPath, cfg.Selected, agentsKnownIDs(reg.ids))
		}
	}
	out := agentsResolveOutcome{}
	for _, id := range cfg.Candidates {
		if _, ok := reg.byID[id]; !ok {
			out.Skipped = append(out.Skipped, id)
		}
	}
	if cfg.Selected == "" && len(cfg.Candidates) == 0 {
		return agentsResolveOutcome{Reason: "agents.json pins no selection and lists no candidates — nothing to resolve (new sessions refused)"}, nil
	}
	// 1) the selected pin wins when available
	if cfg.Selected != "" {
		a := reg.byID[cfg.Selected]
		if ok, _ := agentsAvailable(&a); ok {
			out.Adapter = &a
			out.Reason = fmt.Sprintf("selected agent %q is available", a.ID)
			return out, nil
		}
	}
	// 2) else the first available candidate wins — the reason states why
	// the pin fell through, so an operator sees the whole story.
	fallbackNote := ""
	if cfg.Selected != "" {
		// The available case already returned above — here the pin is
		// unavailable, and the note carries that into the fallback/refusal.
		a := reg.byID[cfg.Selected]
		if ok, why := agentsAvailable(&a); !ok {
			fallbackNote = fmt.Sprintf("selected agent %q unavailable (%s) — ", a.ID, why)
		}
	}
	for _, id := range cfg.Candidates {
		a, ok := reg.byID[id]
		if !ok {
			continue // unknown candidates never win; they are reported below
		}
		if avail, _ := agentsAvailable(&a); avail {
			out.Adapter = &a
			out.Reason = fallbackNote + fmt.Sprintf("first available candidate %q", a.ID)
			return out, nil
		}
	}
	// 3) refusal — every candidate named with its reason, never silence.
	parts := make([]string, 0, len(cfg.Candidates))
	for _, id := range cfg.Candidates {
		if a, ok := reg.byID[id]; ok {
			_, why := agentsAvailable(&a)
			parts = append(parts, fmt.Sprintf("%s (%s)", id, why))
		} else {
			parts = append(parts, fmt.Sprintf("%s (unknown id — not in the registry)", id))
		}
	}
	reason := "no agent available — new sessions refused"
	if len(parts) > 0 {
		reason += ": " + strings.Join(parts, ", ")
	} else {
		reason += " (no candidates listed)"
	}
	out.Reason = fallbackNote + reason
	return out, nil
}
