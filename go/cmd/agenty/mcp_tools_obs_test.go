package main

// LOCA-192 unit tests — the observability & catalog-read MCP tools (story
// LOCA-189, docs/PLAN-mcp-server.md §3.1). The TestMCPTool prefix joins the
// TestMCP suite convention (tests/smoke.sh runs `go test -run TestMCP` and
// pins these names in the "agenty MCP server core" section).
//
// Hermetic by construction, on the parity harness's own recipe: the status
// tests run the watcher's read-only pass against a sandbox HOME (throwaway
// scan dir + marker, empty TMUX_TMPDIR so no tmux server is ever found, an
// engine URL that refuses instantly, no board map file so board reads
// short-circuit before any HTTP); the catalog tests build the engine over
// t.TempDir() fixtures with newSkillCatalog — the engine's own test seam.
// Red until the tools land (TDD): the named tests do not exist yet.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// mcpJSON normalizes a handler result through JSON — what the server
// marshals and every client decodes — so the tests pin the wire shape
// (and the marshalability of every result) rather than Go's internal
// slice types.
func mcpJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("result is not JSON-marshalable: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("result does not round-trip: %v", err)
	}
	return out
}

// ---------------------------------------------------------------------------
// agenty_status — the read-only watcher snapshot
// ---------------------------------------------------------------------------

// mcpStatusFixture lays down a hermetic watcher environment and returns the
// demo project's path: a sandbox HOME, one scan dir holding one project with
// a session marker (state NONE — no tmux server in the sandbox), the conf
// path pointed nowhere, and an engine URL that refuses on connect. The env
// is restored by t.Setenv's cleanup; tests must not run in parallel.
func mcpStatusFixture(t *testing.T) string {
	t.Helper()
	sb := t.TempDir()
	home := filepath.Join(sb, "home")
	proj := filepath.Join(sb, "projects", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	marker := fmt.Sprintf("session=ag-demo-12345678\nproject=%s\nstarted=%s\n",
		proj, time.Now().Format("2006-01-02 15:04:05"))
	if err := os.WriteFile(filepath.Join(proj, ".agenty-session"), []byte(marker), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	tmuxTmp := filepath.Join(sb, "tmux")
	if err := os.MkdirAll(tmuxTmp, 0o755); err != nil {
		t.Fatalf("mkdir tmux tmp: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("WATCH_SCAN_DIRS", filepath.Join(sb, "projects"))
	t.Setenv("AGENTY_CONFIG", filepath.Join(sb, "no-watch.conf"))
	t.Setenv("TMUX_TMPDIR", tmuxTmp)
	t.Setenv("AGENTY_VLLM_URL", "http://127.0.0.1:1") // refused instantly
	return proj
}

func TestMCPToolStatusActive(t *testing.T) {
	proj := mcpStatusFixture(t)
	out, err := mcpAgentyStatus()(nil)
	if err != nil {
		t.Fatalf("agenty_status: %v", err)
	}
	m, ok := mcpJSON(t, out).(map[string]any)
	if !ok {
		t.Fatalf("result is not a JSON object: %v", out)
	}
	// No daemon holds the lock in the sandbox → not running, and the probe
	// never created the lock file.
	daemon, _ := m["daemon"].(map[string]any)
	if daemon == nil || daemon["running"] != false {
		t.Errorf("daemon = %v, want running=false", m["daemon"])
	}
	lockPath := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "watch.lock.gen2")
	if _, err := os.Stat(lockPath); err == nil {
		t.Error("the status probe created the lock file — it must stay read-only")
	}
	// The state-dir paths ride the config the same way watch --status does.
	wt, _ := m["watcher"].(map[string]any)
	if wt == nil || wt["state_dir"] != filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "watch") {
		t.Errorf("watcher block = %v, want the state dir under the sandbox HOME", m["watcher"])
	}
	// Exactly one project row: the fixture, state NONE (no tmux server),
	// the marker's session name, not paused, and a rendered next action.
	projects, _ := m["projects"].([]any)
	if len(projects) != 1 {
		t.Fatalf("projects = %v, want exactly 1 row", m["projects"])
	}
	p, _ := projects[0].(map[string]any)
	if p == nil || p["project"] != proj || p["name"] != "demo" {
		t.Errorf("row = %v, want the fixture project", projects[0])
	}
	if p["state"] != "NONE" || p["paused"] != false {
		t.Errorf("state/paused = %v/%v, want NONE/false", p["state"], p["paused"])
	}
	if p["session"] != "ag-demo-12345678" {
		t.Errorf("session = %v, want the marker's name", p["session"])
	}
	if s, _ := p["next_action"].(string); s == "" {
		t.Errorf("next_action = %v, want a rendered decision", p["next_action"])
	}
	// The sanctioned --status write: ensureState created the state file.
	dir := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "watch")
	matches, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(matches) == 0 {
		t.Error("no state file was created — ensureState must run as under watch --status")
	}
}

func TestMCPToolStatusPaused(t *testing.T) {
	proj := mcpStatusFixture(t)
	if err := os.WriteFile(filepath.Join(proj, ".agenty-watch-pause"), []byte(""), 0o644); err != nil {
		t.Fatalf("write pause marker: %v", err)
	}
	out, err := mcpAgentyStatus()(nil)
	if err != nil {
		t.Fatalf("agenty_status: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	projects, _ := m["projects"].([]any)
	if len(projects) != 1 {
		t.Fatalf("projects = %v, want 1 row", m["projects"])
	}
	p, _ := projects[0].(map[string]any)
	if p["state"] != "PAUSED" || p["paused"] != true {
		t.Errorf("state/paused = %v/%v, want PAUSED/true", p["state"], p["paused"])
	}
	if p["next_action"] != "paused (pause file present)" {
		t.Errorf("next_action = %v, want the pause notice", p["next_action"])
	}
}

func TestMCPToolStatusDaemonRunning(t *testing.T) {
	mcpStatusFixture(t)
	// Hold the daemon's lock the way runDaemon does: an exclusive flock on
	// the lock file. The probe must read that as "a daemon is alive".
	lockPath := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "watch.lock.gen2")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("flock: %v", err)
	}
	out, err := mcpAgentyStatus()(nil)
	if err != nil {
		t.Fatalf("agenty_status: %v", err)
	}
	daemon, _ := out.(map[string]any)["daemon"].(map[string]any)
	if daemon == nil || daemon["running"] != true {
		t.Errorf("daemon = %v, want running=true under a held lock", out.(map[string]any)["daemon"])
	}
}

func TestMCPToolStatusUnusableStateDir(t *testing.T) {
	mcpStatusFixture(t)
	// The state dir path exists as a regular file → MkdirAll refuses → the
	// tool comes back as an error with a readable message (never a crash).
	stateRoot := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty")
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "watch"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("plant file: %v", err)
	}
	_, err := mcpAgentyStatus()(nil)
	if err == nil {
		t.Fatal("expected a tool error when the state dir is unusable")
	}
	if !strings.Contains(err.Error(), "state dir") {
		t.Errorf("error = %q, want it to name the state dir", err.Error())
	}
}

