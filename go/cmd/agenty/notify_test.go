package main

// Unit tests for the notification event stream (LOCA-124). The TestNotify*
// prefix is the suite convention (tests/notify.sh runs `go test -run Notify`,
// like panel.sh's -run Panel and ui.sh's -run Ui).
//
// Every test is hermetic: throwaway dirs via t.TempDir(), the config gate
// pinned through AGENTY_CONFIG_DIR (panelConfigDir reads it), the rotation
// cap through AGENTY_NOTIFY_MAX_BYTES — nothing here touches the live
// install, the running watcher or real config.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// notifyCfg builds a cfg whose state dir is a throwaway; gate(t, false) keeps
// automatic emission closed unless the test writes notify.conf itself.
func notifyCfg(t *testing.T) (cfg, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	confDir := t.TempDir()
	t.Setenv("AGENTY_CONFIG_DIR", confDir)
	stateDir := filepath.Join(t.TempDir(), "state")
	c := cfg{
		LCState:       stateDir,
		WatchStateDir: filepath.Join(stateDir, "watch"),
		VLLMURL:       "http://127.0.0.1:9",
	}
	return c, confDir
}

func notifyOpenGate(t *testing.T, confDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(confDir, "notify.conf"), []byte("NOTIFY_BROWSER_ENABLED=0\n"), 0o600); err != nil {
		t.Fatalf("seeding notify.conf: %v", err)
	}
}

func TestNotifyTemplateMatchesTrackedFile(t *testing.T) {
	// The Go const mirrors the tracked template byte-for-byte (go:embed
	// cannot cross the go/ module boundary, so a test pins the mirror):
	// drift here would seed a different file than install.sh documents.
	b, err := os.ReadFile("../../../config/notify.template.conf")
	if err != nil {
		t.Fatalf("reading the tracked template: %v", err)
	}
	if string(b) != notifyTemplate {
		t.Errorf("notifyTemplate drifted from config/notify.template.conf:\n want %q\n got  %q",
			string(b), notifyTemplate)
	}
}

func TestNotifyKindsComplete(t *testing.T) {
	// The v1 vocabulary from LOCA-124's acceptance list — exactly these nine
	// kinds, with the decided severities. A new kind is a deliberate act: it
	// lands here first, then in the emitter's callers.
	want := map[string]string{
		"task.blocked":      "critical",
		"task.done":         "info",
		"queue.exhausted":   "warn",
		"session.stalled":   "warn",
		"session.reclaimed": "info",
		"engine.down":       "critical",
		"engine.up":         "info",
		"watcher.error":     "warn",
		"deploy.failed":     "critical",
	}
	if len(notifyKinds) != len(want) {
		t.Errorf("vocabulary size: want %d, got %d (%v)", len(want), len(notifyKinds), notifyKindList())
	}
	for kind, sev := range want {
		spec, ok := notifyKinds[kind]
		if !ok {
			t.Errorf("kind %q missing from the vocabulary", kind)
			continue
		}
		if spec.Sev != sev {
			t.Errorf("kind %q: severity want %q, got %q", kind, sev, spec.Sev)
		}
		if spec.Doc == "" {
			t.Errorf("kind %q has no doc line (the CLI `kinds` output would be hollow)", kind)
		}
	}
	for _, src := range []string{"watch", "maintenance", "ui", "cli"} {
		if !notifySourceKnown(src) {
			t.Errorf("source %q missing from %v", src, notifySources)
		}
	}
	if notifySourceKnown("daemon") {
		t.Error("source vocabulary grew without a decision — daemon is not a source")
	}
}

