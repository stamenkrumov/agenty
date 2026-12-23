package main

// transcript.go — the transcript reader (LOCA-130, plan
// docs/PLAN-session-chat-ui.md §2.1): turns the agent's own conversation
// log (the adapter's conv-log-dir, JSONL) into the normalized event stream
// the Sessions screen renders as a live chat. Roles, tool calls and
// timestamps are the agent's own structured record — data, not screen
// scraping (the pane tail survives nothing: no structure, no history past
// the scrollback).
//
// Design notes (the decisions a reviewer should see):
//
//   - EVENT MODEL (plan §2.1): {id, ts, kind, role, text, tool, toolUseId,
//     status, sidechain}. Kinds: operator message, assistant text, tool use,
//     tool result, system notice. `id` is the JSONL line's uuid (a line
//     that emits several events suffixes the content-block index,
//     "uuid:1") so the UI can dedupe and update in place; `toolUseId` links
//     a tool_use to its tool_result.
//   - INCREMENTAL TAIL: a per-project byte cursor ({file, offset}) serves
//     only what is new since the last poll. A partially written last line
//     (no trailing newline) is never consumed — the next read seeks back to
//     it and picks it up when complete. A rotated-in file (a newer-mtime
//     .jsonl appears) or a same-name truncation (offset past EOF) restarts
//     the cursor at 0 for the new file — a fresh session file is a fresh
//     transcript, and the UI re-renders from it.
//   - TOOL STATUS: a tool_use event is "running" unless its tool_result is
//     already in the same read window ("done", or "failed" when is_error);
//     the tool_result event always carries the resolved tool NAME (the
//     reader remembers id → name across reads per project) and its own
//     done/failed status — so the UI flips a chip when the result arrives
//     in a later poll, without the reader ever re-emitting an old event
//     (AC: a second read returns ONLY what was appended).
//   - CAPABILITY GAP: an adapter that declares no conv-log-dir (opencode
//     keeps its history in SQLite) yields Gap=transcriptGapNoConvLog with
//     zero events and no error, on every read. The gap is a stable
//     PROPERTY, not an event: the reader is pure and never logs; the
//     "once per session" discipline belongs to the caller's surfacing (one
//     audit line / one banner per session — the cwInteractive
//     "submission verify skipped" precedent: the pure predicate returns
//     state every iteration, the announcement happens once).
//   - NOISE: only conversation lines are read, under two line shapes
//     (LOCA-231): claude-code's — top-level type IS the role (user /
//     assistant / system) — and pi's — type:"message" with the role inside
//     the message object (message.role: user / assistant / system /
//     toolResult; pi records tool results as their own message lines).
//     The CLI's internal bookkeeping (claude's mode, permission-mode,
//     api-request*, attachment, tools-used, last-prompt, ai-title,
//     file-history-*; pi's session, model_change, thinking_level_change)
//     is skipped by a whitelist, so future internal line types can never
//     leak into the transcript.
//   - SCOPE: this file is the reader + model + cursor only. The spawn-time
//     submission verify (actions.go / watchers.go) is untouched; the API
//     routes that expose this are LOCA-131, the UI is LOCA-132.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Event kinds (the plan's normalized model).
const (
	transcriptKindOperator   = "operator"    // operator message (typed prompt, injected message)
	transcriptKindAssistant  = "assistant"   // assistant text
	transcriptKindToolUse    = "tool_use"    // tool call (name + one-line input summary + status)
	transcriptKindToolResult = "tool_result" // the tool's answer
	transcriptKindSystem     = "system"      // system notice (compact boundary, away summary, …)
)

// Tool statuses.
const (
	transcriptStatusRunning = "running"
	transcriptStatusDone    = "done"
	transcriptStatusFailed  = "failed"
)

