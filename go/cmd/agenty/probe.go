package main

// Detection primitives — the read-only probes the decision machine runs
// against tmux, the process table, /proc, the conversation dirs and the
// vLLM metrics endpoint (watch.sh lines 309–470, 737–815, 1145–1221,
// 1281–1411). Every probe mirrors its bash counterpart's output contract
// exactly; external tools are invoked the same way (tmux, pstree, find,
// pgrep, git) so results cannot drift on tool semantics.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// wall-bounded external execution (LOCA-220)
// ---------------------------------------------------------------------------

// INCIDENT 2026-12-22 (LOCA-220): the daemon's single-threaded poll loop
// stalled 10–20 minutes, twice, with spawns ready. The SIGQUIT dump pinned
// goroutine 1 in syscall.waitid ← os/exec.(*Cmd).Output ← pstreeHasAgentProc:
// a pstree child wedged in the kernel (D-state under the machine's ~91 GiB
// GPU memory pre-commitment) that the context timeout's SIGKILL could not
// reap — an unreleasable child ignores SIGKILL and Cmd.Wait blocks on the
// waitid forever. The 10s CommandContext timeout had been there since LOCA-24
// (751e947e); it was never the missing piece — a context kill is
// best-effort, and the loop carried no deadline of its own. The same failure
// class reproduces without any D-state: a descendant that inherits the
// child's stdout pipe keeps Cmd.Output() blocked forever even after the
// direct child is killed or exits cleanly (verified on go1.27: both cases
// blocked a full 10 minutes, until the pipe holder died).
//
// The guarantee this section adds: every external command the poll loop runs
// carries a wall-clock deadline THE LOOP ITSELF ENFORCES. The context kill
// stays as the best-effort first line; when it is not enough, the caller
// abandons the child and moves on. An abandoned goroutine is a bounded leak
// — it finishes when the kernel finally releases the child — and the watcher
// self-heals: the next pass re-probes.
const (
	// probeExecTimeout is the context timeout for probe/action commands:
	// the SIGKILL it delivers is the first line against a hung child.
	probeExecTimeout = 10 * time.Second

	// probeWallGrace is added to probeExecTimeout before the caller gives
	// up on a child: the grace lets the context kill land and the child be
	// reaped on a healthy-but-slow machine before the wall abandons it.
	probeWallGrace = 2 * time.Second
)

// boundedOutput runs an external command with the caller enforcing a
// wall-clock deadline: the context (timeout) kill is best-effort first line,
// the wall (timeout + probeWallGrace) is the guarantee. It returns the
// command's stdout and ok — ok=false covers a non-zero exit (the partial
// stdout is STILL returned, exactly as os/exec's Output() does:
// discoverMarkers and cwTmux ride on that contract) and the wall abandoning
// a wedged child (empty output — the honest answer when the loop refused to
// wait).
func boundedOutput(timeout time.Duration, name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	type result struct {
		out string
		ok  bool
	}
	ch := make(chan result, 1) // buffered: the goroutine never blocks, even after abandonment
	go func() {
		out, err := cmd.Output()
		ch <- result{string(out), err == nil}
	}()
	timer := time.NewTimer(timeout + probeWallGrace)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.out, r.ok
	case <-timer.C:
		return "", false
	}
}

// boundedScan runs an in-process scan (the /proc walks) under the same wall
// discipline: fn runs in a goroutine and the caller returns onTimeout when
// the wall fires. The scans root at a tmux call and walk /proc — a wedged
// child or a pathological kernel state must not stall the loop. The caller
// chooses onTimeout per the LOCA-223 doctrine: a verdict that gates a
// DESTRUCTIVE action defaults to refusing the action.
func boundedScan(wall time.Duration, onTimeout bool, fn func() bool) bool {
	ch := make(chan bool, 1)
	go func() { ch <- fn() }()
	timer := time.NewTimer(wall)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		return onTimeout
	}
}

// ---------------------------------------------------------------------------
// tmux / process-tree probes
// ---------------------------------------------------------------------------

