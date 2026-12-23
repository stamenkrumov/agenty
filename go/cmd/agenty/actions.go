package main

// The watcher's WRITE paths (LOCA-24 Phase 1): the real spawn through
// $AGENTY_BIN, the interactive prompt-typing pipeline (chunked tmux send,
// REPL-ready gate, MCP settle wait, session-scoped submission verification),
// session reclaim (kill / C-c) and the recovery-handoff reconstruction.
//
// Every function mirrors its watch.sh counterpart byte-for-byte in behavior
// and in the log lines it emits — including the oracle's own quirks (the
// `(%s)))` typo at watch.sh:907 is mirrored verbatim in decide.go). Slicing
// and length are BYTE-based throughout: the daemon runs under the C locale,
// where bash's ${#var} and ${var:off:len} count bytes, and Go strings are
// bytes — so the port reproduces the oracle's multibyte handling exactly
// (watch.sh's send_text_chunked comment at 1070–1071 documents the intent).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// tmux actions (oracle: bare `tmux ... 2>/dev/null || true` call sites)
// ---------------------------------------------------------------------------

// tmuxKillSession mirrors `tmux kill-session -t "$sess" 2>/dev/null || true`.
func (w *watcher) tmuxKillSession(sess string) {
	boundedOutput(probeExecTimeout, "tmux", "kill-session", "-t", sess)
}

// tmuxSendC_c mirrors `tmux send-keys -t "$sess" C-c 2>/dev/null || true`.
func (w *watcher) tmuxSendC_c(sess string) {
	boundedOutput(probeExecTimeout, "tmux", "send-keys", "-t", sess, "C-c")
}

// tmuxSendLiteral mirrors `tmux send-keys -l -t "$tgt" -- "$piece"
// 2>/dev/null` — the `--` matters: a chunk starting with a hyphen
// (e.g. "-PskipMutation=false") must not be parsed as tmux flags.
func tmuxSendLiteral(tgt, piece string) bool {
	_, ok := boundedOutput(probeExecTimeout, "tmux", "send-keys", "-l", "-t", tgt, "--", piece)
	return ok
}

// orQ mirrors `${new_sess:-?}` in the spawn log lines.
func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// ---------------------------------------------------------------------------
// send_text_chunked (watch.sh 1095–1144)
// ---------------------------------------------------------------------------

const (
	lcSendChunkMax = 12000 // headroom under the ~16 KiB tmux command cap
	lcSendChunkMin = 64
)

// tgtName mirrors the tgtname derivation: strip a :pane suffix, then any
// path prefix — the log lines name the session, not the full target.
func tgtName(tgt string) string {
	if i := strings.IndexByte(tgt, ':'); i >= 0 {
		tgt = tgt[:i]
	}
	if i := strings.LastIndexByte(tgt, '/'); i >= 0 {
		tgt = tgt[i+1:]
	}
	return tgt
}

// sendTextChunked mirrors send_text_chunked(): word-aligned chunks under the
// tmux command cap, halving the window on rejection, with the oracle's exact
// log lines. Returns (chunks sent, ok). SEND_CHUNKS in the oracle is a global
// read by the caller's failure log; the returned n plays that role.
func (w *watcher) sendTextChunked(tgt, txt string) (int, bool) {
	total := len(txt)
	off, n, win := 0, 0, w.cfg.SendChunk
	rc := 0
	if total == 0 {
		w.sendChunks = 0
		return 0, true
	}
	for off < total {
		end := off + win
		if end > total {
			end = total
		}
		piece := txt[off:end]
		if off+win < total {
			// break at the last word boundary: ${piece% *} removes the
			// shortest suffix starting with a space — everything from the
			// LAST space onward. An empty result keeps the full piece.
			if i := strings.LastIndexByte(piece, ' '); i >= 0 && piece[:i] != "" {
				piece = piece[:i]
			}
		}
		if len(piece) == 0 {
			piece = txt[off:end] // no space inside the window
		}
		// Multibyte shrink loop (ascii==1 in the oracle): under the C locale
		// win <= 12000 already caps the piece, so this is a no-op there; kept
		// for byte-faithfulness when a larger window is configured.
		if len(piece) > lcSendChunkMax {
			piece = piece[:lcSendChunkMax]
			if len(piece) == 0 {
				w.log(tgtName(tgt), fmt.Sprintf("send_text_chunked: cannot shrink chunk at %d/%d - giving up", off, total))
				rc = 1
				break
			}
		}
		if !tmuxSendLiteral(tgt, piece) {
			if win > lcSendChunkMin {
				win /= 2
				if win < lcSendChunkMin {
					win = lcSendChunkMin
				}
				w.log(tgtName(tgt), fmt.Sprintf("send_text_chunked: send rejected at %d/%d (%d chars) - halving chunk window to %d", off, total, len(piece), win))
				continue
			}
			w.log(tgtName(tgt), fmt.Sprintf("send_text_chunked: tmux send-keys FAILED at %d/%d (%d chars, window %d) - giving up", off, total, len(piece), win))
			rc = 1
			break
		}
		n++
		off += len(piece)
		if off < total {
			time.Sleep(30 * time.Millisecond)
		}
	}
	w.sendChunks = n
	if rc == 0 && off != total {
		w.log(tgtName(tgt), fmt.Sprintf("send_text_chunked: stopped early at %d/%d after %d chunks", off, total, n))
		rc = 1
	}
	return n, rc == 0
}

// agentExitRe mirrors the oracle's grep -oE 'exited with code [0-9]+'. When
// the agent process dies the wrapper prints "[agenty] <bin> exited with
// code N" into the pane and parks it at a close-read prompt — the pane stays
// ALIVE (wrapper attach-if-alive would make the NEXT spawn attach to it).
// LOCA-174.
var agentExitRe = regexp.MustCompile(`exited with code ([0-9]+)`)

// paneAgentExitedCode mirrors pane_agent_exit_code(): the agent's exit code
// from a pane capture, "" when the pane shows no exit marker (agent alive —
// or the pane is gone; a gone pane is not an agent exit).
func paneAgentExitedCode(pane string) string {
	if m := agentExitRe.FindStringSubmatch(pane); m != nil {
		return m[1]
	}
	return ""
}

