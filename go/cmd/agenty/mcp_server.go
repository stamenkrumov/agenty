package main

// LOCA-191 — the agenty MCP server's protocol core (story LOCA-189,
// docs/PLAN-mcp-server.md §2/§4). `agenty mcp` is a stdio MCP server:
// line-delimited JSON-RPC 2.0 on stdin, responses on stdout, built on the
// Go standard library only — go.mod has zero dependencies today and must
// stay that way.
//
// v1 implements exactly the methods a tool server needs:
//
//	initialize                 — version negotiation (the served version is
//	                             pinned below; a client that proposes it gets
//	                             an echo, any other proposal gets the pin —
//	                             the spec's "respond with a version you
//	                             support"), serverInfo + capabilities.
//	notifications/initialized  — lifecycle ack; recorded, never answered
//	                             (a notification gets no response, ever).
//	tools/list                 — the registry, sorted by name, each entry
//	                             with its input schema (and output schema
//	                             when the tool declares one).
//	tools/call                 — one tool's handler over its arguments;
//	                             failures surface as a tool-result error
//	                             (isError: true + a human-readable message),
//	                             never as a protocol error or a stack trace.
//	ping                       — liveness; an empty result.
//
// Error contract (the two shapes stay distinct — pinned by
// mcp_server_test.go): a malformed REQUEST (unparsable line, batch, wrong
// jsonrpc, unknown method, bad params) gets a spec-shaped JSON-RPC error
// response; a tool that fails or does not exist gets a successful response
// whose result carries isError: true. Execution is sequential on the single
// stream (one request at a time, in order) and the server shares no state
// with the watcher daemon — later tools read state files and call library
// functions in-process.
//
// Requests are accepted in any order (no initialize-first gate): the MCP
// spec asks clients to initialize first, but a local stdio peer gains
// nothing from a gate that only adds a failure mode — lifecycle state is
// recorded, not enforced.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// mcpProtocolVersion is the protocol revision this server SERVES (pinned).
// Negotiation echoes a client's proposal only when it is exactly one of the
// supported revisions; anything else gets the pin back (MCP: "the server
// MUST respond with another protocol version it supports"). A future
// revision extends mcpSupportedProtocolVersions and this pin together.
const mcpProtocolVersion = "2025-06-18"

// mcpSupportedProtocolVersions — every revision this server speaks. v1
// speaks exactly the pinned one; the list is the negotiation surface a
// second revision would extend.
var mcpSupportedProtocolVersions = []string{mcpProtocolVersion}

// JSON-RPC 2.0 standard error codes (the ones this server can emit).
const (
	mcpErrParse          = -32700
	mcpErrInvalidRequest = -32600
	mcpErrMethodNotFound = -32601
	mcpErrInvalidParams  = -32602
	mcpErrInternal       = -32603
)

// mcpMaxLineBytes bounds one inbound message: a tool result or an argument
// map larger than this is refused rather than buffered without limit.
const mcpMaxLineBytes = 8 * 1024 * 1024

// mcpServer is the stdio server: a scanner over the input stream, a
// buffered writer over the output stream, and the tool registry it serves.
type mcpServer struct {
	scanner *bufio.Scanner
	out     *bufio.Writer
	tools   *mcpToolRegistry

	// lifecycle state (recorded, not enforced — see the file header)
	initialized    bool
	clientInfo     map[string]any
	protocolClient string // the version the client proposed, for diagnostics
}

// newMCPServer wires the server over arbitrary streams — the production
// path passes os.Stdin/os.Stdout (mcp_cli.go); the tests pass pipes.
func newMCPServer(in io.Reader, out io.Writer, tools *mcpToolRegistry) *mcpServer {
	s := &mcpServer{out: bufio.NewWriter(out), tools: tools}
	s.scanner = bufio.NewScanner(in)
	s.scanner.Buffer(make([]byte, 0, 64*1024), mcpMaxLineBytes)
	return s
}

// Run serves until the input stream ends (the client closed stdin) or the
// line scanner fails. A scanner failure (an over-long line, an I/O error)
// leaves the stream desynchronized — there is no safe resync point in line
// framing — so it answers once with a parse error and stops.
func (s *mcpServer) Run() {
	for s.scanner.Scan() {
		s.handleLine(s.scanner.Text())
	}
	s.out.Flush()
	if s.scanner.Err() != nil {
		s.respond(nil, nil, &jsonRPCError{Code: mcpErrParse, Message: "input stream error: " + s.scanner.Err().Error()})
	}
}

