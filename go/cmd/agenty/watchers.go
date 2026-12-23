package main

// Custom watchers engine (LOCA-54, PLAN-custom-watchers §3–4): the runtime
// half of the user-defined watcher tier. A custom watcher is one declarative
// definition — ~/.config/agenty/watchers.d/<name>.conf + <name>.prompt.md —
// read by ONE generic engine that runs the definitions that are due:
//
//	agenty watchers check-due        the timer-driven entry (oneshot)
//	agenty watchers list            name / schedule / enabled / last / next / live
//	agenty watchers status [name]   read-only state + live panes + log tail
//	agenty watchers run <name> [--dry-run]   run now, guards intact
//
// The authoring face (LOCA-55, PLAN §5) creates and maintains definitions
// through the same validator the loader runs:
//
//	agenty watchers add <name> --dir <d> --schedule <spec> [--prompt-file <f> | --prompt - | $EDITOR]
//	agenty watchers edit <name> [--set KEY=VALUE ...] [--prompt-file <f> | --prompt - | $EDITOR]
//	agenty watchers remove <name>
//
// A scripted (non-TTY) add/edit with no prompt source is refused with the
// usage line — the framework never prompts from a script.
//
// The engine never does the watcher's work — that is the spawned session's
// job, exactly as the rotation watcher's rule says. Spawn reuses the
// rotation watcher's session path (runAgenty-style launch of the wrapper in
// the definition's DIR with the prompt file) but keeps its own marker
// namespace: sessions are named agcw-<name>-<epoch> and carry an
// .agenty-custom-<name> marker, so a custom session inside a scanned repo is
// never adopted as a project session by the rotation watcher (PLAN §11 risk
// 1 — pinned by TestCWSessionName and TestCWMarkerNamespace).
//
// Conventions per watchers/README.md: dry-run and status on every decision
// path, cooldowns on everything that can churn (RETRY_MIN paces skipped
// runs — never spin), graceful-first kill (C-c, grace, then hard kill) for
// TIMEOUT_MIN-capped sessions, per-watcher state + flock + log under
// ~/.local/state/agenty/watchers/.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// definition model
// ---------------------------------------------------------------------------

// cwDef is one parsed definition. Invalid carries the refusal reason ("" when
// the definition is loadable); an invalid definition is listed but never
// fired and never written to state ("refused before anything is written").
type cwDef struct {
	Name       string // filename stem — the identity; no NAME key to drift from it
	Path       string // the .conf path
	Dir        string // working directory of the spawned session (absolute)
	Schedule   string // the raw schedule spec, as written
	Prompt     string // absolute prompt file path, or "workflow:<name>" (LOCA-152)
	Model      string // engine model override ("" = wrapper default)
	Enabled    bool
	TimeoutMin int // wall-clock cap per session; 0 = uncapped
	MaxLive    int // concurrent live sessions this watcher may hold
	RetryMin   int // minutes between attempts after a skipped run
	Invalid    string
	MTime      int64 // .conf mtime — the first-fire anchor when no state exists
}

// cwSchedule is a parsed SCHEDULE: a duration (secs) or a daily/weekly time.
type cwSchedule struct {
	kind string // duration | daily | weekly
	secs int64
	hh   int
	mm   int
	day  string // Sun..Sat for weekly
}

// cwState is one watcher's state file (<name>.json). Ints are read from both
// the JSON-number and the JSON-string form (hand-written states use strings;
// the engine writes numbers — cwReadState accepts both).
type cwState struct {
	Created     int64  `json:"created"`
	LastRun     int64  `json:"last_run"`
	LastAttempt int64  `json:"last_attempt"`
	Session     string `json:"session,omitempty"`
	Error       string `json:"error,omitempty"`
}

// ---------------------------------------------------------------------------
// name + schedule validation — the ONE validator both authoring faces share
// (the CLI's add/edit and the panel's POST/PUT run through these)
// ---------------------------------------------------------------------------

var cwReservedNames = map[string]bool{"task-rotation": true, "maintenance": true, "watchers": true}

// cwValidateName enforces the slug ^[a-z0-9][a-z0-9-]{1,62}$ (min 2, max 63)
// and the reserved names. "" when valid, else the refusal reason the faces
// print. The reserved check names the collision so the message is actionable.
func cwValidateName(name string) string {
	if name == "" {
		return "name is required"
	}
	if cwReservedNames[name] {
		return fmt.Sprintf("name %q is reserved (built-in watcher)", name)
	}
	if len(name) < 2 || len(name) > 63 {
		return fmt.Sprintf("name %q must be 2-63 characters", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
		if i == 0 {
			// first char: alnum only (a leading '-' would read as a flag)
			ok = (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		}
		if !ok {
			return fmt.Sprintf("name %q must match ^[a-z0-9][a-z0-9-]{1,62}$ (lowercase, digits, dashes)", name)
		}
	}
	return ""
}

var (
	cwDurRe    = regexp.MustCompile(`^([1-9][0-9]*)([mhd])$`)
	cwDailyRe  = regexp.MustCompile(`^daily (\d{2}):(\d{2})$`)
	cwWeeklyRe = regexp.MustCompile(`^weekly ([A-Za-z]+) (\d{2}):(\d{2})$`)
)

// cwDayName maps a weekday token (any case, 3-letter or full) to the
// canonical 3-letter form; ok=false for anything else.
func cwDayName(tok string) (string, bool) {
	m := map[string]string{
		"sun": "Sun", "sunday": "Sun",
		"mon": "Mon", "monday": "Mon",
		"tue": "Tue", "tues": "Tue", "tuesday": "Tue",
		"wed": "Wed", "wednesday": "Wed",
		"thu": "Thu", "thur": "Thu", "thurs": "Thu", "thursday": "Thu",
		"fri": "Fri", "friday": "Fri",
		"sat": "Sat", "saturday": "Sat",
	}
	if d, ok := m[strings.ToLower(tok)]; ok {
		return d, true
	}
	return "", false
}

// cwParseSchedule parses the SCHEDULE spec: a duration (30m/6h/2d — no
// leading zeros, no zero) or daily HH:MM / weekly DAY HH:MM (24-hour, the
// weekday in any case or full name, normalised to 3 letters). "" reason when
// valid, else the refusal.
func cwParseSchedule(spec string) (cwSchedule, string) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return cwSchedule{}, "empty schedule"
	}
	if m := cwDurRe.FindStringSubmatch(spec); m != nil {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return cwSchedule{}, "duration out of range"
		}
		mult := int64(60)
		switch m[2] {
		case "h":
			mult = 3600
		case "d":
			mult = 86400
		}
		return cwSchedule{kind: "duration", secs: n * mult}, ""
	}
	if m := cwDailyRe.FindStringSubmatch(spec); m != nil {
		return cwTimeSchedule("daily", "", m[1], m[2])
	}
	if m := cwWeeklyRe.FindStringSubmatch(spec); m != nil {
		day, ok := cwDayName(m[1])
		if !ok {
			return cwSchedule{}, fmt.Sprintf("unknown weekday %q (Sun..Sat)", m[1])
		}
		return cwTimeSchedule("weekly", day, m[2], m[3])
	}
	return cwSchedule{}, "unrecognised schedule (want 30m/6h/2d, 'daily HH:MM' or 'weekly DAY HH:MM')"
}

