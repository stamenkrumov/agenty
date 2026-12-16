package main

// LOCA-72 — the LLM endpoint registry (docs/PLAN-llm-api.md §2, §6).
//
// This file is the seam that replaces the single welded-in engine URL with a
// persistent, user-editable registry: ~/.config/agenty/endpoints.json lists
// every LLM API endpoint the framework may talk to. Each entry carries an
// id (the JSON key), a display name, a FLAVOR (vllm / openai / anthropic), a
// base URL, an optional model pin, and the NAME of the environment variable
// that holds its API key — never the key itself (the mcp-keep precedent: the
// repo tracks templates with placeholders, never credentials).
//
// A flavor is a named probe-and-mapping PROFILE (endpointFlavorProfiles, the
// one place a flavor is defined): what its reachability probe is and what it
// may be read for (metrics, model list). The code branches on the profile's
// fields, never on flavor-name strings at call sites — the LOCA-67
// capability rule, applied to endpoints. Adding a flavor is adding a profile.
//
// Resolution (PLAN §2) is ONE algorithm every surface asks through
// endpointsResolve — wrapper spawn, watcher probe, CLI, panel and wizard
// (the later outcomes of LOCA-60) all get the same answer from the same code:
//
//	explicit env override (AGENTY_VLLM_URL, with AGENTY_MODEL riding along)
//	  wins FIRST — backward compatibility and the parity harnesses' contract;
//	  the escape hatch works even with no endpoints.json on the machine
//	else the instance source decides (LOCA-106, PLAN-cloud-llm-toggle §3):
//	  "harness" → the agent CLI's own subscription serves the sessions — no
//	  endpoint, no probe, no model pin, no refusal (the catalog waits
//	  untouched); "endpoint" (the default — a missing key means endpoint) →
//	  the algorithm below, untouched
//	else the selected endpoint, if present, key-set and reachable → it wins
//	else the first reachable candidate → it wins (the reason states the
//	  selection's fall-through)
//	else → refusal naming every candidate and why (unreachable / missing key
//	  env / unknown id) — never silence, never a guess
//
// LOCA-106 (docs/PLAN-cloud-llm-toggle.md §3) grows the registry one level
// up: the top-level "instance" key names WHERE a session's model comes from
// — "endpoint" (the registry, today's behavior, byte for byte) or "harness"
// (the agent CLI's own subscription — its own login, its own model, its own
// quota; the framework injects no endpoint and probes no engine, and never
// reads, stores or copies a credential). One resolve step sits between the
// escape hatch and the catalog, and endpointsSetInstance is the one write
// path the CLI, the wizard and the panel share. A machine that never
// touches the feature has no key and resolves exactly as today (the parity
// contract, PLAN §6).
//
// Honesty rules (the LOCA-64 precedent, verbatim): a malformed
// endpoints.json, an unknown key, a missing field or a credential-shaped
// value where a key env NAME belongs is a config ERROR reported at resolve
// time, naming the offending file — never silently ignored. An unknown id in
// the "selected" pin is the same hard error; an unknown CANDIDATE id does
// not abort resolution but is reported in the outcome's Skipped list and
// named in any refusal. A missing endpoints.json is a refusal naming the
// path — the installer seeds it — never a silent default.
//
// Parity (PLAN §6): the shipped template seeds exactly one endpoint
// (local-vllm, http://localhost:8000, vllm, selected), so a machine that
// never touches the feature behaves byte-identically to today. This task
// lands the registry only — no consumer is rewired yet (LOCA-73/74/75 wire
// the wrapper, watcher and CLI through endpointsResolve), which is also why
// both parity harnesses pass unmodified.

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ----------------------------------------------------------------- flavors

// endpointFlavorProfile is a named probe-and-mapping profile (PLAN §2).
// ProbePath and MetricsPath are appended to the endpoint's base_url; an
// empty ProbePath with DialHost set means reachability is a TCP dial of the
// host (the anthropic row: no unauthenticated models endpoint exists, so
// nothing may be probed over HTTP and nothing may be faked).
type endpointFlavorProfile struct {
	Flavor      string // the registry key: "vllm", "openai", "anthropic"
	ProbePath   string // HTTP GET {base_url}{ProbePath}, 2xx = reachable; "" = no HTTP probe
	DialHost    bool   // true = reachability falls back to a TCP dial of base_url's host
	MetricsPath string // engine metrics readable from {base_url}{MetricsPath}; "" = none — an honest skip (LOCA-74)
	ListsModels bool   // true = the probe response is the served model list
}

