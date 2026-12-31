package main

// LOCA-65 — the seam that makes the agent registry real for the launch and
// observation paths (docs/PLAN-plugin-agents.md §3, §9).
//
// defaultAgentAdapter() is the compiled-in mirror of agents/claude-code/
// meta.json: the facts the framework shipped with before adapters existed,
// available with no file I/O and no failure mode. tests/go-agent-defaults.sh
// case 1 is the drift guard: the same run against the defaults and against
// the shipped tree must record a byte-identical invocation, so the two
// copies can never disagree unnoticed.
//
// Two resolution surfaces, one honesty rule (the registry's):
//
//   - resolveLaunchAgent() — a LAUNCH surface (the wrapper): no agents.json
//     means the compiled-in defaults (an unseeded machine is today's world,
//     and the parity harnesses run without any config at all); a config
//     error or a refusal is a hard die naming the reason — a launch surface
//     never guesses.
//   - currentAgent()/refreshAgent() — the OBSERVATION surfaces (probes,
//     spawn gating, the custom-watcher engine): the same defaults when
//     there is no config, but a broken config or a refusal warns ONCE on
//     stderr and falls back to the defaults, because the watcher must keep
//     observing — and logging honestly about what it cannot see — rather
//     than die. refreshAgent() re-resolves at the top of every watcher
//     pass, so a config change lands without a restart.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// defaultAgentAdapter is the compiled-in claude-code adapter — byte-for-byte
// the facts of agents/claude-code/meta.json (the drift guard above is what
// keeps that promise). Kept here, not parsed at startup: the defaults must
// work with no tree on disk, no config, and no failure path.
func defaultAgentAdapter() agentAdapter {
	a := agentAdapter{
		ID:          "claude-code",
		DisplayName: "Claude Code",
		Binary:      "claude",
		LaunchArgs:  []string{},
		LaunchEnv:   map[string]string{},
		LaunchFlags: agentLaunchFlags{
			Bare:            "--bare",
			MCPStrict:       "--strict-mcp-config",
			MCPConfig:       "--mcp-config",
			Tools:           "--tools",
			DisallowedTools: "--disallowedTools",
			NoSkills:        "--disable-slash-commands",
			ExcludeDynamic:  "--exclude-dynamic-system-prompt-sections",
			SkipPermissions: "--dangerously-skip-permissions",
		},
		EnvRoles: agentEnvRoles{
			BaseURLVar:    "ANTHROPIC_BASE_URL",
			APIKeyVar:     "ANTHROPIC_API_KEY",
			APIKeyDefault: "vllm",
			ModelVars: []string{
				"ANTHROPIC_MODEL",
				"ANTHROPIC_DEFAULT_SONNET_MODEL",
				"ANTHROPIC_DEFAULT_OPUS_MODEL",
				"ANTHROPIC_DEFAULT_HAIKU_MODEL",
			},
			Caps: []agentCap{
				{Var: "CLAUDE_CODE_AUTO_COMPACT_WINDOW", Default: "230000", Clamp: true},
				{Var: "CLAUDE_CODE_MAX_CONTEXT_TOKENS", Default: "230000", Clamp: true, ModelDerived: true},
				{Var: "CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS", EnvFrom: "AGENTY_MAX_SUBAGENTS", Default: "2"},
			},
		},
		UnsetEnv: []string{
			"CLAUDE_CODE_SIMPLE",
			"CLAUDE_CODE_CHILD_SESSION",
			"CLAUDECODE",
			"CLAUDE_CODE_ENTRYPOINT",
		},
		ReadyPattern: `(?i)(bypass permissions on|shift\+tab to cycle)`,
		ProcPattern:  `(?m)(^|[^A-Za-z0-9_])claude\(`,
		// LOCA-135: the ready footer is persistent chrome — claude shows it
		// mid-turn too — so the drain's busy gate carries the explicit
		// mid-turn signal: "esc to interrupt" is on screen ONLY while a turn
		// runs (verified live 2026-12-18, LOCA-134's mid-turn capture).
		BusyPattern:    `(?i)esc to interrupt`,
		IdleMarkers:    []string{"✻", "Compacting", "Retrying", "Running…"},
		IdlePrompt:     "❯",
		IdleBlankRests: []string{"", "\u00a0", " ", "\u00a0 "},
		// LOCA-263: the persistent turn-completion summary ("✻ Cooked for
		// 1m 31s · done 12:11 AM") — paneIdle drops the lines carrying this
		// token from the live-marker scan (the 2026-12-30 incident).
		IdleDoneLine:    "· done ",
		ConvLogDir:      "{{HOME}}/.claude/projects/{{PROJECT_ESC}}",
		McpCacheDir:     "{{HOME}}/.cache/claude-cli-nodejs/{{PROJECT_ESC}}",
		McpServersFile:  "{{HOME}}/.claude.json",
		McpSettleMarker: "Successfully connected",
		TrustPrompt:     "trust this folder",
		PromptMode:      "file",
		StripPasted:     true,
		Source:          "shipped",
		Dir:             "(compiled-in default — agents/claude-code/meta.json)",
	}
	a.ReadyRe = regexp.MustCompile(a.ReadyPattern)
	a.ProcRe = regexp.MustCompile(a.ProcPattern)
	a.BusyRe = regexp.MustCompile(a.BusyPattern)
	return a
}

