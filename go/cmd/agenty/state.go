package main

// Per-project state JSON, session markers and session naming — the wire
// compatibility surface (watch.sh lines 256–307). The state file format and
// the marker files are read AND written by the bash watcher, the wrapper and
// the sessions themselves, so every byte of the format matters:
//
//   state file:  $WATCH_STATE_DIR/<sha256(project)[0:8]>.json
//   ensure_state creates `{"project": "<path>"}` in jq's `jq -n` output
//   format (2-space indent, trailing newline) — the parity harness
//   byte-compares the oracle's file against the Go port's.
//
//   marker file: <project>/.agenty-session (or the pre-rename
//                .local-claude-session, LOCA-14 transitional), lines
//                session= / project= / started= (+ restored= for orphan
//                recovery).

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const legacyMarkerPrefix = ".local-claude-" // LOCA-14 transitional read-only fallback

// stateFileFor mirrors state_file_for(): sha256(project)[0:8] + ".json".
func (w *watcher) stateFileFor(proj string) string {
	sum := sha256.Sum256([]byte(proj))
	return filepath.Join(w.cfg.WatchStateDir, hex.EncodeToString(sum[:])[:8]+".json")
}

// ensureState mirrors ensure_state(): create the state file when missing, in
// the exact output format of `jq -n --arg p "$2" '{project: $p}'`. NOT gated
// by SIM_STATE — the oracle's --status creates it (parity fixture A proves
// this), which is the one sanctioned state write of the read-only view.
func (w *watcher) ensureState(sf, proj string) {
	if _, err := os.Stat(sf); err == nil {
		return
	}
	body := "{\n  \"project\": " + jqString(proj) + "\n}\n"
	// The state dir exists (main() mkdir -p's it; the oracle does the same).
	if err := os.WriteFile(sf, []byte(body), 0o644); err != nil {
		w.warnf("ensure_state: %v", err)
	}
}

// jqString renders a Go string the way jq's --arg + JSON output does:
// escapes " \ and control chars (\b \f \n \r \t, else \u00xx), leaves UTF-8
// as-is, never escapes < > & (jq has no HTML escaping).
func jqString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString("\\\"")
		case '\\':
			b.WriteString("\\\\")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		case 0x08:
			b.WriteString("\\b")
		case 0x0c:
			b.WriteString("\\f")
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, "\\u%04x", r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// stGet mirrors st_get(): jq -r --arg f FIELD --arg d DEF '.[$f] // $d' with
// the bash wrapper's `[[ -n "$v" ]] || v=DEF` — so missing file, missing
// field, null, false and the empty string all read as the default. Numbers
// come back as their literal text (jq -r on a json number), which is what
// the state comparisons and the status table render.
func (w *watcher) stGet(file, field, def string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return def
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return def
	}
	m, ok := v.(map[string]any)
	if !ok {
		return def
	}
	fv, ok := m[field]
	if !ok || fv == nil {
		return def
	}
	switch x := fv.(type) {
	case bool:
		if !x {
			return def // jq `//`: false is falsy
		}
		return "true"
	case string:
		if x == "" {
			return def // bash [[ -n ]] check after jq -r
		}
		return x
	default:
		return fmt.Sprintf("%v", x) // json.Number keeps its literal text
	}
}

