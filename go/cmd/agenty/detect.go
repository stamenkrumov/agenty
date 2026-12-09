package main

// Marker/handoff detection (watch.sh lines 338–388): the three files whose
// presence, content hash and mtime drive the rotation triggers.
//
//   HANDOFF.md         — the session's handoff note (fresh + stable +
//                          unconsumed → CONTINUE rotation)
//   .agenty-done       — the session's "queue exhausted" declaration
//                          (Monitor A2 → PULL rotation)
//   .agenty-mcp-stale  — mcp-doctor's "the paca MCP child died" declaration
//                          (→ CONTINUE reconnect rotation)
//
// The hash is the FULL sha256 hex (comparisons use it whole; the status table
// renders only the first 8 chars, as the oracle does with ${HASH:0:8}). The
// done/mcp markers go through marker_path() — the LOCA-14 transitional
// fallback may hand back the pre-rename .local-claude-* name (LOCA-14), and consumption
// deletes THAT path, never a hard-coded guess.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// fileInfo mirrors the `[[ -f && -r ]]` + sha256sum + `stat -c %Y` trio:
// (present, full sha256 hex, mtime epoch seconds, path). "" path ⇔ absent.
func fileInfo(path string) (int, string, int64, string) {
	if path == "" || !isRegularFile(path) || !readable(path) {
		return 0, "", 0, ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, "", 0, ""
	}
	sum := sha256.Sum256(b)
	mtime := int64(0)
	if st, err := os.Stat(path); err == nil {
		mtime = st.ModTime().Unix() // stat -c %Y
	}
	return 1, hex.EncodeToString(sum[:]), mtime, path
}

// handoffInfo mirrors handoff_info(): $project/$WATCH_HANDOFF_NAME.
func (w *watcher) handoffInfo(proj string) (int, string, int64, string) {
	return fileInfo(filepath.Join(proj, w.cfg.HandoffName))
}

// doneInfo mirrors done_info(): marker_path "$project" done.
func (w *watcher) doneInfo(proj string) (int, string, int64, string) {
	return fileInfo(w.markerPath(proj, "done"))
}

// mcpStaleInfo mirrors mcp_stale_info(): marker_path "$project" mcp-stale.
func (w *watcher) mcpStaleInfo(proj string) (int, string, int64, string) {
	return fileInfo(w.markerPath(proj, "mcp-stale"))
}
