package main

// messages_test.go — the LOCA-135 unit pins for the operator-message drain:
// the true busy signal (paneIndicators), the busy-pattern meta key, the
// redelivery backoff (msgInBackoff), the bounded verify read (convFileTail)
// and the attempt note's round-trip through the message file. The behavioral
// gate is tests/watcher.sh S49–S50 (the mid-turn reflood and the rate limit);
// these pin the pure pieces. Gated by smoke.sh's TestMsgDrain135 section.
// Red until messages.go / actions.go / agents.go carry the fix (TDD).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMsgDrain135PaneIndicators pins the busy signal the drain gates on: the
// ready footer is persistent chrome (claude shows it mid-turn too), so
// "ready" alone cannot see mid-turn — the busy markers (busy-pattern or
// idle-markers) are what separate "at the idle boundary" from "a turn is
// running". The mid-turn capture is LOCA-134's live pane shape: busy content
// next to the always-on footer.
func TestMsgDrain135PaneIndicators(t *testing.T) {
	a := defaultAgentAdapter() // shipped claude-code: ready pattern + busy pattern + idle markers

	// The live mid-turn capture (LOCA-134, 2026-12-18): footer AND busy.
	midTurn := "✻ Working… (2s · ↓ 8 tok)\n⏵⏵ esc to interrupt\n⏵⏵ bypass permissions on · shift+tab to cycle\n"
	ready, busy := paneIndicators(&a, midTurn)
	if !ready || !busy {
		t.Errorf("mid-turn capture: got ready=%v busy=%v, want true/true — the footer alone cannot see mid-turn", ready, busy)
	}

	// The idle screen: footer only, no busy marker.
	idle := "fake claude (test REPL)\n\n❯ \n⏵⏵ bypass permissions on · shift+tab to cycle\n"
	ready, busy = paneIndicators(&a, idle)
	if !ready || busy {
		t.Errorf("idle capture: got ready=%v busy=%v, want true/false", ready, busy)
	}

	// An idle-marker without the busy pattern is busy too — the idle-markers
	// list is the live-activity list (the same one paneIdle treats as work).
	compact := "Compacting conversation…\n⏵⏵ bypass permissions on · shift+tab to cycle\n"
	_, busy = paneIndicators(&a, compact)
	if !busy {
		t.Errorf("idle-marker capture: busy=false, want true (an activity marker is a busy signal)")
	}

	// No footer and no marker: never ready (honest), never busy.
	if r, b := paneIndicators(&a, "nothing here"); r || b {
		t.Errorf("blank capture: got ready=%v busy=%v, want false/false", r, b)
	}

	// An adapter declaring neither pattern nor markers: never ready, never
	// busy — honest, never a guess (the same rule replReady follows).
	bare := agentAdapter{ID: "bare", DisplayName: "Bare", Binary: "bare"}
	if r, b := paneIndicators(&bare, midTurn); r || b {
		t.Errorf("bare adapter: got ready=%v busy=%v, want false/false", r, b)
	}
}

// TestMsgDrain135BusyPatternParse pins busy-pattern as adapter meta: an
// accepted key, compiled at parse time; a bad regex is a load error naming
// the key (the ready-pattern contract, one key wider).
func TestMsgDrain135BusyPatternParse(t *testing.T) {
	path := "test/meta.json"
	a, err := agentsParseMeta([]byte(`{"id":"x","display-name":"X","binary":"b","busy-pattern":"(?i)esc to interrupt"}`), path)
	if err != nil {
		t.Fatalf("busy-pattern must parse: %v", err)
	}
	if a.BusyPattern != "(?i)esc to interrupt" || a.BusyRe == nil {
		t.Errorf("busy-pattern: got %q / re=%v, want the pattern compiled", a.BusyPattern, a.BusyRe)
	}
	if _, err := agentsParseMeta([]byte(`{"id":"x","display-name":"X","binary":"b","busy-pattern":"(["}`), path); err == nil ||
		!strings.Contains(err.Error(), "busy-pattern") {
		t.Errorf("a bad busy-pattern regex must be a load error naming the key, got: %v", err)
	}
}