// stSet mirrors st_set() (watch.sh 265–275): gated by SIM_STATE — the
// --status view (SIM_STATE=0) NEVER writes state (parity: golden contracts
// "no spawn state written"). With simulation on, the file is rewritten in
// jq's exact output format (jqSetString) through a fresh 0600 temp in the
// state dir, then renamed over the target — the oracle's
// `mktemp "$WATCH_STATE_DIR/.tmp.XXXXXX"` + `jq … > tmp` + `mv -f` dance.
// Any jq failure (missing/unreadable file, parse error, non-object top
// level) leaves the original untouched and still returns success, as the
// oracle's `|| { rm -f tmp; }` branch does under `set -u` (no `-e`).
func (w *watcher) stSet(file, field, value string) {
	if w.simState == 0 {
		return // read-only view: no state writes, ever
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return // jq cannot read the file → no write, rc still 0
	}
	out, ok := jqSetString(string(b), field, value)
	if !ok {
		return // jq error → the oracle rm's its temp and writes nothing
	}
	tmp, err := os.CreateTemp(w.cfg.WatchStateDir, ".tmp.*")
	if err != nil {
		return // mktemp failed → the oracle's `|| return 0`
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(out); err != nil {
		tmp.Close()
		os.Remove(name)
		return
	}
	tmp.Close()
	// A failed rename leaves the temp behind and succeeds silently — the
	// oracle's `mv -f` failure is swallowed the same way (return 0).
	os.Rename(name, file)
}

// ---------------------------------------------------------------------------
// jq-format rewrite core — `jq --arg f FIELD --arg v VALUE '.[$f] = $v'`
// ---------------------------------------------------------------------------

// jqSetString applies the assignment to every top-level JSON value in
// `input` and renders the results the way jq 1.7 does: 2-space indent, key
// order preserved (a replaced key keeps its position, a new one is
// appended), number literals kept byte-for-byte, jq string escaping, empty
// containers inline, one trailing newline per value. ok=false mirrors jq
// exiting non-zero (the caller then writes nothing): unparseable input, a
// non-object top level (jq "cannot index array/string/number/bool with
// string"), or garbage trailing a valid first value. Null and empty input
// are jq's documented edges and ARE handled: null behaves as an empty
// object, zero values produce zero output (st_set then leaves an empty
// file behind, exactly as the oracle's `mv` of an empty temp would).
// The goldens in state_test.go were captured from the real jq on this box.
func jqSetString(input, field, value string) (string, bool) {
	p := &jqParser{s: input}
	var out strings.Builder
	for {
		p.skipWS()
		if p.i >= len(p.s) {
			break
		}
		v, ok := p.value()
		if !ok {
			return "", false
		}
		nv, ok := jqSetField(v, field, value)
		if !ok {
			return "", false
		}
		out.WriteString(jqRender(nv, 0))
		out.WriteString("\n")
	}
	return out.String(), true
}

type jqVal struct {
	kind  byte   // 's' string, 'n' number, 'b' bool, 'z' null, 'a' array, 'o' object
	s     string // string content (decoded), number literal, or "true"/"false"
	items []*jqVal
	keys  []string
	vals  []*jqVal
}

// jqSetField sets `field` to the JSON string `value`. Only objects (and
// null, which jq treats as an empty object for assignment) can be indexed;
// anything else is a jq error.
func jqSetField(v *jqVal, field, value string) (*jqVal, bool) {
	str := &jqVal{kind: 's', s: value}
	switch v.kind {
	case 'o':
		for k, ek := range v.keys {
			if ek == field {
				v.vals[k] = str
				return v, true
			}
		}
		v.keys = append(v.keys, field)
		v.vals = append(v.vals, str)
		return v, true
	case 'z':
		return &jqVal{kind: 'o', keys: []string{field}, vals: []*jqVal{str}}, true
	}
	return nil, false
}

// jqRender renders a value in jq's pretty format at the given indent depth.
func jqRender(v *jqVal, depth int) string {
	pad := strings.Repeat("  ", depth)
	inner := strings.Repeat("  ", depth+1)
	switch v.kind {
	case 's':
		return jqString(v.s)
	case 'n', 'b':
		return v.s // number literals and true/false pass through as written
	case 'z':
		return "null"
	case 'a':
		if len(v.items) == 0 {
			return "[]"
		}
		var b strings.Builder
		b.WriteString("[\n")
		for i, it := range v.items {
			b.WriteString(inner)
			b.WriteString(jqRender(it, depth+1))
			if i < len(v.items)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(pad)
		b.WriteString("]")
		return b.String()
	default: // 'o'
		if len(v.keys) == 0 {
			return "{}"
		}
		var b strings.Builder
		b.WriteString("{\n")
		for i, k := range v.keys {
			b.WriteString(inner)
			b.WriteString(jqString(k))
			b.WriteString(": ")
			b.WriteString(jqRender(v.vals[i], depth+1))
			if i < len(v.keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(pad)
		b.WriteString("}")
		return b.String()
	}
}

// jqParser is a minimal recursive-descent JSON parser: enough to accept
// exactly what jq accepts in a state file, preserving key order and number
// literals, and rejecting anything else (jq would error → no write).
type jqParser struct {
	s string
	i int
}

func (p *jqParser) skipWS() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jqParser) value() (*jqVal, bool) {
	p.skipWS()
	if p.i >= len(p.s) {
		return nil, false
	}
	switch c := p.s[p.i]; {
	case c == '{':
		return p.object()
	case c == '[':
		return p.array()
	case c == '"':
		s, ok := p.stringLit()
		if !ok {
			return nil, false
		}
		return &jqVal{kind: 's', s: s}, true
	case c == '-' || (c >= '0' && c <= '9'):
		return p.numberLit()
	case p.lit("true"):
		p.i += 4
		return &jqVal{kind: 'b', s: "true"}, true
	case p.lit("false"):
		p.i += 5
		return &jqVal{kind: 'b', s: "false"}, true
	case p.lit("null"):
		p.i += 4
		return &jqVal{kind: 'z'}, true
	}
	return nil, false
}

// lit matches a bare keyword only when no alphanumeric follows it (so
// "truex" is the parse error jq makes it).
func (p *jqParser) lit(word string) bool {
	if !strings.HasPrefix(p.s[p.i:], word) {
		return false
	}
	j := p.i + len(word)
	return j >= len(p.s) || !isWordByte(p.s[j])
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func (p *jqParser) stringLit() (string, bool) {
	p.i++ // opening quote
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '"' {
			p.i++
			return b.String(), true
		}
		if c != '\\' {
			b.WriteByte(c) // raw bytes pass through; jqString re-encodes
			p.i++
			continue
		}
		p.i++
		if p.i >= len(p.s) {
			return "", false
		}
		switch e := p.s[p.i]; e {
		case '"', '\\', '/':
			b.WriteByte(e)
			p.i++
		case 'b':
			b.WriteByte('\b')
			p.i++
		case 'f':
			b.WriteByte('\f')
			p.i++
		case 'n':
			b.WriteByte('\n')
			p.i++
		case 'r':
			b.WriteByte('\r')
			p.i++
		case 't':
			b.WriteByte('\t')
			p.i++
		case 'u':
			cp, ok := parseHex4(p.s, p.i+1)
			if !ok {
				return "", false
			}
			p.i += 5
			// surrogate pair → one rune; a lone surrogate renders as U+FFFD
			if cp >= 0xD800 && cp <= 0xDBFF && p.i+1 < len(p.s) && p.s[p.i] == '\\' && p.s[p.i+1] == 'u' {
				if lo, ok2 := parseHex4(p.s, p.i+2); ok2 && lo >= 0xDC00 && lo <= 0xDFFF {
					cp = 0x10000 + (cp-0xD800)<<10 + (lo - 0xDC00)
					p.i += 6
				}
			}
			b.WriteRune(rune(cp))
		default:
			return "", false
		}
	}
	return "", false // unterminated string
}

func parseHex4(s string, i int) (int64, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	v := int64(0)
	for _, c := range []byte(s[i : i+4]) {
		var d int64
		switch {
		case c >= '0' && c <= '9':
			d = int64(c - '0')
		case c >= 'a' && c <= 'f':
			d = int64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int64(c-'A') + 10
		default:
			return 0, false
		}
		v = v*16 + d
	}
	return v, true
}

func (p *jqParser) numberLit() (*jqVal, bool) {
	start := p.i
	digits := func() bool {
		n := 0
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
			n++
		}
		return n > 0
	}
	if p.i < len(p.s) && p.s[p.i] == '-' {
		p.i++
	}
	if p.i >= len(p.s) || p.s[p.i] < '0' || p.s[p.i] > '9' {
		return nil, false
	}
	if p.s[p.i] == '0' {
		p.i++ // a leading zero stands alone (JSON: no "01")
	} else if !digits() {
		return nil, false
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		if !digits() {
			return nil, false
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		if !digits() {
			return nil, false
		}
	}
	return &jqVal{kind: 'n', s: p.s[start:p.i]}, true
}

func (p *jqParser) object() (*jqVal, bool) {
	p.i++ // '{'
	v := &jqVal{kind: 'o'}
	p.skipWS()
	if p.i < len(p.s) && p.s[p.i] == '}' {
		p.i++
		return v, true
	}
	for {
		p.skipWS()
		if p.i >= len(p.s) || p.s[p.i] != '"' {
			return nil, false
		}
		key, ok := p.stringLit()
		if !ok {
			return nil, false
		}
		p.skipWS()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return nil, false
		}
		p.i++
		val, ok := p.value()
		if !ok {
			return nil, false
		}
		// duplicate key: the first position wins, the later value overwrites
		// (jq rebuilds from a hash table; the watcher never writes duplicates).
		idx := -1
		for k, ek := range v.keys {
			if ek == key {
				idx = k
				break
			}
		}
		if idx >= 0 {
			v.vals[idx] = val
		} else {
			v.keys = append(v.keys, key)
			v.vals = append(v.vals, val)
		}
		p.skipWS()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.s[p.i] == '}' {
			p.i++
			return v, true
		}
		return nil, false
	}
}

func (p *jqParser) array() (*jqVal, bool) {
	p.i++ // '['
	v := &jqVal{kind: 'a'}
	p.skipWS()
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
		return v, true
	}
	for {
		val, ok := p.value()
		if !ok {
			return nil, false
		}
		v.items = append(v.items, val)
		p.skipWS()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.s[p.i] == ']' {
			p.i++
			return v, true
		}
		return nil, false
	}
}

// ---------------------------------------------------------------------------
// marker helpers (watch.sh lines 277–307)
// ---------------------------------------------------------------------------

// readable mirrors bash's `-r` test: exists and can be opened for reading.
func readable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// markerPath mirrors marker_path(): the new-name marker first, then the
// pre-rename fallback (LOCA-14 transitional), or "".
func (w *watcher) markerPath(proj, suffix string) string {
	f := filepath.Join(proj, ".agenty-"+suffix)
	if isRegularFile(f) && readable(f) {
		return f
	}
	f = filepath.Join(proj, legacyMarkerPrefix+suffix)
	if isRegularFile(f) && readable(f) {
		return f
	}
	return ""
}

// markerForProject mirrors marker_for_project(): the project marker, or the
// state-dir fallback <md5(project)[0:8]>.marker, or "".
func (w *watcher) markerForProject(proj string) string {
	if f := w.markerPath(proj, "session"); f != "" {
		return f
	}
	sum := md5.Sum([]byte(proj))
	f := filepath.Join(w.cfg.LCState, hex.EncodeToString(sum[:])[:8]+".marker")
	if isRegularFile(f) && readable(f) {
		return f
	}
	return ""
}

// markerPin reads the agent pin (LOCA-222) a project's session marker
// carries — "" when there is no marker, or the marker carries no pin line
// (a legacy spawn): the lineage then falls back to the selection, today's
// behavior exactly. LOCA-224 consumes it on two surfaces: the respawn
// lineage inheritance (the pin travels to the wrapper as AGENTY_AGENT) and
// the per-project tools-gate resolution (toolsScanFor).
func (w *watcher) markerPin(proj string) string {
	return markerField(w.markerForProject(proj), "agent")
}

// markerField mirrors marker_field(): first `field=` line's VALUE (the
// "field=" prefix stripped, as the oracle's ${line#$k} does).
func markerField(marker, field string) string {
	b, err := os.ReadFile(marker)
	if err != nil {
		return ""
	}
	prefix := field + "="
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSuffix(strings.TrimPrefix(line, prefix), "\r")
		}
	}
	return ""
}

