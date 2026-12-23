package main

// Go unit tests for the transcript reader (LOCA-130, plan
// docs/PLAN-session-chat-ui.md §2.1): the conversation-log JSONL → normalized
// event model, the per-project byte cursor (incremental tail, partial last
// line, rotation/truncation) and the honest capability gap for adapters that
// declare no conversation log. The reader is pure — no daemon, no network —
// so the fixtures here are written straight into a throwaway HOME.
// Run with `go test -run Transcript` (smoke.sh runs the whole package).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- fixture helpers --------------------------------------------------------

// fixtureHome builds a throwaway HOME with a claude-code-shaped conv dir and
// returns (home, adapter). The adapter declares the shipped conv-log template;
// projEsc follows the repo convention (actions.go: "/" → "-").
func fixtureHome(t *testing.T, proj string) (string, *agentAdapter) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	esc := strings.ReplaceAll(proj, "/", "-")
	dir := filepath.Join(home, ".claude", "projects", esc)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &agentAdapter{
		ID:         "claude-code",
		ConvLogDir: "{{HOME}}/.claude/projects/{{PROJECT_ESC}}",
	}
	return home, a
}

func writeConv(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func appendConv(t *testing.T, p, body string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

// convDirOf resolves the fixture conv dir for proj under the test HOME.
func convDirOf(t *testing.T, a *agentAdapter, proj string) string {
	t.Helper()
	return agentConvDir(a, strings.ReplaceAll(proj, "/", "-"))
}

const (
	jlUserText = `{"type":"user","uuid":"%s","timestamp":"%s","isSidechain":false,"message":{"role":"user","content":%s}}` + "\n"
	jlAsst     = `{"type":"assistant","uuid":"%s","timestamp":"%s","isSidechain":false,"message":{"role":"assistant","content":%s}}` + "\n"
	jlSystem   = `{"type":"system","uuid":"%s","timestamp":"%s","isSidechain":false,"subtype":"compact_boundary","content":%q}` + "\n"
	jlNoise    = `{"type":"%s","sessionId":"s","note":"internal bookkeeping"}` + "\n"
)

// happyBody is one conversation file exercising every event kind plus the
// CLI-internal noise lines that must never become events.
func happyBody() string {
	var b strings.Builder
	fmt.Fprintf(&b, jlNoise, "mode")
	fmt.Fprintf(&b, jlNoise, "permission-mode")
	fmt.Fprintf(&b, jlNoise, "api-request-route")
	fmt.Fprintf(&b, jlNoise, "file-history-snapshot")
	fmt.Fprintf(&b, jlNoise, "last-prompt")
	fmt.Fprintf(&b, jlNoise, "ai-title")
	fmt.Fprintf(&b, jlNoise, "tools-used")
	fmt.Fprintf(&b, jlNoise, "attachment")
	// operator prompt (string content)
	fmt.Fprintf(&b, jlUserText, "u1", "2026-12-18T01:00:00.000Z", `"fix the failing smoke check"`)
	// assistant text + a tool_use whose result arrives later in the file
	fmt.Fprintf(&b, jlAsst, "a1", "2026-12-18T01:00:05.000Z",
		`[{"type":"thinking","thinking":"internal reasoning, not conversation"},{"type":"text","text":"Looking at the suite."},{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"bash tests/smoke.sh\n--gate","description":"run the gate"}}]`)
	// the tool result for tu1 (done)
	fmt.Fprintf(&b, jlUserText, "u2", "2026-12-18T01:00:09.000Z",
		`[{"type":"tool_result","tool_use_id":"tu1","content":"439 passed"}]`)
	// a tool_use with NO result yet (running) and a failing one
	fmt.Fprintf(&b, jlAsst, "a2", "2026-12-18T01:00:10.000Z",
		`[{"type":"tool_use","id":"tu2","name":"Read","input":{"file_path":"/home/i/work/agenty/HANDOFF.md"}},{"type":"tool_use","id":"tu3","name":"Bash","input":{"command":"exit 1"}}]`)
	fmt.Fprintf(&b, jlUserText, "u3", "2026-12-18T01:00:11.000Z",
		`[{"type":"tool_result","tool_use_id":"tu3","content":"boom","is_error":true}]`)
	// a sidechain assistant turn (sub-agent chatter) — flagged, not hidden
	fmt.Fprintf(&b, `{"type":"assistant","uuid":"a3","timestamp":"2026-12-18T01:00:12.000Z","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"sub-agent note"}]}}`+"\n")
	// a system notice
	fmt.Fprintf(&b, jlSystem, "s1", "2026-12-18T01:00:13.000Z", "Conversation compacted")
	return b.String()
}

// --- happy path --------------------------------------------------------------

func TestTranscriptReaderHappyPath(t *testing.T) {
	proj := "/tmp/proj-x"
	home, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)
	path := writeConv(t, dir, "sess-a.jsonl", happyBody())

	r := newTranscriptReader()
	got := r.Read(a, proj)

	if got.Gap != "" {
		t.Errorf("gap must be empty for a declared adapter with files: %q", got.Gap)
	}
	if got.File != path {
		t.Errorf("file: got %q, want %q", got.File, path)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cursor != st.Size() {
		t.Errorf("cursor: got %d, want file size %d", got.Cursor, st.Size())
	}

	// The ordered event list: noise lines dropped, every kind present, with
	// role / text / tool / status / timestamp as the plan's model says. A line
	// that emits several events gets per-block IDs (uuid:idx); a single-event
	// line keeps the bare uuid. tool_use carries its one-line input summary
	// in Text (the model has no separate summary field); tool_result carries
	// the tool NAME resolved from the matching tool_use, in this file or an
	// earlier read.
	type want struct {
		id, kind, role, text, tool, toolUseID, status, ts string
		side                                              bool
	}
	wants := []want{
		{"u1", "operator", "user", "fix the failing smoke check", "", "", "", "2026-12-18T01:00:00.000Z", false},
		{"a1:1", "assistant", "assistant", "Looking at the suite.", "", "", "", "2026-12-18T01:00:05.000Z", false},
		{"a1:2", "tool_use", "", "bash tests/smoke.sh", "Bash", "tu1", "done", "2026-12-18T01:00:05.000Z", false},
		{"u2", "tool_result", "", "439 passed", "Bash", "tu1", "done", "2026-12-18T01:00:09.000Z", false},
		{"a2:0", "tool_use", "", "/home/i/work/agenty/HANDOFF.md", "Read", "tu2", "running", "2026-12-18T01:00:10.000Z", false},
		{"a2:1", "tool_use", "", "exit 1", "Bash", "tu3", "failed", "2026-12-18T01:00:10.000Z", false},
		{"u3", "tool_result", "", "boom", "Bash", "tu3", "failed", "2026-12-18T01:00:11.000Z", false},
		{"a3", "assistant", "assistant", "sub-agent note", "", "", "", "2026-12-18T01:00:12.000Z", true},
		{"s1", "system", "", "Conversation compacted", "", "", "", "2026-12-18T01:00:13.000Z", false},
	}
	if len(got.Events) != len(wants) {
		t.Fatalf("event count: got %d, want %d (events: %+v)", len(got.Events), len(wants), got.Events)
	}
	for i, w := range wants {
		e := got.Events[i]
		if e.ID != w.id || e.Kind != w.kind || e.Role != w.role || e.Text != w.text ||
			e.Tool != w.tool || e.ToolUseID != w.toolUseID || e.Status != w.status ||
			e.TS != w.ts || e.Sidechain != w.side {
			t.Errorf("event %d: got %+v, want id=%s kind=%s role=%s text=%q tool=%s useID=%s status=%s ts=%s side=%v",
				i, e, w.id, w.kind, w.role, w.text, w.tool, w.toolUseID, w.status, w.ts, w.side)
		}
	}
	_ = home
}

// --- cursor: incremental tail ------------------------------------------------

func TestTranscriptReaderCursorIncremental(t *testing.T) {
	proj := "/tmp/proj-y"
	_, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)
	path := writeConv(t, dir, "sess-a.jsonl", happyBody())

	r := newTranscriptReader()
	first := r.Read(a, proj)
	if len(first.Events) == 0 {
		t.Fatal("first read returned no events")
	}
	n1 := len(first.Events)

	// append two new lines: an operator turn and an assistant reply
	appendConv(t, path, fmt.Sprintf(jlUserText, "u9", "2026-12-18T02:00:00.000Z", `"and now?"`))
	appendConv(t, path, fmt.Sprintf(jlAsst, "a9", "2026-12-18T02:00:01.000Z", `[{"type":"text","text":"Now."}]`))

	second := r.Read(a, proj)
	if len(second.Events) != 2 {
		t.Fatalf("second read: got %d events, want exactly the 2 appended (no duplicates)", len(second.Events))
	}
	if second.Events[0].ID != "u9" || second.Events[0].Kind != "operator" {
		t.Errorf("second read event 0: %+v", second.Events[0])
	}
	if second.Events[1].ID != "a9" || second.Events[1].Text != "Now." {
		t.Errorf("second read event 1: %+v", second.Events[1])
	}
	st, _ := os.Stat(path)
	if second.Cursor != st.Size() {
		t.Errorf("cursor after append: got %d, want %d", second.Cursor, st.Size())
	}
	if n1 != len(first.Events) {
		t.Fatal("unreachable")
	}
	// A third read with nothing appended returns nothing (the common poll).
	third := r.Read(a, proj)
	if len(third.Events) != 0 {
		t.Errorf("idle poll returned %d events, want 0", len(third.Events))
	}
	if third.Cursor != second.Cursor {
		t.Errorf("idle poll moved the cursor: %d → %d", second.Cursor, third.Cursor)
	}
}

// --- partial last line -------------------------------------------------------

func TestTranscriptReaderPartialLineSkipped(t *testing.T) {
	proj := "/tmp/proj-z"
	_, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)
	path := writeConv(t, dir, "sess-a.jsonl", happyBody())

	// A line that is only half written (no trailing newline, truncated JSON).
	partial := `{"type":"user","uuid":"uP","timestamp":"2026-12-18T03:00:00.000Z","message":{"role":"user","content":"half w`
	appendConv(t, path, partial)

	r := newTranscriptReader()
	got := r.Read(a, proj)
	// The complete file's events are all there; the partial line is skipped,
	// never fatal, and the cursor stops before it so the next read re-reads it.
	if len(got.Events) != 9 {
		t.Fatalf("read with partial tail: got %d events, want the 9 complete ones", len(got.Events))
	}
	st, _ := os.Stat(path)
	wantCursor := st.Size() - int64(len(partial))
	if got.Cursor != wantCursor {
		t.Errorf("cursor: got %d, want %d (before the partial line)", got.Cursor, wantCursor)
	}

	// The writer finishes the line; the next read picks it up exactly once.
	// (The partial ends INSIDE the content string, so the two halves
	// concatenate into valid JSON: "half w + ritten"}} closes the content
	// string, the message object and the root object.)
	appendConv(t, path, "ritten\"}}\n")
	got2 := r.Read(a, proj)
	if len(got2.Events) != 1 || got2.Events[0].ID != "uP" {
		t.Fatalf("completed partial line: got %+v, want exactly one uP event", got2.Events)
	}
	st2, _ := os.Stat(path)
	if got2.Cursor != st2.Size() {
		t.Errorf("cursor after completion: got %d, want %d", got2.Cursor, st2.Size())
	}
}