// paneAgentExited is the pane-capture front for paneAgentExitedCode.
func (w *watcher) paneAgentExited(sess string) string {
	pane, ok := w.tmux("capture-pane", "-p", "-t", sess)
	if !ok {
		return ""
	}
	return paneAgentExitedCode(pane)
}

// replReady mirrors repl_ready(): the interactive idle-input footer is on
// screen (case-insensitive, as grep -qiE). LOCA-65: the pattern is adapter
// data (ready-pattern); the shipped claude-code default keeps the old regex
// byte-for-byte. An adapter declaring no ready-pattern is never "ready" —
// honest, never a guess (callers fall through to their typing-anyway paths).
// LOCA-224: judged under the SESSION's own adapter — the ready footer is
// agent chrome, and the pin the session was spawned with is the one on screen.
func (w *watcher) replReady(proj, sess string) bool {
	a := w.sessionAgent(proj)
	if a.ReadyRe == nil {
		return false
	}
	out, ok := w.tmux("capture-pane", "-p", "-t", sess)
	if !ok {
		return false
	}
	return a.ReadyRe.MatchString(out)
}

// paneIndicators reads ONE capture-pane output and reports (ready, busy):
// ready = the adapter's idle-input footer pattern is on screen (replReady's
// contract, LOCA-65); busy = a live-activity signal is on screen — the
// adapter's busy-pattern (claude-code: "esc to interrupt") or any of its
// idle-markers (the live-activity list, the same one paneIdle treats as
// work). LOCA-135: the ready footer is persistent chrome — claude shows it
// at ALL times, mid-turn included — so the footer alone cannot see mid-turn
// (the live drain injected into running turns and re-injected every pass);
// the busy signal is what separates "at the idle boundary" from "a turn is
// running". An adapter declaring neither is never busy — honest, never a
// guess. Pure so the unit tests pin it against recorded pane captures.
func paneIndicators(a *agentAdapter, out string) (ready, busy bool) {
	if a.ReadyRe != nil && a.ReadyRe.MatchString(out) {
		ready = true
	}
	if a.BusyRe != nil && a.BusyRe.MatchString(out) {
		busy = true
	}
	if !busy {
		for _, mk := range a.IdleMarkers {
			if strings.Contains(out, mk) {
				busy = true
				break
			}
		}
	}
	return
}

// paneState is replReady's LOCA-135 sibling: ONE capture-pane, both signals.
// The drain gates on it — the footer alone lies mid-turn; the busy markers
// tell. A failed capture is (false, false): never ready, never busy.
func (w *watcher) paneState(proj, sess string) (ready, busy bool) {
	a := w.sessionAgent(proj)
	out, ok := w.tmux("capture-pane", "-p", "-t", sess)
	if !ok {
		return false, false
	}
	return paneIndicators(a, out)
}

// ---------------------------------------------------------------------------
// submission-verify window poll rule (LOCA-221)
// ---------------------------------------------------------------------------

// subPollVerdict is what ONE poll of a submission verify window decides.
type subPollVerdict int

const (
	subPollContinue subPollVerdict = iota // no evidence yet — keep polling
	subPollVerified                       // conversation evidence: the prompt message is in the conv log
	subPollBusy                           // busy signal with no conv channel: a turn is running → submitted
)

// subPoll decides one poll of a submission verify window from its evidence
// (LOCA-221): convFresh is the conversation check's answer, busy is the
// pane's busy signal (paneIndicators), convCapable says whether the adapter
// declares a conv-log-dir at all.
//
// The busy signal counts as submission evidence ONLY for capability-less
// adapters: their verify has no conversation channel, so a running turn is
// the only proof the Enter was received — without this, a fast turn (the
// local engine answers in 1–4 s) finishes inside the window, the persistent
// idle footer reads as "Enter lost" at the post-window guard, and the retry
// loop re-types the prompt into a session that already has it (opencode
// received every task prompt twice, observed 2026-12-22). For an adapter
// WITH a conv channel the conversation stays the authority: a busy pane
// mid-turn is expected before the conv entry lands, and breaking there
// would replace a verified submission with an inferred one.
func subPoll(convFresh, busy, convCapable bool) subPollVerdict {
	if convFresh {
		return subPollVerified
	}
	if !convCapable && busy {
		return subPollBusy
	}
	return subPollContinue
}

// ---------------------------------------------------------------------------
// mcp_wait_settled + paca_log_epoch (watch.sh 1006–1056)
// ---------------------------------------------------------------------------

// newestJSONL mirrors `ls -1 dir | grep -E '\.jsonl$' | sort | tail -n 1` —
// the lexicographically (byte) greatest *.jsonl name; "" when none.
func newestJSONL(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best := ""
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if best == "" || e.Name() > best {
			best = e.Name()
		}
	}
	return best
}

// pacaLogEpoch mirrors paca_log_epoch(): the epoch embedded in the log
// filename (YYYY-MM-DDTHH-MM-SS-MSZ, written when that session's paca MCP
// connected), 0 on any parse failure. The filename timestamp — not mtime —
// distinguishes THIS session's log from a killed predecessor's re-touched one.
func pacaLogEpoch(name string) int64 {
	fn := strings.TrimSuffix(name, ".jsonl")
	if len(fn) < 19 {
		return 0
	}
	t, err := time.Parse("2006-01-02 15:04:05", fn[0:10]+" "+fn[11:13]+":"+fn[14:16]+":"+fn[17:19])
	if err != nil {
		return 0
	}
	return t.Unix()
}

func fileContains(path, sub string) bool {
	b, err := os.ReadFile(path)
	return err == nil && bytes.Contains(b, []byte(sub))
}