func cwTimeSchedule(kind, day, hh, mm string) (cwSchedule, string) {
	h, err1 := strconv.Atoi(hh)
	m, err2 := strconv.Atoi(mm)
	if err1 != nil || err2 != nil {
		return cwSchedule{}, "bad time"
	}
	if h > 23 || m > 59 {
		return cwSchedule{}, fmt.Sprintf("time %s:%s out of range (HH 00-23, MM 00-59)", hh, mm)
	}
	return cwSchedule{kind: kind, day: day, hh: h, mm: m}, ""
}

// ---------------------------------------------------------------------------
// due / next-occurrence computation
// ---------------------------------------------------------------------------

// cwDueNow reports whether the watcher is due at `now` given its anchor
// (last run, else creation, else definition mtime):
//   - duration: due once now >= anchor + secs;
//   - daily/weekly: due once the most recent occurrence at/before now is
//     AFTER the anchor — so a watcher added at 14:00 with daily 04:00 waits
//     until tomorrow 04:00 (first fire = the next scheduled time, never
//     "immediately because it was added").
func cwDueNow(s cwSchedule, anchor, now int64) bool {
	if s.kind == "duration" {
		return now >= anchor+s.secs
	}
	return cwPrevOccurrence(s, now) > anchor
}

// cwPrevOccurrence returns the most recent occurrence of s at/before now
// (epoch seconds), 0 when none can be found within the walk bound.
func cwPrevOccurrence(s cwSchedule, now int64) int64 {
	nn := time.Unix(now, 0)
	if s.kind == "daily" {
		today := time.Date(nn.Year(), nn.Month(), nn.Day(), s.hh, s.mm, 0, 0, nn.Location())
		if !today.After(nn) {
			return today.Unix()
		}
		return today.AddDate(0, 0, -1).Unix()
	}
	for d := 0; d < 8; d++ {
		day := time.Date(nn.Year(), nn.Month(), nn.Day()-d, s.hh, s.mm, 0, 0, nn.Location())
		if day.Format("Mon") == s.day && !day.After(nn) {
			return day.Unix()
		}
	}
	return 0
}

// cwNextAfter returns the next occurrence strictly after t (duration: the
// next anchor + secs, i.e. t + secs).
func cwNextAfter(s cwSchedule, t int64) int64 {
	if s.kind == "duration" {
		return t + s.secs
	}
	tt := time.Unix(t, 0)
	if s.kind == "daily" {
		cand := time.Date(tt.Year(), tt.Month(), tt.Day(), s.hh, s.mm, 0, 0, tt.Location())
		if cand.After(tt) {
			return cand.Unix()
		}
		return cand.AddDate(0, 0, 1).Unix()
	}
	for d := 1; d <= 8; d++ {
		day := time.Date(tt.Year(), tt.Month(), tt.Day()+d, s.hh, s.mm, 0, 0, tt.Location())
		if day.Format("Mon") == s.day && day.After(tt) {
			return day.Unix()
		}
	}
	return t + 7*86400 // unreachable: a weekday occurs every 7 days
}

// cwSessionName derives the tmux session name for a custom watcher's spawn.
// The agcw- prefix deliberately collides with NEITHER rotation adoption
// prefix (ag-, lc-) — a custom session inside a scanned repo must never be
// picked up as a project session (PLAN §11 risk 1).
func cwSessionName(name string, epoch int64) string {
	return fmt.Sprintf("agcw-%s-%d", name, epoch)
}

// cwMarkerName is the marker file a custom spawn carries (the wrapper writes
// it via AGENTY_MARKER) — its own namespace, invisible to the rotation scan.
func cwMarkerName(name string) string { return ".agenty-custom-" + name }

// cwAgent resolves the adapter for a custom watcher's sessions (LOCA-224):
// the agent pin the wrapper wrote into the spawn marker is the session's own
// — a selection switch mid-run must not change which agent's facts (ready
// pattern, proc-pattern, conv dir, MCP cache) judge its panes. No marker
// (a stubbed wrapper, a pre-pin spawn) or a dangling pin falls back to the
// global selection — sessionAgentFor's honest fallback.
func cwAgent(d cwDef) *agentAdapter {
	return sessionAgentFor(filepath.Join(d.Dir, cwMarkerName(d.Name)))
}

// ---------------------------------------------------------------------------
// definition loading
// ---------------------------------------------------------------------------

// cwParseConf parses KEY=VALUE lines the same engine as watch.conf
// (isIdent keys, confValue quoting/comments/$HOME expansion) into a map.
func cwParseConf(text string) map[string]string {
	vals := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if !isIdent(key) {
			continue
		}
		vals[key] = confValue(strings.TrimSpace(line[eq+1:]))
	}
	return vals
}

// cwValidateVals is THE one validator (PLAN-custom-watchers §5): the
// load-time path (cwLoadDefs), the CLI authoring face (add/edit) and — from
// LOCA-56 — the panel's POST/PUT all run through it, so no face can drift
// from another. It takes the parsed conf map for definition `name` (defDir
// resolves a relative PROMPT and builds the .conf path) and returns the
// filled definition plus the refusal reason ("" when valid). Validation is
// name, schedule and DIR shape (absolute, non-empty) + the knobs; DIR
// existence and prompt readability are checked at spawn time (a definition
// whose DIR disappears between add and fire records the error and retries —
// PLAN §11). The authoring faces additionally require the DIR to exist at
// add time — a typo is caught before anything is written.
func cwValidateVals(name string, vals map[string]string, defDir string) (cwDef, string) {
	d := cwDef{
		Name:     name,
		Path:     filepath.Join(defDir, name+".conf"),
		Enabled:  true,
		RetryMin: 30,
		MaxLive:  1,
	}
	if r := cwValidateName(name); r != "" {
		return d, r
	}
	schedRaw := strings.TrimSpace(vals["SCHEDULE"])
	_, reason := cwParseSchedule(schedRaw)
	if reason != "" {
		return d, "SCHEDULE: " + reason
	}
	d.Schedule = schedRaw
	dirVal := strings.TrimSpace(vals["DIR"])
	if dirVal == "" {
		return d, "DIR is required"
	}
	if !filepath.IsAbs(dirVal) {
		return d, "DIR must be an absolute path"
	}
	d.Dir = dirVal
	p := strings.TrimSpace(vals["PROMPT"])
	if p == "" {
		p = name + ".prompt.md"
	}
	// LOCA-152: PROMPT=workflow:<name> is a catalog reference resolved at
	// spawn time (cwPromptBytes, PLAN-skills-catalog §3.4) — not a file
	// path, so the defDir-relative conversion below must not touch it.
	if !strings.HasPrefix(p, cwWorkflowPromptPrefix) && !filepath.IsAbs(p) {
		p = filepath.Join(defDir, p)
	}
	d.Prompt = p
	d.Model = strings.TrimSpace(vals["MODEL"])
	if v, ok := vals["ENABLED"]; ok {
		switch v {
		case "1":
			d.Enabled = true
		case "0":
			d.Enabled = false
		default:
			return d, "ENABLED must be 1 or 0"
		}
	}
	for _, knob := range []struct {
		key string
		dst *int
		min int
	}{
		{"RETRY_MIN", &d.RetryMin, 0},
		{"MAX_LIVE", &d.MaxLive, 1},
		{"TIMEOUT_MIN", &d.TimeoutMin, 0},
	} {
		if v, ok := vals[knob.key]; ok {
			n, err := atoiSafe(v)
			if err != nil || n < knob.min {
				return d, fmt.Sprintf("%s must be an integer >= %d", knob.key, knob.min)
			}
			*knob.dst = n
		}
	}
	return d, ""
}

