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
//     at its idle footer (repl_ready). Mid-turn the message simply stays
//     queued and lands at the next idle boundary — seconds later on the
//     daemon's cadence. That wait IS the mid-turn experience (plan §2):
//     send while it works, the agent reads it when the turn ends.
//   - INJECT: the OLDEST queued message (id order = queue order), flattened
//     to one line (the spawn path's promptOne precedent — tmux send-keys
//     carries no newlines; a real newline would submit the marker band
//     early) and wrapped in the marker protocol
//     `[operator message — read and keep in mind] … [/operator message]`.
//     The wording is a contract: the prompt templates teach the session to
//     treat text inside those markers as standing guidance, and the smoke
//     suite guards the same string in every prompt source.
//   - VERIFY: conv_prompt_fresh against the pre-send fingerprint — the
//     spawn verify's machinery, unchanged — with the LOCA-11 busy-REPL
//     guard: an inconclusive verify with the REPL mid-turn means the Enter
//     was received (a running turn writes no fresh entry for seconds).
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

// uiMessageStampDelivered flips one message to delivered + the RFC3339 stamp
// and writes it back ATOMICALLY (temp + rename in the same directory — the
// inbox's own write discipline, uiMessageWrite's precedent), so a reader
// never sees a half-written transition. The name is unchanged: the stamp is
// a state transition on the same file, which is what the composer's queue
// view (id-keyed) expects.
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
	nb, err := json.Marshal(&m)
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

// uiMsgFlatten folds newlines/CR/tabs to spaces — the spawn path's promptOne
// precedent (tmux send-keys carries one line). Whitespace runs stay:
// conv_prompt_fresh compares whitespace-normalised on both sides, so the
// fold is about the pty, not the match.
func uiMsgFlatten(s string) string {
	return strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(s)
}

// drainMessages is the LOCA-133 tick step: deliver the project's oldest
// queued operator message into the running session at the idle boundary.
// Called from passProject's RUNNING default case (nothing else acts on the
// session this pass); the rotation-in-flight gate lives THERE (the gentle
// stage timers are the caller's state). Returns the decision-table note
// when it acted (delivered), "" when it stayed silent — no inbox, mid-turn,
// gated, or an unconfirmed delivery that honestly stays queued.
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
	// Mid-turn (no idle footer on screen): the message waits for the next
	// idle boundary — this IS the mid-turn experience (plan §2.4).
	if !w.replReady(sess) {
		return ""
	}
	m := queued[0]
	base := filepath.Base(proj)
	if w.dry == 1 {
		return fmt.Sprintf("would deliver operator message %s — not sent (dry-run)", m.id)
	}
	wrapped := uiMsgMarkerOpen + uiMsgFlatten(m.msg.Text) + uiMsgMarkerClose
	// Audit BEFORE the send (the POST route's discipline, ui_steer precedent).
	w.log(base, fmt.Sprintf("message: delivering %s to %s — %s", m.id, sess, uiMessagePreview(m.msg.Text)))
	projEsc := strings.ReplaceAll(proj, "/", "-")
	baseline := w.convDirFingerprint(projEsc)
	if n, okSend := w.sendTextChunked(sess, wrapped); !okSend {
		// A chunk was lost mid-send: the input box holds a TRUNCATED message
		// — clear it so the next pass retries with a clean box (the spawn
		// path's attempt-2 prep).
		w.tmux("send-keys", "-t", sess, "C-u")
		w.log(base, fmt.Sprintf("message: %s send failed (%d chunks) — box cleared, stays queued for the next pass", m.id, n))
		return ""
	}
	w.tmux("send-keys", "-t", sess, "Enter")
	subOK := false
	for j := 0; j < 30; j++ { // ~15 s bound — the spawn verify's window
		if w.convPromptFresh(projEsc, wrapped, baseline, w.cfg.VerifyFreshWindow) {
			subOK = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	subBusy := false
	if !subOK && !w.replReady(sess) && w.tmuxHasSession(sess) {
		// LOCA-11 guard, drain-side: the verify window expired but the REPL
		// is NOT at its idle footer — a turn is RUNNING, so the Enter was
		// received; an unconfirmed message must not be re-typed into a
		// working session.
		subBusy = true
		w.log(base, fmt.Sprintf("message: %s delivery check inconclusive but the REPL is BUSY — treating the message as received; stamped delivered", m.id))
	}
	if !subOK && !subBusy {
		// No evidence and no turn: the honest verdict is "not confirmed" —
		// the message stays queued for the next pass, never falsely stamped.
		w.log(base, fmt.Sprintf("message: %s not confirmed received (no conv-log evidence; the REPL is idle) — stays queued for the next pass", m.id))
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
