package main

// The email notification channel (LOCA-127, docs/PLAN-notifications.md §2.2).
//
// The second delivery channel of the notifications story: an SMTP sender
// over the SAME event stream and the SAME filter list the browser channel
// (LOCA-126) consumes, so browser and mail differ only in transport.
// Everything the channel needs lives in ~/.config/agenty/notify.conf — the
// file install.sh seeds from the tracked template at mode 0600, the file the
// settings screen writes through the line-preserving writer, and the only
// place the SMTP password ever exists.
//
// Pieces:
//
//   - parseEmailConfLines / loadEmailConf — the knobs into one struct. The
//     template's <REPLACE_ME:…> placeholders read as UNSET (a seeded file is
//     not configuration), an unknown security value or a non-integer port is
//     refused naming the knob, and an absent file is the never-opted-in zero
//     conf.
//   - notifyEmailSend — the transport: net/smtp with STARTTLS or implicit
//     TLS, credentials from the config only. TLS is REQUIRED unless the
//     operator explicitly sets security=none: a server that does not offer
//     STARTTLS fails the send — there is no silent downgrade to cleartext
//     anywhere in this file. A 10s dial and a 30s whole-conversation
//     deadline bound every send, so a dead SMTP host can never stall the
//     watcher's decision loop.
//   - notifyEmailMessage + renderEmailHTML — the message shape (LOCA-274,
//     docs/PLAN-stylized-email.md): multipart/alternative with ONE fixed
//     boundary — the plain part byte-identical to the pre-stylization body,
//     the HTML part the designed template render (email_template.go). The
//     header CRLF refusal guards both parts' headers.
//   - notifyEmailDeliver — the hook inside notifyEmit: every event appended
//     to the stream (daemon decisions, engine transitions, the deploy
//     step's CLI emit) gets its delivery attempt here when the channel is
//     enabled and the kind passes the filter. Failure-isolated like the
//     stream write itself: an error audits itself to watch.log and is never
//     returned — a broken mail path must not turn a successful append into
//     a failed decision.
//   - notifyEmailAudit — one line per send, success or failure, appended to
//     watch.log in w.log's byte format ("[<ts>] [<proj|*>] notify: email …"),
//     the convention the steering actions already use.
//   - handleNotifyTest — POST /api/notify/test: the settings screen's
//     "Send test mail" button. NOT gated by NOTIFY_EMAIL_ENABLED (verifying
//     the channel before switching it on is the point) and never gated by
//     the filter (a test is the operator's own intent). Every failure
//     shape is visible: 400 for incomplete config (names the knob, never
//     the value), 502 for a failed SMTP conversation — never a silent drop,
//     and the password appears in no response, no log and no message body.

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// notifyEmailDialTimeout bounds the TCP connect; notifyEmailSendTimeout
	// bounds the whole SMTP conversation once connected (greeting, TLS, auth,
	// mail, rcpts, data) — the watcher's decision loop must never hang on a
	// black-holed SMTP host.
	notifyEmailDialTimeout = 10 * time.Second
	notifyEmailSendTimeout = 30 * time.Second

	// notifyEmailBoundary is the multipart/alternative boundary — ONE FIXED
	// string (plan §2.2): a message is reproducible from its parts and the
	// sink tests can assert on it. It must not appear inside the parts; the
	// event fields are escaped prose and the boundary is a mail-internal
	// token, so the two never meet.
	notifyEmailBoundary = "agenty-email-alternative"
)

// emailConf is the email channel's view of notify.conf.
type emailConf struct {
	enabled  bool
	host     string
	port     int
	security string // starttls | tls | none
	from     string
	to       []string
	password string
	// filter is the SHARED knob (NOTIFY_FILTER_KINDS) parsed here for the
	// channel's convenience: empty means every kind, the contract the
	// browser face (handleNotifyBrowserGet) already resolves the same way.
	filter []string
}

// emailUnset treats the template's placeholder as "not configured": the
// seeded file carries <REPLACE_ME:…> text that is not an address, not a
// host and not a password, and the channels must read it as empty rather
// than hand it to a mail server (or the UI) as if it were real.
func emailUnset(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "<REPLACE_ME") {
		return ""
	}
	return v
}