// mcpWaitSettled mirrors mcp_wait_settled(): wait (≤ ~20 s) for THIS
// session's paca MCP log to say "Successfully connected" before typing the
// prompt — an arg-queued or early-typed prompt becomes turn 1 from the
// pre-MCP-settle tool pool (no MCP tools; the session idles).
func (w *watcher) mcpWaitSettled(proj, sess, label string) {
	esc := strings.ReplaceAll(proj, "/", "-")
	// LOCA-65: WHERE the agent caches its MCP logs and WHAT "connected" looks
	// like are adapter data (mcp-cache-dir / mcp-settle-marker). An adapter
	// declaring neither has nothing to wait for: log once and move on — the
	// only new log line in the settle path, and it can only fire for an
	// adapter lacking the capability, never for claude-code or the defaults.
	// LOCA-224: the session's own adapter — the settle marker and the cache
	// directory belong to the agent that is connecting, not to the selection.
	a := w.sessionAgent(proj)
	if a.McpCacheDir == "" || a.McpSettleMarker == "" {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] MCP settle skipped — agent %q declares no MCP log cache; sending the prompt", label, a.Binary))
		return
	}
	cache := agentMcpCacheDir(a, esc)
	marker := a.McpSettleMarker
	mk := w.markerForProject(proj)
	startEpoch := int64(0)
	if mk != "" {
		startEpoch, _ = strconv.ParseInt(markerStartedEpoch(mk), 10, 64)
	}
	pacaOK := false
	dir := filepath.Join(cache, "mcp-logs-paca")
	if isDirPath(dir) {
		for i := 0; i < 40; i++ { // ~20 s bound
			newest := newestJSONL(dir)
			if newest != "" {
				fe := pacaLogEpoch(newest)
				if fe >= startEpoch-3 && fileContains(filepath.Join(dir, newest), marker) {
					pacaOK = true
					break
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	var others []string
	for _, s := range []string{"playwright"} {
		d := filepath.Join(cache, "mcp-logs-"+s)
		if isDirPath(d) {
			on := newestJSONL(d)
			if on != "" && pacaLogEpoch(on) >= startEpoch-3 && fileContains(filepath.Join(d, on), marker) {
				others = append(others, s)
			}
		}
	}
	if pacaOK {
		note := ""
		if len(others) > 0 {
			note = ", also settled:" + strings.Join(others, " ")
		}
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] MCP settle: paca connected (this session's log, start>=session start)%s — safe to type the prompt", label, note))
	} else {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] MCP settle TIMEOUT (this session's paca log not '%s' within ~20 s) — sending the prompt anyway; mcp-doctor --missing will rotate if the tool pool is missing", label, marker))
	}
}

func isDirPath(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ---------------------------------------------------------------------------
// conv_prompt_fresh (watch.sh 1318–1384) — session-scoped submission check
// ---------------------------------------------------------------------------

// convScanTailMax bounds one verify iteration's read of a conversation log:
// the last MiB. LOCA-135's live evidence: a multi-MB conv log made the
// 30-iteration verify loop stall a whole watcher pass ~90 s (full-file reads
// AND full parses, every iteration), delaying every other project's
// decisions. The jsonl is append-only and the line being verified is the
// freshest user entry — at the TAIL — so reading the last convScanTailMax
// bytes bounds the cost. A file at or under the cap scans exactly as before
// (the parity fixtures' logs are tiny, so the oracle comparison is
// unaffected); over the cap, the cut partial line is dropped (convFileTail).
const convScanTailMax = 1 << 20 // 1 MiB

// convFileTail reads at most the last max bytes of path (max <= 0 → the
// whole file). When the cap bites, the first partial line is dropped — only
// whole JSON lines are ever parsed. An unreadable file is an error, never a
// silent empty read that could masquerade as "no evidence".
func convFileTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := int64(0)
	if max > 0 && st.Size() > max {
		off = st.Size() - max
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if off > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return nil, nil // the whole window is one partial line — nothing whole to scan
		}
		b = b[i+1:]
	}
	return b, nil
}

// convPromptFresh mirrors the python heredoc: a user message carrying the
// prompt prefix in a conversation file that did not exist / did not change
// before typing (fresh vs the spawn baseline), with a fresh message
// timestamp. claude ≥ 2.1.337 wraps pasted input in <pasted_content> tags —
// whether to strip that wrapper is adapter data (strip-pasted; see
// promptMatches) and both sides are compared whitespace-normalised.
// LOCA-135: each iteration's read is bounded by convScanTailMax (convFileTail).
// LOCA-224: the conversation log is the SESSION's own — the evidence lives
// under the agent that wrote it (the marker pin when one exists).
// LOCA-230: the line matcher is format-aware (convUserEvidence) — pi's
// type:"message"+role:"user" lines count as submission evidence too, so a
// pi spawn verifies instead of re-typing into a working session.
func (w *watcher) convPromptFresh(proj, prompt, base string, win int) bool {
	a := w.sessionAgent(proj)
	// LOCA-65/67: an adapter that declares no conv-log-dir has no evidence to
	// check — "not fresh", silently HERE, because this runs in a 30-iteration
	// verify loop up to 3× per spawn and a per-iteration line would be spam.
	// The skip itself is announced ONCE per spawn by spawnInteractive's
	// "submission verify skipped" line (LOCA-67 AC#3).
	if a.ConvLogDir == "" {
		return false
	}
	d := w.convDir(proj)
	files, _ := filepath.Glob(filepath.Join(d, "*.jsonl"))
	type cfile struct {
		path string
		mt   int64 // nanos, for python's float compare fidelity
	}
	cfs := make([]cfile, 0, len(files))
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue // python's getmtime would raise → glob result shrinks
		}
		cfs = append(cfs, cfile{f, st.ModTime().UnixNano()})
	}
	// python: sorted(files, key=os.path.getmtime) — stable, mtime ascending.
	sort.SliceStable(cfs, func(i, j int) bool { return cfs[i].mt < cfs[j].mt })
	if len(cfs) == 0 {
		return false
	}
	baseSet := map[string]bool{}
	for _, tok := range strings.Fields(base) {
		baseSet[tok] = true
	}
	now := float64(time.Now().UnixNano()) / 1e9
	// ${prompt:0:60} — bytes under the C locale.
	prefix := prompt
	if len(prefix) > 60 {
		prefix = prefix[:60]
	}
	for _, cf := range cfs {
		st, err := os.Stat(cf.path)
		if err != nil {
			continue
		}
		// key format must match convDirFingerprint: "<size> <name>"
		key := fmt.Sprintf("%d %s", st.Size(), filepath.Base(cf.path))
		fresh := !baseSet[key]
		if !fresh {
			fresh = float64(st.ModTime().UnixNano())/1e9 > now-float64(win)
		}
		if !fresh {
			continue
		}
		// LOCA-135: bounded tail read — see convScanTailMax.
		b, err := convFileTail(cf.path, convScanTailMax)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			// LOCA-230: format-aware evidence — convUserEvidence accepts
			// claude-code's type:"user" AND pi's type:"message"+role:"user"
			// lines (the matcher used to be claude-only, so a pi submission
			// could NEVER verify and the loop cleared + re-typed the prompt —
			// duplicate user messages in the transcript).
			text, ts, ok := convUserEvidence([]byte(line))
			if !ok {
				continue // not a user-evidence line in any adapter shape
			}
			if !promptMatches(a, text, prefix) {
				continue
			}
			if ts == "" {
				return true // no timestamp — the match itself is the proof
			}
			t, err := time.Parse(time.RFC3339, strings.Replace(ts, "Z", "+00:00", 1))
			if err != nil {
				continue
			}
			if now-float64(t.UnixNano())/1e9 <= float64(win) {
				return true
			}
		}
	}
	return false
}

