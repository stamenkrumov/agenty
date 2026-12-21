package main

// Unit tests for the agenty MCP server core (LOCA-191, story LOCA-189,
// docs/PLAN-mcp-server.md §2/§4). The TestMCP* prefix is the suite
// convention (tests/smoke.sh runs `go test -run TestMCP`).
//
// Every test is hermetic: the server runs IN-PROCESS over pipes (bytes
// buffers stand in for stdin/stdout — no subprocess, no daemon, no
// network), and the mechanism tests drive throwaway synthetic registries.
// The production registry carries LOCA-192's observability/catalog tools
// (pinned in mcp_tools_obs_test.go's TestMCPToolRegistrySurface); these
// mechanism tests never depend on what it holds.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// mcpTestRegistry builds the synthetic surface the protocol tests drive:
// one succeeding tool (structured result), one failing tool, one panicking
// tool — the machinery LOCA-192/193's production tools will ride.
func mcpTestRegistry(t *testing.T) *mcpToolRegistry {
	t.Helper()
	reg := newMCPToolRegistry()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("registering synthetic tool: %v", err)
		}
	}
	must(reg.register(mcpTool{
		Name:        "synth_echo",
		Description: "echoes its text argument back (synthetic test tool)",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
			"required":   []any{"text"},
		},
		OutputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"echo": map[string]any{"type": "string"}},
		},
		Handler: func(args map[string]any) (any, error) {
			s, _ := args["text"].(string)
			if s == "" {
				return nil, fmt.Errorf("text is required")
			}
			return map[string]any{"echo": s}, nil
		},
	}))
	must(reg.register(mcpTool{
		Name:        "synth_fail",
		Description: "always fails (synthetic test tool)",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(args map[string]any) (any, error) {
			return nil, fmt.Errorf("synthetic failure: something broke")
		},
	}))
	must(reg.register(mcpTool{
		Name:        "synth_panic",
		Description: "always panics (synthetic test tool)",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(args map[string]any) (any, error) {
			panic("synthetic panic")
		},
	}))
	return reg
}

// mcpRoundTrip feeds the input lines through the real server loop and
// decodes every response line. Returns the responses in order.
func mcpRoundTrip(t *testing.T, reg *mcpToolRegistry, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	s := newMCPServer(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, reg)
	s.Run()
	var msgs []map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("decoding a response line: %v (raw: %q)", err, out.String())
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// mcpReq is the request-line builder used by the tests.
func mcpReq(id any, method string, params map[string]any) string {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestMCPServerInitializeHandshake(t *testing.T) {
	reg := mcpTestRegistry(t)
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "initialize", map[string]any{
			// The literal, not the constant: the wire contract is what a
			// real client sees — a re-pin of mcpProtocolVersion must fail
			// this test until the doc and the smoke pin move with it.
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "synthetic", "version": "0"},
		}),
		// notification: no id, no response expected
		mcpReq(nil, "notifications/initialized", nil),
		mcpReq(2, "tools/list", nil),
		mcpReq(3, "tools/call", map[string]any{
			"name":      "synth_echo",
			"arguments": map[string]any{"text": "hi"},
		}),
		mcpReq(4, "ping", nil),
	)
	// 5 lines in, 4 responses out — the notification gained none.
	if len(resps) != 4 {
		t.Fatalf("want 4 responses (notification unanswered), got %d: %v", len(resps), resps)
	}

	// initialize: pinned version echoed, tool capability, server identity.
	init := resps[0]
	if init["id"].(float64) != 1 {
		t.Errorf("initialize response id = %v, want 1", init["id"])
	}
	if _, hasErr := init["error"]; hasErr {
		t.Errorf("initialize returned an error: %v", init["error"])
	}
	r0 := init["result"].(map[string]any)
	if r0["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want the literal pin %q", r0["protocolVersion"], "2025-06-18")
	}
	caps, ok := r0["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities missing: %v", r0)
	}
	if _, ok := caps["tools"].(map[string]any); !ok {
		t.Errorf("capabilities.tools missing: %v", caps)
	}
	si := r0["serverInfo"].(map[string]any)
	if si["name"] != "agenty" {
		t.Errorf("serverInfo.name = %v, want agenty", si["name"])
	}
	if si["version"] != frameworkVersion {
		t.Errorf("serverInfo.version = %v, want frameworkVersion %q", si["version"], frameworkVersion)
	}

	// tools/list: both synthetic tools, sorted, with input schemas.
	rl := resps[1]["result"].(map[string]any)
	tools := rl["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools/list returned %d tools, want 3", len(tools))
	}
	names := []string{}
	for _, tl := range tools {
		e := tl.(map[string]any)
		names = append(names, e["name"].(string))
		if e["inputSchema"] == nil {
			t.Errorf("tool %v missing inputSchema", e["name"])
		}
	}
	if strings.Join(names, ",") != "synth_echo,synth_fail,synth_panic" {
		t.Errorf("tools/list order = %v, want name-sorted", names)
	}

	// tools/call: structured result out (input in, structured result out).
	rc := resps[2]["result"].(map[string]any)
	if isErr, _ := rc["isError"].(bool); isErr {
		t.Errorf("synth_echo call reported isError: %v", rc)
	}
	sc, ok := rc["structuredContent"].(map[string]any)
	if !ok || sc["echo"] != "hi" {
		t.Errorf("structuredContent = %v, want {echo: hi}", rc["structuredContent"])
	}
	content := rc["content"].([]any)
	first := content[0].(map[string]any)
	if first["type"] != "text" {
		t.Errorf("content[0].type = %v, want text", first["type"])
	}
	var textResult map[string]any
	if err := json.Unmarshal([]byte(first["text"].(string)), &textResult); err != nil {
		t.Errorf("content text is not JSON (%q): %v", first["text"], err)
	} else if textResult["echo"] != "hi" {
		t.Errorf("content text = %v, want echo hi", textResult)
	}

	// ping: an empty result, no error.
	rp := resps[3]
	if _, hasErr := rp["error"]; hasErr {
		t.Errorf("ping returned an error: %v", rp["error"])
	}
	if _, ok := rp["result"].(map[string]any); !ok {
		t.Errorf("ping result = %v, want an object", rp["result"])
	}
	if rp["id"].(float64) != 4 {
		t.Errorf("ping response id = %v, want 4", rp["id"])
	}
}