// Capability-gap reasons — "" means a transcript is available. Both
// non-empty gaps mean "fall back to the pane tail" for the UI; the banner
// wording differs (a declared-but-empty dir is "not started yet", an
// undeclared one is a permanent capability gap).
const (
	transcriptGapNoConvLog = "no-conv-log"   // the adapter declares no conversation-log directory
	transcriptGapNoFiles   = "no-conv-files" // declared, but nothing on disk yet
)

// transcriptEvent is one normalized chat event (the plan's {ts, kind,
// role, text, tool, status}, plus the id/toolUseId links the UI needs).
type transcriptEvent struct {
	ID        string `json:"id"`                  // uuid, ":idx"-suffixed when a line emits several events
	TS        string `json:"ts,omitempty"`        // RFC3339 as the log wrote it; "" when absent/unparseable
	Kind      string `json:"kind"`                // transcriptKind*
	Role      string `json:"role,omitempty"`      // "user" / "assistant"; "" for tool + system events
	Text      string `json:"text,omitempty"`      // the text; for tool_use the one-line input summary
	Tool      string `json:"tool,omitempty"`      // tool name (tool_use, and tool_result via the id → name memory)
	ToolUseID string `json:"toolUseId,omitempty"` // links tool_use ↔ tool_result
	Status    string `json:"status,omitempty"`    // running / done / failed (tool events)
	Sidechain bool   `json:"sidechain,omitempty"` // sub-agent (Task) chatter — flagged, not hidden
}

// transcriptRead is one poll's answer: the new events (file order), the
// cursor to send back next time, the file the cursor refers to, and the
// honest gap reason when there is no structured transcript.
type transcriptRead struct {
	Events []transcriptEvent `json:"events"`
	Cursor int64             `json:"cursor"`
	File   string            `json:"file,omitempty"`
	Gap    string            `json:"gap,omitempty"`
}

// transcriptState is the per-project cursor + the tool-name memory.
type transcriptState struct {
	file  string            // the file the cursor refers to ("" = none yet)
	off   int64             // byte cursor
	tools map[string]string // tool_use id → tool name, across reads
}

// transcriptReader tails conversation logs for the web UI's polling loop.
// Safe for concurrent use (the mux handler and any other caller share it).
type transcriptReader struct {
	mu    sync.Mutex
	state map[string]*transcriptState // keyed by project path
}

func newTranscriptReader() *transcriptReader {
	return &transcriptReader{state: map[string]*transcriptState{}}
}

// Read returns the events appended since the last read for proj, the new
// cursor, and the gap reason when the transcript is not available. It never
// fails: a missing directory, an unreadable file or a corrupt line yields an
// honest empty result, never a panic and never fake events.
func (r *transcriptReader) Read(a *agentAdapter, proj string) transcriptRead {
	r.mu.Lock()
	defer r.mu.Unlock()

	st, ok := r.state[proj]
	if !ok {
		st = &transcriptState{tools: map[string]string{}}
		r.state[proj] = st
	}

	// Capability gap: the adapter declares no conversation log ("" means
	// none — agents.go). No events, no error, every read (see the design
	// notes: the caller surfaces it once per session).
	if a == nil || a.ConvLogDir == "" {
		return transcriptRead{Gap: transcriptGapNoConvLog}
	}

	dir := agentConvDir(a, strings.ReplaceAll(proj, "/", "-"))
	fs := convFilesByMtime(dir) // ascending by mtime — the live file is the newest
	if len(fs) == 0 {
		// Declared but nothing on disk (yet): not a capability gap, just no
		// transcript. The cursor is meaningless without a file.
		st.file, st.off = "", 0
		return transcriptRead{Gap: transcriptGapNoFiles}
	}
	path := fs[len(fs)-1].path

	// Rotation / truncation: a different live file, or a cursor past EOF
	// (the same name was rewritten shorter), restarts at 0 — the new file is
	// a fresh transcript.
	if st.file != path {
		st.file, st.off = path, 0
		st.tools = map[string]string{}
	} else if fi, err := os.Stat(path); err == nil && st.off > fi.Size() {
		st.off = 0
		st.tools = map[string]string{}
	}

	lines, consumed, ok := r.tailLines(path, st.off)
	if !ok {
		// The file vanished or became unreadable between listing and open:
		// an empty result with the cursor untouched, not a gap, not an error.
		return transcriptRead{Cursor: st.off, File: path}
	}
	st.off = consumed

	evs := transcriptBuildEvents(lines, st.tools)
	return transcriptRead{Events: evs, Cursor: consumed, File: path}
}

