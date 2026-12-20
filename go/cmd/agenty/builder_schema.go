package main

// LOCA-178 — the workflow builder's flow graph schema (docs/PLAN-workflow-builder.md
// §3.1, story LOCA-177).
//
// A flow is a versioned JSON document (`schema: agenty.flow/v1`): nodes of
// kind start / step / condition / loop / end with layout positions, and
// directed edges that may carry a condition branch label. This file owns
// the Go types, the tolerant load/save pair and the validator that every
// face (builder core, `agenty builder`, the web UI section, the exporter)
// runs against — one source of truth, so a flow that saves in one face
// cannot fail validation in another.
//
// Two serialization contracts are pinned here:
//
//   - Tolerant reader: unknown fields at document, node, branch and edge
//     level survive a load → save round-trip (a future schema version may
//     add fields without a silent rename). Known fields keep their decoded
//     values; unknown ones ride along as raw JSON.
//   - Byte-stable writer: the encoder emits keys in a fixed order (known
//     fields in declaration order, unknown fields sorted), so the same flow
//     always saves byte-identically.
//
// The validator reports *every* problem with a node/edge path and a reason;
// the six violation classes are the plan's: orphan nodes, unknown branch
// labels on an edge, unreachable `end`, missing `start`, cycles through
// non-loop blocks, duplicate ids. A cycle made only of loop blocks is the
// loop's own repetition mechanism (plan §3.3) and is NOT a violation.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// FlowSchemaV1 is the only schema version this build reads and writes.
const FlowSchemaV1 = "agenty.flow/v1"

// The node kinds a flow may contain (plan §3.1).
const (
	FlowNodeStart     = "start"
	FlowNodeStep      = "step"
	FlowNodeCondition = "condition"
	FlowNodeLoop      = "loop"
	FlowNodeEnd       = "end"
)

// Finding codes — the validator's violation classes.
const (
	FlowFindingDuplicateId    = "duplicate-id"
	FlowFindingMissingStart   = "missing-start"
	FlowFindingOrphan         = "orphan"
	FlowFindingUnknownBranch  = "unknown-branch"
	FlowFindingUnreachableEnd = "unreachable-end"
	FlowFindingCycle          = "cycle"
)

// FlowFinding is one problem the validator reports: a stable machine code,
// a path to the offending node or edge (`nodes[i]`, `edges[i].branch`, or
// `graph` for flow-level problems) and a human-readable reason.
type FlowFinding struct {
	Code   string `json:"code"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// FlowBranch is one declared branch label of a condition node. The first
// branch is the default/failure target of the verdict protocol (plan §3.3).
type FlowBranch struct {
	Label string `json:"label"`
	// Extra holds unknown fields found on this branch, preserved verbatim
	// across a load → save round-trip (tolerant reader).
	Extra map[string]json.RawMessage `json:"-"`
}

// FlowNode is one block of the graph. Only ID and Type are required; the
// rest are kind-specific (plan §3.1): steps carry Title/Body/Skills,
// conditions carry Criteria plus the Branches label set, loops carry
// Criteria plus MaxIterations. X/Y are the editor layout position.
type FlowNode struct {
	ID   string `json:"id"`
	Type string `json:"type"`

	Title  string   `json:"title,omitempty"`
	Body   string   `json:"body,omitempty"`
	Skills []string `json:"skills,omitempty"`

	Criteria string       `json:"criteria,omitempty"`
	Branches []FlowBranch `json:"branches,omitempty"`

	MaxIterations int `json:"maxIterations,omitempty"`

	X float64 `json:"x,omitempty"`
	Y float64 `json:"y,omitempty"`

	// Extra holds unknown fields found on this node, preserved verbatim
	// across a load → save round-trip (tolerant reader).
	Extra map[string]json.RawMessage `json:"-"`
}

// FlowEdge is a directed connection between two nodes. Branch is set only
// on edges out of a condition node and must be one of that node's declared
// branch labels.
type FlowEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Branch string `json:"branch,omitempty"`

	// Extra holds unknown fields found on this edge, preserved verbatim
	// across a load → save round-trip (tolerant reader).
	Extra map[string]json.RawMessage `json:"-"`
}

// Flow is the whole versioned document.
type Flow struct {
	Schema      string `json:"schema"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Nodes       []FlowNode
	Edges       []FlowEdge

	// Extra holds unknown fields found at document level, preserved
	// verbatim across a load → save round-trip (tolerant reader).
	Extra map[string]json.RawMessage `json:"-"`
}