func TestMCPServerProtocolVersionNegotiation(t *testing.T) {
	reg := newMCPToolRegistry()
	// A client proposing a version the server does not speak gets the
	// server's pinned version back (MCP: respond with a version you
	// support) — never an error, never the client's guess.
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "initialize", map[string]any{"protocolVersion": "2024-11-05"}),
		mcpReq(2, "initialize", map[string]any{"protocolVersion": "2099-01-01"}),
		mcpReq(3, "initialize", map[string]any{}), // no proposal at all
	)
	for i, r := range resps {
		got := r["result"].(map[string]any)["protocolVersion"]
		if got != "2025-06-18" {
			t.Errorf("case %d: protocolVersion = %v, want the literal pin %q", i, got, "2025-06-18")
		}
	}
}

func TestMCPServerUnknownTool(t *testing.T) {
	reg := mcpTestRegistry(t)
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "tools/call", map[string]any{"name": "does_not_exist"}),
	)
	if len(resps) != 1 {
		t.Fatalf("want 1 response, got %d", len(resps))
	}
	r := resps[0]
	// A tool error is a SUCCESSFUL response with isError: true — never a
	// protocol error object.
	if _, hasErr := r["error"]; hasErr {
		t.Errorf("unknown tool produced a protocol error %v; want a tool-result error", r["error"])
	}
	res := r["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Errorf("unknown tool result missing isError: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "does_not_exist") {
		t.Errorf("unknown-tool message = %q, want it to name the tool", text)
	}
}

func TestMCPServerToolHandlerError(t *testing.T) {
	reg := mcpTestRegistry(t)
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "tools/call", map[string]any{"name": "synth_fail"}),
		mcpReq(2, "tools/call", map[string]any{"name": "synth_echo"}), // missing required arg
	)
	for i, r := range resps {
		res := r["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); !isErr {
			t.Errorf("case %d: handler failure missing isError: %v", i, res)
		}
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if text == "" {
			t.Errorf("case %d: tool error carries no message", i)
		}
	}
	if text := resps[0]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(text, "something broke") {
		t.Errorf("handler error text = %q, want the handler's message", text)
	}
	if text := resps[1]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(text, "text is required") {
		t.Errorf("validation error text = %q, want the handler's message", text)
	}
}

func TestMCPServerToolPanicRecovered(t *testing.T) {
	reg := mcpTestRegistry(t)
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "tools/call", map[string]any{"name": "synth_panic"}),
		mcpReq(2, "ping", nil), // the server keeps serving after the panic
	)
	if len(resps) != 2 {
		t.Fatalf("want 2 responses (panic contained), got %d", len(resps))
	}
	res := resps[0]["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Errorf("panicking tool result missing isError: %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "synthetic panic") {
		t.Errorf("panic result text = %q, want the panic value (no stack trace)", text)
	}
	if strings.Contains(text, "goroutine") {
		t.Errorf("panic result leaked a stack trace: %q", text)
	}
	if _, hasErr := resps[1]["error"]; hasErr {
		t.Errorf("ping after the panic failed: %v", resps[1]["error"])
	}
}