// tailLines reads the complete lines from off to EOF. A partial last line
// (no trailing newline — the agent is mid-write) is NOT consumed: consumed
// stops before it, so the next read re-reads it once it completes. Junk
// lines (complete but unparseable) and blank lines ARE consumed — they can
// never parse, and re-skipping them on every poll would grow the work.
func (r *transcriptReader) tailLines(path string, off int64) ([]convLine, int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, off, false
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, off, false
	}
	br := bufio.NewReaderSize(f, 1<<20)
	var lines []convLine
	consumed := off
	for {
		line, err := br.ReadBytes('\n')
		if len(line) == 0 {
			if err != nil {
				break // EOF or I/O error — nothing more in this poll
			}
			continue
		}
		if err != nil {
			break // partial last line: leave it for the next read (never fatal)
		}
		consumed += int64(len(line))
		if cl, ok := parseConvLine(line); ok {
			lines = append(lines, cl)
		}
	}
	return lines, consumed, true
}

// convLine is one parsed conversation line — the reader's intermediate
// shape between the JSONL and the event model.
type convLine struct {
	Type      string
	UUID      string
	TS        string // kept raw when RFC3339-parseable, else ""
	Sidechain bool
	Subtype   string          // system lines (compact_boundary, turn_duration, …)
	Content   string          // system lines carry their text in "content"
	Message   json.RawMessage // user/assistant lines: message.content (string or array)
}

// parseConvLine decodes one JSONL line. Only conversation lines are kept —
// the CLI's internal bookkeeping is noise for the transcript (the whitelist
// also shields against future line types). Two line shapes pass (LOCA-231):
//
//		claude-code  the top-level type IS the role — user / assistant / system —
//		             and the line carries uuid (the event id), isSidechain and,
//	            for system lines, subtype + top-level content.
//		pi           type:"message" with the role INSIDE the message object
//	            (message.role: user / assistant / system / toolResult — pi
//	            records every tool result as its own message line) and the
//	            event id in the top-level id field. The bookkeeping types
//	            (session / model_change / thinking_level_change) and any
//	            unknown role stay dropped.
func parseConvLine(line []byte) (convLine, bool) {
	var o struct {
		Type      string          `json:"type"`
		UUID      string          `json:"uuid"`
		ID        string          `json:"id"`
		Timestamp string          `json:"timestamp"`
		Sidechain bool            `json:"isSidechain"`
		Subtype   string          `json:"subtype"`
		Content   string          `json:"content"`
		Message   json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &o); err != nil {
		return convLine{}, false
	}
	role, uuid := o.Type, o.UUID
	if o.Type == "message" {
		// pi shape: the role lives inside the message object; the event id
		// is the top-level id (pi conversation lines carry no uuid field).
		var m struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(o.Message, &m); err != nil {
			return convLine{}, false
		}
		switch m.Role {
		case "user", "assistant", "system", "toolResult":
			role, uuid = m.Role, o.ID
		default:
			return convLine{}, false // unknown role — the whitelist stays honest
		}
	} else {
		switch o.Type {
		case "user", "assistant", "system":
		default:
			return convLine{}, false
		}
	}
	ts := ""
	if o.Timestamp != "" {
		if _, err := time.Parse(time.RFC3339, o.Timestamp); err == nil {
			ts = o.Timestamp
		}
	}
	return convLine{
		Type:      role,
		UUID:      uuid,
		TS:        ts,
		Sidechain: o.Sidechain,
		Subtype:   o.Subtype,
		Content:   o.Content,
		Message:   o.Message,
	}, true
}

