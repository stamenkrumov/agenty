package main

// The settings panel's config surface (LOCA-30).
//
// The panel edits the SAME files the running watcher already reads, so the
// daemon needs no new restart contract: a panel save IS the config change,
// observed on the watcher's next pass (it re-reads every file fresh).
//
//	watch.conf      — knob edits, line-preserving: comments and the quoting
//	                  of untouched lines survive byte-for-byte, and what we
//	                  write parses through the watcher's own applyConf
//	                  (pinned by TestPanelConfRoundTrip in panel_test.go).
//	prompt-*.md     — whole-file text replacement.
//	mcp-keep.json  — allowlist edits with secrets masked on read; the
//	                  "********" sentinel means "leave the stored value
//	                  alone", so a rotated secret is the only write path
//	                  that touches one.
//	panel.conf     — the panel's own knobs (port / bind / session TTL).
//
// Every write is atomic (temp file + rename in the same directory) and
// backs the replaced file up as <name>.bak-pre-panel-<UTC stamp> — the
// same *.bak-* convention install.sh and the operator's own edits leave.
// A save that changes nothing is a complete no-op: no write, no backup
// (the idempotence contract install.sh holds itself to).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

const (
	// secretMask is the value GET hands out for a secret field and the value
	// PUT interprets as "unchanged". A client that wants to rotate a secret
	// sends a NEW value; sending the mask back is the no-op path.
	secretMask = "********"
	// backupTag is the marker in every panel-created backup name.
	backupTag = ".bak-pre-panel-"
)

// panelConfigDir resolves the config directory the same way the watcher
// does: AGENTY_CONFIG_DIR when set, ~/.config/agenty otherwise.
func panelConfigDir() string {
	if v := os.Getenv("AGENTY_CONFIG_DIR"); v != "" {
		return v
	}
	return filepath.Join(os.Getenv("HOME"), ".config", "agenty")
}

// ---------------------------------------------------------------------------
// knob catalog — which conf keys the panel knows, their type and doc.
// A key present in the file but not in the catalog is still readable and
// editable (type "raw"); a catalog key missing from the file is appended on
// the first changed save.
// ---------------------------------------------------------------------------

type knobSpec struct {
	typ string // "int" | "autoInt" | "str"
	doc string
	def string
}

var watchKnobs = map[string]knobSpec{
	"WATCH_POLL":                    {"int", "loop interval (seconds)", "20"},
	"WATCH_ROTATE_COOLDOWN":         {"int", "min seconds between rotations of one project", "60"},
	"WATCH_ROTATE_GRACE":            {"int", "C-c sent -> hard kill if still alive (seconds)", "180"},
	"WATCH_SPAWN_COOLDOWN":          {"int", "min seconds between spawns of one project", "300"},
	"WATCH_SPAWN_BACKOFF_MAX":       {"int", "cap of the x2 backoff after no-op check sessions", "1800"},
	"WATCH_IDLE_SAMPLES":            {"int", "(legacy) kept for back-compat; the gate is slot-based now", "10"},
	"WATCH_TOP_IDLE_SAMPLES":        {"int", "(legacy) kept for back-compat", "3"},
	"WATCH_DONE_COOLDOWN":           {"int", "min seconds between done-marker rotations (churn guard)", "1800"},
	"WATCH_STUCK_MIN":               {"int", "reclaim a RUNNING session stuck at the input box after this many minutes", "10"},
	"WATCH_STALL_MIN":               {"int", "reclaim a RUNNING session with no markers and no activity after this many minutes", "120"},
	"WATCH_FAST_DONE_MIN":           {"int", "a .agenty-done sooner than this after spawn is a SUSPECT verdict (diagnostic)", "3"},
	"WATCH_INTERRUPT_MIN":           {"int", "interrupted-session auto-recovery threshold (minutes)", "10"},
	"WATCH_BOARD_REST":              {"int", "board REST pre-check toggle", "1"},
	"WATCH_BOARD_EMPTY_COOLDOWN":    {"int", "min seconds between board-empty re-checks", "900"},
	"WATCH_AUTOPARK_STREAK":         {"int", "consecutive no-progress deferral rotations before the auto-park; 0 disables", "3"},
	"WATCH_AUTOPARK_RETRY":          {"int", "seconds after the park before the valve returns the task to Todo", "7200"},
	"WATCH_AUTOPARK_RETRY_MAX":      {"int", "cap of the doubling retry interval", "86400"},
	"WATCH_PREEMPT":                 {"int", "1 = top project reclaims a lower-priority session only when the box is FULL", "1"},
	"WATCH_ALLOW_ATTACHED_ROTATION": {"int", "1 = rotate even if a human is attached", "0"},
	"WATCH_MIN_FREE_MEM_KB":         {"int", "spawn gate: minimum free memory (KB)", "8000000"},
	"WATCH_VERIFY_FRESH_WINDOW":     {"int", "handoff freshness window (seconds)", "120"},
	"WATCH_DRY_RUN":                 {"int", "1 = decide + log only, act on nothing", "0"},
	"WATCH_SCAN_DIRS":               {"str", "dirs scanned (depth <= 3) for project markers — the opt-in registry", "$HOME/work"},
	"WATCH_HANDOFF_NAME":            {"str", "handoff marker file name", "HANDOFF.md"},
	"WATCH_NEW_SESSION_MODE":        {"str", "\"\" = interactive REPL (default), \"-p\" = headless", ""},
	"WATCH_BOARD_API":               {"str", "board REST API override", ""},
	"WATCH_BOARD_MCP_CFG":           {"str", "mcp-keep.json path used for board credentials", ""},
	"WATCH_BOARD_MAP":               {"str", "paca-projects.json path", ""},
	"WATCH_PRIORITY":                {"str", "per-project priority map \"name=score name=score\" (higher first)", ""},
	"WATCH_PRIORITY_DEFAULT":        {"str", "score for unlisted projects", "5"},
	"WATCH_MAX_SESSIONS":            {"autoInt", "concurrency ceiling: auto (KV-cache max) or a pinned int", "auto"},
	"WATCH_MAX_SESSIONS_FALLBACK":   {"str", "ceiling used when auto cannot read the engine metric", "3"},
}

