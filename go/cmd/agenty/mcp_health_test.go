package main

// LOCA-257 — the MCP health pass: a bounded health check over the session's
// effective MCP config at spawn. A declared server that cannot start (stdio:
// missing command or a failed initialize handshake; http: an endpoint that
// does not answer) is flagged to the user — never silently, never as a spawn
// abort — and filed into the audit findings store so the flag has a durable
// record. The same pass reports the registrations --strict-mcp-config hides
// from the session (the agent's registration file and the project's
// .mcp.json), so the two registration worlds stop being invisible to each
// other.
//
// Fixture configs and fixture servers only, hermetic by construction: every
// server is a throwaway script in a temp dir (no network, no live daemon),
// the only endpoint probe is against 127.0.0.1 (a closed port for the
// unreachable case, an httptest server for the answering case), and the
// audit store is a throwaway HOME. The same style as wrapper_mcpmerge_test.go.

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpHealthFixture writes a config file with the given servers JSON and
// returns its path. The servers object is the mcpServers map verbatim.
func mcpHealthFixture(t *testing.T, serversJSON string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp-keep.json")
	body := `{"mcpServers": ` + serversJSON + `}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// mcpHealthScript writes an executable fixture script and returns its path.
func mcpHealthScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A stdio server whose command does not exist is flagged with the command
// named and the config path in the fix — and the pass keeps going for the
// rest (the missing-bare-name and the missing-path shapes both land).
func TestMcpHealthStdioMissingCommand(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "no-such-server.py")
	cfg := mcpHealthFixture(t,
		`{"pathsrv": {"command": "`+missingPath+`", "args": []},
		  "binsrv": {"command": "definitely-not-a-real-command-xyz", "args": []}}`)
	rep := mcpHealthPass(cfg, "", "")
	if len(rep.Issues) != 2 {
		t.Fatalf("want 2 issues, got %d: %+v", len(rep.Issues), rep.Issues)
	}
	byName := map[string]mcpHealthIssue{}
	for _, iss := range rep.Issues {
		byName[iss.Name] = iss
	}
	p, ok := byName["pathsrv"]
	if !ok || !strings.Contains(p.Reason, "command not found") || !strings.Contains(p.Reason, missingPath) {
		t.Fatalf("pathsrv issue wrong: %+v", p)
	}
	if !strings.Contains(p.Fix, cfg) {
		t.Fatalf("fix must name the config: %+v", p)
	}
	b, ok := byName["binsrv"]
	if !ok || !strings.Contains(b.Reason, "command not found") {
		t.Fatalf("binsrv issue wrong: %+v", b)
	}
}

// A stdio server that exists but does not speak MCP is flagged; a server
// that completes the initialize handshake is not. The healthy fixture reads
// one line and answers with a valid JSON-RPC result; the silent fixture
// exits without answering; the missing-script fixture (sh + a gone script)
// carries the child's own stderr line into the reason.
func TestMcpHealthStdioHandshake(t *testing.T) {
	healthy := mcpHealthScript(t,
		`IFS= read -r line`+"\n"+
			`printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"fake","version":"1"}}}'`)
	silent := mcpHealthScript(t, `exit 0`)
	goneScript := filepath.Join(t.TempDir(), "no-such-script.py")
	cfg := mcpHealthFixture(t,
		`{"ok": {"command": "`+healthy+`", "args": []},
		  "quiet": {"command": "`+silent+`", "args": []},
		  "gone": {"command": "sh", "args": ["`+goneScript+`"]}}`)
	rep := mcpHealthPass(cfg, "", "")
	if len(rep.Issues) != 2 {
		t.Fatalf("want 2 issues (quiet, gone), got %d: %+v", len(rep.Issues), rep.Issues)
	}
	byName := map[string]mcpHealthIssue{}
	for _, iss := range rep.Issues {
		byName[iss.Name] = iss
	}
	if _, ok := byName["ok"]; ok {
		t.Fatalf("the healthy server must not be flagged: %+v", rep.Issues)
	}
	q := byName["quiet"]
	if !strings.HasPrefix(q.Reason, "did not complete the initialize handshake") {
		t.Fatalf("quiet reason wrong: %q", q.Reason)
	}
	g := byName["gone"]
	if !strings.HasPrefix(g.Reason, "did not complete the initialize handshake") {
		t.Fatalf("gone reason wrong: %q", g.Reason)
	}
	// The child's own stderr is the useful half of the reason — sh says it
	// cannot open the gone script.
	if !strings.Contains(g.Reason, goneScript) {
		t.Fatalf("gone reason must carry the child's stderr (the script path): %q", g.Reason)
	}
}

