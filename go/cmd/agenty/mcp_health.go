package main

// LOCA-257 — the MCP health pass: a bounded, deterministic health check over
// the session's EFFECTIVE MCP config at spawn, so a declared server that
// cannot start is flagged to the user instead of failing silently.
//
// The defect this closes: a declared MCP server that cannot start costs the
// session its tools and leaves no trace a user ever sees — the only evidence
// is a one-line connection note inside the session's system context. The real
// example on this machine: the `unlimited_svg` entry in mcp-keep.json points
// at a server path that no longer exists, and every session has been running
// without it since 2026-12-13 unnoticed.
//
// What the pass checks, per declared server (the effective config's server
// map — the same target selection the lean write pops from):
//
//   - stdio (a `command`): the command must exist (a bare name through
//     LookPath, a path through stat), AND a bounded `initialize` handshake
//     must succeed — the child is spawned with the entry's env, one
//     JSON-RPC initialize request is written, one response line is read
//     within the per-server budget. A response that is not a JSON-RPC object
//     echoing id 1 with a result or error is a failure (the server did not
//     speak MCP).
//   - http (a `url`): the endpoint must answer — any HTTP response counts
//     (a 405 to a GET proves the server is up); a transport error is a
//     failure.
//   - an entry with neither command nor url is malformed and flagged.
//
// The same pass also reports the OTHER registration world: servers registered
// in scopes `--strict-mcp-config` hides from the session — the agent's
// registration file (user scope at the top level, this project's local scope
// under `projects`) and the project's shared `.mcp.json`. Those names stop
// being invisible to each other: the session's config and the user's
// registrations are compared, and a registration the session cannot see is
// named.
//
// The invariants (the task's hard rules):
//
//   - NOTIFY, NEVER FAIL: the pass returns a report; the caller prints it and
//     the spawn proceeds with its remaining tools. No check in this file ever
//     calls wDie, never aborts, and every failure (unreadable config, a
//     crashed child, a store write error) degrades to an issue line or
//     silence — the LOCA-249 collector discipline.
//   - BOUNDED: every server check runs under one per-server timeout
//     (AGENTY_MCP_HEALTH_TIMEOUT seconds, default 5) and all servers are
//     checked in parallel, so the spawn's added wall time is the slowest
//     single check, not the sum.
//   - PARITY-SAFE: the pass runs only on a config-driven launch (the seeded
//     world — the LOCA-68/75/101 precedent applied to the session-start
//     surface). The unseeded parity-harness world keeps byte-identical output:
//     the fixtures' `agenty` entry would otherwise flag (the command is not
//     on the sandbox PATH) and drift the frozen oracle bytes.
//
// The durable half: every unhealthy server is filed into the audit findings
// store (LOCA-248 schema) under the `mcp` area — one open finding per server
// (a re-file is skipped while the record stands as new/seen/dismissed), so the
// flag survives the session and `agenty audit` / `watch --status` can carry
// it. The spawn banner is the in-session flag; the store is the record.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// mcpHealthIssue is one unhealthy declared server: the name, the reason (why
// it is unhealthy — carrying the child's own stderr line when the handshake
// failed), and the fix (where to act).
type mcpHealthIssue struct {
	Name   string
	Reason string
	Fix    string
}

// mcpHealthHidden is one server registered in a scope --strict-mcp-config
// hides from the session: the name and where it is registered.
type mcpHealthHidden struct {
	Name  string
	Where string
}

// mcpHealthReport is the pass's result — issues (declared but not working)
// and hidden (registered but not visible to this session).
type mcpHealthReport struct {
	Issues []mcpHealthIssue
	Hidden []mcpHealthHidden
}

// mcpHealthTimeout is the per-server budget (seconds). One knob bounds every
// check — a handshake read, an HTTP probe — so the spawn's added wall time is
// the slowest single server, never the sum (the checks run in parallel).
func mcpHealthTimeout() time.Duration {
	return time.Duration(mcpHealthTimeoutSeconds()) * time.Second
}

func mcpHealthTimeoutSeconds() int {
	if v := os.Getenv("AGENTY_MCP_HEALTH_TIMEOUT"); v != "" {
		if n, err := atoiSafe(v); err == nil && n > 0 {
			return n
		}
	}
	return 5
}