var panelKnobs = map[string]knobSpec{
	"PANEL_PORT":            {"int", "port the panel listens on (design default 8420)", "8420"},
	"PANEL_BIND":            {"str", "bind address — loopback by default; a non-loopback bind is refused without PANEL_ALLOW_NON_LOOPBACK=1", "127.0.0.1"},
	"PANEL_SESSION_MINUTES": {"int", "session token lifetime in minutes", "480"},
}

// knobView is one knob as the API renders it.
type knobView struct {
	Type    string `json:"type"`
	Value   string `json:"value"`
	Doc     string `json:"doc,omitempty"`
	Default string `json:"default,omitempty"`
	InFile  bool   `json:"in_file"`
	// Secret flags a credential-carrying knob (LOCA-124: the notify
	// surface masks NOTIFY_SMTP_PASSWORD with secretMask and sets this so
	// the UI renders a secret field). omitempty keeps every other surface's
	// JSON byte-identical — nothing else sets it.
	Secret bool `json:"secret,omitempty"`
}

// ---------------------------------------------------------------------------
// conf line engine — KEY=VALUE parsing that mirrors the watcher's own
// confValue semantics (main.go) so panel writes and watcher reads agree.
// ---------------------------------------------------------------------------

// splitConfValue splits the text after '=' into the literal value token and
// the verbatim tail (inline comment / trailing whitespace). Mirrors
// confValue: a quoted value ends at its closing quote; an unquoted value
// ends at a whitespace-preceded " #" comment.
func splitConfValue(rest string) (tok, tail string) {
	if len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'') {
		q := rest[0]
		if end := strings.IndexByte(rest[1:], q); end >= 0 {
			return rest[:end+2], rest[end+2:]
		}
		return rest, "" // unterminated quote — treat the rest as the value
	}
	if i := strings.Index(rest, " #"); i >= 0 {
		tok = strings.TrimRight(rest[:i], " \t")
		return tok, rest[len(tok):]
	}
	tok = strings.TrimRight(rest, " \t")
	return tok, rest[len(tok):]
}