// parseEmailConfLines is the pure parser: conf lines in, channel config
// out. Errors name the KNOB and never the submitted value (the panel's
// conf convention — a value could be anything the operator pasted, secrets
// included).
func parseEmailConfLines(lines []string) (emailConf, error) {
	var conf emailConf
	keys := confKeysFromLines(lines, notifyKnobs)
	val := func(key string) string { return keys[key].Value }

	conf.enabled = val("NOTIFY_EMAIL_ENABLED") == "1"
	conf.host = emailUnset(val("NOTIFY_SMTP_HOST"))
	conf.from = emailUnset(val("NOTIFY_SMTP_FROM"))
	conf.password = emailUnset(val("NOTIFY_SMTP_PASSWORD"))
	for _, part := range strings.Split(emailUnset(val("NOTIFY_SMTP_TO")), ",") {
		if s := strings.TrimSpace(part); s != "" {
			conf.to = append(conf.to, s)
		}
	}
	conf.filter = notifyFilterKinds(val("NOTIFY_FILTER_KINDS"))

	if pv := strings.TrimSpace(val("NOTIFY_SMTP_PORT")); pv != "" {
		n, err := strconv.Atoi(pv)
		if err != nil {
			return conf, fmt.Errorf("NOTIFY_SMTP_PORT: wants an integer")
		}
		conf.port = n
	}
	conf.security = strings.ToLower(strings.TrimSpace(val("NOTIFY_SMTP_SECURITY")))
	if conf.security == "" {
		conf.security = "starttls" // the knob's documented default
	}
	switch conf.security {
	case "starttls", "tls", "none":
	default:
		return conf, fmt.Errorf("NOTIFY_SMTP_SECURITY: wants starttls, tls or none")
	}
	return conf, nil
}

// loadEmailConf reads and parses notify.conf. An absent file is the
// never-opted-in zero conf, not an error; an unreadable one is.
func loadEmailConf(path string) (emailConf, error) {
	lines, err := readConfLines(path)
	if err != nil {
		return emailConf{}, fmt.Errorf("reading notify.conf: %w", err)
	}
	return parseEmailConfLines(lines)
}

// missing names the first knob that still needs a real value, in the order
// the settings screen shows them. "" means the channel could send right
// now. The message names the KEY only — never the configured value.
func (c emailConf) missing() string {
	if c.host == "" {
		return "NOTIFY_SMTP_HOST is not configured — the template's placeholder is not an address; set it on the Notifications screen"
	}
	if c.port <= 0 || c.port > 65535 {
		return "NOTIFY_SMTP_PORT wants a port in 1..65535"
	}
	if c.from == "" {
		return "NOTIFY_SMTP_FROM is not configured — name the address the mail is sent as"
	}
	if len(c.to) == 0 {
		return "NOTIFY_SMTP_TO is not configured — name at least one recipient"
	}
	return ""
}

// notifyEmailDelivers is the filter's verdict for one kind: an empty list
// delivers every kind (the knob's documented contract), a list delivers
// exactly its members.
func notifyEmailDelivers(kind string, filter []string) bool {
	if len(filter) == 0 {
		return true
	}
	for _, k := range filter {
		if k == kind {
			return true
		}
	}
	return false
}

// notifyEmailRecipients is the audit line's wording: "1 recipient",
// "2 recipients" — the count reads like the steering lines do.
func notifyEmailRecipients(n int) string {
	if n == 1 {
		return "1 recipient"
	}
	return strconv.Itoa(n) + " recipients"
}