// markerStartedEpoch mirrors marker_started_epoch(): `date -d "$v" +%s` on
// the marker's started= value (written as '%F %T' local time), 0 on failure.
func markerStartedEpoch(marker string) string {
	v := markerField(marker, "started")
	if v == "" {
		return "0"
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", v, time.Local)
	if err != nil {
		return "0"
	}
	return fmt.Sprintf("%d", t.Unix())
}

// sessionName mirrors the ag-<basename>-<md5[0:8]> derivation used by the
// wrapper, session_state and adopt_orphan_sessions. LOCA-25 (2026-12-09)
// moved the prefix from lc- to ag- (the LOCA-14 rename follow-up); NEW
// sessions are always created under the new prefix.
func sessionName(proj string) string { return derivedSessionName(proj, "ag-") }

// legacySessionName mirrors the PRE-RENAME lc-<basename>-<md5[0:8]> form.
// LOCA-25 transitional: sessions created before the rename are still live
// under the old name and their markers record it, so both forms are
// recognised wherever a name is matched — drop once no pre-rename session
// can exist (same pattern as LEGACY_MARKER_PREFIX in watch.sh).
func legacySessionName(proj string) string { return derivedSessionName(proj, "lc-") }

func derivedSessionName(proj, prefix string) string {
	base := filepath.Base(proj)
	var b strings.Builder
	for _, r := range base {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	base = b.String()
	if base == "" {
		base = "root"
	}
	sum := md5.Sum([]byte(proj))
	return prefix + base + "-" + hex.EncodeToString(sum[:])[:8]
}
