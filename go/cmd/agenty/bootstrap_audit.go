package main

// LOCA-280 (story LOCA-273 outcome 4, docs/PLAN-bootstrap-autosetup.md §4.4)
// — the bootstrap area of the audit findings store: the writer that puts what
// the bootstrap analysis detected INTO the store the audit faces already
// render. One finding per project per OPEN gap: the title is the
// prerequisite, the detail is the detection evidence plus the filed setup
// task once the scan pass has one, severity is warning — error only when the
// gate itself cannot run (a gate-less project). The lifecycle is the store's
// own: new → seen → applied → dismissed, and a dismissal means "this project
// deliberately skips that prerequisite" — it is final while its gap stays
// open, spent when the gap closes, and a gap that re-emerges after that
// comes back as new (the regression is fresh information).
//
// The store is append-only, so the writer is an upsert: load everything,
// transform in memory, rewrite once (the same rewrite auditSetStatus uses,
// with the directory creation and the rotation guard auditAppendFinding
// carries). A finding another area already holds by id is never overwritten —
// the gap simply goes without a finding this round.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// bootstrapSyncResult counts what one sync wrote to the store.
type bootstrapSyncResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Closed  int `json:"closed"`
}

// bootstrapAuditScanID stamps every bootstrap finding — the scan id doubles
// as the area's marker for readers that group by pass.
const bootstrapAuditScanID = "bootstrap"

// bsCloseMark is what a closed gap leaves on its finding's detail: the
// marker is how a later sync tells a dismissal that merely HOLDS (gap still
// open — final) from one that is SPENT (the gap closed under it and may
// re-emerge — the dismissal no longer speaks for the new situation).
const bsCloseMark = "\nGap closed "

