package main

// LOCA-66 — the shipped opencode/pi adapters: facts researched against the
// real CLIs and pinned here at unit level. Both adapters were observed live
// on 2026-12-14 (opencode 1.19.6, pi 1.10.0 — real tmux panes, `pstree -p`,
// and the on-disk storage trees); the fixture strings below are those
// recorded observations, shortened only where a pane padded whitespace.
//
// The registry mechanism itself is agents_test.go's (LOCA-64); the launch
// path's consumption of these metas is tests/go-agent-defaults.sh case 3.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ---- recorded pane evidence (2026-12-14, live tmux captures) ----

// opencode post-work: the ▣ message-metadata line persists with a frozen
// duration ("· 1m 1s") — that persistence is exactly why it is NOT an idle
// marker — and the footer carries the commands hint with no interrupt text.
const ocIdleCapture = "▣  Build · Big Pickle · 1m 1s\n" +
	"/tmp/ocprobe                    12.7K (6%)  ctrl+p commands    • OpenCode 1.19.6"

// opencode mid-work: the spinner + "Thinking:" line, and the footer's left
// slot turns into "esc interrupt" — present while a request is in flight,
// ABSENT once it finishes (verified both directions). The commands hint is
// in every state: empty, working, post-work — the ready gate is persistent
// chrome, the same class as claude's footer pattern.
const ocWorkCapture = "⠼ Thinking: Planning the essay\n" +
	"▣  Build · Big Pickle\n" +
	"⬝⬝⬝⬝⬝⬝⬝⬝  esc interrupt                    9.1K (5%)  ctrl+p commands    • OpenCode 1.19.6"

// pi idle: both editor borders bare, status line carries the context use.
const piIdleCapture = "────────────────────────────────────────\n" +
	"\n" +
	"────────────────────────────────────────\n" +
	"/tmp/piprobe\n" +
	"0.0%/128k (auto)          local-inference-lab/Qwen4-35B-A3B-NVFP4"

// pi mid-work: the TOP border carries the spinner + "Working" label; the
// BOTTOM border stays BARE (verified: a ^─{10,} line is present mid-work).
// The ready pattern is therefore "the editor chrome is drawn" — persistent
// chrome like the other adapters' footers, never an idle gate; the Working
// MARKER is what separates work from rest.
const piWorkCapture = "── ⠧ Working ────────────────────────────────\n" +
	"typed prompt text\n" +
	"────────────────────────────────────────\n" +
	"/tmp/piprobe\n" +
	"↑3.1k ↓1.4k 2.2%/128k (auto)"

// pi post-work (research capture): bare borders restored, "Working" gone.
const piDoneCapture = "────────────────────────────────────────\n" +
	"\n" +
	"────────────────────────────────────────\n" +
	"/tmp/piprobe\n" +
	"↑3.1k ↓1.4k 2.2%/128k (auto)"

// ---- recorded process evidence (`pstree -p <pane_pid>`, 2026-12-14) ----

const pstreeOpencode = "opencode(459864)"

const pstreePi = "pi(653785)-+-{pi}(653790)\n" +
	"           |-{pi}(653791)\n" +
	"           `-{pi}(653881)"

func shippedMeta(t *testing.T, id string) *agentAdapter {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "agents", id, "meta.json"))
	if err != nil {
		t.Fatalf("reading the shipped %s meta.json: %v", id, err)
	}
	a, err := agentsParseMeta(raw, "agents/"+id+"/meta.json")
	if err != nil {
		t.Fatalf("shipped %s meta.json must parse: %v", id, err)
	}
	return &a
}