// promptMatches mirrors the python prompt_matches(): strip a leading
// <pasted_content …> wrapper, whitespace-normalise both sides, accept the
// prefix leading the message or appearing within its first 200 chars.
// LOCA-65: the wrapper strip is adapter data (strip-pasted — claude ≥
// 2.1.337 wraps pasted input); an adapter that declares none compares
// against the raw message, no strip.
func promptMatches(a *agentAdapter, c, prefix string) bool {
	if prefix == "" {
		return true
	}
	s := strings.TrimLeft(c, " \t\n\v\f\r") // python lstrip()
	if a.StripPasted && strings.HasPrefix(s, "<pasted_content") {
		if end := strings.IndexByte(s, '>'); end >= 0 {
			s = s[end+1:]
		}
	}
	p := strings.Join(strings.Fields(prefix), " ")
	s = strings.Join(strings.Fields(s), " ")
	if strings.HasPrefix(s, p) {
		return true
	}
	r := []rune(s)
	if len(r) > 200 {
		r = r[:200]
	}
	return strings.Contains(string(r), p)
}

// ---------------------------------------------------------------------------
// do_spawn (watch.sh 1509–1691) — the real spawn
// ---------------------------------------------------------------------------

// spawnExecWall bounds one agenty invocation (the spawn path). The
// invocation legitimately runs long — the interactive path types a prompt,
// waits out repl_ready gates and their retries — so the wall is generous on
// purpose (LOCA-220): its job is to guarantee the single-threaded poll loop
// never waits forever on a wedged child, not to police healthy runs. When
// it fires the call fails closed (rc=1); a session the abandoned child did
// start is adopted by the next pass.
const spawnExecWall = 5 * time.Minute

// runAgenty mirrors `out=$( (cd "$proj" && 9>&- env LC_WORKER=1 "$AGENTY_BIN"
// "${args[@]}" "${prompt_args[@]}" 2>&1) ) || rc=$?`. The lock fd is closed
// for the child by construction (Go's os.OpenFile sets FD_CLOEXEC — the
// VODO-130 fix), LC_WORKER=1 marks the session watcher-spawned, and the
// prompt argument is the file's content with {{TOOLS.<category>}}
// placeholders rendered from the adapters registry (LOCA-41 — byte-parity
// with the oracle's tools_render_file, fixture K), trailing newlines
// stripped as before.
// agentOverride / spawnAgent — LOCA-224 lineage: a respawn of a pinned
// session passes the inherited agent id here. spawnAgent is the adapter the
// prompt renders against (the agent the session actually runs under);
// agentOverride travels to the wrapper as AGENTY_AGENT so the launch resolve
// honors the lineage instead of the selection. Both empty/default → today's
// behavior byte-for-byte (fresh pulls, unseeded machines).
func (w *watcher) runAgenty(proj string, args []string, pf string, withPrompt bool, agentOverride string, spawnAgent *agentAdapter) (string, int) {
	cmdArgs := append([]string{}, args...)
	if withPrompt {
		b, _ := os.ReadFile(pf)
		rendered, renderWarn := toolsRenderPrompt(string(b), agentMcpServersFile(spawnAgent), w.cfg.PromptDir)
		if renderWarn != "" {
			w.log(filepath.Base(proj), "prompt render: "+renderWarn)
		}
		cmdArgs = append(cmdArgs, strings.TrimRight(rendered, "\n"))
	}
	cmd := exec.Command(w.cfg.AgentyBin, cmdArgs...)
	cmd.Dir = proj
	cmd.Env = append(os.Environ(), "LC_WORKER=1")
	if agentOverride != "" {
		cmd.Env = append(cmd.Env, "AGENTY_AGENT="+agentOverride)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	// LOCA-220: wall-bound — cmd.Run() waits on the child, and a wedged
	// agenty child (or a descendant holding its stdout/stderr pipe) would
	// stall the poll loop exactly like the pstree incident. The wall is
	// generous on purpose: the invocation legitimately runs long (the
	// interactive path types a prompt, waits out repl_ready gates and their
	// retries), so the bound exists to guarantee the loop moves on, not to
	// police speed. On abandonment the child may still finish — the next
	// pass's adoptOrphanSessions picks the session up (self-healing) — and
	// the pass proceeds fail-closed with rc=1. The output buffer is NOT
	// read on the abandonment path: exec's copy goroutines may still be
	// writing to it.
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	timer := time.NewTimer(spawnExecWall)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		w.log(filepath.Base(proj), fmt.Sprintf("agenty invocation exceeded %v — abandoned; the child may still finish and the next pass adopts the session", spawnExecWall))
		return "", 1
	}
	rc := 0
	if err != nil {
		rc = 1
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
			if rc < 0 { // signal death: bash reports 128+signo
				if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					rc = 128 + int(ws.Signal())
				} else {
					rc = 1
				}
			}
		}
	}
	return buf.String(), rc
}

// headBytesTr mirrors `head -c 200 <<<"$out" | tr '\n' ' '` — the first 200
// bytes of the output (the herestring appends one newline), newlines to
// spaces.
func headBytesTr(s string) string {
	s += "\n"
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.ReplaceAll(s, "\n", " ")
}