func (w *watcher) tmux(args ...string) (string, bool) {
	out, ok := boundedOutput(probeExecTimeout, "tmux", args...)
	if !ok {
		return "", false
	}
	return strings.TrimRight(out, "\n"), true
}

// tmuxRaw runs tmux and returns the RAW stdout — no trailing-newline strip.
// paneIdle needs it: the oracle's pipeline windowizes the raw capture bytes
// and lets $(...) strip the WINDOW's newlines; the two orders differ exactly
// when the pane's bottom lines are empty (see the paneIdle incident note).
func (w *watcher) tmuxRaw(args ...string) (string, bool) {
	out, ok := boundedOutput(probeExecTimeout, "tmux", args...)
	if !ok {
		return "", false
	}
	return out, true
}

// tmuxHasSession mirrors `tmux has-session -t "$sess" 2>/dev/null`.
func (w *watcher) tmuxHasSession(sess string) bool {
	_, ok := boundedOutput(probeExecTimeout, "tmux", "has-session", "-t", sess)
	return ok
}

// tmuxListPanesFirst mirrors `tmux list-panes -t "$s" -F '#{pane_pid}' | head -n1`.
func (w *watcher) tmuxListPanesFirst(sess string) string {
	out, ok := w.tmux("list-panes", "-t", sess, "-F", "#{pane_pid}")
	if !ok {
		return ""
	}
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		out = out[:i]
	}
	return strings.TrimSpace(out)
}

// tmuxDisplay mirrors `tmux display -p -t "$sess" '<format>'` (command
// substitution semantics: trailing newlines stripped, errors → "").
func (w *watcher) tmuxDisplay(sess, format string) string {
	out, ok := w.tmux("display", "-p", "-t", sess, format)
	if !ok {
		return ""
	}
	return out
}

// pstreeHasAgentProc mirrors `pstree -p "$pid" | grep -qE '<proc-pattern>'`
// — RUNNING ⇔ a process matching the ADAPTER's proc-pattern exists in the
// pane's process tree (LOCA-65: the pattern is adapter data, the shipped
// claude-code default keeps the old `(^|[^A-Za-z0-9_])claude\(` byte-for-byte).
// An adapter that declares no proc-pattern has nothing to match: false,
// never a guess.
//
// LOCA-222: the adapter is the CALLER's choice — the session's own pinned
// agent (sessionState), not whatever the global selection points at today.
func (w *watcher) pstreeHasAgentProc(pid string, a *agentAdapter) bool {
	if a == nil || a.ProcRe == nil {
		return false
	}
	out, ok := boundedOutput(probeExecTimeout, "pstree", "-p", pid)
	if !ok {
		return false
	}
	return a.ProcRe.MatchString(out)
}

// paneAgentProcAlive is the zombie-reclaim kill's second signature
// (LOCA-223): a DIRECT /proc scan of the pane's process subtree — one
// wall-bounded tmux call to root the scan (LOCA-220), then no pstree to
// misfire — answering "is an
// agent process (the adapter's proc-pattern) alive in the pane's tree right
// now?". The EXITED verdict that triggers a reclaim comes from probes that
// can fail transiently (a pstree timeout/error, a tmux hiccup); the kill it
// triggers is destructive, so the kill requires this independent
// confirmation. An adapter with no proc-pattern never reaches here — the
// reclaim itself is skipped for it (LOCA-82, decide.go). The
// "<comm>(<pid>)" render mimics pstree -p's output shape so the adapter's
// pattern matches exactly the way it does through pstree.
// LOCA-224: the scan judges under the SESSION's own adapter — the caller
// resolves it (w.sessionAgent) so the zombie guard's if-init and the
// confirmation share one resolution; a selection switch mid-run must not
// flip a live session's liveness judgment.
func (w *watcher) paneAgentProcAlive(sess string, a *agentAdapter) bool {
	// LOCA-220: wall-bounded — the scan roots at a tmux call and walks
	// /proc, and neither may stall the poll loop. The timeout verdict is
	// TRUE: this scan is the INDEPENDENT CONFIRMATION a destructive reclaim
	// requires (LOCA-223), so an unconfirmed scan must refuse the kill,
	// never license it.
	return boundedScan(probeExecTimeout+probeWallGrace, true, func() bool {
		return w.paneAgentProcAliveScan(sess, a)
	})
}