// TestAgentsShippedOpencodeMeta pins the opencode adapter's researched facts.
func TestAgentsShippedOpencodeMeta(t *testing.T) {
	a := shippedMeta(t, "opencode")
	if a.ID != "opencode" || a.DisplayName != "OpenCode" || a.Binary != "opencode" {
		t.Errorf("identity: got %+v", a)
	}
	if a.ReadyPattern != `ctrl\+p commands` {
		t.Errorf("ready-pattern: got %q", a.ReadyPattern)
	}
	if a.ProcPattern != `(?m)(^|[^A-Za-z0-9_])opencode\(` {
		t.Errorf("proc-pattern: got %q", a.ProcPattern)
	}
	if len(a.IdleMarkers) != 1 || a.IdleMarkers[0] != "esc interrupt" {
		t.Errorf("idle-markers: got %q", a.IdleMarkers)
	}
	// SQLite storage (~/.local/share/opencode/opencode.db + wal/shm, no JSONL
	// tree) — declaring a conv-log-dir would make verify scan a directory
	// that does not exist; empty is the honest fact.
	if a.ConvLogDir != "" {
		t.Errorf("conv-log-dir must be empty (SQLite storage): got %q", a.ConvLogDir)
	}
	if a.PromptMode != "file" || a.StripPasted {
		t.Errorf("prompt-mode/strip-pasted: got %q/%v", a.PromptMode, a.StripPasted)
	}
	// Every undeclared capability must stay undeclared — a missing role means
	// "no flag/export", never a guess (the honesty rule).
	lf := a.LaunchFlags
	if lf.Bare != "" || lf.MCPStrict != "" || lf.MCPConfig != "" || lf.Tools != "" ||
		lf.DisallowedTools != "" || lf.NoSkills != "" || lf.ExcludeDynamic != "" || lf.SkipPermissions != "" {
		t.Errorf("launch-flags must declare no roles: got %+v", lf)
	}
	// LOCA-235 (operator decision on the LOCA-227 thread, option A): opencode
	// declares its engine wiring — the URL and key arrive under the standard
	// provider env vars (measured 2026-12-23: both are read, and the key gates
	// provider selection), and the model — which opencode can ONLY take from
	// its config document, no env var exists — rides in a rendered
	// config-content template. model-vars stay undeclared: exporting to names
	// opencode never reads would be dead data.
	er := a.EnvRoles
	if er.BaseURLVar != "OPENAI_BASE_URL" {
		t.Errorf("base-url-var: got %q", er.BaseURLVar)
	}
	if er.APIKeyVar != "OPENAI_API_KEY" || er.APIKeyDefault != "vllm" {
		t.Errorf("api-key-var/default: got %q/%q", er.APIKeyVar, er.APIKeyDefault)
	}
	if er.ConfigContentVar != "OPENCODE_CONFIG_CONTENT" {
		t.Errorf("config-content-var: got %q", er.ConfigContentVar)
	}
	for _, ph := range []string{"{{MODEL}}", "{{BASE_URL}}", "{{API_KEY}}"} {
		if !strings.Contains(er.ConfigContentTemplate, ph) {
			t.Errorf("config-content-template must carry %s: got %q", ph, er.ConfigContentTemplate)
		}
	}
	// The template must render to VALID JSON for any facts — a malformed
	// config document is the failure the LOCA-235 e2e window caught live: a
	// missing closing brace made opencode exit 1 at startup, and a
	// placeholder-presence check cannot see that. This assertion can.
	rendered := agentConfigContent(er.ConfigContentTemplate, "org/model", "http://engine:8000", "k")
	if !json.Valid([]byte(rendered)) {
		t.Errorf("config-content-template must render to valid JSON: %q", rendered)
	}
	if len(er.ModelVars) != 0 || len(er.Caps) != 0 {
		t.Errorf("model-vars/caps must stay undeclared: got %+v", er)
	}
	if len(a.LaunchArgs) != 0 || len(a.LaunchEnv) != 0 || len(a.UnsetEnv) != 0 ||
		a.IdlePrompt != "" || len(a.IdleBlankRests) != 0 || a.McpCacheDir != "" ||
		a.McpServersFile != "" || a.McpSettleMarker != "" || a.TrustPrompt != "" {
		t.Errorf("undeclared capabilities must stay empty: got %+v", a)
	}
}

