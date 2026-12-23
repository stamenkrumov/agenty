package main

// messages.go — the operator-message inbox drain (LOCA-133, plan
// docs/PLAN-session-chat-ui.md §2.4): the watcher-tick side of the session
// chat. The Sessions screen's composer (LOCA-132) POSTs an operator message
// into the project's inbox (ui_message.go — one JSON file per message; the
// layout GET/POST and this drain agree on by construction, via
// messageInboxDir). The drain is what makes those messages LAND.
//
// Delivery runs on the watcher's own tick, in the RUNNING branch's default
// case — the pass where nothing else acts on the session:
//
//   - GATES: watcher-owned (external=0), not attached (a human at the pane is
//     typing their own prompts — the drain never intermixes with them), no
//     rotation already in flight (a gentle-staged session is about to die;
//     injecting into it would stamp a delivery nobody reads), and the REPL
//     at its idle boundary — footer on screen AND no busy marker (LOCA-135:
//     the ready footer is persistent chrome, claude shows it mid-turn too,
//     so the gate needs the busy signal — busy-pattern or idle-markers — to
//     tell "idle boundary" from "a turn is running"). Mid-turn the message
//     simply stays queued and lands at the next idle boundary — seconds
//     later on the daemon's cadence. That wait IS the mid-turn experience
//     (plan §2): send while it works, the agent reads it when the turn ends.
//   - BACKOFF (LOCA-135): an injection attempt is recorded ON the message
//     (attempts + last_attempt); at most ONE attempt per WATCH_MSG_REDELIVER_MIN
//     seconds (default 300) per message — an unconfirmable delivery can never
//     flood, and the backoff expires honestly (the retry lands).
//   - INJECT: the OLDEST queued message (id order = queue order), flattened
//     to one line (the spawn path's promptOne precedent — tmux send-keys
//     carries no newlines; a real newline would submit the marker band
//     early) and wrapped in the marker protocol
//     `[operator message — read and keep in mind] … [/operator message]`.
//     The wording is a contract: the prompt templates teach the session to
//     treat text inside those markers as standing guidance, and the smoke
//     suite guards the same string in every prompt source.
//   - VERIFY: conv_prompt_fresh against the pre-send fingerprint — the
//     spawn verify's machinery, with the LOCA-135 bounded read (the last
//     MiB per file per iteration; a multi-MB log once stalled a whole pass
//     ~90 s) — with the LOCA-11 busy-REPL guard on the TRUE busy signal: an
//     inconclusive verify with a busy marker on screen means the Enter was
//     received (a running turn writes no fresh entry for seconds).
//   - STAMP: queued → delivered + RFC3339, atomically (temp + rename, the
//     inbox's own write discipline) — the composer's queue view flips to
//     "delivered" on its next GET. A delivery that cannot be confirmed is
//     NEVER stamped: the message stays queued for the next pass.
//   - AUDIT: every step lands in watch.log like every other watcher action —
//     the delivery is logged BEFORE the send (the ui_steer
//     audit-before-action discipline the POST route already follows).
//
// Dry-run discipline matches the rest of the watcher: `--status` / --dry-run
// report "would deliver …" in the decision table and write nothing. An inbox
// that does not exist is an empty queue (the drain is a no-op) — the parity
// harnesses' fixtures hold no inbox, so they are unaffected by construction.
// The bash oracle gets no drain: this is a Go-only feature.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The marker protocol (plan §2.4's exact wording). The drain's injection
// wrapper and the prompt templates' standing-guidance sentence reference the
// same strings; the smoke suite guards "read and keep in mind" in every
// prompt source, so a rewording here alone cannot slip through.
const (
	uiMsgMarkerOpen  = "[operator message — read and keep in mind] "
	uiMsgMarkerClose = " [/operator message]"
)

// queuedMessage is one queued inbox entry as the drain sees it: the file
// name (id) and path for the stamp write, the parsed message.
type queuedMessage struct {
	id   string
	path string
	msg  uiMessage
}

