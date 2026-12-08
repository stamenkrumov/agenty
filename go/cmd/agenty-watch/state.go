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

// stSet mirrors st_set(): gated by SIM_STATE — the --status view (SIM_STATE=0)
// NEVER writes state (parity: golden contracts "no spawn state written").
// Phase 0 only ever runs --status, so the write path is intentionally
// unimplemented; if Phase 1 enables it, this must rewrite the JSON in jq's
// output format (key order preserved, new keys appended).
func (w *watcher) stSet(file, field, value string) {
	if w.simState == 0 {
		return // read-only view: no state writes, ever
	}
	// Phase 1+: implement the jq-style rewrite. Unreachable from --status.
	w.phase0("st_set " + field)
}

func (w *watcher) phase0(what string) {
	fmt.Fprintf(os.Stderr, "agenty watch: error: %s is a Phase 1+ action (this is the read-only Phase 0 port)\n", what)
	os.Exit(1)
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

// sessionName mirrors the lc-<basename>-<md5[0:8]> derivation used by the
// wrapper, session_state and adopt_orphan_sessions.
func sessionName(proj string) string {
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
	return "lc-" + base + "-" + hex.EncodeToString(sum[:])[:8]
}
