package main

// LOCA-49 unit tests for the setup wizard engine (docs/PLAN-config-wizard
// §3–4). The CLI-level contract (non-TTY guard, --status, refusals, lock,
// resume) is pinned by the "== setup wizard engine (LOCA-49) ==" section of
// tests/smoke.sh; these tests pin the pieces the CLI sandbox cannot drive:
// the step catalog, the state round-trip, the live-board fetch, the
// mcp-keep write path (mode 600, wizard backups, idempotence) and the
// project-map merge.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// step catalog + resolution
// ---------------------------------------------------------------------------

func TestSetupStepCatalog(t *testing.T) {
	steps := setupStepCatalog()
	if len(steps) != 8 {
		t.Fatalf("catalog has %d steps, want 8", len(steps))
	}
	// LOCA-69: the Agent step sits after engine, before board (PLAN §7).
	want := []string{"welcome", "engine", "agent", "board", "design", "watcher", "panel", "finish"}
	for i, s := range steps {
		if s.Num != i+1 || s.Name != want[i] {
			t.Fatalf("step %d: got (%d,%s), want (%d,%s)", i, s.Num, s.Name, i+1, want[i])
		}
		// LOCA-50 implements the whole catalog: every step carries a runner.
		if !s.Implemented {
			t.Errorf("step %s: Implemented=false — all 8 steps run since LOCA-50", s.Name)
		}
		if s.Run == nil {
			t.Errorf("step %s: Run is nil", s.Name)
		}
	}
}

func TestResolveSetupStep(t *testing.T) {
	cases := []struct{ spec, want string }{
		{"1", "welcome"}, {"8", "finish"}, {"3", "agent"}, {"4", "board"},
		{"agent", "agent"}, {"board", "board"}, {"ENGINE", "engine"}, {" welcome ", "welcome"},
	}
	for _, c := range cases {
		s, err := resolveSetupStep(c.spec)
		if err != nil {
			t.Errorf("resolveSetupStep(%q): %v", c.spec, err)
			continue
		}
		if s.Name != c.want {
			t.Errorf("resolveSetupStep(%q) = %q, want %q", c.spec, s.Name, c.want)
		}
	}
	if _, err := resolveSetupStep("nope"); err == nil ||
		!strings.Contains(err.Error(), "unknown step 'nope'") {
		t.Errorf("resolveSetupStep(\"nope\") = %v, want an 'unknown step' error", err)
	}
	if _, err := resolveSetupStep("0"); err == nil {
		t.Errorf("resolveSetupStep(\"0\") = nil error, want one")
	}
	if _, err := resolveSetupStep("9"); err == nil {
		t.Errorf("resolveSetupStep(\"9\") = nil error, want one")
	}
}

// ---------------------------------------------------------------------------
// state file — round trip, corrupt file, recording
// ---------------------------------------------------------------------------

func TestSetupStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.json")

	st, existed, err := setupStateLoad(path)
	if err != nil || existed {
		t.Fatalf("load on missing file: existed=%v err=%v", existed, err)
	}
	st.record("welcome", "done", map[string]string{"mode": "guided"})
	st.record("engine", "done", map[string]string{"url": "http://x:8000", "model": "m-1"})
	if err := st.save(path); err != nil {
		t.Fatalf("save: %v", err)
	}

	st2, existed2, err := setupStateLoad(path)
	if err != nil || !existed2 {
		t.Fatalf("reload: existed=%v err=%v", existed2, err)
	}
	if st2.Steps["welcome"].Status != "done" || st2.Steps["welcome"].Answers["mode"] != "guided" {
		t.Errorf("welcome step did not round-trip: %+v", st2.Steps["welcome"])
	}
	if st2.Steps["engine"].Answers["url"] != "http://x:8000" ||
		st2.Steps["engine"].Answers["model"] != "m-1" {
		t.Errorf("engine answers did not round-trip: %+v", st2.Steps["engine"])
	}
	if st2.Version != 1 || st2.StartedAt == "" || st2.UpdatedAt == "" {
		t.Errorf("state metadata lost: %+v", st2)
	}
	// secrets never live in the state file: re-reading the raw JSON proves it
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "PACA_API_KEY") || strings.Contains(string(b), "api_key") {
		t.Errorf("state file must never carry board credentials: %s", b)
	}
}

func TestSetupStateLoadCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := setupStateLoad(path); err == nil {
		t.Fatal("corrupt state file must fail the load, got nil error")
	}
}

// ---------------------------------------------------------------------------
// board credentials — placeholder handling, live fetch, mcp-keep write path
// ---------------------------------------------------------------------------

func TestUsablePacaKey(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"", false},
		{"<REPLACE_ME:PACA_API_KEY>", false},
		{"  ", false},
		{"paca_realket-looking-value", true},
	}
	for _, c := range cases {
		if got := usablePacaKey(c.v); got != c.want {
			t.Errorf("usablePacaKey(%q) = %v, want %v", c.v, got, c.want)
		}
	}
}

func TestBoardFetch(t *testing.T) {
	// 200 with the paca envelope → items decoded
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "k-1" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"success":false}`)
			return
		}
		fmt.Fprint(w, `{"success":true,"data":{"items":[{"id":"pid-one","name":"one"},{"id":"pid-two","name":"two"}]}}`)
	}))
	defer ok.Close()
	code, items, err := boardFetch(ok.URL, "k-1", "agent-1")
	if err != nil || code != 200 || len(items) != 2 || items[0].ID != "pid-one" {
		t.Fatalf("boardFetch ok path: code=%d items=%v err=%v", code, items, err)
	}
	// wrong key → the server-side refusal, no error
	code, items, err = boardFetch(ok.URL, "wrong", "")
	if err != nil || code != 401 || items != nil {
		t.Fatalf("boardFetch 401: code=%d items=%v err=%v", code, items, err)
	}
	// unreachable → network error (code 0), distinct from a refusal
	code, _, err = boardFetch("http://127.0.0.1:9", "k", "")
	if err == nil || code != 0 {
		t.Fatalf("boardFetch unreachable: code=%d err=%v", code, err)
	}
}

func TestBoardApplyMCP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp-keep.json")
	seed := `{"mcpServers":{"playwright":{"command":"playwright-mcp"},"paca":{"command":"paca","args":[],"env":{"PACA_API_KEY":"<REPLACE_ME:PACA_API_KEY>","PACA_API_URL":"http://old:8002"}},"doop":{"type":"http","url":"http://doop:8004/mcp","headers":{"Authorization":"<REPLACE_ME:DOOP_TOKEN>"}}}}` + "\n"
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	changed, err := boardApplyMCP(path, "paca_real_key", "agent-9", "http://127.0.0.1:8002")
	if err != nil || !changed {
		t.Fatalf("boardApplyMCP: changed=%v err=%v", changed, err)
	}
	var doc map[string]any
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("written mcp-keep is not valid JSON: %v", err)
	}
	srv := doc["mcpServers"].(map[string]any)
	paca := srv["paca"].(map[string]any)
	env := paca["env"].(map[string]any)
	if env["PACA_API_KEY"] != "paca_real_key" || env["PACA_API_URL"] != "http://127.0.0.1:8002" ||
		env["PACA_AGENT_ID"] != "agent-9" {
		t.Errorf("paca env not applied: %+v", env)
	}
	// the OTHER servers survive untouched — the wizard writes one entry, not
	// the whole document (mergeMCP's full-document semantics are the panel's)
	if _, ok := srv["playwright"]; !ok {
		t.Errorf("playwright server lost")
	}
	if _, ok := srv["doop"]; !ok {
		t.Errorf("doop server lost")
	}
	// mode 600 on the secret file, kept on replace
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mcp-keep mode = %v, want 600", st.Mode().Perm())
	}
	// a wizard-tagged backup of the replaced file exists
	ents, _ := os.ReadDir(dir)
	found := false
	for _, e := range ents {
		if strings.Contains(e.Name(), ".bak-pre-wizard-") {
			found = true
		}
	}
	if !found {
		t.Errorf("no *.bak-pre-wizard-* backup in %v", ents)
	}
	// idempotence: applying the SAME values again is a complete no-op —
	// no write, no new backup (the contract install.sh and the panel hold)
	before, _ := os.ReadFile(path)
	changed, err = boardApplyMCP(path, "paca_real_key", "agent-9", "http://127.0.0.1:8002")
	if err != nil || changed {
		t.Fatalf("re-apply: changed=%v err=%v", changed, err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Errorf("re-apply rewrote the file")
	}
	ents2, _ := os.ReadDir(dir)
	nBackups := 0
	for _, e := range ents2 {
		if strings.Contains(e.Name(), ".bak-pre-wizard-") {
			nBackups++
		}
	}
	if nBackups != 1 {
		t.Errorf("re-apply made backups: %d wizard backups, want 1", nBackups)
	}
}

func TestBoardApplyMCPCreatesFresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp-keep.json")
	changed, err := boardApplyMCP(path, "paca_real_key", "", "http://127.0.0.1:8002")
	if err != nil || !changed {
		t.Fatalf("fresh apply: changed=%v err=%v", changed, err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("fresh mcp-keep mode = %v, want 600", st.Mode().Perm())
	}
	var doc struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	b, _ := os.ReadFile(path)
	if json.Unmarshal(b, &doc) != nil || doc.MCPServers["paca"].Env["PACA_API_KEY"] != "paca_real_key" {
		t.Fatalf("fresh document wrong: %s", b)
	}
}

// ---------------------------------------------------------------------------
// project map merge + engine default chain + scan dirs
// ---------------------------------------------------------------------------

func TestProjectMapMerge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "paca-projects.json")
	seed := `{"/home/x/work/old": "pid-old"}` + "\n"
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := projectMapMerge(path, map[string]string{"/home/x/work/new": "pid-new"})
	if err != nil || !changed {
		t.Fatalf("merge: changed=%v err=%v", changed, err)
	}
	var m map[string]string
	b, _ := os.ReadFile(path)
	if json.Unmarshal(b, &m) != nil || m["/home/x/work/old"] != "pid-old" ||
		m["/home/x/work/new"] != "pid-new" || len(m) != 2 {
		t.Errorf("merge lost or duplicated entries: %s", b)
	}
	// identical merge → no-op
	changed, err = projectMapMerge(path, map[string]string{"/home/x/work/new": "pid-new"})
	if err != nil || changed {
		t.Errorf("identical merge: changed=%v err=%v", changed, err)
	}
}

func TestEngineDefaultURL(t *testing.T) {
	envGet := func(k string) string {
		if k == "AGENTY_VLLM_URL" {
			return "http://env:8000"
		}
		return ""
	}
	// recorded state wins (resume: current values as defaults)
	got := engineDefaultURL(map[string]string{"url": "http://state:8000"}, envGet)
	if got != "http://state:8000" {
		t.Errorf("state answer not preferred: %q", got)
	}
	got = engineDefaultURL(nil, envGet)
	if got != "http://env:8000" {
		t.Errorf("env not next in chain: %q", got)
	}
	got = engineDefaultURL(nil, func(string) string { return "" })
	if got != "http://localhost:8000" {
		t.Errorf("built-in default missing: %q", got)
	}
}

func TestScanDirsFromConf(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "watch.conf")
	body := "WATCH_POLL=20\nWATCH_SCAN_DIRS=\"$HOME/work/a $HOME/work/b\"   # comment\n"
	if err := os.WriteFile(conf, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := scanDirsFromConf(conf, "/home/x")
	if len(got) != 2 || got[0] != "/home/x/work/a" || got[1] != "/home/x/work/b" {
		t.Errorf("scanDirsFromConf = %v", got)
	}
	// missing conf → the catalog default ($HOME/work), expanded
	got = scanDirsFromConf(filepath.Join(dir, "nope.conf"), "/home/x")
	if len(got) != 1 || got[0] != "/home/x/work" {
		t.Errorf("missing-conf default = %v", got)
	}
}

// ---------------------------------------------------------------------------
// status + guard renderers (the strings smoke.sh pins, at unit level)
// ---------------------------------------------------------------------------

func TestSetupStatusText(t *testing.T) {
	steps := setupStepCatalog()
	fresh := setupStatusText(steps, nil, "/h/.local/state/agenty/setup.json", false)
	for _, want := range []string{"wizard state", "state: none yet", "1. welcome", "3. agent", "8. finish"} {
		if !strings.Contains(fresh, want) {
			t.Errorf("fresh status missing %q:\n%s", want, fresh)
		}
	}
	st, _, _ := setupStateLoad(filepath.Join(t.TempDir(), "setup.json"))
	st.record("welcome", "done", map[string]string{"mode": "guided"})
	st.record("engine", "done", map[string]string{"url": "http://stub:1", "model": "fixture-model-b"})
	st.record("board", "skipped", nil)
	txt := setupStatusText(steps, st, "/h/setup.json", true)
	for _, want := range []string{"done", "skipped", "model=fixture-model-b", "url=http://stub:1",
		"5. design"} {
		if !strings.Contains(txt, want) {
			t.Errorf("recorded status missing %q:\n%s", want, txt)
		}
	}
	// LOCA-50: no scaffold steps remain — the status text carries no
	// not-implemented note, and the next unfinished step is named plainly.
	if strings.Contains(txt, "not implemented") {
		t.Errorf("status text must not carry a scaffold note since LOCA-50:\n%s", txt)
	}
	// LOCA-69: welcome+engine done and board skipped leaves the AGENT step
	// (3 of 8) as the next unfinished one.
	if !strings.Contains(txt, "next: agent") {
		t.Errorf("status text should name the next unfinished step:\n%s", txt)
	}
}

func TestSetupGuardText(t *testing.T) {
	steps := setupStepCatalog()
	txt := setupGuardText(steps, nil)
	for _, want := range []string{"non-interactive start", "--yes", "welcome", "engine", "agent", "board", "finish"} {
		if !strings.Contains(txt, want) {
			t.Errorf("guard text missing %q:\n%s", want, txt)
		}
	}
	// with state, the guard lists the REMAINING steps only
	st, _, _ := setupStateLoad(filepath.Join(t.TempDir(), "setup.json"))
	st.record("welcome", "done", nil)
	txt2 := setupGuardText(steps, st)
	if strings.Contains(txt2, "1. welcome —") {
		t.Errorf("guard text lists a done step:\n%s", txt2)
	}
	if !strings.Contains(txt2, "engine") || !strings.Contains(txt2, "finish") {
		t.Errorf("guard text missing remaining steps:\n%s", txt2)
	}
}

// ---------------------------------------------------------------------------
// LOCA-50 — design step (doop), watcher knobs, panel step, finish summary
// ---------------------------------------------------------------------------

func TestMcpDoopValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp-keep.json")
	body := `{"mcpServers":{"doop":{"type":"http","url":"http://doop:9/mcp","headers":{"Authorization":"tok-1"}}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	url, token := mcpDoopValues(path)
	if url != "http://doop:9/mcp" || token != "tok-1" {
		t.Errorf("mcpDoopValues = %q, %q", url, token)
	}
	// a missing (or unreadable) file reads as unset — the board step's rule
	url, token = mcpDoopValues(filepath.Join(dir, "nope.json"))
	if url != "" || token != "" {
		t.Errorf("missing file must read as unset: %q %q", url, token)
	}
}

func TestDoopApplyMCP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mcp-keep.json")
	seed := `{"mcpServers":{"playwright":{"command":"playwright-mcp"},"paca":{"command":"paca","args":[],"env":{"PACA_API_KEY":"k"}},"doop":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"<REPLACE_ME:DOOP_TOKEN>"}}}}`
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := doopApplyMCP(path, "http://doop.example/mcp", "tok-real")
	if err != nil || !changed {
		t.Fatalf("apply: changed=%v err=%v", changed, err)
	}
	b, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("written file is not valid JSON: %v\n%s", err, b)
	}
	servers := doc["mcpServers"].(map[string]any)
	if _, ok := servers["playwright"]; !ok {
		t.Errorf("other servers must survive the merge: %s", b)
	}
	if _, ok := servers["paca"]; !ok {
		t.Errorf("the paca entry must survive the merge: %s", b)
	}
	doop := servers["doop"].(map[string]any)
	if doop["url"] != "http://doop.example/mcp" {
		t.Errorf("url not written: %v", doop)
	}
	headers := doop["headers"].(map[string]any)
	if headers["Authorization"] != "tok-real" {
		t.Errorf("token not written: %v", headers)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 600 (credential file)", st.Mode().Perm())
	}
	// idempotence: an identical apply is a complete no-op (no write, no backup)
	changed2, err := doopApplyMCP(path, "http://doop.example/mcp", "tok-real")
	if err != nil || changed2 {
		t.Errorf("second apply: changed=%v err=%v", changed2, err)
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "*.bak-pre-wizard-*"))
	if len(backups) != 1 {
		t.Errorf("expected exactly one wizard backup, got %v", backups)
	}
	// a fresh file is created at mode 600
	fresh := filepath.Join(dir, "sub", "mcp-keep.json")
	if _, err := doopApplyMCP(fresh, "http://doop.example/mcp", "tok-x"); err != nil {
		t.Fatalf("fresh apply: %v", err)
	}
	if st, err := os.Stat(fresh); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("fresh file mode = %v, want 600", st.Mode().Perm())
	}
}