// TestMsgDrain135Backoff pins the redelivery rate limit: an attempt starts a
// backoff window; inside it the message is never re-injected; when it
// expires the retry is allowed (honestly, never a lock-out — an unparseable
// stamp or a zero floor disables the limit).
func TestMsgDrain135Backoff(t *testing.T) {
	w := &watcher{cfg: cfg{MsgRedeliverMin: 300}}
	m := queuedMessage{id: "x", msg: uiMessage{State: "queued"}}
	if w.msgInBackoff(m) {
		t.Errorf("a message that never attempted must never be in backoff")
	}
	m.msg.LastAttempt = time.Now().Add(-10 * time.Second).Format(time.RFC3339)
	if !w.msgInBackoff(m) {
		t.Errorf("an attempt 10 s ago inside a 300 s floor must hold the message back")
	}
	m.msg.LastAttempt = time.Now().Add(-400 * time.Second).Format(time.RFC3339)
	if w.msgInBackoff(m) {
		t.Errorf("an attempt older than the floor must expire — the retry is honest, never a lock-out")
	}
	m.msg.LastAttempt = "not-a-time"
	if w.msgInBackoff(m) {
		t.Errorf("an unparseable stamp must never lock a message out forever")
	}
	w.cfg.MsgRedeliverMin = 0
	m.msg.LastAttempt = time.Now().Format(time.RFC3339)
	if w.msgInBackoff(m) {
		t.Errorf("a zero floor disables the backoff (test scenarios pace themselves)")
	}
}

// TestMsgDrain135ConvTail pins the bounded verify read: a file at or under
// the cap reads exactly as before (the parity fixtures' logs are tiny, so
// the oracle comparison is unaffected); a bigger file reads only its last
// cap bytes with the cut partial line dropped — only whole lines are ever
// parsed.
func TestMsgDrain135ConvTail(t *testing.T) {
	dir := t.TempDir()

	small := filepath.Join(dir, "small.jsonl")
	body := "{\"type\":\"user\"}\n{\"type\":\"assistant\"}\n"
	if err := os.WriteFile(small, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := convFileTail(small, 1<<20)
	if err != nil || string(b) != body {
		t.Errorf("under-cap file: got %q / %v, want the whole content byte-identical", b, err)
	}

	// Over the cap: whole lines of 4 bytes each; a 22-byte window lands
	// mid-line, so the partial first line must be dropped.
	big := filepath.Join(dir, "big.jsonl")
	content := "HEAD\n" + strings.Repeat("mid\n", 100) + "TAIL"
	if err := os.WriteFile(big, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = convFileTail(big, 22)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 22 {
		t.Errorf("tail read exceeded the cap: %d bytes", len(b))
	}
	if len(b) > 0 && !strings.Contains(content, "\n"+string(b)) {
		t.Errorf("tail read starts mid-line: %q — the cut partial line must be dropped", b)
	}
	if !strings.HasSuffix(string(b), "TAIL") {
		t.Errorf("tail read lost the freshest content: %q", b)
	}

	// The whole window inside one unterminated line: nothing whole to scan.
	one := filepath.Join(dir, "one.jsonl")
	if err := os.WriteFile(one, []byte(strings.Repeat("z", 300)), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = convFileTail(one, 50)
	if err != nil || len(b) != 0 {
		t.Errorf("single-partial-line window: got %q / %v, want empty (nothing whole)", b, err)
	}

	// An unreadable file is an error, never a panic or a silent empty read
	// that could masquerade as "no evidence".
	if _, err := convFileTail(filepath.Join(dir, "missing.jsonl"), 50); err == nil {
		t.Errorf("missing file must error")
	}
}

// TestMsgDrain135AttemptNote pins the attempt record the backoff rides on:
// the note increments attempts + stamps last_attempt atomically, leaves the
// state alone, and the delivered stamp round-trip keeps the history.
func TestMsgDrain135AttemptNote(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(p, []byte(`{"state":"queued","created":"2026-12-18T00:00:00Z","text":"hi"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := uiMessageNoteAttempt(p); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	if !strings.Contains(s, `"attempts":1`) || !strings.Contains(s, `"last_attempt":"20`) {
		t.Errorf("note must record attempts + last_attempt, got: %s", s)
	}
	if !strings.Contains(s, `"state":"queued"`) {
		t.Errorf("the note must not touch the state, got: %s", s)
	}
	if err := uiMessageStampDelivered(p); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	s = string(b)
	if !strings.Contains(s, `"state":"delivered"`) || !strings.Contains(s, `"delivered":"20`) {
		t.Errorf("the stamp must flip state + delivered, got: %s", s)
	}
	if !strings.Contains(s, `"attempts":1`) {
		t.Errorf("the stamp must keep the attempt history, got: %s", s)
	}
	if err := uiMessageNoteAttempt(p); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	if !strings.Contains(string(b), `"attempts":2`) {
		t.Errorf("a second note must increment, got: %s", b)
	}
}
