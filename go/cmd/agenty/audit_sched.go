package main

// The audit scheduler (LOCA-250, docs/PLAN-self-monitoring.md §2.4): the
// daily job that runs the scan engine on its own. `agenty-audit.timer`
// fires `agenty audit scan --timer` (systemd/agenty-audit.service) and this
// file is everything around the pass itself:
//
//   - the conf — ~/.config/agenty/audit.conf, seeded once by install.sh and
//     NEVER overwritten; the AUDIT_* knobs are the maintenance watcher's
//     MAINT_* shape renamed (the task's pin: "the same idle-sample/retry-
//     window knobs named AUDIT_*").
//   - the busy-deferral idle gate — a Go mirror of maintenance.sh's box_idle:
//     the same three conditions (sustained-idle signal, no pending spawn
//     backoff, live engine probe), the same fail-safe cardinal rule
//     ("unknown ≠ idle"), the same honest skips (LOCA-85 metrics-less
//     flavors, LOCA-115 harness instance).
//   - the bounded retry window — 30-minute retries inside an 8-hour window,
//     both tunable; a window exhausted by a busy box SKIPS the cycle
//     honestly (exit 0, the reason recorded) instead of hammering — the
//     maintenance watcher's skip semantics (its exit 0 on a skipped cycle),
//     because the next fire retries either way.
//   - the pass lock — audit/.pass.lock serialises the timer pass and a
//     manual `agenty audit scan` (LOCA-141's discipline, the maintenance
//     watcher's lock). WHERE THE SURFACE DIFFERS, SO DOES THE SEMANTICS:
//     the maintenance watcher BLOCKS on its lock (a second pass waits); the
//     audit's manual pass REFUSES instead — a terminal that hangs for the
//     length of a pass is not honest, and the refusal names what holds the
//     lock. The TIMER pass folds lock contention into its retry loop (a
//     held lock is a not-ready reason like any other, and the window bounds
//     it). Two passes never overlap under either shape.
//   - the scheduler state — audit/scheduler.json: the last pass (kind
//     timer|manual, outcome ran|deferred|skipped|failed, when, why, its
//     scan id). `agenty audit --status` reads it; a skipped cycle leaves NO
//     scan record (a scan record is one RUN's record — the deferral lives in
//     the scheduler state and the journal line).
//
// --status stays read-only and subprocess-free: every line it renders comes
// from files (conf, the installed unit, the wants symlink, scheduler.json),
// so it renders identically inside a throwaway HOME — the test suite's
// contract — and on the live machine. The exact next-fire timestamp lives in
// systemd and the render says so.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---------------------------------------------------------------------------
// the conf — AUDIT_* knobs, the MAINT_* shape renamed
// ---------------------------------------------------------------------------

// auditSchedulerConf is the scheduler's tunable set. Values come from the
// live ~/.config/agenty/audit.conf (seeded once, never overwritten); a
// missing file or a missing/empty key falls back to the shipped default —
// the maintenance conf's "remove the key or leave it empty" rule.
type auditSchedulerConf struct {
	Path           string
	OnCalendar     string
	IdleSamples    int
	RetryMin       int
	RetryWindowMin int
	Seeded         bool // the live file exists — a missing conf is --status's "run ./install.sh" note
}

const (
	// auditDefaultOnCalendar is the shipped cadence: daily at 04:00 (the
	// task's pin; the maintenance watcher ships hourly — the audit is a
	// daily job by design, plan §2.4).
	auditDefaultOnCalendar = "*-*-* 04:00:00"
	// auditDefaultIdleSamples is the sustained zero-load engine-sample
	// threshold (the MAINT_IDLE_SAMPLES twin).
	auditDefaultIdleSamples = 10
	// auditDefaultRetryMin is the minutes-between-retries while busy.
	auditDefaultRetryMin = 30
	// auditDefaultRetryWindowMin is the bounded retry window (8h); 0 =
	// skip immediately.
	auditDefaultRetryWindowMin = 480
)

// auditRetryFloor bounds the retry sleep when AUDIT_RETRY_MIN is 0: an
// immediate retry must never hot-spin against a busy box's gate (the bash
// oracle sleeps 0; a systemd service that runs for hours must not).
const auditRetryFloor = 100 * time.Millisecond

