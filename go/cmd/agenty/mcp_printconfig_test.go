package main

// LOCA-194 (outcome 4 of story LOCA-189, docs/PLAN-mcp-server.md §4/§5):
// the operator face — `agenty mcp --print-config` prints a ready-to-paste
// registration snippet for the resolved agent, so the operator face is
// copy-paste, not research. claude-code gets its three forms (the CLI line,
// the project .mcp.json, the user-config mcpServers entry at the adapter's
// DECLARED mcp-servers-file); opencode gets its config file; every other
// agent (pi, custom, unknown) degrades with a readable note that still
// carries the agent-agnostic facts.
//
// Hermetic: the resolution test sandboxes HOME + AGENTY_CONFIG_DIR (no
// agents.json → the compiled-in claude-code defaults, the unseeded-machine
// world), never the live config.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMcpRegistrationSnippetClaudeCode(t *testing.T) {
	got := mcpRegistrationSnippet("claude-code", "/home/op/.claude.json")
	for _, want := range []string{
		"claude mcp add agenty -- agenty mcp", // the CLI line
		".mcp.json",                           // the project-file form
		"mcpServers",                          // the user-config entry
		"/home/op/.claude.json",               // the adapter's DECLARED file
		`"command": "agenty"`,
		`"args": ["mcp"]`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("claude-code snippet must carry %q:\n%s", want, got)
		}
	}
}

func TestMcpRegistrationSnippetOpenCode(t *testing.T) {
	got := mcpRegistrationSnippet("opencode", "")
	for _, want := range []string{
		"opencode.json",   // its config file
		`"mcp"`,           // opencode's key (not mcpServers)
		`"type": "local"`, // the local-server shape
		`"command": ["agenty", "mcp"]`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("opencode snippet must carry %q:\n%s", want, got)
		}
	}
}

// Every other resolved agent degrades readably: the note names the agent,
// says why there is no snippet (the adapter declares no registration
// mechanism), and still carries the agent-agnostic facts — command + args —
// so the output is actionable, not a dead end.
func TestMcpRegistrationSnippetDegradesReadably(t *testing.T) {
	for _, id := range []string{"pi", "some-custom-agent", ""} {
		got := mcpRegistrationSnippet(id, "")
		if !strings.Contains(got, "does not declare an MCP registration mechanism") {
			t.Fatalf("agent %q must degrade readably:\n%s", id, got)
		}
		if !strings.Contains(got, "agenty") || !strings.Contains(got, `["mcp"]`) {
			t.Fatalf("the degraded note must still carry command+args:\n%s", got)
		}
	}
}

// The CLI path: with no config seeded the resolved agent is the compiled-in
// claude-code default, and the snippet expands the default adapter's declared
// mcp-servers-file under the sandbox HOME — the print is hermetic.
func TestMcpPrintConfigUsesResolvedAgent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", filepath.Join(home, "no-agents-conf"))
	var buf bytes.Buffer
	mcpPrintConfig(&buf)
	got := buf.String()
	if !strings.Contains(got, "claude mcp add agenty -- agenty mcp") {
		t.Fatalf("default resolution must print the claude-code snippet:\n%s", got)
	}
	if !strings.Contains(got, filepath.Join(home, ".claude.json")) {
		t.Fatalf("the declared mcp-servers-file must expand under HOME:\n%s", got)
	}
}

// The usage text carries the new flag (mcp has its own help, never a
// usageText line — same rule as flows/builder).
func TestMcpUsageMentionsPrintConfig(t *testing.T) {
	if !strings.Contains(mcpUsageText(), "--print-config") {
		t.Fatalf("the mcp usage text must document --print-config:\n%s", mcpUsageText())
	}
}

// The dispatch test drives mcpMain's flag table the way the CLI does: the
// success path returns (no os.Exit), an unknown flag dies. Run in-process with
// stdout swapped so the assertion sees what the operator sees.
func TestMcpMainPrintConfigDispatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", filepath.Join(home, "no-agents-conf"))
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		b.ReadFrom(r)
		done <- b.String()
	}()
	mcpMain([]string{"--print-config"})
	w.Close()
	os.Stdout = old
	got := <-done
	if !strings.Contains(got, "claude mcp add agenty") {
		t.Fatalf("--print-config through mcpMain must print the snippet:\n%s", got)
	}
}
