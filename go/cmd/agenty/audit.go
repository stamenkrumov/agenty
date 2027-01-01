package main

// The self-audit findings store (LOCA-248, docs/PLAN-self-monitoring.md
// §2.2). The framework's setup rots silently; the audit (story LOCA-247)
// turns what something on this box already knows into findings a human can
// see and act on. This file is the store the scan fills and the CLI, the
// hint line and (later) the web UI read — the same file shape as the
// notification stream beside it: ONE JSON object per finding appended to
// ~/.local/state/agenty/audit/findings.jsonl, patches as
// patches/<id>.patch, one scan record per pass as scans/<scan_id>.json.
//
// Every line carries the full schema, always present (no omitempty — a
// consumer may rely on the key being there, even when the value is ""):
//
//	id       — a safe name, unique per finding (also its patch file name)
//	scan_id  — the scan that produced it ("manual" for hand-filed findings)
//	ts       — RFC3339 UTC, when the finding was recorded
//	area     — prompts | watchers | flows | endpoints | config | engine | repo
//	severity — info | warning | error
//	title    — short human line
//	detail   — the context (evidence, counts, reasons)
//	action   — {text, patch}: what to do, and the git-format patch file
//	           (path inside the store) when the fix is deterministic
//	status   — new | seen | applied | dismissed
//
// INGEST IS STRICT: a malformed finding is refused with a reason naming the
// bad field, never written. A corrupt line that reaches the file anyway
// (hand edit, a crash mid-write) is never silently dropped either: every
// read reports it with its line number and reason, and a status rewrite
// carries the raw line forward.
//
// Rotation mirrors events.log (notify.go): the log is size-capped (1 MiB;
// AGENTY_AUDIT_MAX_BYTES overrides) and at the cap becomes findings.jsonl.1
// — ONE backup generation — with a fresh file after it. Scan records cap
// at auditMaxScans (oldest first out). A failed rename or write never
// breaks the surrounding decision.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// auditDefaultMaxBytes is the findings.jsonl size cap before rotation
	// (the same shape as the event stream's cap).
	auditDefaultMaxBytes = 1 << 20 // 1 MiB

	// auditMaxScans is how many scan records the store keeps; older ones
	// rotate out oldest-first.
	auditMaxScans = 30

	// auditApplyTimeout bounds a single git apply invocation.
	auditApplyTimeout = 60 * time.Second
)

// auditAreas / auditSeverities / auditStatuses are the v1 vocabulary. A
// new value is a deliberate act: ingest refuses anything else, so a typo in
// a call site cannot invent a new dialect.
//
// "mcp" joined with LOCA-257 (the spawn-time MCP health pass files the
// unhealthy servers it detects here — one open finding per server, so the
// flag has a durable record with an action beside the in-session banner).
//
// "bootstrap" joined with LOCA-280 (story LOCA-273 outcome 4): the bootstrap
// autosetup writes one finding per project per OPEN gap here, so the audit
// faces carry what the daily pass detected and what it filed (plan §4.4 —
// the existing faces carry bootstrap findings; the dashboard's baseline card
// is the one new face, reading the state store through the panel API).
var (
	auditAreas      = []string{"prompts", "watchers", "flows", "endpoints", "config", "engine", "repo", "mcp", "bootstrap"}
	auditSeverities = []string{"info", "warning", "error"}
	auditStatuses   = []string{"new", "seen", "applied", "dismissed"}
)

// auditSeverityOrder is the render order — the worst first.
var auditSeverityOrder = []string{"error", "warning", "info"}

// auditFinding is one line of the store. Field order is the JSON order —
// consumers read lines as-is and the shape is stable for them.
type auditFinding struct {
	ID       string      `json:"id"`
	ScanID   string      `json:"scan_id"`
	TS       string      `json:"ts"`
	Area     string      `json:"area"`
	Severity string      `json:"severity"`
	Title    string      `json:"title"`
	Detail   string      `json:"detail"`
	Action   auditAction `json:"action"`
	Status   string      `json:"status"`
	// Task is the machine-readable board-task id a finding is about — the
	// bootstrap area carries the filed setup task here (LOCA-280) so the
	// faces can offer "View task" without parsing prose. Optional: with
	// omitempty every line written before LOCA-280 marshals byte-identically.
	Task string `json:"task,omitempty"`
}

