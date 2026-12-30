package main

// LOCA-259 — the NVD vulnerability-layer MCP tools (nvd_cve_lookup,
// nvd_corpus_status, nvd_dependency_check). The data layer they read is the
// one watchers/maintenance/nvd.sh maintains: a local corpus of trimmed CVE
// records (corpus.ndjson — one JSON object per line) plus a watermark and a
// status.json, under the state dir AGENTY_NVD_STATE (default
// ~/.local/state/agenty/nvd). The corpus shape is the CONTRACT both consumers
// read — the bash fixtures in tests/watcher.sh (M34–M37) and this file's
// fixtures pin it; a change on one side is a change on the other.
//
// The machine-level key is read the same way the bash library reads it (env
// NVD_API_KEY wins, else a KEY=VALUE file — AGENTY_NVD_KEY_FILE or
// ~/.config/agenty/nvd.env, mode 600). It rides the apiKey HEADER of the live
// API only — never a result, never a log, never a URL.
//
// nvd_cve_lookup answers from the corpus first and falls back to a single
// live NVD API 2.0 call on a miss (paced: 50 req/30 s with a key, 5/30 s
// without — nvdPace spaces consecutive live calls accordingly).
// nvd_dependency_check matches an artifact+version against the corpus offline
// (exact + product-family match, CPE version ranges judged with the same
// leading-integer comparator as the watcher's ver_ge). nvd_corpus_status
// renders the layer's own state — the file the maintenance watcher's
// nvd_status_line reads, so `agenty mcp` and `--status` never disagree.
//
// Zero dependencies: net/http + encoding/json only (go.mod stays dep-free).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- locations

// nvdStateDir is where the corpus, watermark and status.json live.
func nvdStateDir() string {
	if d := os.Getenv("AGENTY_NVD_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agenty", "nvd")
}

// nvdAPIBase is the NVD REST API 2.0 endpoint (overridable for tests).
func nvdAPIBase() string {
	if u := os.Getenv("AGENTY_NVD_BASE"); u != "" {
		return u
	}
	return "https://services.nvd.nist.gov/rest/json/cves/2.0"
}

// nvdKey resolves the machine-level key: env NVD_API_KEY wins, else the
// KEY=VALUE file (comments and blanks skipped, surrounding quotes stripped,
// the LAST assignment wins — the same parse as watchers/maintenance/nvd.sh).
// The key never leaves this function except as the value a caller needs.
func nvdKey() string {
	if k := os.Getenv("NVD_API_KEY"); k != "" {
		return k
	}
	path := os.Getenv("AGENTY_NVD_KEY_FILE")
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, ".config", "agenty", "nvd.env")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	key := ""
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if !strings.HasPrefix(t, "NVD_API_KEY=") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(t, "NVD_API_KEY="))
		key = strings.Trim(v, "'\"") // last wins
	}
	return key
}

// ------------------------------------------------------------- corpus model

// nvdCorpusMatch is one CPE match record of a corpus CVE — the product the
// record names plus the version-range bounds that qualify it (all strings;
// "" = not stated). Wildcards never match (the writer filters them out).
type nvdCorpusMatch struct {
	Vendor     string `json:"vendor"`
	Product    string `json:"product"`
	CPEVersion string `json:"cpeVersion"`
	StartInc   string `json:"startInc"`
	StartExc   string `json:"startExc"`
	EndInc     string `json:"endInc"`
	EndExc     string `json:"endExc"`
	Vuln       bool   `json:"vuln"`
}

// nvdCorpusCVE is one line of corpus.ndjson — the trimmed NVD record both
// the bash watcher and these tools read.
type nvdCorpusCVE struct {
	ID               string           `json:"id"`
	Published        string           `json:"published"`
	LastMod          string           `json:"lastMod"`
	Severity         string           `json:"severity"`
	Score            string           `json:"score"`
	Summary          string           `json:"summary"`
	SourceIdentifier string           `json:"sourceIdentifier"`
	Matches          []nvdCorpusMatch `json:"matches"`
}

// nvdLoadCorpus reads corpus.ndjson line by line. A malformed line is
// skipped, never fatal (the corpus is a cache; the API is the source).
func nvdLoadCorpus(dir string) []nvdCorpusCVE {
	b, err := os.ReadFile(filepath.Join(dir, "corpus.ndjson"))
	if err != nil {
		return nil
	}
	out := []nvdCorpusCVE{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var cve nvdCorpusCVE
		if json.Unmarshal([]byte(line), &cve) != nil {
			continue
		}
		out = append(out, cve)
	}
	return out
}

