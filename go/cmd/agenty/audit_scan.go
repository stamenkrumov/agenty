package main

// The audit scan engine (LOCA-249, docs/PLAN-self-monitoring.md §2.1):
// `agenty audit scan` runs ONE pass — the deterministic collectors
// (audit_collect.go), then a one-shot run of the framework's own agent on the
// framework's own resolved endpoint, then ingest.
//
// THE LAUNCH PATH IS REUSED, NOT REINVENTED: the one-shot run spawns the
// framework's own wrapper (the same binary the watcher spawns — c.AgentyBin)
// with --in-session and the headless -p mode plus the brief as the prompt.
// The wrapper owns agent resolution, endpoint resolution, the env-roles
// exports and the exec; the scan owns nothing below that line. The scan
// resolves the agent and the endpoint ITSELF only to name them in the scan
// record and to fail honestly before spawning — the same resolve calls the
// wrapper makes, so the record can never disagree with the run.
//
// INGEST RE-VERIFIES EVERY PATCH: the brief tells the agent to craft each
// fix as a git-format diff and to self-verify it against the scratch copy
// (a copy of the apply root the harness makes and removes). On arrival the
// harness runs the SAME deterministic gate the apply button runs —
// git apply --check against the apply root. A patch that fails is dropped
// and the finding is kept WITHOUT the patch action, with the reason logged
// (scan record + one stderr line). A patch that passes ingest still applies
// later — both checks are the same check.
//
// The pass writes ONE scan record (scans/<scan_id>.json: when, duration,
// model, endpoint, counts, collector outcomes, drop/reject reasons) beside
// the findings. A scan never touches the live system beyond its own store
// directories: findings, patches, the scan record and the throwaway scratch
// copy it removes when the pass ends.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// auditScanDefaultTimeout bounds the one-shot agent run in seconds
// (AGENTY_AUDIT_SCAN_TIMEOUT overrides). The agent reads evidence and verifies
// patches in the scratch copy — minutes, not hours; the bound exists so a
// wedged run ends the pass honestly instead of hanging the timer that will
// one day fire this (LOCA-250).
const auditScanDefaultTimeout = 900