// cwLoadDefs reads every <name>.conf in dir, sorted by name. Every .conf
// becomes a definition — an invalid one is loaded WITH its refusal reason so
// list/status can show why it never fires. Validation runs through
// cwValidateVals — the same validator the authoring faces run (one
// validator, both faces; PLAN §5).
func cwLoadDefs(dir string) []cwDef {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var defs []cwDef
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".conf")
		d := cwDef{
			Name:     name,
			Path:     filepath.Join(dir, e.Name()),
			Enabled:  true,
			RetryMin: 30,
			MaxLive:  1,
		}
		if fi, err := e.Info(); err == nil {
			d.MTime = fi.ModTime().Unix()
		}
		b, err := os.ReadFile(d.Path)
		if err != nil {
			d.Invalid = "conf unreadable: " + err.Error()
			defs = append(defs, d)
			continue
		}
		vd, reason := cwValidateVals(name, cwParseConf(string(b)), dir)
		vd.MTime = d.MTime
		if reason != "" {
			vd.Invalid = reason
			defs = append(defs, vd)
			continue
		}
		defs = append(defs, vd)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	return defs
}

// ---------------------------------------------------------------------------
// paths, state, logging
// ---------------------------------------------------------------------------

// cwWatchersDir is the definition directory (seeded empty by the installer;
// the engine never creates it — a missing dir is a clean no-op).
func cwWatchersDir(c cfg) string { return filepath.Join(c.PromptDir, "watchers.d") }

// cwStateDir holds the per-watcher state, log and lock files.
func cwStateDir(c cfg) string { return filepath.Join(c.LCState, "watchers") }

func cwStatePath(c cfg, name string) string { return filepath.Join(cwStateDir(c), name+".json") }
func cwLogPath(c cfg, name string) string   { return filepath.Join(cwStateDir(c), name+".log") }
func cwLockPath(c cfg, name string) string  { return filepath.Join(cwStateDir(c), name+".lock") }

// cwAnchor is the due-ness anchor: the last run, else the creation, else the
// definition's mtime (the first-fire anchor for a stateless hand-written
// definition — "never runs immediately because it was added").
func cwAnchor(d cwDef, st cwState) int64 {
	if st.LastRun > 0 {
		return st.LastRun
	}
	if st.Created > 0 {
		return st.Created
	}
	return d.MTime
}