// renderConfValue picks the literal token for a new value: bare when it is
// safe, double-quoted when it holds characters bash (and confValue) would
// split on, single-quoted when it contains a double quote but no single
// quote. Values carrying both quote styles, newlines or control characters
// cannot be represented in the conf format and are rejected.
func renderConfValue(v string) (string, error) {
	if v == "" {
		// An empty value is written QUOTED: bare, the writer's own marker
		// comment after `KEY=` would read back as the value on the next
		// parse (LOCA-91 — the access card clears the TLS knobs this way).
		return `""`, nil
	}
	if strings.ContainsAny(v, "\n\r\x00") {
		return "", fmt.Errorf("value contains control characters")
	}
	if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("value contains control characters")
	}
	hasD, hasS := strings.Contains(v, "\""), strings.Contains(v, "'")
	if hasD && hasS {
		return "", fmt.Errorf("value contains both quote styles — the conf format cannot represent it")
	}
	if hasS {
		return "'" + v + "'", nil // single quotes: literal for bash and confValue alike
	}
	if strings.ContainsAny(v, " \t$#") {
		return "\"" + v + "\"", nil
	}
	return v, nil
}

// setConfValue applies one key=newVal to the conf lines. It reports whether
// anything changed; a key whose parsed value already equals newVal is a
// no-op even when the quoting style differs (idempotence: the UI reads
// parsed values and sends them back, and the file must not churn).
func setConfValue(lines []string, key, newVal string) ([]string, bool, error) {
	return setConfValueTag(lines, key, newVal, "agenty panel")
}

// setConfValueTag is setConfValue with the author named in the marker
// comment appended for a key that is not in the file yet: the panel's saves
// say "agenty panel" (the byte-identical default above), the setup wizard
// (LOCA-50) says "agenty setup", so a conf file records which face added
// what. Everything else — parsing, idempotence, quoting — is shared.
func setConfValueTag(lines []string, key, newVal, author string) ([]string, bool, error) {
	tok, err := renderConfValue(newVal)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", key, err)
	}
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		eq := strings.Index(t, "=")
		if eq <= 0 {
			continue
		}
		if strings.TrimSpace(t[:eq]) != key || !isIdent(key) {
			continue
		}
		eqRaw := strings.Index(raw, "=")
		rest := raw[eqRaw+1:]
		lead := rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))]
		rest2 := strings.TrimLeft(rest, " \t")
		oldTok, _ := splitConfValue(rest2)
		if confValue(oldTok) == newVal {
			return lines, false, nil // parsed value identical → no-op
		}
		out := make([]string, len(lines))
		copy(out, lines)
		// rewrite this line only: keep the '=' prefix spacing and the verbatim tail
		out[i] = raw[:eqRaw+1] + lead + tok + rest2[len(oldTok):]
		return out, true, nil
	}
	// not present: append it with a dated marker comment
	out := make([]string, 0, len(lines)+2)
	out = append(out, lines...)
	out = append(out, fmt.Sprintf("%s=%s   # added by %s %s", key, tok, author,
		time.Now().UTC().Format("2006-01-02")))
	return out, true, nil
}

// validateKnobValue checks a submitted value against the knob's type.
// Error messages name the KEY only — never the submitted value, which could
// be anything the operator pasted into the wrong field (secrets included).
func validateKnobValue(key, typ, val string) error {
	switch typ {
	case "int":
		if _, err := atoiSafe(val); err != nil {
			return fmt.Errorf("%s: wants an integer", key)
		}
	case "autoInt":
		if val != "auto" {
			if _, err := atoiSafe(val); err != nil {
				return fmt.Errorf("%s: wants \"auto\" or an integer", key)
			}
		}
	}
	// "str"/"raw": renderConfValue (inside setConfValue) rejects the
	// unrepresentable shapes; everything else is operator-controlled text.
	return nil
}

// confKeys renders the full knob view of a conf file: every key present in
// the file (typed from the catalog, "raw" when unlisted) plus every catalog
// key missing from the file (value = built-in default, in_file = false).
func confKeys(path string, catalog map[string]knobSpec) (map[string]knobView, []string, error) {
	lines, err := readConfLines(path)
	if err != nil {
		return nil, nil, err
	}
	return confKeysFromLines(lines, catalog), lines, nil
}