// ---------------------------------------------------------------------------
// skills / workflows reads over the catalog engine
// ---------------------------------------------------------------------------

// mcpCatalogFixture builds a catalog with both origins present: one shipped
// seed skill that stays shipped, one user skill, and a user file that
// OVERRIDES the seed by identity (the engine's override rule).
func mcpCatalogFixture(t *testing.T) *skillCatalog {
	t.Helper()
	sb := t.TempDir()
	userW := filepath.Join(sb, "user", "workflows")
	userS := filepath.Join(sb, "user", "skills")
	seedW := filepath.Join(sb, "seed", "workflows")
	seedS := filepath.Join(sb, "seed", "skills")
	skillsWrite(t, seedS, "onlyseed", "---\ndescription: A shipped seed skill\n---\nSeed body.\n")
	skillsWrite(t, seedS, "shared", "---\ndescription: Seed shared\n---\nSeed shared body.\n")
	skillsWrite(t, userS, "mine", "---\ndescription: My own skill\n---\nMine body.\n")
	skillsWrite(t, userS, "shared", "---\ndescription: User override of the seed\n---\nOverride body.\n")
	skillsWrite(t, userW, "alpha", "---\ndescription: Alpha workflow\nskills:\n  - base\n---\nALPHA BODY\n")
	skillsWrite(t, userS, "base", "BASE BODY\n")
	// seedW stays empty (never created — the engine treats a missing seed
	// dir as an empty catalog): every fixture entry lives in a user dir.
	return newSkillCatalog(userW, userS, seedW, seedS)
}

