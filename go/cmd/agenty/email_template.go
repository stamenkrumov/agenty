package main

// The stylized email template and its renderer (LOCA-272 outcome 1,
// docs/PLAN-stylized-email.md §2–3).
//
// Design reference: doop canvas MgQy45lKWS, page "Stylized email (LOCA-272)"
// — frame 60 (the full mail at 600 px), frame 61 (severity variants: the
// pill and the 3 px rule are the only severity-shaped parts), frame 62 (the
// anatomy & email-safe rules — the literal hex palette the template below
// carries inline).
//
// Email-safe by construction (frame 62): one 600 px table layout, inline
// styles only (no <style> block, no classes), hex colours only, no external
// resources, system font stacks, and an explicit background on every table —
// dark-mode clients invert surfaces otherwise, which is why the mail is a
// warm paper body under the dark brand band (a decision recorded on the
// canvas).
//
// The renderer is PURE: it maps a notifyEvent to HTML, escapes every field
// and picks the severity colour — no I/O, no state, unit-testable. The
// escaping is the renderer's job (text/template does not escape): every
// field passes through html.EscapeString before it reaches the template,
// detail line breaks become <br>.

import (
	"fmt"
	"html"
	"strings"
	"text/template"
)

// emailSeverityColors is the severity axis — the template's only variable
// axis (plan §6): info → muted stone, warn → brass amber, critical → oxide
// red (frame 62's palette). The pill and the 3 px rule under the header band
// are the only severity-shaped parts; everything else is fixed.
var emailSeverityColors = map[string]string{
	"info":     "#a09a8b",
	"warn":     "#e8a33d",
	"critical": "#e0705f",
}

// emailSeverityColor picks the severity colour. An unknown severity falls
// back to the info stone: the emitter's closed vocabulary makes it
// unreachable in practice, and a mail must never fail to render over an
// unexpected label.
func emailSeverityColor(sev string) string {
	if c, ok := emailSeverityColors[sev]; ok {
		return c
	}
	return emailSeverityColors["info"]
}

// The meta grid's value colours (frame 60 renders a dashed TASK faint): the
// ink for a real value, the faint for the em dash.
const (
	emailMetaInk   = "#1a1915"
	emailMetaFaint = "#6f6a5e"
	// emailDash is the mail's "nothing here" marker — the watcher's orDash
	// belongs to the decision table's columns; the mail keeps its own.
	emailDash = "—"
)

// emailMetaColor is the meta grid's value colour for one field.
func emailMetaColor(value string) string {
	if value == emailDash {
		return emailMetaFaint
	}
	return emailMetaInk
}

// emailRenderData is the template's input: every field already escaped by
// the renderer (the template only fills — it never escapes).
type emailRenderData struct {
	Kind         string // kind label, e.g. "engine.down"
	Title        string
	Detail       string // escaped; line breaks already converted to <br>
	Severity     string // lower-case, as emitted ("critical")
	PillLabel    string // upper-case, for the pill ("CRITICAL")
	PillColor    string // hex — pill background AND the 3 px rule
	Project      string // "—" when empty
	ProjectColor string
	Task         string
	TaskColor    string
	Source       string
	When         string
}

