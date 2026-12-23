package main

// ui_message.go — the session chat API (LOCA-131, plan
// docs/PLAN-session-chat-ui.md §2.2): the three routes that carry the
// conversation between the watcher's own conversation log and the Sessions
// screen.
//
//	GET  /api/ui/transcript/<project>?since=<cursor>
//	       — the transcript reader's (LOCA-130) incremental event batch,
//	       the cursor to send back on the next poll, the file the cursor
//	       refers to, and the session's liveness flag.
//	GET  /api/ui/message/<project>
//	       — the project's operator-message inbox: each message with its
//	       state (queued / delivered) and timestamps.
//	POST /api/ui/message/<project>  {"text": "..."}
//	       — enqueue one operator message. Audits to watch.log BEFORE the
//	       marker file exists — the ui_steer precedent (PLAN-web-ui §9):
//	       this is the UI's first write face beyond steering.
//
// Design decisions:
//
//   - AUTH and serialization follow the monitoring mux's discipline: every
//     route sits under requireAuth, and the POST behind jsonGuard like every
//     other write route. All three run the watcher's discovery and (for the
//     transcript and the inbox) the session liveness probe, so they serialize
//     under the panel's status mutex exactly like the pane route — a refresh
//     storm must not fan out parallel probe bursts (LOCA-31).
//
//   - `since` is ADVISORY. The reader holds the per-project cursor state in
//     this server process (one sign-in, one inbox — plan §6) and serves what
//     is new since the last read; the response's cursor is what the client
//     sends next. A `since` the server cannot match changes nothing: event
//     ids are stable across reads, so the UI dedupes a resync after a server
//     restart (transcript.go's design notes). The parameter is accepted so
//     the route's shape matches the plan and a future stateless deployment
//     can honor it without a client change.
//
//   - The capability gap (no-conv-log / no-conv-files) comes back from the
//     reader on EVERY poll — a stable property, by design. The handler
//     surfaces each gap to watch.log ONCE per (project, session) (the
//     cwInteractive "submission verify skipped" precedent: the pure predicate
//     returns state every iteration, the announcement happens once). The
//     once-memory is per server process; a restart re-announces once — an
//     audit line, not a promise.
//
//   - INBOX LAYOUT (the shared contract with LOCA-133's watcher-tick drain):
//     one JSON file per message under messageInboxDir —
//     $LCState/messages/<escaped project path>/. The drain reads the same
//     directory and stamps transitions (queued → delivered) back into the
//     same files; GET/POST and the drain agree on one layout because they
//     share one helper. Writes are atomic (temp + rename, the state file's
//     precedent — state.go), so the drain never sees a half-written message.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Message states — the inbox lifecycle (plan §2.4): queued at the POST,
// stamped delivered by the watcher's drain at the next idle boundary.
const (
	uiMessageStateQueued    = "queued"
	uiMessageStateDelivered = "delivered"
)

// uiMessageMaxBytes is the composer's cap: an operator message is a sentence
// of guidance, not a document. An oversized POST is refused with the cap
// named, never silently truncated.
const uiMessageMaxBytes = 8192

// uiMessage is one operator message in the inbox — the file's whole content.
type uiMessage struct {
	State     string `json:"state"`
	Created   string `json:"created"`
	Delivered string `json:"delivered,omitempty"`
	Text      string `json:"text"`
	// LOCA-135 rate limit: the drain's injection-attempt history. Additive —
	// the composer's list reads the fields it knows and ignores these; the
	// attempt rides ON the message file so the backoff survives a watcher
	// restart (the harness runs one process per pass).
	Attempts    int    `json:"attempts,omitempty"`
	LastAttempt string `json:"last_attempt,omitempty"`
}

// messageInboxDir is the project's operator-message inbox: one directory per
// project under $LCState/messages/, keyed by the ESCAPED FULL project path
// (the same convention the conversation-log dir uses — "/" → "-"), so the key
// is readable on disk, collision-free and derivable from the project path
// alone. LOCA-133's watcher-tick drain MUST resolve its inbox through this
// helper: the GET/POST routes, the drain and the stamps then agree on one
// layout by construction, not by coincidence.
func messageInboxDir(c cfg, proj string) string {
	return filepath.Join(c.LCState, "messages", strings.ReplaceAll(proj, "/", "-"))
}