// notifyEmailAudit appends one line to watch.log in w.log's byte format
// ("[<date +time>] [<proj|*>] <msg>"), so a single reader covers the
// steering and notification trails. Append failures are tolerated — the
// audit must never break the emit path it records (w.log's own rule).
func notifyEmailAudit(c cfg, proj, msg string) {
	if proj == "" {
		proj = "*"
	}
	line := fmt.Sprintf("[%s] [%s] %s", time.Now().Format("2006-01-02 15:04:05"), proj, msg)
	// The state dir may not exist yet (a test mail is the first thing this
	// machine ever writes): the audit creates it rather than silently
	// vanishing — but only that, everything else stays tolerated.
	_ = os.MkdirAll(filepath.Dir(c.LogFile), 0o755)
	if f, err := os.OpenFile(c.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
}

// notifyEmailMessage builds the RFC-5322-ish payload (LOCA-274): a header
// block (CRLF), then a multipart/alternative body — the text/plain part
// carrying the plain body BYTE-IDENTICALLY (the fallback old clients and
// screen readers get, and what the pre-stylization mail was), the text/html
// part the template render (email_template.go), one fixed boundary. Every
// header value is checked for CR/LF first — a title or address carrying a
// line break would be header injection, and it is refused rather than
// sanitized into a different message.
func notifyEmailMessage(from string, to []string, subject, plain, htmlBody string) ([]byte, error) {
	for _, s := range append([]string{from, subject}, to...) {
		if strings.ContainsAny(s, "\r\n") {
			return nil, fmt.Errorf("a mail header value carries a line break — refused (header injection)")
		}
	}
	hostID, err := os.Hostname()
	if err != nil || hostID == "" {
		hostID = "agenty"
	}
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + strconv.FormatInt(time.Now().UnixNano(), 10) + "@" + hostID + ">\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + notifyEmailBoundary + "\"\r\n")
	b.WriteString("\r\n")
	// part 1 — the plain fallback, byte-identical to the body it was handed
	b.WriteString("--" + notifyEmailBoundary + "\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(plain)
	if !strings.HasSuffix(plain, "\n") {
		b.WriteString("\r\n")
	}
	// part 2 — the styled mail
	b.WriteString("--" + notifyEmailBoundary + "\r\n")
	b.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(htmlBody)
	if !strings.HasSuffix(htmlBody, "\n") {
		b.WriteString("\r\n")
	}
	b.WriteString("--" + notifyEmailBoundary + "--\r\n")
	return []byte(b.String()), nil
}

// notifyEmailSubject is the event mail's subject: "[agenty] <kind> — <title>"
// (the kind alone when the event carries no title). Line breaks in a title
// become spaces — the subject is a header, and a title is prose.
func notifyEmailSubject(ev notifyEvent) string {
	s := "[agenty] " + ev.Kind
	if t := strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(ev.Title)); t != "" {
		s += " — " + t
	}
	return s
}

// notifyEmailBody is the event mail's body: the prose first, then the
// event's fields, then where the stream lives.
func notifyEmailBody(ev notifyEvent) string {
	var b strings.Builder
	if t := strings.TrimSpace(ev.Title); t != "" {
		b.WriteString(t + "\n\n")
	}
	if d := strings.TrimSpace(ev.Detail); d != "" {
		b.WriteString(d + "\n\n")
	}
	b.WriteString(fmt.Sprintf("kind:     %s\n", ev.Kind))
	b.WriteString(fmt.Sprintf("severity: %s\n", ev.Severity))
	b.WriteString(fmt.Sprintf("project:  %s\n", notifyEmailDash(ev.Project)))
	b.WriteString(fmt.Sprintf("task:     %s\n", notifyEmailDash(ev.Task)))
	b.WriteString(fmt.Sprintf("source:   %s\n", ev.Source))
	b.WriteString(fmt.Sprintf("when:     %s\n\n", ev.TS))
	b.WriteString("The full stream lives in ~/.local/state/agenty/events.log\n" +
		"(`agenty notify tail`); this send is audited in ~/.local/state/agenty/watch.log.\n\n" +
		"-- agenty · the email notification channel\n")
	return b.String()
}

// notifyEmailDash is the body's "nothing here" marker (the watcher's orDash
// belongs to the decision table's columns; the mail keeps its own).
func notifyEmailDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// notifyEmailTestBody is the test mail's body: what was verified, with the
// non-secret knobs echoed (host, port, security, from, recipients — the
// password is the secret, and it is never echoed anywhere).
func notifyEmailTestBody(conf emailConf) string {
	return fmt.Sprintf(`This is a test mail from the agenty email notification channel.

If you are reading this, SMTP delivery works on this machine:
  host:     %s:%d (%s)
  from:     %s
  to:       %s

Real notifications arrive as "[agenty] <kind> — <title>" with the event's
project, task, severity, detail and a pointer to the stream. Every send —
this one included — is audited in ~/.local/state/agenty/watch.log.

-- agenty · the email notification channel
`, conf.host, conf.port, conf.security, conf.from, strings.Join(conf.to, ", "))
}

