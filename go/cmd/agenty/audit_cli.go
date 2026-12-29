package main

// The self-audit CLI (LOCA-248, docs/PLAN-self-monitoring.md §2.2, §3):
// the operator's terminal face of the findings store.
//
//	agenty audit                 list findings newest-first, grouped by
//	                            severity; marks them seen
//	agenty audit apply <id>     verify the stored patch with git apply
//	                            --check, then apply it; record applied
//	agenty audit dismiss <id>   record a finding dismissed
//	agenty audit scan          run one audit pass now (LOCA-249): the
//	                           collectors, a one-shot agent run through the
//	                           wrapper, ingest with patch re-verification
//	agenty audit scan --timer  the scheduled pass (LOCA-250 — what
//	                           agenty-audit.service runs): busy deferral
//	                           with a bounded retry window, the pass lock,
//	                           the outcome recorded in scheduler.json
//	agenty audit --status      the scheduler's status (LOCA-250): cadence
//	                           and next fire, last pass, idle-gate knobs
//	agenty audit --json         machine-readable output on any of them
//
// Apply is deterministic and nothing else: the stored patch runs through
// git and no model is involved at apply time (plan §6). A patch that fails
// --check changes nothing, records nothing, and says why. The dim hint
// line lives in the store's auditHintLine — the status-rendering commands
// carry it, `agenty audit` itself never does, and --json output stays pure.
//
// Like the other Go-only families (notify, workflows, …) this has its own
// help and never a usageText line in the wrapper's usage.

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

func auditUsage() {
	fmt.Fprint(os.Stderr, `agenty audit — the framework's self-audit findings

usage:
  agenty audit                 list findings, newest first, grouped by
                               severity; marks them seen
  agenty audit apply <id>      verify the stored patch with git apply
                               --check, then apply it; record applied
  agenty audit dismiss <id>    record a finding dismissed
  agenty audit scan            run one audit pass now: collect evidence,
                               hand it to a one-shot agent run, ingest the
                               findings it returns (every patch re-verified);
                               writes scans/<scan_id>.json
  agenty audit scan --timer    the scheduled pass (agenty-audit.service):
                               the same pass behind the busy-deferral idle
                               gate and its bounded retry window, serialised
                               by the pass lock; a busy box that exhausts the
                               window skips the cycle honestly (exit 0)
  agenty audit --status        the scheduler's status: the cadence and next
                               fire, the timer's state, the idle-gate knobs
                               and the last pass (read-only)
  agenty audit --json          machine-readable output on any of the above

the store lives in ~/.local/state/agenty/audit/ — findings.jsonl, patches/
and scans/. A finding's patch is applied with git and nothing else; a patch
that no longer applies says so and changes nothing.
`)
}

// auditMain dispatches the subcommands. --json is accepted anywhere in the
// argument list; everything else is positional.
func auditMain(args []string) {
	printBannerOnce()
	jsonOut := false
	var rest []string
	for _, a := range args {
		if a == "--json" {
			jsonOut = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		auditCmdList(jsonOut)
		return
	}
	switch rest[0] {
	case "apply":
		auditCmdApply(rest[1:], jsonOut)
	case "dismiss":
		auditCmdDismiss(rest[1:], jsonOut)
	case "scan":
		auditCmdScan(rest[1:], jsonOut)
	case "--status", "status":
		auditCmdStatus(jsonOut)
	case "-h", "--help", "help":
		auditUsage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "agenty audit: unknown subcommand %q\n", rest[0])
		auditUsage()
		os.Exit(2)
	}
}

// auditReportMalformed puts every unreadable line on stderr with its number
// and reason — the store never drops a corrupt line silently, and a command
// that read one says so.
func auditReportMalformed(bad []auditMalformed) {
	for _, m := range bad {
		fmt.Fprintf(os.Stderr, "audit: malformed line %d of findings.jsonl: %s\n", m.Line, m.Reason)
	}
}

// auditFindOrDie loads the store, reports malformed lines, and returns the
// finding with the given id (exit 1 + reason when there is none).
func auditFindOrDie(c cfg, id string, jsonOut bool) auditFinding {
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("reading the findings store: %v", err))
	}
	auditReportMalformed(bad)
	for _, f := range findings {
		if f.ID == id {
			return f
		}
	}
	auditFail(jsonOut, id, fmt.Sprintf("no finding with id %q", id))
	return auditFinding{} // unreachable — auditFail exits
}

// auditFail is the single failure exit: a JSON object on stdout (the shape
// --json consumers parse) or a plain stderr line, exit 1.
func auditFail(jsonOut bool, id, msg string) {
	if jsonOut {
		b, _ := json.Marshal(map[string]any{"ok": false, "id": id, "error": msg})
		fmt.Println(string(b))
	} else {
		fmt.Fprintf(os.Stderr, "agenty audit: %s\n", msg)
	}
	os.Exit(1)
}