// auditSchedulerConfPath resolves the live conf: the AGENTY_AUDIT_CONF
// override first (tests, dev layouts), then the config dir.
func auditSchedulerConfPath() string {
	if p := os.Getenv("AGENTY_AUDIT_CONF"); p != "" {
		return p
	}
	return filepath.Join(agentsConfDir(), "audit.conf")
}

// auditLoadSchedulerConf parses the live conf: `KEY=value` / `KEY="value"`
// lines, comments and blanks ignored, unknown keys ignored (the conf is
// operator territory — only the AUDIT_* knobs are read). A non-numeric or
// negative value reads as "key absent" and keeps the default.
func auditLoadSchedulerConf() auditSchedulerConf {
	sc := auditSchedulerConf{
		Path:           auditSchedulerConfPath(),
		OnCalendar:     auditDefaultOnCalendar,
		IdleSamples:    auditDefaultIdleSamples,
		RetryMin:       auditDefaultRetryMin,
		RetryWindowMin: auditDefaultRetryWindowMin,
	}
	raw, err := os.ReadFile(sc.Path)
	if err != nil {
		return sc // missing or unreadable — the shipped defaults stand
	}
	sc.Seeded = true
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		// Inline comments — the maintenance.conf style ("KEY=value  # why"):
		// a QUOTED value keeps everything up to its closing quote (a # inside
		// one is the value's), an unquoted value loses everything after " #".
		// Bash sources the same file the same way when install.sh renders the
		// timer cadence, so both faces read the conf identically.
		if q := v; strings.HasPrefix(q, `"`) || strings.HasPrefix(q, `'`) {
			if end := strings.IndexByte(q[1:], q[0]); end >= 0 {
				v = q[1 : 1+end]
			} else {
				v = strings.Trim(q, `"'`)
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		switch k {
		case "AUDIT_ON_CALENDAR":
			if v != "" {
				sc.OnCalendar = v
			}
		case "AUDIT_IDLE_SAMPLES":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.IdleSamples = n
			}
		case "AUDIT_RETRY_MIN":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.RetryMin = n
			}
		case "AUDIT_RETRY_WINDOW_MIN":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				sc.RetryWindowMin = n
			}
		}
	}
	return sc
}

// ---------------------------------------------------------------------------
// the pass lock — one file serialises every pass
// ---------------------------------------------------------------------------

// auditTryPassLock acquires the pass lock NON-BLOCKING: the returned
// release function closes the lock file, and the kernel drops the lock if
// the process dies anyway — a killed pass never wedges the store. The error
// is the refusal reason both callers render verbatim (the manual path's
// honest fail, the timer path's not-ready reason).
func auditTryPassLock(c cfg) (func(), error) {
	if err := os.MkdirAll(auditDir(c), 0o755); err != nil {
		return nil, fmt.Errorf("audit: cannot create the store dir: %v", err)
	}
	lockPath := filepath.Join(auditDir(c), ".pass.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("audit: cannot open the pass lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another audit pass holds the pass lock (%s) — two passes never overlap; try again shortly", lockPath)
	}
	return func() { f.Close() }, nil
}

// ---------------------------------------------------------------------------
// the idle gate — the Go mirror of maintenance.sh's box_idle
// ---------------------------------------------------------------------------

// auditReadIdleRun reads the rotation watcher's sustained-idle counter
// (global.json idle_run). Missing, unreadable or malformed reads as 0 —
// the same `jq -r '.idle_run // 0'` semantics the bash gate uses.
func auditReadIdleRun(watchStateDir string) int {
	raw, err := os.ReadFile(filepath.Join(watchStateDir, "global.json"))
	if err != nil {
		return 0
	}
	var g map[string]any
	if err := json.Unmarshal(raw, &g); err != nil {
		return 0
	}
	switch v := g["idle_run"].(type) {
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return 0
}

// auditJSONInt reads one numeric state field that the daemon may have written
// as a number or as a string (stSet marshals strings — decide.go writes
// backoff_until with strconv.FormatInt): the bash gate's jq+arithmetic
// tolerance, in Go.
func auditJSONInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case string:
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return i
		}
	}
	return 0
}