// auditAction is the fix half of a finding: a text description always, and
// the stored git-format patch (a path inside the audit store) when the fix
// is deterministic. Apply runs the patch through git and nothing else — no
// model at apply time (plan §6).
type auditAction struct {
	Text  string `json:"text"`
	Patch string `json:"patch"`
}

// auditMalformed is one unreadable line of findings.jsonl, kept with its
// raw text so a rewrite can carry it forward and every read can report it.
type auditMalformed struct {
	Line   int
	Reason string
	Raw    string
}

// ---------------------------------------------------------------------------
// paths
// ---------------------------------------------------------------------------

func auditDir(c cfg) string { return filepath.Join(c.LCState, "audit") }

func auditFindingsPath(c cfg) string { return filepath.Join(auditDir(c), "findings.jsonl") }

func auditPatchesDir(c cfg) string { return filepath.Join(auditDir(c), "patches") }

func auditScansDir(c cfg) string { return filepath.Join(auditDir(c), "scans") }

// ---------------------------------------------------------------------------
// validation
// ---------------------------------------------------------------------------

// auditSafeName is the id/scan_id/patch-name rule: letters, digits, dot,
// underscore and dash, starting alphanumeric, at most 128 bytes. The id is
// a FILE NAME (patches/<id>.patch, scans/<scan_id>.json), so traversal and
// separators are refused here — at ingest, not at resolve time.
func auditSafeName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	if !isAlphaNum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if !isAlphaNum(ch) && ch != '.' && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}

func isAlphaNum(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
}

// auditPatchRefValid is the action.patch rule: exactly "patches/<safe
// name>" — one level inside the store's patch dir, nothing that escapes it.
func auditPatchRefValid(ref string) bool {
	if ref == "" {
		return true
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "..") {
		return false
	}
	if filepath.Clean(ref) != ref {
		return false // double slashes, trailing dots, embedded ".." — refused
	}
	parts := strings.Split(ref, "/")
	if len(parts) != 2 || parts[0] != "patches" {
		return false
	}
	return auditSafeName(parts[1])
}