// cwReadState reads <name>.json; a missing or corrupt file is a zero state
// (list/status render "never"), never an error — the engine must survive a
// hand-mangled state file.
func cwReadState(path string) cwState {
	b, err := os.ReadFile(path)
	if err != nil {
		return cwState{}
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return cwState{}
	}
	get := func(k string) int64 {
		switch v := raw[k].(type) {
		case float64:
			return int64(v)
		case string:
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
		return 0
	}
	getS := func(k string) string {
		if s, ok := raw[k].(string); ok {
			return s
		}
		return ""
	}
	return cwState{
		Created:     get("created"),
		LastRun:     get("last_run"),
		LastAttempt: get("last_attempt"),
		Session:     getS("session"),
		Error:       getS("error"),
	}
}

// cwWriteState writes the state atomically (tmp + rename): a crash mid-write
// must never leave a half-written state that reads as "never run".
func cwWriteState(path string, st cwState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// cwLog appends one line to the watcher's log (the rotation log's format,
// per-watcher file) and echoes it when echo is set (the interactive faces).
// Dry-run never reaches here — it decides and logs on stdout only.
func cwLog(c cfg, name, msg string, echo bool) {
	line := fmt.Sprintf("[%s] [%s] %s", time.Now().Format("2006-01-02 15:04:05"), name, msg)
	if err := os.MkdirAll(cwStateDir(c), 0o755); err == nil {
		if f, err := os.OpenFile(cwLogPath(c, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.WriteString(line + "\n")
			f.Close()
		}
	}
	if echo {
		fmt.Println(line)
	}
}

// ---------------------------------------------------------------------------
// formatting (list / status columns)
// ---------------------------------------------------------------------------

// cwFmtAgo renders a past epoch as "never" / "Nm ago" / "today HH:MM" /
// "Mon DD HH:MM" (year when it differs).
func cwFmtAgo(t, now int64) string {
	if t <= 0 {
		return "never"
	}
	d := now - t
	if d < 0 {
		d = 0
	}
	if d < 60 {
		return "just now"
	}
	if d < 3600 {
		return fmt.Sprintf("%dm ago", d/60)
	}
	tt, nn := time.Unix(t, 0), time.Unix(now, 0)
	if tt.Year() == nn.Year() && tt.YearDay() == nn.YearDay() {
		return "today " + tt.Format("15:04")
	}
	if tt.Year() == nn.Year() {
		return tt.Format("Jan 02 15:04")
	}
	return tt.Format("Jan 02 2006 15:04")
}

// cwFmtUntil renders a future epoch as "now" / "in Xm" / "in Xh" / dated.
func cwFmtUntil(t, now int64) string {
	if t <= now {
		return "now"
	}
	d := t - now
	if d < 3600 {
		return fmt.Sprintf("in %dm", d/60)
	}
	if d < 86400 {
		return fmt.Sprintf("in %dh", d/3600)
	}
	tt, nn := time.Unix(t, 0), time.Unix(now, 0)
	if tt.Year() == nn.Year() {
		return tt.Format("Jan 02 15:04")
	}
	return tt.Format("Jan 02 2006 15:04")
}

// ---------------------------------------------------------------------------
// runtime probes and guards
// ---------------------------------------------------------------------------

// cwTmux runs a tmux command; ok=false on any failure (no server, bad
// session, wall abandonment — LOCA-220) — callers treat that as "not
// there", never as an error. A failing child's PARTIAL stdout is kept,
// exactly as before (the wall path returns empty — the honest answer when
// the loop refused to wait).
func cwTmux(args ...string) (string, bool) {
	out, ok := boundedOutput(probeExecTimeout, "tmux", args...)
	return out, ok
}

func cwTmuxHas(sess string) bool {
	_, ok := cwTmux("has-session", "-t", sess)
	return ok
}

func cwTmuxCapture(sess string) (string, bool) { return cwTmux("capture-pane", "-p", "-t", sess) }

// cwReplReady mirrors repl_ready(): the interactive idle-input footer is on
// screen (same adapter regex as the rotation watcher — LOCA-65; an adapter
// with no ready-pattern is never ready).
func cwReplReady(d cwDef, sess string) bool {
	a := cwAgent(d)
	if a.ReadyRe == nil {
		return false
	}
	out, ok := cwTmuxCapture(sess)
	return ok && a.ReadyRe.MatchString(out)
}

// cwPaneState is the custom-watcher sibling of paneState (LOCA-221): ONE
// capture-pane, the adapter's (ready, busy) indicators — the submission
// window's in-window busy channel on the cw surface. A failed capture is
// (false, false): never ready, never busy.
func cwPaneState(d cwDef, sess string) (ready, busy bool) {
	a := cwAgent(d)
	out, ok := cwTmuxCapture(sess)
	if !ok {
		return false, false
	}
	return paneIndicators(a, out)
}

// cwLiveSessions lists the tmux sessions this watcher holds (the agcw-<name>-
// namespace). No tmux server → none, deterministically. The suffix after the
// prefix must be the spawn epoch (all digits): a longer watcher name sharing
// this prefix (nightly vs nightly-digest) must not count as this watcher's
// session — otherwise its live cap over-counts and skips spuriously.
func cwLiveSessions(c cfg, name string) []string {
	prefix := "agcw-" + name + "-"
	out, ok := cwTmux("list-sessions", "-F", "#{session_name}")
	if !ok {
		return nil
	}
	var live []string
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if !strings.HasPrefix(s, prefix) {
			continue
		}
		if _, err := strconv.ParseInt(s[len(prefix):], 10, 64); err == nil {
			live = append(live, s)
		}
	}
	return live
}

// cwEngineReachable is the engine gate (LOCA-83): reachability judged by the
// RESOLVED contract's FIELDS — the profile's HTTP probe path when it has one
// (2xx = reachable), else a TCP dial of the URL's host — the LOCA-74 engine
// contract reused as-is (engineReachable), never a hardcoded /metrics read
// and never a flavor-name string (the LOCA-67 capability rule). A dead engine
// means skip + retry pace, never a queued pile.
func cwEngineReachable(c cfg, ep engineProbe) bool {
	w := newWatcher(c)
	w.engine = ep
	return w.engineReachable()
}

// cwResolveEngine resolves the engine contract ONCE for a run — the LOCA-74
// contract (no surface recomputes resolution; the registry's ONE resolve
// call) extended to the custom-watchers engine by LOCA-83. A note (a refusal
// or a misconfiguration) goes to stderr once — the journal, the channel
// invalid definitions already use — and the run falls back to the compiled-in
// default and never dies (the observation-surface rule, LOCA-67/LOCA-73).
func cwResolveEngine(c cfg) engineProbe {
	ep, note := resolveEngineProbe(c.VLLMURL, agentsConfDir(), os.Getenv, defaultEndpointProbe)
	if note != "" {
		fmt.Fprintf(os.Stderr, "agenty watchers: %s\n", note)
	}
	if ep.instance == instanceHarness {
		// LOCA-108: the engine gate's non-application under harness is
		// logged, never silent — the journal's engine-note channel (the
		// refusal notes above ride it). cwDecide is the pure decision, so
		// the line lives here: once per run on every path (timer, run-now,
		// panel), and dry runs keep their untouched log/state promise.
		fmt.Fprintf(os.Stderr, "agenty watchers: instance harness — the engine-reachability gate does not apply (no engine to reach)\n")
	}
	return ep
}

// cwDecide runs the guard chain for one due watcher: engine probe → memory
// guard → live-session cap. Returns the action ("spawn") or the skip reason.
func cwDecide(c cfg, d cwDef, ep engineProbe) (string, string) {
	// LOCA-108: under harness the engine-reachability gate does NOT apply —
	// there is no engine to reach, and blocking on a probe that can never
	// succeed would be a fake gate. The non-application is journaled by
	// cwResolveEngine (once per run); this function stays the pure decision.
	if ep.instance != instanceHarness && !cwEngineReachable(c, ep) {
		return "skip", "engine unreachable"
	}
	if avail, ok := memAvailableKB(); ok && avail < c.MinFreeMemKB {
		return "skip", fmt.Sprintf("mem guard: MemAvailable %dKB < %dKB", avail, c.MinFreeMemKB)
	}
	if live := cwLiveSessions(c, d.Name); len(live) >= d.MaxLive {
		return "skip", fmt.Sprintf("live cap: %d live >= %d", len(live), d.MaxLive)
	}
	return "spawn", ""
}

// ---------------------------------------------------------------------------
// spawn — the rotation watcher's session path, custom namespace
// ---------------------------------------------------------------------------

// cwWorkflowPromptPrefix marks a PROMPT= value as a catalog reference
// (LOCA-152, PLAN-skills-catalog §3.4): PROMPT=workflow:<name> composes the
// named workflow through the catalog engine at spawn time, alongside today's
// PROMPT=<path>. cwValidateVals preserves the value verbatim (it is not a
// path); cwPromptBytes resolves it.
const cwWorkflowPromptPrefix = "workflow:"

// cwPromptBytes resolves a definition's prompt source to the bytes the spawn
// sends: a "workflow:<name>" reference composes through the catalog engine
// (fresh per spawn — a catalog edit takes effect on the next spawn, no
// restart), a path reads the file exactly as before. A failed or empty
// compose is an ERROR: the caller refuses the spawn (logged as "spawn
// FAILED", retried per RETRY_MIN) — an empty prompt never reaches a session.
//
// LOCA-215 (O2 of story LOCA-208, docs/PLAN-worker-workflow-relation.md)
// decided this surface STAYS a direct catalog reference, documented against
// the worker-type model rather than unified through it. The registry exists
// because the framework's built-in spawn kinds could not express "which
// workflow" in data — it was the workflowPromptPull/workflowPromptResume Go
// constants (retired by LOCA-214); a custom watcher's conf already carries
// its reference, so there is no hardcoded knowledge to migrate. Unifying
// would change observable behavior: a registry hop needs a type entry per
// watcher (a new conf surface) or synthesized entries (new behavior), and it
// would pull watchers into the declared-servers merge that walks the
// worker-type union (wrapper.go), re-composing prompts whose workflows
// declare servers. The two faces share the catalog engine — both compose
// through Compose; the registry governs FRAMEWORK-defined spawn kinds, the
// conf governs operator-defined ones. TestCWWorkflowPromptBytes pins the
// mechanism on a workflow-only catalog (no worker registry), so a silent
// registry hop would fail it.
func cwPromptBytes(d cwDef) ([]byte, error) {
	if name, ok := strings.CutPrefix(d.Prompt, cwWorkflowPromptPrefix); ok {
		text, err := skillsCatalogFromEnv().Compose(name)
		if err != nil {
			return nil, fmt.Errorf("prompt compose failed for workflow %q: %w", name, err)
		}
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("workflow %q composes to empty text", name)
		}
		return []byte(text), nil
	}
	b, err := os.ReadFile(d.Prompt)
	if err != nil {
		return nil, fmt.Errorf("prompt unreadable: %s", d.Prompt)
	}
	return b, nil
}

// cwSpawn launches the wrapper in the definition's DIR with the prompt, per
// the WATCH_NEW_SESSION_MODE semantics: headless (-p) passes the prompt as
// an argument; interactive gets the prompt typed into the REPL after the
// settle waits (cwInteractive mirrors the rotation spawnInteractive guards).
// The session is created with --new --session agcw-<name>-<epoch> so a live
// rotation session in the same DIR is never hijacked, and carries an
// .agenty-custom-<name> marker so the rotation scan never adopts it.
// Returns (session, errMsg); errMsg == "" on success.
func cwSpawn(c cfg, d cwDef, now int64) (string, string) {
	sess := cwSessionName(d.Name, now)
	if st, err := os.Stat(d.Dir); err != nil || !st.IsDir() {
		return "", fmt.Sprintf("DIR does not exist: %s", d.Dir)
	}
	// LOCA-152: the prompt source is a file path or a catalog reference
	// (PROMPT=workflow:<name>) — cwPromptBytes resolves both, and a failed
	// or empty compose is an error, so the spawn is refused (logged, retried
	// per RETRY_MIN) instead of sending an empty prompt.
	pb, err := cwPromptBytes(d)
	if err != nil {
		return "", err.Error()
	}
	args := []string{"--new", "--session", sess}
	mode := c.NewSessionMode
	withPrompt := false
	if mode != "" {
		args = append(args, mode)
		withPrompt = true
	}
	if withPrompt {
		rendered, renderWarn := toolsRenderPrompt(string(pb), agentMcpServersFile(currentAgent()), c.PromptDir)
		if renderWarn != "" {
			cwLog(c, d.Name, "prompt render: "+renderWarn, false)
		}
		args = append(args, strings.TrimRight(rendered, "\n"))
	}
	cmd := exec.Command(c.AgentyBin, args...)
	cmd.Dir = d.Dir
	cmd.Env = append(os.Environ(),
		"LC_WORKER=1",
		"AGENTY_MARKER="+cwMarkerName(d.Name),
	)
	if d.Model != "" {
		cmd.Env = append(cmd.Env, "AGENTY_MODEL="+d.Model)
	}
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	if err != nil {
		rc := 1
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		}
		return "", fmt.Sprintf("wrapper failed (rc=%d): %s", rc, headBytesTr(buf.String()))
	}
	// Interactive mode: the wrapper created the session and left it at the
	// REPL — type the prompt after the settle waits. Headless already carries
	// the prompt as an argument. (A session that is not live — a stubbed
	// wrapper in tests, a failed pane — skips the tail; the state still
	// records the spawn, as doSpawn does.)
	if mode == "" && cwTmuxHas(sess) {
		cwInteractive(c, d, sess, string(pb), now)
	}
	return sess, ""
}