// flowNodeKeys / flowEdgeKeys / flowBranchKeys / flowKeys are the known
// field names each type decodes; everything else lands in Extra.
var (
	flowKeys       = []string{"schema", "name", "description", "nodes", "edges"}
	flowNodeKeys   = []string{"id", "type", "title", "body", "skills", "criteria", "branches", "maxIterations", "x", "y"}
	flowEdgeKeys   = []string{"from", "to", "branch"}
	flowBranchKeys = []string{"label"}
)

// jsonField is one ordered key/value pair of a JSON object.
type jsonField struct {
	Key string
	Raw json.RawMessage
}

// encodeJSONObject writes the pairs as a compact JSON object, keys in the
// given order. Values are expected pre-marshalled (compactRaw for extras).
func encodeJSONObject(pairs []jsonField) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(p.Key)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(p.Raw)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// compactRaw re-compacts a raw JSON value so embedded whitespace from the
// source document cannot leak into the deterministic output.
func compactRaw(v []byte) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, v); err != nil {
		return json.RawMessage(v)
	}
	return buf.Bytes()
}

// sortedRawKeys returns the extra-field names in sorted order — the
// deterministic tail of every encoded object.
func sortedRawKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// splitKnown partitions a decoded object into the given known keys (which
// the caller re-decodes into typed fields) and the rest (Extra).
func splitKnown(m map[string]json.RawMessage, known []string) map[string]json.RawMessage {
	isKnown := make(map[string]bool, len(known))
	for _, k := range known {
		isKnown[k] = true
	}
	extra := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		if !isKnown[k] {
			extra[k] = v
		}
	}
	return extra
}

// MarshalJSON emits the known fields in declaration order, then the unknown
// ones sorted — the byte-stable contract.
func (f Flow) MarshalJSON() ([]byte, error) {
	pairs := []jsonField{}
	add := func(key string, val any) error {
		raw, err := json.Marshal(val)
		if err != nil {
			return err
		}
		pairs = append(pairs, jsonField{key, raw})
		return nil
	}
	if err := add("schema", f.Schema); err != nil {
		return nil, err
	}
	if err := add("name", f.Name); err != nil {
		return nil, err
	}
	if f.Description != "" {
		if err := add("description", f.Description); err != nil {
			return nil, err
		}
	}
	nodes, err := json.Marshal(f.Nodes)
	if err != nil {
		return nil, err
	}
	pairs = append(pairs, jsonField{"nodes", nodes})
	edges, err := json.Marshal(f.Edges)
	if err != nil {
		return nil, err
	}
	pairs = append(pairs, jsonField{"edges", edges})
	for _, k := range sortedRawKeys(f.Extra) {
		pairs = append(pairs, jsonField{k, compactRaw(f.Extra[k])})
	}
	return encodeJSONObject(pairs)
}