// ---------------------------------------------------------------------------
// GET /api/ui/transcript/<project>
// ---------------------------------------------------------------------------

// handleUiTranscript — the incremental transcript poll. The reader answers
// from its own per-project cursor (see the file header for `since`'s role);
// the response carries the events, the cursor to echo back, the file they
// came from, the gap when the transcript is not available, and whether the
// session is alive. A pure read of the agent's own conversation log plus the
// liveness probe — no state is written, ever.
func (s *uiServer) handleUiTranscript(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("transcript read failed: %v", rec))
		}
	}()
	base := r.PathValue("project")
	cfg := loadCfg()
	wt := newWatcher(cfg)
	proj := uiFindProject(wt, base)
	if proj == "" {
		jsonError(w, http.StatusNotFound, "no registered project named "+base)
		return
	}
	sess := uiSessionOf(wt, proj)
	alive := wt.tmuxHasSession(sess)
	// The reader is concurrency-safe and holds the cursor; `since` needs no
	// parsing here (advisory — the file header says why).
	// LOCA-224: the transcript is read under the session's OWN agent — the
	// conversation log lives under the agent that wrote it, not under today's
	// selection.
	read := s.transcript.Read(wt.sessionAgent(proj), proj)
	if read.Gap != "" {
		s.uiSurfaceGap(wt, base, proj, sess, read.Gap)
	}
	events := read.Events
	if events == nil {
		events = []transcriptEvent{} // an empty batch is [], never null
	}
	doc := map[string]any{
		"ok":      true,
		"project": proj,
		"base":    base,
		"session": sess,
		"alive":   alive,
		"events":  events,
		"count":   len(events),
	}
	if read.File != "" {
		// The cursor is only meaningful with the file it refers to.
		doc["file"] = read.File
		doc["cursor"] = read.Cursor
	}
	if read.Gap != "" {
		doc["gap"] = read.Gap
	}
	jsonOut(w, http.StatusOK, doc)
}

// uiSurfaceGap announces a capability gap ONCE per (project, session) in
// watch.log. The reader returns the gap on every poll — a stable property,
// never an event (transcript.go's design notes); the announcement discipline
// is the caller's, and the precedent is cwInteractive's one-line
// "submission verify skipped": state every iteration, announce once.
func (s *uiServer) uiSurfaceGap(w *watcher, base, proj, sess, gap string) {
	key := proj + "|" + sess
	s.gapMu.Lock()
	if s.gapSeen[key] {
		s.gapMu.Unlock()
		return
	}
	s.gapSeen[key] = true
	s.gapMu.Unlock()
	why := "the agent declares no conversation-log dir"
	if gap == transcriptGapNoFiles {
		why = "the conversation-log dir is declared but holds no files yet"
	}
	w.log(base, fmt.Sprintf("transcript: gap=%s — %s; the UI falls back to the pane tail", gap, why))
}

// ---------------------------------------------------------------------------
// GET /api/ui/message/<project>
// ---------------------------------------------------------------------------

// handleUiMessageList — the project's operator-message queue, in creation
// order: each message with its state (queued / delivered), its stamps and
// its text, so the composer can show a message "landed". An inbox that does
// not exist yet (or is unreadable) is an empty queue, honestly — never an
// error: the route answers what the disk holds.
func (s *uiServer) handleUiMessageList(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("message list failed: %v", rec))
		}
	}()
	base := r.PathValue("project")
	cfg := loadCfg()
	wt := newWatcher(cfg)
	proj := uiFindProject(wt, base)
	if proj == "" {
		jsonError(w, http.StatusNotFound, "no registered project named "+base)
		return
	}
	msgs := uiMessagesList(cfg, proj)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"project":  proj,
		"base":     base,
		"messages": msgs,
		"count":    len(msgs),
	})
}

