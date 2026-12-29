package main

// LOCA-250 — hermetic unit tests for the audit scheduler's pure logic: the
// conf parse (defaults, quoting, invalid values), the bounded retry window
// (fake sleep/clock — the loop's give-up and defer-then-ready shapes), the
// scheduler state round trip, the idle gate's three conditions (idle_run
// reader, spawn-pending reader, engine load via a loopback metrics server),
// the pass lock (second acquire refuses while held), the unit-file cadence
// reader and the --status collector's drift detection.
//
// Nothing here touches the live install, the running watcher, real config or
// real credentials: throwaway dirs, loopback only, env set through t.Setenv
// (restored per test).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// schedTestCfg is a throwaway cfg: state under a temp dir, no watcher state.
func schedTestCfg(t *testing.T) cfg {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_CONFIG_DIR", filepath.Join(home, ".config", "agenty"))
	t.Setenv("AGENTY_AUDIT_CONF", "") // the override reads as unset
	c := loadCfg()
	c.LCState = filepath.Join(home, ".local", "state", "agenty")
	c.WatchStateDir = filepath.Join(c.LCState, "watch")
	return c
}

func TestAuditSchedConfDefaults(t *testing.T) {
	c := schedTestCfg(t)
	sc := auditLoadSchedulerConf()
	if sc.Path != filepath.Join(agentsConfDir(), "audit.conf") {
		t.Errorf("conf path = %q, want the config-dir audit.conf", sc.Path)
	}
	if sc.Seeded {
		t.Error("Seeded = true with no conf file")
	}
	if sc.OnCalendar != "*-*-* 04:00:00" {
		t.Errorf("OnCalendar = %q, want the shipped daily-04:00 default", sc.OnCalendar)
	}
	if sc.IdleSamples != 10 || sc.RetryMin != 30 || sc.RetryWindowMin != 480 {
		t.Errorf("knobs = %d/%d/%d, want 10/30/480", sc.IdleSamples, sc.RetryMin, sc.RetryWindowMin)
	}
	_ = c
}

func TestAuditSchedConfParse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	confDir := filepath.Join(home, ".config", "agenty")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(confDir, "audit.conf"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("# comment\n" +
		"AUDIT_ON_CALENDAR=\"*-*-* 05:30:00\"\n" +
		"AUDIT_IDLE_SAMPLES=3\n" +
		"AUDIT_RETRY_MIN='15'\n" +
		"AUDIT_RETRY_WINDOW_MIN=120\n" +
		"AUDIT_UNKNOWN_KEY=ignored\n" +
		"not-a-key-value-line\n")
	sc := auditLoadSchedulerConf()
	if !sc.Seeded {
		t.Error("Seeded = false with the conf present")
	}
	if sc.OnCalendar != "*-*-* 05:30:00" {
		t.Errorf("OnCalendar = %q, want the quoted conf value", sc.OnCalendar)
	}
	if sc.IdleSamples != 3 || sc.RetryMin != 15 || sc.RetryWindowMin != 120 {
		t.Errorf("knobs = %d/%d/%d, want 3/15/120", sc.IdleSamples, sc.RetryMin, sc.RetryWindowMin)
	}

	// empty values fall back to the shipped defaults (the maintenance
	// conf's "remove the key or leave it empty" rule); invalid values too.
	write("AUDIT_ON_CALENDAR=\nAUDIT_IDLE_SAMPLES=-4\nAUDIT_RETRY_MIN=abc\nAUDIT_RETRY_WINDOW_MIN=7\n")
	sc = auditLoadSchedulerConf()
	if sc.OnCalendar != auditDefaultOnCalendar {
		t.Errorf("empty OnCalendar = %q, want the default", sc.OnCalendar)
	}
	if sc.IdleSamples != auditDefaultIdleSamples || sc.RetryMin != auditDefaultRetryMin {
		t.Errorf("invalid knobs leaked defaults: %d/%d", sc.IdleSamples, sc.RetryMin)
	}
	if sc.RetryWindowMin != 7 {
		t.Errorf("RetryWindowMin = %d, want 7", sc.RetryWindowMin)
	}

	// inline comments (the maintenance.conf style): a quoted value keeps
	// everything up to its closing quote, an unquoted one loses everything
	// after " #" — both faces (this parser, install.sh's bash source) must
	// read the conf the same way.
	write("AUDIT_ON_CALENDAR=\"*-*-* 07:00:00\" # morning\n" +
		"AUDIT_IDLE_SAMPLES=4 # comment\n" +
		"AUDIT_RETRY_MIN='9' # quoted\n" +
		"AUDIT_RETRY_WINDOW_MIN= 60 # spaced\n")
	sc = auditLoadSchedulerConf()
	if sc.OnCalendar != "*-*-* 07:00:00" || sc.IdleSamples != 4 ||
		sc.RetryMin != 9 || sc.RetryWindowMin != 60 {
		t.Errorf("inline-comment parse = %q/%d/%d/%d, want 07:00:00/4/9/60",
			sc.OnCalendar, sc.IdleSamples, sc.RetryMin, sc.RetryWindowMin)
	}
}