// uiMessagesQueued reads the inbox and keeps only the QUEUED messages, in id
// order (the zero-padded epoch prefix = queue order — uiMessagesList's
// contract). A missing or unreadable inbox is an empty queue, never an
// error: the drain is a no-op until the composer writes something.
func uiMessagesQueued(c cfg, proj string) []queuedMessage {
	dir := messageInboxDir(c, proj)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []queuedMessage
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue // the stamp's temp files (.tmp.*) and strays stay out
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var m uiMessage
		if err := json.Unmarshal(b, &m); err != nil {
			continue // an unparseable file is skipped, never guessed at
		}
		if m.State != uiMessageStateQueued {
			continue
		}
		out = append(out, queuedMessage{
			id:   strings.TrimSuffix(name, ".json"),
			path: filepath.Join(dir, name),
			msg:  m,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// uiMessageWriteAtomic writes one message back ATOMICALLY (temp + rename in
// the same directory — the inbox's own write discipline, uiMessageWrite's
// precedent), so a reader never sees a half-written transition. The name is
// unchanged: every write is a transition on the same file, which is what the
// composer's queue view (id-keyed) expects.
func uiMessageWriteAtomic(path string, m *uiMessage) error {
	nb, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(nb, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// uiMessageStampDelivered flips one message to delivered + the RFC3339 stamp
// and writes it back atomically. The attempt history (LOCA-135) rides along:
// the stamp is a state transition, not a reset.
func uiMessageStampDelivered(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m uiMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	m.State = uiMessageStateDelivered
	m.Delivered = time.Now().Format(time.RFC3339)
	return uiMessageWriteAtomic(path, &m)
}

// uiMessageNoteAttempt records ONE injection attempt on the message (LOCA-135's
// redelivery rate limit): attempts +1 and last_attempt = now, written back
// atomically with the delivered stamp's own discipline. The drain checks the
// note's window before every send, so an unconfirmable message can never
// outpace the backoff — the flood the live watch.log showed (2026-12-18).
func uiMessageNoteAttempt(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m uiMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	m.Attempts++
	m.LastAttempt = time.Now().Format(time.RFC3339)
	return uiMessageWriteAtomic(path, &m)
}

// uiMsgFlatten folds newlines/CR/tabs to spaces — the spawn path's promptOne
// precedent (tmux send-keys carries one line). Whitespace runs stay:
// conv_prompt_fresh compares whitespace-normalised on both sides, so the
// fold is about the pty, not the match.
func uiMsgFlatten(s string) string {
	return strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(s)
}

// msgInBackoff is the LOCA-135 rate-limit check: has THIS message had an
// injection attempt within the last MsgRedeliverMin seconds? Inside the
// window the drain stays silent — the message waits its turn. A message
// that never attempted, an unparseable stamp or a zero floor never holds it
// back: the backoff paces retries, it is never a lock-out.
func (w *watcher) msgInBackoff(m queuedMessage) bool {
	minSec := w.cfg.MsgRedeliverMin
	if minSec <= 0 || m.msg.LastAttempt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, m.msg.LastAttempt)
	if err != nil {
		return false
	}
	return time.Since(t) < time.Duration(minSec)*time.Second
}

// drainMessages is the LOCA-133 tick step: deliver the project's oldest
// queued operator message into the running session at the idle boundary.
// Called from passProject's RUNNING default case (nothing else acts on the
// session this pass); the rotation-in-flight gate lives THERE (the gentle
// stage timers are the caller's state). Returns the decision-table note
// when it acted (delivered), "" when it stayed silent — no inbox, mid-turn,
// in backoff, gated, or an unconfirmed delivery that honestly stays queued.
func (w *watcher) drainMessages(proj, sess, external string, attached int) string {
	// Never inject into a session a human started or is attached to: the
	// pane is theirs. (The external exemption's discipline, one notch wider —
	// attached covers the watcher's own sessions a human is watching.)
	if external == "1" || attached == 1 {
		return ""
	}
	queued := uiMessagesQueued(w.cfg, proj)
	if len(queued) == 0 {
		return ""
	}
	m := queued[0]
	// LOCA-135 rate limit: an unconfirmable message must never flood — at
	// most ONE injection attempt per MsgRedeliverMin seconds per message.
	// The attempt rides ON the message file, so the backoff survives a
	// watcher restart (the parity harnesses run one process per pass).
	if w.msgInBackoff(m) {
		return ""
	}
	// Mid-turn gate — on the TRUE busy signal (LOCA-135): the ready footer
	// is persistent chrome (claude shows it mid-turn too), so the footer
	// alone cannot see mid-turn; with a busy marker on screen a turn is
	// RUNNING and the message simply waits for the next idle boundary —
	// this IS the mid-turn experience (plan §2.4).
	ready, busy := w.paneState(proj, sess)
	if !ready || busy {
		return ""
	}
	base := filepath.Base(proj)
	if w.dry == 1 {
		return fmt.Sprintf("would deliver operator message %s — not sent (dry-run)", m.id)
	}
	wrapped := uiMsgMarkerOpen + uiMsgFlatten(m.msg.Text) + uiMsgMarkerClose
	// Audit BEFORE the send (the POST route's discipline, ui_steer precedent).
	w.log(base, fmt.Sprintf("message: delivering %s to %s — %s", m.id, sess, uiMessagePreview(m.msg.Text)))
	// LOCA-224: the session's own conversation log — the fingerprint baselines
	// under the agent the session was spawned with.
	baseline := w.convDirFingerprint(proj)
	// The attempt is recorded BEFORE the send: even a send that dies half-way
	// counts, so a crashing or flapping drain can never outpace the backoff.
	if err := uiMessageNoteAttempt(m.path); err != nil {
		// The backoff is a floor, not a hard gate: a failed note degrades to
		// "this attempt is not rate-limited" — audited, never silent.
		w.log(base, fmt.Sprintf("message: %s attempt note failed: %v — injection proceeds", m.id, err))
	}
	if n, okSend := w.sendTextChunked(sess, wrapped); !okSend {
		// A chunk was lost mid-send: the input box holds a TRUNCATED message
		// — clear it so the next pass retries with a clean box (the spawn
		// path's attempt-2 prep). The redelivery backoff paces that retry.
		w.tmux("send-keys", "-t", sess, "C-u")
		w.log(base, fmt.Sprintf("message: %s send failed (%d chunks) — box cleared, stays queued (the redelivery backoff applies)", m.id, n))
		return ""
	}
	w.tmux("send-keys", "-t", sess, "Enter")
	subOK := false
	for j := 0; j < 30; j++ { // ~15 s bound — the spawn verify's window
		// LOCA-230: convPromptFresh is format-aware — a steered message to a
		// pi session verifies too (the claude-only matcher never confirmed it).
		if w.convPromptFresh(proj, wrapped, baseline, w.cfg.VerifyFreshWindow) {
			subOK = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	subBusy := false
	if !subOK {
		if _, busyNow := w.paneState(proj, sess); busyNow && w.tmuxHasSession(sess) {
			// LOCA-11 guard, drain-side, on the TRUE busy signal (LOCA-135):
			// the verify window expired but a busy marker is on screen — a
			// turn is RUNNING (usually ours: the Enter submitted the message
			// and started it), so the Enter was received; an unconfirmed
			// message must not be re-typed into a working session.
			subBusy = true
			w.log(base, fmt.Sprintf("message: %s delivery check inconclusive but the REPL is BUSY — treating the message as received; stamped delivered", m.id))
		}
	}
	if !subOK && !subBusy {
		// No evidence and no busy marker: the honest verdict is "not
		// confirmed" — the message stays queued and the redelivery backoff
		// paces the next attempt (LOCA-135). The line names what was
		// OBSERVED (no busy marker on screen) — never the old false "the REPL
		// is idle" (the footer had been on screen the whole time; that lie is
		// what fed the mid-turn flood).
		w.log(base, fmt.Sprintf("message: %s not confirmed received (no conv-log evidence; no busy marker on screen) — stays queued", m.id))
		return ""
	}
	if err := uiMessageStampDelivered(m.path); err != nil {
		// The injection happened but the stamp could not be written: the
		// message stays queued (a re-delivery at the next boundary is the
		// honest cost of a broken stamp write — never a silent loss).
		w.log(base, fmt.Sprintf("message: %s delivered but the stamp write failed: %v — stays queued", m.id, err))
		return ""
	}
	if subOK {
		w.log(base, fmt.Sprintf("message: delivered %s — conv-log freshness confirmed the injection; stamped delivered", m.id))
	}
	return fmt.Sprintf("delivered operator message %s — injected at the idle boundary; stamped delivered", m.id)
}
