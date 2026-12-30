package main

// LOCA-191 — `agenty mcp`: the CLI face of the agenty MCP server (story
// LOCA-189, docs/PLAN-mcp-server.md §2/§4). With no flags it runs the stdio
// server (mcp_server.go) over the real standard streams; --help renders its
// own usage and exits before any protocol byte is written.
//
// LOCA-194 added the operator registration face: --print-config resolves the
// agent the same way the observation surfaces do and prints a ready-to-paste
// registration snippet for it (claude-code: the CLI line, the project
// .mcp.json, the user-config mcpServers entry at the adapter's DECLARED
// mcp-servers-file; opencode: its config file; every other agent degrades
// with a readable note that still carries the agent-agnostic facts).
//
// Go-only subcommand — the same precedent and the same dispatch rules as
// flows_cli.go (the file header there carries the full note); the usage
// text above stays oracle-verbatim and mcp carries its own help.
//
// NO banner here, on purpose (LOCA-114's printBannerOnce is for human-
// facing surfaces): this command's stdout IS the JSON-RPC protocol
// channel — a brand-mark byte on a terminal run would corrupt the stream
// the peer is parsing. The --help path is the one human-facing exit and it
// returns before the server starts.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func mcpUsageText() string {
	return `usage: agenty mcp

  (no flags)    run the stdio MCP server: line-delimited JSON-RPC 2.0 on
                stdin, responses on stdout — register it with your agent
                as command "agenty", args ["mcp"].

  --print-config
                print a ready-to-paste registration snippet for the resolved
                agent and exit — claude-code (the claude mcp add line, the
                project .mcp.json, the user-config mcpServers entry) and
                opencode (its config file); any other agent degrades with a
                readable note that still carries the command+args facts.
                Nothing starts; stdout is the snippet.

Serves in v1: initialize, notifications/initialized, tools/list, tools/call,
ping (protocol version 2025-06-18). Stdio only: no network listener, no
port, no auth. Tools served in v1 — observability & catalog reads:
agenty_status, skills_list, skills_show, workflows_list, workflows_show,
workflows_compose; flow authoring: flows_list, flows_show, flows_save,
flows_delete, flows_compile, flows_export, workflows_new; NVD vulnerability
layer: nvd_cve_lookup, nvd_corpus_status, nvd_dependency_check.
docs/MCP-SERVER.md is the guide.

Flags:
  -h, --help       show this help
  --print-config   print the registration snippet and exit`
}

// mcpMain dispatches `agenty mcp`. Every argument is a flag today; an
// unknown one dies with the usage pointer (the server never starts on a
// malformed invocation). --print-config (LOCA-194) prints the operator
// registration snippet and returns — the server never starts on that path.
func mcpMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Print(mcpUsageText())
			fmt.Println()
			return
		case "--print-config":
			mcpPrintConfig(os.Stdout)
			return
		default:
			fmt.Fprintf(os.Stderr, "agenty mcp: unknown option '%s' (see --help)\n", a)
			os.Exit(1)
		}
	}
	reg, err := mcpDefaultRegistry()
	if err != nil {
		// A registration fault is a startup bug (static entries) — die
		// readably rather than serve a half-built tool surface.
		fmt.Fprintf(os.Stderr, "agenty mcp: %v\n", err)
		os.Exit(1)
	}
	s := newMCPServer(os.Stdin, os.Stdout, reg)
	s.Run()
}

// ---------------------------------------------------------------------------
// --print-config (LOCA-194) — the operator registration face
// ---------------------------------------------------------------------------

// mcpPrintConfig resolves the agent the same way the observation surfaces do
// (compiled-in claude-code defaults when no agents.json is seeded — the
// unseeded machine) and prints the registration snippet for it. A resolution
// problem notes on stderr: stdout stays clean for copy-paste.
func mcpPrintConfig(w io.Writer) {
	a, problem := resolveObservationAgent()
	if problem != "" {
		fmt.Fprintf(os.Stderr, "agenty mcp: note: %s — printing the compiled-in claude-code defaults\n", problem)
	}
	fmt.Fprint(w, mcpRegistrationSnippet(a.ID, agentMcpServersFile(&a)))
}

// mcpRegistrationSnippet is the per-agent snippet text. declaredFile is the
// adapter's resolved mcp-servers-file ("" when the adapter declares none).
// claude-code and opencode get their real registration forms; every other
// agent — pi, a custom adapter, an unknown id — degrades with a readable
// note that still carries the agent-agnostic facts, so the output is never a
// dead end.
func mcpRegistrationSnippet(agentID, declaredFile string) string {
	switch agentID {
	case "claude-code":
		target := "your user config's \"mcpServers\" map"
		if declaredFile != "" {
			target = "the \"mcpServers\" map in " + declaredFile
		}
		return fmt.Sprintf(`Registering the agenty MCP server with Claude Code — three forms, pick one:

1. CLI (registers for the current project; add --scope user to register for
   every project):

   claude mcp add agenty -- agenty mcp

2. Project file .mcp.json (repo root — travels with the repo):

   {
     "mcpServers": {
       "agenty": { "command": "agenty", "args": ["mcp"] }
     }
   }

3. %s (this machine, every project):

   "agenty": { "command": "agenty", "args": ["mcp"] }

Every agenty-managed session gets this entry injected at spawn time;
AGENTY_MCP=off disables the injection. docs/MCP-SERVER.md is the guide.
`, target)
	case "opencode":
		cfg := filepath.Join(os.Getenv("HOME"), ".config", "opencode", "opencode.json")
		return fmt.Sprintf(`Registering the agenty MCP server with OpenCode — add it to OpenCode's
config file %s (or opencode.json at the project root) under the "mcp" key:

   {
     "mcp": {
       "agenty": {
         "type": "local",
         "command": ["agenty", "mcp"],
         "enabled": true
       }
     }
   }

Every agenty-managed session gets the agenty entry injected at spawn
time; AGENTY_MCP=off disables the injection. docs/MCP-SERVER.md is the guide.
`, cfg)
	default:
		name := agentID
		if name == "" {
			name = "(unknown agent)"
		}
		return fmt.Sprintf(`The resolved agent (%s) does not declare an MCP registration mechanism
(no mcp-servers-file in its adapter), so there is no agent-specific snippet
to print.

The server itself is agent-agnostic — any MCP client that can spawn a stdio
process registers it with:

  command: agenty
  args:    ["mcp"]

docs/MCP-SERVER.md is the guide.
`, name)
	}
}