// auditSpawnPending is the gate's second condition: a project state file
// with a FUTURE backoff_until that is not a tagged WAITING state closes the
// gate (LOCA-116 — "noop" and "board-empty" are waits, not product work;
// an untagged or unknown-kind future backoff still closes it, fail-safe —
// unknown ≠ idle, the gate's cardinal rule). Returns the reason and whether
// a spawn is pending. A missing or unparseable state file is no evidence —
// the bash gate's jq-failure reads as 0.
func auditSpawnPending(watchStateDir string) (string, bool) {
	ents, err := os.ReadDir(watchStateDir)
	if err != nil {
		return "", false // no state dir = no watcher state = nothing pending
	}
	now := time.Now().Unix()
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") ||
			strings.HasPrefix(name, ".") || name == "global.json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(watchStateDir, name))
		if err != nil {
			continue
		}
		var st map[string]any
		if err := json.Unmarshal(raw, &st); err != nil {
			continue
		}
		if bo := auditJSONInt(st["backoff_until"]); bo <= now {
			continue
		}
		kind, _ := st["backoff_kind"].(string)
		switch kind {
		case "noop", "board-empty":
			continue // a WAITING state — idle, not product work (LOCA-116)
		}
		if kind == "" {
			return fmt.Sprintf("project state %s has an untagged future backoff_until (legacy state — origin unknown; fail-safe: treated as spawn pending)", name), true
		}
		return fmt.Sprintf("project state %s has a future backoff_until of unknown kind %q (origin unknown; fail-safe: treated as spawn pending)", name, kind), true
	}
	return "", false
}

// auditEngineLoad is the live engine probe: one GET of the engine's metrics
// surface, the same vllm-shaped read the watcher's idle_run counter uses
// (decide.go updateIdleRun). The URL and the path come from the resolved
// engine contract — never a hardcoded vLLM read (LOCA-74).
func auditEngineLoad(eng engineProbe) (running, waiting int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", eng.url+eng.metrics, nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, 0, err
	}
	if resp.StatusCode >= 400 {
		return 0, 0, fmt.Errorf("http %d", resp.StatusCode)
	}
	m := string(body)
	return metricSum("num_requests_running", m), metricSum("num_requests_waiting", m), nil
}

// auditBoxIdle is the busy-deferral question in one place — the Go mirror
// of maintenance.sh's box_idle: the same three conditions, in the same
// order, with the same honest skips. Returns (idle, reason); the reason is
// "" exactly when idle. ONE resolve per call, never re-derived mid-pass
// (the LOCA-83 precedent).
func auditBoxIdle(c cfg, sc auditSchedulerConf) (bool, string) {
	eng, _ := resolveEngineProbe(c.VLLMURL, agentsConfDir(), os.Getenv, defaultEndpointProbe)
	// The harness instance has NO engine at all (LOCA-108/LOCA-115): the
	// engine evidence abstains the honest way and the gate rests on the
	// spawn-backoff condition alone — a dead catalog endpoint must never
	// fail-safe this gate into permanent starvation.
	if eng.instance == instanceHarness {
		if r, pending := auditSpawnPending(c.WatchStateDir); pending {
			return false, r
		}
		return true, ""
	}
	// Condition 1 — the rotation watcher's sustained-idle signal, ONLY when
	// the engine has a metrics surface: a metrics-less flavor can never
	// accumulate idle_run (LOCA-74/LOCA-85 — the vacuous signal must not
	// close the gate).
	if eng.metrics != "" {
		idleRun := auditReadIdleRun(c.WatchStateDir)
		if idleRun < sc.IdleSamples {
			return false, fmt.Sprintf("idle_run=%d below the %d-sample threshold", idleRun, sc.IdleSamples)
		}
	}
	// Condition 2 — no project state shows a future backoff_until that is
	// not a tagged waiting state (LOCA-116).
	if r, pending := auditSpawnPending(c.WatchStateDir); pending {
		return false, r
	}
	// Condition 3 — the live engine probe. A flavor that DECLARES no metrics
	// surface is an honest skip, never a fail-safe BUSY (LOCA-85: the
	// absence is structural, not an outage).
	if eng.metrics == "" {
		return true, ""
	}
	running, waiting, err := auditEngineLoad(eng)
	if err != nil {
		// An UNREACHABLE engine reads as BUSY (fail-safe): the gate exists
		// to protect product work, and "unknown" must never mean "idle".
		return false, "engine probe unreachable (fail-safe: treated as busy)"
	}
	if running+waiting > 0 {
		return false, fmt.Sprintf("live engine probe shows %d running + %d waiting requests", running, waiting)
	}
	return true, ""
}

