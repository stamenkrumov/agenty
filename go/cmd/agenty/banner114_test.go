package main

// banner114_test.go — LOCA-114: the brand mark leads EVERY CLI surface.
//
// The operator's ask: the banner was visible only on the main invocation
// (`agenty` — the wrapper's branded run); every other CLI output from
// agenty should carry the same mark in the same style. The mark itself is
// R3's, implemented once in cliui.go — this file pins that every surface
// without a banner of its own (watch, tools, agents, endpoints, watchers)
// now asks for it through ONE gate, and that the two guarantees the
// framework already made keep holding:
//
//   - once per run: the first human-facing surface of a terminal run leads
//     with the mark, later surfaces of the same run do not repeat it;
//   - never in a pipe: a piped run, a log file and the journal gain no
//     byte — the parity harnesses and every smoke pin ride on that.
//
// The wrapper keeps its own stricter gate (wBannerOnce: a seeded config
// drove the launch AND stdout is a terminal — LOCA-101's rule that an
// unseeded machine renders today's bytes exactly); this file pins that it
// was NOT moved onto the shared helper.
//
// Hermetic: no file writes, no network, no daemon, no pty — the TTY
// predicate is cliui.go's variable, exercised on both sides here. Run by
// tests/smoke.sh as `go test ./cmd/agenty/ -run TestBannerEverySurface`;
// red until the surfaces carry the mark (TDD, written before it).

import (
	"os"
	"strings"
	"testing"
)

// resetBannerOnce clears the run's once-per-run flag for the duration of
// one test and restores the previous value afterwards.
func resetBannerOnce(t *testing.T) {
	t.Helper()
	old := cliBannerShown
	t.Cleanup(func() { cliBannerShown = old })
	cliBannerShown = false
}

// TestBannerEverySurface pins the shared mark: the gate, the once-per-run
// rule, the R3 shape, and the wiring of the five surfaces that had no
// banner of their own.
func TestBannerEverySurface(t *testing.T) {
	t.Run("terminal — the mark leads the run exactly once", func(t *testing.T) {
		withGate(t, true, "", "xterm-256color")
		resetBannerOnce(t)
		got := cliBannerOnce()
		if got == "" {
			t.Fatal("cliBannerOnce() rendered nothing on a terminal")
		}
		// The mark IS R3's banner — same glyphs, same style, same version.
		if want := Banner(""); got != want {
			t.Errorf("cliBannerOnce() differs from Banner(\"\"):\n got: %q\nwant: %q", got, want)
		}
		if !strings.Contains(got, "local agent framework") {
			t.Errorf("the mark lost the wordmark: %q", got)
		}
		if again := cliBannerOnce(); again != "" {
			t.Errorf("the mark repeated within one run: %q", again)
		}
	})

	t.Run("pipe — no mark, no bytes", func(t *testing.T) {
		withGate(t, false, "", "xterm-256color")
		resetBannerOnce(t)
		if got := cliBannerOnce(); got != "" {
			t.Errorf("cliBannerOnce() rendered into a pipe: %q", got)
		}
	})

	t.Run("every surface without a banner of its own asks for the mark", func(t *testing.T) {
		// The five subcommands that rendered no brand mark before LOCA-114
		// (panel, ui and setup carry their own start card / help banner and
		// wrapper.go keeps wBannerOnce — pinned below).
		for _, f := range []struct{ file, fn string }{
			{"main.go", "watchMain"},
			{"tools.go", "toolsMain"},
			{"agents_cli.go", "agentsMain"},
			{"endpoints_cli.go", "endpointsMain"},
			{"watchers.go", "watchersMain"},
			{"notify.go", "notifyMain"},
		} {
			data, err := os.ReadFile(f.file)
			if err != nil {
				t.Fatalf("%s: %v", f.file, err)
			}
			src := string(data)
			if !strings.Contains(src, "printBannerOnce()") {
				t.Errorf("%s: %s does not lead its output with the mark (printBannerOnce() missing)", f.file, f.fn)
			}
		}
	})

	t.Run("the mark is implemented once and emitted through one helper", func(t *testing.T) {
		cliui, err := os.ReadFile("cliui.go")
		if err != nil {
			t.Fatalf("cliui.go: %v", err)
		}
		if !strings.Contains(string(cliui), "func cliBannerOnce()") {
			t.Error("cliui.go does not define cliBannerOnce — the gate would not be single-sourced")
		}
		m, err := os.ReadFile("main.go")
		if err != nil {
			t.Fatalf("main.go: %v", err)
		}
		if !strings.Contains(string(m), "func printBannerOnce()") {
			t.Error("main.go does not define the printBannerOnce emit helper (cliui.go stays stream-free)")
		}
	})

	t.Run("the wrapper keeps its own stricter brand gate", func(t *testing.T) {
		// LOCA-101's parity contract: the wrapper renders today's bytes on
		// an unseeded machine — its brand gate needs a seeded config, not
		// just a terminal. Moving it onto the shared helper would put the
		// mark into the parity world.
		data, err := os.ReadFile("wrapper.go")
		if err != nil {
			t.Fatalf("wrapper.go: %v", err)
		}
		src := string(data)
		if strings.Contains(src, "printBannerOnce(") {
			t.Error("wrapper.go moved onto printBannerOnce — the wrapper's seeded-config gate is gone")
		}
		if !strings.Contains(src, "wBannerOnce") {
			t.Error("wrapper.go lost wBannerOnce — the main invocation's mark is gone")
		}
	})
}
