package main

// audit_view.go — LOCA-258: the audit findings' terminal face, stylized.
//
// The ask (LOCA-258): the old list read messy — every finding dumped at
// full length, applied and dismissed ones mixed in with the open ones, no
// way to act from the view. This file splits the face in two and gives the
// terminal one keys:
//
//   - PENDING (status new|seen) — what needs a decision, worst severity
//     first, newest first within a group, numbered for selection. On a
//     terminal `agenty audit` opens the interactive view: pick an issue by
//     number (or f), review it, Enter applies its stored patch through the
//     same deterministic git gate `agenty audit apply` runs; h opens the
//     history; q or Esc navigates back / quits.
//   - HISTORY (status applied|dismissed) — behind h, never in the way.
//   - PIPED — stdout not a terminal: the full plain list (pending AND
//     history, statuses badged), because a pipe has no keys to press. The
//     colour helpers gate themselves (cliui.go R4), so a pipe stays plain
//     without anyone remembering to check.
//
// Like every renderer in cliui.go, nothing here writes to a stream it did
// not receive: the renderers return strings and auditInteractive takes its
// reader and writer, so the whole view is testable without a pty.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// auditViewWidthDefault is the wrap width when COLUMNS does not say — wide
// enough for a finding's meta line, narrow enough to stay readable in a
// half-screen terminal.
const auditViewWidthDefault = 100

// auditViewWidth resolves the wrap width: COLUMNS when it carries a sane
// integer (60–240), the default otherwise. No ioctl dance — a wrong guess
// wraps a line early, it never corrupts anything.
func auditViewWidth() int {
	if v := os.Getenv("COLUMNS"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 60 && n <= 240 {
			return n
		}
	}
	return auditViewWidthDefault
}

// auditWrapText word-wraps s at width, every line carrying indent. A word
// longer than the available room is hard-split rather than allowed to
// overflow — a wrapped finding must never run past the terminal's edge.
func auditWrapText(s string, width int, indent string) []string {
	avail := width - len(indent)
	if avail < 20 {
		avail = 20
	}
	var lines []string
	cur := ""
	flush := func() {
		if cur != "" {
			lines = append(lines, indent+cur)
			cur = ""
		}
	}
	for _, w := range strings.Fields(s) {
		for len(w) > avail {
			flush()
			lines = append(lines, indent+w[:avail])
			w = w[avail:]
		}
		switch {
		case cur == "":
			cur = w
		case len(cur)+1+len(w) <= avail:
			cur += " " + w
		default:
			flush()
			cur = w
		}
	}
	flush()
	return lines
}

// auditShortTS trims the store's RFC3339 stamp to what a human reads —
// "2026-12-30 02:19" (UTC, the store's own clock). An unparseable stamp
// rides through untouched; the store validated it at ingest, so this only
// meets hand-edited lines.
func auditShortTS(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.UTC().Format("2006-01-02 15:04")
	}
	return ts
}

// auditTruncate clips s to n runes with an ellipsis.
func auditTruncate(s string, n int) string {
	if n < 1 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-1]) + "…"
}

// ---------------------------------------------------------------------------
// selection
// ---------------------------------------------------------------------------

// auditSeverityRank is the severity's place in the render order (0 = worst).
func auditSeverityRank(sev string) int {
	for i, s := range auditSeverityOrder {
		if s == sev {
			return i
		}
	}
	return len(auditSeverityOrder)
}

// auditFindingBefore is the one order the whole view shares: worst severity
// first, newest first within a group, id as the tie-break (the store's own
// list order, now a named thing).
func auditFindingBefore(a, b auditFinding) bool {
	ra, rb := auditSeverityRank(a.Severity), auditSeverityRank(b.Severity)
	if ra != rb {
		return ra < rb
	}
	if a.TS != b.TS {
		return a.TS > b.TS
	}
	return a.ID < b.ID
}