// convEnvelope decodes one JSONL conversation line into the format-neutral
// envelope the conversation surfaces share (LOCA-230):
//
//	claude-code  the top-level type IS the role — user / assistant / system —
//	             and the message object carries the content.
//	pi           type:"message" with the role INSIDE the message object
//	             (message.role); the message object carries the content.
//
// Returns the role, the raw top-level type (the caller's content rule is
// shape-specific — see convUserEvidence), the raw message object and the raw
// timestamp. ok=false for bookkeeping lines (pi's session / model_change /
// thinking_level_change and anything outside the two conversation shapes)
// and undecodable lines — the whitelist stays honest, so an unknown future
// type never passes. LOCA-231's transcript-reader fix builds on this decode.
func convEnvelope(line []byte) (role, top string, msg json.RawMessage, ts string, ok bool) {
	var o struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Message   json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &o); err != nil {
		return "", "", nil, "", false
	}
	switch o.Type {
	case "user", "assistant", "system":
		// claude-code shape: the type is the role; the message carries content.
		return o.Type, o.Type, o.Message, o.Timestamp, true
	case "message":
		// pi shape: the role lives inside the message object.
		var m struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(o.Message, &m); err != nil {
			return "", "", nil, "", false
		}
		switch m.Role {
		case "user", "assistant", "system":
			return m.Role, "message", o.Message, o.Timestamp, true
		}
	}
	return "", "", nil, "", false
}

// convUserEvidence extracts the typed user text and the raw timestamp from one
// conversation JSONL line — the spawn-verify channel's format-aware matcher
// (LOCA-230). It accepts the two line shapes the framework's adapters write:
//
//	claude-code  {"type":"user","message":{"content":"<string>"}}
//	pi           {"type":"message","message":{"role":"user","content":"…"|[text items]}}
//
// The per-shape content rule follows what each agent actually writes: a
// claude user turn carries its typed prompt as a BARE STRING — its array
// content is tool results, never the typed prompt, and stays rejected — while
// pi records the turn under type:"message" with the role inside the message
// object and its text as an array of text items (a bare string is accepted
// there too; text items concatenate as written). Bookkeeping lines,
// assistant/system lines and every non-user shape carry no evidence. ts is
// the raw timestamp, "" when the line has none (the match itself is then the
// proof — the callers' contract).
func convUserEvidence(line []byte) (text, ts string, ok bool) {
	role, top, msg, ts, ok := convEnvelope(line)
	if !ok || role != "user" {
		return "", "", false
	}
	var c struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msg, &c); err != nil || len(c.Content) == 0 {
		return "", "", false
	}
	c0 := strings.TrimSpace(string(c.Content))
	if c0 == "" {
		return "", "", false
	}
	if top == "user" {
		// claude-code shape: the typed prompt is a bare string; array content
		// is tool results — never the typed prompt (behavior unchanged).
		var s string
		if err := json.Unmarshal(c.Content, &s); err != nil || strings.TrimSpace(s) == "" {
			return "", "", false
		}
		return s, ts, true
	}
	// pi shape: a bare string, or an array of text items (other block types
	// carry no typed text — e.g. pi's assistant "thinking" items; a user turn
	// records its prompt as text items).
	if c0[0] == '"' {
		var s string
		if err := json.Unmarshal(c.Content, &s); err != nil || strings.TrimSpace(s) == "" {
			return "", "", false
		}
		return s, ts, true
	}
	var items []map[string]any
	if err := json.Unmarshal(c.Content, &items); err != nil {
		return "", "", false
	}
	var b strings.Builder
	for _, it := range items {
		if t, _ := it["type"].(string); t != "text" {
			continue
		}
		if s, _ := it["text"].(string); s != "" {
			b.WriteString(s)
		}
	}
	text = b.String()
	if strings.TrimSpace(text) == "" {
		return "", "", false
	}
	return text, ts, true
}

