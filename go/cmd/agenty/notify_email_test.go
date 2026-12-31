package main

// Unit tests for the email notification channel (LOCA-127,
// docs/PLAN-notifications.md §2.2). The TestNotify* prefix is the suite
// convention (tests/notify.sh runs `go test -run Notify`); everything here
// is hermetic: throwaway dirs, in-process fake SMTP servers on loopback —
// nothing touches the live install, a real mail server or real credentials.

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// in-process fake SMTP server (plaintext conversation only — the TLS legs
// are pinned by the python sink in tests/notify.sh, which needs the sandbox
// certificate; these tests stay inside the Go toolchain)
// ---------------------------------------------------------------------------

type fakeSMTP struct {
	ln       net.Listener
	mu       sync.Mutex
	mailFrom string
	rcpts    []string
	data     []byte
	authSeen bool
	startTLS bool
	// advertiseTLS flips the EHLO capability list (the no-downgrade case
	// needs a server that does NOT offer STARTTLS; the default does offer it
	// but the conversation never upgrades — plaintext tests speak security=none).
	advertiseTLS bool
}

func newFakeSMTP(t *testing.T, advertiseTLS bool) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake smtp listen: %v", err)
	}
	s := &fakeSMTP{ln: ln, advertiseTLS: advertiseTLS}
	go s.serve()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *fakeSMTP) port() int {
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *fakeSMTP) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeSMTP) handle(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	w := func(line string) { fmt.Fprintf(conn, "%s\r\n", line) }
	w("220 fake ESMTP")
	inData := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			if s.advertiseTLS {
				w("250-fake")
				w("250-STARTTLS")
				w("250-AUTH PLAIN LOGIN")
				w("250 HELP")
			} else {
				w("250-fake")
				w("250-AUTH PLAIN LOGIN")
				w("250 HELP")
			}
		case strings.HasPrefix(up, "STARTTLS"):
			s.mu.Lock()
			s.startTLS = true
			s.mu.Unlock()
			w("558 not supported here") // never reached: the client refuses before upgrading
		case strings.HasPrefix(up, "AUTH"):
			s.mu.Lock()
			s.authSeen = true
			s.mu.Unlock()
			w("235 Authentication successful")
		case strings.HasPrefix(up, "MAIL"):
			s.mu.Lock()
			s.mailFrom = line
			s.mu.Unlock()
			w("250 OK")
		case strings.HasPrefix(up, "RCPT"):
			s.mu.Lock()
			s.rcpts = append(s.rcpts, line)
			s.mu.Unlock()
			w("250 OK")
		case strings.HasPrefix(up, "DATA"):
			inData = true
			w("354 End data with <CR><LF>.<CR><LF>")
		case inData && line == ".":
			inData = false
			w("250 OK queued")
		case inData:
			s.mu.Lock()
			s.data = append(s.data, line...)
			s.data = append(s.data, '\n')
			s.mu.Unlock()
		case strings.HasPrefix(up, "QUIT"):
			w("221 Bye")
			return
		default:
			w("250 OK")
		}
	}
}

func (s *fakeSMTP) snapshot() (mail string, rcpts []string, data string, auth, startTLS bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mailFrom, append([]string(nil), s.rcpts...), string(s.data), s.authSeen, s.startTLS
}

// ---------------------------------------------------------------------------
// conf parsing
// ---------------------------------------------------------------------------