// An http server whose endpoint does not answer is flagged the same way; an
// endpoint that answers (any HTTP response — the httptest default handler's
// 404 proves liveness) is not.
func TestMcpHealthHTTP(t *testing.T) {
	srv := httptest.NewServer(nil) // 127.0.0.1, hermetic
	defer srv.Close()
	cfg := mcpHealthFixture(t,
		`{"dead": {"type": "http", "url": "http://127.0.0.1:1/mcp"},
		  "live": {"type": "http", "url": "`+srv.URL+`/mcp"}}`)
	rep := mcpHealthPass(cfg, "", "")
	if len(rep.Issues) != 1 || rep.Issues[0].Name != "dead" {
		t.Fatalf("want exactly the dead endpoint flagged, got %+v", rep.Issues)
	}
	if !strings.Contains(rep.Issues[0].Reason, "endpoint did not answer") {
		t.Fatalf("reason wrong: %q", rep.Issues[0].Reason)
	}
	if !strings.Contains(rep.Issues[0].Fix, cfg) {
		t.Fatalf("fix must name the config: %+v", rep.Issues[0])
	}
}

// An entry with neither command nor url is malformed and flagged.
func TestMcpHealthMalformedEntry(t *testing.T) {
	cfg := mcpHealthFixture(t, `{"weird": {"type": "stdio", "env": {}}}`)
	rep := mcpHealthPass(cfg, "", "")
	if len(rep.Issues) != 1 || rep.Issues[0].Name != "weird" {
		t.Fatalf("want the malformed entry flagged, got %+v", rep.Issues)
	}
	if !strings.Contains(rep.Issues[0].Reason, "no command and no url") {
		t.Fatalf("reason wrong: %q", rep.Issues[0].Reason)
	}
}