// auditPassReady is the scheduler's one "may the pass start" question: the
// idle gate first — the retry-window sleeps must never hold the lock (the
// LOCA-141 ordering) — then the pass lock non-blocking. A held lock is a
// not-ready reason like any other; the retry window bounds it.
func auditPassReady(c cfg, sc auditSchedulerConf) (func(), string) {
	if idle, reason := auditBoxIdle(c, sc); !idle {
		return nil, reason
	}
	hold, err := auditTryPassLock(c)
	if err != nil {
		return nil, err.Error()
	}
	return hold, ""
}

// ---------------------------------------------------------------------------
// the bounded retry window
// ---------------------------------------------------------------------------

// auditWaitDeps is the injectable seam for hermetic unit tests (a fake
// sleep, a fake clock, a scripted gate); production passes the real ones.
type auditWaitDeps struct {
	check   func() (func(), string) // hold != nil with an empty reason = ready; else nil + the reason
	sleep   func(time.Duration)
	now     func() time.Time
	onDefer func(reason string, next time.Time) // one record per deferral — the journal line and the state write
}

// auditWaitForIdle gates the pass: retry inside the bounded window, then
// give up honestly. Mirrors maintenance.sh's idle-retry loop: window <= 0
// OR the deadline reached → not ready (the caller records the skip; the
// next fire retries). Returns the pass-lock hold (non-nil only with an
// empty reason) and the final reason.
func auditWaitForIdle(d auditWaitDeps, retryMin, windowMin int, start time.Time) (func(), string) {
	deadline := start.Add(time.Duration(windowMin) * time.Minute)
	reason := ""
	for {
		if hold, r := d.check(); r == "" {
			return hold, ""
		} else {
			reason = r
		}
		if windowMin <= 0 || !d.now().Before(deadline) {
			return nil, reason
		}
		next := d.now().Add(time.Duration(retryMin) * time.Minute)
		if d.onDefer != nil {
			d.onDefer(reason, next)
		}
		wait := time.Duration(retryMin) * time.Minute
		if wait <= 0 {
			wait = auditRetryFloor
		}
		d.sleep(wait)
	}
}

// ---------------------------------------------------------------------------
// the scheduled pass — what agenty-audit.service runs
// ---------------------------------------------------------------------------

// auditScanScheduled is the timer pass (`agenty audit scan --timer`): the
// idle gate with its bounded retry window, then the pass itself under the
// pass lock, then the scheduler state. A skipped cycle EXITS 0 — the same
// honest skip the maintenance watcher's skipped cycle makes (the reason is
// recorded; the next fire retries).
func auditScanScheduled(c cfg, scanStart time.Time, jsonOut bool) {
	sc := auditLoadSchedulerConf()
	hold, reason := auditWaitForIdle(auditWaitDeps{
		check: func() (func(), string) { return auditPassReady(c, sc) },
		sleep: time.Sleep,
		now:   time.Now,
		onDefer: func(reason string, next time.Time) {
			auditSaveSchedState(c, auditSchedPass{
				Kind: "timer", Outcome: "deferred",
				At:     time.Now().UTC().Format(time.RFC3339),
				Reason: reason,
			})
			fmt.Fprintf(os.Stderr, "audit scan --timer: box not ready (%s) — retrying at %s\n",
				reason, next.Format(time.RFC3339))
		},
	}, sc.RetryMin, sc.RetryWindowMin, scanStart)
	if hold == nil {
		auditSaveSchedState(c, auditSchedPass{
			Kind: "timer", Outcome: "skipped",
			At:     time.Now().UTC().Format(time.RFC3339),
			Reason: reason + " — retry window exhausted",
		})
		fmt.Printf("audit scan --timer: cycle skipped — %s (retry window exhausted)\n", reason)
		fmt.Printf("recorded in %s; the next scheduled fire retries.\n", auditSchedStatePath(c))
		os.Exit(0)
	}
	rec, code := auditRunPass(c, scanStart, jsonOut)
	hold()
	auditSaveSchedState(c, auditSchedPass{
		Kind: "timer", Outcome: auditOutcomeForCode(code),
		At:     time.Now().UTC().Format(time.RFC3339),
		Reason: rec.AgentRun.Reason,
		ScanID: rec.ScanID,
	})
	os.Exit(code)
}

