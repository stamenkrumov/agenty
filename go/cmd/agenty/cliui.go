package main

// cliui.go — LOCA-98: the framework's terminal voice, implemented once.
//
// docs/PLAN-cli-ux-guidance.md (story LOCA-97) asks for four rules on every
// user-facing surface: end-user voice (R1), actionable guidance (R2), a
// discrete brand banner (R3) and colour with discipline (R4). R1 is a writing
// rule the surfaces apply; R2–R4 are code, and code belongs in ONE place —
// this file. Every later surface (LOCA-99 ui, LOCA-100 panel, LOCA-101 the
// rest of the terminal, LOCA-102 the web) reuses these helpers instead of
// reinventing a banner, and because the colour gate has exactly one
// implementation, piped output, log files and the systemd journal stay plain
// automatically rather than by each command remembering to check.
//
// The split that makes R1 work without losing information: the terminal is
// for the person, the journal is for the machine. The structured start-up
// detail keeps going to the journal as today; the terminal gets the banner
// plus a guidance block, and the detail stays one --verbose flag away
// (Detail/Verbose below — which surfaces keep it is per-command).
//
// Design reference: doop canvas "agenty — settings panel" (MgQy45lKWS), page
// "CLI UX (LOCA-97)", frame 29 "agenty ui — start" — the banner's glyphs,
// its 46-column rule and the arrow-led guidance rows are that frame's.
//
// Nothing here writes to a stream: every renderer returns a string, so a
// surface decides whether it goes to stdout, the journal or a test.

import (
	"os"
	"strings"
	"unicode/utf8"
)

// The four semantic colours (R4), in the canvas's design language — brass
// amber on a warm near-black ground. The codes are the 256-colour palette:
// the widest reach that is still plain ANSI, since a terminal that cannot do
// 256 colours cannot be trusted with true colour either. Each constant is
// named after the canvas token it stands for, so the meaning survives even
// where the exact hue cannot:
//
//	amber  #e8a33d  --color-accent   brand, action, the thing to do next
//	sage   #8fb573  --color-ok       healthy, running, saved
//	red    #e0705f  --color-danger   exposure, error, degraded
//	dim    #6f6a5e  --color-faint    meta, tertiary, the hint line
const (
	cliuiAmber = "\033[38;5;179m"
	cliuiSage  = "\033[38;5;107m"
	cliuiRed   = "\033[38;5;167m"
	cliuiDim   = "\033[38;5;244m"
	cliuiBold  = "\033[1m"
	cliuiReset = "\033[0m"
)

// cliuiBannerMinWidth is the wordmark rule's width — the design's 46 columns.
// A longer version string widens the rule instead of breaking its alignment;
// a shorter one is padded out to it.
const cliuiBannerMinWidth = 46