// handleLine processes one inbound line: framing decisions first (batch,
// unparsable, malformed), then method dispatch.
func (s *mcpServer) handleLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return // blank lines carry no message; skip them
	}
	if strings.HasPrefix(line, "[") {
		// JSON-RPC 2.0 batches were removed from MCP (2025-06-18) — refuse
		// with the invalid-request shape; there is no id to answer to.
		s.respond(nil, nil, &jsonRPCError{Code: mcpErrInvalidRequest, Message: "JSON-RPC batching is not supported"})
		return
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		s.respond(nil, nil, &jsonRPCError{Code: mcpErrParse, Message: "parse error: " + err.Error()})
		return
	}
	id, hasID := raw["id"]
	methodRaw, hasMethod := raw["method"]

	// jsonrpc must be exactly "2.0" when present; anything else is not a
	// JSON-RPC 2.0 message.
	if v, ok := raw["jsonrpc"]; ok {
		var jv string
		if err := json.Unmarshal(v, &jv); err != nil || jv != "2.0" {
			s.respond(idOr(id, hasID), nil, &jsonRPCError{Code: mcpErrInvalidRequest, Message: `invalid request: jsonrpc must be "2.0"`})
			return
		}
	}
	var method string
	if hasMethod {
		if err := json.Unmarshal(methodRaw, &method); err != nil || method == "" {
			s.respond(idOr(id, hasID), nil, &jsonRPCError{Code: mcpErrInvalidRequest, Message: "invalid request: method must be a non-empty string"})
			return
		}
	} else {
		s.respond(idOr(id, hasID), nil, &jsonRPCError{Code: mcpErrInvalidRequest, Message: "invalid request: missing method"})
		return
	}

	// A notification carries no id (MCP: notifications MUST NOT include
	// one); an explicit null id is treated the same — there is no request
	// to answer to. Everything else is a request and gets a response.
	isNotification := !hasID || string(id) == "null"

	var params map[string]any
	if praw, ok := raw["params"]; ok && string(praw) != "null" {
		if err := json.Unmarshal(praw, &params); err != nil || params == nil {
			if isNotification {
				return // a notification is dropped, not answered — even malformed
			}
			s.respond(id, nil, &jsonRPCError{Code: mcpErrInvalidParams, Message: "invalid params: expected an object"})
			return
		}
	}
	if params == nil {
		params = map[string]any{}
	}
	s.dispatch(method, id, isNotification, params)
}

// dispatch runs one method. The response id is the caller's (echoed
// byte-for-byte); notifications never get one.
func (s *mcpServer) dispatch(method string, id json.RawMessage, isNotification bool, params map[string]any) {
	switch method {
	case "initialize":
		s.respond(id, s.initializeResult(params), nil)
	case "notifications/initialized":
		s.initialized = true
		if ci, ok := params["clientInfo"].(map[string]any); ok {
			s.clientInfo = ci
		}
		// never answered — a notification
	case "ping":
		s.respond(id, map[string]any{}, nil)
	case "tools/list":
		s.respond(id, s.toolsListResult(), nil)
	case "tools/call":
		res, perr := s.toolsCallResult(params)
		if perr != nil {
			if isNotification {
				return
			}
			s.respond(id, nil, perr)
			return
		}
		s.respond(id, res, nil)
	default:
		if isNotification {
			return // unknown notifications are dropped (MCP)
		}
		s.respond(id, nil, &jsonRPCError{Code: mcpErrMethodNotFound,
			Message: "method not found: " + method})
	}
}

// initializeResult answers the handshake: the pinned protocol version
// (echoed only when the client proposed a supported one), the tool
// capability, and the server identity.
func (s *mcpServer) initializeResult(params map[string]any) map[string]any {
	served := mcpProtocolVersion
	if cv, ok := params["protocolVersion"].(string); ok {
		s.protocolClient = cv
		for _, v := range mcpSupportedProtocolVersions {
			if cv == v {
				served = cv // the client's proposal is supported — echo it
				break
			}
		}
	}
	if ci, ok := params["clientInfo"].(map[string]any); ok {
		s.clientInfo = ci
	}
	return map[string]any{
		"protocolVersion": served,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "agenty",
			"version": frameworkVersion,
		},
	}
}