// ------------------------------------------------------- version comparison

// nvdSegInt is the segment's leading digit run as a number ("14" → 14,
// "0-RC1" → 0, "" → 0) — the same leading-int strip the bash ver_ge uses.
func nvdSegInt(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0
	}
	v, _ := strconv.Atoi(s[:i])
	return v
}

// nvdVerGE reports a >= b over dot-separated versions (leading-integer
// segments, missing segments 0, equal = true). It mirrors the watcher's
// ver_ge — the corpus ranges are judged with the same comparator the
// currency cross-checks use, so a finding and an MCP answer never disagree.
func nvdVerGE(a, b string) bool {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		ai, bi := 0, 0
		if i < len(as) {
			ai = nvdSegInt(as[i])
		}
		if i < len(bs) {
			bi = nvdSegInt(bs[i])
		}
		if ai != bi {
			return ai > bi
		}
	}
	return true
}

// nvdProductMatches is the corpus product rule: exact (case-insensitive)
// or the FAMILY rule — the artifact starts with the product followed by "-"
// (log4j-core ↔ NVD product "log4j": the CPE dictionary names families, the
// Maven artifact names modules).
func nvdProductMatches(product, artifact string) bool {
	p := strings.ToLower(product)
	if p == "" {
		return false
	}
	a := strings.ToLower(artifact)
	return p == a || strings.HasPrefix(a, p+"-")
}

// nvdVersionInRange judges one match record against a version: a version
// inside every stated range bound is covered; any bound it fails drops the
// match. An entry with no range stated matches only its exact CPE version
// (a wildcard or empty version never matches — conservative: report only
// what can be proven).
func nvdVersionInRange(m nvdCorpusMatch, version string) bool {
	if m.StartInc != "" && !nvdVerGE(version, m.StartInc) {
		return false
	}
	if m.StartExc != "" && nvdVerGE(m.StartExc, version) {
		return false
	}
	if m.EndInc != "" && !nvdVerGE(m.EndInc, version) {
		return false
	}
	if m.EndExc != "" && nvdVerGE(version, m.EndExc) {
		return false
	}
	if m.StartInc == "" && m.StartExc == "" && m.EndInc == "" && m.EndExc == "" {
		return m.CPEVersion != "" && m.CPEVersion != "*" && m.CPEVersion == version
	}
	return true
}

// ------------------------------------------------------------- wire → trim

// nvdWireCVE is the NVD 2.0 wire shape — enough of it to trim one record to
// the corpus format (the same trim the bash library's jq program performs).
type nvdWireCVE struct {
	ID               string `json:"id"`
	Published        string `json:"published"`
	LastModified     string `json:"lastModified"`
	SourceIdentifier string `json:"sourceIdentifier"`
	Metrics          struct {
		V31 []struct {
			CVSSData struct {
				BaseScore    float64 `json:"baseScore"`
				BaseSeverity string  `json:"baseSeverity"`
			} `json:"cvssData"`
		} `json:"cvssMetricV31"`
		V30 []struct {
			CVSSData struct {
				BaseScore    float64 `json:"baseScore"`
				BaseSeverity string  `json:"baseSeverity"`
			} `json:"cvssData"`
		} `json:"cvssMetricV30"`
		V2 []struct {
			// The v2 shape carries baseSeverity at the METRIC level, not
			// inside cvssData.
			BaseSeverity string `json:"baseSeverity"`
			CVSSData     struct {
				BaseScore float64 `json:"baseScore"`
			} `json:"cvssData"`
		} `json:"cvssMetricV2"`
	} `json:"metrics"`
	Descriptions []struct {
		Lang  string `json:"lang"`
		Value string `json:"value"`
	} `json:"descriptions"`
	Configurations []struct {
		Nodes []struct {
			CPEMatch []struct {
				Vulnerable            bool   `json:"vulnerable"`
				Criteria              string `json:"criteria"`
				VersionStartIncluding string `json:"versionStartIncluding"`
				VersionStartExcluding string `json:"versionStartExcluding"`
				VersionEndIncluding   string `json:"versionEndIncluding"`
				VersionEndExcluding   string `json:"versionEndExcluding"`
			} `json:"cpeMatch"`
		} `json:"nodes"`
	} `json:"configurations"`
}