// cliuiStdoutTTY is the process's "is stdout a terminal" check — bash's
// [[ -t 1 ]], and the same ModeCharDevice test the wrapper and the watcher
// already use. It is a variable rather than a plain call so the gate can be
// exercised on both sides in tests without a pty; nothing but the tests
// assigns it.
var cliuiStdoutTTY = func() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// colourOn is R4's one gate, and the only place the decision is made: colour
// when stdout is a terminal, NO_COLOR is unset and TERM is not dumb. Every
// helper below reads it and nothing else does, so a surface cannot opt a
// message in or out by accident — and the daemon's output, which is never a
// TTY, is plain without anyone having to remember that.
func colourOn() bool {
	if !cliuiStdoutTTY() {
		return false
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	return true
}

// wrap paints s in seq when the gate is open and hands it back untouched
// when it is not, so "plain when piped" is a property of this one function
// rather than a convention every caller has to follow.
func wrap(seq, s string) string {
	if !colourOn() {
		return s
	}
	return seq + s + cliuiReset
}

// amber is the brand and action colour — the banner, the guidance arrow, the
// URL a person is meant to open.
func amber(s string) string { return wrap(cliuiAmber, s) }

// sage is the healthy colour — what is up, what was saved, what is running.
func sage(s string) string { return wrap(cliuiSage, s) }

// red is the exposure colour — what is reachable from off this machine, and
// what went wrong.
func red(s string) string { return wrap(cliuiRed, s) }

// dim is the meta colour — the hint line, the version, the tertiary detail.
func dim(s string) string { return wrap(cliuiDim, s) }

// bold emphasises without changing hue, for a label that has to carry a line.
func bold(s string) string { return wrap(cliuiBold, s) }

// Banner is R3's mark: the discrete ASCII wordmark, three aligned lines,
// amber on a terminal and plain in a pipe. Discrete means this — never a wall
// of figlet. An empty version means "the version this binary was built with"
// (frameworkVersion, stamped by install.sh from VERSION).
//
// The returned text carries no trailing newline; print it with Println.
func Banner(version string) string {
	if version == "" {
		version = frameworkVersion
	}
	inner := "   agenty · local agent framework · v" +
		strings.TrimPrefix(version, "v") + "   "
	width := utf8.RuneCountInString(inner)
	if width < cliuiBannerMinWidth {
		inner += strings.Repeat(" ", cliuiBannerMinWidth-width)
		width = cliuiBannerMinWidth
	}
	rule := amber("+" + strings.Repeat("-", width) + "+")
	return strings.Join([]string{
		rule,
		amber("|" + inner + "|"),
		rule,
	}, "\n")
}

// cliBannerShown records that this run already led its output with the mark —
// R3 is once-per-run and this flag is the one place that decision lives.
var cliBannerShown bool

// cliBannerOnce is R3's mark for EVERY CLI subcommand (LOCA-114): the first
// human-facing surface of a terminal run leads with the banner, and every
// later surface of the same run — and every run that is not a terminal
// (a pipe, a log file, the journal, the daemon) — gets "" instead. Like
// every renderer here it writes to no stream: the caller prints what it
// hands back, so the decision (gate + once-per-run) stays single-sourced.
//
// The wrapper keeps its own stricter gate (wBannerOnce in wrapper.go — a
// seeded config drove the launch AND stdout is a terminal): the wrapper is
// the parity surface, and LOCA-101's rule that an unseeded machine renders
// today's bytes exactly holds there. Every other subcommand carries the
// mark through this one gate — watch, tools, agents, endpoints, watchers
// call printBannerOnce (main.go) as their first statement; panel, ui and
// setup already lead their interactive terminal surfaces with the banner
// through their own start cards and help.
func cliBannerOnce() string {
	if cliBannerShown || !cliuiStdoutTTY() {
		return ""
	}
	cliBannerShown = true
	return Banner("")
}

// Guide is R2's renderer: the block that tells a person what to do next, one
// arrow-led row per line, each row a verb phrase carrying its concrete value
// (the URL with its port, the sign-in model, the command that changes
// behaviour). The arrow is the brand accent on a terminal; the row's own text
// is left alone, so a caller that wants a value highlighted wraps it with
// amber() and passes the result in.
//
// The returned text carries no trailing newline; print it with Println.
func Guide(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	rows := make([]string, len(lines))
	for i, ln := range lines {
		rows[i] = amber("›") + " " + ln
	}
	return strings.Join(rows, "\n")
}

// cliuiVerbose is the --verbose escape hatch. A surface that parsed the flag
// records it here with SetVerbose; the internal start-up detail is then one
// Detail() call away for the rare person who wants it, and stays off the
// terminal for everyone else.
var cliuiVerbose bool

// SetVerbose records whether this run was started with --verbose.
func SetVerbose(v bool) { cliuiVerbose = v }

// Verbose reports whether the internal start-up detail is allowed on the
// terminal for this run.
func Verbose() bool { return cliuiVerbose }

// Detail renders the structured start-up detail — settings source, session
// TTL, config dir, auth oracle — and ONLY under --verbose: with the flag
// absent it returns the empty string, so the terminal keeps the guidance
// block and the journal keeps the line it has always had.
//
// The returned text carries no trailing newline; print it with Println.
func Detail(lines []string) string {
	if !cliuiVerbose || len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}