// mcpHealthOn is the kill switch (AGENTY_MCP_HEALTH=off) — the same shape as
// AGENTY_MCP=off: the operator who wants no spawn-time health work turns it
// off; everything else (the store, --status) keeps reading what was filed.
func mcpHealthOn() bool {
	return wEnvStrC("AGENTY_MCP_HEALTH", "on") != "off"
}

// ---------------------------------------------------------------------------
// the pass
// ---------------------------------------------------------------------------

// mcpHealthPass checks every server the effective MCP config at cfgPath
// declares, plus the registrations the session cannot see. regFile is the
// resolved launch agent's MCP-server registration file ("" when the adapter
// declares none — that source is skipped, the others still run); projectRoot
// locates the project-scope .mcp.json. cfgPath appears in every fix line —
// the flag must say where to act.
//
// Failure-isolated by construction: an unreadable or unparseable config
// yields an empty report (the caller's config-resolution gate already died on
// a truly unreadable config — this is the belt), a crashed child yields an
// issue line, and nothing here ever aborts the spawn.
func mcpHealthPass(cfgPath, regFile, projectRoot string) mcpHealthReport {
	var rep mcpHealthReport
	if !mcpHealthOn() {
		return rep
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return rep
	}
	root, err := parseOrderedJSON(b)
	if err != nil || root.kind != 0 {
		return rep
	}
	target := leanServerTarget(root)
	if target == nil {
		return rep
	}
	timeout := mcpHealthTimeout()

	// Every server is checked in parallel under the same per-server budget;
	// each goroutine writes its own slot of a pre-sized slice (no two writers
	// share an element), so no lock is needed and the order is deterministic.
	type entry struct {
		name string
		val  *oValue
	}
	entries := make([]entry, 0, len(target.keys))
	for i, name := range target.keys {
		entries = append(entries, entry{name: name, val: target.vals[i]})
	}
	checked := make([]mcpHealthIssue, len(entries))
	var wg sync.WaitGroup
	for i := range entries {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			iss, bad := mcpHealthCheckEntry(entries[i].name, entries[i].val, cfgPath, timeout)
			if bad {
				checked[i] = iss
			}
		}(i)
	}
	wg.Wait()
	for _, iss := range checked {
		if iss.Name != "" {
			rep.Issues = append(rep.Issues, iss)
		}
	}
	rep.Hidden = mcpHealthHiddenScan(regFile, projectRoot, target)
	return rep
}

// mcpHealthCheckEntry classifies one server entry and runs its check. The
// boolean reports "unhealthy" — a false always carries a zero issue.
func mcpHealthCheckEntry(name string, def *oValue, cfgPath string, timeout time.Duration) (mcpHealthIssue, bool) {
	fix := fmt.Sprintf("fix or remove the %q entry in %s", name, cfgPath)
	if def == nil || def.kind != 0 {
		return mcpHealthIssue{Name: name, Reason: "entry is not a JSON object", Fix: fix}, true
	}
	cmdV, _ := lookup2(def.object, "command")
	endpointV, _ := lookup2(def.object, "url")
	cmd := oStr(cmdV)
	endpoint := oStr(endpointV)
	switch {
	case endpoint != "":
		reason, ok := mcpHealthHTTPCheck(endpoint, timeout)
		if ok {
			return mcpHealthIssue{}, false
		}
		return mcpHealthIssue{Name: name, Reason: reason,
			Fix: fmt.Sprintf("check the server is running, or %s", fix)}, true
	case cmd != "":
		if !mcpHealthCommandExists(cmd) {
			return mcpHealthIssue{Name: name, Reason: fmt.Sprintf("command not found: %s", cmd),
				Fix: fmt.Sprintf("install %q, or %s", cmd, fix)}, true
		}
		argsV, _ := lookup2(def.object, "args")
		envV, _ := lookup2(def.object, "env")
		args := oStrList(argsV)
		entryEnv := oEnvPairs(envV)
		reason, ok := mcpHealthHandshake(cmd, args, entryEnv, timeout)
		if ok {
			return mcpHealthIssue{}, false
		}
		return mcpHealthIssue{Name: name, Reason: reason, Fix: fix}, true
	default:
		return mcpHealthIssue{Name: name, Reason: "entry has no command and no url", Fix: fix}, true
	}
}

