package main

// cliui_test.go — LOCA-98: the checks that pin the framework's terminal
// voice (docs/PLAN-cli-ux-guidance.md §2, rules R2–R4).
//
// The story's whole claim is that the rules live in ONE place, so they are
// pinned here rather than left to each surface to remember: R3 the start-up
// banner exists and is aligned, R4 colour reaches a terminal and never a
// pipe, a log file or the journal (one gate, every helper), R2 a guidance row
// carries its concrete value, and the --verbose hatch keeps the internal
// start-up detail off the default output.
//
// Hermetic: no file, no network, no daemon, no pty. The TTY predicate is a
// variable precisely so both sides of the gate can be exercised here. Run by
// tests/smoke.sh as `go test ./cmd/agenty/ -run TestCLIUI`; red until
// cliui.go lands (TDD, written before it).

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// withGate pins the three things the colour gate reads — the TTY predicate,
// NO_COLOR and TERM — for the duration of one test and restores all three
// afterwards, so a case here can never leak into the next.
func withGate(t *testing.T, tty bool, noColor, term string) {
	t.Helper()
	oldTTY := cliuiStdoutTTY
	oldNoColor, hadNoColor := os.LookupEnv("NO_COLOR")
	oldTerm, hadTerm := os.LookupEnv("TERM")
	cliuiStdoutTTY = func() bool { return tty }
	setOrUnset("NO_COLOR", noColor, hadNoColor, oldNoColor)
	setOrUnset("TERM", term, hadTerm, oldTerm)
	t.Cleanup(func() {
		cliuiStdoutTTY = oldTTY
		setOrUnset("NO_COLOR", "", hadNoColor, oldNoColor)
		setOrUnset("TERM", "", hadTerm, oldTerm)
	})
}

func setOrUnset(key, value string, had bool, old string) {
	switch {
	case value != "":
		os.Setenv(key, value)
	case had:
		os.Setenv(key, old)
	default:
		os.Unsetenv(key)
	}
}

// TestCLIUIColourGate pins R4's single gate: colour only when stdout is a
// terminal, NO_COLOR is unset and TERM is not dumb. Every other helper reads
// this one function, so this is the whole of R4.
func TestCLIUIColourGate(t *testing.T) {
	cases := []struct {
		name    string
		tty     bool
		noColor string
		term    string
		want    bool
	}{
		{"a pipe — a log file, a journal or a pager: plain", false, "", "xterm-256color", false},
		{"a terminal with a clean environment", true, "", "xterm-256color", true},
		{"a terminal but NO_COLOR set", true, "1", "xterm-256color", false},
		{"a terminal but TERM=dumb", true, "", "dumb", false},
		{"a terminal, NO_COLOR set and TERM=dumb", true, "1", "dumb", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withGate(t, c.tty, c.noColor, c.term)
			if got := colourOn(); got != c.want {
				t.Errorf("colourOn() = %v, want %v", got, c.want)
			}
		})
	}
}

// TestCLIUIColourStaysPlainOffATTY is the rule the story exists to protect:
// with the gate closed nothing the presentation layer emits carries an escape
// sequence. Piped output, log files and the journal stay plain, so every
// helper has to hand back its argument untouched.
func TestCLIUIColourStaysPlainOffATTY(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	SetVerbose(true)
	t.Cleanup(func() { SetVerbose(false) })

	cases := map[string]string{
		"banner": Banner("1.2.3"),
		"guide":  Guide([]string{"Open the UI: http://localhost:8421"}),
		"detail": Detail([]string{"settings from cli"}),
		"amber":  amber("x"),
		"sage":   sage("x"),
		"red":    red("x"),
		"dim":    dim("x"),
		"bold":   bold("x"),
	}
	for name, out := range cases {
		if out == "" {
			t.Errorf("%s rendered nothing", name)
			continue
		}
		if strings.Contains(out, "\033[") {
			t.Errorf("%s leaked an escape sequence with the gate closed: %q", name, out)
		}
	}
}

// TestCLIUIBanner pins R3: the discrete wordmark — three aligned lines, the
// product name, and the version it is running.
func TestCLIUIBanner(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	got := Banner("1.2.3")
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("banner is %d lines, want 3 — discrete, never a wall of figlet: %q", len(lines), got)
	}
	widths := make([]int, len(lines))
	for i, l := range lines {
		widths[i] = utf8.RuneCountInString(l)
	}
	if widths[0] != widths[1] || widths[1] != widths[2] {
		t.Errorf("banner lines are not aligned — widths %v in %q", widths, got)
	}
	if !strings.HasPrefix(lines[0], "+") || !strings.HasSuffix(lines[0], "+") {
		t.Errorf("top border is not a +…+ rule: %q", lines[0])
	}
	if lines[0] != lines[2] {
		t.Errorf("top and bottom rules differ: %q vs %q", lines[0], lines[2])
	}
	for _, want := range []string{"agenty", "local agent framework", "v1.2.3"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("wordmark line is missing %q: %q", want, lines[1])
		}
	}
	if strings.Contains(lines[1], "vv") {
		t.Errorf("version was prefixed twice: %q", lines[1])
	}
	// An empty version means "the version this binary was built with".
	if b := Banner(""); !strings.Contains(b, "v"+frameworkVersion) {
		t.Errorf("Banner(\"\") did not fall back to frameworkVersion (%q): %q", frameworkVersion, b)
	}
}

