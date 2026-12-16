package main

// Unit tests for the settings-panel backend (LOCA-30). Run by
// tests/panel.sh (`go test -run Panel ./cmd/agenty/`) as part of the gate.
//
// The load-bearing one is TestPanelConfRoundTrip: it writes panel-edited
// conf text through the REAL watcher parser (applyConf/confValue in
// main.go) — that is the parse-equality proof behind the acceptance
// criterion "agenty watch --status observes the change on its next pass"
// (the watcher re-reads watch.conf on every run; what it reads must be
// exactly what the panel wrote).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPanelConfRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	seed := strings.Join([]string{
		"# seeded watch.conf",
		"WATCH_POLL=20                        # loop interval (seconds)",
		"WATCH_ROTATE_COOLDOWN=60             # min seconds between rotations",
		"WATCH_SCAN_DIRS=\"$HOME/work/alpha $HOME/work/beta\"   # dirs scanned",
		"WATCH_PRIORITY=\"alpha=10 beta=5\"",
		"WATCH_MAX_SESSIONS=auto              # auto | <int>",
		"",
	}, "\n")

	path := filepath.Join(t.TempDir(), "watch.conf")
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := readConfLines(path)
	if err != nil {
		t.Fatal(err)
	}

	// change an int knob — the inline comment must survive
	lines, changed, err := setConfValue(lines, "WATCH_POLL", "25")
	if err != nil || !changed {
		t.Fatalf("setConfValue WATCH_POLL: changed=%v err=%v", changed, err)
	}
	// change a spaced (quoted) value
	newDirs := home + "/work/alpha " + home + "/work/gamma"
	lines, changed, err = setConfValue(lines, "WATCH_SCAN_DIRS", newDirs)
	if err != nil || !changed {
		t.Fatalf("setConfValue WATCH_SCAN_DIRS: changed=%v err=%v", changed, err)
	}
	lines, changed, err = setConfValue(lines, "WATCH_PRIORITY", "alpha=9 beta=5")
	if err != nil || !changed {
		t.Fatalf("setConfValue WATCH_PRIORITY: changed=%v err=%v", changed, err)
	}

	rendered := renderConfLines(lines)
	if !strings.Contains(rendered, "# loop interval (seconds)") {
		t.Errorf("inline comment not preserved:\n%s", rendered)
	}
	if !strings.Contains(rendered, "WATCH_POLL=25") {
		t.Errorf("WATCH_POLL not rewritten:\n%s", rendered)
	}

	// THE watcher-parse equality proof: applyConf (the real parser, the one
	// loadCfg runs on every watcher invocation) must see exactly the edited
	// values.
	var c cfg
	applyConf(&c, rendered)
	if c.Poll != 25 {
		t.Errorf("watcher parses WATCH_POLL=%d, want 25", c.Poll)
	}
	if c.ScanDirs != newDirs {
		t.Errorf("watcher parses WATCH_SCAN_DIRS=%q, want %q", c.ScanDirs, newDirs)
	}
	if c.Priority != "alpha=9 beta=5" {
		t.Errorf("watcher parses WATCH_PRIORITY=%q", c.Priority)
	}
	if c.RotateCooldown != 60 || c.MaxSessions != "auto" {
		t.Errorf("untouched knobs drifted: cooldown=%d max=%q", c.RotateCooldown, c.MaxSessions)
	}

	// idempotence: re-applying the same values changes nothing
	lines2, changed2, err := setConfValue(lines, "WATCH_POLL", "25")
	if err != nil || changed2 || len(lines2) != len(lines) {
		t.Fatalf("re-setting an unchanged value must be a no-op: changed=%v err=%v", changed2, err)
	}
	// and the UI's read→write echo is a no-op too: sending back the parsed
	// value of an unchanged knob must not rewrite the file
	_, changed3, err := setConfValue(lines, "WATCH_MAX_SESSIONS", "auto")
	if err != nil || changed3 {
		t.Fatalf("echoing a parsed value must be a no-op: changed=%v err=%v", changed3, err)
	}

	// a value that appends a missing catalog key still parses
	lines4, changed4, err := setConfValue(lines, "WATCH_STALL_MIN", "130")
	if err != nil || !changed4 {
		t.Fatalf("append path: changed=%v err=%v", changed4, err)
	}
	var c2 cfg
	applyConf(&c2, renderConfLines(lines4))
	if c2.StallMin != 130 {
		t.Errorf("appended key not parsed by the watcher: StallMin=%d", c2.StallMin)
	}
}