// notifyEmailTestEvent is the test mail's synthetic event: the "Send test
// mail" button renders through the SAME template as real events (plan §2.3 —
// verifying the channel verifies the real path). The kind "test" never goes
// through notifyEmit (a test is the operator's own intent, not a stream
// event); it exists only as the renderer's input. The plain part stays
// notifyEmailTestBody — byte-identical to the pre-stylization test mail.
func notifyEmailTestEvent(conf emailConf) notifyEvent {
	return notifyEvent{
		Kind:     "test",
		Severity: "info",
		Title:    "Test mail — the email notification channel works",
		Detail: fmt.Sprintf(`If you are reading this, SMTP delivery works on this machine.

host:     %s:%d (%s)
from:     %s
to:       %s

Real notifications arrive as "[agenty] <kind> — <title>" with the event's
project, task, severity, detail and a pointer to the stream. Every send —
this one included — is audited in ~/.local/state/agenty/watch.log.`,
			conf.host, conf.port, conf.security, conf.from, strings.Join(conf.to, ", ")),
		Source: "ui",
		TS:     time.Now().UTC().Format(time.RFC3339),
	}
}

// notifyEmailSend runs one SMTP conversation: dial (bounded), TLS per the
// security knob, auth only when a password is configured, then MAIL/RCPT/
// DATA. The message is the stylized multipart/alternative one (LOCA-274):
// the plain part and the HTML part ride together. The password is used for
// authentication and for nothing else — it appears in no error string (the
// wrapped net/smtp errors carry the server's replies, never credentials) and
// never in the message.
func notifyEmailSend(conf emailConf, subject, plain, htmlBody string) error {
	addr := net.JoinHostPort(conf.host, strconv.Itoa(conf.port))
	conn, err := net.DialTimeout("tcp", addr, notifyEmailDialTimeout)
	if err != nil {
		return fmt.Errorf("connect %s: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(notifyEmailSendTimeout))

	var c *smtp.Client
	switch conf.security {
	case "tls": // implicit TLS: the handshake is the first conversation
		tc := tls.Client(conn, &tls.Config{ServerName: conf.host})
		if err := tc.Handshake(); err != nil {
			return fmt.Errorf("TLS handshake with %s: %w", addr, err)
		}
		if c, err = smtp.NewClient(tc, conf.host); err != nil {
			return fmt.Errorf("SMTP greeting from %s: %w", addr, err)
		}
	case "starttls":
		if c, err = smtp.NewClient(conn, conf.host); err != nil {
			return fmt.Errorf("SMTP greeting from %s: %w", addr, err)
		}
		// The no-downgrade rule: a server that does not offer STARTTLS fails
		// the send. Falling back to cleartext would silently undo the knob.
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s: the server does not support STARTTLS — cleartext needs NOTIFY_SMTP_SECURITY=none explicitly", addr)
		}
		if err := c.StartTLS(&tls.Config{ServerName: conf.host}); err != nil {
			return fmt.Errorf("STARTTLS with %s: %w", addr, err)
		}
	case "none": // the operator's explicit cleartext allowance
		if c, err = smtp.NewClient(conn, conf.host); err != nil {
			return fmt.Errorf("SMTP greeting from %s: %w", addr, err)
		}
	default:
		return fmt.Errorf("NOTIFY_SMTP_SECURITY: wants starttls, tls or none")
	}
	defer func() { _ = c.Quit() }()

	if conf.password != "" {
		// The from address doubles as the auth username — the common SMTP
		// convention; the sink and real servers alike accept it.
		if err := c.Auth(smtp.PlainAuth("", conf.from, conf.password, conf.host)); err != nil {
			return fmt.Errorf("AUTH with %s failed: %w", addr, err)
		}
	}
	if err := c.Mail(conf.from); err != nil {
		return fmt.Errorf("MAIL FROM rejected by %s: %w", addr, err)
	}
	for _, to := range conf.to {
		if err := c.Rcpt(to); err != nil {
			return fmt.Errorf("RCPT TO <%s> rejected by %s: %w", to, addr, err)
		}
	}
	msg, err := notifyEmailMessage(conf.from, conf.to, subject, plain, htmlBody)
	if err != nil {
		return err
	}
	data, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA rejected by %s: %w", addr, err)
	}
	if _, err := data.Write(msg); err != nil {
		return fmt.Errorf("writing the message to %s: %w", addr, err)
	}
	if err := data.Close(); err != nil {
		return fmt.Errorf("ending the message to %s: %w", addr, err)
	}
	return nil
}