// emailTemplateHTML is the mail itself — frame 60's structure at frame 62's
// literal hex: the dark header band (wordmark with the amber "y", severity
// pill at right), the 3 px severity rule beneath it, the white card (kind
// label, title, detail prose, meta grid), the footer (stream pointer, audit
// note, sign-off). The hex values are inline by rule — email clients strip
// stylesheets, and frame 62 pins this template as the palette's source.
const emailTemplateHTML = `<table role="presentation" width="600" cellpadding="0" cellspacing="0" style="width:600px;margin:0 auto;background:#f2f0ea;">
  <tr><td style="background:#100f0d;padding:24px 32px;">
    <table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr>
      <td style="font:600 22px/1 Consolas,Menlo,'Liberation Mono',monospace;color:#e9e5da;letter-spacing:0.01em;">agent<span style="color:#e8a33d;">y</span></td>
      <td align="right" style="font:0/0 sans-serif;"><span style="display:inline-block;background:{{.PillColor}};color:#100f0d;font:600 11px/1 Consolas,Menlo,'Liberation Mono',monospace;letter-spacing:0.12em;padding:6px 10px;border-radius:4px;">{{.PillLabel}}</span></td>
    </tr></table>
  </td></tr>
  <tr><td style="background:{{.PillColor}};height:3px;font-size:0;line-height:0;">&nbsp;</td></tr>
  <tr><td style="padding:24px 32px 0;">
    <table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#ffffff;border:1px solid #e3dfd3;">
      <tr><td style="padding:28px 32px 24px;">
        <div style="font:12px/1 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.08em;margin-bottom:14px;">{{.Kind}}</div>
        {{if .Title}}<div style="font:600 21px/1.3 'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#1a1915;margin-bottom:12px;">{{.Title}}</div>{{end}}
        {{if .Detail}}<div style="font:14px/1.65 'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#1a1915;margin-bottom:24px;">{{.Detail}}</div>{{end}}
        <table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border-top:1px solid #e3dfd3;">
          <tr>
            <td width="104" style="padding:9px 0;font:11px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.1em;border-bottom:1px solid #e3dfd3;">PROJECT</td>
            <td style="padding:9px 0;font:13px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:{{.ProjectColor}};border-bottom:1px solid #e3dfd3;">{{.Project}}</td>
          </tr>
          <tr>
            <td width="104" style="padding:9px 0;font:11px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.1em;border-bottom:1px solid #e3dfd3;">TASK</td>
            <td style="padding:9px 0;font:13px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:{{.TaskColor}};border-bottom:1px solid #e3dfd3;">{{.Task}}</td>
          </tr>
          <tr>
            <td width="104" style="padding:9px 0;font:11px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.1em;border-bottom:1px solid #e3dfd3;">SEVERITY</td>
            <td style="padding:9px 0;font:13px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#1a1915;border-bottom:1px solid #e3dfd3;">{{.Severity}}</td>
          </tr>
          <tr>
            <td width="104" style="padding:9px 0;font:11px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.1em;border-bottom:1px solid #e3dfd3;">SOURCE</td>
            <td style="padding:9px 0;font:13px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#1a1915;border-bottom:1px solid #e3dfd3;">{{.Source}}</td>
          </tr>
          <tr>
            <td width="104" style="padding:9px 0;font:11px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;letter-spacing:0.1em;">WHEN</td>
            <td style="padding:9px 0;font:13px/1.4 Consolas,Menlo,'Liberation Mono',monospace;color:#1a1915;">{{.When}}</td>
          </tr>
        </table>
      </td></tr>
    </table>
  </td></tr>
  <tr><td style="padding:20px 32px 28px;font:12px/1.7 Consolas,Menlo,'Liberation Mono',monospace;color:#6f6a5e;">
    The full stream lives in ~/.local/state/agenty/events.log (<span style="color:#1a1915;">agenty notify tail</span>).<br>
    This send is audited in ~/.local/state/agenty/watch.log.<br><br>
    -- agenty · the email notification channel
  </td></tr>
</table>`

// emailTemplate is parsed once at init — a template that does not parse is
// a startup defect, not a runtime one (template.Must panics at init).
var emailTemplate = template.Must(template.New("email").Parse(emailTemplateHTML))

// renderEmailTemplate fills the template with pre-escaped data. The
// renderer is its only caller; the seam exists so the test mail and any
// future sender share one template — one source of truth.
func renderEmailTemplate(d emailRenderData) (string, error) {
	var b strings.Builder
	if err := emailTemplate.Execute(&b, d); err != nil {
		return "", fmt.Errorf("rendering the email template: %w", err)
	}
	return b.String(), nil
}

// renderEmailHTML maps one event to the styled mail's HTML part: every field
// escaped, the severity colour picked, the meta grid dashed where the event
// carries nothing. Detail line breaks become <br> — the detail is prose and
// may span lines.
func renderEmailHTML(ev notifyEvent) (string, error) {
	project := notifyEmailDash(ev.Project)
	task := notifyEmailDash(ev.Task)
	detail := strings.ReplaceAll(html.EscapeString(strings.TrimSpace(ev.Detail)), "\n", "<br>")
	return renderEmailTemplate(emailRenderData{
		Kind:         html.EscapeString(strings.TrimSpace(ev.Kind)),
		Title:        html.EscapeString(strings.TrimSpace(ev.Title)),
		Detail:       detail,
		Severity:     html.EscapeString(ev.Severity),
		PillLabel:    html.EscapeString(strings.ToUpper(ev.Severity)),
		PillColor:    emailSeverityColor(ev.Severity),
		Project:      html.EscapeString(project),
		ProjectColor: emailMetaColor(project),
		Task:         html.EscapeString(task),
		TaskColor:    emailMetaColor(task),
		Source:       html.EscapeString(ev.Source),
		When:         html.EscapeString(ev.TS),
	})
}