func (w *watcher) paneAgentProcAliveScan(sess string, a *agentAdapter) bool {
	if a.ProcRe == nil {
		return false
	}
	panePID := w.tmuxListPanesFirst(sess)
	if panePID == "" {
		return false // no pane process to root the scan at — life cannot be confirmed
	}
	kidsOf := map[string][]string{}
	comms := map[string]string{}
	dirEnts, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range dirEnts {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		line := strings.SplitN(string(b), "\n", 2)[0]
		open, closeIdx := strings.Index(line, "("), strings.LastIndex(line, ")")
		if open < 0 || closeIdx < open {
			continue
		}
		p := e.Name()
		rest := strings.TrimSpace(line[closeIdx+1:]) // strip "pid (comm) "
		f := strings.Fields(rest)
		if len(f) < 2 || !isAllDigits(f[1]) {
			continue
		}
		kidsOf[f[1]] = append(kidsOf[f[1]], p)
		comms[p] = line[open+1 : closeIdx]
	}
	queue := []string{panePID}
	seen := map[string]bool{}
	for len(queue) > 0 {
		q := queue[0]
		queue = queue[1:]
		if seen[q] {
			continue
		}
		seen[q] = true
		if a.ProcRe.MatchString(comms[q] + "(" + q + ")") {
			return true
		}
		queue = append(queue, kidsOf[q]...)
	}
	return false
}

// sessionState mirrors session_state(): sets the session state and name.
// Returns (state, sess) with state ∈ NONE|EXITED|RUNNING.
//
// LOCA-222: liveness is judged under the agent the SESSION was spawned with
// — the marker's agent pin when one exists (a config-driven spawn), else the
// global selection (today's behavior; legacy markers, unseeded machines).
// The 2026-12-22 incident: a selection switch made every live session of
// the previous agent match nothing → EXITED → the zombie reclaim
// mass-killed them.
func (w *watcher) sessionState(proj string) (string, string) {
	sess := ""
	marker := w.markerForProject(proj)
	if marker != "" {
		sess = markerField(marker, "session")
	}
	if sess == "" {
		sess = sessionName(proj)
	}
	if !w.tmuxHasSession(sess) {
		return "NONE", sess
	}
	pid := w.tmuxListPanesFirst(sess)
	if pid != "" && w.pstreeHasAgentProc(pid, sessionAgentFor(marker)) {
		return "RUNNING", sess
	}
	return "EXITED", sess
}

// sessionAgentFor resolves the agent a session's marker pins: the id the
// spawning adapter recorded, looked up in the registry trees. markerPath is
// the marker FILE's path (the markerForProject convention — "" = no marker).
// An unknown pin (the plugin tree lost the adapter) or no pin at all — a
// legacy marker, an unseeded machine — falls back to the global selection
// (currentAgent), today's behavior exactly. Observation never dies on a
// stale marker: the fallback is honest — the session is judged under what
// the machine currently knows.
func sessionAgentFor(markerPath string) *agentAdapter {
	if markerPath != "" {
		if id := markerField(markerPath, "agent"); id != "" {
			if a, ok := agentByID(id); ok {
				return a
			}
		}
	}
	return currentAgent()
}

// sessionAgent is the marker-file form for callers that only have the
// project path (the reclaim and replacement-spawn guards).
func (w *watcher) sessionAgent(proj string) *agentAdapter {
	return sessionAgentFor(w.markerForProject(proj))
}