// endpointFlavorProfiles — the flavor profiles in ONE place (PLAN §2). Call
// sites go through endpointProfileFor and branch on the profile's fields;
// a flavor-name string at a call site is a review failure (the LOCA-67 AC#2
// discipline).
var endpointFlavorProfiles = map[string]endpointFlavorProfile{
	"vllm": {
		Flavor:      "vllm",
		ProbePath:   "/v1/models",
		MetricsPath: "/metrics",
		ListsModels: true,
	},
	"openai": {
		Flavor:      "openai",
		ProbePath:   "/v1/models",
		ListsModels: true,
	},
	"anthropic": {
		Flavor:   "anthropic",
		DialHost: true,
	},
}

func endpointProfileFor(flavor string) (endpointFlavorProfile, bool) {
	p, ok := endpointFlavorProfiles[flavor]
	return p, ok
}

// endpointFlavorNames renders the known flavors for error messages
// (sorted, so the message is stable).
func endpointFlavorNames() string {
	names := make([]string, 0, len(endpointFlavorProfiles))
	for name := range endpointFlavorProfiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// ------------------------------------------------------- instance source

// The instance source (LOCA-106, PLAN-cloud-llm-toggle §2/§3): one named
// setting with two equivalent answers to "where does a session's model come
// from?". endpointInstances is single-sourced the way the key lists are —
// the parser validates against it, the writer validates against it, and the
// error messages render it.
const (
	instanceEndpoint = "endpoint" // the default — the registry serves the sessions (today's behavior)
	instanceHarness  = "harness"  // the agent CLI's own subscription serves the sessions (opt-in)
)

var endpointInstances = []string{instanceEndpoint, instanceHarness}

func endpointInstanceKnown(value string) bool {
	for _, v := range endpointInstances {
		if v == value {
			return true
		}
	}
	return false
}

func endpointInstanceList() string {
	return strings.Join(endpointInstances, ", ")
}

// ------------------------------------------------------------------ schema

// endpointEntry is one parsed registry member. APIKeyEnv is the NAME of the
// environment variable holding the key ("" = the endpoint needs no key); the
// key value never lives in the file and is never read here.
type endpointEntry struct {
	ID        string
	Name      string
	Flavor    string
	BaseURL   string
	APIKeyEnv string
	Model     string // "" = auto-detect (today's behavior); else a pinned model id
}

// endpointsConfig is the parsed endpoints.json (PLAN §2; the "instance" key
// is LOCA-106, PLAN-cloud-llm-toggle §3).
type endpointsConfig struct {
	Candidates []string
	Selected   string
	Instance   string // "endpoint" (the default — a missing key means it) or "harness"
	Endpoints  map[string]endpointEntry
}

// endpointEnvNameRe pins what may stand in api_key_env: a shell-style env
// var NAME (or the empty string). A credential-shaped value fails this and is
// refused by name — the file may never carry a key, only the name of the
// variable that holds it.
var endpointEnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// endpointCredentialRe mirrors the secrets-hygiene check's credential-shaped
// patterns (tests/smoke.sh). Some credential values are ALSO valid env-var
// name characters (a long "paca_…" token, for one), so the name-shape regex
// alone cannot catch them — the file must refuse them by pattern too. The
// two checks must stay in sync: a pattern added to the hygiene grep belongs
// here as well.
var endpointCredentialRe = regexp.MustCompile(`sk-[A-Za-z0-9]{20,}|paca_[A-Za-z0-9]{20,}|BEGIN [A-Z ]*PRIVATE KEY`)

// endpointTopKeys / endpointEntryKeys — the canonical accepted-key lists,
// single-sourced (LOCA-77): the parser validates against them, the error
// messages render them, and the doc-drift guard (TestAgentsEndpointsDocFields)
// asserts the guide carries the same set — docs and schema can never drift
// silently (the LOCA-70 doc-matches-code rule).
var endpointTopKeys = []string{"$schema-note", "instance", "candidates", "selected", "endpoints"}
var endpointEntryKeys = []string{"name", "flavor", "base_url", "api_key_env", "model"}

func endpointKeySet(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

var endpointTopKeySet = endpointKeySet(endpointTopKeys)
var endpointEntryKeySet = endpointKeySet(endpointEntryKeys)

// endpointKeyList renders the accepted keys the way the error messages have
// always shown them: quoted, comma-separated, in declaration order.
func endpointKeyList(keys []string) string {
	q := make([]string, len(keys))
	for i, k := range keys {
		q[i] = fmt.Sprintf("%q", k)
	}
	return strings.Join(q, ", ")
}

// endpointsRequiredString reads a required string field of an object, with
// the error naming the file and the field. Missing, null and non-strings
// are all errors — the strict-meta precedent (LOCA-64): a typo can never
// pass unnoticed.
func endpointsRequiredString(fields map[string]json.RawMessage, key, path, where string) (string, error) {
	raw, ok := fields[key]
	if !ok {
		return "", fmt.Errorf("endpoints: %s: %s is missing %q", path, where, key)
	}
	if string(raw) == "null" {
		return "", fmt.Errorf("endpoints: %s: %s: %q must be a string, not null", path, where, key)
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("endpoints: %s: %s: %q must be a string", path, where, key)
	}
	return out, nil
}

// endpointsParseConfig validates the shape strictly (PLAN §2): top-level
// object with only the known keys; candidates an array of non-empty strings;
// selected a string; endpoints REQUIRED, every entry an object with exactly
// the five known keys, a known flavor, an absolute http(s) base_url and an
// api_key_env that is either empty or a valid env var NAME. Every error
// names the offending file.
func endpointsParseConfig(raw []byte, path string) (endpointsConfig, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return endpointsConfig{}, fmt.Errorf("endpoints: %s: malformed endpoints.json: %w", path, err)
	}
	if top == nil {
		return endpointsConfig{}, fmt.Errorf("endpoints: %s: endpoints.json is not an object", path)
	}
	for k := range top {
		if !endpointTopKeySet[k] {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: unknown key %q (accepted: %s)", path, k, endpointKeyList(endpointTopKeys))
		}
	}
	var cfg endpointsConfig
	if v, ok := top["candidates"]; ok {
		if err := json.Unmarshal(v, &cfg.Candidates); err != nil {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"candidates\" must be an array of strings", path)
		}
		for _, id := range cfg.Candidates {
			if id == "" {
				return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"candidates\" must not contain an empty id", path)
			}
		}
	}
	if v, ok := top["selected"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"selected\" must be a string", path)
		}
		cfg.Selected = s
	}
	// The instance source (LOCA-106) — optional, and the strict-parser rules
	// carry over: a non-string or an unknown value is a config error naming
	// the file. A missing key means endpoint (the parity contract, PLAN §6).
	if v, ok := top["instance"]; ok {
		if string(v) == "null" {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"instance\" must be a string, not null", path)
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"instance\" must be a string", path)
		}
		if !endpointInstanceKnown(s) {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: unknown instance %q (accepted: %s)", path, s, endpointInstanceList())
		}
		cfg.Instance = s
	}
	if cfg.Instance == "" {
		cfg.Instance = instanceEndpoint
	}
	rawEps, ok := top["endpoints"]
	if !ok {
		return endpointsConfig{}, fmt.Errorf("endpoints: %s: is missing \"endpoints\"", path)
	}
	var eps map[string]json.RawMessage
	if err := json.Unmarshal(rawEps, &eps); err != nil {
		return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"endpoints\" must be an object of endpoint definitions", path)
	}
	cfg.Endpoints = map[string]endpointEntry{}
	for id, rawEp := range eps {
		if id == "" {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: \"endpoints\" must not contain an empty id", path)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rawEp, &fields); err != nil {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: endpoint %q is not an object", path, id)
		}
		where := fmt.Sprintf("endpoint %q", id)
		for k := range fields {
			if !endpointEntryKeySet[k] {
				return endpointsConfig{}, fmt.Errorf("endpoints: %s: %s: unknown key %q (accepted: %s)", path, where, k, endpointKeyList(endpointEntryKeys))
			}
		}
		var ep endpointEntry
		var err error
		if ep.Name, err = endpointsRequiredString(fields, "name", path, where); err != nil {
			return endpointsConfig{}, err
		}
		if ep.Name == "" {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: %s: \"name\" must not be empty", path, where)
		}
		if ep.Flavor, err = endpointsRequiredString(fields, "flavor", path, where); err != nil {
			return endpointsConfig{}, err
		}
		if _, known := endpointProfileFor(ep.Flavor); !known {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: %s: unknown flavor %q (known flavors: %s)", path, where, ep.Flavor, endpointFlavorNames())
		}
		if ep.BaseURL, err = endpointsRequiredString(fields, "base_url", path, where); err != nil {
			return endpointsConfig{}, err
		}
		if u, perr := url.Parse(ep.BaseURL); perr != nil || u.Scheme == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: %s: \"base_url\" must be an absolute http(s) URL (got %q)", path, where, ep.BaseURL)
		}
		if ep.APIKeyEnv, err = endpointsRequiredString(fields, "api_key_env", path, where); err != nil {
			return endpointsConfig{}, err
		}
		if ep.APIKeyEnv != "" && (!endpointEnvNameRe.MatchString(ep.APIKeyEnv) || endpointCredentialRe.MatchString(ep.APIKeyEnv)) {
			return endpointsConfig{}, fmt.Errorf("endpoints: %s: %s: \"api_key_env\" must be the NAME of an environment variable (e.g. MY_API_KEY), never a credential value", path, where)
		}
		if ep.Model, err = endpointsRequiredString(fields, "model", path, where); err != nil {
			return endpointsConfig{}, err
		}
		ep.ID = id
		cfg.Endpoints[id] = ep
	}
	return cfg, nil
}