// auditScanPromptPath resolves the brief template (templates/audit/scan-prompt.md
// — the plan's components table): the env override first (tests, dev layouts),
// then the deployed share tree (copy mode), then the repo tree (dev layout),
// mirroring toolsCatalogPath's lookup shape. "" when none exists.
func auditScanPromptPath() string {
	if p := os.Getenv("AGENTY_AUDIT_SCAN_PROMPT"); p != "" {
		return p
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := filepath.Dir(exe)
	for _, cand := range []string{
		filepath.Join(base, "..", "share", "agenty", "audit", "scan-prompt.md"),
		filepath.Join(base, "..", "templates", "audit", "scan-prompt.md"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// auditScanID is the scan's identity — a safe name (it names the record file
// scans/<scan_id>.json): scan-<UTC compact stamp>.
func auditScanID(t time.Time) string {
	return "scan-" + t.UTC().Format("20060102T150405Z")
}

// ---------------------------------------------------------------------------
// the scan record
// ---------------------------------------------------------------------------

// auditAgentRunRecord is the agent half's outcome — ran, why not, how it ended.
type auditAgentRunRecord struct {
	Ran         bool   `json:"ran"`
	OK          bool   `json:"ok"`
	Reason      string `json:"reason,omitempty"` // why it did not run / why it failed
	ExitCode    int    `json:"exit_code"`
	StdoutBytes int    `json:"stdout_bytes"`
	StderrTail  string `json:"stderr_tail,omitempty"` // last 400 bytes — the wrapper's warnings
}

// auditScanCounts are the pass's tallies — the record's headline numbers.
type auditScanCounts struct {
	EvidenceBlocks   int `json:"evidence_blocks"`
	FindingsReturned int `json:"findings_returned"`
	FindingsStored   int `json:"findings_stored"`
	PatchesKept      int `json:"patches_kept"`
	PatchesDropped   int `json:"patches_dropped"`
	FindingsRejected int `json:"findings_rejected"`
}

// auditDropReason is one patch the harness refused at ingest, with its id
// (or "" when the finding never got one) and the reason (the git output).
type auditDropReason struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason"`
}

// auditRejectReason is one finding the store refused at ingest (schema), with
// the reason the store gave.
type auditRejectReason struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason"`
}

// auditScanRecord is scans/<scan_id>.json — one record per pass: when, how
// long, which model and endpoint, the collector outcomes, the agent run, the
// counts and every drop/reject with its reason. The shape is the plan's
// (§2.1 "when, how long, which model and endpoint, counts") plus the
// failure-isolation evidence the acceptance criteria demand.
type auditScanRecord struct {
	ScanID      string               `json:"scan_id"`
	StartedAt   string               `json:"started_at"`
	FinishedAt  string               `json:"finished_at"`
	DurationMS  int64                `json:"duration_ms"`
	Model       string               `json:"model"`
	Endpoint    string               `json:"endpoint"`
	EndpointID  string               `json:"endpoint_id"`
	EndpointSrc string               `json:"endpoint_source"` // registry | override | harness | none
	Agent       string               `json:"agent"`
	AgentBinary string               `json:"agent_binary"`
	LaunchBin   string               `json:"launch_bin"` // the wrapper the one-shot ran through
	Scratch     string               `json:"scratch"`
	Collectors  []auditEvidenceBlock `json:"collectors"`
	AgentRun    auditAgentRunRecord  `json:"agent_run"`
	Counts      auditScanCounts      `json:"counts"`
	Dropped     []auditDropReason    `json:"dropped"`
	Rejected    []auditRejectReason  `json:"rejected"`
	Notes       []string             `json:"notes,omitempty"`
}

// ---------------------------------------------------------------------------
// resolve — for the record and the honest pre-spawn fail
// ---------------------------------------------------------------------------

// auditResolveAgentForScan is resolveLaunchAgent's honest sibling: the same
// resolution (the AGENTY_AGENT override, the selection, the unseeded machine's
// compiled-in default) but it RETURNS the refusal instead of dying — the scan
// records it and exits with a reason of its own.
func auditResolveAgentForScan() (agentAdapter, string) {
	if id := os.Getenv("AGENTY_AGENT"); id != "" {
		a, ok, reason := resolveAgentOverride(id)
		if !ok {
			return agentAdapter{}, reason
		}
		return *a, ""
	}
	confDir := agentsConfDir()
	if _, err := os.Stat(filepath.Join(confDir, "agents.json")); err != nil {
		if os.IsNotExist(err) {
			return defaultAgentAdapter(), "" // the unseeded machine's world
		}
		return agentAdapter{}, fmt.Sprintf("agents.json unreadable: %v", err)
	}
	outcome, err := agentsResolveAgent(confDir)
	if err != nil {
		return agentAdapter{}, err.Error()
	}
	if outcome.Adapter == nil {
		return agentAdapter{}, outcome.Reason
	}
	return *outcome.Adapter, ""
}

// ---------------------------------------------------------------------------
// the pass
// ---------------------------------------------------------------------------

// auditCmdScan dispatches the pass. Manual (no flag): the lock applies and
// contention refuses honestly — a terminal never hangs on another pass.
// `--timer` (LOCA-250 — what agenty-audit.service runs): the scheduler
// wrapper around the same pass — busy deferral with a bounded retry window,
// the pass lock folded into the retry, the outcome recorded in
// scheduler.json. Exit for both: 0 when the agent half ran and its output
// parsed (zero findings is a clean bill, not a failure); 1 when the pass
// could not complete the agent half (no launch path, no agent, no endpoint,
// no brief, a failed run, unparseable output). A timer pass whose retry
// window a busy box exhausted exits 0 — the honest skip the maintenance
// watcher's skipped cycle makes; the reason is recorded, the next fire
// retries.
func auditCmdScan(args []string, jsonOut bool) {
	timer := false
	for _, a := range args {
		if a == "--timer" {
			timer = true
			continue
		}
		auditFail(jsonOut, "", fmt.Sprintf("agenty audit scan takes no arguments (got %q)", a))
	}
	c := loadCfg()
	scanStart := time.Now().UTC()
	if timer {
		auditScanScheduled(c, scanStart, jsonOut) // exits with the pass verdict
		return
	}
	// The manual pass: the pass lock serialises it against a timer pass
	// (two passes never overlap — LOCA-141's discipline, audit_sched.go).
	hold, err := auditTryPassLock(c)
	if err != nil {
		auditFail(jsonOut, "", err.Error())
	}
	rec, code := auditRunPass(c, scanStart, jsonOut)
	hold()
	auditSaveSchedState(c, auditSchedPass{
		Kind: "manual", Outcome: auditOutcomeForCode(code),
		At:     time.Now().UTC().Format(time.RFC3339),
		Reason: rec.AgentRun.Reason,
		ScanID: rec.ScanID,
	})
	os.Exit(code)
}

// auditRunPass runs ONE pass — the collectors (audit_collect.go), the brief,
// the one-shot agent run, the ingest — writes the scan record and returns it
// with the pass's exit code. It NEVER exits: the manual CLI path and the
// scheduler path (LOCA-250) each own their exit and the scheduler state
// around it — the pre-scheduler auditCmdScan owned its own os.Exit, which a
// wrapping gate could not survive (the handoff's "pass-lock seam").
func auditRunPass(c cfg, scanStart time.Time, jsonOut bool) (*auditScanRecord, int) {
	scanID := auditScanID(scanStart)
	rec := auditScanRecord{
		ScanID:    scanID,
		StartedAt: scanStart.Format(time.RFC3339),
		LaunchBin: c.AgentyBin,
	}

	// fail is the honest-fail path before the agent half can run: the reason
	// goes into the record, the record is written, the summary printed, exit
	// code 1 — the caller exits (auditScanFail's shape, minus its os.Exit).
	fail := func(reason string) (*auditScanRecord, int) {
		rec.AgentRun = auditAgentRunRecord{Reason: reason}
		auditFinishScan(c, scanID, scanStart, &rec, jsonOut, 1)
		return &rec, 1
	}

	// ---- 1. the apply root: the repository patches verify against (and the
	// scratch copy is made from). Unresolvable is a NOTE, not a death — the
	// evidence half still runs; patches then drop at ingest with the reason.
	applyRoot, rootErr := auditApplyRoot()
	if rootErr != nil {
		rec.Notes = append(rec.Notes, rootErr.Error())
		applyRoot = ""
	}
	repoRoot := applyRoot

	// ---- 2. the deterministic half — every collector failure-isolated.
	ctx := &auditCollectCtx{C: c, ConfDir: agentsConfDir(), RepoRoot: repoRoot}
	rec.Collectors = auditRunCollectors(auditCollectors, ctx)
	rec.Counts.EvidenceBlocks = len(rec.Collectors)

	// ---- 3. the brief template — the agent half cannot run without it.
	tmplPath := auditScanPromptPath()
	if tmplPath == "" {
		return fail("scan brief template not found (set AGENTY_AUDIT_SCAN_PROMPT or deploy templates/audit/scan-prompt.md)")
	}
	tmplRaw, err := os.ReadFile(tmplPath)
	if err != nil {
		return fail(fmt.Sprintf("scan brief unreadable (%s): %v", tmplPath, err))
	}

	// ---- 4. resolve the agent and the endpoint — for the record and the
	// honest fail. The wrapper resolves again at spawn; same calls, same
	// inputs, so the record cannot disagree with the run.
	agent, agentErr := auditResolveAgentForScan()
	if agentErr != "" {
		return fail("agent does not resolve: " + agentErr)
	}
	rec.Agent = agent.ID
	rec.AgentBinary = agent.Binary
	if _, err := exec.LookPath(agent.Binary); err != nil {
		return fail(fmt.Sprintf("agent binary %q not found on PATH", agent.Binary))
	}
	epOutcome, epErr := endpointsResolve(agentsConfDir(), os.Getenv, defaultEndpointProbe)
	if epErr != nil {
		return fail("endpoint resolution failed: " + epErr.Error())
	}
	switch {
	case epOutcome.Override != nil:
		rec.EndpointSrc, rec.Endpoint, rec.Model = "override", epOutcome.Override.BaseURL, epOutcome.Override.Model
	case epOutcome.Endpoint != nil:
		rec.EndpointSrc, rec.Endpoint = "registry", epOutcome.Endpoint.BaseURL
		rec.EndpointID, rec.Model = epOutcome.Endpoint.ID, epOutcome.Endpoint.Model
	case epOutcome.Instance == instanceHarness:
		rec.EndpointSrc = "harness" // the subscription decides; no endpoint to name
	default:
		// A seeded registry that resolves to nothing: the wrapper would die on
		// it (the launch-surface refusal) — the scan says so before spawning.
		return fail("no endpoint resolves: " + epOutcome.Reason)
	}

	// ---- 5. the scratch copy — what the agent verifies patches against. Made
	// from the apply root, removed when the pass ends (defer). Stale scratch
	// dirs from killed passes (older than a day) are cleaned first.
	scratch := ""
	auditScratchCleanStale(c)
	if applyRoot != "" {
		if st, err := os.Stat(applyRoot); err == nil && st.IsDir() {
			parent := filepath.Join(auditDir(c), "scratch")
			scratch = filepath.Join(parent, scanID)
			os.MkdirAll(parent, 0o755)
			if out, err := exec.Command("cp", "-a", applyRoot, scratch).CombinedOutput(); err != nil {
				rec.Notes = append(rec.Notes, fmt.Sprintf("scratch copy failed: %s %s", strings.TrimSpace(string(out)), err))
				scratch = ""
			}
		}
	}
	if scratch != "" {
		// Cleanup is explicit at the end of the pass, NOT a defer: the pass
		// ends in os.Exit, which runs no defers.
		rec.Scratch = scratch
	}

	// ---- 6. render the brief and run the one-shot.
	evidenceJSON, err := json.Marshal(rec.Collectors)
	if err != nil {
		rec.Notes = append(rec.Notes, fmt.Sprintf("evidence encoding failed: %v", err))
	}
	scratchNote := scratch
	if scratchNote == "" {
		scratchNote = "(unavailable — no repository root resolved; craft patches carefully — the harness still verifies every one)"
	}
	brief := strings.ReplaceAll(string(tmplRaw), "{{EVIDENCE}}", string(evidenceJSON))
	brief = strings.ReplaceAll(brief, "{{SCAN_ID}}", scanID)
	brief = strings.ReplaceAll(brief, "{{SCRATCH}}", scratchNote)

	run, runStdout := auditRunOneShot(c, agent, brief, scratch, repoRoot)
	rec.AgentRun = run

	// ---- 7. ingest — parse, verify every patch against the apply root, store.
	if run.OK {
		auditIngestScan(c, scanID, runStdout, applyRoot, &rec)
	}

	// The record is written and the summary printed; THEN the scratch copy
	// goes with the pass. The record and the code come back to the caller —
	// it owns the exit and the scheduler state (LOCA-250).
	code := auditFinishScan(c, scanID, scanStart, &rec, jsonOut, exitCodeForScan(&rec))
	if scratch != "" {
		os.RemoveAll(scratch)
	}
	return &rec, code
}

// exitCodeForScan is the pass's verdict: 0 when the agent half ran and its
// output parsed — zero findings is a clean bill, not a failure; 1 otherwise.
func exitCodeForScan(rec *auditScanRecord) int {
	if rec.AgentRun.Ran && rec.AgentRun.OK {
		return 0
	}
	return 1
}

// auditRunOneShot is the one-shot agent run: the framework's own wrapper
// (c.AgentyBin) with --in-session, the headless -p mode and the brief as the
// prompt — the launch path the watcher's headless spawns use, reused whole.
// AGENTY_MCP=off rides along: the audit agent needs no MCP servers, and off
// keeps the wrapper from writing any config beside the scan's own store
// (the pass touches nothing else — an acceptance criterion). LC_WORKER=1 marks
// the run automated, exactly like the watcher's spawns.
func auditRunOneShot(c cfg, agent agentAdapter, brief, scratch, repoRoot string) (auditAgentRunRecord, string) {
	run := auditAgentRunRecord{}
	launchBin := c.AgentyBin
	if _, err := os.Stat(launchBin); err != nil {
		run.Reason = fmt.Sprintf("launch path %q is missing: %v", launchBin, err)
		return run, ""
	}
	run.Ran = true

	// The working directory: the scratch copy when it exists (the agent works
	// where it verifies), else the repository root, else inherited.
	dir := ""
	if scratch != "" {
		dir = scratch
	} else if repoRoot != "" {
		dir = repoRoot
	}

	env := append(os.Environ(), "LC_WORKER=1", "AGENTY_MCP=off")
	timeout := time.Duration(auditScanTimeoutSeconds()) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, launchBin, "--in-session", "-p", brief)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	run.StdoutBytes = stdout.Len()
	tail := strings.TrimSpace(stderr.String())
	if len(tail) > 400 {
		tail = tail[len(tail)-400:]
	}
	run.StderrTail = tail
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			run.Reason = fmt.Sprintf("the agent run exceeded %v and was killed", timeout)
			return run, ""
		}
		if ee, ok := err.(*exec.ExitError); ok {
			run.ExitCode = ee.ExitCode()
			run.Reason = fmt.Sprintf("the agent run exited %d", run.ExitCode)
		} else {
			run.Reason = fmt.Sprintf("the agent run failed: %v", err)
		}
		return run, ""
	}
	run.OK = true
	return run, stdout.String()
}