// ---------------------------------------------------------------------------
// the scheduler state — audit/scheduler.json
// ---------------------------------------------------------------------------

// auditSchedPass is one recorded pass outcome: what ran (timer|manual), how
// it ended (ran|deferred|skipped|failed), when, why, and the scan record's
// id when a pass ran.
type auditSchedPass struct {
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	At      string `json:"at"`
	Reason  string `json:"reason,omitempty"`
	ScanID  string `json:"scan_id,omitempty"`
}

// auditSchedulerState is the whole state file — the last pass is the
// record; the deferral history lives in the journal, not here.
type auditSchedulerState struct {
	UpdatedAt string         `json:"updated_at"`
	Last      auditSchedPass `json:"last"`
}

func auditSchedStatePath(c cfg) string { return filepath.Join(auditDir(c), "scheduler.json") }

// auditLoadSchedState reads the state; a missing or corrupt file is "no
// pass recorded yet", never a death — --status renders the honest line.
func auditLoadSchedState(c cfg) auditSchedulerState {
	raw, err := os.ReadFile(auditSchedStatePath(c))
	if err != nil {
		return auditSchedulerState{}
	}
	var s auditSchedulerState
	if err := json.Unmarshal(raw, &s); err != nil {
		return auditSchedulerState{}
	}
	return s
}

// auditSaveSchedState writes the state atomically (tmp+rename — the
// watcher's updateIdleRun discipline): a defer loop recording every retry
// must never leave a half-written file for --status to read. A failed write
// never breaks the surrounding pass (the record's own hygiene rule).
func auditSaveSchedState(c cfg, last auditSchedPass) {
	s := auditSchedulerState{UpdatedAt: time.Now().UTC().Format(time.RFC3339), Last: last}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(auditDir(c), 0o755); err != nil {
		return
	}
	path := auditSchedStatePath(c)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return
	}
	os.Rename(tmp, path)
}

// auditOutcomeForCode is the state's verdict word: the pass ran (the agent
// half completed — zero findings is a clean bill) or failed.
func auditOutcomeForCode(code int) string {
	if code == 0 {
		return "ran"
	}
	return "failed"
}

// ---------------------------------------------------------------------------
// agenty audit --status — the read-only face
// ---------------------------------------------------------------------------

// auditSchedStatus is the rendered status as data — both faces (--status
// and --json) read from here, so the two can never disagree.
type auditSchedStatus struct {
	Conf struct {
		Path           string `json:"path"`
		Seeded         bool   `json:"seeded"`
		OnCalendar     string `json:"on_calendar"`
		IdleSamples    int    `json:"idle_samples"`
		RetryMin       int    `json:"retry_min"`
		RetryWindowMin int    `json:"retry_window_min"`
	} `json:"conf"`
	Timer struct {
		UnitPath   string `json:"unit_path"`
		Installed  bool   `json:"installed"`
		Enabled    bool   `json:"enabled"`
		OnCalendar string `json:"on_calendar"` // from the installed unit; "" when not installed
	} `json:"timer"`
	Cadence struct {
		Value  string `json:"value"`
		Source string `json:"source"` // installed timer | audit.conf | shipped default
	} `json:"cadence"`
	Drift    bool            `json:"drift"` // the installed unit and the live conf disagree
	LastPass *auditSchedPass `json:"last_pass"`
}

