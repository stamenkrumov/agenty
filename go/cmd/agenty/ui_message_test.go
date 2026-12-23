package main

// Go unit tests for the session chat API's handlers (LOCA-131, plan
// docs/PLAN-session-chat-ui.md §2.2): auth rejection, the transcript
// cursor round-trip (a second poll returns ONLY what is new), the
// audit-before-write order of the message POST, and the inbox layout the
// GET/POST and the watcher's drain (LOCA-133) agree on.
//
// Hermetic by construction: a throwaway HOME, a fixture conversation log
// written straight into it, a fake tmux shim on PATH answering has-session
// from control files, and every request driven through the server's REAL
// mux (s.routes()) — nothing here touches the live install, the running
// watcher, real config or real credentials.
// Run with `go test -run 'UiMessage|UiTranscript'` (ui.sh's `go test -run Ui`
// and the smoke suite pick them up).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- fixture helpers --------------------------------------------------------

// chatFixture builds the sandbox for one test: a throwaway HOME with a
// registered project (a session marker under WATCH_SCAN_DIRS), the state
// dir the audit log and the inbox live under, a fake tmux shim that answers
// has-session from $home/tmux-state/<sess>.alive, and the uiServer's REAL
// route mux behind an httptest server. Returns (server, token, proj, home).
func chatFixture(t *testing.T) (*httptest.Server, string, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WATCH_SCAN_DIRS", filepath.Join(home, "work"))
	t.Setenv("WATCH_BOARD_REST", "0")
	// The state dir exists up front: watch.log's parent must be there for
	// the audit write (the daemon creates it in production).
	stateDir := filepath.Join(home, ".local", "state", "agenty")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	proj := filepath.Join(home, "work", "testproj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := "session=ag-testproj-1\nproject=" + proj + "\n"
	if err := os.WriteFile(filepath.Join(proj, ".agenty-session"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}

	// The fake tmux shim — the same shape tests/ui.sh's shim answers with,
	// baked to this sandbox's state dir. list-sessions answers empty: the
	// marker alone drives discovery, deterministically.
	bin := filepath.Join(home, "bin")
	tmuxState := filepath.Join(home, "tmux-state")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tmuxState, 0o755); err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf(`#!/usr/bin/env bash
state=%q
sess=""
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  if [[ "${args[i]}" == "-t" ]]; then sess="${args[i+1]:-}"; fi
done
case "${1:-}" in
  has-session)
    if [[ -n "$sess" && -f "$state/$sess.alive" ]]; then exit 0; fi
    exit 1 ;;
  list-sessions)
    exit 0 ;;
esac
exit 1
`, tmuxState)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	// The session is alive by default; a test that wants it dead removes
	// the control file.
	if err := os.WriteFile(filepath.Join(tmuxState, "ag-testproj-1.alive"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	store := newSessionStore()
	tok, _ := store.issue(time.Hour)
	s := &uiServer{
		shell:      &panel{store: store},
		store:      store,
		ttl:        time.Hour,
		user:       "smoketest",
		transcript: newTranscriptReader(),
		gapSeen:    map[string]bool{},
	}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return srv, tok, proj, home
}

// chatStubAgent pins the observation adapter for the handler's read: the
// shipped claude-code conv-log template under the sandbox HOME. Restored on
// cleanup — the package global must not leak between tests.
func chatStubAgent(t *testing.T, convLogDir string) {
	t.Helper()
	old := processAgent
	processAgent = &agentAdapter{
		ID:         "claude-code",
		Binary:     "claude",
		ConvLogDir: convLogDir,
	}
	t.Cleanup(func() { processAgent = old })
}

// chatConvDir is the fixture conversation-log dir for proj under the
// sandbox HOME (the shipped template's shape).
func chatConvDir(t *testing.T, home, proj string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(proj, "/", "-"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

const (
	chatJlUser = `{"type":"user","uuid":"%s","timestamp":"2026-12-18T10:00:00Z","isSidechain":false,"message":{"role":"user","content":"%s"}}` + "\n"
	chatJlAsst = `{"type":"assistant","uuid":"%s","timestamp":"2026-12-18T10:00:01Z","isSidechain":false,"message":{"role":"assistant","content":"%s"}}` + "\n"
)

// chatCall is one request against the test server's real mux; the body is
// returned decoded (every answer — 200 or refusal — is JSON).
func chatCall(t *testing.T, srv *httptest.Server, method, target, tok, body, contentType string) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+target, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("%s %s: answer is not JSON: %v — %s", method, target, err, b)
	}
	return resp.StatusCode, d
}

// chatAuditLines returns the watch.log lines carrying the given substring.
func chatAuditLines(t *testing.T, home string, substr string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".local", "state", "agenty", "watch.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

// --- auth + project resolution (acceptance 1) --------------------------------

func TestUiTranscriptMessageAuth(t *testing.T) {
	srv, tok, _, _ := chatFixture(t)
	// Every route answers 401 without a token — the monitoring mux's own
	// discipline, extended to the three new routes.
	for _, probe := range []struct {
		name           string
		method, target string
		body, cType    string
	}{
		{"transcript", http.MethodGet, "/api/ui/transcript/testproj", "", ""},
		{"message-get", http.MethodGet, "/api/ui/message/testproj", "", ""},
		{"message-post", http.MethodPost, "/api/ui/message/testproj", `{"text":"x"}`, "application/json"},
	} {
		code, _ := chatCall(t, srv, probe.method, probe.target, "", probe.body, probe.cType)
		if code != http.StatusUnauthorized {
			t.Errorf("%s unauthenticated returned %d (want 401)", probe.name, code)
		}
	}
	// An unregistered base is a clean 404 on all three — the same rule the
	// pane and steer routes enforce.
	for _, probe := range []struct {
		name           string
		method, target string
	}{
		{"transcript", http.MethodGet, "/api/ui/transcript/nosuchproj"},
		{"message-get", http.MethodGet, "/api/ui/message/nosuchproj"},
		{"message-post", http.MethodPost, "/api/ui/message/nosuchproj"},
	} {
		body, cType := "", ""
		if probe.method == http.MethodPost {
			body, cType = `{"text":"x"}`, "application/json"
		}
		code, _ := chatCall(t, srv, probe.method, probe.target, tok, body, cType)
		if code != http.StatusNotFound {
			t.Errorf("%s of an unregistered project returned %d (want 404)", probe.name, code)
		}
	}
}

// --- the transcript route: cursor round-trip (acceptance 2) -------------------

func TestUiTranscriptRouteCursorRoundTrip(t *testing.T) {
	srv, tok, proj, home := chatFixture(t)
	chatStubAgent(t, "{{HOME}}/.claude/projects/{{PROJECT_ESC}}")
	dir := chatConvDir(t, home, proj)
	conv := filepath.Join(dir, "conv-1.jsonl")
	if err := os.WriteFile(conv, []byte(
		fmt.Sprintf(chatJlUser, "u1", "hello")+
			fmt.Sprintf(chatJlAsst, "a1", "hi there")), 0o644); err != nil {
		t.Fatal(err)
	}

	// First poll: both events, a cursor, the file, and the liveness flag.
	code, d := chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if code != http.StatusOK {
		t.Fatalf("first poll returned %d: %v", code, d)
	}
	if d["ok"] != true || d["base"] != "testproj" || d["session"] != "ag-testproj-1" {
		t.Fatalf("first poll shape wrong: %v", d)
	}
	if d["alive"] != true {
		t.Errorf("the live session must report alive=true: %v", d)
	}
	if d["count"] != float64(2) {
		t.Fatalf("first poll must carry both events, got %v", d["count"])
	}
	cursor1, _ := d["cursor"].(float64)
	if cursor1 <= 0 {
		t.Fatalf("first poll must carry a positive cursor: %v", d)
	}
	ids1 := []string{}
	for _, e := range d["events"].([]any) {
		ids1 = append(ids1, e.(map[string]any)["id"].(string))
	}
	if len(ids1) != 2 || ids1[0] != "u1" || ids1[1] != "a1" {
		t.Errorf("event order/ids wrong: %v", ids1)
	}

	// A line lands between polls.
	f, err := os.OpenFile(conv, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(fmt.Sprintf(chatJlAsst, "a2", "and back")); err != nil {
		t.Fatal(err)
	}
	f.Close()

	// Second poll WITH the echoed cursor: ONLY the new event, a larger
	// cursor — no duplicates, no gaps.
	code, d = chatCall(t, srv, http.MethodGet,
		"/api/ui/transcript/testproj?since="+fmt.Sprintf("%d", int64(cursor1)), tok, "", "")
	if code != http.StatusOK {
		t.Fatalf("second poll returned %d: %v", code, d)
	}
	if d["count"] != float64(1) {
		t.Fatalf("second poll must carry only the new event, got %v: %v", d["count"], d["events"])
	}
	ids2 := []string{}
	for _, e := range d["events"].([]any) {
		ids2 = append(ids2, e.(map[string]any)["id"].(string))
	}
	if len(ids2) != 1 || ids2[0] != "a2" {
		t.Errorf("second poll must carry only a2, got %v", ids2)
	}
	cursor2, _ := d["cursor"].(float64)
	if cursor2 <= cursor1 {
		t.Errorf("cursor must advance: %v then %v", cursor1, cursor2)
	}

	// A third poll with nothing new: an empty batch, the cursor held.
	_, d = chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if d["count"] != float64(0) || d["cursor"] != cursor2 {
		t.Errorf("quiet poll must be empty with the cursor held: %v", d)
	}

	// The session dies: the liveness flag follows, the transcript does not.
	os.Remove(filepath.Join(home, "tmux-state", "ag-testproj-1.alive"))
	_, d = chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if d["alive"] != false {
		t.Errorf("a dead session must report alive=false: %v", d)
	}
}

// --- the capability gap: every poll reports it, the audit says it once --------

func TestUiTranscriptRouteGapSurfacedOnce(t *testing.T) {
	srv, tok, _, home := chatFixture(t)
	// An adapter that declares no conversation log (opencode's shape).
	chatStubAgent(t, "")
	code, d := chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if code != http.StatusOK {
		t.Fatalf("gap poll returned %d", code)
	}
	if d["gap"] != transcriptGapNoConvLog {
		t.Fatalf("gap must be %q, got %v", transcriptGapNoConvLog, d["gap"])
	}
	if d["count"] != float64(0) {
		t.Errorf("a gap poll carries no events, got %v", d)
	}
	if _, hasCursor := d["cursor"]; hasCursor {
		t.Errorf("a gap poll carries no cursor, got %v", d)
	}
	// Every poll reports the gap (a stable property) — but the audit line
	// is announced ONCE per (project, session).
	for i := 0; i < 3; i++ {
		_, d = chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
		if d["gap"] != transcriptGapNoConvLog {
			t.Fatalf("poll %d lost the gap", i)
		}
	}
	lines := chatAuditLines(t, home, "transcript: gap=no-conv-log")
	if len(lines) != 1 {
		t.Fatalf("the gap must be audited once, got %d lines: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "declares no conversation-log dir") {
		t.Errorf("no-conv-log audit wording drifted: %q", lines[0])
	}
	// (The declared-but-empty dir is the OTHER gap — its own test below.)
}

func TestUiTranscriptRouteGapNoFiles(t *testing.T) {
	srv, tok, _, home := chatFixture(t)
	// The adapter DECLARES a conv-log dir; nothing on disk yet.
	chatStubAgent(t, "{{HOME}}/.claude/projects/{{PROJECT_ESC}}")
	chatConvDir(t, home, filepath.Join(home, "work", "testproj"))
	_, d := chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if d["gap"] != transcriptGapNoFiles {
		t.Fatalf("gap must be %q, got %v", transcriptGapNoFiles, d["gap"])
	}
	lines := chatAuditLines(t, home, "transcript: gap=no-conv-files")
	if len(lines) != 1 {
		t.Fatalf("the gap must be audited once, got %d lines", len(lines))
	}
	if !strings.Contains(lines[0], "holds no files yet") {
		t.Errorf("no-conv-files audit wording drifted: %q", lines[0])
	}
}

// --- the message POST: audit BEFORE the write (acceptance 3) ------------------

func TestUiMessageRoutePostGetAudit(t *testing.T) {
	srv, tok, proj, home := chatFixture(t)
	const text = "look at LOCA-131\nsecond line"
	body, _ := json.Marshal(map[string]any{"text": text})
	code, d := chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok, string(body), "application/json")
	if code != http.StatusOK {
		t.Fatalf("post returned %d: %v", code, d)
	}
	if d["ok"] != true || d["state"] != uiMessageStateQueued || d["base"] != "testproj" {
		t.Fatalf("post shape wrong: %v", d)
	}
	id, _ := d["id"].(string)
	if id == "" || d["created"] == "" {
		t.Fatalf("post must answer id + created: %v", d)
	}

	// The audit line names the user and the message's first line — and it
	// is in the log BEFORE the inbox file exists (proven by the failure
	// test below; here both facts are asserted side by side).
	audits := chatAuditLines(t, home, "message: queued by smoketest (ui)")
	if len(audits) != 1 || !strings.Contains(audits[0], "look at LOCA-131") {
		t.Fatalf("audit line wrong: %v", audits)
	}
	if strings.Contains(audits[0], "second line") {
		t.Errorf("the audit preview must be one line, got %q", audits[0])
	}

	// The inbox file: one JSON per message, the full text intact.
	cfg := cfg{LCState: filepath.Join(home, ".local", "state", "agenty")}
	dir := messageInboxDir(cfg, proj)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("inbox dir missing: %v", err)
	}
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatalf("inbox must hold exactly one .json message, got %v", entries)
	}
	if strings.TrimSuffix(entries[0].Name(), ".json") != id {
		t.Errorf("the answered id must be the file stem: %q vs %q", id, entries[0].Name())
	}
	b, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var m uiMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("message file is not the layout: %v", err)
	}
	if m.State != uiMessageStateQueued || m.Text != text {
		t.Errorf("message file wrong: %+v", m)
	}

	// The GET shows the message queued, with the same stamps.
	code, l := chatCall(t, srv, http.MethodGet, "/api/ui/message/testproj", tok, "", "")
	if code != http.StatusOK {
		t.Fatalf("message list returned %d", code)
	}
	if l["count"] != float64(1) {
		t.Fatalf("list must carry one message: %v", l)
	}
	row := l["messages"].([]any)[0].(map[string]any)
	if row["id"] != id || row["state"] != uiMessageStateQueued || row["text"] != text {
		t.Errorf("list row wrong: %v", row)
	}
	if row["created"] != d["created"] {
		t.Errorf("stamps must agree: %v vs %v", row["created"], d["created"])
	}
}

// TestUiMessageAuditBeforeWrite proves the ORDER: when the inbox write
// fails, the audit line is already in watch.log — a refusal AND a mid-write
// crash both leave the trace of who asked for what (ui_steer's precedent).
func TestUiMessageAuditBeforeWrite(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root — a read-only dir does not block root, order unprovable")
	}
	srv, tok, _, home := chatFixture(t)
	// Make the inbox's PARENT read-only: the per-project MkdirAll fails.
	msgDir := filepath.Join(home, ".local", "state", "agenty", "messages")
	if err := os.MkdirAll(msgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(msgDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(msgDir, 0o755) // t.TempDir cleanup walks it

	code, _ := chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok,
		`{"text":"proof"}`, "application/json")
	if code != http.StatusInternalServerError {
		t.Fatalf("a failed inbox write must answer 500, got %d", code)
	}
	// The audit line exists although no message file ever did: the audit
	// ran BEFORE the write, not after it.
	if lines := chatAuditLines(t, home, "message: queued by smoketest (ui) — proof"); len(lines) != 1 {
		t.Fatalf("the audit must precede the failed write, got %v", lines)
	}
	entries, _ := os.ReadDir(msgDir)
	if len(entries) != 0 {
		t.Errorf("the failed write must leave no message file, got %v", entries)
	}
}

// --- the message POST: refusals ----------------------------------------------

func TestUiMessageRouteRefusals(t *testing.T) {
	srv, tok, _, home := chatFixture(t)
	// Empty / whitespace-only text is refused, never queued as nothing.
	for _, body := range []string{`{"text":""}`, `{"text":"   "}`, `{}`} {
		code, _ := chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok, body, "application/json")
		if code != http.StatusBadRequest {
			t.Errorf("body %s returned %d (want 400)", body, code)
		}
	}
	// An oversized message is refused with the cap named, never truncated.
	big := strings.Repeat("x", uiMessageMaxBytes+1)
	body, _ := json.Marshal(map[string]any{"text": big})
	code, d := chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok, string(body), "application/json")
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(d["error"]), "8192") {
		t.Errorf("oversized message returned %d: %v", code, d)
	}
	// Malformed JSON is refused by decodeJSON, like every other write route.
	code, _ = chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok, `not json`, "application/json")
	if code != http.StatusBadRequest {
		t.Errorf("malformed body returned %d (want 400)", code)
	}
	// A non-JSON content type is refused by jsonGuard (415), like steer.
	code, _ = chatCall(t, srv, http.MethodPost, "/api/ui/message/testproj", tok, `{"text":"x"}`, "text/plain")
	if code != http.StatusUnsupportedMediaType {
		t.Errorf("non-JSON content type returned %d (want 415)", code)
	}
	// Nothing above queued anything.
	_, l := chatCall(t, srv, http.MethodGet, "/api/ui/message/testproj", tok, "", "")
	if l["count"] != float64(0) {
		t.Errorf("refusals must leave the inbox empty, got %v", l)
	}
	if lines := chatAuditLines(t, home, "message: queued by"); len(lines) != 0 {
		t.Errorf("refusals must leave no audit line, got %v", lines)
	}
}