// The hidden-registration world: servers registered in the agent's
// registration file (user scope at the top level, this project's local scope
// under projects) and the project's .mcp.json — but absent from the
// effective config — are reported with where they live; a server the
// effective config already carries is never reported.
func TestMcpHealthHiddenRegistrations(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(home, ".claude.json")
	regBody := `{"mcpServers": {"user_one": {"command": "u"}, "shared": {"command": "s"}},
	             "projects": {"` + proj + `": {"mcpServers": {"local_one": {"command": "l"}}}}}`
	if err := os.WriteFile(regFile, []byte(regBody), 0o644); err != nil {
		t.Fatal(err)
	}
	projMcp := filepath.Join(proj, ".mcp.json")
	if err := os.WriteFile(projMcp, []byte(`{"mcpServers": {"proj_one": {"command": "p"}, "shared": {"command": "s"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The effective config carries "shared" — it is visible, never hidden.
	cfg := mcpHealthFixture(t, `{"shared": {"command": "s"}}`)
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	root, err := parseOrderedJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	target := leanServerTarget(root)
	hidden := mcpHealthHiddenScan(regFile, proj, target)
	got := map[string]string{}
	for _, h := range hidden {
		got[h.Name] = h.Where
	}
	if _, ok := got["shared"]; ok {
		t.Fatalf("a server the effective config carries must not be hidden: %+v", hidden)
	}
	for _, name := range []string{"user_one", "local_one", "proj_one"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("hidden registration %q not reported: %+v", name, hidden)
		}
	}
	if !strings.Contains(got["user_one"], "user scope") {
		t.Fatalf("user_one scope wrong: %q", got["user_one"])
	}
	if !strings.Contains(got["local_one"], "this project") {
		t.Fatalf("local_one scope wrong: %q", got["local_one"])
	}
	if !strings.Contains(got["proj_one"], "project scope") {
		t.Fatalf("proj_one scope wrong: %q", got["proj_one"])
	}
}

// The durable half: every unhealthy server is filed into the audit store
// (area mcp, one open finding per server), and a re-file is skipped while
// the record stands — an applied record that is still broken re-files.
func TestMcpHealthFindingStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := mcpHealthAuditCfg()
	rep := mcpHealthReport{Issues: []mcpHealthIssue{
		{Name: "broken_srv", Reason: "command not found: x", Fix: "fix it"},
	}}
	cfgPath := "/some/mcp-keep.json"
	mcpHealthFileFindings(c, rep, cfgPath)
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("want 1 finding, got %d: %+v", len(findings), findings)
	}
	f := findings[0]
	if f.Area != "mcp" || f.Severity != "warning" || f.ScanID != "spawn" || f.Status != "new" {
		t.Fatalf("finding shape wrong: %+v", f)
	}
	if f.ID != "mcp-broken_srv" {
		t.Fatalf("finding id wrong: %q", f.ID)
	}
	if !strings.Contains(f.Detail, "command not found") || !strings.Contains(f.Detail, cfgPath) {
		t.Fatalf("finding detail wrong: %+v", f)
	}
	// A second pass over the same broken server does not re-file while the
	// record stands as new.
	mcpHealthFileFindings(c, rep, cfgPath)
	findings, _, _ = auditLoadFindings(c)
	if len(findings) != 1 {
		t.Fatalf("a standing record must not re-file, got %d", len(findings))
	}
	// Once the record is applied (the fix was attempted) and the server is
	// still broken, the next pass re-files — the fix did not hold.
	if ok, err := auditSetStatus(c, f.ID, "applied"); err != nil || !ok {
		t.Fatalf("could not apply the finding: %v %v", ok, err)
	}
	mcpHealthFileFindings(c, rep, cfgPath)
	findings, _, _ = auditLoadFindings(c)
	if len(findings) != 2 {
		t.Fatalf("an applied-but-still-broken server must re-file, got %d", len(findings))
	}
}

// The watch --status carrier: one dim line naming the open (new/seen) mcp
// findings; nothing when the store is absent or holds none.
func TestMcpHealthStatusLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := mcpHealthAuditCfg()
	if line := mcpHealthStatusLine(c); line != "" {
		t.Fatalf("an absent store must render nothing, got %q", line)
	}
	mcpHealthFileFindings(c, mcpHealthReport{Issues: []mcpHealthIssue{
		{Name: "broken_srv", Reason: "x", Fix: "y"},
	}}, "/cfg.json")
	line := mcpHealthStatusLine(c)
	if !strings.Contains(line, "mcp health:") || !strings.Contains(line, "broken_srv") {
		t.Fatalf("status line wrong: %q", line)
	}
	// A dismissed record is not open — it stops carrying.
	findings, _, _ := auditLoadFindings(c)
	if ok, err := auditSetStatus(c, findings[0].ID, "dismissed"); err != nil || !ok {
		t.Fatalf("could not dismiss: %v %v", ok, err)
	}
	if line := mcpHealthStatusLine(c); line != "" {
		t.Fatalf("a dismissed record must not carry, got %q", line)
	}
}

// The in-session flag: the banner names every unhealthy server (reason +
// fix) and every hidden registration, and is empty when the pass found
// nothing.
func TestMcpHealthBannerText(t *testing.T) {
	rep := mcpHealthReport{
		Issues: []mcpHealthIssue{{Name: "broken_srv", Reason: "command not found: x", Fix: "fix or remove the \"broken_srv\" entry in /cfg.json"}},
		Hidden: []mcpHealthHidden{{Name: "user_one", Where: "/home/u/.claude.json (user scope)"}},
	}
	txt := mcpHealthBannerText(rep)
	for _, want := range []string{"broken_srv", "command not found", "fix:", "/cfg.json", "user_one", "user scope", "--strict-mcp-config"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("banner must contain %q:\n%s", want, txt)
		}
	}
	if got := mcpHealthBannerText(mcpHealthReport{}); got != "" {
		t.Fatalf("a clean pass must render nothing, got %q", got)
	}
}

// The knobs: AGENTY_MCP_HEALTH=off is the kill switch (the pass returns
// empty), and AGENTY_MCP_HEALTH_TIMEOUT bounds the per-server budget.
func TestMcpHealthKnobs(t *testing.T) {
	healthy := mcpHealthScript(t,
		`IFS= read -r line`+"\n"+
			`printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}'`)
	cfg := mcpHealthFixture(t, `{"ok": {"command": "`+healthy+`"}}`)
	t.Setenv("AGENTY_MCP_HEALTH", "off")
	if rep := mcpHealthPass(cfg, "", ""); len(rep.Issues) != 0 || len(rep.Hidden) != 0 {
		t.Fatalf("AGENTY_MCP_HEALTH=off must skip the pass, got %+v", rep)
	}
	t.Setenv("AGENTY_MCP_HEALTH", "")
	t.Setenv("AGENTY_MCP_HEALTH_TIMEOUT", "2")
	if got := mcpHealthTimeoutSeconds(); got != 2 {
		t.Fatalf("timeout knob wrong: %d", got)
	}
	t.Setenv("AGENTY_MCP_HEALTH_TIMEOUT", "not-a-number")
	if got := mcpHealthTimeoutSeconds(); got != 5 {
		t.Fatalf("a bad timeout must fall back to the default, got %d", got)
	}
}
