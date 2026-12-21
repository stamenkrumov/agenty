package main

// LOCA-180 — unit tests for the standalone builder face: the flag parse,
// the settings precedence, the screen + asset routes and the API's
// round-trip against the builder core (save → load → compile, the task's
// acceptance criterion 4), with the refusals pinned next to them. The
// SIGTERM/SIGINT stop cases and the background session ride in
// tests/builder.sh (the panel suite's stop_case precedent — an in-process
// test cannot exercise the signal loop or the detached child).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// sandboxFlows points the builder core's two flow scopes and the compiled-
// workflow target at throwaway dirs, so a test never touches the repo's or
// the machine's real catalog.
func sandboxFlows(t *testing.T) (projDir, globDir, wfDir string) {
	t.Helper()
	base := t.TempDir()
	projDir = filepath.Join(base, "flows-proj")
	globDir = filepath.Join(base, "flows-global")
	wfDir = filepath.Join(base, "workflows")
	t.Setenv("AGENTY_FLOWS_DIR", projDir)
	t.Setenv("AGENTY_FLOWS_GLOBAL_DIR", globDir)
	t.Setenv("AGENTY_WORKFLOWS_DIR", wfDir)
	return projDir, globDir, wfDir
}

func newTestBuilder(t *testing.T) *httptest.Server {
	t.Helper()
	b := &builderServer{port: 8422, bind: "127.0.0.1"}
	srv := httptest.NewServer(b.routes())
	t.Cleanup(srv.Close)
	return srv
}

// apiCall is the test's HTTP client: method + path + optional JSON body,
// always carrying the mutation discipline's Content-Type (the validate and
// compile routes are json-guarded even with an empty body). It returns the
// status and the decoded JSON body (a non-JSON body comes back raw in
// "raw"). The 415 refusal is pinned with its own hand-built request.
func apiCall(t *testing.T, srv *httptest.Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		out["raw"] = string(raw)
	}
	return res.StatusCode, out
}

// ---------------------------------------------------------------- flags

