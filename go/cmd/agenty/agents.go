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
// Nothing in the launch path consumes this registry yet: LOCA-65 extracts
// the claude-code facts behind this interface, and the parity harnesses
// passing unmodified is the proof that nothing changes for today's users
// until then.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// agentAdapter is one agents/<id> entry: exactly the capabilities the
// framework needs from a coding agent (the PLAN §2 seam table). The first
// ten fields map 1:1 to meta.json keys; Source and Dir are load-time facts,
// not file fields.
type agentAdapter struct {
	ID           string            // meta "id"
	DisplayName  string            // meta "display-name"
	Binary       string            // meta "binary" — PATH-resolved, never launched for availability
	LaunchArgs   []string          // meta "launch-args" (static argv; LOCA-65 may extend the shape for dynamic argv)
	LaunchEnv    map[string]string // meta "launch-env"
	ReadyPattern string            // meta "ready-pattern"
	ProcPattern  string            // meta "proc-pattern"
	IdleMarkers  []string          // meta "idle-markers"
	ConvLogDir   string            // meta "conv-log-dir" — OPTIONAL capability; "" = the agent has none (downstream ops skip honestly, never fake success)
	PromptMode   string            // meta "prompt-mode"
	StripPasted  bool              // meta "strip-pasted"
	Source       string            // "shipped" | "plugin" (load-time)
	Dir          string            // the adapter's directory (load-time; for messages)
}

// agentMetaKeys is the complete accepted meta.json key set — an unknown key
// is a validation error (PLAN §5), never something to ignore.
var agentMetaKeys = map[string]bool{
	"id": true, "display-name": true, "binary": true,
	"launch-args": true, "launch-env": true,
	"ready-pattern": true, "proc-pattern": true,
	"idle-markers": true, "conv-log-dir": true,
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
		{"conv-log-dir", &a.ConvLogDir},
		{"prompt-mode", &a.PromptMode},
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
	if v, ok := top["launch-env"]; ok {
		env := map[string]string{}
		if err := json.Unmarshal(v, &env); err != nil {
			return a, fmt.Errorf("agents: %s: key %q must be an object with string values", path, "launch-env")
		}
		a.LaunchEnv = env
	}
	if v, ok := top["strip-pasted"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return a, fmt.Errorf("agents: %s: key %q must be a boolean", path, "strip-pasted")
		}
		a.StripPasted = b
	}
	return a, nil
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