// auditScanTimeoutSeconds reads AGENTY_AUDIT_SCAN_TIMEOUT (positive seconds;
// anything else falls back to the default).
func auditScanTimeoutSeconds() int {
	if v := os.Getenv("AGENTY_AUDIT_SCAN_TIMEOUT"); v != "" {
		if n, err := atoiSafe(v); err == nil && n > 0 {
			return n
		}
	}
	return auditScanDefaultTimeout
}

// auditScratchCleanStale removes scratch dirs older than a day — what a pass
// killed before its defer could run leaves behind. Best effort, never fatal.
func auditScratchCleanStale(c cfg) {
	parent := filepath.Join(auditDir(c), "scratch")
	ents, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if st, err := e.Info(); err == nil && st.ModTime().Before(cutoff) {
			os.RemoveAll(filepath.Join(parent, e.Name()))
		}
	}
}

// ---------------------------------------------------------------------------
// ingest
// ---------------------------------------------------------------------------

// auditParseAgentFindings pulls the findings array out of the agent's output:
// fences stripped, the outermost [...] extracted (the brief says JSON only —
// this is leniency for the fence case, nothing more), one JSON object per
// array element. A top level that is not an array is an error.
func auditParseAgentFindings(stdout string) ([]json.RawMessage, error) {
	s := strings.TrimSpace(stdout)
	for _, fence := range []string{"```json", "```JSON", "```"} {
		if strings.HasPrefix(s, fence) {
			s = strings.TrimSpace(strings.TrimPrefix(s, fence))
			break
		}
	}
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	i := strings.Index(s, "[")
	j := strings.LastIndex(s, "]")
	if i < 0 || j <= i {
		return nil, fmt.Errorf("no JSON array in the agent's output")
	}
	var raws []json.RawMessage
	if err := json.Unmarshal([]byte(s[i:j+1]), &raws); err != nil {
		return nil, fmt.Errorf("the agent's output is not a findings array: %w", err)
	}
	return raws, nil
}