// lookup2 is lookupKey with the nil-object guard a config entry walk needs.
func lookup2(o *oObject, k string) (*oValue, bool) {
	if o == nil {
		return nil, false
	}
	return lookupKey(o, k)
}

// mcpHealthCommandExists: a command carrying a slash is a path (stat it), a
// bare name is resolved through PATH exactly as exec would.
func mcpHealthCommandExists(cmd string) bool {
	if strings.Contains(cmd, "/") {
		return fileExists(cmd)
	}
	_, err := exec.LookPath(cmd)
	return err == nil
}

// mcpHealthHTTPCheck probes the endpoint: ANY HTTP response means the server
// answered (a 405/406 to a bare GET proves it is up — the probe is a liveness
// check, not an MCP handshake); a transport error is the failure.
func mcpHealthHTTPCheck(rawURL string, timeout time.Duration) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return fmt.Sprintf("invalid url %q", rawURL), false
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(rawURL)
	if err != nil {
		return fmt.Sprintf("endpoint did not answer — %s", clipReason(err.Error())), false
	}
	resp.Body.Close()
	return "", true
}

// mcpHealthHandshake spawns the server and runs one bounded initialize
// handshake: the request is written to the child's stdin, one response line
// is read from its stdout within the budget, and the child is killed either
// way (the health pass never keeps a server alive). The reason on failure
// carries the child's own first stderr line when there is one — the most
// useful half of "why is this broken" (a missing script's "can't open file"
// lands here verbatim).
func mcpHealthHandshake(command string, args []string, entryEnv []string, timeout time.Duration) (string, bool) {
	cmd := exec.Command(command, args...)
	if len(entryEnv) > 0 {
		cmd.Env = append(os.Environ(), entryEnv...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Sprintf("could not start: %v", err), false
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Sprintf("could not start: %v", err), false
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Sprintf("could not start: %v", err), false
	}
	if err := cmd.Start(); err != nil {
		return fmt.Sprintf("could not start: %v", err), false
	}
	// Drain the child's stderr concurrently into a bounded buffer — after
	// Kill+Wait the pipe is closed and this read ends; the captured head is
	// the failure reason when the server never spoke.
	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		io.CopyN(&stderrBuf, stderr, 4096)
		close(stderrDone)
	}()

	const initReq = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"agenty-health","version":"1"}}}` + "\n"
	// The request is ~200 bytes — far below the pipe buffer, so this write
	// cannot block; an EPIPE (the child already exited) is harmless here: the
	// read below fails and the reason says so.
	_, _ = stdin.Write([]byte(initReq))

	type readOut struct {
		line string
		err  error
	}
	ch := make(chan readOut, 1)
	go func() {
		line, rerr := bufio.NewReader(stdout).ReadString('\n')
		ch <- readOut{line, rerr}
	}()

	var (
		line     string
		rerr     error
		timedOut bool
	)
	select {
	case rr := <-ch:
		line, rerr = rr.line, rr.err
	case <-time.After(timeout):
		timedOut = true
	}
	_ = cmd.Process.Kill() // already-exited children error here — harmless
	_ = cmd.Wait()
	<-stderrDone

	if timedOut {
		return fmt.Sprintf("did not answer the initialize handshake within %s", timeout), false
	}
	if rerr != nil || strings.TrimSpace(line) == "" {
		if s := firstStderrLine(stderrBuf.String()); s != "" {
			return fmt.Sprintf("did not complete the initialize handshake — %s", s), false
		}
		return "did not complete the initialize handshake (no response)", false
	}
	var resp struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		return fmt.Sprintf("did not speak MCP (response is not JSON-RPC: %s)", clipReason(strings.TrimSpace(line))), false
	}
	id := strings.Trim(strings.TrimSpace(string(resp.ID)), `"`)
	if id != "1" {
		return fmt.Sprintf("did not answer the initialize request (id %s)", clipReason(id)), false
	}
	if len(resp.Result) == 0 && len(resp.Error) == 0 {
		return "did not answer the initialize request (no result)", false
	}
	return "", true
}

