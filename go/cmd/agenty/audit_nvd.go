package main

// The NVD key misconfiguration check (LOCA-259, operator revision):
// `agenty audit` must REPORT a missing NVD API key — the vulnerability
// layer (watchers/maintenance/nvd.sh and the MCP NVD tools) stays inert
// without it, and a machine-level key is exactly the kind of setup rot the
// audit exists to surface. The finding is DETERMINISTIC: no model, no
// scan pass — the list command files it on the spot, so `agenty audit`
// reports it on the very run that first sees the gap.
//
// The shape follows the MCP-health precedent (mcp_health.go's
// mcpHealthFileFindings): a stable id, a standing record is respected
// (new/seen/dismissed — a re-file is skipped, and the user's dismissal is
// respected), an unreadable store files nothing, and a refused write is
// swallowed — the listing this runs inside renders the store as it stands
// either way. A configured key (the environment or the key file — the same
// resolution nvdKey() owns) produces NO finding.

// auditNVDKeyFindingID is the finding's stable id — a safe name (it names
// the record across passes; the MCP-health family uses the same stable-id
// discipline).
const auditNVDKeyFindingID = "nvd-key-missing"

// auditNVDKeyCheck files the missing-key finding when this machine has no
// NVD API key, and never fails the caller: the standing check first, the
// store read failure-isolated, the append's error swallowed.
func auditNVDKeyCheck(c cfg) {
	if nvdKey() != "" {
		return // a configured key — no finding (the revision's negative case)
	}
	findings, _, err := auditLoadFindings(c)
	if err != nil {
		findings = nil // an unreadable store files nothing — failure-isolated
	}
	for _, f := range findings {
		if f.ID == auditNVDKeyFindingID && f.Status != "applied" {
			return // the record stands — and a dismissal is respected
		}
	}
	f := auditFinding{
		ID:       auditNVDKeyFindingID,
		ScanID:   "audit",
		Area:     "config",
		Severity: "warning",
		Title:    "NVD API key not configured — the vulnerability layer stays inert",
		Detail: "The maintenance watcher's NVD layer and the MCP NVD tools " +
			"refresh a local CVE corpus with a personal NVD API key; without one, " +
			"dependency scanning skips the NVD checks every pass (the pass stays " +
			"green — no CVE findings are ever invented). No key was found in the " +
			"environment (NVD_API_KEY) or in ~/.config/agenty/nvd.env.",
		Action: auditAction{Text: "Request a key (instant, free) at " +
			"https://nvd.nist.gov/developers/request-an-api-key, then store it " +
			"machine-wide: printf 'NVD_API_KEY=<key>\\n' > ~/.config/agenty/nvd.env " +
			"&& chmod 600 ~/.config/agenty/nvd.env — or export NVD_API_KEY. The " +
			"layer picks it up on its next maintenance pass; re-run 'agenty audit' " +
			"afterwards (or dismiss this finding to choose running without the layer)."},
		Status: "new",
	}
	_ = auditAppendFinding(c, f)
}