// auditIngestScan stores the agent's findings: every patch re-verified with
// the same git apply --check the apply button runs, drops that fail, keeps
// findings whose patch failed WITHOUT the patch action and a logged reason,
// and lets the store's own validation have the last word (a rejection is a
// logged reason, never a bare refusal).
func auditIngestScan(c cfg, scanID, stdout, applyRoot string, rec *auditScanRecord) {
	raws, err := auditParseAgentFindings(stdout)
	if err != nil {
		rec.AgentRun.OK = false
		rec.AgentRun.Reason = err.Error()
		return
	}
	rec.Counts.FindingsReturned = len(raws)

	// Existing ids — a scan finding must not collide with what the store
	// already holds (the id IS the patch file name).
	existing, _, _ := auditLoadFindings(c)
	used := map[string]bool{}
	for _, f := range existing {
		used[f.ID] = true
	}

	for i, raw := range raws {
		var f auditFinding
		if err := json.Unmarshal(raw, &f); err != nil {
			rec.Counts.FindingsRejected++
			rec.Rejected = append(rec.Rejected, auditRejectReason{Reason: fmt.Sprintf("element %d is not a finding object: %v", i+1, err)})
			continue
		}
		// The harness owns identity and status: scan id, now, new.
		f.ScanID = scanID
		f.TS = time.Now().UTC().Format(time.RFC3339)
		f.Status = "new"
		f.ID = auditUniqueID(f.ID, scanID, i, used)
		used[f.ID] = true

		// The patch: diff text on arrival → stored file → re-verified against
		// the apply root. A failure drops the PATCH, keeps the FINDING.
		if f.Action.Patch != "" {
			patchFile := filepath.Join(auditPatchesDir(c), f.ID+".patch")
			if err := auditSavePatch(c, f.ID, []byte(f.Action.Patch)); err != nil {
				rec.Counts.FindingsRejected++
				rec.Rejected = append(rec.Rejected, auditRejectReason{ID: f.ID, Title: f.Title, Reason: err.Error()})
				continue
			}
			if applyRoot == "" {
				os.Remove(patchFile)
				f.Action.Patch = ""
				f.Action.Text = withDropNote(f.Action.Text, "no apply target — patch not verified")
				rec.Counts.PatchesDropped++
				rec.Dropped = append(rec.Dropped, auditDropReason{ID: f.ID, Title: f.Title, Reason: "no apply target — patch not verified"})
			} else if out, err := auditGitApply(applyRoot, patchFile, true); err != nil {
				os.Remove(patchFile) // dropped means dropped — no orphan file
				f.Action.Patch = ""
				reason := auditApplyReason(out)
				f.Action.Text = withDropNote(f.Action.Text, "patch dropped at ingest: "+reason)
				rec.Counts.PatchesDropped++
				rec.Dropped = append(rec.Dropped, auditDropReason{ID: f.ID, Title: f.Title, Reason: reason})
				fmt.Fprintf(os.Stderr, "audit scan: patch for %s dropped (%s)\n", f.ID, reason)
			} else {
				f.Action.Patch = "patches/" + f.ID + ".patch"
				rec.Counts.PatchesKept++
			}
		}

		if err := auditAppendFinding(c, f); err != nil {
			// The store refused — clean the patch file it may have written.
			if f.Action.Patch != "" {
				os.Remove(filepath.Join(auditDir(c), f.Action.Patch))
			}
			rec.Counts.FindingsRejected++
			rec.Rejected = append(rec.Rejected, auditRejectReason{ID: f.ID, Title: f.Title, Reason: err.Error()})
			fmt.Fprintf(os.Stderr, "audit scan: finding %s rejected: %v\n", f.ID, err)
			continue
		}
		rec.Counts.FindingsStored++
	}
}

