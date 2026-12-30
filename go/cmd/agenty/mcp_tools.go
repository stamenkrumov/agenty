package main

// LOCA-191 — the tool registry of the agenty MCP server (story LOCA-189,
// docs/PLAN-mcp-server.md §4). One entry per tool: name, description, the
// input schema (JSON Schema object) tools/list publishes, an optional
// output schema (when set, tools/call results also carry structuredContent),
// and the handler that runs it.
//
// The error contract lives in mcp_server.go: a handler's error comes back
// as a tool-result error (isError: true + a human-readable message) — never
// as a protocol error, never as a stack trace. Handlers take the decoded
// arguments map and return any JSON-marshalable value; a handler that
// panics is contained by the server (runTool's recover) and fails the same
// way.
//
// The registry fills in with the story's outcomes: the observability/
// catalog-read tools landed in LOCA-192 (mcp_tools_obs.go) and the
// flow-authoring tools in LOCA-193 (mcp_tools_flows.go) — both ride this
// machinery (register + one handler per tool). The synthetic tools in
// mcp_server_test.go prove the mechanism.

import (
	"fmt"
	"sort"
)

// mcpTool is one registry entry.
type mcpTool struct {
	Name         string
	Description  string
	InputSchema  map[string]any
	OutputSchema map[string]any // optional — when set, results carry structuredContent
	Handler      func(arguments map[string]any) (any, error)
}

// mcpToolRegistry is the name → tool map plus the insertion order; list()
// sorts by name so tools/list is stable regardless of registration order.
type mcpToolRegistry struct {
	tools  []mcpTool
	byName map[string]int
}

// newMCPToolRegistry returns an empty registry.
func newMCPToolRegistry() *mcpToolRegistry {
	return &mcpToolRegistry{byName: map[string]int{}}
}

// register adds a tool. A duplicate name, an empty name, a missing handler
// or a missing input schema is a registration fault (an error, not a panic):
// the registry is built at startup, so a fault there is a bug to fix, not a
// runtime condition to serve around.
func (r *mcpToolRegistry) register(t mcpTool) error {
	if t.Name == "" {
		return fmt.Errorf("mcp tool: empty name")
	}
	if t.Handler == nil {
		return fmt.Errorf("mcp tool %q: missing handler", t.Name)
	}
	if t.InputSchema == nil {
		return fmt.Errorf("mcp tool %q: missing input schema", t.Name)
	}
	if _, dup := r.byName[t.Name]; dup {
		return fmt.Errorf("mcp tool %q: registered twice", t.Name)
	}
	r.byName[t.Name] = len(r.tools)
	r.tools = append(r.tools, t)
	return nil
}

// get looks a tool up by name.
func (r *mcpToolRegistry) get(name string) (mcpTool, bool) {
	i, ok := r.byName[name]
	if !ok {
		return mcpTool{}, false
	}
	return r.tools[i], true
}

// list returns every tool sorted by name — the stable tools/list order.
func (r *mcpToolRegistry) list() []mcpTool {
	out := make([]mcpTool, len(r.tools))
	copy(out, r.tools)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// mcpDefaultRegistry builds the registry `agenty mcp` serves: the
// observability/catalog reads of LOCA-192 (mcp_tools_obs.go) and the
// flow-authoring tools of LOCA-193 (mcp_tools_flows.go). The entries are
// static, so a registration fault is a startup bug — it comes back as an
// error the CLI dies on readably (mcp_cli.go) rather than a half-built
// surface.
func mcpDefaultRegistry() (*mcpToolRegistry, error) {
	r := newMCPToolRegistry()
	if err := registerObservabilityTools(r); err != nil {
		return nil, err
	}
	if err := registerFlowAuthoringTools(r); err != nil {
		return nil, err
	}
	// LOCA-259: the NVD vulnerability layer (mcp_tools_nvd.go) — the same
	// corpus the maintenance watcher maintains.
	if err := registerNVDTools(r); err != nil {
		return nil, err
	}
	return r, nil
}