// endpointsKnownIDs renders the registry ids for error messages (sorted).
func endpointsKnownIDs(eps map[string]endpointEntry) string {
	ids := make([]string, 0, len(eps))
	for id := range eps {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return "none — no endpoints defined"
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}

// ---------------------------------------------------------------- resolve

// endpointOverride is the env escape hatch (PLAN §2): AGENTY_VLLM_URL wins
// over everything, AGENTY_MODEL rides along when set. It is not a registry
// member — it carries no id and is never written back.
type endpointOverride struct {
	BaseURL string
	Model   string // "" when AGENTY_MODEL is unset
}

// endpointResolveOutcome is what every surface gets from the one resolve
// call: either a registry Endpoint, an Override (the escape hatch), the
// subscription outcome under instance: harness (LOCA-106 — no endpoint, no
// probe, no model pin), or a refusal named in Reason. Skipped lists unknown
// candidate ids — reported, never fatal (the agents precedent, LOCA-64).
type endpointResolveOutcome struct {
	Endpoint *endpointEntry
	Override *endpointOverride
	// Instance is the instance source that drove the resolution (LOCA-106):
	// "endpoint" or "harness" whenever the registry was read. It is EMPTY
	// under the override and the missing-file outcome — the mode was not
	// consulted (the registry is not read / does not exist). Surfaces branch
	// on Instance == instanceHarness, never on the empty value.
	Instance string
	Reason   string
	Skipped  []string
}

// endpointProbe reports whether an endpoint is reachable and, if not, why.
// It is a seam, not a constant: unit tests inject hermetic stubs and never
// touch the network; production passes defaultEndpointProbe.
type endpointProbe func(ep endpointEntry) (reachable bool, why string)

// endpointsUsable gates an endpoint on two honest facts before its probe is
// even consulted: a named key env var must actually be set (a key named in
// the file but absent from the environment makes the endpoint unusable —
// refused by name, never guessed), and the flavor profile's reachability
// probe must succeed.
func endpointsUsable(ep endpointEntry, getenv func(string) string, probe endpointProbe) (bool, string) {
	if ep.APIKeyEnv != "" && getenv(ep.APIKeyEnv) == "" {
		return false, fmt.Sprintf("key env var %s is not set", ep.APIKeyEnv)
	}
	return probe(ep)
}

// endpointsResolve is THE resolution algorithm (PLAN §2) — the single place
// every surface asks "which endpoint?". getenv is the environment seam (os
// .Getenv in production, a map stub in tests); probe is the reachability seam
// (defaultEndpointProbe in production, a stub in tests).
func endpointsResolve(confDir string, getenv func(string) string, probe endpointProbe) (endpointResolveOutcome, error) {
	// 0) the explicit env override wins FIRST — backward compatibility and
	// the parity harnesses' contract (PLAN §2/§6). The registry is not even
	// read: the escape hatch must work on a machine with no endpoints.json,
	// and a broken registry must not block the documented way out.
	if u := getenv("AGENTY_VLLM_URL"); u != "" {
		return endpointResolveOutcome{
			Override: &endpointOverride{BaseURL: u, Model: getenv("AGENTY_MODEL")},
			Reason:   fmt.Sprintf("env override wins: AGENTY_VLLM_URL=%s (the registry is not consulted)", u),
		}, nil
	}
	confPath := filepath.Join(confDir, "endpoints.json")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return endpointResolveOutcome{Reason: fmt.Sprintf("no endpoints.json at %s — the installer seeds it from the repo template (config/endpoints.json); nothing resolves from the registry until then (the AGENTY_VLLM_URL override still works)", confPath)}, nil
		}
		return endpointResolveOutcome{}, fmt.Errorf("endpoints: %s: unreadable: %w", confPath, err)
	}
	cfg, err := endpointsParseConfig(raw, confPath)
	if err != nil {
		return endpointResolveOutcome{}, err
	}
	// The instance source (LOCA-106 — PLAN-cloud-llm-toggle §3 step 1) sits
	// between the escape hatch and the catalog: harness short-circuits to
	// the subscription outcome — no endpoint, no probe, no model pin, and no
	// refusal path, because no catalog resolve is attempted. The catalog
	// (pin, candidates, endpoints) waits untouched: a stale pin cannot
	// block a subscription session, and the endpoint algorithm's hard errors
	// return with the mode when it flips back (the switch never rewrites the
	// catalog, PLAN §5).
	if cfg.Instance == instanceHarness {
		return endpointResolveOutcome{
			Instance: instanceHarness,
			Reason:   "the agent's own subscription serves the sessions — instance source is harness (no endpoint injected, no engine probed; the catalog waits untouched)",
		}, nil
	}
	// instance == endpoint (the default — a missing key means it): today's
	// algorithm below, untouched.
	// An unknown SELECTED id is a config error (the pin names nothing the
	// registry knows); an unknown candidate id is reported and skipped.
	if cfg.Selected != "" {
		if _, ok := cfg.Endpoints[cfg.Selected]; !ok {
			return endpointResolveOutcome{}, fmt.Errorf("endpoints: %s: unknown endpoint id %q in \"selected\" (known ids: %s)", confPath, cfg.Selected, endpointsKnownIDs(cfg.Endpoints))
		}
	}
	out := endpointResolveOutcome{Instance: instanceEndpoint}
	for _, id := range cfg.Candidates {
		if _, ok := cfg.Endpoints[id]; !ok {
			out.Skipped = append(out.Skipped, id)
		}
	}
	if cfg.Selected == "" && len(cfg.Candidates) == 0 {
		return endpointResolveOutcome{Reason: "endpoints.json pins no selection and lists no candidates — nothing resolves (set AGENTY_VLLM_URL as the escape hatch, or add endpoints)"}, nil
	}
	// 1) the selected pin wins when present, key-set and reachable.
	fallbackNote := ""
	if cfg.Selected != "" {
		ep := cfg.Endpoints[cfg.Selected]
		if ok, _ := endpointsUsable(ep, getenv, probe); ok {
			out.Endpoint = &ep
			out.Reason = fmt.Sprintf("selected endpoint %q is reachable", ep.ID)
			return out, nil
		}
		_, why := endpointsUsable(ep, getenv, probe)
		fallbackNote = fmt.Sprintf("selected endpoint %q unusable (%s) — ", ep.ID, why)
	}
	// 2) else the first reachable candidate wins — the reason states why the
	// pin fell through, so an operator sees the whole story.
	for _, id := range cfg.Candidates {
		ep, ok := cfg.Endpoints[id]
		if !ok {
			continue // unknown candidates never win; they are reported below
		}
		if ok, _ := endpointsUsable(ep, getenv, probe); ok {
			out.Endpoint = &ep
			out.Reason = fallbackNote + fmt.Sprintf("first reachable candidate %q", ep.ID)
			return out, nil
		}
	}
	// 3) refusal — every candidate named with its reason, never silence.
	parts := make([]string, 0, len(cfg.Candidates))
	for _, id := range cfg.Candidates {
		if ep, ok := cfg.Endpoints[id]; ok {
			_, why := endpointsUsable(ep, getenv, probe)
			parts = append(parts, fmt.Sprintf("%s (%s)", id, why))
		} else {
			parts = append(parts, fmt.Sprintf("%s (unknown id — not in the registry)", id))
		}
	}
	reason := "no endpoint reachable — nothing resolves"
	if len(parts) > 0 {
		reason += ": " + strings.Join(parts, ", ")
	} else {
		reason += " (no candidates listed)"
	}
	out.Reason = fallbackNote + reason
	return out, nil
}