// --- the inbox layout: helper level ------------------------------------------

func TestUiMessageInboxLayoutAndStamps(t *testing.T) {
	dir := t.TempDir()
	c := cfg{LCState: dir}
	proj := "/home/x/work/testproj"

	// The key is the escaped FULL project path — readable, collision-free,
	// derivable from the project alone (LOCA-133's drain must agree).
	if got := messageInboxDir(c, proj); got != filepath.Join(dir, "messages", "-home-x-work-testproj") {
		t.Errorf("inbox key drifted: %q", got)
	}

	id1, created1, err := uiMessageWrite(c, proj, "first\nmessage")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // a distinct epoch second — queue order is time order
	id2, _, err := uiMessageWrite(c, proj, "second")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 || id1 == "" || created1 == "" {
		t.Fatalf("two writes must carry distinct ids: %q %q", id1, id2)
	}

	// The list is in creation (queue) order, both queued.
	msgs := uiMessagesList(c, proj)
	if len(msgs) != 2 {
		t.Fatalf("want 2 messages, got %d", len(msgs))
	}
	if msgs[0]["id"] != id1 || msgs[1]["id"] != id2 {
		t.Errorf("list order wrong: %v %v", msgs[0]["id"], msgs[1]["id"])
	}
	if msgs[0]["text"] != "first\nmessage" {
		t.Errorf("multi-line text must survive the round trip: %v", msgs[0]["text"])
	}

	// The drain's stamp (LOCA-133's job, this task's contract): flipping the
	// file's state is all the GET needs to show the transition.
	path := filepath.Join(messageInboxDir(c, proj), id1+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m uiMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m.State = uiMessageStateDelivered
	m.Delivered = time.Now().Format(time.RFC3339)
	stamped, _ := json.Marshal(&m)
	if err := os.WriteFile(path, stamped, 0o644); err != nil {
		t.Fatal(err)
	}
	msgs = uiMessagesList(c, proj)
	if msgs[0]["state"] != uiMessageStateDelivered || msgs[0]["delivered"] == "" {
		t.Errorf("the stamp must show in the list: %v", msgs[0])
	}
	if msgs[1]["state"] != uiMessageStateQueued {
		t.Errorf("the undelivered message stays queued: %v", msgs[1])
	}

	// Junk in the inbox never fakes a message: an unparseable file and a
	// stray temp are both skipped.
	if err := os.WriteFile(filepath.Join(messageInboxDir(c, proj), "0000000000-bad000.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(messageInboxDir(c, proj), ".tmp.123"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if msgs := uiMessagesList(c, proj); len(msgs) != 2 {
		t.Errorf("junk must be skipped, got %d rows", len(msgs))
	}

	// An inbox that does not exist is an empty queue, honestly.
	if msgs := uiMessagesList(c, "/nowhere"); len(msgs) != 0 {
		t.Errorf("missing inbox must list empty, got %v", msgs)
	}
}

func TestUiMessagePreview(t *testing.T) {
	if got := uiMessagePreview("first line\nsecond line"); got != "first line" {
		t.Errorf("preview must be the first line, got %q", got)
	}
	long := strings.Repeat("y", 200)
	got := uiMessagePreview(long)
	if len([]rune(got)) != 121 || !strings.HasSuffix(got, "…") {
		t.Errorf("preview cap drifted: %d runes %q", len([]rune(got)), got)
	}
}

// --- a pi session through the real route (LOCA-231, acceptance 3) ---------------

func TestUiTranscriptRoutePiSession(t *testing.T) {
	srv, tok, proj, home := chatFixture(t)
	// The observation agent is pi — the shipped conv-log template
	// (agents/pi/meta.json); the handler reads the transcript under the
	// session's own agent (LOCA-224), and the marker pins none, so the
	// global stub is what the read resolves to. Restored on cleanup — the
	// package global must not leak between tests.
	old := processAgent
	processAgent = &agentAdapter{
		ID:         "pi",
		Binary:     "pi",
		ConvLogDir: "{{HOME}}/.pi/agent/sessions/-{{PROJECT_ESC}}--",
	}
	t.Cleanup(func() { processAgent = old })

	// A pi session file in pi's real layout: "-<escaped proj>--" under
	// ~/.pi/agent/sessions/, bookkeeping lines mixed with the conversation.
	esc := strings.ReplaceAll(proj, "/", "-")
	dir := filepath.Join(home, ".pi", "agent", "sessions", "-"+esc+"--")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conv := filepath.Join(dir, "conv-1.jsonl")
	body := `{"type":"session","version":3,"id":"s1","timestamp":"2026-12-23T03:10:40.121Z","cwd":"` + proj + `"}` + "\n" +
		`{"type":"message","id":"u1","parentId":"s1","timestamp":"2026-12-23T03:10:45.024Z","message":{"role":"user","content":[{"type":"text","text":"hello from pi"}]}}` + "\n" +
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-23T03:10:49.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"internal reasoning"},{"type":"text","text":"hi from pi"}]}}` + "\n"
	if err := os.WriteFile(conv, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// The endpoint must show the pi session's turns — before LOCA-231 every
	// pi line was dropped and this poll came back empty.
	code, d := chatCall(t, srv, http.MethodGet, "/api/ui/transcript/testproj", tok, "", "")
	if code != http.StatusOK {
		t.Fatalf("poll returned %d: %v", code, d)
	}
	if d["count"] != float64(2) {
		t.Fatalf("a pi session must show its turns, got %v events: %v", d["count"], d["events"])
	}
	events := d["events"].([]any)
	if e0 := events[0].(map[string]any); e0["id"] != "u1" || e0["kind"] != "operator" ||
		e0["role"] != "user" || e0["text"] != "hello from pi" {
		t.Errorf("event 0: %v", e0)
	}
	if e1 := events[1].(map[string]any); e1["id"] != "a1" || e1["kind"] != "assistant" ||
		e1["role"] != "assistant" || e1["text"] != "hi from pi" {
		t.Errorf("event 1: %v", e1)
	}
}