// resolveObservationAgent is the observation-side resolve: the adapter when
// one resolves, else the compiled-in defaults PLUS the plain-language reason
// ("" when the defaults are the honest answer — no config seeded yet).
func resolveObservationAgent() (agentAdapter, string) {
	confDir := agentsConfDir()
	if _, err := os.Stat(filepath.Join(confDir, "agents.json")); err != nil {
		if os.IsNotExist(err) {
			return defaultAgentAdapter(), ""
		}
		// Present but unstatable (permissions etc.) — fall through so the
		// resolver reports the real read error.
	}
	outcome, err := agentsResolveAgent(confDir)
	if err != nil {
		return defaultAgentAdapter(), err.Error()
	}
	if outcome.Adapter == nil {
		return defaultAgentAdapter(), outcome.Reason
	}
	return *outcome.Adapter, ""
}

// resolveAgentOverride resolves the AGENTY_AGENT id a respawn carries —
// the watcher's lineage inheritance (LOCA-224): a session keeps running
// with the agent it was started with, even if the selection changed
// mid-run, so a respawn of a pinned session is told which agent that is.
// A known id resolves to its adapter, config-driven (the pin IS a registry
// answer); an unknown one reports the reason — the caller dies naming it.
// The watcher only ever passes an id it resolved itself via agentByID, so
// the unknown path is a last-resort guard (the registry broke between the
// watcher's resolve and the wrapper's launch), never a normal course.
func resolveAgentOverride(id string) (*agentAdapter, bool, string) {
	if id == "" {
		return nil, false, ""
	}
	if a, ok := agentByID(id); ok {
		return a, true, ""
	}
	return nil, false, fmt.Sprintf("AGENTY_AGENT names agent %q, which the registry does not know (was the plugin removed?) — refusing to guess the agent of a running lineage", id)
}

// resolveLaunchAgent is the wrapper's resolve: defaults with no config, a
// hard die naming the reason on any config error or refusal (wDie exits).
// The bool reports a CONFIG-DRIVEN resolution — a seeded agents.json drove
// the answer. The startup banner (LOCA-68) prints only then, so an unseeded
// machine (the parity harnesses' world) keeps today's byte-identical output.
func resolveLaunchAgent() (*agentAdapter, bool) {
	// LOCA-224: the lineage override — a respawn of a pinned session carries
	// the agent the session was started with. The override wins over the
	// selection: the whole point is that a mid-run selection change does not
	// reach a running lineage. Unset (every fresh spawn, every legacy run) →
	// today's resolve, byte-for-byte.
	if id := os.Getenv("AGENTY_AGENT"); id != "" {
		a, ok, reason := resolveAgentOverride(id)
		if !ok {
			wDie(reason)
		}
		return a, true
	}
	confDir := agentsConfDir()
	if _, err := os.Stat(filepath.Join(confDir, "agents.json")); err != nil {
		if os.IsNotExist(err) {
			a := defaultAgentAdapter()
			return &a, false
		}
	}
	outcome, err := agentsResolveAgent(confDir)
	if err != nil {
		wDie(err.Error())
	}
	if outcome.Adapter == nil {
		wDie(outcome.Reason)
	}
	a := *outcome.Adapter
	return &a, true
}