// auditUniqueID keeps the agent's id when it is safe, suffixing a collision
// ("taken" → "taken-2"); an id the store cannot use (missing, unsafe,
// traversal-shaped) becomes a generated <scan_id>-<n>, skipping past anything
// already in use. The id is a file name and must stay unique in the store.
func auditUniqueID(candidate, scanID string, i int, used map[string]bool) string {
	if auditSafeName(candidate) {
		id := candidate
		for n := 2; used[id]; n++ {
			id = fmt.Sprintf("%s-%d", candidate, n)
		}
		return id
	}
	for n := i + 1; ; n++ {
		id := fmt.Sprintf("%s-%d", scanID, n)
		if !used[id] {
			return id
		}
	}
}

// withDropNote appends the drop reason to an action's text — the finding stays
// readable on its own ("fix: <text> (patch dropped at ingest: <reason>)").
func withDropNote(text, note string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return note
	}
	return text + " (" + note + ")"
}

// auditApplyReason trims git's output to the one line the logged reason
// carries (firstLine keeps it one line); empty output falls back to the
// generic reason so a silent git failure still says something.
func auditApplyReason(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "git apply --check failed"
	}
	return firstLine(s)
}

// auditFinishScan closes the record: finished stamp, duration, the record
// write (best effort — a failed record write never breaks the pass), the
// summary output and the exit.
func auditFinishScan(c cfg, scanID string, start time.Time, rec *auditScanRecord, jsonOut bool, code int) int {
	end := time.Now().UTC()
	rec.FinishedAt = end.Format(time.RFC3339)
	rec.DurationMS = end.Sub(start).Milliseconds()
	if err := auditWriteScanRecord(c, scanID, rec); err != nil {
		rec.Notes = append(rec.Notes, fmt.Sprintf("scan record write failed: %v", err))
	}
	if jsonOut {
		b, _ := json.MarshalIndent(rec, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("scan %s — %s\n", scanID, humanDuration(rec.DurationMS))
		src := rec.EndpointSrc
		ep := rec.Endpoint
		if ep == "" {
			ep = "(none)"
		}
		fmt.Printf("agent %s via %s — endpoint %s [%s], model %q\n", rec.Agent, rec.AgentBinary, ep, src, rec.Model)
		problems := 0
		for _, blk := range rec.Collectors {
			if !blk.OK {
				problems++
			}
		}
		fmt.Printf("evidence: %d collector block(s), %d with problems\n", rec.Counts.EvidenceBlocks, problems)
		if rec.AgentRun.Ran {
			fmt.Printf("findings: %d stored — %d with patches kept, %d patches dropped, %d rejected\n",
				rec.Counts.FindingsStored, rec.Counts.PatchesKept, rec.Counts.PatchesDropped, rec.Counts.FindingsRejected)
		} else if rec.AgentRun.Reason != "" {
			fmt.Printf("agent run did not complete: %s\n", rec.AgentRun.Reason)
		}
		for _, n := range rec.Notes {
			fmt.Printf("note: %s\n", n)
		}
		fmt.Printf("scan record: %s\n", filepath.Join(auditScansDir(c), scanID+".json"))
	}
	return code
}

// humanDuration renders milliseconds for the summary line.
func humanDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
}