// fakeClock is the wait loop's injected time: it advances by exactly the
// sleep duration, so the loop's deadline arithmetic is deterministic.
type fakeClock struct {
	t    time.Time
	done []time.Duration
}

func (f *fakeClock) now() time.Time        { return f.t }
func (f *fakeClock) sleep(d time.Duration) { f.t = f.t.Add(d); f.done = append(f.done, d) }

func TestAuditSchedWaitForIdleReadyFirst(t *testing.T) {
	c := &fakeClock{t: time.Now()}
	released := false
	hold, reason := auditWaitForIdle(auditWaitDeps{
		check: func() (func(), string) {
			return func() { released = true }, ""
		},
		sleep: c.sleep,
		now:   c.now,
	}, 30, 480, c.t)
	if reason != "" || hold == nil {
		t.Fatalf("ready pass = (hold=%v, %q), want hold + empty reason", hold != nil, reason)
	}
	if len(c.done) != 0 {
		t.Errorf("slept %v on a ready gate", c.done)
	}
	hold()
	if !released {
		t.Error("the hold did not release")
	}
}

func TestAuditSchedWaitForIdleWindowZeroSkips(t *testing.T) {
	c := &fakeClock{t: time.Now()}
	deferCalls := 0
	hold, reason := auditWaitForIdle(auditWaitDeps{
		check:   func() (func(), string) { return nil, "idle_run=0 below the 10-sample threshold" },
		sleep:   c.sleep,
		now:     c.now,
		onDefer: func(string, time.Time) { deferCalls++ },
	}, 30, 0, c.t) // window 0 = skip immediately
	if hold != nil {
		t.Error("a window-0 busy gate must not be ready")
	}
	if reason != "idle_run=0 below the 10-sample threshold" {
		t.Errorf("reason = %q, want the gate's own reason", reason)
	}
	if len(c.done) != 0 || deferCalls != 0 {
		t.Errorf("window 0 slept/deferred (%v, %d) — it must skip immediately", c.done, deferCalls)
	}
}

func TestAuditSchedWaitForIdleDefersThenRuns(t *testing.T) {
	c := &fakeClock{t: time.Now().UTC()}
	start := c.t
	var nexts []time.Time
	checks := 0
	holds := []func(){}
	check := func() (func(), string) {
		checks++
		switch checks {
		case 1, 2:
			return nil, fmt.Sprintf("busy %d", checks)
		default:
			return func() {}, ""
		}
	}
	hold, reason := auditWaitForIdle(auditWaitDeps{
		check:   check,
		sleep:   c.sleep,
		now:     c.now,
		onDefer: func(_ string, next time.Time) { nexts = append(nexts, next) },
	}, 5, 60, start)
	if reason != "" || hold == nil {
		t.Fatalf("defer-then-ready = (hold=%v, %q), want hold", hold != nil, reason)
	}
	if checks != 3 {
		t.Errorf("checks = %d, want 3 (busy, busy, ready)", checks)
	}
	if len(nexts) != 2 {
		t.Fatalf("deferrals = %d, want 2", len(nexts))
	}
	// each retry lands exactly retryMin after the check that deferred
	if !nexts[0].Equal(start.Add(5*time.Minute)) || !nexts[1].Equal(start.Add(10*time.Minute)) {
		t.Errorf("retry times = %v, want +%dm and +%dm", nexts, 5, 10)
	}
	if len(c.done) != 2 || c.done[0] != 5*time.Minute || c.done[1] != 5*time.Minute {
		t.Errorf("sleeps = %v, want two 5m", c.done)
	}
	holds = append(holds, hold)
	for _, h := range holds {
		h()
	}
}