func TestNotifyEmailConfParses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notify.conf")
	body := `NOTIFY_EMAIL_ENABLED=1
NOTIFY_SMTP_HOST="smtp.example.com"
NOTIFY_SMTP_PORT=465
NOTIFY_SMTP_SECURITY=tls
NOTIFY_SMTP_FROM="agenty@example.com"
NOTIFY_SMTP_TO="one@example.com, two@example.com ,, three@example.com"
NOTIFY_SMTP_PASSWORD="s3cret"
NOTIFY_FILTER_KINDS=task.blocked, engine.down
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	conf, err := parseEmailConfLines(readConfOrFail(t, path))
	if err != nil {
		t.Fatalf("parseEmailConf: %v", err)
	}
	if !conf.enabled || conf.host != "smtp.example.com" || conf.port != 465 ||
		conf.security != "tls" || conf.from != "agenty@example.com" || conf.password != "s3cret" {
		t.Errorf("conf parsed wrong: %+v", conf)
	}
	if len(conf.to) != 3 || conf.to[0] != "one@example.com" || conf.to[2] != "three@example.com" {
		t.Errorf("recipient list wrong: %v", conf.to)
	}
	if len(conf.filter) != 2 || conf.filter[0] != "task.blocked" || conf.filter[1] != "engine.down" {
		t.Errorf("filter list wrong: %v", conf.filter)
	}
}

func TestNotifyEmailConfPlaceholdersAreUnset(t *testing.T) {
	// The seeded template's <REPLACE_ME:...> values are not configuration:
	// they read as unset, so a machine that never filled the file in has an
	// empty host/from/to rather than placeholder text a mail server would choke on.
	dir := t.TempDir()
	path := filepath.Join(dir, "notify.conf")
	body := `NOTIFY_EMAIL_ENABLED=1
NOTIFY_SMTP_HOST="<REPLACE_ME:smtp host, e.g. smtp.example.com>"
NOTIFY_SMTP_FROM="<REPLACE_ME:from address, e.g. agenty@example.com>"
NOTIFY_SMTP_TO="<REPLACE_ME:recipients, comma-separated>"
NOTIFY_SMTP_PASSWORD="<REPLACE_ME:smtp password>"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	conf, err := parseEmailConfLines(readConfOrFail(t, path))
	if err != nil {
		t.Fatalf("parseEmailConf: %v", err)
	}
	if conf.host != "" || conf.from != "" || len(conf.to) != 0 || conf.password != "" {
		t.Errorf("placeholder leaked into the conf: %+v", conf)
	}
	if miss := conf.missing(); miss == "" {
		t.Error("missing() should name the unconfigured knobs")
	}
}

func TestNotifyEmailConfAbsentIsZero(t *testing.T) {
	// An absent notify.conf is the never-opted-in state: zero conf, no error.
	conf, err := parseEmailConfLines(nil)
	if err != nil {
		t.Fatalf("parseEmailConf(nil): %v", err)
	}
	if conf.enabled || conf.host != "" || len(conf.to) != 0 {
		t.Errorf("absent conf should read as zero: %+v", conf)
	}
}

func TestNotifyEmailConfRefusesBadValues(t *testing.T) {
	cases := []struct{ key, val, want string }{
		{"NOTIFY_SMTP_SECURITY", "ssl", "NOTIFY_SMTP_SECURITY"},
		{"NOTIFY_SMTP_PORT", "abc", "NOTIFY_SMTP_PORT"},
	}
	for _, tc := range cases {
		lines := []string{"NOTIFY_EMAIL_ENABLED=1", "NOTIFY_SMTP_HOST=127.0.0.1",
			"NOTIFY_SMTP_FROM=a@b", "NOTIFY_SMTP_TO=c@d",
			tc.key + "=" + tc.val}
		if _, err := parseEmailConfLines(lines); err == nil {
			t.Errorf("%s=%s should be refused", tc.key, tc.val)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("error should name the knob: %v", err)
		}
	}
}

// readConfOrFail is the test's readConfLines.
func readConfOrFail(t *testing.T, path string) []string {
	t.Helper()
	lines, err := readConfLines(path)
	if err != nil {
		t.Fatalf("readConfLines: %v", err)
	}
	return lines
}

// ---------------------------------------------------------------------------
// filter + recipient wording + audit
// ---------------------------------------------------------------------------

func TestNotifyEmailDeliversFilter(t *testing.T) {
	// Empty filter = every kind (the knob's documented contract); a list
	// delivers exactly its members.
	if !notifyEmailDelivers("task.blocked", nil) || !notifyEmailDelivers("engine.up", []string{}) {
		t.Error("an empty filter should deliver every kind")
	}
	f := []string{"task.blocked", "queue.exhausted"}
	if !notifyEmailDelivers("task.blocked", f) || notifyEmailDelivers("task.done", f) {
		t.Error("the filter list should govern delivery exactly")
	}
}