func TestBuilderParseFlags(t *testing.T) {
	cases := []struct {
		args  []string
		want  builderCliFlags
		isErr bool
	}{
		{nil, builderCliFlags{}, false},
		{[]string{"--no-browser"}, builderCliFlags{noBrowser: true}, false},
		{[]string{"-d"}, builderCliFlags{detached: true}, false},
		{[]string{"--detach"}, builderCliFlags{detached: true}, false},
		{[]string{builderServeBgMarker}, builderCliFlags{serveBg: true}, false},
		{[]string{"--port", "9000"}, builderCliFlags{port: 9000}, false},
		{[]string{"--bind", "192.168.1.50"}, builderCliFlags{bind: "192.168.1.50"}, false},
		{[]string{"--bind", "localhost"}, builderCliFlags{bind: "localhost"}, false},
		{[]string{"-d", "--no-browser", "--port", "8423"}, builderCliFlags{detached: true, noBrowser: true, port: 8423}, false},
		// refusals
		{[]string{"--port"}, builderCliFlags{}, true},
		{[]string{"--port", "abc"}, builderCliFlags{}, true},
		{[]string{"--port", "0"}, builderCliFlags{}, true},
		{[]string{"--port", "70000"}, builderCliFlags{}, true},
		{[]string{"--bind"}, builderCliFlags{}, true},
		{[]string{"--bind", "not-an-ip"}, builderCliFlags{}, true},
		{[]string{"--bind", "--no-browser"}, builderCliFlags{}, true},
		{[]string{"--bogus"}, builderCliFlags{}, true},
		{[]string{"stop"}, builderCliFlags{}, true}, // `stop` is a command, parsed before the flags
	}
	for _, tc := range cases {
		got, err := parseBuilderFlags(tc.args)
		if (err != nil) != tc.isErr {
			t.Errorf("parseBuilderFlags(%v): err = %v, want err=%v", tc.args, err, tc.isErr)
			continue
		}
		if !tc.isErr && got != tc.want {
			t.Errorf("parseBuilderFlags(%v) = %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

// ------------------------------------------------------------- settings

func TestBuilderSettingsPrecedence(t *testing.T) {
	dir := t.TempDir()

	// The defaults: 8422 on loopback, never a network bind by default.
	// (An empty BUILDER_PORT reads as unset — the resolver's contract.)
	t.Setenv("BUILDER_PORT", "")
	s, err := resolveBuilderSettings(dir)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if s.port != 8422 || s.bind != "127.0.0.1" || s.source != "default" {
		t.Errorf("defaults = %+v, want 8422/127.0.0.1/default", s)
	}

	// The environment.
	t.Setenv("BUILDER_PORT", "9100")
	s, _ = resolveBuilderSettings(dir)
	if s.port != 9100 || s.source != "env" {
		t.Errorf("env = %+v, want port 9100 from env", s)
	}

	// builder.conf wins over the environment (the panel.conf contract).
	if err := os.WriteFile(filepath.Join(dir, "builder.conf"),
		[]byte("# seeded\nBUILDER_PORT=9200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ = resolveBuilderSettings(dir)
	if s.port != 9200 || s.source != "builder.conf" {
		t.Errorf("conf = %+v, want port 9200 from builder.conf", s)
	}

	// A garbage value keeps the previous one — it never crashes the start.
	// The environment is cleared first so "the previous one" is the default.
	t.Setenv("BUILDER_PORT", "")
	if err := os.WriteFile(filepath.Join(dir, "builder.conf"),
		[]byte("BUILDER_PORT=not-a-port\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ = resolveBuilderSettings(dir)
	if s.port != 8422 || s.source != "default" {
		t.Errorf("garbage conf = %+v, want the 8422 default kept", s)
	}

	// The bind is not a knob: the resolved bind is loopback unless --bind
	// overrides it at runtime (plan §3.5: a network bind is an explicit
	// opt-in flag, never the default).
	if s.bind != "127.0.0.1" {
		t.Errorf("resolved bind = %q, want loopback", s.bind)
	}
}

// ------------------------------------------------------------ the screen

func TestBuilderScreenServed(t *testing.T) {
	srv := newTestBuilder(t)

	res, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / content-type = %q, want text/html", ct)
	}
	raw, _ := io.ReadAll(res.Body)
	body := string(raw)
	for _, want := range []string{"agenty builder", "/builder/app.css", "/builder/app.js", "Compile"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}
	// The builder-only screen carries no framework navigation (plan §3.5).
	if strings.Contains(body, "data-screen=") || strings.Contains(body, "/ui/app.js") {
		t.Error("the builder screen must not carry the panel/ui shell")
	}

	for _, tc := range []struct{ path, ctype, contains string }{
		{"/builder/app.css", "text/css", "--color-accent"},
		{"/builder/app.js", "application/javascript", "boot"},
	} {
		res, err := srv.Client().Get(srv.URL + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", tc.path, res.StatusCode)
			continue
		}
		if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, tc.ctype) {
			t.Errorf("GET %s content-type = %q, want %q", tc.path, ct, tc.ctype)
		}
		if !strings.Contains(string(raw), tc.contains) {
			t.Errorf("GET %s body missing %q", tc.path, tc.contains)
		}
	}

	if code, _ := apiCall(t, srv, "GET", "/nope", ""); code != http.StatusNotFound {
		t.Errorf("GET /nope = %d, want 404", code)
	}
}

// ------------------------------------------------------- skills for the
// step inspector (LOCA-181): the builder face exposes the skills catalog
// read-only so the inspector can offer real attachments. The list is the
// engine's own lookup (the same one the panel and the CLI use), names in
// order with each entry's description; a missing catalog is an empty list,
// not an error — the inspector degrades to a note.
func TestBuilderSkillsList(t *testing.T) {
	sandboxFlows(t)
	skillsDir := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(skillsDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("zeta.md", "---\nname: zeta\ndescription: second skill\n---\n\nBody of zeta.\n")
	write("alpha.md", "---\nname: alpha\ndescription: first skill\n---\n\nBody of alpha.\n")
	t.Setenv("AGENTY_SKILLS_DIR", skillsDir)

	srv := newTestBuilder(t)
	code, body := apiCall(t, srv, "GET", "/api/skills", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/skills = %d (%v), want 200", code, body)
	}
	list, ok := body["skills"].([]any)
	if !ok {
		t.Fatalf("GET /api/skills body = %v, want a skills list", body)
	}
	if len(list) != 2 {
		t.Fatalf("skills list = %v, want the two sandbox skills", list)
	}
	first, ok := list[0].(map[string]any)
	if !ok || first["name"] != "alpha" || first["description"] != "first skill" {
		t.Errorf("first skill = %v, want alpha with its description (names in order)", list[0])
	}
}

func TestBuilderSkillsListEmpty(t *testing.T) {
	sandboxFlows(t)
	t.Setenv("AGENTY_SKILLS_DIR", filepath.Join(t.TempDir(), "nowhere"))
	srv := newTestBuilder(t)
	code, body := apiCall(t, srv, "GET", "/api/skills", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/skills = %d (%v), want 200", code, body)
	}
	if list, ok := body["skills"].([]any); !ok || len(list) != 0 {
		t.Errorf("skills list = %v, want an empty list", body["skills"])
	}
}

func TestBuilderHealth(t *testing.T) {
	srv := newTestBuilder(t)
	code, body := apiCall(t, srv, "GET", "/api/health", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/health = %d, want 200", code)
	}
	if body["status"] != "ok" {
		t.Errorf("health status = %v, want ok", body["status"])
	}
	if body["port"] != float64(8422) {
		t.Errorf("health port = %v, want 8422", body["port"])
	}
}

// ------------------------------------------------- the API round-trip

const rtFlowDoc = `{"schema":"agenty.flow/v1","name":"rt","description":"round trip",` +
	`"nodes":[` +
	`{"id":"n1","type":"start","x":0,"y":0},` +
	`{"id":"n3","type":"step","title":"Do the thing","body":"Do the thing carefully","x":200,"y":0},` +
	`{"id":"n2","type":"end","x":400,"y":0}],` +
	`"edges":[{"from":"n1","to":"n3"},{"from":"n3","to":"n2"}]}`

// TestBuilderAPIRoundTrip is the task's acceptance criterion 4 end to end
// over HTTP: new → load → save → load (the save landed) → validate →
// compile (the compiled workflow really is on disk) → delete → 404.
func TestBuilderAPIRoundTrip(t *testing.T) {
	projDir, _, wfDir := sandboxFlows(t)
	srv := newTestBuilder(t)

	// new — the starter skeleton, project scope by default.
	code, body := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt"}`)
	if code != http.StatusCreated {
		t.Fatalf("POST /api/flows = %d (%v), want 201", code, body)
	}
	if body["scope"] != "project" {
		t.Errorf("new scope = %v, want project", body["scope"])
	}
	if _, err := os.Stat(filepath.Join(projDir, "rt.json")); err != nil {
		t.Fatalf("starter not written: %v", err)
	}

	// load — the starter is there, two blocks, clean.
	code, body = apiCall(t, srv, "GET", "/api/flows/rt", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/flows/rt = %d (%v), want 200", code, body)
	}
	flow := body["flow"].(map[string]any)
	if len(flow["nodes"].([]any)) != 2 || body["scope"] != "project" {
		t.Fatalf("loaded flow = %v, want the 2-node starter in project scope", flow)
	}

	// save — the real graph over the starter.
	code, body = apiCall(t, srv, "PUT", "/api/flows/rt", rtFlowDoc)
	if code != http.StatusOK {
		t.Fatalf("PUT /api/flows/rt = %d (%v), want 200", code, body)
	}
	if body["saved"] != true {
		t.Errorf("PUT body = %v, want saved=true", body)
	}

	// load again — the save landed on disk.
	code, body = apiCall(t, srv, "GET", "/api/flows/rt", "")
	if code != http.StatusOK {
		t.Fatalf("GET after PUT = %d (%v), want 200", code, body)
	}
	flow = body["flow"].(map[string]any)
	nodes := flow["nodes"].([]any)
	if len(nodes) != 3 {
		t.Fatalf("reloaded flow has %d nodes, want 3 — the save did not land", len(nodes))
	}

	// validate — the saved graph is clean.
	code, body = apiCall(t, srv, "POST", "/api/flows/rt/validate", "")
	if code != http.StatusOK {
		t.Fatalf("POST validate = %d (%v), want 200", code, body)
	}
	if body["clean"] != true {
		t.Errorf("validate clean = %v, want true", body["clean"])
	}

	// compile — the workflow really lands in the user catalog.
	code, body = apiCall(t, srv, "POST", "/api/flows/rt/compile", "")
	if code != http.StatusOK {
		t.Fatalf("POST compile = %d (%v), want 200", code, body)
	}
	text, _ := body["text"].(string)
	if !strings.Contains(text, "Do the thing carefully") {
		t.Errorf("compiled text missing the step body:\n%s", text)
	}
	wfPath, _ := body["path"].(string)
	if wfPath != filepath.Join(wfDir, "rt.md") {
		t.Errorf("compiled path = %q, want %q", wfPath, filepath.Join(wfDir, "rt.md"))
	}
	if raw, err := os.ReadFile(wfPath); err != nil {
		t.Errorf("compiled workflow not on disk: %v", err)
	} else if !strings.Contains(string(raw), "Do the thing carefully") {
		t.Error("compiled workflow on disk missing the step body")
	}

	// the list sees it, with the summary the faces render.
	code, body = apiCall(t, srv, "GET", "/api/flows", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/flows = %d, want 200", code)
	}
	rows, _ := body["flows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("list has %d rows, want 1", len(rows))
	}
	row := rows[0].(map[string]any)
	if row["name"] != "rt" || row["scope"] != "project" || row["blocks"] != float64(3) {
		t.Errorf("list row = %v, want rt/project/3 blocks", row)
	}

	// delete — gone, and the list and the get agree.
	code, body = apiCall(t, srv, "DELETE", "/api/flows/rt", "")
	if code != http.StatusOK {
		t.Fatalf("DELETE = %d (%v), want 200", code, body)
	}
	if _, err := os.Stat(filepath.Join(projDir, "rt.json")); !os.IsNotExist(err) {
		t.Errorf("flow file survived the delete: %v", err)
	}
	if code, _ := apiCall(t, srv, "GET", "/api/flows/rt", ""); code != http.StatusNotFound {
		t.Errorf("GET after delete = %d, want 404", code)
	}
	// The compiled workflow is a catalog file — delete leaves it alone.
	if _, err := os.Stat(wfPath); err != nil {
		t.Errorf("delete removed the compiled workflow: %v", err)
	}
}

// TestBuilderAPIScopes pins the scope handling: an explicit scope writes
// and reads that scope, a bare get resolves project-first, and the two
// scopes keep the same name as separate entries (the catalog's identity
// rule, the core's contract).
func TestBuilderAPIScopes(t *testing.T) {
	projDir, globDir, _ := sandboxFlows(t)
	srv := newTestBuilder(t)

	// The same name in both scopes — the project copy through the default
	// scope, the global copy through the scope param.
	code, body := apiCall(t, srv, "PUT", "/api/flows/rt", rtFlowDoc)
	if code != http.StatusOK {
		t.Fatalf("PUT project = %d (%v)", code, body)
	}
	code, body = apiCall(t, srv, "PUT", "/api/flows/rt?scope=global",
		strings.Replace(rtFlowDoc, `"round trip"`, `"global copy"`, 1))
	if code != http.StatusOK {
		t.Fatalf("PUT global = %d (%v)", code, body)
	}

	// A bare get resolves the project scope first.
	code, body = apiCall(t, srv, "GET", "/api/flows/rt", "")
	if code != http.StatusOK || body["scope"] != "project" {
		t.Fatalf("bare get = %d (%v), want the project scope", code, body)
	}
	// The scoped get reaches the global copy.
	code, body = apiCall(t, srv, "GET", "/api/flows/rt?scope=global", "")
	if code != http.StatusOK || body["scope"] != "global" {
		t.Fatalf("global get = %d (%v), want the global scope", code, body)
	}
	flow := body["flow"].(map[string]any)
	if flow["description"] != "global copy" {
		t.Errorf("global flow description = %v, want 'global copy'", flow["description"])
	}
	// The list shows both, project first.
	code, body = apiCall(t, srv, "GET", "/api/flows", "")
	rows, _ := body["flows"].([]any)
	if code != http.StatusOK || len(rows) != 2 ||
		rows[0].(map[string]any)["scope"] != "project" ||
		rows[1].(map[string]any)["scope"] != "global" {
		t.Errorf("list = %d rows %v, want project then global", len(rows), rows)
	}
	// A scoped delete removes only that scope's copy.
	if code, _ := apiCall(t, srv, "DELETE", "/api/flows/rt?scope=global", ""); code != http.StatusOK {
		t.Fatalf("scoped delete = %d", code)
	}
	if _, err := os.Stat(filepath.Join(globDir, "rt.json")); !os.IsNotExist(err) {
		t.Errorf("global copy survived the scoped delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projDir, "rt.json")); err != nil {
		t.Errorf("project copy was removed by the scoped delete: %v", err)
	}
}

// --------------------------------------------------------- the refusals

func TestBuilderAPIRefusals(t *testing.T) {
	sandboxFlows(t)
	srv := newTestBuilder(t)

	// A mutation without the JSON content type is refused (the panel's
	// cross-site-form-post discipline).
	req, _ := http.NewRequest("PUT", srv.URL+"/api/flows/rt", strings.NewReader(rtFlowDoc))
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("PUT without content type = %d, want 415", res.StatusCode)
	}

	// An unknown scope, an unknown flow, a name mismatch, a broken document
	// and a name the core refuses are all refusals, never silent writes.
	if code, _ := apiCall(t, srv, "PUT", "/api/flows/rt?scope=bogus", rtFlowDoc); code != http.StatusBadRequest {
		t.Errorf("PUT bogus scope = %d, want 400", code)
	}
	if code, _ := apiCall(t, srv, "GET", "/api/flows/nope", ""); code != http.StatusNotFound {
		t.Errorf("GET unknown = %d, want 404", code)
	}
	if code, _ := apiCall(t, srv, "DELETE", "/api/flows/nope", ""); code != http.StatusNotFound {
		t.Errorf("DELETE unknown = %d, want 404", code)
	}
	mismatch := strings.Replace(rtFlowDoc, `"name":"rt"`, `"name":"other"`, 1)
	if code, body := apiCall(t, srv, "PUT", "/api/flows/rt", mismatch); code != http.StatusBadRequest {
		t.Errorf("PUT name mismatch = %d (%v), want 400", code, body)
	}
	if code, _ := apiCall(t, srv, "PUT", "/api/flows/rt", `{"schema":"agenty.flow/v1"`); code != http.StatusBadRequest {
		t.Error("PUT truncated JSON = wrong, want 400")
	}
	wrongSchema := strings.Replace(rtFlowDoc, FlowSchemaV1, "agenty.flow/v0", 1)
	if code, _ := apiCall(t, srv, "PUT", "/api/flows/rt", wrongSchema); code != http.StatusBadRequest {
		t.Error("PUT wrong schema = wrong, want 400")
	}
	// Names the core refuses: the .json suffix and a leading dash — both
	// path-safe to send, both must come back 400, never a write.
	if code, _ := apiCall(t, srv, "GET", "/api/flows/x.json", ""); code != http.StatusBadRequest {
		t.Errorf("GET x.json = %d, want 400", code)
	}
	if code, _ := apiCall(t, srv, "GET", "/api/flows/-x", ""); code != http.StatusBadRequest {
		t.Errorf("GET -x = %d, want 400", code)
	}
	// A second `new` on the same name is a conflict, not an overwrite.
	if code, _ := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt"}`); code != http.StatusCreated {
		t.Fatalf("first new = %d", code)
	}
	if code, body := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt"}`); code != http.StatusConflict {
		t.Errorf("second new = %d (%v), want 409", code, body)
	}
	// A new with a bad name or scope is a refusal.
	if code, _ := apiCall(t, srv, "POST", "/api/flows", `{"name":""}`); code != http.StatusBadRequest {
		t.Errorf("new empty name = %d, want 400", code)
	}
	if code, _ := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt2","scope":"bogus"}`); code != http.StatusBadRequest {
		t.Errorf("new bogus scope = %d, want 400", code)
	}
}

// TestBuilderCompileRefusesInvalid pins the compile's refusal: a graph with
// findings is a 400 naming them — the core never compiles an invalid graph,
// and the API keeps that contract.
func TestBuilderCompileRefusesInvalid(t *testing.T) {
	sandboxFlows(t)
	srv := newTestBuilder(t)

	broken := `{"schema":"agenty.flow/v1","name":"broken",` +
		`"nodes":[{"id":"n1","type":"step","title":"Orphan step","x":0,"y":0}],` +
		`"edges":[]}`
	if code, _ := apiCall(t, srv, "PUT", "/api/flows/broken", broken); code != http.StatusOK {
		t.Fatalf("PUT broken = %d", code)
	}
	code, body := apiCall(t, srv, "POST", "/api/flows/broken/validate", "")
	if code != http.StatusOK || body["clean"] == true {
		t.Fatalf("validate broken = %d (%v), want not clean", code, body)
	}
	findings, _ := body["findings"].([]any)
	if len(findings) == 0 {
		t.Fatal("validate broken returned no findings")
	}
	code, body = apiCall(t, srv, "POST", "/api/flows/broken/compile", "")
	if code != http.StatusBadRequest {
		t.Errorf("compile broken = %d (%v), want 400", code, body)
	}
	errText, _ := body["error"].(string)
	if !strings.Contains(errText, "missing-start") {
		t.Errorf("compile error = %q, want it to name the finding", errText)
	}
}

// ------------------------------------------------- the background record

// TestBuilderRunningSession pins the pid record's identity gate: a dead pid
// and a foreign live pid (this test process — alive, but carrying no
// background marker) both read as "no session" and leave the record cleaned,
// so `agenty builder stop` can never signal a reused pid.
func TestBuilderRunningSession(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "builder.pid")

	// No record at all.
	files := builderBgFiles{dir: dir, pidFile: pidFile, logFile: filepath.Join(dir, "builder.log")}
	if pid := builderRunningSession(files); pid != 0 {
		t.Errorf("no record = %d, want 0", pid)
	}

	// A dead pid: above the kernel's pid space, signal 0 cannot reach it.
	if err := os.WriteFile(pidFile, []byte("999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if pid := builderRunningSession(files); pid != 0 {
		t.Errorf("dead pid = %d, want 0", pid)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Error("stale record survived the cleanup")
	}

	// A foreign live pid: this very process — alive, but its cmdline carries
	// no builder marker, so it is never treated as a session.
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	if pid := builderRunningSession(files); pid != 0 {
		t.Errorf("foreign pid = %d, want 0", pid)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Error("foreign record survived the cleanup")
	}
}

// ------------------------------------------------ the web UI's bundle export

// apiRaw is the bundle client: like apiCall but it returns the raw body —
// the bundle IS the downloaded file (LOCA-186), so its byte shape is what
// the pin checks, not a decoded map.
func apiRaw(t *testing.T, srv *httptest.Server, method, path, body string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

// checkExportBundle pins the envelope both export faces stamp (LOCA-186,
// the LOCA-183 bundle shape): the format marker, the kind, the name, a UTC
// RFC3339 timestamp, the framework version and the whole graph under
// "item" — and the bytes must be exactly what `agenty flows import` takes
// (the acceptance criterion: a browser-exported file imports with the CLI
// verb, the refusal this task exists to remove).
func checkExportBundle(t *testing.T, raw []byte, wantName string) {
	t.Helper()
	var head map[string]json.RawMessage
	if err := json.Unmarshal(raw, &head); err != nil {
		t.Fatalf("export payload is not JSON: %v", err)
	}
	for key, want := range map[string]string{
		"bundle":    exportBundleFormat,
		"kind":      exportKindFlow,
		"name":      wantName,
		"framework": frameworkVersion,
	} {
		var got string
		if err := json.Unmarshal(head[key], &got); err != nil || got != want {
			t.Fatalf("bundle %s = %q (raw %s), want %q", key, got, head[key], want)
		}
	}
	var exported string
	if err := json.Unmarshal(head["exported"], &exported); err != nil {
		t.Fatalf("exported is not a string: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, exported); err != nil {
		t.Fatalf("exported %q is not RFC3339: %v", exported, err)
	}
	var item Flow
	if err := json.Unmarshal(head["item"], &item); err != nil {
		t.Fatalf("item is not a flow: %v", err)
	}
	if item.Schema != FlowSchemaV1 || len(item.Nodes) == 0 {
		t.Fatalf("item is not the whole graph: %+v", item)
	}
	// The criterion's pin: the import core takes the payload back without
	// a complaint — the file `agenty flows import` accepts is the file the
	// web UI hands over.
	if _, err := flowsImportCore(raw, FlowScopeGlobal); err != nil {
		t.Fatalf("agenty flows import refuses the web-UI payload: %v", err)
	}
}

// TestExportShareWebUIBundleDownload pins the list row's export button:
// GET /api/flows/<name>?bundle=1 answers with the agenty.export/v1 bundle
// of the saved flow — the downloaded file imports with the CLI verb — and
// the flag-less default is still the raw document the editor loads.
func TestExportShareWebUIBundleDownload(t *testing.T) {
	sandboxFlows(t)
	srv := newTestBuilder(t)

	code, _ := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt"}`)
	if code != http.StatusCreated {
		t.Fatalf("POST /api/flows = %d, want 201", code)
	}

	code, raw := apiRaw(t, srv, "GET", "/api/flows/rt?bundle=1", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/flows/rt?bundle=1 = %d (%s), want 200", code, raw)
	}
	checkExportBundle(t, raw, "rt")

	// The default face is untouched: without the flag the response still
	// carries the raw document and no bundle key (the editor's load path).
	code, body := apiCall(t, srv, "GET", "/api/flows/rt", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/flows/rt = %d (%v), want 200", code, body)
	}
	if _, has := body["bundle"]; has {
		t.Errorf("GET without ?bundle=1 carries a bundle key: %v", body)
	}
	if body["flow"] == nil {
		t.Error("GET without ?bundle=1 lost the flow document")
	}
}

// TestExportShareWebUIBundleExport pins the editor's export button:
// POST /api/flows/<name>/export answers with the bundle of the document
// in the body — the editor's in-memory state, unsaved edits included —
// graph-faithful under "item", and the refusals keep a broken or
// mislabelled bundle from ever shipping.
func TestExportShareWebUIBundleExport(t *testing.T) {
	sandboxFlows(t)
	srv := newTestBuilder(t)

	code, _ := apiCall(t, srv, "POST", "/api/flows", `{"name":"rt"}`)
	if code != http.StatusCreated {
		t.Fatalf("POST /api/flows = %d, want 201", code)
	}

	code, raw := apiRaw(t, srv, "POST", "/api/flows/rt/export", rtFlowDoc)
	if code != http.StatusOK {
		t.Fatalf("POST /api/flows/rt/export = %d (%s), want 200", code, raw)
	}
	checkExportBundle(t, raw, "rt")

	// The item is the document as given — through the parser, so the empty
	// slices and maps of a parsed graph compare equal to the round-trip
	// (the export_cli_test.go discipline).
	var head map[string]json.RawMessage
	if err := json.Unmarshal(raw, &head); err != nil {
		t.Fatalf("bundle is not JSON: %v", err)
	}
	want, err := ParseFlow([]byte(rtFlowDoc))
	if err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	var got Flow
	if err := json.Unmarshal(head["item"], &got); err != nil {
		t.Fatalf("item is not a flow: %v", err)
	}
	if !reflect.DeepEqual(&got, want) {
		t.Fatalf("bundle item is not the document as given:\n%+v\n%+v", &got, want)
	}

	// Refusals: a document that does not parse, and one whose name does
	// not match the route's — neither ships a bundle.
	if code, _ := apiRaw(t, srv, "POST", "/api/flows/rt/export", `{"schema":"agenty.flow/v1"`); code != http.StatusBadRequest {
		t.Errorf("export of an unparseable document = %d, want 400", code)
	}
	mismatch := strings.Replace(rtFlowDoc, `"name":"rt"`, `"name":"other"`, 1)
	if code, _ := apiRaw(t, srv, "POST", "/api/flows/rt/export", mismatch); code != http.StatusBadRequest {
		t.Errorf("export with a mismatched name = %d, want 400", code)
	}
	// The export route is guarded like every mutation face: no JSON content
	// type, no bundle.
	req, _ := http.NewRequest("POST", srv.URL+"/api/flows/rt/export", strings.NewReader(rtFlowDoc))
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("POST /export without content type = %d, want 415", res.StatusCode)
	}
}