func TestAuditSchedWaitForIdleWindowExhausted(t *testing.T) {
	c := &fakeClock{t: time.Now().UTC()}
	start := c.t
	checks, defers := 0, 0
	hold, reason := auditWaitForIdle(auditWaitDeps{
		check: func() (func(), string) {
			checks++
			return nil, "live engine probe shows 1 running + 0 waiting requests"
		},
		sleep: c.sleep,
		now:   c.now,
		onDefer: func(string, time.Time) {
			defers++
		},
	}, 5, 30, start) // 5-minute retries inside a 30-minute window
	if hold != nil {
		t.Error("a permanently busy box must not become ready")
	}
	if !strings.Contains(reason, "live engine probe") {
		t.Errorf("reason = %q, want the gate's reason carried through", reason)
	}
	// checks at t+0,5,10,15,20,25,30 (7); deferrals+sleeps for t+0..t+25 (6)
	if checks != 7 || defers != 6 || len(c.done) != 6 {
		t.Errorf("checks/defers/sleeps = %d/%d/%d, want 7/6/6", checks, defers, len(c.done))
	}
	if !c.t.Equal(start.Add(30 * time.Minute)) {
		t.Errorf("clock ended at %v, want the deadline", c.t)
	}
}

func TestAuditSchedStateRoundTrip(t *testing.T) {
	c := schedTestCfg(t)
	if s := auditLoadSchedState(c); s.UpdatedAt != "" || s.Last.Kind != "" {
		t.Errorf("absent state = %+v, want zero", s)
	}
	want := auditSchedPass{Kind: "timer", Outcome: "skipped", At: "2026-12-29T04:00:00Z", Reason: "busy — retry window exhausted"}
	auditSaveSchedState(c, want)
	got := auditLoadSchedState(c)
	if got.Last != want {
		t.Errorf("round trip = %+v, want %+v", got.Last, want)
	}
	if got.UpdatedAt == "" {
		t.Error("updated_at not stamped")
	}
	// a corrupt state file is "no pass recorded yet", never a death
	if err := os.WriteFile(auditSchedStatePath(c), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := auditLoadSchedState(c); s.Last.Kind != "" {
		t.Errorf("corrupt state = %+v, want zero", s)
	}
}

func TestAuditReadIdleRun(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		os.WriteFile(filepath.Join(dir, "global.json"), []byte(body), 0o644)
	}
	write(`{"idle_run": 7}`)
	if n := auditReadIdleRun(dir); n != 7 {
		t.Errorf("number idle_run = %d, want 7", n)
	}
	write(`{"idle_run": "12"}`)
	if n := auditReadIdleRun(dir); n != 12 {
		t.Errorf("string idle_run = %d, want 12", n)
	}
	write(`{"other": 1}`)
	if n := auditReadIdleRun(dir); n != 0 {
		t.Errorf("absent idle_run = %d, want 0", n)
	}
	write(`{broken`)
	if n := auditReadIdleRun(dir); n != 0 {
		t.Errorf("corrupt global.json = %d, want 0", n)
	}
	os.Remove(filepath.Join(dir, "global.json"))
	if n := auditReadIdleRun(dir); n != 0 {
		t.Errorf("missing global.json = %d, want 0", n)
	}
}

