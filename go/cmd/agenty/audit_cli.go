package main

// The self-audit CLI (LOCA-248, docs/PLAN-self-monitoring.md §2.2, §3):
// the operator's terminal face of the findings store.
//
//	agenty audit                 on a terminal (LOCA-258): the pending
//	                            findings, styled and interactive — pick one
//	                            by number (or f), review it, Enter applies
//	                            its patch; h shows the history; q/Esc goes
//	                            back. Piped: the full plain list. Both mark
//	                            findings seen.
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
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func auditUsage() {
	fmt.Fprint(os.Stderr, `agenty audit — the framework's self-audit findings

usage:
  agenty audit                 on a terminal: the pending findings, styled
                               and interactive — pick one by number (or f),
                               review it, Enter applies its patch; h shows
                               the applied/dismissed history; q or Esc goes
                               back. Marks them seen. Piped: the full plain
                               list, pending and history. Every run also
                               refreshes the deterministic misconfiguration
                               checks — a machine with no NVD API key
                               carries that finding until one is stored
                               or the finding dismissed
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
	// LOCA-259 (operator revision): the deterministic misconfiguration check
	// runs BEFORE the read, so this very listing reports a missing NVD API
	// key — `agenty audit` must surface it on the run that first sees the
	// gap, not on a later scan.
	auditNVDKeyCheck(c)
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
	// LOCA-258: on a terminal the face is the interactive view — pending
	// findings only, numbered, with the keys to act (audit_view.go). A pipe
	// gets the full plain list instead: a pipe has no keys to press, so
	// history cannot hide behind one. Colour gates itself (cliui.go R4).
	if cliuiStdoutTTY() && wTTY(os.Stdin) {
		auditInteractive(c, findings, bad, bufio.NewReader(os.Stdin), os.Stdout)
		return
	}
	fmt.Print(auditRenderStatic(findings, auditViewWidth()))
	if moved > 0 {
		fmt.Printf("\n%d finding%s marked seen\n", moved, pluralS(moved))
	}
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// auditApplyCore is the deterministic apply with no exit: git apply --check
// first — a failed check changes nothing and records nothing — then the
// apply itself, then the record. It returns success plus the human line;
// auditCmdApply turns that into an exit code, the interactive view (LOCA-258)
// turns it into a notice. The patch file is left in place either way.
func auditApplyCore(c cfg, f auditFinding) (bool, string) {
	if f.Action.Patch == "" {
		return false, fmt.Sprintf("finding %q carries no patch — nothing to apply", f.ID)
	}
	patchFile, err := auditPatchPath(c, f)
	if err != nil {
		return false, err.Error()
	}
	if _, err := os.Stat(patchFile); err != nil {
		return false, fmt.Sprintf("stored patch file is missing: %s", f.Action.Patch)
	}
	root, err := auditApplyRoot()
	if err != nil {
		return false, err.Error()
	}
	// 1. the check — the same deterministic gate ingest verified against
	if out, err := auditGitApply(root, patchFile, true); err != nil {
		return false, fmt.Sprintf("patch does not apply cleanly (git apply --check): %s", out)
	}
	// 2. the apply — only once the check passed
	if out, err := auditGitApply(root, patchFile, false); err != nil {
		return false, fmt.Sprintf("git apply failed: %s", out)
	}
	// 3. the record — and only now
	if _, err := auditSetStatus(c, f.ID, "applied"); err != nil {
		return false, fmt.Sprintf("the patch applied but the store could not record it: %v", err)
	}
	return true, fmt.Sprintf("applied %s — %s", f.ID, f.Title)
}

// auditCmdApply runs the deterministic apply for one finding id and turns
// the core's verdict into the CLI's exit contract.
func auditCmdApply(args []string, jsonOut bool) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "agenty audit apply: requires exactly one finding id")
		os.Exit(2)
	}
	id := args[0]
	c := loadCfg()
	f := auditFindOrDie(c, id, jsonOut)
	ok, msg := auditApplyCore(c, f)
	if !ok {
		auditFail(jsonOut, id, msg)
	}
	if jsonOut {
		b, _ := json.Marshal(map[string]any{
			"ok": true, "id": id, "status": "applied",
			"patch": f.Action.Patch, "title": f.Title,
		})
		fmt.Println(string(b))
		return
	}
	fmt.Printf("%s\n", msg)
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