// ------------------------------------------------------------------ write path

// endpointsSetInstance is the ONE instance-write path (LOCA-106, PLAN §3) —
// the CLI's `endpoints instance` (LOCA-109), the wizard's engine step
// (LOCA-110) and the panel's Endpoints screen (LOCA-111) all switch through
// it, so no surface can write a mode another surface would disagree with
// (the endpointsPinSelection contract, mirrored). It validates the value,
// read-modify-writes the file preserving every other key (the note, the pin,
// the candidate order, the catalog — the switch never rewrites the catalog,
// PLAN §5), and keeps the file-missing rule: a refusal naming the path —
// the wizard remains the one surface allowed to create the file.
func endpointsSetInstance(confDir, value string) (string, error) {
	if !endpointInstanceKnown(value) {
		return "", fmt.Errorf("unknown instance %q (accepted: %s)", value, endpointInstanceList())
	}
	confPath := filepath.Join(confDir, "endpoints.json")
	raw, rerr := os.ReadFile(confPath)
	top := map[string]json.RawMessage{}
	switch {
	case rerr == nil:
		if err := json.Unmarshal(raw, &top); err != nil || top == nil {
			return "", fmt.Errorf("%s: malformed endpoints.json — fix or remove it first", confPath)
		}
		// The file is validated in full before anything is written — a
		// writer never patches a shape the loader would refuse.
		if _, err := endpointsParseConfig(raw, confPath); err != nil {
			return "", err
		}
	case os.IsNotExist(rerr):
		return "", fmt.Errorf("no endpoints.json at %s — the installer seeds it from the repo template (config/endpoints.json); nothing can resolve until then", confPath)
	default:
		return "", fmt.Errorf("%s: unreadable: %w", confPath, rerr)
	}
	v, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	top["instance"] = v
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(confPath, out, 0o644); err != nil {
		return "", err
	}
	return confPath, nil
}