// ---------------------------------------------------------------------------
// the hidden-registration world
// ---------------------------------------------------------------------------

// mcpHealthHiddenScan compares the session's effective config against the
// registrations the user made elsewhere: the agent's registration file (the
// top-level mcpServers is the user scope; projects.<projectRoot>.mcpServers
// is this project's local scope) and the project's shared .mcp.json. A name
// registered in any of those but absent from the effective config is hidden
// from this session by --strict-mcp-config — reported once per name, in the
// order user → local → project. A missing or unparseable source is skipped
// silently (degrade honestly, never guess).
func mcpHealthHiddenScan(regFile, projectRoot string, effective *oObject) []mcpHealthHidden {
	inCfg := map[string]bool{}
	for _, k := range effective.keys {
		inCfg[k] = true
	}
	var out []mcpHealthHidden
	seen := map[string]bool{}
	add := func(name, where string) {
		if inCfg[name] || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, mcpHealthHidden{Name: name, Where: where})
	}
	if regFile != "" {
		if b, err := os.ReadFile(regFile); err == nil {
			if root, err := parseOrderedJSON(b); err == nil && root.kind == 0 {
				if ms, ok := lookup2(root.object, "mcpServers"); ok && ms.kind == 0 && ms.object != nil {
					for _, k := range ms.object.keys {
						add(k, regFile+" (user scope)")
					}
				}
				if projs, ok := lookup2(root.object, "projects"); ok && projs.kind == 0 && projs.object != nil && projectRoot != "" {
					if pj, ok := lookup2(projs.object, projectRoot); ok && pj.kind == 0 && pj.object != nil {
						if ms, ok := lookup2(pj.object, "mcpServers"); ok && ms.kind == 0 && ms.object != nil {
							for _, k := range ms.object.keys {
								add(k, regFile+" (this project)")
							}
						}
					}
				}
			}
		}
	}
	if projectRoot != "" {
		pjPath := filepath.Join(projectRoot, ".mcp.json")
		if b, err := os.ReadFile(pjPath); err == nil {
			if root, err := parseOrderedJSON(b); err == nil && root.kind == 0 {
				if ms, ok := lookup2(root.object, "mcpServers"); ok && ms.kind == 0 && ms.object != nil {
					for _, k := range ms.object.keys {
						add(k, ".mcp.json (project scope)")
					}
				}
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// the durable half — the audit findings store (LOCA-248 schema)
// ---------------------------------------------------------------------------

// mcpHealthAuditCfg is the store handle the spawn path writes through: the
// audit store lives under $HOME/.local/state/agenty/audit — the one cfg field
// the store reads. Built fresh per call (the wrapper has no watcher cfg).
func mcpHealthAuditCfg() cfg {
	return cfg{LCState: filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty")}
}

// mcpHealthFindingID is the finding's safe-name id: "mcp-" plus the server
// name with every character outside the safe alphabet folded to a dash. The
// prefix guarantees the first-character rule; the fold keeps a name with a
// space or slash file-name-safe.
func mcpHealthFindingID(name string) string {
	var b strings.Builder
	b.WriteString("mcp-")
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if isAlphaNum(ch) || ch == '.' || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('-')
		}
	}
	id := b.String()
	if len(id) > 128 {
		id = id[:128]
	}
	return id
}

// mcpHealthFileFindings files every unhealthy server into the audit store
// (area mcp, severity warning, scan_id spawn) — one open finding per server:
// a re-file is skipped while the store already holds the same id as new,
// seen or dismissed (the record stands; the user's dismissal is respected).
// An applied record that is still broken re-files — the fix did not hold.
// Every store failure is swallowed: the in-session flag already rode the
// banner, and a store write must never break the spawn.
func mcpHealthFileFindings(c cfg, rep mcpHealthReport, cfgPath string) {
	if len(rep.Issues) == 0 {
		return
	}
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		findings = nil // an unreadable store files nothing — failure-isolated
	}
	standing := map[string]bool{}
	for _, f := range findings {
		if f.Area == "mcp" && f.Status != "applied" {
			standing[f.ID] = true
		}
	}
	for _, iss := range rep.Issues {
		id := mcpHealthFindingID(iss.Name)
		if standing[id] {
			continue
		}
		f := auditFinding{
			ID:       id,
			ScanID:   "spawn",
			Area:     "mcp",
			Severity: "warning",
			Title:    fmt.Sprintf("MCP server %q is not working", iss.Name),
			Detail:   fmt.Sprintf("%s — declared in %s", iss.Reason, cfgPath),
			Action:   auditAction{Text: fmt.Sprintf("Fix or remove the %q entry in %s", iss.Name, cfgPath)},
			Status:   "new",
		}
		_ = auditAppendFinding(c, f)
	}
}

// ---------------------------------------------------------------------------
// the surfaces — the spawn banner and the watcher status table
// ---------------------------------------------------------------------------

// mcpHealthBannerText renders the in-session flag: one block naming every
// unhealthy server (reason + where to fix it) and every hidden registration,
// or "" when the pass found nothing. The block is the visible half of the
// flag — printed on the session-start surface, never only in a log. Every
// fix line already carries the config path, so the report alone renders it.
func mcpHealthBannerText(rep mcpHealthReport) string {
	if len(rep.Issues) == 0 && len(rep.Hidden) == 0 {
		return ""
	}
	var lines []string
	if n := len(rep.Issues); n > 0 {
		plural := "s"
		if n == 1 {
			plural = ""
		}
		lines = append(lines, wAmber(fmt.Sprintf(
			"mcp health: %d declared server%s not working — the session still starts, those tools are unavailable:", n, plural)))
		for _, iss := range rep.Issues {
			lines = append(lines, fmt.Sprintf("  - %s: %s", iss.Name, iss.Reason))
			lines = append(lines, fmt.Sprintf("      fix: %s", iss.Fix))
		}
	}
	if n := len(rep.Hidden); n > 0 {
		plural := "s"
		if n == 1 {
			plural = ""
		}
		lines = append(lines, wAmber(fmt.Sprintf(
			"mcp health: %d server%s registered but hidden from this session (--strict-mcp-config):", n, plural)))
		for _, h := range rep.Hidden {
			lines = append(lines, fmt.Sprintf("  - %s — registered in %s", h.Name, h.Where))
		}
	}
	return strings.Join(lines, "\n")
}

// mcpHealthStatusLine is the watch --status carrier: one discreet dim line
// under the status table when the audit store holds open (new/seen) mcp-area
// findings — the unhealthy-server state, named. An absent or unreadable store
// (every parity fixture's) renders nothing, so the byte-parity contract holds.
func mcpHealthStatusLine(c cfg) string {
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		return ""
	}
	var names []string
	for _, f := range findings {
		if f.Area == "mcp" && (f.Status == "new" || f.Status == "seen") {
			n := strings.TrimPrefix(f.ID, "mcp-")
			if n == "" {
				n = f.ID
			}
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return ""
	}
	plural := "s"
	if len(names) == 1 {
		plural = ""
	}
	return dim(fmt.Sprintf("mcp health: %d server%s not working — %s · agenty audit",
		len(names), plural, strings.Join(names, ", ")))
}

// ---------------------------------------------------------------------------
// small readers over the order-preserving JSON values
// ---------------------------------------------------------------------------

func oStr(v *oValue) string {
	if v != nil && v.kind == 2 {
		return v.str
	}
	return ""
}

func oStrList(v *oValue) []string {
	if v == nil || v.kind != 1 {
		return nil
	}
	var out []string
	for _, e := range v.array {
		if e.kind == 2 {
			out = append(out, e.str)
		}
	}
	return out
}

func oEnvPairs(v *oValue) []string {
	if v == nil || v.kind != 0 || v.object == nil {
		return nil
	}
	var out []string
	for i, k := range v.object.keys {
		if i >= len(v.object.vals) {
			continue
		}
		if val := v.object.vals[i]; val != nil && val.kind == 2 {
			out = append(out, k+"="+val.str)
		}
	}
	return out
}

// firstStderrLine is the child's first non-empty stderr line, clipped — the
// "why is this broken" evidence (a missing script's error lands here).
func firstStderrLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			return clipReason(ln)
		}
	}
	return ""
}

// clipReason keeps a reason readable: newlines folded, length capped.
func clipReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:157] + "..."
	}
	return s
}