// paneIdle mirrors pane_idle(): rc 0 ⇔ the REPL sits at an EMPTY input box
// with no live activity (byte-exact: ❯ = U+276F, NBSP = U+00A0).
//
// INCIDENT 2026-12-09 (LOCA-24, parity fixture F0): the first mirror of this
// function stripped trailing newlines from the WHOLE capture (w.tmux's
// TrimRight) BEFORE windowizing — the two orders are not equivalent. The
// oracle runs `c=$(capture-pane -p | tail -n 16)`: the window is taken from
// the RAW bytes and $(...) strips the WINDOW's newlines, so a pane whose
// bottom 16 lines are all blank but whose top carries content reads c="" →
// NOT idle, while the stripped-then-windowized Go saw the top content →
// idle → Monitor C recovered a session the oracle leaves alone (fixture F0
// caught it red; the real REPL keeps its footer at the bottom, so this only
// bites synthetic/edge panes — but the oracle's semantics are the contract).
// The window must come from the raw capture and the strip applied to the
// window, exactly like the bash pipeline.
func (w *watcher) paneIdle(proj, sess string) bool {
	raw, ok := w.tmuxRaw("capture-pane", "-p", "-t", sess)
	if !ok {
		return false
	}
	lines := strings.Split(raw, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1] // phantom element from the capture's final newline
	}
	// tail -n 16
	if len(lines) > 16 {
		lines = lines[len(lines)-16:]
	}
	// c=$(... | tail -n 16) — $(...) strips ALL trailing newlines of the
	// window; an all-blank window is "" → not idle.
	c := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if c == "" {
		return false
	}
	// input = 14th line of the window (3 lines from the bottom); absent → ""
	clines := strings.Split(c, "\n")
	input := ""
	if len(clines) >= 14 {
		input = clines[13]
	}
	// LOCA-65: the prompt glyph, the accepted "empty input" rests and the
	// live-activity markers are adapter data (idle-prompt / idle-blank-rests
	// / idle-markers). The shipped claude-code defaults keep the old literals
	// byte-for-byte (❯ = U+276F, NBSP = U+00A0). An adapter that declares
	// no prompt glyph has nothing to TrimPrefix — an adapter with no
	// blank-rests is never idle (honest, never a guess).
	// LOCA-224: the session's own adapter — the marker pin when one exists.
	a := w.sessionAgent(proj)
	rest := strings.TrimPrefix(input, a.IdlePrompt)
	blank := false
	for _, b := range a.IdleBlankRests {
		if rest == b {
			blank = true
			break
		}
	}
	if !blank {
		return false
	}
	// live-activity markers in the captured window — LOCA-263: lines carrying
	// the adapter's idle-done-line are FINISHED-turn summaries, not live
	// activity. Current Claude Code leaves a turn-completion line PERSISTING
	// in history above the idle input box ("✻ Cooked for 1m 31s · done
	// 12:11 AM"); the 2026-12-30 incident's session carried one inside the
	// bottom-16 window, the whole-window ✻ scan read it as a live turn, and
	// Monitor C silently skipped the idle session for 2h23m. Filter those
	// lines out of the marker scan only — the input-line check above still
	// sees the raw window (a done line is never the ❯ line in practice, and
	// the blank-rests contract must not weaken).
	scan := c
	if a.IdleDoneLine != "" {
		kept := make([]string, 0, len(clines))
		for _, ln := range clines {
			if !strings.Contains(ln, a.IdleDoneLine) {
				kept = append(kept, ln)
			}
		}
		scan = strings.Join(kept, "\n")
	}
	for _, marker := range a.IdleMarkers {
		if strings.Contains(scan, marker) {
			return false
		}
	}
	return true
}

// paneWorkInFlight mirrors pane_work_in_flight(): a DESCENDANT of the pane
// process is R (on-CPU) or D (uninterruptible I/O). One /proc sweep builds
// the parent→children map, then BFS.
func (w *watcher) paneWorkInFlight(sess string) bool {
	// LOCA-220: wall-bounded — the scan roots at a tmux call and walks
	// /proc, and neither may stall the poll loop. The timeout verdict is
	// TRUE — "work in flight" DEFERS Monitor C's recovery rather than
	// interrupting a session whose state could not be established.
	return boundedScan(probeExecTimeout+probeWallGrace, true, func() bool {
		return w.paneWorkInFlightScan(sess)
	})
}