// confKeysFromLines is the view builder over parsed conf lines (PUT handlers
// rebuild it from their in-memory lines after editing).
func confKeysFromLines(lines []string, catalog map[string]knobSpec) map[string]knobView {
	keys := map[string]knobView{}
	inFile := map[string]bool{}
	for _, raw := range lines {
		key := confLineKey(raw)
		if key == "" || inFile[key] {
			continue
		}
		inFile[key] = true
		eq := strings.Index(raw, "=")
		rest := strings.TrimLeft(raw[eq+1:], " \t")
		tok, _ := splitConfValue(rest)
		spec, known := catalog[key]
		v := knobView{Type: "raw", Value: confValue(tok), InFile: true}
		if known {
			v.Type, v.Doc, v.Default = spec.typ, spec.doc, spec.def
		}
		keys[key] = v
	}
	for key, spec := range catalog {
		if inFile[key] {
			continue
		}
		keys[key] = knobView{Type: spec.typ, Value: spec.def, Doc: spec.doc, Default: spec.def}
	}
	return keys
}

func readConfLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // an absent conf file is the seeded-fresh state
		}
		return nil, err
	}
	text := string(b)
	lines := strings.Split(text, "\n")
	// a trailing newline yields a final empty element — drop it so joins are lossless
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines, nil
}

func renderConfLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// ---------------------------------------------------------------------------
// atomic write with backup
// ---------------------------------------------------------------------------

// writeAtomic replaces path with content: backs the current file up as
// <path>.bak-pre-panel-<UTC stamp> (preserving its mode), writes a temp
// file in the same directory and renames it over the target. When the file
// is absent or the content already matches, nothing is written and the
// returned backup path is "".
func writeAtomic(path, content string) (string, error) {
	return writeAtomicMode(path, content, 0o644)
}

// writeAtomicMode is writeAtomic with the mode for NEWLY created files
// (existing files always keep their current mode — a replacement must not
// silently widen or narrow permissions).
func writeAtomicMode(path, content string, newMode os.FileMode) (string, error) {
	return writeAtomicModeTag(path, content, newMode, backupTag)
}

// writeAtomicModeTag is writeAtomicMode with the backup tag: the panel
// saves its own backups under .bak-pre-panel-, the setup wizard (LOCA-49)
// under .bak-pre-wizard- so an operator can tell at a glance which face
// wrote what. Everything else — mode preservation, idempotent no-op,
// atomic temp+rename — is shared, so panel behaviour is byte-identical.
func writeAtomicModeTag(path, content string, newMode os.FileMode, tag string) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	mode := newMode
	cur, curErr := os.ReadFile(path)
	if curErr == nil {
		if string(cur) == content {
			return "", nil // idempotent no-op
		}
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
	}
	backup := ""
	if curErr == nil {
		backup = uniqueBackupPathTag(path, tag)
		if err := os.WriteFile(backup, cur, mode); err != nil {
			return "", fmt.Errorf("backup %s: %w", backup, err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".panel-tmp-*")
	if err != nil {
		return backup, err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return backup, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return backup, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return backup, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return backup, err
	}
	return backup, nil
}

// uniqueBackupPath builds <path>.bak-pre-panel-<stamp>, suffixing -2, -3…
// when two saves land in the same second.
func uniqueBackupPath(path string) string {
	return uniqueBackupPathTag(path, backupTag)
}

// uniqueBackupPathTag is uniqueBackupPath with the backup tag (see
// writeAtomicModeTag).
func uniqueBackupPathTag(path, tag string) string {
	stamp := time.Now().UTC().Format("20060102-150405")
	cand := path + tag + stamp
	for i := 2; ; i++ {
		if _, err := os.Stat(cand); err != nil {
			return cand
		}
		cand = fmt.Sprintf("%s-%d", path+tag+stamp, i)
	}
}

// ---------------------------------------------------------------------------
// MCP allowlist — masked reads, sentinel-preserving writes
// ---------------------------------------------------------------------------

// secretKeyName reports whether an env/headers key name looks like it
// carries a credential. Key-name based on purpose: the values themselves
// are opaque and shape-sniffing them would both leak and miss.
func secretKeyName(k string) bool {
	u := strings.ToUpper(k)
	for _, s := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "APIKEY", "API_KEY", "CREDENTIAL", "AUTH"} {
		if strings.Contains(u, s) {
			return true
		}
	}
	return false
}

