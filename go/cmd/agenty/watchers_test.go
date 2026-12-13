package main

// Unit tests for the custom-watchers engine (LOCA-54, PLAN-custom-watchers
// §3–4): the definition parser, the name/schedule validators (the one
// validator the authoring faces share), due/next-occurrence computation,
// the state-file reader and the session-name derivation. The runtime paths
// (check-due, spawn, guards) are exercised hermetically in tests/smoke.sh.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func cwT(y int, m time.Month, d, hh, mm int) int64 {
	return time.Date(y, m, d, hh, mm, 0, 0, time.Local).Unix()
}

func TestCWValidateName(t *testing.T) {
	// slug ^[a-z0-9][a-z0-9-]{1,62}$ — min length 2, max 63.
	for _, ok := range []string{"ab", "nightly-digest", "a1", "ok--name", "disk-audit2", strings.Repeat("a", 63)} {
		if r := cwValidateName(ok); r != "" {
			t.Errorf("name %q: want valid, got %q", ok, r)
		}
	}
	for _, bad := range []string{
		"", "a", "A", "Bad", "9x-lead-ok", // hmm: first char IS alnum here — must pass
		"-lead", "_under", "with space", "with.dot", "Ünicode",
		strings.Repeat("a", 64),
		"task-rotation", "maintenance", "watchers",
	} {
		if bad == "9x-lead-ok" {
			if r := cwValidateName(bad); r != "" {
				t.Errorf("name %q: want valid, got %q", bad, r)
			}
			continue
		}
		if r := cwValidateName(bad); r == "" {
			t.Errorf("name %q: want refusal, got valid", bad)
		}
	}
	// reserved names are refused with the reserved reason the faces print.
	if r := cwValidateName("task-rotation"); !strings.Contains(r, "reserved") {
		t.Errorf("reserved name: want 'reserved' in reason, got %q", r)
	}
}

func TestCWParseSchedule(t *testing.T) {
	type want struct {
		kind string
		secs int64
		hh   int
		mm   int
		day  string
	}
	cases := []struct {
		spec string
		w    want
	}{
		{"30m", want{kind: "duration", secs: 1800}},
		{"6h", want{kind: "duration", secs: 21600}},
		{"2d", want{kind: "duration", secs: 172800}},
		{"1m", want{kind: "duration", secs: 60}},
		{"daily 04:00", want{kind: "daily", hh: 4, mm: 0}},
		{"daily 00:00", want{kind: "daily", hh: 0, mm: 0}},
		{"daily 23:59", want{kind: "daily", hh: 23, mm: 59}},
		{"weekly Mon 08:00", want{kind: "weekly", day: "Mon", hh: 8, mm: 0}},
		{"weekly SUN 22:15", want{kind: "weekly", day: "Sun", hh: 22, mm: 15}},
		{"weekly Saturday 07:30", want{kind: "weekly", day: "Sat", hh: 7, mm: 30}},
	}
	for _, c := range cases {
		s, reason := cwParseSchedule(c.spec)
		if reason != "" {
			t.Errorf("schedule %q: want valid, got %q", c.spec, reason)
			continue
		}
		if s.kind != c.w.kind || s.secs != c.w.secs || s.hh != c.w.hh || s.mm != c.w.mm || s.day != c.w.day {
			t.Errorf("schedule %q: parsed %+v, want %+v", c.spec, s, c.w)
		}
	}
	for _, bad := range []string{
		"", "30x", "0m", "06h", "1.5h", "m30", "daily", "daily 04:00:00",
		"daily 24:00", "daily 04:60", "daily 4:00", "weekly", "weekly Mon",
		"weekly Xray 08:00", "weekly Mondayy 08:00", "hourly 04:00",
		"every 30m", "DAILY 04:00", "  ",
	} {
		if _, reason := cwParseSchedule(bad); reason == "" {
			t.Errorf("schedule %q: want refusal, got valid", bad)
		}
	}
}