func (w *watcher) paneWorkInFlightScan(sess string) bool {
	panePID := w.tmuxListPanesFirst(sess)
	if panePID == "" {
		return false
	}
	kidsOf := map[string][]string{}
	stateOf := map[string]string{}
	dirEnts, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range dirEnts {
		if !e.IsDir() {
			continue
		}
		p := e.Name()
		b, err := os.ReadFile(filepath.Join("/proc", p, "stat"))
		if err != nil {
			continue
		}
		line := strings.SplitN(string(b), "\n", 2)[0]
		open, closeIdx := strings.Index(line, "("), strings.LastIndex(line, ")")
		if open < 0 || closeIdx < open {
			continue
		}
		rest := strings.TrimSpace(line[closeIdx+1:]) // strip "pid (comm) " — comm may hold spaces
		f := strings.Fields(rest)
		if len(f) < 2 {
			continue
		}
		st, ppid := f[0], f[1]
		if !isAllDigits(ppid) {
			continue
		}
		kidsOf[ppid] = append(kidsOf[ppid], p)
		stateOf[p] = st
	}
	queue := []string{panePID}
	seen := map[string]bool{}
	for len(queue) > 0 {
		q := queue[0]
		queue = queue[1:]
		if seen[q] {
			continue
		}
		seen[q] = true
		st := stateOf[q]
		if st == "" {
			st = "S" // bash: ${state_of[$q]:-S}
		}
		if st == "R" || st == "D" {
			return true
		}
		queue = append(queue, kidsOf[q]...)
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// conversation-dir probes (session-scoped verification, watch.sh 1281–1411)
// ---------------------------------------------------------------------------

// convDir is the ADAPTER's conversation-log directory for the project
// (LOCA-65: conv-log-dir template, {{HOME}}/{{PROJECT_ESC}} placeholders;
// the shipped claude-code default yields ~/.claude/projects/<esc> exactly
// as before). An adapter declaring none yields "" — every probe below then
// fails honestly (no fingerprint, ReadDir error → quiet), never fakes activity.
// LOCA-224: the adapter is the SESSION's own (w.sessionAgent — the marker
// pin when one exists): a conversation log lives under the agent that wrote
// it, and a selection switch mid-run must not point these probes at the
// wrong agent's directory tree.
func (w *watcher) convDir(proj string) string {
	return agentConvDir(w.sessionAgent(proj), strings.ReplaceAll(proj, "/", "-"))
}

// convDirFingerprint mirrors conv_dir_fingerprint(): "<size> <name>" lines of
// the project's .jsonl files, sorted (byte order, as find|sort in C locale).
func (w *watcher) convDirFingerprint(proj string) string {
	d := w.convDir(proj)
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return ""
	}
	ents, err := os.ReadDir(d)
	if err != nil {
		return ""
	}
	var lines []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%d %s", fi.Size(), e.Name()))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// convDirFresh mirrors conv_dir_fresh(): no baseline → fail open (true);
// otherwise the fingerprint must differ from the stored baseline.
func (w *watcher) convDirFresh(proj, base string) bool {
	if base == "" {
		return true
	}
	return w.convDirFingerprint(proj) != base
}

// convQuiet mirrors conv_quiet(): rc 0 ⇔ the NEWEST .jsonl was last touched
// >= minutes ago (no conversation files at all also counts as quiet).
func (w *watcher) convQuiet(proj string, minutes int) bool {
	d := w.convDir(proj)
	ents, err := os.ReadDir(d)
	if err != nil {
		return true
	}
	var newest int64
	found := false
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		f := fi.ModTime().Unix() // find %T@ truncated the fraction; integer division does the same
		if !found || f > newest {
			newest = f
			found = true
		}
	}
	if !found {
		return true
	}
	now := time.Now().Unix()
	return now-newest >= int64(minutes)*60
}

// ---------------------------------------------------------------------------
// system / engine probes
// ---------------------------------------------------------------------------

// memAvailableKB mirrors mem_available_kb(): /proc/meminfo MemAvailable in KB
// (ok=false when unreadable — the spawn guard then skips, as in bash).
func memAvailableKB() (int, bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				if n, err := strconv.Atoi(f[1]); err == nil {
					return n, true
				}
			}
			return 0, true
		}
	}
	return 0, false
}

