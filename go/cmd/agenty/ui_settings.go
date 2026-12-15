package main

// LOCA-91 — settings folded into the whole experience (docs/PLAN-web-ui.md
// §3 and §5, doop frame 28).
//
// The Settings screens of `agenty panel` ride the ui server as-is: the ten
// screens' APIs are the panel's own routes, mounted on the ui mux behind the
// UI's sign-in (ui.go) — not a parallel implementation. What is new here is
// the ui's own configuration surface, the access & security card of frame 28:
//
//   - GET /api/ui/access      the resolved knobs (ui.conf > env > defaults),
//                             re-resolved per request so the card shows what
//                             the NEXT start will use, plus the running bind;
//   - PUT /api/ui/access      the card's save: validates each knob the way
//                             startup validates it, then writes ui.conf
//                             through the same line-preserving writer the
//                             panel uses (setConfValueTag + renderConfLines +
//                             writeAtomic), comments and untouched keys
//                             intact;
//   - GET /api/ui/auth-sessions  the signed-in sessions card: the in-memory
//                             tokens' issue/expiry instants, the caller's own
//                             row flagged, no token material echoed.
//
// The save never rebinds the running server: the bind policy runs at startup,
// so every changed knob answers restart_required and the policy reacts on the
// next start (the suite pins exactly that).

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// uiKnobs is the ui.conf catalog — same shape as panelKnobs, so the card's
// save validates and writes through the panel's proven conf machinery.
var uiKnobs = map[string]knobSpec{
	"UI_PORT":            {"int", "port the UI listens on (default 8421)", "8421"},
	"UI_BIND":            {"str", "bind address — 0.0.0.0 by default; a non-loopback bind starts with a loud warning (LOCA-96) — narrow it with --local, --network <addr> or 127.0.0.1", "0.0.0.0"},
	"UI_SESSION_MINUTES": {"int", "session token lifetime in minutes", "480"},
	"UI_TLS_CERT":        {"str", "TLS certificate file — a TLS pair is both files or neither", ""},
	"UI_TLS_KEY":         {"str", "TLS key file matching the certificate above", ""},
	"UI_ALLOW_INSECURE":  {"str", "legacy — non-loopback binds now start with a warning by default (LOCA-96); kept so existing configs keep working", ""},
}

func (s *uiServer) uiConfPath() string { return filepath.Join(s.shell.confDir, "ui.conf") }

// validateUiKnob checks one submitted value: the knob's type, then the ranges
// resolveUISettings enforces at startup — so the card cannot write a value
// the next start would silently drop. Messages name the KEY only, never the
// submitted value (the panel's conf convention).
func validateUiKnob(key, val string) error {
	spec, known := uiKnobs[key]
	if !known {
		return fmt.Errorf("%s: not a ui knob", key)
	}
	if err := validateKnobValue(key, spec.typ, val); err != nil {
		return err
	}
	// The conf format cannot represent control characters (renderConfValue's
	// own rule); refuse here so the card's save fails before the writer does.
	if spec.typ == "str" && strings.ContainsFunc(val, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) {
		return fmt.Errorf("%s: wants a single line of text", key)
	}
	switch key {
	case "UI_PORT":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 || n > 65535 {
			return fmt.Errorf("UI_PORT: wants a port in 0..65535")
		}
	case "UI_SESSION_MINUTES":
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > 43200 {
			return fmt.Errorf("UI_SESSION_MINUTES: wants minutes in 1..43200")
		}
	case "UI_BIND":
		if strings.TrimSpace(val) == "" {
			return fmt.Errorf("UI_BIND: wants a bind address")
		}
	}
	return nil
}

func (s *uiServer) handleUiAccessGet(w http.ResponseWriter, r *http.Request) {
	// Re-resolve at request time: the card reports what the next start will
	// use (file > env > defaults), which is the operator's question — the
	// running server's bind is reported alongside it.
	sett, err := resolveUISettings(s.shell.confDir)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tlsCert, _, tlsErr := resolveUITLS(sett)
	tlsProblem := ""
	if tlsErr != nil {
		tlsProblem = tlsErr.Error()
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   s.uiConfPath(),
		"source": sett.source,
		"resolved": map[string]string{
			"UI_BIND":            sett.bind,
			"UI_PORT":            strconv.Itoa(sett.port),
			"UI_SESSION_MINUTES": strconv.Itoa(sett.sessionMinutes),
			"UI_TLS_CERT":        sett.tlsCert,
			"UI_TLS_KEY":         sett.tlsKey,
			"UI_ALLOW_INSECURE":  sett.allowInsecure,
		},
		"running":     map[string]any{"bind": s.bind, "port": s.port},
		"tls_ok":      tlsCert != "",
		"tls_problem": tlsProblem,
		"note":        "changes to these knobs apply on the next agenty ui start — the bind policy runs at startup",
	})
}

func (s *uiServer) handleUiAccessPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	// The same write mutex the panel's config saves hold: one writer at a
	// time against ui.conf, cheap insurance for a single operator.
	s.shell.wmu.Lock()
	defer s.shell.wmu.Unlock()

	_, lines, err := confKeys(s.uiConfPath(), uiKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	fresh := len(lines) == 0 // ui.conf absent → the file gets a header comment
	changed := []string{}
	for _, key := range sortedKeys(body) {
		if err := validateUiKnob(key, body[key]); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		next, ch, err := setConfValueTag(lines, key, body[key], "agenty ui")
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		lines = next
		if ch {
			changed = append(changed, key)
		}
	}
	backup := ""
	if len(changed) > 0 {
		content := renderConfLines(lines)
		if fresh {
			content = "# agenty ui settings — written by `agenty ui` (LOCA-87).\n" +
				"# Precedence: this file > environment > built-in defaults (watch.conf's contract).\n" +
				content
		}
		backup, err = writeAtomic(s.uiConfPath(), content)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=%v backup=%s", s.uiConfPath(),
			strings.Join(changed, ","), orNone(backup))
	}
	resp := map[string]any{
		"ok":      true,
		"changed": changed,
		"keys":    confKeysFromLines(lines, uiKnobs),
		// Every access knob takes effect at startup — the bind policy, the
		// TTL and the TLS pair are resolved once per process.
		"restart_required": len(changed) > 0,
		"note":             "changes apply on the next agenty ui start",
	}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}

func (s *uiServer) handleUiAuthSessions(w http.ResponseWriter, r *http.Request) {
	tok := s.sessionToken(r)
	rows := s.store.rows()
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"user":       s.user,
			"issued_at":  row.issued.UTC().Format(time.RFC3339),
			"expires_at": row.exp.UTC().Format(time.RFC3339),
			// constant-time so the flag leaks neither the token nor which
			// one matched (the store's own hardening, LOCA-32).
			"this_session": subtle.ConstantTimeCompare([]byte(row.tok), []byte(tok)) == 1,
		})
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"sessions": out,
		"note":     "in-memory tokens only — a restart signs everyone out",
	})
}