func inList(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// auditValidateFinding is the ingest gate: every schema rule in one place,
// the error naming the bad field (a rejection is a logged reason, never a
// bare refusal).
func auditValidateFinding(f auditFinding) error {
	if !auditSafeName(f.ID) {
		return fmt.Errorf("id %q: must be a safe name (letters, digits, . _ -, first char alphanumeric, at most 128 bytes)", f.ID)
	}
	if !auditSafeName(f.ScanID) {
		return fmt.Errorf("scan_id %q: must be a safe name (letters, digits, . _ -, first char alphanumeric, at most 128 bytes)", f.ScanID)
	}
	if _, err := time.Parse(time.RFC3339, f.TS); err != nil {
		return fmt.Errorf("ts %q: must be RFC3339", f.TS)
	}
	if !inList(auditAreas, f.Area) {
		return fmt.Errorf("area %q: must be one of %s", f.Area, strings.Join(auditAreas, "|"))
	}
	if !inList(auditSeverities, f.Severity) {
		return fmt.Errorf("severity %q: must be one of %s", f.Severity, strings.Join(auditSeverities, "|"))
	}
	if strings.TrimSpace(f.Title) == "" {
		return fmt.Errorf("title: required")
	}
	if !auditPatchRefValid(f.Action.Patch) {
		return fmt.Errorf("action.patch %q: must be patches/<name> inside the audit store", f.Action.Patch)
	}
	if !inList(auditStatuses, f.Status) {
		return fmt.Errorf("status %q: must be one of %s", f.Status, strings.Join(auditStatuses, "|"))
	}
	return nil
}

// ---------------------------------------------------------------------------
// read / write
// ---------------------------------------------------------------------------

// auditMaxBytes resolves the rotation cap (AGENTY_AUDIT_MAX_BYTES, positive
// ints only; anything else falls back to the 1 MiB default) — the same
// shape as the event stream's knob.
func auditMaxBytes() int {
	if v := os.Getenv("AGENTY_AUDIT_MAX_BYTES"); v != "" {
		if n, err := atoiSafe(v); err == nil && n > 0 {
			return n
		}
	}
	return auditDefaultMaxBytes
}

// auditAppendFinding writes one finding — the ingest path. Validation runs
// first (a rejected finding writes nothing, not even the directory), then
// the patch-integrity check (a finding referencing a patch file that was
// never stored is refused), then the rotate-before-append the journal
// shape requires.
func auditAppendFinding(c cfg, f auditFinding) error {
	if f.TS == "" {
		f.TS = time.Now().UTC().Format(time.RFC3339)
	}
	if f.Status == "" {
		f.Status = "new"
	}
	if err := auditValidateFinding(f); err != nil {
		return fmt.Errorf("audit: finding rejected: %w", err)
	}
	if f.Action.Patch != "" {
		if _, err := os.Stat(filepath.Join(auditDir(c), f.Action.Patch)); err != nil {
			return fmt.Errorf("audit: finding %s rejected: patch file missing: %s", f.ID, f.Action.Patch)
		}
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	path := auditFindingsPath(c)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Rotate before appending: at the cap the file becomes the single backup
	// generation and the next append starts a fresh one (notify.go's shape).
	if st, err := os.Stat(path); err == nil && st.Size() >= int64(auditMaxBytes()) {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := fh.WriteString(string(b) + "\n"); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

// auditLoadFindings reads the log: the parseable findings plus every
// malformed line with its number, reason and raw text. An absent file is
// the not-yet-audited state, not an error, and a read never creates
// anything. A line is malformed when it is not one JSON object OR when the
// object breaks the schema — both are reported, never silently dropped.
func auditLoadFindings(c cfg) ([]auditFinding, []auditMalformed, error) {
	b, err := os.ReadFile(auditFindingsPath(c))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var ok []auditFinding
	var bad []auditMalformed
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var f auditFinding
		if err := json.Unmarshal([]byte(ln), &f); err != nil {
			bad = append(bad, auditMalformed{Line: i + 1, Reason: fmt.Sprintf("not one JSON object: %v", err), Raw: ln})
			continue
		}
		if err := auditValidateFinding(f); err != nil {
			bad = append(bad, auditMalformed{Line: i + 1, Reason: err.Error(), Raw: ln})
			continue
		}
		ok = append(ok, f)
	}
	return ok, bad, nil
}

// auditRewrite writes the store back: every valid finding (with whatever
// status it now carries) followed by the malformed lines VERBATIM — a
// status change never silently drops a corrupt line, and every read
// reports it again.
func auditRewrite(c cfg, findings []auditFinding, bad []auditMalformed) error {
	path := auditFindingsPath(c)
	var sb strings.Builder
	for _, f := range findings {
		b, err := json.Marshal(f)
		if err != nil {
			return err
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	for _, m := range bad {
		sb.WriteString(m.Raw)
		sb.WriteByte('\n')
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

// auditSetStatus moves one finding to a new status and rewrites the store.
// An unknown id changes nothing (found=false); a missing store is not an
// error. The malformed lines survive the rewrite (auditRewrite).
func auditSetStatus(c cfg, id, status string) (bool, error) {
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		return false, err
	}
	found := false
	for i := range findings {
		if findings[i].ID == id {
			findings[i].Status = status
			found = true
		}
	}
	if !found {
		return false, nil
	}
	if err := auditRewrite(c, findings, bad); err != nil {
		return false, err
	}
	return true, nil
}

// auditMarkSeen moves every "new" finding to "seen" — what `agenty audit`
// does when it lists. Returns how many it moved (0 = nothing to rewrite).
func auditMarkSeen(c cfg, findings []auditFinding, bad []auditMalformed) (int, error) {
	moved := 0
	for i := range findings {
		if findings[i].Status == "new" {
			findings[i].Status = "seen"
			moved++
		}
	}
	if moved == 0 {
		return 0, nil
	}
	return moved, auditRewrite(c, findings, bad)
}

// auditUnseenCount is the number the hint line and (later) the web UI's
// badge read. Read-only: an absent store is zero and creates nothing.
func auditUnseenCount(c cfg) (int, error) {
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range findings {
		if f.Status == "new" {
			n++
		}
	}
	return n, nil
}

// auditHintLine is the discreet nudge: one dim line for the status-rendering
// commands, empty when there is nothing unseen. The count is the same one
// the web UI badge will read.
func auditHintLine(c cfg) string {
	n, err := auditUnseenCount(c)
	if err != nil || n == 0 {
		return ""
	}
	plural := "s"
	if n == 1 {
		plural = ""
	}
	return dim(fmt.Sprintf("%d new audit finding%s — agenty audit", n, plural))
}

// ---------------------------------------------------------------------------
// patches and scan records
// ---------------------------------------------------------------------------

// auditSavePatch stores a patch file under patches/. The id follows the
// safe-name rule (it IS the file name); the content is the git-format diff
// verbatim — apply runs it through git and nothing else.
func auditSavePatch(c cfg, id string, content []byte) error {
	if !auditSafeName(id) {
		return fmt.Errorf("audit: patch id %q is not a safe name", id)
	}
	dir := auditPatchesDir(c)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, id+".patch"), content, 0o644)
}

// auditPatchPath resolves a finding's action.patch inside the store. The
// reference was validated at ingest; this re-checks (a hand-edited line
// must not resolve outside the patch dir either) and returns "" for a
// finding that carries no patch.
func auditPatchPath(c cfg, f auditFinding) (string, error) {
	if f.Action.Patch == "" {
		return "", nil
	}
	if !auditPatchRefValid(f.Action.Patch) {
		return "", fmt.Errorf("audit: finding %s: action.patch %q must be patches/<name> inside the audit store", f.ID, f.Action.Patch)
	}
	return filepath.Join(auditDir(c), f.Action.Patch), nil
}

// auditWriteScanRecord stores one scan record (when, how long, which model
// and endpoint, counts — the shape is the scan engine's, LOCA-249) and caps
// the record dir: the OLDEST records beyond auditMaxScans rotate out.
func auditWriteScanRecord(c cfg, scanID string, rec any) error {
	if !auditSafeName(scanID) {
		return fmt.Errorf("audit: scan id %q is not a safe name", scanID)
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	dir := auditScansDir(c)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, scanID+".json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	// cap: oldest first out (mtime order — the write instant is the record's
	// own time)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type scored struct {
		name string
		mt   time.Time
	}
	var all []scored
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if st, err := e.Info(); err == nil {
			all = append(all, scored{name: e.Name(), mt: st.ModTime()})
		}
	}
	if len(all) <= auditMaxScans {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mt.Before(all[j].mt) })
	for _, s := range all[:len(all)-auditMaxScans] {
		os.Remove(filepath.Join(dir, s.name)) // best effort — the cap is hygiene
	}
	return nil
}

// ---------------------------------------------------------------------------
// apply target
// ---------------------------------------------------------------------------

// auditApplyRoot is the tree a stored patch applies to: the framework
// repository — the source of truth every deploy copies from. Resolution:
// AGENTY_AUDIT_REPO when set, else the repository the command runs inside
// (git rev-parse --show-toplevel). Neither: a plain error saying so — the
// apply changes nothing and records nothing until a target exists.
func auditApplyRoot() (string, error) {
	if v := os.Getenv("AGENTY_AUDIT_REPO"); v != "" {
		return v, nil
	}
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if root := strings.TrimSpace(string(out)); root != "" {
			return root, nil
		}
	}
	return "", fmt.Errorf("no target repository: run the apply from inside the framework repository or set AGENTY_AUDIT_REPO to its root")
}

// auditGitApply runs one git apply invocation (check or real) against the
// target tree and returns its combined output. The check is the SAME
// deterministic gate the apply runs — a patch that passes ingest still has
// to apply cleanly at apply time, and a failure changes nothing.
func auditGitApply(root, patchFile string, check bool) (string, error) {
	args := []string{"-C", root, "apply"}
	if check {
		args = append(args, "--check")
	}
	args = append(args, patchFile)
	ctx, cancel := context.WithTimeout(context.Background(), auditApplyTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