func TestCWDueAndNext(t *testing.T) {
	dur, _ := cwParseSchedule("6h")
	// duration: due once now >= anchor + secs (first fire = created + secs).
	if cwDueNow(dur, cwT(2026, 12, 12, 8, 0), cwT(2026, 12, 12, 13, 59)) {
		t.Error("duration: not due one second early")
	}
	if !cwDueNow(dur, cwT(2026, 12, 12, 8, 0), cwT(2026, 12, 12, 14, 0)) {
		t.Error("duration: due at anchor+secs")
	}
	// daily: the most recent occurrence at/before now must be AFTER the anchor.
	daily, _ := cwParseSchedule("daily 04:00")
	today04 := cwT(2026, 12, 12, 4, 0)
	now5 := cwT(2026, 12, 12, 5, 0)
	if cwDueNow(daily, today04, now5) {
		t.Error("daily: ran at 04:00 today must not be due again at 05:00")
	}
	if !cwDueNow(daily, cwT(2026, 12, 11, 20, 0), now5) {
		t.Error("daily: last run yesterday 20:00 must be due at today 05:00")
	}
	// first fire: added 14:00 with daily 04:00 → tomorrow 04:00, not today.
	added14 := cwT(2026, 12, 12, 14, 0)
	if cwDueNow(daily, added14, now5) {
		t.Error("daily: a watcher added at 14:00 must not fire at 05:00 the same 'today' chain")
	}
	next := cwNextAfter(daily, now5)
	if want := cwT(2026, 12, 13, 4, 0); next != want {
		t.Errorf("daily next after 05:00 = %s, want %s",
			time.Unix(next, 0).Format(time.RFC3339), time.Unix(want, 0).Format(time.RFC3339))
	}
	// weekly: next occurrence strictly after t, walking whole days.
	wk, _ := cwParseSchedule("weekly Mon 08:00")
	wed := cwT(2026, 12, 9, 12, 0) // a Wednesday
	nextMon := cwNextAfter(wk, wed)
	if got := time.Unix(nextMon, 0); got.Format("Mon 15:04") != "Mon 08:00" || got.Before(time.Unix(wed, 0)) {
		t.Errorf("weekly next: got %s, want the next Monday 08:00 after Dec 9", got.Format(time.RFC3339))
	}
	// duration next = anchor + secs.
	if n := cwNextAfter(dur, cwT(2026, 12, 12, 8, 0)); n != cwT(2026, 12, 12, 14, 0) {
		t.Error("duration next: want anchor+6h")
	}
}

func TestCWSessionName(t *testing.T) {
	got := cwSessionName("nightly-digest", 1733990000)
	if got != "agcw-nightly-digest-1733990000" {
		t.Errorf("session name = %q", got)
	}
	// The rotation watcher adopts tmux sessions named ag-* / lc-* whose dir
	// carries a .agenty-session marker. The custom namespace must NOT match
	// either adoption prefix, or a custom session inside a scanned repo would
	// be adopted as a project session (PLAN §11 risk 1).
	if strings.HasPrefix(got, "ag-") || strings.HasPrefix(got, "lc-") {
		t.Errorf("custom session name %q collides with a rotation adoption prefix", got)
	}
}

func TestCWLoadDefs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	home := os.Getenv("HOME")
	write("nightly.conf", "ENABLED=1\nSCHEDULE=daily 04:00\nDIR="+filepath.Join(home, "work")+"\n# comment\n")
	write("nightly.prompt.md", "do the nightly thing\n")
	write("off.conf", "ENABLED=0\nSCHEDULE=30m\nDIR=/tmp\n")
	write("badsched.conf", "SCHEDULE=30x\nDIR=/tmp\n")
	write("nodir.conf", "SCHEDULE=6h\nDIR=relative/path\n")
	write("nosched.conf", "DIR=/tmp\n")
	write("quoted.conf", "SCHEDULE=\"6h\"   # trailing comment\nDIR=\"$HOME/work/quoted\"\nUNKNOWN_KEY=ignored\n")
	write("prompt-override.conf", "SCHEDULE=6h\nDIR=/tmp\nPROMPT=custom.txt\n")

	defs := cwLoadDefs(dir)
	byName := map[string]cwDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	if len(defs) != 7 {
		t.Fatalf("want 7 definitions, got %d", len(defs))
	}
	// sorted by name
	for i := 1; i < len(defs); i++ {
		if defs[i-1].Name >= defs[i].Name {
			t.Fatalf("definitions not sorted: %s before %s", defs[i-1].Name, defs[i].Name)
		}
	}
	n := byName["nightly"]
	if n.Invalid != "" || !n.Enabled || n.Schedule != "daily 04:00" || n.RetryMin != 30 || n.MaxLive != 1 || n.TimeoutMin != 0 {
		t.Errorf("nightly: %+v", n)
	}
	if want := filepath.Join(dir, "nightly.prompt.md"); n.Prompt != want {
		t.Errorf("nightly prompt = %q, want %q", n.Prompt, want)
	}
	if byName["off"].Enabled {
		t.Error("off.conf: ENABLED=0 must disable")
	}
	for _, bad := range []string{"badsched", "nodir", "nosched"} {
		if byName[bad].Invalid == "" {
			t.Errorf("%s: want invalid, got loaded", bad)
		}
	}
	q := byName["quoted"]
	if q.Invalid != "" || q.Schedule != "6h" || q.Dir != filepath.Join(home, "work/quoted") {
		t.Errorf("quoted: %+v", q)
	}
	p := byName["prompt-override"]
	if p.Invalid != "" {
		t.Errorf("prompt-override: %+v", p)
	}
	if want := filepath.Join(dir, "custom.txt"); p.Prompt != want {
		t.Errorf("prompt-override PROMPT = %q, want %q", p.Prompt, want)
	}
	// a reserved name as a FILE STEMS is refused at load
	write("task-rotation.conf", "SCHEDULE=6h\nDIR=/tmp\n")
	defs = cwLoadDefs(dir)
	found := false
	for _, d := range defs {
		if d.Name == "task-rotation" {
			found = true
			if d.Invalid == "" || !strings.Contains(d.Invalid, "reserved") {
				t.Errorf("task-rotation.conf: want reserved refusal, got %+v", d)
			}
		}
	}
	if !found {
		t.Error("task-rotation.conf disappeared from the load")
	}
}