// UnmarshalJSON decodes the known fields and keeps the rest in Extra.
func (f *Flow) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	var shape struct {
		Schema      string     `json:"schema"`
		Name        string     `json:"name"`
		Description string     `json:"description"`
		Nodes       []FlowNode `json:"nodes"`
		Edges       []FlowEdge `json:"edges"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return fmt.Errorf("flow document: %w", err)
	}
	*f = Flow{Schema: shape.Schema, Name: shape.Name, Description: shape.Description,
		Nodes: shape.Nodes, Edges: shape.Edges, Extra: splitKnown(m, flowKeys)}
	return nil
}

func (n FlowNode) MarshalJSON() ([]byte, error) {
	pairs := []jsonField{}
	add := func(key string, val any) error {
		raw, err := json.Marshal(val)
		if err != nil {
			return err
		}
		pairs = append(pairs, jsonField{key, raw})
		return nil
	}
	if err := add("id", n.ID); err != nil {
		return nil, err
	}
	if err := add("type", n.Type); err != nil {
		return nil, err
	}
	for _, opt := range []struct {
		key string
		val string
	}{
		{"title", n.Title}, {"body", n.Body}, {"criteria", n.Criteria},
	} {
		if opt.val != "" {
			if err := add(opt.key, opt.val); err != nil {
				return nil, err
			}
		}
	}
	if len(n.Skills) > 0 {
		if err := add("skills", n.Skills); err != nil {
			return nil, err
		}
	}
	if len(n.Branches) > 0 {
		if err := add("branches", n.Branches); err != nil {
			return nil, err
		}
	}
	if n.MaxIterations != 0 {
		if err := add("maxIterations", n.MaxIterations); err != nil {
			return nil, err
		}
	}
	if n.X != 0 {
		if err := add("x", n.X); err != nil {
			return nil, err
		}
	}
	if n.Y != 0 {
		if err := add("y", n.Y); err != nil {
			return nil, err
		}
	}
	for _, k := range sortedRawKeys(n.Extra) {
		pairs = append(pairs, jsonField{k, compactRaw(n.Extra[k])})
	}
	return encodeJSONObject(pairs)
}

func (n *FlowNode) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	var shape struct {
		ID            string       `json:"id"`
		Type          string       `json:"type"`
		Title         string       `json:"title"`
		Body          string       `json:"body"`
		Skills        []string     `json:"skills"`
		Criteria      string       `json:"criteria"`
		Branches      []FlowBranch `json:"branches"`
		MaxIterations int          `json:"maxIterations"`
		X             float64      `json:"x"`
		Y             float64      `json:"y"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return fmt.Errorf("flow node %q: %w", m["id"], err)
	}
	*n = FlowNode{ID: shape.ID, Type: shape.Type, Title: shape.Title, Body: shape.Body,
		Skills: shape.Skills, Criteria: shape.Criteria, Branches: shape.Branches,
		MaxIterations: shape.MaxIterations, X: shape.X, Y: shape.Y,
		Extra: splitKnown(m, flowNodeKeys)}
	return nil
}

func (e FlowEdge) MarshalJSON() ([]byte, error) {
	pairs := []jsonField{}
	add := func(key string, val any) error {
		raw, err := json.Marshal(val)
		if err != nil {
			return err
		}
		pairs = append(pairs, jsonField{key, raw})
		return nil
	}
	if err := add("from", e.From); err != nil {
		return nil, err
	}
	if err := add("to", e.To); err != nil {
		return nil, err
	}
	if e.Branch != "" {
		if err := add("branch", e.Branch); err != nil {
			return nil, err
		}
	}
	for _, k := range sortedRawKeys(e.Extra) {
		pairs = append(pairs, jsonField{k, compactRaw(e.Extra[k])})
	}
	return encodeJSONObject(pairs)
}

func (e *FlowEdge) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	var shape struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return fmt.Errorf("flow edge %q→%q: %w", m["from"], m["to"], err)
	}
	*e = FlowEdge{From: shape.From, To: shape.To, Branch: shape.Branch,
		Extra: splitKnown(m, flowEdgeKeys)}
	return nil
}

func (b FlowBranch) MarshalJSON() ([]byte, error) {
	pairs := []jsonField{}
	raw, err := json.Marshal(b.Label)
	if err != nil {
		return nil, err
	}
	pairs = append(pairs, jsonField{"label", raw})
	for _, k := range sortedRawKeys(b.Extra) {
		pairs = append(pairs, jsonField{k, compactRaw(b.Extra[k])})
	}
	return encodeJSONObject(pairs)
}

