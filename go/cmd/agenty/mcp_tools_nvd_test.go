package main

// LOCA-259 unit tests — the NVD vulnerability MCP tools (nvd_cve_lookup,
// nvd_corpus_status, nvd_dependency_check). Hermetic by construction: the
// corpus fixtures live under t.TempDir() and the live-API path runs against
// an httptest server the tests stand up themselves (AGENTY_NVD_BASE); every
// env override is restored by t.Setenv, so no test ever touches the machine's
// real key, corpus or network. The TestMCPTool prefix joins the TestMCP suite
// convention (tests/smoke.sh runs `go test -run TestMCP`).
//
// Red until the tools land (TDD): the named handlers do not exist yet.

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

// nvdFixture lays down a hermetic NVD environment: a corpus directory with
// one NDJSON corpus (log4j range CVEs + an exact-version CVE), a watermark
// and a status file, plus a key file with a stub credential. Returns the
// state dir. The corpus shape is the one watchers/maintenance/nvd.sh writes —
// the two consumers read the same file, so the fixtures pin the contract.
func nvdFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	corpus := strings.Join([]string{
		`{"id":"CVE-2021-44228","published":"2021-12-10T10:15:00","lastMod":"2023-11-09T03:15:00","severity":"critical","score":"10.0","summary":"The Apache Log4j2 JNDI features do not properly control configuration and usage.","sourceIdentifier":"security@apache.org","matches":[{"vendor":"apache","product":"log4j","cpeVersion":"*","startInc":"2.0","startExc":"","endInc":"2.14.1","endExc":"","vuln":true}]}`,
		`{"id":"CVE-2022-23305","severity":"high","score":"9.8","summary":"JDNILoader SQL injection.","matches":[{"vendor":"apache","product":"dblp","cpeVersion":"1.0","startInc":"","startExc":"","endInc":"","endExc":"","vuln":true}]}`,
		`{"id":"CVE-2021-45046","severity":"critical","score":"9.0","summary":"Incomplete fix for CVE-2021-44228.","matches":[{"vendor":"apache","product":"log4j","cpeVersion":"*","startInc":"2.0","startExc":"","endInc":"","endExc":"2.16.0","vuln":true}]}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "corpus.ndjson"), []byte(corpus+"\n"), 0o644); err != nil {
		t.Fatalf("write corpus: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "watermark"), []byte("2026-12-30T00:00:00"), 0o644); err != nil {
		t.Fatalf("write watermark: %v", err)
	}
	status := `{"last_refresh":"2026-12-30T01:00:00","watermark":"2026-12-30T00:00:00","key_configured":true,"pages":1,"fetched":3,"total_results":3,"capped":false,"last_error":"","corpus_cves":3,"corpus_bytes":123}`
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(status), 0o644); err != nil {
		t.Fatalf("write status: %v", err)
	}
	home := t.TempDir()
	keyFile := filepath.Join(home, "nvd.env")
	if err := os.WriteFile(keyFile, []byte("NVD_API_KEY=stub-nvd-key\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_NVD_STATE", dir)
	t.Setenv("AGENTY_NVD_KEY_FILE", keyFile)
	return dir
}

// nvdLiveFixture stands up a fake NVD API answering one CVE in the 2.0 wire
// shape and records the apiKey header it received. AGENTY_NVD_BASE points at
// it; the caller asserts on the recorded header. The second return is a
// POINTER TO the recorded header pointer — the handler assigns it later
// (on its own goroutine), so a by-value return could only ever hand back
// the nil captured at registration time.
func nvdLiveFixture(t *testing.T) (*httptest.Server, **string) {
	t.Helper()
	var gotKey *string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k := r.Header.Get("apiKey")
		gotKey = &k
		body := `{"resultsPerPage":1,"startIndex":0,"totalResults":1,"vulnerabilities":[{"cve":{"id":"CVE-2020-15250","published":"2020-11-03T18:15:00","lastModified":"2023-11-07T03:15:00","sourceIdentifier":"security@apache.org","metrics":{"cvssMetricV31":[{"cvssData":{"baseScore":7.5,"baseSeverity":"HIGH"}}]},"descriptions":[{"lang":"en","value":"In Log4j 2.0 through 2.12.1, hidden classes could be used."}],"configurations":[{"nodes":[{"cpeMatch":[{"vulnerable":true,"criteria":"cpe:2.3:a:apache:log4j:2.12.1:*:*:*:*:*:*:*:*"}]}]}]}}]}`
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AGENTY_NVD_BASE", srv.URL)
	return srv, &gotKey
}

// ---------------------------------------------------------------------------
// registration
// ---------------------------------------------------------------------------

func TestMCPToolNVDRegistered(t *testing.T) {
	reg, err := mcpDefaultRegistry()
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	for _, name := range []string{"nvd_cve_lookup", "nvd_corpus_status", "nvd_dependency_check"} {
		tool, ok := reg.get(name)
		if !ok {
			t.Fatalf("tool %q not registered", name)
		}
		if tool.Handler == nil || tool.InputSchema == nil {
			t.Fatalf("tool %q incomplete", name)
		}
		if tool.OutputSchema == nil {
			t.Fatalf("tool %q should declare an output schema (structured results)", name)
		}
	}
}

// ---------------------------------------------------------------------------
// nvd_dependency_check — corpus matching with version ranges
// ---------------------------------------------------------------------------

func TestMCPToolNVDDependencyCheck(t *testing.T) {
	nvdFixture(t)
	check := mcpNVDDependencyCheck()
	cases := []struct {
		artifact, version string
		want              []string // CVE ids expected, in any order
	}{
		{"log4j", "2.14.1", []string{"CVE-2021-44228", "CVE-2021-45046"}},
		{"log4j", "2.15.5", []string{"CVE-2021-45046"}},                   // past 44228's endInc, inside 45046's window
		{"log4j", "2.16.0", nil},                                          // 45046's endExc excludes it
		{"log4j", "1.9.0", nil},                                           // below both startInc
		{"LOG4J", "2.14.1", []string{"CVE-2021-44228", "CVE-2021-45046"}}, // product match is case-insensitive
		// The family rule: a Maven artifact named <NVD product>-<suffix>
		// (log4j-core ↔ NVD product "log4j") matches the family CVEs —
		// NVD's CPE dictionary often names the family, not the artifact.
		{"log4j-core", "2.14.1", []string{"CVE-2021-44228", "CVE-2021-45046"}},
		{"log4jx", "2.14.1", nil},                   // NOT a family member (no "log4j-" prefix)
		{"dblp", "1.0", []string{"CVE-2022-23305"}}, // exact-version CVE
		{"dblp", "1.1", nil},                        // exact mismatch
		{"unknown-product", "2.14.1", nil},          // no CVE for the product
	}
	for _, c := range cases {
		out, err := check(map[string]any{"artifact": c.artifact, "version": c.version})
		if err != nil {
			t.Fatalf("check %s %s: %v", c.artifact, c.version, err)
		}
		m := mcpJSON(t, out).(map[string]any)
		got := []string{}
		for _, mm := range m["matches"].([]any) {
			got = append(got, mm.(map[string]any)["id"].(string))
		}
		if len(got) != len(c.want) {
			t.Fatalf("check %s %s: got %v, want %v", c.artifact, c.version, got, c.want)
		}
		for _, w := range c.want {
			found := false
			for _, g := range got {
				if g == w {
					found = true
				}
			}
			if !found {
				t.Fatalf("check %s %s: missing %s in %v", c.artifact, c.version, w, got)
			}
		}
	}
	// The corpus freshness rides along — the caller sees how old the data is.
	out, err := check(map[string]any{"artifact": "log4j", "version": "2.14.1"})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	corpus := m["corpus"].(map[string]any)
	if corpus["watermark"] != "2026-12-30T00:00:00" {
		t.Fatalf("corpus watermark missing: %v", corpus)
	}
}

func TestMCPToolNVDDependencyCheckEmptyCorpus(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_NVD_STATE", dir)
	t.Setenv("AGENTY_NVD_KEY_FILE", filepath.Join(home, "absent.env"))
	out, err := mcpNVDDependencyCheck()(map[string]any{"artifact": "log4j", "version": "2.14.1"})
	if err != nil {
		t.Fatalf("check on empty corpus: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if len(m["matches"].([]any)) != 0 {
		t.Fatalf("empty corpus must match nothing: %v", m)
	}
	if note, _ := m["note"].(string); !strings.Contains(note, "corpus") {
		t.Fatalf("empty corpus should carry an explanatory note: %v", m)
	}
}

func TestMCPToolNVDDependencyCheckArgValidation(t *testing.T) {
	nvdFixture(t)
	check := mcpNVDDependencyCheck()
	if _, err := check(map[string]any{"version": "2.14.1"}); err == nil {
		t.Fatal("missing artifact must be a tool error")
	}
	if _, err := check(map[string]any{"artifact": "log4j"}); err == nil {
		t.Fatal("missing version must be a tool error")
	}
}

// ---------------------------------------------------------------------------
// nvd_cve_lookup — corpus first, live API on a miss
// ---------------------------------------------------------------------------

func TestMCPToolNVDCVELookupCorpusHit(t *testing.T) {
	nvdFixture(t)
	out, err := mcpNVDCVELookup()(map[string]any{"cveId": "CVE-2021-44228"})
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["source"] != "corpus" {
		t.Fatalf("expected a corpus hit, got %v", m)
	}
	cve := m["cve"].(map[string]any)
	if cve["id"] != "CVE-2021-44228" || cve["severity"] != "critical" {
		t.Fatalf("corpus entry wrong: %v", cve)
	}
}

func TestMCPToolNVDCVELookupLive(t *testing.T) {
	nvdFixture(t) // key file + state dir; the corpus has no CVE-2020-15250
	srv, gotKey := nvdLiveFixture(t)
	_ = srv
	out, err := mcpNVDCVELookup()(map[string]any{"cveId": "CVE-2020-15250"})
	if err != nil {
		t.Fatalf("live lookup: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["source"] != "nvd-api" {
		t.Fatalf("expected a live-API source, got %v", m)
	}
	cve := m["cve"].(map[string]any)
	if cve["id"] != "CVE-2020-15250" || cve["severity"] != "high" {
		t.Fatalf("live entry wrong: %v", cve)
	}
	if gotKey == nil || *gotKey == nil || **gotKey != "stub-nvd-key" {
		t.Fatalf("apiKey header not sent to the API: %v", gotKey)
	}
}

func TestMCPToolNVDCVELookupLiveNoKey(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NVD_API_KEY", "") // hermetic: a machine-level key must never leak in
	t.Setenv("AGENTY_NVD_STATE", dir)
	t.Setenv("AGENTY_NVD_KEY_FILE", filepath.Join(home, "absent.env"))
	_, gotKey := nvdLiveFixture(t)
	out, err := mcpNVDCVELookup()(map[string]any{"cveId": "CVE-2020-15250"})
	if err != nil {
		t.Fatalf("live lookup without a key: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["source"] != "nvd-api" {
		t.Fatalf("expected a live-API source, got %v", m)
	}
	if gotKey == nil || *gotKey == nil || **gotKey != "" {
		t.Fatalf("no-key lookup must NOT send an apiKey header: %v", gotKey)
	}
}

func TestMCPToolNVDCVELookupBadID(t *testing.T) {
	nvdFixture(t)
	lookup := mcpNVDCVELookup()
	if _, err := lookup(map[string]any{}); err == nil {
		t.Fatal("missing cveId must be a tool error")
	}
	if _, err := lookup(map[string]any{"cveId": "not-a-cve"}); err == nil {
		t.Fatal("a malformed id must be a tool error (never pasted into a URL)")
	}
}

func TestMCPToolNVDCVELookupKeyNeverLeaks(t *testing.T) {
	nvdFixture(t)
	srv, _ := nvdLiveFixture(t)
	_ = srv
	out, err := mcpNVDCVELookup()(map[string]any{"cveId": "CVE-2021-44228"}) // corpus hit
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "stub-nvd-key") {
		t.Fatalf("the key leaked into a result: %s", b)
	}
	out, err = mcpNVDCVELookup()(map[string]any{"cveId": "CVE-2020-15250"}) // live hit
	if err != nil {
		t.Fatalf("live lookup: %v", err)
	}
	b, _ = json.Marshal(out)
	if strings.Contains(string(b), "stub-nvd-key") {
		t.Fatalf("the key leaked into a live result: %s", b)
	}
}

// ---------------------------------------------------------------------------
// nvd_corpus_status
// ---------------------------------------------------------------------------

func TestMCPToolNVDCorpusStatus(t *testing.T) {
	nvdFixture(t)
	out, err := mcpNVDCorpusStatus()(nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["key_configured"] != true {
		t.Fatalf("key_configured wrong: %v", m)
	}
	if m["watermark"] != "2026-12-30T00:00:00" {
		t.Fatalf("watermark wrong: %v", m)
	}
	if m["corpus_cves"] != float64(3) {
		t.Fatalf("corpus_cves wrong: %v", m)
	}
}

func TestMCPToolNVDCorpusStatusNoState(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NVD_API_KEY", "") // hermetic: a machine-level key must never leak in
	t.Setenv("AGENTY_NVD_STATE", dir)
	t.Setenv("AGENTY_NVD_KEY_FILE", filepath.Join(home, "absent.env"))
	out, err := mcpNVDCorpusStatus()(nil)
	if err != nil {
		t.Fatalf("status on a never-refreshed machine: %v", err)
	}
	m := mcpJSON(t, out).(map[string]any)
	if m["key_configured"] != false {
		t.Fatalf("key_configured wrong: %v", m)
	}
	if m["corpus_cves"] != float64(0) {
		t.Fatalf("corpus_cves wrong: %v", m)
	}
}

// ---------------------------------------------------------------------------
// key resolution — env wins, file parsed, never leaked
// ---------------------------------------------------------------------------

func TestMCPToolNVDKeyResolution(t *testing.T) {
	home := t.TempDir()
	keyFile := filepath.Join(home, "nvd.env")
	if err := os.WriteFile(keyFile, []byte("# comment\nNVD_API_KEY='quoted-key'\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AGENTY_NVD_KEY_FILE", keyFile)
	t.Setenv("NVD_API_KEY", "")
	if got := nvdKey(); got != "quoted-key" {
		t.Fatalf("key file parse: got %q", got)
	}
	t.Setenv("NVD_API_KEY", "env-key")
	if got := nvdKey(); got != "env-key" {
		t.Fatalf("env must win over the file: got %q", got)
	}
	// No key file AND no env key → no key (the env is cleared first: the
	// env-wins contract above must not leak into this assertion).
	t.Setenv("NVD_API_KEY", "")
	t.Setenv("AGENTY_NVD_KEY_FILE", filepath.Join(home, "absent.env"))
	if got := nvdKey(); got != "" {
		t.Fatalf("absent file must read as no key: got %q", got)
	}
}