// transcriptBuildEvents turns the parsed lines into the ordered event list.
// tools is the reader's persistent id → name memory (updated in place, so a
// tool_result arriving in a LATER read still resolves its tool name).
func transcriptBuildEvents(lines []convLine, tools map[string]string) []transcriptEvent {
	// Pass A: which tool_use ids got a result in this window, and the
	// id → name memory for every tool_use seen.
	results := map[string]bool{} // tool_use id → is_error
	for _, l := range lines {
		switch l.Type {
		case "user":
			// claude-code: tool results arrive as blocks inside user lines.
			for _, item := range decodeContentItems(l.Message) {
				if t, _ := item["type"].(string); t != "tool_result" {
					continue
				}
				id, _ := item["tool_use_id"].(string)
				isErr, _ := item["is_error"].(bool)
				if id != "" {
					results[id] = isErr
				}
			}
		case "toolResult":
			// pi: each result is its own message line — the link is
			// toolCallId, the verdict isError (pi's own field names).
			var m struct {
				ToolCallID string `json:"toolCallId"`
				IsError    bool   `json:"isError"`
			}
			if err := json.Unmarshal(l.Message, &m); err == nil && m.ToolCallID != "" {
				results[m.ToolCallID] = m.IsError
			}
		}
	}
	for _, l := range lines {
		if l.Type != "assistant" {
			continue
		}
		for _, item := range decodeContentItems(l.Message) {
			if t, _ := item["type"].(string); t != "tool_use" && t != "toolCall" {
				continue
			}
			id, _ := item["id"].(string)
			name, _ := item["name"].(string)
			if id != "" && name != "" {
				tools[id] = name
			}
		}
	}

	// Pass B: build the events in file order.
	var evs []transcriptEvent
	for _, l := range lines {
		switch l.Type {
		case "user":
			evs = append(evs, transcriptUserEvents(l, tools)...)
		case "assistant":
			evs = append(evs, transcriptAssistantEvents(l, results)...)
		case "toolResult":
			// pi: a standalone result line (see transcriptToolResultLine).
			evs = append(evs, transcriptToolResultLine(l, tools)...)
		case "system":
			text := l.Content
			if text == "" {
				text = l.Subtype
			}
			if text == "" {
				continue
			}
			evs = append(evs, transcriptEvent{
				ID: l.UUID, TS: l.TS, Kind: transcriptKindSystem,
				Text: text, Sidechain: l.Sidechain,
			})
		}
	}
	return evs
}

// decodeContentItems returns the content blocks of a message line: the
// content is either a bare string (the operator's typed prompt) or an array
// of blocks. String content comes back as one synthetic text block so the
// callers stay uniform; arrays decode per block (non-object blocks drop).
func decodeContentItems(msg json.RawMessage) []map[string]any {
	if len(msg) == 0 {
		return nil
	}
	// message.content may itself be a string or an array.
	var probe struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msg, &probe); err != nil || len(probe.Content) == 0 {
		return nil
	}
	c := strings.TrimSpace(string(probe.Content))
	if c == "" {
		return nil
	}
	if c[0] == '"' {
		var s string
		if err := json.Unmarshal(probe.Content, &s); err != nil {
			return nil
		}
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": s}}
	}
	if c[0] != '[' {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal(probe.Content, &items); err != nil {
		return nil
	}
	return items
}

// pendingEvent carries a built event plus its content-block index, so the
// line's id-suffix decision ("does this line emit more than one event?") can
// be made after the whole line is known.
type pendingEvent struct {
	ev  transcriptEvent
	idx int
}