func TestPanelQuoting(t *testing.T) {
	cases := []struct {
		in   string
		want string
		err  bool
	}{
		{"20", "20", false},
		{"", `""`, false}, // LOCA-91: empty is quoted so a cleared key round-trips
		{"/home/i/work/agenty", "/home/i/work/agenty", false},
		{"alpha beta", `"alpha beta"`, false},
		{"$HOME/work x", `"$HOME/work x"`, false},
		{"it's here", `'it's here'`, false},
		{`both " and '`, "", true},
		{"line\nbreak", "", true},
	}
	for _, tc := range cases {
		got, err := renderConfValue(tc.in)
		if tc.err {
			if err == nil {
				t.Errorf("renderConfValue(%q): want error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("renderConfValue(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestPanelKnobValidation(t *testing.T) {
	if err := validateKnobValue("WATCH_POLL", "int", "25"); err != nil {
		t.Errorf("int accept: %v", err)
	}
	if err := validateKnobValue("WATCH_POLL", "int", "abc"); err == nil {
		t.Errorf("int reject: want error")
	}
	if err := validateKnobValue("WATCH_MAX_SESSIONS", "autoInt", "auto"); err != nil {
		t.Errorf("autoInt accept auto: %v", err)
	}
	if err := validateKnobValue("WATCH_MAX_SESSIONS", "autoInt", "4"); err != nil {
		t.Errorf("autoInt accept int: %v", err)
	}
	if err := validateKnobValue("WATCH_MAX_SESSIONS", "autoInt", "x"); err == nil {
		t.Errorf("autoInt reject: want error")
	}
	// error text must not echo the submitted value (it could be secret material)
	err := validateKnobValue("WATCH_POLL", "int", "FAKE-SECRET-VALUE")
	if err != nil && strings.Contains(err.Error(), "FAKE-SECRET-VALUE") {
		t.Errorf("validation error echoed the value: %v", err)
	}
}

func TestPanelSecretMask(t *testing.T) {
	for key, want := range map[string]bool{
		"PACA_API_KEY":   true,
		"DOOP_TOKEN":     true,
		"Authorization":  true,
		"MY_SECRET":      true,
		"PACA_API_URL":   false,
		"PACA_AGENT_ID":  false,
		"command":        false,
		"url":            false,
		"SVG_BRIDGE_URL": false,
	} {
		if got := secretKeyName(key); got != want {
			t.Errorf("secretKeyName(%q) = %v, want %v", key, got, want)
		}
	}

	doc := map[string]any{"mcpServers": map[string]any{
		"paca": map[string]any{
			"command": "paca",
			"env": map[string]any{
				"PACA_API_KEY": "FAKE-SECRET-KEY-9x",
				"PACA_API_URL": "http://127.0.0.1:8002",
			},
		},
		"doop": map[string]any{
			"type":    "http",
			"headers": map[string]any{"Authorization": "Bearer FAKE-DOOP-TOKEN-7z"},
		},
	}}
	masked, paths := maskMCP(doc)
	ms := masked["mcpServers"].(map[string]any)
	if got := ms["paca"].(map[string]any)["env"].(map[string]any)["PACA_API_KEY"]; got != secretMask {
		t.Errorf("env secret not masked: %v", got)
	}
	if got := ms["paca"].(map[string]any)["env"].(map[string]any)["PACA_API_URL"]; got != "http://127.0.0.1:8002" {
		t.Errorf("non-secret env value altered: %v", got)
	}
	if got := ms["doop"].(map[string]any)["headers"].(map[string]any)["Authorization"]; got != secretMask {
		t.Errorf("header secret not masked: %v", got)
	}
	if len(paths) != 2 {
		t.Errorf("masked_paths = %v, want 2 entries", paths)
	}
	// the original document must be untouched by masking
	if doc["mcpServers"].(map[string]any)["paca"].(map[string]any)["env"].(map[string]any)["PACA_API_KEY"] != "FAKE-SECRET-KEY-9x" {
		t.Errorf("maskMCP mutated the source document")
	}

	// merge: sentinel preserves, new value rotates, absent server is removed
	sub := map[string]any{"servers": map[string]any{
		"paca": map[string]any{
			"command": "paca",
			"env": map[string]any{
				"PACA_API_KEY": secretMask,
				"PACA_API_URL": "http://127.0.0.1:8002",
			},
		},
	}}
	merged, changed, err := mergeMCP(doc, sub)
	if err != nil || !changed {
		t.Fatalf("mergeMCP: changed=%v err=%v", changed, err)
	}
	msMerged := merged["mcpServers"].(map[string]any)
	if got := msMerged["paca"].(map[string]any)["env"].(map[string]any)["PACA_API_KEY"]; got != "FAKE-SECRET-KEY-9x" {
		t.Errorf("sentinel did not preserve the stored secret: %v", got)
	}
	if _, ok := msMerged["doop"]; ok {
		t.Errorf("server absent from the submission must be removed")
	}
	// an unchanged merge reports changed=false (the no-write path)
	same, _ := json.Marshal(sub["servers"])
	var reSubmitted map[string]any
	_ = json.Unmarshal(same, &reSubmitted)
	again, changed2, err := mergeMCP(merged, map[string]any{"servers": reSubmitted})
	if err != nil || changed2 {
		t.Fatalf("unchanged merge must report changed=false: %v %v", changed2, err)
	}
	if _, ok := again["mcpServers"].(map[string]any); !ok {
		t.Errorf("merged doc lost its shape")
	}
}

func TestPanelSessions(t *testing.T) {
	s := newSessionStore()
	tok, exp := s.issue(time.Hour)
	if tok == "" || len(tok) != 64 {
		t.Fatalf("token shape: %q", tok)
	}
	if !s.valid(tok) {
		t.Errorf("fresh token must be valid")
	}
	gotExp, ok := s.expiry(tok)
	if !ok || !gotExp.Equal(exp) {
		t.Errorf("expiry mismatch: %v vs %v", gotExp, exp)
	}
	if s.valid("") || s.valid("nope") {
		t.Errorf("invalid tokens must not validate")
	}
	// LOCA-32: the constant-time scan must not cross-contaminate — dropping
	// one token leaves the other valid, and a second token validates.
	tok2, _ := s.issue(time.Hour)
	if !s.valid(tok2) {
		t.Errorf("second token must be valid")
	}
	s.drop(tok2)
	if s.valid(tok2) || !s.valid(tok) {
		t.Errorf("dropping one token must leave the other valid")
	}
	s.drop(tok)
	if s.valid(tok) {
		t.Errorf("dropped token must not validate")
	}
	if !expiredAt(exp.Add(-time.Second), exp) {
		t.Errorf("now < expiry must be expired=false inverted case")
	}
	if expiredAt(exp.Add(time.Second), exp) {
		t.Errorf("now > expiry must be expired")
	}
	if expiredAt(exp, exp) == false {
		t.Errorf("exact expiry boundary must count as expired")
	}
}

func TestPanelBackupNaming(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watch.conf")
	b1 := uniqueBackupPath(path)
	if !strings.HasPrefix(b1, path+backupTag) {
		t.Errorf("backup name %q lacks the %q tag", b1, backupTag)
	}
	if err := os.WriteFile(b1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b2 := uniqueBackupPath(path)
	if b2 == b1 || !strings.HasSuffix(b2, "-2") {
		t.Errorf("collision suffix missing: %q vs %q", b1, b2)
	}
}

// LOCA-32: the non-loopback bind guard's two pure predicates — loopback
// classification and the env opt-in parser — pinned without a process launch
// (the launch-level behavior is pinned by tests/panel.sh).
func TestPanelBindGuard(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1":    true,
		"127.5.6.7":    true,
		"::1":          true,
		"localhost":    true,
		"0.0.0.0":      false,
		"::":           false,
		"10.0.0.5":     false,
		"192.168.1.10": false,
		"169.254.1.1":  false,
		"":             false,
		"example.com":  false,
		"127":          false,
		"LOCALHOST":    true, // EqualFold on the name only; IPs are unambiguous
	} {
		if got := isLoopbackBind(host); got != want {
			t.Errorf("isLoopbackBind(%q) = %v, want %v", host, got, want)
		}
	}
	for val, want := range map[string]bool{
		"1":      true,
		"true":   true,
		"TRUE":   true,
		" true ": true,
		"0":      false,
		"false":  false,
		"yes":    false, // strict fail-closed: only 1/true count
		"2":      false,
		"":       false,
	} {
		if got := nonLoopbackOptIn(val); got != want {
			t.Errorf("nonLoopbackOptIn(%q) = %v, want %v", val, got, want)
		}
	}
}

// ---------------------------------------------------------------------------
// LOCA-100 — the terminal voice of `agenty panel` (docs/PLAN-cli-ux-guidance.md
// §3.5; doop canvas "agenty — settings panel", page "CLI UX (LOCA-97)", frame
// 29's treatment on the panel's localhost face). The start card, the
// bind-warning card and the help are pure renderers, so the rules pin here:
// the guidance carries the openable URL with its port, the sign-in model and
// how to stop; the warning names the exposure and the config-level ways to
// narrow it (the panel has no --local/--network flags); no terminal copy
// carries a policy name or a LOCA reference. The journal side — the technical
// bind WARNING and the listening logf line — is pinned by tests/panel.sh and
// stays byte-identical. Run by tests/smoke.sh as -run 'TestPanelVoice' (and
// by the -run Panel unit pass above).
// ---------------------------------------------------------------------------

// TestPanelVoiceOpenURL — the guidance line a person acts on: the URL with
// its port. The panel face has no TLS pair, so the scheme is always http; a
// wildcard or loopback bind hands back localhost (the machine the person is
// sitting at); a named address appears as itself.
func TestPanelVoiceOpenURL(t *testing.T) {
	cases := []struct {
		bind string
		port int
		want string
	}{
		{"127.0.0.1", 8420, "http://localhost:8420"},
		{"localhost", 9001, "http://localhost:9001"},
		{"::", 8420, "http://localhost:8420"},
		{"0.0.0.0", 8420, "http://localhost:8420"},
		{"192.168.1.50", 8420, "http://192.168.1.50:8420"},
	}
	for _, c := range cases {
		if got := panelOpenURL(c.bind, c.port); got != c.want {
			t.Errorf("panelOpenURL(%q, %d) = %q, want %q", c.bind, c.port, got, c.want)
		}
	}
}

// TestPanelVoiceStartupCard — frame 29's treatment on the panel face: the
// banner, the status line, the guidance block (URL with port, sign-in model,
// Ctrl-C) and the --verbose hint. A non-loopback bind joins the exposure
// warning; the internal start-up detail stays off the card until --verbose
// asks for it.
func TestPanelVoiceStartupCard(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	t.Cleanup(func() { SetVerbose(false) })

	card := panelStartupCard("127.0.0.1", 8420, nil)
	for _, want := range []string{
		"agenty · local agent framework", // the banner (R3)
		"agenty panel is up.",            // the status line
		"http://localhost:8420",          // the URL with its port (R2)
		"Sign in with your machine account — the user you log in with on this machine.",
		"Press Ctrl-C to stop.",
		"run with --verbose for the start-up detail",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("start card missing %q:\n%s", want, card)
		}
	}
	// No internal register on the terminal copy (R1).
	for _, banned := range []string{
		"LOCA", "policy", "fail closed", "fail-closed", "CLEARTXT",
		"WARNING: binding", "listening on", "oracle",
	} {
		if strings.Contains(card, banned) {
			t.Errorf("start card carries internal register %q:\n%s", banned, card)
		}
	}

	// A loopback bind gets no warning — the card is the guidance alone.
	if strings.Contains(card, "reachable from other machines") {
		t.Errorf("loopback start card must not warn:\n%s", card)
	}

	// The internal detail stays behind --verbose.
	detail := []string{"settings from cli; session TTL 480m"}
	SetVerbose(false)
	if c := panelStartupCard("127.0.0.1", 8420, detail); strings.Contains(c, "settings from cli") {
		t.Errorf("detail reached the card without --verbose:\n%s", c)
	}
	SetVerbose(true)
	if c := panelStartupCard("127.0.0.1", 8420, detail); !strings.Contains(c, "settings from cli") {
		t.Errorf("--verbose did not surface the detail:\n%s", c)
	}

	// On a terminal the card carries the brand colour (R4's positive side).
	withGate(t, true, "", "xterm-256color")
	if c := panelStartupCard("127.0.0.1", 8420, nil); !strings.Contains(c, "\033[") {
		t.Errorf("start card carried no colour on a terminal: %q", c)
	}
}

// TestPanelVoiceWarningCard — the exposure warning in the person's voice:
// what is exposed (the port and the interface wording, in plain words), and
// the config-level ways to narrow it — no policy names, no mechanism history,
// no task references. The panel's narrowing story is its knobs, not flags.
func TestPanelVoiceWarningCard(t *testing.T) {
	withGate(t, false, "", "xterm-256color")

	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		if got := panelBindWarningCard(host, 8420); got != "" {
			t.Errorf("loopback %q must not warn: %q", host, got)
		}
	}

	w := panelBindWarningCard("0.0.0.0", 8420)
	for _, want := range []string{
		"reachable from other machines",
		"port 8420",
		"every network interface",
		"try to sign in",
		"PANEL_BIND=127.0.0.1",
		"PANEL_ALLOW_NON_LOOPBACK",
		"this machine only",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("warning missing %q: %q", want, w)
		}
	}
	for _, banned := range []string{
		"LOCA", "policy", "fail closed", "fail-closed", "CLEARTXT",
		"WARNING: binding", "oracle",
	} {
		if strings.Contains(w, banned) {
			t.Errorf("warning carries internal register %q: %q", banned, w)
		}
	}

	// A named address: the warning names that address and the port.
	wnamed := panelBindWarningCard("192.168.1.50", 9001)
	for _, want := range []string{"192.168.1.50", "9001", "PANEL_BIND=127.0.0.1"} {
		if !strings.Contains(wnamed, want) {
			t.Errorf("named-address warning missing %q: %q", want, wnamed)
		}
	}
}

// TestPanelVoiceUsage — the help leads with what the command does and how to
// open it, then the flags, then the knobs. No LOCA references, no policy
// names, no story history.
func TestPanelVoiceUsage(t *testing.T) {
	for _, banned := range []string{
		"LOCA", "policy", "fail closed", "fail-closed", "oracle", "CLEARTXT",
		"WARNING: binding",
	} {
		if strings.Contains(panelUsage, banned) {
			t.Errorf("help carries internal register %q", banned)
		}
	}
	for _, want := range []string{
		"the settings panel for agenty",
		"http://localhost:8420",
		"machine account",
		"--verbose",
		"PANEL_PORT",
		"PANEL_BIND",
		"PANEL_SESSION_MINUTES",
		"PANEL_ALLOW_NON_LOOPBACK",
		"8420",
		"127.0.0.1",
	} {
		if !strings.Contains(panelUsage, want) {
			t.Errorf("help missing %q", want)
		}
	}
}