// ------------------------------------------------------------------ probe

// defaultEndpointProbe is the production reachability check (PLAN §2's
// flavor table): the profile's probe path when it has one (HTTP GET, 2xx =
// reachable), else — when the profile declares no HTTP probe — a TCP dial of
// the base URL's host. It branches on the PROFILE's fields, never on a
// flavor-name string (the capability rule).
func defaultEndpointProbe(ep endpointEntry) (bool, string) {
	prof, ok := endpointProfileFor(ep.Flavor)
	if !ok {
		return false, fmt.Sprintf("unknown flavor %q", ep.Flavor)
	}
	if prof.ProbePath != "" {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(strings.TrimRight(ep.BaseURL, "/") + prof.ProbePath)
		if err != nil {
			return false, "unreachable: " + err.Error()
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return false, fmt.Sprintf("HTTP %d from %s%s", resp.StatusCode, ep.BaseURL, prof.ProbePath)
		}
		return true, ""
	}
	if prof.DialHost {
		u, err := url.Parse(ep.BaseURL)
		if err != nil || u.Host == "" {
			return false, "base_url has no host to dial"
		}
		conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
		if err != nil {
			return false, "unreachable: " + err.Error()
		}
		_ = conn.Close()
		return true, ""
	}
	return false, fmt.Sprintf("flavor %q declares no probe", ep.Flavor)
}