// transcriptUserEvents maps a user line: typed text → operator messages;
// tool_result blocks → tool_result events (name resolved from the memory).
func transcriptUserEvents(l convLine, tools map[string]string) []transcriptEvent {
	items := decodeContentItems(l.Message)
	var ps []pendingEvent
	for i, item := range items {
		t, _ := item["type"].(string)
		switch t {
		case "text":
			s, _ := item["text"].(string)
			if strings.TrimSpace(s) == "" {
				continue
			}
			ps = append(ps, pendingEvent{transcriptEvent{
				ID: l.UUID, TS: l.TS, Kind: transcriptKindOperator,
				Role: "user", Text: s, Sidechain: l.Sidechain,
			}, i})
		case "tool_result":
			id, _ := item["tool_use_id"].(string)
			isErr, _ := item["is_error"].(bool)
			status := transcriptStatusDone
			if isErr {
				status = transcriptStatusFailed
			}
			name := tools[id] // "" when the tool_use predates the cursor — honest
			ps = append(ps, pendingEvent{transcriptEvent{
				ID: l.UUID, TS: l.TS, Kind: transcriptKindToolResult,
				Text: transcriptResultText(item["content"]), Tool: name,
				ToolUseID: id, Status: status, Sidechain: l.Sidechain,
			}, i})
		}
		// image / other blocks: not conversation text — skipped.
	}
	return finalizeEventIDs(l.UUID, ps)
}

// transcriptAssistantEvents maps an assistant line: text blocks → assistant
// events, tool_use blocks → tool_use events (status resolved against this
// window's results), thinking blocks → skipped (internal reasoning, not
// conversation — the plan's kinds do not include it).
func transcriptAssistantEvents(l convLine, results map[string]bool) []transcriptEvent {
	items := decodeContentItems(l.Message)
	var ps []pendingEvent
	for i, item := range items {
		t, _ := item["type"].(string)
		switch t {
		case "text":
			s, _ := item["text"].(string)
			if s == "" {
				continue
			}
			ps = append(ps, pendingEvent{transcriptEvent{
				ID: l.UUID, TS: l.TS, Kind: transcriptKindAssistant,
				Role: "assistant", Text: s, Sidechain: l.Sidechain,
			}, i})
		case "tool_use", "toolCall":
			// claude-code's tool_use and pi's toolCall are the same event
			// (id + name); only the input key differs — claude writes
			// "input", pi writes "arguments".
			id, _ := item["id"].(string)
			name, _ := item["name"].(string)
			status := transcriptStatusRunning
			if isErr, ok := results[id]; ok {
				status = transcriptStatusDone
				if isErr {
					status = transcriptStatusFailed
				}
			}
			input := item["input"]
			if input == nil {
				input = item["arguments"]
			}
			summary := transcriptToolSummary(name, input)
			ps = append(ps, pendingEvent{transcriptEvent{
				ID: l.UUID, TS: l.TS, Kind: transcriptKindToolUse,
				Text: summary, Tool: name, ToolUseID: id, Status: status,
				Sidechain: l.Sidechain,
			}, i})
		}
		// "thinking": skipped (see above).
	}
	return finalizeEventIDs(l.UUID, ps)
}

// transcriptToolResultLine maps pi's standalone toolResult message line to
// the tool_result event (LOCA-231): the link is message.toolCallId (the
// toolCall block's id), the verdict message.isError, and the text is the
// same content list claude-code's tool_result carries — a bare string or
// text blocks, which transcriptResultText flattens and caps alike. The tool
// name resolves from the id → name memory like claude's; pi kindly repeats
// it on the line (toolName), which covers a toolCall that predates the
// cursor. One event per line — the bare id, no suffix.
func transcriptToolResultLine(l convLine, tools map[string]string) []transcriptEvent {
	var m struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		IsError    bool            `json:"isError"`
		Content    json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(l.Message, &m); err != nil {
		return nil
	}
	var cv any
	if len(m.Content) > 0 {
		if err := json.Unmarshal(m.Content, &cv); err != nil {
			cv = nil
		}
	}
	status := transcriptStatusDone
	if m.IsError {
		status = transcriptStatusFailed
	}
	name := tools[m.ToolCallID]
	if name == "" {
		name = m.ToolName
	}
	return []transcriptEvent{{
		ID: l.UUID, TS: l.TS, Kind: transcriptKindToolResult,
		Text: transcriptResultText(cv), Tool: name,
		ToolUseID: m.ToolCallID, Status: status,
	}}
}