func (b *FlowBranch) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	var shape struct {
		Label string `json:"label"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return fmt.Errorf("flow branch: %w", err)
	}
	*b = FlowBranch{Label: shape.Label, Extra: splitKnown(m, flowBranchKeys)}
	return nil
}

// ParseFlow decodes a flow document and enforces the schema version — a
// document that is not a v1 flow is a load error, not a finding.
func ParseFlow(raw []byte) (*Flow, error) {
	var f Flow
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse flow: %w", err)
	}
	if f.Schema == "" {
		return nil, fmt.Errorf("parse flow: missing %q field (expected %q)", "schema", FlowSchemaV1)
	}
	if f.Schema != FlowSchemaV1 {
		return nil, fmt.Errorf("parse flow: unsupported schema %q (this build reads %q)", f.Schema, FlowSchemaV1)
	}
	return &f, nil
}

// LoadFlow reads and parses a flow file from disk.
func LoadFlow(path string) (*Flow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("load flow %s: %w", path, err)
	}
	f, err := ParseFlow(raw)
	if err != nil {
		return nil, fmt.Errorf("load flow %s: %w", path, err)
	}
	return f, nil
}

// Save writes the flow as indented JSON with a trailing newline. The key
// order is fixed, so saving the same flow twice produces the same bytes.
func (f *Flow) Save(path string) error {
	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("save flow %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return fmt.Errorf("save flow %s: %w", path, err)
	}
	return nil
}

// Validate reports every problem with the flow, each as a path + reason
// finding. The classes (plan §3.1): missing `start`, duplicate ids, orphan
// nodes, unknown branch labels on an edge, unreachable `end`, and cycles
// through non-loop blocks. Findings come back in a deterministic order
// (class by class, then document order); an empty slice means the flow is
// valid. Edges that reference unknown nodes are ignored by the graph
// walks — the classes above do not cover dangling endpoints.
func (f *Flow) Validate() []FlowFinding {
	var out []FlowFinding

	// Index the nodes by id; the first occurrence wins for edge resolution.
	byID := make(map[string]int, len(f.Nodes))
	for i, nd := range f.Nodes {
		if _, ok := byID[nd.ID]; !ok {
			byID[nd.ID] = i
		}
	}

	// Missing start.
	startIdx := -1
	for i, nd := range f.Nodes {
		if nd.Type == FlowNodeStart {
			startIdx = i
			break
		}
	}
	if startIdx == -1 {
		out = append(out, FlowFinding{
			Code:   FlowFindingMissingStart,
			Path:   "graph",
			Reason: "flow has no start node",
		})
	}

	// Duplicate ids.
	seen := make(map[string]int, len(f.Nodes))
	for i, nd := range f.Nodes {
		if prev, ok := seen[nd.ID]; ok {
			out = append(out, FlowFinding{
				Code:   FlowFindingDuplicateId,
				Path:   fmt.Sprintf("nodes[%d]", i),
				Reason: fmt.Sprintf("duplicate node id %q (first declared at nodes[%d])", nd.ID, prev),
			})
			continue
		}
		seen[nd.ID] = i
	}

	// Orphan nodes: no edge touches them at all.
	for i, nd := range f.Nodes {
		connected := false
		for _, e := range f.Edges {
			if e.From == nd.ID || e.To == nd.ID {
				connected = true
				break
			}
		}
		if !connected {
			out = append(out, FlowFinding{
				Code:   FlowFindingOrphan,
				Path:   fmt.Sprintf("nodes[%d]", i),
				Reason: fmt.Sprintf("node %q is not connected to any edge", nd.ID),
			})
		}
	}

	// Unknown branch labels on edges: the label must be declared on the
	// (condition) source node.
	for j, e := range f.Edges {
		if e.Branch == "" {
			continue
		}
		srcIdx, ok := byID[e.From]
		if !ok {
			continue // dangling source: not one of the six classes
		}
		src := f.Nodes[srcIdx]
		if src.Type != FlowNodeCondition {
			out = append(out, FlowFinding{
				Code: FlowFindingUnknownBranch,
				Path: fmt.Sprintf("edges[%d].branch", j),
				Reason: fmt.Sprintf("edge from nodes[%d] (%s %q) carries branch label %q, but that node declares no branches",
					srcIdx, src.Type, src.ID, e.Branch),
			})
			continue
		}
		declared := false
		for _, b := range src.Branches {
			if b.Label == e.Branch {
				declared = true
				break
			}
		}
		if !declared {
			labels := make([]string, 0, len(src.Branches))
			for _, b := range src.Branches {
				labels = append(labels, b.Label)
			}
			out = append(out, FlowFinding{
				Code: FlowFindingUnknownBranch,
				Path: fmt.Sprintf("edges[%d].branch", j),
				Reason: fmt.Sprintf("branch label %q is not declared on nodes[%d] (condition %q); declared labels: %s",
					e.Branch, srcIdx, src.ID, strings.Join(labels, ", ")),
			})
		}
	}

	// Unreachable end nodes: BFS from the start over resolvable edges.
	if startIdx != -1 {
		adj := make(map[int][]int, len(f.Nodes))
		for _, e := range f.Edges {
			from, ok1 := byID[e.From]
			to, ok2 := byID[e.To]
			if ok1 && ok2 {
				adj[from] = append(adj[from], to)
			}
		}
		reachable := make(map[int]bool, len(f.Nodes))
		stack := []int{startIdx}
		reachable[startIdx] = true
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, nxt := range adj[cur] {
				if !reachable[nxt] {
					reachable[nxt] = true
					stack = append(stack, nxt)
				}
			}
		}
		for i, nd := range f.Nodes {
			if nd.Type == FlowNodeEnd && !reachable[i] {
				out = append(out, FlowFinding{
					Code:   FlowFindingUnreachableEnd,
					Path:   fmt.Sprintf("nodes[%d]", i),
					Reason: fmt.Sprintf("end node %q is not reachable from the start node", nd.ID),
				})
			}
		}
	}

	// Cycles through non-loop blocks: DFS over every node (a cycle is a
	// cycle wherever it sits); a back edge closes a cycle, and the cycle is
	// reported only when a non-loop block participates in it. Loops may
	// cycle — that is their repetition mechanism (plan §3.3).
	const (
		white = 0 // unvisited
		gray  = 1 // on the current DFS stack
		black = 2 // finished
	)
	color := make(map[int]int, len(f.Nodes))
	var reportCycle func(cycle []int)
	reported := make(map[string]bool)
	reportCycle = func(cycle []int) {
		key := make([]string, len(cycle))
		for i, idx := range cycle {
			key[i] = f.Nodes[idx].ID
		}
		sort.Strings(key)
		ks := strings.Join(key, ",")
		if reported[ks] {
			return
		}
		reported[ks] = true
		// Only cycles through a non-loop block are violations.
		firstNonLoop := -1
		for _, idx := range cycle {
			if f.Nodes[idx].Type != FlowNodeLoop {
				firstNonLoop = idx
				break
			}
		}
		if firstNonLoop == -1 {
			return
		}
		path := make([]string, 0, len(cycle)+1)
		for _, idx := range cycle {
			path = append(path, f.Nodes[idx].ID)
		}
		path = append(path, f.Nodes[cycle[0]].ID)
		nd := f.Nodes[firstNonLoop]
		out = append(out, FlowFinding{
			Code: FlowFindingCycle,
			Path: fmt.Sprintf("nodes[%d]", firstNonLoop),
			Reason: fmt.Sprintf("cycle through non-loop block %q (%s): %s",
				nd.ID, nd.Type, strings.Join(path, " → ")),
		})
	}
	var dfs func(idx int, stack []int)
	dfs = func(idx int, stack []int) {
		color[idx] = gray
		stack = append(stack, idx)
		for _, e := range f.Edges {
			if e.From != f.Nodes[idx].ID {
				continue
			}
			to, ok := byID[e.To]
			if !ok {
				continue // dangling target: not one of the six classes
			}
			switch color[to] {
			case gray:
				// Back edge: the cycle is the stack from `to` down.
				at := -1
				for i, s := range stack {
					if s == to {
						at = i
						break
					}
				}
				if at >= 0 {
					reportCycle(stack[at:])
				}
			case white:
				dfs(to, stack)
			}
		}
		color[idx] = black
	}
	for i := range f.Nodes {
		if color[i] == white {
			dfs(i, nil)
		}
	}

	return out
}