// --- rotation / truncation ----------------------------------------------------

func TestTranscriptReaderRotatedFile(t *testing.T) {
	proj := "/tmp/proj-r"
	_, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)

	bodyA := fmt.Sprintf(jlUserText, "uA", "2026-12-18T01:00:00.000Z", `"session one"`)
	pathA := writeConv(t, dir, "sess-old.jsonl", bodyA)
	// The old session's file is two hours old — as in reality, the live file
	// is the one being appended to, and mtimes differ by more than a second.
	older := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(pathA, older, older); err != nil {
		t.Fatal(err)
	}
	r := newTranscriptReader()
	got := r.Read(a, proj)
	if len(got.Events) != 1 || got.File != pathA {
		t.Fatalf("first read: %+v", got)
	}

	// A rotated-in file: a NEW session file with a strictly newer mtime.
	bodyB := fmt.Sprintf(jlUserText, "uB", "2026-12-18T02:00:00.000Z", `"session two"`)
	pathB := writeConv(t, dir, "sess-new.jsonl", bodyB)
	newer := time.Now().Add(time.Hour)
	if err := os.Chtimes(pathB, newer, newer); err != nil {
		t.Fatal(err)
	}

	got2 := r.Read(a, proj)
	if got2.File != pathB {
		t.Errorf("live file after rotation: got %q, want %q", got2.File, pathB)
	}
	if len(got2.Events) != 1 || got2.Events[0].ID != "uB" {
		t.Errorf("rotated read: got %+v, want only the new file's event", got2.Events)
	}
	if got2.Cursor != int64(len(bodyB)) {
		t.Errorf("cursor for the new file: got %d, want its full length %d (restarted at 0)", got2.Cursor, len(bodyB))
	}

	// Same-name truncation (the file was replaced in place, now SHORTER —
	// "rew" is shorter than "session two", so the new size is below the
	// cursor): the cursor is past EOF, so the read restarts from 0 — never a
	// crash, never a silent gap.
	writeConv(t, dir, "sess-new.jsonl", fmt.Sprintf(jlUserText, "uC", "2026-12-18T03:00:00.000Z", `"rew"`))
	got3 := r.Read(a, proj)
	if len(got3.Events) != 1 || got3.Events[0].ID != "uC" || got3.Events[0].Text != "rew" {
		t.Errorf("truncated file read: got %+v, want the rewritten file from 0", got3.Events)
	}
}