// doSpawn mirrors do_spawn(): resource guard → log → DRY short-circuit or
// the real spawn → the state tail (last_spawn_at, spawned_at, hash_at_spawn,
// git_base) → GLOBAL_SPAWNED. The DRY branch FALLS THROUGH to the tail — the
// oracle's `if (( DRY ))` only skips the spawn itself (watch.sh 1535–1681),
// so a dry run still paces the retry and records the spawn epoch.
//
// keepAgent — LOCA-224 lineage: true at the RESPAWN sites (the spawn
// replaces an existing session of this project), false at the fresh-pull
// sites. A respawn inherits the agent pin its marker carries and hands it to
// the wrapper as AGENTY_AGENT: a session keeps running with the agent it was
// started with, even if the selection changed mid-run. A fresh pull never
// inherits — a dead session's stale pin must not override the selection
// forever.
func (w *watcher) doSpawn(proj, label, sf, pf, hHash string, keepAgent bool) {
	now := nowEpoch()
	// (a) RAM guard — runs BEFORE the DRY check, as in the oracle.
	if avail, ok := memAvailableKB(); ok && avail < w.cfg.MinFreeMemKB {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] SKIPPED (mem guard): MemAvailable %dKB < %dKB", label, avail, w.cfg.MinFreeMemKB))
		w.stSet(sf, "last_spawn_at", strconv.FormatInt(now, 10))
		w.globalSpawned = 1
		return
	}
	mode := w.cfg.NewSessionMode
	args := []string{}
	if mode != "" {
		args = append(args, mode)
	}
	modeShow := mode
	if modeShow == "" {
		modeShow = "interactive"
	}
	w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] via %s %s prompt=%s", label, w.cfg.AgentyBin, modeShow, filepath.Base(pf)))
	// LOCA-224 lineage resolution — after the spawn's own audit line, before
	// any invocation, so the prompt renders and the launch resolve both honor
	// the agent the lineage dictates. A dangling pin (the registry trees lost
	// the adapter) falls back to the selection — the same honest fallback
	// observation uses — and says so; observation never dies on a stale
	// marker, and neither does the lineage.
	agentOverride := ""
	spawnAgent := currentAgent()
	if keepAgent {
		if pin := w.markerPin(proj); pin != "" {
			if a, ok := agentByID(pin); ok {
				agentOverride = pin
				spawnAgent = a
				w.log(filepath.Base(proj), fmt.Sprintf("respawn inherits pinned agent %s", pin))
			} else {
				w.log(filepath.Base(proj), fmt.Sprintf("pinned agent %s is not registered anymore — respawn falls back to the current selection", pin))
			}
		}
	}
	if w.dry == 1 {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] (dry) — not started", label))
	} else {
		// The prompt is NOT a CLI argument in interactive mode (mcp_wait_settled
		// comment, watch.sh 1538–1541): headless (-p) has no REPL to type into
		// and keeps the arg behavior.
		out, rc := w.runAgenty(proj, args, pf, mode != "", agentOverride, spawnAgent)
		if rc != 0 {
			// Failed spawn: do NOT set spawned_at (that would trip the no-op
			// backoff); only the spawn cooldown paces retries.
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] FAILED (rc=%d) — retrying next cooldown :: %s", label, rc, headBytesTr(out)))
			w.stSet(sf, "last_spawn_at", strconv.FormatInt(now, 10))
			w.globalSpawned = 1
			return
		}
		mk := w.markerForProject(proj)
		newSess := markerField(mk, "session")
		// Record WHICH session this spawn produced (its marker start epoch):
		// a later RUNNING session whose marker start differs is EXTERNAL and
		// is never rotated/preempted (pre_scan_project).
		w.stSet(sf, "spawned_marker_started", markerStartedEpoch(mk))
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] rc=0 session=%s :: %s", label, orQ(newSess), headBytesTr(out)))
		if mode == "" && newSess != "" && w.tmuxHasSession(newSess) {
			w.spawnInteractive(proj, label, sf, pf, newSess)
		}
	}
	w.stSet(sf, "last_spawn_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "spawned_at", strconv.FormatInt(now, 10))
	w.stSet(sf, "hash_at_spawn", hHash)
	// Autopark churn guard: the repo-progress baseline for THIS session.
	w.stSet(sf, "git_base", w.gitFingerprint(proj))
	w.globalSpawned = 1
}

