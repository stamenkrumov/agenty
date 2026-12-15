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

func TestUiBindAllowed(t *testing.T) {
	// loopback needs nothing
	for _, host := range []string{"127.0.0.1", "localhost", "::1", "LOCALHOST"} {
		if !uiBindAllowed(host, false, "") {
			t.Errorf("loopback %q must be allowed without TLS or opt-in", host)
		}
	}
	// non-loopback refuses without TLS and without the opt-in
	if uiBindAllowed("0.0.0.0", false, "") {
		t.Errorf("0.0.0.0 without TLS or opt-in must refuse")
	}
	if uiBindAllowed("192.168.1.10", false, "yes") {
		t.Errorf(`opt-in "yes" must not count (fail closed)`)
	}
	// TLS or the opt-in opens it
	if !uiBindAllowed("0.0.0.0", true, "") {
		t.Errorf("0.0.0.0 with a TLS pair must be allowed")
	}
	if !uiBindAllowed("0.0.0.0", false, "1") {
		t.Errorf(`0.0.0.0 with UI_ALLOW_INSECURE=1 must be allowed`)
	}
	if !uiBindAllowed("0.0.0.0", false, "true") {
		t.Errorf(`0.0.0.0 with UI_ALLOW_INSECURE=true must be allowed`)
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