// --- capability gaps ----------------------------------------------------------

func TestTranscriptReaderGapNoConvLogDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// opencode-shaped: history lives in SQLite, the adapter declares none.
	a := &agentAdapter{ID: "opencode"}
	r := newTranscriptReader()

	// The gap is a stable PROPERTY of every read — the UI needs it on every
	// poll to render the fallback — with zero events and zero errors. The
	// "once per session" discipline belongs to the caller's surfacing (audit
	// line / banner), which LOCA-131 owns; the reader itself never logs and
	// never fakes events.
	for i := 0; i < 3; i++ {
		got := r.Read(a, "/tmp/proj-g")
		if got.Gap != transcriptGapNoConvLog {
			t.Errorf("read %d: gap = %q, want %q", i, got.Gap, transcriptGapNoConvLog)
		}
		if len(got.Events) != 0 {
			t.Errorf("read %d: %d events for an adapter with no conv log — must be zero", i, len(got.Events))
		}
	}
}

func TestTranscriptReaderMissingDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &agentAdapter{ID: "claude-code", ConvLogDir: "{{HOME}}/.claude/projects/{{PROJECT_ESC}}"}
	r := newTranscriptReader()

	got := r.Read(a, "/tmp/proj-m") // the dir does not exist
	if got.Gap != transcriptGapNoFiles {
		t.Errorf("gap = %q, want %q (declared adapter, nothing on disk yet)", got.Gap, transcriptGapNoFiles)
	}
	if len(got.Events) != 0 || got.Cursor != 0 {
		t.Errorf("missing dir read: %+v, want zero events and a zero cursor", got)
	}
}