// agentByID looks an adapter up in the loaded registry trees by id — the
// OBSERVATION side's answer to "which agent was this session spawned with?"
// (LOCA-222). No selection, no availability check: liveness is judged by the
// adapter's proc-pattern, and a session's identity outlives whatever
// selection points at today. A registry that cannot load, or an id the trees
// no longer know (the plugin was removed), reports false — the caller falls
// back to the global selection; observation never dies on a stale marker.
func agentByID(id string) (*agentAdapter, bool) {
	if id == "" {
		return nil, false
	}
	reg, err := agentsLoadRegistry(agentsShippedDir(), filepath.Join(agentsConfDir(), "agents"))
	if err != nil || reg == nil {
		return nil, false
	}
	a, ok := reg.byID[id]
	if !ok {
		return nil, false
	}
	return &a, true
}

// processAgent is the process-wide resolved adapter (observation surfaces);
// processAgentWarned dedups the warn-once stderr line per distinct problem.
var processAgent *agentAdapter
var processAgentWarned string

// currentAgent returns the resolved adapter for observation, resolving
// lazily on first use. The watcher daemon refreshes it per pass (onePass);
// other long-running surfaces read the same global.
func currentAgent() *agentAdapter {
	if processAgent == nil {
		refreshAgent()
	}
	return processAgent
}

// refreshAgent re-resolves the observation agent — called at the top of
// every watcher pass, so an agents.json or tree change lands without a
// restart. A problem warns once on stderr (deduped per distinct message)
// and falls back to the compiled-in defaults: observation degrades, it
// never dies and never fakes a capability.
func refreshAgent() *agentAdapter {
	a, problem := resolveObservationAgent()
	processAgent = &a
	if problem == "" {
		processAgentWarned = ""
	} else if problem != processAgentWarned {
		processAgentWarned = problem
		fmt.Fprintf(os.Stderr, "agenty: warning: %s — observing with the compiled-in claude-code defaults\n", problem)
	}
	return processAgent
}

// agentTemplateExpand resolves a path template's {{HOME}} / {{PROJECT_ESC}}
// placeholders at use time (the validation that only those two exist happens
// at parse time — agents.go).
func agentTemplateExpand(tpl, projEsc string) string {
	s := strings.ReplaceAll(tpl, "{{HOME}}", os.Getenv("HOME"))
	s = strings.ReplaceAll(s, "{{PROJECT_ESC}}", projEsc)
	return s
}

// agentConvDir is the adapter's conversation-log directory for a project
// ("" when the adapter declares none — callers skip honestly, never fake).
func agentConvDir(a *agentAdapter, projEsc string) string {
	return agentTemplateExpand(a.ConvLogDir, projEsc)
}

// agentMcpCacheDir is the adapter's MCP log cache root for a project
// ("" when the adapter declares none).
func agentMcpCacheDir(a *agentAdapter, projEsc string) string {
	return agentTemplateExpand(a.McpCacheDir, projEsc)
}

// agentMcpServersFile is the adapter's MCP-server registration file (LOCA-80:
// the tools resolver's availability signal, one fact per adapter instead of a
// hardcoded claude.json in the scan/probe/render paths). "" when the adapter
// declares none — callers degrade honestly (every tool reads as missing),
// never guess. The file is machine-wide, so {{PROJECT_ESC}} expands to empty
// here; the placeholder is still accepted at parse time (the validation
// family is shared with the other path keys).
func agentMcpServersFile(a *agentAdapter) string {
	return agentTemplateExpand(a.McpServersFile, "")
}