func TestAuditSpawnPending(t *testing.T) {
	dir := t.TempDir()
	future := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	past := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	write := func(name, body string) {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
	}
	write("global.json", `{"idle_run": 99}`) // never a spawn signal
	write("aaaa1111.json", fmt.Sprintf(`{"backoff_until": %q, "backoff_kind": "noop"}`, future))
	write("bbbb2222.json", fmt.Sprintf(`{"backoff_until": %s, "backoff_kind": "board-empty"}`, future))
	write("cccc3333.json", fmt.Sprintf(`{"backoff_until": %q}`, past))
	write("dddd4444.json", `{broken`)
	write(".hidden5555.json", fmt.Sprintf(`{"backoff_until": %q}`, future))
	if r, pending := auditSpawnPending(dir); pending {
		t.Errorf("waiting/past/corrupt/hidden state closed the gate: %q", r)
	}
	// an untagged future backoff closes it — fail-safe, unknown ≠ idle
	write("eeee6666.json", fmt.Sprintf(`{"backoff_until": %q}`, future))
	r, pending := auditSpawnPending(dir)
	if !pending || !strings.Contains(r, "untagged") {
		t.Errorf("untagged future backoff = (%q, %v), want pending+untagged", r, pending)
	}
	os.Remove(filepath.Join(dir, "eeee6666.json")) // the only pending one — so the next case reads ffff alone
	// an unknown kind closes it too
	write("ffff7777.json", fmt.Sprintf(`{"backoff_until": %q, "backoff_kind": "spawn-queued"}`, future))
	r, pending = auditSpawnPending(dir)
	if !pending || !strings.Contains(r, "unknown kind") {
		t.Errorf("unknown-kind backoff = (%q, %v), want pending+unknown kind", r, pending)
	}
	// a numeric backoff_until (the daemon may write either shape)
	write("gggg8888.json", fmt.Sprintf(`{"backoff_until": %d}`, time.Now().Add(time.Hour).Unix()))
	if _, pending := auditSpawnPending(dir); !pending {
		t.Error("numeric untagged future backoff did not close the gate")
	}
	// no state dir at all — nothing pending
	if _, pending := auditSpawnPending(filepath.Join(dir, "nope")); pending {
		t.Error("a missing state dir reported a pending spawn")
	}
}

func TestAuditEngineLoad(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metrics":
			fmt.Fprint(w, "# HELP vllm:num_requests_running gauge\n"+
				"vllm:num_requests_running 2\n"+
				"vllm:num_requests_waiting 1\n")
		default:
			http.Error(w, "no", 404)
		}
	}))
	defer srv.Close()
	running, waiting, err := auditEngineLoad(engineProbe{url: srv.URL, metrics: "/metrics"})
	if err != nil || running != 2 || waiting != 1 {
		t.Errorf("load = (%d, %d, %v), want (2, 1, nil)", running, waiting, err)
	}
	// an HTTP failure is an error — the gate's fail-safe busy, never idle
	if _, _, err := auditEngineLoad(engineProbe{url: srv.URL, metrics: "/nope"}); err == nil {
		t.Error("404 metrics surface read as success")
	}
	// an unreachable engine is an error (the caller renders fail-safe busy)
	dead := "http://127.0.0.1:1"
	if _, _, err := auditEngineLoad(engineProbe{url: dead, metrics: "/metrics"}); err == nil {
		t.Error("unreachable engine read as success")
	}
}

func TestAuditTryPassLock(t *testing.T) {
	c := schedTestCfg(t)
	hold, err := auditTryPassLock(c)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	// a second acquire in the same process refuses while the first holds
	if _, err := auditTryPassLock(c); err == nil {
		t.Error("second acquire succeeded while the lock was held")
	} else if !strings.Contains(err.Error(), "pass lock") {
		t.Errorf("refusal = %q, want the pass-lock reason", err.Error())
	}
	hold()
	hold2, err := auditTryPassLock(c)
	if err != nil {
		t.Fatalf("acquire after release failed: %v", err)
	}
	hold2()
}