func TestCWReadState(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.json")
	if err := os.WriteFile(p, []byte(`{"created": "100", "last_run": 250, "session": "agcw-x-250", "error": "engine unreachable"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st := cwReadState(p)
	if st.Created != 100 || st.LastRun != 250 || st.Session != "agcw-x-250" || st.Error != "engine unreachable" {
		t.Errorf("state = %+v", st)
	}
	// missing file → zero state, no error (list/status render "never")
	if st2 := cwReadState(filepath.Join(dir, "nope.json")); st2 != (cwState{}) {
		t.Errorf("missing state = %+v", st2)
	}
	// garbage → zero state
	p2 := filepath.Join(dir, "bad.json")
	os.WriteFile(p2, []byte("{not json"), 0o644)
	if st3 := cwReadState(p2); st3 != (cwState{}) {
		t.Errorf("garbage state = %+v", st3)
	}
}

func TestCWFmtAgo(t *testing.T) {
	now := cwT(2026, 12, 12, 12, 0)
	if got := cwFmtAgo(0, now); got != "never" {
		t.Errorf("zero = %q, want never", got)
	}
	// 30 minutes ago → minutes ago
	if got := cwFmtAgo(now-1800, now); got != "30m ago" {
		t.Errorf("30m = %q", got)
	}
	// same calendar day, older than an hour → "today HH:MM"
	if got := cwFmtAgo(cwT(2026, 12, 12, 4, 0), now); got != "today 04:00" {
		t.Errorf("same day = %q, want 'today 04:00'", got)
	}
	// two days ago → dated
	if got := cwFmtAgo(cwT(2026, 12, 10, 8, 0), now); got != "Dec 10 08:00" {
		t.Errorf("dated = %q, want 'Dec 10 08:00'", got)
	}
	// last year → dated with the year
	if got := cwFmtAgo(cwT(2025, 12, 10, 8, 0), now); got != "Dec 10 2025 08:00" {
		t.Errorf("year = %q, want 'Dec 10 2025 08:00'", got)
	}
}

func TestCWFmtUntil(t *testing.T) {
	now := cwT(2026, 12, 12, 12, 0)
	if got := cwFmtUntil(now + 4*3600, now); got != "in 4h" {
		t.Errorf("4h = %q, want 'in 4h'", got)
	}
	if got := cwFmtUntil(now + 1800, now); got != "in 30m" {
		t.Errorf("30m = %q, want 'in 30m'", got)
	}
	if got := cwFmtUntil(cwT(2026, 12, 15, 8, 0), now); got != "Dec 15 08:00" {
		t.Errorf("dated = %q, want 'Dec 15 08:00'", got)
	}
	if got := cwFmtUntil(now - 60, now); got != "now" {
		t.Errorf("past = %q, want 'now'", got)
	}
}

// TestCWMarkerNamespace pins the PLAN §11 risk-1 acceptance criterion: the
// rotation watcher's marker scan (discoverMarkers) must NEVER adopt a custom
// watcher's marker — .agenty-custom-<name> files are invisible to the find
// patterns (.agenty-session / .local-claude-session, LOCA-14 transitional),
// so a custom spawn
// inside a scanned repo cannot be mistaken for a project session.
func TestCWMarkerNamespace(t *testing.T) {
	dir := t.TempDir()
	projA := filepath.Join(dir, "proj-a")
	projB := filepath.Join(dir, "proj-b")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(projA, ".agenty-session"), []byte("session=x\n"), 0o644)
	os.WriteFile(filepath.Join(projB, ".agenty-custom-nightly"), []byte("session=agcw-nightly-1\n"), 0o644)
	w := newWatcher(cfg{ScanDirs: dir})
	out := w.discoverMarkers()
	found := false
	for _, p := range out {
		if p == filepath.Join(projA, ".agenty-session") {
			found = true
		}
		if strings.Contains(p, ".agenty-custom-") {
			t.Errorf("rotation scan adopted a custom-watchers marker %q (PLAN §11 risk 1)", p)
		}
	}
	if !found {
		t.Errorf("rotation scan missed the .agenty-session marker: %v", out)
	}
}