func TestNotifyLineShape(t *testing.T) {
	c, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	ev := notifyEvent{Kind: "task.done", Project: "demo", Task: "LOCA-999", Title: "t", Detail: "d", Source: "watch"}
	if err := notifyEmit(c, ev, false); err != nil {
		t.Fatalf("emit: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(c.LCState, "events.log"))
	if err != nil {
		t.Fatalf("reading events.log: %v", err)
	}
	line := strings.TrimRight(string(b), "\n")
	// the eight keys, always present, in the struct's order — consumers may
	// rely on the shape, so the raw bytes pin it.
	wantOrder := []string{"ts", "kind", "severity", "project", "task", "title", "detail", "source"}
	prev := -1
	for _, k := range wantOrder {
		i := strings.Index(line, `"`+k+`":`)
		if i < 0 {
			t.Fatalf("line missing key %q: %s", k, line)
		}
		if i <= prev {
			t.Errorf("key %q out of order (or duplicated) in: %s", k, line)
		}
		prev = i
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("line is not valid JSON: %v", err)
	}
	if len(m) != 8 {
		t.Errorf("want exactly 8 keys, got %d in %s", len(m), line)
	}
	if m["ts"] == "" || m["severity"] != "info" {
		t.Errorf("ts/severity not defaulted as decided: %s", line)
	}
}

func TestNotifyGate(t *testing.T) {
	c, confDir := notifyCfg(t)
	path := filepath.Join(c.LCState, "events.log")
	// gate closed: automatic emission is a silent no-op — no file, no error
	// (a machine that never opted into notifications grows no stream).
	if err := notifyEmit(c, notifyEvent{Kind: "task.done", Source: "watch"}, false); err != nil {
		t.Fatalf("gated emit returned %v (want nil)", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("gated emit created events.log anyway")
	}
	// gate open: the same emit lands
	notifyOpenGate(t, confDir)
	if err := notifyEmit(c, notifyEvent{Kind: "task.done", Source: "watch"}, false); err != nil {
		t.Fatalf("ungated emit: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("ungated emit did not create events.log: %v", err)
	}
	// force bypasses the gate (the explicit CLI)
	c2, _ := notifyCfg(t)
	if err := notifyEmit(c2, notifyEvent{Kind: "engine.up", Source: "cli"}, true); err != nil {
		t.Fatalf("forced emit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c2.LCState, "events.log")); err != nil {
		t.Errorf("forced emit did not write: %v", err)
	}
	// unknown kinds and sources are refused even when forced
	for _, ev := range []notifyEvent{
		{Kind: "task.exploded", Source: "cli"},
		{Kind: "", Source: "cli"},
		{Kind: "task.done", Source: "daemon"},
	} {
		if err := notifyEmit(c2, ev, true); err == nil {
			t.Errorf("emit accepted %+v (want refusal)", ev)
		}
	}
}

func TestNotifyRotation(t *testing.T) {
	c, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	t.Setenv("AGENTY_NOTIFY_MAX_BYTES", "300")
	if got := notifyMaxBytes(); got != 300 {
		t.Fatalf("max bytes: want 300, got %d", got)
	}
	path := filepath.Join(c.LCState, "events.log")
	// ten ~200-byte lines: the file rotates at the cap, the previous
	// generation becomes events.log.1, and only ONE backup generation ever
	// exists (a second rotation replaces .1 — the stream bounds itself).
	var maxSize int64
	for i := 0; i < 10; i++ {
		ev := notifyEvent{Kind: "task.done", Source: "watch", Title: strings.Repeat("x", 150), Detail: strings.Repeat("y", 40)}
		if err := notifyEmit(c, ev, false); err != nil {
			t.Fatalf("emit %d: %v", i, err)
		}
		if st, err := os.Stat(path); err == nil && st.Size() > maxSize {
			maxSize = st.Size()
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("events.log.1 missing after exceeding the cap: %v", err)
	}
	if st, err := os.Stat(path); err != nil {
		t.Fatalf("fresh events.log missing: %v", err)
	} else {
		// The rotation invariant: a line is never split, so the fresh file
		// holds at most cap + one line. (.1 is the generation at the cap.)
		b1, err := os.ReadFile(path + ".1")
		if err != nil {
			t.Fatalf("reading events.log.1: %v", err)
		}
		if int64(len(b1)) < 300 {
			t.Errorf("rotated generation is %d bytes (< cap 300 — it never reached the cap)", len(b1))
		}
		nLines := strings.Count(strings.TrimRight(string(b1), "\n"), "\n") + 1
		lineLen := len(b1) / nLines
		if st.Size() >= 300+int64(lineLen) {
			t.Errorf("fresh events.log is %d bytes (cap 300 + a %d-byte line — rotation did not restart the file)", st.Size(), lineLen)
		}
	}
	if maxSize < 300 {
		t.Errorf("file size %d never reached the cap — test fixture is wrong", maxSize)
	}
	if _, err := os.Stat(path + ".2"); err == nil {
		t.Error("events.log.2 exists — more than one backup generation")
	}
	// the bad env values fall back to the default cap
	t.Setenv("AGENTY_NOTIFY_MAX_BYTES", "0")
	if got := notifyMaxBytes(); got != notifyDefaultMaxBytes {
		t.Errorf("max bytes with 0: want default %d, got %d", notifyDefaultMaxBytes, got)
	}
	t.Setenv("AGENTY_NOTIFY_MAX_BYTES", "abc")
	if got := notifyMaxBytes(); got != notifyDefaultMaxBytes {
		t.Errorf("max bytes with garbage: want default %d, got %d", notifyDefaultMaxBytes, got)
	}
}

func TestNotifyEmitFailureIsolated(t *testing.T) {
	// A broken stream never panics and never pretends success: the error
	// surfaces to the caller (CLI, tests) — daemon call sites drop it.
	// Shape 1: the state dir cannot be created (a FILE sits where it must go).
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seeding blocker: %v", err)
	}
	c := cfg{LCState: filepath.Join(blocker, "nested"), WatchStateDir: blocker}
	if err := notifyEmit(c, notifyEvent{Kind: "task.done", Source: "cli"}, true); err == nil {
		t.Error("emit into an uncreatable state dir returned nil (want error)")
	}
	// Shape 2: events.log exists but is a DIRECTORY — every append fails
	// (EISDIR), which is also how tests/notify.sh breaks the stream for the
	// watcher-survival check without touching permissions (root-proof).
	c2, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	if err := os.MkdirAll(filepath.Join(c2.LCState, "events.log"), 0o755); err != nil {
		t.Fatalf("mkdir events.log: %v", err)
	}
	if err := notifyEmit(c2, notifyEvent{Kind: "task.done", Source: "watch"}, false); err == nil {
		t.Error("emit with events.log as a directory returned nil (want error)")
	}
}

func TestNotifyEngineTransition(t *testing.T) {
	c, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	statePath := notifyEngineStatePath(c)
	eventsPath := filepath.Join(c.LCState, "events.log")
	readState := func() string {
		b, err := os.ReadFile(statePath)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	// first pass: baseline recorded, nothing emitted (an unobserved state is
	// not news — engine.down/up fire only on flips a human could have seen)
	notifyEngine(c, true)
	if got := readState(); got != "1" {
		t.Fatalf("baseline state: want 1, got %q", got)
	}
	if _, err := os.Stat(eventsPath); err == nil {
		t.Error("baseline pass emitted an event (want silence)")
	}
	// still up: no event
	notifyEngine(c, true)
	if _, err := os.Stat(eventsPath); err == nil {
		t.Error("stable-up pass emitted an event")
	}
	// down: one engine.down (critical, machine-wide, watch source)
	notifyEngine(c, false)
	if got := readState(); got != "0" {
		t.Fatalf("state after down: want 0, got %q", got)
	}
	events := notifyReadLines(t, eventsPath)
	if len(events) != 1 || events[0]["kind"] != "engine.down" || events[0]["severity"] != "critical" ||
		events[0]["source"] != "watch" || events[0]["project"] != "*" {
		t.Fatalf("engine.down line wrong: %v", events)
	}
	// still down: no second event
	notifyEngine(c, false)
	if got := notifyReadLines(t, eventsPath); len(got) != 1 {
		t.Fatalf("stable-down pass emitted again: %d lines", len(got))
	}
	// back up: engine.up (info)
	notifyEngine(c, true)
	events = notifyReadLines(t, eventsPath)
	if len(events) != 2 || events[1]["kind"] != "engine.up" || events[1]["severity"] != "info" {
		t.Fatalf("engine.up line wrong: %v", events)
	}
	// corrupt state file: the next pass re-baselines silently, then flips again
	if err := os.WriteFile(statePath, []byte("garbage\n"), 0o600); err != nil {
		t.Fatalf("seeding corrupt state: %v", err)
	}
	before := len(notifyReadLines(t, eventsPath))
	notifyEngine(c, false)
	if len(notifyReadLines(t, eventsPath)) != before {
		t.Error("corrupt state emitted instead of re-baselining")
	}
	notifyEngine(c, true)
	if len(notifyReadLines(t, eventsPath)) != before+1 {
		t.Error("flip after re-baseline did not emit")
	}
}

func TestNotifyEngineGateClosed(t *testing.T) {
	// gate closed: NOT even the state file — an unconfigured machine grows
	// nothing under the state dir from this tracker (parity harnesses hash
	// every file there; the gate is what keeps a Go-only watcher identical).
	c, _ := notifyCfg(t)
	notifyEngine(c, true)
	notifyEngine(c, false)
	if _, err := os.Stat(notifyEngineStatePath(c)); err == nil {
		t.Error("gated tracker wrote engine.state anyway")
	}
	if _, err := os.Stat(filepath.Join(c.LCState, "events.log")); err == nil {
		t.Error("gated tracker wrote events.log anyway")
	}
}

func TestNotifyTailSkipsCorrupt(t *testing.T) {
	c, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	path := filepath.Join(c.LCState, "events.log")
	// absent file: the not-yet-eventful state, not an error
	events, skipped, err := notifyTail(c, 10)
	if err != nil || events != nil || skipped != 0 {
		t.Fatalf("tail of absent file: events=%v skipped=%d err=%v", events, skipped, err)
	}
	lines := []string{
		`{"ts":"2026-12-17T00:00:00Z","kind":"task.done","severity":"info","project":"a","task":"","title":"one","detail":"","source":"watch"}`,
		`{"ts":"2026-12-17T00:00:01Z","kind":"session.stalled","sev`,
		`{"ts":"2026-12-17T00:00:02Z","kind":"engine.up","severity":"info","project":"*","task":"","title":"two","detail":"","source":"watch"}`,
	}
	if err := os.MkdirAll(c.LCState, 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("seeding stream: %v", err)
	}
	events, skipped, err = notifyTail(c, 10)
	if err != nil {
		t.Fatalf("tail: %v", err)
	}
	if skipped != 1 {
		t.Errorf("corrupt lines skipped: want 1, got %d", skipped)
	}
	if len(events) != 2 || events[0].Kind != "task.done" || events[1].Kind != "engine.up" {
		t.Errorf("tail order/contents wrong: %+v", events)
	}
	// window: only the newest line, corrupt tail never reached
	events, _, err = notifyTail(c, 1)
	if err != nil || len(events) != 1 || events[0].Kind != "engine.up" {
		t.Errorf("tail -n 1 wrong: %+v err=%v", events, err)
	}
}

func TestNotifyMarkerFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".agenty-done")
	if err := os.WriteFile(path, []byte("done=1\nlast_task=LOCA-999\nreason=queue exhausted\n"), 0o644); err != nil {
		t.Fatalf("seeding marker: %v", err)
	}
	task, reason := notifyMarkerFields(path)
	if task != "LOCA-999" || reason != "queue exhausted" {
		t.Errorf("marker fields: got (%q, %q)", task, reason)
	}
	// last_task=none means "nothing named" — the event carries no task id
	if err := os.WriteFile(path, []byte("last_task=none\n"), 0o644); err != nil {
		t.Fatalf("rewriting marker: %v", err)
	}
	task, _ = notifyMarkerFields(path)
	if task != "" {
		t.Errorf("last_task=none should read as no task, got %q", task)
	}
	// absent marker: empty strings, and notifyMarkerFields never fails the caller
	task, reason = notifyMarkerFields(filepath.Join(dir, "nope"))
	if task != "" || reason != "" {
		t.Errorf("absent marker: got (%q, %q)", task, reason)
	}
}

func TestNotifyEvGuards(t *testing.T) {
	// The daemon helper: quiet (--status) and dry runs emit nothing; a live
	// gated run emits one line. The error is dropped by design — a broken
	// stream must never break the decision that found the event.
	c, confDir := notifyCfg(t)
	notifyOpenGate(t, confDir)
	path := filepath.Join(c.LCState, "events.log")
	quiet := &watcher{cfg: c, quiet: 1}
	quiet.notifyEv("task.done", "p", "LOCA-1", "t", "d")
	dry := &watcher{cfg: c, dry: 1}
	dry.notifyEv("task.done", "p", "LOCA-1", "t", "d")
	if _, err := os.Stat(path); err == nil {
		t.Error("quiet/dry run emitted to the stream")
	}
	live := &watcher{cfg: c}
	live.notifyEv("task.blocked", "p", "LOCA-1", "t", "d")
	events := notifyReadLines(t, path)
	if len(events) != 1 || events[0]["kind"] != "task.blocked" || events[0]["severity"] != "critical" ||
		events[0]["project"] != "p" || events[0]["task"] != "LOCA-1" || events[0]["source"] != "watch" {
		t.Fatalf("live emit line wrong: %v", events)
	}
}

// TestNotifyFilterKinds pins the LOCA-126 filter parse: empty parts drop, an
// empty filter yields nil (the channels read that as "every kind"), and a
// stale unknown kind stays in the list instead of breaking the read.
func TestNotifyFilterKinds(t *testing.T) {
	if got := notifyFilterKinds(""); got != nil {
		t.Fatalf("empty filter should yield nil, got %v", got)
	}
	if got := notifyFilterKinds("  ,, , "); got != nil {
		t.Fatalf("whitespace-only filter should yield nil, got %v", got)
	}
	got := notifyFilterKinds(" task.blocked, engine.down ,bogus.kind,")
	want := []string{"task.blocked", "engine.down", "bogus.kind"}
	if len(got) != len(want) {
		t.Fatalf("filter parse wrong: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("filter parse wrong: %v want %v", got, want)
		}
	}
}

// notifyReadLines parses every line of the stream (test helper).
func notifyReadLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, ln := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("stream line not JSON: %q", ln)
		}
		out = append(out, m)
	}
	return out
}