// uiMessagesList reads the inbox: every parseable message file as a row
// (id = the file stem), sorted by id — the zero-padded epoch prefix makes id
// order the queue order, the order the drain delivers in. An unreadable or
// unparseable file is skipped, never guessed at.
func uiMessagesList(c cfg, proj string) []map[string]any {
	dir := messageInboxDir(c, proj)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue // the drain's temp files (.tmp.*) and stray files stay out
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var m uiMessage
		if err := json.Unmarshal(b, &m); err != nil {
			continue
		}
		row := map[string]any{
			"id":      strings.TrimSuffix(name, ".json"),
			"state":   m.State,
			"created": m.Created,
			"text":    m.Text,
		}
		if m.Delivered != "" {
			row["delivered"] = m.Delivered
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["id"].(string) < out[j]["id"].(string)
	})
	return out
}

// ---------------------------------------------------------------------------
// POST /api/ui/message/<project>
// ---------------------------------------------------------------------------

// handleUiMessagePost — enqueue one operator message. The audit line lands
// in watch.log BEFORE the inbox file exists (ui_steer's precedent,
// PLAN-web-ui §9): a refusal and a mid-write crash both leave the trace of
// who asked for what. The preview is the message's first line, capped — the
// log stays scannable; the full text lives in the inbox file.
func (s *uiServer) handleUiMessagePost(w http.ResponseWriter, r *http.Request) {
	s.shell.statusMu.Lock()
	defer s.shell.statusMu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("message enqueue failed: %v", rec))
		}
	}()
	base := r.PathValue("project")
	var req struct {
		Text string `json:"text"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		jsonError(w, http.StatusBadRequest, "message text is required")
		return
	}
	if len(text) > uiMessageMaxBytes {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("message too long — %d bytes, cap %d", len(text), uiMessageMaxBytes))
		return
	}
	cfg := loadCfg()
	wt := newWatcher(cfg)
	proj := uiFindProject(wt, base)
	if proj == "" {
		jsonError(w, http.StatusNotFound, "no registered project named "+base)
		return
	}
	wt.log(base, fmt.Sprintf("message: queued by %s (ui) — %s", s.user, uiMessagePreview(text)))
	id, created, err := uiMessageWrite(cfg, proj, text)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "message could not be queued: "+err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":      true,
		"base":    base,
		"project": proj,
		"id":      id,
		"state":   uiMessageStateQueued,
		"created": created,
	})
}

// uiMessagePreview is the audit line's one-line view of the message: the
// first line (firstLine's own trim), capped at 120 runes with an explicit
// ellipsis — the cap is marked, never silent.
func uiMessagePreview(text string) string {
	line := firstLine(text)
	if r := []rune(line); len(r) > 120 {
		line = string(r[:120]) + "…"
	}
	return line
}

// uiMessageWrite atomically enqueues one message: temp file + rename inside
// the inbox directory (the state file's precedent — state.go's stSet), so
// the drain never sees a half-written message. The name is
// <epoch>-<random>.json: the zero-padded epoch prefix sorts the queue
// lexicographically, the random suffix keeps two messages of the same
// second from colliding. The returned id is the file stem.
func uiMessageWrite(c cfg, proj, text string) (string, string, error) {
	dir := messageInboxDir(c, proj)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	m := uiMessage{
		State:   uiMessageStateQueued,
		Created: time.Now().Format(time.RFC3339),
		Text:    text,
	}
	b, err := json.Marshal(&m)
	if err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp.*")
	if err != nil {
		return "", "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", "", err
	}
	sfx, err := uiRandHex(6)
	if err != nil {
		os.Remove(name)
		return "", "", err
	}
	final := filepath.Join(dir, fmt.Sprintf("%010d-%s.json", nowEpoch(), sfx))
	if err := os.Rename(name, final); err != nil {
		os.Remove(name)
		return "", "", err
	}
	return strings.TrimSuffix(filepath.Base(final), ".json"), m.Created, nil
}

// uiRandHex is n hex chars of crypto/rand — the inbox name's uniqueness
// source. A failing rand is a broken system: the write refuses rather than
// mint a guessable name.
func uiRandHex(n int) (string, error) {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b)[:n], nil
}