// nvdSplitCriteria parses a CPE criterion into vendor/product/version.
// Both formats ride the corpus: 2.3 `cpe:2.3:part:vendor:product:version…`
// and 2.2 `cpe:/vendor:product:version`. Anything else is not matchable.
func nvdSplitCriteria(criteria string) (vendor, product, cpeVersion string, ok bool) {
	parts := strings.Split(criteria, ":")
	if len(parts) < 2 || parts[0] != "cpe" {
		return "", "", "", false
	}
	if strings.HasPrefix(parts[1], "2.") {
		if len(parts) < 6 {
			return "", "", "", false
		}
		return parts[3], parts[4], parts[5], true
	}
	if strings.HasPrefix(parts[1], "/") {
		if len(parts) < 5 {
			return "", "", "", false
		}
		return parts[2], parts[3], parts[4], true
	}
	return "", "", "", false
}

// nvdTrimCVE reduces one wire record to the corpus format: severity reads
// the first available metric (V3.1 → V3.0 → V2, lowercased, "unknown" when
// none); the score is stringified as-is (10.0 → "10", 9.8 → "9.8" — the
// same rendering jq's tostring gives); the summary is pipe/newline-free
// (the finding format is pipe-delimited) and capped at 300 characters.
func nvdTrimCVE(w nvdWireCVE) nvdCorpusCVE {
	out := nvdCorpusCVE{
		ID:               w.ID,
		Published:        w.Published,
		LastMod:          w.LastModified,
		SourceIdentifier: w.SourceIdentifier,
	}
	sev, score := "", ""
	switch {
	case len(w.Metrics.V31) > 0:
		sev = w.Metrics.V31[0].CVSSData.BaseSeverity
		score = strconv.FormatFloat(w.Metrics.V31[0].CVSSData.BaseScore, 'f', -1, 64)
	case len(w.Metrics.V30) > 0:
		sev = w.Metrics.V30[0].CVSSData.BaseSeverity
		score = strconv.FormatFloat(w.Metrics.V30[0].CVSSData.BaseScore, 'f', -1, 64)
	case len(w.Metrics.V2) > 0:
		sev = w.Metrics.V2[0].BaseSeverity
		score = strconv.FormatFloat(w.Metrics.V2[0].CVSSData.BaseScore, 'f', -1, 64)
	}
	if sev == "" {
		sev = "unknown"
	}
	out.Severity = strings.ToLower(sev)
	out.Score = score
	summary := ""
	for _, d := range w.Descriptions {
		if d.Lang == "en" {
			summary = d.Value
			break
		}
	}
	if summary == "" && len(w.Descriptions) > 0 {
		summary = w.Descriptions[0].Value
	}
	summary = strings.NewReplacer("|", "/", "\n", " ", "\r", " ", "\t", " ").Replace(summary)
	if r := []rune(summary); len(r) > 300 {
		summary = string(r[:300])
	}
	out.Summary = summary
	for _, conf := range w.Configurations {
		for _, node := range conf.Nodes {
			for _, cm := range node.CPEMatch {
				if !cm.Vulnerable {
					continue
				}
				vendor, product, cpeVersion, ok := nvdSplitCriteria(cm.Criteria)
				if !ok || product == "" || product == "*" {
					continue
				}
				out.Matches = append(out.Matches, nvdCorpusMatch{
					Vendor:     vendor,
					Product:    product,
					CPEVersion: cpeVersion,
					StartInc:   cm.VersionStartIncluding,
					StartExc:   cm.VersionStartExcluding,
					EndInc:     cm.VersionEndIncluding,
					EndExc:     cm.VersionEndExcluding,
					Vuln:       true,
				})
			}
		}
	}
	return out
}

// ------------------------------------------------------------------- pacing

// nvdPace spaces consecutive LIVE API calls inside the NVD rate limit:
// 50 requests/30 s with a key (700 ms), 5/30 s without (6500 ms). The first
// call is never paced (a single request is not a burst); the mutex makes
// the spacing correct across goroutines (the stdio server is single-threaded
// today — this is for the day it is not).
var (
	nvdPaceMu   sync.Mutex
	nvdLastCall time.Time
)