// maskMCP returns a display copy of the parsed mcp-keep document with
// every secret-shaped env/headers value replaced by the mask, plus the
// dotted paths that were masked (the UI renders those as secret fields).
func maskMCP(doc map[string]any) (map[string]any, []string) {
	out, _ := deepCopyJSON(doc).(map[string]any)
	masked := []string{}
	servers, _ := out["mcpServers"].(map[string]any)
	for name, srvAny := range servers {
		srv, _ := srvAny.(map[string]any)
		if srv == nil {
			continue
		}
		for _, section := range []string{"env", "headers"} {
			sec, _ := srv[section].(map[string]any)
			if sec == nil {
				continue
			}
			for k, v := range sec {
				if _, ok := v.(string); ok && secretKeyName(k) {
					sec[k] = secretMask
					masked = append(masked, fmt.Sprintf("%s.%s.%s", name, section, k))
				}
			}
		}
	}
	sort.Strings(masked)
	return out, masked
}

// mergeMCP applies a submitted servers document over the existing one.
// Secret-shaped fields submitted as the mask sentinel keep their stored
// value; any other submitted value is taken as-is (that is the rotation
// path). Returns the merged document and whether it differs semantically
// from the existing one (an unchanged merge is a no-op write).
func mergeMCP(existing map[string]any, submitted map[string]any) (map[string]any, bool, error) {
	out, _ := deepCopyJSON(existing).(map[string]any)
	newServers, _ := out["mcpServers"].(map[string]any)
	if newServers == nil {
		newServers = map[string]any{}
		out["mcpServers"] = newServers
	}
	subServers, ok := submitted["servers"].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("body must carry a \"servers\" object")
	}
	// validate the submitted shape up front
	names := make([]string, 0, len(subServers))
	for name := range subServers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		srv, err := validateMCPService(name, subServers[name])
		if err != nil {
			return nil, false, err
		}
		_ = srv
	}
	for _, name := range names {
		sub, _ := subServers[name].(map[string]any)
		old, oldOK := newServers[name].(map[string]any)
		merged := map[string]any{}
		// plain fields: command / type / url / args come from the submission
		for _, f := range []string{"command", "type", "url"} {
			if v, ok := sub[f].(string); ok {
				merged[f] = v
			}
		}
		if args, ok := sub["args"].([]any); ok {
			merged["args"] = args
		}
		// env / headers: sentinels preserve, everything else sets
		for _, section := range []string{"env", "headers"} {
			subSec, _ := sub[section].(map[string]any)
			oldSec, _ := old[section].(map[string]any)
			newSec := map[string]any{}
			if oldOK && oldSec != nil && subSec == nil {
				newSec, _ = deepCopyJSON(oldSec).(map[string]any)
			}
			for k, v := range subSec {
				if sv, ok := v.(string); ok && sv == secretMask {
					if ov, has := oldSec[k]; has && oldOK {
						newSec[k] = ov // sentinel: keep the stored secret
					}
					continue
				}
				newSec[k] = v
			}
			if len(newSec) > 0 {
				merged[section] = newSec
			}
		}
		newServers[name] = merged
	}
	// servers absent from the submission are removed (full-document semantics)
	for name := range newServers {
		if _, still := subServers[name]; !still {
			delete(newServers, name)
		}
	}
	changed := !reflect.DeepEqual(existing, out)
	return out, changed, nil
}

// validateMCPService type-checks one submitted server entry.
func validateMCPService(name string, v any) (map[string]any, error) {
	srv, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("server %q: must be an object", name)
	}
	for _, f := range []string{"command", "type", "url"} {
		if fV, has := srv[f]; has {
			if _, ok := fV.(string); !ok {
				return nil, fmt.Errorf("server %q: %s must be a string", name, f)
			}
		}
	}
	if args, has := srv["args"]; has {
		list, ok := args.([]any)
		if !ok {
			return nil, fmt.Errorf("server %q: args must be an array", name)
		}
		for _, a := range list {
			if _, ok := a.(string); !ok {
				return nil, fmt.Errorf("server %q: args entries must be strings", name)
			}
		}
	}
	for _, section := range []string{"env", "headers"} {
		sec, has := srv[section]
		if !has {
			continue
		}
		m, ok := sec.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("server %q: %s must be an object", name, section)
		}
		for k, v := range m {
			if _, ok := v.(string); !ok {
				return nil, fmt.Errorf("server %q: %s.%s must be a string", name, section, k)
			}
		}
	}
	return srv, nil
}

func deepCopyJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

func marshalMCP(doc map[string]any) (string, error) {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}