// --- tool names resolve across reads -------------------------------------------

func TestTranscriptReaderToolNameAcrossReads(t *testing.T) {
	proj := "/tmp/proj-t"
	_, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)
	path := writeConv(t, dir, "sess-a.jsonl",
		fmt.Sprintf(jlAsst, "a1", "2026-12-18T01:00:00.000Z",
			`[{"type":"tool_use","id":"tuX","name":"Grep","input":{"pattern":"TODO"}}]`))

	r := newTranscriptReader()
	first := r.Read(a, proj)
	if len(first.Events) != 1 || first.Events[0].Kind != "tool_use" || first.Events[0].Status != "running" {
		t.Fatalf("first read: %+v", first.Events)
	}

	// The result lands in a LATER read — the tool_result event must still
	// carry the tool name (the reader remembers id → name across reads).
	appendConv(t, path, fmt.Sprintf(jlUserText, "u1", "2026-12-18T01:00:05.000Z",
		`[{"type":"tool_result","tool_use_id":"tuX","content":"3 matches"}]`))
	second := r.Read(a, proj)
	if len(second.Events) != 1 {
		t.Fatalf("second read: %+v", second.Events)
	}
	e := second.Events[0]
	if e.Kind != "tool_result" || e.Tool != "Grep" || e.Status != "done" || e.ToolUseID != "tuX" {
		t.Errorf("tool_result across reads: %+v", e)
	}
}