func TestConfKnobIssue(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := confKnobIssue(write("ok.conf", "WATCH_POLL=20\nWATCH_MAX_SESSIONS=auto\n"), watchKnobs); err != nil {
		t.Errorf("valid conf reported: %v", err)
	}
	// the refusal carries the PANEL's own validation message — one catalog,
	// one message, so the wizard cannot drift from the panel
	err := confKnobIssue(write("bad.conf", "WATCH_POLL=abc\n"), watchKnobs)
	if err == nil || !strings.Contains(err.Error(), "WATCH_POLL: wants an integer") {
		t.Errorf("bad int not refused with the panel's message: %v", err)
	}
	err = confKnobIssue(write("bad2.conf", "WATCH_MAX_SESSIONS=x\n"), watchKnobs)
	if err == nil || !strings.Contains(err.Error(), `WATCH_MAX_SESSIONS: wants "auto" or an integer`) {
		t.Errorf("bad autoInt not refused: %v", err)
	}
	// a missing conf is a clean no-op, and an unlisted key is "raw" (passes)
	if err := confKnobIssue(filepath.Join(dir, "missing.conf"), watchKnobs); err != nil {
		t.Errorf("missing conf must be a clean no-op: %v", err)
	}
	if err := confKnobIssue(write("raw.conf", "SOME_CUSTOM_KEY=anything\n"), watchKnobs); err != nil {
		t.Errorf("unlisted key must pass as raw: %v", err)
	}
}