// TestAgentsShippedPiMeta pins the pi adapter's researched facts.
func TestAgentsShippedPiMeta(t *testing.T) {
	a := shippedMeta(t, "pi")
	if a.ID != "pi" || a.DisplayName != "Pi" || a.Binary != "pi" {
		t.Errorf("identity: got %+v", a)
	}
	if a.ReadyPattern != `(?m)^──{10,}` {
		t.Errorf("ready-pattern: got %q", a.ReadyPattern)
	}
	if a.ProcPattern != `(?m)(^|[^A-Za-z0-9_])pi\(` {
		t.Errorf("proc-pattern: got %q", a.ProcPattern)
	}
	if len(a.IdleMarkers) != 1 || a.IdleMarkers[0] != "Working" {
		t.Errorf("idle-markers: got %q", a.IdleMarkers)
	}
	// pi keeps one JSONL per session under <agent-dir>/sessions/--<cwd>--/ —
	// flat files, exactly what convDirFingerprint scans. The agent dir is
	// ~/.pi/agent for a bare pi, but a framework-spawned pi runs under
	// PI_CODING_AGENT_DIR = the config-files dir — and the sessions tree
	// FOLLOWS the agent dir (measured in LOCA-236's e2e window #2: pi wrote
	// --tmp-agenty-pi-e2e-236-- under ~/.local/state/agenty/agents/pi/
	// sessions/, while ~/.pi/agent/sessions/ stayed untouched — and the
	// spawn verify logged "not confirmed" because it scanned the old root
	// while the model had in fact answered). The framework only ever
	// observes framework-spawned sessions, so the declaration pins the
	// framework root. The template's leading "-" completes pi's own
	// leading-dash convention: {{PROJECT_ESC}} for /tmp/piprobe is
	// "-tmp-piprobe" (every "/" folded), so "-{{PROJECT_ESC}}--" expands to
	// "--tmp-piprobe--" verbatim. KNOWN EDGE: pi also folds "\" and ":"
	// into the directory name; {{PROJECT_ESC}} folds only "/" — a project
	// path containing those characters diverges (never seen on this
	// framework's projects).
	if a.ConvLogDir != `{{HOME}}/.local/state/agenty/agents/pi/sessions/-{{PROJECT_ESC}}--` {
		t.Errorf("conv-log-dir: got %q", a.ConvLogDir)
	}
	if a.PromptMode != "file" || a.StripPasted {
		t.Errorf("prompt-mode/strip-pasted: got %q/%v", a.PromptMode, a.StripPasted)
	}
	lf := a.LaunchFlags
	if lf.Bare != "" || lf.MCPStrict != "" || lf.MCPConfig != "" || lf.Tools != "" ||
		lf.DisallowedTools != "" || lf.NoSkills != "" || lf.ExcludeDynamic != "" || lf.SkipPermissions != "" {
		t.Errorf("launch-flags must declare no roles: got %+v", lf)
	}
	// env-roles declares exactly ONE key — api-key-default "vllm" (the same
	// dummy fact opencode declares). No export NAMES are declared: pi reads no
	// env vars, so exporting to names it never reads would be dead data. The
	// default feeds the config-files rendering — and pi REJECTS an empty
	// apiKey in its provider config ("No API key found for the selected
	// model" — measured in LOCA-236's first e2e window, 2026-12-24), even
	// against an engine that needs no auth. The endpoint's key env overrides
	// the default whenever one is named.
	er := a.EnvRoles
	if er.APIKeyDefault != "vllm" {
		t.Errorf("env-roles api-key-default: got %q, want vllm", er.APIKeyDefault)
	}
	if er.BaseURLVar != "" || er.APIKeyVar != "" || er.ConfigContentVar != "" ||
		er.ConfigContentTemplate != "" || len(er.ModelVars) != 0 || len(er.Caps) != 0 {
		t.Errorf("env-roles must declare no export names (pi reads no env vars): got %+v", er)
	}
	// LOCA-236 (operator decision on the LOCA-227 thread, option A — the
	// file variant): pi takes its config ONLY from files under its config
	// dir — measured 2026-12-23: no base-URL or model env var exists, and
	// no inline-config env (unlike opencode's OPENCODE_CONFIG_CONTENT). The
	// framework renders its three facts into the declared templates,
	// writes them under a framework-owned dir and exports
	// PI_CODING_AGENT_DIR — zero hand config for a framework-spawned
	// session. The one env-roles key (api-key-default) exists solely to feed
	// the {{API_KEY}} fact into those files — see the pin above.
	cf := a.ConfigFiles
	if cf.DirVar != "PI_CODING_AGENT_DIR" {
		t.Errorf("config-files dir-var: got %q", cf.DirVar)
	}
	if cf.Dir != `{{HOME}}/.local/state/agenty/agents/pi` {
		t.Errorf("config-files dir: got %q", cf.Dir)
	}
	if len(cf.Files) != 2 {
		t.Fatalf("config-files: got %d files, want 2: %v", len(cf.Files), cf.Files)
	}
	for _, ph := range []string{"{{MODEL}}", "{{BASE_URL}}", "{{API_KEY}}"} {
		if !strings.Contains(cf.Files["models.json"], ph) {
			t.Errorf("models.json template must carry %s: got %q", ph, cf.Files["models.json"])
		}
	}
	if !strings.Contains(cf.Files["settings.json"], "{{MODEL}}") {
		t.Errorf("settings.json template must carry {{MODEL}}: got %q", cf.Files["settings.json"])
	}
	// The LOCA-235 lesson (435ab78): a placeholder-presence check cannot see
	// an invalid document — render each template for arbitrary facts and
	// require valid JSON, so that defect class is covered at unit level.
	for name, tmpl := range cf.Files {
		rendered := agentConfigContent(tmpl, "org/model", "http://engine:8000", "k")
		if !json.Valid([]byte(rendered)) {
			t.Errorf("%s template must render to valid JSON: %q", name, rendered)
		}
	}
	if len(a.LaunchArgs) != 0 || len(a.LaunchEnv) != 0 || len(a.UnsetEnv) != 0 ||
		a.IdlePrompt != "" || len(a.IdleBlankRests) != 0 || a.McpCacheDir != "" ||
		a.McpServersFile != "" || a.McpSettleMarker != "" || a.TrustPrompt != "" {
		t.Errorf("undeclared capabilities must stay empty: got %+v", a)
	}
}