func TestNotifyEmailRecipientsWording(t *testing.T) {
	cases := map[int]string{0: "0 recipients", 1: "1 recipient", 2: "2 recipients", 7: "7 recipients"}
	for n, want := range cases {
		if got := notifyEmailRecipients(n); got != want {
			t.Errorf("recipients(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestNotifyEmailAuditLine(t *testing.T) {
	c, _ := notifyCfg(t)
	// loadCfg resolves this the same way in production (main.go:763).
	c.LogFile = filepath.Join(c.LCState, "watch.log")
	logPath := c.LogFile
	notifyEmailAudit(c, "demo", "notify: email task.blocked → 1 recipient")
	notifyEmailAudit(c, "", "notify: email test → 2 recipients")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("audit log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 audit lines, got %d: %q", len(lines), string(b))
	}
	// The watch.log convention: "[<date +time>] [<proj|*>] <msg>" — the same
	// shape w.log writes, so one reader covers both.
	if !strings.Contains(lines[0], "] [demo] notify: email task.blocked → 1 recipient") {
		t.Errorf("audit line shape wrong: %q", lines[0])
	}
	if !strings.HasPrefix(lines[0], "[") || !strings.Contains(lines[0], " notify:") {
		t.Errorf("audit line should carry the log timestamp prefix: %q", lines[0])
	}
	if !strings.Contains(lines[1], "] [*] notify: email test → 2 recipients") {
		t.Errorf("empty project should audit as *: %q", lines[1])
	}
}

// ---------------------------------------------------------------------------
// message building
// ---------------------------------------------------------------------------

func TestNotifyEmailMessageMultipart(t *testing.T) {
	// LOCA-274: the message is multipart/alternative — the plain part carries
	// the body BYTE-IDENTICALLY (today's notifyEmailBody shape: it ends in a
	// newline, so the delimiter follows it directly), the HTML part the
	// template render, one fixed boundary.
	body := "the plain body\nsecond line\n"
	htmlPart := "<html><body><p>styled</p></body></html>"
	msg, err := notifyEmailMessage("agenty@example.com", []string{"one@example.com", "two@example.com"},
		"[agenty] task.blocked — parked", body, htmlPart)
	if err != nil {
		t.Fatal(err)
	}
	s := string(msg)
	for _, want := range []string{
		"From: agenty@example.com\r\n",
		"To: one@example.com, two@example.com\r\n",
		"Subject: [agenty] task.blocked — parked\r\n",
		"MIME-Version: 1.0\r\n",
		"Content-Type: multipart/alternative; boundary=\"" + notifyEmailBoundary + "\"\r\n",
		// part 1: the plain part, byte-identical to the body it was handed
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" + body + "--" + notifyEmailBoundary,
		// part 2: the HTML part (no trailing newline in the input → the
		// framing CRLF is appended, then the closing delimiter)
		"Content-Type: text/html; charset=UTF-8\r\n\r\n" + htmlPart + "\r\n--" + notifyEmailBoundary + "--\r\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("message missing %q:\n%s", want, s)
		}
	}
	// exactly two part delimiters plus the closing one ride the boundary lines
	if n := strings.Count(s, "\n--"+notifyEmailBoundary); n != 3 {
		t.Errorf("want 3 boundary lines (2 parts + close), got %d:\n%s", n, s)
	}
	// header injection: a CR or LF anywhere in a header value is refused —
	// the multipart change does not touch the refusal
	for _, bad := range []struct {
		from    string
		to      []string
		subject string
	}{
		{"a\r\nBcc:evil@example.com", []string{"x@example.com"}, "s"},
		{"a@example.com", []string{"x@example.com\r\nBcc:evil@example.com"}, "s"},
		{"a@example.com", []string{"x@example.com"}, "s\nInjected: yes"},
	} {
		if _, err := notifyEmailMessage(bad.from, bad.to, bad.subject, "body", "<p>body</p>"); err == nil {
			t.Errorf("header injection should be refused: from=%q to=%v subject=%q", bad.from, bad.to, bad.subject)
		}
	}
}

// ---------------------------------------------------------------------------
// the stylized template + renderer (LOCA-274; design: doop canvas MgQy45lKWS,
// page "Stylized email (LOCA-272)" — frame 60 the full mail, frame 62 the
// anatomy & email-safe rules with the literal hex palette)
// ---------------------------------------------------------------------------

func TestNotifyEmailTemplateStructure(t *testing.T) {
	out, err := renderEmailHTML(notifyEvent{
		Kind: "engine.down", Severity: "critical", Project: "agenty", Task: "LOCA-1",
		Title: "engine unreachable", Detail: "probes timed out", Source: "watch",
		TS: "2026-12-31T16:12:44Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`width:600px`,        // the one 600 px table
		`background:#f2f0ea`, // paper ground
		`background:#100f0d`, // header band
		`agent<span style="color:#e8a33d;">y</span>`, // wordmark with the amber "y"
		`color:#e9e5da`, // wordmark ink on the dark band
		`background:#ffffff;border:1px solid #e3dfd3`, // the white card
		`engine.down`,                                   // kind label
		`engine unreachable`,                            // title
		`probes timed out`,                              // detail prose
		`PROJECT`, `TASK`, `SEVERITY`, `SOURCE`, `WHEN`, // meta grid
		`2026-12-31T16:12:44Z`,                       // when
		`-- agenty · the email notification channel`, // footer sign-off
		`events.log`, `watch.log`, // footer pointers
		`'Segoe UI',Roboto,Helvetica,Arial,sans-serif`,
		`Consolas,Menlo,'Liberation Mono',monospace`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("template missing %q", want)
		}
	}
	// email-safe by construction (frame 62): inline styles only, no external
	// resources — the shipped template carries no <style> block, no images and
	// no URLs of any kind
	for _, bad := range []string{"<style", "<img", "http://", "https://", "url("} {
		if strings.Contains(out, bad) {
			t.Errorf("template carries %q — email-safe rules forbid it", bad)
		}
	}
}

func TestNotifyEmailSeverityMapping(t *testing.T) {
	// the pill and the 3 px rule are the only severity-shaped parts; the
	// palette is frame 62's literal hex, pill text always the band colour
	cases := []struct{ sev, color, label string }{
		{"info", "#a09a8b", "INFO"},
		{"warn", "#e8a33d", "WARN"},
		{"critical", "#e0705f", "CRITICAL"},
	}
	for _, tc := range cases {
		out, err := renderEmailHTML(notifyEvent{
			Kind: "k", Severity: tc.sev, Title: "t", Source: "watch", TS: "ts",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "background:"+tc.color) {
			t.Errorf("severity %q: pill/rule colour %s missing", tc.sev, tc.color)
		}
		if !strings.Contains(out, ">"+tc.label+"<") {
			t.Errorf("severity %q: pill label %q missing", tc.sev, tc.label)
		}
		if !strings.Contains(out, "color:#100f0d") {
			t.Errorf("severity %q: pill text should be the dark band colour", tc.sev)
		}
	}
	// an unknown severity never fails the render — it falls back to the info
	// stone (the emitter's closed vocabulary makes it unreachable in practice)
	out, err := renderEmailHTML(notifyEvent{Kind: "k", Severity: "weird", Title: "t", Source: "watch", TS: "ts"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "background:#a09a8b") {
		t.Error("unknown severity should fall back to the info stone")
	}
}

func TestNotifyEmailTemplateEscapes(t *testing.T) {
	// frame 62: escape EVERY event field — a title or detail carrying markup
	// must render as text, never as HTML
	out, err := renderEmailHTML(notifyEvent{
		Kind: "task.blocked", Severity: "critical",
		Project: `<script>alert("xss")</script>`,
		Task:    `LOCA-2 & <b>bold</b>`,
		Title:   `<img src=x onerror=alert(1)>`,
		Detail:  "line one\nline two <script>bad</script>",
		Source:  `watch"on`,
		TS:      "ts",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<script>", "<img", "<b>bold</b>", `alert("xss")`, `watch"on`} {
		if strings.Contains(out, bad) {
			t.Errorf("field markup leaked unescaped into the HTML: %q", bad)
		}
	}
	// the escaped shapes are present, and detail line breaks become <br>
	if !strings.Contains(out, "&lt;script&gt;") || !strings.Contains(out, "line one<br>line two") {
		t.Errorf("escaped detail wrong:\n%s", out)
	}
	if !strings.Contains(out, "LOCA-2 &amp;") {
		t.Error("ampersand in a field should be escaped")
	}
}

func TestNotifyEmailTemplateDashFields(t *testing.T) {
	// the mail's own "nothing here" marker (the watcher's orDash belongs to
	// the decision table): empty project/task read as an em dash in the grid
	out, err := renderEmailHTML(notifyEvent{
		Kind: "engine.up", Severity: "info", Title: "engine answering again",
		Detail: "the engine health read succeeds again", Source: "watch", TS: "ts",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "—") {
		t.Error("empty project/task should read as an em dash in the meta grid")
	}
}

func TestNotifyEmailTestMailRendersTemplate(t *testing.T) {
	// plan §2.3: the test mail renders through the SAME template, so
	// verifying the channel verifies the real path
	conf := emailConf{
		host: "smtp.example.com", port: 587, security: "starttls",
		from: "agenty@example.com", to: []string{"op@example.com"},
	}
	out, err := renderEmailHTML(notifyEmailTestEvent(conf))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`agent<span style="color:#e8a33d;">y</span>`, // the wordmark — same template
		"smtp.example.com:587 (starttls)",
		"agenty@example.com",
		"op@example.com",
		"background:#a09a8b", // an info-severity mail
	} {
		if !strings.Contains(out, want) {
			t.Errorf("test mail HTML missing %q", want)
		}
	}
}

// ---------------------------------------------------------------------------
// the transport
// ---------------------------------------------------------------------------

func TestNotifyEmailSendPlaintext(t *testing.T) {
	srv := newFakeSMTP(t, false)
	conf := emailConf{
		host: "127.0.0.1", port: srv.port(), security: "none",
		from: "agenty@example.com", to: []string{"one@example.com", "two@example.com"},
		password: "s3cret",
	}
	if err := notifyEmailSend(conf, "[agenty] test", "the body", "<p>the body</p>"); err != nil {
		t.Fatalf("send: %v", err)
	}
	mail, rcpts, data, auth, startTLS := srv.snapshot()
	if !strings.Contains(mail, "agenty@example.com") {
		t.Errorf("MAIL FROM wrong: %q", mail)
	}
	if len(rcpts) != 2 {
		t.Errorf("want 2 RCPTs, got %v", rcpts)
	}
	if !strings.Contains(data, "the body") || !strings.Contains(data, "Subject: [agenty] test") {
		t.Errorf("DATA payload wrong: %q", data)
	}
	// the send path builds the stylized multipart message end to end
	if !strings.Contains(data, "multipart/alternative") || !strings.Contains(data, "<p>the body</p>") {
		t.Errorf("DATA payload should carry the multipart message:\n%s", data)
	}
	if !auth {
		t.Error("AUTH should have been spoken when a password is configured")
	}
	if startTLS {
		t.Error("security=none must not speak STARTTLS")
	}
	if strings.Contains(data, "s3cret") {
		t.Error("the password must never appear in the message payload")
	}
}

func TestNotifyEmailSendNoSilentDowngrade(t *testing.T) {
	// STARTTLS required, server offers none: the send FAILS — it never falls
	// back to cleartext (LOCA-127's acceptance: TLS required unless explicitly
	// allowed).
	srv := newFakeSMTP(t, false)
	conf := emailConf{
		host: "127.0.0.1", port: srv.port(), security: "starttls",
		from: "agenty@example.com", to: []string{"one@example.com"},
	}
	err := notifyEmailSend(conf, "[agenty] test", "the body", "<p>the body</p>")
	if err == nil {
		t.Fatal("send should have failed — the server does not support STARTTLS")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "starttls") {
		t.Errorf("error should name STARTTLS: %v", err)
	}
	mail, _, data, _, _ := srv.snapshot()
	if mail != "" || data != "" {
		t.Errorf("nothing may reach the server in cleartext: mail=%q data=%q", mail, data)
	}
}

func TestNotifyEmailSendRefused(t *testing.T) {
	// A closed port: the failure is an error naming the address (the test
	// endpoint turns it into a visible 502; the daemon audits it).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	conf := emailConf{
		host: "127.0.0.1", port: port, security: "none",
		from: "agenty@example.com", to: []string{"one@example.com"},
	}
	err = notifyEmailSend(conf, "[agenty] test", "the body", "<p>the body</p>")
	if err == nil || !strings.Contains(err.Error(), "connect") {
		t.Fatalf("refused connection should error naming connect, got: %v", err)
	}
}