// --- junk lines and one-line summaries -------------------------------------------

func TestTranscriptReaderJunkLineConsumed(t *testing.T) {
	proj := "/tmp/proj-j"
	_, a := fixtureHome(t, proj)
	dir := convDirOf(t, a, proj)
	body := happyBody() + "{not json at all\n\n" + fmt.Sprintf(jlUserText, "uJ", "2026-12-18T04:00:00.000Z", `"after junk"`)
	path := writeConv(t, dir, "sess-a.jsonl", body)

	r := newTranscriptReader()
	got := r.Read(a, proj)
	// junk + blank lines produce no events but ARE consumed (the cursor moves
	// past them — otherwise every poll would re-skip them forever).
	if len(got.Events) != 10 {
		t.Errorf("events: got %d, want 10 (9 happy + 1 after junk)", len(got.Events))
	}
	st, _ := os.Stat(path)
	if got.Cursor != st.Size() {
		t.Errorf("cursor: got %d, want %d (junk consumed)", got.Cursor, st.Size())
	}
}

func TestTranscriptToolSummary(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"Bash", `{"command":"ls -la\nsecond line","description":"list"}`, "ls -la"},
		{"Read", `{"file_path":"/home/i/work/agenty/HANDOFF.md"}`, "/home/i/work/agenty/HANDOFF.md"},
		{"Grep", `{"pattern":"TODO","path":"go/"}`, "TODO"},
		{"Task", `{"description":"audit the reader","prompt":"..."}`, "audit the reader"},
		{"WebFetch", `{"url":"https://example.com/x"}`, "https://example.com/x"},
		{"TodoWrite", `{"todos":[{"a":1},{"b":2}]}`, "2 todos"},
		{"Mystery", `{"alpha":"beta","gamma":3}`, `{"alpha":"beta","gamma":3}`},
	}
	for _, c := range cases {
		var v any
		if err := json.Unmarshal([]byte(c.input), &v); err != nil {
			t.Fatal(err)
		}
		got := transcriptToolSummary(c.name, v)
		if got != c.want {
			t.Errorf("summary(%s, %s): got %q, want %q", c.name, c.input, got, c.want)
		}
	}
	// long inputs are capped to one line
	long := transcriptToolSummary("Bash", map[string]any{"command": strings.Repeat("x", 500)})
	if len(long) > 200 {
		t.Errorf("summary not capped: %d chars", len(long))
	}
	if !strings.HasSuffix(long, "…") {
		t.Errorf("capped summary should end with the ellipsis marker: %q", long)
	}
}