func TestPanelPortIssue(t *testing.T) {
	if err := panelPortIssue("8420"); err != nil {
		t.Errorf("valid port reported: %v", err)
	}
	err := panelPortIssue("abc")
	if err == nil || !strings.Contains(err.Error(), "wants an integer") {
		t.Errorf("non-int port: %v", err)
	}
	for _, bad := range []string{"0", "70000", "-1"} {
		err := panelPortIssue(bad)
		if err == nil || !strings.Contains(err.Error(), "port number") {
			t.Errorf("out-of-range port %s: %v", bad, err)
		}
	}
}

func TestSetupFinishText(t *testing.T) {
	steps := setupStepCatalog()
	st, _, _ := setupStateLoad(filepath.Join(t.TempDir(), "setup.json"))
	st.record("welcome", "done", map[string]string{"mode": "guided"})
	st.record("engine", "done", map[string]string{"url": "http://stub:1", "model": "fixture-model-b"})
	st.record("agent", "done", map[string]string{"agent": "claude-code"})
	st.record("board", "skipped", nil)
	st.record("design", "skipped", nil)
	st.record("watcher", "done", map[string]string{"knobs": "kept"})
	st.record("panel", "done", map[string]string{"port": "8420", "bind": "127.0.0.1", "enable": "no"})
	st.record("finish", "done", nil)
	ck := finishChecks{
		WatcherService: "inactive (systemctl says: inactive)",
		WatchStatus:    "ok — the decision table renders (exit 0)",
		WatchLog:       "none yet (the watcher has not logged)",
	}
	txt := setupFinishText(steps, st, ck)
	for _, want := range []string{"Setup summary", "1. welcome", "3. agent", "agent=claude-code",
		"5. design", "skipped",
		"Run first: systemctl --user enable --now agenty-watch", "watch.log",
		"mode=guided", "model=fixture-model-b"} {
		if !strings.Contains(txt, want) {
			t.Errorf("finish text missing %q:\n%s", want, txt)
		}
	}
	// watcher active → the first command is the decision table, not the enable
	ck.WatcherService = "active"
	txt = setupFinishText(steps, st, ck)
	if !strings.Contains(txt, "Run first: agenty watch --status") {
		t.Errorf("active watcher should point at the decision table:\n%s", txt)
	}
}
