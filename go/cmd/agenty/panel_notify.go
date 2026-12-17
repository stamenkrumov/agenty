package main

// The notifications API surface (LOCA-124, PLAN-notifications §2.1/§3):
// the event tail and the notify.conf config, behind the same auth as the
// rest of the panel.
//
//	GET  /api/notify/events    — the stream tail (last N parsed lines,
//	                             corrupt ones skipped and counted)
//	GET  /api/config/notify    — the knobs, secrets masked; seeds the file
//	                             from the template when missing (mode 0600)
//	PUT  /api/config/notify    — the same line-preserving writer the other
//	                             conf faces use (setConfValue + writeAtomic),
//	                             0600 for created files, the "********"
//	                             sentinel keeps a stored secret untouched.
//
// Both faces are additive to the watcher: they never touch events.log, and
// a machine that never opens this screen grows no notify.conf — which is
// also the emitter's automatic gate (notify.go).

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// notifyKnobs is the catalog the writer and the view builder work from.
// Types are the writer's (int / str); NOTIFY_FILTER_KINDS is a comma list
// of kind names, validated by the channels that read it (LOCA-126/127),
// not here — the writer rejects only what the conf format cannot hold.
var notifyKnobs = map[string]knobSpec{
	"NOTIFY_BROWSER_ENABLED": {"int", "1 = show in-tab notifications while a web UI tab is open", "0"},
	"NOTIFY_EMAIL_ENABLED":   {"int", "1 = send the filtered events by SMTP", "0"},
	"NOTIFY_SMTP_HOST":       {"str", "SMTP host", ""},
	"NOTIFY_SMTP_PORT":       {"int", "SMTP port (587 STARTTLS, 465 implicit TLS)", "587"},
	"NOTIFY_SMTP_SECURITY":   {"str", "starttls | tls | none", "starttls"},
	"NOTIFY_SMTP_FROM":       {"str", "from address", ""},
	"NOTIFY_SMTP_TO":         {"str", "recipients, comma-separated", ""},
	"NOTIFY_SMTP_PASSWORD":   {"str", "SMTP password (masked on every read; the ******** sentinel keeps the stored value)", ""},
	"NOTIFY_FILTER_KINDS":    {"str", "comma-separated event kinds the channels deliver (empty = every kind)", "task.blocked,queue.exhausted,session.stalled,engine.down,watcher.error,deploy.failed"},
}

func (p *panel) notifyPath() string { return filepath.Join(p.confDir, "notify.conf") }

// notifySeed writes the template when the file is missing — mode 0600,
// because the real file carries the SMTP password. Never overwrites: an
// existing file (filled in, hand-edited, however it got there) is left
// byte-for-byte alone. writeAtomicMode's idempotent no-op covers the race
// of two seeds landing together.
func (p *panel) notifySeed() error {
	if _, err := os.Stat(p.notifyPath()); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	_, err := writeAtomicMode(p.notifyPath(), notifyTemplate, 0o600)
	return err
}

// maskNotifySecrets replaces every secret-shaped knob value with the mask
// sentinel and flags it, so the UI renders a secret field (the same rule
// the MCP allowlist uses, LOCA-30: a secret is rotated only by sending a
// new value — sending the mask back is the no-op path).
func maskNotifySecrets(keys map[string]knobView) {
	for k, v := range keys {
		if secretKeyName(k) {
			v.Value = secretMask
			v.Secret = true
			keys[k] = v
		}
	}
}

func (p *panel) handleNotifyConfigGet(w http.ResponseWriter, r *http.Request) {
	if err := p.notifySeed(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	keys, _, err := confKeys(p.notifyPath(), notifyKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	maskNotifySecrets(keys)
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "path": p.notifyPath(), "keys": keys})
}

func (p *panel) handleNotifyConfigPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	// seed first: editing an absent file would write only the submitted keys
	// and lose the template's shape and comments.
	if err := p.notifySeed(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	keys, lines, err := confKeys(p.notifyPath(), notifyKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	changed := []string{}
	for _, key := range sortedKeys(body) {
		val := body[key]
		// the mask sentinel means "keep the stored value" (LOCA-30's rule)
		if val == secretMask && secretKeyName(key) {
			continue
		}
		// editable when catalogued or already present in the file
		spec, known := notifyKnobs[key]
		inFile := false
		for _, raw := range lines {
			if confLineKey(raw) == key {
				inFile = true
				break
			}
		}
		if !known && !inFile {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s: not a known notify.conf knob", key))
			return
		}
		typ := "raw"
		if known {
			typ = spec.typ
		} else if v, ok := keys[key]; ok {
			typ = v.Type
		}
		if err := validateKnobValue(key, typ, val); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		next, ch, err := setConfValue(lines, key, val)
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
		backup, err = writeAtomicMode(p.notifyPath(), renderConfLines(lines), 0o600)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=%v backup=%s", p.notifyPath(), strings.Join(changed, ","), orNone(backup))
	}
	newKeys := confKeysFromLines(lines, notifyKnobs)
	maskNotifySecrets(newKeys)
	resp := map[string]any{"ok": true, "changed": changed, "keys": newKeys}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}

// handleNotifyBrowserGet reports the browser channel's server-side truth
// (LOCA-126, doop frame 41): whether THIS request's origin is a secure
// context at all. The Notification API and service workers are refused on a
// cleartext non-loopback origin — saying so beats a button that silently
// does nothing. Also the channel's config state: the enabled knob and the
// effective filter kinds the open tab delivers (empty filter = every kind).
// Read-only and non-seeding: an absent notify.conf is the never-opted-in
// state, and the catalog defaults answer for it.
func (p *panel) handleNotifyBrowserGet(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	secure := r.TLS != nil || isLoopbackBind(host)
	reason := ""
	if !secure {
		reason = "cleartext origin — the Notification API and service workers need a secure context (https, or loopback)"
	}
	// A read error here means an unreadable file; the defaults are still the
	// honest answer for a status face (the config face owns seeding).
	lines, _ := readConfLines(p.notifyPath())
	keys := confKeysFromLines(lines, notifyKnobs)
	enabled := keys["NOTIFY_BROWSER_ENABLED"].Value
	if enabled != "1" {
		enabled = "0"
	}
	kinds := notifyFilterKinds(keys["NOTIFY_FILTER_KINDS"].Value)
	if len(kinds) == 0 {
		kinds = notifyKindList() // empty filter = every kind
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":        true,
		"supported": secure,
		"reason":    reason,
		"enabled":   enabled,
		"kinds":     kinds,
	})
}

// handleNotifyEventsGet serves the stream tail. ?lines=N (default 50,
// clamped to 500) picks the window; corrupt lines never fail the read —
// they are skipped and reported as "skipped", the honest shape of a file
// whose writer crashed mid-line.
func (p *panel) handleNotifyEventsGet(w http.ResponseWriter, r *http.Request) {
	n := 50
	if q := r.URL.Query().Get("lines"); q != "" {
		v, err := strconv.Atoi(q)
		if err != nil || v < 1 {
			jsonError(w, http.StatusBadRequest, "lines: wants a positive integer")
			return
		}
		if v > 500 {
			v = 500
		}
		n = v
	}
	cfg := loadCfg()
	events, skipped, err := notifyTail(cfg, n)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":      true,
		"path":    notifyEventsPath(cfg),
		"count":   len(events),
		"skipped": skipped,
		"events":  events,
	})
}