// spawnInteractive mirrors the interactive tail of do_spawn (watch.sh
// 1566–1680): baseline the conversation dir, accept the folder-trust menu,
// wait for the MCP settle, wait for the REPL footer, then type + verify the
// flattened prompt with up to three attempts (LOCA-11 busy-REPL guard).
func (w *watcher) spawnInteractive(proj, label, sf, pf, newSess string) {
	// Baseline NOW: the previous session (killed in an earlier rotation stage)
	// has already written its exit entry; this session has logged nothing yet.
	// LOCA-224: under the session's own adapter — the wrapper wrote the marker
	// (pin included) before runAgenty returned, so every probe below judges
	// the pane under the agent that is actually running in it.
	baseline := w.convDirFingerprint(proj)
	w.stSet(sf, "conv_baseline", baseline)
	time.Sleep(5 * time.Second)
	// LOCA-65: the trust-prompt text is adapter data (trust-prompt); an
	// adapter declaring none has no trust menu to accept — the check simply
	// never fires (claude-code default keeps "trust this folder" exactly).
	trustAgent := w.sessionAgent(proj)
	if pane, ok := w.tmux("capture-pane", "-p", "-t", newSess); ok && trustAgent.TrustPrompt != "" && strings.Contains(pane, trustAgent.TrustPrompt) {
		// LOCA-174: the menu's DEFAULT highlight is "No, exit" — a bare Enter
		// selects it and the agent dies before the REPL/MCP/conv-log exist
		// (pmaports streak=45, 2026-12-19..20). Navigate down to "Yes, I
		// trust this folder" first, then Enter.
		w.tmux("send-keys", "-t", newSess, "Down")
		time.Sleep(300 * time.Millisecond)
		w.tmux("send-keys", "-t", newSess, "Enter")
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] folder-trust menu: selected 'Yes, I trust this folder' (LOCA-174: a bare Enter takes the highlighted 'No, exit')", label))
	}
	w.mcpWaitSettled(proj, newSess, label)
	ready := false
	for k := 0; k < 60; k++ { // ~30 s bound
		if w.replReady(proj, newSess) {
			ready = true
			break
		}
		if !w.tmuxHasSession(newSess) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if ready {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] REPL ready (idle input footer present)", label))
	} else {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] REPL not confirmed ready within ~30 s — typing anyway (verify+retry below is the safety net)", label))
	}
	// Newlines folded to spaces so the whole prompt enters the input box as
	// one message (tr '\n\r\t' '   ' — every newline/CR/tab becomes a space,
	// including the file's trailing one). {{TOOLS.<category>}} placeholders
	// are rendered from the adapters registry BEFORE flattening (LOCA-41 —
	// byte-parity with the oracle's tools_render_file, fixture K); render
	// warnings are logged, never fail the spawn.
	pfBytes, _ := os.ReadFile(pf)
	// LOCA-224: rendered under the session's own adapter — a respawn's tools
	// map belongs to the agent the lineage pinned, not to today's selection.
	rendered, renderWarn := toolsRenderPrompt(string(pfBytes), agentMcpServersFile(w.sessionAgent(proj)), w.cfg.PromptDir)
	if renderWarn != "" {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] prompt render: %s", label, renderWarn))
	}
	promptOne := strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(rendered)
	w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] prompt flattened to %d chars from %s (tmux ~16 KiB command cap → chunked at %d B, max %d B)", label, len(promptOne), pf, w.cfg.SendChunk, lcSendChunkMax))
	// LOCA-67 AC#3: a skipped verify is LOGGED, never silent. An adapter that
	// declares no conv-log-dir gives the verify loop below no evidence to
	// check (opencode keeps its history in SQLite — a shipped fact, not a
	// gap). ONE line per spawn, before the attempts: the capability gap is a
	// spawn fact, not a per-iteration one — inside the loop (30 polls × up to
	// 3 attempts) a line would be spam, and convPromptFresh's comment points
	// here. LOCA-221 gave the window a second evidence channel for exactly
	// this shape — the pane's busy signal, polled IN the window (subPoll);
	// the post-window busy-REPL guard stays the safety net either way.
	verifyAgent := w.sessionAgent(proj)
	convCapable := verifyAgent.ConvLogDir != ""
	if !convCapable {
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] submission verify skipped — agent %q declares no conversation-log dir; the typed prompt cannot be verified (busy-REPL guard stays the safety net)", label, verifyAgent.Binary))
	}
	subOK, subBusy, subDead := false, false, false
	lastSendOK := true
	for attempt := 1; attempt <= 3; attempt++ {
		// LOCA-174: the agent may already be gone when the spawn starts (a
		// trust-menu "No, exit", a crash, an engine failure) — its exit marker
		// is on the pane, and typing into it means typing into the wrapper's
		// close-read prompt (whose Enter then closes the pane). Diagnose, kill
		// the dead pane (attach-if-alive would attach the next spawn to it),
		// and stop: no retry can help a dead agent.
		if code := w.paneAgentExited(newSess); code != "" {
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] agent process exited (code %s) before the prompt was submitted — no REPL to type into; dead pane killed, no further submission attempts (LOCA-174)", label, code))
			w.tmux("kill-session", "-t", newSess)
			subDead = true
			break
		}
		switch attempt {
		case 1:
			if n, okSend := w.sendTextChunked(newSess, promptOne); !okSend {
				lastSendOK = false
				w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] attempt 1: chunked send incomplete (%d chunks, %d B) — will clear and retype, not re-Enter", label, n, len(promptOne)))
			}
		case 2:
			if !lastSendOK {
				// A chunk was lost mid-send: the box holds a TRUNCATED prompt —
				// re-Entering would submit half of it. Clear and retype.
				w.tmux("send-keys", "-t", newSess, "C-u")
				time.Sleep(300 * time.Millisecond)
				_, okSend := w.sendTextChunked(newSess, promptOne)
				lastSendOK = okSend
			}
			// lastSendOK: text fully in the box but the Enter was dropped —
			// just re-Enter below.
		default:
			// still not submitted — clear the line and retype from scratch
			w.tmux("send-keys", "-t", newSess, "C-u")
			time.Sleep(300 * time.Millisecond)
			_, okSend := w.sendTextChunked(newSess, promptOne)
			lastSendOK = okSend
		}
		for k := 0; k < 20; k++ { // ~10 s bound per attempt
			if w.replReady(proj, newSess) {
				break
			}
			if !w.tmuxHasSession(newSess) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		w.tmux("send-keys", "-t", newSess, "Enter")
		subBusyWindow := false
		for j := 0; j < 30; j++ { // ~15 s bound per attempt
			// LOCA-221: a capability-less adapter has no conversation channel,
			// so the pane's busy signal is the ONLY evidence a turn ever ran —
			// poll it IN the window (subPoll's rule). For a conv-capable
			// adapter this stays zero extra tmux calls: the conversation is
			// the authority and the call sequence is byte-identical to before.
			busy := false
			if !convCapable {
				_, busy = w.paneState(proj, newSess)
			}
			switch subPoll(w.convPromptFresh(proj, promptOne, baseline, w.cfg.VerifyFreshWindow), busy, convCapable) {
			case subPollVerified:
				subOK = true
			case subPollBusy:
				subBusyWindow = true
			}
			if subOK || subBusyWindow {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if subOK {
			break
		}
		if subBusyWindow {
			// LOCA-221: the busy signal was seen DURING the window — the turn
			// is running, the Enter was received; same LOCA-11 treatment as
			// the post-window guard, caught before the window can expire.
			subBusy = true
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] REPL is BUSY during the verify window (turn running) — treating the prompt as submitted, not re-typing into a working session (duplicate-prompt guard, LOCA-11/221)", label))
			break
		}
		// LOCA-11 busy-REPL guard: the verify window expired but the REPL is
		// NOT at its idle footer — a turn is RUNNING, so the Enter was
		// received; C-u + re-type would queue a duplicate prompt.
		if !w.replReady(proj, newSess) && w.tmuxHasSession(newSess) {
			subBusy = true
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] submission check inconclusive but the REPL is BUSY (turn running) — treating the prompt as submitted, not re-typing into a working session (duplicate-prompt guard, LOCA-11)", label))
			break
		}
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] prompt not yet submitted (attempt %d/3) — retrying", label, attempt))
	}
	if subOK {
		sz := int64(0)
		if st, err := os.Stat(pf); err == nil {
			sz = st.Size()
		}
		w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] typed + VERIFIED %dB prompt into %s (submitted, session-scoped check)", label, sz, newSess))
	} else if subDead {
		// LOCA-174: the distinct agent-exit diagnosis is already logged —
		// never the "idling at the input box" ERROR for a dead agent.
	} else if !subBusy {
		if !convCapable {
			// LOCA-67/221: honest failure wording for a capability-less
			// adapter — the default message below promises a stuck-guard
			// reclaim, but with no conversation evidence NO guard can see this
			// session's submission (the stuck guard fails open on it), so the
			// claim would be false for exactly the adapters that hit this
			// branch. LOCA-221: the line states what was OBSERVED — no conv
			// channel and no busy signal in any window — instead of asserting
			// the prompt was never delivered: a turn too brief to poll could
			// have carried it.
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] ERROR: prompt not confirmed submitted after 3 attempts — agent %q declares no conversation-log dir and no busy signal was seen in any verify window; the prompt may sit unsubmitted in the input box or may already have been delivered — inspect the session manually", label, verifyAgent.Binary))
		} else {
			w.log(filepath.Base(proj), fmt.Sprintf("spawn[%s] ERROR: prompt not confirmed submitted after 3 attempts — session may be idling at the input box; the stuck-session guard (Monitor A) will reclaim it", label))
		}
	}
}