// auditSchedStatusCollect gathers the status as data. Read-only and
// subprocess-free by contract (the file header): every field comes from a
// file under HOME, so the render is identical inside a throwaway HOME.
func auditSchedStatusCollect(c cfg) auditSchedStatus {
	var st auditSchedStatus
	sc := auditLoadSchedulerConf()
	st.Conf.Path = sc.Path
	st.Conf.Seeded = sc.Seeded
	st.Conf.OnCalendar = sc.OnCalendar
	st.Conf.IdleSamples = sc.IdleSamples
	st.Conf.RetryMin = sc.RetryMin
	st.Conf.RetryWindowMin = sc.RetryWindowMin

	systemdDir := filepath.Join(os.Getenv("HOME"), ".config", "systemd", "user")
	st.Timer.UnitPath = filepath.Join(systemdDir, "agenty-audit.timer")
	st.Timer.Installed = auditFileExists(st.Timer.UnitPath)
	st.Timer.Enabled = auditFileExists(filepath.Join(systemdDir, "timers.target.wants", "agenty-audit.timer"))
	if st.Timer.Installed {
		st.Timer.OnCalendar = auditUnitOnCalendar(st.Timer.UnitPath)
	}

	switch {
	case st.Timer.Installed && st.Timer.OnCalendar != "":
		st.Cadence.Value, st.Cadence.Source = st.Timer.OnCalendar, "installed timer"
	case sc.Seeded:
		st.Cadence.Value, st.Cadence.Source = sc.OnCalendar, "audit.conf"
	default:
		st.Cadence.Value, st.Cadence.Source = sc.OnCalendar, "shipped default"
	}
	// Cadence drift: the operator edited the live conf without re-running
	// install.sh — the installed timer is what systemd fires, and the conf
	// is what they think it fires. --status says so (the fix is install).
	st.Drift = st.Timer.Installed && sc.Seeded &&
		st.Timer.OnCalendar != "" && st.Timer.OnCalendar != sc.OnCalendar

	if last := auditLoadSchedState(c); last.UpdatedAt != "" || last.Last.Kind != "" {
		st.LastPass = &last.Last
	}
	return st
}

func auditFileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// auditUnitOnCalendar reads the OnCalendar= line of an installed timer unit
// — the cadence systemd will actually fire.
func auditUnitOnCalendar(unitPath string) string {
	raw, err := os.ReadFile(unitPath)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "OnCalendar="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// auditCmdStatus renders `agenty audit --status`: the cadence (and where it
// came from), the timer's installed/enabled state, the next fire, the idle
// gate's knobs and the last pass. The task's status line — the sibling of
// the maintenance watcher's --status.
func auditCmdStatus(jsonOut bool) {
	c := loadCfg()
	st := auditSchedStatusCollect(c)
	if jsonOut {
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agenty audit: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		return
	}
	fmt.Println("agenty audit — scheduler status")
	fmt.Println()
	if st.Conf.Seeded {
		fmt.Printf("config:    %s (seeded)\n", st.Conf.Path)
	} else {
		fmt.Printf("config:    %s — MISSING (run ./install.sh to seed it)\n", st.Conf.Path)
	}
	fmt.Printf("cadence:   %s (source: %s)\n", st.Cadence.Value, st.Cadence.Source)
	if st.Drift {
		fmt.Printf("           note: cadence drift — audit.conf says %q, the installed timer says %q; re-run ./install.sh\n",
			st.Conf.OnCalendar, st.Timer.OnCalendar)
	}
	if st.Timer.Installed {
		state := "not enabled"
		if st.Timer.Enabled {
			state = "enabled"
		}
		fmt.Printf("timer:     %s — %s\n", st.Timer.UnitPath, state)
	} else {
		fmt.Printf("timer:     not installed (%s)\n", st.Timer.UnitPath)
	}
	fmt.Printf("next fire: per OnCalendar %q when the timer is enabled — exact time: systemctl --user list-timers agenty-audit.timer\n", st.Cadence.Value)
	fmt.Printf("idle gate: %d idle samples · retry every %dm · retry window %dm (0 = skip immediately)\n",
		st.Conf.IdleSamples, st.Conf.RetryMin, st.Conf.RetryWindowMin)
	if st.LastPass == nil {
		fmt.Println("last pass: none recorded yet")
		return
	}
	l := *st.LastPass
	switch {
	case l.ScanID != "":
		fmt.Printf("last pass: %s — %s at %s (%s pass)\n", l.Outcome, l.ScanID, l.At, l.Kind)
	case l.Reason != "":
		fmt.Printf("last pass: %s at %s (%s pass) — %s\n", l.Outcome, l.At, l.Kind, l.Reason)
	default:
		fmt.Printf("last pass: %s at %s (%s pass)\n", l.Outcome, l.At, l.Kind)
	}
}