// pi's tools are lowercase with different argument keys than claude-code's
// (LOCA-238): bash takes command, read/edit/write take path (confirmed
// against the real tool definitions in ~/.pi/agent/sessions/). Their chips
// must show the same clean one-line summaries claude's get — and an unknown
// pi-shaped tool still falls back to the honest compact JSON.
func TestTranscriptToolSummaryPi(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"bash", `{"command":"echo hi\nsecond line","timeout":30}`, "echo hi"},
		{"read", `{"path":"/home/i/.pi/agent/sessions/x/y.jsonl","limit":50}`, "/home/i/.pi/agent/sessions/x/y.jsonl"},
		{"edit", `{"path":"go/cmd/agenty/transcript.go","edits":[{"oldText":"a","newText":"b"}]}`, "go/cmd/agenty/transcript.go"},
		{"write", `{"path":"/tmp/out.txt","content":"hello"}`, "/tmp/out.txt"},
		{"ls", `{"command":"ls"}`, `{"command":"ls"}`},
	}
	for _, c := range cases {
		var v any
		if err := json.Unmarshal([]byte(c.input), &v); err != nil {
			t.Fatal(err)
		}
		got := transcriptToolSummary(c.name, v)
		if got != c.want {
			t.Errorf("summary(%s, %s): got %q, want %q", c.name, c.input, got, c.want)
		}
	}
}

// --- pi session shape (LOCA-231) ------------------------------------------------