func TestAuditOutcomeForCode(t *testing.T) {
	if auditOutcomeForCode(0) != "ran" || auditOutcomeForCode(1) != "failed" {
		t.Errorf("outcome words wrong: %q / %q", auditOutcomeForCode(0), auditOutcomeForCode(1))
	}
}

func TestAuditUnitOnCalendar(t *testing.T) {
	dir := t.TempDir()
	unit := filepath.Join(dir, "agenty-audit.timer")
	if s := auditUnitOnCalendar(unit); s != "" {
		t.Errorf("absent unit = %q, want \"\"", s)
	}
	os.WriteFile(unit, []byte("[Unit]\nDescription=x\n\n[Timer]\n# c\nOnCalendar=*-*-* 06:00:00\nPersistent=false\n"), 0o644)
	if s := auditUnitOnCalendar(unit); s != "*-*-* 06:00:00" {
		t.Errorf("OnCalendar = %q, want the rendered line", s)
	}
}

func TestAuditSchedStatusCollect(t *testing.T) {
	c := schedTestCfg(t)
	home := os.Getenv("HOME")
	st := auditSchedStatusCollect(c)
	if st.Conf.Seeded || st.Timer.Installed || st.Timer.Enabled || st.LastPass != nil {
		t.Errorf("fresh HOME status = %+v, want all absent", st)
	}
	if st.Cadence.Value != auditDefaultOnCalendar || st.Cadence.Source != "shipped default" {
		t.Errorf("cadence = %+v, want the shipped default", st.Cadence)
	}
	// the live conf becomes the cadence source once seeded
	conf := filepath.Join(home, ".config", "agenty", "audit.conf")
	os.MkdirAll(filepath.Dir(conf), 0o755)
	os.WriteFile(conf, []byte("AUDIT_ON_CALENDAR=\"*-*-* 05:00:00\"\n"), 0o644)
	st = auditSchedStatusCollect(c)
	if st.Conf.Seeded != true || st.Cadence.Value != "*-*-* 05:00:00" || st.Cadence.Source != "audit.conf" {
		t.Errorf("seeded status = %+v / %+v, want the conf cadence", st.Conf, st.Cadence)
	}
	// the last pass rides the state file
	auditSaveSchedState(c, auditSchedPass{Kind: "timer", Outcome: "ran", At: "2026-12-29T05:00:10Z", ScanID: "scan-x"})
	st = auditSchedStatusCollect(c)
	if st.LastPass == nil || st.LastPass.Outcome != "ran" || st.LastPass.ScanID != "scan-x" {
		t.Errorf("last pass = %+v, want the recorded ran pass", st.LastPass)
	}
	// an installed timer is the cadence source — and disagrees with the conf
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	os.MkdirAll(unitDir, 0o755)
	os.WriteFile(filepath.Join(unitDir, "agenty-audit.timer"), []byte("[Timer]\nOnCalendar=*-*-* 04:00:00\n"), 0o644)
	st = auditSchedStatusCollect(c)
	if !st.Timer.Installed || st.Cadence.Source != "installed timer" || st.Cadence.Value != "*-*-* 04:00:00" {
		t.Errorf("installed-timer status = %+v / %+v, want the unit's cadence", st.Timer, st.Cadence)
	}
	if !st.Drift {
		t.Error("unit/conf disagreement did not register as drift")
	}
	os.MkdirAll(filepath.Join(unitDir, "timers.target.wants"), 0o755)
	os.WriteFile(filepath.Join(unitDir, "timers.target.wants", "agenty-audit.timer"), []byte(""), 0o644)
	st = auditSchedStatusCollect(c)
	if !st.Timer.Enabled {
		t.Error("wants symlink not read as enabled")
	}
	// the JSON face marshals and carries the same fields
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("status JSON: %v", err)
	}
	if !strings.Contains(string(b), `"drift":true`) || !strings.Contains(string(b), `"outcome":"ran"`) {
		t.Errorf("status JSON lost fields: %s", b)
	}
}
