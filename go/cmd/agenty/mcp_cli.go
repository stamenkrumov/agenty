package main

// LOCA-191 — `agenty mcp`: the CLI face of the agenty MCP server (story
// LOCA-189, docs/PLAN-mcp-server.md §2/§4). With no flags it runs the stdio
// server (mcp_server.go) over the real standard streams; --help renders its
// own usage and exits before any protocol byte is written.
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
	"os"
)

func mcpUsageText() string {
	return `usage: agenty mcp

  (no flags)    run the stdio MCP server: line-delimited JSON-RPC 2.0 on
                stdin, responses on stdout — register it with your agent
                as command "agenty", args ["mcp"].

Serves in v1: initialize, notifications/initialized, tools/list, tools/call,
ping (protocol version 2025-06-18). Stdio only: no network listener, no
port, no auth. Tools served in v1 — observability & catalog reads:
agenty_status, skills_list, skills_show, workflows_list, workflows_show,
workflows_compose; flow authoring: flows_list, flows_show, flows_save,
flows_delete, flows_compile, flows_export, workflows_new.
docs/MCP-SERVER.md is the guide.

Flags:
  -h, --help    show this help`
}

// mcpMain dispatches `agenty mcp`. Every argument is a flag today; an
// unknown one dies with the usage pointer (the server never starts on a
// malformed invocation).
func mcpMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Print(mcpUsageText())
			fmt.Println()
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