// metricSum mirrors metric_sum(): sum of the last field of lines matching
// ^vllm:<suffix>[ {], printed as an integer (awk's %d truncation).
func metricSum(suffix, text string) int {
	re := regexp.MustCompile(`^vllm:` + regexp.QuoteMeta(suffix) + `[ {]`)
	sum := 0.0
	for _, line := range strings.Split(text, "\n") {
		if !re.MatchString(line) {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if v, err := strconv.ParseFloat(f[len(f)-1], 64); err == nil {
			sum += v
		}
	}
	return int(sum) // awk printf "%d": truncate toward zero
}

var kvCacheRe = regexp.MustCompile(`kv_cache_max_concurrency="([0-9]+(\.[0-9]+)?)"`)

// vllmKVCacheMaxConcurrency mirrors vllm_kv_cache_max_concurrency(): the
// float string from the kv_cache_max_concurrency label of the first
// vllm:cache_config_info line, "" on failure. LOCA-74: the URL and path come
// from the resolved engine contract (engineProbe) — the same vLLM-shaped read
// for the override/default, the profile's metrics path for a registry flavor.
func (w *watcher) vllmKVCacheMaxConcurrency() string {
	m, err := w.httpGet(w.engine.url+w.engine.metrics, 5*time.Second)
	if err != nil || m == "" {
		return ""
	}
	for _, line := range strings.Split(m, "\n") {
		if strings.HasPrefix(line, "vllm:cache_config_info{") {
			if mv := kvCacheRe.FindStringSubmatch(line); mv != nil {
				return mv[1]
			}
			return ""
		}
	}
	return ""
}

var maxNumSeqsRe = regexp.MustCompile(`.*--max-num-seqs[ =]([0-9]+).*`)

// vllmMaxNumSeqs mirrors vllm_max_num_seqs(): the engine's hard --max-num-seqs
// from the running `vllm serve` process's command line (pgrep -f, first
// candidate carrying the flag wins), falling back to WATCH_MAX_SESSIONS_FALLBACK.
func (w *watcher) vllmMaxNumSeqs() string {
	out, ok := boundedOutput(probeExecTimeout, "pgrep", "-f", "vllm( |/)serve")
	if ok {
		for _, p := range strings.Fields(out) {
			cmd, err := os.ReadFile(filepath.Join("/proc", p, "cmdline"))
			if err != nil {
				continue
			}
			s := strings.ReplaceAll(string(cmd), "\x00", " ")
			if mv := maxNumSeqsRe.FindStringSubmatch(s); mv != nil && isAllDigits(mv[1]) {
				if n, _ := strconv.Atoi(mv[1]); n > 0 {
					return mv[1]
				}
			}
		}
	}
	return w.cfg.MaxSessionsFallback
}

// gitFingerprint mirrors git_fingerprint(): "HEAD12|porcelain16" — the
// autopark churn guard's repo-progress signal. Session artifacts (HANDOFF.md,
// .agenty-*/.local-claude-* (LOCA-14) markers, .mcp/) are filtered out of the working
// tree digest: counting them as change would make every deferral rotation
// look like progress — exactly the churn being measured.
func (w *watcher) gitFingerprint(proj string) string {
	head, ok := boundedOutput(probeExecTimeout, "git", "-C", proj, "rev-parse", "HEAD")
	if !ok {
		return ""
	}
	h := strings.TrimSpace(head)
	if h == "" {
		return ""
	}
	por, _ := boundedOutput(probeExecTimeout, "git", "-C", proj, "status", "--porcelain")
	fpRe := regexp.MustCompile(`(^|/)HANDOFF\.md$|\.(agenty|local-claude)-|(^|/)\.mcp/`) // LOCA-14 transitional names filtered too
	var kept strings.Builder
	for _, line := range strings.Split(por, "\n") {
		if line == "" {
			continue
		}
		if !fpRe.MatchString(line) {
			kept.WriteString(line)
			kept.WriteString("\n")
		}
	}
	sum := sha256.Sum256([]byte(kept.String()))
	digest := hex.EncodeToString(sum[:])[:16]
	if len(h) > 12 {
		h = h[:12]
	}
	return h + "|" + digest
}

// ---------------------------------------------------------------------------
// HTTP (curl -fsS --max-time N equivalents: fail on >= 400 and on timeout)
// ---------------------------------------------------------------------------

func (w *watcher) httpGet(url string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("http %d", resp.StatusCode)
	}
	return string(body), nil
}