// finalizeEventIDs gives every event of a line that emits MORE THAN ONE a
// ":<content-block-index>" suffix, and leaves single-event lines on the bare
// uuid — stable across reads, unique per event, so the UI can dedupe and
// update in place. A line without a uuid (never seen in conversation types,
// defended anyway) keeps an empty id rather than inventing a collision.
func finalizeEventIDs(uuid string, ps []pendingEvent) []transcriptEvent {
	evs := make([]transcriptEvent, 0, len(ps))
	for _, p := range ps {
		ev := p.ev
		if len(ps) > 1 && uuid != "" {
			ev.ID = fmt.Sprintf("%s:%d", uuid, p.idx)
		}
		evs = append(evs, ev)
	}
	return evs
}

// transcriptResultText flattens a tool_result's content (a bare string, or
// a list of text blocks) to one text value, capped so a giant file-read
// result cannot blow up the poll batch. The cap is marked, never silent.
func transcriptResultText(v any) string {
	var s string
	switch c := v.(type) {
	case string:
		s = c
	case []any:
		var parts []string
		for _, it := range c {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := m["type"].(string); t == "text" {
				if ts, _ := m["text"].(string); ts != "" {
					parts = append(parts, ts)
				}
			}
		}
		s = strings.Join(parts, "\n")
	}
	if s == "" {
		return ""
	}
	const cap = 4000
	if r := []rune(s); len(r) > cap {
		return string(r[:cap]) + "… [truncated]"
	}
	return s
}

// transcriptToolSummary is the tool_use event's one-line input summary —
// the UI chip's label. Per-tool keys where the agent's schemas are known
// (Bash command, file tools' file_path, search tools' pattern, Task's
// description; pi's lowercase bash command and read/edit/write path —
// LOCA-238, confirmed against the real tool definitions in
// ~/.pi/agent/sessions/); anything else falls back to the compact JSON of
// the input, so an unknown tool still shows something honest. Capped to
// one line.
func transcriptToolSummary(name string, input any) string {
	m, _ := input.(map[string]any)
	str := func(key string) string {
		if m == nil {
			return ""
		}
		s, _ := m[key].(string)
		return s
	}
	var s string
	switch name {
	case "Bash":
		s = firstLine(str("command"))
	case "Read", "Write", "Edit", "MultiEdit", "NotebookEdit":
		s = str("file_path")
	case "Glob", "Grep":
		s = str("pattern")
	case "Task", "Agent":
		s = str("description")
	case "WebFetch":
		s = str("url")
	case "WebSearch":
		s = str("query")
	case "TodoWrite":
		if m != nil {
			if todos, ok := m["todos"].([]any); ok {
				return fmt.Sprintf("%d todos", len(todos))
			}
		}
	// pi's tools (LOCA-238): lowercase names, pi's own argument keys —
	// bash takes command, read/edit/write take path.
	case "bash":
		s = firstLine(str("command"))
	case "read", "write", "edit":
		s = str("path")
	}
	if s == "" && m != nil {
		// Unknown tool (or a known one without its key): the compact JSON,
		// one line, capped — honest about what was asked.
		if b, err := json.Marshal(m); err == nil {
			s = string(b)
		}
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	const capRunes = 160
	if r := []rune(s); len(r) > capRunes {
		return string(r[:capRunes]) + "…"
	}
	return s
}

// firstLine keeps a multi-line command (or any multi-line value) to its
// first line — the chip label must stay one line.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimRight(s, " \t")
}
