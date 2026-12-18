package main

// Go unit tests for the `agenty ui` internals (LOCA-87): settings
// precedence, TLS-pair validation and the bind guard's pure decision. Run
// with `go test -run Ui` (tests/ui.sh runs them as part of the suite).

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearUIEnv blanks every ui knob in the process env for the duration of a
// test (t.Setenv restores the originals at cleanup). The resolver ignores
// empty env values, so a blanked knob reads as unset.
func clearUIEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"UI_PORT", "UI_BIND", "UI_SESSION_MINUTES",
		"UI_TLS_CERT", "UI_TLS_KEY", "UI_ALLOW_INSECURE",
	} {
		t.Setenv(k, "")
	}
}

func TestUiSettingsDefaults(t *testing.T) {
	clearUIEnv(t)
	s, err := resolveUISettings(t.TempDir())
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.port != 8421 || s.bind != "0.0.0.0" || s.sessionMinutes != 480 {
		t.Errorf("defaults wrong: %+v", s)
	}
	if s.source != "default" {
		t.Errorf("source = %q, want default", s.source)
	}
	if s.tlsCert != "" || s.tlsKey != "" || s.allowInsecure != "" {
		t.Errorf("TLS/opt-in knobs must stay unset: %+v", s)
	}
}

func TestUiSettingsPrecedence(t *testing.T) {
	clearUIEnv(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "ui.conf")

	// env alone beats the default
	t.Setenv("UI_PORT", "9001")
	t.Setenv("UI_BIND", "192.168.7.7")
	s, err := resolveUISettings(dir)
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.port != 9001 || s.bind != "192.168.7.7" || s.source != "env" {
		t.Errorf("env should beat default: %+v", s)
	}

	// the file beats the env (watch.conf's contract)
	if err := os.WriteFile(conf, []byte("UI_PORT=9002\nUI_BIND=127.0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = resolveUISettings(dir)
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.port != 9002 || s.bind != "127.0.0.1" || s.source != "ui.conf" {
		t.Errorf("ui.conf should beat env: %+v", s)
	}

	// a knob absent from the file keeps the env value
	if err := os.WriteFile(conf, []byte("UI_BIND=127.0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = resolveUISettings(dir)
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.port != 9001 {
		t.Errorf("file without UI_PORT must keep the env value, got %d", s.port)
	}
}

func TestUiSettingsInvalidValues(t *testing.T) {
	clearUIEnv(t)
	dir := t.TempDir()
	t.Setenv("UI_PORT", "not-a-port")
	t.Setenv("UI_SESSION_MINUTES", "0")
	s, err := resolveUISettings(dir)
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.port != 8421 || s.sessionMinutes != 480 {
		t.Errorf("invalid values must keep the defaults: %+v", s)
	}

	// comments and blank lines are ignored; the file's keys still apply
	conf := filepath.Join(dir, "ui.conf")
	if err := os.WriteFile(conf, []byte("# seeded\n\nUI_SESSION_MINUTES=60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = resolveUISettings(dir)
	if err != nil {
		t.Fatalf("resolveUISettings: %v", err)
	}
	if s.sessionMinutes != 60 {
		t.Errorf("file knob ignored: %+v", s)
	}
}

func TestUiTLSPair(t *testing.T) {
	clearUIEnv(t)
	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	for _, f := range []string{cert, key} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// neither set → no TLS, no error
	c, k, err := resolveUITLS(uiSettings{})
	if err != nil || c != "" || k != "" {
		t.Errorf("no pair: got (%q,%q,%v), want (\"\",\"\",nil)", c, k, err)
	}

	// half a pair → error naming the missing knob
	_, _, err = resolveUITLS(uiSettings{tlsCert: cert})
	if err == nil || !strings.Contains(err.Error(), "UI_TLS_KEY") {
		t.Errorf("cert only: error must name UI_TLS_KEY, got %v", err)
	}
	_, _, err = resolveUITLS(uiSettings{tlsKey: key})
	if err == nil || !strings.Contains(err.Error(), "UI_TLS_CERT") {
		t.Errorf("key only: error must name UI_TLS_CERT, got %v", err)
	}

	// a configured file that is missing → error naming the path
	_, _, err = resolveUITLS(uiSettings{tlsCert: cert, tlsKey: filepath.Join(dir, "gone.pem")})
	if err == nil || !strings.Contains(err.Error(), "gone.pem") {
		t.Errorf("missing file: error must name the path, got %v", err)
	}

	// a complete pair → the two paths
	c, k, err = resolveUITLS(uiSettings{tlsCert: cert, tlsKey: key})
	if err != nil || c != cert || k != key {
		t.Errorf("complete pair: got (%q,%q,%v)", c, k, err)
	}
}

// TestUiBindWarning — LOCA-96: the bind policy is warn and allow (the
// operator's ask, replacing the LOCA-87 fail-closed refusal). A loopback bind
// gets no warning; EVERY non-loopback bind gets the loud one — never a
// refusal. The warning names the bind, the exposure and the scope-narrowing
// flags; the cleartext line appears only when no TLS pair is configured.
func TestUiBindWarning(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost", "::1", "LOCALHOST"} {
		if got := uiBindWarning(host, false); got != "" {
			t.Errorf("loopback %q must not warn, got %q", host, got)
		}
	}
	w := uiBindWarning("0.0.0.0", false)
	for _, want := range []string{"WARNING", "0.0.0.0", "CLEARTXT", "--local", "--network", "firewall"} {
		if !strings.Contains(w, want) {
			t.Errorf("non-loopback warning missing %q: %q", want, w)
		}
	}
	wtls := uiBindWarning("192.168.1.10", true)
	if !strings.Contains(wtls, "WARNING") || !strings.Contains(wtls, "192.168.1.10") {
		t.Errorf("a TLS non-loopback bind must still warn: %q", wtls)
	}
	if strings.Contains(wtls, "CLEARTXT") {
		t.Errorf("a TLS bind must not carry the cleartext line: %q", wtls)
	}
}

// TestUiParseFlags — LOCA-96's bind-scope flags and LOCA-139's background
// surface in one parse. --local and --network are mutually exclusive;
// --network wants a usable address; -d/--detach mark a background launch;
// --__serve-bg marks the child of one; an unknown option is refused with the
// ui's own wording (the old parse loop's contract, kept).
func TestUiParseFlags(t *testing.T) {
	cases := []struct {
		args  []string
		want  uiCliFlags
		isErr bool
	}{
		{nil, uiCliFlags{}, false},
		{[]string{"--local"}, uiCliFlags{bind: "127.0.0.1"}, false},
		{[]string{"--network", "192.168.1.50"}, uiCliFlags{bind: "192.168.1.50"}, false},
		{[]string{"--network", "localhost"}, uiCliFlags{bind: "localhost"}, false},
		{[]string{"--local", "--network", "192.168.1.50"}, uiCliFlags{}, true},
		{[]string{"--network", "192.168.1.50", "--local"}, uiCliFlags{}, true},
		{[]string{"--network"}, uiCliFlags{}, true},
		{[]string{"--network", "--local"}, uiCliFlags{}, true},
		{[]string{"--network", "not-an-ip"}, uiCliFlags{}, true},
		{[]string{"--bogus"}, uiCliFlags{}, true},
		// LOCA-139: the background surface
		{[]string{"-d"}, uiCliFlags{detached: true}, false},
		{[]string{"--detach"}, uiCliFlags{detached: true}, false},
		{[]string{"--__serve-bg"}, uiCliFlags{serveBg: true}, false},
		{[]string{"-d", "--local"}, uiCliFlags{bind: "127.0.0.1", detached: true}, false},
		{[]string{"--detach", "--network", "localhost"}, uiCliFlags{bind: "localhost", detached: true}, false},
		{[]string{"-d", "--bogus"}, uiCliFlags{}, true},
	}
	for _, tc := range cases {
		got, err := parseUiFlags(tc.args)
		if (err != nil) != tc.isErr {
			t.Errorf("parseUiFlags(%v): err = %v, want err=%v", tc.args, err, tc.isErr)
			continue
		}
		if !tc.isErr && got != tc.want {
			t.Errorf("parseUiFlags(%v) = %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

// TestUiShellFaces — LOCA-90: the shell document is face-aware. The ui face
// carries the grouped operational nav (Monitor / Operate / Configure) and a
// data-face marker; the panel face keeps its flat settings nav, so adding
// the operational screens to the shared route allowlist never changes what
// `agenty panel` shows (PLAN-web-ui §2: the panel stays unchanged).
func TestUiShellFaces(t *testing.T) {
	for _, tc := range []struct {
		face   string
		want   []string
		absent []string
	}{
		{"ui",
			[]string{`data-face="ui"`, `data-nav="dashboard"`, `data-nav="sessions"`,
				`data-nav="activity"`, `nav-group`},
			[]string{`data-nav="overview"`}},
		{"panel",
			[]string{`data-face="panel"`, `data-nav="overview"`},
			[]string{`data-nav="dashboard"`}},
	} {
		p := &panel{user: "i", ttl: 8 * time.Hour, bind: "127.0.0.1", port: 8421,
			confDir: "/tmp/agenty-test", face: tc.face}
		rec := httptest.NewRecorder()
		p.renderShell(rec, "dashboard")
		body := rec.Body.String()
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Errorf("face %q: shell missing %s", tc.face, w)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(body, a) {
				t.Errorf("face %q: shell must not carry %s", tc.face, a)
			}
		}
	}
}

// LOCA-91: the access card's save validates exactly what startup validates —
// a knob outside its range cannot reach ui.conf.
func TestUiValidateUiKnob(t *testing.T) {
	ok := []struct{ key, val string }{
		{"UI_PORT", "8421"},
		{"UI_BIND", "0.0.0.0"},
		{"UI_SESSION_MINUTES", "480"},
		{"UI_TLS_CERT", "/etc/agenty/ui.crt"},
		{"UI_TLS_KEY", ""},
		{"UI_ALLOW_INSECURE", "1"},
	}
	for _, tc := range ok {
		if err := validateUiKnob(tc.key, tc.val); err != nil {
			t.Errorf("validateUiKnob(%s=%q) = %v, want nil", tc.key, tc.val, err)
		}
	}
	bad := []struct{ key, val string }{
		{"UI_PORT", "70000"},        // out of range
		{"UI_PORT", "eight421"},     // not an integer
		{"UI_SESSION_MINUTES", "0"}, // below the floor
		{"UI_SESSION_MINUTES", "999999"},
		{"UI_BIND", "   "}, // empty after trim
		{"UI_BIND", ""},
		{"PANEL_BIND", "127.0.0.1"}, // not a ui knob at all
		{"UI_TLS_CERT", "a\nb"},     // the conf format cannot represent it
	}
	for _, tc := range bad {
		if err := validateUiKnob(tc.key, tc.val); err == nil {
			t.Errorf("validateUiKnob(%s=%q) = nil, want an error", tc.key, tc.val)
		}
	}
	// The conf convention: error messages name the KEY, never the submitted
	// value (which could be anything the operator pasted into the wrong
	// field) — checked with a value no legitimate message can contain.
	if err := validateUiKnob("UI_PORT", "sekrit-value"); err == nil ||
		strings.Contains(err.Error(), "sekrit-value") {
		t.Errorf("validateUiKnob UI_PORT error must reject without echoing the value: %v", err)
	}
}

// LOCA-91: the ui face's login card names the bind and transport before
// sign-in; the panel face's card stays unchanged (no bind line).
func TestUiLoginBindLine(t *testing.T) {
	ui := &panel{user: "i", ttl: 8 * time.Hour, bind: "0.0.0.0", port: 8421,
		confDir: "/tmp/agenty-test", face: "ui", transport: "insecure — cleartext on the network"}
	rec := httptest.NewRecorder()
	ui.renderShell(rec, "settings")
	body := rec.Body.String()
	for _, w := range []string{`login-bind`, "bound to 0.0.0.0:8421", "cleartext"} {
		if !strings.Contains(body, w) {
			t.Errorf("ui shell missing %q", w)
		}
	}
	pn := &panel{user: "i", ttl: 8 * time.Hour, bind: "127.0.0.1", port: 8420,
		confDir: "/tmp/agenty-test", face: "panel"}
	rec2 := httptest.NewRecorder()
	pn.renderShell(rec2, "overview")
	if strings.Contains(rec2.Body.String(), "login-bind") {
		t.Errorf("panel shell grew a bind line — the panel face is unchanged")
	}
}

// LOCA-137: the shell document is served to unauthenticated visitors, so
// the machine account name must never appear in it — no prefill on the
// login form and no username in the hidden app scaffold either. A visitor
// who can reach the page must not learn the username; the signed-in
// sidebar takes it from the /api/session probe instead (app.js).
func TestLoginNoUsernamePrefill(t *testing.T) {
	const machineUser = "loca137-machineuser"
	for _, face := range []string{"ui", "panel"} {
		p := &panel{user: machineUser, ttl: 8 * time.Hour, bind: "127.0.0.1",
			port: 8421, confDir: "/tmp/agenty-test", face: face}
		rec := httptest.NewRecorder()
		p.renderShell(rec, "")
		body := rec.Body.String()
		if strings.Contains(body, machineUser) {
			t.Errorf("face %q: the served shell still carries the machine username (LOCA-137)", face)
		}
	}
}

// ---------------------------------------------------------------------------
// LOCA-99 — the terminal voice of `agenty ui` (docs/PLAN-cli-ux-guidance.md
// §3.2–3.4; doop canvas "agenty — settings panel", page "CLI UX (LOCA-97)",
// frames 29–31). The start card, the bind-warning card and the help are pure
// renderers, so the rules pin here: the guidance carries the openable URL
// with its port, the sign-in model and how to stop; the warning names the
// exposure and the two commands that narrow it; no terminal copy carries a
// policy name or a LOCA reference. The journal side — uiBindWarning and the
// listening logf line — is pinned by TestUiBindWarning and tests/ui.sh and
// stays byte-identical. Run by tests/smoke.sh as -run 'TestUiVoice'.
// ---------------------------------------------------------------------------

// TestUiVoiceOpenURL — the guidance line a person acts on: the URL with its
// port. A wildcard or loopback bind hands back localhost (the machine the
// person is sitting at); a named address appears as itself; a TLS pair
// upgrades the scheme.
func TestUiVoiceOpenURL(t *testing.T) {
	cases := []struct {
		bind  string
		port  int
		tlsOK bool
		want  string
	}{
		{"0.0.0.0", 8421, false, "http://localhost:8421"},
		{"127.0.0.1", 9001, false, "http://localhost:9001"},
		{"localhost", 8421, false, "http://localhost:8421"},
		{"::", 8421, true, "https://localhost:8421"},
		{"192.168.1.50", 8421, false, "http://192.168.1.50:8421"},
	}
	for _, c := range cases {
		if got := uiOpenURL(c.bind, c.port, c.tlsOK); got != c.want {
			t.Errorf("uiOpenURL(%q, %d, %v) = %q, want %q", c.bind, c.port, c.tlsOK, got, c.want)
		}
	}
}

// TestUiVoiceStartupCard — frame 29: the banner, the status line, the
// guidance block (URL with port, sign-in model, Ctrl-C) and the --verbose
// hint. A non-loopback bind joins the exposure warning (frame 30); the
// internal start-up detail stays off the card until --verbose asks for it.
func TestUiVoiceStartupCard(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	t.Cleanup(func() { SetVerbose(false) })

	card := uiStartupCard("0.0.0.0", 8421, false, nil)
	for _, want := range []string{
		"agenty · local agent framework", // the banner (R3)
		"agenty ui is up.",               // the status line
		"http://localhost:8421",          // the URL with its port (R2)
		"Sign in with your machine account — the user you log in with on this machine.",
		"Press Ctrl-C to stop.",
		"run with --verbose for the start-up detail",
		// the exposure warning, in the end-user voice (R1/R2)
		"reachable from other machines",
		"not encrypted",
		"--local",
		"--network",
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
	loop := uiStartupCard("127.0.0.1", 8421, false, nil)
	if strings.Contains(loop, "reachable from other machines") {
		t.Errorf("loopback start card must not warn:\n%s", loop)
	}
	if !strings.Contains(loop, "http://localhost:8421") {
		t.Errorf("loopback start card lost its URL:\n%s", loop)
	}

	// The internal detail stays behind --verbose.
	detail := []string{"settings from cli; session TTL 480m"}
	SetVerbose(false)
	if c := uiStartupCard("127.0.0.1", 8421, false, detail); strings.Contains(c, "settings from cli") {
		t.Errorf("detail reached the card without --verbose:\n%s", c)
	}
	SetVerbose(true)
	if c := uiStartupCard("127.0.0.1", 8421, false, detail); !strings.Contains(c, "settings from cli") {
		t.Errorf("--verbose did not surface the detail:\n%s", c)
	}

	// On a terminal the card carries the brand colour (R4's positive side).
	withGate(t, true, "", "xterm-256color")
	if c := uiStartupCard("127.0.0.1", 8421, false, nil); !strings.Contains(c, "\033[") {
		t.Errorf("start card carried no colour on a terminal: %q", c)
	}
}

// TestUiVoiceWarningCard — frame 30: the exposure warning in the person's
// voice. It names what is exposed (the port, the interface wording, in plain
// words), whether it is encrypted, and the two commands that narrow it — no
// policy names, no mechanism history, no task references.
func TestUiVoiceWarningCard(t *testing.T) {
	withGate(t, false, "", "xterm-256color")

	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		if got := uiBindWarningCard(host, 8421, false); got != "" {
			t.Errorf("loopback %q must not warn: %q", host, got)
		}
	}

	w := uiBindWarningCard("0.0.0.0", 8421, false)
	for _, want := range []string{
		"reachable from other machines",
		"not encrypted",
		"port 8421",
		"every network interface",
		"try to sign in",
		"--local",
		"--network",
		"this machine only",
		"one address",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("warning missing %q: %q", want, w)
		}
	}
	for _, banned := range []string{
		"LOCA", "policy", "fail closed", "fail-closed", "CLEARTXT",
		"warn and allow", "oracle",
	} {
		if strings.Contains(w, banned) {
			t.Errorf("warning carries internal register %q: %q", banned, w)
		}
	}

	// A named address: the warning names that address and the port, and a TLS
	// pair removes the cleartext claim — the exposure warning itself stands.
	wtls := uiBindWarningCard("192.168.1.50", 9001, true)
	for _, want := range []string{
		"reachable from other machines", "192.168.1.50", "9001", "--local", "--network",
	} {
		if !strings.Contains(wtls, want) {
			t.Errorf("TLS/named warning missing %q: %q", want, wtls)
		}
	}
	if strings.Contains(wtls, "not encrypted") {
		t.Errorf("a TLS bind must not claim the UI is not encrypted: %q", wtls)
	}
}

// TestUiVoiceUsage — frame 31: the help leads with what the command does and
// how to open it, then the flags, then the knobs. No LOCA references, no
// policy names, no story history.
func TestUiVoiceUsage(t *testing.T) {
	for _, banned := range []string{
		"LOCA", "policy", "fail closed", "fail-closed", "warn and allow", "oracle",
	} {
		if strings.Contains(uiUsage, banned) {
			t.Errorf("help carries internal register %q", banned)
		}
	}
	for _, want := range []string{
		"the web interface for agenty",
		"http://localhost:8421",
		"machine account",
		"--local",
		"--network",
		"UI_PORT",
		"UI_BIND",
		"UI_SESSION_MINUTES",
		"UI_TLS_CERT",
		"UI_TLS_KEY",
		"8421",
		"0.0.0.0",
	} {
		if !strings.Contains(uiUsage, want) {
			t.Errorf("help missing %q", want)
		}
	}
}

// LOCA-94: the Watcher & daemon screen's uptime reads the CURRENT daemon
// generation's start off watch.log — the last "watcher started" line wins
// (a restart appends, it does not rewrite), and a log without one answers ""
// so the screen shows "—", never an invented clock.
func TestUiDaemonStartedAt(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "watch.log")

	if got := uiDaemonStartedAt(logPath); got != "" {
		t.Errorf("missing log: got %q, want empty", got)
	}

	if err := os.WriteFile(logPath, []byte("noise\nmore noise\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := uiDaemonStartedAt(logPath); got != "" {
		t.Errorf("log without a start line: got %q, want empty", got)
	}

	content := "[2026-12-15 10:00:00] [*] watcher started (poll=20s dry=0 mode=interactive concurrency cap=8)\n" +
		"[2026-12-15 10:05:00] [proj] a decision line\n" +
		"[2026-12-15 11:39:00] [*] watcher started (poll=20s dry=0 mode=interactive concurrency cap=8)\n"
	if err := os.WriteFile(logPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	got := uiDaemonStartedAt(logPath)
	// The stamp is parsed in the local zone and re-rendered RFC3339 — the
	// wall-clock fields survive; the offset is whatever this machine runs.
	if !strings.HasPrefix(got, "2026-12-15T11:39") {
		t.Errorf("got %q, want it to start with 2026-12-15T11:39 (the LAST start line)", got)
	}
}