// ---------------------------------------------------------------------------
// write_recovery_handoff (watch.sh 1421–1505)
// ---------------------------------------------------------------------------

// convFileByMtime is one .jsonl in a conversation dir, newest last.
type convFileByMtime struct {
	path string
	mt   int64 // unix seconds, as find -printf '%T@' | cut -d. -f1
}

// convFilesByMtime mirrors `find dir -maxdepth 1 -name '*.jsonl' -printf
// '%T@ %p\n' | sort -n` — mtime ascending (stable; ties keep glob order).
func convFilesByMtime(dir string) []convFileByMtime {
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	out := make([]convFileByMtime, 0, len(files))
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		out = append(out, convFileByMtime{f, st.ModTime().Unix()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].mt < out[j].mt })
	return out
}

// convNewestEpoch mirrors the act_epoch find in Monitor C: the newest
// conversation file's mtime in whole seconds, 0 when there is none.
func (w *watcher) convNewestEpoch(proj string) int64 {
	fs := convFilesByMtime(w.convDir(proj))
	if len(fs) == 0 {
		return 0
	}
	return fs[len(fs)-1].mt
}

var paneTaskRe = regexp.MustCompile(`tasks? done|✔|⏳|✳|◼|◻`)

// paneTaskLines mirrors `tmux capture-pane -p | grep -aE '…' | tail -n 12 |
// sed 's/^[[:space:]]*//'` — the task-list lines at interruption.
func (w *watcher) paneTaskLines(sess string) string {
	out, ok := w.tmux("capture-pane", "-p", "-t", sess)
	if !ok {
		return ""
	}
	var matched []string
	for _, line := range strings.Split(out, "\n") {
		if paneTaskRe.MatchString(line) {
			matched = append(matched, strings.TrimLeft(line, " \t\v\f\r"))
		}
	}
	if len(matched) > 12 {
		matched = matched[len(matched)-12:]
	}
	return strings.Join(matched, "\n")
}

func gitRun(proj string, args ...string) string {
	out, ok := boundedOutput(probeExecTimeout, "git", append([]string{"-C", proj}, args...)...)
	if !ok {
		return ""
	}
	return strings.TrimRight(out, "\n") // $(...) strips trailing newlines
}