// ---------------------------------------------------------------------------
// engine probe contract (LOCA-74 — docs/PLAN-llm-api.md §3, §8)
// ---------------------------------------------------------------------------

// engineProbe is the watcher's contract with the engine: where to probe,
// what may be read, and which endpoint's identity output may name. It is
// derived from the registry's ONE resolve call (the LOCA-72 contract — no
// surface recomputes resolution) via resolveEngineProbe, never re-derived
// per pass. Every consumer branches on its FIELDS (metrics / probe /
// dialHost / listsModels), never on a flavor-name string — the LOCA-67
// capability rule applied to the engine.
type engineProbe struct {
	id          string // registry id ("" for the override/default — output stays byte-identical)
	name        string // registry display name ("" when unnamed)
	flavor      string // profile flavor ("" when unnamed)
	url         string // base URL everything is probed against
	metrics     string // metrics path, "" = the flavor declares none (honest skip)
	probe       string // HTTP probe path, "" = no HTTP probe (connect check only)
	dialHost    bool   // reachability = TCP dial of the URL's host
	listsModels bool   // the probe response is the served model list
	// instance is the instance source that drove this contract (LOCA-108,
	// PLAN-cloud-llm-toggle §3/§4): instanceHarness when the registry answered
	// the subscription, "" otherwise (endpoint mode — today's world, byte
	// identical). Branching on it is field branching like the rest (the
	// LOCA-67 rule): under harness the contract carries no URL/probe/metrics,
	// the capacity gate takes its logged-skip path and the engine-reachability
	// spawn gate does not apply — there is no engine to reach.
	instance string
}

// engineProbeDefault is today's world: the compiled-in default URL with the
// vLLM-shaped contract (metrics + model list). The override and every
// degraded fallback land here too — an unseeded machine must behave
// byte-identically to pre-LOCA-74 (the parity contract).
func engineProbeDefault(defaultURL string) engineProbe {
	return engineProbe{
		url:         defaultURL,
		metrics:     "/metrics",
		probe:       "/v1/models",
		listsModels: true,
	}
}

// probeLabel is how output names the probe: metrics (a metrics path exists),
// models (an HTTP probe path exists), unprobed (connect check only — nothing
// may be invented for it).
func (e engineProbe) probeLabel() string {
	switch {
	case e.metrics != "":
		return "metrics"
	case e.probe != "":
		return "models"
	case e.dialHost:
		return "unprobed"
	default:
		return ""
	}
}

