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

// TestUiParseBindFlags — LOCA-96: the optional bind-scope flags. --local and
// --network are mutually exclusive; --network wants a usable address; an
// unknown option is refused with the ui's own wording (the old parse loop's
// contract, kept).
func TestUiParseBindFlags(t *testing.T) {
	cases := []struct {
		args []string
		want string
		err  bool
	}{
		{nil, "", false},
		{[]string{"--local"}, "127.0.0.1", false},
		{[]string{"--network", "192.168.1.50"}, "192.168.1.50", false},
		{[]string{"--network", "localhost"}, "localhost", false},
		{[]string{"--local", "--network", "192.168.1.50"}, "", true},
		{[]string{"--network", "192.168.1.50", "--local"}, "", true},
		{[]string{"--network"}, "", true},
		{[]string{"--network", "--local"}, "", true},
		{[]string{"--network", "not-an-ip"}, "", true},
		{[]string{"--bogus"}, "", true},
	}
	for _, tc := range cases {
		got, err := parseUiBindFlags(tc.args)
		if (err != nil) != tc.err {
			t.Errorf("parseUiBindFlags(%v): err = %v, want err=%v", tc.args, err, tc.err)
			continue
		}
		if !tc.err && got != tc.want {
			t.Errorf("parseUiBindFlags(%v) = %q, want %q", tc.args, got, tc.want)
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