// auditPendingFindings is the pending half of the store: status new|seen,
// in display order. The numbers the interactive view shows are the
// positions in this slice.
func auditPendingFindings(findings []auditFinding) []auditFinding {
	var out []auditFinding
	for _, f := range findings {
		if f.Status == "new" || f.Status == "seen" {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return auditFindingBefore(out[i], out[j]) })
	return out
}

// auditHistoryFindings is the other half: applied|dismissed, newest first
// regardless of severity — history is a timeline, not a triage list.
func auditHistoryFindings(findings []auditFinding) []auditFinding {
	var out []auditFinding
	for _, f := range findings {
		if f.Status == "applied" || f.Status == "dismissed" {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TS != out[j].TS {
			return out[i].TS > out[j].TS
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ---------------------------------------------------------------------------
// renderers — every one returns a string, none writes a stream
// ---------------------------------------------------------------------------

// auditSevPaint maps a severity to its cliui colour: error reads as
// exposure, warning as the thing to do next, info as tertiary. The paint
// functions self-gate (cliui.go R4), so the same renderer serves the
// terminal and the pipe.
func auditSevPaint(sev string) func(string) string {
	switch sev {
	case "error":
		return red
	case "warning":
		return amber
	default:
		return dim
	}
}

// auditRenderEntry renders one finding's block. num > 0 prefixes the
// selection number; num == 0 renders the bare block (detail view, pipe
// list). Detail and fix text wrap at width; the fix's continuation lines
// align under its first word, past the label.
func auditRenderEntry(f auditFinding, num, width int) string {
	var b strings.Builder
	head := "  "
	if num > 0 {
		head += amber(fmt.Sprintf("%d.", num)) + " "
	}
	head += bold(f.ID) + dim(" · "+f.Area+" · "+auditShortTS(f.TS))
	b.WriteString(head + "\n")
	// the title wraps too — a long one must never run past the terminal
	for _, ln := range auditWrapText(f.Title, width, "     ") {
		b.WriteString(bold(ln) + "\n")
	}
	if f.Detail != "" {
		for _, ln := range auditWrapText(f.Detail, width, "       ") {
			b.WriteString(dim(ln) + "\n")
		}
	}
	if f.Action.Text != "" {
		// the label eats 12 columns of the first line ("       fix: ");
		// every wrapped line carries the same 12-space indent so the text
		// hangs aligned under its first word
		lines := auditWrapText(f.Action.Text, width, "            ")
		for i, ln := range lines {
			if i == 0 {
				b.WriteString("       " + amber("fix:") + " " + strings.TrimSpace(ln) + "\n")
			} else {
				b.WriteString(ln + "\n")
			}
		}
	}
	if f.Action.Patch != "" {
		b.WriteString(dim("       patch: "+f.Action.Patch) + "\n")
	}
	return b.String()
}

// auditStatusLine badges a resolved finding in the pipe list.
func auditStatusLine(f auditFinding) string {
	if f.Status == "applied" {
		return dim("       ") + sage("status: applied") + "\n"
	}
	return dim("       status: dismissed") + "\n"
}

// auditRenderStatic is the piped face: EVERY finding (pending and history)
// grouped worst-severity-first, newest first within a group, resolved ones
// badged — a pipe has no keys, so history cannot hide behind one.
func auditRenderStatic(findings []auditFinding, width int) string {
	sorted := append([]auditFinding(nil), findings...)
	sort.SliceStable(sorted, func(i, j int) bool { return auditFindingBefore(sorted[i], sorted[j]) })
	var b strings.Builder
	counts := map[string]int{}
	for _, f := range sorted {
		counts[f.Severity]++
	}
	curSev := ""
	for _, f := range sorted {
		if f.Severity != curSev {
			if curSev != "" {
				b.WriteString("\n") // breathe between groups
			}
			curSev = f.Severity
			paint := auditSevPaint(curSev)
			b.WriteString(paint(bold(fmt.Sprintf("%s (%d)", strings.ToUpper(curSev), counts[curSev]))) + "\n")
		}
		b.WriteString(auditRenderEntry(f, 0, width))
		if f.Status == "applied" || f.Status == "dismissed" {
			b.WriteString(auditStatusLine(f))
		}
	}
	return b.String()
}

// auditRenderPending is the interactive face's list: the pending findings
// only, numbered in display order, grouped worst-severity-first.
func auditRenderPending(pending []auditFinding, width int) string {
	var b strings.Builder
	counts := map[string]int{}
	for _, f := range pending {
		counts[f.Severity]++
	}
	curSev := ""
	for i, f := range pending {
		if f.Severity != curSev {
			if curSev != "" {
				b.WriteString("\n") // breathe between groups
			}
			curSev = f.Severity
			paint := auditSevPaint(curSev)
			b.WriteString(paint(bold(fmt.Sprintf("%s (%d)", strings.ToUpper(curSev), counts[curSev]))) + "\n")
		}
		b.WriteString(auditRenderEntry(f, i+1, width))
	}
	return b.String()
}

// auditRenderHistoryView is the h face: every resolved finding as ONE
// compact line, newest first — the history the pending view must not
// pollute itself with.
func auditRenderHistoryView(history []auditFinding, width int) string {
	if len(history) == 0 {
		return "  " + dim("no history yet — nothing applied or dismissed") + "\n"
	}
	var b strings.Builder
	b.WriteString(bold("HISTORY") + dim(fmt.Sprintf(" — applied & dismissed (%d)", len(history))) + "\n")
	for _, f := range history {
		badge := dim("[dismissed]")
		if f.Status == "applied" {
			badge = sage("[applied]  ")
		}
		titleRoom := width - 46
		if titleRoom < 20 {
			titleRoom = 20
		}
		b.WriteString("  " + badge + " " + bold(f.ID) + dim(" · "+f.Area+" · "+auditShortTS(f.TS)+" — "+auditTruncate(f.Title, titleRoom)) + "\n")
	}
	return b.String()
}

// auditRenderListView composes the list screen: the meta line, an optional
// one-shot notice (marked-seen, apply result, key guidance), the pending
// groups (or the empty-pending line) and the footer.
func auditRenderListView(findings []auditFinding, notice string, width int) string {
	pending := auditPendingFindings(findings)
	history := auditHistoryFindings(findings)
	var b strings.Builder
	b.WriteString(dim(fmt.Sprintf("audit findings — %d pending · %d in history", len(pending), len(history))) + "\n")
	if notice != "" {
		b.WriteString(notice + "\n")
	}
	b.WriteString("\n")
	if len(pending) == 0 {
		b.WriteString("  " + dim("no pending findings — everything is applied or dismissed") + "\n")
		b.WriteString("\n  " + dim("[h] history · [q/Esc] quit") + "\n")
		return b.String()
	}
	b.WriteString(auditRenderPending(pending, width))
	b.WriteString("\n" + dim("[f] fix · [h] history · [1-N] select · [Enter] select · [q/Esc] quit") + "\n")
	return b.String()
}

// auditRenderDetailView composes the confirm screen for one selected issue:
// its block, then either the apply prompt or — when the finding carries no
// patch — the note that there is nothing deterministic to apply.
func auditRenderDetailView(f auditFinding, width int) string {
	var b strings.Builder
	b.WriteString("\n" + auditRenderEntry(f, 0, width))
	if f.Action.Patch == "" {
		b.WriteString("       " + dim("no patch stored — nothing to apply; agenty audit dismiss "+f.ID+" if you are not doing it") + "\n")
	} else {
		b.WriteString("       " + amber("apply this fix?") + dim(" [Enter] yes · [n/Esc] back") + "\n")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// the interactive loop
// ---------------------------------------------------------------------------

// auditInteractive is the terminal face's state machine: list → (number/f)
// → detail → (Enter) apply → list, with h opening the history and q/Esc
// navigating back. Input is line-based, the same shape as the setup wizard's
// reader (setup.go): Enter confirms, a line starting with ESC (what a
// terminal sends for Esc and for arrow keys) navigates back, q quits. The
// loop ends quietly at EOF — a closed stdin is a pipe by another name, and
// the first screen has already rendered.
func auditInteractive(c cfg, findings []auditFinding, bad []auditMalformed, in *bufio.Reader, out io.Writer) {
	width := auditViewWidth()
	notice := ""

	// listing marks the store seen — the same contract the pipe face keeps
	moved, err := auditMarkSeen(c, findings, bad)
	if err != nil {
		fmt.Fprintf(out, "agenty audit: marking findings seen: %v\n", err)
		return
	}
	if moved > 0 {
		notice = dim(fmt.Sprintf("%d finding%s marked seen", moved, pluralS(moved)))
	}

	const (
		stateList = iota
		stateSelect
		stateDetail
		stateHistory
	)
	state := stateList
	var selected auditFinding

	for {
		switch state {
		case stateList:
			fmt.Fprint(out, auditRenderListView(findings, notice, width))
		case stateSelect:
			pending := auditPendingFindings(findings)
			if notice != "" {
				fmt.Fprint(out, notice+"\n")
			}
			fmt.Fprintf(out, "\n  which fix to apply? [1-%d] ", len(pending))
		case stateDetail:
			fmt.Fprint(out, auditRenderDetailView(selected, width))
			if notice != "" {
				fmt.Fprint(out, notice+"\n")
			}
		case stateHistory:
			fmt.Fprint(out, "\n"+auditRenderHistoryView(auditHistoryFindings(findings), width))
			fmt.Fprint(out, "\n  "+dim("[q/Esc/Enter] back")+"\n")
		}
		notice = ""

		line, rerr := in.ReadString('\n')
		if rerr != nil {
			return // EOF — quiet exit, the screens already rendered
		}
		cmd := strings.TrimSpace(line)
		isEsc := strings.HasPrefix(cmd, "\x1b")

		switch state {
		case stateList:
			switch {
			case isEsc || cmd == "q" || cmd == "Q":
				return
			case cmd == "f" || cmd == "F" || cmd == "":
				state = stateSelect
			case cmd == "h" || cmd == "H":
				state = stateHistory
			default:
				if n, aerr := strconv.Atoi(cmd); aerr == nil {
					pending := auditPendingFindings(findings)
					if n >= 1 && n <= len(pending) {
						selected = pending[n-1]
						state = stateDetail
					} else {
						notice = dim(fmt.Sprintf("no pending issue %d — the issues run 1-%d", n, len(pending)))
					}
				} else {
					notice = dim("keys: [1-N] select · [f] fix · [h] history · [q/Esc] quit")
				}
			}
		case stateSelect:
			switch {
			case isEsc || cmd == "q" || cmd == "Q" || cmd == "":
				state = stateList
			default:
				if n, aerr := strconv.Atoi(cmd); aerr == nil {
					pending := auditPendingFindings(findings)
					if n >= 1 && n <= len(pending) {
						selected = pending[n-1]
						state = stateDetail
					} else {
						notice = dim(fmt.Sprintf("no pending issue %d — the issues run 1-%d", n, len(pending)))
					}
				} else {
					notice = dim("enter an issue number")
				}
			}
		case stateDetail:
			switch {
			case selected.Action.Patch == "":
				// nothing deterministic to apply — any key goes back
				state = stateList
			case cmd == "y" || cmd == "Y" || cmd == "":
				ok, msg := auditApplyCore(c, selected)
				if ok {
					notice = sage(msg)
				} else {
					notice = red(msg)
				}
				// the store moved — read it back so the list re-renders truthfully
				if fresh, _, lerr := auditLoadFindings(c); lerr == nil {
					findings = fresh
				}
				state = stateList
			case isEsc || cmd == "q" || cmd == "Q" || cmd == "n" || cmd == "N":
				state = stateList
			default:
				notice = dim("apply this fix? [Enter] yes · [n/Esc] back")
			}
		case stateHistory:
			// history is read-only — any key goes back
			state = stateList
		}
	}
}