// piFixtureHome builds a throwaway HOME for a pi-shaped session and returns
// (home, adapter). The adapter carries the shipped pi conv-log template
// (agents/pi/meta.json); the "-…--" wrapping matches pi's real session dir
// layout (verified against ~/.pi/agent/sessions/ during LOCA-210).
func piFixtureHome(t *testing.T, proj string) (string, *agentAdapter) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &agentAdapter{
		ID:         "pi",
		Binary:     "pi",
		ConvLogDir: "{{HOME}}/.pi/agent/sessions/-{{PROJECT_ESC}}--",
	}
	dir := agentConvDir(a, strings.ReplaceAll(proj, "/", "-"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return home, a
}

// piBody is one pi session file in the REAL pi shape (observed against
// framework-spawned sessions during LOCA-210/231): bookkeeping lines
// (session / model_change / thinking_level_change) that must stay dropped,
// the system-prompt message (role system, content "" — internal, not
// conversation), operator turns as text-item arrays under type:"message",
// assistant turns whose content mixes thinking / text / toolCall blocks,
// and toolResult ROLE lines — pi records every tool result as its own
// message line (toolCallId + toolName + isError), not as blocks inside a
// user line the way claude-code does.
func piBody() string {
	var b strings.Builder
	// bookkeeping — dropped by the whitelist, never events
	b.WriteString(`{"type":"session","version":3,"id":"01a2a0e1-27f9-77ab-b95b-0e0e20c17b79","timestamp":"2026-12-23T03:10:40.121Z","cwd":"/tmp/pi-proj"}` + "\n")
	b.WriteString(`{"type":"model_change","id":"f4ec285b","parentId":null,"timestamp":"2026-12-23T03:10:40.148Z","provider":"vllm","modelId":"test/model"}` + "\n")
	b.WriteString(`{"type":"thinking_level_change","id":"a80008af","parentId":"f4ec285b","timestamp":"2026-12-23T03:10:40.148Z","thinkingLevel":"off"}` + "\n")
	// the system prompt — internal, not conversation (content "")
	b.WriteString(`{"type":"message","id":"sys1","parentId":"a80008af","timestamp":"2026-12-23T03:10:44.000Z","message":{"role":"system","content":"","sections":{"preamble":"You are a coding assistant."},"toolsAdded":["read","bash"]}}` + "\n")
	// operator turn — text items under type:"message"
	b.WriteString(`{"type":"message","id":"u1","parentId":"sys1","timestamp":"2026-12-23T03:10:45.024Z","message":{"role":"user","content":[{"type":"text","text":"Reply with PI-E2E-OK"}],"timestamp":"2026-12-23T03:10:45.024Z"}}` + "\n")
	// assistant turn — thinking (skipped: internal reasoning) + one text block
	b.WriteString(`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-23T03:10:49.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"internal reasoning, not conversation","thinkingSignature":"reasoning"},{"type":"text","text":"PI-E2E-OK"}],"provider":"vllm","stopReason":"stop"}}` + "\n")
	// assistant turn — text + toolCall (two events → :0/:1 suffixes); the
	// result arrives in a LATER line, so this tool_use resolves to "done"
	b.WriteString(`{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-12-23T03:10:50.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Checking."},{"type":"toolCall","id":"chatcmpl-tool-abc","name":"bash","arguments":{"command":"echo hi"}}],"provider":"vllm"}}` + "\n")
	// toolResult line — done; the tool name resolves from the toolCall memory
	b.WriteString(`{"type":"message","id":"r1","parentId":"a2","timestamp":"2026-12-23T03:10:51.000Z","message":{"role":"toolResult","toolCallId":"chatcmpl-tool-abc","toolName":"bash","content":[{"type":"text","text":"hi"}],"isError":false,"durationMs":120}}` + "\n")
	// toolResult line — failed; its toolCall predates the file (name comes
	// from the line's own toolName — pi kindly repeats it)
	b.WriteString(`{"type":"message","id":"r2","parentId":"r1","timestamp":"2026-12-23T03:10:52.000Z","message":{"role":"toolResult","toolCallId":"chatcmpl-tool-xyz","toolName":"read","content":[{"type":"text","text":"boom"}],"isError":true}}` + "\n")
	return b.String()
}

func TestTranscriptReaderPiFormat(t *testing.T) {
	proj := "/tmp/pi-proj-x"
	_, a := piFixtureHome(t, proj)
	dir := agentConvDir(a, strings.ReplaceAll(proj, "/", "-"))
	path := writeConv(t, dir, "sess-pi.jsonl", piBody())

	r := newTranscriptReader()
	got := r.Read(a, proj)

	if got.Gap != "" {
		t.Errorf("gap must be empty for a pi adapter with files: %q", got.Gap)
	}
	if got.File != path {
		t.Errorf("file: got %q, want %q", got.File, path)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cursor != st.Size() {
		t.Errorf("cursor: got %d, want file size %d", got.Cursor, st.Size())
	}

	// The ordered event list: bookkeeping and the system prompt dropped,
	// every conversation kind present with pi's own ids (the top-level id
	// field — pi lines carry no uuid). A toolCall block maps onto the same
	// tool_use event claude-code's tool_use produces (status resolved against
	// this window's toolResult line); a toolResult line maps onto the
	// tool_result event (name from the id → name memory, falling back to the
	// line's toolName; failed when isError). pi's lowercase tools carry pi's
	// own argument keys — LOCA-238 taught the summary switch them, so the
	// bash chip shows its command, not the compact-JSON fallback.
	type want struct {
		id, kind, role, text, tool, toolUseID, status, ts string
	}
	wants := []want{
		{"u1", "operator", "user", "Reply with PI-E2E-OK", "", "", "", "2026-12-23T03:10:45.024Z"},
		{"a1", "assistant", "assistant", "PI-E2E-OK", "", "", "", "2026-12-23T03:10:49.000Z"},
		{"a2:0", "assistant", "assistant", "Checking.", "", "", "", "2026-12-23T03:10:50.000Z"},
		{"a2:1", "tool_use", "", "echo hi", "bash", "chatcmpl-tool-abc", "done", "2026-12-23T03:10:50.000Z"},
		{"r1", "tool_result", "", "hi", "bash", "chatcmpl-tool-abc", "done", "2026-12-23T03:10:51.000Z"},
		{"r2", "tool_result", "", "boom", "read", "chatcmpl-tool-xyz", "failed", "2026-12-23T03:10:52.000Z"},
	}
	if len(got.Events) != len(wants) {
		t.Fatalf("event count: got %d, want %d (events: %+v)", len(got.Events), len(wants), got.Events)
	}
	for i, w := range wants {
		e := got.Events[i]
		if e.ID != w.id || e.Kind != w.kind || e.Role != w.role || e.Text != w.text ||
			e.Tool != w.tool || e.ToolUseID != w.toolUseID || e.Status != w.status ||
			e.TS != w.ts || e.Sidechain {
			t.Errorf("event %d: got %+v, want id=%s kind=%s role=%s text=%q tool=%s useID=%s status=%s ts=%s",
				i, e, w.id, w.kind, w.role, w.text, w.tool, w.toolUseID, w.status, w.ts)
		}
	}
}