// cwInteractive mirrors spawnInteractive's guards with custom logging:
// baseline the conversation dir, accept the folder-trust menu, wait for the
// MCP settle, wait for the REPL footer, then type + verify the flattened
// prompt with up to three attempts (the LOCA-11 busy-REPL duplicate-prompt
// guard included).
func cwInteractive(c cfg, d cwDef, sess, promptRaw string, startEpoch int64) {
	// LOCA-224: every probe below judges under the session's OWN adapter
	// (cwAgent — the marker pin the wrapper wrote during the spawn).
	baseline := cwConvFingerprint(d)
	time.Sleep(5 * time.Second)
	// LOCA-65: trust-prompt text is adapter data (see spawnInteractive); an
	// adapter declaring none has no trust menu to accept.
	trustAgent := cwAgent(d)
	if pane, ok := cwTmuxCapture(sess); ok && trustAgent.TrustPrompt != "" && strings.Contains(pane, trustAgent.TrustPrompt) {
		// LOCA-174: the menu's DEFAULT highlight is "No, exit" — a bare Enter
		// selects it and the agent dies before the REPL/MCP/conv-log exist
		// (pmaports streak=45, 2026-12-19..20). Navigate down to "Yes, I
		// trust this folder" first, then Enter.
		cwTmux("send-keys", "-t", sess, "Down")
		time.Sleep(300 * time.Millisecond)
		cwTmux("send-keys", "-t", sess, "Enter")
		cwLog(c, d.Name, "spawn folder-trust menu: selected 'Yes, I trust this folder' (LOCA-174: a bare Enter takes the highlighted 'No, exit')", false)
	}
	cwMcpSettle(d, startEpoch, func(m string) { cwLog(c, d.Name, "spawn "+m, false) })
	ready := false
	for k := 0; k < 60; k++ { // ~30 s bound
		if cwReplReady(d, sess) {
			ready = true
			break
		}
		if !cwTmuxHas(sess) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !ready {
		cwLog(c, d.Name, "spawn REPL not confirmed ready within ~30 s — typing anyway (verify+retry below is the safety net)", false)
	}
	// LOCA-224: rendered under the session's own adapter — the tools map
	// belongs to the agent the marker pins.
	rendered, _ := toolsRenderPrompt(promptRaw, agentMcpServersFile(cwAgent(d)), c.PromptDir)
	promptOne := strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(rendered)
	cwLog(c, d.Name, fmt.Sprintf("spawn prompt flattened to %d chars from %s", len(promptOne), d.Prompt), false)
	// LOCA-67 AC#3: the same honest skip line as spawnInteractive — a skipped
	// verify is LOGGED once per spawn, never silent (an adapter declaring no
	// conv-log-dir gives the verify loop no evidence to check). LOCA-221: the
	// window's second evidence channel for this shape is the pane's busy
	// signal, polled IN the window (subPoll) — same rule, same wording family
	// as the rotation surface.
	cwVerifyAgent := cwAgent(d)
	cwConvCapable := cwVerifyAgent.ConvLogDir != ""
	if !cwConvCapable {
		cwLog(c, d.Name, fmt.Sprintf("spawn submission verify skipped — agent %q declares no conversation-log dir; the typed prompt cannot be verified (busy-REPL guard stays the safety net)", cwVerifyAgent.Binary), false)
	}
	subOK, lastSendOK := false, true
	for attempt := 1; attempt <= 3; attempt++ {
		// LOCA-174: the agent may already be gone when the spawn starts (a
		// trust-menu "No, exit", a crash, an engine failure) — its exit marker
		// is on the pane, and typing into it means typing into the wrapper's
		// close-read prompt (whose Enter then closes the pane). Diagnose, kill
		// the dead pane (attach-if-alive would attach the next spawn to it),
		// and stop: no retry can help a dead agent.
		if pane, ok := cwTmuxCapture(sess); ok {
			if code := paneAgentExitedCode(pane); code != "" {
				cwLog(c, d.Name, fmt.Sprintf("spawn agent process exited (code %s) before the prompt was submitted — no REPL to type into; dead pane killed, no further submission attempts (LOCA-174)", code), false)
				cwTmux("kill-session", "-t", sess)
				return
			}
		}
		switch attempt {
		case 1:
			if n, okSend := cwSendChunked(sess, promptOne, c.SendChunk); !okSend {
				lastSendOK = false
				cwLog(c, d.Name, fmt.Sprintf("spawn attempt 1: chunked send incomplete (%d chunks) — will clear and retype, not re-Enter", n), false)
			}
		case 2:
			if !lastSendOK {
				cwTmux("send-keys", "-t", sess, "C-u")
				time.Sleep(300 * time.Millisecond)
				_, okSend := cwSendChunked(sess, promptOne, c.SendChunk)
				lastSendOK = okSend
			}
		default:
			cwTmux("send-keys", "-t", sess, "C-u")
			time.Sleep(300 * time.Millisecond)
			_, okSend := cwSendChunked(sess, promptOne, c.SendChunk)
			lastSendOK = okSend
		}
		for k := 0; k < 20; k++ { // ~10 s bound per attempt
			if cwReplReady(d, sess) || !cwTmuxHas(sess) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		cwTmux("send-keys", "-t", sess, "Enter")
		subBusyWindow := false
		for j := 0; j < 30; j++ { // ~15 s bound per attempt
			// LOCA-221: the in-window busy channel — for a capability-less
			// adapter the pane's busy signal is the only evidence a turn ever
			// ran (subPoll's rule); a conv-capable adapter makes zero extra
			// tmux calls, exactly as before.
			busy := false
			if !cwConvCapable {
				_, busy = cwPaneState(d, sess)
			}
			switch subPoll(cwConvPromptFresh(d, promptOne, baseline, c.VerifyFreshWindow), busy, cwConvCapable) {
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
			cwLog(c, d.Name, fmt.Sprintf("spawn attempt %d: prompt submitted (verified in the conversation)", attempt), false)
			return
		}
		if subBusyWindow {
			// LOCA-221: busy seen DURING the window — the turn is running, the
			// Enter was received; same LOCA-11 treatment, caught before the
			// window can expire.
			cwLog(c, d.Name, fmt.Sprintf("spawn attempt %d: REPL is BUSY during the verify window (turn running) — treating the prompt as submitted (duplicate-prompt guard, LOCA-11/221)", attempt), false)
			return
		}
		// LOCA-11 busy-REPL guard: the verify window expired but the REPL is
		// NOT at its idle footer — a turn is RUNNING, so the Enter was
		// received; C-u + re-type would queue a duplicate prompt.
		if !cwReplReady(d, sess) && cwTmuxHas(sess) {
			cwLog(c, d.Name, fmt.Sprintf("spawn attempt %d: submission check inconclusive but the REPL is BUSY — treating the prompt as submitted (duplicate-prompt guard, LOCA-11)", attempt), false)
			return
		}
	}
	if !cwConvCapable {
		// LOCA-67/221: the capability-blind honest failure — names the missing
		// channel and what was observed, never promises a guard that cannot
		// see this adapter (same wording family as spawnInteractive's).
		cwLog(c, d.Name, fmt.Sprintf("spawn: prompt not confirmed submitted after 3 attempts — agent %q declares no conversation-log dir and no busy signal was seen in any verify window; inspect the session manually", cwVerifyAgent.Binary), false)
	} else {
		cwLog(c, d.Name, "spawn: prompt submission not confirmed after 3 attempts — inspect the session", false)
	}
}

// cwSendChunked mirrors send_text_chunked(): word-aligned chunks under the
// tmux command cap, halving the window on rejection.
func cwSendChunked(sess, txt string, win int) (int, bool) {
	total := len(txt)
	if total == 0 {
		return 0, true
	}
	off, n := 0, 0
	for off < total {
		end := off + win
		if end > total {
			end = total
		}
		piece := txt[off:end]
		if off+win < total {
			if i := strings.LastIndexByte(piece, ' '); i >= 0 && piece[:i] != "" {
				piece = piece[:i]
			}
		}
		if len(piece) == 0 {
			piece = txt[off:end]
		}
		if len(piece) > lcSendChunkMax {
			piece = piece[:lcSendChunkMax]
		}
		if !tmuxSendLiteral(sess, piece) {
			if win > lcSendChunkMin {
				win /= 2
				if win < lcSendChunkMin {
					win = lcSendChunkMin
				}
				continue
			}
			return n, false
		}
		n++
		off += len(piece)
		if off < total {
			time.Sleep(30 * time.Millisecond)
		}
	}
	return n, off == total
}

// cwMcpSettle mirrors mcp_wait_settled()'s core: wait (≤ ~20 s) for THIS
// session's paca MCP log to say "Successfully connected" before typing the
// prompt. The session's start epoch is the spawn epoch (known exactly — the
// custom engine sets it), so a predecessor's log never matches.
func cwMcpSettle(d cwDef, startEpoch int64, logf func(string)) {
	esc := strings.ReplaceAll(d.Dir, "/", "-")
	// LOCA-65: cache location and settle marker are adapter data (see
	// mcpWaitSettled); an adapter declaring neither has nothing to wait for —
	// the one new log line here can only fire for that adapter.
	// LOCA-224: the session's own adapter (cwAgent) — the settle log lives
	// under the agent that is connecting.
	a := cwAgent(d)
	if a.McpCacheDir == "" || a.McpSettleMarker == "" {
		logf(fmt.Sprintf("MCP settle skipped — agent %q declares no MCP log cache; sending the prompt", a.Binary))
		return
	}
	dir := filepath.Join(agentMcpCacheDir(a, esc), "mcp-logs-paca")
	if isDirPath(dir) {
		for i := 0; i < 40; i++ { // ~20 s bound
			newest := newestJSONL(dir)
			if newest != "" {
				fe := pacaLogEpoch(newest)
				if fe >= startEpoch-3 && fileContains(filepath.Join(dir, newest), a.McpSettleMarker) {
					logf("MCP settle: paca connected — safe to type the prompt")
					return
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	logf("MCP settle TIMEOUT (~20 s) — sending the prompt anyway")
}

// cwConvDir / cwConvFingerprint mirror convDir / conv_dir_fingerprint() as
// package-level functions (the custom engine has no *watcher to hang them on).
// LOCA-65: the directory is the ADAPTER's (conv-log-dir template).
// LOCA-224: the adapter is the session's own (cwAgent) — a conversation log
// lives under the agent that wrote it.
func cwConvDir(d cwDef) string {
	return agentConvDir(cwAgent(d), strings.ReplaceAll(d.Dir, "/", "-"))
}

func cwConvFingerprint(def cwDef) string {
	d := cwConvDir(def)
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

// cwConvPromptFresh mirrors conv_prompt_fresh(): a user message carrying the
// prompt prefix in a conversation file that did not exist / did not change
// before typing (fresh vs the spawn baseline), with a fresh message
// timestamp. LOCA-230: the line matcher is format-aware (convUserEvidence) —
// pi's type:"message"+role:"user" lines count as submission evidence too.
func cwConvPromptFresh(def cwDef, prompt, base string, win int) bool {
	a := cwAgent(def)
	// LOCA-65/67: an adapter with no conv-log-dir has no evidence to check —
	// "not fresh", silently HERE (same reasoning as convPromptFresh: this runs
	// in a verify loop; a per-iteration line would be spam). The skip itself is
	// announced ONCE per spawn by cwInteractive's "submission verify skipped"
	// line (LOCA-67 AC#3).
	if a.ConvLogDir == "" {
		return false
	}
	d := cwConvDir(def)
	files, _ := filepath.Glob(filepath.Join(d, "*.jsonl"))
	type cfile struct {
		path string
		mt   int64
	}
	var cfs []cfile
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		cfs = append(cfs, cfile{f, st.ModTime().UnixNano()})
	}
	sort.SliceStable(cfs, func(i, j int) bool { return cfs[i].mt < cfs[j].mt })
	if len(cfs) == 0 {
		return false
	}
	baseSet := map[string]bool{}
	for _, tok := range strings.Fields(base) {
		baseSet[tok] = true
	}
	now := float64(time.Now().UnixNano()) / 1e9
	prefix := prompt
	if len(prefix) > 60 {
		prefix = prefix[:60]
	}
	for _, cf := range cfs {
		st, err := os.Stat(cf.path)
		if err != nil {
			continue
		}
		key := fmt.Sprintf("%d %s", st.Size(), filepath.Base(cf.path))
		fresh := !baseSet[key]
		if !fresh {
			fresh = float64(st.ModTime().UnixNano())/1e9 > now-float64(win)
		}
		if !fresh {
			continue
		}
		b, err := os.ReadFile(cf.path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			// LOCA-230: format-aware evidence — the same matcher as
			// convPromptFresh (claude-code's type:"user" AND pi's
			// type:"message"+role:"user" lines; see convUserEvidence).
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

// ---------------------------------------------------------------------------
// TIMEOUT_MIN enforcement — graceful-first kill (C-c, grace, hard kill)
// ---------------------------------------------------------------------------

const cwKillGrace = 30 * time.Second

// cwReapTimeout kills a watcher's sessions past their TIMEOUT_MIN wall-clock
// cap: C-c first, a grace window, then a hard kill. Runs from check-due
// (the per-minute timer), so a capped session never outlives its cap by more
// than one minute.
func cwReapTimeout(c cfg, d cwDef, now int64) {
	if d.TimeoutMin <= 0 {
		return
	}
	for _, sess := range cwLiveSessions(c, d.Name) {
		// the spawn epoch is embedded in the session name (agcw-<name>-<epoch>)
		epoch, err := strconv.ParseInt(sess[strings.LastIndex(sess, "-")+1:], 10, 64)
		if err != nil {
			continue
		}
		if now-epoch < int64(d.TimeoutMin)*60 {
			continue
		}
		cwLog(c, d.Name, fmt.Sprintf("reap %s: wall-clock cap %dm exceeded — graceful C-c", sess, d.TimeoutMin), false)
		cwTmux("send-keys", "-t", sess, "C-c")
		deadline := time.Now().Add(cwKillGrace)
		for time.Now().Before(deadline) {
			if !cwTmuxHas(sess) {
				cwLog(c, d.Name, fmt.Sprintf("reap %s: exited after C-c", sess), false)
				break
			}
			time.Sleep(2 * time.Second)
		}
		if cwTmuxHas(sess) {
			cwLog(c, d.Name, fmt.Sprintf("reap %s: still alive after grace — hard kill", sess), false)
			cwTmux("kill-session", "-t", sess)
		}
	}
}

// ---------------------------------------------------------------------------
// the flock per run
// ---------------------------------------------------------------------------

// cwLock takes the exclusive, non-blocking flock on <name>.lock (the
// watcher daemon's precedent): a second run of the same watcher while one is
// in flight skips, never queues. Returns the held lock or nil.
func cwLock(c cfg, name string) *os.File {
	if err := os.MkdirAll(cwStateDir(c), 0o755); err != nil {
		return nil
	}
	f, err := os.OpenFile(cwLockPath(c, name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil
	}
	return f
}

// ---------------------------------------------------------------------------
// CLI faces
// ---------------------------------------------------------------------------

func watchersMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go); the systemd
	// timer run (`watchers check-due`) is not a terminal and gains no byte.
	printBannerOnce()
	initDaemonEnv()
	c := loadCfg()
	if len(args) == 0 {
		cwUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "check-due":
		os.Exit(cwCheckDue(c))
	case "list":
		os.Exit(cwList(c))
	case "status":
		os.Exit(cwStatus(c, args[1:]))
	case "run":
		os.Exit(cwRun(c, args[1:]))
	case "add":
		os.Exit(cwAdd(c, args[1:]))
	case "edit":
		os.Exit(cwEdit(c, args[1:]))
	case "remove":
		os.Exit(cwRemove(c, args[1:]))
	default:
		fmt.Fprintf(os.Stderr, "agenty watchers: unknown subcommand %q\n", args[0])
		cwUsage()
		os.Exit(1)
	}
}

func cwUsage() {
	fmt.Fprint(os.Stderr, `usage: agenty watchers <subcommand>

  check-due              run the due watchers (the timer entry; guards intact)
  list                   name, schedule, enabled, last run, next due, live
  status [name]          state, live panes, log tail (read-only)
  run <name> [--dry-run] run one now — schedule bypassed, guards intact
                         (--dry-run decides and logs, writes nothing)

Authoring (writes ~/.config/agenty/watchers.d/, refuses on any bad input):
  add <name> --dir <dir> --schedule <spec>
                       [--prompt-file <f> | --prompt - (stdin) | $EDITOR]
  edit <name>          [--set KEY=VALUE ...] [--prompt-file <f> | --prompt - | $EDITOR]
                       (keys: ENABLED SCHEDULE PROMPT DIR MODEL
                            TIMEOUT_MIN MAX_LIVE RETRY_MIN)
  remove <name>        delete the definition; state kept for audit

Definitions: ~/.config/agenty/watchers.d/<name>.conf + <name>.prompt.md
State/logs/locks: ~/.local/state/agenty/watchers/
`)
}

// cwCheckDue is the timer-driven entry: for every enabled definition,
// compute due-ness from its state, then for each due one: retry pace →
// engine probe → memory guard → live-session cap → spawn. Skips are logged
// with the reason and the retry pace (RETRY_MIN); a paced watcher stays
// silent (the pace is the point — never spin). Invalid definitions are
// reported on stderr (the journal) and never written. Always exits 0 — the
// timer must not fail on a skip.
func cwCheckDue(c cfg) int {
	now := nowEpoch()
	defs := cwLoadDefs(cwWatchersDir(c))
	// LOCA-83: the engine contract resolves ONCE per run, lazily — the
	// every-minute timer must not touch the registry when nothing is due,
	// and a resolve that did happen is never recomputed for the next due
	// watcher (the LOCA-72 contract).
	resolveEngine := sync.OnceValue(func() engineProbe { return cwResolveEngine(c) })
	for _, d := range defs {
		if d.Invalid != "" {
			fmt.Fprintf(os.Stderr, "agenty watchers: %s: %s\n", d.Name, d.Invalid)
			continue
		}
		if !d.Enabled {
			continue
		}
		cwReapTimeout(c, d, now)
		st := cwReadState(cwStatePath(c, d.Name))
		sched, _ := cwParseSchedule(d.Schedule)
		anchor := cwAnchor(d, st)
		if !cwDueNow(sched, anchor, now) {
			continue
		}
		// retry pace: a skipped run is not re-attempted until RETRY_MIN has
		// passed — silent while paced (the first skip already said why).
		if st.LastAttempt > 0 && now < st.LastAttempt+int64(d.RetryMin)*60 {
			continue
		}
		lock := cwLock(c, d.Name)
		if lock == nil {
			continue // a run of this watcher is already in flight
		}
		action, reason := cwDecide(c, d, resolveEngine())
		if action == "skip" {
			cwLog(c, d.Name, fmt.Sprintf("skip (%s) — retry in %dm", reason, d.RetryMin), false)
			st.LastAttempt = now
			if st.Created == 0 {
				st.Created = cwCreatedFallback(d, now)
			}
			st.Error = reason
			cwWriteState(cwStatePath(c, d.Name), st)
			lock.Close()
			continue
		}
		// spawn
		sess, errMsg := cwSpawn(c, d, now)
		if errMsg != "" {
			cwLog(c, d.Name, fmt.Sprintf("spawn FAILED (%s) — retry in %dm", errMsg, d.RetryMin), false)
			// LOCA-124: watcher.error — a spawn the engine could not start.
			// Gated on notify.conf (source maintenance); the error is dropped.
			_ = notifyEmit(c, notifyEvent{
				Kind: "watcher.error", Project: filepath.Base(d.Dir), Source: "maintenance",
				Title:  fmt.Sprintf("custom watcher %s could not spawn", d.Name),
				Detail: fmt.Sprintf("%s — retry in %dm", errMsg, d.RetryMin),
			}, false)
			st.LastAttempt = now
			if st.Created == 0 {
				st.Created = cwCreatedFallback(d, now)
			}
			st.Error = errMsg
			cwWriteState(cwStatePath(c, d.Name), st)
			lock.Close()
			continue
		}
		cwLog(c, d.Name, fmt.Sprintf("spawn rc=0 session=%s dir=%s prompt=%s", sess, d.Dir, filepath.Base(d.Prompt)), false)
		st.LastRun = now
		st.Session = sess
		st.Error = ""
		if st.Created == 0 {
			st.Created = cwCreatedFallback(d, now)
		}
		cwWriteState(cwStatePath(c, d.Name), st)
		lock.Close()
	}
	return 0
}

// cwCreatedFallback is the created stamp for a first state write: the
// definition's mtime (the first-fire anchor), falling back to now.
func cwCreatedFallback(d cwDef, now int64) int64 {
	if d.MTime > 0 {
		return d.MTime
	}
	return now
}

// cwList renders the read face: name, schedule, enabled, last run, next
// due, live sessions. Invalid definitions show their refusal reason.
func cwList(c cfg) int {
	now := nowEpoch()
	defs := cwLoadDefs(cwWatchersDir(c))
	if len(defs) == 0 {
		fmt.Println("no custom watchers defined (~/.config/agenty/watchers.d/)")
		return 0
	}
	fmt.Printf("%-16s %-18s %-3s %-14s %-14s %-5s %s\n",
		"NAME", "SCHEDULE", "EN", "LAST RUN", "NEXT DUE", "LIVE", "STATUS")
	enabled := 0
	for _, d := range defs {
		if d.Invalid != "" {
			// LOCA-101: the INVALID verdict is exposure — red. It rides the
			// LAST (unpadded) column, so the table's alignment is untouched.
			fmt.Printf("%-16s %-18s %-3s %-14s %-14s %-5s %s\n",
				d.Name, "—", "—", "—", "—", "—", red("INVALID: "+d.Invalid))
			continue
		}
		st := cwReadState(cwStatePath(c, d.Name))
		sched, _ := cwParseSchedule(d.Schedule)
		anchor := cwAnchor(d, st)
		live := len(cwLiveSessions(c, d.Name))
		en := "no"
		if d.Enabled {
			en = "yes"
			enabled++
		}
		next := "—"
		if d.Enabled {
			next = cwFmtUntil(cwNextAfter(sched, anchor), now)
		}
		fmt.Printf("%-16s %-18s %-3s %-14s %-14s %-5d %s\n",
			d.Name, d.Schedule, en, cwFmtAgo(st.LastRun, now), next, live, "ok")
	}
	fmt.Printf("\n%d defined, %d enabled\n", len(defs), enabled)
	return 0
}

// cwStatus is the read-only detail face: state file, live pane ids, log
// tail. No name → one block per watcher; a name → that watcher only.
func cwStatus(c cfg, args []string) int {
	now := nowEpoch()
	defs := cwLoadDefs(cwWatchersDir(c))
	if len(args) > 0 {
		name := args[0]
		var found *cwDef
		for i := range defs {
			if defs[i].Name == name {
				found = &defs[i]
				break
			}
		}
		if found == nil {
			fmt.Fprintf(os.Stderr, "agenty watchers: unknown watcher %q\n", name)
			return 1
		}
		cwStatusOne(c, *found, now)
		return 0
	}
	if len(defs) == 0 {
		fmt.Println("no custom watchers defined")
		return 0
	}
	for _, d := range defs {
		cwStatusOne(c, d, now)
	}
	return 0
}

func cwStatusOne(c cfg, d cwDef, now int64) {
	st := cwReadState(cwStatePath(c, d.Name))
	fmt.Printf("watcher %s\n", d.Name)
	if d.Invalid != "" {
		fmt.Printf("  status:   %s\n", red(fmt.Sprintf("INVALID — %s", d.Invalid)))
		return
	}
	fmt.Printf("  schedule: %s\n  enabled:  %v\n", d.Schedule, d.Enabled)
	fmt.Printf("  dir:      %s\n  prompt:   %s\n", d.Dir, d.Prompt)
	fmt.Printf("  created:  %s\n  last run: %s\n  last attempt: %s\n",
		cwFmtAgo(st.Created, now), cwFmtAgo(st.LastRun, now), cwFmtAgo(st.LastAttempt, now))
	if st.Session != "" {
		fmt.Printf("  session:  %s\n", st.Session)
	}
	if st.Error != "" {
		fmt.Printf("  error:    %s\n", red(st.Error))
	}
	live := cwLiveSessions(c, d.Name)
	if len(live) == 0 {
		fmt.Printf("  live:     none\n")
	}
	for _, sess := range live {
		panes, _ := cwTmux("list-panes", "-t", sess, "-F", "#{pane_pid}")
		fmt.Printf("  live:     %s (pane pids: %s)\n", sess, strings.ReplaceAll(strings.TrimSpace(panes), "\n", " "))
	}
	// log tail pointer
	if b, err := os.ReadFile(cwLogPath(c, d.Name)); err == nil {
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		tail := lines
		if len(tail) > 10 {
			tail = tail[len(tail)-10:]
		}
		fmt.Printf("  log:      %s (last %d lines)\n", cwLogPath(c, d.Name), len(tail))
		for _, l := range tail {
			fmt.Printf("            %s\n", l)
		}
	} else {
		fmt.Printf("  log:      %s (none yet)\n", cwLogPath(c, d.Name))
	}
}

// cwRun runs one watcher now: the schedule is bypassed, the guards are not.
// --dry-run decides and logs on stdout, writing nothing. A real run logs to
// the watcher's log and records the state. Unknown / invalid / disabled
// definitions are refused before anything is written.
func cwRun(c cfg, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "agenty watchers run: a watcher name is required")
		return 1
	}
	name := args[0]
	dry := 0
	for _, a := range args[1:] {
		if a == "--dry-run" {
			dry = 1
			continue
		}
		fmt.Fprintf(os.Stderr, "agenty watchers run: unknown flag %q\n", a)
		return 1
	}
	defs := cwLoadDefs(cwWatchersDir(c))
	var d *cwDef
	for i := range defs {
		if defs[i].Name == name {
			d = &defs[i]
			break
		}
	}
	if d == nil {
		fmt.Fprintf(os.Stderr, "agenty watchers: unknown watcher %q\n", name)
		return 1
	}
	if d.Invalid != "" {
		fmt.Fprintf(os.Stderr, "agenty watchers: %s refused — %s\n", name, d.Invalid)
		return 1
	}
	if !d.Enabled {
		fmt.Fprintf(os.Stderr, "agenty watchers: %s is disabled (ENABLED=0) — enable it to run it\n", name)
		return 1
	}
	now := nowEpoch()
	logf := func(m string) {
		if dry == 1 {
			fmt.Println(m)
			return
		}
		cwLog(c, name, m, true)
	}
	action, reason := cwDecide(c, *d, cwResolveEngine(c))
	if action == "skip" {
		logf(fmt.Sprintf("skip (%s) — retry in %dm", reason, d.RetryMin))
		if dry == 1 {
			return 0 // the decision is the output; nothing is written
		}
		st := cwReadState(cwStatePath(c, name))
		st.LastAttempt = now
		if st.Created == 0 {
			st.Created = cwCreatedFallback(*d, now)
		}
		st.Error = reason
		cwWriteState(cwStatePath(c, name), st)
		return 1 // the run did not happen
	}
	if dry == 1 {
		// The decision is the output: report what WOULD happen, spawn
		// nothing, write nothing (state, log, lock all untouched).
		logf(fmt.Sprintf("would spawn (guards pass) — dry-run, not started"))
		return 0
	}
	sess, errMsg := cwSpawn(c, *d, now)
	if errMsg != "" {
		logf(fmt.Sprintf("spawn FAILED (%s) — retry in %dm", errMsg, d.RetryMin))
		// LOCA-124: watcher.error — same rule as the check-due path (dry runs
		// return above, so this is the live branch); error dropped.
		_ = notifyEmit(c, notifyEvent{
			Kind: "watcher.error", Project: filepath.Base(d.Dir), Source: "maintenance",
			Title:  fmt.Sprintf("custom watcher %s could not spawn", name),
			Detail: fmt.Sprintf("%s — retry in %dm", errMsg, d.RetryMin),
		}, false)
		st := cwReadState(cwStatePath(c, name))
		st.LastAttempt = now
		if st.Created == 0 {
			st.Created = cwCreatedFallback(*d, now)
		}
		st.Error = errMsg
		cwWriteState(cwStatePath(c, name), st)
		return 1
	}
	logf(fmt.Sprintf("spawn rc=0 session=%s dir=%s prompt=%s", sess, d.Dir, filepath.Base(d.Prompt)))
	if dry == 1 {
		return 0
	}
	st := cwReadState(cwStatePath(c, name))
	st.LastRun = now
	st.Session = sess
	st.Error = ""
	if st.Created == 0 {
		st.Created = cwCreatedFallback(*d, now)
	}
	cwWriteState(cwStatePath(c, name), st)
	return 0
}