// resolveEngineProbe derives the watcher's engine contract from the registry's
// ONE resolve call. The watcher is an OBSERVATION surface (the LOCA-67/LOCA-73
// honesty rule): a config error or a refusal becomes a note — the caller warns
// it once on stderr and falls back to the compiled-in default — never a death
// the way a launch surface would.
//
// The note is EMPTY for the paths that must stay invisible: the env override
// (vLLM-shaped, no id — the parity harnesses' contract), the unseeded machine
// (no endpoints.json — today's world, byte-identical) and the harness instance
// (LOCA-108 — a chosen state, not a degradation; its skips are logged where
// they happen). The unseeded/refused distinction is made with fileExists, the
// LOCA-73 precedent — never by string-matching the resolve reason.
func resolveEngineProbe(defaultURL, confDir string, getenv func(string) string, probe endpointProbe) (engineProbe, string) {
	out, err := endpointsResolve(confDir, getenv, probe)
	if err != nil {
		return engineProbeDefault(defaultURL), fmt.Sprintf("endpoint registry error: %v — falling back to %s", err, defaultURL)
	}
	if out.Override != nil {
		// The escape hatch wins before the file is even read (LOCA-72):
		// vLLM-shaped at the override URL, no id — byte-identical output.
		// It stays above the mode too (PLAN §5): a harness config under the
		// override never reaches the branch below.
		return engineProbe{
			url:         out.Override.BaseURL,
			metrics:     "/metrics",
			probe:       "/v1/models",
			listsModels: true,
		}, ""
	}
	if out.Instance == instanceHarness {
		// LOCA-108 (PLAN §4): the instance source is the agent's own
		// subscription — the harness contract. No URL, no probe, no metrics,
		// no endpoint identity: every consumer degrades honestly (the
		// capacity gate's logged-skip path, the spawn gate's bypass) and
		// nothing is invented. NO note: harness is a chosen state, not a
		// degradation — the note channel is for registry errors and
		// refusals, and the skips are logged where they happen.
		return engineProbe{instance: instanceHarness}, ""
	}
	if out.Endpoint != nil {
		ep := *out.Endpoint
		prof, ok := endpointProfileFor(ep.Flavor)
		if !ok {
			// Unreachable through the parser (it refuses unknown flavors at
			// read time) — defensive, still an honest note, never a panic.
			return engineProbeDefault(defaultURL), fmt.Sprintf("endpoint registry error: unknown flavor %q for endpoint %q — falling back to %s", ep.Flavor, ep.ID, defaultURL)
		}
		return engineProbe{
			id:          ep.ID,
			name:        ep.Name,
			flavor:      ep.Flavor,
			url:         ep.BaseURL,
			metrics:     prof.MetricsPath,
			probe:       prof.ProbePath,
			dialHost:    prof.DialHost,
			listsModels: prof.ListsModels,
		}, ""
	}
	// Endpoint == nil: either an unseeded machine (silent — today's world) or
	// a seeded registry that refuses (warn, naming every candidate and why).
	if _, serr := os.Stat(filepath.Join(confDir, "endpoints.json")); serr != nil {
		return engineProbeDefault(defaultURL), ""
	}
	return engineProbeDefault(defaultURL), fmt.Sprintf("endpoint resolution refused (%s) — falling back to %s", out.Reason, defaultURL)
}

// resolveEngine fills w.engine from the registry's ONE resolve call and warns
// once on stderr when the registry refused or misconfigured. Call it ONCE at
// every entry point (watch subcommand, panel status build) before the first
// probe: a registry edit is picked up on watcher restart — the watch.conf
// precedent (resolution is not re-read per pass, and the per-pass probe must
// not re-probe the registry).
func (w *watcher) resolveEngine() {
	ep, note := resolveEngineProbe(w.cfg.VLLMURL, agentsConfDir(), os.Getenv, defaultEndpointProbe)
	w.engine = ep
	if note != "" {
		w.warnf("%s", note)
	}
}

// engineReachable probes the engine per the flavor profile's FIELDS: the
// profile's HTTP probe path when it has one (2xx = reachable), else — when no
// HTTP probe is declared — a TCP dial of the URL's host. A profile that
// declares neither is honest "unreachable": nothing may be invented. This is
// the watcher's reachability read for flavors WITHOUT metrics (updateIdleRun);
// the metrics-shaped path keeps its today's read.
func (w *watcher) engineReachable() bool {
	if w.engine.probe != "" {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get(strings.TrimRight(w.engine.url, "/") + w.engine.probe)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode >= 200 && resp.StatusCode <= 299
	}
	if w.engine.dialHost {
		u, err := url.Parse(w.engine.url)
		if err != nil || u.Host == "" {
			return false
		}
		conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	return false
}