// auditCmdList renders the store grouped by severity, newest first within a
// group, and marks everything unseen as seen.
func auditCmdList(jsonOut bool) {
	c := loadCfg()
	findings, bad, err := auditLoadFindings(c)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agenty audit: reading the findings store: %v\n", err)
		os.Exit(1)
	}
	auditReportMalformed(bad)
	if len(findings) == 0 {
		if len(bad) == 0 {
			fmt.Println("no audit findings — the store is empty")
		} else {
			fmt.Println("no parseable findings in ~/.local/state/agenty/audit/findings.jsonl")
		}
		return
	}
	moved, err := auditMarkSeen(c, findings, bad)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agenty audit: marking findings seen: %v\n", err)
		os.Exit(1)
	}
	if jsonOut {
		b, err := json.MarshalIndent(findings, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agenty audit: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		return
	}
	// newest first within a group; the groups themselves worst-first
	bySev := map[string][]auditFinding{}
	for _, f := range findings {
		bySev[f.Severity] = append(bySev[f.Severity], f)
	}
	for _, sev := range auditSeverityOrder {
		group := bySev[sev]
		if len(group) == 0 {
			continue
		}
		sort.SliceStable(group, func(i, j int) bool {
			if group[i].TS != group[j].TS {
				return group[i].TS > group[j].TS
			}
			return group[i].ID < group[j].ID
		})
		fmt.Printf("%s (%d)\n", strings.ToUpper(sev), len(group))
		for _, f := range group {
			fmt.Printf("  %s · %s · %s\n", f.ID, f.Area, f.TS)
			fmt.Printf("    %s\n", f.Title)
			if f.Detail != "" {
				fmt.Printf("      %s\n", f.Detail)
			}
			if f.Action.Text != "" {
				fmt.Printf("      fix: %s\n", f.Action.Text)
			}
			if f.Action.Patch != "" {
				fmt.Printf("      patch: %s\n", f.Action.Patch)
			}
			if f.Status == "applied" || f.Status == "dismissed" {
				fmt.Printf("      status: %s\n", f.Status)
			}
		}
		fmt.Println()
	}
	if moved > 0 {
		fmt.Printf("%d finding%s marked seen\n", moved, pluralS(moved))
	}
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// auditCmdApply runs the deterministic apply: git apply --check first — a
// failed check changes nothing and records nothing — then the apply itself,
// then the record. The patch file is left in place either way.
func auditCmdApply(args []string, jsonOut bool) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "agenty audit apply: requires exactly one finding id")
		os.Exit(2)
	}
	id := args[0]
	c := loadCfg()
	f := auditFindOrDie(c, id, jsonOut)
	if f.Action.Patch == "" {
		auditFail(jsonOut, id, fmt.Sprintf("finding %q carries no patch — nothing to apply", id))
	}
	patchFile, err := auditPatchPath(c, f)
	if err != nil {
		auditFail(jsonOut, id, err.Error())
	}
	if _, err := os.Stat(patchFile); err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("stored patch file is missing: %s", f.Action.Patch))
	}
	root, err := auditApplyRoot()
	if err != nil {
		auditFail(jsonOut, id, err.Error())
	}
	// 1. the check — the same deterministic gate ingest verified against
	if out, err := auditGitApply(root, patchFile, true); err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("patch does not apply cleanly (git apply --check): %s", out))
	}
	// 2. the apply — only once the check passed
	if out, err := auditGitApply(root, patchFile, false); err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("git apply failed: %s", out))
	}
	// 3. the record — and only now
	if _, err := auditSetStatus(c, id, "applied"); err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("the patch applied but the store could not record it: %v", err))
	}
	if jsonOut {
		b, _ := json.Marshal(map[string]any{
			"ok": true, "id": id, "status": "applied",
			"patch": f.Action.Patch, "title": f.Title,
		})
		fmt.Println(string(b))
		return
	}
	fmt.Printf("applied %s — %s\n", id, f.Title)
	fmt.Printf("patch kept at %s\n", f.Action.Patch)
}

// auditCmdDismiss records a finding dismissed. Dismissing needs no patch —
// it is the operator saying "seen, not doing".
func auditCmdDismiss(args []string, jsonOut bool) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "agenty audit dismiss: requires exactly one finding id")
		os.Exit(2)
	}
	id := args[0]
	c := loadCfg()
	f := auditFindOrDie(c, id, jsonOut)
	if _, err := auditSetStatus(c, id, "dismissed"); err != nil {
		auditFail(jsonOut, id, fmt.Sprintf("recording the dismissal: %v", err))
	}
	if jsonOut {
		b, _ := json.Marshal(map[string]any{
			"ok": true, "id": id, "status": "dismissed", "title": f.Title,
		})
		fmt.Println(string(b))
		return
	}
	fmt.Printf("dismissed %s — %s\n", id, f.Title)
}