func nvdPace() {
	nvdPaceMu.Lock()
	defer nvdPaceMu.Unlock()
	wait := 700 * time.Millisecond
	if nvdKey() == "" {
		wait = 6500 * time.Millisecond
	}
	if !nvdLastCall.IsZero() {
		if d := wait - time.Since(nvdLastCall); d > 0 {
			time.Sleep(d)
		}
	}
	nvdLastCall = time.Now()
}

// ------------------------------------------------------------- live fetch

// nvdCVEIDRe pins the id shape BEFORE anything is pasted into a URL — a
// malformed id is a tool error, never a request.
var nvdCVEIDRe = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

// nvdFetchLive answers one CVE from the live NVD API 2.0 (the trimmed
// record). The key rides the apiKey HEADER only — never a URL parameter.
func nvdFetchLive(id string) (*nvdCorpusCVE, error) {
	key := nvdKey()
	req, err := http.NewRequest("GET", nvdAPIBase()+"?cveId="+url.QueryEscape(id), nil)
	if err != nil {
		return nil, fmt.Errorf("NVD request: %w", err)
	}
	if key != "" {
		req.Header.Set("apiKey", key)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("NVD API unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("NVD API returned HTTP %d for %s", resp.StatusCode, id)
	}
	var wire struct {
		Vulnerabilities []struct {
			CVE nvdWireCVE `json:"cve"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wire); err != nil {
		return nil, fmt.Errorf("NVD API response for %s: %w", id, err)
	}
	if len(wire.Vulnerabilities) == 0 {
		return nil, fmt.Errorf("%s not found in the NVD", id)
	}
	cve := nvdTrimCVE(wire.Vulnerabilities[0].CVE)
	return &cve, nil
}

// ------------------------------------------------------------------ tools

// registerNVDTools adds the LOCA-259 tools to a registry.
func registerNVDTools(r *mcpToolRegistry) error {
	tools := []mcpTool{
		{
			Name:        "nvd_cve_lookup",
			Description: "Look up one CVE in the NVD vulnerability layer: the local corpus first (a maintenance-pass refresh), a live NVD API 2.0 call on a miss. Returns the trimmed record — id, severity, score, summary and its CPE match records — plus where it came from. The id must look like CVE-<year>-<number>.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cveId": map[string]any{
						"type":        "string",
						"description": "the CVE identifier, e.g. CVE-2021-44228",
					},
				},
				"required": []string{"cveId"},
			},
			OutputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source": map[string]any{"type": "string", "enum": []string{"corpus", "nvd-api"}},
					"cve":    map[string]any{"type": "object"},
				},
			},
			Handler: mcpNVDCVELookup(),
		},
		{
			Name:        "nvd_dependency_check",
			Description: "Check an artifact+version against the local NVD corpus: every CVE whose CPE match covers it (exact or product-family match, version ranges judged inclusively/exclusively as the record states). Offline — reads only the corpus a maintenance pass refreshed. Returns one entry per covering CVE plus the corpus's freshness.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"artifact": map[string]any{
						"type":        "string",
						"description": "the artifact name (Maven artifactId, npm package, …) — matched exactly or as a family (log4j-core matches the NVD product log4j)",
					},
					"version": map[string]any{
						"type":        "string",
						"description": "the resolved version to check, e.g. 2.14.1",
					},
				},
				"required": []string{"artifact", "version"},
			},
			OutputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"artifact": map[string]any{"type": "string"},
					"version":  map[string]any{"type": "string"},
					"matches":  map[string]any{"type": "array"},
					"corpus":   map[string]any{"type": "object"},
					"note":     map[string]any{"type": "string"},
				},
			},
			Handler: mcpNVDDependencyCheck(),
		},
		{
			Name:        "nvd_corpus_status",
			Description: "The NVD layer's own state: whether the machine-level key is configured, the corpus size and its watermark (what the next incremental refresh continues from), the last refresh's stats and its last error. Read-only — this tool never refreshes. Takes no arguments.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			OutputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key_configured": map[string]any{"type": "boolean"},
					"watermark":      map[string]any{"type": "string"},
					"corpus_cves":    map[string]any{"type": "number"},
					"corpus_bytes":   map[string]any{"type": "number"},
					"last_refresh":   map[string]any{"type": "string"},
					"last_error":     map[string]any{"type": "string"},
					"capped":         map[string]any{"type": "boolean"},
				},
			},
			Handler: mcpNVDCorpusStatus(),
		},
	}
	for _, t := range tools {
		if err := r.register(t); err != nil {
			return err
		}
	}
	return nil
}

// mcpNVDCVELookup answers from the corpus first, live API on a miss.
func mcpNVDCVELookup() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		id, _ := args["cveId"].(string)
		id = strings.TrimSpace(id)
		if id == "" || !nvdCVEIDRe.MatchString(id) {
			return nil, fmt.Errorf("cveId: required and must look like CVE-<year>-<number> (got %q)", id)
		}
		for _, cve := range nvdLoadCorpus(nvdStateDir()) {
			if strings.EqualFold(cve.ID, id) {
				return map[string]any{"source": "corpus", "cve": cve}, nil
			}
		}
		nvdPace()
		cve, err := nvdFetchLive(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"source": "nvd-api", "cve": *cve}, nil
	}
}

// mcpNVDDependencyCheck matches artifact+version against the corpus, offline.
func mcpNVDDependencyCheck() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		artifact, _ := args["artifact"].(string)
		version, _ := args["version"].(string)
		artifact = strings.TrimSpace(artifact)
		version = strings.TrimSpace(version)
		if artifact == "" {
			return nil, fmt.Errorf("artifact: required (the artifact name to check)")
		}
		if version == "" {
			return nil, fmt.Errorf("version: required (the resolved version to check)")
		}
		dir := nvdStateDir()
		corpus := nvdLoadCorpus(dir)
		matches := []map[string]any{}
		seen := map[string]bool{}
		for _, cve := range corpus {
			for _, m := range cve.Matches {
				if !m.Vuln || !nvdProductMatches(m.Product, artifact) || !nvdVersionInRange(m, version) {
					continue
				}
				if seen[cve.ID] {
					continue
				}
				seen[cve.ID] = true
				matches = append(matches, map[string]any{
					"id":         cve.ID,
					"severity":   cve.Severity,
					"score":      cve.Score,
					"summary":    cve.Summary,
					"product":    m.Product,
					"cpeVersion": m.CPEVersion,
					"ranges": map[string]any{
						"startInc": m.StartInc, "startExc": m.StartExc,
						"endInc": m.EndInc, "endExc": m.EndExc,
					},
				})
				break // one entry per CVE
			}
		}
		out := map[string]any{
			"artifact": artifact,
			"version":  version,
			"matches":  matches,
			"corpus": map[string]any{
				"watermark":    nvdCorpusWatermark(dir),
				"last_refresh": nvdCorpusField(dir, "last_refresh"),
				"corpus_cves":  len(corpus),
			},
		}
		if len(corpus) == 0 {
			out["note"] = "the local NVD corpus is empty — no CVE data on this machine yet; a maintenance pass with a configured NVD key refreshes it (see nvd_corpus_status)"
		}
		return out, nil
	}
}

// nvdCorpusWatermark reads the watermark file ("" when absent).
func nvdCorpusWatermark(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "watermark"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// nvdCorpusField reads one string field of status.json ("" when absent).
func nvdCorpusField(dir, field string) string {
	b, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return ""
	}
	var st map[string]any
	if json.Unmarshal(b, &st) != nil {
		return ""
	}
	s, _ := st[field].(string)
	return s
}

// mcpNVDCorpusStatus renders the layer's state — the same files the
// maintenance watcher's nvd_status_line reads, so the two faces never
// disagree. Read-only: it never refreshes.
func mcpNVDCorpusStatus() func(map[string]any) (any, error) {
	return func(args map[string]any) (any, error) {
		dir := nvdStateDir()
		out := map[string]any{
			"state_dir":      dir,
			"api_base":       nvdAPIBase(),
			"key_configured": nvdKey() != "",
			"corpus_cves":    0,
			"corpus_bytes":   0,
		}
		if b, err := os.ReadFile(filepath.Join(dir, "corpus.ndjson")); err == nil {
			n := 0
			for _, line := range strings.Split(string(b), "\n") {
				if strings.TrimSpace(line) != "" {
					n++
				}
			}
			out["corpus_cves"] = n
			out["corpus_bytes"] = len(b)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "status.json")); err == nil {
			var st map[string]any
			if json.Unmarshal(b, &st) == nil {
				for _, k := range []string{"last_refresh", "watermark", "last_error", "pages", "fetched", "total_results", "capped"} {
					if v, ok := st[k]; ok {
						out[k] = v
					}
				}
			}
		}
		return out, nil
	}
}