// TestAgentsShippedPatternBehavior runs the shipped patterns against the
// recorded pane/process evidence — the facts the watcher's probes consume.
func TestAgentsShippedPatternBehavior(t *testing.T) {
	oc := shippedMeta(t, "opencode")
	pi := shippedMeta(t, "pi")

	t.Run("opencode ready pattern is the persistent footer", func(t *testing.T) {
		if !oc.ReadyRe.MatchString(ocIdleCapture) {
			t.Error("the post-work footer must read as ready")
		}
		if !oc.ReadyRe.MatchString(ocWorkCapture) {
			t.Error("the mid-work footer carries the same hint — ready is persistent chrome")
		}
		if oc.ReadyRe.MatchString("bash-5.1$ ") {
			t.Error("a bare shell prompt is not the agent TUI")
		}
	})

	t.Run("opencode esc interrupt separates work from rest", func(t *testing.T) {
		marker := oc.IdleMarkers[0]
		if !strings.Contains(ocWorkCapture, marker) {
			t.Fatal("fixture sanity: the work capture must carry the marker")
		}
		if strings.Contains(ocIdleCapture, marker) {
			t.Error("the interrupt hint must be gone once work finishes")
		}
		// The ▣ line persists post-work — that persistence is the reason it
		// is not a marker; the idle fixture keeps it to pin the fact.
		if !strings.Contains(ocIdleCapture, "▣") {
			t.Error("fixture drift: the ▣ metadata line persists after work")
		}
	})

	t.Run("pi ready pattern is the drawn editor border", func(t *testing.T) {
		if !pi.ReadyRe.MatchString(piIdleCapture) {
			t.Error("the idle chrome must read as ready")
		}
		if !pi.ReadyRe.MatchString(piWorkCapture) {
			t.Error("the bottom border stays bare mid-work — ready is persistent chrome, not an idle gate")
		}
		if pi.ReadyRe.MatchString("node:internal/bootstrap\nbooting…\n") {
			t.Error("a pane before first paint must not read as ready")
		}
	})

	t.Run("pi Working marker separates work from rest", func(t *testing.T) {
		marker := pi.IdleMarkers[0]
		if !strings.Contains(piWorkCapture, marker) {
			t.Fatal("fixture sanity: the work capture must carry the marker")
		}
		if strings.Contains(piDoneCapture, marker) {
			t.Error("the post-work capture must be marker-free")
		}
	})

	t.Run("proc patterns match the recorded trees and reject lookalikes", func(t *testing.T) {
		if !oc.ProcRe.MatchString(pstreeOpencode) {
			t.Errorf("opencode proc-pattern must match %q", pstreeOpencode)
		}
		if !pi.ProcRe.MatchString(pstreePi) {
			t.Error("pi proc-pattern must match the recorded tree")
		}
		for _, tc := range []struct {
			re     *regexp.Regexp
			s, why string
		}{
			{oc.ProcRe, "xopencode(3100)", "a longer comm name must not match"},
			{oc.ProcRe, "node(1)-+-{node}(2)", "another agent's tree must not match"},
			{pi.ProcRe, "pipi(12)", "pi( inside a longer comm must not match"},
			{pi.ProcRe, "xpi(5)", "a longer comm name must not match"},
			{pi.ProcRe, "node(1)-+-{node}(2)", "another agent's tree must not match"},
		} {
			if tc.re.MatchString(tc.s) {
				t.Errorf("%q must not match (%s)", tc.s, tc.why)
			}
		}
	})

	t.Run("pi conversation dir expands onto the live session directory", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		// projEsc for /tmp/piprobe is "-tmp-piprobe"; verified live on
		// 2026-12-14 (bare pi): ~/.pi/agent/sessions/ held --tmp-piprobe--/
		// with flat <timestamp>_<session-id>.jsonl files. For a
		// framework-spawned pi the sessions tree follows the agent dir
		// (LOCA-236 window #2: --tmp-agenty-pi-e2e-236-- under the
		// framework-owned dir) — which is what the declaration expands to.
		got := agentConvDir(pi, "-tmp-piprobe")
		want := filepath.Join(home, ".local", "state", "agenty", "agents", "pi", "sessions", "--tmp-piprobe--")
		if got != want {
			t.Errorf("expansion: got %q, want %q", got, want)
		}
	})

	t.Run("opencode declares no conversation dir — verify skips honestly", func(t *testing.T) {
		if got := agentConvDir(oc, "-tmp-ocprobe"); got != "" {
			t.Errorf("must expand to nothing (SQLite storage): got %q", got)
		}
	})
}