func TestMCPToolSkillsListOrigins(t *testing.T) {
	cat := mcpCatalogFixture(t)
	out, err := mcpSkillsList(cat)(nil)
	if err != nil {
		t.Fatalf("skills_list: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	skills, _ := m["skills"].([]any)
	// 4 entries: the fixture's three list subjects plus "base" — the skill
	// the alpha workflow attaches, which lives in the skills catalog like
	// any other and lists like one.
	if len(skills) != 4 {
		t.Fatalf("skills = %v, want 4 entries", m["skills"])
	}
	// Sorted by name; origins mark seed vs user; the user file that shares
	// the seed's identity overrides it and reads as user.
	want := []struct {
		name, origin, desc string
	}{
		{"base", "user", ""},
		{"mine", "user", "My own skill"},
		{"onlyseed", "shipped", "A shipped seed skill"},
		{"shared", "user", "User override of the seed"},
	}
	for i, w := range want {
		e, _ := skills[i].(map[string]any)
		if e == nil || e["name"] != w.name || e["origin"] != w.origin || e["description"] != w.desc {
			t.Errorf("entry %d = %v, want %s/%s/%q", i, skills[i], w.name, w.origin, w.desc)
		}
	}
	if problems, _ := m["problems"].([]any); len(problems) != 0 {
		t.Errorf("problems = %v, want none on a clean catalog", m["problems"])
	}
}

func TestMCPToolSkillsShow(t *testing.T) {
	cat := mcpCatalogFixture(t)
	h := mcpSkillsShow(cat)
	out, err := h(map[string]any{"name": "mine"})
	if err != nil {
		t.Fatalf("skills_show(mine): %v", err)
	}
	m, _ := out.(map[string]any)
	if m["name"] != "mine" || m["origin"] != "user" || m["description"] != "My own skill" {
		t.Errorf("show = %v, want the parsed entry's fields", out)
	}
	if m["body"] != "Mine body." || m["path"] == "" {
		t.Errorf("body/path = %v/%v, want the full markdown body and its file", m["body"], m["path"])
	}
	// Unknown names are tool errors with a readable message.
	if _, err := h(map[string]any{"name": "nope"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("skills_show(nope) err = %v, want a not-found tool error", err)
	}
	// A missing name argument is a tool error too.
	if _, err := h(map[string]any{}); err == nil {
		t.Error("skills_show without a name accepted")
	}
}

func TestMCPToolWorkflowsList(t *testing.T) {
	cat := mcpCatalogFixture(t)
	out, err := mcpWorkflowsList(cat)(nil)
	if err != nil {
		t.Fatalf("workflows_list: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	wfs, _ := m["workflows"].([]any)
	if len(wfs) != 1 {
		t.Fatalf("workflows = %v, want 1 entry", m["workflows"])
	}
	e, _ := wfs[0].(map[string]any)
	if e == nil || e["name"] != "alpha" || e["origin"] != "user" || e["description"] != "Alpha workflow" {
		t.Errorf("entry = %v, want alpha/user/Alpha workflow", wfs[0])
	}
	skl, _ := e["skills"].([]any)
	if len(skl) != 1 || skl[0] != "base" {
		t.Errorf("skills = %v, want [base]", e["skills"])
	}
}

func TestMCPToolWorkflowsShow(t *testing.T) {
	cat := mcpCatalogFixture(t)
	h := mcpWorkflowsShow(cat)
	out, err := h(map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatalf("workflows_show(alpha): %v", err)
	}
	m, _ := out.(map[string]any)
	if m["name"] != "alpha" || m["body"] != "ALPHA BODY" || m["origin"] != "user" {
		t.Errorf("show = %v, want the parsed workflow", out)
	}
	if _, err := h(map[string]any{"name": "nope"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("workflows_show(nope) err = %v, want a not-found tool error", err)
	}
}

func TestMCPToolWorkflowsCompose(t *testing.T) {
	cat := mcpCatalogFixture(t)
	h := mcpWorkflowsCompose(cat)
	out, err := h(map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatalf("workflows_compose(alpha): %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	prompt, _ := m["prompt"].(string)
	// The prompt is the engine's own compose — the exact bytes the spawn
	// path composes (catalog_prompt.go writes cat.Compose's text): the
	// workflow body plus its attachment, in the engine's order.
	engine, err := cat.Compose("alpha")
	if err != nil {
		t.Fatalf("engine compose: %v", err)
	}
	if prompt != engine {
		t.Errorf("prompt != engine compose:\n%q\n%q", prompt, engine)
	}
	if !strings.Contains(prompt, "ALPHA BODY") || !strings.Contains(prompt, "BASE BODY") {
		t.Errorf("prompt = %q, want both the workflow body and the attachment", prompt)
	}
	if m["workflow"] != "alpha" || m["origin"] != "user" {
		t.Errorf("meta = %v/%v, want alpha/user", m["workflow"], m["origin"])
	}
	// Acceptance: the output equals what `agenty workflows compose`
	// produces for the same input — the CLI face prints the same bytes
	// (plus its decorative count footer), so the tool's prompt must be a
	// prefix of the CLI text and carry the same rune count.
	cli, err := workflowsComposeText(cat, "alpha", false)
	if err != nil {
		t.Fatalf("cli compose: %v", err)
	}
	if !strings.HasPrefix(cli, prompt) {
		t.Errorf("CLI output does not start with the tool's prompt:\n%q", cli)
	}
	if n, _ := m["chars"].(float64); int(n) != len([]rune(prompt)) {
		t.Errorf("chars = %v, want %d", m["chars"], len([]rune(prompt)))
	}
	// Unknown workflows are tool errors with a readable message.
	if _, err := h(map[string]any{"name": "nope"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("workflows_compose(nope) err = %v, want a not-found tool error", err)
	}
}

// ---------------------------------------------------------------------------
// the registry surface
// ---------------------------------------------------------------------------

func TestMCPToolRegistrySurface(t *testing.T) {
	reg, err := mcpDefaultRegistry()
	if err != nil {
		t.Fatalf("mcpDefaultRegistry: %v", err)
	}
	list := reg.list()
	// The full v1 surface: LOCA-192's six observability/catalog reads,
	// LOCA-193's seven flow-authoring tools and LOCA-259's three NVD
	// vulnerability-layer tools — the pin grows with every outcome that
	// lands a tool, and nothing else may ride along.
	wantNames := []string{
		"agenty_status",
		"flows_compile",
		"flows_delete",
		"flows_export",
		"flows_list",
		"flows_save",
		"flows_show",
		"nvd_corpus_status",
		"nvd_cve_lookup",
		"nvd_dependency_check",
		"skills_list",
		"skills_show",
		"workflows_compose",
		"workflows_list",
		"workflows_new",
		"workflows_show",
	}
	if len(list) != len(wantNames) {
		t.Fatalf("registry holds %d tools (%v), want exactly the %d v1 tools",
			len(list), toolNames(list), len(wantNames))
	}
	for i, w := range wantNames {
		e := list[i]
		if e.Name != w {
			t.Errorf("tool %d = %q, want %q (list is sorted)", i, e.Name, w)
			continue
		}
		if e.Description == "" || e.InputSchema == nil || e.Handler == nil {
			t.Errorf("tool %q: description/schema/handler incomplete", e.Name)
		}
	}
	// The name-taking tools publish the name argument; the no-arg tools
	// publish an empty property set (tools/list carries input schemas).
	for _, named := range []string{"skills_show", "workflows_show", "workflows_compose",
		"flows_show", "flows_delete", "flows_compile", "flows_export"} {
		e, _ := reg.get(named)
		req, _ := e.InputSchema["required"].([]any)
		if len(req) != 1 || req[0] != "name" {
			t.Errorf("%q input schema required = %v, want [name]", named, e.InputSchema["required"])
		}
	}
	// The two multi-argument tools publish exactly their arguments, and
	// flows_save's scope is the two-scope enum (the tools/list contract).
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"flows_save", []string{"name", "graph"}},
		{"workflows_new", []string{"name", "markdown"}},
	} {
		e, _ := reg.get(tc.name)
		req, _ := e.InputSchema["required"].([]any)
		if len(req) != len(tc.want) {
			t.Errorf("%q input schema required = %v, want %v", tc.name, e.InputSchema["required"], tc.want)
			continue
		}
		for i, w := range tc.want {
			if req[i] != w {
				t.Errorf("%q input schema required = %v, want %v", tc.name, e.InputSchema["required"], tc.want)
				break
			}
		}
	}
	save, _ := reg.get("flows_save")
	props, _ := save.InputSchema["properties"].(map[string]any)
	scope, _ := props["scope"].(map[string]any)
	enum, _ := scope["enum"].([]string) // the schema is the Go value tools/list marshals
	if len(enum) != 2 || enum[0] != FlowScopeProject || enum[1] != FlowScopeGlobal {
		t.Errorf("flows_save scope enum = %v, want [project global]", scope["enum"])
	}
}

func toolNames(list []mcpTool) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}