// jq slurp of a JSONL file: every line must parse, as jq -rs requires.
func slurpJSONL(path string) ([]map[string]any, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var out []map[string]any
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var v map[string]any
		if json.Unmarshal([]byte(line), &v) != nil {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

func jsonStr(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// jqLastAssistant mirrors the last_asst jq (-rs, raw): the last TWO
// substantial assistant text blocks (>20 chars), joined with "\n---\n",
// tail -c 2500. A non-object content element (jq "Cannot index string with
// string") or an unparseable line fails the whole slurp → "".
func jqLastAssistant(path string) string {
	objs, ok := slurpJSONL(path)
	if !ok || len(objs) == 0 {
		return ""
	}
	var texts []string
	for _, o := range objs {
		typ, _ := jsonStr(o["type"])
		if typ != "assistant" {
			continue
		}
		msg, ok := o["message"].(map[string]any)
		if !ok {
			continue // .message.content on null → null → []? → nothing
		}
		content, ok := msg["content"].([]any)
		if !ok {
			continue // string content: []? yields nothing
		}
		for _, el := range content {
			m, ok := el.(map[string]any)
			if !ok {
				return "" // jq errors: cannot index string/number with "type"
			}
			t, _ := jsonStr(m["type"])
			if t != "text" {
				continue
			}
			txt, ok := jsonStr(m["text"])
			if !ok {
				continue // .text|length on null → 0 → filtered
			}
			if len([]rune(txt)) > 20 {
				texts = append(texts, txt)
			}
		}
	}
	if len(texts) == 0 {
		return ""
	}
	if len(texts) > 2 {
		texts = texts[len(texts)-2:]
	}
	s := strings.Join(texts, "\n---\n")
	// The oracle cuts the last 2500 bytes of the jq OUTPUT (which ends with a
	// newline) and the $() around it strips ALL trailing newlines — mirror both.
	t := s + "\n"
	if len(t) > 2500 {
		t = t[len(t)-2500:] // tail -c 2500
	}
	return strings.TrimRight(t, "\n")
}

// jqLastUser mirrors the last_user jq (-rs, raw): the last user message whose
// content is a string longer than 10 chars, or an array of >10 text blocks
// (jq's length on an array counts ELEMENTS — mirrored). String content is
// the real-world case; the array case renders jq-style.
func jqLastUser(path string) string {
	objs, ok := slurpJSONL(path)
	if !ok || len(objs) == 0 {
		return ""
	}
	type candidate struct {
		isArray bool
		s       string
		arr     []string
	}
	var cands []candidate
	for _, o := range objs {
		typ, _ := jsonStr(o["type"])
		if typ != "user" {
			continue
		}
		msg, ok := o["message"].(map[string]any)
		if !ok {
			continue
		}
		switch c := msg["content"].(type) {
		case string:
			if len([]rune(c)) > 10 {
				cands = append(cands, candidate{s: c})
			}
		case []any:
			var texts []string
			bad := false
			for _, el := range c {
				m, ok := el.(map[string]any)
				if !ok {
					bad = true // jq errors mid-filter → whole run fails → ""
					break
				}
				t, _ := jsonStr(m["type"])
				if t == "text" {
					if txt, ok := jsonStr(m["text"]); ok {
						texts = append(texts, txt)
					} else {
						texts = append(texts, "") // .text missing → null in the array
					}
				}
			}
			if bad {
				return ""
			}
			if len(texts) > 10 {
				cands = append(cands, candidate{isArray: true, arr: texts})
			}
		}
	}
	if len(cands) == 0 {
		return ""
	}
	last := cands[len(cands)-1]
	var s string
	if last.isArray {
		// jq default rendering of a string array: one quoted element per line.
		var b strings.Builder
		b.WriteString("[\n")
		for i, el := range last.arr {
			if i > 0 {
				b.WriteString(",\n")
			}
			q, _ := json.Marshal(el)
			b.WriteString("  ")
			b.Write(q)
		}
		b.WriteString("\n]")
		s = b.String()
	} else {
		s = last.s
	}
	if len(s) > 800 {
		s = s[len(s)-800:] // tail -c 800
	}
	return s
}

// writeRecoveryHandoff mirrors write_recovery_handoff(): reconstruct a
// HANDOFF.md from the conversation log tail, the pane task list and git
// state for a session that died mid-turn without leaving one. Written
// atomically (mktemp + rename) so the replacement session reads a complete
// file; explicitly marked watcher-written — the CONTINUE prompt tells the
// session to verify against ground truth anyway.
func (w *watcher) writeRecoveryHandoff(proj, sess string, act int64) {
	base := filepath.Base(proj)
	// LOCA-224: the dead session's own conversation log — w.convDir reads the
	// marker pin, which the dying session's marker still carries.
	fs := convFilesByMtime(w.convDir(proj))
	newest := ""
	if len(fs) > 0 {
		newest = fs[len(fs)-1].path
	}
	lastAsst := ""
	lastUser := ""
	if newest != "" {
		lastAsst = jqLastAssistant(newest)
		lastUser = jqLastUser(newest)
	}
	tasks := w.paneTaskLines(sess)
	branch := gitRun(proj, "branch", "--show-current")
	status := gitRun(proj, "status", "--short")
	if lines := strings.Split(status, "\n"); len(lines) > 30 {
		status = strings.Join(lines[:30], "\n") // head -n 30 (no trailing newline)
	}
	log5 := gitRun(proj, "log", "--oneline", "-5")
	// date -d "@$act" '+%F %T' — act is always numeric here (find|cut gives
	// an integer or the :-0 default), so "unknown" never occurs in practice.
	actTS := time.Unix(act, 0).Format("2006-01-02 15:04:05")

	tmp, err := os.CreateTemp(proj, ".HANDOFF.md.")
	if err != nil {
		w.log(base, "recovery handoff: mktemp failed — NOT written")
		return
	}
	tmpName := tmp.Name()

	branchLog := branch
	if branchLog == "" {
		branchLog = "?"
	}
	branchBody := branch
	if branchBody == "" {
		branchBody = "detached/unknown"
	}
	convBase := filepath.Base(newest)
	if convBase == "" {
		convBase = "none"
	}
	statusLines := strings.Count(status, "\n") + 1 // grep -c '' <<<"${status:-}"

	var b strings.Builder
	b.WriteString("# HANDOFF — recovery after interrupted session (written by the watcher)\n")
	b.WriteString("\n")
	b.WriteString("> This handoff was NOT written by the previous session — it died mid-turn\n")
	b.WriteString("> without leaving one. It was reconstructed by the agenty watcher on\n")
	b.WriteString("> " + time.Now().Format("2006-01-02 15:04:05") + " from the conversation log, the task list and git state.\n")
	b.WriteString("> Verify everything below against ground truth before acting; ground truth wins.\n")
	b.WriteString("\n")
	b.WriteString("## Previous session\n")
	b.WriteString("- session: `" + sess + "` — interrupted (idle at the empty REPL, no conversation activity since " + actTS + ", no handoff/done marker)\n")
	if newest != "" {
		b.WriteString("- conversation log: `" + newest + "` (read its TAIL if you need the exact state of the in-flight work)\n")
	}
	b.WriteString("\n")
	if lastAsst != "" {
		b.WriteString("## Last words of the previous session (assistant text, verbatim)\n")
		b.WriteString("\n")
		b.WriteString(lastAsst + "\n")
		b.WriteString("\n")
	}
	if lastUser != "" {
		b.WriteString("## Last user message in that session\n")
		b.WriteString("\n")
		b.WriteString(lastUser + "\n")
		b.WriteString("\n")
	}
	if tasks != "" {
		b.WriteString("## Task list at interruption (pane capture)\n")
		b.WriteString("\n")
		b.WriteString("```\n")
		b.WriteString(tasks + "\n")
		b.WriteString("```\n")
		b.WriteString("\n")
	}
	b.WriteString("## Git state at recovery time\n")
	b.WriteString("- branch: `" + branchBody + "`\n")
	b.WriteString("- git status:\n")
	if status != "" {
		b.WriteString("```\n")
		b.WriteString(status + "\n")
		b.WriteString("```\n")
	} else {
		b.WriteString("(clean working tree)\n")
	}
	b.WriteString("\n")
	b.WriteString("- recent commits:\n")
	if log5 != "" {
		b.WriteString("```\n")
		b.WriteString(log5 + "\n")
		b.WriteString("```\n")
	} else {
		b.WriteString("(no commits / not a git repo)\n")
	}
	b.WriteString("\n")
	b.WriteString("## Instructions\n")
	b.WriteString("1. Verify the repo state above against ground truth (git status, git log, the Paca board). If they disagree, ground truth wins — note the discrepancy in your first task comment.\n")
	b.WriteString("2. Resume the IN-FLIGHT task(s) from the task list above; do NOT redo the done ones.\n")
	b.WriteString("3. If the previous session left a half-finished operation (uncommitted work, a stale background build, a branch mid-rework), check and repair it before continuing.\n")
	b.WriteString("4. Update this HANDOFF.md as you make progress (standard protocol).\n")

	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		w.log(base, "recovery handoff: mktemp failed — NOT written")
		return
	}
	tmp.Close()
	os.Rename(tmpName, filepath.Join(proj, "HANDOFF.md"))
	sz := int64(0)
	if st, err := os.Stat(filepath.Join(proj, "HANDOFF.md")); err == nil {
		sz = st.Size()
	}
	w.log(base, fmt.Sprintf("recovery HANDOFF.md written (%d bytes; conv=%s branch=%s status-lines=%d)", sz, convBase, branchLog, statusLines))
}