func TestMCPServerMalformedRequests(t *testing.T) {
	reg := mcpTestRegistry(t)
	lines := []string{
		`{"jsonrpc": "2.0", "id": 1, "method": "ping"`,                      // truncated → parse error
		`[{"jsonrpc":"2.0","id":2,"method":"ping"}]`,                        // batch → invalid request
		`{"jsonrpc":"2.0","id":3}`,                                          // no method → invalid request
		`{"jsonrpc":"1.0","id":4,"method":"ping"}`,                          // wrong version → invalid request
		`{"jsonrpc":"2.0","id":5,"method":42}`,                              // non-string method → invalid request
		`{"jsonrpc":"2.0","id":6,"method":"no_such_method"}`,                // unknown method
		`{"jsonrpc":"2.0","id":7,"method":"ping","params":"not-an-object"}`, // bad params
		mcpReq(8, "ping", nil),                                              // the server survives all of the above
	}
	resps := mcpRoundTrip(t, reg, lines...)
	if len(resps) != len(lines) {
		t.Fatalf("want %d responses, got %d: %v", len(lines), len(resps), resps)
	}
	want := []struct {
		id   float64
		code float64
	}{
		{0, -32700}, // parse error — id null (the line's id is not reliably parsable)
		{0, -32600}, // batch — answered with id null (see below)
		{3, -32600},
		{4, -32600},
		{5, -32600},
		{6, -32601}, // method not found
		{7, -32602}, // invalid params
		{8, 0},      // success
	}
	for i, r := range resps {
		w := want[i]
		if w.code == 0 {
			// the successful ping
			if _, hasErr := r["error"]; hasErr {
				t.Errorf("case %d: ping after malformed input failed: %v", i, r["error"])
			}
			continue
		}
		errObj, ok := r["error"].(map[string]any)
		if !ok {
			t.Errorf("case %d: want a JSON-RPC error, got %v", i, r)
			continue
		}
		if errObj["code"].(float64) != w.code {
			t.Errorf("case %d: error code = %v, want %v", i, errObj["code"], w.code)
		}
		if msg, _ := errObj["message"].(string); msg == "" {
			t.Errorf("case %d: error carries no message", i)
		}
		if w.id != 0 {
			if id, ok := r["id"].(float64); !ok || id != w.id {
				t.Errorf("case %d: response id = %v, want %v", i, r["id"], w.id)
			}
		} else if r["id"] != nil {
			t.Errorf("case %d: batch error answered with id %v, want null", i, r["id"])
		}
	}
}

func TestMCPServerToolsCallInvalidParams(t *testing.T) {
	reg := mcpTestRegistry(t)
	resps := mcpRoundTrip(t, reg,
		mcpReq(1, "tools/call", map[string]any{}), // no name
		mcpReq(2, "tools/call", map[string]any{"name": "synth_echo", "arguments": "not-an-object"}),
	)
	for i, r := range resps {
		errObj, ok := r["error"].(map[string]any)
		if !ok {
			t.Errorf("case %d: want an invalid-params protocol error, got %v", i, r)
			continue
		}
		if errObj["code"].(float64) != -32602 {
			t.Errorf("case %d: error code = %v, want -32602", i, errObj["code"])
		}
	}
}

func TestMCPServerEmptyRegistryListsEmpty(t *testing.T) {
	// An EMPTY registry answers tools/list with an empty array (not null,
	// not an error) — the mechanism the production surface (LOCA-192's
	// tools, LOCA-193's) grows from. Throwaway registry: the pin is the
	// empty-list shape, not what the production registry holds.
	resps := mcpRoundTrip(t, newMCPToolRegistry(), mcpReq(1, "tools/list", nil))
	tools, ok := resps[0]["result"].(map[string]any)["tools"].([]any)
	if !ok || len(tools) != 0 {
		t.Errorf("empty registry tools/list = %v, want an empty array", resps[0]["result"])
	}
}

func TestMCPRegistryContract(t *testing.T) {
	reg := newMCPToolRegistry()
	okTool := mcpTool{
		Name:        "b_tool",
		Description: "d",
		InputSchema: map[string]any{"type": "object"},
		Handler:     func(args map[string]any) (any, error) { return nil, nil },
	}
	// Registration faults are errors, not panics: duplicate name, empty
	// name, missing handler, missing input schema.
	if err := reg.register(okTool); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := reg.register(okTool); err == nil {
		t.Error("duplicate registration accepted")
	}
	if err := reg.register(mcpTool{Name: "", InputSchema: okTool.InputSchema, Handler: okTool.Handler}); err == nil {
		t.Error("empty-name registration accepted")
	}
	if err := reg.register(mcpTool{Name: "no_handler", InputSchema: okTool.InputSchema}); err == nil {
		t.Error("missing-handler registration accepted")
	}
	if err := reg.register(mcpTool{Name: "no_schema", Handler: okTool.Handler}); err == nil {
		t.Error("missing-input-schema registration accepted")
	}
	// list() is sorted by name regardless of insertion order.
	if err := reg.register(mcpTool{Name: "a_tool", InputSchema: okTool.InputSchema, Handler: okTool.Handler}); err != nil {
		t.Fatalf("register a_tool: %v", err)
	}
	list := reg.list()
	if len(list) != 2 || list[0].Name != "a_tool" || list[1].Name != "b_tool" {
		t.Errorf("list order = %v %v, want a_tool then b_tool", list[0].Name, list[1].Name)
	}
	if got, ok := reg.get("b_tool"); !ok || got.Name != "b_tool" {
		t.Errorf("get(b_tool) = %v, %v", got, ok)
	}
	if _, ok := reg.get("missing"); ok {
		t.Error("get(missing) reported found")
	}
	// The production registry's surface is pinned in mcp_tools_obs_test.go
	// (TestMCPToolRegistrySurface) — this test stays pure mechanism.
}