// toolsListResult is the registry as MCP tool entries, sorted by name for
// a stable listing.
func (s *mcpServer) toolsListResult() map[string]any {
	list := s.tools.list()
	tools := make([]any, 0, len(list))
	for _, t := range list {
		entry := map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		}
		if t.OutputSchema != nil {
			entry["outputSchema"] = t.OutputSchema
		}
		tools = append(tools, entry)
	}
	return map[string]any{"tools": tools}
}

// toolsCallResult validates the request side of tools/call and runs the
// tool. A missing name or non-object arguments is an invalid-params
// PROTOCOL error (returned as the second value); everything the tool itself
// does wrong — failure, unknown name, panic — comes back as isError: true
// in an otherwise successful result.
func (s *mcpServer) toolsCallResult(params map[string]any) (map[string]any, *jsonRPCError) {
	name, ok := params["name"].(string)
	if !ok || name == "" {
		return nil, &jsonRPCError{Code: mcpErrInvalidParams, Message: "invalid params: tools/call requires a tool name"}
	}
	args, ok := params["arguments"].(map[string]any)
	if !ok && params["arguments"] != nil {
		return nil, &jsonRPCError{Code: mcpErrInvalidParams, Message: "invalid params: arguments must be an object"}
	}
	if args == nil {
		args = map[string]any{}
	}
	tool, found := s.tools.get(name)
	if !found {
		// An unknown tool is a TOOL error, not a protocol error: the
		// request was well-formed, the name simply is not in the registry.
		return mcpToolError("unknown tool: " + name), nil
	}
	return s.runTool(tool, name, args), nil
}

// runTool executes a handler with panic containment: a tool that panics
// fails as a tool error carrying its panic value (never a stack trace),
// and the server keeps serving.
func (s *mcpServer) runTool(tool mcpTool, name string, args map[string]any) (res map[string]any) {
	defer func() {
		if r := recover(); r != nil {
			res = mcpToolError(fmt.Sprintf("tool %q failed: %v", name, r))
		}
	}()
	out, err := tool.Handler(args)
	if err != nil {
		return mcpToolError(err.Error())
	}
	if out == nil {
		return map[string]any{"content": []any{}}
	}
	res = map[string]any{
		"content": []any{map[string]any{"type": "text", "text": mcpResultText(out)}},
	}
	if tool.OutputSchema != nil {
		res["structuredContent"] = out
	}
	return res
}

// mcpToolError is the tool-failure result shape: a successful response
// whose content says the tool failed, in plain language.
func mcpToolError(msg string) map[string]any {
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": msg}},
		"isError": true,
	}
}

// mcpResultText renders a handler's result as the text content: compact
// JSON for structured values (the tools ship data, an agent consumes it),
// the string itself for a string result.
func mcpResultText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if b, err := json.Marshal(v); err == nil {
		return string(b)
	}
	return fmt.Sprint(v)
}

// respond writes one response line and flushes it — every answer reaches
// the peer immediately (a client may be waiting on it before it sends the
// next request). A nil id answers as null (the parse-error shape); a
// non-nil result with a nil error is the success shape.
func (s *mcpServer) respond(id json.RawMessage, result any, rerr *jsonRPCError) {
	msg := map[string]any{"jsonrpc": "2.0"}
	if id == nil {
		msg["id"] = nil
	} else {
		msg["id"] = id
	}
	if rerr != nil {
		msg["error"] = rerr
	} else {
		msg["result"] = result
	}
	b, err := json.Marshal(msg)
	if err != nil {
		// Only reachable if a result carried something unmarshalable —
		// degrade to an internal error rather than lose the answer.
		b, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error":   &jsonRPCError{Code: mcpErrInternal, Message: "response could not be encoded: " + err.Error()},
		})
	}
	s.out.Write(append(b, '\n'))
	s.out.Flush()
}

// idOr normalizes the request id for an error response: a missing id and
// an explicit null both answer as null (there is no request to correlate).
func idOr(id json.RawMessage, hasID bool) json.RawMessage {
	if !hasID || string(id) == "null" {
		return nil
	}
	return id
}

// jsonRPCError is the wire shape of a JSON-RPC 2.0 error object.
type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