// TestCLIUIBannerIsColouredOnATTY — the wordmark carries the brand accent on
// a terminal and nothing at all in a pipe.
func TestCLIUIBannerIsColouredOnATTY(t *testing.T) {
	t.Run("terminal", func(t *testing.T) {
		withGate(t, true, "", "xterm-256color")
		if b := Banner("1.2.3"); !strings.Contains(b, "\033[") {
			t.Errorf("banner carried no brand colour on a terminal: %q", b)
		}
	})
	t.Run("pipe", func(t *testing.T) {
		withGate(t, false, "", "xterm-256color")
		if b := Banner("1.2.3"); strings.Contains(b, "\033[") {
			t.Errorf("banner leaked colour into a pipe: %q", b)
		}
	})
}

// TestCLIUIGuide pins R2: one arrow row per line, and the concrete value —
// here the port — survives into the rendered block.
func TestCLIUIGuide(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	lines := []string{
		"Open the UI: http://localhost:8421",
		"Sign in with your machine account — the user you log in with on this machine.",
		"Press Ctrl-C to stop.",
	}
	got := Guide(lines)
	rows := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(rows) != len(lines) {
		t.Fatalf("guide rendered %d rows for %d lines: %q", len(rows), len(lines), got)
	}
	for i, r := range rows {
		if !strings.HasPrefix(r, "› ") {
			t.Errorf("row %d does not start with the arrow: %q", i, r)
		}
		if !strings.HasSuffix(r, lines[i]) {
			t.Errorf("row %d lost its text: %q", i, r)
		}
	}
	if !strings.Contains(got, "http://localhost:8421") {
		t.Errorf("guidance lost the URL and port: %q", got)
	}
	if Guide(nil) != "" {
		t.Errorf("Guide(nil) rendered something instead of nothing")
	}
}

// TestCLIUIGuideColour — the arrow is the brand accent on a terminal and
// plain text in a pipe; the row's own text is never styled.
func TestCLIUIGuideColour(t *testing.T) {
	t.Run("terminal", func(t *testing.T) {
		withGate(t, true, "", "xterm-256color")
		got := Guide([]string{"Open the UI: http://localhost:8421"})
		if !strings.HasPrefix(got, "\033[") {
			t.Errorf("arrow carried no brand colour on a terminal: %q", got)
		}
		if !strings.Contains(got, "http://localhost:8421") {
			t.Errorf("coloured guide lost the URL: %q", got)
		}
	})
	t.Run("pipe", func(t *testing.T) {
		withGate(t, false, "", "xterm-256color")
		if got := Guide([]string{"Open the UI: http://localhost:8421"}); strings.Contains(got, "\033[") {
			t.Errorf("guide leaked colour into a pipe: %q", got)
		}
	})
}

// TestCLIUISemanticColours — the four semantic colours are distinct, each one
// wraps its argument and closes with a reset, so "colour carries meaning" is
// a property of the codes and not of a caller's memory.
func TestCLIUISemanticColours(t *testing.T) {
	withGate(t, true, "", "xterm-256color")
	seen := map[string]string{}
	for _, c := range []struct{ name, got string }{
		{"amber", amber("x")},
		{"sage", sage("x")},
		{"red", red("x")},
		{"dim", dim("x")},
	} {
		if !strings.HasPrefix(c.got, "\033[") || !strings.HasSuffix(c.got, "\033[0m") {
			t.Errorf("%s is not wrapped in an escape and a reset: %q", c.name, c.got)
			continue
		}
		if !strings.Contains(c.got, "x") {
			t.Errorf("%s lost the text it wraps: %q", c.name, c.got)
		}
		if dup, ok := seen[c.got]; ok {
			t.Errorf("%s shares its sequence with %s — the colours would not carry distinct meaning", c.name, dup)
		}
		seen[c.got] = c.name
	}
	if bold("x") == "x" {
		t.Errorf("bold() is a no-op even with the gate open")
	}
}

// TestCLIUIVerbose — the internal start-up detail stays off the terminal
// until --verbose asks for it; the flag itself is the only way in.
func TestCLIUIVerbose(t *testing.T) {
	withGate(t, false, "", "xterm-256color")
	t.Cleanup(func() { SetVerbose(false) })
	detail := []string{"settings from cli; session TTL 480m", "config dir /home/i/.config/agenty"}

	SetVerbose(false)
	if Verbose() {
		t.Errorf("Verbose() is true with --verbose absent")
	}
	if got := Detail(detail); got != "" {
		t.Errorf("start-up detail reached the terminal without --verbose: %q", got)
	}

	SetVerbose(true)
	if !Verbose() {
		t.Errorf("Verbose() is false with --verbose set")
	}
	if got, want := Detail(detail), strings.Join(detail, "\n"); got != want {
		t.Errorf("Detail() with --verbose = %q, want %q", got, want)
	}
}