// notifyEmailDeliver is the channel's hook inside notifyEmit: the delivery
// attempt for one appended event. It never returns an error — every outcome
// is either silence (channel off, kind filtered) or an audit line in
// watch.log (send, failure, config problem). The stream append that
// triggered it already succeeded; that contract is the important one.
func notifyEmailDeliver(c cfg, ev notifyEvent) {
	conf, err := loadEmailConf(notifyConfPath())
	if err != nil {
		notifyEmailAudit(c, ev.Project, "notify: email config error: "+err.Error())
		return
	}
	if !conf.enabled {
		return
	}
	if !notifyEmailDelivers(ev.Kind, conf.filter) {
		return
	}
	if miss := conf.missing(); miss != "" {
		notifyEmailAudit(c, ev.Project, "notify: email "+ev.Kind+" FAILED: "+miss)
		return
	}
	// The HTML part is the template render of THIS event (LOCA-274); a render
	// failure is audited like any other send failure — the stream append that
	// triggered the delivery already succeeded, and that contract holds.
	htmlBody, err := renderEmailHTML(ev)
	if err != nil {
		notifyEmailAudit(c, ev.Project, "notify: email "+ev.Kind+" FAILED: "+err.Error())
		return
	}
	if err := notifyEmailSend(conf, notifyEmailSubject(ev), notifyEmailBody(ev), htmlBody); err != nil {
		notifyEmailAudit(c, ev.Project, "notify: email "+ev.Kind+" FAILED: "+err.Error())
		return
	}
	notifyEmailAudit(c, ev.Project,
		"notify: email "+ev.Kind+" → "+notifyEmailRecipients(len(conf.to)))
}

// handleNotifyTest is POST /api/notify/test (LOCA-127): the settings
// screen's "Send test mail" button. It seeds notify.conf like the config
// face does, refuses incomplete configuration with a 400 naming the knob,
// and turns a failed SMTP conversation into a visible 502 carrying the
// wrapped reason — the acceptance criterion's "never a silent drop" is the
// whole design of this handler. The send is audited to watch.log like every
// other one ("notify: email test → N recipients").
func (p *panel) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if err := p.notifySeed(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	conf, err := loadEmailConf(p.notifyPath())
	if err != nil {
		// A config VALUE problem is the caller's to fix (400, knob named);
		// an unreadable file is ours (500).
		if strings.HasPrefix(err.Error(), "reading notify.conf") {
			jsonError(w, http.StatusInternalServerError, err.Error())
		} else {
			jsonError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	if miss := conf.missing(); miss != "" {
		jsonError(w, http.StatusBadRequest, miss)
		return
	}
	c := loadCfg()
	// The test mail renders through the same template as real events
	// (LOCA-274): a render failure is our defect, visible as a 500 — never a
	// silent drop, and never a plain-only fallback that would skip the path
	// the button exists to verify.
	htmlBody, err := renderEmailHTML(notifyEmailTestEvent(conf))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := notifyEmailSend(conf, "[agenty] test mail — the email channel works", notifyEmailTestBody(conf), htmlBody); err != nil {
		notifyEmailAudit(c, "", "notify: email test FAILED: "+err.Error())
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	notifyEmailAudit(c, "", "notify: email test → "+notifyEmailRecipients(len(conf.to)))
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":         true,
		"sent":       len(conf.to),
		"recipients": conf.to,
		"note":       "the send is audited to ~/.local/state/agenty/watch.log",
	})
}