// auditSanitizeID maps every character outside the safe-name alphabet to a
// dash — the id is built from project paths and prereq ids, none of which
// the safe-name rule accepts verbatim (separators, spaces, unicode).
func auditSanitizeID(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if isAlphaNum(ch) || ch == '.' || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// bootstrapFindingID is the deterministic store key for one project's one
// prereq: "boot-" + the state file's slug + the prereq, sanitized into the
// safe-name alphabet. The same dir+prereq always maps to the same id, which
// is what makes the upsert an upsert and the dismissal durable. A path so
// deep the id would exceed the 128-byte cap is truncated with a short hash
// of the full pair, so distinct deep paths stay distinct.
func bootstrapFindingID(dir, prereq string) string {
	const prefix = "boot-"
	slug := contextSlug(dir)
	safe := auditSanitizeID(slug + "-" + prereq)
	if len(prefix)+len(safe) <= 128 {
		return prefix + safe
	}
	sum := sha256.Sum256([]byte(slug + "|" + prereq))
	hex := fmt.Sprintf("%x", sum)[:8]
	return prefix + safe[:128-len(prefix)-1-len(hex)] + "-" + hex
}

// bootstrapPrereqUniverse is every prereq id of every stack profile — the
// candidate set a closed gap's finding can be found under. A finding for a
// prereq no profile carries anymore would never be closed by this set; that
// is a profile-removal edge the operator sees as a lingering finding, which
// is honest (the record of what was detected does not vanish silently).
func bootstrapPrereqUniverse() []string {
	var ids []string
	seen := map[string]bool{}
	for _, list := range []func() []bootstrapPrereq{
		bsGradlePrereqs, bsNpmPrereqs, bsGoPrereqs, bsPipPrereqs, bsShellPrereqs,
	} {
		for _, p := range list() {
			if !seen[p.id] {
				seen[p.id] = true
				ids = append(ids, p.id)
			}
		}
	}
	return ids
}

// bootstrapSyncFindings is the writer: bring the store's bootstrap findings
// for one project in line with the project's current state. filedTasks is
// gap-aligned (the scan pass's bootstrapFileResult.Filed); an entry may be
// empty when a gap has no task yet — the one-shot face and the degraded
// paths sync with nil, and the finding simply carries no task until a pass
// files one.
func bootstrapSyncFindings(c cfg, dir string, st bootstrapState, filedTasks []string) (bootstrapSyncResult, error) {
	var res bootstrapSyncResult
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		return res, err
	}
	byID := map[string]int{}
	for i, f := range findings {
		byID[f.ID] = i
	}

	severity := "warning"
	if st.Verdict == bsVerdictGateLess {
		// error is reserved for the project whose gate cannot run at all —
		// the task's rule: warning for an open gap, error for no gate.
		severity = "error"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	project := filepath.Base(dir)

	openIDs := map[string]bool{}
	for i, g := range st.Gaps {
		id := bootstrapFindingID(dir, g.Prereq)
		openIDs[id] = true
		task := ""
		if i < len(filedTasks) {
			task = filedTasks[i]
		}
		title := g.Label + " — " + project
		detail := g.Evidence
		if task != "" {
			detail += "\nFiled setup task: " + task
		} else {
			detail += "\nNo setup task filed yet — `agenty bootstrap scan` files one"
		}
		actionText := "Not filed yet — `agenty bootstrap scan` files the setup task"
		if task != "" {
			actionText = "Tracked by setup task " + task
		}
		desired := auditFinding{
			ID: id, ScanID: bootstrapAuditScanID, TS: now,
			Area: "bootstrap", Severity: severity,
			Title: title, Detail: detail,
			Action: auditAction{Text: actionText},
			Status: "new", Task: task,
		}

		idx, exists := byID[id]
		if !exists {
			findings = append(findings, desired)
			byID[id] = len(findings) - 1
			res.Created++
			continue
		}
		existing := findings[idx]
		if existing.Area != "bootstrap" {
			// Another area holds this id. The store's invariant is one
			// finding per id — never overwrite, never duplicate; the gap
			// goes without a finding this round.
			continue
		}
		if existing.Status == "dismissed" && !strings.Contains(existing.Detail, bsCloseMark) {
			// A dismissal that HOLDS: its gap is still open and nothing about
			// the situation changed the operator's decision. Leave it alone —
			// status AND content (a re-sync never argues with a dismissal).
			continue
		}
		// Content identical to what the store holds?
		same := existing.Severity == desired.Severity &&
			existing.Title == desired.Title &&
			existing.Detail == desired.Detail &&
			existing.Action.Text == desired.Action.Text &&
			existing.Task == desired.Task &&
			existing.ScanID == desired.ScanID
		if same && existing.Status != "applied" {
			// Nothing changed — the finding keeps its status (seen stays
			// seen) and its discovery timestamp.
			continue
		}
		// The situation changed under the finding: refresh the content. An
		// applied finding whose gap re-emerged, or a dismissal spent by a
		// close cycle, comes back as new — fresh information.
		findings[idx].TS = now
		findings[idx].Severity = desired.Severity
		findings[idx].Title = desired.Title
		findings[idx].Detail = desired.Detail
		findings[idx].Action = desired.Action
		findings[idx].Task = desired.Task
		findings[idx].ScanID = desired.ScanID
		if existing.Status == "applied" ||
			(existing.Status == "dismissed" && strings.Contains(existing.Detail, bsCloseMark)) {
			findings[idx].Status = "new"
		}
		res.Updated++
	}

	// Closed gaps: a prereq of this project that is no longer open resolves
	// its finding as applied — unless the operator dismissed it (the
	// dismissal stands, the close is recorded on the detail as the marker a
	// later reopen detects) or already resolved it as applied. The candidate
	// set is every finding id this project could hold: the whole prereq
	// universe plus the current gaps' ids (a prereq a profile drop removed
	// still closes if its id is in the store).
	seenCand := map[string]bool{}
	var candidates []string
	for _, p := range append(bootstrapPrereqUniverse(), func() []string {
		var ids []string
		for _, g := range st.Gaps {
			ids = append(ids, g.Prereq)
		}
		return ids
	}()...) {
		id := bootstrapFindingID(dir, p)
		if !seenCand[id] {
			seenCand[id] = true
			candidates = append(candidates, id)
		}
	}
	sort.Strings(candidates) // deterministic close order
	for _, id := range candidates {
		if openIDs[id] {
			continue
		}
		idx, ok := byID[id]
		if !ok {
			continue
		}
		if findings[idx].Area != "bootstrap" {
			continue
		}
		res.Closed++
		findings[idx].Detail += bsCloseMark + now + " — prerequisite no longer detected"
		if findings[idx].Status == "new" || findings[idx].Status == "seen" {
			findings[idx].Status = "applied"
		}
		// dismissed / applied keep their status — the record of the
		// operator's decision and of the earlier resolution both stand.
	}

	if res.Created+res.Updated+res.Closed == 0 {
		return res, nil // nothing written — a re-sync of an unchanged store
	}
	// The rewrite path: directory creation and the rotate-before-write guard
	// auditAppendFinding carries, then the same rewrite auditSetStatus uses
	// (valid findings + malformed lines verbatim).
	if err := os.MkdirAll(auditDir(c), 0o755); err != nil {
		return res, err
	}
	path := auditFindingsPath(c)
	if stt, err := os.Stat(path); err == nil && stt.Size() >= int64(auditMaxBytes()) {
		if err := os.Rename(path, path+".1"); err != nil {
			return res, err
		}
	}
	if err := auditRewrite(c, findings, bad); err != nil {
		return res, err
	}
	return res, nil
}
